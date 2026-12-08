package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// fileLib serves its photos as local files (as the Pocket library does), or,
// with relay set, passes the browser's validators on to a library behind it
// (as the Immich driver does) and answers 304 itself when they match.
type fileLib struct {
	memLib
	written time.Time
	relay   bool
	seen    http.Header
}

func (f *fileLib) Media(_ context.Context, id string, kind library.MediaKind, o library.MediaOptions) (*library.Media, error) {
	data, ok := f.photos[id]
	if !ok {
		return nil, library.ErrNotFound
	}
	f.seen = o.Headers.Clone()
	h := http.Header{"Content-Type": {"image/webp"}}
	if f.relay {
		h.Set("ETag", `W/"upstream"`)
		if o.Headers.Get("If-None-Match") == `W/"upstream"` {
			return &library.Media{Status: 304, Header: h, Body: io.NopCloser(bytes.NewReader(nil))}, nil
		}
		return &library.Media{Status: 200, Header: h, Body: io.NopCloser(bytes.NewReader([]byte(data)))}, nil
	}
	r := bytes.NewReader([]byte(string(kind) + ":" + data))
	return &library.Media{Status: 200, Header: h, Body: io.NopCloser(r), Content: r, ModTime: f.written}, nil
}

func conditional(s *Server, path, tag string, ck *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.AddCookie(ck)
	if tag != "" {
		r.Header.Set("If-None-Match", tag)
	}
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	return w
}

// A picture already seen comes back as a 304 with no body, but only to someone
// who may still see the photo; a new picture of it has a new tag.
func TestMediaRevalidatesAfterAccessCheck(t *testing.T) {
	s := testServer(t, "")
	ana, bo := account(t, s, "ana@example.com"), account(t, s, "bo@example.com")
	anaID, _ := s.store.GetUserByEmail(context.Background(), "ana@example.com")
	photo := "11111111-2222-4333-8444-555555555555"
	lib := &fileLib{written: time.Unix(1_700_000_000, 0)}
	s.openLibrary = func(_ context.Context, u *store.User) (library.Library, error) {
		l := &fileLib{memLib: memLib{owner: u.ID, photos: map[string]string{}}, written: lib.written}
		if u.ID == anaID.ID {
			l.photos[photo] = "ana's photo"
		}
		return l, nil
	}
	path := "/api/v1/photos/assets/" + photo + "/thumbnail?size=thumbnail&c=abc"
	first := conditional(s, path, "", ana)
	tag := first.Header().Get("ETag")
	if first.Code != 200 || tag == "" || first.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("first: %d tag=%q cache=%q", first.Code, tag, first.Header().Get("Cache-Control"))
	}
	if w := conditional(s, path, tag, ana); w.Code != 304 || w.Body.Len() != 0 {
		t.Fatalf("seen before: %d %q", w.Code, w.Body)
	}
	// the tag alone opens nothing: someone who may not see the photo gets no 304
	if w := conditional(s, path, tag, bo); w.Code != 404 {
		t.Fatalf("bo with ana's tag: %d", w.Code)
	}
	lib.written = lib.written.Add(time.Second) // the picture was made again (an edit)
	if w := conditional(s, path, tag, ana); w.Code != 200 || w.Header().Get("ETag") == tag {
		t.Fatalf("new picture: %d tag=%q", w.Code, w.Header().Get("ETag"))
	}
	// a failure is never kept
	if w := conditional(s, "/api/v1/photos/assets/22222222-2222-4333-8444-555555555555/thumbnail", "", ana); w.Code != 404 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing photo: %d %q", w.Code, w.Header().Get("Cache-Control"))
	}
}

// A library behind Pocket (Immich) gets the browser's validators and its 304
// reaches the browser.
func TestMediaRelaysUpstreamRevalidation(t *testing.T) {
	s := testServer(t, "")
	ana := account(t, s, "ana@example.com")
	photo := "11111111-2222-4333-8444-555555555555"
	var last *fileLib
	s.openLibrary = func(_ context.Context, u *store.User) (library.Library, error) {
		last = &fileLib{memLib: memLib{owner: u.ID, photos: map[string]string{photo: "x"}}, relay: true}
		return last, nil
	}
	path := "/api/v1/photos/assets/" + photo + "/thumbnail"
	if w := conditional(s, path, "", ana); w.Code != 200 || w.Header().Get("ETag") != `W/"upstream"` || w.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("first: %d %v", w.Code, w.Header())
	}
	w := conditional(s, path, `W/"upstream"`, ana)
	if w.Code != 304 || w.Body.Len() != 0 || last.seen.Get("If-None-Match") != `W/"upstream"` {
		t.Fatalf("revalidated: %d %q seen=%v", w.Code, w.Body, last.seen)
	}
}
