// Package mover copies a person's library from one driver to another through
// the library interfaces (library.Exporter → library.Importer), in either
// direction: Immich → the Pocket library and the Pocket library → Immich are
// the same code with source and target swapped. Every public ID is kept. It
// never changes the source.
//
// A run makes the target the same as the source: what is missing is copied,
// what changed (favourite, archive, trash, description, rating, albums,
// stacks) is brought up to date, and what is gone from the source is removed
// from the target, but only what a move carried there (the Ledger): a photo
// that was in the target before is never touched. So a run is safe to repeat,
// a run cut off continues where it stopped, and the last run before a switch
// only does what changed since the one before. Its Report compares the two
// sides, counted the same way, and lists every exception: what couldn't be
// carried and why.
package mover

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// Ledger remembers, per library store (Instance), which Pocket IDs a move
// carried there or read from there: those are the library's, and only those
// may be removed from a target when the source no longer has them.
type Ledger interface {
	Has(instance, kind, id string) bool
	Add(ctx context.Context, instance, kind string, ids []string) error
}

// Options tune a run.
type Options struct {
	Workers int // originals copied at once (default 4)
	// LocalPath maps where the source keeps an original to a file on this
	// machine ("" when it can't be read there: then it is read through the API).
	LocalPath func(sourcePath string) string
	// Verify reads every copied original back from the target and checks its
	// SHA-1 (the target's own checksums are always compared).
	Verify   bool
	Log      *slog.Logger
	Progress func(done, total int)
	Status   func(line string) // what the run is doing now
	Ledger   Ledger            // nil: nothing is ever removed from the target
	// AddOnly only copies photos the target doesn't have (photos that reached
	// the old library after a switch): nothing in the target is changed or removed.
	AddOnly bool
	// TempDir is where rendered copies of edited photos are made (default os.TempDir()).
	TempDir string
}

// Exception is one thing that wasn't carried over as it was.
type Exception struct {
	Kind   string `json:"kind"` // asset, live, album, stack, person, face, shared_link, edit, extra
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason"`
}

// Report is one person's move.
type Report struct {
	Person     string             `json:"person"`
	From       string             `json:"from"`
	To         string             `json:"to"`
	Started    string             `json:"started"`
	Took       string             `json:"took"`
	Source     library.MoveCounts `json:"source"`
	Expected   library.MoveCounts `json:"expected"` // the source plus what the move makes (rendered copies of edited photos)
	Target     library.MoveCounts `json:"target"`
	Matches    bool               `json:"matches"`
	Mismatched []string           `json:"mismatched,omitempty"`
	Compared   []string           `json:"compared,omitempty"` // counts left out of the comparison, and why
	Copied     int                `json:"copied"`
	Linked     int                `json:"linked"`
	Skipped    int                `json:"skipped"` // there already (an earlier run)
	Updated    int                `json:"updated"` // there already, brought up to date
	Removed    int                `json:"removed"` // gone from the source, removed from the target
	Duplicates int                `json:"duplicates"`
	Rendered   int                `json:"rendered"` // edited photos given a rendered copy
	Checked    int                `json:"checked"`  // originals whose checksum the target confirmed
	Verified   int                `json:"verified"` // originals read back with the right SHA-1
	Bytes      int64              `json:"bytes"`
	Exceptions []Exception        `json:"exceptions"`
}

func (r *Report) except(kind, id, name, reason string) {
	r.Exceptions = append(r.Exceptions, Exception{Kind: kind, ID: id, Name: name, Reason: reason})
}

// run is one person's move in progress.
type run struct {
	ctx      context.Context
	src, dst library.Library
	im       library.Importer
	o        Options
	r        *Report

	assets []library.ExportAsset
	byID   map[string]*library.ExportAsset
	moved  map[string]string // source ID → the ID that opens it in the target
	copied map[string]bool   // target IDs this run copied in
	want   map[string]bool   // asset IDs the target should have (the source's and rendered copies)
	extra  []library.Stack   // stacks the move makes (a rendered copy on its photo)
	target map[string]library.ExportAsset
}

func (x *run) status(s string) {
	if x.o.Status != nil {
		x.o.Status(s)
	}
	x.o.Log.Info("move: "+s, "person", x.r.Person)
}

