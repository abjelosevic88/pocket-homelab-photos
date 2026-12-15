package native

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/cloud"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/geonames"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mlclient"
)

// The kinds of jobs.
const (
	jobMetadata  = "metadata"
	jobThumbnail = "thumbnail"
	jobVideo     = "video"
)

// maxAttempts is how often a job is tried before it is left as failed (Settings → Library shows it).
const maxAttempts = 5

// Kick wakes the workers (new work was queued).
func (s *Service) Kick() {
	s.wakeMu.Lock()
	if s.wakeCh != nil {
		close(s.wakeCh)
	}
	s.wakeCh = make(chan struct{})
	s.wakeMu.Unlock()
}

func (s *Service) woken() <-chan struct{} {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	if s.wakeCh == nil {
		s.wakeCh = make(chan struct{})
	}
	return s.wakeCh
}

// Start runs the workers and the upkeep until ctx ends.
func (s *Service) Start(ctx context.Context) {
	// jobs that were running when the app stopped run again (they are retry-safe)
	if _, err := s.w.ExecContext(ctx, `UPDATE native_jobs SET state='queued', run_after=? WHERE state='running'`, s.stamp()); err != nil {
		s.log.Warn("library jobs: requeue", "error", err)
	}
	s.CatchUp(ctx, true)
	for kind, n := range map[string]int{jobMetadata: s.work.Metadata, jobThumbnail: s.work.Thumbnail, jobVideo: s.work.Video} {
		for i := 0; i < n; i++ {
			go s.worker(ctx, kind)
		}
	}
	// the ML add-on's work: one photo at a time per feature (the add-on is the limit)
	for _, kind := range mlJobs {
		go s.mlWorker(ctx, kind)
	}
	go s.mlWatch(ctx)
	go s.upkeep(ctx)
	go func() { // thumbnails of an older kind, made again (rethumb.go)
		for {
			if _, done := s.remakeThumbs(ctx); done {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Minute):
			}
		}
	}()
	s.log.Info("Pocket library", "dir", s.dir, "workers", fmt.Sprintf("metadata %d, pictures %d, video %d", s.work.Metadata, s.work.Thumbnail, s.work.Video),
		"vipsthumbnail", s.tools.vips != "", "exiftool", s.tools.exiftool != "", "ffmpeg", s.tools.ffmpeg != "")
}

func (s *Service) upkeep(ctx context.Context) {
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	last := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-minute.C:
		}
		if err := s.FlushDeferred(ctx); err != nil {
			s.log.Warn("library: deletions held for a backup", "error", err)
		}
		if time.Since(last) > time.Hour && !s.quiet.Load() {
			last = time.Now()
			if libs, err := s.ExternalLibs(ctx, 0); err == nil {
				for _, ext := range libs {
					if _, err := s.ScanExternal(ctx, ext.ID); err != nil {
						s.log.Warn("library: external scan", "id", ext.ID, "path", ext.Path, "error", err)
					}
				}
			}
			s.CatchUp(ctx, false)
			if n, err := s.EmptyTrash(ctx); err != nil {
				s.log.Warn("library: empty the trash", "error", err)
			} else if n > 0 {
				s.log.Info("library: removed from Recently deleted for good", "count", n)
			}
		}
	}
}

// RunPending runs every queued job now, in this goroutine (tests, the CLI).
func (s *Service) RunPending(ctx context.Context) error {
	for {
		did := false
		for _, kind := range []string{jobMetadata, jobThumbnail, jobVideo, jobEmbed, jobFaces, jobOCR} {
			if contains(mlJobs, kind) {
				if _, _, ok := s.mlReady(ctx, kind); !ok {
					continue
				}
			}
			for {
				ok, err := s.runOne(ctx, kind)
				if err != nil {
					return err
				}
				if !ok {
					break
				}
				did = true
			}
		}
		if !did {
			// one started in the background (CatchUpML) finishes first: it is
			// part of the work pending, and this one checks what it left
			for s.dupScan.Load() && ctx.Err() == nil {
				time.Sleep(5 * time.Millisecond)
			}
			s.scanDuplicates(ctx)
			return nil
		}
	}
}

func (s *Service) worker(ctx context.Context, kind string) {
	for ctx.Err() == nil {
		wake := s.woken()
		ok, err := s.runOne(ctx, kind)
		if err != nil && ctx.Err() == nil {
			s.log.Warn("library jobs", "kind", kind, "error", err)
		}
		if ok {
			continue
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-time.After(15 * time.Second):
		}
	}
}

