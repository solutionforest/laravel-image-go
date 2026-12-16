package image_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	stdimage "image"
	"image/color"
	"path/filepath"
	"strings"
	"testing"

	image "github.com/solutionforest/laravel-image-go"
)

func TestColorAndBackgroundParsingFormattingAndDominantColor(t *testing.T) {
	c3, err := image.ParseColor("#abc")
	if err != nil || c3 != image.RGB(0xaa, 0xbb, 0xcc) {
		t.Fatalf("ParseColor(#abc) = %v, %v", c3, err)
	}
	c4, err := image.ParseColor("abcd")
	if err != nil || c4 != image.RGBA(0xaa, 0xbb, 0xcc, 0xdd) {
		t.Fatalf("ParseColor(abcd) = %v, %v", c4, err)
	}
	c6, err := image.ParseColor("#112233")
	if err != nil || c6 != image.RGB(0x11, 0x22, 0x33) {
		t.Fatalf("ParseColor(#112233) = %v, %v", c6, err)
	}
	c8, err := image.ParseColor("11223380")
	if err != nil || c8 != image.RGBA(0x11, 0x22, 0x33, 0x80) {
		t.Fatalf("ParseColor(11223380) = %v, %v", c8, err)
	}
	if c6.String() != "#112233" || c6.QueryHex() != "112233" {
		t.Fatalf("c6 format mismatch: %q %q", c6.String(), c6.QueryHex())
	}
	if c8.Hex() != "#11223380" || c8.QueryHex() != "11223380" {
		t.Fatalf("c8 format mismatch: %q %q", c8.Hex(), c8.QueryHex())
	}
	if c6.NRGBA().R != 0x11 || c6.NRGBA().A != 0xff {
		t.Fatalf("NRGBA mismatch: %+v", c6.NRGBA())
	}

	for _, bad := range []string{"", "#12", "#12345", "#zzzzzz", "12z", "123z", "112233zz"} {
		if _, parseErr := image.ParseColor(bad); !errors.Is(parseErr, image.ErrInvalidParameter) {
			t.Fatalf("expected ErrInvalidParameter for %q, got %v", bad, parseErr)
		}
	}

	bgDom, err := image.ParseBackground("DOMINANT")
	if err != nil || !bgDom.Dominant || bgDom.String() != "dominant" {
		t.Fatalf("ParseBackground(dominant) = %+v, %v", bgDom, err)
	}
	bgTrans, err := image.ParseBackground("transparent")
	if err != nil || bgTrans.Color != image.Transparent || bgTrans.String() != "00000000" {
		t.Fatalf("ParseBackground(transparent) = %+v, %v", bgTrans, err)
	}
	bgHex, err := image.ParseBackground("#ff00aa")
	if err != nil || bgHex.Color != image.RGB(0xff, 0x00, 0xaa) || bgHex.String() != "ff00aa" {
		t.Fatalf("ParseBackground(#ff00aa) = %+v, %v", bgHex, err)
	}
	if _, bgErr := image.ParseBackground("not-a-color"); bgErr == nil {
		t.Fatal("expected error for invalid background")
	}

	// Transparent canvas falls back to Black dominant color.
	if got := image.NewCanvas(16, 16).DominantColor(); got != image.Black {
		t.Fatalf("transparent dominant color = %v, want Black", got)
	}
	// Large canvas (>65536 pixels) exercises subsampling loop.
	if got := image.NewCanvasWithColor(300, 300, image.RGB(12, 34, 56)).DominantColor(); got != image.RGB(12, 34, 56) {
		t.Fatalf("large dominant color = %v", got)
	}
}

