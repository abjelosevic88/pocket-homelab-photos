package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// Listed fields only (docs/records.md in pocket-homelab-core): GET
// /api/v1/pocket/records under its own link scope, pocket:records, for a
// reader that analyses (Pocket Insights). It lists each photo and video of
// the person's own Immich library as metadata only: when it was taken, photo
// or video, type, size, dimensions, camera, album names, favourite, and the
// place rounded to about 100 m. Never the picture, a thumbnail, the file
// name, a caption or description, or the people in it: they are not in the
// allowlist, so the SDK drops them even if Immich sends them.
//
// The library lives in Immich, so the listing asks Immich each time, bounded:
// the photos taken in the last recordsMonths months, at most recordsMax of
// them (newest first), and album names from at most recordsAlbums albums.
// The bound is in the answer's meta ("window", "capped").

const recordsSchema = "1"

var (
	recordsMonths   = 24
	recordsMax      = 20000
	recordsAlbums   = 500
	recordsPage     = 1000
	recordsMembers  = 50000 // album entries read at most, over all albums
	photoRecordKeys = []string{"id", "taken_at", "media_type", "mime", "size", "width", "height", "camera_make", "camera_model", "albums[]", "favorite", "lat", "lng"}
)

// recordsContract is the allowlist (the manifest's offer and linkAllows use
// it; each server binds the listing to its own Immich in records()).
var recordsContract = &core.Records{Schema: recordsSchema, Kinds: []core.RecordKind{{Kind: "photo", Fields: photoRecordKeys}}}

// photoRecord is one photo or video as listed (before the SDK cuts it down).
type photoRecord struct {
	ID          string   `json:"id"`
	TakenAt     string   `json:"taken_at,omitempty"` // the clock where it was taken, no zone
	MediaType   string   `json:"media_type"`         // photo | video
	Mime        string   `json:"mime,omitempty"`
	Size        int64    `json:"size,omitempty"`
	Width       int      `json:"width,omitempty"`
	Height      int      `json:"height,omitempty"`
	CameraMake  string   `json:"camera_make,omitempty"`
	CameraModel string   `json:"camera_model,omitempty"`
	Albums      []string `json:"albums"`
	Favorite    bool     `json:"favorite"`
	Lat         *float64 `json:"lat,omitempty"`
	Lng         *float64 `json:"lng,omitempty"`
}

func (s *Server) records() *core.Records {
	window := func() string {
		return "photos and videos taken in the last " + itoa(recordsMonths) + " months, at most " + itoa(recordsMax) + " (newest first); album names from at most " + itoa(recordsAlbums) + " albums"
	}
	return &core.Records{
		Schema: recordsSchema,
		Meta: func(r *http.Request) (map[string]any, error) {
			return map[string]any{"app": "pocket-photos", "version": Version, "source": "immich", "window": window()}, nil
		},
		Kinds: []core.RecordKind{{Kind: "photo", Fields: photoRecordKeys, List: s.listPhotoRecords}},
	}
}

// listPhotoRecords lists the person's photos and videos in the window. A
// person with no library has none; an Immich that fails is an error (so a
// reader keeps what it had rather than reading an empty library).
func (s *Server) listPhotoRecords(r *http.Request) (map[string]any, error) {
	ctx := r.Context()
	out := map[string]any{}
	c, err := s.connection(ctx, userFrom(ctx))
	if err != nil {
		if noLibrary(err) {
			return out, nil
		}
		return nil, err
	}
	since := time.Now().AddDate(0, -recordsMonths, 0).UTC().Format(immichTime)
	base := func() map[string]any {
		return map[string]any{"trashedAt": map[string]any{"eq": nil}, "visibility": map[string]any{"eq": "timeline"},
			"takenAt": map[string]any{"gte": since}}
	}
	recs := map[string]*photoRecord{}
	err = s.walkAssets(ctx, c, base(), true, recordsMax, func(a immichAsset) {
		if assetIDRe.MatchString(a.ID) {
			recs[a.ID] = photoRecordOf(a)
		}
	})
	if err != nil {
		return nil, err
	}
	if len(recs) > 0 {
		if err := s.addAlbumNames(ctx, c, base, recs); err != nil {
			return nil, err
		}
	}
	for id, p := range recs {
		out[id] = p
	}
	return out, nil
}

