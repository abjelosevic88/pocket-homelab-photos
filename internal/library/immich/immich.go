// Package immich is the Immich driver behind library.Library: the only code in
// Pocket Photos that knows Immich's HTTP API and JSON. It translates Pocket's
// queries and shapes to Immich's at this edge, and every ID through the ID
// map, both ways. When Immich changes its API, this package (and the contract
// recordings in internal/immichcontract) is what follows.
//
// Immich is AGPL: this talks to it over HTTP and reads its answers; it holds
// none of Immich's code.
package immich

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// Conn is one person's way into an Immich: its API address, the address
// recipients of a shared link (and phones) use, and their key or session.
type Conn struct {
	Base    string // "http://immich:2283/api"
	Public  string
	Secret  string
	Session bool   // Secret is a session token (Bearer), not an API key
	Driver  string // library.DriverImmichBundled or library.DriverImmichExternal
}

// Lib is a person's library in their Immich.
type Lib struct {
	c    Conn
	http *http.Client
	ids  library.IDMap
	inst string
	// admin signs in as Immich's administrator (WithAdmin), for Settle; nil: not known
	admin func(context.Context) (string, error)
}

// New opens a person's library in Immich. client must not follow redirects
// (Lib follows Immich's own media redirects itself, once).
func New(c Conn, client *http.Client, ids library.IDMap) *Lib {
	if ids == nil {
		ids = library.Identity{}
	}
	return &Lib{c: c, http: client, ids: ids, inst: Instance(c.Base)}
}

// Instance names an Immich for the ID map: its address without /api.
func Instance(base string) string {
	return "immich:" + strings.TrimSuffix(strings.TrimRight(strings.ToLower(base), "/"), "/api")
}

func (l *Lib) Driver() string   { return l.c.Driver }
func (l *Lib) Instance() string { return l.inst }

// Conn is the connection this library uses.
func (l *Lib) Conn() Conn { return l.c }

// Do sends one request to Immich as the person (path below /api, with its
// query). Only Pocket's own code and the legacy /immich routes use it directly.
func (l *Lib) Do(ctx context.Context, method, path string, body io.Reader, headers http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, l.c.Base+path, body)
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"Content-Type", "Range", "If-Range", "Accept"} {
		if v := headers.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	if l.c.Session {
		req.Header.Set("Authorization", "Bearer "+l.c.Secret)
	} else {
		req.Header.Set("x-api-key", l.c.Secret)
	}
	return l.http.Do(req)
}

var errUnreachable = library.Errorf(library.ErrUnavailable, "Immich request failed; check the server connection")

// call sends JSON (in may be nil) and reads JSON into out (may be nil). what
// names the thing for an error ("open the photo"). A 400 or 404 on a call
// about one thing means it isn't there for this person (Immich answers 400
// "no access" for another person's photo): notFound says so.
func (l *Lib) call(ctx context.Context, method, path string, in, out any, what string, notFound bool) error {
	var body io.Reader
	h := http.Header{"Accept": {"application/json"}}
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
		h.Set("Content-Type", "application/json")
	}
	res, err := l.Do(ctx, method, path, body, h)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errUnreachable
	}
	defer res.Body.Close()
	if err := statusErr(res, what, notFound); err != nil {
		return err
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(out); err != nil {
		return library.Errorf(library.ErrUnavailable, "Immich sent an answer that could not be read")
	}
	return nil
}

func statusErr(res *http.Response, what string, notFound bool) error {
	switch c := res.StatusCode; {
	case c >= 200 && c < 300:
		return nil
	case c == 404 || (notFound && (c == 400 || c == 403)):
		return library.Errorf(library.ErrNotFound, "not found")
	case c == 401:
		return library.Errorf(library.ErrUnavailable, "Immich rejected this connection; check your Immich key in Settings")
	case c == 400 || c == 403 || c == 409 || c == 422:
		msg := immichMessage(res)
		if msg == "" {
			msg = "Immich could not " + what + " (" + res.Status + ")"
		}
		return library.Errorf(library.ErrInvalid, msg)
	}
	return library.Errorf(library.ErrUnavailable, "Immich could not "+what+" ("+res.Status+")")
}

