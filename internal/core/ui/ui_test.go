package ui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestDefaultTokensAndHexColor(t *testing.T) {
	tok := DefaultTokens()

	if tok.Layout.RailWidth != 204 {
		t.Fatalf("RailWidth = %d, want 204", tok.Layout.RailWidth)
	}
	if tok.Layout.SheetRadius != 8 {
		t.Fatalf("SheetRadius = %d, want 8", tok.Layout.SheetRadius)
	}
	if tok.Layout.TopTrim != 3 {
		t.Fatalf("TopTrim = %d, want 3", tok.Layout.TopTrim)
	}
	if tok.Layout.StripeLampWidth != 12 || tok.Layout.StripeLampHeight != 4 {
		t.Fatalf("StripeLamp = %dx%d, want 12x4", tok.Layout.StripeLampWidth, tok.Layout.StripeLampHeight)
	}

	wantBrand := [5]string{"#FF4436", "#FF8A1F", "#FFB800", "#3DBE7A", "#3EC6E0"}
	if tok.Stripes.Brand != wantBrand {
		t.Fatalf("Brand stripes = %v, want %v", tok.Stripes.Brand, wantBrand)
	}
	if tok.Stripes.Cookies != "#D85AA8" {
		t.Fatalf("Cookies stripe = %q, want #D85AA8", tok.Stripes.Cookies)
	}

	// Verify every color token in both palettes parses cleanly via HexColor.
	for name, pal := range map[string]Palette{"light": tok.Light, "dark": tok.Dark} {
		vals := []string{
			pal.Ground, pal.Surface, pal.SurfaceHead, pal.Bevel, pal.Well,
			pal.NavPlate, pal.NavBezel, pal.KeyTop, pal.KeyBottom, pal.KeyBorder,
			pal.Ink, pal.Muted, pal.Hair, pal.ButtonBg, pal.ButtonInk,
			pal.Accent, pal.Problem, pal.Cream, pal.Live, pal.Locked,
			pal.Tape, pal.TapeText, pal.DiffAdd, pal.DiffDel, pal.DiffHunk,
			pal.DiffAddBg, pal.DiffDelBg,
		}
		for idx, c := range vals {
			if _, err := HexColor(c); err != nil {
				t.Fatalf("%s palette color[%d] %q failed HexColor: %v", name, idx, c, err)
			}
		}
	}

	if tok.Light.Well != "#EAE5DA" {
		t.Fatalf("Light.Well = %q, want #EAE5DA", tok.Light.Well)
	}
	if tok.Dark.Bevel != "#FFF4DC16" {
		t.Fatalf("Dark.Bevel = %q, want #FFF4DC16", tok.Dark.Bevel)
	}

	if tok.PaletteFor(ThemeLight, true).Ground != "#F5F2EB" {
		t.Fatalf("PaletteFor(ThemeLight) returned wrong ground")
	}
	if tok.PaletteFor(ThemeDark, false).Ground != "#0D0C10" {
		t.Fatalf("PaletteFor(ThemeDark) returned wrong ground")
	}
	if tok.PaletteFor(ThemeSystem, true).Ground != "#0D0C10" {
		t.Fatalf("PaletteFor(ThemeSystem, dark=true) returned wrong ground")
	}
	if tok.PaletteFor(ThemeSystem, false).Ground != "#F5F2EB" {
		t.Fatalf("PaletteFor(ThemeSystem, dark=false) returned wrong ground")
	}
}

