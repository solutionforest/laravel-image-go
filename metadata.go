package image

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"io"
)

// pngSignature is the 8-byte PNG file header.
var pngSignature = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}

// readICCProfile extracts an embedded ICC colour profile from JPEG (APP2 `ICC_PROFILE`), PNG
// (`iCCP`) or WebP (`ICCP`) bytes. Other formats return nil.
func readICCProfile(data []byte, format Format) []byte {
	switch format {
	case JPEG:
		return jpegICCProfile(data)
	case PNG:
		return pngICCProfile(data)
	case WebP:
		return webpICCProfile(data)
	default:
		return nil
	}
}

// jpegICCProfile reassembles the APP2 `ICC_PROFILE` segments (which may be split across 64 KiB
// chunks) in sequence order.
func jpegICCProfile(data []byte) []byte {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil
	}
	parts := make(map[byte][]byte)
	var total byte
	pos := 2
	for pos+4 <= len(data) {
		if data[pos] != 0xFF {
			break
		}
		marker := data[pos+1]
		if marker == 0xDA || marker == 0xD9 {
			break
		}
		// Standalone markers carry no length field.
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			pos += 2
			continue
		}
		segLen := int(binary.BigEndian.Uint16(data[pos+2 : pos+4]))
		if segLen < 2 || pos+2+segLen > len(data) {
			break
		}
		if marker == 0xE2 {
			seg := data[pos+4 : pos+2+segLen]
			if len(seg) >= 14 && bytes.HasPrefix(seg, []byte("ICC_PROFILE\x00")) {
				seq, chunks := seg[12], seg[13]
				total = chunks
				parts[seq] = append([]byte(nil), seg[14:]...)
			}
		}
		pos += 2 + segLen
	}
	if len(parts) == 0 || total == 0 {
		return nil
	}
	var out []byte
	for i := byte(1); i <= total; i++ {
		part, ok := parts[i]
		if !ok {
			return nil
		}
		out = append(out, part...)
	}
	return out
}

// pngICCProfile reads and inflates the `iCCP` chunk (keyword, NUL, method 0, zlib profile).
func pngICCProfile(data []byte) []byte {
	if len(data) < 8 || !bytes.Equal(data[:8], pngSignature) {
		return nil
	}
	pos := 8
	for pos+8 <= len(data) {
		length := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		chunkType := string(data[pos+4 : pos+8])
		if length < 0 || pos+12+length > len(data) {
			return nil
		}
		payload := data[pos+8 : pos+8+length]
		if chunkType == "iCCP" {
			nul := bytes.IndexByte(payload, 0)
			if nul < 0 || nul+2 > len(payload) || payload[nul+1] != 0 {
				return nil
			}
			zr, err := zlib.NewReader(bytes.NewReader(payload[nul+2:]))
			if err != nil {
				return nil
			}
			out, err := io.ReadAll(zr)
			if err != nil {
				return nil
			}
			if closeErr := zr.Close(); closeErr != nil {
				return nil
			}
			return out
		}
		if chunkType == "IDAT" || chunkType == "IEND" {
			break
		}
		pos += 12 + length
	}
	return nil
}

