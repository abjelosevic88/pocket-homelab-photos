package immich

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

const (
	defaultLimit = 100
	maxLimit     = 1000
	maxUpload    = 20 << 30
	// how far back "recently added" looks (Immich can't sort by it)
	recentDays = 30
)

// filter is Pocket's query as Immich 3's structured search filter.
func (l *Lib) filter(q library.Query) map[string]any {
	f := map[string]any{}
	if q.Trashed {
		f["trashedAt"] = map[string]any{"ne": nil}
	} else {
		f["trashedAt"] = map[string]any{"eq": nil}
	}
	switch {
	case q.Archived != nil && *q.Archived:
		f["visibility"] = map[string]any{"eq": "archive"}
	case q.Archived != nil:
		f["visibility"] = map[string]any{"eq": "timeline"}
	case !q.Trashed && q.AlbumID == "" && q.PersonID == "" && q.City == "" && strings.TrimSpace(q.Text) == "":
		f["visibility"] = map[string]any{"eq": "timeline"}
	}
	switch strings.ToLower(q.Kind) {
	case "image", "photo":
		f["type"] = map[string]any{"eq": "IMAGE"}
	case "video":
		f["type"] = map[string]any{"eq": "VIDEO"}
	}
	if q.Favorite != nil {
		f["isFavorite"] = map[string]any{"eq": *q.Favorite}
	}
	if q.AlbumID != "" {
		f["albumIds"] = map[string]any{"any": []string{l.src(library.KindAlbum, q.AlbumID)}}
	}
	if q.PersonID != "" {
		f["personIds"] = map[string]any{"any": []string{l.src(library.KindPerson, q.PersonID)}}
	}
	if q.City != "" {
		f["city"] = map[string]any{"eq": q.City}
	}
	taken := map[string]any{}
	if t := immichTime(q.From); t != "" {
		taken["gte"] = t
	}
	if t := immichTime(q.Until); t != "" {
		taken["lte"] = t
	}
	if t := immichTime(q.Before); t != "" {
		taken["lt"] = t
	}
	if len(taken) > 0 {
		f["takenAt"] = taken
	}
	if text := strings.TrimSpace(q.Text); text != "" {
		switch q.Match {
		case "ocr":
			f["ocr"] = map[string]any{"matches": text}
		case "filename", "metadata":
			f["originalFileName"] = map[string]any{"like": "%" + text + "%"}
		}
	}
	return f
}

