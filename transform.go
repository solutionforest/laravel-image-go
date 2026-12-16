package image

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Fit describes how a dynamic Transform fits an image into requested dimensions.
type Fit string

// Supported dynamic fit modes.
const (
	// FitScaleDown scales proportionally without upscaling (default).
	FitScaleDown Fit = "scale-down"
	// FitScale scales proportionally and may upscale.
	FitScale Fit = "scale"
	// FitCover fills the requested dimensions, cropping overflow around pos.
	FitCover Fit = "cover"
	// FitContain fits inside the requested dimensions, padding with bg.
	FitContain Fit = "contain"
	// FitResize resizes to exact dimensions without preserving aspect ratio.
	FitResize Fit = "resize"
)

// ParseFit parses a fit mode string.
func ParseFit(s string) (Fit, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "scale-down":
		return FitScaleDown, nil
	case "scale":
		return FitScale, nil
	case "cover":
		return FitCover, nil
	case "contain":
		return FitContain, nil
	case "resize":
		return FitResize, nil
	default:
		return "", newInvalidParamError(fmt.Sprintf("fit must be resize, scale, scale-down, cover, or contain, not %q", s))
	}
}

// Transform describes an on-the-fly dynamic image transformation using the canonical URL spec
// shared byte-for-byte with solutionforest/laravel-image-rust.
type Transform struct {
	width            int
	autoWidth        bool
	height           int
	dpr              uint8
	fit              Fit
	position         Position
	crop             *CropRect
	background       *Background
	rotate           int
	flip             Flip
	sharpen          int
	contrast         int
	brightness       int
	gammaHundredths  int16 // 10..1000; 0 or 100 means identity
	saturation       int
	blur             int
	pixelate         uint8
	filters          []Filter
	format           OutputFormat
	quality          uint8
	autoQuality      uint8 // 0 unset, 1 eco, 2 standard, 3 best
	trimTolerance    int16 // 0 unset, -1 trim=true default, otherwise 1..100
	stripICCOverride *bool // nil = unset; otherwise icc=strip (true) / icc=keep (false)
	animFirst        bool  // anim=first
	extras           *transformExtras
	expiresAt        int64 // optional unix expiry bound into the HMAC (exp); 0 means unset
}

type transformExtras struct {
	border       *borderSpec
	radius       int
	pad          *[4]int // top, right, bottom, left
	overlay      *overlaySpec
	remote       string
	progressive  bool
	metadataMode string // "", "copyright", "keep"
	addonName    string
	addonOptions string
}

func editExtras(t *Transform) *transformExtras {
	if t.extras == nil {
		t.extras = &transformExtras{}
		return t.extras
	}
	cp := *t.extras
	t.extras = &cp
	return t.extras
}

type borderSpec struct {
	width int
	color Color
}

func (b borderSpec) String() string {
	if b.color == White {
		return strconv.Itoa(b.width)
	}
	return strconv.Itoa(b.width) + "," + b.color.QueryHex()
}

type overlaySpec struct {
	path    string
	opacity int
	pos     Position
	x       int
	y       int
}

func (o overlaySpec) String() string {
	if o.opacity == 100 && o.pos.name == "bottom-right" && o.x == 0 && o.y == 0 {
		return o.path
	}
	return fmt.Sprintf("%s,%d,%s,%d,%d", o.path, o.opacity, o.pos.String(), o.x, o.y)
}

func parseBorder(value string) (borderSpec, error) {
	parts := strings.Split(value, ",")
	if len(parts) > 2 {
		return borderSpec{}, newInvalidParamError("border must be `<width>` or `<width>,<color>`")
	}
	width, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil || width < 1 || width > 1000 {
		return borderSpec{}, newInvalidParamError("border width must be between 1 and 1000")
	}
	color := White
	if len(parts) == 2 {
		bg, err := ParseBackground(parts[1])
		if err != nil {
			return borderSpec{}, err
		}
		if bg.Dominant {
			return borderSpec{}, newInvalidParamError("border color must be a hex color or transparent")
		}
		color = bg.Color
	}
	return borderSpec{width: width, color: color}, nil
}

func parsePad(value string) ([4]int, error) {
	parts := strings.Split(value, ",")
	if len(parts) != 1 && len(parts) != 2 && len(parts) != 4 {
		return [4]int{}, newInvalidParamError("pad must have 1, 2, or 4 comma-separated values")
	}
	nums := make([]int, len(parts))
	for i, part := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 0 || n > 1000 {
			return [4]int{}, newInvalidParamError("pad values must be between 0 and 1000")
		}
		nums[i] = n
	}
	switch len(nums) {
	case 1:
		return [4]int{nums[0], nums[0], nums[0], nums[0]}, nil
	case 2:
		return [4]int{nums[0], nums[1], nums[0], nums[1]}, nil
	default:
		return [4]int{nums[0], nums[1], nums[2], nums[3]}, nil
	}
}

func parseOverlay(value string) (overlaySpec, error) {
	parts := strings.Split(value, ",")
	if len(parts) == 0 || len(parts) > 5 || strings.TrimSpace(parts[0]) == "" {
		return overlaySpec{}, newInvalidParamError("overlay must be `<path>[,<opacity>[,<anchor>[,<x>,<y>]]]`")
	}
	o := overlaySpec{path: strings.TrimSpace(parts[0]), opacity: 100, pos: BottomRight}
	if len(parts) >= 2 {
		opacity, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil || opacity < 0 || opacity > 100 {
			return overlaySpec{}, newInvalidParamError("overlay opacity must be between 0 and 100")
		}
		o.opacity = opacity
	}
	if len(parts) >= 3 {
		pos, err := ParsePosition(parts[2])
		if err != nil {
			return overlaySpec{}, err
		}
		if pos.custom || pos.name == "smart" || pos.name == "face" {
			return overlaySpec{}, newInvalidParamError("overlay anchor must be center/top/bottom/left/right or a corner")
		}
		o.pos = pos
	}
	if len(parts) >= 4 {
		x, err := strconv.Atoi(strings.TrimSpace(parts[3]))
		if err != nil || x < -10000 || x > 10000 {
			return overlaySpec{}, newInvalidParamError("overlay offsets must be between -10000 and 10000")
		}
		o.x = x
	}
	if len(parts) >= 5 {
		y, err := strconv.Atoi(strings.TrimSpace(parts[4]))
		if err != nil || y < -10000 || y > 10000 {
			return overlaySpec{}, newInvalidParamError("overlay offsets must be between -10000 and 10000")
		}
		o.y = y
	}
	return o, nil
}

