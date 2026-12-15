package native

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/geonames"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// Features: what the Pocket library does today. Smart search, faces and text
// in photos come with the ML add-on, each switched on by itself (ml.go);
// shared links need the secret key and an address (links.go), the viewer's
// reversible edits libvips (edits.go).
func (l *Lib) Features(ctx context.Context) (library.Features, error) {
	f := library.Features{Contract: core.PhotosContract, Driver: library.DriverNative, Features: map[string]library.Feature{
		core.PhotoFeatureSmartSearch: l.s.mlFeature(ctx, jobEmbed),
		core.PhotoFeatureFaces:       l.s.mlFeature(ctx, jobFaces),
		core.PhotoFeatureOCR:         l.s.mlFeature(ctx, jobOCR),
		core.PhotoFeatureMemories:    {Status: core.PhotoFeatureOK},
		core.PhotoFeatureMap:         {Status: core.PhotoFeatureOK},
		core.PhotoFeatureSharedLinks: errFeature(l.s.linksOn()),
		core.PhotoFeatureViewerEdits: errFeature(l.s.canEdit()),
		core.PhotoFeatureStacks:      {Status: core.PhotoFeatureOK},
		core.PhotoFeaturePhoneBackup: {Status: core.PhotoFeatureOK, Reason: "Phone backup through the WebDAV inbox"},
		core.PhotoFeatureTrash:       {Status: core.PhotoFeatureOK},
	}}
	return f, nil
}

// errFeature is a feature that works unless err says why not.
func errFeature(err error) library.Feature {
	switch {
	case err == nil:
		return library.Feature{Status: core.PhotoFeatureOK}
	case errors.Is(err, library.ErrUnavailable):
		return library.Feature{Status: core.PhotoFeatureUnavailable, Reason: err.Error()}
	}
	return library.Feature{Status: core.PhotoFeatureUnsupported, Reason: err.Error()}
}

func (l *Lib) Stats(ctx context.Context) (*library.Stats, error) {
	var st library.Stats
	err := l.s.qr(ctx, `SELECT COALESCE(SUM(kind='image'),0), COALESCE(SUM(kind='video'),0) FROM native_assets a
		WHERE a.owner_id=? AND a.trashed_at IS NULL AND a.archived=0 AND a.locked=0 AND a.live_of IS NULL AND a.status<>'new'`, l.u.ID).Scan(&st.Images, &st.Videos)
	st.Total = st.Images + st.Videos
	return &st, err
}

// where builds the filter of a query: the clause and its arguments.
func (l *Lib) where(ctx context.Context, q library.Query) (string, []any) {
	return l.whereText(ctx, q, true)
}

// whereText is where, with the words left out when withText is false (smart
// search matches them itself); the other rules stay as for a text search.
func (l *Lib) whereText(ctx context.Context, q library.Query, withText bool) (string, []any) {
	var w []string
	var args []any
	if q.Locked {
		if !VaultUnlocked(ctx) {
			return `0`, nil
		}
		w = append(w, `a.owner_id=? AND a.locked=1 AND a.trashed_at IS NULL`)
		args = append(args, l.u.ID)
	} else {
		w = append(w, `a.locked=0`)
		switch {
		case q.AlbumID != "":
			w = append(w, `a.id IN (SELECT asset_id FROM native_album_assets WHERE album_id=?) AND EXISTS (SELECT 1 FROM native_albums al
				WHERE al.id=? AND (al.owner_id=? OR EXISTS (SELECT 1 FROM native_album_members m WHERE m.album_id=al.id AND m.user_id=?)))`)
			args = append(args, q.AlbumID, q.AlbumID, l.u.ID, l.u.ID)
		case q.PartnerEmail != "":
			w = append(w, `a.owner_id = (SELECT p.owner_id FROM native_partners p JOIN users u ON u.id=p.owner_id WHERE p.partner_id=? AND lower(u.email)=lower(?)) AND a.archived=0`)
			args = append(args, l.u.ID, strings.TrimSpace(q.PartnerEmail))
		default:
			partners := []int64(nil)
			if !q.Trashed && q.Archived == nil && q.PersonID == "" {
				partners = l.s.timelinePartners(ctx, l.u.ID)
			}
			if len(partners) > 0 {
				qs := strings.Repeat(",?", len(partners))
				w = append(w, `a.owner_id IN (?`+qs+`)`)
				args = append(args, l.u.ID)
				for _, pid := range partners {
					args = append(args, pid)
				}
				// partner libraries never leak their archived photos into a shared timeline
				if q.City != "" || q.Text != "" {
					w = append(w, `(a.owner_id=? OR a.archived=0)`)
					args = append(args, l.u.ID)
				}
			} else {
				w = append(w, `a.owner_id=?`)
				args = append(args, l.u.ID)
			}
		}
	}
	w = append(w, `a.live_of IS NULL AND a.status<>'new'`)
	// a stack shows as its primary photo
	w = append(w, `(a.stack_id IS NULL OR a.id = (SELECT primary_id FROM native_stacks WHERE id=a.stack_id))`)
	if !q.Locked {
		if q.Trashed {
			w = append(w, `a.trashed_at IS NOT NULL`)
		} else {
			w = append(w, `a.trashed_at IS NULL`)
		}
		if !q.Trashed && q.PartnerEmail == "" {
			switch {
			case q.Archived != nil:
				w = append(w, `a.archived=?`)
				args = append(args, *q.Archived)
			case q.AlbumID == "" && q.PersonID == "" && len(q.PersonIDs) == 0 && q.City == "" && q.Country == "" && q.State == "" && q.Make == "" && q.Model == "" && q.RatingMin == 0 && q.Text == "":
				w = append(w, `a.archived=0`)
			}
		}
	}
	if q.Kind == "image" || q.Kind == "video" {
		w = append(w, `a.kind=?`)
		args = append(args, q.Kind)
	}
	if q.Favorite != nil {
		w = append(w, `a.favorite=?`)
		args = append(args, *q.Favorite)
	}
	if q.PersonID != "" {
		w = append(w, `EXISTS (SELECT 1 FROM native_faces f WHERE f.asset_id=a.id AND f.person_id=?)`)
		args = append(args, q.PersonID)
	}
	for _, pid := range q.PersonIDs {
		if pid != "" {
			w = append(w, `EXISTS (SELECT 1 FROM native_faces f WHERE f.asset_id=a.id AND f.person_id=?)`)
			args = append(args, pid)
		}
	}
	if q.City != "" {
		w = append(w, `a.city=?`)
		args = append(args, q.City)
	}
	if q.State != "" {
		w = append(w, `lower(a.state)=lower(?)`)
		args = append(args, strings.TrimSpace(q.State))
	}
	if q.Country != "" {
		w = append(w, `lower(a.country)=lower(?)`)
		args = append(args, strings.TrimSpace(q.Country))
	}
	if q.Make != "" {
		w = append(w, `lower(a.make) LIKE '%' || lower(?) || '%'`)
		args = append(args, strings.TrimSpace(q.Make))
	}
	if q.Model != "" {
		w = append(w, `lower(a.model) LIKE '%' || lower(?) || '%'`)
		args = append(args, strings.TrimSpace(q.Model))
	}
	if q.RatingMin > 0 {
		w = append(w, `a.rating>=?`)
		args = append(args, q.RatingMin)
	}
	for _, c := range []struct{ v, op string }{{q.From, ">="}, {q.Until, "<="}, {q.Before, "<"}} {
		if c.v == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, c.v); err == nil {
			w = append(w, `a.sort_at `+c.op+` ?`)
			args = append(args, clockString(t))
		} else if t, err := time.Parse("2006-01-02", c.v); err == nil {
			w = append(w, `a.sort_at `+c.op+` ?`)
			args = append(args, clockString(t))
		}
	}
	if t := strings.TrimSpace(q.Text); t != "" && withText {
		switch q.Match {
		case "ocr": // the text the ML add-on read in the photos
			if expr := ftsQuery(t, ""); expr != "" {
				w = append(w, `a.id IN (SELECT asset_id FROM native_ocr WHERE native_ocr MATCH ?)`)
				args = append(args, "text : ("+expr+")")
			} else {
				w = append(w, `0`)
			}
		default: // metadata, filename, and smart without ML: file name, place, camera, description, album, people
			col := ""
			if q.Match == "filename" {
				col = "name"
			}
			if expr := ftsQuery(t, col); expr != "" {
				w = append(w, `a.id IN (SELECT i.asset_id FROM native_search s JOIN native_search_ids i ON i.n = s.rowid WHERE native_search MATCH ?)`)
				args = append(args, expr)
			} else {
				w = append(w, `0`)
			}
		}
	}
	return strings.Join(w, " AND "), args
}

