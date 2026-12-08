// Package config loads runtime configuration from environment variables.
//
// Every option has a sensible default so that `docker run` with a single
// volume works out of the box. See docs/configuration.md for the full list.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings.
type Config struct {
	Host    string
	Port    int
	BaseURL string
	// ShareURL is where shared links of the Pocket library are opened
	// (SHARE_URL; default BASE_URL): another address when only /s/ is let in
	// from the internet.
	ShareURL       string
	DataDir        string
	DBPath         string
	LogLevel       string
	LogFormat      string // text | json
	TrustProxy     bool
	MetricsEnabled bool
	Timezone       string // IANA; the box default for people who did not choose one

	AuthMode             string // local | proxy | none
	AuthProxyHeader      string
	AuthProxyEmailHeader string
	SessionTTL           time.Duration
	SecureCookies        bool
	AdminEmail           string
	AdminPassword        string
	AdminName            string

	// Sign in with an OpenID Connect provider. On a box with Pocket Core
	// none of these are needed: the app uses the client Core issued.
	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCName         string
	OIDCAutoCreate   bool

	// Pocket Core: when CORE_URL is set the app registers itself on start,
	// publishes events and accepts the tokens Core hands to paired phones.
	CoreURL             string
	CoreRegistrationKey string
	CoreAppURL          string

	ImmichURL       string
	ImmichPublicURL string
	// The Immich at IMMICH_URL came with Pocket Photos (the sample compose file):
	// the app makes its administrator and gives everyone their own account.
	// "true", "auto" (only a fresh Immich, or one this app set up before) or "" (never).
	ImmichBundled string
	// LibraryDriver is where the library lives (LIBRARY_DRIVER): "immich-bundled",
	// "immich-external" or "native" (the Pocket library, beta). Unset, an
	// install keeps the Immich mode it had: bundled when IMMICH_BUNDLED is set, else
	// an Immich reached with each person's own key (IMMICH_URL or Pocket Core).
	LibraryDriver string
	// LibraryDriverSet: LIBRARY_DRIVER was given. Unset, a fresh install (no
	// people yet, no Immich configured) starts on the Pocket library, and an
	// install keeps the driver it started with; a switch in Settings → Library
	// wins over both (it moved the photos).
	LibraryDriverSet bool
	// ImmichOriginals maps where Immich keeps originals inside its container to
	// where this machine sees them (IMMICH_ORIGINALS=/data=/immich): a move from
	// Immich then reads them from disk (hard-linked on the same disk).
	ImmichOriginals string
	// MoveKeepDays is how long the old library is kept, read-only, after a switch (30).
	MoveKeepDays int

	// The Pocket library (LIBRARY_DRIVER=native, docs/native-library.md).
	LibraryDir       string        // LIBRARY_DIR: originals, pictures, playable videos (default DATA_DIR/library)
	NativeMetaJobs   int           // NATIVE_METADATA_WORKERS (0: from the memory limit)
	NativeThumbJobs  int           // NATIVE_THUMBNAIL_WORKERS
	NativeVideoJobs  int           // NATIVE_VIDEO_WORKERS
	NativeVideoAccel string        // NATIVE_VIDEO_ACCEL: "", qsv or vaapi (needs /dev/dri)
	NativeVideoMax   int           // NATIVE_VIDEO_HEIGHT: playable copies at most this tall (720)
	TrashFor         time.Duration // TRASH_DAYS: how long Recently deleted keeps photos (30)

	// The ML add-on for the Pocket library (docs/ml.md): smart search, faces, text in photos.
	MLURL   string // ML_URL: the add-on's address (default with the "ml" compose profile: http://pocket-photos-ml:3003)
	MLToken string // ML_TOKEN: the add-on's token, when it has one

	// Phone backup, whichever library is behind (docs/phone-backup.md).
	InboxEnabled bool   // INBOX_ENABLED: the WebDAV inbox at /dav (default on)
	WatchDir     string // WATCH_DIR: a folder whose sub-folders (one per person's email) are taken in
	WatchAfter   string // WATCH_AFTER: keep | move (to .imported/) | delete, what happens to a file once it is in
	WatchEvery   time.Duration

	// Clouds people can index (docs/clouds.md). The OAuth clouds need the box owner's own client
	// registration; the redirect URI is BASE_URL/api/v1/clouds/oauth/<kind>/callback.
	GoogleClientID        string
	GoogleClientSecret    string
	MicrosoftClientID     string
	MicrosoftClientSecret string
	MicrosoftTenant       string
	DropboxAppKey         string
	DropboxAppSecret      string
	CloudScanEvery        time.Duration
}

