package nativeui

import (
	"image"
	"image/color"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
)

// ThemeMode selects light, dark, or OS-matched appearance.
type ThemeMode uint8

const (
	ThemeLight ThemeMode = iota
	ThemeDark
	ThemeSystem
)

// BrandStripes are the five Mixtape cassette colours in canonical order.
var BrandStripes = [5]color.NRGBA{
	hexNRGBA(0xFF4436, 0xFF), // Skills (red)
	hexNRGBA(0xFF8A1F, 0xFF), // Instructions (orange)
	hexNRGBA(0xFFB800, 0xFF), // Memory (amber)
	hexNRGBA(0x3DBE7A, 0xFF), // Hooks (green)
	hexNRGBA(0x3EC6E0, 0xFF), // MCP / Board (cyan)
}

// StripeCookies is the distinct magenta accent for opt-in Cookies.
var StripeCookies = hexNRGBA(0xD85AA8, 0xFF)

// Palette holds the Tactile Studio color tokens from documents/design.md.
// Field names mirror internal/core/ui.Tokens so this kit can consume shared
// tokens directly without reshaping.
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

// LightPalette returns the warm paper Tactile Studio palette.
func LightPalette() Palette {
	return Palette{
		Ground:      hexNRGBA(0xF5F2EB, 0xFF),
		Grain:       hexNRGBA(0x17171A, 0x0A), // ~3.5% ink micro-dot
		Wash:        hexNRGBA(0xFFFFFF, 0x80),
		Surface:     hexNRGBA(0xFFFFFF, 0xFF),
		SurfaceHead: hexNRGBA(0xFAF7F0, 0xFF),
		Bevel:       hexNRGBA(0xFFFFFF, 0xE6),
		Shadow:      hexNRGBA(0x17171A, 0x12),
		Well:        hexNRGBA(0xEAE5DA, 0xFF),
		WellShade:   hexNRGBA(0x17171A, 0x1A),
		WellLip:     hexNRGBA(0xFFFFFF, 0xCC),
		TrackOn:     hexNRGBA(0xFFFFFF, 0xFF),
		Thumb:       hexNRGBA(0xFFFFFF, 0xFF),
		ThumbNotch:  hexNRGBA(0x17171A, 0x38),
		Field:       hexNRGBA(0xFFFFFF, 0xFF),

		NavPlate: hexNRGBA(0xE8E6E0, 0xFF),
		NavBezel: hexNRGBA(0xBDBAB2, 0xFF),
		BrandInk: hexNRGBA(0x16161A, 0xFF),

		KeyBgTop:        hexNRGBA(0xF8F7F4, 0xFF),
		KeyBgBottom:     hexNRGBA(0xE5E3DC, 0xFF),
		KeyActiveTop:    hexNRGBA(0xE2E0D9, 0xFF),
		KeyActiveBottom: hexNRGBA(0xECEAE3, 0xFF),
		KeyBorder:       hexNRGBA(0xB5B2AA, 0xFF),
		KeyHighlight:    hexNRGBA(0xFFFFFF, 0xD9),
		KeyExtrude:      hexNRGBA(0x9D9A91, 0xFF),

		BtnInkTop:     hexNRGBA(0x28272E, 0xFF),
		BtnInkBottom:  hexNRGBA(0x16161A, 0xFF),
		BtnInkBorder:  hexNRGBA(0x121114, 0xFF),
		BtnInkFg:      hexNRGBA(0xFFF4DC, 0xFF),
		BtnInkExtrude: hexNRGBA(0x070709, 0xFF),

		Ink:        hexNRGBA(0x17171A, 0xFF),
		InkSoft:    hexNRGBA(0x3B3842, 0xFF),
		Muted:      hexNRGBA(0x5C5866, 0xFF),
		Hair:       hexNRGBA(0xE4E0D7, 0xFF),
		HairStrong: hexNRGBA(0xCFCAC0, 0xFF),

		Accent:      hexNRGBA(0x1A6F82, 0xFF),
		AccentDeep:  hexNRGBA(0x12505E, 0xFF),
		AccentSoft:  hexNRGBA(0x1A6F82, 0x18),
		Problem:     hexNRGBA(0xBA2A20, 0xFF),
		ProblemSoft: hexNRGBA(0xBA2A20, 0x16),
		WarnInk:     hexNRGBA(0x8A5A00, 0xFF),
		WarnBg:      hexNRGBA(0xFFB800, 0x24),
		WarnBorder:  hexNRGBA(0xB47A00, 0x8C),
		Live:        hexNRGBA(0x3DBE7A, 0xFF),
		LiveSoft:    hexNRGBA(0x3DBE7A, 0x24),
		LiveBorder:  hexNRGBA(0x1B6E43, 0x6B),
		Locked:      hexNRGBA(0xFFB800, 0xFF),
		Cream:       hexNRGBA(0xFFF4DC, 0xFF),
		Tape:        hexNRGBA(0x0A0A0C, 0xFF),

		CodeBg:    hexNRGBA(0x17171A, 0xFF),
		CodeFg:    hexNRGBA(0xEDEAE4, 0xFF),
		DiffAdd:   hexNRGBA(0x8FDCEB, 0xFF),
		DiffDel:   hexNRGBA(0xFF9C94, 0xFF),
		DiffHunk:  hexNRGBA(0xA29DAA, 0xFF),
		DiffAddBg: hexNRGBA(0x3EC6E0, 0x2E),
		DiffDelBg: hexNRGBA(0xFF6B60, 0x38),

		Scrim: hexNRGBA(0x0A0A0C, 0x70),
	}
}