func TestFormatPositionFlipFitFilterAndCropParsing(t *testing.T) {
	for raw, want := range map[string]image.Format{
		"jpg":  image.JPEG,
		"JPEG": image.JPEG,
		"jpe":  image.JPEG,
		"jfif": image.JPEG,
		".png": image.PNG,
		"webp": image.WebP,
		"avif": image.AVIF,
		"gif":  image.GIF,
		"bmp":  image.BMP,
	} {
		got, err := image.ParseFormat(raw)
		if err != nil || got != want {
			t.Fatalf("ParseFormat(%q) = %q, %v; want %q", raw, got, err, want)
		}
		if got.MimeType() == "application/octet-stream" || got.Extension() == "" {
			t.Fatalf("unexpected metadata for %q", got)
		}
	}
	if image.Format("unknown").MimeType() != "application/octet-stream" {
		t.Fatal("unknown format mime fallback mismatch")
	}
	if _, err := image.ParseFormat("heic"); !errors.Is(err, image.ErrInvalidParameter) {
		t.Fatalf("expected invalid format error, got %v", err)
	}
	if f, ok := image.FormatFromPath("dir/photo.JPEG"); !ok || f != image.JPEG {
		t.Fatalf("FormatFromPath = %q, %v", f, ok)
	}
	if _, ok := image.FormatFromPath("noext"); ok {
		t.Fatal("expected FormatFromPath(noext) == false")
	}

	if fm, err := image.ParseOutputFormat("auto"); err != nil || fm != image.FormatAuto {
		t.Fatalf("ParseOutputFormat(auto) = %q, %v", fm, err)
	}
	if fm, err := image.ParseOutputFormat("png"); err != nil || fm.Resolve("image/webp", image.JPEG) != image.PNG {
		t.Fatalf("ParseOutputFormat(png) = %q, %v", fm, err)
	}
	if _, err := image.ParseOutputFormat("bad"); err == nil {
		t.Fatal("expected error for invalid output format")
	}
	if got := image.OutputFormat("").Resolve("image/webp", image.GIF); got != image.GIF {
		t.Fatalf("empty output format resolve = %q", got)
	}

	anchors := map[string]image.Position{
		"center":       image.Center,
		"top":          image.Top,
		"bottom":       image.Bottom,
		"left":         image.Left,
		"right":        image.Right,
		"top-left":     image.TopLeft,
		"top-right":    image.TopRight,
		"bottom-left":  image.BottomLeft,
		"bottom-right": image.BottomRight,
	}
	for name, want := range anchors {
		got, err := image.ParsePosition(name)
		if err != nil || got != want || got.String() != name {
			t.Fatalf("ParsePosition(%q) = %+v, %v", name, got, err)
		}
		fx, fy := got.Ratios()
		if fx < 0 || fx > 1 || fy < 0 || fy > 1 {
			t.Fatalf("ratios out of range for %q: %v,%v", name, fx, fy)
		}
	}
	var zeroPos image.Position
	if !zeroPos.IsCenter() || zeroPos.String() != "center" {
		t.Fatal("zero Position should behave as center")
	}
	if fx, fy := zeroPos.Ratios(); fx != 0.5 || fy != 0.5 {
		t.Fatalf("zero Position ratios = %v,%v", fx, fy)
	}
	focal, err := image.ParsePosition("0.25,0.75")
	if err != nil || focal.String() != "0.25,0.75" {
		t.Fatalf("ParsePosition(0.25,0.75) = %+v, %v", focal, err)
	}
	for _, bad := range []string{"bogus", "1.5,0.5", "0.5,-0.1", "abc,0.5", "0.5,xyz"} {
		if _, posErr := image.ParsePosition(bad); posErr == nil {
			t.Fatalf("expected error for position %q", bad)
		}
	}

	for raw, want := range map[string]image.Flip{
		"h":          image.FlipHorizontal,
		"horizontal": image.FlipHorizontal,
		"v":          image.FlipVertical,
		"vertical":   image.FlipVertical,
		"hv":         image.FlipBoth,
		"vh":         image.FlipBoth,
		"both":       image.FlipBoth,
	} {
		if got, flipErr := image.ParseFlip(raw); flipErr != nil || got != want {
			t.Fatalf("ParseFlip(%q) = %q, %v", raw, got, flipErr)
		}
	}
	if _, flipErr := image.ParseFlip("diag"); flipErr == nil {
		t.Fatal("expected flip parse error")
	}

	for raw, want := range map[string]image.Fit{
		"scale-down": image.FitScaleDown,
		"scale":      image.FitScale,
		"cover":      image.FitCover,
		"contain":    image.FitContain,
		"resize":     image.FitResize,
	} {
		if got, fitErr := image.ParseFit(raw); fitErr != nil || got != want {
			t.Fatalf("ParseFit(%q) = %q, %v", raw, got, fitErr)
		}
	}
	if _, fitErr := image.ParseFit("stretch"); fitErr == nil {
		t.Fatal("expected fit parse error")
	}

	if f, fErr := image.ParseFilter("greyscale"); fErr != nil || f != image.FilterGrayscale {
		t.Fatalf("ParseFilter(greyscale) = %q, %v", f, fErr)
	}
	if f, fErr := image.ParseFilter("negative"); fErr != nil || f != image.FilterInvert {
		t.Fatalf("ParseFilter(negative) = %q, %v", f, fErr)
	}
	if _, fErr := image.ParseFilter("unknown"); fErr == nil {
		t.Fatal("expected filter parse error")
	}

	crop, err := image.ParseCropRect("100,80,10,20")
	if err != nil || crop.String() != "100,80,10,20" {
		t.Fatalf("ParseCropRect = %+v, %v", crop, err)
	}
	for _, bad := range []string{"100,80,10", "0,80,10,20", "100,0,10,20", "100,80,-1,0"} {
		if _, cropErr := image.ParseCropRect(bad); cropErr == nil {
			t.Fatalf("expected crop error for %q", bad)
		}
	}
}

