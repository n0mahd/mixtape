package secret

import (
	"strings"
	"unicode"
)

// DefaultRedactedLineMarker is the default placeholder substituted for redacted
// secret lines when RedactFailClosed is called with an empty marker.
const DefaultRedactedLineMarker = "[REDACTED: secret-shaped line omitted by Mixtape]"

// RedactFailClosed scrubs multiline PEM private keys, multiline logical/backslash/
// quoted/heredoc continuations, and any line flagged by FirstLine / Lines so
// callers never persist or emit secret bodies.
//
// If marker is empty, DefaultRedactedLineMarker is used. Returns (cleaned, true)
// only when every secret span is unambiguously bounded and the final verification
// pass confirms FirstLine, Lines, and PEM begin checks no longer trigger;
// otherwise returns ("", false) so callers can fail closed by omitting the file.
func RedactFailClosed(text, marker string) (string, bool) {
	if marker == "" {
		marker = DefaultRedactedLineMarker
	}
	if strings.ContainsAny(marker, "\r\n") || strings.HasSuffix(marker, "\\") {
		return "", false
	}
	if _, hit := FirstLine(marker); hit || len(Lines(marker)) > 0 || isPEMPrivateKeyBeginLine(marker) {
		return "", false
	}

	cur := text
	ambiguous := false

	for range 4 {
		parts := strings.Split(cur, "\n")
		hitSet := make(map[int]struct{})
		markSpan := func(startLine, endLine int) {
			if startLine < 1 {
				startLine = 1
			}
			if endLine > len(parts) {
				endLine = len(parts)
			}
			for ln := startLine; ln <= endLine; ln++ {
				hitSet[ln] = struct{}{}
			}
		}

		// 1. Multiline PEM private key blocks (terminated or unterminated).
		for i := 0; i < len(parts); i++ {
			if !isPEMPrivateKeyBeginLine(parts[i]) {
				continue
			}
			markSpan(i+1, i+1)
			if isPEMPrivateKeyEndLine(parts[i]) {
				continue
			}
			endIdx := findPEMEndLine(parts, i+1)
			if endIdx >= 0 {
				markSpan(i+1, endIdx+1)
				i = endIdx
				continue
			}
			// Unterminated PEM: redact all consecutive PEM headers, base64 body lines,
			// and any blank lines bridging headers into base64 body.
			j := i + 1
			for j < len(parts) {
				if isPEMHeaderLine(parts[j]) || isPEMBase64Line(parts[j]) {
					markSpan(j+1, j+1)
					j++
					continue
				}
				if strings.TrimSpace(stripPEMPrefix(parts[j])) == "" {
					k := j + 1
					for k < len(parts) && strings.TrimSpace(stripPEMPrefix(parts[k])) == "" {
						k++
					}
					if k < len(parts) && (isPEMHeaderLine(parts[k]) || isPEMBase64Line(parts[k])) {
						markSpan(j+1, k)
						j = k
						continue
					}
				}
				break
			}
			i = j - 1
		}

		// 2. Lines + FirstLine with logical-line continuation spans
		//    (matching forEachLogicalLine in internal/core/secret/secret.go).
		logicalSpans := computeLogicalLineSpans(parts)
		rawHits := Lines(cur)
		if ln, hit := FirstLine(cur); hit {
			rawHits = append(rawHits, ln)
		}
		for _, ln := range rawHits {
			if ln < 1 || ln > len(parts) {
				continue
			}
			markSpan(ln, ln)
			if span, ok := logicalSpans[ln]; ok {
				markSpan(span[0], span[1])
			}
			if delim, ok := findHeredocDelimiter(parts[ln-1]); ok {
				if endIdx := findHeredocEnd(parts, ln, delim); endIdx >= 0 {
					markSpan(ln, endIdx+1)
				} else {
					ambiguous = true
				}
			}
			if quote, ok := findUnclosedTripleQuote(parts[ln-1]); ok {
				if endIdx := findClosingTripleQuote(parts, ln, quote); endIdx >= 0 {
					markSpan(ln, endIdx+1)
				} else {
					ambiguous = true
				}
			}
			if hasUnclosedAssignedDoubleQuote(parts[ln-1]) {
				if endIdx := findClosingDoubleQuoteLine(parts, ln); endIdx >= 0 {
					markSpan(ln, endIdx+1)
				} else {
					ambiguous = true
				}
			}
			if hasUnclosedAssignedSingleQuote(parts[ln-1]) {
				if endIdx := findClosingSingleQuoteLine(parts, ln); endIdx >= 0 {
					markSpan(ln, endIdx+1)
				} else {
					ambiguous = true
				}
			}
		}

		// 2b. Secret-named heredocs & multiline quoted assignments (e.g.
		//     `SECRET_KEY=$(cat <<EOF ... EOF`, `API_KEY = """..."""`,
		//     `SECRET_KEY="\n...\n"`, or `SECRET_KEY='\n...\n'`) where Lines
		//     skips `$(...)` or multi-line bodies.
		for i := 0; i < len(parts); i++ {
			if !lineAssignsSecretName(parts[i]) {
				continue
			}
			if delim, ok := findHeredocDelimiter(parts[i]); ok {
				if endIdx := findHeredocEnd(parts, i+1, delim); endIdx >= 0 {
					markSpan(i+1, endIdx+1)
					i = endIdx
				} else {
					ambiguous = true
				}
				continue
			}
			if quote, ok := findUnclosedTripleQuote(parts[i]); ok {
				if endIdx := findClosingTripleQuote(parts, i+1, quote); endIdx >= 0 {
					markSpan(i+1, endIdx+1)
					i = endIdx
				} else {
					ambiguous = true
				}
				continue
			}
			if hasUnclosedAssignedDoubleQuote(parts[i]) {
				if endIdx := findClosingDoubleQuoteLine(parts, i+1); endIdx >= 0 {
					markSpan(i+1, endIdx+1)
					i = endIdx
				} else {
					ambiguous = true
				}
				continue
			}
			if hasUnclosedAssignedSingleQuote(parts[i]) {
				if endIdx := findClosingSingleQuoteLine(parts, i+1); endIdx >= 0 {
					markSpan(i+1, endIdx+1)
					i = endIdx
				} else {
					ambiguous = true
				}
			}
		}

		// 3. Backslash-continued logical lines checked via Lines so split
		//    secrets across `\` continuations are caught and their entire span redacted.
		bsLines, bsSpans := backslashContinuationSpans(parts)
		if len(bsLines) != len(parts) {
			bsText := strings.Join(bsLines, "\n")
			for _, ln := range Lines(bsText) {
				if ln >= 1 && ln <= len(bsSpans) {
					markSpan(bsSpans[ln-1][0], bsSpans[ln-1][1])
				}
			}
		}

		// 4. Extend any marked line that ends with a backslash continuation through
		//    the end of its continuation chain.
		if len(hitSet) > 0 {
			bsByLine := make(map[int][2]int, len(parts))
			for _, sp := range bsSpans {
				if sp[1] > sp[0] {
					for ln := sp[0]; ln <= sp[1]; ln++ {
						bsByLine[ln] = sp
					}
				}
			}
			initialHits := make([]int, 0, len(hitSet))
			for ln := range hitSet {
				initialHits = append(initialHits, ln)
			}
			for _, ln := range initialHits {
				if sp, ok := bsByLine[ln]; ok {
					markSpan(sp[0], sp[1])
				}
			}
		}

		if len(hitSet) == 0 {
			break
		}

		changed := false
		for ln := range hitSet {
			if ln >= 1 && ln <= len(parts) && parts[ln-1] != marker {
				parts[ln-1] = marker
				changed = true
			}
		}
		cur = strings.Join(parts, "\n")
		if !changed {
			break
		}
	}

	if ambiguous {
		return "", false
	}
	if _, stillHit := FirstLine(cur); stillHit || len(Lines(cur)) > 0 {
		return "", false
	}
	for _, p := range strings.Split(cur, "\n") {
		if isPEMPrivateKeyBeginLine(p) {
			return "", false
		}
	}
	return cur, true
}

