package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/cloud"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
	"github.com/go-chi/chi/v5"
)

// The phone inbox: a small WebDAV server at /dav/ that phone backup apps
// (PhotoSync, FolderSync, Nextcloud-style uploaders) send photos to. It is
// Pocket's own way in, the same whichever library is behind (the Pocket
// library or Immich): every file is handed to the person's library through
// Library.Upload, so a phone keeps backing up through a switch of drivers.
//
// It signs in with the person's email (or username) and an app password (an
// API token from Settings → Phone backup), never a browser cookie.
//
// What it promises:
//   - a file is added only when all of it arrived: a PUT cut off midway adds
//     nothing, and its retry is the first complete copy;
//   - the same photo sent twice (retries, two apps, a reinstalled app) is one
//     photo: the library keeps one original per person;
//   - the folder lists what the phone sent (names, sizes, dates), so an app
//     that checks the server first doesn't send it again;
//   - an .aae or .xmp sent along is kept with its photo (sidecars.go);
//   - deleting or moving files in the inbox never deletes a photo.

const davPrefix = "/dav"

func init() {
	for _, m := range []string{"PROPFIND", "PROPPATCH", "MKCOL", "MOVE", "COPY", "LOCK", "UNLOCK"} {
		chi.RegisterMethod(m)
	}
}

// listedOnly are files phones send along that aren't photos and aren't kept:
// in the list (so the app sees they arrived), not in the library. The .aae and
// .xmp sidecars are kept (sidecars.go).
var listedOnly = map[string]bool{".json": true, ".txt": true, ".db": true, ".ini": true, ".nomedia": true, ".thm": true}

func (s *Server) davRoutes(r interface {
	Handle(string, http.Handler)
}) {
	h := http.HandlerFunc(s.handleDAV)
	r.Handle(davPrefix, h)
	r.Handle(davPrefix+"/*", h)
}

func (s *Server) handleDAV(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.InboxEnabled {
		writeErr(w, 404, "the phone inbox is switched off (INBOX_ENABLED)")
		return
	}
	u := s.davUser(r)
	if u == nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="Pocket Photos", charset="UTF-8"`)
		http.Error(w, "sign in with your email and an app password from Settings → Phone backup", http.StatusUnauthorized)
		return
	}
	p, ok := davPath(r.URL.Path)
	if !ok {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	ctx := context.WithValue(r.Context(), userKey, u)
	r = r.WithContext(ctx)
	switch r.Method {
	case http.MethodPut, http.MethodDelete, "MOVE", "COPY":
		// a switch between libraries pauses new photos for a few minutes: the phone sends them again
		if paused, _ := s.writesPaused(); paused {
			w.Header().Set("Retry-After", "120")
			http.Error(w, "the library is being moved: try again in a few minutes", http.StatusServiceUnavailable)
			return
		}
		s.moves.inflight.Add(1)
		defer s.moves.inflight.Add(-1)
	}
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("DAV", "1, 2")
		w.Header().Set("MS-Author-Via", "DAV")
		w.Header().Set("Allow", "OPTIONS, PROPFIND, PROPPATCH, MKCOL, PUT, GET, HEAD, DELETE, MOVE, COPY, LOCK, UNLOCK")
		w.WriteHeader(http.StatusOK)
	case "PROPFIND":
		s.davPropfind(w, r, u, p)
	case "PROPPATCH":
		s.davProppatch(w, r, u, p)
	case "MKCOL":
		s.davMkcol(w, r, u, p)
	case http.MethodPut:
		s.davPut(w, r, u, p)
	case http.MethodGet, http.MethodHead:
		s.davGet(w, r, u, p)
	case http.MethodDelete:
		s.davDelete(w, r, u, p)
	case "MOVE", "COPY":
		s.davMove(w, r, u, p, r.Method == "MOVE")
	case "LOCK":
		s.davLock(w, r, p)
	case "UNLOCK":
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "OPTIONS, PROPFIND, PROPPATCH, MKCOL, PUT, GET, HEAD, DELETE, MOVE, COPY, LOCK, UNLOCK")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// davUser is who signs in: Basic with an app password (or a Pocket Core token), or a Bearer token.
func (s *Server) davUser(r *http.Request) *store.User {
	ctx := r.Context()
	if user, pass, ok := r.BasicAuth(); ok && pass != "" {
		u, err := s.basicUser(ctx, user, pass)
		if err != nil {
			return nil
		}
		return u
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(h), "bearer ") {
		u, err := s.resolveUser(r)
		if err != nil {
			return nil
		}
		return u
	}
	return nil
}

// davPath is the inbox path of a request ("/" for the root, "/a/b.jpg").
func davPath(p string) (string, bool) {
	p = strings.TrimPrefix(p, davPrefix)
	if p == "" {
		p = "/"
	}
	if strings.ContainsRune(p, 0) || len(p) > 1024 {
		return "", false
	}
	c := path.Clean("/" + p)
	return c, true
}

type inboxEntry struct {
	Path      string
	Dir       bool
	Size      int64
	Modified  time.Time
	AssetID   string
	Duplicate bool
	SidecarOf string // a sidecar kept with this photo
	Spool     string // a sidecar waiting for its photo, in DATA_DIR/inbox-sidecars
}

func (s *Server) inboxGet(ctx context.Context, uid int64, p string) (*inboxEntry, error) {
	var e inboxEntry
	var mod string
	err := s.store.DB.QueryRowContext(ctx, `SELECT path, dir, size, modified, asset_id, duplicate, sidecar_of, spool FROM inbox_entries WHERE user_id=? AND path=?`, uid, p).
		Scan(&e.Path, &e.Dir, &e.Size, &mod, &e.AssetID, &e.Duplicate, &e.SidecarOf, &e.Spool)
	if err != nil {
		return nil, err
	}
	e.Modified = store.ParseTime(mod)
	return &e, nil
}

// inboxDirExists says whether a folder exists: made, or holding something.
func (s *Server) inboxDirExists(ctx context.Context, uid int64, p string) bool {
	if p == "/" {
		return true
	}
	var n int
	_ = s.store.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM inbox_entries WHERE user_id=? AND ((path=? AND dir=1) OR substr(path,1,?)=?)`,
		uid, p, len(p)+1, p+"/").Scan(&n)
	return n > 0
}

