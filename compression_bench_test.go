package image

import (
	"bytes"
	stdimage "image"
	"image/color"
	"image/draw"
	"math"
	"os"
	"testing"
)

// This file produces the README compression benchmark table. It is gated behind an environment
// variable so the normal test suite stays fast (it is not run by `go test ./...` unless enabled):
//
//	COMPRESSION_BENCH=1 go test -run TestCompressionBenchmarkTable -v .
//
// The corpus is generated deterministically (no third-party images), so it is reproducible and
// licence-clean. Quality is the package's windowed-SSIM metric (0..100) measured after compositing
// the source and the output onto white, so alpha-carrying and flattened formats compare fairly.

const (
	benchPhotoW  = 3000
	benchPhotoH  = 2000
	benchScreenW = 1440
	benchScreenH = 900
	benchIconDim = 512
)

func benchPhoto() *stdimage.NRGBA {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, benchPhotoW, benchPhotoH))
	for y := range benchPhotoH {
		fy := float64(y) / benchPhotoH
		for x := range benchPhotoW {
			fx := float64(x) / benchPhotoW
			dx, dy := fx-0.68, fy-0.28
			sun := math.Max(0, 1-math.Hypot(dx, dy)*3.2)
			hills := 0.0
			if fy > 0.62 {
				hills = (math.Sin(fx*26)*0.5 + 0.5) * (fy - 0.62) * 2.4
			}
			texture := math.Sin(fx*37)*math.Cos(fy*41)*9 +
				math.Sin(fx*160)*math.Cos(fy*140)*5 +
				math.Sin(fx*520)*3 + math.Cos(fy*610)*3
			r := clampByte(30 + 110*fy + 190*sun + 60*hills + texture)
			g := clampByte(70 + 90*fy + 150*sun + 90*hills + texture)
			b := clampByte(150 - 70*fy + 90*sun + 40*hills + texture*0.8)
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = r, g, b, 255
		}
	}
	return img
}

func benchScreenshot() *stdimage.NRGBA {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, benchScreenW, benchScreenH))
	fillBenchRect(img, 0, 0, benchScreenW, benchScreenH, benchColor(250, 250, 252))
	fillBenchRect(img, 0, 0, benchScreenW, 64, benchColor(32, 78, 160))
	fillBenchRect(img, 0, 64, 220, benchScreenH-64, benchColor(238, 240, 245))
	fillBenchRect(img, 220, 64, 1, benchScreenH-64, benchColor(210, 214, 222))
	for row := range 12 {
		fillBenchRect(img, 24, 96+row*44, 172, 18, color.NRGBA{R: clampByte(float64(120 + row*4)), G: 128, B: 150, A: 255})
	}
	for card := range 6 {
		y := 100 + card*120
		fillBenchRect(img, 256, y, 260, 22, benchColor(40, 44, 52))
		for line := range 3 {
			fillBenchRect(img, 256, y+40+line*20, 900-line*120, 12, benchColor(90, 96, 108))
		}
		button := benchColor(52, 132, 228)
		if card%2 == 1 {
			button = benchColor(46, 168, 112)
		}
		fillBenchRect(img, 256, y+100, 120, 16, button)
	}
	return img
}

func benchIcon() *stdimage.NRGBA {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, benchIconDim, benchIconDim))
	centre := float64(benchIconDim) / 2
	const radius = 180.0
	for y := range benchIconDim {
		fy := float64(y) + 0.5
		for x := range benchIconDim {
			fx := float64(x) + 0.5
			shadowD := math.Hypot(fx-centre-18, fy-centre-22)
			shadow := math.Max(0, math.Min(1, (radius+26-shadowD)/26)) * 90
			c := color.NRGBA{A: clampByte(shadow)}
			if d := math.Hypot(fx-centre, fy-centre); d <= radius {
				cov := math.Max(0, math.Min(1, radius-d+1))
				t := fy / benchIconDim
				c = color.NRGBA{
					R: clampByte(40 + 180*t),
					G: clampByte(120 + 60*(1-t)),
					B: clampByte(230 - 100*t),
					A: clampByte(cov * 255),
				}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func fillBenchRect(img *stdimage.NRGBA, x, y, w, h int, c color.NRGBA) {
	for py := y; py < y+h && py < benchScreenH; py++ {
		for px := x; px < x+w && px < benchScreenW; px++ {
			img.SetNRGBA(px, py, c)
		}
	}
}

func benchColor(r, g, b uint8) color.NRGBA {
	return color.NRGBA{R: r, G: g, B: b, A: 255}
}

// compositeBenchWhite flattens an NRGBA image onto opaque white.
func compositeBenchWhite(img *stdimage.NRGBA) *stdimage.NRGBA {
	dst := stdimage.NewNRGBA(img.Bounds())
	for i := 0; i < len(dst.Pix); i += 4 {
		dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = 255, 255, 255, 255
	}
	draw.Draw(dst, dst.Bounds(), img, img.Bounds().Min, draw.Over)
	return dst
}

func benchQuality(source *stdimage.NRGBA, encoded []byte) float64 {
	probe, _, err := stdimage.Decode(bytes.NewReader(encoded))
	if err != nil {
		return math.NaN()
	}
	decoded := toNRGBA(probe)
	if decoded.Bounds().Dx() != source.Bounds().Dx() || decoded.Bounds().Dy() != source.Bounds().Dy() {
		return math.NaN()
	}
	// Report windowed SSIM on a 0..100 scale. (The q=auto search uses a steeper
	// 100-1000*(1-SSIM) mapping to spread out the narrow 0.97..0.99 band; that mapping saturates
	// at 0 for palette PNG, so the benchmark reports raw SSIMx100 for a readable score.)
	return ssimScore(compositeBenchWhite(source), compositeBenchWhite(decoded)) * 100
}

func TestCompressionBenchmarkTable(t *testing.T) {
	if os.Getenv("COMPRESSION_BENCH") == "" {
		t.Skip("set COMPRESSION_BENCH=1 to print the compression benchmark table")
	}

	corpus := []struct {
		name string
		img  *stdimage.NRGBA
	}{
		{"6 MP photo", benchPhoto()},
		{"UI screenshot", benchScreenshot()},
		{"transparent icon", benchIcon()},
	}

	t.Log("| Image | Variant | Size (KB) | SSIM x100 |")
	t.Log("| --- | --- | ---: | ---: |")
	for _, entry := range corpus {
		image := FromNRGBA(entry.img, PNG)
		encode := func(format Format, quality int) []byte {
			data, err := image.Encode(format, quality)
			if err != nil {
				t.Fatalf("%s %s: %v", entry.name, format, err)
			}
			return data
		}
		emit := func(variant string, data []byte) {
			score := benchQuality(entry.img, data)
			size := float64(len(data)) / 1024
			if math.IsNaN(score) {
				t.Logf("| %s | %s | %.1f | n/a |", entry.name, variant, size)
			} else {
				t.Logf("| %s | %s | %.1f | %.1f |", entry.name, variant, size, score)
			}
		}

		emit("PNG lossless", encode(PNG, 100))
		emit("PNG q=80", encode(PNG, 80))
		emit("JPEG q=85", encode(JPEG, 85))
		emit("WebP q=85", encode(WebP, 85))
		emit("AVIF q=85", encode(AVIF, 85))
		for _, tier := range []AutoQuality{AutoQualityEco, AutoQualityStandard, AutoQualityBest} {
			data, err := image.EncodeAuto(WebP, tier)
			if err != nil {
				t.Fatalf("%s WebP %s: %v", entry.name, tier, err)
			}
			emit("WebP q="+string(tier), data)
		}
	}
}
