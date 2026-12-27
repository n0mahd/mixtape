package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/relay"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/tailscale"
)

const (
	// DefaultPasskeyBind is the default loopback TCP listen address in passkey mode.
	// Never binds 0.0.0.0 by default.
	DefaultPasskeyBind = "127.0.0.1:7443"

	maxConfigBytes    int64 = 256 * 1024
	maxStateJSONBytes int64 = 4 * 1024 * 1024
)

// AuthMode selects Tailscale-gated vs standalone fail-closed passkey-only mode.
type AuthMode string

const (
	// AuthModeTailscale serves on a Unix socket behind tailscale serve with SO_PEERCRED.
	AuthModeTailscale AuthMode = "tailscale"
	// AuthModePasskey serves fail-closed passkey-only mode on TCP and/or Unix socket.
	AuthModePasskey AuthMode = "passkey"
)

// Config holds the parsed `hub.toml` configuration.
type Config struct {
	Auth                AuthMode
	Bind                string
	Socket              string
	HubName             string
	AllowedLogins       []string
	ServeUID            *uint32
	Knowledge           string
	PublicSkills        string
	ProjectsDir         string
	Machines            []string
	PublicURL           string
	StateDir            string
	FirstRunMinutes     *uint64
	ArtifactBind        string
	ArtifactPublicURL   string
	ArtifactQuotaMB     *uint64
	ArtifactDNSResolver string
	Tunnel              *relay.TunnelConfig
}

// ListenPlan is the validated listener topology derived from Config.
type ListenPlan struct {
	Mode     AuthMode
	ServeUID uint32
	TCP      *netip.AddrPort
	Socket   string
}

// LocalPairContext holds read-only hub metadata for `mxtp hub pair-local`.
type LocalPairContext struct {
	Origin       string
	HubName      string
	StateDir     string
	HasOwnerKeys bool
}

// ExpandPath expands a leading "~/" using home.
func ExpandPath(home, p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, filepath.FromSlash(rest))
	}
	if p == "~" {
		return home
	}
	return p
}

// ConfigPath returns the active `hub.toml` path (MIXTAPE_HUB_CONFIG or ~/.config/mixtape/hub.toml).
func ConfigPath(home string) string {
	if env := strings.TrimSpace(os.Getenv("MIXTAPE_HUB_CONFIG")); env != "" {
		return env
	}
	return filepath.Join(home, ".config", "mixtape", "hub.toml")
}

// DefaultStateDir matches systemd's StateDirectory=mixtape-hub resolution:
// first colon-separated absolute entry of $STATE_DIRECTORY, else
// $XDG_STATE_HOME/mixtape-hub, else ~/.local/state/mixtape-hub.
func DefaultStateDir(home, stateDirectory, xdgStateHome string) string {
	if stateDirectory != "" {
		first, _, _ := strings.Cut(stateDirectory, ":")
		if filepath.IsAbs(first) {
			return first
		}
	}
	if xdgStateHome != "" && filepath.IsAbs(xdgStateHome) {
		return filepath.Join(xdgStateHome, "mixtape-hub")
	}
	return filepath.Join(home, ".local", "state", "mixtape-hub")
}

// ResolveStateDir resolves the state directory for cfg.
func ResolveStateDir(home string, cfg Config) string {
	if strings.TrimSpace(cfg.StateDir) != "" {
		return ExpandPath(home, cfg.StateDir)
	}
	return DefaultStateDir(home, os.Getenv("STATE_DIRECTORY"), os.Getenv("XDG_STATE_HOME"))
}

