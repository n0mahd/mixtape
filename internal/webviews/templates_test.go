package webviews

import (
	"html/template"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
)

func samplePage(section, title string) Page {
	syncState := SyncStateSynced
	uiGen := uint64(42)
	return Page{
		Title:       title,
		Section:     section,
		Totals:      "12 total",
		Hub:         "hub-box",
		Problems:    1,
		Scope:       "global",
		ShowScope:   true,
		CanSignIn:   true,
		SignedIn:    true,
		CSRF:        "test-csrf-token-value",
		EditHref:    section + "/edit",
		BackHref:    "/",
		Flash:       "Saved and committed.",
		Notice:      "A passkey was added.",
		FlashAction: "Send now",
		FlashMore: &OthersView{
			Line:  "2 notes changed outside Mixtape",
			Names: []string{"memory/a.md", "memory/b.md"},
		},
		Sync:   &syncState,
		UIGen:  &uiGen,
		Scopes: []Choice{{Value: "global", Label: "Global", Checked: true}, {Value: "shop", Label: "shop"}},
		Machines: []Choice{
			{Value: "hub-box", Label: "hub-box", Checked: true},
			{Value: "laptop", Label: "laptop"},
		},
		Nav: []NavItem{
			{Stripe: "skills", Icon: SectionIcon("Skills"), Label: "Skills", Href: "/skills", Active: section == "/skills"},
			{Stripe: "instructions", Icon: SectionIcon("Instructions"), Label: "Instructions", Href: "/instructions", Active: section == "/instructions"},
			{Stripe: "memory", Icon: SectionIcon("Memory"), Label: "Memory", Href: "/memory", Active: section == "/memory"},
			{Stripe: "hooks", Icon: SectionIcon("Hooks"), Label: "Hooks", Href: "/hooks", Active: section == "/hooks"},
			{Stripe: "mcp", Icon: SectionIcon("MCP"), Label: "MCP", Href: "/mcp", Active: section == "/mcp"},
			{Stripe: "board", Icon: SectionIcon("Board"), Label: "Board", Href: "/board", Active: section == "/board", Badge: 2},
			{Stripe: "", Icon: SectionIcon("Machines"), Label: "Machines", Href: "/machines", Active: section == "/machines", Sep: true},
		},
		RemoteOutsideHooks: []RemoteOutsideHookRow{
			{
				Name:       "guard-rm",
				Command:    "python3 ~/.claude/hooks/guard.py",
				Harness:    "Claude Code",
				HarnessID:  "claude-code",
				Icon:       AgentMarkSVG(kernel.HarnessClaudeCode),
				Event:      "PreToolUse",
				Config:     "~/.claude/settings.json",
				Timeout:    "10s",
				Machine:    "laptop",
				Key:        "remote-hook-1",
				Importable: true,
			},
		},
	}
}

func sampleRisk() Risk {
	return RiskForItem(
		[]scan.Flag{{Line: 4, Label: "Script or HTML", Reason: "Contains embedded tag"}},
		"skill:private/demo",
		"/skills/private/demo",
		nil,
	)
}

func sampleProposalRow(withHook bool) ProposalRow {
	row := ProposalRow{
		ID:          "prop-1",
		Title:       "demo-proposal",
		Description: "Adds a helpful workflow",
		Kind:        "edit",
		Machine:     "laptop",
		Project:     "shop",
		ScopeLabel:  "shop",
		Found:       "~/.claude/skills/demo/SKILL.md",
		Dest:        "skills/demo/SKILL.md",
		PreviewHTML: RenderMarkdown("# Preview\n\nLooks **good**.", nil),
		Code:        []ProposalCodeFile{{Path: "scripts/check.sh", Text: "#!/bin/sh\necho ok\n"}},
		Diffs: []ProposalDiffBlock{{
			Path:    "SKILL.md",
			IsNew:   false,
			Added:   2,
			Removed: 1,
			Lines:   []DiffLine{{Class: "add", Text: "+new line\n"}, {Class: "del", Text: "-old line\n"}},
		}},
		Binary:     []string{"icon.png"},
		Risk:       sampleRisk(),
		HasScripts: true,
		Replaces:   true,
		NeedsTap:   true,
	}
	if withHook {
		row.Hook = &HookProposalDetails{
			IsEdit:     true,
			Provenance: "laptop · Claude Code",
			Event:      "Before a tool runs",
			EventID:    "pre-tool-use",
			Matcher:    "Bash",
			Run:        "check.py",
			Timeout:    "10s",
			Harnesses:  "Claude Code",
			Machines:   "laptop",
			Diffs:      row.Diffs,
		}
	}
	return row
}

func sampleSkillPlace() SkillPlace {
	return SkillPlace{
		DOM:       "private--demo",
		Name:      "demo",
		Key:       "private/demo",
		Action:    "/skills/private/demo",
		Back:      "detail",
		MoveBack:  "/skills",
		Scope:     "global",
		Send:      true,
		AllOn:     true,
		Summary:   "2 of 2 agents",
		Badge:     "Global",
		UseMode:   "global",
		Signin:    "/signin?next=/skills/private/demo",
		CanEdit:   true,
		ShowLogin: false,
		Switches: []PlaceAgentSwitch{
			{ID: "claude-code", Name: "Claude Code", Icon: AgentMarkSVG(kernel.HarnessClaudeCode), On: true},
			{ID: "codex", Name: "Codex", Icon: AgentMarkSVG(kernel.HarnessCodex), On: false, Locked: "Managed by project", Note: "Not synced yet"},
		},
		Projects: []PlaceProjectChoice{{Name: "shop", Checked: true}},
	}
}

func sampleSkillsPage() SkillsPage {
	place := sampleSkillPlace()
	row := SkillRow{
		Name:          "demo",
		Home:          "private",
		Href:          "/skills/private/demo",
		Description:   "A demonstration skill",
		ScopeLabel:    "Global",
		ToolTag:       "git",
		Source:        "n0mahd/skills",
		DisplaySource: "n0mahd/skills",
		Author:        "n0mahd",
		Homepage:      "https://example.com/demo",
		GitHubURL:     "https://github.com/n0mahd/skills/tree/main/demo",
		Path:          "skills/demo/SKILL.md",
		Files:         2,
		AlsoGlobal:    false,
		Risk:          sampleRisk(),
		All:           true,
		Marks:         []AgentMark{{Icon: AllAgentsMarkSVG(), Label: "Every agent has it"}},
		Agents: []AgentState{
			{Icon: AgentMarkSVG(kernel.HarnessClaudeCode), Name: "Claude Code", State: "Linked", Class: "ok"},
		},
		MachineMeta:    &SkillMachineMeta{Text: "2 machines", Title: "hub-box, laptop"},
		DrawerMachines: &SkillDrawerMachines{Headline: "Synced on all machines", Detail: "2 machines", ManageHref: "/skills/private/demo#machines"},
	}
	return SkillsPage{
		Page: samplePage("/skills", "Skills"),
		V: SkillsList{
			Total:          1,
			AttentionCount: 1,
			AttentionHref:  "/skills?attention=1",
			Select:         true,
			SelectHref:     "/skills",
			NewHref:        "/skills/new",
			Back:           "/skills",
			BackEnc:        "%2Fskills",
			DrawerQuery:    "scope=global",
			Agents:         []Choice{{Value: "claude-code", Label: "Claude Code", Checked: true}},
			Destinations:   []Choice{{Value: "private", Label: "Global"}},
			Sections: []SkillSection{
				{
					ID:     "global",
					Num:    "I",
					Title:  "Global",
					Notice: "Synced to every machine.",
					Rows:   []SkillRow{row},
					Groups: []SkillGroup{{ID: "grp-gh", Source: "n0mahd/skills", Rows: []SkillRow{row}}},
				},
			},
		},
		Place: ListPlace{
			Rows: map[string]*SkillPlace{row.Href: &place},
			Open: map[string]bool{row.Href: true},
		},
		Auto: AutoUpdatesList{
			Send: true,
			Rows: map[string]*AutoUpdateRow{row.Key(): {Scope: "private", On: true, Overridden: true}},
		},
		Outside: OutsideSkillsView{
			Show:             true,
			Tidy:             "1 outside skill to review",
			MixtapeBuiltins:  1,
			Kept:             1,
			Importable:       2,
			RemoteImportable: 1,
			Rows: []OutsideSkillRow{{
				Name:    "local-skill",
				Key:     "outside:local-skill",
				State:   "import",
				Source:  "~/.claude/skills/local-skill",
				Project: "shop",
				Compare: "/import/skill/compare?key=local-skill",
				Marks:   []AgentMark{{Icon: AgentMarkSVG(kernel.HarnessClaudeCode), Label: "Claude has it"}},
			}},
			Remote: []RemoteOutsideSkillRow{{
				Name:        "remote-skill",
				Machine:     "laptop",
				Description: "Found on laptop",
				State:       "ready",
				Path:        "~/.claude/skills/remote-skill",
				ProposalID:  "prop-2",
				KeepKey:     "keep:remote-skill",
				Marks:       []AgentMark{{Icon: AgentMarkSVG(kernel.HarnessClaudeCode), Label: "Claude has it"}},
			}},
			BuiltIn: []BuiltInSkillRow{{
				Name:    "mixtape",
				State:   "mixtape",
				Flag:    "Built-in",
				Source:  "Managed by mxtp",
				Path:    "~/.agents/skills/mixtape",
				Key:     "builtin:mixtape",
				CanCopy: true,
				Marks:   []AgentMark{{Icon: AllAgentsMarkSVG(), Label: "Every agent has it"}},
			}},
		},
		Proposals: ProposalsSection{
			Back: "/skills",
			Rows: []ProposalRow{sampleProposalRow(false)},
		},
		AddGitHubHref: "/skills/add-github",
	}
}

func sampleDreamView() DreamView {
	return DreamView{
		Enabled:          true,
		ScopesSummary:    "Memory: On · Instructions: Suggest · Skills: Off",
		AnyScopeActive:   true,
		UsesSessions:     true,
		SessionThreshold: 5,
		DeepIntervalDays: 7,
		Scopes: []DreamScopeRow{
			{
				ID:    "memory",
				Label: "Memory",
				Desc:  "Merge micro-notes and prune obsolete context",
				Field: "scope_memory",
				Options: []Choice{
					{Value: "off", Label: "Off"},
					{Value: "suggest", Label: "Suggest"},
					{Value: "on", Label: "On", Checked: true},
				},
			},
		},
		Cadences: []Choice{{Value: "sessions", Label: "By sessions", Checked: true}},
		Machines: []DreamMachineChoice{{Value: "hub-box", Label: "hub-box", InstalledAgents: "claude-code", Checked: true}},
		Agents:   []DreamAgentChoice{{Value: "claude-code", Name: "Claude Code", Label: "Claude Code", Checked: true}},
		LastRun: &DreamRunView{
			Date:       "2026-12-20",
			Mode:       "Light",
			Machine:    "hub-box",
			Summary:    "Merged 2 notes",
			NotesDelta: "+1 / -2 notes",
			OK:         true,
		},
		RecentRuns: []DreamRunView{{
			Date:    "2026-12-19",
			Mode:    "Deep",
			Machine: "hub-box",
			Summary: "Clean pass",
			OK:      true,
		}},
	}
}

func sampleCookiesPage() CookiesPage {
	return CookiesPage{
		Page: samplePage("/cookies", "Cookies"),
		Show: "all",
		V: CookiesView{
			Blocklist: false,
			HubHost:   "hub.example.test",
			Q:         "",
			Shows:     []Choice{{Value: "all", Label: "All", Checked: true}, {Value: "kept", Label: "Allowed"}},
			Machines: []CookieMachineRow{
				{
					ID:            "m-1",
					Name:          "laptop",
					Role:          "both",
					ConsentSource: true,
					SinkLine:      "Synced 2m ago",
					Browsers:      []Choice{{Value: "chrome", Label: "Chrome", Checked: true}, {Value: "firefox", Label: "Firefox"}},
					Hint: &CookieHint{
						Text:             "Ready to sync",
						DesktopAction:    "Open This machine",
						Command:          "mxtp cookies launch",
						SecondaryCommand: "mxtp cookies launch --headless",
					},
				},
			},
			SharedHints: []CookieHint{{
				Text:             "Ready to receive on server-a. Open a synced browser in Mixtape Desktop → This machine on desktop, or run it headless on servers.",
				Command:          "mxtp cookies launch",
				SecondaryCommand: "mxtp cookies launch --headless",
			}},
			Rows: []CookieDomainRow{
				{
					ID:      "dom-github-com",
					Domain:  "github.com",
					InVault: true,
					Source:  "laptop",
					Sinks:   "agent-box",
					Synced:  "2m ago",
					New:     true,
					Count:   4,
					Status:  CookieStatusKept,
					HasRule: true,
				},
			},
			Discovered: []DiscoveredDomainRow{{Domain: "linear.app", Machines: []string{"laptop"}, Browsers: []string{"Chrome"}}},
		},
	}
}

