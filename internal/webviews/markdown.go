package webviews

import (
	"bytes"
	"html/template"
	"strings"
	"sync"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	gmhtml "github.com/yuin/goldmark/renderer/html"

	"github.com/n0mahd/mixtape/internal/core/catalog"
)

type markdownBundle struct {
	engine         goldmark.Markdown
	sanitizer      *bluemonday.Policy
	boardSanitizer *bluemonday.Policy
}

var getMarkdown = sync.OnceValue(func() markdownBundle {
	return markdownBundle{
		engine: goldmark.New(
			goldmark.WithExtensions(
				extension.Table,
				extension.Strikethrough,
				extension.TaskList,
			),
			goldmark.WithRendererOptions(
				// Allow raw HTML into the buffer so bluemonday sanitizes it identically
				// to pulldown-cmark + ammonia (stripping unsafe tags/attrs while keeping
				// safe inline tags like <kbd>, <details>, <summary>, <sub>, <sup>).
				gmhtml.WithUnsafe(),
			),
		),
		sanitizer:      buildSanitizerPolicy(),
		boardSanitizer: buildBoardSanitizerPolicy(),
	}
})

// buildBoardSanitizerPolicy builds a dedicated strict allowlist policy for
// untrusted agent/thread Markdown rendered on the Live Work Board (/board).
// Strictly forbids <img>, <script>, <iframe>, <svg>, <style>, <form>, <object>,
// <embed>, on* handlers, style=, and non-http/https/mailto URIs so agent-quoted
// text can never trigger external image fetches or tracking pixels.
func buildBoardSanitizerPolicy() *bluemonday.Policy {
	p := bluemonday.NewPolicy()

	p.AllowStandardURLs()
	p.RequireNoFollowOnLinks(false)
	p.RequireParseableURLs(true)
	p.AllowRelativeURLs(false)
	p.AllowURLSchemes("http", "https", "mailto")
	p.RequireNoReferrerOnLinks(true)

	p.AllowElements(
		"h1", "h2", "h3", "h4", "h5", "h6",
		"p", "br", "hr",
		"ul", "ol", "li",
		"blockquote", "pre", "code",
		"strong", "em", "del", "s",
		"table", "thead", "tbody", "tr", "th", "td",
		"details", "summary",
		"kbd", "sub", "sup",
		"a",
	)

	p.AllowAttrs("href").OnElements("a")
	p.AllowAttrs("start").OnElements("ol")
	p.AllowAttrs("colspan", "rowspan").OnElements("td", "th")
	p.AllowAttrs("open").OnElements("details")

	p.SkipElementsContent(
		"script", "style", "iframe", "svg",
		"noembed", "noframes", "noscript",
		"object", "applet", "form",
	)

	return p
}

