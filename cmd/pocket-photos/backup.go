package main

import (
	"archive/tar"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/config"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
	_ "modernc.org/sqlite"
)

// A backup of Pocket Photos is one point in time (docs/backups.md):
//
//	pocket-photos backup-begin   a tar on stdout: manifest.json, catalog.db (a consistent
//	                             SQLite snapshot: catalog, ID map, settings), secret.key.
//	                             On the Pocket library it opens a hold first: nothing the
//	                             snapshot refers to is removed from disk until backup-end
//	                             (or the hold runs out), so the originals copied after it
//	                             (LIBRARY_DIR/originals and derived) match the snapshot.
//	                             -originals puts them in the tar too (one self-contained
//	                             file) and releases the hold at the end.
//	pocket-photos backup-end     releases the hold; deletions that waited happen now.
//	pocket-photos restore        puts a backup back on an empty install and checks every original.
//	pocket-photos restore-verify checks a restored library against its catalog (SHA-1 of every original).

// bundleManifest is manifest.json.
type bundleManifest struct {
	Format      string                 `json:"format"` // pocket-photos-backup/1
	App         string                 `json:"app_version"`
	Driver      string                 `json:"driver"`
	Created     time.Time              `json:"created"`
	Hold        string                 `json:"hold,omitempty"`
	HoldExpires *time.Time             `json:"hold_expires,omitempty"`
	LibraryDir  string                 `json:"library_dir,omitempty"`
	Originals   bool                   `json:"originals_included"`
	Assets      int                    `json:"assets"`
	Sidecars    int                    `json:"sidecars,omitempty"` // .aae/.xmp kept next to their originals (in entries too)
	Bytes       int64                  `json:"bytes"`
	Note        string                 `json:"note,omitempty"`
	Entries     []native.ManifestEntry `json:"entries"`
}

const holdReason = "backup"

func runBackupBegin(args []string) {
	fs := flag.NewFlagSet("backup-begin", flag.ExitOnError)
	out := fs.String("o", "-", "where the tar goes (- = stdout)")
	ttl := fs.Duration("hold", 12*time.Hour, "keep deletions back at most this long (backup-end releases sooner)")
	reason := fs.String("reason", holdReason, "names the hold (backup-end -reason releases it)")
	withOriginals := fs.Bool("originals", false, "put the originals in the tar too, and release the hold at the end")
	_ = fs.Parse(args)
	cfg, log, st := mustLoad()
	defer st.Close()
	ctx := context.Background()

	var w io.Writer = os.Stdout
	if *out != "-" {
		f, err := os.Create(*out)
		if err != nil {
			fail("backup-begin", err)
		}
		defer f.Close()
		w = f
	}
	driver := st.LibraryDriver(ctx, cfg.LibraryDriver, cfg.LibraryDriverSet)
	m := bundleManifest{Format: "pocket-photos-backup/1", App: version, Driver: driver, Created: time.Now().UTC(), Originals: *withOriginals}
	var svc *native.Service
	// the Pocket library is in the backup when it is the library, and also while
	// it is a move's target or the old library kept after a switch
	if driver == library.DriverNative || hasNative(st) {
		var err error
		svc, err = native.OpenCatalog(native.Options{Dir: cfg.LibraryDir, W: st.DB, R: st.Read, Log: log})
		if err != nil {
			fail("backup-begin", err)
		}
		h, err := svc.BeginHold(ctx, *reason, *ttl)
		if err != nil {
			fail("backup-begin: hold", err)
		}
		m.Hold, m.HoldExpires, m.LibraryDir = h.ID, &h.Expires, svc.Dir()
		fmt.Fprintf(os.Stderr, "hold %s until %s\n", h.ID, h.Expires.Format(time.RFC3339))
	}
	if driver != library.DriverNative {
		m.Note = "the photos are in Immich (" + driver + "): this is Pocket Photos' own part (catalog, ID map, secret.key); back up Immich's database and media as a matched pair"
		if svc != nil {
			m.Note += "; the Pocket library kept next to it (a move) is in this backup too"
		}
	}
	release := func() {
		if svc != nil && m.Hold != "" {
			if _, err := svc.EndHold(context.Background(), m.Hold, ""); err != nil {
				log.Warn("release the backup hold", "error", err)
			}
		}
	}

	snap := filepath.Join(cfg.DataDir, "backups", fmt.Sprintf(".snapshot-%d.db", time.Now().UnixNano()))
	if err := st.Backup(ctx, snap); err != nil {
		release()
		fail("backup-begin: snapshot", err)
	}
	defer os.Remove(snap)
	entries, err := manifestOf(ctx, snap)
	if err != nil {
		release()
		fail("backup-begin: manifest", err)
	}
	m.Entries = entries
	for _, e := range entries {
		m.Bytes += e.Size
		if e.Sidecar {
			m.Sidecars++
		} else {
			m.Assets++
		}
	}

	tw := tar.NewWriter(w)
	mj, _ := json.MarshalIndent(m, "", " ")
	err = addBytes(tw, "manifest.json", mj, 0o600)
	if err == nil {
		err = addFile(tw, "catalog.db", snap, 0o600)
	}
	if err == nil {
		key := filepath.Join(cfg.DataDir, "secret.key")
		if _, e := os.Stat(key); e == nil {
			err = addFile(tw, "secret.key", key, 0o600)
		}
	}
	if err == nil && *withOriginals && svc != nil {
		for _, e := range entries {
			if err = addFile(tw, "library/"+e.Path, filepath.Join(svc.Dir(), filepath.FromSlash(e.Path)), 0o640); err != nil {
				err = fmt.Errorf("%s: %w", e.Path, err)
				break
			}
		}
	}
	if err == nil {
		err = tw.Close()
	}
	if *withOriginals {
		release()
	}
	if err != nil {
		release()
		fail("backup-begin", err)
	}
	fmt.Fprintf(os.Stderr, "%d originals, %d sidecars, %d bytes, driver %s\n", m.Assets, m.Sidecars, m.Bytes, m.Driver)
}