// Person moves one person's library from src to dst.
func Person(ctx context.Context, person string, src, dst library.Library, o Options) (*Report, error) {
	ex, ok := src.(library.Exporter)
	if !ok {
		return nil, fmt.Errorf("the %s library can't be read whole", src.Driver())
	}
	im, ok := dst.(library.Importer)
	if !ok {
		return nil, fmt.Errorf("the %s library can't take a library in", dst.Driver())
	}
	if o.Workers <= 0 {
		o.Workers = 4
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	start := time.Now()
	r := &Report{Person: person, From: src.Driver(), To: dst.Driver(), Started: start.UTC().Format(time.RFC3339), Exceptions: []Exception{}}
	x := &run{ctx: ctx, src: src, dst: dst, im: im, o: o, r: r, moved: map[string]string{}, copied: map[string]bool{}, want: map[string]bool{}}

	// ---- read the source ----
	x.status("reading the " + src.Driver() + " library")
	if err := ex.ExportAssets(ctx, func(a library.ExportAsset) error { x.assets = append(x.assets, a); return nil }); err != nil {
		return nil, fmt.Errorf("read the photos: %w", err)
	}
	people, err := ex.ExportPeople(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the people: %w", err)
	}
	albums, err := ex.ExportAlbums(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the albums: %w", err)
	}
	stacks, err := ex.ExportStacks(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the stacks: %w", err)
	}
	// a stack left with one photo (Immich keeps those when the others go) has
	// nothing to stack: it's left out and said so
	kept := stacks[:0]
	for _, st := range stacks {
		if len(st.IDs) < 2 {
			r.except("stack", st.ID, "", "a stack with only one photo in it: nothing to stack, the photo comes on its own")
			continue
		}
		kept = append(kept, st)
	}
	stacks = kept
	links, err := src.SharedLinks(ctx)
	if err != nil {
		links = nil
		if !errors.Is(err, library.ErrNotSupported) {
			r.except("shared_link", "", "", "the shared links couldn't be read: "+err.Error())
		}
	}
	// people a photo's faces point to that the source's list leaves out (Immich
	// lists only people with enough faces): they come along with their names
	listed := map[string]bool{}
	for _, p := range people {
		listed[p.ID] = true
	}
	unassigned := 0
	for _, a := range x.assets {
		unassigned += a.UnassignedFaces
		names := map[string]string{}
		for _, ref := range a.People {
			names[ref.ID] = ref.Name
		}
		for _, f := range a.Faces {
			if f.PersonID != "" && !listed[f.PersonID] {
				listed[f.PersonID] = true
				people = append(people, library.Person{ID: f.PersonID, Name: names[f.PersonID]})
			}
		}
	}
	if unassigned > 0 {
		r.except("face", "", "", fmt.Sprintf("%d faces the source found but put on nobody aren't carried (faces are found again in the new library)", unassigned))
	}
	r.Source = count(x.assets, people, albums, stacks)
	x.byID = map[string]*library.ExportAsset{}
	for i := range x.assets {
		x.byID[x.assets[i].ID] = &x.assets[i]
	}
	if err := x.remember(src.Instance(), albums, stacks, people); err != nil {
		return nil, err
	}
	o.Log.Info("move: source read", "person", person, "assets", len(x.assets), "albums", len(albums), "stacks", len(stacks), "people", len(people))

	// ---- what the target has ----
	if err := x.readTarget(); err != nil {
		return nil, fmt.Errorf("read the target: %w", err)
	}

	// ---- the photos ----
	if err := x.copyAssets(); err != nil {
		return r, err
	}
	x.linkLive()
	if o.AddOnly {
		for id := range x.target {
			x.want[id] = true
		}
	} else {
		x.edits()
	}
	if err := x.carried(library.KindAsset, x.movedIDs()); err != nil {
		return r, err
	}
	if !o.AddOnly {
		x.removeGone()
		x.status("albums and stacks")
		x.syncAlbums(albums)
		x.syncStacks(append(stacks, x.extra...))
	}

	// ---- the target's own work, then everything brought up to date ----
	if s, ok := dst.(library.Settler); ok && len(x.copied) > 0 {
		x.status("waiting for " + dst.Driver() + " to make pictures and find faces")
		if err := s.Settle(ctx, x.status); err != nil {
			return r, fmt.Errorf("waiting for the target: %w", err)
		}
	}
	if err := x.readTarget(); err != nil {
		return r, fmt.Errorf("read the target again: %w", err)
	}
	if !o.AddOnly {
		x.status("bringing favourites, archive, trash and descriptions up to date")
		x.syncState()
		x.people(people)
		x.sharedLinks(links)
	}

	// ---- check ----
	x.status("checking")
	x.checkSums()
	if o.Verify {
		r.Verified = x.verify()
	}
	if err := x.counts(); err != nil {
		return r, err
	}
	r.Took = time.Since(start).Round(time.Second).String()
	return r, nil
}

// remember writes down what the source holds (it is the library's, in that store).
func (x *run) remember(inst string, albums []library.ExportAlbum, stacks []library.Stack, people []library.Person) error {
	if x.o.Ledger == nil {
		return nil
	}
	ids := make([]string, 0, len(x.assets))
	for _, a := range x.assets {
		ids = append(ids, a.ID)
	}
	if err := x.o.Ledger.Add(x.ctx, inst, library.KindAsset, ids); err != nil {
		return err
	}
	var al, st, pe []string
	for _, a := range albums {
		al = append(al, a.ID)
	}
	for _, s := range stacks {
		st = append(st, s.ID)
	}
	for _, p := range people {
		pe = append(pe, p.ID)
	}
	if err := x.o.Ledger.Add(x.ctx, inst, library.KindAlbum, al); err != nil {
		return err
	}
	if err := x.o.Ledger.Add(x.ctx, inst, library.KindStack, st); err != nil {
		return err
	}
	return x.o.Ledger.Add(x.ctx, inst, library.KindPerson, pe)
}

func (x *run) carried(kind string, ids []string) error {
	if x.o.Ledger == nil || len(ids) == 0 {
		return nil
	}
	return x.o.Ledger.Add(x.ctx, x.dst.Instance(), kind, ids)
}

func (x *run) owned(kind, id string) bool {
	return x.o.Ledger != nil && x.o.Ledger.Has(x.dst.Instance(), kind, id)
}

func (x *run) movedIDs() []string {
	out := make([]string, 0, len(x.moved))
	for _, id := range x.moved {
		out = append(out, id)
	}
	return out
}

// readTarget reads what the target holds of the person's (without faces when it can).
func (x *run) readTarget() error {
	x.target = map[string]library.ExportAsset{}
	visit := func(a library.ExportAsset) error { x.target[a.ID] = a; return nil }
	if le, ok := x.dst.(library.LightExporter); ok {
		return le.ExportAssetsLight(x.ctx, visit)
	}
	if ex, ok := x.dst.(library.Exporter); ok {
		return ex.ExportAssets(x.ctx, visit)
	}
	return nil
}

func (x *run) copyAssets() error {
	r, o := x.r, x.o
	var todo []*library.ExportAsset
	for i := range x.assets {
		a := &x.assets[i]
		if t, ok := x.target[a.ID]; ok {
			x.moved[a.ID] = t.ID
			x.want[a.ID] = true
			r.Skipped++
			continue
		}
		switch {
		case a.Locked:
			r.except("asset", a.ID, a.Name, "in a locked folder: it needs the person's PIN and isn't moved")
			continue
		case a.Offline:
			r.except("asset", a.ID, a.Name, "the source can't reach its file (offline)")
			continue
		case len(a.Checksum) != 40:
			r.except("asset", a.ID, a.Name, "the source has no checksum for it")
			continue
		}
		x.want[a.ID] = true
		todo = append(todo, a)
	}
	if len(todo) == 0 {
		return nil
	}
	x.status(fmt.Sprintf("copying %d photos and videos", len(todo)))
	jobs := make(chan *library.ExportAsset)
	var mu sync.Mutex
	var done atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < o.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for a := range jobs {
				res, err := x.im.ImportAsset(x.ctx, *a, opener(x.ctx, x.src, a, o.LocalPath))
				mu.Lock()
				switch {
				case err != nil:
					r.except("asset", a.ID, a.Name, err.Error())
				default:
					x.moved[a.ID] = res.ID
					x.want[res.ID] = true
					switch {
					case res.Skipped:
						r.Skipped++
					case res.Duplicate:
						r.Duplicates++
						r.except("asset", a.ID, a.Name, "the same file is in the library already as "+res.ID+": this ID now opens it")
					case res.Linked:
						r.Linked++
						x.copied[res.ID] = true
					default:
						r.Copied++
						x.copied[res.ID] = true
					}
					r.Bytes += res.Bytes
				}
				mu.Unlock()
				if n := int(done.Add(1)); o.Progress != nil {
					o.Progress(n, len(todo))
				}
			}
		}()
	}
	for _, a := range todo {
		select {
		case jobs <- a:
		case <-x.ctx.Done():
		}
		if x.ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()
	return x.ctx.Err()
}