// ValidatePublicURL enforces WebAuthn-compatible stable domain rules:
// requires https://... (or http://localhost[:port] for local testing),
// rejecting control chars, embedded credentials, paths/queries/fragments,
// bare IPs, and ephemeral tunnel hosts.
func ValidatePublicURL(raw string) error {
	for i := range len(raw) {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return errors.New("public_url must not contain control characters")
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("public_url %q isn't a valid URL", raw)
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("public_url %q isn't a valid URL", raw)
	}
	if u.User != nil {
		return errors.New("public_url must not contain embedded credentials")
	}
	if u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("public_url must be a bare origin (no path, query, or fragment)")
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("public_url %q has no host", raw)
	}
	if net.ParseIP(host) != nil {
		return errors.New("public_url must use a domain name, not an IP address (WebAuthn passkeys require a domain; use http://localhost:<port> for local testing)")
	}
	if _, ipErr := netip.ParseAddr(host); ipErr == nil {
		return errors.New("public_url must use a domain name, not an IP address (WebAuthn passkeys require a domain; use http://localhost:<port> for local testing)")
	}
	if relay.IsEphemeralTunnelHost(host) {
		return fmt.Errorf("public_url host %q is an ephemeral tunnel domain that changes on restart; WebAuthn passkeys are cryptographically bound to the hostname (rp_id) and would break. Use a stable domain (a named Cloudflare Tunnel, `mxtp relay`, or your own reverse proxy)", host)
	}
	local := strings.EqualFold(u.Scheme, "http") && strings.EqualFold(host, "localhost")
	if !strings.EqualFold(u.Scheme, "https") && !local {
		return errors.New("public_url must be https://... (or http://localhost:<port> for local testing)")
	}
	return nil
}

// ValidateTunnelPublicURL enforces strict HTTPS origin rules for outbound
// tunnels: must pass ValidatePublicURL, must use https:// (never http:// or
// localhost), must have valid DNS labels and optional valid TCP port, and
// returns the canonical lowercased origin ("https://<host>").
func ValidateTunnelPublicURL(raw string) (string, error) {
	if err := ValidatePublicURL(raw); err != nil {
		return "", err
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("public_url %q isn't a valid URL", raw)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("outbound tunnel public_url must use https:// (plain http:// is refused)")
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "", errors.New("outbound tunnel public_url must use a stable public domain, not localhost")
	}
	if !isValidPublicFQDN(host) {
		return "", fmt.Errorf("outbound tunnel public_url host %q must be a valid fully qualified domain name", host)
	}
	if strings.Contains(u.Host, ":") {
		portStr := u.Port()
		if portStr == "" {
			return "", fmt.Errorf("outbound tunnel public_url %q has an empty port", raw)
		}
		port, pErr := strconv.ParseUint(portStr, 10, 16)
		if pErr != nil || port == 0 {
			return "", fmt.Errorf("outbound tunnel public_url %q has an invalid port %q", raw, portStr)
		}
	}
	return "https://" + strings.ToLower(u.Host), nil
}

func isValidPublicFQDN(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	isAlnum := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if !isAlnum(label[0]) || !isAlnum(label[len(label)-1]) {
			return false
		}
		for i := range len(label) {
			b := label[i]
			if !isAlnum(b) && b != '-' {
				return false
			}
		}
	}
	return true
}

