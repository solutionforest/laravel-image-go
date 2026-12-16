package image

import (
	"bytes"
	"encoding/binary"
	"fmt"
	stdimage "image"
	stdcolor "image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/gen2brain/avif"
	"github.com/gen2brain/webp"
	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"

	// Register WebP decoder for image.Decode and image.DecodeConfig.
	_ "golang.org/x/image/webp"
)

// encodeBufferPool recycles the scratch buffers used while encoding so repeated derivative
// requests do not re-grow a multi-hundred-KB buffer from scratch every time.
var encodeBufferPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// DecodedImage holds the decoded NRGBA raster buffer, detected format, and embedded ICC profile.
type DecodedImage struct {
	NRGBA      *stdimage.NRGBA
	Format     Format
	ICCProfile []byte
}

// Transformation is a custom pixel transformation hook (Laravel PHP Transformation parity).
type Transformation interface {
	Apply(img *stdimage.NRGBA) error
}

// TransformationFunc adapts a plain function into a Transformation.
type TransformationFunc func(img *stdimage.NRGBA) error

// Apply calls f(img).
func (f TransformationFunc) Apply(img *stdimage.NRGBA) error {
	return f(img)
}

// Driver abstracts decoding, header inspection, and encoding so applications can swap in
// custom backends (such as a custom libvips driver) without changing application code.
type Driver interface {
	Dimensions(data []byte) (width, height int, format Format, err error)
	Decode(data []byte, maxPixels uint64) (*DecodedImage, error)
	Encode(img *stdimage.NRGBA, format Format, quality int) ([]byte, error)
}

// HintedDecoder is an optional Driver capability. When a target width/height is known before
// decoding (the dynamic route's output box), a backend may shrink on load instead of decoding
// the full-resolution source and discarding most of it. Drivers that do not implement it are
// decoded at full resolution. The decoded image must fit inside the box (contain); a zero
// target dimension means "derive it from the source aspect".
type HintedDecoder interface {
	DecodeWithHint(data []byte, maxPixels uint64, targetWidth, targetHeight int) (*DecodedImage, error)
}

// CoverHintedDecoder is an optional Driver capability for fit=cover requests. Unlike
// HintedDecoder (which only shrinks to fit inside the box), the decoded result must contain at
// least enough pixels to fill the box, so a contain-sized image is never upscaled to cover it.
// The caller still applies its cover operation afterwards (a no-op when the backend already
// cropped to the box).
type CoverHintedDecoder interface {
	DecodeWithCoverHint(data []byte, maxPixels uint64, targetWidth, targetHeight int) (*DecodedImage, error)
}

// SmartCropper is an optional Driver capability for content-aware cover crops (pos=smart). A
// backend such as libvips can use its own attention crop; it returns done=false to fall back to
// the in-tree saliency focal point. The returned image must be exactly width x height.
type SmartCropper interface {
	SmartCrop(img *stdimage.NRGBA, width, height int) (*stdimage.NRGBA, bool)
}

// FaceDetector is an optional Driver capability for face-aware focal points (pos=face). It
// returns normalized (fx, fy) coordinates and ok=false to fall back to the shared heuristic.
type FaceDetector interface {
	FaceFocal(img *stdimage.NRGBA) (fx, fy float64, ok bool)
}

// BorderTrimmer is an optional Driver capability for auto-trim (trim=...). A backend such as
// libvips can use its own trim; it returns done=false to fall back to the in-tree edge scanner.
// tolerance is the URL tolerance (1..100). A fully uniform image must be returned unchanged.
type BorderTrimmer interface {
	TrimBorder(img *stdimage.NRGBA, tolerance int) (*stdimage.NRGBA, bool)
}

// ProgressiveEncoder is an optional Driver capability for progressive JPEG / interlaced PNG
// output. Drivers that do not implement it report an unsupported-format error instead of silently
// producing baseline output.
type ProgressiveEncoder interface {
	EncodeProgressive(img *stdimage.NRGBA, format Format, quality int) ([]byte, error)
}

// decodeWithDriver decodes through the best matching hint capability when the driver supports it
// and a target hint is present; otherwise it falls back to the plain Decode.
func decodeWithDriver(driver Driver, data []byte, maxPixels uint64, targetWidth, targetHeight int, cover bool) (*DecodedImage, error) {
	if targetWidth > 0 || targetHeight > 0 {
		if cover {
			if hinted, ok := driver.(CoverHintedDecoder); ok {
				return hinted.DecodeWithCoverHint(data, maxPixels, targetWidth, targetHeight)
			}
		}
		if hinted, ok := driver.(HintedDecoder); ok {
			return hinted.DecodeWithHint(data, maxPixels, targetWidth, targetHeight)
		}
	}
	return driver.Decode(data, maxPixels)
}