// buildSanitizerPolicy mirrors ammonia::Builder::default() with
// url_relative(PassThrough) and safe URL schemes (http, https, mailto).
// Strips <script>, <iframe>, <svg>, <style>, on* handlers, style=, and
// javascript:/data:/vbscript: URIs.
func buildSanitizerPolicy() *bluemonday.Policy {
	p := bluemonday.NewPolicy()

	// Strict URL policy: only http, https, mailto, plus relative links.
	p.AllowStandardURLs()
	p.RequireNoFollowOnLinks(false)
	p.RequireParseableURLs(true)
	p.AllowRelativeURLs(true)
	p.AllowURLSchemes("http", "https", "mailto")
	// Add rel="noreferrer" on all links (promoted to "noopener noreferrer" below).
	p.RequireNoReferrerOnLinks(true)

	// Elements matching ammonia's default allowlist (excluding script/iframe/svg/style/form/object/embed).
	p.AllowElements(
		"a", "abbr", "acronym", "area", "article", "aside",
		"b", "bdi", "bdo", "blockquote", "br",
		"caption", "center", "cite", "code", "col", "colgroup",
		"data", "dd", "del", "details", "dfn", "div", "dl", "dt",
		"em",
		"figcaption", "figure", "footer",
		"h1", "h2", "h3", "h4", "h5", "h6", "header", "hgroup", "hr",
		"i", "img", "ins",
		"kbd",
		"li",
		"map", "mark",
		"nav",
		"ol",
		"p", "pre",
		"q",
		"rp", "rt", "rtc", "ruby",
		"s", "samp", "small", "span", "strike", "strong", "sub", "summary", "sup",
		"table", "tbody", "td", "th", "thead", "time", "tr", "tt",
		"u", "ul",
		"var",
		"wbr",
	)

	// Safe generic attributes matching ammonia defaults (never style=, never on*=).
	p.AllowAttrs("lang", "title").Globally()
	p.AllowAttrs("href", "hreflang").OnElements("a")
	p.AllowAttrs("cite").OnElements("blockquote", "del", "ins", "q")
	p.AllowAttrs("span").OnElements("col", "colgroup")
	p.AllowAttrs("value").OnElements("data")
	p.AllowAttrs("datetime").OnElements("del", "ins", "time")
	p.AllowAttrs("open").OnElements("details")
	p.AllowAttrs("src", "alt", "height", "width").OnElements("img")
	p.AllowAttrs("start", "reversed").OnElements("ol")
	p.AllowAttrs("colspan", "rowspan", "headers").OnElements("td", "th")
	p.AllowAttrs("abbr", "scope").OnElements("th")

	// Skip content of dangerous tags completely so script/style text doesn't leak as plain text.
	p.SkipElementsContent("script", "style", "iframe", "noembed", "noframes", "noscript", "object", "applet")

	return p
}

// RenderMarkdown converts untrusted Markdown to sanitized HTML, turning [[name]]
// wiki-links into links to /memory/<name> when name exists in memoryNames.
func RenderMarkdown(source string, memoryNames map[string]struct{}) template.HTML {
	return RenderMarkdownWithBase(source, memoryNames, "")
}

// RenderMarkdownWithBase converts untrusted Markdown to sanitized HTML, turning
// [[name]] wiki-links into prefix-safe links to <base>/memory/<name> when name
// exists in memoryNames, and demoting headings by one level (h1->h2..h5->h6) so
// rendered Markdown never introduces a second <h1> alongside the page title.
func RenderMarkdownWithBase(source string, memoryNames map[string]struct{}, base string) template.HTML {
	linked := linkWikiNamesWithBase(source, memoryNames, NormalizeBase(base))
	return toCleanHTML(linked, true)
}

// RenderArtifactMarkdown renders an artifact's standalone Markdown document
// without wiki-link rewriting or heading demotion, keeping relative links
// intact and sanitizing all HTML.
func RenderArtifactMarkdown(text string) template.HTML {
	return toCleanHTML(text, false)
}

// RenderBoardMarkdown converts untrusted agent/thread Markdown for the Live Work Board
// using a dedicated strict Bluemonday policy that strips <img> and all active/embedded
// elements, demotes headings by one level (h1->h2..h5->h6) so /board keeps a single <h1>,
// enforces target="_blank" rel="noopener noreferrer" on http/https/mailto links, and
// wraps tables in a horizontally scrollable container for narrow viewports.
func RenderBoardMarkdown(text string) template.HTML {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	prepared, citations := extractBoardCitations(text)
	md := getMarkdown()
	var buf bytes.Buffer
	buf.Grow(len(prepared) * 3 / 2)
	if err := md.engine.Convert([]byte(prepared), &buf); err != nil {
		return template.HTML(template.HTMLEscapeString(text)) //nolint:gosec // G203: explicitly HTML-escaped fallback.
	}
	clean := md.boardSanitizer.Sanitize(buf.String())
	clean = demoteHeadings(clean)
	clean = enforceBoardLinkAttrs(clean)
	clean = wrapBoardTables(clean)
	clean = substituteBoardCitations(clean, citations)
	// Safe: clean has just passed through the strict board Bluemonday allowlist sanitizer,
	// and substituted citations are strictly HTMLEscapeString-escaped static figure markup.
	return template.HTML(clean) //nolint:gosec // G203: output of strict board bluemonday sanitizer + escaped citation figures; covered by XSS tests.
}