// ftsQuery turns what a person typed into an FTS5 query: every word must be
// there, each as the start of a word ("lond" finds London), the words of a
// file name kept together ("IMG_1234"). col limits it to one column.
func ftsQuery(text, col string) string {
	var parts []string
	for _, f := range strings.Fields(text) {
		f = strings.ReplaceAll(f, `"`, " ")
		if !strings.ContainsFunc(f, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			continue
		}
		p := `"` + f + `"*`
		if col != "" {
			p = col + " : " + p
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, " AND ")
}

func (l *Lib) Timeline(ctx context.Context, q library.Query) ([]library.Bucket, error) {
	where, args := l.where(ctx, q)
	views, rev, cache := l.s.viewsFor(ctx, where)
	// words search native_search, which native_rev doesn't follow: counted each time
	if !cache || strings.TrimSpace(q.Text) != "" {
		m, err := l.monthCounts(ctx, where, args, nil)
		return m.buckets(), err
	}
	key := viewKey(where, args)
	old, ok := views.getMonths(key)
	switch {
	case ok && old.rev == rev:
		return old.buckets(), nil
	case ok && old.rev < rev && views == &l.s.views: // (a person's: face changes aren't logged by month)
		if months, all := l.s.changedMonths(ctx, old.rev, rev); !all {
			m, err := l.monthCounts(ctx, where, args, months)
			if err != nil {
				return nil, err
			}
			counts := maps.Clone(old.counts)
			for _, k := range months {
				delete(counts, k)
			}
			maps.Copy(counts, m.counts)
			m = monthCounts{rev: rev, counts: counts}
			views.putMonths(key, m)
			return m.buckets(), nil
		}
	}
	m, err := l.monthCounts(ctx, where, args, nil)
	if err != nil {
		return nil, err
	}
	m.rev = rev
	views.putMonths(key, m)
	return m.buckets(), nil
}

// monthCounts counts the photos of each month the filter lets through: of
// the months given, or of all (nil).
func (l *Lib) monthCounts(ctx context.Context, where string, args []any, months []string) (monthCounts, error) {
	m := monthCounts{counts: map[string]int{}}
	if months != nil {
		if len(months) == 0 {
			return m, nil
		}
		where += ` AND substr(a.sort_at,1,7) IN (?` + strings.Repeat(",?", len(months)-1) + `)`
		args = slices.Clone(args)
		for _, k := range months {
			args = append(args, k)
		}
	}
	rows, err := l.s.r.QueryContext(ctx, `SELECT substr(a.sort_at,1,7) m, COUNT(1) FROM native_assets a WHERE `+where+` GROUP BY m`, args...)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return m, err
		}
		m.counts[k] = n
	}
	return m, rows.Err()
}

type cursor struct {
	At string `json:"a,omitempty"`
	ID string `json:"i,omitempty"`
	O  int    `json:"o,omitempty"` // smart search: the place in the ranking
}

// smartMax is how many photos a smart search ranks (the closest first).
const smartMax = 1000