// runOne claims and runs one job of a kind; false when there was none.
func (s *Service) runOne(ctx context.Context, kind string) (bool, error) {
	now := s.stamp()
	var id int64
	var asset string
	var attempts int
	err := s.w.QueryRowContext(ctx, `UPDATE native_jobs SET state='running', attempts=attempts+1, updated_at=?
		WHERE id = (SELECT id FROM native_jobs WHERE kind=? AND state='queued' AND run_after<=? ORDER BY run_after<>'', id LIMIT 1)
		RETURNING id, asset_id, attempts`, now, kind, now).Scan(&id, &asset, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	jctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	jerr := s.do(jctx, kind, asset)
	cancel()
	if ctx.Err() != nil {
		// the app is stopping: the job runs again at the next start
		_, _ = s.w.ExecContext(context.WithoutCancel(ctx), `UPDATE native_jobs SET state='queued', attempts=attempts-1 WHERE id=?`, id)
		return false, ctx.Err()
	}
	bg := context.WithoutCancel(ctx)
	if errors.Is(jerr, mlclient.ErrLoading) {
		// an on-demand model (e.g. buffalo_l) is still downloading/loading: wait without counting a try
		_, err = s.w.ExecContext(bg, `UPDATE native_jobs SET state='queued', attempts=attempts-1, updated_at=? WHERE id=?`, s.stamp(), id)
		return false, err
	}
	if errors.Is(jerr, mlclient.ErrUnavailable) {
		// the ML add-on went away: the job waits for it, not counted as a try
		s.markMLDown(jerr)
		_, err = s.w.ExecContext(bg, `UPDATE native_jobs SET state='queued', attempts=attempts-1, updated_at=? WHERE id=?`, s.stamp(), id)
		return false, err
	}
	if jerr == nil {
		_, err = s.w.ExecContext(bg, `DELETE FROM native_jobs WHERE id=?`, id)
		return true, err
	}
	gone := errors.Is(jerr, errGone)
	if gone || attempts >= maxAttempts {
		_, err = s.w.ExecContext(bg, `UPDATE native_jobs SET state='failed', error=?, updated_at=? WHERE id=?`, short(jerr.Error()), s.stamp(), id)
		if kind == jobMetadata && !gone {
			s.metadataFailed(bg, asset, jerr)
		}
		s.log.Warn("library job failed", "kind", kind, "asset", asset, "attempts", attempts, "error", jerr)
		return true, err
	}
	wait := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour}[min(attempts-1, 3)]
	_, err = s.w.ExecContext(bg, `UPDATE native_jobs SET state='queued', error=?, run_after=?, updated_at=? WHERE id=?`,
		short(jerr.Error()), s.now().Add(wait).UTC().Format(time.RFC3339Nano), s.stamp(), id)
	return true, err
}

var errGone = errors.New("the photo is no longer in the library")

func short(s string) string {
	if len(s) > 500 {
		return s[:500]
	}
	return s
}

func (s *Service) do(ctx context.Context, kind, id string) error {
	a, err := s.get(ctx, s.w, id)
	if errors.Is(err, library.ErrNotFound) {
		return errGone
	}
	if err != nil {
		return err
	}
	if _, err := os.Stat(s.abs(a.Path)); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: the original %s is missing", errGone, a.Path)
	}
	switch kind {
	case jobMetadata:
		return s.doMetadata(ctx, a)
	case jobThumbnail:
		return s.doThumbnail(ctx, a)
	case jobVideo:
		return s.doVideo(ctx, a)
	case jobEmbed, jobFaces, jobOCR:
		return s.doML(ctx, kind, a)
	}
	return fmt.Errorf("unknown job %q", kind)
}

func (s *Service) enqueue(ctx context.Context, kind, id string) error {
	now := s.stamp()
	_, err := s.w.ExecContext(ctx, `INSERT INTO native_jobs(kind, asset_id, run_after, created_at, updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(kind, asset_id) DO UPDATE SET state='queued', attempts=0, error='', run_after=excluded.run_after, updated_at=excluded.updated_at`, kind, id, now, now, now)
	return err
}

