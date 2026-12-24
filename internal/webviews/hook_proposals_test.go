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
		`<div class="drawer-head proposal-actions">`,
		`class="inline-form proposal-reject"`,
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
	if strings.Contains(out, `drawer-foot proposal-actions`) {
		t.Errorf("hooks.html nil-Hook fallback must not render bottom drawer-foot actions")
	}
	idxHead := strings.Index(out, `<div class="drawer-head proposal-actions">`)
	idxReject := strings.Index(out, `aria-label="Reject hook orphan-hook"`)
	idxProblem := strings.Index(out, "Hook details could not be parsed.")
	idxCode := strings.Index(out, `class="ink-block wrap proposal-code"`)
	if idxHead < 0 || idxReject < 0 || idxProblem < 0 || idxCode < 0 || idxHead >= idxReject || idxReject >= idxProblem || idxProblem >= idxCode {
		t.Errorf("hooks.html nil-Hook fallback ordering invalid: head=%d reject=%d problem=%d code=%d", idxHead, idxReject, idxProblem, idxCode)
	}
}
