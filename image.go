package image

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	stdimage "image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/image/draw"

	"go.laravel.com/storage"
	"go.laravel.com/web"
	"go.n16f.net/thumbhash"
)

const (
	// DefaultMaxPixels is the default pixel-count guardrail (40 megapixels).
	DefaultMaxPixels uint64 = 40_000_000
	// DefaultQuality is the default lossy output quality (1..100).
	DefaultQuality = 80
)

// Position specifies an anchor or normalized focal point for Cover, Contain, and Place.
type Position struct {
	name   string
	focalX int16 // 0..100
	focalY int16 // 0..100
	custom bool
}

// Named anchor positions for Cover, Contain, and Place.
var (
	// Center anchors at (50%, 50%).
	Center = Position{name: "center", focalX: 50, focalY: 50}
	// Top anchors at (50%, 0%).
	Top = Position{name: "top", focalX: 50, focalY: 0}
	// Bottom anchors at (50%, 100%).
	Bottom = Position{name: "bottom", focalX: 50, focalY: 100}
	// Left anchors at (0%, 50%).
	Left = Position{name: "left", focalX: 0, focalY: 50}
	// Right anchors at (100%, 50%).
	Right = Position{name: "right", focalX: 100, focalY: 50}
	// TopLeft anchors at (0%, 0%).
	TopLeft = Position{name: "top-left", focalX: 0, focalY: 0}
	// TopRight anchors at (100%, 0%).
	TopRight = Position{name: "top-right", focalX: 100, focalY: 0}
	// BottomLeft anchors at (0%, 100%).
	BottomLeft = Position{name: "bottom-left", focalX: 0, focalY: 100}
	// BottomRight anchors at (100%, 100%).
	BottomRight = Position{name: "bottom-right", focalX: 100, focalY: 100}
	// Smart selects a content-aware saliency focal point at crop time (pos=smart).
	Smart = Position{name: "smart"}
	// Face selects a face-aware focal point at crop time (pos=face).
	Face = Position{name: "face", focalX: 50, focalY: 50}
)

// Focal creates a focal position from normalized coordinates in 0.0..1.0.
func Focal(x, y float64) Position {
	fx := clampInt(int(math.Round(x*100.0)), 0, 100)
	fy := clampInt(int(math.Round(y*100.0)), 0, 100)
	return Position{focalX: int16(fx), focalY: int16(fy), custom: true}
}

// Ratios returns normalized (fx, fy) in 0.0..1.0.
func (p Position) Ratios() (fx, fy float64) {
	if p.name == "smart" || p.name == "face" {
		return 0.5, 0.5
	}
	if !p.custom && p.name == "" {
		return 0.5, 0.5
	}
	return float64(p.focalX) / 100.0, float64(p.focalY) / 100.0
}

// IsCenter reports whether p is the default center anchor.
func (p Position) IsCenter() bool {
	return !p.custom && (p.name == "" || p.name == "center")
}

// String returns the canonical query parameter value.
func (p Position) String() string {
	if p.custom {
		return fmt.Sprintf("%.2f,%.2f", float64(p.focalX)/100.0, float64(p.focalY)/100.0)
	}
	if p.name == "" {
		return "center"
	}
	return p.name
}

// ParsePosition parses an anchor name or "fx,fy" focal coordinates.
func ParsePosition(s string) (Position, error) {
	trimmed := strings.TrimSpace(s)
	switch strings.ToLower(trimmed) {
	case "center":
		return Center, nil
	case "top":
		return Top, nil
	case "bottom":
		return Bottom, nil
	case "left":
		return Left, nil
	case "right":
		return Right, nil
	case "top-left":
		return TopLeft, nil
	case "top-right":
		return TopRight, nil
	case "bottom-left":
		return BottomLeft, nil
	case "bottom-right":
		return BottomRight, nil
	case "smart":
		return Smart, nil
	case "face":
		return Face, nil
	}
	xs, ys, ok := strings.Cut(trimmed, ",")
	if !ok {
		return Position{}, newInvalidParamError(fmt.Sprintf("invalid position %q", s))
	}
	fx, err := strconv.ParseFloat(strings.TrimSpace(xs), 64)
	if err != nil || fx < 0 || fx > 1 || math.IsNaN(fx) {
		return Position{}, newInvalidParamError(fmt.Sprintf("invalid focal x in %q", s))
	}
	fy, err := strconv.ParseFloat(strings.TrimSpace(ys), 64)
	if err != nil || fy < 0 || fy > 1 || math.IsNaN(fy) {
		return Position{}, newInvalidParamError(fmt.Sprintf("invalid focal y in %q", s))
	}
	return Focal(fx, fy), nil
}

// Flip represents mirroring direction(s).
type Flip string

// Supported mirror directions.
const (
	// FlipHorizontal mirrors left-to-right.
	FlipHorizontal Flip = "h"
	// FlipVertical mirrors top-to-bottom.
	FlipVertical Flip = "v"
	// FlipBoth mirrors both horizontally and vertically.
	FlipBoth Flip = "hv"
)

// ParseFlip parses h, v, or hv.
func ParseFlip(s string) (Flip, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "h", "horizontal":
		return FlipHorizontal, nil
	case "v", "vertical":
		return FlipVertical, nil
	case "hv", "vh", "both":
		return FlipBoth, nil
	default:
		return "", newInvalidParamError(fmt.Sprintf("flip must be h, v, or hv, not %q", s))
	}
}

// CropRect specifies an explicit pixel crop rectangle (w,h,x,y).
type CropRect struct {
	Width, Height, X, Y int
}

// String returns the canonical "w,h,x,y" form.
func (c CropRect) String() string {
	return fmt.Sprintf("%d,%d,%d,%d", c.Width, c.Height, c.X, c.Y)
}

// ParseCropRect parses "w,h,x,y".
func ParseCropRect(s string) (CropRect, error) {
	parts := strings.Split(s, ",")
	if len(parts) != 4 {
		return CropRect{}, newInvalidParamError(fmt.Sprintf("crop must be w,h,x,y, not %q", s))
	}
	vals := make([]int, 4)
	for i, p := range parts {
		v, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || v < 0 {
			return CropRect{}, newInvalidParamError(fmt.Sprintf("invalid crop integer %q in %q", p, s))
		}
		vals[i] = v
	}
	if vals[0] <= 0 || vals[1] <= 0 {
		return CropRect{}, newInvalidParamError("crop width and height must be greater than 0")
	}
	return CropRect{Width: vals[0], Height: vals[1], X: vals[2], Y: vals[3]}, nil
}

