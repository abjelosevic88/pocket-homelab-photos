package immichcontract

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Fake is an Immich that answers from the recordings of one release, for tests of the code that
// talks to Immich (bundled setup, scans, imports, records, place names, the proxy). Requests are
// matched by method and path with ids and query values normalised; Handle overrides a route.
type Fake struct {
	Set *Set
	mu  sync.Mutex
	// Requests is every request seen, as "METHOD /path?query" (without /api).
	Requests []string
	Bodies   map[string][]byte // last body per "METHOD /normalised/path"
	handlers map[string]http.HandlerFunc
}

// NewFake answers like the recorded release.
func NewFake(version string) (*Fake, error) {
	s, err := Load(version)
	if err != nil {
		return nil, err
	}
	return &Fake{Set: s, Bodies: map[string][]byte{}, handlers: map[string]http.HandlerFunc{}}, nil
}

// Handle answers "METHOD /path" (ids as {id}) with h instead of the recording.
func (f *Fake) Handle(route string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[route] = h
}

func normalise(pathAndQuery string, withQuery bool) string {
	p, q, _ := strings.Cut(pathAndQuery, "?")
	p = uuidRe.ReplaceAllString(p, "{id}")
	if !withQuery || q == "" {
		return p
	}
	vals, _ := url.ParseQuery(q)
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		v := vals.Get(k)
		if k == "size" || k == "type" || k == "edited" {
			parts = append(parts, k+"="+v) // these pick a different answer
		} else {
			parts = append(parts, k)
		}
	}
	return p + "?" + strings.Join(parts, "&")
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api")
	full := path
	if r.URL.RawQuery != "" {
		full += "?" + r.URL.RawQuery
	}
	body, _ := io.ReadAll(r.Body)
	route := r.Method + " " + normalise(path, false)
	f.mu.Lock()
	f.Requests = append(f.Requests, r.Method+" "+full)
	f.Bodies[route] = body
	h := f.handlers[route]
	f.mu.Unlock()
	if h != nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
		h(w, r)
		return
	}
	rec := f.match(r.Method, full, r.Header.Get("Range") != "")
	if rec == nil {
		http.Error(w, `{"message":"no recording for `+route+`"}`, http.StatusNotImplemented)
		return
	}
	Replay(w, rec)
}

func (f *Fake) match(method, full string, ranged bool) *Recording {
	for _, withQuery := range []bool{true, false} {
		want := normalise(full, withQuery)
		var first *Recording
		for i := range f.Set.Calls {
			rec := &f.Set.Calls[i]
			// refusals (permissions, "again") are only answered through Handle
			if rec.Method != method || rec.Skipped != "" || rec.Status >= 400 || normalise(rec.Path, withQuery) != want {
				continue
			}
			if (rec.Range != "") == ranged {
				return rec
			}
			if first == nil {
				first = rec
			}
		}
		if first != nil {
			return first
		}
	}
	return nil
}

// Replay writes a recorded answer; media comes back as that many placeholder bytes.
func Replay(w http.ResponseWriter, rec *Recording) {
	if rec.ContentType != "" {
		w.Header().Set("Content-Type", rec.ContentType)
	}
	if rec.ContentRange != "" {
		w.Header().Set("Content-Range", rec.ContentRange)
	}
	if rec.AcceptRanges != "" {
		w.Header().Set("Accept-Ranges", rec.AcceptRanges)
	}
	if rec.Location != "" {
		w.Header().Set("Location", rec.Location)
	}
	if rec.MediaLength > 0 {
		n := min(rec.MediaLength, 64<<10)
		w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
		w.WriteHeader(rec.Status)
		_, _ = w.Write(bytes.Repeat([]byte{0xAB}, int(n)))
		return
	}
	w.WriteHeader(rec.Status)
	if len(rec.JSON) > 0 {
		_, _ = w.Write(rec.JSON)
	}
}
