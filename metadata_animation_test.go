package image

import (
	"bytes"
	"encoding/binary"
	"errors"
	stdimage "image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"os"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/gen2brain/webp"
)

// syntheticICC is a small recognizable byte sequence that the codecs treat as an opaque profile.
func syntheticICC() []byte {
	icc := []byte("SFICC\x00\x00\x00\x04")
	for i := range 600 {
		icc = append(icc, byte(i))
	}
	// Valid ICC header data colour space signature: pixels are decoded to RGB, so the profile
	// must describe RGB data to be kept.
	copy(icc[16:20], "RGB ")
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
		for y := range height {
			for x := range width {
				pm.Set(x, y, color.NRGBA{
					R: uint8((x*7 + i*40) % 256),
					G: uint8((y*9 + i*25) % 256),
					B: uint8((x + y + i*30) % 256),
					A: 255,
				})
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

// iccDescription parses the ICC `desc` tag (`mluc` or ASCII `desc`).
func iccDescription(icc []byte) string {
	if len(icc) < 132 {
		return ""
	}
	count := int(binary.BigEndian.Uint32(icc[128:132]))
	for i := range count {
		entry := 132 + i*12
		if entry+12 > len(icc) {
			break
		}
		if string(icc[entry:entry+4]) != "desc" {
			continue
		}
		offset := int(binary.BigEndian.Uint32(icc[entry+4 : entry+8]))
		size := int(binary.BigEndian.Uint32(icc[entry+8 : entry+12]))
		end := min(offset+size, len(icc))
		if offset >= end {
			return ""
		}
		tag := icc[offset:end]
		if len(tag) >= 28 && string(tag[0:4]) == "mluc" {
			length := int(binary.BigEndian.Uint32(tag[20:24]))
			stringOffset := int(binary.BigEndian.Uint32(tag[24:28]))
			textEnd := min(stringOffset+length, len(tag))
			if stringOffset < textEnd {
				units := make([]uint16, 0, (textEnd-stringOffset)/2)
				for j := stringOffset; j+1 < textEnd; j += 2 {
					units = append(units, binary.BigEndian.Uint16(tag[j:j+2]))
				}
				return string(utf16.Decode(units))
			}
		} else if len(tag) >= 12 && string(tag[0:4]) == "desc" {
			length := int(binary.BigEndian.Uint32(tag[8:12]))
			textEnd := min(12+length, len(tag))
			return strings.TrimRight(string(tag[12:textEnd]), "\x00")
		}
	}
	return ""
}

func TestRealColorProfilesRoundTrip(t *testing.T) {
	cases := []struct {
		file string
		want string
	}{
		{"testdata/DisplayP3.icc", "Display P3"},
		{"testdata/AdobeRGB1998.icc", "Adobe RGB"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			icc, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			if desc := iccDescription(icc); !strings.Contains(desc, tc.want) {
				t.Fatalf("fixture description = %q, want it to contain %q", desc, tc.want)
			}
			source, err := NewCanvasWithColor(64, 48, RGB(210, 140, 60)).
				WithICCProfile(icc).ToJPG().Quality(90).Bytes()
			if err != nil {
				t.Fatalf("encode source: %v", err)
			}
			decoded, err := FromBytes(source)
			if err != nil {
				t.Fatalf("decode source: %v", err)
			}
			if !bytes.Equal(decoded.ICCProfile(), icc) {
				t.Fatal("decoded profile differs from fixture")
			}
			output, err := decoded.Clone().Resize(32, 24).ToJPG().Bytes()
			if err != nil {
				t.Fatalf("re-encode: %v", err)
			}
			roundTrip, err := FromBytes(output)
			if err != nil {
				t.Fatalf("decode round-trip: %v", err)
			}
			if !bytes.Equal(roundTrip.ICCProfile(), icc) {
				t.Fatal("profile should survive resize round-trip")
			}
			if desc := iccDescription(roundTrip.ICCProfile()); !strings.Contains(desc, tc.want) {
				t.Fatalf("round-tripped description = %q, want %q", desc, tc.want)
			}
		})
	}
}

// webpWithMetadata injects ICC, EXIF (GPS) and XMP chunks into the first VP8X-bearing WebP.
func webpWithMetadata(data, icc []byte) []byte {
	chunks, ok := parseRIFFChunks(data)
	if !ok {
		panic("invalid webp fixture")
	}
	out := []byte("RIFF\x00\x00\x00\x00WEBP")
	for _, chunk := range chunks {
		if string(chunk.fourcc[:]) == "VP8X" {
			patched := append([]byte(nil), chunk.payload...)
			patched[0] |= 0x02 | 0x08 | 0x04 | 0x20
			out = appendRIFFChunk(out, chunk.fourcc, patched)
			out = appendRIFFChunk(out, [4]byte{'I', 'C', 'C', 'P'}, icc)
			out = appendRIFFChunk(out, [4]byte{'E', 'X', 'I', 'F'}, []byte("Exif\x00\x00GPS"))
			out = appendRIFFChunk(out, [4]byte{'X', 'M', 'P', ' '}, []byte("<xmp/>gps"))
		} else {
			out = appendRIFFChunk(out, chunk.fourcc, chunk.payload)
		}
	}
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)-8))
	return out
}

func readAnimatedWebPFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/animated.webp")
	if err != nil {
		t.Fatalf("read animated webp fixture: %v", err)
	}
	return data
}

func TestAnimatedWebPDetectionSanitizeAndTransforms(t *testing.T) {
	base := readAnimatedWebPFixture(t)
	info := detectAnimation(base)
	if !info.animated || info.frames != 4 || info.format != WebP || info.width != 32 || info.height != 24 {
		t.Fatalf("detection = %+v, want animated 32x24 WebP with 4 frames", info)
	}

	icc := []byte("SFICC-animated-webp-profile")
	withMeta := webpWithMetadata(base, icc)
	if got, ok := sanitizeAnimatedWebP(withMeta, false); !ok || bytes.Contains(got, []byte("EXIF")) ||
		bytes.Contains(got, []byte("XMP ")) || bytes.Contains(got, []byte("GPS")) {
		t.Fatal("sanitize should strip EXIF/XMP/GPS")
	} else if !bytes.Contains(got, []byte("ICCP")) {
		t.Fatal("ICC should be kept by default")
	}
	stripped, ok := sanitizeAnimatedWebP(withMeta, true)
	if !ok || bytes.Contains(stripped, []byte("ICCP")) {
		t.Fatal("stripICC should remove ICCP")
	}

	// Fail closed: a truncated container (last chunk claims more bytes than exist) may hide
	// EXIF we cannot remove, so it must never be passed through as-is.
	truncated := withMeta[:len(withMeta)-3]
	if got, ok := sanitizeAnimatedWebP(truncated, false); ok || got != nil {
		t.Fatal("truncated WebP must fail closed instead of passing EXIF/GPS through")
	}

	// WebP -> GIF keeps every frame and resizes.
	gifOut, err := transformAnimatedFrames(base, WebP, GIF, NewTransform().Width(16), DefaultMaxPixels, 200, 80)
	if err != nil {
		t.Fatalf("webp->gif: %v", err)
	}
	g, err := gif.DecodeAll(bytes.NewReader(gifOut))
	if err != nil {
		t.Fatalf("decode gif: %v", err)
	}
	if len(g.Image) != 4 || g.Image[0].Bounds().Dx() != 16 {
		t.Fatalf("gif frames=%d width=%d, want 4x16", len(g.Image), g.Image[0].Bounds().Dx())
	}

	// WebP -> WebP keeps every frame.
	webpOut, err := transformAnimatedFrames(base, WebP, WebP, NewTransform().Width(16), DefaultMaxPixels, 200, 80)
	if err != nil {
		t.Fatalf("webp->webp: %v", err)
	}
	w, err := webp.DecodeAll(bytes.NewReader(webpOut))
	if err != nil {
		t.Fatalf("decode webp: %v", err)
	}
	if len(w.Image) != 4 || w.Image[0].Bounds().Dx() != 16 {
		t.Fatalf("webp frames=%d width=%d, want 4x16", len(w.Image), w.Image[0].Bounds().Dx())
	}

	// GIF -> WebP keeps every frame (item 6 parity).
	gifSrc := makeAnimatedGIF(4, 32, 24)
	fromGIF, err := transformAnimatedFrames(gifSrc, GIF, WebP, NewTransform().Width(16), DefaultMaxPixels, 200, 80)
	if err != nil {
		t.Fatalf("gif->webp: %v", err)
	}
	gw, err := webp.DecodeAll(bytes.NewReader(fromGIF))
	if err != nil {
		t.Fatalf("decode gif->webp: %v", err)
	}
	if len(gw.Image) != 4 || gw.Image[0].Bounds().Dx() != 16 {
		t.Fatalf("gif->webp frames=%d width=%d, want 4x16", len(gw.Image), gw.Image[0].Bounds().Dx())
	}
}