// Presets maps a preset name to a canonical query string such as "w=200&h=200&fit=cover&fm=auto".
// It backs the optional `IMAGE_PRESETS` configuration and the `p=` URL parameter.
type Presets map[string]string

// NewTransform creates an identity Transform.
func NewTransform() Transform {
	return Transform{fit: FitScaleDown, position: Center}
}

// Width sets the target width in CSS pixels (w).
func (t Transform) Width(w int) Transform {
	t.width = max(0, w)
	return t
}

// AutoWidth enables responsive width selection from client hints (w=auto).
func (t Transform) AutoWidth() Transform {
	t.autoWidth = true
	t.width = 0
	return t
}

// IsAutoWidth reports whether w=auto was requested.
func (t Transform) IsAutoWidth() bool { return t.autoWidth }

// WithResolvedWidth returns a copy with auto width resolved to a concrete pixel width.
func (t Transform) WithResolvedWidth(width int) Transform {
	t.autoWidth = false
	t.width = max(0, width)
	return t
}

// Height sets the target height in CSS pixels (h).
func (t Transform) Height(h int) Transform {
	t.height = max(0, h)
	return t
}

// DPR sets the device pixel ratio in 1..4 (dpr).
func (t Transform) DPR(dpr int) Transform {
	if dpr > 1 {
		t.dpr = uint8(dpr)
	} else {
		t.dpr = 0
	}
	return t
}

// Fit sets how the image fits into requested dimensions (fit).
func (t Transform) Fit(fit Fit) Transform {
	t.fit = fit
	return t
}

// Position sets the anchor or focal point for cover/contain (pos).
func (t Transform) Position(pos Position) Transform {
	t.position = pos
	return t
}

// Crop sets an explicit pre-resize pixel crop rectangle (crop=w,h,x,y).
func (t Transform) Crop(w, h, x, y int) Transform {
	r := CropRect{Width: w, Height: h, X: x, Y: y}
	t.crop = &r
	return t
}

// Background sets the background fill color or DominantBackground() (bg).
func (t Transform) Background(bg Background) Transform {
	cp := bg
	t.background = &cp
	return t
}

// Trim auto-trims a solid border or whitespace with the given tolerance 1..100 (trim).
func (t Transform) Trim(tolerance int) Transform {
	t.trimTolerance = int16(clampInt(tolerance, 1, 100))
	return t
}

// TrimAuto auto-trims with the default tolerance (trim=true).
func (t Transform) TrimAuto() Transform {
	t.trimTolerance = -1
	return t
}

// Rotate sets clockwise rotation in degrees (rot).
func (t Transform) Rotate(degrees int) Transform {
	t.rotate = ((degrees % 360) + 360) % 360
	return t
}

// Flip sets the mirror direction (flip).
func (t Transform) Flip(f Flip) Transform {
	t.flip = f
	return t
}

// Sharpen sets unsharp mask strength 1..100 (sharpen).
func (t Transform) Sharpen(amount int) Transform {
	t.sharpen = max(0, amount)
	return t
}

// Contrast sets contrast adjustment -100..100 (contrast).
func (t Transform) Contrast(amount int) Transform {
	t.contrast = amount
	return t
}

// Brightness sets brightness adjustment -100..100 (brightness).
func (t Transform) Brightness(amount int) Transform {
	t.brightness = amount
	return t
}

// Gamma sets gamma correction 0.1..10.0 (gamma).
func (t Transform) Gamma(value float64) Transform {
	h := int(math.Round(value * 100.0))
	if h == 100 || h <= 0 {
		t.gammaHundredths = 0
	} else {
		t.gammaHundredths = int16(h)
	}
	return t
}

// Saturation sets color saturation -100..100 (saturation).
func (t Transform) Saturation(amount int) Transform {
	t.saturation = amount
	return t
}

// Blur sets Gaussian blur strength 1..100 (blur).
func (t Transform) Blur(amount int) Transform {
	t.blur = max(0, amount)
	return t
}

// Pixelate sets mosaic block size 1..100 (pixelate).
func (t Transform) Pixelate(size int) Transform {
	t.pixelate = uint8(clampInt(size, 0, 100))
	return t
}

// Filter appends a named Filter preset, deduplicating repeated entries (filter).
func (t Transform) Filter(f Filter) Transform {
	if !slices.Contains(t.filters, f) {
		t.filters = append(slices.Clone(t.filters), f)
	}
	return t
}

// Format sets a fixed output format (fm).
func (t Transform) Format(f Format) Transform {
	t.format = OutputFormat(f)
	return t
}

// AutoFormat enables Accept-header format negotiation (fm=auto).
func (t Transform) AutoFormat() Transform {
	t.format = FormatAuto
	return t
}

// Quality sets lossy encoding quality 1..100 (q).
func (t Transform) Quality(q int) Transform {
	t.quality = uint8(clampInt(q, 0, 255))
	t.autoQuality = 0
	return t
}

// AutoQuality selects perceptual auto-quality (q=auto, q=auto:eco, q=auto:best).
func (t Transform) AutoQuality(auto AutoQuality) Transform {
	t.autoQuality = autoQualityBits(auto)
	t.quality = 0
	return t
}

// OutputFormat returns the configured URL fm= setting, if any.
func (t Transform) OutputFormat() OutputFormat { return t.format }

// ExplicitFormat returns the fixed `fm=` format and whether one was explicitly requested
// (`auto` and an absent `fm` report false).
func (t Transform) ExplicitFormat() (Format, bool) {
	if t.format == "" || t.format == FormatAuto {
		return "", false
	}
	return Format(t.format), true
}

// OutputQuality returns the configured URL q= setting (0 if unset).
func (t Transform) OutputQuality() int { return int(t.quality) }

