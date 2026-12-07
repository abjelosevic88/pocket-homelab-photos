package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// Sidecars in the phone inbox (docs/phone-backup.md). An .aae (an iPhone's
// edits) or .xmp that a backup app sends along with a photo is kept: the
// phone is told it arrived only once it is on disk.
//
//   - Its photo is in the same inbox folder already (IMG_0001.AAE next to
//     IMG_0001.HEIC) and the library keeps sidecars (the Pocket library): it
//     goes next to the photo's original, and into backups with it.
//   - Otherwise it waits in DATA_DIR/inbox-sidecars: its photo hasn't arrived
//     yet (apps send in any order), or the library is Immich, which has no
//     place for one after the upload. When the photo arrives (or the library
//     becomes the Pocket library) it is moved next to it.
//
// Other files phones send along (.json, .thm, Thumbs.db, .nomedia) are listed
// so the app sees them arrive, and not kept.

// pairing makes "is the photo here?" and "is a sidecar waiting?" one step, so
// a photo and its sidecar arriving at the same moment always meet.
var pairing sync.Mutex

func (s *Server) sidecarSpool() string { return filepath.Join(s.cfg.DataDir, "inbox-sidecars") }

// sidecarMatch says how well a sidecar's name goes with a photo's (0: not at all).
func sidecarMatch(sidecar, photo string) int {
	sc, ph := strings.ToLower(sidecar), strings.ToLower(photo)
	scStem := strings.TrimSuffix(sc, path.Ext(sc))
	phStem := strings.TrimSuffix(ph, path.Ext(ph))
	score := 0
	switch {
	case scStem == ph: // IMG_0001.HEIC.xmp
		score = 3
	case scStem == phStem: // IMG_0001.AAE, IMG_0001.xmp
		score = 2
	case strings.HasPrefix(scStem, "img_o") && "img_"+scStem[5:] == phStem: // iOS: IMG_O0001.AAE are the edits of IMG_0001
		score = 1
	default:
		return 0
	}
	score *= 2
	if _, video, _ := mediaKind(photo); !video {
		score++ // a Live Photo's picture rather than its video
	}
	return score
}

func mediaKind(name string) (string, bool, bool) {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".mov", ".mp4", ".m4v", ".3gp", ".avi", ".mkv", ".mts", ".m2ts", ".webm":
		return ext, true, true
	}
	return ext, false, mediaFile(name)
}

// companion is the photo (its ID) a sidecar at p belongs to: a photo with a
// matching name in the same inbox folder. "" when there is none (yet).
func (s *Server) companion(ctx context.Context, uid int64, p string) (string, error) {
	dir := path.Dir(p)
	prefix := strings.TrimSuffix(dir, "/") + "/"
	rows, err := s.store.DB.QueryContext(ctx, `SELECT path, asset_id FROM inbox_entries
		WHERE user_id=? AND dir=0 AND asset_id<>'' AND substr(path,1,?)=?`, uid, len(prefix), prefix)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	best, bestScore := "", 0
	name := path.Base(p)
	for rows.Next() {
		var ep, id string
		if err := rows.Scan(&ep, &id); err != nil {
			return "", err
		}
		if path.Dir(ep) != dir {
			continue
		}
		if sc := sidecarMatch(name, path.Base(ep)); sc > bestScore {
			best, bestScore = id, sc
		}
	}
	return best, rows.Err()
}

