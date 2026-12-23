// Copyright (c) 2026 Jérémy Perret — 64-point polar silhouettes, Catmull-Rom
// closed paths, 16 gaze expressions, and 3D spherical eye projection adapted
// from @norbert_bodziony/bloub (MIT License).

package webviews

import (
	"fmt"
	"math"
	"strings"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
)

const (
	bloubPointCount = 64
	bloubScale      = 122.0
)

type bloubPt struct {
	x, y float64
}

type bloubCircle struct {
	cx, cy, r float64
}

type bloubEyeSpec struct {
	w    float64
	h    float64
	tilt float64
	open float64
}

type bloubExprSpec struct {
	yaw   float64
	pitch float64
	roll  float64
	split float64
	eyes  [2]bloubEyeSpec
}

var bloubExpressionTable = map[string]bloubExprSpec{
	"neutre": {
		yaw: 28.49, pitch: 28.62, roll: -13, split: 15.46,
		eyes: [2]bloubEyeSpec{
			{w: 0.186, h: 0.412, tilt: 0, open: 1},
			{w: 0.186, h: 0.412, tilt: 0, open: 1},
		},
	},
	"attentif": {
		yaw: 4, pitch: 5, roll: -4, split: 16,
		eyes: [2]bloubEyeSpec{
			{w: 0.21, h: 0.44, tilt: 0, open: 1},
			{w: 0.21, h: 0.44, tilt: 0, open: 1},
		},
	},
	"surpris": {
		yaw: 3, pitch: -3, roll: 0, split: 19,
		eyes: [2]bloubEyeSpec{
			{w: 0.45, h: 0.47, tilt: 0, open: 1},
			{w: 0.45, h: 0.47, tilt: 0, open: 1},
		},
	},
	"excite": {
		yaw: 6, pitch: -14, roll: 0, split: 19.5,
		eyes: [2]bloubEyeSpec{
			{w: 0.4, h: 0.56, tilt: -10, open: 1},
			{w: 0.4, h: 0.56, tilt: 10, open: 1},
		},
	},
	"heureux": {
		yaw: 5, pitch: 9, roll: 0, split: 17,
		eyes: [2]bloubEyeSpec{
			{w: 0.27, h: 0.17, tilt: 14, open: 1},
			{w: 0.27, h: 0.17, tilt: -14, open: 1},
		},
	},
	"hilare": {
		yaw: 4, pitch: 14, roll: 0, split: 18,
		eyes: [2]bloubEyeSpec{
			{w: 0.34, h: 0.13, tilt: 20, open: 1},
			{w: 0.34, h: 0.13, tilt: -20, open: 1},
		},
	},
	"colere": {
		yaw: 3, pitch: 7, roll: 0, split: 17,
		eyes: [2]bloubEyeSpec{
			{w: 0.34, h: 0.15, tilt: 30, open: 1},
			{w: 0.34, h: 0.15, tilt: -30, open: 1},
		},
	},
	"triste": {
		yaw: 3, pitch: -13, roll: 0, split: 16,
		eyes: [2]bloubEyeSpec{
			{w: 0.22, h: 0.4, tilt: -28, open: 1},
			{w: 0.22, h: 0.4, tilt: 28, open: 1},
		},
	},
	"effraye": {
		yaw: 2, pitch: -20, roll: 0, split: 20.5,
		eyes: [2]bloubEyeSpec{
			{w: 0.4, h: 0.6, tilt: 0, open: 1},
			{w: 0.4, h: 0.6, tilt: 0, open: 1},
		},
	},
	"mefiant": {
		yaw: 12, pitch: 6, roll: -6, split: 16,
		eyes: [2]bloubEyeSpec{
			{w: 0.21, h: 0.4, tilt: 0, open: 1},
			{w: 0.22, h: 0.15, tilt: 0, open: 1},
		},
	},
	"confus": {
		yaw: -14, pitch: 3, roll: 8, split: 16.5,
		eyes: [2]bloubEyeSpec{
			{w: 0.2, h: 0.44, tilt: -18, open: 1},
			{w: 0.28, h: 0.17, tilt: 14, open: 1},
		},
	},
	"curieux": {
		yaw: 16, pitch: -9, roll: -15, split: 16.5,
		eyes: [2]bloubEyeSpec{
			{w: 0.24, h: 0.46, tilt: -8, open: 1},
			{w: 0.2, h: 0.38, tilt: -8, open: 1},
		},
	},
	"fier": {
		yaw: 5, pitch: 17, roll: 0, split: 17,
		eyes: [2]bloubEyeSpec{
			{w: 0.3, h: 0.15, tilt: 18, open: 1},
			{w: 0.3, h: 0.15, tilt: -18, open: 1},
		},
	},
	"timide": {
		yaw: -19, pitch: -14, roll: -7, split: 14,
		eyes: [2]bloubEyeSpec{
			{w: 0.17, h: 0.3, tilt: 0, open: 1},
			{w: 0.17, h: 0.3, tilt: 0, open: 1},
		},
	},
	"blase": {
		yaw: -22, pitch: 2, roll: 0, split: 16,
		eyes: [2]bloubEyeSpec{
			{w: 0.3, h: 0.12, tilt: 0, open: 1},
			{w: 0.3, h: 0.12, tilt: 0, open: 1},
		},
	},
	"somnolent": {
		yaw: 6, pitch: -9, roll: -3, split: 16,
		eyes: [2]bloubEyeSpec{
			{w: 0.2, h: 0.42, tilt: 0, open: 0.42},
			{w: 0.2, h: 0.42, tilt: 0, open: 0.42},
		},
	},
}

