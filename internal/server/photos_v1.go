package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/go-chi/chi/v5"
)

// Pocket's library contract (sdk/photos.go, docs/library.md): the routes under
// /api/v1/photos the UI, Photo Lab and every linked app use, in Pocket's own
// shapes whichever driver holds the library.

func (s *Server) photosRoutes(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(s.withVault)
		r.Get("/photos/features", s.handleLibFeatures)
		r.Get("/photos/timeline", s.handleLibTimeline)
		r.Post("/photos/search", s.handleLibSearch)
		r.Get("/photos/stats", s.handleLibStats)
		r.Get("/photos/map", s.handleLibMap)
		r.Get("/photos/memories", s.handleLibMemories)
		r.Post("/photos/download", s.handleLibDownload)
		r.Post("/photos/stacks", s.handleLibStack)
		r.Get("/photos/stacks/{id}", s.handleLibGetStack)
		r.Delete("/photos/stacks/{id}", s.handleLibUnstack)
		r.Get("/photos/share-people", s.handleSharePeople)
		r.Get("/photos/partners", s.handleLibPartners)
		r.Put("/photos/partners", s.handleLibAddPartner)
		r.Patch("/photos/partners", s.handleLibPatchPartner)
		r.Delete("/photos/partners", s.handleLibRemovePartner)
		r.Get("/photos/locked/status", s.handleVaultStatus)
		r.Post("/photos/locked/pin", s.handleVaultSetPIN)
		r.Post("/photos/locked/unlock", s.handleVaultUnlock)
		r.Post("/photos/locked/lock", s.handleVaultLock)

		r.Post("/photos/assets", s.handleLibUpload)
		r.Patch("/photos/assets", s.handleLibPatchMany)
		r.Post("/photos/assets/trash", s.handleLibTrash)
		r.Post("/photos/assets/restore", s.handleLibRestore)
		r.Post("/photos/assets/lock", s.handleLibLockAssets)
		r.Post("/photos/assets/unlock", s.handleLibUnlockAssets)
		r.Post("/photos/assets/check", s.handleLibCheck)
		r.Post("/photos/uploads", s.handleUploadStart) // resumable uploads (uploads.go)
		r.Get("/photos/uploads/{id}", s.handleUploadStatus)
		r.Put("/photos/uploads/{id}/{n}", s.handleUploadChunk)
		r.Get("/photos/assets/{id}", s.handleLibAsset)
		r.Patch("/photos/assets/{id}", s.handleLibPatch)
		r.Get("/photos/assets/{id}/thumbnail", s.handleLibMedia)
		r.Get("/photos/assets/{id}/original", s.handleLibMedia)
		r.Get("/photos/assets/{id}/video", s.handleLibMedia)
		r.Get("/photos/assets/{id}/video/state", s.handleLibVideoState)
		r.Get("/photos/assets/{id}/edits", s.handleLibEdits)
		r.Put("/photos/assets/{id}/edits", s.handleLibSetEdits)
		r.Delete("/photos/assets/{id}/edits", s.handleLibClearEdits)

		r.Get("/photos/albums", s.handleLibAlbums)
		r.Post("/photos/albums", s.handleLibCreateAlbum)
		r.Get("/photos/albums/{id}", s.handleLibAlbum)
		r.Patch("/photos/albums/{id}", s.handleLibRenameAlbum)
		r.Delete("/photos/albums/{id}", s.handleLibDeleteAlbum)
		r.Post("/photos/albums/{id}/assets", s.handleLibAlbumAdd)
		r.Delete("/photos/albums/{id}/assets", s.handleLibAlbumRemove)
		r.Put("/photos/albums/{id}/members", s.handleLibShareAlbum)
		r.Delete("/photos/albums/{id}/members", s.handleLibUnshareAlbum)
		r.Get("/photos/albums/{id}/activity", s.handleLibAlbumActivity)
		r.Post("/photos/albums/{id}/activity", s.handleLibAddAlbumActivity)
		r.Delete("/photos/albums/{id}/activity/{activity_id}", s.handleLibDeleteAlbumActivity)
		r.Post("/photos/creations/collage", s.handleLibCreateCollage)
		r.Post("/photos/creations/animation", s.handleLibCreateAnimation)

		r.Get("/photos/people", s.handleLibPeople)
		r.Get("/photos/people/{id}", s.handleLibPerson)
		r.Patch("/photos/people/{id}", s.handleLibRenamePerson)
		r.Post("/photos/people/{id}/merge", s.handleLibMergePeople)
		r.Get("/photos/people/{id}/thumbnail", s.handleLibPersonThumb)
		r.Post("/photos/people", s.handleLibCreatePerson)
		r.Get("/photos/assets/{id}/faces", s.handleLibAssetFaces)
		r.Post("/photos/assets/{id}/faces", s.handleLibAddFace)
		r.Patch("/photos/faces/{id}", s.handleLibSetFace)
		r.Delete("/photos/faces/{id}", s.handleLibRemoveFace)
		r.Get("/photos/duplicates", s.handleLibDuplicates)
		r.Post("/photos/duplicates/{id}/resolve", s.handleLibResolveDuplicates)

		r.Get("/photos/shared-links", s.handleLibLinks)
		r.Post("/photos/shared-links", s.handleLibCreateLink)
		r.Delete("/photos/shared-links/{id}", s.handleLibDeleteLink)
	})
}