// linkLive pairs every Live Photo whose two parts are in the target.
func (x *run) linkLive() {
	r := x.r
	parts := map[string]bool{}
	for _, a := range x.assets {
		if a.LiveVideoID == "" {
			continue
		}
		parts[a.LiveVideoID] = true
		pic, ok := x.moved[a.ID]
		if !ok {
			continue
		}
		vid, ok := x.moved[a.LiveVideoID]
		if !ok {
			if _, known := x.byID[a.LiveVideoID]; !known {
				r.except("live", a.ID, a.Name, "its moving part isn't in the source library")
			}
			continue
		}
		if t, ok := x.target[pic]; ok && t.LiveVideoID == vid {
			continue
		}
		if err := x.im.LinkLive(x.ctx, pic, vid); err != nil {
			r.except("live", a.ID, a.Name, err.Error())
		}
	}
	for _, a := range x.assets {
		if a.Hidden && !parts[a.ID] {
			r.except("live", a.ID, a.Name, "a hidden video no picture points to: it shows in the timeline in the new library")
		}
	}
}

// removeGone removes from the target what a move carried there that the
// source no longer has (deleted for good since); what was there on its own stays.
func (x *run) removeGone() {
	parts := map[string]bool{} // moving parts of photos the target keeps
	for id := range x.want {
		if t, ok := x.target[id]; ok && t.LiveVideoID != "" {
			parts[t.LiveVideoID] = true
		}
	}
	var gone []string
	extra := 0
	for id := range x.target {
		if x.want[id] || parts[id] {
			continue
		}
		if x.owned(library.KindAsset, id) {
			gone = append(gone, id)
		} else {
			extra++
		}
	}
	if extra > 0 {
		x.r.except("extra", "", "", fmt.Sprintf("%d photos were in the %s library before the move and aren't in this one: they stay there", extra, x.dst.Driver()))
	}
	sort.Strings(gone)
	for start := 0; start < len(gone); start += 200 {
		chunk := gone[start:min(start+200, len(gone))]
		if err := x.dst.Trash(x.ctx, chunk, true); err != nil {
			x.r.except("asset", "", "", fmt.Sprintf("%d photos deleted from the source couldn't be removed from the target: %v", len(chunk), err))
			continue
		}
		x.r.Removed += len(chunk)
		for _, id := range chunk {
			delete(x.target, id)
		}
	}
}