// webpICCProfile returns the raw `ICCP` chunk payload.
func webpICCProfile(data []byte) []byte {
	if len(data) < 12 || !bytes.Equal(data[:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
		return nil
	}
	pos := 12
	for pos+8 <= len(data) {
		fourcc := string(data[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		start := pos + 8
		if size < 0 || start+size > len(data) {
			break
		}
		if fourcc == "ICCP" {
			return append([]byte(nil), data[start:start+size]...)
		}
		pos = start + size + (size & 1)
	}
	return nil
}

// embedICC writes the ICC profile into encoded image bytes when the format supports it. It is a
// no-op for unsupported formats and for malformed input.
func embedICC(data []byte, format Format, icc []byte) []byte {
	if len(icc) == 0 {
		return data
	}
	switch format {
	case JPEG:
		return embedJPEGICC(data, icc)
	case PNG:
		return embedPNGICC(data, icc)
	case WebP:
		return embedWebPICC(data, icc)
	default:
		return data
	}
}

// maxJPEGICCPart is the largest profile fragment that fits in one APP2 segment (65535 - 2 length
// - 12 `ICC_PROFILE\0` - 2 sequence/total bytes).
const maxJPEGICCPart = 65519

func embedJPEGICC(jpeg, icc []byte) []byte {
	if len(jpeg) < 2 || jpeg[0] != 0xFF || jpeg[1] != 0xD8 {
		return jpeg
	}
	total := (len(icc) + maxJPEGICCPart - 1) / maxJPEGICCPart
	if total == 0 || total > 255 {
		return jpeg
	}
	out := make([]byte, 0, len(jpeg)+len(icc)+total*18)
	out = append(out, jpeg[:2]...)
	for i := range total {
		start := i * maxJPEGICCPart
		end := min(start+maxJPEGICCPart, len(icc))
		part := icc[start:end]
		segLen := 2 + 12 + 2 + len(part)
		out = append(out, 0xFF, 0xE2, byte(segLen>>8), byte(segLen))
		out = append(out, []byte("ICC_PROFILE\x00")...)
		out = append(out, byte(i+1), byte(total))
		out = append(out, part...)
	}
	out = append(out, jpeg[2:]...)
	return out
}

func embedPNGICC(png, icc []byte) []byte {
	if len(png) < 8 || !bytes.Equal(png[:8], pngSignature) {
		return png
	}
	// Insert after the IHDR chunk (always the first chunk).
	ihdrLen := int(binary.BigEndian.Uint32(png[8:12]))
	insertAt := 8 + 12 + ihdrLen
	if insertAt > len(png) {
		return png
	}
	var profile bytes.Buffer
	zw := zlib.NewWriter(&profile)
	if _, err := zw.Write(icc); err != nil {
		return png
	}
	if err := zw.Close(); err != nil {
		return png
	}
	payload := append([]byte("ICC Profile\x00"), 0)
	payload = append(payload, profile.Bytes()...)

	chunk := make([]byte, 0, 12+len(payload))
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(payload)))
	chunk = append(chunk, length[:]...)
	chunk = append(chunk, []byte("iCCP")...)
	chunk = append(chunk, payload...)
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("iCCP"))
	_, _ = crc.Write(payload)
	var sum [4]byte
	binary.BigEndian.PutUint32(sum[:], crc.Sum32())
	chunk = append(chunk, sum[:]...)

	out := make([]byte, 0, len(png)+len(chunk))
	out = append(out, png[:insertAt]...)
	out = append(out, chunk...)
	out = append(out, png[insertAt:]...)
	return out
}

// riffChunk is one WebP RIFF chunk (fourcc + payload).
type riffChunk struct {
	fourcc  [4]byte
	payload []byte
}

func embedWebPICC(webp, icc []byte) []byte {
	if len(webp) < 12 || !bytes.Equal(webp[:4], []byte("RIFF")) || !bytes.Equal(webp[8:12], []byte("WEBP")) {
		return webp
	}
	chunks, ok := parseRIFFChunks(webp)
	if !ok {
		return webp
	}
	var flags byte
	var width, height int
	kept := make([]riffChunk, 0, len(chunks))
	for _, chunk := range chunks {
		switch string(chunk.fourcc[:]) {
		case "VP8X":
			if len(chunk.payload) >= 10 {
				flags = chunk.payload[0]
				width = int(readU24(chunk.payload[4:7])) + 1
				height = int(readU24(chunk.payload[7:10])) + 1
			}
			// Re-emit below with the ICC flag set; drop the original.
		case "ICCP":
			// Drop any existing profile; a new one is written below.
		default:
			kept = append(kept, chunk)
		}
	}
	if width == 0 || height == 0 {
		width, height = webpCanvas(chunks)
	}
	if width <= 0 || height <= 0 {
		return webp
	}
	flags |= 0x20 // ICC profile present
	if webpHasAlpha(chunks) {
		flags |= 0x10 // now that VP8X wraps the image, advertise alpha
	}

	vp8x := make([]byte, 10)
	vp8x[0] = flags
	putU24(vp8x[4:7], uint32(width-1))
	putU24(vp8x[7:10], uint32(height-1))

	out := make([]byte, 0, len(webp)+len(icc)+30)
	out = append(out, []byte("RIFF")...)
	var size [4]byte
	out = append(out, size[:]...)
	out = append(out, []byte("WEBP")...)
	out = appendRIFFChunk(out, [4]byte{'V', 'P', '8', 'X'}, vp8x)
	out = appendRIFFChunk(out, [4]byte{'I', 'C', 'C', 'P'}, icc)
	for _, chunk := range kept {
		out = appendRIFFChunk(out, chunk.fourcc, chunk.payload)
	}
	if len(out) >= 8 {
		binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)-8))
	}
	return out
}

