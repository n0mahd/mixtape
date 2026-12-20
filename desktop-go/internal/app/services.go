//go:build unix

package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	if runtime.GOOS == "darwin" {
		return checkLaunchd(home, MacosHubPlist, MacosHubLabel)
	}
	if runtime.GOOS == "linux" {
		return checkSystemd(systemdUnitsDir(home), LinuxHubUnit)
	}
	return ServiceUnknown
}

// CheckServices checks timer, wake, and hub user services without mutating anything.
func CheckServices(home string) Services {
	if runtime.GOOS == "darwin" {
		return Services{
			Timer:   checkLaunchdOrLegacy(home, "mxtp.plist", "dev.mxtp.mxtp", "mixtaped.plist", "dev.mixtapeai.mixtaped"),
			Wake:    checkLaunchdOrLegacy(home, "mxtp-wake.plist", "dev.mxtp.mxtp-wake", "mixtaped-wake.plist", "dev.mixtapeai.mixtaped-wake"),
			Hub:     checkLaunchd(home, MacosHubPlist, MacosHubLabel),
			Manager: "launchd",
		}
	}
	units := systemdUnitsDir(home)
	return Services{
		Timer:   checkSystemdOrLegacy(units, "mxtp.timer", "mixtaped.timer"),
		Wake:    checkSystemdOrLegacy(units, "mxtp-wake.service", "mixtaped-wake.service"),
		Hub:     checkSystemd(units, LinuxHubUnit),
		Manager: "systemd",
	}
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

func checkSystemdOrLegacy(units, current, legacy string) ServiceState {
	st := checkSystemd(units, current)
	if st == ServiceMissing {
		return checkSystemd(units, legacy)
	}
	return st
}

func checkLaunchdOrLegacy(home, plist, label, legacyPlist, legacyLabel string) ServiceState {
	st := checkLaunchd(home, plist, label)
	if st == ServiceMissing {
		return checkLaunchd(home, legacyPlist, legacyLabel)
	}
	return st
}

func checkSystemd(units, unit string) ServiceState {
	if _, err := os.Stat(filepath.Join(units, unit)); err != nil {
		return ServiceMissing
	}
	out, ok := Output("systemctl", []string{"--user", "is-active", unit})
	if !ok {
		return ServiceUnknown
	}
	return ServiceStateFromSystemctl(out)
}

func checkLaunchd(home, plist, label string) ServiceState {
	if _, err := os.Stat(filepath.Join(home, "Library", "LaunchAgents", plist)); err != nil {
		return ServiceMissing
	}
	uidOut, ok := Output("id", []string{"-u"})
	if !ok {
		return ServiceUnknown
	}
	uid := strings.TrimSpace(uidOut)
	for _, domain := range []string{"gui", "user"} {
		target := domain + "/" + uid + "/" + label
		if out, ok := Output("launchctl", []string{"print", target}); ok && ServiceStateFromLaunchctlPrint(out) == ServiceActive {
			return ServiceActive
		}
	}
	return ServiceInactive
}
