package btdby4

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"strings"
)

// CountImageSize returns visual tokens for a W×H image (1568px fit, 28px tiles).
func CountImageSize(width, height int) int {
	w, h := resizeFit(width, height, 1568, 1568)
	if w <= 0 || h <= 0 {
		return 0
	}
	return int(ceilDiv64(int64(w), 28) * ceilDiv64(int64(h), 28))
}

// CountImageBytes decodes image headers (PNG/JPEG/GIF/WebP/BMP) and counts
// visual tokens; returns 0 if undecodable.
func CountImageBytes(b []byte) int {
	w, h, ok := dimsOfBytes(b)
	if !ok {
		return 0
	}
	return CountImageSize(w, h)
}

// CountImageBase64 strips an optional data: prefix, decodes only the image
// header (PNG/JPEG/GIF/WebP/BMP), and counts visual tokens; returns 0 on error.
func CountImageBase64(s string) int {
	w, h, ok := dimsOfBase64(s)
	if !ok {
		return 0
	}
	return CountImageSize(w, h)
}

func dimsOfBytes(b []byte) (int, int, bool) {
	if len(b) == 0 {
		return 0, 0, false
	}
	if w, h, ok := dimsOfHeaderBytes(b); ok {
		return w, h, true
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

// dimsOfHeaderBytes parses fixed-offset image headers (PNG, GIF, WebP, BMP)
// directly from the leading bytes without allocating or reading pixel data.
func dimsOfHeaderBytes(b []byte) (int, int, bool) {
	// PNG: 8-byte signature + 13-byte IHDR chunk (width/height at bytes 16..24).
	if len(b) >= 24 &&
		b[0] == 0x89 && b[1] == 'P' && b[2] == 'N' && b[3] == 'G' &&
		b[4] == '\r' && b[5] == '\n' && b[6] == 0x1a && b[7] == '\n' &&
		binary.BigEndian.Uint32(b[8:12]) == 13 &&
		b[12] == 'I' && b[13] == 'H' && b[14] == 'D' && b[15] == 'R' {
		w := int(binary.BigEndian.Uint32(b[16:20]))
		h := int(binary.BigEndian.Uint32(b[20:24]))
		if w > 0 && h > 0 {
			return w, h, true
		}
		return 0, 0, false
	}
	// GIF87a / GIF89a: width/height at bytes 6..10.
	if len(b) >= 10 &&
		b[0] == 'G' && b[1] == 'I' && b[2] == 'F' && b[3] == '8' &&
		(b[4] == '7' || b[4] == '9') && b[5] == 'a' {
		w := int(binary.LittleEndian.Uint16(b[6:8]))
		h := int(binary.LittleEndian.Uint16(b[8:10]))
		if w > 0 && h > 0 {
			return w, h, true
		}
		return 0, 0, false
	}
	// WebP: RIFF....WEBP followed by VP8 , VP8L, or VP8X chunk.
	if len(b) >= 25 &&
		b[0] == 'R' && b[1] == 'I' && b[2] == 'F' && b[3] == 'F' &&
		b[8] == 'W' && b[9] == 'E' && b[10] == 'B' && b[11] == 'P' {
		switch {
		case len(b) >= 30 && b[12] == 'V' && b[13] == 'P' && b[14] == '8' && b[15] == ' ':
			// Lossy VP8 bitstream: keyframe bit 0 == 0, start code 0x9d 0x01 0x2a at offset 23.
			if b[20]&1 == 0 && b[23] == 0x9d && b[24] == 0x01 && b[25] == 0x2a {
				w := int(binary.LittleEndian.Uint16(b[26:28]) & 0x3FFF)
				h := int(binary.LittleEndian.Uint16(b[28:30]) & 0x3FFF)
				if w > 0 && h > 0 {
					return w, h, true
				}
			}
		case b[12] == 'V' && b[13] == 'P' && b[14] == '8' && b[15] == 'L':
			// Lossless VP8L bitstream: signature byte 0x2f at offset 20.
			if b[20] == 0x2f {
				bits := binary.LittleEndian.Uint32(b[21:25])
				w := int(bits&0x3FFF) + 1
				h := int((bits>>14)&0x3FFF) + 1
				if w > 0 && h > 0 {
					return w, h, true
				}
			}
		case len(b) >= 30 && b[12] == 'V' && b[13] == 'P' && b[14] == '8' && b[15] == 'X':
			// Extended VP8X header (RFC 9649 §2.7): chunk size MUST be 10,
			// reserved flag bits (0, 6, 7) and bytes 21..23 MUST be 0,
			// followed by 24-bit (width-1) at 24..27 and (height-1) at 27..30.
			if binary.LittleEndian.Uint32(b[16:20]) == 10 &&
				b[20]&0xc1 == 0 && b[21] == 0 && b[22] == 0 && b[23] == 0 {
				w := 1 + (int(b[24]) | int(b[25])<<8 | int(b[26])<<16)
				h := 1 + (int(b[27]) | int(b[28])<<8 | int(b[29])<<16)
				if w > 0 && h > 0 {
					return w, h, true
				}
			}
		}
		return 0, 0, false
	}
	// BMP: "BM" + standard DIB header (CORE=12, INFO=40, V2=52, V3=56, OS2V2=64, V4=108, V5=124).
	if len(b) >= 26 && b[0] == 'B' && b[1] == 'M' {
		dibSize := binary.LittleEndian.Uint32(b[14:18])
		if dibSize == 12 {
			w := int(binary.LittleEndian.Uint16(b[18:20]))
			h := int(binary.LittleEndian.Uint16(b[20:22]))
			if w > 0 && h > 0 {
				return w, h, true
			}
		} else if dibSize == 40 || dibSize == 52 || dibSize == 56 || dibSize == 64 || dibSize == 108 || dibSize == 124 {
			w := int(int32(binary.LittleEndian.Uint32(b[18:22])))
			h := int(int32(binary.LittleEndian.Uint32(b[22:26])))
			if h < 0 {
				h = -h
			}
			if w > 0 && h > 0 {
				return w, h, true
			}
		}
		return 0, 0, false
	}
	return 0, 0, false
}

// dimsOfBase64 reads image dimensions from a base64 payload (with optional
// data: URI prefix) without decoding megabytes of pixel data. Supports
// standard, URL-safe, and unpadded base64.
func dimsOfBase64(s string) (int, int, bool) {
	prefixLen := len(s)
	if prefixLen > 256 {
		prefixLen = 256
	}
	if i := strings.IndexByte(s[:prefixLen], ','); i >= 0 {
		s = s[i+1:]
	}
	s = trimASCIIWhitespace(s)
	if len(s) < 4 {
		return 0, 0, false
	}

	// Collect up to 64 non-whitespace base64 characters from the head (up to 48
	// raw bytes — enough for PNG, GIF, WebP, and BMP headers with zero heap
	// allocation). Also sniff URL-safe alphabet (-/_).
	var headSrc [64]byte
	hn := 0
	isURL := false
	for i := 0; i < len(s) && hn < len(headSrc); i++ {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		if c == '=' {
			break
		}
		if c == '-' || c == '_' {
			isURL = true
		}
		headSrc[hn] = c
		hn++
	}
	if hn < 4 {
		return 0, 0, false
	}
	// Trim trailing single dangling base64 char if we stopped at the 64-byte cap.
	if hn%4 == 1 {
		hn--
	}
	rawEnc := base64.RawStdEncoding
	if isURL {
		rawEnc = base64.RawURLEncoding
	}
	var headRaw [48]byte
	dn, err := rawEnc.Decode(headRaw[:], headSrc[:hn])
	if err != nil {
		// Retry with the opposite alphabet if -/_ appeared after byte 64 or mixed.
		altEnc := base64.RawURLEncoding
		if isURL {
			altEnc = base64.RawStdEncoding
		}
		dn, err = altEnc.Decode(headRaw[:], headSrc[:hn])
		if err != nil {
			return 0, 0, false
		}
		rawEnc = altEnc
	}
	if w, h, ok := dimsOfHeaderBytes(headRaw[:dn]); ok {
		return w, h, true
	}

	// Variable-offset formats (notably JPEG, whose SOF marker can follow
	// EXIF/ICC metadata): stream-decode up to 512KB of header bytes directly
	// into image.DecodeConfig so megabyte images never allocate full buffers.
	const maxHeaderBytes = 512 * 1024
	r := &b64CleanReader{s: s}
	cfg, _, err := image.DecodeConfig(io.LimitReader(base64.NewDecoder(rawEnc, r), maxHeaderBytes))
	if err != nil {
		// Retry with the opposite base64 alphabet in case -/_ or +/ appeared past the head probe.
		altEnc := base64.RawURLEncoding
		if rawEnc == base64.RawURLEncoding {
			altEnc = base64.RawStdEncoding
		}
		r2 := &b64CleanReader{s: s}
		cfg, _, err = image.DecodeConfig(io.LimitReader(base64.NewDecoder(altEnc, r2), maxHeaderBytes))
	}
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

// b64CleanReader streams base64 characters from a string while skipping ASCII
// whitespace and stopping cleanly at '=' padding so RawStd/RawURL decoders
// accept padded, unpadded, and line-wrapped base64 without copying.
type b64CleanReader struct {
	s   string
	pos int
}

func (r *b64CleanReader) Read(p []byte) (int, error) {
	n := 0
	for r.pos < len(r.s) && n < len(p) {
		c := r.s[r.pos]
		r.pos++
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		if c == '=' {
			r.pos = len(r.s)
			break
		}
		p[n] = c
		n++
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

func trimASCIIWhitespace(s string) string {
	start := 0
	for start < len(s) && (s[start] == ' ' || s[start] == '\t' || s[start] == '\r' || s[start] == '\n') {
		start++
	}
	end := len(s)
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\r' || s[end-1] == '\n') {
		end--
	}
	return s[start:end]
}

func visualTokens64(w, h int64) int64 {
	return ceilDiv64(w, 28) * ceilDiv64(h, 28)
}

func fitsResize64(w, h, maxEdge, maxTokens int64) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	cw := ceilDiv64(w, 28)
	ch := ceilDiv64(h, 28)
	if cw*28 > maxEdge || ch*28 > maxEdge {
		return false
	}
	return cw*ch <= maxTokens
}

func resizeFit(w, h, maxEdge, maxTokens int) (int, int) {
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	if fitsResize64(int64(w), int64(h), int64(maxEdge), int64(maxTokens)) {
		return w, h
	}
	if h > w {
		rw, rh := resizeFit(h, w, maxEdge, maxTokens)
		return rh, rw
	}
	aspect := float64(w) / float64(h)
	// Any fitting width satisfies ceilDiv(w, 28)*28 <= maxEdge => w <= maxEdge.
	hi := w
	if hi > maxEdge+1 {
		hi = maxEdge + 1
	}
	lo := 1
	for lo+1 < hi {
		mid := lo + (hi-lo)/2
		mh := imax(int(math.Round(float64(mid)/aspect)), 1)
		if fitsResize64(int64(mid), int64(mh), int64(maxEdge), int64(maxTokens)) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo, imax(int(math.Round(float64(lo)/aspect)), 1)
}

func imax(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func ceilDiv64(a, b int64) int64 { return (a + b - 1) / b }