// metadataFailed shows a photo whose metadata can't be read anyway (with the date it came with), and still tries its pictures.
func (s *Service) metadataFailed(ctx context.Context, id string, err error) {
	_, _ = s.w.ExecContext(ctx, `UPDATE native_assets SET status='failed', error=? WHERE id=? AND status='new'`, short(err.Error()), id)
	_ = s.enqueue(ctx, jobThumbnail, id)
	if a, e := s.get(ctx, s.w, id); e == nil && a.Kind == "video" {
		_ = s.enqueue(ctx, jobVideo, id)
	}
	s.Kick()
}

// ---- metadata ----

func (s *Service) doMetadata(ctx context.Context, a *row) error {
	file := s.abs(a.Path)
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	m, _ := cloud.ReadMeta(f, a.Size, a.Mime)
	f.Close()
	var x exifData
	if s.exif != nil {
		if x, err = s.exif.Read(ctx, file); err != nil {
			s.log.Debug("exiftool", "asset", a.ID, "error", err)
		}
	}
	var p *probe
	if a.Kind == "video" {
		if p, err = s.probe(ctx, file); err != nil && s.tools.ffprobe != "" {
			return fmt.Errorf("read the video: %w", err)
		}
	}
	if m == nil && x == nil && p == nil {
		if s.exif == nil {
			m = &cloud.Meta{} // nothing can read it here: the dates it came with
		} else {
			return errors.New("no metadata could be read from the file")
		}
	}
	if m == nil {
		m = &cloud.Meta{}
	}

	// when: the clock where it was taken, and the moment when the zone is known
	var clock time.Time
	var zone *time.Location
	if x != nil {
		for _, k := range []string{"SubSecDateTimeOriginal", "DateTimeOriginal", "CreationDate", "CreateDate"} {
			if c, z, ok := exifClock(x.str(k)); ok {
				clock, zone = c, z
				if zone == nil && (k == "DateTimeOriginal" || k == "SubSecDateTimeOriginal") {
					zone = zoneOf(x.str("OffsetTimeOriginal", "OffsetTime"))
				}
				if zone == nil && k == "CreateDate" && a.Kind == "video" {
					// QuickTime keeps UTC: the clock is the box's zone's
					clock, zone = clock.In(time.UTC).In(s.tz), s.tz
					clock = time.Date(clock.Year(), clock.Month(), clock.Day(), clock.Hour(), clock.Minute(), clock.Second(), 0, time.UTC)
				}
				break
			}
		}
	}
	if clock.IsZero() && !m.Taken.IsZero() {
		t := m.Taken
		if a.Kind == "video" {
			t = t.In(s.tz)
			zone = s.tz
		} else if t.Location() != time.UTC {
			zone = t.Location()
		}
		clock = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	}
	if clock.IsZero() {
		if t, err := time.Parse(time.RFC3339, a.FileModified); err == nil && t.Year() > 1900 {
			t = t.In(s.tz)
			clock, zone = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC), s.tz
		}
	}
	takenLocal, taken, sortAt := "", "", a.SortAt
	if !clock.IsZero() {
		takenLocal = clockString(clock)
		sortAt = takenLocal
		if zone != nil {
			taken = time.Date(clock.Year(), clock.Month(), clock.Day(), clock.Hour(), clock.Minute(), clock.Second(), 0, zone).Format(time.RFC3339)
		}
	}

	width, height, orient := m.Width, m.Height, m.Orientation
	if x != nil {
		if w, ok := x.num("ImageWidth", "ExifImageWidth"); ok && w > 0 {
			width = int(w)
			if h, ok := x.num("ImageHeight", "ExifImageHeight"); ok {
				height = int(h)
			}
			if o, ok := x.num("Orientation"); ok {
				orient = int(o)
			}
			if orient >= 5 && orient <= 8 {
				width, height = height, width
			}
		} else if o, ok := x.num("Orientation"); ok {
			orient = int(o)
		}
	}
	var dur int64 = m.DurationMs
	codec := ""
	if p != nil {
		width, height, codec = p.Width, p.Height, p.Codec
		if p.Duration > 0 {
			dur = int64(p.Duration * 1000)
		}
	} else if x != nil && a.Kind == "video" {
		if d, ok := x.num("Duration"); ok {
			dur = int64(d * 1000)
		}
	}

	var lat, lon sql.NullFloat64
	if x != nil {
		if la, ok := x.num("GPSLatitude"); ok {
			if lo, ok := x.num("GPSLongitude"); ok {
				lat, lon = sql.NullFloat64{Float64: la, Valid: true}, sql.NullFloat64{Float64: lo, Valid: true}
			}
		}
	}
	if !lat.Valid && m.Lat != nil && m.Lon != nil {
		lat, lon = sql.NullFloat64{Float64: *m.Lat, Valid: true}, sql.NullFloat64{Float64: *m.Lon, Valid: true}
	}
	if lat.Valid && (math.Abs(lat.Float64) > 90 || math.Abs(lon.Float64) > 180 || lat.Float64 == 0 && lon.Float64 == 0) {
		lat, lon = sql.NullFloat64{}, sql.NullFloat64{}
	}

	mk, model := m.Make, m.Model
	var lens, exposure, contentID, desc string
	var fnum, focal sql.NullFloat64
	var iso sql.NullInt64
	rating := 0
	if x != nil {
		mk, model = firstNonEmpty(x.str("Make"), mk), firstNonEmpty(x.str("Model"), model)
		lens = x.str("LensModel")
		if v, ok := x.num("FNumber"); ok && v > 0 {
			fnum = sql.NullFloat64{Float64: v, Valid: true}
		}
		if v, ok := x.num("FocalLength"); ok && v > 0 {
			focal = sql.NullFloat64{Float64: v, Valid: true}
		}
		if v, ok := x.num("ISO"); ok && v > 0 {
			iso = sql.NullInt64{Int64: int64(v), Valid: true}
		}
		if v, ok := x.num("ExposureTime"); ok && v > 0 {
			exposure = exposureText(v)
		}
		contentID = x.str("ContentIdentifier")
		desc = firstNonEmpty(x.str("ImageDescription"), x.str("Description"), x.str("Caption-Abstract"))
		if r, ok := x.num("Rating"); ok && r >= 1 && r <= 5 {
			rating = int(r)
		}
	}
	if len(desc) > 2000 {
		desc = desc[:2000]
	}

	// the place's name, offline (GeoNames); a name the photo already has (moved in with it) stays
	var city, state, country string
	if lat.Valid {
		if p, ok := geonames.Lookup(lat.Float64, lon.Float64); ok {
			city, state, country = p.City, p.State, p.Country
		}
	}

	_, err = s.w.ExecContext(ctx, `UPDATE native_assets SET taken_local=?, taken=?, sort_at=?, width=?, height=?, orientation=?, duration_ms=?,
		city=CASE WHEN city='' AND country='' THEN ? ELSE city END, state=CASE WHEN city='' AND country='' THEN ? ELSE state END,
		country=CASE WHEN city='' AND country='' THEN ? ELSE country END,
		lat=?, lon=?, make=?, model=?, lens=?, f_number=?, exposure=?, iso=?, focal_length=?, content_id=?,
		description=CASE WHEN description='' THEN ? ELSE description END, rating=CASE WHEN rating=0 THEN ? ELSE rating END,
		video_codec=?, status='ready', error='', meta_at=? WHERE id=?`,
		takenLocal, taken, sortAt, width, height, orient, dur, city, state, country, lat, lon, mk, model, lens, fnum, exposure, iso, focal, contentID,
		desc, rating, codec, s.stamp(), a.ID)
	if err != nil {
		return err
	}
	a, err = s.get(ctx, s.w, a.ID)
	if err != nil {
		return err
	}
	if err := s.enqueue(ctx, jobThumbnail, a.ID); err != nil {
		return err
	}
	if a.Kind == "video" {
		if err := s.enqueue(ctx, jobVideo, a.ID); err != nil {
			return err
		}
	}
	s.pair(ctx, a)
	if a.Kind == "image" {
		if err := s.extractMotion(ctx, a, x); err != nil {
			s.log.Warn("motion photo", "asset", a.ID, "error", err)
		}
	}
	s.Kick()
	return nil
}

