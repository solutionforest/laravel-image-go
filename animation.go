package image

import (
	"bytes"
	"encoding/binary"
	"fmt"
	stdimage "image"
	"image/color"
	"image/color/palette"
	stddraw "image/draw"
	"image/gif"

	"github.com/gen2brain/webp"
)

// animationInfo describes an animated (or static) GIF/WebP container without decoding pixels.
type animationInfo struct {
	animated bool
	frames   int
	width    int
	height   int
	format   Format
}

// detectAnimation scans container headers only, so a request is never decoded just to learn
// whether it is animated.
func detectAnimation(data []byte) animationInfo {
	if frames, width, height, ok := gifAnimationInfo(data); ok {
		return animationInfo{animated: frames > 1, frames: max(1, frames), width: width, height: height, format: GIF}
	}
	if frames, width, height, ok := webpAnimationInfo(data); ok {
		return animationInfo{animated: frames > 1, frames: max(1, frames), width: width, height: height, format: WebP}
	}
	return animationInfo{frames: 1}
}

func gifAnimationInfo(data []byte) (frames, width, height int, ok bool) {
	if len(data) < 13 {
		return 0, 0, 0, false
	}
	header := string(data[:6])
	if header != "GIF87a" && header != "GIF89a" {
		return 0, 0, 0, false
	}
	width = int(binary.LittleEndian.Uint16(data[6:8]))
	height = int(binary.LittleEndian.Uint16(data[8:10]))
	packed := data[10]
	pos := 13
	if packed&0x80 != 0 {
		pos += 3 * (1 << ((packed & 0x07) + 1))
	}
	for pos < len(data) {
		switch data[pos] {
		case 0x3B: // trailer
			return frames, width, height, true
		case 0x2C: // image descriptor
			if pos+10 > len(data) {
				return frames, width, height, true
			}
			localPacked := data[pos+9]
			frames++
			cursor := pos + 10
			if localPacked&0x80 != 0 {
				cursor += 3 * (1 << ((localPacked & 0x07) + 1))
			}
			cursor++ // LZW minimum code size
			next, subOK := skipGIFSubBlocks(data, cursor)
			if !subOK {
				return frames, width, height, true
			}
			pos = next
		case 0x21: // extension: skip label + sub-blocks
			next, subOK := skipGIFSubBlocks(data, pos+2)
			if !subOK {
				return frames, width, height, true
			}
			pos = next
		default:
			return frames, width, height, true
		}
	}
	return frames, width, height, true
}

func skipGIFSubBlocks(data []byte, pos int) (int, bool) {
	for {
		if pos >= len(data) {
			return pos, false
		}
		n := int(data[pos])
		pos++
		if n == 0 {
			return pos, true
		}
		pos += n
		if pos > len(data) {
			return pos, false
		}
	}
}

// sanitizeGIF removes application-extension blocks whose identifier is `XMP DataXMP`, keeping
// `NETSCAPE2.0` and every other block, and rewrites the container up to its trailer.
//
// It fails closed (returns false) when the block structure cannot be walked to the trailer,
// because a malformed GIF may hide metadata that could not be removed.
func sanitizeGIF(data []byte) ([]byte, bool) {
	if len(data) < 13 {
		return nil, false
	}
	header := string(data[:6])
	if header != "GIF87a" && header != "GIF89a" {
		return nil, false
	}
	packed := data[10]
	headerEnd := 13
	if packed&0x80 != 0 {
		headerEnd += 3 * (1 << ((packed & 0x07) + 1))
	}
	if headerEnd > len(data) {
		return nil, false
	}
	out := make([]byte, 0, len(data))
	out = append(out, data[:headerEnd]...)

	pos := headerEnd
	reachedTrailer := false
loop:
	for pos < len(data) {
		switch data[pos] {
		case 0x3B: // trailer
			out = append(out, 0x3B)
			reachedTrailer = true
			break loop
		case 0x21: // extension
			if pos+2 > len(data) {
				return nil, false
			}
			label := data[pos+1]
			next, ok := skipGIFSubBlocks(data, pos+2)
			if !ok {
				return nil, false
			}
			isXMP := label == 0xFF && data[pos+2] == 11 && pos+14 <= len(data) &&
				string(data[pos+3:pos+14]) == "XMP DataXMP"
			if !isXMP {
				out = append(out, data[pos:next]...)
			}
			pos = next
		case 0x2C: // image descriptor
			if pos+10 > len(data) {
				return nil, false
			}
			localPacked := data[pos+9]
			cursor := pos + 10
			if localPacked&0x80 != 0 {
				cursor += 3 * (1 << ((localPacked & 0x07) + 1))
			}
			cursor++ // LZW minimum code size
			next, ok := skipGIFSubBlocks(data, cursor)
			if !ok {
				return nil, false
			}
			out = append(out, data[pos:next]...)
			pos = next
		default:
			return nil, false
		}
	}
	if !reachedTrailer {
		return nil, false
	}
	return out, true
}