func TestFluentResizeCropCoverContainAndDominantColor(t *testing.T) {
	img := image.NewCanvasWithColor(200, 100, image.RGB(40, 120, 200))
	if got := img.DominantColor(); got != image.RGB(40, 120, 200) {
		t.Fatalf("dominant color = %v, want (40,120,200)", got)
	}
	if img.MimeType() != "image/png" || img.Extension() != "png" || img.Err() != nil {
		t.Fatalf("unexpected image metadata: %s %s %v", img.MimeType(), img.Extension(), img.Err())
	}

	if w, h := img.Clone().Resize(80, 80).Dimensions(); w != 80 || h != 80 {
		t.Fatalf("resize = %dx%d, want 80x80", w, h)
	}
	if w, h := img.Clone().Resize(200, 100).Dimensions(); w != 200 || h != 100 {
		t.Fatalf("same-size resize = %dx%d", w, h)
	}
	if w, h := img.Clone().Scale(100, 0).Dimensions(); w != 100 || h != 50 {
		t.Fatalf("scale W = %dx%d, want 100x50", w, h)
	}
	if w, h := img.Clone().Scale(0, 200).Dimensions(); w != 400 || h != 200 {
		t.Fatalf("scale H = %dx%d, want 400x200", w, h)
	}
	if w, h := img.Clone().Scale(100, 100).Dimensions(); w != 100 || h != 50 {
		t.Fatalf("scale both = %dx%d, want 100x50", w, h)
	}
	if w, h := img.Clone().Scale(0, 0).Dimensions(); w != 200 || h != 100 {
		t.Fatalf("scale 0,0 = %dx%d", w, h)
	}
	if w, h := img.Clone().ScaleDown(500, 0).Dimensions(); w != 200 || h != 100 {
		t.Fatalf("scaleDown = %dx%d, want 200x100", w, h)
	}
	if w, h := img.Clone().Cover(100, 100).Dimensions(); w != 100 || h != 100 {
		t.Fatalf("cover = %dx%d, want 100x100", w, h)
	}
	if w, h := img.Clone().CoverAt(100, 100, image.Focal(0.25, 0.75)).Dimensions(); w != 100 || h != 100 {
		t.Fatalf("coverAt = %dx%d, want 100x100", w, h)
	}

	contained := img.Clone().Contain(100, 100, image.DominantBackground())
	if w, h := contained.Dimensions(); w != 100 || h != 100 {
		t.Fatalf("contain = %dx%d, want 100x100", w, h)
	}
	px := contained.NRGBA().NRGBAAt(0, 0)
	if px.R != 40 || px.G != 120 || px.B != 200 || px.A != 255 {
		t.Fatalf("contain dominant padding pixel = %+v, want (40,120,200,255)", px)
	}

	if w, h := img.Clone().Crop(60, 40, 20, 10).Dimensions(); w != 60 || h != 40 {
		t.Fatalf("crop = %dx%d, want 60x40", w, h)
	}
	if w, h := img.Clone().Crop(999, 999, 190, 90).Dimensions(); w != 10 || h != 10 {
		t.Fatalf("clamped crop = %dx%d, want 10x10", w, h)
	}

	wrapped := image.FromNRGBA(img.NRGBA(), image.JPEG)
	if wrapped.Format() != image.JPEG || wrapped.Width() != 200 {
		t.Fatalf("FromNRGBA mismatch: %s %d", wrapped.Format(), wrapped.Width())
	}
	var nilImg *image.Image
	if nilImg.Clone() != nil {
		t.Fatal("nil Clone should return nil")
	}
}

func TestFiltersAdjustmentsNoopsAndWatermark(t *testing.T) {
	img := image.NewCanvasWithColor(32, 32, image.RGB(60, 120, 180))
	overlay := image.NewCanvasWithColor(16, 32, image.RGB(200, 80, 60))
	img.Place(overlay, image.TopRight, 0, 0, 100)

	orig := img.NRGBA().NRGBAAt(4, 4)

	// No-op adjustments leave pixels unchanged.
	noop := img.Clone().
		Orient().
		Brightness(0).
		Contrast(0).
		Gamma(1.0).
		Saturation(0).
		Blur(0).
		Sharpen(0).
		Pixelate(1).
		Colorize(0, 0, 0).
		Rotate(0, image.DominantBackground()).
		Place(overlay, image.Center, 0, 0, 0)
	if !bytes.Equal(noop.NRGBA().Pix, img.NRGBA().Pix) {
		t.Fatal("no-op chain modified pixels")
	}

	gray := img.Clone().Grayscale().NRGBA().NRGBAAt(4, 4)
	if gray.R != gray.G || gray.G != gray.B {
		t.Fatalf("grayscale pixel not neutral: %+v", gray)
	}

	if sep := img.Clone().Sepia().NRGBA().NRGBAAt(4, 4); sep == orig {
		t.Fatal("sepia did not change pixel")
	}
	if col := img.Clone().Colorize(20, -10, 5).NRGBA().NRGBAAt(4, 4); col.R <= orig.R || col.G >= orig.G {
		t.Fatalf("colorize unexpected pixel: %+v", col)
	}

	inv := img.Clone().Invert().NRGBA().NRGBAAt(4, 4)
	if inv.R != 195 || inv.G != 135 || inv.B != 75 {
		t.Fatalf("invert pixel = %+v, want (195,135,75)", inv)
	}

	bright := img.Clone().Brightness(25).NRGBA().NRGBAAt(4, 4)
	if bright.R <= orig.R {
		t.Fatalf("brightness did not brighten pixel: %d <= %d", bright.R, orig.R)
	}

	hc := img.Clone().Contrast(30).NRGBA().NRGBAAt(4, 4)
	if hc.R >= orig.R {
		t.Fatalf("contrast did not darken dark channel: %d >= %d", hc.R, orig.R)
	}

	gm := img.Clone().Gamma(2.0).NRGBA().NRGBAAt(4, 4)
	if gm.R <= orig.R {
		t.Fatalf("gamma 2.0 did not lift midtone: %d <= %d", gm.R, orig.R)
	}

	desat := img.Clone().Saturation(-100).NRGBA().NRGBAAt(4, 4)
	diff := int(desat.R) - int(desat.G)
	if diff < -1 || diff > 1 {
		t.Fatalf("saturation -100 not neutral: %+v", desat)
	}

	blurred := img.Clone().Blur(10).NRGBA().NRGBAAt(15, 16)
	if blurred.R <= 60 {
		t.Fatalf("blur did not blend across edge: R=%d", blurred.R)
	}

	sharp := img.Clone().Sharpen(40).NRGBA().NRGBAAt(15, 16)
	if sharp == orig {
		t.Fatalf("sharpen did not modify edge pixel")
	}

	pix := img.Clone().Pixelate(8)
	if pix.Width() != 32 || pix.Height() != 32 {
		t.Fatalf("pixelate dimensions = %dx%d", pix.Width(), pix.Height())
	}

	// Semi-transparent watermark at bottom-right.
	badge := image.NewCanvasWithColor(8, 8, image.RGBA(255, 255, 255, 128))
	stamped := img.Clone().Place(badge, image.BottomRight, 2, 2, 50)
	if stamped.NRGBA().NRGBAAt(26, 26) == img.NRGBA().NRGBAAt(26, 26) {
		t.Fatal("watermark did not blend onto bottom-right")
	}

	// Exercise parallelRows path on tall image (h >= 32).
	tall := image.NewCanvasWithColor(16, 64, image.RGB(100, 150, 200)).Brightness(10).Blur(2)
	if tall.Height() != 64 {
		t.Fatalf("tall height = %d", tall.Height())
	}

	for _, preset := range []image.Filter{
		image.FilterGrayscale,
		image.FilterSepia,
		image.FilterInvert,
		image.FilterWarm,
		image.FilterCool,
		image.FilterVivid,
		image.FilterVintage,
		image.FilterNoir,
	} {
		out := img.Clone().Filter(preset)
		if out.NRGBA().NRGBAAt(4, 4) == orig {
			t.Fatalf("filter %q did not change pixel", preset)
		}
	}
}

