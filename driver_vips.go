//go:build vips && cgo

// Package image's optional libvips driver. It is compiled in only with `-tags vips` and cgo,
// and is selected only when IMAGE_DRIVER=vips. The default build stays pure Go and CGO-free.
package image

/*
#cgo pkg-config: vips
#include <vips/vips.h>

// iv_harden applies the libvips hardening the driver relies on. Our own driver only ever calls
// format-specific loaders for jpeg/png/webp/gif/heif-avif, which is the real allowlist, so the
// operation blocks below are defence in depth against a future code path dispatching generically.
static void iv_harden(void) {
	vips_block_untrusted_set(TRUE);

	// vips.Startup is a process-wide sync.Once: if the host application started libvips first
	// with its own Config, our cache/concurrency settings would be ignored. Enforce them here.
	vips_cache_set_max(0);
	vips_cache_set_max_mem(0);
	vips_cache_set_max_files(0);
	vips_concurrency_set(1);

	static const char *blocked[] = {
		"svgload", "svgload_buffer", "svgload_source",
		"pdfload", "pdfload_buffer", "pdfload_source",
		"magickload", "magickload_buffer", "magickload_source",
		"tiffload", "tiffload_buffer", "tiffload_source",
		"rawload",
		"matload",
		"fitsload",
		"jxlload", "jxlload_buffer", "jxlload_source",
	};
	for (size_t i = 0; i < sizeof(blocked) / sizeof(blocked[0]); i++) {
		vips_operation_block_set(blocked[i], TRUE);
	}
}

static int iv_version(int flag) { return vips_version(flag); }

static int iv_cache_max(void) { return vips_cache_get_max() + (int)vips_cache_get_max_mem() + vips_cache_get_max_files(); }
static int iv_concurrency(void) { return vips_concurrency_get(); }
*/
import "C"

import (
	"fmt"
	stdimage "image"
	"sync"

	"github.com/cshum/vipsgen/vips"
)

// vipsMinMajor / vipsMinMinor are the minimum libvips version the driver supports.
const (
	vipsMinMajor = 8
	vipsMinMinor = 15
)

var (
	vipsInitOnce sync.Once
	errVipsInit  error
)

// VipsDriver decodes and encodes images with libvips. Decode uses shrink-on-load when the route
// passes a target-size hint; encode uses libvips savers for JPEG/PNG/WebP. GIF, AVIF and BMP
// fall back to the pure driver (AVIF cannot carry ICC in either encoder).
type VipsDriver struct{}

// NewVipsDriver initialises libvips once (with hardening) and returns a VipsDriver.
func NewVipsDriver() (Driver, error) {
	err := initVips()
	if err != nil {
		return nil, err
	}
	return VipsDriver{}, nil
}

func initVips() error {
	vipsInitOnce.Do(func() {
		major, minor := int(C.iv_version(0)), int(C.iv_version(1))
		if major < vipsMinMajor || (major == vipsMinMajor && minor < vipsMinMinor) {
			errVipsInit = fmt.Errorf(
				"image: libvips >= %d.%d is required (found %d.%d); rebuild the container or install a newer libvips",
				vipsMinMajor, vipsMinMinor, major, minor)
			return
		}

		// Concurrency 1 and no operation cache: our CPU semaphore already bounds parallelism,
		// and a shared op cache across untrusted requests is an unnecessary memory risk.
		vips.Startup(&vips.Config{
			ConcurrencyLevel: 1,
			MaxCacheFiles:    0,
			MaxCacheMem:      0,
			MaxCacheSize:     0,
		})
		C.iv_harden()
	})
	return errVipsInit
}

// Dimensions reads the image size and format from the header using the pure header parser, so the
// pre-decode pixel-limit check never touches libvips.
func (VipsDriver) Dimensions(data []byte) (width, height int, format Format, err error) {
	return PureGoDriver{}.Dimensions(data)
}

