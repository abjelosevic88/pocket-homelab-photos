package native

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

func linkEnv(t *testing.T) *env {
	e := newEnv(t)
	e.svc.linkKey = bytes.Repeat([]byte{7}, 32)
	e.svc.shareURL = "https://photos.example"
	return e
}

func put(t *testing.T, e *env, l *Lib, seed int) string {
	t.Helper()
	u, err := l.Upload(context.Background(), library.Upload{Name: "p.jpg", Body: bytes.NewReader(picture(t, seed))})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func tokenOf(t *testing.T, l library.SharedLink) string {
	t.Helper()
	i := strings.LastIndex(l.URL, "/s/")
	if i < 0 || !strings.HasPrefix(l.URL, "https://photos.example/s/") {
		t.Fatalf("link address %q", l.URL)
	}
	return l.URL[i+3:]
}

func future(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }

func TestSharedLinksOpenOnlyWhatTheyShare(t *testing.T) {
	e := linkEnv(t)
	ctx := context.Background()
	p1, p2, p3 := put(t, e, e.a, 1), put(t, e, e.a, 2), put(t, e, e.a, 3)
	theirs := put(t, e, e.b, 4)

	// a link must expire, within a year
	for _, exp := range []string{"", "yesterday", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), future(400 * 24 * time.Hour)} {
		if _, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: []string{p1}, ExpiresAt: exp}); !errors.Is(err, library.ErrInvalid) {
			t.Fatalf("expiry %q: %v, want invalid", exp, err)
		}
	}
	// only your own photos, and only your own albums
	if _, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: []string{theirs}, ExpiresAt: future(time.Hour)}); err == nil {
		t.Fatal("shared someone else's photo")
	}
	alb, err := e.b.CreateAlbum(ctx, "B's", []string{theirs})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{AlbumID: alb.ID, ExpiresAt: future(time.Hour)}); err == nil {
		t.Fatal("shared someone else's album")
	}

	link, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: []string{p2, p1}, ExpiresAt: future(time.Hour), Label: "Two"})
	if err != nil {
		t.Fatal(err)
	}
	if link.Kind != "photos" || len(link.IDs) != 2 || link.IDs[0] != p2 || link.Protected || link.AllowDownload {
		t.Fatalf("link %+v", link)
	}
	tok := tokenOf(t, *link)
	if len(tok) != 43 {
		t.Fatalf("key %q", tok)
	}
	// the key isn't in the database
	if n := countRows(t, e, `SELECT COUNT(1) FROM native_links WHERE nonce LIKE ? OR id LIKE ?`, "%"+tok+"%", "%"+tok+"%"); n != 0 {
		t.Fatal("the key is stored")
	}
	sh, err := e.svc.OpenShare(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	items, total, err := e.svc.ShareAssets(ctx, sh, 0, 50)
	if err != nil || total != 2 || items[0].ID != p2 || items[1].ID != p1 {
		t.Fatalf("items %v total %d err %v", items, total, err)
	}
	if items[0].Name != "" || items[0].TakenAt != "" || items[0].Place != nil {
		t.Fatalf("details shown without show_metadata: %+v", items[0])
	}
	if _, err := e.svc.ShareMedia(ctx, sh, p1, library.MediaThumbnail); err != nil {
		t.Fatalf("thumbnail: %v", err)
	}
	// not in the link, someone else's, or the original without downloads: not found
	for _, c := range []struct {
		id   string
		kind library.MediaKind
	}{{p3, library.MediaThumbnail}, {theirs, library.MediaPreview}, {p1, library.MediaOriginal}, {p1, library.MediaVideo}} {
		if _, err := e.svc.ShareMedia(ctx, sh, c.id, c.kind); !errors.Is(err, library.ErrNotFound) {
			t.Fatalf("%s %s: %v, want not found", c.id, c.kind, err)
		}
	}
	if _, err := e.svc.ShareDownload(ctx, sh); !errors.Is(err, library.ErrNotFound) {
		t.Fatal("download without allow_download")
	}

	// a forged or changed key opens nothing
	raw, _ := base64.RawURLEncoding.DecodeString(tok)
	for i := range []int{0, 20, 31} {
		bad := append([]byte(nil), raw...)
		bad[[]int{0, 20, 31}[i]] ^= 1
		if _, err := e.svc.OpenShare(ctx, base64.RawURLEncoding.EncodeToString(bad)); !errors.Is(err, library.ErrNotFound) {
			t.Fatalf("forged key %d opened the link", i)
		}
	}
	for _, bad := range []string{"", "x", tok + "A", strings.Repeat("A", 43), tok[:42] + "!"} {
		if _, err := e.svc.OpenShare(ctx, bad); !errors.Is(err, library.ErrNotFound) {
			t.Fatalf("key %q: %v", bad, err)
		}
	}
	// another secret key: the same link doesn't open
	key := e.svc.linkKey
	e.svc.linkKey = bytes.Repeat([]byte{8}, 32)
	if _, err := e.svc.OpenShare(ctx, tok); !errors.Is(err, library.ErrNotFound) {
		t.Fatal("opened with another server key")
	}
	e.svc.linkKey = key

	// a photo put in the trash leaves the link at once
	if err := e.a.Trash(ctx, []string{p1}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ShareMedia(ctx, sh, p1, library.MediaThumbnail); !errors.Is(err, library.ErrNotFound) {
		t.Fatal("a photo in the trash is still shared")
	}
	if _, total, _ := e.svc.ShareAssets(ctx, sh, 0, 50); total != 1 {
		t.Fatalf("%d after trash, want 1", total)
	}

	// expired: gone
	now := e.svc.now
	e.svc.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := e.svc.OpenShare(ctx, tok); !errors.Is(err, library.ErrNotFound) {
		t.Fatal("an expired link opens")
	}
	e.svc.now = now

	// only its owner revokes it; then it is gone at once
	if err := e.b.DeleteSharedLink(ctx, link.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("someone else revoked it: %v", err)
	}
	if list, _ := e.b.SharedLinks(ctx); len(list) != 0 {
		t.Fatal("someone else lists the link")
	}
	if err := e.a.DeleteSharedLink(ctx, link.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.OpenShare(ctx, tok); !errors.Is(err, library.ErrNotFound) {
		t.Fatal("a revoked link opens")
	}
}

func TestAlbumLinkFollowsTheAlbum(t *testing.T) {
	e := linkEnv(t)
	ctx := context.Background()
	p1, p2 := put(t, e, e.a, 1), put(t, e, e.a, 2)
	alb, err := e.a.CreateAlbum(ctx, "Trip", []string{p1})
	if err != nil {
		t.Fatal(err)
	}
	link, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{AlbumID: alb.ID, ExpiresAt: future(24 * time.Hour), AllowDownload: true, ShowMetadata: true, Password: "open sesame"})
	if err != nil {
		t.Fatal(err)
	}
	if !link.Protected || link.AlbumName != "Trip" {
		t.Fatalf("link %+v", link)
	}
	sh, err := e.svc.OpenShare(ctx, tokenOf(t, *link))
	if err != nil {
		t.Fatal(err)
	}
	if sh.Title() != "Trip" || !sh.Protected() {
		t.Fatalf("share %+v", sh)
	}
	if e.svc.CheckPassword(sh, "wrong") || !e.svc.CheckPassword(sh, "open sesame") {
		t.Fatal("password check")
	}
	unlock := e.svc.UnlockToken(sh, time.Now().Add(time.Hour))
	if !e.svc.Unlocked(sh, unlock) || e.svc.Unlocked(sh, unlock+"x") || e.svc.Unlocked(sh, "") {
		t.Fatal("unlock token")
	}
	if e.svc.Unlocked(sh, e.svc.UnlockToken(sh, time.Now().Add(-time.Second))) {
		t.Fatal("an old unlock token works")
	}
	// a photo added later is in the link; one taken out isn't
	if _, err := e.a.AddToAlbum(ctx, alb.ID, []string{p2}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ShareMedia(ctx, sh, p2, library.MediaOriginal); err != nil {
		t.Fatalf("original with downloads on: %v", err)
	}
	if _, err := e.a.RemoveFromAlbum(ctx, alb.ID, []string{p1}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ShareMedia(ctx, sh, p1, library.MediaThumbnail); !errors.Is(err, library.ErrNotFound) {
		t.Fatal("a photo taken out of the album is still shared")
	}
	cur, prev, next, err := e.svc.ShareAsset(ctx, sh, p2)
	if err != nil || prev != "" || next != "" || cur.ID != p2 {
		t.Fatalf("asset %v %q %q %v", cur.ID, prev, next, err)
	}
	m, err := e.svc.ShareDownload(ctx, sh)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(m.Body); len(b) < 100 || string(b[:2]) != "PK" {
		t.Fatal("not a ZIP")
	}
	// deleting the album ends the link
	if err := e.a.DeleteAlbum(ctx, alb.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.OpenShare(ctx, tokenOf(t, *link)); !errors.Is(err, library.ErrNotFound) {
		t.Fatal("the link outlives its album")
	}
}

// A photo someone may only look at (a viewer of their album) can be put in
// one's own album, but a link to that album never publishes it.
func TestAlbumLinkShowsOnlyTheOwnersPhotos(t *testing.T) {
	e := linkEnv(t)
	ctx := context.Background()
	mine, theirs := put(t, e, e.a, 1), put(t, e, e.b, 2)
	shared, err := e.b.CreateAlbum(ctx, "B's", []string{theirs})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.ShareAlbum(ctx, shared.ID, library.MemberInput{Email: "a@example.com", Role: "viewer"}); err != nil {
		t.Fatal(err)
	}
	alb, err := e.a.CreateAlbum(ctx, "A's", []string{mine})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.AddToAlbum(ctx, alb.ID, []string{theirs}); err != nil {
		t.Skipf("can't add a photo one may only see: %v", err)
	}
	link, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{AlbumID: alb.ID, ExpiresAt: future(time.Hour), AllowDownload: true, ShowMetadata: true})
	if err != nil {
		t.Fatal(err)
	}
	sh, err := e.svc.OpenShare(ctx, tokenOf(t, *link))
	if err != nil {
		t.Fatal(err)
	}
	items, total, _ := e.svc.ShareAssets(ctx, sh, 0, 50)
	if total != 1 || items[0].ID != mine {
		t.Fatalf("the link shows %d photos (%v), want only A's own", total, items)
	}
	for _, k := range []library.MediaKind{library.MediaThumbnail, library.MediaPreview, library.MediaOriginal} {
		if _, err := e.svc.ShareMedia(ctx, sh, theirs, k); !errors.Is(err, library.ErrNotFound) {
			t.Fatalf("%s of B's photo through A's link: %v", k, err)
		}
	}
	if _, _, _, err := e.svc.ShareAsset(ctx, sh, theirs); !errors.Is(err, library.ErrNotFound) {
		t.Fatal("B's photo page through A's link")
	}
	m, _ := e.svc.ShareDownload(ctx, sh)
	b, _ := io.ReadAll(m.Body)
	if bytes.Count(b, []byte("PK\x01\x02")) != 1 {
		t.Fatalf("the ZIP has %d files, want 1", bytes.Count(b, []byte("PK\x01\x02")))
	}
}

func TestNoLinksWithoutKeyOrAddress(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := put(t, e, e.a, 1)
	if _, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: []string{p}, ExpiresAt: future(time.Hour)}); !errors.Is(err, library.ErrNotSupported) {
		t.Fatalf("%v, want not supported", err)
	}
	f, _ := e.a.Features(ctx)
	if f.Features["shared_links"].Status != "unsupported" {
		t.Fatalf("feature %+v", f.Features["shared_links"])
	}
}

func countRows(t *testing.T, e *env, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.st.DB.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPlanEdits(t *testing.T) {
	E := func(op string, v ...int) library.Edit {
		e := library.Edit{Op: op}
		switch op {
		case "crop":
			e.X, e.Y, e.Width, e.Height = v[0], v[1], v[2], v[3]
		case "rotate":
			e.Angle = v[0]
		}
		return e
	}
	w, h, plan, err := planEdits(400, 300, []library.Edit{E("crop", 10, 20, 200, 100), E("rotate", -90), {Op: "mirror"}})
	if err != nil || w != 100 || h != 200 || len(plan) != 3 || plan[1].Angle != 270 || plan[2].Axis != "horizontal" {
		t.Fatalf("%d %d %+v %v", w, h, plan, err)
	}
	if _, _, plan, _ := planEdits(400, 300, []library.Edit{E("rotate", 360), E("crop", 0, 0, 400, 300)}); len(plan) != 0 {
		t.Fatalf("no-op edits kept: %+v", plan)
	}
	for _, bad := range [][]library.Edit{
		{E("crop", 300, 0, 200, 100)}, {E("crop", -1, 0, 10, 10)}, {E("crop", 0, 0, 0, 10)},
		{E("rotate", 45)}, {{Op: "mirror", Axis: "diagonal"}}, {{Op: "blur"}},
		{E("rotate", 90), E("crop", 0, 0, 400, 300)},                                   // after turning, the photo is 300×400
		{E("crop", 1, 1, math.MaxInt, math.MaxInt)}, {E("crop", math.MaxInt, 0, 1, 1)}, // nothing overflows
	} {
		if _, _, _, err := planEdits(400, 300, bad); !errors.Is(err, library.ErrInvalid) {
			t.Fatalf("%+v: %v, want invalid", bad, err)
		}
	}
	if _, _, _, err := planEdits(0, 0, []library.Edit{E("crop", 0, 0, 1, 1)}); !errors.Is(err, library.ErrInvalid) {
		t.Fatal("cropped without a size")
	}
}

// TestEditsAreReversible needs libvips (make test-native).
func TestEditsAreReversible(t *testing.T) {
	for _, tool := range []string{"vipsthumbnail", "vips", "vipsheader"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed (the image has it: make test-native)")
		}
	}
	e := linkEnv(t)
	ctx := context.Background()
	id := put(t, e, e.a, 5) // 64×48
	before, _ := e.a.Asset(ctx, id)
	orig, _ := e.svc.get(ctx, e.st.DB, id)
	sum := orig.Checksum
	if err := e.a.SetEdits(ctx, id, []library.Edit{{Op: "crop", X: 4, Y: 4, Width: 40, Height: 30}, {Op: "rotate", Angle: 90}, {Op: "mirror", Axis: "vertical"}}); err != nil {
		t.Fatal(err)
	}
	got, _ := e.a.Asset(ctx, id)
	if !got.Edited || got.Width != 30 || got.Height != 40 || got.Thumbhash == "" || got.Thumbhash == before.Thumbhash {
		t.Fatalf("after edits: edited %v %dx%d hash %q (was %q)", got.Edited, got.Width, got.Height, got.Thumbhash, before.Thumbhash)
	}
	if ed, _ := e.a.Edits(ctx, id); len(ed) != 3 {
		t.Fatalf("edits %+v", ed)
	}
	// the edited pictures have the new shape; the unedited and the original are as they were
	size := func(kind library.MediaKind, edited bool) (int, int) {
		m, err := e.a.Media(ctx, id, kind, library.MediaOptions{Edited: edited})
		if err != nil {
			t.Fatalf("%s edited=%v: %v", kind, edited, err)
		}
		defer m.Body.Close()
		w, h, err := e.svc.vipsSize(ctx, fileOf(m))
		if err != nil {
			t.Fatal(err)
		}
		return w, h
	}
	if w, h := size(library.MediaFullsize, true); w != 30 || h != 40 {
		t.Fatalf("edited full size %dx%d, want 30x40", w, h)
	}
	if w, h := size(library.MediaPreview, false); w != 64 || h != 48 {
		t.Fatalf("unedited preview %dx%d", w, h)
	}
	again, _ := e.svc.get(ctx, e.st.DB, id)
	if again.Checksum != sum || sha1File(t, e.svc.abs(again.Path)) != sum {
		t.Fatal("the original changed")
	}
	// someone else can't edit it
	if err := e.b.SetEdits(ctx, id, []library.Edit{{Op: "rotate", Angle: 90}}); err == nil {
		t.Fatal("someone else edited the photo")
	}
	// a restore leaves pictures out: they are made again from the edits
	for _, rel := range editedPaths(orig.Owner, id) {
		e.svc.remove(rel)
	}
	if w, h := size(library.MediaThumbnail, true); w != 30 || h != 40 {
		t.Fatalf("remade edited thumbnail %dx%d", w, h)
	}
	if err := e.a.ClearEdits(ctx, id); err != nil {
		t.Fatal(err)
	}
	after, _ := e.a.Asset(ctx, id)
	if after.Edited || after.Width != 64 || after.Height != 48 || after.Thumbhash != before.Thumbhash {
		t.Fatalf("after undo: %+v", after)
	}
	if w, h := size(library.MediaPreview, true); w != 64 || h != 48 {
		t.Fatalf("preview after undo %dx%d", w, h)
	}
}

// fileOf is the path of a local file the library opened.
func fileOf(m *library.Media) string {
	if f, ok := m.Content.(*os.File); ok {
		return f.Name()
	}
	return ""
}

func sha1File(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha1.Sum(b))
}

