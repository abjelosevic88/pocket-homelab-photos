package native

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// The viewer's reversible edits (crop, rotate, mirror, adjust). The original is never
// touched: the edits are instructions in native_edits (live=1), and the
// photo's pictures are made again from the original with them applied, beside
// the unedited ones (thumbs/…/<id>-{thumbnail,preview,fullsize}-edited.*).
// Undoing them deletes the row and those pictures. The timeline, the viewer
// and shared links show the edited pictures; ?edited=false, faces and the ML
// add-on use the unedited ones.

const maxEdits = 20

// editedPaths are the edited pictures of an asset (relative to LIBRARY_DIR).
func editedPaths(owner int64, id string) []string {
	return []string{thumbPath(owner, id, "thumbnail-edited"), thumbPath(owner, id, "preview-edited"), thumbPath(owner, id, "fullsize-edited")}
}

// planEdits checks edits against a picture of w×h (upright) and returns the
// size after them and the edits in their plain form: angles 90, 180 or 270,
// an axis always named, nothing that changes nothing.
func planEdits(w, h int, edits []library.Edit) (int, int, []library.Edit, error) {
	if len(edits) > maxEdits {
		return 0, 0, nil, library.Errorf(library.ErrInvalid, fmt.Sprintf("at most %d edits", maxEdits))
	}
	out := make([]library.Edit, 0, len(edits))
	for _, e := range edits {
		switch e.Op {
		case "crop":
			if w <= 0 || h <= 0 {
				return 0, 0, nil, library.Errorf(library.ErrInvalid, "the photo's size isn't known yet: try again once its pictures are made")
			}
			// written so nothing can overflow: every value checked against the size first
			if e.X < 0 || e.Y < 0 || e.X >= w || e.Y >= h || e.Width < 1 || e.Height < 1 || e.Width > w-e.X || e.Height > h-e.Y {
				return 0, 0, nil, library.Errorf(library.ErrInvalid, fmt.Sprintf("the crop %dx%d at %d,%d is outside the %dx%d photo", e.Width, e.Height, e.X, e.Y, w, h))
			}
			if e.X == 0 && e.Y == 0 && e.Width == w && e.Height == h {
				continue
			}
			out = append(out, library.Edit{Op: "crop", X: e.X, Y: e.Y, Width: e.Width, Height: e.Height})
			w, h = e.Width, e.Height
		case "rotate":
			a := ((e.Angle % 360) + 360) % 360
			if a%90 != 0 {
				return 0, 0, nil, library.Errorf(library.ErrInvalid, "rotate by 90, 180 or 270 degrees")
			}
			if a == 0 {
				continue
			}
			out = append(out, library.Edit{Op: "rotate", Angle: a})
			if a != 180 {
				w, h = h, w
			}
		case "mirror":
			axis := e.Axis
			if axis == "" {
				axis = "horizontal"
			}
			if axis != "horizontal" && axis != "vertical" {
				return 0, 0, nil, library.Errorf(library.ErrInvalid, "mirror is horizontal or vertical")
			}
			out = append(out, library.Edit{Op: "mirror", Axis: axis})
		case "adjust":
			if e.Brightness < -100 || e.Brightness > 100 || e.Contrast < -100 || e.Contrast > 100 || e.Saturation < -100 || e.Saturation > 100 {
				return 0, 0, nil, library.Errorf(library.ErrInvalid, "brightness, contrast and saturation are between -100 and 100")
			}
			if e.Brightness == 0 && e.Contrast == 0 && e.Saturation == 0 {
				continue
			}
			out = append(out, library.Edit{Op: "adjust", Brightness: e.Brightness, Contrast: e.Contrast, Saturation: e.Saturation})
		default:
			return 0, 0, nil, library.Errorf(library.ErrInvalid, fmt.Sprintf("unknown edit %q: crop, rotate, mirror or adjust", e.Op))
		}
	}
	return w, h, out, nil
}