// idOf is the {id} of the route when it is an ID (else it answers 404 and returns "").
func idOf(w http.ResponseWriter, r *http.Request) string {
	id := chi.URLParam(r, "id")
	if !assetIDRe.MatchString(id) {
		writeErr(w, 404, "not found")
		return ""
	}
	return strings.ToLower(id)
}

// idList reads {"ids":[…]} (and more fields into extra), every ID checked.
func idList(w http.ResponseWriter, r *http.Request, extra any) []string {
	var raw json.RawMessage
	if err := decode(r, &raw); err != nil {
		writeErr(w, 400, "invalid request")
		return nil
	}
	var in struct {
		IDs []string `json:"ids"`
	}
	if json.Unmarshal(raw, &in) != nil || len(in.IDs) == 0 || len(in.IDs) > 10000 {
		writeErr(w, 400, "choose at least one photo")
		return nil
	}
	for i, id := range in.IDs {
		if !assetIDRe.MatchString(id) {
			writeErr(w, 400, "not a photo id: "+id)
			return nil
		}
		in.IDs[i] = strings.ToLower(id)
	}
	if extra != nil && json.Unmarshal(raw, extra) != nil {
		writeErr(w, 400, "invalid request")
		return nil
	}
	return in.IDs
}

func boolParam(v string) *bool {
	switch strings.ToLower(v) {
	case "1", "true", "yes":
		t := true
		return &t
	case "0", "false", "no":
		f := false
		return &f
	}
	return nil
}

func (s *Server) handleLibFeatures(w http.ResponseWriter, r *http.Request) {
	l, err := s.library(r.Context(), userFrom(r.Context()))
	if err != nil {
		// no library yet: say which driver, and that nothing answers
		f := library.Features{Contract: core.PhotosContract, Driver: s.driver(), Features: map[string]library.Feature{}}
		for _, name := range []string{core.PhotoFeatureSmartSearch, core.PhotoFeatureFaces, core.PhotoFeatureOCR, core.PhotoFeatureMemories, core.PhotoFeatureMap,
			core.PhotoFeatureSharedLinks, core.PhotoFeatureViewerEdits, core.PhotoFeatureStacks, core.PhotoFeaturePhoneBackup, core.PhotoFeatureTrash} {
			f.Features[name] = library.Feature{Status: core.PhotoFeatureUnavailable, Reason: err.Error()}
		}
		writeJSON(w, 200, f)
		return
	}
	f, err := l.Features(r.Context())
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, f)
}

