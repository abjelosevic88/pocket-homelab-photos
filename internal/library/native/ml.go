package native

// The ML add-on (docs/ml.md): smart search, faces and text in photos, each
// switched on by itself. The add-on is reached over HTTP (internal/mlclient)
// and keeps nothing; its answers are kept here (migration 0007). Whatever it
// does is worked through by jobs like the pictures are; a job waits (without
// counting as failed) while the add-on is down, and a catch-up ("scan
// missing") queues every photo it hasn't read yet: when a feature is switched
// on late, after failures, when the add-on's model changes, and after a
// library is moved in. Browsing never waits for it; search falls back to the
// metadata search while it is away.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mlclient"
)

// The ML jobs: one per photo and feature.
const (
	jobEmbed = "embed"
	jobFaces = "faces"
	jobOCR   = "ocr"
)

var mlJobs = []string{jobEmbed, jobFaces, jobOCR}

// ML is the add-on as the library uses it (*mlclient.Client; a fake in tests).
type ML interface {
	Health(ctx context.Context) (*mlclient.Health, error)
	EmbedImage(ctx context.Context, jpeg []byte) ([]float32, string, error)
	EmbedText(ctx context.Context, text, language string) ([]float32, string, error)
	Faces(ctx context.Context, jpeg []byte, boxes []mlclient.Box, model ...string) (*mlclient.FacesResult, error)
	OCR(ctx context.Context, jpeg []byte) (*mlclient.OCRResult, error)
}

// MLSwitches are the features the admin switched on and how they are tuned
// (Settings → Your photo library). A zero number is the default.
type MLSwitches struct {
	SmartSearch bool `json:"smart_search"`
	Faces       bool `json:"faces"`
	OCR         bool `json:"ocr"`
	Duplicates  bool `json:"duplicates"` // photos that look the same (from smart search's picture vectors)

	SearchLanguage string  `json:"search_language,omitempty"` // english (default) | multilingual
	SearchCutoff   float64 `json:"search_cutoff,omitempty"`   // smart search keeps photos scoring this much and up (smartFloor)
	FaceModel      string  `json:"face_model,omitempty"`      // sface (default, 37 MB fast) | buffalo_l (182 MB high accuracy)
	FaceMatch      float64 `json:"face_match,omitempty"`      // how alike a face is to a person's faces taken together (centroid) to go on them, and unknown faces to each other (faceMatch)
	FaceMinGroup   int     `json:"face_min_group,omitempty"`  // alike unknown faces that make a new person (faceMinGroup)
	DuplicateMatch float64 `json:"duplicate_match,omitempty"` // how alike two photos are to be duplicates (dupMatch)
}

// Defaults and the ranges the settings may take.
const (
	DefaultSearchCutoff   = smartFloor
	DefaultFaceMatch      = faceMatch
	DefaultFaceMinGroup   = faceMinGroup
	DefaultDuplicateMatch = dupMatch
)

// Normalized is the settings with defaults in place of zeros and numbers kept in range.
func (w MLSwitches) Normalized() MLSwitches {
	clamp := func(v, def, lo, hi float64) float64 {
		if v == 0 {
			return def
		}
		return math.Min(hi, math.Max(lo, v))
	}
	w.SearchCutoff = clamp(w.SearchCutoff, smartFloor, 0.005, 0.04)
	w.FaceMatch = clamp(w.FaceMatch, faceMatch, 0.3, 0.7)
	w.DuplicateMatch = clamp(w.DuplicateMatch, dupMatch, 0.95, 0.999)
	if w.FaceMinGroup == 0 {
		w.FaceMinGroup = faceMinGroup
	}
	w.FaceMinGroup = min(10, max(2, w.FaceMinGroup))
	if w.SearchLanguage != mlclient.AnyLanguage {
		w.SearchLanguage = mlclient.English
	}
	if w.FaceModel != mlclient.FaceModelBuffaloL {
		w.FaceModel = mlclient.FaceModelSFace
	}
	return w
}