func allTemplateFixtures() map[string]any {
	skillsPage := sampleSkillsPage()
	cookiesPage := sampleCookiesPage()
	cookiesOn := true
	idx0 := 0
	prNum := 178

	instrPlace := InstructionPlace{
		DOM:      "global--AGENTS-md",
		Action:   "/instructions/global/AGENTS.md/agents",
		Back:     "/instructions",
		FileName: "AGENTS.md",
		Signin:   "/signin?next=/instructions",
		Switches: []InstructionSwitch{
			{ID: "claude-code", Name: "Claude Code", Icon: AgentMarkSVG(kernel.HarnessClaudeCode), On: true, NextMode: "off", CanSilence: true, Class: "ok", State: "Reads it", BridgeHint: "Via @AGENTS.md"},
		},
		Uninstalled: []InstructionReader{
			{Icon: AgentMarkSVG(kernel.HarnessKiro), Name: "Kiro", State: "Not installed", Class: "muted"},
		},
	}
	claudeOpt := &ClaudeOption{
		Num:                "III",
		Back:               "/instructions",
		Choices:            []Choice{{Value: "alongside", Label: "Alongside CLAUDE.md", Checked: true}},
		Note:               "Applies on Claude Code >= 2.1.277",
		EffectiveAlongside: false,
	}

	machines := []Machine{
		{
			Name:    "laptop",
			Hub:     false,
			Summary: "Synced · Update 14",
			Clients: []PairedClient{
				{
					ID:          "cli-1",
					User:        "dev",
					Status:      "Synced · Update 14",
					Class:       "ok",
					Next:        "Next check in 45s",
					Version:     "mxtp 0.9.0",
					KeptEdits:   "1 local edit kept",
					SuggestRun:  true,
					Problems:    []ClientNote{{Headline: "Hook script missing", DetailText: "Could not find check.py on disk.", Whole: false}},
					Gateway:     "Gateway token active",
					GatewayLive: true,
				},
			},
			Harnesses: []HarnessLine{
				{
					Icon:         AgentMarkSVG(kernel.HarnessClaudeCode),
					Name:         "Claude Code",
					Skills:       "12 skills",
					Instructions: "Global AGENTS.md",
					Hooks:        "2 hooks · 1 paused",
					Dirs:         []string{"~/.claude/skills"},
				},
			},
			Absent: []string{"Kiro"},
		},
	}

	hookProp := sampleProposalRow(true)
	hookForm := HookForm{
		New:            true,
		Action:         "/hooks/new",
		Base:           "abc123",
		Name:           "no-rm",
		Description:    "Block destructive rm commands",
		MaxDescription: 200,
		Enabled:        true,
		Events:         []HookEventOption{{ID: "pre-tool-use", Label: "Before a tool runs", Checked: true}},
		Matcher:        "Bash",
		Timeout:        "10",
		MaxTimeout:     300,
		Mode:           "only",
		Agents:         []FormAgentChoice{{Agent: FormAgentInfo{ID: "claude-code", Name: "Claude Code", Icon: AgentMarkSVG(kernel.HarnessClaudeCode)}, Checked: true}},
		Machines:       "laptop",
		Replaces:       "python3 guard.py --token=sk-proj-01234567890123456789012345",
		Run:            "check.py",
		Script:         "#!/usr/bin/env python3\nprint('ok')\n",
		Import: HookImportState{
			Open:    true,
			Snippet: `{"hooks":{}}`,
			Choices: []HookImportChoice{{Index: 0, Name: "guard", EventLabel: "PreToolUse", Matcher: "Bash", CommandPreview: "python3 guard.py", HasWarnings: true}},
			Banner:  &HookImportBanner{Format: "Claude Code JSON", Summary: "Imported 1 hook", Notes: []string{"Normalized event"}, Warnings: []string{"Check path"}},
		},
		Preview: &HookFormPreview{Problems: []string{"Example check warning"}, Manifest: "event = \"pre-tool-use\"\n"},
	}

	mcpPage := MCPPage{
		Page: samplePage("/mcp", "MCP"),
		V: MCPView{
			MetaURL: "https://hub.example.test/gateway/all",
			PendingApprovals: []MCPPendingApproval{
				{ID: "apr-1", Server: "github", Tool: "delete_issue", Machine: "laptop", Expires: "in 5m"},
			},
			Problems: []string{"One server waiting for secret"},
			KeyFlash: "Secret saved.",
			Keys:     []MCPKeyRow{{Name: "search", Set: true, UsedBy: []string{"brave-search"}}},
			Servers: []MCPLocalServerRow{
				{
					Name:                "browser",
					Description:         "Playwright over CDP",
					Mode:                "only",
					Marks:               []FormAgentInfo{{ID: "claude-code", Name: "Claude Code", Icon: AgentMarkSVG(kernel.HarnessClaudeCode)}},
					Runs:                "npx @playwright/mcp",
					Env:                 []FactPair{{Key: "PROFILE", Value: "work"}},
					Needs:               "~/.local/bin/chromium",
					Machines:            "All machines",
					Grid:                []MCPGridRow{{Machine: "hub-box", Hub: true, Cells: []MCPGridCell{{Class: "ok", Words: "On", Icon: IconStOK}}}},
					SuggestMachineScope: true,
				},
			},
			Gateway: []MCPGatewayServerRow{
				{
					Name:        "brave-search",
					Description: "Web search via hub",
					Kind:        "Remote",
					KindIcon:    IconKindRemote,
					Mode:        "all",
					Runs:        "https://mcp.example.com/search",
					Keys:        []MCPKeyRef{{Name: "search", Set: true}},
					Tools:       "search",
					ToolCount:   3,
					Approve:     "Destructive tools",
					HealthClass: "ok",
					HealthLabel: "Healthy",
					Machines:    "All machines",
					Grid:        []MCPGridRow{{Machine: "hub-box", Hub: true, Cells: []MCPGridCell{{Class: "ok", Words: "On", Icon: IconStOK}}}},
					IsOAuth:     true,
				},
			},
			Outside: []MCPOutsideRow{
				{
					Name:              "local-mcp",
					Agent:             FormAgentInfo{ID: "claude-code", Name: "Claude Code", Icon: AgentMarkSVG(kernel.HarnessClaudeCode)},
					Machine:           "hub-box",
					File:              "~/.claude.json",
					Transport:         "stdio",
					Shown:             "npx local-mcp",
					Key:               "outside-mcp-1",
					ImportableKeyless: true,
				},
			},
			RemoteOutside: []MCPRemoteOutsideRow{
				{
					Name:               "remote-mcp",
					Agent:              FormAgentInfo{ID: "codex", Name: "Codex", Icon: AgentMarkSVG(kernel.HarnessCodex)},
					Machine:            "laptop",
					Config:             "~/.codex/config.toml",
					Transport:          "http",
					Target:             "https://mcp.example.org/mcp",
					IsRemoteURL:        true,
					HasSecrets:         true,
					SecretEnvKeys:      []string{"API_KEY"},
					ImportableKeyedURL: true,
					ReportKey:          "rk-1",
					KeepKey:            "kk-1",
				},
			},
			Agents:         []FormAgentInfo{{ID: "claude-code", Name: "Claude Code", Icon: AgentMarkSVG(kernel.HarnessClaudeCode)}},
			Base:           "abc123",
			Machines:       2,
			StOK:           IconStOK,
			StSkipped:      IconStSkipped,
			StWarn:         IconStWarn,
			StWait:         IconStWait,
			StOff:          IconStOff,
			UnifiedGateway: true,
			KLocal:         IconKindLocal,
			HubReach:       "Runs walled off on the hub",
			Key:            IconKey,
			AllAgents:      AllAgentsMarkSVG(),
		},
	}

	return map[string]any{
		// Base + partials (22)
		"base.html": NotFoundPage{Page: samplePage("/missing", "Base")},
		"_confirm_remove.html": SendRemoveArgs{
			Summary: "Delete item",
			Action:  "/items/demo/delete",
			CSRF:    "test-csrf-token-value",
			Prefix:  "Delete ",
			Name:    "demo",
			Suffix:  "?",
			Submit:  "Delete",
		},
		"_hook_proposal_row.html": HookProposalRowData{
			Page:         samplePage("/hooks", "Hooks"),
			R:            hookProp,
			H:            *hookProp.Hook,
			ProposalBack: "/hooks",
		},
		"_risk_ack.html": RiskAckData{
			Page:     samplePage("/skills", "Skills"),
			RiskItem: sampleRisk(),
			RiskBack: "/skills/private/demo",
			RiskWrap: true,
		},
		"cookies_domains.html": cookiesPage,
		"cookies_drawer.html": CookiesDrawerFragment{
			Page: samplePage("/cookies", "Cookies"),
			D: CookieDrawerView{
				ID:       "dom-github-com",
				Domain:   "github.com",
				Status:   CookieStatusKept,
				Rows:     []CookieMetaRow{{Name: "session", Path: "/", Chips: []string{"HttpOnly", "Secure"}, Expiry: "2027-01-01"}},
				Revoked:  []RevokedCookieRow{{Name: "old_tok", Path: "/api"}},
				SeenLine: "Seen on laptop",
			},
		},
		"flag_icon.html":         struct{}{},
		"from_machines.html":     ProposalsPage{Page: samplePage("/proposals", "Proposals"), From: ProposalsSection{All: true, Back: "/proposals", Rows: []ProposalRow{sampleProposalRow(false), hookProp}}},
		"info_live_sync.html":    struct{}{},
		"instruction_place.html": InstructionPlaceData{Page: samplePage("/instructions", "Instructions"), P: instrPlace},
		"machines_list.html":     MachinesListFragment{Page: samplePage("/machines", "Machines"), Machines: machines, ConfirmForget: "laptop"},
		"outside_hooks.html": HooksPage{
			Page: samplePage("/hooks", "Hooks"),
			Outside: OutsideHooksView{
				Importable: 2,
				Rows: []FoundHookRow{{
					Name:       "lint-check",
					Command:    "python3 ~/.claude/hooks/lint.py",
					Harness:    "Claude Code",
					Icon:       AgentMarkSVG(kernel.HarnessClaudeCode),
					Event:      "PreToolUse",
					Config:     "~/.claude/settings.json",
					Timeout:    "10s",
					Key:        "hook-out-1",
					Importable: true,
				}},
			},
		},
		"outside_memory.html": MemoryPage{
			Page: samplePage("/memory", "Memory"),
			Outside: OutsideMemoryView{
				Project:    "global",
				Importable: 2,
				Kept:       1,
				Groups:     []OutsideNoteGroup{{Project: "shop", Folder: "~/.claude/projects/shop/memory", Rows: []OutsideNoteRow{{File: "MEMORY.md", State: "new", Label: "New", Key: "m-1"}}}},
				Stray:      []StrayNoteGroup{{Name: "scratch", Key: "stray-1", Folder: "~/.claude/projects/scratch/memory", Rows: []StrayNoteRow{{File: "notes.md", Slug: "notes", State: "new", Label: "New", Key: "s-1"}}}},
				Remote:     []RemoteOutsideNoteRow{{File: "deploy.md", Machine: "laptop", ScopeLabel: "shop", Shown: "~/.claude/projects/shop/memory/deploy.md", State: "new", ProposalID: "prop-9", KeepKey: "rk-9"}},
			},
		},
		"outside_skills.html": skillsPage,
		"problem_icon.html":   struct{}{},
		"risk.html":           RiskPartialData{Page: samplePage("/skills", "Skills"), Risk: sampleRisk()},
		"skill_drawer.html": SkillRowData{
			Page:     skillsPage.Page,
			V:        skillsPage.V,
			Place:    skillsPage.Place,
			PlaceRow: skillsPage.Place.Row("/skills/private/demo"),
			Auto:     skillsPage.Auto,
			R:        skillsPage.V.Sections[0].Rows[0],
		},
		"skill_drawer_fragment.html": SkillDrawerFragment{
			Page:  skillsPage.Page,
			V:     skillsPage.V,
			Place: skillsPage.Place,
			Auto:  skillsPage.Auto,
			R:     skillsPage.V.Sections[0].Rows[0],
		},
		"skill_files.html": SkillFilesView{
			Scripts:    []string{"scripts/run.sh"},
			Entries:    []SkillFileEntry{{Href: "/skills/private/demo/file?p=scripts/run.sh", Rel: "scripts/run.sh", Dir: "scripts/", Leaf: "run.sh", Script: true}},
			Folder:     "skills/demo",
			AddHref:    "/skills/private/demo/file/add",
			DeleteHref: "/skills/confirm?action=delete&s=private%2Fdemo",
		},
		"skill_place.html":    SkillPlaceData{Page: skillsPage.Page, P: sampleSkillPlace()},
		"skill_row.html":      SkillRowData{Page: skillsPage.Page, V: skillsPage.V, Place: skillsPage.Place, PlaceRow: skillsPage.Place.Row("/skills/private/demo"), Auto: skillsPage.Auto, R: skillsPage.V.Sections[0].Rows[0]},
		"updates_button.html": UpdatesPage{Page: samplePage("/skills/updates", "Updates")},

		// All 52 full-page templates extending base.html
		"add_github.html": AddGitHubPage{
			Page:           samplePage("/skills", "Add from GitHub"),
			RepoInput:      "n0mahd/skills",
			Target:         "private",
			Targets:        []TargetOption{{Value: "private", Label: "Global"}},
			DiscoveredRepo: "n0mahd/skills",
			DiscoveredRef:  "main",
			SendOnSave:     true,
			Skills: []DiscoveredSkillRow{
				{Slug: "demo", Folder: "demo", Description: "A clean skill", TreeSHA: "abc123", FileCount: 2, GitHubURL: "https://github.com/n0mahd/skills/tree/main/demo"},
			},
			Rejected: []RejectedFolderRow{{Folder: "bad", Reason: "Missing SKILL.md"}},
		},
		"app_confirm.html": AppConfirmPage{
			Page:              samplePage("/signin", "Confirm action"),
			ID:                "req-1",
			Pending:           &PendingAppConfirm{Summary: "Enable cookie sync", Code: "482-910"},
			VerifyWindowLabel: "15 minutes",
		},
		"app_signin.html": AppSignInPage{
			Page: samplePage("/signin", "Approve sign-in"),
			ID:   "app-1",
			Code: "123-456",
		},
		"artifact.html": ArtifactPage{
			Page:              samplePage("/artifacts", "Design Report"),
			Title:             "Design Report",
			Slug:              "design-report",
			Description:       "Interactive report",
			Vis:               "Private",
			OpenHref:          "/a/design-report/",
			ExportHref:        "/artifacts/design-report/export.zip",
			Tab:               "preview",
			Tabs:              []ArtifactFilterLink{{Href: "/artifacts/design-report?tab=preview", Label: "Preview", Active: true}},
			Shown:             2,
			FrameSrc:          "/a/design-report/v/2/",
			Versions:          []ArtifactVersionRow{{N: 2, Selected: true, Live: true, Href: "/artifacts/design-report?v=2", By: "owner", At: "2m ago", Files: 3, Size: "12 KB"}},
			Files:             []ArtifactFileRow{{Href: "/a/design-report/v/2/index.html", Path: "index.html", MIME: "text/html", Size: "4 KB"}},
			Comments:          []ArtifactCommentRow{{ID: "c1", Version: 2, Path: "index.html", By: "owner", At: "1m ago", Body: "Looks crisp"}},
			Listener:          true,
			SharesReady:       true,
			Attached:          []ArtifactAttachedDomain{{Name: "docs.example.org", Status: "Live"}},
			AttachableDomains: []string{"preview.example.org"},
		},
		"agent_detail.html": AgentDetailPage{
			Page: samplePage("/agents", "OpenBot · Ops"),
			V: AgentDetailView{ //nolint:gosec // SecretKey is a keystore key name, not a credential.
				Slug:             "openbot-ops",
				DisplayName:      "OpenBot · Ops",
				Provider:         "OpenBot",
				ProviderID:       "openbot",
				ModeLabel:        "Synced backup (read-only)",
				Machine:          "workstation",
				Endpoint:         "https://openbot.example.test/mcp",
				SecretKey:        "openbot-ops-key",
				ExternalID:       "ob-1",
				Model:            "claude-sonnet",
				ProviderName:     "anthropic",
				PollIntervalSecs: 300,
				Sync:             AgentSyncBadge{State: "synced", LED: "live", Label: "Synced", Detail: "2m ago"},
				LastSyncText:     "2m ago",
				ActiveTab:        "identity",
				Tabs:             AgentDetailTabs("openbot-ops", "identity", 1, 1, 1, 1, 2),
				InventoryText:    "Instructions · 1 note · 1 skill · 1 routine · 1 MCP server",
				SublineText:      "workstation · claude-sonnet",
				IdentityDocs: []AgentFilePreview{{
					RelPath:   "INSTRUCTIONS.md",
					Name:      "INSTRUCTIONS",
					KindLabel: "Instructions",
					SizeLabel: "1.2 KB",
					BodyHTML:  RenderMarkdown("# OpenBot Ops\n\nRead-only backup.", nil),
					Risk:      sampleRisk(),
					Href:      "/agents/openbot-ops?file=INSTRUCTIONS.md",
					Path:      "~/Knowledge/workspaces/openbot-ops/INSTRUCTIONS.md",
				}},
				MemoryItems: []AgentMemoryEntry{{
					RelPath:   "memory/ops.md",
					Name:      "ops",
					Category:  "Memory",
					Snippet:   "Page on-call on Sev-1.",
					SizeLabel: "640 B",
					Href:      "/agents/openbot-ops?file=memory%2Fops.md",
				}},
				SkillItems: []AgentSkillEntry{{
					Name:        "daily-brief",
					Description: "Linked Mixtape skill in workspace configuration",
					Portable:    true,
					SourceLabel: "Portable",
				}},
				RoutineItems: []AgentRoutineEntry{{
					RelPath:   "routines/morning.md",
					Name:      "morning",
					Schedule:  "Every weekday at 08:00",
					Snippet:   "Summarize open tasks.",
					SizeLabel: "420 B",
					Href:      "/agents/openbot-ops?file=routines%2Fmorning.md",
				}},
				Files: []AgentFileRow{
					{RelPath: "INSTRUCTIONS.md", Name: "INSTRUCTIONS", Kind: "instruction", KindLabel: "Instructions", SizeLabel: "1.2 KB", Href: "/agents/openbot-ops?file=INSTRUCTIONS.md", Active: true},
					{RelPath: "memory/ops.md", Name: "ops", Kind: "memory", KindLabel: "Memory", SizeLabel: "640 B", Href: "/agents/openbot-ops?file=memory%2Fops.md"},
				},
				Selected: &AgentFilePreview{
					RelPath:   "INSTRUCTIONS.md",
					Name:      "INSTRUCTIONS",
					KindLabel: "Instructions",
					SizeLabel: "1.2 KB",
					BodyHTML:  RenderMarkdown("# OpenBot Ops\n\nRead-only backup.", nil),
					Risk:      sampleRisk(),
					Href:      "/agents/openbot-ops?file=INSTRUCTIONS.md",
					Path:      "~/Knowledge/workspaces/openbot-ops/INSTRUCTIONS.md",
				},
				FileCount:          2,
				MemoryCount:        1,
				SkillCount:         1,
				RoutineCount:       1,
				MCPCount:           1,
				CLISyncSnippet:     AgentCLISyncSnippet("openbot-ops", "openbot"),
				RemoveAction:       "/agents/openbot-ops/remove",
				InstructionsHref:   "/instructions?scope=agent%3Aopenbot-ops",
				MemoryHref:         "/memory?scope=agent%3Aopenbot-ops",
				MigrateHref:        "/agents/openbot-ops?migrate=1#migrate-agent",
				BundleHref:         "/agents/openbot-ops/bundle.zip",
				MigrateAction:      "/agents/openbot-ops/migrate",
				MigratePreviewHref: "/agents/openbot-ops/migrate/preview",
				MigrateUndoAction:  "/agents/openbot-ops/migrate/undo",
				OpenMigrate:        true,
				DefaultMigrateDest: "grokbot",
				MigrationTargets: []AgentMigrationTargetOpt{
					{ID: "grokbot", Title: "GrokBot", Desc: "Copy into a GrokBot workspace", Selected: true},
					{ID: "muse", Title: "Muse", Desc: "Copy into a Muse workspace"},
				},
				UndoSHA:         "0123456789abcdef0123456789abcdef01234567",
				UndoShortSHA:    "0123456789",
				MigrationBanner: "Migrated OpenBot · Ops to GrokBot.",
				Icon:            IconPersistentAgent,
			},
		},
		"agents.html": AgentsPage{
			Page: samplePage("/agents", "Agents"),
			V: AgentsListView{
				Rows: []AgentRow{{
					Slug:          "openbot-ops",
					DisplayName:   "OpenBot · Ops",
					Provider:      "OpenBot",
					ProviderID:    "openbot",
					ModeLabel:     "Backup (read-only)",
					Route:         "workstation · https://openbot.example.test/mcp",
					Machine:       "workstation",
					Sync:          AgentSyncBadge{State: "synced", LED: "live", Label: "Synced", Detail: "2m ago"},
					LastSyncText:  "2m ago",
					FileCount:     3,
					MemoryCount:   1,
					ChannelCount:  1,
					InventoryText: "Instructions · 1 note",
					Href:          "/agents/openbot-ops",
					MigrateHref:   "/agents/openbot-ops?migrate=1#migrate-agent",
					Icon:          IconPersistentAgent,
				}},
				TotalCount:      1,
				SyncedCount:     1,
				DiscoveredTotal: 1,
				Discovered: []DiscoveredAgentGroup{{
					ID:           "discover-openbot-1",
					ProviderName: "OpenBot",
					ProviderID:   "openbot",
					Machine:      "mini-box",
					Count:        1,
					ReadyLabel:   "1 agent ready",
					Open:         true,
					Items: []DiscoveredAgentItem{{
						Key:           "openbot|mini-box|alfred",
						DisplayName:   "Alfred",
						Provider:      "OpenBot",
						ProviderID:    "openbot",
						Role:          "Daily assistant",
						Machine:       "mini-box",
						CountsSummary: "Instructions · 4 notes · 2 skills",
					}},
				}},
				ImportBanner: &AgentImportBanner{
					Title:         "Imported Alfred",
					Sub:           "Workspaces are backed up in Mixtape git.",
					OpenAgentHref: "/agents/alfred",
					OpenAgentName: "Alfred",
				},
				OpenConnect: true,
				SignIn: AgentSignInForm{
					Open:         true,
					Provider:     "grokbot",
					KeystoreKeys: []string{"openbot-support-key"},
				},
				SignInHref: "/agents?signin=1#platform-signin",
				Connect: AgentConnectForm{ //nolint:gosec // SecretKey is a keystore key name, not a credential.
					DisplayName:  "OpenBot · Support",
					Slug:         "openbot-support",
					Provider:     "openbot",
					Endpoint:     "https://openbot.example.test/mcp",
					SecretKey:    "openbot-support-key",
					Providers:    AgentProvidersList("openbot"),
					Machines:     []string{"workstation"},
					KeystoreKeys: []string{"openbot-support-key"},
					CLISnippet:   AgentCLISyncSnippet("openbot-support", "openbot"),
				},
				ConnectHref:  "/agents?connect=1#connect-agent",
				CancelHref:   "/agents",
				CLISnippet:   AgentCLISyncSnippet("openbot-ops", "openbot"),
				Icon:         IconPersistentAgent,
				SubagentIcon: SectionIcon("Subagents"),
			},
		},
		"artifacts.html": ArtifactsPage{
			Page:         samplePage("/artifacts", "Artifacts"),
			Usage:        "4 MB",
			Quota:        "1 GB",
			DomainsCount: 1,
			Filters:      []ArtifactFilterLink{{Href: "/artifacts", Label: "All", Active: true}},
			EmptyLine:    "No artifacts yet.",
			Rows:         []ArtifactListRow{{Href: "/artifacts/design-report", Title: "Design Report", Slug: "design-report", Live: "v2", Updated: "2m ago", Vis: "Private", Shares: 1}},
			Deleted:      []DeletedArtifactRow{{Title: "Old Draft", Slug: "old-draft", Deleted: "1d ago"}},
		},
		"artifacts_domains.html": ArtifactsDomainsPage{
			Page:           samplePage("/artifacts", "Custom domains"),
			Listener:       true,
			ListenerNext:   "/artifacts/domains",
			Bind:           "127.0.0.1:8787",
			BindInput:      "127.0.0.1:8787",
			ShareURL:       "https://share.example.org",
			Targets:        []TargetOption{{Value: "design-report", Label: "Design Report"}},
			SelectedTarget: "design-report",
			Rows: []ArtifactDomainRow{{
				Name:        "docs.example.org",
				OK:          true,
				Status:      "Live",
				Target:      "Design Report",
				TargetValue: "design-report",
				Checked:     "1m ago",
				Points:      []string{"198.51.100.10"},
				Open:        true,
				Records:     []DNSRecordRow{{Type: "TXT", Name: "_mixtape.docs.example.org", Value: "verify-123"}},
				Snippets:    []ProxySnippet{{ID: "caddy", Label: "Caddy", Text: "docs.example.org { reverse_proxy 127.0.0.1:8787 }"}},
			}},
		},
		"artifacts_off.html": ArtifactsOffPage{Page: samplePage("/artifacts", "Artifacts")},
		"board.html": BoardPage{
			Page:              samplePage("/board", "Board"),
			ActiveTab:         "needs",
			MultiMachine:      true,
			MultiProject:      true,
			TotalNeedsCount:   1,
			ActivityBusyLabel: "Mac busy",
			ProjectOptions:    []BoardFilterOption{{Value: "", Label: "All projects", Selected: true}, {Value: "Mixtape", Label: "Mixtape"}, {Value: "Docs", Label: "Docs"}},
			MachineOptions:    []BoardFilterOption{{Value: "", Label: "All machines", Selected: true}, {Value: "m-1", Label: "laptop"}, {Value: "m-2", Label: "builder"}},
			FeatureSummaries: []BoardFeatureSummary{
				{Slug: "offline-sync", Title: "Offline Sync", StatusLabel: "Ready to deploy", Tone: "deploy", DoneCount: 3, TotalCount: 5},
			},
			ActiveLocks: []BoardActiveLock{
				{ResourceLabel: "Mac build machine", ShortLabel: "Mac", TaskLabel: "Signing the Mac app", TTLLabel: "11m left", ExpiresUnix: 1900000000},
			},
			AgentNotes: []BoardAgentNote{
				{TopicLabel: "Tests", TimeLabel: "5m ago", Segments: []BoardAgentNoteSegment{{Text: "Log scrubbed: "}, {Text: "Hidden token", IsMasked: true}}, Redacted: true},
			},
			Needs: []BoardNeedItem{
				{
					ID:                   "need-1",
					ProjectSlug:          "Mixtape",
					ProjectTitle:         "Mixtape",
					FeatureSlug:          "offline-sync",
					FeatureTitle:         "Offline Sync",
					MachineID:            "m-1",
					MachineName:          "laptop",
					KindLabel:            "Question",
					KindClass:            "tone-decision",
					UpdatedLabel:         "1m ago",
					Headline:             "Approve pure-Go webviews PR?",
					ContextSnippet:       "All 74 templates ported and verified.",
					LatestMessageHTML:    RenderBoardMarkdown("All **74 templates** ported and verified."),
					EarlierMessages:      []BoardThreadTurn{{RoleLabel: "You", RoleClass: "user", TimeLabel: "3m ago", BodyHTML: RenderBoardMarkdown("Port all templates to Go.")}},
					TotalTurns:           2,
					Branch:               "feat/t116b",
					PRURL:                "https://github.com/n0mahd/mixtape/pull/178",
					PRNumber:             &prNum,
					SubagentsLabel:       "1 subagent",
					Previews:             []BoardPreviewCard{{KindLabel: "HTML Render", Title: "preview.html", URL: "/board/preview/m-1/preview.html", IsHTML: true}},
					RemoteActionsEnabled: true,
					ThreadID:             "thr-1",
					Choices:              []string{"Approve", "Request changes"},
				},
			},
			WorkingRows: []BoardWorkstreamRow{{
				ReaderKey:            "ws:m-1:T-129d",
				ID:                   "T-129d",
				MachineID:            "m-1",
				MachineName:          "laptop",
				ProjectSlug:          "Mixtape",
				ProjectTitle:         "Mixtape",
				FeatureSlug:          "offline-sync",
				FeatureTitle:         "Offline Sync",
				Title:                "Pure-Go Hub Templates & Views",
				PhaseClass:           "working",
				LEDClass:             "pulse",
				StatusTone:           "decision",
				StatusLabel:          "Working now",
				Branch:               "feat/t129d-go-hub-templates-assets-and-views",
				Verification:         "scripts/check-go.sh",
				PRURL:                "https://github.com/n0mahd/mixtape/pull/178",
				PRNumber:             &prNum,
				ThreadID:             "thr-ws-1",
				LatestMessageHTML:    RenderBoardMarkdown("All tests green."),
				RemoteActionsEnabled: true,
			}},
			RunningThreads: []BoardThreadItem{{
				ReaderKey:            "thr:m-1:thr-live-1",
				ThreadID:             "thr-live-1",
				MachineID:            "m-1",
				MachineName:          "laptop",
				ProjectSlug:          "Mixtape",
				ProjectTitle:         "Mixtape",
				Title:                "Live background thread",
				StatusClass:          "working",
				LEDClass:             "pulse",
				StatusTone:           "ok",
				StatusLabel:          "Running",
				UpdatedLabel:         "2m ago",
				LatestMessageHTML:    RenderBoardMarkdown("Running Playwright checks."),
				RemoteActionsEnabled: true,
			}},
			Done:          []BoardDoneItem{{ReaderKey: "done:m-1:0", ProjectSlug: "Mixtape", ProjectTitle: "Mixtape", FeatureSlug: "offline-sync", FeatureTitle: "Offline Sync", MachineID: "m-1", MachineName: "laptop", Title: "Stage 2B Store", ReleaseLabel: "Live", Verification: "All checks passed", PROrCommit: "PR #177", CompletedAt: "1h ago"}},
			Machines:      []BoardMachineRow{{MachineID: "m-1", MachineName: "laptop", FreshnessClass: "live", FreshnessLabel: "Live", LastSeen: "10s ago", ProjectsCount: 2, ThreadsCount: 4, RemoteActionsEnabled: true}},
			RecentResults: []BoardReplyResult{{OK: true, Message: "Replied to Mixtape", When: "30s ago"}},
		},
		"compare.html": ComparePage{
			Page: samplePage("/skills", "Compare"),
			V: CompareView{
				Files: []CompareFileRow{{Name: "SKILL.md", State: "differs", Label: "Differs"}},
				Texts: []CompareTextBlock{{Num: "II", Name: "SKILL.md", Left: "Mixtape version", Right: "Local version"}},
				Left:  "In Mixtape",
				Right: "On this machine",
				Key:   "outside:demo",
				Take:  "/import/skill",
				Back:  "/skills",
			},
		},
		"confirm.html": ConfirmPage{
			Page:   samplePage("/skills", "Confirm delete"),
			Back:   "/skills",
			Lines:  []string{"Delete private/demo"},
			Notes:  []string{"Git keeps the history."},
			Action: "delete",
			Skills: []string{"private/demo"},
			Button: "Delete",
			Danger: true,
		},
		"cookies.html":              cookiesPage,
		"cookies_off.html":          CookiesOffPage{Page: samplePage("/cookies", "Cookies")},
		"desktop_this_machine.html": DesktopThisMachinePage{Page: samplePage("/_desktop/this-machine", "This machine"), InDesktopApp: true},
		"edit.html": EditPage{
			Page:       samplePage("/skills", "Edit SKILL.md"),
			Shown:      "skills/demo/SKILL.md",
			Base:       "abc123",
			Back:       "/skills/private/demo",
			Text:       "# Demo\n\nHello world.\n",
			Note:       "Saves as one git commit.",
			SendOnSave: true,
			Preview:    true,
		},
		"hook_form.html": HookFormPage{Page: samplePage("/hooks", "New hook"), F: hookForm, SendOnSave: true},
		"hooks.html": HooksPage{
			Page: samplePage("/hooks", "Hooks"),
			V: Hooks{
				OpenKey: "global/no-rm",
				Mixtape: []MixtapeHookRow{{
					Name:          "no-rm",
					ScopeKey:      "global",
					ScopeLabel:    "Global",
					Description:   "Guard destructive rm",
					Event:         "Before a tool runs",
					Matcher:       "Bash",
					Run:           "check.py",
					Timeout:       "10s",
					Harnesses:     "Claude Code",
					Path:          "hooks/no-rm/hook.toml",
					ScriptPreview: "#!/usr/bin/env python3\n",
					Enabled:       true,
					OK:            true,
					Risk:          sampleRisk(),
				}},
			},
			Outside:      OutsideHooksView{Importable: 1},
			PendingHooks: ProposalsSection{Back: "/hooks", Rows: []ProposalRow{hookProp}},
		},
		"instruction.html": InstructionPage{
			Page: samplePage("/instructions", "AGENTS.md"),
			V: InstructionDetail{
				DOM:         "global--AGENTS-md",
				Path:        "AGENTS.md",
				BodyHTML:    RenderMarkdown("# Global rules\n\nKeep it simple.", nil),
				RawMarkdown: "# Global rules\n\nKeep it simple.",
				Risk:        sampleRisk(),
				SizeSummary: "120 B",
				SizeHint:    "Compact",
				Place:       instrPlace,
				Claude:      claudeOpt,
				Actions:     []ActionLink{{Label: "Edit", Href: "/instructions/global/AGENTS.md/edit"}},
			},
		},
		"instruction_confirm.html": InstructionConfirmPage{
			Page:       samplePage("/instructions", "Create AGENTS.md"),
			SendOnSave: true,
			C: InstructionConfirm{
				Action:      "/instructions/global/AGENTS.md/create",
				Base:        "abc123",
				Lines:       []string{"Creates Global AGENTS.md."},
				Create:      true,
				OfferClaude: "Optional bridge",
				Undo:        "Git keeps history.",
				Back:        "/instructions",
				Button:      "Create",
			},
		},
		"instructions.html": InstructionsPage{
			Page: samplePage("/instructions", "Instructions"),
			V: InstructionsList{
				Proposals: ProposalsSection{Back: "/instructions", Rows: []ProposalRow{sampleProposalRow(false)}},
				Sections: []InstructionSection{
					{
						Num:   "I",
						Title: "Global",
						Empty: "No files yet.",
						Rows: []InstructionRow{{
							DOM:        "global--AGENTS-md",
							Name:       "AGENTS.md",
							ScopeLabel: "Global",
							Href:       "/instructions/global/AGENTS.md",
							Editable:   true,
							Risk:       sampleRisk(),
							SizeLabel:  "120 B",
							SizeTitle:  "120 bytes",
							Marks:      []AgentMark{{Icon: AllAgentsMarkSVG(), Label: "Every agent has it"}},
							Place:      instrPlace,
						}},
						Actions: []ActionLink{{Label: "Add file", Href: "/instructions/global/new"}},
					},
				},
				OwnNum:     "II",
				Own:        []OwnRow{{Agent: "Claude Code", Href: "/instructions/own/claude", Shown: "~/.claude/CLAUDE.md", Note: "Separate file", Icon: AgentMarkSVG(kernel.HarnessClaudeCode)}},
				RemoteOwn:  []RemoteOwnRow{{Machine: "laptop", Agent: "Codex", AgentID: "codex", Icon: AgentMarkSVG(kernel.HarnessCodex), Shown: "~/.codex/AGENTS.md", SizeLabel: "200 B", State: "new", ProposalID: "prop-8", KeepKey: "kk-8"}},
				Importable: 2,
				Kept:       1,
				Claude:     claudeOpt,
			},
		},
		"machines.html": MachinesPage{
			Page:         samplePage("/machines", "Machines"),
			Machines:     machines,
			PairCode:     "ABCD-1234",
			PairHubURL:   "https://hub.example.test",
			PairDeepLink: "mixtape://pair?hub=https://hub.example.test&code=ABCD-1234",
			// Safe: static minimal test SVG placeholder.
			PairQRSVG:   template.HTML(`<svg viewBox="0 0 10 10" aria-hidden="true"><rect width="10" height="10"/></svg>`),
			PairCommand: "curl -fsSL https://hub.example.test/install | sh -s -- ABCD-1234",
			T3Tip:       &T3OverlayTip{Machines: "laptop"},
		},
		"mcp.html":          mcpPage,
		"mcp_activity.html": MCPActivityPage{Page: samplePage("/mcp", "Gateway activity"), PendingCount: 1, Servers: []string{"brave-search"}, Machines: []string{"laptop"}, Rows: []MCPActivityRow{{When: "2m ago", Server: "brave-search", Tool: "search", Machine: "laptop", VerdictClass: "badge-ok", VerdictLabel: "Allowed", Duration: "42ms", CallRef: "call_123"}}},
		"mcp_approve.html": MCPApprovePage{
			Page: samplePage("/mcp", "Review tool request"),
			Req: &MCPApprovalDetail{
				ID:              "apr-1",
				CallRef:         "call_123",
				Machine:         "laptop",
				Server:          "github",
				Tool:            "delete_issue",
				StateLabel:      "Pending",
				Expires:         "in 5m",
				ArgumentsPretty: `{"issue": 42}`,
				Pending:         true,
			},
		},
		"mcp_bring_key.html": MCPBringKeyPage{
			Page:            samplePage("/mcp", "Move secret"),
			KeyField:        "env.API_KEY",
			File:            "~/.claude.json",
			Name:            "brave-search",
			Kind:            "remote",
			Entry:           "[servers.brave-search]\nkind = \"remote\"\n",
			RemovesOriginal: true,
			AgentName:       "Claude Code",
			CopyAt:          "~/.claude.json.bak",
			After:           "Your key now lives in the hub keystore.",
			Agent:           "claude-code",
			Hash:            "deadbeef",
			Base:            "abc123",
		},
		"mcp_connect.html": MCPConnectPage{
			Page:        samplePage("/mcp", "Connect credential"),
			RequestedBy: "laptop",
			Note:        "Needed for search",
			SecretName:  "search",
			LinkID:      "lnk-1",
		},
		"mcp_form.html": MCPFormPage{
			Page:       samplePage("/mcp", "Add MCP server"),
			SendOnSave: true,
			F: MCPForm{
				Base:             "abc123",
				Kind:             "remote",
				Name:             "brave-search",
				Description:      "Web search",
				URL:              "https://mcp.example.com/mcp",
				AuthMode:         "key",
				Secrets:          []MCPSecretChoice{{Name: "search", Set: true}},
				KeySelect:        "search",
				HeaderMode:       "bearer",
				Mode:             "all",
				Agents:           []FormAgentChoice{{Agent: FormAgentInfo{ID: "claude-code", Name: "Claude Code", Icon: AgentMarkSVG(kernel.HarnessClaudeCode)}, Checked: true}},
				MachinesMode:     "all",
				Machines:         []MCPMachineChoice{{Name: "laptop", Checked: true, Paired: true}},
				HasGatewayPolicy: true,
			},
		},
		"mcp_tools.html": MCPToolsPage{
			Page:           samplePage("/mcp", "brave-search tools"),
			Server:         "brave-search",
			Kind:           "Remote",
			HealthClass:    "ok",
			HealthLabel:    "Healthy",
			CheckedWhen:    "1m ago",
			IsOAuth:        true,
			OAuthConnected: true,
			TryTool:        "search",
			TryInput:       `{"q":"mixtape"}`,
			TryOutput:      `{"results":[]}`,
			Tools:          []MCPToolRow{{Name: "search", Description: "Search the web", EffectLabel: "Read-only", Params: "q: string", SchemaPretty: `{"type":"object"}`, SampleJSON: `{"q":""}`}},
		},
		"memory.html": MemoryPage{
			Page:  samplePage("/memory", "Memory"),
			Dream: sampleDreamView(),
			From:  ProposalsSection{Back: "/memory", Rows: []ProposalRow{sampleProposalRow(false)}},
			V: MemoryList{
				Select:     true,
				SelectHref: "/memory",
				Back:       "/memory",
				Total:      1,
				Hosts:      []Choice{{Value: "", Label: "All hosts", Checked: true}},
				Kinds:      []Choice{{Value: "", Label: "All", Checked: true}},
				Rows: []MemoryRow{{
					Name:        "deploy",
					File:        "memory/deploy.md",
					Href:        "/memory/deploy",
					Description: "Deployment checklist",
					Source:      &AgentMark{Icon: AgentMarkSVG(kernel.HarnessClaudeCode), Label: "Claude Code"},
					Risk:        sampleRisk(),
					Host:        "hub-box",
					Kind:        "Reference",
					KindClass:   "kind-ref",
				}},
			},
			Outside: OutsideMemoryView{Project: "global", Importable: 1, Groups: []OutsideNoteGroup{{Project: "shop", Folder: "~/.claude/projects/shop/memory", Rows: []OutsideNoteRow{{File: "MEMORY.md", State: "new", Label: "New", Key: "m-1"}}}}},
		},
		"memory_confirm.html": MemoryConfirmPage{
			Page:    samplePage("/memory", "Delete notes"),
			Back:    "/memory",
			Targets: []MemoryConfirmTarget{{Name: "deploy", File: "memory/deploy.md"}},
			Button:  "Delete 1 note",
		},
		"memory_page.html": MemoryDetailPage{
			Page: samplePage("/memory", "deploy"),
			V: MemoryDetail{
				Name:        "deploy",
				File:        "memory/deploy.md",
				CopySlug:    "deploy-copy",
				Description: "Deployment notes",
				BodyHTML:    RenderMarkdown("# Deploy\n\nSee [[index]].", map[string]struct{}{"index": {}}),
				RawMarkdown: "# Deploy\n\nSee [[index]].",
				Risk:        sampleRisk(),
				Source:      &AgentMark{Icon: AgentMarkSVG(kernel.HarnessClaudeCode), Label: "Claude Code"},
				Kind:        "Reference",
				KindClass:   "kind-ref",
				Host:        "hub-box",
				Path:        "memory/deploy.md",
				Import:      &MemoryImport{Key: "m-1", Scope: "global", SigninHref: "/signin"},
				CanDelete:   true,
				Links:       []LinkRow{{Name: "index", Exists: true}},
				Backlinks:   []string{"index"},
			},
		},
		"not_found.html": NotFoundPage{Page: samplePage("/missing", "Not found")},
		"oauth_authorize.html": OAuthAuthorizePage{
			Page:                samplePage("/oauth", "Connect App"),
			ClientName:          "Claude Desktop",
			RedirectOrigin:      "https://claude.ai",
			ClientID:            "client-123",
			RedirectURI:         "https://claude.ai/callback",
			CodeChallenge:       "challenge",
			CodeChallengeMethod: "S256",
			RequestedScope:      "read_write",
			Resource:            "https://hub.example.test/mcp",
			State:               "state-1",
			AllowWrite:          true,
		},
		"overview.html": OverviewPage{
			Page:       samplePage("/", "Mixtape"),
			BoardNeeds: &BoardOverviewBanner{Count: 2, TopHeadline: "Review Go templates", TopContext: "Mixtape · laptop"},
			Start: &StartGuide{
				Done: 1,
				Steps: []StartStep{
					{Num: 1, Title: "Create passkey", Detail: "Done", Done: true, OfferKind: OfferNone},
					{Num: 2, Title: "Turn on background sync", Detail: "One passkey tap", Primary: true, OfferKind: OfferVerify},
					{Num: 3, Title: "Pair a machine", Detail: "Connect your laptop", OfferKind: OfferLink, OfferLbl: "Add a machine", OfferHref: "/machines"},
				},
			},
			SyncNotice: &SyncNotice{Kind: SyncNoticeNeedsTap, Text: "1 new passkey waits to be sent"},
			Held:       []HeldUpdate{{Name: "demo", Href: "/skills/updates/private/demo", Reason: "Edited locally", Source: "n0mahd/skills", Flags: []string{"Script"}}},
			V: Overview{
				Tiles:    []Tile{{Stripe: "skills", Label: "Skills", Count: 12, Detail: "10 global · 2 in projects", Href: "/skills"}},
				Problems: []ProblemRow{{Path: "hooks/broken/hook.toml", Message: "Missing script"}},
				Repairs:  []HookRepairRow{{Name: "guard", Action: "script", Script: "~/.local/bin/guard.sh"}},
				Flagged:  []FlaggedItem{{What: "Skill", Name: "demo", Summary: "Script or HTML", Href: "/skills/private/demo"}},
				Notices: []Notice{
					{Text: "Background sync paused", Href: "/settings#sync", Action: "Open", Category: NoticeCategorySync},
					{Text: "1 skill needs Claude link", Href: "/skills", Action: "Open", Category: NoticeCategoryAttention},
					{Text: "2 notes on laptop aren't in Mixtape yet", Href: "/memory#outside", Action: "Import", Category: NoticeCategoryIncoming},
				},
			},
		},
		"proposals.html": ProposalsPage{
			Page: samplePage("/proposals", "Proposals"),
			From: ProposalsSection{All: true, Back: "/proposals", Rows: []ProposalRow{sampleProposalRow(false), hookProp}},
		},
		"routine_detail.html": RoutineDetailPage{
			Page: func() Page {
				p := samplePage("/settings", "Nightly Digest")
				p.IsDetail = true
				p.BackHref = "/routines"
				p.Totals = "Mon/Wed/Fri at 09:00"
				return p
			}(),
			V: RoutineDetailView{
				Slug:              "devbox-nightly-digest-a1b2c3",
				Title:             "Nightly Digest",
				Source:            "T3 Code",
				SourceID:          "t3",
				Machine:           "devbox",
				Project:           "mixtape",
				ExternalID:        "task-001",
				ScheduleText:      "Mon/Wed/Fri at 09:00",
				ScheduleType:      "Fixed time",
				Timezone:          "UTC",
				Enabled:           true,
				ExecutionSummary:  "full-access · default · new_thread",
				WorkspaceSummary:  "worktree · base: origin/main · from origin",
				ModelSummary:      "anthropic / claude-sonnet (reasoning: medium)",
				HasWebhookTrigger: true,
				WebhookNote:       WebhookBackupNotice,
				Sync:              RoutineSyncBadge{State: "drift", LED: "locked", Label: "Drift", Detail: "Local edits preserved"},
				LastSyncText:      "5m ago",
				DriftNotice:       "Local backup files were edited in git since the last sync.",
				PromptHTML:        RenderMarkdown("# Nightly Digest\n\nSummarize open PRs.\n", nil),
				PromptPath:        "~/Knowledge/routines/devbox-nightly-digest-a1b2c3/PROMPT.md",
				PromptSize:        "42 B",
				HasGateScript:     true,
				GateContent:       "#!/bin/sh\necho ok\n",
				GatePath:          "~/Knowledge/routines/devbox-nightly-digest-a1b2c3/gate.sh",
				GateSize:          "18 B",
				GateRisk:          sampleRisk(),
				GateOpenByDefault: true,
				GateNonExecNotice: GateBackupNotice,
				RemoveAction:      "/routines/devbox-nightly-digest-a1b2c3/remove",
				CLISnippet:        RoutineDetailCLISnippet("devbox-nightly-digest-a1b2c3"),
				Icon:              IconRoutines,
			},
		},
		"routines.html": RoutinesPage{
			Page: func() Page {
				p := samplePage("/settings", "T3 Code tasks")
				p.IsDetail = true
				p.BackHref = "/settings#t3-routines"
				p.Totals = "1 task"
				return p
			}(),
			V: RoutinesListView{
				T3BackupEnabled: true,
				Filters: []RoutineFilterPill{
					{Label: "All", Href: "/routines", Active: true, Count: 1},
					{Label: "T3 Code", Href: "/routines?source=t3", Count: 1},
				},
				ActiveFilter: "all",
				GlobalRows: []RoutineRow{{
					Slug:              "devbox-nightly-digest-a1b2c3",
					Title:             "Nightly Digest",
					Source:            "T3 Code",
					SourceID:          "t3",
					Machine:           "devbox",
					Project:           "mixtape",
					ScheduleText:      "Mon/Wed/Fri at 09:00",
					Enabled:           true,
					HasGateScript:     true,
					HasWebhookTrigger: true,
					WebhookNote:       WebhookBackupNotice,
					Sync:              RoutineSyncBadge{State: "synced", LED: "live", Label: "Synced", Detail: "2m ago"},
					LastSyncText:      "2m ago",
					Href:              "/routines/devbox-nightly-digest-a1b2c3",
					Icon:              IconRoutines,
				}},
				TotalCount:  1,
				ShownCount:  1,
				GlobalCount: 1,
				CLISnippet:  RoutineCLISnippet(),
				Icon:        IconRoutines,
			},
		},
		"send_check.html": SendCheckPage{Page: samplePage("/send", "Check next update")},
		"send_review.html": SendReviewPage{
			Page:       samplePage("/send", "Review update"),
			ID:         "pend-1",
			Next:       "/?sent=1",
			Back:       "/",
			Code:       "A1B2-C3D4",
			Keys:       []ReviewKeyRow{{Added: true, Text: "Added Laptop passkey"}},
			Trusted:    []string{"Laptop"},
			Builds:     []ReviewBuildRow{{Target: "linux/amd64", Text: "sha256:abcdef"}},
			BuildsNum:  "II",
			ShowHooks:  true,
			HooksNum:   "III",
			Hooks:      []ReviewHookRow{{New: true, Name: "no-rm", Description: "Guard rm", When: "PreToolUse", Matcher: "Bash", Carries: []string{"check.py"}, Outside: []string{"/usr/local/bin/x"}, Machines: "laptop", Files: []ReviewFileView{{Name: "check.py", Text: "#!/bin/sh\n"}}}},
			MCPNum:     "IV",
			MCP:        []ReviewMCPRow{{New: true, Name: "browser", Description: "Playwright", Facts: []FactPair{{Key: "Command", Value: "npx"}}}},
			FlaggedNum: "V",
			Flagged:    []ReviewFlaggedFile{{Name: "skills/demo/SKILL.md", Risk: sampleRisk()}},
			Others:     &OthersView{Line: "1 note changed", Names: []string{"memory/deploy.md"}},
		},
		"settings.html": SettingsPage{
			Page:                 samplePage("/settings", "Settings"),
			Sync:                 &SettingsSyncView{State: SyncStateSynced, Problem: "", NeedsTap: ""},
			AutoUpdateAll:        true,
			PushAfterSave:        false,
			HubVersion:           "0.9.0",
			HubUpdateStatus:      "Up to date",
			HubUpdateAvailable:   true,
			HubUpdateActionLabel: "Update to v0.9.1",
			OffersSend:           true,
			Waiting:              "2 unsent edits",
			Updates:              []UpdateHistoryRow{{Number: 14, Date: "2026-12-20", Passkey: "Laptop", Summary: "Updated demo skill", AutoSynced: true}},
			Keys:                 []SettingsKeyRow{{ID: "k1", Name: "Laptop", Added: "2026-12-01", LastUsed: "just now"}, {ID: "k2", Name: "Phone", Added: "2026-12-02", LastUsed: "yesterday"}},
			PasskeyVerification: PasskeyVerificationView{
				CurrentSecs:  900,
				Options:      []PasskeyWindowOption{{Secs: 0, Label: "Every time"}, {Secs: 900, Label: "15 minutes", Selected: true}},
				UnlockedLeft: "12m",
			},
			NewToken:                  &NewCLITokenView{Name: "workstation", Command: "mxtp login https://hub.example.test", Token: "example-cli-output"},
			Tokens:                    []CLITokenRow{{ID: "t1", Name: "workstation", Created: "2026-12-10", LastUsed: "1h ago"}},
			RemoteMCPURL:              "https://hub.example.test/mcp",
			OAuthProtectedResourceURL: "https://hub.example.test/.well-known/oauth-protected-resource",
			OAuthAuthServerURL:        "https://hub.example.test/.well-known/oauth-authorization-server",
			ConnectedApps:             []ConnectedAppRow{{ID: "app1", Name: "Claude Desktop", ScopeLabel: "Read & write", Created: "2026-12-15", LastUsed: "5m ago"}},
			Dream:                     sampleDreamView(),
			Subagents:                 true,
			Cookies:                   &cookiesOn,
			Artifacts:                 &SettingsArtifactsView{Enabled: true, Listener: true, DomainsActive: 1, DomainsTotal: 1, Bind: "127.0.0.1:8787", BindInput: "127.0.0.1:8787", ShareURL: "https://share.example.org", Usage: "4 MB", Quota: "1 GB", Percent: 1},
			T3BackupEnabled:           true,
			RoutinesCount:             1,
			GatewaySummary:            GatewayUseSummary{Total: 10, Allowed: 9, Denied: 1, LatestServer: "brave-search", LatestTool: "search", LatestWhen: "1m ago", LatestAllowed: true},
		},
		"signin.html": SignInPage{
			Page:     samplePage("/signin", "Sign in"),
			Mode:     SignInModeSignIn,
			Login:    "owner@example.test",
			TimeLeft: "14m",
			Next:     "/",
		},
		"skill.html": SkillPage{
			Page: samplePage("/skills", "demo"),
			P:    sampleSkillPlace(),
			V: SkillDetail{
				Name:        "demo",
				Home:        "private",
				Description: "A demonstration skill",
				BodyHTML:    RenderMarkdown("# Demo\n\nInstructions here.", nil),
				RawMarkdown: "# Demo\n\nInstructions here.",
				CopySlug:    "demo-copy",
				LivesIn:     "Global",
				Path:        "skills/demo/SKILL.md",
				Source:      "n0mahd/skills",
				Author:      "n0mahd",
				Homepage:    "https://example.com/demo",
				GitHubURL:   "https://github.com/n0mahd/skills/tree/main/demo",
				Requires:    []string{"git"},
				Risk:        sampleRisk(),
				Agents:      []AgentState{{Icon: AgentMarkSVG(kernel.HarnessClaudeCode), Name: "Claude Code", State: "Linked", Class: "ok"}},
				Machines: SkillMachines{
					Show:       true,
					Open:       true,
					Summary:    "All machines",
					Helper:     "Synced to every paired machine.",
					ResetLabel: "Use on all machines",
					Rows:       []SkillMachineRow{{Name: "hub-box", Hub: true, Subtitle: "Synced", Active: true, NextMode: "exclude", FlipOnValue: "include", FlipOffValue: "exclude"}},
				},
			},
			Files:      SkillFilesView{Entries: []SkillFileEntry{{Href: "/skills/private/demo/file?p=SKILL.md", Rel: "SKILL.md", Leaf: "SKILL.md"}}, Folder: "skills/demo"},
			Differs:    []string{"Codex not synced yet"},
			UpdateHref: "/skills/updates/private/demo",
		},
		"skill_file.html": SkillFilePage{
			Page:       samplePage("/skills", "SKILL.md"),
			HTML:       RenderMarkdown("# File\n\nBody.", nil),
			Text:       "# File\n\nBody.",
			Script:     false,
			Skill:      "demo",
			SkillHref:  "/skills/private/demo",
			Shown:      "skills/demo/SKILL.md",
			RenameHref: "/skills/private/demo/file/rename?p=SKILL.md",
			DeleteHref: "/skills/private/demo/file/delete?p=SKILL.md",
		},
		"skill_file_change.html": SkillFileChangePage{
			Page:   samplePage("/skills", "Add file"),
			Stage:  "form",
			Action: "/skills/private/demo/file/add",
			Op:     "add",
			Path:   "references/notes.md",
			Folder: "skills/demo",
			Text:   "Notes",
			Cancel: "/skills/private/demo",
		},
		"skill_new.html": SkillNewPage{
			Page:        samplePage("/skills", "New skill"),
			Name:        "pdf-tools",
			Description: "Inspect and merge PDFs",
			Max:         200,
			Place:       "global",
			Project:     "shop",
		},
		"skill_place_step.html": SkillPlaceStepPage{
			Page:     samplePage("/skills", "Move skill"),
			Refused:  "A skill with that name already exists.",
			BackHref: "/skills/private/demo",
		},
		"skills.html": skillsPage,
		"subagent.html": SubagentPage{
			Page: samplePage("/subagents", "code-reviewer"),
			V: SubagentDetail{
				Name:        "code-reviewer",
				Description: "Reviews diffs for bugs",
				BodyHTML:    RenderMarkdown("# Reviewer\n\nCheck security first.", nil),
				Fields:      []FactPair{{Key: "Model", Value: "inherit"}},
				File:        "agents/code-reviewer.md",
			},
		},
		"subagent_new.html": SubagentNewPage{
			Page:        samplePage("/subagents", "New subagent"),
			Name:        "code-reviewer",
			Description: "Reviews diffs for bugs",
			Max:         200,
		},
		"subagents.html": SubagentsPage{
			Page: samplePage("/subagents", "Subagents"),
			V: SubagentsList{
				Proposals:     ProposalsSection{Back: "/subagents", Rows: []ProposalRow{sampleProposalRow(false)}},
				Stored:        []StoredSubagentRow{{Name: "code-reviewer", Description: "Reviews diffs"}},
				Outside:       []OutsideSubagentRow{{Name: "triage", Agent: "Claude Code", Icon: AgentMarkSVG(kernel.HarnessClaudeCode), Shown: "~/.claude/agents/triage.md", State: "new", Key: "sa-1"}},
				RemoteOutside: []RemoteOutsideSubagentRow{{Name: "qa", Agent: "Codex", Machine: "laptop", Icon: AgentMarkSVG(kernel.HarnessCodex), Shown: "~/.codex/agents/qa.md", State: "new", ProposalID: "prop-10", KeepKey: "kk-10"}},
				Importable:    2,
			},
		},
		"subagents_off.html": SubagentsOffPage{Page: samplePage("/subagents", "Subagents")},
		"tidy.html": TidyPage{
			Page: samplePage("/skills", "Tidy up"),
			V: TidyView{
				Outside: []TidyOutsideRow{{Name: "local-skill", Source: "~/.claude/skills/local-skill", Field: "o0", Key: "k0"}},
				Differs: []TidyLinkRow{{Name: "diff-skill", Href: "/import/skill/compare?key=diff-skill"}},
				Projects: []TidyProjectSection{{
					Num:         "II",
					Name:        "shop",
					Duplicates:  []TidyDuplicateRow{{Name: "dup", Note: "In both Global and shop", Compare: "/compare", Field: "d0", ID: "dup"}},
					ClaudeOnly:  []TidyCheckRow{{ID: "c0", Name: "legacy", Note: "Move to .agents/skills"}},
					SwitchedOff: []TidyCheckRow{{ID: "s0", Name: "paused", Note: "Turn back on"}},
				}},
			},
		},
		"update.html": UpdatePage{
			Page:        samplePage("/skills", "Update demo"),
			Source:      "n0mahd/skills",
			State:       "Update available",
			Checked:     true,
			CanApply:    true,
			SendOnSave:  true,
			Action:      "/skills/updates/private/demo",
			LocalPin:    "aaa",
			UpstreamPin: "bbb",
			Files:       []UpdateFileView{{N: 0, Path: "SKILL.md", Change: "Modified", Fate: "Conflict", Clash: true, Lines: []DiffLine{{Class: "add", Text: "+new\n"}}}},
			LockNote:    "Updates skills-lock.json.",
		},
		"updates.html": UpdatesPage{
			Page:          samplePage("/skills", "Updates"),
			Updatable:     1,
			AutoUpdateAll: true,
			SendOnSave:    true,
			Checked:       "2026-12-20 02:00",
			Rows:          []UpdateRow{{Name: "demo", HomeKey: "private", State: "Update available", Source: "n0mahd/skills", AutoUpdates: true, AutoOverride: "default", Href: "/skills/updates/private/demo"}},
		},
		"updates_all.html": UpdatesAllPage{
			Page:       samplePage("/skills", "Update all"),
			Checked:    true,
			Applicable: 1,
			Conflicts:  1,
			Flagged:    1,
			SendOnSave: true,
			SyncActive: true,
			Rows: []UpdatesAllRow{
				{Index: &idx0, LocalPin: "aaa", UpstreamPin: "bbb", Key: "private/demo", Name: "demo", ClassLabel: "Clean", Detail: "1 file", Source: "n0mahd/skills", Short: "Clean", Href: "/skills/updates/private/demo"},
				{Index: nil, Key: "private/flagged", Name: "flagged-skill", ClassLabel: "Flagged", Detail: "Review required", Source: "n0mahd/skills", Short: "Flagged", Href: "/skills/updates/private/flagged", Flags: []string{"Script added"}},
			},
		},
	}
}

