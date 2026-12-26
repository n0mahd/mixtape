package nativeui

import (
	"image"
	"image/color"
	"strings"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"

	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

// ThemeMode selects light, dark, or OS-matched appearance.
type ThemeMode uint8

const (
	ThemeLight ThemeMode = iota
	ThemeDark
	ThemeSystem
)

// ToCoreThemeMode converts nativeui.ThemeMode to internal/core/ui.ThemeMode.
func (m ThemeMode) ToCoreThemeMode() coreui.ThemeMode {
	switch m {
	case ThemeLight:
		return coreui.ThemeLight
	case ThemeDark:
		return coreui.ThemeDark
	default:
		return coreui.ThemeSystem
	}
}

// ThemeModeFromCore converts internal/core/ui.ThemeMode to nativeui.ThemeMode.
func ThemeModeFromCore(m coreui.ThemeMode) ThemeMode {
	switch m {
	case coreui.ThemeLight:
		return ThemeLight
	case coreui.ThemeDark:
		return ThemeDark
	default:
		return ThemeSystem
	}
}

var sharedTokens = coreui.DefaultTokens()

// SharedLayoutTokens returns the canonical Tactile Studio geometric metrics from internal/core/ui.
func SharedLayoutTokens() coreui.LayoutTokens {
	return sharedTokens.Layout
}

// BrandStripes are the five Mixtape cassette colours loaded directly from internal/core/ui.
var BrandStripes = [5]color.NRGBA{
	mustHexNRGBA(sharedTokens.Stripes.Brand[0]),
	mustHexNRGBA(sharedTokens.Stripes.Brand[1]),
	mustHexNRGBA(sharedTokens.Stripes.Brand[2]),
	mustHexNRGBA(sharedTokens.Stripes.Brand[3]),
	mustHexNRGBA(sharedTokens.Stripes.Brand[4]),
}

// StripeCookies is the distinct magenta accent for opt-in Cookies loaded from internal/core/ui.
var StripeCookies = mustHexNRGBA(sharedTokens.Stripes.Cookies)

// StripeColor resolves a canonical section stripe name ("skills", "instructions",
// "memory", "hooks", "mcp", "board", "cookies") or hex string into color.NRGBA.
func StripeColor(name string) color.NRGBA {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "skills":
		return mustHexNRGBA(sharedTokens.Stripes.Skills)
	case "instructions":
		return mustHexNRGBA(sharedTokens.Stripes.Instructions)
	case "memory":
		return mustHexNRGBA(sharedTokens.Stripes.Memory)
	case "hooks":
		return mustHexNRGBA(sharedTokens.Stripes.Hooks)
	case "mcp":
		return mustHexNRGBA(sharedTokens.Stripes.MCP)
	case "board":
		return mustHexNRGBA(sharedTokens.Stripes.Board)
	case "cookies":
		return mustHexNRGBA(sharedTokens.Stripes.Cookies)
	default:
		if strings.HasPrefix(name, "#") {
			if c, err := coreui.HexColor(name); err == nil {
				return color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A}
			}
		}
		return color.NRGBA{}
	}
}

// Palette holds the Tactile Studio color tokens sourced from internal/core/ui.DefaultTokens().
type Palette struct {
	Ground      color.NRGBA
	Grain       color.NRGBA
	Wash        color.NRGBA
	Surface     color.NRGBA
	SurfaceHead color.NRGBA
	Bevel       color.NRGBA
	Shadow      color.NRGBA
	Well        color.NRGBA
	WellShade   color.NRGBA
	WellLip     color.NRGBA
	TrackOn     color.NRGBA
	Thumb       color.NRGBA
	ThumbNotch  color.NRGBA
	Field       color.NRGBA

	NavPlate color.NRGBA
	NavBezel color.NRGBA
	BrandInk color.NRGBA

	KeyBgTop        color.NRGBA
	KeyBgBottom     color.NRGBA
	KeyActiveTop    color.NRGBA
	KeyActiveBottom color.NRGBA
	KeyBorder       color.NRGBA
	KeyHighlight    color.NRGBA
	KeyExtrude      color.NRGBA

	BtnInkTop     color.NRGBA
	BtnInkBottom  color.NRGBA
	BtnInkBorder  color.NRGBA
	BtnInkFg      color.NRGBA
	BtnInkExtrude color.NRGBA

	Ink        color.NRGBA
	InkSoft    color.NRGBA
	Muted      color.NRGBA
	Hair       color.NRGBA
	HairStrong color.NRGBA

	Accent      color.NRGBA
	AccentDeep  color.NRGBA
	AccentSoft  color.NRGBA
	Problem     color.NRGBA
	ProblemSoft color.NRGBA
	WarnInk     color.NRGBA
	WarnBg      color.NRGBA
	WarnBorder  color.NRGBA
	Live        color.NRGBA
	LiveSoft    color.NRGBA
	LiveBorder  color.NRGBA
	Locked      color.NRGBA
	Cream       color.NRGBA
	Tape        color.NRGBA

	CodeBg    color.NRGBA
	CodeFg    color.NRGBA
	DiffAdd   color.NRGBA
	DiffDel   color.NRGBA
	DiffHunk  color.NRGBA
	DiffAddBg color.NRGBA
	DiffDelBg color.NRGBA

	Scrim color.NRGBA
}

