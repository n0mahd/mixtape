package nativeui

import (
	"context"
	"errors"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
)

// ErrUnsafeExternalURL is returned when an external link fails strict http/https validation.
var ErrUnsafeExternalURL = errors.New("nativeui: unsafe external URL")

// ValidateExternalURL strictly validates that raw is an http:// or https:// URL
// with a non-empty host, no ASCII control characters, no backslashes, and no userinfo.
// Refuses javascript:, file:, data:, vbscript:, and protocol-relative URLs.
func ValidateExternalURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 4096 {
		return "", false
	}
	for i := 0; i < len(trimmed); i++ {
		b := trimmed[i]
		if b <= 0x20 || b == 0x7f || b == '\\' {
			return "", false
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	if u.User != nil {
		return "", false
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, " \t\\") {
		return "", false
	}
	return u.String(), true
}

// OpenExternalURL validates raw via ValidateExternalURL and launches it in the OS
// default browser without waiting for the browser to exit.
func OpenExternalURL(raw string) error {
	clean, ok := ValidateExternalURL(raw)
	if !ok {
		return ErrUnsafeExternalURL
	}
	var cmd *exec.Cmd
	ctx := context.Background()
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", clean) // #nosec G204 -- validated http/https URL
	case "windows":
		cmd = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", clean) // #nosec G204 -- validated http/https URL
	default:
		cmd = exec.CommandContext(ctx, "xdg-open", clean) // #nosec G204 -- validated http/https URL
	}
	return cmd.Start()
}
