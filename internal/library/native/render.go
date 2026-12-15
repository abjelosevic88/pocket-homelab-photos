package native

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/cloud"
	_ "golang.org/x/image/webp"
)

// The pictures made of every photo and video.
const (
	// A WebP for the timeline, 400 px on its short side: a tile of the grid is
	// that many screen pixels on a phone and on a Retina screen. Until 0.29.0
	// it was 250 px on the long side (188 px high for a landscape photo) and
	// looked soft there.
	thumbShort  = 400
	thumbLong   = 1000 // ... and no longer than this (panoramas)
	previewSize = 1440 // a JPEG for the viewer: also what a HEIC or RAW looks like in a browser
)

// thumbBox is the size of the timeline's thumbnail of a picture w by h:
// thumbShort on its short side, at most thumbLong on the long one, never
// larger than the picture.
func thumbBox(w, h int) (int, int) {
	if w <= 0 || h <= 0 {
		return thumbShort, thumbShort
	}
	f := math.Min(1, math.Min(float64(thumbShort)/float64(min(w, h)), float64(thumbLong)/float64(max(w, h))))
	return max(1, int(math.Round(float64(w)*f))), max(1, int(math.Round(float64(h)*f)))
}

// renderThumb makes the timeline's thumbnail (dst) of an upright picture (a preview, an edited picture).
func (s *Service) renderThumb(ctx context.Context, src, dst string) error {
	w, h := 0, 0
	if f, err := os.Open(src); err == nil {
		if c, _, err := image.DecodeConfig(f); err == nil {
			w, h = c.Width, c.Height
		}
		f.Close()
	}
	if w == 0 { // not a format Go reads: the long side then
		return s.renderTo(ctx, src, dst, thumbShort)
	}
	w, h = thumbBox(w, h)
	return s.renderBox(ctx, src, dst, w, h)
}

// thumbPath is where a picture of an asset is kept (relative to LIBRARY_DIR).
func thumbPath(owner int64, id, size string) string {
	ext := ".jpg"
	if strings.HasPrefix(size, "thumbnail") { // thumbnail, thumbnail-edited
		ext = ".webp"
	}
	return fmt.Sprintf("thumbs/%d/%s/%s-%s%s", owner, id[:2], id, size, ext)
}

func encodedPath(owner int64, id string) string {
	return fmt.Sprintf("encoded/%d/%s/%s.mp4", owner, id[:2], id)
}

func derivedPath(owner int64, id string) string {
	return fmt.Sprintf("derived/%d/%s-motion.mp4", owner, id)
}

// isRaw says whether a format is a camera's RAW (pictures come from the JPEG inside).
func isRaw(mime string) bool {
	switch mime {
	case "image/x-adobe-dng", "image/x-canon-cr2", "image/x-canon-cr3", "image/x-nikon-nef", "image/x-nikon-nrw", "image/x-sony-arw",
		"image/x-fuji-raf", "image/x-olympus-orf", "image/x-panasonic-rw2", "image/x-pentax-pef", "image/x-samsung-srw":
		return true
	}
	return false
}

// browserImage says whether a browser shows the original as it is (then it is also the full size picture).
func browserImage(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return true
	}
	return false
}

// run runs a helper with a time limit, stderr kept short for the job's error.
func run(ctx context.Context, limit time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &limited{b: &errb, n: 2048}
	cmd.Env = append(os.Environ(), "VIPS_CONCURRENCY=1", "OMP_NUM_THREADS=1")
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s took longer than %s", filepath.Base(name), limit)
		}
		msg := strings.TrimSpace(errb.String())
		if i := strings.IndexByte(msg, '\n'); i > 0 {
			msg = msg[:i]
		}
		return nil, fmt.Errorf("%s: %v %s", filepath.Base(name), err, msg)
	}
	return out.Bytes(), nil
}

