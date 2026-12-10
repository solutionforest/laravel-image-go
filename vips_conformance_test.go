//go:build vips && cgo

package image_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	stdimage "image"
	stdcolor "image/color"
	"image/jpeg"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/storage"

	image "github.com/solutionforest/laravel-image-go"
)

func conformanceGradient(w, h int) *stdimage.NRGBA {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			i := img.PixOffset(x, y)
			img.Pix[i+0] = uint8(128 + 100*math.Sin(2*math.Pi*float64(x)/float64(w)))
			img.Pix[i+1] = uint8(128 + 100*math.Sin(2*math.Pi*float64(y)/float64(h)))
			img.Pix[i+2] = uint8(128 + 100*math.Sin(2*math.Pi*float64(x+y)/float64(w+h)))
			img.Pix[i+3] = 0xFF
		}
	}
	return img
}

func psnr(a, b *stdimage.NRGBA) float64 {
	if a.Rect.Dx() != b.Rect.Dx() || a.Rect.Dy() != b.Rect.Dy() {
		return 0
	}
	var sum float64
	n := 0
	for y := range a.Rect.Dy() {
		for x := range a.Rect.Dx() {
			ai, bi := a.PixOffset(x, y), b.PixOffset(x, y)
			for c := range 3 {
				d := float64(a.Pix[ai+c]) - float64(b.Pix[bi+c])
				sum += d * d
				n++
			}
		}
	}
	if n == 0 || sum == 0 {
		return math.Inf(1)
	}
	mse := sum / float64(n)
	return 10 * math.Log10(255*255/mse)
}

const conformanceMinPSNR = 35.0

func requirePSNR(t *testing.T, label string, want, got *stdimage.NRGBA) {
	t.Helper()
	if v := psnr(want, got); v < conformanceMinPSNR {
		t.Fatalf("%s: PSNR %.2f dB < %.1f dB", label, v, conformanceMinPSNR)
	}
}

func conformanceSource(t *testing.T, format image.Format, source *stdimage.NRGBA) []byte {
	t.Helper()
	quality := 90
	if format == image.WebP {
		// Lossless so the fixture is unambiguous; see TestVipsDecodeConformance for why the
		// WebP case is checked against the source pixels rather than the pure decoder.
		quality = 100
	}
	data, err := image.FromNRGBA(source, image.PNG).Encode(format, quality)
	if err != nil {
		t.Fatalf("encode %s source: %v", format, err)
	}
	return data
}

func TestVipsDecodeConformance(t *testing.T) {
	driver, err := image.NewVipsDriver()
	if err != nil {
		t.Fatalf("NewVipsDriver: %v", err)
	}
	pure := image.PureGoDriver{}
	// A larger source narrows the JPEG decoder difference (Go vs libjpeg-turbo chroma
	// upsampling) below the 35 dB threshold.
	source := conformanceGradient(160, 120)

	for _, format := range []image.Format{image.JPEG, image.PNG, image.WebP, image.GIF} {
		t.Run(string(format), func(t *testing.T) {
			src := conformanceSource(t, format, source)

			vipsImg, err := image.FromBytesWithDriver(src, 1_000_000, driver)
			if err != nil {
				t.Fatalf("vips decode: %v", err)
			}

			if format == image.WebP {
				// golang.org/x/image/webp (used by the pure driver) decodes lossless WebP about
				// 28 dB off the true pixels; PIL, the libvips CLI, and this driver all agree
				// with the source. Compare against the source as ground truth.
				requirePSNR(t, "decode (vs source)", source, vipsImg.NRGBA())
				return
			}

			pureImg, err := image.FromBytesWithDriver(src, 1_000_000, pure)
			if err != nil {
				t.Fatalf("pure decode: %v", err)
			}
			pw, ph := pureImg.Dimensions()
			vw, vh := vipsImg.Dimensions()
			if pw != vw || ph != vh {
				t.Fatalf("dimensions = %dx%d, want %dx%d", vw, vh, pw, ph)
			}
			requirePSNR(t, "decode", pureImg.NRGBA(), vipsImg.NRGBA())
		})
	}
}

