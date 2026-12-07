package native

// Putting faces right by hand: who a face is, a face the add-on missed,
// something it took for a face, the face that shows a person. A face changed
// by hand is never moved by the faces job again.

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

var _ library.FaceEditor = (*Lib)(nil)

// AssetFaces are the faces on one of the person's photos (none on photos shared with them).
func (l *Lib) AssetFaces(ctx context.Context, assetID string) ([]library.Face, error) {
	a, err := l.asset(ctx, l.s.resolve(ctx, []string{assetID})[0])
	if err != nil {
		return nil, err
	}
	out := []library.Face{}
	if a.Owner != l.u.ID {
		return out, nil
	}
	rows, err := l.s.r.QueryContext(ctx, `SELECT f.id, f.x1, f.y1, f.x2, f.y2, COALESCE(f.person_id,''), COALESCE(p.name,''), f.manual
		FROM native_faces f LEFT JOIN native_people p ON p.id=f.person_id WHERE f.asset_id=? ORDER BY f.x1, f.y1`, a.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f library.Face
		if err := rows.Scan(&f.ID, &f.Box[0], &f.Box[1], &f.Box[2], &f.Box[3], &f.PersonID, &f.PersonName, &f.Manual); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// face reads one of the person's faces.
func (l *Lib) face(ctx context.Context, id string) (*library.Face, string, error) {
	var f library.Face
	var asset string
	err := l.s.w.QueryRowContext(ctx, `SELECT f.id, f.asset_id, f.x1, f.y1, f.x2, f.y2, COALESCE(f.person_id,''), COALESCE(p.name,''), f.manual
		FROM native_faces f JOIN native_assets a ON a.id=f.asset_id LEFT JOIN native_people p ON p.id=f.person_id
		WHERE f.id=? AND a.owner_id=?`, id, l.u.ID).Scan(&f.ID, &asset, &f.Box[0], &f.Box[1], &f.Box[2], &f.Box[3], &f.PersonID, &f.PersonName, &f.Manual)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", library.Errorf(library.ErrNotFound, "no such face")
	}
	return &f, asset, err
}

// SetFacePerson puts a face on a person, or on nobody ("").
func (l *Lib) SetFacePerson(ctx context.Context, faceID, personID string) (*library.Face, error) {
	f, _, err := l.face(ctx, faceID)
	if err != nil {
		return nil, err
	}
	if personID != "" {
		if _, err := l.Person(ctx, personID); err != nil {
			return nil, err
		}
	}
	if _, err := l.s.w.ExecContext(ctx, `UPDATE native_faces SET person_id=NULLIF(?,''), manual=1, pending=0 WHERE id=?`, personID, faceID); err != nil {
		return nil, err
	}
	l.s.dropEmptyPeople(ctx, l.u.ID, f.PersonID)
	l.s.facesChanged(l.u.ID)
	f, _, err = l.face(ctx, faceID)
	return f, err
}

// AddFace is a face drawn by hand. The add-on reads it later (it becomes one of
// the person's references); until then it is on the photo and the person.
func (l *Lib) AddFace(ctx context.Context, assetID string, box [4]float64, personID string) (*library.Face, error) {
	a, err := l.own(ctx, l.s.resolve(ctx, []string{assetID})[0])
	if err != nil {
		return nil, err
	}
	for _, v := range box {
		if v < 0 || v > 1 {
			return nil, library.Errorf(library.ErrInvalid, "a face's box is in fractions of the photo (0–1)")
		}
	}
	if box[2]-box[0] < 0.005 || box[3]-box[1] < 0.005 {
		return nil, library.Errorf(library.ErrInvalid, "the face's box is too small")
	}
	if personID != "" {
		if _, err := l.Person(ctx, personID); err != nil {
			return nil, err
		}
	}
	id := NewID()
	if _, err := l.s.w.ExecContext(ctx, `INSERT INTO native_faces(id, asset_id, person_id, x1, y1, x2, y2, source, manual, created_at)
		VALUES(?,?,NULLIF(?,''),?,?,?,?,'manual',1,?)`, id, a.ID, personID, box[0], box[1], box[2], box[3], l.s.stamp()); err != nil {
		return nil, err
	}
	// the photo's faces are read again: the new box gets its vector
	if l.s.MLConfigured() && l.s.MLSwitchesNow().Faces {
		_, _ = l.s.w.ExecContext(ctx, `DELETE FROM native_ml WHERE asset_id=? AND kind=?`, a.ID, jobFaces)
		_ = l.s.enqueue(ctx, jobFaces, a.ID)
		l.s.Kick()
	}
	l.s.facesChanged(l.u.ID)
	f, _, err := l.face(ctx, id)
	return f, err
}

// RemoveFace takes away something that isn't a face; it isn't found there again.
func (l *Lib) RemoveFace(ctx context.Context, faceID string) error {
	f, asset, err := l.face(ctx, faceID)
	if err != nil {
		return err
	}
	tx, err := l.s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO native_face_rejects(asset_id, x1, y1, x2, y2) VALUES(?,?,?,?,?)`, asset, f.Box[0], f.Box[1], f.Box[2], f.Box[3]); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE native_people SET face_id=NULL WHERE face_id=?`, faceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM native_faces WHERE id=?`, faceID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	l.s.dropEmptyPeople(ctx, l.u.ID, f.PersonID)
	l.s.facesChanged(l.u.ID)
	return nil
}

// CreatePerson is a new person (to put faces on).
func (l *Lib) CreatePerson(ctx context.Context, name string) (*library.Person, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, library.Errorf(library.ErrInvalid, "a new person needs a name")
	}
	id, now := NewID(), l.s.stamp()
	if _, err := l.s.w.ExecContext(ctx, `INSERT INTO native_people(id, owner_id, name, created_at, updated_at) VALUES(?,?,?,?,?)`, id, l.u.ID, name, now, now); err != nil {
		return nil, err
	}
	return l.Person(ctx, id)
}

// setCover makes the person's face on a photo their picture.
func (l *Lib) setCover(ctx context.Context, personID, assetID string) error {
	var fid string
	err := l.s.qr(ctx, `SELECT f.id FROM native_faces f JOIN native_assets a ON a.id=f.asset_id
		WHERE f.person_id=? AND f.asset_id=? AND a.owner_id=? ORDER BY (f.x2-f.x1)*(f.y2-f.y1) DESC LIMIT 1`,
		personID, l.s.resolve(ctx, []string{assetID})[0], l.u.ID).Scan(&fid)
	if errors.Is(err, sql.ErrNoRows) {
		return library.Errorf(library.ErrInvalid, "they aren't on that photo")
	}
	if err != nil {
		return err
	}
	_, err = l.s.w.ExecContext(ctx, `UPDATE native_people SET face_id=?, updated_at=? WHERE id=? AND owner_id=?`, fid, l.s.stamp(), personID, l.u.ID)
	return err
}

// dropEmptyPeople removes people the faces job made (no name) once no face is theirs.
func (s *Service) dropEmptyPeople(ctx context.Context, owner int64, ids ...string) {
	for _, id := range ids {
		if id == "" {
			continue
		}
		_, _ = s.w.ExecContext(ctx, `DELETE FROM native_people WHERE id=? AND owner_id=? AND name='' AND birth_date=''
			AND NOT EXISTS (SELECT 1 FROM native_faces WHERE person_id=?)`, id, owner, id)
	}
}

// RegroupFaces puts the faces on nobody (not those put there by hand) through
// the matching again, with the settings as they are now: after the settings
// changed. It returns how many faces were looked at.
func (s *Service) RegroupFaces(ctx context.Context) (int, error) {
	_, model, ok := s.mlReady(ctx, jobFaces)
	if !ok {
		var m string
		_ = s.qr(ctx, `SELECT model FROM native_faces WHERE model<>'' GROUP BY model ORDER BY COUNT(1) DESC LIMIT 1`).Scan(&m)
		model = m
	}
	if model == "" {
		return 0, nil
	}
	rows, err := s.r.QueryContext(ctx, `SELECT DISTINCT a.owner_id FROM native_faces f JOIN native_assets a ON a.id=f.asset_id WHERE f.person_id IS NULL AND f.manual=0`)
	if err != nil {
		return 0, err
	}
	var owners []int64
	for rows.Next() {
		var o int64
		if rows.Scan(&o) == nil {
			owners = append(owners, o)
		}
	}
	rows.Close()
	n := 0
	for _, o := range owners {
		s.facesChanged(o)
		list, err := s.faceSet(ctx, o, model)
		if err != nil {
			return n, err
		}
		var lone []faceVec
		for _, f := range list {
			if f.person == "" && !f.manual && !f.pending {
				lone = append(lone, f)
			}
		}
		n += len(lone)
		if err := s.assignFaces(ctx, o, model, lone); err != nil {
			return n, err
		}
	}
	return n, nil
}