func (l *Lib) Edits(ctx context.Context, id string) ([]library.Edit, error) {
	a, err := l.asset(ctx, id)
	if err != nil {
		return nil, err
	}
	out, err := l.s.liveEdits(ctx, a.ID)
	if out == nil {
		out = []library.Edit{}
	}
	return out, err
}

// OriginalSize is the size of the photo as its original is (upright), whatever its edits.
func (l *Lib) OriginalSize(ctx context.Context, id string) (int, int, error) {
	a, err := l.asset(ctx, id)
	if err != nil {
		return 0, 0, err
	}
	return a.Width, a.Height, nil
}

// liveEdits are the viewer's edits of an asset (nil when it has none).
func (s *Service) liveEdits(ctx context.Context, id string) ([]library.Edit, error) {
	var raw string
	err := s.qr(ctx, `SELECT edits FROM native_edits WHERE asset_id=? AND live=1`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []library.Edit
	return out, json.Unmarshal([]byte(raw), &out)
}

func (l *Lib) SetEdits(ctx context.Context, id string, edits []library.Edit) error {
	a, err := l.own(ctx, id)
	if err != nil {
		return err
	}
	if a.Kind != "image" {
		return library.Errorf(library.ErrInvalid, "only photos can be edited")
	}
	if a.TrashedAt.Valid {
		return library.Errorf(library.ErrInvalid, "restore the photo before editing it")
	}
	w, h, plan, err := planEdits(a.Width, a.Height, edits)
	if err != nil {
		return err
	}
	if len(plan) == 0 {
		return l.ClearEdits(ctx, a.ID)
	}
	if err := l.s.canEdit(); err != nil {
		return err
	}
	unlock := assetLock(a.ID) // two saves of one photo never write its pictures at once
	defer unlock()
	hash, err := l.s.renderEdits(ctx, a, plan)
	if err != nil {
		return err
	}
	failures.Delete(a.ID + "/edited")
	b, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	_, err = l.s.w.ExecContext(ctx, `INSERT INTO native_edits(asset_id, edits, updated_at, live, width, height, thumbhash) VALUES(?,?,?,1,?,?,?)
		ON CONFLICT(asset_id) DO UPDATE SET edits=excluded.edits, updated_at=excluded.updated_at, live=1, width=excluded.width,
		height=excluded.height, thumbhash=excluded.thumbhash`, a.ID, string(b), l.s.stamp(), w, h, hash)
	return err
}

func (l *Lib) ClearEdits(ctx context.Context, id string) error {
	a, err := l.own(ctx, id)
	if err != nil {
		return err
	}
	unlock := assetLock(a.ID)
	defer unlock()
	if _, err := l.s.w.ExecContext(ctx, `DELETE FROM native_edits WHERE asset_id=? AND live=1`, a.ID); err != nil {
		return err
	}
	for _, rel := range editedPaths(a.Owner, a.ID) {
		l.s.remove(rel)
	}
	return nil
}

// canEdit says whether this install can make edited pictures (libvips).
func (s *Service) canEdit() error {
	if s.tools.vips == "" || s.tools.vipsCLI == "" {
		return library.Errorf(library.ErrUnavailable, "editing needs libvips (vips and vipsthumbnail), which this install doesn't have")
	}
	return nil
}

// editedPicture is the edited picture of an asset for a size (thumbnail,
// preview, fullsize), made again from its edits when it is missing (after a
// restore, which leaves pictures out).
func (s *Service) editedPicture(ctx context.Context, a *row, size string) (string, error) {
	rel := thumbPath(a.Owner, a.ID, size+"-edited")
	if _, err := os.Stat(s.abs(rel)); err == nil {
		return rel, nil
	}
	if err := s.canEdit(); err != nil {
		return "", err
	}
	unlock := assetLock(a.ID)
	defer unlock()
	if _, err := os.Stat(s.abs(rel)); err == nil { // made while this waited
		return rel, nil
	}
	if failedRecently(a.ID + "/edited") { // not tried again on every request
		return "", library.Errorf(library.ErrUnavailable, "the edited picture couldn't be made; it is tried again in a few minutes")
	}
	plan, err := s.liveEdits(ctx, a.ID)
	if err != nil {
		return "", err
	}
	if len(plan) == 0 {
		return "", library.Errorf(library.ErrNotFound, "this photo has no edits")
	}
	if _, err := s.renderEdits(ctx, a, plan); err != nil {
		rememberFailure(a.ID + "/edited")
		return "", err
	}
	return rel, nil
}

// renderEdits makes the edited pictures of an image: the full size one (a
// JPEG in sRGB, without metadata) from the original, then the preview and
// the thumbnail from that. It returns the edited thumbnail's ThumbHash.
func (s *Service) renderEdits(ctx context.Context, a *row, plan []library.Edit) (string, error) {
	select {
	case s.renders <- struct{}{}:
		defer func() { <-s.renders }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	fail := func(err error) (string, error) {
		return "", library.Errorf(library.ErrUnavailable, "the edited picture couldn't be made: "+err.Error())
	}
	src, cleanup, err := s.still(ctx, a)
	if err != nil {
		return fail(err)
	}
	defer cleanup()
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	work := filepath.Join(s.dir, ".incoming", "edit-"+a.ID+"-"+hex.EncodeToString(rnd[:]))
	if err := os.MkdirAll(work, 0o750); err != nil {
		return fail(err)
	}
	defer os.RemoveAll(work)

	// upright and in sRGB, at full size (">" never enlarges)
	cur := filepath.Join(work, "0.v")
	if _, err := run(ctx, 3*time.Minute, s.tools.vips, src, "--size", "100000x100000>", "--export-profile", "srgb", "-o", cur); err != nil {
		return fail(err)
	}
	pw, ph, err := s.vipsSize(ctx, cur)
	if err != nil {
		return fail(err)
	}
	// crops are in the asset's size; the picture read may be smaller (a RAW's JPEG)
	sx, sy := 1.0, 1.0
	if a.Width > 0 && a.Height > 0 {
		sx, sy = float64(pw)/float64(a.Width), float64(ph)/float64(a.Height)
	}
	for i, e := range plan {
		next := filepath.Join(work, strconv.Itoa(i+1)+".v")
		var args []string
		switch e.Op {
		case "crop":
			x, y := int(float64(e.X)*sx), int(float64(e.Y)*sy)
			cw, ch := max(1, int(float64(e.Width)*sx)), max(1, int(float64(e.Height)*sy))
			x, y = min(x, pw-1), min(y, ph-1)
			cw, ch = min(cw, pw-x), min(ch, ph-y)
			args = []string{"extract_area", cur, next, strconv.Itoa(x), strconv.Itoa(y), strconv.Itoa(cw), strconv.Itoa(ch)}
			pw, ph = cw, ch
		case "rotate":
			args = []string{"rot", cur, next, "d" + strconv.Itoa(e.Angle)}
			if e.Angle != 180 {
				pw, ph = ph, pw
				sx, sy = sy, sx
			}
		case "mirror":
			args = []string{"flip", cur, next, e.Axis}
		case "adjust":
			if err := s.applyAdjust(ctx, work, i, cur, next, e); err != nil {
				return fail(err)
			}
			_ = os.Remove(cur)
			cur = next
			continue
		default:
			return fail(fmt.Errorf("unknown edit %q", e.Op))
		}
		if _, err := run(ctx, 3*time.Minute, s.tools.vipsCLI, args...); err != nil {
			return fail(err)
		}
		_ = os.Remove(cur)
		cur = next
	}

	full := s.abs(thumbPath(a.Owner, a.ID, "fullsize-edited"))
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return fail(err)
	}
	tmp := filepath.Join(work, "full.jpg")
	if _, err := run(ctx, 3*time.Minute, s.tools.vipsCLI, "copy", cur, tmp+"[Q=90,strip]"); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, full); err != nil {
		return fail(err)
	}
	if err := s.renderTo(ctx, full, s.abs(thumbPath(a.Owner, a.ID, "preview-edited")), previewSize); err != nil {
		return fail(err)
	}
	thumb := s.abs(thumbPath(a.Owner, a.ID, "thumbnail-edited"))
	if err := s.renderTo(ctx, full, thumb, thumbSize); err != nil {
		return fail(err)
	}
	return thumbhashOf(thumb), nil
}

