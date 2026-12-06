package server

// Which Immich a person's library is on, and whether this Pocket Photos was tested with it.
// An Immich you already run may be any version: Pocket Photos asks it (GET /server/version)
// when it connects and the UI shows a banner for a version outside the tested range
// (internal/immichpin/pin.json). Nothing is blocked; most releases keep working, and the
// banner says where to look if something doesn't.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/immichpin"
)

const immichVersionTTL = 10 * time.Minute

type versionSeen struct {
	v  immichpin.Version
	at time.Time
}

var immichVersions = struct {
	sync.Mutex
	m map[string]versionSeen
}{m: map[string]versionSeen{}}

// immichVersion is the version of the Immich behind a connection (cached per address).
func (s *Server) immichVersion(ctx context.Context, c *connection) (immichpin.Version, error) {
	immichVersions.Lock()
	seen, ok := immichVersions.m[c.Base]
	immichVersions.Unlock()
	if ok && time.Since(seen.at) < immichVersionTTL {
		return seen.v, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := s.upstream(ctx, c, http.MethodGet, "/server/version", nil, http.Header{"Accept": {"application/json"}})
	if err != nil {
		return immichpin.Version{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return immichpin.Version{}, errors.New("Immich didn't say its version (" + res.Status + ")")
	}
	v, err := parseImmichVersion(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return immichpin.Version{}, err
	}
	immichVersions.Lock()
	immichVersions.m[c.Base] = versionSeen{v, time.Now()}
	immichVersions.Unlock()
	return v, nil
}

// parseImmichVersion reads GET /server/version. Only major, minor and patch must be there;
// "prerelease" has been null, and may be text, a list ("rc", 0) or a number in other releases.
func parseImmichVersion(r io.Reader) (immichpin.Version, error) {
	var out struct {
		Major      *int `json:"major"`
		Minor      *int `json:"minor"`
		Patch      *int `json:"patch"`
		Prerelease any  `json:"prerelease"`
	}
	if err := json.NewDecoder(r).Decode(&out); err != nil || out.Major == nil || out.Minor == nil || out.Patch == nil {
		return immichpin.Version{}, errors.New("Immich's version answer could not be read")
	}
	v := immichpin.Version{Major: *out.Major, Minor: *out.Minor, Patch: *out.Patch}
	switch p := out.Prerelease.(type) {
	case string:
		v.Pre = p
	case float64:
		v.Pre = strconv.FormatFloat(p, 'f', -1, 64)
	case []any:
		parts := make([]string, 0, len(p))
		for _, x := range p {
			parts = append(parts, strings.TrimSpace(fmt.Sprint(x)))
		}
		v.Pre = strings.Join(parts, ".")
	}
	return v, nil
}

// immichCompat is what the UI needs for the banner; nil when the version can't be read.
type immichCompat struct {
	Version   string `json:"version"`
	Tested    bool   `json:"tested"`
	TestedMin string `json:"tested_min"`
	TestedMax string `json:"tested_max"`
}

func (s *Server) immichCompat(ctx context.Context, c *connection) *immichCompat {
	v, err := s.immichVersion(ctx, c)
	if err != nil {
		s.log.Debug("immich version", "err", err)
		return nil
	}
	out := &immichCompat{Version: v.String(), Tested: immichpin.Tested(v),
		TestedMin: immichpin.Current.TestedExternal.Min, TestedMax: immichpin.Current.TestedExternal.Max}
	if !out.Tested {
		s.log.Info("immich version outside the tested range", "version", out.Version, "tested", out.TestedMin+"–"+out.TestedMax, "via", c.Via)
	}
	return out
}

// immichTested is the published range, for /auth/status and the docs.
func immichTested() map[string]string {
	return map[string]string{
		"tested_min": immichpin.Current.TestedExternal.Min,
		"tested_max": immichpin.Current.TestedExternal.Max,
		"bundled":    immichpin.Current.Version,
	}
}
