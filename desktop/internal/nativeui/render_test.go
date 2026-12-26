package nativeui

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"gioui.org/font"
	"gioui.org/gpu/headless"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	tsfont "github.com/go-text/typesetting/font"

	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

func TestFontsLoadAndShape(t *testing.T) {
	col, err := FontCollection()
	if err != nil {
		t.Fatalf("FontCollection failed: %v", err)
	}
	if len(col) < 8 {
		t.Fatalf("expected >= 8 registered font faces, got %d", len(col))
	}
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper failed: %v", err)
	}
	if shaper == nil {
		t.Fatal("NewShaper returned nil")
	}
}

func TestInterVariableFontSingleParseAndDistinctWeights(t *testing.T) {
	col, err := FontCollection()
	if err != nil {
		t.Fatalf("FontCollection failed: %v", err)
	}

	wantWeights := []font.Weight{font.Normal, font.Medium, font.SemiBold, font.Bold}
	byWeight := make(map[font.Weight]font.Face, len(wantWeights))
	for _, ff := range col {
		if ff.Font.Typeface == FamilyUI {
			byWeight[ff.Font.Weight] = ff.Face
		}
	}

	var sharedFont *tsfont.Font
	coords := make([]int16, 0, len(wantWeights))
	for _, w := range wantWeights {
		face, ok := byWeight[w]
		if !ok {
			t.Fatalf("missing Inter weight %v in FontCollection", w)
		}
		f1 := face.Face()
		f2 := face.Face()
		if f1 == nil || f2 == nil {
			t.Fatalf("Inter weight %v returned nil *tsfont.Face", w)
		}
		if sharedFont == nil {
			sharedFont = f1.Font
		} else if f1.Font != sharedFont {
			t.Fatalf("Inter weight %v did not share the single parsed *tsfont.Font", w)
		}
		c1 := f1.Coords()
		c2 := f2.Coords()
		if len(c1) == 0 || len(c2) == 0 || c1[0] != c2[0] {
			t.Fatalf("Inter weight %v lost variation coords across Face() calls: c1=%v c2=%v", w, c1, c2)
		}
		coords = append(coords, int16(c1[0]))
	}

	for i := 1; i < len(coords); i++ {
		if coords[i] <= coords[i-1] {
			t.Fatalf("expected strictly increasing Inter wght coords across 400/500/600/700, got %v", coords)
		}
	}
}

func TestShapePathCacheBounded(t *testing.T) {
	var ops op.Ops
	c := color.NRGBA{R: 0x20, G: 0x20, B: 0x20, A: 0xFF}
	for i := 0; i < 400; i++ {
		ops.Reset()
		r := image.Rect(i%17, i%13, i%17+40+i, i%13+24+(i%50))
		FillRoundedRect(&ops, r, 6, c)
		StrokeRoundedRect(&ops, r, 6, 1, c)
		FillVerticalGradient(&ops, r, 6, c, c)
		gtx := layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(32, 32)),
		}
		DrawIcon(gtx, IconKind((i%int(IconUpdate))+1), unit.Dp(14+(i%8)), c)
		if n := cachedShapePathCount(); n > maxCachedPaths {
			t.Fatalf("shapePathCache grew to %d entries, cap is %d", n, maxCachedPaths)
		}
	}
	if n := cachedShapePathCount(); n == 0 || n > maxCachedPaths {
		t.Fatalf("unexpected final shapePathCache size %d (want 1..%d)", n, maxCachedPaths)
	}
}

