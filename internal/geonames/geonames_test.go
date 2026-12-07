package geonames

import "testing"

func TestLookup(t *testing.T) {
	for _, c := range []struct {
		lat, lon      float64
		city, country string
	}{
		{43.3438, 17.8078, "Mostar", "Bosnia and Herzegovina"},
		{44.8125, 20.4612, "Belgrade", "Serbia"},
		{48.8566, 2.3522, "Paris", "France"},
		{-33.8688, 151.2093, "Sydney", "Australia"},
		{64.1466, -21.9426, "Reykjavik", "Iceland"},
		{40.7128, -74.0060, "New York City", "United States"},
	} {
		p, ok := Lookup(c.lat, c.lon)
		if !ok || p.Country != c.country {
			t.Errorf("%v,%v: %+v %v, want %s, %s", c.lat, c.lon, p, ok, c.city, c.country)
		}
		if p.City != c.city {
			t.Logf("%v,%v: city %q (want about %q)", c.lat, c.lon, p.City, c.city)
		}
	}
	if p, ok := Lookup(0, -30); ok {
		t.Errorf("mid-Atlantic named %+v", p)
	}
	if _, ok := Lookup(91, 0); ok {
		t.Error("a point off the globe was named")
	}
}

func BenchmarkLookup(b *testing.B) {
	Lookup(0, 0)
	for i := 0; i < b.N; i++ {
		Lookup(43.3438+float64(i%100)/100, 17.8078)
	}
}