func TestVipsDecodeHintConformance(t *testing.T) {
	driver, err := image.NewVipsDriver()
	if err != nil {
		t.Fatalf("NewVipsDriver: %v", err)
	}
	src := conformanceSource(t, image.JPEG, conformanceGradient(160, 120))

	// Contain hint.
	pureImg, err := image.FromBytes(src)
	if err != nil {
		t.Fatalf("pure decode: %v", err)
	}
	transform := image.NewTransform().Width(32).Height(24).Fit(image.FitContain)
	wantImg, err := transform.Apply(pureImg)
	if err != nil {
		t.Fatalf("pure transform: %v", err)
	}

	hinted, err := image.FromBytesWithHintAndDriver(src, 1_000_000, driver, 32, 24)
	if err != nil {
		t.Fatalf("vips hinted decode: %v", err)
	}
	gotImg, err := transform.Apply(hinted)
	if err != nil {
		t.Fatalf("vips transform: %v", err)
	}
	requirePSNR(t, "contain hint", wantImg.NRGBA(), gotImg.NRGBA())

	// Cover hint (fill/crop).
	coverDriver, ok := driver.(image.CoverHintedDecoder)
	if !ok {
		t.Fatal("vips driver does not implement CoverHintedDecoder")
	}
	decoded, err := coverDriver.DecodeWithCoverHint(src, 1_000_000, 32, 24)
	if err != nil {
		t.Fatalf("cover hinted decode: %v", err)
	}
	coverWant, err := image.NewTransform().Width(32).Height(24).Fit(image.FitCover).Apply(pureImg)
	if err != nil {
		t.Fatalf("pure cover: %v", err)
	}
	// The hinted decode returns at least enough pixels to cover the box; the caller still runs
	// its cover (a no-op when the backend already cropped).
	coverGot, err := image.FromNRGBA(decoded.NRGBA, decoded.Format).
		Cover(32, 24).Encode(image.PNG, 100)
	if err != nil {
		t.Fatalf("cover hinted encode: %v", err)
	}
	gotCover, err := image.FromBytes(coverGot)
	if err != nil {
		t.Fatalf("decode cover hinted: %v", err)
	}
	requirePSNR(t, "cover hint", coverWant.NRGBA(), gotCover.NRGBA())
}

func TestVipsExifOrientation(t *testing.T) {
	driver, err := image.NewVipsDriver()
	if err != nil {
		t.Fatalf("NewVipsDriver: %v", err)
	}
	base, err := image.FromNRGBA(conformanceGradient(160, 80), image.PNG).Encode(image.JPEG, 90)
	if err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	for _, orient := range []uint16{1, 2, 3, 4, 5, 6, 7, 8} {
		withExif := base
		if orient > 1 {
			withExif = injectJPEGExifOrientation(base, orient)
		}
		pureImg, err := image.FromBytesWithDriver(withExif, 1_000_000, image.PureGoDriver{})
		if err != nil {
			t.Fatalf("orient %d pure: %v", orient, err)
		}
		vipsImg, err := image.FromBytesWithDriver(withExif, 1_000_000, driver)
		if err != nil {
			t.Fatalf("orient %d vips: %v", orient, err)
		}
		pw, ph := pureImg.Dimensions()
		vw, vh := vipsImg.Dimensions()
		if pw != vw || ph != vh {
			t.Fatalf("orient %d dimensions = %dx%d, want %dx%d", orient, vw, vh, pw, ph)
		}
		requirePSNR(t, fmt.Sprintf("orient %d", orient), pureImg.NRGBA(), vipsImg.NRGBA())
	}
}

func TestVipsEncodeConformance(t *testing.T) {
	driver, err := image.NewVipsDriver()
	if err != nil {
		t.Fatalf("NewVipsDriver: %v", err)
	}
	src := conformanceGradient(64, 48)

	for _, format := range []image.Format{image.JPEG, image.PNG, image.WebP, image.AVIF} {
		t.Run(string(format), func(t *testing.T) {
			pureBytes, err := image.PureGoDriver{}.Encode(src, format, 90)
			if err != nil {
				t.Fatalf("pure encode: %v", err)
			}
			vipsBytes, err := driver.Encode(src, format, 90)
			if err != nil {
				t.Fatalf("vips encode: %v", err)
			}
			pureDecoded, err := image.FromBytes(pureBytes)
			if err != nil {
				t.Fatalf("decode pure output: %v", err)
			}
			vipsDecoded, err := image.FromBytes(vipsBytes)
			if err != nil {
				t.Fatalf("decode vips output: %v", err)
			}
			requirePSNR(t, "encode", pureDecoded.NRGBA(), vipsDecoded.NRGBA())
		})
	}
}

