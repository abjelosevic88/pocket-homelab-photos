package immich

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// Immich's shapes, only the fields Pocket reads (internal/immichcontract keeps
// a recording of each from the tested Immich versions).

type iAsset struct {
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	OriginalFileName string          `json:"originalFileName"`
	OriginalMimeType string          `json:"originalMimeType"`
	LocalDateTime    string          `json:"localDateTime"`
	FileCreatedAt    string          `json:"fileCreatedAt"`
	CreatedAt        string          `json:"createdAt"`
	IsFavorite       bool            `json:"isFavorite"`
	IsTrashed        bool            `json:"isTrashed"`
	IsArchived       bool            `json:"isArchived"`
	IsEdited         bool            `json:"isEdited"`
	Visibility       string          `json:"visibility"`
	Width            int             `json:"width"`
	Height           int             `json:"height"`
	Duration         json.RawMessage `json:"duration"`
	LivePhotoVideoID string          `json:"livePhotoVideoId"`
	Thumbhash        string          `json:"thumbhash"`
	Stack            *struct {
		ID string `json:"id"`
	} `json:"stack"`
	ExifInfo *iExif `json:"exifInfo"`
	People   []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"people"`
}

type iExif struct {
	City            string   `json:"city"`
	State           string   `json:"state"`
	Country         string   `json:"country"`
	Latitude        *float64 `json:"latitude"`
	Longitude       *float64 `json:"longitude"`
	Make            string   `json:"make"`
	Model           string   `json:"model"`
	LensModel       string   `json:"lensModel"`
	FNumber         *float64 `json:"fNumber"`
	ExposureTime    string   `json:"exposureTime"`
	ISO             *float64 `json:"iso"`
	FocalLength     *float64 `json:"focalLength"`
	Description     string   `json:"description"`
	FileSizeInByte  int64    `json:"fileSizeInByte"`
	ExifImageWidth  int      `json:"exifImageWidth"`
	ExifImageHeight int      `json:"exifImageHeight"`
	Rating          *int     `json:"rating"`
}

// wallClock writes Immich's localDateTime (the clock where it was taken,
// written as if it were UTC) without a zone: "2024-06-14T18:20:00".
func wallClock(s string) string {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC().Format("2006-01-02T15:04:05")
	}
	return ""
}

func instant(s string) string {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return ""
}

// durationMS reads Immich's duration: "0:00:02.000", or milliseconds.
func durationMS(raw json.RawMessage) int64 {
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil {
		return int64(n)
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return 0
	}
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0
	}
	h, e1 := strconv.Atoi(parts[0])
	m, e2 := strconv.Atoi(parts[1])
	sec, e3 := strconv.ParseFloat(parts[2], 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return 0
	}
	return int64((float64(h*3600+m*60) + sec) * 1000)
}

func (l *Lib) asset(a iAsset) library.Asset {
	o := library.Asset{
		ID: l.pub(library.KindAsset, a.ID), Kind: "image", Name: a.OriginalFileName, Mime: a.OriginalMimeType,
		TakenAt: wallClock(a.LocalDateTime), Taken: instant(a.FileCreatedAt), AddedAt: instant(a.CreatedAt),
		Favorite: a.IsFavorite, Archived: a.Visibility == "archive" || a.IsArchived, Trashed: a.IsTrashed, Edited: a.IsEdited,
		Width: a.Width, Height: a.Height, DurationMS: durationMS(a.Duration),
		LiveVideoID: l.pub(library.KindAsset, a.LivePhotoVideoID), Thumbhash: a.Thumbhash,
	}
	if strings.EqualFold(a.Type, "VIDEO") {
		o.Kind = "video"
	}
	if o.TakenAt == "" && o.Taken != "" {
		o.TakenAt = strings.TrimSuffix(o.Taken, "Z")
	}
	if a.Stack != nil {
		o.StackID = l.pub(library.KindStack, a.Stack.ID)
	}
	if x := a.ExifInfo; x != nil {
		if o.Width == 0 {
			o.Width, o.Height = x.ExifImageWidth, x.ExifImageHeight
		}
		o.Description = strings.TrimSpace(x.Description)
		o.Size = x.FileSizeInByte
		if x.Rating != nil && *x.Rating > 0 {
			o.Rating = *x.Rating
		}
		if x.City != "" || x.State != "" || x.Country != "" || (x.Latitude != nil && x.Longitude != nil) {
			o.Place = &library.Place{City: strings.TrimSpace(x.City), State: strings.TrimSpace(x.State), Country: strings.TrimSpace(x.Country)}
			if x.Latitude != nil && x.Longitude != nil {
				o.Place.Lat, o.Place.Lon = x.Latitude, x.Longitude
			}
		}
		if x.Make != "" || x.Model != "" || x.LensModel != "" || x.FNumber != nil || x.ExposureTime != "" || x.ISO != nil || x.FocalLength != nil {
			c := &library.Camera{Make: strings.TrimSpace(x.Make), Model: strings.TrimSpace(x.Model), Lens: strings.TrimSpace(x.LensModel), FNumber: x.FNumber, Exposure: x.ExposureTime, FocalLength: x.FocalLength}
			if x.ISO != nil {
				iso := int(*x.ISO)
				c.ISO = &iso
			}
			o.Camera = c
		}
	}
	for _, p := range a.People {
		o.People = append(o.People, library.PersonRef{ID: l.pub(library.KindPerson, p.ID), Name: p.Name})
	}
	return o
}

func (l *Lib) assets(in []iAsset) []library.Asset {
	out := make([]library.Asset, 0, len(in))
	for _, a := range in {
		out = append(out, l.asset(a))
	}
	return out
}

type iAlbum struct {
	ID                    string `json:"id"`
	AlbumName             string `json:"albumName"`
	Description           string `json:"description"`
	AssetCount            int    `json:"assetCount"`
	AlbumThumbnailAssetID string `json:"albumThumbnailAssetId"`
	Shared                bool   `json:"shared"`
	StartDate             string `json:"startDate"`
	EndDate               string `json:"endDate"`
	AlbumUsers            []struct {
		Role string `json:"role"`
		User struct {
			ID    string `json:"id"`
			Email string `json:"email"`
			Name  string `json:"name"`
		} `json:"user"`
	} `json:"albumUsers"`
	Owner *struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"owner"`
}

