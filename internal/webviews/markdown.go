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
	engine    goldmark.Markdown
	sanitizer *bluemonday.Policy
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
		sanitizer: buildSanitizerPolicy(),
	}
})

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
	linked := linkWikiNames(source, memoryNames)
	return toCleanHTML(linked)
}

// RenderArtifactMarkdown renders an artifact's Markdown without wiki-link rewriting,
// keeping relative links intact and sanitizing all HTML.
func RenderArtifactMarkdown(text string) template.HTML {
	return toCleanHTML(text)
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

func toCleanHTML(text string) template.HTML {
	md := getMarkdown()
	var buf bytes.Buffer
	buf.Grow(len(text) * 3 / 2)
	if err := md.engine.Convert([]byte(text), &buf); err != nil {
		// Fallback to escaped plain text on unexpected renderer error.
		// Safe: HTMLEscapeString escapes all HTML metacharacters.
		return template.HTML(template.HTMLEscapeString(text)) //nolint:gosec // G203: explicitly HTML-escaped fallback.
	}
	clean := md.sanitizer.Sanitize(buf.String())
	clean = enforceLinkRelNoopener(clean)
	// Safe: clean has just passed through bluemonday's strict allowlist sanitizer.
	return template.HTML(clean) //nolint:gosec // G203: output of bluemonday sanitizer; covered by XSS sanitizer tests.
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
			out.WriteString("](/memory/")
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