// on says whether a job runs: pictures are read for smart search and for duplicates.
func (w MLSwitches) on(job string) bool {
	switch job {
	case jobEmbed:
		return w.SmartSearch || w.Duplicates
	case jobFaces:
		return w.Faces
	case jobOCR:
		return w.OCR
	}
	return false
}

// shown says whether a feature is on as the person sees it.
func (w MLSwitches) shown(job string) bool {
	if job == jobEmbed {
		return w.SmartSearch
	}
	return w.on(job)
}

// mlState is the add-on as last seen.
type mlState struct {
	mu       sync.Mutex
	client   ML
	switches func() MLSwitches
	health   *mlclient.Health
	err      error
	checked  time.Time
	models   map[string]string // job → the model last caught up with (a change queues the library again)
}

// SetML connects the add-on (nil: none). switches says which features are on.
func (s *Service) SetML(client ML, switches func() MLSwitches) {
	s.ml.mu.Lock()
	s.ml.client, s.ml.switches = client, switches
	s.ml.health, s.ml.err, s.ml.checked = nil, nil, time.Time{}
	s.ml.mu.Unlock()
}

// MLConfigured says whether the add-on is set up at all (ML_URL).
func (s *Service) MLConfigured() bool {
	s.ml.mu.Lock()
	defer s.ml.mu.Unlock()
	return s.ml.client != nil
}

// MLSwitchesNow are the features switched on now.
func (s *Service) MLSwitchesNow() MLSwitches {
	s.ml.mu.Lock()
	f := s.ml.switches
	s.ml.mu.Unlock()
	if f == nil {
		return MLSwitches{}.Normalized()
	}
	return f().Normalized()
}

// MLHealth is the add-on's state, asked again when older than 15 s (force: now).
func (s *Service) MLHealth(ctx context.Context, force bool) (*mlclient.Health, error) {
	s.ml.mu.Lock()
	c := s.ml.client
	if c == nil {
		s.ml.mu.Unlock()
		return nil, nil
	}
	if !force && time.Since(s.ml.checked) < 15*time.Second {
		h, err := s.ml.health, s.ml.err
		s.ml.mu.Unlock()
		return h, err
	}
	s.ml.mu.Unlock()
	h, err := c.Health(ctx)
	if ctx.Err() != nil {
		return h, err
	}
	s.ml.mu.Lock()
	was := s.ml.health
	s.ml.health, s.ml.err, s.ml.checked = h, err, time.Now()
	s.ml.mu.Unlock()
	if (was == nil) != (h == nil) {
		if h != nil {
			s.log.Info("ML add-on is answering", "version", h.Version)
		} else {
			s.log.Warn("ML add-on isn't answering: smart search falls back to the metadata search; faces and text wait", "error", err)
		}
	}
	return h, err
}

// markMLDown is a call that found the add-on away: it is asked again in 15 s.
func (s *Service) markMLDown(err error) {
	s.ml.mu.Lock()
	if s.ml.health != nil {
		s.log.Warn("ML add-on stopped answering", "error", err)
	}
	s.ml.health, s.ml.err, s.ml.checked = nil, err, time.Now()
	s.ml.mu.Unlock()
}

// mlReady gives the add-on and the model of a job's feature when it is switched on and answering.
func (s *Service) mlReady(ctx context.Context, job string) (ML, string, bool) {
	s.ml.mu.Lock()
	c, sw := s.ml.client, s.ml.switches
	s.ml.mu.Unlock()
	if c == nil || sw == nil {
		return nil, "", false
	}
	cur := sw().Normalized()
	if !cur.on(job) {
		return nil, "", false
	}
	h, _ := s.MLHealth(ctx, false)
	feat := job
	if job == jobFaces && cur.FaceModel == mlclient.FaceModelBuffaloL {
		feat = mlclient.FacesBuffaloL
	}
	model, ok := h.Ready(feat)
	if !ok && feat == mlclient.FacesBuffaloL && h != nil {
		// Trigger on-demand download if the add-on supports faces_buffalo_l and it is still "off".
		if st, has := h.Features[mlclient.FacesBuffaloL]; has && st.State == "off" {
			go s.WarmFaceModel(context.Background())
		}
	}
	return c, model, ok
}

