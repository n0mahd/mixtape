package webviews

import (
	"strconv"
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
		if !strings.Contains(got, "<h2>Security Heading</h2>") {
			t.Fatalf("expected demoted heading preserved, got: %s", got)
		}
		if strings.Contains(got, "<h1") {
			t.Fatalf("RenderMarkdown must not emit <h1>, got: %s", got)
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
			"<h2>Heading One</h2>",
			"<h3>Heading Two</h3>",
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
		if !strings.Contains(got, "<h2>Title</h2>") {
			t.Errorf("expected demoted title in preview: %s", got)
		}
		if strings.Contains(got, "<h1") {
			t.Errorf("RenderPreviewMarkdown must not emit <h1>: %s", got)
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

	t.Run("RenderArtifactMarkdown keeps relative links and h1 without wiki-link rewriting", func(t *testing.T) {
		t.Parallel()
		got := string(RenderArtifactMarkdown("# Artifact Title\n\nSee [[known]] and [guide](./guide.html) <script>bad()</script>"))
		if !strings.Contains(got, "<h1>Artifact Title</h1>") {
			t.Errorf("standalone artifact markdown should preserve h1: %s", got)
		}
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

	t.Run("demotes h1..h5 by one level without touching h6, attributes, or code blocks", func(t *testing.T) {
		t.Parallel()
		src := strings.Join([]string{
			"# L1",
			"## L2",
			"### L3",
			"#### L4",
			"##### L5",
			"###### L6",
			`<h1 title="<h1>">Raw H1</h1>`,
			`<a href="https://example.com" title="<h1>keep</h1>">Link</a>`,
			"",
			"`<h1>code</h1>`",
		}, "\n")
		got := string(RenderMarkdown(src, nil))
		if strings.Contains(got, "<h1") || strings.Contains(got, "</h1") {
			// Check only outside attribute values: title="<h1>keep</h1>" is HTML-escaped or quoted.
			if strings.Contains(got, "<h1>L1") || strings.Contains(got, "<h1>Raw H1") {
				t.Fatalf("unexpected undemoted <h1> in:\n%s", got)
			}
		}
		for _, want := range []string{
			"<h2>L1</h2>",
			"<h3>L2</h3>",
			"<h4>L3</h4>",
			"<h5>L4</h5>",
			"<h6>L5</h6>",
			"<h6>L6</h6>",
			">Raw H1</h2>",
			`<code>&lt;h1&gt;code&lt;/h1&gt;</code>`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in:\n%s", want, got)
			}
		}

		// Documents already starting at ## / ### without any <h1> keep their levels intact.
		noH1 := string(RenderMarkdown("## Section\n\n### Subsection\n", nil))
		if !strings.Contains(noH1, "<h2>Section</h2>") || !strings.Contains(noH1, "<h3>Subsection</h3>") {
			t.Errorf("expected h2/h3 preserved when no h1 present, got:\n%s", noH1)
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

func TestRenderBoardMarkdown(t *testing.T) {
	t.Parallel()

	t.Run("strips XSS, external images, active tags, handlers, inline styles, and unsafe URIs", func(t *testing.T) {
		t.Parallel()
		src := strings.Join([]string{
			"## Summary",
			"",
			"![tracking pixel](https://evil.example/pixel.png)",
			`<img src="https://evil.example/img.png" alt="tracker" onerror="alert(1)">`,
			`<script>alert("xss")</script>`,
			`<iframe src="https://evil.example/frame"></iframe>`,
			`<svg onload="alert(2)"><circle r="10"/></svg>`,
			`<style>body{display:none}</style>`,
			`<form action="https://evil.example/steal"><input name="pw"><button>Go</button></form>`,
			`<object data="https://evil.example/obj"></object>`,
			`<embed src="https://evil.example/emb">`,
			`<p style="color:red" onclick="alert(3)">Safe text here</p>`,
			`<a href="javascript:alert(7)">raw-js</a>`,
			`<a href="data:text/html,hi">raw-data</a>`,
			`<a href="vbscript:msgbox(8)">raw-vb</a>`,
			`<a href="/auth/signout">raw-rel</a>`,
			"",
			`[js](javascript:alert(4))`,
			`[data](data:text/html;base64,PHNjcmlwdD4=)`,
			`[vb](vbscript:msgbox(6))`,
			`[rel](/auth/signout)`,
		}, "\n")

		got := string(RenderBoardMarkdown(src))
		if !strings.Contains(got, "<h2>Summary</h2>") {
			t.Fatalf("expected heading preserved when no h1 present, got:\n%s", got)
		}
		if strings.Contains(got, "<h1") {
			t.Fatalf("RenderBoardMarkdown must not emit <h1>, got:\n%s", got)
		}
		if !strings.Contains(got, "Safe text here") {
			t.Fatalf("expected safe paragraph text preserved, got:\n%s", got)
		}

		forbidden := []string{
			"<img",
			"evil.example/pixel.png",
			"evil.example/img.png",
			"<script",
			"<iframe",
			"<svg",
			"<style",
			"<form",
			"<input",
			"<object",
			"<embed",
			"onerror",
			"onload",
			"onclick",
			`style="`,
			"javascript:",
			"data:text/html",
			"vbscript:",
			`/auth/signout`,
			`alert("xss")`,
			"display:none",
		}
		lower := strings.ToLower(got)
		for _, bad := range forbidden {
			if strings.Contains(lower, strings.ToLower(bad)) {
				t.Errorf("RenderBoardMarkdown leaked forbidden substring %q:\n%s", bad, got)
			}
		}
	})

	t.Run("preserves semantic reading elements and enforces target=_blank rel=noopener noreferrer", func(t *testing.T) {
		t.Parallel()
		src := strings.Join([]string{
			"# H1",
			"### H3",
			"",
			"Paragraph with **bold**, *italic*, ~~strike~~, `code`, <kbd>⌘↵</kbd>, H<sub>2</sub>O, x<sup>2</sup>.",
			"",
			"> Quoted recommendation",
			"",
			"- bullet one",
			"- bullet two",
			"",
			"1. step one",
			"2. step two",
			"",
			"```go",
			"fmt.Println(\"ok\")",
			"```",
			"",
			"| Metric | Value |",
			"| --- | --- |",
			"| p99 | 14ms |",
			"",
			"<details><summary>More</summary><p>Detail line</p></details>",
			"",
			"Links: [HTTPS](https://example.com/pr/1), [HTTP](http://example.org/info), [Mail](mailto:dev@example.com)",
		}, "\n")

		got := string(RenderBoardMarkdown(src))
		wantParts := []string{
			"<h2>H1</h2>",
			"<h4>H3</h4>",
			"<strong>bold</strong>",
			"<em>italic</em>",
			"<del>strike</del>",
			"<code>code</code>",
			"<kbd>⌘↵</kbd>",
			"<sub>2</sub>",
			"<sup>2</sup>",
			"<blockquote>",
			"<ul>",
			"<ol>",
			"<pre><code>",
			`<div class="board-md-table-wrap"><table>`,
			"<thead>",
			"<tbody>",
			"<th>Metric</th>",
			"<td>14ms</td>",
			"</table></div>",
			"<details><summary>More</summary>",
			`<a href="https://example.com/pr/1" target="_blank" rel="noopener noreferrer">HTTPS</a>`,
			`<a href="http://example.org/info" target="_blank" rel="noopener noreferrer">HTTP</a>`,
			`<a href="mailto:dev@example.com" target="_blank" rel="noopener noreferrer">Mail</a>`,
		}
		for _, want := range wantParts {
			if !strings.Contains(got, want) {
				t.Errorf("RenderBoardMarkdown missing %q in:\n%s", want, got)
			}
		}
	})

	t.Run("empty or whitespace input returns empty HTML", func(t *testing.T) {
		t.Parallel()
		if got := RenderBoardMarkdown("   \n\t  "); got != "" {
			t.Fatalf("expected empty HTML, got %q", got)
		}
	})

	t.Run("stays linear time on hostile repeated links and brackets", func(t *testing.T) {
		t.Parallel()
		hostile := strings.Repeat("[x](https://example.com) ", 5_000) + strings.Repeat("[[", 50_000)
		start := time.Now()
		got := string(RenderBoardMarkdown(hostile))
		if !strings.Contains(got, `target="_blank" rel="noopener noreferrer"`) {
			t.Fatalf("expected rendered links in hostile input")
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("RenderBoardMarkdown took too long on hostile input: %v", elapsed)
		}
	})
}

func TestWrapBoardTables(t *testing.T) {
	t.Parallel()

	t.Run("normal markdown table wrapped in .board-md-table-wrap", func(t *testing.T) {
		t.Parallel()
		src := "| Col A | Col B |\n| --- | --- |\n| 1 | 2 |"
		got := string(RenderBoardMarkdown(src))
		wantOpen := `<div class="board-md-table-wrap"><table>`
		wantClose := `</table></div>`
		if strings.Count(got, wantOpen) != 1 {
			t.Fatalf("expected 1 %q, got:\n%s", wantOpen, got)
		}
		if strings.Count(got, wantClose) != 1 {
			t.Fatalf("expected 1 %q, got:\n%s", wantClose, got)
		}
	})

	t.Run("extra stray closing tags are dropped with balanced wrapper divs", func(t *testing.T) {
		t.Parallel()
		got := wrapBoardTables("<table></table></table>")
		want := `<div class="board-md-table-wrap"><table></table></div>`
		if got != want {
			t.Fatalf("wrapBoardTables stray close mismatch:\ngot:  %q\nwant: %q", got, want)
		}
		if strings.Count(got, `<div class="board-md-table-wrap">`) != strings.Count(got, "</div>") {
			t.Fatalf("unbalanced wrapper divs in %q", got)
		}
	})

	t.Run("unclosed table is balanced at EOF", func(t *testing.T) {
		t.Parallel()
		got := wrapBoardTables("<table><tr><td>x")
		want := `<div class="board-md-table-wrap"><table><tr><td>x</table></div>`
		if got != want {
			t.Fatalf("wrapBoardTables unclosed mismatch:\ngot:  %q\nwant: %q", got, want)
		}
		if strings.Count(got, `<div class="board-md-table-wrap">`) != strings.Count(got, "</div>") {
			t.Fatalf("unbalanced wrapper divs in %q", got)
		}
	})

	t.Run("nested tables wrap only the outer table with zero wrapper div inside table", func(t *testing.T) {
		t.Parallel()
		got := wrapBoardTables("<table><tr><td><table><tr><td>inner</td></tr></table></td></tr></table>")
		want := `<div class="board-md-table-wrap"><table><tr><td><table><tr><td>inner</td></tr></table></td></tr></table></div>`
		if got != want {
			t.Fatalf("wrapBoardTables nested mismatch:\ngot:  %q\nwant: %q", got, want)
		}
		if strings.Count(got, `<div class="board-md-table-wrap">`) != 1 || strings.Count(got, "</div>") != 1 {
			t.Fatalf("expected exactly one outer wrapper div, got %q", got)
		}
	})

	t.Run("matches case-insensitively and ignores non-table tags like <tablet>", func(t *testing.T) {
		t.Parallel()
		got := wrapBoardTables(`<tablet>x</tablet><TABLE border="1"><tr><td>a</td></tr></TABLE></TABLE>`)
		want := `<tablet>x</tablet><div class="board-md-table-wrap"><TABLE border="1"><tr><td>a</td></tr></TABLE></div>`
		if got != want {
			t.Fatalf("wrapBoardTables case/boundary mismatch:\ngot:  %q\nwant: %q", got, want)
		}
	})
}

func TestBoardCitations(t *testing.T) {
	t.Parallel()

	t.Run("renders valid T3 citation without comment and omits figcaption", func(t *testing.T) {
		t.Parallel()
		src := "[Assistant quote](t3-citation://v1/env-1/thr-2/msg-3?text=Peak+WAL+lag+14ms&start=10&end=27&prefix=before+&suffix=+after)"
		got := string(RenderBoardMarkdown(src))
		want := `<figure class="board-citation"><blockquote class="board-citation-quote">Peak WAL lag 14ms</blockquote></figure>`
		if !strings.Contains(got, want) {
			t.Fatalf("expected citation figure without figcaption:\ngot:  %s\nwant: %s", got, want)
		}
		if strings.Contains(got, "<figcaption") {
			t.Errorf("unexpected figcaption when comment omitted: %s", got)
		}
		if strings.Contains(got, "<p><figure") {
			t.Errorf("standalone citation must not be wrapped inside <p>: %s", got)
		}
	})

	t.Run("renders valid T3 citation with comment and multiple citations in one message", func(t *testing.T) {
		t.Parallel()
		c1 := "[Assistant quote](t3-citation://v1/env%2F1/thr-2/msg-3?text=First+quote&start=0&end=11&prefix=&suffix=+next&comment=Looks+solid)"
		c2 := "[Assistant quote](t3-citation://v1/env-1/thr-2/msg-4?text=Second+quote&start=5&end=17&prefix=pre&suffix=suf&comment=Please+double+check)"
		src := c1 + "\n\n" + c2 + "\n\nFollow-up **note**."
		got := string(RenderBoardMarkdown(src))
		wantParts := []string{
			`<figure class="board-citation"><blockquote class="board-citation-quote">First quote</blockquote><figcaption class="board-citation-comment">Looks solid</figcaption></figure>`,
			`<figure class="board-citation"><blockquote class="board-citation-quote">Second quote</blockquote><figcaption class="board-citation-comment">Please double check</figcaption></figure>`,
			`<p>Follow-up <strong>note</strong>.</p>`,
		}
		for _, want := range wantParts {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in:\n%s", want, got)
			}
		}
	})

	t.Run("leaves citations inside fenced code blocks and inline code spans untouched", func(t *testing.T) {
		t.Parallel()
		cit := "[Assistant quote](t3-citation://v1/env-1/thr-2/msg-3?text=hello&start=0&end=5&prefix=&suffix=)"
		src := strings.Join([]string{
			"Inline: `" + cit + "` and ``" + cit + "``.",
			"",
			"```md",
			cit,
			"```",
			"",
			"~~~text",
			cit,
			"~~~",
		}, "\n")
		got := string(RenderBoardMarkdown(src))
		if strings.Contains(got, `class="board-citation"`) {
			t.Fatalf("code spans and code fences must not render citation cards:\n%s", got)
		}
		if strings.Count(got, "t3-citation://v1/env-1/thr-2/msg-3") != 4 {
			t.Errorf("expected all 4 literal code examples preserved, got:\n%s", got)
		}
	})

	t.Run("escapes XSS payloads in both text and comment", func(t *testing.T) {
		t.Parallel()
		rawURL := "t3-citation://v1/env-1/thr-2/msg-3" +
			"?text=%3Cscript%3Ealert%281%29%3C%2Fscript%3E+%3Cimg+src%3Dx+onerror%3Dalert%281%29%3E" +
			"&start=0&end=42&prefix=&suffix=" +
			"&comment=%3Cp+style%3D%22color%3Ared%22%3Ejavascript%3Aalert%281%29%3C%2Fp%3E"
		got := string(RenderBoardMarkdown("[Assistant quote](" + rawURL + ")"))
		if !strings.Contains(got, `class="board-citation"`) {
			t.Fatalf("expected citation card rendered, got:\n%s", got)
		}
		for _, want := range []string{
			"&lt;script&gt;alert(1)&lt;/script&gt;",
			"&lt;img src=x onerror=alert(1)&gt;",
			"&lt;p style=&#34;color:red&#34;&gt;javascript:alert(1)&lt;/p&gt;",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("expected escaped payload %q in:\n%s", want, got)
			}
		}
		for _, bad := range []string{"<script", "<img", `style="`, "onerror=alert(1)>"} {
			if strings.Contains(strings.ToLower(got), strings.ToLower(bad)) {
				t.Errorf("unescaped HTML/attr %q leaked into:\n%s", bad, got)
			}
		}
	})

	t.Run("rejects malformed, oversized, extra-param, userinfo, port, hash, and bad-range citation URLs", func(t *testing.T) {
		t.Parallel()
		longText := strings.Repeat("a", 8001)
		longSeg := strings.Repeat("s", 4097)
		longAffix := strings.Repeat("p", 33)
		badURLs := []string{
			// Wrong host
			"t3-citation://v2/e/t/m?text=hi&start=0&end=2&prefix=&suffix=",
			// Userinfo
			"t3-citation://user@v1/e/t/m?text=hi&start=0&end=2&prefix=&suffix=",
			// Port
			"t3-citation://v1:8080/e/t/m?text=hi&start=0&end=2&prefix=&suffix=",
			// Fragment / trailing hash
			"t3-citation://v1/e/t/m?text=hi&start=0&end=2&prefix=&suffix=#frag",
			"t3-citation://v1/e/t/m?text=hi&start=0&end=2&prefix=&suffix=#",
			// Wrong path segment counts / empty segment
			"t3-citation://v1/e/t?text=hi&start=0&end=2&prefix=&suffix=",
			"t3-citation://v1/e/t/m/extra?text=hi&start=0&end=2&prefix=&suffix=",
			"t3-citation://v1/e//m?text=hi&start=0&end=2&prefix=&suffix=",
			// Extra or duplicate or missing query param
			"t3-citation://v1/e/t/m?text=hi&start=0&end=2&prefix=&suffix=&evil=1",
			"t3-citation://v1/e/t/m?text=hi&text=hi2&start=0&end=2&prefix=&suffix=",
			"t3-citation://v1/e/t/m?text=hi&start=0&end=2&prefix=",
			// Bad start/end
			"t3-citation://v1/e/t/m?text=hi&start=2&end=2&prefix=&suffix=",
			"t3-citation://v1/e/t/m?text=hi&start=5&end=2&prefix=&suffix=",
			"t3-citation://v1/e/t/m?text=hi&start=-1&end=2&prefix=&suffix=",
			"t3-citation://v1/e/t/m?text=hi&start=0&end=9007199254740992&prefix=&suffix=",
			"t3-citation://v1/e/t/m?text=hi&start=0&end=12345678901234567&prefix=&suffix=",
			// Empty/whitespace text
			"t3-citation://v1/e/t/m?text=+++&start=0&end=2&prefix=&suffix=",
			// Oversized fields
			"t3-citation://v1/e/t/m?text=" + longText + "&start=0&end=8001&prefix=&suffix=",
			"t3-citation://v1/e/t/m?text=hi&start=0&end=2&prefix=&suffix=&comment=" + longText,
			"t3-citation://v1/" + longSeg + "/t/m?text=hi&start=0&end=2&prefix=&suffix=",
			"t3-citation://v1/e/t/m?text=hi&start=0&end=2&prefix=" + longAffix + "&suffix=",
			"t3-citation://v1/e/t/m?text=hi&start=0&end=2&prefix=&suffix=" + longAffix,
		}
		for _, bad := range badURLs {
			if _, ok := ParseT3CitationURL(bad); ok {
				t.Errorf("ParseT3CitationURL unexpectedly accepted %q", bad)
			}
			got := string(RenderBoardMarkdown("[Assistant quote](" + bad + ")"))
			if strings.Contains(got, `class="board-citation"`) {
				t.Errorf("RenderBoardMarkdown unexpectedly rendered citation for %q: %s", bad, got)
			}
			if strings.Contains(got, `href="t3-citation:`) {
				t.Errorf("boardSanitizer must strip t3-citation: href for invalid link %q: %s", bad, got)
			}
		}
	})

	t.Run("placeholder collision safety preserves literal candidate tokens", func(t *testing.T) {
		t.Parallel()
		src := "Literal MIXTAPECIT0END stays text.\n\n[Assistant quote](t3-citation://v1/env-1/thr-2/msg-3?text=Quoted+line&start=0&end=11&prefix=&suffix=)"
		got := string(RenderBoardMarkdown(src))
		if !strings.Contains(got, "Literal MIXTAPECIT0END stays text.") {
			t.Errorf("literal placeholder text was corrupted:\n%s", got)
		}
		if !strings.Contains(got, `<figure class="board-citation"><blockquote class="board-citation-quote">Quoted line</blockquote></figure>`) {
			t.Errorf("real citation missing alongside literal placeholder:\n%s", got)
		}
	})

	t.Run("encoded placeholder collision inside citation text is never re-scanned or nested", func(t *testing.T) {
		t.Parallel()
		c0 := "[Assistant quote](t3-citation://v1/env-1/thr-2/msg-1?text=%4DIXTAPECIT1END&start=0&end=14&prefix=&suffix=)"
		c1 := "[Assistant quote](t3-citation://v1/env-1/thr-2/msg-2?text=Second+citation&start=0&end=15&prefix=&suffix=)"
		got := string(RenderBoardMarkdown(c0 + "\n\n" + c1))
		if strings.Count(got, "<figure ") != 2 {
			t.Fatalf("expected exactly 2 <figure> elements with zero nesting, got %d:\n%s", strings.Count(got, "<figure "), got)
		}
		want0 := `<figure class="board-citation"><blockquote class="board-citation-quote">MIXTAPECIT1END</blockquote></figure>`
		want1 := `<figure class="board-citation"><blockquote class="board-citation-quote">Second citation</blockquote></figure>`
		if !strings.Contains(got, want0) || !strings.Contains(got, want1) {
			t.Fatalf("expected literal MIXTAPECIT1END in first blockquote and separate second citation:\n%s", got)
		}
	})

	t.Run("chained encoded placeholder amplification attempt stays strictly linear", func(t *testing.T) {
		t.Parallel()
		const n = 20
		const k = 10
		parts := make([]string, 0, n)
		for i := range n {
			var payload string
			if i < n-1 {
				// %4D decodes to 'M', producing MIXTAPECIT<i+1>END after URL decoding.
				nextTok := "%4DIXTAPECIT" + strconv.Itoa(i+1) + "END"
				payload = strings.Repeat(nextTok+"+", k)
			} else {
				payload = "leaf+payload"
			}
			parts = append(parts, "[Assistant quote](t3-citation://v1/env-1/thr-2/msg-x?text="+payload+"&start=0&end=200&prefix=&suffix=)")
		}
		src := strings.Join(parts, "\n\n")
		got := string(RenderBoardMarkdown(src))
		if strings.Count(got, "<figure ") != n {
			t.Fatalf("expected exactly %d figures (zero amplification), got %d", n, strings.Count(got, "<figure "))
		}
		// Without single-pass replacement, K^N would be 10^19 bytes; linear output is well under 16 KB.
		if len(got) > 16*1024 {
			t.Fatalf("output unexpectedly large (%d bytes), possible amplification", len(got))
		}
	})

	t.Run("leaves citations inside 4-space and tab indented code blocks untouched", func(t *testing.T) {
		t.Parallel()
		cit := "[Assistant quote](t3-citation://v1/env-1/thr-2/msg-3?text=indented&start=0&end=8&prefix=&suffix=)"
		src := strings.Join([]string{
			"Four-space indented block:",
			"",
			"    " + cit,
			"",
			"Tab indented block:",
			"",
			"\t" + cit,
		}, "\n")
		got := string(RenderBoardMarkdown(src))
		if strings.Contains(got, `class="board-citation"`) {
			t.Fatalf("indented code blocks must not render citation cards:\n%s", got)
		}
		if strings.Count(got, "t3-citation://v1/env-1/thr-2/msg-3") != 2 {
			t.Errorf("expected both literal indented code examples preserved, got:\n%s", got)
		}
	})
}