func TestRotationFlipFormatsIOAndExifOrientation(t *testing.T) {
	img := image.NewCanvasWithColor(40, 20, image.RGB(10, 200, 100))
	if w, h := img.Clone().Rotate(90, image.DominantBackground()).Dimensions(); w != 20 || h != 40 {
		t.Fatalf("rotate90 = %dx%d, want 20x40", w, h)
	}
	if w, h := img.Clone().Rotate(180, image.DominantBackground()).Dimensions(); w != 40 || h != 20 {
		t.Fatalf("rotate180 = %dx%d, want 40x20", w, h)
	}
	if w, h := img.Clone().Rotate(270, image.DominantBackground()).Dimensions(); w != 20 || h != 40 {
		t.Fatalf("rotate270 = %dx%d, want 20x40", w, h)
	}
	rot45 := img.Clone().Rotate(45, image.BackgroundColor(image.White))
	if rot45.Width() <= 40 || rot45.Height() <= 20 {
		t.Fatalf("rotate45 bounds did not expand: %dx%d", rot45.Width(), rot45.Height())
	}

	cond := img.Clone().
		When(true, func(i *image.Image) *image.Image { return i.Flip(image.FlipHorizontal) }).
		When(false, func(i *image.Image) *image.Image { return i.Resize(5, 5) }).
		Unless(true, func(i *image.Image) *image.Image { return i.Resize(5, 5) }).
		Unless(false, func(i *image.Image) *image.Image { return i.Flip(image.FlipVertical).Flip(image.FlipBoth) })
	if cond.Width() != 40 || cond.Height() != 20 {
		t.Fatalf("conditional flip dims = %dx%d", cond.Width(), cond.Height())
	}

	for _, fmt := range []image.Format{image.PNG, image.JPEG, image.WebP, image.AVIF, image.GIF, image.BMP} {
		data, err := img.Clone().Optimize(fmt, 85).Bytes()
		if err != nil {
			t.Fatalf("encode %s: %v", fmt, err)
		}
		decoded, err := image.FromReader(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("decode %s: %v", fmt, err)
		}
		if w, h := decoded.Dimensions(); w != 40 || h != 20 {
			t.Fatalf("roundtrip %s = %dx%d, want 40x20", fmt, w, h)
		}
		if decoded.Format() != fmt {
			t.Fatalf("detected format = %s, want %s", decoded.Format(), fmt)
		}
	}

	// Format helpers.
	if img.Clone().ToAVIF().Format() != image.AVIF {
		t.Fatal("ToAVIF helper mismatch")
	}
	if img.Clone().ToJPG().Format() != image.JPEG ||
		img.Clone().ToJPEG().Format() != image.JPEG ||
		img.Clone().ToWebP().Format() != image.WebP ||
		img.Clone().ToGIF().Format() != image.GIF ||
		img.Clone().ToBMP().Format() != image.BMP ||
		img.Clone().Quality(75).Err() != nil {
		t.Fatal("format setter helper mismatch")
	}

	// Response helper.
	resp := img.Clone().ToPNG().Response()
	if resp.Status != 200 || resp.Header.Get("Content-Type") != "image/png" || resp.Header.Get("ETag") == "" {
		t.Fatalf("unexpected Response: status=%d headers=%v", resp.Status, resp.Header)
	}

	// Base64 raw + data URI + invalid inputs.
	rawB64, err := img.Clone().ToPNG().Base64()
	if err != nil {
		t.Fatalf("Base64: %v", err)
	}
	if dec, bErr := image.FromBase64(rawB64); bErr != nil || dec.Width() != 40 {
		t.Fatalf("FromBase64(raw): %v", bErr)
	}
	uri, err := img.Clone().ToPNG().DataURI()
	if err != nil || !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Fatalf("DataURI failed: err=%v uri=%q", err, uri)
	}
	if fromURI, uErr := image.FromBase64(uri); uErr != nil || fromURI.Width() != 40 {
		t.Fatalf("FromBase64(uri) failed: err=%v", uErr)
	}
	if _, bErr := image.FromBase64("!!!not-base64!!!"); !errors.Is(bErr, image.ErrDecode) {
		t.Fatalf("expected ErrDecode for bad base64, got %v", bErr)
	}
	if _, bErr := image.FromBytes([]byte("not an image")); !errors.Is(bErr, image.ErrDecode) {
		t.Fatalf("expected ErrDecode for garbage bytes, got %v", bErr)
	}

	// Save & FromPath roundtrip.
	outPath := filepath.Join(t.TempDir(), "saved.png")
	if saveErr := img.Save(outPath); saveErr != nil {
		t.Fatalf("Save: %v", saveErr)
	}
	loaded, err := image.FromPath(outPath)
	if err != nil || loaded.Width() != 40 || loaded.Height() != 20 {
		t.Fatalf("FromPath: %v", err)
	}
	if _, missingErr := image.FromPath(filepath.Join(t.TempDir(), "missing.png")); missingErr == nil {
		t.Fatal("expected error for missing file")
	}

	// Pixel limit check before decoding.
	pngBytes, _ := image.NewCanvasWithColor(100, 100, image.Black).ToPNG().Bytes()
	if _, limErr := image.FromBytesWithLimit(pngBytes, 5000); !errors.Is(limErr, image.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", limErr)
	}

	// Synthetic JPEG with EXIF Orientation=6 (90° CW) swaps 40x20 -> 20x40 on Decode.
	jpgBytes, _ := img.Clone().ToJPG().Bytes()
	for _, orient := range []uint16{2, 3, 4, 5, 6, 7, 8} {
		withExif := injectJPEGExifOrientation(jpgBytes, orient)
		dec, decErr := image.FromBytes(withExif)
		if decErr != nil {
			t.Fatalf("decode EXIF orient=%d: %v", orient, decErr)
		}
		wantW, wantH := 40, 20
		if orient >= 5 {
			wantW, wantH = 20, 40
		}
		if w, h := dec.Dimensions(); w != wantW || h != wantH {
			t.Fatalf("EXIF orient=%d dims = %dx%d, want %dx%d", orient, w, h, wantW, wantH)
		}
	}
}

