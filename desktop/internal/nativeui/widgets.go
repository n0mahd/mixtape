package nativeui

import (
	"image"
	"image/color"
	"strconv"
	"strings"

	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"

	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

// Text draws a styled label using the theme's shaper.
func (th *Theme) Text(gtx layout.Context, f font.Font, size unit.Sp, c color.NRGBA, s string) layout.Dimensions {
	return th.TextAligned(gtx, f, size, c, text.Start, 0, s)
}

// TextAligned draws a label with explicit alignment and max lines (0 = unlimited).
func (th *Theme) TextAligned(gtx layout.Context, f font.Font, size unit.Sp, c color.NRGBA, align text.Alignment, maxLines int, s string) layout.Dimensions {
	m := op.Record(gtx.Ops)
	paint.ColorOp{Color: c}.Add(gtx.Ops)
	colMacro := m.Stop()

	lbl := widget.Label{
		Alignment: align,
		MaxLines:  maxLines,
	}
	return lbl.Layout(gtx, th.Shaper, f, size, s, colMacro)
}

// ButtonVariant selects the visual style of a HardwareButton.
type ButtonVariant uint8

const (
	ButtonSecondary ButtonVariant = iota
	ButtonPrimary
	ButtonDanger
	ButtonGhost
)

// HardwareButton renders a Tactile Studio keycap button with a vertical
// faceplate gradient, 1px top highlight, 2px bottom extrusion, and 1px
// physical depress when pressed or active.
type HardwareButton struct {
	Label   string
	Variant ButtonVariant
	Icon    IconKind
	Active  bool
	Compact bool
	Fill    bool
}

// Layout renders the button inside click state clk.
func (b HardwareButton) Layout(gtx layout.Context, th *Theme, clk *widget.Clickable) layout.Dimensions {
	pressed := b.Active || (clk != nil && clk.Pressed())

	padX := unit.Dp(12)
	padY := unit.Dp(7)
	fontSize := unit.Sp(13)
	if b.Compact {
		padX = unit.Dp(9)
		padY = unit.Dp(5)
		fontSize = unit.Sp(12)
	}

	var topCol, botCol, borderCol, fgCol, extrudeCol, hlCol color.NRGBA
	switch b.Variant {
	case ButtonPrimary:
		topCol = th.Palette.BtnInkTop
		botCol = th.Palette.BtnInkBottom
		borderCol = th.Palette.BtnInkBorder
		fgCol = th.Palette.BtnInkFg
		extrudeCol = th.Palette.BtnInkExtrude
		hlCol = withAlpha(color.NRGBA{R: 255, G: 255, B: 255, A: 255}, 0x30)
		if th.Dark {
			hlCol = withAlpha(color.NRGBA{R: 255, G: 255, B: 255, A: 255}, 0xCC)
		}
	case ButtonDanger:
		if th.Dark {
			topCol = hexNRGBA(0x3D1A1F, 0xFF)
			botCol = hexNRGBA(0x2F1317, 0xFF)
			borderCol = hexNRGBA(0xFF6B6B, 0xB8)
			fgCol = hexNRGBA(0xFFA3A3, 0xFF)
			extrudeCol = hexNRGBA(0x160709, 0xFF)
			hlCol = withAlpha(hexNRGBA(0xFF9E9E, 0xFF), 0x26)
		} else {
			topCol = th.Palette.ProblemSoft
			botCol = th.Palette.ProblemSoft
			borderCol = withAlpha(th.Palette.Problem, 0x90)
			fgCol = th.Palette.Problem
			extrudeCol = withAlpha(th.Palette.Problem, 0x40)
			hlCol = th.Palette.Bevel
		}
	case ButtonGhost:
		topCol = color.NRGBA{}
		botCol = color.NRGBA{}
		borderCol = color.NRGBA{}
		fgCol = th.Palette.InkSoft
		extrudeCol = color.NRGBA{}
		hlCol = color.NRGBA{}
	default: // ButtonSecondary
		topCol = th.Palette.KeyBgTop
		botCol = th.Palette.KeyBgBottom
		borderCol = th.Palette.KeyBorder
		fgCol = th.Palette.Ink
		extrudeCol = th.Palette.KeyExtrude
		hlCol = th.Palette.KeyHighlight
		if pressed {
			topCol = th.Palette.KeyActiveTop
			botCol = th.Palette.KeyActiveBottom
		}
	}

	drawBody := func(gtx layout.Context) layout.Dimensions {
		contentMacro := op.Record(gtx.Ops)
		innerGtx := gtx
		innerGtx.Constraints.Min = image.Point{}
		dims := layout.Inset{
			Top:    padY,
			Bottom: padY,
			Left:   padX,
			Right:  padX,
		}.Layout(innerGtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if b.Icon == IconNone {
						return layout.Dimensions{}
					}
					return layout.Inset{Right: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return DrawIcon(gtx, b.Icon, unit.Dp(13), fgCol)
					})
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUISemiBold(), fontSize, fgCol, b.Label)
				}),
			)
		})
		call := contentMacro.Stop()

		w := dims.Size.X
		if b.Fill && gtx.Constraints.Min.X > w {
			w = gtx.Constraints.Min.X
		}
		h := dims.Size.Y
		rad := gtx.Dp(unit.Dp(5))
		extrudePx := gtx.Dp(unit.Dp(2))
		if b.Variant == ButtonGhost {
			extrudePx = 0
		}

		yOff := 0
		if pressed && b.Variant != ButtonGhost {
			yOff = gtx.Dp(unit.Dp(1))
		}

		// 2px bottom extrusion when not pressed.
		if !pressed && extrudePx > 0 {
			extRect := image.Rect(0, extrudePx, w, h+extrudePx)
			FillRoundedRect(gtx.Ops, extRect, rad, extrudeCol)
		}

		faceRect := image.Rect(0, yOff, w, h+yOff)
		if b.Variant != ButtonGhost {
			FillVerticalGradient(gtx.Ops, faceRect, rad, topCol, botCol)
			if !pressed {
				DrawTopBevel(gtx.Ops, faceRect, rad, hlCol)
			}
			StrokeRoundedRect(gtx.Ops, faceRect, rad, 1, borderCol)
		}

		// Center label horizontally if Fill widened the button.
		xPad := (w - dims.Size.X) / 2
		st := op.Offset(image.Pt(xPad, yOff)).Push(gtx.Ops)
		call.Add(gtx.Ops)
		st.Pop()

		return layout.Dimensions{Size: image.Pt(w, h+extrudePx)}
	}

	if clk == nil {
		return drawBody(gtx)
	}
	return clk.Layout(gtx, drawBody)
}

