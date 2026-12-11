package sdk

// Pocket Photos' library contract, v1 (docs/photos.md): the routes and shapes
// Pocket Photos serves under /api/v1/photos for its own UI and for the apps
// linked to it (photos:read, photos:write). They are Pocket's own shapes and
// stay the same whichever library is behind Pocket Photos (Immich, bundled or
// one the person runs, or the built-in Pocket library): never read Immich's
// JSON, and never call /api/v1/immich/* from a new app.
//
// This file uses only the standard library, so an app with an older copy of
// the SDK can take this one file on its own.

import (
	"net/url"
	"strings"
)

// PhotosContract names this version of the contract.
const PhotosContract = "photos/v1"

// The routes. IDs are Pocket's own (UUIDs) and stay the same when the library
// moves between Immich and the Pocket library.
const (
	PhotosFeaturesPath = "/api/v1/photos/features" // GET  → PhotoFeatures
	PhotosTimelinePath = "/api/v1/photos/timeline" // GET  → []PhotoBucket (?kind=&favorite=&archived=)
	PhotosSearchPath   = "/api/v1/photos/search"   // POST PhotoQuery → PhotoPage
	PhotosAssetsPath   = "/api/v1/photos/assets"   // POST multipart upload → PhotoUploaded; PATCH {ids,…PhotoPatch}
	PhotosStacksPath   = "/api/v1/photos/stacks"   // POST {"ids":[primary, …]} → PhotoStack
	PhotosAlbumsPath   = "/api/v1/photos/albums"   // GET → []PhotoAlbum; POST {"name","ids"} → PhotoAlbum
	PhotosPeoplePath   = "/api/v1/photos/people"   // GET ?page=&size=&hidden= → PhotoPeople
	PhotosMemoriesPath = "/api/v1/photos/memories" // GET ?on=YYYY-MM-DD → []PhotoMemory
	PhotosMapPath      = "/api/v1/photos/map"      // GET → []PhotoMarker
	PhotosStatsPath    = "/api/v1/photos/stats"    // GET → PhotoStats
	PhotosLinksPath    = "/api/v1/photos/shared-links"
	PhotosDownloadPath = "/api/v1/photos/download" // POST {"ids"} → a ZIP
	// PhotosSharePeoplePath lists the people of this Pocket Photos an album can
	// be shared with (GET → []PhotoMember, role empty).
	PhotosSharePeoplePath = "/api/v1/photos/share-people"
)

// PhotoAlbumMembersPath is who an album is shared with: PUT PhotoMemberInput
// adds a person or changes their role (→ PhotoAlbum); DELETE ?email= takes
// them off (the owner, or the person leaving it themselves).
func PhotoAlbumMembersPath(albumID string) string {
	return PhotosAlbumsPath + "/" + url.PathEscape(albumID) + "/members"
}

// PhotoStackPath is one stack: GET → PhotoStack; DELETE takes it apart (the photos stay).
func PhotoStackPath(id string) string { return PhotosStacksPath + "/" + url.PathEscape(id) }

// The sizes of a photo's picture (PhotoThumbnailPath ?size=).
const (
	PhotoThumbnail = "thumbnail" // about 250 px, JPEG or WebP
	PhotoPreview   = "preview"   // about 1440 px, JPEG: also what a HEIC or RAW original looks like in a browser
	PhotoFullsize  = "fullsize"  // full resolution a browser can show
)

// PhotoAssetPath is one photo or video (GET → PhotoAsset; PATCH PhotoPatch).
func PhotoAssetPath(id string) string { return PhotosAssetsPath + "/" + url.PathEscape(id) }

// PhotoThumbnailPath is a photo's picture at a size (PhotoThumbnail, PhotoPreview, PhotoFullsize).
func PhotoThumbnailPath(id, size string) string {
	p := PhotoAssetPath(id) + "/thumbnail"
	if size != "" {
		p += "?size=" + url.QueryEscape(size)
	}
	return p
}

// PhotoOriginalPath is the original file, byte ranges allowed.
func PhotoOriginalPath(id string) string { return PhotoAssetPath(id) + "/original" }