// Image is a fluent, chainable raster image with Laravel PHP 13 parity and rich filters.
// Any error encountered during chaining is retained and returned by Encode, Bytes, Save,
// Store*, or Response.
type Image struct {
	nrgba      *stdimage.NRGBA
	format     Format
	quality    int
	qualitySet bool // Quality/Optimize called; PNG stays lossless until then
	driver     Driver
	iccProfile []byte
	stripICC   bool
	err        error
}

// NewCanvas creates a blank transparent RGBA image (defaults to PNG encoding).
func NewCanvas(width, height int) *Image {
	return NewCanvasWithColor(width, height, Transparent)
}

// NewCanvasWithColor creates a solid-color RGBA image.
func NewCanvasWithColor(width, height int, c Color) *Image {
	w := max(1, width)
	h := max(1, height)
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	fillNRGBA(img, c)
	return &Image{
		nrgba:   img,
		format:  PNG,
		quality: DefaultQuality,
		driver:  PureGoDriver{},
	}
}

// FromNRGBA wraps an existing *image.NRGBA (copied for safety).
func FromNRGBA(src *stdimage.NRGBA, format Format) *Image {
	return &Image{
		nrgba:   toNRGBA(src),
		format:  format,
		quality: DefaultQuality,
		driver:  PureGoDriver{},
	}
}

// FromBytes decodes image bytes using DefaultMaxPixels.
func FromBytes(data []byte) (*Image, error) {
	return FromBytesWithLimit(data, DefaultMaxPixels)
}

// FromBytesWithLimit decodes image bytes enforcing maxPixels before full pixel decoding.
func FromBytesWithLimit(data []byte, maxPixels uint64) (*Image, error) {
	return FromBytesWithDriver(data, maxPixels, PureGoDriver{})
}

// FromBytesWithDriver decodes image bytes using a custom Driver.
func FromBytesWithDriver(data []byte, maxPixels uint64, driver Driver) (*Image, error) {
	return FromBytesWithHintAndDriver(data, maxPixels, driver, 0, 0)
}

// FromBytesWithHintAndDriver decodes image bytes using a custom Driver, passing an optional
// target-size hint so a HintedDecoder can shrink on load. A zero hint dimension means the
// source aspect is used.
func FromBytesWithHintAndDriver(data []byte, maxPixels uint64, driver Driver, targetWidth, targetHeight int) (*Image, error) {
	return fromBytesWithHint(data, maxPixels, driver, targetWidth, targetHeight, false)
}

// FromBytesWithCoverHintAndDriver is like FromBytesWithHintAndDriver for fit=cover: the decoded
// image has at least enough pixels to fill the target box, so a later cover never upscales.
func FromBytesWithCoverHintAndDriver(data []byte, maxPixels uint64, driver Driver, targetWidth, targetHeight int) (*Image, error) {
	return fromBytesWithHint(data, maxPixels, driver, targetWidth, targetHeight, true)
}

func fromBytesWithHint(data []byte, maxPixels uint64, driver Driver, targetWidth, targetHeight int, cover bool) (*Image, error) {
	decoded, err := decodeWithDriver(driver, data, maxPixels, targetWidth, targetHeight, cover)
	if err != nil {
		return nil, err
	}
	return &Image{
		nrgba:      decoded.NRGBA,
		format:     decoded.Format,
		quality:    DefaultQuality,
		driver:     driver,
		iccProfile: decoded.ICCProfile,
	}, nil
}

// FromBase64 decodes a raw Base64 string or a data:image/...;base64,... URI.
func FromBase64(encoded string) (*Image, error) {
	trimmed := strings.TrimSpace(encoded)
	if _, payload, found := strings.Cut(trimmed, ";base64,"); found {
		trimmed = strings.TrimSpace(payload)
	}
	data, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(trimmed, "="))
		if err != nil {
			return nil, newDecodeError(fmt.Sprintf("invalid base64: %v", err))
		}
	}
	return FromBytes(data)
}

// FromPath reads and decodes a local file.
func FromPath(filePath string) (*Image, error) {
	data, err := os.ReadFile(filepath.Clean(filePath))
	if err != nil {
		return nil, fmt.Errorf("image: opening %s: %w", filePath, err)
	}
	return FromBytes(data)
}

// FromReader reads all bytes from r and decodes an image.
func FromReader(r io.Reader) (*Image, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("image: reading: %w", err)
	}
	return FromBytes(data)
}

// FromUpload decodes an uploaded file from a Laravel Go request.
func FromUpload(upload *web.Upload) (img *Image, err error) {
	if upload == nil {
		return nil, errors.New("image: upload is nil")
	}
	f, openErr := upload.Open()
	if openErr != nil {
		return nil, fmt.Errorf("image: opening upload %s: %w", upload.Name, openErr)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("image: closing upload %s: %w", upload.Name, closeErr)
		}
	}()
	// Cap the read at the same 64 MiB source limit as FromStorage and the signed route.
	data, readErr := io.ReadAll(io.LimitReader(f, maxSourceBytes+1))
	if readErr != nil {
		return nil, fmt.Errorf("image: reading upload %s: %w", upload.Name, readErr)
	}
	if int64(len(data)) > maxSourceBytes {
		return nil, &wrappedStatusError{
			base:   ErrTooLarge,
			detail: fmt.Sprintf("image: upload %s exceeds %d bytes", upload.Name, maxSourceBytes),
			status: http.StatusUnprocessableEntity,
		}
	}
	return FromBytes(data)
}

// FromStorage loads and decodes an image from a Laravel Go storage disk.
func FromStorage(ctx context.Context, disk *storage.Disk, filePath string) (*Image, error) {
	data, err := disk.GetWithLimit(ctx, filePath, maxSourceBytes)
	if err != nil {
		return nil, fmt.Errorf("image: loading %s: %w", filePath, err)
	}
	return FromBytes(data)
}

// Clone returns an independent deep copy of img.
func (img *Image) Clone() *Image {
	if img == nil {
		return nil
	}
	cp := *img
	if img.nrgba != nil {
		cp.nrgba = toNRGBA(img.nrgba)
	}
	return &cp
}

// WithDriver swaps the encoding driver on this image (Laravel ->using('vips') parity).
func (img *Image) WithDriver(driver Driver) *Image {
	if driver != nil {
		img.driver = driver
	}
	return img
}

// Err returns the first error recorded in the chain, if any.
func (img *Image) Err() error { return img.err }

// Width returns the image width in pixels.
func (img *Image) Width() int {
	if img.nrgba == nil {
		return 0
	}
	return img.nrgba.Bounds().Dx()
}

