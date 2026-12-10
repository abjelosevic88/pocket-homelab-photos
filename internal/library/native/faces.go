package native

// Faces with the ML add-on. A photo's faces job does two things:
//
//   - the faces that came with a library moved in (from Immich: boxes and the
//     person they are, but Immich's own vectors come from another model and
//     aren't kept) are read again by the add-on, box by box: that makes a
//     reference for every person moved in, in this library's own model;
//   - every other face the add-on finds is new: it goes to the person whose
//     faces, taken together (their centroid), it is closest to, when close
//     enough, else it waits with the other unknown faces until three or more
//     are alike, which makes a new (unnamed) person.
//
// New faces found while the moved-in references are still being read wait
// (pending) and are matched once the references are there, so they land on
// the people moved in instead of new people of their own.

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/image/draw"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mlclient"
)

// Face matching (cosine similarity of unit vectors). A new face is compared
// with each person's centroid (faceMatcher), unknown faces with each other.
// Measured on the owner's library (1,204 faces of 85 people Immich had grouped,
// 4 named, 2026-12-08; TestRealFaceMatchCalibration): with the named people
// moved in and the other 738 faces coming one by one, at 0.45 a held-out face
// of a named person went to the right person 211 times out of 230 and to a
// wrong one never, and 9 of 413 faces of other people ended on a named person
// (61 with the closest single face at 0.45, which let people drift). See
// docs/ml.md.
// Both numbers can be changed in Settings (MLSwitches.FaceMatch, FaceMinGroup);
// unknown faces are grouped into a new person at the same number, face to face.
const (
	faceMatch    = 0.45 // a new face joins the person whose centroid it is this close to
	faceMinGroup = 3    // a new person needs this many alike faces
	faceSameBox  = 0.4  // a found face over a known box (IoU) is that face
)

type faceVec struct {
	id, person string // person "" = nobody yet
	vec        []float32
	pending    bool
	manual     bool // put right by hand: never grouped into a new person
}

// faceCache is each person's library of faces with vectors (owner → faces).
type faceCache struct {
	mu    sync.Mutex
	model map[int64]string
	set   map[int64][]faceVec
	reads uint64 // times a set was read from the database (a faceMatcher made before is out of date)
}

// facesChanged drops an owner's faces from memory (people merged, faces moved in).
func (s *Service) facesChanged(owner int64) {
	s.faces.mu.Lock()
	delete(s.faces.set, owner)
	s.faces.mu.Unlock()
}

// faceSet reads an owner's faces with vectors of a model (once; kept current by the faces job).
func (s *Service) faceSet(ctx context.Context, owner int64, model string) ([]faceVec, error) {
	list, _, err := s.faceSetRead(ctx, owner, model)
	return list, err
}

