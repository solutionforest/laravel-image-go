package image

import (
	"fmt"
	stdimage "image"
	"math"
	"runtime"
	"strings"
	"sync"
)

// Filter identifies a built-in named image preset usable fluently and via URL `filter=`.
type Filter string

// Built-in named image filter presets.
const (
	// FilterGrayscale converts pixels to Rec.709 grayscale.
	FilterGrayscale Filter = "grayscale"
	// FilterSepia applies a classic warm sepia tone.
	FilterSepia Filter = "sepia"
	// FilterInvert inverts RGB color channels while preserving alpha.
	FilterInvert Filter = "invert"
	// FilterWarm applies a subtle warm color temperature lift.
	FilterWarm Filter = "warm"
	// FilterCool applies a subtle cool blue color temperature shift.
	FilterCool Filter = "cool"
	// FilterVivid boosts color saturation and crisp contrast.
	FilterVivid Filter = "vivid"
	// FilterVintage applies muted highlights with gentle sepia warmth.
	FilterVintage Filter = "vintage"
	// FilterNoir produces a high-contrast monochrome film look.
	FilterNoir Filter = "noir"
)

// ParseFilter parses a filter name (accepting "greyscale" and "negative" aliases).
func ParseFilter(s string) (Filter, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "grayscale", "greyscale":
		return FilterGrayscale, nil
	case "sepia":
		return FilterSepia, nil
	case "invert", "negative":
		return FilterInvert, nil
	case "warm":
		return FilterWarm, nil
	case "cool":
		return FilterCool, nil
	case "vivid":
		return FilterVivid, nil
	case "vintage":
		return FilterVintage, nil
	case "noir":
		return FilterNoir, nil
	default:
		return "", newInvalidParamError(fmt.Sprintf("unknown filter %q: expected grayscale, sepia, invert, warm, cool, vivid, vintage, or noir", s))
	}
}

func applyFilterNRGBA(img *stdimage.NRGBA, f Filter) {
	switch f {
	case FilterGrayscale:
		grayscaleNRGBA(img)
	case FilterSepia:
		sepiaMixNRGBA(img, 1.0)
	case FilterInvert:
		invertNRGBA(img)
	case FilterWarm:
		colorizeNRGBA(img, 14, 5, -10)
		contrastNRGBA(img, 5)
	case FilterCool:
		colorizeNRGBA(img, -10, 2, 16)
		contrastNRGBA(img, 4)
	case FilterVivid:
		saturationNRGBA(img, 32)
		contrastNRGBA(img, 14)
	case FilterVintage:
		sepiaMixNRGBA(img, 0.45)
		contrastNRGBA(img, -10)
		brightnessNRGBA(img, 5)
	case FilterNoir:
		grayscaleNRGBA(img)
		contrastNRGBA(img, 28)
		brightnessNRGBA(img, -4)
	}
}

func parallelRows(h int, fn func(startY, endY int)) {
	workers := min(runtime.GOMAXPROCS(0), h)
	if workers <= 1 || h < 32 {
		fn(0, h)
		return
	}
	var wg sync.WaitGroup
	chunk := (h + workers - 1) / workers
	for start := 0; start < h; start += chunk {
		end := min(start+chunk, h)
		wg.Add(1)
		go func(s, e int) {
			defer wg.Done()
			fn(s, e)
		}(start, end)
	}
	wg.Wait()
}

func applyRGBLUT(img *stdimage.NRGBA, lut *[256]uint8) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	parallelRows(h, func(startY, endY int) {
		for y := startY; y < endY; y++ {
			row := img.Pix[y*img.Stride : y*img.Stride+w*4]
			for i := 0; i < len(row); i += 4 {
				row[i] = lut[row[i]]
				row[i+1] = lut[row[i+1]]
				row[i+2] = lut[row[i+2]]
			}
		}
	})
}

func grayscaleNRGBA(img *stdimage.NRGBA) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	parallelRows(h, func(startY, endY int) {
		for y := startY; y < endY; y++ {
			row := img.Pix[y*img.Stride : y*img.Stride+w*4]
			for i := 0; i < len(row); i += 4 {
				luma := clampByte(0.2126*float64(row[i]) + 0.7152*float64(row[i+1]) + 0.0722*float64(row[i+2]))
				row[i] = luma
				row[i+1] = luma
				row[i+2] = luma
			}
		}
	})
}

