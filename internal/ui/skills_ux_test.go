package ui

import (
	"slices"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/hubapi"
)

func strPtr(s string) *string { return &s }

func mustTestSlug(t *testing.T, s string) kernel.Slug {
	t.Helper()
	slug, err := kernel.NewSlug(s)
	if err != nil {
		t.Fatalf("kernel.NewSlug(%q): %v", s, err)
	}
	return slug
}

func TestSkillsGitHubProvenanceAndGrouping(t *testing.T) {
	personalSlug := mustTestSlug(t, "my-personal")
	packA := mustTestSlug(t, "pack-alpha")
	packB := mustTestSlug(t, "pack-beta")
	soloGH := mustTestSlug(t, "solo-gh")
	manualGH := mustTestSlug(t, "manual-gh")

	offAuto := false
	cat := &catalog.StoreCatalog{
		Skills: []catalog.Skill{
			{
				Home:        catalog.PrivateHome(),
				Name:        personalSlug,
				Description: "Personal workflow skill",
				Path:        "skills/my-personal/SKILL.md",
			},
			{
				Home:        catalog.PrivateHome(),
				Name:        packA,
				Description: "Alpha from multi-skill pack",
				Path:        "skills/pack-alpha/SKILL.md",
			},
			{
				Home:        catalog.PrivateHome(),
				Name:        packB,
				Description: "Beta from multi-skill pack",
				Path:        "skills/pack-beta/SKILL.md",
			},
			{
				Home:        catalog.PrivateHome(),
				Name:        soloGH,
				Description: "Single-skill GitHub import via lockfile only",
				Path:        "skills/solo-gh/SKILL.md",
			},
			{
				Home:        catalog.PrivateHome(),
				Name:        manualGH,
				Description: "Frontmatter-tracked manual skill",
				Source:      strPtr("https://github.com/org/manual-repo"),
				Path:        "skills/manual-gh/SKILL.md",
			},
		},
		Placements: catalog.Placements{
			Updates: catalog.UpdatesConfig{AutoUpdateAll: true},
			Global: map[kernel.Slug]catalog.Placement{
				manualGH: {AutoUpdate: &offAuto},
			},
		},
	}

	screen, err := BuildHubScreen(HubSource{
		Snapshot: &hubapi.Snapshot{Catalog: cat},
		Auth:     &coreui.AuthState{SignedIn: true},
		SkillSources: map[string]string{
			"private/pack-alpha": "acme/toolkit",
			"private/pack-beta":  "acme/toolkit",
			"private/solo-gh":    "solo/one-skill",
		},
		SkillUpdateStatuses: map[string]SkillUpdateStatus{
			"private/pack-alpha": {Status: "clean", Source: "acme/toolkit"},
		},
		NowUnix: 1700000000,
	}, "/skills", "")
	if err != nil {
		t.Fatalf("BuildHubScreen: %v", err)
	}

	if screen.BulkSelect == nil || screen.BulkSelect.RemoveAction != "skills_bulk_delete" {
		t.Fatalf("expected BulkSelect config with skills_bulk_delete, got %+v", screen.BulkSelect)
	}

	var yourSec, toolkitSec, soloSec, manualSec *coreui.Section
	for i := range screen.Sections {
		sec := &screen.Sections[i]
		switch sec.Title {
		case "Your skills":
			yourSec = sec
		case "From acme/toolkit":
			toolkitSec = sec
		case "From solo/one-skill":
			soloSec = sec
		case "From org/manual-repo":
			manualSec = sec
		}
	}

	if yourSec == nil {
		t.Fatalf("missing 'Your skills' section; got sections: %+v", screen.Sections)
	}
	if len(yourSec.Rows) != 1 || yourSec.Rows[0].Title != "my-personal" {
		t.Fatalf("'Your skills' must contain ONLY personal skills, got %+v", yourSec.Rows)
	}
	if !yourSec.Rows[0].Selectable {
		t.Fatalf("personal skill row must be Selectable=true")
	}

	// Verify 1-skill GitHub repo is grouped under From solo/one-skill and never blended into Your skills.
	if soloSec == nil || len(soloSec.Rows) != 1 || soloSec.Rows[0].Title != "solo-gh" {
		t.Fatalf("expected 1-skill GitHub import in 'From solo/one-skill', got %+v", soloSec)
	}
	if soloSec.Icon != "github" {
		t.Fatalf("expected GitHub icon on solo repo section, got %q", soloSec.Icon)
	}

	// Verify multi-skill pack has GroupLabel, GitHub icon, update + Auto-updates badges, and Remove group action.
	if toolkitSec == nil || len(toolkitSec.Rows) != 2 {
		t.Fatalf("expected 2 skills in 'From acme/toolkit', got %+v", toolkitSec)
	}
	if toolkitSec.GroupLabel != "Imported from GitHub" {
		t.Fatalf("expected first GitHub section GroupLabel='Imported from GitHub', got %q", toolkitSec.GroupLabel)
	}
	if toolkitSec.Icon != "github" {
		t.Fatalf("expected Icon='github' on toolkit section, got %q", toolkitSec.Icon)
	}
	var badgeLabels []string
	for _, b := range toolkitSec.Badges {
		badgeLabels = append(badgeLabels, b.Label)
	}
	if !slices.Contains(badgeLabels, "2 / 2 on") || !slices.Contains(badgeLabels, "1 update") {
		t.Fatalf("expected '2 / 2 on' and '1 update' badges on toolkit section, got %v", badgeLabels)
	}
	if slices.Contains(badgeLabels, "Auto-updates") {
		t.Fatalf("healthy auto-updating pack must omit green 'Auto-updates' pill, got %v", badgeLabels)
	}
	if toolkitSec.Count != 0 {
		t.Fatalf("expected Count=0 on GitHub pack (counter lives in Badges), got %d", toolkitSec.Count)
	}
	// Header Actions must stay empty (Disable all + Check for updates + Remove group live in OverflowActions).
	if len(toolkitSec.Actions) != 0 {
		t.Fatalf("expected empty exposed Actions on toolkit section, got %+v", toolkitSec.Actions)
	}
	var bulkAct, checkAct, rmAct *coreui.Action
	for i := range toolkitSec.OverflowActions {
		switch toolkitSec.OverflowActions[i].ID {
		case "skills_bulk_agents":
			bulkAct = &toolkitSec.OverflowActions[i]
		case "skill_updates_check":
			checkAct = &toolkitSec.OverflowActions[i]
		case "skills_bulk_delete":
			rmAct = &toolkitSec.OverflowActions[i]
		}
	}
	if bulkAct == nil || bulkAct.Label != "Disable all (2)" || bulkAct.Payload["on"] != "0" {
		t.Fatalf("expected 'Disable all (2)' in OverflowActions, got %+v", toolkitSec.OverflowActions)
	}
	if checkAct == nil || checkAct.Label != "Check for updates" {
		t.Fatalf("expected 'Check for updates' in OverflowActions, got %+v", toolkitSec.OverflowActions)
	}
	if rmAct == nil {
		t.Fatalf("expected 'Remove group…' in OverflowActions on toolkit section, got %+v", toolkitSec.OverflowActions)
	}
	if rmAct.Label != "Remove group…" || rmAct.Tone != coreui.ActionToneDanger {
		t.Fatalf("unexpected Remove group overflow action: %+v", rmAct)
	}
	if !strings.Contains(rmAct.ConfirmText, "Remove all 2 skills from acme/toolkit?") {
		t.Fatalf("unexpected ConfirmText: %q", rmAct.ConfirmText)
	}
	if !strings.Contains(rmAct.Payload["skills"], "private/pack-alpha") || !strings.Contains(rmAct.Payload["skills"], "private/pack-beta") {
		t.Fatalf("unexpected Remove group payload skills: %q", rmAct.Payload["skills"])
	}

	// Verify exception-only row badges inside From acme/toolkit and zero neutral status dots on clean rows:
	// - pack-alpha has an update -> gets 'Update' warn badge
	// - pack-beta is clean auto in an auto pack -> zero Auto/GitHub badge wall
	// - all clean rows have empty StatusTone ("")
	for _, r := range yourSec.Rows {
		if r.StatusTone != "" {
			t.Fatalf("clean personal skill %q must not have a status dot, got StatusTone=%q", r.Title, r.StatusTone)
		}
	}
	for _, r := range toolkitSec.Rows {
		if r.StatusTone != "" {
			t.Fatalf("clean pack skill %q must not have a status dot, got StatusTone=%q", r.Title, r.StatusTone)
		}
		var rBadges []string
		for _, b := range r.Badges {
			rBadges = append(rBadges, b.Label)
		}
		switch r.Title {
		case "pack-alpha":
			if !slices.Contains(rBadges, "Update") {
				t.Fatalf("expected exception 'Update' badge on pack-alpha, got %v", rBadges)
			}
		case "pack-beta":
			if slices.Contains(rBadges, "Auto") || slices.Contains(rBadges, "GitHub") {
				t.Fatalf("clean pack-beta must not repeat Auto/GitHub badge, got %v", rBadges)
			}
		}
	}

	// Verify manual repo shows enabled counter + Auto-update off badge on header and no redundant GitHub badge on its clean row.
	if manualSec == nil || len(manualSec.Badges) < 2 || manualSec.Badges[0].Label != "1 / 1 on" || manualSec.Badges[1].Label != "Auto-update off" {
		t.Fatalf("expected '1 / 1 on' and 'Auto-update off' badges on manual-repo section, got %+v", manualSec)
	}
	if len(manualSec.Rows) != 1 || len(manualSec.Rows[0].Badges) != 0 {
		t.Fatalf("expected zero repetitive row badges on clean manual-repo row, got %+v", manualSec.Rows)
	}
}