// faceSetRead is faceSet with the number of reads from the database so far:
// when it changes, faces were moved or people merged since.
func (s *Service) faceSetRead(ctx context.Context, owner int64, model string) ([]faceVec, uint64, error) {
	s.faces.mu.Lock()
	defer s.faces.mu.Unlock()
	if v, ok := s.faces.set[owner]; ok && s.faces.model[owner] == model {
		return v, s.faces.reads, nil
	}
	rows, err := s.r.QueryContext(ctx, `SELECT f.id, COALESCE(f.person_id,''), f.embedding, f.pending, f.manual FROM native_faces f JOIN native_assets a ON a.id=f.asset_id
		WHERE a.owner_id=? AND f.embedding IS NOT NULL AND f.model=?`, owner, model)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []faceVec
	for rows.Next() {
		var f faceVec
		var b []byte
		if err := rows.Scan(&f.id, &f.person, &b, &f.pending, &f.manual); err != nil {
			return nil, 0, err
		}
		f.vec = unpackVec(b)
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if s.faces.set == nil {
		s.faces.set, s.faces.model = map[int64][]faceVec{}, map[int64]string{}
	}
	s.faces.set[owner], s.faces.model[owner] = out, model
	s.faces.reads++
	return out, s.faces.reads, nil
}

// faceUpdate changes one face in memory (the faces job is the only writer of new vectors).
func (s *Service) faceUpdate(owner int64, f faceVec) {
	s.faces.mu.Lock()
	defer s.faces.mu.Unlock()
	list, ok := s.faces.set[owner]
	if !ok {
		return
	}
	for i := range list {
		if list[i].id == f.id {
			if f.vec == nil {
				f.vec = list[i].vec
			}
			list[i] = f
			return
		}
	}
	s.faces.set[owner] = append(list, f)
}

func boxIoU(a, b mlclient.Box) float64 {
	ix := max(0, min(a[2], b[2])-max(a[0], b[0]))
	iy := max(0, min(a[3], b[3])-max(a[1], b[1]))
	inter := ix * iy
	u := (a[2]-a[0])*(a[3]-a[1]) + (b[2]-b[0])*(b[3]-b[1]) - inter
	if u <= 0 {
		return 0
	}
	return inter / u
}

type knownFace struct {
	id     string
	box    mlclient.Box
	person sql.NullString
	read   bool // has a vector of this model
}

func (s *Service) doFaces(ctx context.Context, c ML, a *row, img []byte) error {
	_, model, _ := s.mlReady(ctx, jobFaces)
	rows, err := s.w.QueryContext(ctx, `SELECT id, x1, y1, x2, y2, person_id, embedding IS NOT NULL AND model=? FROM native_faces WHERE asset_id=?`, model, a.ID)
	if err != nil {
		return err
	}
	var known []knownFace
	for rows.Next() {
		var k knownFace
		if err := rows.Scan(&k.id, &k.box[0], &k.box[1], &k.box[2], &k.box[3], &k.person, &k.read); err != nil {
			rows.Close()
			return err
		}
		known = append(known, k)
	}
	rows.Close()
	// boxes said not to be faces: nothing found over them is new
	if rows, err := s.w.QueryContext(ctx, `SELECT x1, y1, x2, y2 FROM native_face_rejects WHERE asset_id=?`, a.ID); err == nil {
		for rows.Next() {
			k := knownFace{read: true}
			if rows.Scan(&k.box[0], &k.box[1], &k.box[2], &k.box[3]) == nil {
				known = append(known, k)
			}
		}
		rows.Close()
	}
	var ask []mlclient.Box
	var askFor []int
	for i, k := range known {
		if !k.read {
			ask = append(ask, k.box)
			askFor = append(askFor, i)
		}
	}
	res, err := c.Faces(ctx, img, ask, s.MLSwitchesNow().FaceModel)
	if err != nil {
		return err
	}
	if res.Model != "" {
		model = res.Model
	}
	// the faces moved in: their vectors, in this library's model
	for j, g := range res.Given {
		if j >= len(askFor) {
			break
		}
		k := known[askFor[j]]
		if len(g.Embedding) == 0 {
			continue
		}
		v := unitVec(g.Embedding)
		if _, err := s.w.ExecContext(ctx, `UPDATE native_faces SET embedding=?, model=?, score=? WHERE id=?`, packVec(v), model, g.Score, k.id); err != nil {
			return err
		}
		s.faceUpdate(a.Owner, faceVec{id: k.id, person: k.person.String, vec: v})
	}
	// new faces: those not over a box already known
	refsReady := !s.referencesPending(ctx, a.Owner, a.ID)
	var added []faceVec
	for _, f := range res.Found {
		if len(f.Embedding) == 0 {
			continue
		}
		same := false
		for _, k := range known {
			if boxIoU(f.Box, k.box) >= faceSameBox {
				same = true
				break
			}
		}
		if same {
			continue
		}
		v := unitVec(f.Embedding)
		fv := faceVec{id: NewID(), vec: v, pending: !refsReady}
		if _, err := s.w.ExecContext(ctx, `INSERT INTO native_faces(id, asset_id, x1, y1, x2, y2, source, embedding, model, score, pending, created_at)
			VALUES(?,?,?,?,?,?,'native',?,?,?,?,?)`, fv.id, a.ID, f.Box[0], f.Box[1], f.Box[2], f.Box[3], packVec(v), model, f.Score, fv.pending, s.stamp()); err != nil {
			return err
		}
		s.faceUpdate(a.Owner, fv)
		added = append(added, fv)
	}
	if err := s.mlDone(ctx, a.ID, jobFaces, model); err != nil {
		return err
	}
	if !refsReady {
		return nil
	}
	if err := s.assignFaces(ctx, a.Owner, model, added); err != nil {
		return err
	}
	return s.assignPending(ctx, a.Owner, model)
}

// referencesPending says whether faces moved in for this owner still wait for
// their vectors (other than on this photo): new faces wait until they are read.
func (s *Service) referencesPending(ctx context.Context, owner int64, except string) bool {
	var n int
	_ = s.w.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM native_faces f JOIN native_assets a ON a.id=f.asset_id
		WHERE a.owner_id=? AND f.asset_id<>? AND f.person_id IS NOT NULL AND f.embedding IS NULL AND f.source<>'native'
		AND a.trashed_at IS NULL AND a.live_of IS NULL AND a.thumb_at<>''
		AND NOT EXISTS (SELECT 1 FROM native_ml m WHERE m.asset_id=f.asset_id AND m.kind='faces')
		AND NOT EXISTS (SELECT 1 FROM native_jobs j WHERE j.asset_id=f.asset_id AND j.kind='faces' AND j.state='failed'))`, owner, except).Scan(&n)
	return n == 1
}

// assignPending matches the faces that waited for the references.
func (s *Service) assignPending(ctx context.Context, owner int64, model string) error {
	list, err := s.faceSet(ctx, owner, model)
	if err != nil {
		return err
	}
	var pending []faceVec
	for _, f := range list {
		if f.pending {
			pending = append(pending, f)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	s.log.Info("faces: matching the new faces that waited for the people moved in", "count", len(pending))
	return s.assignFaces(ctx, owner, model, pending)
}

// assignFaces puts new faces on people: the person whose faces, taken
// together, the face is closest to, when close enough; else a new person once
// enough unknown faces are alike.
func (s *Service) assignFaces(ctx context.Context, owner int64, model string, faces []faceVec) error {
	sw := s.MLSwitchesNow()
	var m *faceMatcher
	var read uint64
	for _, f := range faces {
		list, r, err := s.faceSetRead(ctx, owner, model)
		if err != nil {
			return err
		}
		if m == nil || r != read {
			m, read = newFaceMatcher(list, sw), r // faces moved or people merged meanwhile: from the set as it is now
		}
		if taken(list, f.id) {
			continue // put on someone earlier in this pass (with a group of its own)
		}
		if best := m.closest(f.vec); best != "" {
			if err := s.setFacePerson(ctx, owner, []faceVec{f}, best); err != nil {
				return err
			}
			m.add(best, f.vec)
			continue
		}
		// nobody yet: alike unknown faces make a new person
		group := m.alike(f, list)
		if len(group) < m.minGroup {
			if f.pending {
				if _, err := s.w.ExecContext(ctx, `UPDATE native_faces SET pending=0 WHERE id=?`, f.id); err != nil {
					return err
				}
				f.pending = false
				s.faceUpdate(owner, f)
			}
			continue
		}
		pid := NewID()
		now := s.stamp()
		if _, err := s.w.ExecContext(ctx, `INSERT INTO native_people(id, owner_id, name, face_id, created_at, updated_at) VALUES(?,?,?,?,?,?)`, pid, owner, "", f.id, now, now); err != nil {
			return err
		}
		if err := s.setFacePerson(ctx, owner, group, pid); err != nil {
			return err
		}
		for _, g := range group {
			m.add(pid, g.vec)
		}
	}
	return nil
}

// faceMatcher holds, for one pass of assignFaces, each person's centroid: the
// sum of their faces' unit vectors (faces put on someone by hand count, faces
// still waiting don't). A new face is compared with that sum made unit length,
// so a person is one direction rather than their nearest face: matching the
// nearest face let a person drift, as each new face only had to be near one of
// theirs. It is made from the face set at the start of a pass and kept up to
// date as the pass puts faces on people; faces moved by hand or people merged
// go through facesChanged, and the set read again makes a new one.
type faceMatcher struct {
	match    float32 // a face joins the closest person when this close to their centroid
	group    float32 // unknown faces this close to a face make a new person with it
	minGroup int
	people   map[string]*centroid
}

type centroid struct {
	sum  []float32
	norm float32 // |sum|
}

func newFaceMatcher(list []faceVec, sw MLSwitches) *faceMatcher {
	m := &faceMatcher{match: float32(sw.FaceMatch), group: float32(sw.FaceMatch), minGroup: sw.FaceMinGroup, people: map[string]*centroid{}}
	for _, f := range list {
		if f.person != "" && !f.pending {
			m.add(f.person, f.vec)
		}
	}
	return m
}

// add counts a face's vector on a person.
func (m *faceMatcher) add(person string, v []float32) {
	c := m.people[person]
	if c == nil {
		c = &centroid{sum: make([]float32, len(v))}
		m.people[person] = c
	}
	var n float64
	for i := range c.sum {
		if i < len(v) {
			c.sum[i] += v[i]
		}
		n += float64(c.sum[i]) * float64(c.sum[i])
	}
	c.norm = float32(math.Sqrt(n))
}

// closest is the person whose centroid the vector is closest to, when it is
// at least the match score; else "".
func (m *faceMatcher) closest(v []float32) string {
	best, bestSim := "", m.match
	for p, c := range m.people {
		if c.norm == 0 {
			continue
		}
		if sim := dot(v, c.sum) / c.norm; sim >= bestSim {
			best, bestSim = p, sim
		}
	}
	return best
}

// alike is the face with the unknown faces alike to it (not waiting, not put
// on nobody by hand): a new person when there are enough of them.
func (m *faceMatcher) alike(f faceVec, list []faceVec) []faceVec {
	group := []faceVec{f}
	for _, o := range list {
		if o.person == "" && !o.pending && !o.manual && o.id != f.id && dot(f.vec, o.vec) >= m.group {
			group = append(group, o)
		}
	}
	return group
}

// taken says whether a face is on someone now.
func taken(list []faceVec, id string) bool {
	for _, o := range list {
		if o.id == id {
			return o.person != ""
		}
	}
	return false
}

func (s *Service) setFacePerson(ctx context.Context, owner int64, faces []faceVec, person string) error {
	for _, f := range faces {
		if _, err := s.w.ExecContext(ctx, `UPDATE native_faces SET person_id=?, pending=0 WHERE id=?`, person, f.id); err != nil {
			return err
		}
		f.person, f.pending = person, false
		s.faceUpdate(owner, f)
	}
	return nil
}

// ---- people: hide, merge, their face picture ----

var _ library.PeopleEditor = (*Lib)(nil)

// UpdatePerson names a person, hides or shows them, or sets their birthday.
func (l *Lib) UpdatePerson(ctx context.Context, id string, p library.PersonPatch) (*library.Person, error) {
	if _, err := l.Person(ctx, id); err != nil {
		return nil, err
	}
	sets, args := []string{"updated_at=?"}, []any{l.s.stamp()}
	if p.Name != nil {
		sets, args = append(sets, "name=?"), append(args, strings.TrimSpace(*p.Name))
	}
	if p.Hidden != nil {
		sets, args = append(sets, "hidden=?"), append(args, *p.Hidden)
	}
	if p.BirthDate != nil {
		sets, args = append(sets, "birth_date=?"), append(args, strings.TrimSpace(*p.BirthDate))
	}
	args = append(args, id, l.u.ID)
	if _, err := l.s.w.ExecContext(ctx, `UPDATE native_people SET `+strings.Join(sets, ", ")+` WHERE id=? AND owner_id=?`, args...); err != nil {
		return nil, err
	}
	if p.CoverAssetID != nil && *p.CoverAssetID != "" {
		if err := l.setCover(ctx, id, *p.CoverAssetID); err != nil {
			return nil, err
		}
	}
	return l.Person(ctx, id)
}

// MergePeople puts the faces of other people on one person and removes the
// others (they were the same person). The person kept takes a name from the
// others when it has none.
func (l *Lib) MergePeople(ctx context.Context, into string, ids []string) (*library.Person, error) {
	keep, err := l.Person(ctx, into)
	if err != nil {
		return nil, err
	}
	tx, err := l.s.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	name := keep.Name
	for _, id := range ids {
		if id == into {
			continue
		}
		var other string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM native_people WHERE id=? AND owner_id=?`, id, l.u.ID).Scan(&other); errors.Is(err, sql.ErrNoRows) {
			return nil, library.Errorf(library.ErrNotFound, "no such person: "+id)
		} else if err != nil {
			return nil, err
		}
		if name == "" && other != "" {
			name = other
		}
		if _, err := tx.ExecContext(ctx, `UPDATE native_faces SET person_id=? WHERE person_id=?`, into, id); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM native_people WHERE id=? AND owner_id=?`, id, l.u.ID); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE native_people SET name=?, updated_at=? WHERE id=?`, name, l.s.stamp(), into); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	l.s.facesChanged(l.u.ID)
	return l.Person(ctx, into)
}