func (l *Lib) Search(ctx context.Context, q library.Query) (*library.Page, error) {
	if t := strings.TrimSpace(q.Text); t != "" && q.Match == "smart" && q.Order != "random" {
		// without the ML add-on (off, or away now) this is the metadata search below
		where, args := l.whereText(ctx, q, false)
		among := func() ([]string, error) { return l.s.visibleIDs(ctx, where, args) }
		if cands, ok := l.s.smartCandidates(ctx, t, smartMax, among); ok {
			// then what the metadata search finds (a person's or a place's name), after the pictures that show it
			return l.smartSearch(ctx, q, append(cands, l.s.metadataCandidates(ctx, t, where, args, cands)...))
		}
	}
	where, args := l.where(ctx, q)
	col := "a.sort_at"
	if q.Sort == "added" {
		col = "a.added_at"
	}
	dir, cmp := "DESC", "<"
	if q.Order == "asc" {
		dir, cmp = "ASC", ">"
	}
	if q.Order == "random" {
		return l.random(ctx, where, args, q)
	}
	if q.Cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		var c cursor
		if err != nil || json.Unmarshal(b, &c) != nil {
			return nil, library.Errorf(library.ErrInvalid, "invalid cursor")
		}
		where += fmt.Sprintf(` AND (%s %s ? OR (%s = ? AND a.id %s ?))`, col, cmp, col, cmp)
		args = append(args, c.At, c.At, c.ID)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)
	rows, err := l.s.r.QueryContext(ctx, `SELECT `+rowCols+` FROM native_assets a WHERE `+where+
		fmt.Sprintf(` ORDER BY %s %s, a.id %s LIMIT %d`, col, dir, dir, limit+1), args...)
	if err != nil {
		return nil, err
	}
	var list []*row
	for rows.Next() {
		a, err := scanRow(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, a)
	}
	rows.Close()
	page := &library.Page{Items: []library.Asset{}}
	if len(list) > limit {
		last := list[limit-1]
		at := last.SortAt
		if q.Sort == "added" {
			at = last.AddedAt
		}
		b, _ := json.Marshal(cursor{At: at, ID: last.ID})
		page.Next = base64.RawURLEncoding.EncodeToString(b)
		list = list[:limit]
	}
	for _, a := range list {
		var people []library.PersonRef
		if q.Details {
			people = l.s.peopleOn(ctx, a.ID)
		}
		page.Items = append(page.Items, a.toAsset(q.Details, people))
	}
	return page, nil
}

// visibleIDs are the photos a filter lets through (the person's own, or an
// album they are in, and the query's other rules): what smart search ranks.
// Kept until the catalog changes (a list of IDs, shared: not to be changed).
func (s *Service) visibleIDs(ctx context.Context, where string, args []any) ([]string, error) {
	views, rev, cache := s.viewsFor(ctx, where)
	key := viewKey(where, args)
	if cache {
		if ids, ok := views.getVisible(rev, key); ok {
			return ids, nil
		}
	}
	ids, err := s.visibleNow(ctx, where, args)
	if err == nil && cache {
		views.putVisible(rev, key, ids)
	}
	return ids, err
}