func bundledMode(v string) string {
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return "true"
	case "auto":
		return "auto"
	}
	return ""
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func envBool(key string, def bool) bool {
	switch strings.ToLower(env(key, "")) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

func envInt(key string, def int) int {
	if v := env(key, ""); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := env(key, ""); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// Load reads configuration from the environment.
func Load() (*Config, error) {
	dataDir := env("DATA_DIR", "./data")
	c := &Config{
		Host:           env("HOST", "0.0.0.0"),
		Port:           envInt("PORT", 8080),
		BaseURL:        strings.TrimRight(env("BASE_URL", ""), "/"),
		ShareURL:       strings.TrimRight(env("SHARE_URL", ""), "/"),
		DataDir:        dataDir,
		DBPath:         env("DB_PATH", dataDir+"/pocket-photos.db"),
		LogLevel:       strings.ToLower(env("LOG_LEVEL", "info")),
		LogFormat:      strings.ToLower(env("LOG_FORMAT", "text")),
		TrustProxy:     envBool("TRUST_PROXY", true),
		MetricsEnabled: envBool("METRICS_ENABLED", true),
		Timezone:       env("TZ", "UTC"),

		AuthMode:             strings.ToLower(env("AUTH_MODE", "local")),
		AuthProxyHeader:      env("AUTH_PROXY_HEADER", "Remote-User"),
		AuthProxyEmailHeader: env("AUTH_PROXY_EMAIL_HEADER", "Remote-Email"),
		SessionTTL:           envDuration("SESSION_TTL", 720*time.Hour),
		SecureCookies:        envBool("SECURE_COOKIES", false),
		AdminEmail:           strings.ToLower(env("ADMIN_EMAIL", "")),
		AdminPassword:        env("ADMIN_PASSWORD", ""),
		AdminName:            env("ADMIN_NAME", "Admin"),

		OIDCIssuer:       strings.TrimRight(env("OIDC_ISSUER", ""), "/"),
		OIDCClientID:     env("OIDC_CLIENT_ID", ""),
		OIDCClientSecret: env("OIDC_CLIENT_SECRET", ""),
		OIDCName:         env("OIDC_NAME", "single sign-on"),
		OIDCAutoCreate:   envBool("OIDC_AUTO_CREATE", true),

		CoreURL:             strings.TrimRight(env("CORE_URL", ""), "/"),
		CoreRegistrationKey: env("CORE_REGISTRATION_KEY", ""),
		CoreAppURL:          strings.TrimRight(env("CORE_APP_URL", ""), "/"),

		ImmichURL:       strings.TrimRight(env("IMMICH_URL", ""), "/"),
		ImmichPublicURL: strings.TrimRight(env("IMMICH_PUBLIC_URL", ""), "/"),
		ImmichBundled:   bundledMode(env("IMMICH_BUNDLED", "")),
		LibraryDriver:   strings.ToLower(strings.TrimSpace(env("LIBRARY_DRIVER", ""))),
		ImmichOriginals: env("IMMICH_ORIGINALS", ""),
		MoveKeepDays:    envInt("MOVE_KEEP_DAYS", 30),

		LibraryDir:       env("LIBRARY_DIR", dataDir+"/library"),
		NativeMetaJobs:   envInt("NATIVE_METADATA_WORKERS", 0),
		NativeThumbJobs:  envInt("NATIVE_THUMBNAIL_WORKERS", 0),
		NativeVideoJobs:  envInt("NATIVE_VIDEO_WORKERS", 0),
		NativeVideoAccel: strings.ToLower(env("NATIVE_VIDEO_ACCEL", "")),
		NativeVideoMax:   envInt("NATIVE_VIDEO_HEIGHT", 720),
		TrashFor:         time.Duration(envInt("TRASH_DAYS", 30)) * 24 * time.Hour,
		MLURL:            strings.TrimRight(env("ML_URL", ""), "/"),
		MLToken:          env("ML_TOKEN", ""),

		InboxEnabled: envBool("INBOX_ENABLED", true),
		WatchDir:     env("WATCH_DIR", ""),
		WatchAfter:   strings.ToLower(env("WATCH_AFTER", "move")),
		WatchEvery:   envDuration("WATCH_INTERVAL", time.Minute),

		GoogleClientID:        env("GOOGLE_CLIENT_ID", ""),
		GoogleClientSecret:    env("GOOGLE_CLIENT_SECRET", ""),
		MicrosoftClientID:     env("MICROSOFT_CLIENT_ID", ""),
		MicrosoftClientSecret: env("MICROSOFT_CLIENT_SECRET", ""),
		MicrosoftTenant:       env("MICROSOFT_TENANT", "common"),
		DropboxAppKey:         env("DROPBOX_APP_KEY", ""),
		DropboxAppSecret:      env("DROPBOX_APP_SECRET", ""),
		CloudScanEvery:        envDuration("CLOUD_SCAN_INTERVAL", 6*time.Hour),
	}
	if c.CoreAppURL == "" {
		c.CoreAppURL = c.BaseURL
	}
	switch c.AuthMode {
	case "local", "proxy", "none":
	default:
		return nil, fmt.Errorf("AUTH_MODE must be one of local, proxy, none (got %q)", c.AuthMode)
	}
	c.LibraryDriverSet = c.LibraryDriver != ""
	if c.MLURL == "" && hasProfile(env("COMPOSE_PROFILES", ""), "ml") {
		c.MLURL = "http://pocket-photos-ml:3003"
	}
	if c.LibraryDriver == "" && c.ImmichBundled == "" && c.ImmichURL == "" && hasProfile(env("COMPOSE_PROFILES", ""), "immich") {
		c.ImmichBundled = "auto" // the compose file's Immich runs: it is the library
	}
	switch c.LibraryDriver {
	case "":
		c.LibraryDriver = "immich-external"
		if c.ImmichBundled != "" {
			c.LibraryDriver = "immich-bundled"
		}
	case "immich-bundled":
		if c.ImmichURL == "" {
			c.ImmichURL = "http://immich-server:2283" // the compose file's Immich
		}
		if c.ImmichBundled == "" {
			c.ImmichBundled = "auto" // only a fresh Immich, or one this app set up before
		}
	case "immich-external":
		c.ImmichBundled = ""
	case "native":
		// IMMICH_BUNDLED stays: an Immich add-on installed for a move to it
	default:
		return nil, fmt.Errorf("LIBRARY_DRIVER must be one of immich-bundled, immich-external, native (got %q)", c.LibraryDriver)
	}
	if c.ImmichBundled != "" && c.ImmichURL == "" {
		c.ImmichURL = "http://immich-server:2283" // the compose file's Immich
	}
	switch c.NativeVideoAccel {
	case "", "qsv", "vaapi":
	default:
		return nil, fmt.Errorf("NATIVE_VIDEO_ACCEL must be qsv, vaapi or empty (got %q)", c.NativeVideoAccel)
	}
	switch c.WatchAfter {
	case "keep", "move", "delete":
	default:
		return nil, fmt.Errorf("WATCH_AFTER must be keep, move or delete (got %q)", c.WatchAfter)
	}
	if c.ImmichOriginals != "" && !strings.Contains(c.ImmichOriginals, "=") {
		return nil, fmt.Errorf("IMMICH_ORIGINALS is IMMICH_PREFIX=LOCAL_DIR, e.g. /data=/immich (got %q)", c.ImmichOriginals)
	}
	if c.MoveKeepDays < 1 {
		c.MoveKeepDays = 1
	}
	if c.TrashFor < 24*time.Hour {
		c.TrashFor = 24 * time.Hour
	}
	if c.Port <= 0 || c.Port > 65535 {
		return nil, fmt.Errorf("PORT out of range: %d", c.Port)
	}
	if c.OIDCIssuer != "" && (c.OIDCClientID == "" || c.BaseURL == "") {
		return nil, fmt.Errorf("OIDC_ISSUER needs OIDC_CLIENT_ID and BASE_URL (the callback is BASE_URL/api/v1/auth/oidc/callback)")
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil {
		return nil, fmt.Errorf("TZ %q is not a known time zone", c.Timezone)
	}
	return c, nil
}

// Addr returns host:port.
func (c *Config) Addr() string { return fmt.Sprintf("%s:%d", c.Host, c.Port) }

// hasProfile: is name one of the compose profiles (COMPOSE_PROFILES=a,b)?
func hasProfile(profiles, name string) bool {
	for _, p := range strings.Split(profiles, ",") {
		if strings.TrimSpace(p) == name {
			return true
		}
	}
	return false
}
