// Package immichcontract is what Pocket Photos (its UI, its own code and the apps linked to it)
// expects from Immich's HTTP API: every call, in the order a fresh library would see it, with the
// answer fields Pocket reads. It runs two ways:
//
//   - against recordings (testdata/<version>/), on every `go test`: the recordings still have every
//     field Pocket reads, and the fake Immich in fake.go replays them for the server package's tests;
//   - against a live Immich (scripts/immich-live), nightly and before any Immich update reaches the
//     bundled install, which also re-records testdata when asked (IMMICH_CONTRACT_RECORD).
//
// Immich is AGPL: this file describes requests and answers (data), it holds none of Immich's code.
package immichcontract

// Auth says who sends a call.
type Auth string

const (
	AuthNone   Auth = "none"
	AuthAdmin  Auth = "admin"   // Bearer session of the administrator (bundled setup, scans)
	AuthSessA  Auth = "session" // Bearer session of person A (password connections; making API keys)
	AuthA      Auth = "a"       // person A's API key (how Pocket Photos reaches a library)
	AuthB      Auth = "b"       // person B's API key (another person on the same Immich)
	adminEmail      = "pocket-photos@pocket.invalid"
	emailA          = "anna@contract.invalid"
	emailB          = "boris@contract.invalid"
)

// Upload is a multipart upload as Pocket Photos sends it (assetData, fileCreatedAt, fileModifiedAt).
type Upload struct {
	File    string // in testdata/media
	Name    string // file name Immich is told
	Created string // RFC 3339
}

// Call is one request and what Pocket needs from the answer.
type Call struct {
	Name   string // recording file name; unique
	Group  string // one of Groups (the proxy's 16 route groups) or an "outside:" group
	Method string
	Path   string // /api is added; {placeholders} come from Save of earlier calls
	Body   any    // JSON body; strings "{x}" are replaced
	Upload *Upload
	Auth   Auth
	Range  string // Range header
	Status []int  // accepted statuses; the first is what Immich normally answers
	Fields []string
	Media  string            // the answer is media with this Content-Type prefix
	Save   map[string]string // placeholder ← JSON path in the answer
	Wait   bool              // after this call, wait until Immich's job queues are empty
	// Values of these placeholders must not appear anywhere in the answer (another person's photos).
	Excludes []string
	// Live only: the call is skipped when Immich lacks what it needs (e.g. no face found yet).
	Optional bool
	// What it reads is undone later in the run, so it isn't read again after an upgrade.
	Transient bool
}

// Groups are the route groups the proxy (server/immich.go immichRules) lets through, in its order.
var Groups = []string{
	"read",         // users/me, server/*, statistics, search cities/explore/suggestions, map markers, timeline
	"search",       // POST search/metadata|smart|random|large-assets
	"collections",  // GET POST albums, shared-links, memories
	"people",       // GET people
	"assets",       // POST PUT DELETE assets
	"asset",        // GET PUT assets/{id}
	"asset-media",  // thumbnail, original, video playback
	"asset-edits",  // viewer edits
	"album-link",   // GET PATCH DELETE albums/{id}, shared-links/{id}
	"album-assets", // PUT DELETE albums/{id}/assets
	"person",       // GET PUT people/{id}
	"person-media", // people/{id}/thumbnail|statistics
	"memory",       // GET PUT DELETE memories/{id}
	"trash",        // POST trash/restore/assets
	"download",     // POST download/archive|info
	"stacks",       // POST stacks
}

