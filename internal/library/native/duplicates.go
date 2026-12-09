package native

// Photos that look the same (docs/ml.md). Every photo's smart-search vector is
// compared with the person's other photos when it is made; two photos whose
// vectors are this close are the same picture (a copy saved again, sent back
// over a chat, a burst). They are kept in groups the person goes through:
// keep some, move the others to the trash. Photos of one stack (an edit and
// its original) and the parts of a Live Photo are never duplicates.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// dupMatch is how alike two photos' vectors are (cosine) to be duplicates.
// Measured 2026-12-07: a copy made 80 % smaller and saved again came out at
// 0.989 and 0.995 against its original (Immich's default of 0.99 misses the
// first); two different photos of the fixture library at 0.945 at most.
const dupMatch = 0.98

// jobDupes marks a photo checked for duplicates in native_ml (not a job of its own: it needs no add-on).
const jobDupes = "duplicates"

func dupTag(model string, match float64) string { return fmt.Sprintf("%s@%.3f", model, match) }

// checkDuplicates finds the photos one photo looks the same as and puts them in a group.
func (s *Service) checkDuplicates(ctx context.Context, owner int64, id, model string, vec []float32, match float64) error {
	if err := s.vecLoad(ctx, model); err != nil {
		return err
	}
	// the index is int8: a little room below the line, then each checked
	// exactly; only the owner's photos are ranked (another person's look-alikes
	// can't fill the 64)
	near := s.vec.nearestOwned(unitVec(vec), owner, 64, float32(match-0.01))
	return s.groupDuplicates(ctx, owner, id, model, vec, match, near)
}