func TestAllTemplatesCompileAndRender(t *testing.T) {
	t.Parallel()

	// 1. Verify exact 74/74 template filename parity between templates/ on disk and embedded engine.
	diskEntries, err := os.ReadDir("templates")
	if err != nil {
		t.Fatalf("read templates dir: %v", err)
	}
	var diskNames []string
	for _, e := range diskEntries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".html") {
			diskNames = append(diskNames, e.Name())
		}
	}
	sort.Strings(diskNames)

	eng, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine() failed: %v", err)
	}
	if validateErr := eng.ValidateAllTemplates(); validateErr != nil {
		t.Fatalf("ValidateAllTemplates() failed: %v", validateErr)
	}
	eng.cacheMu.Lock()
	cachedAfterValidate := len(eng.pageCache)
	eng.cacheMu.Unlock()
	if cachedAfterValidate != 0 {
		t.Fatalf("ValidateAllTemplates() should not retain cached pages, got %d", cachedAfterValidate)
	}
	goNames := eng.TemplateNames()
	if len(diskNames) != 78 {
		t.Fatalf("expected 78 HTML templates on disk, found %d", len(diskNames))
	}
	if len(goNames) != len(diskNames) {
		t.Fatalf("template count mismatch: disk=%d embedded=%d", len(diskNames), len(goNames))
	}
	for i := range diskNames {
		if diskNames[i] != goNames[i] {
			t.Fatalf("template mismatch at %d: disk=%q embedded=%q", i, diskNames[i], goNames[i])
		}
	}

	// 2. Render EVERY SINGLE ONE of the 78 templates with realistic non-empty structs.
	fixtures := allTemplateFixtures()
	if len(fixtures) != 78 {
		t.Fatalf("expected 78 test fixtures, have %d", len(fixtures))
	}

	inlineStyleOrHandler := regexp.MustCompile(`(?i)\s(?:style|onclick|onerror|onload|onmouseover)\s*=`)

	for _, name := range goNames {
		data, ok := fixtures[name]
		if !ok {
			t.Fatalf("missing test fixture for template %q", name)
		}
		rendered, renderErr := eng.RenderString(name, data)
		if renderErr != nil {
			t.Errorf("template %s failed to render: %v", name, renderErr)
			continue
		}
		if strings.TrimSpace(rendered) == "" {
			t.Errorf("template %s rendered empty HTML", name)
			continue
		}
		if strings.Contains(rendered, "<no value>") {
			t.Errorf("template %s leaked <no value>", name)
		}
		if loc := inlineStyleOrHandler.FindString(rendered); loc != "" {
			t.Errorf("template %s violated Hub CSP with inline style/handler %q", name, loc)
		}
	}

	// 3. Assert critical layout, navigation, update-rail, and E2E landmarks.
	overviewHTML, err := eng.RenderString("overview.html", fixtures["overview.html"])
	if err != nil {
		t.Fatalf("render overview.html: %v", err)
	}
	for _, landmark := range []string{
		`<!doctype html>`,
		`data-ui-gen="42"`,
		`<meta name="mixtape-csrf" content="test-csrf-token-value">`,
		`class="rail-toggle"`,
		`id="nav-rail"`,
		`id="rail-update"`,
		`id="rail-update-btn"`,
		`id="rail-update-pop"`,
		`href="/skills"`,
		`href="/settings"`,
		`name="csrf" value="test-csrf-token-value"`,
		`data-board-overview-banner`,
	} {
		if !strings.Contains(overviewHTML, landmark) {
			t.Errorf("overview.html missing landmark %q", landmark)
		}
	}
	// #rail-update-pop must live outside <nav id="nav-rail"> (as a direct child of .frame)
	// so rail scroll/overflow/transform rules never clip it.
	navCloseIdx := strings.Index(overviewHTML, `</nav>`)
	popIdx := strings.Index(overviewHTML, `id="rail-update-pop"`)
	mainIdx := strings.Index(overviewHTML, `<main id="main"`)
	if navCloseIdx < 0 || popIdx < 0 || mainIdx < 0 || navCloseIdx >= popIdx || popIdx >= mainIdx {
		t.Errorf("expected #rail-update-pop between </nav> and <main>, got navClose=%d pop=%d main=%d", navCloseIdx, popIdx, mainIdx)
	}

	settingsHTML, err := eng.RenderString("settings.html", fixtures["settings.html"])
	if err != nil {
		t.Fatalf("render settings.html: %v", err)
	}
	for _, landmark := range []string{
		`data-hub-updates`,
		`data-current-version="0.9.0"`,
		`id="rail-update"`,
		`id="sync"`,
		`id="passkeys"`,
		`id="cli-tokens"`,
		`id="connected-apps"`,
		`id="dreaming"`,
		`id="subagents"`,
		`id="browser-signins"`,
		`id="artifacts"`,
		`id="gateway-log"`,
		`name="csrf" value="test-csrf-token-value"`,
	} {
		if !strings.Contains(settingsHTML, landmark) {
			t.Errorf("settings.html missing landmark %q", landmark)
		}
	}
}