// PureGoDriver is the default zero-CGO driver supporting JPEG, PNG, WebP (lossy & lossless),
// AVIF, GIF, and BMP with pre-decode pixel-limit enforcement and EXIF auto-orientation.
type PureGoDriver struct{}

// Dimensions reads image dimensions and format from headers without full pixel decoding.
func (PureGoDriver) Dimensions(data []byte) (width, height int, format Format, err error) {
	cfg, name, decErr := stdimage.DecodeConfig(bytes.NewReader(data))
	if decErr != nil {
		return 0, 0, "", newDecodeError(fmt.Sprintf("could not read image header: %v", decErr))
	}
	format, parseErr := ParseFormat(name)
	if parseErr != nil {
		return 0, 0, "", newUnsupportedFormatError(name)
	}
	return cfg.Width, cfg.Height, format, nil
}

// Decode decodes data into an EXIF-oriented *image.NRGBA, checking maxPixels before allocation.
func (d PureGoDriver) Decode(data []byte, maxPixels uint64) (*DecodedImage, error) {
	w, h, format, err := d.Dimensions(data)
	if err != nil {
		return nil, err
	}
	if maxPixels > 0 && uint64(w)*uint64(h) > maxPixels {
		return nil, newTooLargeError(w, h, maxPixels)
	}

	src, _, err := stdimage.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, newDecodeError(fmt.Sprintf("could not decode image: %v", err))
	}
	nrgba := toNRGBA(src)

	if format == JPEG {
		if orient := readJPEGExifOrientation(data); orient > 1 {
			nrgba = applyExifOrientation(nrgba, orient)
		}
	}

	return &DecodedImage{NRGBA: nrgba, Format: format, ICCProfile: rgbOnlyICC(readICCProfile(data, format))}, nil
}

// Encode encodes img to format using quality (1..100).
func (PureGoDriver) Encode(img *stdimage.NRGBA, format Format, quality int) ([]byte, error) {
	q := clampInt(quality, 1, 100)
	buf, ok := encodeBufferPool.Get().(*bytes.Buffer)
	if !ok {
		buf = new(bytes.Buffer)
	}
	buf.Reset()
	defer encodeBufferPool.Put(buf)

	switch format {
	case JPEG:
		// Opaque images need no white flattening; encode the NRGBA directly to avoid a
		// full-size copy. JPEG ignores alpha, so this is only safe when fully opaque.
		var target stdimage.Image = img
		if !isOpaqueNRGBA(img) {
			target = flattenWhite(img)
		}
		if err := jpeg.Encode(buf, target, &jpeg.Options{Quality: q}); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case PNG:
		if err := png.Encode(buf, img); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case WebP:
		opts := webp.Options{Quality: q, Lossless: q == 100}
		if err := webp.Encode(buf, img, opts); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case GIF:
		if err := gif.Encode(buf, img, nil); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case BMP:
		if err := bmp.Encode(buf, img); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case TIFF:
		if err := tiff.Encode(buf, img, &tiff.Options{Compression: tiff.Deflate, Predictor: true}); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case AVIF:
		// `IMAGE_AVIF_SPEED` (0 = slowest/best .. 10 = fastest) trades encode time for
		// compression, matching the Rust sibling. Default 8 keeps on-the-fly AVIF responsive.
		// Pass QualityAlpha explicitly so gen2brain/avif does not fall back to DefaultQuality (60).
		opts := avif.Options{Quality: q, QualityAlpha: q, Speed: avifSpeed()}
		if err := avif.Encode(buf, img, opts); err != nil {
			return nil, newEncodeError(err.Error())
		}
	default:
		return nil, newUnsupportedFormatError(string(format))
	}

	// Copy out of the pooled buffer: the returned slice outlives this call, but the buffer
	// itself is recycled by the next encoder.
	return bytes.Clone(buf.Bytes()), nil
}

// avifSpeed reads IMAGE_AVIF_SPEED (0..=10), defaulting to 8.
func avifSpeed() int {
	raw := strings.TrimSpace(os.Getenv("IMAGE_AVIF_SPEED"))
	if raw == "" {
		return 8
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 0 {
		return 8
	}
	return min(v, 10)
}

// isOpaqueNRGBA reports whether every pixel has full alpha.
func isOpaqueNRGBA(img *stdimage.NRGBA) bool {
	pix := img.Pix
	for i := 3; i < len(pix); i += 4 {
		if pix[i] != 0xFF {
			return false
		}
	}
	return true
}

// toNRGBA converts any decoded Go image into a fresh *image.NRGBA. It specialises the common
// JPEG (YCbCr), greyscale, and RGBA cases so conversion is row-parallel instead of the
// single-threaded generic draw.Draw path, and avoids an extra copy for NRGBA sources.
func toNRGBA(src stdimage.Image) *stdimage.NRGBA {
	switch s := src.(type) {
	case *stdimage.NRGBA:
		b := s.Bounds()
		dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, b.Dx(), b.Dy()))
		for y := range b.Dy() {
			srcOff := (y+b.Min.Y)*s.Stride + b.Min.X*4
			copy(dst.Pix[y*dst.Stride:y*dst.Stride+b.Dx()*4], s.Pix[srcOff:srcOff+b.Dx()*4])
		}
		return dst
	case *stdimage.YCbCr:
		return ycbcrToNRGBA(s)
	case *stdimage.Gray:
		return grayToNRGBA(s)
	case *stdimage.RGBA:
		return rgbaToNRGBA(s)
	default:
		b := src.Bounds()
		dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
		return dst
	}
}