// BadgeTone selects the semantic tone of a Badge pill.
type BadgeTone uint8

const (
	BadgeNeutral BadgeTone = iota
	BadgeAccent
	BadgeWarn
	BadgeSuccess
	BadgeProblem
)

// Badge draws a compact mono pill badge.
func (th *Theme) Badge(gtx layout.Context, label string, tone BadgeTone) layout.Dimensions {
	var bg, border, fg color.NRGBA
	switch tone {
	case BadgeAccent:
		bg = th.Palette.AccentSoft
		border = withAlpha(th.Palette.Accent, 0x58)
		fg = th.Palette.Accent
	case BadgeWarn:
		bg = th.Palette.WarnBg
		border = th.Palette.WarnBorder
		fg = th.Palette.WarnInk
	case BadgeSuccess:
		bg = th.Palette.LiveSoft
		border = th.Palette.LiveBorder
		fg = th.Palette.Live
	case BadgeProblem:
		bg = th.Palette.ProblemSoft
		border = withAlpha(th.Palette.Problem, 0x70)
		fg = th.Palette.Problem
	default:
		bg = th.Palette.Well
		border = th.Palette.HairStrong
		fg = th.Palette.Muted
	}

	m := op.Record(gtx.Ops)
	inner := gtx
	inner.Constraints.Min = image.Point{}
	dims := layout.Inset{
		Top:    unit.Dp(2),
		Bottom: unit.Dp(2),
		Left:   unit.Dp(7),
		Right:  unit.Dp(7),
	}.Layout(inner, func(gtx layout.Context) layout.Dimensions {
		return th.Text(gtx, FontMonoMedium(), unit.Sp(11), fg, label)
	})
	call := m.Stop()

	rect := image.Rectangle{Max: dims.Size}
	rad := dims.Size.Y / 2
	FillRoundedRect(gtx.Ops, rect, rad, bg)
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, border)
	call.Add(gtx.Ops)
	return dims
}

// LEDTone selects the color of a StatusLED indicator.
type LEDTone uint8

const (
	LEDLive LEDTone = iota
	LEDWarn
	LEDAccent
	LEDProblem
	LEDMuted
)

// StatusLED draws a crisp glowing dot beside a label.
func (th *Theme) StatusLED(gtx layout.Context, tone LEDTone, label string) layout.Dimensions {
	var dot color.NRGBA
	switch tone {
	case LEDLive:
		dot = th.Palette.Live
	case LEDWarn:
		dot = th.Palette.Locked
	case LEDAccent:
		dot = th.Palette.Accent
	case LEDProblem:
		dot = th.Palette.Problem
	default:
		dot = withAlpha(th.Palette.Muted, 0x80)
	}

	return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			d := gtx.Dp(unit.Dp(8))
			glow := image.Rect(-2, -2, d+2, d+2)
			FillRoundedRect(gtx.Ops, glow, (d+4)/2, withAlpha(dot, 0x40))
			FillRoundedRect(gtx.Ops, image.Rect(0, 0, d, d), d/2, dot)
			return layout.Dimensions{Size: image.Pt(d, d)}
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if label == "" {
				return layout.Dimensions{}
			}
			return layout.Inset{Left: unit.Dp(7)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUISemiBold(), unit.Sp(12.5), th.Palette.Ink, label)
			})
		}),
	)
}

// SectionCard draws a beveled Tactile Studio sheet (8px radius, 1px hair
// border, subtle drop shadow, optional SurfaceHead bar with recessed count pill).
type SectionCard struct {
	Title          string
	Count          string
	TitleAccessory layout.Widget
	HeaderExtra    layout.Widget
	Trailing       layout.Widget
	NoPad          bool
}

