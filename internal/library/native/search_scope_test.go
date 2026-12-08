package native

import (
	"bytes"
	"context"
	"crypto/sha1"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// vecPhoto puts a photo with its smart-search vector straight in the catalog
// (no files, no add-on run): for libraries too big to read one by one.
func vecPhoto(t *testing.T, e *env, l *Lib, name, sortAt string, v []float32) string {
	t.Helper()
	id := NewID()
	if _, err := e.st.DB.Exec(`INSERT INTO native_assets(id, owner_id, checksum, path, name, mime, kind, size, sort_at, taken_local, added_at, status, thumb_at, width, height)
		VALUES(?,?,?,?,?,'image/jpeg','image',1,?,?,?,'ready','2026-12-07T00:00:00Z',1440,1080)`,
		id, l.u.ID, fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprint(l.u.ID, name)))), "originals/"+id+".jpg", name+".jpg", sortAt, sortAt, sortAt); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB.Exec(`INSERT INTO native_embeddings(asset_id, model, vec) VALUES(?,?,?)`, id, "clip-test", packVec(v)); err != nil {
		t.Fatal(err)
	}
	return id
}

func smartNames(t *testing.T, l *Lib, q library.Query) []string {
	t.Helper()
	q.Match, q.Limit = "smart", 1000
	p, err := l.Search(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return ids(p)
}

// Phase 2's test: two libraries of very different sizes and one shared album.
// A smart search used to rank the install's 1,000 closest photos and only then
// keep the person's: a big library (here a's 1,200 dogs, every one closer than
// b's) left the small one with nothing, and a's own photo in a shared album
// or in a year it asked for could be pushed out by a's other photos.
func TestSmartSearchRanksOnlyWhatThePersonSees(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	withML(e, f, MLSwitches{SmartSearch: true})
	ctx := context.Background()
	f.texts["a dog"] = vec(0, 1, 0)
	for _, p := range neutralPrompts {
		f.texts[p] = vec(7, 6, 0.1)
	}
	// a's big library: 1,200 dogs, from 0 to 0.6 off the words, all from 2024
	var bigDogs []string
	for i := range 1200 {
		bigDogs = append(bigDogs, vecPhoto(t, e, e.a, fmt.Sprintf("a-dog-%04d", i), fmt.Sprintf("2024-01-%02dT10:%02d:%02d", 1+i%28, i/60%60, i%60), vec(0, 1, 0.6*float64(i)/1200)))
	}
	// a's weaker dogs: one from 2019, one in the album a shares with b
	old := vecPhoto(t, e, e.a, "a-dog-2019", "2019-06-01T10:00:00", vec(0, 1, 0.8))
	shared := vecPhoto(t, e, e.a, "a-dog-shared", "2024-03-01T10:00:00", vec(0, 1, 0.85))
	sharedCat := vecPhoto(t, e, e.a, "a-cat-shared", "2024-03-02T10:00:00", vec(2, 3, 0))
	// b's small library: a dog further off than every one of a's, and a cat
	vecPhoto(t, e, e.b, "b-dog", "2024-02-01T10:00:00", vec(0, 1, 0.9))
	vecPhoto(t, e, e.b, "b-cat", "2024-02-02T10:00:00", vec(2, 3, 0))

	al, err := e.a.CreateAlbum(ctx, "Walks", []string{shared, sharedCat, bigDogs[0]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.ShareAlbum(ctx, al.ID, library.MemberInput{Email: "b@example.com", Role: "viewer"}); err != nil {
		t.Fatal(err)
	}

	// b's own library: b's dog (a's 1,200 closer dogs aren't b's to rank)
	if got := smartNames(t, e.b, library.Query{Text: "a dog"}); !slices.Equal(got, []string{"b-dog.jpg"}) {
		t.Fatalf("b's search: %v", got)
	}
	// b in the shared album: the album's dogs, best first, not the cat, nothing of b's own
	if got := smartNames(t, e.b, library.Query{Text: "a dog", AlbumID: al.ID}); !slices.Equal(got, []string{"a-dog-0000.jpg", "a-dog-shared.jpg"}) {
		t.Fatalf("b in the shared album: %v", got)
	}
	// a in the same album: the same (a's other 1,199 dogs don't push the shared one out)
	if got := smartNames(t, e.a, library.Query{Text: "a dog", AlbumID: al.ID}); !slices.Equal(got, []string{"a-dog-0000.jpg", "a-dog-shared.jpg"}) {
		t.Fatalf("a in the shared album: %v", got)
	}
	// a's whole library: the 1,000 best of a's, best first, none of b's
	got := smartNames(t, e.a, library.Query{Text: "a dog"})
	if len(got) != 1000 || got[0] != "a-dog-0000.jpg" || got[999] != "a-dog-0999.jpg" {
		t.Fatalf("a's search: %d photos, %v … %v", len(got), got[:min(3, len(got))], got[max(0, len(got)-3):])
	}
	// a's 2019: the 2019 dog, though 1,200 dogs of 2024 are closer
	if got := smartNames(t, e.a, library.Query{Text: "a dog", From: "2019-01-01", Until: "2019-12-31"}); !slices.Equal(got, []string{"a-dog-2019.jpg"}) {
		t.Fatalf("a's 2019: %v", got)
	}
	// the metadata matches that follow the pictures are scoped too: b's
	// "dog" in file names is b's, not the 1,000 of a's file names
	f.texts["dog"] = vec(5, 6, 0) // shows nothing
	if got := smartNames(t, e.b, library.Query{Text: "dog"}); !slices.Equal(got, []string{"b-dog.jpg"}) {
		t.Fatalf("b's file-name matches: %v", got)
	}
	_ = old
}

// Duplicates rank only the owner's photos: another person's many look-alikes
// can't fill the closest 64 and hide the owner's copy.
func TestDuplicatesRankOnlyTheOwnersPhotos(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	v := vec(0, 1, 0)
	for i := range 100 {
		vecPhoto(t, e, e.a, fmt.Sprintf("a-%03d", i), "2024-01-01T10:00:00", v)
	}
	b1 := vecPhoto(t, e, e.b, "b-1", "2024-01-01T10:00:00", v)
	b2 := vecPhoto(t, e, e.b, "b-2", "2024-01-01T10:00:00", vec(0, 1, 0.05))
	if err := e.svc.checkDuplicates(ctx, e.b.u.ID, b2, "clip-test", vec(0, 1, 0.05), dupMatch); err != nil {
		t.Fatal(err)
	}
	var g1, g2 string
	_ = e.st.DB.QueryRow(`SELECT group_id FROM native_duplicates WHERE asset_id=?`, b1).Scan(&g1)
	_ = e.st.DB.QueryRow(`SELECT group_id FROM native_duplicates WHERE asset_id=?`, b2).Scan(&g2)
	if g1 == "" || g1 != g2 {
		t.Fatalf("b's copies not grouped: %q %q", g1, g2)
	}
}

// Purged photos leave the smart-search index and the faces in memory.
func TestPurgeLeavesTheIndexes(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	withML(e, f, MLSwitches{SmartSearch: true})
	ctx := context.Background()
	f.texts["a dog"] = vec(0, 1, 0)
	for _, p := range neutralPrompts {
		f.texts[p] = vec(7, 6, 0.1)
	}
	var all []string
	for i := range 5 {
		all = append(all, vecPhoto(t, e, e.a, fmt.Sprintf("dog-%d", i), "2024-01-01T10:00:00", vec(0, 1, 0.1*float64(i))))
	}
	if got := smartNames(t, e.a, library.Query{Text: "a dog"}); len(got) != 5 {
		t.Fatalf("before: %v", got)
	}
	if _, err := e.svc.faceSet(ctx, e.a.u.ID, "faces-test"); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Trash(ctx, []string{all[0], all[3]}, true); err != nil {
		t.Fatal(err)
	}
	if n := e.svc.vec.size(); n != 3 {
		t.Fatalf("%d vectors in memory after purging 2 of 5", n)
	}
	e.svc.faces.mu.Lock()
	_, kept := e.svc.faces.set[e.a.u.ID]
	e.svc.faces.mu.Unlock()
	if kept {
		t.Fatal("the owner's faces stayed in memory after a purge")
	}
	// the index is still right after the swap: the 3 left, best first
	if got := smartNames(t, e.a, library.Query{Text: "a dog"}); !slices.Equal(got, []string{"dog-1.jpg", "dog-2.jpg", "dog-4.jpg"}) {
		t.Fatalf("after: %v", got)
	}
}

func TestVecIndexDrop(t *testing.T) {
	var x vecIndex
	x.loaded, x.model = true, "m"
	for i := range 6 {
		x.put("m", fmt.Sprint(i), int64(i%2), vec(i, (i+1)%8, 0))
	}
	x.drop([]string{"0", "5", "nope", "2"})
	if len(x.ids) != 3 || len(x.owner) != 3 || len(x.scale) != 3 || len(x.q) != 3*x.dim || len(x.pos) != 3 {
		t.Fatalf("after drop: %v", x.ids)
	}
	for _, id := range []string{"1", "3", "4"} {
		i, ok := x.pos[id]
		if !ok || x.ids[i] != id {
			t.Fatalf("%s lost its place", id)
		}
		var n int
		fmt.Sscan(id, &n)
		if s := x.at(i, vec(n, (n+1)%8, 0)); s < 0.99 {
			t.Fatalf("%s's vector moved wrong: %v", id, s)
		}
		if x.owner[i] != int64(n%2) {
			t.Fatalf("%s's owner moved wrong", id)
		}
	}
}

// maxRead records the largest single read.
type maxRead struct {
	r   io.ReaderAt
	mu  sync.Mutex
	big int
}

func (m *maxRead) ReadAt(p []byte, off int64) (int, error) {
	m.mu.Lock()
	m.big = max(m.big, len(p))
	m.mu.Unlock()
	return m.r.ReadAt(p, off)
}

// findMP4 reads a window at a time and finds the video wherever it falls
// against the windows' edges, as reading the whole file did.
func TestFindMP4InWindows(t *testing.T) {
	pic := picture(t, 7)
	// a decoy: "ftyp" inside the picture, not after its end
	decoy := append(append([]byte{}, pic[:len(pic)-2]...), append([]byte("\x00\x00\x00\x18ftypisom"), pic[len(pic)-2:]...)...)
	mp4 := append([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2"), bytes.Repeat([]byte{1}, 4000)...)
	big := append(append(append([]byte{}, decoy...), bytes.Repeat([]byte{0xFF, 0xD9, 0}, 400_000)...), mp4...)
	for _, file := range [][]byte{append(append([]byte{}, pic...), mp4...), append(append([]byte{}, decoy...), mp4...), big} {
		want := int64(len(file) - len(mp4))
		for _, chunk := range []int64{1, 3, 7, 64, 1000, 1027, 1 << 20} {
			if got := findMP4Window(bytes.NewReader(file), int64(len(file)), chunk); got != want {
				t.Fatalf("%d bytes, window %d: found at %d, want %d", len(file), chunk, got, want)
			}
		}
		// every offset of the window's edge against the box
		for chunk := int64(want - 1100); chunk < want+20; chunk++ {
			if chunk <= 0 {
				continue
			}
			if got := findMP4Window(bytes.NewReader(file), int64(len(file)), chunk); got != want {
				t.Fatalf("%d bytes, window %d: found at %d, want %d", len(file), chunk, got, want)
			}
		}
	}
	r := &maxRead{r: bytes.NewReader(big)}
	if got := findMP4(r, int64(len(big))); got != int64(len(big)-len(mp4)) {
		t.Fatalf("big: %d", got)
	}
	if r.big > 1<<20+2048 {
		t.Fatalf("read %d bytes at once", r.big)
	}
	if got := findMP4Window(bytes.NewReader(pic), int64(len(pic)), 100); got != -1 {
		t.Fatalf("a plain JPEG: %d", got)
	}
}

// The scan's join groups the same photos as checking photo by photo.
func TestDuplicateScanJoinGroupsAsPhotoByPhoto(t *testing.T) {
	groups := func(joinAt int) map[string]string {
		saved := dupJoinMin
		dupJoinMin = joinAt
		defer func() { dupJoinMin = saved }()
		e := newEnv(t)
		withML(e, newFakeML(), MLSwitches{Duplicates: true})
		vs := synthLibrary(400, 5)
		for i, v := range vs {
			vecPhoto(t, e, e.a, fmt.Sprintf("p%03d", i), "2024-01-01T10:00:00", v)
		}
		for i, v := range vs[:50] { // b's: the same pictures, never grouped with a's
			vecPhoto(t, e, e.b, fmt.Sprintf("b%03d", i), "2024-01-01T10:00:00", v)
		}
		if n := e.svc.scanDuplicates(context.Background()); n != 450 {
			t.Fatalf("checked %d of 450", n)
		}
		// each photo → the smallest name of its group (the group's ids differ between runs)
		rows, err := e.st.DB.Query(`SELECT a.name, (SELECT MIN(b.name) FROM native_duplicates d2 JOIN native_assets b ON b.id=d2.asset_id WHERE d2.group_id=d.group_id), a.owner_id
			FROM native_duplicates d JOIN native_assets a ON a.id=d.asset_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var n, g string
			var o int64
			_ = rows.Scan(&n, &g, &o)
			if n[0] != g[0] {
				t.Fatalf("%s grouped with %s: another person's", n, g)
			}
			out[n] = g
		}
		return out
	}
	one, all := groups(1<<30), groups(10)
	if len(one) < 10 {
		t.Fatalf("only %d photos in groups", len(one))
	}
	if fmt.Sprint(one) != fmt.Sprint(all) {
		t.Fatalf("photo by photo %v\njoin %v", one, all)
	}
}