func (s *Service) visibleNow(ctx context.Context, where string, args []any) ([]string, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT a.id FROM native_assets a WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// metadataCandidates are the photos the filter lets through whose file name,
// place, camera, description, albums or people match the words (the metadata
// search), less those already in have.
func (s *Service) metadataCandidates(ctx context.Context, text, where string, args []any, have []scored) []scored {
	expr := ftsQuery(text, "")
	if expr == "" {
		return nil
	}
	seen := make(map[string]bool, len(have))
	for _, c := range have {
		seen[c.id] = true
	}
	a := append(append([]any{}, args...), expr, smartMax)
	rows, err := s.r.QueryContext(ctx, `SELECT a.id FROM native_assets a WHERE `+where+`
		AND a.id IN (SELECT i.asset_id FROM native_search x JOIN native_search_ids i ON i.n = x.rowid WHERE native_search MATCH ?) LIMIT ?`, a...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []scored
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && !seen[id] {
			seen[id] = true
			out = append(out, scored{id: id, score: -1})
		}
	}
	return out
}

// smartSearch is a page of the photos closest to the words that pass the
// query's other filters (and the person's access), closest first.
func (l *Lib) smartSearch(ctx context.Context, q library.Query, cands []scored) (*library.Page, error) {
	off := 0
	if q.Cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		var c cursor
		if err != nil || json.Unmarshal(b, &c) != nil || c.O < 0 {
			return nil, library.Errorf(library.ErrInvalid, "invalid cursor")
		}
		off = c.O
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)
	where, args := l.whereText(ctx, q, false)
	found := map[string]*row{}
	for i := 0; i < len(cands); i += 500 {
		chunk := cands[i:min(len(cands), i+500)]
		a := append([]any{}, args...)
		for _, c := range chunk {
			a = append(a, c.id)
		}
		rows, err := l.s.r.QueryContext(ctx, `SELECT `+rowCols+` FROM native_assets a WHERE `+where+` AND a.id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, a...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			r, err := scanRow(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			found[r.ID] = r
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	var list []*row
	for _, c := range cands {
		if r := found[c.id]; r != nil {
			list = append(list, r)
		}
	}
	page := &library.Page{Items: []library.Asset{}}
	if off >= len(list) {
		return page, nil
	}
	end := min(len(list), off+limit)
	if end < len(list) {
		b, _ := json.Marshal(cursor{O: end})
		page.Next = base64.RawURLEncoding.EncodeToString(b)
	}
	for _, a := range list[off:end] {
		var people []library.PersonRef
		if q.Details {
			people = l.s.peopleOn(ctx, a.ID)
		}
		page.Items = append(page.Items, a.toAsset(q.Details, people))
	}
	return page, nil
}

// random is a page of photos picked at random (no cursor: every call is a new pick).
func (l *Lib) random(ctx context.Context, where string, args []any, q library.Query) (*library.Page, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)
	rows, err := l.s.r.QueryContext(ctx, `SELECT `+rowCols+` FROM native_assets a WHERE `+where+fmt.Sprintf(` ORDER BY random() LIMIT %d`, limit), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := &library.Page{Items: []library.Asset{}}
	for rows.Next() {
		a, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		var people []library.PersonRef
		if q.Details {
			people = l.s.peopleOn(ctx, a.ID)
		}
		page.Items = append(page.Items, a.toAsset(q.Details, people))
	}
	return page, rows.Err()
}

func (l *Lib) Map(ctx context.Context) ([]library.Marker, error) {
	rows, err := l.s.r.QueryContext(ctx, `SELECT a.id, a.lat, a.lon, a.city, a.state, a.country FROM native_assets a
		WHERE a.owner_id=? AND a.lat IS NOT NULL AND a.trashed_at IS NULL AND a.archived=0 AND a.locked=0 AND a.live_of IS NULL ORDER BY a.sort_at DESC`, l.u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []library.Marker{}
	for rows.Next() {
		var m library.Marker
		if err := rows.Scan(&m.ID, &m.Lat, &m.Lon, &m.City, &m.State, &m.Country); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Memories are "on this day": the photos of this day in earlier years.
func (l *Lib) Memories(ctx context.Context, on string) ([]library.Memory, error) {
	day, err := time.Parse("2006-01-02", on)
	if err != nil {
		day = l.s.now().In(l.s.tz)
	}
	rows, err := l.s.r.QueryContext(ctx, `SELECT `+rowCols+` FROM native_assets a WHERE a.owner_id=? AND substr(a.sort_at,6,5)=?
		AND substr(a.sort_at,1,4) < ? AND a.trashed_at IS NULL AND a.archived=0 AND a.locked=0 AND a.live_of IS NULL AND a.status<>'new'
		ORDER BY a.sort_at DESC LIMIT 500`, l.u.ID, day.Format("01-02"), day.Format("2006"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byYear := map[int]*library.Memory{}
	var years []int
	for rows.Next() {
		a, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		y, _ := strconv.Atoi(a.SortAt[:4])
		m, ok := byYear[y]
		if !ok {
			m = &library.Memory{ID: fmt.Sprintf("native-%s-%d", day.Format("01-02"), y), Kind: "on_this_day", At: day.Format("2006-01-02"), Year: y,
				Title: fmt.Sprintf("%d years ago", day.Year()-y)}
			if day.Year()-y == 1 {
				m.Title = "1 year ago"
			}
			byYear[y] = m
			years = append(years, y)
		}
		m.Assets = append(m.Assets, a.toAsset(false, nil))
	}
	out := []library.Memory{}
	for _, y := range years {
		out = append(out, *byYear[y])
	}
	return out, rows.Err()
}

// ReverseGeocode names a place offline (GeoNames, in the app): nothing is sent anywhere.
func (l *Lib) ReverseGeocode(ctx context.Context, lat, lon float64) (*library.Place, error) {
	p, ok := geonames.Lookup(lat, lon)
	if !ok {
		return nil, library.ErrNotFound
	}
	return &library.Place{City: p.City, State: p.State, Country: p.Country, Lat: &lat, Lon: &lon}, nil
}

func (l *Lib) Asset(ctx context.Context, id string) (*library.Asset, error) {
	a, err := l.asset(ctx, id)
	if err != nil {
		return nil, err
	}
	out := a.toAsset(true, l.s.peopleOn(ctx, a.ID))
	return &out, nil
}

func (l *Lib) UpdateAsset(ctx context.Context, id string, p library.Patch) (*library.Asset, error) {
	if err := l.UpdateAssets(ctx, []string{id}, p); err != nil {
		return nil, err
	}
	return l.Asset(ctx, id)
}

func (l *Lib) UpdateAssets(ctx context.Context, ids []string, p library.Patch) error {
	var set []string
	var args []any
	if p.Favorite != nil {
		set, args = append(set, "favorite=?"), append(args, *p.Favorite)
	}
	if p.Archived != nil {
		set, args = append(set, "archived=?"), append(args, *p.Archived)
	}
	if p.Description != nil {
		d := *p.Description
		if len(d) > 2000 {
			return library.Errorf(library.ErrInvalid, "the description is too long")
		}
		set, args = append(set, "description=?"), append(args, d)
	}
	if p.Rating != nil {
		if *p.Rating < 0 || *p.Rating > 5 {
			return library.Errorf(library.ErrInvalid, "a rating is 1 to 5 (0 clears it)")
		}
		set, args = append(set, "rating=?"), append(args, *p.Rating)
	}
	if p.TakenAt != nil {
		raw := strings.TrimSpace(*p.TakenAt)
		if raw == "" {
			return library.Errorf(library.ErrInvalid, "taken_at cannot be empty")
		}
		var localStr, isoStr string
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			localStr = clockString(t)
			isoStr = t.UTC().Format(time.RFC3339)
		} else if t, err := time.Parse("2006-01-02T15:04:05", raw); err == nil {
			localStr = t.Format("2006-01-02T15:04:05")
			isoStr = ""
		} else {
			return library.Errorf(library.ErrInvalid, "taken_at must be RFC 3339 or YYYY-MM-DDTHH:MM:SS")
		}
		set = append(set, "taken_local=?", "taken=?", "sort_at=?")
		args = append(args, localStr, isoStr, localStr)
	}
	if p.ClearLocation {
		set = append(set, "lat=NULL", "lon=NULL", "city=''", "state=''", "country=''")
	} else if p.Lat != nil && p.Lon != nil {
		lat, lon := *p.Lat, *p.Lon
		if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
			return library.Errorf(library.ErrInvalid, "invalid latitude or longitude")
		}
		var city, state, country string
		if place, ok := geonames.Lookup(lat, lon); ok {
			city, state, country = place.City, place.State, place.Country
		}
		set = append(set, "lat=?", "lon=?", "city=?", "state=?", "country=?")
		args = append(args, lat, lon, city, state, country)
	}
	if len(set) == 0 {
		return nil
	}
	for _, id := range l.s.resolve(ctx, ids) {
		if _, err := l.own(ctx, id); err != nil {
			return err
		}
		if _, err := l.s.w.ExecContext(ctx, `UPDATE native_assets SET `+strings.Join(set, ", ")+` WHERE id=? AND owner_id=?`, append(args, id, l.u.ID)...); err != nil {
			return err
		}
		if p.Archived != nil {
			_, _ = l.s.w.ExecContext(ctx, `UPDATE native_assets SET archived=? WHERE live_of=?`, *p.Archived, id)
		}
	}
	return nil
}

func (l *Lib) Trash(ctx context.Context, ids []string, force bool) error {
	ids = l.s.resolve(ctx, ids)
	for _, id := range ids {
		if _, err := l.own(ctx, id); err != nil {
			return err
		}
	}
	if force {
		_, err := l.s.purge(ctx, ids)
		return err
	}
	now := l.s.stamp()
	for _, id := range ids {
		if _, err := l.s.w.ExecContext(ctx, `UPDATE native_assets SET trashed_at=? WHERE (id=? OR live_of=?) AND owner_id=? AND trashed_at IS NULL`, now, id, id, l.u.ID); err != nil {
			return err
		}
	}
	return nil
}

func (l *Lib) Restore(ctx context.Context, ids []string) error {
	for _, id := range l.s.resolve(ctx, ids) {
		if _, err := l.own(ctx, id); err != nil {
			return err
		}
		if _, err := l.s.w.ExecContext(ctx, `UPDATE native_assets SET trashed_at=NULL WHERE (id=? OR live_of=?) AND owner_id=?`, id, id, l.u.ID); err != nil {
			return err
		}
	}
	return nil
}

// Media opens a file of an asset: the original, a picture, or a video a browser plays.
func (l *Lib) Media(ctx context.Context, id string, kind library.MediaKind, o library.MediaOptions) (*library.Media, error) {
	a, err := l.asset(ctx, id)
	if err != nil {
		return nil, err
	}
	return l.s.media(ctx, a, kind, o.Edited)
}

// VideoState says whether a video plays in a browser yet: until its playable
// copy is made (an HEVC or HDR video, a QuickTime file) the original is what
// a player gets, and many browsers can't play that.
func (l *Lib) VideoState(ctx context.Context, id string) (*library.VideoState, error) {
	a, err := l.asset(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.Kind != "video" {
		return nil, library.Errorf(library.ErrNotFound, "not a video")
	}
	return l.s.videoState(ctx, a), nil
}

func (s *Service) videoState(ctx context.Context, a *row) *library.VideoState {
	if a.VideoAt != "" {
		return &library.VideoState{State: "ready"}
	}
	if s.tools.ffmpeg == "" || s.tools.ffprobe == "" {
		return &library.VideoState{State: "failed", Error: "ffmpeg is not installed on the server"}
	}
	var state, msg string
	err := s.r.QueryRowContext(ctx, `SELECT state, error FROM native_jobs WHERE kind='video' AND asset_id=?`, a.ID).Scan(&state, &msg)
	if err == nil && state == "failed" {
		return &library.VideoState{State: "failed", Error: msg}
	}
	s.hurryVideo(ctx, a.ID)
	return &library.VideoState{State: "preparing", Error: msg}
}

// hurryVideo puts a video's waiting work first (reading it, then making its
// playable copy): someone opened it.
func (s *Service) hurryVideo(ctx context.Context, id string) {
	res, err := s.w.ExecContext(ctx, `UPDATE native_jobs SET run_after='' WHERE asset_id=? AND kind IN ('metadata','video') AND state='queued' AND run_after<>''`, id)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.Kick()
	}
}

// media opens a file of an asset the caller may see: its original, playable
// video or a picture (the edited one when it has edits and edited is true).
func (s *Service) media(ctx context.Context, a *row, kind library.MediaKind, edited bool) (*library.Media, error) {
	var rel, mime, name string
	var err error
	if edited && a.Edited && a.Kind == "image" {
		switch kind {
		case library.MediaThumbnail, library.MediaPreview, library.MediaFullsize:
			if rel, err = s.editedPicture(ctx, a, string(kind)); err != nil {
				return nil, err
			}
			mime = "image/jpeg"
			if kind == library.MediaThumbnail {
				mime = "image/webp"
			}
			return s.openMedia(rel, mime, "", kind)
		}
	}
	switch kind {
	case library.MediaOriginal:
		rel, mime, name = a.Path, a.Mime, a.Name
	case library.MediaVideo:
		if a.Kind != "video" {
			return nil, library.Errorf(library.ErrNotFound, "not a video")
		}
		rel, mime = a.Path, a.Mime
		if a.Encoded != "" {
			rel, mime = a.Encoded, "video/mp4"
		} else if a.VideoAt == "" {
			s.hurryVideo(ctx, a.ID) // not looked at yet: someone is waiting to watch it
		}
		if mime == "video/quicktime" {
			mime = "video/mp4" // browsers play an H.264 QuickTime file when told it is MP4
		}
	case library.MediaThumbnail:
		rel, mime = thumbPath(a.Owner, a.ID, "thumbnail"), "image/webp"
	case library.MediaPreview:
		rel, mime = thumbPath(a.Owner, a.ID, "preview"), "image/jpeg"
	case library.MediaFullsize:
		if a.Kind == "image" && browserImage(a.Mime) {
			rel, mime = a.Path, a.Mime
		} else if a.Kind == "video" {
			rel, mime = thumbPath(a.Owner, a.ID, "preview"), "image/jpeg"
		} else {
			if rel, err = s.fullsize(ctx, a); err != nil {
				return nil, err
			}
			mime = "image/jpeg"
		}
	default:
		return nil, library.Errorf(library.ErrInvalid, "unknown size")
	}
	return s.openMedia(rel, mime, name, kind)
}

func (s *Service) openMedia(rel, mime, name string, kind library.MediaKind) (*library.Media, error) {
	f, err := os.Open(s.abs(rel))
	if errors.Is(err, os.ErrNotExist) {
		if kind == library.MediaThumbnail || kind == library.MediaPreview {
			s.Kick() // its pictures aren't made yet
			return nil, library.Errorf(library.ErrNotFound, "the picture isn't ready yet")
		}
		return nil, library.Errorf(library.ErrNotFound, "the file is missing")
	}
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	h := http.Header{}
	h.Set("Content-Type", mime)
	if name != "" {
		h.Set("Content-Disposition", `inline; filename*=UTF-8''`+urlPathEscape(name))
	}
	return &library.Media{Status: 200, Header: h, Body: f, Content: f, ModTime: st.ModTime()}, nil
}

// fullsize is the full resolution picture of a HEIC or RAW, made once when it is first asked for.
func (s *Service) fullsize(ctx context.Context, a *row) (string, error) {
	rel := thumbPath(a.Owner, a.ID, "fullsize")
	if _, err := os.Stat(s.abs(rel)); err == nil {
		return rel, nil
	}
	select {
	case s.renders <- struct{}{}:
		defer func() { <-s.renders }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	src, cleanup, err := s.still(ctx, a)
	if err != nil {
		return "", library.Errorf(library.ErrUnavailable, "can't show this photo at full size: "+err.Error())
	}
	defer cleanup()
	if err := s.renderTo(ctx, src, s.abs(rel), 16384); err != nil {
		return "", library.Errorf(library.ErrUnavailable, "can't show this photo at full size: "+err.Error())
	}
	return rel, nil
}

func urlPathEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Download is a ZIP of the originals, written while it is sent.
func (l *Lib) Download(ctx context.Context, ids []string) (*library.Media, error) {
	var list []*row
	for _, id := range ids {
		a, err := l.asset(ctx, id)
		if err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return l.s.zipOf(list), nil
}

// zipOf is a ZIP of the originals of assets, written while it is sent.
func (s *Service) zipOf(list []*row) *library.Media { return s.zipNamed(list, nil) }

// zipNamed is zipOf with the entries' names chosen (nil: the files' own).
func (s *Service) zipNamed(list []*row, names []string) *library.Media {
	pr, pw := io.Pipe()
	go func() {
		zw := zip.NewWriter(pw)
		used := map[string]int{}
		var err error
		for i, a := range list {
			name := a.Name
			if names != nil {
				name = names[i]
			}
			own := name
			if n := used[strings.ToLower(own)]; n > 0 {
				name = fmt.Sprintf("%s+%d%s", strings.TrimSuffix(own, path.Ext(own)), n, path.Ext(own))
			}
			used[strings.ToLower(own)]++
			var w io.Writer
			if w, err = zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: parseClock(a.SortAt)}); err != nil {
				break
			}
			var f *os.File
			if f, err = os.Open(s.abs(a.Path)); err != nil {
				break
			}
			_, err = io.Copy(w, f)
			f.Close()
			if err != nil {
				break
			}
		}
		if err == nil {
			err = zw.Close()
		}
		pw.CloseWithError(err)
	}()
	h := http.Header{}
	h.Set("Content-Type", "application/zip")
	return &library.Media{Status: 200, Header: h, Body: pr}
}

func parseClock(s string) time.Time {
	t, _ := time.Parse("2006-01-02T15:04:05", s)
	return t
}

// Stack puts photos on one stack, the first on top (Photo Lab's edited copy on its original).
func (l *Lib) Stack(ctx context.Context, ids []string) (*library.Stack, error) {
	ids = l.s.resolve(ctx, ids)
	if len(ids) < 2 {
		return nil, library.Errorf(library.ErrInvalid, "a stack needs at least two photos")
	}
	for _, id := range ids {
		if _, err := l.own(ctx, id); err != nil {
			return nil, err
		}
	}
	tx, err := l.s.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// photos already on stacks bring their stacks along
	var old []string
	for _, id := range ids {
		var sid sql.NullString
		_ = tx.QueryRowContext(ctx, `SELECT stack_id FROM native_assets WHERE id=?`, id).Scan(&sid)
		if sid.Valid {
			old = append(old, sid.String)
		}
	}
	all := append([]string(nil), ids...)
	for _, sid := range old {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM native_assets WHERE stack_id=?`, sid)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil && !contains(all, id) {
				all = append(all, id)
			}
		}
		rows.Close()
	}
	st := library.Stack{ID: NewID(), PrimaryID: ids[0], IDs: all}
	if _, err := tx.ExecContext(ctx, `INSERT INTO native_stacks(id, owner_id, primary_id, created_at) VALUES(?,?,?,?)`, st.ID, l.u.ID, st.PrimaryID, l.s.stamp()); err != nil {
		return nil, err
	}
	for _, id := range all {
		if _, err := tx.ExecContext(ctx, `UPDATE native_assets SET stack_id=? WHERE id=?`, st.ID, id); err != nil {
			return nil, err
		}
	}
	for _, sid := range old {
		if _, err := tx.ExecContext(ctx, `DELETE FROM native_stacks WHERE id=?`, sid); err != nil {
			return nil, err
		}
	}
	return &st, tx.Commit()
}

