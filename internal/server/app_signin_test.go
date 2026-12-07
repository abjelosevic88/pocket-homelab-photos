package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The iPhone app signs in through /app-signin: sign in, Allow, a one-time
// code to pocketphotos://, traded with the PKCE verifier for its own token,
// which then works for the phone inbox.
func TestAppSignin(t *testing.T) {
	s := testServer(t, "")
	s.cfg.InboxEnabled = true
	cookie := account(t, s, "ana@example.com")
	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	q := url.Values{"challenge": {challenge}, "device": {"Ana's iPhone"}}.Encode()

	if w := request(s, "GET", "/app-signin?"+q, nil, nil); w.Code != 302 || !strings.HasPrefix(w.Header().Get("Location"), "/login?next=%2Fapp-signin%3F") {
		t.Fatalf("not signed in → %d %s", w.Code, w.Header().Get("Location"))
	}
	allow := func() string {
		w := request(s, "GET", "/app-signin?"+q, nil, cookie)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "Ana&#39;s iPhone") {
			t.Fatalf("allow page %d", w.Code)
		}
		r := httptest.NewRequest("POST", "/app-signin", strings.NewReader(url.Values{"challenge": {challenge}, "device": {"Ana's iPhone"}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		rw := httptest.NewRecorder()
		s.Router().ServeHTTP(rw, r)
		loc := rw.Header().Get("Location")
		if !strings.HasPrefix(loc, "pocketphotos://signed-in?code=") {
			t.Fatalf("allow → %s", loc)
		}
		return strings.TrimPrefix(loc, "pocketphotos://signed-in?code=")
	}
	exchange := func(c, v string) (int, map[string]any) {
		w := request(s, "POST", "/api/v1/auth/app/exchange", map[string]string{"code": c, "verifier": v}, nil)
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m
	}
	code := allow()
	if st, _ := exchange(code, strings.Repeat("x", 50)); st != 401 {
		t.Fatalf("a wrong verifier got %d", st)
	}
	if st, _ := exchange(code, verifier); st != 401 {
		t.Fatalf("a used code got %d", st)
	}
	st, m := exchange(allow(), verifier)
	tok, _ := m["token"].(string)
	if st != 200 || !strings.HasPrefix(tok, "pphotos_") {
		t.Fatalf("exchange → %d %v", st, m)
	}
	if u, _ := m["user"].(map[string]any); u["email"] != "ana@example.com" {
		t.Fatalf("user %v", m["user"])
	}
	r := httptest.NewRequest("PROPFIND", "/dav/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set("Depth", "0")
	rw := httptest.NewRecorder()
	s.Router().ServeHTTP(rw, r)
	if rw.Code != http.StatusMultiStatus {
		t.Fatalf("the app's token opens the inbox: %d", rw.Code)
	}
}
