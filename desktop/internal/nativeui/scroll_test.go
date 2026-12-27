package nativeui

import (
	"image"
	"math"
	"strconv"
	"sync"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
)

func renderScrollListFrame(
	router *input.Router,
	ops *op.Ops,
	sl *ScrollList,
	now time.Time,
	pxPerDp float32,
	vp image.Point,
	count int,
	itemH int,
) (layout.Dimensions, time.Time, bool) {
	ops.Reset()
	gtx := layout.Context{
		Ops:         ops,
		Now:         now,
		Source:      router.Source(),
		Metric:      unit.Metric{PxPerDp: pxPerDp, PxPerSp: pxPerDp},
		Constraints: layout.Exact(vp),
	}
	dims := sl.Layout(gtx, count, func(gtx layout.Context, _ int) layout.Dimensions {
		return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, itemH)}
	})
	router.Frame(ops)
	wakeupAt, hasWakeup := router.WakeupTime()
	return dims, wakeupAt, hasWakeup
}

func scrollTotalPx(pos layout.Position, itemH int) int {
	return pos.First*itemH + pos.Offset
}

func TestScrollModeDetection(t *testing.T) {
	cases := []struct {
		goos    string
		wayland string
		want    scrollPlatformMode
	}{
		{"linux", "wayland-0", scrollModeWayland},
		{"linux", "  wayland-1 ", scrollModeWayland},
		{"linux", "", scrollModeX11},
		{"linux", "   ", scrollModeX11},
		{"darwin", "", scrollModePassthrough},
		{"darwin", "wayland-0", scrollModePassthrough},
		{"windows", "", scrollModePassthrough},
	}
	for _, tc := range cases {
		if got := scrollModeFor(tc.goos, tc.wayland); got != tc.want {
			t.Errorf("scrollModeFor(%q, %q) = %v, want %v", tc.goos, tc.wayland, got, tc.want)
		}
	}
}

func TestScrollListWaylandHiDPIScalingAndFractionalAccumulation(t *testing.T) {
	t.Run("continuous_dy12_at_2x", func(t *testing.T) {
		var router input.Router
		var ops op.Ops
		sl := newVerticalScrollList()
		sl.mode = scrollModeWayland
		now := time.Unix(1_700_000_000, 0)
		vp := image.Pt(400, 300)

		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 2000)

		now = now.Add(16 * time.Millisecond)
		router.Queue(pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(200, 150),
			Scroll:   f32.Pt(0, 12),
		})
		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 2000)

		// 12 * max(1, 2.0) * 1.4 = 33.6 -> 33 px applied, 0.6 remainder kept.
		if sl.Position.Offset != 33 {
			t.Fatalf("Wayland 2x continuous dy=12 offset = %d, want 33", sl.Position.Offset)
		}
		if math.Abs(float64(sl.rem-0.6)) > 0.01 {
			t.Fatalf("Wayland 2x continuous dy=12 remainder = %f, want ~0.6", sl.rem)
		}
	})

	t.Run("fractional_0.4_x5_zero_loss", func(t *testing.T) {
		for _, tc := range []struct {
			pxPerDp float32
			wantPx  int
			wantRem float32
		}{
			{pxPerDp: 2.0, wantPx: 5, wantRem: 0.6}, // 5 * (0.4 * 2.8) = 5.6
			{pxPerDp: 1.0, wantPx: 2, wantRem: 0.8}, // 5 * (0.4 * 1.4) = 2.8
		} {
			var router input.Router
			var ops op.Ops
			sl := newVerticalScrollList()
			sl.mode = scrollModeWayland
			now := time.Unix(1_700_000_000, 0)
			vp := image.Pt(400, 300)

			renderScrollListFrame(&router, &ops, &sl, now, tc.pxPerDp, vp, 1, 2000)
			for i := 0; i < 5; i++ {
				now = now.Add(120 * time.Millisecond) // spaced out so no momentum interferes
				router.Queue(pointer.Event{
					Kind:     pointer.Scroll,
					Source:   pointer.Mouse,
					Position: f32.Pt(200, 150),
					Scroll:   f32.Pt(0, 0.4),
				})
				renderScrollListFrame(&router, &ops, &sl, now, tc.pxPerDp, vp, 1, 2000)
			}
			if sl.Position.Offset != tc.wantPx {
				t.Fatalf("PxPerDp=%.1f: 5x 0.4 offset = %d, want %d", tc.pxPerDp, sl.Position.Offset, tc.wantPx)
			}
			if math.Abs(float64(sl.rem-tc.wantRem)) > 0.02 {
				t.Fatalf("PxPerDp=%.1f: 5x 0.4 remainder = %f, want ~%f", tc.pxPerDp, sl.rem, tc.wantRem)
			}
		}
	})

	t.Run("discrete_wheel_dy150_at_2x", func(t *testing.T) {
		var router input.Router
		var ops op.Ops
		sl := newVerticalScrollList()
		sl.mode = scrollModeWayland
		now := time.Unix(1_700_000_000, 0)
		vp := image.Pt(400, 300)

		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 2000)

		now = now.Add(16 * time.Millisecond)
		router.Queue(pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(200, 150),
			Scroll:   f32.Pt(0, 150),
		})
		_, _, wakeup := renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 2000)

		// 150 * max(1.0, 0.75 * 2.0) = 225 px (= 112.5 dp at 2x).
		if sl.Position.Offset != 225 {
			t.Fatalf("Wayland 2x discrete dy=150 offset = %d, want 225", sl.Position.Offset)
		}
		if wakeup {
			t.Fatalf("discrete mouse wheel should not schedule synthetic momentum wakeup")
		}
	})
}