// Height returns the image height in pixels.
func (img *Image) Height() int {
	if img.nrgba == nil {
		return 0
	}
	return img.nrgba.Bounds().Dy()
}

// Dimensions returns (width, height) in pixels.
func (img *Image) Dimensions() (width, height int) { return img.Width(), img.Height() }

// Format returns the target output format.
func (img *Image) Format() Format { return img.format }

// MimeType returns the target output MIME type.
func (img *Image) MimeType() string { return img.format.MimeType() }

// Extension returns the target output file extension without leading dot.
func (img *Image) Extension() string { return img.format.Extension() }

// DominantColor computes the alpha-weighted average color of the image.
func (img *Image) DominantColor() Color {
	if img.nrgba == nil {
		return Black
	}
	return dominantColorNRGBA(img.nrgba)
}

// NRGBA returns the underlying pixel buffer.
func (img *Image) NRGBA() *stdimage.NRGBA { return img.nrgba }

// ICCProfile returns the source ICC colour profile, if any.
func (img *Image) ICCProfile() []byte { return img.iccProfile }

// WithICCProfile replaces the ICC profile carried by the image.
func (img *Image) WithICCProfile(icc []byte) *Image {
	img.iccProfile = icc
	return img
}

// StripICC drops the ICC colour profile from output (equivalent to `icc=strip`).
func (img *Image) StripICC() *Image {
	img.stripICC = true
	return img
}

// -----------------------------------------------------------------------------
// Geometry operations
// -----------------------------------------------------------------------------

// Resize resizes the image to exact dimensions using Catmull-Rom resampling.
func (img *Image) Resize(width, height int) *Image {
	if img.err != nil {
		return img
	}
	w, h := max(1, width), max(1, height)
	if w == img.Width() && h == img.Height() {
		return img
	}
	img.nrgba = resizeNRGBA(img.nrgba, w, h)
	return img
}

// Scale proportionally scales to fit inside width/height (0 means unconstrained; may upscale).
func (img *Image) Scale(width, height int) *Image {
	if img.err != nil {
		return img
	}
	tw, th := scaledSize(img.Width(), img.Height(), width, height, true)
	return img.Resize(tw, th)
}

// ScaleDown proportionally scales down to fit inside width/height (never upscales).
func (img *Image) ScaleDown(width, height int) *Image {
	if img.err != nil {
		return img
	}
	tw, th := scaledSize(img.Width(), img.Height(), width, height, false)
	return img.Resize(tw, th)
}

// Cover resizes and center-crops to fill width x height completely.
func (img *Image) Cover(width, height int) *Image {
	return img.CoverAt(width, height, Center)
}

// CoverAt resizes and crops around pos to fill width x height completely.
func (img *Image) CoverAt(width, height int, pos Position) *Image {
	if img.err != nil {
		return img
	}
	dstW, dstH := max(1, width), max(1, height)
	srcW, srcH := img.Width(), img.Height()

	scale := math.Max(float64(dstW)/float64(srcW), float64(dstH)/float64(srcH))
	scaledW := max(dstW, int(math.Round(float64(srcW)*scale)))
	scaledH := max(dstH, int(math.Round(float64(srcH)*scale)))

	resized := img.nrgba
	if scaledW != srcW || scaledH != srcH {
		resized = resizeNRGBA(img.nrgba, scaledW, scaledH)
	}
	fx, fy := pos.Ratios()
	switch pos.name {
	case "smart":
		// Drivers with a native smart-crop (libvips attention) use it; otherwise fall back to the
		// shared in-tree saliency focal point.
		if cropper, ok := img.driver.(SmartCropper); ok {
			if cropped, done := cropper.SmartCrop(resized, dstW, dstH); done {
				img.nrgba = cropped
				return img
			}
		}
		fx, fy = smartFocal(resized)
	case "face":
		if detector, ok := img.driver.(FaceDetector); ok {
			if faceX, faceY, found := detector.FaceFocal(resized); found {
				fx, fy = faceX, faceY
			} else if faceX, faceY, found := faceFocal(resized); found {
				fx, fy = faceX, faceY
			} else {
				fx, fy = smartFocal(resized)
			}
		} else if faceX, faceY, found := faceFocal(resized); found {
			fx, fy = faceX, faceY
		} else {
			fx, fy = smartFocal(resized)
		}
	}
	x := clampInt(int(math.Round(float64(scaledW-dstW)*fx)), 0, scaledW-dstW)
	y := clampInt(int(math.Round(float64(scaledH-dstH)*fy)), 0, scaledH-dstH)
	img.nrgba = cropNRGBA(resized, dstW, dstH, x, y)
	return img
}

// Contain resizes proportionally inside width x height, padding empty space with bg.
func (img *Image) Contain(width, height int, bg Background) *Image {
	return img.ContainAt(width, height, Center, bg)
}

// ContainAt resizes proportionally inside width x height, anchored at pos with bg fill.
func (img *Image) ContainAt(width, height int, pos Position, bg Background) *Image {
	if img.err != nil {
		return img
	}
	dstW, dstH := max(1, width), max(1, height)
	fill := bg.Resolve(img.nrgba)
	fitW, fitH := scaledSize(img.Width(), img.Height(), dstW, dstH, true)

	resized := img.nrgba
	if fitW != img.Width() || fitH != img.Height() {
		resized = resizeNRGBA(img.nrgba, fitW, fitH)
	}
	canvas := stdimage.NewNRGBA(stdimage.Rect(0, 0, dstW, dstH))
	fillNRGBA(canvas, fill)

	fx, fy := pos.Ratios()
	ox := clampInt(int(math.Round(float64(dstW-fitW)*fx)), 0, dstW-fitW)
	oy := clampInt(int(math.Round(float64(dstH-fitH)*fy)), 0, dstH-fitH)
	blitAlpha(canvas, resized, ox, oy, 100)
	img.nrgba = canvas
	return img
}

// Crop extracts a width x height rectangle starting at (x, y), clamped to bounds.
func (img *Image) Crop(width, height, x, y int) *Image {
	if img.err != nil {
		return img
	}
	srcW, srcH := img.Width(), img.Height()
	cx := clampInt(x, 0, max(0, srcW-1))
	cy := clampInt(y, 0, max(0, srcH-1))
	cw := clampInt(width, 1, srcW-cx)
	ch := clampInt(height, 1, srcH-cy)
	img.nrgba = cropNRGBA(img.nrgba, cw, ch, cx, cy)
	return img
}

