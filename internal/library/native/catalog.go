package native

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// row is an asset as the catalog keeps it.
type row struct {
	ID, Name, Mime, Kind, Path, Checksum string
	Owner                                int64
	Size                                 int64
	TakenLocal, Taken, SortAt, AddedAt   string
	FileModified                         string
	Width, Height, Orientation           int
	DurationMS                           int64
	Lat, Lon                             sql.NullFloat64
	City, State, Country                 string
	Make, Model, Lens, Exposure          string
	FNumber, Focal                       sql.NullFloat64
	ISO                                  sql.NullInt64
	Description                          string
	Rating                               int
	Favorite, Archived, Locked           bool
	TrashedAt                            sql.NullString
	ContentID                            string
	LiveVideoID, LiveOf, DerivedFrom     sql.NullString
	StackID                              sql.NullString
	Thumbhash, VideoCodec, Encoded       string
	Status, Error                        string
	ThumbAt, VideoAt                     string
	// the viewer's edits, when there are: the size after them and the edited thumbnail's ThumbHash
	EditW, EditH int
	EditHash     string
	Edited       bool
}

const rowCols = `a.id, a.name, a.mime, a.kind, a.path, a.checksum, a.owner_id, a.size, a.taken_local, a.taken, a.sort_at, a.added_at,
	a.file_modified, a.width, a.height, a.orientation, a.duration_ms, a.lat, a.lon, a.city, a.state, a.country, a.make, a.model, a.lens,
	a.exposure, a.f_number, a.focal_length, a.iso, a.description, a.rating, a.favorite, a.archived, a.locked, a.trashed_at, a.content_id,
	a.live_video_id, a.live_of, a.derived_from, a.stack_id, a.thumbhash, a.video_codec, a.encoded, a.status, a.error, a.thumb_at, a.video_at,
	COALESCE((SELECT e.width || ' ' || e.height || ' ' || e.thumbhash FROM native_edits e WHERE e.asset_id = a.id AND e.live = 1), '')`

type scanner interface{ Scan(...any) error }

func scanRow(sc scanner) (*row, error) {
	var a row
	var edit string
	err := sc.Scan(&a.ID, &a.Name, &a.Mime, &a.Kind, &a.Path, &a.Checksum, &a.Owner, &a.Size, &a.TakenLocal, &a.Taken, &a.SortAt, &a.AddedAt,
		&a.FileModified, &a.Width, &a.Height, &a.Orientation, &a.DurationMS, &a.Lat, &a.Lon, &a.City, &a.State, &a.Country, &a.Make, &a.Model, &a.Lens,
		&a.Exposure, &a.FNumber, &a.Focal, &a.ISO, &a.Description, &a.Rating, &a.Favorite, &a.Archived, &a.Locked, &a.TrashedAt, &a.ContentID,
		&a.LiveVideoID, &a.LiveOf, &a.DerivedFrom, &a.StackID, &a.Thumbhash, &a.VideoCodec, &a.Encoded, &a.Status, &a.Error, &a.ThumbAt, &a.VideoAt, &edit)
	if edit != "" {
		f := strings.Fields(edit)
		if len(f) >= 2 {
			a.Edited = true
			a.EditW, _ = strconv.Atoi(f[0])
			a.EditH, _ = strconv.Atoi(f[1])
			if len(f) == 3 {
				a.EditHash = f[2]
			}
		}
	}
	return &a, err
}

