package image

import (
	"bytes"
	stdimage "image"
	"math"
	"strconv"
	"strings"
)

// AutoQuality is a perceptual auto-quality tier requested through q=auto*.
type AutoQuality string

const (
	// AutoQualityEco targets the smallest output (score ≥ 70, mean SSIM ≥ 0.970).
	AutoQualityEco AutoQuality = "auto:eco"
	// AutoQualityStandard is the balanced default (score ≥ 80, mean SSIM ≥ 0.980).
	AutoQualityStandard AutoQuality = "auto"
	// AutoQualityBest targets the highest fidelity (score ≥ 88, mean SSIM ≥ 0.988).
	AutoQualityBest AutoQuality = "auto:best"
)

// Target returns the perceptual score target for the tier (0..100).
func (a AutoQuality) Target() float64 {
	switch a {
	case AutoQualityEco:
		return 70
	case AutoQualityBest:
		return 88
	default:
		return 80
	}
}

const (
	autoQualityUnset uint8 = iota
	autoQualityEcoBits
	autoQualityStandardBits
	autoQualityBestBits
)

func autoQualityBits(a AutoQuality) uint8 {
	switch a {
	case AutoQualityEco:
		return autoQualityEcoBits
	case AutoQualityBest:
		return autoQualityBestBits
	case AutoQualityStandard:
		return autoQualityStandardBits
	default:
		return autoQualityUnset
	}
}

func autoQualityString(bits uint8) AutoQuality {
	switch bits {
	case autoQualityEcoBits:
		return AutoQualityEco
	case autoQualityBestBits:
		return AutoQualityBest
	case autoQualityStandardBits:
		return AutoQualityStandard
	default:
		return ""
	}
}

func parseAutoQuality(raw string) (AutoQuality, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto":
		return AutoQualityStandard, true
	case "auto:eco":
		return AutoQualityEco, true
	case "auto:best":
		return AutoQualityBest, true
	default:
		return "", false
	}
}

