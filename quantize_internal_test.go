package image

import (
	"bytes"
	stdimage "image"
	"image/color"
	"image/png"
	"math"
	"testing"
)

// uiIcon builds a 256x256 RGBA icon: anti-aliased gradient disc with a soft drop shadow on a
// transparent background, plus a flat toolbar strip — typical UI/icon PNG content.
func uiIcon() *stdimage.NRGBA {
	const size = 256
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, size, size))
	for y := range size {
		for x := range size {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			var c color.NRGBA
			// soft shadow
			ds := math.Hypot(fx-134, fy-136) - 96
			if ds < 12 {
				c = color.NRGBA{A: uint8(math.Max(0, math.Min(1, (12-ds)/12)) * 90)}
			}
			d := math.Hypot(fx-128, fy-128) - 96
			if d < 1 {
				cov := math.Max(0, math.Min(1, 1-d))
				t := fy / size
				c = color.NRGBA{
					R: uint8(40 + 180*t), G: uint8(120 + 60*(1-t)), B: uint8(230 - 100*t),
					A: uint8(cov*255 + (1-cov)*float64(c.A)),
				}
			}
			if y >= 200 && y < 224 && x >= 32 && x < 224 {
				c = color.NRGBA{R: 245, G: 245, B: 250, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

// opaqueGradient builds a 256x32 fully opaque horizontal black-to-white gradient.
func opaqueGradient() *stdimage.NRGBA {
	const width, height = 256, 32
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			v := uint8(x)
			img.SetNRGBA(x, y, color.NRGBA{R: v, G: v, B: v, A: 255})
		}
	}
	return img
}

// TestOpaquePNGDithersToAvoidBanding checks that an opaque palette PNG uses error diffusion: with
// only two palette entries, a nearest-colour map would step between them once, while dithering
// alternates across the gradient.
func TestOpaquePNGDithersToAvoidBanding(t *testing.T) {
	img := opaqueGradient()
	data, err := encodeIndexedPNG(img, 2)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	paletted, ok := decoded.(*stdimage.Paletted)
	if !ok {
		t.Fatalf("expected an indexed (paletted) PNG, got %T", decoded)
	}
	transitions := 0
	y := 16
	for x := 1; x < 256; x++ {
		if paletted.ColorIndexAt(x, y) != paletted.ColorIndexAt(x-1, y) {
			transitions++
		}
	}
	if transitions < 10 {
		t.Fatalf("dithered gradient has only %d palette transitions on a row; expected alternation", transitions)
	}
}

func TestQuantizedPNGHalvesUIIconAndKeepsTransparency(t *testing.T) {
	img := FromNRGBA(uiIcon(), PNG)
	lossless, err := img.Encode(PNG, 100)
	if err != nil {
		t.Fatal(err)
	}
	quantized, err := img.Encode(PNG, 80)
	if err != nil {
		t.Fatal(err)
	}
	if len(quantized)*2 > len(lossless) {
		t.Fatalf("q=80 PNG (%d B) must be at most half of lossless (%d B)", len(quantized), len(lossless))
	}
	decoded, err := png.Decode(bytes.NewReader(quantized))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := decoded.At(2, 2).RGBA(); a != 0 {
		t.Fatalf("transparent corner must stay transparent, alpha=%d", a)
	}
	if _, _, _, a := decoded.At(128, 128).RGBA(); a != 0xffff {
		t.Fatalf("opaque centre must stay opaque, alpha=%d", a)
	}
}
