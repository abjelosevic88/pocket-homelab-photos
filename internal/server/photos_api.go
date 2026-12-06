package server

import (
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/go-chi/chi/v5"
)

// A plain search over the person's library for Pocket Core's tools
// (pocket_photos_search / pocket_photos_get) and Pocket AI's "@photos #…"
// picker: newest first, or the best matches for a description, each photo
// with a link that opens it here and its thumbnail.

var assetIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type photoOut struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Kind        string   `json:"kind"`
	TakenAt     string   `json:"taken_at,omitempty"`
	Place       string   `json:"place,omitempty"`
	Width       int      `json:"width,omitempty"`
	Height      int      `json:"height,omitempty"`
	Favorite    bool     `json:"favorite"`
	Mime        string   `json:"mime,omitempty"`
	Camera      string   `json:"camera,omitempty"`
	Description string   `json:"description,omitempty"`
	People      []string `json:"people,omitempty"`
	Latitude    *float64 `json:"latitude,omitempty"`
	Longitude   *float64 `json:"longitude,omitempty"`
	ItemURL     string   `json:"item_url,omitempty"`
	ThumbURL    string   `json:"thumb_url,omitempty"`
}

func (s *Server) photoOut(a library.Asset, full bool) photoOut {
	o := photoOut{ID: a.ID, Title: a.Name, Kind: a.Kind, TakenAt: a.TakenAt, Width: a.Width, Height: a.Height, Favorite: a.Favorite}
	if o.TakenAt == "" {
		o.TakenAt = a.Taken
	}
	if o.Kind == "" {
		o.Kind = "image"
	}
	if p := a.Place; p != nil {
		o.Place = strings.Trim(p.City+", "+p.Country, ", ")
		if full {
			o.Latitude, o.Longitude = p.Lat, p.Lon
		}
	}
	if full {
		o.Description = a.Description
		o.Camera = photoCamera(a)
		o.Mime = a.Mime
		for _, p := range a.People {
			if p.Name != "" {
				o.People = append(o.People, p.Name)
			}
		}
	}
	if base := strings.TrimRight(s.cfg.BaseURL, "/"); base != "" && assetIDRe.MatchString(a.ID) {
		o.ItemURL = base + photoURL(a.ID)
		o.ThumbURL = base + photoThumb(a.ID)
	}
	return o
}

// GET /photos?q=&limit=&favorites=&type=: the library newest first, or the best
// matches for a description ("beach at sunset") when q is set.
func (s *Server) handlePhotosList(w http.ResponseWriter, r *http.Request) {
	l := s.lib(w, r)
	if l == nil {
		return
	}
	q := r.URL.Query()
	size := 30
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		size = min(n, 100)
	}
	in := library.Query{Limit: size, Kind: "image"}
	switch strings.ToLower(q.Get("type")) {
	case "video", "videos":
		in.Kind = "video"
	case "", "image", "photo", "photos":
	default:
		in.Kind = ""
	}
	if v := strings.ToLower(q.Get("favorites")); v == "1" || v == "true" || v == "yes" {
		t := true
		in.Favorite = &t
	}
	if text := strings.TrimSpace(q.Get("q")); text != "" {
		in.Text, in.Match = text, "smart"
	}
	page, e := l.Search(r.Context(), in)
	if e != nil {
		writeErr(w, 502, e.Error())
		return
	}
	items := make([]photoOut, 0, len(page.Items))
	for _, a := range page.Items {
		if len(items) < size {
			items = append(items, s.photoOut(a, false))
		}
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

// GET /photos/{id}: one photo's details (when and where it was taken, the
// camera, people in it).
func (s *Server) handlePhotoGet(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !assetIDRe.MatchString(id) {
		writeErr(w, 400, "not a photo id")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	a, e := l.Asset(r.Context(), id)
	if errors.Is(e, library.ErrNotFound) {
		writeErr(w, 404, "photo not found")
		return
	}
	if e != nil {
		writeErr(w, 502, e.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"photo": s.photoOut(*a, true)})
}

// GET /photos/{id}/picture: the photo itself at screen size (the preview JPEG,
// about 1440 px), for an AI agent to look at through Pocket Core.
func (s *Server) handlePhotoPicture(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !assetIDRe.MatchString(id) {
		writeErr(w, 400, "not a photo id")
		return
	}
	l := s.lib(w, r)
	if l == nil {
		return
	}
	m, e := l.Media(r.Context(), id, library.MediaPreview, library.MediaOptions{Edited: true})
	if errors.Is(e, library.ErrNotFound) {
		writeErr(w, 404, "photo not found")
		return
	}
	if e != nil {
		writeErr(w, 502, e.Error())
		return
	}
	defer m.Body.Close()
	ct := m.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "image/") {
		ct = "image/jpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", `inline; filename="`+id+`.jpg"`)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	_, _ = io.Copy(w, io.LimitReader(m.Body, 20<<20))
}