// Layout renders the section card wrapping body.
func (c SectionCard) Layout(gtx layout.Context, th *Theme, body layout.Widget) layout.Dimensions {
	rad := gtx.Dp(unit.Dp(8))
	m := op.Record(gtx.Ops)

	dims := layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if c.Title == "" && c.Trailing == nil && c.TitleAccessory == nil {
				return layout.Dimensions{}
			}
			hm := op.Record(gtx.Ops)
			hDims := layout.Inset{
				Top:    unit.Dp(10),
				Bottom: unit.Dp(10),
				Left:   unit.Dp(14),
				Right:  unit.Dp(14),
			}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUISemiBold(), unit.Sp(13.5), th.Palette.Ink, c.Title)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if c.Count == "" {
							return layout.Dimensions{}
						}
						return layout.Inset{Left: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return th.Badge(gtx, c.Count, BadgeNeutral)
						})
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if c.TitleAccessory == nil {
							return layout.Dimensions{}
						}
						return layout.Inset{Left: unit.Dp(7)}.Layout(gtx, c.TitleAccessory)
					}),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if c.Trailing == nil {
							return layout.Dimensions{}
						}
						return c.Trailing(gtx)
					}),
				)
			})
			hCall := hm.Stop()

			headRect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, hDims.Size.Y)}
			fillTopRoundedRect(gtx.Ops, headRect, rad, th.Palette.SurfaceHead)
			// Bottom 1px divider under header bar.
			div := clip.Rect(image.Rect(0, hDims.Size.Y-1, headRect.Max.X, hDims.Size.Y)).Push(gtx.Ops)
			paint.Fill(gtx.Ops, th.Palette.Hair)
			div.Pop()

			hCall.Add(gtx.Ops)
			return layout.Dimensions{Size: headRect.Max}
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if c.HeaderExtra == nil {
				return layout.Dimensions{}
			}
			return c.HeaderExtra(gtx)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if body == nil {
				return layout.Dimensions{}
			}
			if c.NoPad {
				return body(gtx)
			}
			return layout.Inset{
				Top:    unit.Dp(12),
				Bottom: unit.Dp(12),
				Left:   unit.Dp(14),
				Right:  unit.Dp(14),
			}.Layout(gtx, body)
		}),
	)
	contentCall := m.Stop()

	cardRect := image.Rectangle{Max: image.Pt(max(dims.Size.X, gtx.Constraints.Min.X), dims.Size.Y)}
	// Soft drop shadow beneath card.
	shRect := cardRect.Add(image.Pt(0, gtx.Dp(unit.Dp(2))))
	FillRoundedRect(gtx.Ops, shRect, rad, th.Palette.Shadow)
	// Card surface.
	FillRoundedRect(gtx.Ops, cardRect, rad, th.Palette.Surface)
	// Clip inner content with an axis-aligned rect (avoiding nested rounded clips
	// that allocate a second R16F FBO intersection atlas in Gio's stenciler).
	cl := clip.Rect(cardRect).Push(gtx.Ops)
	contentCall.Add(gtx.Ops)
	cl.Pop()
	// Top 1px bevel highlight + perimeter border.
	DrawTopBevel(gtx.Ops, cardRect, rad, th.Palette.Bevel)
	StrokeRoundedRect(gtx.Ops, cardRect, rad, 1, th.Palette.Hair)

	return layout.Dimensions{Size: cardRect.Max}
}

// PillSwitch renders a Tactile Studio toggle switch with a recessed track and
// a sliding thumb carrying a subtle center grip notch.
type PillSwitch struct {
	Label string
}

// Layout renders the switch bound to boolean state b.
func (s PillSwitch) Layout(gtx layout.Context, th *Theme, b *widget.Bool) layout.Dimensions {
	if b == nil {
		return layout.Dimensions{}
	}
	return b.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				w := gtx.Dp(unit.Dp(36))
				h := gtx.Dp(unit.Dp(20))
				rect := image.Rect(0, 0, w, h)
				rad := h / 2
				if b.Value {
					FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Accent)
					StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Accent)
				} else {
					th.DrawRecessedWell(gtx.Ops, rect, rad)
				}
				thumbD := h - gtx.Dp(unit.Dp(4))
				thumbY := gtx.Dp(unit.Dp(2))
				thumbX := gtx.Dp(unit.Dp(2))
				if b.Value {
					thumbX = w - thumbD - gtx.Dp(unit.Dp(2))
				}
				thumbRect := image.Rect(thumbX, thumbY, thumbX+thumbD, thumbY+thumbD)
				FillRoundedRect(gtx.Ops, thumbRect, thumbD/2, th.Palette.Thumb)
				// Center tactile grip notch.
				nx := thumbX + thumbD/2
				notch := image.Rect(nx, thumbY+4, nx+1, thumbY+thumbD-4)
				st := clip.Rect(notch).Push(gtx.Ops)
				paint.Fill(gtx.Ops, th.Palette.ThumbNotch)
				st.Pop()
				return layout.Dimensions{Size: image.Pt(w, h)}
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if s.Label == "" {
					return layout.Dimensions{}
				}
				return layout.Inset{Left: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUIMedium(), unit.Sp(13), th.Palette.Ink, s.Label)
				})
			}),
		)
	})
}

// SegmentOption defines one tab inside a SegmentedControl.
type SegmentOption struct {
	Label string
	Count string
}

// SegmentedControl holds clickable state for a recessed multi-option switch.
type SegmentedControl struct {
	Selected int
	Fill     bool
	clicks   []widget.Clickable
}

