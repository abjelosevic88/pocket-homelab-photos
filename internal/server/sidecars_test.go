package server

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/config"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
	_ "modernc.org/sqlite"
)

func sidecarOf(t *testing.T, s *Server, uid int64, p string) (with, spool string) {
	t.Helper()
	e, err := s.inboxGet(context.Background(), uid, p)
	if err != nil {
		t.Fatalf("%s isn't listed: %v", p, err)
	}
	return e.SidecarOf, e.Spool
}

// .aae and .xmp files sent through WebDAV are kept with their photo,
// whichever arrives first; nothing is thrown away while saying it arrived.
func TestInboxKeepsSidecars(t *testing.T) {
	s := nativeServer(t)
	a, tok := phone(t, s, "a@example.com")
	put := func(p string, body []byte) int {
		return dav(s, "PUT", "/dav"+p, "a@example.com", tok, bytes.NewReader(body), nil).Code
	}
	aae := []byte("<plist>crop</plist>")

	// the photo first, then its edits
	if c := put("/Camera/IMG_0001.JPG", jpegOf(t, 1)); c != 201 {
		t.Fatalf("photo: %d", c)
	}
	if c := put("/Camera/IMG_0001.AAE", aae); c != 201 {
		t.Fatalf("aae: %d", c)
	}
	id1, _ := s.inboxGet(context.Background(), a.ID, "/Camera/IMG_0001.JPG")
	if with, spool := sidecarOf(t, s, a.ID, "/Camera/IMG_0001.AAE"); with != id1.AssetID || spool != "" {
		t.Fatalf("aae with %q (photo %s), spool %q", with, id1.AssetID, spool)
	}
	// the edits first (apps send in any order): they wait, then go next to the photo
	if c := put("/Camera/IMG_0002.AAE", aae); c != 201 {
		t.Fatalf("aae first: %d", c)
	}
	if with, spool := sidecarOf(t, s, a.ID, "/Camera/IMG_0002.AAE"); with != "" || spool == "" {
		t.Fatalf("waiting: with %q spool %q", with, spool)
	}
	_, spool := sidecarOf(t, s, a.ID, "/Camera/IMG_0002.AAE")
	if c := put("/Camera/IMG_0002.JPG", jpegOf(t, 3)); c != 201 {
		t.Fatalf("photo 2: %d", c)
	}
	id2, _ := s.inboxGet(context.Background(), a.ID, "/Camera/IMG_0002.JPG")
	if with, sp := sidecarOf(t, s, a.ID, "/Camera/IMG_0002.AAE"); with != id2.AssetID || sp != "" {
		t.Fatalf("after the photo: with %q (want %s) spool %q", with, id2.AssetID, sp)
	}
	if _, err := os.Stat(filepath.Join(s.sidecarSpool(), filepath.FromSlash(spool))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the spool file stayed after it was kept with its photo")
	}
	// on disk next to the original
	var p string
	_ = s.store.DB.QueryRow(`SELECT path FROM native_sidecars WHERE asset_id=?`, id2.AssetID).Scan(&p)
	if !strings.HasSuffix(p, "/IMG_0002.AAE") {
		t.Fatalf("kept at %q", p)
	}
	// GET gives the sidecar back (not the photo)
	if w := dav(s, "GET", "/dav/Camera/IMG_0002.AAE", "a@example.com", tok, nil, nil); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), aae) {
		t.Fatalf("GET: %d %q", w.Code, w.Body)
	}
	// too big is refused, not cut short
	big := bytes.Repeat([]byte("x"), native.MaxSidecar+1)
	if c := put("/Camera/IMG_0003.XMP", big); c != 413 {
		t.Fatalf("a big sidecar: %d", c)
	}
	// a waiting sidecar deleted from the inbox goes from the spool
	if c := put("/Other/IMG_0009.xmp", []byte("<x/>")); c != 201 {
		t.Fatal(c)
	}
	_, sp9 := sidecarOf(t, s, a.ID, "/Other/IMG_0009.xmp")
	if w := dav(s, "DELETE", "/dav/Other/IMG_0009.xmp", "a@example.com", tok, nil, nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if _, err := os.Stat(filepath.Join(s.sidecarSpool(), filepath.FromSlash(sp9))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a deleted waiting sidecar stayed in the spool")
	}
	// Settings → Phone backup counts them; they aren't photos
	w := bearer(s, "GET", "/api/v1/inbox", tok, nil)
	var info struct {
		Received int            `json:"received"`
		Sidecars map[string]int `json:"sidecars"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &info)
	if info.Sidecars["kept"] != 2 || info.Sidecars["waiting"] != 0 {
		t.Fatalf("settings: %d %s", w.Code, w.Body)
	}
}

// With Immich behind, a sidecar has no place in the library: it is kept in
// the spool (and handed to the Pocket library when it becomes the library).
func TestInboxKeepsSidecarsForImmich(t *testing.T) {
	s := testServer(t, "http://immich.invalid")
	a, tok := phone(t, s, "a@example.com")
	rec := &recordingLib{got: map[string][]byte{}, driver: library.DriverImmichExternal}
	s.openLibrary = func(context.Context, *store.User) (library.Library, error) { return rec, nil }
	s.cfg.InboxEnabled = true
	if w := dav(s, "PUT", "/dav/IMG_7.JPG", "a@example.com", tok, bytes.NewReader(jpegOf(t, 7)), nil); w.Code != 201 {
		t.Fatal(w.Code)
	}
	if w := dav(s, "PUT", "/dav/IMG_7.AAE", "a@example.com", tok, strings.NewReader("<plist/>"), nil); w.Code != 201 {
		t.Fatal(w.Code)
	}
	_, spool := sidecarOf(t, s, a.ID, "/IMG_7.AAE")
	if b, err := os.ReadFile(filepath.Join(s.sidecarSpool(), filepath.FromSlash(spool))); err != nil || string(b) != "<plist/>" {
		t.Fatalf("not kept: %q %v", b, err)
	}
	if w := dav(s, "GET", "/dav/IMG_7.AAE", "a@example.com", tok, nil, nil); w.Body.String() != "<plist/>" {
		t.Fatalf("GET: %d %q", w.Code, w.Body)
	}
	if len(rec.got) != 1 {
		t.Fatalf("Immich got %d files, want the photo only", len(rec.got))
	}
}

func TestSidecarMatch(t *testing.T) {
	for _, c := range []struct {
		sc, photo string
		ok        bool
	}{
		{"IMG_0001.AAE", "IMG_0001.HEIC", true},
		{"img_0001.aae", "IMG_0001.JPG", true},
		{"IMG_0001.HEIC.xmp", "IMG_0001.HEIC", true},
		{"IMG_O0001.AAE", "IMG_0001.HEIC", true},
		{"IMG_0001.AAE", "IMG_0002.HEIC", false},
		{"IMG_0001.AAE", "IMG_E0001.HEIC", false},
	} {
		if got := sidecarMatch(c.sc, c.photo) > 0; got != c.ok {
			t.Errorf("%s ~ %s = %v", c.sc, c.photo, got)
		}
	}
	if sidecarMatch("IMG_1.AAE", "IMG_1.HEIC") <= sidecarMatch("IMG_1.AAE", "IMG_1.MOV") {
		t.Error("a Live Photo's picture should win over its video")
	}
}

// ---- abrupt shutdown of the whole server: WebDAV and the iPhone app's resumable uploads ----

func nativeServerAt(t *testing.T, dir string) *Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(filepath.Join(dir, "test.db"), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{DataDir: dir, AuthMode: "local", SessionTTL: time.Hour, LibraryDriver: library.DriverNative, LibraryDriverSet: true,
		LibraryDir: filepath.Join(dir, "library"), InboxEnabled: true, Timezone: "UTC", TrashFor: 30 * 24 * time.Hour, WatchAfter: "move", WatchEvery: time.Hour}
	s := New(cfg, st, log, nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

func bigFile(n int) []byte {
	b := jpegOf(nil, 42)
	for len(b) < n {
		b = append(b, byte(len(b)))
	}
	return b
}

// TestServerCrashHelper is the server process that is killed (run by TestBackupSurvivesAbruptShutdown).
func TestServerCrashHelper(t *testing.T) {
	dir := os.Getenv("POCKET_SERVER_CRASH_DIR")
	if dir == "" {
		t.Skip("run by TestBackupSurvivesAbruptShutdown")
	}
	uploadChunk = 1000
	s := nativeServerAt(t, dir)
	_, tok := phone(t, s, "a@example.com")
	ack := func(kind, p string, code int, id string) {
		b, _ := json.Marshal(map[string]any{"kind": kind, "path": p, "code": code, "id": id})
		fmt.Println("ACK " + string(b))
	}
	put := func(p string, body []byte) {
		w := dav(s, "PUT", "/dav"+p, "", "", bytes.NewReader(body), map[string]string{"Authorization": "Bearer " + tok})
		ack("dav", p, w.Code, strings.Trim(w.Header().Get("ETag"), `"`))
	}
	// the iPhone app: small files over WebDAV, a photo and its edits; a sidecar first, then its photo
	put("/iPhone/2026/a1/IMG_0001.JPG", jpegOf(t, 11))
	put("/iPhone/2026/a1/IMG_0001.AAE", []byte("<plist>one</plist>"))
	put("/iPhone/2026/a2/IMG_0002.AAE", []byte("<plist>two</plist>"))
	put("/iPhone/2026/a2/IMG_0002.JPG", jpegOf(t, 12))
	// a big video in pieces: the power goes right after the last piece is on disk
	data := bigFile(4500)
	_, up := startUpload(t, s, tok, "IMG_0003.MOV.jpg", data, "")
	fmt.Println("UPLOAD " + up.ID)
	testHookPiece = func(id string, n int) {
		if n == up.Chunks-1 {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		}
	}
	for n := 0; n < up.Chunks; n++ {
		if w := bearer(s, "PUT", fmt.Sprintf("/api/v1/photos/uploads/%s/%d", up.ID, n), tok, piece(data, n)); w.Code != 202 {
			t.Fatalf("piece %d: %d %s", n, w.Code, w.Body)
		}
	}
	t.Fatal("not killed after the last piece")
}

func TestBackupSurvivesAbruptShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestServerCrashHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "POCKET_SERVER_CRASH_DIR="+dir)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("the helper wasn't killed: %v\n%s", err, out)
	}
	type ackT struct {
		Kind, Path, ID string
		Code           int
	}
	var acks []ackT
	var uploadID string
	for _, line := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(line, "ACK "); ok {
			var a ackT
			_ = json.Unmarshal([]byte(v), &a)
			acks = append(acks, a)
		}
		if v, ok := strings.CutPrefix(line, "UPLOAD "); ok {
			uploadID = v
		}
	}
	if len(acks) != 4 || uploadID == "" {
		t.Fatalf("acks %+v, upload %q\n%s", acks, uploadID, out)
	}
	for _, a := range acks {
		if a.Code != 201 {
			t.Fatalf("not acknowledged: %+v", a)
		}
	}

	// the server starts again: the upload whose pieces all arrived is finished on its own
	old := uploadChunk
	uploadChunk = 1000
	t.Cleanup(func() { uploadChunk = old })
	s := nativeServerAt(t, dir)
	var m *uploadMeta
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if m, err = s.readUpload(uploadID); err == nil && m.Done != nil {
			break
		}
	}
	if m == nil || m.Done == nil {
		t.Fatalf("the upload wasn't finished after the restart: %+v %v", m, err)
	}
	a, _ := s.store.GetUserByEmail(context.Background(), "a@example.com")
	ctx := context.Background()
	// every acknowledged photo is in the library, every sidecar kept with its photo
	photo := map[string]string{}
	for _, x := range acks {
		if strings.HasSuffix(x.Path, ".JPG") {
			photo[x.Path] = x.ID
		}
	}
	for _, x := range acks {
		if !strings.HasSuffix(x.Path, ".AAE") {
			continue
		}
		with, spool := sidecarOf(t, s, a.ID, x.Path)
		want := photo[strings.TrimSuffix(x.Path, ".AAE")+".JPG"]
		if with != want || spool != "" {
			t.Fatalf("%s with %q (want %q), spool %q", x.Path, with, want, spool)
		}
	}

	// back up and restore elsewhere, as pocket-photos backup-begin / restore do; restore-verify finds everything
	snap := filepath.Join(t.TempDir(), "catalog.db")
	if err := s.store.Backup(ctx, snap); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+snap+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	entries, err := native.Manifest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	restored := t.TempDir()
	ids := map[string]bool{}
	sidecars := 0
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(s.cfg.LibraryDir, filepath.FromSlash(e.Path)))
		if err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(filepath.Dir(filepath.Join(restored, filepath.FromSlash(e.Path))), 0o750)
		_ = os.WriteFile(filepath.Join(restored, filepath.FromSlash(e.Path)), b, 0o640)
		ids[e.ID] = true
		if e.Sidecar {
			sidecars++
		}
	}
	problems, err := native.Verify(ctx, restored, entries, nil)
	if err != nil || len(problems) != 0 {
		t.Fatalf("restore-verify: %v %v", problems, err)
	}
	for _, id := range photo {
		if !ids[id] {
			t.Fatalf("acknowledged photo %s isn't in the backup", id)
		}
	}
	if !ids[m.Done.ID] || sidecars != 2 {
		t.Fatalf("the resumable upload %s in the backup: %v; %d sidecars, want 2", m.Done.ID, ids[m.Done.ID], sidecars)
	}
	data := bigFile(4500)
	var sum string
	_ = s.store.DB.QueryRow(`SELECT checksum FROM native_assets WHERE id=?`, m.Done.ID).Scan(&sum)
	if sum != fmt.Sprintf("%x", sha1.Sum(data)) {
		t.Fatal("the resumable upload's bytes differ")
	}
}