// inboxPut records what arrived at a path; on disk (synchronous=FULL) when it
// returns, since the phone is told right after.
func (s *Server) inboxPut(ctx context.Context, uid int64, e inboxEntry) error {
	return store.Durably(ctx, s.store.DB, func(c *sql.Conn) error {
		_, err := c.ExecContext(ctx, `INSERT INTO inbox_entries(user_id, path, dir, size, modified, asset_id, driver, duplicate, received_at, sidecar_of, spool)
		VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(user_id, path) DO UPDATE SET dir=excluded.dir, size=excluded.size, modified=excluded.modified,
		asset_id=excluded.asset_id, driver=excluded.driver, duplicate=excluded.duplicate, received_at=excluded.received_at,
		sidecar_of=excluded.sidecar_of, spool=excluded.spool`,
			uid, e.Path, e.Dir, e.Size, store.FormatTime(e.Modified), e.AssetID, s.driver(), e.Duplicate, store.Now(), e.SidecarOf, e.Spool)
		return err
	})
}

// inboxMkdirs makes the folders above a path.
func (s *Server) inboxMkdirs(ctx context.Context, uid int64, p string) error {
	for d := path.Dir(p); d != "/" && d != "."; d = path.Dir(d) {
		if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO inbox_entries(user_id, path, dir, modified, received_at) VALUES(?,?,1,?,?)
			ON CONFLICT(user_id, path) DO NOTHING`, uid, d, store.Now(), store.Now()); err != nil {
			return err
		}
	}
	return nil
}

// ---- PUT: a file arrives ----

func (s *Server) davPut(w http.ResponseWriter, r *http.Request, u *store.User, p string) {
	ctx := r.Context()
	if p == "/" || strings.HasSuffix(r.URL.Path, "/") {
		http.Error(w, "can't write a folder", http.StatusMethodNotAllowed)
		return
	}
	if e, err := s.inboxGet(ctx, u.ID, p); err == nil && e.Dir {
		http.Error(w, "a folder has that name", http.StatusMethodNotAllowed)
		return
	}
	name := path.Base(p)
	modified := davMtime(r)
	if err := s.inboxMkdirs(ctx, u.ID, p); err != nil {
		s.fail(w, err, "inbox")
		return
	}
	_, missing := s.inboxGet(ctx, u.ID, p) // nil: it was there already (overwritten: 204)
	ext := strings.ToLower(path.Ext(name))
	if native.IsSidecar(name) && !strings.HasPrefix(name, "._") {
		s.davPutSidecar(w, r, u, p, missing != nil)
		return
	}
	if strings.HasPrefix(name, ".") || listedOnly[ext] {
		// not a photo: listed so the app sees it arrived, not kept
		n, err := io.Copy(io.Discard, io.LimitReader(r.Body, 64<<20))
		if err != nil {
			return
		}
		if err := s.inboxPut(ctx, u.ID, inboxEntry{Path: p, Size: n, Modified: modified}); err != nil {
			s.fail(w, err, "inbox")
			return
		}
		davCreated(w, missing != nil)
		return
	}
	if !mediaFile(name) {
		// the library decides by the bytes too, but a file without a photo's
		// or video's name is refused before it is sent on
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		http.Error(w, "only photos and videos can be backed up here", http.StatusUnsupportedMediaType)
		return
	}
	l, err := s.library(ctx, u)
	if err != nil {
		http.Error(w, "your photo library isn't connected: "+err.Error(), http.StatusConflict)
		return
	}
	body, size, cleanup, err := s.davBody(r, l)
	if err != nil {
		s.log.Info("phone inbox: upload cut off", "user", u.Email, "path", p, "error", err)
		http.Error(w, "the file didn't arrive in full; nothing was added", http.StatusBadRequest)
		return
	}
	defer cleanup()
	up, err := l.Upload(ctx, library.Upload{Name: name, Body: body, Taken: modified, Modified: modified})
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		s.log.Info("phone inbox: not added", "user", u.Email, "path", p, "error", err)
		switch {
		case errors.Is(err, library.ErrInvalid):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, library.ErrUnavailable):
			http.Error(w, "your photo library isn't answering; try again later", http.StatusServiceUnavailable)
		default:
			http.Error(w, "the photo couldn't be added: "+err.Error(), http.StatusBadGateway)
		}
		return
	}
	if size < 0 {
		size = r.ContentLength
	}
	if err := s.inboxPut(context.WithoutCancel(ctx), u.ID, inboxEntry{Path: p, Size: size, Modified: modified, AssetID: up.ID, Duplicate: up.Duplicate}); err != nil {
		s.fail(w, err, "inbox")
		return
	}
	s.log.Info("phone inbox", "user", u.Email, "path", p, "id", up.ID, "duplicate", up.Duplicate, "driver", s.driver())
	s.attachWaiting(context.WithoutCancel(ctx), u, l, p, up.ID)
	w.Header().Set("ETag", `"`+up.ID+`"`)
	w.Header().Set("OC-ETag", `"`+up.ID+`"`)
	if !modified.IsZero() {
		w.Header().Set("X-OC-MTime", "accepted")
	}
	davCreated(w, missing != nil)
}

func davCreated(w http.ResponseWriter, created bool) {
	if created {
		w.WriteHeader(http.StatusCreated)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
}

// davBody is the file of a PUT for the library. The Pocket library takes the
// stream itself (it keeps nothing until all of it arrived); for Immich the
// file is first written here in full and its length checked, so a phone that
// drops off midway never leaves half a photo in Immich. size is -1 when unknown.
func (s *Server) davBody(r *http.Request, l library.Library) (io.Reader, int64, func(), error) {
	if l.Driver() == library.DriverNative {
		cr := &countReader{r: r.Body, want: r.ContentLength}
		return cr, r.ContentLength, func() {}, nil
	}
	dir := filepath.Join(s.cfg.DataDir, "inbox-spool")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, 0, nil, err
	}
	f, err := os.CreateTemp(dir, "put-*")
	if err != nil {
		return nil, 0, nil, err
	}
	cleanup := func() { f.Close(); os.Remove(f.Name()) }
	n, err := io.Copy(f, io.LimitReader(r.Body, 64<<30))
	if err == nil && r.ContentLength >= 0 && n != r.ContentLength {
		err = fmt.Errorf("%d of %d bytes arrived", n, r.ContentLength)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		cleanup()
		return nil, 0, nil, err
	}
	return f, n, cleanup, nil
}

// countReader fails a body that ends before its Content-Length.
type countReader struct {
	r    io.Reader
	n    int64
	want int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if errors.Is(err, io.EOF) && c.want >= 0 && c.n != c.want {
		return n, fmt.Errorf("%d of %d bytes arrived: %w", c.n, c.want, io.ErrUnexpectedEOF)
	}
	return n, err
}

// davMtime is the file's own date some apps send (X-OC-Mtime, seconds; or X-File-Mtime).
func davMtime(r *http.Request) time.Time {
	for _, h := range []string{"X-OC-Mtime", "X-File-Mtime", "X-Mtime"} {
		if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
			if sec, err := strconv.ParseFloat(v, 64); err == nil && sec > 0 {
				return time.Unix(int64(sec), 0).UTC()
			}
		}
	}
	return time.Time{}
}

// mediaFile says whether a name is a photo's or a video's.
func mediaFile(name string) bool {
	if _, _, ok := cloud.MediaType(name, ""); ok {
		return true
	}
	return mediaName(name, "")
}

// ---- GET, HEAD ----

func (s *Server) davGet(w http.ResponseWriter, r *http.Request, u *store.User, p string) {
	ctx := r.Context()
	e, err := s.inboxGet(ctx, u.ID, p)
	if err != nil {
		if s.inboxDirExists(ctx, u.ID, p) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprintln(w, "Pocket Photos phone inbox. Point a WebDAV backup app (PhotoSync, FolderSync) here.")
			return
		}
		http.NotFound(w, r)
		return
	}
	if e.Dir {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		return
	}
	if e.SidecarOf != "" || e.Spool != "" {
		s.davGetSidecar(w, r, u, e)
		return
	}
	if e.AssetID == "" {
		w.Header().Set("Content-Length", strconv.FormatInt(e.Size, 10))
		w.WriteHeader(http.StatusOK)
		return
	}
	l, err := s.library(ctx, u)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	s.serveMedia(w, r, l, e.AssetID, library.MediaOriginal)
}

// ---- PROPFIND, PROPPATCH ----

type davProp struct {
	href    string
	dir     bool
	size    int64
	mod     time.Time
	etag    string
	ctype   string
	quotaOK bool
	free    int64
	used    int64
}

func (s *Server) davPropfind(w http.ResponseWriter, r *http.Request, u *store.User, p string) {
	ctx := r.Context()
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20)) // every client gets every property
	var list []davProp
	self, err := s.inboxGet(ctx, u.ID, p)
	isDir := p == "/" || (err == nil && self.Dir) || (err != nil && s.inboxDirExists(ctx, u.ID, p))
	if !isDir && err != nil {
		http.NotFound(w, r)
		return
	}
	if !isDir {
		list = append(list, entryProp(*self))
	} else {
		top := davProp{href: davHref(p, true), dir: true, mod: time.Now()}
		if self != nil {
			top.mod = self.Modified
		}
		if p == "/" {
			top.quotaOK = true
			top.free = freeBytes(s.cfg.DataDir)
			_ = s.store.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(size),0) FROM inbox_entries WHERE user_id=?`, u.ID).Scan(&top.used)
		}
		list = append(list, top)
		if r.Header.Get("Depth") != "0" {
			kids, err := s.inboxChildren(ctx, u.ID, p)
			if err != nil {
				s.fail(w, err, "inbox")
				return
			}
			list = append(list, kids...)
		}
	}
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	w.WriteHeader(207)
	writeMultistatus(w, list)
}