func parseTrimTolerance(raw string) (int16, error) {
	if strings.EqualFold(strings.TrimSpace(raw), "true") {
		return -1, nil
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value < 1 || value > 100 {
		return 0, newInvalidParamError("trim must be true or a tolerance between 1 and 100")
	}
	return int16(value), nil //nolint:gosec // value is bounds-checked to 1..100 above.
}

// supportsQualitySearch reports whether format is lossy enough for the perceptual search.
func supportsQualitySearch(format Format) bool {
	return format == JPEG || format == WebP || format == AVIF
}

const (
	minProbeQuality = 10
	maxProbeQuality = 92
	maxProbes       = 4
)

// searchQuality runs a bounded binary search for the smallest quality meeting target and returns
// the encoded bytes. When no probe meets the target, the highest-quality probe is returned so a
// demanding tier never degrades to the lowest quality.
func searchQuality(source *stdimage.NRGBA, target float64, encode func(quality int) ([]byte, error)) ([]byte, error) {
	low, high := minProbeQuality, maxProbeQuality
	var best, fallback []byte
	fallbackQuality := -1
	for probe := 0; probe < maxProbes && low <= high; probe++ {
		mid := low + (high-low)/2
		data, err := encode(mid)
		if err != nil {
			return nil, err
		}
		if perceptualScore(source, data) >= target {
			best = data
			high = mid - 1
		} else {
			if mid > fallbackQuality {
				fallback, fallbackQuality = data, mid
			}
			low = mid + 1
		}
	}
	if best != nil {
		return best, nil
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, newEncodeError("auto-quality search produced no encode")
}

// perceptualScore decodes encoded bytes and returns a 0..100 perceptual score derived from the
// windowed mean SSIM: score = 100 - 1000*(1-SSIM). The scale is calibrated so the tier targets
// (70 / 80 / 88, i.e. SSIM 0.970 / 0.980 / 0.988) land on similar JPEG qualities to the
// SSIMULACRA2 targets used by laravel-image-rust.
func perceptualScore(source *stdimage.NRGBA, encoded []byte) float64 {
	probe, _, err := stdimage.Decode(bytes.NewReader(encoded))
	if err != nil {
		return 0
	}
	decoded := toNRGBA(probe)
	if decoded.Bounds().Dx() != source.Bounds().Dx() || decoded.Bounds().Dy() != source.Bounds().Dy() {
		return 0
	}
	return math.Max(0, 100-1000*(1-ssimScore(source, decoded)))
}

const (
	ssimWindow = 8
	ssimStride = 4
)

// lumaPlane returns the BT.601 luma of img composited over black, row-major.
func lumaPlane(img *stdimage.NRGBA) []float64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := make([]float64, w*h)
	for y := range h {
		row := img.Pix[y*img.Stride : y*img.Stride+w*4]
		for x := range w {
			p := row[x*4 : x*4+4]
			alpha := float64(p[3]) / 255
			out[y*w+x] = (0.299*float64(p[0]) + 0.587*float64(p[1]) + 0.114*float64(p[2])) * alpha
		}
	}
	return out
}

// ssimScore computes the mean SSIM (0..1) over 8x8 luma windows with a stride of 4, using
// summed-area tables so the cost is linear in the pixel count. Unlike a single global SSIM,
// local windows are sensitive to blocking, ringing, and banding.
func ssimScore(a, b *stdimage.NRGBA) float64 {
	w, h := a.Bounds().Dx(), a.Bounds().Dy()
	if w == 0 || h == 0 {
		return 1
	}
	la, lb := lumaPlane(a), lumaPlane(b)
	win := min(ssimWindow, w, h)
	stride := max(1, min(ssimStride, win))

	// Summed-area tables of a, b, a², b², ab with a one-pixel zero border.
	sw := w + 1
	sa := make([]float64, sw*(h+1))
	sb := make([]float64, sw*(h+1))
	saa := make([]float64, sw*(h+1))
	sbb := make([]float64, sw*(h+1))
	sab := make([]float64, sw*(h+1))
	for y := range h {
		var ra, rb, raa, rbb, rab float64
		for x := range w {
			va, vb := la[y*w+x], lb[y*w+x]
			ra += va
			rb += vb
			raa += va * va
			rbb += vb * vb
			rab += va * vb
			i := (y+1)*sw + x + 1
			up := y*sw + x + 1
			sa[i] = sa[up] + ra
			sb[i] = sb[up] + rb
			saa[i] = saa[up] + raa
			sbb[i] = sbb[up] + rbb
			sab[i] = sab[up] + rab
		}
	}
	box := func(t []float64, x0, y0, x1, y1 int) float64 {
		return t[y1*sw+x1] - t[y0*sw+x1] - t[y1*sw+x0] + t[y0*sw+x0]
	}

	const l = 255.0
	c1 := (0.01 * l) * (0.01 * l)
	c2 := (0.03 * l) * (0.03 * l)
	n := float64(win * win)
	var total float64
	var windows int
	for y := 0; y+win <= h; y += stride {
		for x := 0; x+win <= w; x += stride {
			x1, y1 := x+win, y+win
			meanA := box(sa, x, y, x1, y1) / n
			meanB := box(sb, x, y, x1, y1) / n
			varA := box(saa, x, y, x1, y1)/n - meanA*meanA
			varB := box(sbb, x, y, x1, y1)/n - meanB*meanB
			cov := box(sab, x, y, x1, y1)/n - meanA*meanB
			numerator := (2*meanA*meanB + c1) * (2*cov + c2)
			denominator := (meanA*meanA + meanB*meanB + c1) * (varA + varB + c2)
			total += numerator / denominator
			windows++
		}
	}
	if windows == 0 {
		return 1
	}
	return math.Max(0, math.Min(1, total/float64(windows)))
}

// autoQualityEncode maps a non-lossy format (PNG) to an approximate quality for quantization.
func autoQualityPaletteQuality(a AutoQuality) int {
	switch a {
	case AutoQualityEco:
		return 55
	case AutoQualityBest:
		return 92
	default:
		return 78
	}
}
