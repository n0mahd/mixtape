package webviews

import (
	"strings"
	"testing"
	"time"
)

func TestMarkdownSanitizer(t *testing.T) {
	t.Parallel()

	t.Run("strips dangerous tags, event handlers, inline styles, and unsafe URIs", func(t *testing.T) {
		t.Parallel()
		src := strings.Join([]string{
			"# Security Heading",
			"",
			"<script>alert(1)</script>",
			`<img src="x" onerror="alert(1)">`,
			`<a href="javascript:alert(1)">js-link</a>`,
			`<a href="data:text/html,<script>alert(1)</script>">data-link</a>`,
			`<a href="vbscript:msgbox(1)">vb-link</a>`,
			`<svg onload="alert(1)"><circle r="5"/></svg>`,
			`<iframe src="https://evil.example/frame"></iframe>`,
			`<object data="https://evil.example/obj"></object>`,
			`<p style="color:red" onclick="alert(1)">Styled paragraph</p>`,
			"",
			"[bad-md-link](javascript:alert(2))",
			"[bad-data-link](data:text/html;base64,PHNjcmlwdD4=)",
		}, "\n")

		got := string(RenderMarkdown(src, nil))
		if !strings.Contains(got, "<h1>Security Heading</h1>") {
			t.Fatalf("expected heading preserved, got: %s", got)
		}
		if !strings.Contains(got, "Styled paragraph") {
			t.Fatalf("expected paragraph text preserved, got: %s", got)
		}
		forbidden := []string{
			"<script",
			"alert(1)",
			"alert(2)",
			"onerror",
			"onload",
			"onclick",
			"javascript:",
			"vbscript:",
			"data:text/html",
			"<iframe",
			"<svg",
			"<object",
			`style="`,
		}
		for _, bad := range forbidden {
			if strings.Contains(strings.ToLower(got), strings.ToLower(bad)) {
				t.Errorf("sanitized HTML still contains forbidden substring %q:\n%s", bad, got)
			}
		}
	})

	t.Run("renders headings, code fences, tables, strikethrough, lists, blockquotes, and safe links", func(t *testing.T) {
		t.Parallel()
		src := strings.Join([]string{
			"# Heading One",
			"## Heading Two",
			"",
			"A paragraph with **bold**, *italic*, ~~strike~~, and `inline code`.",
			"",
			"> Quoted wisdom",
			"",
			"- item one",
			"- item two",
			"",
			"1. first",
			"2. second",
			"",
			"```go",
			"fmt.Println(\"hello\")",
			"```",
			"",
			"| Col A | Col B |",
			"| --- | --- |",
			"| val1 | val2 |",
			"",
			"[External](https://example.com/docs) and [Mail](mailto:hi@example.com) and [Rel](/skills/private/demo)",
		}, "\n")

		got := string(RenderMarkdown(src, nil))
		wantParts := []string{
			"<h1>Heading One</h1>",
			"<h2>Heading Two</h2>",
			"<strong>bold</strong>",
			"<em>italic</em>",
			"<del>strike</del>",
			"<code>inline code</code>",
			"<blockquote>",
			"Quoted wisdom",
			"<ul>",
			"<li>item one</li>",
			"<ol>",
			"<li>first</li>",
			"<pre><code",
			"<table>",
			"<th>Col A</th>",
			"<td>val1</td>",
			`<a href="https://example.com/docs" rel="noopener noreferrer">External</a>`,
			`<a href="mailto:hi@example.com" rel="noopener noreferrer">Mail</a>`,
			`<a href="/skills/private/demo" rel="noopener noreferrer">Rel</a>`,
		}
		for _, want := range wantParts {
			if !strings.Contains(got, want) {
				t.Errorf("expected rendered markdown to contain %q, got:\n%s", want, got)
			}
		}
	})

	t.Run("resolves known wiki links safely and leaves unknown or unsafe ones alone", func(t *testing.T) {
		t.Parallel()
		names := map[string]struct{}{
			"known-note": {},
			"deploy":     {},
		}
		got := string(RenderMarkdown("See [[known-note]], [[unknown]], and [[../etc/passwd]].", names))
		if !strings.Contains(got, `<a href="/memory/known-note" rel="noopener noreferrer">known-note</a>`) {
			t.Errorf("expected known wiki link resolved, got: %s", got)
		}
		if !strings.Contains(got, "[[unknown]]") {
			t.Errorf("expected unknown wiki link left literal, got: %s", got)
		}
		if strings.Contains(got, "/memory/..") {
			t.Errorf("path traversal wiki link must not resolve: %s", got)
		}
	})

	t.Run("RenderPreviewMarkdown strips YAML frontmatter and sanitizes", func(t *testing.T) {
		t.Parallel()
		names := map[string]struct{}{"deploy": {}}
		raw := "---\nname: demo\ndescription: A demo\n---\n# Title\n\nSee [[deploy]] and <script>alert(1)</script>.\n"
		got := string(RenderPreviewMarkdown(raw, names))
		if !strings.Contains(got, "<h1>Title</h1>") {
			t.Errorf("expected title in preview: %s", got)
		}
		if strings.Contains(got, "description: A demo") {
			t.Errorf("frontmatter leaked into preview: %s", got)
		}
		if strings.Contains(got, "<script") {
			t.Errorf("script tag leaked into preview: %s", got)
		}
		if !strings.Contains(got, `<a href="/memory/deploy" rel="noopener noreferrer">deploy</a>`) {
			t.Errorf("expected deploy wiki link in preview: %s", got)
		}
		if empty := RenderPreviewMarkdown("---\nname: only\n---\n   \n", names); empty != "" {
			t.Errorf("expected empty preview for frontmatter-only body, got %q", empty)
		}
		unclosed := string(RenderPreviewMarkdown("---\nname: draft\n# Still typing\n", names))
		if !strings.Contains(unclosed, "Still typing") {
			t.Errorf("expected unclosed frontmatter fallback to render text, got %q", unclosed)
		}
	})

	t.Run("RenderArtifactMarkdown keeps relative links without wiki-link rewriting", func(t *testing.T) {
		t.Parallel()
		got := string(RenderArtifactMarkdown("See [[known]] and [guide](./guide.html) <script>bad()</script>"))
		if !strings.Contains(got, "[[known]]") {
			t.Errorf("artifact markdown should not rewrite wiki links: %s", got)
		}
		if !strings.Contains(got, `<a href="./guide.html" rel="noopener noreferrer">guide</a>`) {
			t.Errorf("artifact markdown should keep relative links with rel: %s", got)
		}
		if strings.Contains(got, "<script") {
			t.Errorf("artifact markdown must sanitize scripts: %s", got)
		}
	})

	t.Run("unclosed brackets stay linear time", func(t *testing.T) {
		t.Parallel()
		// Test the wiki-link scanner directly at 500k unclosed brackets (must stay linear),
		// and end-to-end RenderMarkdown at 100k under race detector load.
		wikiHostile := strings.Repeat("[[", 500_000)
		wikiStart := time.Now()
		wikiGot := linkWikiNames(wikiHostile, map[string]struct{}{"x": {}})
		if len(wikiGot) != len(wikiHostile) {
			t.Fatalf("unexpected wiki output length %d != %d", len(wikiGot), len(wikiHostile))
		}
		if elapsed := time.Since(wikiStart); elapsed > 2*time.Second {
			t.Fatalf("linkWikiNames on unclosed brackets took too long: %v", elapsed)
		}

		hostile := strings.Repeat("[[", 100_000)
		start := time.Now()
		got := string(RenderMarkdown(hostile, map[string]struct{}{"x": {}}))
		if len(got) < len(hostile) {
			t.Fatalf("unexpected truncated output length %d < %d", len(got), len(hostile))
		}
		if elapsed := time.Since(start); elapsed > 15*time.Second {
			t.Fatalf("RenderMarkdown on unclosed brackets took too long: %v", elapsed)
		}
	})

	t.Run("nested brackets before closing delimiter stay linear time", func(t *testing.T) {
		t.Parallel()
		names := map[string]struct{}{"known": {}}

		hostileEmpty := strings.Repeat("[[", 100_000) + "]]"
		start := time.Now()
		gotEmpty := linkWikiNames(hostileEmpty, names)
		if gotEmpty != hostileEmpty {
			t.Fatalf("unexpected output length %d != %d", len(gotEmpty), len(hostileEmpty))
		}
		if elapsed := time.Since(start); elapsed > 1*time.Second {
			t.Fatalf("linkWikiNames on nested [[ + ]] took too long: %v", elapsed)
		}

		prefix := strings.Repeat("[[", 100_000)
		hostileMatch := prefix + "known]]"
		start = time.Now()
		gotMatch := linkWikiNames(hostileMatch, names)
		wantMatch := prefix[:len(prefix)-2] + "[known](/memory/known)"
		if gotMatch != wantMatch {
			t.Fatalf("nested [[ before valid wiki link did not resolve cleanly")
		}
		if elapsed := time.Since(start); elapsed > 1*time.Second {
			t.Fatalf("linkWikiNames on nested [[ + known]] took too long: %v", elapsed)
		}
	})
}