func parseRIFFChunks(data []byte) ([]riffChunk, bool) {
	pos := 12
	chunks := make([]riffChunk, 0, 4)
	for pos+8 <= len(data) {
		var fourcc [4]byte
		copy(fourcc[:], data[pos:pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		start := pos + 8
		if size < 0 || start+size > len(data) {
			return nil, false
		}
		chunks = append(chunks, riffChunk{fourcc: fourcc, payload: data[start : start+size]})
		pos = start + size + (size & 1)
	}
	return chunks, true
}

func appendRIFFChunk(dst []byte, fourcc [4]byte, payload []byte) []byte {
	dst = append(dst, fourcc[:]...)
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(len(payload)))
	dst = append(dst, size[:]...)
	dst = append(dst, payload...)
	if len(payload)&1 == 1 {
		dst = append(dst, 0)
	}
	return dst
}

// webpHasAlpha reports whether the image carries an alpha channel (an `ALPH` chunk or the VP8L
// alpha bit), so a promoted VP8X advertises it to decoders.
func webpHasAlpha(chunks []riffChunk) bool {
	for _, chunk := range chunks {
		switch string(chunk.fourcc[:]) {
		case "ALPH":
			return true
		case "VP8L":
			if len(chunk.payload) >= 5 && chunk.payload[0] == 0x2F {
				bits := binary.LittleEndian.Uint32(chunk.payload[1:5])
				if (bits>>28)&1 == 1 {
					return true
				}
			}
		}
	}
	return false
}

// sanitizeAnimatedWebP strips EXIF/XMP chunks (always) and the ICC profile (stripICC), updating
// VP8X flags and the RIFF size. Non-WebP input is returned unchanged.
func sanitizeAnimatedWebP(data []byte, stripICC bool) ([]byte, bool) {
	// Fail closed: a container we cannot fully parse may hide EXIF/XMP we cannot remove, so the
	// caller must not serve the original bytes.
	if len(data) < 12 || !bytes.Equal(data[:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
		return nil, false
	}
	chunks, ok := parseRIFFChunks(data)
	if !ok {
		return nil, false
	}
	hasMetadata := false
	hasICC := false
	for _, chunk := range chunks {
		switch string(chunk.fourcc[:]) {
		case "EXIF", "XMP ":
			hasMetadata = true
		case "ICCP":
			hasICC = true
		}
	}
	if !hasMetadata && (!stripICC || !hasICC) {
		return data, true
	}
	out := make([]byte, 0, len(data))
	out = append(out, []byte("RIFF\x00\x00\x00\x00WEBP")...)
	for _, chunk := range chunks {
		switch string(chunk.fourcc[:]) {
		case "EXIF", "XMP ":
			continue
		case "ICCP":
			if stripICC {
				continue
			}
			out = appendRIFFChunk(out, chunk.fourcc, chunk.payload)
		case "VP8X":
			patched := append([]byte(nil), chunk.payload...)
			if len(patched) > 0 {
				patched[0] &^= 0x08 // EXIF
				patched[0] &^= 0x04 // XMP
				if stripICC {
					patched[0] &^= 0x20 // ICC
				}
			}
			out = appendRIFFChunk(out, chunk.fourcc, patched)
		default:
			out = appendRIFFChunk(out, chunk.fourcc, chunk.payload)
		}
	}
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)-8))
	return out, true
}

// webpCanvas derives canvas dimensions from a VP8L or VP8 image chunk.
func webpCanvas(chunks []riffChunk) (width, height int) {
	for _, chunk := range chunks {
		switch string(chunk.fourcc[:]) {
		case "VP8L":
			if len(chunk.payload) >= 5 && chunk.payload[0] == 0x2F {
				bits := binary.LittleEndian.Uint32(chunk.payload[1:5])
				return int(bits&0x3FFF) + 1, int((bits>>14)&0x3FFF) + 1
			}
		case "VP8 ":
			if len(chunk.payload) >= 10 && chunk.payload[3] == 0x9D && chunk.payload[4] == 0x01 && chunk.payload[5] == 0x2A {
				w := int(binary.LittleEndian.Uint16(chunk.payload[6:8]) & 0x3FFF)
				h := int(binary.LittleEndian.Uint16(chunk.payload[8:10]) & 0x3FFF)
				return w, h
			}
		}
	}
	return 0, 0
}

func putU24(dst []byte, v uint32) {
	dst[0] = byte(v)
	dst[1] = byte(v >> 8)
	dst[2] = byte(v >> 16)
}