// parallelRows splits [0, h) into GOMAXPROCS chunks and runs fn concurrently. It is defined
// alongside the filter helpers (filters.go) and reused here for pixel conversion.

func ycbcrToNRGBA(src *stdimage.YCbCr) *stdimage.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	minX, minY := b.Min.X, b.Min.Y
	parallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			sy := minY + y
			rowOff := y * dst.Stride
			for x := range w {
				sx := minX + x
				yo := src.YOffset(sx, sy)
				co := src.COffset(sx, sy)
				r, g, bl := stdcolor.YCbCrToRGB(src.Y[yo], src.Cb[co], src.Cr[co])
				o := rowOff + x*4
				dst.Pix[o] = r
				dst.Pix[o+1] = g
				dst.Pix[o+2] = bl
				dst.Pix[o+3] = 0xFF
			}
		}
	})
	return dst
}

func grayToNRGBA(src *stdimage.Gray) *stdimage.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	minX, minY := b.Min.X, b.Min.Y
	parallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			srcOff := (y+minY-src.Rect.Min.Y)*src.Stride + (minX - src.Rect.Min.X)
			rowOff := y * dst.Stride
			for x := range w {
				v := src.Pix[srcOff+x]
				o := rowOff + x*4
				dst.Pix[o] = v
				dst.Pix[o+1] = v
				dst.Pix[o+2] = v
				dst.Pix[o+3] = 0xFF
			}
		}
	})
	return dst
}

func rgbaToNRGBA(src *stdimage.RGBA) *stdimage.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	minX, minY := b.Min.X, b.Min.Y
	parallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			srcOff := (y+minY-src.Rect.Min.Y)*src.Stride + (minX-src.Rect.Min.X)*4
			rowOff := y * dst.Stride
			for x := range w {
				so := srcOff + x*4
				a := src.Pix[so+3]
				o := rowOff + x*4
				switch a {
				case 0xFF:
					dst.Pix[o] = src.Pix[so]
					dst.Pix[o+1] = src.Pix[so+1]
					dst.Pix[o+2] = src.Pix[so+2]
				case 0x00:
					dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2] = 0, 0, 0
				default:
					// RGBA is alpha-premultiplied; NRGBA is not.
					dst.Pix[o] = unpremultiply(src.Pix[so], a)
					dst.Pix[o+1] = unpremultiply(src.Pix[so+1], a)
					dst.Pix[o+2] = unpremultiply(src.Pix[so+2], a)
				}
				dst.Pix[o+3] = a
			}
		}
	})
	return dst
}

func unpremultiply(c, a uint8) uint8 {
	v := (uint32(c)*0xFF + uint32(a)/2) / uint32(a)
	if v > 0xFF {
		return 0xFF
	}
	return uint8(v)
}

func flattenWhite(img *stdimage.NRGBA) *stdimage.RGBA {
	b := img.Bounds()
	dst := stdimage.NewRGBA(stdimage.Rect(0, 0, b.Dx(), b.Dy()))
	for i := 0; i < len(dst.Pix); i += 4 {
		dst.Pix[i] = 255
		dst.Pix[i+1] = 255
		dst.Pix[i+2] = 255
		dst.Pix[i+3] = 255
	}
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Over)
	return dst
}

// readJPEGExifOrientation extracts EXIF Orientation tag (0x0112) from a JPEG APP1 segment.
func readJPEGExifOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	pos := 2
	for pos+4 <= len(data) {
		if data[pos] != 0xFF {
			return 1
		}
		marker := data[pos+1]
		if marker == 0xDA || marker == 0xD9 {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(data[pos+2 : pos+4]))
		if segLen < 2 || pos+2+segLen > len(data) {
			return 1
		}
		if marker == 0xE1 && segLen >= 16 {
			seg := data[pos+4 : pos+2+segLen]
			if bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
				return parseTIFFOrientation(seg[6:])
			}
		}
		pos += 2 + segLen
	}
	return 1
}