func webpAnimationInfo(data []byte) (frames, width, height int, ok bool) {
	if len(data) < 12 || !bytes.Equal(data[:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
		return 0, 0, 0, false
	}
	hasAnim := false
	pos := 12
	for pos+8 <= len(data) {
		fourcc := string(data[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		start := pos + 8
		if size < 0 || start+size > len(data) {
			break
		}
		switch fourcc {
		case "ANIM":
			hasAnim = true
		case "ANMF":
			frames++
		case "VP8X":
			if size >= 10 {
				width = int(readU24(data[start+4:start+7])) + 1
				height = int(readU24(data[start+7:start+10])) + 1
			}
		}
		pos = start + size + (size & 1)
	}
	if frames == 0 && !hasAnim {
		return 1, width, height, true
	}
	return max(1, frames), width, height, true
}

func readU24(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
}

// transformAnimatedGIF resizes/crops every frame, preserving frame count, delays and loop count.
func transformAnimatedGIF(data []byte, t Transform, maxPixels uint64, maxFrames int) ([]byte, error) {
	decoded, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		return nil, newDecodeError(fmt.Sprintf("decode animated gif: %v", err))
	}
	if len(decoded.Image) > maxFrames {
		return nil, newTooManyFramesError(len(decoded.Image), maxFrames)
	}
	var total uint64
	for _, frame := range decoded.Image {
		b := frame.Bounds()
		total += uint64(b.Dx()) * uint64(b.Dy())
		if total > maxPixels {
			return nil, newTooLargeError(b.Dx(), b.Dy(), maxPixels)
		}
	}
	canvases := compositeGIFFrames(decoded)
	out := &gif.GIF{
		Delay:     append([]int(nil), decoded.Delay...),
		LoopCount: decoded.LoopCount,
		Disposal:  make([]byte, len(canvases)),
		Image:     make([]*stdimage.Paletted, 0, len(canvases)),
	}
	var outW, outH int
	for i, canvas := range canvases {
		img := &Image{nrgba: canvas, format: GIF, quality: DefaultQuality, driver: PureGoDriver{}}
		processed, applyErr := t.ApplyWithLimit(img, maxPixels)
		if applyErr != nil {
			return nil, applyErr
		}
		src := processed.NRGBA()
		rect := src.Bounds()
		pal := decoded.Image[i].Palette
		if len(pal) == 0 {
			pal = palette.Plan9
		}
		pm := stdimage.NewPaletted(stdimage.Rect(0, 0, rect.Dx(), rect.Dy()), pal)
		stddraw.FloydSteinberg.Draw(pm, pm.Bounds(), src, rect.Min)
		out.Image = append(out.Image, pm)
		out.Disposal[i] = gif.DisposalNone
		outW, outH = rect.Dx(), rect.Dy()
	}
	out.Config = stdimage.Config{ColorModel: out.Image[0].Palette, Width: outW, Height: outH}

	var buf bytes.Buffer
	if encErr := gif.EncodeAll(&buf, out); encErr != nil {
		return nil, newEncodeError(encErr.Error())
	}
	return buf.Bytes(), nil
}

// compositeGIFFrames expands sub-rectangle GIF frames into full-canvas NRGBA snapshots, honouring
// disposal methods, so the same geometry transform can be applied to every frame.
func compositeGIFFrames(g *gif.GIF) []*stdimage.NRGBA {
	width, height := g.Config.Width, g.Config.Height
	if width <= 0 || height <= 0 {
		b := g.Image[0].Bounds()
		width, height = b.Dx(), b.Dy()
	}
	canvas := stdimage.NewNRGBA(stdimage.Rect(0, 0, width, height))
	var restore *stdimage.NRGBA
	frames := make([]*stdimage.NRGBA, 0, len(g.Image))
	for i, frame := range g.Image {
		if restore != nil {
			copy(canvas.Pix, restore.Pix)
			restore = nil
		}
		disposal := byte(gif.DisposalNone)
		if g.Disposal != nil {
			disposal = g.Disposal[i]
		}
		if disposal == gif.DisposalPrevious {
			restore = cloneNRGBA(canvas)
		}
		stddraw.Draw(canvas, frame.Bounds(), frame, frame.Bounds().Min, stddraw.Over)
		frames = append(frames, cloneNRGBA(canvas))
		if disposal == gif.DisposalBackground {
			clearNRGBARect(canvas, frame.Bounds())
		}
	}
	return frames
}

func cloneNRGBA(src *stdimage.NRGBA) *stdimage.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		copy(dst.Pix[y*dst.Stride:y*dst.Stride+w*4], src.Pix[y*src.Stride:y*src.Stride+w*4])
	}
	return dst
}