func TestTemplateAutoEscapingBlocksXSS(t *testing.T) {
	t.Parallel()

	eng := DefaultEngine()
	payload := `"><script>alert('xss')</script><img src=x onerror=alert(1)>`

	page := samplePage("/skills", payload)
	page.Flash = payload
	page.Hub = payload
	sp := SkillPage{
		Page: page,
		P:    sampleSkillPlace(),
		V: SkillDetail{
			Name:        payload,
			Home:        "private",
			Description: payload,
			BodyHTML:    RenderMarkdown(payload, nil),
			RawMarkdown: payload,
			Path:        "skills/" + payload + "/SKILL.md",
		},
	}

	rendered, err := eng.RenderString("skill.html", sp)
	if err != nil {
		t.Fatalf("render skill.html with XSS payload: %v", err)
	}
	if strings.Contains(rendered, "<script>alert('xss')</script>") {
		t.Fatalf("raw <script> payload escaped into skill.html")
	}
	if strings.Contains(rendered, "<img src=x onerror=alert(1)>") {
		t.Fatalf("raw <img> tag escaped into skill.html")
	}
	if !strings.Contains(rendered, "&lt;script&gt;") {
		t.Fatalf("expected auto-escaped script entity in skill.html")
	}
	// Verify markdown output itself stripped the onerror attribute completely.
	if strings.Contains(string(sp.V.BodyHTML), "onerror") || strings.Contains(string(sp.V.BodyHTML), "<script") {
		t.Fatalf("markdown body retained unsafe markup: %s", sp.V.BodyHTML)
	}
	// Verify Breakable escapes hostile path inputs while preserving <wbr>.
	b := string(Breakable("a/b<script>alert(1)</script>/c"))
	if strings.Contains(b, "<script>") {
		t.Fatalf("Breakable failed to escape script tag: %s", b)
	}
	if !strings.Contains(b, "/<wbr>") {
		t.Fatalf("Breakable missing <wbr>: %s", b)
	}
}