func exposureText(v float64) string {
	if v < 1 && v > 0 {
		return fmt.Sprintf("1/%d", int(math.Round(1/v)))
	}
	return fmt.Sprintf("%g", math.Round(v*10)/10)
}

// pair joins a Live Photo's picture and video (uploaded as two files, in any
// order): by Apple's ContentIdentifier when both have it, else by the same
// name taken within a few seconds, when the video is a short clip.
func (s *Service) pair(ctx context.Context, a *row) {
	if a.LiveOf.Valid || a.DerivedFrom.Valid || a.LiveVideoID.Valid {
		return
	}
	other := "video"
	if a.Kind == "video" {
		other = "image"
	}
	var match string
	if a.ContentID != "" {
		_ = s.w.QueryRowContext(ctx, `SELECT id FROM native_assets WHERE owner_id=? AND content_id=? AND kind=? AND id<>? AND status<>'new'
			AND live_of IS NULL AND live_video_id IS NULL ORDER BY added_at LIMIT 1`, a.Owner, a.ContentID, other, a.ID).Scan(&match)
	}
	if match == "" {
		stem := strings.TrimSuffix(a.Name, path.Ext(a.Name))
		// the range on lower(name) finds the names in the index (native_assets_stem):
		// the LIKE alone read every photo of the person, for every photo read
		low := asciiLower(stem)
		rows, err := s.w.QueryContext(ctx, `SELECT `+rowCols+` FROM native_assets a WHERE a.owner_id=? AND a.kind=? AND a.id<>? AND a.status<>'new'
			AND a.live_of IS NULL AND a.live_video_id IS NULL AND a.derived_from IS NULL AND a.name LIKE ? ESCAPE '\'
			AND lower(a.name) >= ? AND lower(a.name) < ?`,
			a.Owner, other, a.ID, likeEscape(stem)+".%", low+".", low+"/")
		if err != nil {
			return
		}
		var cands []*row
		for rows.Next() {
			if r, err := scanRow(rows); err == nil {
				cands = append(cands, r)
			}
		}
		rows.Close()
		for _, c := range cands {
			img, vid := a, c
			if a.Kind == "video" {
				img, vid = c, a
			}
			if !strings.EqualFold(strings.TrimSuffix(img.Name, path.Ext(img.Name)), strings.TrimSuffix(vid.Name, path.Ext(vid.Name))) {
				continue
			}
			if img.ContentID != "" && vid.ContentID != "" && img.ContentID != vid.ContentID {
				continue
			}
			if vid.DurationMS <= 0 || vid.DurationMS > 6000 {
				continue
			}
			if !takenTogether(img, vid) {
				continue
			}
			match = c.ID
			break
		}
	}
	if match == "" {
		return
	}
	img, vid := a.ID, match
	if a.Kind == "video" {
		img, vid = match, a.ID
	}
	s.link(ctx, img, vid, false)
}

