package server

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// Pocket Core app links (docs/links.md in pocket-homelab-core), Photos as the
// target: another Pocket app the person allowed in Core (Pocket Photo Lab)
// may act here for them with a pcx_ token, only within these scopes. Every
// route not listed in linkRoutes stays closed to it (403).

var linkOffers = []core.Offer{
	{Scope: "photos:read", Name: "See your photos", Description: "Browse and search your photo library and open thumbnails and originals (Pocket Photo Lab picks pictures to edit). Nothing is changed."},
	{Scope: "photos:write", Name: "Add photos", Description: "Add new photos to your library and stack them on the photo they came from (Pocket Photo Lab saves edited copies there). It cannot change or delete the photos you have."},
}

// capabilities are what Pocket Search, Pocket Day and Pocket Hub may ask
// here for a person (docs/capabilities.md in pocket-homelab-core): one value
// for the manifest, the /pocket routes and linkAllows. Nothing can be added
// by a quick line: a photo is not something one types.
var capabilities = core.Capabilities{
	Search: &core.Searchable{What: "Your photos and videos, by what is in them (\"dog on the beach\")", Kinds: []string{"photo", "video"}, Bangs: []string{"photos", "photo"}},
	Day:    &core.DayFeed{Label: "Photos", One: "photo", Many: "photos", Unit: "count", What: "The photos and videos you took that day"},
	Widget: &core.Widget{Title: "On this day", What: "Your photos from this date in earlier years"},
	Attach: &core.Attachable{What: "Your photos and videos", Kinds: []string{"photo"}},
}

// entities are the items here that have a pocket:// address (docs/refs.md in
// pocket-homelab-core): a photo or video (both open in the viewer) and an album.
var entities = []core.Entity{
	{Kind: "photo", Name: "Photo", Path: "/?photo={id}"},
	{Kind: "album", Name: "Album", Path: "/albums/{id}"},
}

type linkRoute struct {
	methods string
	path    *regexp.Regexp
	scope   string // "" = any linked app
}

var linkRoutes = []linkRoute{
	{"GET", regexp.MustCompile(`^/api/v1/auth/me$`), ""},
	// Pocket's contract (sdk/photos.go): what linked apps use
	{"GET", regexp.MustCompile(`^/api/v1/photos/(features|timeline|albums|stats)$`), "photos:read"},
	{"GET", regexp.MustCompile(`^/api/v1/photos/albums/[a-fA-F0-9-]{36}$`), "photos:read"},
	{"POST", regexp.MustCompile(`^/api/v1/photos/search$`), "photos:read"},
	{"GET", regexp.MustCompile(`^/api/v1/photos/assets/[a-fA-F0-9-]{36}(/(thumbnail|original|video))?$`), "photos:read"},
	{"POST", regexp.MustCompile(`^/api/v1/photos/(assets|stacks)$`), "photos:write"},
	// the legacy alias, for apps not yet on the contract (docs/library.md)
	{"GET", regexp.MustCompile(`^/api/v1/immich/(users/me|timeline/(buckets|bucket)|albums)$`), "photos:read"},
	{"POST", regexp.MustCompile(`^/api/v1/immich/search/(metadata|smart|random)$`), "photos:read"},
	{"GET", regexp.MustCompile(`^/api/v1/photos(/[a-fA-F0-9-]{36}(/picture)?)?$`), "photos:read"},
	{"GET", regexp.MustCompile(`^/api/v1/immich/assets/[a-fA-F0-9-]{36}(/(thumbnail|original))?$`), "photos:read"},
	{"POST", regexp.MustCompile(`^/api/v1/immich/(assets|stacks)$`), "photos:write"},
}

var errLinkScope = errors.New("outside the link's scope")

// linkAllows reports whether a link token with these scopes may make this request.
func linkAllows(scopes []string, r *http.Request) bool {
	if capabilities.LinkAllows(scopes, r) || recordsContract.LinkAllows(scopes, r) {
		return true
	}
	for _, lr := range linkRoutes {
		if !strings.Contains(" "+lr.methods+" ", " "+r.Method+" ") || !lr.path.MatchString(r.URL.Path) {
			continue
		}
		if lr.scope == "" {
			return true
		}
		for _, sc := range scopes {
			if sc == lr.scope {
				return true
			}
		}
	}
	return false
}

// linkUser validates a pcx_ token, checks the route against its scopes and
// maps it to the person it acts for.
func (s *Server) linkUser(ctx context.Context, tok string, r *http.Request) (*store.User, error) {
	in, err := s.core.Introspect(ctx, tok)
	if err != nil {
		return nil, err
	}
	if !in.Active || !in.Delegated() || in.Audience != "photos" || in.User == nil || in.User.Email == "" || in.App == nil || in.App.Slug == "" {
		return nil, http.ErrNoCookie
	}
	if !linkAllows(strings.Fields(in.Scope), r) {
		return nil, errLinkScope
	}
	return s.coreIdentityUser(ctx, in)
}

// sibling addresses from Core, cached a minute ("Edit in Photo Lab").
var siblingCache = struct {
	sync.Mutex
	m map[string]siblingURL
}{m: map[string]siblingURL{}}

type siblingURL struct {
	url string
	at  time.Time
}

func (s *Server) siblingURL(ctx context.Context, slug string) string {
	if !s.core.Configured() {
		return ""
	}
	siblingCache.Lock()
	if v, ok := siblingCache.m[slug]; ok && time.Since(v.at) < time.Minute {
		siblingCache.Unlock()
		return v.url
	}
	siblingCache.Unlock()
	url := ""
	if res, err := s.core.Resolve(ctx, slug); err == nil {
		url = res.PublicURL
		if url == "" {
			url = res.URL
		}
	}
	siblingCache.Lock()
	siblingCache.m[slug] = siblingURL{url, time.Now()}
	siblingCache.Unlock()
	return url
}
