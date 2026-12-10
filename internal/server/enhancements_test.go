package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

func TestEnhancements0280(t *testing.T) {
	s, a := shareServer(t)
	ctx := context.Background()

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

	up1, err := a.Upload(ctx, library.Upload{Name: "one.jpg", Body: bytes.NewReader(testJPEGBytes(t, 220, 40, 40))})
	if err != nil {
		t.Fatal(err)
	}
	up2, err := a.Upload(ctx, library.Upload{Name: "two.jpg", Body: bytes.NewReader(testJPEGBytes(t, 40, 80, 220))})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.native.RunPending(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Edit date/time & GPS location + reverse-geocode + clear_location
	w := call("PATCH", "/api/v1/photos/assets/"+up1.ID, `{"taken_at":"2023-07-15T14:30:00Z","lat":48.2082,"lon":16.3738,"rating":5}`, ckA)
	if w.Code != 200 {
		t.Fatalf("PATCH date/location: %d %s", w.Code, w.Body.String())
	}
	var updated library.Asset
	if err := json.Unmarshal(w.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(updated.TakenAt, "2023-07-15") {
		t.Fatalf("expected updated taken_at 2023-07-15..., got %q", updated.TakenAt)
	}
	if updated.Place == nil || updated.Place.Lat == nil || *updated.Place.Lat < 48 || *updated.Place.Lat > 49 {
		t.Fatalf("expected updated lat ~48.2, got %+v", updated.Place)
	}
	if updated.Rating != 5 {
		t.Fatalf("expected rating 5, got %d", updated.Rating)
	}

	// Search by rating_min & country (if reverse-geocoded)
	w = call("POST", "/api/v1/photos/search", `{"rating_min":4}`, ckA)
	if w.Code != 200 {
		t.Fatalf("search rating_min: %d %s", w.Code, w.Body.String())
	}
	var page library.Page
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != up1.ID {
		t.Fatalf("rating_min search want 1 item (%s), got %d", up1.ID, len(page.Items))
	}

	// Clear location
	w = call("PATCH", "/api/v1/photos/assets/"+up1.ID, `{"clear_location":true}`, ckA)
	if w.Code != 200 {
		t.Fatalf("PATCH clear_location: %d %s", w.Code, w.Body.String())
	}
	var cleared library.Asset
	if err := json.Unmarshal(w.Body.Bytes(), &cleared); err != nil {
		t.Fatal(err)
	}
	if cleared.Place != nil && cleared.Place.Lat != nil {
		t.Fatalf("expected cleared location, got %+v", cleared.Place)
	}

	// 2. Album cover_id & description
	al, err := a.CreateAlbum(ctx, "Summer", []string{up1.ID, up2.ID})
	if err != nil {
		t.Fatal(err)
	}
	w = call("PATCH", "/api/v1/photos/albums/"+al.ID, `{"name":"Summer 2023","description":"Trip to Vienna","cover_id":"`+up2.ID+`"}`, ckA)
	if w.Code != 200 {
		t.Fatalf("PATCH album: %d %s", w.Code, w.Body.String())
	}
	var patchedAlbum library.Album
	if err := json.Unmarshal(w.Body.Bytes(), &patchedAlbum); err != nil {
		t.Fatal(err)
	}
	if patchedAlbum.Name != "Summer 2023" || patchedAlbum.Description != "Trip to Vienna" || patchedAlbum.CoverID != up2.ID {
		t.Fatalf("unexpected patched album: %+v", patchedAlbum)
	}

	// 3. Album activity (comments & likes) by owner and invited member
	if w := call("PUT", "/api/v1/photos/albums/"+al.ID+"/members", `{"email":"b@example.com","role":"viewer"}`, ckA); w.Code != 200 && w.Code != 201 && w.Code != 204 {
		t.Fatalf("add album member: %d %s", w.Code, w.Body.String())
	}
	w = call("POST", "/api/v1/photos/albums/"+al.ID+"/activity", `{"kind":"comment","body":"Great trip!"}`, ckB)
	if w.Code != 201 {
		t.Fatalf("POST comment by member: %d %s", w.Code, w.Body.String())
	}
	w = call("POST", "/api/v1/photos/albums/"+al.ID+"/activity", `{"kind":"like","asset_id":"`+up1.ID+`"}`, ckA)
	if w.Code != 201 {
		t.Fatalf("POST like by owner: %d %s", w.Code, w.Body.String())
	}
	var likeResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &likeResp)

	w = call("GET", "/api/v1/photos/albums/"+al.ID+"/activity", "", ckA)
	if w.Code != 200 {
		t.Fatalf("GET activity: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Great trip!") || !strings.Contains(w.Body.String(), `"kind":"like"`) {
		t.Fatalf("unexpected activity list: %s", w.Body.String())
	}

	w = call("DELETE", "/api/v1/photos/albums/"+al.ID+"/activity/"+likeResp.ID, "", ckA)
	if w.Code != 204 {
		t.Fatalf("DELETE activity: %d %s", w.Code, w.Body.String())
	}

	// 4. Collage creation
	w = call("POST", "/api/v1/photos/creations/collage", `{"ids":["`+up1.ID+`","`+up2.ID+`"]}`, ckA)
	if w.Code != 201 {
		t.Fatalf("POST collage: %d %s", w.Code, w.Body.String())
	}
	var collage library.Asset
	if err := json.Unmarshal(w.Body.Bytes(), &collage); err != nil {
		t.Fatal(err)
	}
	if collage.ID == "" || !strings.HasPrefix(collage.Name, "Collage_") {
		t.Fatalf("unexpected collage asset: %+v", collage)
	}
}