func clearNRGBARect(img *stdimage.NRGBA, r stdimage.Rectangle) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		if y < img.Rect.Min.Y || y >= img.Rect.Max.Y {
			continue
		}
		for x := r.Min.X; x < r.Max.X; x++ {
			if x < img.Rect.Min.X || x >= img.Rect.Max.X {
				continue
			}
			o := (y-img.Rect.Min.Y)*img.Stride + (x-img.Rect.Min.X)*4
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = 0, 0, 0, 0
		}
	}
}

// transformAnimatedFrames decodes an animated GIF or WebP, applies the transform to every frame,
// and encodes it back to GIF or WebP.
func transformAnimatedFrames(
	data []byte,
	srcFormat, outFormat Format,
	t Transform,
	maxPixels uint64,
	maxFrames, quality int,
) ([]byte, error) {
	frames, delays, loop, err := decodeAnimatedFrames(data, srcFormat, maxPixels, maxFrames)
	if err != nil {
		return nil, err
	}
	for i, frame := range frames {
		img := &Image{nrgba: frame, format: srcFormat, quality: DefaultQuality, driver: PureGoDriver{}}
		processed, applyErr := t.ApplyWithLimit(img, maxPixels)
		if applyErr != nil {
			return nil, applyErr
		}
		frames[i] = processed.NRGBA()
	}
	return encodeAnimatedFrames(frames, delays, loop, outFormat, quality)
}