func (s *Server) handleLibTimeline(w http.ResponseWriter, r *http.Request) {
	l := s.lib(w, r)
	if l == nil {
		return
	}
	q := r.URL.Query()
	in := library.Query{
		Kind:         q.Get("kind"),
		Favorite:     boolParam(q.Get("favorite")),
		Archived:     boolParam(q.Get("archived")),
		Trashed:      boolParam(q.Get("trashed")) != nil && *boolParam(q.Get("trashed")),
		Locked:       boolParam(q.Get("locked")) != nil && *boolParam(q.Get("locked")),
		PartnerEmail: strings.TrimSpace(q.Get("partner_email")),
	}
	if id := q.Get("album_id"); assetIDRe.MatchString(id) {
		in.AlbumID = id
	}
	if id := q.Get("person_id"); assetIDRe.MatchString(id) {
		in.PersonID = id
	}
	out, err := l.Timeline(r.Context(), in)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLibSearch(w http.ResponseWriter, r *http.Request) {
	var q library.Query
	if err := decode(r, &q); err != nil {
		writeErr(w, 400, "invalid search")
		return
	}
	for _, id := range append([]string{q.AlbumID, q.PersonID}, q.PersonIDs...) {
		if id != "" && !assetIDRe.MatchString(id) {
			writeErr(w, 400, "not an id: "+id)
			return
		}
	}
	switch q.Match {
	case "", "smart", "metadata", "filename", "ocr":
	default:
		writeErr(w, 400, "match is smart, metadata, filename or ocr")
		return
	}
	switch q.Order {
	case "", "asc", "desc":
	case "random":
		if q.Cursor != "" {
			writeErr(w, 400, "a random pick has no next page")
			return
		}
	default:
		writeErr(w, 400, "order is desc, asc or random")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	page, err := l.Search(r.Context(), q)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, page)
}

func (s *Server) handleLibStats(w http.ResponseWriter, r *http.Request) {
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.Stats(r.Context())
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibMap(w http.ResponseWriter, r *http.Request) {
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.Map(r.Context())
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibMemories(w http.ResponseWriter, r *http.Request) {
	on := r.URL.Query().Get("on")
	if on != "" {
		if _, err := time.Parse("2006-01-02", on); err != nil {
			writeErr(w, 400, "on is a date: 2026-12-06")
			return
		}
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.Memories(r.Context(), on)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibDownload(w http.ResponseWriter, r *http.Request) {
	ids := idList(w, r, nil)
	if ids == nil {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	m, err := l.Download(r.Context(), ids)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	defer m.Body.Close()
	m.Header.Set("Content-Disposition", `attachment; filename="Pocket Photos.zip"`)
	relayMedia(w, r, m)
}

func (s *Server) handleLibStack(w http.ResponseWriter, r *http.Request) {
	ids := idList(w, r, nil)
	if ids == nil {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.Stack(r.Context(), ids)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 201, v)
}

// handleLibUpload takes a new original: a multipart form with the text fields
// "taken" and "modified" (RFC 3339; the date of a file without its own) and
// then the file in "file". The file streams through; it isn't kept here.
func (s *Server) handleLibUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, (20<<30)+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, 400, "send the file as multipart/form-data")
		return
	}
	var up library.Upload
	for {
		part, err := mr.NextPart()
		if err != nil {
			writeErr(w, 400, "the form has no file")
			return
		}
		name := part.FormName()
		if name == "file" || name == "assetData" {
			up.Name = filepath.Base(part.FileName())
			up.Body = part
			break
		}
		v, _ := io.ReadAll(io.LimitReader(part, 256))
		t, terr := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(v)))
		switch name {
		case "taken", "fileCreatedAt":
			if terr == nil {
				up.Taken = t
			}
		case "modified", "fileModifiedAt":
			if terr == nil {
				up.Modified = t
			}
		}
	}
	if !mediaName(up.Name, mime.TypeByExtension(strings.ToLower(filepath.Ext(up.Name)))) {
		writeErr(w, 415, "only photos and videos can be added")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.Upload(r.Context(), up)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	status := 201
	if v.Duplicate {
		status = 200
	}
	writeJSON(w, status, v)
}

// mediaName says whether a file looks like a photo or a video by its type or name.
func mediaName(name, contentType string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return strings.HasPrefix(contentType, "image/") || strings.HasPrefix(contentType, "video/") ||
		strings.Contains("|.heic|.heif|.dng|.cr2|.cr3|.nef|.arw|.raf|.rw2|.orf|.srw|.pef|.avif|.jxl|.mov|.mp4|.m4v|.3gp|.mkv|.webm|.mts|.m2ts|", "|"+ext+"|")
}

func (s *Server) handleLibPatchMany(w http.ResponseWriter, r *http.Request) {
	var p library.Patch
	ids := idList(w, r, &p)
	if ids == nil {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	if err := l.UpdateAssets(r.Context(), ids, p); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) handleLibTrash(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Force bool `json:"force"`
	}
	ids := idList(w, r, &in)
	if ids == nil {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	if err := l.Trash(r.Context(), ids, in.Force); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) handleLibRestore(w http.ResponseWriter, r *http.Request) {
	ids := idList(w, r, nil)
	if ids == nil {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	if err := l.Restore(r.Context(), ids); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// POST /api/v1/photos/assets/check {checksums: [sha1 hex]} → {have: {sha1: id}}:
// which files the library already has, so the phone app sends only new ones.
func (s *Server) handleLibCheck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Checksums []string `json:"checksums"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	if len(in.Checksums) > 5000 {
		writeErr(w, 400, "at most 5000 checksums at a time")
		return
	}
	sums := make([]string, 0, len(in.Checksums))
	for _, c := range in.Checksums {
		c = strings.ToLower(strings.TrimSpace(c))
		if len(c) != 40 || strings.Trim(c, "0123456789abcdef") != "" {
			writeErr(w, 400, "a checksum is 40 hex digits (SHA-1)")
			return
		}
		sums = append(sums, c)
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	ck, ok := l.(library.Checker)
	if !ok {
		writeErr(w, 501, "this library can't check before an upload")
		return
	}
	have, err := ck.Have(r.Context(), sums)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"have": have})
}

func (s *Server) handleLibAsset(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	a, err := l.Asset(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, a)
}

func (s *Server) handleLibPatch(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	var p library.Patch
	if err := decode(r, &p); err != nil {
		writeErr(w, 400, "invalid change")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	a, err := l.UpdateAsset(r.Context(), id, p)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, a)
}

// handleLibVideoState says whether a video plays in a browser yet: "ready",
// "preparing" (its playable copy is being made; asking puts it first) or
// "failed" with the reason. A player asks when the video didn't play. An
// Immich library makes its copies itself and is always "ready" here.
func (s *Server) handleLibVideoState(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	vs, ok := l.(library.VideoStater)
	if !ok {
		writeJSON(w, 200, library.VideoState{State: "ready"})
		return
	}
	st, err := vs.VideoState(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, st)
}

// handleLibMedia is a photo's picture (?size=thumbnail|preview|fullsize, &edited=false for the
// unedited one), its original or its video; byte ranges pass through.
func (s *Server) handleLibMedia(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	kind := library.MediaKind(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
	if kind == "thumbnail" {
		switch size := r.URL.Query().Get("size"); size {
		case "", core.PhotoThumbnail:
			kind = library.MediaThumbnail
		case core.PhotoPreview, core.PhotoFullsize:
			kind = library.MediaKind(size)
		default:
			writeErr(w, 400, "size is thumbnail, preview or fullsize")
			return
		}
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	s.serveMedia(w, r, l, id, kind)
}

func (s *Server) serveMedia(w http.ResponseWriter, r *http.Request, l library.Library, id string, kind library.MediaKind) {
	o := library.MediaOptions{Edited: r.URL.Query().Get("edited") != "false", Headers: http.Header{}}
	for _, k := range []string{"Range", "If-Range", "Accept", "If-None-Match", "If-Modified-Since"} {
		if v := r.Header.Get(k); v != "" {
			o.Headers.Set(k, v)
		}
	}
	m, err := l.Media(r.Context(), id, kind, o)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	defer m.Body.Close()
	relayMedia(w, r, m)
}

// relayMedia sends a file from the library: never as a page that could run anything.
//
// The browser may keep it (private: never a shared cache) but must ask again
// before each use (no-cache): the answer is a 304 with no body when its copy is
// still the file, given only after the library said this person may see the
// photo. So a picture already seen isn't downloaded again, and one taken away
// (an album left, a photo deleted) isn't shown from the cache either, which
// "immutable" for a year would do.
func relayMedia(w http.ResponseWriter, r *http.Request, m *library.Media) {
	h := w.Header()
	for k, v := range m.Header {
		h[k] = v
	}
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", mediaCache)
	if m.Content != nil { // a local file: ranges, If-Range, If-None-Match and HEAD answered here
		if h.Get("ETag") == "" {
			if tag := fileTag(m); tag != "" {
				h.Set("ETag", tag)
			}
		}
		http.ServeContent(w, r, "", m.ModTime, m.Content)
		return
	}
	w.WriteHeader(m.Status)
	_, _ = io.Copy(w, m.Body)
}

// mediaCache is how browsers may keep a photo's pictures and files.
const mediaCache = "private, no-cache"

// fileTag is a strong ETag of a local file: when it was written and its size.
// The library's pictures are written whole and then renamed into place, so a
// new picture (an edit, a rotation) always has a new time.
func fileTag(m *library.Media) string {
	if m.ModTime.IsZero() {
		return ""
	}
	size, err := m.Content.Seek(0, io.SeekEnd)
	if err != nil {
		return ""
	}
	if _, err := m.Content.Seek(0, io.SeekStart); err != nil {
		return ""
	}
	return `"` + strconv.FormatInt(m.ModTime.UnixNano(), 36) + "-" + strconv.FormatInt(size, 36) + `"`
}

func (s *Server) handleLibEdits(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.Edits(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	out := map[string]any{"edits": v}
	// the original's size: crops are measured on it, while the photo's own size is the edited one
	if o, ok := l.(interface {
		OriginalSize(ctx context.Context, id string) (int, int, error)
	}); ok {
		if w, h, err := o.OriginalSize(r.Context(), id); err == nil && w > 0 && h > 0 {
			out["width"], out["height"] = w, h
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLibSetEdits(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	var in struct {
		Edits []library.Edit `json:"edits"`
	}
	if err := decode(r, &in); err != nil || len(in.Edits) == 0 || len(in.Edits) > 20 {
		writeErr(w, 400, "send the edits: crop, rotate, mirror")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	if err := l.SetEdits(r.Context(), id, in.Edits); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) handleLibClearEdits(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	if err := l.ClearEdits(r.Context(), id); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) handleLibAlbums(w http.ResponseWriter, r *http.Request) {
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.Albums(r.Context())
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibCreateAlbum(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string   `json:"name"`
		IDs  []string `json:"ids"`
	}
	if err := decode(r, &in); err != nil || strings.TrimSpace(in.Name) == "" || len(in.Name) > 200 {
		writeErr(w, 400, "give the album a name")
		return
	}
	for _, id := range in.IDs {
		if !assetIDRe.MatchString(id) {
			writeErr(w, 400, "not a photo id: "+id)
			return
		}
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	a, err := l.CreateAlbum(r.Context(), strings.TrimSpace(in.Name), in.IDs)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 201, a)
}

func (s *Server) handleLibAlbum(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	a, err := l.Album(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, a)
}

func (s *Server) handleLibRenameAlbum(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	var in native.AlbumPatch
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid album change")
		return
	}
	if in.Description != nil || in.CoverID != nil {
		s.handleLibUpdateAlbumNative(w, r, id, in)
		return
	}
	if in.Name == nil || strings.TrimSpace(*in.Name) == "" || len(*in.Name) > 200 {
		writeErr(w, 400, "give the album a name")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	a, err := l.RenameAlbum(r.Context(), id, strings.TrimSpace(*in.Name))
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, a)
}

func (s *Server) handleLibDeleteAlbum(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	if err := l.DeleteAlbum(r.Context(), id); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) albumChange(w http.ResponseWriter, r *http.Request, add bool) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	ids := idList(w, r, nil)
	if ids == nil {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	var v *library.AlbumChange
	var err error
	if add {
		v, err = l.AddToAlbum(r.Context(), id, ids)
	} else {
		v, err = l.RemoveFromAlbum(r.Context(), id, ids)
	}
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibAlbumAdd(w http.ResponseWriter, r *http.Request) { s.albumChange(w, r, true) }
func (s *Server) handleLibAlbumRemove(w http.ResponseWriter, r *http.Request) {
	s.albumChange(w, r, false)
}

func (s *Server) handleLibPeople(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	size, _ := strconv.Atoi(q.Get("size"))
	hidden := boolParam(q.Get("hidden"))
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.People(r.Context(), library.PeopleQuery{Page: page, Size: size, Hidden: hidden != nil && *hidden})
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibPerson(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.Person(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibRenamePerson(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	// {"name"}, {"hidden"}, {"birth_date"} or more at once
	var in library.PersonPatch
	if err := decode(r, &in); err != nil || (in.Name != nil && len(*in.Name) > 200) || (in.BirthDate != nil && *in.BirthDate != "" && !dateRe.MatchString(*in.BirthDate)) ||
		(in.CoverAssetID != nil && !assetIDRe.MatchString(*in.CoverAssetID)) {
		writeErr(w, 400, "invalid person")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	var v *library.Person
	var err error
	if in.Hidden == nil && in.BirthDate == nil && in.CoverAssetID == nil && in.Name != nil {
		v, err = l.RenamePerson(r.Context(), id, strings.TrimSpace(*in.Name))
	} else if pe, ok := l.(library.PeopleEditor); ok {
		v, err = pe.UpdatePerson(r.Context(), id, in)
	} else {
		err = library.ErrNotSupported
	}
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

var dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// handleLibMergePeople: {"ids": [...]} are the same person as {id}: their faces go to {id}.
func (s *Server) handleLibMergePeople(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	var in struct {
		IDs []string `json:"ids"`
	}
	if err := decode(r, &in); err != nil || len(in.IDs) == 0 || len(in.IDs) > 200 {
		writeErr(w, 400, "ids: the people to merge into this one")
		return
	}
	for _, x := range in.IDs {
		if !assetIDRe.MatchString(x) {
			writeErr(w, 400, "invalid id")
			return
		}
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	pe, ok := l.(library.PeopleEditor)
	if !ok {
		s.libFail(w, r, library.ErrNotSupported)
		return
	}
	v, err := pe.MergePeople(r.Context(), id, in.IDs)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibPersonThumb(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	m, err := l.PersonThumbnail(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	defer m.Body.Close()
	relayMedia(w, r, m)
}

func (s *Server) handleLibLinks(w http.ResponseWriter, r *http.Request) {
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.SharedLinks(r.Context())
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibCreateLink(w http.ResponseWriter, r *http.Request) {
	var in library.SharedLinkInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid link")
		return
	}
	if in.AlbumID != "" && !assetIDRe.MatchString(in.AlbumID) {
		writeErr(w, 400, "not an album id")
		return
	}
	for _, id := range in.IDs {
		if !assetIDRe.MatchString(id) {
			writeErr(w, 400, "not a photo id: "+id)
			return
		}
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.CreateSharedLink(r.Context(), in)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 201, v)
}

func (s *Server) handleLibDeleteLink(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	if err := l.DeleteSharedLink(r.Context(), id); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

var _ = errors.New

func (s *Server) handleLibGetStack(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.GetStack(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibUnstack(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	if err := l.Unstack(r.Context(), id); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// handleSharePeople lists the other people of this Pocket Photos an album can be shared with.
func (s *Server) handleSharePeople(w http.ResponseWriter, r *http.Request) {
	me := userFrom(r.Context())
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		s.fail(w, err, "list people")
		return
	}
	out := []library.Member{}
	for _, u := range users {
		if u.ID == me.ID || u.Email == "" {
			continue
		}
		out = append(out, library.Member{Email: u.Email, Name: u.Name})
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLibShareAlbum(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	var in library.MemberInput
	if err := decode(r, &in); err != nil || !strings.Contains(in.Email, "@") {
		writeErr(w, 400, "say who to share it with (email) and how (role: editor or viewer)")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	v, err := l.ShareAlbum(r.Context(), id, in)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLibUnshareAlbum(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if !strings.Contains(email, "@") {
		writeErr(w, 400, "say who to take off the album (email)")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	if err := l.UnshareAlbum(r.Context(), id, email); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}
