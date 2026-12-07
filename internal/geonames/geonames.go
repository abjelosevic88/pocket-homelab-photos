// Package geonames names the place at a point without asking anyone: the
// nearest town of at least 1,000 people from GeoNames (cities1000, CC BY 4.0,
// https://www.geonames.org), its region and its country. The Pocket library
// uses it for the place names of its photos; nothing leaves the box.
//
// The data (places.tsv.gz, about 2 MB) is made by scripts/geonames-build.py
// and loaded the first time a place is asked for (about 15 MB in memory).
package geonames

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"math"
	"strconv"
	"strings"
	"sync"
)

//go:embed places.tsv.gz
var data []byte

// MaxKM is how far the nearest town may be for a photo to be named after it.
const MaxKM = 60

// Place is a named place.
type Place struct {
	City, State, Country string
}

type town struct {
	name     string
	cc, a1   string
	lat, lon float32
	weight   float32 // how much nearer a bigger town counts as (km): 3 × log10 of its people
}

type index struct {
	towns     []town
	cells     map[int32][]int32 // 1° × 1° cells
	countries map[string]string
	admin1    map[string]string
}

var (
	once sync.Once
	idx  *index
)

func cell(lat, lon float64) int32 {
	la := int32(math.Floor(lat)) + 90
	lo := int32(math.Floor(lon)) + 180
	return la*360 + (lo%360+360)%360
}

func load() *index {
	x := &index{cells: map[int32][]int32{}, countries: map[string]string{}, admin1: map[string]string{}}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return x
	}
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		switch {
		case len(f) == 3 && f[0] == "C":
			x.countries[f[1]] = f[2]
		case len(f) == 3 && f[0] == "A":
			x.admin1[f[1]] = f[2]
		case len(f) == 6:
			lat, err1 := strconv.ParseFloat(f[3], 64)
			lon, err2 := strconv.ParseFloat(f[4], 64)
			if err1 != nil || err2 != nil {
				continue
			}
			pop, _ := strconv.Atoi(f[5])
			c := cell(lat, lon)
			x.cells[c] = append(x.cells[c], int32(len(x.towns)))
			x.towns = append(x.towns, town{name: f[0], cc: f[1], a1: f[2], lat: float32(lat), lon: float32(lon), weight: float32(3 * math.Log10(float64(max(pop, 1000))))})
		}
	}
	return x
}

// km is the distance between two points (haversine).
func km(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371.0
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp, dl := p2-p1, (lon2-lon1)*math.Pi/180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * r * math.Asin(math.Min(1, math.Sqrt(a)))
}

// Lookup names the place at a point: the nearest town within MaxKM (a big
// town counts as a few kilometres nearer than a village, so the middle of
// Belgrade is Belgrade, not the district the point is in), its region and
// country. ok is false when there is none (the open sea, the poles).
func Lookup(lat, lon float64) (Place, bool) {
	if math.IsNaN(lat) || math.IsNaN(lon) || math.Abs(lat) > 90 || math.Abs(lon) > 180 {
		return Place{}, false
	}
	once.Do(func() { idx = load() })
	best, bestKM, bestScore := int32(-1), math.Inf(1), math.Inf(1)
	// a degree of longitude shrinks towards the poles: look far enough east and west
	span := 1
	if c := math.Cos(lat * math.Pi / 180); c > 0.01 {
		span = min(int(math.Ceil(MaxKM/(111*c))), 180)
	} else {
		span = 180
	}
	for dl := -1; dl <= 1; dl++ {
		for dn := -span; dn <= span; dn++ {
			la := lat + float64(dl)
			if la < -90 || la >= 90 {
				continue
			}
			lo := lon + float64(dn)
			for _, i := range idx.cells[cell(la, lo)] {
				t := idx.towns[i]
				d := km(lat, lon, float64(t.lat), float64(t.lon))
				if d > MaxKM {
					continue
				}
				if score := d - float64(t.weight); score < bestScore {
					best, bestKM, bestScore = i, d, score
				}
			}
		}
	}
	if best < 0 || bestKM > MaxKM {
		return Place{}, false
	}
	t := idx.towns[best]
	return Place{City: t.name, State: idx.admin1[t.cc+"."+t.a1], Country: idx.countries[t.cc]}, true
}
