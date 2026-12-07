package native

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// Sidecars are the small files phones send along with a photo: an iPhone's
// .aae (the edits made in Photos: put it back next to the original and the
// iPhone shows the edited photo again) and .xmp (metadata, edits from a
// desktop app). They are kept next to their original, under the original's
// name with the sidecar's extension (IMG_0001.HEIC → IMG_0001.AAE), so the
// folder reads like the phone's own export. Like originals they are never
// changed once written: a new version is a new file and the old one goes
// (after the open backup holds). They are in the backup manifest.

// MaxSidecar is the largest sidecar taken in (they are a few kilobytes).
const MaxSidecar = 16 << 20

var sidecarExts = map[string]bool{".aae": true, ".xmp": true}

// IsSidecar says whether a file name is a sidecar's the library keeps.
func IsSidecar(name string) bool { return sidecarExts[strings.ToLower(path.Ext(name))] }

var _ library.SidecarKeeper = (*Lib)(nil)

// AddSidecar keeps a sidecar with a photo of the person's own.
func (l *Lib) AddSidecar(ctx context.Context, assetID, name string, body io.Reader) (*library.Sidecar, error) {
	a, err := l.own(ctx, assetID)
	if err != nil {
		return nil, err
	}
	return l.s.addSidecar(ctx, a, name, body)
}

// OpenSidecar reads a sidecar of a photo the person may see.
func (l *Lib) OpenSidecar(ctx context.Context, assetID, name string) (io.ReadCloser, int64, error) {
	a, err := l.asset(ctx, assetID)
	if err != nil {
		return nil, 0, err
	}
	var rel string
	var size int64
	if err := l.s.r.QueryRowContext(ctx, `SELECT path, size FROM native_sidecars WHERE asset_id=? AND name=?`, a.ID, safeName(name)).Scan(&rel, &size); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 0, library.ErrNotFound
		}
		return nil, 0, err
	}
	f, err := os.Open(l.s.abs(rel))
	if err != nil {
		return nil, 0, fmt.Errorf("read the sidecar: %w", err)
	}
	return f, size, nil
}

// Sidecars are the names of the sidecars kept with a photo.
func (l *Lib) Sidecars(ctx context.Context, assetID string) ([]library.Sidecar, error) {
	a, err := l.asset(ctx, assetID)
	if err != nil {
		return nil, err
	}
	rows, err := l.s.r.QueryContext(ctx, `SELECT name, size, checksum FROM native_sidecars WHERE asset_id=? ORDER BY name`, a.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []library.Sidecar
	for rows.Next() {
		sc := library.Sidecar{AssetID: a.ID}
		if err := rows.Scan(&sc.Name, &sc.Size, &sc.SHA1); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Service) addSidecar(ctx context.Context, a *row, name string, body io.Reader) (*library.Sidecar, error) {
	name = safeName(name)
	if !IsSidecar(name) {
		return nil, library.Errorf(library.ErrInvalid, "only .aae and .xmp sidecars are kept: "+name)
	}
	tmp, err := os.CreateTemp(filepath.Join(s.dir, ".incoming"), "sc-*.part")
	if err != nil {
		return nil, fmt.Errorf("write the sidecar: %w", err)
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName) // placed: a hard link to it stays; not placed: nothing stays
	}()
	h := sha1.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(ctxReader{ctx, body}, MaxSidecar+1))
	switch {
	case err != nil:
		return nil, library.Errorf(library.ErrInvalid, "the sidecar was cut off before the end: nothing was kept")
	case n > MaxSidecar:
		return nil, library.Errorf(library.ErrInvalid, "the sidecar is larger than 16 MB")
	}
	if err := tmp.Sync(); err != nil {
		return nil, fmt.Errorf("write the sidecar: %w", err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	out := &library.Sidecar{AssetID: a.ID, Name: name, Size: n, SHA1: sum}

	s.ingest.Lock()
	defer s.ingest.Unlock()
	var oldPath, oldSum string
	if err := s.w.QueryRowContext(ctx, `SELECT path, checksum FROM native_sidecars WHERE asset_id=? AND name=?`, a.ID, name).Scan(&oldPath, &oldSum); err == nil && oldSum == sum {
		out.Same = true
		return out, nil
	}
	dirRel := path.Dir(a.Path)
	rel, err := s.place(tmpName, dirRel, sidecarFile(a.Path, a.Name, name))
	if err != nil {
		return nil, err
	}
	wctx := context.WithoutCancel(ctx)
	if err := s.syncDirs(dirRel, false); err != nil {
		_ = os.Remove(s.abs(rel))
		return nil, fmt.Errorf("keep the sidecar: %w", err)
	}
	var replaced string
	var hold bool
	err = store.Durably(wctx, s.w, func(c *sql.Conn) error {
		replaced, hold = "", false
		var p string
		if err := c.QueryRowContext(wctx, `SELECT path FROM native_sidecars WHERE asset_id=? AND name=?`, a.ID, name).Scan(&p); err == nil {
			replaced = p
		}
		h, err := held(wctx, c, s.stamp())
		if err != nil {
			return err
		}
		hold = h
		if _, err := c.ExecContext(wctx, `INSERT INTO native_sidecars(asset_id, name, owner_id, path, size, checksum, added_at) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(asset_id, name) DO UPDATE SET path=excluded.path, size=excluded.size, checksum=excluded.checksum, added_at=excluded.added_at`,
			a.ID, name, a.Owner, rel, n, sum, s.stamp()); err != nil {
			return err
		}
		if replaced != "" && hold {
			_, err = c.ExecContext(wctx, `INSERT OR IGNORE INTO native_deferred_deletes(path, queued_at) VALUES(?,?)`, replaced, s.stamp())
		}
		return err
	})
	if err != nil {
		_ = os.Remove(s.abs(rel))
		if strings.Contains(err.Error(), "FOREIGN KEY") {
			return nil, library.ErrNotFound // the photo was deleted for good meanwhile
		}
		return nil, err
	}
	if replaced != "" && !hold {
		s.remove(replaced)
	}
	return out, nil
}

// sidecarFile is a sidecar's file name next to its original: the original's
// name on disk with the sidecar's extension (IMG_0001+1.HEIC, IMG_0001.AAE →
// IMG_0001+1.AAE), or with the sidecar's whole tail when it names the
// original in full (IMG_0001.HEIC.xmp).
func sidecarFile(origPath, origName, name string) string {
	base := path.Base(origPath)
	if origName != "" && len(name) > len(origName)+1 && strings.EqualFold(name[:len(origName)], origName) && name[len(origName)] == '.' {
		return base + name[len(origName):]
	}
	return strings.TrimSuffix(base, path.Ext(base)) + path.Ext(name)
}
