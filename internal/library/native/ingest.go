package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/cloud"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// MaxUpload is the largest original taken in.
const MaxUpload = 64 << 30

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// NewID is a random (v4) UUID.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// Upload takes a new original in. The bytes are written beside the library
// first and checked (SHA-1) while they arrive; only a complete file is moved
// into originals/ and only then is it in the catalog. An upload that is cut
// off leaves nothing behind, and the same bytes sent again (a phone retrying,
// two phones, an import run twice) are the photo already there: one original
// per person, whatever the number of tries.
func (l *Lib) Upload(ctx context.Context, u library.Upload) (*library.Uploaded, error) {
	return l.s.Ingest(ctx, l.u.ID, u)
}

// Ingest is Upload for a person (by id).
func (s *Service) Ingest(ctx context.Context, owner int64, u library.Upload) (*library.Uploaded, error) {
	if u.Body == nil {
		return nil, library.Errorf(library.ErrInvalid, "no file")
	}
	want := strings.ToLower(strings.TrimSpace(u.ID))
	if want != "" && !uuidRe.MatchString(want) {
		return nil, library.Errorf(library.ErrInvalid, "not a Pocket ID: "+u.ID)
	}
	tmp, err := os.CreateTemp(filepath.Join(s.dir, ".incoming"), "up-*.part")
	if err != nil {
		return nil, fmt.Errorf("write the upload: %w", err)
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpName)
		}
	}()
	h := sha1.New()
	var head headBuf
	n, err := io.Copy(io.MultiWriter(tmp, h, &head), io.LimitReader(ctxReader{ctx, u.Body}, MaxUpload+1))
	if err != nil {
		return nil, library.Errorf(library.ErrInvalid, "the upload was cut off before the end: nothing was added")
	}
	if n == 0 {
		return nil, library.Errorf(library.ErrInvalid, "the file is empty")
	}
	if n > MaxUpload {
		return nil, library.Errorf(library.ErrInvalid, "the file is larger than 64 GB")
	}
	if err := tmp.Sync(); err != nil {
		return nil, fmt.Errorf("write the upload: %w", err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	name := safeName(u.Name)
	mime, kind, ok := sniff(head.b, name)
	if !ok {
		return nil, library.Errorf(library.ErrInvalid, "only photos and videos can be added")
	}

	// (from a read connection: the writer is busy with the jobs during an import)
	if id, err := s.byChecksumIn(ctx, s.r, owner, sum); err == nil {
		s.keepAlias(ctx, want, id)
		return &library.Uploaded{ID: id, Duplicate: true}, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// where it goes: originals/<user>/YYYY/MM/, by the date it carries
	when := u.Taken
	if m, err := cloud.ReadMeta(tmp, n, mime); err == nil && !m.Taken.IsZero() {
		when = m.Taken
	}
	if when.IsZero() {
		when = u.Modified
	}
	if when.IsZero() {
		when = s.now()
	}
	modified := u.Modified
	if modified.IsZero() {
		modified = u.Taken
	}
	dirRel := path.Join("originals", fmt.Sprint(owner), when.Format("2006"), when.Format("01"))
	newDir := false
	if _, err := os.Stat(s.abs(dirRel)); err != nil {
		newDir = true
	}
	if err := os.MkdirAll(s.abs(dirRel), 0o750); err != nil {
		return nil, err
	}

	// One at a time only to the original's place: the syncs and the commit
	// after it overlap with the next uploads' (an import used to wait on three
	// syncs per file, slow while the jobs write; docs/benchmark.md, S100). Two
	// uploads of the same bytes can both get here; the catalog's one original
	// per person (UNIQUE owner, checksum) turns the later one into the earlier.
	s.ingest.Lock()
	// a second upload of the same bytes may have finished while this one arrived
	if id, err := s.byChecksum(ctx, owner, sum); err == nil {
		s.ingest.Unlock()
		s.keepAlias(ctx, want, id)
		return &library.Uploaded{ID: id, Duplicate: true}, nil
	}
	rel, err := s.place(tmpName, dirRel, name)
	if err != nil {
		s.ingest.Unlock()
		return nil, err
	}
	id := want
	if id == "" || s.idTaken(ctx, id) {
		id = NewID()
	}
	s.ingest.Unlock()
	now := s.stamp()
	sortAt := when.Format("2006-01-02T15:04:05")
	// All of it arrived: from here on it is finished even if the phone hangs up.
	// The file's name (and new folders) are on disk before the catalog says the
	// photo is there, and the catalog's commit is on disk before the phone is
	// told: whatever was acknowledged survives a power cut.
	wctx := context.WithoutCancel(ctx)
	if err := s.syncDirs(dirRel, newDir); err != nil {
		_ = os.Remove(s.abs(rel))
		return nil, fmt.Errorf("keep the original: %w", err)
	}
	if testHookPlaced != nil {
		testHookPlaced(rel)
	}
	err = store.Durably(wctx, s.w, func(c *sql.Conn) error {
		if _, err := c.ExecContext(wctx, `INSERT INTO native_assets(id, owner_id, checksum, path, name, mime, kind, size, sort_at, added_at, file_modified)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, owner, sum, rel, name, mime, kind, n, sortAt, now, fmtTime(modified)); err != nil {
			return err
		}
		_, err := c.ExecContext(wctx, `INSERT INTO native_jobs(kind, asset_id, run_after, created_at, updated_at) VALUES('metadata', ?, ?, ?, ?)`, id, now, now, now)
		return err
	})
	if err != nil {
		_ = os.Remove(s.abs(rel))
		if strings.Contains(err.Error(), "UNIQUE") {
			// another process (an import, a mover) took the same bytes in first
			if id, e := s.byChecksum(wctx, owner, sum); e == nil {
				s.keepAlias(ctx, want, id)
				return &library.Uploaded{ID: id, Duplicate: true}, nil
			}
		}
		return nil, err
	}
	if testHookCommitted != nil {
		testHookCommitted(id)
	}
	s.Kick()
	return &library.Uploaded{ID: id}, nil
}

// Crash tests stop the process at these points (nil in the app).
var testHookPlaced, testHookCommitted func(string)

func (s *Service) byChecksum(ctx context.Context, owner int64, sum string) (string, error) {
	return s.byChecksumIn(ctx, s.w, owner, sum)
}

func (s *Service) byChecksumIn(ctx context.Context, db *sql.DB, owner int64, sum string) (string, error) {
	var id string
	err := db.QueryRowContext(ctx, `SELECT id FROM native_assets WHERE owner_id=? AND checksum=?`, owner, sum).Scan(&id)
	return id, err
}

func (s *Service) idTaken(ctx context.Context, id string) bool {
	var n int
	_ = s.w.QueryRowContext(ctx, `SELECT (SELECT COUNT(1) FROM native_assets WHERE id=?) + (SELECT COUNT(1) FROM native_asset_aliases WHERE alias=?)`, id, id).Scan(&n)
	return n > 0
}

// keepAlias records a published ID of a de-duplicated upload, so it opens the photo already there.
func (s *Service) keepAlias(ctx context.Context, alias, id string) {
	if alias == "" || alias == id {
		return
	}
	if _, err := s.w.ExecContext(context.WithoutCancel(ctx), `INSERT INTO native_asset_aliases(alias, asset_id)
		SELECT ?, ? WHERE NOT EXISTS (SELECT 1 FROM native_assets WHERE id=?) ON CONFLICT(alias) DO NOTHING`, alias, id, alias); err != nil {
		s.log.Warn("keep a published photo ID", "alias", alias, "error", err)
	}
}

// place moves a finished upload into its folder under a name no other file
// has: a hard link (which fails rather than overwrite) and then the upload's
// own name removed.
func (s *Service) place(tmp, dirRel, name string) (string, error) {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s+%d%s", stem, i, ext)
		}
		rel := path.Join(dirRel, n)
		err := os.Link(tmp, s.abs(rel))
		if err == nil {
			_ = os.Remove(tmp)
			return rel, nil
		}
		if !errors.Is(err, os.ErrExist) {
			// a filesystem without hard links: an exclusive create and a copy
			if f, e := os.OpenFile(s.abs(rel), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640); e == nil {
				err = copyInto(f, tmp)
				if err != nil {
					_ = os.Remove(s.abs(rel))
					return "", err
				}
				_ = os.Remove(tmp)
				return rel, nil
			} else if !errors.Is(e, os.ErrExist) {
				return "", fmt.Errorf("keep the original: %w", err)
			}
		}
	}
	return "", errors.New("too many files with that name")
}

func copyInto(dst *os.File, src string) error {
	defer dst.Close()
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if _, err := io.Copy(dst, in); err != nil {
		return err
	}
	return dst.Sync()
}

// syncDir makes a folder's entries (a new file's name in it) last a power cut.
func syncDir(p string) error {
	d, err := os.Open(p)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// syncDirs syncs a folder under LIBRARY_DIR, and the folders above it up to
// LIBRARY_DIR when it was just made (their entries for the new folders).
func (s *Service) syncDirs(rel string, made bool) error {
	if err := syncDir(s.abs(rel)); err != nil {
		return err
	}
	if !made {
		return nil
	}
	for d := path.Dir(rel); d != "." && d != "/"; d = path.Dir(d) {
		if err := syncDir(s.abs(d)); err != nil {
			return err
		}
	}
	return syncDir(s.dir)
}

// safeName is a file name that can be kept on disk as it is.
func safeName(n string) string {
	n = strings.ReplaceAll(n, "\\", "/")
	n = path.Base(strings.TrimSpace(n))
	var b strings.Builder
	for _, r := range n {
		if r == utf8.RuneError || unicode.IsControl(r) || r == '/' || r == ':' {
			b.WriteRune('_')
			continue
		}
		b.WriteRune(r)
	}
	n = strings.TrimLeft(b.String(), ". ")
	for len(n) > 180 {
		_, size := utf8.DecodeLastRuneInString(strings.TrimSuffix(n, path.Ext(n)))
		ext := path.Ext(n)
		n = n[:len(n)-len(ext)-size] + ext
	}
	if n == "" || n == "." {
		n = "file"
	}
	return n
}

// headBuf keeps the first bytes of an upload (to know what it is).
type headBuf struct{ b []byte }

func (h *headBuf) Write(p []byte) (int, error) {
	if room := 512 - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// sniff says what a file is from its first bytes and its name: the mime
// type and "image" or "video", ok false for anything else.
func sniff(head []byte, name string) (mime, kind string, ok bool) {
	byName, video, named := cloud.MediaType(name, "")
	content := ""
	switch {
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		brand := string(head[8:12])
		switch {
		case strings.HasPrefix(brand, "heic"), strings.HasPrefix(brand, "heix"), strings.HasPrefix(brand, "mif1"), strings.HasPrefix(brand, "msf1"), strings.HasPrefix(brand, "heim"), strings.HasPrefix(brand, "heis"):
			content = "image/heic"
		case strings.HasPrefix(brand, "avif"), strings.HasPrefix(brand, "avis"):
			content = "image/avif"
		case strings.HasPrefix(brand, "crx"):
			content = "image/x-canon-cr3"
		case brand == "qt  ":
			content = "video/quicktime"
		case strings.HasPrefix(brand, "3gp"):
			content = "video/3gpp"
		default:
			content = "video/mp4"
		}
	case len(head) >= 4 && (string(head[:4]) == "II*\x00" || string(head[:4]) == "MM\x00*" || string(head[:4]) == "IIRO" || string(head[:4]) == "IIU\x00"):
		content = "image/tiff" // TIFF and the RAW formats built on it: the name says which
	case len(head) >= 4 && string(head[:4]) == "FUJI":
		content = "image/x-fuji-raf"
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "AVI ":
		content = "video/x-msvideo"
	case len(head) >= 4 && bytes.Equal(head[:4], []byte{0x1A, 0x45, 0xDF, 0xA3}):
		content = "video/x-matroska"
	case len(head) >= 2 && head[0] == 0xFF && head[1] == 0x0A, len(head) >= 12 && string(head[4:8]) == "JXL ":
		content = "image/jxl"
	default:
		if t := http.DetectContentType(head); strings.HasPrefix(t, "image/") || strings.HasPrefix(t, "video/") {
			content = strings.Split(t, ";")[0]
		}
	}
	switch {
	case content == "":
		if !named || len(head) == 0 {
			return "", "", false
		}
		// a format nothing above knows (MPEG-TS, a rare RAW): the name decides
		mime, ok = byName, true
	case content == "image/tiff" && named && !video:
		mime, ok = byName, true // DNG, NEF, ARW… are TIFF inside
	case content == "video/mp4" && named && video:
		mime, ok = byName, true // MOV, M4V…
	default:
		mime, ok = content, true
	}
	kind = "image"
	if strings.HasPrefix(mime, "video/") {
		kind = "video"
	}
	return mime, kind, ok
}

// ctxReader stops reading when the request is gone.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