func TestLocalCacheReleaseAndLazyReload(t *testing.T) {
	home := t.TempDir()
	cache := NewLocalCache(home)

	scr1, err := cache.BuildScreen("/", coreui.AuthState{}, coreui.ThemeDark)
	if err != nil {
		t.Fatalf("initial BuildScreen failed: %v", err)
	}
	if scr1.Route == "" {
		t.Fatal("initial BuildScreen returned empty route")
	}

	cache.mu.RLock()
	hasSnapBefore := cache.snap != nil
	hasReadCacheBefore := cache.readCache != nil
	cache.mu.RUnlock()
	if !hasSnapBefore || !hasReadCacheBefore {
		t.Fatalf("expected populated cache before Release: snap=%v readCache=%v", hasSnapBefore, hasReadCacheBefore)
	}

	cache.Release()

	cache.mu.RLock()
	hasSnapAfter := cache.snap != nil
	hasReadCacheAfter := cache.readCache != nil
	cache.mu.RUnlock()
	if hasSnapAfter || hasReadCacheAfter {
		t.Fatalf("expected empty cache after Release: snap=%v readCache=%v", hasSnapAfter, hasReadCacheAfter)
	}

	scr2, err := cache.BuildScreen("/", coreui.AuthState{}, coreui.ThemeDark)
	if err != nil {
		t.Fatalf("lazy reload BuildScreen after Release failed: %v", err)
	}
	if scr2.Route != scr1.Route {
		t.Fatalf("lazy reload route = %q, want %q", scr2.Route, scr1.Route)
	}
}

func syntheticAgentsScreen() coreui.Screen {
	return coreui.Screen{
		Route:      "/agents",
		Kind:       "list",
		Title:      "Agents",
		CountLabel: "3 workspaces",
		HeaderActions: []coreui.Action{
			{ID: "connect-agent", Label: "Connect agent", Kind: coreui.ActionNavigate, Route: "/agents/connect", Tone: coreui.ActionTonePrimary},
		},
		Sections: []coreui.Section{
			{
				ID:    "agents-list",
				Title: "Connected agent workspaces",
				Count: 3,
				Rows: []coreui.ListRow{
					{
						ID:       "openbot-studio",
						Title:    "Atlas",
						Subtitle: "OpenBot · studio-hub · INSTRUCTIONS.md + 4 skills synced",
						Meta:     "two-way",
						Badges:   []coreui.Badge{{Label: "Two-way", Tone: coreui.ToneLive}},
						Route:    "/agents/atlas",
					},
					{
						ID:       "dot-cloud",
						Title:    "Dot Workspace",
						Subtitle: "OpenAI Dot · MCP backup · 12 notes captured",
						Meta:     "backup",
						Badges:   []coreui.Badge{{Label: "Backup", Tone: coreui.ToneNeutral}},
						Route:    "/agents/dot-workspace",
					},
					{
						ID:       "muse-dev",
						Title:    "Muse Dev",
						Subtitle: "Muse · studio-laptop · 6 skills active",
						Meta:     "backup",
						Badges:   []coreui.Badge{{Label: "Backup", Tone: coreui.ToneNeutral}},
						Route:    "/agents/muse-dev",
					},
				},
				AdvancedCLI: "mxtp agents list --json\nmxtp agents sync",
			},
		},
	}
}

func syntheticSettingsScreen() coreui.Screen {
	return coreui.Screen{
		Route: "/settings",
		Kind:  "settings",
		Title: "Settings",
		Sections: []coreui.Section{
			{
				ID:    "settings-general",
				Title: "Hub & Sync",
				Form: &coreui.Form{
					ID:          "settings-save",
					SubmitLabel: "Save settings",
					Action:      coreui.Action{ID: "settings_save", Label: "Save settings", Kind: coreui.ActionMutate, Tone: coreui.ActionTonePrimary},
					Fields: []coreui.Field{
						{Name: "cookies", Label: "Browser sign-ins (Cookies)", Kind: coreui.FieldToggle, Value: "true", Help: "Sync allowlisted browser cookies across paired machines."},
						{Name: "push_projects", Label: "Push project repos automatically", Kind: coreui.FieldToggle, Value: "true"},
					},
				},
			},
			{
				ID:    "settings-passkey-window",
				Title: "Passkey edit window",
				Form: &coreui.Form{
					ID:          "passkey-window",
					SubmitLabel: "Update window",
					Action:      coreui.Action{ID: "passkey_window_save", Label: "Update window", Kind: coreui.ActionMutate, Tone: coreui.ActionTonePrimary},
					Fields: []coreui.Field{
						{
							Name:  "ttl_secs",
							Label: "Keep editing unlocked after passkey tap",
							Kind:  coreui.FieldSegmented,
							Value: "86400",
							Options: []coreui.FieldOption{
								{Value: "0", Label: "Ask every time"},
								{Value: "3600", Label: "1 hour"},
								{Value: "86400", Label: "24 hours"},
								{Value: "604800", Label: "7 days"},
							},
						},
					},
				},
			},
		},
	}
}