// takenTogether says whether a picture and a clip were taken within a few
// seconds: by the moment when both know their zone, else by the clock.
func takenTogether(img, vid *row) bool {
	if img.Taken != "" && vid.Taken != "" {
		ti, e1 := time.Parse(time.RFC3339, img.Taken)
		tv, e2 := time.Parse(time.RFC3339, vid.Taken)
		if e1 == nil && e2 == nil {
			return math.Abs(ti.Sub(tv).Seconds()) <= 3
		}
	}
	ti, e1 := time.Parse("2006-01-02T15:04:05", img.SortAt)
	tv, e2 := time.Parse("2006-01-02T15:04:05", vid.SortAt)
	return e1 == nil && e2 == nil && math.Abs(ti.Sub(tv).Seconds()) <= 3
}

// link makes vid the moving part of img (a Live Photo or a motion photo).
func (s *Service) link(ctx context.Context, img, vid string, derived bool) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	r1, err := tx.ExecContext(ctx, `UPDATE native_assets SET live_video_id=? WHERE id=? AND live_video_id IS NULL`, vid, img)
	if err != nil {
		return
	}
	if n, _ := r1.RowsAffected(); n != 1 {
		return
	}
	// the video follows its picture: out of the timeline, into the trash or the archive with it
	if _, err := tx.ExecContext(ctx, `UPDATE native_assets SET live_of=?, trashed_at=(SELECT trashed_at FROM native_assets WHERE id=?),
		archived=(SELECT archived FROM native_assets WHERE id=?) WHERE id=?`, img, img, img, vid); err != nil {
		return
	}
	if !derived {
		// a video someone put in an album on its own before it was paired: the album keeps its picture
		_, _ = tx.ExecContext(ctx, `INSERT OR IGNORE INTO native_album_assets(album_id, asset_id, added_by, added_at)
			SELECT album_id, ?, added_by, added_at FROM native_album_assets WHERE asset_id=?`, img, vid)
		_, _ = tx.ExecContext(ctx, `DELETE FROM native_album_assets WHERE asset_id=?`, vid)
	}
	_ = tx.Commit()
}

