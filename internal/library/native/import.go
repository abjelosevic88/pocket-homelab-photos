package native

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// The mover's write side (library.Importer): a library moved in keeps its IDs,
// dates, favourites, archive, trash, albums and their people, stacks, people
// and face boxes. Metadata comes with it (the photos are ready at once); the
// pictures are made by the jobs as for any upload.

var _ library.Importer = (*Lib)(nil)

func (l *Lib) ImportAsset(ctx context.Context, a library.ExportAsset, open func() (io.ReadCloser, string, error)) (*library.Imported, error) {
	s := l.s
	id := strings.ToLower(a.ID)
	if !uuidRe.MatchString(id) {
		return nil, library.Errorf(library.ErrInvalid, "not a Pocket ID: "+a.ID)
	}
	if s.idTaken(ctx, id) {
		return &library.Imported{ID: id, Skipped: true}, nil // an earlier run brought it
	}
	want := strings.ToLower(a.Checksum)
	if len(want) != 40 {
		return nil, library.Errorf(library.ErrInvalid, "no checksum")
	}
	if have, err := s.byChecksum(ctx, l.u.ID, want); err == nil {
		s.keepAlias(ctx, id, have)
		return &library.Imported{ID: have, Duplicate: true}, nil
	}

	r, src, err := open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	tmp := filepath.Join(s.dir, ".incoming", "mv-"+id+".part")
	_ = os.Remove(tmp)
	linked := false
	if src != "" && os.Link(src, tmp) == nil {
		linked = true
	}
	var n int64
	h := sha1.New()
	if linked {
		// the same file, not a copy: read it once to be sure it is what the source says
		n, err = io.Copy(h, r)
	} else {
		var f *os.File
		if f, err = os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640); err == nil {
			n, err = io.Copy(io.MultiWriter(f, h), ctxReader{ctx, r})
			if err == nil {
				err = f.Sync()
			}
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
	}
	if err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("read the original: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		_ = os.Remove(tmp)
		return nil, library.Errorf(library.ErrInvalid, fmt.Sprintf("the original's checksum is %s, the source says %s", got, want))
	}
	if n == 0 {
		_ = os.Remove(tmp)
		return nil, library.Errorf(library.ErrInvalid, "the original is empty")
	}

	name := safeName(a.Name)
	mime, kind := a.Mime, a.Kind
	if kind != "image" && kind != "video" || mime == "" {
		var head headBuf
		if f, err := os.Open(tmp); err == nil {
			_, _ = io.CopyN(&head, f, 512)
			f.Close()
		}
		m, k, ok := sniff(head.b, name)
		if !ok {
			_ = os.Remove(tmp)
			return nil, library.Errorf(library.ErrInvalid, "not a photo or a video")
		}
		if mime == "" {
			mime = m
		}
		if kind != "image" && kind != "video" {
			kind = k
		}
	}
	takenLocal := clockOf(a.TakenAt)
	sortAt := takenLocal
	if sortAt == "" {
		sortAt = clockOf(a.FileModified)
	}
	if sortAt == "" {
		sortAt = clockString(s.now().UTC())
	}
	when, _ := time.Parse("2006-01-02T15:04:05", sortAt)
	dirRel := path.Join("originals", fmt.Sprint(l.u.ID), when.Format("2006"), when.Format("01"))
	if err := os.MkdirAll(s.abs(dirRel), 0o750); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}

	s.ingest.Lock()
	defer s.ingest.Unlock()
	if have, err := s.byChecksum(ctx, l.u.ID, want); err == nil {
		_ = os.Remove(tmp)
		s.keepAlias(ctx, id, have)
		return &library.Imported{ID: have, Duplicate: true}, nil
	}
	rel, err := s.place(tmp, dirRel, name)
	if err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	now := s.stamp()
	added := firstNonEmpty(a.AddedAt, now)
	var trashed any
	if a.Trashed {
		trashed = firstNonEmpty(a.TrashedAt, now)
	}
	var lat, lon, fnum, focal, iso any
	var city, state, country, mk, model, lens, exposure string
	if p := a.Place; p != nil {
		city, state, country = p.City, p.State, p.Country
		if p.Lat != nil && p.Lon != nil {
			lat, lon = *p.Lat, *p.Lon
		}
	}
	if c := a.Camera; c != nil {
		mk, model, lens, exposure = c.Make, c.Model, c.Lens, c.Exposure
		if c.FNumber != nil {
			fnum = *c.FNumber
		}
		if c.FocalLength != nil {
			focal = *c.FocalLength
		}
		if c.ISO != nil {
			iso = *c.ISO
		}
	}
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		_ = os.Remove(s.abs(rel))
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO native_assets(id, owner_id, checksum, path, name, mime, kind, size, taken_local, taken, sort_at, added_at,
		file_modified, width, height, orientation, duration_ms, lat, lon, city, state, country, make, model, lens, f_number, exposure, iso, focal_length,
		description, rating, favorite, archived, trashed_at, status, meta_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'ready',?)`,
		id, l.u.ID, want, rel, name, mime, kind, n, takenLocal, a.Taken, sortAt, added,
		a.FileModified, a.Width, a.Height, a.Orientation, a.DurationMS, lat, lon, city, state, country, mk, model, lens, fnum, exposure, iso, focal,
		a.Description, a.Rating, a.Favorite, a.Archived, trashed, now)
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO native_jobs(kind, asset_id, run_after, created_at, updated_at) VALUES('thumbnail', ?, ?, ?, ?)`, id, now, now, now)
	}
	if err == nil && kind == "video" && !a.Hidden {
		_, err = tx.ExecContext(ctx, `INSERT INTO native_jobs(kind, asset_id, run_after, created_at, updated_at) VALUES('video', ?, ?, ?, ?)`, id, now, now, now)
	}
	if err == nil {
		err = tx.Commit()
	} else {
		_ = tx.Rollback()
	}
	if err != nil {
		_ = os.Remove(s.abs(rel))
		if strings.Contains(err.Error(), "UNIQUE") {
			// an upload of the same bytes committed meanwhile (uploads hold
			// the ingest lock only while placing their original)
			if have, e := s.byChecksum(context.WithoutCancel(ctx), l.u.ID, want); e == nil {
				s.keepAlias(ctx, id, have)
				return &library.Imported{ID: have, Duplicate: true}, nil
			}
		}
		return nil, err
	}
	return &library.Imported{ID: id, Linked: linked, Bytes: n}, nil
}

