package image

import (
	"bytes"
	stdimage "image"
	"image/color"
	"image/png"
	"math"
	"sort"
)

const (
	histBits   = 4
	histLevels = 1 << histBits
	binCount   = histLevels * histLevels * histLevels * histLevels
)

type histBin struct {
	center [4]uint8
	count  uint64
	sum    [4]uint64
}

// paletteSizeForQuality maps a 1..100 quality to a palette size (fewer colours at lower quality).
func paletteSizeForQuality(quality int) int {
	q := clampInt(quality, 1, 99)
	size := q * 256 / 100
	return clampInt(size, 16, 256)
}

// encodeIndexedPNG quantizes img to at most maxColors entries and encodes an indexed PNG with
// per-entry alpha (tRNS) and best-compression DEFLATE. Returns the encoded bytes.
func encodeIndexedPNG(img *stdimage.NRGBA, maxColors int) ([]byte, error) {
	maxColors = clampInt(maxColors, 1, 256)
	counts := make([]uint64, binCount)
	sums := make([]uint64, binCount*4)
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	for y := range h {
		for x := range w {
			p := img.NRGBAAt(x, y)
			bin := binIndex(p.R, p.G, p.B, p.A)
			counts[bin]++
			sums[bin*4] += uint64(p.R)
			sums[bin*4+1] += uint64(p.G)
			sums[bin*4+2] += uint64(p.B)
			sums[bin*4+3] += uint64(p.A)
		}
	}

	bins := buildBins(counts, sums)
	palette := medianCut(bins, maxColors)
	transparent := hasTransparent(img)
	if transparent && !paletteHasAlphaZero(palette) {
		if len(palette) < 256 {
			palette = append(palette, [4]uint8{})
		} else {
			palette[len(palette)-1] = [4]uint8{}
		}
	}
	paletted := stdimage.NewPaletted(stdimage.Rect(0, 0, w, h), makePalette(palette))
	fillIndices(paletted, img, palette, !transparent)

	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestCompression}
	if err := encoder.Encode(&buf, paletted); err != nil {
		return nil, newEncodeError(err.Error())
	}
	return buf.Bytes(), nil
}

func binIndex(r, g, b, a uint8) int {
	return int(r>>(8-histBits))<<12 | int(g>>(8-histBits))<<8 | int(b>>(8-histBits))<<4 | int(a>>(8-histBits))
}

func buildBins(counts, sums []uint64) []histBin {
	bins := make([]histBin, 0, len(counts))
	for index, count := range counts {
		if count == 0 {
			continue
		}
		var bin histBin
		bin.count = count
		for channel := range 4 {
			bin.sum[channel] = sums[index*4+channel]
			avg := min(bin.sum[channel]/count, 255)
			bin.center[channel] = uint8(avg)
		}
		bins = append(bins, bin)
	}
	return bins
}

func widestChannel(bins []histBin) int {
	bestChannel := 0
	bestRange := -1
	for channel := range 4 {
		low, high := uint8(255), uint8(0)
		for _, bin := range bins {
			low = min(low, bin.center[channel])
			high = max(high, bin.center[channel])
		}
		if rng := int(high) - int(low); rng > bestRange {
			bestRange = rng
			bestChannel = channel
		}
	}
	return bestChannel
}

func channelRange(bins []histBin, channel int) int {
	low, high := uint8(255), uint8(0)
	for _, bin := range bins {
		low = min(low, bin.center[channel])
		high = max(high, bin.center[channel])
	}
	return int(high) - int(low)
}

func medianCut(bins []histBin, maxColors int) [][4]uint8 {
	if len(bins) == 0 {
		return [][4]uint8{{0, 0, 0, 0}}
	}
	ranges := [][2]int{{0, len(bins)}}
	for len(ranges) < maxColors {
		target := -1
		largest := -1
		for position, span := range ranges {
			if span[1]-span[0] < 2 {
				continue
			}
			channel := widestChannel(bins[span[0]:span[1]])
			if rng := channelRange(bins[span[0]:span[1]], channel); rng > largest {
				largest = rng
				target = position
			}
		}
		if target < 0 {
			break
		}
		start, end := ranges[target][0], ranges[target][1]
		channel := widestChannel(bins[start:end])
		sort.SliceStable(bins[start:end], func(i, j int) bool {
			return bins[start+i].center[channel] < bins[start+j].center[channel]
		})
		total := uint64(0)
		for _, bin := range bins[start:end] {
			total += bin.count
		}
		accumulated := uint64(0)
		split := end - 1
		for offset := start; offset < end; offset++ {
			accumulated += bins[offset].count
			if accumulated*2 >= total {
				split = clampInt(start+offset+1, start+1, end-1)
				break
			}
		}
		ranges[target] = [2]int{start, split}
		ranges = append(ranges, [2]int{split, end})
	}

	palette := make([][4]uint8, 0, len(ranges))
	for _, span := range ranges {
		palette = append(palette, boxAverage(bins[span[0]:span[1]]))
	}
	return palette
}