func injectJPEGExifOrientation(jpegData []byte, orient uint16) []byte {
	// Build minimal big-endian TIFF APP1 segment with Orientation tag (0x0112).
	var tiff bytes.Buffer
	tiff.WriteString("MM")
	_ = binary.Write(&tiff, binary.BigEndian, uint16(42))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(8)) // IFD0 offset
	_ = binary.Write(&tiff, binary.BigEndian, uint16(1)) // 1 entry
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(3)) // SHORT
	_ = binary.Write(&tiff, binary.BigEndian, uint32(1))
	_ = binary.Write(&tiff, binary.BigEndian, orient)
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0))

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	out.Write(jpegData[:2]) // SOI 0xFFD8
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(jpegData[2:])
	return out.Bytes()
}

func TestCustomTransformationDriverAndTransformValidation(t *testing.T) {
	img := image.NewCanvasWithColor(16, 16, image.RGB(10, 20, 30)).
		WithDriver(image.PureGoDriver{}).
		Transform(image.TransformationFunc(func(n *stdimage.NRGBA) error {
			for i := 0; i < len(n.Pix); i += 4 {
				n.Pix[i] = 255
			}
			return nil
		}))
	if got := img.NRGBA().NRGBAAt(0, 0).R; got != 255 {
		t.Fatalf("custom transform R=%d, want 255", got)
	}

	// Error propagation through chain.
	sentinel := errors.New("boom")
	broken := image.NewCanvas(8, 8).
		Transform(image.TransformationFunc(func(*stdimage.NRGBA) error { return sentinel })).
		Resize(4, 4).
		Sharpen(10)
	if !errors.Is(broken.Err(), sentinel) {
		t.Fatalf("expected sentinel error, got %v", broken.Err())
	}
	if resp := broken.Response(); resp.Status == 200 {
		t.Fatalf("expected failure response on broken chain, got %d", resp.Status)
	}

	// Accept negotiation edge cases.
	if got := image.FormatAuto.Resolve("image/webp,image/png,*/*", image.JPEG); got != image.WebP {
		t.Fatalf("accept webp got %s", got)
	}
	if got := image.FormatAuto.Resolve("image/webp;q=0,image/png,*/*", image.JPEG); got != image.JPEG {
		t.Fatalf("accept webp q=0 got %s", got)
	}
	if got := image.FormatAuto.Resolve("text/html,*/*", image.PNG); got != image.PNG {
		t.Fatalf("accept fallback got %s", got)
	}
	if got := image.FormatAuto.Resolve("", image.GIF); got != image.GIF {
		t.Fatalf("empty accept fallback got %s", got)
	}

	// Full Transform builder -> Query -> ParseTransform -> Apply roundtrip.
	full := image.NewTransform().
		Width(120).
		Height(80).
		DPR(2).
		Fit(image.FitContain).
		Position(image.TopLeft).
		Crop(100, 80, 5, 5).
		Background(image.DominantBackground()).
		Rotate(-90).
		Flip(image.FlipHorizontal).
		Sharpen(20).
		Contrast(15).
		Brightness(-10).
		Gamma(1.25).
		Saturation(30).
		Blur(5).
		Pixelate(4).
		Filter(image.FilterWarm).
		Filter(image.FilterWarm). // deduplicated
		Filter(image.FilterNoir).
		AutoFormat().
		Quality(82)

	q := full.Query()
	parsed, sig, err := image.ParseTransform(q)
	if err != nil || sig != "" || parsed.Query() != q {
		t.Fatalf("Transform roundtrip mismatch: got %q err=%v", parsed.Query(), err)
	}
	applied, err := full.Apply(image.NewCanvasWithColor(300, 200, image.RGB(50, 90, 140)))
	if err != nil || applied.Width() != 240 || applied.Height() != 160 {
		t.Fatalf("Apply full = %v, err=%v", applied, err)
	}
	if _, limErr := image.NewTransform().Width(200).Height(200).Fit(image.FitResize).
		ApplyWithLimit(image.NewCanvas(10, 10), 5000); !errors.Is(limErr, image.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge from ApplyWithLimit, got %v", limErr)
	}

	// Strict parser rejections.
	for _, bad := range []string{
		"unknown=1",
		"w=100&w=200",
		"w=0",
		"h=0",
		"dpr=0",
		"dpr=5",
		"rot=360",
		"rot=-360",
		"sharpen=0",
		"sharpen=101",
		"contrast=120",
		"brightness=-120",
		"gamma=0.05",
		"gamma=11.0",
		"saturation=101",
		"blur=0",
		"blur=101",
		"pixelate=0",
		"pixelate=101",
		"filter=warm,",
		"q=0",
		"q=101",
		"barekey",
		"w=%ZZ",
	} {
		if _, _, pErr := image.ParseTransform(bad); !errors.Is(pErr, image.ErrInvalidParameter) {
			t.Fatalf("expected ErrInvalidParameter for %q, got %v", bad, pErr)
		}
	}

	// SignedURL + Verify edge cases.
	urlEmpty, err := image.SignedURL("/img/", "secret", "/photos/a.jpg", image.NewTransform())
	if err != nil || !strings.HasPrefix(urlEmpty, "/img/photos/a.jpg?s=") {
		t.Fatalf("SignedURL(empty) = %q, %v", urlEmpty, err)
	}
	if image.Verify("secret", "photos/a.jpg", image.NewTransform(), "short") {
		t.Fatal("Verify should reject short signature")
	}
	if image.Verify("secret", "photos/a.jpg", image.NewTransform(), strings.Repeat("z", 32)) {
		t.Fatal("Verify should reject non-hex signature")
	}

	// Path traversal guards.
	for _, badPath := range []string{"", "/", "../secret", "a/../b", "a/./b", "a//b", `a\b`} {
		if _, pErr := image.NormalizePath(badPath); !errors.Is(pErr, image.ErrInvalidParameter) {
			t.Fatalf("expected path error for %q, got %v", badPath, pErr)
		}
	}

	// Config.Validate & Transform.Validate guardrails.
	cfg := image.DefaultConfig()
	if cfgErr := cfg.Validate(); cfgErr != nil {
		t.Fatalf("DefaultConfig().Validate(): %v", cfgErr)
	}
	if vErr := image.NewTransform().Width(5000).Validate(&cfg); !errors.Is(vErr, image.ErrInvalidParameter) {
		t.Fatalf("expected max dimension error, got %v", vErr)
	}
	if vErr := image.NewTransform().Height(5000).Validate(&cfg); !errors.Is(vErr, image.ErrInvalidParameter) {
		t.Fatalf("expected max height error, got %v", vErr)
	}
	if vErr := image.NewTransform().Quality(101).Validate(&cfg); !errors.Is(vErr, image.ErrInvalidParameter) {
		t.Fatalf("expected quality error, got %v", vErr)
	}
	tight := cfg
	tight.MaxPixels = 10_000
	if vErr := image.NewTransform().Width(200).Height(200).Validate(&tight); !errors.Is(vErr, image.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", vErr)
	}

	badConfigs := []func(*image.Config){
		func(c *image.Config) { c.MaxPixels = 0 },
		func(c *image.Config) { c.MaxDimension = 0 },
		func(c *image.Config) { c.Quality = 0 },
		func(c *image.Config) { c.Route = "img" },
		func(c *image.Config) { c.CachePath = "" },
		func(c *image.Config) { c.CachePath = "../escape" },
	}
	for i, mutate := range badConfigs {
		c := image.DefaultConfig()
		mutate(&c)
		if c.Validate() == nil {
			t.Fatalf("badConfig[%d] should fail Validate", i)
		}
	}
}

