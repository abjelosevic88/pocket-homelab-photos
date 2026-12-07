package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// The disks offered for the Pocket library are the writable folders mounted into
// Photos (not system paths, not read-only ones), and the choice sticks.
func TestLibraryPlaces(t *testing.T) {
	s := testServer(t, "")
	data, big, ro := t.TempDir(), t.TempDir(), t.TempDir()
	s.cfg.LibraryDir = filepath.Join(data, "library")
	mi := filepath.Join(t.TempDir(), "mountinfo")
	lines := fmt.Sprintf("1 0 0:1 / / rw - overlay overlay rw\n2 1 0:2 / /proc rw - proc proc rw\n3 1 8:1 / %s rw - ext4 /dev/a rw\n4 1 8:2 / %s rw,relatime - ext4 /dev/b rw\n5 1 8:1 / %s ro - ext4 /dev/a ro\n6 1 8:1 / /usr/share/zoneinfo ro - ext4 /dev/a ro\n", data, big, ro)
	if err := os.WriteFile(mi, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	old, oldSys := mountsFile, systemMounts
	mountsFile, systemMounts = mi, []string{"/proc", "/usr"}
	defer func() { mountsFile, systemMounts = old, oldSys }()
	s.diskFree = func(dir string, _ int64) int64 {
		if dir == big {
			return 500 << 30
		}
		return 90 << 30
	}
	got := s.libraryPlaces()
	if len(got) != 2 || got[0].Dir != s.cfg.LibraryDir || !got[0].Current || got[1].Dir != filepath.Join(big, "pocket-library") || got[1].FreeBytes != 500<<30 {
		t.Fatalf("places: %+v", got)
	}
	ctx := context.Background()
	if err := s.chooseLibraryDir(ctx, "/etc/pocket-library"); err == nil {
		t.Fatal("a folder that isn't offered was taken")
	}
	for _, bad := range []string{big, "relative/dir", "/nowhere/library"} {
		if err := s.chooseLibraryDir(ctx, bad); err == nil {
			t.Fatalf("%s was taken", bad)
		}
	}
	full := filepath.Join(big, "full")
	_ = os.MkdirAll(full, 0o750)
	_ = os.WriteFile(filepath.Join(full, "x"), nil, 0o600)
	if err := s.chooseLibraryDir(ctx, full); err == nil {
		t.Fatal("a folder with files in it was taken")
	}
	s.cfg.ImmichOriginals = "/data=" + big
	if err := s.chooseLibraryDir(ctx, filepath.Join(big, "upload", "x")); err == nil {
		t.Fatal("Immich's own folder was taken")
	}
	own := filepath.Join(big, "photos", "family")
	if err := s.checkLibraryDir(own); err != nil {
		t.Fatalf("a new folder of one's own: %v", err)
	}
	s.cfg.ImmichOriginals = ""
	if err := s.chooseLibraryDir(ctx, got[1].Dir); err != nil {
		t.Fatal(err)
	}
	if s.cfg.LibraryDir != got[1].Dir || s.store.KV(ctx, store.KVLibraryDir) != got[1].Dir {
		t.Fatalf("the choice didn't stick: %s", s.cfg.LibraryDir)
	}
	u := &store.User{Email: "a@example.com", Name: "a", Role: "admin"}
	if err := s.store.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB.Exec(`INSERT INTO native_assets(id, owner_id, checksum, path, name, kind, size, sort_at, added_at)
		VALUES('x', ?, 'aa', 'a.jpg', 'a.jpg', 'image', 1, '2024-01-01', '2024-01-01')`, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.chooseLibraryDir(ctx, filepath.Join(data, "library")); err == nil {
		t.Fatal("a library holding photos was moved to another folder")
	}
}