func TestSkillsPackAutoCollapseCounterAndBulkOverflow(t *testing.T) {
	allOff := skillHarnessesList()
	var skills []catalog.Skill
	sources := map[string]string{}
	globalPl := map[kernel.Slug]catalog.Placement{}

	// 6-skill large pack: 2 enabled, 4 disabled -> should auto-collapse at rest, show "2 / 6 on", and offer both Enable all (6) and Disable all (6).
	for i := 1; i <= 6; i++ {
		slug := mustTestSlug(t, "large-"+string(rune('a'+i-1)))
		skills = append(skills, catalog.Skill{
			Home: catalog.PrivateHome(),
			Name: slug,
			Path: "skills/" + slug.String() + "/SKILL.md",
		})
		sources["private/"+slug.String()] = "acme/large-pack"
		if i > 2 {
			globalPl[slug] = catalog.Placement{Off: allOff}
		}
	}
	// 6-skill pack with 1 pending update -> stays expanded!
	for i := 1; i <= 6; i++ {
		slug := mustTestSlug(t, "upd-"+string(rune('a'+i-1)))
		skills = append(skills, catalog.Skill{
			Home: catalog.PrivateHome(),
			Name: slug,
			Path: "skills/" + slug.String() + "/SKILL.md",
		})
		sources["private/"+slug.String()] = "acme/update-pack"
		globalPl[slug] = catalog.Placement{Off: allOff}
	}
	// 5-skill small pack -> stays expanded!
	for i := 1; i <= 5; i++ {
		slug := mustTestSlug(t, "small-"+string(rune('a'+i-1)))
		skills = append(skills, catalog.Skill{
			Home: catalog.PrivateHome(),
			Name: slug,
			Path: "skills/" + slug.String() + "/SKILL.md",
		})
		sources["private/"+slug.String()] = "acme/small-pack"
	}

	cat := &catalog.StoreCatalog{
		Skills: skills,
		Placements: catalog.Placements{
			Updates: catalog.UpdatesConfig{AutoUpdateAll: true},
			Global:  globalPl,
		},
	}

	screen, err := BuildHubScreen(HubSource{
		Snapshot:     &hubapi.Snapshot{Catalog: cat},
		Auth:         &coreui.AuthState{SignedIn: true},
		SkillSources: sources,
		SkillUpdateStatuses: map[string]SkillUpdateStatus{
			"private/upd-a": {Status: "clean", Source: "acme/update-pack"},
		},
		NowUnix: 1700000000,
	}, "/skills", "")
	if err != nil {
		t.Fatalf("BuildHubScreen: %v", err)
	}

	secByTitle := map[string]coreui.Section{}
	for _, sec := range screen.Sections {
		secByTitle[sec.Title] = sec
	}

	large := secByTitle["From acme/large-pack"]
	if !large.Collapsible || !large.Collapsed {
		t.Fatalf("expected 6-skill clean pack to be Collapsible=true, Collapsed=true, got %+v", large)
	}
	if large.Count != 0 || len(large.Badges) != 1 || large.Badges[0].Label != "2 / 6 on" {
		t.Fatalf("expected single '2 / 6 on' badge and Count=0 on healthy large pack, got count=%d badges=%+v", large.Count, large.Badges)
	}
	var overflowLabels []string
	for _, act := range large.OverflowActions {
		overflowLabels = append(overflowLabels, act.Label)
	}
	for _, want := range []string{"Enable all (6)", "Disable all (6)", "Check for updates", "Remove group…"} {
		if !slices.Contains(overflowLabels, want) {
			t.Fatalf("large-pack OverflowActions missing %q, got %v", want, overflowLabels)
		}
	}

	upd := secByTitle["From acme/update-pack"]
	if upd.Collapsed {
		t.Fatalf("6-skill pack with pending update must stay expanded")
	}
	if len(upd.Badges) != 2 || upd.Badges[0].Label != "0 / 6 on" || upd.Badges[1].Label != "1 update" {
		t.Fatalf("unexpected badges on update-pack: %+v", upd.Badges)
	}
	var updOverflow []string
	for _, act := range upd.OverflowActions {
		updOverflow = append(updOverflow, act.Label)
	}
	if !slices.Contains(updOverflow, "Enable all (6)") || slices.Contains(updOverflow, "Disable all (6)") {
		t.Fatalf("all-off pack should offer only Enable all (6), got %v", updOverflow)
	}

	small := secByTitle["From acme/small-pack"]
	if small.Collapsed {
		t.Fatalf("5-skill pack must stay expanded at rest")
	}

	// Filtering expands collapsed large packs on the server side too.
	filtered, fErr := BuildHubScreen(HubSource{
		Snapshot:     &hubapi.Snapshot{Catalog: cat},
		Auth:         &coreui.AuthState{SignedIn: true},
		SkillSources: sources,
		NowUnix:      1700000000,
	}, "/skills", "q=large-")
	if fErr != nil {
		t.Fatalf("BuildHubScreen filtered: %v", fErr)
	}
	for _, sec := range filtered.Sections {
		if sec.Title == "From acme/large-pack" && sec.Collapsed {
			t.Fatalf("filtered search must expand collapsed pack")
		}
	}
}