func bloubRayAngle(i int) float64 {
	return 2 * math.Pi * float64(i) / float64(bloubPointCount)
}

func bloubNormalizeRadii(radii [bloubPointCount]float64, target float64) [bloubPointCount]float64 {
	maxR := 0.0
	for _, r := range radii {
		if r > maxR {
			maxR = r
		}
	}
	if maxR <= 1e-9 {
		return radii
	}
	scale := target / maxR
	var out [bloubPointCount]float64
	for i, r := range radii {
		out[i] = r * scale
	}
	return out
}

func bloubMaxRadii(sets ...[bloubPointCount]float64) [bloubPointCount]float64 {
	var out [bloubPointCount]float64
	for _, s := range sets {
		for i, r := range s {
			if r > out[i] {
				out[i] = r
			}
		}
	}
	return out
}

func bloubRayCircle(dx, dy float64, c bloubCircle) float64 {
	b := c.cx*dx + c.cy*dy
	disc := b*b - (c.cx*c.cx + c.cy*c.cy - c.r*c.r)
	if disc < 0 {
		return 0
	}
	t := b + math.Sqrt(disc)
	if t < 0 {
		return 0
	}
	return t
}

func bloubUnionCircles(circles []bloubCircle) [bloubPointCount]float64 {
	var out [bloubPointCount]float64
	for i := range bloubPointCount {
		a := bloubRayAngle(i)
		dx, dy := math.Cos(a), math.Sin(a)
		best := 0.0
		for _, c := range circles {
			if t := bloubRayCircle(dx, dy, c); t > best {
				best = t
			}
		}
		out[i] = best
	}
	return out
}

func bloubRayRect(x0, y0, x1, y1 float64) [bloubPointCount]float64 {
	var out [bloubPointCount]float64
	for i := range bloubPointCount {
		a := bloubRayAngle(i)
		dx, dy := math.Cos(a), math.Sin(a)

		tx0, tx1 := math.Inf(-1), math.Inf(1)
		if math.Abs(dx) > 1e-12 {
			t0, t1 := x0/dx, x1/dx
			if t0 > t1 {
				t0, t1 = t1, t0
			}
			tx0, tx1 = t0, t1
		} else if 0 < x0 || 0 > x1 {
			continue
		}

		ty0, ty1 := math.Inf(-1), math.Inf(1)
		if math.Abs(dy) > 1e-12 {
			t0, t1 := y0/dy, y1/dy
			if t0 > t1 {
				t0, t1 = t1, t0
			}
			ty0, ty1 = t0, t1
		} else if 0 < y0 || 0 > y1 {
			continue
		}

		tEnter := math.Max(tx0, ty0)
		tExit := math.Min(tx1, ty1)
		if tExit >= math.Max(tEnter, 0) && tExit > 0 {
			out[i] = tExit
		}
	}
	return out
}

