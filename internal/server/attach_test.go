package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

func TestPocketAttach(t *testing.T) {
	f := newLibraries(t)
	mostar, clip, ana, vienna := f.seed()
	mostar["originalMimeType"] = "image/jpeg"
	mostar["exifInfo"].(map[string]any)["fileSizeInByte"] = 2048
	clip["originalMimeType"] = "video/quicktime"
	s := testServer(t, f.URL)
	alice, bob, carol := capPeople(t, s)

	// no words: Alice's library, newest first, photos and videos alike
	got := rows(t, okAnswer(t, s, alice, "/api/v1/pocket/attach"))
	if len(got) != 3 || got[0]["id"] != id(ana) || got[1]["id"] != id(clip) || got[2]["id"] != id(mostar) {
		t.Fatalf("newest first: %v", got)
	}
	if it := got[2]; it["kind"] != "photo" || it["title"] != "IMG_1.JPG" || it["sub"] != "25 Oct 2026 · Mostar" || it["mime"] != "image/jpeg" ||
		it["size"] != float64(2048) || it["date"] != "2026-10-25T12:44:13Z" || it["url"] != "/?photo="+id(mostar) || it["thumb"] != true {
		t.Fatalf("a photo: %v", it)
	}
	if got[1]["mime"] != "video/quicktime" || got[0]["mime"] != "image/jpeg" || got[0]["sub"] != "27 Oct 2026 · Ana and Marko" {
		t.Fatalf("mime from Immich, else from the name: %v", got)
	}
	asked := f.asked("/api/search/")
	if len(asked) != 1 || asked[0].key != "key-alice" || asked[0].path != "/api/search/metadata" {
		t.Fatalf("asked: %+v", asked)
	}
	if flt := asked[0].body["filter"].(map[string]any); flt["type"] != nil || flt["trashedAt"] == nil || flt["visibility"] == nil {
		t.Fatalf("filter: %v", flt)
	}

	// accept: images only asks Immich for images; videos only for videos; a PDF for nothing
	if got := rows(t, okAnswer(t, s, alice, "/api/v1/pocket/attach?accept=image/*")); len(got) != 2 || got[0]["id"] != id(ana) || got[1]["id"] != id(mostar) {
		t.Fatalf("images: %v", got)
	}
	if b := f.asked("/api/search/")[0].body; b["filter"].(map[string]any)["type"].(map[string]any)["eq"] != "IMAGE" {
		t.Fatalf("images asked as: %v", b)
	}
	if got := rows(t, okAnswer(t, s, alice, "/api/v1/pocket/attach?accept=video/*")); len(got) != 1 || got[0]["id"] != id(clip) {
		t.Fatalf("videos: %v", got)
	}
	f.asked("/api/")
	if got := rows(t, okAnswer(t, s, alice, "/api/v1/pocket/attach?accept=application/pdf")); len(got) != 0 || len(f.asked("/api/")) != 0 {
		t.Fatalf("a PDF: %v", got)
	}
	if got := rows(t, okAnswer(t, s, alice, "/api/v1/pocket/attach?kind=album")); len(got) != 0 {
		t.Fatalf("another kind: %v", got)
	}

	// a cursor walks the library a page at a time, to the end
	m := okAnswer(t, s, alice, "/api/v1/pocket/attach?limit=2")
	if got := rows(t, m); len(got) != 2 || got[0]["id"] != id(ana) || got[1]["id"] != id(clip) || m["next"] == nil {
		t.Fatalf("page 1: %v", m)
	}
	m = okAnswer(t, s, alice, "/api/v1/pocket/attach?limit=2&cursor="+m["next"].(string))
	if got := rows(t, m); len(got) != 1 || got[0]["id"] != id(mostar) || m["next"] != nil {
		t.Fatalf("page 2: %v", m)
	}

	// words: Immich's smart search, with its own cursor
	f.asked("/api/")
	m = okAnswer(t, s, alice, "/api/v1/pocket/attach?q=bridge&limit=2")
	if got := rows(t, m); len(got) != 2 || got[0]["id"] != id(mostar) || got[1]["id"] != id(clip) || m["next"] != "s2" {
		t.Fatalf("smart page 1: %v", m)
	}
	if b := f.asked("/api/search/")[0]; b.path != "/api/search/smart" || b.body["query"] != "bridge" {
		t.Fatalf("smart asked: %+v", b)
	}
	m = okAnswer(t, s, alice, "/api/v1/pocket/attach?q=bridge&limit=2&cursor=s2")
	if got := rows(t, m); len(got) != 1 || got[0]["id"] != id(ana) || m["next"] != nil {
		t.Fatalf("smart page 2: %v", m)
	}

	// only one's own: Bob sees his one photo, Carol (no library) nothing
	if got := rows(t, okAnswer(t, s, bob, "/api/v1/pocket/attach")); len(got) != 1 || got[0]["id"] != id(vienna) {
		t.Fatalf("bob: %v", got)
	}
	if got := rows(t, okAnswer(t, s, carol, "/api/v1/pocket/attach")); len(got) != 0 {
		t.Fatalf("carol: %v", got)
	}
	if code, _ := answer(t, s, nil, "GET", "/api/v1/pocket/attach"); code != 401 {
		t.Fatal("no sign-in →", code)
	}

	// the picker's thumbnail: own photos only, small pictures only
	thumb := func(who any, asset string) (int, string) {
		r := httptest.NewRequest("GET", "/api/v1/pocket/attach/"+asset+"/thumb", nil)
		switch v := who.(type) {
		case string:
			r.Header.Set("Authorization", "Bearer "+v)
		default:
			r.AddCookie(alice)
		}
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		return w.Code, w.Header().Get("Content-Type")
	}
	if code, ct := thumb(nil, id(mostar)); code != 200 || ct != "image/webp" {
		t.Fatal("alice's thumb →", code, ct)
	}
	if code, _ := thumb(nil, id(vienna)); code != 404 {
		t.Fatal("bob's photo for alice →", code)
	}
	if code, _ := thumb(nil, "../../users"); code != 404 {
		t.Fatal("not an id →", code)
	}
	f.thumbSize[id(mostar)] = 2 << 20
	if code, _ := thumb(nil, id(mostar)); code != 404 {
		t.Fatal("a huge thumb →", code)
	}
	f.down = true
	if code, m := answer(t, s, alice, "GET", "/api/v1/pocket/attach"); code != 500 || m["error"] != "the app could not answer" {
		t.Fatal("Immich down →", code, m)
	}
}

