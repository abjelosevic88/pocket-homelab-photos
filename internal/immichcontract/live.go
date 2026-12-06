package immichcontract

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var uuidRe = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// Result is one call against a live Immich.
type Result struct {
	Call     Call
	Rec      Recording
	Problems []string
}

// Runner runs the contract against a live, fresh Immich (nobody has signed up yet).
type Runner struct {
	Base string // e.g. http://127.0.0.1:18145 (no /api)
	HTTP *http.Client
	Log  func(format string, args ...any)
	// How long to wait for Immich's job queues (first run downloads machine-learning models).
	JobsTimeout time.Duration
	Vars        map[string]string
}

// defaults: redirects are recorded as Immich sends them, not followed (Pocket's proxy must
// follow them itself, so the contract has to see them).
func (r *Runner) defaults() {
	if r.HTTP == nil {
		r.HTTP = &http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if r.Log == nil {
		r.Log = func(string, ...any) {}
	}
}

func random() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Run sends every call in order and checks each answer. It stops early only when a call
// that later calls depend on can't give what they need.
func (r *Runner) Run(ctx context.Context) []Result {
	r.defaults()
	if r.JobsTimeout == 0 {
		r.JobsTimeout = 20 * time.Minute
	}
	r.Vars = map[string]string{
		"adminPassword": random(), "passwordA": random(), "passwordB": random(),
		"today": time.Now().UTC().Format("2006-01-02"),
	}
	var out []Result
	for _, c := range Calls {
		res := r.one(ctx, c)
		out = append(out, res)
		switch {
		case res.Rec.Skipped != "":
			r.Log("skip %-32s %s", c.Name, res.Rec.Skipped)
		case len(res.Problems) > 0:
			r.Log("FAIL %-32s %s %s → %d: %s", c.Name, c.Method, res.Rec.Path, res.Rec.Status, strings.Join(res.Problems, "; "))
		default:
			r.Log("ok   %-32s %s %s → %d", c.Name, c.Method, res.Rec.Path, res.Rec.Status)
		}
		if c.Wait && len(res.Problems) == 0 {
			if err := r.waitForJobs(ctx); err != nil {
				out[len(out)-1].Problems = append(out[len(out)-1].Problems, err.Error())
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return out
}

var placeholderRe = regexp.MustCompile(`\{([a-zA-Z0-9]+)\}`)

func (r *Runner) missing(c Call) string {
	raw, _ := json.Marshal(c.Body)
	for _, m := range placeholderRe.FindAllStringSubmatch(c.Path+string(raw), -1) {
		if _, ok := r.Vars[m[1]]; !ok {
			return m[1]
		}
	}
	return ""
}

func (r *Runner) one(ctx context.Context, c Call) Result {
	path := Fill(c.Path, r.Vars)
	res := Result{Call: c, Rec: Recording{Name: c.Name, Group: c.Group, Method: c.Method, Path: path, Range: c.Range}}
	if m := r.missing(c); m != "" {
		if c.Optional {
			res.Rec.Skipped = "nothing to call it with yet (" + m + ")"
			return res
		}
		res.Problems = []string{"an earlier call didn't give " + m}
		return res
	}
	var body io.Reader
	contentType := ""
	if c.Upload != nil {
		b, ct, err := multipartUpload(c.Upload)
		if err != nil {
			res.Problems = []string{err.Error()}
			return res
		}
		body, contentType = bytes.NewReader(b), ct
	} else if c.Body != nil {
		b, _ := json.Marshal(fillAny(c.Body, r.Vars))
		body, contentType = bytes.NewReader(b), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, strings.TrimRight(r.Base, "/")+"/api"+path, body)
	if err != nil {
		res.Problems = []string{err.Error()}
		return res
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.Range != "" {
		req.Header.Set("Range", c.Range)
	}
	switch c.Auth {
	case AuthA:
		req.Header.Set("x-api-key", r.Vars["keyA"])
	case AuthB:
		req.Header.Set("x-api-key", r.Vars["keyB"])
	case AuthAdmin:
		req.Header.Set("Authorization", "Bearer "+r.Vars["adminToken"])
	case AuthSessA:
		req.Header.Set("Authorization", "Bearer "+r.Vars["sessionA"])
	case "sessionB":
		req.Header.Set("Authorization", "Bearer "+r.Vars["sessionB"])
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		res.Problems = []string{"Immich unreachable: " + err.Error()}
		return res
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		res.Problems = []string{"reading the answer: " + err.Error()}
		return res
	}
	res.Rec.Status = resp.StatusCode
	res.Rec.ContentType = resp.Header.Get("Content-Type")
	res.Rec.ContentRange = resp.Header.Get("Content-Range")
	res.Rec.AcceptRanges = resp.Header.Get("Accept-Ranges")
	res.Rec.Location = resp.Header.Get("Location")
	if c.Media != "" && resp.StatusCode < 300 {
		res.Rec.MediaLength = int64(len(raw))
	} else if json.Valid(raw) && len(raw) > 0 {
		res.Rec.JSON = raw
	}
	res.Problems = CheckRecording(c, res.Rec, r.Vars)
	if len(res.Problems) == 0 {
		var v any
		_ = json.Unmarshal(raw, &v)
		for name, p := range c.Save {
			got, ok := Get(v, p)
			if s, isString := got.(string); ok && isString && s != "" {
				r.Vars[name] = s
			}
		}
	}
	if c.Optional && len(res.Problems) > 0 && resp.StatusCode >= 400 {
		res.Rec.Skipped = fmt.Sprintf("Immich answered %d", resp.StatusCode)
		res.Problems = nil
	}
	return res
}

// ResolveRedirect is where a Location (often relative, "original?") points from /api+path.
func ResolveRedirect(path, location string) string {
	from, err := url.Parse("/api" + path)
	to, err2 := url.Parse(location)
	if err != nil || err2 != nil || location == "" {
		return ""
	}
	r := from.ResolveReference(to)
	if r.Host != "" {
		return r.String()
	}
	return r.Path
}

// CheckRecording checks one answer (live or recorded) against its call.
func CheckRecording(c Call, rec Recording, vars map[string]string) []string {
	if rec.Skipped != "" {
		return nil
	}
	var problems []string
	ok := false
	for _, s := range c.Status {
		ok = ok || s == rec.Status
	}
	if !ok {
		msg := fmt.Sprintf("status %d, Pocket expects %v", rec.Status, c.Status)
		if len(rec.JSON) > 0 && len(rec.JSON) < 400 {
			msg += ": " + string(rec.JSON)
		}
		return []string{msg}
	}
	if rec.Status >= 300 && rec.Status < 400 {
		if to := ResolveRedirect(rec.Path, rec.Location); !strings.HasPrefix(to, "/api/") {
			return []string{"a redirect that leaves /api/: " + rec.Location}
		}
		return nil // Pocket's proxy follows it (server/immich.go immichRedirect)
	}
	if rec.Status >= 400 {
		return nil // a refusal: the status is the contract
	}
	if c.Media != "" {
		if !strings.HasPrefix(rec.ContentType, c.Media) {
			problems = append(problems, fmt.Sprintf("Content-Type %q, Pocket expects %s…", rec.ContentType, c.Media))
		}
		if rec.MediaLength == 0 {
			problems = append(problems, "empty media")
		}
		if c.Range != "" && !strings.HasPrefix(rec.ContentRange, "bytes ") {
			problems = append(problems, "no Content-Range on a range request")
		}
		return problems
	}
	if len(c.Fields) > 0 {
		if len(rec.JSON) == 0 {
			return []string{"no JSON answer"}
		}
		problems = append(problems, CheckFields(rec.JSON, c.Fields)...)
	}
	for _, x := range c.Excludes {
		if v := vars[x]; v != "" && bytes.Contains(rec.JSON, []byte(v)) {
			problems = append(problems, "the answer shows another person's photo ("+x+")")
		}
	}
	return problems
}

func multipartUpload(u *Upload) ([]byte, string, error) {
	data, err := fs.ReadFile(Media(), u.File)
	if err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, _ := w.CreateFormFile("assetData", u.Name)
	_, _ = part.Write(data)
	_ = w.WriteField("fileCreatedAt", u.Created)
	_ = w.WriteField("fileModifiedAt", u.Created)
	_ = w.Close()
	return buf.Bytes(), w.FormDataContentType(), nil
}

// waitForJobs waits until Immich's job queues have nothing active or waiting (twice in a row).
func (r *Runner) waitForJobs(ctx context.Context) error {
	deadline := time.Now().Add(r.JobsTimeout)
	idle := 0
	time.Sleep(3 * time.Second)
	for time.Now().Before(deadline) {
		busy, err := r.busyJobs(ctx)
		if err != nil {
			return err
		}
		if busy == 0 {
			idle++
			if idle >= 2 {
				return nil
			}
		} else {
			idle = 0
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return errors.New("Immich's jobs didn't finish in time")
}

func (r *Runner) busyJobs(ctx context.Context) (float64, error) {
	for _, p := range []string{"/api/jobs", "/api/queues"} {
		req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(r.Base, "/")+p, nil)
		req.Header.Set("Authorization", "Bearer "+r.Vars["adminToken"])
		resp, err := r.HTTP.Do(req)
		if err != nil {
			return 0, err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			continue
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return 0, err
		}
		return sumKeys(v, map[string]bool{"active": true, "waiting": true, "delayed": true, "paused": false}), nil
	}
	return 0, errors.New("can't read Immich's job queues")
}

func sumKeys(v any, keys map[string]bool) float64 {
	var n float64
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if f, ok := x.(float64); ok && keys[k] {
				n += f
			} else {
				n += sumKeys(x, keys)
			}
		}
	case []any:
		for _, x := range t {
			n += sumKeys(x, keys)
		}
	}
	return n
}

// State is what a run leaves for later checks: the placeholders (keys of the two people, the
// administrator's password for Pocket's own live tests) and answers to compare after an upgrade.
type State struct {
	Vars   map[string]string          `json:"vars"`
	Before map[string]json.RawMessage `json:"before"`
}

// compareAfterUpgrade are answers that must be exactly the same before and after an upgrade.
var compareAfterUpgrade = []string{"asset-statistics", "album-statistics"}

// State keeps what Recheck needs after a run: the placeholders, and the answers to compare
// as they are at the end of the run (the library as an upgrade will find it).
func (r *Runner) State(ctx context.Context) State {
	st := State{Vars: r.Vars, Before: map[string]json.RawMessage{}}
	for _, c := range Calls {
		for _, n := range compareAfterUpgrade {
			if c.Name == n {
				if res := r.one(ctx, c); len(res.Problems) == 0 && len(res.Rec.JSON) > 0 {
					st.Before[n] = res.Rec.JSON
				}
			}
		}
	}
	return st
}

// Recheck runs every call that only reads, against a library Run filled before an upgrade,
// and compares the counts: what was there must still be there, with every field Pocket reads.
func (r *Runner) Recheck(ctx context.Context, st State) []Result {
	r.defaults()
	r.Vars = st.Vars
	var out []Result
	for _, c := range Calls {
		readOnly := c.Method == "GET" || (c.Method == "POST" && (strings.HasPrefix(c.Path, "/search/") || c.Path == "/download/info"))
		if !readOnly || c.Transient || (c.Auth != AuthA && c.Auth != AuthB && c.Auth != AuthNone) {
			continue
		}
		res := r.one(ctx, c)
		if before, ok := st.Before[c.Name]; ok && len(res.Problems) == 0 && !jsonEqual(before, res.Rec.JSON) {
			res.Problems = append(res.Problems, "changed by the upgrade: before "+string(before)+", after "+string(res.Rec.JSON))
		}
		out = append(out, res)
		if len(res.Problems) > 0 {
			r.Log("FAIL %-32s %s", c.Name, strings.Join(res.Problems, "; "))
		} else if res.Rec.Skipped == "" {
			r.Log("ok   %-32s %s %s → %d", c.Name, c.Method, res.Rec.Path, res.Rec.Status)
		}
	}
	return out
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return bytes.Equal(ja, jb)
}
