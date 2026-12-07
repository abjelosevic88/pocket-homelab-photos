package librarytest

import (
	"bytes"
	"image/jpeg"
	"math"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/cloud"
)

func TestPhotoCarriesItsEXIF(t *testing.T) {
	when := time.Date(2019, 12, 7, 14, 30, 5, 0, time.UTC)
	b := Photo(Shot{Taken: when, Lat: 43.3438, Lon: -17.8078, Make: "Pocket", Model: "Test Camera", Descripton: "a bridge"})
	if _, err := jpeg.Decode(bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	m, err := cloud.ReadMeta(bytes.NewReader(b), int64(len(b)), "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if m.Taken.Format("2006-01-02T15:04:05") != "2019-12-07T14:30:05" || m.Make != "Pocket" || m.Model != "Test Camera" {
		t.Fatalf("meta: %+v", m)
	}
	if m.Lat == nil || math.Abs(*m.Lat-43.3438) > 0.001 || math.Abs(*m.Lon+17.8078) > 0.001 {
		t.Fatalf("gps: %v %v", m.Lat, m.Lon)
	}
	if bytes.Equal(b, Photo(Shot{Taken: when})) {
		t.Fatal("two photos with the same bytes")
	}
}