func bloubRayPoly(pts []bloubPt) [bloubPointCount]float64 {
	var out [bloubPointCount]float64
	n := len(pts)
	if n < 3 {
		return out
	}
	for i := range bloubPointCount {
		a := bloubRayAngle(i)
		dx, dy := math.Cos(a), math.Sin(a)
		best := 0.0
		for j := range n {
			p := pts[j]
			q := pts[(j+1)%n]
			ex, ey := q.x-p.x, q.y-p.y
			denom := dx*ey - dy*ex
			if math.Abs(denom) <= 1e-12 {
				continue
			}
			t := (p.x*ey - p.y*ex) / denom
			u := (p.x*dy - p.y*dx) / denom
			if t > 0 && u >= -1e-9 && u <= 1+1e-9 && t > best {
				best = t
			}
		}
		out[i] = best
	}
	return out
}

func bloubHullTwoCircles(x1, y1, r1, x2, y2, r2 float64) [bloubPointCount]float64 {
	c1 := bloubCircle{cx: x1, cy: y1, r: r1}
	c2 := bloubCircle{cx: x2, cy: y2, r: r2}
	base := bloubUnionCircles([]bloubCircle{c1, c2})

	vx, vy := x2-x1, y2-y1
	d := math.Hypot(vx, vy)
	if d <= math.Abs(r1-r2)+1e-9 {
		return base
	}
	baseAngle := math.Atan2(vy, vx)
	cosAlpha := (r1 - r2) / d
	if cosAlpha > 1 {
		cosAlpha = 1
	} else if cosAlpha < -1 {
		cosAlpha = -1
	}
	alpha := math.Acos(cosAlpha)
	n1 := baseAngle + alpha
	n2 := baseAngle - alpha
	quad := []bloubPt{
		{x: x1 + r1*math.Cos(n1), y: y1 + r1*math.Sin(n1)},
		{x: x2 + r2*math.Cos(n1), y: y2 + r2*math.Sin(n1)},
		{x: x2 + r2*math.Cos(n2), y: y2 + r2*math.Sin(n2)},
		{x: x1 + r1*math.Cos(n2), y: y1 + r1*math.Sin(n2)},
	}
	return bloubMaxRadii(base, bloubRayPoly(quad))
}

func bloubRoundedPoly(sides int, radius, cornerR, startDeg float64) [bloubPointCount]float64 {
	innerR := radius - cornerR
	if innerR < 0 {
		innerR = 0
	}
	verts := make([]bloubPt, sides)
	circles := make([]bloubCircle, sides)
	startRad := startDeg * math.Pi / 180.0
	for i := range sides {
		ang := startRad + 2*math.Pi*float64(i)/float64(sides)
		vx, vy := innerR*math.Cos(ang), innerR*math.Sin(ang)
		verts[i] = bloubPt{x: vx, y: vy}
		circles[i] = bloubCircle{cx: vx, cy: vy, r: cornerR}
	}
	out := bloubMaxRadii(bloubUnionCircles(circles), bloubRayPoly(verts))
	for i := range sides {
		p := verts[i]
		q := verts[(i+1)%sides]
		mx, my := (p.x+q.x)*0.5, (p.y+q.y)*0.5
		mlen := math.Hypot(mx, my)
		if mlen <= 1e-9 {
			continue
		}
		nx, ny := mx/mlen, my/mlen
		quad := []bloubPt{
			p,
			q,
			{x: q.x + cornerR*nx, y: q.y + cornerR*ny},
			{x: p.x + cornerR*nx, y: p.y + cornerR*ny},
		}
		out = bloubMaxRadii(out, bloubRayPoly(quad))
	}
	return out
}

