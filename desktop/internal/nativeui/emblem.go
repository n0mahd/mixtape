package nativeui

import (
	"image"
	"image/color"
	"math"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
)

// DrawTopBrandTrim paints the canonical 3px five-brand-stripe cassette trim
// across the full width at the top of every window.
func DrawTopBrandTrim(gtx layout.Context) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := max(gtx.Dp(unit.Dp(3)), 3)
	if w <= 0 {
		return layout.Dimensions{Size: image.Pt(0, h)}
	}
	for i, c := range BrandStripes {
		x0 := (w * i) / len(BrandStripes)
		x1 := (w * (i + 1)) / len(BrandStripes)
		st := clip.Rect(image.Rect(x0, 0, x1, h)).Push(gtx.Ops)
		paint.Fill(gtx.Ops, c)
		st.Pop()
	}
	return layout.Dimensions{Size: image.Pt(w, h)}
}

// DrawCassetteMark draws the exact Mixtape cassette mark vector matching
// internal/webviews/static/mark.svg (viewBox 0 0 64 64) at size×size dp.
func DrawCassetteMark(gtx layout.Context, size unit.Dp) layout.Dimensions {
	px := gtx.Dp(size)
	if px <= 0 {
		return layout.Dimensions{}
	}
	scale := float32(px) / 64.0
	rectF := func(x, y, w, h float32) image.Rectangle {
		return image.Rect(
			int(math.Round(float64(x*scale))),
			int(math.Round(float64(y*scale))),
			int(math.Round(float64((x+w)*scale))),
			int(math.Round(float64((y+h)*scale))),
		)
	}

	cream := hexNRGBA(0xFFF4DC, 0xFF)
	tape := hexNRGBA(0x0A0A0C, 0xFF)

	// Outer cassette body: x=5 y=13 w=54 h=38 rx=5
	bodyRect := rectF(5, 13, 54, 38)
	bodyRad := max(int(math.Round(float64(5*scale))), 2)
	FillRoundedRect(gtx.Ops, bodyRect, bodyRad, cream)
	// Crisp subtle dark hairline so the cream body pops cleanly on light mode too.
	StrokeRoundedRect(gtx.Ops, bodyRect, bodyRad, 1, hexNRGBA(0x17171A, 0x45))

	// Five brand cassette stripes clipped to the body width.
	bodySpec := cachedRRectPath(bodyRect.Dx(), bodyRect.Dy(), bodyRad, bodyRad, bodyRad, bodyRad)
	bodyOff := op.Offset(bodyRect.Min).Push(gtx.Ops)
	bodyClip := clip.Outline{Path: bodySpec}.Op().Push(gtx.Ops)
	stripeYs := [5]float32{16.0, 19.3, 22.6, 25.9, 29.2}
	for i, sy := range stripeYs {
		sr := rectF(5, sy, 54, 2.6).Sub(bodyRect.Min)
		if sr.Dy() < 1 {
			sr.Max.Y = sr.Min.Y + 1
		}
		st := clip.Rect(sr).Push(gtx.Ops)
		paint.Fill(gtx.Ops, BrandStripes[i])
		st.Pop()
	}
	bodyClip.Pop()
	bodyOff.Pop()

	// Tape window pill: x=17 y=35 w=30 h=10 rx=5
	winRect := rectF(17, 35, 30, 10)
	winRad := max(winRect.Dy()/2, 2)
	FillRoundedRect(gtx.Ops, winRect, winRad, tape)

	// Two reel holes: cx=24.5, cy=40, r=3.2 and cx=39.5, cy=40, r=3.2
	for _, cx := range []float32{24.5, 39.5} {
		r := max(int(math.Round(float64(3.2*scale))), 1)
		pxX := int(math.Round(float64(cx * scale)))
		pxY := int(math.Round(float64(40 * scale)))
		hole := image.Rect(pxX-r, pxY-r, pxX+r, pxY+r)
		FillRoundedRect(gtx.Ops, hole, r, cream)
	}

	return layout.Dimensions{Size: image.Pt(px, px)}
}

// DrawStripeLamp draws a 12×4dp nav stripe lamp with optional active 7dp glow.
func DrawStripeLamp(gtx layout.Context, c color.NRGBA, active bool) layout.Dimensions {
	return DrawStripeLampState(gtx, c, active, false)
}