// spliceMetadata copies preserved metadata segments from source into encoded output.
// JPEG: APP1 XMP/EXIF, APP11 (JUMBF/C2PA) and APP13 (IPTC) segments are copied after SOI;
// "copyright" excludes full EXIF and keeps XMP/APP11/APP13. PNG: text/eXIf/caBX chunks are
// copied before IEND. Other formats reject keep/copyright with ErrUnsupportedFormat.
func spliceMetadata(source, encoded []byte, format Format, mode string) ([]byte, error) {
	if mode == "" {
		return encoded, nil
	}
	switch format {
	case JPEG:
		return spliceJPEGMetadata(source, encoded, mode)
	case PNG:
		return splicePNGMetadata(source, encoded)
	default:
		return nil, newUnsupportedFormatError("metadata=keep/copyright is supported for JPEG and PNG output only")
	}
}

func jpegMetadataSegments(source []byte) [][]byte {
	var out [][]byte
	if len(source) < 4 || source[0] != 0xFF || source[1] != 0xD8 {
		return out
	}
	pos := 2
	for pos+4 <= len(source) {
		if source[pos] != 0xFF {
			break
		}
		marker := source[pos+1]
		if marker == 0xDA || marker == 0xD9 {
			break
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			pos += 2
			continue
		}
		segLen := int(binary.BigEndian.Uint16(source[pos+2 : pos+4]))
		if segLen < 2 || pos+2+segLen > len(source) {
			break
		}
		payload := source[pos+4 : pos+2+segLen]
		keep := marker == 0xEB || marker == 0xED ||
			(marker == 0xE1 && (bytes.HasPrefix(payload, []byte("http://ns.adobe.com/xap/1.0/")) ||
				bytes.HasPrefix(payload, []byte("http://ns.adobe.com/xmp/extension/"))))
		if keep {
			out = append(out, append([]byte(nil), source[pos:pos+2+segLen]...))
		}
		pos += 2 + segLen
	}
	return out
}

func sourceEXIFSegment(source []byte) []byte {
	if len(source) < 4 || source[0] != 0xFF || source[1] != 0xD8 {
		return nil
	}
	pos := 2
	for pos+4 <= len(source) {
		if source[pos] != 0xFF {
			return nil
		}
		marker := source[pos+1]
		if marker == 0xDA || marker == 0xD9 {
			return nil
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			pos += 2
			continue
		}
		segLen := int(binary.BigEndian.Uint16(source[pos+2 : pos+4]))
		if segLen < 2 || pos+2+segLen > len(source) {
			return nil
		}
		if marker == 0xE1 && bytes.HasPrefix(source[pos+4:], []byte("Exif\x00\x00")) {
			return append([]byte(nil), source[pos:pos+2+segLen]...)
		}
		pos += 2 + segLen
	}
	return nil
}

func spliceJPEGMetadata(source, encoded []byte, mode string) ([]byte, error) {
	if len(encoded) < 2 || encoded[0] != 0xFF || encoded[1] != 0xD8 {
		return nil, newEncodeError("encoded JPEG is missing SOI")
	}
	segments := jpegMetadataSegments(source)
	if mode == "keep" {
		if exif := sourceEXIFSegment(source); exif != nil {
			segments = append([][]byte{exif}, segments...)
		}
	}
	total := len(encoded)
	for _, seg := range segments {
		total += len(seg)
	}
	out := make([]byte, 0, total)
	out = append(out, encoded[:2]...)
	for _, seg := range segments {
		out = append(out, seg...)
	}
	out = append(out, encoded[2:]...)
	return out, nil
}

func splicePNGMetadata(source, encoded []byte) ([]byte, error) {
	pngSig := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	iend := []byte{0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xAE, 0x42, 0x60, 0x82}
	if len(source) < 8 || !bytes.Equal(source[:8], pngSig) || len(encoded) < 12 {
		return nil, newEncodeError("encoded or source PNG is malformed")
	}
	if !bytes.HasSuffix(encoded, iend) {
		return nil, newEncodeError("encoded PNG is missing IEND")
	}
	var chunks []byte
	pos := 8
	for pos+12 <= len(source) {
		length := int(binary.BigEndian.Uint32(source[pos : pos+4]))
		if length < 0 || pos+12+length > len(source) {
			return nil, newEncodeError("malformed source PNG chunk")
		}
		kind := string(source[pos+4 : pos+8])
		switch kind {
		case "tEXt", "iTXt", "zTXt", "eXIf", "caBX":
			chunks = append(chunks, source[pos:pos+12+length]...)
		}
		pos += 12 + length
	}
	iendStart := len(encoded) - 12
	out := make([]byte, 0, len(encoded)+len(chunks))
	out = append(out, encoded[:iendStart]...)
	out = append(out, chunks...)
	out = append(out, encoded[iendStart:]...)
	return out, nil
}
