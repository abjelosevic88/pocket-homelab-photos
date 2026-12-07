package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/librarytest"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// The routes of phase 4 on the Pocket library: sharing an album between two
// people, stacks read and taken apart, a random pick, place names offline.
func TestNativeSharingStacksRandomRoutes(t *testing.T) {
	s := nativeServer(t)
	ctx := context.Background()
	signIn := func(email string) (*store.User, *http.Cookie) {
		u := &store.User{Email: email, Name: strings.Split(email, "@")[0], Role: "member"}
		if err := s.store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
		tok, err := s.store.CreateSession(ctx, u.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return u, &http.Cookie{Name: sessionCookie, Value: tok}
	}
	ua, ckA := signIn("ana@example.com")
	_, ckB := signIn("boris@example.com")
	l, err := s.library(ctx, ua)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for n := 1; n <= 2; n++ {
		up, err := l.Upload(ctx, library.Upload{Name: "IMG.JPG", Body: bytes.NewReader(librarytest.Photo(librarytest.Shot{Taken: time.Date(2020, 1, n, 9, 0, 0, 0, time.UTC), Lat: 48.8566, Lon: 2.3522}))})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, up.ID)
	}
	call := func(method, path string, body any, ck *http.Cookie, want int) []byte {
		t.Helper()
		w := request(s, method, path, body, ck)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
		}
		return w.Body.Bytes()
	}
	// place names come from the offline gazetteer (the app's own workers read the metadata)
	var a library.Asset
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		_ = s.native.RunPending(ctx)
		a = library.Asset{}
		_ = json.Unmarshal(call("GET", "/api/v1/photos/assets/"+ids[0], nil, ckA, 200), &a)
		b := library.Asset{}
		_ = json.Unmarshal(call("GET", "/api/v1/photos/assets/"+ids[1], nil, ckA, 200), &b)
		if a.Place != nil && b.Place != nil {
			break
		}
	}
	if a.Place == nil || a.Place.City != "Paris" || a.Place.Country != "France" {
		t.Fatalf("place: %+v", a.Place)
	}
	// who an album can be shared with: the others
	if b := string(call("GET", "/api/v1/photos/share-people", nil, ckA, 200)); !strings.Contains(b, "boris@example.com") || strings.Contains(b, "ana@example.com") {
		t.Fatalf("share-people: %s", b)
	}
	var al library.Album
	_ = json.Unmarshal(call("POST", "/api/v1/photos/albums", map[string]any{"name": "Paris", "ids": ids}, ckA, 201), &al)
	call("GET", "/api/v1/photos/albums/"+al.ID, nil, ckB, 404)
	call("PUT", "/api/v1/photos/albums/"+al.ID+"/members", map[string]string{"email": "boris@example.com", "role": "boss"}, ckA, 400)
	call("PUT", "/api/v1/photos/albums/"+al.ID+"/members", map[string]string{"email": "nobody@example.com", "role": "viewer"}, ckA, 400)
	call("PUT", "/api/v1/photos/albums/"+al.ID+"/members", map[string]string{"email": "boris@example.com", "role": "viewer"}, ckA, 200)
	if b := string(call("GET", "/api/v1/photos/albums/"+al.ID, nil, ckB, 200)); !strings.Contains(b, `"role":"viewer"`) {
		t.Fatalf("B's view of the album: %s", b)
	}
	call("GET", "/api/v1/photos/assets/"+ids[0]+"/original", nil, ckB, 200)
	call("PUT", "/api/v1/photos/albums/"+al.ID+"/members", map[string]string{"email": "boris@example.com", "role": "editor"}, ckB, 404)
	call("DELETE", "/api/v1/photos/albums/"+al.ID+"/members?email=boris@example.com", nil, ckB, 204) // leaving
	call("GET", "/api/v1/photos/assets/"+ids[0]+"/original", nil, ckB, 404)
	// stacks
	var st library.Stack
	_ = json.Unmarshal(call("POST", "/api/v1/photos/stacks", map[string]any{"ids": ids}, ckA, 201), &st)
	call("GET", "/api/v1/photos/stacks/"+st.ID, nil, ckB, 404)
	if b := string(call("GET", "/api/v1/photos/stacks/"+st.ID, nil, ckA, 200)); !strings.Contains(b, ids[1]) {
		t.Fatalf("stack: %s", b)
	}
	call("DELETE", "/api/v1/photos/stacks/"+st.ID, nil, ckA, 204)
	call("GET", "/api/v1/photos/stacks/"+st.ID, nil, ckA, 404)
	// random: a pick, no next page, no cursor allowed
	var page library.Page
	_ = json.Unmarshal(call("POST", "/api/v1/photos/search", map[string]any{"order": "random", "limit": 5}, ckA, 200), &page)
	if len(page.Items) != 2 || page.Next != "" {
		t.Fatalf("random: %+v", page)
	}
	call("POST", "/api/v1/photos/search", map[string]any{"order": "random", "cursor": "x"}, ckA, 400)
	call("POST", "/api/v1/photos/search", map[string]any{"order": "sideways"}, ckA, 400)
	// metadata search by the place name
	_ = json.Unmarshal(call("POST", "/api/v1/photos/search", map[string]any{"text": "paris", "match": "smart"}, ckA, 200), &page)
	if len(page.Items) != 2 {
		t.Fatalf("a smart search without ML finds by place: %+v", page)
	}
}
