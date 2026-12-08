// Package librarytest is the one test suite every library driver passes: the
// Pocket library (internal/library/native, on every `go test`) and Immich
// (internal/server TestLiveImmich, against a live Immich, nightly and before
// an Immich update). Both run exactly the same checks through the Library
// interface, as two people of one install.
//
// Some checks can never be skipped, whatever a driver says it lacks:
// ownership, access to originals, upload and restore. The others follow the
// library's features (GET /photos/features): a feature a driver reports as
// unsupported or needing an add-on is checked to answer "not supported" instead.
package librarytest

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// Person is one person of the install and their library.
type Person struct {
	Lib   library.Library
	Email string
}

// Env is a driver under test: two people, A and B, on the same install.
type Env struct {
	A, B Person
	// Settle waits until the library has done its work on these photos
	// (metadata, place names, pictures): Immich's jobs, the Pocket library's.
	Settle func(t *testing.T, p Person, ids ...string)
	// Pictures says thumbnails are made here (the Pocket library needs libvips).
	Pictures bool
	// MemoriesAtOnce says "on this day" is there right after an upload
	// (Immich makes memories in a nightly job).
	MemoriesAtOnce bool
	// MetadataText says a metadata text search finds place, album and camera
	// words (the Pocket library's FTS5 index); Immich's matches file names only.
	MetadataText bool
}

// Unskippable are the checks no feature can waive.
var Unskippable = []string{"upload", "ownership", "originals", "restore"}

// fixture is what the suite puts in the libraries first.
type fixture struct {
	day                  time.Time // "on this day" for the memories check
	a1, a2, b1           string    // A's photos and B's
	a1Bytes, a2Bytes     []byte
	b1Bytes              []byte
	a1Name, a2Name, tag  string
	city                 string
	lat, lon             float64
	takenLocal, takenDay string
}

// Run runs the suite.
func Run(t *testing.T, e Env) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	f := setup(t, ctx, e)

	t.Run("upload", func(t *testing.T) { upload(t, ctx, e, f) })
	t.Run("ownership", func(t *testing.T) { ownership(t, ctx, e, f) })
	t.Run("originals", func(t *testing.T) { originals(t, ctx, e, f) })
	t.Run("restore", func(t *testing.T) { restore(t, ctx, e, f) })
	t.Run("timeline and detail", func(t *testing.T) { timeline(t, ctx, e, f) })
	t.Run("favourites and archive", func(t *testing.T) { favourites(t, ctx, e, f) })
	t.Run("shared album, two people", func(t *testing.T) { sharedAlbum(t, ctx, e, f) })
	t.Run("stacks", func(t *testing.T) { stacks(t, ctx, e, f) })
	t.Run("zip download", func(t *testing.T) { download(t, ctx, e, f) })
	t.Run("statistics", func(t *testing.T) { stats(t, ctx, e, f) })
	t.Run("map markers", func(t *testing.T) { markers(t, ctx, e, f) })
	t.Run("on this day", func(t *testing.T) { memories(t, ctx, e, f) })
	t.Run("random", func(t *testing.T) { random(t, ctx, e, f) })
	t.Run("search", func(t *testing.T) { search(t, ctx, e, f) })
	t.Run("optional features", func(t *testing.T) { optional(t, ctx, e, f) })
}

func setup(t *testing.T, ctx context.Context, e Env) *fixture {
	t.Helper()
	now := time.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	tag := fmt.Sprintf("%06d", now.UnixNano()%1000000)
	f := &fixture{day: day, tag: tag, city: "Mostar", lat: 43.3438, lon: 17.8078}
	// A's first photo: on this day three years ago, at the old bridge in Mostar
	taken := time.Date(day.Year()-3, day.Month(), day.Day(), 14, 30, 5, 0, time.UTC)
	f.takenLocal, f.takenDay = taken.Format("2006-01-02T15:04:05"), taken.Format("2006-01-02")
	f.a1Name, f.a2Name = "BRIDGE_"+tag+".JPG", "BRIDGE_"+tag+"_edit.JPG"
	f.a1Bytes = Photo(Shot{Taken: taken, Lat: f.lat, Lon: f.lon, Make: "Pocket", Model: "Suite Camera"})
	f.a2Bytes = Photo(Shot{Taken: taken.Add(time.Minute), Make: "Pocket", Model: "Suite Camera"})
	f.b1Bytes = Photo(Shot{Taken: time.Date(2021, 3, 4, 9, 0, 0, 0, time.UTC), Make: "Other", Model: "Phone"})
	f.a1 = mustUpload(t, ctx, e.A, f.a1Name, f.a1Bytes, taken)
	f.a2 = mustUpload(t, ctx, e.A, f.a2Name, f.a2Bytes, taken)
	f.b1 = mustUpload(t, ctx, e.B, "BEACH_"+tag+".JPG", f.b1Bytes, time.Time{})
	e.Settle(t, e.A, f.a1, f.a2)
	e.Settle(t, e.B, f.b1)
	return f
}