// LightPalette returns the warm paper Tactile Studio palette built from internal/core/ui.DefaultTokens().
func LightPalette() Palette {
	p := sharedTokens.Light
	ink := mustHexNRGBA(p.Ink)
	accent := mustHexNRGBA(p.Accent)
	problem := mustHexNRGBA(p.Problem)
	live := mustHexNRGBA(p.Live)
	locked := mustHexNRGBA(p.Locked)
	btnBg := mustHexNRGBA(p.ButtonBg)
	btnInk := mustHexNRGBA(p.ButtonInk)

	return Palette{
		Ground:      mustHexNRGBA(p.Ground),
		Grain:       withAlpha(ink, 0x0F), // subtle 4px micro-dot paper grain
		Wash:        hexNRGBA(0xFFFFFF, 0x80),
		Surface:     mustHexNRGBA(p.Surface),
		SurfaceHead: mustHexNRGBA(p.SurfaceHead),
		Bevel:       mustHexNRGBA(p.Bevel),
		Shadow:      withAlpha(ink, 0x16),
		Well:        hexNRGBA(0xE0DDD5, 0xFF),
		WellShade:   withAlpha(ink, 0x24),
		WellLip:     hexNRGBA(0xFFFFFF, 0xCC),
		TrackOn:     mustHexNRGBA(p.Surface),
		Thumb:       mustHexNRGBA(p.Surface),
		ThumbNotch:  withAlpha(ink, 0x38),
		Field:       mustHexNRGBA(p.Surface),

		NavPlate: mustHexNRGBA(p.NavPlate),
		NavBezel: mustHexNRGBA(p.NavBezel),
		BrandInk: hexNRGBA(0x16161A, 0xFF),

		KeyBgTop:        mustHexNRGBA(p.KeyTop),
		KeyBgBottom:     mustHexNRGBA(p.KeyBottom),
		KeyActiveTop:    hexNRGBA(0xE2E0D9, 0xFF),
		KeyActiveBottom: hexNRGBA(0xECEAE3, 0xFF),
		KeyBorder:       mustHexNRGBA(p.KeyBorder),
		KeyHighlight:    hexNRGBA(0xFFFFFF, 0xD9),
		KeyExtrude:      hexNRGBA(0x9D9A91, 0xFF),

		BtnInkTop:     hexNRGBA(0x28272E, 0xFF),
		BtnInkBottom:  btnBg,
		BtnInkBorder:  hexNRGBA(0x121114, 0xFF),
		BtnInkFg:      btnInk,
		BtnInkExtrude: hexNRGBA(0x070709, 0xFF),

		Ink:        ink,
		InkSoft:    hexNRGBA(0x3B3842, 0xFF),
		Muted:      mustHexNRGBA(p.Muted),
		Hair:       mustHexNRGBA(p.Hair),
		HairStrong: hexNRGBA(0xCFCAC0, 0xFF),

		Accent:      accent,
		AccentDeep:  hexNRGBA(0x12505E, 0xFF),
		AccentSoft:  withAlpha(accent, 0x18),
		Problem:     problem,
		ProblemSoft: withAlpha(problem, 0x16),
		WarnInk:     hexNRGBA(0x8A5A00, 0xFF),
		WarnBg:      withAlpha(locked, 0x24),
		WarnBorder:  hexNRGBA(0xB47A00, 0x8C),
		Live:        live,
		LiveSoft:    withAlpha(live, 0x24),
		LiveBorder:  hexNRGBA(0x1B6E43, 0x6B),
		Locked:      locked,
		Cream:       mustHexNRGBA(p.Cream),
		Tape:        mustHexNRGBA(p.Tape),

		CodeBg:    ink,
		CodeFg:    mustHexNRGBA(sharedTokens.Dark.Ink),
		DiffAdd:   mustHexNRGBA(p.DiffAdd),
		DiffDel:   mustHexNRGBA(p.DiffDel),
		DiffHunk:  mustHexNRGBA(p.DiffHunk),
		DiffAddBg: mustHexNRGBA(p.DiffAddBg),
		DiffDelBg: mustHexNRGBA(p.DiffDelBg),

		Scrim: withAlpha(mustHexNRGBA(p.Tape), 0x70),
	}
}