// davPutSidecar keeps an .aae or .xmp (see above); missing says it is new at p.
func (s *Server) davPutSidecar(w http.ResponseWriter, r *http.Request, u *store.User, p string, missing bool) {
	ctx := r.Context()
	if r.ContentLength > native.MaxSidecar {
		http.Error(w, "a sidecar larger than 16 MB isn't kept", http.StatusRequestEntityTooLarge)
		return
	}
	// first all of it, on disk, in the spool
	f, err := s.spoolTemp(u.ID)
	if err != nil {
		s.fail(w, err, "inbox")
		return
	}
	defer func() { f.Close(); os.Remove(f.Name()) }()
	n, err := io.Copy(f, io.LimitReader(&countReader{r: r.Body, want: r.ContentLength}, native.MaxSidecar+1))
	switch {
	case err != nil:
		s.log.Info("phone inbox: sidecar cut off", "user", u.Email, "path", p, "error", err)
		http.Error(w, "the file didn't arrive in full; nothing was kept", http.StatusBadRequest)
		return
	case n > native.MaxSidecar:
		http.Error(w, "a sidecar larger than 16 MB isn't kept", http.StatusRequestEntityTooLarge)
		return
	}
	if err := f.Sync(); err != nil {
		s.fail(w, err, "inbox")
		return
	}
	wctx := context.WithoutCancel(ctx)
	pairing.Lock()
	defer pairing.Unlock()
	e := inboxEntry{Path: p, Size: n, Modified: davMtime(r)}
	id, err := s.companion(wctx, u.ID, p)
	if err != nil {
		s.fail(w, err, "inbox")
		return
	}
	kept := false
	if id != "" {
		if l, err := s.library(wctx, u); err == nil {
			if k, ok := l.(library.SidecarKeeper); ok {
				if _, err := f.Seek(0, io.SeekStart); err != nil {
					s.fail(w, err, "inbox")
					return
				}
				if _, err := k.AddSidecar(wctx, id, path.Base(p), f); err == nil {
					e.SidecarOf, kept = id, true
				} else {
					s.log.Warn("phone inbox: keep a sidecar with its photo (it waits in the spool)", "user", u.Email, "path", p, "error", err)
				}
			}
		}
	}
	if !kept {
		rel, err := s.spoolKeep(f, u.ID, path.Base(p))
		if err != nil {
			s.fail(w, err, "inbox")
			return
		}
		e.Spool = rel
	}
	old, _ := s.inboxGet(wctx, u.ID, p)
	if err := s.inboxPut(wctx, u.ID, e); err != nil {
		if e.Spool != "" {
			_ = os.Remove(filepath.Join(s.sidecarSpool(), filepath.FromSlash(e.Spool)))
		}
		s.fail(w, err, "inbox")
		return
	}
	if old != nil && old.Spool != "" && old.Spool != e.Spool {
		_ = os.Remove(filepath.Join(s.sidecarSpool(), filepath.FromSlash(old.Spool))) // the version it replaces
	}
	s.log.Info("phone inbox: sidecar", "user", u.Email, "path", p, "with", e.SidecarOf, "waiting", e.Spool != "")
	davCreated(w, missing)
}

func (s *Server) spoolTemp(uid int64) (*os.File, error) {
	dir := filepath.Join(s.sidecarSpool(), strconv.FormatInt(uid, 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, ".up-*")
}

// spoolKeep gives the (synced) temp file f its own name in the spool, durably: "<uid>/<random>-<name>".
func (s *Server) spoolKeep(f *os.File, uid int64, name string) (string, error) {
	rel := path.Join(strconv.FormatInt(uid, 10), rand.Text()[:12]+"-"+safeFileName(name))
	dst := filepath.Join(s.sidecarSpool(), filepath.FromSlash(rel))
	if err := os.Link(f.Name(), dst); err != nil {
		return "", err
	}
	for _, d := range []string{filepath.Dir(dst), s.sidecarSpool(), s.cfg.DataDir} {
		if err := syncDir(d); err != nil {
			_ = os.Remove(dst)
			return "", err
		}
	}
	return rel, nil
}

func syncDir(p string) error {
	d, err := os.Open(p)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

func safeFileName(n string) string {
	var b strings.Builder
	for _, r := range n {
		if r == '/' || r == '\\' || r == 0 || r < 0x20 {
			r = '_'
		}
		b.WriteRune(r)
	}
	out := strings.TrimLeft(b.String(), ".")
	if len(out) > 120 {
		out = out[len(out)-120:]
	}
	if out == "" {
		out = "sidecar"
	}
	return out
}

// attachWaiting moves the sidecars waiting for a photo that just arrived at p (asset id) next to it.
func (s *Server) attachWaiting(ctx context.Context, u *store.User, l library.Library, p, id string) {
	k, ok := l.(library.SidecarKeeper)
	if !ok || id == "" {
		return
	}
	pairing.Lock()
	defer pairing.Unlock()
	dir := path.Dir(p)
	prefix := strings.TrimSuffix(dir, "/") + "/"
	rows, err := s.store.DB.QueryContext(ctx, `SELECT path FROM inbox_entries WHERE user_id=? AND spool<>'' AND substr(path,1,?)=?`, u.ID, len(prefix), prefix)
	if err != nil {
		s.log.Warn("phone inbox: sidecars waiting", "error", err)
		return
	}
	var waiting []string
	for rows.Next() {
		var sp string
		if rows.Scan(&sp) == nil && path.Dir(sp) == dir && sidecarMatch(path.Base(sp), path.Base(p)) > 0 {
			waiting = append(waiting, sp)
		}
	}
	rows.Close()
	for _, sp := range waiting {
		// the best photo for it: a Live Photo's picture arriving after its video takes it
		if best, err := s.companion(ctx, u.ID, sp); err != nil || best != id {
			continue
		}
		s.attachOne(ctx, u, k, sp, id)
	}
}

// attachOne moves one waiting sidecar (inbox path sp) next to photo id.
func (s *Server) attachOne(ctx context.Context, u *store.User, k library.SidecarKeeper, sp, id string) bool {
	e, err := s.inboxGet(ctx, u.ID, sp)
	if err != nil || e.Spool == "" {
		return false
	}
	file := filepath.Join(s.sidecarSpool(), filepath.FromSlash(e.Spool))
	f, err := os.Open(file)
	if err != nil {
		s.log.Warn("phone inbox: a waiting sidecar is gone", "user", u.Email, "path", sp, "error", err)
		return false
	}
	_, err = k.AddSidecar(ctx, id, path.Base(sp), f)
	f.Close()
	if err != nil {
		s.log.Warn("phone inbox: keep a sidecar with its photo", "user", u.Email, "path", sp, "error", err)
		return false
	}
	spool := e.Spool
	e.SidecarOf, e.Spool = id, ""
	if err := s.inboxPut(ctx, u.ID, *e); err != nil {
		return false // it is in the library and still in the spool: the next look finds it kept already (same bytes)
	}
	_ = os.Remove(file)
	s.log.Info("phone inbox: sidecar kept with its photo", "user", u.Email, "path", sp, "with", id, "was", spool)
	return true
}

// attachSpooled looks again at every waiting sidecar (at start and every
// hour): its photo may have arrived while the app was stopped, or the library
// may have become the Pocket library.
func (s *Server) attachSpooled(ctx context.Context) int {
	done, ok := s.beginWrite()
	if !ok {
		return 0
	}
	defer done()
	rows, err := s.store.DB.QueryContext(ctx, `SELECT user_id, path FROM inbox_entries WHERE spool<>'' ORDER BY user_id`)
	if err != nil {
		return 0
	}
	type item struct {
		uid int64
		p   string
	}
	var all []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.uid, &it.p) == nil {
			all = append(all, it)
		}
	}
	rows.Close()
	n := 0
	var u *store.User
	var k library.SidecarKeeper
	for _, it := range all {
		if u == nil || u.ID != it.uid {
			u, k = nil, nil
			if uu, err := s.store.GetUser(ctx, it.uid); err == nil {
				u = uu
				if l, err := s.library(ctx, u); err == nil {
					k, _ = l.(library.SidecarKeeper)
				}
			}
		}
		if u == nil || k == nil {
			continue
		}
		pairing.Lock()
		if id, err := s.companion(ctx, u.ID, it.p); err == nil && id != "" && s.attachOne(ctx, u, k, it.p, id) {
			n++
		}
		pairing.Unlock()
	}
	return n
}