// mlWatch asks the add-on how it is every minute and catches up when it
// comes back, when a feature is switched on or its model changes.
func (s *Service) mlWatch(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	lastRetry := time.Now()
	for {
		retry := time.Since(lastRetry) > 24*time.Hour
		if retry {
			lastRetry = time.Now()
		}
		if s.MLConfigured() && !s.quiet.Load() {
			if _, err := s.MLHealth(ctx, true); err == nil {
				s.CatchUpML(ctx, retry)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// CatchUpML queues ML work for every photo a switched-on feature hasn't read
// with its current model ("scan missing"): photos moved in, added while the
// add-on was away, read with an older model. retryFailed queues the ones that
// failed again too. It does nothing for a feature that is off or not answering.
func (s *Service) CatchUpML(ctx context.Context, retryFailed bool) int {
	queued := 0
	for _, job := range mlJobs {
		_, model, ok := s.mlReady(ctx, job)
		if !ok {
			continue
		}
		s.ml.mu.Lock()
		if s.ml.models == nil {
			s.ml.models = map[string]string{}
		}
		changed := s.ml.models[job] != model
		s.ml.models[job] = model
		s.ml.mu.Unlock()
		if retryFailed {
			if _, err := s.w.ExecContext(ctx, `UPDATE native_jobs SET state='queued', attempts=0, error='', run_after=? WHERE kind=? AND state='failed'`, s.stamp(), job); err != nil {
				s.log.Warn("ML catch-up", "kind", job, "error", err)
			}
		}
		kind := ""
		if job == jobOCR {
			kind = ` AND a.kind='image'`
		}
		order := ""
		if job == jobFaces {
			// photos with faces moved in (or read by an earlier model) first: they make each person's reference
			order = ` ORDER BY EXISTS (SELECT 1 FROM native_faces f WHERE f.asset_id=a.id AND f.person_id IS NOT NULL AND (f.embedding IS NULL OR f.model<>'` + strings.ReplaceAll(model, "'", "''") + `')) DESC, a.sort_at DESC`
		} else {
			order = ` ORDER BY a.sort_at DESC`
		}
		now := s.stamp()
		res, err := s.w.ExecContext(ctx, `INSERT INTO native_jobs(kind, asset_id, run_after, created_at, updated_at)
			SELECT ?, a.id, ?, ?, ? FROM native_assets a WHERE a.thumb_at<>'' AND a.live_of IS NULL AND a.trashed_at IS NULL`+kind+`
			AND NOT EXISTS (SELECT 1 FROM native_ml m WHERE m.asset_id=a.id AND m.kind=? AND m.model=?)`+order+`
			ON CONFLICT(kind, asset_id) DO NOTHING`, job, now, now, now, job, model)
		if err != nil {
			s.log.Warn("ML catch-up", "kind", job, "error", err)
			continue
		}
		if n, _ := res.RowsAffected(); n > 0 {
			queued += int(n)
			s.log.Info("ML add-on: photos to read", "feature", job, "model", model, "count", n, "model_changed", changed)
		}
		if job == jobEmbed && changed {
			s.vec.reset()
		}
	}
	if queued > 0 {
		s.Kick()
	}
	if s.MLSwitchesNow().Duplicates {
		go s.scanDuplicates(context.WithoutCancel(ctx))
	}
	return queued
}

// queueML queues a photo's ML work once its pictures are made.
func (s *Service) queueML(ctx context.Context, a *row) {
	if a.LiveOf.Valid || a.TrashedAt.Valid {
		return
	}
	sw := s.MLSwitchesNow()
	if !s.MLConfigured() {
		return
	}
	for _, job := range mlJobs {
		if !sw.on(job) || (job == jobOCR && a.Kind != "image") {
			continue
		}
		_ = s.enqueue(ctx, job, a.ID)
	}
}

// mlWorker runs the jobs of one ML feature: only while it is switched on and
// the add-on answers, so nothing fails because the add-on is away.
func (s *Service) mlWorker(ctx context.Context, job string) {
	for ctx.Err() == nil {
		wake := s.woken()
		ok := false
		// an old library kept read-only after a switch isn't read any more
		if _, _, ready := s.mlReady(ctx, job); ready && !s.quiet.Load() {
			var err error
			ok, err = s.runOne(ctx, job)
			if err != nil && ctx.Err() == nil {
				s.log.Warn("ML jobs", "kind", job, "error", err)
			}
		}
		if ok {
			continue
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-time.After(15 * time.Second):
		}
	}
}

// preview is the picture the add-on reads: the 1440 px preview, upright.
func (s *Service) preview(a *row) ([]byte, error) {
	b, err := os.ReadFile(s.abs(thumbPath(a.Owner, a.ID, "preview")))
	if errors.Is(err, os.ErrNotExist) {
		// made again by the pictures' job; this one is tried again later
		_, _ = s.w.Exec(`UPDATE native_assets SET thumb_at='' WHERE id=?`, a.ID)
		_ = s.enqueue(context.Background(), jobThumbnail, a.ID)
		return nil, fmt.Errorf("the preview isn't made yet")
	}
	return b, err
}

func (s *Service) doML(ctx context.Context, job string, a *row) error {
	c, model, ok := s.mlReady(ctx, job)
	if !ok {
		return mlclient.ErrUnavailable
	}
	if a.LiveOf.Valid || (job == jobOCR && a.Kind != "image") {
		return s.mlDone(ctx, a.ID, job, model)
	}
	img, err := s.preview(a)
	if err != nil {
		return err
	}
	switch job {
	case jobEmbed:
		vec, m, err := c.EmbedImage(ctx, img)
		if err != nil {
			return err
		}
		if len(vec) == 0 {
			return fmt.Errorf("the ML add-on gave no vector")
		}
		if _, err := s.w.ExecContext(ctx, `INSERT INTO native_embeddings(asset_id, model, vec) VALUES(?,?,?)
			ON CONFLICT(asset_id) DO UPDATE SET model=excluded.model, vec=excluded.vec`, a.ID, m, packVec(vec)); err != nil {
			return err
		}
		s.vec.put(m, a.ID, a.Owner, vec)
		if sw := s.MLSwitchesNow(); sw.Duplicates {
			if err := s.checkDuplicates(ctx, a.Owner, a.ID, m, vec, sw.DuplicateMatch); err != nil {
				s.log.Warn("duplicates", "asset", a.ID, "error", err)
			}
		}
		return s.mlDone(ctx, a.ID, job, m)
	case jobOCR:
		r, err := c.OCR(ctx, img)
		if err != nil {
			return err
		}
		if _, err := s.w.ExecContext(ctx, `DELETE FROM native_ocr WHERE asset_id=?`, a.ID); err != nil {
			return err
		}
		if t := strings.TrimSpace(r.Text); t != "" {
			if _, err := s.w.ExecContext(ctx, `INSERT INTO native_ocr(asset_id, text) VALUES(?,?)`, a.ID, t); err != nil {
				return err
			}
		}
		return s.mlDone(ctx, a.ID, job, r.Model)
	case jobFaces:
		return s.doFaces(ctx, c, a, img)
	}
	return fmt.Errorf("unknown job %q", job)
}

func (s *Service) mlDone(ctx context.Context, id, job, model string) error {
	_, err := s.w.ExecContext(ctx, `INSERT INTO native_ml(asset_id, kind, model, done_at) VALUES(?,?,?,?)
		ON CONFLICT(asset_id, kind) DO UPDATE SET model=excluded.model, done_at=excluded.done_at`, id, job, model, s.stamp())
	return err
}

// MLProgress is how far each feature is through the library.
type MLProgress struct {
	Photos     int            `json:"photos"` // photos it reads (videos too, but not for text)
	Done       map[string]int `json:"done"`
	Queued     map[string]int `json:"queued"`
	Failed     map[string]int `json:"failed"`
	People     int            `json:"people"`
	Faces      int            `json:"faces"`
	Duplicates int            `json:"duplicates"` // photos in a group of duplicates
}

// MLProgress counts the work done and to do.
func (s *Service) MLProgress(ctx context.Context) (MLProgress, error) {
	p := MLProgress{Done: map[string]int{}, Queued: map[string]int{}, Failed: map[string]int{}}
	if err := s.qr(ctx, `SELECT COUNT(1) FROM native_assets WHERE live_of IS NULL AND trashed_at IS NULL AND status<>'new'`).Scan(&p.Photos); err != nil {
		return p, err
	}
	rows, err := s.r.QueryContext(ctx, `SELECT m.kind, COUNT(1) FROM native_ml m JOIN native_assets a ON a.id=m.asset_id WHERE a.trashed_at IS NULL GROUP BY m.kind`)
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var k string
		var n int
		if rows.Scan(&k, &n) == nil {
			p.Done[k] = n
		}
	}
	rows.Close()
	rows, err = s.r.QueryContext(ctx, `SELECT kind, state, COUNT(1) FROM native_jobs WHERE kind IN ('embed','faces','ocr') GROUP BY kind, state`)
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var k, st string
		var n int
		if rows.Scan(&k, &st, &n) == nil {
			if st == "failed" {
				p.Failed[k] += n
			} else {
				p.Queued[k] += n
			}
		}
	}
	rows.Close()
	_ = s.qr(ctx, `SELECT COUNT(1) FROM native_people`).Scan(&p.People)
	_ = s.qr(ctx, `SELECT COUNT(1) FROM native_faces`).Scan(&p.Faces)
	_ = s.qr(ctx, `SELECT COUNT(1) FROM native_duplicates d JOIN native_assets a ON a.id=d.asset_id WHERE a.trashed_at IS NULL`).Scan(&p.Duplicates)
	return p, nil
}

// mlFeature is how a feature of the add-on stands for the UI: hidden never
// (the Pocket library has all three), needs the add-on (or switching on), down
// for now, or working.
func (s *Service) mlFeature(ctx context.Context, job string) library.Feature {
	what := map[string]string{jobEmbed: "Smart search", jobFaces: "Finding faces", jobOCR: "Text in photos"}[job]
	fallback := map[string]string{
		jobEmbed: "; searching by file name, place, album and people works",
		jobFaces: "; the people moved in with the library are here",
		jobOCR:   "",
	}[job]
	if !s.MLConfigured() {
		return library.Feature{Status: core.PhotoFeatureNeedsAddon, Reason: what + " needs the ML add-on" + fallback}
	}
	if !s.MLSwitchesNow().shown(job) {
		return library.Feature{Status: core.PhotoFeatureNeedsAddon, Reason: what + " is switched off in Settings → Your photo library" + fallback}
	}
	h, err := s.MLHealth(ctx, false)
	if h == nil {
		r := what + " is unavailable: the ML add-on isn't answering" + fallback
		if err == nil {
			r = what + " is unavailable for now" + fallback
		}
		return library.Feature{Status: core.PhotoFeatureUnavailable, Reason: r}
	}
	st, ok := h.Features[job]
	switch {
	case !ok || st.State == "off":
		return library.Feature{Status: core.PhotoFeatureNeedsAddon, Reason: what + " isn't switched on in the ML add-on (ML_FEATURES)" + fallback}
	case st.State == "loading":
		return library.Feature{Status: core.PhotoFeatureUnavailable, Reason: what + " is starting (the ML add-on is loading its model)" + fallback}
	case st.State != "ready":
		return library.Feature{Status: core.PhotoFeatureUnavailable, Reason: what + " is unavailable: the ML add-on couldn't load its model" + fallback}
	}
	return library.Feature{Status: core.PhotoFeatureOK}
}

// ---- vectors ----

func packVec(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

func unpackVec(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

func unitVec(v []float32) []float32 {
	var n float64
	for _, f := range v {
		n += float64(f) * float64(f)
	}
	if n == 0 {
		return v
	}
	inv := float32(1 / math.Sqrt(n))
	out := make([]float32, len(v))
	for i, f := range v {
		out[i] = f * inv
	}
	return out
}

func dot(a, b []float32) float32 {
	var s float32
	for i := range min(len(a), len(b)) {
		s += a[i] * b[i]
	}
	return s
}

// vecIndex is every photo's smart-search vector in memory, as int8 with a
// scale each (about 9 MB for 18,000 photos at 512 numbers), searched by a
// plain loop: no vector extension, no CGO. Each vector knows its photo's
// owner, so a search ranks only among the photos the person may see.
type vecIndex struct {
	mu     sync.RWMutex
	model  string
	loaded bool
	dim    int
	ids    []string
	owner  []int64
	pos    map[string]int
	q      []int8
	scale  []float32
}

func (x *vecIndex) reset() {
	x.mu.Lock()
	x.loaded, x.model, x.ids, x.owner, x.pos, x.q, x.scale, x.dim = false, "", nil, nil, nil, nil, nil, 0
	x.mu.Unlock()
}

func quantize(v []float32, into []int8) float32 {
	var m float32
	for _, f := range v {
		m = max(m, float32(math.Abs(float64(f))))
	}
	if m == 0 {
		return 0
	}
	for i, f := range v {
		into[i] = int8(math.Round(float64(f / m * 127)))
	}
	return m / 127
}

// putLocked adds or replaces a photo's vector (x.mu held).
func (x *vecIndex) putLocked(id string, owner int64, v []float32) {
	if x.dim == 0 {
		x.dim = len(v)
	}
	if len(v) != x.dim {
		return
	}
	if x.pos == nil {
		x.pos = map[string]int{}
	}
	i, ok := x.pos[id]
	if !ok {
		i = len(x.ids)
		x.pos[id] = i
		x.ids = append(x.ids, id)
		x.owner = append(x.owner, owner)
		x.q = append(x.q, make([]int8, x.dim)...)
		x.scale = append(x.scale, 0)
	}
	x.owner[i] = owner
	x.scale[i] = quantize(v, x.q[i*x.dim:(i+1)*x.dim])
}

func (x *vecIndex) put(model, id string, owner int64, v []float32) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.loaded || x.model != model {
		return // read whole from the catalog at the next search
	}
	x.putLocked(id, owner, v)
}

// drop takes photos out (purged: their rows are gone): the last vector
// moves into each one's place, so the index stays packed.
func (x *vecIndex) drop(ids []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, id := range ids {
		i, ok := x.pos[id]
		if !ok {
			continue
		}
		last := len(x.ids) - 1
		if i != last {
			x.ids[i], x.owner[i], x.scale[i] = x.ids[last], x.owner[last], x.scale[last]
			copy(x.q[i*x.dim:(i+1)*x.dim], x.q[last*x.dim:(last+1)*x.dim])
			x.pos[x.ids[i]] = i
		}
		delete(x.pos, id)
		x.ids, x.owner, x.scale = x.ids[:last], x.owner[:last], x.scale[:last]
		x.q = x.q[:last*x.dim]
	}
}

// size is how many vectors are in memory.
func (x *vecIndex) size() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.ids)
}

// load reads the vectors of a model from the catalog (once).
func (s *Service) vecLoad(ctx context.Context, model string) error {
	x := &s.vec
	x.mu.RLock()
	ok := x.loaded && x.model == model
	x.mu.RUnlock()
	if ok {
		return nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.loaded && x.model == model {
		return nil
	}
	x.model, x.dim, x.ids, x.owner, x.pos, x.q, x.scale = model, 0, nil, nil, map[string]int{}, nil, nil
	rows, err := s.r.QueryContext(ctx, `SELECT e.asset_id, a.owner_id, e.vec FROM native_embeddings e JOIN native_assets a ON a.id=e.asset_id WHERE e.model=?`, model)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var owner int64
		var b []byte
		if err := rows.Scan(&id, &owner, &b); err != nil {
			return err
		}
		x.putLocked(id, owner, unpackVec(b))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	x.loaded = true
	return nil
}

type scored struct {
	id    string
	score float32
}

// at is the score of vector i against v (x.mu held).
func (x *vecIndex) at(i int, v []float32) float32 {
	q := x.q[i*x.dim : (i+1)*x.dim]
	var s float32
	for j, f := range v {
		s += float32(q[j]) * f
	}
	return s * x.scale[i]
}

// best keeps the n highest scores, closest first.
func best(out []scored, n int) []scored {
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].id < out[j].id
	})
	return out[:min(n, len(out))]
}