// ---- viewer edits ----

func (x *run) edits() {
	feats, _ := x.dst.Features(x.ctx)
	appliesEdits := feats.On("viewer_edits")
	keeper, keeps := x.dst.(library.EditKeeper)
	srcKeeper, _ := x.src.(library.EditKeeper)
	for i := range x.assets {
		a := &x.assets[i]
		if !a.Edited {
			continue
		}
		id, ok := x.moved[a.ID]
		if !ok {
			continue
		}
		var edits []library.Edit
		var err error
		if srcKeeper != nil {
			edits, err = srcKeeper.KeptEdits(x.ctx, a.ID)
		} else {
			edits, err = x.src.Edits(x.ctx, a.ID)
		}
		if err != nil {
			x.r.except("edit", a.ID, a.Name, "its viewer edits couldn't be read: "+err.Error())
			continue
		}
		if len(edits) == 0 {
			continue
		}
		switch {
		case appliesEdits:
			if err := x.dst.SetEdits(x.ctx, id, edits); err != nil {
				x.r.except("edit", a.ID, a.Name, "its viewer edits couldn't be put back: "+err.Error())
			}
		case keeps && srcKeeper != nil:
			// kept as instructions on both sides: the rendered copy is a photo of its own
			if err := keeper.KeepEdits(x.ctx, id, edits); err != nil {
				x.r.except("edit", a.ID, a.Name, "its viewer edits couldn't be kept: "+err.Error())
			}
		case keeps:
			if err := x.render(a, id, edits, keeper); err != nil {
				x.r.except("edit", a.ID, a.Name, "the edited picture couldn't be made: "+err.Error()+" (the original moved; the edits are kept)")
			}
		default:
			x.r.except("edit", a.ID, a.Name, "has viewer edits: the original moved, the edits stay behind")
		}
	}
}

// render brings an edited photo's edited picture over as a photo of its own,
// stacked on top of the original, and keeps the edits as instructions.
func (x *run) render(a *library.ExportAsset, id string, edits []library.Edit, keeper library.EditKeeper) error {
	if err := keeper.KeepEdits(x.ctx, id, edits); err != nil {
		return err
	}
	rid := DerivedID(a.ID, "edited")
	x.want[rid] = true
	if _, ok := x.target[rid]; ok {
		x.moved[rid] = rid
	} else {
		m, err := x.src.Media(x.ctx, a.ID, library.MediaFullsize, library.MediaOptions{Edited: true})
		if err != nil {
			return err
		}
		f, err := os.CreateTemp(x.o.TempDir, "pocket-move-edited-*.jpg")
		if err != nil {
			m.Body.Close()
			return err
		}
		defer os.Remove(f.Name())
		h := sha1.New()
		var rd io.Reader = m.Body
		if m.Content != nil {
			rd = m.Content
		}
		_, err = io.Copy(io.MultiWriter(f, h), rd)
		m.Body.Close()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		base := strings.TrimSuffix(a.Name, filepath.Ext(a.Name))
		ea := library.ExportAsset{Asset: library.Asset{ID: rid, Kind: "image", Mime: "image/jpeg", Name: base + "-edited.jpg",
			TakenAt: a.TakenAt, Taken: a.Taken, AddedAt: a.AddedAt, Favorite: a.Favorite, Archived: a.Archived, Place: a.Place, Camera: a.Camera,
			Description: a.Description}, Checksum: hex.EncodeToString(h.Sum(nil)), FileModified: a.FileModified}
		path := f.Name()
		res, err := x.im.ImportAsset(x.ctx, ea, func() (io.ReadCloser, string, error) {
			rf, err := os.Open(path)
			return rf, "", err
		})
		if err != nil {
			return err
		}
		x.want[res.ID] = true
		x.moved[rid] = res.ID
		x.copied[res.ID] = true
		x.r.Rendered++
	}
	if a.StackID != "" {
		x.r.except("edit", a.ID, a.Name, "its edited picture came over as a photo of its own: the original is in a stack already")
		return nil
	}
	x.extra = append(x.extra, library.Stack{ID: DerivedID(a.ID, "edited-stack"), PrimaryID: rid, IDs: []string{rid, a.ID}})
	return nil
}

