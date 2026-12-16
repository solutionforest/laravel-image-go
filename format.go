package image

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// Format identifies a raster image format.
type Format string

const (
	// JPEG image format (image/jpeg, .jpg).
	JPEG Format = "jpg"
	// PNG image format (image/png, .png).
	PNG Format = "png"
	// WebP image format (image/webp, .webp).
	WebP Format = "webp"
	// AVIF image format (image/avif, .avif).
	AVIF Format = "avif"
	// GIF image format (image/gif, .gif).
	GIF Format = "gif"
	// BMP image format (image/bmp, .bmp).
	BMP Format = "bmp"
	// TIFF image format (image/tiff, .tiff).
	TIFF Format = "tiff"
)

// OutputFormat represents a URL fm= preference: either FormatAuto or a concrete Format.
type OutputFormat string

const (
	// FormatAuto negotiates AVIF, then WebP (or fallback) from the request's Accept header.
	FormatAuto OutputFormat = "auto"
)

// Extension returns the canonical file extension without a leading dot.
func (f Format) Extension() string {
	return string(f)
}

// MimeType returns the HTTP Content-Type for f.
func (f Format) MimeType() string {
	switch f {
	case JPEG:
		return "image/jpeg"
	case PNG:
		return "image/png"
	case WebP:
		return "image/webp"
	case AVIF:
		return "image/avif"
	case GIF:
		return "image/gif"
	case BMP:
		return "image/bmp"
	case TIFF:
		return "image/tiff"
	default:
		return "application/octet-stream"
	}
}

// ParseFormat parses a format name or file extension.
func ParseFormat(s string) (Format, error) {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), ".")) {
	case "jpg", "jpeg", "jpe", "jfif":
		return JPEG, nil
	case "png":
		return PNG, nil
	case "webp":
		return WebP, nil
	case "avif":
		return AVIF, nil
	case "gif":
		return GIF, nil
	case "bmp":
		return BMP, nil
	case "tif", "tiff":
		return TIFF, nil
	default:
		return "", newInvalidParamError(fmt.Sprintf("format must be jpg, png, webp, avif, gif, bmp, or tiff, not %q", s))
	}
}

// FormatFromPath infers a Format from a path's extension.
func FormatFromPath(path string) (Format, bool) {
	ext := filepath.Ext(path)
	if ext == "" {
		return "", false
	}
	f, err := ParseFormat(ext)
	return f, err == nil
}

// ParseOutputFormat parses "auto" or any concrete Format name.
func ParseOutputFormat(s string) (OutputFormat, error) {
	trimmed := strings.TrimSpace(s)
	if strings.EqualFold(trimmed, "auto") {
		return FormatAuto, nil
	}
	f, err := ParseFormat(trimmed)
	if err != nil {
		return "", err
	}
	return OutputFormat(f), nil
}

// Resolve picks a concrete Format given an HTTP Accept header and fallback.
// In the default pure-Go driver, FormatAuto negotiates AVIF, then WebP, falling back otherwise.
func (o OutputFormat) Resolve(accept string, fallback Format) Format {
	if o == "" {
		return fallback
	}
	if o != FormatAuto {
		return Format(o)
	}
	return NegotiateAccept(accept, fallback)
}

// NegotiateAccept inspects an HTTP Accept header and selects the best modern format.
// It prefers AVIF over WebP (matching the Rust sibling), ignoring entries weighted q=0, and
// falls back otherwise.
func NegotiateAccept(accept string, fallback Format) Format {
	if accept == "" {
		return fallback
	}
	acceptsAvif := false
	acceptsWebP := false
	for entry := range strings.SplitSeq(accept, ",") {
		parts := strings.Split(entry, ";")
		media := strings.TrimSpace(parts[0])
		zeroQ := false
		for _, param := range parts[1:] {
			p := strings.TrimSpace(param)
			if qStr, ok := cutQParam(p); ok {
				if q, err := strconv.ParseFloat(qStr, 64); err == nil && q <= 0 {
					zeroQ = true
				}
			}
		}
		if zeroQ {
			continue
		}
		switch {
		case strings.EqualFold(media, "image/avif"):
			acceptsAvif = true
		case strings.EqualFold(media, "image/webp"):
			acceptsWebP = true
		}
	}
	switch {
	case acceptsAvif:
		return AVIF
	case acceptsWebP:
		return WebP
	default:
		return fallback
	}
}

// NegotiateAcceptWithICC negotiates like NegotiateAccept, then avoids AVIF when the source carries
// a non-sRGB ICC profile and profiles are being kept (the AVIF encoders cannot embed ICC).
//
// AVIF falls back to WebP when the client accepts it, otherwise to fallback (never AVIF, which
// would keep dropping the profile).
func NegotiateAcceptWithICC(accept string, fallback Format, sourceICC SourceICC, keepICC bool) Format {
	return applyICCFallback(NegotiateAccept(accept, fallback), accept, fallback, sourceICC, keepICC)
}

// applyICCFallback applies the ICC-safety fallback to an already resolved format.
func applyICCFallback(selected Format, accept string, fallback Format, sourceICC SourceICC, keepICC bool) Format {
	if selected != AVIF || !keepICC || sourceICC != SourceICCNonSRGB {
		return selected
	}
	if acceptsMedia(accept, "image/webp") {
		return WebP
	}
	if fallback != AVIF {
		return fallback
	}
	return WebP
}

// acceptsMedia reports whether mime appears in an Accept header with a non-zero quality weight.
func acceptsMedia(accept, mime string) bool {
	for entry := range strings.SplitSeq(accept, ",") {
		parts := strings.Split(entry, ";")
		if !strings.EqualFold(strings.TrimSpace(parts[0]), mime) {
			continue
		}
		zeroQ := false
		for _, param := range parts[1:] {
			if qStr, ok := cutQParam(strings.TrimSpace(param)); ok {
				if q, err := strconv.ParseFloat(qStr, 64); err == nil && q <= 0 {
					zeroQ = true
				}
			}
		}
		if !zeroQ {
			return true
		}
	}
	return false
}

func cutQParam(param string) (string, bool) {
	if len(param) >= 2 && (param[0] == 'q' || param[0] == 'Q') && param[1] == '=' {
		return strings.TrimSpace(param[2:]), true
	}
	return "", false
}