// Trim removes a uniform border (solid colour or transparency) around the edges. tolerance is
// 1..100 and scales the per-channel difference allowed between a border pixel and the edge colour.
// A fully uniform image is left unchanged.
func (img *Image) Trim(tolerance int) *Image {
	if img.err != nil {
		return img
	}
	// Drivers with a native trim (libvips find_trim) handle it themselves; the pure driver keeps
	// the shared in-tree edge scanner.
	if trimmer, ok := img.driver.(BorderTrimmer); ok {
		if trimmed, done := trimmer.TrimBorder(img.nrgba, tolerance); done {
			img.nrgba = trimmed
			return img
		}
	}
	img.nrgba = trimNRGBA(img.nrgba, tolerance)
	return img
}

// -----------------------------------------------------------------------------
// Orientation, rotation, flip, adjustments & filters
// -----------------------------------------------------------------------------

// Orient ensures EXIF orientation is applied (applied automatically on Decode).
func (img *Image) Orient() *Image { return img }

// Rotate rotates clockwise by degrees, filling newly exposed corners with bg.
func (img *Image) Rotate(degrees int, bg Background) *Image {
	if img.err != nil {
		return img
	}
	deg := ((degrees % 360) + 360) % 360
	switch deg {
	case 0:
		return img
	case 90:
		img.nrgba = rotate90NRGBA(img.nrgba)
	case 180:
		img.nrgba = rotate180NRGBA(img.nrgba)
	case 270:
		img.nrgba = rotate270NRGBA(img.nrgba)
	default:
		img.nrgba = rotateArbitraryNRGBA(img.nrgba, float64(deg), bg.Resolve(img.nrgba))
	}
	return img
}

// FlipHorizontal mirrors left-to-right.
func (img *Image) FlipHorizontal() *Image {
	if img.err != nil {
		return img
	}
	img.nrgba = flipHorizontalNRGBA(img.nrgba)
	return img
}

// FlipVertical mirrors top-to-bottom.
func (img *Image) FlipVertical() *Image {
	if img.err != nil {
		return img
	}
	img.nrgba = flipVerticalNRGBA(img.nrgba)
	return img
}

// Flip mirrors according to direction.
func (img *Image) Flip(dir Flip) *Image {
	switch dir {
	case FlipHorizontal:
		return img.FlipHorizontal()
	case FlipVertical:
		return img.FlipVertical()
	case FlipBoth:
		return img.FlipHorizontal().FlipVertical()
	default:
		return img
	}
}

// Pad expands the canvas around the image with a solid color fill (pad/border).
func (img *Image) Pad(top, right, bottom, left int, c Color) *Image {
	if img.err != nil || img.nrgba == nil {
		return img
	}
	if top < 0 || right < 0 || bottom < 0 || left < 0 {
		return img
	}
	if top == 0 && right == 0 && bottom == 0 && left == 0 {
		return img
	}
	w, h := img.Width(), img.Height()
	newW, newH := left+w+right, top+h+bottom
	canvas := stdimage.NewNRGBA(stdimage.Rect(0, 0, newW, newH))
	fillNRGBA(canvas, c)
	for y := range h {
		srcOff := y * img.nrgba.Stride
		dstOff := (y+top)*canvas.Stride + left*4
		copy(canvas.Pix[dstOff:dstOff+w*4], img.nrgba.Pix[srcOff:srcOff+w*4])
	}
	img.nrgba = canvas
	return img
}

// RoundCorners rounds the output corners to radius pixels with an antialiased alpha mask.
func (img *Image) RoundCorners(radius int) *Image {
	if img.err != nil || img.nrgba == nil || radius <= 0 {
		return img
	}
	w, h := img.Width(), img.Height()
	if w < 2 || h < 2 {
		return img
	}
	r := min(radius, min(w, h)/2)
	if r <= 0 {
		return img
	}
	rf := float64(r)
	raw := img.nrgba.Pix
	for y := range h {
		var dy float64
		switch {
		case y < r:
			dy = rf - (float64(y) + 0.5)
		case y >= h-r:
			dy = (float64(y) + 0.5) - float64(h-r)
		}
		for x := range w {
			var dx float64
			switch {
			case x < r:
				dx = rf - (float64(x) + 0.5)
			case x >= w-r:
				dx = (float64(x) + 0.5) - float64(w-r)
			}
			if dx <= 0 || dy <= 0 {
				continue
			}
			dist := math.Hypot(dx, dy)
			off := y*img.nrgba.Stride + x*4
			if dist >= rf+0.5 {
				raw[off+3] = 0
			} else if dist > rf-0.5 {
				coverage := math.Max(0, math.Min(1, rf-dist+0.5))
				raw[off+3] = uint8(math.Round(float64(raw[off+3]) * coverage))
			}
		}
	}
	return img
}

// Sharpen sharpens the image (0..100).
func (img *Image) Sharpen(amount int) *Image {
	if img.err == nil {
		sharpenNRGBA(img.nrgba, amount)
	}
	return img
}

// Contrast adjusts contrast (-100..100).
func (img *Image) Contrast(amount int) *Image {
	if img.err == nil {
		contrastNRGBA(img.nrgba, amount)
	}
	return img
}

// Brightness adjusts brightness (-100..100).
func (img *Image) Brightness(amount int) *Image {
	if img.err == nil {
		brightnessNRGBA(img.nrgba, amount)
	}
	return img
}

// Gamma applies gamma correction (0.1..10.0).
func (img *Image) Gamma(value float64) *Image {
	if img.err == nil {
		gammaNRGBA(img.nrgba, value)
	}
	return img
}

// Saturation adjusts color saturation (-100..100).
func (img *Image) Saturation(amount int) *Image {
	if img.err == nil {
		saturationNRGBA(img.nrgba, amount)
	}
	return img
}

// Blur applies Gaussian blur (0..100).
func (img *Image) Blur(amount int) *Image {
	if img.err == nil {
		img.nrgba = blurNRGBA(img.nrgba, amount)
	}
	return img
}

// Grayscale converts to Rec.709 grayscale.
func (img *Image) Grayscale() *Image {
	if img.err == nil {
		grayscaleNRGBA(img.nrgba)
	}
	return img
}

// Sepia applies a warm sepia tone.
func (img *Image) Sepia() *Image {
	if img.err == nil {
		sepiaMixNRGBA(img.nrgba, 1.0)
	}
	return img
}

// Invert inverts RGB channels while preserving alpha.
func (img *Image) Invert() *Image {
	if img.err == nil {
		invertNRGBA(img.nrgba)
	}
	return img
}