// AutoQualityMode returns the configured perceptual auto-quality tier (empty if unset).
func (t Transform) AutoQualityMode() AutoQuality { return autoQualityString(t.autoQuality) }

// TrimTolerance returns the trim tolerance and whether trim was requested.
func (t Transform) TrimTolerance() (int, bool) {
	switch {
	case t.trimTolerance == 0:
		return 0, false
	case t.trimTolerance < 0:
		return 10, true
	default:
		return int(t.trimTolerance), true
	}
}

// StripICC drops the ICC profile from output (icc=strip); pass false for icc=keep.
func (t Transform) StripICC(strip bool) Transform {
	value := strip
	t.stripICCOverride = &value
	return t
}

// FirstFrame flattens an animated source to its first frame (anim=first).
func (t Transform) FirstFrame() Transform {
	t.animFirst = true
	return t
}

// IsFirstFrame reports whether anim=first was requested.
func (t Transform) IsFirstFrame() bool { return t.animFirst }

// Border draws a solid border of width pixels in color around the output (border).
func (t Transform) Border(width int, color Color) Transform {
	editExtras(&t).border = &borderSpec{width: width, color: color}
	return t
}

// Radius rounds the output corners with radius pixels (radius).
func (t Transform) Radius(radius int) Transform {
	editExtras(&t).radius = max(0, radius)
	return t
}

// Pad adds background padding around the output (pad=t,r,b,l).
func (t Transform) Pad(top, right, bottom, left int) Transform {
	if top != 0 || right != 0 || bottom != 0 || left != 0 {
		pad := [4]int{top, right, bottom, left}
		editExtras(&t).pad = &pad
	} else {
		editExtras(&t).pad = nil
	}
	return t
}

// Overlay places an overlay image from the source disk (overlay=<path>,...).
func (t Transform) Overlay(assetPath string, opacity int, pos Position, x, y int) Transform {
	editExtras(&t).overlay = &overlaySpec{
		path:    assetPath,
		opacity: clampInt(opacity, 0, 100),
		pos:     pos,
		x:       x,
		y:       y,
	}
	return t
}

// OverlayPlacement describes a resolved overlay request.
type OverlayPlacement struct {
	// Path is the overlay asset path on the source disk.
	Path string
	// Opacity is the overlay opacity 0..100.
	Opacity int
	// Position is the anchor used to place the overlay.
	Position Position
	// X and Y are pixel offsets from the anchor.
	X, Y int
}

// OverlayPlacement returns the resolved overlay placement and whether overlay is set.
func (t Transform) OverlayPlacement() (OverlayPlacement, bool) {
	if t.extras == nil || t.extras.overlay == nil {
		return OverlayPlacement{}, false
	}
	o := t.extras.overlay
	return OverlayPlacement{Path: o.path, Opacity: o.opacity, Position: o.pos, X: o.x, Y: o.y}, true
}

// Remote sets a remote HTTPS origin URL for the signed route (remote=<url>).
func (t Transform) Remote(rawURL string) Transform {
	editExtras(&t).remote = rawURL
	return t
}

// RemoteURL returns the configured remote origin URL and whether remote is set.
func (t Transform) RemoteURL() (string, bool) {
	if t.extras == nil || t.extras.remote == "" {
		return "", false
	}
	return t.extras.remote, true
}

// Progressive enables progressive JPEG or interlaced PNG output (progressive=true).
func (t Transform) Progressive(enabled bool) Transform {
	if enabled {
		editExtras(&t).progressive = true
	} else if t.extras != nil {
		cp := *t.extras
		cp.progressive = false
		t.extras = &cp
	}
	return t
}

// IsProgressive reports whether progressive/interlaced output was requested.
func (t Transform) IsProgressive() bool {
	return t.extras != nil && t.extras.progressive
}

// Metadata sets the metadata preservation mode ("", "copyright", or "keep").
func (t Transform) Metadata(mode string) Transform {
	editExtras(&t).metadataMode = mode
	return t
}

// MetadataMode returns the configured metadata preservation mode ("" means strip).
func (t Transform) MetadataMode() string {
	if t.extras == nil {
		return ""
	}
	return t.extras.metadataMode
}

// Addon selects a registered addon/plugin and decoded options (addon / addon_opt).
func (t Transform) Addon(name, options string) Transform {
	ex := editExtras(&t)
	ex.addonName = name
	ex.addonOptions = options
	return t
}

// AddonSpec returns the selected addon name, options and whether an addon is set.
func (t Transform) AddonSpec() (name, options string, ok bool) {
	if t.extras == nil || t.extras.addonName == "" {
		return "", "", false
	}
	return t.extras.addonName, t.extras.addonOptions, true
}

// EffectiveStripICC resolves the URL icc override against the configured default.
func (t Transform) EffectiveStripICC(defaultStrip bool) bool {
	if t.stripICCOverride != nil {
		return *t.stripICCOverride
	}
	return defaultStrip
}

// IsIdentity reports whether the transform requests no pixel work and no re-encode, so an
// animated source can be served verbatim.
func (t Transform) IsIdentity() bool {
	return t.width == 0 && !t.autoWidth && t.height == 0 && t.dpr <= 1 &&
		(t.fit == "" || t.fit == FitScaleDown) && t.position.IsCenter() &&
		t.crop == nil && t.trimTolerance == 0 && t.background == nil && t.rotate == 0 && t.flip == "" &&
		t.sharpen == 0 && t.contrast == 0 && t.brightness == 0 &&
		(t.gammaHundredths == 0 || t.gammaHundredths == 100) &&
		t.saturation == 0 && t.blur == 0 && t.pixelate == 0 && len(t.filters) == 0 &&
		t.format == "" && t.quality == 0 && t.autoQuality == 0 && !t.animFirst &&
		t.extras == nil
}

// ExpiresAt sets the signed URL expiry as a unix timestamp (exp), or clears it when unix is 0.
// The value is bound into the HMAC; the dynamic route rejects the link with 403 once it passes.
func (t Transform) ExpiresAt(unix int64) Transform {
	t.expiresAt = max(0, unix)
	return t
}