// enforceBoardLinkAttrs ensures every sanitized <a> tag with an href carries
// target="_blank" rel="noopener noreferrer" in O(N) time.
func enforceBoardLinkAttrs(cleanHTML string) string {
	if !strings.Contains(cleanHTML, "<a ") {
		return cleanHTML
	}
	var out strings.Builder
	out.Grow(len(cleanHTML) + 64)
	rest := cleanHTML
	for {
		idx := strings.Index(rest, "<a ")
		if idx < 0 {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:idx])
		tagRest := rest[idx:]
		end := strings.IndexByte(tagRest, '>')
		if end < 0 {
			out.WriteString(tagRest)
			break
		}
		tag := tagRest[:end+1]
		if strings.Contains(tag, ` href="`) {
			if strings.Contains(tag, ` rel="noreferrer"`) {
				tag = strings.Replace(tag, ` rel="noreferrer"`, ` target="_blank" rel="noopener noreferrer"`, 1)
			} else if !strings.Contains(tag, ` rel="`) {
				tag = tag[:len(tag)-1] + ` target="_blank" rel="noopener noreferrer">`
			} else if !strings.Contains(tag, ` target="`) {
				tag = tag[:len(tag)-1] + ` target="_blank">`
			}
		}
		out.WriteString(tag)
		rest = tagRest[end+1:]
	}
	return out.String()
}

// wrapBoardTables wraps top-level sanitized <table> elements in a scrollable
// container in a single O(N) pass so wide markdown tables never cause horizontal
// overflow on narrow viewports while keeping wrapper divs strictly balanced.
func wrapBoardTables(cleanHTML string) string {
	if !strings.Contains(cleanHTML, "<") {
		return cleanHTML
	}
	var out strings.Builder
	out.Grow(len(cleanHTML) + 64)
	depth := 0
	i := 0
	n := len(cleanHTML)
	for i < n {
		rel := strings.IndexByte(cleanHTML[i:], '<')
		if rel < 0 {
			out.WriteString(cleanHTML[i:])
			break
		}
		out.WriteString(cleanHTML[i : i+rel])
		i += rel

		// Opening <table followed by '>' or ASCII whitespace (case-insensitive).
		if i+6 < n && strings.EqualFold(cleanHTML[i:i+6], "<table") && isHTMLTagBoundary(cleanHTML[i+6]) {
			endRel := strings.IndexByte(cleanHTML[i:], '>')
			if endRel < 0 {
				out.WriteString(cleanHTML[i:])
				break
			}
			tag := cleanHTML[i : i+endRel+1]
			if depth == 0 {
				out.WriteString(`<div class="board-md-table-wrap">`)
			}
			depth++
			out.WriteString(tag)
			i += endRel + 1
			continue
		}

		// Closing </table followed by '>' or ASCII whitespace (case-insensitive).
		if i+7 < n && strings.EqualFold(cleanHTML[i:i+7], "</table") && isHTMLTagBoundary(cleanHTML[i+7]) {
			endRel := strings.IndexByte(cleanHTML[i:], '>')
			if endRel < 0 {
				if depth > 0 {
					out.WriteString(cleanHTML[i:])
				}
				break
			}
			tag := cleanHTML[i : i+endRel+1]
			switch {
			case depth > 1:
				depth--
				out.WriteString(tag)
			case depth == 1:
				depth = 0
				out.WriteString(tag)
				out.WriteString(`</div>`)
			default:
				// Stray </table> at depth 0: drop it so no unmatched </div> or stray tag is emitted.
			}
			i += endRel + 1
			continue
		}

		out.WriteByte('<')
		i++
	}
	if depth > 0 {
		for range depth {
			out.WriteString("</table>")
		}
		out.WriteString("</div>")
	}
	return out.String()
}