func bloubCircleRow(count int, halfSpread, y, r float64) []bloubCircle {
	out := make([]bloubCircle, count)
	for i := range count {
		u := 0.0
		if count > 1 {
			u = 2*float64(i)/float64(count-1) - 1
		}
		out[i] = bloubCircle{cx: halfSpread * u, cy: y, r: r}
	}
	return out
}

func bloubCircleArcRow(count int, halfSpread, y, r, sag float64) []bloubCircle {
	out := make([]bloubCircle, count)
	for i := range count {
		u := 0.0
		if count > 1 {
			u = 2*float64(i)/float64(count-1) - 1
		}
		out[i] = bloubCircle{cx: halfSpread * u, cy: y + sag*(1-u*u), r: r}
	}
	return out
}

func bloubUpperSemiCircle(r, sy, dy float64) []bloubPt {
	const steps = 32
	pts := make([]bloubPt, 0, steps+1)
	for i := range steps + 1 {
		t := math.Pi + math.Pi*float64(i)/float64(steps)
		pts = append(pts, bloubPt{
			x: r * math.Cos(t),
			y: r*sy*math.Sin(t) + dy,
		})
	}
	return pts
}

func bloubSilhouetteRadii(shape string) [bloubPointCount]float64 {
	var radii [bloubPointCount]float64
	switch shape {
	case "cercle":
		for i := range bloubPointCount {
			radii[i] = 1
		}
		return radii
	case "galet":
		for i := range bloubPointCount {
			a := bloubRayAngle(i)
			radii[i] = 1 + 0.075*math.Cos(2*a+0.5) + 0.035*math.Cos(3*a+2.1)
		}
		return bloubNormalizeRadii(radii, 1.02)
	case "squircle":
		for i := range bloubPointCount {
			a := bloubRayAngle(i)
			c := math.Abs(math.Cos(a))
			s := math.Abs(math.Sin(a))
			radii[i] = math.Pow(math.Pow(c, 4.2)+math.Pow(s, 4.2), -1.0/4.2)
		}
		return bloubNormalizeRadii(radii, 1.15)
	case "capsule":
		return bloubHullTwoCircles(-0.42, 0, 0.62, 0.42, 0, 0.62)
	case "triangle":
		return bloubRoundedPoly(3, 1.12, 0.34, -90)
	case "hexagone":
		return bloubRoundedPoly(6, 1.04, 0.26, 0)
	case "nuage":
		return bloubNormalizeRadii(bloubUnionCircles([]bloubCircle{
			{cx: -0.44, cy: 0.2, r: 0.54},
			{cx: 0.46, cy: 0.2, r: 0.5},
			{cx: 0.02, cy: 0.3, r: 0.6},
			{cx: -0.24, cy: -0.3, r: 0.48},
			{cx: 0.3, cy: -0.24, r: 0.44},
		}), 1.02)
	case "goutte":
		return bloubNormalizeRadii(bloubHullTwoCircles(0, 0.28, 0.66, 0, -0.96, 0.05), 1.04)
	case "carre":
		return bloubRoundedPoly(4, 1.2, 0.24, 45)
	case "losange":
		return bloubRoundedPoly(4, 1.14, 0.3, -90)
	case "pentagone":
		return bloubRoundedPoly(5, 1.08, 0.28, -90)
	case "fantome":
		return bloubNormalizeRadii(bloubMaxRadii(
			bloubUnionCircles([]bloubCircle{{cx: 0, cy: -0.12, r: 0.8}}),
			bloubRayRect(-0.8, -0.12, 0.8, 0.62),
			bloubUnionCircles(bloubCircleRow(3, 0.54, 0.66, 0.27)),
		), 1.1)
	case "meduse":
		return bloubNormalizeRadii(bloubMaxRadii(
			bloubRayPoly(bloubUpperSemiCircle(0.9, 0.86, 0.18)),
			bloubRayRect(-0.9, 0, 0.9, 0.3),
			bloubUnionCircles(bloubCircleArcRow(6, 0.72, 0.38, 0.17, 0.08)),
		), 1.1)
	case "poulpe":
		return bloubNormalizeRadii(bloubMaxRadii(
			bloubUnionCircles([]bloubCircle{{cx: 0, cy: -0.18, r: 0.78}}),
			bloubRayRect(-0.66, -0.1, 0.66, 0.5),
			bloubUnionCircles(bloubCircleArcRow(4, 0.78, 0.6, 0.22, 0.16)),
		), 1.1)
	default:
		for i := range bloubPointCount {
			radii[i] = 1
		}
		return radii
	}
}

