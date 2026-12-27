package nativeui

import (
	"math"
	"os"
	"runtime"
	"strings"
	"time"

	"gioui.org/f32"
	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/widget"
)

type scrollPlatformMode uint8

const (
	scrollModeAuto scrollPlatformMode = iota
	scrollModePassthrough
	scrollModeWayland
	scrollModeX11
)

const (
	waylandDiscreteThreshold  = float32(80.0)
	waylandContinuousScale    = float32(1.4)
	waylandDiscreteScale      = float32(0.75)
	x11BaseScale              = float32(4.0)
	scrollRangeInf            = 1_000_000
	momentumMinBurstSamples   = 2
	momentumMaxGap            = 80 * time.Millisecond
	momentumIdleStart         = 28 * time.Millisecond
	momentumMaxIdleStart      = 250 * time.Millisecond
	momentumMaxStall          = 500 * time.Millisecond
	momentumDecayRate         = 2.5
	momentumMinStartDpPerSec  = 120.0
	momentumStopFloorDpPerSec = 15.0
	momentumMaxVelDpPerSec    = 6000.0
	momentumMinSampleDtSec    = 0.004
	momentumMaxFrameDtSec     = 0.05
)

// detectScrollMode returns the active platform scroll mode. Tests may override
// ScrollList.mode directly for concurrency-safe deterministic testing, or swap
// detectScrollMode in non-parallel tests.
var detectScrollMode = defaultScrollMode

func defaultScrollMode() scrollPlatformMode {
	return scrollModeFor(runtime.GOOS, os.Getenv("WAYLAND_DISPLAY"))
}

func scrollModeFor(goos, waylandDisplay string) scrollPlatformMode {
	if goos != "linux" {
		return scrollModePassthrough
	}
	if strings.TrimSpace(waylandDisplay) != "" {
		return scrollModeWayland
	}
	return scrollModeX11
}

func newVerticalScrollList() ScrollList {
	return ScrollList{
		List: widget.List{
			List: layout.List{Axis: layout.Vertical},
		},
	}
}

// ScrollList wraps widget.List with platform-aware scroll scaling and Wayland
// touchpad kinetic momentum while preserving strict Gio clip-bound click
// isolation and nested ScrollList overflow bubbling.
type ScrollList struct {
	widget.List

	mode      scrollPlatformMode
	scrollTag struct{}
	lastLen   int

	// Sub-pixel remainder preserved across frames so slow finger movement has
	// zero deadband.
	rem float32

	// Wayland continuous touchpad velocity & kinetic coasting state.
	velPxPerSec float32
	velSign     int8
	burstCount  int
	lastEventAt time.Time
	coasting    bool
	lastCoastAt time.Time
}

// StopMomentum cancels any in-flight kinetic momentum coasting and clears
// residual sub-pixel scroll remainder. Call when resetting Position across
// routes or modal generations.
func (sl *ScrollList) StopMomentum() {
	sl.resetMomentum()
	sl.rem = 0
}

func (sl *ScrollList) resetMomentum() {
	sl.velPxPerSec = 0
	sl.velSign = 0
	sl.burstCount = 0
	sl.lastEventAt = time.Time{}
	sl.coasting = false
	sl.lastCoastAt = time.Time{}
}

func (sl *ScrollList) effectiveMode() scrollPlatformMode {
	if sl.mode != scrollModeAuto {
		return sl.mode
	}
	return detectScrollMode()
}

