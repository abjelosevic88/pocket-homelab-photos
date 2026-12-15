// Package library is the seam between Pocket Photos and the library that holds
// the photos: Pocket's own shapes (the contract in the Core SDK, sdk/photos.go)
// and the Library every driver implements. The UI, Pocket Core's tools, the
// linked apps, Search, Day and Hub only ever see these shapes; a driver
// translates at its own edge (library/immich) or uses them directly (the
// Pocket library, later).
//
// IDs are Pocket's own. A driver whose store gives its own IDs (Immich gives
// one on every upload) translates them through the IDMap, so an ID that was
// published once (a ?photo= link, a pocket:// address, a stored thumbnail URL,
// a Photo Lab reference) keeps working after the library moves.
package library

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// Pocket's shapes, one definition for Pocket Photos and the apps (sdk/photos.go).
type (
	Asset           = core.PhotoAsset
	Place           = core.PhotoPlace
	Camera          = core.PhotoCamera
	PersonRef       = core.PhotoPersonRef
	Query           = core.PhotoQuery
	Page            = core.PhotoPage
	Patch           = core.PhotoPatch
	Uploaded        = core.PhotoUploaded
	Stack           = core.PhotoStack
	Edit            = core.PhotoEdit
	Bucket          = core.PhotoBucket
	Album           = core.PhotoAlbum
	Member          = core.PhotoMember
	MemberInput     = core.PhotoMemberInput
	AlbumChange     = core.PhotoAlbumChange
	Failure         = core.PhotoFailure
	Person          = core.PhotoPerson
	People          = core.PhotoPeople
	Memory          = core.PhotoMemory
	Marker          = core.PhotoMarker
	Stats           = core.PhotoStats
	SharedLink      = core.PhotoSharedLink
	SharedLinkInput = core.PhotoSharedLinkInput
	Features        = core.PhotoFeatures
	Feature         = core.PhotoFeature
)

// The drivers (LIBRARY_DRIVER).
const (
	DriverNative         = "native"
	DriverImmichBundled  = "immich-bundled"
	DriverImmichExternal = "immich-external"
)

// IsImmich says whether a driver keeps the library in Immich.
func IsImmich(driver string) bool {
	return driver == DriverImmichBundled || driver == DriverImmichExternal
}

// Errors every driver uses, so the routes answer the same way whatever is behind them.
var (
	ErrNotFound     = errors.New("not found")
	ErrNotSupported = errors.New("this library doesn't support that")
	ErrUnavailable  = errors.New("the library isn't answering right now")
	ErrInvalid      = errors.New("invalid request")
)

// Error is an error with words for the person and the kind it is (one of the Err values).
type Error struct {
	Kind error
	Msg  string
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Kind }

// Errorf is an error of a kind with its own words.
func Errorf(kind error, msg string) error { return &Error{Kind: kind, Msg: msg} }

// MediaKind is which file of an asset to read.
type MediaKind string

const (
	MediaThumbnail MediaKind = core.PhotoThumbnail
	MediaPreview   MediaKind = core.PhotoPreview
	MediaFullsize  MediaKind = core.PhotoFullsize
	MediaOriginal  MediaKind = "original"
	MediaVideo     MediaKind = "video" // a video a browser can play
)

// MediaOptions are what a media read asks for.
type MediaOptions struct {
	Edited  bool        // with the viewer's edits (the default for pictures)
	Headers http.Header // Range, If-Range, Accept from the caller
}

// Media is a file being read: status (200, 206, 304…), its headers and its bytes. The caller closes Body.
//
// A driver that reads local files sets Content instead (with ModTime): the route
// then answers byte ranges, If-Range and HEAD itself (http.ServeContent), and
// Status is ignored. Body is still what is closed (the same file).
type Media struct {
	Status  int
	Header  http.Header
	Body    io.ReadCloser
	Content io.ReadSeeker
	ModTime time.Time
}

// Upload is a new original for the library.
type Upload struct {
	Name     string
	Body     io.Reader
	Taken    time.Time // the date of a file without one of its own
	Modified time.Time
	// ID is the Pocket ID the photo was already published under (a move between
	// libraries). The library keeps it: when the bytes are new the photo gets it;
	// when they are a duplicate it becomes another ID of the photo already there.
	ID string
}

// PeopleQuery pages through the people in a library.
type PeopleQuery struct {
	Page, Size int
	Hidden     bool
}

