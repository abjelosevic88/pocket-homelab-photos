package librarytest

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"time"
)

// Shot is what a test photo says about itself in its EXIF.
type Shot struct {
	Taken      time.Time // DateTimeOriginal (the clock where it was taken)
	Lat, Lon   float64   // 0, 0 = no GPS
	Make       string
	Model      string
	Descripton string
}

// Photo is a small JPEG with EXIF (date, GPS, camera), different every call:
// the pixels carry random bits, so no library has seen these bytes before
// (a library keeps one original per checksum).
func Photo(s Shot) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 96, 64))
	var seed [12]byte
	_, _ = rand.Read(seed[:])
	for y := 0; y < 64; y++ {
		for x := 0; x < 96; x++ {
			img.Set(x, y, color.RGBA{seed[(x/8)%12] ^ uint8(x*2), seed[(y/8)%12] ^ uint8(y*3), uint8(x + y), 255})
		}
	}
	var j bytes.Buffer
	_ = jpeg.Encode(&j, img, &jpeg.Options{Quality: 90})
	raw := j.Bytes()
	app1 := exifSegment(s)
	out := make([]byte, 0, len(raw)+len(app1))
	out = append(out, raw[:2]...) // SOI
	out = append(out, app1...)
	return append(out, raw[2:]...)
}

// ---- a minimal EXIF writer: IFD0 (Make, Model, ImageDescription), the EXIF IFD (DateTimeOriginal) and GPS ----

type entry struct {
	tag, typ uint16
	count    uint32
	data     []byte // the value's bytes; 4 or fewer sit in the entry
}

func ascii(tag uint16, s string) entry {
	b := append([]byte(s), 0)
	return entry{tag: tag, typ: 2, count: uint32(len(b)), data: b}
}

func long(tag uint16, v uint32) entry {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return entry{tag: tag, typ: 4, count: 1, data: b}
}

func rationals(tag uint16, v ...[2]uint32) entry {
	b := make([]byte, 0, 8*len(v))
	for _, r := range v {
		b = binary.LittleEndian.AppendUint32(b, r[0])
		b = binary.LittleEndian.AppendUint32(b, r[1])
	}
	return entry{tag: tag, typ: 5, count: uint32(len(v)), data: b}
}

func dms(v float64) [][2]uint32 {
	v = math.Abs(v)
	d := math.Floor(v)
	m := math.Floor((v - d) * 60)
	sec := ((v-d)*60 - m) * 60
	return [][2]uint32{{uint32(d), 1}, {uint32(m), 1}, {uint32(math.Round(sec * 1000)), 1000}}
}

// ifd lays out one IFD at offset at; next is the offset of the following IFD (0: none).
func ifd(at uint32, es []entry, next uint32) []byte {
	size := 2 + 12*len(es) + 4
	extra := at + uint32(size)
	var head, tail []byte
	head = binary.LittleEndian.AppendUint16(head, uint16(len(es)))
	for _, e := range es {
		head = binary.LittleEndian.AppendUint16(head, e.tag)
		head = binary.LittleEndian.AppendUint16(head, e.typ)
		head = binary.LittleEndian.AppendUint32(head, e.count)
		if len(e.data) <= 4 {
			v := make([]byte, 4)
			copy(v, e.data)
			head = append(head, v...)
			continue
		}
		head = binary.LittleEndian.AppendUint32(head, extra+uint32(len(tail)))
		tail = append(tail, e.data...)
		if len(tail)%2 == 1 {
			tail = append(tail, 0)
		}
	}
	head = binary.LittleEndian.AppendUint32(head, next)
	return append(head, tail...)
}

func size(es []entry) uint32 {
	n := uint32(2 + 12*len(es) + 4)
	for _, e := range es {
		if len(e.data) > 4 {
			n += uint32(len(e.data) + len(e.data)%2)
		}
	}
	return n
}

func exifSegment(s Shot) []byte {
	exif := []entry{ascii(0x9003, s.Taken.Format("2006:01:02 15:04:05"))}
	var gps []entry
	if s.Lat != 0 || s.Lon != 0 {
		ns, ew := "N", "E"
		if s.Lat < 0 {
			ns = "S"
		}
		if s.Lon < 0 {
			ew = "W"
		}
		gps = []entry{{tag: 0, typ: 1, count: 4, data: []byte{2, 3, 0, 0}}, ascii(1, ns), rationals(2, dms(s.Lat)...), ascii(3, ew), rationals(4, dms(s.Lon)...)}
	}
	ifd0 := []entry{}
	if s.Make != "" {
		ifd0 = append(ifd0, ascii(0x010F, s.Make))
	}
	if s.Model != "" {
		ifd0 = append(ifd0, ascii(0x0110, s.Model))
	}
	if s.Descripton != "" {
		ifd0 = append([]entry{ascii(0x010E, s.Descripton)}, ifd0...)
	}
	// IFD0 entries must be in tag order; the pointers come last (0x8769, 0x8825)
	n0 := len(ifd0) + 1
	if gps != nil {
		n0++
	}
	at0 := uint32(8)
	sz0 := size(ifd0) + uint32(12*(n0-len(ifd0)))
	atExif := at0 + sz0
	atGPS := atExif + size(exif)
	ifd0 = append(ifd0, long(0x8769, atExif))
	if gps != nil {
		ifd0 = append(ifd0, long(0x8825, atGPS))
	}
	tiff := []byte{'I', 'I', 42, 0, 8, 0, 0, 0}
	tiff = append(tiff, ifd(at0, ifd0, 0)...)
	tiff = append(tiff, ifd(atExif, exif, 0)...)
	if gps != nil {
		tiff = append(tiff, ifd(atGPS, gps, 0)...)
	}
	body := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(body)+2))
	return append(seg, body...)
}