type limited struct {
	b *bytes.Buffer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.n - l.b.Len(); room > 0 {
		l.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// still is a picture the renderers can read for an asset: the original, the
// JPEG inside a RAW, or a frame of a video. cleanup removes what was made for it.
func (s *Service) still(ctx context.Context, a *row) (file string, cleanup func(), err error) {
	src := s.abs(a.Path)
	nothing := func() {}
	switch {
	case a.Kind == "video":
		if s.tools.ffmpeg == "" {
			return "", nothing, errors.New("ffmpeg is not installed")
		}
		out := filepath.Join(s.dir, ".incoming", "frame-"+a.ID+"-"+randomHex(4)+".jpg")
		seek := 0.0
		if a.DurationMS > 2000 {
			seek = min(1.0, float64(a.DurationMS)/10000)
		}
		vf := "scale='min(1920,iw)':-2"
		if p, err := s.probe(ctx, src); err == nil {
			if tone := s.toneMap(p); tone != "" {
				vf += "," + tone // an HDR video's picture in SDR, as its playable copy
			}
		}
		_, err := run(ctx, 2*time.Minute, s.tools.ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-threads", "1",
			"-ss", strconv.FormatFloat(seek, 'f', 3, 64), "-i", src, "-map", "0:v:0", "-an", "-sn", "-frames:v", "1",
			"-vf", vf, "-q:v", "3", out)
		if err != nil && seek > 0 { // a very short clip: the first frame
			_, err = run(ctx, 2*time.Minute, s.tools.ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-threads", "1",
				"-i", src, "-map", "0:v:0", "-an", "-sn", "-frames:v", "1", "-vf", vf, "-q:v", "3", out)
		}
		if err != nil {
			_ = os.Remove(out)
			return "", nothing, err
		}
		return out, func() { _ = os.Remove(out) }, nil
	case isRaw(a.Mime) || a.Mime == "image/tiff" && rawByName(a.Name):
		// the largest JPEG the camera put inside; when that is only a small
		// preview (some DNGs), LibRaw develops the RAW itself at half size
		var best []byte
		if s.tools.exiftool != "" {
			for _, tag := range []string{"-JpgFromRaw", "-PreviewImage", "-OtherImage", "-ThumbnailImage"} {
				if b, err := run(ctx, time.Minute, s.tools.exiftool, "-b", tag, src); err == nil && len(b) > len(best) && len(b) > 1024 && b[0] == 0xFF && b[1] == 0xD8 {
					best = b
				}
			}
		}
		if len(best) < 300<<10 && s.tools.dcraw != "" {
			out := filepath.Join(s.dir, ".incoming", "raw-"+a.ID+"-"+randomHex(4)+".tiff")
			if _, err := run(ctx, 3*time.Minute, s.tools.dcraw, "-h", "-w", "-T", "-Z", out, src); err == nil {
				return out, func() { _ = os.Remove(out) }, nil
			}
			_ = os.Remove(out)
		}
		if best == nil {
			if s.tools.exiftool == "" {
				return "", nothing, errors.New("exiftool is not installed (it reads the picture inside a RAW file)")
			}
			return "", nothing, errors.New("this RAW file has no picture inside to show")
		}
		out := filepath.Join(s.dir, ".incoming", "raw-"+a.ID+"-"+randomHex(4)+".jpg")
		if err := os.WriteFile(out, best, 0o600); err != nil {
			return "", nothing, err
		}
		// the JPEG inside is stored as the sensor saw it: turn it the way the RAW says
		if a.Orientation > 1 {
			_, _ = run(ctx, time.Minute, s.tools.exiftool, "-overwrite_original", "-n", fmt.Sprintf("-Orientation=%d", a.Orientation), out)
		}
		return out, func() { _ = os.Remove(out) }, nil
	default:
		return src, nothing, nil
	}
}

func rawByName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".dng", ".nef", ".nrw", ".arw", ".cr2", ".pef", ".orf", ".rw2", ".srw", ".raf", ".cr3":
		return true
	}
	return false
}

// renderTo writes a picture of at most size pixels (the longer side), upright,
// into dst (by its extension: .webp or .jpg), beside and then renamed.
func (s *Service) renderTo(ctx context.Context, src, dst string, size int) error {
	return s.renderBox(ctx, src, dst, size, size)
}