func photoRecordOf(a immichAsset) *photoRecord {
	p := &photoRecord{ID: a.ID, MediaType: "photo", Mime: a.OriginalMimeType, Width: a.Width, Height: a.Height, Favorite: a.IsFavorite, Albums: []string{}}
	if strings.EqualFold(a.Type, "VIDEO") {
		p.MediaType = "video"
	}
	if t, ok := wallClock(a); ok {
		p.TakenAt = t.Format("2006-01-02T15:04:05")
	}
	if x := a.ExifInfo; x != nil {
		if p.Width == 0 {
			p.Width, p.Height = x.ExifImageWidth, x.ExifImageHeight
		}
		p.Size = x.FileSizeInByte
		p.CameraMake, p.CameraModel = strings.TrimSpace(x.Make), strings.TrimSpace(x.Model)
		if x.Latitude != nil && x.Longitude != nil {
			lat, lng := round3(*x.Latitude), round3(*x.Longitude)
			p.Lat, p.Lng = &lat, &lng
		}
	}
	return p
}

// round3 keeps three decimals (about 100 m).
func round3(f float64) float64 { return math.Round(f*1000) / 1000 }

// walkAssets pages through Immich's metadata search (newest first) and hands
// over at most max assets.
func (s *Server) walkAssets(ctx context.Context, c *connection, filter map[string]any, exif bool, max int, each func(immichAsset)) error {
	cursor, n := "", 0
	for n < max {
		body := map[string]any{"filter": filter, "size": min(recordsPage, max-n), "withExif": exif,
			"orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"}}
		if cursor != "" {
			body["cursor"] = cursor
		}
		page, next, err := s.searchAssets(ctx, c, "/search/metadata", body)
		if err != nil {
			return err
		}
		for _, a := range page {
			if n < max {
				each(a)
				n++
			}
		}
		if next == "" || len(page) == 0 {
			break
		}
		cursor = next
	}
	return nil
}

// addAlbumNames names, on each listed photo, the albums it is in (the
// person's own and those shared with them).
func (s *Server) addAlbumNames(ctx context.Context, c *connection, filter func() map[string]any, recs map[string]*photoRecord) error {
	albums, err := s.albumList(ctx, c)
	if err != nil {
		return err
	}
	read := 0
	for i, al := range albums {
		if i >= recordsAlbums || read >= recordsMembers {
			break
		}
		if al.AssetCount == 0 || !assetIDRe.MatchString(al.ID) {
			continue
		}
		f := filter()
		f["albumIds"] = map[string]any{"any": []string{al.ID}}
		err := s.walkAssets(ctx, c, f, false, recordsMembers-read, func(a immichAsset) {
			read++
			if p := recs[a.ID]; p != nil && al.Name != "" {
				p.Albums = append(p.Albums, al.Name)
			}
		})
		if err != nil {
			return err
		}
	}
	return nil
}

type immichAlbum struct {
	ID         string `json:"id"`
	Name       string `json:"albumName"`
	AssetCount int    `json:"assetCount"`
}

func (s *Server) albumList(ctx context.Context, c *connection) ([]immichAlbum, error) {
	res, err := s.upstream(ctx, c, http.MethodGet, "/albums", nil, http.Header{"Accept": {"application/json"}})
	if err != nil {
		return nil, errors.New("Immich request failed; check the server connection")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, errors.New("Immich could not list your albums (" + res.Status + ")")
	}
	var out []immichAlbum
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&out); err != nil {
		return nil, errors.New("Immich sent an answer that could not be read")
	}
	return out, nil
}

func itoa(n int) string { return thousands(n) }
