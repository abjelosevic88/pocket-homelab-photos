package server

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// Where the Pocket library can live: the disks mounted into Pocket Photos.

// libraryPlace is a folder on one of the disks Photos can write to.
type libraryPlace struct {
	Dir       string `json:"dir"`        // the library's folder there
	Mount     string `json:"mount"`      // the disk, as Photos sees it
	FreeBytes int64  `json:"free_bytes"` // free on that disk
	HardLinks bool   `json:"hard_links"` // Immich's originals can be hard-linked there (no extra space)
	Current   bool   `json:"current"`    // where the library is set to live now
}

// mountsFile is read for the disks (tests replace it).
var mountsFile = "/proc/self/mountinfo"

// systemMounts are never a library (tests change it: their folders are in /tmp).
var systemMounts = []string{"/proc", "/sys", "/dev", "/etc", "/usr", "/run", "/var/run", "/tmp", "/lib", "/bin", "/sbin", "/opt", "/root"}

// skipMount: system paths and files mounted into the container, never a library.
func skipMount(mp string) bool {
	if mp == "/" {
		return true
	}
	for _, p := range systemMounts {
		if mp == p || strings.HasPrefix(mp, p+"/") {
			return true
		}
	}
	return false
}

// writableMounts lists the mount points that are folders Photos may write in.
func writableMounts() []string {
	f, err := os.Open(mountsFile)
	if err != nil {
		return nil
	}
	defer f.Close()
	seen := map[string]bool{}
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// id parent major:minor root mountpoint options …
		fs := strings.Fields(sc.Text())
		if len(fs) < 6 {
			continue
		}
		mp := strings.ReplaceAll(fs[4], `\040`, " ")
		ro := false
		for _, o := range strings.Split(fs[5], ",") {
			ro = ro || o == "ro"
		}
		if ro || skipMount(mp) || seen[mp] {
			continue
		}
		if st, err := os.Stat(mp); err != nil || !st.IsDir() {
			continue
		}
		seen[mp] = true
		out = append(out, mp)
	}
	return out
}

// mountOf is the deepest of mounts that holds dir ("" when none).
func mountOf(dir string, mounts []string) string {
	best := ""
	for _, m := range mounts {
		if (dir == m || strings.HasPrefix(dir, strings.TrimSuffix(m, "/")+"/")) && len(m) > len(best) {
			best = m
		}
	}
	return best
}

// libraryPlaces offers a folder on every writable disk, the current one first.
func (s *Server) libraryPlaces() []libraryPlace {
	mounts := writableMounts()
	cur := s.cfg.LibraryDir
	var out []libraryPlace
	add := func(dir, mount string) {
		for _, p := range out {
			if p.Dir == dir {
				return
			}
		}
		out = append(out, libraryPlace{Dir: dir, Mount: mount, FreeBytes: s.freeSpace(mount, 0), HardLinks: s.canHardLink(dir), Current: dir == cur})
	}
	add(cur, firstNonEmpty(mountOf(cur, mounts), filepath.Dir(cur)))
	for _, m := range mounts {
		if mountOf(cur, mounts) == m {
			continue
		}
		dir := filepath.Join(m, "pocket-library")
		if probeWritable(m) {
			add(dir, m)
		}
	}
	sort.SliceStable(out[1:], func(i, j int) bool { return out[1+i].Mount < out[1+j].Mount })
	return out
}

// probeWritable: can Photos make a folder there?
func probeWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".pocket-photos-probe-*")
	if err != nil {
		return false
	}
	f.Close()
	_ = os.Remove(f.Name())
	return true
}

// immichFolders are Immich's own, in its upload location: never the Pocket library.
var immichFolders = map[string]bool{"library": true, "upload": true, "thumbs": true, "encoded-video": true, "profile": true, "backups": true}

// checkLibraryDir: one of the places offered, or a new or empty folder of your own
// on one of those disks (not the disk's top, not inside Immich's own folders).
func (s *Server) checkLibraryDir(dir string) error {
	for _, p := range s.libraryPlaces() {
		if p.Dir == dir {
			return nil
		}
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("%s: give the whole path, starting with /", dir)
	}
	mounts := writableMounts()
	m := mountOf(dir, mounts)
	if m == "" || skipMount(dir) {
		return fmt.Errorf("%s isn't on a disk Pocket Photos can write to (%s)", dir, strings.Join(mounts, ", "))
	}
	if dir == m {
		return fmt.Errorf("%s is the top of the disk: choose a folder inside it, such as %s", dir, filepath.Join(m, "pocket-library"))
	}
	if s.cfg.ImmichOriginals != "" {
		_, od, _ := strings.Cut(s.cfg.ImmichOriginals, "=")
		if rel, err := filepath.Rel(od, dir); err == nil && !strings.HasPrefix(rel, "..") {
			if first := strings.Split(rel, string(filepath.Separator))[0]; immichFolders[first] || rel == "." {
				return fmt.Errorf("%s is Immich's own folder: choose another, such as %s", dir, filepath.Join(od, "pocket-library"))
			}
		}
	}
	if es, err := os.ReadDir(dir); err == nil && len(es) > 0 {
		return fmt.Errorf("%s isn't empty: choose a new or empty folder", dir)
	}
	return nil
}

// nativeHasPhotos: the Pocket library holds something already (its folder can't change then).
func (s *Server) nativeHasPhotos(ctx context.Context) bool {
	var n int
	_ = s.store.Read.QueryRowContext(ctx, `SELECT COUNT(1) FROM native_assets`).Scan(&n)
	return n > 0
}

// chooseLibraryDir checks a folder asked for against the places offered and, when the
// Pocket library is still empty, moves it there (kept in library:dir).
func (s *Server) chooseLibraryDir(ctx context.Context, dir string) error {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" || dir == "." || dir == s.cfg.LibraryDir {
		return nil
	}
	if err := s.checkLibraryDir(dir); err != nil {
		return err
	}
	if s.nativeHasPhotos(ctx) {
		return fmt.Errorf("the Pocket library already holds photos in %s: it stays there", s.cfg.LibraryDir)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("the folder %s can't be made: %w", dir, err)
	}
	if err := s.store.SetKV(ctx, store.KVLibraryDir, dir); err != nil {
		return err
	}
	s.log.Info("library: the Pocket library's folder", "dir", dir, "was", s.cfg.LibraryDir)
	s.cfg.LibraryDir = dir
	s.moves.mu.Lock()
	defer s.moves.mu.Unlock()
	if s.native != nil {
		s.closeNative()
		return s.openNative(s.bg)
	}
	return nil
}
