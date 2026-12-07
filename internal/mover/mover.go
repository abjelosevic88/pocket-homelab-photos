// Package mover copies a person's library from one driver to another through
// the library interfaces (library.Exporter → library.Importer): Immich → the
// Pocket library now, the other way with the same code once Immich can import.
// Every public ID is kept. It never changes the source.
//
// A run is safe to repeat: what an earlier run brought is skipped, so a run cut
// off continues where it stopped. Its Report compares the two sides, counted
// the same way, and lists every exception: what couldn't be carried and why.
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
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// Options tune a run.
type Options struct {
	Workers int // originals copied at once (default 4)
	// LocalPath maps where the source keeps an original to a file on this
	// machine ("" when it can't be read there: then it is read through the API).
	LocalPath func(sourcePath string) string
	// Verify reads every original back from the target and checks its SHA-1.
	Verify   bool
	Log      *slog.Logger
	Progress func(done, total int)
}

// Exception is one thing that wasn't carried over as it was.
type Exception struct {
	Kind   string `json:"kind"` // asset, live, album, stack, person, face, shared_link, edit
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
	Target     library.MoveCounts `json:"target"`
	Matches    bool               `json:"matches"`
	Mismatched []string           `json:"mismatched,omitempty"`
	Copied     int                `json:"copied"`
	Linked     int                `json:"linked"`
	Skipped    int                `json:"skipped"` // there from an earlier run
	Duplicates int                `json:"duplicates"`
	Verified   int                `json:"verified"` // originals read back with the right SHA-1
	Bytes      int64              `json:"bytes"`
	Exceptions []Exception        `json:"exceptions"`
}

func (r *Report) except(kind, id, name, reason string) {
	r.Exceptions = append(r.Exceptions, Exception{Kind: kind, ID: id, Name: name, Reason: reason})
}