// Decode decodes data into an EXIF-oriented *image.NRGBA, enforcing maxPixels from the header.
func (d VipsDriver) Decode(data []byte, maxPixels uint64) (*DecodedImage, error) {
	return d.decode(data, maxPixels, 0, 0, false)
}

// DecodeWithHint decodes with a target box hint so libvips can shrink on load; the result fits
// inside the box (contain). A zero dimension is derived from the source aspect.
func (d VipsDriver) DecodeWithHint(data []byte, maxPixels uint64, targetWidth, targetHeight int) (*DecodedImage, error) {
	return d.decode(data, maxPixels, targetWidth, targetHeight, false)
}

// DecodeWithCoverHint decodes with a target box hint for a centre fit=cover crop; the result has
// at least enough pixels to fill the box (the caller's cover finishes the exact crop/resize).
func (d VipsDriver) DecodeWithCoverHint(data []byte, maxPixels uint64, targetWidth, targetHeight int) (*DecodedImage, error) {
	return d.decode(data, maxPixels, targetWidth, targetHeight, true)
}

func (d VipsDriver) decode(data []byte, maxPixels uint64, targetWidth, targetHeight int, cover bool) (*DecodedImage, error) {
	err := initVips()
	if err != nil {
		return nil, err
	}
	width, height, format, err := d.Dimensions(data)
	if err != nil {
		return nil, err
	}
	if maxPixels > 0 && uint64(width)*uint64(height) > maxPixels {
		return nil, newTooLargeError(width, height, maxPixels)
	}

	// BMP has no libvips loader in the builds we target; use the pure decoder so behaviour is
	// identical.
	switch format {
	case JPEG, PNG, WebP, GIF, AVIF:
	case BMP:
		return PureGoDriver{}.Decode(data, maxPixels)
	default:
		return nil, newUnsupportedFormatError(string(format))
	}

	image, err := loadVipsImage(data, format, width, height, targetWidth, targetHeight, cover)
	if err != nil {
		return nil, newDecodeError(fmt.Sprintf("could not decode image: %v", err))
	}
	defer image.Close()

	nrgba, err := vipsImageToNRGBA(image)
	if err != nil {
		return nil, newDecodeError(fmt.Sprintf("could not convert decoded image: %v", err))
	}
	return &DecodedImage{NRGBA: nrgba, Format: format, ICCProfile: rgbOnlyICC(readICCProfile(data, format))}, nil
}

// loadVipsImage loads data through libvips. When a useful shrink hint is present it uses
// thumbnail (shrink-on-load); otherwise it uses the format-specific loader. Only the formats in
// the allowlist above reach here.
func loadVipsImage(data []byte, format Format, srcW, srcH, targetW, targetH int, cover bool) (*vips.Image, error) {
	// The header dimensions are pre-EXIF-orientation; thumbnail and jpeg autorotate upright, so
	// compare the hint against the upright source size.
	postW, postH := srcW, srcH
	if format == JPEG {
		if orient := readJPEGExifOrientation(data); orient >= 5 && orient <= 8 {
			postW, postH = srcH, srcW
		}
	}

	boxW, boxH := targetW, targetH
	if boxW == 0 {
		boxW = postW
	}
	if boxH == 0 {
		boxH = postH
	}
	wantsShrink := boxW > 0 && boxH > 0 && (boxW < postW || boxH < postH)

	if wantsShrink && format == JPEG {
		// JPEG DCT-domain shrink is the cheapest decode: reduce by a power-of-two factor at
		// load, then our own cover/resize finishes the last step.
		if shrink := jpegShrinkFactor(postW, postH, boxW, boxH); shrink > 1 {
			return vips.NewJpegloadBuffer(data, &vips.JpegloadBufferOptions{
				Shrink:     shrink,
				Autorotate: true,
				FailOn:     vips.FailOnError,
			})
		}
	}

	if wantsShrink {
		options := &vips.ThumbnailBufferOptions{
			Height:   boxH,
			Size:     vips.SizeDown,
			NoRotate: format != JPEG,
			FailOn:   vips.FailOnError,
			Crop:     vips.InterestingNone,
		}
		if cover {
			options.Crop = vips.InterestingCentre
		}
		return vips.NewThumbnailBuffer(data, boxW, options)
	}

	return loadVipsFull(data, format)
}