// Expiry returns the configured expiry unix timestamp and whether one is set.
func (t Transform) Expiry() (int64, bool) { return t.expiresAt, t.expiresAt > 0 }

// Query serializes t in canonical parameter order, omitting default values.
func (t Transform) Query() string { return t.queryWith(true) }

// CacheQuery serializes t like Query but omits `exp`, so a derivative is cached once regardless
// of the link's expiry. Presets are already expanded in t, so preset and explicit URLs match.
func (t Transform) CacheQuery() string { return t.queryWith(false) }

func (t Transform) queryWith(includeExp bool) string {
	var b strings.Builder
	push := func(k, v string) {
		if b.Len() > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(v)
	}

	if t.autoWidth {
		push("w", "auto")
	} else if t.width > 0 {
		push("w", strconv.Itoa(t.width))
	}
	if t.height > 0 {
		push("h", strconv.Itoa(t.height))
	}
	if t.dpr > 1 {
		push("dpr", strconv.Itoa(int(t.dpr)))
	}
	if t.fit != "" && t.fit != FitScaleDown {
		push("fit", string(t.fit))
	}
	if !t.position.IsCenter() {
		push("pos", t.position.String())
	}
	if t.crop != nil {
		push("crop", t.crop.String())
	}
	if t.trimTolerance < 0 {
		push("trim", "true")
	} else if t.trimTolerance > 0 {
		push("trim", strconv.Itoa(int(t.trimTolerance)))
	}
	if t.background != nil {
		push("bg", t.background.String())
	}
	if t.rotate != 0 {
		push("rot", strconv.Itoa(t.rotate))
	}
	if t.flip != "" {
		push("flip", string(t.flip))
	}
	if t.sharpen > 0 {
		push("sharpen", strconv.Itoa(t.sharpen))
	}
	if t.contrast != 0 {
		push("contrast", strconv.Itoa(t.contrast))
	}
	if t.brightness != 0 {
		push("brightness", strconv.Itoa(t.brightness))
	}
	if t.gammaHundredths > 0 && t.gammaHundredths != 100 {
		push("gamma", formatHundredths(int(t.gammaHundredths)))
	}
	if t.saturation != 0 {
		push("saturation", strconv.Itoa(t.saturation))
	}
	if t.blur > 0 {
		push("blur", strconv.Itoa(t.blur))
	}
	if t.pixelate > 0 {
		push("pixelate", strconv.Itoa(int(t.pixelate)))
	}
	if len(t.filters) > 0 {
		names := make([]string, len(t.filters))
		for i, f := range t.filters {
			names[i] = string(f)
		}
		push("filter", strings.Join(names, ","))
	}
	if t.format != "" {
		push("fm", string(t.format))
	}
	if t.quality > 0 {
		push("q", strconv.Itoa(int(t.quality)))
	}
	if t.autoQuality != 0 {
		push("q", string(autoQualityString(t.autoQuality)))
	}
	if t.stripICCOverride != nil {
		if *t.stripICCOverride {
			push("icc", "strip")
		} else {
			push("icc", "keep")
		}
	}
	if t.animFirst {
		push("anim", "first")
	}
	if t.extras != nil {
		if t.extras.border != nil {
			push("border", t.extras.border.String())
		}
		if t.extras.radius > 0 {
			push("radius", strconv.Itoa(t.extras.radius))
		}
		if t.extras.pad != nil {
			p := *t.extras.pad
			if p[0] == p[1] && p[1] == p[2] && p[2] == p[3] {
				push("pad", strconv.Itoa(p[0]))
			} else {
				push("pad", fmt.Sprintf("%d,%d,%d,%d", p[0], p[1], p[2], p[3]))
			}
		}
		if t.extras.overlay != nil {
			push("overlay", t.extras.overlay.String())
		}
		if t.extras.progressive {
			push("progressive", "true")
		}
		if t.extras.metadataMode != "" {
			push("metadata", t.extras.metadataMode)
		}
		if t.extras.addonName != "" {
			push("addon", t.extras.addonName)
			if t.extras.addonOptions != "" {
				push("addon_opt", percentEncodeQuery(t.extras.addonOptions))
			}
		}
		if t.extras.remote != "" {
			push("remote", percentEncodeQuery(t.extras.remote))
		}
	}
	if includeExp && t.expiresAt > 0 {
		push("exp", strconv.FormatInt(t.expiresAt, 10))
	}

	return b.String()
}

// paramOrder is the canonical serialization order shared with solutionforest/laravel-image-rust.
var paramOrder = []string{
	"w", "h", "dpr", "fit", "pos", "crop", "trim", "bg", "rot", "flip", "sharpen",
	"contrast", "brightness", "gamma", "saturation", "blur", "pixelate",
	"filter", "fm", "q", "icc", "anim", "progressive", "metadata", "addon", "addon_opt", "border", "radius", "pad", "overlay", "remote", "exp",
}

func knownParam(key string) bool {
	return slices.Contains(paramOrder, key)
}

// ParseTransform parses a raw query string into a Transform and optional signature ("s").
// Unknown, duplicate, malformed, or out-of-range parameters return ErrInvalidParameter.
func ParseTransform(rawQuery string) (Transform, string, error) {
	return ParseTransformWithPresets(rawQuery, nil, false)
}