// DerivedID is a Pocket ID made from another and a word, the same every time
// (a rendered copy made by one run is found by the next).
func DerivedID(id, what string) string {
	h := sha1.Sum([]byte("pocket-photos:" + strings.ToLower(id) + ":" + what))
	h[6] = (h[6] & 0x0f) | 0x50 // version 5
	h[8] = (h[8] & 0x3f) | 0x80 // RFC 4122 variant
	s := hex.EncodeToString(h[:16])
	return s[0:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32]
}

// ---- albums and stacks ----

func (x *run) mapIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if m, ok := x.moved[id]; ok {
			out = append(out, m)
		} else {
			out = append(out, id)
		}
	}
	return out
}

func (x *run) syncAlbums(albums []library.ExportAlbum) {
	r := x.r
	wantAl := map[string]bool{}
	var carried []string
	for _, al := range albums {
		wantAl[al.ID] = true
		al.AssetIDs = x.mapIDs(al.AssetIDs)
		problems, err := x.im.ImportAlbum(x.ctx, al)
		if err != nil {
			r.except("album", al.ID, al.Name, err.Error())
			continue
		}
		carried = append(carried, al.ID)
		for _, p := range problems {
			r.except("album", al.ID, al.Name, p)
		}
	}
	_ = x.carried(library.KindAlbum, carried)
	ex, ok := x.dst.(library.Exporter)
	if !ok {
		return
	}
	have, err := ex.ExportAlbums(x.ctx)
	if err != nil {
		r.except("album", "", "", "the target's albums couldn't be read: "+err.Error())
		return
	}
	extra := 0
	for _, al := range have {
		if wantAl[al.ID] {
			continue
		}
		if x.owned(library.KindAlbum, al.ID) {
			if err := x.dst.DeleteAlbum(x.ctx, al.ID); err != nil {
				r.except("album", al.ID, al.Name, "deleted in the source but couldn't be removed from the target: "+err.Error())
			}
			continue
		}
		extra++
	}
	if extra > 0 {
		r.except("extra", "", "", fmt.Sprintf("%d albums were in the %s library before the move: they stay there", extra, x.dst.Driver()))
	}
}

func (x *run) syncStacks(stacks []library.Stack) {
	r := x.r
	wantSt := map[string]bool{}
	var carried []string
	for _, st := range stacks {
		wantSt[st.ID] = true
		st.IDs = x.mapIDs(st.IDs)
		st.PrimaryID = x.mapIDs([]string{st.PrimaryID})[0]
		problems, err := x.im.ImportStack(x.ctx, st)
		if err != nil {
			r.except("stack", st.ID, "", err.Error())
			continue
		}
		carried = append(carried, st.ID)
		for _, p := range problems {
			r.except("stack", st.ID, "", p)
		}
	}
	_ = x.carried(library.KindStack, carried)
	ex, ok := x.dst.(library.Exporter)
	if !ok {
		return
	}
	have, err := ex.ExportStacks(x.ctx)
	if err != nil {
		r.except("stack", "", "", "the target's stacks couldn't be read: "+err.Error())
		return
	}
	for _, st := range have {
		if !wantSt[st.ID] && x.owned(library.KindStack, st.ID) {
			if err := x.dst.Unstack(x.ctx, st.ID); err != nil {
				r.except("stack", st.ID, "", "unstacked in the source but couldn't be unstacked in the target: "+err.Error())
			}
		}
	}
}

// ---- favourites, archive, trash, description, rating, place ----

type placeSetter interface {
	SetPlace(ctx context.Context, id string, lat, lon float64) error
}

