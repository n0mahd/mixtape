package webviews

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

func TestHooksTemplateNilHookDetailsFallbackNeverRendersEmptyLI(t *testing.T) {
	eng, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	page := samplePage("/hooks", "Hooks")
	data := HooksPage{
		Page: page,
		PendingHooks: ProposalsSection{
			Back: "/hooks",
			Rows: []ProposalRow{{
				ID:          "prop-nil-hook",
				Title:       "orphan-hook",
				Description: "Fallback description",
				Kind:        "hook",
				Machine:     "laptop",
				Dest:        "hooks/orphan-hook",
				Code:        []ProposalCodeFile{{Path: "hook.toml", Text: "broken = ["}},
				Hook:        nil,
			}},
		},
	}
	var buf bytes.Buffer
	if err := eng.RenderPage(&buf, "hooks.html", data); err != nil {
		t.Fatalf("RenderPage(hooks.html): %v", err)
	}
	out := buf.String()
	emptyLI := regexp.MustCompile(`<li[^>]*>\s*</li>`)
	if emptyLI.MatchString(out) {
		t.Fatalf("hooks.html rendered an empty <li> when ProposalRow.Hook was nil")
	}
	for _, want := range []string{
		`<details class="row proposal hook-proposal" data-proposal="orphan-hook" data-proposal-id="prop-nil-hook"`,
		"Hook details could not be parsed.",
		`action="/proposals/prop-nil-hook/decline"`,
		`aria-label="Reject hook orphan-hook"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("hooks.html nil-Hook fallback missing %q", want)
		}
	}
	if strings.Contains(out, `/proposals/prop-nil-hook/approve`) {
		t.Errorf("hooks.html nil-Hook fallback must not render Approve buttons")
	}
}
