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

//go:embed local_bridge.js
var localBridgeScriptTemplate string

//go:embed main_bridge.js
var mainBridgeScriptTemplate string

// WindowMode identifies which isolated WebView mode is running.
type WindowMode string

const (
	// ModeHub runs the paired Hub pages (or local Hub /setup/<token> enrollment).
	ModeHub WindowMode = "hub"
	// ModeMain runs the embedded local unpaired onboarding / offline fallback UI.
	ModeMain WindowMode = "main"
	// ModePasskeyPrompt runs the isolated local Tier B unlock PIN modal.
	ModePasskeyPrompt WindowMode = "passkey-prompt"
)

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

// ValidateLocalOrigin strictly validates a loopback local-mode origin of the form
// http://127.0.0.1:<nonzero-port> with no path, query, fragment, or userinfo.
func ValidateLocalOrigin(raw string) (string, error) {
	const prefix = "http://127.0.0.1:"
	if !strings.HasPrefix(raw, prefix) {
		return "", errors.New("local origin must be http://127.0.0.1:<port>")
	}
	portStr := raw[len(prefix):]
	if portStr == "" || len(portStr) > 5 {
		return "", errors.New("local origin port is missing or invalid")
	}
	for i := range len(portStr) {
		if portStr[i] < '0' || portStr[i] > '9' {
			return "", errors.New("local origin must contain only a numeric port with no path, query, or fragment")
		}
	}
	p, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || p == 0 || strconv.FormatUint(p, 10) != portStr {
		return "", errors.New("local origin port must be a canonical non-zero 16-bit port")
	}
	return fmt.Sprintf("http://127.0.0.1:%d", p), nil
}

// ValidateLocalBase strictly validates a capability path prefix of the form /<64-lowercase-hex>.
func ValidateLocalBase(raw string) (string, error) {
	if len(raw) != 65 || raw[0] != '/' {
		return "", errors.New("local base must be /<64-lowercase-hex>")
	}
	for i := 1; i < len(raw); i++ {
		b := raw[i]
		isHex := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f')
		if !isHex {
			return "", errors.New("local base must contain exactly 64 lowercase hex characters")
		}
	}
	return raw, nil
}

