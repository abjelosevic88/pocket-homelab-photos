package immichcontract

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every recorded Immich release still answers with every field Pocket reads.
func TestRecordingsKeepTheContract(t *testing.T) {
	versions := Versions()
	if len(versions) == 0 {
		t.Fatal("no recordings in testdata")
	}
	for _, v := range versions {
		set, err := Load(v)
		if err != nil {
			t.Fatal(err)
		}
		groups := map[string]int{}
		for _, c := range Calls {
			rec := set.Get(c.Name)
			if rec == nil {
				t.Errorf("%s: %s not recorded", v, c.Name)
				continue
			}
			if rec.Method != c.Method || Fill(c.Path, set.IDs) != rec.Path {
				t.Errorf("%s: %s was recorded as %s %s; record again (scripts/immich-live/run.sh record)", v, c.Name, rec.Method, rec.Path)
			}
			if rec.Skipped != "" {
				if !c.Optional {
					t.Errorf("%s: %s skipped: %s", v, c.Name, rec.Skipped)
				}
				continue
			}
			for _, p := range CheckRecording(c, *rec, set.IDs) {
				t.Errorf("%s %s: %s", v, c.Name, p)
			}
			groups[c.Group]++
		}
		for _, g := range Groups {
			if groups[g] == 0 {
				t.Errorf("%s: route group %q has no recorded call", v, g)
			}
		}
	}
}

func TestCallNamesAreUniqueAndGroupsKnown(t *testing.T) {
	known := map[string]bool{}
	for _, g := range Groups {
		known[g] = true
	}
	seen := map[string]bool{}
	for _, c := range Calls {
		if seen[c.Name] {
			t.Errorf("two calls named %s", c.Name)
		}
		seen[c.Name] = true
		if !known[c.Group] && !strings.HasPrefix(c.Group, "outside:") {
			t.Errorf("%s: unknown group %s", c.Name, c.Group)
		}
		if len(c.Status) == 0 {
			t.Errorf("%s: no status", c.Name)
		}
	}
}

func TestCheckFields(t *testing.T) {
	body := []byte(`{"a":"x","n":null,"list":[{"id":"1"},{"id":2}],"empty":[],"o":{"k":true}}`)
	cases := map[string]int{
		"a:string":           0,
		"n:string|null":      0,
		"n:string":           1,
		"missing:string":     1,
		"missing?:string":    0,
		"list[].id:string":   1, // the second id is a number
		"list[].id:any":      0,
		"empty[].id:string":  1, // nothing to check
		"o.k:bool":           0,
		"o:object":           0,
		":object":            0,
		"list:array":         0,
		"a.b:string":         1,
		"o.missing?:boolean": 0,
	}
	for rule, want := range cases {
		if got := CheckFields(body, []string{rule}); len(got) != want {
			t.Errorf("%s: %d problems %v, want %d", rule, len(got), got, want)
		}
	}
}

// TestLive runs the contract against a fresh Immich: IMMICH_CONTRACT_URL=http://127.0.0.1:18145
// (scripts/immich-live/run.sh starts one). IMMICH_CONTRACT_RECORD=<dir> writes the answers as
// recordings; IMMICH_CONTRACT_STATE=<file> keeps what TestLiveRecheck and Pocket's own live
// tests need. With IMMICH_CONTRACT_RECHECK=1 it only re-reads a library a run filled earlier
// (after an upgrade).
func TestLive(t *testing.T) {
	base := os.Getenv("IMMICH_CONTRACT_URL")
	if base == "" {
		t.Skip("IMMICH_CONTRACT_URL not set (scripts/immich-live/run.sh)")
	}
	r := &Runner{Base: base, Log: t.Logf}
	statePath := os.Getenv("IMMICH_CONTRACT_STATE")
	var results []Result
	if os.Getenv("IMMICH_CONTRACT_RECHECK") == "1" {
		raw, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		var st State
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		results = r.Recheck(context.Background(), st)
	} else {
		results = r.Run(context.Background())
		if statePath != "" {
			b, _ := json.MarshalIndent(r.State(context.Background()), "", "  ")
			if err := os.WriteFile(statePath, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	failed := 0
	for _, res := range results {
		for _, p := range res.Problems {
			failed++
			t.Errorf("%s %s %s: %s", res.Call.Name, res.Call.Method, res.Rec.Path, p)
		}
	}
	if dir := os.Getenv("IMMICH_CONTRACT_RECORD"); dir != "" && failed == 0 {
		version := os.Getenv("IMMICH_CONTRACT_VERSION")
		if version == "" {
			t.Fatal("IMMICH_CONTRACT_VERSION not set")
		}
		if err := Write(filepath.Join(dir, version), version, results, r.Vars); err != nil {
			t.Fatal(err)
		}
		t.Logf("recorded %d calls in %s", len(results), filepath.Join(dir, version))
	}
}
