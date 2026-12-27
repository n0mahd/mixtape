package ui_test

import (
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/ui"
)

func TestSkillWhoGetsItEmitsCompactToggleChips(t *testing.T) {
	cat := sampleCatalog()
	// Disable Codex on code-review to test mixed active/inactive state.
	cat.Placements.Global = map[kernel.Slug]catalog.Placement{
		kernel.Slug("code-review"): {Off: []kernel.HarnessKind{kernel.HarnessCodex}},
	}

	auth := coreui.AuthState{SignedIn: true, EditUnlocked: true}
	src := ui.HubSource{
		Snapshot: &hubapi.Snapshot{Catalog: cat},
		Auth:     &auth,
		Theme:    coreui.ThemeDark,
		NowUnix:  1700000000,
	}

	// 1. Skills list drawer "Who gets it" section.
	listScr, err := ui.BuildHubScreen(src, "/skills", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/skills): %v", err)
	}
	var drawerWho *coreui.Section
	for _, sec := range listScr.Sections {
		for _, row := range sec.Rows {
			if row.Details == nil {
				continue
			}
			for i := range row.Details.Sections {
				if row.Details.Sections[i].Title == "Who gets it" {
					drawerWho = &row.Details.Sections[i]
					break
				}
			}
		}
	}
	if drawerWho == nil {
		t.Fatal("expected expanded skill drawer to contain 'Who gets it' section")
	}
	if len(drawerWho.Rows) != 0 {
		t.Fatalf("expected 'Who gets it' to use compact ToggleChips instead of %d tall Rows", len(drawerWho.Rows))
	}
	// Expect "All Agents" + 11 harnesses = 12 chips.
	if len(drawerWho.ToggleChips) != 12 {
		t.Fatalf("drawer ToggleChips len = %d, want 12 (All Agents + 11 harnesses)", len(drawerWho.ToggleChips))
	}

	allChip := drawerWho.ToggleChips[0]
	if allChip.Label != "All Agents" || allChip.Icon != "all-agents" || !allChip.Accent {
		t.Fatalf("first chip = %+v, want All Agents with icon=all-agents and accent=true", allChip)
	}
	if allChip.Active {
		t.Fatal("expected All Agents chip Active=false when Codex is disabled")
	}
	if allChip.Action == nil || allChip.Action.ID != "skill_agents" {
		t.Fatalf("All Agents action = %+v, want skill_agents", allChip.Action)
	}
	if allChip.Action.Payload["agent"] != "all" || allChip.Action.Payload["on"] != "1" {
		t.Fatalf("All Agents payload = %+v, want agent=all on=1 to enable all", allChip.Action.Payload)
	}

	seenIcons := map[string]bool{allChip.Icon: true}
	var foundCodex, foundClaude bool
	for _, ch := range drawerWho.ToggleChips[1:] {
		if ch.Icon == "" {
			t.Fatalf("chip %q missing icon slug", ch.Label)
		}
		if seenIcons[ch.Icon] {
			t.Fatalf("duplicate icon slug %q on chip %q", ch.Icon, ch.Label)
		}
		seenIcons[ch.Icon] = true
		if ch.Action == nil || ch.Action.ID != "skill_agents" {
			t.Fatalf("chip %q action = %+v, want skill_agents", ch.Label, ch.Action)
		}
		switch ch.Action.Payload["agent"] {
		case "codex":
			foundCodex = true
			if ch.Active {
				t.Fatal("expected Codex chip Active=false")
			}
			if ch.Action.Payload["on"] != "1" {
				t.Fatalf("Codex toggle payload on=%q, want 1", ch.Action.Payload["on"])
			}
		case "claude-code":
			foundClaude = true
			if !ch.Active {
				t.Fatal("expected Claude Code chip Active=true")
			}
			if ch.Action.Payload["on"] != "0" {
				t.Fatalf("Claude Code toggle payload on=%q, want 0", ch.Action.Payload["on"])
			}
		}
	}
	if !foundCodex || !foundClaude {
		t.Fatalf("missing expected harnesses: foundCodex=%v foundClaude=%v", foundCodex, foundClaude)
	}

	// 2. Skill detail aside "Who gets it" section when all harnesses are enabled.
	cat.Placements.Global = nil
	detailScr, err := ui.BuildHubScreen(src, "/skills/private/code-review", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/skills/private/code-review): %v", err)
	}
	var asideWho *coreui.Section
	for i := range detailScr.Aside {
		if detailScr.Aside[i].ID == "skill-who-gets-it" {
			asideWho = &detailScr.Aside[i]
			break
		}
	}
	if asideWho == nil {
		t.Fatal("expected skill detail aside to contain skill-who-gets-it section")
	}
	if len(asideWho.ToggleChips) != 12 {
		t.Fatalf("detail ToggleChips len = %d, want 12", len(asideWho.ToggleChips))
	}
	if !asideWho.ToggleChips[0].Active || asideWho.ToggleChips[0].Action.Payload["on"] != "0" {
		t.Fatalf("when all enabled, All Agents chip = %+v, want Active=true and on=0", asideWho.ToggleChips[0])
	}
}

func TestInstructionWhoReadsItEmitsCompactToggleChips(t *testing.T) {
	cat := sampleCatalog()
	auth := coreui.AuthState{SignedIn: true, EditUnlocked: true}
	src := ui.HubSource{
		Snapshot: &hubapi.Snapshot{Catalog: cat},
		Auth:     &auth,
		Theme:    coreui.ThemeLight,
		NowUnix:  1700000000,
	}
	scr, err := ui.BuildHubScreen(src, "/instructions", "")
	if err != nil {
		t.Fatalf("BuildHubScreen(/instructions): %v", err)
	}
	var instWho *coreui.Section
	for _, sec := range scr.Sections {
		for _, row := range sec.Rows {
			if row.Details == nil {
				continue
			}
			for i := range row.Details.Sections {
				if row.Details.Sections[i].Title == "Who reads it" {
					instWho = &row.Details.Sections[i]
					break
				}
			}
		}
	}
	if instWho == nil {
		t.Fatal("expected instruction drawer to contain 'Who reads it' section")
	}
	if len(instWho.Rows) != 0 {
		t.Fatalf("expected 'Who reads it' to use compact ToggleChips instead of %d Rows", len(instWho.Rows))
	}
	if len(instWho.ToggleChips) != 11 {
		t.Fatalf("instruction ToggleChips len = %d, want 11 harnesses", len(instWho.ToggleChips))
	}
	for _, ch := range instWho.ToggleChips {
		if ch.Icon == "" || ch.Action == nil || ch.Action.ID != "instruction_agents" {
			t.Fatalf("unexpected instruction chip: %+v", ch)
		}
	}
}
