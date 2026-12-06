package server

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/go-chi/chi/v5"
)

// "Attach from Pocket" (docs/attach.md in pocket-homelab-core): another app
// lets the person pick one of their photos or videos through Pocket Core's
// picker and keeps only its address (pocket://photos/photo/<id>). The list
// comes from the person's own Immich with their own way in (s.connection),
// exactly what they see in All photos here; nobody's key is used for anybody
// else. Without words it is the newest first; with words, Immich's smart
// search. Videos are photos here too (one address for every item in the
// library); the picker tells them apart by their mime type.

const (
	attachPages    = 4       // Immich pages read at most to fill one answer when the mime filter drops some
	attachSmartMax = 240     // smart search answers this deep at most (it has no cursor: the next page asks for more)
	attachThumbMax = 2 << 20 // a picker thumbnail larger than this is not sent
)

// attachKinds says which of Immich's kinds the picker asked for.
func attachKinds(q core.AttachQuery) (images, videos bool) {
	if len(q.Accept) == 0 {
		return true, true
	}
	for _, a := range q.Accept {
		switch {
		case a == "*/*":
			images, videos = true, true
		case strings.HasPrefix(a, "image/"):
			images = true
		case strings.HasPrefix(a, "video/"):
			videos = true
		}
	}
	return images, videos
}

// assetMime is the photo's file type: Immich's, else guessed from the name.
func assetMime(a library.Asset) string {
	if m := strings.TrimSpace(a.Mime); m != "" {
		return m
	}
	if m := mime.TypeByExtension(strings.ToLower(filepath.Ext(a.Name))); m != "" {
		return strings.SplitN(m, ";", 2)[0]
	}
	if photoKind(a) == "video" {
		return "video/mp4"
	}
	return "image/jpeg"
}

func attachItem(a library.Asset) core.AttachItem {
	place, _ := photoPlace(a)
	day := ""
	if t, ok := wallClock(a); ok {
		day = t.Format("2 Jan 2006")
	}
	it := core.AttachItem{ID: a.ID, Kind: "photo", Title: firstNonEmpty(strings.TrimSpace(a.Name), kindWord(a)),
		Sub: joinNonEmpty(" · ", day, firstNonEmpty(place, photoPeople(a))), Mime: assetMime(a), URL: photoURL(a.ID), Thumb: true}
	if a.Size > 0 {
		it.Size = a.Size
	}
	if t, ok := takenAt(a); ok {
		it.Date = t.UTC().Format(time.RFC3339)
	}
	return it
}

// pocketAttach lists the person's photos and videos for the picker.
// Cursors: "m<Immich's cursor>" walks the library newest first, "s<n>" is
// how far into a smart search's answer the next page starts.
func (s *Server) pocketAttach(r *http.Request, q core.AttachQuery) (*core.AttachResults, error) {
	out := &core.AttachResults{}
	images, videos := attachKinds(q)
	if (q.Kind != "" && q.Kind != "photo") || (!images && !videos) {
		return out, nil
	}
	ctx := r.Context()
	l, err := s.library(ctx, userFrom(ctx))
	if err != nil {
		if noLibrary(err) {
			return out, nil
		}
		return nil, err
	}
	in := library.Query{}
	if images != videos {
		in.Kind = map[bool]string{true: "image", false: "video"}[images]
	}
	keep := func(a library.Asset) bool { return assetIDRe.MatchString(a.ID) && q.Accepts(assetMime(a)) }
	in.Cursor = q.Cursor
	if q.Q != "" {
		// the best matches, read in slices ("s<n>" cursors)
		in.Text, in.Match = q.Q, "smart"
		if in.Cursor != "" && !strings.HasPrefix(in.Cursor, "s") {
			in.Cursor = ""
		}
		if from, _ := strconv.Atoi(strings.TrimPrefix(in.Cursor, "s")); from < 0 || from >= attachSmartMax {
			return out, nil
		}
	} else {
		// the library newest first ("m<…>" cursors)
		notArchived := false
		in.Archived = &notArchived
		if in.Cursor != "" && !strings.HasPrefix(in.Cursor, "m") {
			in.Cursor = ""
		}
	}
	for page := 0; page < attachPages && len(out.Items) < q.Limit; page++ {
		in.Limit = q.Limit - len(out.Items) // never more than fits, so nothing read is skipped
		res, err := l.Search(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, a := range res.Items {
			if keep(a) && len(out.Items) < q.Limit {
				out.Items = append(out.Items, attachItem(a))
			}
		}
		in.Cursor = res.Next
		if res.Next == "" || len(res.Items) == 0 {
			break
		}
		if in.Text != "" {
			if from, _ := strconv.Atoi(strings.TrimPrefix(res.Next, "s")); from >= attachSmartMax {
				in.Cursor = ""
				break
			}
		}
	}
	out.Next = in.Cursor
	return out, nil
}

// pocketAttachThumb is a photo's small picture for the picker (Immich's
// thumbnail, a few dozen KB), only from the person's own library.
func (s *Server) pocketAttachThumb(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !assetIDRe.MatchString(id) {
		writeErr(w, 404, "not found")
		return
	}
	l, e := s.library(r.Context(), userFrom(r.Context()))
	if e != nil {
		writeErr(w, 404, "not found")
		return
	}
	res, e := l.Media(r.Context(), id, library.MediaThumbnail, library.MediaOptions{Edited: true})
	if errors.Is(e, library.ErrNotFound) {
		writeErr(w, 404, "not found")
		return
	}
	if e != nil {
		writeErr(w, 502, "the library could not give the picture")
		return
	}
	defer res.Body.Close()
	if res.Status != 200 {
		writeErr(w, 404, "not found")
		return
	}
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(res.Header.Get("Content-Type"), ";", 2)[0]))
	if ct != "image/jpeg" && ct != "image/webp" && ct != "image/png" {
		writeErr(w, 404, "not found")
		return
	}
	body, e := io.ReadAll(io.LimitReader(res.Body, attachThumbMax+1))
	if e != nil || len(body) == 0 || len(body) > attachThumbMax {
		writeErr(w, 404, "not found")
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	_, _ = io.Copy(w, bytes.NewReader(body))
}