func measureHeapAlloc() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func heapDelta(after, before uint64) uint64 {
	if after <= before {
		return 0
	}
	return after - before
}

func TestEngineRetainedHeapBudget(t *testing.T) {
	// Not t.Parallel(): measures process HeapAlloc deltas cleanly without concurrent noise.
	const maxRetainedBytes = 6 * 1024 * 1024 // 6 MiB budget (down from 36 MiB).

	fixtures := allTemplateFixtures()
	// Warm up one-time package singletons (assets/markdown) outside the Engine measurement.
	_ = AssetURL("mixtape.css")

	baseline := measureHeapAlloc()

	eng, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine() failed: %v", err)
	}
	afterInit := measureHeapAlloc()
	initDelta := heapDelta(afterInit, baseline)

	if _, err := eng.RenderString("signin.html", fixtures["signin.html"]); err != nil {
		t.Fatalf("render signin.html: %v", err)
	}
	afterSignin := measureHeapAlloc()
	signinDelta := heapDelta(afterSignin, baseline)

	for _, name := range eng.TemplateNames() {
		if _, err := eng.RenderString(name, fixtures[name]); err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
	}
	afterAll := measureHeapAlloc()
	allDelta := heapDelta(afterAll, baseline)

	eng.cacheMu.Lock()
	cacheLen := len(eng.pageCache)
	eng.cacheMu.Unlock()
	runtime.KeepAlive(eng)
	runtime.KeepAlive(fixtures)

	t.Logf("Engine retained HeapAlloc delta: init=%.2f MiB, after_signin=%.2f MiB, after_all_74=%.2f MiB (cached_pages=%d)",
		float64(initDelta)/(1024*1024),
		float64(signinDelta)/(1024*1024),
		float64(allDelta)/(1024*1024),
		cacheLen,
	)

	if cacheLen > defaultPageCacheCap {
		t.Errorf("page cache exceeded bound: got %d, want <= %d", cacheLen, defaultPageCacheCap)
	}
	if initDelta > maxRetainedBytes {
		t.Errorf("NewEngine() retained heap %.2f MiB exceeds %.2f MiB budget",
			float64(initDelta)/(1024*1024), float64(maxRetainedBytes)/(1024*1024))
	}
	if signinDelta > maxRetainedBytes {
		t.Errorf("Engine after signin.html retained heap %.2f MiB exceeds %.2f MiB budget",
			float64(signinDelta)/(1024*1024), float64(maxRetainedBytes)/(1024*1024))
	}
	if allDelta > maxRetainedBytes {
		t.Errorf("Engine after rendering all 74 templates retained heap %.2f MiB exceeds %.2f MiB budget",
			float64(allDelta)/(1024*1024), float64(maxRetainedBytes)/(1024*1024))
	}
}

