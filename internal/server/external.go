package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/go-chi/chi/v5"
)

// Read-in-place external libraries (Pocket library):
//
//	GET    /api/v1/library/external              list external folders (admins see all; members see theirs)
//	POST   /api/v1/library/external              {name, path, owner_email?} (admin)
//	POST   /api/v1/library/external/{id}/scan    scan folder (background; ?wait=1 blocks)
//	DELETE /api/v1/library/external/{id}         remove from catalog (files on disk untouched; admin)

func (s *Server) handleExternalList(w http.ResponseWriter, r *http.Request) {
	if s.driver() != library.DriverNative || s.native == nil {
		writeJSON(w, 200, map[string]any{"driver": s.driver(), "items": []any{}})
		return
	}
	u := userFrom(r.Context())
	ownerID := u.ID
	if u.Role == "admin" {
		ownerID = 0
	}
	items, err := s.native.ExternalLibs(r.Context(), ownerID)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"driver": s.driver(), "items": items})
}

func (s *Server) handleExternalAdd(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	if u == nil || u.Role != "admin" {
		writeErr(w, http.StatusForbidden, "only an admin can add an external library")
		return
	}
	if s.driver() != library.DriverNative || s.native == nil {
		writeErr(w, http.StatusConflict, "external libraries work with the Pocket library")
		return
	}
	var in struct {
		Name       string `json:"name"`
		Path       string `json:"path"`
		OwnerEmail string `json:"owner_email"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid request")
		return
	}
	ownerID := u.ID
	if em := strings.TrimSpace(in.OwnerEmail); em != "" {
		ou, err := s.store.GetUserByEmail(r.Context(), em)
		if err != nil {
			writeErr(w, 400, "nobody with that email uses Pocket Photos here")
			return
		}
		ownerID = ou.ID
	}
	ext, err := s.native.AddExternalLib(r.Context(), ownerID, in.Name, in.Path, s.cfg.DataDir)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	if r.URL.Query().Get("scan") != "0" {
		go func(id int64) {
			if _, err := s.native.ScanExternal(context.Background(), id); err != nil {
				s.log.Warn("external library scan", "id", id, "error", err)
			}
		}(ext.ID)
	}
	writeJSON(w, 201, ext)
}

func (s *Server) handleExternalScan(w http.ResponseWriter, r *http.Request) {
	if s.driver() != library.DriverNative || s.native == nil {
		writeErr(w, http.StatusConflict, "external libraries work with the Pocket library")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 404, "not found")
		return
	}
	ext, err := s.native.ExternalLibByID(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	u := userFrom(r.Context())
	if u.Role != "admin" && ext.OwnerID != u.ID {
		writeErr(w, 404, "not found")
		return
	}
	if r.URL.Query().Get("wait") == "1" {
		res, err := s.native.ScanExternal(r.Context(), id)
		if err != nil {
			s.libFail(w, r, err)
			return
		}
		writeJSON(w, 200, res)
		return
	}
	go func() {
		if _, err := s.native.ScanExternal(context.Background(), id); err != nil {
			s.log.Warn("external library scan", "id", id, "error", err)
		}
	}()
	writeJSON(w, 202, map[string]bool{"started": true})
}

func (s *Server) handleExternalDelete(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	if u == nil || u.Role != "admin" {
		writeErr(w, http.StatusForbidden, "only an admin can remove an external library")
		return
	}
	if s.driver() != library.DriverNative || s.native == nil {
		writeErr(w, http.StatusConflict, "external libraries work with the Pocket library")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 404, "not found")
		return
	}
	if err := s.native.RemoveExternalLib(r.Context(), id); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}