// Layout renders the segmented control and updates Selected when clicked.
// Returns true if the selection changed on this frame.
func (sc *SegmentedControl) Layout(gtx layout.Context, th *Theme, opts []SegmentOption, compact bool) (layout.Dimensions, bool) {
	for len(sc.clicks) < len(opts) {
		sc.clicks = append(sc.clicks, widget.Clickable{})
	}
	changed := false
	for i := range opts {
		if sc.clicks[i].Clicked(gtx) && sc.Selected != i {
			sc.Selected = i
			changed = true
		}
	}

	pad := unit.Dp(2)
	itemPadX := unit.Dp(11)
	itemPadY := unit.Dp(6)
	fontSize := unit.Sp(12.5)
	if compact {
		itemPadX = unit.Dp(6)
		itemPadY = unit.Dp(5)
		fontSize = unit.Sp(11.5)
	}

	m := op.Record(gtx.Ops)
	innerGtx := gtx
	if !sc.Fill {
		innerGtx.Constraints.Min.X = 0
	}
	dims := layout.UniformInset(pad).Layout(innerGtx, func(gtx layout.Context) layout.Dimensions {
		children := make([]layout.FlexChild, len(opts))
		for i, opt := range opts {
			idx := i
			o := opt
			active := sc.Selected == idx
			renderItem := func(gtx layout.Context) layout.Dimensions {
				return sc.clicks[idx].Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					im := op.Record(gtx.Ops)
					inner := gtx
					inner.Constraints.Min = image.Point{}
					iDims := layout.Inset{
						Top:    itemPadY,
						Bottom: itemPadY,
						Left:   itemPadX,
						Right:  itemPadX,
					}.Layout(inner, func(gtx layout.Context) layout.Dimensions {
						f := FontUIMedium()
						fg := th.Palette.Muted
						if active {
							f = FontUISemiBold()
							fg = th.Palette.Ink
						}
						return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, f, fontSize, fg, o.Label)
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								if o.Count == "" {
									return layout.Dimensions{}
								}
								return layout.Inset{Left: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
									tone := BadgeNeutral
									if active {
										tone = BadgeAccent
									}
									return th.Badge(gtx, o.Count, tone)
								})
							}),
						)
					})
					iCall := im.Stop()
					boxW := iDims.Size.X
					if sc.Fill && gtx.Constraints.Max.X > boxW {
						boxW = gtx.Constraints.Max.X
					}
					if active {
						r := image.Rectangle{Max: image.Pt(boxW, iDims.Size.Y)}
						rad := gtx.Dp(unit.Dp(4))
						FillRoundedRect(gtx.Ops, r, rad, th.Palette.TrackOn)
						DrawTopBevel(gtx.Ops, r, rad, th.Palette.Bevel)
						StrokeRoundedRect(gtx.Ops, r, rad, 1, th.Palette.Hair)
					}
					xOff := (boxW - iDims.Size.X) / 2
					st := op.Offset(image.Pt(xOff, 0)).Push(gtx.Ops)
					iCall.Add(gtx.Ops)
					st.Pop()
					return layout.Dimensions{Size: image.Pt(boxW, iDims.Size.Y)}
				})
			}
			if sc.Fill {
				children[idx] = layout.Flexed(1, renderItem)
			} else {
				children[idx] = layout.Rigid(renderItem)
			}
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, children...)
	})
	call := m.Stop()

	rect := image.Rectangle{Max: dims.Size}
	th.DrawRecessedWell(gtx.Ops, rect, gtx.Dp(unit.Dp(6)))
	call.Add(gtx.Ops)
	return dims, changed
}

// SearchInput renders a recessed Tactile Studio search field.
type SearchInput struct {
	Editor      widget.Editor
	Placeholder string
}

// Layout draws the search box.
func (s *SearchInput) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	s.Editor.SingleLine = true
	s.Editor.Submit = true

	m := op.Record(gtx.Ops)
	dims := layout.Inset{
		Top:    unit.Dp(7),
		Bottom: unit.Dp(7),
		Left:   unit.Dp(10),
		Right:  unit.Dp(10),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Right: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return DrawIcon(gtx, IconSearch, unit.Dp(13), th.Palette.Muted)
				})
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				if s.Editor.Len() == 0 && s.Placeholder != "" {
					th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, s.Placeholder)
				}
				tm := op.Record(gtx.Ops)
				paint.ColorOp{Color: th.Palette.Ink}.Add(gtx.Ops)
				textCol := tm.Stop()
				sm := op.Record(gtx.Ops)
				paint.ColorOp{Color: th.Palette.AccentSoft}.Add(gtx.Ops)
				selCol := sm.Stop()
				return s.Editor.Layout(gtx, th.Shaper, FontUI(), unit.Sp(13), textCol, selCol)
			}),
		)
	})
	call := m.Stop()

	rect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
	rad := gtx.Dp(unit.Dp(6))
	FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Field)
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.HairStrong)
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: rect.Max}
}

// CountTile describes one Tactile Studio Home count tile.
type CountTile struct {
	Title  string
	Count  string
	Detail string
	Stripe color.NRGBA // Zero alpha = unstriped (e.g. Artifacts).
	Click  *widget.Clickable
}

// Layout draws a CountTile with an optional 28×4dp top stripe bar.
func (t CountTile) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	draw := func(gtx layout.Context) layout.Dimensions {
		m := op.Record(gtx.Ops)
		dims := layout.Inset{
			Top:    unit.Dp(14),
			Bottom: unit.Dp(14),
			Left:   unit.Dp(16),
			Right:  unit.Dp(16),
		}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if t.Stripe.A == 0 {
						return layout.Spacer{Height: unit.Dp(4)}.Layout(gtx)
					}
					return DrawTileStripeBar(gtx, t.Stripe)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontMonoMedium(), unit.Sp(28), th.Palette.Ink, t.Count)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUISemiBold(), unit.Sp(14.5), th.Palette.Ink, t.Title)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(2)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.Muted, t.Detail)
				}),
			)
		})
		call := m.Stop()

		rect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
		rad := gtx.Dp(unit.Dp(8))
		FillRoundedRect(gtx.Ops, rect.Add(image.Pt(0, gtx.Dp(unit.Dp(2)))), rad, th.Palette.Shadow)
		FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Surface)
		DrawTopBevel(gtx.Ops, rect, rad, th.Palette.Bevel)
		StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Hair)
		call.Add(gtx.Ops)
		return layout.Dimensions{Size: rect.Max}
	}
	if t.Click != nil {
		return t.Click.Layout(gtx, draw)
	}
	return draw(gtx)
}

