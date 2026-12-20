package webviews

import (
	"context"
	"net/http"
	"testing"
)

func TestExtractElement(t *testing.T) {
	t.Parallel()

	html := `<ul><li data-row="a"><div class="x" id="place-a"><div>in</div><!-- </div> --><span>t</span></div><div id="foot-a">f</div></li></ul>`
	got, ok := ExtractElement(html, "place-a")
	want := `<div class="x" id="place-a"><div>in</div><!-- </div> --><span>t</span></div>`
	if !ok || got != want {
		t.Fatalf("ExtractElement(place-a) = (%q, %v), want (%q, true)", got, ok, want)
	}

	got, ok = ExtractElement(html, "foot-a")
	if !ok || got != `<div id="foot-a">f</div>` {
		t.Fatalf("ExtractElement(foot-a) = (%q, %v)", got, ok)
	}

	if _, found := ExtractElement(html, "missing"); found {
		t.Fatal("expected missing ID to return false")
	}

	// Prefix of another tag's name is not that tag.
	shortTag := `<s id="k"><span>a</span><s>b</s></s>`
	got, ok = ExtractElement(shortTag, "k")
	if !ok || got != shortTag {
		t.Fatalf("ExtractElement(k) = (%q, %v), want (%q, true)", got, ok, shortTag)
	}

	// Void element closes immediately.
	voidHTML := `<p><input id="v" value="1"> after</p>`
	got, ok = ExtractElement(voidHTML, "v")
	if !ok || got != `<input id="v" value="1">` {
		t.Fatalf("ExtractElement(v) = (%q, %v)", got, ok)
	}
}

func TestWantedFragmentsAndSafeNext(t *testing.T) {
	t.Parallel()

	for _, unsafe := range []string{"", "//evil.test/skills", "https://evil.test/", "/%2f/evil", "/a%00b", "/a%5cb"} {
		if got := SafeNext(unsafe); got != "/" {
			t.Errorf("SafeNext(%q) = %q, want /", unsafe, got)
		}
	}
	if got := SafeNext("/skills?scope=shop#top"); got != "/skills?scope=shop#top" {
		t.Errorf("SafeNext valid path = %q", got)
	}

	h := http.Header{}
	h.Set("X-Mixtape-Page", "//evil.test/skills")
	h.Set("X-Mixtape-Fragments", "place-private--a")
	if _, ok := WantedFragments(h); ok {
		t.Fatal("expected external X-Mixtape-Page to be rejected")
	}

	h.Set("X-Mixtape-Page", "/skills?scope=shop")
	h.Set("X-Mixtape-Fragments", "place-private--a <script> marks-private--a")
	h.Set("X-Mixtape-Open", "private/a")
	req, ok := WantedFragments(h)
	if !ok {
		t.Fatal("expected valid fragment request")
	}
	if req.Page != "/skills?scope=shop" {
		t.Errorf("Page = %q", req.Page)
	}
	if len(req.IDs) != 2 || req.IDs[0] != "place-private--a" || req.IDs[1] != "marks-private--a" {
		t.Errorf("IDs = %v", req.IDs)
	}
	if len(req.Open) != 1 || req.Open[0] != "private/a" {
		t.Errorf("Open = %v", req.Open)
	}
}

func TestRenderFragmentsEndToEnd(t *testing.T) {
	t.Parallel()

	eng := DefaultEngine()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(FragmentInternalHeader) != "1" {
			t.Errorf("missing %s header", FragmentInternalHeader)
		}
		if rows := OpenRowsFromContext(r.Context()); len(rows) != 1 || rows[0] != "private/demo" {
			t.Errorf("unexpected open rows: %v", rows)
		}
		page := sampleSkillsPage()
		if err := eng.RenderPage(w, "skills.html", page); err != nil {
			t.Errorf("render skills.html: %v", err)
		}
	})

	headers := http.Header{}
	headers.Set("X-Mixtape-Page", "/skills?scope=global")
	headers.Set("X-Mixtape-Fragments", "place-private--demo marks-private--demo flag-private--demo")
	headers.Set("X-Mixtape-Open", "private/demo")

	frags, ok := RenderFragments(context.Background(), headers, handler)
	if !ok {
		t.Fatal("expected RenderFragments to succeed")
	}
	for _, id := range []string{"place-private--demo", "marks-private--demo", "flag-private--demo"} {
		if _, found := frags[id]; !found {
			t.Errorf("missing extracted fragment %q", id)
		}
	}
}