func TestPocketAttachLinkToken(t *testing.T) {
	f := newLibraries(t)
	mostar, _, _, vienna := f.seed()
	s, _ := newCapCore(t, f.URL)
	thumb := "/api/v1/pocket/attach/" + id(mostar) + "/thumb"
	for _, c := range []struct {
		tok, method, path string
		want              int
	}{
		{"pcx_alice_attach", "GET", "/api/v1/pocket/attach", 200},
		{"pcx_alice_attach", "GET", thumb, 200},
		{"pcx_bob_attach", "GET", thumb, 404}, // Alice's photo is not in Bob's library
		{"pcx_alice_attach", "GET", "/api/v1/pocket/search?q=x", 403},
		{"pcx_alice_attach", "GET", "/api/v1/photos/" + id(mostar), 403},
		{"pcx_alice_attach", "GET", "/api/v1/immich/assets/" + id(mostar) + "/original", 403},
		{"pcx_alice_attach", "GET", "/api/v1/pocket/backlinks?kind=photo&id=" + id(mostar), 403},
		{"pcx_alice_search", "GET", "/api/v1/pocket/attach", 403},
		{"pcx_alice_read", "GET", "/api/v1/pocket/attach", 403},
		{"pcx_alice_read", "GET", thumb, 403},
	} {
		if code, m := answer(t, s, c.tok, c.method, c.path); code != c.want {
			t.Errorf("%s %s %s → %d, want %d (%v)", c.tok, c.method, c.path, code, c.want, m)
		}
	}
	if got := rows(t, okAnswer(t, s, "pcx_bob_attach", "/api/v1/pocket/attach")); len(got) != 1 || got[0]["id"] != id(vienna) {
		t.Fatalf("bob through the picker: %v", got)
	}

	req := func(m, p string) bool {
		return linkAllows([]string{core.ScopeAttach}, httptest.NewRequest(m, p, nil))
	}
	if !req("GET", "/api/v1/pocket/attach") || !req("GET", thumb) || req("POST", "/api/v1/pocket/attach") ||
		req("GET", "/api/v1/pocket/attach/"+id(mostar)) || req("GET", "/api/v1/pocket/attach/a/b/thumb") || req("GET", "/api/v1/pocket/backlinks") {
		t.Fatal("pocket:attach opens exactly the list and the thumbnails")
	}
}

func TestManifestAttachAndEntities(t *testing.T) {
	s, fc := newCapCore(t, "")
	if _, err := s.core.Register(t.Context(), "key", s.manifest()); err != nil {
		t.Fatal(err)
	}
	m := fc.manifest
	at, _ := m["attach"].(map[string]any)
	if at == nil || at["what"] == "" || at["kinds"].([]any)[0] != "photo" {
		t.Fatalf("attach: %v", m["attach"])
	}
	ents, _ := m["entities"].([]any)
	var paths []string
	for _, e := range ents {
		paths = append(paths, e.(map[string]any)["kind"].(string)+"="+e.(map[string]any)["path"].(string))
	}
	if strings.Join(paths, " ") != "photo=/?photo={id} album=/albums/{id}" {
		t.Fatalf("entities: %v", paths)
	}
	found := false
	for _, o := range m["offers"].([]any) {
		found = found || o.(map[string]any)["scope"] == core.ScopeAttach
	}
	if !found {
		t.Fatal("no pocket:attach offer")
	}
}
