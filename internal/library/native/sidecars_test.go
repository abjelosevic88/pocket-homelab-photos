package native

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

func sidecarRows(t *testing.T, e *env, id string) map[string]string {
	t.Helper()
	rows, err := e.st.DB.Query(`SELECT name, path FROM native_sidecars WHERE asset_id=?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, p string
		_ = rows.Scan(&n, &p)
		out[n] = p
	}
	return out
}

// An .aae sent with a photo is kept next to its original, under the
// original's name; it is in the backup manifest and goes with the photo.
func TestSidecarsKeptWithTheirOriginal(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	pic := picture(t, 7)
	up, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0007.JPG", Body: bytes.NewReader(pic)})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := e.svc.get(ctx, e.svc.r, up.ID)
	aae := []byte(`<?xml version="1.0"?><plist><dict><key>adjustmentFormatIdentifier</key><string>com.apple.photo</string></dict></plist>`)
	sc, err := e.a.AddSidecar(ctx, up.ID, "IMG_0007.AAE", bytes.NewReader(aae))
	if err != nil || sc.Same {
		t.Fatalf("add: %+v %v", sc, err)
	}
	want := path.Join(path.Dir(a.Path), "IMG_0007.AAE")
	if got := sidecarRows(t, e, up.ID)["IMG_0007.AAE"]; got != want {
		t.Fatalf("kept at %q, want %q (next to %s)", got, want, a.Path)
	}
	if b, _ := os.ReadFile(filepath.Join(e.svc.Dir(), want)); !bytes.Equal(b, aae) {
		t.Fatal("the sidecar's bytes differ")
	}
	// the same bytes again (a phone retrying): nothing new
	if sc, err := e.a.AddSidecar(ctx, up.ID, "img_0007.aae", bytes.NewReader(aae)); err != nil || !sc.Same {
		t.Fatalf("again: %+v %v", sc, err)
	}
	// an .xmp that names the original in full keeps its whole tail
	if _, err := e.a.AddSidecar(ctx, up.ID, "IMG_0007.JPG.xmp", strings.NewReader("<x:xmpmeta/>")); err != nil {
		t.Fatal(err)
	}
	if got := sidecarRows(t, e, up.ID)["IMG_0007.JPG.xmp"]; path.Base(got) != "IMG_0007.JPG.xmp" {
		t.Fatalf("xmp at %q", got)
	}
	// someone else can't add to a's photo; nothing else is a sidecar
	if _, err := e.b.AddSidecar(ctx, up.ID, "IMG_0007.AAE", bytes.NewReader(aae)); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("b added to a's photo: %v", err)
	}
	if _, err := e.a.AddSidecar(ctx, up.ID, "notes.txt", strings.NewReader("x")); !errors.Is(err, library.ErrInvalid) {
		t.Fatalf("a .txt: %v", err)
	}
	// it reads back
	r, n, err := e.a.OpenSidecar(ctx, up.ID, "IMG_0007.AAE")
	if err != nil || n != int64(len(aae)) {
		t.Fatalf("open: %d %v", n, err)
	}
	got, _ := io.ReadAll(r)
	r.Close()
	if !bytes.Equal(got, aae) {
		t.Fatal("read back differs")
	}

	// a new version while a backup holds: a new file; the old one stays until the hold ends
	h, err := e.svc.BeginHold(ctx, "backup", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(e.svc.Dir(), want)
	v2 := append(bytes.Clone(aae), ' ')
	if _, err := e.a.AddSidecar(ctx, up.ID, "IMG_0007.AAE", bytes.NewReader(v2)); err != nil {
		t.Fatal(err)
	}
	newRel := sidecarRows(t, e, up.ID)["IMG_0007.AAE"]
	if newRel == want {
		t.Fatal("a new version overwrote the old file")
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("the old version went while a backup holds it")
	}
	if _, err := e.svc.EndHold(ctx, h.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the old version stayed after the hold")
	}

	// the manifest lists the sidecars, Verify checks them
	entries, err := Manifest(ctx, e.st.DB)
	if err != nil {
		t.Fatal(err)
	}
	var sidecars int
	for _, x := range entries {
		if x.Sidecar {
			sidecars++
			if x.ID != up.ID {
				t.Fatalf("sidecar %s listed with %s", x.Path, x.ID)
			}
		}
	}
	if len(entries) != 3 || sidecars != 2 {
		t.Fatalf("manifest: %d entries, %d sidecars: %+v", len(entries), sidecars, entries)
	}
	if p, err := Verify(ctx, e.svc.Dir(), entries, nil); err != nil || len(p) != 0 {
		t.Fatalf("verify: %v %v", p, err)
	}
	_ = os.WriteFile(filepath.Join(e.svc.Dir(), newRel), []byte("changed"), 0o640)
	if p, _ := Verify(ctx, e.svc.Dir(), entries, nil); len(p) != 1 || p[0].Path != newRel {
		t.Fatalf("a changed sidecar isn't found: %v", p)
	}

	// deleted for good: the sidecars go with the photo
	if _, err := e.svc.purge(ctx, []string{up.ID}); err != nil {
		t.Fatal(err)
	}
	if files := originals(t, e); len(files) != 0 {
		t.Fatalf("left behind: %v", files)
	}
	var n2 int
	_ = e.st.DB.QueryRow(`SELECT COUNT(1) FROM native_sidecars`).Scan(&n2)
	if n2 != 0 {
		t.Fatalf("%d sidecar rows left", n2)
	}
}

func TestSidecarFileName(t *testing.T) {
	for _, c := range []struct{ orig, name, sc, want string }{
		{"originals/1/2026/12/IMG_0001.HEIC", "IMG_0001.HEIC", "IMG_0001.AAE", "IMG_0001.AAE"},
		{"originals/1/2026/12/IMG_0001+1.HEIC", "IMG_0001.HEIC", "IMG_0001.AAE", "IMG_0001+1.AAE"},
		{"originals/1/2026/12/IMG_0001.HEIC", "IMG_0001.HEIC", "img_0001.heic.xmp", "IMG_0001.HEIC.xmp"},
		{"originals/1/2026/12/IMG_0001.HEIC", "IMG_0001.HEIC", "IMG_O0001.AAE", "IMG_0001.AAE"},
	} {
		if got := sidecarFile(c.orig, c.name, c.sc); got != c.want {
			t.Errorf("%s + %s = %s, want %s", c.orig, c.sc, got, c.want)
		}
	}
}

// What the phone is told is on disk when the answer leaves: uploads commit
// with synchronous=FULL, the rest of the app keeps NORMAL.
func TestUploadsCommitDurably(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var during int
	err := store.Durably(ctx, e.st.DB, func(c *sql.Conn) error {
		var err error
		during, err = store.Synchronous(ctx, c)
		return err
	})
	if err != nil || during != 2 {
		t.Fatalf("synchronous inside Durably = %d (%v), want 2 (FULL)", during, err)
	}
	if _, err := e.a.Upload(ctx, library.Upload{Name: "x.jpg", Body: bytes.NewReader(picture(t, 9))}); err != nil {
		t.Fatal(err)
	}
	c, _ := e.st.DB.Conn(ctx)
	after, _ := store.Synchronous(ctx, c)
	c.Close()
	if after != 1 {
		t.Fatalf("synchronous after = %d, want 1 (NORMAL) again", after)
	}
}

// ---- abrupt shutdown: the process is killed (SIGKILL) at points of an upload ----

// TestCrashHelper is the process that is killed (run by TestUploadSurvivesAbruptShutdown).
func TestCrashHelper(t *testing.T) {
	dir, at := os.Getenv("POCKET_CRASH_DIR"), os.Getenv("POCKET_CRASH_AT")
	if dir == "" {
		t.Skip("run by TestUploadSurvivesAbruptShutdown")
	}
	e := envAt(t, dir)
	kill := func(string) { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL) }
	switch at {
	case "placed":
		testHookPlaced = kill
	case "committed":
		testHookCommitted = kill
	}
	ctx := context.Background()
	up, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0100.JPG", Body: bytes.NewReader(picture(t, 100))})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.a.AddSidecar(ctx, up.ID, "IMG_0100.AAE", strings.NewReader("<plist>edits</plist>"))
	if err != nil {
		t.Fatal(err)
	}
	// acknowledged: what a phone would be told, then the power goes
	b, _ := json.Marshal(map[string]string{"id": up.ID})
	fmt.Println("ACK " + string(b))
	kill("")
}

func envAt(t *testing.T, dir string) *env {
	t.Helper()
	log := testLog()
	st, err := store.Open(filepath.Join(dir, "photos.db"), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.GetUserByEmail(ctx, "a@example.com"); err != nil {
		if err := st.CreateUser(ctx, &store.User{Email: "a@example.com", Name: "a", Role: "member"}); err != nil {
			t.Fatal(err)
		}
	}
	svc, err := Open(Options{Dir: filepath.Join(dir, "library"), W: st.DB, R: st.Read, Log: log, Timezone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	ua, _ := st.GetUserByEmail(ctx, "a@example.com")
	return &env{st: st, svc: svc, dir: dir, a: svc.For(User{ID: ua.ID, Email: ua.Email})}
}

func TestUploadSurvivesAbruptShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	for _, at := range []string{"placed", "committed", "acknowledged"} {
		t.Run(at, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$", "-test.count=1")
			cmd.Env = append(os.Environ(), "POCKET_CRASH_DIR="+dir, "POCKET_CRASH_AT="+at)
			out, err := cmd.CombinedOutput()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("the helper wasn't killed: %v\n%s", err, out)
			}
			var ack struct{ ID string }
			if i := bytes.Index(out, []byte("ACK ")); i >= 0 {
				line := out[i+4:]
				if j := bytes.IndexByte(line, '\n'); j >= 0 {
					line = line[:j]
				}
				_ = json.Unmarshal(line, &ack)
			}
			// the app starts again
			e := envAt(t, dir)
			ctx := context.Background()
			entries, err := Manifest(ctx, e.st.DB)
			if err != nil {
				t.Fatal(err)
			}
			// whatever the catalog lists is there, whole
			if p, err := Verify(ctx, e.svc.Dir(), entries, nil); err != nil || len(p) != 0 {
				t.Fatalf("after the crash: %v %v", p, err)
			}
			switch at {
			case "placed": // killed before the commit: not acknowledged, not in the catalog
				if ack.ID != "" || len(entries) != 0 {
					t.Fatalf("ack %q, %d entries", ack.ID, len(entries))
				}
			case "committed": // in the catalog, the phone wasn't told: its retry is the photo there
				if len(entries) != 1 {
					t.Fatalf("%d entries, want the photo", len(entries))
				}
			case "acknowledged": // everything acknowledged is there: the photo and its sidecar
				if ack.ID == "" || len(entries) != 2 || entries[0].ID != ack.ID || entries[1].ID != ack.ID {
					t.Fatalf("ack %q, entries %+v", ack.ID, entries)
				}
			}
			// the phone sends it again: one photo, whatever happened
			up, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0100.JPG", Body: bytes.NewReader(picture(t, 100))})
			if err != nil {
				t.Fatal(err)
			}
			if at != "placed" && !up.Duplicate {
				t.Fatal("the retry made a second photo")
			}
			if n := count(t, e, "1=1"); n != 1 {
				t.Fatalf("%d photos after the retry", n)
			}
		})
	}
}

func testLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
