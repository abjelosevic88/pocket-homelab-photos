package native

import (
	"math"
	"runtime"
	"sync"
	"sync/atomic"
)

// dupJoin finds every pair of an owner's photos whose vectors are this close
// at once, for the duplicates scan (a whole library checked: photos moved in,
// the feature switched on, the setting changed). Asking the index for each
// photo in turn compares every photo with every other twice and is slow at
// size (an hour at 100,000 photos, docs/ml.md); this compares each pair once,
// on half the cores, in whole numbers (the int8 vectors), and gives up on a pair
// as soon as the rest of the numbers can't bring it up to the line
// (Cauchy–Schwarz: what's left adds at most |a's rest|·|b's rest|). Exact: no
// pair at or above the line is missed; each one found is checked again
// against the full vectors before it is grouped.

// dupBlock is how many numbers are added up between two looks at the bound.
const dupBlock = 64

type joinSet struct {
	dim   int
	q     []int8    // n × dim
	scale []float32 // per vector
	rest  []float32 // n × blocks: |the vector after block b| (scaled)
}

func newJoinSet(dim int, q []int8, scale []float32) *joinSet {
	n := len(scale)
	blocks := (dim + dupBlock - 1) / dupBlock
	js := &joinSet{dim: dim, q: q, scale: scale, rest: make([]float32, n*blocks)}
	for i := range n {
		v := q[i*dim : (i+1)*dim]
		var tail int64
		for b := blocks - 1; b >= 0; b-- {
			js.rest[i*blocks+b] = float32(math.Sqrt(float64(tail))) * scale[i]
			for _, x := range v[b*dupBlock : min(dim, (b+1)*dupBlock)] {
				tail += int64(x) * int64(x)
			}
		}
	}
	return js
}

// pairs are the (i, j), i < j, whose vectors score at least floor.
func (js *joinSet) pairs(floor float32) [][2]int32 {
	n := len(js.scale)
	dim := js.dim
	blocks := (dim + dupBlock - 1) / dupBlock
	// half the cores: it runs in the background next to everything else on the box
	workers := max(1, runtime.GOMAXPROCS(0)/2)
	var next atomic.Int64
	var mu sync.Mutex
	var out [][2]int32
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var mine [][2]int32
			for {
				// rows come out unevenly sized (row i has n-i-1 pairs): small steps
				i := int(next.Add(1) - 1)
				if i >= n {
					break
				}
				a := js.q[i*dim : (i+1)*dim]
				sa := js.scale[i]
				if sa == 0 {
					continue
				}
				ra := js.rest[i*blocks : (i+1)*blocks]
			pair:
				for j := i + 1; j < n; j++ {
					sb := js.scale[j]
					if sb == 0 {
						continue
					}
					b := js.q[j*dim : (j+1)*dim]
					rb := js.rest[j*blocks : (j+1)*blocks]
					var s int32
					for blk := range blocks {
						lo, hi := blk*dupBlock, min(dim, (blk+1)*dupBlock)
						s += dot8(a[lo:hi], b[lo:hi])
						if float32(s)*sa*sb+ra[blk]*rb[blk] < floor {
							continue pair
						}
					}
					mine = append(mine, [2]int32{int32(i), int32(j)})
				}
			}
			mu.Lock()
			out = append(out, mine...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// dot8 is the dot product of two int8 vectors of the same length.
func dot8(a, b []int8) int32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 int32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		s0 += int32(a[i]) * int32(b[i])
		s1 += int32(a[i+1]) * int32(b[i+1])
		s2 += int32(a[i+2]) * int32(b[i+2])
		s3 += int32(a[i+3]) * int32(b[i+3])
	}
	for ; i < len(a); i++ {
		s0 += int32(a[i]) * int32(b[i])
	}
	return s0 + s1 + s2 + s3
}

// ownedSet copies an owner's vectors out of the index (for a join that runs
// without holding the index).
func (x *vecIndex) ownedSet(owner int64) (ids []string, js *joinSet) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var q []int8
	var scale []float32
	for i := range x.ids {
		if x.owner[i] != owner {
			continue
		}
		ids = append(ids, x.ids[i])
		q = append(q, x.q[i*x.dim:(i+1)*x.dim]...)
		scale = append(scale, x.scale[i])
	}
	return ids, newJoinSet(x.dim, q, scale)
}
