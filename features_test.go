package image_test

import (
	"bytes"
	stdimage "image"
	"image/color"
	"strings"
	"testing"

	image "github.com/solutionforest/laravel-image-go"
)

func noiseNRGBA(width, height int) *stdimage.NRGBA {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, width, height))
	seed := uint32(0x12345678)
	for y := range height {
		for x := range width {
			seed = seed*1_103_515_245 + 12345
			a := uint8(255)
			if x >= width/2 {
				a = 0
			}
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(seed >> 16), G: uint8(seed >> 8), B: uint8(seed), A: a})
		}
	}
	return img
}

func TestEncodeAutoProducesDecodableOutput(t *testing.T) {
	img := image.FromNRGBA(noiseNRGBA(96, 96), image.PNG)
	for _, tier := range []image.AutoQuality{image.AutoQualityEco, image.AutoQualityStandard, image.AutoQualityBest} {
		data, err := img.EncodeAuto(image.JPEG, tier)
		if err != nil {
			t.Fatalf("EncodeAuto(%s): %v", tier, err)
		}
		decoded, _, err := stdimage.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("auto-quality JPEG must decode: %v", err)
		}
		if decoded.Bounds().Dx() != 96 || decoded.Bounds().Dy() != 96 {
			t.Fatalf("unexpected dimensions %v", decoded.Bounds())
		}
	}
}

func TestQuantizedPNGIsSmallerAndKeepsTransparency(t *testing.T) {
	img := image.FromNRGBA(noiseNRGBA(128, 128), image.PNG)
	lossless, err := img.Encode(image.PNG, 100)
	if err != nil {
		t.Fatal(err)
	}
	quantized, err := img.Encode(image.PNG, 80)
	if err != nil {
		t.Fatal(err)
	}
	if len(quantized) >= len(lossless) {
		t.Fatalf("quantized PNG (%d B) should beat lossless (%d B)", len(quantized), len(lossless))
	}
	decoded, _, err := stdimage.Decode(bytes.NewReader(quantized))
	if err != nil {
		t.Fatalf("quantized PNG must decode: %v", err)
	}
	if decoded.Bounds().Dx() != 128 {
		t.Fatalf("unexpected width %d", decoded.Bounds().Dx())
	}
	_, _, _, a0 := decoded.At(10, 10).RGBA()
	_, _, _, a1 := decoded.At(120, 10).RGBA()
	if a0 != 0xffff {
		t.Fatalf("opaque pixel lost its alpha: %d", a0)
	}
	if a1 != 0 {
		t.Fatalf("transparent pixel lost transparency: %d", a1)
	}
}

func TestSmartCoverAndTrimChangeGeometry(t *testing.T) {
	solid := image.NewCanvasWithColor(80, 80, image.RGB(255, 255, 255))
	cropped := solid.CoverAt(40, 40, image.Smart)
	if cropped.Width() != 40 || cropped.Height() != 40 {
		t.Fatalf("smart cover produced %dx%d", cropped.Width(), cropped.Height())
	}

	canvas := stdimage.NewNRGBA(stdimage.Rect(0, 0, 100, 100))
	for y := range 100 {
		for x := range 100 {
			canvas.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	for y := 40; y < 60; y++ {
		for x := 40; x < 60; x++ {
			canvas.SetNRGBA(x, y, color.NRGBA{A: 255})
		}
	}
	trimmed := image.FromNRGBA(canvas, image.PNG).Trim(10)
	if trimmed.Width() > 22 || trimmed.Height() > 22 {
		t.Fatalf("trim left %dx%d", trimmed.Width(), trimmed.Height())
	}
}

func TestThumbHashRoundTripsToDataURI(t *testing.T) {
	img := image.FromNRGBA(noiseNRGBA(64, 64), image.PNG)
	hash := img.ThumbHash()
	if len(hash) < 5 || len(hash) > 40 {
		t.Fatalf("unexpected ThumbHash length %d", len(hash))
	}
	uri, err := img.ThumbHashDataURI()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Fatalf("unexpected data URI prefix: %.40s", uri)
	}
}
