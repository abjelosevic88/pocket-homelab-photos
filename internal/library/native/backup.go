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
	"path/filepath"
	"time"
)

// A backup of the Pocket library is a single point in time: the catalog
// (a snapshot of the SQLite database), secret.key, the ID map and the
// originals it refers to. Originals are never changed once written, so the
// only thing that could make a backup taken while the app runs disagree with
// its snapshot is a file being removed (trash emptied for good, a photo deleted
// for good) between the snapshot and the copy of the files. While a hold is
// open those removals wait in native_deferred_deletes; they happen when the
// last hold is released or runs out.

// Hold is an open backup hold.
type Hold struct {
	ID      string    `json:"id"`
	Reason  string    `json:"reason"`
	Expires time.Time `json:"expires"`
}

// BeginHold opens a hold for at most ttl.
func (s *Service) BeginHold(ctx context.Context, reason string, ttl time.Duration) (*Hold, error) {
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	h := &Hold{ID: NewID(), Reason: reason, Expires: s.now().Add(ttl).UTC()}
	_, err := s.w.ExecContext(ctx, `INSERT INTO native_holds(id, reason, created_at, expires_at) VALUES(?,?,?,?)`,
		h.ID, reason, s.stamp(), h.Expires.Format(time.RFC3339Nano))
	return h, err
}

// EndHold releases a hold ("" releases every hold with that reason) and does the deletions that waited for it.
func (s *Service) EndHold(ctx context.Context, id, reason string) (int, error) {
	var res sql.Result
	var err error
	if id != "" {
		res, err = s.w.ExecContext(ctx, `DELETE FROM native_holds WHERE id=?`, id)
	} else {
		res, err = s.w.ExecContext(ctx, `DELETE FROM native_holds WHERE reason=?`, reason)
	}
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), s.FlushDeferred(ctx)
}