func immichTime(s string) string {
	if s == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

type searchAnswer struct {
	Assets struct {
		Items      []iAsset `json:"items"`
		NextCursor string   `json:"nextCursor"`
	} `json:"assets"`
}

// Search pages through the library. Cursors are this driver's own: "m" and
// Immich's cursor for a metadata search, "s" and an offset for a smart search
// (Immich gives the best matches at once; a page is a slice of them).
func (l *Lib) Search(ctx context.Context, q library.Query) (*library.Page, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	text := strings.TrimSpace(q.Text)
	match := q.Match
	if match == "" && text != "" {
		match = "smart"
	}
	q.Match = match
	if q.Order == "random" {
		return l.random(ctx, q, limit)
	}
	body := map[string]any{"filter": l.filter(q), "withExif": true}
	if q.Details {
		body["withPeople"] = true
	}
	if match == "smart" && text != "" {
		from := 0
		if strings.HasPrefix(q.Cursor, "s") {
			from, _ = strconv.Atoi(q.Cursor[1:])
		}
		if from < 0 || from >= maxLimit {
			return &library.Page{Items: []library.Asset{}}, nil
		}
		size := min(from+limit, maxLimit)
		body["query"], body["size"] = text, size
		var v searchAnswer
		if err := l.call(ctx, http.MethodPost, "/search/smart", body, &v, "search your photos", false); err != nil {
			if l.smartOff(ctx) || errors.Is(err, library.ErrUnavailable) {
				// smart search is switched off in Immich, or its ML doesn't answer:
				// the words are looked for in the metadata instead
				q.Match, q.Cursor = "metadata", ""
				return l.Search(ctx, q)
			}
			return nil, err
		}
		items := v.Assets.Items
		page := &library.Page{Items: []library.Asset{}}
		if from < len(items) {
			page.Items = l.assets(items[from:min(len(items), from+limit)])
		}
		if len(items) >= size && size < maxLimit {
			page.Next = "s" + strconv.Itoa(size)
		}
		return page, nil
	}
	// Immich 3 orders a search only by when photos were taken (or size, rating),
	// not by when they reached it: "recently added" is what came in the last
	// 30 days, newest first
	field := "fileCreatedAt"
	if q.Sort == "added" {
		if f, ok := body["filter"].(map[string]any); ok {
			f["createdAt"] = map[string]any{"gte": time.Now().AddDate(0, 0, -recentDays).UTC().Format("2006-01-02T15:04:05.000Z")}
		}
	}
	dir := "desc"
	if q.Order == "asc" {
		dir = "asc"
	}
	body["size"] = limit
	body["orderBy"] = map[string]string{"field": field, "direction": dir}
	if strings.HasPrefix(q.Cursor, "m") && len(q.Cursor) > 1 {
		body["cursor"] = q.Cursor[1:]
	}
	var v searchAnswer
	if err := l.call(ctx, http.MethodPost, "/search/metadata", body, &v, "search your photos", false); err != nil {
		return nil, err
	}
	page := &library.Page{Items: l.assets(v.Assets.Items)}
	if v.Assets.NextCursor != "" && len(v.Assets.Items) > 0 {
		page.Next = "m" + v.Assets.NextCursor
	}
	return page, nil
}

// random is a pick of photos at random (Immich's random search: the library, not archived or deleted).
func (l *Lib) random(ctx context.Context, q library.Query, limit int) (*library.Page, error) {
	body := map[string]any{"size": limit, "withExif": true}
	switch strings.ToLower(q.Kind) {
	case "image", "photo":
		body["type"] = "IMAGE"
	case "video":
		body["type"] = "VIDEO"
	}
	if q.Favorite != nil {
		body["isFavorite"] = *q.Favorite
	}
	if q.AlbumID != "" {
		body["albumIds"] = []string{l.src(library.KindAlbum, q.AlbumID)}
	}
	if q.PersonID != "" {
		body["personIds"] = []string{l.src(library.KindPerson, q.PersonID)}
	}
	var in []iAsset
	if err := l.call(ctx, http.MethodPost, "/search/random", body, &in, "pick photos at random", false); err != nil {
		return nil, err
	}
	return &library.Page{Items: l.assets(in)}, nil
}

func (l *Lib) Timeline(ctx context.Context, q library.Query) ([]library.Bucket, error) {
	v := url.Values{"order": {"desc"}}
	if q.Trashed {
		v.Set("isTrashed", "true")
	} else {
		v.Set("isTrashed", "false")
		if q.Archived != nil && *q.Archived {
			v.Set("visibility", "archive")
		} else {
			v.Set("visibility", "timeline")
		}
	}
	if q.Favorite != nil {
		v.Set("isFavorite", strconv.FormatBool(*q.Favorite))
	}
	if q.AlbumID != "" {
		v.Set("albumId", l.src(library.KindAlbum, q.AlbumID))
	}
	if q.PersonID != "" {
		v.Set("personId", l.src(library.KindPerson, q.PersonID))
	}
	var in []struct {
		TimeBucket string `json:"timeBucket"`
		Count      int    `json:"count"`
	}
	if err := l.call(ctx, http.MethodGet, "/timeline/buckets?"+v.Encode(), nil, &in, "list your photos by month", false); err != nil {
		return nil, err
	}
	out := make([]library.Bucket, 0, len(in))
	for _, b := range in {
		date := b.TimeBucket
		if len(date) >= 10 {
			date = date[:10]
		}
		out = append(out, library.Bucket{Date: date, Count: b.Count})
	}
	return out, nil
}

func (l *Lib) Stats(ctx context.Context) (*library.Stats, error) {
	var v library.Stats
	if err := l.call(ctx, http.MethodGet, "/assets/statistics", nil, &v, "count your photos", false); err != nil {
		return nil, err
	}
	return &v, nil
}

func (l *Lib) Map(ctx context.Context) ([]library.Marker, error) {
	var in []struct {
		ID      string  `json:"id"`
		Lat     float64 `json:"lat"`
		Lon     float64 `json:"lon"`
		City    string  `json:"city"`
		State   string  `json:"state"`
		Country string  `json:"country"`
	}
	if err := l.call(ctx, http.MethodGet, "/map/markers", nil, &in, "read the map", false); err != nil {
		return nil, err
	}
	out := make([]library.Marker, 0, len(in))
	for _, m := range in {
		out = append(out, library.Marker{ID: l.pub(library.KindAsset, m.ID), Lat: m.Lat, Lon: m.Lon, City: m.City, State: m.State, Country: m.Country})
	}
	return out, nil
}

// Memories lists the person's memories; on a date ("2026-12-06"), the "on this day" ones for it.
func (l *Lib) Memories(ctx context.Context, on string) ([]library.Memory, error) {
	path := "/memories?size=50&page=1"
	if on != "" {
		path = "/memories?for=" + url.QueryEscape(on) + "&type=on_this_day"
	}
	var in []iMemory
	if err := l.call(ctx, http.MethodGet, path, nil, &in, "list your memories", false); err != nil {
		return nil, err
	}
	out := make([]library.Memory, 0, len(in))
	for _, m := range in {
		out = append(out, l.memory(m))
	}
	return out, nil
}

func (l *Lib) ReverseGeocode(ctx context.Context, lat, lon float64) (*library.Place, error) {
	var in []struct {
		City    string `json:"city"`
		State   string `json:"state"`
		Country string `json:"country"`
	}
	if err := l.call(ctx, http.MethodGet, fmt.Sprintf("/map/reverse-geocode?lat=%f&lon=%f", lat, lon), nil, &in, "name the place", false); err != nil {
		return nil, err
	}
	if len(in) == 0 {
		return &library.Place{}, nil
	}
	return &library.Place{City: in[0].City, State: in[0].State, Country: in[0].Country}, nil
}

// ---- one asset ----

func (l *Lib) Asset(ctx context.Context, id string) (*library.Asset, error) {
	var a iAsset
	if err := l.call(ctx, http.MethodGet, "/assets/"+url.PathEscape(l.src(library.KindAsset, id)), nil, &a, "open the photo", true); err != nil {
		return nil, err
	}
	out := l.asset(a)
	return &out, nil
}

func (l *Lib) patch(p library.Patch) map[string]any {
	body := map[string]any{}
	if p.Favorite != nil {
		body["isFavorite"] = *p.Favorite
	}
	if p.Archived != nil {
		body["visibility"] = map[bool]string{true: "archive", false: "timeline"}[*p.Archived]
	}
	if p.Description != nil {
		body["description"] = *p.Description
	}
	if p.Rating != nil {
		if *p.Rating <= 0 {
			body["rating"] = nil
		} else {
			body["rating"] = min(*p.Rating, 5)
		}
	}
	return body
}

func (l *Lib) UpdateAsset(ctx context.Context, id string, p library.Patch) (*library.Asset, error) {
	var a iAsset
	if err := l.call(ctx, http.MethodPut, "/assets/"+url.PathEscape(l.src(library.KindAsset, id)), l.patch(p), &a, "change the photo", true); err != nil {
		return nil, err
	}
	out := l.asset(a)
	return &out, nil
}

func (l *Lib) UpdateAssets(ctx context.Context, ids []string, p library.Patch) error {
	if len(ids) == 0 {
		return library.Errorf(library.ErrInvalid, errNoIDs.Error())
	}
	body := l.patch(p)
	delete(body, "description")
	delete(body, "rating")
	body["ids"] = l.srcs(library.KindAsset, ids)
	return l.call(ctx, http.MethodPut, "/assets", body, nil, "change the photos", false)
}

func (l *Lib) Trash(ctx context.Context, ids []string, force bool) error {
	if len(ids) == 0 {
		return library.Errorf(library.ErrInvalid, errNoIDs.Error())
	}
	return l.call(ctx, http.MethodDelete, "/assets", map[string]any{"ids": l.srcs(library.KindAsset, ids), "force": force}, nil, "delete the photos", false)
}

func (l *Lib) Restore(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return library.Errorf(library.ErrInvalid, errNoIDs.Error())
	}
	return l.call(ctx, http.MethodPost, "/trash/restore/assets", map[string]any{"ids": l.srcs(library.KindAsset, ids)}, nil, "restore the photos", false)
}

