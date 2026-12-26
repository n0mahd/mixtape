package ui

import (
	"strings"
)

// MarkdownBlockKind identifies a parsed Markdown block element.
type MarkdownBlockKind string

// Supported MarkdownBlockKind values.
const (
	MarkdownHeading   MarkdownBlockKind = "heading"
	MarkdownParagraph MarkdownBlockKind = "paragraph"
	MarkdownCode      MarkdownBlockKind = "code"
	MarkdownList      MarkdownBlockKind = "list"
	MarkdownQuote     MarkdownBlockKind = "quote"
	MarkdownRule      MarkdownBlockKind = "rule"
)

// MarkdownSpan represents an inline run of text or a safe link inside a block.
type MarkdownSpan struct {
	Text string `json:"text"`
	Href string `json:"href,omitempty"`
	Code bool   `json:"code,omitempty"`
}

// MarkdownBlock represents a single structural Markdown block.
type MarkdownBlock struct {
	Kind    MarkdownBlockKind `json:"kind"`
	Level   int               `json:"level,omitempty"`
	Text    string            `json:"text,omitempty"`
	Lang    string            `json:"lang,omitempty"`
	Ordered bool              `json:"ordered,omitempty"`
	Items   []string          `json:"items,omitempty"`
	Spans   []MarkdownSpan    `json:"spans,omitempty"`
}

// IsSafeLinkHref reports whether href is safe to render as a clickable link.
// Only relative routes, https://, http://, and mailto: URLs are accepted;
// javascript:, data:, vbscript:, control characters, and protocol-relative URLs
// are refused.
func IsSafeLinkHref(href string) bool {
	trimmed := strings.TrimSpace(href)
	if trimmed == "" {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return false
		}
	}
	if strings.HasPrefix(trimmed, "#") {
		return true
	}
	if strings.HasPrefix(trimmed, "/") {
		return IsSafeRoute(trimmed)
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "https://"):
		return hasValidHost(trimmed[len("https://"):])
	case strings.HasPrefix(lower, "http://"):
		return hasValidHost(trimmed[len("http://"):])
	case strings.HasPrefix(lower, "mailto:"):
		rest := trimmed[len("mailto:"):]
		return rest != "" && !strings.HasPrefix(rest, "/")
	default:
		return false
	}
}

func hasValidHost(rest string) bool {
	if rest == "" {
		return false
	}
	host := rest
	if idx := strings.IndexAny(host, "/?#"); idx >= 0 {
		host = host[:idx]
	}
	return host != "" && !strings.ContainsAny(host, " \t\\")
}

// ParseMarkdown parses Markdown source into structured, zero-I/O blocks.
// It supports headings (H1-H4), paragraphs, fenced code blocks (``` or ~~~)
// with language tags, bullet and numbered lists, blockquotes, horizontal rules,
// and inline links filtered through IsSafeLinkHref.
func ParseMarkdown(src string) []MarkdownBlock {
	if strings.TrimSpace(src) == "" {
		return nil
	}
	normalized := strings.ReplaceAll(src, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")

	var blocks []MarkdownBlock
	i := 0
	for i < len(lines) {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			i++
			continue
		}

		// Fenced code block (``` or ~~~).
		if fence, lang, ok := parseFenceStart(trimmed); ok {
			var codeLines []string
			i++
			for i < len(lines) {
				if isFenceEnd(strings.TrimSpace(lines[i]), fence) {
					i++
					break
				}
				codeLines = append(codeLines, lines[i])
				i++
			}
			blocks = append(blocks, MarkdownBlock{
				Kind: MarkdownCode,
				Lang: lang,
				Text: strings.Join(codeLines, "\n"),
			})
			continue
		}

		// Horizontal rule (---, ***, ___).
		if isHorizontalRule(trimmed) {
			blocks = append(blocks, MarkdownBlock{Kind: MarkdownRule})
			i++
			continue
		}

		// Heading (H1-H4; deeper headings clamp to H4).
		if level, text, ok := parseHeading(trimmed); ok {
			blocks = append(blocks, MarkdownBlock{
				Kind:  MarkdownHeading,
				Level: level,
				Text:  text,
				Spans: parseInlineSpans(text),
			})
			i++
			continue
		}

		// Blockquote (> ...).
		if strings.HasPrefix(trimmed, ">") {
			var quoteLines []string
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				if !strings.HasPrefix(t, ">") {
					break
				}
				q := strings.TrimPrefix(t, ">")
				q = strings.TrimPrefix(q, " ")
				quoteLines = append(quoteLines, q)
				i++
			}
			text := strings.Join(quoteLines, "\n")
			blocks = append(blocks, MarkdownBlock{
				Kind:  MarkdownQuote,
				Text:  text,
				Spans: parseInlineSpans(text),
			})
			continue
		}

		// Bullet list (-, *, +) or ordered list (1. / 1)).
		if ordered, itemText, ok := parseListItem(trimmed); ok {
			var items []string
			items = append(items, itemText)
			i++
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				if t == "" {
					break
				}
				nextOrdered, nextText, nextOK := parseListItem(t)
				if !nextOK || nextOrdered != ordered {
					break
				}
				items = append(items, nextText)
				i++
			}
			blocks = append(blocks, MarkdownBlock{
				Kind:    MarkdownList,
				Ordered: ordered,
				Items:   items,
			})
			continue
		}

		// Paragraph: collect contiguous non-blank, non-block lines.
		var paraLines []string
		for i < len(lines) {
			t := strings.TrimSpace(lines[i])
			if t == "" {
				break
			}
			if _, _, isFence := parseFenceStart(t); isFence {
				break
			}
			if isHorizontalRule(t) || strings.HasPrefix(t, ">") {
				break
			}
			if _, _, isHead := parseHeading(t); isHead {
				break
			}
			if _, _, isItem := parseListItem(t); isItem {
				break
			}
			paraLines = append(paraLines, t)
			i++
		}
		text := strings.Join(paraLines, " ")
		blocks = append(blocks, MarkdownBlock{
			Kind:  MarkdownParagraph,
			Text:  text,
			Spans: parseInlineSpans(text),
		})
	}
	return blocks
}