// splitRedBlue returns a 40x20 image whose left half is red and right half is blue.
func splitRedBlue() *image.Image {
	img := image.NewCanvasWithColor(40, 20, image.RGB(0, 0, 255))
	px := img.NRGBA()
	for y := range 20 {
		for x := range 20 {
			o := y*px.Stride + x*4
			px.Pix[o], px.Pix[o+1], px.Pix[o+2], px.Pix[o+3] = 255, 0, 0, 255
		}
	}
	return img
}

func TestRotateAndFlipWithAnchorMatchRotateFirstReference(t *testing.T) {
	t.Parallel()
	bg := image.BackgroundColor(image.Transparent)

	// `pos` is expressed in the rotated frame: rot=90&pos=top keeps the original left (red) half.
	got, err := image.NewTransform().Width(10).Height(10).Fit(image.FitCover).Position(image.Top).Rotate(90).Apply(splitRedBlue())
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	want := splitRedBlue().Rotate(90, bg).CoverAt(10, 10, image.Top)
	if !bytes.Equal(got.NRGBA().Pix, want.NRGBA().Pix) {
		t.Fatal("rot=90&pos=top differs from rotate-then-cover reference")
	}

	// flip=h&pos=left keeps the left edge of the flipped image (the original blue half).
	gotFlip, err := image.NewTransform().Width(10).Height(20).Fit(image.FitCover).Position(image.Left).Flip(image.FlipHorizontal).Apply(splitRedBlue())
	if err != nil {
		t.Fatalf("Apply flip: %v", err)
	}
	wantFlip := splitRedBlue().Flip(image.FlipHorizontal).CoverAt(10, 20, image.Left)
	if !bytes.Equal(gotFlip.NRGBA().Pix, wantFlip.NRGBA().Pix) {
		t.Fatal("flip=h&pos=left differs from flip-then-cover reference")
	}
	if c := gotFlip.NRGBA().NRGBAAt(5, 10); c.B != 255 || c.R != 0 {
		t.Fatalf("flip=h&pos=left kept %v, want blue", c)
	}
}