// jpegShrinkFactor returns the largest libjpeg DCT scale-down (1, 2, 4 or 8) that still leaves
// at least the target box in both dimensions, so the final resize only fine-tunes.
func jpegShrinkFactor(srcW, srcH, boxW, boxH int) int {
	factor := 1
	for factor < 8 && srcW/(factor*2) >= boxW && srcH/(factor*2) >= boxH {
		factor *= 2
	}
	return factor
}

func loadVipsFull(data []byte, format Format) (*vips.Image, error) {
	switch format {
	case JPEG:
		return vips.NewJpegloadBuffer(data, &vips.JpegloadBufferOptions{Autorotate: true, FailOn: vips.FailOnError})
	case PNG:
		return vips.NewPngloadBuffer(data, &vips.PngloadBufferOptions{FailOn: vips.FailOnError})
	case WebP:
		return vips.NewWebploadBuffer(data, &vips.WebploadBufferOptions{N: 1, FailOn: vips.FailOnError})
	case GIF:
		return vips.NewGifloadBuffer(data, &vips.GifloadBufferOptions{N: 1, FailOn: vips.FailOnError})
	case AVIF:
		return vips.NewHeifloadBuffer(data, &vips.HeifloadBufferOptions{N: 1, FailOn: vips.FailOnError})
	default:
		return nil, fmt.Errorf("unsupported format %s", format)
	}
}

// vipsImageToNRGBA converts a loaded vips image into a straight-alpha *image.NRGBA. EXIF
// orientation has already been applied by the loader (JPEG) or thumbnail.
func vipsImageToNRGBA(image *vips.Image) (*stdimage.NRGBA, error) {
	// CMYK JPEGs load as 4-band CMYK; without a conversion the K channel would be read as
	// alpha. thumbnail already imports CMYK, but jpegload (full and DCT-shrink paths) does not.
	if image.Interpretation() == vips.InterpretationCmyk {
		err := image.Colourspace(vips.InterpretationSrgb, nil)
		if err != nil {
			return nil, err
		}
	}

	// Normalise to 8-bit sRGB bands.
	if image.BandFormat() != vips.BandFormatUchar {
		if image.BandFormat() == vips.BandFormatUshort {
			// Match Go's 16-bit->8-bit downscale (high byte).
			err := image.Linear([]float64{1.0 / 257.0}, []float64{0}, nil)
			if err != nil {
				return nil, err
			}
		}
		err := image.Cast(vips.BandFormatUchar, nil)
		if err != nil {
			return nil, err
		}
	}
	if image.Bands() == 1 || image.Bands() == 2 {
		err := image.Colourspace(vips.InterpretationSrgb, nil)
		if err != nil {
			return nil, err
		}
	}

	width, height := image.Width(), image.Height()
	bands := image.Bands()
	raw, err := image.WriteToMemory()
	if err != nil {
		return nil, err
	}

	switch bands {
	case 3:
		if len(raw) < width*height*3 {
			return nil, fmt.Errorf("short pixel buffer: got %d, want %d", len(raw), width*height*3)
		}
		dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, width, height))
		parallelRows(height, func(y0, y1 int) {
			for y := y0; y < y1; y++ {
				src := y * width * 3
				dstOff := y * dst.Stride
				for x := range width {
					dst.Pix[dstOff+x*4+0] = raw[src+x*3+0]
					dst.Pix[dstOff+x*4+1] = raw[src+x*3+1]
					dst.Pix[dstOff+x*4+2] = raw[src+x*3+2]
					dst.Pix[dstOff+x*4+3] = 0xFF
				}
			}
		})
		return dst, nil
	case 4:
		if len(raw) < width*height*4 {
			return nil, fmt.Errorf("short pixel buffer: got %d, want %d", len(raw), width*height*4)
		}
		return &stdimage.NRGBA{Pix: raw, Stride: width * 4, Rect: stdimage.Rect(0, 0, width, height)}, nil
	default:
		return nil, fmt.Errorf("unsupported band count %d", bands)
	}
}

