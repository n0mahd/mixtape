// Package policy implements Mixtape Desktop's pure security boundary, origin checks,
// untrusted-artifact path blocklist, User-Agent formatting, and pairing URI parsing.
package policy

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// WindowMode identifies which isolated Desktop UI window mode is running.
type WindowMode string

const (
	// ModeHub runs the paired native Mixtape Desktop window (local cache + live Hub API).
	ModeHub WindowMode = "hub"
	// ModeMain runs the native unpaired onboarding / This Machine window.
	ModeMain WindowMode = "main"
	// ModePasskeyPrompt runs the isolated native Tier B unlock PIN modal.
	ModePasskeyPrompt WindowMode = "passkey-prompt"
)

const (
	// BaseUserAgent identifies Mixtape Desktop to the Hub API.
	BaseUserAgent = "MixtapeDesktop/3"

	// ThisMachinePath is the native Desktop machine-status and integrations route.
	ThisMachinePath = "/_desktop/this-machine"

	// DefaultWindowWidth is the initial desktop OS window width in logical pixels.
	DefaultWindowWidth = 1040
	// DefaultWindowHeight is the initial desktop OS window height in logical pixels.
	DefaultWindowHeight = 700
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

// UserAgent builds the Desktop HTTP client's User-Agent string, appending a sanitized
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
		return "", fmt.Errorf("%w: invalid characters in UI URL", ErrSecurity)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("%w: invalid UI URL", ErrSecurity)
	}
	if !OnHub(u, expectedOrigin) {
		return "", fmt.Errorf("%w: UI origin does not match the paired hub", ErrSecurity)
	}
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

func extractRawPathFromURLString(rawURL string) string {
	schemeEnd := strings.Index(rawURL, "://")
	if schemeEnd == -1 {
		return ""
	}
	rest := rawURL[schemeEnd+3:]
	pathStart := strings.IndexAny(rest, "/?#")
	if pathStart == -1 || rest[pathStart] != '/' {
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
		return fmt.Errorf("%w: invalid UI URL", ErrSecurity)
	}
	if extractRawPathFromURLString(rawURL) != ThisMachinePath || rawURLPath(u) != ThisMachinePath {
		return fmt.Errorf("%w: this-machine IPC is restricted to %s", ErrSecurity, ThisMachinePath)
	}
	return nil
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

// VerifyMethodOriginForMode enforces the exact window-mode, origin, and path policy fail-closed:
//   - ModePasskeyPrompt: ONLY passkey_prompt_{info,submit,cancel} on MainOrigin.
//   - ModeMain: ONLY on MainOrigin; allows onboarding, this-machine, and updater IPCs.
//   - ModeHub:
//   - passkey_{status,create,get} -> HubOrigin (non-artifact) ONLY.
//   - 12 this-machine IPCs -> HubOrigin/_desktop/this-machine ONLY.
//   - install_linux_passkey_helper -> HubOrigin (/_desktop/this-machine or /settings).
//   - 4 updater IPCs -> HubOrigin (non-artifact).
func VerifyMethodOriginForMode(mode WindowMode, method, rawURL, hubOrigin, mainOrigin string) error {
	if strings.ContainsRune(rawURL, 0) || strings.ContainsRune(rawURL, '\\') {
		return fmt.Errorf("%w: invalid characters in UI URL", ErrSecurity)
	}
	if _, parseErr := url.Parse(rawURL); parseErr != nil {
		return fmt.Errorf("%w: invalid UI URL", ErrSecurity)
	}

	switch mode {
	case ModePasskeyPrompt:
		switch method {
		case "passkey_prompt_info", "passkey_prompt_submit", "passkey_prompt_cancel":
			if !isExactLocalOrigin(rawURL, mainOrigin) {
				return fmt.Errorf("%w: passkey prompt IPC restricted to isolated prompt origin", ErrSecurity)
			}
			return nil
		default:
			return fmt.Errorf("%w: method %q is forbidden in passkey-prompt window", ErrSecurity, method)
		}
	case ModeMain:
		if !isExactLocalOrigin(rawURL, mainOrigin) {
			return fmt.Errorf("%w: local onboarding IPC restricted to local main origin", ErrSecurity)
		}
		switch method {
		case "take_pending_pair",
			"parse_pair_input",
			"pair_machine",
			"open_hub",
			"open_hub_path",
			"hub_setup_checks",
			"open_hub_first_run",
			"setup_local_hub",
			"get_status",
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
			"install_linux_passkey_helper",
			"get_update_status",
			"check_for_updates",
			"install_app_update",
			"restart_to_update":
			return nil
		default:
			return fmt.Errorf("%w: method %q is forbidden in local onboarding window", ErrSecurity, method)
		}
	case ModeHub, "":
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
			return VerifyThisMachineOrigin(rawURL, hubOrigin)
		case "get_update_status", "check_for_updates", "install_app_update", "restart_to_update",
			"passkey_status", "passkey_create", "passkey_get":
			_, err := VerifyIPCOrigin(rawURL, hubOrigin)
			return err
		case "install_linux_passkey_helper":
			return VerifyLinuxHelperOrigin(rawURL, hubOrigin)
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
// / http://127.0.0.1[:port] for local hubs).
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

// PairingCode validates a one-time pairing code.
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