// ValidateConfig validates mode-specific invariants before opening state or binding sockets.
func ValidateConfig(cfg Config) (ListenPlan, error) {
	if strings.TrimSpace(cfg.Knowledge) == "" {
		return ListenPlan{}, errors.New("knowledge path must be set in hub.toml")
	}
	mode := cfg.Auth
	if mode == "" {
		mode = AuthModeTailscale
	}
	switch mode {
	case AuthModeTailscale:
		if len(cfg.AllowedLogins) == 0 {
			return ListenPlan{}, errors.New("allowed_logins is empty, so nobody could get in")
		}
		if strings.TrimSpace(cfg.Bind) != "" {
			return ListenPlan{}, errors.New(`bind can only be used with auth = "passkey" (Tailscale mode listens on a Unix socket so tailscaled's peer UID can be checked)`)
		}
		if cfg.Tunnel != nil {
			return ListenPlan{}, errors.New(`[tunnel] can only be used with auth = "passkey" (Tailscale mode uses tailscale serve)`)
		}
		serveUID := uint32(tailscale.DefaultServeUID)
		if cfg.ServeUID != nil {
			serveUID = *cfg.ServeUID
		}
		return ListenPlan{
			Mode:     AuthModeTailscale,
			ServeUID: serveUID,
			Socket:   cfg.Socket,
		}, nil
	case AuthModePasskey:
		if len(cfg.AllowedLogins) > 0 {
			return ListenPlan{}, errors.New(`allowed_logins cannot be set when auth = "passkey" (Tailscale headers are ignored in passkey mode; remove allowed_logins or set auth = "tailscale")`)
		}
		if cfg.ServeUID != nil {
			return ListenPlan{}, errors.New(`serve_uid cannot be set when auth = "passkey" (Tailscale peer checks are not used in passkey mode)`)
		}
		if strings.TrimSpace(cfg.PublicURL) == "" {
			return ListenPlan{}, errors.New(`public_url must be set when auth = "passkey" (use https://... or http://localhost:<port> for local testing)`)
		}
		if err := ValidatePublicURL(cfg.PublicURL); err != nil {
			return ListenPlan{}, err
		}
		var tcpAddr *netip.AddrPort
		switch {
		case strings.TrimSpace(cfg.Bind) != "":
			ap, err := netip.ParseAddrPort(strings.TrimSpace(cfg.Bind))
			if err != nil {
				return ListenPlan{}, fmt.Errorf("bind %q isn't a valid IP:port address (such as %q)", cfg.Bind, DefaultPasskeyBind)
			}
			tcpAddr = &ap
		case strings.TrimSpace(cfg.Socket) == "":
			ap := netip.MustParseAddrPort(DefaultPasskeyBind)
			tcpAddr = &ap
		}
		if cfg.Tunnel != nil {
			if tcpAddr == nil {
				return ListenPlan{}, errors.New(`[tunnel] requires a TCP bind address (set bind = "127.0.0.1:7443" instead of socket-only)`)
			}
			if !tcpAddr.Addr().IsLoopback() {
				return ListenPlan{}, fmt.Errorf(`[tunnel] requires a loopback bind address (127.0.0.1 or [::1]), refusing %s`, tcpAddr.Addr())
			}
			if _, err := ValidateTunnelPublicURL(cfg.PublicURL); err != nil {
				return ListenPlan{}, err
			}
			if strings.TrimSpace(cfg.Tunnel.PublicURL) != "" {
				if _, err := ValidateTunnelPublicURL(cfg.Tunnel.PublicURL); err != nil {
					return ListenPlan{}, err
				}
			}
			if err := relay.ValidateTunnelConfig(*cfg.Tunnel); err != nil {
				return ListenPlan{}, err
			}
		}
		return ListenPlan{
			Mode:   AuthModePasskey,
			TCP:    tcpAddr,
			Socket: cfg.Socket,
		}, nil
	default:
		return ListenPlan{}, fmt.Errorf("unknown auth mode %q (expected \"tailscale\" or \"passkey\")", mode)
	}
}

// LoadConfig reads and parses `hub.toml` safely (refusing symlinks and oversized files).
func LoadConfig(path string) (Config, error) {
	raw, err := safefs.ReadBoundedRegular(path, maxConfigBytes)
	if err != nil {
		return Config{}, fmt.Errorf("can't read %s: %w", path, err)
	}
	cfg, err := ParseConfigTOML(raw)
	if err != nil {
		return Config{}, fmt.Errorf("%s isn't valid: %w", path, err)
	}
	return cfg, nil
}

