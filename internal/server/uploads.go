package server

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
	"github.com/go-chi/chi/v5"
)

// Resumable uploads (docs/phone-backup.md): a big file goes in pieces, so a
// phone that loses its connection, or is paused, sends only the pieces
// that are missing instead of the whole video again.
//
//	POST /api/v1/photos/uploads {name, size, sha1, taken, path}
//	     → {id, chunk_size, chunks, received: [n…]} (or {done: {id, duplicate}})
//	     Asking again for the same file (same person, checksum and size) gives
//	     the same upload and the pieces already there.
//	PUT  /api/v1/photos/uploads/{id}/{n}  one piece (chunk_size bytes, the last one shorter)
//	     → 202 while pieces are missing; the piece that completes the file
//	     makes the server check the whole file's SHA-1 and add it to the
//	     library: 201 with X-Photo-ID (and X-Photo-Duplicate) then.
//	GET  /api/v1/photos/uploads/{id}       where it stands
//
// Pieces wait in DATA_DIR/inbox-spool/chunked/<id>/; nothing reaches the
// library until every piece is there and the checksum matches. Unfinished
// uploads are removed after a week.
//
// A piece is acknowledged once it is on disk (file and folder synced), so the
// pieces the server lists survive a power cut. Finishing is retried until it
// succeeds: when every piece is there but the file isn't in the library yet
// (the server stopped right after the last piece, or the library didn't
// answer), asking for the upload again (POST or GET), sending any piece again,
// or the server starting finishes it.

// uploadChunk is the size of a piece (smaller in tests).
var uploadChunk int64 = 32 << 20

const (
	uploadMax     int64 = 64 << 30
	uploadKeep          = 7 * 24 * time.Hour
	uploadKeepEnd       = 48 * time.Hour
)

type uploadMeta struct {
	ID      string      `json:"id"`
	UserID  int64       `json:"user_id"`
	Name    string      `json:"name"`
	Path    string      `json:"path"`
	SHA1    string      `json:"sha1"`
	Size    int64       `json:"size"`
	Chunk   int64       `json:"chunk_size"`
	Taken   time.Time   `json:"taken"`
	Created time.Time   `json:"created"`
	Done    *uploadDone `json:"done,omitempty"`
}

type uploadDone struct {
	ID        string    `json:"id"`
	Duplicate bool      `json:"duplicate"`
	At        time.Time `json:"at"`
}

func (m *uploadMeta) chunks() int { return int((m.Size + m.Chunk - 1) / m.Chunk) }

func (m *uploadMeta) want(n int) int64 {
	if n == m.chunks()-1 {
		return m.Size - int64(n)*m.Chunk
	}
	return m.Chunk
}

var uploadLocks sync.Map // id → *sync.Mutex

func uploadLock(id string) *sync.Mutex {
	l, _ := uploadLocks.LoadOrStore(id, &sync.Mutex{})
	return l.(*sync.Mutex)
}

func (s *Server) uploadsDir() string { return filepath.Join(s.cfg.DataDir, "inbox-spool", "chunked") }

func (s *Server) uploadDir(id string) string { return filepath.Join(s.uploadsDir(), id) }

func uploadID(uid int64, sum string, size int64) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%d|%s|%d", uid, sum, size))
	return hex.EncodeToString(h[:12])
}

func validUploadID(id string) bool {
	return len(id) == 24 && strings.Trim(id, "0123456789abcdef") == ""
}