func mustUpload(t *testing.T, ctx context.Context, p Person, name string, b []byte, when time.Time) string {
	t.Helper()
	up, err := p.Lib.Upload(ctx, library.Upload{Name: name, Body: bytes.NewReader(b), Taken: when, Modified: when})
	if err != nil {
		t.Fatalf("upload %s: %v", name, err)
	}
	if up.Duplicate || up.ID == "" {
		t.Fatalf("upload %s: %+v (new bytes, want a new photo)", name, up)
	}
	return up.ID
}

// ---- the checks no feature can waive ----

func upload(t *testing.T, ctx context.Context, e Env, f *fixture) {
	again, err := e.A.Lib.Upload(ctx, library.Upload{Name: "copy of " + f.a1Name, Body: bytes.NewReader(f.a1Bytes)})
	if err != nil || !again.Duplicate || again.ID != f.a1 {
		t.Fatalf("the same bytes again: %+v %v, want a duplicate of %s", again, err, f.a1)
	}
	// B's library is B's own: the same bytes are a new photo there
	theirs, err := e.B.Lib.Upload(ctx, library.Upload{Name: f.a1Name, Body: bytes.NewReader(f.a1Bytes)})
	if err != nil || theirs.Duplicate || theirs.ID == f.a1 {
		t.Fatalf("B uploading A's bytes: %+v %v", theirs, err)
	}
	if err := e.B.Lib.Trash(ctx, []string{theirs.ID}, true); err != nil {
		t.Fatalf("B deleting their copy: %v", err)
	}
	// the library has it, with its name and kind
	a, err := e.A.Lib.Asset(ctx, f.a1)
	if err != nil || a.ID != f.a1 || a.Kind != "image" || a.Name != f.a1Name {
		t.Fatalf("the uploaded photo: %+v %v", a, err)
	}
	if c, ok := e.A.Lib.(library.Checker); ok {
		have, err := c.Have(ctx, []string{sha1hex(f.a1Bytes), strings.Repeat("0", 40)})
		if err != nil || have[sha1hex(f.a1Bytes)] != f.a1 || len(have) != 1 {
			t.Fatalf("which files it has: %v %v", have, err)
		}
	}
	if _, err := e.A.Lib.Upload(ctx, library.Upload{Name: "empty.jpg", Body: bytes.NewReader(nil)}); err == nil {
		t.Fatal("an empty file was taken in")
	}
}

func ownership(t *testing.T, ctx context.Context, e Env, f *fixture) {
	if _, err := e.B.Lib.Asset(ctx, f.a1); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("B opening A's photo: %v, want not found", err)
	}
	for _, k := range []library.MediaKind{library.MediaOriginal, library.MediaThumbnail, library.MediaPreview} {
		if m, err := e.B.Lib.Media(ctx, f.a1, k, library.MediaOptions{}); err == nil {
			m.Body.Close()
			t.Fatalf("B read A's %s", k)
		}
	}
	page, err := e.B.Lib.Search(ctx, library.Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if has(page.Items, f.a1) || has(page.Items, f.a2) {
		t.Fatal("A's photos are in B's library")
	}
	if !has(page.Items, f.b1) {
		t.Fatal("B's own photo isn't in B's library")
	}
	fav := true
	if err := e.B.Lib.UpdateAssets(ctx, []string{f.a1}, library.Patch{Favorite: &fav}); err == nil {
		if a, _ := e.A.Lib.Asset(ctx, f.a1); a != nil && a.Favorite {
			t.Fatal("B changed A's photo")
		}
	}
	_ = e.B.Lib.Trash(ctx, []string{f.a1}, false)
	if a, err := e.A.Lib.Asset(ctx, f.a1); err != nil || a.Trashed {
		t.Fatalf("B put A's photo in the trash: %+v %v", a, err)
	}
	if m, err := e.B.Lib.Download(ctx, []string{f.a1}); err == nil {
		// a driver may start the ZIP before it knows: then nothing of A's may be in it
		b, _ := io.ReadAll(m.Body)
		m.Body.Close()
		if bytes.Contains(b, f.a1Bytes[len(f.a1Bytes)-200:]) {
			t.Fatal("B downloaded A's original")
		}
	}
	if _, err := e.B.Lib.Album(ctx, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("an album that doesn't exist: %v", err)
	}
}

