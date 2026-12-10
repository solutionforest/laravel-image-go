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
	// AutoQualityEco targets the smallest output (SSIM-proxy score ≥ 70).
	AutoQualityEco AutoQuality = "auto:eco"
	// AutoQualityStandard is the balanced default (score ≥ 80).
	AutoQualityStandard AutoQuality = "auto"
	// AutoQualityBest targets the highest fidelity (score ≥ 88).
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
// the encoded bytes. Perceptual scores use an in-tree SSIM proxy (0..100).
func searchQuality(source *stdimage.NRGBA, target float64, encode func(quality int) ([]byte, error)) ([]byte, error) {
	low, high := minProbeQuality, maxProbeQuality
	var best, smallest []byte
	for probe := 0; probe < maxProbes && low <= high; probe++ {
		mid := low + (high-low)/2
		data, err := encode(mid)
		if err != nil {
			return nil, err
		}
		if smallest == nil || len(data) < len(smallest) {
			smallest = data
		}
		if perceptualScore(source, data) >= target {
			best = data
			high = mid - 1
		} else {
			low = mid + 1
		}
	}
	if best != nil {
		return best, nil
	}
	if smallest != nil {
		return smallest, nil
	}
	return nil, newEncodeError("auto-quality search produced no encode")
}

// perceptualScore decodes encoded bytes and computes a global SSIM score scaled to 0..100.
func perceptualScore(source *stdimage.NRGBA, encoded []byte) float64 {
	probe, _, err := stdimage.Decode(bytes.NewReader(encoded))
	if err != nil {
		return 0
	}
	decoded := toNRGBA(probe)
	if decoded.Bounds() != source.Bounds() {
		return 0
	}
	return ssimScore(source, decoded) * 100
}

// ssimScore computes a global structural similarity (0..1) over luminance planes.
func ssimScore(a, b *stdimage.NRGBA) float64 {
	bounds := a.Bounds()
	total := float64(bounds.Dx() * bounds.Dy())
	if total == 0 {
		return 1
	}
	var sumA, sumB, sumAA, sumBB, sumAB float64
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			pa := a.NRGBAAt(x, y)
			pb := b.NRGBAAt(x, y)
			va := 0.299*float64(pa.R) + 0.587*float64(pa.G) + 0.114*float64(pa.B)
			vb := 0.299*float64(pb.R) + 0.587*float64(pb.G) + 0.114*float64(pb.B)
			sumA += va
			sumB += vb
			sumAA += va * va
			sumBB += vb * vb
			sumAB += va * vb
		}
	}
	meanA := sumA / total
	meanB := sumB / total
	varA := sumAA/total - meanA*meanA
	varB := sumBB/total - meanB*meanB
	cov := sumAB/total - meanA*meanB

	const l = 255.0
	c1 := (0.01 * l) * (0.01 * l)
	c2 := (0.03 * l) * (0.03 * l)
	numerator := (2*meanA*meanB + c1) * (2*cov + c2)
	denominator := (meanA*meanA + meanB*meanB + c1) * (varA + varB + c2)
	if denominator == 0 {
		return 1
	}
	score := numerator / denominator
	return math.Max(0, math.Min(1, score))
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