func runBackupEnd(args []string) {
	fs := flag.NewFlagSet("backup-end", flag.ExitOnError)
	id := fs.String("hold", "", "the hold to release (default: every hold named -reason)")
	reason := fs.String("reason", holdReason, "release the holds with this name")
	_ = fs.Parse(args)
	cfg, log, st := mustLoad()
	defer st.Close()
	if st.LibraryDriver(context.Background(), cfg.LibraryDriver, cfg.LibraryDriverSet) != library.DriverNative && !hasNative(st) {
		fmt.Fprintln(os.Stderr, "no holds: the library is in Immich")
		return
	}
	svc, err := native.OpenCatalog(native.Options{Dir: cfg.LibraryDir, W: st.DB, R: st.Read, Log: log})
	if err != nil {
		fail("backup-end", err)
	}
	n, err := svc.EndHold(context.Background(), *id, *reason)
	if err != nil {
		fail("backup-end", err)
	}
	fmt.Fprintf(os.Stderr, "released %d hold(s)\n", n)
}

func manifestOf(ctx context.Context, catalog string) ([]native.ManifestEntry, error) {
	db, err := sql.Open("sqlite", "file:"+catalog+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_master WHERE name='native_assets'`).Scan(&n); err != nil || n == 0 {
		return nil, err // an older catalog: no Pocket library in it
	}
	return native.Manifest(ctx, db)
}

func addBytes(tw *tar.Writer, name string, b []byte, mode int64) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(b)), ModTime: time.Now(), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := tw.Write(b)
	return err
}

func addFile(tw *tar.Writer, name, file string, mode int64) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: st.Size(), ModTime: st.ModTime(), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, st.Size())
	return err
}

// runRestore puts a backup back: catalog.db as the database, secret.key, and
// the originals (from the tar, or from a folder restored by other means) into
// LIBRARY_DIR, then checks every original against the catalog. Pictures and
// playable videos are made again by the app when it starts.
func runRestore(args []string) {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	from := fs.String("from", "", "the backup: a tar from backup-begin, or a folder with manifest.json, catalog.db, secret.key")
	originals := fs.String("originals", "", "a folder holding the restored originals (LIBRARY_DIR as it was backed up), when they aren't in the tar")
	force := fs.Bool("force", false, "replace an existing database")
	_ = fs.Parse(args)
	cfg, err := config.Load()
	if err != nil {
		fail("config", err)
	}
	if *from == "" {
		fail("restore", errors.New("-from is needed"))
	}
	if _, err := os.Stat(cfg.DBPath); err == nil && !*force {
		fail("restore", fmt.Errorf("%s exists: this isn't an empty install (use -force to replace it)", cfg.DBPath))
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		fail("restore", err)
	}
	st, err := os.Stat(*from)
	if err != nil {
		fail("restore", err)
	}
	var m bundleManifest
	if st.IsDir() {
		b, err := os.ReadFile(filepath.Join(*from, "manifest.json"))
		if err == nil {
			err = json.Unmarshal(b, &m)
		}
		if err != nil {
			fail("restore: manifest.json", err)
		}
		must(copyFile(filepath.Join(*from, "catalog.db"), cfg.DBPath, 0o600))
		if _, err := os.Stat(filepath.Join(*from, "secret.key")); err == nil {
			must(copyFile(filepath.Join(*from, "secret.key"), filepath.Join(cfg.DataDir, "secret.key"), 0o600))
		}
		if _, err := os.Stat(filepath.Join(*from, "library")); err == nil && *originals == "" {
			*originals = filepath.Join(*from, "library")
		}
	} else {
		f, err := os.Open(*from)
		if err != nil {
			fail("restore", err)
		}
		tr := tar.NewReader(f)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				fail("restore: read the backup", err)
			}
			name := path.Clean(h.Name)
			switch {
			case name == "manifest.json":
				b, _ := io.ReadAll(io.LimitReader(tr, 1<<30))
				if err := json.Unmarshal(b, &m); err != nil {
					fail("restore: manifest.json", err)
				}
			case name == "catalog.db":
				must(writeFrom(tr, cfg.DBPath, 0o600))
			case name == "secret.key":
				must(writeFrom(tr, filepath.Join(cfg.DataDir, "secret.key"), 0o600))
			case strings.HasPrefix(name, "library/") && !strings.Contains(name, ".."):
				must(writeFrom(tr, filepath.Join(cfg.LibraryDir, filepath.FromSlash(strings.TrimPrefix(name, "library/"))), 0o640))
			}
		}
		f.Close()
	}
	for _, x := range []string{"-wal", "-shm"} {
		_ = os.Remove(cfg.DBPath + x)
	}
	if m.Format == "" {
		fail("restore", errors.New("the backup has no manifest.json"))
	}
	if *originals != "" {
		abs, _ := filepath.Abs(*originals)
		lib, _ := filepath.Abs(cfg.LibraryDir)
		if abs != lib {
			for _, e := range m.Entries {
				must(copyFile(filepath.Join(abs, filepath.FromSlash(e.Path)), filepath.Join(lib, filepath.FromSlash(e.Path)), 0o640))
			}
		}
	}
	fmt.Fprintf(os.Stderr, "restored the catalog of %s (driver %s, %d originals)\n", m.Created.Format(time.RFC3339), m.Driver, len(m.Entries))
	if m.Driver != library.DriverNative && len(m.Entries) == 0 {
		return
	}
	verify(cfg.DBPath, cfg.LibraryDir)
}

func runRestoreVerify(args []string) {
	fs := flag.NewFlagSet("restore-verify", flag.ExitOnError)
	catalog := fs.String("catalog", "", "the catalog (default: DB_PATH)")
	lib := fs.String("library", "", "the library folder (default: LIBRARY_DIR)")
	_ = fs.Parse(args)
	cfg, err := config.Load()
	if err != nil {
		fail("config", err)
	}
	if *catalog == "" {
		*catalog = cfg.DBPath
	}
	if *lib == "" {
		*lib = cfg.LibraryDir
	}
	verify(*catalog, *lib)
}

// verify checks every original the catalog lists: there, the same size, the same SHA-1.
func verify(catalog, lib string) {
	entries, err := manifestOf(context.Background(), catalog)
	if err != nil {
		fail("restore-verify", err)
	}
	start := time.Now()
	problems, err := native.Verify(context.Background(), lib, entries, nil)
	if err != nil {
		fail("restore-verify", err)
	}
	var bytes int64
	sidecars := 0
	for _, e := range entries {
		bytes += e.Size
		if e.Sidecar {
			sidecars++
		}
	}
	out := map[string]any{"originals": len(entries) - sidecars, "sidecars": sidecars, "bytes": bytes, "matching": len(entries) - len(problems), "problems": problems, "seconds": int(time.Since(start).Seconds())}
	b, _ := json.MarshalIndent(out, "", " ")
	fmt.Println(string(b))
	if len(problems) > 0 {
		os.Exit(1)
	}
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeFrom(in, dst, mode)
}

func writeFrom(r io.Reader, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	tmp := dst + ".restore-part"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	f.Close()
	return os.Rename(tmp, dst)
}

func must(err error) {
	if err != nil {
		fail("restore", err)
	}
}

func fail(what string, err error) {
	fmt.Fprintf(os.Stderr, "%s: %v\n", what, err)
	os.Exit(1)
}

// hasNative says whether the Pocket library holds anything (it may while the
// install uses Immich: a move's target, or the old library after a switch).
func hasNative(st *store.Store) bool {
	var n int
	_ = st.DB.QueryRow(`SELECT COUNT(1) FROM native_assets`).Scan(&n)
	return n > 0
}