// Field lists reused below. "a.b[].c:type|null"; "key?:" may be absent.
var (
	assetFields = []string{
		"id:string", "type:string", "originalFileName:string", "originalMimeType:string",
		"fileCreatedAt:string", "localDateTime:string", "isFavorite:bool", "isTrashed:bool",
		"visibility:string", "width:number|null", "height:number|null", "livePhotoVideoId:string|null",
		"thumbhash:string|null", "isEdited:bool", "duration:string|number|null",
	}
	exifFields = []string{
		"exifInfo:object", "exifInfo.city:string|null", "exifInfo.state:string|null", "exifInfo.country:string|null",
		"exifInfo.make:string|null", "exifInfo.model:string|null", "exifInfo.description:string|null",
		"exifInfo.fileSizeInByte:number|null", "exifInfo.exifImageWidth:number|null", "exifInfo.exifImageHeight:number|null",
		"exifInfo.latitude:number|null", "exifInfo.longitude:number|null",
	}
	albumFields = []string{"id:string", "albumName:string", "assetCount:number", "albumThumbnailAssetId:string|null", "shared:bool"}
	linkFields  = []string{"id:string", "key:string", "type:string", "expiresAt:string|null", "allowDownload:bool", "showMetadata:bool"}
)

func prefix(p string, fields []string) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = p + f
	}
	return out
}