func decodeAnimatedFrames(data []byte, format Format, maxPixels uint64, maxFrames int) (frames []*stdimage.NRGBA, delays []int, loop int, err error) {
	switch format {
	case GIF:
		decoded, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return nil, nil, 0, newDecodeError(fmt.Sprintf("decode animated gif: %v", err))
		}
		if len(decoded.Image) > maxFrames {
			return nil, nil, 0, newTooManyFramesError(len(decoded.Image), maxFrames)
		}
		frames = compositeGIFFrames(decoded)
		delays = make([]int, len(decoded.Delay))
		for i, delay := range decoded.Delay {
			delays[i] = delay * 10 // centiseconds -> milliseconds
		}
		loop = max(decoded.LoopCount, 0)
	case WebP:
		decoded, err := webp.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return nil, nil, 0, newDecodeError(fmt.Sprintf("decode animated webp: %v", err))
		}
		if len(decoded.Image) > maxFrames {
			return nil, nil, 0, newTooManyFramesError(len(decoded.Image), maxFrames)
		}
		frames = make([]*stdimage.NRGBA, 0, len(decoded.Image))
		for _, frame := range decoded.Image {
			frames = append(frames, toNRGBA(frame))
		}
		delays = append([]int(nil), decoded.Delay...)
		loop = decoded.LoopCount
	default:
		return nil, nil, 0, newUnsupportedFormatError(string(format))
	}
	if len(frames) == 0 {
		return nil, nil, 0, newDecodeError("animated image contained no frames")
	}
	var total uint64
	for _, frame := range frames {
		b := frame.Bounds()
		total += uint64(b.Dx()) * uint64(b.Dy())
		if total > maxPixels {
			return nil, nil, 0, newTooLargeError(b.Dx(), b.Dy(), maxPixels)
		}
	}
	return frames, delays, loop, nil
}

func encodeAnimatedFrames(frames []*stdimage.NRGBA, delaysMs []int, loop int, format Format, quality int) ([]byte, error) {
	if len(frames) == 0 {
		return nil, newDecodeError("animated image contained no frames")
	}
	var buf bytes.Buffer
	switch format {
	case WebP:
		anim := &webp.WEBP{
			Image:     make([]stdimage.Image, 0, len(frames)),
			Delay:     make([]int, 0, len(frames)),
			LoopCount: loop,
		}
		for i, frame := range frames {
			anim.Image = append(anim.Image, frame)
			delay := 0
			if i < len(delaysMs) {
				delay = delaysMs[i]
			}
			anim.Delay = append(anim.Delay, delay)
		}
		if err := webp.EncodeAll(&buf, anim, webp.Options{Quality: clampInt(quality, 1, 100)}); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case GIF:
		anim := &gif.GIF{
			Delay:     make([]int, len(frames)),
			LoopCount: loop,
			Disposal:  make([]byte, len(frames)),
			Image:     make([]*stdimage.Paletted, 0, len(frames)),
		}
		// Reserve one palette slot for transparency so animated stickers keep their alpha.
		const transparentIndex = 255
		gifPalette := make(color.Palette, 0, transparentIndex+1)
		gifPalette = append(gifPalette, palette.Plan9[:transparentIndex]...)
		gifPalette = append(gifPalette, color.Transparent)
		for i, frame := range frames {
			rect := frame.Bounds()
			pm := stdimage.NewPaletted(rect, gifPalette)
			stddraw.FloydSteinberg.Draw(pm, pm.Bounds(), frame, rect.Min)
			for y := rect.Min.Y; y < rect.Max.Y; y++ {
				for x := rect.Min.X; x < rect.Max.X; x++ {
					if frame.NRGBAAt(x, y).A == 0 {
						pm.SetColorIndex(x, y, transparentIndex)
					}
				}
			}
			anim.Image = append(anim.Image, pm)
			anim.Disposal[i] = gif.DisposalNone
			if i < len(delaysMs) {
				anim.Delay[i] = delaysMs[i] / 10 // milliseconds -> centiseconds
			}
		}
		anim.Config = stdimage.Config{
			ColorModel: anim.Image[0].Palette,
			Width:      anim.Image[0].Bounds().Dx(),
			Height:     anim.Image[0].Bounds().Dy(),
		}
		if err := gif.EncodeAll(&buf, anim); err != nil {
			return nil, newEncodeError(err.Error())
		}
	default:
		return nil, newUnsupportedFormatError(string(format))
	}
	return buf.Bytes(), nil
}