func originals(t *testing.T, ctx context.Context, e Env, f *fixture) {
	status, body := read(t, ctx, e.A.Lib, f.a1, library.MediaOriginal, "")
	if status != 200 || !bytes.Equal(body, f.a1Bytes) {
		t.Fatalf("the original: %d, %d bytes (want %d, the same bytes)", status, len(body), len(f.a1Bytes))
	}
	status, body = read(t, ctx, e.A.Lib, f.a1, library.MediaOriginal, "bytes=0-99")
	if status != 206 || !bytes.Equal(body, f.a1Bytes[:100]) {
		t.Fatalf("a byte range of the original: %d, %d bytes", status, len(body))
	}
	status, body = read(t, ctx, e.A.Lib, f.a1, library.MediaOriginal, fmt.Sprintf("bytes=%d-", len(f.a1Bytes)-10))
	if status != 206 || !bytes.Equal(body, f.a1Bytes[len(f.a1Bytes)-10:]) {
		t.Fatalf("the end of the original: %d, %d bytes", status, len(body))
	}
	if _, err := e.A.Lib.Media(ctx, "00000000-0000-4000-8000-000000000000", library.MediaOriginal, library.MediaOptions{}); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("the original of a photo that doesn't exist: %v", err)
	}
}

func restore(t *testing.T, ctx context.Context, e Env, f *fixture) {
	if err := e.A.Lib.Trash(ctx, []string{f.a2}, false); err != nil {
		t.Fatal(err)
	}
	lib := ids(t, ctx, e.A.Lib, library.Query{})
	trash := ids(t, ctx, e.A.Lib, library.Query{Trashed: true})
	if slices.Contains(lib, f.a2) || !slices.Contains(trash, f.a2) {
		t.Fatalf("in the trash: in library %v, in trash %v", slices.Contains(lib, f.a2), slices.Contains(trash, f.a2))
	}
	if a, err := e.A.Lib.Asset(ctx, f.a2); err != nil || !a.Trashed {
		t.Fatalf("a photo in the trash: %+v %v", a, err)
	}
	if err := e.A.Lib.Restore(ctx, []string{f.a2}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ids(t, ctx, e.A.Lib, library.Query{}), f.a2) || slices.Contains(ids(t, ctx, e.A.Lib, library.Query{Trashed: true}), f.a2) {
		t.Fatal("the restored photo isn't back in the library")
	}
	if status, body := read(t, ctx, e.A.Lib, f.a2, library.MediaOriginal, ""); status != 200 || !bytes.Equal(body, f.a2Bytes) {
		t.Fatalf("the restored photo's original: %d", status)
	}
	// deleted for good: gone, also for its owner
	gone := mustUpload(t, ctx, e.A, "GONE_"+f.tag+".JPG", Photo(Shot{Taken: time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)}), time.Time{})
	e.Settle(t, e.A, gone)
	if err := e.A.Lib.Trash(ctx, []string{gone}, true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a photo deleted for good to be gone", func() bool {
		_, err := e.A.Lib.Asset(ctx, gone)
		return errors.Is(err, library.ErrNotFound)
	})
}

// ---- browsing ----

