package server

import (
	"net/http"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/go-chi/chi/v5"
)

// GET /api/v1/photos/albums/{id}/activity
func (s *Server) handleLibAlbumActivity(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	items, err := nl.AlbumActivity(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

// POST /api/v1/photos/albums/{id}/activity {"kind": "comment"|"like", "asset_id"?: "...", "body"?: "..."}
func (s *Server) handleLibAddAlbumActivity(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	var in struct {
		Kind    string `json:"kind"`
		AssetID string `json:"asset_id"`
		Body    string `json:"body"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid request")
		return
	}
	if in.AssetID != "" && !assetIDRe.MatchString(in.AssetID) {
		writeErr(w, 400, "invalid asset_id")
		return
	}
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	item, err := nl.AddAlbumActivity(r.Context(), id, strings.ToLower(in.AssetID), in.Kind, in.Body)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 201, item)
}

// DELETE /api/v1/photos/albums/{id}/activity/{activity_id}
func (s *Server) handleLibDeleteAlbumActivity(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	aid := chi.URLParam(r, "activity_id")
	if !assetIDRe.MatchString(aid) {
		writeErr(w, 404, "not found")
		return
	}
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	if err := nl.DeleteAlbumActivity(r.Context(), id, strings.ToLower(aid)); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// POST /api/v1/photos/creations/collage {"ids": [...]}
func (s *Server) handleLibCreateCollage(w http.ResponseWriter, r *http.Request) {
	ids := idList(w, r, nil)
	if ids == nil {
		return
	}
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	asset, err := nl.CreateCollage(r.Context(), ids)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 201, asset)
}

// POST /api/v1/photos/creations/animation {"ids": [...], "delay_ms"?: 700}
func (s *Server) handleLibCreateAnimation(w http.ResponseWriter, r *http.Request) {
	var extra struct {
		DelayMS int `json:"delay_ms"`
	}
	ids := idList(w, r, &extra)
	if ids == nil {
		return
	}
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	asset, err := nl.CreateAnimation(r.Context(), ids, extra.DelayMS)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 201, asset)
}

func (s *Server) handleLibUpdateAlbumNative(w http.ResponseWriter, r *http.Request, id string, p native.AlbumPatch) {
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	a, err := nl.UpdateAlbum(r.Context(), id, p)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, a)
}