// ParseConfigTOML parses hub.toml strictly (rejecting unknown keys and invalid syntax).
func ParseConfigTOML(raw []byte) (Config, error) {
	cfg := Config{Auth: AuthModeTailscale}
	section := ""
	var tunnelLines []string
	hasTunnel := false

	lines := strings.Split(string(raw), "\n")
	for idx, rawLine := range lines {
		lineNo := idx + 1
		line := stripTOMLComment(rawLine)
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			if sec != "tunnel" {
				return Config{}, fmt.Errorf("line %d: unknown section [%s]", lineNo, sec)
			}
			section = sec
			hasTunnel = true
			continue
		}
		if section == "tunnel" {
			tunnelLines = append(tunnelLines, line)
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return Config{}, fmt.Errorf("line %d: expected key = value", lineNo)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)

		switch key {
		case "auth":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: auth: %w", lineNo, err)
			}
			cfg.Auth = AuthMode(strings.ToLower(s))
		case "bind":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: bind: %w", lineNo, err)
			}
			cfg.Bind = s
		case "socket":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: socket: %w", lineNo, err)
			}
			cfg.Socket = s
		case "hub_name":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: hub_name: %w", lineNo, err)
			}
			cfg.HubName = s
		case "allowed_logins":
			arr, err := parseTOMLStringArray(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: allowed_logins: %w", lineNo, err)
			}
			cfg.AllowedLogins = arr
		case "serve_uid":
			n, err := strconv.ParseUint(val, 10, 32)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: serve_uid: %w", lineNo, err)
			}
			u := uint32(n)
			cfg.ServeUID = &u
		case "knowledge":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: knowledge: %w", lineNo, err)
			}
			cfg.Knowledge = s
		case "public_skills":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: public_skills: %w", lineNo, err)
			}
			cfg.PublicSkills = s
		case "projects_dir":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: projects_dir: %w", lineNo, err)
			}
			cfg.ProjectsDir = s
		case "machines":
			arr, err := parseTOMLStringArray(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: machines: %w", lineNo, err)
			}
			cfg.Machines = arr
		case "public_url":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: public_url: %w", lineNo, err)
			}
			cfg.PublicURL = s
		case "state_dir":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: state_dir: %w", lineNo, err)
			}
			cfg.StateDir = s
		case "first_run_minutes":
			n, err := strconv.ParseUint(val, 10, 64)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: first_run_minutes: %w", lineNo, err)
			}
			cfg.FirstRunMinutes = &n
		case "artifact_bind":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: artifact_bind: %w", lineNo, err)
			}
			cfg.ArtifactBind = s
		case "artifact_public_url":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: artifact_public_url: %w", lineNo, err)
			}
			cfg.ArtifactPublicURL = s
		case "artifact_quota_mb":
			n, err := strconv.ParseUint(val, 10, 64)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: artifact_quota_mb: %w", lineNo, err)
			}
			cfg.ArtifactQuotaMB = &n
		case "artifact_dns_resolver":
			s, err := parseTOMLString(val)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: artifact_dns_resolver: %w", lineNo, err)
			}
			cfg.ArtifactDNSResolver = s
		default:
			return Config{}, fmt.Errorf("line %d: unknown field %q", lineNo, key)
		}
	}

	if hasTunnel {
		tc, err := relay.ParseTunnelConfigTOML([]byte("[tunnel]\n" + strings.Join(tunnelLines, "\n") + "\n"))
		if err != nil {
			return Config{}, fmt.Errorf("[tunnel]: %w", err)
		}
		cfg.Tunnel = &tc
	}
	return cfg, nil
}

func stripTOMLComment(line string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}

func parseTOMLString(raw string) (string, error) {
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return raw[1 : len(raw)-1], nil
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		return strconv.Unquote(raw)
	}
	return "", fmt.Errorf("expected quoted string, got %q", raw)
}