// Upload streams an original into Immich as a new asset; Immich reads its
// EXIF and spots duplicates (then the answer is the photo already there).
func (l *Lib) Upload(ctx context.Context, u library.Upload) (*library.Uploaded, error) {
	created, modified := u.Taken, u.Modified
	if created.IsZero() {
		created = time.Now().UTC()
	}
	if modified.IsZero() {
		modified = created
	}
	name := u.Name
	if name == "" {
		name = "photo"
	}
	reader, writer := io.Pipe()
	multi := multipart.NewWriter(writer)
	go func() {
		part, err := multi.CreateFormFile("assetData", name)
		if err == nil {
			var n int64
			n, err = io.Copy(part, io.LimitReader(u.Body, maxUpload+1))
			if err == nil && n > maxUpload {
				err = fmt.Errorf("the file is larger than 20 GB")
			}
		}
		if err == nil {
			err = multi.WriteField("fileCreatedAt", created.UTC().Format(time.RFC3339))
		}
		if err == nil {
			err = multi.WriteField("fileModifiedAt", modified.UTC().Format(time.RFC3339))
		}
		if err == nil {
			err = multi.Close()
		}
		_ = writer.CloseWithError(err)
	}()
	res, err := l.Do(ctx, http.MethodPost, "/assets", reader, http.Header{"Content-Type": {multi.FormDataContentType()}, "Accept": {"application/json"}})
	if err != nil {
		reader.Close()
		return nil, errUnreachable
	}
	defer res.Body.Close()
	if err := statusErr(res, "add the file", false); err != nil {
		return nil, err
	}
	var v struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := decode(res.Body, &v); err != nil || v.ID == "" {
		return nil, library.Errorf(library.ErrUnavailable, "Immich sent an answer that could not be read")
	}
	return &library.Uploaded{ID: l.pub(library.KindAsset, v.ID), Duplicate: v.Status == "duplicate"}, nil
}