// Pixelate applies a mosaic block filter (1..100).
func (img *Image) Pixelate(size int) *Image {
	if img.err == nil {
		pixelateNRGBA(img.nrgba, size)
	}
	return img
}

// Colorize shifts RGB channels by -100..100 each.
func (img *Image) Colorize(red, green, blue int) *Image {
	if img.err == nil {
		colorizeNRGBA(img.nrgba, red, green, blue)
	}
	return img
}

// Filter applies a named Filter preset.
func (img *Image) Filter(f Filter) *Image {
	if img.err == nil {
		applyFilterNRGBA(img.nrgba, f)
	}
	return img
}

// Place overlays another image (watermark/logo) at pos with (xOffset, yOffset) and opacity (0..100).
func (img *Image) Place(overlay *Image, pos Position, xOffset, yOffset, opacity int) *Image {
	if img.err != nil || overlay == nil || overlay.nrgba == nil {
		return img
	}
	bw, bh := img.Width(), img.Height()
	ow, oh := overlay.Width(), overlay.Height()
	fx, fy := pos.Ratios()
	baseX := int(math.Round(float64(bw-ow) * fx))
	baseY := int(math.Round(float64(bh-oh) * fy))

	dx, dy := xOffset, yOffset
	switch pos.name {
	case "right", "top-right", "bottom-right":
		dx = -xOffset
	}
	switch pos.name {
	case "bottom", "bottom-left", "bottom-right":
		dy = -yOffset
	}
	blitAlpha(img.nrgba, overlay.nrgba, baseX+dx, baseY+dy, clampInt(opacity, 0, 100))
	return img
}

// When conditionally runs fn when cond is true (Laravel Conditionable parity).
func (img *Image) When(cond bool, fn func(*Image) *Image) *Image {
	if img.err == nil && cond && fn != nil {
		return fn(img)
	}
	return img
}

// Unless conditionally runs fn when cond is false (Laravel Conditionable parity).
func (img *Image) Unless(cond bool, fn func(*Image) *Image) *Image {
	return img.When(!cond, fn)
}

// Transform applies a custom Transformation hook.
func (img *Image) Transform(t Transformation) *Image {
	if img.err == nil && t != nil {
		if err := t.Apply(img.nrgba); err != nil {
			img.err = err
		}
	}
	return img
}

// -----------------------------------------------------------------------------
// Encoding, inspection & storage
// -----------------------------------------------------------------------------

// ToWebP sets the target output format to WebP.
func (img *Image) ToWebP() *Image { img.format = WebP; return img }

// ToJPG sets the target output format to JPEG.
func (img *Image) ToJPG() *Image { img.format = JPEG; return img }

// ToJPEG is an alias for ToJPG.
func (img *Image) ToJPEG() *Image { img.format = JPEG; return img }

// ToPNG sets the target output format to PNG.
func (img *Image) ToPNG() *Image { img.format = PNG; return img }

// ToGIF sets the target output format to GIF.
func (img *Image) ToGIF() *Image { img.format = GIF; return img }

// ToAVIF sets the target output format to AVIF.
func (img *Image) ToAVIF() *Image { img.format = AVIF; return img }

// ToBMP sets the target output format to BMP.
func (img *Image) ToBMP() *Image { img.format = BMP; return img }

// Quality sets lossy encoding quality (clamped to 1..100).
func (img *Image) Quality(q int) *Image {
	img.quality = clampInt(q, 1, 100)
	img.qualitySet = true
	return img
}

// qualityFor returns the quality Bytes/Save/Store use for format. PNG output stays lossless
// (quality 100) unless Quality or Optimize was called, so the default quality never turns an
// existing PNG pipeline into a lossy palette PNG.
func (img *Image) qualityFor(format Format) int {
	if format == PNG && !img.qualitySet {
		return 100
	}
	return img.quality
}

// Optimize selects both output format and quality in one call.
func (img *Image) Optimize(format Format, quality int) *Image {
	img.format = format
	img.quality = clampInt(quality, 1, 100)
	img.qualitySet = true
	return img
}

// Encode encodes the image into an explicit format and quality. ICC profiles are preserved by
// default; call StripICC to drop them. EXIF/GPS metadata is never written because encoding starts
// from the decoded pixel buffer.
func (img *Image) Encode(format Format, quality int) ([]byte, error) {
	if img.err != nil {
		return nil, img.err
	}
	if format == "" {
		format = img.format
	}
	if format == "" {
		format = JPEG
	}
	// Lossy PNG (q < 100) uses the in-tree perceptual palette quantizer. Images that will be
	// written with an ICC profile stay lossless so the profile is never dropped.
	if format == PNG && quality < 100 && (img.stripICC || len(img.iccProfile) == 0) {
		return encodeIndexedPNG(img.nrgba, paletteSizeForQuality(quality))
	}
	data, err := img.driver.Encode(img.nrgba, format, quality)
	if err != nil {
		return nil, err
	}
	if !img.stripICC && len(img.iccProfile) > 0 {
		data = embedICC(data, format, img.iccProfile)
	}
	return data, nil
}

// EncodeAuto encodes the image at a perceptual auto-quality tier (q=auto*). Lossy formats run a
// bounded binary search over an in-tree SSIM proxy; PNG selects a palette quality instead.
func (img *Image) EncodeAuto(format Format, auto AutoQuality) ([]byte, error) {
	if img.err != nil {
		return nil, img.err
	}
	if format == "" {
		format = img.format
	}
	if !supportsQualitySearch(format) {
		return img.Encode(format, autoQualityPaletteQuality(auto))
	}
	return searchQuality(img.nrgba, auto.Target(), func(quality int) ([]byte, error) {
		return img.Encode(format, quality)
	})
}

// EncodeWithOptions encodes with optional progressive JPEG / interlaced PNG output.
func (img *Image) EncodeWithOptions(format Format, quality int, progressive bool) ([]byte, error) {
	if !progressive {
		return img.Encode(format, quality)
	}
	if img.err != nil {
		return nil, img.err
	}
	if format == "" {
		format = img.format
	}
	if format == "" {
		format = JPEG
	}
	if format != JPEG && format != PNG {
		return nil, newUnsupportedFormatError("progressive applies to JPEG and PNG output only")
	}
	pe, ok := img.driver.(ProgressiveEncoder)
	if !ok {
		return nil, newUnsupportedFormatError("progressive output requires the libvips driver (IMAGE_DRIVER=vips)")
	}
	if format == PNG && quality < 100 && (img.stripICC || len(img.iccProfile) == 0) {
		return nil, newUnsupportedFormatError("interlaced PNG requires lossless output (q=100 or no q)")
	}
	data, err := pe.EncodeProgressive(img.nrgba, format, quality)
	if err != nil {
		return nil, err
	}
	if !img.stripICC && len(img.iccProfile) > 0 {
		data = embedICC(data, format, img.iccProfile)
	}
	return data, nil
}