// nearestAmong are the n photos of among whose vectors are closest to v,
// closest first, those scoring at least floor. among is what the person may
// see (and the query's other filters let through): photos outside it are
// never ranked, so another person's library can't push them out of the n.
func (x *vecIndex) nearestAmong(v []float32, among []string, n int, floor float32) []scored {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if len(v) != x.dim || len(x.ids) == 0 {
		return nil
	}
	q := queryVec(v)
	out := rankParts(len(among), func(lo, hi int) []scored {
		var out []scored
		for _, id := range among[lo:hi] {
			i, ok := x.pos[id]
			if !ok {
				continue
			}
			if s := x.score(i, q); s >= floor {
				out = append(out, scored{id, s})
			}
		}
		return out
	})
	return best(out, n)
}

// nearestOwned are the n photos of one owner closest to v, closest first,
// those scoring at least floor.
func (x *vecIndex) nearestOwned(v []float32, owner int64, n int, floor float32) []scored {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if len(v) != x.dim || len(x.ids) == 0 {
		return nil
	}
	q := queryVec(v)
	out := rankParts(len(x.ids), func(lo, hi int) []scored {
		var out []scored
		for i := lo; i < hi; i++ {
			if x.owner[i] != owner {
				continue
			}
			if s := x.score(i, q); s >= floor {
				out = append(out, scored{x.ids[i], s})
			}
		}
		return out
	})
	return best(out, n)
}