// DarkPalette returns the anodized dark studio chassis Tactile Studio palette built from internal/core/ui.DefaultTokens().
func DarkPalette() Palette {
	p := sharedTokens.Dark
	cream := mustHexNRGBA(p.Cream)
	accent := mustHexNRGBA(p.Accent)
	problem := mustHexNRGBA(p.Problem)
	live := mustHexNRGBA(p.Live)
	locked := mustHexNRGBA(p.Locked)
	btnBg := mustHexNRGBA(p.ButtonBg)
	btnInk := mustHexNRGBA(p.ButtonInk)

	return Palette{
		Ground:      mustHexNRGBA(p.Ground),
		Grain:       withAlpha(cream, 0x0D), // subtle 4px micro-dot anodized grain
		Wash:        color.NRGBA{},
		Surface:     mustHexNRGBA(p.Surface),
		SurfaceHead: mustHexNRGBA(p.SurfaceHead),
		Bevel:       withAlpha(cream, 0x18),
		Shadow:      hexNRGBA(0x000000, 0x8C),
		Well:        mustHexNRGBA(p.Well),
		WellShade:   hexNRGBA(0x000000, 0xB3),
		WellLip:     withAlpha(cream, 0x0C),
		TrackOn:     hexNRGBA(0x2A282F, 0xFF),
		Thumb:       mustHexNRGBA(p.Ink),
		ThumbNotch:  withAlpha(mustHexNRGBA(p.Tape), 0x59),
		Field:       hexNRGBA(0x131217, 0xFF),

		NavPlate: mustHexNRGBA(p.NavPlate),
		NavBezel: mustHexNRGBA(p.NavBezel),
		BrandInk: cream,

		KeyBgTop:        mustHexNRGBA(p.KeyTop),
		KeyBgBottom:     mustHexNRGBA(p.KeyBottom),
		KeyActiveTop:    hexNRGBA(0x24232E, 0xFF),
		KeyActiveBottom: hexNRGBA(0x1C1B24, 0xFF),
		KeyBorder:       mustHexNRGBA(p.KeyBorder),
		KeyHighlight:    withAlpha(cream, 0x1E),
		KeyExtrude:      hexNRGBA(0x050507, 0xFF),

		BtnInkTop:     hexNRGBA(0xFFF7E6, 0xFF),
		BtnInkBottom:  hexNRGBA(0xEBDDC0, 0xFF),
		BtnInkBorder:  btnBg,
		BtnInkFg:      btnInk,
		BtnInkExtrude: hexNRGBA(0x09090B, 0xFF),

		Ink:        mustHexNRGBA(p.Ink),
		InkSoft:    hexNRGBA(0xCBC6CF, 0xFF),
		Muted:      mustHexNRGBA(p.Muted),
		Hair:       mustHexNRGBA(p.Hair),
		HairStrong: hexNRGBA(0x3C3943, 0xFF),

		Accent:      accent,
		AccentDeep:  hexNRGBA(0x7FD9EA, 0xFF),
		AccentSoft:  withAlpha(accent, 0x1B),
		Problem:     problem,
		ProblemSoft: withAlpha(problem, 0x20),
		WarnInk:     hexNRGBA(0xFFCB47, 0xFF),
		WarnBg:      withAlpha(locked, 0x24),
		WarnBorder:  hexNRGBA(0xFFCB47, 0x80),
		Live:        live,
		LiveSoft:    withAlpha(live, 0x2C),
		LiveBorder:  hexNRGBA(0x5ED695, 0x7A),
		Locked:      locked,
		Cream:       cream,
		Tape:        mustHexNRGBA(p.Tape),

		CodeBg:    mustHexNRGBA(p.Tape),
		CodeFg:    mustHexNRGBA(p.Ink),
		DiffAdd:   mustHexNRGBA(p.DiffAdd),
		DiffDel:   mustHexNRGBA(p.DiffDel),
		DiffHunk:  mustHexNRGBA(p.DiffHunk),
		DiffAddBg: mustHexNRGBA(p.DiffAddBg),
		DiffDelBg: mustHexNRGBA(p.DiffDelBg),

		Scrim: hexNRGBA(0x050508, 0xB8),
	}
}

