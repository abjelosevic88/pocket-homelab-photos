package native

import (
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"sort"
	"strconv"
	"testing"
	"time"
)

// synthLibrary is n CLIP-like unit vectors of 512 numbers: a large part
// shared by every photo (CLIP's photos score 0.4–0.6 against each other), a
// part shared by a scene (2,000 scenes: photos of one score about 0.75), the
// photo's own part; then copies (1 %: a photo saved again, 0.985–0.999) and
// bursts (1 %: 3–8 shots in a row, 0.95–0.995 against the first).
func synthLibrary(n int, seed uint64) [][]float32 {
	const dim = 512
	r := rand.New(rand.NewPCG(seed, 1))
	gauss := func() []float32 {
		v := make([]float32, dim)
		for i := range v {
			v[i] = float32(r.NormFloat64())
		}
		return unitVec(v)
	}
	mix := func(parts [][]float32, w []float64) []float32 {
		v := make([]float32, dim)
		for k, p := range parts {
			for i := range v {
				v[i] += float32(w[k]) * p[i]
			}
		}
		return unitVec(v)
	}
	mean := gauss()
	scenes := make([][]float32, 2000)
	for i := range scenes {
		scenes[i] = gauss()
	}
	near := func(v []float32, cos float64) []float32 {
		// a unit vector at this cosine from v
		return mix([][]float32{v, gauss()}, []float64{cos, math.Sqrt(1 - cos*cos)})
	}
	out := make([][]float32, 0, n)
	for len(out) < n {
		switch x := r.Float64(); {
		case x < 0.01 && len(out) > 0:
			out = append(out, near(out[r.IntN(len(out))], 0.985+0.014*r.Float64()))
		case x < 0.02 && len(out) > 0:
			first := out[r.IntN(len(out))]
			for range 2 + r.IntN(6) {
				if len(out) < n {
					out = append(out, near(first, 0.95+0.045*r.Float64()))
				}
			}
		default:
			out = append(out, mix([][]float32{mean, scenes[r.IntN(len(scenes))], gauss()}, []float64{0.72, 0.6, 0.55}))
		}
	}
	return out
}

func indexOf(vs [][]float32) *vecIndex {
	x := &vecIndex{loaded: true, model: "m"}
	for i, v := range vs {
		x.putLocked(strconv.Itoa(i), 1, v)
	}
	return x
}

// lshPairs is the index tried against the join: random hyperplanes through the
// library's mean, tables of bits; photos landing in one bucket of any table
// are compared. Approximate: a pair can land apart in every table.
func lshPairs(x *vecIndex, vs [][]float32, bits, tables int, floor float32) ([][2]int32, int) {
	dim := x.dim
	r := rand.New(rand.NewPCG(7, 7))
	mean := make([]float32, dim)
	for _, v := range vs {
		for i := range v {
			mean[i] += v[i] / float32(len(vs))
		}
	}
	planes := make([][]float32, bits*tables)
	for p := range planes {
		v := make([]float32, dim)
		for i := range v {
			v[i] = float32(r.NormFloat64())
		}
		planes[p] = v
	}
	seen := map[[2]int32]bool{}
	var out [][2]int32
	compared := 0
	for t := range tables {
		buckets := map[uint32][]int32{}
		for i, v := range vs {
			var sig uint32
			for b := range bits {
				pl := planes[t*bits+b]
				var s float32
				for k := range v {
					s += (v[k] - mean[k]) * pl[k]
				}
				if s > 0 {
					sig |= 1 << b
				}
			}
			buckets[sig] = append(buckets[sig], int32(i))
		}
		for _, m := range buckets {
			for a := 0; a < len(m); a++ {
				for b := a + 1; b < len(m); b++ {
					k := [2]int32{m[a], m[b]}
					if seen[k] {
						continue
					}
					seen[k] = true
					compared++
					if x.at(int(m[a]), vs[m[b]]) >= floor {
						out = append(out, k)
					}
				}
			}
		}
	}
	return out, compared
}

func sortPairs(p [][2]int32) [][2]int32 {
	for i := range p {
		if p[i][0] > p[i][1] {
			p[i][0], p[i][1] = p[i][1], p[i][0]
		}
	}
	sort.Slice(p, func(i, j int) bool { return p[i][0] < p[j][0] || p[i][0] == p[j][0] && p[i][1] < p[j][1] })
	return p
}

