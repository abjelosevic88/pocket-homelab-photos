package server

import (
	"bytes"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func bearer(s *Server, method, path, tok string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+tok)
	if method == "POST" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	return w
}

type uploadAnswer struct {
	ID        string `json:"id"`
	ChunkSize int64  `json:"chunk_size"`
	Chunks    int    `json:"chunks"`
	Received  []int  `json:"received"`
	Done      *struct {
		ID        string `json:"id"`
		Duplicate bool   `json:"duplicate"`
	} `json:"done"`
}

func startUpload(t *testing.T, s *Server, tok, name string, data []byte, sum string) (int, uploadAnswer) {
	t.Helper()
	if sum == "" {
		sum = fmt.Sprintf("%x", sha1.Sum(data))
	}
	b, _ := json.Marshal(map[string]any{"name": name, "size": len(data), "sha1": sum, "taken": "2026-12-07T11:38:00Z", "path": "/iPhone/2026/abc/" + name})
	w := bearer(s, "POST", "/api/v1/photos/uploads", tok, b)
	var a uploadAnswer
	_ = json.Unmarshal(w.Body.Bytes(), &a)
	return w.Code, a
}

func piece(data []byte, n int) []byte {
	from := int64(n) * uploadChunk
	to := min(from+uploadChunk, int64(len(data)))
	return data[from:to]
}

// A big file goes in pieces; after a break only the missing ones are sent,
// and it reaches the library once, when the last piece is there.
func TestResumableUpload(t *testing.T) {
	old := uploadChunk
	uploadChunk = 1000
	t.Cleanup(func() { uploadChunk = old })
	s := nativeServer(t)
	a, tok := phone(t, s, "a@example.com")
	_, tokB := phone(t, s, "b@example.com")
	pic := jpegOf(t, 7)
	for len(pic) < 2500 { // three pieces, the last one shorter
		pic = append(pic, 0)
	}

	code, up := startUpload(t, s, tok, "IMG_1878.JPG", pic, "")
	if code != 201 || up.Chunks != 3 || up.ChunkSize != 1000 || len(up.Received) != 0 {
		t.Fatalf("start → %d %+v", code, up)
	}
	base := "/api/v1/photos/uploads/" + up.ID + "/"
	if w := bearer(s, "PUT", base+"2", tok, piece(pic, 2)); w.Code != 202 {
		t.Fatalf("piece 2 → %d %s", w.Code, w.Body)
	}
	if w := bearer(s, "PUT", base+"0", tok, piece(pic, 0)[:600]); w.Code != 400 {
		t.Fatalf("a short piece → %d", w.Code)
	}
	if w := bearer(s, "PUT", base+"0", tok, piece(pic, 0)); w.Code != 202 {
		t.Fatalf("piece 0 → %d", w.Code)
	}
	if n := assets(t, s, a.ID); n != 0 {
		t.Fatalf("%d photos before the last piece", n)
	}
	// the phone was off: asking again says what is there
	if code, again := startUpload(t, s, tok, "IMG_1878.JPG", pic, ""); code != 200 || again.ID != up.ID || fmt.Sprint(again.Received) != "[0 2]" {
		t.Fatalf("resume → %d %+v", code, again)
	}
	if w := bearer(s, "GET", "/api/v1/photos/uploads/"+up.ID, tokB, nil); w.Code != 404 {
		t.Fatalf("someone else's upload → %d", w.Code)
	}
	if w := bearer(s, "PUT", base+"1", tokB, piece(pic, 1)); w.Code != 404 {
		t.Fatalf("someone else's piece → %d", w.Code)
	}
	if w := bearer(s, "PUT", base+"3", tok, []byte("x")); w.Code != 400 {
		t.Fatalf("a piece past the end → %d", w.Code)
	}
	w := bearer(s, "PUT", base+"1", tok, piece(pic, 1))
	id := w.Header().Get("X-Photo-ID")
	if w.Code != 201 || id == "" || w.Header().Get("X-Photo-Duplicate") != "false" {
		t.Fatalf("last piece → %d %s %v", w.Code, w.Body, w.Header())
	}
	if n := assets(t, s, a.ID); n != 1 {
		t.Fatalf("%d photos, want 1", n)
	}
	parts, _ := filepath.Glob(filepath.Join(s.uploadDir(up.ID), "part-*"))
	if len(parts) != 0 {
		t.Fatalf("pieces left: %v", parts)
	}
	// a piece sent again (the answer got lost) and the same file again: the same photo
	if w := bearer(s, "PUT", base+"1", tok, piece(pic, 1)); w.Code != 201 || w.Header().Get("X-Photo-ID") != id {
		t.Fatalf("piece again → %d %v", w.Code, w.Header())
	}
	if _, again := startUpload(t, s, tok, "IMG_1878.JPG", pic, ""); again.Done == nil || again.Done.ID != id {
		t.Fatalf("start again → %+v", again)
	}
	var path string
	_ = s.store.DB.QueryRow(`SELECT path FROM inbox_entries WHERE user_id=? AND asset_id=?`, a.ID, id).Scan(&path)
	if path != "/iPhone/2026/abc/IMG_1878.JPG" {
		t.Fatalf("inbox entry %q", path)
	}
	// the other person sending the same file gets their own photo
	if _, b := startUpload(t, s, tokB, "IMG_1878.JPG", pic, ""); b.ID == up.ID || b.Done != nil {
		t.Fatalf("B's upload %+v", b)
	}
	// the library has it already: nothing to send
	s.sweepUploads(time.Now().Add(3 * 24 * time.Hour))
	if _, err := os.Stat(s.uploadDir(up.ID)); !os.IsNotExist(err) {
		t.Fatalf("a finished upload is kept: %v", err)
	}
	if code, again := startUpload(t, s, tok, "IMG_1878.JPG", pic, ""); code != 200 || again.Done == nil || again.Done.ID != id || !again.Done.Duplicate {
		t.Fatalf("a file the library has → %d %+v", code, again)
	}
}