// PersonPatch changes a person (nil: unchanged).
type PersonPatch struct {
	Name      *string `json:"name,omitempty"`
	Hidden    *bool   `json:"hidden,omitempty"`
	BirthDate *string `json:"birth_date,omitempty"` // "2019-04-02", "" clears it
	// CoverAssetID is a photo of theirs whose face becomes their picture.
	CoverAssetID *string `json:"cover_asset_id,omitempty"`
}

// Face is a face on a photo: its box in fractions of the upright picture
// (x1, y1, x2, y2) and who it is ("" nobody yet).
type Face struct {
	ID         string     `json:"id"`
	Box        [4]float64 `json:"box"`
	PersonID   string     `json:"person_id,omitempty"`
	PersonName string     `json:"person_name,omitempty"`
	Manual     bool       `json:"manual,omitempty"` // placed or put on its person by hand
}

// FaceEditor is a library whose faces can be put right one by one (both
// drivers): who a face is, a face it missed, something that isn't a face.
type FaceEditor interface {
	AssetFaces(ctx context.Context, assetID string) ([]Face, error)
	// SetFacePerson puts a face on a person; "" leaves it on nobody (ErrNotSupported where the library can't).
	SetFacePerson(ctx context.Context, faceID, personID string) (*Face, error)
	// AddFace is a face drawn by hand on a photo, of a person.
	AddFace(ctx context.Context, assetID string, box [4]float64, personID string) (*Face, error)
	// RemoveFace says a face isn't one: it goes, and isn't found there again.
	RemoveFace(ctx context.Context, faceID string) error
	CreatePerson(ctx context.Context, name string) (*Person, error)
}

// DuplicateGroup is photos that look the same (nearly identical pictures).
type DuplicateGroup struct {
	ID     string  `json:"id"`
	Assets []Asset `json:"assets"`
}

// Deduper is a library that finds photos that look the same.
type Deduper interface {
	Duplicates(ctx context.Context) ([]DuplicateGroup, error)
	// ResolveDuplicates keeps some photos of a group and moves the others to the
	// trash; the group is then done (keeping all says they aren't duplicates).
	ResolveDuplicates(ctx context.Context, groupID string, keep, trash []string) error
}

// PeopleEditor is a library whose people can be hidden and merged (both
// drivers): PATCH /api/v1/photos/people/{id} and POST …/{id}/merge.
type PeopleEditor interface {
	UpdatePerson(ctx context.Context, id string, p PersonPatch) (*Person, error)
	// MergePeople puts the faces of ids on into and removes them.
	MergePeople(ctx context.Context, into string, ids []string) (*Person, error)
}

// Checker is a library that can say which files it already has before they
// are sent: SHA-1 checksums (40 hex digits) in, checksum → photo ID out for
// those it holds (the trash included). The phone app asks before uploading.
type Checker interface {
	Have(ctx context.Context, sha1s []string) (map[string]string, error)
}

// SidecarKeeper is a library that keeps a photo's sidecars (an iPhone's .aae
// edits, an .xmp) next to its original, so a backup and a restore carry them:
// the Pocket library. A sidecar is never changed once written; one sent again
// with other bytes is the new version (the old file goes).
type SidecarKeeper interface {
	AddSidecar(ctx context.Context, assetID, name string, body io.Reader) (*Sidecar, error)
	OpenSidecar(ctx context.Context, assetID, name string) (io.ReadCloser, int64, error)
}