// Have asks Immich which of these SHA-1 checksums the person already has
// (bulk-upload-check: "reject" with reason "duplicate" = there).
func (l *Lib) Have(ctx context.Context, sums []string) (map[string]string, error) {
	out := map[string]string{}
	for len(sums) > 0 {
		n := min(len(sums), 1000)
		chunk := sums[:n]
		sums = sums[n:]
		type item struct {
			ID       string `json:"id"`
			Checksum string `json:"checksum"`
		}
		in := make([]item, 0, n)
		for _, c := range chunk {
			c = strings.ToLower(c)
			in = append(in, item{ID: c, Checksum: c})
		}
		var v struct {
			Results []struct {
				ID      string `json:"id"`
				Action  string `json:"action"`
				Reason  string `json:"reason"`
				AssetID string `json:"assetId"`
			} `json:"results"`
		}
		if err := l.call(ctx, http.MethodPost, "/assets/bulk-upload-check", map[string]any{"assets": in}, &v, "check which photos are there", false); err != nil {
			return nil, err
		}
		for _, r := range v.Results {
			if r.Action == "reject" && r.AssetID != "" {
				out[r.ID] = l.pub(library.KindAsset, r.AssetID)
			}
		}
	}
	return out, nil
}

func (l *Lib) Stack(ctx context.Context, ids []string) (*library.Stack, error) {
	if len(ids) < 2 {
		return nil, library.Errorf(library.ErrInvalid, "a stack needs at least two photos")
	}
	var v struct {
		ID             string   `json:"id"`
		PrimaryAssetID string   `json:"primaryAssetId"`
		Assets         []iAsset `json:"assets"`
	}
	if err := l.call(ctx, http.MethodPost, "/stacks", map[string]any{"assetIds": l.srcs(library.KindAsset, ids)}, &v, "stack the photos", false); err != nil {
		return nil, err
	}
	out := &library.Stack{ID: l.pub(library.KindStack, v.ID), PrimaryID: l.pub(library.KindAsset, v.PrimaryAssetID)}
	for _, a := range v.Assets {
		out.IDs = append(out.IDs, l.pub(library.KindAsset, a.ID))
	}
	if out.PrimaryID == "" {
		out.PrimaryID = ids[0]
	}
	if len(out.IDs) == 0 {
		out.IDs = ids
	}
	return out, nil
}

type iStack struct {
	ID             string   `json:"id"`
	PrimaryAssetID string   `json:"primaryAssetId"`
	Assets         []iAsset `json:"assets"`
}

func (l *Lib) GetStack(ctx context.Context, id string) (*library.Stack, error) {
	var v iStack
	if err := l.call(ctx, http.MethodGet, "/stacks/"+url.PathEscape(l.src(library.KindStack, id)), nil, &v, "open the stack", true); err != nil {
		return nil, err
	}
	out := &library.Stack{ID: l.pub(library.KindStack, v.ID), PrimaryID: l.pub(library.KindAsset, v.PrimaryAssetID)}
	if out.PrimaryID != "" {
		out.IDs = append(out.IDs, out.PrimaryID)
	}
	for _, a := range v.Assets {
		if id := l.pub(library.KindAsset, a.ID); id != out.PrimaryID {
			out.IDs = append(out.IDs, id)
		}
	}
	return out, nil
}

func (l *Lib) Unstack(ctx context.Context, id string) error {
	return l.call(ctx, http.MethodDelete, "/stacks/"+url.PathEscape(l.src(library.KindStack, id)), nil, nil, "take the stack apart", true)
}

// ---- viewer edits: Pocket's own steps, Immich's edits API underneath ----

type iEdit struct {
	Action     string         `json:"action"`
	Parameters map[string]any `json:"parameters"`
}

func (l *Lib) Edits(ctx context.Context, id string) ([]library.Edit, error) {
	var v struct {
		Edits []iEdit `json:"edits"`
	}
	if err := l.call(ctx, http.MethodGet, "/assets/"+url.PathEscape(l.src(library.KindAsset, id))+"/edits", nil, &v, "read the edits", true); err != nil {
		return nil, err
	}
	out := []library.Edit{}
	num := func(m map[string]any, k string) int {
		f, _ := m[k].(float64)
		return int(f)
	}
	for _, e := range v.Edits {
		ed := library.Edit{Op: e.Action}
		switch e.Action {
		case "crop":
			ed.X, ed.Y, ed.Width, ed.Height = num(e.Parameters, "x"), num(e.Parameters, "y"), num(e.Parameters, "width"), num(e.Parameters, "height")
		case "rotate":
			ed.Angle = num(e.Parameters, "angle")
		case "mirror":
			ed.Axis, _ = e.Parameters["axis"].(string)
		default:
			continue
		}
		out = append(out, ed)
	}
	return out, nil
}