// clockOf is a time as the clock showed it ("2024-06-14T18:20:00"), from a
// clock time or an RFC 3339 moment ("" when it is neither).
func clockOf(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return clockString(t)
	}
	for _, f := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(f, v); err == nil {
			return clockString(t)
		}
	}
	return ""
}

func (l *Lib) LinkLive(ctx context.Context, pictureID, videoID string) error {
	res, err := l.s.w.ExecContext(ctx, `UPDATE native_assets SET live_video_id=? WHERE id=? AND owner_id=?
		AND EXISTS (SELECT 1 FROM native_assets v WHERE v.id=? AND v.owner_id=?)`, videoID, pictureID, l.u.ID, videoID, l.u.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return library.Errorf(library.ErrNotFound, "the picture or its moving part didn't come over")
	}
	_, err = l.s.w.ExecContext(ctx, `UPDATE native_assets SET live_of=? WHERE id=?`, pictureID, videoID)
	// the moving part plays as it is (a Live Photo's video is H.264/HEVC from the phone)
	_, _ = l.s.w.ExecContext(ctx, `DELETE FROM native_jobs WHERE kind='video' AND asset_id=?`, videoID)
	return err
}

func (l *Lib) ImportAlbum(ctx context.Context, a library.ExportAlbum) ([]string, error) {
	id := strings.ToLower(a.ID)
	if !uuidRe.MatchString(id) {
		return nil, library.Errorf(library.ErrInvalid, "not a Pocket ID: "+a.ID)
	}
	now := l.s.stamp()
	created := firstNonEmpty(a.CreatedAt, now)
	if _, err := l.s.w.ExecContext(ctx, `INSERT INTO native_albums(id, owner_id, name, description, created_at, updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, description=excluded.description`, id, l.u.ID, a.Name, a.Description, created, created); err != nil {
		return nil, err
	}
	var problems []string
	keep := map[int64]bool{}
	for _, m := range a.Members {
		if m.Role == "owner" {
			continue
		}
		var uid int64
		err := l.s.qr(ctx, `SELECT id FROM users WHERE lower(email)=lower(?)`, m.Email).Scan(&uid)
		if errors.Is(err, sql.ErrNoRows) {
			problems = append(problems, fmt.Sprintf("%s (%s) has no account here", firstNonEmpty(m.Email, m.Name), m.Role))
			continue
		}
		if err != nil {
			return problems, err
		}
		role := m.Role
		if role != "editor" {
			role = "viewer"
		}
		if _, err := l.s.w.ExecContext(ctx, `INSERT INTO native_album_members(album_id, user_id, role, added_at) VALUES(?,?,?,?)
			ON CONFLICT(album_id, user_id) DO UPDATE SET role=excluded.role`, id, uid, role, now); err != nil {
			return problems, err
		}
		keep[uid] = true
	}
	// a later run: people taken off the album in the source come off here too
	if rows, err := l.s.r.QueryContext(ctx, `SELECT user_id FROM native_album_members WHERE album_id=?`, id); err == nil {
		var drop []int64
		for rows.Next() {
			var uid int64
			if rows.Scan(&uid) == nil && !keep[uid] {
				drop = append(drop, uid)
			}
		}
		rows.Close()
		for _, uid := range drop {
			if _, err := l.s.w.ExecContext(ctx, `DELETE FROM native_album_members WHERE album_id=? AND user_id=?`, id, uid); err != nil {
				return problems, err
			}
		}
	}
	missing := 0
	wanted := map[string]bool{}
	for _, aid := range l.s.resolve(ctx, a.AssetIDs) {
		wanted[aid] = true
		res, err := l.s.w.ExecContext(ctx, `INSERT OR IGNORE INTO native_album_assets(album_id, asset_id, added_by, added_at)
			SELECT ?, id, ?, ? FROM native_assets WHERE id=?`, id, l.u.ID, now, aid)
		if err != nil {
			return problems, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			var in int
			_ = l.s.qr(ctx, `SELECT COUNT(1) FROM native_album_assets WHERE album_id=? AND asset_id=?`, id, aid).Scan(&in)
			if in == 0 {
				missing++
			}
		}
	}
	if missing > 0 {
		problems = append(problems, fmt.Sprintf("%d of its photos didn't come over", missing))
	}
	// a later run: photos taken out of the album in the source come out here too
	if rows, err := l.s.r.QueryContext(ctx, `SELECT asset_id FROM native_album_assets WHERE album_id=?`, id); err == nil {
		var drop []string
		for rows.Next() {
			var aid string
			if rows.Scan(&aid) == nil && !wanted[aid] {
				drop = append(drop, aid)
			}
		}
		rows.Close()
		for _, aid := range drop {
			if _, err := l.s.w.ExecContext(ctx, `DELETE FROM native_album_assets WHERE album_id=? AND asset_id=?`, id, aid); err != nil {
				return problems, err
			}
		}
	}
	if a.CoverID != "" {
		_, _ = l.s.w.ExecContext(ctx, `UPDATE native_albums SET cover_id=? WHERE id=? AND EXISTS (SELECT 1 FROM native_assets WHERE id=?)`, a.CoverID, id, a.CoverID)
	}
	return problems, nil
}