func isPEMPrivateKeyBeginLine(line string) bool {
	upper := strings.ToUpper(line)
	return strings.Contains(upper, "-----BEGIN") && strings.Contains(upper, "PRIVATE KEY")
}

func isPEMPrivateKeyEndLine(line string) bool {
	upper := strings.ToUpper(line)
	return strings.Contains(upper, "-----END") && strings.Contains(upper, "PRIVATE KEY")
}

func findPEMEndLine(parts []string, startIdx int) int {
	limit := min(len(parts), startIdx+500)
	for j := startIdx; j < limit; j++ {
		if isPEMPrivateKeyEndLine(parts[j]) {
			return j
		}
		if isPEMPrivateKeyBeginLine(parts[j]) {
			return -1
		}
	}
	return -1
}

func stripPEMPrefix(line string) string {
	s := strings.TrimRight(line, "\r")
	for {
		trimmed := strings.TrimLeft(s, " \t")
		if after, ok := strings.CutPrefix(trimmed, ">"); ok {
			s = after
			continue
		}
		if after, ok := strings.CutPrefix(trimmed, "#"); ok {
			s = after
			continue
		}
		if after, ok := strings.CutPrefix(trimmed, "//"); ok {
			s = after
			continue
		}
		return trimmed
	}
}

func isPEMHeaderLine(line string) bool {
	s := strings.TrimSpace(stripPEMPrefix(line))
	colon := strings.IndexByte(s, ':')
	if colon <= 0 {
		return false
	}
	key := s[:colon]
	for i := range len(key) {
		b := key[i]
		ok := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
		if !ok {
			return false
		}
	}
	switch strings.ToLower(key) {
	case "proc-type", "dek-info", "version", "comment", "hash", "charset", "messageid", "cipher", "kdf":
		return true
	default:
		return false
	}
}

