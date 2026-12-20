package kernel

import "strings"

const lowerHex = "0123456789abcdef"

func hexNibble(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

// HexEncode encodes bytes as lowercase hexadecimal.
func HexEncode(src []byte) string {
	var b strings.Builder
	b.Grow(len(src) * 2)
	for _, v := range src {
		b.WriteByte(lowerHex[v>>4])
		b.WriteByte(lowerHex[v&0x0f])
	}
	return b.String()
}

// HexDecodeInto decodes s (case-insensitive ASCII hex) into dst, returning false
// if s does not have exact length 2*len(dst) or contains any non-hex byte.
func HexDecodeInto(s string, dst []byte) bool {
	if len(s) != len(dst)*2 {
		return false
	}
	for i := range dst {
		hi, okHi := hexNibble(s[2*i])
		lo, okLo := hexNibble(s[2*i+1])
		if !okHi || !okLo {
			return false
		}
		dst[i] = (hi << 4) | lo
	}
	return true
}

// HexDecode16 decodes a 32-character ASCII hex string into 16 bytes.
func HexDecode16(s string) ([16]byte, bool) {
	var out [16]byte
	if !HexDecodeInto(s, out[:]) {
		return [16]byte{}, false
	}
	return out, true
}

// HexDecode32 decodes a 64-character ASCII hex string into 32 bytes (such as a SHA-256 digest).
func HexDecode32(s string) ([32]byte, bool) {
	var out [32]byte
	if !HexDecodeInto(s, out[:]) {
		return [32]byte{}, false
	}
	return out, true
}

// IsHex returns true if s has exact byte length n and consists solely of lowercase
// ASCII hex digits (0-9, a-f).
func IsHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return false
		}
	}
	return true
}

// IsASCIIHex returns true if s has exact byte length n and consists solely of ASCII
// hex digits in either case (0-9, a-f, A-F).
func IsASCIIHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := range len(s) {
		if _, ok := hexNibble(s[i]); !ok {
			return false
		}
	}
	return true
}
