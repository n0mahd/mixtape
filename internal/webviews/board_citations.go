package webviews

import (
	"fmt"
	"html/template"
	"strings"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
)

const t3CitationPrefix = "[Assistant quote](t3-citation://"

// BoardCitation is a strictly validated T3 Code native assistant-quote citation.
type BoardCitation = coreboard.T3Citation

type boardCitationPlaceholder struct {
	token    string
	citation BoardCitation
}

// ParseT3CitationURL delegates to internal/core/board.ParseT3CitationURL so both
// redaction and rendering share one strict parser.
func ParseT3CitationURL(rawURL string) (BoardCitation, bool) {
	return coreboard.ParseT3CitationURL(rawURL)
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

// extractBoardCitations scans Markdown outside fenced code blocks (``` / ~~~),
// 4-space/tab indented code blocks, and inline code spans (`...`), replacing
// valid T3 Code native citations with collision-proof alphanumeric placeholders
// before goldmark + bluemonday run.
func extractBoardCitations(text string) (string, []boardCitationPlaceholder) {
	if !strings.Contains(text, t3CitationPrefix) {
		return text, nil
	}

	tokenPrefix := "MIXTAPECIT"
	for strings.Contains(text, tokenPrefix) {
		tokenPrefix += "X"
	}

	var (
		out                  strings.Builder
		placeholders         []boardCitationPlaceholder
		inFence              bool
		fenceChar            byte
		fenceLen             int
		atLineStart          = true
		canStartIndentedCode = true
		n                    = len(text)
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
					canStartIndentedCode = false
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
				if canStartIndentedCode && isIndentedCodeLine(trimmedCR) {
					out.WriteString(rawLine)
					if lineEnd < n {
						out.WriteByte('\n')
						i = lineEnd + 1
					} else {
						i = lineEnd
					}
					atLineStart = true
					canStartIndentedCode = true
					continue
				}
				canStartIndentedCode = strings.TrimSpace(trimmedCR) == ""
			} else {
				if isFenceClose(trimmedCR, fenceChar, fenceLen) {
					inFence = false
					fenceChar = 0
					fenceLen = 0
					canStartIndentedCode = true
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

// substituteBoardCitations replaces every placeholder in a single left-to-right pass
// using strings.NewReplacer so emitted citation HTML is never re-scanned.
func substituteBoardCitations(cleanHTML string, placeholders []boardCitationPlaceholder) string {
	if len(placeholders) == 0 {
		return cleanHTML
	}
	pairs := make([]string, 0, len(placeholders)*4)
	for _, p := range placeholders {
		rendered := renderBoardCitationHTML(p.citation)
		// Register "<p>"+token+"</p>" before token so standalone citations do not wrap <figure> inside <p>.
		pairs = append(pairs, "<p>"+p.token+"</p>", rendered, p.token, rendered)
	}
	return strings.NewReplacer(pairs...).Replace(cleanHTML)
}

func isIndentedCodeLine(line string) bool {
	cols := 0
	for i := range len(line) {
		switch line[i] {
		case ' ':
			cols++
		case '\t':
			cols += 4 - (cols % 4)
		default:
			return cols >= 4
		}
		if cols >= 4 {
			return strings.TrimSpace(line[i+1:]) != ""
		}
	}
	return false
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
	limit := urlStart + coreboard.T3CitationMaxURLLength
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
