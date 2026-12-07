package server

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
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
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// nativeServer is an install with the Pocket library.
func nativeServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(filepath.Join(dir, "test.db"), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{DataDir: dir, AuthMode: "local", SessionTTL: time.Hour, LibraryDriver: library.DriverNative, LibraryDriverSet: true,
		LibraryDir: filepath.Join(dir, "library"), InboxEnabled: true, Timezone: "UTC", TrashFor: 30 * 24 * time.Hour, WatchAfter: "move", WatchEvery: time.Hour}
	s := New(cfg, st, log, nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

// phone is a person with an app password for the inbox.
func phone(t *testing.T, s *Server, email string) (*store.User, string) {
	t.Helper()
	u := &store.User{Email: email, Name: email, Role: "member"}
	if err := s.store.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	tok, _, err := s.store.CreateAPIToken(context.Background(), u.ID, "Phone backup")
	if err != nil {
		t.Fatal(err)
	}
	return u, tok
}

func jpegOf(t testing.TB, seed int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for i := range img.Pix {
		img.Pix[i] = uint8(i*seed + seed)
	}
	img.Set(1, 1, color.RGBA{uint8(seed), 1, 2, 255})
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, &jpeg.Options{Quality: 90})
	return b.Bytes()
}

func dav(s *Server, method, path, user, pass string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	if user != "" {
		r.SetBasicAuth(user, pass)
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	return w
}

func assets(t *testing.T, s *Server, owner int64) int {
	var n int
	if err := s.store.DB.QueryRow(`SELECT COUNT(1) FROM native_assets WHERE owner_id=?`, owner).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestInboxNative(t *testing.T) {
	s := nativeServer(t)
	a, tok := phone(t, s, "a@example.com")
	b, tokB := phone(t, s, "b@example.com")
	pic := jpegOf(t, 3)

	if w := dav(s, "PROPFIND", "/dav/", "", "", nil, nil); w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("no sign-in: %d", w.Code)
	}
	if w := dav(s, "PROPFIND", "/dav/", "a@example.com", "wrong", nil, nil); w.Code != 401 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	if w := dav(s, "OPTIONS", "/dav/", "a@example.com", tok, nil, nil); w.Code != 200 || !strings.Contains(w.Header().Get("DAV"), "1") {
		t.Fatalf("OPTIONS: %d %v", w.Code, w.Header())
	}
	if w := dav(s, "MKCOL", "/dav/Camera", "a@example.com", tok, nil, nil); w.Code != 201 {
		t.Fatalf("MKCOL: %d", w.Code)
	}
	// a PUT cut off midway: the server sees fewer bytes than Content-Length
	r := httptest.NewRequest(http.MethodPut, "/dav/Camera/IMG_0001.JPG", io.MultiReader(bytes.NewReader(pic[:len(pic)/2]), errReader{}))
	r.SetBasicAuth("a@example.com", tok)
	r.ContentLength = int64(len(pic))
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	if w.Code < 400 || assets(t, s, a.ID) != 0 {
		t.Fatalf("cut-off PUT: %d, %d assets", w.Code, assets(t, s, a.ID))
	}
	if w := dav(s, "PROPFIND", "/dav/Camera/IMG_0001.JPG", "a@example.com", tok, nil, map[string]string{"Depth": "0"}); w.Code != 404 {
		t.Fatalf("a cut-off file is listed: %d", w.Code)
	}
	// the retry, twice (the app didn't see the first answer), and a second app sending it under another name
	for i, name := range []string{"IMG_0001.JPG", "IMG_0001.JPG", "IMG_0001%20(1).JPG"} {
		w := dav(s, http.MethodPut, "/dav/Camera/"+name, "a@example.com", tok, bytes.NewReader(pic), map[string]string{"X-OC-Mtime": "1718382000"})
		if w.Code != 201 && w.Code != 204 {
			t.Fatalf("PUT %d: %d %s", i, w.Code, w.Body)
		}
	}
	if n := assets(t, s, a.ID); n != 1 {
		t.Fatalf("%d assets, want exactly one", n)
	}
	// the folder lists what arrived, with its size: the app sees it is there
	w = dav(s, "PROPFIND", "/dav/Camera/", "a@example.com", tok, nil, map[string]string{"Depth": "1"})
	if w.Code != 207 || !strings.Contains(w.Body.String(), "/dav/Camera/IMG_0001.JPG") || !strings.Contains(w.Body.String(), fmt.Sprintf("<D:getcontentlength>%d<", len(pic))) {
		t.Fatalf("PROPFIND: %d %s", w.Code, w.Body)
	}
	w = dav(s, "PROPFIND", "/dav/", "a@example.com", tok, nil, map[string]string{"Depth": "1"})
	if !strings.Contains(w.Body.String(), "<D:href>/dav/Camera/</D:href>") {
		t.Fatalf("the root doesn't list the folder: %s", w.Body)
	}
	// GET gives the original back
	w = dav(s, http.MethodGet, "/dav/Camera/IMG_0001.JPG", "a@example.com", tok, nil, nil)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), pic) {
		t.Fatalf("GET: %d, %d bytes", w.Code, w.Body.Len())
	}
	// b's inbox is b's: empty, and b's copy of the same photo is b's own
	w = dav(s, "PROPFIND", "/dav/Camera/", "b@example.com", tokB, nil, map[string]string{"Depth": "1"})
	if w.Code != 404 {
		t.Fatalf("b sees a's folder: %d", w.Code)
	}
	if w := dav(s, http.MethodGet, "/dav/Camera/IMG_0001.JPG", "b@example.com", tokB, nil, nil); w.Code != 404 {
		t.Fatalf("b reads a's file: %d", w.Code)
	}
	if w := dav(s, http.MethodPut, "/dav/IMG_0001.JPG", "b@example.com", tokB, bytes.NewReader(pic), nil); w.Code != 201 {
		t.Fatalf("b's PUT: %d", w.Code)
	}
	if assets(t, s, b.ID) != 1 || assets(t, s, a.ID) != 1 {
		t.Fatal("b's upload changed a's library")
	}
	// deleting in the inbox never deletes the photo
	if w := dav(s, http.MethodDelete, "/dav/Camera/IMG_0001.JPG", "a@example.com", tok, nil, nil); w.Code != 204 {
		t.Fatalf("DELETE: %d", w.Code)
	}
	if assets(t, s, a.ID) != 1 {
		t.Fatal("a DELETE in the inbox deleted the photo")
	}
	// sidecars are listed, not kept; other files are refused
	if w := dav(s, http.MethodPut, "/dav/Camera/IMG_0001.AAE", "a@example.com", tok, strings.NewReader("<plist/>"), nil); w.Code != 201 {
		t.Fatalf("AAE: %d", w.Code)
	}
	if w := dav(s, http.MethodPut, "/dav/Camera/notes.pdf", "a@example.com", tok, strings.NewReader("%PDF"), nil); w.Code != 415 {
		t.Fatalf("PDF: %d", w.Code)
	}
	if assets(t, s, a.ID) != 1 {
		t.Fatal("a sidecar became a photo")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// The inbox is the same whichever library is behind: here a library that
// only records what it was given (as the Immich driver would pass it on).
type recordingLib struct {
	library.Library
	mu     sync.Mutex
	got    map[string][]byte
	driver string
}

func (r *recordingLib) Driver() string   { return r.driver }
func (r *recordingLib) Instance() string { return "immich:test" }
func (r *recordingLib) Upload(ctx context.Context, u library.Upload) (*library.Uploaded, error) {
	b, err := io.ReadAll(u.Body)
	if err != nil {
		return nil, library.Errorf(library.ErrInvalid, "cut off")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, have := range r.got {
		if bytes.Equal(have, b) {
			return &library.Uploaded{ID: id, Duplicate: true}, nil
		}
	}
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(r.got)+1)
	r.got[id] = b
	return &library.Uploaded{ID: id}, nil
}

func TestInboxFeedsImmich(t *testing.T) {
	s := testServer(t, "http://immich.invalid")
	_, tok := phone(t, s, "a@example.com")
	rec := &recordingLib{got: map[string][]byte{}, driver: library.DriverImmichExternal}
	s.openLibrary = func(context.Context, *store.User) (library.Library, error) { return rec, nil }
	s.cfg.InboxEnabled = true
	pic := jpegOf(t, 7)
	// cut off: Immich is never sent half a file (the inbox keeps it until all of it arrived)
	r := httptest.NewRequest(http.MethodPut, "/dav/IMG_7.JPG", io.MultiReader(bytes.NewReader(pic[:10]), errReader{}))
	r.SetBasicAuth("a@example.com", tok)
	r.ContentLength = int64(len(pic))
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	if w.Code < 400 || len(rec.got) != 0 {
		t.Fatalf("cut-off PUT reached Immich: %d, %d", w.Code, len(rec.got))
	}
	for i := 0; i < 2; i++ {
		if w := dav(s, http.MethodPut, "/dav/IMG_7.JPG", "a@example.com", tok, bytes.NewReader(pic), nil); w.Code != 201 && w.Code != 204 {
			t.Fatalf("PUT: %d %s", w.Code, w.Body)
		}
	}
	if len(rec.got) != 1 {
		t.Fatalf("Immich got %d photos, want 1", len(rec.got))
	}
	spool, _ := os.ReadDir(filepath.Join(s.cfg.DataDir, "inbox-spool"))
	if len(spool) != 0 {
		t.Fatalf("%d files left in the spool", len(spool))
	}
}

func TestWatchedFolder(t *testing.T) {
	s := nativeServer(t)
	a, _ := phone(t, s, "a@example.com")
	root := t.TempDir()
	s.cfg.WatchDir = root
	s.cfg.WatchAfter = "move"
	dir := filepath.Join(root, "a@example.com", "Camera")
	_ = os.MkdirAll(dir, 0o755)
	old := time.Now().Add(-time.Minute)
	for i, name := range []string{"IMG_1.JPG", "IMG_2.JPG", "IMG_3.JPG.part"} {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, jpegOf(t, 20+i), 0o644)
		_ = os.Chtimes(p, old, old)
	}
	stranger := filepath.Join(root, "nobody@example.com")
	_ = os.MkdirAll(stranger, 0o755)
	_ = os.WriteFile(filepath.Join(stranger, "x.jpg"), jpegOf(t, 99), 0o644)
	st := &watchState{last: map[string]watchSeen{}, warned: map[string]bool{}}
	ctx := context.Background()
	_ = s.watchPass(ctx, st) // first sight: not settled yet
	if n := assets(t, s, a.ID); n != 0 {
		t.Fatalf("taken before it settled: %d", n)
	}
	_ = s.watchPass(ctx, st)
	if n := assets(t, s, a.ID); n != 2 {
		t.Fatalf("%d taken, want 2 (a .part file is still arriving)", n)
	}
	if _, err := os.Stat(filepath.Join(root, "a@example.com", ".imported", "Camera", "IMG_1.JPG")); err != nil {
		t.Fatalf("not moved to .imported: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stranger, "x.jpg")); err != nil {
		t.Fatal("a folder of no one was touched")
	}
	// the same photo dropped in again is the photo already there
	p := filepath.Join(dir, "again.jpg")
	_ = os.WriteFile(p, jpegOf(t, 20), 0o644)
	_ = os.Chtimes(p, old, old)
	_ = s.watchPass(ctx, st)
	_ = s.watchPass(ctx, st)
	if n := assets(t, s, a.ID); n != 2 {
		t.Fatalf("%d assets after a duplicate, want 2", n)
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the duplicate wasn't moved away")
	}
}

// The phone app asks which files are there before it sends them.
func TestCheckBeforeUpload(t *testing.T) {
	s := nativeServer(t)
	_, tok := phone(t, s, "a@example.com")
	_, tokB := phone(t, s, "b@example.com")
	pic := jpegOf(t, 5)
	sum := fmt.Sprintf("%x", sha1.Sum(pic))
	other := fmt.Sprintf("%x", sha1.Sum([]byte("not sent")))
	w := dav(s, "PUT", "/dav/iphone/IMG_0001.JPG", "", "", bytes.NewReader(pic), map[string]string{"Authorization": "Bearer " + tok})
	if w.Code != 201 {
		t.Fatalf("put %d %s", w.Code, w.Body)
	}
	id := strings.Trim(w.Header().Get("ETag"), `"`)
	check := func(tok string, sums ...string) (int, map[string]string) {
		b, _ := json.Marshal(map[string]any{"checksums": sums})
		r := httptest.NewRequest("POST", "/api/v1/photos/assets/check", bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("Content-Type", "application/json")
		rw := httptest.NewRecorder()
		s.Router().ServeHTTP(rw, r)
		var v struct {
			Have map[string]string `json:"have"`
		}
		_ = json.Unmarshal(rw.Body.Bytes(), &v)
		return rw.Code, v.Have
	}
	if code, have := check(tok, strings.ToUpper(sum), other); code != 200 || len(have) != 1 || have[sum] != id {
		t.Fatalf("check → %d %v (want %s)", code, have, id)
	}
	if _, have := check(tokB, sum); len(have) != 0 {
		t.Fatalf("someone else's photo shows: %v", have)
	}
	if code, _ := check(tok, "nope"); code != 400 {
		t.Fatalf("a bad checksum got %d", code)
	}
}
