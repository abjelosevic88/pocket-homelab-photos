package native

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

func needTools(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed (the image has it: make test-native)")
		}
	}
}

// TestAlbumsInOneQuery: the album list (one query) says what each album says on its own.
func TestAlbumsInOneQuery(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p1 := photo(t, e, e.a, "p1", "2024-01-01T10:00:00")
	p2 := photo(t, e, e.a, "p2", "2024-03-01T10:00:00")
	p3 := photo(t, e, e.a, "p3", "2024-02-01T10:00:00")
	full, err := e.a.CreateAlbum(ctx, "Full", []string{p1, p2, p3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.CreateAlbum(ctx, "Empty", nil); err != nil {
		t.Fatal(err)
	}
	covered, err := e.a.CreateAlbum(ctx, "Covered", []string{p1, p3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB.Exec(`UPDATE native_albums SET cover_id=? WHERE id=?`, p1, covered.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.ShareAlbum(ctx, full.ID, library.MemberInput{Email: "b@example.com", Role: "viewer"}); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Trash(ctx, []string{p2}, false); err != nil { // the newest: out of the counts, dates and cover
		t.Fatal(err)
	}
	b1 := photo(t, e, e.b, "b1", "2024-05-01T10:00:00")
	if _, err := e.b.CreateAlbum(ctx, "B's", []string{b1}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []*Lib{e.a, e.b} {
		list, err := l.Albums(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{}
		for _, al := range list {
			one, err := l.readAlbum(ctx, al.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(al, *one) {
				t.Fatalf("%s in the list:\n%+v\non its own:\n%+v", al.Name, al, *one)
			}
			want[al.Name] = true
		}
		if l == e.a && len(list) != 3 {
			t.Fatalf("a's albums: %+v", list)
		}
		if l == e.b && (len(list) != 2 || !want["Full"] || !want["B's"]) {
			t.Fatalf("b's albums: %+v", list)
		}
	}
	list, _ := e.a.Albums(ctx)
	for _, al := range list {
		if al.Name == "Full" && (al.Count != 2 || al.CoverID != p3 || al.End != "2024-02-01T10:00:00" || !al.Shared) {
			t.Fatalf("Full: %+v", al)
		}
		if al.Name == "Covered" && al.CoverID != p1 {
			t.Fatalf("Covered keeps its chosen cover: %+v", al)
		}
	}
}

func TestMotionByXMP(t *testing.T) {
	const size = 10000
	dir := func(sem, mime, length, pad []any) exifData {
		return exifData{"DirectoryItemSemantic": sem, "DirectoryItemMime": mime, "DirectoryItemLength": length, "DirectoryItemPadding": pad}
	}
	for _, c := range []struct {
		name       string
		x          exifData
		start, end int64
	}{
		{"pixel", dir([]any{"Primary", "MotionPhoto"}, []any{"image/jpeg", "video/mp4"}, []any{0.0, 3000.0}, []any{0.0, 0.0}), 7000, size},
		{"padding after the picture", dir([]any{"Primary", "MotionPhoto"}, []any{"image/jpeg", "video/mp4"}, []any{0.0, 3000.0}, []any{300.0}), 7000, size},
		{"a gain map after the video", dir([]any{"Primary", "MotionPhoto", "GainMap"}, []any{"image/jpeg", "video/mp4", "image/jpeg"}, []any{0.0, 3000.0, 1000.0}, []any{0.0, 8.0, 0.0}), 5992, 8992},
		{"lengths as text", exifData{"DirectoryItemSemantic": []any{"Primary", "MotionPhoto"}, "DirectoryItemLength": []any{"0", "2500"}}, 7500, size},
		{"not a video", dir([]any{"Primary", "MotionPhoto"}, []any{"image/jpeg", "image/jpeg"}, []any{0.0, 3000.0}, nil), -1, -1},
		{"too long", dir([]any{"Primary", "MotionPhoto"}, nil, []any{0.0, 20000.0}, nil), -1, -1},
		{"microvideo", exifData{"MicroVideo": 1.0, "MicroVideoOffset": 4000.0}, 6000, size},
		{"nothing", exifData{"Make": "Google"}, -1, -1},
		{"no exiftool", nil, -1, -1},
	} {
		s, e := motionByXMP(c.x, size)
		if s != c.start || (c.start >= 0 && e != c.end) {
			t.Errorf("%s: %d-%d, want %d-%d", c.name, s, e, c.start, c.end)
		}
	}
}

// withXMP puts an XMP packet into a JPEG, right after its start.
func withXMP(jpg []byte, xmp string) []byte {
	payload := append([]byte("http://ns.adobe.com/xap/1.0/\x00"), xmp...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2))
	out := append([]byte{}, jpg[:2]...)
	out = append(out, seg...)
	out = append(out, payload...)
	return append(out, jpg[2:]...)
}

// TestMotionPhotoByXMP: a Motion Photo whose video starts after padding (where
// looking for an MP4 right after the picture finds nothing) is found by its XMP.
func TestMotionPhotoByXMP(t *testing.T) {
	needTools(t, "vipsthumbnail", "ffmpeg", "ffprobe", "exiftool")
	e := newEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mp4")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=15", "-t", "1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-movflags", "+faststart", "-y", clip).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	mp4, _ := os.ReadFile(clip)
	const pad = 300
	xmp := fmt.Sprintf(`<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<rdf:Description rdf:about="" xmlns:Camera="http://ns.google.com/photos/1.0/camera/" xmlns:Container="http://ns.google.com/photos/1.0/container/"
 xmlns:Item="http://ns.google.com/photos/1.0/container/item/" Camera:MotionPhoto="1" Camera:MotionPhotoVersion="1" Camera:MotionPhotoPresentationTimestampUs="0">
<Container:Directory><rdf:Seq>
<rdf:li rdf:parseType="Resource"><Container:Item Item:Mime="image/jpeg" Item:Semantic="Primary" Item:Length="0" Item:Padding="%d"/></rdf:li>
<rdf:li rdf:parseType="Resource"><Container:Item Item:Mime="video/mp4" Item:Semantic="MotionPhoto" Item:Length="%d" Item:Padding="0"/></rdf:li>
</rdf:Seq></Container:Directory></rdf:Description></rdf:RDF></x:xmpmeta>`, pad, len(mp4))
	file := withXMP(picture(t, 11), xmp)
	file = append(file, make([]byte, pad)...)
	file = append(file, mp4...)
	if got := findMP4(bytes.NewReader(file), int64(len(file))); got != -1 {
		t.Fatalf("looking found it (at %d): the test needs a file only the XMP finds", got)
	}
	up, err := e.a.Upload(ctx, library.Upload{Name: "PXL_20241005_101010.MP.jpg", Body: bytes.NewReader(file)})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := e.a.Asset(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LiveVideoID == "" {
		t.Fatal("the motion photo's video wasn't found")
	}
	v, _ := e.svc.get(ctx, e.st.DB, got.LiveVideoID)
	cut, err := os.ReadFile(e.svc.abs(v.Path))
	if err != nil || !bytes.Equal(cut, mp4) {
		t.Fatalf("the cut video differs from the clip (%d bytes, want %d) %v", len(cut), len(mp4), err)
	}
}

type streams struct {
	video, pix, transfer, audio string
	moovLast                    bool
}

func probeFile(t *testing.T, file string) streams {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-print_format", "json", "-show_streams", file).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", file, err)
	}
	var v struct {
		Streams []struct {
			Type     string `json:"codec_type"`
			Codec    string `json:"codec_name"`
			Pix      string `json:"pix_fmt"`
			Transfer string `json:"color_transfer"`
		} `json:"streams"`
	}
	_ = json.Unmarshal(out, &v)
	var s streams
	for _, st := range v.Streams {
		if st.Type == "video" && s.video == "" {
			s.video, s.pix, s.transfer = st.Codec, st.Pix, st.Transfer
		}
		if st.Type == "audio" && s.audio == "" {
			s.audio = st.Codec
		}
	}
	f, _ := os.Open(file)
	s.moovLast = moovLast(f)
	f.Close()
	return s
}

// TestVideosPlayInBrowsers: what phones and cameras record ends up as
// something every browser plays, with sound and true colours, and no more
// work than needed: H.264 is remuxed, not encoded again.
func TestVideosPlayInBrowsers(t *testing.T) {
	needTools(t, "vipsthumbnail", "ffmpeg", "ffprobe", "exiftool")
	e := newEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	src := []string{"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "2"}
	h264 := []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-preset", "ultrafast"}
	cases := []struct {
		name, file string
		args       []string
		plan       string // "" plays as it is, "remux", "transcode"
	}{
		{"H.264 + AAC, faststart", "plain.mp4", append(append([]string{}, h264...), "-c:a", "aac", "-movflags", "+faststart"), ""},
		{"H.264 + AAC, index last", "moovlast.mp4", append(append([]string{}, h264...), "-c:a", "aac"), "remux"},
		{"H.264 + PCM (iPhone, DJI)", "pcm.mov", append(append([]string{}, h264...), "-c:a", "pcm_s16le"), "remux"},
		{"H.264 + AC-3 (Android, TV)", "ac3.mp4", append(append([]string{}, h264...), "-c:a", "ac3", "-movflags", "+faststart"), "remux"},
		{"HEVC + AAC", "hevc.mov", []string{"-c:v", "libx265", "-tag:v", "hvc1", "-c:a", "aac"}, "transcode"},
		{"HEVC 10-bit HLG (iPhone HDR)", "hlg.mov", []string{"-vf", "format=yuv420p10le", "-c:v", "libx265", "-tag:v", "hvc1",
			"-color_primaries", "bt2020", "-color_trc", "arib-std-b67", "-colorspace", "bt2020nc", "-x265-params", "log-level=error", "-c:a", "aac"}, "transcode"},
		{"HEVC 10-bit PQ (HDR10)", "pq.mp4", []string{"-vf", "format=yuv420p10le", "-c:v", "libx265", "-tag:v", "hvc1",
			"-color_primaries", "bt2020", "-color_trc", "smpte2084", "-colorspace", "bt2020nc", "-x265-params", "log-level=error", "-c:a", "aac"}, "transcode"},
	}
	ids := map[string]string{}
	for i, c := range cases {
		file := filepath.Join(dir, c.file)
		args := append(append([]string{"-loglevel", "error"}, src...), c.args...)
		args = append(args, "-metadata", fmt.Sprintf("creation_time=2024-06-%02dT10:00:00Z", i+1), "-y", file)
		if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: ffmpeg: %v %s", c.name, err, out)
		}
		b, _ := os.ReadFile(file)
		up, err := e.a.Upload(ctx, library.Upload{Name: c.file, Body: bytes.NewReader(b)})
		if err != nil {
			t.Fatal(err)
		}
		ids[c.name] = up.ID
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		a, err := e.svc.get(ctx, e.st.DB, ids[c.name])
		if err != nil {
			t.Fatal(err)
		}
		orig := probeFile(t, e.svc.abs(a.Path))
		if c.plan == "" {
			if a.Encoded != "" {
				t.Errorf("%s: a copy was made (%s); it plays as it is", c.name, a.Encoded)
			}
			continue
		}
		if a.Encoded == "" {
			t.Errorf("%s: no playable copy", c.name)
			continue
		}
		got := probeFile(t, e.svc.abs(a.Encoded))
		if got.video != "h264" || got.pix != "yuv420p" && got.pix != "yuvj420p" || got.audio != "aac" || got.moovLast {
			t.Errorf("%s: the copy is %+v", c.name, got)
		}
		st, _ := os.Stat(e.svc.abs(a.Encoded))
		if c.plan == "remux" {
			// the picture copied as it is: the same size in pixels and about the same bytes
			if ost, _ := os.Stat(e.svc.abs(a.Path)); st.Size() > ost.Size()*2 {
				t.Errorf("%s: the remux is %d bytes, the original %d", c.name, st.Size(), ost.Size())
			}
		}
		if strings.HasPrefix(c.name, "HEVC 10-bit") {
			if orig.transfer == "bt709" || got.transfer != "bt709" {
				t.Errorf("%s: transfer %q -> %q, want tone-mapped to bt709", c.name, orig.transfer, got.transfer)
			}
			// the poster frame is tone-mapped too: not grey
			if !colourful(t, e.svc.abs(thumbPath(a.Owner, a.ID, "preview"))) {
				t.Errorf("%s: the preview looks washed out", c.name)
			}
		}
		m, err := e.a.Media(ctx, a.ID, library.MediaVideo, library.MediaOptions{})
		if err != nil {
			t.Fatal(err)
		}
		m.Body.Close()
	}

	// the job again (as after the 0.23.0 migration): the copies that fit are kept, not made again
	before := map[string]os.FileInfo{}
	for name, id := range ids {
		a, _ := e.svc.get(ctx, e.st.DB, id)
		if a.Encoded != "" {
			before[name], _ = os.Stat(e.svc.abs(a.Encoded))
		}
	}
	// ...but an HDR copy made before tone-mapping (washed out, still tagged HLG) is made again, with its pictures
	const old = "HEVC 10-bit HLG (iPhone HDR)"
	hlg, _ := e.svc.get(ctx, e.st.DB, ids[old])
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-i", e.svc.abs(hlg.Path), "-vf", "format=yuv420p", "-c:v", "libx264",
		"-c:a", "aac", "-movflags", "+faststart", "-y", e.svc.abs(hlg.Encoded)).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	if got := probeFile(t, e.svc.abs(hlg.Encoded)); got.transfer != "arib-std-b67" {
		t.Fatalf("the old-style copy is %+v", got)
	}
	delete(before, old)
	if _, err := e.st.DB.Exec(`UPDATE native_assets SET video_at='' WHERE kind='video'`); err != nil {
		t.Fatal(err)
	}
	e.svc.CatchUp(ctx, false)
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	for name, fi := range before {
		a, _ := e.svc.get(ctx, e.st.DB, ids[name])
		now, err := os.Stat(e.svc.abs(a.Encoded))
		if err != nil || !now.ModTime().Equal(fi.ModTime()) {
			t.Errorf("%s: the copy was made again", name)
		}
	}
	again, _ := e.svc.get(ctx, e.st.DB, ids[old])
	if got := probeFile(t, e.svc.abs(again.Encoded)); got.transfer != "bt709" {
		t.Errorf("the washed-out HDR copy wasn't made again: %+v", got)
	}
	if again.ThumbAt == hlg.ThumbAt {
		t.Errorf("the washed-out HDR video's pictures weren't made again")
	}
}

// colourful says whether a picture has colour in it (testsrc2's bars), not grey.
func colourful(t *testing.T, file string) bool {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-f", "lavfi", "-i", "movie="+file+",signalstats", "-show_entries",
		"frame_tags=lavfi.signalstats.SATAVG", "-of", "csv=p=0").Output()
	if err != nil {
		t.Fatalf("signalstats: %v", err)
	}
	var sat float64
	fmt.Sscan(strings.TrimSpace(string(out)), &sat)
	t.Logf("%s: average saturation %.1f", filepath.Base(file), sat)
	return sat > 20
}

// TestRealVideos runs real phone and camera videos through the video job
// (PPV_FILES: files separated by commas) and leaves what a browser is given
// for each in PPV_OUT, to play them in browsers (scripts/play-videos.mjs).
func TestRealVideos(t *testing.T) {
	files, outDir := os.Getenv("PPV_FILES"), os.Getenv("PPV_OUT")
	if files == "" || outDir == "" {
		t.Skip("PPV_FILES and PPV_OUT")
	}
	needTools(t, "vipsthumbnail", "ffmpeg", "ffprobe", "exiftool")
	e := newEnv(t)
	ctx := context.Background()
	ids := map[string]string{}
	for _, f := range strings.Split(files, ",") {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		up, err := e.a.Upload(ctx, library.Upload{Name: filepath.Base(f), Body: bytes.NewReader(b)})
		if err != nil {
			t.Fatal(err)
		}
		ids[f] = up.ID
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	for f, id := range ids {
		a, _ := e.svc.get(ctx, e.st.DB, id)
		p, err := e.svc.probe(ctx, e.svc.abs(a.Path))
		if err != nil {
			t.Fatal(err)
		}
		served := e.svc.abs(a.Path)
		if a.Encoded != "" {
			served = e.svc.abs(a.Encoded)
		}
		base := strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
		for name, src := range map[string]string{base + ".served.mp4": served, base + ".preview.jpg": e.svc.abs(thumbPath(a.Owner, a.ID, "preview"))} {
			b, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(outDir, name), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got := probeFile(t, served)
		t.Logf("%s: %s %s %s, audio %q, moov last %v -> plan %q -> served %+v", filepath.Base(f), p.Codec, p.Pix, p.Transfer, p.Audio, p.MoovLast, p.videoPlan(), got)
	}
}
