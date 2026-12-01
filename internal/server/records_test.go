package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// recordsImmich is an Immich with one library per API key that answers what
// the records listing asks: the metadata search (a page at a time, newest
// first, within takenAt ≥ gte, in an album when albumIds says so), the albums,
// and a thumbnail (which the listing must never fetch).
type recordsImmich struct {
	*httptest.Server
	mu     sync.Mutex
	assets map[string][]map[string]any
	albums map[string][]map[string]any // key → albums, each with "assets": []id
	paths  []string
}

const recordsFileBytes = "JFIF-FILE-BYTES-OF-THE-ORIGINAL"

func newRecordsImmich(t *testing.T) *recordsImmich {
	t.Helper()
	f := &recordsImmich{assets: map[string][]map[string]any{}, albums: map[string][]map[string]any{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		key := r.Header.Get("x-api-key")
		f.paths = append(f.paths, r.URL.Path)
		switch {
		case r.URL.Path == "/api/users/me":
			writeJSON(w, 200, map[string]string{"id": key})
		case r.URL.Path == "/api/albums":
			out := []map[string]any{}
			for _, al := range f.albums[key] {
				out = append(out, map[string]any{"id": al["id"], "albumName": al["albumName"], "assetCount": len(al["assets"].([]string)), "description": al["description"]})
			}
			writeJSON(w, 200, out)
		case r.URL.Path == "/api/search/metadata":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			flt := body["filter"].(map[string]any)
			gte, _ := time.Parse(time.RFC3339, fmt.Sprint(flt["takenAt"].(map[string]any)["gte"]))
			in := map[string]bool{}
			if ids, ok := flt["albumIds"].(map[string]any); ok {
				for _, al := range f.albums[key] {
					if al["id"] == ids["any"].([]any)[0] {
						for _, id := range al["assets"].([]string) {
							in[id] = true
						}
					}
				}
			}
			list := []map[string]any{}
			for _, a := range f.assets[key] {
				at, _ := time.Parse(time.RFC3339, a["fileCreatedAt"].(string))
				if at.Before(gte) || (flt["albumIds"] != nil && !in[a["id"].(string)]) {
					continue
				}
				if body["withExif"] != true {
					a = map[string]any{"id": a["id"], "type": a["type"], "fileCreatedAt": a["fileCreatedAt"]}
				}
				list = append(list, a)
			}
			sort.SliceStable(list, func(i, j int) bool { return list[i]["fileCreatedAt"].(string) > list[j]["fileCreatedAt"].(string) })
			size := int(body["size"].(float64))
			skip, _ := strconv.Atoi(fmt.Sprint(body["cursor"]))
			var next any
			if list = list[min(skip, len(list)):]; len(list) > size {
				list, next = list[:size], strconv.Itoa(skip+size)
			}
			writeJSON(w, 200, map[string]any{"assets": map[string]any{"items": list, "nextCursor": next}})
		case strings.HasSuffix(r.URL.Path, "/thumbnail") || strings.HasSuffix(r.URL.Path, "/original"):
			_, _ = w.Write([]byte(recordsFileBytes))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// seed gives Alice a photo with everything known (a caption, people, a file
// name), a favourite video in an album, a photo older than the window and a
// photo in two albums; Bob one photo of his own.
func (f *recordsImmich) seed() {
	now := time.Now().UTC()
	at := func(d int) string { return now.AddDate(0, 0, -d).Format("2006-01-02T15:04:05.000Z") }
	local := func(d int) string { return now.AddDate(0, 0, -d).Add(time.Hour).Format("2006-01-02T15:04:05.000Z") }
	f.assets["key-alice"] = []map[string]any{
		{"id": "aaaaaaaa-0000-4000-8000-000000000001", "type": "IMAGE", "originalFileName": "IMG_SECRET_FILENAME.JPG", "originalPath": "/usr/src/app/upload/library/alice/IMG_1.JPG",
			"originalMimeType": "image/jpeg", "fileCreatedAt": at(10), "localDateTime": local(10), "isFavorite": false, "width": 4032, "height": 3024,
			"thumbhash": "SECRET-THUMBHASH", "checksum": "SECRET-CHECKSUM",
			"exifInfo": map[string]any{"make": "Apple", "model": "iPhone 17 Pro", "description": "SECRET-CAPTION old bridge at dusk", "fileSizeInByte": 3145728,
				"latitude": 43.337349, "longitude": 17.815129, "city": "Mostar", "country": "Bosnia and Herzegovina"},
			"people": []any{map[string]any{"name": "Marko Secretperson"}}},
		{"id": "aaaaaaaa-0000-4000-8000-000000000002", "type": "VIDEO", "originalFileName": "VID_2.MOV", "originalMimeType": "video/quicktime",
			"fileCreatedAt": at(5), "localDateTime": local(5), "isFavorite": true,
			"exifInfo": map[string]any{"fileSizeInByte": 52428800, "exifImageWidth": 1920, "exifImageHeight": 1080}},
		{"id": "aaaaaaaa-0000-4000-8000-000000000003", "type": "IMAGE", "originalMimeType": "image/heic", "fileCreatedAt": at(3), "localDateTime": local(3), "width": 3000, "height": 4000,
			"exifInfo": map[string]any{"make": "Google", "model": "Pixel 9", "fileSizeInByte": 2048000}},
		{"id": "aaaaaaaa-0000-4000-8000-000000000004", "type": "IMAGE", "originalMimeType": "image/jpeg", "fileCreatedAt": at(3 * 365), "localDateTime": local(3 * 365)},
	}
	f.albums["key-alice"] = []map[string]any{
		{"id": "bbbbbbbb-0000-4000-8000-000000000001", "albumName": "Herzegovina trip", "description": "SECRET-ALBUM-NOTE",
			"assets": []string{"aaaaaaaa-0000-4000-8000-000000000001", "aaaaaaaa-0000-4000-8000-000000000002", "aaaaaaaa-0000-4000-8000-000000000004"}},
		{"id": "bbbbbbbb-0000-4000-8000-000000000002", "albumName": "Favourites 2026", "assets": []string{"aaaaaaaa-0000-4000-8000-000000000002"}},
	}
	f.assets["key-bob"] = []map[string]any{
		{"id": "cccccccc-0000-4000-8000-000000000009", "type": "IMAGE", "originalMimeType": "image/jpeg", "fileCreatedAt": at(1), "localDateTime": local(1),
			"exifInfo": map[string]any{"make": "Canon", "model": "BOB-ONLY-CAMERA"}},
	}
	f.albums["key-bob"] = []map[string]any{{"id": "bbbbbbbb-0000-4000-8000-000000000009", "albumName": "BOB-ONLY-ALBUM", "assets": []string{"cccccccc-0000-4000-8000-000000000009"}}}
}

func TestRecordsContract(t *testing.T) {
	f := newRecordsImmich(t)
	f.seed()
	s, _ := newCapCore(t, f.URL)
	r := httptest.NewRequest("GET", core.RecordsPath, nil)
	r.Header.Set("Authorization", "Bearer pcx_alice_records")
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	raw := w.Body.String()
	if p := os.Getenv("RECORDS_FIXTURE"); p != "" {
		_ = os.WriteFile(p, w.Body.Bytes(), 0o644)
	}
	var out struct {
		Format   string         `json:"format"`
		Filtered bool           `json:"filtered"`
		Meta     map[string]any `json:"meta"`
		Changes  []struct {
			Kind   string         `json:"kind"`
			ID     string         `json:"id"`
			Record map[string]any `json:"record"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Format != "pocket-records/1" || !out.Filtered || out.Meta["schema_version"] != "1" || out.Meta["app"] != "pocket-photos" || out.Meta["window"] == nil || out.Meta["cut"] != float64(0) {
		t.Fatalf("head: %s %v %v", out.Format, out.Filtered, out.Meta)
	}
	// the photo older than the window is not listed; Bob's never is
	if len(out.Changes) != 3 {
		t.Fatalf("records: %s", raw)
	}
	seen := map[string]bool{}
	byID := map[string]map[string]any{}
	for _, c := range out.Changes {
		if c.Kind != "photo" {
			t.Fatalf("kind %q", c.Kind)
		}
		byID[c.ID] = c.Record
		for _, p := range core.RecordPaths(c.Record) {
			seen[p] = true
		}
	}
	for _, f := range recordsContract.Contract()["photo"] {
		if !seen[f] {
			t.Errorf("listed field %q is in no record", f)
		}
	}
	one := byID["aaaaaaaa-0000-4000-8000-000000000001"]
	if one["lat"] != 43.337 || one["lng"] != 17.815 || one["camera_make"] != "Apple" || one["camera_model"] != "iPhone 17 Pro" || one["size"] != float64(3145728) ||
		one["media_type"] != "photo" || one["mime"] != "image/jpeg" || one["width"] != float64(4032) || fmt.Sprint(one["albums"]) != "[Herzegovina trip]" || one["favorite"] != false ||
		len(fmt.Sprint(one["taken_at"])) != 19 || strings.HasSuffix(fmt.Sprint(one["taken_at"]), "Z") {
		t.Fatalf("photo 1: %v", one)
	}
	two := byID["aaaaaaaa-0000-4000-8000-000000000002"]
	if two["media_type"] != "video" || two["favorite"] != true || two["width"] != float64(1920) || fmt.Sprint(two["albums"]) != "[Herzegovina trip Favourites 2026]" {
		t.Fatalf("video: %v", two)
	}
	// metadata only: no picture, caption, people, file name or path, nothing of Bob's
	for _, secret := range []string{recordsFileBytes, "SECRET-CAPTION", "Marko Secretperson", "IMG_SECRET_FILENAME", "upload/library", "SECRET-THUMBHASH", "SECRET-CHECKSUM",
		"SECRET-ALBUM-NOTE", "Mostar", "BOB-ONLY", "cccccccc-", "aaaaaaaa-0000-4000-8000-000000000004", "description", "people", "originalFileName"} {
		if strings.Contains(raw, secret) {
			t.Errorf("%q crossed the link: %s", secret, raw)
		}
	}
	for _, p := range f.paths {
		if strings.HasSuffix(p, "/thumbnail") || strings.HasSuffix(p, "/original") {
			t.Errorf("the listing fetched %s", p)
		}
	}
}

func TestRecordsScopes(t *testing.T) {
	f := newRecordsImmich(t)
	f.seed()
	s, _ := newCapCore(t, f.URL)
	id := "aaaaaaaa-0000-4000-8000-000000000001"
	for _, c := range []struct {
		tok, method, path string
		want              int
	}{
		{"pcx_alice_records", "GET", core.RecordsPath, 200},
		{"pcx_alice_records", "GET", "/api/v1/photos", 403},
		{"pcx_alice_records", "GET", "/api/v1/photos/" + id, 403},
		{"pcx_alice_records", "GET", "/api/v1/photos/" + id + "/picture", 403},
		{"pcx_alice_records", "GET", "/api/v1/immich/assets/" + id + "/original", 403},
		{"pcx_alice_records", "GET", "/api/v1/immich/assets/" + id + "/thumbnail", 403},
		{"pcx_alice_records", "GET", "/api/v1/pocket/search?q=x", 403},
		{"pcx_alice_records", "GET", "/api/v1/pocket/day/2026-10-25", 403},
		{"pcx_alice_records", "GET", "/api/v1/clouds/items", 403},
		{"pcx_alice_records", "POST", core.RecordsPath, 405}, // GET only
		{"pcx_alice_export", "GET", core.RecordsPath, 403},
		{"pcx_alice_read", "GET", core.RecordsPath, 403},
		{"pcx_alice_search", "GET", core.RecordsPath, 403},
	} {
		if code, m := answer(t, s, c.tok, c.method, c.path); code != c.want {
			t.Errorf("%s %s %s → %d, want %d (%v)", c.tok, c.method, c.path, code, c.want, m)
		}
	}
	// Bob's token lists Bob's library only
	_, m := answer(t, s, "pcx_bob_records", "GET", core.RecordsPath)
	if ch, _ := m["changes"].([]any); len(ch) != 1 || ch[0].(map[string]any)["id"] != "cccccccc-0000-4000-8000-000000000009" {
		t.Fatalf("bob: %v", m)
	}
	// Carol has no library: an empty listing, not an error
	_, m = answer(t, s, "pcx_carol_records", "GET", core.RecordsPath)
	if ch, ok := m["changes"].([]any); !ok || len(ch) != 0 {
		t.Fatalf("carol: %v", m)
	}
	// an Immich that fails is an error, never an empty library
	f.Close()
	if code, _ := answer(t, s, "pcx_alice_records", "GET", core.RecordsPath); code != 500 {
		t.Fatalf("Immich down → %d", code)
	}
}

func TestRecordsOffer(t *testing.T) {
	s := testServer(t, "")
	found := false
	for _, o := range s.manifest().Offers {
		found = found || o.Scope == core.ScopeRecords
	}
	if !found || len(linkOffers) != 2 {
		t.Fatal("the manifest does not offer pocket:records", s.manifest().Offers)
	}
}