// TileGrid lays out CountTiles in a responsive multi-column grid.
func TileGrid(gtx layout.Context, th *Theme, cols int, gap unit.Dp, tiles []CountTile) layout.Dimensions {
	if cols < 1 {
		cols = 1
	}
	var rows []layout.FlexChild
	for i := 0; i < len(tiles); i += cols {
		start := i
		end := min(i+cols, len(tiles))
		if start > 0 {
			rows = append(rows, layout.Rigid(layout.Spacer{Height: gap}.Layout))
		}
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			var colsFlex []layout.FlexChild
			for c := 0; c < cols; c++ {
				if c > 0 {
					colsFlex = append(colsFlex, layout.Rigid(layout.Spacer{Width: gap}.Layout))
				}
				idx := start + c
				colsFlex = append(colsFlex, layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					if idx >= end {
						return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
					}
					return tiles[idx].Layout(gtx, th)
				}))
			}
			return layout.Flex{Axis: layout.Horizontal}.Layout(gtx, colsFlex...)
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
}

// ListRow renders an item row inside a SectionCard with an optional 3px left
// stripe bar, title, subtitle, mono metadata, and trailing action widget.
type ListRow struct {
	Title    string
	Subtitle string
	Meta     string
	Stripe   color.NRGBA
	Active   bool
	Divider  bool
	Trailing layout.Widget
}

// Layout draws the row.
func (r ListRow) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	m := op.Record(gtx.Ops)
	dims := layout.Inset{
		Top:    unit.Dp(10),
		Bottom: unit.Dp(10),
		Left:   unit.Dp(14),
		Right:  unit.Dp(14),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Baseline}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontUISemiBold(), unit.Sp(13.5), th.Palette.Ink, r.Title)
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								if r.Meta == "" {
									return layout.Dimensions{}
								}
								return layout.Inset{Left: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontMono(), unit.Sp(11.5), th.Palette.Muted, r.Meta)
								})
							}),
						)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if r.Subtitle == "" {
							return layout.Dimensions{}
						}
						return layout.Inset{Top: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.Muted, r.Subtitle)
						})
					}),
				)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if r.Trailing == nil {
					return layout.Dimensions{}
				}
				return layout.Inset{Left: unit.Dp(12)}.Layout(gtx, r.Trailing)
			}),
		)
	})
	call := m.Stop()

	w := gtx.Constraints.Max.X
	h := dims.Size.Y
	if r.Active {
		st := clip.Rect(image.Rect(0, 0, w, h)).Push(gtx.Ops)
		paint.Fill(gtx.Ops, th.Palette.AccentSoft)
		st.Pop()
		if r.Stripe.A > 0 {
			barW := gtx.Dp(unit.Dp(3))
			padY := min(gtx.Dp(unit.Dp(4)), h/4)
			barRect := image.Rect(0, padY, barW, max(h-padY, padY+1))
			FillRoundedRect(gtx.Ops, barRect, 2, r.Stripe)
		}
	}
	call.Add(gtx.Ops)
	if r.Divider {
		st := clip.Rect(image.Rect(0, h-1, w, h)).Push(gtx.Ops)
		paint.Fill(gtx.Ops, th.Palette.Hair)
		st.Pop()
	}
	return layout.Dimensions{Size: image.Pt(w, h)}
}

// CollapsibleDisclosure hides Advanced / CLI commands behind a clean toggle.
type CollapsibleDisclosure struct {
	Title string
	Open  bool
	click widget.Clickable
}

// Layout draws the disclosure header and, when Open, its body.
func (d *CollapsibleDisclosure) Layout(gtx layout.Context, th *Theme, body layout.Widget) layout.Dimensions {
	if d.click.Clicked(gtx) {
		d.Open = !d.Open
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return d.click.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					icon := IconChevronRight
					if d.Open {
						icon = IconChevronDown
					}
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return DrawIcon(gtx, icon, unit.Dp(12), th.Palette.Muted)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Left: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Muted, d.Title)
							})
						}),
					)
				})
			})
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if !d.Open || body == nil {
				return layout.Dimensions{}
			}
			return layout.Inset{Top: unit.Dp(6)}.Layout(gtx, body)
		}),
	)
}

// InfoPopover draws a compact (i) button that reveals an inline explanatory
// popover card when toggled open.
type InfoPopover struct {
	Text  string
	Open  bool
	click widget.Clickable
}

// LayoutTrigger draws just the clickable (i) icon button (suitable beside a section title).
func (p *InfoPopover) LayoutTrigger(gtx layout.Context, th *Theme) layout.Dimensions {
	if p.click.Clicked(gtx) {
		p.Open = !p.Open
	}
	return p.click.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		col := th.Palette.Muted
		if p.Open {
			col = th.Palette.Accent
		}
		return DrawIcon(gtx, IconInfo, unit.Dp(14), col)
	})
}