// PhotoVideoPath is a video to play in a browser, byte ranges allowed.
func PhotoVideoPath(id string) string { return PhotoAssetPath(id) + "/video" }

// PhotoAsset is a photo or a video.
type PhotoAsset struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // "image" or "video"
	Name string `json:"name"` // the original's file name
	Mime string `json:"mime,omitempty"`
	// TakenAt is the date and time on the clock where it was taken, without a
	// zone ("2024-06-14T18:20:00"); Taken is the moment, RFC 3339, when known.
	TakenAt     string           `json:"taken_at,omitempty"`
	Taken       string           `json:"taken,omitempty"`
	AddedAt     string           `json:"added_at,omitempty"`
	Favorite    bool             `json:"favorite"`
	Archived    bool             `json:"archived"`
	Trashed     bool             `json:"trashed"`
	Locked      bool             `json:"locked,omitempty"` // in the person's PIN-locked folder
	Edited      bool             `json:"edited,omitempty"` // the viewer's edits are applied to its pictures
	Width       int              `json:"width,omitempty"`
	Height      int              `json:"height,omitempty"`
	DurationMS  int64            `json:"duration_ms,omitempty"`
	LiveVideoID string           `json:"live_video_id,omitempty"` // the moving part of a Live Photo
	StackID     string           `json:"stack_id,omitempty"`
	Thumbhash   string           `json:"thumbhash,omitempty"`
	Description string           `json:"description,omitempty"`
	Rating      int              `json:"rating,omitempty"` // 1–5, 0 unrated
	Size        int64            `json:"size,omitempty"`   // bytes of the original
	Place       *PhotoPlace      `json:"place,omitempty"`
	Camera      *PhotoCamera     `json:"camera,omitempty"`
	People      []PhotoPersonRef `json:"people,omitempty"`
}

// IsVideo says whether the asset is a video.
func (a PhotoAsset) IsVideo() bool { return strings.EqualFold(a.Kind, "video") }

type PhotoPlace struct {
	City    string   `json:"city,omitempty"`
	State   string   `json:"state,omitempty"`
	Country string   `json:"country,omitempty"`
	Lat     *float64 `json:"lat,omitempty"`
	Lon     *float64 `json:"lon,omitempty"`
}

type PhotoCamera struct {
	Make        string   `json:"make,omitempty"`
	Model       string   `json:"model,omitempty"`
	Lens        string   `json:"lens,omitempty"`
	FNumber     *float64 `json:"f_number,omitempty"`
	Exposure    string   `json:"exposure,omitempty"` // "1/250"
	ISO         *int     `json:"iso,omitempty"`
	FocalLength *float64 `json:"focal_length,omitempty"` // mm
}

type PhotoPersonRef struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// PhotoQuery asks for photos (POST PhotosSearchPath). The zero query is the
// library newest first: nothing archived or deleted.
type PhotoQuery struct {
	Text string `json:"text,omitempty"`
	// Match is how Text is matched: "smart" (what is in the photo; when the
	// library has no smart search it is a metadata search), "metadata" (file
	// name, place, album, camera, description, people), "filename" or "ocr".
	Match    string `json:"match,omitempty"`
	Kind     string `json:"kind,omitempty"` // "image", "video" or "" for both
	Favorite *bool  `json:"favorite,omitempty"`
	// Archived: nil is the library (not archived) unless an album, a person,
	// a place or a text is asked for, which see both; true only the archive.
	Archived     *bool    `json:"archived,omitempty"`
	Trashed      bool     `json:"trashed,omitempty"`       // only recently deleted
	Locked       bool     `json:"locked,omitempty"`        // only the person's locked folder (unlocked session required)
	PartnerEmail string   `json:"partner_email,omitempty"` // only one partner's shared library
	AlbumID      string   `json:"album_id,omitempty"`
	PersonID     string   `json:"person_id,omitempty"`
	PersonIDs    []string `json:"person_ids,omitempty"` // photos containing all listed people
	City         string   `json:"city,omitempty"`
	State        string   `json:"state,omitempty"`
	Country      string   `json:"country,omitempty"`
	Make         string   `json:"make,omitempty"`
	Model        string   `json:"model,omitempty"`
	RatingMin    int      `json:"rating_min,omitempty"`
	From         string   `json:"from,omitempty"`   // taken at or after, RFC 3339
	Until        string   `json:"until,omitempty"`  // taken at or before, RFC 3339
	Before       string   `json:"before,omitempty"` // taken before, RFC 3339 (a timeline jump)
	Sort         string   `json:"sort,omitempty"`   // "taken" (default) or "added"
	Order        string   `json:"order,omitempty"`  // "desc" (default), "asc" or "random" (Limit photos picked at random, no cursor)
	Cursor       string   `json:"cursor,omitempty"` // PhotoPage.Next of the page before
	Limit        int      `json:"limit,omitempty"`  // 1–1000, default 100
	// Details asks for place, camera and people on every item (slower).
	Details bool `json:"details,omitempty"`
}