// The join finds exactly the pairs asking the index photo by photo finds.
func TestDupJoinMatchesTheIndex(t *testing.T) {
	vs := synthLibrary(3000, 3)
	x := indexOf(vs)
	floor := float32(dupMatch - 0.01)
	want := map[[2]int32]bool{}
	for i, v := range vs {
		for _, c := range x.nearestOwned(v, 1, 1<<30, floor) {
			j, _ := strconv.Atoi(c.id)
			if j > i {
				want[[2]int32{int32(i), int32(j)}] = true
			}
		}
	}
	_, js := x.ownedSet(1)
	got := js.pairs(floor)
	if len(want) < 30 {
		t.Fatalf("the synthetic library has only %d pairs", len(want))
	}
	// the index scores the float query against int8, the join int8 against
	// int8: a pair right at the line may fall either side, nothing else
	miss := 0
	have := map[[2]int32]bool{}
	for _, p := range got {
		have[p] = true
		if !want[p] {
			if s := dot(vs[p[0]], vs[p[1]]); math.Abs(float64(s-floor)) > 0.003 {
				t.Fatalf("join found %v at %.4f, the index didn't", p, s)
			}
		}
	}
	for p := range want {
		if !have[p] {
			if s := dot(vs[p[0]], vs[p[1]]); math.Abs(float64(s-floor)) > 0.003 {
				t.Fatalf("join missed %v at %.4f", p, s)
			}
			miss++
		}
	}
	t.Logf("%d pairs, the join %d (%d at the line differ)", len(want), len(got), miss)
}

// Phase 2's benchmark: duplicates across a 100,000-photo library. Run with
// POCKET_DUP_BENCH=100000 go test -run TestDupBenchmark -v ./internal/library/native/
func TestDupBenchmark(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("POCKET_DUP_BENCH"))
	if n == 0 {
		t.Skip("POCKET_DUP_BENCH=<photos> runs it")
	}
	t0 := time.Now()
	vs := synthLibrary(n, 1)
	x := indexOf(vs)
	t.Logf("%d photos, %d numbers each, made in %v; index %.1f MB", n, x.dim, time.Since(t0).Round(time.Millisecond), float64(len(x.q)+4*len(x.scale))/1e6)
	floor := float32(dupMatch - 0.01)

	// how alike photos are: a sample of pairs
	r := rand.New(rand.NewPCG(2, 2))
	var sum float64
	for range 20000 {
		sum += float64(dot(vs[r.IntN(n)], vs[r.IntN(n)]))
	}
	t.Logf("two photos at random score %.2f on average", sum/20000)

	// 1. today: every photo asks the index (a sample, times n)
	sample := 300
	t0 = time.Now()
	for i := range sample {
		x.nearestOwned(vs[i*n/sample], 1, 64, floor)
	}
	per := time.Since(t0) / time.Duration(sample)
	t.Logf("photo by photo: %v a photo, %v for all (one core)", per, (per * time.Duration(n)).Round(time.Second))

	// 2. the join (exact)
	t0 = time.Now()
	_, js := x.ownedSet(1)
	exact := sortPairs(js.pairs(floor))
	join := time.Since(t0)
	t.Logf("join: %d pairs in %v (%d of %d cores)", len(exact), join.Round(time.Millisecond), max(1, runtime.GOMAXPROCS(0)/2), runtime.GOMAXPROCS(0))

	// 3. LSH (approximate): how many pairs of the join it finds, and when
	for _, c := range []struct{ bits, tables int }{{16, 24}, {20, 32}} {
		t0 = time.Now()
		got, compared := lshPairs(x, vs, c.bits, c.tables, floor)
		el := time.Since(t0)
		have := map[[2]int32]bool{}
		for _, p := range sortPairs(got) {
			have[p] = true
		}
		found := 0
		for _, p := range exact {
			if have[p] {
				found++
			}
		}
		t.Logf("LSH %d bits × %d tables: %d of %d pairs (%.2f %%) in %v, %.1f M pairs compared (one core)",
			c.bits, c.tables, found, len(exact), 100*float64(found)/float64(max(1, len(exact))), el.Round(time.Millisecond), float64(compared)/1e6)
	}
	fmt.Fprintln(os.Stderr)
}
