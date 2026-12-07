package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/config"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// A move doesn't start when the disk can't hold the library: the plan says so and
// the start is refused, before anything is copied.
func TestMoveRefusesWhenDiskIsShort(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerImmichVersion(w, r) {
			return
		}
		switch r.URL.Path {
		case "/api/users/me":
			writeJSON(w, 200, map[string]any{"id": "u1", "email": "ana@example.com", "quotaUsageInBytes": int64(40) << 30})
		case "/api/assets/statistics":
			writeJSON(w, 200, map[string]int{"images": 9000, "videos": 300, "total": 9300})
		default:
			writeJSON(w, 404, map[string]string{"message": "not here"})
		}
	}))
	defer up.Close()
	s := testServer(t, up.URL)
	s.cfg.LibraryDir = t.TempDir()
	ctx := context.Background()
	ana := &store.User{Email: "ana@example.com", Name: "Ana", Role: "admin"}
	if err := s.store.CreateUser(ctx, ana); err != nil {
		t.Fatal(err)
	}
	tok, _ := s.store.CreateSession(ctx, ana.ID, time.Hour)
	ck := &http.Cookie{Name: sessionCookie, Value: tok}
	if w := request(s, "PUT", "/api/v1/connection", map[string]string{"api_key": "k"}, ck); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	free := int64(10) << 30
	s.diskFree = func(string, int64) int64 { return free }

	w := request(s, "POST", "/api/v1/library/move/plan", map[string]any{"to": library.DriverNative}, ck)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":false`) || !strings.Contains(w.Body.String(), "not enough free disk") {
		t.Fatalf("plan with 10 GB free for 40 GB: %d %s", w.Code, w.Body)
	}
	if w := request(s, "POST", "/api/v1/library/move", map[string]any{"to": library.DriverNative}, ck); w.Code != 409 || !strings.Contains(w.Body.String(), "not enough free disk") {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	if m, _ := s.store.LastMove(ctx); m != nil {
		t.Fatalf("a refused move was recorded: %+v", m)
	}

	free = int64(100) << 30
	w = request(s, "POST", "/api/v1/library/move/plan", map[string]any{"to": library.DriverNative}, ck)
	if !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("plan with room: %s", w.Body)
	}
	if member := account(t, s, "ben@example.com"); request(s, "POST", "/api/v1/library/move/plan", map[string]any{"to": library.DriverNative}, member).Code != 403 {
		t.Fatal("a member planned a move")
	}
}

// Installs in use before the driver choice keep their Immich even when the new
// compose file no longer points at one; a fresh install starts on the Pocket library.
func TestDriverOfInstallsWithoutAnImmich(t *testing.T) {
	for _, c := range []struct {
		name  string
		users bool
		want  string
	}{{"fresh", false, library.DriverNative}, {"in use", true, library.DriverImmichBundled}} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			st, err := store.Open(filepath.Join(dir, "t.db"), log)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if c.users {
				if err := st.CreateUser(context.Background(), &store.User{Email: "a@b.c", Name: "a", Role: "admin"}); err != nil {
					t.Fatal(err)
				}
			}
			cfg := &config.Config{DataDir: dir, AuthMode: "local", SessionTTL: time.Hour, LibraryDriver: library.DriverImmichExternal,
				LibraryDir: filepath.Join(dir, "library"), Timezone: "UTC", TrashFor: time.Hour, WatchAfter: "move", WatchEvery: time.Hour}
			s := New(cfg, st, log, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := s.Bootstrap(ctx); err != nil {
				t.Fatal(err)
			}
			if s.driver() != c.want {
				t.Fatalf("driver %s, want %s", s.driver(), c.want)
			}
			if got := st.KV(ctx, store.KVLibraryFirstDriver); got != c.want {
				t.Fatalf("first driver remembered as %q", got)
			}
		})
	}
}