// LayoutPopover draws the expanded explanation bar when Open is true.
func (p *InfoPopover) LayoutPopover(gtx layout.Context, th *Theme) layout.Dimensions {
	if !p.Open || p.Text == "" {
		return layout.Dimensions{}
	}
	m := op.Record(gtx.Ops)
	dims := layout.Inset{
		Top:    unit.Dp(9),
		Bottom: unit.Dp(9),
		Left:   unit.Dp(14),
		Right:  unit.Dp(14),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.InkSoft, p.Text)
	})
	call := m.Stop()
	rect := image.Rect(0, 0, gtx.Constraints.Max.X, dims.Size.Y)
	st := clip.Rect(rect).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.AccentSoft)
	st.Pop()
	div := clip.Rect(image.Rect(0, rect.Max.Y-1, rect.Max.X, rect.Max.Y)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.Hair)
	div.Pop()
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: rect.Max}
}

// Layout draws the (i) icon trigger and optional popover card.
func (p *InfoPopover) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return p.LayoutTrigger(gtx, th)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if !p.Open || p.Text == "" {
				return layout.Dimensions{}
			}
			return layout.Inset{Top: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.InkSoft, p.Text)
				})
			})
		}),
	)
}

// DrawScrollbarIndicator draws a subtle vertical scrollbar thumb along the right
// edge of a scrollable viewport whenever the list content overflows.
func DrawScrollbarIndicator(gtx layout.Context, th *Theme, pos layout.Position) {
	viewH := gtx.Constraints.Max.Y
	viewW := gtx.Constraints.Max.X
	if viewH <= 40 || viewW <= 20 {
		return
	}
	if !pos.BeforeEnd && pos.First == 0 && pos.Offset <= 0 {
		return
	}
	totalEst := pos.Length
	if totalEst <= viewH {
		totalEst = viewH + max(pos.Offset, 0) + max(pos.OffsetLast, 0)
		if pos.BeforeEnd && totalEst <= viewH {
			totalEst = viewH + viewH/3
		}
	}
	if totalEst <= viewH {
		return
	}
	barW := gtx.Dp(unit.Dp(4))
	margin := gtx.Dp(unit.Dp(4))
	trackH := viewH - margin*2
	if trackH <= 20 {
		return
	}
	thumbH := max((trackH*viewH)/totalEst, gtx.Dp(unit.Dp(28)))
	if thumbH > trackH {
		thumbH = trackH
	}
	scrollRange := totalEst - viewH
	scrolled := max(pos.Offset, 0)
	if scrolled > scrollRange {
		scrolled = scrollRange
	}
	thumbY := margin
	if scrollRange > 0 {
		thumbY = margin + ((trackH - thumbH) * scrolled / scrollRange)
	}
	rect := image.Rect(viewW-margin-barW, thumbY, viewW-margin, thumbY+thumbH)
	thumbCol := withAlpha(th.Palette.Muted, 0x55)
	if th.Dark {
		thumbCol = withAlpha(th.Palette.Cream, 0x38)
	}
	FillRoundedRect(gtx.Ops, rect, barW/2, thumbCol)
}

// DiffView renders unified diff lines on dark CodeBg in IBM Plex Mono.
type DiffView struct {
	Lines []string
}

// Layout draws the diff block.
func (d DiffView) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	rad := gtx.Dp(unit.Dp(6))
	m := op.Record(gtx.Ops)
	dims := layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		children := make([]layout.FlexChild, len(d.Lines))
		for i, line := range d.Lines {
			ln := line
			children[i] = layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				var bg color.NRGBA
				fg := th.Palette.CodeFg
				switch {
				case strings.HasPrefix(ln, "@@"):
					fg = th.Palette.DiffHunk
				case strings.HasPrefix(ln, "+"):
					fg = th.Palette.DiffAdd
					bg = th.Palette.DiffAddBg
				case strings.HasPrefix(ln, "-"):
					fg = th.Palette.DiffDel
					bg = th.Palette.DiffDelBg
				}
				lm := op.Record(gtx.Ops)
				lDims := layout.Inset{
					Top:    unit.Dp(2),
					Bottom: unit.Dp(2),
					Left:   unit.Dp(12),
					Right:  unit.Dp(12),
				}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontMono(), unit.Sp(12), fg, ln)
				})
				lCall := lm.Stop()
				w := gtx.Constraints.Max.X
				if bg.A > 0 {
					st := clip.Rect(image.Rect(0, 0, w, lDims.Size.Y)).Push(gtx.Ops)
					paint.Fill(gtx.Ops, bg)
					st.Pop()
				}
				lCall.Add(gtx.Ops)
				return layout.Dimensions{Size: image.Pt(w, lDims.Size.Y)}
			})
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
	})
	call := m.Stop()

	rect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
	FillRoundedRect(gtx.Ops, rect, rad, th.Palette.CodeBg)
	cl := clip.Rect(rect).Push(gtx.Ops)
	call.Add(gtx.Ops)
	cl.Pop()
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Hair)
	return layout.Dimensions{Size: rect.Max}
}

// MarkdownView renders lightweight Markdown blocks (headings, paragraphs,
// bullet/ordered lists, blockquotes, rules, fenced IBM Plex Mono code blocks,
// and clickable http/https links). Supports either structured coreui.MarkdownBlock
// slices (preferred) or raw Markdown source.
type MarkdownView struct {
	Source     string
	Blocks     []coreui.MarkdownBlock
	OnOpenLink func(url string)
	linkClicks []widget.Clickable
}

