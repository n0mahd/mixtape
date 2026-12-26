package nativeui

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"gioui.org/gpu/headless"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

func TestFontsLoadAndShape(t *testing.T) {
	col, err := FontCollection()
	if err != nil {
		t.Fatalf("FontCollection failed: %v", err)
	}
	if len(col) < 8 {
		t.Fatalf("expected >= 8 registered font faces, got %d", len(col))
	}
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper failed: %v", err)
	}
	if shaper == nil {
		t.Fatal("NewShaper returned nil")
	}
}

func TestRenderTactileStudioProofs(t *testing.T) {
	const (
		width  = 1280
		height = 800
	)
	outDir := "/tmp/t-177-proof"
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", outDir, err)
	}

	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}

	win, err := headless.NewWindow(width, height)
	if err != nil {
		t.Fatalf("headless.NewWindow: %v", err)
	}
	defer win.Release()

	cases := []struct {
		file   string
		screen DemoScreen
		dark   bool
	}{
		{file: "home-dark.png", screen: ScreenHome, dark: true},
		{file: "home-light.png", screen: ScreenHome, dark: false},
		{file: "board-dark.png", screen: ScreenBoard, dark: true},
		{file: "board-light.png", screen: ScreenBoard, dark: false},
		{file: "skills-editor-dark.png", screen: ScreenSkillsEditor, dark: true},
		{file: "signin-dark.png", screen: ScreenSignIn, dark: true},
	}

	var ops op.Ops
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	for _, tc := range cases {
		th := NewTheme(shaper, tc.dark)
		app := NewDemoApp(tc.dark)
		app.Screen = tc.screen

		// Run two frames so editors/lists settle their layout state cleanly.
		for frame := 0; frame < 2; frame++ {
			ops.Reset()
			gtx := layout.Context{
				Ops: &ops,
				Now: time.Now(),
				Metric: unit.Metric{
					PxPerDp: 1,
					PxPerSp: 1,
				},
				Constraints: layout.Exact(image.Pt(width, height)),
			}
			app.Layout(gtx, th)
			if err := win.Frame(&ops); err != nil {
				t.Fatalf("win.Frame(%s): %v", tc.file, err)
			}
		}

		if err := win.Screenshot(img); err != nil {
			t.Fatalf("win.Screenshot(%s): %v", tc.file, err)
		}

		dst := filepath.Join(outDir, tc.file)
		f, err := os.Create(dst)
		if err != nil {
			t.Fatalf("create %s: %v", dst, err)
		}
		if err := png.Encode(f, img); err != nil {
			_ = f.Close()
			t.Fatalf("encode %s: %v", dst, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close %s: %v", dst, err)
		}
		t.Logf("rendered %s (%dx%d)", dst, width, height)
	}
}

func TestHeadlessMemoryFootprint(t *testing.T) {
	const (
		width  = 1280
		height = 800
		cycles = 200
	)
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	win, err := headless.NewWindow(width, height)
	if err != nil {
		t.Fatalf("headless.NewWindow: %v", err)
	}
	defer win.Release()

	darkTheme := NewTheme(shaper, true)
	lightTheme := NewTheme(shaper, false)
	app := NewDemoApp(true)
	screens := []DemoScreen{ScreenHome, ScreenBoard, ScreenSkillsEditor, ScreenSignIn}

	var ops op.Ops
	renderOnce := func(i int) {
		ops.Reset()
		app.Screen = screens[i%len(screens)]
		th := darkTheme
		if i%2 == 1 {
			th = lightTheme
		}
		gtx := layout.Context{
			Ops: &ops,
			Now: time.Now(),
			Metric: unit.Metric{
				PxPerDp: 1,
				PxPerSp: 1,
			},
			Constraints: layout.Exact(image.Pt(width, height)),
		}
		app.Layout(gtx, th)
		if err := win.Frame(&ops); err != nil {
			t.Fatalf("win.Frame(%d): %v", i, err)
		}
	}

	// Warm up caches & GPU pipelines.
	for i := 0; i < 20; i++ {
		renderOnce(i)
	}
	runtime.GC()
	debug.FreeOSMemory()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	for i := 0; i < cycles; i++ {
		renderOnce(i)
	}
	runtime.GC()
	debug.FreeOSMemory()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	heapBeforeMiB := float64(before.HeapAlloc) / (1024 * 1024)
	heapAfterMiB := float64(after.HeapAlloc) / (1024 * 1024)
	heapDeltaMiB := heapAfterMiB - heapBeforeMiB
	t.Logf("200-frame headless memory: HeapAlloc %.2f MiB -> %.2f MiB (delta %+.2f MiB), HeapInuse %.2f MiB, Sys %.2f MiB",
		heapBeforeMiB, heapAfterMiB, heapDeltaMiB,
		float64(after.HeapInuse)/(1024*1024),
		float64(after.Sys)/(1024*1024),
	)

	if heapDeltaMiB > 4.0 {
		t.Fatalf("possible heap leak across %d frames: HeapAlloc grew by %.2f MiB", cycles, heapDeltaMiB)
	}
	if float64(after.HeapInuse)/(1024*1024) >= 48.0 {
		t.Fatalf("Go HeapInuse %.2f MiB exceeded 48 MiB budget", float64(after.HeapInuse)/(1024*1024))
	}

	if pssMiB, llvmMiB, ok := readLinuxPSSBreakdown(); ok {
		appPSS := pssMiB - llvmMiB
		t.Logf("Linux PSS: total %.2f MiB (software GL/LLVM driver libs %.2f MiB, app+Gio %.2f MiB, race=%v)", pssMiB, llvmMiB, appPSS, raceDetectorEnabled)
		if !raceDetectorEnabled && appPSS >= 100.0 {
			t.Fatalf("headless app+Gio PSS %.2f MiB exceeded 100 MiB budget", appPSS)
		}
	}
}

func readLinuxPSSBreakdown() (totalMiB, driverMiB float64, ok bool) {
	raw, err := os.ReadFile("/proc/self/smaps")
	if err != nil {
		rawRollup, err2 := os.ReadFile("/proc/self/smaps_rollup")
		if err2 != nil {
			return 0, 0, false
		}
		for _, line := range strings.Split(string(rawRollup), "\n") {
			if strings.HasPrefix(line, "Pss:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
						return kb / 1024.0, 0, true
					}
				}
			}
		}
		return 0, 0, false
	}

	var totalKB, driverKB float64
	inDriver := false
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "-") && strings.Contains(line, ":") && !strings.HasPrefix(line, "Pss:") {
			inDriver = strings.Contains(line, "libLLVM") ||
				strings.Contains(line, "libgallium") ||
				strings.Contains(line, "libmesa") ||
				strings.Contains(line, "swrast") ||
				strings.Contains(line, "dri/")
			continue
		}
		if strings.HasPrefix(line, "Pss:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
					totalKB += kb
					if inDriver {
						driverKB += kb
					}
				}
			}
		}
	}
	return totalKB / 1024.0, driverKB / 1024.0, true
}