// textVecs keeps the vectors of the last searches (a page of results asks again).
type textVecs struct {
	mu   sync.Mutex
	m    map[string][]float32
	keys []string
}

func (t *textVecs) get(k string) []float32 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.m[k]
}

func (t *textVecs) put(k string, v []float32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string][]float32{}
	}
	if _, ok := t.m[k]; !ok {
		t.keys = append(t.keys, k)
		if len(t.keys) > 64 {
			delete(t.m, t.keys[0])
			t.keys = t.keys[1:]
		}
	}
	t.m[k] = v
}

// Smart search's cut-off. CLIP's scores sit close together (a dog photo 0.25,
// any photo 0.18–0.22 for any words), and some pictures score high for every
// query. So a photo is scored against the words minus how it scores against
// words that say nothing ("a photo", …): what it shows of the query beyond
// what it shows of anything. Measured 2026-12-07 on the fixture library
// (matches +0.018 to +0.10, the rest +0.009 or below) and on 1,500 real
// photos (dogs down to about +0.02, cats to +0.015; "a giraffe", with no
// giraffe there, left 3 photos at +0.015 and up). Kept: +0.015 and up.
const smartFloor = 0.015

var neutralPrompts = []string{"a photo", "a picture", "an image of something", "a photo of a thing"}