// DrawStripeLampState draws a 12×4dp nav stripe lamp with active glow or hover boost.
func DrawStripeLampState(gtx layout.Context, c color.NRGBA, active, hovered bool) layout.Dimensions {
	w := gtx.Dp(unit.Dp(12))
	h := gtx.Dp(unit.Dp(4))
	if active {
		// Soft layered 7dp glow halo matching CSS box-shadow: 0 0 7px var(--stripe-*).
		g3 := gtx.Dp(unit.Dp(5))
		g2 := gtx.Dp(unit.Dp(3))
		g1 := gtx.Dp(unit.Dp(2))
		FillRoundedRect(gtx.Ops, image.Rect(-g3, -g3, w+g3, h+g3), g3+2, withAlpha(c, 0x1A))
		FillRoundedRect(gtx.Ops, image.Rect(-g2, -g2, w+g2, h+g2), g2+2, withAlpha(c, 0x30))
		FillRoundedRect(gtx.Ops, image.Rect(-g1, -g1, w+g1, h+g1), g1+2, withAlpha(c, 0x52))
	} else if hovered {
		c = withAlpha(c, 0xEB) // 0.92 opacity
	} else {
		c = withAlpha(c, 0xB8) // 0.72 opacity
	}
	FillRoundedRect(gtx.Ops, image.Rect(0, 0, w, h), 2, c)
	return layout.Dimensions{Size: image.Pt(w, h)}
}

// DrawTileStripeBar draws the canonical 28×4dp top bar on Home count tiles.
func DrawTileStripeBar(gtx layout.Context, c color.NRGBA) layout.Dimensions {
	w := gtx.Dp(unit.Dp(28))
	h := gtx.Dp(unit.Dp(4))
	FillRoundedRect(gtx.Ops, image.Rect(0, 0, w, h), 2, c)
	return layout.Dimensions{Size: image.Pt(w, h)}
}

// DrawTitleStripeDash draws the canonical 16×6dp dash before a section masthead title.
func DrawTitleStripeDash(gtx layout.Context, c color.NRGBA) layout.Dimensions {
	w := gtx.Dp(unit.Dp(16))
	h := gtx.Dp(unit.Dp(6))
	FillRoundedRect(gtx.Ops, image.Rect(0, 0, w, h), 2, c)
	return layout.Dimensions{Size: image.Pt(w, h)}
}

// IconKind identifies crisp monochrome vector icons used in the rail and controls.
type IconKind uint8

const (
	IconNone IconKind = iota
	IconBoard
	IconMachines
	IconAgents
	IconArtifacts
	IconThisMachine
	IconSettings
	IconSignOut
	IconLock
	IconUnlock
	IconSearch
	IconChevronRight
	IconChevronDown
	IconExternal
	IconInfo
	IconUpdate
	IconMonitor
	IconSun
	IconMoon
	IconMenu
	IconClose
	IconCopy
	IconCheck
)

