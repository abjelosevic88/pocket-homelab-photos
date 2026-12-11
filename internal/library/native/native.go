// Package native is the Pocket library: Pocket Photos' own driver
// (LIBRARY_DRIVER=native). The catalog is in Pocket Photos' SQLite database
// (tables native_*, migration 0004), the originals are files under
// LIBRARY_DIR, and the work on them (metadata, pictures, playable videos) is
// done by retry-safe background jobs.
//
// On disk, under LIBRARY_DIR:
//
//	originals/<user>/YYYY/MM/<name>   the files as they came, never changed after they are written
//	                                  (sidecars beside them: <name stem>.AAE, .xmp; sidecars.go)
//	derived/<user>/<id>-motion.mp4    a motion photo's video, cut out of its picture's original
//	thumbs/<user>/<ab>/<id>-*.{webp,jpg}  pictures (thumbnail, preview, fullsize), made again when missing
//	encoded/<user>/<ab>/<id>.mp4      a playable copy of a video a browser can't play as it is
//	.incoming/                        uploads on their way in (cleared at start)
//
// Only originals/ and derived/ are needed to restore a library; the rest is
// made again by the jobs ("scan missing").
package native

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// Instance is the name of the Pocket library in the ID map.
const Instance = "native"

// Options configure the library.
type Options struct {
	Dir      string  // LIBRARY_DIR
	W        *sql.DB // the one writer connection
	R        *sql.DB // read-only pool (nil: W)
	Log      *slog.Logger
	Workers  Workers
	Video    VideoOptions
	TrashFor time.Duration // how long a photo stays in Recently deleted (0: 30 days)
	Timezone *time.Location
	// PublicURL is where the app is reached; ShareURL where shared links are
	// opened, when that is another address (a proxy that lets only /s/ in).
	PublicURL, ShareURL string
	// LinkKey signs shared links (derived from DATA_DIR/secret.key); without it there are none.
	LinkKey []byte
}

// Workers are how many jobs of each kind run at once. Zero picks from the
// memory the app has (see AutoWorkers).
type Workers struct {
	Metadata  int
	Thumbnail int
	Video     int
}

// VideoOptions are how playable copies are made.
type VideoOptions struct {
	Height int    // the copy's height at most (0: 720)
	Accel  string // "" (software), "qsv" or "vaapi": needs /dev/dri in the container
	Device string // the render node for vaapi (default /dev/dri/renderD128)
}

// Service is the Pocket library of one install: every person's library goes
// through it (Lib is one person's view).
type Service struct {
	dir   string
	w, r  *sql.DB
	log   *slog.Logger
	work  Workers
	video VideoOptions
	trash time.Duration
	tz    *time.Location
	tools tools

	linkKey  []byte // shared links (links.go)
	shareURL string

	zscaleOnce sync.Once // whether ffmpeg can tone-map HDR (render.go), asked once
	zscale     bool

	wakeMu  sync.Mutex
	wakeCh  chan struct{}
	ingest  sync.Mutex // new originals are written one at a time per process
	renders chan struct{}
	exif    *exifTool
	now     func() time.Time
	quiet   atomic.Bool // SetQuiet

	ml          mlState      // the ML add-on (ml.go)
	vec         vecIndex     // smart search's vectors in memory
	texts       textVecs     // the vectors of recent searches
	views       viewCache    // month lists and visible photos until the catalog changes (viewcache.go)
	personViews viewCache    // the same for a person's photos (they change with faces too)
	partners    partnerCache // household partner shares shown in timeline (partners.go)
	faces       faceCache    // each person's faces with vectors, for matching new ones (faces.go)
	dupScan     atomic.Bool  // a duplicates scan is running (duplicates.go)
	extScans    sync.Map     // external library IDs currently being scanned (external.go)
}

// Open prepares LIBRARY_DIR and the catalog. It starts nothing: Start runs the jobs.
func Open(o Options) (*Service, error) {
	s, err := OpenCatalog(o)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{"originals", "derived", "thumbs", "encoded", ".incoming"} {
		if err := os.MkdirAll(filepath.Join(s.dir, d), 0o750); err != nil {
			return nil, fmt.Errorf("library folder: %w", err)
		}
	}
	// an upload cut off when the app stopped never made it into the catalog
	if ents, err := os.ReadDir(filepath.Join(s.dir, ".incoming")); err == nil {
		for _, e := range ents {
			_ = os.RemoveAll(filepath.Join(s.dir, ".incoming", e.Name())) // files, and the folders of edits (edits.go)
		}
	}
	if s.tools.exiftool != "" {
		s.exif = newExifTool(s.tools.exiftool, s.tz)
	}
	return s, nil
}

