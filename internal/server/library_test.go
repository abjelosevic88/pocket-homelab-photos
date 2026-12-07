package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/immich"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// Pocket's library contract (/api/v1/photos) against the recorded Immich: Pocket's
// shapes come out, Immich's never do.
func TestContractRoutesAgainstRecordedImmich(t *testing.T) {
	fake, ts := recordedImmich(t)
	s := testServer(t, ts.URL)
	s.cfg.BaseURL = "https://photos.example"
	s.cfg.ImmichPublicURL = "https://immich.example"
	_, ck, _ := connected(t, s, "anna@example.com")
	ids := fake.Set.IDs

	get := func(path string) map[string]any {
		t.Helper()
		w := request(s, "GET", path, nil, ck)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		noImmichJSON(t, path, w.Body.Bytes())
		var v map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return v
	}
	list := func(method, path string, body any) []any {
		t.Helper()
		w := request(s, method, path, body, ck)
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		noImmichJSON(t, path, w.Body.Bytes())
		var v []any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatalf("%s: %s", path, w.Body)
		}
		return v
	}

	f := get("/api/v1/photos/features")
	if f["driver"] != library.DriverImmichExternal || f["contract"] != core.PhotosContract {
		t.Fatalf("features: %v", f)
	}
	for _, name := range []string{"smart_search", "faces", "ocr", "map", "viewer_edits", "stacks", "shared_links"} {
		if st := f["features"].(map[string]any)[name].(map[string]any)["status"]; st != "ok" {
			t.Fatalf("feature %s: %v", name, st)
		}
	}

	w := request(s, "POST", "/api/v1/photos/search", map[string]any{"limit": 10}, ck)
	noImmichJSON(t, "search", w.Body.Bytes())
	var page library.Page
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) == 0 || page.Items[0].Name == "" || page.Items[0].Kind == "" {
		t.Fatalf("search: %d %s", w.Code, w.Body)
	}
	if b := string(fake.Bodies["POST /search/metadata"]); !strings.Contains(b, `"visibility":{"eq":"timeline"}`) || !strings.Contains(b, `"trashedAt":{"eq":null}`) {
		t.Fatalf("the library is asked for as Immich takes it: %s", b)
	}
	request(s, "POST", "/api/v1/photos/search", map[string]any{"text": "lake", "match": "smart"}, ck)
	if b := string(fake.Bodies["POST /search/smart"]); !strings.Contains(b, `"query":"lake"`) {
		t.Fatalf("smart search: %s", b)
	}
	a := get("/api/v1/photos/assets/" + ids["asset1"])
	if a["id"] != ids["asset1"] || a["name"] != "IMG_0001.JPG" || a["taken_at"] != "2024-06-14T18:20:00" || a["place"].(map[string]any)["city"] != "Makarska" || a["favorite"] != true {
		t.Fatalf("asset: %v", a)
	}
	if b := list("GET", "/api/v1/photos/timeline", nil); len(b) == 0 || b[0].(map[string]any)["date"] != "2024-06-01" {
		t.Fatalf("timeline: %v", b)
	}
	if al := list("GET", "/api/v1/photos/albums", nil); len(al) == 0 || al[0].(map[string]any)["name"] != "Summer 2024" || al[0].(map[string]any)["cover_id"] != ids["asset1"] {
		t.Fatalf("albums: %v", al)
	}
	if m := list("GET", "/api/v1/photos/memories", nil); len(m) == 0 || m[0].(map[string]any)["year"] != float64(2024) {
		t.Fatalf("memories: %v", m)
	}
	if m := list("GET", "/api/v1/photos/map", nil); len(m) == 0 || m[0].(map[string]any)["city"] != "Makarska" {
		t.Fatalf("map: %v", m)
	}
	if st := get("/api/v1/photos/stats"); st["total"] != float64(4) {
		t.Fatalf("stats: %v", st)
	}
	if p := get("/api/v1/photos/people"); p["items"] == nil {
		t.Fatalf("people: %v", p)
	}
	links := list("GET", "/api/v1/photos/shared-links", nil)
	if len(links) == 0 || !strings.HasPrefix(links[0].(map[string]any)["url"].(string), "https://immich.example/share/") {
		t.Fatalf("shared links: %v", links)
	}

	// writes
	if w := request(s, "POST", "/api/v1/photos/stacks", map[string]any{"ids": []string{ids["asset2"], ids["asset3"]}}, ck); w.Code != 201 || !strings.Contains(w.Body.String(), `"primary_id"`) {
		t.Fatalf("stack: %d %s", w.Code, w.Body)
	}
	if b := string(fake.Bodies["POST /stacks"]); !strings.Contains(b, `"assetIds":["`+ids["asset2"]) {
		t.Fatalf("stack as Immich takes it: %s", b)
	}
	if w := request(s, "PUT", "/api/v1/photos/assets/"+ids["asset1"]+"/edits", map[string]any{"edits": []map[string]any{{"op": "rotate", "angle": 90}, {"op": "mirror", "axis": "horizontal"}}}, ck); w.Code != 204 {
		t.Fatalf("edits: %d %s", w.Code, w.Body)
	}
	if b := string(fake.Bodies["PUT /assets/{id}/edits"]); !strings.Contains(b, `"action":"rotate"`) || !strings.Contains(b, `"angle":90`) {
		t.Fatalf("edits as Immich takes them: %s", b)
	}
	if w := request(s, "POST", "/api/v1/photos/albums/"+ids["album"]+"/assets", map[string]any{"ids": []string{ids["asset2"], ids["asset1"]}}, ck); w.Code != 200 || strings.Contains(w.Body.String(), "failed") {
		t.Fatalf("add to album (one already in it): %d %s", w.Code, w.Body)
	}
	if w := request(s, "PATCH", "/api/v1/photos/assets", map[string]any{"ids": []string{ids["asset1"]}, "favorite": true}, ck); w.Code != 204 {
		t.Fatalf("favourite: %d %s", w.Code, w.Body)
	}
	if b := string(fake.Bodies["PUT /assets"]); !strings.Contains(b, `"isFavorite":true`) {
		t.Fatalf("favourite as Immich takes it: %s", b)
	}
	// an upload streams through (dates first, then the file)
	if w := upload(t, s, ck, "/api/v1/photos/assets", "x.jpg", "jpeg-bytes"); w.Code != 201 || !strings.Contains(w.Body.String(), `"id"`) {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if b := string(fake.Bodies["POST /assets"]); !strings.Contains(b, "jpeg-bytes") || !strings.Contains(b, "2024-06-14T18:20:00Z") {
		t.Fatalf("upload as Immich takes it: %s", b)
	}
	// media: a byte range comes back as one; a HEIC-safe preview for Photo Lab
	r := httptest.NewRequest("GET", "/api/v1/photos/assets/"+ids["asset1"]+"/original", nil)
	r.AddCookie(ck)
	r.Header.Set("Range", "bytes=0-99")
	rec := httptest.NewRecorder()
	s.Router().ServeHTTP(rec, r)
	if rec.Code != 206 || !strings.HasPrefix(rec.Header().Get("Content-Range"), "bytes 0-99/") || rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("original with a range: %d %v", rec.Code, rec.Header())
	}
	if w := request(s, "GET", "/api/v1/photos/assets/"+ids["asset1"]+"/thumbnail?size=preview", nil, ck); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
		t.Fatalf("preview: %d %v", w.Code, w.Header())
	}
	if w := request(s, "GET", "/api/v1/photos/assets/"+ids["asset1"]+"/thumbnail?size=huge", nil, ck); w.Code != 400 {
		t.Fatalf("unknown size: %d", w.Code)
	}
	if w := request(s, "GET", "/api/v1/photos/assets/not-an-id", nil, ck); w.Code != 404 {
		t.Fatalf("not an id: %d", w.Code)
	}
}