func TestSkillRowMetaExceptionsOnly(t *testing.T) {
	defSlug := mustTestSlug(t, "default-machines")
	offSlug := mustTestSlug(t, "off-machine")
	pinSlug := mustTestSlug(t, "pinned-machine")
	ctx := &buildContext{
		live: true,
		cat: &catalog.StoreCatalog{
			Skills: []catalog.Skill{
				{Home: catalog.PrivateHome(), Name: defSlug, Path: "skills/default-machines/SKILL.md"},
				{Home: catalog.PrivateHome(), Name: offSlug, Path: "skills/off-machine/SKILL.md"},
				{Home: catalog.PrivateHome(), Name: pinSlug, Path: "skills/pinned-machine/SKILL.md"},
			},
			Placements: catalog.Placements{
				Global: map[kernel.Slug]catalog.Placement{
					offSlug: {MachinesOff: []string{"laptop-a"}},
					pinSlug: {MachinesOn: []string{"workstation-b"}},
				},
			},
		},
		auth:    coreui.AuthState{SignedIn: true},
		nowUnix: 1700000000,
	}

	defRow := ctx.buildSkillListRow(ctx.cat.Skills[0], "/skills")
	if defRow.Meta != "" {
		t.Fatalf("default machine placement must omit resting Meta, got %q", defRow.Meta)
	}
	foundMachinesFact := false
	for _, f := range defRow.Details.Facts {
		if f.Key == "Machines" && f.Value == "All machines" {
			foundMachinesFact = true
		}
	}
	if !foundMachinesFact {
		t.Fatalf("expected {Key: Machines, Value: All machines} inside Details.Facts, got %+v", defRow.Details.Facts)
	}

	offRow := ctx.buildSkillListRow(ctx.cat.Skills[1], "/skills")
	if offRow.Meta != "Off on 1 machine(s)" {
		t.Fatalf("expected exception Meta for MachinesOff, got %q", offRow.Meta)
	}
	pinRow := ctx.buildSkillListRow(ctx.cat.Skills[2], "/skills")
	if pinRow.Meta != "Pinned on 1 machine(s)" {
		t.Fatalf("expected exception Meta for MachinesOn, got %q", pinRow.Meta)
	}
}