// groupDuplicates checks the photos found near one photo against its full
// vector and puts those as close as the line in a group with it; the photo is
// marked checked either way.
func (s *Service) groupDuplicates(ctx context.Context, owner int64, id, model string, vec []float32, match float64, near []scored) error {
	v := unitVec(vec)
	var ids []string
	for _, c := range near {
		if c.id != id {
			ids = append(ids, c.id)
		}
	}
	var same []string
	if len(ids) > 0 {
		args := []any{owner, id}
		for _, x := range ids {
			args = append(args, x)
		}
		rows, err := s.r.QueryContext(ctx, `SELECT a.id, e.vec FROM native_assets a JOIN native_embeddings e ON e.asset_id=a.id
			WHERE a.owner_id=? AND a.trashed_at IS NULL AND a.locked=0 AND a.live_of IS NULL
			AND (a.stack_id IS NULL OR a.stack_id IS NOT (SELECT stack_id FROM native_assets WHERE id=?))
			AND a.id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x string
			var b []byte
			if err := rows.Scan(&x, &b); err != nil {
				rows.Close()
				return err
			}
			if float64(dot(v, unitVec(unpackVec(b)))) >= match {
				same = append(same, x)
			}
		}
		rows.Close()
	}
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(same) > 0 {
		members := append([]string{id}, same...)
		in := strings.TrimSuffix(strings.Repeat("?,", len(members)), ",")
		args := make([]any, len(members))
		for i, x := range members {
			args[i] = x
		}
		// one group: an existing group of any of them takes the others in
		var groups []string
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT group_id FROM native_duplicates WHERE asset_id IN (`+in+`) ORDER BY group_id`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var g string
			if rows.Scan(&g) == nil {
				groups = append(groups, g)
			}
		}
		rows.Close()
		gid := NewID()
		if len(groups) > 0 {
			gid = groups[0]
		}
		for _, g := range groups[min(1, len(groups)):] {
			if _, err := tx.ExecContext(ctx, `UPDATE native_duplicates SET group_id=? WHERE group_id=?`, gid, g); err != nil {
				return err
			}
		}
		for _, x := range members {
			if _, err := tx.ExecContext(ctx, `INSERT INTO native_duplicates(asset_id, group_id) VALUES(?,?)
				ON CONFLICT(asset_id) DO UPDATE SET group_id=excluded.group_id`, x, gid); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO native_ml(asset_id, kind, model, done_at) VALUES(?,?,?,?)
		ON CONFLICT(asset_id, kind) DO UPDATE SET model=excluded.model, done_at=excluded.done_at`, id, jobDupes, dupTag(model, match), s.stamp()); err != nil {
		return err
	}
	return tx.Commit()
}

// scanDuplicates checks every photo with a vector that wasn't checked with
// the current setting (photos moved in, read before duplicates were switched
// on, after the setting changed). One scan at a time; it returns how many it checked.
func (s *Service) scanDuplicates(ctx context.Context) int {
	if !s.dupScan.CompareAndSwap(false, true) {
		return 0
	}
	defer s.dupScan.Store(false)
	sw := s.MLSwitchesNow()
	if !sw.Duplicates {
		return 0
	}
	model := s.embedModel(ctx)
	if model == "" {
		return 0
	}
	tag := dupTag(model, sw.DuplicateMatch)
	// another setting: the groups found with it go, and everything is checked again
	var stale int
	_ = s.qr(ctx, `SELECT EXISTS (SELECT 1 FROM native_ml WHERE kind=? AND model<>?)`, jobDupes, tag).Scan(&stale)
	if stale == 1 {
		s.log.Info("duplicates: the setting changed, checking every photo again", "setting", tag)
		_, _ = s.w.ExecContext(ctx, `DELETE FROM native_duplicates`)
		_, _ = s.w.ExecContext(ctx, `DELETE FROM native_ml WHERE kind=? AND model<>?`, jobDupes, tag)
	}
	done := 0
	// a whole library to check (moved in, switched on, the setting changed):
	// every pair of the owner's photos at once (dupjoin.go), not photo by photo
	if owners, err := s.dupBacklog(ctx, model, tag); err == nil {
		for _, o := range owners {
			if ctx.Err() != nil || s.quiet.Load() {
				break
			}
			n, err := s.dupJoinScan(ctx, o, model, tag, sw.DuplicateMatch)
			done += n
			if err != nil {
				s.log.Warn("duplicates", "owner", o, "error", err)
				return done
			}
		}
	}
	for ctx.Err() == nil && !s.quiet.Load() {
		type item struct {
			id    string
			owner int64
			vec   []byte
		}
		rows, err := s.r.QueryContext(ctx, `SELECT a.id, a.owner_id, e.vec FROM native_embeddings e JOIN native_assets a ON a.id=e.asset_id
			WHERE e.model=? AND a.trashed_at IS NULL AND a.locked=0 AND a.live_of IS NULL
			AND NOT EXISTS (SELECT 1 FROM native_ml m WHERE m.asset_id=a.id AND m.kind=? AND m.model=?) LIMIT 200`, model, jobDupes, tag)
		if err != nil {
			s.log.Warn("duplicates", "error", err)
			return done
		}
		var batch []item
		for rows.Next() {
			var it item
			if rows.Scan(&it.id, &it.owner, &it.vec) == nil {
				batch = append(batch, it)
			}
		}
		rows.Close()
		if len(batch) == 0 {
			break
		}
		for _, it := range batch {
			if err := s.checkDuplicates(ctx, it.owner, it.id, model, unpackVec(it.vec), sw.DuplicateMatch); err != nil {
				s.log.Warn("duplicates", "asset", it.id, "error", err)
				return done
			}
			done++
		}
	}
	if done > 0 {
		s.log.Info("duplicates: photos checked", "count", done)
	}
	return done
}

// dupJoinMin is how many photos an owner has waiting to be checked for the
// scan to compare every pair of theirs at once instead of photo by photo.
// Measured 2026-12-07 (docs/ml.md): at 100,000 photos one photo takes about
// 60 ms, the whole join about a minute, so a thousand photos are about even.
var dupJoinMin = 1000

// dupBacklog are the owners with at least dupJoinMin photos to check.
func (s *Service) dupBacklog(ctx context.Context, model, tag string) ([]int64, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT a.owner_id FROM native_embeddings e JOIN native_assets a ON a.id=e.asset_id
		WHERE e.model=? AND a.trashed_at IS NULL AND a.locked=0 AND a.live_of IS NULL
		AND NOT EXISTS (SELECT 1 FROM native_ml m WHERE m.asset_id=a.id AND m.kind=? AND m.model=?)
		GROUP BY a.owner_id HAVING COUNT(1) >= ?`, model, jobDupes, tag, dupJoinMin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var o int64
		if err := rows.Scan(&o); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// dupJoinScan checks an owner's waiting photos with one join over all their
// photos: those with a photo near them are grouped as one by one, the rest
// marked checked many at a time.
func (s *Service) dupJoinScan(ctx context.Context, owner int64, model, tag string, match float64) (int, error) {
	if err := s.vecLoad(ctx, model); err != nil {
		return 0, err
	}
	all, js := s.vec.ownedSet(owner)
	pairs := js.pairs(float32(match - 0.01))
	near := map[string][]scored{}
	for _, p := range pairs {
		a, b := all[p[0]], all[p[1]]
		near[a] = append(near[a], scored{id: b})
		near[b] = append(near[b], scored{id: a})
	}
	rows, err := s.r.QueryContext(ctx, `SELECT a.id FROM native_embeddings e JOIN native_assets a ON a.id=e.asset_id
		WHERE a.owner_id=? AND e.model=? AND a.trashed_at IS NULL AND a.locked=0 AND a.live_of IS NULL
		AND NOT EXISTS (SELECT 1 FROM native_ml m WHERE m.asset_id=a.id AND m.kind=? AND m.model=?)`, owner, model, jobDupes, tag)
	if err != nil {
		return 0, err
	}
	var waiting []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			waiting = append(waiting, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	done := 0
	var alone []string
	flush := func() error {
		if len(alone) == 0 {
			return nil
		}
		tx, err := s.w.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		now := s.stamp()
		for _, id := range alone {
			if _, err := tx.ExecContext(ctx, `INSERT INTO native_ml(asset_id, kind, model, done_at) VALUES(?,?,?,?)
				ON CONFLICT(asset_id, kind) DO UPDATE SET model=excluded.model, done_at=excluded.done_at`, id, jobDupes, tag, now); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		done += len(alone)
		alone = alone[:0]
		return nil
	}
	for _, id := range waiting {
		if ctx.Err() != nil || s.quiet.Load() {
			break
		}
		nb := near[id]
		if len(nb) == 0 {
			if alone = append(alone, id); len(alone) >= 500 {
				if err := flush(); err != nil {
					return done, err
				}
			}
			continue
		}
		var b []byte
		if err := s.qr(ctx, `SELECT vec FROM native_embeddings WHERE asset_id=? AND model=?`, id, model).Scan(&b); err != nil {
			continue // gone meanwhile: the photo-by-photo pass after this sees to it
		}
		if err := s.groupDuplicates(ctx, owner, id, model, unpackVec(b), match, nb); err != nil {
			return done, err
		}
		done++
	}
	return done, flush()
}

// embedModel is the model of the picture vectors kept (the add-on's, else the one most vectors have).
func (s *Service) embedModel(ctx context.Context) string {
	if h, _ := s.MLHealth(ctx, false); h != nil {
		if m, ok := h.Ready(jobEmbed); ok {
			return m
		}
	}
	var m string
	_ = s.qr(ctx, `SELECT model FROM native_embeddings GROUP BY model ORDER BY COUNT(1) DESC LIMIT 1`).Scan(&m)
	return m
}

var _ library.Deduper = (*Lib)(nil)

// Duplicates are the person's groups of photos that look the same, newest first.
func (l *Lib) Duplicates(ctx context.Context) ([]library.DuplicateGroup, error) {
	rows, err := l.s.r.QueryContext(ctx, `SELECT d.group_id, `+rowCols+` FROM native_duplicates d JOIN native_assets a ON a.id=d.asset_id
		WHERE a.owner_id=? AND a.trashed_at IS NULL AND a.locked=0 ORDER BY a.sort_at DESC, a.id`, l.u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byGroup := map[string]*library.DuplicateGroup{}
	var order []string
	for rows.Next() {
		var g string
		a, err := scanRow(prefixed{rows, &g})
		if err != nil {
			return nil, err
		}
		grp := byGroup[g]
		if grp == nil {
			grp = &library.DuplicateGroup{ID: g}
			byGroup[g] = grp
			order = append(order, g)
		}
		grp.Assets = append(grp.Assets, a.toAsset(true, nil))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []library.DuplicateGroup{}
	for _, g := range order {
		if grp := byGroup[g]; len(grp.Assets) > 1 {
			// the biggest picture first: the one to keep, most often
			sort.SliceStable(grp.Assets, func(i, j int) bool {
				a, b := grp.Assets[i], grp.Assets[j]
				if a.Width*a.Height != b.Width*b.Height {
					return a.Width*a.Height > b.Width*b.Height
				}
				return a.Size > b.Size
			})
			out = append(out, *grp)
		}
	}
	return out, nil
}

// ResolveDuplicates keeps some photos of a group and trashes the others; the group ends.
func (l *Lib) ResolveDuplicates(ctx context.Context, groupID string, keep, trash []string) error {
	members := map[string]bool{}
	rows, err := l.s.r.QueryContext(ctx, `SELECT d.asset_id FROM native_duplicates d JOIN native_assets a ON a.id=d.asset_id
		WHERE d.group_id=? AND a.owner_id=?`, groupID, l.u.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			members[id] = true
		}
	}
	rows.Close()
	if len(members) == 0 {
		return library.Errorf(library.ErrNotFound, "no such group of duplicates")
	}
	trash = l.s.resolve(ctx, trash)
	for _, id := range append(l.s.resolve(ctx, keep), trash...) {
		if !members[id] {
			return library.Errorf(library.ErrInvalid, "a photo isn't in this group: "+id)
		}
	}
	if len(trash) > 0 {
		if err := l.Trash(ctx, trash, false); err != nil {
			return err
		}
	}
	_, err = l.s.w.ExecContext(ctx, `DELETE FROM native_duplicates WHERE group_id=?`, groupID)
	return err
}

// prefixed scans a leading column before a row's columns.
type prefixed struct {
	sc   scanner
	head *string
}

func (p prefixed) Scan(dest ...any) error { return p.sc.Scan(append([]any{p.head}, dest...)...) }
