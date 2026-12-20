// Package client implements the Mixtape client engine, sync pass, daemon,
// SSE wake listener, stdio-to-HTTP MCP proxy, self-updater, Dreaming runner,
// Hub admin CLI, and Local Mixtape web UI.
package client

import (
	"fmt"
	"os"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// Version is stamped at build time via:
//
//	-ldflags "-X github.com/n0mahd/mixtape/internal/client.Version=0.1.4"
//
// When unset at build time, CurrentVersion checks MIXTAPE_VERSION and falls
// back to DefaultVersion.
var Version = ""

// DefaultVersion is the fallback SemVer 2.0 version when Version is unstamped.
const DefaultVersion = "0.1.0"

// CurrentVersion returns the resolved SemVer 2.0 display version string
// (with any leading "v"/"V" stripped).
func CurrentVersion() string {
	if Version != "" {
		return kernel.ResolveVersion(Version, DefaultVersion)
	}
	if env := os.Getenv("MIXTAPE_VERSION"); env != "" {
		return kernel.ResolveVersion(env, DefaultVersion)
	}
	return DefaultVersion
}

// FormatVersion returns the canonical `mxtp --version` output string ("mxtp <version>").
func FormatVersion() string {
	return fmt.Sprintf("mxtp %s", CurrentVersion())
}

// UserAgent returns the HTTP User-Agent header sent to the Hub.
func UserAgent() string {
	return "mxtp/" + CurrentVersion()
}