func isPEMBase64Line(line string) bool {
	s := strings.TrimSpace(stripPEMPrefix(line))
	s = strings.TrimRight(s, ",;\\+")
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "\"'`")
	if len(s) < 2 {
		return false
	}
	var hasUpper, hasLower, hasDigit, hasSym bool
	for i := range len(s) {
		b := s[i]
		switch {
		case b >= 'A' && b <= 'Z':
			hasUpper = true
		case b >= 'a' && b <= 'z':
			hasLower = true
		case b >= '0' && b <= '9':
			hasDigit = true
		case b == '+' || b == '/' || b == '=' || b == '-' || b == '_':
			hasSym = true
		default:
			return false
		}
	}
	if strings.HasSuffix(s, "=") || strings.HasPrefix(s, "=") {
		return true
	}
	if len(s) >= 16 {
		return true
	}
	classes := 0
	if hasUpper {
		classes++
	}
	if hasLower {
		classes++
	}
	if hasDigit {
		classes++
	}
	if hasSym {
		classes++
	}
	return len(s) >= 4 && classes >= 2
}

// computeLogicalLineSpans mirrors forEachLogicalLine in internal/core/secret/secret.go,
// returning 1-based [start, end] physical line spans for multi-line logical continuations.
func computeLogicalLineSpans(parts []string) map[int][2]int {
	spans := make(map[int][2]int)
	hasCurrent := false
	currentStart := 0
	currentEnd := 0
	hasOpenParen := false
	hasCloseParen := false
	open := false
	lastNonSpace := byte(0)

	for i, raw := range parts {
		line := strings.TrimRight(raw, "\r")
		t := strings.TrimLeftFunc(line, unicode.IsSpace)
		continues := open && len(t) > 0 && (t[0] == '"' || t[0] == '\'')
		if continues && hasCurrent {
			currentEnd = i + 1
			trimmed := strings.TrimRightFunc(t, unicode.IsSpace)
			if len(trimmed) > 0 {
				lastNonSpace = trimmed[len(trimmed)-1]
			}
			if strings.IndexByte(t, ')') >= 0 {
				hasCloseParen = true
			}
			open = (lastNonSpace == '"' || lastNonSpace == '\'') && hasOpenParen && !hasCloseParen
		} else {
			if hasCurrent && currentEnd > currentStart {
				spans[currentStart] = [2]int{currentStart, currentEnd}
			}
			hasCurrent = true
			currentStart = i + 1
			currentEnd = i + 1
			trimmed := strings.TrimRightFunc(line, unicode.IsSpace)
			if len(trimmed) > 0 {
				lastNonSpace = trimmed[len(trimmed)-1]
			} else {
				lastNonSpace = 0
			}
			hasOpenParen = strings.IndexByte(line, '(') >= 0
			hasCloseParen = strings.IndexByte(line, ')') >= 0
			open = (lastNonSpace == '"' || lastNonSpace == '\'') && hasOpenParen && !hasCloseParen
		}
	}
	if hasCurrent && currentEnd > currentStart {
		spans[currentStart] = [2]int{currentStart, currentEnd}
	}
	return spans
}

func hasOddTrailingBackslashes(s string) bool {
	count := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		count++
	}
	return count%2 == 1
}

func backslashContinuationSpans(parts []string) ([]string, [][2]int) {
	joined := make([]string, 0, len(parts))
	spans := make([][2]int, 0, len(parts))
	i := 0
	for i < len(parts) {
		start := i + 1
		var b strings.Builder
		for {
			raw := strings.TrimRight(parts[i], "\r")
			if hasOddTrailingBackslashes(raw) && i+1 < len(parts) {
				b.WriteString(raw[:len(raw)-1])
				i++
				continue
			}
			b.WriteString(raw)
			break
		}
		end := i + 1
		joined = append(joined, b.String())
		spans = append(spans, [2]int{start, end})
		i++
	}
	return joined, spans
}