func TestHexColorParsing(t *testing.T) {
	cases := []struct {
		in   string
		want RGBA
		ok   bool
	}{
		{"#F5F2EB", RGBA{0xF5, 0xF2, 0xEB, 0xFF}, true},
		{"#fff", RGBA{0xFF, 0xFF, 0xFF, 0xFF}, true},
		{"#3EC6E02E", RGBA{0x3E, 0xC6, 0xE0, 0x2E}, true},
		{"#0d0c10", RGBA{0x0D, 0x0C, 0x10, 0xFF}, true},
		{"F5F2EB", RGBA{}, false},
		{"#12345", RGBA{}, false},
		{"#GGGGGG", RGBA{}, false},
		{"", RGBA{}, false},
	}
	for _, tc := range cases {
		got, err := HexColor(tc.in)
		if tc.ok {
			if err != nil {
				t.Errorf("HexColor(%q) unexpected error: %v", tc.in, err)
				continue
			}
			if got != tc.want {
				t.Errorf("HexColor(%q) = %+v, want %+v", tc.in, got, tc.want)
			}
		} else if err == nil {
			t.Errorf("HexColor(%q) expected error, got %+v", tc.in, got)
		}
	}
}

func TestRoutesSafetyAndRegistry(t *testing.T) {
	if len(CanonicalRoutes) != 13 {
		t.Fatalf("len(CanonicalRoutes) = %d, want 13", len(CanonicalRoutes))
	}
	for _, r := range CanonicalRoutes {
		if r.ID == "routines" {
			t.Errorf("routines must not appear in CanonicalRoutes nav rail")
		}
		if !IsSafeRoute(r.Path) {
			t.Errorf("canonical route %q reported unsafe", r.Path)
		}
		got, ok := RouteByPath(r.Path)
		if !ok || got.ID != r.ID {
			t.Errorf("RouteByPath(%q) = (%+v, %v), want ID %q", r.Path, got, ok, r.ID)
		}
	}
	if !IsSafeRoute("/routines") {
		t.Errorf("/routines must remain directly routable")
	}

	if got, ok := RouteByPath("/skills/private/demo?scope=global#top"); !ok || got.ID != "skills" {
		t.Fatalf("RouteByPath(subroute) = (%+v, %v), want skills", got, ok)
	}

	unsafe := []string{
		"",
		"skills",
		"//evil.example/path",
		"/\\evil.example",
		"/skills\r\nX-Injected: 1",
		"/skills\x00null",
		"/skills/../etc/passwd",
		"/skills/%2e%2e/etc/passwd",
		"/skills/%252e%252e/etc/passwd",
		"/skills/%25252e%25252e/etc/passwd",
		"/%2f/evil.example",
		"/%25252f/evil",
		"/skills/%25252525",
		"/skills/%252525252e%252525252e/etc/passwd",
		"javascript:alert(1)",
		"/javascript:alert(1)",
		" /skills",
	}
	for _, u := range unsafe {
		if IsSafeRoute(u) {
			t.Errorf("IsSafeRoute(%q) = true, want false", u)
		}
	}
}