func TestScrollListMacOSPassthroughAndNoMomentum(t *testing.T) {
	var router input.Router
	var ops op.Ops
	sl := newVerticalScrollList()
	sl.mode = scrollModePassthrough
	now := time.Unix(1_700_000_000, 0)
	vp := image.Pt(400, 300)

	renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 2000)

	// Single dy=24 advances by exact 24 px.
	now = now.Add(16 * time.Millisecond)
	router.Queue(pointer.Event{
		Kind:     pointer.Scroll,
		Source:   pointer.Mouse,
		Position: f32.Pt(200, 150),
		Scroll:   f32.Pt(0, 24),
	})
	renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 2000)
	if sl.Position.Offset != 24 {
		t.Fatalf("macOS 2x dy=24 offset = %d, want exact 24", sl.Position.Offset)
	}

	// Rapid burst of 4 more samples followed by 35ms idle must NOT trigger synthetic coast.
	var lastWakeup bool
	for i := 0; i < 4; i++ {
		now = now.Add(16 * time.Millisecond)
		router.Queue(pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(200, 150),
			Scroll:   f32.Pt(0, 24),
		})
		_, _, lastWakeup = renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 2000)
	}
	wantOffset := 24 * 5
	if sl.Position.Offset != wantOffset {
		t.Fatalf("macOS burst offset = %d, want %d", sl.Position.Offset, wantOffset)
	}
	if lastWakeup {
		t.Fatalf("macOS passthrough must not schedule synthetic momentum wakeup")
	}

	now = now.Add(35 * time.Millisecond)
	renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 2000)
	if sl.Position.Offset != wantOffset {
		t.Fatalf("macOS after 35ms idle offset = %d, want unchanged %d", sl.Position.Offset, wantOffset)
	}
}

func TestScrollListX11ScalingAndNoMomentum(t *testing.T) {
	for _, tc := range []struct {
		pxPerDp float32
		raw     float32
		want    int
	}{
		{pxPerDp: 1.0, raw: 10, want: 40},
		{pxPerDp: 2.0, raw: 10, want: 80},
	} {
		var router input.Router
		var ops op.Ops
		sl := newVerticalScrollList()
		sl.mode = scrollModeX11
		now := time.Unix(1_700_000_000, 0)
		vp := image.Pt(400, 300)

		renderScrollListFrame(&router, &ops, &sl, now, tc.pxPerDp, vp, 1, 2000)
		now = now.Add(16 * time.Millisecond)
		router.Queue(pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(200, 150),
			Scroll:   f32.Pt(0, tc.raw),
		})
		_, _, wakeup := renderScrollListFrame(&router, &ops, &sl, now, tc.pxPerDp, vp, 1, 2000)
		if sl.Position.Offset != tc.want {
			t.Fatalf("X11 PxPerDp=%.1f raw=%.1f offset = %d, want %d", tc.pxPerDp, tc.raw, sl.Position.Offset, tc.want)
		}
		if wakeup {
			t.Fatalf("X11 scroll must not schedule synthetic momentum wakeup")
		}
	}
}

