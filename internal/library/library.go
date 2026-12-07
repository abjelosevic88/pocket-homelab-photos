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

// Checker is a library that can say which files it already has before they
// are sent: SHA-1 checksums (40 hex digits) in, checksum → photo ID out for
// those it holds (the trash included). The phone app asks before uploading.
type Checker interface {
	Have(ctx context.Context, sha1s []string) (map[string]string, error)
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