func (x *run) syncState() {
	r := x.r
	var fav, unfav, arch, unarch, trash, restore []string
	changed := map[string]bool{}
	ps, canPlace := x.dst.(placeSetter)
	for _, a := range x.assets {
		id, ok := x.moved[a.ID]
		if !ok || a.Hidden {
			continue // a Live Photo's moving part follows its picture
		}
		t, ok := x.target[id]
		if !ok || id != a.ID && x.byID[id] != nil {
			continue // a duplicate follows the photo it opens
		}
		if a.Favorite != t.Favorite {
			if a.Favorite {
				fav = append(fav, id)
			} else {
				unfav = append(unfav, id)
			}
			changed[id] = true
		}
		if a.Archived != t.Archived {
			if a.Archived {
				arch = append(arch, id)
			} else {
				unarch = append(unarch, id)
			}
			changed[id] = true
		}
		if a.Trashed != t.Trashed {
			if a.Trashed {
				trash = append(trash, id)
			} else {
				restore = append(restore, id)
			}
			changed[id] = true
		}
		var p library.Patch
		if a.Description != t.Description {
			d := a.Description
			p.Description = &d
		}
		if a.Rating != t.Rating {
			rt := a.Rating
			p.Rating = &rt
		}
		if p.Description != nil || p.Rating != nil {
			if _, err := x.dst.UpdateAsset(x.ctx, id, p); err != nil {
				r.except("asset", a.ID, a.Name, "its description or rating couldn't be set: "+err.Error())
			}
			changed[id] = true
		}
		if canPlace && a.Place != nil && a.Place.Lat != nil && a.Place.Lon != nil && (t.Place == nil || t.Place.Lat == nil) {
			if err := ps.SetPlace(x.ctx, id, *a.Place.Lat, *a.Place.Lon); err != nil {
				r.except("asset", a.ID, a.Name, "its place couldn't be set: "+err.Error())
			}
			changed[id] = true
		}
	}
	yes, no := true, false
	apply := func(ids []string, p library.Patch, what string) {
		for start := 0; start < len(ids); start += 500 {
			if err := x.dst.UpdateAssets(x.ctx, ids[start:min(start+500, len(ids))], p); err != nil {
				r.except("asset", "", "", fmt.Sprintf("%d photos couldn't be %s: %v", len(ids), what, err))
			}
		}
	}
	apply(fav, library.Patch{Favorite: &yes}, "made favourites")
	apply(unfav, library.Patch{Favorite: &no}, "taken out of favourites")
	apply(arch, library.Patch{Archived: &yes}, "archived")
	apply(unarch, library.Patch{Archived: &no}, "taken out of the archive")
	for start := 0; start < len(trash); start += 500 {
		if err := x.dst.Trash(x.ctx, trash[start:min(start+500, len(trash))], false); err != nil {
			r.except("asset", "", "", fmt.Sprintf("%d photos couldn't be put in the trash: %v", len(trash), err))
		}
	}
	if len(restore) > 0 {
		if err := x.dst.Restore(x.ctx, restore); err != nil {
			r.except("asset", "", "", fmt.Sprintf("%d photos couldn't be taken out of the trash: %v", len(restore), err))
		}
	}
	for id := range changed {
		if !x.copied[id] {
			r.Updated++
		}
	}
	if len(changed) > 0 {
		_ = x.readTarget()
	}
}

// ---- people ----

func (x *run) people(people []library.Person) {
	r := x.r
	if fm, ok := x.dst.(library.FaceMatcher); ok {
		byPerson := map[string]*library.FaceMatch{}
		var order []string
		for _, p := range people {
			byPerson[p.ID] = &library.FaceMatch{Person: p, Faces: map[string][]library.ExportFace{}}
			order = append(order, p.ID)
		}
		for _, a := range x.assets {
			id, ok := x.moved[a.ID]
			if !ok {
				continue
			}
			for _, f := range a.Faces {
				if m := byPerson[f.PersonID]; m != nil {
					m.Faces[id] = append(m.Faces[id], f)
				}
			}
		}
		var list []library.FaceMatch
		for _, id := range order {
			if m := byPerson[id]; len(m.Faces) > 0 || m.Person.Name != "" {
				list = append(list, *m)
			}
		}
		if len(list) == 0 {
			return
		}
		x.status("putting people back on the faces " + x.dst.Driver() + " found")
		problems, err := fm.MatchPeople(x.ctx, list)
		if err != nil {
			r.except("person", "", "", "the people couldn't be put back: "+err.Error())
		}
		for _, p := range problems {
			r.except("face", "", "", p)
		}
		return
	}
	for _, p := range people {
		if err := x.im.ImportPerson(x.ctx, p); err != nil {
			r.except("person", p.ID, p.Name, err.Error())
		}
	}
	for _, a := range x.assets {
		if len(a.Faces) == 0 {
			continue
		}
		if id, ok := x.moved[a.ID]; ok {
			if err := x.im.ImportFaces(x.ctx, id, a.Faces); err != nil {
				r.except("face", a.ID, a.Name, err.Error())
			}
		}
	}
}

