package native

import (
	"encoding/base64"
	"image"
	"math"
)

// encodeThumbhash is a ThumbHash (a ~25-byte placeholder of a picture, the
// format by Evan Wallace, MIT) of an image, base64 as the contract carries it.
// The picture is sampled down to at most 100×100 first.
func encodeThumbhash(img image.Image) string {
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return ""
	}
	scale := math.Min(1, 100/math.Max(float64(b.Dx()), float64(b.Dy())))
	w := max(1, int(math.Round(float64(b.Dx())*scale)))
	h := max(1, int(math.Round(float64(b.Dy())*scale)))
	rgba := make([]float64, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			sx := b.Min.X + int(float64(x)/scale)
			sy := b.Min.Y + int(float64(y)/scale)
			r, g, bl, a := img.At(min(sx, b.Max.X-1), min(sy, b.Max.Y-1)).RGBA()
			i := (y*w + x) * 4
			rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = float64(r>>8), float64(g>>8), float64(bl>>8), float64(a>>8)
		}
	}
	return base64.StdEncoding.EncodeToString(rgbaToThumbhash(w, h, rgba))
}

func rgbaToThumbhash(w, h int, rgba []float64) []byte {
	n := w * h
	var avgR, avgG, avgB, avgA float64
	for i := 0; i < n; i++ {
		a := rgba[i*4+3] / 255
		avgR += a / 255 * rgba[i*4]
		avgG += a / 255 * rgba[i*4+1]
		avgB += a / 255 * rgba[i*4+2]
		avgA += a
	}
	if avgA > 0 {
		avgR /= avgA
		avgG /= avgA
		avgB /= avgA
	}
	hasAlpha := avgA < float64(n)
	lLimit := 7
	if hasAlpha {
		lLimit = 5
	}
	mx := float64(max(w, h))
	lx := max(1, int(math.Round(float64(lLimit*w)/mx)))
	ly := max(1, int(math.Round(float64(lLimit*h)/mx)))
	l := make([]float64, n)
	p := make([]float64, n)
	q := make([]float64, n)
	a := make([]float64, n)
	for i := 0; i < n; i++ {
		alpha := rgba[i*4+3] / 255
		r := avgR*(1-alpha) + alpha/255*rgba[i*4]
		g := avgG*(1-alpha) + alpha/255*rgba[i*4+1]
		bb := avgB*(1-alpha) + alpha/255*rgba[i*4+2]
		l[i] = (r + g + bb) / 3
		p[i] = (r+g)/2 - bb
		q[i] = r - g
		a[i] = alpha
	}
	encode := func(ch []float64, nx, ny int) (dc float64, ac []float64, scale float64) {
		fx := make([]float64, w)
		for cy := 0; cy < ny; cy++ {
			for cx := 0; cx*ny < nx*(ny-cy); cx++ {
				f := 0.0
				for x := 0; x < w; x++ {
					fx[x] = math.Cos(math.Pi / float64(w) * float64(cx) * (float64(x) + 0.5))
				}
				for y := 0; y < h; y++ {
					fy := math.Cos(math.Pi / float64(h) * float64(cy) * (float64(y) + 0.5))
					for x := 0; x < w; x++ {
						f += ch[x+y*w] * fx[x] * fy
					}
				}
				f /= float64(n)
				if cx > 0 || cy > 0 {
					ac = append(ac, f)
					scale = math.Max(scale, math.Abs(f))
				} else {
					dc = f
				}
			}
		}
		if scale > 0 {
			for i := range ac {
				ac[i] = 0.5 + 0.5/scale*ac[i]
			}
		}
		return
	}
	lDC, lAC, lScale := encode(l, max(3, lx), max(3, ly))
	pDC, pAC, pScale := encode(p, 3, 3)
	qDC, qAC, qScale := encode(q, 3, 3)
	var aDC, aScale float64
	var aAC []float64
	if hasAlpha {
		aDC, aAC, aScale = encode(a, 5, 5)
	}
	isLandscape := w > h
	r := func(v float64) uint32 { return uint32(math.Round(v)) }
	b2 := func(v bool) uint32 {
		if v {
			return 1
		}
		return 0
	}
	header24 := r(63*lDC) | r(31.5+31.5*pDC)<<6 | r(31.5+31.5*qDC)<<12 | r(31*lScale)<<18 | b2(hasAlpha)<<23
	lCount := lx
	if isLandscape {
		lCount = ly
	}
	header16 := uint32(lCount) | r(63*pScale)<<3 | r(63*qScale)<<9 | b2(isLandscape)<<15
	hash := []byte{byte(header24), byte(header24 >> 8), byte(header24 >> 16), byte(header16), byte(header16 >> 8)}
	acStart := 5
	if hasAlpha {
		hash = append(hash, byte(r(15*aDC)|r(15*aScale)<<4))
		acStart = 6
	}
	acs := [][]float64{lAC, pAC, qAC}
	if hasAlpha {
		acs = append(acs, aAC)
	}
	idx := 0
	for _, ac := range acs {
		for _, f := range ac {
			pos := acStart + idx>>1
			for len(hash) <= pos {
				hash = append(hash, 0)
			}
			hash[pos] |= byte(r(15*f) << ((idx & 1) << 2))
			idx++
		}
	}
	return hash
}
