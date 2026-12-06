package server

// Pocket Photos' Immich code against recorded answers of the pinned Immich release
// (internal/immichcontract/testdata), on every `go test`: the proxy still covers what the
// contract covers, Pocket still sends the requests that were recorded working, and it still
// reads the answers. scripts/immich-live re-records them against a live Immich.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/immichcontract"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

func recordedImmich(t *testing.T) (*immichcontract.Fake, *httptest.Server) {
	t.Helper()
	fake, err := immichcontract.NewFake(immichcontract.Recorded)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	return fake, ts
}

func callNamed(t *testing.T, name string) immichcontract.Call {
	t.Helper()
	for _, c := range immichcontract.Calls {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no contract call %s", name)
	return immichcontract.Call{}
}

// keysOf is the sorted top-level keys of a JSON object.
func keysOf(t *testing.T, raw []byte) []string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("not a JSON object: %s", raw)
	}
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Pocket sends the same request (the same fields) as the contract call that was recorded working.
func sameRequest(t *testing.T, fake *immichcontract.Fake, route, call string) {
	t.Helper()
	c := callNamed(t, call)
	want, _ := json.Marshal(c.Body)
	got := fake.Bodies[route]
	if got == nil {
		t.Fatalf("Pocket never sent %s; requests: %v", route, fake.Requests)
	}
	if !reflect.DeepEqual(keysOf(t, got), keysOf(t, want)) {
		t.Errorf("%s: Pocket sends %v, the recorded call %s sent %v", route, keysOf(t, got), call, keysOf(t, want))
	}
}

// Every route group the proxy lets through has recorded calls, and every recorded call in a
// proxy group is one the proxy lets through.
func TestProxyRoutesAreTheContract(t *testing.T) {
	set, err := immichcontract.Load(immichcontract.Recorded)
	if err != nil {
		t.Fatal(err)
	}
	if len(immichRules) != len(immichcontract.Groups) {
		t.Fatalf("the proxy has %d route groups, the contract %d: keep immichcontract.Groups in step with immichRules", len(immichRules), len(immichcontract.Groups))
	}
	covered := make([]int, len(immichRules))
	for _, c := range immichcontract.Calls {
		rec := set.Get(c.Name)
		if rec == nil || rec.Skipped != "" || strings.HasPrefix(c.Group, "outside:") {
			continue
		}
		path, _, _ := strings.Cut(rec.Path, "?")
		if !allowedImmich(c.Method, path) {
			t.Errorf("%s: %s %s is in the contract but the proxy refuses it", c.Name, c.Method, path)
		}
		for i, rule := range immichRules {
			if strings.Contains(" "+rule.methods+" ", " "+c.Method+" ") && rule.path.MatchString(path) {
				covered[i]++
			}
		}
	}
	for i, n := range covered {
		if n == 0 {
			t.Errorf("proxy route group %d (%s %s) has no recorded contract call", i+1, immichRules[i].methods, immichRules[i].path)
		}
	}
}

func TestBundledSetupAgainstRecordedImmich(t *testing.T) {
	fake, ts := recordedImmich(t)
	s := testServer(t, ts.URL)
	s.cfg.ImmichBundled = "true"
	ctx := context.Background()
	if err := s.setupBundled(ctx); err != nil {
		t.Fatalf("bundled setup: %v (requests %v)", err, fake.Requests)
	}
	sameRequest(t, fake, "POST /auth/admin-sign-up", "bundled-admin-sign-up")
	s.setBundled(true, "")
	u := &store.User{Email: "Anna@Example.com", Name: "Anna", Role: "member"}
	if err := s.store.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	c, err := s.connection(ctx, u)
	if err != nil {
		t.Fatalf("bundled account: %v (requests %v)", err, fake.Requests)
	}
	if c.Via != "bundled" || c.Kind != "api" || c.Secret == "" {
		t.Fatalf("connection %+v", c)
	}
	sameRequest(t, fake, "POST /admin/users", "bundled-create-user-a")
	sameRequest(t, fake, "POST /auth/login", "bundled-login-a")
	sameRequest(t, fake, "POST /api-keys", "bundled-api-key-a")
	if email, _ := s.bundledLogin(ctx, u.ID); email != "anna@example.com" {
		t.Fatalf("Immich login %q", email)
	}

	// An Immich someone else set up answers the sign-up with 400: "auto" leaves it alone.
	fake2, ts2 := recordedImmich(t)
	again := fake2.Set.Get("bundled-admin-sign-up-again")
	fake2.Handle("POST /auth/admin-sign-up", func(w http.ResponseWriter, _ *http.Request) { immichcontract.Replay(w, again) })
	s2 := testServer(t, ts2.URL)
	s2.cfg.ImmichBundled = "auto"
	if err := s2.setupBundled(ctx); err != errNotBundled {
		t.Fatalf("an Immich with its own administrator: %v", err)
	}
}