func (x *run) sharedLinks(links []library.SharedLink) {
	if len(links) == 0 {
		return
	}
	li, ok := x.dst.(library.SharedLinkImporter)
	feats, _ := x.dst.Features(x.ctx)
	for _, l := range links {
		switch {
		case !feats.On("shared_links"):
			x.r.except("shared_link", l.ID, l.Label, "not carried over: the "+x.dst.Driver()+" library has no shared links")
			continue
		case !ok:
			// the address can't stay the same (another host, another key): made again by hand, it is a new address anyway
			x.r.except("shared_link", l.ID, l.Label, "not carried over: make it again in the "+x.dst.Driver()+" library (Share on the album or photos); its address changes")
			continue
		}
		if err := li.ImportSharedLink(x.ctx, l); err != nil {
			x.r.except("shared_link", l.ID, l.Label, "not carried over: "+err.Error())
			continue
		}
		x.r.except("shared_link", l.ID, l.Label, "made again: people it was sent to need its new address")
	}
}

// ---- checks ----

// checkSums compares the target's own checksum of every original with the source's.
func (x *run) checkSums() {
	for _, a := range x.assets {
		id, ok := x.moved[a.ID]
		if !ok || id != a.ID && x.byID[id] != nil {
			continue // not moved, or a duplicate (the photo it opens is checked on its own)
		}
		t, ok := x.target[id]
		if !ok {
			x.r.except("asset", a.ID, a.Name, "isn't in the target after the move")
			continue
		}
		if t.Checksum == "" {
			continue
		}
		if !strings.EqualFold(t.Checksum, a.Checksum) {
			x.r.except("asset", a.ID, a.Name, "the target's original doesn't match the source's checksum")
			continue
		}
		x.r.Checked++
	}
}

// opener reads an original: from this machine's disk when the source's file is
// reachable here (then it may be hard-linked), else through the library's API.
func opener(ctx context.Context, src library.Library, a *library.ExportAsset, local func(string) string) func() (io.ReadCloser, string, error) {
	return func() (io.ReadCloser, string, error) {
		if local != nil && a.SourcePath != "" {
			if p := local(a.SourcePath); p != "" {
				if f, err := os.Open(p); err == nil {
					return f, p, nil
				}
			}
		}
		m, err := src.Media(ctx, a.ID, library.MediaOriginal, library.MediaOptions{})
		if err != nil {
			return nil, "", err
		}
		if m.Body == nil {
			return nil, "", errors.New("the source gave no file")
		}
		if m.Status != 0 && m.Status != 200 {
			m.Body.Close()
			return nil, "", fmt.Errorf("the source answered %d for the original", m.Status)
		}
		if m.Content != nil {
			return struct {
				io.Reader
				io.Closer
			}{m.Content, m.Body}, "", nil
		}
		return m.Body, "", nil
	}
}

func (x *run) verify() int {
	var ids []string
	for src, id := range x.moved {
		if x.byID[src] == nil || id != src && x.byID[id] != nil {
			continue
		}
		if _, ok := x.target[id]; ok {
			ids = append(ids, src)
		}
	}
	sort.Strings(ids)
	var ok atomic.Int64
	var mu sync.Mutex
	ch := make(chan string)
	var wg sync.WaitGroup
	for w := 0; w < x.o.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for src := range ch {
				a := x.byID[src]
				m, err := x.dst.Media(x.ctx, x.moved[src], library.MediaOriginal, library.MediaOptions{})
				if err != nil {
					mu.Lock()
					x.r.except("asset", src, a.Name, "can't read the copied original: "+err.Error())
					mu.Unlock()
					continue
				}
				h := sha1.New()
				var rd io.Reader = m.Body
				if m.Content != nil {
					rd = m.Content
				}
				_, err = io.Copy(h, rd)
				m.Body.Close()
				if sum := hex.EncodeToString(h.Sum(nil)); err != nil || sum != a.Checksum {
					mu.Lock()
					x.r.except("asset", src, a.Name, "the copied original doesn't match the source's checksum")
					mu.Unlock()
					continue
				}
				ok.Add(1)
			}
		}()
	}
	for _, id := range ids {
		if x.ctx.Err() != nil {
			break
		}
		ch <- id
	}
	close(ch)
	wg.Wait()
	return int(ok.Load())
}

