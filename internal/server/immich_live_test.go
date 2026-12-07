package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/config"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/immichcontract"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/librarytest"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mover"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// warnings collects what Pocket Photos logs at Warn or above, so a live test can fail on it.
type warnings struct {
	mu  sync.Mutex
	got []string
}

func (w *warnings) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (w *warnings) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool { b.WriteString(" " + a.String()); return true })
	w.mu.Lock()
	w.got = append(w.got, b.String())
	w.mu.Unlock()
	return nil
}
func (w *warnings) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warnings) WithGroup(string) slog.Handler      { return w }

// TestLiveImmich runs Pocket Photos' own Immich code against a live Immich that the contract
// run (internal/immichcontract TestLive) has just set up: IMMICH_LIVE_URL and
// IMMICH_CONTRACT_STATE, as scripts/immich-live/run.sh sets them. It covers bundled account
// setup, the scan catch-up, imports, place names, search, records, permissions between two
// people and media byte ranges through the proxy.
func TestLiveImmich(t *testing.T) {
	base := os.Getenv("IMMICH_LIVE_URL")
	if base == "" {
		t.Skip("IMMICH_LIVE_URL not set (scripts/immich-live/run.sh)")
	}
	raw, err := os.ReadFile(os.Getenv("IMMICH_CONTRACT_STATE"))
	if err != nil {
		t.Fatal(err)
	}
	var st immichcontract.State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	dir := t.TempDir()
	warn := &warnings{}
	log := slog.New(warn)
	db, err := store.Open(filepath.Join(dir, "live.db"), log)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := &config.Config{DataDir: dir, ImmichURL: base, ImmichPublicURL: base, ImmichBundled: "true", AuthMode: "local", SessionTTL: time.Hour, BaseURL: "https://photos.example"}
	s := New(cfg, db, log, nil)
	if err := s.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}

	// ---- bundled account setup: the administrator the contract made is Pocket's ----
	if err := s.sealKV(ctx, kvBundledAdmin, st.Vars["adminPassword"]); err != nil {
		t.Fatal(err)
	}
	if err := s.setupBundled(ctx); err != nil {
		t.Fatalf("bundled setup: %v", err)
	}
	s.setBundled(true, "")
	upgraded := os.Getenv("IMMICH_LIVE_UPGRADED") == "1"
	suffix := ""
	if upgraded {
		suffix = "-after-upgrade"
	}
	newUser := func(email string) (*store.User, *http.Cookie) {
		u := &store.User{Email: email, Name: strings.Split(email, "@")[0], Role: "member"}
		if err := db.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
		tok, err := db.CreateSession(ctx, u.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return u, &http.Cookie{Name: sessionCookie, Value: tok}
	}
	u1, ck1 := newUser("carla" + suffix + "@live.invalid")
	u2, ck2 := newUser("dino" + suffix + "@live.invalid")
	c1, err := s.connection(ctx, u1)
	if err != nil {
		t.Fatalf("bundled account for the first person: %v", err)
	}
	if c1.Via != "bundled" {
		t.Fatalf("connection via %q, want bundled", c1.Via)
	}
	c2, err := s.connection(ctx, u2)
	if err != nil {
		t.Fatalf("bundled account for the second person: %v", err)
	}
	if email, pw := s.bundledLogin(ctx, u1.ID); email == "" || pw == "" {
		t.Fatal("no Immich login kept for the phone app")
	}
	w := request(s, "GET", "/api/v1/connection", nil, ck1)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"connected":true`) {
		t.Fatalf("connection: %d %s", w.Code, w.Body)
	}

	// ---- imports: an original goes in once; the same file again is a duplicate ----
	media := immichcontract.Media()
	upload := func(c *connection, file, name string) *library.Uploaded {
		data, err := fs.ReadFile(media, file)
		if err != nil {
			t.Fatal(err)
		}
		when := time.Date(2024, 6, 14, 18, 20, 0, 0, time.UTC)
		up, err := s.immichLib(c).Upload(ctx, library.Upload{Name: name, Body: bytes.NewReader(data), Taken: when, Modified: when})
		if err != nil {
			t.Fatalf("upload %s: %v", name, err)
		}
		return up
	}
	first := upload(c1, "lake.jpg", "lake.jpg")
	if first.Duplicate || first.ID == "" {
		t.Fatalf("import: %+v", first)
	}
	id := first.ID
	if again := upload(c1, "lake.jpg", "lake-again.jpg"); !again.Duplicate || again.ID != id {
		t.Fatalf("second import of the same file: %+v", again)
	}
	if other := upload(c2, "beach.jpg", "beach.jpg"); other.Duplicate || other.ID == "" {
		t.Fatalf("second person's import: %+v", other)
	}

	// ---- the scan catch-up queues missing scans without errors ----
	s.catchUpScans(ctx)

	// ---- place names for cloud photos ----
	lib1, lib2 := s.immichLib(c1), s.immichLib(c2)
	place, err := lib1.ReverseGeocode(ctx, 43.2967, 17.0178)
	if err != nil || place.Country == "" {
		t.Fatalf("reverse geocode: %+v %v", place, err)
	}

	// ---- search, one photo, records (walk + album names) ----
	var found []library.Asset
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
		page, err := lib1.Search(ctx, library.Query{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		found = page.Items
		if containsAsset(found, id) {
			break
		}
	}
	if !containsAsset(found, id) {
		t.Fatalf("the imported photo isn't found by search: %d results", len(found))
	}
	a, err := lib1.Asset(ctx, id)
	if err != nil || a.ID != id || a.Mime != "image/jpeg" {
		t.Fatalf("asset: %+v %v", a, err)
	}
	if out := s.photoOut(*a, true); out.ItemURL == "" || out.ThumbURL == "" || out.Title == "" {
		t.Fatalf("photo for Core tools: %+v", out)
	}
	n := 0
	if err := walkAssets(ctx, lib1, library.Query{}, 500, func(library.Asset) { n++ }); err != nil || n == 0 {
		t.Fatalf("records walk: %d %v", n, err)
	}
	if _, err := lib1.Albums(ctx); err != nil {
		t.Fatalf("albums: %v", err)
	}

	// ---- permissions: the second person can't see or open the first one's photo ----
	theirs, err := lib2.Search(ctx, library.Query{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if containsAsset(theirs.Items, id) {
		t.Fatal("the second person's search shows the first person's photo")
	}
	if _, err := lib2.Asset(ctx, id); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("second person opening the first one's photo: %v", err)
	}
	for _, path := range []string{"/original", "/thumbnail?size=preview", ""} {
		for _, base := range []string{"/api/v1/immich/assets/", "/api/v1/photos/assets/"} {
			if w := request(s, "GET", base+id+path, nil, ck2); w.Code < 400 {
				t.Fatalf("second person reached %s%s: %d", base, path, w.Code)
			}
		}
	}
	if w := request(s, "GET", "/api/v1/photos/assets/"+id+"/video", nil, ck2); w.Code < 400 {
		t.Fatalf("second person reached the video: %d", w.Code)
	}

	// ---- media through the proxy, with byte ranges ----
	r := httptest.NewRequest("GET", "/api/v1/immich/assets/"+id+"/original", nil)
	r.AddCookie(ck1)
	r.Header.Set("Range", "bytes=0-99")
	rec := httptest.NewRecorder()
	s.Router().ServeHTTP(rec, r)
	if rec.Code != 206 || rec.Body.Len() != 100 || !strings.HasPrefix(rec.Header().Get("Content-Range"), "bytes 0-99/") {
		t.Fatalf("original with a range: %d, %d bytes, %q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Range"))
	}
	// thumbnails are made in the background after an upload: give Immich a little time
	for _, size := range []string{"thumbnail", "preview", "fullsize"} {
		var w *httptest.ResponseRecorder
		for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(2 * time.Second) {
			w = request(s, "GET", "/api/v1/immich/assets/"+id+"/thumbnail?size="+size, nil, ck1)
			if w.Code != 404 || time.Now().After(deadline) {
				break
			}
		}
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
			t.Fatalf("thumbnail %s: %d %s", size, w.Code, w.Header().Get("Content-Type"))
		}
	}
	if w := request(s, "GET", "/api/v1/photos/"+id+"/picture", nil, ck1); w.Code != 200 {
		t.Fatalf("picture for AI: %d", w.Code)
	}
	if w := request(s, "GET", "/api/v1/photos?limit=5", nil, ck1); w.Code != 200 || !strings.Contains(w.Body.String(), id) {
		t.Fatalf("photo list for Core tools: %d %s", w.Code, w.Body)
	}

	// ---- the version check Pocket shows a banner from ----
	v, err := s.immichVersion(ctx, c1)
	if err != nil || v.String() == "" {
		t.Fatalf("Immich version: %v %v", v, err)
	}

	// ---- the suite every driver passes (internal/library/librarytest), as these two people ----
	settle := func(t *testing.T, p librarytest.Person, ids ...string) {
		t.Helper()
		for _, aid := range ids {
			for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(2 * time.Second) {
				a, err := p.Lib.Asset(ctx, aid)
				done := err == nil && a.Width > 0 && (a.Place == nil || a.Place.Lat == nil || a.Place.City != "")
				if done {
					if m, err := p.Lib.Media(ctx, aid, library.MediaThumbnail, library.MediaOptions{}); err == nil {
						m.Body.Close()
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatalf("Immich didn't finish %s in 3 minutes: %+v %v", aid, a, err)
				}
			}
		}
	}
	if os.Getenv("IMMICH_LIVE_SUITE") != "0" {
		t.Run("suite", func(t *testing.T) {
			librarytest.Run(t, librarytest.Env{
				A:        librarytest.Person{Lib: lib1, Email: u1.Email},
				B:        librarytest.Person{Lib: lib2, Email: u2.Email},
				Settle:   settle,
				Pictures: true,
			})
		})
	}

	// ---- a dry-run move of the first person's Immich library into a Pocket library ----
	t.Run("dry-run move", func(t *testing.T) {
		shot := func(n int) []byte {
			return librarytest.Photo(librarytest.Shot{Taken: time.Date(2022, 5, n, 10, 0, 0, 0, time.UTC), Lat: 43.3438, Lon: 17.8078, Make: "Move"})
		}
		var ids []string
		for n := 1; n <= 4; n++ {
			up, err := lib1.Upload(ctx, library.Upload{Name: fmt.Sprintf("MOVE_%d.JPG", n), Body: bytes.NewReader(shot(n))})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, up.ID)
		}
		settle(t, librarytest.Person{Lib: lib1}, ids...)
		yes := true
		if err := lib1.UpdateAssets(ctx, ids[:1], library.Patch{Favorite: &yes}); err != nil {
			t.Fatal(err)
		}
		if err := lib1.UpdateAssets(ctx, ids[1:2], library.Patch{Archived: &yes}); err != nil {
			t.Fatal(err)
		}
		if err := lib1.Trash(ctx, ids[3:4], false); err != nil {
			t.Fatal(err)
		}
		al, err := lib1.CreateAlbum(ctx, "Moving day", ids[:3])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lib1.ShareAlbum(ctx, al.ID, library.MemberInput{Email: u2.Email, Role: "editor"}); err != nil {
			t.Fatal(err)
		}
		if _, err := lib1.Stack(ctx, []string{ids[2], ids[0]}); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		reports, err := s.DryRunMove(ctx, DryRunOptions{TargetDir: target, Users: []string{u1.Email}, Options: mover.Options{Verify: true}})
		if err != nil || len(reports) != 1 {
			t.Fatalf("dry run: %v %v", reports, err)
		}
		r := reports[0]
		js, _ := json.MarshalIndent(r, "", "  ")
		t.Logf("report:\n%s", js)
		if !r.Matches || r.Verified != r.Source.Assets || r.Source.Albums < 1 || r.Source.AlbumMembers < 1 || r.Source.Stacks < 1 ||
			r.Source.Trashed < 1 || r.Source.Archived < 1 || r.Source.Favorites < 1 {
			t.Fatalf("the move doesn't match: %s", js)
		}
		for _, e := range r.Exceptions {
			t.Errorf("exception: %+v", e)
		}
		// the same run again brings nothing new
		again, err := s.DryRunMove(ctx, DryRunOptions{TargetDir: target, Users: []string{u1.Email}})
		if err != nil || len(again) != 1 || !again[0].Matches || again[0].Skipped != r.Source.Assets || again[0].Copied != 0 {
			t.Fatalf("a second run: %+v %v", again, err)
		}
	})

	time.Sleep(500 * time.Millisecond)
	warn.mu.Lock()
	defer warn.mu.Unlock()
	for _, line := range warn.got {
		t.Errorf("warning: %s", line)
	}
}

func containsAsset(list []library.Asset, id string) bool {
	for _, a := range list {
		if a.ID == id {
			return true
		}
	}
	return false
}
