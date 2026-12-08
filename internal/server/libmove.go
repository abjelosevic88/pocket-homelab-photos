package server

// Moving the install's library to another driver (Settings → Library →
// "Move library to…", and `pocket-photos move`). One mover, both ways
// (internal/mover): the active library stays in use while it is copied into
// the target, as often as wanted (each run brings only what changed). The admin
// reads the exceptions and accepts them; then the switch: writes pause, a last
// run brings the final changes, the counts and checksums are checked, the whole
// install switches, and writes come back once the new library answers as it
// should. The old library is kept, read-only, for MOVE_KEEP_DAYS: moving back
// in that time only copies what changed since, and photos that still reached it
// (Immich's phone app) can be brought over.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/immichpin"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/immich"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mover"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
	"github.com/go-chi/chi/v5"
)

// moveState is the running part of a move: the copy in progress and the write pause.
type moveState struct {
	mu       sync.Mutex
	cancel   context.CancelFunc
	running  int64 // the move being copied or switched (0: none)
	paused   atomic.Bool
	why      atomic.Pointer[string]
	inflight atomic.Int64
	ledger   *store.Ledger
}

const kvImmichAdminKey = "library:immich_admin_key" // sealed: an Immich administrator's API key (a move to an Immich already running)

// moveOptions are what a move needs beyond its two drivers (library_moves.options).
type moveOptions struct {
	ImmichURL  string `json:"immich_url,omitempty"`
	LibraryDir string `json:"library_dir,omitempty"` // a move to the Pocket library: on which disk
	Workers    int    `json:"workers,omitempty"`
}

// ---- the write pause ----

// pauseWrites stops every change to the library: Pocket's own routes, the phone
// inbox, the watched folder. Reads go on.
func (s *Server) pauseWrites(why string) {
	s.moves.why.Store(&why)
	s.moves.paused.Store(true)
}

func (s *Server) resumeWrites() { s.moves.paused.Store(false) }

func (s *Server) writesPaused() (bool, string) {
	if !s.moves.paused.Load() {
		return false, ""
	}
	if w := s.moves.why.Load(); w != nil {
		return true, *w
	}
	return true, "the library is being moved"
}

// drainWrites waits for changes that started before the pause to finish.
func (s *Server) drainWrites(ctx context.Context, max time.Duration) {
	deadline := time.Now().Add(max)
	for s.moves.inflight.Load() > 0 && time.Now().Before(deadline) && ctx.Err() == nil {
		time.Sleep(200 * time.Millisecond)
	}
}

// writeGate answers changes with 503 while a switch has writes paused, and
// counts the changes in flight so a switch can wait for them.
func (s *Server) writeGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/v1/library/move") || strings.HasPrefix(p, "/api/v1/auth/") || p == "/api/v1/client-error" {
			next.ServeHTTP(w, r)
			return
		}
		if paused, why := s.writesPaused(); paused {
			w.Header().Set("Retry-After", "120")
			writeJSON(w, 503, map[string]string{"error": "Changes are paused for a few minutes: " + why + ". Try again shortly.", "code": "library_moving"})
			return
		}
		s.moves.inflight.Add(1)
		defer s.moves.inflight.Add(-1)
		next.ServeHTTP(w, r)
	})
}

// ---- opening libraries by driver ----

// ensureNative opens the Pocket library (as a move's target, or an old library kept read-only).
func (s *Server) ensureNative(ctx context.Context) error {
	s.moves.mu.Lock()
	defer s.moves.mu.Unlock()
	if s.native != nil {
		return nil
	}
	return s.openNative(s.bg)
}

// openLibraryAs opens a person's library in a driver that may not be the active one.
func (s *Server) openLibraryAs(ctx context.Context, u *store.User, driver string) (library.Library, error) {
	if driver == s.driver() {
		return s.library(ctx, u)
	}
	if driver == library.DriverNative {
		if err := s.ensureNative(ctx); err != nil {
			return nil, err
		}
		return s.native.For(native.User{ID: u.ID, Email: u.Email, Name: u.Name}), nil
	}
	c, err := s.connection(ctx, u)
	if err != nil {
		return nil, err
	}
	return s.immichLibAs(c, driver), nil
}

// immichAdminAuth signs in as Immich's administrator when Pocket Photos can
// (the bundled Immich's, or a key the admin gave for a move): "" when it can't.
func (s *Server) immichAdminAuth(ctx context.Context) (string, error) {
	if s.immichSide() == library.DriverImmichBundled || s.bundledOn() {
		if pw := s.openKV(ctx, kvBundledAdmin); pw != "" {
			auth, _, err := s.immichLogin(ctx, bundledAdminEmail, pw)
			return auth, err
		}
	}
	if k := s.openKV(ctx, kvImmichAdminKey); k != "" {
		return "key " + k, nil
	}
	return "", nil
}

func (s *Server) ledger() *store.Ledger {
	s.moves.mu.Lock()
	defer s.moves.mu.Unlock()
	if s.moves.ledger == nil {
		s.moves.ledger = s.store.Ledger()
	}
	return s.moves.ledger
}

func validDriver(d string) bool {
	return d == library.DriverNative || library.IsImmich(d)
}

// ---- the plan: what a move to a driver would take ----

type planPerson struct {
	Email   string `json:"email"`
	Ready   bool   `json:"ready"`
	Problem string `json:"problem,omitempty"`
	Bytes   int64  `json:"bytes"`
}

type carryRow struct {
	What string `json:"what"`
	How  string `json:"how"`
}

type movePlan struct {
	From          string           `json:"from"`
	To            string           `json:"to"`
	OK            bool             `json:"ok"`
	Problems      []string         `json:"problems"`
	Notes         []string         `json:"notes"`
	People        []planPerson     `json:"people"`
	Bytes         int64            `json:"bytes"`      // the library's originals
	NeedBytes     int64            `json:"need_bytes"` // free disk the target needs
	FreeBytes     int64            `json:"free_bytes"`
	HardLinks     bool             `json:"hard_links"`
	Estimate      string           `json:"estimate"`
	Carries       []carryRow       `json:"carries"`
	ImmichVersion string           `json:"immich_version,omitempty"`
	LibraryDir    string           `json:"library_dir,omitempty"` // to the Pocket library: its folder
	Places        []libraryPlace   `json:"places,omitempty"`      // the disks it can go on
	Addon         *core.AddonState `json:"addon,omitempty"`
}