func sepiaMixNRGBA(img *stdimage.NRGBA, strength float64) {
	inv := 1.0 - strength
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	parallelRows(h, func(startY, endY int) {
		for y := startY; y < endY; y++ {
			row := img.Pix[y*img.Stride : y*img.Stride+w*4]
			for i := 0; i < len(row); i += 4 {
				r, g, bl := float64(row[i]), float64(row[i+1]), float64(row[i+2])
				sr := math.Min(255.0, 0.393*r+0.769*g+0.189*bl)
				sg := math.Min(255.0, 0.349*r+0.686*g+0.168*bl)
				sb := math.Min(255.0, 0.272*r+0.534*g+0.131*bl)
				row[i] = clampByte(r*inv + sr*strength)
				row[i+1] = clampByte(g*inv + sg*strength)
				row[i+2] = clampByte(bl*inv + sb*strength)
			}
		}
	})
}

func invertNRGBA(img *stdimage.NRGBA) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	parallelRows(h, func(startY, endY int) {
		for y := startY; y < endY; y++ {
			row := img.Pix[y*img.Stride : y*img.Stride+w*4]
			for i := 0; i < len(row); i += 4 {
				row[i] = 255 - row[i]
				row[i+1] = 255 - row[i+1]
				row[i+2] = 255 - row[i+2]
			}
		}
	})
}

func brightnessNRGBA(img *stdimage.NRGBA, amount int) {
	clamped := clampInt(amount, -100, 100)
	if clamped == 0 {
		return
	}
	delta := int(math.Round(float64(clamped) * 2.55))
	var lut [256]uint8
	for i := range 256 {
		lut[i] = uint8(clampInt(i+delta, 0, 255))
	}
	applyRGBLUT(img, &lut)
}

func contrastNRGBA(img *stdimage.NRGBA, amount int) {
	clamped := clampInt(amount, -100, 100)
	if clamped == 0 {
		return
	}
	f := (100.0 + float64(clamped)) / 100.0
	factor := f * f
	var lut [256]uint8
	for i := range 256 {
		v := (((float64(i)/255.0)-0.5)*factor + 0.5) * 255.0
		lut[i] = clampByte(v)
	}
	applyRGBLUT(img, &lut)
}

func gammaNRGBA(img *stdimage.NRGBA, value float64) {
	g := math.Max(0.1, math.Min(10.0, value))
	if math.Abs(g-1.0) < 1e-4 {
		return
	}
	inv := 1.0 / g
	var lut [256]uint8
	for i := range 256 {
		lut[i] = clampByte(math.Pow(float64(i)/255.0, inv) * 255.0)
	}
	applyRGBLUT(img, &lut)
}

func saturationNRGBA(img *stdimage.NRGBA, amount int) {
	clamped := clampInt(amount, -100, 100)
	if clamped == 0 {
		return
	}
	factor := 1.0 + float64(clamped)/100.0
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	parallelRows(h, func(startY, endY int) {
		for y := startY; y < endY; y++ {
			row := img.Pix[y*img.Stride : y*img.Stride+w*4]
			for i := 0; i < len(row); i += 4 {
				r, g, bl := float64(row[i]), float64(row[i+1]), float64(row[i+2])
				luma := 0.2126*r + 0.7152*g + 0.0722*bl
				row[i] = clampByte(luma + (r-luma)*factor)
				row[i+1] = clampByte(luma + (g-luma)*factor)
				row[i+2] = clampByte(luma + (bl-luma)*factor)
			}
		}
	})
}