func parseTOMLStringArray(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return nil, fmt.Errorf("expected array [...], got %q", raw)
	}
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return nil, nil
	}
	var out []string
	i := 0
	for i < len(inner) {
		for i < len(inner) && (inner[i] == ' ' || inner[i] == '\t' || inner[i] == ',') {
			i++
		}
		if i >= len(inner) {
			break
		}
		quote := inner[i]
		if quote != '"' && quote != '\'' {
			return nil, fmt.Errorf("expected string element in array at %q", inner[i:])
		}
		start := i
		i++
		escaped := false
		for i < len(inner) {
			c := inner[i]
			if quote == '"' && escaped {
				escaped = false
				i++
				continue
			}
			if quote == '"' && c == '\\' {
				escaped = true
				i++
				continue
			}
			if c == quote {
				i++
				break
			}
			i++
		}
		s, err := parseTOMLString(inner[start:i])
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// FormatConfigTOML serializes cfg into canonical hub.toml syntax (never writing
// plaintext tunnel tokens).
func FormatConfigTOML(cfg Config) string {
	var b strings.Builder
	mode := cfg.Auth
	if mode == "" {
		mode = AuthModeTailscale
	}
	fmt.Fprintf(&b, "auth = %s\n", strconv.Quote(string(mode)))
	if strings.TrimSpace(cfg.Bind) != "" {
		fmt.Fprintf(&b, "bind = %s\n", strconv.Quote(cfg.Bind))
	}
	if strings.TrimSpace(cfg.Socket) != "" {
		fmt.Fprintf(&b, "socket = %s\n", strconv.Quote(cfg.Socket))
	}
	if strings.TrimSpace(cfg.HubName) != "" {
		fmt.Fprintf(&b, "hub_name = %s\n", strconv.Quote(cfg.HubName))
	}
	if len(cfg.AllowedLogins) > 0 {
		fmt.Fprintf(&b, "allowed_logins = %s\n", formatTOMLStringArray(cfg.AllowedLogins))
	}
	if cfg.ServeUID != nil {
		fmt.Fprintf(&b, "serve_uid = %d\n", *cfg.ServeUID)
	}
	if strings.TrimSpace(cfg.Knowledge) != "" {
		fmt.Fprintf(&b, "knowledge = %s\n", strconv.Quote(cfg.Knowledge))
	}
	if strings.TrimSpace(cfg.PublicSkills) != "" {
		fmt.Fprintf(&b, "public_skills = %s\n", strconv.Quote(cfg.PublicSkills))
	}
	if strings.TrimSpace(cfg.ProjectsDir) != "" {
		fmt.Fprintf(&b, "projects_dir = %s\n", strconv.Quote(cfg.ProjectsDir))
	}
	if len(cfg.Machines) > 0 {
		fmt.Fprintf(&b, "machines = %s\n", formatTOMLStringArray(cfg.Machines))
	}
	if strings.TrimSpace(cfg.PublicURL) != "" {
		fmt.Fprintf(&b, "public_url = %s\n", strconv.Quote(cfg.PublicURL))
	}
	if strings.TrimSpace(cfg.StateDir) != "" {
		fmt.Fprintf(&b, "state_dir = %s\n", strconv.Quote(cfg.StateDir))
	}
	if cfg.FirstRunMinutes != nil {
		fmt.Fprintf(&b, "first_run_minutes = %d\n", *cfg.FirstRunMinutes)
	}
	if strings.TrimSpace(cfg.ArtifactBind) != "" {
		fmt.Fprintf(&b, "artifact_bind = %s\n", strconv.Quote(cfg.ArtifactBind))
	}
	if strings.TrimSpace(cfg.ArtifactPublicURL) != "" {
		fmt.Fprintf(&b, "artifact_public_url = %s\n", strconv.Quote(cfg.ArtifactPublicURL))
	}
	if cfg.ArtifactQuotaMB != nil {
		fmt.Fprintf(&b, "artifact_quota_mb = %d\n", *cfg.ArtifactQuotaMB)
	}
	if strings.TrimSpace(cfg.ArtifactDNSResolver) != "" {
		fmt.Fprintf(&b, "artifact_dns_resolver = %s\n", strconv.Quote(cfg.ArtifactDNSResolver))
	}
	if cfg.Tunnel != nil {
		b.WriteString("\n[tunnel]\n")
		fmt.Fprintf(&b, "provider = %s\n", strconv.Quote(string(cfg.Tunnel.Provider)))
		if strings.TrimSpace(cfg.Tunnel.PublicURL) != "" {
			fmt.Fprintf(&b, "public_url = %s\n", strconv.Quote(cfg.Tunnel.PublicURL))
		}
		if cfg.Tunnel.Provider == relay.ProviderRelay {
			if strings.TrimSpace(cfg.Tunnel.RelayURL) != "" {
				fmt.Fprintf(&b, "relay_url = %s\n", strconv.Quote(cfg.Tunnel.RelayURL))
			}
			if strings.TrimSpace(cfg.Tunnel.Subdomain) != "" {
				fmt.Fprintf(&b, "subdomain = %s\n", strconv.Quote(cfg.Tunnel.Subdomain))
			}
		}
		if strings.TrimSpace(cfg.Tunnel.TokenFile) != "" {
			fmt.Fprintf(&b, "token_file = %s\n", strconv.Quote(cfg.Tunnel.TokenFile))
		} else if strings.TrimSpace(cfg.Tunnel.TokenEnv) != "" {
			fmt.Fprintf(&b, "token_env = %s\n", strconv.Quote(cfg.Tunnel.TokenEnv))
		}
	}
	return b.String()
}

func formatTOMLStringArray(items []string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.Quote(s))
	}
	b.WriteByte(']')
	return b.String()
}

