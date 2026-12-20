//go:build unix

package overlay

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestInstallEnsureAndStopOverlayServiceWith(t *testing.T) {
	home := t.TempDir()
	var calls []string
	runner := func(_ context.Context, program string, args ...string) (int, string, string, error) {
		calls = append(calls, program+" "+strings.Join(args, " "))
		if program == "id" {
			return 0, "1000", "", nil
		}
		if program == "systemctl" && len(args) >= 2 && args[1] == "is-active" {
			return 3, "inactive", "", nil
		}
		return 0, "", "", nil
	}

	if err := InstallAndStartServiceWith(context.Background(), home, runner); err != nil {
		t.Fatalf("InstallAndStartServiceWith failed: %v", err)
	}

	var unitPath string
	if runtime.GOOS == "darwin" {
		unitPath = LaunchdPlistPath(home)
	} else {
		unitPath = SystemdUnitPath(home)
	}
	raw, err := os.ReadFile(unitPath) // #nosec G304 -- test temp-dir unit path
	if err != nil {
		t.Fatalf("expected service file at %s: %v", unitPath, err)
	}
	if !strings.Contains(string(raw), "t3-overlay") {
		t.Fatalf("service file missing t3-overlay invocation: %s", string(raw))
	}

	// EnsureSharedServiceRunningWith(restartIfActive=false) leaves active service undisturbed.
	calls = nil
	activeRunner := func(_ context.Context, program string, args ...string) (int, string, string, error) {
		calls = append(calls, program+" "+strings.Join(args, " "))
		if program == "id" {
			return 0, "1000", "", nil
		}
		if program == "launchctl" && len(args) > 0 && args[0] == "print" {
			return 0, "state = running", "", nil
		}
		if program == "systemctl" && len(args) >= 2 && args[1] == "is-active" {
			return 0, "active", "", nil
		}
		return 0, "", "", nil
	}
	if err := EnsureSharedServiceRunningWith(context.Background(), home, false, activeRunner); err != nil {
		t.Fatalf("EnsureSharedServiceRunningWith failed: %v", err)
	}
	for _, c := range calls {
		if strings.Contains(c, "restart") || strings.Contains(c, "bootstrap") || strings.Contains(c, "enable") {
			t.Fatalf("expected active shared service to remain undisturbed, got call %q", c)
		}
	}

	// StopAndRemoveServiceWith removes the unit/plist file.
	if err := StopAndRemoveServiceWith(context.Background(), home, runner); err != nil {
		t.Fatalf("StopAndRemoveServiceWith failed: %v", err)
	}
	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Fatalf("expected service file %s to be removed, stat err=%v", unitPath, err)
	}
}