func (l *Lib) SetEdits(ctx context.Context, id string, edits []library.Edit) error {
	in := []iEdit{}
	for _, e := range edits {
		switch e.Op {
		case "crop":
			if e.Width <= 0 || e.Height <= 0 || e.X < 0 || e.Y < 0 {
				return library.Errorf(library.ErrInvalid, "a crop needs a position and a size")
			}
			in = append(in, iEdit{"crop", map[string]any{"x": e.X, "y": e.Y, "width": e.Width, "height": e.Height}})
		case "rotate":
			in = append(in, iEdit{"rotate", map[string]any{"angle": e.Angle}})
		case "mirror":
			axis := e.Axis
			if axis != "vertical" {
				axis = "horizontal"
			}
			in = append(in, iEdit{"mirror", map[string]any{"axis": axis}})
		default:
			return library.Errorf(library.ErrInvalid, "unknown edit "+strconv.Quote(e.Op))
		}
	}
	return l.call(ctx, http.MethodPut, "/assets/"+url.PathEscape(l.src(library.KindAsset, id))+"/edits", map[string]any{"edits": in}, nil, "save the edits", true)
}

func (l *Lib) ClearEdits(ctx context.Context, id string) error {
	return l.call(ctx, http.MethodDelete, "/assets/"+url.PathEscape(l.src(library.KindAsset, id))+"/edits", nil, nil, "remove the edits", true)
}

// ---- albums ----

func (l *Lib) Albums(ctx context.Context) ([]library.Album, error) {
	var in []iAlbum
	if err := l.call(ctx, http.MethodGet, "/albums", nil, &in, "list your albums", false); err != nil {
		return nil, err
	}
	out := make([]library.Album, 0, len(in))
	for _, a := range in {
		out = append(out, l.album(a))
	}
	return out, nil
}

func (l *Lib) Album(ctx context.Context, id string) (*library.Album, error) {
	var a iAlbum
	if err := l.call(ctx, http.MethodGet, "/albums/"+url.PathEscape(l.src(library.KindAlbum, id))+"?withoutAssets=true", nil, &a, "open the album", true); err != nil {
		return nil, err
	}
	out := l.album(a)
	return &out, nil
}

func (l *Lib) CreateAlbum(ctx context.Context, name string, ids []string) (*library.Album, error) {
	var a iAlbum
	if ids == nil {
		ids = []string{}
	}
	if err := l.call(ctx, http.MethodPost, "/albums", map[string]any{"albumName": name, "assetIds": l.srcs(library.KindAsset, ids)}, &a, "make the album", false); err != nil {
		return nil, err
	}
	out := l.album(a)
	return &out, nil
}

func (l *Lib) RenameAlbum(ctx context.Context, id, name string) (*library.Album, error) {
	var a iAlbum
	if err := l.call(ctx, http.MethodPatch, "/albums/"+url.PathEscape(l.src(library.KindAlbum, id)), map[string]any{"albumName": name}, &a, "rename the album", true); err != nil {
		return nil, err
	}
	out := l.album(a)
	return &out, nil
}

func (l *Lib) DeleteAlbum(ctx context.Context, id string) error {
	return l.call(ctx, http.MethodDelete, "/albums/"+url.PathEscape(l.src(library.KindAlbum, id)), nil, nil, "delete the album", true)
}

func (l *Lib) albumAssets(ctx context.Context, method, id string, ids []string, adding bool) (*library.AlbumChange, error) {
	if len(ids) == 0 {
		return nil, library.Errorf(library.ErrInvalid, errNoIDs.Error())
	}
	var in []struct {
		ID      string `json:"id"`
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := l.call(ctx, method, "/albums/"+url.PathEscape(l.src(library.KindAlbum, id))+"/assets", map[string]any{"ids": l.srcs(library.KindAsset, ids)}, &in, "change the album", true); err != nil {
		return nil, err
	}
	out := &library.AlbumChange{Done: []string{}}
	for _, r := range in {
		id := l.pub(library.KindAsset, r.ID)
		if r.Success || (adding && r.Error == "duplicate") {
			out.Done = append(out.Done, id)
		} else {
			out.Failed = append(out.Failed, library.Failure{ID: id, Reason: firstNonEmpty(r.Error, "unknown")})
		}
	}
	return out, nil
}

func (l *Lib) AddToAlbum(ctx context.Context, id string, ids []string) (*library.AlbumChange, error) {
	return l.albumAssets(ctx, http.MethodPut, id, ids, true)
}

func (l *Lib) RemoveFromAlbum(ctx context.Context, id string, ids []string) (*library.AlbumChange, error) {
	return l.albumAssets(ctx, http.MethodDelete, id, ids, false)
}

// ---- sharing an album with people on the same Immich ----

// userByEmail is the Immich account of a person of this install (by email).
func (l *Lib) userByEmail(ctx context.Context, email string) (string, error) {
	var users []struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	}
	if err := l.call(ctx, http.MethodGet, "/users", nil, &users, "find the person on Immich", false); err != nil {
		return "", err
	}
	for _, u := range users {
		if strings.EqualFold(strings.TrimSpace(u.Email), strings.TrimSpace(email)) {
			return u.ID, nil
		}
	}
	return "", library.Errorf(library.ErrInvalid, "nobody with that email has a library on this Immich")
}