var configFileMu sync.Mutex

// UpdateConfigFileTunnel atomically updates `public_url` (when non-empty) and
// the `[tunnel]` section in configPath under a file lock (mode 0600,
// symlink-refused on ancestors and target). Returns the previous file bytes so
// callers can roll back cleanly on downstream startup failure.
func UpdateConfigFileTunnel(configPath, publicURL string, tunnel *relay.TunnelConfig) (prevBytes []byte, existed bool, err error) {
	if strings.TrimSpace(configPath) == "" {
		return nil, false, nil
	}
	configFileMu.Lock()
	defer configFileMu.Unlock()

	if symErr := safefs.CheckNoSymlinksAlong(configPath); symErr != nil {
		return nil, false, fmt.Errorf("config file %s refused: %w", configPath, symErr)
	}
	parent := filepath.Dir(configPath)
	base := filepath.Base(configPath)
	if mkErr := os.MkdirAll(parent, 0o700); mkErr != nil {
		return nil, false, fmt.Errorf("can't create config directory %s: %w", parent, mkErr)
	}
	root, rErr := safefs.OpenRootNoSymlinkAncestors(parent)
	if rErr != nil {
		return nil, false, fmt.Errorf("config directory %s refused: %w", parent, rErr)
	}
	defer func() { ignoreErr(root.Close()) }()

	fl, lErr := safefs.OpenFileLockInRoot(root.Raw(), base+".lock")
	if lErr != nil {
		return nil, false, fmt.Errorf("can't lock %s: %w", configPath, lErr)
	}
	defer func() { ignoreErr(fl.Close()) }()
	if lockErr := fl.LockExclusive(); lockErr != nil {
		return nil, false, fmt.Errorf("can't lock %s: %w", configPath, lockErr)
	}

	if info, stErr := root.Lstat(base); stErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("config file %s must not be a symlink: %w", configPath, safefs.ErrSymlink)
		}
		if !info.Mode().IsRegular() {
			return nil, false, fmt.Errorf("config file %s must be a regular file: %w", configPath, safefs.ErrNotRegular)
		}
		raw, readErr := root.ReadFileCapped(base, maxConfigBytes)
		if readErr != nil {
			return nil, false, fmt.Errorf("can't read %s: %w", configPath, readErr)
		}
		prevBytes = raw
		existed = true
	} else if !errors.Is(stErr, os.ErrNotExist) {
		return nil, false, fmt.Errorf("can't inspect %s: %w", configPath, stErr)
	}

	if !existed {
		return nil, false, fmt.Errorf("config file %s does not exist", configPath)
	}

	parsed, pErr := ParseConfigTOML(prevBytes)
	if pErr != nil {
		return nil, false, fmt.Errorf("can't parse %s: %w", configPath, pErr)
	}
	if strings.TrimSpace(publicURL) != "" {
		parsed.PublicURL = strings.TrimSpace(publicURL)
	}
	if tunnel != nil {
		cp := *tunnel
		parsed.Tunnel = &cp
	} else {
		parsed.Tunnel = nil
	}
	if _, vErr := ValidateConfig(parsed); vErr != nil {
		return nil, false, vErr
	}

	rendered := []byte(FormatConfigTOML(parsed))
	if _, rtErr := ParseConfigTOML(rendered); rtErr != nil {
		return nil, false, fmt.Errorf("rendered hub.toml failed validation: %w", rtErr)
	}
	if wErr := root.WriteAtomic(base, rendered, 0o600); wErr != nil {
		return nil, false, fmt.Errorf("can't write %s: %w", configPath, wErr)
	}
	return prevBytes, existed, nil
}

