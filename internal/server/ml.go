package server

// The ML add-on in Settings → Your photo library (docs/ml.md): whether it
// answers, which features are switched on (each by itself), how far each is
// through the library, and "Scan again" for what failed.

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mlclient"
)

// kvMLSwitches keeps the features the admin switched on (JSON; unset: all on).
const kvMLSwitches = "ml:switches"

// mlSwitches are the features switched on now.
func (s *Server) mlSwitches() native.MLSwitches {
	v := s.store.KV(context.Background(), kvMLSwitches)
	sw := native.MLSwitches{SmartSearch: true, Faces: true, OCR: true, Duplicates: true}
	if v != "" {
		// what isn't saved keeps its default (duplicates, on, for settings saved before them)
		_ = json.Unmarshal([]byte(v), &sw)
	}
	return sw.Normalized()
}

// connectML gives the Pocket library the add-on, when ML_URL (or the ml profile) says where it is.
func (s *Server) connectML(svc *native.Service) {
	if s.cfg.MLURL == "" {
		svc.SetML(nil, nil)
		return
	}
	svc.SetML(mlclient.New(s.cfg.MLURL, s.cfg.MLToken), s.mlSwitches)
	s.log.Info("ML add-on", "url", s.cfg.MLURL)
}

type mlStatus struct {
	Driver     string                           `json:"driver"`
	Configured bool                             `json:"configured"`
	Answering  bool                             `json:"answering"`
	Error      string                           `json:"error,omitempty"`
	URL        string                           `json:"url,omitempty"` // admins only
	Version    string                           `json:"version,omitempty"`
	Switches   native.MLSwitches                `json:"switches"`
	Defaults   native.MLSwitches                `json:"defaults"`
	AddOn      map[string]mlclient.FeatureState `json:"addon,omitempty"`    // what the add-on has loaded
	Features   map[string]library.Feature       `json:"features,omitempty"` // as the UI shows them
	Progress   *native.MLProgress               `json:"progress,omitempty"`
}

func (s *Server) mlStatus(r *http.Request) mlStatus {
	out := mlStatus{Driver: s.driver(), Switches: s.mlSwitches(), Defaults: native.MLSwitches{}.Normalized()}
	svc := s.native
	if s.driver() != library.DriverNative || svc == nil {
		return out
	}
	out.Configured = svc.MLConfigured()
	if u := userFrom(r.Context()); u != nil && u.Role == "admin" {
		out.URL = s.cfg.MLURL
	}
	if out.Configured {
		h, err := svc.MLHealth(r.Context(), true)
		out.Answering = h != nil
		if h != nil {
			out.Version, out.AddOn = h.Version, h.Features
		} else if err != nil {
			out.Error = err.Error()
		}
	}
	if l, err := s.library(r.Context(), userFrom(r.Context())); err == nil {
		if f, err := l.Features(r.Context()); err == nil {
			out.Features = map[string]library.Feature{}
			for _, k := range []string{"smart_search", "faces", "ocr"} {
				out.Features[k] = f.Features[k]
			}
		}
	}
	if u := userFrom(r.Context()); u != nil && u.Role == "admin" {
		// counts over everyone's photos: for admins only
		if p, err := svc.MLProgress(r.Context()); err == nil {
			out.Progress = &p
		}
	}
	return out
}

// GET /api/v1/library/ml
func (s *Server) handleMLStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.mlStatus(r))
}

