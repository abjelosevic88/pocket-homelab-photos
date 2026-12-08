package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
	"github.com/go-chi/chi/v5"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type connection struct{ Base, Public, Secret, Kind, Via string }

// A person without a way into a library yet (nothing is broken): the routes
// say so in these words, and the /pocket routes answer with nothing.
var (
	errNotConnected = errors.New("connect your Immich account to open your library")
	errNoImmichKey  = errors.New("add your Immich API key in Pocket Core")
)

func apiBase(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("configure a valid IMMICH_URL on the server")
	}
	return strings.TrimSuffix(strings.TrimRight(raw, "/"), "/api") + "/api", nil
}
func (s *Server) connection(ctx context.Context, u *store.User) (*connection, error) {
	var sealed, kind, email string
	e := s.store.DB.QueryRowContext(ctx, `SELECT secret,kind,email FROM connections WHERE user_id=?`, u.ID).Scan(&sealed, &kind, &email)
	if errors.Is(e, sql.ErrNoRows) && s.bundledOn() {
		// the Immich that came with Pocket Photos: everyone has an account there (bundled.go)
		if e := s.bundledConnect(ctx, u); e != nil {
			return nil, e
		}
		e = s.store.DB.QueryRowContext(ctx, `SELECT secret,kind,email FROM connections WHERE user_id=?`, u.ID).Scan(&sealed, &kind, &email)
	}
	if e == nil {
		key, e := s.open(sealed)
		if e != nil {
			return nil, e
		}
		base, e := apiBase(s.immichURL())
		if e != nil {
			return nil, e
		}
		via := "direct"
		if be, _ := s.bundledLogin(ctx, u.ID); be != "" && strings.EqualFold(be, email) {
			via = "bundled"
		}
		return &connection{base, s.cfg.ImmichPublicURL, key, kind, via}, nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return nil, e
	}
	if s.core.Configured() {
		// Authorization must reflect Core's current switch, including for media
		// requests. Cached credentials (or stale-on-error fallback) bypass revocation.
		cred, e := s.core.ServiceForFresh(ctx, u.Email, "immich")
		if e != nil {
			return nil, e
		}
		base, e := apiBase(cred.URL)
		if e != nil {
			return nil, e
		}
		if cred.Key == "" {
			return nil, errNoImmichKey
		}
		public := cred.PublicURL
		if public == "" {
			public = s.cfg.ImmichPublicURL
		}
		if public == "" {
			public = strings.TrimSuffix(base, "/api")
		}
		return &connection{base, public, cred.Key, "api", "core"}, nil
	}
	return nil, errNotConnected
}
func (s *Server) upstream(ctx context.Context, c *connection, method, path string, body io.Reader, headers http.Header) (*http.Response, error) {
	return s.immichLib(c).Do(ctx, method, path, body, headers)
}
func (s *Server) handleConnection(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	if s.driver() == library.DriverNative {
		out := map[string]any{"connected": s.native != nil, "via": "native", "driver": s.driver(), "core": s.core.Configured(),
			"user": map[string]any{"name": u.Name, "email": u.Email}, "public_url": firstNonEmpty(s.cfg.ShareURL, s.cfg.BaseURL)}
		if s.native == nil {
			out["message"] = errNoNative.Error()
		}
		writeJSON(w, 200, out)
		return
	}
	c, e := s.connection(r.Context(), u)
	if e != nil {
		writeJSON(w, 200, map[string]any{"connected": false, "message": e.Error(), "server_configured": s.immichURL() != "", "public_url": s.cfg.ImmichPublicURL, "core": s.core.Configured(), "bundled": s.bundledOn(), "driver": s.driver()})
		return
	}
	user, e := s.immichLib(c).Me(r.Context())
	if e != nil {
		msg := "Immich is unreachable"
		if errors.Is(e, library.ErrUnavailable) && strings.Contains(e.Error(), "rejected") {
			msg = "Immich rejected this connection. Check your credentials and user.read permission."
		}
		writeJSON(w, 200, map[string]any{"connected": false, "message": msg, "server_configured": s.immichURL() != "", "driver": s.driver()})
		return
	}
	out := map[string]any{"connected": true, "user": user, "via": c.Via, "public_url": c.Public, "server_configured": s.immichURL() != "", "core": s.core.Configured(), "bundled": s.bundledOn(), "driver": s.driver()}
	if compat := s.immichCompat(r.Context(), c); compat != nil {
		out["immich"] = compat // the version check behind the "hasn't been tested" banner
	}
	if c.Via == "bundled" {
		// their own login, for Immich's phone app where its port is published
		if email, pw := s.bundledLogin(r.Context(), u.ID); email != "" {
			out["immich_login"] = map[string]string{"email": email, "password": pw}
		}
	}
	if s.bundledOn() && u.Role == "admin" {
		if pw := s.openKV(r.Context(), kvBundledAdmin); pw != "" {
			out["bundled_admin"] = map[string]string{"email": bundledAdminEmail, "password": pw}
		}
	}
	writeJSON(w, 200, out)
}
func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	var in struct {
		APIKey   string `json:"api_key"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if decode(r, &in) != nil {
		writeErr(w, 400, "invalid connection")
		return
	}
	base, e := apiBase(s.immichURL())
	if e != nil {
		writeErr(w, 400, e.Error())
		return
	}
	c := &connection{Base: base, Secret: strings.TrimSpace(in.APIKey), Kind: "api"}
	if c.Secret == "" && in.Email != "" && in.Password != "" {
		b, _ := json.Marshal(map[string]string{"email": in.Email, "password": in.Password})
		res, e := s.upstream(r.Context(), c, "POST", "/auth/login", bytes.NewReader(b), http.Header{"Content-Type": []string{"application/json"}})
		if e != nil {
			writeErr(w, 502, "Immich is unreachable")
			return
		}
		defer res.Body.Close()
		var v struct {
			AccessToken string `json:"accessToken"`
		}
		if res.StatusCode != 201 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&v) != nil || v.AccessToken == "" {
			writeErr(w, 401, "Immich sign-in failed; use an API key if password sign-in is disabled")
			return
		}
		c.Secret = v.AccessToken
		c.Kind = "session"
	}
	if c.Secret == "" {
		writeErr(w, 400, "enter an Immich API key or email and password")
		return
	}
	res, e := s.upstream(r.Context(), c, "GET", "/users/me", nil, nil)
	if e != nil {
		writeErr(w, 502, "Immich is unreachable")
		return
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		writeErr(w, 401, "Immich rejected these credentials; API keys need user.read permission")
		return
	}
	sealed, e := s.seal(c.Secret)
	if e != nil {
		s.fail(w, e, "encrypt connection")
		return
	}
	_, e = s.store.DB.ExecContext(r.Context(), `INSERT INTO connections(user_id,secret,kind,email,updated_at) VALUES(?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET secret=excluded.secret,kind=excluded.kind,email=excluded.email,updated_at=excluded.updated_at`, actorID(r.Context()), sealed, c.Kind, in.Email, store.Now())
	if e != nil {
		s.fail(w, e, "save connection")
		return
	}
	out := map[string]any{"connected": true}
	if compat := s.immichCompat(r.Context(), c); compat != nil {
		out["immich"] = compat
	}
	writeJSON(w, 200, out)
}
func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	_, e := s.store.DB.ExecContext(r.Context(), `DELETE FROM connections WHERE user_id=?`, actorID(r.Context()))
	if e != nil {
		s.fail(w, e, "disconnect")
		return
	}
	w.WriteHeader(204)
}

type proxyRule struct {
	methods string
	path    *regexp.Regexp
}

var immichRules = []proxyRule{
	{"GET", regexp.MustCompile(`^/(users/me|server/(version|features|config)|assets/statistics|albums/statistics|search/(cities|explore|suggestions)|map/markers|timeline/(buckets|bucket))$`)},
	{"POST", regexp.MustCompile(`^/search/(metadata|smart|random|large-assets)$`)},
	{"GET POST", regexp.MustCompile(`^/(albums|shared-links|memories)$`)},
	{"GET", regexp.MustCompile(`^/people$`)},
	{"POST PUT DELETE", regexp.MustCompile(`^/assets$`)},
	{"GET PUT", regexp.MustCompile(`^/assets/[a-fA-F0-9-]{36}$`)},
	{"GET", regexp.MustCompile(`^/assets/[a-fA-F0-9-]{36}/(thumbnail|original|video/playback)$`)},
	{"GET PUT DELETE", regexp.MustCompile(`^/assets/[a-fA-F0-9-]{36}/edits$`)},
	{"GET PATCH DELETE", regexp.MustCompile(`^/(albums|shared-links)/[a-fA-F0-9-]{36}$`)},
	{"PUT DELETE", regexp.MustCompile(`^/albums/[a-fA-F0-9-]{36}/assets$`)},
	{"GET PUT", regexp.MustCompile(`^/people/[a-fA-F0-9-]{36}$`)},
	{"GET", regexp.MustCompile(`^/people/[a-fA-F0-9-]{36}/(thumbnail|statistics)$`)},
	{"GET PUT DELETE", regexp.MustCompile(`^/memories/[a-fA-F0-9-]{36}$`)},
	{"POST", regexp.MustCompile(`^/trash/restore/assets$`)},
	{"POST", regexp.MustCompile(`^/download/(archive|info)$`)},
	{"POST", regexp.MustCompile(`^/stacks$`)},
}

func allowedImmich(method, path string) bool {
	for _, rule := range immichRules {
		if strings.Contains(" "+rule.methods+" ", " "+method+" ") && rule.path.MatchString(path) {
			return true
		}
	}
	return false
}

// handleImmich is the legacy /api/v1/immich/* alias, kept for apps that
// haven't moved to /api/v1/photos yet and for addresses stored before
// (thumbnail URLs in Search, Day and Core). On an Immich install it passes the
// 16 route groups through, with Pocket's IDs translated to Immich's (path and
// request); on any other driver only a photo's thumbnail and original are
// served (what stored URLs point at), and everything else is gone (410).
func (s *Server) handleImmich(w http.ResponseWriter, r *http.Request) {
	path := "/" + chi.URLParam(r, "*")
	if !library.IsImmich(s.driver()) || s.openLibrary != nil {
		s.legacyOnLibrary(w, r, path)
		return
	}
	if !allowedImmich(r.Method, path) {
		writeErr(w, 404, "unsupported photo operation")
		return
	}
	c, e := s.connection(r.Context(), userFrom(r.Context()))
	if e != nil {
		writeJSON(w, 409, map[string]string{"error": e.Error(), "code": "connection_unavailable"})
		return
	}
	lib := s.immichLib(c)
	ids := s.legacyIDs(lib)
	mapped := s.ids != nil && s.ids.Len() > 0
	if mapped {
		path = ids.path(path)
	}
	q := r.URL.Query()
	for _, key := range []string{"key", "slug", "token", "apiKey"} {
		q.Del(key)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	limit := int64(2 << 20)
	if r.Method == "POST" && strings.Split(path, "?")[0] == "/assets" {
		limit = 20 << 30
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	var body io.Reader = r.Body
	if mapped && limit == 2<<20 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			writeErr(w, 400, "invalid request")
			return
		}
		body = bytes.NewReader(ids.request(raw))
	}
	res, e := lib.Do(r.Context(), r.Method, path, body, r.Header)
	if e != nil {
		writeErr(w, 502, "Immich request failed; check the server connection")
		return
	}
	// Immich answers some media reads with a redirect to another of its routes (a full-size
	// picture of a JPEG is the original itself). The browser can't follow it to Immich, so
	// follow it here, once, when it stays on this Immich and on a route the proxy allows.
	if next := s.immichRedirect(c, r.Method, res); next != "" {
		res.Body.Close()
		if res, e = lib.Do(r.Context(), http.MethodGet, next, nil, r.Header); e != nil {
			writeErr(w, 502, "Immich request failed; check the server connection")
			return
		}
	}
	defer res.Body.Close()
	if mapped && strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
		if err == nil {
			raw = ids.response(path, raw)
			res.Header.Del("Content-Length")
			res.Body = io.NopCloser(bytes.NewReader(raw))
		}
	}
	relay(w, res)
}

// immichRedirect is the path (below /api, with its query) a GET's redirect points to, or ""
// when it isn't a redirect to an allowed route of the same Immich.
func (s *Server) immichRedirect(c *connection, method string, res *http.Response) string {
	switch res.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return ""
	}
	loc, err := res.Location()
	if method != http.MethodGet || err != nil {
		return ""
	}
	base, err := url.Parse(c.Base)
	if err != nil || loc.Host != base.Host || !strings.HasPrefix(loc.Path, base.Path+"/") {
		return ""
	}
	path := strings.TrimPrefix(loc.Path, base.Path)
	if !allowedImmich(http.MethodGet, path) {
		return ""
	}
	if loc.RawQuery != "" {
		path += "?" + loc.RawQuery
	}
	return path
}
func relay(w http.ResponseWriter, res *http.Response) {
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Content-Disposition", "ETag", "Last-Modified"} {
		if v := res.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}