// Layout draws the parsed Markdown blocks.
func (mv *MarkdownView) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	blocks := mv.Blocks
	if len(blocks) == 0 && strings.TrimSpace(mv.Source) != "" {
		blocks = coreui.ParseMarkdown(mv.Source)
	}
	var children []layout.FlexChild
	linkIdx := 0

	nextLinkClick := func() *widget.Clickable {
		for len(mv.linkClicks) <= linkIdx {
			mv.linkClicks = append(mv.linkClicks, widget.Clickable{})
		}
		clk := &mv.linkClicks[linkIdx]
		linkIdx++
		return clk
	}

	openSafeLink := func(rawURL string) {
		if mv.OnOpenLink == nil {
			return
		}
		if safeURL, ok := ValidateExternalURL(rawURL); ok {
			mv.OnOpenLink(safeURL)
		}
	}

	for i, blk := range blocks {
		b := blk
		if i > 0 {
			gap := unit.Dp(7)
			if b.Kind == coreui.MarkdownHeading {
				gap = unit.Dp(12)
			}
			children = append(children, layout.Rigid(layout.Spacer{Height: gap}.Layout))
		}
		switch b.Kind {
		case coreui.MarkdownHeading:
			size := unit.Sp(15)
			switch b.Level {
			case 1:
				size = unit.Sp(18)
			case 2:
				size = unit.Sp(16)
			case 3:
				size = unit.Sp(14.5)
			default:
				size = unit.Sp(13.5)
			}
			children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUIBold(), size, th.Palette.Ink, b.Text)
			}))
		case coreui.MarkdownList:
			for idx, item := range b.Items {
				prefix := "•"
				if b.Ordered {
					prefix = strconv.Itoa(idx+1) + "."
				}
				it := item
				pref := prefix
				if idx > 0 {
					children = append(children, layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout))
				}
				children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Start}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Left: unit.Dp(4), Right: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontUIBold(), unit.Sp(13), th.Palette.Accent, pref)
							})
						}),
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontUI(), unit.Sp(13.5), th.Palette.InkSoft, it)
						}),
					)
				}))
			}
		case coreui.MarkdownCode:
			children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				m := op.Record(gtx.Ops)
				dims := layout.Inset{
					Top:    unit.Dp(10),
					Bottom: unit.Dp(10),
					Left:   unit.Dp(12),
					Right:  unit.Dp(12),
				}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontMono(), unit.Sp(12), th.Palette.CodeFg, b.Text)
				})
				call := m.Stop()
				rect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
				rad := gtx.Dp(unit.Dp(6))
				FillRoundedRect(gtx.Ops, rect, rad, th.Palette.CodeBg)
				StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Hair)
				call.Add(gtx.Ops)
				return layout.Dimensions{Size: rect.Max}
			}))
		case coreui.MarkdownQuote:
			children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				m := op.Record(gtx.Ops)
				dims := layout.Inset{
					Top:    unit.Dp(4),
					Bottom: unit.Dp(4),
					Left:   unit.Dp(12),
					Right:  unit.Dp(8),
				}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, b.Text)
				})
				call := m.Stop()
				bar := clip.Rect(image.Rect(0, 0, gtx.Dp(unit.Dp(3)), dims.Size.Y)).Push(gtx.Ops)
				paint.Fill(gtx.Ops, th.Palette.Accent)
				bar.Pop()
				call.Add(gtx.Ops)
				return dims
			}))
		case coreui.MarkdownRule:
			children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: unit.Dp(4), Bottom: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					st := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
					paint.Fill(gtx.Ops, th.Palette.Hair)
					st.Pop()
					return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
				})
			}))
		default:
			// Check if paragraph is a single safe external link span.
			if len(b.Spans) == 1 && b.Spans[0].Href != "" {
				sp := b.Spans[0]
				clk := nextLinkClick()
				if clk.Clicked(gtx) {
					openSafeLink(sp.Href)
				}
				children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUIMedium(), unit.Sp(13.5), th.Palette.Accent, sp.Text)
					})
				}))
				continue
			}
			// Render paragraph text, plus clickable link pills for any inline external links.
			children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUI(), unit.Sp(13.5), th.Palette.InkSoft, b.Text)
			}))
			for _, sp := range b.Spans {
				if sp.Href == "" {
					continue
				}
				if _, ok := ValidateExternalURL(sp.Href); !ok {
					continue
				}
				link := sp
				clk := nextLinkClick()
				if clk.Clicked(gtx) {
					openSafeLink(link.Href)
				}
				children = append(children, layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout))
				children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Accent, link.Text+" ↗")
					})
				}))
			}
		}
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
}

// CodeEditor provides a scrollable monospace editor with Cmd/Ctrl+S save
// handling and an explicit dirty indicator.
type CodeEditor struct {
	Filename string
	Editor   widget.Editor
	Dirty    bool
	OnSave   func(content string)

	savedText string
	saveBtn   widget.Clickable
}

// SetContent loads text into the editor and resets its clean baseline.
func (ce *CodeEditor) SetContent(filename, content string) {
	ce.Filename = filename
	ce.savedText = content
	ce.Editor.SetText(content)
	ce.Dirty = false
}

