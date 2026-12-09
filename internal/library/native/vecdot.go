package native

import (
	"math"
	"runtime"
	"sync"
)

// qvec is a search's vector as whole numbers (2^23 steps across its largest
// value: as fine as a float32), so a photo's int8 vector meets it in exact
// integer sums, four at a time: about four times the speed of the float loop,
// the same ranking.
type qvec struct {
	w     []int64
	scale float64
}

func queryVec(v []float32) qvec {
	var m float64
	for _, f := range v {
		m = max(m, math.Abs(float64(f)))
	}
	q := qvec{w: make([]int64, len(v))}
	if m == 0 {
		return q
	}
	k := float64(1<<23) / m
	for i, f := range v {
		q.w[i] = int64(math.Round(float64(f) * k))
	}
	q.scale = 1 / k
	return q
}

// score is photo i's closeness to q (x.mu held).
func (x *vecIndex) score(i int, q qvec) float32 {
	a := x.q[i*x.dim : (i+1)*x.dim]
	w := q.w[:len(a)]
	var s0, s1, s2, s3 int64
	j := 0
	for ; j+4 <= len(a); j += 4 {
		s0 += int64(a[j]) * w[j]
		s1 += int64(a[j+1]) * w[j+1]
		s2 += int64(a[j+2]) * w[j+2]
		s3 += int64(a[j+3]) * w[j+3]
	}
	for ; j < len(a); j++ {
		s0 += int64(a[j]) * w[j]
	}
	return float32(float64(s0+s1+s2+s3) * q.scale * float64(x.scale[i]))
}

// rankParts splits n photos over the cores for a search big enough to be
// worth it (part(lo, hi) scores photos lo..hi-1); the parts' results in order.
func rankParts(n int, part func(lo, hi int) []scored) []scored {
	const alone = 16384
	k := min(runtime.GOMAXPROCS(0), 4, (n+alone-1)/alone)
	if k <= 1 {
		return part(0, n)
	}
	res := make([][]scored, k)
	var wg sync.WaitGroup
	for p := range k {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[p] = part(n*p/k, n*(p+1)/k)
		}()
	}
	wg.Wait()
	var out []scored
	for _, r := range res {
		out = append(out, r...)
	}
	return out
}