func bloubSampleRadius(radii [bloubPointCount]float64, theta float64) float64 {
	twoPi := 2 * math.Pi
	norm := math.Mod(theta, twoPi)
	if norm < 0 {
		norm += twoPi
	}
	f := (norm / twoPi) * float64(bloubPointCount)
	i0 := int(math.Floor(f)) % bloubPointCount
	i1 := (i0 + 1) % bloubPointCount
	t := f - math.Floor(f)
	return radii[i0]*(1-t) + radii[i1]*t
}

func bloubClosedCatmullRomPath(radii [bloubPointCount]float64, scale float64) string {
	var pts [bloubPointCount]bloubPt
	for i := range bloubPointCount {
		a := bloubRayAngle(i)
		r := radii[i] * scale
		pts[i] = bloubPt{x: r * math.Cos(a), y: r * math.Sin(a)}
	}
	var b strings.Builder
	b.Grow(2400)
	fmt.Fprintf(&b, "M%.2f %.2f", pts[0].x, pts[0].y)
	for i := range bloubPointCount {
		p0 := pts[(i-1+bloubPointCount)%bloubPointCount]
		p1 := pts[i]
		p2 := pts[(i+1)%bloubPointCount]
		p3 := pts[(i+2)%bloubPointCount]
		cp1x := p1.x + (p2.x-p0.x)/6.0
		cp1y := p1.y + (p2.y-p0.y)/6.0
		cp2x := p2.x - (p3.x-p1.x)/6.0
		cp2y := p2.y - (p3.y-p1.y)/6.0
		fmt.Fprintf(&b, " C%.2f %.2f %.2f %.2f %.2f %.2f", cp1x, cp1y, cp2x, cp2y, p2.x, p2.y)
	}
	b.WriteByte('Z')
	return b.String()
}

func bloubStadiumPath(width, height float64) string {
	if width < 0.5 {
		width = 0.5
	}
	if height < 0.5 {
		height = 0.5
	}
	hw := width * 0.5
	hh := height * 0.5
	if width >= height {
		r := hh
		s := hw - r
		if s <= 0.05 {
			return fmt.Sprintf("M%.2f 0 A%.2f %.2f 0 1 0 %.2f 0 A%.2f %.2f 0 1 0 %.2f 0 Z", -r, r, r, r, r, r, -r)
		}
		return fmt.Sprintf("M%.2f %.2f L%.2f %.2f A%.2f %.2f 0 0 1 %.2f %.2f L%.2f %.2f A%.2f %.2f 0 0 1 %.2f %.2f Z",
			-s, -r, s, -r, r, r, s, r, -s, r, r, r, -s, -r)
	}
	r := hw
	s := hh - r
	return fmt.Sprintf("M%.2f %.2f A%.2f %.2f 0 0 1 %.2f %.2f L%.2f %.2f A%.2f %.2f 0 0 1 %.2f %.2f Z",
		-r, -s, r, r, r, -s, r, s, r, r, -r, s)
}

