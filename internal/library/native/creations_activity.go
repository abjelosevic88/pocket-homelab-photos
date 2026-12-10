package native

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/google/uuid"
	_ "golang.org/x/image/webp"
)

// AlbumPatch updates an album's name, description, and/or cover photo.
type AlbumPatch struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	CoverID     *string `json:"cover_id,omitempty"`
}

// UpdateAlbum updates an album's name, description, and/or cover_id (owner only).
func (l *Lib) UpdateAlbum(ctx context.Context, id string, p AlbumPatch) (*library.Album, error) {
	if _, role, err := l.albumAccess(ctx, id); err != nil {
		return nil, err
	} else if role != "owner" {
		return nil, library.Errorf(library.ErrNotFound, "only the album's owner can edit it")
	}
	var set []string
	var args []any
	if p.Name != nil {
		name := strings.TrimSpace(*p.Name)
		if name == "" || len(name) > 200 {
			return nil, library.Errorf(library.ErrInvalid, "an album needs a name")
		}
		set, args = append(set, "name=?"), append(args, name)
	}
	if p.Description != nil {
		desc := strings.TrimSpace(*p.Description)
		if len(desc) > 2000 {
			return nil, library.Errorf(library.ErrInvalid, "the album description is too long")
		}
		set, args = append(set, "description=?"), append(args, desc)
	}
	if p.CoverID != nil {
		cid := strings.ToLower(strings.TrimSpace(*p.CoverID))
		if cid == "" {
			set = append(set, "cover_id=NULL")
		} else {
			cid = l.s.resolve(ctx, []string{cid})[0]
			if _, err := l.asset(ctx, cid); err != nil {
				return nil, library.Errorf(library.ErrInvalid, "cover photo not found")
			}
			set, args = append(set, "cover_id=?"), append(args, cid)
		}
	}
	if len(set) > 0 {
		set = append(set, "updated_at=?")
		args = append(args, l.s.stamp(), id)
		if _, err := l.s.w.ExecContext(ctx, `UPDATE native_albums SET `+strings.Join(set, ", ")+` WHERE id=?`, args...); err != nil {
			return nil, err
		}
	}
	return l.readAlbum(ctx, id, true)
}

// AlbumActivityItem is a comment or like on an album or on a specific photo in the album.
type AlbumActivityItem struct {
	ID        string `json:"id"`
	AlbumID   string `json:"album_id"`
	AssetID   string `json:"asset_id,omitempty"`
	UserEmail string `json:"user_email"`
	UserName  string `json:"user_name,omitempty"`
	Kind      string `json:"kind"` // "comment" | "like"
	Body      string `json:"body,omitempty"`
	CreatedAt string `json:"created_at"`
	Mine      bool   `json:"mine"`
}

