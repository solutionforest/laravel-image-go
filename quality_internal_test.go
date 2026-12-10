package image

import (
	"bytes"
	stdimage "image"
	"image/color"
	"image/png"
	"math"
	"testing"
)

// valueNoise returns smooth value noise in -0.5..0.5 with the given cell size.
func valueNoise(seed uint32, w, h, cell int) []float64 {
	gw, gh := w/cell+2, h/cell+2
	grid := make([]float64, gw*gh)
	for i := range grid {
		seed = seed*1_103_515_245 + 12345
		grid[i] = float64(seed>>16&0xffff)/65535 - 0.5
	}
	out := make([]float64, w*h)
	for y := range h {
		for x := range w {
			gx, gy := float64(x)/float64(cell), float64(y)/float64(cell)
			ix, iy := int(gx), int(gy)
			tx, ty := gx-float64(ix), gy-float64(iy)
			tx, ty = tx*tx*(3-2*tx), ty*ty*(3-2*ty)
			a := grid[iy*gw+ix]*(1-tx) + grid[iy*gw+ix+1]*tx
			b := grid[(iy+1)*gw+ix]*(1-tx) + grid[(iy+1)*gw+ix+1]*tx
			out[y*w+x] = a*(1-ty) + b*ty
		}
	}
	return out
}

// photoLike builds a deterministic image with a natural 1/f-style spectrum and a hard edge.
func photoLike(w, h int) *stdimage.NRGBA {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	var channels [3][]float64
	for c := range 3 {
		acc := make([]float64, w*h)
		amp := 160.0
		for cell, octave := 128, 0; cell >= 1; cell, octave = cell/2, octave+1 {
			n := valueNoise(uint32(c*97+octave*13+1), w, h, cell)
			for i := range acc {
				acc[i] += n[i] * amp
			}
			amp *= 0.55
		}
		channels[c] = acc
	}
	clamp := func(v float64) uint8 { return uint8(math.Max(0, math.Min(255, v))) }
	for y := range h {
		for x := range w {
			i := y*w + x
			edge := 0.0
			if (x-w/3)*(x-w/3)+(y-h/2)*(y-h/2) < (h/4)*(h/4) {
				edge = 50
			}
			img.SetNRGBA(x, y, color.NRGBA{
				R: clamp(128 + channels[0][i] + edge),
				G: clamp(120 + channels[1][i] - edge),
				B: clamp(100 + channels[2][i]),
				A: 255,
			})
		}
	}
	return img
}

func TestSSIMScoreDiscriminatesJPEGQuality(t *testing.T) {
	src := photoLike(384, 256)
	img := FromNRGBA(src, JPEG)
	low, err := img.Encode(JPEG, 10)
	if err != nil {
		t.Fatal(err)
	}
	high, err := img.Encode(JPEG, 90)
	if err != nil {
		t.Fatal(err)
	}
	lowScore, highScore := perceptualScore(src, low), perceptualScore(src, high)
	if lowScore >= AutoQualityEco.Target() {
		t.Fatalf("q=10 JPEG must fail the eco target, scored %.2f", lowScore)
	}
	if highScore < AutoQualityBest.Target() {
		t.Fatalf("q=90 JPEG must meet the best target, scored %.2f", highScore)
	}
	if identical := ssimScore(src, src); identical != 1 {
		t.Fatalf("identical images must score 1, got %f", identical)
	}
}

func TestAutoQualityTiersAreOrderedAndBeatFixedQ85(t *testing.T) {
	img := FromNRGBA(photoLike(512, 384), JPEG)
	fixed, err := img.Encode(JPEG, 85)
	if err != nil {
		t.Fatal(err)
	}
	sizes := map[AutoQuality]int{}
	for _, tier := range []AutoQuality{AutoQualityEco, AutoQualityStandard, AutoQualityBest} {
		data, err := img.EncodeAuto(JPEG, tier)
		if err != nil {
			t.Fatalf("EncodeAuto(%s): %v", tier, err)
		}
		sizes[tier] = len(data)
	}
	if sizes[AutoQualityEco] >= sizes[AutoQualityStandard] || sizes[AutoQualityStandard] >= sizes[AutoQualityBest] {
		t.Fatalf("tiers must be strictly ordered eco < auto < best, got %v", sizes)
	}
	if sizes[AutoQualityStandard] >= len(fixed) {
		t.Fatalf("q=auto (%d B) must beat fixed q=85 (%d B)", sizes[AutoQualityStandard], len(fixed))
	}
}

func TestSearchQualityFallsBackToHighestProbe(t *testing.T) {
	src := photoLike(32, 32)
	var probes []int
	data, err := searchQuality(src, 101, func(quality int) ([]byte, error) {
		probes = append(probes, quality)
		return []byte{byte(quality)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	highest := 0
	for _, q := range probes {
		highest = max(highest, q)
	}
	if int(data[0]) != highest {
		t.Fatalf("unreachable target must return the highest probe %d, got %d (probes %v)", highest, data[0], probes)
	}
}

func TestPNGStaysLosslessUntilQualityIsSet(t *testing.T) {
	src := photoLike(64, 64)
	isPaletted := func(data []byte) bool {
		decoded, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		_, ok := decoded.(*stdimage.Paletted)
		return ok
	}
	byDefault, err := FromNRGBA(src, PNG).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if isPaletted(byDefault) {
		t.Fatal("PNG without an explicit quality must stay lossless")
	}
	explicit, err := FromNRGBA(src, PNG).Quality(80).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if !isPaletted(explicit) {
		t.Fatal("PNG with Quality(80) must be palette-quantized")
	}
}

func TestStripICCAllowsQuantizedPNG(t *testing.T) {
	img := FromNRGBA(photoLike(32, 32), PNG).WithICCProfile([]byte("icc"))
	kept, err := img.Encode(PNG, 80)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, _ := png.Decode(bytes.NewReader(kept)); isPalettedImage(decoded) {
		t.Fatal("PNG that keeps its ICC profile must stay lossless")
	}
	stripped, err := img.StripICC().Encode(PNG, 80)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, _ := png.Decode(bytes.NewReader(stripped)); !isPalettedImage(decoded) {
		t.Fatal("icc=strip PNG at q<100 must be palette-quantized")
	}
}

func isPalettedImage(img stdimage.Image) bool {
	_, ok := img.(*stdimage.Paletted)
	return ok
}