// GetStack is a stack whose top photo the person may see, with the photos on it they may see.
func (l *Lib) GetStack(ctx context.Context, id string) (*library.Stack, error) {
	var st library.Stack
	err := l.s.qr(ctx, `SELECT id, primary_id FROM native_stacks WHERE id=?`, id).Scan(&st.ID, &st.PrimaryID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if _, err := l.asset(ctx, st.PrimaryID); err != nil {
		return nil, library.ErrNotFound
	}
	rows, err := l.s.r.QueryContext(ctx, `SELECT a.id FROM native_assets a WHERE a.stack_id=? AND a.trashed_at IS NULL
		ORDER BY a.id = ? DESC, a.sort_at DESC, a.id`, id, st.PrimaryID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var aid string
		if rows.Scan(&aid) == nil {
			ids = append(ids, aid)
		}
	}
	rows.Close()
	for _, aid := range ids {
		if _, err := l.asset(ctx, aid); err == nil {
			st.IDs = append(st.IDs, aid)
		}
	}
	return &st, nil
}

// Unstack takes a stack apart: its photos stay, each on its own again.
func (l *Lib) Unstack(ctx context.Context, id string) error {
	var owner int64
	err := l.s.qr(ctx, `SELECT owner_id FROM native_stacks WHERE id=?`, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != l.u.ID) {
		return library.ErrNotFound
	}
	if err != nil {
		return err
	}
	tx, err := l.s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE native_assets SET stack_id=NULL WHERE stack_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM native_stacks WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func contains(v []string, s string) bool {
	for _, x := range v {
		if x == s {
			return true
		}
	}
	return false
}

// ---- albums ----

func (l *Lib) albumAccess(ctx context.Context, id string) (owner int64, role string, err error) {
	err = l.s.qr(ctx, `SELECT owner_id FROM native_albums WHERE id=?`, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", library.ErrNotFound
	}
	if err != nil {
		return 0, "", err
	}
	if owner == l.u.ID {
		return owner, "owner", nil
	}
	if err := l.s.qr(ctx, `SELECT role FROM native_album_members WHERE album_id=? AND user_id=?`, id, l.u.ID).Scan(&role); err != nil {
		return 0, "", library.ErrNotFound
	}
	return owner, role, nil
}

func (l *Lib) readAlbum(ctx context.Context, id string, members bool) (*library.Album, error) {
	var al library.Album
	var cover sql.NullString
	var owner int64
	var start, end sql.NullString
	err := l.s.qr(ctx, `SELECT al.id, al.name, al.description, al.cover_id, al.owner_id,
		(SELECT COUNT(1) FROM native_album_assets aa JOIN native_assets a ON a.id=aa.asset_id WHERE aa.album_id=al.id AND a.trashed_at IS NULL),
		(SELECT MIN(a.sort_at) FROM native_album_assets aa JOIN native_assets a ON a.id=aa.asset_id WHERE aa.album_id=al.id AND a.trashed_at IS NULL),
		(SELECT MAX(a.sort_at) FROM native_album_assets aa JOIN native_assets a ON a.id=aa.asset_id WHERE aa.album_id=al.id AND a.trashed_at IS NULL),
		EXISTS (SELECT 1 FROM native_album_members m WHERE m.album_id=al.id)
		FROM native_albums al WHERE al.id=?`, id).Scan(&al.ID, &al.Name, &al.Description, &cover, &owner, &al.Count, &start, &end, &al.Shared)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	al.Start, al.End = start.String, end.String
	if cover.Valid {
		al.CoverID = cover.String
	} else {
		_ = l.s.qr(ctx, `SELECT a.id FROM native_album_assets aa JOIN native_assets a ON a.id=aa.asset_id WHERE aa.album_id=? AND a.trashed_at IS NULL
			ORDER BY a.sort_at DESC LIMIT 1`, id).Scan(&al.CoverID)
	}
	if members {
		var email, name string
		_ = l.s.qr(ctx, `SELECT email, name FROM users WHERE id=?`, owner).Scan(&email, &name)
		al.Members = append(al.Members, library.Member{Email: email, Name: name, Role: "owner"})
		rows, err := l.s.r.QueryContext(ctx, `SELECT u.email, u.name, m.role FROM native_album_members m JOIN users u ON u.id=m.user_id
			WHERE m.album_id=? ORDER BY u.name, u.email`, id)
		if err == nil {
			for rows.Next() {
				var m library.Member
				if rows.Scan(&m.Email, &m.Name, &m.Role) == nil {
					al.Members = append(al.Members, m)
				}
			}
			rows.Close()
		}
	}
	return &al, nil
}

// Albums lists the person's albums and those shared with them, in one query
// (not one per album): counts and dates of what isn't in the trash, and the
// newest photo as the cover when none was chosen.
func (l *Lib) Albums(ctx context.Context) ([]library.Album, error) {
	rows, err := l.s.r.QueryContext(ctx, `WITH vis AS (SELECT al.id FROM native_albums al WHERE al.owner_id=? OR EXISTS
			(SELECT 1 FROM native_album_members m WHERE m.album_id=al.id AND m.user_id=?)),
		st AS (SELECT aa.album_id, COUNT(1) n, MIN(a.sort_at) lo, MAX(a.sort_at) hi FROM native_album_assets aa
			JOIN native_assets a ON a.id=aa.asset_id WHERE aa.album_id IN (SELECT id FROM vis) AND a.trashed_at IS NULL AND a.locked=0 GROUP BY aa.album_id)
		SELECT al.id, al.name, al.description, COALESCE(al.cover_id, (SELECT a.id FROM native_album_assets aa JOIN native_assets a ON a.id=aa.asset_id
			WHERE aa.album_id=al.id AND a.trashed_at IS NULL AND a.locked=0 ORDER BY a.sort_at DESC LIMIT 1), ''),
			COALESCE(st.n, 0), st.lo, st.hi, EXISTS (SELECT 1 FROM native_album_members m WHERE m.album_id=al.id)
		FROM native_albums al JOIN vis ON vis.id=al.id LEFT JOIN st ON st.album_id=al.id
		ORDER BY al.updated_at DESC`, l.u.ID, l.u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []library.Album{}
	for rows.Next() {
		var al library.Album
		var start, end sql.NullString
		if err := rows.Scan(&al.ID, &al.Name, &al.Description, &al.CoverID, &al.Count, &start, &end, &al.Shared); err != nil {
			return nil, err
		}
		al.Start, al.End = start.String, end.String
		out = append(out, al)
	}
	return out, rows.Err()
}

func (l *Lib) Album(ctx context.Context, id string) (*library.Album, error) {
	if _, _, err := l.albumAccess(ctx, id); err != nil {
		return nil, err
	}
	return l.readAlbum(ctx, id, true)
}

func (l *Lib) CreateAlbum(ctx context.Context, name string, ids []string) (*library.Album, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 {
		return nil, library.Errorf(library.ErrInvalid, "an album needs a name")
	}
	id := NewID()
	now := l.s.stamp()
	if _, err := l.s.w.ExecContext(ctx, `INSERT INTO native_albums(id, owner_id, name, created_at, updated_at) VALUES(?,?,?,?,?)`, id, l.u.ID, name, now, now); err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		if _, err := l.AddToAlbum(ctx, id, ids); err != nil {
			return nil, err
		}
	}
	return l.readAlbum(ctx, id, true)
}

func (l *Lib) RenameAlbum(ctx context.Context, id, name string) (*library.Album, error) {
	if _, role, err := l.albumAccess(ctx, id); err != nil {
		return nil, err
	} else if role != "owner" {
		return nil, library.Errorf(library.ErrNotFound, "only the album's owner can rename it")
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 {
		return nil, library.Errorf(library.ErrInvalid, "an album needs a name")
	}
	if _, err := l.s.w.ExecContext(ctx, `UPDATE native_albums SET name=?, updated_at=? WHERE id=?`, name, l.s.stamp(), id); err != nil {
		return nil, err
	}
	return l.readAlbum(ctx, id, true)
}

func (l *Lib) DeleteAlbum(ctx context.Context, id string) error {
	if _, role, err := l.albumAccess(ctx, id); err != nil {
		return err
	} else if role != "owner" {
		return library.Errorf(library.ErrNotFound, "only the album's owner can delete it")
	}
	_, err := l.s.w.ExecContext(ctx, `DELETE FROM native_albums WHERE id=?`, id)
	return err
}

func (l *Lib) AddToAlbum(ctx context.Context, id string, ids []string) (*library.AlbumChange, error) {
	if _, role, err := l.albumAccess(ctx, id); err != nil {
		return nil, err
	} else if role != "owner" && role != "editor" {
		return nil, library.Errorf(library.ErrNotFound, "you can only look at this album")
	}
	ch := &library.AlbumChange{Done: []string{}}
	now := l.s.stamp()
	for i, aid := range l.s.resolve(ctx, ids) {
		a, err := l.asset(ctx, aid)
		if err != nil {
			ch.Failed = append(ch.Failed, library.Failure{ID: ids[i], Reason: "not found"})
			continue
		}
		if a.Locked {
			ch.Failed = append(ch.Failed, library.Failure{ID: ids[i], Reason: "locked"})
			continue
		}
		res, err := l.s.w.ExecContext(ctx, `INSERT OR IGNORE INTO native_album_assets(album_id, asset_id, added_by, added_at) VALUES(?,?,?,?)`, id, a.ID, l.u.ID, now)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			ch.Failed = append(ch.Failed, library.Failure{ID: ids[i], Reason: "duplicate"})
			continue
		}
		ch.Done = append(ch.Done, ids[i])
	}
	_, _ = l.s.w.ExecContext(ctx, `UPDATE native_albums SET updated_at=? WHERE id=?`, now, id)
	return ch, nil
}

func (l *Lib) RemoveFromAlbum(ctx context.Context, id string, ids []string) (*library.AlbumChange, error) {
	if _, role, err := l.albumAccess(ctx, id); err != nil {
		return nil, err
	} else if role != "owner" && role != "editor" {
		return nil, library.Errorf(library.ErrNotFound, "you can only look at this album")
	}
	ch := &library.AlbumChange{Done: []string{}}
	for i, aid := range l.s.resolve(ctx, ids) {
		res, err := l.s.w.ExecContext(ctx, `DELETE FROM native_album_assets WHERE album_id=? AND asset_id=?`, id, aid)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			ch.Failed = append(ch.Failed, library.Failure{ID: ids[i], Reason: "not_found"})
			continue
		}
		ch.Done = append(ch.Done, ids[i])
	}
	return ch, nil
}

// ShareAlbum shares an album with another person of this install, or changes their role.
func (l *Lib) ShareAlbum(ctx context.Context, id string, m library.MemberInput) (*library.Album, error) {
	if _, role, err := l.albumAccess(ctx, id); err != nil {
		return nil, err
	} else if role != "owner" {
		return nil, library.Errorf(library.ErrNotFound, "only the album's owner can share it")
	}
	if m.Role != "editor" && m.Role != "viewer" {
		return nil, library.Errorf(library.ErrInvalid, "the role is editor or viewer")
	}
	var uid int64
	err := l.s.qr(ctx, `SELECT id FROM users WHERE lower(email)=lower(?)`, strings.TrimSpace(m.Email)).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.Errorf(library.ErrInvalid, "nobody with that email uses Pocket Photos here")
	}
	if err != nil {
		return nil, err
	}
	if uid == l.u.ID {
		return nil, library.Errorf(library.ErrInvalid, "it is your own album")
	}
	now := l.s.stamp()
	if _, err := l.s.w.ExecContext(ctx, `INSERT INTO native_album_members(album_id, user_id, role, added_at) VALUES(?,?,?,?)
		ON CONFLICT(album_id, user_id) DO UPDATE SET role=excluded.role`, id, uid, m.Role, now); err != nil {
		return nil, err
	}
	_, _ = l.s.w.ExecContext(ctx, `UPDATE native_albums SET updated_at=? WHERE id=?`, now, id)
	return l.readAlbum(ctx, id, true)
}