// DarkPalette returns the anodized dark studio chassis Tactile Studio palette.
func DarkPalette() Palette {
	return Palette{
		Ground:      hexNRGBA(0x0D0C10, 0xFF),
		Grain:       hexNRGBA(0xFFF4DC, 0x09), // ~3.5% cream micro-dot
		Wash:        hexNRGBA(0xFFECC8, 0x0A),
		Surface:     hexNRGBA(0x18171D, 0xFF),
		SurfaceHead: hexNRGBA(0x1F1E25, 0xFF),
		Bevel:       hexNRGBA(0xFFF4DC, 0x16),
		Shadow:      hexNRGBA(0x000000, 0x7A),
		Well:        hexNRGBA(0x09080C, 0xFF),
		WellShade:   hexNRGBA(0x000000, 0xB3),
		WellLip:     hexNRGBA(0xFFF4DC, 0x0C),
		TrackOn:     hexNRGBA(0x2A282F, 0xFF),
		Thumb:       hexNRGBA(0xEDEAE4, 0xFF),
		ThumbNotch:  hexNRGBA(0x0A0A0C, 0x59),
		Field:       hexNRGBA(0x131217, 0xFF),

		NavPlate: hexNRGBA(0x19191E, 0xFF),
		NavBezel: hexNRGBA(0x2F2E37, 0xFF),
		BrandInk: hexNRGBA(0xFFF4DC, 0xFF),

		KeyBgTop:        hexNRGBA(0x2A2A32, 0xFF),
		KeyBgBottom:     hexNRGBA(0x1F1F26, 0xFF),
		KeyActiveTop:    hexNRGBA(0x16161B, 0xFF),
		KeyActiveBottom: hexNRGBA(0x1D1D24, 0xFF),
		KeyBorder:       hexNRGBA(0x383742, 0xFF),
		KeyHighlight:    hexNRGBA(0xFFF4DC, 0x1A),
		KeyExtrude:      hexNRGBA(0x09090B, 0xFF),

		BtnInkTop:     hexNRGBA(0xFFF7E6, 0xFF),
		BtnInkBottom:  hexNRGBA(0xEBDDC0, 0xFF),
		BtnInkBorder:  hexNRGBA(0xFFF4DC, 0xFF),
		BtnInkFg:      hexNRGBA(0x0A0A0C, 0xFF),
		BtnInkExtrude: hexNRGBA(0x09090B, 0xFF),

		Ink:        hexNRGBA(0xEDEAE4, 0xFF),
		InkSoft:    hexNRGBA(0xCBC6CF, 0xFF),
		Muted:      hexNRGBA(0xA29DAA, 0xFF),
		Hair:       hexNRGBA(0x2B2930, 0xFF),
		HairStrong: hexNRGBA(0x3C3943, 0xFF),

		Accent:      hexNRGBA(0x3EC6E0, 0xFF),
		AccentDeep:  hexNRGBA(0x7FD9EA, 0xFF),
		AccentSoft:  hexNRGBA(0x3EC6E0, 0x1B),
		Problem:     hexNRGBA(0xFF6B60, 0xFF),
		ProblemSoft: hexNRGBA(0xFF6B60, 0x20),
		WarnInk:     hexNRGBA(0xFFCB47, 0xFF),
		WarnBg:      hexNRGBA(0xFFB800, 0x24),
		WarnBorder:  hexNRGBA(0xFFCB47, 0x80),
		Live:        hexNRGBA(0x3DBE7A, 0xFF),
		LiveSoft:    hexNRGBA(0x3DBE7A, 0x2C),
		LiveBorder:  hexNRGBA(0x5ED695, 0x7A),
		Locked:      hexNRGBA(0xFFB800, 0xFF),
		Cream:       hexNRGBA(0xFFF4DC, 0xFF),
		Tape:        hexNRGBA(0x0A0A0C, 0xFF),

		CodeBg:    hexNRGBA(0x0A0A0C, 0xFF),
		CodeFg:    hexNRGBA(0xEDEAE4, 0xFF),
		DiffAdd:   hexNRGBA(0x8FDCEB, 0xFF),
		DiffDel:   hexNRGBA(0xFF9C94, 0xFF),
		DiffHunk:  hexNRGBA(0xA29DAA, 0xFF),
		DiffAddBg: hexNRGBA(0x3EC6E0, 0x2E),
		DiffDelBg: hexNRGBA(0xFF6B60, 0x38),

		Scrim: hexNRGBA(0x050508, 0xB8),
	}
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

// buildGrainTile creates a tiny 32×32 RGBA tile containing the 4px micro-dot
// grain pattern so drawing it across the canvas costs a single tiled texture.
func buildGrainTile(dot color.NRGBA) paint.ImageOp {
	const tileSize = 32
	img := image.NewRGBA(image.Rect(0, 0, tileSize, tileSize))
	r := uint8(uint16(dot.R) * uint16(dot.A) / 255)
	g := uint8(uint16(dot.G) * uint16(dot.A) / 255)
	b := uint8(uint16(dot.B) * uint16(dot.A) / 255)
	prem := color.RGBA{R: r, G: g, B: b, A: dot.A}
	for y := 0; y < tileSize; y += 4 {
		for x := 0; x < tileSize; x += 4 {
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
	if washH > 0 {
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

	// Tile the 32×32 micro-dot grain across the canvas.
	th.grainOp.Add(gtx.Ops)
	const tile = 32
	for y := 0; y < size.Y; y += tile {
		for x := 0; x < size.X; x += tile {
			t := op.Offset(image.Pt(x, y)).Push(gtx.Ops)
			c := clip.Rect(image.Rect(0, 0, tile, tile)).Push(gtx.Ops)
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
	st := clip.UniformRRect(rect, radius).Push(ops)
	paint.Fill(ops, c)
	st.Pop()
}

// FillVerticalGradient fills a uniform rounded rectangle with a top-to-bottom linear gradient.
func FillVerticalGradient(ops *op.Ops, rect image.Rectangle, radius int, top, bottom color.NRGBA) {
	if rect.Empty() {
		return
	}
	st := clip.UniformRRect(rect, radius).Push(ops)
	paint.LinearGradientOp{
		Stop1:  f32.Pt(float32(rect.Min.X), float32(rect.Min.Y)),
		Color1: top,
		Stop2:  f32.Pt(float32(rect.Min.X), float32(rect.Max.Y)),
		Color2: bottom,
	}.Add(ops)
	paint.PaintOp{}.Add(ops)
	st.Pop()
}

// StrokeRoundedRect strokes the perimeter of a uniform rounded rectangle.
func StrokeRoundedRect(ops *op.Ops, rect image.Rectangle, radius int, width float32, c color.NRGBA) {
	if rect.Empty() || c.A == 0 || width <= 0 {
		return
	}
	rr := clip.UniformRRect(rect, radius)
	st := clip.Stroke{
		Path:  rr.Path(ops),
		Width: width,
	}.Op().Push(ops)
	paint.Fill(ops, c)
	st.Pop()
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
		sh := clip.UniformRRect(rect, radius).Push(ops)
		paint.LinearGradientOp{
			Stop1:  f32.Pt(0, float32(rect.Min.Y)),
			Color1: th.Palette.WellShade,
			Stop2:  f32.Pt(0, float32(rect.Min.Y+4)),
			Color2: withAlpha(th.Palette.WellShade, 0),
		}.Add(ops)
		paint.PaintOp{}.Add(ops)
		sh.Pop()
	}
	StrokeRoundedRect(ops, rect, radius, 1, th.Palette.Hair)
}