// counts counts the target the way the source was counted and compares them.
func (x *run) counts() error {
	r := x.r
	exp := r.Source
	for range x.extra {
		exp.Stacks++
		exp.StackPhotos += 2
	}
	for id := range x.want {
		if _, src := x.byID[id]; src {
			continue
		}
		if t, ok := x.target[id]; ok && !x.o.AddOnly {
			exp.Assets++
			exp.Images++
			if t.Favorite {
				exp.Favorites++
			}
			if t.Archived {
				exp.Archived++
			}
			if t.Place != nil && t.Place.Lat != nil {
				exp.Located++
			}
		}
	}
	r.Expected = exp
	if mc, ok := x.dst.(library.MoveCounter); ok {
		c, err := mc.MoveCounts(x.ctx)
		if err != nil {
			return err
		}
		r.Target = c
	} else if ex, ok := x.dst.(library.Exporter); ok {
		var tAssets []library.ExportAsset
		for _, a := range x.target {
			tAssets = append(tAssets, a)
		}
		tAlbums, err := ex.ExportAlbums(x.ctx)
		if err != nil {
			return err
		}
		tStacks, err := ex.ExportStacks(x.ctx)
		if err != nil {
			return err
		}
		tPeople, err := ex.ExportPeople(x.ctx)
		if err != nil {
			return err
		}
		r.Target = count(tAssets, tPeople, tAlbums, tStacks)
	} else {
		return nil
	}
	if x.o.AddOnly {
		r.Compared = append(r.Compared, "only new photos were brought over: the counts aren't compared")
		r.Matches = true
		return nil
	}
	skip := map[string]bool{}
	if _, ok := x.dst.(library.FaceMatcher); ok {
		// the target finds faces itself: its faces and unnamed people are its own
		skip["faces"], skip["people"] = true, true
		r.Compared = append(r.Compared, "faces and people: "+x.dst.Driver()+" finds faces itself (named people are compared)")
	}
	if r.Target.Located > exp.Located {
		r.Compared = append(r.Compared, fmt.Sprintf("places: %s found %d more in the files", x.dst.Driver(), r.Target.Located-exp.Located))
	}
	r.Mismatched = compare(exp, r.Target, skip)
	r.Matches = len(r.Mismatched) == 0
	return nil
}

// count counts the source the way the target counts itself.
func count(assets []library.ExportAsset, people []library.Person, albums []library.ExportAlbum, stacks []library.Stack) library.MoveCounts {
	var c library.MoveCounts
	// a hidden video no picture points to comes out in the timeline (an exception says so)
	pointed := map[string]bool{}
	for _, a := range assets {
		if a.LiveVideoID != "" {
			pointed[a.LiveVideoID] = true
		}
	}
	for _, a := range assets {
		c.Assets++
		if a.Kind == "video" {
			c.Videos++
		} else {
			c.Images++
		}
		if a.Hidden && pointed[a.ID] {
			c.LiveParts++
		}
		if a.LiveVideoID != "" {
			c.LivePairs++
		}
		if a.Archived {
			c.Archived++
		}
		if a.Trashed {
			c.Trashed++
		}
		if a.Favorite {
			c.Favorites++
		}
		if a.Place != nil && a.Place.Lat != nil {
			c.Located++
		}
		c.Faces += len(a.Faces)
		c.Bytes += a.Size
	}
	for _, p := range people {
		c.People++
		if p.Name != "" {
			c.NamedPeople++
		}
	}
	for _, al := range albums {
		c.Albums++
		c.AlbumPhotos += len(al.AssetIDs)
		for _, m := range al.Members {
			if m.Role != "owner" {
				c.AlbumMembers++
			}
		}
	}
	for _, s := range stacks {
		c.Stacks++
		c.StackPhotos += len(s.IDs)
	}
	return c
}

// compare lists the counts that differ. Bytes are left out: a source may not
// know every file's size (the target counts what it wrote).
func compare(a, b library.MoveCounts, skip map[string]bool) []string {
	var out []string
	check := func(name string, x, y int) {
		if x != y && !skip[name] {
			out = append(out, fmt.Sprintf("%s: source %d, target %d", name, x, y))
		}
	}
	check("assets", a.Assets, b.Assets)
	check("images", a.Images, b.Images)
	check("videos", a.Videos, b.Videos)
	check("live_parts", a.LiveParts, b.LiveParts)
	check("live_pairs", a.LivePairs, b.LivePairs)
	check("archived", a.Archived, b.Archived)
	check("trashed", a.Trashed, b.Trashed)
	check("favorites", a.Favorites, b.Favorites)
	// a target that reads places from the files may find one the source hadn't read yet: only fewer is lost
	if b.Located < a.Located && !skip["located"] {
		out = append(out, fmt.Sprintf("located: source %d, target %d", a.Located, b.Located))
	}
	check("albums", a.Albums, b.Albums)
	check("album_photos", a.AlbumPhotos, b.AlbumPhotos)
	check("album_members", a.AlbumMembers, b.AlbumMembers)
	check("stacks", a.Stacks, b.Stacks)
	check("stack_photos", a.StackPhotos, b.StackPhotos)
	// a target that finds faces itself (the Pocket library with its ML add-on) may
	// already have found more while the copy ran: only fewer is lost. Named people
	// are carried, not found, so they must match.
	atLeast := func(name string, x, y int) {
		if y < x && !skip[name] {
			out = append(out, fmt.Sprintf("%s: source %d, target %d", name, x, y))
		}
	}
	atLeast("people", a.People, b.People)
	check("named_people", a.NamedPeople, b.NamedPeople)
	atLeast("faces", a.Faces, b.Faces)
	return out
}

// ErrNoTarget is returned when a dry run is asked to write into the live library.
var ErrNoTarget = errors.New("a dry run writes into its own copy, never the install's library")
