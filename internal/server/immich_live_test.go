package server

import (
	"bytes"
	"context"
	"encoding/json"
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
	cfg := &config.Config{DataDir: dir, ImmichURL: base, ImmichBundled: "true", AuthMode: "local", SessionTTL: time.Hour, BaseURL: "https://photos.example"}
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
	upload := func(c *connection, file, name string) (int, map[string]any) {
		data, err := fs.ReadFile(media, file)
		if err != nil {
			t.Fatal(err)
		}
		when := time.Date(2024, 6, 14, 18, 20, 0, 0, time.UTC)
		res, err := s.uploadToImmich(ctx, c, name, bytes.NewReader(data), when, when)
		if err != nil {
			t.Fatalf("upload %s: %v", name, err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	code, first := upload(c1, "lake.jpg", "lake.jpg")
	if code != 201 || first["status"] != "created" {
		t.Fatalf("import: %d %v", code, first)
	}
	id, _ := first["id"].(string)
	if code, again := upload(c1, "lake.jpg", "lake-again.jpg"); code != 200 || again["status"] != "duplicate" || again["id"] != id {
		t.Fatalf("second import of the same file: %d %v", code, again)
	}
	if code, other := upload(c2, "beach.jpg", "beach.jpg"); code != 201 || other["id"] == nil {
		t.Fatalf("second person's import: %d %v", code, other)
	}

	// ---- the scan catch-up queues missing scans without errors ----
	s.catchUpScans(ctx)

	// ---- place names for cloud photos ----
	city, country, err := s.reverseGeocode(ctx, c1, 43.2967, 17.0178)
	if err != nil || country == "" {
		t.Fatalf("reverse geocode: %q %q %v", city, country, err)
	}

	// ---- search, one photo, records (walk + album names) ----
	var found []immichAsset
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
		found, _, err = s.searchAssets(ctx, c1, "/search/metadata", map[string]any{"filter": map[string]any{"trashedAt": map[string]any{"eq": nil}}, "size": 50, "withExif": true})
		if err != nil {
			t.Fatal(err)
		}
		if containsAsset(found, id) {
			break
		}
	}
	if !containsAsset(found, id) {
		t.Fatalf("the imported photo isn't found by search: %d results", len(found))
	}
	a, err := s.asset(ctx, c1, id)
	if err != nil || a.ID != id || a.OriginalMimeType != "image/jpeg" {
		t.Fatalf("asset: %+v %v", a, err)
	}
	if out := s.photoOut(*a, true); out.ItemURL == "" || out.ThumbURL == "" || out.Title == "" {
		t.Fatalf("photo for Core tools: %+v", out)
	}
	n := 0
	if err := s.walkAssets(ctx, c1, map[string]any{"trashedAt": map[string]any{"eq": nil}}, true, 500, func(immichAsset) { n++ }); err != nil || n == 0 {
		t.Fatalf("records walk: %d %v", n, err)
	}
	if _, err := s.albumList(ctx, c1); err != nil {
		t.Fatalf("albums: %v", err)
	}

	// ---- permissions: the second person can't see or open the first one's photo ----
	theirs, _, err := s.searchAssets(ctx, c2, "/search/metadata", map[string]any{"filter": map[string]any{"trashedAt": map[string]any{"eq": nil}}, "size": 200})
	if err != nil {
		t.Fatal(err)
	}
	if containsAsset(theirs, id) {
		t.Fatal("the second person's search shows the first person's photo")
	}
	if _, err := s.asset(ctx, c2, id); err != errPhotoNotFound {
		t.Fatalf("second person opening the first one's photo: %v", err)
	}
	for _, path := range []string{"/original", "/thumbnail?size=preview", ""} {
		if w := request(s, "GET", "/api/v1/immich/assets/"+id+path, nil, ck2); w.Code < 400 {
			t.Fatalf("second person reached %s: %d", path, w.Code)
		}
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

	time.Sleep(500 * time.Millisecond)
	warn.mu.Lock()
	defer warn.mu.Unlock()
	for _, line := range warn.got {
		t.Errorf("warning: %s", line)
	}
}

func containsAsset(list []immichAsset, id string) bool {
	for _, a := range list {
		if a.ID == id {
			return true
		}
	}
	return false
}