// ParseTransformWithPresets parses a raw query string, expanding a `p=<name>` preset from presets
// before validating. Explicit parameters override the preset. When presetsOnly is true, only `p`,
// `s`, and `exp` are accepted, so a public site cannot mint unbounded signed visual variants.
// Unknown, duplicate, malformed, or out-of-range parameters return ErrInvalidParameter.
func ParseTransformWithPresets(rawQuery string, presets Presets, presetsOnly bool) (Transform, string, error) {
	t := NewTransform()
	var sig, preset string
	if rawQuery == "" {
		if presetsOnly {
			return Transform{}, "", newInvalidParamError("presets-only mode requires a p= preset")
		}
		return t, "", nil
	}
	explicit := make(map[string]string)
	seen := make(map[string]struct{})

	for pair := range strings.SplitSeq(rawQuery, "&") {
		if pair == "" {
			continue
		}
		rawKey, rawVal, ok := strings.Cut(pair, "=")
		if !ok {
			return Transform{}, "", newInvalidParamError(fmt.Sprintf("parameter %q is missing =value", pair))
		}
		key := strings.TrimSpace(rawKey)
		val, err := url.QueryUnescape(rawVal)
		if err != nil {
			return Transform{}, "", newInvalidParamError(fmt.Sprintf("invalid encoding for %q", key))
		}
		if _, dup := seen[key]; dup {
			return Transform{}, "", newInvalidParamError(fmt.Sprintf("duplicate parameter %q", key))
		}
		seen[key] = struct{}{}

		switch key {
		case "s":
			sig = val
		case "p":
			if strings.TrimSpace(val) == "" {
				return Transform{}, "", newInvalidParamError("preset name must not be empty")
			}
			preset = strings.TrimSpace(val)
		default:
			if !knownParam(key) {
				return Transform{}, "", newInvalidParamError(fmt.Sprintf("unknown image parameter %q", key))
			}
			explicit[key] = val
		}
	}

	if presetsOnly {
		if preset == "" {
			return Transform{}, "", newInvalidParamError("presets-only mode requires a p= preset")
		}
		for key := range explicit {
			if key != "exp" {
				return Transform{}, "", newInvalidParamError(fmt.Sprintf("presets-only mode rejects parameter %q; use a named preset", key))
			}
		}
	}

	merged := make(map[string]string)
	if preset != "" {
		presetQuery, ok := presets[preset]
		if !ok {
			return Transform{}, "", newInvalidParamError(fmt.Sprintf("unknown preset %q", preset))
		}
		presetParams, err := parsePresetDefinition(presetQuery)
		if err != nil {
			return Transform{}, "", err
		}
		maps.Copy(merged, presetParams)
	}
	maps.Copy(merged, explicit)

	for _, key := range paramOrder {
		if val, ok := merged[key]; ok {
			if err := applyParam(&t, key, val); err != nil {
				return Transform{}, "", err
			}
		}
	}

	return t, sig, nil
}

func parsePresetDefinition(query string) (map[string]string, error) {
	params := make(map[string]string)
	for pair := range strings.SplitSeq(strings.TrimSpace(query), "&") {
		if pair == "" {
			continue
		}
		rawKey, rawVal, ok := strings.Cut(pair, "=")
		if !ok {
			return nil, newInvalidParamError(fmt.Sprintf("preset parameter %q is missing =value", pair))
		}
		key := strings.TrimSpace(rawKey)
		if key == "p" {
			return nil, newInvalidParamError("a preset may not reference another preset")
		}
		if key == "s" {
			return nil, newInvalidParamError("a preset may not contain a signature")
		}
		if key == "exp" {
			return nil, newInvalidParamError("a preset may not contain exp; set expiry per link with SignedURLUntil")
		}
		if !knownParam(key) {
			return nil, newInvalidParamError(fmt.Sprintf("unknown preset parameter %q", key))
		}
		if _, dup := params[key]; dup {
			return nil, newInvalidParamError(fmt.Sprintf("duplicate preset parameter %q", key))
		}
		val, err := url.QueryUnescape(rawVal)
		if err != nil {
			return nil, newInvalidParamError(fmt.Sprintf("invalid encoding for preset parameter %q", key))
		}
		params[key] = val
	}
	return params, nil
}