func parseFenceStart(trimmed string) (byte, string, bool) {
	if strings.HasPrefix(trimmed, "```") {
		lang := strings.TrimSpace(strings.TrimLeft(trimmed, "`"))
		if idx := strings.IndexAny(lang, " \t"); idx >= 0 {
			lang = lang[:idx]
		}
		return '`', lang, true
	}
	if strings.HasPrefix(trimmed, "~~~") {
		lang := strings.TrimSpace(strings.TrimLeft(trimmed, "~"))
		if idx := strings.IndexAny(lang, " \t"); idx >= 0 {
			lang = lang[:idx]
		}
		return '~', lang, true
	}
	return 0, "", false
}

func isFenceEnd(trimmed string, fence byte) bool {
	if len(trimmed) < 3 {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != fence {
			return false
		}
	}
	return true
}

func isHorizontalRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	count := 0
	for i := 0; i < len(trimmed); i++ {
		switch trimmed[i] {
		case ch:
			count++
		case ' ', '\t':
			continue
		default:
			return false
		}
	}
	return count >= 3
}

func parseHeading(trimmed string) (int, string, bool) {
	if !strings.HasPrefix(trimmed, "#") {
		return 0, "", false
	}
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > 6 {
		return 0, "", false
	}
	if level >= len(trimmed) || trimmed[level] != ' ' {
		return 0, "", false
	}
	text := strings.TrimSpace(trimmed[level+1:])
	if text == "" {
		return 0, "", false
	}
	if level > 4 {
		level = 4
	}
	return level, text, true
}

func parseListItem(trimmed string) (bool, string, bool) {
	if len(trimmed) >= 2 && (trimmed[0] == '-' || trimmed[0] == '*' || trimmed[0] == '+') && trimmed[1] == ' ' {
		return false, strings.TrimSpace(trimmed[2:]), true
	}
	// Numbered list: digits followed by ". " or ") ".
	digits := 0
	for digits < len(trimmed) && trimmed[digits] >= '0' && trimmed[digits] <= '9' {
		digits++
	}
	if digits > 0 && digits+1 < len(trimmed) && (trimmed[digits] == '.' || trimmed[digits] == ')') && trimmed[digits+1] == ' ' {
		return true, strings.TrimSpace(trimmed[digits+2:]), true
	}
	return false, "", false
}

// parseInlineSpans extracts inline `code` and `[label](href)` spans while
// stripping unsafe link targets (rendering them as plain text instead).
func parseInlineSpans(s string) []MarkdownSpan {
	if s == "" {
		return nil
	}
	var spans []MarkdownSpan
	var buf strings.Builder
	flushText := func() {
		if buf.Len() > 0 {
			spans = append(spans, MarkdownSpan{Text: buf.String()})
			buf.Reset()
		}
	}

	i := 0
	for i < len(s) {
		// Inline code span: `...`
		if s[i] == '`' {
			end := strings.IndexByte(s[i+1:], '`')
			if end >= 0 {
				flushText()
				spans = append(spans, MarkdownSpan{
					Text: s[i+1 : i+1+end],
					Code: true,
				})
				i += end + 2
				continue
			}
		}
		// Markdown link: [label](href)
		if s[i] == '[' {
			closeBracket := strings.IndexByte(s[i+1:], ']')
			if closeBracket >= 0 {
				afterBracket := i + 1 + closeBracket + 1
				if afterBracket < len(s) && s[afterBracket] == '(' {
					closeParen := strings.IndexByte(s[afterBracket+1:], ')')
					if closeParen >= 0 {
						label := s[i+1 : i+1+closeBracket]
						href := strings.TrimSpace(s[afterBracket+1 : afterBracket+1+closeParen])
						flushText()
						if IsSafeLinkHref(href) {
							spans = append(spans, MarkdownSpan{Text: label, Href: href})
						} else {
							spans = append(spans, MarkdownSpan{Text: label})
						}
						i = afterBracket + 1 + closeParen + 1
						continue
					}
				}
			}
		}
		buf.WriteByte(s[i])
		i++
	}
	flushText()
	return spans
}
