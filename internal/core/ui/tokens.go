// Package ui defines the pure, zero-I/O shared UI model, Tactile Studio
// design tokens, route registry, and safe Markdown block parser shared by
// Mixtape Hub web views and the native pure-Go Desktop UI.
package ui

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed tokens.json
var defaultTokensJSON []byte

// ThemeMode selects the appearance mode for the shared UI.
type ThemeMode string

// Supported ThemeMode values.
const (
	ThemeSystem ThemeMode = "system"
	ThemeLight  ThemeMode = "light"
	ThemeDark   ThemeMode = "dark"
)

// IsValid reports whether m is a recognized theme mode.
func (m ThemeMode) IsValid() bool {
	switch m {
	case ThemeSystem, ThemeLight, ThemeDark:
		return true
	default:
		return false
	}
}

// RGBA holds an 8-bit non-premultiplied sRGB color with alpha.
type RGBA struct {
	R uint8 `json:"r"`
	G uint8 `json:"g"`
	B uint8 `json:"b"`
	A uint8 `json:"a"`
}

// HexColor parses a hex color string (#RGB, #RRGGBB, or #RRGGBBAA) into RGBA.
func HexColor(s string) (RGBA, error) {
	raw := strings.TrimSpace(s)
	if !strings.HasPrefix(raw, "#") {
		return RGBA{}, fmt.Errorf("hex color %q must start with #", s)
	}
	hex := raw[1:]
	switch len(hex) {
	case 3:
		r, err := parseHexNibble(hex[0])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		g, err := parseHexNibble(hex[1])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		b, err := parseHexNibble(hex[2])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		return RGBA{R: r * 17, G: g * 17, B: b * 17, A: 0xFF}, nil
	case 6:
		r, err := parseHexByte(hex[0], hex[1])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		g, err := parseHexByte(hex[2], hex[3])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		b, err := parseHexByte(hex[4], hex[5])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		return RGBA{R: r, G: g, B: b, A: 0xFF}, nil
	case 8:
		r, err := parseHexByte(hex[0], hex[1])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		g, err := parseHexByte(hex[2], hex[3])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		b, err := parseHexByte(hex[4], hex[5])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		a, err := parseHexByte(hex[6], hex[7])
		if err != nil {
			return RGBA{}, fmt.Errorf("hex color %q: %w", s, err)
		}
		return RGBA{R: r, G: g, B: b, A: a}, nil
	default:
		return RGBA{}, fmt.Errorf("hex color %q has unsupported length %d", s, len(hex))
	}
}

func parseHexNibble(c byte) (uint8, error) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', nil
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, nil
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, nil
	default:
		return 0, fmt.Errorf("invalid hex digit %q", c)
	}
}

func parseHexByte(hi, lo byte) (uint8, error) {
	h, err := parseHexNibble(hi)
	if err != nil {
		return 0, err
	}
	l, err := parseHexNibble(lo)
	if err != nil {
		return 0, err
	}
	return (h << 4) | l, nil
}

// Palette holds the Tactile Studio color tokens for one theme (light or dark).
type Palette struct {
	Ground      string `json:"ground"`
	Surface     string `json:"surface"`
	SurfaceHead string `json:"surface_head"`
	Bevel       string `json:"bevel"`
	Well        string `json:"well"`
	NavPlate    string `json:"nav_plate"`
	NavBezel    string `json:"nav_bezel"`
	KeyTop      string `json:"key_top"`
	KeyBottom   string `json:"key_bottom"`
	KeyBorder   string `json:"key_border"`
	Ink         string `json:"ink"`
	Muted       string `json:"muted"`
	Hair        string `json:"hair"`
	ButtonBg    string `json:"button_bg"`
	ButtonInk   string `json:"button_ink"`
	Accent      string `json:"accent"`
	Problem     string `json:"problem"`
	Cream       string `json:"cream"`
	Live        string `json:"live"`
	Locked      string `json:"locked"`
	Tape        string `json:"tape"`
	TapeText    string `json:"tape_text"`
	DiffAdd     string `json:"diff_add"`
	DiffDel     string `json:"diff_del"`
	DiffHunk    string `json:"diff_hunk"`
	DiffAddBg   string `json:"diff_add_bg"`
	DiffDelBg   string `json:"diff_del_bg"`
}

// Stripes holds the five brand cassette stripes and section accent colors.
type Stripes struct {
	Brand        [5]string `json:"brand"`
	Skills       string    `json:"skills"`
	Instructions string    `json:"instructions"`
	Memory       string    `json:"memory"`
	Hooks        string    `json:"hooks"`
	MCP          string    `json:"mcp"`
	Board        string    `json:"board"`
	Cookies      string    `json:"cookies"`
}

// LayoutTokens holds shared geometric metrics in density-independent pixels.
type LayoutTokens struct {
	RailWidth        int `json:"rail_width"`
	SheetRadius      int `json:"sheet_radius"`
	TopTrim          int `json:"top_trim"`
	StripeLampWidth  int `json:"stripe_lamp_width"`
	StripeLampHeight int `json:"stripe_lamp_height"`
}

// Tokens is the complete Tactile Studio design-token contract shared by Web and Desktop.
type Tokens struct {
	Light   Palette      `json:"light"`
	Dark    Palette      `json:"dark"`
	Stripes Stripes      `json:"stripes"`
	Layout  LayoutTokens `json:"layout"`
}

// PaletteFor returns the palette for mode, resolving ThemeSystem using darkSystem.
func (t Tokens) PaletteFor(mode ThemeMode, darkSystem bool) Palette {
	switch mode {
	case ThemeLight:
		return t.Light
	case ThemeDark:
		return t.Dark
	case ThemeSystem:
		if darkSystem {
			return t.Dark
		}
		return t.Light
	default:
		if darkSystem {
			return t.Dark
		}
		return t.Light
	}
}

// DefaultTokens returns the embedded Tactile Studio design tokens.
func DefaultTokens() Tokens {
	var t Tokens
	if err := json.Unmarshal(defaultTokensJSON, &t); err != nil {
		panic("ui: invalid embedded tokens.json: " + err.Error())
	}
	return t
}
