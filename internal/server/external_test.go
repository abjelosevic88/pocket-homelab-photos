package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

func TestExternalLibraryAndFaceModelHTTP(t *testing.T) {
	s, _ := shareServer(t)
	ctx := context.Background()

	// Make a@example.com admin and create member b@example.com.
	uA, err := s.store.GetUserByEmail(ctx, "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE users SET role='admin' WHERE id=?`, uA.ID); err != nil {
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
	sessB, err := s.store.CreateSession(ctx, uB.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ckA := &http.Cookie{Name: sessionCookie, Value: sessA}
	ckB := &http.Cookie{Name: sessionCookie, Value: sessB}

	call := func(method, path, body string, ck *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Pocket-Source", "web")
		r.AddCookie(ck)
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		return w
	}

	// Non-admin cannot add external library.
	extDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(extDir, "a.jpg"), testJPEGBytes(t, 120, 80, 40), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := call("POST", "/api/v1/library/external?scan=0", `{"name":"NAS","path":"`+extDir+`"}`, ckB); w.Code != 403 {
		t.Fatalf("non-admin add external: want 403, got %d", w.Code)
	}

	// Admin adds external library, scans synchronously, lists, then removes (file stays on disk).
	w := call("POST", "/api/v1/library/external?scan=0", `{"name":"NAS","path":"`+extDir+`"}`, ckA)
	if w.Code != 201 {
		t.Fatalf("admin add external: %d %s", w.Code, w.Body.String())
	}
	var ext struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ext); err != nil || ext.ID == 0 {
		t.Fatalf("decode external: %s", w.Body.String())
	}
	w = call("POST", "/api/v1/library/external/"+strconv.FormatInt(ext.ID, 10)+"/scan?wait=1", `{}`, ckA)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"added":1`) {
		t.Fatalf("scan external: %d %s", w.Code, w.Body.String())
	}
	w = call("GET", "/api/v1/library/external", "", ckA)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"asset_count":1`) {
		t.Fatalf("list external: %d %s", w.Code, w.Body.String())
	}
	if w := call("DELETE", "/api/v1/library/external/"+strconv.FormatInt(ext.ID, 10), "", ckA); w.Code != 204 {
		t.Fatalf("delete external: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(extDir, "a.jpg")); err != nil {
		t.Fatalf("external file was deleted on disk: %v", err)
	}

	// Face model switch in ML settings (sface <-> buffalo_l).
	w = call("PUT", "/api/v1/library/ml", `{"face_model":"buffalo_l"}`, ckA)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"face_model":"buffalo_l"`) {
		t.Fatalf("switch face_model to buffalo_l: %d %s", w.Code, w.Body.String())
	}
	w = call("PUT", "/api/v1/library/ml", `{"face_model":"sface"}`, ckA)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"face_model":"sface"`) {
		t.Fatalf("switch face_model back to sface: %d %s", w.Code, w.Body.String())
	}
}