// UnshareAlbum takes a person off an album (the owner, or the person leaving it).
func (l *Lib) UnshareAlbum(ctx context.Context, id, email string) error {
	_, role, err := l.albumAccess(ctx, id)
	if err != nil {
		return err
	}
	var uid int64
	if err := l.s.qr(ctx, `SELECT id FROM users WHERE lower(email)=lower(?)`, strings.TrimSpace(email)).Scan(&uid); err != nil {
		return library.ErrNotFound
	}
	if role != "owner" && uid != l.u.ID {
		return library.Errorf(library.ErrNotFound, "only the album's owner can take people off it")
	}
	res, err := l.s.w.ExecContext(ctx, `DELETE FROM native_album_members WHERE album_id=? AND user_id=?`, id, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return library.ErrNotFound
	}
	return nil
}

// ---- people (faces come with the ML add-on, or with a library moved in) ----

func (l *Lib) People(ctx context.Context, q library.PeopleQuery) (*library.People, error) {
	size := q.Size
	if size <= 0 {
		size = 100
	}
	page := max(q.Page, 1)
	out := &library.People{Items: []library.Person{}}
	_ = l.s.qr(ctx, `SELECT COUNT(1) FROM native_people WHERE owner_id=? AND (hidden=0 OR ?)`, l.u.ID, q.Hidden).Scan(&out.Total)
	// named people first, then the people found most often (as Immich lists them)
	rows, err := l.s.r.QueryContext(ctx, `SELECT p.id, p.name, p.birth_date, p.hidden FROM native_people p WHERE p.owner_id=? AND (p.hidden=0 OR ?)
		ORDER BY p.hidden, p.name='', (SELECT COUNT(1) FROM native_faces f WHERE f.person_id=p.id) DESC, p.name, p.id LIMIT ? OFFSET ?`, l.u.ID, q.Hidden, size, (page-1)*size)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p library.Person
		if err := rows.Scan(&p.ID, &p.Name, &p.BirthDate, &p.Hidden); err != nil {
			return nil, err
		}
		out.Items = append(out.Items, p)
	}
	out.More = page*size < out.Total
	return out, rows.Err()
}

