// Package policy implements Mixtape Desktop's pure security boundary, origin checks,
// untrusted-artifact path blocklist, User-Agent formatting, and pairing URI parsing.
package policy

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

//go:embed bridge.js
var bridgeScriptTemplate string

const (
	// BaseUserAgent ends with the token the hub's passkey.js (MixtapeDesktop/) and
	// mixtape.js (MixtapeDesktop/2+) look for.
	BaseUserAgent = "Mozilla/5.0 AppleWebKit/605.1.15 (KHTML, like Gecko) Safari/605.1.15 MixtapeDesktop/2"

	// ThisMachinePath is the same-origin hub route rendered natively inside the desktop webview.
	ThisMachinePath = "/_desktop/this-machine"

	// DefaultWindowWidth is the initial desktop OS window width in logical pixels.
	DefaultWindowWidth = 1100
	// DefaultWindowHeight is the initial desktop OS window height in logical pixels.
	DefaultWindowHeight = 760
	// MinWindowWidth is the minimum desktop OS window width in logical pixels.
	MinWindowWidth = 640
	// MinWindowHeight is the minimum desktop OS window height in logical pixels.
	MinWindowHeight = 520

	// GroundLightHex is the light-mode window ground background.
	GroundLightHex = "#F5F2EB"
	// GroundDarkHex is the dark-mode window ground background.
	GroundDarkHex = "#0D0C10"

	// StartupWMClass is the X11/Wayland desktop window class.
	StartupWMClass = "mixtape-desktop"

	maxClientIDLen = 32
	maxOpenPathLen = 256
)

// ErrSecurity indicates an origin, path, or IPC boundary refusal.
var ErrSecurity = errors.New("security policy denied request")

// PairInput holds a validated hub origin and one-time pairing code.
type PairInput struct {
	Hub  string `json:"hub"`
	Code string `json:"code"`
}

// SanitizeClientID validates a non-secret paired client_id for inclusion in the User-Agent token.
// Real hub client IDs are 16 lowercase hex chars; bounding at 32 prevents placing a 64-char token.
func SanitizeClientID(raw string) (string, bool) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > maxClientIDLen {
		return "", false
	}
	for i := range len(id) {
		b := id[i]
		isAlnum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !isAlnum && b != '-' && b != '_' {
			return "", false
		}
	}
	return id, true
}

// UserAgent builds the hub webview's User-Agent string, appending a sanitized
// MixtapeClient/<client_id> product token when known.
func UserAgent(clientID string) string {
	if id, ok := SanitizeClientID(clientID); ok {
		return BaseUserAgent + " MixtapeClient/" + id
	}
	return BaseUserAgent
}

// CanonicalOrigin returns the WHATWG-style ASCII tuple origin (scheme://host[:port])
// for http/https URLs, omitting default ports (:80 / :443).
func CanonicalOrigin(u *url.URL) (string, bool) {
	if u == nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", false
	}
	port := u.Port()
	if port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 {
			return "", false
		}
		if (scheme == "http" && p == 80) || (scheme == "https" && p == 443) {
			port = ""
		} else {
			port = strconv.FormatUint(p, 10)
		}
	}
	formattedHost := host
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		formattedHost = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + formattedHost + ":" + port, true
	}
	return scheme + "://" + formattedHost, true
}

// ParseOriginString parses an origin URL string and returns its canonical ASCII origin.
func ParseOriginString(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	return CanonicalOrigin(u)
}

// OnHub reports whether u matches the exact paired hub origin (scheme + host + port).
func OnHub(u *url.URL, expectedOrigin string) bool {
	got, ok := CanonicalOrigin(u)
	if !ok {
		return false
	}
	want, ok := ParseOriginString(expectedOrigin)
	if !ok {
		return false
	}
	return got == want
}

// IsThisMachine reports whether u is on the paired hub at /_desktop/this-machine.
func IsThisMachine(u *url.URL, expectedOrigin string) bool {
	return OnHub(u, expectedOrigin) && rawURLPath(u) == ThisMachinePath
}

// IsSetupPage reports whether u is a first-run passkey setup page (/setup/<token>) on expectedOrigin.
func IsSetupPage(u *url.URL, expectedOrigin string) bool {
	if !OnHub(u, expectedOrigin) {
		return false
	}
	p := rawURLPath(u)
	return strings.HasPrefix(p, "/setup/") && len(p) > len("/setup/")
}

// rawURLPath returns the un-decoded raw path when available so double-encoded escapes
// like /%2561/demo are inspected strictly by IsUntrustedArtifactPath.
func rawURLPath(u *url.URL) string {
	if u == nil {
		return ""
	}
	if u.RawPath != "" {
		return u.RawPath
	}
	return u.Path
}

