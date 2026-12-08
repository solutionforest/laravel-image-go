package image_test

import (
	"bytes"
	stdimage "image"
	"image/jpeg"
	"testing"

	image "github.com/solutionforest/laravel-image-go"
)

const (
	benchSourceW = 3000
	benchSourceH = 2000
)

// benchSink prevents the compiler from optimising the pipeline away.
var benchSink int

// syntheticJPEG builds a deterministic photo-like 3000x2000 JPEG once per run.
func syntheticJPEG(b *testing.B) []byte {
	b.Helper()

	canvas := stdimage.NewNRGBA(stdimage.Rect(0, 0, benchSourceW, benchSourceH))
	state := uint32(0x12345678)
	for y := 0; y < benchSourceH; y++ {
		for x := 0; x < benchSourceW; x++ {
			state = state*1664525 + 1013904223
			noise := uint8(state>>24) & 0x1f
			i := canvas.PixOffset(x, y)
			canvas.Pix[i+0] = uint8(x*255/benchSourceW) + noise
			canvas.Pix[i+1] = uint8(y*255/benchSourceH) + noise/2
			canvas.Pix[i+2] = uint8((x+y)*255/(benchSourceW+benchSourceH)) + noise
			canvas.Pix[i+3] = 0xff
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 90}); err != nil {
		b.Fatalf("encode synthetic source: %v", err)
	}
	return buf.Bytes()
}

func BenchmarkDecode(b *testing.B) {
	src := syntheticJPEG(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := image.FromBytes(src)
		if err != nil {
			b.Fatal(err)
		}
		w, h := img.Dimensions()
		benchSink = w * h
	}
}

func BenchmarkCoverJPEG(b *testing.B) {
	src := syntheticJPEG(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := image.FromBytes(src)
		if err != nil {
			b.Fatal(err)
		}
		out, err := img.Cover(400, 400).ToJPG().Quality(82).Bytes()
		if err != nil {
			b.Fatal(err)
		}
		benchSink = len(out)
	}
}

func BenchmarkCoverWebP(b *testing.B) {
	src := syntheticJPEG(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := image.FromBytes(src)
		if err != nil {
			b.Fatal(err)
		}
		out, err := img.Cover(400, 400).ToWebP().Quality(82).Bytes()
		if err != nil {
			b.Fatal(err)
		}
		benchSink = len(out)
	}
}

func BenchmarkFullPipelineWebP(b *testing.B) {
	src := syntheticJPEG(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := image.FromBytes(src)
		if err != nil {
			b.Fatal(err)
		}
		out, err := img.
			CoverAt(400, 400, image.Focal(0.5, 0.3)).
			Sharpen(15).
			Contrast(10).
			Filter(image.FilterWarm).
			ToWebP().
			Quality(82).
			Bytes()
		if err != nil {
			b.Fatal(err)
		}
		benchSink = len(out)
	}
}

func BenchmarkThumbnailWebP(b *testing.B) {
	src := syntheticJPEG(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := image.FromBytes(src)
		if err != nil {
			b.Fatal(err)
		}
		out, err := img.Cover(200, 200).ToWebP().Quality(80).Bytes()
		if err != nil {
			b.Fatal(err)
		}
		benchSink = len(out)
	}
}