func carries(from, to string) []carryRow {
	rows := []carryRow{{"Photos and videos, albums with their people and roles, favourites, archive, trash, stacks, Live Photos", "Carried over, with the same IDs (links keep working)"}}
	if to == library.DriverNative {
		rows = append(rows,
			carryRow{"People", "Carried over with their face boxes"},
			carryRow{"Viewer edits (crop, rotate, mirror)", "Put back as edits of the Pocket library; the original stays untouched"},
			carryRow{"Shared links", "Not carried (listed): make them again, their address changes"},
			carryRow{"Smart search, faces of new photos, text in photos", "Need the ML add-on; search by words works without it"},
			carryRow{"Memories", "Made again"})
	} else {
		rows = append(rows,
			carryRow{"People", "Immich finds the faces again; names are put back where the boxes match (faces Immich doesn't find are added by hand and listed)"},
			carryRow{"Viewer edits", "Put back with Immich's edits"},
			carryRow{"Smart search, faces, text in photos", "Made again by Immich's own machine learning (takes a while)"},
			carryRow{"Memories", "Made again"})
	}
	return append(rows, carryRow{"Anything that can't be read or mapped", "Listed as an exception for you to accept before the switch"})
}

func humanDuration(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return "a minute or two"
	case d < time.Hour:
		return fmt.Sprintf("about %d minutes", int(d.Minutes()+0.5))
	case d < 48*time.Hour:
		return fmt.Sprintf("about %.0f hours", d.Hours())
	}
	return fmt.Sprintf("about %.0f days", d.Hours()/24)
}

// planMove says what a move to a driver takes and whether it can start.
func (s *Server) planMove(ctx context.Context, to string, o moveOptions) (*movePlan, error) {
	from := s.driver()
	p := &movePlan{From: from, To: to, Problems: []string{}, Notes: []string{}, Carries: carries(from, to)}
	switch {
	case !validDriver(to):
		return nil, fmt.Errorf("choose native, immich-bundled or immich-external")
	case to == from:
		return nil, fmt.Errorf("the library is in %s already", to)
	case library.IsImmich(to) && library.IsImmich(from):
		return nil, fmt.Errorf("the library is in Immich already: switching between two Immich servers isn't a move between libraries (connect the other Immich instead)")
	}
	if library.IsImmich(to) {
		d := to
		s.otherImmich.Store(&d)
	}
	people, err := s.store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	assets := 0
	// the target first: is it there, and what version
	switch to {
	case library.DriverNative:
		if o.LibraryDir != "" {
			if err := s.chooseLibraryDir(ctx, o.LibraryDir); err != nil {
				p.Problems = append(p.Problems, err.Error())
			}
		}
		if err := os.MkdirAll(s.cfg.LibraryDir, 0o750); err != nil {
			p.Problems = append(p.Problems, "the Pocket library's folder can't be made: "+err.Error())
		}
		p.LibraryDir, p.Places = s.cfg.LibraryDir, s.libraryPlaces()
		p.FreeBytes = s.freeSpace(s.cfg.LibraryDir, 0)
	case library.DriverImmichBundled:
		if s.cfg.ImmichURL == "" {
			p.Problems = append(p.Problems, "Immich isn't installed next to Pocket Photos yet: install the Immich add-on first")
		} else if ok, state := s.bundledReady(); !ok {
			p.Problems = append(p.Problems, firstNonEmpty(state, "the Immich installed with Pocket Photos isn't ready yet"))
		}
		if st, err := s.addonState(ctx); err == nil {
			p.Addon = st
		}
	case library.DriverImmichExternal:
		url := strings.TrimRight(strings.TrimSpace(o.ImmichURL), "/")
		if url == "" {
			url = s.immichURL()
		}
		if url == "" {
			p.Problems = append(p.Problems, "enter your Immich's address")
		} else if _, err := apiBase(url); err != nil {
			p.Problems = append(p.Problems, "that Immich address isn't valid")
		} else {
			_ = s.store.SetKV(ctx, store.KVLibraryImmichURL, url)
		}
	}
	// each person: their part of the library, and their way into the target
	var probe library.Library
	for i := range people {
		u := &people[i]
		pp := planPerson{Email: u.Email, Ready: true}
		if src, err := s.library(ctx, u); err != nil {
			pp.Ready, pp.Problem = false, "their library can't be read: "+err.Error()
		} else if st, err := src.Stats(ctx); err == nil {
			assets += st.Images + st.Videos
			pp.Bytes = s.personBytes(ctx, u, src)
		}
		if library.IsImmich(to) && len(p.Problems) == 0 {
			dst, err := s.openLibraryAs(ctx, u, to)
			if err == nil {
				if im, ok := dst.(*immich.Lib); ok {
					_, err = im.Me(ctx)
				}
			}
			if err != nil {
				pp.Ready, pp.Problem = false, "no way into the target Immich yet: "+err.Error()
			} else if probe == nil {
				probe = dst
			}
		}
		if !pp.Ready {
			p.Problems = append(p.Problems, u.Email+": "+pp.Problem)
		}
		p.Bytes += pp.Bytes
		p.People = append(p.People, pp)
	}
	if im, ok := probe.(*immich.Lib); ok {
		c := im.Conn()
		v, err := s.immichVersion(ctx, &connection{Base: c.Base, Secret: c.Secret})
		if err == nil {
			p.ImmichVersion = v.String()
			if !immichpin.Tested(v) {
				p.Problems = append(p.Problems, fmt.Sprintf("Immich %s hasn't been tested with this Pocket Photos (tested: %s–%s): a move into it isn't allowed",
					v.String(), immichpin.Current.TestedExternal.Min, immichpin.Current.TestedExternal.Max))
			}
		}
		var st struct {
			DiskAvailableRaw int64 `json:"diskAvailableRaw"`
		}
		if res, err := im.Do(ctx, http.MethodGet, "/server/storage", nil, http.Header{"Accept": {"application/json"}}); err == nil {
			_ = json.NewDecoder(res.Body).Decode(&st)
			res.Body.Close()
		}
		p.FreeBytes = s.freeSpace("", st.DiskAvailableRaw)
	}
	// disk and time
	gb := int64(1 << 30)
	switch to {
	case library.DriverNative:
		p.HardLinks = s.canHardLink(s.cfg.LibraryDir)
		if p.HardLinks {
			p.NeedBytes = p.Bytes/10 + gb/2
			p.Notes = append(p.Notes, "Originals are hard-linked from Immich's folder (same disk): they take no extra space.")
		} else {
			p.NeedBytes = p.Bytes + p.Bytes/10 + gb/2
		}
		speed := 80.0 * (1 << 20)
		est := time.Duration(float64(p.Bytes)/speed*float64(time.Second)) + time.Duration(assets)*20*time.Millisecond
		if p.HardLinks {
			est = time.Duration(float64(p.Bytes)/(300*(1<<20))*float64(time.Second)) + time.Duration(assets)*10*time.Millisecond
		}
		p.Estimate = humanDuration(est) + " to copy; pictures are made in the background after"
	default:
		p.NeedBytes = p.Bytes + p.Bytes/5 + gb
		est := time.Duration(float64(p.Bytes)/(40*(1<<20))*float64(time.Second)) + time.Duration(assets)*800*time.Millisecond
		p.Estimate = humanDuration(est) + ", most of it Immich making pictures and finding faces"
		p.Notes = append(p.Notes, "Immich keeps its own copy of every original: the disk needs about the library's size free.")
		if to == library.DriverImmichExternal {
			p.Notes = append(p.Notes, "You back up the Immich you run yourself; Pocket Backups keeps Pocket Photos' own part.")
		}
	}
	if p.FreeBytes > 0 && p.FreeBytes < p.NeedBytes {
		p.Problems = append(p.Problems, fmt.Sprintf("not enough free disk: the move needs about %s, %s is free", humanBytes(p.NeedBytes), humanBytes(p.FreeBytes)))
	}
	if p.FreeBytes == 0 && to == library.DriverNative {
		p.Problems = append(p.Problems, "the free disk space can't be read")
	}
	if from == library.DriverNative || to == library.DriverNative {
		p.Notes = append(p.Notes, "Phone backup through the Pocket Photos app or the WebDAV inbox keeps working through the switch.")
	}
	if library.IsImmich(from) {
		p.Notes = append(p.Notes, "Turn off backup in Immich's own phone app before the switch: photos it still sends to Immich afterwards are listed and can be brought over.")
	}
	p.OK = len(p.Problems) == 0
	return p, nil
}

