package native

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/cloud"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// ExternalLib is a read-in-place folder indexed without copying originals into LIBRARY_DIR.
// Pocket Photos never modifies or deletes files inside an external library; thumbnails,
// previews and encoded videos are still stored in LIBRARY_DIR.
type ExternalLib struct {
	ID         int64  `json:"id"`
	OwnerID    int64  `json:"owner_id"`
	OwnerEmail string `json:"owner_email,omitempty"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	LastScanAt string `json:"last_scan_at,omitempty"`
	LastError  string `json:"last_error,omitempty"`
	AssetCount int    `json:"asset_count"`
	CreatedAt  string `json:"created_at"`
	Scanning   bool   `json:"scanning,omitempty"`
}

// ExternalScanResult summarizes one scan pass of an external library.
type ExternalScanResult struct {
	Added   int `json:"added"`
	Skipped int `json:"skipped"`
	Removed int `json:"removed"`
	Total   int `json:"total"`
}

// ExternalLibs returns all external libraries (ownerID == 0 returns all for admins).
func (s *Service) ExternalLibs(ctx context.Context, ownerID int64) ([]ExternalLib, error) {
	q := `SELECT e.id, e.owner_id, COALESCE(u.email,''), e.name, e.path, e.last_scan_at, e.last_error,
		(SELECT COUNT(1) FROM native_assets a WHERE a.external_id = e.id AND a.live_of IS NULL), e.created_at
		FROM native_external_libs e LEFT JOIN users u ON u.id = e.owner_id`
	var args []any
	if ownerID > 0 {
		q += ` WHERE e.owner_id = ?`
		args = append(args, ownerID)
	}
	q += ` ORDER BY e.id`
	rows, err := s.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExternalLib{}
	for rows.Next() {
		var x ExternalLib
		if err := rows.Scan(&x.ID, &x.OwnerID, &x.OwnerEmail, &x.Name, &x.Path, &x.LastScanAt, &x.LastError, &x.AssetCount, &x.CreatedAt); err != nil {
			return nil, err
		}
		_, x.Scanning = s.extScans.Load(x.ID)
		out = append(out, x)
	}
	return out, rows.Err()
}

// ExternalLibByID returns one external library.
func (s *Service) ExternalLibByID(ctx context.Context, id int64) (*ExternalLib, error) {
	var x ExternalLib
	err := s.qr(ctx, `SELECT e.id, e.owner_id, COALESCE(u.email,''), e.name, e.path, e.last_scan_at, e.last_error,
		(SELECT COUNT(1) FROM native_assets a WHERE a.external_id = e.id AND a.live_of IS NULL), e.created_at
		FROM native_external_libs e LEFT JOIN users u ON u.id = e.owner_id WHERE e.id = ?`, id).
		Scan(&x.ID, &x.OwnerID, &x.OwnerEmail, &x.Name, &x.Path, &x.LastScanAt, &x.LastError, &x.AssetCount, &x.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_, x.Scanning = s.extScans.Load(x.ID)
	return &x, nil
}

// AddExternalLib registers a read-in-place folder on disk for ownerID.
// Rejects system folders, non-existent paths, and anything overlapping LIBRARY_DIR or dataDir.
func (s *Service) AddExternalLib(ctx context.Context, ownerID int64, name, dirPath, dataDir string) (*ExternalLib, error) {
	dirPath = strings.TrimSpace(dirPath)
	if !filepath.IsAbs(dirPath) {
		return nil, library.Errorf(library.ErrInvalid, "external library path must be an absolute path")
	}
	clean, err := filepath.Abs(filepath.Clean(dirPath))
	if err != nil {
		return nil, library.Errorf(library.ErrInvalid, "invalid path")
	}
	for _, deny := range []string{"/", "/etc", "/proc", "/sys", "/dev", "/var", "/usr", "/bin", "/sbin", "/root"} {
		if clean == deny || (deny != "/" && strings.HasPrefix(clean, deny+"/")) {
			return nil, library.Errorf(library.ErrInvalid, "system folders can't be added as external libraries")
		}
	}
	for _, own := range []string{s.dir, dataDir} {
		if own == "" {
			continue
		}
		oAbs, err := filepath.Abs(filepath.Clean(own))
		if err != nil {
			continue
		}
		if clean == oAbs || strings.HasPrefix(clean, oAbs+string(os.PathSeparator)) || strings.HasPrefix(oAbs, clean+string(os.PathSeparator)) {
			return nil, library.Errorf(library.ErrInvalid, "external library path can't overlap Pocket Photos' own data or library folder")
		}
	}
	st, err := os.Stat(clean)
	if err != nil || !st.IsDir() {
		return nil, library.Errorf(library.ErrInvalid, "folder doesn't exist or isn't readable inside the container")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(clean)
	}
	now := s.stamp()
	res, err := s.w.ExecContext(ctx, `INSERT INTO native_external_libs(owner_id, name, path, created_at) VALUES(?,?,?,?)`,
		ownerID, name, clean, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, library.Errorf(library.ErrInvalid, "that folder is already added for this person")
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.ExternalLibByID(ctx, id)
}

// RemoveExternalLib removes an external library and its catalog entries/derived thumbnails.
// Files on disk inside the external folder are NEVER modified or deleted.
func (s *Service) RemoveExternalLib(ctx context.Context, id int64) error {
	if _, err := s.ExternalLibByID(ctx, id); err != nil {
		return err
	}
	if _, busy := s.extScans.Load(id); busy {
		return library.Errorf(library.ErrInvalid, "wait for the scan to finish before removing this folder")
	}
	rows, err := s.r.QueryContext(ctx, `SELECT id FROM native_assets WHERE external_id = ?`, id)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var aid string
		if rows.Scan(&aid) == nil {
			ids = append(ids, aid)
		}
	}
	rows.Close()
	for len(ids) > 0 {
		n := min(len(ids), 200)
		if _, err := s.purge(ctx, ids[:n]); err != nil {
			return err
		}
		ids = ids[n:]
	}
	_, err = s.w.ExecContext(ctx, `DELETE FROM native_external_libs WHERE id = ?`, id)
	return err
}

type extRow struct {
	id   string
	size int64
	mod  string
}

// ScanExternal walks an external library read-only, indexes new media files in place
// (zero file copies), skips unchanged files, and removes catalog rows for files that
// disappeared from disk.
func (s *Service) ScanExternal(ctx context.Context, id int64) (*ExternalScanResult, error) {
	lib, err := s.ExternalLibByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if _, loaded := s.extScans.LoadOrStore(id, struct{}{}); loaded {
		return nil, library.Errorf(library.ErrInvalid, "this folder is already being scanned")
	}
	defer s.extScans.Delete(id)

	if st, err := os.Stat(lib.Path); err != nil || !st.IsDir() {
		msg := "folder is not reachable"
		if err != nil {
			msg = err.Error()
		}
		_, _ = s.w.ExecContext(ctx, `UPDATE native_external_libs SET last_error=? WHERE id=?`, short(msg), id)
		return nil, fmt.Errorf("external library %s: %s", lib.Path, msg)
	}

	// Load existing rows for O(1) incremental skip on unchanged (path, size, mtime).
	existing := map[string]extRow{}
	rows, err := s.r.QueryContext(ctx, `SELECT id, path, size, file_modified FROM native_assets WHERE external_id = ?`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r extRow
		var p string
		if rows.Scan(&r.id, &p, &r.size, &r.mod) == nil {
			existing[p] = r
		}
	}
	rows.Close()

	seen := map[string]bool{}
	res := &ExternalScanResult{}
	buf := make([]byte, 256<<10)

	walkErr := filepath.WalkDir(lib.Path, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil // unreadable subfolder/file: skip without aborting scan
		}
		base := d.Name()
		if d.IsDir() {
			if p != lib.Path && (strings.HasPrefix(base, ".") || base == "@eaDir" || base == "#recycle" || base == "Thumbs.db") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(base, ".") || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 || info.Size() > MaxUpload {
			return nil
		}
		mod := fmtTime(info.ModTime())
		if old, ok := existing[p]; ok {
			seen[p] = true
			if old.size == info.Size() && old.mod == mod {
				res.Skipped++
				return nil
			}
			// File changed in place: remove old row so it gets re-indexed cleanly.
			_, _ = s.purge(ctx, []string{old.id})
			delete(existing, p)
		}

		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		var head [512]byte
		hn, _ := io.ReadFull(f, head[:])
		mime, kind, ok := sniff(head[:hn], base)
		if !ok {
			f.Close()
			return nil
		}
		// Compute SHA-1 directly from disk — zero copy!
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			f.Close()
			return nil
		}
		h := sha1.New()
		n, err := io.CopyBuffer(h, f, buf)
		if err != nil || n == 0 {
			f.Close()
			return nil
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if _, err := s.byChecksumIn(ctx, s.r, lib.OwnerID, sum); err == nil {
			f.Close()
			res.Skipped++
			return nil
		}
		when := info.ModTime()
		if _, err := f.Seek(0, io.SeekStart); err == nil {
			if m, err := cloud.ReadMeta(f, n, mime); err == nil && !m.Taken.IsZero() {
				when = m.Taken
			}
		}
		f.Close()

		aid := NewID()
		now := s.stamp()
		sortAt := when.Format("2006-01-02T15:04:05")
		tx, err := s.w.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO native_assets(id, owner_id, checksum, path, name, mime, kind, size, sort_at, added_at, file_modified, external_id)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, aid, lib.OwnerID, sum, p, safeName(base), mime, kind, n, sortAt, now, mod, id)
		if err != nil {
			_ = tx.Rollback()
			if strings.Contains(err.Error(), "UNIQUE") {
				res.Skipped++
				return nil
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO native_jobs(kind, asset_id, run_after, created_at, updated_at) VALUES('metadata', ?, ?, ?, ?)`, aid, now, now, now); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		seen[p] = true
		res.Added++
		return nil
	})

	// Prune catalog entries for external files that disappeared from disk (only if walk completed cleanly).
	if walkErr == nil {
		var gone []string
		for p, r := range existing {
			if !seen[p] {
				gone = append(gone, r.id)
			}
		}
		for len(gone) > 0 {
			n := min(len(gone), 200)
			if c, err := s.purge(ctx, gone[:n]); err == nil {
				res.Removed += c
			}
			gone = gone[n:]
		}
	}

	var total int
	_ = s.qr(ctx, `SELECT COUNT(1) FROM native_assets WHERE external_id = ? AND live_of IS NULL`, id).Scan(&total)
	res.Total = total
	errMsg := ""
	if walkErr != nil {
		errMsg = short(walkErr.Error())
	}
	_, _ = s.w.ExecContext(context.WithoutCancel(ctx), `UPDATE native_external_libs SET last_scan_at=?, last_error=?, asset_count=? WHERE id=?`,
		s.stamp(), errMsg, total, id)
	if res.Added > 0 {
		s.Kick()
	}
	return res, walkErr
}
