package config

import (
	"strings"
	"testing"
)

// Existing installs keep the Immich they use: no LIBRARY_DRIVER means the mode
// IMMICH_BUNDLED already picked.
func TestLibraryDriverDefaults(t *testing.T) {
	cases := []struct {
		name, driver, bundled, url string
		want, wantBundled, err     string
	}{
		{"existing external install", "", "", "", "immich-external", "", ""},
		{"existing bundled install", "", "true", "http://immich-server:2283", "immich-bundled", "true", ""},
		{"existing bundled auto", "", "auto", "http://immich-server:2283", "immich-bundled", "auto", ""},
		{"bundled asked for", "immich-bundled", "", "http://immich-server:2283", "immich-bundled", "auto", ""},
		{"external wins over a leftover IMMICH_BUNDLED", "Immich-External", "true", "http://immich:2283", "immich-external", "", ""},
		{"the Pocket library", "native", "true", "http://immich:2283", "native", "", ""},
		{"unknown driver", "photoprism", "", "", "", "", "must be one of"},
		{"bundled needs an address", "immich-bundled", "", "", "", "", "needs IMMICH_URL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("LIBRARY_DRIVER", c.driver)
			t.Setenv("IMMICH_BUNDLED", c.bundled)
			t.Setenv("IMMICH_URL", c.url)
			t.Setenv("TZ", "UTC")
			cfg, err := Load()
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err %v, want %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.LibraryDriver != c.want || cfg.ImmichBundled != c.wantBundled {
				t.Fatalf("driver %q bundled %q, want %q %q", cfg.LibraryDriver, cfg.ImmichBundled, c.want, c.wantBundled)
			}
		})
	}
}