// EncodeAutoWithOptions encodes at a perceptual auto-quality tier with optional progressive output.
func (img *Image) EncodeAutoWithOptions(format Format, auto AutoQuality, progressive bool) ([]byte, error) {
	if !progressive {
		return img.EncodeAuto(format, auto)
	}
	if img.err != nil {
		return nil, img.err
	}
	if format == "" {
		format = img.format
	}
	if !supportsQualitySearch(format) {
		return img.EncodeWithOptions(format, autoQualityPaletteQuality(auto), true)
	}
	return searchQuality(img.nrgba, auto.Target(), func(quality int) ([]byte, error) {
		return img.EncodeWithOptions(format, quality, true)
	})
}

// Bytes encodes using the currently configured format and quality.
func (img *Image) Bytes() ([]byte, error) {
	return img.Encode(img.format, img.qualityFor(img.format))
}

// Base64 encodes the image as a Base64 string.
func (img *Image) Base64() (string, error) {
	b, err := img.Bytes()
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// DataURI encodes the image as a data:<mime>;base64,... URI.
func (img *Image) DataURI() (string, error) {
	b64, err := img.Base64()
	if err != nil {
		return "", err
	}
	return "data:" + img.format.MimeType() + ";base64," + b64, nil
}

// ThumbHash returns a compact (~25 byte) placeholder hash of the image, scaled to fit within
// 100x100 first.
func (img *Image) ThumbHash() []byte {
	if img.err != nil || img.nrgba == nil {
		return nil
	}
	scaled := img.Clone()
	w, h := scaledSize(scaled.Width(), scaled.Height(), 100, 100, false)
	scaled.ScaleDown(w, h)
	return thumbhash.EncodeImage(scaled.nrgba)
}

// ThumbHashBase64 returns the Base64 encoding of ThumbHash, suitable for inline embedding.
func (img *Image) ThumbHashBase64() string {
	return base64.StdEncoding.EncodeToString(img.ThumbHash())
}

// ThumbHashDataURI decodes the ThumbHash back into a blurred data:image/png;base64,... placeholder.
func (img *Image) ThumbHashDataURI() (string, error) {
	if img.err != nil {
		return "", img.err
	}
	placeholder, err := thumbhash.DecodeImage(img.ThumbHash())
	if err != nil {
		return "", newEncodeError(err.Error())
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, placeholder); err != nil {
		return "", newEncodeError(err.Error())
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// Save encodes and writes the image to a local path (infers format from path extension when valid).
func (img *Image) Save(filePath string) error {
	format := img.format
	if f, ok := FormatFromPath(filePath); ok {
		format = f
	}
	data, err := img.Encode(format, img.qualityFor(format))
	if err != nil {
		return err
	}
	return os.WriteFile(filePath, data, 0o600)
}

// Store encodes and stores the image on disk with a content-hashed filename, returning its path.
func (img *Image) Store(ctx context.Context, disk *storage.Disk, dir string) (string, error) {
	data, err := img.Bytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	name := hex.EncodeToString(sum[:16]) + "." + img.format.Extension()
	target := joinStoragePath(dir, name)
	if err := disk.Put(ctx, target, data); err != nil {
		return "", err
	}
	return target, nil
}

// StoreAs encodes and stores the image on disk under an explicit filename, returning its path.
func (img *Image) StoreAs(ctx context.Context, disk *storage.Disk, dir, name string) (string, error) {
	format := img.format
	if f, ok := FormatFromPath(name); ok {
		format = f
	}
	data, err := img.Encode(format, img.qualityFor(format))
	if err != nil {
		return "", err
	}
	target := joinStoragePath(dir, name)
	if err := disk.Put(ctx, target, data); err != nil {
		return "", err
	}
	return target, nil
}

// StorePublicly stores the image on the application's "public" disk (or disk if non-nil).
func (img *Image) StorePublicly(ctx context.Context, disk *storage.Disk, dir string) (string, error) {
	if disk == nil {
		disk = storage.From(ctx).Disk("public")
	}
	return img.Store(ctx, disk, dir)
}

// StorePubliclyAs stores the image under name on the application's "public" disk (or disk if non-nil).
func (img *Image) StorePubliclyAs(ctx context.Context, disk *storage.Disk, dir, name string) (string, error) {
	if disk == nil {
		disk = storage.From(ctx).Disk("public")
	}
	return img.StoreAs(ctx, disk, dir, name)
}

// Response encodes the image into a Laravel Go *web.Response with Content-Type, ETag, and nosniff.
func (img *Image) Response() *web.Response {
	data, err := img.Bytes()
	if err != nil {
		return web.Fail(err)
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	h := make(http.Header)
	h.Set("Content-Type", img.format.MimeType())
	h.Set("ETag", etag)
	h.Set("X-Content-Type-Options", "nosniff")
	return &web.Response{
		Status: http.StatusOK,
		Header: h,
		Body:   data,
	}
}

// -----------------------------------------------------------------------------
// Pixel helpers
// -----------------------------------------------------------------------------

func scaledSize(srcW, srcH, maxW, maxH int, allowUpscale bool) (dstW, dstH int) {
	var ratio float64
	switch {
	case maxW > 0 && maxH > 0:
		ratio = math.Min(float64(maxW)/float64(srcW), float64(maxH)/float64(srcH))
	case maxW > 0:
		ratio = float64(maxW) / float64(srcW)
	case maxH > 0:
		ratio = float64(maxH) / float64(srcH)
	default:
		return srcW, srcH
	}
	if !allowUpscale && ratio > 1.0 {
		ratio = 1.0
	}
	return max(1, int(math.Round(float64(srcW)*ratio))), max(1, int(math.Round(float64(srcH)*ratio)))
}

func resizeNRGBA(src *stdimage.NRGBA, dstW, dstH int) *stdimage.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	if dstW <= 0 || dstH <= 0 {
		return stdimage.NewNRGBA(stdimage.Rect(0, 0, max(1, dstW), max(1, dstH)))
	}
	// Shrink-on-load: for large integer downscales, box-reduce by the largest integer factor
	// first (parallel area average), then let Catmull-Rom finish the remainder. This mirrors
	// libvips `shrink` + `reduce` and avoids resampling every source pixel with a wide kernel.
	if sw >= dstW*2 && sh >= dstH*2 {
		factor := min(sw/dstW, sh/dstH)
		if factor >= 2 {
			reduced := boxReduceNRGBA(src, factor)
			reducedW, reducedH := reduced.Bounds().Dx(), reduced.Bounds().Dy()
			if reducedW == dstW && reducedH == dstH {
				return reduced
			}
			dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, dstW, dstH))
			draw.CatmullRom.Scale(dst, dst.Bounds(), reduced, reduced.Bounds(), draw.Over, nil)
			return dst
		}
	}
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, dstW, dstH))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	return dst
}