func TestEngineConcurrentRenderRace(t *testing.T) {
	t.Parallel()

	eng, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine() failed: %v", err)
	}
	fixtures := allTemplateFixtures()
	names := eng.TemplateNames()

	// Reference outputs for a subset of pages & partials to verify deterministic HTML under contention.
	checkNames := []string{"signin.html", "overview.html", "skills.html", "settings.html", "risk.html", "base.html"}
	want := make(map[string]string, len(checkNames))
	for _, name := range checkNames {
		html, err := eng.RenderString(name, fixtures[name])
		if err != nil {
			t.Fatalf("reference render %s: %v", name, err)
		}
		want[name] = html
	}

	const workers = 12
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for g := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := range len(names) {
				name := names[(i+workerID*7)%len(names)]
				got, renderErr := eng.RenderString(name, fixtures[name])
				if renderErr != nil {
					errCh <- renderErr
					return
				}
				if strings.TrimSpace(got) == "" {
					errCh <- os.ErrInvalid
					return
				}
				if expected, ok := want[name]; ok && got != expected {
					errCh <- os.ErrInvalid
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for renderErr := range errCh {
		t.Fatalf("concurrent render failed: %v", renderErr)
	}
}

func BenchmarkRenderSigninCached(b *testing.B) {
	eng, err := NewEngine()
	if err != nil {
		b.Fatalf("NewEngine: %v", err)
	}
	data := allTemplateFixtures()["signin.html"]
	if _, err := eng.RenderString("signin.html", data); err != nil {
		b.Fatalf("warmup: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := eng.RenderString("signin.html", data); err != nil {
			b.Fatalf("render: %v", err)
		}
	}
}

func TestOutsideLinksSingleEncodeQueryParams(t *testing.T) {
	eng, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	mcpOut, err := eng.RenderString("mcp.html", MCPPage{
		Page: samplePage("/mcp", "MCP"),
		V: MCPView{
			Outside: []MCPOutsideRow{
				{
					Key:   "claude-code:~/.claude/settings.json:my/server",
					Name:  "my/server",
					File:  "~/.claude/settings.json",
					Keyed: true,
					Agent: FormAgentInfo{ID: "claude-code", Name: "Claude Code"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("render mcp.html: %v", err)
	}
	if strings.Contains(strings.ToLower(mcpOut), "%252f") {
		t.Fatalf("mcp.html double-encoded slash in bring-in/key href:\n%s", mcpOut)
	}
	if !strings.Contains(mcpOut, `href="/mcp/bring-in/key?agent=claude-code&amp;file=~%2f.claude%2fsettings.json&amp;name=my%2fserver"`) &&
		!strings.Contains(mcpOut, `href="/mcp/bring-in/key?agent=claude-code&amp;file=%7e%2f.claude%2fsettings.json&amp;name=my%2fserver"`) &&
		!strings.Contains(mcpOut, `href="/mcp/bring-in/key?agent=claude-code&amp;file=~%2F.claude%2Fsettings.json&amp;name=my%2Fserver"`) &&
		!strings.Contains(mcpOut, `href="/mcp/bring-in/key?agent=claude-code&amp;file=%7E%2F.claude%2Fsettings.json&amp;name=my%2Fserver"`) {
		t.Fatalf("mcp.html missing single-encoded bring-in/key href")
	}

	subOut, err := eng.RenderString("subagents.html", SubagentsPage{
		Page: samplePage("/subagents", "Subagents"),
		V: SubagentsList{
			Outside: []OutsideSubagentRow{
				{
					Key:   "claude-code:~/.claude/agents/review.md",
					Name:  "review",
					State: "differs",
					Agent: "Claude Code",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("render subagents.html: %v", err)
	}
	if strings.Contains(strings.ToLower(subOut), "%252f") {
		t.Fatalf("subagents.html double-encoded slash in compare href:\n%s", subOut)
	}
	if !strings.Contains(subOut, `href="/import/subagent/compare?key=claude-code%3a~%2f.claude%2fagents%2freview.md"`) &&
		!strings.Contains(subOut, `href="/import/subagent/compare?key=claude-code%3a%7e%2f.claude%2fagents%2freview.md"`) &&
		!strings.Contains(subOut, `href="/import/subagent/compare?key=claude-code%3A~%2F.claude%2Fagents%2Freview.md"`) &&
		!strings.Contains(subOut, `href="/import/subagent/compare?key=claude-code%3A%7E%2F.claude%2Fagents%2Freview.md"`) {
		t.Fatalf("subagents.html missing single-encoded compare href")
	}
}

func TestCookiesTemplateHeadlessCLIDisclosureAndCSP(t *testing.T) {
	eng, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	for _, signedIn := range []bool{true, false} {
		page := sampleCookiesPage()
		page.Page.SignedIn = signedIn
		out, rErr := eng.RenderString("cookies.html", page)
		if rErr != nil {
			t.Fatalf("render cookies.html (signedIn=%v): %v", signedIn, rErr)
		}
		for _, want := range []string{
			`<details class="cli-disclosure">`,
			`<code class="mono">mxtp cookies launch</code>`,
			`<span class="cli-disclosure-label">Headless:</span>`,
			`<code class="mono">mxtp cookies launch --headless</code>`,
			`data-copy="mxtp cookies launch --headless"`,
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("cookies.html (signedIn=%v) missing %q", signedIn, want)
			}
		}
		for _, forbidden := range []string{"<script>", `style="`, "onclick=", "onerror="} {
			if strings.Contains(strings.ToLower(out), forbidden) {
				t.Fatalf("cookies.html (signedIn=%v) contains forbidden CSP token %q", signedIn, forbidden)
			}
		}
	}
}

func TestAgentProviderIconsDistinctAndValid(t *testing.T) {
	t.Parallel()

	openbot := string(AgentProviderIcon(coreagents.ProviderOpenBot))
	grokbot := string(AgentProviderIcon(coreagents.ProviderGrokBot))
	muse := string(AgentProviderIcon(coreagents.ProviderMuse))
	fallback := string(AgentProviderIcon(coreagents.ProviderKind("unknown")))

	for name, svg := range map[string]string{
		"openbot": openbot,
		"grokbot": grokbot,
		"muse":    muse,
	} {
		if !strings.HasPrefix(svg, `<svg class="agent-icon"`) || !strings.HasSuffix(svg, "</svg>") {
			t.Errorf("AgentProviderIcon(%s) invalid SVG: %q", name, svg)
		}
		if svg == string(IconPersistentAgent) {
			t.Errorf("AgentProviderIcon(%s) must be distinct from generic IconPersistentAgent", name)
		}
	}
	if openbot == grokbot || openbot == muse || grokbot == muse {
		t.Fatalf("OpenBot, GrokBot, and Muse provider icons must all be mutually distinct")
	}
	if fallback != string(IconPersistentAgent) {
		t.Errorf("unknown provider fallback = %q, want IconPersistentAgent", fallback)
	}
}

func TestRenderAgentAvatarSVGAndHref(t *testing.T) {
	t.Parallel()

	svgBrown, ok := RenderAgentAvatarSVG("#8B5E3C", "v-11223344")
	if !ok {
		t.Fatal("RenderAgentAvatarSVG(#8B5E3C) returned ok=false")
	}
	brownStr := string(svgBrown)
	if !strings.HasPrefix(brownStr, `<svg xmlns="http://www.w3.org/2000/svg"`) || !strings.HasSuffix(brownStr, "</svg>") {
		t.Fatalf("unexpected SVG wrapper: %q", brownStr)
	}
	if !strings.Contains(brownStr, "#8b5e3c") {
		t.Errorf("expected normalized #8b5e3c in SVG: %s", brownStr)
	}
	if strings.Contains(brownStr, "v-11223344") {
		t.Errorf("SVG must never interpolate raw AvatarVariant string")
	}
	if strings.Contains(strings.ToLower(brownStr), "<script") {
		t.Errorf("SVG must never contain script tags")
	}

	// Deterministic across calls and adapts contrast cleanly for lighter neutral colors (#a3a3a3).
	svgBrown2, _ := RenderAgentAvatarSVG("#8b5e3c", "v-11223344")
	if string(svgBrown2) != brownStr {
		t.Errorf("RenderAgentAvatarSVG is not deterministic")
	}
	svgGray, ok := RenderAgentAvatarSVG("#a3a3a3", "v-deadbeef")
	if !ok {
		t.Fatal("RenderAgentAvatarSVG(#a3a3a3) returned ok=false")
	}
	if !strings.Contains(string(svgGray), "#a3a3a3") || !strings.Contains(string(svgGray), "#19191e") {
		t.Errorf("expected high-contrast dark ink on #a3a3a3 avatar: %s", string(svgGray))
	}

	// Hostile/invalid inputs must never pass or leak into SVG.
	for _, bad := range []string{"", "red", "#fff", "#12345g", `#000000" onload="alert(1)`} {
		if got, okBad := RenderAgentAvatarSVG(bad, "v-12345678"); okBad || len(got) != 0 {
			t.Errorf("RenderAgentAvatarSVG(%q) succeeded unexpectedly", bad)
		}
	}
	// Even with an unvalidated/hostile variant string, nothing raw is interpolated.
	svgHostileVar, ok := RenderAgentAvatarSVG("#8b5e3c", `<script>alert(1)</script>`)
	if !ok {
		t.Fatal("expected valid color with rejected variant to still render safely")
	}
	if strings.Contains(string(svgHostileVar), "alert(1)") || strings.Contains(string(svgHostileVar), "<script") {
		t.Fatalf("hostile variant leaked into SVG: %s", string(svgHostileVar))
	}

	// AgentAvatarHref produces stable cache-busted URLs and changes when avatar fields change.
	cfgBase := coreagents.WorkspaceConfig{Slug: "openbot-ops", Provider: coreagents.ProviderOpenBot}
	if href, has := AgentAvatarHref(cfgBase); has || href != "" {
		t.Fatalf("AgentAvatarHref(empty) = (%q, %v), want empty/false", href, has)
	}
	cfgColor := cfgBase
	cfgColor.AvatarColor = "#8b5e3c"
	cfgColor.AvatarVariant = "v-11223344"
	href1, has1 := AgentAvatarHref(cfgColor)
	if !has1 || !strings.HasPrefix(href1, "/agents/openbot-ops/avatar?v=") {
		t.Fatalf("AgentAvatarHref(color) = (%q, %v)", href1, has1)
	}
	cfgFile := cfgColor
	cfgFile.AvatarFile = coreagents.AvatarFilePNG
	href2, has2 := AgentAvatarHref(cfgFile)
	if !has2 || href2 == href1 {
		t.Fatalf("AgentAvatarHref(file) = (%q, %v), expected distinct cache-busting tag from %q", href2, has2, href1)
	}

	// OpenBot Bloub plush & flat rendering across all 14 shapes and 16 expressions.
	if AgentAvatarIsBloub(cfgColor) {
		t.Errorf("legacy v-11223344 should not be marked AvatarIsBloub")
	}
	cfgBloub := cfgBase
	cfgBloub.AvatarColor = "#a3a3a3"
	cfgBloub.AvatarVariant = "bloub-squircle-heureux-plush"
	if !AgentAvatarIsBloub(cfgBloub) {
		t.Errorf("valid Bloub config without AvatarFile should be marked AvatarIsBloub")
	}
	cfgBloubWithRaster := cfgBloub
	cfgBloubWithRaster.AvatarFile = coreagents.AvatarFilePNG
	if AgentAvatarIsBloub(cfgBloubWithRaster) {
		t.Errorf("uploaded raster AvatarFile must disable AvatarIsBloub framing")
	}

	alfredSVG, okAlfred := RenderAgentAvatarSVG("#a3a3a3", "bloub-squircle-heureux-plush")
	if !okAlfred {
		t.Fatal("RenderAgentAvatarSVG(Alfred Bloub) returned ok=false")
	}
	alfredStr := string(alfredSVG)
	for _, want := range []string{`viewBox="-158 -158 316 316"`, `radialGradient id="body"`, `linearGradient id="eye"`, `#a3a3a3`, `transform="translate(0 9)"`} {
		if !strings.Contains(alfredStr, want) {
			t.Errorf("Alfred Bloub SVG missing %q", want)
		}
	}
	if strings.Contains(alfredStr, "<rect ") {
		t.Errorf("Bloub plush SVG must not draw a boxy square background rect")
	}

	durinSVG, okDurin := RenderAgentAvatarSVG("#8b5e3c", "bloub-hexagone-surpris-plush")
	if !okDurin {
		t.Fatal("RenderAgentAvatarSVG(Durin Bloub) returned ok=false")
	}
	if !strings.Contains(string(durinSVG), "#8b5e3c") || string(durinSVG) == alfredStr {
		t.Errorf("Durin Bloub SVG should differ from Alfred and contain #8b5e3c")
	}

	flatSVG, okFlat := RenderAgentAvatarSVG("#f5f5f5", "bloub-fantome-somnolent-flat")
	if !okFlat {
		t.Fatal("RenderAgentAvatarSVG(flat light) returned ok=false")
	}
	if !strings.Contains(string(flatSVG), `fill="#f5f5f5"`) || !strings.Contains(string(flatSVG), `fill="#19191e"`) {
		t.Errorf("flat light Bloub SVG should use dark eyes on luminance > 0.80: %s", string(flatSVG))
	}

	shapes := []string{"cercle", "galet", "squircle", "capsule", "triangle", "hexagone", "nuage", "goutte", "carre", "losange", "pentagone", "fantome", "meduse", "poulpe"}
	exprs := []string{"neutre", "attentif", "surpris", "excite", "heureux", "hilare", "colere", "triste", "effraye", "mefiant", "confus", "curieux", "fier", "timide", "blase", "somnolent"}
	for _, sh := range shapes {
		for _, ex := range exprs {
			for _, st := range []string{"plush", "flat"} {
				svgBytes, ok := RenderAgentAvatarSVG("#3b93f0", "bloub-"+sh+"-"+ex+"-"+st)
				if !ok || !strings.HasPrefix(string(svgBytes), `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-158 -158 316 316"`) || !strings.HasSuffix(string(svgBytes), "</svg>") {
					t.Fatalf("Bloub render failed for %s/%s/%s", sh, ex, st)
				}
				if strings.Contains(string(svgBytes), "NaN") || strings.Contains(string(svgBytes), "Inf") {
					t.Fatalf("Bloub SVG produced NaN/Inf for %s/%s/%s", sh, ex, st)
				}
			}
		}
	}
}

func TestWorkspaceInventoryCountsMCPTable(t *testing.T) {
	t.Parallel()

	// Exact renderMCPServersMD output format with 6 servers.
	sixRowTable := strings.Join([]string{
		"# MCP Servers",
		"",
		"_Read-only metadata inventory. Credentials (`headers_json`, `env_json`) are never read or backed up._",
		"",
		"| Name | Transport | Endpoint / Command | Enabled | Status |",
		"|---|---|---|---|---|",
		"| github | http | https://mcp.example.test/github | true | connected |",
		"| linear | http | https://mcp.example.test/linear | true | connected |",
		"| postgres | stdio | mcp-postgres | true | connected |",
		"| slack | http | https://mcp.example.test/slack | false | paused |",
		"| sentry | http | https://mcp.example.test/sentry | true | connected |",
		"| figma | http | https://mcp.example.test/figma | true | connected |",
		"",
	}, "\n")

	makeWS := func(mcpBody string) *coreagents.WorkspaceView {
		var f *coreagents.WorkspaceFile
		if mcpBody != "" {
			wf := coreagents.WorkspaceFile{
				RelPath: "mcp-servers.md",
				Name:    "mcp-servers.md",
				Kind:    coreagents.FileKindMCP,
				Body:    kernel.NewUntrusted(kernel.Markdown(mcpBody)),
			}
			f = &wf
		}
		return &coreagents.WorkspaceView{
			Config:     coreagents.WorkspaceConfig{Slug: "openbot-ops", Provider: coreagents.ProviderOpenBot},
			MCPServers: f,
		}
	}

	cases := []struct {
		name string
		body string
		want int
	}{
		{"six_row_openbot_table", sixRowTable, 6},
		{"aligned_table_with_section_heading", "# MCP\n\n## Configured\n\n| Name | Transport |\n| :--- | ---: |\n| a | http |\n| b | stdio |\n| c | http |\n", 3},
		{"bullet_list_items", "# MCP Inventory\n\n- `metrics-prom`\n- `github`\n* `sentry`\n", 3},
		{"heading_only_items", "# MCP\n\n## metrics-prom\nPrometheus metrics.\n\n### github\nGitHub API.\n", 2},
		{"fenced_code_ignored", "# MCP\n\n```markdown\n| Fake | Row |\n|---|---|\n| x | y |\n- fake\n```\n\n| Name | Transport |\n|---|---|\n| real | http |\n", 1},
		{"prose_fallback_to_one", "# MCP\n\nConnected to internal gateway over Tailscale.\n", 1},
		{"empty_table_falls_back_to_one_for_non_empty_doc", "# MCP\n\n| Name | Transport |\n|---|---|\n", 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, _, mcp := WorkspaceInventoryCounts(makeWS(tc.body))
			if mcp != tc.want {
				t.Errorf("WorkspaceInventoryCounts(%s) mcp = %d, want %d", tc.name, mcp, tc.want)
			}
		})
	}
	if got := FormatAgentInventoryCounts(true, 2, 1, 1, 6); !strings.Contains(got, "6 MCP servers") {
		t.Errorf("FormatAgentInventoryCounts = %q, want '6 MCP servers'", got)
	}
}

func TestAgentsTemplatesRenderAvatarImgAndProviderLogosWithoutInlineStyles(t *testing.T) {
	t.Parallel()

	eng, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	agentsPage := AgentsPage{
		Page: samplePage("/agents", "Agents"),
		V: AgentsListView{
			TotalCount:      2,
			SyncedCount:     2,
			DiscoveredTotal: 1,
			Discovered: GroupDiscoveredAgents([]coreagents.DiscoveredAgent{{
				Provider:    coreagents.ProviderMuse,
				Machine:     "studio",
				DisplayName: "Muse Drafts",
				ExternalID:  "muse-1",
			}}, true),
			OpenConnect: true,
			Connect: AgentConnectForm{
				Provider:  coreagents.ProviderOpenBot.ID(),
				Providers: AgentProvidersList(coreagents.ProviderOpenBot.ID()),
			},
			SignIn: AgentSignInForm{
				Open:      true,
				Provider:  coreagents.ProviderGrokBot.ID(),
				Providers: AgentProvidersList(coreagents.ProviderGrokBot.ID()),
			},
			Rows: []AgentRow{
				{
					Slug:          "openbot-ops",
					DisplayName:   "OpenBot Ops",
					Provider:      "OpenBot",
					ProviderID:    "openbot",
					ModeLabel:     "Backup (read-only)",
					Sync:          AgentSyncBadge{State: "synced", LED: "live", Label: "Synced"},
					Href:          "/agents/openbot-ops",
					MigrateHref:   "/agents/openbot-ops?migrate=1",
					HasAvatar:     true,
					AvatarIsBloub: true,
					AvatarHref:    "/agents/openbot-ops/avatar?v=11223344",
					Icon:          AgentProviderIcon(coreagents.ProviderOpenBot),
				},
				{
					Slug:        "grok-triage",
					DisplayName: "Grok Triage",
					Provider:    "GrokBot",
					ProviderID:  "grokbot",
					ModeLabel:   "Backup (read-only)",
					Sync:        AgentSyncBadge{State: "synced", LED: "live", Label: "Synced"},
					Href:        "/agents/grok-triage",
					MigrateHref: "/agents/grok-triage?migrate=1",
					HasAvatar:   false,
					Icon:        AgentProviderIcon(coreagents.ProviderGrokBot),
				},
			},
			Icon: IconPersistentAgent,
		},
	}
	listHTML, err := eng.RenderString("agents.html", agentsPage)
	if err != nil {
		t.Fatalf("render agents.html: %v", err)
	}
	for _, want := range []string{
		`agent-row-icon has-avatar has-bloub-avatar`,
		`<img class="agent-avatar-img" src="/agents/openbot-ops/avatar?v=11223344" alt="" width="36" height="36">`,
		string(AgentProviderIcon(coreagents.ProviderOpenBot)),
		string(AgentProviderIcon(coreagents.ProviderGrokBot)),
		string(AgentProviderIcon(coreagents.ProviderMuse)),
	} {
		if !strings.Contains(listHTML, want) {
			t.Errorf("agents.html missing %q", want)
		}
	}
	for _, forbidden := range []string{`style="`, "onclick=", "onerror="} {
		if strings.Contains(strings.ToLower(listHTML), forbidden) {
			t.Errorf("agents.html contains forbidden inline attribute %q", forbidden)
		}
	}

	detailPage := AgentDetailPage{
		Page: samplePage("/agents", "OpenBot Ops"),
		V: AgentDetailView{
			Slug:          "openbot-ops",
			DisplayName:   "OpenBot Ops",
			Provider:      "OpenBot",
			ProviderID:    "openbot",
			ModeLabel:     "Backup (read-only)",
			Sync:          AgentSyncBadge{State: "synced", LED: "live", Label: "Synced"},
			ActiveTab:     "identity",
			HasAvatar:     true,
			AvatarIsBloub: true,
			AvatarHref:    "/agents/openbot-ops/avatar?v=11223344",
			Icon:          AgentProviderIcon(coreagents.ProviderOpenBot),
		},
	}
	detailHTML, err := eng.RenderString("agent_detail.html", detailPage)
	if err != nil {
		t.Fatalf("render agent_detail.html: %v", err)
	}
	if !strings.Contains(detailHTML, `agent-detail-avatar has-avatar has-bloub-avatar`) {
		t.Errorf("agent_detail.html missing has-bloub-avatar class")
	}
	if !strings.Contains(detailHTML, `<img class="agent-avatar-img" src="/agents/openbot-ops/avatar?v=11223344" alt="" width="36" height="36">`) {
		t.Errorf("agent_detail.html missing header avatar img")
	}
	if strings.Contains(strings.ToLower(detailHTML), `style="`) {
		t.Errorf("agent_detail.html contains forbidden inline style attribute")
	}
}

func TestAgentTwoWayHelpersAndSkillsPickerTemplate(t *testing.T) {
	t.Parallel()

	// 1. AgentCanTwoWay & AgentNeedsLocalAllowPush include local OpenBot alongside GrokBot & Muse.
	for _, tc := range []struct {
		name      string
		cfg       coreagents.WorkspaceConfig
		wantTwo   bool
		wantLocal bool
		wantDir   string
	}{
		{"local_openbot", coreagents.WorkspaceConfig{Slug: "ob", Provider: coreagents.ProviderOpenBot}, true, true, "~/.openbot"},
		{"remote_openbot", coreagents.WorkspaceConfig{Slug: "ob", Provider: coreagents.ProviderOpenBot, Endpoint: "https://ob.example.test"}, true, false, "~/.openbot"},
		{"local_grokbot", coreagents.WorkspaceConfig{Slug: "gb", Provider: coreagents.ProviderGrokBot}, true, true, "~/.grok"},
		{"remote_grokbot", coreagents.WorkspaceConfig{Slug: "gb", Provider: coreagents.ProviderGrokBot, Endpoint: "https://gb.example.test"}, true, false, "~/.grok"},
		{"local_muse", coreagents.WorkspaceConfig{Slug: "ms", Provider: coreagents.ProviderMuse}, true, true, "~/.config/muse"},
		{"invalid_provider", coreagents.WorkspaceConfig{Slug: "bad", Provider: coreagents.ProviderKind("unknown")}, false, false, "~/.grok"},
	} {
		if got := AgentCanTwoWay(tc.cfg); got != tc.wantTwo {
			t.Errorf("%s: AgentCanTwoWay = %v, want %v", tc.name, got, tc.wantTwo)
		}
		if got := AgentNeedsLocalAllowPush(tc.cfg); got != tc.wantLocal {
			t.Errorf("%s: AgentNeedsLocalAllowPush = %v, want %v", tc.name, got, tc.wantLocal)
		}
		snip := AgentAllowPushCLISnippet(string(tc.cfg.Slug), tc.cfg.Provider)
		if !strings.Contains(snip, tc.wantDir) || !strings.Contains(snip, "allow_push = true") {
			t.Errorf("%s: AgentAllowPushCLISnippet missing %q or allow_push: %s", tc.name, tc.wantDir, snip)
		}
	}

	// 2. BuildAgentSkillPicker deduplicates Private > Public, skips Project skills, preserves missing assigned slugs.
	catSkills := []catalog.Skill{
		{Name: "daily-brief", Home: catalog.PublicHome(), Description: "Public version"},
		{Name: "daily-brief", Home: catalog.PrivateHome(), Description: "Private version"},
		{Name: "release-notes", Home: catalog.PublicHome(), Description: "Draft release notes"},
		{Name: "shop-only", Home: catalog.ProjectHome("shop"), Description: "Project-scoped"},
	}
	picker := BuildAgentSkillPicker(catSkills, []kernel.Slug{"daily-brief", "legacy-skill", "legacy-skill"})
	if len(picker) != 3 {
		t.Fatalf("BuildAgentSkillPicker len = %d, want 3 (deduplicated missing slugs): %+v", len(picker), picker)
	}
	if picker[0].Slug != "daily-brief" || !picker[0].Checked || picker[0].Description != "Private version" || picker[0].Missing {
		t.Errorf("unexpected picker[0]: %+v", picker[0])
	}
	if picker[1].Slug != "legacy-skill" || !picker[1].Checked || !picker[1].Missing {
		t.Errorf("unexpected picker[1]: %+v", picker[1])
	}
	if picker[2].Slug != "release-notes" || picker[2].Checked || picker[2].Description != "Draft release notes" {
		t.Errorf("unexpected picker[2]: %+v", picker[2])
	}

	// 3. Render agent_detail.html for local OpenBot ?tab=skills (signed in + LocalMode) with zero inline styles/handlers.
	eng, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	signedInPage := AgentDetailPage{
		Page: samplePage("/agents", "OpenBot Local"),
		V: AgentDetailView{
			Slug:                "openbot-local",
			DisplayName:         "OpenBot Local",
			Provider:            "OpenBot",
			ProviderID:          "openbot",
			ModeLabel:           "Two-way sync",
			IsTwoWay:            true,
			IsLocalOpenBot:      true,
			CanTwoWay:           true,
			NeedsLocalAllowPush: true,
			AllowPushSnippet:    AgentAllowPushCLISnippet("openbot-local", coreagents.ProviderOpenBot),
			Sync:                AgentSyncBadge{State: "synced", LED: "live", Label: "Synced"},
			ActiveTab:           "skills",
			SkillItems:          EnrichAgentSkillItems([]AgentSkillEntry{{Name: "daily-brief", Portable: true, SourceLabel: "Portable"}}, catSkills),
			SkillPicker:         picker,
			SkillsAction:        "/agents/openbot-local/skills",
			ModeAction:          "/agents/openbot-local/mode",
			PushPreviewAction:   "/agents/openbot-local/push/preview",
			SkillsDoc: &AgentFilePreview{
				RelPath:   "skills.md",
				Name:      "skills.md",
				KindLabel: "Skills",
				BodyHTML:  RenderMarkdown("# Skills\n\n- `local-helper`\n", nil),
			},
			Icon: AgentProviderIcon(coreagents.ProviderOpenBot),
		},
	}
	htmlSignedIn, err := eng.RenderString("agent_detail.html", signedInPage)
	if err != nil {
		t.Fatalf("render signed-in skills picker: %v", err)
	}
	for _, want := range []string{
		"Review changes",
		"Review &amp; send changes",
		"Switch to backup",
		"Advanced: client.toml",
		"allow_push = true",
		"openbot.db",
		`action="/agents/openbot-local/skills"`,
		`name="skill" value="daily-brief" checked`,
		"Save skills",
		"local-helper",
	} {
		if !strings.Contains(htmlSignedIn, want) {
			t.Errorf("signed-in agent_detail.html missing %q", want)
		}
	}
	for _, forbidden := range []string{`style="`, "onclick=", "onchange="} {
		if strings.Contains(strings.ToLower(htmlSignedIn), forbidden) {
			t.Errorf("signed-in agent_detail.html contains forbidden %q", forbidden)
		}
	}

	localPage := signedInPage
	localPage.Page.LocalMode = true
	localPage.Page.SignedIn = false
	localPage.Page.HubOrigin = "https://hub.example.test"
	htmlLocal, err := eng.RenderString("agent_detail.html", localPage)
	if err != nil {
		t.Fatalf("render local skills tab: %v", err)
	}
	for _, want := range []string{"Mixtape skills", "daily-brief", "Private version", "Manage on Hub"} {
		if !strings.Contains(htmlLocal, want) {
			t.Errorf("local agent_detail.html missing %q", want)
		}
	}

	// GrokBot & Muse skills note must not mention OpenBot-managed.
	for _, prov := range []struct {
		id   string
		name string
	}{
		{"grokbot", "GrokBot"},
		{"muse", "Muse"},
	} {
		p := signedInPage
		p.V.ProviderID = prov.id
		p.V.Provider = prov.name
		p.V.IsLocalOpenBot = false
		rendered, rErr := eng.RenderString("agent_detail.html", p)
		if rErr != nil {
			t.Fatalf("render %s skills tab: %v", prov.id, rErr)
		}
		if !strings.Contains(rendered, "Hand-created skills are never overwritten.") {
			t.Errorf("%s skills tab missing clean Hand-created skills note", prov.id)
		}
		if strings.Contains(rendered, "OpenBot-managed") {
			t.Errorf("%s skills tab must not mention OpenBot-managed", prov.id)
		}
	}
	if strings.Contains(htmlLocal, `action="/agents/openbot-local/skills"`) || strings.Contains(htmlLocal, "Save skills") {
		t.Errorf("local agent_detail.html must not render write form")
	}
}

func TestConfirmRemoveCancelButtons(t *testing.T) {
	eng, err := NewEngine()
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	fixtures := allTemplateFixtures()

	// Verify confirm_send_remove (hooks.html), confirm_cancel (agent_detail.html, mcp.html),
	// cookies_domains.html (Block confirm), and mcp.html (Set/Replace key confirm) all render
	// a JS-gated Cancel button (data-close-details data-js-only) paired inside .confirm-actions.
	cases := []struct {
		name     string
		template string
		want     []string
	}{
		{
			name:     "confirm_send_remove via hooks.html",
			template: "hooks.html",
			want: []string{
				`<summary class="button-plain button-small warn-btn">Delete hook</summary>`,
				`<span class="confirm-actions">`,
				`<button class="button-plain button-small" type="button" data-close-details data-js-only>Cancel</button>`,
				`<button class="button-ink button-small danger" type="submit">Delete</button>`,
			},
		},
		{
			name:     "confirm_cancel via agent_detail.html",
			template: "agent_detail.html",
			want: []string{
				`<span class="confirm-actions">`,
				`<button class="button-plain button-small" type="button" data-close-details data-js-only>Cancel</button>`,
				`Confirm disconnect `,
			},
		},
		{
			name:     "cookies_domains.html Block confirm",
			template: "cookies_domains.html",
			want: []string{
				`action="/browser-signins/revoke" class="confirm-box"`,
				`<span class="confirm-actions">`,
				`<button class="button-plain button-small" type="button" data-close-details data-js-only>Cancel</button>`,
				`<button class="button-ink button-small danger" type="submit">Block</button>`,
			},
		},
		{
			name:     "mcp.html key Set/Replace and Remove confirms",
			template: "mcp.html",
			want: []string{
				`action="/mcp/keys" class="confirm-box"`,
				`<span class="confirm-actions">`,
				`<button class="button-plain button-small" type="button" data-close-details data-js-only>Cancel</button>`,
				`<button class="button-ink button-small" type="submit">Save</button>`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, ok := fixtures[tc.template]
			if !ok {
				t.Fatalf("missing fixture for %s", tc.template)
			}
			rendered, err := eng.RenderString(tc.template, data)
			if err != nil {
				t.Fatalf("render %s: %v", tc.template, err)
			}
			for _, sub := range tc.want {
				if !strings.Contains(rendered, sub) {
					t.Errorf("%s missing %q", tc.template, sub)
				}
			}
		})
	}
}

func BenchmarkRenderOverviewCached(b *testing.B) {
	eng, err := NewEngine()
	if err != nil {
		b.Fatalf("NewEngine: %v", err)
	}
	data := allTemplateFixtures()["overview.html"]
	if _, err := eng.RenderString("overview.html", data); err != nil {
		b.Fatalf("warmup: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := eng.RenderString("overview.html", data); err != nil {
			b.Fatalf("render: %v", err)
		}
	}
}

func BenchmarkCompilePageSignin(b *testing.B) {
	eng, err := NewEngine()
	if err != nil {
		b.Fatalf("NewEngine: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := eng.compilePage("signin.html"); err != nil {
			b.Fatalf("compilePage: %v", err)
		}
	}
}

func BenchmarkCompilePageSkills(b *testing.B) {
	eng, err := NewEngine()
	if err != nil {
		b.Fatalf("NewEngine: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := eng.compilePage("skills.html"); err != nil {
			b.Fatalf("compilePage: %v", err)
		}
	}
}