func (s *Server) readUpload(id string) (*uploadMeta, error) {
	b, err := os.ReadFile(filepath.Join(s.uploadDir(id), "meta.json"))
	if err != nil {
		return nil, err
	}
	var m uploadMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// writeUpload replaces meta.json, durably (synced file, then synced folder).
func (s *Server) writeUpload(m *uploadMeta) error {
	b, _ := json.Marshal(m)
	dir := s.uploadDir(m.ID)
	tmp := filepath.Join(dir, "meta.json.tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(dir, "meta.json"))
	}
	if err == nil {
		err = syncDir(dir)
	}
	return err
}

func partName(n int) string { return fmt.Sprintf("part-%06d", n) }

// received lists the pieces on disk.
func (s *Server) received(m *uploadMeta) []int {
	out := []int{}
	ents, _ := os.ReadDir(s.uploadDir(m.ID))
	for _, e := range ents {
		if n, ok := strings.CutPrefix(e.Name(), "part-"); ok && !strings.Contains(n, ".") {
			if i, err := strconv.Atoi(n); err == nil && i >= 0 && i < m.chunks() {
				out = append(out, i)
			}
		}
	}
	sort.Ints(out)
	return out
}

func (s *Server) uploadAnswer(m *uploadMeta) map[string]any {
	if m.Done != nil {
		return map[string]any{"id": m.ID, "done": m.Done}
	}
	return map[string]any{"id": m.ID, "chunk_size": m.Chunk, "chunks": m.chunks(), "size": m.Size, "received": s.received(m)}
}

// POST /api/v1/photos/uploads
func (s *Server) handleUploadStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string `json:"name"`
		Size  int64  `json:"size"`
		SHA1  string `json:"sha1"`
		Taken string `json:"taken"`
		Path  string `json:"path"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	in.SHA1 = strings.ToLower(strings.TrimSpace(in.SHA1))
	in.Name = path.Base(strings.ReplaceAll(strings.TrimSpace(in.Name), "\\", "/"))
	switch {
	case in.Name == "" || in.Name == "." || in.Name == "/":
		writeErr(w, 400, "which file?")
		return
	case !mediaFile(in.Name):
		writeErr(w, 415, "only photos and videos can be backed up here")
		return
	case in.Size <= 0 || in.Size > uploadMax:
		writeErr(w, 400, "the size must be between 1 byte and 64 GB")
		return
	case len(in.SHA1) != 40 || strings.Trim(in.SHA1, "0123456789abcdef") != "":
		writeErr(w, 400, "sha1 is 40 hex digits")
		return
	}
	p := "/app/" + in.Name
	if in.Path != "" {
		if c, ok := davPath(in.Path); ok && c != "/" {
			p = c
		}
	}
	var taken time.Time
	if in.Taken != "" {
		if t, err := time.Parse(time.RFC3339Nano, in.Taken); err == nil {
			taken = t
		}
	}
	u := userFrom(r.Context())
	l := s.lib(w, r)
	if l == nil {
		return
	}
	id := uploadID(u.ID, in.SHA1, in.Size)
	mu := uploadLock(id)
	mu.Lock()
	defer mu.Unlock()
	if m, err := s.readUpload(id); err == nil && m.UserID == u.ID {
		err := s.finishIfComplete(r.Context(), u, l, m)
		var ce checksumErr
		if !errors.As(err, &ce) { // pieces that didn't add up were thrown away: it starts again below
			if err != nil {
				s.writeFinishErr(w, m, err)
				return
			}
			writeJSON(w, 200, s.uploadAnswer(m))
			return
		}
	}
	// there already? then nothing has to be sent
	if ck, ok := l.(library.Checker); ok {
		if have, err := ck.Have(r.Context(), []string{in.SHA1}); err == nil && have[in.SHA1] != "" {
			writeJSON(w, 200, map[string]any{"id": id, "done": uploadDone{ID: have[in.SHA1], Duplicate: true, At: time.Now().UTC()}})
			return
		}
	}
	m := &uploadMeta{ID: id, UserID: u.ID, Name: in.Name, Path: p, SHA1: in.SHA1, Size: in.Size, Chunk: uploadChunk, Taken: taken, Created: time.Now().UTC()}
	if err := s.mkUploadDir(id); err != nil {
		s.fail(w, err, "upload")
		return
	}
	if err := s.writeUpload(m); err != nil {
		s.fail(w, err, "upload")
		return
	}
	writeJSON(w, 201, s.uploadAnswer(m))
}

// GET /api/v1/photos/uploads/{id}
func (s *Server) handleUploadStatus(w http.ResponseWriter, r *http.Request) {
	m := s.ownUpload(w, r)
	if m == nil {
		return
	}
	if m.Done == nil && len(s.received(m)) == m.chunks() {
		// finishing is a change: it waits while a switch between libraries pauses them (GET isn't gated)
		done, ok := s.beginWrite()
		if !ok {
			w.Header().Set("Retry-After", "120")
			writeErr(w, 503, "the library is being moved: try again in a few minutes")
			return
		}
		defer done()
		l := s.lib(w, r)
		if l == nil {
			return
		}
		mu := uploadLock(m.ID)
		mu.Lock()
		defer mu.Unlock()
		if mm, err := s.readUpload(m.ID); err == nil {
			m = mm // it may have finished meanwhile
		}
		if err := s.finishIfComplete(r.Context(), userFrom(r.Context()), l, m); err != nil {
			s.writeFinishErr(w, m, err)
			return
		}
	}
	writeJSON(w, 200, s.uploadAnswer(m))
}

// mkUploadDir makes an upload's folder, durably (its parents may be new too).
func (s *Server) mkUploadDir(id string) error {
	if err := os.MkdirAll(s.uploadDir(id), 0o700); err != nil {
		return err
	}
	for _, d := range []string{s.uploadsDir(), filepath.Dir(s.uploadsDir()), s.cfg.DataDir} {
		if err := syncDir(d); err != nil {
			return err
		}
	}
	return nil
}

// finishIfComplete adds an upload whose pieces are all there to the library
// (m.Done is set then); nothing to do while pieces are missing or when it is
// done. The caller holds the upload's lock.
func (s *Server) finishIfComplete(ctx context.Context, u *store.User, l library.Library, m *uploadMeta) error {
	if m.Done != nil || len(s.received(m)) < m.chunks() {
		return nil
	}
	_, err := s.finishUpload(context.WithoutCancel(ctx), u, l, m)
	return err
}

// beginWrite is a change made outside a request (or by a GET): false while a
// switch between libraries pauses changes; else done must be called when it
// is over (the switch waits for it).
func (s *Server) beginWrite() (done func(), ok bool) {
	if paused, _ := s.writesPaused(); paused {
		return nil, false
	}
	s.moves.inflight.Add(1)
	return func() { s.moves.inflight.Add(-1) }, true
}

// writeFinishErr answers a finish that failed.
func (s *Server) writeFinishErr(w http.ResponseWriter, m *uploadMeta, err error) {
	var ce checksumErr
	if errors.As(err, &ce) {
		writeErr(w, 422, err.Error())
		return
	}
	s.log.Info("resumable upload: not added", "upload", m.ID, "error", err)
	switch {
	case errors.Is(err, library.ErrInvalid):
		writeErr(w, 400, err.Error())
	case errors.Is(err, library.ErrUnavailable):
		writeErr(w, 503, "your photo library isn't answering; try again later")
	default:
		writeErr(w, 502, "the file couldn't be added: "+err.Error())
	}
}

func (s *Server) ownUpload(w http.ResponseWriter, r *http.Request) *uploadMeta {
	id := chi.URLParam(r, "id")
	if !validUploadID(id) {
		writeErr(w, 404, "no such upload")
		return nil
	}
	m, err := s.readUpload(id)
	if err != nil || m.UserID != userFrom(r.Context()).ID {
		writeErr(w, 404, "no such upload (it may have expired): start it again")
		return nil
	}
	return m
}

func uploadDoneHeaders(w http.ResponseWriter, d *uploadDone) {
	w.Header().Set("X-Photo-ID", d.ID)
	w.Header().Set("X-Photo-Duplicate", strconv.FormatBool(d.Duplicate))
	w.Header().Set("ETag", `"`+d.ID+`"`)
}

// PUT /api/v1/photos/uploads/{id}/{n}
func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	m := s.ownUpload(w, r)
	if m == nil {
		return
	}
	n, err := strconv.Atoi(chi.URLParam(r, "n"))
	if err != nil || n < 0 || n >= m.chunks() {
		writeErr(w, 400, fmt.Sprintf("piece %s isn't one of 0–%d", chi.URLParam(r, "n"), m.chunks()-1))
		return
	}
	if m.Done != nil {
		uploadDoneHeaders(w, m.Done)
		writeJSON(w, 201, map[string]any{"id": m.Done.ID, "duplicate": m.Done.Duplicate})
		return
	}
	want := m.want(n)
	if r.ContentLength >= 0 && r.ContentLength != want {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		writeErr(w, 400, fmt.Sprintf("piece %d is %d bytes, not %d", n, want, r.ContentLength))
		return
	}
	dir := s.uploadDir(m.ID)
	f, err := os.CreateTemp(dir, partName(n)+".*")
	if err != nil {
		s.fail(w, err, "upload")
		return
	}
	got, err := io.Copy(f, io.LimitReader(r.Body, want+1))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || got != want {
		os.Remove(f.Name())
		s.log.Info("resumable upload: piece cut off", "upload", m.ID, "piece", n, "bytes", got, "error", err)
		writeErr(w, 400, "the piece didn't arrive in full; send it again")
		return
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, partName(n))); err != nil {
		os.Remove(f.Name())
		s.fail(w, err, "upload")
		return
	}
	if err := syncDir(dir); err != nil { // the piece is acknowledged: its name must last a power cut too
		s.fail(w, err, "upload")
		return
	}
	if testHookPiece != nil {
		testHookPiece(m.ID, n)
	}

	mu := uploadLock(m.ID)
	mu.Lock()
	defer mu.Unlock()
	if m, err = s.readUpload(m.ID); err != nil {
		writeErr(w, 404, "no such upload")
		return
	}
	if m.Done != nil {
		uploadDoneHeaders(w, m.Done)
		writeJSON(w, 201, map[string]any{"id": m.Done.ID, "duplicate": m.Done.Duplicate})
		return
	}
	have := s.received(m)
	if len(have) < m.chunks() {
		writeJSON(w, 202, map[string]any{"received": len(have), "chunks": m.chunks()})
		return
	}
	// every piece is here: check the whole file, then add it once
	l := s.lib(w, r)
	if l == nil {
		return
	}
	d, err := s.finishUpload(context.WithoutCancel(r.Context()), userFrom(r.Context()), l, m)
	if err != nil {
		s.writeFinishErr(w, m, err)
		return
	}
	uploadDoneHeaders(w, d)
	writeJSON(w, 201, map[string]any{"id": d.ID, "duplicate": d.Duplicate})
}

type checksumErr struct{ want, got string }

func (e checksumErr) Error() string {
	return "the pieces don't make up the file that was announced (checksum differs); they were thrown away, send it again"
}

type partsReader struct {
	files []*os.File
	r     io.Reader
}

func (s *Server) openParts(m *uploadMeta) (*partsReader, error) {
	pr := &partsReader{}
	var rs []io.Reader
	for i := 0; i < m.chunks(); i++ {
		f, err := os.Open(filepath.Join(s.uploadDir(m.ID), partName(i)))
		if err != nil {
			pr.Close()
			return nil, err
		}
		pr.files = append(pr.files, f)
		rs = append(rs, f)
	}
	pr.r = io.MultiReader(rs...)
	return pr, nil
}

func (p *partsReader) Read(b []byte) (int, error) { return p.r.Read(b) }

func (p *partsReader) Close() {
	for _, f := range p.files {
		f.Close()
	}
}

// testHookPiece runs after a piece is on disk, before the upload may finish (crash tests; nil in the app).
var testHookPiece func(id string, n int)

// finishUpload checks the whole file and adds it to the library: once (the
// caller holds the upload's lock), and again safely (the library takes the
// same bytes once). Done is remembered on disk before the pieces go, so a
// stop at any point leaves either the pieces (it is finished again) or Done.
func (s *Server) finishUpload(ctx context.Context, u *store.User, l library.Library, m *uploadMeta) (*uploadDone, error) {
	// the checksum first: nothing half-right reaches the library
	pr, err := s.openParts(m)
	if err != nil {
		return nil, err
	}
	h := sha1.New()
	_, err = io.Copy(h, pr)
	pr.Close()
	if err != nil {
		return nil, err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != m.SHA1 {
		_ = os.RemoveAll(s.uploadDir(m.ID))
		s.log.Info("resumable upload: checksum differs", "upload", m.ID, "want", m.SHA1, "got", got)
		return nil, checksumErr{m.SHA1, got}
	}
	pr, err = s.openParts(m)
	if err != nil {
		return nil, err
	}
	defer pr.Close()
	up, err := l.Upload(ctx, library.Upload{Name: m.Name, Body: pr, Taken: m.Taken, Modified: m.Taken})
	if err != nil {
		return nil, err
	}
	d := &uploadDone{ID: up.ID, Duplicate: up.Duplicate, At: time.Now().UTC()}
	m.Done = d
	if err := s.writeUpload(m); err != nil {
		// the pieces stay: the next try finds the photo there already and answers with it
		m.Done = nil
		return nil, fmt.Errorf("remember the finished upload: %w", err)
	}
	for i := 0; i < m.chunks(); i++ {
		_ = os.Remove(filepath.Join(s.uploadDir(m.ID), partName(i)))
	}
	if err := s.inboxPut(ctx, u.ID, inboxEntry{Path: m.Path, Size: m.Size, Modified: m.Taken, AssetID: up.ID, Duplicate: up.Duplicate}); err != nil {
		s.log.Warn("resumable upload: list it in the inbox", "upload", m.ID, "error", err)
	}
	s.attachWaiting(ctx, u, l, m.Path, up.ID)
	s.log.Info("phone inbox", "user", u.Email, "path", m.Path, "id", up.ID, "duplicate", up.Duplicate, "driver", s.driver(), "resumable", m.chunks())
	return d, nil
}

// finishPending finishes the uploads whose pieces all arrived but that never
// reached the library (the server stopped in between): at start, and every hour.
func (s *Server) finishPending(ctx context.Context) int {
	done, ok := s.beginWrite()
	if !ok {
		return 0 // a switch between libraries: the next look
	}
	defer done()
	ents, _ := os.ReadDir(s.uploadsDir())
	n := 0
	for _, e := range ents {
		if !e.IsDir() || !validUploadID(e.Name()) {
			continue
		}
		m, err := s.readUpload(e.Name())
		if err != nil || m.Done != nil || len(s.received(m)) < m.chunks() {
			continue
		}
		u, err := s.store.GetUser(ctx, m.UserID)
		if err != nil {
			continue
		}
		l, err := s.library(ctx, u)
		if err != nil {
			s.log.Info("resumable upload: finish later", "upload", m.ID, "error", err)
			continue
		}
		mu := uploadLock(m.ID)
		mu.Lock()
		if m, err = s.readUpload(m.ID); err == nil {
			err = s.finishIfComplete(ctx, u, l, m)
			if err != nil {
				s.log.Warn("resumable upload: finish after a restart", "upload", m.ID, "error", err)
			} else if m.Done != nil {
				n++
			}
		}
		mu.Unlock()
	}
	return n
}

// uploadsLoop removes uploads left unfinished for a week, and finished ones after two days.
func (s *Server) uploadsLoop(ctx context.Context) {
	for {
		if n := s.finishPending(ctx); n > 0 {
			s.log.Info("resumable uploads finished after a restart", "count", n)
		}
		if n := s.attachSpooled(ctx); n > 0 {
			s.log.Info("phone inbox: waiting sidecars kept with their photos", "count", n)
		}
		s.sweepSpool(time.Now())
		s.sweepUploads(time.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

func (s *Server) sweepUploads(now time.Time) {
	ents, _ := os.ReadDir(s.uploadsDir())
	for _, e := range ents {
		if !e.IsDir() || !validUploadID(e.Name()) {
			continue
		}
		mu := uploadLock(e.Name())
		if !mu.TryLock() {
			continue
		}
		m, err := s.readUpload(e.Name())
		old := err != nil
		if err != nil {
			if fi, ferr := e.Info(); ferr == nil {
				old = now.Sub(fi.ModTime()) > uploadKeep
			}
		} else if m.Done != nil {
			old = now.Sub(m.Done.At) > uploadKeepEnd
		} else {
			old = now.Sub(m.Created) > uploadKeep
		}
		if old {
			_ = os.RemoveAll(s.uploadDir(e.Name()))
		}
		mu.Unlock()
	}
}