func (l *Lib) ShareAlbum(ctx context.Context, id string, m library.MemberInput) (*library.Album, error) {
	if m.Role != "editor" && m.Role != "viewer" {
		return nil, library.Errorf(library.ErrInvalid, "the role is editor or viewer")
	}
	al, err := l.Album(ctx, id)
	if err != nil {
		return nil, err
	}
	uid, err := l.userByEmail(ctx, m.Email)
	if err != nil {
		return nil, err
	}
	aid := url.PathEscape(l.src(library.KindAlbum, id))
	member := false
	for _, x := range al.Members {
		if strings.EqualFold(x.Email, m.Email) {
			if x.Role == "owner" {
				return nil, library.Errorf(library.ErrInvalid, "it is the album owner's own album")
			}
			member = true
		}
	}
	if member {
		err = l.call(ctx, http.MethodPut, "/albums/"+aid+"/user/"+url.PathEscape(uid), map[string]any{"role": m.Role}, nil, "change their role", true)
	} else {
		err = l.call(ctx, http.MethodPut, "/albums/"+aid+"/users", map[string]any{"albumUsers": []map[string]string{{"userId": uid, "role": m.Role}}}, nil, "share the album", true)
	}
	if err != nil {
		return nil, err
	}
	return l.Album(ctx, id)
}

func (l *Lib) UnshareAlbum(ctx context.Context, id, email string) error {
	// Leaving on your own: the real id, not "me" (Immich 4.0 no longer takes "me" in this path).
	var me struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	}
	if err := l.call(ctx, http.MethodGet, "/users/me", nil, &me, "read your account", false); err != nil {
		return err
	}
	uid := me.ID
	if !strings.EqualFold(me.Email, strings.TrimSpace(email)) {
		var err error
		if uid, err = l.userByEmail(ctx, email); err != nil {
			return library.ErrNotFound
		}
	}
	return l.call(ctx, http.MethodDelete, "/albums/"+url.PathEscape(l.src(library.KindAlbum, id))+"/user/"+url.PathEscape(uid), nil, nil, "take them off the album", true)
}

// ---- people ----

func (l *Lib) People(ctx context.Context, q library.PeopleQuery) (*library.People, error) {
	if q.Page <= 0 {
		q.Page = 1
	}
	if q.Size <= 0 || q.Size > 1000 {
		q.Size = 100
	}
	var in struct {
		People      []iPerson `json:"people"`
		HasNextPage bool      `json:"hasNextPage"`
		Total       int       `json:"total"`
	}
	path := fmt.Sprintf("/people?size=%d&page=%d&withHidden=%t", q.Size, q.Page, q.Hidden)
	if err := l.call(ctx, http.MethodGet, path, nil, &in, "list the people", false); err != nil {
		return nil, err
	}
	out := &library.People{Items: make([]library.Person, 0, len(in.People)), More: in.HasNextPage, Total: in.Total}
	for _, p := range in.People {
		out.Items = append(out.Items, l.person(p))
	}
	return out, nil
}

func (l *Lib) Person(ctx context.Context, id string) (*library.Person, error) {
	var p iPerson
	if err := l.call(ctx, http.MethodGet, "/people/"+url.PathEscape(l.src(library.KindPerson, id)), nil, &p, "open the person", true); err != nil {
		return nil, err
	}
	out := l.person(p)
	return &out, nil
}

func (l *Lib) RenamePerson(ctx context.Context, id, name string) (*library.Person, error) {
	var p iPerson
	if err := l.call(ctx, http.MethodPut, "/people/"+url.PathEscape(l.src(library.KindPerson, id)), map[string]any{"name": name}, &p, "name the person", true); err != nil {
		return nil, err
	}
	out := l.person(p)
	return &out, nil
}

var _ library.PeopleEditor = (*Lib)(nil)

// UpdatePerson names, hides or shows a person, or sets their birthday (PUT /people/{id}).
func (l *Lib) UpdatePerson(ctx context.Context, id string, p library.PersonPatch) (*library.Person, error) {
	body := map[string]any{}
	if p.Name != nil {
		body["name"] = strings.TrimSpace(*p.Name)
	}
	if p.Hidden != nil {
		body["isHidden"] = *p.Hidden
	}
	if p.BirthDate != nil {
		if *p.BirthDate == "" {
			body["birthDate"] = nil
		} else {
			body["birthDate"] = *p.BirthDate
		}
	}
	if p.CoverAssetID != nil && *p.CoverAssetID != "" {
		body["featureFaceAssetId"] = l.src(library.KindAsset, *p.CoverAssetID)
	}
	var out iPerson
	if err := l.call(ctx, http.MethodPut, "/people/"+url.PathEscape(l.src(library.KindPerson, id)), body, &out, "change the person", true); err != nil {
		return nil, err
	}
	v := l.person(out)
	return &v, nil
}