func hexNibble(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

// percentDecodeStrict strictly percent-decodes input, returning ("", false) on malformed %
// escapes, NUL bytes, backslashes, or invalid UTF-8 so callers fail closed.
func percentDecodeStrict(input string) (string, bool) {
	out := make([]byte, 0, len(input))
	for i := 0; i < len(input); {
		b := input[i]
		if b == 0 || b == '\\' {
			return "", false
		}
		if b == '%' {
			if i+2 >= len(input) {
				return "", false
			}
			hi, ok1 := hexNibble(input[i+1])
			lo, ok2 := hexNibble(input[i+2])
			if !ok1 || !ok2 {
				return "", false
			}
			decoded := (hi << 4) | lo
			if decoded == 0 || decoded == '\\' {
				return "", false
			}
			out = append(out, decoded)
			i += 3
		} else {
			out = append(out, b)
			i++
		}
	}
	if !utf8.Valid(out) {
		return "", false
	}
	return string(out), true
}

// IsUntrustedArtifactPath returns true for user/agent-authored artifact and preview serving
// paths (/a, /a/..., /s, /s/..., /board/preview, /board/preview/...) including percent-encoded,
// double percent-encoded, uppercase, repeated-slash, or malformed/dot-segment variants.
// Fails closed on invalid percent-encoding, NUL, backslash, remaining %, or dot segments.
// Exact parity with is_untrusted_artifact_path in desktop/src/hub_window.rs.
func IsUntrustedArtifactPath(path string) bool {
	raw := path
	if idx := strings.IndexAny(raw, "?#"); idx != -1 {
		raw = raw[:idx]
	}
	if strings.ContainsRune(raw, 0) || strings.ContainsRune(raw, '\\') {
		return true
	}
	current := raw
	for range 2 {
		next, ok := percentDecodeStrict(current)
		if !ok {
			return true
		}
		if next == current {
			break
		}
		current = next
	}
	if strings.ContainsRune(current, 0) || strings.ContainsRune(current, '\\') || strings.ContainsRune(current, '%') {
		return true
	}

	var segments []string
	for seg := range strings.SplitSeq(current, "/") {
		if seg == "" {
			continue
		}
		if seg == "." || seg == ".." {
			return true
		}
		segments = append(segments, asciiLower(seg))
	}
	if len(segments) == 0 {
		return false
	}
	switch segments[0] {
	case "a", "s":
		return true
	case "board":
		return len(segments) >= 2 && segments[1] == "preview"
	default:
		return false
	}
}

func asciiLower(s string) string {
	b := make([]byte, len(s))
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b)
}

// VerifyIPCOrigin checks that rawURL is on the exact paired expectedOrigin and NOT an
// untrusted artifact/preview path. Returns the canonical expected origin on success.
func VerifyIPCOrigin(rawURL, expectedOrigin string) (string, error) {
	if strings.TrimSpace(expectedOrigin) == "" {
		return "", fmt.Errorf("%w: no paired hub origin is active", ErrSecurity)
	}
	if strings.ContainsRune(rawURL, 0) || strings.ContainsRune(rawURL, '\\') {
		return "", fmt.Errorf("%w: invalid characters in webview URL", ErrSecurity)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("%w: invalid webview URL", ErrSecurity)
	}
	if !OnHub(u, expectedOrigin) {
		return "", fmt.Errorf("%w: webview origin does not match the paired hub", ErrSecurity)
	}
	// Check BOTH raw path and raw URL path slice (in case url.Parse normalized % escapes).
	pathToCheck := extractRawPathFromURLString(rawURL)
	if pathToCheck == "" {
		pathToCheck = rawURLPath(u)
	}
	if IsUntrustedArtifactPath(pathToCheck) || IsUntrustedArtifactPath(rawURLPath(u)) {
		return "", fmt.Errorf("%w: desktop IPC is disabled on artifact or preview pages", ErrSecurity)
	}
	canonical, _ := ParseOriginString(expectedOrigin)
	return canonical, nil
}

// extractRawPathFromURLString pulls the exact raw path portion after scheme://authority
// before ? or #, preserving raw percent escapes and double slashes verbatim.
func extractRawPathFromURLString(rawURL string) string {
	schemeEnd := strings.Index(rawURL, "://")
	if schemeEnd == -1 {
		return ""
	}
	rest := rawURL[schemeEnd+3:]
	pathStart := strings.IndexAny(rest, "/?#")
	if pathStart == -1 {
		return "/"
	}
	if rest[pathStart] != '/' {
		return "/"
	}
	p := rest[pathStart:]
	if end := strings.IndexAny(p, "?#"); end != -1 {
		p = p[:end]
	}
	return p
}

