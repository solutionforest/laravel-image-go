//go:build vips && cgo

package image_test

import (
	"testing"

	image "github.com/solutionforest/laravel-image-go"
)

// vipsCoverPipeline mirrors the dynamic route's cover 400x400 path: shrink-on-load with a cover
// hint, resize/filters in our code (none here), then encode.
func vipsCoverPipeline(b *testing.B, format image.Format) {
	b.Helper()
	driver, err := image.NewVipsDriver()
	if err != nil {
		b.Fatalf("NewVipsDriver: %v", err)
	}
	src := syntheticJPEG(b)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		img, err := image.FromBytesWithCoverHintAndDriver(src, 40_000_000, driver, 400, 400)
		if err != nil {
			b.Fatal(err)
		}
		out, err := img.Cover(400, 400).Encode(format, 82)
		if err != nil {
			b.Fatal(err)
		}
		benchSink = len(out)
	}
}

func BenchmarkVipsCoverJPEG(b *testing.B) { vipsCoverPipeline(b, image.JPEG) }
func BenchmarkVipsCoverWebP(b *testing.B) { vipsCoverPipeline(b, image.WebP) }
func BenchmarkVipsCoverAVIF(b *testing.B) { vipsCoverPipeline(b, image.AVIF) }