func join(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

var searchPage = join([]string{"assets:object", "assets.items:array", "assets.nextCursor?:string|null"})

func filter(extra map[string]any) map[string]any {
	f := map[string]any{"trashedAt": map[string]any{"eq": nil}}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

// Calls is the contract, in order: a fresh Immich is set up the way Pocket Photos' bundled mode
// does it, two people get libraries, and then every route Pocket uses is called.
var Calls = []Call{
	// ---- outside the proxy: bundled setup (bundled.go) ----
	{Name: "server-version", Group: "read", Method: "GET", Path: "/server/version", Auth: AuthNone, Status: []int{200},
		Fields: []string{"major:number", "minor:number", "patch:number"}},
	{Name: "bundled-admin-sign-up", Group: "outside:bundled", Method: "POST", Path: "/auth/admin-sign-up", Auth: AuthNone, Status: []int{201},
		Body: map[string]any{"email": adminEmail, "password": "{adminPassword}", "name": "Pocket Photos"}, Fields: []string{"id:string", "email:string"}},
	{Name: "bundled-admin-sign-up-again", Group: "outside:bundled", Method: "POST", Path: "/auth/admin-sign-up", Auth: AuthNone, Status: []int{400},
		Body: map[string]any{"email": adminEmail, "password": "{adminPassword}", "name": "Pocket Photos"}},
	{Name: "bundled-admin-login", Group: "outside:bundled", Method: "POST", Path: "/auth/login", Auth: AuthNone, Status: []int{201},
		Body: map[string]any{"email": adminEmail, "password": "{adminPassword}"}, Fields: []string{"accessToken:string"}, Save: map[string]string{"adminToken": "accessToken"}},
	{Name: "bundled-login-wrong-password", Group: "outside:bundled", Method: "POST", Path: "/auth/login", Auth: AuthNone, Status: []int{401},
		Body: map[string]any{"email": adminEmail, "password": "not-the-password"}},
	{Name: "bundled-create-user-a", Group: "outside:bundled", Method: "POST", Path: "/admin/users", Auth: AuthAdmin, Status: []int{201},
		Body: map[string]any{"email": emailA, "name": "Anna", "password": "{passwordA}", "shouldChangePassword": false}, Fields: []string{"id:string", "email:string"}},
	{Name: "bundled-create-user-a-again", Group: "outside:bundled", Method: "POST", Path: "/admin/users", Auth: AuthAdmin, Status: []int{400},
		Body: map[string]any{"email": emailA, "name": "Anna", "password": "{passwordA}", "shouldChangePassword": false}},
	{Name: "bundled-create-user-b", Group: "outside:bundled", Method: "POST", Path: "/admin/users", Auth: AuthAdmin, Status: []int{201},
		Body: map[string]any{"email": emailB, "name": "Boris", "password": "{passwordB}", "shouldChangePassword": false}},
	{Name: "bundled-login-a", Group: "outside:bundled", Method: "POST", Path: "/auth/login", Auth: AuthNone, Status: []int{201},
		Body: map[string]any{"email": emailA, "password": "{passwordA}"}, Fields: []string{"accessToken:string"}, Save: map[string]string{"sessionA": "accessToken"}},
	{Name: "bundled-api-key-a", Group: "outside:bundled", Method: "POST", Path: "/api-keys", Auth: AuthSessA, Status: []int{201},
		Body: map[string]any{"name": "Pocket Photos", "permissions": []string{"all"}}, Fields: []string{"secret:string"}, Save: map[string]string{"keyA": "secret"}},
	{Name: "connect-users-me-session", Group: "read", Method: "GET", Path: "/users/me", Auth: AuthSessA, Status: []int{200},
		Fields: []string{"id:string", "email:string", "name:string", "quotaSizeInBytes:number|null", "quotaUsageInBytes:number|null"}},
	{Name: "bundled-logout-a", Group: "outside:bundled", Method: "POST", Path: "/auth/logout", Auth: AuthSessA, Status: []int{200, 201}},
	{Name: "bundled-login-b", Group: "outside:bundled", Method: "POST", Path: "/auth/login", Auth: AuthNone, Status: []int{201},
		Body: map[string]any{"email": emailB, "password": "{passwordB}"}, Save: map[string]string{"sessionB": "accessToken"}},
	{Name: "bundled-api-key-b", Group: "outside:bundled", Method: "POST", Path: "/api-keys", Auth: "sessionB", Status: []int{201},
		Body: map[string]any{"name": "Pocket Photos", "permissions": []string{"all"}}, Save: map[string]string{"keyB": "secret"}},
	{Name: "connect-users-me", Group: "read", Method: "GET", Path: "/users/me", Auth: AuthA, Status: []int{200},
		Fields: []string{"email:string", "name:string"}},

	// ---- outside the proxy: imports (sources.go, clouds.go) and the UI's uploads ----
	{Name: "import-upload-1", Group: "assets", Method: "POST", Path: "/assets", Auth: AuthA, Status: []int{201},
		Upload: &Upload{File: "lake.jpg", Name: "IMG_0001.JPG", Created: "2024-06-14T18:20:00Z"}, Fields: []string{"id:string", "status:string"}, Save: map[string]string{"asset1": "id"}},
	{Name: "import-upload-2", Group: "assets", Method: "POST", Path: "/assets", Auth: AuthA, Status: []int{201},
		Upload: &Upload{File: "beach.jpg", Name: "IMG_0002.JPG", Created: "2024-06-15T09:05:00Z"}, Save: map[string]string{"asset2": "id"}},
	{Name: "import-upload-3", Group: "assets", Method: "POST", Path: "/assets", Auth: AuthA, Status: []int{201},
		Upload: &Upload{File: "portrait.jpg", Name: "IMG_0003.JPG", Created: "2023-12-24T20:00:00Z"}, Save: map[string]string{"asset3": "id"}},
	{Name: "import-upload-video", Group: "assets", Method: "POST", Path: "/assets", Auth: AuthA, Status: []int{201},
		Upload: &Upload{File: "clip.mp4", Name: "MVI_0004.MP4", Created: "2024-06-15T09:06:00Z"}, Save: map[string]string{"video": "id"}},
	{Name: "import-upload-duplicate", Group: "assets", Method: "POST", Path: "/assets", Auth: AuthA, Status: []int{200},
		Upload: &Upload{File: "lake.jpg", Name: "copy-of-IMG_0001.JPG", Created: "2024-06-14T18:20:00Z"}, Fields: []string{"id:string", "status:string"}},
	{Name: "import-upload-b", Group: "assets", Method: "POST", Path: "/assets", Auth: AuthB, Status: []int{201},
		Upload: &Upload{File: "beach.jpg", Name: "B_0001.JPG", Created: "2022-01-02T10:00:00Z"}, Save: map[string]string{"assetB": "id"}},
	{Name: "asset-update-place", Group: "asset", Method: "PUT", Path: "/assets/{asset1}", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"latitude": 43.2967, "longitude": 17.0178, "description": "Lake at dusk", "isFavorite": true}, Fields: assetFields, Wait: true},

	// ---- outside the proxy: scans (bundled_scans.go), place names (clouds.go) ----
	{Name: "scans-start-missing", Group: "outside:scans", Method: "PUT", Path: "/jobs/faceDetection", Auth: AuthAdmin, Status: []int{200},
		Body: map[string]any{"command": "start", "force": false}},
	{Name: "scans-start-missing-smart", Group: "outside:scans", Method: "PUT", Path: "/jobs/smartSearch", Auth: AuthAdmin, Status: []int{200},
		Body: map[string]any{"command": "start", "force": false}},
	{Name: "scans-start-missing-ocr", Group: "outside:scans", Method: "PUT", Path: "/jobs/ocr", Auth: AuthAdmin, Status: []int{200},
		Body: map[string]any{"command": "start", "force": false}, Wait: true},
	{Name: "geocode", Group: "outside:geocode", Method: "GET", Path: "/map/reverse-geocode?lat=43.296700&lon=17.017800", Auth: AuthA, Status: []int{200},
		Fields: []string{"[].city:string|null", "[].state:string|null", "[].country:string|null"}},

	// ---- 1: read ----
	{Name: "server-features", Group: "read", Method: "GET", Path: "/server/features", Auth: AuthA, Status: []int{200},
		Fields: []string{"smartSearch:bool", "facialRecognition:bool", "map:bool", "reverseGeocoding:bool"}},
	{Name: "server-config", Group: "read", Method: "GET", Path: "/server/config", Auth: AuthA, Status: []int{200}, Fields: []string{"trashDays:number"}},
	{Name: "asset-statistics", Group: "read", Method: "GET", Path: "/assets/statistics", Auth: AuthA, Status: []int{200},
		Fields: []string{"images:number", "videos:number", "total:number"}},
	{Name: "album-statistics", Group: "read", Method: "GET", Path: "/albums/statistics", Auth: AuthA, Status: []int{200},
		Fields: []string{"owned:number", "shared:number", "notShared:number"}},
	{Name: "search-cities", Group: "read", Method: "GET", Path: "/search/cities", Auth: AuthA, Status: []int{200}, Fields: []string{"[].id:string"}},
	{Name: "search-explore", Group: "read", Method: "GET", Path: "/search/explore", Auth: AuthA, Status: []int{200}, Fields: []string{"[].fieldName:string", "[].items:array"}},
	{Name: "search-suggestions", Group: "read", Method: "GET", Path: "/search/suggestions?type=country", Auth: AuthA, Status: []int{200}, Fields: []string{":array"}},
	{Name: "map-markers", Group: "read", Method: "GET", Path: "/map/markers", Auth: AuthA, Status: []int{200},
		Fields: []string{"[].id:string", "[].lat:number", "[].lon:number", "[].city:string|null", "[].country:string|null"}},
	{Name: "timeline-buckets", Group: "read", Method: "GET", Path: "/timeline/buckets?visibility=timeline&isTrashed=false&order=desc", Auth: AuthA, Status: []int{200},
		Fields: []string{"[].timeBucket:string", "[].count:number"}, Save: map[string]string{"bucket": "[0].timeBucket"}},
	{Name: "timeline-bucket", Group: "read", Method: "GET", Path: "/timeline/bucket?timeBucket={bucket}&visibility=timeline&isTrashed=false&order=desc", Auth: AuthA, Status: []int{200},
		Fields: []string{"id:array", "id[]:string", "isFavorite:array", "isImage:array", "fileCreatedAt:array"}},

	// ---- 2: search (gallery, records.go, photos_api.go, attach.go, Photo Lab) ----
	{Name: "search-metadata-timeline", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body:   map[string]any{"filter": filter(map[string]any{"visibility": map[string]any{"eq": "timeline"}, "type": map[string]any{"eq": "IMAGE"}}), "size": 30, "withExif": true, "orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"}},
		Fields: join(searchPage, prefix("assets.items[].", assetFields), prefix("assets.items[].", exifFields))},
	{Name: "search-metadata-page", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body:   map[string]any{"filter": filter(nil), "size": 1, "withExif": false, "orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"}},
		Fields: []string{"assets.items:array", "assets.nextCursor:string"}, Save: map[string]string{"cursor": "assets.nextCursor"}},
	{Name: "search-metadata-next-page", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body:   map[string]any{"filter": filter(nil), "size": 1, "withExif": false, "cursor": "{cursor}", "orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"}},
		Fields: []string{"assets.items[].id:string"}},
	{Name: "search-metadata-favorites", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body:   map[string]any{"filter": filter(map[string]any{"isFavorite": map[string]any{"eq": true}}), "size": 30, "withExif": true},
		Fields: []string{"assets.items[].isFavorite:bool"}},
	{Name: "search-metadata-videos", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body:   map[string]any{"filter": filter(map[string]any{"type": map[string]any{"eq": "VIDEO"}}), "size": 30, "withExif": true},
		Fields: []string{"assets.items[].type:string", "assets.items[].duration:string|number|null"}},
	{Name: "search-metadata-taken", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"filter": filter(map[string]any{"takenAt": map[string]any{"gte": "2024-01-01T00:00:00.000Z", "lte": "2024-12-31T23:59:59.000Z"}}), "size": 30, "withExif": true}, Fields: []string{"assets.items[].id:string"}},
	{Name: "search-metadata-filename", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"filter": filter(map[string]any{"originalFileName": map[string]any{"like": "%0002%"}}), "size": 30, "withExif": true}, Fields: []string{"assets.items[].originalFileName:string"}},
	{Name: "search-metadata-trash", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"filter": map[string]any{"trashedAt": map[string]any{"ne": nil}}, "size": 30, "withExif": true}, Fields: searchPage},
	{Name: "search-smart", Group: "search", Method: "POST", Path: "/search/smart", Auth: AuthA, Status: []int{200},
		Body:   map[string]any{"query": "a lake between mountains", "size": 30, "withExif": true, "filter": filter(map[string]any{"type": map[string]any{"eq": "IMAGE"}})},
		Fields: join(searchPage, prefix("assets.items[].", assetFields))},
	{Name: "search-metadata-ocr", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"filter": filter(map[string]any{"ocr": map[string]any{"matches": "lake"}}), "size": 30, "withExif": true}, Fields: searchPage},
	{Name: "search-random", Group: "search", Method: "POST", Path: "/search/random", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"size": 5, "withExif": true}, Fields: prefix("[].", []string{"id:string", "type:string", "originalFileName:string"})},
	{Name: "search-large-assets", Group: "search", Method: "POST", Path: "/search/large-assets", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"size": 5}, Fields: []string{":array"}},

	// ---- 3: collections, 9: album-link, 10: album-assets ----
	{Name: "album-create", Group: "collections", Method: "POST", Path: "/albums", Auth: AuthA, Status: []int{201},
		Body: map[string]any{"albumName": "Summer", "assetIds": []string{"{asset1}"}}, Fields: albumFields, Save: map[string]string{"album": "id"}},
	{Name: "album-add-assets", Group: "album-assets", Method: "PUT", Path: "/albums/{album}/assets", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"ids": []string{"{asset2}", "{asset1}"}}, Fields: []string{"[].id:string", "[].success:bool", "[].error?:string"}},
	{Name: "album-rename", Group: "album-link", Method: "PATCH", Path: "/albums/{album}", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"albumName": "Summer 2024"}, Fields: albumFields},
	{Name: "album-get", Group: "album-link", Method: "GET", Path: "/albums/{album}", Auth: AuthA, Status: []int{200}, Fields: join(albumFields, []string{"startDate?:string", "endDate?:string"})},
	{Name: "albums-list", Group: "collections", Method: "GET", Path: "/albums", Auth: AuthA, Status: []int{200}, Fields: prefix("[].", albumFields)},
	{Name: "records-album-members", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body:   map[string]any{"filter": filter(map[string]any{"albumIds": map[string]any{"any": []string{"{album}"}}}), "size": 200, "withExif": false, "orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"}},
		Fields: []string{"assets.items[].id:string"}},
	{Name: "shared-link-create", Group: "collections", Method: "POST", Path: "/shared-links", Auth: AuthA, Status: []int{201},
		Body:   map[string]any{"type": "ALBUM", "albumId": "{album}", "description": "For the family", "password": nil, "expiresAt": nil, "allowDownload": true, "allowUpload": false, "showMetadata": true},
		Fields: join(linkFields, []string{"album?:object"}), Save: map[string]string{"link": "id"}},
	{Name: "shared-link-create-assets", Group: "collections", Method: "POST", Path: "/shared-links", Auth: AuthA, Status: []int{201},
		Body:   map[string]any{"type": "INDIVIDUAL", "assetIds": []string{"{asset2}"}, "description": nil, "password": "secret", "expiresAt": "2099-01-01T00:00:00.000Z", "allowDownload": false, "allowUpload": false, "showMetadata": false},
		Fields: join(linkFields, []string{"assets[].id:string"}), Save: map[string]string{"link2": "id"}},
	{Name: "shared-links-list", Group: "collections", Method: "GET", Path: "/shared-links", Auth: AuthA, Status: []int{200}, Fields: prefix("[].", linkFields)},
	{Name: "shared-link-get", Group: "album-link", Method: "GET", Path: "/shared-links/{link}", Auth: AuthA, Status: []int{200}, Fields: join(linkFields, []string{"album?:object"})},
	{Name: "shared-link-revoke", Group: "album-link", Method: "DELETE", Path: "/shared-links/{link2}", Auth: AuthA, Status: []int{200, 204}},

	// ---- 16: stacks (Photo Lab saves an edit next to its original) ----
	{Name: "stack-create", Group: "stacks", Method: "POST", Path: "/stacks", Auth: AuthA, Status: []int{201},
		Body: map[string]any{"assetIds": []string{"{asset2}", "{asset3}"}}, Fields: []string{"id:string", "primaryAssetId:string", "assets[].id:string"}},

	// ---- 6: asset, 7: asset-media, 8: asset-edits ----
	{Name: "asset-get", Group: "asset", Method: "GET", Path: "/assets/{asset1}", Auth: AuthA, Status: []int{200},
		Fields: join(assetFields, exifFields, []string{"people?:array"})},
	{Name: "asset-get-video", Group: "asset", Method: "GET", Path: "/assets/{video}", Auth: AuthA, Status: []int{200}, Fields: []string{"type:string", "duration:string|number|null"}},
	{Name: "assets-favorite", Group: "assets", Method: "PUT", Path: "/assets", Auth: AuthA, Status: []int{204, 200}, Body: map[string]any{"ids": []string{"{asset2}"}, "isFavorite": true}},
	{Name: "assets-archive", Group: "assets", Method: "PUT", Path: "/assets", Auth: AuthA, Status: []int{204, 200}, Body: map[string]any{"ids": []string{"{asset2}"}, "visibility": "archive"}},
	{Name: "assets-unarchive", Group: "assets", Method: "PUT", Path: "/assets", Auth: AuthA, Status: []int{204, 200}, Body: map[string]any{"ids": []string{"{asset2}"}, "visibility": "timeline"}},
	{Name: "thumbnail", Group: "asset-media", Method: "GET", Path: "/assets/{asset1}/thumbnail?size=thumbnail", Auth: AuthA, Status: []int{200}, Media: "image/"},
	{Name: "thumbnail-preview", Group: "asset-media", Method: "GET", Path: "/assets/{asset1}/thumbnail?size=preview", Auth: AuthA, Status: []int{200}, Media: "image/"},
	{Name: "thumbnail-fullsize", Group: "asset-media", Method: "GET", Path: "/assets/{asset1}/thumbnail?size=fullsize", Auth: AuthA, Status: []int{200, 302}, Media: "image/"},
	{Name: "thumbnail-edited", Group: "asset-media", Method: "GET", Path: "/assets/{asset1}/thumbnail?size=thumbnail&edited=true", Auth: AuthA, Status: []int{200}, Media: "image/"},
	{Name: "original", Group: "asset-media", Method: "GET", Path: "/assets/{asset1}/original", Auth: AuthA, Status: []int{200}, Media: "image/"},
	{Name: "original-range", Group: "asset-media", Method: "GET", Path: "/assets/{asset1}/original", Auth: AuthA, Range: "bytes=0-99", Status: []int{206}, Media: "image/"},
	{Name: "video-playback-range", Group: "asset-media", Method: "GET", Path: "/assets/{video}/video/playback", Auth: AuthA, Range: "bytes=0-1023", Status: []int{206}, Media: "video/"},
	{Name: "edits-save", Group: "asset-edits", Method: "PUT", Path: "/assets/{asset1}/edits", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"edits": []any{map[string]any{"action": "rotate", "parameters": map[string]any{"angle": 90}}, map[string]any{"action": "mirror", "parameters": map[string]any{"axis": "horizontal"}}}}},
	{Name: "edits-get", Group: "asset-edits", Method: "GET", Path: "/assets/{asset1}/edits", Auth: AuthA, Status: []int{200}, Fields: []string{"edits:array", "edits[].action:string"}, Transient: true},
	{Name: "edits-remove", Group: "asset-edits", Method: "DELETE", Path: "/assets/{asset1}/edits", Auth: AuthA, Status: []int{204, 200}},

	// ---- 4: people, 11: person, 12: person-media ----
	// No photo here has the same face three times, so Immich makes no person by itself: make one.
	{Name: "person-create", Group: "outside:setup", Method: "POST", Path: "/people", Auth: AuthA, Status: []int{201},
		Body: map[string]any{"name": "Sara"}, Fields: []string{"id:string", "name:string"}, Save: map[string]string{"person": "id"}},
	{Name: "people-list", Group: "people", Method: "GET", Path: "/people?size=100&page=1", Auth: AuthA, Status: []int{200},
		Fields: []string{"people:array", "hasNextPage:bool", "total:number"}},
	{Name: "person-get", Group: "person", Method: "GET", Path: "/people/{person}", Auth: AuthA, Status: []int{200}, Fields: []string{"id:string", "name:string", "isHidden:bool", "birthDate:string|null"}, Optional: true},
	{Name: "person-name", Group: "person", Method: "PUT", Path: "/people/{person}", Auth: AuthA, Status: []int{200}, Body: map[string]any{"name": "Ana"}, Fields: []string{"id:string", "name:string"}, Optional: true},
	{Name: "person-statistics", Group: "person-media", Method: "GET", Path: "/people/{person}/statistics", Auth: AuthA, Status: []int{200}, Fields: []string{"assets:number"}, Optional: true},
	{Name: "person-thumbnail", Group: "person-media", Method: "GET", Path: "/people/{person}/thumbnail", Auth: AuthA, Status: []int{200}, Media: "image/", Optional: true},
	{Name: "search-metadata-person", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"filter": filter(map[string]any{"personIds": map[string]any{"any": []string{"{person}"}}}), "size": 30, "withExif": true}, Fields: searchPage},

	// ---- 3/13: memories (and the On this day widget, capabilities.go) ----
	{Name: "memory-create", Group: "collections", Method: "POST", Path: "/memories", Auth: AuthA, Status: []int{201},
		Body:   map[string]any{"type": "on_this_day", "data": map[string]any{"year": 2024}, "memoryAt": "{today}T00:00:00.000Z", "assetIds": []string{"{asset1}"}},
		Fields: []string{"id:string", "memoryAt:string", "data.year:number", "assets[].id:string"}, Save: map[string]string{"memory": "id"}},
	{Name: "memory-create-2", Group: "collections", Method: "POST", Path: "/memories", Auth: AuthA, Status: []int{201},
		Body: map[string]any{"type": "on_this_day", "data": map[string]any{"year": 2023}, "memoryAt": "{today}T00:00:00.000Z", "assetIds": []string{"{asset3}"}}, Save: map[string]string{"memory2": "id"}},
	{Name: "memories-list", Group: "collections", Method: "GET", Path: "/memories?size=50&page=1", Auth: AuthA, Status: []int{200}, Fields: []string{"[].id:string", "[].memoryAt:string", "[].assets:array"}},
	{Name: "memories-on-this-day", Group: "collections", Method: "GET", Path: "/memories?for={today}&type=on_this_day", Auth: AuthA, Status: []int{200}, Fields: []string{"[].data.year:number", "[].assets[].id:string"}},
	{Name: "memory-get", Group: "memory", Method: "GET", Path: "/memories/{memory}", Auth: AuthA, Status: []int{200}, Fields: []string{"id:string", "assets:array"}},
	{Name: "memory-seen", Group: "memory", Method: "PUT", Path: "/memories/{memory}", Auth: AuthA, Status: []int{200}, Body: map[string]any{"seenAt": "{today}T08:00:00.000Z"}},
	{Name: "memory-delete", Group: "memory", Method: "DELETE", Path: "/memories/{memory2}", Auth: AuthA, Status: []int{204, 200}},

	// ---- 15: download ----
	{Name: "download-info", Group: "download", Method: "POST", Path: "/download/info", Auth: AuthA, Status: []int{201, 200},
		Body: map[string]any{"assetIds": []string{"{asset1}", "{asset2}"}}, Fields: []string{"totalSize:number", "archives[].assetIds:array", "archives[].size:number"}},
	{Name: "download-archive", Group: "download", Method: "POST", Path: "/download/archive", Auth: AuthA, Status: []int{200},
		Body: map[string]any{"assetIds": []string{"{asset1}"}}, Media: "application/"},

	// ---- 5: assets (trash), 14: trash ----
	{Name: "assets-trash", Group: "assets", Method: "DELETE", Path: "/assets", Auth: AuthA, Status: []int{204, 200}, Body: map[string]any{"ids": []string{"{asset3}"}, "force": false}},
	{Name: "asset-get-trashed", Group: "asset", Method: "GET", Path: "/assets/{asset3}", Auth: AuthA, Status: []int{200}, Fields: []string{"isTrashed:bool"}, Transient: true},
	{Name: "trash-restore", Group: "trash", Method: "POST", Path: "/trash/restore/assets", Auth: AuthA, Status: []int{200, 204}, Body: map[string]any{"ids": []string{"{asset3}"}}},

	// ---- permissions: one person can't reach another's library ----
	{Name: "deny-asset-other-person", Group: "outside:permissions", Method: "GET", Path: "/assets/{asset1}", Auth: AuthB, Status: []int{400, 403, 404}},
	{Name: "deny-original-other-person", Group: "outside:permissions", Method: "GET", Path: "/assets/{asset1}/original", Auth: AuthB, Status: []int{400, 403, 404}},
	{Name: "deny-thumbnail-other-person", Group: "outside:permissions", Method: "GET", Path: "/assets/{asset1}/thumbnail?size=preview", Auth: AuthB, Status: []int{400, 403, 404}},
	{Name: "deny-album-other-person", Group: "outside:permissions", Method: "GET", Path: "/albums/{album}", Auth: AuthB, Status: []int{400, 403, 404}},
	{Name: "deny-edit-other-person", Group: "outside:permissions", Method: "PUT", Path: "/assets", Auth: AuthB, Status: []int{400, 403, 404}, Body: map[string]any{"ids": []string{"{asset1}"}, "isFavorite": false}},
	{Name: "deny-no-key", Group: "outside:permissions", Method: "GET", Path: "/users/me", Auth: AuthNone, Status: []int{401}},
	{Name: "b-sees-only-own", Group: "search", Method: "POST", Path: "/search/metadata", Auth: AuthB, Status: []int{200},
		Body: map[string]any{"filter": filter(nil), "size": 50, "withExif": false}, Fields: []string{"assets.items[].id:string"}, Excludes: []string{"asset1", "asset2", "asset3", "video"}},
}
