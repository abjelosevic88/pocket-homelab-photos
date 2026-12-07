package server

// Faces put right one by one, and photos that look the same (docs/ml.md):
// both drivers, through library.FaceEditor and library.Deduper.

import (
	"net/http"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

func (s *Server) faceEditor(w http.ResponseWriter, r *http.Request) library.FaceEditor {
	l := s.lib(w, r)
	if l == nil {
		return nil
	}
	fe, ok := l.(library.FaceEditor)
	if !ok {
		s.libFail(w, r, library.ErrNotSupported)
		return nil
	}
	return fe
}

// GET /photos/assets/{id}/faces
func (s *Server) handleLibAssetFaces(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	fe := s.faceEditor(w, r)
	if fe == nil {
		return
	}
	v, err := fe.AssetFaces(r.Context(), id)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": v})
}

// faceInput is who a face is: a person there is, or a new one by name.
type faceInput struct {
	PersonID   *string    `json:"person_id"`
	PersonName string     `json:"person_name"`
	Box        [4]float64 `json:"box"`
}

// person gives the person ID of the input, making the person when it is new by name.
func (s *Server) facePerson(w http.ResponseWriter, r *http.Request, fe library.FaceEditor, in faceInput) (string, bool) {
	if name := strings.TrimSpace(in.PersonName); name != "" {
		if len(name) > 200 {
			writeErr(w, 400, "the name is too long")
			return "", false
		}
		p, err := fe.CreatePerson(r.Context(), name)
		if err != nil {
			s.libFail(w, r, err)
			return "", false
		}
		return p.ID, true
	}
	if in.PersonID == nil {
		writeErr(w, 400, "person_id (\"\" for nobody) or person_name")
		return "", false
	}
	if *in.PersonID != "" && !assetIDRe.MatchString(*in.PersonID) {
		writeErr(w, 400, "invalid person_id")
		return "", false
	}
	return strings.ToLower(*in.PersonID), true
}

// POST /photos/assets/{id}/faces {"box": [x1,y1,x2,y2], "person_id" | "person_name"}
func (s *Server) handleLibAddFace(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	var in faceInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid face")
		return
	}
	fe := s.faceEditor(w, r)
	if fe == nil {
		return
	}
	pid, ok := s.facePerson(w, r, fe, in)
	if !ok {
		return
	}
	v, err := fe.AddFace(r.Context(), id, in.Box, pid)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 201, v)
}

// PATCH /photos/faces/{id} {"person_id": "…" | ""} or {"person_name": "New person"}
func (s *Server) handleLibSetFace(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	var in faceInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid face")
		return
	}
	fe := s.faceEditor(w, r)
	if fe == nil {
		return
	}
	pid, ok := s.facePerson(w, r, fe, in)
	if !ok {
		return
	}
	v, err := fe.SetFacePerson(r.Context(), id, pid)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

// DELETE /photos/faces/{id}: it isn't a face.
func (s *Server) handleLibRemoveFace(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	fe := s.faceEditor(w, r)
	if fe == nil {
		return
	}
	if err := fe.RemoveFace(r.Context(), id); err != nil {
		s.libFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /photos/people {"name"}
func (s *Server) handleLibCreatePerson(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil || strings.TrimSpace(in.Name) == "" || len(in.Name) > 200 {
		writeErr(w, 400, "a new person needs a name")
		return
	}
	fe := s.faceEditor(w, r)
	if fe == nil {
		return
	}
	p, err := fe.CreatePerson(r.Context(), in.Name)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 201, p)
}

func (s *Server) deduper(w http.ResponseWriter, r *http.Request) library.Deduper {
	l := s.lib(w, r)
	if l == nil {
		return nil
	}
	d, ok := l.(library.Deduper)
	if !ok {
		s.libFail(w, r, library.ErrNotSupported)
		return nil
	}
	return d
}

// GET /photos/duplicates
func (s *Server) handleLibDuplicates(w http.ResponseWriter, r *http.Request) {
	d := s.deduper(w, r)
	if d == nil {
		return
	}
	v, err := d.Duplicates(r.Context())
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": v})
}

// POST /photos/duplicates/{id}/resolve {"keep": [...], "trash": [...]}
func (s *Server) handleLibResolveDuplicates(w http.ResponseWriter, r *http.Request) {
	id := idOf(w, r)
	if id == "" {
		return
	}
	var in struct {
		Keep  []string `json:"keep"`
		Trash []string `json:"trash"`
	}
	if err := decode(r, &in); err != nil || len(in.Keep)+len(in.Trash) == 0 || len(in.Keep)+len(in.Trash) > 500 {
		writeErr(w, 400, "keep and trash: the photos of the group")
		return
	}
	for _, x := range append(append([]string{}, in.Keep...), in.Trash...) {
		if !assetIDRe.MatchString(x) {
			writeErr(w, 400, "invalid id")
			return
		}
	}
	d := s.deduper(w, r)
	if d == nil {
		return
	}
	if err := d.ResolveDuplicates(r.Context(), id, in.Keep, in.Trash); err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