func colorizeNRGBA(img *stdimage.NRGBA, red, green, blue int) {
	dr := int(math.Round(float64(clampInt(red, -100, 100)) * 2.55))
	dg := int(math.Round(float64(clampInt(green, -100, 100)) * 2.55))
	db := int(math.Round(float64(clampInt(blue, -100, 100)) * 2.55))
	if dr == 0 && dg == 0 && db == 0 {
		return
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	parallelRows(h, func(startY, endY int) {
		for y := startY; y < endY; y++ {
			row := img.Pix[y*img.Stride : y*img.Stride+w*4]
			for i := 0; i < len(row); i += 4 {
				row[i] = uint8(clampInt(int(row[i])+dr, 0, 255))
				row[i+1] = uint8(clampInt(int(row[i+1])+dg, 0, 255))
				row[i+2] = uint8(clampInt(int(row[i+2])+db, 0, 255))
			}
		}
	})
}

func blurNRGBA(img *stdimage.NRGBA, amount int) *stdimage.NRGBA {
	clamped := clampInt(amount, 0, 100)
	if clamped == 0 {
		return img
	}
	sigma := math.Max(0.3, float64(clamped)*0.15)
	return gaussianBlurNRGBA(img, sigma)
}

func sharpenNRGBA(img *stdimage.NRGBA, amount int) {
	clamped := clampInt(amount, 0, 100)
	if clamped == 0 {
		return
	}
	strength := float64(clamped) / 25.0
	blurred := gaussianBlurNRGBA(img, 1.0)
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	parallelRows(h, func(startY, endY int) {
		for y := startY; y < endY; y++ {
			oRow := img.Pix[y*img.Stride : y*img.Stride+w*4]
			bRow := blurred.Pix[y*blurred.Stride : y*blurred.Stride+w*4]
			for i := 0; i < len(oRow); i += 4 {
				for c := range 3 {
					o := float64(oRow[i+c])
					bl := float64(bRow[i+c])
					oRow[i+c] = clampByte(o + (o-bl)*strength)
				}
			}
		}
	})
}

func pixelateNRGBA(img *stdimage.NRGBA, size int) {
	block := clampInt(size, 1, 100)
	if block <= 1 {
		return
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	for y := 0; y < h; y += block {
		yEnd := min(y+block, h)
		for x := 0; x < w; x += block {
			xEnd := min(x+block, w)
			var sum [4]uint64
			var count uint64
			for py := y; py < yEnd; py++ {
				row := img.Pix[py*img.Stride:]
				for px := x; px < xEnd; px++ {
					off := px * 4
					sum[0] += uint64(row[off])
					sum[1] += uint64(row[off+1])
					sum[2] += uint64(row[off+2])
					sum[3] += uint64(row[off+3])
					count++
				}
			}
			avg := [4]uint8{
				uint8(sum[0] / count),
				uint8(sum[1] / count),
				uint8(sum[2] / count),
				uint8(sum[3] / count),
			}
			for py := y; py < yEnd; py++ {
				row := img.Pix[py*img.Stride:]
				for px := x; px < xEnd; px++ {
					copy(row[px*4:px*4+4], avg[:])
				}
			}
		}
	}
}

func gaussianBlurNRGBA(img *stdimage.NRGBA, sigma float64) *stdimage.NRGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return img
	}

	radius := int(math.Ceil(sigma * 3.0))
	kernel := make([]float64, radius*2+1)
	var sum float64
	denom := 2.0 * sigma * sigma
	for i := -radius; i <= radius; i++ {
		v := math.Exp(-float64(i*i) / denom)
		kernel[i+radius] = v
		sum += v
	}
	for i := range kernel {
		kernel[i] /= sum
	}

	horiz := make([]float64, w*h*4)
	parallelRows(h, func(startY, endY int) {
		for y := startY; y < endY; y++ {
			srcRow := img.Pix[y*img.Stride:]
			dstOff := y * w * 4
			for x := range w {
				var acc [4]float64
				for ki, weight := range kernel {
					sx := clampInt(x+ki-radius, 0, w-1)
					off := sx * 4
					acc[0] += float64(srcRow[off]) * weight
					acc[1] += float64(srcRow[off+1]) * weight
					acc[2] += float64(srcRow[off+2]) * weight
					acc[3] += float64(srcRow[off+3]) * weight
				}
				o := dstOff + x*4
				horiz[o] = acc[0]
				horiz[o+1] = acc[1]
				horiz[o+2] = acc[2]
				horiz[o+3] = acc[3]
			}
		}
	})

	out := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	parallelRows(h, func(startY, endY int) {
		for y := startY; y < endY; y++ {
			outRow := out.Pix[y*out.Stride:]
			for x := range w {
				var acc [4]float64
				for ki, weight := range kernel {
					sy := clampInt(y+ki-radius, 0, h-1)
					off := (sy*w + x) * 4
					acc[0] += horiz[off] * weight
					acc[1] += horiz[off+1] * weight
					acc[2] += horiz[off+2] * weight
					acc[3] += horiz[off+3] * weight
				}
				o := x * 4
				outRow[o] = clampByte(acc[0])
				outRow[o+1] = clampByte(acc[1])
				outRow[o+2] = clampByte(acc[2])
				outRow[o+3] = clampByte(acc[3])
			}
		}
	})
	return out
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampByte(v float64) uint8 {
	r := math.Round(v)
	if r < 0 {
		return 0
	}
	if r > 255 {
		return 255
	}
	return uint8(r)
}
