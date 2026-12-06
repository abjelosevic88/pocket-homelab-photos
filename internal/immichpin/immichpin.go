// Package immichpin is the Immich release Pocket Photos is tested with: the exact images the
// bundled Immich runs (by digest, so an upstream re-tag changes nothing) and the range of Immich
// versions an Immich you already run has been tested with. pin.json is the one place both live;
// docker-compose.yml, the live tests (scripts/immich-live) and the updater gate read it.
package immichpin

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

//go:embed pin.json
var raw []byte

// Pin is pin.json.
type Pin struct {
	Version                 string `json:"version"`
	Server                  string `json:"server"`
	MachineLearning         string `json:"machine_learning"`
	MachineLearningOpenVINO string `json:"machine_learning_openvino"`
	Database                string `json:"database"`
	Redis                   string `json:"redis"`
	TestedExternal          struct {
		Min string `json:"min"`
		Max string `json:"max"`
	} `json:"tested_external"`
}

// Current is the pin this build was made with.
var Current = func() Pin {
	var p Pin
	if err := json.Unmarshal(raw, &p); err != nil {
		panic("immichpin: pin.json: " + err.Error())
	}
	return p
}()

// Raw is pin.json as embedded (for tests that compare it with the compose files).
func Raw() []byte { return raw }

// Version is an Immich release number (major.minor.patch, prerelease ignored for ordering
// except that a prerelease sorts before its release).
type Version struct {
	Major, Minor, Patch int
	Pre                 string
}

// Parse reads "v3.4.2", "3.4.2" or "3.4.2-rc.1".
func Parse(s string) (Version, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	core, pre, _ := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Version{}, fmt.Errorf("not an Immich version: %q", s)
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return Version{}, fmt.Errorf("not an Immich version: %q", s)
		}
		n[i] = v
	}
	return Version{n[0], n[1], n[2], pre}, nil
}

// MustParse is Parse for constants.
func MustParse(s string) Version {
	v, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

func (v Version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		s += "-" + v.Pre
	}
	return s
}

// Compare is -1, 0 or 1.
func (v Version) Compare(o Version) int {
	for _, d := range [][2]int{{v.Major, o.Major}, {v.Minor, o.Minor}, {v.Patch, o.Patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case v.Pre == o.Pre:
		return 0
	case v.Pre == "":
		return 1
	case o.Pre == "":
		return -1
	case v.Pre < o.Pre:
		return -1
	}
	return 1
}

// Tested reports whether an Immich you already run at version v is inside the range this
// Pocket Photos was tested with. Untested versions still work as far as anyone knows; the
// app says so in a banner and doesn't block.
func Tested(v Version) bool {
	lo, hi := MustParse(Current.TestedExternal.Min), MustParse(Current.TestedExternal.Max)
	return v.Compare(lo) >= 0 && v.Compare(hi) <= 0
}

// CheckPin refuses to run Immich older than the version its database already has: Immich
// migrates the database forward on start and can't go back, so an older server on a newer
// database breaks the library. installed is "" for a library Immich has never opened.
func CheckPin(pin, installed string) error {
	if strings.TrimSpace(installed) == "" {
		return nil
	}
	p, err := Parse(pin)
	if err != nil {
		return err
	}
	have, err := Parse(installed)
	if err != nil {
		return err
	}
	if p.Compare(have) < 0 {
		return fmt.Errorf("Immich %s is pinned, but this library has already been opened by Immich %s; Immich can't move its database back to an older version. Pin %s or newer, or restore a backup taken with %s (docs/immich-rollback.md)", p, have, have, p)
	}
	return nil
}

// Digest is the digest part of an image reference "repo:tag@sha256:…".
func Digest(image string) string {
	_, d, _ := strings.Cut(image, "@")
	return d
}

// Tag is the tag part of "repo:tag@digest".
func Tag(image string) string {
	ref, _, _ := strings.Cut(image, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[i+1:]
	}
	return ""
}