func syntheticThisMachineView() *ThisMachineView {
	tm := NewThisMachineView(nil, "", "", false, nil)
	updNum := int64(362)
	latest := "0.2.0"
	st := MachineStatusView{
		Paired:             true,
		LED:                "synced",
		Headline:           "Synced · Update 362",
		HubURL:             "https://hub.example.ts.net:7443",
		HubHost:            "hub.example.ts.net",
		MachineName:        "studio-laptop",
		AppliedUpdate:      &updNum,
		MxtpVersion:        "v0.2.0",
		MxtpFound:          true,
		BoardRemoteActions: true,
	}
	st.Services.Timer = "active"
	st.Services.Wake = "active"
	st.Cookies.Source = true
	st.T3Overlay = &struct {
		T3Detected        bool   `json:"t3_detected"`
		Enabled           bool   `json:"enabled"`
		Listening         bool   `json:"listening"`
		DesktopConfigured bool   `json:"desktop_configured"`
		URL               string `json:"url"`
	}{T3Detected: true, Enabled: true, Listening: true, DesktopConfigured: true}
	st.Agents = []struct {
		Name   string `json:"name"`
		Folder string `json:"folder"`
	}{
		{Name: "Claude Code"},
		{Name: "Codex"},
		{Name: "Antigravity"},
		{Name: "T3 Code"},
	}
	st.LinuxPasskeyHelper = &struct {
		Installed  bool `json:"installed"`
		CanInstall bool `json:"can_install"`
	}{Installed: true, CanInstall: true}
	tm.SetDemoStatus(st, DesktopUpdateStatus{
		State:          "available",
		CurrentVersion: "0.1.9",
		LatestVersion:  &latest,
	})
	return tm
}

