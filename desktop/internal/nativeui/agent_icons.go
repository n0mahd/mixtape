package nativeui

import (
	"image"
	"image/color"
	"math"
	"strings"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
)

// DrawAgentIcon draws a crisp geometric vector mark for "all-agents" and every
// supported agent harness inside a square of size dp.
func DrawAgentIcon(gtx layout.Context, slug string, size unit.Dp, c color.NRGBA) layout.Dimensions {
	px := gtx.Dp(size)
	if px <= 0 {
		return layout.Dimensions{}
	}
	s := float32(px)
	strokeW := max(s*0.115, 1.25)

	fillPoly := func(pts ...f32.Point) {
		if len(pts) < 3 {
			return
		}
		var p clip.Path
		p.Begin(gtx.Ops)
		p.MoveTo(pts[0])
		for _, pt := range pts[1:] {
			p.LineTo(pt)
		}
		p.Close()
		st := clip.Outline{Path: p.End()}.Op().Push(gtx.Ops)
		paint.Fill(gtx.Ops, c)
		st.Pop()
	}

	strokeSegs := func(w float32, segs ...[2]f32.Point) {
		var p clip.Path
		p.Begin(gtx.Ops)
		for _, seg := range segs {
			p.MoveTo(seg[0])
			p.LineTo(seg[1])
		}
		st := clip.Stroke{Path: p.End(), Width: w}.Op().Push(gtx.Ops)
		paint.Fill(gtx.Ops, c)
		st.Pop()
	}

	strokePoly := func(w float32, closed bool, pts ...f32.Point) {
		if len(pts) < 2 {
			return
		}
		var p clip.Path
		p.Begin(gtx.Ops)
		p.MoveTo(pts[0])
		for _, pt := range pts[1:] {
			p.LineTo(pt)
		}
		if closed {
			p.Close()
		}
		st := clip.Stroke{Path: p.End(), Width: w}.Op().Push(gtx.Ops)
		paint.Fill(gtx.Ops, c)
		st.Pop()
	}

	pt := func(x, y float32) f32.Point { return f32.Pt(s*x, s*y) }

	switch strings.ToLower(strings.TrimSpace(slug)) {
	case "all-agents", "all":
		// 4-point sparkle star + small accent star (matches web IconAllAgents).
		fillPoly(
			pt(0.46, 0.08),
			pt(0.56, 0.38),
			pt(0.86, 0.48),
			pt(0.56, 0.58),
			pt(0.46, 0.88),
			pt(0.36, 0.58),
			pt(0.06, 0.48),
			pt(0.36, 0.38),
		)
		// Small upper-right accent plus.
		strokeSegs(max(s*0.09, 1.0),
			[2]f32.Point{pt(0.82, 0.10), pt(0.82, 0.28)},
			[2]f32.Point{pt(0.73, 0.19), pt(0.91, 0.19)},
		)

	case "claude", "claude-code":
		// 8-ray starburst mark.
		cx, cy := s*0.50, s*0.50
		rOuter := s * 0.42
		rInner := s * 0.14
		var segs [8][2]f32.Point
		for i := range 8 {
			ang := float64(i) * math.Pi / 4.0
			cosA := float32(math.Cos(ang))
			sinA := float32(math.Sin(ang))
			segs[i] = [2]f32.Point{
				f32.Pt(cx+cosA*rInner, cy+sinA*rInner),
				f32.Pt(cx+cosA*rOuter, cy+sinA*rOuter),
			}
		}
		strokeSegs(max(s*0.11, 1.2), segs[:]...)
		dotR := max(int(math.Round(float64(s*0.13))), 1)
		icx, icy := int(math.Round(float64(cx))), int(math.Round(float64(cy)))
		FillRoundedRect(gtx.Ops, image.Rect(icx-dotR, icy-dotR, icx+dotR, icy+dotR), dotR, c)

	case "codex":
		// Hexagonal knot emblem.
		cx, cy := s*0.50, s*0.50
		rOut := s * 0.42
		rIn := s * 0.19
		var outerPts [6]f32.Point
		var innerPts [6]f32.Point
		for i := range 6 {
			a := float64(i)*math.Pi/3.0 - math.Pi/6.0
			outerPts[i] = f32.Pt(cx+float32(math.Cos(a))*rOut, cy+float32(math.Sin(a))*rOut)
			innerPts[i] = f32.Pt(cx+float32(math.Cos(a))*rIn, cy+float32(math.Sin(a))*rIn)
		}
		strokePoly(strokeW, true, outerPts[:]...)
		strokePoly(max(s*0.09, 1.0), true, innerPts[:]...)
		strokeSegs(max(s*0.09, 1.0),
			[2]f32.Point{outerPts[0], innerPts[1]},
			[2]f32.Point{outerPts[2], innerPts[3]},
			[2]f32.Point{outerPts[4], innerPts[5]},
		)

	case "opencode", "open-code":
		// Framed rectangular block with lower half-fill (matches iconOpenCode).
		outer := image.Rect(int(s*0.16), int(s*0.08), int(s*0.84), int(s*0.92))
		StrokeRoundedRect(gtx.Ops, outer, 1, max(s*0.14, 1.5), c)
		lower := image.Rect(int(s*0.30), int(s*0.52), int(s*0.70), int(s*0.78))
		FillRoundedRect(gtx.Ops, lower, 1, withAlpha(c, uint8(min(int(c.A)*55/100, 255))))

	case "pi":
		// Stepped geometric block mark (matches iconPi).
		top := image.Rect(int(s*0.10), int(s*0.10), int(s*0.72), int(s*0.34))
		left := image.Rect(int(s*0.10), int(s*0.10), int(s*0.34), int(s*0.90))
		mid := image.Rect(int(s*0.34), int(s*0.52), int(s*0.54), int(s*0.72))
		right := image.Rect(int(s*0.72), int(s*0.48), int(s*0.92), int(s*0.90))
		FillRoundedRect(gtx.Ops, top, 1, c)
		FillRoundedRect(gtx.Ops, left, 1, c)
		FillRoundedRect(gtx.Ops, mid, 1, c)
		FillRoundedRect(gtx.Ops, right, 1, c)

	case "antigravity":
		// Upward arched peak chevron (matches iconAntigravity).
		fillPoly(
			pt(0.50, 0.10),
			pt(0.90, 0.88),
			pt(0.72, 0.88),
			pt(0.50, 0.48),
			pt(0.28, 0.88),
			pt(0.10, 0.88),
		)

	case "amp":
		// Stacked diagonal chevrons (matches iconAmp).
		strokePoly(max(s*0.12, 1.3), false, pt(0.12, 0.56), pt(0.50, 0.66), pt(0.60, 0.92))
		strokePoly(max(s*0.12, 1.3), false, pt(0.24, 0.34), pt(0.64, 0.44), pt(0.74, 0.76))
		strokePoly(max(s*0.12, 1.3), false, pt(0.38, 0.14), pt(0.78, 0.24), pt(0.88, 0.58))

	case "muse":
		// Flowing M wave mark.
		strokePoly(max(s*0.125, 1.35), false,
			pt(0.10, 0.82),
			pt(0.26, 0.24),
			pt(0.44, 0.78),
			pt(0.62, 0.24),
			pt(0.78, 0.78),
			pt(0.92, 0.44),
		)

	case "grok":
		// Slashed circle ring (matches iconGrok).
		ring := image.Rect(int(s*0.16), int(s*0.16), int(s*0.84), int(s*0.84))
		StrokeRoundedRect(gtx.Ops, ring, ring.Dx()/2, strokeW, c)
		strokeSegs(max(s*0.125, 1.35), [2]f32.Point{pt(0.12, 0.88), pt(0.88, 0.12)})

	case "cursor":
		// Isometric hexagon cube with directional facet (matches iconCursor).
		strokePoly(strokeW, true,
			pt(0.50, 0.08),
			pt(0.86, 0.29),
			pt(0.86, 0.71),
			pt(0.50, 0.92),
			pt(0.14, 0.71),
			pt(0.14, 0.29),
		)
		fillPoly(
			pt(0.16, 0.31),
			pt(0.84, 0.31),
			pt(0.50, 0.88),
			pt(0.50, 0.50),
		)

	case "copilot":
		// Visor goggles with two eye pips (matches iconCopilot).
		visor := image.Rect(int(s*0.10), int(s*0.26), int(s*0.90), int(s*0.80))
		StrokeRoundedRect(gtx.Ops, visor, max(int(s*0.20), 2), strokeW, c)
		eyeL := image.Rect(int(s*0.30), int(s*0.44), int(s*0.42), int(s*0.64))
		eyeR := image.Rect(int(s*0.58), int(s*0.44), int(s*0.70), int(s*0.64))
		FillRoundedRect(gtx.Ops, eyeL, 1, c)
		FillRoundedRect(gtx.Ops, eyeR, 1, c)

	case "kiro":
		// Rounded ghost silhouette with two eye pips (matches iconKiro).
		head := image.Rect(int(s*0.20), int(s*0.12), int(s*0.80), int(s*0.84))
		StrokeRoundedRect(gtx.Ops, head, max(int(s*0.28), 3), strokeW, c)
		eyeL := image.Rect(int(s*0.36), int(s*0.34), int(s*0.46), int(s*0.50))
		eyeR := image.Rect(int(s*0.56), int(s*0.34), int(s*0.66), int(s*0.50))
		FillRoundedRect(gtx.Ops, eyeL, 1, c)
		FillRoundedRect(gtx.Ops, eyeR, 1, c)

	case "claude-desktop":
		// Monitor frame + center spark.
		mon := image.Rect(int(s*0.10), int(s*0.14), int(s*0.90), int(s*0.68))
		StrokeRoundedRect(gtx.Ops, mon, 2, strokeW, c)
		strokeSegs(strokeW,
			[2]f32.Point{pt(0.50, 0.68), pt(0.50, 0.86)},
			[2]f32.Point{pt(0.30, 0.86), pt(0.70, 0.86)},
			[2]f32.Point{pt(0.50, 0.28), pt(0.50, 0.54)},
			[2]f32.Point{pt(0.37, 0.41), pt(0.63, 0.41)},
		)

	case "t3":
		// Geometric T3 mark.
		strokeSegs(max(s*0.125, 1.3),
			[2]f32.Point{pt(0.10, 0.24), pt(0.50, 0.24)},
			[2]f32.Point{pt(0.30, 0.24), pt(0.30, 0.80)},
		)
		strokePoly(max(s*0.115, 1.25), false,
			pt(0.56, 0.24), pt(0.88, 0.24), pt(0.66, 0.50), pt(0.88, 0.52), pt(0.88, 0.78), pt(0.56, 0.78),
		)

	default:
		// Crisp geometric diamond fallback.
		fillPoly(pt(0.50, 0.14), pt(0.86, 0.50), pt(0.50, 0.86), pt(0.14, 0.50))
	}

	return layout.Dimensions{Size: image.Pt(px, px)}
}