// Layout lays out the list using platform-scaled scroll deltas and Wayland
// kinetic momentum. Gio's internal layout.List receives a disabled input.Source
// so scroll events are never double-handled, while every child item receives
// the original live input.Source.
func (sl *ScrollList) Layout(gtx layout.Context, length int, w layout.ListElement) layout.Dimensions {
	origSource := gtx.Source
	mode := sl.effectiveMode()
	pxPerDp := gtx.Metric.PxPerDp
	if pxPerDp < 1 {
		pxPerDp = 1
	}

	var (
		sawPress            bool
		sawDiscrete         bool
		frameContinuousRaw  float32
		frameContinuousSign int8
		frameScaledDelta    float32
		hasNonZeroScroll    bool
	)

	drainFilter := pointer.Filter{
		Target: &sl.scrollTag,
		Kinds:  pointer.Scroll | pointer.Press,
	}
	for {
		ev, ok := origSource.Event(drainFilter)
		if !ok {
			break
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		if pe.Kind == pointer.Press {
			sawPress = true
			continue
		}
		if pe.Kind != pointer.Scroll {
			continue
		}
		raw := sl.axisScrollDelta(pe.Scroll)
		if raw == 0 {
			continue
		}
		hasNonZeroScroll = true
		scaled, isContinuous := scaleScrollDelta(mode, pxPerDp, raw)
		frameScaledDelta += scaled
		if isContinuous {
			sign := signOf(raw)
			if frameContinuousSign != 0 && sign != frameContinuousSign {
				frameContinuousRaw = raw
				frameContinuousSign = sign
			} else {
				frameContinuousRaw += raw
				frameContinuousSign = sign
			}
		} else {
			sawDiscrete = true
		}
	}

	var totalDeltaPx int
	if sawPress {
		sl.resetMomentum()
	}

	if hasNonZeroScroll {
		sl.coasting = false
		sl.lastCoastAt = time.Time{}

		if frameScaledDelta != 0 && sl.rem != 0 && signOf(frameScaledDelta) != signOf(sl.rem) {
			sl.rem = 0
		}

		sl.rem += frameScaledDelta
		whole := int(sl.rem)
		sl.rem -= float32(whole)
		totalDeltaPx += whole

		if mode == scrollModeWayland && !sawDiscrete && !sawPress && frameContinuousSign != 0 && !gtx.Now.IsZero() {
			contScaled, _ := scaleScrollDelta(mode, pxPerDp, frameContinuousRaw)
			sl.recordWaylandContinuousSample(gtx.Now, pxPerDp, contScaled, frameContinuousSign)
		} else {
			sl.resetMomentum()
		}
	} else if mode == scrollModeWayland && !sawPress && !gtx.Now.IsZero() {
		totalDeltaPx += sl.advanceWaylandMomentum(gtx.Now, pxPerDp)
	}

	if totalDeltaPx != 0 {
		if totalDeltaPx < 0 && sl.ScrollToEnd && !sl.Position.BeforeEnd {
			sl.Position.BeforeEnd = true
		}
		sl.Position.Offset += totalDeltaPx
	}

	m := op.Record(gtx.Ops)
	disabledGtx := gtx.Disabled()
	dims := sl.List.Layout(disabledGtx, length, func(itemGtx layout.Context, i int) layout.Dimensions {
		itemGtx.Source = origSource
		return w(itemGtx, i)
	})
	call := m.Stop()
	sl.lastLen = length

	// Strict clip-bound registration before replaying children so children win
	// reverse hit testing and unconsumed scroll bubbles to outer ScrollLists.
	cl := clip.Rect{Max: dims.Size}.Push(gtx.Ops)
	event.Op(gtx.Ops, &sl.scrollTag)
	call.Add(gtx.Ops)
	cl.Pop()

	// Register exact post-layout ScrollRange so nested overflow has zero frame lag.
	xrange, yrange := sl.axisScrollRanges(length)
	_, _ = origSource.Event(pointer.Filter{
		Target:  &sl.scrollTag,
		Kinds:   pointer.Scroll | pointer.Press,
		ScrollX: xrange,
		ScrollY: yrange,
	})

	sl.finalizeMomentumAfterLayout(origSource, mode, gtx.Now, pxPerDp, length)

	return dims
}

func (sl *ScrollList) axisScrollDelta(scroll f32.Point) float32 {
	if sl.ScrollAnyAxis {
		return scroll.X + scroll.Y
	}
	if sl.Axis == layout.Horizontal {
		return scroll.X
	}
	return scroll.Y
}

func (sl *ScrollList) axisScrollRanges(length int) (xrange, yrange pointer.ScrollRange) {
	r := sl.scrollRange(length)
	if sl.ScrollAnyAxis {
		return r, r
	}
	if sl.Axis == layout.Horizontal {
		return r, pointer.ScrollRange{}
	}
	return pointer.ScrollRange{}, r
}

func (sl *ScrollList) scrollRange(length int) pointer.ScrollRange {
	if length <= 0 {
		return pointer.ScrollRange{}
	}
	minScroll, maxScroll := -scrollRangeInf, scrollRangeInf
	if sl.Position.First == 0 {
		minScroll = -sl.Position.Offset
		if minScroll > 0 {
			minScroll = 0
		}
	}
	if sl.lastLen == length && sl.Position.First+sl.Position.Count == length {
		maxScroll = -sl.Position.OffsetLast
		if maxScroll < 0 {
			maxScroll = 0
		}
	}
	return pointer.ScrollRange{Min: minScroll, Max: maxScroll}
}

func (sl *ScrollList) recordWaylandContinuousSample(now time.Time, pxPerDp, scaledDelta float32, sign int8) {
	if sl.lastEventAt.IsZero() || now.Before(sl.lastEventAt) || now.Sub(sl.lastEventAt) > momentumMaxGap || sl.velSign != sign {
		sl.burstCount = 1
		sl.velSign = sign
		sl.velPxPerSec = 0
		sl.lastEventAt = now
		return
	}

	dtSec := now.Sub(sl.lastEventAt).Seconds()
	if dtSec < momentumMinSampleDtSec {
		dtSec = momentumMinSampleDtSec
	}
	instVel := float32(float64(scaledDelta) / dtSec)
	maxVel := float32(momentumMaxVelDpPerSec) * pxPerDp
	if instVel > maxVel {
		instVel = maxVel
	} else if instVel < -maxVel {
		instVel = -maxVel
	}

	sl.burstCount++
	if sl.velPxPerSec == 0 {
		sl.velPxPerSec = instVel
	} else {
		sl.velPxPerSec = 0.6*instVel + 0.4*sl.velPxPerSec
	}
	sl.lastEventAt = now
}

func (sl *ScrollList) advanceWaylandMomentum(now time.Time, pxPerDp float32) int {
	minStartVel := float32(momentumMinStartDpPerSec) * pxPerDp
	stopFloor := float32(momentumStopFloorDpPerSec) * pxPerDp

	if !sl.coasting {
		if sl.burstCount < momentumMinBurstSamples || sl.lastEventAt.IsZero() {
			return 0
		}
		idle := now.Sub(sl.lastEventAt)
		if idle < momentumIdleStart {
			return 0
		}
		if idle > momentumMaxIdleStart || abs32(sl.velPxPerSec) < minStartVel {
			sl.resetMomentum()
			return 0
		}
		sl.coasting = true
		sl.lastCoastAt = sl.lastEventAt
	}

	if now.Before(sl.lastCoastAt) {
		sl.lastCoastAt = now
		return 0
	}
	dt := now.Sub(sl.lastCoastAt)
	if dt <= 0 {
		return 0
	}
	if dt > momentumMaxStall {
		sl.resetMomentum()
		return 0
	}
	dtSec := dt.Seconds()
	if dtSec > momentumMaxFrameDtSec {
		dtSec = momentumMaxFrameDtSec
	}
	sl.lastCoastAt = now

	v0 := float64(sl.velPxPerSec)
	decay := math.Exp(-momentumDecayRate * dtSec)
	disp := float32(v0 * (1.0 - decay) / momentumDecayRate)
	vNext := float32(v0 * decay)
	sl.velPxPerSec = vNext

	sl.rem += disp
	whole := int(sl.rem)
	sl.rem -= float32(whole)

	if abs32(vNext) < stopFloor {
		sl.resetMomentum()
	}
	return whole
}

func (sl *ScrollList) finalizeMomentumAfterLayout(src input.Source, mode scrollPlatformMode, now time.Time, pxPerDp float32, length int) {
	atTop := sl.Position.First == 0 && sl.Position.Offset <= 0
	atBottom := !sl.Position.BeforeEnd
	if (atTop && sl.rem < 0) || (atBottom && sl.rem > 0) {
		sl.rem = 0
	}
	if mode != scrollModeWayland || now.IsZero() {
		return
	}
	if length <= 0 || (atTop && atBottom) {
		sl.resetMomentum()
		return
	}
	if (sl.velPxPerSec < 0 && atTop) || (sl.velPxPerSec > 0 && atBottom) {
		sl.resetMomentum()
		return
	}
	if sl.coasting {
		src.Execute(op.InvalidateCmd{})
		return
	}
	minStartVel := float32(momentumMinStartDpPerSec) * pxPerDp
	if sl.burstCount >= momentumMinBurstSamples && abs32(sl.velPxPerSec) >= minStartVel && !sl.lastEventAt.IsZero() {
		target := sl.lastEventAt.Add(momentumIdleStart)
		if now.Before(target) {
			src.Execute(op.InvalidateCmd{At: target})
		}
	}
}

func scaleScrollDelta(mode scrollPlatformMode, pxPerDp, raw float32) (scaled float32, continuous bool) {
	if pxPerDp < 1 {
		pxPerDp = 1
	}
	switch mode {
	case scrollModeWayland:
		if abs32(raw) >= waylandDiscreteThreshold {
			scale := waylandDiscreteScale * pxPerDp
			if scale < 1 {
				scale = 1
			}
			return raw * scale, false
		}
		return raw * pxPerDp * waylandContinuousScale, true
	case scrollModeX11:
		scale := x11BaseScale * pxPerDp
		if scale < x11BaseScale {
			scale = x11BaseScale
		}
		return raw * scale, false
	case scrollModeAuto, scrollModePassthrough:
		return raw, false
	default:
		return raw, false
	}
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func signOf(v float32) int8 {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	default:
		return 0
	}
}
