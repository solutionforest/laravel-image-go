package image

import (
	"fmt"
	stdimage "image"
	"image/color"
	"math"
	"strconv"
	"strings"
)

// Color represents an 8-bit non-premultiplied RGBA color.
type Color struct {
	R, G, B, A uint8
}

var (
	// White is opaque white (#ffffff).
	White = Color{R: 255, G: 255, B: 255, A: 255}
	// Black is opaque black (#000000).
	Black = Color{R: 0, G: 0, B: 0, A: 255}
	// Transparent is fully transparent (#00000000).
	Transparent = Color{R: 0, G: 0, B: 0, A: 0}
)

// RGB returns an opaque Color.
func RGB(r, g, b uint8) Color {
	return Color{R: r, G: g, B: b, A: 255}
}

// RGBA returns a Color with explicit alpha.
func RGBA(r, g, b, a uint8) Color {
	return Color{R: r, G: g, B: b, A: a}
}

// NRGBA converts Color to stdlib color.NRGBA.
func (c Color) NRGBA() color.NRGBA {
	return color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A}
}

// Hex formats the color as #rrggbb (or #rrggbbaa when A < 255).
func (c Color) Hex() string {
	if c.A == 255 {
		return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
	}
	return fmt.Sprintf("#%02x%02x%02x%02x", c.R, c.G, c.B, c.A)
}

// QueryHex formats the color without a leading # for canonical URL parameters.
func (c Color) QueryHex() string {
	if c.A == 255 {
		return fmt.Sprintf("%02x%02x%02x", c.R, c.G, c.B)
	}
	return fmt.Sprintf("%02x%02x%02x%02x", c.R, c.G, c.B, c.A)
}

// String implements fmt.Stringer.
func (c Color) String() string {
	return c.Hex()
}

// ParseColor parses #rgb, #rgba, #rrggbb, #rrggbbaa (with or without leading #).
func ParseColor(value string) (Color, error) {
	hex := strings.TrimPrefix(strings.TrimSpace(value), "#")
	switch len(hex) {
	case 3:
		r, err := parseHexNibble(hex[0:1])
		if err != nil {
			return Color{}, err
		}
		g, err := parseHexNibble(hex[1:2])
		if err != nil {
			return Color{}, err
		}
		b, err := parseHexNibble(hex[2:3])
		if err != nil {
			return Color{}, err
		}
		return RGB(r*17, g*17, b*17), nil
	case 4:
		r, err := parseHexNibble(hex[0:1])
		if err != nil {
			return Color{}, err
		}
		g, err := parseHexNibble(hex[1:2])
		if err != nil {
			return Color{}, err
		}
		b, err := parseHexNibble(hex[2:3])
		if err != nil {
			return Color{}, err
		}
		a, err := parseHexNibble(hex[3:4])
		if err != nil {
			return Color{}, err
		}
		return RGBA(r*17, g*17, b*17, a*17), nil
	case 6:
		r, err := parseHexByte(hex[0:2])
		if err != nil {
			return Color{}, err
		}
		g, err := parseHexByte(hex[2:4])
		if err != nil {
			return Color{}, err
		}
		b, err := parseHexByte(hex[4:6])
		if err != nil {
			return Color{}, err
		}
		return RGB(r, g, b), nil
	case 8:
		r, err := parseHexByte(hex[0:2])
		if err != nil {
			return Color{}, err
		}
		g, err := parseHexByte(hex[2:4])
		if err != nil {
			return Color{}, err
		}
		b, err := parseHexByte(hex[4:6])
		if err != nil {
			return Color{}, err
		}
		a, err := parseHexByte(hex[6:8])
		if err != nil {
			return Color{}, err
		}
		return RGBA(r, g, b, a), nil
	default:
		return Color{}, newInvalidParamError(fmt.Sprintf("invalid hex color %q: expected 3, 4, 6, or 8 hex digits", value))
	}
}

func parseHexNibble(s string) (uint8, error) {
	v, err := strconv.ParseUint(s, 16, 8)
	if err != nil {
		return 0, newInvalidParamError(fmt.Sprintf("invalid hex digit %q", s))
	}
	return uint8(v), nil
}

func parseHexByte(s string) (uint8, error) {
	v, err := strconv.ParseUint(s, 16, 8)
	if err != nil {
		return 0, newInvalidParamError(fmt.Sprintf("invalid hex byte %q", s))
	}
	return uint8(v), nil
}

// Background specifies a fixed color or automatic dominant-color fill for contain/rotate.
type Background struct {
	Color    Color
	Dominant bool
}

// BackgroundColor creates a fixed-color Background.
func BackgroundColor(c Color) Background {
	return Background{Color: c}
}

// DominantBackground instructs contain/rotate to fill with the image's dominant color.
func DominantBackground() Background {
	return Background{Dominant: true}
}

// ParseBackground parses "dominant", "transparent", or a hex color.
func ParseBackground(s string) (Background, error) {
	trimmed := strings.TrimSpace(s)
	if strings.EqualFold(trimmed, "dominant") {
		return DominantBackground(), nil
	}
	if strings.EqualFold(trimmed, "transparent") {
		return BackgroundColor(Transparent), nil
	}
	c, err := ParseColor(trimmed)
	if err != nil {
		return Background{}, err
	}
	return BackgroundColor(c), nil
}

// String returns the canonical query representation ("dominant" or hex without #).
func (b Background) String() string {
	if b.Dominant {
		return "dominant"
	}
	return b.Color.QueryHex()
}

// Resolve evaluates the background color against img.
func (b Background) Resolve(img *stdimage.NRGBA) Color {
	if b.Dominant {
		return dominantColorNRGBA(img)
	}
	return b.Color
}

func dominantColorNRGBA(img *stdimage.NRGBA) Color {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return Black
	}

	total := uint64(w) * uint64(h)
	step := 1
	if total > 65536 {
		step = max(1, int(math.Ceil(math.Sqrt(float64(total)/65536.0))))
	}

	var rSum, gSum, bSum, wSum uint64
	for y := 0; y < h; y += step {
		row := img.Pix[y*img.Stride:]
		for x := 0; x < w; x += step {
			off := x * 4
			a := uint64(row[off+3])
			if a > 0 {
				rSum += uint64(row[off]) * a
				gSum += uint64(row[off+1]) * a
				bSum += uint64(row[off+2]) * a
				wSum += a
			}
		}
	}
	if wSum == 0 {
		return Black
	}
	return RGB(uint8(rSum/wSum), uint8(gSum/wSum), uint8(bSum/wSum))
}