// Layout draws the code editor card and processes Cmd/Ctrl+S save shortcuts.
func (ce *CodeEditor) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	// Register Cmd/Ctrl+S shortcut on this editor.
	event.Op(gtx.Ops, ce)
	for {
		ev, ok := gtx.Event(key.Filter{Name: "S", Required: key.ModShortcut})
		if !ok {
			break
		}
		if ke, ok := ev.(key.Event); ok && ke.State == key.Press {
			ce.triggerSave()
		}
	}

	if ce.saveBtn.Clicked(gtx) {
		ce.triggerSave()
	}

	for {
		_, ok := ce.Editor.Update(gtx)
		if !ok {
			break
		}
		ce.Dirty = ce.Editor.Text() != ce.savedText
	}

	title := ce.Filename
	if title == "" {
		title = "Untitled"
	}

	return SectionCard{
		Title: title,
		NoPad: true,
		Trailing: func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if !ce.Dirty {
						return th.Badge(gtx, "Saved", BadgeSuccess)
					}
					return th.Badge(gtx, "Unsaved", BadgeWarn)
				}),
				layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return HardwareButton{
						Label:   "Save",
						Variant: ButtonPrimary,
						Compact: true,
					}.Layout(gtx, th, &ce.saveBtn)
				}),
			)
		},
	}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
		m := op.Record(gtx.Ops)
		dims := layout.Inset{
			Top:    unit.Dp(12),
			Bottom: unit.Dp(12),
			Left:   unit.Dp(14),
			Right:  unit.Dp(14),
		}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			tm := op.Record(gtx.Ops)
			paint.ColorOp{Color: th.Palette.CodeFg}.Add(gtx.Ops)
			textCol := tm.Stop()
			sm := op.Record(gtx.Ops)
			paint.ColorOp{Color: th.Palette.AccentSoft}.Add(gtx.Ops)
			selCol := sm.Stop()
			ce.Editor.LineHeight = unit.Sp(19)
			return ce.Editor.Layout(gtx, th.Shaper, FontMono(), unit.Sp(12.5), textCol, selCol)
		})
		call := m.Stop()
		rect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, max(dims.Size.Y, gtx.Dp(unit.Dp(200))))}
		st := clip.Rect(rect).Push(gtx.Ops)
		paint.Fill(gtx.Ops, th.Palette.CodeBg)
		st.Pop()
		call.Add(gtx.Ops)
		return layout.Dimensions{Size: rect.Max}
	})
}

func (ce *CodeEditor) triggerSave() {
	txt := ce.Editor.Text()
	ce.savedText = txt
	ce.Dirty = false
	if ce.OnSave != nil {
		ce.OnSave(txt)
	}
}

var modalScrimTag = new(int)

// Modal draws a dimmed scrim backdrop that absorbs pointer events (so controls
// beneath the modal cannot be clicked through) and a centered Tactile Studio dialog card.
func Modal(gtx layout.Context, th *Theme, maxWidth unit.Dp, content layout.Widget) layout.Dimensions {
	full := image.Rectangle{Max: gtx.Constraints.Max}
	st := clip.Rect(full).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.Scrim)
	// Absorb all pointer interactions across the dimmed scrim so clicks never
	// fall through to underlying widgets.
	event.Op(gtx.Ops, modalScrimTag)
	for {
		_, ok := gtx.Event(pointer.Filter{
			Target: modalScrimTag,
			Kinds:  pointer.Press | pointer.Release | pointer.Scroll | pointer.Move | pointer.Drag,
		})
		if !ok {
			break
		}
	}
	st.Pop()

	return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		w := min(gtx.Constraints.Max.X-gtx.Dp(unit.Dp(32)), gtx.Dp(maxWidth))
		gtx.Constraints.Min.X = w
		gtx.Constraints.Max.X = w
		gtx.Constraints.Min.Y = 0
		return SectionCard{}.Layout(gtx, th, content)
	})
}

// TextInput renders a Tactile Studio recessed text input box supporting
// single-line, multi-line, monospace, masked secrets, and read-only display.
type TextInput struct {
	Editor      widget.Editor
	Placeholder string
	Mono        bool
	Masked      bool
	ReadOnly    bool
	MinHeight   unit.Dp
}

// Layout renders the text input.
func (ti *TextInput) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	if ti.Masked {
		ti.Editor.Mask = '•'
	} else {
		ti.Editor.Mask = 0
	}
	ti.Editor.ReadOnly = ti.ReadOnly

	f := FontUI()
	sz := unit.Sp(13)
	if ti.Mono {
		f = FontMono()
		sz = unit.Sp(12.5)
	}

	m := op.Record(gtx.Ops)
	dims := layout.Inset{
		Top:    unit.Dp(8),
		Bottom: unit.Dp(8),
		Left:   unit.Dp(10),
		Right:  unit.Dp(10),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		if ti.Editor.Len() == 0 && ti.Placeholder != "" {
			th.Text(gtx, f, sz, th.Palette.Muted, ti.Placeholder)
		}
		tm := op.Record(gtx.Ops)
		fg := th.Palette.Ink
		if ti.ReadOnly {
			fg = th.Palette.Muted
		}
		paint.ColorOp{Color: fg}.Add(gtx.Ops)
		textCol := tm.Stop()
		sm := op.Record(gtx.Ops)
		paint.ColorOp{Color: th.Palette.AccentSoft}.Add(gtx.Ops)
		selCol := sm.Stop()
		return ti.Editor.Layout(gtx, th.Shaper, f, sz, textCol, selCol)
	})
	call := m.Stop()

	minH := gtx.Dp(ti.MinHeight)
	if minH <= 0 {
		minH = gtx.Dp(unit.Dp(34))
	}
	rect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, max(dims.Size.Y, minH))}
	rad := gtx.Dp(unit.Dp(6))
	bg := th.Palette.Field
	if ti.ReadOnly {
		bg = th.Palette.Well
	}
	FillRoundedRect(gtx.Ops, rect, rad, bg)
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.HairStrong)
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: rect.Max}
}