func TestSkillPackMixedAutoShowsExceptionBadgeOnly(t *testing.T) {
	a1 := mustTestSlug(t, "auto-one")
	a2 := mustTestSlug(t, "auto-two")
	m1 := mustTestSlug(t, "manual-override")
	off := false
	cat := &catalog.StoreCatalog{
		Skills: []catalog.Skill{
			{Home: catalog.PrivateHome(), Name: a1, Path: "skills/auto-one/SKILL.md"},
			{Home: catalog.PrivateHome(), Name: a2, Path: "skills/auto-two/SKILL.md"},
			{Home: catalog.PrivateHome(), Name: m1, Path: "skills/manual-override/SKILL.md"},
		},
		Placements: catalog.Placements{
			Updates: catalog.UpdatesConfig{AutoUpdateAll: true},
			Global: map[kernel.Slug]catalog.Placement{
				m1: {AutoUpdate: &off},
			},
		},
	}
	screen, err := BuildHubScreen(HubSource{
		Snapshot: &hubapi.Snapshot{Catalog: cat},
		Auth:     &coreui.AuthState{SignedIn: true},
		SkillSources: map[string]string{
			"private/auto-one":        "acme/mixed",
			"private/auto-two":        "acme/mixed",
			"private/manual-override": "acme/mixed",
		},
		NowUnix: 1700000000,
	}, "/skills", "")
	if err != nil {
		t.Fatalf("BuildHubScreen: %v", err)
	}
	var sec *coreui.Section
	for i := range screen.Sections {
		if screen.Sections[i].Title == "From acme/mixed" {
			sec = &screen.Sections[i]
		}
	}
	if sec == nil {
		t.Fatalf("missing From acme/mixed section")
	}
	for _, r := range sec.Rows {
		switch r.Title {
		case "auto-one", "auto-two":
			if len(r.Badges) != 0 {
				t.Fatalf("majority-auto row %q should have no badges, got %+v", r.Title, r.Badges)
			}
		case "manual-override":
			if len(r.Badges) != 1 || r.Badges[0].Label != "Manual" || r.Badges[0].Tone != coreui.ToneNeutral {
				t.Fatalf("manual exception row should have single 'Manual' badge, got %+v", r.Badges)
			}
		}
	}
}

func TestSkillExpandedDrawerNoDuplicateDescription(t *testing.T) {
	slug := mustTestSlug(t, "clean-drawer")
	ctx := &buildContext{
		live: true,
		cat: &catalog.StoreCatalog{
			Skills: []catalog.Skill{{
				Home:        catalog.PrivateHome(),
				Name:        slug,
				Description: "Shown once in the row subtitle, never repeated in Details.Summary.",
				Path:        "skills/clean-drawer/SKILL.md",
			}},
		},
		auth:    coreui.AuthState{SignedIn: true},
		nowUnix: 1700000000,
	}
	row := ctx.buildSkillListRow(ctx.cat.Skills[0], "/skills")
	if row.Subtitle == "" {
		t.Fatalf("expected Subtitle to carry sk.Description")
	}
	if row.Details == nil {
		t.Fatalf("expected non-nil Details")
	}
	if row.Details.Summary != "" {
		t.Fatalf("expected Details.Summary to be empty to avoid duplicating Subtitle, got %q", row.Details.Summary)
	}
}
