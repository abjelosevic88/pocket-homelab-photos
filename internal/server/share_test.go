package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/config"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

func shareServer(t *testing.T) (*Server, *native.Lib) {
	t.Helper()
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(filepath.Join(dir, "test.db"), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{DataDir: dir, AuthMode: "local", SessionTTL: time.Hour, LibraryDriver: library.DriverNative, LibraryDriverSet: true,
		LibraryDir: filepath.Join(dir, "library"), Timezone: "UTC", TrashFor: 30 * 24 * time.Hour, WatchAfter: "move", WatchEvery: time.Hour,
		BaseURL: "https://photos.example", SecureCookies: true}
	s := New(cfg, st, log, nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	u := &store.User{Email: "a@example.com", Name: "A", Role: "member"}
	if err := st.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	return s, s.native.For(native.User{ID: u.ID, Email: u.Email})
}

func get(s *Server, path string, ck ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	for _, c := range ck {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	return w
}

func TestSharedLinkPages(t *testing.T) {
	s, a := shareServer(t)
	ctx := context.Background()
	var ids []string
	for i := 1; i <= 3; i++ {
		up, err := a.Upload(ctx, library.Upload{Name: "p.jpg", Body: bytes.NewReader(jpegOf(t, i))})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, up.ID)
	}
	if err := s.native.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	link, err := a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: ids[:2], ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), Password: "letmein!"})
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimPrefix(link.URL, "https://photos.example")

	// locked: the password page, nothing else
	w := get(s, path)
	if w.Code != 401 || !strings.Contains(w.Body.String(), `name="password"`) || strings.Contains(w.Body.String(), ids[0]) {
		t.Fatalf("locked page: %d\n%s", w.Code, w.Body)
	}
	for _, h := range []string{"Content-Security-Policy", "Referrer-Policy", "X-Robots-Tag"} {
		if w.Header().Get(h) == "" {
			t.Fatalf("no %s", h)
		}
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers %v", w.Header())
	}
	if w := get(s, path+"/media/"+ids[0]+"/thumbnail"); w.Code != 401 {
		t.Fatalf("media while locked: %d", w.Code)
	}
	post := func(pw string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(url.Values{"password": {pw}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://photos.example")
		r.RemoteAddr = "192.0.2.1:1234"
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		return w
	}
	if w := post("nope"); w.Code != 401 || len(w.Result().Cookies()) != 0 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	w = post("letmein!")
	if w.Code != 303 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("right password: %d %v", w.Code, w.Result().Cookies())
	}
	ck := w.Result().Cookies()[0]
	if !ck.HttpOnly || !ck.Secure || ck.Path != path || ck.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie %+v", ck)
	}

	w = get(s, path, ck)
	if w.Code != 200 || !strings.Contains(w.Body.String(), ids[0]) || !strings.Contains(w.Body.String(), ids[1]) || strings.Contains(w.Body.String(), ids[2]) {
		t.Fatalf("page: %d\n%s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "<script") || strings.Contains(w.Body.String(), "Download all") {
		t.Fatal("a script, or downloads that weren't allowed")
	}
	if w := get(s, path+"/photo/"+ids[1], ck); w.Code != 200 || !strings.Contains(w.Body.String(), "/media/"+ids[1]+"/preview") {
		t.Fatalf("photo page: %d", w.Code)
	}
	w = get(s, path+"/media/"+ids[0]+"/thumbnail", ck)
	if w.Code != 200 || w.Header().Get("ETag") == "" || w.Header().Get("Cache-Control") != mediaCache || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("thumbnail: %d %v", w.Code, w.Header())
	}
	for _, p := range []string{"/media/" + ids[2] + "/thumbnail", "/media/" + ids[0] + "/original", "/media/" + ids[0] + "/fullsize", "/photo/" + ids[2], "/download"} {
		if w := get(s, path+p, ck); w.Code != 404 {
			t.Fatalf("%s: %d, want 404", p, w.Code)
		}
	}
	// another link's cookie doesn't open this one, a forged key is the same 404 as a revoked one
	i := len(path) - 10
	c := byte('A')
	if path[i] == 'A' {
		c = 'B'
	}
	bad := path[:i] + string(c) + path[i+1:]
	if w := get(s, bad, ck); w.Code != 404 || !strings.Contains(w.Body.String(), "doesn't work") {
		t.Fatalf("forged key: %d", w.Code)
	}
	if err := a.DeleteSharedLink(ctx, link.ID); err != nil {
		t.Fatal(err)
	}
	if w := get(s, path, ck); w.Code != 404 {
		t.Fatalf("revoked: %d", w.Code)
	}
	if w := get(s, path+"/media/"+ids[0]+"/thumbnail", ck); w.Code != 404 {
		t.Fatalf("revoked media: %d", w.Code)
	}

	// guesses sent at once count at once: never more than the address's tries get checked
	link3, _ := a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: ids[:1], ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), Password: "letmein!"})
	path = strings.TrimPrefix(link3.URL, "https://photos.example")
	codes := make(chan int, 40)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); codes <- post("nope").Code }()
	}
	wg.Wait()
	close(codes)
	checked := 0
	for c := range codes {
		if c == 401 {
			checked++
		}
	}
	if checked > shareTriesPerAddr {
		t.Fatalf("%d passwords checked at once from one address, limit %d", checked, shareTriesPerAddr)
	}

	// too many wrong passwords from one address: 429, even with the right one
	link2, _ := a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: ids[:1], ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), Password: "letmein!", AllowDownload: true})
	path = strings.TrimPrefix(link2.URL, "https://photos.example")
	for i := 0; i < shareTriesPerAddr; i++ {
		post("nope")
	}
	if w := post("letmein!"); w.Code != 429 {
		t.Fatalf("after %d wrong: %d", shareTriesPerAddr, w.Code)
	}
}

func TestSharedLinkDownloads(t *testing.T) {
	s, a := shareServer(t)
	ctx := context.Background()
	up, _ := a.Upload(ctx, library.Upload{Name: "beach.jpg", Body: bytes.NewReader(jpegOf(t, 9))})
	_ = s.native.RunPending(ctx)
	link, err := a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: []string{up.ID}, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), AllowDownload: true, Label: `Summer "24"`})
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimPrefix(link.URL, "https://photos.example")
	if w := get(s, path); w.Code != 200 || !strings.Contains(w.Body.String(), "Download all") || !strings.Contains(w.Body.String(), "Summer &#34;24&#34;") {
		t.Fatalf("page %d\n%s", w.Code, w.Body)
	}
	w := get(s, path+"/media/"+up.ID+"/original")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("original %d %v", w.Code, w.Header())
	}
	w = get(s, path+"/download")
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "PK") || !strings.Contains(w.Header().Get("Content-Disposition"), "Summer") {
		t.Fatalf("zip %d %v", w.Code, w.Header())
	}
	// the app's own pages and API stay closed to the link
	if w := get(s, "/api/v1/photos/assets/"+up.ID+"/original"); w.Code != 401 {
		t.Fatalf("api without sign-in: %d", w.Code)
	}
}