// OpenCatalog is the library without touching its folders or starting
// helpers: what a second process (pocket-photos backup-begin) needs next to
// the running app.
func OpenCatalog(o Options) (*Service, error) {
	if o.Dir == "" {
		return nil, errors.New("LIBRARY_DIR is not set")
	}
	if o.W == nil {
		return nil, errors.New("no database")
	}
	if o.R == nil {
		o.R = o.W
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.TrashFor <= 0 {
		o.TrashFor = 30 * 24 * time.Hour
	}
	if o.Timezone == nil {
		o.Timezone = time.Local
	}
	if o.Video.Height <= 0 {
		o.Video.Height = 720
	}
	if o.Video.Device == "" {
		o.Video.Device = "/dev/dri/renderD128"
	}
	dir, err := filepath.Abs(o.Dir)
	if err != nil {
		return nil, err
	}
	s := &Service{dir: dir, w: o.W, r: o.R, log: o.Log, work: o.Workers, video: o.Video, trash: o.TrashFor, tz: o.Timezone, now: time.Now,
		linkKey: o.LinkKey, shareURL: strings.TrimRight(firstNonEmpty(o.ShareURL, o.PublicURL), "/")}
	s.tools = findTools()
	if s.work.Metadata <= 0 || s.work.Thumbnail <= 0 || s.work.Video <= 0 {
		auto := AutoWorkers(memoryLimit())
		if s.work.Metadata <= 0 {
			s.work.Metadata = auto.Metadata
		}
		if s.work.Thumbnail <= 0 {
			s.work.Thumbnail = auto.Thumbnail
		}
		if s.work.Video <= 0 {
			s.work.Video = auto.Video
		}
	}
	s.renders = make(chan struct{}, max(1, s.work.Thumbnail))
	return s, nil
}

// Dir is LIBRARY_DIR.
func (s *Service) Dir() string { return s.dir }

// Tools says which helper programs were found (shown in Settings → Library).
func (s *Service) Tools() map[string]bool {
	return map[string]bool{"vipsthumbnail": s.tools.vips != "", "exiftool": s.tools.exiftool != "", "ffmpeg": s.tools.ffmpeg != "", "ffprobe": s.tools.ffprobe != "", "dcraw_emu": s.tools.dcraw != ""}
}

// WorkerLimits are the limits in use.
func (s *Service) WorkerLimits() Workers { return s.work }

// Close stops the long-running helpers.
// SetQuiet stops the library's own upkeep from changing it (emptying the
// trash): an old library kept read-only after a switch.
func (s *Service) SetQuiet(q bool) { s.quiet.Store(q) }

func (s *Service) Close() {
	if s.exif != nil {
		s.exif.Close()
	}
}

// User is who a library is opened for.
type User struct {
	ID    int64
	Email string
	Name  string
}

// For is a person's library.
func (s *Service) For(u User) *Lib { return &Lib{s: s, u: u} }

func (s *Service) abs(rel string) string {
	if filepath.IsAbs(rel) {
		return rel // read-in-place external library file
	}
	return filepath.Join(s.dir, filepath.FromSlash(rel))
}

func (s *Service) stamp() string { return s.now().UTC().Format(time.RFC3339Nano) }

// tools are the helper programs the jobs use when they are there.
type tools struct {
	vips, exiftool, ffmpeg, ffprobe, dcraw string
	vipsCLI                                string // vips itself: the viewer's edits (crop, rotate, mirror)
}

func findTools() tools {
	look := func(n string) string {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
		return ""
	}
	return tools{vips: look("vipsthumbnail"), exiftool: look("exiftool"), ffmpeg: look("ffmpeg"), ffprobe: look("ffprobe"), dcraw: look("dcraw_emu"), vipsCLI: look("vips")}
}

// memoryLimit is the container's memory limit in bytes (cgroup v2 or v1), 0 when unknown.
func memoryLimit() int64 {
	for _, p := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		v := strings.TrimSpace(string(b))
		if v == "max" {
			return 0
		}
		var n int64
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 && n < 1<<50 {
			return n
		}
	}
	return 0
}

// AutoWorkers are worker limits for a memory budget. A picture job (libvips,
// shrink-on-load) stays near 150 MB for a 48 MP HEIC; a video job (ffmpeg,
// 720p H.264) near 250 MB; a metadata job reads a few kilobytes. Below 1 GB
// everything runs one at a time, so a bulk import or a move fits a 512 MB
// container and a Raspberry Pi.
func AutoWorkers(limit int64) Workers {
	switch {
	case limit > 0 && limit < 1<<30:
		return Workers{Metadata: 1, Thumbnail: 1, Video: 1}
	case limit > 0 && limit < 3<<30:
		return Workers{Metadata: 2, Thumbnail: 2, Video: 1}
	default:
		return Workers{Metadata: 4, Thumbnail: 3, Video: 1}
	}
}

// Lib is one person's Pocket library.
type Lib struct {
	s *Service
	u User
}

var _ library.Library = (*Lib)(nil)

func (l *Lib) Driver() string   { return library.DriverNative }
func (l *Lib) Instance() string { return Instance }

// Service is the library this view belongs to.
func (l *Lib) Service() *Service { return l.s }

// Context helpers for queries.
func (s *Service) qr(ctx context.Context, q string, args ...any) *sql.Row {
	return s.r.QueryRowContext(ctx, q, args...)
}