func entryProp(e inboxEntry) davProp {
	d := davProp{href: davHref(e.Path, e.Dir), dir: e.Dir, size: e.Size, mod: e.Modified}
	if d.mod.IsZero() {
		d.mod = time.Unix(0, 0).UTC()
	}
	if !e.Dir {
		d.etag = `"` + firstNonEmptyStr(e.AssetID, fmt.Sprintf("%x-%x", e.Size, e.Modified.Unix())) + `"`
		d.ctype = "application/octet-stream"
	}
	return d
}

// inboxChildren lists what is directly in a folder: its files, and the folders below it.
func (s *Server) inboxChildren(ctx context.Context, uid int64, dir string) ([]davProp, error) {
	prefix := strings.TrimSuffix(dir, "/") + "/"
	rows, err := s.store.DB.QueryContext(ctx, `SELECT path, dir, size, modified, asset_id, duplicate FROM inbox_entries
		WHERE user_id=? AND substr(path,1,?)=? ORDER BY path`, uid, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []davProp
	for rows.Next() {
		var e inboxEntry
		var mod string
		if err := rows.Scan(&e.Path, &e.Dir, &e.Size, &mod, &e.AssetID, &e.Duplicate); err != nil {
			return nil, err
		}
		e.Modified = store.ParseTime(mod)
		rest := strings.TrimPrefix(e.Path, prefix)
		if i := strings.IndexByte(rest, '/'); i >= 0 { // deeper: its folder
			sub := prefix + rest[:i]
			if !seen[sub] {
				seen[sub] = true
				out = append(out, davProp{href: davHref(sub, true), dir: true, mod: e.Modified})
			}
			continue
		}
		if e.Dir {
			if seen[e.Path] {
				continue
			}
			seen[e.Path] = true
		}
		out = append(out, entryProp(e))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].href < out[j].href })
	return out, rows.Err()
}