func TestRenderTactileStudioProofs(t *testing.T) {
	const (
		width  = 1280
		height = 800
	)
	outDir := os.Getenv("MIXTAPE_NATIVEUI_PROOF_DIR")
	if strings.TrimSpace(outDir) == "" {
		outDir = t.TempDir()
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", outDir, err)
	}

	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}

	win, err := headless.NewWindow(width, height)
	if err != nil {
		t.Fatalf("headless.NewWindow: %v", err)
	}
	defer win.Release()

	type proofCase struct {
		file   string
		dark   bool
		render func(gtx layout.Context, th *Theme) layout.Dimensions
	}

	nav := DefaultNavItems(2, 18, 4, 27, 6, 9, 3)
	wrapChrome := func(sec NavSection, dark bool, content func(layout.Context, *Theme) layout.Dimensions) func(layout.Context, *Theme) layout.Dimensions {
		mode := ThemeLight
		if dark {
			mode = ThemeDark
		}
		chrome := &ChromeState{
			ActiveSection:   sec,
			Sync:            SyncStatus{Tone: LEDLive, Label: "Synced"},
			EditUnlocked:    true,
			EditUnlockLabel: "Edits unlocked · 23h",
			UpdateAvailable: "Update v0.2.0",
			ThemeMode:       mode,
		}
		return func(gtx layout.Context, th *Theme) layout.Dimensions {
			return LayoutAppChrome(gtx, th, chrome, nav, ChromeCallbacks{}, func(gtx layout.Context) layout.Dimensions {
				return content(gtx, th)
			})
		}
	}

	demoCase := func(file string, screen DemoScreen, dark bool) proofCase {
		app := NewDemoApp(dark)
		app.Screen = screen
		return proofCase{
			file:   file,
			dark:   dark,
			render: func(gtx layout.Context, th *Theme) layout.Dimensions { return app.Layout(gtx, th) },
		}
	}

	agentsRendererDark := &ScreenRenderer{}
	agentsRendererLight := &ScreenRenderer{}
	agentsScr := syntheticAgentsScreen()

	settingsRendererDark := &ScreenRenderer{}
	settingsRendererLight := &ScreenRenderer{}
	settingsScr := syntheticSettingsScreen()

	tmDark := syntheticThisMachineView()
	tmLight := syntheticThisMachineView()

	pinPrompt := NewPasskeyPromptWidget(buildPasskeyPromptView("Mixtape · Passkey", PasskeyPromptInfo{
		Kind:            "create-first-pin",
		Origin:          "https://hub.example.ts.net:7443",
		RPID:            "hub.example.ts.net",
		LinuxHelperHint: true,
	}, nil))

	cases := []proofCase{
		demoCase("home-dark.png", ScreenHome, true),
		demoCase("home-light.png", ScreenHome, false),
		demoCase("board-dark.png", ScreenBoard, true),
		demoCase("board-light.png", ScreenBoard, false),
		demoCase("skills-editor-dark.png", ScreenSkillsEditor, true),
		demoCase("signin-dark.png", ScreenSignIn, true),
		{
			file: "agents-dark.png",
			dark: true,
			render: wrapChrome(NavAgents, true, func(gtx layout.Context, th *Theme) layout.Dimensions {
				return agentsRendererDark.Layout(gtx, th, agentsScr, ScreenCallbacks{})
			}),
		},
		{
			file: "agents-light.png",
			dark: false,
			render: wrapChrome(NavAgents, false, func(gtx layout.Context, th *Theme) layout.Dimensions {
				return agentsRendererLight.Layout(gtx, th, agentsScr, ScreenCallbacks{})
			}),
		},
		{
			file: "settings-dark.png",
			dark: true,
			render: wrapChrome(NavSettings, true, func(gtx layout.Context, th *Theme) layout.Dimensions {
				return settingsRendererDark.Layout(gtx, th, settingsScr, ScreenCallbacks{})
			}),
		},
		{
			file: "settings-light.png",
			dark: false,
			render: wrapChrome(NavSettings, false, func(gtx layout.Context, th *Theme) layout.Dimensions {
				return settingsRendererLight.Layout(gtx, th, settingsScr, ScreenCallbacks{})
			}),
		},
		{
			file: "this-machine-dark.png",
			dark: true,
			render: wrapChrome(NavThisMachine, true, func(gtx layout.Context, th *Theme) layout.Dimensions {
				return tmDark.Layout(gtx, th)
			}),
		},
		{
			file: "this-machine-light.png",
			dark: false,
			render: wrapChrome(NavThisMachine, false, func(gtx layout.Context, th *Theme) layout.Dimensions {
				return tmLight.Layout(gtx, th)
			}),
		},
		{
			file: "passkey-pin-dark.png",
			dark: true,
			render: func(gtx layout.Context, th *Theme) layout.Dimensions {
				return pinPrompt.Layout(gtx, th)
			},
		},
	}

	var ops op.Ops
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	for _, tc := range cases {
		th := NewTheme(shaper, tc.dark)
		for frame := 0; frame < 2; frame++ {
			ops.Reset()
			gtx := layout.Context{
				Ops: &ops,
				Now: time.Now(),
				Metric: unit.Metric{
					PxPerDp: 1,
					PxPerSp: 1,
				},
				Constraints: layout.Exact(image.Pt(width, height)),
			}
			tc.render(gtx, th)
			if err := win.Frame(&ops); err != nil {
				t.Fatalf("win.Frame(%s): %v", tc.file, err)
			}
		}

		if err := win.Screenshot(img); err != nil {
			t.Fatalf("win.Screenshot(%s): %v", tc.file, err)
		}

		dst := filepath.Join(outDir, tc.file)
		f, err := os.Create(dst)
		if err != nil {
			t.Fatalf("create %s: %v", dst, err)
		}
		if err := png.Encode(f, img); err != nil {
			_ = f.Close()
			t.Fatalf("encode %s: %v", dst, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close %s: %v", dst, err)
		}
		t.Logf("rendered %s (%dx%d)", dst, width, height)
	}
}