func TestVipsPixelLimitAndICC(t *testing.T) {
	driver, err := image.NewVipsDriver()
	if err != nil {
		t.Fatalf("NewVipsDriver: %v", err)
	}
	src := conformanceSource(t, image.JPEG, conformanceGradient(160, 120))
	if _, decErr := driver.Decode(src, 1000); !errors.Is(decErr, image.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", decErr)
	}

	icc, err := os.ReadFile("testdata/DisplayP3.icc")
	if err != nil {
		t.Fatalf("read ICC fixture: %v", err)
	}
	withICC := jpegWithICC(t, icc)
	decoded, err := driver.Decode(withICC, 10_000_000)
	if err != nil {
		t.Fatalf("decode ICC jpeg: %v", err)
	}
	if len(decoded.ICCProfile) != len(icc) {
		t.Fatalf("vips decoded ICC len = %d, want %d", len(decoded.ICCProfile), len(icc))
	}
}

// TestVipsRouteEndToEnd exercises IMAGE_DRIVER=vips selection and the shrink-on-load cover path
// through the real signed route.
func TestVipsRouteEndToEnd(t *testing.T) {
	t.Chdir(t.TempDir())
	pkg := image.New()

	app, err := laravel.New(laravel.Options{
		Env: config.NewEnv(map[string]string{
			"APP_KEY":          "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			"APP_DEBUG":        "true",
			"FILESYSTEM_DISK":  "local",
			"IMAGE_DRIVER":     "vips",
			"IMAGE_MAX_PIXELS": "4000000",
		}),
		Packages: []laravel.Package{pkg},
	})
	if err != nil {
		t.Fatalf("laravel.New: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })

	var buf bytes.Buffer
	if encErr := jpeg.Encode(&buf, conformanceGradient(400, 300), &jpeg.Options{Quality: 90}); encErr != nil {
		t.Fatalf("encode seed jpeg: %v", encErr)
	}
	ctx := app.Context(context.Background())
	if putErr := storage.From(ctx).Put(ctx, "photos/seed.jpg", buf.Bytes()); putErr != nil {
		t.Fatalf("put seed: %v", putErr)
	}

	signed, err := image.URL(ctx, "photos/seed.jpg",
		image.NewTransform().Width(200).Height(200).Fit(image.FitCover).Format(image.JPEG))
	if err != nil {
		t.Fatalf("sign URL: %v", err)
	}

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+signed, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", signed, rec.Code, rec.Body.String())
	}
	out, err := image.FromBytes(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if w, h := out.Dimensions(); w != 200 || h != 200 {
		t.Fatalf("response dimensions = %dx%d, want 200x200", w, h)
	}
}

// TestVipsDropsCMYKICCProfile mirrors the pure-driver CMYK assertions through the libvips
// conformance suite: decode must strip the CMYK profile, and every re-encoded format must stay
// profile-free while keeping the RGB pixels intact.
func TestVipsDropsCMYKICCProfile(t *testing.T) {
	driver, err := image.NewVipsDriver()
	if err != nil {
		t.Fatalf("NewVipsDriver: %v", err)
	}
	source, err := os.ReadFile("testdata/cmyk.jpg")
	if err != nil {
		t.Fatalf("read CMYK fixture: %v", err)
	}

	decoded, err := driver.Decode(source, 10_000_000)
	if err != nil {
		t.Fatalf("vips decode CMYK JPEG: %v", err)
	}
	if len(decoded.ICCProfile) != 0 {
		t.Fatal("vips driver must drop the CMYK ICC profile on decode")
	}

	cases := []struct {
		name   string
		format image.Format
		marker []byte
	}{
		{"jpeg", image.JPEG, []byte("ICC_PROFILE")},
		{"png", image.PNG, []byte("iCCP")},
		{"webp", image.WebP, []byte("ICCP")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := driver.Encode(decoded.NRGBA, tc.format, 85)
			if err != nil {
				t.Fatalf("vips encode %s: %v", tc.name, err)
			}
			if bytes.Contains(out, tc.marker) {
				t.Fatalf("vips %s output must not carry an ICC profile", tc.name)
			}
			roundTrip, err := image.FromBytes(out)
			if err != nil {
				t.Fatalf("decode vips %s output: %v", tc.name, err)
			}
			if len(roundTrip.ICCProfile()) != 0 {
				t.Fatalf("vips %s output must not carry an ICC profile", tc.name)
			}
			if got := psnr(decoded.NRGBA, roundTrip.NRGBA()); got < 25 {
				t.Fatalf("vips %s output PSNR = %.1f dB, want >= 25 dB", tc.name, got)
			}
		})
	}
}

// borderedNRGBA builds a solid-black border around a clearly different inner gradient.
func borderedNRGBA(width, height, border int) *stdimage.NRGBA {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			if x < border || y < border || x >= width-border || y >= height-border {
				img.SetNRGBA(x, y, stdcolor.NRGBA{A: 255})
				continue
			}
			r := uint8(max(60, (x-border)*255/(width-2*border)))
			g := uint8(max(60, (y-border)*255/(height-2*border)))
			img.SetNRGBA(x, y, stdcolor.NRGBA{R: r, G: g, B: 200, A: 255})
		}
	}
	return img
}