func (l *Lib) ImportStack(ctx context.Context, st library.Stack) ([]string, error) {
	id := strings.ToLower(st.ID)
	if !uuidRe.MatchString(id) {
		return nil, library.Errorf(library.ErrInvalid, "not a Pocket ID: "+st.ID)
	}
	ids := l.s.resolve(ctx, st.IDs)
	primary := l.s.resolve(ctx, []string{st.PrimaryID})[0]
	var problems []string
	var have []string
	for _, aid := range ids {
		var owner int64
		if err := l.s.qr(ctx, `SELECT owner_id FROM native_assets WHERE id=?`, aid).Scan(&owner); err != nil || owner != l.u.ID {
			problems = append(problems, "a photo of the stack didn't come over: "+aid)
			continue
		}
		have = append(have, aid)
	}
	if len(have) < 2 || !contains(have, primary) {
		return append(problems, "the stack wasn't kept: its top photo or all but one are missing"), nil
	}
	tx, err := l.s.w.BeginTx(ctx, nil)
	if err != nil {
		return problems, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO native_stacks(id, owner_id, primary_id, created_at) VALUES(?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET primary_id=excluded.primary_id`, id, l.u.ID, primary, l.s.stamp()); err != nil {
		return problems, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE native_assets SET stack_id=NULL WHERE stack_id=?`, id); err != nil {
		return problems, err
	}
	for _, aid := range have {
		if _, err := tx.ExecContext(ctx, `UPDATE native_assets SET stack_id=? WHERE id=?`, id, aid); err != nil {
			return problems, err
		}
	}
	return problems, tx.Commit()
}

func (l *Lib) ImportPerson(ctx context.Context, p library.Person) error {
	id := strings.ToLower(p.ID)
	if !uuidRe.MatchString(id) {
		return library.Errorf(library.ErrInvalid, "not a Pocket ID: "+p.ID)
	}
	now := l.s.stamp()
	_, err := l.s.w.ExecContext(ctx, `INSERT INTO native_people(id, owner_id, name, birth_date, hidden, created_at, updated_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, birth_date=excluded.birth_date, hidden=excluded.hidden, updated_at=excluded.updated_at`,
		id, l.u.ID, strings.TrimSpace(p.Name), p.BirthDate, p.Hidden, now, now)
	return err
}

func (l *Lib) ImportFaces(ctx context.Context, assetID string, faces []library.ExportFace) error {
	aid := l.s.resolve(ctx, []string{assetID})[0]
	tx, err := l.s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// a face moved in again keeps the vector the ML add-on read from it
	type kept struct {
		vec   []byte
		model string
	}
	old := map[string]kept{}
	key := func(person any, x1, y1, x2, y2 float64) string {
		return fmt.Sprintf("%v|%.5f|%.5f|%.5f|%.5f", person, x1, y1, x2, y2)
	}
	if rows, err := tx.QueryContext(ctx, `SELECT person_id, x1, y1, x2, y2, embedding, model FROM native_faces WHERE asset_id=? AND source='immich' AND embedding IS NOT NULL`, aid); err == nil {
		for rows.Next() {
			var p sql.NullString
			var x1, y1, x2, y2 float64
			var k kept
			if rows.Scan(&p, &x1, &y1, &x2, &y2, &k.vec, &k.model) == nil {
				var person any
				if p.Valid {
					person = p.String
				}
				old[key(person, x1, y1, x2, y2)] = k
			}
		}
		rows.Close()
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM native_faces WHERE asset_id=? AND source='immich'`, aid); err != nil {
		return err
	}
	now := l.s.stamp()
	unread := false
	for _, f := range faces {
		var person any
		var ok int
		if f.PersonID != "" && tx.QueryRowContext(ctx, `SELECT 1 FROM native_people WHERE id=? AND owner_id=?`, f.PersonID, l.u.ID).Scan(&ok) == nil {
			person = f.PersonID
		}
		x1, y1, x2, y2 := clamp01(f.X1), clamp01(f.Y1), clamp01(f.X2), clamp01(f.Y2)
		k, had := old[key(person, x1, y1, x2, y2)]
		unread = unread || !had
		var vec any
		if had {
			vec = k.vec
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO native_faces(id, asset_id, person_id, x1, y1, x2, y2, source, embedding, model, created_at)
			SELECT ?, id, ?, ?, ?, ?, ?, 'immich', ?, ?, ? FROM native_assets WHERE id=? AND owner_id=?`,
			NewID(), person, x1, y1, x2, y2, vec, k.model, now, aid, l.u.ID); err != nil {
			return err
		}
	}
	if unread {
		// the ML add-on reads these boxes (a reference for each person) the next time it is about
		if _, err := tx.ExecContext(ctx, `DELETE FROM native_ml WHERE asset_id=? AND kind='faces'`, aid); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	l.s.facesChanged(l.u.ID)
	return nil
}

func clamp01(v float64) float64 { return max(0, min(1, v)) }

var _ library.MoveCounter = (*Lib)(nil)

// MoveCounts counts the person's library the way a move's report compares it.
func (l *Lib) MoveCounts(ctx context.Context) (library.MoveCounts, error) {
	var c library.MoveCounts
	u := l.u.ID
	err := l.s.qr(ctx, `SELECT COUNT(1), COALESCE(SUM(kind='image'),0), COALESCE(SUM(kind='video'),0), COALESCE(SUM(live_of IS NOT NULL),0),
		COALESCE(SUM(live_video_id IS NOT NULL),0), COALESCE(SUM(archived=1),0), COALESCE(SUM(trashed_at IS NOT NULL),0), COALESCE(SUM(favorite=1),0),
		COALESCE(SUM(lat IS NOT NULL),0), COALESCE(SUM(size),0) FROM native_assets WHERE owner_id=?`, u).
		Scan(&c.Assets, &c.Images, &c.Videos, &c.LiveParts, &c.LivePairs, &c.Archived, &c.Trashed, &c.Favorites, &c.Located, &c.Bytes)
	if err != nil {
		return c, err
	}
	for _, q := range []struct {
		dst *int
		sql string
	}{
		{&c.Albums, `SELECT COUNT(1) FROM native_albums WHERE owner_id=?`},
		{&c.AlbumPhotos, `SELECT COUNT(1) FROM native_album_assets aa JOIN native_albums al ON al.id=aa.album_id WHERE al.owner_id=?`},
		{&c.AlbumMembers, `SELECT COUNT(1) FROM native_album_members m JOIN native_albums al ON al.id=m.album_id WHERE al.owner_id=?`},
		{&c.Stacks, `SELECT COUNT(1) FROM native_stacks WHERE owner_id=?`},
		{&c.StackPhotos, `SELECT COUNT(1) FROM native_assets a JOIN native_stacks s ON s.id=a.stack_id WHERE s.owner_id=?`},
		{&c.People, `SELECT COUNT(1) FROM native_people WHERE owner_id=?`},
		{&c.NamedPeople, `SELECT COUNT(1) FROM native_people WHERE owner_id=? AND name<>''`},
		{&c.Faces, `SELECT COUNT(1) FROM native_faces f JOIN native_assets a ON a.id=f.asset_id WHERE a.owner_id=?`},
	} {
		if err := l.s.qr(ctx, q.sql, u).Scan(q.dst); err != nil {
			return c, err
		}
	}
	return c, nil
}

// ---- the read side (library.Exporter): the Pocket library moved out ----

var _ library.Exporter = (*Lib)(nil)

func (l *Lib) ExportAssets(ctx context.Context, visit func(library.ExportAsset) error) error {
	rows, err := l.s.r.QueryContext(ctx, `SELECT `+rowCols+` FROM native_assets a WHERE a.owner_id=? ORDER BY a.sort_at DESC, a.id`, l.u.ID)
	if err != nil {
		return err
	}
	var list []*row
	for rows.Next() {
		a, err := scanRow(rows)
		if err != nil {
			rows.Close()
			return err
		}
		list = append(list, a)
	}
	rows.Close()
	for _, a := range list {
		x := library.ExportAsset{Asset: a.unedited().toAsset(true, l.s.peopleOn(ctx, a.ID)), Checksum: a.Checksum, Hidden: a.LiveOf.Valid, Locked: a.Locked,
			FileModified: a.FileModified, Orientation: a.Orientation, SourcePath: l.s.abs(a.Path)}
		if a.TrashedAt.Valid {
			x.TrashedAt = a.TrashedAt.String
		}
		var n int
		_ = l.s.qr(ctx, `SELECT COUNT(1) FROM native_edits WHERE asset_id=?`, a.ID).Scan(&n)
		x.Edited = n > 0
		fr, err := l.s.r.QueryContext(ctx, `SELECT COALESCE(person_id,''), x1, y1, x2, y2 FROM native_faces WHERE asset_id=?`, a.ID)
		if err != nil {
			return err
		}
		for fr.Next() {
			var f library.ExportFace
			if err := fr.Scan(&f.PersonID, &f.X1, &f.Y1, &f.X2, &f.Y2); err != nil {
				fr.Close()
				return err
			}
			if f.PersonID == "" {
				x.UnassignedFaces++
				continue
			}
			x.Faces = append(x.Faces, f)
		}
		fr.Close()
		if err := visit(x); err != nil {
			return err
		}
	}
	return nil
}

func (l *Lib) ExportAlbums(ctx context.Context) ([]library.ExportAlbum, error) {
	rows, err := l.s.r.QueryContext(ctx, `SELECT id, created_at FROM native_albums WHERE owner_id=? ORDER BY created_at`, l.u.ID)
	if err != nil {
		return nil, err
	}
	type ref struct{ id, created string }
	var refs []ref
	for rows.Next() {
		var r ref
		if rows.Scan(&r.id, &r.created) == nil {
			refs = append(refs, r)
		}
	}
	rows.Close()
	var out []library.ExportAlbum
	for _, r := range refs {
		al, err := l.readAlbum(ctx, r.id, true)
		if err != nil {
			return nil, err
		}
		x := library.ExportAlbum{Album: *al, CreatedAt: r.created}
		ar, err := l.s.r.QueryContext(ctx, `SELECT asset_id FROM native_album_assets WHERE album_id=? ORDER BY added_at`, r.id)
		if err != nil {
			return nil, err
		}
		for ar.Next() {
			var id string
			if ar.Scan(&id) == nil {
				x.AssetIDs = append(x.AssetIDs, id)
			}
		}
		ar.Close()
		out = append(out, x)
	}
	return out, nil
}

func (l *Lib) ExportStacks(ctx context.Context) ([]library.Stack, error) {
	rows, err := l.s.r.QueryContext(ctx, `SELECT id FROM native_stacks WHERE owner_id=?`, l.u.ID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	var out []library.Stack
	for _, id := range ids {
		var st library.Stack
		if err := l.s.qr(ctx, `SELECT id, primary_id FROM native_stacks WHERE id=?`, id).Scan(&st.ID, &st.PrimaryID); err != nil {
			return nil, err
		}
		st.IDs = append(st.IDs, st.PrimaryID)
		ar, err := l.s.r.QueryContext(ctx, `SELECT id FROM native_assets WHERE stack_id=? AND id<>? ORDER BY sort_at DESC`, id, st.PrimaryID)
		if err != nil {
			return nil, err
		}
		for ar.Next() {
			var aid string
			if ar.Scan(&aid) == nil {
				st.IDs = append(st.IDs, aid)
			}
		}
		ar.Close()
		out = append(out, st)
	}
	return out, nil
}

func (l *Lib) ExportPeople(ctx context.Context) ([]library.Person, error) {
	all, err := l.People(ctx, library.PeopleQuery{Size: 1 << 20, Hidden: true})
	if err != nil {
		return nil, err
	}
	return all.Items, nil
}

// ---- viewer edits kept as instructions (library.EditKeeper) ----

var _ library.EditKeeper = (*Lib)(nil)

// KeepEdits keeps a moved-in photo's viewer edits in Pocket's own format. The
// Pocket library doesn't apply them (a rendered copy is stacked on the photo);
// a move to a library that has viewer edits puts them back.
func (l *Lib) KeepEdits(ctx context.Context, assetID string, edits []library.Edit) error {
	id := l.s.resolve(ctx, []string{assetID})[0]
	if _, err := l.own(ctx, id); err != nil {
		return err
	}
	if len(edits) == 0 {
		_, err := l.s.w.ExecContext(ctx, `DELETE FROM native_edits WHERE asset_id=?`, id)
		return err
	}
	b, err := json.Marshal(edits)
	if err != nil {
		return err
	}
	_, err = l.s.w.ExecContext(ctx, `INSERT INTO native_edits(asset_id, edits, updated_at) VALUES(?,?,?)
		ON CONFLICT(asset_id) DO UPDATE SET edits=excluded.edits, updated_at=excluded.updated_at`, id, string(b), l.s.stamp())
	return err
}

// KeptEdits are the instructions KeepEdits kept (none: nil).
func (l *Lib) KeptEdits(ctx context.Context, assetID string) ([]library.Edit, error) {
	id := l.s.resolve(ctx, []string{assetID})[0]
	if _, err := l.own(ctx, id); err != nil {
		return nil, err
	}
	var raw string
	err := l.s.qr(ctx, `SELECT edits FROM native_edits WHERE asset_id=?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []library.Edit
	return out, json.Unmarshal([]byte(raw), &out)
}
