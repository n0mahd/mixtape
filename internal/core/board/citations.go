package board

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// T3CitationURLPrefix is the scheme+version prefix for native T3 Code citations.
	T3CitationURLPrefix = "t3-citation://v1/"
	// T3CitationMaxURLLength is the maximum byte length accepted for a T3 Code native citation URL.
	T3CitationMaxURLLength = 9*(t3CitationMaxTextLen+t3CitationMaxTextLen+3*t3CitationMaxSegLen+2*t3CitationMaxAffixLen) + 1000

	t3CitationMaxSegLen   = 4096
	t3CitationMaxTextLen  = 8000
	t3CitationMaxAffixLen = 32
	t3CitationMaxSafeInt  = (uint64(1) << 53) - 1
)

// T3Citation is a strictly validated T3 Code native assistant-quote citation.
type T3Citation struct {
	EnvironmentID string
	ThreadID      string
	MessageID     string
	Text          string
	Start         uint64
	End           uint64
	Prefix        string
	Suffix        string
	Comment       string
}

// T3CitationSpan locates a t3-citation://v1/... URL byte range within text.
type T3CitationSpan struct {
	Start int
	End   int
}

// ParseT3CitationURL strictly validates a T3 Code native citation URL:
// t3-citation://v1/<enc(envId)>/<enc(threadId)>/<enc(msgId)>?text=...&start=...&end=...&prefix=...&suffix=...[&comment=...]
func ParseT3CitationURL(rawURL string) (T3Citation, bool) {
	if rawURL == "" || len(rawURL) > T3CitationMaxURLLength {
		return T3Citation{}, false
	}
	if !strings.HasPrefix(rawURL, T3CitationURLPrefix) {
		return T3Citation{}, false
	}
	// Reject fragments/hashes including empty trailing '#'.
	if strings.ContainsRune(rawURL, '#') {
		return T3Citation{}, false
	}
	for i := range len(rawURL) {
		b := rawURL[i]
		if b <= 0x20 || b == 0x7f {
			return T3Citation{}, false
		}
	}

	rest := rawURL[len(T3CitationURLPrefix):]
	pathPart, rawQuery, hasQuery := strings.Cut(rest, "?")
	if !hasQuery || pathPart == "" || rawQuery == "" {
		return T3Citation{}, false
	}

	// Extract exactly 3 non-empty percent-encoded path segments without decoding %2F into extra slashes.
	rawSegs := strings.Split(pathPart, "/")
	if len(rawSegs) != 3 {
		return T3Citation{}, false
	}
	var segs [3]string
	for i, rawSeg := range rawSegs {
		if rawSeg == "" {
			return T3Citation{}, false
		}
		dec, ok := strictPercentUnescape(rawSeg, false)
		if !ok || dec == "" || !utf8.ValidString(dec) || strings.ContainsRune(dec, '\x00') {
			return T3Citation{}, false
		}
		if utf16CodeUnitLen(dec) > t3CitationMaxSegLen {
			return T3Citation{}, false
		}
		segs[i] = dec
	}

	var (
		hasText, hasStart, hasEnd, hasPrefix, hasSuffix, hasComment bool
		textVal, startRaw, endRaw, prefixVal, suffixVal, commentVal string
	)
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			return T3Citation{}, false
		}
		kRaw, vRaw, ok := strings.Cut(pair, "=")
		if !ok {
			return T3Citation{}, false
		}
		k, okK := strictPercentUnescape(kRaw, true)
		v, okV := strictPercentUnescape(vRaw, true)
		if !okK || !okV || !utf8.ValidString(k) || !utf8.ValidString(v) {
			return T3Citation{}, false
		}
		if strings.ContainsRune(v, '\x00') {
			return T3Citation{}, false
		}
		switch k {
		case "text":
			if hasText {
				return T3Citation{}, false
			}
			hasText = true
			textVal = v
		case "start":
			if hasStart {
				return T3Citation{}, false
			}
			hasStart = true
			startRaw = v
		case "end":
			if hasEnd {
				return T3Citation{}, false
			}
			hasEnd = true
			endRaw = v
		case "prefix":
			if hasPrefix {
				return T3Citation{}, false
			}
			hasPrefix = true
			prefixVal = v
		case "suffix":
			if hasSuffix {
				return T3Citation{}, false
			}
			hasSuffix = true
			suffixVal = v
		case "comment":
			if hasComment {
				return T3Citation{}, false
			}
			hasComment = true
			commentVal = v
		default:
			return T3Citation{}, false
		}
	}
	if !hasText || !hasStart || !hasEnd || !hasPrefix || !hasSuffix {
		return T3Citation{}, false
	}

	if strings.TrimSpace(textVal) == "" || utf16CodeUnitLen(textVal) > t3CitationMaxTextLen {
		return T3Citation{}, false
	}
	if hasComment && utf16CodeUnitLen(commentVal) > t3CitationMaxTextLen {
		return T3Citation{}, false
	}
	if utf16CodeUnitLen(prefixVal) > t3CitationMaxAffixLen || utf16CodeUnitLen(suffixVal) > t3CitationMaxAffixLen {
		return T3Citation{}, false
	}

	startPos, okStart := parseT3CitationOffset(startRaw)
	endPos, okEnd := parseT3CitationOffset(endRaw)
	if !okStart || !okEnd || endPos <= startPos {
		return T3Citation{}, false
	}

	return T3Citation{
		EnvironmentID: segs[0],
		ThreadID:      segs[1],
		MessageID:     segs[2],
		Text:          textVal,
		Start:         startPos,
		End:           endPos,
		Prefix:        prefixVal,
		Suffix:        suffixVal,
		Comment:       commentVal,
	}, true
}