func parseTIFFOrientation(data []byte) int {
	if len(data) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(data[0:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	if order.Uint16(data[2:4]) != 42 {
		return 1
	}
	ifdOffset := int(order.Uint32(data[4:8]))
	if ifdOffset < 8 || ifdOffset+2 > len(data) {
		return 1
	}
	entries := int(order.Uint16(data[ifdOffset : ifdOffset+2]))
	for i := range entries {
		off := ifdOffset + 2 + i*12
		if off+12 > len(data) {
			break
		}
		tag := order.Uint16(data[off : off+2])
		if tag == 0x0112 {
			return int(order.Uint16(data[off+8 : off+10]))
		}
	}
	return 1
}

func applyExifOrientation(img *stdimage.NRGBA, orient int) *stdimage.NRGBA {
	switch orient {
	case 2:
		return flipHorizontalNRGBA(img)
	case 3:
		return rotate180NRGBA(img)
	case 4:
		return flipVerticalNRGBA(img)
	case 5:
		return flipHorizontalNRGBA(rotate90NRGBA(img))
	case 6:
		return rotate90NRGBA(img)
	case 7:
		return flipHorizontalNRGBA(rotate270NRGBA(img))
	case 8:
		return rotate270NRGBA(img)
	default:
		return img
	}
}

// statusError carries an HTTP status code recognized by Laravel Go's web.Fail.
type statusError struct {
	msg    string
	status int
}

func (e *statusError) Error() string   { return e.msg }
func (e *statusError) StatusCode() int { return e.status }

var (
	// ErrInvalidParameter indicates an unknown, duplicate, or out-of-range parameter (HTTP 400).
	ErrInvalidParameter error = &statusError{msg: "image: invalid parameter", status: http.StatusBadRequest}
	// ErrInvalidSignature indicates a missing or invalid signed URL signature (HTTP 403).
	ErrInvalidSignature error = &statusError{msg: "image: invalid or missing URL signature", status: http.StatusForbidden}
	// ErrExpired indicates a signed URL whose `exp` unix timestamp has passed (HTTP 403).
	ErrExpired error = &statusError{msg: "image: URL has expired", status: http.StatusForbidden}
	// ErrNotFound indicates a missing source image (HTTP 404).
	ErrNotFound error = &statusError{msg: "image: source image not found", status: http.StatusNotFound}
	// ErrTooLarge indicates dimensions or source size exceed configured limits (HTTP 422).
	ErrTooLarge error = &statusError{msg: "image: dimensions or size exceed limit", status: http.StatusUnprocessableEntity}
	// ErrDecode indicates corrupted or undecodable image bytes (HTTP 422).
	ErrDecode error = &statusError{msg: "image: failed to decode image", status: http.StatusUnprocessableEntity}
	// ErrUnsupportedFormat indicates an unsupported image format (HTTP 415).
	ErrUnsupportedFormat error = &statusError{msg: "image: unsupported image format", status: http.StatusUnsupportedMediaType}
	// ErrEncode indicates an encoding error (HTTP 500).
	ErrEncode error = &statusError{msg: "image: failed to encode image", status: http.StatusInternalServerError}
)

type wrappedStatusError struct {
	base   error
	detail string
	status int
}

func (e *wrappedStatusError) Error() string   { return e.detail }
func (e *wrappedStatusError) Unwrap() error   { return e.base }
func (e *wrappedStatusError) StatusCode() int { return e.status }

func newInvalidParamError(detail string) error {
	return &wrappedStatusError{base: ErrInvalidParameter, detail: "image: " + detail, status: http.StatusBadRequest}
}

func newTooLargeError(w, h int, maxPixels uint64) error {
	return &wrappedStatusError{
		base:   ErrTooLarge,
		detail: fmt.Sprintf("image: dimensions %dx%d exceed limit of %d pixels", w, h, maxPixels),
		status: http.StatusUnprocessableEntity,
	}
}

func newTooManyFramesError(frames, maxFrames int) error {
	return &wrappedStatusError{
		base:   ErrTooLarge,
		detail: fmt.Sprintf("image: animated image has %d frames, exceeding IMAGE_MAX_FRAMES (%d)", frames, maxFrames),
		status: http.StatusUnprocessableEntity,
	}
}

func newDecodeError(detail string) error {
	return &wrappedStatusError{base: ErrDecode, detail: "image: " + detail, status: http.StatusUnprocessableEntity}
}

func newUnsupportedFormatError(detail string) error {
	return &wrappedStatusError{base: ErrUnsupportedFormat, detail: "image: unsupported format: " + detail, status: http.StatusUnsupportedMediaType}
}

func newEncodeError(detail string) error {
	return &wrappedStatusError{base: ErrEncode, detail: "image: encode failed: " + detail, status: http.StatusInternalServerError}
}