func davHref(p string, dir bool) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	h := davPrefix + strings.Join(parts, "/")
	if dir && !strings.HasSuffix(h, "/") {
		h += "/"
	}
	return h
}

func writeMultistatus(w io.Writer, list []davProp) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n" + `<D:multistatus xmlns:D="DAV:">`)
	esc := func(s string) string {
		var x strings.Builder
		_ = xml.EscapeText(&x, []byte(s))
		return x.String()
	}
	for _, p := range list {
		b.WriteString("<D:response><D:href>" + esc(p.href) + "</D:href><D:propstat><D:prop>")
		name := path.Base(strings.TrimSuffix(p.href, "/"))
		if n, err := url.PathUnescape(name); err == nil {
			name = n
		}
		b.WriteString("<D:displayname>" + esc(name) + "</D:displayname>")
		b.WriteString("<D:getlastmodified>" + p.mod.UTC().Format(http.TimeFormat) + "</D:getlastmodified>")
		b.WriteString("<D:creationdate>" + p.mod.UTC().Format(time.RFC3339) + "</D:creationdate>")
		if p.dir {
			b.WriteString("<D:resourcetype><D:collection/></D:resourcetype>")
		} else {
			b.WriteString("<D:resourcetype/>")
			b.WriteString("<D:getcontentlength>" + strconv.FormatInt(p.size, 10) + "</D:getcontentlength>")
			b.WriteString("<D:getcontenttype>" + esc(p.ctype) + "</D:getcontenttype>")
			b.WriteString("<D:getetag>" + esc(p.etag) + "</D:getetag>")
		}
		if p.quotaOK {
			b.WriteString("<D:quota-available-bytes>" + strconv.FormatInt(p.free, 10) + "</D:quota-available-bytes>")
			b.WriteString("<D:quota-used-bytes>" + strconv.FormatInt(p.used, 10) + "</D:quota-used-bytes>")
		}
		b.WriteString(`<D:supportedlock><D:lockentry><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockentry></D:supportedlock>`)
		b.WriteString("</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>")
	}
	b.WriteString("</D:multistatus>\n")
	_, _ = io.WriteString(w, b.String())
}

