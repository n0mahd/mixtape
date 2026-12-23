package agents_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/agents"
)

func TestDeriveOpenBotBloubProfileExactVectors(t *testing.T) {
	t.Parallel()

	// Exact OpenBot production vectors (Alfred & Durin).
	c1, v1 := agents.DeriveOpenBotBloubProfile("mobile:2a8a95fb50fc466d9cf7c59d7c3bf8bd:face:555", "", "#a3a3a3")
	if c1 != "#a3a3a3" || v1 != "bloub-squircle-heureux-plush" {
		t.Fatalf("Alfred vector = (%q, %q), want (#a3a3a3, bloub-squircle-heureux-plush)", c1, v1)
	}
	if err := agents.ValidateAvatarVariant(v1); err != nil {
		t.Fatalf("ValidateAvatarVariant(%q): %v", v1, err)
	}

	c2, v2 := agents.DeriveOpenBotBloubProfile("first-bot:face:75", "30", "#8b5e3c")
	if c2 != "#8b5e3c" || v2 != "bloub-hexagone-surpris-plush" {
		t.Fatalf("Durin vector = (%q, %q), want (#8b5e3c, bloub-hexagone-surpris-plush)", c2, v2)
	}
	if err := agents.ValidateAvatarVariant(v2); err != nil {
		t.Fatalf("ValidateAvatarVariant(%q): %v", v2, err)
	}

	// Explicit color wins over hue; valid hue wins over auto-color; unknown hue falls back to auto-color.
	cHue, vHue := agents.DeriveOpenBotBloubProfile("first-bot:face:75", "30", "")
	if cHue != "#f08a24" || vHue != "bloub-hexagone-surpris-plush" {
		t.Fatalf("hue-only = (%q, %q), want (#f08a24, bloub-hexagone-surpris-plush)", cHue, vHue)
	}
	cAuto, vAuto := agents.DeriveOpenBotBloubProfile("first-bot:face:75", "999", "not-a-color")
	if _, ok := agents.NormalizeAvatarColor(cAuto); !ok {
		t.Fatalf("auto-color invalid: %q", cAuto)
	}
	if vAuto != "bloub-hexagone-surpris-plush" {
		t.Fatalf("auto-color variant = %q, want bloub-hexagone-surpris-plush", vAuto)
	}

	// :flat:0 style suffix selects flat style.
	_, vFlat := agents.DeriveOpenBotBloubProfile("bot:flat:0", "", "#3b93f0")
	specFlat, ok := agents.ParseBloubAvatarVariant(vFlat)
	if !ok || specFlat.Style != "flat" {
		t.Fatalf(":flat:0 variant = %q (spec=%+v, ok=%v), want style=flat", vFlat, specFlat, ok)
	}

	// Named silhouette :fantome:face:0, :meduse:flat:12, :poulpe:face:9.
	for _, tc := range []struct {
		seed      string
		wantShape string
		wantStyle string
	}{
		{":fantome:face:0", "fantome", "plush"},
		{"prefix:meduse:flat:12", "meduse", "flat"},
		{"agent:poulpe:face:9", "poulpe", "plush"},
	} {
		_, gotVar := agents.DeriveOpenBotBloubProfile(tc.seed, "215", "")
		spec, okSpec := agents.ParseBloubAvatarVariant(gotVar)
		if !okSpec || spec.Shape != tc.wantShape || spec.Style != tc.wantStyle {
			t.Errorf("seed %q -> %q (spec=%+v, ok=%v), want shape=%s style=%s", tc.seed, gotVar, spec, okSpec, tc.wantShape, tc.wantStyle)
		}
	}

	// Seeded silhouettes never return goutte (goutte is always replaced with one of the 10 supported shapes).
	for i := range 500 {
		seed := fmt.Sprintf("probe-goutte-%d:face:%d", i, i)
		col, v := agents.DeriveOpenBotBloubProfile(seed, "", "")
		if _, okCol := agents.NormalizeAvatarColor(col); !okCol {
			t.Fatalf("invalid auto color %q for seed %q", col, seed)
		}
		if err := agents.ValidateAvatarVariant(v); err != nil {
			t.Fatalf("ValidateAvatarVariant(%q): %v", v, err)
		}
		spec, okSpec := agents.ParseBloubAvatarVariant(v)
		if !okSpec {
			t.Fatalf("ParseBloubAvatarVariant(%q) failed", v)
		}
		if spec.Shape == "goutte" {
			t.Fatalf("seed %q unexpectedly resolved to goutte: %q", seed, v)
		}
		if strings.Contains(v, "probe-goutte") {
			t.Fatalf("raw seed leaked into variant: %q", v)
		}
	}
}

func TestBloubVariantAllCombinationsAndParser(t *testing.T) {
	t.Parallel()

	shapes := []string{
		"cercle", "galet", "squircle", "capsule", "triangle", "hexagone", "nuage",
		"goutte", "carre", "losange", "pentagone", "fantome", "meduse", "poulpe",
	}
	expressions := []string{
		"neutre", "attentif", "surpris", "excite", "heureux", "hilare", "colere", "triste",
		"effraye", "mefiant", "confus", "curieux", "fier", "timide", "blase", "somnolent",
	}
	styles := []string{"plush", "flat"}

	for _, sh := range shapes {
		for _, ex := range expressions {
			for _, st := range styles {
				v := "bloub-" + sh + "-" + ex + "-" + st
				if len(v) > agents.MaxAvatarVariantLen {
					t.Fatalf("variant %q len=%d exceeds MaxAvatarVariantLen=%d", v, len(v), agents.MaxAvatarVariantLen)
				}
				if err := agents.ValidateAvatarVariant(v); err != nil {
					t.Fatalf("ValidateAvatarVariant(%q): %v", v, err)
				}
				spec, ok := agents.ParseBloubAvatarVariant(v)
				if !ok {
					t.Fatalf("ParseBloubAvatarVariant(%q) returned false", v)
				}
				if spec.Shape != sh || spec.Expression != ex || spec.Style != st {
					t.Fatalf("ParseBloubAvatarVariant(%q) = %+v, want {%s %s %s}", v, spec, sh, ex, st)
				}
			}
		}
	}

	for _, bad := range []string{
		"",
		"v-11223344",
		"bloub-",
		"bloub-squircle-heureux",
		"bloub-squircle-heureux-plush-extra",
		"bloub-unknown-heureux-plush",
		"bloub-squircle-unknown-plush",
		"bloub-squircle-heureux-3d",
		"bloub-SQUIRCLE-heureux-plush",
		"bloub-squircle-heureux-plush ",
		"bloub-<svg>-heureux-plush",
	} {
		if spec, ok := agents.ParseBloubAvatarVariant(bad); ok {
			t.Errorf("ParseBloubAvatarVariant(%q) = (%+v, true), want false", bad, spec)
		}
	}
}