// renderBox is renderTo for a picture that fits in w by h.
func (s *Service) renderBox(ctx context.Context, src, dst string, w, h int) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	// its own name: the same picture may be made twice at once (a job and the remake of old thumbnails)
	tmp := dst + ".part-" + randomHex(4) + filepath.Ext(dst)
	defer os.Remove(tmp)
	if s.tools.vips != "" {
		opts := "[Q=80,strip]"
		if strings.HasSuffix(dst, ".webp") {
			opts = "[Q=75,strip]"
		}
		// shrink-on-load keeps memory near the output size; --size WxH> never enlarges
		if _, err := run(ctx, 3*time.Minute, s.tools.vips, src, "--size", fmt.Sprintf("%dx%d>", w, h), "--export-profile", "srgb", "-o", tmp+opts); err != nil {
			return err
		}
	} else {
		// no libvips: Go's own decoders (JPEG, PNG, GIF, WebP only)
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		b, err := cloud.Render(f, max(w, h), 0, 80)
		f.Close()
		if err != nil {
			return fmt.Errorf("can't make a picture of this format without libvips: %w", err)
		}
		if err := os.WriteFile(tmp, b, 0o640); err != nil {
			return err
		}
	}
	return os.Rename(tmp, dst)
}

// probe is what ffprobe says about a video: its first video and first sound
// track, and where its index (moov) is.
type probe struct {
	Codec    string // the video's codec (h264, hevc, ...)
	Pix      string
	Transfer string // color_transfer: smpte2084 (HDR10, Dolby Vision) and arib-std-b67 (HLG) are HDR
	Width    int
	Height   int
	Rotation int
	Duration float64
	Format   string
	Audio    string // the first sound track's codec, "" when it has none
	MoovLast bool   // an MP4/QuickTime file with its index after the media (not faststart)
}