// noImmichJSON fails when an answer of Pocket's contract carries Immich's field names.
func noImmichJSON(t *testing.T, what string, body []byte) {
	t.Helper()
	for _, k := range []string{`"originalFileName"`, `"exifInfo"`, `"albumName"`, `"isFavorite"`, `"localDateTime"`, `"albumThumbnailAssetId"`, `"timeBucket"`, `"hasNextPage"`, `"assetCount"`} {
		if bytes.Contains(body, []byte(k)) {
			t.Fatalf("%s answers with Immich's %s: %s", what, k, body)
		}
	}
}

func upload(t *testing.T, s *Server, ck *http.Cookie, path, name, data string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("taken", "2024-06-14T18:20:00Z")
	part, _ := mw.CreateFormFile("file", name)
	_, _ = part.Write([]byte(data))
	_ = mw.Close()
	r := httptest.NewRequest("POST", path, &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.AddCookie(ck)
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	return w
}

// An ID published before a move keeps working: the ID map turns Pocket's ID
// into the one the Immich holds, on the contract and on the legacy alias, and
// back in what they answer.
func TestIDMapTranslatesBothWays(t *testing.T) {
	fake, ts := recordedImmich(t)
	s := testServer(t, ts.URL)
	_, ck, c := connected(t, s, "anna@example.com")
	ids := fake.Set.IDs
	pub := "0d000000-0000-4000-8000-00000000a001" // the ID the photo had before it moved
	inst := immich.Instance(c.Base)
	if err := s.ids.Put(context.Background(), library.KindAsset, inst, pub, ids["asset1"]); err != nil {
		t.Fatal(err)
	}
	last := func() string { return fake.Requests[len(fake.Requests)-1] }

	w := request(s, "GET", "/api/v1/photos/assets/"+pub, nil, ck)
	if w.Code != 200 || !strings.HasPrefix(last(), "GET /assets/"+ids["asset1"]) || !strings.Contains(w.Body.String(), `"id":"`+pub+`"`) || strings.Contains(w.Body.String(), ids["asset1"]) {
		t.Fatalf("contract: %d %s (%s)", w.Code, w.Body, last())
	}
	// stored thumbnail URLs (Search, Day, Core) and the legacy alias
	if w := request(s, "GET", "/api/v1/immich/assets/"+pub+"/thumbnail?size=thumbnail", nil, ck); w.Code != 200 || !strings.HasPrefix(last(), "GET /assets/"+ids["asset1"]+"/thumbnail") {
		t.Fatalf("legacy thumbnail: %d (%s)", w.Code, last())
	}
	w = request(s, "GET", "/api/v1/immich/assets/"+pub, nil, ck)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"`+pub+`"`) {
		t.Fatalf("legacy asset answer: %d %s", w.Code, w.Body)
	}
	// IDs in a request body (album membership) go out as Immich's
	request(s, "PUT", "/api/v1/immich/albums/"+ids["album"]+"/assets", map[string]any{"ids": []string{pub}}, ck)
	if b := string(fake.Bodies["PUT /albums/{id}/assets"]); !strings.Contains(b, ids["asset1"]) || strings.Contains(b, pub) {
		t.Fatalf("legacy request body: %s", b)
	}
	request(s, "POST", "/api/v1/photos/albums/"+ids["album"]+"/assets", map[string]any{"ids": []string{pub}}, ck)
	if b := string(fake.Bodies["PUT /albums/{id}/assets"]); !strings.Contains(b, ids["asset1"]) {
		t.Fatalf("contract request body: %s", b)
	}
	// and in search results the photo has the ID it was published with
	w = request(s, "POST", "/api/v1/photos/search", map[string]any{}, ck)
	if !strings.Contains(w.Body.String(), `"id":"`+pub+`"`) || strings.Contains(w.Body.String(), `"id":"`+ids["asset1"]+`"`) {
		t.Fatalf("search answer: %s", w.Body)
	}
	w = request(s, "POST", "/api/v1/immich/search/metadata", map[string]any{}, ck)
	if !strings.Contains(w.Body.String(), `"id":"`+pub+`"`) {
		t.Fatalf("legacy search answer: %s", w.Body)
	}
	// album covers point at it too
	if w := request(s, "GET", "/api/v1/photos/albums", nil, ck); !strings.Contains(w.Body.String(), `"cover_id":"`+pub+`"`) {
		t.Fatalf("album cover: %s", w.Body)
	}
	// the map survives a restart
	again, err := s.store.IDs(context.Background())
	if err != nil || again.ToSource(library.KindAsset, inst, pub) != ids["asset1"] || again.ToPocket(library.KindAsset, inst, ids["asset1"]) != pub {
		t.Fatal("the ID map didn't keep the entry", err)
	}
}

// memLib is a library that isn't Immich (the shape the Pocket library will have):
// enough of it to serve photos and refuse what it doesn't do.
type memLib struct {
	library.Library
	owner  int64
	photos map[string]string // id → bytes
}

func (m *memLib) Driver() string   { return library.DriverNative }
func (m *memLib) Instance() string { return "native" }
func (m *memLib) Media(_ context.Context, id string, kind library.MediaKind, o library.MediaOptions) (*library.Media, error) {
	data, ok := m.photos[id]
	if !ok {
		return nil, library.ErrNotFound
	}
	data = string(kind) + ":" + data
	h := http.Header{"Content-Type": {"image/jpeg"}, "Accept-Ranges": {"bytes"}}
	if o.Headers.Get("Range") == "bytes=0-3" {
		h.Set("Content-Range", "bytes 0-3/"+itoa(len(data)))
		return &library.Media{Status: 206, Header: h, Body: io.NopCloser(strings.NewReader(data[:4]))}, nil
	}
	return &library.Media{Status: 200, Header: h, Body: io.NopCloser(strings.NewReader(data))}, nil
}
func (m *memLib) Features(context.Context) (library.Features, error) {
	return library.Features{Contract: core.PhotosContract, Driver: library.DriverNative, Features: map[string]library.Feature{
		core.PhotoFeatureSmartSearch: {Status: core.PhotoFeatureNeedsAddon, Reason: "Smart search needs the ML add-on"},
		core.PhotoFeatureViewerEdits: {Status: core.PhotoFeatureUnsupported},
	}}, nil
}
func (m *memLib) Albums(context.Context) ([]library.Album, error) {
	return nil, library.ErrNotSupported
}

// On a library that isn't Immich the legacy alias serves only what stored
// addresses need (a photo's thumbnail and original), each person's own, and
// says "gone" to everything else.
func TestLegacyRoutesOnANonImmichLibrary(t *testing.T) {
	s := testServer(t, "")
	ana, bo := account(t, s, "ana@example.com"), account(t, s, "bo@example.com")
	anaID, _ := s.store.GetUserByEmail(context.Background(), "ana@example.com")
	photo := "11111111-2222-4333-8444-555555555555"
	s.openLibrary = func(_ context.Context, u *store.User) (library.Library, error) {
		lib := &memLib{owner: u.ID, photos: map[string]string{}}
		if u.ID == anaID.ID {
			lib.photos[photo] = "ana's photo"
		}
		return lib, nil
	}
	if w := request(s, "GET", "/api/v1/immich/assets/"+photo+"/thumbnail?size=thumbnail", nil, ana); w.Code != 200 || w.Body.String() != "thumbnail:ana's photo" || w.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("stored thumbnail URL: %d %q", w.Code, w.Body)
	}
	if w := request(s, "GET", "/api/v1/immich/assets/"+photo+"/thumbnail?size=preview", nil, ana); w.Body.String() != "preview:ana's photo" {
		t.Fatalf("preview: %q", w.Body)
	}
	r := httptest.NewRequest("GET", "/api/v1/immich/assets/"+photo+"/original", nil)
	r.AddCookie(ana)
	r.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	s.Router().ServeHTTP(rec, r)
	if rec.Code != 206 || rec.Body.String() != "orig" || rec.Header().Get("Content-Range") == "" {
		t.Fatalf("original with a range: %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	// someone else's private original: not found, on both addresses
	for _, path := range []string{"/api/v1/immich/assets/" + photo + "/original", "/api/v1/photos/assets/" + photo + "/original", "/api/v1/immich/assets/" + photo + "/thumbnail"} {
		if w := request(s, "GET", path, nil, bo); w.Code != 404 {
			t.Fatalf("bo reached %s: %d %s", path, w.Code, w.Body)
		}
	}
	// everything else is gone, with the new address
	for _, c := range [][2]string{{"GET", "/api/v1/immich/albums"}, {"POST", "/api/v1/immich/search/metadata"}, {"GET", "/api/v1/immich/assets/" + photo}, {"POST", "/api/v1/immich/assets"}, {"GET", "/api/v1/immich/timeline/buckets"}} {
		if w := request(s, c[0], c[1], map[string]any{}, ana); w.Code != 410 || !strings.Contains(w.Body.String(), "/api/v1/photos") {
			t.Fatalf("%s %s: %d %s", c[0], c[1], w.Code, w.Body)
		}
	}
	// features: needs an add-on (with why), not in this library at all
	w := request(s, "GET", "/api/v1/photos/features", nil, ana)
	if !strings.Contains(w.Body.String(), `"smart_search":{"status":"needs_addon","reason":"Smart search needs the ML add-on"}`) || !strings.Contains(w.Body.String(), `"viewer_edits":{"status":"unsupported"}`) {
		t.Fatalf("features: %s", w.Body)
	}
	// a feature the library doesn't have answers 501 not_supported
	if w := request(s, "GET", "/api/v1/photos/albums", nil, ana); w.Code != 501 || !strings.Contains(w.Body.String(), `"not_supported"`) {
		t.Fatalf("not supported: %d %s", w.Code, w.Body)
	}
}

// ownerImmich is an Immich with one photo per person, each reachable only with its owner's key
// (as Immich answers another person's photo: 400 "no access").
func ownerImmich(t *testing.T) (*httptest.Server, map[string]string, *[]string) {
	t.Helper()
	owner := map[string]string{"aaaaaaaa-0000-4000-8000-000000000001": "key-ana", "bbbbbbbb-0000-4000-8000-000000000002": "key-bo"}
	var mu sync.Mutex
	var seen []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerImmichVersion(w, r) {
			return
		}
		key := r.Header.Get("x-api-key")
		if b := r.Header.Get("Authorization"); b != "" {
			key = strings.TrimPrefix(b, "Bearer ")
		}
		mu.Lock()
		seen = append(seen, key+" "+r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/api/users/me":
			writeJSON(w, 200, map[string]any{"name": key, "email": key + "@example.com"})
			return
		case r.URL.Path == "/api/server/features":
			writeJSON(w, 200, map[string]bool{"smartSearch": true})
			return
		case r.URL.Path == "/api/search/metadata":
			items := []any{}
			for id, k := range owner {
				if k == key {
					items = append(items, map[string]any{"id": id, "type": "IMAGE", "originalFileName": id + ".jpg"})
				}
			}
			writeJSON(w, 200, map[string]any{"assets": map[string]any{"items": items}})
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/assets/"), "/")
		if k, ok := owner[parts[0]]; !ok || k != key {
			writeJSON(w, 400, map[string]any{"message": "Not found or no asset.read access"})
			return
		}
		if len(parts) == 1 {
			writeJSON(w, 200, map[string]any{"id": parts[0], "type": "IMAGE", "originalFileName": "x.jpg"})
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("bytes of " + parts[0]))
	}))
	t.Cleanup(ts.Close)
	return ts, owner, &seen
}

// A second person can't open another person's private originals: not on the
// contract, not on the legacy alias, not through a picture or a video.
func TestSecondPersonCantOpenPrivateOriginals(t *testing.T) {
	ts, _, _ := ownerImmich(t)
	s := testServer(t, ts.URL)
	ana, bo := account(t, s, "ana@example.com"), account(t, s, "bo@example.com")
	for ck, key := range map[*http.Cookie]string{ana: "key-ana", bo: "key-bo"} {
		if w := request(s, "PUT", "/api/v1/connection", map[string]string{"api_key": key}, ck); w.Code != 200 {
			t.Fatalf("connect: %d %s", w.Code, w.Body)
		}
	}
	anas := "aaaaaaaa-0000-4000-8000-000000000001"
	if w := request(s, "GET", "/api/v1/photos/assets/"+anas+"/original", nil, ana); w.Code != 200 || w.Body.String() != "bytes of "+anas {
		t.Fatalf("ana's own original: %d %s", w.Code, w.Body)
	}
	for _, path := range []string{
		"/api/v1/photos/assets/" + anas + "/original", "/api/v1/photos/assets/" + anas + "/thumbnail?size=preview",
		"/api/v1/photos/assets/" + anas + "/video", "/api/v1/photos/assets/" + anas, "/api/v1/photos/" + anas + "/picture", "/api/v1/photos/" + anas,
		"/api/v1/pocket/attach/" + anas + "/thumb",
	} {
		if w := request(s, "GET", path, nil, bo); w.Code != 404 {
			t.Fatalf("bo reached %s: %d %s", path, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/api/v1/immich/assets/" + anas + "/original", "/api/v1/immich/assets/" + anas + "/thumbnail"} {
		if w := request(s, "GET", path, nil, bo); w.Code < 400 {
			t.Fatalf("bo reached %s: %d", path, w.Code)
		}
	}
	if w := request(s, "POST", "/api/v1/photos/search", map[string]any{}, bo); strings.Contains(w.Body.String(), anas) {
		t.Fatalf("bo's search shows ana's photo: %s", w.Body)
	}
}

// Upgrading keeps every way people reach their Immich: a password session, an
// API key, the bundled account and the key Pocket Core gives, each now used by
// the Immich driver on the new routes, with the same credential as before.
func TestUpgradeKeepsEveryConnectionKind(t *testing.T) {
	t.Run("api key and password session", func(t *testing.T) {
		fake, ts := recordedImmich(t)
		s := testServer(t, ts.URL)
		_, keyed, _ := connected(t, s, "anna@example.com")
		session := account(t, s, "sam@example.com")
		if w := request(s, "PUT", "/api/v1/connection", map[string]string{"email": "anna@contract.invalid", "password": "pw"}, session); w.Code != 200 {
			t.Fatalf("password connection: %d %s", w.Code, w.Body)
		}
		for name, ck := range map[string]*http.Cookie{"key": keyed, "session": session} {
			if w := request(s, "POST", "/api/v1/photos/search", map[string]any{}, ck); w.Code != 200 {
				t.Fatalf("%s: search %d %s", name, w.Code, w.Body)
			}
			if w := request(s, "GET", "/api/v1/photos/assets/"+fake.Set.IDs["asset1"]+"/thumbnail", nil, ck); w.Code != 200 {
				t.Fatalf("%s: thumbnail %d", name, w.Code)
			}
			if w := request(s, "GET", "/api/v1/connection", nil, ck); !strings.Contains(w.Body.String(), `"connected":true`) || !strings.Contains(w.Body.String(), `"driver":"immich-external"`) {
				t.Fatalf("%s: connection %s", name, w.Body)
			}
		}
	})
	t.Run("bundled", func(t *testing.T) {
		_, ts := recordedImmich(t)
		s := testServer(t, ts.URL)
		s.cfg.ImmichBundled = "true"
		s.setDriver(library.DriverImmichBundled)
		if err := s.setupBundled(context.Background()); err != nil {
			t.Fatal(err)
		}
		s.setBundled(true, "")
		ck := account(t, s, "anna@example.com")
		if s.driver() != library.DriverImmichBundled {
			t.Fatalf("driver %q", s.driver())
		}
		if w := request(s, "POST", "/api/v1/photos/search", map[string]any{}, ck); w.Code != 200 {
			t.Fatalf("search %d %s", w.Code, w.Body)
		}
		if w := request(s, "GET", "/api/v1/connection", nil, ck); !strings.Contains(w.Body.String(), `"via":"bundled"`) {
			t.Fatalf("connection %s", w.Body)
		}
	})
	t.Run("core supplied, revoked at once", func(t *testing.T) {
		ts, _, seen := ownerImmich(t)
		var off bool
		var mu sync.Mutex
		coreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			blocked := off
			mu.Unlock()
			if blocked {
				writeJSON(w, 403, map[string]string{"reason": "off_person", "error": "Immich access disabled"})
				return
			}
			writeJSON(w, 200, map[string]string{"url": ts.URL, "key": "key-ana"})
		}))
		defer coreSrv.Close()
		s := testServer(t, "")
		s.core = core.New(coreSrv.URL, core.Options{TokenFile: filepath.Join(t.TempDir(), "core.token")})
		ck := account(t, s, "ana@example.com")
		anas := "aaaaaaaa-0000-4000-8000-000000000001"
		if w := request(s, "GET", "/api/v1/photos/assets/"+anas+"/original", nil, ck); w.Code != 200 {
			t.Fatalf("original: %d %s", w.Code, w.Body)
		}
		if got := (*seen)[len(*seen)-1]; got != "key-ana GET /api/assets/"+anas+"/original" {
			t.Fatalf("Immich was asked %q", got)
		}
		mu.Lock()
		off = true
		mu.Unlock()
		n := len(*seen)
		for _, path := range []string{"/api/v1/photos/assets/" + anas + "/original", "/api/v1/photos/features", "/api/v1/immich/assets/" + anas + "/thumbnail"} {
			w := request(s, "GET", path, nil, ck)
			if path == "/api/v1/photos/features" {
				if !strings.Contains(w.Body.String(), `"unavailable"`) {
					t.Fatalf("features after revocation: %s", w.Body)
				}
				continue
			}
			if w.Code != 409 {
				t.Fatalf("%s after revocation: %d", path, w.Code)
			}
		}
		if len(*seen) != n {
			t.Fatal("Immich was asked after Core revoked the key")
		}
	})
}

// The services Pocket Core asks each person for follow the driver: Immich only
// while the library is in Immich.
func TestManifestFollowsTheDriver(t *testing.T) {
	s := testServer(t, "")
	has := func() bool {
		for _, sv := range s.manifest().Services {
			if sv.Type == "immich" {
				return true
			}
		}
		return false
	}
	for _, d := range []string{library.DriverImmichExternal, library.DriverImmichBundled} {
		s.setDriver(d)
		if !has() {
			t.Fatalf("%s: no immich service", d)
		}
	}
	s.setDriver(library.DriverNative)
	if has() {
		t.Fatal("native still asks Core for Immich keys")
	}
	// a driver change has Core read the manifest again at once
	s.driverChanged()
	select {
	case <-s.reregister:
	default:
		t.Fatal("no re-read after a driver change")
	}
}

// Link tokens reach the contract routes with the scopes they have, and nothing else.
func TestLinkScopesOnTheContract(t *testing.T) {
	id := "aaaaaaaa-0000-4000-8000-000000000001"
	cases := []struct {
		method, path string
		scopes       []string
		ok           bool
	}{
		{"POST", "/api/v1/photos/search", []string{"photos:read"}, true},
		{"GET", "/api/v1/photos/assets/" + id + "/thumbnail", []string{"photos:read"}, true},
		{"GET", "/api/v1/photos/assets/" + id + "/original", []string{"photos:read"}, true},
		{"GET", "/api/v1/photos/albums", []string{"photos:read"}, true},
		{"POST", "/api/v1/photos/assets", []string{"photos:write"}, true},
		{"POST", "/api/v1/photos/stacks", []string{"photos:write"}, true},
		{"POST", "/api/v1/photos/assets", []string{"photos:read"}, false},
		{"POST", "/api/v1/photos/assets/trash", []string{"photos:read", "photos:write"}, false},
		{"PATCH", "/api/v1/photos/assets/" + id, []string{"photos:read", "photos:write"}, false},
		{"DELETE", "/api/v1/photos/albums/" + id, []string{"photos:read", "photos:write"}, false},
		{"GET", "/api/v1/photos/shared-links", []string{"photos:read"}, false},
		{"PUT", "/api/v1/photos/albums/" + id + "/members", []string{"photos:read", "photos:write"}, false},
		{"DELETE", "/api/v1/photos/albums/" + id + "/members", []string{"photos:read", "photos:write"}, false},
		{"GET", "/api/v1/photos/share-people", []string{"photos:read", "photos:write"}, false},
		{"GET", "/api/v1/photos/stacks/" + id, []string{"photos:read", "photos:write"}, false},
		{"DELETE", "/api/v1/photos/stacks/" + id, []string{"photos:read", "photos:write"}, false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if got := linkAllows(c.scopes, r); got != c.ok {
			t.Errorf("%s %s with %v: %v, want %v", c.method, c.path, c.scopes, got, c.ok)
		}
	}
}
