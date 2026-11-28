package server

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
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
func assetMime(a immichAsset) string {
	if m := strings.TrimSpace(a.OriginalMimeType); m != "" {
		return m
	}
	if m := mime.TypeByExtension(strings.ToLower(filepath.Ext(a.OriginalFileName))); m != "" {
		return strings.SplitN(m, ";", 2)[0]
	}
	if photoKind(a) == "video" {
		return "video/mp4"
	}
	return "image/jpeg"
}

func attachItem(a immichAsset) core.AttachItem {
	place, _ := photoPlace(a)
	day := ""
	if t, ok := wallClock(a); ok {
		day = t.Format("2 Jan 2006")
	}
	it := core.AttachItem{ID: a.ID, Kind: "photo", Title: firstNonEmpty(strings.TrimSpace(a.OriginalFileName), kindWord(a)),
		Sub: joinNonEmpty(" · ", day, firstNonEmpty(place, photoPeople(a))), Mime: assetMime(a), URL: photoURL(a.ID), Thumb: true}
	if a.ExifInfo != nil && a.ExifInfo.FileSizeInByte > 0 {
		it.Size = a.ExifInfo.FileSizeInByte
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
	c, err := s.connection(ctx, userFrom(ctx))
	if err != nil {
		if noLibrary(err) {
			return out, nil
		}
		return nil, err
	}
	filter := map[string]any{"trashedAt": map[string]any{"eq": nil}}
	if images != videos {
		filter["type"] = map[string]any{"eq": map[bool]string{true: "IMAGE", false: "VIDEO"}[images]}
	}
	keep := func(a immichAsset) bool { return assetIDRe.MatchString(a.ID) && q.Accepts(assetMime(a)) }

	if q.Q != "" {
		from := 0
		if strings.HasPrefix(q.Cursor, "s") {
			from, _ = strconv.Atoi(q.Cursor[1:])
		}
		if from < 0 || from >= attachSmartMax {
			return out, nil
		}
		size := min(from+q.Limit*2, attachSmartMax)
		assets, _, err := s.searchAssets(ctx, c, "/search/smart", map[string]any{"query": q.Q, "size": size, "withExif": true, "filter": filter})
		if err != nil {
			return nil, err
		}
		i := from
		for ; i < len(assets) && len(out.Items) < q.Limit; i++ {
			if keep(assets[i]) {
				out.Items = append(out.Items, attachItem(assets[i]))
			}
		}
		// more when Immich had more than was read, or filled the page it was asked for
		if i < len(assets) || (len(assets) == size && size < attachSmartMax) {
			out.Next = "s" + strconv.Itoa(i)
		}
		return out, nil
	}

	filter["visibility"] = map[string]any{"eq": "timeline"}
	cursor := ""
	if strings.HasPrefix(q.Cursor, "m") {
		cursor = q.Cursor[1:]
	}
	for page := 0; page < attachPages && len(out.Items) < q.Limit; page++ {
		body := map[string]any{"filter": filter, "size": q.Limit - len(out.Items), "withExif": true,
			"orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"}}
		if cursor != "" {
			body["cursor"] = cursor
		}
		assets, next, err := s.searchAssets(ctx, c, "/search/metadata", body)
		if err != nil {
			return nil, err
		}
		for _, a := range assets {
			if keep(a) {
				out.Items = append(out.Items, attachItem(a))
			}
		}
		if cursor = next; next == "" || len(assets) == 0 {
			cursor = ""
			break
		}
	}
	if cursor != "" {
		out.Next = "m" + cursor
	}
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
	c, e := s.connection(r.Context(), userFrom(r.Context()))
	if e != nil {
		writeErr(w, 404, "not found")
		return
	}
	res, e := s.upstream(r.Context(), c, http.MethodGet, "/assets/"+id+"/thumbnail?size=thumbnail", nil, http.Header{})
	if e != nil {
		writeErr(w, 502, "Immich request failed")
		return
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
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