func applyParam(t *Transform, key, val string) error {
	switch key {
	case "w":
		if strings.EqualFold(strings.TrimSpace(val), "auto") {
			t.autoWidth = true
			t.width = 0
			break
		}
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v <= 0 {
			return newInvalidParamError("w must be a positive integer or auto")
		}
		t.width = v
		t.autoWidth = false
	case "h":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v <= 0 {
			return newInvalidParamError("h must be a positive integer")
		}
		t.height = v
	case "dpr":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < 1 || v > 4 {
			return newInvalidParamError("dpr must be between 1 and 4")
		}
		if v > 1 {
			t.dpr = uint8(v)
		}
	case "fit":
		f, err := ParseFit(val)
		if err != nil {
			return err
		}
		t.fit = f
	case "pos":
		p, err := ParsePosition(val)
		if err != nil {
			return err
		}
		t.position = p
	case "crop":
		r, err := ParseCropRect(val)
		if err != nil {
			return err
		}
		t.crop = &r
	case "trim":
		tolerance, err := parseTrimTolerance(val)
		if err != nil {
			return err
		}
		t.trimTolerance = tolerance
	case "bg":
		bg, err := ParseBackground(val)
		if err != nil {
			return err
		}
		t.background = &bg
	case "rot":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < -359 || v > 359 {
			return newInvalidParamError("rot must be between -359 and 359")
		}
		t.rotate = ((v % 360) + 360) % 360
	case "flip":
		f, err := ParseFlip(val)
		if err != nil {
			return err
		}
		t.flip = f
	case "sharpen":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < 1 || v > 100 {
			return newInvalidParamError("sharpen must be between 1 and 100")
		}
		t.sharpen = v
	case "contrast":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < -100 || v > 100 {
			return newInvalidParamError("contrast must be between -100 and 100")
		}
		t.contrast = v
	case "brightness":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < -100 || v > 100 {
			return newInvalidParamError("brightness must be between -100 and 100")
		}
		t.brightness = v
	case "gamma":
		g, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
		if err != nil || math.IsNaN(g) || math.IsInf(g, 0) || g < 0.1 || g > 10.0 {
			return newInvalidParamError("gamma must be between 0.1 and 10.0")
		}
		h := int(math.Round(g * 100.0))
		if h != 100 {
			t.gammaHundredths = int16(h)
		}
	case "saturation":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < -100 || v > 100 {
			return newInvalidParamError("saturation must be between -100 and 100")
		}
		t.saturation = v
	case "blur":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < 1 || v > 100 {
			return newInvalidParamError("blur must be between 1 and 100")
		}
		t.blur = v
	case "pixelate":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < 1 || v > 100 {
			return newInvalidParamError("pixelate must be between 1 and 100")
		}
		t.pixelate = uint8(v)
	case "filter":
		for part := range strings.SplitSeq(val, ",") {
			if strings.TrimSpace(part) == "" {
				return newInvalidParamError("filter list contains an empty entry")
			}
			f, err := ParseFilter(part)
			if err != nil {
				return err
			}
			if !slices.Contains(t.filters, f) {
				t.filters = append(t.filters, f)
			}
		}
	case "fm":
		fm, err := ParseOutputFormat(val)
		if err != nil {
			return err
		}
		t.format = fm
	case "q":
		if auto, ok := parseAutoQuality(val); ok {
			t.autoQuality = autoQualityBits(auto)
			t.quality = 0
			break
		}
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < 1 || v > 100 {
			return newInvalidParamError("q must be between 1 and 100, or auto/auto:eco/auto:best")
		}
		t.quality = uint8(v)
		t.autoQuality = 0
	case "icc":
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "strip":
			strip := true
			t.stripICCOverride = &strip
		case "keep":
			keep := false
			t.stripICCOverride = &keep
		default:
			return newInvalidParamError(fmt.Sprintf("icc must be strip or keep, not %q", val))
		}
	case "anim":
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "first":
			t.animFirst = true
		default:
			return newInvalidParamError(fmt.Sprintf("anim must be first, not %q", val))
		}
	case "progressive":
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "true", "1":
			editExtras(t).progressive = true
		case "false", "0":
			if t.extras != nil {
				cp := *t.extras
				cp.progressive = false
				t.extras = &cp
			}
		default:
			return newInvalidParamError(fmt.Sprintf("progressive must be true or false, not %q", val))
		}
	case "metadata":
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "strip", "none":
			editExtras(t).metadataMode = ""
		case "copyright":
			editExtras(t).metadataMode = "copyright"
		case "keep":
			editExtras(t).metadataMode = "keep"
		default:
			return newInvalidParamError(fmt.Sprintf("metadata must be strip, copyright, or keep, not %q", val))
		}
	case "addon":
		name := strings.TrimSpace(val)
		if !validAddonName(name) {
			return newInvalidParamError(fmt.Sprintf("addon name %q must match [A-Za-z0-9_.-] and be at most 64 characters", name))
		}
		editExtras(t).addonName = name
	case "addon_opt":
		if t.extras == nil || t.extras.addonName == "" {
			return newInvalidParamError("addon_opt requires an addon parameter")
		}
		editExtras(t).addonOptions = val
	case "border":
		b, err := parseBorder(val)
		if err != nil {
			return err
		}
		editExtras(t).border = &b
	case "radius":
		v, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || v < 0 || v > 1000 {
			return newInvalidParamError("radius must be between 0 and 1000")
		}
		editExtras(t).radius = v
	case "pad":
		pad, err := parsePad(val)
		if err != nil {
			return err
		}
		if pad != [4]int{} {
			editExtras(t).pad = &pad
		}
	case "overlay":
		overlay, err := parseOverlay(val)
		if err != nil {
			return err
		}
		if _, err := NormalizePath(overlay.path); err != nil {
			return err
		}
		editExtras(t).overlay = &overlay
	case "remote":
		rawURL := strings.TrimSpace(val)
		if rawURL == "" {
			return newInvalidParamError("remote must be a non-empty URL")
		}
		editExtras(t).remote = rawURL
	case "exp":
		v, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
		if err != nil || v <= 0 {
			return newInvalidParamError("exp must be a positive unix timestamp")
		}
		t.expiresAt = v
	default:
		return newInvalidParamError(fmt.Sprintf("unknown image parameter %q", key))
	}
	return nil
}

// validPresetName reports whether name is non-empty and only uses URL-safe [A-Za-z0-9_.-]
// characters, so `p=<name>` never needs escaping and Rust/Go build identical URLs.
func validPresetName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// ValidatePresets checks every preset name and definition: names must match [A-Za-z0-9_.-]+
// and definitions may only contain known visual parameters (no p, s, exp, or duplicates).
func ValidatePresets(presets Presets) error {
	for name := range presets {
		if !validPresetName(name) {
			return newInvalidParamError(fmt.Sprintf("preset name %q must match [A-Za-z0-9_.-]+", name))
		}
		if _, _, err := ParseTransformWithPresets("p="+name, presets, false); err != nil {
			return fmt.Errorf("preset %q: %w", name, err)
		}
	}
	return nil
}

// ParsePresets parses a semicolon-separated `name=query` preset list (IMAGE_PRESETS).
func ParsePresets(raw string) (Presets, error) {
	presets := Presets{}
	for entry := range strings.SplitSeq(raw, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, query, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, newInvalidParamError("IMAGE_PRESETS entries must be name=query pairs")
		}
		name = strings.TrimSpace(name)
		if !validPresetName(name) {
			return nil, newInvalidParamError(fmt.Sprintf("IMAGE_PRESETS name %q must match [A-Za-z0-9_.-]+", name))
		}
		if _, dup := presets[name]; dup {
			return nil, newInvalidParamError(fmt.Sprintf("duplicate preset %q", name))
		}
		presets[name] = strings.TrimSpace(query)
	}
	return presets, nil
}

// Validate checks dimension, DPR, quality, and pixel guardrails against cfg.
func (t Transform) Validate(cfg *Config) error {
	dpr := max(1, int(t.dpr))
	if dpr > 4 {
		return newInvalidParamError("dpr must be between 1 and 4")
	}
	effW := t.width * dpr
	effH := t.height * dpr
	if effW > cfg.MaxDimension {
		return newInvalidParamError(fmt.Sprintf("effective width %d exceeds IMAGE_MAX_DIMENSION (%d)", effW, cfg.MaxDimension))
	}
	if effH > cfg.MaxDimension {
		return newInvalidParamError(fmt.Sprintf("effective height %d exceeds IMAGE_MAX_DIMENSION (%d)", effH, cfg.MaxDimension))
	}
	if effW > 0 && effH > 0 && uint64(effW)*uint64(effH) > cfg.MaxPixels {
		return newTooLargeError(effW, effH, cfg.MaxPixels)
	}
	if t.quality != 0 && (t.quality < 1 || t.quality > 100) {
		return newInvalidParamError("q must be between 1 and 100")
	}
	if t.extras != nil && t.extras.overlay != nil {
		if _, err := NormalizePath(t.extras.overlay.path); err != nil {
			return err
		}
	}
	return nil
}