type bloubVec3 struct {
	x, y, z float64
}

func bloubRot2D(u, v, deg float64) (float64, float64) {
	rad := deg * math.Pi / 180.0
	c, s := math.Cos(rad), math.Sin(rad)
	return u*c - v*s, u*s + v*c
}

func bloubRotateEyeVec(vec bloubVec3, yaw, pitch, roll, splitSigned float64) bloubVec3 {
	x, y, z := vec.x, vec.y, vec.z
	z, x = bloubRot2D(z, x, splitSigned)
	x, y = bloubRot2D(x, y, roll)
	y, z = bloubRot2D(y, z, pitch)
	z, x = bloubRot2D(z, x, yaw)
	return bloubVec3{x: x, y: y, z: z}
}

type bloubProjectedEye struct {
	path   string
	matrix string
}

func bloubProjectEyes(radii [bloubPointCount]float64, expression, style string) [2]bloubProjectedEye {
	expr, ok := bloubExpressionTable[expression]
	if !ok {
		expr = bloubExpressionTable["neutre"]
	}
	if style == "plush" {
		if expression == "neutre" {
			expr.yaw = 12
			expr.pitch = 9
			expr.roll = -9
		}
		if math.Max(expr.eyes[0].w, expr.eyes[1].w) <= 0.24 {
			for i := range 2 {
				expr.eyes[i].w *= 1.22
				expr.eyes[i].h *= 1.0726
			}
		}
	}

	var out [2]bloubProjectedEye
	sides := [2]float64{-1, 1}
	for i := range 2 {
		eye := expr.eyes[i]
		open := eye.open
		if open <= 0 {
			open = 1
		}
		splitSigned := expr.split * sides[i]

		tiltRad := eye.tilt * math.Pi / 180.0
		ct, st := math.Cos(tiltRad), math.Sin(tiltRad)

		// Local orthonormal basis on the unit sphere at (0, 0, 1) with in-plane eye tilt.
		p := bloubRotateEyeVec(bloubVec3{x: 0, y: 0, z: 1}, expr.yaw, expr.pitch, expr.roll, splitSigned)
		u := bloubRotateEyeVec(bloubVec3{x: ct, y: st, z: 0}, expr.yaw, expr.pitch, expr.roll, splitSigned)
		v := bloubRotateEyeVec(bloubVec3{x: -st, y: ct, z: 0}, expr.yaw, expr.pitch, expr.roll, splitSigned)

		rAtEye := bloubSampleRadius(radii, math.Atan2(p.y, p.x))
		px := p.x * rAtEye * bloubScale
		py := p.y * rAtEye * bloubScale

		out[i] = bloubProjectedEye{
			path:   bloubStadiumPath(eye.w*bloubScale, eye.h*open*bloubScale),
			matrix: fmt.Sprintf("matrix(%.4f %.4f %.4f %.4f %.2f %.2f)", u.x, u.y, v.x, v.y, px, py),
		}
	}
	return out
}

