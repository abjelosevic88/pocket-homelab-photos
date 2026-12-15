package native

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

func TestThumbBox(t *testing.T) {
	for _, c := range []struct{ w, h, wantW, wantH int }{
		{1440, 1080, 533, 400}, // landscape: 400 high (it was 250 x 188)
		{1080, 1440, 400, 533}, // portrait
		{1440, 1440, 400, 400},
		{4000, 800, 1000, 200}, // a panorama stops at the long side
		{300, 200, 300, 200},   // never larger than the picture
		{0, 0, 400, 400},
	} {
		if w, h := thumbBox(c.w, c.h); w != c.wantW || h != c.wantH {
			t.Errorf("thumbBox(%d, %d) = %d x %d, want %d x %d", c.w, c.h, w, h, c.wantW, c.wantH)
		}
	}
}

func sizeOf(t *testing.T, file string) (int, int) {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, _, err := image.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	return c.Width, c.Height
}

// A library whose thumbnails are of the old, small kind has them made again
// once from its previews; a photo whose preview is gone gets its picture job.
func TestNativeThumbnailsMadeAgain(t *testing.T) {
	if _, err := exec.LookPath("vipsthumbnail"); err != nil {
		t.Skip("vipsthumbnail is not installed (the image has it: make test-native)")
	}
	e := newEnv(t)
	ctx := context.Background()
	big := func(seed int) []byte {
		img := image.NewRGBA(image.Rect(0, 0, 1600, 1200))
		for y := 0; y < 1200; y++ {
			for x := 0; x < 1600; x++ {
				img.Set(x, y, color.RGBA{uint8(x / 7), uint8(y / 5), uint8(seed * 40), 255})
			}
		}
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, nil); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	one, err := e.a.Upload(ctx, library.Upload{Name: "one.jpg", Body: bytes.NewReader(big(1))})
	if err != nil {
		t.Fatal(err)
	}
	two, err := e.a.Upload(ctx, library.Upload{Name: "two.jpg", Body: bytes.NewReader(big(2))})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	thumb := func(id string) string { return e.svc.abs(thumbPath(e.a.u.ID, id, "thumbnail")) }
	if w, h := sizeOf(t, thumb(one.ID)); w != 533 || h != 400 {
		t.Fatalf("a new thumbnail is %d x %d, want 533 x 400", w, h)
	}
	// as an older version left them: 250 px on the long side, and one photo without its preview
	for _, id := range []string{one.ID, two.ID} {
		if err := e.svc.renderTo(ctx, e.svc.abs(thumbPath(e.a.u.ID, id, "preview")), thumb(id), 250); err != nil {
			t.Fatal(err)
		}
	}
	if w, h := sizeOf(t, thumb(one.ID)); w != 250 || h != 188 {
		t.Fatalf("the old thumbnail is %d x %d, want 250 x 188", w, h)
	}
	if err := os.Remove(e.svc.abs(thumbPath(e.a.u.ID, two.ID, "preview"))); err != nil {
		t.Fatal(err)
	}
	made, done := e.svc.remakeThumbs(ctx)
	if !done || made != 1 {
		t.Fatalf("made %d again (done %v), want 1", made, done)
	}
	if w, h := sizeOf(t, thumb(one.ID)); w != 533 || h != 400 {
		t.Fatalf("made again it is %d x %d, want 533 x 400", w, h)
	}
	var queued int
	if err := e.st.DB.QueryRow(`SELECT COUNT(1) FROM native_jobs WHERE kind='thumbnail' AND asset_id=? AND state='queued'`, two.ID).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("the photo without a preview has %d picture jobs (%v), want 1", queued, err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	if w, h := sizeOf(t, thumb(two.ID)); w != 533 || h != 400 {
		t.Fatalf("its thumbnail is %d x %d after the job, want 533 x 400", w, h)
	}
	// once only
	if err := os.Remove(thumb(one.ID)); err != nil {
		t.Fatal(err)
	}
	if made, done := e.svc.remakeThumbs(ctx); !done || made != 0 {
		t.Fatalf("a second pass made %d (done %v), want none", made, done)
	}
}

// A library kept read-only (the old one after a switch) is left alone, and the pass isn't marked done.
func TestNativeThumbnailsNotMadeAgainWhenQuiet(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.SetQuiet(true)
	if _, done := e.svc.remakeThumbs(ctx); done {
		t.Fatal("a quiet library's pass says it is done")
	}
	e.svc.SetQuiet(false)
	if _, done := e.svc.remakeThumbs(ctx); !done || e.svc.setting(ctx, setThumbsGen) != thumbsGen {
		t.Fatalf("an empty library isn't marked done (%q)", e.svc.setting(ctx, setThumbsGen))
	}
}

// A video opened before its playable copy is made says so, and goes first
// in the queue; one that couldn't be made says why.
func TestNativeVideoStateAndHurry(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.tools.ffmpeg, e.svc.tools.ffprobe = "ffmpeg", "ffprobe" // nothing is run here
	put := func(name, kind string) string {
		id := NewID()
		if _, err := e.st.DB.Exec(`INSERT INTO native_assets(id, owner_id, checksum, path, name, mime, kind, size, sort_at, added_at, status) VALUES(?,?,?,?,?,?,?,1,'2024-01-01T10:00:00','x','ready')`,
			id, e.a.u.ID, id, "originals/"+id, name, "video/mp4", kind); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, mine, pic := put("first.mp4", "video"), put("mine.mp4", "video"), put("pic.jpg", "image")
	for _, id := range []string{first, mine} {
		if err := e.svc.enqueue(ctx, jobVideo, id); err != nil {
			t.Fatal(err)
		}
	}
	next := func() string {
		var id string
		// as runOne picks
		if err := e.st.DB.QueryRow(`SELECT asset_id FROM native_jobs WHERE kind='video' AND state='queued' AND run_after<=? ORDER BY run_after<>'', id LIMIT 1`, e.svc.stamp()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if got := next(); got != first {
		t.Fatalf("the queue starts with %s, want the first video", got)
	}
	st, err := e.a.VideoState(ctx, mine)
	if err != nil || st.State != "preparing" {
		t.Fatalf("state %+v %v, want preparing", st, err)
	}
	if got := next(); got != mine {
		t.Fatalf("after it was opened the queue starts with %s, want the opened video", got)
	}
	if _, err := e.b.VideoState(ctx, mine); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("someone else's video: %v, want not found", err)
	}
	if _, err := e.a.VideoState(ctx, pic); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("a picture: %v, want not found", err)
	}
	if _, err := e.st.DB.Exec(`UPDATE native_jobs SET state='failed', error='ffmpeg: no such filter' WHERE asset_id=?`, mine); err != nil {
		t.Fatal(err)
	}
	if st, err := e.a.VideoState(ctx, mine); err != nil || st.State != "failed" || st.Error != "ffmpeg: no such filter" {
		t.Fatalf("state %+v %v, want failed with the reason", st, err)
	}
	if _, err := e.st.DB.Exec(`UPDATE native_assets SET video_at='2024-01-01T10:00:05Z' WHERE id=?`, mine); err != nil {
		t.Fatal(err)
	}
	if st, err := e.a.VideoState(ctx, mine); err != nil || st.State != "ready" {
		t.Fatalf("state %+v %v, want ready", st, err)
	}
	// without ffmpeg nothing will ever make the copy
	e.svc.tools.ffmpeg = ""
	if st, err := e.a.VideoState(ctx, first); err != nil || st.State != "failed" {
		t.Fatalf("state without ffmpeg %+v %v, want failed", st, err)
	}
}