// VerifyThisMachineOrigin restricts /_desktop/this-machine dashboard IPC strictly to the
// exact paired hub origin at /_desktop/this-machine.
func VerifyThisMachineOrigin(rawURL, expectedOrigin string) error {
	if _, err := VerifyIPCOrigin(rawURL, expectedOrigin); err != nil {
		return err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: invalid webview URL", ErrSecurity)
	}
	if extractRawPathFromURLString(rawURL) != ThisMachinePath || rawURLPath(u) != ThisMachinePath {
		return fmt.Errorf("%w: this-machine IPC is restricted to %s", ErrSecurity, ThisMachinePath)
	}
	return nil
}

// VerifyUpdateStatusOrigin checks origin and artifact-path policy for read-only update status IPC.
func VerifyUpdateStatusOrigin(rawURL, expectedOrigin string) error {
	_, err := VerifyIPCOrigin(rawURL, expectedOrigin)
	return err
}

// VerifyUpdateActionOrigin checks origin and artifact-path policy for desktop self-updater actions.
func VerifyUpdateActionOrigin(rawURL, expectedOrigin string) error {
	_, err := VerifyIPCOrigin(rawURL, expectedOrigin)
	return err
}

// VerifyLinuxHelperOrigin restricts install_linux_passkey_helper to /_desktop/this-machine or /settings.
func VerifyLinuxHelperOrigin(rawURL, expectedOrigin string) error {
	if _, err := VerifyIPCOrigin(rawURL, expectedOrigin); err != nil {
		return err
	}
	p := extractRawPathFromURLString(rawURL)
	if p != ThisMachinePath && p != "/settings" {
		return fmt.Errorf("%w: linux passkey helper IPC is restricted to %s and /settings", ErrSecurity, ThisMachinePath)
	}
	return nil
}

// VerifyMethodOrigin enforces the method-specific origin and path policy fail-closed.
func VerifyMethodOrigin(method, rawURL, expectedOrigin string) error {
	switch method {
	case "get_status",
		"sync_now",
		"cli_status",
		"set_cookie_consent",
		"sync_cookies_now",
		"launch_cookie_browser",
		"set_t3_overlay",
		"set_herdr_overlay",
		"set_board_remote_actions",
		"apply_app_theme",
		"remove_app_theme",
		"connect_local_hub":
		return VerifyThisMachineOrigin(rawURL, expectedOrigin)
	case "get_update_status":
		return VerifyUpdateStatusOrigin(rawURL, expectedOrigin)
	case "check_for_updates", "install_app_update", "restart_to_update":
		return VerifyUpdateActionOrigin(rawURL, expectedOrigin)
	case "passkey_status", "passkey_create", "passkey_get":
		_, err := VerifyIPCOrigin(rawURL, expectedOrigin)
		return err
	case "install_linux_passkey_helper":
		return VerifyLinuxHelperOrigin(rawURL, expectedOrigin)
	default:
		return fmt.Errorf("%w: unknown IPC method %q", ErrSecurity, method)
	}
}

// ValidateOpenPath validates a relative hub path (such as / or /skills) for control sockets and CLI flags.
func ValidateOpenPath(path string) (string, error) {
	if path == "" || len(path) > maxOpenPathLen {
		return "", errors.New("invalid path length")
	}
	if !strings.HasPrefix(path, "/") {
		return "", errors.New("path must start with /")
	}
	if strings.Contains(path, "//") || strings.Contains(path, "..") || strings.Contains(path, "\\") {
		return "", errors.New("path contains disallowed sequence")
	}
	for i := range len(path) {
		b := path[i]
		isAlnum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !isAlnum && b != '/' && b != '-' && b != '_' {
			return "", errors.New("path contains disallowed character")
		}
	}
	return path, nil
}

// HubPathURL validates an in-app hub path and resolves it strictly against origin.
func HubPathURL(origin, path string) (*url.URL, error) {
	validPath, err := ValidateOpenPath(path)
	if err != nil {
		return nil, errors.New("invalid hub path")
	}
	canonicalOrigin, ok := ParseOriginString(origin)
	if !ok {
		return nil, errors.New("invalid hub address")
	}
	u, err := url.Parse(canonicalOrigin + validPath)
	if err != nil || !OnHub(u, canonicalOrigin) {
		return nil, errors.New("invalid hub path")
	}
	return u, nil
}

