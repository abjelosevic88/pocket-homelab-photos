package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

func testJPEGBytes(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 24, 24))
	for y := range 24 {
		for x := range 24 {
			im.SetRGBA(x, y, color.RGBA{r, g, b, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, im, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestGuestUploadHTTP(t *testing.T) {
	s, a := shareServer(t)
	ctx := context.Background()

	up, err := a.Upload(ctx, library.Upload{Name: "init.jpg", Body: bytes.NewReader(testJPEGBytes(t, 10, 20, 30))})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.native.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	al, err := a.CreateAlbum(ctx, "Party", []string{up.ID})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)

	// Link without allow_upload must reject POST /upload with 404.
	roLink, err := a.CreateSharedLink(ctx, library.SharedLinkInput{AlbumID: al.ID, ExpiresAt: exp, AllowDownload: true})
	if err != nil {
		t.Fatal(err)
	}
	roPath := strings.TrimPrefix(roLink.URL, "https://photos.example")
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, httptest.NewRequest("POST", roPath+"/upload", nil))
	if w.Code != 404 {
		t.Fatalf("read-only link upload: want 404, got %d", w.Code)
	}

	// Link with allow_upload renders the upload form and accepts a JPEG upload.
	upLink, err := a.CreateSharedLink(ctx, library.SharedLinkInput{AlbumID: al.ID, ExpiresAt: exp, AllowUpload: true})
	if err != nil {
		t.Fatal(err)
	}
	upPath := strings.TrimPrefix(upLink.URL, "https://photos.example")
	w = get(s, upPath)
	if w.Code != 200 || !strings.Contains(w.Body.String(), upPath+"/upload") {
		t.Fatalf("upload link page missing upload form: code=%d", w.Code)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("files", "guest.jpg")
	_, _ = fw.Write(testJPEGBytes(t, 200, 150, 80))
	fw2, _ := mw.CreateFormFile("files", "bad.txt")
	_, _ = fw2.Write([]byte("not an image"))
	_ = mw.Close()

	req := httptest.NewRequest("POST", upPath+"/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w = httptest.NewRecorder()
	s.Router().ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "?uploaded=1") {
		t.Fatalf("guest upload redirect: code=%d loc=%q", w.Code, w.Header().Get("Location"))
	}
	if err := s.native.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	page, err := a.Search(ctx, library.Query{AlbumID: al.ID})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("album should have 2 items after guest upload: got %d err=%v", len(page.Items), err)
	}
}

func TestVaultAndPartnerHTTP(t *testing.T) {
	s, a := shareServer(t)
	ctx := context.Background()

	// Create second user B.
	uA, err := s.store.GetUserByEmail(ctx, "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	uB := &store.User{Email: "b@example.com", Name: "B", Role: "member"}
	if err := s.store.CreateUser(ctx, uB); err != nil {
		t.Fatal(err)
	}
	sessA, err := s.store.CreateSession(ctx, uA.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ckA := &http.Cookie{Name: sessionCookie, Value: sessA}

	up, err := a.Upload(ctx, library.Upload{Name: "v.jpg", Body: bytes.NewReader(testJPEGBytes(t, 90, 80, 70))})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.native.RunPending(ctx); err != nil {
		t.Fatal(err)
	}

	call := func(method, path, body string, cks ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Pocket-Source", "web")
		for _, c := range cks {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		return w
	}

	// Partner sharing endpoints.
	if w := call("PUT", "/api/v1/photos/partners", `{"email":"b@example.com"}`, ckA); w.Code != 200 {
		t.Fatalf("PUT partners: %d %s", w.Code, w.Body.String())
	}
	if w := call("GET", "/api/v1/photos/partners", "", ckA); w.Code != 200 || !strings.Contains(w.Body.String(), "b@example.com") {
		t.Fatalf("GET partners: %d %s", w.Code, w.Body.String())
	}
	if w := call("DELETE", "/api/v1/photos/partners?email=b@example.com&direction=out", "", ckA); w.Code != 204 {
		t.Fatalf("DELETE partners: %d %s", w.Code, w.Body.String())
	}

	// Vault PIN setup, lock asset, lock vault, verify hidden, unlock with PIN, verify visible.
	w := call("POST", "/api/v1/photos/locked/pin", `{"pin":"2468"}`, ckA)
	if w.Code != 200 {
		t.Fatalf("set PIN: %d %s", w.Code, w.Body.String())
	}
	if w := call("POST", "/api/v1/photos/assets/lock", `{"ids":["`+up.ID+`"]}`, ckA); w.Code != 200 {
		t.Fatalf("lock asset: %d %s", w.Code, w.Body.String())
	}
	// Without vault cookie, asset returns 404.
	if w := call("GET", "/api/v1/photos/assets/"+up.ID, "", ckA); w.Code != 404 {
		t.Fatalf("locked asset without vault cookie: want 404, got %d", w.Code)
	}
	// Unlock with wrong PIN -> 401.
	if w := call("POST", "/api/v1/photos/locked/unlock", `{"pin":"0000"}`, ckA); w.Code != 401 {
		t.Fatalf("wrong PIN: want 401, got %d", w.Code)
	}
	// Unlock with right PIN -> 200 + pp_vault cookie.
	w = call("POST", "/api/v1/photos/locked/unlock", `{"pin":"2468"}`, ckA)
	if w.Code != 200 {
		t.Fatalf("unlock PIN: %d %s", w.Code, w.Body.String())
	}
	var vaultCk *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == vaultCookieName {
			vaultCk = c
		}
	}
	if vaultCk == nil {
		t.Fatal("missing pp_vault cookie")
	}
	// With vault cookie, locked search and asset both succeed.
	w = call("POST", "/api/v1/photos/search", `{"locked":true}`, ckA, vaultCk)
	var page library.Page
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.Items[0].ID != up.ID {
		t.Fatalf("unlocked search: %d %s", w.Code, w.Body.String())
	}
	if w := call("GET", "/api/v1/photos/assets/"+up.ID, "", ckA, vaultCk); w.Code != 200 {
		t.Fatalf("locked asset with vault cookie: %d %s", w.Code, w.Body.String())
	}
}
