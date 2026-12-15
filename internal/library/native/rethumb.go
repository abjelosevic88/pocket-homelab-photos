package native

import (
	"context"
	"os"
	"strings"
	"time"
)

// thumbsGen is the kind of timeline thumbnail this version makes (render.go):
// 2 = 400 px on the short side (0.29.0); before, 250 px on the long side.
// A library whose thumbnails are of an older kind has them made again once,
// in the background, from the previews it already has.
const thumbsGen = "2"

const (
	setThumbsGen    = "library:thumbs_gen"
	setThumbsCursor = "library:thumbs_cursor" // the last photo done ("date|id"), so a restart goes on from there
)

func (s *Service) setting(ctx context.Context, key string) string {
	var v string
	_ = s.r.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	return v
}

func (s *Service) setSetting(ctx context.Context, key, value string) {
	if _, err := s.w.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value); err != nil {
		s.log.Warn("library: setting", "key", key, "error", err)
	}
}

// remakeThumbs makes the thumbnails of an older kind again, a few hundred at
// a time between the other picture work, and returns how many it made. It
// goes on where it stopped; false when it was cut short (the app is stopping,
// or the library is kept read-only).
func (s *Service) remakeThumbs(ctx context.Context) (int, bool) {
	if s.setting(ctx, setThumbsGen) == thumbsGen {
		return 0, true
	}
	// newest first: what people look at first is sharp first. The cursor is "date|id" of the last one done.
	at, last, made, failed := "\uffff", "", 0, 0
	if a, b, ok := strings.Cut(s.setting(ctx, setThumbsCursor), "|"); ok {
		at, last = a, b
	}
	for {
		if ctx.Err() != nil || s.quiet.Load() {
			return made, false
		}
		type item struct {
			id, at string
			owner  int64
		}
		var batch []item
		rows, err := s.r.QueryContext(ctx, `SELECT id, sort_at, owner_id FROM native_assets WHERE thumb_at<>'' AND (sort_at, id) < (?, ?)
			ORDER BY sort_at DESC, id DESC LIMIT 200`, at, last)
		if err != nil {
			s.log.Warn("library: thumbnails made again", "error", err)
			return made, false
		}
		for rows.Next() {
			var it item
			if rows.Scan(&it.id, &it.at, &it.owner) == nil {
				batch = append(batch, it)
			}
		}
		rows.Close()
		if len(batch) == 0 {
			break
		}
		for _, it := range batch {
			select {
			case s.renders <- struct{}{}:
			case <-ctx.Done():
				return made, false
			}
			err := s.remakeThumb(ctx, it.owner, it.id)
			<-s.renders
			if ctx.Err() != nil {
				return made, false
			}
			if err != nil {
				// its preview is gone or unreadable: the picture job makes both again
				failed++
				_ = s.enqueue(ctx, jobThumbnail, it.id)
			} else {
				made++
			}
			at, last = it.at, it.id
		}
		s.setSetting(ctx, setThumbsCursor, at+"|"+last)
		if failed > 0 {
			s.Kick()
		}
	}
	s.setSetting(ctx, setThumbsGen, thumbsGen)
	_, _ = s.w.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, setThumbsCursor)
	if made+failed > 0 {
		s.log.Info("library: thumbnails made again, sharper", "made", made, "queued", failed)
	}
	return made, true
}

// remakeThumb makes one photo's thumbnail again from its preview, and its
// edited one from the edited picture when it has both.
func (s *Service) remakeThumb(ctx context.Context, owner int64, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := s.renderThumb(ctx, s.abs(thumbPath(owner, id, "preview")), s.abs(thumbPath(owner, id, "thumbnail"))); err != nil {
		return err
	}
	edited, full := s.abs(thumbPath(owner, id, "thumbnail-edited")), s.abs(thumbPath(owner, id, "fullsize-edited"))
	if _, err := os.Stat(edited); err != nil {
		return nil
	}
	if _, err := os.Stat(full); err != nil {
		return nil
	}
	if err := s.renderThumb(ctx, full, edited); err != nil {
		_ = os.Remove(edited) // made again from its edits when it is next asked for
	}
	return nil
}