// neutral is the vector of words that say nothing, per model and language (cached with the searches).
func (s *Service) neutral(ctx context.Context, c ML, model, lang string) ([]float32, error) {
	key := model + "\x00" + lang + "\x00\x00neutral"
	if v := s.texts.get(key); v != nil {
		return v, nil
	}
	var sum []float32
	for _, p := range neutralPrompts {
		vec, _, err := c.EmbedText(ctx, p, lang)
		if err != nil {
			return nil, err
		}
		v := unitVec(vec)
		if sum == nil {
			sum = make([]float32, len(v))
		}
		for i := range min(len(sum), len(v)) {
			sum[i] += v[i]
		}
	}
	n := unitVec(sum)
	s.texts.put(key, n)
	return n, nil
}

// smartCandidates are the photos that show the words, closest first (only
// those above the cut-off), ranked only among the photos among returns (what
// the person may see and the query lets through); false when smart search
// can't be used now (off, the add-on away, the other languages' model still
// loading): the caller searches the metadata instead.
func (s *Service) smartCandidates(ctx context.Context, text string, n int, among func() ([]string, error)) ([]scored, bool) {
	sw := s.MLSwitchesNow()
	if !sw.SmartSearch {
		return nil, false
	}
	c, model, ok := s.mlReady(ctx, jobEmbed)
	if !ok {
		return nil, false
	}
	lang := sw.SearchLanguage
	key := model + "\x00" + lang + "\x00" + strings.ToLower(strings.TrimSpace(text))
	v := s.texts.get(key)
	if v == nil {
		fail := func(err error) ([]scored, bool) {
			switch {
			case ctx.Err() != nil:
				// the person typed on (the browser dropped this search): nothing went wrong
			case errors.Is(err, mlclient.ErrLoading):
				s.log.Info("smart search: the add-on is loading the model for other languages; the metadata search answers meanwhile")
			case errors.Is(err, mlclient.ErrUnavailable):
				s.markMLDown(err)
				s.log.Warn("smart search: falling back to the metadata search", "error", err)
			default:
				s.log.Warn("smart search: falling back to the metadata search", "error", err)
			}
			return nil, false
		}
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		vec, _, err := c.EmbedText(tctx, text, lang)
		cancel()
		if err != nil {
			return fail(err)
		}
		v = unitVec(vec)
		tctx, cancel = context.WithTimeout(ctx, 20*time.Second)
		nv, err := s.neutral(tctx, c, model, lang)
		cancel()
		if err != nil {
			return fail(err)
		}
		// img·(t − n) = how it scores for the words minus for words that say nothing
		if len(nv) == len(v) {
			adj := make([]float32, len(v))
			for i := range v {
				adj[i] = v[i] - nv[i]
			}
			v = adj
		}
		s.texts.put(key, v)
	}
	if err := s.vecLoad(ctx, model); err != nil {
		s.log.Warn("smart search: vectors", "error", err)
		return nil, false
	}
	ids, err := among()
	if err != nil {
		s.log.Warn("smart search: the photos to rank", "error", err)
		return nil, false
	}
	return s.vec.nearestAmong(v, ids, n, float32(sw.SearchCutoff)), true
}

// WarmLanguage asks the add-on for the other languages' model now (it is
// fetched and loaded on first use), so the first search in it doesn't wait.
func (s *Service) WarmLanguage(ctx context.Context) {
	sw := s.MLSwitchesNow()
	c, _, ok := s.mlReady(ctx, jobEmbed)
	if !ok || sw.SearchLanguage != mlclient.AnyLanguage {
		return
	}
	_, _, _ = c.EmbedText(ctx, "a photo", sw.SearchLanguage)
}

// WarmFaceModel asks the add-on to fetch and load the high-accuracy face model
// (buffalo_l) when selected, so background face jobs can start as soon as it is ready.
func (s *Service) WarmFaceModel(ctx context.Context) {
	sw := s.MLSwitchesNow()
	if !sw.Faces || sw.FaceModel != mlclient.FaceModelBuffaloL {
		return
	}
	s.ml.mu.Lock()
	c := s.ml.client
	s.ml.mu.Unlock()
	if c == nil {
		return
	}
	_, _ = c.Faces(ctx, nil, nil, mlclient.FaceModelBuffaloL)
}