func timeline(t *testing.T, ctx context.Context, e Env, f *fixture) {
	buckets, err := e.A.Lib.Timeline(ctx, library.Query{})
	if err != nil {
		t.Fatal(err)
	}
	month := f.takenLocal[:7] + "-01"
	found := false
	for _, b := range buckets {
		if b.Date == month && b.Count >= 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("no month %s with A's two photos in %+v", month, buckets)
	}
	a, err := e.A.Lib.Asset(ctx, f.a1)
	if err != nil {
		t.Fatal(err)
	}
	if a.TakenAt != f.takenLocal {
		t.Errorf("taken at %q, want %q (the clock where it was taken)", a.TakenAt, f.takenLocal)
	}
	if a.Camera == nil || a.Camera.Make != "Pocket" || a.Camera.Model != "Suite Camera" {
		t.Errorf("camera: %+v", a.Camera)
	}
	if a.Place == nil || a.Place.Lat == nil || math.Abs(*a.Place.Lat-f.lat) > 0.01 || math.Abs(*a.Place.Lon-f.lon) > 0.01 {
		t.Errorf("place: %+v", a.Place)
	} else if a.Place.City != f.city {
		t.Errorf("place name %q, want %q", a.Place.City, f.city)
	}
	if a.Width != 96 || a.Height != 64 {
		t.Errorf("size %d×%d, want 96×64", a.Width, a.Height)
	}
	// a page of the library walks to its end with cursors, newest first, each photo once
	var seen []string
	q := library.Query{Limit: 1}
	for i := 0; i < 50; i++ {
		page, err := e.A.Lib.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Items {
			if slices.Contains(seen, it.ID) {
				t.Fatalf("%s twice in the pages", it.ID)
			}
			seen = append(seen, it.ID)
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	if !slices.Contains(seen, f.a1) || !slices.Contains(seen, f.a2) {
		t.Fatalf("paging through the library: %v", seen)
	}
	if e.Pictures {
		for _, k := range []library.MediaKind{library.MediaThumbnail, library.MediaPreview, library.MediaFullsize} {
			if status, body := read(t, ctx, e.A.Lib, f.a1, k, ""); status != 200 || len(body) == 0 {
				t.Errorf("%s: %d, %d bytes", k, status, len(body))
			}
		}
	}
}

func favourites(t *testing.T, ctx context.Context, e Env, f *fixture) {
	yes, no := true, false
	if a, err := e.A.Lib.UpdateAsset(ctx, f.a1, library.Patch{Favorite: &yes}); err != nil || !a.Favorite {
		t.Fatalf("favourite: %+v %v", a, err)
	}
	if !slices.Contains(ids(t, ctx, e.A.Lib, library.Query{Favorite: &yes}), f.a1) {
		t.Fatal("not among the favourites")
	}
	if err := e.A.Lib.UpdateAssets(ctx, []string{f.a1}, library.Patch{Favorite: &no}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(ids(t, ctx, e.A.Lib, library.Query{Favorite: &yes}), f.a1) {
		t.Fatal("still among the favourites")
	}
	if err := e.A.Lib.UpdateAssets(ctx, []string{f.a2}, library.Patch{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(ids(t, ctx, e.A.Lib, library.Query{}), f.a2) || !slices.Contains(ids(t, ctx, e.A.Lib, library.Query{Archived: &yes}), f.a2) {
		t.Fatal("an archived photo: still in the library, or not in the archive")
	}
	if err := e.A.Lib.UpdateAssets(ctx, []string{f.a2}, library.Patch{Archived: &no}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ids(t, ctx, e.A.Lib, library.Query{}), f.a2) {
		t.Fatal("not back in the library after the archive")
	}
	desc := "The old bridge " + f.tag
	if a, err := e.A.Lib.UpdateAsset(ctx, f.a1, library.Patch{Description: &desc}); err != nil || a.Description != desc {
		t.Fatalf("description: %+v %v", a, err)
	}
}

func sharedAlbum(t *testing.T, ctx context.Context, e Env, f *fixture) {
	al, err := e.A.Lib.CreateAlbum(ctx, "Trip "+f.tag, []string{f.a1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.A.Lib.DeleteAlbum(context.Background(), al.ID) })
	if _, err := e.B.Lib.Album(ctx, al.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("B opening A's album before it is shared: %v", err)
	}
	al, err = e.A.Lib.ShareAlbum(ctx, al.ID, library.MemberInput{Email: e.B.Email, Role: "viewer"})
	if err != nil {
		t.Fatalf("sharing with B: %v", err)
	}
	if !al.Shared || role(al, e.B.Email) != "viewer" || role(al, e.A.Email) != "owner" {
		t.Fatalf("the shared album: %+v", al)
	}
	// B sees the album and the photo in it, its original too
	list, err := e.B.Lib.Albums(ctx)
	if err != nil || !slices.ContainsFunc(list, func(x library.Album) bool { return x.ID == al.ID }) {
		t.Fatalf("B's albums: %v %v", list, err)
	}
	if !slices.Contains(ids(t, ctx, e.B.Lib, library.Query{AlbumID: al.ID}), f.a1) {
		t.Fatal("B doesn't see the photo in the shared album")
	}
	if a, err := e.B.Lib.Asset(ctx, f.a1); err != nil || a.ID != f.a1 {
		t.Fatalf("B opening a photo of the shared album: %v", err)
	}
	if status, body := read(t, ctx, e.B.Lib, f.a1, library.MediaOriginal, ""); status != 200 || !bytes.Equal(body, f.a1Bytes) {
		t.Fatalf("B reading the original of a photo in the shared album: %d", status)
	}
	// it is still A's photo: not in B's own library, and B can't change it
	if slices.Contains(ids(t, ctx, e.B.Lib, library.Query{}), f.a1) {
		t.Fatal("a shared album's photo is in B's own library")
	}
	_ = e.B.Lib.Trash(ctx, []string{f.a1}, false)
	if a, _ := e.A.Lib.Asset(ctx, f.a1); a == nil || a.Trashed {
		t.Fatal("B put A's photo from the shared album in the trash")
	}
	// a viewer can't add photos
	if ch, err := e.B.Lib.AddToAlbum(ctx, al.ID, []string{f.b1}); err == nil && len(ch.Done) > 0 {
		t.Fatal("a viewer added a photo")
	}
	if _, err := e.B.Lib.ShareAlbum(ctx, al.ID, library.MemberInput{Email: e.B.Email, Role: "editor"}); err == nil {
		t.Fatal("B changed their own role on A's album")
	}
	// an editor can
	if _, err := e.A.Lib.ShareAlbum(ctx, al.ID, library.MemberInput{Email: e.B.Email, Role: "editor"}); err != nil {
		t.Fatal(err)
	}
	if ch, err := e.B.Lib.AddToAlbum(ctx, al.ID, []string{f.b1}); err != nil || !slices.Contains(ch.Done, f.b1) {
		t.Fatalf("an editor adding a photo: %+v %v", ch, err)
	}
	if !slices.Contains(ids(t, ctx, e.A.Lib, library.Query{AlbumID: al.ID}), f.b1) {
		t.Fatal("A doesn't see B's photo in the album")
	}
	if slices.Contains(ids(t, ctx, e.A.Lib, library.Query{}), f.b1) {
		t.Fatal("B's photo is in A's own library")
	}
	if got, err := e.A.Lib.Album(ctx, al.ID); err != nil || got.Count != 2 {
		t.Fatalf("the album: %+v %v, want 2 photos", got, err)
	}
	// taken off the album: B sees neither the album nor A's photo any more
	if err := e.A.Lib.UnshareAlbum(ctx, al.ID, e.B.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := e.B.Lib.Album(ctx, al.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("B opening the album after being taken off: %v", err)
	}
	if _, err := e.B.Lib.Asset(ctx, f.a1); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("B opening A's photo after being taken off: %v", err)
	}
	// a member can leave on their own
	if _, err := e.A.Lib.ShareAlbum(ctx, al.ID, library.MemberInput{Email: e.B.Email, Role: "viewer"}); err != nil {
		t.Fatal(err)
	}
	if err := e.B.Lib.UnshareAlbum(ctx, al.ID, e.B.Email); err != nil {
		t.Fatalf("B leaving the album: %v", err)
	}
	if _, err := e.B.Lib.Album(ctx, al.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("B opening the album after leaving: %v", err)
	}
	// rename, remove a photo, and the album goes away while the photos stay
	if got, err := e.A.Lib.RenameAlbum(ctx, al.ID, "Mostar "+f.tag); err != nil || got.Name != "Mostar "+f.tag {
		t.Fatalf("rename: %+v %v", got, err)
	}
	if ch, err := e.A.Lib.RemoveFromAlbum(ctx, al.ID, []string{f.b1}); err != nil || !slices.Contains(ch.Done, f.b1) {
		t.Fatalf("taking a photo out: %+v %v", ch, err)
	}
	if err := e.A.Lib.DeleteAlbum(ctx, al.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.A.Lib.Asset(ctx, f.a1); err != nil {
		t.Fatalf("the photo after its album was deleted: %v", err)
	}
}

func stacks(t *testing.T, ctx context.Context, e Env, f *fixture) {
	feats, _ := e.A.Lib.Features(ctx)
	if feats.Features[core.PhotoFeatureStacks].Status == core.PhotoFeatureUnsupported {
		if _, err := e.A.Lib.Stack(ctx, []string{f.a2, f.a1}); !errors.Is(err, library.ErrNotSupported) {
			t.Fatalf("stacks unsupported, but: %v", err)
		}
		return
	}
	// Photo Lab's edited copy goes on top of its original
	st, err := e.A.Lib.Stack(ctx, []string{f.a2, f.a1})
	if err != nil {
		t.Fatal(err)
	}
	if st.PrimaryID != f.a2 || !slices.Contains(st.IDs, f.a1) || !slices.Contains(st.IDs, f.a2) {
		t.Fatalf("the stack: %+v", st)
	}
	got, err := e.A.Lib.GetStack(ctx, st.ID)
	if err != nil || got.PrimaryID != f.a2 || len(got.IDs) != 2 {
		t.Fatalf("reading the stack: %+v %v", got, err)
	}
	if a, err := e.A.Lib.Asset(ctx, f.a1); err != nil || a.StackID != st.ID {
		t.Fatalf("the original on the stack: %+v %v", a, err)
	}
	if _, err := e.B.Lib.GetStack(ctx, st.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("B reading A's stack: %v", err)
	}
	if err := e.B.Lib.Unstack(ctx, st.ID); err == nil {
		t.Fatal("B took A's stack apart")
	}
	if err := e.A.Lib.Unstack(ctx, st.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.A.Lib.GetStack(ctx, st.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("the stack after it was taken apart: %v", err)
	}
	if a, err := e.A.Lib.Asset(ctx, f.a1); err != nil || a.StackID != "" {
		t.Fatalf("the original after the stack: %+v %v", a, err)
	}
}

func download(t *testing.T, ctx context.Context, e Env, f *fixture) {
	m, err := e.A.Lib.Download(ctx, []string{f.a1, f.a2})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(m.Body)
	m.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("not a ZIP: %v", err)
	}
	var got [][]byte
	for _, zf := range zr.File {
		r, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(r)
		r.Close()
		got = append(got, data)
	}
	if len(got) != 2 || !slices.ContainsFunc(got, func(x []byte) bool { return bytes.Equal(x, f.a1Bytes) }) ||
		!slices.ContainsFunc(got, func(x []byte) bool { return bytes.Equal(x, f.a2Bytes) }) {
		t.Fatalf("the ZIP has %d files, want the two originals", len(got))
	}
}

func stats(t *testing.T, ctx context.Context, e Env, f *fixture) {
	a, err := e.A.Lib.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a.Images < 2 || a.Total != a.Images+a.Videos {
		t.Fatalf("A's statistics: %+v", a)
	}
	b, err := e.B.Lib.Stats(ctx)
	if err != nil || b.Images < 1 {
		t.Fatalf("B's statistics: %+v %v", b, err)
	}
}

func markers(t *testing.T, ctx context.Context, e Env, f *fixture) {
	feats, _ := e.A.Lib.Features(ctx)
	if !feats.On(core.PhotoFeatureMap) {
		t.Skipf("map: %s", feats.Features[core.PhotoFeatureMap].Reason)
	}
	ms, err := e.A.Lib.Map(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ms, func(m library.Marker) bool { return m.ID == f.a1 })
	if i < 0 || math.Abs(ms[i].Lat-f.lat) > 0.01 || math.Abs(ms[i].Lon-f.lon) > 0.01 {
		t.Fatalf("A's photo on the map: %d markers, index %d", len(ms), i)
	}
	if slices.ContainsFunc(ms, func(m library.Marker) bool { return m.ID == f.a2 }) {
		t.Fatal("a photo without GPS is on the map")
	}
	bm, err := e.B.Lib.Map(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(bm, func(m library.Marker) bool { return m.ID == f.a1 }) {
		t.Fatal("A's photo is on B's map")
	}
}

func memories(t *testing.T, ctx context.Context, e Env, f *fixture) {
	feats, _ := e.A.Lib.Features(ctx)
	if !feats.On(core.PhotoFeatureMemories) {
		t.Skipf("memories: %s", feats.Features[core.PhotoFeatureMemories].Reason)
	}
	ms, err := e.A.Lib.Memories(ctx, f.day.Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	if !e.MemoriesAtOnce {
		return // made later by the library (Immich's nightly job): the call answers, that's all
	}
	found := false
	for _, m := range ms {
		if m.Kind == "on_this_day" && m.Year == f.day.Year()-3 && has(m.Assets, f.a1) {
			found = true
		}
	}
	if !found {
		t.Fatalf("A's photo from three years ago isn't in today's memories: %+v", ms)
	}
	bm, err := e.B.Lib.Memories(ctx, f.day.Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range bm {
		if has(m.Assets, f.a1) {
			t.Fatal("A's photo is in B's memories")
		}
	}
}

func random(t *testing.T, ctx context.Context, e Env, f *fixture) {
	page, err := e.A.Lib.Search(ctx, library.Query{Order: "random", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) < 2 || page.Next != "" {
		t.Fatalf("a random pick: %d photos, next %q", len(page.Items), page.Next)
	}
	if has(page.Items, f.b1) {
		t.Fatal("B's photo in A's random pick")
	}
	one, err := e.A.Lib.Search(ctx, library.Query{Order: "random", Limit: 1})
	if err != nil || len(one.Items) != 1 {
		t.Fatalf("one at random: %v %v", one, err)
	}
	// the filters hold: only favourites, when asked for
	yes, no := true, false
	if _, err := e.A.Lib.UpdateAsset(ctx, f.a1, library.Patch{Favorite: &yes}); err != nil {
		t.Fatal(err)
	}
	defer e.A.Lib.UpdateAsset(ctx, f.a1, library.Patch{Favorite: &no})
	favs, err := e.A.Lib.Search(ctx, library.Query{Order: "random", Limit: 50, Favorite: &yes, Kind: "image"})
	if err != nil {
		t.Fatal(err)
	}
	if !has(favs.Items, f.a1) || slices.ContainsFunc(favs.Items, func(a library.Asset) bool { return !a.Favorite || a.Kind != "image" }) {
		t.Fatalf("favourite pictures at random: %+v", favs.Items)
	}
}

func search(t *testing.T, ctx context.Context, e Env, f *fixture) {
	for _, match := range []string{"filename", "metadata"} {
		got := ids(t, ctx, e.A.Lib, library.Query{Text: "BRIDGE_" + f.tag, Match: match})
		if !slices.Contains(got, f.a1) || !slices.Contains(got, f.a2) {
			t.Errorf("%s search by file name: %v", match, got)
		}
		if got := ids(t, ctx, e.B.Lib, library.Query{Text: "BRIDGE_" + f.tag, Match: match}); slices.Contains(got, f.a1) {
			t.Errorf("%s search: B finds A's photo", match)
		}
	}
	if got := ids(t, ctx, e.A.Lib, library.Query{City: f.city}); !slices.Contains(got, f.a1) || slices.Contains(got, f.a2) {
		t.Errorf("photos in %s: %v", f.city, got)
	}
	from, until := f.takenDay+"T00:00:00Z", f.takenDay+"T23:59:59Z"
	if got := ids(t, ctx, e.A.Lib, library.Query{From: from, Until: until}); !slices.Contains(got, f.a1) {
		t.Errorf("photos taken on %s: %v", f.takenDay, got)
	}
	img := "image"
	if got := ids(t, ctx, e.A.Lib, library.Query{Kind: img}); !slices.Contains(got, f.a1) {
		t.Error("not among the pictures")
	}
	if got := ids(t, ctx, e.A.Lib, library.Query{Kind: "video"}); slices.Contains(got, f.a1) {
		t.Error("a picture among the videos")
	}
	feats, _ := e.A.Lib.Features(ctx)
	if e.MetadataText {
		for _, word := range []string{"mostar", "Suite Camera", "bridge " + f.tag} {
			if got := ids(t, ctx, e.A.Lib, library.Query{Text: word, Match: "metadata"}); !slices.Contains(got, f.a1) {
				t.Errorf("metadata search %q: %v", word, got)
			}
		}
	}
	if !feats.On(core.PhotoFeatureSmartSearch) && e.MetadataText {
		// Search, Day, Attach and Photo Lab ask for "smart": without ML it is the metadata search
		if got := ids(t, ctx, e.A.Lib, library.Query{Text: "Mostar", Match: "smart"}); !slices.Contains(got, f.a1) {
			t.Errorf("a smart search without smart search: %v, want the metadata search's answer", got)
		}
	}
	if !feats.On(core.PhotoFeatureOCR) {
		if got, err := e.A.Lib.Search(ctx, library.Query{Text: "anything", Match: "ocr"}); err == nil && len(got.Items) > 0 {
			t.Error("text in photos found things without OCR")
		}
	}
}

func optional(t *testing.T, ctx context.Context, e Env, f *fixture) {
	feats, err := e.A.Lib.Features(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if feats.Contract != core.PhotosContract {
		t.Fatalf("contract %q", feats.Contract)
	}
	for _, name := range []string{core.PhotoFeatureSmartSearch, core.PhotoFeatureFaces, core.PhotoFeatureOCR, core.PhotoFeatureMemories, core.PhotoFeatureMap,
		core.PhotoFeatureSharedLinks, core.PhotoFeatureViewerEdits, core.PhotoFeatureStacks, core.PhotoFeaturePhoneBackup, core.PhotoFeatureTrash} {
		st := feats.Features[name].Status
		switch st {
		case core.PhotoFeatureOK, core.PhotoFeatureNeedsAddon, core.PhotoFeatureUnavailable, core.PhotoFeatureUnsupported:
		default:
			t.Errorf("feature %s: status %q", name, st)
		}
		if st != core.PhotoFeatureOK && feats.Features[name].Reason == "" && st != core.PhotoFeatureUnavailable {
			t.Errorf("feature %s is %s without a reason", name, st)
		}
	}
	t.Run("shared links", func(t *testing.T) {
		if !feats.On(core.PhotoFeatureSharedLinks) {
			if _, err := e.A.Lib.CreateSharedLink(ctx, library.SharedLinkInput{IDs: []string{f.a1}}); !errors.Is(err, library.ErrNotSupported) && !errors.Is(err, library.ErrUnavailable) {
				t.Fatalf("shared links are %s, but making one: %v", feats.Features[core.PhotoFeatureSharedLinks].Status, err)
			}
			t.Skipf("shared links: %s", feats.Features[core.PhotoFeatureSharedLinks].Reason)
		}
		l, err := e.A.Lib.CreateSharedLink(ctx, library.SharedLinkInput{IDs: []string{f.a1}, AllowDownload: true, ExpiresAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)})
		if err != nil {
			t.Fatal(err)
		}
		list, err := e.A.Lib.SharedLinks(ctx)
		if err != nil || !slices.ContainsFunc(list, func(x library.SharedLink) bool { return x.ID == l.ID }) {
			t.Fatalf("the links: %v %v", list, err)
		}
		if err := e.A.Lib.DeleteSharedLink(ctx, l.ID); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("viewer edits", func(t *testing.T) {
		if !feats.On(core.PhotoFeatureViewerEdits) {
			if err := e.A.Lib.SetEdits(ctx, f.a1, []library.Edit{{Op: "rotate", Angle: 90}}); !errors.Is(err, library.ErrNotSupported) && !errors.Is(err, library.ErrUnavailable) {
				t.Fatalf("viewer edits are %s, but saving one: %v", feats.Features[core.PhotoFeatureViewerEdits].Status, err)
			}
			t.Skipf("viewer edits: %s", feats.Features[core.PhotoFeatureViewerEdits].Reason)
		}
		if err := e.A.Lib.SetEdits(ctx, f.a1, []library.Edit{{Op: "rotate", Angle: 90}}); err != nil {
			t.Fatal(err)
		}
		got, err := e.A.Lib.Edits(ctx, f.a1)
		if err != nil || len(got) != 1 || got[0].Op != "rotate" {
			t.Fatalf("the edits: %+v %v", got, err)
		}
		if err := e.A.Lib.ClearEdits(ctx, f.a1); err != nil {
			t.Fatal(err)
		}
	})
}

// ---- helpers ----

func sha1hex(b []byte) string {
	h := sha1.Sum(b)
	return hex.EncodeToString(h[:])
}

func has(items []library.Asset, id string) bool {
	return slices.ContainsFunc(items, func(a library.Asset) bool { return a.ID == id })
}

func role(al *library.Album, email string) string {
	for _, m := range al.Members {
		if strings.EqualFold(m.Email, email) {
			return m.Role
		}
	}
	return ""
}

// ids is every photo a query finds (up to 2,000).
func ids(t *testing.T, ctx context.Context, l library.Library, q library.Query) []string {
	t.Helper()
	q.Limit = 500
	var out []string
	for i := 0; i < 4; i++ {
		page, err := l.Search(ctx, q)
		if err != nil {
			t.Fatalf("search %+v: %v", q, err)
		}
		for _, a := range page.Items {
			out = append(out, a.ID)
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	return out
}

// read reads a file of a photo the way the routes serve it (byte ranges answered by the route for local files).
func read(t *testing.T, ctx context.Context, l library.Library, id string, k library.MediaKind, rng string) (int, []byte) {
	t.Helper()
	h := http.Header{}
	if rng != "" {
		h.Set("Range", rng)
	}
	m, err := l.Media(ctx, id, k, library.MediaOptions{Headers: h})
	if err != nil {
		t.Fatalf("%s of %s: %v", k, id, err)
	}
	defer m.Body.Close()
	if m.Content != nil {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header = h
		w := httptest.NewRecorder()
		http.ServeContent(w, req, "", m.ModTime, m.Content)
		return w.Code, w.Body.Bytes()
	}
	b, err := io.ReadAll(m.Body)
	if err != nil {
		t.Fatal(err)
	}
	return m.Status, b
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited 2 minutes for %s", what)
}