// boxReduceNRGBA area-averages src by an integer factor `f`, truncating any remainder. Colour
// channels are alpha-weighted (premultiplied) so fully transparent pixels, whose RGB is
// arbitrary, do not bleed into visible edges.
func boxReduceNRGBA(src *stdimage.NRGBA, f int) *stdimage.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	dw, dh := sw/f, sh/f
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, dw, dh))
	area := uint64(f * f)
	parallelRows(dh, func(y0, y1 int) {
		for dy := y0; dy < y1; dy++ {
			baseY := dy * f
			for dx := range dw {
				baseX := dx * f
				var rs, gs, bs, as uint64
				for yy := range f {
					row := (baseY+yy)*src.Stride + baseX*4
					for xx := range f {
						o := row + xx*4
						a := uint64(src.Pix[o+3])
						rs += uint64(src.Pix[o]) * a
						gs += uint64(src.Pix[o+1]) * a
						bs += uint64(src.Pix[o+2]) * a
						as += a
					}
				}
				do := dy*dst.Stride + dx*4
				if as == 0 {
					dst.Pix[do], dst.Pix[do+1], dst.Pix[do+2], dst.Pix[do+3] = 0, 0, 0, 0
					continue
				}
				dst.Pix[do] = uint8((rs + as/2) / as)
				dst.Pix[do+1] = uint8((gs + as/2) / as)
				dst.Pix[do+2] = uint8((bs + as/2) / as)
				dst.Pix[do+3] = uint8((as + area/2) / area)
			}
		}
	})
	return dst
}

func cropNRGBA(src *stdimage.NRGBA, w, h, x, y int) *stdimage.NRGBA {
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	for dy := range h {
		srcOff := (y+dy)*src.Stride + x*4
		dstOff := dy * dst.Stride
		copy(dst.Pix[dstOff:dstOff+w*4], src.Pix[srcOff:srcOff+w*4])
	}
	return dst
}

func fillNRGBA(img *stdimage.NRGBA, c Color) {
	px := [4]uint8{c.R, c.G, c.B, c.A}
	for i := 0; i < len(img.Pix); i += 4 {
		copy(img.Pix[i:i+4], px[:])
	}
}

func blitAlpha(base, overlay *stdimage.NRGBA, ox, oy, opacity int) {
	bw, bh := base.Bounds().Dx(), base.Bounds().Dy()
	ow, oh := overlay.Bounds().Dx(), overlay.Bounds().Dy()
	op := float64(opacity) / 100.0
	if op <= 0 {
		return
	}
	for y := range oh {
		dy := oy + y
		if dy < 0 || dy >= bh {
			continue
		}
		oRow := overlay.Pix[y*overlay.Stride:]
		bRow := base.Pix[dy*base.Stride:]
		for x := range ow {
			dx := ox + x
			if dx < 0 || dx >= bw {
				continue
			}
			so := x * 4
			alpha := (float64(oRow[so+3]) / 255.0) * op
			if alpha <= 0 {
				continue
			}
			bo := dx * 4
			dstA := float64(bRow[bo+3]) / 255.0
			outA := alpha + dstA*(1.0-alpha)
			if outA <= 0 {
				bRow[bo], bRow[bo+1], bRow[bo+2], bRow[bo+3] = 0, 0, 0, 0
				continue
			}
			for c := range 3 {
				s := float64(oRow[so+c])
				d := float64(bRow[bo+c])
				bRow[bo+c] = clampByte((s*alpha + d*dstA*(1.0-alpha)) / outA)
			}
			bRow[bo+3] = clampByte(outA * 255.0)
		}
	}
}

func flipHorizontalNRGBA(src *stdimage.NRGBA) *stdimage.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		sRow := src.Pix[y*src.Stride:]
		dRow := dst.Pix[y*dst.Stride:]
		for x := range w {
			copy(dRow[(w-1-x)*4:(w-x)*4], sRow[x*4:x*4+4])
		}
	}
	return dst
}

func flipVerticalNRGBA(src *stdimage.NRGBA) *stdimage.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		copy(dst.Pix[(h-1-y)*dst.Stride:(h-1-y)*dst.Stride+w*4], src.Pix[y*src.Stride:y*src.Stride+w*4])
	}
	return dst
}

func rotate90NRGBA(src *stdimage.NRGBA) *stdimage.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, h, w))
	for y := range h {
		for x := range w {
			so := y*src.Stride + x*4
			do := x*dst.Stride + (h-1-y)*4
			copy(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}
	return dst
}

func rotate180NRGBA(src *stdimage.NRGBA) *stdimage.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			so := y*src.Stride + x*4
			do := (h-1-y)*dst.Stride + (w-1-x)*4
			copy(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}
	return dst
}

func rotate270NRGBA(src *stdimage.NRGBA) *stdimage.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, h, w))
	for y := range h {
		for x := range w {
			so := y*src.Stride + x*4
			do := (w-1-x)*dst.Stride + y*4
			copy(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}
	return dst
}

func rotateArbitraryNRGBA(src *stdimage.NRGBA, degrees float64, bg Color) *stdimage.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	rad := degrees * math.Pi / 180.0
	cos, sin := math.Cos(rad), math.Sin(rad)

	newW := max(1, int(math.Ceil(float64(sw)*math.Abs(cos)+float64(sh)*math.Abs(sin))))
	newH := max(1, int(math.Ceil(float64(sw)*math.Abs(sin)+float64(sh)*math.Abs(cos))))

	scx, scy := float64(sw-1)/2.0, float64(sh-1)/2.0
	dcx, dcy := float64(newW-1)/2.0, float64(newH-1)/2.0

	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, newW, newH))
	fillNRGBA(dst, bg)

	for dy := range newH {
		ry := float64(dy) - dcy
		for dx := range newW {
			rx := float64(dx) - dcx
			sx := rx*cos + ry*sin + scx
			sy := -rx*sin + ry*cos + scy
			if sx >= 0 && sy >= 0 && sx <= float64(sw-1) && sy <= float64(sh-1) {
				dst.SetNRGBA(dx, dy, sampleBilinear(src, sx, sy))
			}
		}
	}
	return dst
}