// renderBloubAvatarSVG renders a faithful pure-Go SVG matching OpenBot's
// @norbert_bodziony/bloub avatar using ONLY strictly validated RGB bytes and a
// validated BloubAvatarSpec (zero raw user strings are ever interpolated).
func renderBloubAvatarSVG(r, g, b uint8, spec coreagents.BloubAvatarSpec) []byte {
	radii := bloubSilhouetteRadii(spec.Shape)
	bodyPath := bloubClosedCatmullRomPath(radii, bloubScale)
	eyes := bloubProjectEyes(radii, spec.Expression, spec.Style)

	baseHex := fmt.Sprintf("#%02x%02x%02x", r, g, b)

	var out strings.Builder
	out.Grow(4096)
	out.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="-158 -158 316 316" width="128" height="128">`)

	if spec.Style == "flat" {
		eyeFill := "#ffffff"
		if relativeLuminance(r, g, b) > 0.80 {
			eyeFill = "#19191e"
		}
		fmt.Fprintf(&out, `<path d="%s" fill="%s"/>`, bodyPath, baseHex)
		for i := range 2 {
			fmt.Fprintf(&out, `<path d="%s" transform="%s" fill="%s"/>`, eyes[i].path, eyes[i].matrix, eyeFill)
		}
		out.WriteString(`</svg>`)
		return []byte(out.String())
	}

	// Plush 3D cushion shading: warm specular light core -> true base color -> deepened rim shadow.
	coreHex := fmt.Sprintf("#%02x%02x%02x",
		blendChannel(r, 255, 0.36),
		blendChannel(g, 248, 0.36),
		blendChannel(b, 238, 0.34),
	)
	midLightHex := fmt.Sprintf("#%02x%02x%02x",
		blendChannel(r, 255, 0.14),
		blendChannel(g, 252, 0.14),
		blendChannel(b, 246, 0.12),
	)
	rimHex := fmt.Sprintf("#%02x%02x%02x",
		scaleChannel(r, 0.64),
		scaleChannel(g, 0.62),
		scaleChannel(b, 0.60),
	)
	deepRimHex := fmt.Sprintf("#%02x%02x%02x",
		scaleChannel(r, 0.48),
		scaleChannel(g, 0.46),
		scaleChannel(b, 0.44),
	)
	strokeHex := fmt.Sprintf("#%02x%02x%02x",
		scaleChannel(r, 0.42),
		scaleChannel(g, 0.40),
		scaleChannel(b, 0.38),
	)

	fmt.Fprintf(&out,
		`<defs>`+
			`<radialGradient id="body" cx="36%%" cy="28%%" r="72%%" fx="34%%" fy="24%%">`+
			`<stop offset="0%%" stop-color="%s"/>`+
			`<stop offset="28%%" stop-color="%s"/>`+
			`<stop offset="58%%" stop-color="%s"/>`+
			`<stop offset="88%%" stop-color="%s"/>`+
			`<stop offset="100%%" stop-color="%s"/>`+
			`</radialGradient>`+
			`<radialGradient id="sheen" cx="34%%" cy="24%%" r="56%%">`+
			`<stop offset="0%%" stop-color="#ffffff" stop-opacity="0.24"/>`+
			`<stop offset="55%%" stop-color="#ffffff" stop-opacity="0.06"/>`+
			`<stop offset="100%%" stop-color="#ffffff" stop-opacity="0"/>`+
			`</radialGradient>`+
			`<linearGradient id="eye" x1="0" y1="0" x2="0" y2="1">`+
			`<stop offset="0%%" stop-color="#fdfbf6"/>`+
			`<stop offset="100%%" stop-color="#e5dcc9"/>`+
			`</linearGradient>`+
			`</defs>`,
		coreHex, midLightHex, baseHex, rimHex, deepRimHex,
	)

	// Soft ambient drop shadow beneath the cushion body.
	fmt.Fprintf(&out, `<path d="%s" transform="translate(0 9)" fill="#000000" fill-opacity="0.22"/>`, bodyPath)

	// Main plush cushion body + warm specular sheen + crisp translucent edge definition.
	fmt.Fprintf(&out, `<path d="%s" fill="url(#body)" stroke="%s" stroke-opacity="0.26" stroke-width="2.5"/>`, bodyPath, strokeHex)
	fmt.Fprintf(&out, `<path d="%s" fill="url(#sheen)"/>`, bodyPath)

	// Warm ivory sculpted felt eyes with soft downward contact shadow.
	for i := range 2 {
		fmt.Fprintf(&out, `<g transform="translate(0 4)"><path d="%s" transform="%s" fill="#14100d" fill-opacity="0.28"/></g>`, eyes[i].path, eyes[i].matrix)
		fmt.Fprintf(&out, `<path d="%s" transform="%s" fill="url(#eye)"/>`, eyes[i].path, eyes[i].matrix)
	}

	out.WriteString(`</svg>`)
	return []byte(out.String())
}