// ResolveFormat resolves the concrete output Format using Accept negotiation, defaultFormat,
// source path extension, or JPEG.
func (t Transform) ResolveFormat(sourcePath, accept string, defaultFormat Format) Format {
	fallback := defaultFormat
	if fallback == "" {
		if inferred, ok := FormatFromPath(sourcePath); ok {
			fallback = inferred
		} else {
			fallback = JPEG
		}
	}
	if t.format == "" {
		return fallback
	}
	return t.format.Resolve(accept, fallback)
}

// decodeHint returns the target output box (after DPR and right-angle axis swap) that a
// HintedDecoder may use to shrink on load. It returns ok=false when the pipeline needs
// full-resolution pixels (explicit crop, arbitrary rotation, filters or adjustments), so a
// shrink-on-load backend cannot silently change the result. A zero dimension means "derive it
// from the source aspect".
func (t Transform) decodeHint() (width, height int, ok bool) {
	if t.crop != nil {
		return 0, 0, false
	}
	if t.rotate != 0 && t.rotate != 90 && t.rotate != 180 && t.rotate != 270 {
		return 0, 0, false
	}
	if t.brightness != 0 || t.contrast != 0 || t.saturation != 0 ||
		t.blur != 0 || t.sharpen != 0 || t.pixelate != 0 {
		return 0, 0, false
	}
	if t.gammaHundredths > 0 && t.gammaHundredths != 100 {
		return 0, 0, false
	}
	if len(t.filters) != 0 {
		return 0, 0, false
	}

	dpr := max(1, int(t.dpr))
	width = t.width * dpr
	height = t.height * dpr
	if width == 0 && height == 0 {
		return 0, 0, false
	}
	if t.rotate == 90 || t.rotate == 270 {
		width, height = height, width
	}

	fit := t.fit
	if fit == "" {
		fit = FitScaleDown
	}
	// fit=resize stretches to the exact box without keeping the aspect ratio. A contain-sized
	// shrink-on-load would leave one axis short and force the stretch to upscale it, so resize
	// always decodes at full resolution.
	if fit == FitResize {
		return 0, 0, false
	}
	// Cover crops to fill the box, so both target dimensions must be known before decoding and
	// the anchor must be centred (a non-centre anchor expects pixels the backend would crop away).
	if fit == FitCover && (width == 0 || height == 0 || !t.position.IsCenter()) {
		return 0, 0, false
	}
	return width, height, true
}

// ApplyWithLimit executes the full Transform pipeline on img, enforcing maxPixels.
func (t Transform) ApplyWithLimit(img *Image, maxPixels uint64) (*Image, error) {
	if img.err != nil {
		return nil, img.err
	}
	bg := BackgroundColor(Transparent)
	if t.background != nil {
		bg = *t.background
	}

	// Right-angle rotations commute with resizing (the output geometry is unchanged when the
	// target width/height are swapped for 90/270), so they run after the resize on the much
	// smaller image. Arbitrary angles expand the canvas, so they stay before the resize.
	//
	// Only safe when the crop/padding anchor is centred: `pos=top` (or a focal point) is expressed
	// in the rotated/flipped frame, so with a non-centre anchor the rotation and flip must happen
	// first or cover/contain would keep the wrong edge.
	rightAngle := t.position.IsCenter() && (t.rotate == 0 || t.rotate == 90 || t.rotate == 180 || t.rotate == 270)
	swapDims := rightAngle && (t.rotate == 90 || t.rotate == 270)

	// 1. Explicit pre-resize crop
	if t.crop != nil {
		img.Crop(t.crop.Width, t.crop.Height, t.crop.X, t.crop.Y)
	}
	// 1b. Auto-trim a uniform border before resize/cover.
	if tolerance, ok := t.TrimTolerance(); ok {
		img.Trim(tolerance)
	}
	// 2a. Arbitrary rotation & flips happen before the resize (canvas grows with the angle).
	if !rightAngle && t.rotate != 0 {
		img.Rotate(t.rotate, bg)
	}
	if !rightAngle && t.flip != "" {
		img.Flip(t.flip)
	}

	// 3. Resize / Fit (with DPR)
	dpr := max(1, int(t.dpr))
	targetW := t.width * dpr
	targetH := t.height * dpr
	if swapDims {
		targetW, targetH = targetH, targetW
	}
	if targetW > 0 || targetH > 0 {
		outW, outH := t.outputDimensions(img.Width(), img.Height(), targetW, targetH)
		if maxPixels > 0 && uint64(outW)*uint64(outH) > maxPixels {
			return nil, newTooLargeError(outW, outH, maxPixels)
		}
		fit := t.fit
		if fit == "" {
			fit = FitScaleDown
		}
		switch fit {
		case FitResize:
			img.Resize(outW, outH)
		case FitScale:
			img.Scale(targetW, targetH)
		case FitScaleDown:
			img.ScaleDown(targetW, targetH)
		case FitCover:
			img.CoverAt(outW, outH, t.position)
		case FitContain:
			img.ContainAt(outW, outH, t.position, bg)
		}
	}

	// 3b. Right-angle rotation & flips run on the resized pixels.
	if rightAngle && t.rotate != 0 {
		img.Rotate(t.rotate, bg)
	}
	if rightAngle && t.flip != "" {
		img.Flip(t.flip)
	}

	// 4. Adjustments & Filters
	if t.brightness != 0 {
		img.Brightness(t.brightness)
	}
	if t.contrast != 0 {
		img.Contrast(t.contrast)
	}
	if t.gammaHundredths > 0 && t.gammaHundredths != 100 {
		img.Gamma(float64(t.gammaHundredths) / 100.0)
	}
	if t.saturation != 0 {
		img.Saturation(t.saturation)
	}
	if t.blur > 0 {
		img.Blur(t.blur)
	}
	if t.sharpen > 0 {
		img.Sharpen(t.sharpen)
	}
	if t.pixelate > 0 {
		img.Pixelate(int(t.pixelate))
	}
	for _, f := range t.filters {
		img.Filter(f)
	}

	// 5. Padding, border and rounded corners frame the finished image.
	if t.extras != nil && (t.extras.pad != nil || t.extras.border != nil || t.extras.radius > 0) {
		top, right, bottom, left := 0, 0, 0, 0
		if t.extras.pad != nil {
			top, right, bottom, left = t.extras.pad[0], t.extras.pad[1], t.extras.pad[2], t.extras.pad[3]
		}
		borderWidth := 0
		if t.extras.border != nil {
			borderWidth = t.extras.border.width
		}
		outW := img.Width() + left + right + 2*borderWidth
		outH := img.Height() + top + bottom + 2*borderWidth
		if maxPixels > 0 && uint64(outW)*uint64(outH) > maxPixels {
			return nil, newTooLargeError(outW, outH, maxPixels)
		}
		if t.extras.pad != nil {
			fill := bg.Resolve(img.nrgba)
			img.Pad(top, right, bottom, left, fill)
		}
		if t.extras.border != nil {
			img.Pad(borderWidth, borderWidth, borderWidth, borderWidth, t.extras.border.color)
		}
		if t.extras.radius > 0 {
			img.RoundCorners(t.extras.radius)
		}
	}

	if img.err != nil {
		return nil, img.err
	}
	return img, nil
}