// FindT3CitationURLSpans returns every non-overlapping t3-citation://v1/... URL
// span in text, including inside Markdown links, bare URLs, and code blocks.
func FindT3CitationURLSpans(text string) []T3CitationSpan {
	if !strings.Contains(text, T3CitationURLPrefix) {
		return nil
	}
	var spans []T3CitationSpan
	n := len(text)
	for pos := 0; pos < n; {
		rel := strings.Index(text[pos:], T3CitationURLPrefix)
		if rel < 0 {
			break
		}
		start := pos + rel
		end := start + len(T3CitationURLPrefix)
		for end < n {
			b := text[end]
			if b <= 0x20 || b == 0x7f || b == ')' || b == '"' || b == '\'' || b == '`' || b == '<' || b == '>' || b == '[' || b == ']' {
				break
			}
			end++
		}
		spans = append(spans, T3CitationSpan{Start: start, End: end})
		pos = end
	}
	return spans
}

// ExtractT3CitationDecodedFields returns decoded path segments, query keys/values,
// and any fragment from a t3-citation://v1/... URL — including partially malformed URLs —
// so secret scanning cannot be bypassed by percent-encoding or malformed parameters.
func ExtractT3CitationDecodedFields(rawURL string) []string {
	if cit, ok := ParseT3CitationURL(rawURL); ok {
		fields := make([]string, 0, 7)
		for _, v := range [...]string{
			cit.EnvironmentID,
			cit.ThreadID,
			cit.MessageID,
			cit.Text,
			cit.Prefix,
			cit.Suffix,
			cit.Comment,
		} {
			if v != "" {
				fields = append(fields, v)
			}
		}
		return fields
	}

	rest := strings.TrimPrefix(rawURL, T3CitationURLPrefix)
	if rest == rawURL || rest == "" {
		return nil
	}

	var fields []string
	if beforeFrag, frag, hasFrag := strings.Cut(rest, "#"); hasFrag {
		rest = beforeFrag
		if decFrag := lenientPercentDecode(frag, false); decFrag != "" {
			fields = append(fields, decFrag)
		}
	}

	pathPart, queryPart, hasQuery := strings.Cut(rest, "?")
	for _, seg := range strings.Split(pathPart, "/") {
		if seg == "" {
			continue
		}
		if dec := lenientPercentDecode(seg, false); dec != "" {
			fields = append(fields, dec)
		}
	}

	if hasQuery && queryPart != "" {
		for _, pair := range strings.Split(queryPart, "&") {
			if pair == "" {
				continue
			}
			kRaw, vRaw, hasEq := strings.Cut(pair, "=")
			if hasEq {
				if decK := lenientPercentDecode(kRaw, true); decK != "" {
					fields = append(fields, decK)
				}
				if decV := lenientPercentDecode(vRaw, true); decV != "" {
					fields = append(fields, decV)
				}
			} else if dec := lenientPercentDecode(pair, true); dec != "" {
				fields = append(fields, dec)
			}
		}
	}
	return fields
}

func strictPercentUnescape(s string, plusAsSpace bool) (string, bool) {
	hasEscape := false
	for i := range len(s) {
		if s[i] == '%' || (plusAsSpace && s[i] == '+') {
			hasEscape = true
			break
		}
	}
	if !hasEscape {
		return s, true
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if plusAsSpace && c == '+' {
			b.WriteByte(' ')
			continue
		}
		if c == '%' {
			if i+2 >= len(s) {
				return "", false
			}
			hi, okHi := fromHexByte(s[i+1])
			lo, okLo := fromHexByte(s[i+2])
			if !okHi || !okLo {
				return "", false
			}
			b.WriteByte((hi << 4) | lo)
			i += 2
			continue
		}
		b.WriteByte(c)
	}
	return b.String(), true
}

func lenientPercentDecode(s string, plusAsSpace bool) string {
	if s == "" {
		return ""
	}
	if dec, ok := strictPercentUnescape(s, plusAsSpace); ok {
		return dec
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if plusAsSpace && c == '+' {
			b.WriteByte(' ')
			continue
		}
		if c == '%' && i+2 < len(s) {
			hi, okHi := fromHexByte(s[i+1])
			lo, okLo := fromHexByte(s[i+2])
			if okHi && okLo {
				b.WriteByte((hi << 4) | lo)
				i += 2
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

func fromHexByte(b byte) (byte, bool) {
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

func parseT3CitationOffset(s string) (uint64, bool) {
	if len(s) == 0 || len(s) > 16 {
		return 0, false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n > t3CitationMaxSafeInt {
		return 0, false
	}
	return n, true
}

func utf16CodeUnitLen(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}
