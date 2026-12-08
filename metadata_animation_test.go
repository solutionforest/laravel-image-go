package image

import (
	"bytes"
	"errors"
	stdimage "image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"testing"
)

// syntheticICC is a small recognizable byte sequence that the codecs treat as an opaque profile.
func syntheticICC() []byte {
	icc := []byte("SFICC\x00\x00\x00\x04")
	for i := range 600 {
		icc = append(icc, byte(i))
	}
	return icc
}

func statusCode(err error) int {
	var se interface{ StatusCode() int }
	if errors.As(err, &se) {
		return se.StatusCode()
	}
	return 0
}

func TestICCProfileSurvivesResizeAndCanBeStripped(t *testing.T) {
	icc := syntheticICC()

	jpegSrc, err := NewCanvasWithColor(96, 64, RGB(20, 90, 160)).ToJPG().Quality(90).Bytes()
	if err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	jpegSrc = embedICC(jpegSrc, JPEG, icc)

	img, err := FromBytes(jpegSrc)
	if err != nil {
		t.Fatalf("decode jpeg with ICC: %v", err)
	}
	if !bytes.Equal(img.ICCProfile(), icc) {
		t.Fatal("decoded JPEG should expose the ICC profile")
	}
	resized, err := img.Clone().Resize(48, 32).ToJPG().Bytes()
	if err != nil {
		t.Fatalf("encode resized jpeg: %v", err)
	}
	if got := readICCProfile(resized, JPEG); !bytes.Equal(got, icc) {
		t.Fatal("ICC profile should survive a resize round-trip")
	}
	stripped, err := img.Clone().StripICC().ToJPG().Bytes()
	if err != nil {
		t.Fatalf("encode stripped jpeg: %v", err)
	}
	if got := readICCProfile(stripped, JPEG); len(got) != 0 {
		t.Fatal("StripICC should drop the ICC profile")
	}
}

func TestICCProfileSurvivesPNGAndWebP(t *testing.T) {
	icc := syntheticICC()
	cases := []struct {
		name   string
		format Format
		to     func(*Image) *Image
	}{
		{"png", PNG, func(i *Image) *Image { return i.ToPNG() }},
		{"webp", WebP, func(i *Image) *Image { return i.ToWebP() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src, err := tc.to(NewCanvasWithColor(64, 48, RGB(10, 120, 200))).Bytes()
			if err != nil {
				t.Fatalf("encode source: %v", err)
			}
			src = embedICC(src, tc.format, icc)
			img, err := FromBytes(src)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			out, err := tc.to(img.Clone().Resize(32, 24)).Bytes()
			if err != nil {
				t.Fatalf("encode derivative: %v", err)
			}
			if got := readICCProfile(out, tc.format); !bytes.Equal(got, icc) {
				t.Fatalf("%s ICC not preserved through resize", tc.name)
			}
			stripped, err := tc.to(img.Clone().StripICC()).Bytes()
			if err != nil {
				t.Fatalf("encode stripped: %v", err)
			}
			if got := readICCProfile(stripped, tc.format); len(got) != 0 {
				t.Fatalf("%s StripICC did not drop the profile", tc.name)
			}
		})
	}
}

func jpegWithExifGPS(jpeg []byte) []byte {
	tiff := []byte{
		'M', 'M', 0, 42, 0, 0, 0, 8, // big-endian TIFF, IFD0 at 8
		0, 1, // one entry
		0x88, 0x25, // GPSInfoIFDPointer
		0, 4, 0, 0, 0, 1, // LONG, count 1
		0, 0, 0, 0, // value 0
		0, 0, 0, 0, // next IFD
	}
	payload := append([]byte("Exif\x00\x00"), tiff...)
	segLen := len(payload) + 2
	out := append([]byte{}, jpeg[:2]...)
	out = append(out, 0xFF, 0xE1, byte(segLen>>8), byte(segLen))
	out = append(out, payload...)
	out = append(out, jpeg[2:]...)
	return out
}

func TestExifGPSIsStrippedFromOutput(t *testing.T) {
	plain, err := NewCanvasWithColor(64, 48, RGB(20, 90, 160)).ToJPG().Quality(90).Bytes()
	if err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	withGPS := jpegWithExifGPS(plain)
	if !bytes.Contains(withGPS, []byte("Exif\x00\x00")) {
		t.Fatal("fixture should contain EXIF")
	}
	out, err := FromBytes(withGPS)
	if err != nil {
		t.Fatalf("decode jpeg with EXIF: %v", err)
	}
	encoded, err := out.Resize(32, 24).ToJPG().Bytes()
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	if bytes.Contains(encoded, []byte("Exif\x00\x00")) {
		t.Fatal("EXIF/GPS must not be written to output")
	}
}

func makeAnimatedGIF(frames, width, height int) []byte {
	g := &gif.GIF{Config: stdimage.Config{Width: width, Height: height}}
	for i := range frames {
		pm := stdimage.NewPaletted(stdimage.Rect(0, 0, width, height), palette.Plan9)
		fill := color.NRGBA{R: uint8(i * 20), G: 80, B: 120, A: 255}
		for y := range height {
			for x := range width {
				pm.Set(x, y, fill)
			}
		}
		g.Image = append(g.Image, pm)
		g.Delay = append(g.Delay, 10)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func TestAnimatedGIFDetectionAndFramePreservingResize(t *testing.T) {
	src := makeAnimatedGIF(10, 40, 20)
	info := detectAnimation(src)
	if !info.animated || info.frames != 10 || info.format != GIF {
		t.Fatalf("detection = %+v, want animated gif with 10 frames", info)
	}

	tOut := NewTransform().Width(20).Format(GIF)
	out, err := transformAnimatedGIF(src, tOut, DefaultMaxPixels, 200)
	if err != nil {
		t.Fatalf("transform animated gif: %v", err)
	}
	g, err := gif.DecodeAll(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode transformed gif: %v", err)
	}
	if len(g.Image) != 10 {
		t.Fatalf("frame count = %d, want 10", len(g.Image))
	}
	if g.Delay[0] != 10 {
		t.Fatalf("delay = %d, want 10 centiseconds", g.Delay[0])
	}
	if w := g.Image[0].Bounds().Dx(); w != 20 {
		t.Fatalf("frame width = %d, want 20", w)
	}
}

func TestAnimatedGIFFrameAndPixelCaps(t *testing.T) {
	src := makeAnimatedGIF(10, 40, 20)
	tOut := NewTransform().Width(20).Format(GIF)

	if _, err := transformAnimatedGIF(src, tOut, DefaultMaxPixels, 3); statusCode(err) != 422 {
		t.Fatalf("frame cap error = %v (status %d), want 422", err, statusCode(err))
	}
	if _, err := transformAnimatedGIF(src, tOut, 5_000, 200); statusCode(err) != 422 {
		t.Fatalf("pixel cap error = %v (status %d), want 422", err, statusCode(err))
	}
}