// hasSafeRelativePath checks that a relative suffix after LocalBase/ArtifactBase has no
// NUL, backslash, invalid/double percent-encoding, or dot traversal segments.
func hasSafeRelativePath(rest string) bool {
	if rest == "" || rest == "/" {
		return true
	}
	if strings.ContainsRune(rest, 0) || strings.ContainsRune(rest, '\\') {
		return false
	}
	current := rest
	for range 2 {
		next, ok := percentDecodeStrict(current)
		if !ok {
			return false
		}
		if next == current {
			break
		}
		current = next
	}
	if strings.ContainsRune(current, 0) || strings.ContainsRune(current, '\\') || strings.ContainsRune(current, '%') {
		return false
	}
	for seg := range strings.SplitSeq(current, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func matchesOriginAndBase(u *url.URL, origin, base string) bool {
	if u == nil || u.User != nil {
		return false
	}
	validOrigin, err := ValidateLocalOrigin(origin)
	if err != nil {
		return false
	}
	validBase, err := ValidateLocalBase(base)
	if err != nil {
		return false
	}
	if !OnHub(u, validOrigin) {
		return false
	}
	rawP := rawURLPath(u)
	if rawP != validBase && !strings.HasPrefix(rawP, validBase+"/") {
		return false
	}
	if u.Path != validBase && !strings.HasPrefix(u.Path, validBase+"/") {
		return false
	}
	return hasSafeRelativePath(strings.TrimPrefix(rawP, validBase)) &&
		hasSafeRelativePath(strings.TrimPrefix(u.Path, validBase))
}

// OnLocal reports whether u is strictly on localOrigin under localBase (no traversal or escapes).
func OnLocal(u *url.URL, localOrigin, localBase string) bool {
	return matchesOriginAndBase(u, localOrigin, localBase)
}

// OnArtifact reports whether u is strictly on artifactOrigin under artifactBase (no traversal or escapes).
func OnArtifact(u *url.URL, artifactOrigin, artifactBase string) bool {
	return matchesOriginAndBase(u, artifactOrigin, artifactBase)
}

// IsLocalThisMachine reports whether u is on localOrigin at localBase + /_desktop/this-machine.
func IsLocalThisMachine(u *url.URL, localOrigin, localBase string) bool {
	if !OnLocal(u, localOrigin, localBase) {
		return false
	}
	validBase, err := ValidateLocalBase(localBase)
	if err != nil {
		return false
	}
	want := validBase + ThisMachinePath
	return rawURLPath(u) == want && u.Path == want
}

// IsLocalFirstPath reports whether a relative Hub path (optionally including ?query and #fragment)
// is an eligible local-first read route that Desktop may serve from LocalOrigin + LocalBase.
// Explicitly keeps ?live=1, write/edit/delete/import/updates/add-github subpaths, /mcp/* subpaths,
// live-only pages (/board, /cookies, /machines, /settings, /signin, /setup/*), untrusted artifact
// paths, and malformed/double-encoded traversal attempts out of interception.
func IsLocalFirstPath(path string) bool {
	if path == "" || path[0] != '/' {
		return false
	}
	raw := path
	if idx := strings.IndexByte(raw, '#'); idx != -1 {
		raw = raw[:idx]
	}
	var rawQuery string
	if idx := strings.IndexByte(raw, '?'); idx != -1 {
		rawQuery = raw[idx+1:]
		raw = raw[:idx]
	}
	if rawQuery != "" {
		q, err := url.ParseQuery(rawQuery)
		if err != nil {
			return false
		}
		for _, v := range q["live"] {
			if v == "1" {
				return false
			}
		}
	}
	if strings.Contains(raw, "//") || strings.ContainsRune(raw, 0) || strings.ContainsRune(raw, '\\') {
		return false
	}
	if IsUntrustedArtifactPath(raw) {
		return false
	}

	current := raw
	for range 2 {
		next, ok := percentDecodeStrict(current)
		if !ok {
			return false
		}
		if next == current {
			break
		}
		current = next
	}
	if strings.ContainsRune(current, 0) || strings.ContainsRune(current, '\\') || strings.ContainsRune(current, '%') {
		return false
	}
	if current == "/" {
		return true
	}
	if strings.HasSuffix(current, "/") {
		return false
	}
	if current == ThisMachinePath {
		return true
	}

	parts := strings.Split(current[1:], "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	n := len(parts)
	switch parts[0] {
	case "mcp":
		return n == 1
	case "skills":
		if n == 1 {
			return true
		}
		switch asciiLower(parts[1]) {
		case "new", "edit", "delete", "import", "updates", "add-github", "confirm", "bulk", "tidy", "rename", "add":
			return false
		}
		if n == 3 {
			switch asciiLower(parts[2]) {
			case "new", "edit", "delete", "import", "updates", "add-github", "confirm", "bulk", "tidy", "rename", "add", "update", "duplicate", "agents", "machines", "use":
				return false
			}
			return true
		}
		if n >= 5 && asciiLower(parts[3]) == "files" {
			return true
		}
		return false
	case "instructions":
		if n == 1 {
			return true
		}
		if n == 3 {
			switch asciiLower(parts[1]) {
			case "new", "edit", "delete", "import", "claude-agents-md":
				return false
			}
			switch asciiLower(parts[2]) {
			case "new", "edit", "delete", "import", "agents":
				return false
			}
			return true
		}
		return false
	case "memory":
		if n == 1 {
			return true
		}
		if n == 2 {
			switch asciiLower(parts[1]) {
			case "new", "edit", "delete", "import", "confirm", "bulk", "dream", "duplicate":
				return false
			}
			return true
		}
		return false
	case "hooks":
		return n == 1
	case "subagents":
		if n == 1 {
			return true
		}
		if n == 2 {
			switch asciiLower(parts[1]) {
			case "new", "edit", "delete", "import":
				return false
			}
			return true
		}
		return false
	case "agents":
		if n == 1 {
			return true
		}
		if n == 2 {
			switch asciiLower(parts[1]) {
			case "connect", "new", "edit", "delete", "import", "remove":
				return false
			}
			return true
		}
		return false
	case "routines":
		if n == 1 {
			return true
		}
		if n == 2 {
			switch asciiLower(parts[1]) {
			case "settings", "new", "edit", "delete", "remove", "sync", "import":
				return false
			}
			return true
		}
		return false
	case "artifacts":
		if n == 1 {
			return true
		}
		switch asciiLower(parts[1]) {
		case "domains", "upload", "new", "edit", "delete", "import":
			return false
		}
		if n == 2 {
			return true
		}
		if n == 4 && asciiLower(parts[2]) == "v" && isPositiveUint32Decimal(parts[3]) {
			return true
		}
		return false
	default:
		return false
	}
}

func isPositiveUint32Decimal(s string) bool {
	if s == "" || len(s) > 10 {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	v, err := strconv.ParseUint(s, 10, 32)
	return err == nil && v > 0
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

// VerifyMethodOrigin enforces the method-specific origin and path policy fail-closed
// for the paired Hub window (ModeHub).
func VerifyMethodOrigin(method, rawURL, expectedOrigin string) error {
	return VerifyMethodOriginForMode(ModeHub, method, rawURL, expectedOrigin, "")
}

// OriginPolicy holds the full set of origins active for a WebView window.
type OriginPolicy struct {
	HubOrigin      string
	MainOrigin     string
	LocalOrigin    string
	LocalBase      string
	ArtifactOrigin string
	ArtifactBase   string
}

func verifyLocalIPCOrigin(rawURL, localOrigin, localBase string) (string, error) {
	validOrigin, err := ValidateLocalOrigin(localOrigin)
	if err != nil {
		return "", fmt.Errorf("%w: invalid local origin", ErrSecurity)
	}
	validBase, err := ValidateLocalBase(localBase)
	if err != nil {
		return "", fmt.Errorf("%w: invalid local base", ErrSecurity)
	}
	if strings.ContainsRune(rawURL, 0) || strings.ContainsRune(rawURL, '\\') {
		return "", fmt.Errorf("%w: invalid characters in webview URL", ErrSecurity)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("%w: invalid webview URL", ErrSecurity)
	}
	if !OnLocal(u, validOrigin, validBase) {
		return "", fmt.Errorf("%w: webview origin does not match local origin/base", ErrSecurity)
	}
	rawPath := extractRawPathFromURLString(rawURL)
	if rawPath == "" {
		rawPath = rawURLPath(u)
	}
	if rawPath != validBase && !strings.HasPrefix(rawPath, validBase+"/") {
		return "", fmt.Errorf("%w: webview raw path does not match local base", ErrSecurity)
	}
	relRaw := strings.TrimPrefix(rawPath, validBase)
	if relRaw == "" {
		relRaw = "/"
	}
	relParsed := strings.TrimPrefix(rawURLPath(u), validBase)
	if relParsed == "" {
		relParsed = "/"
	}
	if !hasSafeRelativePath(relRaw) || IsUntrustedArtifactPath(relRaw) || IsUntrustedArtifactPath(relParsed) {
		return "", fmt.Errorf("%w: desktop IPC is disabled on untrusted local paths", ErrSecurity)
	}
	return relRaw, nil
}

func verifyLocalThisMachineOrigin(rawURL, localOrigin, localBase string) error {
	relPath, err := verifyLocalIPCOrigin(rawURL, localOrigin, localBase)
	if err != nil {
		return err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: invalid webview URL", ErrSecurity)
	}
	if !IsLocalThisMachine(u, localOrigin, localBase) || relPath != ThisMachinePath {
		return fmt.Errorf("%w: this-machine IPC is restricted to %s", ErrSecurity, ThisMachinePath)
	}
	return nil
}

// VerifyMethodOriginForMode enforces the exact window-mode, origin, and path policy fail-closed
// for single-origin Hub / Main / PasskeyPrompt windows.
func VerifyMethodOriginForMode(mode WindowMode, method, rawURL, hubOrigin, mainOrigin string) error {
	return VerifyMethodOriginWithLocal(mode, method, rawURL, OriginPolicy{
		HubOrigin:  hubOrigin,
		MainOrigin: mainOrigin,
	})
}

// VerifyMethodOriginWithLocal enforces the exact dual-origin fail-closed IPC matrix:
//   - ArtifactOrigin: unconditionally hard-denied for EVERY IPC method across all modes.
//   - ModePasskeyPrompt: ONLY passkey_prompt_{info,submit,cancel} on MainOrigin.
//   - ModeMain: ONLY on MainOrigin; allows 8 main-only onboarding, 13 this-machine, and 4 updater IPCs.
//   - ModeHub:
//   - passkey_{status,create,get} -> HubOrigin (non-artifact) ONLY (hard-denied on LocalOrigin & ArtifactOrigin).
//   - 12 this-machine IPCs -> HubOrigin/_desktop/this-machine OR LocalOrigin+LocalBase/_desktop/this-machine ONLY.
//   - install_linux_passkey_helper -> HubOrigin (/_desktop/this-machine or /settings) OR LocalOrigin+LocalBase/_desktop/this-machine.
//   - 4 updater IPCs -> HubOrigin (non-artifact) OR LocalOrigin+LocalBase/*.
//   - open_local, open_hub, local_reachability (only when valid LocalOrigin+LocalBase is configured) -> HubOrigin (non-artifact) OR LocalOrigin+LocalBase/*.
//   - Main-only onboarding IPCs & passkey_prompt_* -> hard-denied in ModeHub (both HubOrigin and LocalOrigin).
func VerifyMethodOriginWithLocal(mode WindowMode, method, rawURL string, scope OriginPolicy) error {
	if strings.ContainsRune(rawURL, 0) || strings.ContainsRune(rawURL, '\\') {
		return fmt.Errorf("%w: invalid characters in webview URL", ErrSecurity)
	}
	u, parseErr := url.Parse(rawURL)
	if parseErr != nil {
		return fmt.Errorf("%w: invalid webview URL", ErrSecurity)
	}
	if strings.TrimSpace(scope.ArtifactOrigin) != "" {
		if OnArtifact(u, scope.ArtifactOrigin, scope.ArtifactBase) || OnHub(u, scope.ArtifactOrigin) {
			return fmt.Errorf("%w: desktop IPC is unconditionally disabled on artifact origin", ErrSecurity)
		}
	}

	switch mode {
	case ModePasskeyPrompt:
		switch method {
		case "passkey_prompt_info", "passkey_prompt_submit", "passkey_prompt_cancel":
			if !isExactLocalOrigin(rawURL, scope.MainOrigin) {
				return fmt.Errorf("%w: passkey prompt IPC restricted to isolated prompt origin", ErrSecurity)
			}
			return nil
		default:
			return fmt.Errorf("%w: method %q is forbidden in passkey-prompt window", ErrSecurity, method)
		}
	case ModeMain:
		if !isExactLocalOrigin(rawURL, scope.MainOrigin) {
			return fmt.Errorf("%w: local onboarding IPC restricted to local main origin", ErrSecurity)
		}
		switch method {
		// 8 main-only onboarding & local-hub setup IPCs
		case "take_pending_pair",
			"parse_pair_input",
			"pair_machine",
			"open_hub",
			"open_hub_path",
			"hub_setup_checks",
			"open_hub_first_run",
			"setup_local_hub":
			return nil
		// 13 this-machine IPCs (allowed in main fallback too)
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
			"connect_local_hub",
			"install_linux_passkey_helper":
			return nil
		// 4 updater IPCs
		case "get_update_status",
			"check_for_updates",
			"install_app_update",
			"restart_to_update":
			return nil
		default:
			return fmt.Errorf("%w: method %q is forbidden in local onboarding window", ErrSecurity, method)
		}
	case ModeHub, "":
		localActive := false
		if scope.LocalOrigin != "" && scope.LocalBase != "" {
			if _, oErr := ValidateLocalOrigin(scope.LocalOrigin); oErr == nil {
				if _, bErr := ValidateLocalBase(scope.LocalBase); bErr == nil {
					localActive = true
				}
			}
		}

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
			if VerifyThisMachineOrigin(rawURL, scope.HubOrigin) == nil {
				return nil
			}
			if localActive && verifyLocalThisMachineOrigin(rawURL, scope.LocalOrigin, scope.LocalBase) == nil {
				return nil
			}
			return fmt.Errorf("%w: this-machine IPC %q restricted to /_desktop/this-machine on paired hub or local origin", ErrSecurity, method)
		case "get_update_status", "check_for_updates", "install_app_update", "restart_to_update":
			if _, err := VerifyIPCOrigin(rawURL, scope.HubOrigin); err == nil {
				return nil
			}
			if localActive {
				if _, err := verifyLocalIPCOrigin(rawURL, scope.LocalOrigin, scope.LocalBase); err == nil {
					return nil
				}
			}
			return fmt.Errorf("%w: updater IPC %q restricted to paired hub or local origin", ErrSecurity, method)
		case "open_local", "open_hub", "local_reachability":
			if !localActive {
				return fmt.Errorf("%w: local-mode IPC %q is unavailable without a registered local origin", ErrSecurity, method)
			}
			if _, err := VerifyIPCOrigin(rawURL, scope.HubOrigin); err == nil {
				return nil
			}
			if _, err := verifyLocalIPCOrigin(rawURL, scope.LocalOrigin, scope.LocalBase); err == nil {
				return nil
			}
			return fmt.Errorf("%w: local-mode IPC %q restricted to paired hub or local origin", ErrSecurity, method)
		case "passkey_status", "passkey_create", "passkey_get":
			_, err := VerifyIPCOrigin(rawURL, scope.HubOrigin)
			return err
		case "install_linux_passkey_helper":
			if VerifyLinuxHelperOrigin(rawURL, scope.HubOrigin) == nil {
				return nil
			}
			if localActive && verifyLocalThisMachineOrigin(rawURL, scope.LocalOrigin, scope.LocalBase) == nil {
				return nil
			}
			return fmt.Errorf("%w: linux passkey helper IPC restricted to hub (/_desktop/this-machine or /settings) or local /_desktop/this-machine", ErrSecurity)
		default:
			return fmt.Errorf("%w: unknown or forbidden hub IPC method %q", ErrSecurity, method)
		}
	default:
		return fmt.Errorf("%w: unsupported window mode %q", ErrSecurity, mode)
	}
}

func isExactLocalOrigin(rawURL, expectedOrigin string) bool {
	if strings.TrimSpace(expectedOrigin) == "" {
		return false
	}
	if strings.ContainsRune(rawURL, 0) || strings.ContainsRune(rawURL, '\\') {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return OnHub(u, expectedOrigin)
}

// ValidateOpenPath validates a relative hub path (such as /, /skills, /memory/foo.md,
// or /skills/project:slug/name) for control sockets, CLI flags, and in-app navigation.
// Allows safe non-traversal '.' and ':' while rejecting '..', '.' path segments, '//', and '\'.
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
		if !isAlnum && b != '/' && b != '-' && b != '_' && b != '.' && b != ':' {
			return "", errors.New("path contains disallowed character")
		}
	}
	for seg := range strings.SplitSeq(path[1:], "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("path contains dot segment")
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
		if (scheme == "https" && p == 443) || (scheme == "http" && p == 80) {
			return fmt.Sprintf("%s://%s", scheme, hostLower), nil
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
	if !strings.EqualFold(u.Scheme, "mixtape") || !strings.EqualFold(u.Hostname(), "pair") {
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

// ParsePairCommand parses a mixtape://pair URI, `mxtp pair <hub> <code>`,
// `mixtaped pair <hub> <code>`, or the hub's one-line curl install command.
// Exact parity with desktop/src/pairing.rs parse_command.
func ParsePairCommand(line string) (PairInput, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return PairInput{}, errors.New("paste a mixtape://pair link or command from your hub")
	}
	if strings.ContainsAny(trimmed, "\n\r") {
		return PairInput{}, errors.New("paste the link or command as one line")
	}
	if len(trimmed) >= 10 && strings.EqualFold(trimmed[:10], "mixtape://") {
		return ParsePairURI(trimmed)
	}
	const shellMeta = ";&$`()<>\\\"{}*?!#~"
	for i := range len(trimmed) {
		b := trimmed[i]
		if b < 0x20 || b == 0x7f || strings.IndexByte(shellMeta, b) != -1 {
			return PairInput{}, fmt.Errorf("invalid pairing link or command: contains %q", rune(b))
		}
	}
	tokens := strings.Fields(trimmed)
	if len(tokens) == 0 {
		return PairInput{}, errors.New("paste a mixtape://pair link or command from your hub")
	}
	if tokens[0] == "mxtp" || tokens[0] == "mixtaped" {
		if len(tokens) != 4 || tokens[1] != "pair" {
			return PairInput{}, errors.New("expected `mxtp pair <hub address> <code>`")
		}
		hub, err := HubOrigin(tokens[2])
		if err != nil {
			return PairInput{}, err
		}
		code, err := PairingCode(tokens[3])
		if err != nil {
			return PairInput{}, err
		}
		return PairInput{Hub: hub, Code: code}, nil
	}

	pipeIdx := -1
	pipeCount := 0
	for i, tok := range tokens {
		if tok == "|" {
			pipeIdx = i
			pipeCount++
		}
	}
	if pipeCount != 1 || pipeIdx <= 0 || pipeIdx >= len(tokens)-1 {
		return PairInput{}, errors.New("paste a mixtape://pair link, `mxtp pair <hub> <code>`, or the hub's install command")
	}
	fetch := tokens[:pipeIdx]
	run := tokens[pipeIdx+1:]
	if len(run) != 4 || (run[0] != "sh" && run[0] != "bash") || run[1] != "-s" || run[2] != "--" {
		return PairInput{}, errors.New("the part after | should be `sh -s -- <code>`")
	}
	codeRaw := run[3]
	if fetch[0] != "curl" {
		return PairInput{}, errors.New("the command should start with curl")
	}
	var urlTok string
	urlCount := 0
	for _, tok := range fetch[1:] {
		if strings.Contains(tok, "://") {
			urlTok = tok
			urlCount++
		} else if !isCurlFlag(tok) {
			return PairInput{}, fmt.Errorf("unexpected %q in the curl part", tok)
		}
	}
	if urlCount != 1 {
		return PairInput{}, errors.New("the command should name the hub's address once")
	}
	hubRaw, ok := strings.CutSuffix(urlTok, "/install")
	if !ok {
		return PairInput{}, errors.New("the address should end in /install")
	}
	hub, err := HubOrigin(hubRaw)
	if err != nil {
		return PairInput{}, err
	}
	code, err := PairingCode(codeRaw)
	if err != nil {
		return PairInput{}, err
	}
	return PairInput{Hub: hub, Code: code}, nil
}

func isCurlFlag(tok string) bool {
	plain := func(s string) bool {
		if s == "" {
			return false
		}
		for i := range len(s) {
			b := s[i]
			ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '=' || b == '.' || b == '_'
			if !ok {
				return false
			}
		}
		return true
	}
	if rest, ok := strings.CutPrefix(tok, "-"); ok {
		return plain(rest)
	}
	if len(tok) >= 2 && tok[0] == '\'' && tok[len(tok)-1] == '\'' {
		return plain(tok[1 : len(tok)-1])
	}
	return false
}

// MachineName validates an optional machine name (empty string returns "", nil).
func MachineName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", nil
	}
	if len(name) > 63 || strings.HasPrefix(name, "-") || strings.HasPrefix(name, ".") {
		return "", errors.New("machine name uses letters, digits, dots, dashes and underscores (at most 63)")
	}
	for i := range len(name) {
		b := name[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.'
		if !ok {
			return "", errors.New("machine name uses letters, digits, dots, dashes and underscores (at most 63)")
		}
	}
	return name, nil
}

// BuildMainInitScript constructs the init script injected into local onboarding ("main")
// and isolated PIN prompt ("passkey-prompt") windows, bridging window.__TAURI__ over the
// authenticated native script message handler closed over bridgeNonce.
func BuildMainInitScript(allowedOrigin, bridgeNonce string) string {
	originJS, err := json.Marshal(allowedOrigin)
	if err != nil {
		originJS = []byte(`""`)
	}
	nonceJS, err := json.Marshal(bridgeNonce)
	if err != nil {
		nonceJS = []byte(`""`)
	}
	s := strings.ReplaceAll(mainBridgeScriptTemplate, "__ALLOWED_ORIGIN__", string(originJS))
	s = strings.ReplaceAll(s, "__BRIDGE_NONCE__", string(nonceJS))
	return s
}

func jsonForScript(rawJSON []byte) string {
	s := string(rawJSON)
	s = strings.ReplaceAll(s, "\u2028", "\\u2028")
	s = strings.ReplaceAll(s, "\u2029", "\\u2029")
	s = strings.ReplaceAll(s, "</", "<\\/")
	return s
}

// BuildHubUpdateStatusPushScript builds an origin- and path-checked script that dispatches
// a mixtape:desktop-update CustomEvent on the paired hub window (never on /a, /s, or /board/preview).
func BuildHubUpdateStatusPushScript(hubOrigin string, statusJSON []byte) string {
	originJSON, err := json.Marshal(hubOrigin)
	if err != nil {
		return ""
	}
	return fmt.Sprintf(`(function () {
  var HUB_ORIGIN = %s;
  if (window !== window.top || window.location.origin !== HUB_ORIGIN) return;
  var p = (window.location.pathname || "").toLowerCase();
  if (p === "/a" || p.indexOf("/a/") === 0 || p === "/s" || p.indexOf("/s/") === 0 || p === "/board/preview" || p.indexOf("/board/preview/") === 0) return;
  if (!window.__MIXTAPE_DESKTOP__) return;
  try {
    document.dispatchEvent(new CustomEvent("mixtape:desktop-update", { detail: %s }));
  } catch (_) {}
})();`, jsonForScript(originJSON), jsonForScript(statusJSON))
}

// BuildMainEventPushScript builds an origin-checked script delivering an event to the local "main" window.
func BuildMainEventPushScript(mainOrigin, eventName string, payloadJSON []byte) string {
	originJSON, err := json.Marshal(mainOrigin)
	if err != nil {
		return ""
	}
	nameJSON, err := json.Marshal(eventName)
	if err != nil {
		return ""
	}
	if len(payloadJSON) == 0 {
		payloadJSON = []byte("null")
	}
	return fmt.Sprintf(`(function () {
  var ALLOWED_ORIGIN = %s;
  if (window !== window.top || window.location.origin !== ALLOWED_ORIGIN) return;
  if (typeof window.__MIXTAPE_MAIN_EVENT__ === "function") {
    window.__MIXTAPE_MAIN_EVENT__(%s, %s);
  }
})();`, jsonForScript(originJSON), jsonForScript(nameJSON), jsonForScript(payloadJSON))
}

// BuildInitScript constructs the top-frame origin-checked initialization script injected
// into the hub webview, closing over a per-window 256-bit bridgeNonce inside the IIFE.
func BuildInitScript(hubOrigin, backendName, credBackend, bridgeNonce string) string {
	return BuildInitScriptWithLocal(hubOrigin, backendName, credBackend, bridgeNonce, false)
}

// BuildInitScriptWithLocal constructs the HubOrigin init script, optionally enabling
// window.__MIXTAPE_DESKTOP__.openLocal(path) and capture-phase local-first nav interception.
func BuildInitScriptWithLocal(hubOrigin, backendName, credBackend, bridgeNonce string, localEnabled bool) string {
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
	localEnabledJS := "false"
	if localEnabled {
		localEnabledJS = "true"
	}
	s := strings.ReplaceAll(bridgeScriptTemplate, "__CREDENTIAL_BACKEND__", credJS)
	s = strings.ReplaceAll(s, "__BACKEND_NAME__", string(backendJS))
	s = strings.ReplaceAll(s, "__HUB_ORIGIN__", string(originJS))
	s = strings.ReplaceAll(s, "__BRIDGE_NONCE__", string(nonceJS))
	s = strings.ReplaceAll(s, "__LOCAL_MODE_ENABLED__", localEnabledJS)
	return s
}

// BuildLocalInitScript constructs the top-frame origin- and base-checked initialization script
// injected into LocalOrigin + LocalBase pages, closing over a separate 256-bit localBridgeNonce.
// Never exposes passkey APIs, navigator.credentials shims, or onboarding IPCs.
func BuildLocalInitScript(localOrigin, localBase, hubOrigin, localBridgeNonce string) string {
	validOrigin, err := ValidateLocalOrigin(localOrigin)
	if err != nil {
		return ""
	}
	validBase, err := ValidateLocalBase(localBase)
	if err != nil {
		return ""
	}
	if strings.TrimSpace(localBridgeNonce) == "" {
		return ""
	}
	canonicalLocal, ok := ParseOriginString(validOrigin)
	if !ok {
		return ""
	}
	canonicalHub, _ := ParseOriginString(hubOrigin)

	localOriginJS, err := json.Marshal(canonicalLocal)
	if err != nil {
		return ""
	}
	localBaseJS, err := json.Marshal(validBase)
	if err != nil {
		return ""
	}
	hubOriginJS, err := json.Marshal(canonicalHub)
	if err != nil {
		hubOriginJS = []byte(`""`)
	}
	nonceJS, err := json.Marshal(localBridgeNonce)
	if err != nil {
		return ""
	}
	s := strings.ReplaceAll(localBridgeScriptTemplate, "__LOCAL_ORIGIN__", string(localOriginJS))
	s = strings.ReplaceAll(s, "__LOCAL_BASE__", string(localBaseJS))
	s = strings.ReplaceAll(s, "__HUB_ORIGIN__", string(hubOriginJS))
	s = strings.ReplaceAll(s, "__LOCAL_BRIDGE_NONCE__", string(nonceJS))
	return s
}

// BuildLocalUpdateStatusPushScript builds an origin- and base-checked script that dispatches
// a mixtape:desktop-update CustomEvent on LocalOrigin + LocalBase pages.
func BuildLocalUpdateStatusPushScript(localOrigin, localBase string, statusJSON []byte) string {
	validOrigin, err := ValidateLocalOrigin(localOrigin)
	if err != nil {
		return ""
	}
	validBase, err := ValidateLocalBase(localBase)
	if err != nil {
		return ""
	}
	canonicalLocal, ok := ParseOriginString(validOrigin)
	if !ok {
		return ""
	}
	originJSON, err := json.Marshal(canonicalLocal)
	if err != nil {
		return ""
	}
	baseJSON, err := json.Marshal(validBase)
	if err != nil {
		return ""
	}
	return fmt.Sprintf(`(function () {
  var LOCAL_ORIGIN = %s;
  var LOCAL_BASE = %s;
  var p = window.location.pathname || "";
  if (window !== window.top || window.location.origin !== LOCAL_ORIGIN) return;
  if (p !== LOCAL_BASE && p.indexOf(LOCAL_BASE + "/") !== 0) return;
  if (!window.__MIXTAPE_DESKTOP__) return;
  try {
    document.dispatchEvent(new CustomEvent("mixtape:desktop-update", { detail: %s }));
  } catch (_) {}
})();`, jsonForScript(originJSON), jsonForScript(baseJSON), jsonForScript(statusJSON))
}
