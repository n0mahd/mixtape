//go:build darwin

package nativeui

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// detectSystemDarkMode queries macOS AppleInterfaceStyle off the UI thread.
func detectSystemDarkMode(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(cctx, "defaults", "read", "-g", "AppleInterfaceStyle").Output()
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(string(out)), "Dark")
}