func TestScanCatchUpAgainstRecordedImmich(t *testing.T) {
	fake, ts := recordedImmich(t)
	s := testServer(t, ts.URL)
	ctx := context.Background()
	if err := s.sealKV(ctx, kvBundledAdmin, "pw"); err != nil {
		t.Fatal(err)
	}
	s.catchUpScans(ctx)
	for _, q := range catchUpQueues {
		want := "PUT /jobs/" + q
		found := false
		for _, r := range fake.Requests {
			found = found || r == want
		}
		if !found {
			t.Errorf("%s not sent: %v", want, fake.Requests)
		}
	}
	sameRequest(t, fake, "PUT /jobs/faceDetection", "scans-start-missing")
}

// connected gives a person an API-key connection to the recorded Immich.
func connected(t *testing.T, s *Server, email string) (*store.User, *http.Cookie, *connection) {
	t.Helper()
	ck := account(t, s, email)
	if w := request(s, "PUT", "/api/v1/connection", map[string]string{"api_key": "recorded"}, ck); w.Code != 200 {
		t.Fatalf("connect: %d %s", w.Code, w.Body)
	}
	u, err := s.store.GetUserByEmail(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.connection(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	return u, ck, c
}

func TestPocketReadsRecordedImmich(t *testing.T) {
	fake, ts := recordedImmich(t)
	s := testServer(t, ts.URL)
	s.cfg.BaseURL = "https://photos.example"
	ctx := context.Background()
	_, ck, c := connected(t, s, "anna@example.com")
	ids := fake.Set.IDs

	// search (gallery, Core tools, records, Attach, Photo Lab) and one photo
	assets, next, err := s.searchAssets(ctx, c, "/search/metadata", callNamed(t, "search-metadata-timeline").Body.(map[string]any))
	if err != nil || len(assets) == 0 {
		t.Fatalf("search: %d %v", len(assets), err)
	}
	_ = next
	a, err := s.asset(ctx, c, ids["asset1"])
	if err != nil || a.ID != ids["asset1"] || a.OriginalMimeType == "" || a.ExifInfo == nil || a.ExifInfo.Description == "" {
		t.Fatalf("asset: %+v %v", a, err)
	}
	if out := s.photoOut(*a, true); out.Place == "" || out.TakenAt == "" || out.ItemURL == "" || out.Latitude == nil {
		t.Fatalf("photo for Core tools: %+v", out)
	}
	// records: albums and the walk
	albums, err := s.albumList(ctx, c)
	if err != nil || len(albums) == 0 || albums[0].Name == "" || albums[0].AssetCount == 0 {
		t.Fatalf("albums: %+v %v", albums, err)
	}
	n := 0
	if err := s.walkAssets(ctx, c, map[string]any{"trashedAt": map[string]any{"eq": nil}}, false, 10, func(immichAsset) { n++ }); err != nil || n == 0 {
		t.Fatalf("records walk: %d %v", n, err)
	}
	// place names for cloud photos
	if city, country, err := s.reverseGeocode(ctx, c, 43.2967, 17.0178); err != nil || city == "" || country == "" {
		t.Fatalf("reverse geocode: %q %q %v", city, country, err)
	}
	// On this day (Pocket Hub / Day widget)
	today, _ := time.Parse("2006-01-02", ids["today"])
	if wd, err := s.onThisDay(ctx, c, today); err != nil || wd == nil || wd.Line == "" {
		t.Fatalf("on this day: %+v %v", wd, err)
	}
	// an import
	res, err := s.uploadToImmich(ctx, c, "x.jpg", strings.NewReader("jpeg"), time.Now(), time.Now())
	if err != nil || res.StatusCode != 201 {
		t.Fatalf("upload: %v %v", res, err)
	}
	res.Body.Close()

	// media through the proxy: a byte range comes back as one
	r := httptest.NewRequest("GET", "/api/v1/immich/assets/"+ids["asset1"]+"/original", nil)
	r.AddCookie(ck)
	r.Header.Set("Range", "bytes=0-99")
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	if w.Code != 206 || !strings.HasPrefix(w.Header().Get("Content-Range"), "bytes 0-99/") {
		t.Fatalf("original with a range: %d %q", w.Code, w.Header().Get("Content-Range"))
	}
	// a full-size picture of a JPEG is a redirect to the original: Pocket follows it
	w = request(s, "GET", "/api/v1/immich/assets/"+ids["asset1"]+"/thumbnail?size=fullsize", nil, ck)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
		t.Fatalf("full-size picture: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	if last := fake.Requests[len(fake.Requests)-1]; !strings.HasPrefix(last, "GET /assets/"+ids["asset1"]+"/original") {
		t.Fatalf("the redirect went to %s", last)
	}

	// another person's photo: Immich refuses, Pocket says not found
	deny := fake.Set.Get("deny-asset-other-person")
	fake.Handle("GET /assets/{id}", func(w http.ResponseWriter, _ *http.Request) { immichcontract.Replay(w, deny) })
	if _, err := s.asset(ctx, c, ids["asset1"]); err != errPhotoNotFound {
		t.Fatalf("someone else's photo: %v", err)
	}
}

func TestRedirectsOnlyToAllowedRoutesOfTheSameImmich(t *testing.T) {
	s := testServer(t, "http://immich.local:2283")
	c := &connection{Base: "http://immich.local:2283/api"}
	at := func(status int, loc string) *http.Response {
		req, _ := http.NewRequest("GET", "http://immich.local:2283/api/assets/0f7c3b40-1e3a-4b1f-9a51-2a0d5e6f7a8b/thumbnail?size=fullsize", nil)
		return &http.Response{StatusCode: status, Header: http.Header{"Location": {loc}}, Request: req}
	}
	cases := []struct {
		status int
		loc    string
		want   string
	}{
		{302, "original?", "/assets/0f7c3b40-1e3a-4b1f-9a51-2a0d5e6f7a8b/original"},
		{302, "/api/assets/0f7c3b40-1e3a-4b1f-9a51-2a0d5e6f7a8b/original?edited=true", "/assets/0f7c3b40-1e3a-4b1f-9a51-2a0d5e6f7a8b/original?edited=true"},
		{302, "http://evil.example/api/assets/0f7c3b40-1e3a-4b1f-9a51-2a0d5e6f7a8b/original", ""},
		{302, "/api/admin/users", ""},
		{302, "/elsewhere", ""},
		{200, "original?", ""},
	}
	for _, tc := range cases {
		if got := s.immichRedirect(c, "GET", at(tc.status, tc.loc)); got != tc.want {
			t.Errorf("%d %s: %q, want %q", tc.status, tc.loc, got, tc.want)
		}
	}
	if got := s.immichRedirect(c, "PUT", at(302, "original?")); got != "" {
		t.Errorf("a PUT's redirect is followed: %q", got)
	}
}

func TestImmichVersionCheck(t *testing.T) {
	fake, ts := recordedImmich(t)
	s := testServer(t, ts.URL)
	_, ck, _ := connected(t, s, "anna@example.com")
	var out struct {
		Immich *immichCompat `json:"immich"`
	}
	w := request(s, "GET", "/api/v1/connection", nil, ck)
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Immich == nil {
		t.Fatalf("connection: %s", w.Body)
	}
	if out.Immich.Version != immichcontract.Recorded || !out.Immich.Tested {
		t.Fatalf("the recorded Immich: %+v", out.Immich)
	}

	// a newer Immich somewhere else: shown as untested, nothing blocked
	fake2, ts2 := recordedImmich(t)
	fake2.Handle("GET /server/version", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"major":3,"minor":9,"patch":1,"prerelease":null}`))
	})
	s2 := testServer(t, ts2.URL)
	_, ck2, _ := connected(t, s2, "boris@example.com")
	w = request(s2, "GET", "/api/v1/connection", nil, ck2)
	out.Immich = nil
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Immich == nil || out.Immich.Tested || out.Immich.Version != "3.9.1" {
		t.Fatalf("an untested Immich: %s", w.Body)
	}
	if !strings.Contains(w.Body.String(), `"connected":true`) {
		t.Fatalf("an untested Immich must not block: %s", w.Body)
	}
	if w := request(s2, "GET", "/api/v1/immich/assets/statistics", nil, ck2); w.Code != 200 {
		t.Fatalf("library behind an untested Immich: %d", w.Code)
	}

	// the tested range is published
	w = request(s, "GET", "/api/v1/auth/status", nil, nil)
	if !strings.Contains(w.Body.String(), `"tested_min":"`) || !strings.Contains(w.Body.String(), `"bundled":"`) {
		t.Fatalf("auth status: %s", w.Body)
	}
	_ = fake
}

// Immich 4.0.0-rc.0 broke the first version reader (found by the nightly candidate test):
// the prerelease isn't always null or text.
func TestParseImmichVersion(t *testing.T) {
	cases := map[string]string{
		`{"major":3,"minor":4,"patch":2,"prerelease":null,"featureLevel":2}`: "3.4.2",
		`{"major":4,"minor":0,"patch":0,"prerelease":"rc.0"}`:                "4.0.0-rc.0",
		`{"major":4,"minor":0,"patch":0,"prerelease":["rc",0]}`:              "4.0.0-rc.0",
		`{"major":4,"minor":0,"patch":0,"prerelease":1}`:                     "4.0.0-1",
		`{"major":4,"minor":0,"patch":0}`:                                    "4.0.0",
	}
	for in, want := range cases {
		v, err := parseImmichVersion(strings.NewReader(in))
		if err != nil || v.String() != want {
			t.Errorf("%s: %v %v, want %s", in, v, err, want)
		}
	}
	if _, err := parseImmichVersion(strings.NewReader(`{"minor":1}`)); err == nil {
		t.Error("a version without major was read")
	}
}