// Holds are the open holds.
func (s *Service) Holds(ctx context.Context) ([]Hold, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT id, reason, expires_at FROM native_holds WHERE expires_at > ? ORDER BY expires_at`, s.stamp())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hold
	for rows.Next() {
		var h Hold
		var exp string
		if err := rows.Scan(&h.ID, &h.Reason, &exp); err != nil {
			return nil, err
		}
		h.Expires, _ = time.Parse(time.RFC3339Nano, exp)
		out = append(out, h)
	}
	return out, rows.Err()
}

// immediate runs fn in a write transaction that holds the database's write
// lock from its first statement (BEGIN IMMEDIATE), so whether a hold is open
// and what is deleted are decided together, across processes too.
func (s *Service) immediate(ctx context.Context, fn func(c *sql.Conn) error) error {
	c, err := s.w.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	if err := fn(c); err != nil {
		_, _ = c.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		return err
	}
	_, err = c.ExecContext(ctx, `COMMIT`)
	return err
}

func held(ctx context.Context, c *sql.Conn, now string) (bool, error) {
	var n int
	err := c.QueryRowContext(ctx, `SELECT COUNT(1) FROM native_holds WHERE expires_at > ?`, now).Scan(&n)
	return n > 0, err
}

// purge removes assets for good: their rows (albums, faces, edits, jobs and
// published IDs go with them), their Live Photo or motion video, and their
// files: at once, or after the open backup holds. Their vectors leave the
// smart-search index and their faces the owners' face sets in memory.
func (s *Service) purge(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	var files, gone []string
	var count int
	owners := map[int64]bool{}
	err := s.immediate(ctx, func(c *sql.Conn) error {
		files, gone, count = nil, nil, 0
		clear(owners)
		hold, err := held(ctx, c, s.stamp())
		if err != nil {
			return err
		}
		all := map[string]bool{}
		for _, id := range ids {
			all[id] = true
			var vid sql.NullString
			_ = c.QueryRowContext(ctx, `SELECT live_video_id FROM native_assets WHERE id=?`, id).Scan(&vid)
			if vid.Valid {
				all[vid.String] = true // its video goes with it
			}
		}
		for id := range all {
			var p, enc string
			var owner int64
			err := c.QueryRowContext(ctx, `SELECT path, encoded, owner_id FROM native_assets WHERE id=?`, id).Scan(&p, &enc, &owner)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if !filepath.IsAbs(p) { // never delete read-in-place external library originals
				files = append(files, p)
			}
			files = append(files, thumbPath(owner, id, "thumbnail"), thumbPath(owner, id, "preview"), thumbPath(owner, id, "fullsize"))
			files = append(files, editedPaths(owner, id)...)
			files = append(files, sharedVideoPath(owner, id))
			if enc != "" {
				files = append(files, enc)
			}
			// its sidecars go with it (their rows by the foreign key)
			sc, err := sidecarPaths(ctx, c, id)
			if err != nil {
				return err
			}
			files = append(files, sc...)
			if _, err := c.ExecContext(ctx, `UPDATE native_assets SET live_video_id=NULL WHERE live_video_id=?`, id); err != nil {
				return err
			}
			if _, err := c.ExecContext(ctx, `DELETE FROM native_assets WHERE id=?`, id); err != nil {
				return err
			}
			gone = append(gone, id)
			owners[owner] = true
			count++
		}
		if hold {
			for _, f := range files {
				if _, err := c.ExecContext(ctx, `INSERT OR IGNORE INTO native_deferred_deletes(path, queued_at) VALUES(?,?)`, f, s.stamp()); err != nil {
					return err
				}
			}
			files = nil
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.vec.drop(gone)
	for o := range owners {
		s.facesChanged(o) // read again, without the purged faces, when next needed
	}
	for _, f := range files {
		s.remove(f)
	}
	return count, nil
}

func sidecarPaths(ctx context.Context, c *sql.Conn, id string) ([]string, error) {
	rows, err := c.QueryContext(ctx, `SELECT path FROM native_sidecars WHERE asset_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) remove(rel string) {
	if filepath.IsAbs(rel) {
		return // safety guard: never delete files outside LIBRARY_DIR
	}
	if err := os.Remove(s.abs(rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Warn("library: remove a file", "path", rel, "error", err)
	}
}

// FlushDeferred does the deletions that waited for backups, once no hold is open.
func (s *Service) FlushDeferred(ctx context.Context) error {
	var files []string
	err := s.immediate(ctx, func(c *sql.Conn) error {
		files = nil
		if hold, err := held(ctx, c, s.stamp()); err != nil || hold {
			return err
		}
		rows, err := c.QueryContext(ctx, `SELECT path FROM native_deferred_deletes`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var p string
			if rows.Scan(&p) == nil {
				files = append(files, p)
			}
		}
		rows.Close()
		_, err = c.ExecContext(ctx, `DELETE FROM native_deferred_deletes`)
		if err == nil {
			_, err = c.ExecContext(ctx, `DELETE FROM native_holds WHERE expires_at <= ?`, s.stamp())
		}
		return err
	})
	if err != nil {
		return err
	}
	for _, f := range files {
		// a file that came back meanwhile (the same photo uploaded again under the same name) stays
		var n int
		_ = s.r.QueryRowContext(ctx, `SELECT (SELECT COUNT(1) FROM native_assets WHERE path=? OR encoded=?) + (SELECT COUNT(1) FROM native_sidecars WHERE path=?)`, f, f, f).Scan(&n)
		if n == 0 {
			s.remove(f)
		}
	}
	return nil
}

// EmptyTrash removes for good what has been in Recently deleted longer than the trash keeps it.
func (s *Service) EmptyTrash(ctx context.Context) (int, error) {
	cut := s.now().Add(-s.trash).UTC().Format(time.RFC3339Nano)
	rows, err := s.r.QueryContext(ctx, `SELECT id FROM native_assets WHERE trashed_at IS NOT NULL AND trashed_at < ? AND live_of IS NULL`, cut)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	total := 0
	for len(ids) > 0 {
		n := min(len(ids), 200)
		c, err := s.purge(ctx, ids[:n])
		if err != nil {
			return total, err
		}
		total += c
		ids = ids[n:]
	}
	return total, nil
}

// ManifestEntry is one original (or one sidecar kept with it) in a backup's manifest.
type ManifestEntry struct {
	ID       string `json:"id"`
	Owner    int64  `json:"owner"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Checksum string `json:"sha1"`
	// Sidecar: an .aae or .xmp kept with the photo ID (not a photo of its own).
	Sidecar bool `json:"sidecar,omitempty"`
}

// Manifest lists the managed originals a catalog (a snapshot file) refers to, and the sidecars kept with them.
// External read-in-place originals live outside LIBRARY_DIR and are backed up on their own.
func Manifest(ctx context.Context, db *sql.DB) ([]ManifestEntry, error) {
	extFilter := ""
	var hasExt int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(1) FROM pragma_table_info('native_assets') WHERE name='external_id'`).Scan(&hasExt); err == nil && hasExt > 0 {
		extFilter = ` WHERE external_id IS NULL`
	}
	q := `SELECT id, owner_id, path, size, checksum, 0 FROM native_assets` + extFilter + ` ORDER BY path`
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name='native_sidecars'`).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 { // a catalog from before sidecars were kept has none
		q = `SELECT id, owner_id, path, size, checksum, 0 FROM native_assets` + extFilter + `
			UNION ALL SELECT asset_id, owner_id, path, size, checksum, 1 FROM native_sidecars ORDER BY 3`
	}
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ManifestEntry
	for rows.Next() {
		var e ManifestEntry
		if err := rows.Scan(&e.ID, &e.Owner, &e.Path, &e.Size, &e.Checksum, &e.Sidecar); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Problem is an original that doesn't match the catalog after a restore.
type Problem struct {
	Path   string `json:"path"`
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// Verify checks every original (and sidecar) a manifest lists under dir: it is
// there, has the size and the SHA-1 the catalog recorded. progress (may be nil) is called
// after each file.
func Verify(ctx context.Context, dir string, entries []ManifestEntry, progress func(done int)) ([]Problem, error) {
	var out []Problem
	buf := make([]byte, 1<<20)
	for i, e := range entries {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		f, err := os.Open(filepath.Join(dir, filepath.FromSlash(e.Path)))
		if err != nil {
			out = append(out, Problem{e.Path, e.ID, "missing"})
			continue
		}
		h := sha1.New()
		n, err := io.CopyBuffer(h, f, buf)
		f.Close()
		switch {
		case err != nil:
			out = append(out, Problem{e.Path, e.ID, "unreadable: " + err.Error()})
		case n != e.Size:
			out = append(out, Problem{e.Path, e.ID, fmt.Sprintf("size %d, the catalog says %d", n, e.Size)})
		case hex.EncodeToString(h.Sum(nil)) != e.Checksum:
			out = append(out, Problem{e.Path, e.ID, "checksum differs"})
		}
		if progress != nil {
			progress(i + 1)
		}
	}
	return out, nil
}