func TestResumableUploadChecksum(t *testing.T) {
	old := uploadChunk
	uploadChunk = 1000
	t.Cleanup(func() { uploadChunk = old })
	s := nativeServer(t)
	a, tok := phone(t, s, "a@example.com")
	pic := jpegOf(t, 9)
	wrong := fmt.Sprintf("%x", sha1.Sum([]byte("something else")))
	_, up := startUpload(t, s, tok, "IMG_1.JPG", pic, wrong)
	var last *httptest.ResponseRecorder
	for i := 0; i < up.Chunks; i++ {
		last = bearer(s, "PUT", fmt.Sprintf("/api/v1/photos/uploads/%s/%d", up.ID, i), tok, piece(pic, i))
	}
	if last.Code != 422 || !strings.Contains(last.Body.String(), "checksum") {
		t.Fatalf("wrong checksum → %d %s", last.Code, last.Body)
	}
	if n := assets(t, s, a.ID); n != 0 {
		t.Fatalf("%d photos added from a wrong file", n)
	}
	if _, err := os.Stat(s.uploadDir(up.ID)); !os.IsNotExist(err) {
		t.Fatalf("its pieces are kept")
	}
	// unfinished uploads go after a week
	_, up2 := startUpload(t, s, tok, "IMG_2.JPG", pic, "")
	s.sweepUploads(time.Now().Add(24 * time.Hour))
	if _, err := os.Stat(s.uploadDir(up2.ID)); err != nil {
		t.Fatal("swept too early")
	}
	s.sweepUploads(time.Now().Add(8 * 24 * time.Hour))
	if _, err := os.Stat(s.uploadDir(up2.ID)); !os.IsNotExist(err) {
		t.Fatal("not swept after a week")
	}
}