// PersonThumbnail is a person's face, cut from a photo's preview: the face
// chosen for them, else their biggest face on a photo not in the trash.
func (l *Lib) PersonThumbnail(ctx context.Context, id string) (*library.Media, error) {
	if _, err := l.Person(ctx, id); err != nil {
		return nil, err
	}
	var fid, aid string
	var owner int64
	var b mlclient.Box
	err := l.s.qr(ctx, `SELECT f.id, f.asset_id, a.owner_id, f.x1, f.y1, f.x2, f.y2 FROM native_faces f JOIN native_assets a ON a.id=f.asset_id
		WHERE f.person_id=? AND a.trashed_at IS NULL AND a.thumb_at<>''
		ORDER BY f.id = (SELECT face_id FROM native_people WHERE id=?) DESC, f.source='native' DESC, (f.x2-f.x1)*(f.y2-f.y1) DESC LIMIT 1`, id, id).
		Scan(&fid, &aid, &owner, &b[0], &b[1], &b[2], &b[3])
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.Errorf(library.ErrNotFound, "no face picture yet")
	}
	if err != nil {
		return nil, err
	}
	rel := fmt.Sprintf("thumbs/%d/people/%s-%s.jpg", owner, id, fid)
	file := l.s.abs(rel)
	if _, err := os.Stat(file); err != nil {
		if err := l.s.cutFace(thumbPath(owner, aid, "preview"), b, file); err != nil {
			return nil, err
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	st, _ := f.Stat()
	h := map[string][]string{"Content-Type": {"image/jpeg"}, "Cache-Control": {"private, max-age=3600"}}
	return &library.Media{Status: 200, Header: h, Body: f, Content: f, ModTime: st.ModTime()}, nil
}

// cutFace cuts a square around a face (with some room) and keeps it as a 256 px JPEG.
func (s *Service) cutFace(previewRel string, b mlclient.Box, dst string) error {
	in, err := os.Open(s.abs(previewRel))
	if err != nil {
		return library.Errorf(library.ErrNotFound, "no face picture yet")
	}
	img, _, err := image.Decode(in)
	in.Close()
	if err != nil {
		return err
	}
	r := img.Bounds()
	w, h := float64(r.Dx()), float64(r.Dy())
	cx, cy := (b[0]+b[2])/2*w, (b[1]+b[3])/2*h
	side := max((b[2]-b[0])*w, (b[3]-b[1])*h) * 1.5
	side = min(side, w, h)
	x0 := int(max(0, min(cx-side/2, w-side)))
	y0 := int(max(0, min(cy-side/2, h-side)))
	src := image.Rect(r.Min.X+x0, r.Min.Y+y0, r.Min.X+x0+int(side), r.Min.Y+y0+int(side))
	out := image.NewRGBA(image.Rect(0, 0, 256, 256))
	draw.CatmullRom.Scale(out, out.Bounds(), img, src, draw.Src, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 85}); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