func TestShrinkOnLoadDoesNotBleedTransparentColour(t *testing.T) {
	t.Parallel()
	// 2x2: two fully transparent pixels whose (ignored) RGB is red, two opaque white pixels.
	img := image.NewCanvasWithColor(2, 2, image.RGB(255, 255, 255))
	px := img.NRGBA()
	for _, o := range []int{0, 4} {
		px.Pix[o], px.Pix[o+1], px.Pix[o+2], px.Pix[o+3] = 255, 0, 0, 0
	}
	c := img.Resize(1, 1).NRGBA().NRGBAAt(0, 0)
	if c.R != 255 || c.G != 255 || c.B != 255 {
		t.Fatalf("transparent red bled into the visible colour: %v", c)
	}
	if c.A < 126 || c.A > 129 {
		t.Fatalf("alpha = %d, want ~128", c.A)
	}
}

func TestAutoWidthQueryAndResolution(t *testing.T) {
	t.Parallel()
	tr := image.NewTransform().AutoWidth()
	if got := tr.Query(); got != "w=auto" {
		t.Fatalf("Query() = %q, want w=auto", got)
	}
	parsed, _, err := image.ParseTransform("w=auto")
	if err != nil {
		t.Fatalf("ParseTransform: %v", err)
	}
	if !parsed.IsAutoWidth() || parsed.Query() != "w=auto" {
		t.Fatalf("parsed auto width = %v, query %q", parsed.IsAutoWidth(), parsed.Query())
	}
	resolved := parsed.WithResolvedWidth(640)
	if resolved.IsAutoWidth() || resolved.Query() != "w=640" {
		t.Fatalf("resolved = auto %v, query %q", resolved.IsAutoWidth(), resolved.Query())
	}
}

func TestRemoteSourceQueryEncodingRoundTrips(t *testing.T) {
	t.Parallel()
	tr := image.NewTransform().Remote("https://images.example.com/a b.jpg?x=1")
	want := "remote=https%3A%2F%2Fimages.example.com%2Fa%20b.jpg%3Fx%3D1"
	if got := tr.Query(); got != want {
		t.Fatalf("Query() = %q, want %q", got, want)
	}
	parsed, _, err := image.ParseTransform(want)
	if err != nil {
		t.Fatalf("ParseTransform: %v", err)
	}
	gotURL, ok := parsed.RemoteURL()
	if !ok || gotURL != "https://images.example.com/a b.jpg?x=1" || parsed.Query() != want {
		t.Fatalf("parsed remote = %q, %v, query %q", gotURL, ok, parsed.Query())
	}
}

func TestProgressiveQueryAndDriverSupport(t *testing.T) {
	t.Parallel()
	tr := image.NewTransform().Progressive(true)
	if got := tr.Query(); got != "progressive=true" {
		t.Fatalf("Query() = %q, want progressive=true", got)
	}
	parsed, _, err := image.ParseTransform("progressive=true")
	if err != nil || !parsed.IsProgressive() || parsed.Query() != "progressive=true" {
		t.Fatalf("parsed progressive = %v, %q, %v", parsed.IsProgressive(), parsed.Query(), err)
	}
	img := image.NewCanvasWithColor(4, 4, image.RGB(1, 2, 3))
	if _, encErr := img.EncodeWithOptions(image.JPEG, 80, true); !errors.Is(encErr, image.ErrUnsupportedFormat) {
		t.Fatalf("pure progressive encode err = %v, want ErrUnsupportedFormat", encErr)
	}
}

func TestFacePositionUsesSkinRegion(t *testing.T) {
	t.Parallel()
	if pos, err := image.ParsePosition("face"); err != nil || pos.String() != "face" {
		t.Fatalf("ParsePosition(face) = %v, %v", pos, err)
	}
	tr := image.NewTransform().Position(image.Face)
	if tr.Query() != "pos=face" {
		t.Fatalf("Query() = %q, want pos=face", tr.Query())
	}
	base := image.NewCanvasWithColor(100, 100, image.RGB(30, 80, 200))
	skin := color.NRGBA{R: 224, G: 172, B: 140, A: 255}
	for y := range 20 {
		for x := range 20 {
			base.NRGBA().SetNRGBA(x, y, skin)
		}
	}
	face := base.Clone().CoverAt(50, 25, image.Face).NRGBA().NRGBAAt(1, 1)
	if face.R < 200 || face.G < 150 {
		t.Fatalf("face crop pixel = %v, want skin region", face)
	}
	center := base.Clone().CoverAt(50, 25, image.Center).NRGBA().NRGBAAt(1, 1)
	if center.B < 150 || center.R > 100 {
		t.Fatalf("center crop pixel = %v, want blue region", center)
	}
}

