package image_test

import (
	"bytes"
	"context"
	"math"
	"net/http"
	"os"
	"testing"

	stdimage "image"

	"go.laravel.com/storage"

	image "github.com/solutionforest/laravel-image-go"
)

// psnrCMYK compares two same-sized NRGBA buffers; 30 dB is a generous lossy-codec tolerance.
func psnrCMYK(a, b *stdimage.NRGBA) float64 {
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
	return 10 * math.Log10(255*255/(sum/float64(n)))
}

func hasVariance(img *stdimage.NRGBA) bool {
	if img.Rect.Empty() {
		return false
	}
	first := img.Pix[img.PixOffset(img.Rect.Min.X, img.Rect.Min.Y):]
	for y := range img.Rect.Dy() {
		for x := range img.Rect.Dx() {
			o := img.PixOffset(x, y)
			if !bytes.Equal(img.Pix[o:o+4], first[:4]) {
				return true
			}
		}
	}
	return false
}

func TestCMYKICCProfileDroppedOnDecodeAndReencode(t *testing.T) {
	source, err := os.ReadFile("testdata/cmyk.jpg")
	if err != nil {
		t.Fatalf("read CMYK fixture: %v", err)
	}

	decoded, err := image.FromBytes(source)
	if err != nil {
		t.Fatalf("decode CMYK JPEG: %v", err)
	}
	if len(decoded.ICCProfile()) != 0 {
		t.Fatal("the CMYK ICC profile must be dropped when pixels are decoded to RGB")
	}

	reference := decoded.Clone().Resize(32, 24).NRGBA()
	if !hasVariance(reference) {
		t.Fatal("decoded CMYK pixels should keep their structure")
	}

	cases := []struct {
		name   string
		to     func(*image.Image) *image.Image
		marker []byte
	}{
		{"jpeg", func(i *image.Image) *image.Image { return i.ToJPG() }, []byte("ICC_PROFILE")},
		{"png", func(i *image.Image) *image.Image { return i.ToPNG() }, []byte("iCCP")},
		{"webp", func(i *image.Image) *image.Image { return i.ToWebP() }, []byte("ICCP")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tc.to(decoded.Clone().Resize(32, 24)).Quality(85).Bytes()
			if err != nil {
				t.Fatalf("re-encode: %v", err)
			}
			if bytes.Contains(out, tc.marker) {
				t.Fatalf("%s output must not carry an ICC profile", tc.name)
			}
			roundTrip, err := image.FromBytes(out)
			if err != nil {
				t.Fatalf("decode re-encoded %s: %v", tc.name, err)
			}
			if len(roundTrip.ICCProfile()) != 0 {
				t.Fatalf("%s output must not carry an ICC profile", tc.name)
			}
			if got := psnrCMYK(reference, roundTrip.NRGBA()); got < 25 {
				t.Fatalf("%s output PSNR = %.1f dB, want >= 25 dB (pixels intact)", tc.name, got)
			}
		})
	}
}

func TestCMYKSourceNegotiatesAVIFFromRoute(t *testing.T) {
	source, err := os.ReadFile("testdata/cmyk.jpg")
	if err != nil {
		t.Fatalf("read CMYK fixture: %v", err)
	}

	app := newAHL705App(t, nil)
	ctx := app.Context(context.Background())
	if putErr := storage.From(ctx).Put(ctx, "photos/cmyk.jpg", source); putErr != nil {
		t.Fatalf("put CMYK JPEG: %v", putErr)
	}
	autoURL, err := image.URL(ctx, "photos/cmyk.jpg", image.NewTransform().Width(32).AutoFormat())
	if err != nil {
		t.Fatalf("auto URL: %v", err)
	}
	res := serveGo(t, app, ctx, autoURL, map[string]string{"Accept": "image/avif,image/webp,*/*"})
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "image/avif" {
		t.Fatalf("res = %d %q, want 200 image/avif (a CMYK profile is stripped on decode)",
			res.Code, res.Header().Get("Content-Type"))
	}
}

func TestClassifyICCOnlyKeepsRGBProfiles(t *testing.T) {
	cmyk := make([]byte, 128)
	copy(cmyk[16:20], "CMYK")
	if got := image.ClassifyICC(cmyk); got != image.SourceICCNone {
		t.Fatalf("ClassifyICC(CMYK) = %v, want SourceICCNone", got)
	}
	if got := image.ClassifyICC([]byte("not a profile")); got != image.SourceICCNone {
		t.Fatalf("ClassifyICC(short) = %v, want SourceICCNone", got)
	}

	for _, file := range []string{"testdata/DisplayP3.icc", "testdata/AdobeRGB1998.icc"} {
		icc, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if got := image.ClassifyICC(icc); got != image.SourceICCNonSRGB {
			t.Fatalf("ClassifyICC(%s) = %v, want SourceICCNonSRGB", file, got)
		}
	}
}