// Encode encodes img into format. JPEG/PNG/WebP use libvips savers, and AVIF uses libheif (AV1)
// when available. GIF and BMP use the pure encoder. The outer Image.Encode call attaches the ICC
// profile for JPEG/PNG/WebP, matching the pure driver; AVIF carries no ICC in either backend.
func (d VipsDriver) Encode(img *stdimage.NRGBA, format Format, quality int) ([]byte, error) {
	return d.encodeVips(img, format, quality, false)
}

// EncodeProgressive encodes progressive JPEG or interlaced PNG output with libvips.
func (d VipsDriver) EncodeProgressive(img *stdimage.NRGBA, format Format, quality int) ([]byte, error) {
	return d.encodeVips(img, format, quality, true)
}

func (VipsDriver) encodeVips(img *stdimage.NRGBA, format Format, quality int, progressive bool) ([]byte, error) {
	err := initVips()
	if err != nil {
		return nil, err
	}
	q := clampInt(quality, 1, 100)
	switch format {
	case GIF, BMP, TIFF:
		return PureGoDriver{}.Encode(img, format, quality)
	case JPEG, PNG, WebP, AVIF:
	default:
		return nil, newUnsupportedFormatError(string(format))
	}

	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	pixels := img.Pix
	stride := img.Stride
	bands := 4
	if format == JPEG && !isOpaqueNRGBA(img) {
		// JPEG drops alpha; flatten onto white exactly like the pure driver.
		flat := flattenWhite(img)
		pixels, stride, width, height = flat.Pix, flat.Stride, flat.Rect.Dx(), flat.Rect.Dy()
	}
	// vips_image_new_from_memory expects tightly packed rows (stride == width*bands).
	if stride != width*bands || len(pixels) < width*height*bands {
		compact := make([]byte, width*height*bands)
		for y := range height {
			copy(compact[y*width*bands:(y+1)*width*bands], pixels[y*stride:y*stride+width*bands])
		}
		pixels = compact
	}

	image, err := vips.NewImageFromMemory(pixels, width, height, bands)
	if err != nil {
		return nil, newEncodeError(err.Error())
	}
	defer image.Close()

	srgb, err := image.Copy(&vips.CopyOptions{Interpretation: vips.InterpretationSrgb})
	if err != nil {
		return nil, newEncodeError(err.Error())
	}
	defer srgb.Close()

	switch format {
	case JPEG:
		buf, err := srgb.JpegsaveBuffer(&vips.JpegsaveBufferOptions{Q: q, Keep: vips.KeepNone, Interlace: progressive})
		if err != nil {
			return nil, newEncodeError(err.Error())
		}
		return buf, nil
	case PNG:
		options := vips.DefaultPngsaveBufferOptions()
		options.Keep = vips.KeepNone
		options.Interlace = progressive
		buf, err := srgb.PngsaveBuffer(options)
		if err != nil {
			return nil, newEncodeError(err.Error())
		}
		return buf, nil
	case WebP:
		options := vips.DefaultWebpsaveBufferOptions()
		options.Q = q
		options.Lossless = q == 100
		options.Keep = vips.KeepNone
		buf, err := srgb.WebpsaveBuffer(options)
		if err != nil {
			return nil, newEncodeError(err.Error())
		}
		return buf, nil
	case AVIF:
		options := vips.DefaultHeifsaveBufferOptions()
		options.Q = q
		options.Bitdepth = 8
		options.Compression = vips.HeifCompressionAv1
		// libheif "effort" runs 0 (fastest) .. 9 (slowest/best); IMAGE_AVIF_SPEED runs the
		// opposite way (0 = best/slowest, 10 = fastest).
		options.Effort = 9 - min(avifSpeed(), 9)
		options.Keep = vips.KeepNone
		buf, err := srgb.HeifsaveBuffer(options)
		if err != nil {
			// libvips may be built without libheif/AV1; fall back to the pure AVIF encoder.
			return PureGoDriver{}.Encode(img, format, quality)
		}
		return buf, nil
	default:
		return nil, newUnsupportedFormatError(string(format))
	}
}