// RestoreConfigFileAtomic rolls back configPath to prevBytes (mode 0600,
// symlink-refused) after a failed runtime tunnel transition.
func RestoreConfigFileAtomic(configPath string, prevBytes []byte, existed bool) error {
	if strings.TrimSpace(configPath) == "" || !existed {
		return nil
	}
	configFileMu.Lock()
	defer configFileMu.Unlock()

	if symErr := safefs.CheckNoSymlinksAlong(configPath); symErr != nil {
		return symErr
	}
	parent := filepath.Dir(configPath)
	base := filepath.Base(configPath)
	root, rErr := safefs.OpenRootNoSymlinkAncestors(parent)
	if rErr != nil {
		return rErr
	}
	defer func() { ignoreErr(root.Close()) }()

	fl, lErr := safefs.OpenFileLockInRoot(root.Raw(), base+".lock")
	if lErr != nil {
		return lErr
	}
	defer func() { ignoreErr(fl.Close()) }()
	if lockErr := fl.LockExclusive(); lockErr != nil {
		return lockErr
	}
	if info, stErr := root.Lstat(base); stErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return safefs.ErrSymlink
	}
	return root.WriteAtomic(base, prevBytes, 0o600)
}

// LoadLocalPairContext reads hub.toml and passkeys.json read-only for `mxtp hub pair-local`.
func LoadLocalPairContext(home, configOverride string) (LocalPairContext, error) {
	path := configOverride
	if path == "" {
		path = ConfigPath(home)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		return LocalPairContext{}, err
	}
	if strings.TrimSpace(cfg.PublicURL) == "" {
		return LocalPairContext{}, errors.New("public_url isn't set in hub.toml, so machines can't pair with this hub")
	}
	u, err := url.Parse(strings.TrimSpace(cfg.PublicURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return LocalPairContext{}, errors.New("public_url isn't a valid address")
	}
	origin := strings.ToLower(u.Scheme) + "://" + u.Host
	hubName := cfg.HubName
	if hubName == "" {
		hubName = store.MachineHostname()
	}
	stateDir := ResolveStateDir(home, cfg)
	passkeysPath := filepath.Join(stateDir, "passkeys.json")
	hasKeys := false
	raw, readErr := safefs.ReadBoundedRegular(passkeysPath, maxStateJSONBytes)
	switch {
	case readErr == nil:
		hk, parseErr := signer.StoreHasKeys(raw)
		if parseErr != nil {
			return LocalPairContext{}, fmt.Errorf("%s isn't valid: %w", passkeysPath, parseErr)
		}
		hasKeys = hk
	case errors.Is(readErr, os.ErrNotExist):
		hasKeys = false
	default:
		return LocalPairContext{}, fmt.Errorf("can't read %s: %w", passkeysPath, readErr)
	}
	return LocalPairContext{
		Origin:       origin,
		HubName:      hubName,
		StateDir:     stateDir,
		HasOwnerKeys: hasKeys,
	}, nil
}

// ClientIsActive performs a fail-closed read-only check that clientID is both
// paired in clients.json and holds an active gateway token in gateway-tokens.json.
func ClientIsActive(stateDir, clientID string) bool {
	clientsRaw, err := safefs.ReadBoundedRegular(filepath.Join(stateDir, "clients.json"), maxStateJSONBytes)
	if err != nil {
		return false
	}
	var clients []hubapi.Client
	if uErr := json.Unmarshal(clientsRaw, &clients); uErr != nil {
		return false
	}
	paired := false
	for _, c := range clients {
		if c.ID == clientID {
			paired = true
			break
		}
	}
	if !paired {
		return false
	}
	gwRaw, err := safefs.ReadBoundedRegular(filepath.Join(stateDir, "gateway-tokens.json"), maxStateJSONBytes)
	if err != nil {
		return false
	}
	var records []gateway.TokenRecord
	if err := json.Unmarshal(gwRaw, &records); err != nil {
		return false
	}
	foundActive := false
	for _, rec := range records {
		if rec.Client == clientID {
			if !rec.Active() {
				return false
			}
			foundActive = true
		}
	}
	return foundActive
}

// IssueLocalPairingCode mints a 15-minute single-use pairing code in stateDir.
func IssueLocalPairingCode(stateDir string) (string, error) {
	tok, err := hubapi.IssuePairingCode(stateDir, hubapi.PairingTTL)
	if err != nil {
		return "", fmt.Errorf("can't write the pairing code: %w", err)
	}
	return tok.Expose(), nil
}