// get reads an asset by ID (or by an ID it was published under), whoever owns it.
func (s *Service) get(ctx context.Context, db *sql.DB, id string) (*row, error) {
	a, err := scanRow(db.QueryRowContext(ctx, `SELECT `+rowCols+` FROM native_assets a WHERE a.id = COALESCE((SELECT asset_id FROM native_asset_aliases WHERE alias=?), ?)`, id, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrNotFound
	}
	return a, err
}

// visible is the SQL that says person ? may see asset a: theirs, or in an album shared with them.
const visible = `(a.owner_id = ? OR EXISTS (SELECT 1 FROM native_album_assets aa JOIN native_album_members m ON m.album_id = aa.album_id
	WHERE aa.asset_id = a.id AND m.user_id = ?))`

// asset reads an asset the person may see (else ErrNotFound: never "it exists but isn't yours").
func (l *Lib) asset(ctx context.Context, id string) (*row, error) {
	a, err := l.s.get(ctx, l.s.r, id)
	if err != nil {
		return nil, err
	}
	if a.Owner == l.u.ID {
		if a.Locked && !VaultUnlocked(ctx) {
			return nil, library.ErrNotFound
		}
		return a, nil
	}
	if a.Locked || a.TrashedAt.Valid {
		return nil, library.ErrNotFound
	}
	var ok int
	_ = l.s.r.QueryRowContext(ctx, `SELECT 1 FROM native_album_assets aa JOIN native_album_members m ON m.album_id = aa.album_id
		WHERE m.user_id = ? AND (aa.asset_id = ? OR aa.asset_id = (SELECT live_of FROM native_assets WHERE id = ?)) LIMIT 1`, l.u.ID, a.ID, a.ID).Scan(&ok)
	if ok == 1 {
		return a, nil
	}
	if !a.Archived {
		_ = l.s.r.QueryRowContext(ctx, `SELECT 1 FROM native_partners WHERE owner_id = ? AND partner_id = ? LIMIT 1`, a.Owner, l.u.ID).Scan(&ok)
		if ok == 1 {
			return a, nil
		}
	}
	return nil, library.ErrNotFound
}

// own reads an asset the person owns (changes are the owner's).
func (l *Lib) own(ctx context.Context, id string) (*row, error) {
	a, err := l.asset(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.Owner != l.u.ID {
		return nil, library.Errorf(library.ErrNotFound, "only the owner can change this photo")
	}
	return a, nil
}

// resolve turns published IDs into the catalog's.
func (s *Service) resolve(ctx context.Context, ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		var real string
		if err := s.r.QueryRowContext(ctx, `SELECT asset_id FROM native_asset_aliases WHERE alias=?`, id).Scan(&real); err == nil {
			id = real
		}
		out = append(out, id)
	}
	return out
}

// unedited is the asset as its original is (a move out carries the original's size; the edits go as edits).
func (a *row) unedited() *row {
	c := *a
	c.Edited, c.EditW, c.EditH, c.EditHash = false, 0, 0, ""
	return &c
}

// toAsset is an asset in Pocket's shape.
func (a *row) toAsset(details bool, people []library.PersonRef) library.Asset {
	out := library.Asset{ID: a.ID, Kind: a.Kind, Name: a.Name, Mime: a.Mime, TakenAt: a.TakenLocal, Taken: a.Taken, AddedAt: a.AddedAt,
		Favorite: a.Favorite, Archived: a.Archived, Trashed: a.TrashedAt.Valid, Locked: a.Locked, Width: a.Width, Height: a.Height, DurationMS: a.DurationMS,
		Thumbhash: a.Thumbhash, Description: a.Description, Rating: a.Rating, Size: a.Size}
	if a.Edited { // what the timeline and the viewer show is the edited picture
		out.Edited = true
		if a.EditW > 0 && a.EditH > 0 {
			out.Width, out.Height = a.EditW, a.EditH
		}
		if a.EditHash != "" {
			out.Thumbhash = a.EditHash
		}
	}
	if out.TakenAt == "" {
		out.TakenAt = a.SortAt
	}
	if a.LiveVideoID.Valid {
		out.LiveVideoID = a.LiveVideoID.String
	}
	if a.StackID.Valid {
		out.StackID = a.StackID.String
	}
	if details {
		if a.Lat.Valid || a.City != "" || a.Country != "" {
			p := &library.Place{City: a.City, State: a.State, Country: a.Country}
			if a.Lat.Valid && a.Lon.Valid {
				lat, lon := a.Lat.Float64, a.Lon.Float64
				p.Lat, p.Lon = &lat, &lon
			}
			out.Place = p
		}
		if a.Make != "" || a.Model != "" || a.Lens != "" {
			c := &library.Camera{Make: a.Make, Model: a.Model, Lens: a.Lens, Exposure: a.Exposure}
			if a.FNumber.Valid {
				v := a.FNumber.Float64
				c.FNumber = &v
			}
			if a.Focal.Valid {
				v := a.Focal.Float64
				c.FocalLength = &v
			}
			if a.ISO.Valid {
				v := int(a.ISO.Int64)
				c.ISO = &v
			}
			out.Camera = c
		}
		out.People = people
	}
	return out
}

func (s *Service) peopleOn(ctx context.Context, id string) []library.PersonRef {
	rows, err := s.r.QueryContext(ctx, `SELECT DISTINCT p.id, p.name FROM native_faces f JOIN native_people p ON p.id = f.person_id
		WHERE f.asset_id = ? AND p.hidden = 0 ORDER BY p.name`, id)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []library.PersonRef
	for rows.Next() {
		var p library.PersonRef
		if rows.Scan(&p.ID, &p.Name) == nil {
			out = append(out, p)
		}
	}
	return out
}

// Counts are how many assets are in the catalog per state (Settings → Library).
type Counts struct {
	Assets, Images, Videos, Trashed, Waiting, Failed, Jobs, FailedJobs int
	Bytes                                                              int64
}

// Counts reads the counts for everyone.
func (s *Service) Counts(ctx context.Context) (Counts, error) {
	var c Counts
	err := s.r.QueryRowContext(ctx, `SELECT COUNT(1), COALESCE(SUM(kind='image'),0), COALESCE(SUM(kind='video'),0), COALESCE(SUM(trashed_at IS NOT NULL),0),
		COALESCE(SUM(status='new'),0), COALESCE(SUM(status='failed'),0), COALESCE(SUM(size),0) FROM native_assets`).
		Scan(&c.Assets, &c.Images, &c.Videos, &c.Trashed, &c.Waiting, &c.Failed, &c.Bytes)
	if err != nil {
		return c, err
	}
	err = s.r.QueryRowContext(ctx, `SELECT COUNT(1), COALESCE(SUM(state='failed'),0) FROM native_jobs WHERE kind IN ('metadata','thumbnail','video')`).Scan(&c.Jobs, &c.FailedJobs)
	return c, err
}

// clockString is a time as the clock showed it ("2024-06-14T18:20:00").
func clockString(t time.Time) string { return t.Format("2006-01-02T15:04:05") }

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