func mustHexNRGBA(s string) color.NRGBA {
	c, err := coreui.HexColor(s)
	if err != nil {
		panic("nativeui: invalid core/ui token hex " + s + ": " + err.Error())
	}
	return color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A}
}

// Theme bundles the active Tactile Studio palette, shaper, and cached grain tile.
type Theme struct {
	Palette Palette
	Shaper  *text.Shaper
	Dark    bool

	grainOp paint.ImageOp
}

// NewTheme builds a Tactile Studio theme for light or dark mode.
func NewTheme(shaper *text.Shaper, dark bool) *Theme {
	pal := LightPalette()
	if dark {
		pal = DarkPalette()
	}
	return &Theme{
		Palette: pal,
		Shaper:  shaper,
		Dark:    dark,
		grainOp: buildGrainTile(pal.Grain),
	}
}

const grainTileSize = 256

// buildGrainTile creates a single 256×256 RGBA tile (256 KB) containing the 4px
// micro-dot grain pattern so tiling an entire desktop canvas takes <= 20 draws.
func buildGrainTile(dot color.NRGBA) paint.ImageOp {
	img := image.NewRGBA(image.Rect(0, 0, grainTileSize, grainTileSize))
	r := uint8(uint16(dot.R) * uint16(dot.A) / 255)
	g := uint8(uint16(dot.G) * uint16(dot.A) / 255)
	b := uint8(uint16(dot.B) * uint16(dot.A) / 255)
	prem := color.RGBA{R: r, G: g, B: b, A: dot.A}
	for y := 0; y < grainTileSize; y += 4 {
		for x := 0; x < grainTileSize; x += 4 {
			img.SetRGBA(x, y, prem)
		}
	}
	return paint.NewImageOp(img)
}

// DrawGroundWithGrain fills the bounding rectangle with the Tactile Studio
// ground, faint top wash, and subtle 4px micro-dot paper/anodized grain.
func (th *Theme) DrawGroundWithGrain(gtx layout.Context, size image.Point) {
	if size.X <= 0 || size.Y <= 0 {
		return
	}
	rect := image.Rectangle{Max: size}
	stack := clip.Rect(rect).Push(gtx.Ops)
	defer stack.Pop()

	paint.Fill(gtx.Ops, th.Palette.Ground)

	washH := min(size.Y, gtx.Dp(unit.Dp(420)))
	if th.Palette.Wash.A > 0 && washH > 0 {
		wStack := clip.Rect(image.Rect(0, 0, size.X, washH)).Push(gtx.Ops)
		paint.LinearGradientOp{
			Stop1:  f32.Pt(0, 0),
			Color1: th.Palette.Wash,
			Stop2:  f32.Pt(0, float32(washH)),
			Color2: color.NRGBA{R: th.Palette.Wash.R, G: th.Palette.Wash.G, B: th.Palette.Wash.B, A: 0},
		}.Add(gtx.Ops)
		paint.PaintOp{}.Add(gtx.Ops)
		wStack.Pop()
	}

	// Tile the 256×256 micro-dot grain across the canvas.
	th.grainOp.Add(gtx.Ops)
	for y := 0; y < size.Y; y += grainTileSize {
		for x := 0; x < size.X; x += grainTileSize {
			t := op.Offset(image.Pt(x, y)).Push(gtx.Ops)
			c := clip.Rect(image.Rect(0, 0, grainTileSize, grainTileSize)).Push(gtx.Ops)
			paint.PaintOp{}.Add(gtx.Ops)
			c.Pop()
			t.Pop()
		}
	}
}

func hexNRGBA(rgb uint32, a uint8) color.NRGBA {
	return color.NRGBA{
		R: uint8((rgb >> 16) & 0xFF),
		G: uint8((rgb >> 8) & 0xFF),
		B: uint8(rgb & 0xFF),
		A: a,
	}
}

func withAlpha(c color.NRGBA, a uint8) color.NRGBA {
	c.A = a
	return c
}

// FillRoundedRect fills a uniform rounded rectangle with a solid color.
func FillRoundedRect(ops *op.Ops, rect image.Rectangle, radius int, c color.NRGBA) {
	if rect.Empty() || c.A == 0 {
		return
	}
	spec := cachedRRectPath(rect.Dx(), rect.Dy(), radius, radius, radius, radius)
	off := op.Offset(rect.Min).Push(ops)
	st := clip.Outline{Path: spec}.Op().Push(ops)
	paint.Fill(ops, c)
	st.Pop()
	off.Pop()
}