func sampleBilinear(src *stdimage.NRGBA, x, y float64) color.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	x0 := clampInt(int(math.Floor(x)), 0, w-1)
	y0 := clampInt(int(math.Floor(y)), 0, h-1)
	x1 := min(x0+1, w-1)
	y1 := min(y0+1, h-1)
	tx, ty := x-float64(x0), y-float64(y0)

	p00 := src.NRGBAAt(x0, y0)
	p10 := src.NRGBAAt(x1, y0)
	p01 := src.NRGBAAt(x0, y1)
	p11 := src.NRGBAAt(x1, y1)

	interp := func(a, b, c, d uint8) uint8 {
		top := float64(a)*(1-tx) + float64(b)*tx
		bot := float64(c)*(1-tx) + float64(d)*tx
		return clampByte(top*(1-ty) + bot*ty)
	}
	return color.NRGBA{
		R: interp(p00.R, p10.R, p01.R, p11.R),
		G: interp(p00.G, p10.G, p01.G, p11.G),
		B: interp(p00.B, p10.B, p01.B, p11.B),
		A: interp(p00.A, p10.A, p01.A, p11.A),
	}
}

func joinStoragePath(dir, name string) string {
	dir = strings.Trim(dir, "/")
	name = strings.TrimLeft(name, "/")
	if dir == "" {
		return name
	}
	return path.Join(dir, name)
}

// trimThreshold converts a 1..100 tolerance into a per-channel difference.
func trimThreshold(tolerance int) uint8 {
	return uint8(clampInt(tolerance, 0, 100) * 255 / 100)
}

func pixelMatchesNRGBA(p, ref color.NRGBA, threshold uint8) bool {
	return absDiff(p.R, ref.R) <= threshold && absDiff(p.G, ref.G) <= threshold &&
		absDiff(p.B, ref.B) <= threshold && absDiff(p.A, ref.A) <= threshold
}

func absDiff(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

// trimNRGBA removes a uniform border around src; a fully uniform image is returned unchanged.
func trimNRGBA(src *stdimage.NRGBA, tolerance int) *stdimage.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if w == 0 || h == 0 {
		return src
	}
	ref := src.NRGBAAt(0, 0)
	threshold := trimThreshold(tolerance)
	rowMatches := func(y int) bool {
		for x := range w {
			if !pixelMatchesNRGBA(src.NRGBAAt(x, y), ref, threshold) {
				return false
			}
		}
		return true
	}
	colMatches := func(x, top, bottom int) bool {
		for y := top; y <= bottom; y++ {
			if !pixelMatchesNRGBA(src.NRGBAAt(x, y), ref, threshold) {
				return false
			}
		}
		return true
	}

	top := 0
	for top < h && rowMatches(top) {
		top++
	}
	if top == h {
		return src
	}
	bottom := h - 1
	for bottom > top && rowMatches(bottom) {
		bottom--
	}
	left := 0
	for left < w && colMatches(left, top, bottom) {
		left++
	}
	right := w - 1
	for right > left && colMatches(right, top, bottom) {
		right--
	}
	return cropNRGBA(src, right-left+1, bottom-top+1, left, top)
}

// smartFocal estimates a saliency focal point from edge energy with a mild centre bias.
func faceFocal(img *stdimage.NRGBA) (fx, fy float64, ok bool) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 3 || h < 3 {
		return 0, 0, false
	}
	gw, gh := min(w, 48), min(h, 48)
	total := float64(gw * gh)
	var sumX, sumY, count float64
	for gy := range gh {
		sy := min(gy*h/gh, h-1)
		for gx := range gw {
			sx := min(gx*w/gw, w-1)
			p := img.NRGBAAt(sx, sy)
			if p.A < 128 || p.R <= 60 {
				continue
			}
			rf, gf, bf := float64(p.R), float64(p.G), float64(p.B)
			cb := 128 - 0.168736*rf - 0.331264*gf + 0.5*bf
			cr := 128 + 0.5*rf - 0.418688*gf - 0.081312*bf
			if cb >= 77 && cb <= 127 && cr >= 133 && cr <= 173 {
				sumX += (float64(gx) + 0.5) / float64(gw)
				sumY += (float64(gy) + 0.5) / float64(gh)
				count++
			}
		}
	}
	if count == 0 || count/total < 0.005 {
		return 0, 0, false
	}
	return math.Max(0, math.Min(1, sumX/count)), math.Max(0, math.Min(1, sumY/count)), true
}

func smartFocal(img *stdimage.NRGBA) (fx, fy float64) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if w < 3 || h < 3 {
		return 0.5, 0.5
	}
	gw, gh := min(w, 48), min(h, 48)
	luma := make([]float64, gw*gh)
	for gy := range gh {
		sy := min(gy*h/gh, h-1)
		for gx := range gw {
			sx := min(gx*w/gw, w-1)
			p := img.NRGBAAt(sx, sy)
			alpha := float64(p.A) / 255.0
			value := 0.299*float64(p.R) + 0.587*float64(p.G) + 0.114*float64(p.B)
			luma[gy*gw+gx] = value * alpha
		}
	}
	at := func(x, y int) float64 { return luma[y*gw+x] }
	var sumX, sumY, sumWeight float64
	for gy := 1; gy < gh-1; gy++ {
		for gx := 1; gx < gw-1; gx++ {
			gxv := -at(gx-1, gy-1) + at(gx+1, gy-1) - 2*at(gx-1, gy) + 2*at(gx+1, gy) - at(gx-1, gy+1) + at(gx+1, gy+1)
			gyv := -at(gx-1, gy-1) + at(gx-1, gy+1) - 2*at(gx, gy-1) + 2*at(gx, gy+1) - at(gx+1, gy-1) + at(gx+1, gy+1)
			energy := math.Hypot(gxv, gyv)
			nx := float64(gx) / float64(gw)
			ny := float64(gy) / float64(gh)
			centerBias := 1 - 0.3*math.Min(1, math.Hypot(nx-0.5, ny-0.5)*2)
			weight := energy * centerBias
			if weight > 0 {
				sumX += nx * weight
				sumY += ny * weight
				sumWeight += weight
			}
		}
	}
	if sumWeight <= 1e-9 {
		return 0.5, 0.5
	}
	return math.Max(0, math.Min(1, sumX/sumWeight)), math.Max(0, math.Min(1, sumY/sumWeight))
}