// ownerID is the album's owner (Immich 3.x has no ownerId: the owner is the albumUsers entry with role owner).
func (a iAlbum) ownerID() string {
	if a.Owner != nil && a.Owner.ID != "" {
		return a.Owner.ID
	}
	for _, u := range a.AlbumUsers {
		if u.Role == "owner" {
			return u.User.ID
		}
	}
	return ""
}

func (l *Lib) album(a iAlbum) library.Album {
	o := library.Album{ID: l.pub(library.KindAlbum, a.ID), Name: a.AlbumName, Description: a.Description, Count: a.AssetCount,
		CoverID: l.pub(library.KindAsset, a.AlbumThumbnailAssetID), Shared: a.Shared, Start: instant(a.StartDate), End: instant(a.EndDate)}
	owner := false
	for _, m := range a.AlbumUsers {
		role := strings.ToLower(m.Role)
		owner = owner || role == "owner"
		o.Members = append(o.Members, library.Member{Email: m.User.Email, Name: m.User.Name, Role: role})
	}
	if !owner && a.Owner != nil && a.Owner.Email != "" {
		o.Members = append([]library.Member{{Email: a.Owner.Email, Name: a.Owner.Name, Role: "owner"}}, o.Members...)
	}
	return o
}

type iPerson struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	BirthDate string `json:"birthDate"`
	IsHidden  bool   `json:"isHidden"`
}

func (l *Lib) person(p iPerson) library.Person {
	return library.Person{ID: l.pub(library.KindPerson, p.ID), Name: p.Name, BirthDate: p.BirthDate, Hidden: p.IsHidden}
}

type iLink struct {
	ID            string   `json:"id"`
	Key           string   `json:"key"`
	Slug          string   `json:"slug"`
	Type          string   `json:"type"`
	Description   string   `json:"description"`
	Password      string   `json:"password"`
	ExpiresAt     string   `json:"expiresAt"`
	AllowDownload bool     `json:"allowDownload"`
	ShowMetadata  bool     `json:"showMetadata"`
	Album         *iAlbum  `json:"album"`
	Assets        []iAsset `json:"assets"`
}

func (l *Lib) link(s iLink) library.SharedLink {
	o := library.SharedLink{ID: l.pub(library.KindLink, s.ID), Kind: "photos", Label: s.Description, Protected: s.Password != "",
		ExpiresAt: instant(s.ExpiresAt), AllowDownload: s.AllowDownload, ShowMetadata: s.ShowMetadata}
	if l.c.Public != "" {
		o.URL = strings.TrimRight(l.c.Public, "/") + "/share/" + firstNonEmpty(s.Slug, s.Key)
	}
	if strings.EqualFold(s.Type, "ALBUM") {
		o.Kind = "album"
	}
	if s.Album != nil {
		o.AlbumID, o.AlbumName = l.pub(library.KindAlbum, s.Album.ID), s.Album.AlbumName
		o.CoverID = l.pub(library.KindAsset, s.Album.AlbumThumbnailAssetID)
	}
	for _, a := range s.Assets {
		o.IDs = append(o.IDs, l.pub(library.KindAsset, a.ID))
	}
	if o.CoverID == "" && len(o.IDs) > 0 {
		o.CoverID = o.IDs[0]
	}
	return o
}

type iMemory struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	MemoryAt string `json:"memoryAt"`
	Data     struct {
		Year  int    `json:"year"`
		Title string `json:"title"`
	} `json:"data"`
	Assets []iAsset `json:"assets"`
}

func (l *Lib) memory(m iMemory) library.Memory {
	o := library.Memory{ID: m.ID, Kind: m.Type, At: instant(m.MemoryAt), Year: m.Data.Year, Title: m.Data.Title, Assets: l.assets(m.Assets)}
	if o.Year == 0 {
		if t, err := time.Parse(time.RFC3339Nano, m.MemoryAt); err == nil && m.Type == "" {
			o.Year = t.Year()
		}
	}
	return o
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
