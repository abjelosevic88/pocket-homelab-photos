package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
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
	thumbSize   = 250  // a WebP for the timeline
	previewSize = 1440 // a JPEG for the viewer: also what a HEIC or RAW looks like in a browser
)

// thumbPath is where a picture of an asset is kept (relative to LIBRARY_DIR).
func thumbPath(owner int64, id, size string) string {
	ext := ".jpg"
	if size == "thumbnail" {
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
		out := filepath.Join(s.dir, ".incoming", "frame-"+a.ID+".jpg")
		seek := 0.0
		if a.DurationMS > 2000 {
			seek = min(1.0, float64(a.DurationMS)/10000)
		}
		_, err := run(ctx, 2*time.Minute, s.tools.ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-threads", "1",
			"-ss", strconv.FormatFloat(seek, 'f', 3, 64), "-i", src, "-map", "0:v:0", "-an", "-sn", "-frames:v", "1",
			"-vf", "scale='min(1920,iw)':-2", "-q:v", "3", out)
		if err != nil && seek > 0 { // a very short clip: the first frame
			_, err = run(ctx, 2*time.Minute, s.tools.ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-threads", "1",
				"-i", src, "-map", "0:v:0", "-an", "-sn", "-frames:v", "1", "-vf", "scale='min(1920,iw)':-2", "-q:v", "3", out)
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
			out := filepath.Join(s.dir, ".incoming", "raw-"+a.ID+".tiff")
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
		out := filepath.Join(s.dir, ".incoming", "raw-"+a.ID+".jpg")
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
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	tmp := dst + ".part" + filepath.Ext(dst)
	defer os.Remove(tmp)
	if s.tools.vips != "" {
		opts := "[Q=80,strip]"
		if strings.HasSuffix(dst, ".webp") {
			opts = "[Q=75,strip]"
		}
		// shrink-on-load keeps memory near the output size; --size WxH> never enlarges
		if _, err := run(ctx, 3*time.Minute, s.tools.vips, src, "--size", fmt.Sprintf("%dx%d>", size, size), "--export-profile", "srgb", "-o", tmp+opts); err != nil {
			return err
		}
	} else {
		// no libvips: Go's own decoders (JPEG, PNG, GIF, WebP only)
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		b, err := cloud.Render(f, size, 0, 80)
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

// probe is what ffprobe says about a video.
type probe struct {
	Codec    string
	Pix      string
	Width    int
	Height   int
	Rotation int
	Duration float64
	Format   string
}

func (s *Service) probe(ctx context.Context, file string) (*probe, error) {
	if s.tools.ffprobe == "" {
		return nil, errors.New("ffprobe is not installed")
	}
	b, err := run(ctx, time.Minute, s.tools.ffprobe, "-v", "error", "-print_format", "json", "-show_format",
		"-show_streams", "-select_streams", "v:0", file)
	if err != nil {
		return nil, err
	}
	var v struct {
		Streams []struct {
			Codec    string `json:"codec_name"`
			Pix      string `json:"pix_fmt"`
			Width    int    `json:"width"`
			Height   int    `json:"height"`
			Duration string `json:"duration"`
			Tags     struct {
				Rotate string `json:"rotate"`
			} `json:"tags"`
			SideData []struct {
				Rotation float64 `json:"rotation"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Format struct {
			Name     string `json:"format_name"`
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	if len(v.Streams) == 0 {
		return nil, errors.New("no video in the file")
	}
	st := v.Streams[0]
	p := &probe{Codec: st.Codec, Pix: st.Pix, Width: st.Width, Height: st.Height, Format: v.Format.Name}
	p.Duration, _ = strconv.ParseFloat(firstNonEmpty(st.Duration, v.Format.Duration), 64)
	if r, err := strconv.Atoi(st.Tags.Rotate); err == nil {
		p.Rotation = r
	}
	for _, sd := range st.SideData {
		if sd.Rotation != 0 {
			p.Rotation = int(sd.Rotation)
		}
	}
	if p.Rotation%180 != 0 {
		p.Width, p.Height = p.Height, p.Width
	}
	return p, nil
}

// playable says whether every browser plays the video as it is.
func (p *probe) playable() bool {
	return p.Codec == "h264" && (p.Pix == "yuv420p" || p.Pix == "yuvj420p") && strings.Contains(p.Format, "mp4")
}

// transcode makes a playable copy (H.264/AAC MP4, faststart) of a video.
func (s *Service) transcode(ctx context.Context, src, dst string) error {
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
	var args []string
	switch s.video.Accel {
	case "vaapi":
		args = append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-vaapi_device", s.video.Device, "-i", src,
			"-vf", "format=nv12,hwupload,scale_vaapi=w=-2:h='min(" + h + ",ih)'", "-c:v", "h264_vaapi", "-qp", "24"}, common...)
	case "qsv":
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
	args = append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-threads", "2", "-i", src,
		"-vf", "scale=-2:'min(" + h + ",ih)':flags=bicubic,format=yuv420p", "-c:v", "libx264", "-preset", "veryfast", "-crf", "23",
		"-x264-params", "threads=2"}, common...)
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
