package webviews

import (
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	t3CitationPrefix       = "[Assistant quote](t3-citation://"
	t3CitationMaxSegLen    = 4096
	t3CitationMaxTextLen   = 8000
	t3CitationMaxAffixLen  = 32
	t3CitationMaxSafeInt   = (uint64(1) << 53) - 1
	t3CitationMaxURLLength = 9*(t3CitationMaxTextLen+t3CitationMaxTextLen+3*t3CitationMaxSegLen+2*t3CitationMaxAffixLen) + 1000
)

// BoardCitation is a strictly validated T3 Code native assistant-quote citation.
type BoardCitation struct {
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

type boardCitationPlaceholder struct {
	token    string
	citation BoardCitation
}

// ParseT3CitationURL strictly validates a T3 Code native citation URL:
// t3-citation://v1/<enc(envId)>/<enc(threadId)>/<enc(msgId)>?text=...&start=...&end=...&prefix=...&suffix=...[&comment=...]
func ParseT3CitationURL(rawURL string) (BoardCitation, bool) {
	if rawURL == "" || len(rawURL) > t3CitationMaxURLLength {
		return BoardCitation{}, false
	}
	if !strings.HasPrefix(rawURL, "t3-citation://") {
		return BoardCitation{}, false
	}
	// Reject fragments/hashes including empty trailing '#'.
	if strings.ContainsRune(rawURL, '#') {
		return BoardCitation{}, false
	}
	for i := range len(rawURL) {
		b := rawURL[i]
		if b <= 0x20 || b == 0x7f {
			return BoardCitation{}, false
		}
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return BoardCitation{}, false
	}
	if u.Scheme != "t3-citation" || u.Host != "v1" || u.User != nil || u.Fragment != "" {
		return BoardCitation{}, false
	}

	// Extract exactly 3 non-empty percent-encoded path segments without decoding %2F into extra slashes.
	escapedPath := u.EscapedPath()
	if !strings.HasPrefix(escapedPath, "/") {
		return BoardCitation{}, false
	}
	rawSegs := strings.Split(escapedPath[1:], "/")
	if len(rawSegs) != 3 {
		return BoardCitation{}, false
	}
	var segs [3]string
	for i, rawSeg := range rawSegs {
		if rawSeg == "" {
			return BoardCitation{}, false
		}
		dec, decErr := url.PathUnescape(rawSeg)
		if decErr != nil || dec == "" || !utf8.ValidString(dec) || strings.ContainsRune(dec, '\x00') {
			return BoardCitation{}, false
		}
		if utf16CodeUnitLen(dec) > t3CitationMaxSegLen {
			return BoardCitation{}, false
		}
		segs[i] = dec
	}

	if u.RawQuery == "" {
		return BoardCitation{}, false
	}
	var (
		hasText, hasStart, hasEnd, hasPrefix, hasSuffix, hasComment bool
		textVal, startRaw, endRaw, prefixVal, suffixVal, commentVal string
	)
	for _, pair := range strings.Split(u.RawQuery, "&") {
		if pair == "" {
			return BoardCitation{}, false
		}
		kRaw, vRaw, ok := strings.Cut(pair, "=")
		if !ok {
			return BoardCitation{}, false
		}
		k, errK := url.QueryUnescape(kRaw)
		v, errV := url.QueryUnescape(vRaw)
		if errK != nil || errV != nil || !utf8.ValidString(k) || !utf8.ValidString(v) {
			return BoardCitation{}, false
		}
		if strings.ContainsRune(v, '\x00') {
			return BoardCitation{}, false
		}
		switch k {
		case "text":
			if hasText {
				return BoardCitation{}, false
			}
			hasText = true
			textVal = v
		case "start":
			if hasStart {
				return BoardCitation{}, false
			}
			hasStart = true
			startRaw = v
		case "end":
			if hasEnd {
				return BoardCitation{}, false
			}
			hasEnd = true
			endRaw = v
		case "prefix":
			if hasPrefix {
				return BoardCitation{}, false
			}
			hasPrefix = true
			prefixVal = v
		case "suffix":
			if hasSuffix {
				return BoardCitation{}, false
			}
			hasSuffix = true
			suffixVal = v
		case "comment":
			if hasComment {
				return BoardCitation{}, false
			}
			hasComment = true
			commentVal = v
		default:
			return BoardCitation{}, false
		}
	}
	if !hasText || !hasStart || !hasEnd || !hasPrefix || !hasSuffix {
		return BoardCitation{}, false
	}

	if strings.TrimSpace(textVal) == "" || utf16CodeUnitLen(textVal) > t3CitationMaxTextLen {
		return BoardCitation{}, false
	}
	if hasComment && utf16CodeUnitLen(commentVal) > t3CitationMaxTextLen {
		return BoardCitation{}, false
	}
	if utf16CodeUnitLen(prefixVal) > t3CitationMaxAffixLen || utf16CodeUnitLen(suffixVal) > t3CitationMaxAffixLen {
		return BoardCitation{}, false
	}

	startPos, okStart := parseT3CitationOffset(startRaw)
	endPos, okEnd := parseT3CitationOffset(endRaw)
	if !okStart || !okEnd || endPos <= startPos {
		return BoardCitation{}, false
	}

	return BoardCitation{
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

func renderBoardCitationHTML(c BoardCitation) string {
	var b strings.Builder
	quoteText := strings.TrimSpace(c.Text)
	commentText := strings.TrimSpace(c.Comment)
	b.Grow(len(quoteText) + len(commentText) + 128)
	b.WriteString(`<figure class="board-citation"><blockquote class="board-citation-quote">`)
	b.WriteString(template.HTMLEscapeString(quoteText))
	b.WriteString(`</blockquote>`)
	if commentText != "" {
		b.WriteString(`<figcaption class="board-citation-comment">`)
		b.WriteString(template.HTMLEscapeString(commentText))
		b.WriteString(`</figcaption>`)
	}
	b.WriteString(`</figure>`)
	return b.String()
}

// extractBoardCitations scans Markdown outside fenced code blocks (``` / ~~~)
// and inline code spans (`...`), replacing valid T3 Code native citations with
// collision-proof alphanumeric placeholders before goldmark + bluemonday run.
func extractBoardCitations(text string) (string, []boardCitationPlaceholder) {
	if !strings.Contains(text, t3CitationPrefix) {
		return text, nil
	}

	tokenPrefix := "MIXTAPECIT"
	for strings.Contains(text, tokenPrefix) {
		tokenPrefix += "X"
	}

	var (
		out          strings.Builder
		placeholders []boardCitationPlaceholder
		inFence      bool
		fenceChar    byte
		fenceLen     int
		atLineStart  = true
		n            = len(text)
	)
	out.Grow(n)

	for i := 0; i < n; {
		if atLineStart {
			lineEnd := i
			for lineEnd < n && text[lineEnd] != '\n' {
				lineEnd++
			}
			rawLine := text[i:lineEnd]
			trimmedCR := strings.TrimSuffix(rawLine, "\r")

			if !inFence {
				if ch, count, ok := parseFenceOpen(trimmedCR); ok {
					inFence = true
					fenceChar = ch
					fenceLen = count
					out.WriteString(rawLine)
					if lineEnd < n {
						out.WriteByte('\n')
						i = lineEnd + 1
					} else {
						i = lineEnd
					}
					atLineStart = true
					continue
				}
			} else {
				if isFenceClose(trimmedCR, fenceChar, fenceLen) {
					inFence = false
					fenceChar = 0
					fenceLen = 0
				}
				out.WriteString(rawLine)
				if lineEnd < n {
					out.WriteByte('\n')
					i = lineEnd + 1
				} else {
					i = lineEnd
				}
				atLineStart = true
				continue
			}
		}

		ch := text[i]
		if ch == '\n' {
			out.WriteByte('\n')
			i++
			atLineStart = true
			continue
		}
		atLineStart = false

		// Skip inline code spans (`...`).
		if ch == '`' {
			ticks := 1
			for i+ticks < n && text[i+ticks] == '`' {
				ticks++
			}
			if closeEnd := findInlineCodeSpanEnd(text, i+ticks, ticks); closeEnd >= 0 {
				out.WriteString(text[i:closeEnd])
				atLineStart = text[closeEnd-1] == '\n'
				i = closeEnd
				continue
			}
			out.WriteString(text[i : i+ticks])
			i += ticks
			continue
		}

		// Match [Assistant quote](t3-citation://...) unless backslash-escaped.
		if ch == '[' && strings.HasPrefix(text[i:], t3CitationPrefix) && !isBackslashEscaped(text, i) {
			urlStart := i + len("[Assistant quote](")
			closeParen := findCitationCloseParen(text, urlStart)
			if closeParen > urlStart {
				rawURL := text[urlStart:closeParen]
				if cit, ok := ParseT3CitationURL(rawURL); ok {
					tok := fmt.Sprintf("%s%dEND", tokenPrefix, len(placeholders))
					placeholders = append(placeholders, boardCitationPlaceholder{
						token:    tok,
						citation: cit,
					})
					out.WriteString(tok)
					i = closeParen + 1
					continue
				}
			}
		}

		out.WriteByte(ch)
		i++
	}

	if len(placeholders) == 0 {
		return text, nil
	}
	return out.String(), placeholders
}

func substituteBoardCitations(cleanHTML string, placeholders []boardCitationPlaceholder) string {
	if len(placeholders) == 0 {
		return cleanHTML
	}
	out := cleanHTML
	for _, p := range placeholders {
		rendered := renderBoardCitationHTML(p.citation)
		// Avoid wrapping block <figure> inside <p>...</p> when the citation stands alone in a paragraph.
		standalone := "<p>" + p.token + "</p>"
		if strings.Contains(out, standalone) {
			out = strings.ReplaceAll(out, standalone, rendered)
		}
		if strings.Contains(out, p.token) {
			out = strings.ReplaceAll(out, p.token, rendered)
		}
	}
	return out
}

func parseFenceOpen(line string) (byte, int, bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, false
	}
	ch := line[i]
	count := 0
	for i+count < len(line) && line[i+count] == ch {
		count++
	}
	if count < 3 {
		return 0, 0, false
	}
	// CommonMark: backtick fence info strings cannot contain backticks.
	if ch == '`' && strings.IndexByte(line[i+count:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, count, true
}

func isFenceClose(line string, ch byte, minLen int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	count := 0
	for i+count < len(line) && line[i+count] == ch {
		count++
	}
	if count < minLen {
		return false
	}
	for j := i + count; j < len(line); j++ {
		if line[j] != ' ' && line[j] != '\t' {
			return false
		}
	}
	return true
}

func findInlineCodeSpanEnd(text string, start, ticks int) int {
	n := len(text)
	for i := start; i < n; {
		if text[i] == '`' {
			run := 1
			for i+run < n && text[i+run] == '`' {
				run++
			}
			if run == ticks {
				return i + run
			}
			i += run
			continue
		}
		i++
	}
	return -1
}

func isBackslashEscaped(text string, idx int) bool {
	slashes := 0
	for j := idx - 1; j >= 0 && text[j] == '\\'; j-- {
		slashes++
	}
	return slashes%2 == 1
}

func findCitationCloseParen(text string, urlStart int) int {
	limit := urlStart + t3CitationMaxURLLength
	if limit > len(text) {
		limit = len(text)
	}
	for i := urlStart; i < limit; i++ {
		b := text[i]
		if b == ')' {
			return i
		}
		if b <= 0x20 || b == 0x7f {
			return -1
		}
	}
	return -1
}