func TestScrollListWaylandMomentumDecayAndSafety(t *testing.T) {
	t.Run("burst_coasts_with_monotonic_decay_and_stops_cleanly", func(t *testing.T) {
		var router input.Router
		var ops op.Ops
		sl := newVerticalScrollList()
		sl.mode = scrollModeWayland
		now := time.Unix(1_700_000_000, 0)
		vp := image.Pt(400, 300)
		const contentH = 12000

		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, contentH)

		// 4 rapid continuous samples at 16ms intervals.
		var burstWakeup bool
		for i := 0; i < 4; i++ {
			now = now.Add(16 * time.Millisecond)
			router.Queue(pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: f32.Pt(200, 150),
				Scroll:   f32.Pt(0, 12),
			})
			_, _, burstWakeup = renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, contentH)
		}
		afterBurst := sl.Position.Offset
		if afterBurst < 130 {
			t.Fatalf("after 4x Wayland 2x samples offset = %d, want >= 130", afterBurst)
		}
		if !burstWakeup {
			t.Fatalf("expected delayed idle wakeup after Wayland continuous burst")
		}

		// 35ms idle initiates coasting.
		now = now.Add(35 * time.Millisecond)
		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, contentH)
		firstCoastDelta := sl.Position.Offset - afterBurst
		if firstCoastDelta <= 0 {
			t.Fatalf("expected positive coast movement after 35ms idle, got delta %d", firstCoastDelta)
		}
		if !sl.coasting {
			t.Fatalf("expected sl.coasting == true after 35ms idle")
		}

		// Step 16ms coast frames and verify monotonic non-increasing per-frame deltas
		// until coast stops cleanly with zero lingering wakeup.
		prevOffset := sl.Position.Offset
		var deltas []int
		stopped := false
		for frame := 0; frame < 300; frame++ {
			now = now.Add(16 * time.Millisecond)
			_, _, frameWakeup := renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, contentH)
			d := sl.Position.Offset - prevOffset
			prevOffset = sl.Position.Offset
			if d < 0 {
				t.Fatalf("coast frame %d moved backward: delta=%d", frame, d)
			}
			deltas = append(deltas, d)
			if !sl.coasting {
				if frameWakeup {
					t.Fatalf("coast stopped on frame %d but left lingering WakeupTime", frame)
				}
				stopped = true
				break
			}
		}
		if !stopped {
			t.Fatalf("momentum did not decay to stop within 300 frames (vel=%f)", sl.velPxPerSec)
		}
		if len(deltas) < 10 {
			t.Fatalf("expected smooth multi-frame coast (>=10 frames), got %d frames (%v)", len(deltas), deltas)
		}
		// Per-frame coast displacement should be monotonically decaying (allow +-1px integer rounding).
		for i := 1; i < len(deltas); i++ {
			if deltas[i] > deltas[i-1]+1 {
				t.Fatalf("coast frame %d accelerated: prev=%d curr=%d (deltas=%v)", i, deltas[i-1], deltas[i], deltas[:min(len(deltas), 20)])
			}
		}
		if deltas[0] <= deltas[len(deltas)-1] {
			t.Fatalf("expected coast delta to decay from start (%d) to end (%d)", deltas[0], deltas[len(deltas)-1])
		}
	})

	t.Run("stops_immediately_at_bottom_and_top_bounds_with_zero_wakeup", func(t *testing.T) {
		var router input.Router
		var ops op.Ops
		sl := newVerticalScrollList()
		sl.mode = scrollModeWayland
		now := time.Unix(1_700_000_000, 0)
		vp := image.Pt(400, 300)
		const contentH = 520 // max scroll = 220px

		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, contentH)

		// Burst downward, coast into bottom bound.
		for i := 0; i < 4; i++ {
			now = now.Add(16 * time.Millisecond)
			router.Queue(pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: f32.Pt(200, 150),
				Scroll:   f32.Pt(0, 12),
			})
			renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, contentH)
		}
		hitBottom := false
		for frame := 0; frame < 40; frame++ {
			step := 16 * time.Millisecond
			if frame == 0 {
				step = 35 * time.Millisecond
			}
			now = now.Add(step)
			_, _, frameWakeup := renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, contentH)
			if !sl.Position.BeforeEnd {
				if sl.coasting {
					t.Fatalf("still coasting after reaching bottom bound on frame %d", frame)
				}
				if frameWakeup {
					t.Fatalf("lingering WakeupTime after hitting bottom bound on frame %d", frame)
				}
				hitBottom = true
				break
			}
		}
		if !hitBottom {
			t.Fatalf("expected coast to reach bottom bound (offset=%d, BeforeEnd=%v)", sl.Position.Offset, sl.Position.BeforeEnd)
		}

		// Burst upward from bottom, coast into top bound.
		for i := 0; i < 4; i++ {
			now = now.Add(16 * time.Millisecond)
			router.Queue(pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: f32.Pt(200, 150),
				Scroll:   f32.Pt(0, -12),
			})
			renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, contentH)
		}
		hitTop := false
		for frame := 0; frame < 40; frame++ {
			step := 16 * time.Millisecond
			if frame == 0 {
				step = 35 * time.Millisecond
			}
			now = now.Add(step)
			_, _, frameWakeup := renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, contentH)
			if sl.Position.First == 0 && sl.Position.Offset == 0 {
				if sl.coasting {
					t.Fatalf("still coasting after reaching top bound on frame %d", frame)
				}
				if frameWakeup {
					t.Fatalf("lingering WakeupTime after hitting top bound on frame %d", frame)
				}
				hitTop = true
				break
			}
		}
		if !hitTop {
			t.Fatalf("expected coast to reach top bound (pos=%+v)", sl.Position)
		}
	})

	t.Run("cancels_immediately_on_reverse_scroll", func(t *testing.T) {
		var router input.Router
		var ops op.Ops
		sl := newVerticalScrollList()
		sl.mode = scrollModeWayland
		now := time.Unix(1_700_000_000, 0)
		vp := image.Pt(400, 300)

		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 8000)
		for i := 0; i < 4; i++ {
			now = now.Add(16 * time.Millisecond)
			router.Queue(pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: f32.Pt(200, 150),
				Scroll:   f32.Pt(0, 12),
			})
			renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 8000)
		}
		// Start coasting.
		now = now.Add(35 * time.Millisecond)
		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 8000)
		if !sl.coasting {
			t.Fatalf("expected active coast before reverse scroll")
		}
		beforeReverse := sl.Position.Offset

		// Reverse scroll cancels coast immediately and moves upward.
		now = now.Add(16 * time.Millisecond)
		router.Queue(pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(200, 150),
			Scroll:   f32.Pt(0, -10),
		})
		_, _, revWakeup := renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 8000)
		if sl.coasting {
			t.Fatalf("reverse scroll must stop coasting immediately")
		}
		if sl.Position.Offset >= beforeReverse {
			t.Fatalf("reverse scroll offset = %d, want < %d", sl.Position.Offset, beforeReverse)
		}
		afterReverse := sl.Position.Offset
		if revWakeup {
			t.Fatalf("single reverse sample must not schedule wakeup")
		}
		now = now.Add(40 * time.Millisecond)
		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 8000)
		if sl.Position.Offset != afterReverse {
			t.Fatalf("offset drifted after reverse cancel: got %d, want %d", sl.Position.Offset, afterReverse)
		}
	})

	t.Run("cancels_immediately_on_pointer_press_without_blocking_child_click", func(t *testing.T) {
		var router input.Router
		var ops op.Ops
		sl := newVerticalScrollList()
		sl.mode = scrollModeWayland
		var btn widget.Clickable
		btnClicked := false
		now := time.Unix(1_700_000_000, 0)
		vp := image.Pt(400, 300)

		render := func() bool {
			ops.Reset()
			gtx := layout.Context{
				Ops:         &ops,
				Now:         now,
				Source:      router.Source(),
				Metric:      unit.Metric{PxPerDp: 2.0, PxPerSp: 2.0},
				Constraints: layout.Exact(vp),
			}
			sl.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
				if btn.Clicked(gtx) {
					btnClicked = true
				}
				return btn.Layout(gtx, func(_ layout.Context) layout.Dimensions {
					return layout.Dimensions{Size: image.Pt(400, 4000)}
				})
			})
			router.Frame(&ops)
			_, wakeup := router.WakeupTime()
			return wakeup
		}

		render()
		for i := 0; i < 4; i++ {
			now = now.Add(16 * time.Millisecond)
			router.Queue(pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: f32.Pt(200, 150),
				Scroll:   f32.Pt(0, 12),
			})
			render()
		}
		now = now.Add(35 * time.Millisecond)
		render()
		if !sl.coasting {
			t.Fatalf("expected active coast before pointer press")
		}
		offsetAtPress := sl.Position.Offset

		// Press and release on the child button inside ScrollList.
		now = now.Add(16 * time.Millisecond)
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(200, 150)},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(200, 150)},
		)
		pressWakeup := render()
		if sl.coasting {
			t.Fatalf("pointer.Press must stop coasting immediately")
		}
		if pressWakeup {
			t.Fatalf("pointer.Press cancel must leave zero lingering WakeupTime")
		}
		if !btnClicked {
			t.Fatalf("child widget.Clickable did not receive click while ScrollList cancelled coast")
		}
		if sl.Position.Offset != offsetAtPress {
			t.Fatalf("offset moved on pointer.Press frame: got %d, want %d", sl.Position.Offset, offsetAtPress)
		}
	})

	t.Run("stale_gap_over_80ms_does_not_start_momentum", func(t *testing.T) {
		var router input.Router
		var ops op.Ops
		sl := newVerticalScrollList()
		sl.mode = scrollModeWayland
		now := time.Unix(1_700_000_000, 0)
		vp := image.Pt(400, 300)

		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 8000)
		for i := 0; i < 4; i++ {
			now = now.Add(100 * time.Millisecond) // > 80ms gap discards previous burst
			router.Queue(pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: f32.Pt(200, 150),
				Scroll:   f32.Pt(0, 12),
			})
			renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 8000)
		}
		after := sl.Position.Offset
		now = now.Add(35 * time.Millisecond)
		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 8000)
		if sl.coasting || sl.Position.Offset != after {
			t.Fatalf("stale gaps (>80ms) must not coast: coasting=%v offset=%d want=%d", sl.coasting, sl.Position.Offset, after)
		}
	})

	t.Run("coalesced_continuous_samples_preserve_continuous_velocity_scaling", func(t *testing.T) {
		var router input.Router
		var ops op.Ops
		sl := newVerticalScrollList()
		sl.mode = scrollModeWayland
		now := time.Unix(1_700_000_000, 0)
		vp := image.Pt(400, 300)

		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 12000)

		// First continuous sample opens the burst.
		now = now.Add(16 * time.Millisecond)
		router.Queue(pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(200, 150),
			Scroll:   f32.Pt(0, 10),
		})
		renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 12000)

		// Two 50px continuous samples in the same frame sum to 100px raw (>= 80px
		// discrete threshold), but each sample is continuous so momentum velocity
		// must accumulate 2 * (50 * 2.0 * 1.4) = 280px instead of re-classifying
		// the 100px sum as discrete (150px).
		now = now.Add(50 * time.Millisecond)
		router.Queue(
			pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: f32.Pt(200, 150),
				Scroll:   f32.Pt(0, 50),
			},
			pointer.Event{
				Kind:     pointer.Scroll,
				Source:   pointer.Mouse,
				Position: f32.Pt(200, 150),
				Scroll:   f32.Pt(0, 50),
			},
		)
		_, _, wakeup := renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 1, 12000)

		// Expected offset: 28 (from 10px) + 280 (from 2x 50px) = 308px.
		if sl.Position.Offset != 308 {
			t.Fatalf("coalesced offset = %d, want 308", sl.Position.Offset)
		}
		// Expected velocity: 280px / 0.05s = 5600 px/s (discrete misclass would give 3000 px/s).
		wantVel := float32(280.0 / 0.05)
		if math.Abs(float64(sl.velPxPerSec-wantVel)) > 1.0 {
			t.Fatalf("coalesced velocity = %.2f px/s, want %.2f px/s", sl.velPxPerSec, wantVel)
		}
		if !wakeup {
			t.Fatalf("expected momentum wakeup after coalesced continuous burst")
		}
	})
}