// PhotoPage is a page of a search; Next is the cursor of the next one ("" at the end).
type PhotoPage struct {
	Items []PhotoAsset `json:"items"`
	Next  string       `json:"next,omitempty"`
}

// PhotoPatch changes photos (PATCH a PhotoAssetPath, or PhotosAssetsPath with "ids").
type PhotoPatch struct {
	Favorite      *bool    `json:"favorite,omitempty"`
	Archived      *bool    `json:"archived,omitempty"`
	Description   *string  `json:"description,omitempty"`
	Rating        *int     `json:"rating,omitempty"` // 0 clears it
	TakenAt       *string  `json:"taken_at,omitempty"`
	Lat           *float64 `json:"lat,omitempty"`
	Lon           *float64 `json:"lon,omitempty"`
	ClearLocation bool     `json:"clear_location,omitempty"`
}

// PhotoUploaded is the answer to an upload (multipart POST PhotosAssetsPath:
// the text fields "taken" and "modified" (RFC 3339, the fallback date of a
// file without its own) first, then the file in "file").
type PhotoUploaded struct {
	ID        string `json:"id"`
	Duplicate bool   `json:"duplicate,omitempty"` // it was in the library already; ID is that one
}

type PhotoStack struct {
	ID        string   `json:"id"`
	PrimaryID string   `json:"primary_id"`
	IDs       []string `json:"ids"`
}

// PhotoEdit is one step of the viewer's reversible edits (PUT …/edits {"edits":[…]}).
type PhotoEdit struct {
	Op         string `json:"op"` // "crop", "rotate", "mirror" or "adjust"
	X          int    `json:"x,omitempty"`
	Y          int    `json:"y,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Angle      int    `json:"angle,omitempty"`      // degrees clockwise
	Axis       string `json:"axis,omitempty"`       // "horizontal" or "vertical"
	Brightness int    `json:"brightness,omitempty"` // -100..100 (for "adjust")
	Contrast   int    `json:"contrast,omitempty"`   // -100..100 (for "adjust")
	Saturation int    `json:"saturation,omitempty"` // -100..100 (for "adjust")
}

type PhotoBucket struct {
	Date  string `json:"date"` // the first day of the month, "2024-06-01"
	Count int    `json:"count"`
}

type PhotoAlbum struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Count       int           `json:"count"`
	CoverID     string        `json:"cover_id,omitempty"`
	Shared      bool          `json:"shared,omitempty"`
	Start       string        `json:"start,omitempty"`
	End         string        `json:"end,omitempty"`
	Members     []PhotoMember `json:"members,omitempty"`
}

type PhotoMember struct {
	Email string `json:"email,omitempty"`
	Name  string `json:"name,omitempty"`
	Role  string `json:"role"` // "owner", "editor" or "viewer"
}

// PhotoMemberInput shares an album with a person of this Pocket Photos (by
// email) as "editor" (adds and removes photos) or "viewer".
type PhotoMemberInput struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

// PhotoAlbumChange is what adding photos to (or taking them out of) an album did.
type PhotoAlbumChange struct {
	Done   []string       `json:"done"`
	Failed []PhotoFailure `json:"failed,omitempty"`
}

type PhotoFailure struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type PhotoPerson struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	BirthDate string `json:"birth_date,omitempty"`
	Hidden    bool   `json:"hidden,omitempty"`
}

type PhotoPeople struct {
	Items []PhotoPerson `json:"items"`
	More  bool          `json:"more,omitempty"`
	Total int           `json:"total"`
}

type PhotoMemory struct {
	ID     string       `json:"id"`
	Kind   string       `json:"kind"` // "on_this_day"
	At     string       `json:"at"`
	Year   int          `json:"year,omitempty"`
	Title  string       `json:"title,omitempty"`
	Assets []PhotoAsset `json:"assets"`
}

type PhotoMarker struct {
	ID      string  `json:"id"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	City    string  `json:"city,omitempty"`
	State   string  `json:"state,omitempty"`
	Country string  `json:"country,omitempty"`
}