// TestVipsSmartCropAndTrimConformance checks that the libvips driver uses its own smartcrop and
// find_trim while still producing the geometry the URL contract expects.
func TestVipsSmartCropAndTrimConformance(t *testing.T) {
	driver, err := image.NewVipsDriver()
	if err != nil {
		t.Fatalf("NewVipsDriver: %v", err)
	}
	if _, ok := driver.(image.SmartCropper); !ok {
		t.Fatal("vips driver does not implement SmartCropper")
	}
	if _, ok := driver.(image.BorderTrimmer); !ok {
		t.Fatal("vips driver does not implement BorderTrimmer")
	}

	pngAt := func(img *stdimage.NRGBA) []byte {
		data, encErr := image.FromNRGBA(img, image.PNG).Encode(image.PNG, 100)
		if encErr != nil {
			t.Fatalf("encode png: %v", encErr)
		}
		return data
	}

	smartSrc := pngAt(conformanceGradient(320, 240))
	pureSmart, err := image.FromBytesWithDriver(smartSrc, 1_000_000, image.PureGoDriver{})
	if err != nil {
		t.Fatalf("pure decode: %v", err)
	}
	vipsSmart, err := image.FromBytesWithDriver(smartSrc, 1_000_000, driver)
	if err != nil {
		t.Fatalf("vips decode: %v", err)
	}
	pureCover := pureSmart.CoverAt(200, 160, image.Smart)
	vipsCover := vipsSmart.CoverAt(200, 160, image.Smart)
	if w, h := pureCover.Dimensions(); w != 200 || h != 160 {
		t.Fatalf("pure smart cover = %dx%d, want 200x160", w, h)
	}
	if w, h := vipsCover.Dimensions(); w != 200 || h != 160 {
		t.Fatalf("vips smart cover = %dx%d, want 200x160", w, h)
	}

	trimSrc := pngAt(borderedNRGBA(200, 160, 20))
	pureTrimImg, err := image.FromBytesWithDriver(trimSrc, 1_000_000, image.PureGoDriver{})
	if err != nil {
		t.Fatalf("pure decode: %v", err)
	}
	vipsTrimImg, err := image.FromBytesWithDriver(trimSrc, 1_000_000, driver)
	if err != nil {
		t.Fatalf("vips decode: %v", err)
	}
	pureTrim := pureTrimImg.Trim(10)
	vipsTrim := vipsTrimImg.Trim(10)
	pw, ph := pureTrim.Dimensions()
	vw, vh := vipsTrim.Dimensions()
	if pw != 160 || ph != 120 {
		t.Fatalf("pure trim = %dx%d, want 160x120", pw, ph)
	}
	if vw != pw || vh != ph {
		t.Fatalf("vips find_trim = %dx%d, want %dx%d (pure geometry)", vw, vh, pw, ph)
	}

	// Letterbox bars (border on one axis only) must still be trimmed by both drivers.
	letterbox := borderedNRGBA(200, 200, 20)
	full := borderedNRGBA(200, 160, 0)
	for y := range 160 {
		copy(letterbox.Pix[(y+20)*letterbox.Stride:(y+21)*letterbox.Stride], full.Pix[y*full.Stride:(y+1)*full.Stride])
	}
	letterboxSrc := pngAt(letterbox)
	for _, tc := range []struct {
		name   string
		driver image.Driver
	}{{"pure", image.PureGoDriver{}}, {"vips", driver}} {
		img, decErr := image.FromBytesWithDriver(letterboxSrc, 1_000_000, tc.driver)
		if decErr != nil {
			t.Fatalf("%s decode: %v", tc.name, decErr)
		}
		if w, h := img.Trim(10).Dimensions(); w != 200 || h != 160 {
			t.Fatalf("%s letterbox trim = %dx%d, want 200x160", tc.name, w, h)
		}
	}
}