// Sidecar is a sidecar kept with a photo.
type Sidecar struct {
	AssetID string `json:"asset_id"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	SHA1    string `json:"sha1"`
	// Same: these bytes were kept for the photo already (a phone sending it again).
	Same bool `json:"same"`
}

// VideoState says whether a video plays in a browser yet.
type VideoState struct {
	// State is "ready" (it plays: as it is, or its playable copy is made),
	// "preparing" (the copy is being made) or "failed" (it couldn't be made).
	State string `json:"state"`
	Error string `json:"error,omitempty"` // why it failed, or why the last try did
}

// VideoStater is a library that makes playable copies of videos itself and
// can say how far one is (the Pocket library).
type VideoStater interface {
	VideoState(ctx context.Context, id string) (*VideoState, error)
}

// Library is one person's library through a driver. Every call is made as that
// person: a driver never shows them what isn't theirs or shared with them.
type Library interface {
	Driver() string
	// Instance names the store behind this library (for the ID map): "immich:<address>" or "native".
	Instance() string

	Features(ctx context.Context) (Features, error)
	Stats(ctx context.Context) (*Stats, error)
	Timeline(ctx context.Context, q Query) ([]Bucket, error)
	Search(ctx context.Context, q Query) (*Page, error)
	Map(ctx context.Context) ([]Marker, error)
	Memories(ctx context.Context, on string) ([]Memory, error)
	ReverseGeocode(ctx context.Context, lat, lon float64) (*Place, error)

	Asset(ctx context.Context, id string) (*Asset, error)
	UpdateAsset(ctx context.Context, id string, p Patch) (*Asset, error)
	UpdateAssets(ctx context.Context, ids []string, p Patch) error
	Trash(ctx context.Context, ids []string, force bool) error
	Restore(ctx context.Context, ids []string) error
	Upload(ctx context.Context, u Upload) (*Uploaded, error)
	Media(ctx context.Context, id string, kind MediaKind, o MediaOptions) (*Media, error)
	Download(ctx context.Context, ids []string) (*Media, error)
	Stack(ctx context.Context, ids []string) (*Stack, error)
	GetStack(ctx context.Context, id string) (*Stack, error)
	Unstack(ctx context.Context, id string) error
	Edits(ctx context.Context, id string) ([]Edit, error)
	SetEdits(ctx context.Context, id string, edits []Edit) error
	ClearEdits(ctx context.Context, id string) error

	Albums(ctx context.Context) ([]Album, error)
	Album(ctx context.Context, id string) (*Album, error)
	CreateAlbum(ctx context.Context, name string, ids []string) (*Album, error)
	RenameAlbum(ctx context.Context, id, name string) (*Album, error)
	DeleteAlbum(ctx context.Context, id string) error
	AddToAlbum(ctx context.Context, id string, ids []string) (*AlbumChange, error)
	RemoveFromAlbum(ctx context.Context, id string, ids []string) (*AlbumChange, error)
	// ShareAlbum shares an album with a person of this install (by email) as
	// editor or viewer, or changes their role; only the album's owner can.
	ShareAlbum(ctx context.Context, id string, m MemberInput) (*Album, error)
	// UnshareAlbum takes a person off an album: the owner, or the person themselves.
	UnshareAlbum(ctx context.Context, id, email string) error

	People(ctx context.Context, q PeopleQuery) (*People, error)
	Person(ctx context.Context, id string) (*Person, error)
	RenamePerson(ctx context.Context, id, name string) (*Person, error)
	PersonThumbnail(ctx context.Context, id string) (*Media, error)

	SharedLinks(ctx context.Context) ([]SharedLink, error)
	CreateSharedLink(ctx context.Context, in SharedLinkInput) (*SharedLink, error)
	DeleteSharedLink(ctx context.Context, id string) error
}

// Kinds of IDs the ID map keeps.
const (
	KindAsset  = "asset"
	KindAlbum  = "album"
	KindPerson = "person"
	KindStack  = "stack"
	KindLink   = "link"
)

// IDMap translates Pocket's public IDs to and from the IDs of one store
// (instance). An ID without an entry is the same on both sides: a library that
// was always in Immich keeps Immich's IDs as Pocket's.
type IDMap interface {
	ToSource(kind, instance, pocketID string) string
	ToPocket(kind, instance, sourceID string) string
	Put(ctx context.Context, kind, instance, pocketID, sourceID string) error
}

// Identity is the ID map of a library with no entries.
type Identity struct{}

func (Identity) ToSource(_, _, id string) string                           { return id }
func (Identity) ToPocket(_, _, id string) string                           { return id }
func (Identity) Put(context.Context, string, string, string, string) error { return nil }

// ---- moving a library between drivers (internal/mover) ----

// ExportAsset is a photo or video as the mover reads it from a library: the
// asset in Pocket's shape and what a copy needs beyond it.
type ExportAsset struct {
	Asset
	Checksum     string // SHA-1 of the original, 40 hex digits
	Hidden       bool   // the moving part of a Live Photo: not on the timeline by itself
	Locked       bool   // in a locked folder (needs the person's PIN to read)
	Offline      bool   // the library knows it but can't reach its file
	Edited       bool   // has viewer edits
	TrashedAt    string // RFC 3339, when it went to the trash
	FileModified string // RFC 3339
	Orientation  int
	// SourcePath is where the original is on the source's own disk ("" when
	// unknown); the mover reads it there when it can, else through Media.
	SourcePath string
	Faces      []ExportFace
	// UnassignedFaces are faces the source found but put on nobody (not carried:
	// the ML add-on finds them again).
	UnassignedFaces int
}

// ExportFace is a face box in fractions of the upright picture (0–1), and whose it is.
type ExportFace struct {
	PersonID       string
	X1, Y1, X2, Y2 float64
}

// ExportAlbum is an album a person owns, with the people it is shared with and its photos.
type ExportAlbum struct {
	Album
	CreatedAt string
	AssetIDs  []string
}

// Exporter is a library the mover can read whole, one person at a time:
// every photo (archived, in the trash, Live Photo parts too), the albums the
// person owns, their stacks and the people in their photos.
type Exporter interface {
	ExportAssets(ctx context.Context, visit func(ExportAsset) error) error
	ExportAlbums(ctx context.Context) ([]ExportAlbum, error)
	ExportStacks(ctx context.Context) ([]Stack, error)
	ExportPeople(ctx context.Context) ([]Person, error)
}

// Imported is what an import did with one photo.
type Imported struct {
	ID        string
	Duplicate bool // the same bytes were there already under another ID (the ID now opens that photo)
	Skipped   bool // it was there from an earlier run
	Linked    bool // the original was hard-linked, not copied
	Bytes     int64
}

// Importer is a library the mover can write into with everything kept: IDs,
// dates, favourites, archive and trash, albums with their people, stacks, people
// and their faces.
type Importer interface {
	// ImportAsset takes a photo in: open gives the original (path is a file on
	// this machine that may be hard-linked instead of copied, "" if none).
	ImportAsset(ctx context.Context, a ExportAsset, open func() (r io.ReadCloser, path string, err error)) (*Imported, error)
	// LinkLive pairs a Live Photo's picture and its moving part.
	LinkLive(ctx context.Context, pictureID, videoID string) error
	// ImportAlbum and ImportStack say what they couldn't keep (a member
	// without an account here, a photo that didn't come over).
	ImportAlbum(ctx context.Context, a ExportAlbum) (problems []string, err error)
	ImportStack(ctx context.Context, s Stack) (problems []string, err error)
	ImportPerson(ctx context.Context, p Person) error
	ImportFaces(ctx context.Context, assetID string, faces []ExportFace) error
}

// MoveCounts are what a person's library holds, counted the same way on both
// sides of a move (the mover's report compares them).
type MoveCounts struct {
	Assets       int   `json:"assets"`
	Images       int   `json:"images"`
	Videos       int   `json:"videos"`
	LiveParts    int   `json:"live_parts"` // a Live Photo's moving part (not on the timeline by itself)
	LivePairs    int   `json:"live_pairs"`
	Archived     int   `json:"archived"`
	Trashed      int   `json:"trashed"`
	Favorites    int   `json:"favorites"`
	Located      int   `json:"located"` // with GPS
	Albums       int   `json:"albums"`
	AlbumPhotos  int   `json:"album_photos"` // photos in albums, counted once per album
	AlbumMembers int   `json:"album_members"`
	Stacks       int   `json:"stacks"`
	StackPhotos  int   `json:"stack_photos"`
	People       int   `json:"people"`
	NamedPeople  int   `json:"named_people"`
	Faces        int   `json:"faces"`
	Bytes        int64 `json:"bytes"`
}

// MoveCounter is a library that counts itself for a move's report.
type MoveCounter interface {
	MoveCounts(ctx context.Context) (MoveCounts, error)
}

// ---- moving both ways (phase 5): what a target may also do ----

// LightExporter reads a person's photos without their face boxes (quicker:
// the mover reads a target this way to see what it holds already).
type LightExporter interface {
	ExportAssetsLight(ctx context.Context, visit func(ExportAsset) error) error
}

// Settler is a target that works on what it took in after the copy (Immich
// makes its pictures, reads metadata and finds faces): Settle waits until that
// work is done or ctx ends. progress gets a line now and then.
type Settler interface {
	Settle(ctx context.Context, progress func(string)) error
}

// FaceMatch is one person of the source with their face boxes, photo by photo.
type FaceMatch struct {
	Person Person
	Faces  map[string][]ExportFace // asset ID → this person's boxes on it
}

// FaceMatcher is a target that finds faces itself (Immich): the people are put
// back by matching the source's face boxes to the faces it found. What can't be
// matched comes back as problems (one line each).
type FaceMatcher interface {
	MatchPeople(ctx context.Context, people []FaceMatch) (problems []string, err error)
}

// EditKeeper is a library that keeps viewer edits as instructions it doesn't
// apply itself (the Pocket library, until it has viewer edits): a moved-in
// edited photo comes with a rendered copy stacked on it, and the instructions
// are kept so a move back can apply them again.
type EditKeeper interface {
	KeepEdits(ctx context.Context, assetID string, edits []Edit) error
	KeptEdits(ctx context.Context, assetID string) ([]Edit, error)
}

// SharedLinkImporter is a target that can take a shared link in under the ID it was published with.
type SharedLinkImporter interface {
	ImportSharedLink(ctx context.Context, l SharedLink) error
}
