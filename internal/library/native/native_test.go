package native

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

type env struct {
	st  *store.Store
	svc *Service
	dir string
	a   *Lib
	b   *Lib
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(filepath.Join(dir, "photos.db"), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	for _, e := range []string{"a@example.com", "b@example.com"} {
		if err := st.CreateUser(ctx, &store.User{Email: e, Name: e, Role: "member"}); err != nil {
			t.Fatal(err)
		}
	}
	svc, err := Open(Options{Dir: filepath.Join(dir, "library"), W: st.DB, R: st.Read, Log: log, Timezone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	ua, _ := st.GetUserByEmail(ctx, "a@example.com")
	ub, _ := st.GetUserByEmail(ctx, "b@example.com")
	return &env{st: st, svc: svc, dir: dir, a: svc.For(User{ID: ua.ID, Email: ua.Email}), b: svc.For(User{ID: ub.ID, Email: ub.Email})}
}

// picture is a small JPEG that differs by seed.
func picture(t testing.TB, seed int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{uint8(seed * 37), uint8(x * 4), uint8(y * 5), 255})
		}
	}
	img.Set(seed%64, (seed/64)%48, color.RGBA{uint8(seed), uint8(seed >> 8), uint8(seed >> 16), 255})
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func originals(t *testing.T, e *env) []string {
	var out []string
	_ = filepath.WalkDir(filepath.Join(e.svc.Dir(), "originals"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func count(t *testing.T, e *env, where string, args ...any) int {
	var n int
	if err := e.st.DB.QueryRow(`SELECT COUNT(1) FROM native_assets WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUploadKeepsOneOriginalPerPerson(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	pic := picture(t, 1)
	first, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0001.JPG", Body: bytes.NewReader(pic)})
	if err != nil || first.Duplicate {
		t.Fatalf("first upload: %+v %v", first, err)
	}
	again, err := e.a.Upload(ctx, library.Upload{Name: "copy of IMG_0001.JPG", Body: bytes.NewReader(pic)})
	if err != nil || !again.Duplicate || again.ID != first.ID {
		t.Fatalf("second upload: %+v %v (want duplicate of %s)", again, err, first.ID)
	}
	// someone else's library is their own: the same bytes are a new photo for b
	other, err := e.b.Upload(ctx, library.Upload{Name: "IMG_0001.JPG", Body: bytes.NewReader(pic)})
	if err != nil || other.Duplicate || other.ID == first.ID {
		t.Fatalf("b's upload: %+v %v", other, err)
	}
	if n := len(originals(t, e)); n != 2 {
		t.Fatalf("%d originals on disk, want 2", n)
	}
	// a published ID that comes with a duplicate opens the photo already there
	published := NewID()
	dup, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0001.JPG", Body: bytes.NewReader(pic), ID: published})
	if err != nil || dup.ID != first.ID || !dup.Duplicate {
		t.Fatalf("upload with a published ID: %+v %v", dup, err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := e.a.Asset(ctx, published)
	if err != nil || got.ID != first.ID {
		t.Fatalf("the published ID opens %v %v, want %s", got, err, first.ID)
	}
	// a new photo with a published ID keeps it
	keep := NewID()
	kept, err := e.a.Upload(ctx, library.Upload{Name: "moved.jpg", Body: bytes.NewReader(picture(t, 2)), ID: keep})
	if err != nil || kept.ID != keep {
		t.Fatalf("a new photo with a published ID: %+v %v", kept, err)
	}
	// b can't see a's photos
	if _, err := e.b.Asset(ctx, first.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("b reads a's photo: %v", err)
	}
	if _, err := e.b.Media(ctx, first.ID, library.MediaOriginal, library.MediaOptions{}); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("b reads a's original: %v", err)
	}
}

// cutReader sends part of a file and then fails, as a phone losing its connection.
type cutReader struct {
	b []byte
	n int
}

func (c *cutReader) Read(p []byte) (int, error) {
	if c.n >= len(c.b)/2 {
		return 0, io.ErrUnexpectedEOF
	}
	k := copy(p, c.b[c.n:len(c.b)/2])
	c.n += k
	return k, nil
}

func TestCutOffUploadLeavesNothing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	pic := picture(t, 3)
	if _, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0003.JPG", Body: &cutReader{b: pic}}); !errors.Is(err, library.ErrInvalid) {
		t.Fatalf("cut-off upload: %v", err)
	}
	if n := count(t, e, "1"); n != 0 {
		t.Fatalf("%d assets after a cut-off upload", n)
	}
	if n := len(originals(t, e)); n != 0 {
		t.Fatalf("%d originals after a cut-off upload", n)
	}
	left, _ := os.ReadDir(filepath.Join(e.svc.Dir(), ".incoming"))
	if len(left) != 0 {
		t.Fatalf("%d files left in .incoming", len(left))
	}
	// the retry is the photo
	up, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0003.JPG", Body: bytes.NewReader(pic)})
	if err != nil || up.Duplicate {
		t.Fatalf("retry: %+v %v", up, err)
	}
	if n := count(t, e, "1"); n != 1 {
		t.Fatalf("%d assets after the retry", n)
	}
}

// Phones retry while an upload is still being taken in, and two apps back up the same roll.
func TestSameFileAtOnceIsOnePhoto(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	var dups, news atomic.Int32
	ids := make(chan string, 64)
	for p := 0; p < 4; p++ {
		pic := picture(t, 100+p)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				up, err := e.a.Upload(ctx, library.Upload{Name: fmt.Sprintf("IMG_%04d.JPG", p), Body: bytes.NewReader(pic)})
				if err != nil {
					t.Error(err)
					return
				}
				if up.Duplicate {
					dups.Add(1)
				} else {
					news.Add(1)
				}
				ids <- up.ID
			}()
		}
	}
	wg.Wait()
	close(ids)
	distinct := map[string]bool{}
	for id := range ids {
		distinct[id] = true
	}
	if news.Load() != 4 || dups.Load() != 28 || len(distinct) != 4 {
		t.Fatalf("new %d, duplicates %d, ids %d; want 4, 28, 4", news.Load(), dups.Load(), len(distinct))
	}
	if n := len(originals(t, e)); n != 4 {
		t.Fatalf("%d originals on disk, want 4", n)
	}
}

func TestSniffRefusesWhatIsNotAPhoto(t *testing.T) {
	e := newEnv(t)
	_, err := e.a.Upload(context.Background(), library.Upload{Name: "notes.txt", Body: strings.NewReader("hello, not a photo")})
	if !errors.Is(err, library.ErrInvalid) {
		t.Fatalf("a text file: %v", err)
	}
	for _, c := range []struct {
		head       []byte
		name, mime string
	}{
		{[]byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00"), "IMG_1.HEIC", "image/heic"},
		{[]byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00"), "IMG_1.MOV", "video/quicktime"},
		{[]byte("\x00\x00\x00\x18ftypisom\x00\x00\x00\x00"), "PXL.mp4", "video/mp4"},
		{[]byte("II*\x00\x08\x00\x00\x00"), "DSC_1.NEF", "image/x-nikon-nef"},
		{[]byte("II*\x00\x08\x00\x00\x00"), "IMG_1.DNG", "image/x-adobe-dng"},
		{[]byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00"), "photo.jpg", "image/heic"}, // the bytes win over a wrong name
	} {
		mime, _, ok := sniff(c.head, c.name)
		if !ok || mime != c.mime {
			t.Errorf("%s: %q %v, want %q", c.name, mime, ok, c.mime)
		}
	}
}

func TestTrashAndBackupHold(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	up, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0009.JPG", Body: bytes.NewReader(picture(t, 9))})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ := e.svc.get(ctx, e.st.DB, up.ID)
	file := e.svc.abs(a.Path)
	if err := e.a.Trash(ctx, []string{up.ID}, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.a.Asset(ctx, up.ID); got == nil || !got.Trashed {
		t.Fatal("not in Recently deleted")
	}
	if err := e.b.Trash(ctx, []string{up.ID}, true); err == nil {
		t.Fatal("b deleted a's photo")
	}
	h, err := e.svc.BeginHold(ctx, "test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = e.st.DB.Exec(`UPDATE native_assets SET trashed_at=? WHERE id=?`, time.Now().Add(-31*24*time.Hour).UTC().Format(time.RFC3339Nano), up.ID)
	n, err := e.svc.EmptyTrash(ctx)
	if err != nil || n != 1 {
		t.Fatalf("empty trash: %d %v", n, err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("the original went while a backup hold was open: %v", err)
	}
	if count(t, e, "id=?", up.ID) != 0 {
		t.Fatal("still in the catalog")
	}
	if _, err := e.svc.EndHold(ctx, h.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the original is still there after the hold: %v", err)
	}
}

// A backup taken while photos arrive and the trash is emptied restores with every checksum matching.
func TestBackupDuringIngestAndTrashRestores(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for i := 0; i < 40; i++ {
		if _, err := e.a.Upload(ctx, library.Upload{Name: fmt.Sprintf("old_%d.jpg", i), Body: bytes.NewReader(picture(t, 1000+i))}); err != nil {
			t.Fatal(err)
		}
	}
	// half of them in Recently deleted for long enough to go
	rows, _ := e.st.DB.Query(`SELECT id FROM native_assets ORDER BY id LIMIT 20`)
	var trash []string
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		trash = append(trash, id)
	}
	rows.Close()
	if err := e.a.Trash(ctx, trash, false); err != nil {
		t.Fatal(err)
	}
	_, _ = e.st.DB.Exec(`UPDATE native_assets SET trashed_at=? WHERE trashed_at IS NOT NULL`, time.Now().Add(-40*24*time.Hour).UTC().Format(time.RFC3339Nano))

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // photos keep arriving
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_, _ = e.b.Upload(ctx, library.Upload{Name: fmt.Sprintf("new_%d.jpg", i), Body: bytes.NewReader(picture(t, 5000+i))})
		}
	}()
	go func() { // the trash is emptied, photos deleted for good, over and over
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_, _ = e.svc.EmptyTrash(ctx)
			var id string
			if e.st.DB.QueryRow(`SELECT id FROM native_assets WHERE owner_id=? ORDER BY random() LIMIT 1`, e.b.u.ID).Scan(&id) == nil {
				_ = e.b.Trash(ctx, []string{id}, true)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(50 * time.Millisecond)

	// the backup: a hold, a snapshot, then the files (slowly, while everything goes on)
	h, err := e.svc.BeginHold(ctx, "backup", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(e.dir, "snapshot.db")
	if err := e.st.Backup(ctx, snap); err != nil {
		t.Fatal(err)
	}
	sdb, err := sql.Open("sqlite", "file:"+snap+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer sdb.Close()
	entries, err := Manifest(ctx, sdb)
	if err != nil || len(entries) == 0 {
		t.Fatalf("manifest: %d %v", len(entries), err)
	}
	time.Sleep(100 * time.Millisecond) // deletions happen meanwhile
	restored := filepath.Join(e.dir, "restored")
	for _, en := range entries {
		src := filepath.Join(e.svc.Dir(), en.Path)
		dst := filepath.Join(restored, en.Path)
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("an original the snapshot refers to went during the backup: %v", err)
		}
		_ = os.WriteFile(dst, b, 0o644)
	}
	if _, err := e.svc.EndHold(ctx, h.ID, ""); err != nil {
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()

	problems, err := Verify(ctx, restored, entries, nil)
	if err != nil || len(problems) > 0 {
		t.Fatalf("restore: %v %+v", err, problems)
	}
	var deferred int
	_ = e.st.DB.QueryRow(`SELECT COUNT(1) FROM native_deferred_deletes`).Scan(&deferred)
	if deferred != 0 {
		t.Fatalf("%d deletions still waiting after the hold", deferred)
	}
	t.Logf("%d originals in the backup, all matching", len(entries))
}

func TestPicturesAndLivePhotos(t *testing.T) {
	for _, tool := range []string{"vipsthumbnail", "ffmpeg", "ffprobe", "exiftool"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed (the image has it: make test-native)")
		}
	}
	e := newEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	// a picture and a 2-second clip with the same name: a Live Photo sent as two files
	if err := os.WriteFile(filepath.Join(dir, "IMG_0042.JPG"), picture(t, 42), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("exiftool", "-overwrite_original", "-DateTimeOriginal=2024:06:14 18:20:00", "-OffsetTimeOriginal=+02:00", filepath.Join(dir, "IMG_0042.JPG"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("exiftool: %v %s", err, out)
	}
	clip := filepath.Join(dir, "IMG_0042.MOV")
	cmd = exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=15", "-t", "2", "-c:v", "libx265", "-tag:v", "hvc1",
		"-metadata", "creation_time=2024-06-14T16:20:01Z", "-y", clip)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	vid, _ := os.ReadFile(clip)
	pic, _ := os.ReadFile(filepath.Join(dir, "IMG_0042.JPG"))
	// the video first, then the picture: the pair is found either way
	v, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0042.MOV", Body: bytes.NewReader(vid)})
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.a.Upload(ctx, library.Upload{Name: "IMG_0042.JPG", Body: bytes.NewReader(pic)})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := e.a.Asset(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LiveVideoID != v.ID {
		t.Fatalf("live video %q, want %q", got.LiveVideoID, v.ID)
	}
	if got.TakenAt != "2024-06-14T18:20:00" || got.Taken != "2024-06-14T18:20:00+02:00" {
		t.Fatalf("taken %q %q", got.TakenAt, got.Taken)
	}
	if got.Thumbhash == "" {
		t.Fatal("no thumbhash")
	}
	page, _ := e.a.Search(ctx, library.Query{})
	if len(page.Items) != 1 || page.Items[0].ID != p.ID {
		t.Fatalf("the timeline shows %d items, want only the picture", len(page.Items))
	}
	for _, k := range []library.MediaKind{library.MediaThumbnail, library.MediaPreview, library.MediaFullsize, library.MediaOriginal} {
		m, err := e.a.Media(ctx, p.ID, k, library.MediaOptions{})
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		m.Body.Close()
	}
	m, err := e.a.Media(ctx, v.ID, library.MediaVideo, library.MediaOptions{})
	if err != nil {
		t.Fatal(err)
	}
	m.Body.Close()
	va, _ := e.svc.get(ctx, e.st.DB, v.ID)
	if va.Encoded == "" || va.VideoCodec != "hevc" {
		t.Fatalf("HEVC clip: encoded %q codec %q (want a playable copy)", va.Encoded, va.VideoCodec)
	}
	// deleting the picture takes its video with it
	if err := e.a.Trash(ctx, []string{p.ID}, true); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e, "1"); n != 0 {
		t.Fatalf("%d assets left", n)
	}
}

func TestThumbhash(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for y := 0; y < 30; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{200, uint8(x * 6), 50, 255})
		}
	}
	h := encodeThumbhash(img)
	if len(h) < 20 || len(h) > 60 {
		t.Fatalf("thumbhash %q", h)
	}
}

func TestMotionPhotoIsFound(t *testing.T) {
	pic := picture(t, 7)
	mp4 := append([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2"), bytes.Repeat([]byte{1}, 4000)...)
	f := append(append([]byte{}, pic...), mp4...)
	if got := findMP4(bytes.NewReader(f), int64(len(f))); got != int64(len(pic)) {
		t.Fatalf("found at %d, want %d", got, len(pic))
	}
	if got := findMP4(bytes.NewReader(pic), int64(len(pic))); got != -1 {
		t.Fatalf("a plain JPEG: %d", got)
	}
}