func TestScreenJSONRoundTrip(t *testing.T) {
	in := Screen{
		Route:          "/board",
		Kind:           "board",
		Title:          "Board",
		HideMasthead:   true,
		Stripe:         "board",
		CountLabel:     "2 threads",
		BackRoute:      "/",
		SearchQuery:    "sync",
		ScopePicker:    &SelectPicker{Name: "scope", Label: "Scope", Selected: "global", Options: []FieldOption{{Value: "global", Label: "Global"}}},
		MachinePicker:  &SelectPicker{Name: "machine", Label: "Machine", Selected: "mini", Options: []FieldOption{{Value: "mini", Label: "mini"}}},
		Tabs:           []Tab{{ID: "needs-you", Label: "Needs you", Route: "/board?tab=needs-you", Count: 1, Active: true}},
		FilterChips:    []Tab{{ID: "all", Label: "All", Route: "/board", Active: true}},
		ToolbarActions: []Action{{ID: "select", Label: "Select", Kind: ActionNavigate, Route: "/board?select=1"}},
		HeaderActions:  []Action{{ID: "refresh", Label: "Refresh", Kind: ActionMutate, Method: "POST", Route: "/board/refresh", Tone: ActionTonePrimary}},
		Banners:        []Banner{{Tone: ToneWarn, Title: "Sync paused", Body: "Resume background sync in Settings."}},
		AgentTip: &AgentTip{
			Title:      "Let your coding agent clean this up",
			Body:       "Ask any connected agent.",
			Prompt:     "Use $mixtape",
			CopyLabel:  "Copy prompt",
			DismissKey: "mixtape.homeAgentTipDismissed",
		},
		Sections: []Section{
			{
				ID:          "overview",
				Title:       "Overview",
				Count:       1,
				Stripe:      "skills",
				AdvancedCLI: "mxtp status",
				PageLimit:   15,
				Collapsible: true,
				Collapsed:   false,
				Tiles:       []Tile{{Title: "Skills", Count: 12, Route: "/skills", Stripe: "skills"}},
				Rows: []ListRow{{
					ID:     "demo",
					Title:  "demo",
					Badges: []Badge{{Label: "Synced", Tone: ToneLive}},
					Route:  "/skills/private/demo",
					Toggle: &RowToggle{Checked: true, Action: Action{ID: "toggle", Label: "Toggle", Kind: ActionMutate}},
					Details: &RowDetails{
						Summary: "Details",
						Facts:   []Fact{{Key: "Runs", Value: "npx demo", Mono: true}},
					},
				}},
				Form: &Form{
					ID:                 "edit",
					SubmitLabel:        "Save",
					Action:             Action{ID: "save", Label: "Save", Kind: ActionMutate, Method: "POST", Route: "/skills/private/demo", RequiresEditUnlock: true},
					Fields:             []Field{{Name: "body", Label: "Body", Kind: FieldTextarea, Value: "hello", Required: true}, {Name: "harnesses", Label: "Agents", Kind: FieldCheckboxes, Values: []string{"claude-code"}, Options: []FieldOption{{Value: "claude-code", Label: "Claude Code"}}}},
					RequiresEditUnlock: true,
				},
				Markdown: ParseMarkdown("# Heading\n\nBody text."),
				Diff:     []DiffHunk{{Header: "@@ -1 +1 @@", Lines: []DiffLine{{Kind: DiffLineDel, Text: "-old"}, {Kind: DiffLineAdd, Text: "+new"}}}},
			},
		},
		Aside: []Section{{ID: "aside-1", Title: "Aside"}},
		Board: &BoardScreen{
			Tabs:            []Tab{{ID: "needs-you", Label: "Needs you", Route: "/board", Count: 1, Active: true}},
			SelectedID:      "t-1",
			SelectedProject: "mixtape",
			SelectedMachine: "mach-1",
			ProjectOptions:  []FieldOption{{Value: "", Label: "All projects"}},
			MachineOptions:  []FieldOption{{Value: "", Label: "All machines"}},
			Threads:         []BoardThreadSummary{{ID: "t-1", Title: "Deploy hub", Machine: "mini", StatusTone: ToneWarn}},
			RunningGroups:   []Section{{ID: "working", Title: "Working now"}},
			RecentResults:   []ListRow{{ID: "r-1", Title: "Reply delivered"}},
			Machines:        []ListRow{{ID: "m-1", Title: "mini"}},
			Reader: &BoardReader{
				ThreadID:             "t-1",
				Title:                "Deploy hub",
				MachineID:            "mach-1",
				Branch:               "feat/demo",
				PRURL:                "https://github.com/n0mahd/mixtape/pull/1",
				Kind:                 "Question",
				RemoteActionsEnabled: true,
				WorkflowRunID:        "run-1",
				WaitName:             "approval",
				Messages:             []BoardMessage{{ID: "m-2", Role: "assistant", HTMLPreviewURL: "https://hub.example/a/preview/"}},
				EarlierMessages:      []BoardMessage{{ID: "m-1", Role: "user"}},
			},
			ReplyPlaceholder: "Reply to thread…",
		},
		Shell: Shell{
			Nav: []NavItem{
				{ID: "board", Label: "Board", Route: "/board", Stripe: "board", Count: 2, BadgeTone: ToneWarn, Active: true, Group: NavGroupPrimary},
				{ID: "skills", Label: "Skills", Route: "/skills", Stripe: "skills", Sep: true, Group: NavGroupPrimary},
			},
			Auth: AuthState{
				SignedIn:        true,
				EditUnlocked:    true,
				EditUntilUnix:   1700000000,
				VerifyTTLSecs:   86400,
				HubURL:          "https://hub.example",
				UserLabel:       "owner",
				SyncState:       SyncSynced,
				SyncLabel:       "Synced",
				UpdateAvailable: true,
				UpdateVersion:   "v0.2.0",
			},
			ActiveRoute: "/board",
			Theme:       ThemeDark,
		},
		GeneratedAtUnix: 1700000000,
	}

	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var out Screen
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round-trip mismatch:\n got: %+v\nwant: %+v", out, in)
	}
}