func TestHeadlessMemoryFootprint(t *testing.T) {
	const (
		width  = 1280
		height = 800
		cycles = 200
	)
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	win, err := headless.NewWindow(width, height)
	if err != nil {
		t.Fatalf("headless.NewWindow: %v", err)
	}
	defer win.Release()

	darkTheme := NewTheme(shaper, true)
	lightTheme := NewTheme(shaper, false)
	app := NewDemoApp(true)
	screens := []DemoScreen{ScreenHome, ScreenBoard, ScreenSkillsEditor, ScreenSignIn}

	var ops op.Ops
	renderOnce := func(i int) {
		ops.Reset()
		app.Screen = screens[i%len(screens)]
		th := darkTheme
		if i%2 == 1 {
			th = lightTheme
		}
		gtx := layout.Context{
			Ops: &ops,
			Now: time.Now(),
			Metric: unit.Metric{
				PxPerDp: 1,
				PxPerSp: 1,
			},
			Constraints: layout.Exact(image.Pt(width, height)),
		}
		app.Layout(gtx, th)
		if err := win.Frame(&ops); err != nil {
			t.Fatalf("win.Frame(%d): %v", i, err)
		}
	}

	for i := 0; i < 20; i++ {
		renderOnce(i)
	}
	runtime.GC()
	debug.FreeOSMemory()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	for i := 0; i < cycles; i++ {
		renderOnce(i)
	}
	runtime.GC()
	debug.FreeOSMemory()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	heapBeforeMiB := float64(before.HeapAlloc) / (1024 * 1024)
	heapAfterMiB := float64(after.HeapAlloc) / (1024 * 1024)
	heapDeltaMiB := heapAfterMiB - heapBeforeMiB
	t.Logf("200-frame headless memory: HeapAlloc %.2f MiB -> %.2f MiB (delta %+.2f MiB), HeapInuse %.2f MiB, Sys %.2f MiB",
		heapBeforeMiB, heapAfterMiB, heapDeltaMiB,
		float64(after.HeapInuse)/(1024*1024),
		float64(after.Sys)/(1024*1024),
	)

	if heapDeltaMiB > 4.0 {
		t.Fatalf("possible heap leak across %d frames: HeapAlloc grew by %.2f MiB", cycles, heapDeltaMiB)
	}
	if float64(after.HeapInuse)/(1024*1024) >= 48.0 {
		t.Fatalf("Go HeapInuse %.2f MiB exceeded 48 MiB budget", float64(after.HeapInuse)/(1024*1024))
	}

	if pssMiB, llvmMiB, ok := readLinuxPSSBreakdown(); ok {
		appPSS := pssMiB - llvmMiB
		t.Logf("Linux PSS: total %.2f MiB (software GL/LLVM driver libs %.2f MiB, app+Gio %.2f MiB, race=%v)", pssMiB, llvmMiB, appPSS, raceDetectorEnabled)
		if !raceDetectorEnabled && appPSS >= 100.0 {
			t.Fatalf("headless app+Gio PSS %.2f MiB exceeded 100 MiB budget", appPSS)
		}
	}
}

func readLinuxPSSBreakdown() (totalMiB, driverMiB float64, ok bool) {
	raw, err := os.ReadFile("/proc/self/smaps")
	if err != nil {
		rawRollup, err2 := os.ReadFile("/proc/self/smaps_rollup")
		if err2 != nil {
			return 0, 0, false
		}
		for _, line := range strings.Split(string(rawRollup), "\n") {
			if strings.HasPrefix(line, "Pss:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
						return kb / 1024.0, 0, true
					}
				}
			}
		}
		return 0, 0, false
	}

	var totalKB, driverKB float64
	inDriver := false
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "-") && strings.Contains(line, ":") && !strings.HasPrefix(line, "Pss:") {
			inDriver = strings.Contains(line, "libLLVM") ||
				strings.Contains(line, "libgallium") ||
				strings.Contains(line, "libmesa") ||
				strings.Contains(line, "swrast") ||
				strings.Contains(line, "dri/")
			continue
		}
		if strings.HasPrefix(line, "Pss:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
					totalKB += kb
					if inDriver {
						driverKB += kb
					}
				}
			}
		}
	}
	return totalKB / 1024.0, driverKB / 1024.0, true
}