// davProppatch takes a file's date (getlastmodified, Win32LastModifiedTime) and says yes to the rest.
func (s *Server) davProppatch(w http.ResponseWriter, r *http.Request, u *store.User, p string) {
	ctx := r.Context()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	e, err := s.inboxGet(ctx, u.ID, p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	text := string(body)
	for _, tag := range []string{"getlastmodified>", "Win32LastModifiedTime>", "lastmodified>"} {
		if i := strings.Index(text, tag); i >= 0 {
			rest := text[i+len(tag):]
			if j := strings.IndexByte(rest, '<'); j > 0 {
				if t, err := http.ParseTime(strings.TrimSpace(rest[:j])); err == nil {
					e.Modified = t
					_, _ = s.store.DB.ExecContext(ctx, `UPDATE inbox_entries SET modified=? WHERE user_id=? AND path=?`, store.FormatTime(t), u.ID, p)
				}
			}
			break
		}
	}
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	w.WriteHeader(207)
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:"><D:response><D:href>`+davHref(p, e.Dir)+
		`</D:href><D:propstat><D:prop/><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`)
}

// ---- MKCOL, DELETE, MOVE, COPY, LOCK ----

func (s *Server) davMkcol(w http.ResponseWriter, r *http.Request, u *store.User, p string) {
	ctx := r.Context()
	if p == "/" {
		http.Error(w, "exists", http.StatusMethodNotAllowed)
		return
	}
	if _, err := s.inboxGet(ctx, u.ID, p); err == nil {
		http.Error(w, "exists", http.StatusMethodNotAllowed)
		return
	}
	if err := s.inboxMkdirs(ctx, u.ID, p); err != nil {
		s.fail(w, err, "inbox")
		return
	}
	if err := s.inboxPut(ctx, u.ID, inboxEntry{Path: p, Dir: true, Modified: time.Now()}); err != nil {
		s.fail(w, err, "inbox")
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// davDelete takes a file or folder out of the inbox list. The photos stay in the library.
func (s *Server) davDelete(w http.ResponseWriter, r *http.Request, u *store.User, p string) {
	ctx := r.Context()
	if p == "/" {
		http.Error(w, "can't delete the inbox", http.StatusForbidden)
		return
	}
	// a sidecar still waiting for its photo goes with its entry (one kept with its photo stays, like the photo)
	var spooled []string
	if rows, err := s.store.DB.QueryContext(ctx, `SELECT spool FROM inbox_entries WHERE user_id=? AND spool<>'' AND (path=? OR substr(path,1,?)=?)`, u.ID, p, len(p)+1, p+"/"); err == nil {
		for rows.Next() {
			var sp string
			if rows.Scan(&sp) == nil {
				spooled = append(spooled, sp)
			}
		}
		rows.Close()
	}
	res, err := s.store.DB.ExecContext(ctx, `DELETE FROM inbox_entries WHERE user_id=? AND (path=? OR substr(path,1,?)=?)`, u.ID, p, len(p)+1, p+"/")
	if err != nil {
		s.fail(w, err, "inbox")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.NotFound(w, r)
		return
	}
	for _, sp := range spooled {
		_ = os.Remove(filepath.Join(s.sidecarSpool(), filepath.FromSlash(sp)))
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) davMove(w http.ResponseWriter, r *http.Request, u *store.User, p string, move bool) {
	ctx := r.Context()
	dest := r.Header.Get("Destination")
	du, err := url.Parse(dest)
	if err != nil || dest == "" {
		http.Error(w, "no destination", http.StatusBadRequest)
		return
	}
	to, ok := davPath(du.Path)
	if !ok || !strings.HasPrefix(du.Path, davPrefix) || to == "/" || to == p {
		http.Error(w, "bad destination", http.StatusBadRequest)
		return
	}
	src, err := s.inboxGet(ctx, u.ID, p)
	if err != nil && !s.inboxDirExists(ctx, u.ID, p) {
		http.NotFound(w, r)
		return
	}
	_, existed := s.inboxGet(ctx, u.ID, to)
	if existed == nil && r.Header.Get("Overwrite") == "F" {
		http.Error(w, "exists", http.StatusPreconditionFailed)
		return
	}
	tx, err := s.store.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err, "inbox")
		return
	}
	defer tx.Rollback()
	_, _ = tx.ExecContext(ctx, `DELETE FROM inbox_entries WHERE user_id=? AND (path=? OR substr(path,1,?)=?)`, u.ID, to, len(to)+1, to+"/")
	rows, err := tx.QueryContext(ctx, `SELECT path, dir, size, modified, asset_id, duplicate, received_at, sidecar_of, spool FROM inbox_entries
		WHERE user_id=? AND (path=? OR substr(path,1,?)=?)`, u.ID, p, len(p)+1, p+"/")
	if err != nil {
		s.fail(w, err, "inbox")
		return
	}
	type ent struct {
		path, mod, asset, recv, sidecarOf, spool string
		dir, dup                                 bool
		size                                     int64
	}
	var all []ent
	for rows.Next() {
		var e ent
		if rows.Scan(&e.path, &e.dir, &e.size, &e.mod, &e.asset, &e.dup, &e.recv, &e.sidecarOf, &e.spool) == nil {
			all = append(all, e)
		}
	}
	rows.Close()
	for _, e := range all {
		np := to + strings.TrimPrefix(e.path, p)
		spool := e.spool
		if !move && spool != "" {
			spool = "" // a copy of a waiting sidecar is listed; the one file stays with the original entry
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_entries(user_id, path, dir, size, modified, asset_id, driver, duplicate, received_at, sidecar_of, spool)
			VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(user_id, path) DO NOTHING`, u.ID, np, e.dir, e.size, e.mod, e.asset, s.driver(), e.dup, e.recv, e.sidecarOf, spool); err != nil {
			s.fail(w, err, "inbox")
			return
		}
	}
	if move {
		_, _ = tx.ExecContext(ctx, `DELETE FROM inbox_entries WHERE user_id=? AND (path=? OR substr(path,1,?)=?)`, u.ID, p, len(p)+1, p+"/")
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err, "inbox")
		return
	}
	_ = s.inboxMkdirs(ctx, u.ID, to)
	_ = src
	davCreated(w, existed != nil)
}

func (s *Server) davLock(w http.ResponseWriter, r *http.Request, p string) {
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
	tok := "opaquelocktoken:" + rand.Text()
	w.Header().Set("Lock-Token", "<"+tok+">")
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><D:prop xmlns:D="DAV:"><D:lockdiscovery><D:activelock><D:locktype><D:write/></D:locktype>`+
		`<D:lockscope><D:exclusive/></D:lockscope><D:depth>0</D:depth><D:timeout>Second-3600</D:timeout><D:locktoken><D:href>`+tok+
		`</D:href></D:locktoken><D:lockroot><D:href>`+davHref(p, false)+`</D:href></D:lockroot></D:activelock></D:lockdiscovery></D:prop>`)
}

func firstNonEmptyStr(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// ---- Settings → Phone backup ----

// handleInbox is what Settings → Phone backup shows: where to point the app, and what arrived.
func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	base := s.cfg.BaseURL
	if base == "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	out := map[string]any{"enabled": s.cfg.InboxEnabled, "url": base + davPrefix + "/", "username": u.Email, "driver": s.driver()}
	var n, dups int
	var last sql.NullString
	_ = s.store.DB.QueryRowContext(r.Context(), `SELECT COUNT(1), COALESCE(SUM(duplicate),0), MAX(received_at) FROM inbox_entries WHERE user_id=? AND dir=0 AND asset_id<>''`, u.ID).Scan(&n, &dups, &last)
	out["received"], out["duplicates"], out["last_at"] = n, dups, last.String
	var kept, waiting int
	_ = s.store.DB.QueryRowContext(r.Context(), `SELECT COALESCE(SUM(sidecar_of<>''),0), COALESCE(SUM(spool<>''),0) FROM inbox_entries WHERE user_id=? AND dir=0`, u.ID).Scan(&kept, &waiting)
	out["sidecars"] = map[string]int{"kept": kept, "waiting": waiting}
	if s.cfg.WatchDir != "" {
		var wn int
		var wlast sql.NullString
		_ = s.store.DB.QueryRowContext(r.Context(), `SELECT COUNT(1), MAX(imported_at) FROM watch_files WHERE user_id=? AND asset_id<>''`, u.ID).Scan(&wn, &wlast)
		out["watch"] = map[string]any{"folder": u.Email, "imported": wn, "last_at": wlast.String, "after": s.cfg.WatchAfter}
	}
	writeJSON(w, 200, out)
}
