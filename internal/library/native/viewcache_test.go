package native

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

func TestViewKeyDelimiters(t *testing.T) {
	a := viewKey("city=? AND from>=?", []any{"ab", "c"})
	b := viewKey("city=? AND from>=?", []any{"a", "bc"})
	if a == b {
		t.Fatalf("viewKey collided for distinct string args: %q", a)
	}
}

// The month lists and visible photos kept in memory (viewcache.go) never show
// what was: after every kind of change that can move a photo in or out of a
// view, each view's kept answer is what the catalog says now.
func TestViewCacheFollowsEveryChange(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(7, 7))
	var ids []string
	for i := range 120 {
		ids = append(ids, photo(t, e, e.a, fmt.Sprintf("p%03d", i), fmt.Sprintf("20%02d-%02d-10T10:00:00", 20+i%5, 1+i%12)))
	}
	al, err := e.a.CreateAlbum(ctx, "Trip", ids[:30])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.ShareAlbum(ctx, al.ID, library.MemberInput{Email: "b@example.com", Role: "viewer"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB.Exec(`INSERT INTO native_people(id, owner_id, created_at, updated_at) VALUES('p1', ?, '', '')`, e.a.u.ID); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	views := []struct {
		l *Lib
		q library.Query
	}{
		{e.a, library.Query{}},
		{e.a, library.Query{Favorite: &yes}},
		{e.a, library.Query{Archived: &yes}},
		{e.a, library.Query{Archived: &no, Kind: "image"}},
		{e.a, library.Query{Trashed: true}},
		{e.a, library.Query{AlbumID: al.ID}},
		{e.b, library.Query{AlbumID: al.ID}},
		{e.b, library.Query{}},
		{e.a, library.Query{PersonID: "p1"}},
		{e.a, library.Query{City: "Tivat"}},
	}
	check := func(step string) {
		t.Helper()
		for _, v := range views {
			where, args := v.l.where(ctx, v.q)
			got, err := v.l.Timeline(ctx, v.q)
			if err != nil {
				t.Fatal(err)
			}
			m, err := v.l.monthCounts(ctx, where, args, nil)
			if err != nil {
				t.Fatal(err)
			}
			if want := m.buckets(); !slices.Equal(got, want) {
				t.Fatalf("%s: months of %+v: kept %v, catalog %v", step, v.q, got, want)
			}
			vis, err := e.svc.visibleIDs(ctx, where, args)
			if err != nil {
				t.Fatal(err)
			}
			now, err := e.svc.visibleNow(ctx, where, args)
			if err != nil {
				t.Fatal(err)
			}
			vis, now = slices.Sorted(slices.Values(vis)), slices.Sorted(slices.Values(now))
			if !slices.Equal(vis, now) {
				t.Fatalf("%s: visible of %+v: kept %d, catalog %d", step, v.q, len(vis), len(now))
			}
		}
	}
	check("start")
	pick := func() string { return ids[rng.IntN(len(ids))] }
	ops := []struct {
		name string
		sql  func() (string, []any)
	}{
		{"favourite", func() (string, []any) {
			return `UPDATE native_assets SET favorite=1-favorite WHERE id=?`, []any{pick()}
		}},
		{"archive", func() (string, []any) {
			return `UPDATE native_assets SET archived=1-archived WHERE id=?`, []any{pick()}
		}},
		{"trash", func() (string, []any) {
			return `UPDATE native_assets SET trashed_at=CASE WHEN trashed_at IS NULL THEN '2026-12-09' END WHERE id=?`, []any{pick()}
		}},
		{"move in time", func() (string, []any) {
			return `UPDATE native_assets SET sort_at=? WHERE id=?`, []any{fmt.Sprintf("20%02d-%02d-01T08:00:00", 18+rng.IntN(8), 1+rng.IntN(12)), pick()}
		}},
		{"place", func() (string, []any) {
			return `UPDATE native_assets SET city=CASE WHEN city='' THEN 'Tivat' ELSE '' END WHERE id=?`, []any{pick()}
		}},
		{"new upload, not read yet", func() (string, []any) {
			id := NewID()
			ids = append(ids, id)
			return `INSERT INTO native_assets(id, owner_id, checksum, path, name, kind, size, sort_at, added_at, status) VALUES(?,?,?,?,'n.jpg','image',1,'2026-01-05T00:00:00','x','new')`,
				[]any{id, e.a.u.ID, id, "originals/" + id}
		}},
		{"metadata read", func() (string, []any) {
			return `UPDATE native_assets SET status='ready' WHERE id=(SELECT id FROM native_assets WHERE status='new' LIMIT 1)`, nil
		}},
		{"a video of a Live Photo", func() (string, []any) {
			return `UPDATE native_assets SET live_of=CASE WHEN live_of IS NULL THEN 'x' END, kind='video' WHERE id=?`, []any{pick()}
		}},
		{"stack", func() (string, []any) {
			s := NewID()
			if _, err := e.st.DB.Exec(`INSERT INTO native_stacks(id, owner_id, primary_id, created_at) VALUES(?,?,?, '')`, s, e.a.u.ID, pick()); err != nil {
				t.Fatal(err)
			}
			return `UPDATE native_assets SET stack_id=? WHERE id IN (?,?)`, []any{s, pick(), pick()}
		}},
		{"unstack", func() (string, []any) {
			return `DELETE FROM native_stacks WHERE id=(SELECT id FROM native_stacks LIMIT 1)`, nil
		}},
		{"into the album", func() (string, []any) {
			return `INSERT OR IGNORE INTO native_album_assets(album_id, asset_id, added_at) VALUES(?,?,'')`, []any{al.ID, pick()}
		}},
		{"out of the album", func() (string, []any) {
			return `DELETE FROM native_album_assets WHERE album_id=? AND asset_id=?`, []any{al.ID, pick()}
		}},
		{"album unshared or shared", func() (string, []any) {
			var n int
			_ = e.st.DB.QueryRow(`SELECT COUNT(1) FROM native_album_members WHERE album_id=?`, al.ID).Scan(&n)
			if n > 0 {
				return `DELETE FROM native_album_members WHERE album_id=?`, []any{al.ID}
			}
			return `INSERT INTO native_album_members(album_id, user_id, role, added_at) VALUES(?,?,'viewer','')`, []any{al.ID, e.b.u.ID}
		}},
		{"a face found", func() (string, []any) {
			return `INSERT INTO native_faces(id, asset_id, person_id, x1, y1, x2, y2, created_at) VALUES(?,?,'p1',0,0,1,1,'')`, []any{NewID(), pick()}
		}},
		{"a face moved to no one", func() (string, []any) {
			return `UPDATE native_faces SET person_id=CASE WHEN person_id IS NULL THEN 'p1' END WHERE id=(SELECT id FROM native_faces ORDER BY random() LIMIT 1)`, nil
		}},
		{"deleted for good", func() (string, []any) {
			i := rng.IntN(len(ids))
			id := ids[i]
			ids = slices.Delete(ids, i, i+1)
			return `DELETE FROM native_assets WHERE id=?`, []any{id}
		}},
	}
	for i := range 400 {
		op := ops[rng.IntN(len(ops))]
		q, args := op.sql()
		if _, err := e.st.DB.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		if rng.IntN(3) > 0 { // sometimes several changes before the next look
			check(fmt.Sprintf("step %d (%s)", i, op.name))
		}
	}
	// a person deleted: their faces go to no one (ON DELETE SET NULL)
	if _, err := e.st.DB.Exec(`DELETE FROM native_people WHERE id='p1'`); err != nil {
		t.Fatal(err)
	}
	check("person deleted")
}

// Uploads hold the ingest lock only while placing their original: the same
// bytes sent eight times at once are still one photo with one original.
func TestSameBytesAtOnceAreOnePhoto(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	pic := picture(t, 42)
	type res struct {
		id  string
		dup bool
		err error
	}
	out := make(chan res, 8)
	for i := range 8 {
		go func() {
			up, err := e.a.Upload(ctx, library.Upload{Name: fmt.Sprintf("IMG_%d.JPG", i%2), Body: bytes.NewReader(pic)})
			if err != nil {
				out <- res{err: err}
				return
			}
			out <- res{id: up.ID, dup: up.Duplicate}
		}()
	}
	ids := map[string]bool{}
	fresh := 0
	for range 8 {
		r := <-out
		if r.err != nil {
			t.Fatal(r.err)
		}
		ids[r.id] = true
		if !r.dup {
			fresh++
		}
	}
	if len(ids) != 1 || fresh != 1 {
		t.Fatalf("%d IDs, %d not duplicates: want 1 and 1", len(ids), fresh)
	}
	if n := count(t, e, `1`); n != 1 {
		t.Fatalf("%d photos in the catalog", n)
	}
	if o := originals(t, e); len(o) != 1 {
		t.Fatalf("%d originals on disk: %v", len(o), o)
	}
}

// A Live Photo's halves without a ContentIdentifier pair by file name, in
// any case (the index on lower(name) must not lose a pair the LIKE found),
// and not with a name that only starts the same.
func TestLivePairsByNameInAnyCase(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	put := func(name, kind string) string {
		id := NewID()
		if _, err := e.st.DB.Exec(`INSERT INTO native_assets(id, owner_id, checksum, path, name, kind, size, sort_at, added_at, status, duration_ms) VALUES(?,?,?,?,?,?,1,'2024-01-01T10:00:00','x','ready',2500)`,
			id, e.a.u.ID, id, "originals/"+id, name, kind); err != nil {
			t.Fatal(err)
		}
		return id
	}
	img := put("IMG_0042.JPG", "image")
	put("IMG_00421.mov", "video") // starts the same: not its half
	vid := put("img_0042.mov", "video")
	r, err := e.svc.get(ctx, e.st.DB, vid)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.pair(ctx, r)
	var liveOf string
	_ = e.st.DB.QueryRow(`SELECT COALESCE(live_of,'') FROM native_assets WHERE id=?`, vid).Scan(&liveOf)
	if liveOf != img {
		t.Fatalf("the video is the half of %q, want %q", liveOf, img)
	}
}
