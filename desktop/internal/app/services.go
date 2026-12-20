//go:build unix

package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	// LinuxHubUnit is the Linux systemd user unit for the local Mixtape Hub.
	LinuxHubUnit = "mixtape-hub.service"
	// MacosHubLabel is the macOS launchd label for the local Mixtape Hub.
	MacosHubLabel = "dev.mxtp.hub"
	// MacosHubPlist is the macOS launchd plist filename under ~/Library/LaunchAgents/.
	MacosHubPlist = "dev.mxtp.hub.plist"
)

// ServiceState mirrors desktop/src/services.rs ServiceState.
type ServiceState string

// Standard OS service states.
const (
	ServiceActive   ServiceState = "active"
	ServiceInactive ServiceState = "inactive"
	ServiceFailed   ServiceState = "failed"
	ServiceMissing  ServiceState = "missing"
	ServiceUnknown  ServiceState = "unknown"
)

// ServiceStateFromSystemctl parses `systemctl --user is-active` output.
func ServiceStateFromSystemctl(word string) ServiceState {
	switch strings.TrimSpace(word) {
	case "active", "activating", "reloading", "refreshing":
		return ServiceActive
	case "failed":
		return ServiceFailed
	case "inactive", "deactivating":
		return ServiceInactive
	default:
		return ServiceUnknown
	}
}

// ServiceStateFromLaunchctlPrint parses `launchctl print <domain>/<label>` output.
func ServiceStateFromLaunchctlPrint(out string) ServiceState {
	if strings.Contains(out, "state = running") {
		return ServiceActive
	}
	return ServiceInactive
}

// Services reports the state of mxtp's background jobs and optional local Hub service.
type Services struct {
	Timer   ServiceState `json:"timer"`
	Wake    ServiceState `json:"wake"`
	Hub     ServiceState `json:"hub"`
	Manager string       `json:"manager"`
}

// CheckHub checks whether the local Mixtape Hub service is installed and running.
func CheckHub(home string) ServiceState {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if runtime.GOOS == "darwin" {
		return checkLaunchd(ctx, home, MacosHubPlist, MacosHubLabel)
	}
	if runtime.GOOS == "linux" {
		return checkSystemd(ctx, systemdUnitsDir(home), LinuxHubUnit)
	}
	return ServiceUnknown
}

// CheckServices checks timer, wake, and hub user services without mutating anything.
func CheckServices(home string) Services {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return CheckServicesContext(ctx, home)
}

// CheckServicesContext checks timer, wake, and hub user services concurrently under ctx.
func CheckServicesContext(ctx context.Context, home string) Services {
	if runtime.GOOS == "darwin" {
		var svcs Services
		svcs.Manager = "launchd"
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			svcs.Timer = checkLaunchdOrLegacy(ctx, home, "mxtp.plist", "dev.mxtp.mxtp", "mixtaped.plist", "dev.mixtapeai.mixtaped")
		}()
		go func() {
			defer wg.Done()
			svcs.Wake = checkLaunchdOrLegacy(ctx, home, "mxtp-wake.plist", "dev.mxtp.mxtp-wake", "mixtaped-wake.plist", "dev.mixtapeai.mixtaped-wake")
		}()
		go func() {
			defer wg.Done()
			svcs.Hub = checkLaunchd(ctx, home, MacosHubPlist, MacosHubLabel)
		}()
		wg.Wait()
		return svcs
	}
	units := systemdUnitsDir(home)
	var svcs Services
	svcs.Manager = "systemd"
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		svcs.Timer = checkSystemdOrLegacy(ctx, units, "mxtp.timer", "mixtaped.timer")
	}()
	go func() {
		defer wg.Done()
		svcs.Wake = checkSystemdOrLegacy(ctx, units, "mxtp-wake.service", "mixtaped-wake.service")
	}()
	go func() {
		defer wg.Done()
		svcs.Hub = checkSystemd(ctx, units, LinuxHubUnit)
	}()
	wg.Wait()
	return svcs
}

func systemdUnitsDir(home string) string {
	cfgRoot := filepath.Join(home, ".config")
	if os.Getenv("HOME") == home {
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" && filepath.IsAbs(xdg) {
			cfgRoot = xdg
		}
	}
	return filepath.Join(cfgRoot, "systemd", "user")
}

func checkSystemdOrLegacy(ctx context.Context, units, current, legacy string) ServiceState {
	st := checkSystemd(ctx, units, current)
	if st == ServiceMissing {
		return checkSystemd(ctx, units, legacy)
	}
	return st
}

func checkLaunchdOrLegacy(ctx context.Context, home, plist, label, legacyPlist, legacyLabel string) ServiceState {
	st := checkLaunchd(ctx, home, plist, label)
	if st == ServiceMissing {
		return checkLaunchd(ctx, home, legacyPlist, legacyLabel)
	}
	return st
}

func checkSystemd(ctx context.Context, units, unit string) ServiceState {
	if _, err := os.Stat(filepath.Join(units, unit)); err != nil {
		return ServiceMissing
	}
	out, ok := OutputContext(ctx, "systemctl", []string{"--user", "is-active", unit})
	if !ok {
		return ServiceUnknown
	}
	return ServiceStateFromSystemctl(out)
}

func checkLaunchd(ctx context.Context, home, plist, label string) ServiceState {
	if _, err := os.Stat(filepath.Join(home, "Library", "LaunchAgents", plist)); err != nil {
		return ServiceMissing
	}
	uidOut, ok := OutputContext(ctx, "id", []string{"-u"})
	if !ok {
		return ServiceUnknown
	}
	uid := strings.TrimSpace(uidOut)
	for _, domain := range []string{"gui", "user"} {
		target := domain + "/" + uid + "/" + label
		if out, ok := OutputContext(ctx, "launchctl", []string{"print", target}); ok && ServiceStateFromLaunchctlPrint(out) == ServiceActive {
			return ServiceActive
		}
	}
	return ServiceInactive
}