// davGetSidecar sends a sidecar back (kept with its photo, or waiting in the spool).
func (s *Server) davGetSidecar(w http.ResponseWriter, r *http.Request, u *store.User, e *inboxEntry) {
	var body io.ReadCloser
	var size int64
	switch {
	case e.Spool != "":
		f, err := os.Open(filepath.Join(s.sidecarSpool(), filepath.FromSlash(e.Spool)))
		if err != nil {
			http.Error(w, "the sidecar is gone", http.StatusNotFound)
			return
		}
		st, _ := f.Stat()
		body, size = f, st.Size()
	default:
		l, err := s.library(r.Context(), u)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		k, ok := l.(library.SidecarKeeper)
		if !ok {
			http.Error(w, "this library doesn't keep sidecars", http.StatusNotFound)
			return
		}
		b, n, err := k.OpenSidecar(r.Context(), e.SidecarOf, path.Base(e.Path))
		if err != nil {
			if errors.Is(err, library.ErrNotFound) {
				http.NotFound(w, r)
				return
			}
			s.fail(w, err, "inbox")
			return
		}
		body, size = b, n
	}
	defer body.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(size))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, body)
	}
}

// sweepSpool removes what a stop left in the sidecar spool: half-written
// files (.up-*) after an hour, and files no inbox entry refers to (a stop
// between keeping one and listing it: the phone wasn't told and sends it
// again) after a day.
func (s *Server) sweepSpool(now time.Time) {
	users, _ := os.ReadDir(s.sidecarSpool())
	for _, ud := range users {
		if !ud.IsDir() {
			continue
		}
		dir := filepath.Join(s.sidecarSpool(), ud.Name())
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			fi, err := f.Info()
			if err != nil || fi.IsDir() {
				continue
			}
			age := now.Sub(fi.ModTime())
			if strings.HasPrefix(f.Name(), ".up-") {
				if age > time.Hour {
					_ = os.Remove(filepath.Join(dir, f.Name()))
				}
				continue
			}
			if age < 24*time.Hour {
				continue
			}
			var n int
			if err := s.store.DB.QueryRow(`SELECT COUNT(1) FROM inbox_entries WHERE spool=?`, ud.Name()+"/"+f.Name()).Scan(&n); err == nil && n == 0 {
				_ = os.Remove(filepath.Join(dir, f.Name()))
			}
		}
	}
}