// personBytes is the size of a person's originals.
func (s *Server) personBytes(ctx context.Context, u *store.User, l library.Library) int64 {
	if im, ok := l.(*immich.Lib); ok {
		if me, err := im.Me(ctx); err == nil && me.UsedBytes != nil {
			return *me.UsedBytes
		}
		return 0
	}
	if nl, ok := l.(*native.Lib); ok {
		if c, err := nl.MoveCounts(ctx); err == nil {
			return c.Bytes
		}
	}
	return 0
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", n/1024)
}

// freeSpace is the free disk of a folder here, or what a target reported (tests replace it).
func (s *Server) freeSpace(dir string, reported int64) int64 {
	if s.diskFree != nil {
		return s.diskFree(dir, reported)
	}
	if dir == "" {
		return reported
	}
	return freeBytes(dir)
}

// localOriginal maps an Immich original's path to this machine (IMMICH_ORIGINALS).
func (s *Server) localOriginal() func(string) string {
	if s.cfg.ImmichOriginals == "" {
		return nil
	}
	prefix, dir, _ := strings.Cut(s.cfg.ImmichOriginals, "=")
	return func(p string) string { return immich.OriginalPath(p, prefix, dir) }
}

// canHardLink tries one hard link from Immich's originals into a Pocket library folder.
func (s *Server) canHardLink(libDir string) bool {
	if s.cfg.ImmichOriginals == "" {
		return false
	}
	_, dir, _ := strings.Cut(s.cfg.ImmichOriginals, "=")
	var sample string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || sample != "" {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			sample = p
			return filepath.SkipAll
		}
		return nil
	})
	if sample == "" {
		return false
	}
	// in the library's folder, or the nearest one there is (nothing is made for a disk only offered)
	at := libDir
	for {
		if st, err := os.Stat(at); err == nil && st.IsDir() {
			break
		}
		up := filepath.Dir(at)
		if up == at {
			return false
		}
		at = up
	}
	probe := filepath.Join(at, fmt.Sprintf(".pocket-photos-link-probe-%d", os.Getpid()))
	_ = os.Remove(probe)
	if os.Link(sample, probe) != nil {
		return false
	}
	_ = os.Remove(probe)
	return true
}

// ---- running a move ----

// startMove plans a move, refuses one that can't start (disk short, a person
// without a way in), and starts copying in the background.
func (s *Server) startMove(ctx context.Context, by, to string, o moveOptions) (*store.Move, *movePlan, error) {
	if last, _ := s.store.LastMove(ctx); last != nil && (last.State == "copying" || last.State == "copied" || last.State == "switching" || last.State == "failed") {
		return nil, nil, fmt.Errorf("a move to %s is open: finish or cancel it first", last.To)
	}
	plan, err := s.planMove(ctx, to, o)
	if err != nil {
		return nil, nil, err
	}
	if !plan.OK {
		return nil, plan, errors.New("the move can't start: " + strings.Join(plan.Problems, "; "))
	}
	raw, _ := json.Marshal(o)
	m, err := s.store.CreateMove(ctx, s.driver(), to, string(raw), by)
	if err != nil {
		return nil, plan, err
	}
	s.log.Info("library move started", "from", m.From, "to", m.To, "by", by)
	s.goCopy(m.ID)
	return m, plan, nil
}

