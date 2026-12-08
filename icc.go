package image

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"
)

// SourceICC classifies a source image's embedded ICC colour profile.
type SourceICC int

const (
	// SourceICCNone means the source has no ICC profile (assumed sRGB).
	SourceICCNone SourceICC = iota
	// SourceICCSRGB means the source carries an sRGB profile.
	SourceICCSRGB
	// SourceICCNonSRGB means the source carries a non-sRGB profile (Display P3, Adobe RGB, ...).
	SourceICCNonSRGB
)

// ParseSourceICC parses "none", "srgb", or "non_srgb".
func ParseSourceICC(s string) (SourceICC, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none":
		return SourceICCNone, nil
	case "srgb":
		return SourceICCSRGB, nil
	case "non_srgb":
		return SourceICCNonSRGB, nil
	default:
		return SourceICCNone, newInvalidParamError(fmt.Sprintf("unknown source_icc %q", s))
	}
}

// ClassifyICC classifies an embedded ICC profile: a `desc`/`mluc` description containing `sRGB`
// is sRGB, an absent profile is SourceICCNone, and anything else is SourceICCNonSRGB.
func ClassifyICC(profile []byte) SourceICC {
	if len(profile) == 0 {
		return SourceICCNone
	}
	if strings.Contains(strings.ToLower(ICCDescription(profile)), "srgb") {
		return SourceICCSRGB
	}
	return SourceICCNonSRGB
}

// readSourceICC sniffs the source format from headers and classifies its embedded profile.
func readSourceICC(data []byte) SourceICC {
	_, _, format, err := PureGoDriver{}.Dimensions(data)
	if err != nil {
		return SourceICCNone
	}
	return ClassifyICC(readICCProfile(data, format))
}

// ICCDescription parses the human-readable description from an ICC profile's `desc` or `mluc` tag.
func ICCDescription(profile []byte) string {
	if len(profile) < 132 {
		return ""
	}
	count := int(binary.BigEndian.Uint32(profile[128:132]))
	for i := range count {
		entry := 132 + i*12
		if entry+12 > len(profile) {
			return ""
		}
		if string(profile[entry:entry+4]) != "desc" {
			continue
		}
		offset := int(binary.BigEndian.Uint32(profile[entry+4 : entry+8]))
		size := int(binary.BigEndian.Uint32(profile[entry+8 : entry+12]))
		if offset < 0 || offset >= len(profile) {
			continue
		}
		end := min(offset+size, len(profile))
		if text := parseICCTag(profile[offset:end]); text != "" {
			return text
		}
	}
	return ""
}

func parseICCTag(tag []byte) string {
	if len(tag) < 4 {
		return ""
	}
	switch string(tag[0:4]) {
	case "desc":
		if len(tag) < 12 {
			return ""
		}
		length := int(binary.BigEndian.Uint32(tag[8:12]))
		start := 12
		end := start + length
		if start >= len(tag) {
			return ""
		}
		if end > len(tag) {
			end = len(tag)
		}
		return strings.TrimRight(string(tag[start:end]), "\x00")
	case "mluc":
		if len(tag) < 16 {
			return ""
		}
		records := int(binary.BigEndian.Uint32(tag[8:12]))
		recordSize := int(binary.BigEndian.Uint32(tag[12:16]))
		if recordSize < 12 {
			return ""
		}
		for r := range records {
			base := 16 + r*recordSize
			if base+recordSize > len(tag) {
				return ""
			}
			record := tag[base : base+recordSize]
			length := int(binary.BigEndian.Uint32(record[4:8]))
			offset := int(binary.BigEndian.Uint32(record[8:12]))
			if offset < 0 || offset >= len(tag) || length%2 != 0 {
				continue
			}
			end := min(offset+length, len(tag))
			units := make([]uint16, 0, length/2)
			for j := offset; j+1 < end; j += 2 {
				units = append(units, binary.BigEndian.Uint16(tag[j:j+2]))
			}
			return string(utf16.Decode(units))
		}
	}
	return ""
}
