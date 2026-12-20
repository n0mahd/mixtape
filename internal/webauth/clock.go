package webauth

import (
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var testClockEnabled atomic.Bool

// EnableTestClockForOrigin enables the local-only test clock offset file
// (`MIXTAPE_CLOCK_FILE`, matching Rust's `e2e/lib/clock-shim.c`) ONLY when
// origin is a local loopback HTTP origin (`http://localhost:<port>`).
// Production HTTPS hubs never honor `MIXTAPE_CLOCK_FILE`.
func EnableTestClockForOrigin(origin string) {
	if IsLocalHTTPOrigin(origin) {
		testClockEnabled.Store(true)
	}
}

// TestClockActive reports whether a local HTTP test clock offset file is
// configured for this process.
func TestClockActive() bool {
	return testClockEnabled.Load() && strings.TrimSpace(os.Getenv("MIXTAPE_CLOCK_FILE")) != ""
}

func testClockOffset() time.Duration {
	if !testClockEnabled.Load() {
		return 0
	}
	p := strings.TrimSpace(os.Getenv("MIXTAPE_CLOCK_FILE"))
	if p == "" {
		return 0
	}
	raw, err := os.ReadFile(p) // #nosec G304,G703 -- strictly gated to local http://localhost test hubs
	if err != nil {
		return 0
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return time.Duration(secs) * time.Second
}

// Now returns the current wall time, applying the local test clock offset when
// active on a loopback http://localhost test hub.
func Now() time.Time {
	now := time.Now()
	if off := testClockOffset(); off != 0 {
		return now.Add(off)
	}
	return now
}

// NowUnix returns the current Unix timestamp in seconds using Now().
func NowUnix() uint64 {
	n := Now().Unix()
	if n < 0 {
		return 0
	}
	return uint64(n)
}