// goCopy runs a move's copy in the background (another run of it: only what changed).
func (s *Server) goCopy(id int64) {
	s.moves.mu.Lock()
	if s.moves.running != 0 {
		s.moves.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(s.bg)
	s.moves.running, s.moves.cancel = id, cancel
	s.moves.mu.Unlock()
	go func() {
		defer func() {
			s.moves.mu.Lock()
			s.moves.running, s.moves.cancel = 0, nil
			s.moves.mu.Unlock()
			cancel()
		}()
		m, err := s.store.GetMove(ctx, id)
		if err != nil {
			return
		}
		m.State, m.Error, m.Step = "copying", "", "starting"
		_ = s.store.UpdateMove(ctx, m)
		reports, err := s.copyAll(ctx, m, false)
		m, _ = s.store.GetMove(context.Background(), id)
		m.Runs++
		switch {
		case errors.Is(err, context.Canceled):
			m.State, m.Step = "cancelled", "cancelled"
		case err != nil:
			m.State, m.Error, m.Step = "failed", err.Error(), "stopped"
		default:
			m.State, m.Step = "copied", summary(reports)
		}
		_ = s.store.UpdateMove(context.Background(), m)
		s.log.Info("library move: copy finished", "to", m.To, "state", m.State, "error", m.Error)
	}()
}

func summary(reports []*mover.Report) string {
	ok := true
	ex := 0
	for _, r := range reports {
		ok = ok && r.Matches
		ex += len(r.Exceptions)
	}
	if !ok {
		return "copied, but the counts don't match yet: see the report"
	}
	return fmt.Sprintf("copied and checked: %d exceptions to look at", ex)
}

// copyAll moves every person's library into the move's target (once more).
func (s *Server) copyAll(ctx context.Context, m *store.Move, addOnly bool) ([]*mover.Report, error) {
	var o moveOptions
	_ = json.Unmarshal([]byte(m.Options), &o)
	if library.IsImmich(m.To) {
		d := m.To
		s.otherImmich.Store(&d)
	} else if library.IsImmich(m.From) {
		d := m.From
		s.otherImmich.Store(&d)
	}
	people, err := s.store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range people {
		_ = s.store.SaveMovePerson(ctx, m.ID, &store.MovePerson{UserID: people[i].ID, Email: people[i].Email, State: "waiting"})
	}
	workers := o.Workers
	if workers <= 0 {
		workers = 4
	}
	var out []*mover.Report
	for i := range people {
		u := &people[i]
		mp := &store.MovePerson{UserID: u.ID, Email: u.Email, State: "copying"}
		_ = s.store.SaveMovePerson(ctx, m.ID, mp)
		src, err := s.openLibraryAs(ctx, u, m.From)
		if err != nil {
			mp.State, mp.Error = "failed", "their library can't be read: "+err.Error()
			_ = s.store.SaveMovePerson(ctx, m.ID, mp)
			return out, fmt.Errorf("%s: %s", u.Email, mp.Error)
		}
		dst, err := s.openLibraryAs(ctx, u, m.To)
		if err != nil {
			mp.State, mp.Error = "failed", "no way into the target: "+err.Error()
			_ = s.store.SaveMovePerson(ctx, m.ID, mp)
			return out, fmt.Errorf("%s: %s", u.Email, mp.Error)
		}
		last := time.Time{}
		mo := mover.Options{Workers: workers, Log: s.log, Ledger: s.ledger(), AddOnly: addOnly, TempDir: filepath.Join(s.cfg.DataDir, "inbox-spool"),
			Verify: m.To == library.DriverNative,
			Status: func(line string) { s.store.SetMoveStep(context.Background(), m.ID, u.Email+": "+line) },
			Progress: func(done, total int) {
				if time.Since(last) > 3*time.Second || done == total {
					last = time.Now()
					mp.Done, mp.Total = done, total
					_ = s.store.SaveMovePerson(context.Background(), m.ID, mp)
				}
			}}
		if m.From != library.DriverNative {
			mo.LocalPath = s.localOriginal()
		}
		_ = os.MkdirAll(mo.TempDir, 0o750)
		r, err := mover.Person(ctx, u.Email, src, dst, mo)
		if r != nil {
			b, _ := json.Marshal(r)
			mp.Report = string(b)
			out = append(out, r)
		}
		if err != nil {
			mp.State, mp.Error = "failed", err.Error()
			_ = s.store.SaveMovePerson(context.Background(), m.ID, mp)
			return out, fmt.Errorf("%s: %w", u.Email, err)
		}
		mp.State, mp.Error = "copied", ""
		_ = s.store.SaveMovePerson(ctx, m.ID, mp)
	}
	return out, nil
}

// ---- exceptions and their acceptance ----

var digits = regexp.MustCompile(`[0-9]+`)

// exceptionKey names an exception the same way from one run to the next (numbers
// in its words may change: "2,972 faces…").
func exceptionKey(person string, e mover.Exception) string {
	return person + "|" + e.Kind + "|" + e.ID + "|" + digits.ReplaceAllString(e.Reason, "#")
}

func (s *Server) moveReports(ctx context.Context, id int64) ([]*mover.Report, []store.MovePerson, error) {
	people, err := s.store.MovePeople(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	var out []*mover.Report
	for _, p := range people {
		if p.Report == "" {
			continue
		}
		var r mover.Report
		if json.Unmarshal([]byte(p.Report), &r) == nil {
			out = append(out, &r)
		}
	}
	return out, people, nil
}

func exceptionKeys(reports []*mover.Report) []string {
	var keys []string
	for _, r := range reports {
		for _, e := range r.Exceptions {
			keys = append(keys, exceptionKey(r.Person, e))
		}
	}
	sort.Strings(keys)
	return keys
}

func keysDigest(keys []string) string {
	h := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(h[:8])
}

// acceptMove records that the admin read and accepted the exceptions as they are now.
func (s *Server) acceptMove(ctx context.Context, id int64, by, digest string) error {
	m, err := s.store.GetMove(ctx, id)
	if err != nil {
		return err
	}
	if m.State != "copied" {
		return fmt.Errorf("the move isn't ready for that (it is %s)", m.State)
	}
	reports, _, err := s.moveReports(ctx, id)
	if err != nil {
		return err
	}
	keys := exceptionKeys(reports)
	if digest != keysDigest(keys) {
		return errors.New("the exceptions changed since you read them: read them again")
	}
	raw, _ := json.Marshal(keys)
	now := store.Now()
	m.Accepted, m.AcceptedAt, m.AcceptedBy = string(raw), &now, &by
	return s.store.UpdateMove(ctx, m)
}

// ---- the switch ----

// switchMove switches the install to the move's target: in the background.
func (s *Server) switchMove(ctx context.Context, id int64) error {
	m, err := s.store.GetMove(ctx, id)
	if err != nil {
		return err
	}
	if m.State != "copied" {
		return fmt.Errorf("the move isn't ready to switch (it is %s)", m.State)
	}
	if m.AcceptedAt == nil {
		return errors.New("accept the exceptions first")
	}
	reports, _, _ := s.moveReports(ctx, id)
	for _, r := range reports {
		if !r.Matches {
			return fmt.Errorf("%s: the counts don't match (%s): copy again first", r.Person, strings.Join(r.Mismatched, "; "))
		}
	}
	s.moves.mu.Lock()
	if s.moves.running != 0 {
		s.moves.mu.Unlock()
		return errors.New("a copy is still running")
	}
	bg, cancel := context.WithCancel(s.bg)
	s.moves.running, s.moves.cancel = id, cancel
	s.moves.mu.Unlock()
	m.State, m.Step, m.Error = "switching", "pausing changes", ""
	_ = s.store.UpdateMove(ctx, m)
	go func() {
		defer func() {
			s.moves.mu.Lock()
			s.moves.running, s.moves.cancel = 0, nil
			s.moves.mu.Unlock()
			cancel()
		}()
		err := s.cutover(bg, m)
		m, _ = s.store.GetMove(context.Background(), id)
		if err != nil {
			m.Error = err.Error()
			if m.State == "switching" {
				m.State = "copied"
			}
			m.Step = "the switch didn't happen: " + err.Error()
			s.log.Warn("library move: switch", "error", err)
		}
		_ = s.store.UpdateMove(context.Background(), m)
	}()
	return nil
}

// cutover: pause writes, a last run, checks, switch, checks through the new library, writes back.
func (s *Server) cutover(ctx context.Context, m *store.Move) error {
	s.pauseWrites(fmt.Sprintf("the library is moving to %s", driverName(m.To)))
	defer s.resumeWrites()
	if s.native != nil {
		s.native.SetQuiet(true) // no trash emptying while the last run reads it
	}
	s.drainWrites(ctx, 2*time.Minute)
	s.store.SetMoveStep(ctx, m.ID, "the last copy: what changed since")
	reports, err := s.copyAll(ctx, m, false)
	if err != nil {
		return fmt.Errorf("the last copy: %w", err)
	}
	// checks: every count matches, nothing new to accept
	var accepted []string
	_ = json.Unmarshal([]byte(m.Accepted), &accepted)
	ok := map[string]bool{}
	for _, k := range accepted {
		ok[k] = true
	}
	var fresh []string
	for _, r := range reports {
		if !r.Matches {
			return fmt.Errorf("%s: the counts don't match after the last copy (%s)", r.Person, strings.Join(r.Mismatched, "; "))
		}
		for _, e := range r.Exceptions {
			if !ok[exceptionKey(r.Person, e)] {
				fresh = append(fresh, r.Person+": "+e.Reason)
			}
		}
	}
	if len(fresh) > 0 {
		m.AcceptedAt, m.AcceptedBy = nil, nil
		_ = s.store.UpdateMove(ctx, m)
		return fmt.Errorf("the last copy found %d new exceptions: read and accept them, then switch again (%s)", len(fresh), strings.Join(fresh[:min(3, len(fresh))], "; "))
	}

	// switch the whole install
	s.store.SetMoveStep(ctx, m.ID, "switching")
	prevKV := s.store.KV(ctx, store.KVLibraryDriver)
	if err := s.store.SetKV(ctx, store.KVLibraryDriver, m.To); err != nil {
		return err
	}
	s.setDriver(m.To)
	if library.IsImmich(m.From) {
		d := m.From
		s.otherImmich.Store(&d)
	}
	// the new library answers as it should: the IDs open the same photos for their owners only
	s.store.SetMoveStep(ctx, m.ID, "checking the new library")
	if err := s.checkSwitched(ctx, reports); err != nil {
		_ = s.store.SetKV(ctx, store.KVLibraryDriver, prevKV)
		s.setDriver(m.From)
		m.State = "rolled_back"
		_ = s.store.UpdateMove(ctx, m)
		return fmt.Errorf("the new library didn't pass its checks, so the install stays on %s: %w", driverName(m.From), err)
	}
	now := time.Now().UTC()
	sw, keep := now.Format(time.RFC3339), now.Add(time.Duration(s.cfg.MoveKeepDays)*24*time.Hour).Format(time.RFC3339)
	if m.From == library.DriverNative {
		// the Pocket library's shared links end with it: a move back mustn't bring them to life again
		if _, err := s.store.DB.ExecContext(ctx, `DELETE FROM native_links`); err != nil {
			s.log.Warn("ending the Pocket library's shared links", "error", err)
		}
	}
	m.State, m.SwitchedAt, m.KeepUntil, m.Error = "switched", &sw, &keep, ""
	m.Step = "switched to " + driverName(m.To)
	if err := s.store.UpdateMove(ctx, m); err != nil {
		return err
	}
	if s.native != nil {
		s.native.SetQuiet(m.To != library.DriverNative) // the old Pocket library stays as it is
	}
	s.driverChanged() // Pocket Core starts or stops asking for Immich keys
	s.log.Info("library switched", "from", m.From, "to", m.To, "keep_old_until", keep)
	return nil
}

// checkSwitched opens moved photos through the switched install: each opens for
// its owner, with its small picture, and not for someone else.
func (s *Server) checkSwitched(ctx context.Context, reports []*mover.Report) error {
	people, err := s.store.ListUsers(ctx)
	if err != nil {
		return err
	}
	byEmail := map[string]*store.User{}
	for i := range people {
		byEmail[strings.ToLower(people[i].Email)] = &people[i]
	}
	for _, r := range reports {
		u := byEmail[strings.ToLower(r.Person)]
		if u == nil {
			continue
		}
		l, err := s.library(ctx, u)
		if err != nil {
			return fmt.Errorf("%s: %w", r.Person, err)
		}
		st, err := l.Stats(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", r.Person, err)
		}
		_ = st
		page, err := l.Search(ctx, library.Query{Limit: 50, Order: "random"})
		if err != nil {
			return fmt.Errorf("%s: searching: %w", r.Person, err)
		}
		for i, a := range page.Items {
			got, err := l.Asset(ctx, a.ID)
			if err != nil || got.ID != a.ID {
				return fmt.Errorf("%s: photo %s doesn't open: %v", r.Person, a.ID, err)
			}
			if i < 3 {
				// the picture, or (the Pocket library makes pictures after the copy) the original
				md, err := l.Media(ctx, a.ID, library.MediaThumbnail, library.MediaOptions{})
				if err != nil && s.driver() == library.DriverNative {
					md, err = l.Media(ctx, a.ID, library.MediaOriginal, library.MediaOptions{})
				}
				if err != nil {
					return fmt.Errorf("%s: photo %s can't be shown: %w", r.Person, a.ID, err)
				}
				md.Body.Close()
			}
			for j := range people {
				o := &people[j]
				if o.ID == u.ID || i > 2 {
					continue
				}
				ol, err := s.library(ctx, o)
				if err != nil {
					continue
				}
				if _, err := ol.Asset(ctx, a.ID); err == nil && !sharedWith(ctx, ol, a.ID) {
					return fmt.Errorf("%s's photo %s opens for %s", r.Person, a.ID, o.Email)
				}
			}
		}
	}
	return nil
}

// sharedWith says whether a photo is in an album shared with the person whose library l is.
func sharedWith(ctx context.Context, l library.Library, id string) bool {
	albums, err := l.Albums(ctx)
	if err != nil {
		return false
	}
	for _, al := range albums {
		page, err := l.Search(ctx, library.Query{AlbumID: al.ID, Limit: 1000})
		if err != nil {
			continue
		}
		for _, a := range page.Items {
			if a.ID == id {
				return true
			}
		}
	}
	return false
}

func driverName(d string) string {
	switch d {
	case library.DriverNative:
		return "the Pocket library"
	case library.DriverImmichBundled:
		return "the Immich installed with Pocket Photos"
	case library.DriverImmichExternal:
		return "your Immich"
	}
	return d
}

// cancelMove stops a copy and closes the move (what was copied stays in the target).
func (s *Server) cancelMove(ctx context.Context, id int64) error {
	s.moves.mu.Lock()
	running, cancel := s.moves.running, s.moves.cancel
	s.moves.mu.Unlock()
	m, err := s.store.GetMove(ctx, id)
	if err != nil {
		return err
	}
	if m.State == "switching" {
		return errors.New("the switch is under way: it either finishes or stays on the old library by itself")
	}
	if running == id && cancel != nil {
		cancel()
	}
	if m.State == "copying" || m.State == "copied" || m.State == "failed" {
		m.State, m.Step = "cancelled", "cancelled"
		return s.store.UpdateMove(ctx, m)
	}
	return nil
}

// ---- after a switch: photos that still reached the old library ----

type lateArrivals struct {
	From  string         `json:"from"`
	Total int            `json:"total"`
	Per   map[string]int `json:"per_person"`
}

// lateCheck counts photos in the old library that no move has seen (added
// after the last copy, e.g. by Immich's phone app).
func (s *Server) lateCheck(ctx context.Context) (*lateArrivals, *store.Move, error) {
	sw, err := s.store.LastSwitch(ctx)
	if err != nil || sw == nil {
		return nil, nil, err
	}
	if sw.KeepUntil != nil {
		if t, err := time.Parse(time.RFC3339, *sw.KeepUntil); err == nil && time.Now().After(t) {
			return nil, sw, nil
		}
	}
	people, err := s.store.ListUsers(ctx)
	if err != nil {
		return nil, sw, err
	}
	out := &lateArrivals{From: sw.From, Per: map[string]int{}}
	led := s.ledger()
	for i := range people {
		u := &people[i]
		old, err := s.openLibraryAs(ctx, u, sw.From)
		if err != nil {
			continue
		}
		visit := func(a library.ExportAsset) error {
			if !led.Has(old.Instance(), library.KindAsset, a.ID) && !a.Hidden {
				out.Per[u.Email]++
				out.Total++
			}
			return nil
		}
		if le, ok := old.(library.LightExporter); ok {
			err = le.ExportAssetsLight(ctx, visit)
		} else if ex, ok := old.(library.Exporter); ok {
			err = ex.ExportAssets(ctx, visit)
		}
		if err != nil {
			return nil, sw, err
		}
	}
	return out, sw, nil
}

// bringLate copies the photos that reached the old library after the switch into the active one.
func (s *Server) bringLate(sw *store.Move) error {
	s.moves.mu.Lock()
	if s.moves.running != 0 {
		s.moves.mu.Unlock()
		return errors.New("a move is running")
	}
	ctx, cancel := context.WithCancel(s.bg)
	s.moves.running, s.moves.cancel = sw.ID, cancel
	s.moves.mu.Unlock()
	go func() {
		defer func() {
			s.moves.mu.Lock()
			s.moves.running, s.moves.cancel = 0, nil
			s.moves.mu.Unlock()
			cancel()
		}()
		back := *sw
		back.From, back.To = sw.From, s.driver()
		s.store.SetMoveStep(ctx, sw.ID, "bringing over photos that reached the old library")
		_, err := s.copyAll(ctx, &back, true)
		step := "photos that reached the old library were brought over"
		if err != nil {
			step = "bringing over late photos stopped: " + err.Error()
		}
		s.store.SetMoveStep(context.Background(), sw.ID, step)
		// copyAll wrote people rows under the switch's ID; the switch keeps its state
	}()
	return nil
}

// ---- start-up ----

// resumeMoves picks a move up after a restart: a copy goes on, a switch cut off stays on the old library.
func (s *Server) resumeMoves(ctx context.Context) {
	m, err := s.store.LastMove(ctx)
	if err != nil || m == nil {
		return
	}
	switch {
	case library.IsImmich(m.To) && m.To != s.driver():
		d := m.To
		s.otherImmich.Store(&d)
	case library.IsImmich(m.From) && m.From != s.driver():
		d := m.From
		s.otherImmich.Store(&d)
	}
	needNative := m.To == library.DriverNative || m.From == library.DriverNative
	if needNative && s.native == nil && s.driver() != library.DriverNative {
		if err := s.ensureNative(ctx); err != nil {
			s.log.Warn("library move: the Pocket library", "error", err)
		} else if m.State == "switched" || m.State == "cancelled" {
			s.native.SetQuiet(true)
		}
	}
	switch m.State {
	case "copying":
		s.log.Info("library move: going on with the copy after a restart", "to", m.To)
		s.goCopy(m.ID)
	case "switching":
		if s.driver() == m.To {
			m.State, m.Step = "switched", "switched (finished after a restart)"
			now := time.Now().UTC()
			sw, keep := now.Format(time.RFC3339), now.Add(time.Duration(s.cfg.MoveKeepDays)*24*time.Hour).Format(time.RFC3339)
			m.SwitchedAt, m.KeepUntil = &sw, &keep
		} else {
			m.State, m.Step, m.Error = "copied", "the switch was cut off by a restart: the install stayed on "+driverName(m.From), "the switch was cut off by a restart"
		}
		_ = s.store.UpdateMove(ctx, m)
	}
}

// ---- routes (admins) ----

func (s *Server) moveRoutes(r chi.Router) {
	r.Get("/library/move", s.handleMoveStatus)
	r.Post("/library/move/plan", s.handleMovePlan)
	r.Post("/library/move", s.handleMoveStart)
	r.Get("/library/move/{id}/report", s.handleMoveReport)
	r.Post("/library/move/{id}/run", s.handleMoveRun)
	r.Post("/library/move/{id}/accept", s.handleMoveAccept)
	r.Post("/library/move/{id}/switch", s.handleMoveSwitch)
	r.Post("/library/move/{id}/cancel", s.handleMoveCancel)
	r.Get("/library/move/late", s.handleMoveLate)
	r.Post("/library/move/late", s.handleMoveLateBring)
	r.Put("/library/move/immich", s.handleMoveImmich)
	r.Get("/library/move/addon", s.handleMoveAddon)
	r.Post("/library/move/addon", s.handleMoveAddon)
}

type moveView struct {
	*store.Move
	Running    bool               `json:"running"`
	People     []store.MovePerson `json:"people"`
	Exceptions int                `json:"exceptions"`
	Matches    bool               `json:"matches"`
	Digest     string             `json:"digest"`
	Accepted   bool               `json:"accepted"`
	CanBack    bool               `json:"can_move_back"`
}

func (s *Server) viewMove(ctx context.Context, m *store.Move) *moveView {
	if m == nil {
		return nil
	}
	v := &moveView{Move: m, Matches: true}
	s.moves.mu.Lock()
	v.Running = s.moves.running == m.ID
	s.moves.mu.Unlock()
	reports, people, _ := s.moveReports(ctx, m.ID)
	v.People = people
	if v.People == nil {
		v.People = []store.MovePerson{}
	}
	keys := exceptionKeys(reports)
	v.Exceptions, v.Digest, v.Accepted = len(keys), keysDigest(keys), m.AcceptedAt != nil
	for _, r := range reports {
		v.Matches = v.Matches && r.Matches
	}
	if len(reports) == 0 {
		v.Matches = false
	}
	if m.State == "switched" && m.KeepUntil != nil {
		if t, err := time.Parse(time.RFC3339, *m.KeepUntil); err == nil {
			v.CanBack = time.Now().Before(t) && s.driver() == m.To
		}
	}
	return v
}

func (s *Server) handleMoveStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	ctx := r.Context()
	m, err := s.store.LastMove(ctx)
	if err != nil {
		s.fail(w, err, "library move")
		return
	}
	paused, why := s.writesPaused()
	out := map[string]any{"driver": s.driver(), "move": s.viewMove(ctx, m), "paused": paused, "paused_why": why,
		"drivers": []map[string]string{
			{"id": library.DriverNative, "name": "Pocket library", "about": "Built in. No extra containers; phone backup through the Pocket Photos app or WebDAV. Smart search and faces of new photos come with the ML add-on later."},
			{"id": library.DriverImmichBundled, "name": "Immich, installed with Pocket Photos", "about": "Four more containers and more memory; Immich's face recognition, smart search and phone app."},
			{"id": library.DriverImmichExternal, "name": "Immich I already run", "about": "No containers. Each person needs a key for that Immich (or Pocket Core hands them out). You back that Immich up yourself."}},
		"keep_days": s.cfg.MoveKeepDays, "immich_url": s.store.KV(ctx, store.KVLibraryImmichURL), "core": s.core.Configured()}
	if sw, _ := s.store.LastSwitch(ctx); sw != nil {
		out["last_switch"] = s.viewMove(ctx, sw)
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleMovePlan(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var in struct {
		To string `json:"to"`
		moveOptions
	}
	if decode(r, &in) != nil {
		writeErr(w, 400, "invalid request")
		return
	}
	p, err := s.planMove(r.Context(), in.To, in.moveOptions)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, p)
}

func (s *Server) handleMoveStart(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var in struct {
		To string `json:"to"`
		moveOptions
	}
	if decode(r, &in) != nil {
		writeErr(w, 400, "invalid request")
		return
	}
	m, plan, err := s.startMove(r.Context(), userFrom(r.Context()).Email, in.To, in.moveOptions)
	if err != nil {
		writeJSON(w, 409, map[string]any{"error": err.Error(), "plan": plan})
		return
	}
	writeJSON(w, 202, map[string]any{"move": s.viewMove(r.Context(), m), "plan": plan})
}

func (s *Server) moveParam(w http.ResponseWriter, r *http.Request) *store.Move {
	if !s.requireAdmin(w, r) {
		return nil
	}
	m, err := s.store.GetMove(r.Context(), idParam(r, "id"))
	if err != nil {
		writeErr(w, 404, "no such move")
		return nil
	}
	return m
}

func (s *Server) handleMoveReport(w http.ResponseWriter, r *http.Request) {
	m := s.moveParam(w, r)
	if m == nil {
		return
	}
	reports, _, err := s.moveReports(r.Context(), m.ID)
	if err != nil {
		s.fail(w, err, "library move report")
		return
	}
	if reports == nil {
		reports = []*mover.Report{}
	}
	writeJSON(w, 200, map[string]any{"move": s.viewMove(r.Context(), m), "reports": reports})
}

func (s *Server) handleMoveRun(w http.ResponseWriter, r *http.Request) {
	m := s.moveParam(w, r)
	if m == nil {
		return
	}
	switch m.State {
	case "copied", "failed", "rolled_back":
	default:
		writeErr(w, 409, "the move can't be copied again now (it is "+m.State+")")
		return
	}
	m.AcceptedAt, m.AcceptedBy, m.State = nil, nil, "copying"
	_ = s.store.UpdateMove(r.Context(), m)
	s.goCopy(m.ID)
	writeJSON(w, 202, s.viewMove(r.Context(), m))
}

func (s *Server) handleMoveAccept(w http.ResponseWriter, r *http.Request) {
	m := s.moveParam(w, r)
	if m == nil {
		return
	}
	var in struct {
		Digest string `json:"digest"`
	}
	if decode(r, &in) != nil {
		writeErr(w, 400, "invalid request")
		return
	}
	if err := s.acceptMove(r.Context(), m.ID, userFrom(r.Context()).Email, in.Digest); err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	m, _ = s.store.GetMove(r.Context(), m.ID)
	writeJSON(w, 200, s.viewMove(r.Context(), m))
}

func (s *Server) handleMoveSwitch(w http.ResponseWriter, r *http.Request) {
	m := s.moveParam(w, r)
	if m == nil {
		return
	}
	if err := s.switchMove(r.Context(), m.ID); err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	m, _ = s.store.GetMove(r.Context(), m.ID)
	writeJSON(w, 202, s.viewMove(r.Context(), m))
}

func (s *Server) handleMoveCancel(w http.ResponseWriter, r *http.Request) {
	m := s.moveParam(w, r)
	if m == nil {
		return
	}
	if err := s.cancelMove(r.Context(), m.ID); err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	m, _ = s.store.GetMove(r.Context(), m.ID)
	writeJSON(w, 200, s.viewMove(r.Context(), m))
}

func (s *Server) handleMoveLate(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	late, _, err := s.lateCheck(r.Context())
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"late": late})
}