func TestParseMarkdown(t *testing.T) {
	src := strings.Join([]string{
		"# Title",
		"### Subhead",
		"",
		"Hello [safe](https://mxtp.dev) and [bad](javascript:alert(1)) and [data](data:text/html,hi) and `code`.",
		"",
		"```go",
		"fmt.Println(\"hi\")",
		"```",
		"",
		"- alpha",
		"- beta",
		"",
		"1. one",
		"2. two",
		"",
		"> quoted line",
		"> second line",
		"",
		"---",
	}, "\n")

	blocks := ParseMarkdown(src)
	if len(blocks) != 8 {
		t.Fatalf("len(blocks) = %d, want 8: %+v", len(blocks), blocks)
	}

	if blocks[0].Kind != MarkdownHeading || blocks[0].Level != 1 || blocks[0].Text != "Title" {
		t.Fatalf("block[0] = %+v", blocks[0])
	}
	if blocks[1].Kind != MarkdownHeading || blocks[1].Level != 3 || blocks[1].Text != "Subhead" {
		t.Fatalf("block[1] = %+v", blocks[1])
	}
	if blocks[2].Kind != MarkdownParagraph {
		t.Fatalf("block[2] = %+v", blocks[2])
	}
	foundSafe := false
	foundCode := false
	for _, sp := range blocks[2].Spans {
		if sp.Href == "https://mxtp.dev" && sp.Text == "safe" {
			foundSafe = true
		}
		if sp.Code && sp.Text == "code" {
			foundCode = true
		}
		if sp.Text == "bad" && sp.Href != "" {
			t.Fatalf("javascript: link was not stripped: %+v", sp)
		}
		if sp.Text == "data" && sp.Href != "" {
			t.Fatalf("data: link was not stripped: %+v", sp)
		}
	}
	if !foundSafe || !foundCode {
		t.Fatalf("expected safe link and inline code in spans: %+v", blocks[2].Spans)
	}

	if blocks[3].Kind != MarkdownCode || blocks[3].Lang != "go" || blocks[3].Text != `fmt.Println("hi")` {
		t.Fatalf("block[3] = %+v", blocks[3])
	}
	if blocks[4].Kind != MarkdownList || blocks[4].Ordered || len(blocks[4].Items) != 2 {
		t.Fatalf("block[4] = %+v", blocks[4])
	}
	if blocks[5].Kind != MarkdownList || !blocks[5].Ordered || len(blocks[5].Items) != 2 {
		t.Fatalf("block[5] = %+v", blocks[5])
	}
	if blocks[6].Kind != MarkdownQuote || blocks[6].Text != "quoted line\nsecond line" {
		t.Fatalf("block[6] = %+v", blocks[6])
	}
	if blocks[7].Kind != MarkdownRule {
		t.Fatalf("block[7] = %+v", blocks[7])
	}

	if IsSafeLinkHref("vbscript:msgbox(1)") || IsSafeLinkHref("//evil.example") || IsSafeLinkHref("javascript:void(0)") {
		t.Fatalf("IsSafeLinkHref accepted unsafe href")
	}
	if !IsSafeLinkHref("/skills") || !IsSafeLinkHref("https://docs.mxtp.dev") || !IsSafeLinkHref("#section") {
		t.Fatalf("IsSafeLinkHref rejected safe href")
	}
}