func (l *Lib) Person(ctx context.Context, id string) (*library.Person, error) {
	var p library.Person
	err := l.s.qr(ctx, `SELECT id, name, birth_date, hidden FROM native_people WHERE id=? AND owner_id=?`, id, l.u.ID).Scan(&p.ID, &p.Name, &p.BirthDate, &p.Hidden)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrNotFound
	}
	return &p, err
}

func (l *Lib) RenamePerson(ctx context.Context, id, name string) (*library.Person, error) {
	if _, err := l.Person(ctx, id); err != nil {
		return nil, err
	}
	if _, err := l.s.w.ExecContext(ctx, `UPDATE native_people SET name=?, updated_at=? WHERE id=? AND owner_id=?`, strings.TrimSpace(name), l.s.stamp(), id, l.u.ID); err != nil {
		return nil, err
	}
	return l.Person(ctx, id)
}

// ---- shared links (not in the Pocket library yet) ----

// Have says which of these SHA-1 checksums this person's library holds.
func (l *Lib) Have(ctx context.Context, sums []string) (map[string]string, error) {
	out := map[string]string{}
	for len(sums) > 0 {
		n := min(len(sums), 500)
		chunk := sums[:n]
		sums = sums[n:]
		args := []any{l.u.ID}
		for _, c := range chunk {
			args = append(args, strings.ToLower(c))
		}
		rows, err := l.s.r.QueryContext(ctx, `SELECT checksum, id FROM native_assets WHERE owner_id=? AND checksum IN (?`+strings.Repeat(",?", n-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c, id string
			if err := rows.Scan(&c, &id); err != nil {
				rows.Close()
				return nil, err
			}
			out[c] = id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
