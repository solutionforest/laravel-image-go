package image

import (
	"bytes"
	"encoding/binary"
	"fmt"
	stdimage "image"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"

	"github.com/gen2brain/webp"
	"golang.org/x/image/bmp"

	// Register WebP decoder for image.Decode and image.DecodeConfig.
	_ "golang.org/x/image/webp"
)

// DecodedImage holds the decoded NRGBA raster buffer and detected format.
type DecodedImage struct {
	NRGBA  *stdimage.NRGBA
	Format Format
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
// custom backends (such as libvips via vipsgen) without changing application code.
type Driver interface {
	Dimensions(data []byte) (width, height int, format Format, err error)
	Decode(data []byte, maxPixels uint64) (*DecodedImage, error)
	Encode(img *stdimage.NRGBA, format Format, quality int) ([]byte, error)
}

// PureGoDriver is the default zero-CGO driver supporting JPEG, PNG, WebP (lossy & lossless),
// GIF, and BMP with pre-decode pixel-limit enforcement and EXIF auto-orientation.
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

	return &DecodedImage{NRGBA: nrgba, Format: format}, nil
}

// Encode encodes img to format using quality (1..100).
func (PureGoDriver) Encode(img *stdimage.NRGBA, format Format, quality int) ([]byte, error) {
	q := clampInt(quality, 1, 100)
	var buf bytes.Buffer

	switch format {
	case JPEG:
		if err := jpeg.Encode(&buf, flattenWhite(img), &jpeg.Options{Quality: q}); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case PNG:
		if err := png.Encode(&buf, img); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case WebP:
		opts := webp.Options{Quality: q, Lossless: q == 100}
		if err := webp.Encode(&buf, img, opts); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case GIF:
		if err := gif.Encode(&buf, img, nil); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case BMP:
		if err := bmp.Encode(&buf, img); err != nil {
			return nil, newEncodeError(err.Error())
		}
	case AVIF:
		return nil, newUnsupportedFormatError("avif encoding requires a custom driver (such as libvips or gen2brain/avif)")
	default:
		return nil, newUnsupportedFormatError(string(format))
	}

	return buf.Bytes(), nil
}

func toNRGBA(src stdimage.Image) *stdimage.NRGBA {
	if existing, ok := src.(*stdimage.NRGBA); ok && existing.Rect.Min == (stdimage.Point{}) {
		cp := stdimage.NewNRGBA(existing.Rect)
		copy(cp.Pix, existing.Pix)
		return cp
	}
	b := src.Bounds()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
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

func parseTIFFOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[0:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	if order.Uint16(tiff[2:4]) != 42 {
		return 1
	}
	ifdOffset := int(order.Uint32(tiff[4:8]))
	if ifdOffset < 8 || ifdOffset+2 > len(tiff) {
		return 1
	}
	entries := int(order.Uint16(tiff[ifdOffset : ifdOffset+2]))
	for i := range entries {
		off := ifdOffset + 2 + i*12
		if off+12 > len(tiff) {
			break
		}
		tag := order.Uint16(tiff[off : off+2])
		if tag == 0x0112 {
			return int(order.Uint16(tiff[off+8 : off+10]))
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

func newDecodeError(detail string) error {
	return &wrappedStatusError{base: ErrDecode, detail: "image: " + detail, status: http.StatusUnprocessableEntity}
}

func newUnsupportedFormatError(detail string) error {
	return &wrappedStatusError{base: ErrUnsupportedFormat, detail: "image: unsupported format: " + detail, status: http.StatusUnsupportedMediaType}
}

func newEncodeError(detail string) error {
	return &wrappedStatusError{base: ErrEncode, detail: "image: encode failed: " + detail, status: http.StatusInternalServerError}
}