// immichMessage is the words of Immich's error answer ({message: string | string[]}).
func immichMessage(res *http.Response) string {
	var v struct {
		Message any `json:"message"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&v) != nil {
		return ""
	}
	switch m := v.Message.(type) {
	case string:
		return m
	case []any:
		parts := []string{}
		for _, p := range m {
			if s, ok := p.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	}
	return ""
}

func (l *Lib) pub(kind, id string) string {
	if id == "" {
		return ""
	}
	return l.ids.ToPocket(kind, l.inst, id)
}

func (l *Lib) src(kind, id string) string {
	if id == "" {
		return ""
	}
	return l.ids.ToSource(kind, l.inst, id)
}

func (l *Lib) srcs(kind string, ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = l.src(kind, id)
	}
	return out
}

func (l *Lib) pubs(kind string, ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = l.pub(kind, id)
	}
	return out
}

// ---- features ----

// serverFeatures are Immich's /server/features, kept a minute per Immich.
var featureCache = struct {
	sync.Mutex
	m map[string]featureKeep
}{m: map[string]featureKeep{}}

type featureKeep struct {
	f  map[string]bool
	at time.Time
}

func (l *Lib) serverFeatures(ctx context.Context) (map[string]bool, error) {
	featureCache.Lock()
	k, ok := featureCache.m[l.c.Base]
	featureCache.Unlock()
	if ok && time.Since(k.at) < time.Minute {
		return k.f, nil
	}
	var f map[string]bool
	if err := l.call(ctx, http.MethodGet, "/server/features", nil, &f, "read its features", false); err != nil {
		return nil, err
	}
	featureCache.Lock()
	featureCache.m[l.c.Base] = featureKeep{f, time.Now()}
	featureCache.Unlock()
	return f, nil
}

// Features is what this Immich does for the person now: everything Immich
// has, each switched on or off in Immich's settings, and "temporarily
// unavailable" when Immich doesn't answer.
func (l *Lib) Features(ctx context.Context) (library.Features, error) {
	out := library.Features{Contract: core.PhotosContract, Driver: l.c.Driver, Features: map[string]library.Feature{}}
	f, err := l.serverFeatures(ctx)
	ok := library.Feature{Status: core.PhotoFeatureOK}
	down := library.Feature{Status: core.PhotoFeatureUnavailable, Reason: "Immich isn't answering right now"}
	set := func(name, flag, off string) {
		switch {
		case err != nil:
			out.Features[name] = down
		case flag != "" && !f[flag]:
			out.Features[name] = library.Feature{Status: core.PhotoFeatureNeedsAddon, Reason: off}
		default:
			out.Features[name] = ok
		}
	}
	set(core.PhotoFeatureSmartSearch, "smartSearch", "Smart search is switched off in Immich (Administration → Settings → Machine learning)")
	set(core.PhotoFeatureFaces, "facialRecognition", "Faces are switched off in Immich (Administration → Settings → Machine learning)")
	set(core.PhotoFeatureOCR, "ocr", "Text recognition is switched off in Immich (Administration → Settings → Machine learning)")
	set(core.PhotoFeatureMap, "map", "The map is switched off in Immich (Administration → Settings → Map)")
	set(core.PhotoFeatureTrash, "trash", "The trash is switched off in Immich (Administration → Settings → Trash)")
	set(core.PhotoFeatureMemories, "", "")
	set(core.PhotoFeatureViewerEdits, "", "")
	set(core.PhotoFeatureStacks, "", "")
	set(core.PhotoFeaturePhoneBackup, "", "")
	set(core.PhotoFeatureSharedLinks, "", "")
	if err == nil && l.c.Public == "" {
		out.Features[core.PhotoFeatureSharedLinks] = library.Feature{Status: core.PhotoFeatureNeedsAddon, Reason: "Shared links need Immich's public address (IMMICH_PUBLIC_URL on the server)"}
	}
	return out, nil
}

// smartOff says whether smart search is known to be off (then a smart search is a file name search).
func (l *Lib) smartOff(ctx context.Context) bool {
	f, err := l.serverFeatures(ctx)
	return err == nil && !f["smartSearch"]
}

// ---- the person ----

// User is who the person is on this Immich (Settings shows it).
type User struct {
	Name       string `json:"name,omitempty"`
	Email      string `json:"email,omitempty"`
	QuotaBytes *int64 `json:"quota_bytes,omitempty"`
	UsedBytes  *int64 `json:"used_bytes,omitempty"`
}

// Me reads who the connection signs in as. An error means the connection doesn't work.
func (l *Lib) Me(ctx context.Context) (*User, error) {
	var v struct {
		Name              string `json:"name"`
		Email             string `json:"email"`
		QuotaSizeInBytes  *int64 `json:"quotaSizeInBytes"`
		QuotaUsageInBytes *int64 `json:"quotaUsageInBytes"`
	}
	if err := l.call(ctx, http.MethodGet, "/users/me", nil, &v, "read your account", false); err != nil {
		return nil, err
	}
	return &User{Name: v.Name, Email: v.Email, QuotaBytes: v.QuotaSizeInBytes, UsedBytes: v.QuotaUsageInBytes}, nil
}

// ---- media ----

var mediaHeaders = []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Content-Disposition", "ETag", "Last-Modified"}

func (l *Lib) media(ctx context.Context, path string, h http.Header) (*library.Media, error) {
	if h == nil {
		h = http.Header{}
	}
	res, err := l.Do(ctx, http.MethodGet, path, nil, h)
	if err != nil {
		return nil, errUnreachable
	}
	// Immich answers some media reads with a redirect to another of its routes
	// (a full-size picture of a JPEG is the original itself): follow it, once,
	// when it stays on this Immich.
	if next := l.redirect(res); next != "" {
		res.Body.Close()
		if res, err = l.Do(ctx, http.MethodGet, next, nil, h); err != nil {
			return nil, errUnreachable
		}
	}
	switch res.StatusCode {
	case 200, 206, 304, 416:
	default:
		err := statusErr(res, "give the picture", true)
		res.Body.Close()
		if err == nil {
			err = library.Errorf(library.ErrUnavailable, "Immich could not give the file ("+res.Status+")")
		}
		return nil, err
	}
	out := &library.Media{Status: res.StatusCode, Header: http.Header{}, Body: res.Body}
	for _, k := range mediaHeaders {
		if v := res.Header.Get(k); v != "" {
			out.Header.Set(k, v)
		}
	}
	return out, nil
}

// redirect is the path (below /api) a redirect answer points to, or "" when it
// isn't a redirect to a media route of the same Immich.
func (l *Lib) redirect(res *http.Response) string {
	switch res.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return ""
	}
	loc, err := res.Location()
	if err != nil {
		return ""
	}
	base, err := url.Parse(l.c.Base)
	if err != nil || loc.Host != base.Host || !strings.HasPrefix(loc.Path, base.Path+"/") {
		return ""
	}
	path := strings.TrimPrefix(loc.Path, base.Path)
	if !mediaRoute(path) {
		return ""
	}
	if loc.RawQuery != "" {
		path += "?" + loc.RawQuery
	}
	return path
}

// mediaRoute says whether a path is one of the media reads a redirect may lead to.
func mediaRoute(p string) bool {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if len(parts) == 3 && parts[0] == "assets" && (parts[2] == "thumbnail" || parts[2] == "original") {
		return true
	}
	return len(parts) == 4 && parts[0] == "assets" && parts[2] == "video" && parts[3] == "playback"
}

func (l *Lib) Media(ctx context.Context, id string, kind library.MediaKind, o library.MediaOptions) (*library.Media, error) {
	sid := url.PathEscape(l.src(library.KindAsset, id))
	switch kind {
	case library.MediaThumbnail, library.MediaPreview, library.MediaFullsize:
		return l.media(ctx, fmt.Sprintf("/assets/%s/thumbnail?size=%s&edited=%t", sid, kind, o.Edited), o.Headers)
	case library.MediaOriginal:
		return l.media(ctx, "/assets/"+sid+"/original", o.Headers)
	case library.MediaVideo:
		return l.media(ctx, "/assets/"+sid+"/video/playback", o.Headers)
	}
	return nil, library.Errorf(library.ErrInvalid, "unknown picture size")
}

func (l *Lib) PersonThumbnail(ctx context.Context, id string) (*library.Media, error) {
	return l.media(ctx, "/people/"+url.PathEscape(l.src(library.KindPerson, id))+"/thumbnail", nil)
}

func (l *Lib) Download(ctx context.Context, ids []string) (*library.Media, error) {
	raw, _ := json.Marshal(map[string]any{"assetIds": l.srcs(library.KindAsset, ids)})
	res, err := l.Do(ctx, http.MethodPost, "/download/archive", bytes.NewReader(raw), http.Header{"Content-Type": {"application/json"}})
	if err != nil {
		return nil, errUnreachable
	}
	if err := statusErr(res, "prepare the download", false); err != nil {
		res.Body.Close()
		return nil, err
	}
	out := &library.Media{Status: 200, Header: http.Header{"Content-Type": {"application/zip"}}, Body: res.Body}
	if v := res.Header.Get("Content-Length"); v != "" {
		out.Header.Set("Content-Length", v)
	}
	return out, nil
}

var errNoIDs = errors.New("no photos chosen")

func decode(r io.Reader, v any) error {
	return json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(v)
}