// DrawIcon draws a crisp monochrome vector icon inside a square of size dp.
func DrawIcon(gtx layout.Context, kind IconKind, size unit.Dp, c color.NRGBA) layout.Dimensions {
	px := gtx.Dp(size)
	if px <= 0 || kind == IconNone {
		return layout.Dimensions{Size: image.Pt(px, px)}
	}
	s := float32(px)
	strokeW := max(s*0.11, 1.35)

	strokeCached := func(build func(*op.Ops) clip.PathSpec) {
		spec := cachedIconPath(kind, px, build)
		st := clip.Stroke{Path: spec, Width: strokeW}.Op().Push(gtx.Ops)
		paint.Fill(gtx.Ops, c)
		st.Pop()
	}

	switch kind {
	case IconBoard:
		// Three-column kanban board frame.
		outer := image.Rect(int(s*0.12), int(s*0.16), int(s*0.88), int(s*0.84))
		StrokeRoundedRect(gtx.Ops, outer, 2, strokeW, c)
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.38, s*0.18))
			p.LineTo(f32.Pt(s*0.38, s*0.82))
			p.MoveTo(f32.Pt(s*0.64, s*0.18))
			p.LineTo(f32.Pt(s*0.64, s*0.62))
			return p.End()
		})

	case IconSignOut:
		// Door frame + exit arrow pointing right.
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.52, s*0.18))
			p.LineTo(f32.Pt(s*0.20, s*0.18))
			p.LineTo(f32.Pt(s*0.20, s*0.82))
			p.LineTo(f32.Pt(s*0.52, s*0.82))
			p.MoveTo(f32.Pt(s*0.44, s*0.50))
			p.LineTo(f32.Pt(s*0.84, s*0.50))
			p.MoveTo(f32.Pt(s*0.66, s*0.32))
			p.LineTo(f32.Pt(s*0.84, s*0.50))
			p.LineTo(f32.Pt(s*0.66, s*0.68))
			return p.End()
		})

	case IconMachines, IconThisMachine, IconMonitor:
		// Monitor + stand base.
		mon := image.Rect(int(s*0.12), int(s*0.16), int(s*0.88), int(s*0.68))
		StrokeRoundedRect(gtx.Ops, mon, 2, strokeW, c)
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.50, s*0.68))
			p.LineTo(f32.Pt(s*0.50, s*0.84))
			p.MoveTo(f32.Pt(s*0.30, s*0.84))
			p.LineTo(f32.Pt(s*0.70, s*0.84))
			return p.End()
		})

	case IconAgents:
		// Two-node agent badge (head + shoulders).
		head := image.Rect(int(s*0.32), int(s*0.14), int(s*0.68), int(s*0.50))
		StrokeRoundedRect(gtx.Ops, head, head.Dx()/2, strokeW, c)
		body := image.Rect(int(s*0.18), int(s*0.56), int(s*0.82), int(s*0.86))
		StrokeRoundedRect(gtx.Ops, body, int(s*0.14), strokeW, c)

	case IconArtifacts:
		// Stacked document / card frame.
		box := image.Rect(int(s*0.16), int(s*0.14), int(s*0.84), int(s*0.86))
		StrokeRoundedRect(gtx.Ops, box, 2, strokeW, c)
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.30, s*0.38))
			p.LineTo(f32.Pt(s*0.70, s*0.38))
			p.MoveTo(f32.Pt(s*0.30, s*0.58))
			p.LineTo(f32.Pt(s*0.60, s*0.58))
			return p.End()
		})

	case IconSettings:
		// Studio sliders (two horizontal tracks with knobs).
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.14, s*0.32))
			p.LineTo(f32.Pt(s*0.86, s*0.32))
			p.MoveTo(f32.Pt(s*0.14, s*0.68))
			p.LineTo(f32.Pt(s*0.86, s*0.68))
			return p.End()
		})
		k1 := image.Rect(int(s*0.54), int(s*0.20), int(s*0.74), int(s*0.44))
		k2 := image.Rect(int(s*0.26), int(s*0.56), int(s*0.46), int(s*0.80))
		FillRoundedRect(gtx.Ops, k1, k1.Dx()/2, c)
		FillRoundedRect(gtx.Ops, k2, k2.Dx()/2, c)

	case IconLock, IconUnlock:
		body := image.Rect(int(s*0.20), int(s*0.46), int(s*0.80), int(s*0.86))
		StrokeRoundedRect(gtx.Ops, body, 2, strokeW, c)
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.34, s*0.46))
			p.LineTo(f32.Pt(s*0.34, s*0.28))
			p.LineTo(f32.Pt(s*0.66, s*0.28))
			if kind == IconLock {
				p.LineTo(f32.Pt(s*0.66, s*0.46))
			}
			return p.End()
		})

	case IconSearch:
		lens := image.Rect(int(s*0.16), int(s*0.16), int(s*0.68), int(s*0.68))
		StrokeRoundedRect(gtx.Ops, lens, lens.Dx()/2, strokeW, c)
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.62, s*0.62))
			p.LineTo(f32.Pt(s*0.86, s*0.86))
			return p.End()
		})

	case IconChevronRight:
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.36, s*0.22))
			p.LineTo(f32.Pt(s*0.66, s*0.50))
			p.LineTo(f32.Pt(s*0.36, s*0.78))
			return p.End()
		})

	case IconChevronDown:
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.22, s*0.36))
			p.LineTo(f32.Pt(s*0.50, s*0.66))
			p.LineTo(f32.Pt(s*0.78, s*0.36))
			return p.End()
		})

	case IconExternal:
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.46, s*0.22))
			p.LineTo(f32.Pt(s*0.80, s*0.22))
			p.LineTo(f32.Pt(s*0.80, s*0.56))
			p.MoveTo(f32.Pt(s*0.80, s*0.22))
			p.LineTo(f32.Pt(s*0.38, s*0.64))
			p.MoveTo(f32.Pt(s*0.58, s*0.80))
			p.LineTo(f32.Pt(s*0.20, s*0.80))
			p.LineTo(f32.Pt(s*0.20, s*0.42))
			return p.End()
		})

	case IconInfo:
		ring := image.Rect(int(s*0.12), int(s*0.12), int(s*0.88), int(s*0.88))
		StrokeRoundedRect(gtx.Ops, ring, ring.Dx()/2, strokeW, c)
		dot := image.Rect(int(s*0.45), int(s*0.28), int(s*0.55), int(s*0.38))
		FillRoundedRect(gtx.Ops, dot, 2, c)
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.50, s*0.46))
			p.LineTo(f32.Pt(s*0.50, s*0.72))
			return p.End()
		})

	case IconUpdate:
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.50, s*0.78))
			p.LineTo(f32.Pt(s*0.50, s*0.22))
			p.MoveTo(f32.Pt(s*0.28, s*0.44))
			p.LineTo(f32.Pt(s*0.50, s*0.22))
			p.LineTo(f32.Pt(s*0.72, s*0.44))
			return p.End()
		})

	case IconSun:
		// Center circle + 8 radial rays matching base.html theme switch.
		core := image.Rect(int(s*0.33), int(s*0.33), int(s*0.67), int(s*0.67))
		StrokeRoundedRect(gtx.Ops, core, core.Dx()/2, strokeW, c)
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.50, s*0.09))
			p.LineTo(f32.Pt(s*0.50, s*0.20))
			p.MoveTo(f32.Pt(s*0.50, s*0.80))
			p.LineTo(f32.Pt(s*0.50, s*0.91))
			p.MoveTo(f32.Pt(s*0.09, s*0.50))
			p.LineTo(f32.Pt(s*0.20, s*0.50))
			p.MoveTo(f32.Pt(s*0.80, s*0.50))
			p.LineTo(f32.Pt(s*0.91, s*0.50))
			p.MoveTo(f32.Pt(s*0.21, s*0.21))
			p.LineTo(f32.Pt(s*0.29, s*0.29))
			p.MoveTo(f32.Pt(s*0.71, s*0.71))
			p.LineTo(f32.Pt(s*0.79, s*0.79))
			p.MoveTo(f32.Pt(s*0.21, s*0.79))
			p.LineTo(f32.Pt(s*0.29, s*0.71))
			p.MoveTo(f32.Pt(s*0.71, s*0.29))
			p.LineTo(f32.Pt(s*0.79, s*0.21))
			return p.End()
		})

	case IconMoon:
		// Crisp crescent moon matching base.html theme switch.
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			// Outer arc from top (12 o'clock) counter-clockwise to right (3 o'clock),
			// then inner concave arc back to top.
			cx, cy, r := s*0.50, s*0.50, s*0.36
			const steps = 16
			startA := -math.Pi / 2
			endA := 0.0
			for i := 0; i <= steps; i++ {
				a := startA - (math.Pi*1.5)*float64(i)/float64(steps)
				pt := f32.Pt(cx+r*float32(math.Cos(a)), cy+r*float32(math.Sin(a)))
				if i == 0 {
					p.MoveTo(pt)
				} else {
					p.LineTo(pt)
				}
			}
			_ = endA
			// Inner concave curve back from 3 o'clock to 12 o'clock.
			icx, icy, ir := s*0.64, s*0.36, s*0.24
			for i := 0; i <= 10; i++ {
				a := math.Pi*0.42 + (math.Pi*0.66)*float64(i)/10.0
				pt := f32.Pt(icx+ir*float32(math.Cos(a)), icy+ir*float32(math.Sin(a)))
				p.LineTo(pt)
			}
			p.Close()
			return p.End()
		})

	case IconMenu:
		// Three crisp horizontal bars (hamburger toggle).
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.16, s*0.26))
			p.LineTo(f32.Pt(s*0.84, s*0.26))
			p.MoveTo(f32.Pt(s*0.16, s*0.50))
			p.LineTo(f32.Pt(s*0.84, s*0.50))
			p.MoveTo(f32.Pt(s*0.16, s*0.74))
			p.LineTo(f32.Pt(s*0.84, s*0.74))
			return p.End()
		})

	case IconClose:
		// Crisp X close mark.
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.24, s*0.24))
			p.LineTo(f32.Pt(s*0.76, s*0.76))
			p.MoveTo(f32.Pt(s*0.76, s*0.24))
			p.LineTo(f32.Pt(s*0.24, s*0.76))
			return p.End()
		})

	case IconCopy:
		// Two overlapping rounded rectangles.
		front := image.Rect(int(s*0.36), int(s*0.36), int(s*0.86), int(s*0.86))
		StrokeRoundedRect(gtx.Ops, front, 2, strokeW, c)
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.64, s*0.36))
			p.LineTo(f32.Pt(s*0.64, s*0.16))
			p.LineTo(f32.Pt(s*0.16, s*0.16))
			p.LineTo(f32.Pt(s*0.16, s*0.64))
			p.LineTo(f32.Pt(s*0.36, s*0.64))
			return p.End()
		})

	case IconCheck:
		strokeCached(func(ops *op.Ops) clip.PathSpec {
			var p clip.Path
			p.Begin(ops)
			p.MoveTo(f32.Pt(s*0.20, s*0.52))
			p.LineTo(f32.Pt(s*0.42, s*0.74))
			p.LineTo(f32.Pt(s*0.80, s*0.28))
			return p.End()
		})
	}

	return layout.Dimensions{Size: image.Pt(px, px)}
}