// MergePeople merges people into one (POST /people/{id}/merge).
func (l *Lib) MergePeople(ctx context.Context, into string, ids []string) (*library.Person, error) {
	var res []struct {
		ID      string `json:"id"`
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := l.call(ctx, http.MethodPost, "/people/"+url.PathEscape(l.src(library.KindPerson, into))+"/merge",
		map[string]any{"ids": l.srcs(library.KindPerson, ids)}, &res, "merge the people", true); err != nil {
		return nil, err
	}
	for _, r := range res {
		if !r.Success {
			return nil, library.Errorf(library.ErrInvalid, "Immich couldn't merge a person: "+r.Error)
		}
	}
	return l.Person(ctx, into)
}

// ---- shared links ----

func (l *Lib) SharedLinks(ctx context.Context) ([]library.SharedLink, error) {
	var in []iLink
	if err := l.call(ctx, http.MethodGet, "/shared-links", nil, &in, "list your shared links", false); err != nil {
		return nil, err
	}
	out := make([]library.SharedLink, 0, len(in))
	for _, s := range in {
		out = append(out, l.link(s))
	}
	return out, nil
}

func (l *Lib) CreateSharedLink(ctx context.Context, in library.SharedLinkInput) (*library.SharedLink, error) {
	if l.c.Public == "" {
		// a link nobody outside could open: the feature says what to set up first
		return nil, library.Errorf(library.ErrNotSupported, "Shared links need Immich's public address (IMMICH_PUBLIC_URL on the server)")
	}
	body := map[string]any{"description": in.Label, "allowDownload": in.AllowDownload, "allowUpload": false, "showMetadata": in.ShowMetadata, "password": nil, "expiresAt": nil}
	if in.Password != "" {
		body["password"] = in.Password
	}
	if t := immichTime(in.ExpiresAt); t != "" {
		body["expiresAt"] = t
	}
	switch {
	case in.AlbumID != "":
		body["type"], body["albumId"] = "ALBUM", l.src(library.KindAlbum, in.AlbumID)
	case len(in.IDs) > 0:
		body["type"], body["assetIds"] = "INDIVIDUAL", l.srcs(library.KindAsset, in.IDs)
	default:
		return nil, library.Errorf(library.ErrInvalid, "choose an album or photos to share")
	}
	var s iLink
	if err := l.call(ctx, http.MethodPost, "/shared-links", body, &s, "make the link", false); err != nil {
		return nil, err
	}
	out := l.link(s)
	return &out, nil
}

func (l *Lib) DeleteSharedLink(ctx context.Context, id string) error {
	return l.call(ctx, http.MethodDelete, "/shared-links/"+url.PathEscape(l.src(library.KindLink, id)), nil, nil, "revoke the link", true)
}

var _ library.Library = (*Lib)(nil)

// ---- faces one by one (GET/POST/PUT/DELETE /faces) ----

var _ library.FaceEditor = (*Lib)(nil)

type iAssetFace struct {
	ID          string   `json:"id"`
	ImageWidth  float64  `json:"imageWidth"`
	ImageHeight float64  `json:"imageHeight"`
	X1          float64  `json:"boundingBoxX1"`
	Y1          float64  `json:"boundingBoxY1"`
	X2          float64  `json:"boundingBoxX2"`
	Y2          float64  `json:"boundingBoxY2"`
	SourceType  string   `json:"sourceType"`
	Person      *iPerson `json:"person"`
}

func (l *Lib) face(f iAssetFace) library.Face {
	out := library.Face{ID: f.ID, Manual: f.SourceType == "manual"}
	if f.ImageWidth > 0 && f.ImageHeight > 0 {
		out.Box = [4]float64{f.X1 / f.ImageWidth, f.Y1 / f.ImageHeight, f.X2 / f.ImageWidth, f.Y2 / f.ImageHeight}
	}
	if f.Person != nil {
		out.PersonID, out.PersonName = l.pub(library.KindPerson, f.Person.ID), f.Person.Name
	}
	return out
}

// AssetFaces are the faces Immich has on a photo.
func (l *Lib) AssetFaces(ctx context.Context, assetID string) ([]library.Face, error) {
	var in []iAssetFace
	if err := l.call(ctx, http.MethodGet, "/faces?id="+url.QueryEscape(l.src(library.KindAsset, assetID)), nil, &in, "read the faces in a photo", true); err != nil {
		return nil, err
	}
	out := make([]library.Face, 0, len(in))
	for _, f := range in {
		out = append(out, l.face(f))
	}
	return out, nil
}

// SetFacePerson moves a face to a person (PUT /faces/{personId} {"id": faceId}:
// the path is the person, the body the face). Immich keeps
// every face on someone: "nobody" isn't possible there (remove the face).
func (l *Lib) SetFacePerson(ctx context.Context, faceID, personID string) (*library.Face, error) {
	if personID == "" {
		return nil, library.Errorf(library.ErrNotSupported, "Immich can't leave a face on nobody: remove the face instead")
	}
	if err := l.call(ctx, http.MethodPut, "/faces/"+url.PathEscape(l.src(library.KindPerson, personID)), map[string]any{"id": faceID}, nil, "move the face", true); err != nil {
		return nil, err
	}
	p, err := l.Person(ctx, personID)
	if err != nil {
		return nil, err
	}
	return &library.Face{ID: faceID, PersonID: personID, PersonName: p.Name, Manual: true}, nil
}

// AddFace draws a face of a person on a photo (POST /faces, in the photo's pixels).
func (l *Lib) AddFace(ctx context.Context, assetID string, box [4]float64, personID string) (*library.Face, error) {
	if personID == "" {
		return nil, library.Errorf(library.ErrInvalid, "Immich needs the person of a face drawn by hand")
	}
	a, err := l.Asset(ctx, assetID)
	if err != nil {
		return nil, err
	}
	w, h := a.Width, a.Height
	if w <= 0 || h <= 0 {
		w, h = 10000, 10000
	}
	body := map[string]any{
		"assetId": l.src(library.KindAsset, assetID), "personId": l.src(library.KindPerson, personID),
		"imageWidth": w, "imageHeight": h,
		"x": int(box[0] * float64(w)), "y": int(box[1] * float64(h)),
		"width": max(1, int((box[2]-box[0])*float64(w))), "height": max(1, int((box[3]-box[1])*float64(h))),
	}
	if err := l.call(ctx, http.MethodPost, "/faces", body, nil, "add the face", true); err != nil {
		return nil, err
	}
	// the new face: the one of that person whose box is closest to the one drawn
	faces, err := l.AssetFaces(ctx, assetID)
	if err != nil {
		return nil, err
	}
	var best *library.Face
	bestD := 1e9
	for i := range faces {
		f := &faces[i]
		if f.PersonID != personID {
			continue
		}
		d := 0.0
		for k := range 4 {
			d += (f.Box[k] - box[k]) * (f.Box[k] - box[k])
		}
		if d < bestD {
			best, bestD = f, d
		}
	}
	if best == nil {
		return &library.Face{Box: box, PersonID: personID, Manual: true}, nil
	}
	return best, nil
}

// RemoveFace takes a face away (DELETE /faces/{id}; Immich keeps it as deleted, so it isn't found again).
func (l *Lib) RemoveFace(ctx context.Context, faceID string) error {
	return l.call(ctx, http.MethodDelete, "/faces/"+url.PathEscape(faceID), map[string]any{"force": false}, nil, "remove the face", true)
}

// CreatePerson is a new person (POST /people).
func (l *Lib) CreatePerson(ctx context.Context, name string) (*library.Person, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, library.Errorf(library.ErrInvalid, "a new person needs a name")
	}
	var p iPerson
	if err := l.call(ctx, http.MethodPost, "/people", map[string]any{"name": name}, &p, "make the person", false); err != nil {
		return nil, err
	}
	out := l.person(p)
	return &out, nil
}