func TestScrollListNestedDiffViewBubblesAtBounds(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)

	lines := make([]string, 40)
	for i := range lines {
		lines[i] = "+nested diff line " + strconv.Itoa(i)
	}

	outer := newVerticalScrollList()
	outer.mode = scrollModeWayland
	inner := newVerticalScrollList()
	inner.mode = scrollModeWayland

	var router input.Router
	var ops op.Ops
	now := time.Unix(1_700_000_000, 0)
	vp := image.Pt(600, 500)

	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         now,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1.0, PxPerSp: 1.0},
			Constraints: layout.Exact(vp),
		}
		outer.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return DiffView{Lines: lines, List: &inner, MaxHeight: unit.Dp(200)}.Layout(gtx, th)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1200)}
				}),
			)
		})
		router.Frame(&ops)
	}

	render()
	if !inner.Position.BeforeEnd {
		t.Fatalf("expected inner DiffView to overflow its 200dp viewport")
	}

	// Scroll down over the DiffView (y=100): inner must scroll first while outer stays at 0.
	now = now.Add(120 * time.Millisecond)
	router.Queue(pointer.Event{
		Kind:     pointer.Scroll,
		Source:   pointer.Mouse,
		Position: f32.Pt(200, 100),
		Scroll:   f32.Pt(0, 20),
	})
	render()
	if inner.Position.First == 0 && inner.Position.Offset == 0 {
		t.Fatalf("inner DiffView did not scroll on initial scroll event")
	}
	if outer.Position.Offset != 0 {
		t.Fatalf("outer scrolled prematurely (%d) while inner still had room", outer.Position.Offset)
	}

	// Scroll inner all the way to its bottom bound.
	for i := 0; i < 60 && inner.Position.BeforeEnd; i++ {
		now = now.Add(120 * time.Millisecond)
		router.Queue(pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(200, 100),
			Scroll:   f32.Pt(0, 40),
		})
		render()
	}
	if inner.Position.BeforeEnd {
		t.Fatalf("inner DiffView failed to reach bottom bound")
	}
	outerBeforeOverflow := outer.Position.Offset

	// One more downward scroll over the DiffView MUST bubble to the outer ScrollList immediately.
	now = now.Add(120 * time.Millisecond)
	router.Queue(pointer.Event{
		Kind:     pointer.Scroll,
		Source:   pointer.Mouse,
		Position: f32.Pt(200, 100),
		Scroll:   f32.Pt(0, 30),
	})
	render()
	if outer.Position.Offset <= outerBeforeOverflow {
		t.Fatalf("scroll at inner bottom bound did not bubble to outer: outer=%d want > %d", outer.Position.Offset, outerBeforeOverflow)
	}
}

