package server

import (
	"net/http"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
)

// Household partner sharing (Pocket library):
//
//	GET    /api/v1/photos/partners                        list who you share with & who shares with you
//	PUT    /api/v1/photos/partners {"email"}              start sharing your library with email
//	PATCH  /api/v1/photos/partners {"email","show_in_timeline"}  toggle partner's photos in your timeline
//	DELETE /api/v1/photos/partners?email=...&direction=out|in    stop sharing or remove a partner

func (s *Server) nativeLib(w http.ResponseWriter, r *http.Request) *native.Lib {
	l := s.lib(w, r)
	if l == nil {
		return nil
	}
	nl, ok := l.(*native.Lib)
	if !ok {
		s.libFail(w, r, library.Errorf(library.ErrNotSupported, "this feature is only in the Pocket library"))
		return nil
	}
	return nl
}

func (s *Server) handleLibPartners(w http.ResponseWriter, r *http.Request) {
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	out, err := nl.Partners(r.Context())
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLibAddPartner(w http.ResponseWriter, r *http.Request) {
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	var in struct {
		Email string `json:"email"`
	}
	if err := decode(r, &in); err != nil || strings.TrimSpace(in.Email) == "" {
		writeErr(w, 400, "choose a person by email")
		return
	}
	p, err := nl.AddPartner(r.Context(), in.Email)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, p)
}

func (s *Server) handleLibPatchPartner(w http.ResponseWriter, r *http.Request) {
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	var in struct {
		Email          string `json:"email"`
		ShowInTimeline bool   `json:"show_in_timeline"`
	}
	if err := decode(r, &in); err != nil || strings.TrimSpace(in.Email) == "" {
		writeErr(w, 400, "invalid request")
		return
	}
	if err := nl.SetPartnerTimeline(r.Context(), in.Email, in.ShowInTimeline); err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleLibRemovePartner(w http.ResponseWriter, r *http.Request) {
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		writeErr(w, 400, "email is required")
		return
	}
	dir := r.URL.Query().Get("direction")
	if dir != "in" {
		dir = "out"
	}
	if err := nl.RemovePartner(r.Context(), email, dir); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(204)
}