type heredocDelim struct {
	tag       string
	stripTabs bool
}

func findHeredocDelimiter(line string) (heredocDelim, bool) {
	idx := strings.Index(line, "<<")
	if idx < 0 {
		return heredocDelim{}, false
	}
	rest := line[idx+2:]
	if strings.HasPrefix(rest, "<") {
		// Bash here-string `<<<`, not a multiline heredoc.
		return heredocDelim{}, false
	}
	stripTabs := false
	if after, ok := strings.CutPrefix(rest, "-"); ok {
		stripTabs = true
		rest = after
	}
	rest = strings.TrimLeft(rest, " \t")
	if rest == "" {
		return heredocDelim{}, false
	}
	var quote byte
	if rest[0] == '\'' || rest[0] == '"' {
		quote = rest[0]
		rest = rest[1:]
	} else {
		rest, _ = strings.CutPrefix(rest, "\\")
	}
	end := 0
	for end < len(rest) {
		c := rest[end]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			end++
			continue
		}
		break
	}
	if end == 0 {
		return heredocDelim{}, false
	}
	tag := rest[:end]
	if quote != 0 && (end >= len(rest) || rest[end] != quote) {
		return heredocDelim{}, false
	}
	return heredocDelim{tag: tag, stripTabs: stripTabs}, true
}

func findHeredocEnd(parts []string, startIdx int, delim heredocDelim) int {
	for j := startIdx; j < len(parts); j++ {
		cand := strings.TrimRight(parts[j], "\r")
		if delim.stripTabs {
			cand = strings.TrimLeft(cand, "\t")
		}
		if cand == delim.tag {
			return j
		}
	}
	return -1
}

func findUnclosedTripleQuote(line string) (string, bool) {
	for _, q := range [...]string{`"""`, `'''`} {
		if strings.Count(line, q)%2 == 1 {
			return q, true
		}
	}
	return "", false
}

func findClosingTripleQuote(parts []string, startIdx int, quote string) int {
	for j := startIdx; j < len(parts); j++ {
		if strings.Count(parts[j], quote)%2 == 1 {
			return j
		}
	}
	return -1
}

func countUnescapedDoubleQuotes(s string) int {
	count := 0
	escaped := false
	for i := range len(s) {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == '"' {
			count++
		}
	}
	return count
}

func hasUnclosedAssignedDoubleQuote(line string) bool {
	if strings.Contains(line, `"""`) {
		return false
	}
	sep := strings.IndexAny(line, "=:")
	if sep < 0 {
		return false
	}
	return countUnescapedDoubleQuotes(line[sep+1:])%2 == 1
}

func findClosingDoubleQuoteLine(parts []string, startIdx int) int {
	for j := startIdx; j < len(parts); j++ {
		if countUnescapedDoubleQuotes(parts[j])%2 == 1 {
			return j
		}
	}
	return -1
}

func hasUnescapedSingleQuote(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '\'' {
			if i+3 < len(s) && s[i+1] == '\\' && s[i+2] == '\'' && s[i+3] == '\'' {
				i += 3
				continue
			}
			if i+4 < len(s) && s[i+1] == '"' && s[i+2] == '\'' && s[i+3] == '"' && s[i+4] == '\'' {
				i += 4
				continue
			}
			if i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			return true
		}
	}
	return false
}

func hasUnclosedAssignedSingleQuote(line string) bool {
	if strings.Contains(line, "'''") {
		return false
	}
	sep := strings.IndexAny(line, "=:")
	if sep < 0 {
		return false
	}
	rhs := strings.TrimSpace(line[sep+1:])
	if !strings.HasPrefix(rhs, "'") || strings.HasPrefix(rhs, "'''") {
		return false
	}
	return !hasUnescapedSingleQuote(rhs[1:])
}

func findClosingSingleQuoteLine(parts []string, startIdx int) int {
	for j := startIdx; j < len(parts); j++ {
		if hasUnescapedSingleQuote(parts[j]) {
			return j
		}
	}
	return -1
}

func lineAssignsSecretName(line string) bool {
	sep := strings.IndexAny(line, "=:")
	if sep <= 0 {
		return false
	}
	lhs := strings.TrimSpace(line[:sep])
	if fields := strings.Fields(lhs); len(fields) > 0 {
		lhs = fields[len(fields)-1]
	}
	lhs = strings.Trim(lhs, "\"'`")
	return lhs != "" && IsName(lhs)
}
