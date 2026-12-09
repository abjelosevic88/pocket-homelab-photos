package native

import (
	"bytes"
	"context"
	"crypto/sha1"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// TestScaleLatency fills a catalog with PPHOTOS_SCALE photos (100000 for the
// benchmark's S100) straight in SQLite, as the bench's S100 looks once
// processed: 2005–2025, 3/4 with a place in one of 40 cities, 5 % Live Photo
// videos (not in the timeline), a few stacks, a 512-number smart-search vector
// each. Then it asks what the latency bench asks, warm, one at a time, and
// prints p50 / p95. Off unless PPHOTOS_SCALE is set (it takes a minute or two).
func TestScaleLatency(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("PPHOTOS_SCALE"))
	if n <= 0 {
		t.Skip("PPHOTOS_SCALE not set")
	}
	e := newEnv(t)
	f := newFakeML()
	withML(e, f, MLSwitches{SmartSearch: true}.Normalized())
	ctx := context.Background()
	const dim = 512
	rng := rand.New(rand.NewPCG(100, 1))
	unit := func(v []float32) []float32 { return unitVec(v) }
	// 60 things photos show; each photo is one of them plus noise
	concepts := make([][]float32, 60)
	for i := range concepts {
		v := make([]float32, dim)
		for j := range v {
			v[j] = float32(rng.NormFloat64())
		}
		concepts[i] = unit(v)
	}
	for i, c := range concepts[:10] {
		f.texts[fmt.Sprintf("thing %d", i)] = c
	}
	for _, p := range neutralPrompts {
		v := make([]float32, dim)
		for j := range v {
			v[j] = float32(rng.NormFloat64())
		}
		f.texts[p] = unit(v)
	}
	cities := make([]string, 40)
	for i := range cities {
		cities[i] = fmt.Sprintf("City%02d", i)
	}

	start := time.Now()
	tx, err := e.st.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ins, err := tx.Prepare(`INSERT INTO native_assets(id, owner_id, checksum, path, name, mime, kind, size, sort_at, taken_local, added_at, status, thumb_at, meta_at, width, height, city, country, lat, lon, live_of, stack_id, thumbhash)
		VALUES(?,?,?,?,?,?,?,1,?,?,?,'ready','2026-12-07T00:00:00Z','2026-12-07T00:00:00Z',1700,1275,?,?,?,?,?,?,'1QcSHQRnh493V4dIh4eXh1h4kJUI')`)
	if err != nil {
		t.Fatal(err)
	}
	emb, err := tx.Prepare(`INSERT INTO native_embeddings(asset_id, model, vec) VALUES(?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2005, 1, 1, 0, 0, 0, 0, time.UTC)
	span := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Sub(t0)
	var lastStill string
	stacks := 0
	for i := range n {
		id := NewID()
		at := t0.Add(time.Duration(rng.Int64N(int64(span)))).Format("2006-01-02T15:04:05")
		city, country := "", ""
		var lat, lon any
		if rng.IntN(4) > 0 {
			c := rng.IntN(len(cities))
			city, country, lat, lon = cities[c], "Country", float64(c), float64(c)
		}
		kind, mime, name := "image", "image/jpeg", fmt.Sprintf("IMG_%06d.jpg", i)
		var liveOf, stack any
		if i%20 == 19 && lastStill != "" {
			kind, mime, name, liveOf = "video", "video/quicktime", fmt.Sprintf("IMG_%06d.mov", i), lastStill
		}
		if i%500 == 7 { // a stack of this one alone: the subquery runs, the photo shows
			stack = fmt.Sprintf("stack-%d", stacks)
			if _, err := tx.Exec(`INSERT INTO native_stacks(id, owner_id, primary_id, created_at) VALUES(?,?,?,?)`, stack, e.a.u.ID, id, at); err != nil {
				t.Fatal(err)
			}
			stacks++
		}
		if _, err := ins.Exec(id, e.a.u.ID, fmt.Sprintf("%x", sha1.Sum([]byte(id))), "originals/"+id, name, mime, kind, at, at, at, city, country, lat, lon, liveOf, stack); err != nil {
			t.Fatal(err)
		}
		if kind == "image" {
			lastStill = id
			c := concepts[rng.IntN(len(concepts))]
			v := make([]float32, dim)
			for j := range v {
				v[j] = c[j] + float32(rng.NormFloat64())*0.06
			}
			if _, err := emb.Exec(id, "clip-test", packVec(unit(v))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB.Exec(`ANALYZE`); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d photos in %s", n, time.Since(start).Round(time.Second))

	if os.Getenv("PPHOTOS_SCALE_PLAN") != "" {
		where, args := e.a.where(ctx, library.Query{})
		for _, sql := range []string{`SELECT substr(a.sort_at,1,7) m, COUNT(1) FROM native_assets a WHERE ` + where + ` GROUP BY m ORDER BY m DESC`, `SELECT a.id FROM native_assets a WHERE ` + where} {
			rows, err := e.st.Read.Query(`EXPLAIN QUERY PLAN `+sql, args...)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id, parent, notused int
				var detail string
				rows.Scan(&id, &parent, &notused, &detail)
				t.Log("plan:", detail)
			}
			rows.Close()
		}
	}
	// the months the bench asks: the biggest with at most 1000 photos
	buckets, err := e.a.Timeline(ctx, library.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var months []library.Bucket
	for _, b := range buckets {
		if b.Count <= 1000 {
			months = append(months, b)
		}
	}
	slices.SortFunc(months, func(x, y library.Bucket) int { return y.Count - x.Count })
	months = months[:5]
	monthQ := func(i int) library.Query {
		d, _ := time.Parse("2006-01-02", months[i%5].Date)
		return library.Query{From: d.Format("2006-01-02"), Until: d.AddDate(0, 1, 0).Add(-time.Second).Format(time.RFC3339)}
	}
	qs := []struct {
		name string
		do   func(i int) error
	}{
		{"buckets", func(int) error { _, err := e.a.Timeline(ctx, library.Query{}); return err }},
		{"buckets_changed", func(i int) error { // the first ask after a change (a photo made a favourite)
			if _, err := e.st.DB.Exec(`UPDATE native_assets SET favorite=1-favorite WHERE rowid=?`, 1+i); err != nil {
				return err
			}
			_, err := e.a.Timeline(ctx, library.Query{})
			return err
		}},
		{"month", func(i int) error { q := monthQ(i); q.Limit = 1000; _, err := e.a.Search(ctx, q); return err }},
		{"page120", func(i int) error { q := monthQ(i); q.Limit = 120; _, err := e.a.Search(ctx, q); return err }},
		{"city", func(i int) error {
			_, err := e.a.Search(ctx, library.Query{Text: cities[i%10], Limit: 1000})
			return err
		}},
		{"city_filter", func(i int) error {
			_, err := e.a.Search(ctx, library.Query{City: cities[i%10], Limit: 1000})
			return err
		}},
		{"smart_changed", func(i int) error {
			if _, err := e.st.DB.Exec(`UPDATE native_assets SET favorite=1-favorite WHERE rowid=?`, 1+i); err != nil {
				return err
			}
			_, err := e.a.Search(ctx, library.Query{Text: fmt.Sprintf("thing %d", i%10), Match: "smart", Limit: 100})
			return err
		}},
		{"smart", func(i int) error {
			_, err := e.a.Search(ctx, library.Query{Text: fmt.Sprintf("thing %d", i%10), Match: "smart", Limit: 100})
			return err
		}},
	}
	reps := 200
	if r, _ := strconv.Atoi(os.Getenv("PPHOTOS_SCALE_REPS")); r > 0 {
		reps = r
	}
	for _, q := range qs {
		for i := range 10 { // warm-up
			if err := q.do(i); err != nil {
				t.Fatal(q.name, err)
			}
		}
		ds := make([]time.Duration, reps)
		for i := range reps {
			s := time.Now()
			if err := q.do(i); err != nil {
				t.Fatal(q.name, err)
			}
			ds[i] = time.Since(s)
		}
		slices.Sort(ds)
		ms := func(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/100) / 10 }
		t.Logf("%-12s p50 %7.1f ms   p95 %7.1f ms", q.name, ms(ds[reps/2]), ms(ds[reps*95/100]))
	}
}

// TestScaleIngest times taking PPHOTOS_INGEST small photos in, one at a time
// and four at once (as the watched folder or a bulk import would). Off
// unless PPHOTOS_INGEST is set.
func TestScaleIngest(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("PPHOTOS_INGEST"))
	if n <= 0 {
		t.Skip("PPHOTOS_INGEST not set")
	}
	base := picture(t, 1)
	pics := make([][]byte, n)
	for i := range pics {
		pics[i] = append(slices.Clip(base), fmt.Sprintf("%08d", i)...)
	}
	for _, par := range []int{4} {
		e := newEnv(t)
		ctx := context.Background()
		lctx, stop := context.WithCancel(ctx)
		if os.Getenv("PPHOTOS_INGEST_LOAD") != "" {
			// the jobs' disk writes: 3 writers of 2 MB pictures, each synced
			blob := make([]byte, 2<<20)
			for w := range 3 {
				go func() {
					p := filepath.Join(e.dir, fmt.Sprintf("load-%d", w))
					for lctx.Err() == nil {
						f, err := os.Create(p)
						if err != nil {
							return
						}
						_, _ = f.Write(blob)
						_ = f.Sync()
						f.Close()
					}
				}()
			}
		}
		start := time.Now()
		next := make(chan int)
		done := make(chan error, par)
		for range par {
			go func() {
				for i := range next {
					if _, err := e.a.Upload(ctx, library.Upload{Name: fmt.Sprintf("IMG_%06d.JPG", i), Body: bytes.NewReader(pics[i])}); err != nil {
						done <- err
						return
					}
				}
				done <- nil
			}()
		}
		lap := time.Now()
		for i := range n {
			next <- i
			if i > 0 && i%5000 == 0 {
				t.Logf("  %d at once: %d in, the last 5000 at %.0f a second", par, i, 5000/time.Since(lap).Seconds())
				lap = time.Now()
			}
		}
		close(next)
		for range par {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		el := time.Since(start)
		stop()
		t.Logf("%d at once: %d photos in %s, %.0f a second", par, n, el.Round(time.Millisecond), float64(n)/el.Seconds())
	}
}