// PUT /api/v1/library/ml {"smart_search": true, "faces": false, "ocr": true} (admins)
func (s *Server) handleMLSwitches(w http.ResponseWriter, r *http.Request) {
	if u := userFrom(r.Context()); u == nil || u.Role != "admin" {
		writeErr(w, http.StatusForbidden, "only an admin can switch the ML add-on's features")
		return
	}
	var in struct {
		SmartSearch    *bool    `json:"smart_search"`
		Faces          *bool    `json:"faces"`
		OCR            *bool    `json:"ocr"`
		Duplicates     *bool    `json:"duplicates"`
		SearchLanguage *string  `json:"search_language"`
		SearchCutoff   *float64 `json:"search_cutoff"`
		FaceModel      *string  `json:"face_model"`
		FaceMatch      *float64 `json:"face_match"`
		FaceMinGroup   *int     `json:"face_min_group"`
		DuplicateMatch *float64 `json:"duplicate_match"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid request")
		return
	}
	sw := s.mlSwitches()
	if in.SmartSearch != nil {
		sw.SmartSearch = *in.SmartSearch
	}
	if in.Faces != nil {
		sw.Faces = *in.Faces
	}
	if in.OCR != nil {
		sw.OCR = *in.OCR
	}
	if in.Duplicates != nil {
		sw.Duplicates = *in.Duplicates
	}
	if in.SearchLanguage != nil {
		sw.SearchLanguage = *in.SearchLanguage
	}
	if in.SearchCutoff != nil {
		sw.SearchCutoff = *in.SearchCutoff
	}
	if in.FaceModel != nil {
		sw.FaceModel = *in.FaceModel
	}
	if in.FaceMatch != nil {
		sw.FaceMatch = *in.FaceMatch
	}
	if in.FaceMinGroup != nil {
		sw.FaceMinGroup = *in.FaceMinGroup
	}
	if in.DuplicateMatch != nil {
		sw.DuplicateMatch = *in.DuplicateMatch
	}
	sw = sw.Normalized()
	b, _ := json.Marshal(sw)
	if err := s.store.SetKV(r.Context(), kvMLSwitches, string(b)); err != nil {
		s.fail(w, err, "save the ML switches")
		return
	}
	s.log.Info("ML add-on: features", "smart_search", sw.SmartSearch, "faces", sw.Faces, "ocr", sw.OCR, "duplicates", sw.Duplicates,
		"language", sw.SearchLanguage, "cutoff", sw.SearchCutoff, "face_model", sw.FaceModel, "face_match", sw.FaceMatch, "face_min_group", sw.FaceMinGroup, "duplicate_match", sw.DuplicateMatch)
	if s.native != nil {
		// a feature switched on late: every photo it hasn't read is queued
		s.native.CatchUpML(r.Context(), false)
		// on-demand models are fetched now, not at the first request
		go s.native.WarmLanguage(context.WithoutCancel(r.Context()))
		go s.native.WarmFaceModel(context.WithoutCancel(r.Context()))
	}
	writeJSON(w, 200, s.mlStatus(r))
}

// POST /api/v1/library/ml/scan {"retry_failed": true} (admins): "scan missing" now.
func (s *Server) handleMLScan(w http.ResponseWriter, r *http.Request) {
	if u := userFrom(r.Context()); u == nil || u.Role != "admin" {
		writeErr(w, http.StatusForbidden, "only an admin can start a scan")
		return
	}
	var in struct {
		RetryFailed bool `json:"retry_failed"`
	}
	_ = decode(r, &in)
	if s.driver() != library.DriverNative || s.native == nil {
		writeErr(w, 409, "the ML add-on works with the Pocket library")
		return
	}
	if _, err := s.native.MLHealth(r.Context(), true); err != nil {
		writeJSON(w, 503, map[string]string{"error": "The ML add-on isn't answering: " + err.Error(), "code": "unavailable"})
		return
	}
	n := s.native.CatchUpML(r.Context(), in.RetryFailed)
	writeJSON(w, 200, map[string]any{"queued": n, "status": s.mlStatus(r)})
}

// POST /api/v1/library/ml/regroup (admins): the faces on nobody are matched
// again with the face settings as they are now.
func (s *Server) handleMLRegroup(w http.ResponseWriter, r *http.Request) {
	if u := userFrom(r.Context()); u == nil || u.Role != "admin" {
		writeErr(w, http.StatusForbidden, "only an admin can group the faces again")
		return
	}
	if s.driver() != library.DriverNative || s.native == nil {
		writeErr(w, 409, "the ML add-on works with the Pocket library")
		return
	}
	n, err := s.native.RegroupFaces(r.Context())
	if err != nil {
		s.fail(w, err, "group the faces again")
		return
	}
	writeJSON(w, 200, map[string]any{"faces": n, "status": s.mlStatus(r)})
}
