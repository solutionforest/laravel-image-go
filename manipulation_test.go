package image_test

import (
	"errors"
	stdimage "image"
	"strings"
	"testing"

	image "github.com/solutionforest/laravel-image-go"
)

func TestFluentResizeCropCoverContainAndDominantColor(t *testing.T) {
	img := image.NewCanvasWithColor(200, 100, image.RGB(40, 120, 200))
	if got := img.DominantColor(); got != image.RGB(40, 120, 200) {
		t.Fatalf("dominant color = %v, want (40,120,200)", got)
	}

	if w, h := img.Clone().Resize(80, 80).Dimensions(); w != 80 || h != 80 {
		t.Fatalf("resize = %dx%d, want 80x80", w, h)
	}
	if w, h := img.Clone().Scale(100, 0).Dimensions(); w != 100 || h != 50 {
		t.Fatalf("scale = %dx%d, want 100x50", w, h)
	}
	if w, h := img.Clone().ScaleDown(500, 0).Dimensions(); w != 200 || h != 100 {
		t.Fatalf("scaleDown = %dx%d, want 200x100", w, h)
	}
	if w, h := img.Clone().CoverAt(100, 100, image.Focal(0.25, 0.75)).Dimensions(); w != 100 || h != 100 {
		t.Fatalf("cover = %dx%d, want 100x100", w, h)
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
}

func TestFiltersAndAdjustments(t *testing.T) {
	img := image.NewCanvasWithColor(32, 32, image.RGB(60, 120, 180))
	overlay := image.NewCanvasWithColor(16, 32, image.RGB(200, 80, 60))
	img.Place(overlay, image.TopRight, 0, 0, 100)

	orig := img.NRGBA().NRGBAAt(4, 4)

	gray := img.Clone().Grayscale().NRGBA().NRGBAAt(4, 4)
	if gray.R != gray.G || gray.G != gray.B {
		t.Fatalf("grayscale pixel not neutral: %+v", gray)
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

func TestRotationFormatsBase64AndPixelLimit(t *testing.T) {
	img := image.NewCanvasWithColor(40, 20, image.RGB(10, 200, 100))
	if w, h := img.Clone().Rotate(90, image.DominantBackground()).Dimensions(); w != 20 || h != 40 {
		t.Fatalf("rotate90 = %dx%d, want 20x40", w, h)
	}
	rot45 := img.Clone().Rotate(45, image.BackgroundColor(image.White))
	if rot45.Width() <= 40 || rot45.Height() <= 20 {
		t.Fatalf("rotate45 bounds did not expand: %dx%d", rot45.Width(), rot45.Height())
	}

	for _, fmt := range []image.Format{image.PNG, image.JPEG, image.WebP, image.GIF, image.BMP} {
		data, err := img.Clone().Optimize(fmt, 85).Bytes()
		if err != nil {
			t.Fatalf("encode %s: %v", fmt, err)
		}
		decoded, err := image.FromBytes(data)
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

	uri, err := img.Clone().ToPNG().DataURI()
	if err != nil || !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Fatalf("DataURI failed: err=%v uri=%q", err, uri)
	}
	fromURI, err := image.FromBase64(uri)
	if err != nil || fromURI.Width() != 40 {
		t.Fatalf("FromBase64(uri) failed: err=%v", err)
	}

	pngBytes, _ := image.NewCanvasWithColor(100, 100, image.Black).ToPNG().Bytes()
	if _, err := image.FromBytesWithLimit(pngBytes, 5000); !errors.Is(err, image.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
}

func TestCustomTransformationAndAcceptNegotiation(t *testing.T) {
	img := image.NewCanvasWithColor(16, 16, image.RGB(10, 20, 30)).
		Transform(image.TransformationFunc(func(n *stdimage.NRGBA) error {
			for i := 0; i < len(n.Pix); i += 4 {
				n.Pix[i] = 255
			}
			return nil
		}))
	if got := img.NRGBA().NRGBAAt(0, 0).R; got != 255 {
		t.Fatalf("custom transform R=%d, want 255", got)
	}

	if got := image.FormatAuto.Resolve("image/webp,image/png,*/*", image.JPEG); got != image.WebP {
		t.Fatalf("accept webp got %s", got)
	}
	if got := image.FormatAuto.Resolve("image/webp;q=0,image/png,*/*", image.JPEG); got != image.JPEG {
		t.Fatalf("accept webp q=0 got %s", got)
	}
	if got := image.FormatAuto.Resolve("text/html,*/*", image.PNG); got != image.PNG {
		t.Fatalf("accept fallback got %s", got)
	}
}