type PhotoStats struct {
	Images int `json:"images"`
	Videos int `json:"videos"`
	Total  int `json:"total"`
}

// PhotoSharedLink is a public link to an album or to some photos.
type PhotoSharedLink struct {
	ID            string   `json:"id"`
	URL           string   `json:"url,omitempty"` // what recipients open; "" when the library has no public address
	Kind          string   `json:"kind"`          // "album" or "photos"
	Label         string   `json:"label,omitempty"`
	Protected     bool     `json:"protected,omitempty"` // a password is needed
	ExpiresAt     string   `json:"expires_at,omitempty"`
	AllowDownload bool     `json:"allow_download"`
	AllowUpload   bool     `json:"allow_upload,omitempty"`
	ShowMetadata  bool     `json:"show_metadata"`
	AlbumID       string   `json:"album_id,omitempty"`
	AlbumName     string   `json:"album_name,omitempty"`
	CoverID       string   `json:"cover_id,omitempty"`
	IDs           []string `json:"ids,omitempty"`
}

// PhotoSharedLinkInput makes a shared link (POST PhotosLinksPath): AlbumID or IDs.
type PhotoSharedLinkInput struct {
	AlbumID       string   `json:"album_id,omitempty"`
	IDs           []string `json:"ids,omitempty"`
	Label         string   `json:"label,omitempty"`
	Password      string   `json:"password,omitempty"`
	ExpiresAt     string   `json:"expires_at,omitempty"`
	AllowDownload bool     `json:"allow_download"`
	AllowUpload   bool     `json:"allow_upload,omitempty"`
	ShowMetadata  bool     `json:"show_metadata"`
}

// PhotoFeatures is what the library behind Pocket Photos can do for this
// person now (GET PhotosFeaturesPath). Driver is "immich-bundled",
// "immich-external" or "native".
type PhotoFeatures struct {
	Contract string                  `json:"contract"`
	Driver   string                  `json:"driver"`
	Features map[string]PhotoFeature `json:"features"`
}

// The features a library reports.
const (
	PhotoFeatureSmartSearch = "smart_search"
	PhotoFeatureFaces       = "faces"
	PhotoFeatureOCR         = "ocr"
	PhotoFeatureMemories    = "memories"
	PhotoFeatureMap         = "map"
	PhotoFeatureSharedLinks = "shared_links"
	PhotoFeatureViewerEdits = "viewer_edits" // reversible crop, rotate, mirror in the viewer
	PhotoFeatureStacks      = "stacks"       // Photo Lab's edited copies stacked on their original
	PhotoFeaturePhoneBackup = "phone_backup"
	PhotoFeatureTrash       = "trash"
)

// The states of a feature.
const (
	PhotoFeatureOK          = "ok"
	PhotoFeatureNeedsAddon  = "needs_addon" // it needs something switched on first (Reason says what)
	PhotoFeatureUnavailable = "unavailable" // it is there but doesn't answer now
	PhotoFeatureUnsupported = "unsupported" // this library doesn't have it at all
)

type PhotoFeature struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// On returns whether a feature can be used now.
func (f PhotoFeatures) On(name string) bool { return f.Features[name].Status == PhotoFeatureOK }

// The "code" of an error answer from the routes above.
const (
	PhotoErrNotSupported = "not_supported" // 501: this library has no such feature
	PhotoErrUnavailable  = "unavailable"   // 503: the feature (or the library) doesn't answer now
	PhotoErrNoLibrary    = "connection_unavailable"
)