// HubOrigin validates a paired hub origin string (https://host[:port], or http://localhost[:port]
// / http://127.0.0.1[:port] for local hubs) matching desktop/src/pairing.rs.
func HubOrigin(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	var scheme, rest string
	switch {
	case strings.HasPrefix(text, "https://"):
		scheme = "https"
		rest = strings.TrimPrefix(text, "https://")
	case strings.HasPrefix(text, "http://"):
		scheme = "http"
		rest = strings.TrimPrefix(text, "http://")
	default:
		return "", errors.New("hub address must start with https://")
	}
	rest = strings.TrimSuffix(rest, "/")
	if strings.ContainsAny(rest, "/?#@") {
		return "", errors.New("hub address must not contain path, query, fragment, or userinfo")
	}
	host := rest
	var port string
	if idx := strings.LastIndex(rest, ":"); idx != -1 {
		host = rest[:idx]
		port = rest[idx+1:]
	}
	if host == "" || len(host) > 253 {
		return "", fmt.Errorf("%q is not a valid host name", host)
	}
	for label := range strings.SplitSeq(host, ".") {
		if !isValidHostLabel(label) {
			return "", fmt.Errorf("%q is not a valid host name", host)
		}
	}
	hostLower := asciiLower(host)
	if scheme == "http" && hostLower != "localhost" && hostLower != "127.0.0.1" {
		return "", errors.New("remote hubs must use https:// (only localhost may use http://)")
	}
	if port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 || len(port) > 5 {
			return "", fmt.Errorf("%q is not a valid port", port)
		}
		return fmt.Sprintf("%s://%s:%d", scheme, hostLower, p), nil
	}
	return fmt.Sprintf("%s://%s", scheme, hostLower), nil
}

func isValidHostLabel(l string) bool {
	if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
		return false
	}
	for i := range len(l) {
		b := l[i]
		isAlnum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !isAlnum && b != '-' {
			return false
		}
	}
	return true
}

// PairingCode validates a one-time pairing code matching desktop/src/pairing.rs.
func PairingCode(raw string) (string, error) {
	code := strings.TrimSpace(raw)
	if strings.HasPrefix(code, "-") {
		return "", errors.New("pairing code cannot start with a dash")
	}
	if len(code) > 64 {
		return "", errors.New("pairing code is too long")
	}
	alnum := 0
	for i := range len(code) {
		b := code[i]
		isAlnum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if isAlnum {
			alnum++
			continue
		}
		if b != '-' && b != ' ' {
			return "", errors.New("pairing code uses only letters, digits, dashes, and spaces")
		}
	}
	if alnum < 4 || alnum > 32 {
		return "", errors.New("pairing code has invalid length")
	}
	return strings.ToUpper(code), nil
}

// ParsePairURI parses and validates a mixtape://pair?hub=<url>&code=<code> deep link.
func ParsePairURI(raw string) (PairInput, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 512 {
		return PairInput{}, errors.New("invalid mixtape://pair URI length")
	}
	for i := range len(trimmed) {
		b := trimmed[i]
		if b <= 0x20 || b == 0x7f {
			return PairInput{}, errors.New("pairing link contains whitespace or control characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return PairInput{}, errors.New("invalid mixtape://pair URI")
	}
	if !strings.EqualFold(u.Scheme, "mixtape") || u.Hostname() != "pair" {
		return PairInput{}, errors.New("pairing link must start with mixtape://pair")
	}
	if (u.Path != "" && u.Path != "/") || u.User != nil || u.Fragment != "" || u.Port() != "" {
		return PairInput{}, errors.New("pairing link has unexpected path, port, userinfo, or fragment")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return PairInput{}, errors.New("malformed pairing link query")
	}
	hubs := q["hub"]
	codes := q["code"]
	if len(hubs) != 1 || len(codes) != 1 {
		return PairInput{}, errors.New("pairing link must specify exactly one hub and one code")
	}
	hub, err := HubOrigin(hubs[0])
	if err != nil {
		return PairInput{}, err
	}
	code, err := PairingCode(codes[0])
	if err != nil {
		return PairInput{}, err
	}
	return PairInput{Hub: hub, Code: code}, nil
}

// BuildInitScript constructs the top-frame origin-checked initialization script injected
// into the hub webview, closing over a per-window 256-bit bridgeNonce inside the IIFE.
func BuildInitScript(hubOrigin, backendName, credBackend, bridgeNonce string) string {
	originJS, err := json.Marshal(hubOrigin)
	if err != nil {
		originJS = []byte(`""`)
	}
	if backendName == "" {
		backendName = "encrypted-vault"
	}
	backendJS, err := json.Marshal(backendName)
	if err != nil {
		backendJS = []byte(`"encrypted-vault"`)
	}
	credJS := "null"
	if credBackend != "" {
		if b, marshalErr := json.Marshal(credBackend); marshalErr == nil {
			credJS = string(b)
		}
	}
	nonceJS, err := json.Marshal(bridgeNonce)
	if err != nil {
		nonceJS = []byte(`""`)
	}
	s := strings.ReplaceAll(bridgeScriptTemplate, "__CREDENTIAL_BACKEND__", credJS)
	s = strings.ReplaceAll(s, "__BACKEND_NAME__", string(backendJS))
	s = strings.ReplaceAll(s, "__HUB_ORIGIN__", string(originJS))
	s = strings.ReplaceAll(s, "__BRIDGE_NONCE__", string(nonceJS))
	return s
}