// ---- duplicates (GET /duplicates, POST /duplicates/resolve) ----

var _ library.Deduper = (*Lib)(nil)

// Duplicates are the groups Immich's duplicate detection found.
func (l *Lib) Duplicates(ctx context.Context) ([]library.DuplicateGroup, error) {
	var in []struct {
		DuplicateID string   `json:"duplicateId"`
		Assets      []iAsset `json:"assets"`
	}
	if err := l.call(ctx, http.MethodGet, "/duplicates", nil, &in, "list the duplicates", false); err != nil {
		return nil, err
	}
	out := make([]library.DuplicateGroup, 0, len(in))
	for _, g := range in {
		if len(g.Assets) < 2 {
			continue
		}
		grp := library.DuplicateGroup{ID: g.DuplicateID, Assets: l.assets(g.Assets)}
		sort.SliceStable(grp.Assets, func(i, j int) bool {
			a, b := grp.Assets[i], grp.Assets[j]
			if a.Width*a.Height != b.Width*b.Height {
				return a.Width*a.Height > b.Width*b.Height
			}
			return a.Size > b.Size
		})
		out = append(out, grp)
	}
	return out, nil
}

// ResolveDuplicates keeps some photos of a group and trashes the others (POST /duplicates/resolve).
func (l *Lib) ResolveDuplicates(ctx context.Context, groupID string, keep, trash []string) error {
	var res []struct {
		ID      string `json:"id"`
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	body := map[string]any{"groups": []map[string]any{{
		"duplicateId": groupID, "keepAssetIds": l.srcs(library.KindAsset, keep), "trashAssetIds": l.srcs(library.KindAsset, trash),
	}}}
	if err := l.call(ctx, http.MethodPost, "/duplicates/resolve", body, &res, "resolve the duplicates", true); err != nil {
		return err
	}
	for _, r := range res {
		if !r.Success {
			return library.Errorf(library.ErrInvalid, "Immich couldn't resolve the duplicates: "+r.Error)
		}
	}
	return nil
}