// The iPhone app asks for its upload again after a break: when every piece
// is there but it never reached the library, that answer finishes it.
func TestResumableFinishesWhenAskedAgain(t *testing.T) {
	old := uploadChunk
	uploadChunk = 1000
	t.Cleanup(func() { uploadChunk = old })
	s := nativeServer(t)
	_, tok := phone(t, s, "a@example.com")
	data := bigFile(2500)
	_, up := startUpload(t, s, tok, "IMG_0004.MOV.jpg", data, "")
	// the pieces are on disk (as the server left them when it stopped), the finish never ran
	for n := 0; n < up.Chunks; n++ {
		_ = os.WriteFile(filepath.Join(s.uploadDir(up.ID), partName(n)), piece(data, n), 0o600)
	}
	code, again := startUpload(t, s, tok, "IMG_0004.MOV.jpg", data, "")
	if code != 200 || again.Done == nil || again.Done.ID == "" {
		t.Fatalf("asked again: %d %+v", code, again)
	}
	// and GET on an upload in that state does the same
	_, up2 := startUpload(t, s, tok, "IMG_0005.MOV.jpg", bigFile(2600), "")
	for n := 0; n < up2.Chunks; n++ {
		_ = os.WriteFile(filepath.Join(s.uploadDir(up2.ID), partName(n)), piece(bigFile(2600), n), 0o600)
	}
	w := bearer(s, "GET", "/api/v1/photos/uploads/"+up2.ID, tok, nil)
	if !strings.Contains(w.Body.String(), `"done"`) {
		t.Fatalf("GET: %d %s", w.Code, w.Body)
	}
}
