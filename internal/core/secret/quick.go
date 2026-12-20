// Package secret tells keys and tokens apart from ordinary values so secrets never enter git.
//
// This package is pure Go (stdlib only, zero I/O, zero regexp, linear-time) and matches
// crates/mixtape-core/src/catalog/secret.rs and secret/quick.rs rule for rule.
package secret

import (
	"unicode"
	"unicode/utf8"
)

// Needles is a set of ASCII needles matched case-insensitively with a 256-byte start-byte
// lookup table so most positions are skipped in a single table lookup without allocations.
type Needles struct {
	words  []string
	starts [256]bool
}

// NewNeedles builds a Needles matcher from non-empty, lowercase ASCII words.
func NewNeedles(words ...string) Needles {
	var starts [256]bool
	copied := make([]string, len(words))
	copy(copied, words)
	for _, w := range copied {
		if len(w) == 0 {
			continue
		}
		first := w[0]
		starts[first] = true
		if first >= 'a' && first <= 'z' {
			starts[first-'a'+'A'] = true
		} else if first >= 'A' && first <= 'Z' {
			starts[first-'A'+'a'] = true
		}
	}
	return Needles{
		words:  copied,
		starts: starts,
	}
}

// InText reports whether hay contains any of the needles, matching ASCII letters in either case.
func (n Needles) InText(hay string) bool {
	for i := 0; i < len(hay); i++ {
		if !n.starts[hay[i]] {
			continue
		}
		for _, w := range n.words {
			if i+len(w) <= len(hay) && equalASCIIFold(hay[i:i+len(w)], w) {
				return true
			}
		}
	}
	return false
}

// ContainsSquashed reports whether text, with every Unicode whitespace character
// (unicode.IsSpace) removed, contains needle, without allocating the squashed text.
// needle must be ASCII, at least two bytes, and have no repeated bytes so after a
// mismatch the only position where a match can restart is the byte just read.
func ContainsSquashed(text, needle string) bool {
	if len(needle) < 2 {
		return false
	}
	at := 0
	for i := 0; i < len(text); {
		x := text[i]
		if x < 0x80 {
			i++
			if x == ' ' || x == '\t' || x == '\n' || x == 0x0B || x == 0x0C || x == '\r' {
				continue
			}
			switch x {
			case needle[at]:
				at++
				if at == len(needle) {
					return true
				}
			case needle[0]:
				at = 1
			default:
				at = 0
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		i += size
		if !unicode.IsSpace(r) {
			at = 0
		}
	}
	return false
}

func equalASCIIFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca := a[i]
		cb := b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func asciiLower(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return s
	}
	buf := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf[i] = c
	}
	return string(buf)
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIILower(b byte) bool {
	return b >= 'a' && b <= 'z'
}

func isASCIIUpper(b byte) bool {
	return b >= 'A' && b <= 'Z'
}

func isASCIIAlpha(b byte) bool {
	return isASCIILower(b) || isASCIIUpper(b)
}

func isASCIIAlnum(b byte) bool {
	return isASCIIAlpha(b) || isASCIIDigit(b)
}

func isASCIIHexDigit(b byte) bool {
	return isASCIIDigit(b) || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isRuneASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func isRuneASCIILower(r rune) bool {
	return r >= 'a' && r <= 'z'
}

func isRuneASCIIUpper(r rune) bool {
	return r >= 'A' && r <= 'Z'
}

func isRuneASCIIAlpha(r rune) bool {
	return isRuneASCIILower(r) || isRuneASCIIUpper(r)
}

func isRuneASCIIAlnum(r rune) bool {
	return isRuneASCIIAlpha(r) || isRuneASCIIDigit(r)
}

func isRuneASCIIHexDigit(r rune) bool {
	return isRuneASCIIDigit(r) || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
}

func isUnicodeAlphabetic(r rune) bool {
	return unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || unicode.Is(unicode.Other_Alphabetic, r)
}