// Apply runs the transformation pipeline without changing pixel limits.
func (t Transform) Apply(img *Image) (*Image, error) {
	return t.ApplyWithLimit(img, 0)
}

func (t Transform) outputDimensions(srcW, srcH, targetW, targetH int) (outW, outH int) {
	fit := t.fit
	if fit == "" {
		fit = FitScaleDown
	}
	switch fit {
	case FitResize, FitCover, FitContain:
		sw, sh := scaledSize(srcW, srcH, targetW, targetH, true)
		if targetW == 0 {
			targetW = sw
		}
		if targetH == 0 {
			targetH = sh
		}
		return targetW, targetH
	case FitScale:
		return scaledSize(srcW, srcH, targetW, targetH, true)
	default:
		return scaledSize(srcW, srcH, targetW, targetH, false)
	}
}

// NormalizePath strips leading slashes and rejects empty, ".", "..", or backslash segments.
func NormalizePath(rawPath string) (string, error) {
	trimmed := strings.TrimLeft(rawPath, "/")
	if trimmed == "" || strings.ContainsRune(trimmed, '\\') {
		return "", newInvalidParamError(fmt.Sprintf("invalid image path %q", rawPath))
	}
	for part := range strings.SplitSeq(trimmed, "/") {
		if part == "" || part == "." || part == ".." {
			return "", newInvalidParamError(fmt.Sprintf("invalid image path %q", rawPath))
		}
	}
	return trimmed, nil
}

// Sign computes the canonical 32-char lowercase hex HMAC-SHA256 signature for (path, transform).
func Sign(key, rawPath string, t Transform) string {
	norm := strings.TrimLeft(rawPath, "/")
	q := t.Query()
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(norm))
	if q != "" {
		_, _ = mac.Write([]byte("?"))
		_, _ = mac.Write([]byte(q))
	}
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// Verify verifies signature in constant time against (key, rawPath, t).
func Verify(key, rawPath string, t Transform, signature string) bool {
	if len(signature) != 32 {
		return false
	}
	provided, err := hex.DecodeString(signature)
	if err != nil || len(provided) != 16 {
		return false
	}
	norm := strings.TrimLeft(rawPath, "/")
	q := t.Query()
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(norm))
	if q != "" {
		_, _ = mac.Write([]byte("?"))
		_, _ = mac.Write([]byte(q))
	}
	expected := mac.Sum(nil)[:16]
	return hmac.Equal(expected, provided)
}

// SignedURL constructs a complete signed URL path (e.g. /img/photos/hero.jpg?w=800&s=...).
func SignedURL(routePrefix, key, rawPath string, t Transform) (string, error) {
	norm, err := NormalizePath(rawPath)
	if err != nil {
		return "", err
	}
	prefix := strings.TrimRight(routePrefix, "/")
	q := t.Query()
	sig := Sign(key, norm, t)
	if q == "" {
		return fmt.Sprintf("%s/%s?s=%s", prefix, norm, sig), nil
	}
	return fmt.Sprintf("%s/%s?%s&s=%s", prefix, norm, q, sig), nil
}

// SignedURLUntil constructs a signed URL path bound to a unix expiry (`exp`). The dynamic route
// returns 403 after expiresAt and caps Cache-Control max-age to the remaining lifetime.
func SignedURLUntil(routePrefix, key, rawPath string, t Transform, expiresAt int64) (string, error) {
	return SignedURL(routePrefix, key, rawPath, t.ExpiresAt(expiresAt))
}

// SignedPresetURL constructs a `p=<preset>` signed URL. The signature covers the expanded preset
// (plus any overrides), so it matches the equivalent explicit URL exactly.
func SignedPresetURL(routePrefix, key, rawPath, preset string, presets Presets, overrides Transform) (string, error) {
	norm, err := NormalizePath(rawPath)
	if err != nil {
		return "", err
	}
	if _, ok := presets[preset]; !ok || !validPresetName(preset) {
		return "", newInvalidParamError(fmt.Sprintf("unknown preset %q", preset))
	}
	rawQuery := "p=" + preset
	if oq := overrides.Query(); oq != "" {
		rawQuery += "&" + oq
	}
	expanded, _, err := ParseTransformWithPresets(rawQuery, presets, false)
	if err != nil {
		return "", err
	}
	prefix := strings.TrimRight(routePrefix, "/")
	sig := Sign(key, norm, expanded)
	return fmt.Sprintf("%s/%s?%s&s=%s", prefix, norm, rawQuery, sig), nil
}

func formatHundredths(v int) string {
	if v%100 == 0 {
		return strconv.Itoa(v / 100)
	}
	if v%10 == 0 {
		return fmt.Sprintf("%d.%d", v/100, (v%100)/10)
	}
	return fmt.Sprintf("%d.%02d", v/100, v%100)
}

func percentEncodeQuery(input string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(input) {
		c := input[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}