func boxAverage(bins []histBin) [4]uint8 {
	var total uint64
	var sum [4]uint64
	for _, bin := range bins {
		total += bin.count
		for channel := range 4 {
			sum[channel] += bin.sum[channel]
		}
	}
	if total == 0 {
		return [4]uint8{}
	}
	var out [4]uint8
	for channel := range 4 {
		out[channel] = uint8(min(sum[channel]/total, 255))
	}
	return out
}

func makePalette(entries [][4]uint8) color.Palette {
	palette := make(color.Palette, len(entries))
	for index, entry := range entries {
		palette[index] = color.NRGBA{R: entry[0], G: entry[1], B: entry[2], A: entry[3]}
	}
	return palette
}

func nearestIndex(palette [][4]uint8, target [4]uint8) uint8 {
	best := 0
	bestDistance := 1 << 30
	for index, entry := range palette {
		dr := int(target[0]) - int(entry[0])
		dg := int(target[1]) - int(entry[1])
		db := int(target[2]) - int(entry[2])
		da := int(target[3]) - int(entry[3])
		distance := dr*dr + dg*dg + db*db + da*da
		if distance < bestDistance {
			bestDistance = distance
			best = index
		}
	}
	return uint8(best)
}

func hasTransparent(img *stdimage.NRGBA) bool {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if img.NRGBAAt(x, y).A == 0 {
				return true
			}
		}
	}
	return false
}

func paletteHasAlphaZero(palette [][4]uint8) bool {
	for _, entry := range palette {
		if entry[3] == 0 {
			return true
		}
	}
	return false
}

func fillIndices(dst *stdimage.Paletted, src *stdimage.NRGBA, palette [][4]uint8, opaque bool) {
	if opaque {
		fillIndicesDithered(dst, src, palette)
		return
	}
	b := src.Bounds()
	w := b.Dx()
	cache := make(map[uint32]uint8, 1024)
	transparent := -1
	for index, entry := range palette {
		if entry[3] == 0 {
			transparent = index
			break
		}
	}
	for y := range b.Dy() {
		for x := range w {
			p := src.NRGBAAt(x, y)
			if p.A == 0 && transparent >= 0 {
				dst.Pix[y*dst.Stride+x] = uint8(transparent)
				continue
			}
			key := uint32(p.R>>2)<<18 | uint32(p.G>>2)<<12 | uint32(p.B>>2)<<6 | uint32(p.A>>2)
			index, ok := cache[key]
			if !ok {
				index = nearestIndex(palette, [4]uint8{p.R, p.G, p.B, p.A})
				cache[key] = index
			}
			dst.Pix[y*dst.Stride+x] = index
		}
	}
}

// fillIndicesDithered maps an opaque image to the palette with Floyd–Steinberg error diffusion,
// mirroring the Rust quantizer. Dithering breaks up the banding that a nearest-colour mapping
// leaves in smooth gradients. Transparent images keep the exact transparent-palette mapping above
// so alpha is never diffused.
func fillIndicesDithered(dst *stdimage.Paletted, src *stdimage.NRGBA, palette [][4]uint8) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	cache := make(map[uint32]uint8, 1024)
	current := make([][3]float64, w+2)
	next := make([][3]float64, w+2)
	for y := range h {
		for x := range w {
			p := src.NRGBAAt(b.Min.X+x, b.Min.Y+y)
			rgb := [3]uint8{p.R, p.G, p.B}
			target := [4]uint8{0, 0, 0, 255}
			for channel := range 3 {
				value := float64(rgb[channel]) + current[x+1][channel]
				if value < 0 {
					value = 0
				} else if value > 255 {
					value = 255
				}
				target[channel] = uint8(math.Round(value))
			}
			key := uint32(target[0]>>2)<<18 | uint32(target[1]>>2)<<12 | uint32(target[2]>>2)<<6 | 0x3f
			index, ok := cache[key]
			if !ok {
				index = nearestIndex(palette, target)
				cache[key] = index
			}
			dst.Pix[y*dst.Stride+x] = index
			chosen := palette[index]
			for channel := range 3 {
				delta := float64(target[channel]) - float64(chosen[channel])
				current[x+2][channel] += delta * (7.0 / 16.0)
				next[x][channel] += delta * (3.0 / 16.0)
				next[x+1][channel] += delta * (5.0 / 16.0)
				next[x+2][channel] += delta * (1.0 / 16.0)
			}
		}
		current, next = next, current
		for i := range next {
			next[i] = [3]float64{}
		}
	}
}