func (s *Service) probe(ctx context.Context, file string) (*probe, error) {
	if s.tools.ffprobe == "" {
		return nil, errors.New("ffprobe is not installed")
	}
	b, err := run(ctx, time.Minute, s.tools.ffprobe, "-v", "error", "-print_format", "json", "-show_format", "-show_streams", file)
	if err != nil {
		return nil, err
	}
	var v struct {
		Streams []struct {
			Type     string `json:"codec_type"`
			Codec    string `json:"codec_name"`
			Pix      string `json:"pix_fmt"`
			Transfer string `json:"color_transfer"`
			Width    int    `json:"width"`
			Height   int    `json:"height"`
			Duration string `json:"duration"`
			Tags     struct {
				Rotate string `json:"rotate"`
			} `json:"tags"`
			SideData []struct {
				Rotation float64 `json:"rotation"`
			} `json:"side_data_list"`
			Disposition struct {
				AttachedPic int `json:"attached_pic"`
			} `json:"disposition"`
		} `json:"streams"`
		Format struct {
			Name     string `json:"format_name"`
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	p := &probe{Format: v.Format.Name}
	found := false
	for _, st := range v.Streams {
		switch {
		case st.Type == "video" && !found && st.Disposition.AttachedPic == 0:
			found = true
			p.Codec, p.Pix, p.Transfer, p.Width, p.Height = st.Codec, st.Pix, st.Transfer, st.Width, st.Height
			p.Duration, _ = strconv.ParseFloat(firstNonEmpty(st.Duration, v.Format.Duration), 64)
			if r, err := strconv.Atoi(st.Tags.Rotate); err == nil {
				p.Rotation = r
			}
			for _, sd := range st.SideData {
				if sd.Rotation != 0 {
					p.Rotation = int(sd.Rotation)
				}
			}
		case st.Type == "audio" && p.Audio == "":
			p.Audio = st.Codec
		}
	}
	if !found {
		return nil, errors.New("no video in the file")
	}
	if p.Rotation%180 != 0 {
		p.Width, p.Height = p.Height, p.Width
	}
	if strings.Contains(p.Format, "mp4") {
		if f, err := os.Open(file); err == nil {
			p.MoovLast = moovLast(f)
			f.Close()
		}
	}
	return p, nil
}

// moovLast says whether an MP4/QuickTime file keeps its index (moov) after
// its media (mdat): a browser then has to fetch the end of the file before
// it can start playing. Cameras write it that way; "faststart" moves it first.
func moovLast(f *os.File) bool {
	st, err := f.Stat()
	if err != nil {
		return false
	}
	size, off := st.Size(), int64(0)
	for i := 0; i < 256 && off+8 <= size; i++ {
		var h [16]byte
		if _, err := f.ReadAt(h[:8], off); err != nil {
			return false
		}
		l, hdr := int64(binary.BigEndian.Uint32(h[:4])), int64(8)
		if l == 1 {
			if _, err := f.ReadAt(h[8:16], off+8); err != nil {
				return false
			}
			l, hdr = int64(binary.BigEndian.Uint64(h[8:16])), 16
		} else if l == 0 {
			l = size - off
		}
		switch string(h[4:8]) {
		case "moov":
			return false
		case "mdat":
			return true
		}
		if l < hdr {
			return false
		}
		off += l
	}
	return false
}

// hdr says whether the video is HDR (PQ or HLG): a copy made of it is tone-mapped to SDR.
func (p *probe) hdr() bool {
	return p.Transfer == "smpte2084" || p.Transfer == "arib-std-b67"
}

// plainH264 says whether the picture itself is what every browser shows:
// 8-bit 4:2:0 H.264 in SDR.
func (p *probe) plainH264() bool {
	return p.Codec == "h264" && (p.Pix == "yuv420p" || p.Pix == "yuvj420p") && !p.hdr()
}

// browserAudio says whether every browser plays the sound track (or there is none):
// not PCM (iPhones, DJI and action cameras), AC-3 or E-AC-3 (TVs, some Androids), Opus in MP4 on older Safari, ...
func (p *probe) browserAudio() bool {
	return p.Audio == "" || p.Audio == "aac" || p.Audio == "mp3"
}

// playable says whether every browser plays the video as it is, and starts it
// at once: H.264 with AAC or MP3 sound in MP4, its index first.
func (p *probe) playable() bool {
	return p.plainH264() && p.browserAudio() && strings.Contains(p.Format, "mp4") && !p.MoovLast
}

// videoPlan is what a video needs to play in a browser: nothing, a remux
// (the H.264 picture copied as it is into an MP4, the sound made AAC when it
// isn't something browsers play, the index first), or a transcode (H.264
// made from the picture; tone-mapped to SDR when it is HDR).
func (p *probe) videoPlan() string {
	switch {
	case p.playable():
		return ""
	case p.plainH264():
		return "remux"
	default:
		return "transcode"
	}
}

// remux copies an H.264 video into a playable MP4 without encoding the
// picture again: only the sound is made AAC when browsers can't play it.
func (s *Service) remux(ctx context.Context, p *probe, src, dst string) error {
	if s.tools.ffmpeg == "" {
		return errors.New("ffmpeg is not installed")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	tmp := dst + ".part.mp4"
	defer os.Remove(tmp)
	audio := []string{"-c:a", "copy"}
	if !p.browserAudio() {
		audio = []string{"-c:a", "aac", "-b:a", "192k", "-ac", "2"}
	}
	args := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", src, "-map", "0:v:0", "-map", "0:a:0?",
		"-c:v", "copy", "-tag:v", "avc1"}, audio...)
	args = append(args, "-movflags", "+faststart", "-map_metadata", "0", "-f", "mp4", tmp)
	if _, err := run(ctx, time.Hour, s.tools.ffmpeg, args...); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// toneMap is the filter that turns HDR (PQ or HLG, BT.2020) into SDR BT.709
// for an 8-bit copy or picture: without it the colours come out washed out
// and grey. "" when the video isn't HDR or this ffmpeg has no zscale (libzimg).
func (s *Service) toneMap(p *probe) string {
	if p == nil || !p.hdr() || !s.hasZscale() {
		return ""
	}
	return "zscale=tin=" + p.Transfer + ":t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=hable:desat=0," +
		"zscale=t=bt709:m=bt709:r=tv,format=yuv420p"
}

// hasZscale says whether ffmpeg has the zscale filter (asked once).
func (s *Service) hasZscale() bool {
	s.zscaleOnce.Do(func() {
		if s.tools.ffmpeg == "" {
			return
		}
		out, err := run(context.Background(), 30*time.Second, s.tools.ffmpeg, "-hide_banner", "-filters")
		s.zscale = err == nil && bytes.Contains(out, []byte(" zscale ")) && bytes.Contains(out, []byte(" tonemap "))
		if !s.zscale {
			s.log.Warn("ffmpeg has no zscale/tonemap filter: HDR videos are copied without tone-mapping and look washed out")
		}
	})
	return s.zscale
}

// transcode makes a playable copy (H.264/AAC MP4, faststart) of a video. An
// HDR video is tone-mapped to SDR before encoding (VA-API still encodes the
// tone-mapped frames on the GPU; QSV falls back to software for HDR).
func (s *Service) transcode(ctx context.Context, p *probe, src, dst string) error {
	if s.tools.ffmpeg == "" {
		return errors.New("ffmpeg is not installed")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	tmp := dst + ".part.mp4"
	defer os.Remove(tmp)
	h := strconv.Itoa(s.video.Height)
	common := []string{"-map", "0:v:0", "-map", "0:a:0?", "-c:a", "aac", "-b:a", "128k", "-ac", "2", "-movflags", "+faststart", "-map_metadata", "0", "-f", "mp4", tmp}
	tone := s.toneMap(p)
	color := []string{}
	if tone != "" {
		color = []string{"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709", "-color_range", "tv"}
	}
	var args []string
	switch {
	case s.video.Accel == "vaapi":
		if tone != "" {
			vf := "scale=-2:'min(" + h + ",ih)':flags=bicubic," + tone + ",format=nv12,hwupload"
			args = append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-vaapi_device", s.video.Device, "-i", src,
				"-vf", vf, "-c:v", "h264_vaapi", "-qp", "24"}, color...)
		} else {
			vf := "scale=-2:'min(" + h + ",ih)':flags=fast_bilinear,format=nv12,hwupload"
			args = []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-hwaccel", "vaapi", "-hwaccel_device", s.video.Device, "-i", src,
				"-vf", vf, "-c:v", "h264_vaapi", "-qp", "24"}
		}
		args = append(args, common...)
	case s.video.Accel == "qsv" && tone == "":
		args = append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-init_hw_device", "qsv=hw:" + s.video.Device, "-filter_hw_device", "hw", "-i", src,
			"-vf", "format=nv12,hwupload=extra_hw_frames=64,scale_qsv=w=-1:h='min(" + h + ",ih)'", "-c:v", "h264_qsv", "-global_quality", "24"}, common...)
	}
	if args != nil {
		if _, err := run(ctx, 2*time.Hour, s.tools.ffmpeg, args...); err == nil {
			return os.Rename(tmp, dst)
		} else {
			s.log.Warn("hardware video encoding failed; encoding in software", "accel", s.video.Accel, "error", err)
		}
	}
	vf := "scale=-2:'min(" + h + ",ih)':flags=bicubic,format=yuv420p"
	if tone != "" {
		// made smaller first (still HDR, 10-bit), then tone-mapped: a quarter of the work at 4K
		vf = "scale=-2:'min(" + h + ",ih)':flags=bicubic," + tone
	}
	args = append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-threads", "2", "-i", src,
		"-vf", vf, "-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-profile:v", "high", "-x264-params", "threads=2"}, color...)
	args = append(args, common...)
	if _, err := run(ctx, 4*time.Hour, s.tools.ffmpeg, args...); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// thumbhashOf is the ThumbHash of a small picture (the WebP thumbnail).
func thumbhashOf(file string) string {
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return ""
	}
	return encodeThumbhash(img)
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
