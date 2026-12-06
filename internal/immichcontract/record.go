package immichcontract

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Recorded is the Immich release the recordings in testdata come from.
const Recorded = "3.4.2"

//go:embed testdata
var testdata embed.FS

// Media are the files the contract uploads.
func Media() fs.FS {
	sub, _ := fs.Sub(testdata, "testdata/media")
	return sub
}

// Recording is one call's answer as Immich gave it.
type Recording struct {
	Name         string          `json:"name"`
	Group        string          `json:"group"`
	Method       string          `json:"method"`
	Path         string          `json:"path"` // without /api, with real ids
	Range        string          `json:"range,omitempty"`
	Status       int             `json:"status"`
	ContentType  string          `json:"content_type,omitempty"`
	ContentRange string          `json:"content_range,omitempty"`
	AcceptRanges string          `json:"accept_ranges,omitempty"`
	Location     string          `json:"location,omitempty"`
	JSON         json.RawMessage `json:"json,omitempty"`
	MediaLength  int64           `json:"media_length,omitempty"`
	Skipped      string          `json:"skipped,omitempty"`
}

// Set is the recordings of one Immich release.
type Set struct {
	Version string            `json:"version"`
	IDs     map[string]string `json:"ids"` // placeholder → value (secrets left out)
	Calls   []Recording       `json:"-"`
	byName  map[string]*Recording
}

// Load reads the recordings of a release from testdata.
func Load(version string) (*Set, error) {
	dir := "testdata/" + version
	raw, err := testdata.ReadFile(dir + "/ids.json")
	if err != nil {
		return nil, fmt.Errorf("no recordings for Immich %s: %w", version, err)
	}
	s := &Set{byName: map[string]*Recording{}}
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, err
	}
	for _, c := range Calls {
		b, err := testdata.ReadFile(dir + "/calls/" + c.Name + ".json")
		if err != nil {
			return nil, fmt.Errorf("Immich %s: no recording of %s", version, c.Name)
		}
		var r Recording
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", c.Name, err)
		}
		s.Calls = append(s.Calls, r)
	}
	for i := range s.Calls {
		s.byName[s.Calls[i].Name] = &s.Calls[i]
	}
	return s, nil
}

// Get is the recording of one call.
func (s *Set) Get(name string) *Recording { return s.byName[name] }

// Versions are the releases with recordings, oldest first.
func Versions() []string {
	entries, _ := testdata.ReadDir("testdata")
	var out []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != "media" {
			out = append(out, e.Name())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

var secretKeys = map[string]bool{"accessToken": true, "secret": true, "password": true}

// redact drops sessions and keys from an answer before it is written down.
func redact(raw []byte) json.RawMessage {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw
	}
	var walk func(any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case map[string]any:
			for k, x := range t {
				if secretKeys[k] {
					if _, isString := x.(string); isString {
						t[k] = "<redacted>"
						continue
					}
				}
				t[k] = walk(x)
			}
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		}
		return v
	}
	out, _ := json.MarshalIndent(walk(v), "", "  ")
	return out
}

// Write saves results as the recordings of a release under dir (…/testdata/<version>).
func Write(dir, version string, results []Result, vars map[string]string) error {
	if err := os.MkdirAll(filepath.Join(dir, "calls"), 0o755); err != nil {
		return err
	}
	ids := map[string]string{}
	for k, v := range vars {
		if isID(v) || k == "bucket" || k == "today" {
			ids[k] = v
		}
	}
	b, _ := json.MarshalIndent(Set{Version: version, IDs: ids}, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "ids.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	for _, r := range results {
		rec := r.Rec
		if len(rec.JSON) > 0 {
			rec.JSON = redact(rec.JSON)
		}
		b, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "calls", r.Call.Name+".json"), append(b, '\n'), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func isID(v string) bool { return uuidRe.MatchString(v) && len(v) == 36 }

// Fill puts placeholder values into a path or body string.
func Fill(s string, vars map[string]string) string {
	if !strings.Contains(s, "{") {
		return s
	}
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

func fillAny(v any, vars map[string]string) any {
	switch t := v.(type) {
	case string:
		return Fill(t, vars)
	case []string:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = Fill(x, vars)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = fillAny(x, vars)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = fillAny(x, vars)
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = Fill(x, vars)
		}
		return out
	}
	return v
}