// SmartCrop picks a width x height window with libvips' attention strategy (pos=smart). It
// returns done=false when libvips cannot run so the caller falls back to the in-tree focal point.
func (VipsDriver) SmartCrop(img *stdimage.NRGBA, width, height int) (*stdimage.NRGBA, bool) {
	if err := initVips(); err != nil || width < 1 || height < 1 {
		return nil, false
	}
	source, err := nrgbaToVips(img)
	if err != nil {
		return nil, false
	}
	defer source.Close()
	if source.Width() < width || source.Height() < height {
		return nil, false
	}
	err = source.Smartcrop(width, height, nil)
	if err != nil {
		return nil, false
	}
	cropped, err := vipsImageToNRGBA(source)
	if err != nil {
		return nil, false
	}
	return cropped, true
}

// TrimBorder trims a uniform border with libvips find_trim (trim=...). It returns done=false when
// libvips cannot run or the box is degenerate so the caller falls back to the in-tree scanner.
func (VipsDriver) TrimBorder(img *stdimage.NRGBA, tolerance int) (*stdimage.NRGBA, bool) {
	err := initVips()
	if err != nil {
		return nil, false
	}
	source, err := nrgbaToVips(img)
	if err != nil {
		return nil, false
	}
	defer source.Close()
	b := img.Bounds()
	// libvips' default find_trim background is white; use the top-left pixel like the pure
	// scanner so any uniform border colour is trimmed.
	reference := img.NRGBAAt(b.Min.X, b.Min.Y)
	options := vips.DefaultFindTrimOptions()
	options.Threshold = float64(trimThreshold(tolerance))
	options.Background = []float64{float64(reference.R), float64(reference.G), float64(reference.B), float64(reference.A)}
	left, top, width, height, err := source.FindTrim(options)
	if err != nil || width <= 0 || height <= 0 {
		return nil, false
	}
	// A single-pixel box means libvips saw the whole image as background; keep the source so a
	// fully uniform image (for example a 1x1 transparent icon) never collapses to nothing.
	if width <= 1 && height <= 1 {
		return nil, false
	}
	// Only skip the crop when libvips found nothing to trim on either axis; a border on one axis
	// only (for example letterbox bars) must still be removed.
	if width >= b.Dx() && height >= b.Dy() {
		return img, true
	}
	if left < 0 || top < 0 || left+width > b.Dx() || top+height > b.Dy() {
		return nil, false
	}
	return cropNRGBA(img, width, height, left, top), true
}

// nrgbaToVips copies an NRGBA buffer into a libvips image with an sRGB interpretation so the
// attention crop and trim background detection use the same colour model as the source.
func nrgbaToVips(img *stdimage.NRGBA) (*vips.Image, error) {
	b := img.Bounds()
	width, height := b.Dx(), b.Dy()
	pixels := img.Pix
	stride := img.Stride
	if stride != width*4 || len(pixels) < width*height*4 {
		compact := make([]byte, width*height*4)
		for y := range height {
			copy(compact[y*width*4:(y+1)*width*4], pixels[y*stride:y*stride+width*4])
		}
		pixels = compact
	}
	source, err := vips.NewImageFromMemory(pixels, width, height, 4)
	if err != nil {
		return nil, err
	}
	srgb, err := source.Copy(&vips.CopyOptions{Interpretation: vips.InterpretationSrgb})
	if err != nil {
		source.Close()
		return nil, err
	}
	source.Close()
	return srgb, nil
}

// vipsHardeningState reports the libvips operation-cache budget (sum of the entry, memory and file
// limits; 0 means disabled) and the worker concurrency, for tests.
func vipsHardeningState() (cacheBudget, concurrency int) {
	return int(C.iv_cache_max()), int(C.iv_concurrency())
}