// vipsSize is the width and height of a picture, as libvips reads it.
func (s *Service) vipsSize(ctx context.Context, file string) (int, int, error) {
	hdr := filepath.Join(filepath.Dir(s.tools.vipsCLI), "vipsheader")
	var dims [2]int
	for i, f := range []string{"width", "height"} {
		out, err := run(ctx, time.Minute, hdr, "-f", f, file)
		if err != nil {
			return 0, 0, err
		}
		if dims[i], err = strconv.Atoi(strings.TrimSpace(string(out))); err != nil || dims[i] <= 0 {
			return 0, 0, fmt.Errorf("vipsheader: no %s", f)
		}
	}
	return dims[0], dims[1], nil
}

// applyAdjust applies brightness, contrast and saturation (-100..100) using libvips.
// Brightness and contrast match CSS brightness(b) contrast(c); saturation scales LCH chroma.
func (s *Service) applyAdjust(ctx context.Context, work string, step int, src, dst string, e library.Edit) error {
	cur := src
	tmp := func(tag string) string { return filepath.Join(work, fmt.Sprintf("adj-%d-%s.v", step, tag)) }
	// Flatten alpha (e.g. RGBA PNG) to 3-band sRGB before colourspace/linear math.
	if bands, err := s.vipsInt(ctx, cur, "bands"); err == nil && bands == 4 {
		flat := tmp("flat")
		if _, err := run(ctx, 3*time.Minute, s.tools.vipsCLI, "flatten", cur, flat); err != nil {
			return err
		}
		cur = flat
	}
	if e.Brightness != 0 || e.Contrast != 0 {
		b := max(0.1, 1.0+float64(e.Brightness)/100.0)
		c := max(0.1, 1.0+float64(e.Contrast)/100.0)
		a := b * c
		off := 127.5 * (1.0 - c)
		out := dst
		if e.Saturation != 0 {
			out = tmp("bc")
		}
		if _, err := run(ctx, 3*time.Minute, s.tools.vipsCLI, "linear", "--uchar", "--", cur, out,
			strconv.FormatFloat(a, 'f', 4, 64), strconv.FormatFloat(off, 'f', 4, 64)); err != nil {
			return err
		}
		cur = out
	}
	if e.Saturation != 0 {
		sat := max(0.0, 1.0+float64(e.Saturation)/100.0)
		lch := tmp("lch")
		if _, err := run(ctx, 3*time.Minute, s.tools.vipsCLI, "colourspace", cur, lch, "lch"); err != nil {
			return err
		}
		lch2 := tmp("lch2")
		if _, err := run(ctx, 3*time.Minute, s.tools.vipsCLI, "linear", lch, lch2,
			fmt.Sprintf("1 %.4f 1", sat), "0 0 0"); err != nil {
			return err
		}
		srgb := tmp("srgb")
		if _, err := run(ctx, 3*time.Minute, s.tools.vipsCLI, "colourspace", lch2, srgb, "srgb"); err != nil {
			return err
		}
		if _, err := run(ctx, 3*time.Minute, s.tools.vipsCLI, "cast", srgb, dst, "uchar"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) vipsInt(ctx context.Context, file, field string) (int, error) {
	hdr := filepath.Join(filepath.Dir(s.tools.vipsCLI), "vipsheader")
	out, err := run(ctx, time.Minute, hdr, "-f", field, file)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}
