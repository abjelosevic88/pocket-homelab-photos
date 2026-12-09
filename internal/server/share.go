package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/go-chi/chi/v5"
)

// The public pages of the Pocket library's shared links (library/native/links.go):
//
//	GET  /s/{key}                       the album or photos (a page of 120)
//	POST /s/{key}                       the password, when the link has one
//	GET  /s/{key}/photo/{id}            one photo, with previous and next
//	GET  /s/{key}/media/{id}/{kind}     thumbnail, preview, video, original
//	GET  /s/{key}/download              every original, as a ZIP
//	POST /s/{key}/upload                guest upload into an upload-enabled album link
//
// Everything a link opens is under /s/, so a proxy can let only /s/ in from
// the internet. The pages are made here, without the app's scripts: no
// JavaScript at all, styles with a nonce, nothing from other sites, and no
// Referer sent (the key is in the address). Every request checks the link
// again; an unknown, forged, revoked or expired key is the same 404.

func (s *Server) shareRoutes(r chi.Router) {
	r.Route("/s/{key}", func(r chi.Router) {
		r.Use(shareHeaders)
		r.Get("/", s.handleShare)
		r.Post("/", s.handleShareUnlock)
		r.Get("/photo/{id}", s.handleSharePhoto)
		r.Get("/media/{id}/{kind}", s.handleShareMedia)
		r.Get("/download", s.handleShareDownload)
		r.Post("/upload", s.handleShareUpload)
	})
}

func shareHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "private, no-store")
		next.ServeHTTP(w, r)
	})
}

// linkKey signs shared links: an HMAC of secret.key for this one use.
func (s *Server) linkKey() []byte {
	key, err := s.secretKey()
	if err != nil {
		return nil
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte("pocket-photos shared links"))
	return m.Sum(nil)
}

const sharePage = 120

// share opens the link of the request; false when it answered (404, the password form).
func (s *Server) share(w http.ResponseWriter, r *http.Request, page bool) (*native.Share, bool) {
	svc := s.native
	if svc == nil || s.driver() != library.DriverNative {
		shareGone(w)
		return nil, false
	}
	sh, err := svc.OpenShare(r.Context(), chi.URLParam(r, "key"))
	if err != nil {
		if !errors.Is(err, library.ErrNotFound) {
			s.log.Error("shared link", "error", err)
		}
		shareGone(w)
		return nil, false
	}
	if sh.Protected() {
		c, err := r.Cookie(unlockCookie(sh))
		if err != nil || !svc.Unlocked(sh, c.Value) {
			if page {
				s.sharePassword(w, r, sh, "", http.StatusUnauthorized)
			} else {
				http.Error(w, "this link needs its password", http.StatusUnauthorized)
			}
			return nil, false
		}
	}
	return sh, true
}

func unlockCookie(sh *native.Share) string {
	return "pp_link_" + strings.ReplaceAll(sh.ID, "-", "")[:12]
}