// TestSharedVideoLeavesItsPlaceOut needs ffmpeg and exiftool (make test-native).
func TestSharedVideoLeavesItsPlaceOut(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe", "exiftool"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed (the image has it: make test-native)")
		}
	}
	e := linkEnv(t)
	ctx := context.Background()
	clip := filepath.Join(t.TempDir(), "clip.mov")
	// an iPhone-style QuickTime with its place in the keys and the user data
	out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=15", "-f", "lavfi", "-i", "sine", "-t", "2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-movflags", "use_metadata_tags",
		"-metadata", "location=+43.8563+018.4131/", "-metadata", "com.apple.quicktime.location.ISO6709=+43.8563+018.4131+500.000/",
		"-metadata", "com.apple.quicktime.make=Apple", "-y", clip).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	if b, _ := exec.Command("exiftool", "-a", "-G1", clip).Output(); !bytes.Contains(b, []byte("43")) || !strings.Contains(strings.ToLower(string(b)), "gps") {
		t.Fatalf("the test clip has no place to leave out:\n%s", b)
	}
	data, _ := os.ReadFile(clip)
	u, err := e.a.Upload(ctx, library.Upload{Name: "clip.mov", Body: bytes.NewReader(data)})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	for _, show := range []bool{false, true} {
		link, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: []string{u.ID}, ExpiresAt: future(time.Hour), ShowMetadata: show})
		if err != nil {
			t.Fatal(err)
		}
		sh, err := e.svc.OpenShare(ctx, tokenOf(t, *link))
		if err != nil {
			t.Fatal(err)
		}
		m, err := e.svc.ShareMedia(ctx, sh, u.ID, library.MediaVideo)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := exec.Command("exiftool", "-a", "-G1", "-n", fileOf(m)).Output()
		m.Body.Close()
		has := bytes.Contains(b, []byte("43.85")) || strings.Contains(strings.ToLower(string(b)), "gps")
		if has != show {
			t.Fatalf("show_metadata=%v: the place is there: %v\n%s", show, has, b)
		}
		if !show && bytes.Contains(b, []byte("Apple")) {
			t.Fatalf("the camera is still there:\n%s", b)
		}
	}
}
