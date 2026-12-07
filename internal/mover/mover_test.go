package mover

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/librarytest"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

type side struct {
	svc  *native.Service
	a, b *native.Lib
}

func open(t *testing.T, dir string) side {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(filepath.Join(dir, "photos.db"), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	var users []*store.User
	for _, e := range []string{"a@example.com", "b@example.com"} {
		u := &store.User{Email: e, Name: e, Role: "member"}
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
		users = append(users, u)
	}
	svc, err := native.Open(native.Options{Dir: filepath.Join(dir, "library"), W: st.DB, R: st.Read, Log: log, Timezone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	return side{svc: svc, a: svc.For(native.User{ID: users[0].ID, Email: users[0].Email}), b: svc.For(native.User{ID: users[1].ID, Email: users[1].Email})}
}

func TestMovePocketLibraryKeepsEverything(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	src, dst := open(t, filepath.Join(root, "src")), open(t, filepath.Join(root, "dst"))
	var ids []string
	for n := 1; n <= 5; n++ {
		b := librarytest.Photo(librarytest.Shot{Taken: time.Date(2022, 5, n, 10, 0, 0, 0, time.UTC), Lat: 43.3438, Lon: 17.8078, Make: "Move"})
		up, err := src.a.Upload(ctx, library.Upload{Name: "MOVE.JPG", Body: bytes.NewReader(b)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, up.ID)
	}
	_ = src.svc.RunPending(ctx) // metadata (pictures need libvips: not needed here)
	yes := true
	_ = src.a.UpdateAssets(ctx, ids[:1], library.Patch{Favorite: &yes})
	_ = src.a.UpdateAssets(ctx, ids[1:2], library.Patch{Archived: &yes})
	_ = src.a.Trash(ctx, ids[4:5], false)
	al, err := src.a.CreateAlbum(ctx, "Moving day", ids[:3])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.a.ShareAlbum(ctx, al.ID, library.MemberInput{Email: "b@example.com", Role: "editor"}); err != nil {
		t.Fatal(err)
	}
	st, err := src.a.Stack(ctx, []string{ids[2], ids[0]})
	if err != nil {
		t.Fatal(err)
	}
	person := native.NewID()
	if err := src.a.ImportPerson(ctx, library.Person{ID: person, Name: "Ana"}); err != nil {
		t.Fatal(err)
	}
	if err := src.a.ImportFaces(ctx, ids[3], []library.ExportFace{{PersonID: person, X1: .1, Y1: .1, X2: .3, Y2: .4}}); err != nil {
		t.Fatal(err)
	}

	o := Options{Verify: true, LocalPath: func(p string) string { return p }}
	r, err := Person(ctx, "a@example.com", src.a, dst.a, o)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Matches || r.Verified != 5 || r.Linked != 5 || len(r.Exceptions) != 0 {
		t.Fatalf("report: %+v", r)
	}
	if r.Target.Albums != 1 || r.Target.AlbumMembers != 1 || r.Target.Stacks != 1 || r.Target.NamedPeople != 1 || r.Target.Faces != 1 ||
		r.Target.Trashed != 1 || r.Target.Archived != 1 || r.Target.Favorites != 1 || r.Target.Located != 5 {
		t.Fatalf("target: %+v", r.Target)
	}
	// the same IDs open the same things, and the second person sees the shared album
	if a, err := dst.a.Asset(ctx, ids[0]); err != nil || !a.Favorite || a.StackID != st.ID {
		t.Fatalf("a moved photo: %+v %v", a, err)
	}
	if a, err := dst.a.Asset(ctx, ids[3]); err != nil || len(a.People) != 1 || a.People[0].Name != "Ana" {
		t.Fatalf("a moved photo with a face: %+v %v", a, err)
	}
	if got, err := dst.b.Album(ctx, al.ID); err != nil || got.Count != 3 {
		t.Fatalf("the shared album for b: %+v %v", got, err)
	}
	if page, err := dst.a.Search(ctx, library.Query{Text: "ana", Match: "metadata"}); err != nil || len(page.Items) != 1 {
		t.Fatalf("searching the moved person's name: %+v %v", page, err)
	}
	// again: nothing new
	again, err := Person(ctx, "a@example.com", src.a, dst.a, o)
	if err != nil || !again.Matches || again.Skipped != 5 || again.Copied+again.Linked != 0 {
		t.Fatalf("a second run: %+v %v", again, err)
	}
	// a file that isn't what the source says is an exception, not a copy
	bad := library.ExportAsset{Asset: library.Asset{ID: native.NewID(), Name: "X.JPG", Kind: "image"}, Checksum: "0000000000000000000000000000000000000000"}
	if _, err := dst.a.ImportAsset(ctx, bad, func() (io.ReadCloser, string, error) {
		return io.NopCloser(bytes.NewReader(librarytest.Photo(librarytest.Shot{}))), "", nil
	}); err == nil {
		t.Fatal("an original with the wrong checksum was taken in")
	}
}