func (s *Server) handleShare(w http.ResponseWriter, r *http.Request) {
	sh, ok := s.share(w, r, true)
	if !ok {
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	n = max(n, 1)
	list, total, err := s.native.ShareAssets(r.Context(), sh, (n-1)*sharePage, sharePage)
	if err != nil {
		s.log.Error("shared link", "error", err)
		http.Error(w, "something went wrong", 500)
		return
	}
	s.native.Opened(r.Context(), sh)
	base := shareBase(r)
	v := shareView{Title: sh.Title(), Base: base, Total: total, Download: sh.AllowDownload && total > 0, Upload: sh.AllowUpload && sh.Kind == "album", Expires: sh.Expires.Format("2 January 2006")}
	if added, _ := strconv.Atoi(r.URL.Query().Get("uploaded")); added > 0 {
		v.Notice = strconv.Itoa(added) + " uploaded — processing now."
	} else if r.URL.Query().Get("upload_err") == "1" {
		v.Error = "Could not add those files (only photos and videos up to 256 MB per upload are accepted)."
	} else if r.URL.Query().Get("upload_err") == "limit" {
		v.Error = "Upload limit reached for this link. Try again later."
	}
	for _, a := range list {
		v.Items = append(v.Items, shareItem{ID: a.ID, Video: a.Kind == "video", W: max(a.Width, 1), H: max(a.Height, 1), Duration: duration(a.DurationMS)})
	}
	if n > 1 {
		v.Prev = base + "?page=" + strconv.Itoa(n-1)
	}
	if n*sharePage < total {
		v.Next = base + "?page=" + strconv.Itoa(n+1)
	}
	s.renderShare(w, "grid", v, http.StatusOK)
}

func (s *Server) handleSharePhoto(w http.ResponseWriter, r *http.Request) {
	sh, ok := s.share(w, r, true)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !assetIDRe.MatchString(id) {
		shareGone(w)
		return
	}
	a, prev, next, err := s.native.ShareAsset(r.Context(), sh, id)
	if err != nil {
		if !errors.Is(err, library.ErrNotFound) {
			s.log.Error("shared link", "error", err)
		}
		shareGone(w)
		return
	}
	base := shareBase(r)
	v := shareView{Title: sh.Title(), Base: base, Download: sh.AllowDownload, Photo: &shareItem{ID: a.ID, Video: a.Kind == "video", W: max(a.Width, 1), H: max(a.Height, 1)}}
	if prev != "" {
		v.Prev = base + "/photo/" + prev
	}
	if next != "" {
		v.Next = base + "/photo/" + next
	}
	if sh.ShowMetadata {
		v.Details = shareDetails(a)
	}
	s.renderShare(w, "photo", v, http.StatusOK)
}

func (s *Server) handleShareMedia(w http.ResponseWriter, r *http.Request) {
	sh, ok := s.share(w, r, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	kind := library.MediaKind(chi.URLParam(r, "kind"))
	switch kind {
	case library.MediaThumbnail, library.MediaPreview, library.MediaVideo, library.MediaOriginal:
	default:
		http.NotFound(w, r)
		return
	}
	if !assetIDRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	m, err := s.native.ShareMedia(r.Context(), sh, id, kind)
	if err != nil {
		switch {
		case errors.Is(err, library.ErrNotFound):
			http.NotFound(w, r)
		case errors.Is(err, library.ErrUnavailable):
			http.Error(w, "not ready yet", http.StatusServiceUnavailable)
		default:
			s.log.Error("shared link media", "error", err)
			http.Error(w, "something went wrong", 500)
		}
		return
	}
	defer m.Body.Close()
	if kind == library.MediaOriginal {
		cd := m.Header.Get("Content-Disposition")
		m.Header.Set("Content-Disposition", strings.Replace(cd, "inline", "attachment", 1))
		if cd == "" {
			m.Header.Set("Content-Disposition", "attachment")
		}
	}
	relayMedia(w, r, m)
}

func (s *Server) handleShareDownload(w http.ResponseWriter, r *http.Request) {
	sh, ok := s.share(w, r, false)
	if !ok {
		return
	}
	if !sh.AllowDownload {
		http.NotFound(w, r)
		return
	}
	select {
	case shareZips <- struct{}{}:
		defer func() { <-shareZips }()
	default:
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Other downloads are running; try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	m, err := s.native.ShareDownload(r.Context(), sh)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer m.Body.Close()
	name := strings.Map(func(c rune) rune {
		if c < 32 || strings.ContainsRune(`"\/:*?<>|`, c) {
			return '_'
		}
		return c
	}, sh.Title())
	m.Header.Set("Content-Disposition", `attachment; filename*=UTF-8''`+url.PathEscape(name+".zip"))
	relayMedia(w, r, m)
}

// ---- the password ----

// shareTries limits wrong passwords: per link and address, and per link.
var shareTries = struct {
	sync.Mutex
	m map[string]*tries
}{m: map[string]*tries{}}

type tries struct {
	n     int
	since time.Time
}

const (
	shareTriesWindow  = 15 * time.Minute
	shareTriesPerAddr = 5
	shareTriesPerLink = 30
)

// shareTry takes one password try for these keys (the address's, the link's)
// before the password is checked, so tries sent at once count at once: false
// when one of them has used its tries in this window. ok reports a right
// password, which gives the address its tries back.
func shareTry(keys ...string) (allowed bool, ok func()) {
	shareTries.Lock()
	defer shareTries.Unlock()
	now := time.Now()
	for k, t := range shareTries.m {
		if now.Sub(t.since) > shareTriesWindow {
			delete(shareTries.m, k)
		}
	}
	for i, k := range keys {
		limit := shareTriesPerAddr
		if i > 0 {
			limit = shareTriesPerLink
		}
		if t := shareTries.m[k]; t != nil && t.n >= limit {
			return false, nil
		}
	}
	for _, k := range keys {
		t := shareTries.m[k]
		if t == nil {
			t = &tries{since: now}
			shareTries.m[k] = t
		}
		t.n++
	}
	return true, func() {
		shareTries.Lock()
		defer shareTries.Unlock()
		for _, k := range keys {
			if t := shareTries.m[k]; t != nil && t.n > 0 {
				t.n--
			}
		}
	}
}

// shareZips is how many "Download all" ZIPs are sent at once, over every link.
var shareZips = make(chan struct{}, 2)

// shareUploads caps concurrent guest uploads across all links, and per-link hourly volume.
var shareUploads = make(chan struct{}, 2)

var shareUploadCounts = struct {
	sync.Mutex
	m map[string]*tries
}{m: map[string]*tries{}}

const (
	shareUploadWindow     = time.Hour
	shareUploadMaxPerHour = 200
	shareUploadMaxFiles   = 25
	shareUploadMaxBytes   = 256 << 20
)

func shareUploadAllow(linkID string) bool {
	shareUploadCounts.Lock()
	defer shareUploadCounts.Unlock()
	now := time.Now()
	for k, t := range shareUploadCounts.m {
		if now.Sub(t.since) > shareUploadWindow {
			delete(shareUploadCounts.m, k)
		}
	}
	t := shareUploadCounts.m[linkID]
	if t == nil {
		t = &tries{since: now}
		shareUploadCounts.m[linkID] = t
	}
	if t.n >= shareUploadMaxPerHour {
		return false
	}
	t.n++
	return true
}

func (s *Server) handleShareUpload(w http.ResponseWriter, r *http.Request) {
	sh, ok := s.share(w, r, false)
	if !ok {
		return
	}
	if !sh.AllowUpload || sh.Kind != "album" {
		http.NotFound(w, r)
		return
	}
	select {
	case shareUploads <- struct{}{}:
		defer func() { <-shareUploads }()
	default:
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Other uploads are running; try again shortly.", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, shareUploadMaxBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		http.Redirect(w, r, shareBase(r)+"?upload_err=1", http.StatusSeeOther)
		return
	}
	added, files := 0, 0
	hitLimit := false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
		name := part.FileName()
		if name == "" {
			_ = part.Close()
			continue
		}
		files++
		if files > shareUploadMaxFiles || !shareUploadAllow(sh.ID) {
			_ = part.Close()
			hitLimit = true
			break
		}
		if _, err := s.native.ShareUpload(r.Context(), sh, name, part); err == nil {
			added++
		}
		_ = part.Close()
	}
	switch {
	case added > 0:
		http.Redirect(w, r, shareBase(r)+"?uploaded="+strconv.Itoa(added), http.StatusSeeOther)
	case hitLimit:
		http.Redirect(w, r, shareBase(r)+"?upload_err=limit", http.StatusSeeOther)
	default:
		http.Redirect(w, r, shareBase(r)+"?upload_err=1", http.StatusSeeOther)
	}
}

func (s *Server) handleShareUnlock(w http.ResponseWriter, r *http.Request) {
	svc := s.native
	if svc == nil || s.driver() != library.DriverNative {
		shareGone(w)
		return
	}
	sh, err := svc.OpenShare(r.Context(), chi.URLParam(r, "key"))
	if err != nil {
		shareGone(w)
		return
	}
	if !sh.Protected() {
		http.Redirect(w, r, shareBase(r), http.StatusSeeOther)
		return
	}
	ip := r.RemoteAddr
	if h, _, err := net.SplitHostPort(ip); err == nil {
		ip = h
	}
	keys := []string{sh.ID + "|" + ip, sh.ID}
	allowed, right := shareTry(keys...)
	if !allowed {
		w.Header().Set("Retry-After", "900")
		s.sharePassword(w, r, sh, "Too many wrong passwords. Try again in 15 minutes.", http.StatusTooManyRequests)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil || !svc.CheckPassword(sh, r.PostForm.Get("password")) {
		s.sharePassword(w, r, sh, "That password isn't right.", http.StatusUnauthorized)
		return
	}
	right()
	until := time.Now().Add(24 * time.Hour)
	if sh.Expires.Before(until) {
		until = sh.Expires
	}
	http.SetCookie(w, &http.Cookie{Name: unlockCookie(sh), Value: svc.UnlockToken(sh, until), Path: shareBase(r), Expires: until,
		HttpOnly: true, Secure: s.cfg.SecureCookies || strings.HasPrefix(firstNonEmpty(s.cfg.ShareURL, s.cfg.BaseURL), "https://") || r.TLS != nil,
		SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, shareBase(r), http.StatusSeeOther)
}

func (s *Server) sharePassword(w http.ResponseWriter, r *http.Request, sh *native.Share, msg string, status int) {
	s.renderShare(w, "password", shareView{Title: "Shared photos", Base: shareBase(r), Error: msg}, status)
}

// ---- the pages ----

// shareBase is the link's own address (/s/{key}), without the host.
func shareBase(r *http.Request) string { return "/s/" + chi.URLParam(r, "key") }

func shareGone(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex")
	h.Set("Cache-Control", "private, no-store")
	renderSharePage(w, "gone", shareView{Title: "Link not available"}, http.StatusNotFound)
}

type shareItem struct {
	ID       string
	Video    bool
	W, H     int
	Duration string
}

type shareView struct {
	Title, Base, Expires, Error, Notice, Prev, Next string
	Total                                           int
	Download, Upload                                bool
	Items                                           []shareItem
	Photo                                           *shareItem
	Details                                         []string
	Nonce                                           string
}

func (s *Server) renderShare(w http.ResponseWriter, name string, v shareView, status int) {
	renderSharePage(w, name, v, status)
}

func renderSharePage(w http.ResponseWriter, name string, v shareView, status int) {
	var b [16]byte
	_, _ = rand.Read(b[:])
	v.Nonce = base64.StdEncoding.EncodeToString(b[:])
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'nonce-"+v.Nonce+"'; "+
		"form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_ = shareTmpl.ExecuteTemplate(w, name, v)
}

func duration(ms int64) string {
	if ms <= 0 {
		return ""
	}
	sec := ms / 1000
	return strconv.FormatInt(sec/60, 10) + ":" + strconv.FormatInt(100+sec%60, 10)[1:]
}

func shareDetails(a library.Asset) []string {
	var out []string
	if t := a.TakenAt; t != "" {
		if d, err := time.Parse("2006-01-02T15:04:05", t); err == nil {
			out = append(out, d.Format("2 January 2006, 15:04"))
		}
	}
	if p := a.Place; p != nil {
		var parts []string
		for _, x := range []string{p.City, p.State, p.Country} {
			if x != "" {
				parts = append(parts, x)
			}
		}
		if len(parts) > 0 {
			out = append(out, strings.Join(parts, ", "))
		}
	}
	if c := a.Camera; c != nil && (c.Make != "" || c.Model != "") {
		out = append(out, strings.TrimSpace(c.Make+" "+c.Model))
	}
	if a.Description != "" {
		out = append(out, a.Description)
	}
	return out
}

var shareTmpl = template.Must(template.New("").Parse(`
{{define "head"}}<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow"><meta name="referrer" content="no-referrer"><title>{{.Title}}</title>
<style nonce="{{.Nonce}}">
*{box-sizing:border-box}body{margin:0;font:15px/1.45 system-ui,-apple-system,Segoe UI,Roboto,sans-serif;background:#111;color:#eee}
a{color:#9cf}header{display:flex;gap:12px;align-items:center;justify-content:space-between;padding:14px 16px;position:sticky;top:0;background:#111e;backdrop-filter:blur(6px);z-index:1}
h1{font-size:18px;margin:0;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}small{color:#aaa}
.btn{display:inline-block;padding:7px 12px;border-radius:8px;background:#2a2a2a;color:#eee;text-decoration:none;border:1px solid #3a3a3a;white-space:nowrap}
.grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(150px,1fr));gap:3px;padding:0 3px 16px}
.grid a{position:relative;display:block;aspect-ratio:1;background:#222;overflow:hidden}.grid img{width:100%;height:100%;object-fit:cover;display:block}
.grid span{position:absolute;right:6px;bottom:4px;font-size:12px;text-shadow:0 0 3px #000}
nav{display:flex;justify-content:center;gap:10px;padding:12px}
.photo{display:flex;flex-direction:column;align-items:center;padding:0 8px 16px}.photo img,.photo video{max-width:100%;max-height:calc(100vh - 140px);object-fit:contain;background:#000}
.details{color:#bbb;text-align:center;margin:10px 0 0}.box{max-width:340px;margin:18vh auto;padding:24px;background:#1b1b1b;border-radius:12px}
input{width:100%;padding:9px;border-radius:8px;border:1px solid #444;background:#111;color:#eee;margin:10px 0}button{padding:8px 14px;border-radius:8px;border:0;background:#3b82f6;color:#fff;font:inherit}
.err{color:#f88}.ok{color:#8f8}
.up{display:flex;flex-wrap:wrap;gap:8px;align-items:center;padding:10px 16px;background:#181818;border-bottom:1px solid #2a2a2a}
.up input[type=file]{width:auto;margin:0;padding:5px 8px;flex:1;min-width:180px}
.msg{padding:10px 16px;margin:0;font-size:14px}
</style></head><body>{{end}}

{{define "grid"}}{{template "head" .}}
<header><div><h1>{{.Title}}</h1><small>{{.Total}} {{if eq .Total 1}}item{{else}}items{{end}} · until {{.Expires}}</small></div>
{{if .Download}}<a class="btn" href="{{.Base}}/download">Download all</a>{{end}}</header>
{{if .Notice}}<p class="msg ok">{{.Notice}}</p>{{end}}
{{if .Error}}<p class="msg err">{{.Error}}</p>{{end}}
{{if .Upload}}<form class="up" method="post" action="{{.Base}}/upload" enctype="multipart/form-data"><input type="file" name="files" multiple accept="image/*,video/*" required aria-label="Add photos or videos"><button type="submit">Add photos</button></form>{{end}}
<main class="grid">{{range .Items}}<a href="{{$.Base}}/photo/{{.ID}}"><img src="{{$.Base}}/media/{{.ID}}/thumbnail" loading="lazy" decoding="async" alt="" width="{{.W}}" height="{{.H}}">{{if .Video}}<span>▶ {{.Duration}}</span>{{end}}</a>{{end}}</main>
{{if or .Prev .Next}}<nav>{{if .Prev}}<a class="btn" href="{{.Prev}}">← Previous</a>{{end}}{{if .Next}}<a class="btn" href="{{.Next}}">More →</a>{{end}}</nav>{{end}}
</body></html>{{end}}

{{define "photo"}}{{template "head" .}}
<header><a class="btn" href="{{.Base}}">← All</a><div>{{if .Prev}}<a class="btn" href="{{.Prev}}" rel="prev">‹</a> {{end}}{{if .Next}}<a class="btn" href="{{.Next}}" rel="next">›</a>{{end}}</div>
{{if .Download}}<a class="btn" href="{{.Base}}/media/{{.Photo.ID}}/original">Download</a>{{end}}</header>
<main class="photo">{{with .Photo}}{{if .Video}}<video src="{{$.Base}}/media/{{.ID}}/video" poster="{{$.Base}}/media/{{.ID}}/preview" controls playsinline preload="metadata"></video>{{else}}<img src="{{$.Base}}/media/{{.ID}}/preview" alt="" width="{{.W}}" height="{{.H}}">{{end}}{{end}}
{{if .Details}}<p class="details">{{range $i, $d := .Details}}{{if $i}} · {{end}}{{$d}}{{end}}</p>{{end}}</main>
</body></html>{{end}}

{{define "password"}}{{template "head" .}}
<form class="box" method="post" action="{{.Base}}"><h1>This link has a password</h1>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<input type="password" name="password" autocomplete="current-password" autofocus required maxlength="72" aria-label="Password"><button type="submit">Open</button></form>
</body></html>{{end}}

{{define "gone"}}{{template "head" .}}
<div class="box"><h1>This link doesn't work</h1><p><small>It may have expired or been switched off by the person who shared it.</small></p></div>
</body></html>{{end}}
`))
