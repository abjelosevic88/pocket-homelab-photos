package server

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// The legacy /api/v1/immich/* routes (docs/library.md, "Legacy routes"):
//
//   - on an Immich install the whole alias stays, IDs translated through the
//     ID map, so an ID published before a move to Immich still works after it;
//   - on any other driver only what stored addresses need is served: GET
//     /immich/assets/{id}/thumbnail (?size=) and /immich/assets/{id}/original,
//     byte ranges and access checks as on /api/v1/photos. Everything else
//     answers 410 "use /api/v1/photos".

var legacyMedia = regexp.MustCompile(`^/assets/([0-9a-fA-F-]{36})/(thumbnail|original)$`)

// legacyGone is what the alias says about a route a non-Immich library doesn't serve.
const legacyGone = "this address is from an older Pocket Photos; use /api/v1/photos"

func (s *Server) legacyOnLibrary(w http.ResponseWriter, r *http.Request, path string) {
	m := legacyMedia.FindStringSubmatch(path)
	if r.Method != http.MethodGet || m == nil || !assetIDRe.MatchString(m[1]) {
		writeJSON(w, http.StatusGone, map[string]string{"error": legacyGone, "code": "gone"})
		return
	}
	kind := library.MediaOriginal
	if m[2] == "thumbnail" {
		switch r.URL.Query().Get("size") {
		case "preview":
			kind = library.MediaPreview
		case "fullsize":
			kind = library.MediaFullsize
		default:
			kind = library.MediaThumbnail
		}
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	s.serveMedia(w, r, l, strings.ToLower(m[1]), kind)
}

// idTranslator is the part of a library that knows its store's IDs.
type idTranslator interface {
	Instance() string
}

type legacyIDs struct {
	ids  library.IDMap
	inst string
}

func (s *Server) legacyIDs(l idTranslator) legacyIDs { return legacyIDs{s.idMap(), l.Instance()} }

// pathKinds are the kinds of the IDs that follow these words in a legacy path.
var pathKinds = map[string]string{"assets": library.KindAsset, "albums": library.KindAlbum, "people": library.KindPerson, "shared-links": library.KindLink, "stacks": library.KindStack}

// path translates Pocket's IDs in a legacy path to the store's.
func (t legacyIDs) path(p string) string {
	parts := strings.Split(p, "/")
	for i := 1; i+1 < len(parts); i++ {
		if kind, ok := pathKinds[parts[i]]; ok && assetIDRe.MatchString(parts[i+1]) {
			parts[i+1] = t.ids.ToSource(kind, t.inst, parts[i+1])
		}
	}
	return strings.Join(parts, "/")
}

// requestKeys are the keys of a legacy request body whose values are IDs of a kind.
var requestKeys = map[string]string{
	"ids": library.KindAsset, "assetIds": library.KindAsset, "assetId": library.KindAsset, "primaryAssetId": library.KindAsset,
	"albumId": library.KindAlbum, "albumIds": library.KindAlbum,
	"personId": library.KindPerson, "personIds": library.KindPerson,
}

// request translates the IDs in a legacy request body (JSON) to the store's.
func (t legacyIDs) request(raw []byte) []byte {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw
	}
	var walk func(v any, kind string) any
	walk = func(v any, kind string) any {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if kk, ok := requestKeys[k]; ok {
					x[k] = walk(val, kk)
				} else {
					x[k] = walk(val, kind)
				}
			}
		case []any:
			for i := range x {
				x[i] = walk(x[i], kind)
			}
		case string:
			if kind != "" && assetIDRe.MatchString(x) {
				return t.ids.ToSource(kind, t.inst, x)
			}
		}
		return v
	}
	out, err := json.Marshal(walk(v, ""))
	if err != nil {
		return raw
	}
	return out
}

// responseKinds: under these keys of an answer, an "id" is of this kind ("" = not a library ID: users, faces).
var responseKinds = map[string]string{
	"assets": library.KindAsset, "items": "=", "album": library.KindAlbum, "albums": library.KindAlbum,
	"people": library.KindPerson, "person": library.KindPerson, "stack": library.KindStack,
	"owner": "", "user": "", "albumUsers": "", "sharedUsers": "", "exifInfo": "", "faces": "", "tags": "", "data": "",
}

// responseIDs are keys holding IDs of a kind wherever they are.
var responseIDs = map[string]string{
	"albumThumbnailAssetId": library.KindAsset, "livePhotoVideoId": library.KindAsset, "primaryAssetId": library.KindAsset,
	"assetId": library.KindAsset, "assetIds": library.KindAsset,
}

// response translates the store's IDs in a legacy answer (JSON) to Pocket's.
func (t legacyIDs) response(path string, raw []byte) []byte {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw
	}
	root := ""
	if parts := strings.Split(strings.SplitN(path, "?", 2)[0], "/"); len(parts) > 1 {
		switch parts[1] {
		case "assets", "map", "timeline", "trash", "download":
			root = library.KindAsset
		default:
			root = pathKinds[parts[1]]
		}
	}
	pub := func(kind string, v any) any {
		switch x := v.(type) {
		case string:
			if assetIDRe.MatchString(x) {
				return t.ids.ToPocket(kind, t.inst, x)
			}
		case []any:
			for i, e := range x {
				if s, ok := e.(string); ok && assetIDRe.MatchString(s) {
					x[i] = t.ids.ToPocket(kind, t.inst, s)
				}
			}
		}
		return v
	}
	var walk func(v any, kind string)
	walk = func(v any, kind string) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				switch {
				case k == "id" && kind != "":
					x[k] = pub(kind, val)
				case responseIDs[k] != "":
					x[k] = pub(responseIDs[k], val)
				default:
					child, ok := responseKinds[k]
					if !ok || child == "=" {
						child = kind
					}
					walk(val, child)
				}
			}
		case []any:
			for _, e := range x {
				walk(e, kind)
			}
		}
	}
	walk(v, root)
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}