func TestScrollListVirtualizedMultiItemAndChildInteractiveWidgets(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, false)

	var router input.Router
	var ops op.Ops
	sl := newVerticalScrollList()
	sl.mode = scrollModeWayland
	now := time.Unix(1_700_000_000, 0)
	vp := image.Pt(600, 300)

	var btnClick widget.Clickable
	var toggle widget.Bool
	var check widget.Bool
	btnHits := 0
	toggleHits := 0
	checkHits := 0

	renderControls := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         now,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1.0, PxPerSp: 1.0},
			Constraints: layout.Exact(vp),
		}
		sl.Layout(gtx, 3, func(gtx layout.Context, i int) layout.Dimensions {
			switch i {
			case 0:
				if btnClick.Clicked(gtx) {
					btnHits++
				}
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, max(60, HardwareButton{Label: "Save", Variant: ButtonPrimary}.Layout(gtx, th, &btnClick).Size.Y))}
			case 1:
				if toggle.Update(gtx) {
					toggleHits++
				}
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, max(60, PillSwitch{}.Layout(gtx, th, &toggle).Size.Y))}
			default:
				if check.Update(gtx) {
					checkHits++
				}
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, max(60, Checkbox{Label: "Include"}.Layout(gtx, th, &check).Size.Y))}
			}
		})
		router.Frame(&ops)
	}

	renderControls()
	clickPt := func(pt f32.Point) {
		now = now.Add(20 * time.Millisecond)
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
		)
		renderControls()
	}

	clickPt(f32.Pt(25, 16))  // row 0: HardwareButton
	clickPt(f32.Pt(18, 72))  // row 1: PillSwitch
	clickPt(f32.Pt(10, 128)) // row 2: Checkbox

	if btnHits != 1 {
		t.Fatalf("HardwareButton inside ScrollList hits = %d, want 1", btnHits)
	}
	if toggleHits != 1 || !toggle.Value {
		t.Fatalf("PillSwitch inside ScrollList hits=%d value=%v, want 1/true", toggleHits, toggle.Value)
	}
	if checkHits != 1 || !check.Value {
		t.Fatalf("Checkbox inside ScrollList hits=%d value=%v, want 1/true", checkHits, check.Value)
	}

	// Verify 200-item virtualized list scrolls across item boundaries cleanly and back to 0.
	var vRouter input.Router
	var vOps op.Ops
	vList := newVerticalScrollList()
	vList.mode = scrollModeWayland
	const itemH = 40
	renderScrollListFrame(&vRouter, &vOps, &vList, now, 2.0, vp, 200, itemH)
	for i := 0; i < 10; i++ {
		now = now.Add(120 * time.Millisecond)
		vRouter.Queue(pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(200, 150),
			Scroll:   f32.Pt(0, 30),
		})
		renderScrollListFrame(&vRouter, &vOps, &vList, now, 2.0, vp, 200, itemH)
	}
	if vList.Position.First < 10 {
		t.Fatalf("virtualized list First = %d, want >= 10 after scrolling down", vList.Position.First)
	}
	totalDown := scrollTotalPx(vList.Position, itemH)
	if totalDown != 840 {
		t.Fatalf("virtualized list total scroll = %d, want 840 (10 * 30 * 2.8)", totalDown)
	}

	// Scroll back up past top bound -> clamps cleanly to First=0, Offset=0.
	for i := 0; i < 15; i++ {
		now = now.Add(120 * time.Millisecond)
		vRouter.Queue(pointer.Event{
			Kind:     pointer.Scroll,
			Source:   pointer.Mouse,
			Position: f32.Pt(200, 150),
			Scroll:   f32.Pt(0, -30),
		})
		renderScrollListFrame(&vRouter, &vOps, &vList, now, 2.0, vp, 200, itemH)
	}
	if vList.Position.First != 0 || vList.Position.Offset != 0 {
		t.Fatalf("virtualized list top clamp = %+v, want {First:0 Offset:0}", vList.Position)
	}
}