// extractMotion cuts the video out of a motion photo (Google's MicroVideo /
// MotionPhoto JPEG with an MP4 after the picture, Samsung's HEIC with an
// mpvd box) into derived/, as the picture's hidden video. The original is
// read, never changed.
func (s *Service) extractMotion(ctx context.Context, a *row, x exifData) error {
	if a.LiveVideoID.Valid || a.Size > 256<<20 {
		return nil
	}
	if a.Mime != "image/jpeg" && a.Mime != "image/heic" && a.Mime != "image/heif" {
		return nil
	}
	f, err := os.Open(s.abs(a.Path))
	if err != nil {
		return err
	}
	defer f.Close()
	start, end := motionByXMP(x, a.Size)
	if start < 0 && a.Mime == "image/jpeg" {
		start, end = findMP4(f, a.Size), a.Size
	} else if start < 0 {
		start, end = findBox(f, a.Size, "mpvd")
	}
	if start <= 0 || end-start < 1024 {
		return nil
	}
	var head [12]byte
	if _, err := f.ReadAt(head[:], start); err != nil || string(head[4:8]) != "ftyp" {
		return nil
	}
	// an asset made for this picture before (the job ran again) is linked, not made twice
	var have string
	_ = s.w.QueryRowContext(ctx, `SELECT id FROM native_assets WHERE derived_from=? AND derived_from IS NOT NULL`, a.ID).Scan(&have)
	if have != "" {
		s.link(ctx, a.ID, have, true)
		return nil
	}
	rel := derivedPath(a.Owner, a.ID)
	dst := s.abs(rel)
	if err := os.MkdirAll(path.Dir(dst), 0o750); err != nil {
		return err
	}
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha1.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.NewSectionReader(f, start, end-start))
	if err == nil {
		err = out.Sync()
	}
	out.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if id, err := s.byChecksum(ctx, a.Owner, sum); err == nil {
		_ = os.Remove(dst) // the same clip was uploaded on its own
		s.link(ctx, a.ID, id, false)
		return nil
	}
	id := NewID()
	now := s.stamp()
	name := strings.TrimSuffix(a.Name, path.Ext(a.Name)) + ".mp4"
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO native_assets(id, owner_id, checksum, path, name, mime, kind, size, taken_local, taken, sort_at, added_at,
		file_modified, live_of, derived_from, archived, trashed_at)
		VALUES(?,?,?,?,?,'video/mp4','video',?,?,?,?,?,?,?,?,?,?)`, id, a.Owner, sum, rel, name, n, a.TakenLocal, a.Taken, a.SortAt, now,
		a.FileModified, a.ID, a.ID, a.Archived, a.TrashedAt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE native_assets SET live_video_id=? WHERE id=?`, id, a.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO native_jobs(kind, asset_id, run_after, created_at, updated_at) VALUES('metadata', ?, ?, ?, ?)`, id, now, now, now); err != nil {
		return err
	}
	return tx.Commit()
}

// motionByXMP is where the video of a motion photo is, by what its XMP says:
// Google's Motion Photo format (Camera:MotionPhoto with a Container:Directory
// of the items after the picture: Pixel, recent Samsung and others, JPEG or
// HEIC) or the older MicroVideo (GCamera:MicroVideoOffset, bytes from the
// end). -1 when it says nothing; what is there is still checked to be an MP4.
func motionByXMP(x exifData, size int64) (start, end int64) {
	if x == nil {
		return -1, -1
	}
	sem, lens, pads := x.list("DirectoryItemSemantic"), x.list("DirectoryItemLength"), x.list("DirectoryItemPadding")
	mimes := x.list("DirectoryItemMime")
	for i, s := range sem {
		if !strings.EqualFold(s, "MotionPhoto") || i >= len(lens) {
			continue
		}
		if i < len(mimes) && mimes[i] != "" && !strings.HasPrefix(mimes[i], "video/") {
			continue
		}
		// the items are one after the other at the end of the file, each
		// followed by its padding: the video starts what is after the items before it
		start, end = size, size
		for j := len(sem) - 1; j >= i; j-- {
			if j >= len(lens) {
				return -1, -1
			}
			n, err1 := strconv.ParseInt(lens[j], 10, 64)
			var pad int64
			if j < len(pads) && pads[j] != "" {
				var err error
				if pad, err = strconv.ParseInt(pads[j], 10, 64); err != nil {
					pad = -1
				}
			}
			if err1 != nil || n <= 0 || pad < 0 {
				return -1, -1
			}
			if j > i {
				start -= n + pad
				end = start
			} else {
				end -= pad
				start = end - n
			}
		}
		if start > 0 && start < end {
			return start, end
		}
		return -1, -1
	}
	if off, ok := x.num("MicroVideoOffset"); ok && off > 16 && int64(off) < size {
		return size - int64(off), size
	}
	return -1, -1
}

// findMP4 finds an MP4 appended after a JPEG: an ftyp box after the picture's
// end. The file is read a window at a time (1 MiB and the KiB before it, for
// the end of the picture), not whole: a bulk import reading many photos at
// once holds a few MiB, not each photo's size.
func findMP4(r io.ReaderAt, size int64) int64 {
	return findMP4Window(r, size, 1<<20)
}

func findMP4Window(r io.ReaderAt, size int64, chunk int64) int64 {
	if size > 128<<20 || size < 4096 {
		return -1
	}
	const back = 1024 + 4 // what a match looks at before the box: the KiB before it
	buf := make([]byte, min(size, chunk+back+8))
	for off := int64(1024); off < size; off += chunk {
		// the window: the bytes before off a match looks back at, the chunk
		// where "ftyp" may start, and the bytes after it a match reads
		lo := max(0, off-back)
		hi := min(size, off+chunk+8)
		b := buf[:hi-lo]
		if _, err := r.ReadAt(b, lo); err != nil && !errors.Is(err, io.EOF) {
			return -1
		}
		from := int(off - lo)
		stop := int(min(off+chunk, size) - lo) // "ftyp" starting here or later is the next window's
		for from < stop {
			i := bytes.Index(b[from:], []byte("ftyp"))
			if i < 0 || from+i >= stop {
				break
			}
			p := from + i - 4 // the box starts 4 bytes before its type
			from += i + 4
			if lo+int64(p) < 1024 || p+12 > len(b) {
				continue
			}
			boxLen := binary.BigEndian.Uint32(b[p:])
			brand := string(b[p+8 : p+12])
			if boxLen < 16 || boxLen > 256 {
				continue
			}
			switch brand {
			case "isom", "mp41", "mp42", "avc1", "iso2", "iso4", "iso5", "iso6", "M4V ", "qt  ", "MSNV", "3gp4", "3gp5":
				// the picture before it ends with EOI (FF D9), possibly padded
				tail := b[max(0, p-64):p]
				if bytes.Contains(tail, []byte{0xFF, 0xD9}) || bytes.Contains(b[max(0, p-1024):p], []byte("MotionPhoto_Data")) {
					return lo + int64(p)
				}
			}
		}
	}
	return -1
}

// findBox finds a top-level ISO box and returns its payload.
func findBox(r io.ReaderAt, size int64, typ string) (start, end int64) {
	off := int64(0)
	for i := 0; i < 256 && off+8 <= size; i++ {
		var h [16]byte
		if _, err := r.ReadAt(h[:8], off); err != nil {
			return -1, -1
		}
		l := int64(binary.BigEndian.Uint32(h[:4]))
		hdr := int64(8)
		if l == 1 {
			if _, err := r.ReadAt(h[8:16], off+8); err != nil {
				return -1, -1
			}
			l = int64(binary.BigEndian.Uint64(h[8:16]))
			hdr = 16
		} else if l == 0 {
			l = size - off
		}
		if l < hdr || off+l > size {
			return -1, -1
		}
		if string(h[4:8]) == typ {
			return off + hdr, off + l
		}
		off += l
	}
	return -1, -1
}

// ---- pictures and videos ----

func (s *Service) doThumbnail(ctx context.Context, a *row) error {
	select {
	case s.renders <- struct{}{}:
		defer func() { <-s.renders }()
	case <-ctx.Done():
		return ctx.Err()
	}
	src, cleanup, err := s.still(ctx, a)
	if err != nil {
		return err
	}
	defer cleanup()
	preview := s.abs(thumbPath(a.Owner, a.ID, "preview"))
	if err := s.renderTo(ctx, src, preview, previewSize); err != nil {
		return err
	}
	thumb := s.abs(thumbPath(a.Owner, a.ID, "thumbnail"))
	if err := s.renderThumb(ctx, preview, thumb); err != nil {
		return err
	}
	hash := thumbhashOf(thumb)
	if _, err = s.w.ExecContext(ctx, `UPDATE native_assets SET thumbhash=?, thumb_at=? WHERE id=?`, hash, s.stamp(), a.ID); err != nil {
		return err
	}
	s.queueML(ctx, a)
	return nil
}

func (s *Service) doVideo(ctx context.Context, a *row) error {
	if a.Kind != "video" {
		return nil
	}
	p, err := s.probe(ctx, s.abs(a.Path))
	if err != nil {
		return err
	}
	enc := ""
	switch plan := p.videoPlan(); {
	case plan == "":
		if a.Encoded != "" {
			_ = os.Remove(s.abs(a.Encoded)) // made under older rules: the original plays as it is
		}
	case a.Encoded != "" && s.copyFits(ctx, p, a.Encoded):
		enc = a.Encoded // the copy made before still does (the job ran again)
	case plan == "remux":
		enc = encodedPath(a.Owner, a.ID)
		if err := s.remux(ctx, p, s.abs(a.Path), s.abs(enc)); err != nil {
			return err
		}
	default:
		enc = encodedPath(a.Owner, a.ID)
		if err := s.transcode(ctx, p, s.abs(a.Path), s.abs(enc)); err != nil {
			return err
		}
		if a.Encoded != "" && a.ThumbAt != "" && s.toneMap(p) != "" {
			// an HDR video's washed-out copy made again: its pictures were washed out too
			_ = s.enqueue(ctx, jobThumbnail, a.ID)
		}
	}
	_, err = s.w.ExecContext(ctx, `UPDATE native_assets SET encoded=?, video_codec=?, video_at=? WHERE id=?`, enc, p.Codec, s.stamp(), a.ID)
	return err
}

// copyFits says whether a playable copy made before is still right for the
// video: it plays, and an HDR video's copy was tone-mapped (tagged BT.709;
// copies made before 0.23.0 weren't and look washed out).
func (s *Service) copyFits(ctx context.Context, src *probe, rel string) bool {
	c, err := s.probe(ctx, s.abs(rel))
	if err != nil || !c.playable() {
		return false
	}
	return !src.hdr() || c.Transfer == "bt709" || s.toneMap(src) == ""
}

// CatchUp queues what is missing ("scan missing"): metadata never read,
// pictures or playable videos never made, or (full) made but gone from disk,
// as after a restore that left thumbs/ and encoded/ out.
func (s *Service) CatchUp(ctx context.Context, full bool) {
	now := s.stamp()
	q := func(kind, where string) {
		if _, err := s.w.ExecContext(ctx, `INSERT INTO native_jobs(kind, asset_id, run_after, created_at, updated_at)
			SELECT ?, id, ?, ?, ? FROM native_assets WHERE `+where+` ON CONFLICT(kind, asset_id) DO NOTHING`, kind, now, now, now); err != nil {
			s.log.Warn("library catch-up", "kind", kind, "error", err)
		}
	}
	q(jobMetadata, `status='new'`)
	q(jobThumbnail, `status<>'new' AND thumb_at='' AND live_of IS NULL`)
	q(jobVideo, `status<>'new' AND kind='video' AND video_at=''`)
	if full {
		rows, err := s.r.QueryContext(ctx, `SELECT id, owner_id, thumb_at<>'', encoded FROM native_assets WHERE thumb_at<>'' OR encoded<>''`)
		if err == nil {
			var lost, lostVideo []string
			for rows.Next() {
				var id, enc string
				var owner int64
				var thumbs bool
				if rows.Scan(&id, &owner, &thumbs, &enc) != nil {
					continue
				}
				if thumbs {
					if _, err := os.Stat(s.abs(thumbPath(owner, id, "thumbnail"))); errors.Is(err, os.ErrNotExist) {
						lost = append(lost, id)
					}
				}
				if enc != "" {
					if _, err := os.Stat(s.abs(enc)); errors.Is(err, os.ErrNotExist) {
						lostVideo = append(lostVideo, id)
					}
				}
			}
			rows.Close()
			for _, id := range lost {
				_, _ = s.w.ExecContext(ctx, `UPDATE native_assets SET thumb_at='' WHERE id=?`, id)
				_ = s.enqueue(ctx, jobThumbnail, id)
			}
			for _, id := range lostVideo {
				_, _ = s.w.ExecContext(ctx, `UPDATE native_assets SET video_at='', encoded='' WHERE id=?`, id)
				_ = s.enqueue(ctx, jobVideo, id)
			}
			if len(lost)+len(lostVideo) > 0 {
				s.log.Info("library: pictures and videos to make again", "pictures", len(lost), "videos", len(lostVideo))
			}
		}
	}
	s.Kick()
}

// asciiLower lowers A-Z only, as SQLite's lower() and LIKE do.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