func isHTMLTagBoundary(b byte) bool {
	return b == '>' || b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

// RenderPreviewMarkdown strips a valid YAML frontmatter block (`---\n...\n---\n`)
// and renders the body with wiki-links resolved and HTML sanitized, matching
// crates/mixtape-web/src/markdown.rs::render_preview.
func RenderPreviewMarkdown(raw string, memoryNames map[string]struct{}) template.HTML {
	_, _, body, err := catalog.SplitFrontmatter(raw)
	if err != nil {
		body = raw
	}
	if strings.TrimSpace(body) == "" {
		return ""
	}
	return RenderMarkdown(body, memoryNames)
}

func toCleanHTML(text string, demote bool) template.HTML {
	md := getMarkdown()
	var buf bytes.Buffer
	buf.Grow(len(text) * 3 / 2)
	if err := md.engine.Convert([]byte(text), &buf); err != nil {
		// Fallback to escaped plain text on unexpected renderer error.
		// Safe: HTMLEscapeString escapes all HTML metacharacters.
		return template.HTML(template.HTMLEscapeString(text)) //nolint:gosec // G203: explicitly HTML-escaped fallback.
	}
	clean := md.sanitizer.Sanitize(buf.String())
	if demote {
		clean = demoteHeadings(clean)
	}
	clean = enforceLinkRelNoopener(clean)
	// Safe: clean has just passed through bluemonday's strict allowlist sanitizer.
	return template.HTML(clean) //nolint:gosec // G203: output of bluemonday sanitizer; covered by XSS sanitizer tests.
}

// demoteHeadings shifts sanitized HTML heading tags down by one level
// (h1->h2, h2->h3, h3->h4, h4->h5, h5->h6; h6 stays h6) whenever the document
// contains any <h1> tag, in O(N) time, so rendered Markdown never emits a
// second <h1> alongside the page's single <h1> while documents that already
// start at <h2>/<h3> keep their natural outline without skipping heading levels.
func demoteHeadings(cleanHTML string) string {
	if !hasHTMLH1(cleanHTML) {
		return cleanHTML
	}
	var out strings.Builder
	out.Grow(len(cleanHTML))
	i := 0
	n := len(cleanHTML)
	for i < n {
		rel := strings.IndexByte(cleanHTML[i:], '<')
		if rel < 0 {
			out.WriteString(cleanHTML[i:])
			break
		}
		out.WriteString(cleanHTML[i : i+rel])
		i += rel

		tagEnd := findHTMLTagEnd(cleanHTML, i)
		if tagEnd < 0 {
			out.WriteString(cleanHTML[i:])
			break
		}
		tag := cleanHTML[i : tagEnd+1]
		switch {
		case len(tag) >= 4 && (tag[1] == 'h' || tag[1] == 'H') && tag[2] >= '1' && tag[2] <= '5' && isHTMLTagBoundary(tag[3]):
			out.WriteByte('<')
			out.WriteByte(tag[1])
			out.WriteByte(tag[2] + 1)
			out.WriteString(tag[3:])
		case len(tag) >= 5 && tag[1] == '/' && (tag[2] == 'h' || tag[2] == 'H') && tag[3] >= '1' && tag[3] <= '5' && isHTMLTagBoundary(tag[4]):
			out.WriteString("</")
			out.WriteByte(tag[2])
			out.WriteByte(tag[3] + 1)
			out.WriteString(tag[4:])
		default:
			out.WriteString(tag)
		}
		i = tagEnd + 1
	}
	return out.String()
}

func hasHTMLH1(cleanHTML string) bool {
	if !strings.Contains(cleanHTML, "<") {
		return false
	}
	i := 0
	n := len(cleanHTML)
	for i < n {
		rel := strings.IndexByte(cleanHTML[i:], '<')
		if rel < 0 {
			return false
		}
		i += rel
		tagEnd := findHTMLTagEnd(cleanHTML, i)
		if tagEnd < 0 {
			return false
		}
		tag := cleanHTML[i : tagEnd+1]
		if len(tag) >= 4 && (tag[1] == 'h' || tag[1] == 'H') && tag[2] == '1' && isHTMLTagBoundary(tag[3]) {
			return true
		}
		if len(tag) >= 5 && tag[1] == '/' && (tag[2] == 'h' || tag[2] == 'H') && tag[3] == '1' && isHTMLTagBoundary(tag[4]) {
			return true
		}
		i = tagEnd + 1
	}
	return false
}

func findHTMLTagEnd(s string, start int) int {
	var quote byte
	for i := start + 1; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

// enforceLinkRelNoopener ensures every sanitized <a> tag with an href carries
// rel="noopener noreferrer" (matching ammonia's link_rel(Some("noopener noreferrer"))).
// Since bluemonday re-serializes HTML5 tags cleanly with RequireNoReferrerOnLinks(true)
// and disallows author-supplied rel attributes, every linked <a> contains rel="noreferrer".
func enforceLinkRelNoopener(cleanHTML string) string {
	if !strings.Contains(cleanHTML, "<a ") {
		return cleanHTML
	}
	var out strings.Builder
	out.Grow(len(cleanHTML) + 32)
	rest := cleanHTML
	for {
		idx := strings.Index(rest, "<a ")
		if idx < 0 {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:idx])
		tagRest := rest[idx:]
		end := strings.IndexByte(tagRest, '>')
		if end < 0 {
			out.WriteString(tagRest)
			break
		}
		tag := tagRest[:end+1]
		if strings.Contains(tag, ` rel="noreferrer"`) {
			tag = strings.Replace(tag, ` rel="noreferrer"`, ` rel="noopener noreferrer"`, 1)
		} else if strings.Contains(tag, ` href="`) && !strings.Contains(tag, ` rel="`) {
			tag = tag[:len(tag)-1] + ` rel="noopener noreferrer">`
		}
		out.WriteString(tag)
		rest = tagRest[end+1:]
	}
	return out.String()
}

// linkWikiNames replaces [[name]] with [name](/memory/name) in O(N) time when
// name is a safe slug present in memoryNames.
func linkWikiNames(text string, names map[string]struct{}) string {
	return linkWikiNamesWithBase(text, names, "")
}

// linkWikiNamesWithBase replaces [[name]] with [name](<base>/memory/name) in
// O(N) time when name is a safe slug present in memoryNames.
func linkWikiNamesWithBase(text string, names map[string]struct{}, base string) string {
	if len(names) == 0 || !strings.Contains(text, "[[") {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	rest := text
	for {
		start := strings.Index(rest, "[[")
		if start < 0 {
			out.WriteString(rest)
			return out.String()
		}
		out.WriteString(rest[:start])
		after := rest[start+2:]
		end := strings.Index(after, "]]")
		if end < 0 {
			// No closing ]] anywhere after this: nothing more can link.
			out.WriteString("[[")
			out.WriteString(after)
			return out.String()
		}
		// Advance past any nested "[[" inside after[:end] so inputs like
		// strings.Repeat("[[", 100_000) + "]]" stay strictly O(N).
		if nested := strings.LastIndex(after[:end], "[["); nested >= 0 {
			out.WriteString("[[")
			out.WriteString(after[:nested])
			rest = after[nested:]
			continue
		}
		name := strings.TrimSpace(after[:end])
		if isLinkableWikiName(name, names) {
			out.WriteByte('[')
			out.WriteString(name)
			out.WriteString("](")
			out.WriteString(base)
			out.WriteString("/memory/")
			out.WriteString(name)
			out.WriteByte(')')
			rest = after[end+2:]
		} else {
			// after[:end] contains no "[[", so nothing before end+2 can open a new link.
			out.WriteString("[[")
			out.WriteString(after[:end+2])
			rest = after[end+2:]
		}
	}
}

func isLinkableWikiName(name string, names map[string]struct{}) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		isAlphaNum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !isAlphaNum && b != '-' && b != '_' && b != '.' {
			return false
		}
	}
	_, ok := names[name]
	return ok
}