func TestScrollListConcurrentInstancesRaceFree(_ *testing.T) {
	var wg sync.WaitGroup
	modes := []scrollPlatformMode{scrollModeWayland, scrollModeX11, scrollModePassthrough}
	for g := 0; g < 6; g++ {
		mode := modes[g%len(modes)]
		wg.Add(1)
		go func(m scrollPlatformMode) {
			defer wg.Done()
			var router input.Router
			var ops op.Ops
			sl := newVerticalScrollList()
			sl.mode = m
			now := time.Unix(1_700_000_000, 0)
			vp := image.Pt(320, 240)
			renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 50, 32)
			for i := 0; i < 6; i++ {
				now = now.Add(16 * time.Millisecond)
				router.Queue(pointer.Event{
					Kind:     pointer.Scroll,
					Source:   pointer.Mouse,
					Position: f32.Pt(100, 100),
					Scroll:   f32.Pt(0, 12),
				})
				renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 50, 32)
			}
			for i := 0; i < 10; i++ {
				step := 16 * time.Millisecond
				if i == 0 {
					step = 35 * time.Millisecond
				}
				now = now.Add(step)
				renderScrollListFrame(&router, &ops, &sl, now, 2.0, vp, 50, 32)
			}
		}(mode)
	}
	wg.Wait()
}