func TestMetadataModeQueryContract(t *testing.T) {
	t.Parallel()
	parsed, _, err := image.ParseTransform("metadata=keep")
	if err != nil || parsed.MetadataMode() != "keep" || parsed.Query() != "metadata=keep" {
		t.Fatalf("metadata parsed = %q, %q, %v", parsed.MetadataMode(), parsed.Query(), err)
	}
	parsed, _, err = image.ParseTransform("metadata=copyright")
	if err != nil || parsed.MetadataMode() != "copyright" {
		t.Fatalf("metadata=copyright = %q, %v", parsed.MetadataMode(), err)
	}
	if _, _, err := image.ParseTransform("metadata=bogus"); !errors.Is(err, image.ErrInvalidParameter) {
		t.Fatalf("bad metadata err = %v", err)
	}
}

func TestTIFFRoundTripsAndParses(t *testing.T) {
	t.Parallel()
	parsed, _, err := image.ParseTransform("fm=tiff")
	if err != nil || parsed.Query() != "fm=tiff" {
		t.Fatalf("fm=tiff parse = %q, %v", parsed.Query(), err)
	}
	data, err := image.NewCanvasWithColor(4, 4, image.RGB(10, 20, 30)).Encode(image.TIFF, 80)
	if err != nil {
		t.Fatalf("TIFF encode: %v", err)
	}
	decoded, err := image.FromBytes(data)
	if err != nil {
		t.Fatalf("TIFF decode: %v", err)
	}
	if w, h := decoded.Dimensions(); w != 4 || h != 4 {
		t.Fatalf("decoded TIFF dimensions = %dx%d", w, h)
	}
}

type paintAddon struct{}

func (paintAddon) Name() string { return "test-paint" }

func (paintAddon) Apply(_ context.Context, img *image.Image, options string) (*image.Image, error) {
	if options == "bad" {
		return nil, image.ErrInvalidParameter
	}
	img.NRGBA().SetNRGBA(0, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	return img, nil
}

func TestAddonRegistryAndQueryContract(t *testing.T) {
	t.Parallel()
	parsed, _, err := image.ParseTransform("addon=removebg&addon_opt=mode%3Dfast")
	if err != nil {
		t.Fatalf("ParseTransform: %v", err)
	}
	name, opts, ok := parsed.AddonSpec()
	if !ok || name != "removebg" || opts != "mode=fast" || parsed.Query() != "addon=removebg&addon_opt=mode%3Dfast" {
		t.Fatalf("addon parsed = %q %q %v, query %q", name, opts, ok, parsed.Query())
	}
	if _, _, orphanErr := image.ParseTransform("addon_opt=orphan"); !errors.Is(orphanErr, image.ErrInvalidParameter) {
		t.Fatalf("orphan addon_opt err = %v", orphanErr)
	}
	if _, _, badNameErr := image.ParseTransform("addon=bad/name"); !errors.Is(badNameErr, image.ErrInvalidParameter) {
		t.Fatalf("bad addon name err = %v", badNameErr)
	}
	if regErr := image.RegisterAddon(paintAddon{}); regErr != nil {
		t.Fatalf("RegisterAddon: %v", regErr)
	}
	t.Cleanup(func() { image.UnregisterAddon("test-paint") })
	img, err := image.NewCanvasWithColor(2, 2, image.Black).ApplyAddon(context.Background(), "test-paint", "")
	if err != nil {
		t.Fatalf("ApplyAddon: %v", err)
	}
	if c := img.NRGBA().NRGBAAt(0, 0); c.R != 255 || c.G != 255 || c.B != 255 {
		t.Fatalf("addon pixel = %v, want white", c)
	}
	if _, err := image.NewCanvas(1, 1).ApplyAddon(context.Background(), "missing-addon", ""); err == nil {
		t.Fatal("expected unknown addon error")
	}
}

func TestBorderRadiusPadAndOverlayQueryContract(t *testing.T) {
	t.Parallel()
	tr := image.NewTransform().Width(10).Border(2, image.RGB(255, 0, 0)).Radius(3).Pad(1, 2, 3, 4).Overlay("logo.png", 50, image.TopLeft, 4, 5)
	want := "w=10&border=2,ff0000&radius=3&pad=1,2,3,4&overlay=logo.png,50,top-left,4,5"
	if got := tr.Query(); got != want {
		t.Fatalf("Query() = %q, want %q", got, want)
	}
	parsed, _, err := image.ParseTransform(want)
	if err != nil {
		t.Fatalf("ParseTransform: %v", err)
	}
	if got := parsed.Query(); got != want {
		t.Fatalf("parsed Query() = %q, want %q", got, want)
	}

	padded := image.NewCanvasWithColor(4, 4, image.RGB(10, 20, 30)).Pad(1, 2, 3, 4, image.White)
	w, h := padded.Dimensions()
	if w != 10 || h != 8 {
		t.Fatalf("padded dimensions = %dx%d, want 10x8", w, h)
	}
	if c := padded.NRGBA().NRGBAAt(0, 0); c != (color.NRGBA{R: 255, G: 255, B: 255, A: 255}) {
		t.Fatalf("corner = %v, want white", c)
	}
	if c := padded.NRGBA().NRGBAAt(4, 1); c != (color.NRGBA{R: 10, G: 20, B: 30, A: 255}) {
		t.Fatalf("inner pixel = %v, want source color", c)
	}
	rounded := image.NewCanvasWithColor(10, 10, image.White).RoundCorners(3)
	if a := rounded.NRGBA().NRGBAAt(0, 0).A; a != 0 {
		t.Fatalf("rounded corner alpha = %d, want 0", a)
	}
	if a := rounded.NRGBA().NRGBAAt(5, 5).A; a != 255 {
		t.Fatalf("center alpha = %d, want 255", a)
	}
}
