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
	sw := native.MLSwitches{SmartSearch: true, Faces: true, OCR: true}
	if v != "" {
		_ = json.Unmarshal([]byte(v), &sw)
	}
	return sw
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
	AddOn      map[string]mlclient.FeatureState `json:"addon,omitempty"`    // what the add-on has loaded
	Features   map[string]library.Feature       `json:"features,omitempty"` // as the UI shows them
	Progress   *native.MLProgress               `json:"progress,omitempty"`
}

func (s *Server) mlStatus(r *http.Request) mlStatus {
	out := mlStatus{Driver: s.driver(), Switches: s.mlSwitches()}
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
		SmartSearch *bool `json:"smart_search"`
		Faces       *bool `json:"faces"`
		OCR         *bool `json:"ocr"`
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
	b, _ := json.Marshal(sw)
	if err := s.store.SetKV(r.Context(), kvMLSwitches, string(b)); err != nil {
		s.fail(w, err, "save the ML switches")
		return
	}
	s.log.Info("ML add-on: features", "smart_search", sw.SmartSearch, "faces", sw.Faces, "ocr", sw.OCR)
	if s.native != nil {
		// a feature switched on late: every photo it hasn't read is queued
		s.native.CatchUpML(r.Context(), false)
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
