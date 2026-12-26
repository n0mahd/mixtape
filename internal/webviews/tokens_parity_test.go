package webviews

import (
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/ui"
)

func TestCSSTokenParity(t *testing.T) {
	raw, err := os.ReadFile("static/mixtape.css")
	if err != nil {
		t.Fatalf("read static/mixtape.css: %v", err)
	}
	css := string(raw)
	tok := ui.DefaultTokens()

	// Extract light-dark(A, B) declarations from :root.
	lightDarkRe := regexp.MustCompile(`(?m)^\s*(--[a-z0-9-]+):\s*light-dark\(\s*([^,]+?)\s*,\s*([^)]+?)\s*\)\s*;`)
	lightDarkVars := make(map[string][2]string)
	for _, m := range lightDarkRe.FindAllStringSubmatch(css, -1) {
		lightDarkVars[m[1]] = [2]string{strings.TrimSpace(m[2]), strings.TrimSpace(m[3])}
	}

	// Extract simple single-value custom properties in :root (first occurrence wins).
	simpleVarRe := regexp.MustCompile(`(?m)^\s*(--[a-z0-9-]+):\s*([^;]+?)\s*;`)
	simpleVars := make(map[string]string)
	for _, m := range simpleVarRe.FindAllStringSubmatch(css, -1) {
		if _, exists := simpleVars[m[1]]; !exists {
			simpleVars[m[1]] = strings.TrimSpace(m[2])
		}
	}

	checkLightDark := func(cssVar, wantLight, wantDark string) {
		t.Helper()
		pair, ok := lightDarkVars[cssVar]
		if !ok {
			t.Errorf("mixtape.css missing light-dark() declaration for %s", cssVar)
			return
		}
		if !strings.EqualFold(pair[0], wantLight) {
			t.Errorf("%s light = %q in mixtape.css, want %q from internal/core/ui", cssVar, pair[0], wantLight)
		}
		if !strings.EqualFold(pair[1], wantDark) {
			t.Errorf("%s dark = %q in mixtape.css, want %q from internal/core/ui", cssVar, pair[1], wantDark)
		}
	}

	checkLightDark("--surface", tok.Light.Surface, tok.Dark.Surface)
	checkLightDark("--surface-head", tok.Light.SurfaceHead, tok.Dark.SurfaceHead)
	checkLightDark("--well", tok.Light.Well, tok.Dark.Well)
	checkLightDark("--nav-plate", tok.Light.NavPlate, tok.Dark.NavPlate)
	checkLightDark("--nav-bezel", tok.Light.NavBezel, tok.Dark.NavBezel)
	checkLightDark("--key-border", tok.Light.KeyBorder, tok.Dark.KeyBorder)
	checkLightDark("--ink", tok.Light.Ink, tok.Dark.Ink)
	checkLightDark("--muted", tok.Light.Muted, tok.Dark.Muted)
	checkLightDark("--hair", tok.Light.Hair, tok.Dark.Hair)
	checkLightDark("--button-fg", tok.Light.ButtonInk, tok.Dark.ButtonInk)
	checkLightDark("--accent", tok.Light.Accent, tok.Dark.Accent)
	checkLightDark("--problem", tok.Light.Problem, tok.Dark.Problem)

	// --ground is declared separately in :root (light) and :root[data-theme="dark"] (dark).
	if !strings.EqualFold(simpleVars["--ground"], tok.Light.Ground) {
		t.Errorf("--ground light = %q in mixtape.css, want %q", simpleVars["--ground"], tok.Light.Ground)
	}
	darkBlockRe := regexp.MustCompile(`(?s):root\[data-theme="dark"\]\s*\{([^}]+)\}`)
	darkBlock := darkBlockRe.FindStringSubmatch(css)
	if len(darkBlock) < 2 {
		t.Fatalf("mixtape.css missing :root[data-theme=\"dark\"] block")
	}
	darkGroundRe := regexp.MustCompile(`(?m)^\s*--ground:\s*(#[0-9A-Fa-f]{6})\s*;`)
	darkGround := darkGroundRe.FindStringSubmatch(darkBlock[1])
	if len(darkGround) < 2 || !strings.EqualFold(darkGround[1], tok.Dark.Ground) {
		t.Errorf("--ground dark in mixtape.css = %v, want %q", darkGround, tok.Dark.Ground)
	}

	// --key-bg gradient stops must match key_top and key_bottom in both themes.
	keyBg := simpleVars["--key-bg"]
	keyStops := regexp.MustCompile(`light-dark\(\s*(#[0-9A-Fa-f]{6})\s*,\s*(#[0-9A-Fa-f]{6})\s*\)`).FindAllStringSubmatch(keyBg, -1)
	if len(keyStops) != 2 {
		t.Fatalf("--key-bg expected 2 light-dark() stops, got %d (%q)", len(keyStops), keyBg)
	}
	if !strings.EqualFold(keyStops[0][1], tok.Light.KeyTop) || !strings.EqualFold(keyStops[0][2], tok.Dark.KeyTop) {
		t.Errorf("--key-bg top stop = (%q, %q), want (%q, %q)", keyStops[0][1], keyStops[0][2], tok.Light.KeyTop, tok.Dark.KeyTop)
	}
	if !strings.EqualFold(keyStops[1][1], tok.Light.KeyBottom) || !strings.EqualFold(keyStops[1][2], tok.Dark.KeyBottom) {
		t.Errorf("--key-bg bottom stop = (%q, %q), want (%q, %q)", keyStops[1][1], keyStops[1][2], tok.Light.KeyBottom, tok.Dark.KeyBottom)
	}

	// Diff tokens (identical in light and dark on --code-bg).
	for cssVar, want := range map[string]string{
		"--diff-add":  tok.Light.DiffAdd,
		"--diff-del":  tok.Light.DiffDel,
		"--diff-hunk": tok.Light.DiffHunk,
	} {
		if !strings.EqualFold(simpleVars[cssVar], want) {
			t.Errorf("%s = %q in mixtape.css, want %q", cssVar, simpleVars[cssVar], want)
		}
	}

	// Alpha RGBA tokens: --bevel (light-dark), --diff-add-bg, and --diff-del-bg.
	rgbaRe := regexp.MustCompile(`rgba\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*([0-9.]+)\s*\)`)
	parseRGBA := func(matches []string) ui.RGBA {
		t.Helper()
		r, err := strconv.Atoi(matches[1])
		if err != nil {
			t.Fatalf("parse red %q: %v", matches[1], err)
		}
		g, err := strconv.Atoi(matches[2])
		if err != nil {
			t.Fatalf("parse green %q: %v", matches[2], err)
		}
		b, err := strconv.Atoi(matches[3])
		if err != nil {
			t.Fatalf("parse blue %q: %v", matches[3], err)
		}
		a, err := strconv.ParseFloat(matches[4], 64)
		if err != nil {
			t.Fatalf("parse alpha %q: %v", matches[4], err)
		}
		return ui.RGBA{
			R: uint8(r),
			G: uint8(g),
			B: uint8(b),
			A: uint8(math.Round(a * 255)),
		}
	}
	assertHexMatchesRGBA := func(label, wantHex string, got ui.RGBA) {
		t.Helper()
		want, err := ui.HexColor(wantHex)
		if err != nil {
			t.Fatalf("%s invalid token hex %q: %v", label, wantHex, err)
		}
		if got != want {
			t.Errorf("%s in mixtape.css = %+v, want %+v (%s)", label, got, want, wantHex)
		}
	}

	bevelMatches := rgbaRe.FindAllStringSubmatch(simpleVars["--bevel"], -1)
	if len(bevelMatches) != 2 {
		t.Fatalf("--bevel expected 2 rgba() stops, got %d (%q)", len(bevelMatches), simpleVars["--bevel"])
	}
	assertHexMatchesRGBA("--bevel light", tok.Light.Bevel, parseRGBA(bevelMatches[0]))
	assertHexMatchesRGBA("--bevel dark", tok.Dark.Bevel, parseRGBA(bevelMatches[1]))

	for _, tc := range []struct {
		cssVar    string
		wantLight string
		wantDark  string
	}{
		{"--diff-add-bg", tok.Light.DiffAddBg, tok.Dark.DiffAddBg},
		{"--diff-del-bg", tok.Light.DiffDelBg, tok.Dark.DiffDelBg},
	} {
		m := rgbaRe.FindStringSubmatch(simpleVars[tc.cssVar])
		if len(m) == 0 {
			t.Fatalf("%s expected rgba() declaration in mixtape.css, got %q", tc.cssVar, simpleVars[tc.cssVar])
		}
		got := parseRGBA(m)
		assertHexMatchesRGBA(tc.cssVar+" light", tc.wantLight, got)
		assertHexMatchesRGBA(tc.cssVar+" dark", tc.wantDark, got)
	}

	// Brand stripes --brand-1..5 and --stripe-cookies.
	for i, want := range tok.Stripes.Brand {
		cssVar := "--brand-" + strconv.Itoa(i+1)
		if !strings.EqualFold(simpleVars[cssVar], want) {
			t.Errorf("%s = %q in mixtape.css, want %q", cssVar, simpleVars[cssVar], want)
		}
	}
	if !strings.EqualFold(simpleVars["--stripe-cookies"], tok.Stripes.Cookies) {
		t.Errorf("--stripe-cookies = %q in mixtape.css, want %q", simpleVars["--stripe-cookies"], tok.Stripes.Cookies)
	}

	// Shared layout metrics.
	wantRail := strconv.Itoa(tok.Layout.RailWidth) + "px"
	if simpleVars["--rail-w"] != wantRail {
		t.Errorf("--rail-w = %q in mixtape.css, want %q", simpleVars["--rail-w"], wantRail)
	}
	wantRad := strconv.Itoa(tok.Layout.SheetRadius) + "px"
	if simpleVars["--rad"] != wantRad {
		t.Errorf("--rad = %q in mixtape.css, want %q", simpleVars["--rad"], wantRad)
	}
}