func (l *Lib) AlbumActivity(ctx context.Context, albumID string) ([]AlbumActivityItem, error) {
	if _, _, err := l.albumAccess(ctx, albumID); err != nil {
		return nil, err
	}
	rows, err := l.s.r.QueryContext(ctx, `
		SELECT a.id, a.album_id, a.asset_id, a.user_id, COALESCE(u.email,''), COALESCE(u.name,''), a.kind, a.body, a.created_at
		FROM native_album_activity a
		LEFT JOIN users u ON u.id = a.user_id
		WHERE a.album_id=?
		ORDER BY a.created_at DESC
		LIMIT 300`, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AlbumActivityItem{}
	for rows.Next() {
		var it AlbumActivityItem
		var uid int64
		if err := rows.Scan(&it.ID, &it.AlbumID, &it.AssetID, &uid, &it.UserEmail, &it.UserName, &it.Kind, &it.Body, &it.CreatedAt); err != nil {
			return nil, err
		}
		it.Mine = uid == l.u.ID
		out = append(out, it)
	}
	return out, rows.Err()
}

func (l *Lib) AddAlbumActivity(ctx context.Context, albumID, assetID, kind, body string) (*AlbumActivityItem, error) {
	if _, _, err := l.albumAccess(ctx, albumID); err != nil {
		return nil, err
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind != "comment" && kind != "like" {
		return nil, library.Errorf(library.ErrInvalid, "kind must be comment or like")
	}
	body = strings.TrimSpace(body)
	if kind == "comment" && (body == "" || len(body) > 2000) {
		return nil, library.Errorf(library.ErrInvalid, "comment text must be 1 to 2000 characters")
	}
	assetID = strings.ToLower(strings.TrimSpace(assetID))
	if assetID != "" {
		assetID = l.s.resolve(ctx, []string{assetID})[0]
	}
	if kind == "like" {
		body = ""
		var existingID string
		err := l.s.r.QueryRowContext(ctx, `SELECT id FROM native_album_activity WHERE album_id=? AND asset_id=? AND user_id=? AND kind='like'`, albumID, assetID, l.u.ID).Scan(&existingID)
		if err == nil && existingID != "" {
			return &AlbumActivityItem{
				ID: existingID, AlbumID: albumID, AssetID: assetID,
				UserEmail: l.u.Email, UserName: l.u.Name, Kind: "like",
				CreatedAt: l.s.stamp(), Mine: true,
			}, nil
		}
	}
	id := uuid.NewString()
	now := l.s.stamp()
	if _, err := l.s.w.ExecContext(ctx, `
		INSERT INTO native_album_activity(id, album_id, asset_id, user_id, kind, body, created_at)
		VALUES(?,?,?,?,?,?,?)`, id, albumID, assetID, l.u.ID, kind, body, now); err != nil {
		return nil, err
	}
	return &AlbumActivityItem{
		ID: id, AlbumID: albumID, AssetID: assetID,
		UserEmail: l.u.Email, UserName: l.u.Name, Kind: kind, Body: body, CreatedAt: now, Mine: true,
	}, nil
}

func (l *Lib) DeleteAlbumActivity(ctx context.Context, albumID, activityID string) error {
	_, role, err := l.albumAccess(ctx, albumID)
	if err != nil {
		return err
	}
	var author int64
	if err := l.s.r.QueryRowContext(ctx, `SELECT user_id FROM native_album_activity WHERE id=? AND album_id=?`, activityID, albumID).Scan(&author); err != nil {
		return library.ErrNotFound
	}
	if author != l.u.ID && role != "owner" {
		return library.Errorf(library.ErrNotFound, "only the author or album owner can delete this")
	}
	_, err = l.s.w.ExecContext(ctx, `DELETE FROM native_album_activity WHERE id=? AND album_id=?`, activityID, albumID)
	return err
}

// loadDecodableImage opens an asset's preview (or original) and decodes it to image.Image.
func (l *Lib) loadDecodableImage(ctx context.Context, id string) (image.Image, error) {
	for _, kind := range []library.MediaKind{library.MediaPreview, library.MediaOriginal} {
		m, err := l.Media(ctx, id, kind, library.MediaOptions{Edited: true})
		if err != nil {
			continue
		}
		var data []byte
		if m.Content != nil {
			data, err = io.ReadAll(m.Content)
		} else if m.Body != nil {
			data, err = io.ReadAll(m.Body)
		}
		if m.Body != nil {
			_ = m.Body.Close()
		}
		if err != nil || len(data) == 0 {
			continue
		}
		if img, _, decErr := image.Decode(bytes.NewReader(data)); decErr == nil {
			return img, nil
		}
	}
	return nil, library.Errorf(library.ErrInvalid, "could not decode photo "+id)
}

// drawCover scales and center-crops src into dst at rect using bilinear sampling.
func drawCover(dst *image.RGBA, rect image.Rectangle, src image.Image) {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dw, dh := rect.Dx(), rect.Dy()
	if sw <= 0 || sh <= 0 || dw <= 0 || dh <= 0 {
		return
	}
	scale := math.Max(float64(dw)/float64(sw), float64(dh)/float64(sh))
	cropW := float64(dw) / scale
	cropH := float64(dh) / scale
	offX := float64(sb.Min.X) + (float64(sw)-cropW)/2.0
	offY := float64(sb.Min.Y) + (float64(sh)-cropH)/2.0
	for y := 0; y < dh; y++ {
		sy := offY + (float64(y)+0.5)/scale
		iy := int(math.Floor(sy))
		if iy < sb.Min.Y {
			iy = sb.Min.Y
		} else if iy >= sb.Max.Y {
			iy = sb.Max.Y - 1
		}
		for x := 0; x < dw; x++ {
			sx := offX + (float64(x)+0.5)/scale
			ix := int(math.Floor(sx))
			if ix < sb.Min.X {
				ix = sb.Min.X
			} else if ix >= sb.Max.X {
				ix = sb.Max.X - 1
			}
			dst.Set(rect.Min.X+x, rect.Min.Y+y, src.At(ix, iy))
		}
	}
}

// CreateCollage stitches 2–9 photos into a clean JPEG collage and ingests it into the library.
func (l *Lib) CreateCollage(ctx context.Context, ids []string) (*library.Asset, error) {
	if len(ids) < 2 || len(ids) > 9 {
		return nil, library.Errorf(library.ErrInvalid, "choose 2 to 9 photos for a collage")
	}
	imgs := make([]image.Image, 0, len(ids))
	for _, id := range ids {
		img, err := l.loadDecodableImage(ctx, id)
		if err != nil {
			return nil, err
		}
		imgs = append(imgs, img)
	}
	const canvasSize = 1800
	const gap = 16
	cols := 2
	if len(imgs) >= 5 {
		cols = 3
	}
	rows := (len(imgs) + cols - 1) / cols
	canvas := image.NewRGBA(image.Rect(0, 0, canvasSize, canvasSize))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)

	cellH := (canvasSize - gap*(rows+1)) / rows
	idx := 0
	for r := 0; r < rows; r++ {
		remaining := len(imgs) - idx
		rowCols := cols
		if r == rows-1 && remaining < cols {
			rowCols = remaining
		}
		cellW := (canvasSize - gap*(rowCols+1)) / rowCols
		y0 := gap + r*(cellH+gap)
		for c := 0; c < rowCols && idx < len(imgs); c++ {
			x0 := gap + c*(cellW+gap)
			drawCover(canvas, image.Rect(x0, y0, x0+cellW, y0+cellH), imgs[idx])
			idx++
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 92}); err != nil {
		return nil, err
	}
	now := time.Now()
	name := fmt.Sprintf("Collage_%s.jpg", now.Format("20060102_150405"))
	up, err := l.Upload(ctx, library.Upload{Name: name, Body: &buf, Taken: now, Modified: now})
	if err != nil {
		return nil, err
	}
	return l.Asset(ctx, up.ID)
}

// CreateAnimation turns 2–30 photos into a smooth H.264 MP4 slideshow animation via FFmpeg and ingests it.
func (l *Lib) CreateAnimation(ctx context.Context, ids []string, delayMS int) (*library.Asset, error) {
	if len(ids) < 2 || len(ids) > 30 {
		return nil, library.Errorf(library.ErrInvalid, "choose 2 to 30 photos for an animation")
	}
	if delayMS <= 0 {
		delayMS = 700
	}
	if delayMS < 150 {
		delayMS = 150
	}
	if delayMS > 5000 {
		delayMS = 5000
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, library.Errorf(library.ErrUnavailable, "ffmpeg is not available on this server")
	}
	tmpDir, err := os.MkdirTemp("", "pp-anim-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	var listBuf strings.Builder
	durSec := float64(delayMS) / 1000.0
	var lastFrame string
	for i, id := range ids {
		img, err := l.loadDecodableImage(ctx, id)
		if err != nil {
			return nil, err
		}
		framePath := filepath.Join(tmpDir, fmt.Sprintf("f_%03d.jpg", i))
		f, err := os.Create(framePath)
		if err != nil {
			return nil, err
		}
		encErr := jpeg.Encode(f, img, &jpeg.Options{Quality: 90})
		_ = f.Close()
		if encErr != nil {
			return nil, encErr
		}
		fmt.Fprintf(&listBuf, "file '%s'\nduration %.3f\n", framePath, durSec)
		lastFrame = framePath
	}
	// concat demuxer requires repeating the final frame
	fmt.Fprintf(&listBuf, "file '%s'\n", lastFrame)
	listPath := filepath.Join(tmpDir, "frames.txt")
	if err := os.WriteFile(listPath, []byte(listBuf.String()), 0600); err != nil {
		return nil, err
	}
	outPath := filepath.Join(tmpDir, "animation.mp4")
	cmd := exec.CommandContext(ctx, ffmpeg, "-y",
		"-f", "concat", "-safe", "0", "-i", listPath,
		"-vf", "scale=1080:1080:force_original_aspect_ratio=decrease,pad=1080:1080:(ow-iw)/2:(oh-ih)/2:black,format=yuv420p",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "22", "-movflags", "+faststart", "-r", "30",
		outPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg animation: %w: %s", err, strings.TrimSpace(string(out)))
	}
	f, err := os.Open(outPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	now := time.Now()
	name := fmt.Sprintf("Animation_%s.mp4", now.Format("20060102_150405"))
	up, err := l.Upload(ctx, library.Upload{Name: name, Body: f, Taken: now, Modified: now})
	if err != nil {
		return nil, err
	}
	return l.Asset(ctx, up.ID)
}