// fillTopRoundedRect fills a rectangle with only its top corners rounded.
func fillTopRoundedRect(ops *op.Ops, rect image.Rectangle, radius int, c color.NRGBA) {
	if rect.Empty() || c.A == 0 {
		return
	}
	spec := cachedRRectPath(rect.Dx(), rect.Dy(), radius, radius, 0, 0)
	off := op.Offset(rect.Min).Push(ops)
	st := clip.Outline{Path: spec}.Op().Push(ops)
	paint.Fill(ops, c)
	st.Pop()
	off.Pop()
}

// fillBottomRoundedRect fills a rectangle with only its bottom corners rounded.
func fillBottomRoundedRect(ops *op.Ops, rect image.Rectangle, radius int, c color.NRGBA) {
	if rect.Empty() || c.A == 0 {
		return
	}
	spec := cachedRRectPath(rect.Dx(), rect.Dy(), 0, 0, radius, radius)
	off := op.Offset(rect.Min).Push(ops)
	st := clip.Outline{Path: spec}.Op().Push(ops)
	paint.Fill(ops, c)
	st.Pop()
	off.Pop()
}

// FillVerticalGradient fills a uniform rounded rectangle with a top-to-bottom linear gradient.
func FillVerticalGradient(ops *op.Ops, rect image.Rectangle, radius int, top, bottom color.NRGBA) {
	if rect.Empty() {
		return
	}
	w, h := rect.Dx(), rect.Dy()
	spec := cachedRRectPath(w, h, radius, radius, radius, radius)
	off := op.Offset(rect.Min).Push(ops)
	st := clip.Outline{Path: spec}.Op().Push(ops)
	paint.LinearGradientOp{
		Stop1:  f32.Pt(0, 0),
		Color1: top,
		Stop2:  f32.Pt(0, float32(h)),
		Color2: bottom,
	}.Add(ops)
	paint.PaintOp{}.Add(ops)
	st.Pop()
	off.Pop()
}

// StrokeRoundedRect strokes the perimeter of a uniform rounded rectangle.
func StrokeRoundedRect(ops *op.Ops, rect image.Rectangle, radius int, width float32, c color.NRGBA) {
	if rect.Empty() || c.A == 0 || width <= 0 {
		return
	}
	spec := cachedRRectPath(rect.Dx(), rect.Dy(), radius, radius, radius, radius)
	off := op.Offset(rect.Min).Push(ops)
	st := clip.Stroke{
		Path:  spec,
		Width: width,
	}.Op().Push(ops)
	paint.Fill(ops, c)
	st.Pop()
	off.Pop()
}

// DrawTopBevel paints a subtle 1px lit top rim inside a rounded rectangle.
func DrawTopBevel(ops *op.Ops, rect image.Rectangle, radius int, c color.NRGBA) {
	if rect.Dx() <= radius*2 || rect.Dy() < 2 || c.A == 0 {
		return
	}
	x0 := rect.Min.X + max(radius/2, 1)
	x1 := rect.Max.X - max(radius/2, 1)
	if x1 <= x0 {
		return
	}
	st := clip.Rect(image.Rect(x0, rect.Min.Y+1, x1, rect.Min.Y+2)).Push(ops)
	paint.Fill(ops, c)
	st.Pop()
}

// DrawRecessedWell paints a recessed Tactile Studio well (switches, counts, segmented controls).
func (th *Theme) DrawRecessedWell(ops *op.Ops, rect image.Rectangle, radius int) {
	FillRoundedRect(ops, rect, radius, th.Palette.Well)
	// Subtle inner top shade.
	if rect.Dy() >= 4 {
		spec := cachedRRectPath(rect.Dx(), rect.Dy(), radius, radius, radius, radius)
		off := op.Offset(rect.Min).Push(ops)
		sh := clip.Outline{Path: spec}.Op().Push(ops)
		paint.LinearGradientOp{
			Stop1:  f32.Pt(0, 0),
			Color1: th.Palette.WellShade,
			Stop2:  f32.Pt(0, 4),
			Color2: withAlpha(th.Palette.WellShade, 0),
		}.Add(ops)
		paint.PaintOp{}.Add(ops)
		sh.Pop()
		off.Pop()
	}
	StrokeRoundedRect(ops, rect, radius, 1, th.Palette.Hair)
}