func (s *Server) handleMoveLateBring(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	late, sw, err := s.lateCheck(r.Context())
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	if late == nil || late.Total == 0 {
		writeJSON(w, 200, map[string]any{"late": late, "started": false})
		return
	}
	if err := s.bringLate(sw); err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 202, map[string]any{"late": late, "started": true})
}

// handleMoveImmich sets up the way into an Immich for a move to it: its
// address, an administrator key (optional: Pocket Photos then sees when Immich
// is done with its work) and people's own keys, saved as their connections.
func (s *Server) handleMoveImmich(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var in struct {
		URL      string            `json:"immich_url"`
		AdminKey string            `json:"admin_key"`
		Keys     map[string]string `json:"keys"` // email → API key
	}
	if decode(r, &in) != nil {
		writeErr(w, 400, "invalid request")
		return
	}
	ctx := r.Context()
	if library.IsImmich(s.driver()) {
		writeErr(w, 409, "the library is in Immich already")
		return
	}
	d := library.DriverImmichExternal
	s.otherImmich.Store(&d)
	if u := strings.TrimRight(strings.TrimSpace(in.URL), "/"); u != "" {
		if _, err := apiBase(u); err != nil {
			writeErr(w, 400, "that Immich address isn't valid")
			return
		}
		_ = s.store.SetKV(ctx, store.KVLibraryImmichURL, u)
	}
	if k := strings.TrimSpace(in.AdminKey); k != "" {
		if err := s.sealKV(ctx, kvImmichAdminKey, k); err != nil {
			s.fail(w, err, "immich admin key")
			return
		}
	}
	saved := 0
	for email, key := range in.Keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		u, err := s.store.GetUserByEmail(ctx, email)
		if err != nil {
			writeErr(w, 400, "nobody here has the email "+email)
			return
		}
		base, err := apiBase(s.immichURL())
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		im := immich.New(immich.Conn{Base: base, Secret: key, Driver: library.DriverImmichExternal}, s.http, nil)
		me, err := im.Me(ctx)
		if err != nil {
			writeErr(w, 400, email+": Immich doesn't accept that key")
			return
		}
		sealed, err := s.seal(key)
		if err != nil {
			s.fail(w, err, "seal")
			return
		}
		if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO connections(user_id,secret,kind,email,updated_at) VALUES(?,?,?,?,?)
			ON CONFLICT(user_id) DO UPDATE SET secret=excluded.secret,kind=excluded.kind,email=excluded.email,updated_at=excluded.updated_at`,
			u.ID, sealed, "api", me.Email, store.Now()); err != nil {
			s.fail(w, err, "save the key")
			return
		}
		saved++
	}
	writeJSON(w, 200, map[string]any{"saved": saved, "immich_url": s.store.KV(ctx, store.KVLibraryImmichURL)})
}

// ---- the Immich add-on (Pocket Core installs it next to Pocket Photos) ----

func (s *Server) addonState(ctx context.Context) (*core.AddonState, error) {
	if !s.core.Configured() {
		return nil, errors.New("no Pocket Core")
	}
	return s.core.AddonStatus(ctx, "immich")
}

func (s *Server) handleMoveAddon(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	if !s.core.Configured() {
		writeJSON(w, 200, map[string]any{"supported": false, "message": "Without Pocket Core, start Immich with the compose profile: COMPOSE_PROFILES=immich and IMMICH_BUNDLED=auto in .env, then docker compose up -d."})
		return
	}
	ctx := r.Context()
	var st *core.AddonState
	var err error
	if r.Method == http.MethodPost {
		var in struct {
			Enable bool `json:"enable"`
		}
		if decode(r, &in) != nil {
			writeErr(w, 400, "invalid request")
			return
		}
		if !in.Enable && s.immichSide() == library.DriverImmichBundled && (s.driver() == library.DriverImmichBundled || s.activeMoveTo(ctx) == library.DriverImmichBundled) {
			writeErr(w, 409, "the library uses that Immich: it can't be removed now")
			return
		}
		if in.Enable {
			d := library.DriverImmichBundled
			s.otherImmich.Store(&d)
		}
		st, err = s.core.RequestAddon(ctx, "immich", in.Enable)
	} else {
		st, err = s.core.AddonStatus(ctx, "immich")
	}
	if errors.Is(err, core.ErrAddonsUnsupported) {
		writeJSON(w, 200, map[string]any{"supported": false, "message": "This Pocket Core can't install add-ons yet (it needs 0.64 or newer)."})
		return
	}
	out := map[string]any{"supported": true, "addon": st}
	if err != nil {
		out["error"] = err.Error()
	}
	writeJSON(w, 200, out)
}

// activeMoveTo is the target of a move that isn't finished ("" when none).
func (s *Server) activeMoveTo(ctx context.Context) string {
	m, _ := s.store.LastMove(ctx)
	if m != nil && (m.State == "copying" || m.State == "copied" || m.State == "switching") {
		return m.To
	}
	return ""
}