// Person moves one person's library from src to dst.
func Person(ctx context.Context, person string, src, dst library.Library, o Options) (*Report, error) {
	ex, ok := src.(library.Exporter)
	if !ok {
		return nil, fmt.Errorf("the %s library can't be read whole yet", src.Driver())
	}
	im, ok := dst.(library.Importer)
	if !ok {
		return nil, fmt.Errorf("the %s library can't take a library in yet", dst.Driver())
	}
	if o.Workers <= 0 {
		o.Workers = 4
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	start := time.Now()
	r := &Report{Person: person, From: src.Driver(), To: dst.Driver(), Started: start.UTC().Format(time.RFC3339), Exceptions: []Exception{}}

	// ---- read the source ----
	var assets []library.ExportAsset
	if err := ex.ExportAssets(ctx, func(a library.ExportAsset) error { assets = append(assets, a); return nil }); err != nil {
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
		r.except("shared_link", "", "", "the shared links couldn't be read: "+err.Error())
	}
	// people a photo's faces point to that the source's list leaves out (Immich
	// lists only people with enough faces): they come along with their names
	listed := map[string]bool{}
	for _, p := range people {
		listed[p.ID] = true
	}
	unassigned := 0
	for _, a := range assets {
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
		r.except("face", "", "", fmt.Sprintf("%d faces the source found but put on nobody aren't carried (the ML add-on finds faces again)", unassigned))
	}
	r.Source = count(assets, people, albums, stacks)
	o.Log.Info("move: source read", "person", person, "assets", len(assets), "albums", len(albums), "stacks", len(stacks), "people", len(people))

	// ---- the photos ----
	byID := map[string]*library.ExportAsset{}
	for i := range assets {
		byID[assets[i].ID] = &assets[i]
	}
	type job struct{ a *library.ExportAsset }
	jobs := make(chan job)
	var mu sync.Mutex
	var done atomic.Int64
	moved := map[string]string{} // source ID → the ID that opens it in the target
	var wg sync.WaitGroup
	for w := 0; w < o.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				a := j.a
				res, err := im.ImportAsset(ctx, *a, opener(ctx, src, a, o.LocalPath))
				mu.Lock()
				switch {
				case err != nil:
					r.except("asset", a.ID, a.Name, err.Error())
				default:
					moved[a.ID] = res.ID
					switch {
					case res.Skipped:
						r.Skipped++
					case res.Duplicate:
						r.Duplicates++
						r.except("asset", a.ID, a.Name, "the same file is in the library already as "+res.ID+": this ID now opens it")
					case res.Linked:
						r.Linked++
					default:
						r.Copied++
					}
					r.Bytes += res.Bytes
				}
				mu.Unlock()
				if n := int(done.Add(1)); o.Progress != nil {
					o.Progress(n, len(assets))
				}
			}
		}()
	}
	for i := range assets {
		a := &assets[i]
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
		select {
		case jobs <- job{a}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return r, err
	}

	// ---- what belongs together: Live Photos, viewer edits ----
	parts := map[string]bool{}
	for _, a := range assets {
		if a.LiveVideoID == "" {
			continue
		}
		parts[a.LiveVideoID] = true
		if _, ok := moved[a.ID]; !ok {
			continue
		}
		if _, ok := moved[a.LiveVideoID]; !ok {
			if _, known := byID[a.LiveVideoID]; !known {
				r.except("live", a.ID, a.Name, "its moving part isn't in the source library")
			}
			continue
		}
		if err := im.LinkLive(ctx, moved[a.ID], moved[a.LiveVideoID]); err != nil {
			r.except("live", a.ID, a.Name, err.Error())
		}
	}
	for _, a := range assets {
		if a.Hidden && !parts[a.ID] {
			r.except("live", a.ID, a.Name, "a hidden video no picture points to: it shows in the timeline in the new library")
		}
		if a.Edited {
			r.except("edit", a.ID, a.Name, "has viewer edits: the original is moved, the edits stay behind (the Pocket library has no viewer edits yet)")
		}
	}

	// ---- people and their faces ----
	for _, p := range people {
		if err := im.ImportPerson(ctx, p); err != nil {
			r.except("person", p.ID, p.Name, err.Error())
		}
	}
	for _, a := range assets {
		if len(a.Faces) == 0 {
			continue
		}
		if id, ok := moved[a.ID]; ok {
			if err := im.ImportFaces(ctx, id, a.Faces); err != nil {
				r.except("face", a.ID, a.Name, err.Error())
			}
		}
	}

	// ---- albums, stacks, shared links ----
	for _, al := range albums {
		problems, err := im.ImportAlbum(ctx, al)
		if err != nil {
			r.except("album", al.ID, al.Name, err.Error())
		}
		for _, p := range problems {
			r.except("album", al.ID, al.Name, p)
		}
	}
	for _, st := range stacks {
		problems, err := im.ImportStack(ctx, st)
		if err != nil {
			r.except("stack", st.ID, "", err.Error())
		}
		for _, p := range problems {
			r.except("stack", st.ID, "", p)
		}
	}
	for _, l := range links {
		if _, err := dst.CreateSharedLink(ctx, library.SharedLinkInput{AlbumID: l.AlbumID, IDs: l.IDs, Label: l.Label, ExpiresAt: l.ExpiresAt,
			AllowDownload: l.AllowDownload, ShowMetadata: l.ShowMetadata}); err != nil {
			r.except("shared_link", l.ID, l.Label, "not carried over: "+err.Error())
		}
	}

	// ---- check: read every original back, count the target ----
	if o.Verify {
		ids := make([]string, 0, len(moved))
		for src, id := range moved {
			if src == id {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		r.Verified = verify(ctx, dst, ids, byID, r, o)
	}
	if mc, ok := dst.(library.MoveCounter); ok {
		if r.Target, err = mc.MoveCounts(ctx); err != nil {
			return r, err
		}
		r.Mismatched = compare(r.Source, r.Target)
		r.Matches = len(r.Mismatched) == 0
	}
	r.Took = time.Since(start).Round(time.Second).String()
	return r, nil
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
		if m.Status != 0 && m.Status != 200 {
			m.Body.Close()
			return nil, "", fmt.Errorf("the source answered %d for the original", m.Status)
		}
		return m.Body, "", nil
	}
}

func verify(ctx context.Context, dst library.Library, ids []string, byID map[string]*library.ExportAsset, r *Report, o Options) int {
	var ok atomic.Int64
	var mu sync.Mutex
	ch := make(chan string)
	var wg sync.WaitGroup
	for w := 0; w < o.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range ch {
				m, err := dst.Media(ctx, id, library.MediaOriginal, library.MediaOptions{})
				if err != nil {
					mu.Lock()
					r.except("asset", id, byID[id].Name, "can't read the copied original: "+err.Error())
					mu.Unlock()
					continue
				}
				h := sha1.New()
				_, err = io.Copy(h, m.Body)
				m.Body.Close()
				if sum := hex.EncodeToString(h.Sum(nil)); err != nil || sum != byID[id].Checksum {
					mu.Lock()
					r.except("asset", id, byID[id].Name, "the copied original doesn't match the source's checksum")
					mu.Unlock()
					continue
				}
				ok.Add(1)
			}
		}()
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		ch <- id
	}
	close(ch)
	wg.Wait()
	return int(ok.Load())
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
func compare(a, b library.MoveCounts) []string {
	var out []string
	check := func(name string, x, y int) {
		if x != y {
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
	check("located", a.Located, b.Located)
	check("albums", a.Albums, b.Albums)
	check("album_photos", a.AlbumPhotos, b.AlbumPhotos)
	check("album_members", a.AlbumMembers, b.AlbumMembers)
	check("stacks", a.Stacks, b.Stacks)
	check("stack_photos", a.StackPhotos, b.StackPhotos)
	check("people", a.People, b.People)
	check("named_people", a.NamedPeople, b.NamedPeople)
	check("faces", a.Faces, b.Faces)
	return out
}

// ErrNoTarget is returned when a run is asked to write into the live library.
var ErrNoTarget = errors.New("a dry run writes into its own copy, never the install's library")
