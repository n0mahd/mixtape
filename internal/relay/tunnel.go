//go:build unix

package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
	"golang.org/x/sys/unix"
)

const (
	// MaxTokenFileBytes is the maximum tunnel token file size accepted (8 KiB).
	MaxTokenFileBytes int64 = 8 * 1024
	// MaxConcurrentStreams is the maximum concurrent forwarded streams per hub tunnel.
	MaxConcurrentStreams = 128
	// MaxRequestBodyBytes is the maximum forwarded request body size accepted (64 MiB).
	MaxRequestBodyBytes int64 = 64 * 1024 * 1024
	// StreamBodyCap is the per-stream request body chunk buffer depth.
	StreamBodyCap = 16
	// LocalHeaderTimeout is the maximum time to wait for the local hub response headers.
	LocalHeaderTimeout = 60 * time.Second
	// MaxCloudflaredOutputBytes caps captured stdout/stderr per cloudflared run (64 KiB).
	MaxCloudflaredOutputBytes = 64 * 1024

	cloudflaredStopGrace = 500 * time.Millisecond
)

// TunnelProvider identifies the outbound stable-hostname tunnel adapter.
type TunnelProvider string

const (
	// ProviderCloudflare supervises a named Cloudflare Tunnel (`cloudflared`).
	ProviderCloudflare TunnelProvider = "cloudflare"
	// ProviderRelay maintains an outbound WebSocket tunnel to an `mxtp relay` server.
	ProviderRelay TunnelProvider = "relay"
)

// TunnelState represents the live lifecycle state of an outbound tunnel.
type TunnelState string

const (
	// TunnelStateStopped means no outbound tunnel is running.
	TunnelStateStopped TunnelState = "stopped"
	// TunnelStateConnecting means the tunnel is establishing its initial connection.
	TunnelStateConnecting TunnelState = "connecting"
	// TunnelStateConnected means the outbound tunnel is active and connected.
	TunnelStateConnected TunnelState = "connected"
	// TunnelStateReconnecting means the tunnel lost its connection and is retrying.
	TunnelStateReconnecting TunnelState = "reconnecting"
	// TunnelStateError means the tunnel encountered an error (e.g. auth rejected or startup failed).
	TunnelStateError TunnelState = "error"
)

// TunnelStatus is a read-only, secret-free runtime telemetry snapshot of the
// Hub's outbound tunnel. It never holds raw token material.
type TunnelStatus struct {
	Enabled          bool      `json:"enabled"`
	Provider         string    `json:"provider"`
	State            string    `json:"state"`
	PublicURL        string    `json:"public_url"`
	RelayURL         string    `json:"relay_url,omitempty"`
	Subdomain        string    `json:"subdomain,omitempty"`
	LastError        string    `json:"last_error,omitempty"`
	LastConnectedAt  time.Time `json:"last_connected_at,omitzero"`
	HasToken         bool      `json:"has_token"`
	CloudflaredFound bool      `json:"cloudflared_found"`
	CloudflaredPath  string    `json:"cloudflared_path,omitempty"`
}

// TunnelEvent describes a sanitized lifecycle state transition emitted by a
// tunnel supervisor.
type TunnelEvent struct {
	State       TunnelState
	ConnectedAt time.Time
	Err         string
}

// TunnelObserver receives live tunnel lifecycle transitions.
type TunnelObserver func(TunnelEvent)

// StatusProviderName maps an internal TunnelProvider to the public status
// provider identifier ("cloudflared", "relay", or "").
func StatusProviderName(p TunnelProvider) string {
	switch p {
	case ProviderCloudflare:
		return "cloudflared"
	case ProviderRelay:
		return "relay"
	default:
		return ""
	}
}

// NormalizeTunnelProvider parses user/API provider strings ("cloudflared",
// "cloudflare", or "relay") into a canonical TunnelProvider.
func NormalizeTunnelProvider(raw string) (TunnelProvider, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cloudflare", "cloudflared":
		return ProviderCloudflare, true
	case "relay":
		return ProviderRelay, true
	default:
		return "", false
	}
}

// TunnelConfig represents the `[tunnel]` section in hub.toml.
// Plaintext tokens are never accepted in configuration.
type TunnelConfig struct {
	Provider  TunnelProvider
	TokenFile string
	TokenEnv  string
	RelayURL  string
	Subdomain string
	PublicURL string
}

// ParseTunnelConfigTOML strictly parses a `[tunnel]` TOML fragment (or a
// standalone tunnel table) and rejects unknown fields such as plaintext `token`.
func ParseTunnelConfigTOML(raw []byte) (TunnelConfig, error) {
	sections, err := parseStrictTOML(string(raw))
	if err != nil {
		return TunnelConfig{}, fmt.Errorf("[tunnel] invalid TOML: %w", err)
	}

	var kv map[string]string
	switch len(sections) {
	case 0:
		return TunnelConfig{}, errors.New("[tunnel] missing provider field")
	case 1:
		if s, ok := sections[""]; ok {
			kv = s
		} else if s, ok := sections["tunnel"]; ok {
			kv = s
		} else {
			for name := range sections {
				return TunnelConfig{}, fmt.Errorf("[tunnel] unknown section %q", name)
			}
		}
	default:
		return TunnelConfig{}, errors.New("[tunnel] unexpected extra TOML sections")
	}

	provider := TunnelProvider(kv["provider"])
	cfg := TunnelConfig{Provider: provider}

	switch provider {
	case ProviderCloudflare:
		for k, v := range kv {
			switch k {
			case "provider":
			case "token_file":
				cfg.TokenFile = v
			case "token_env":
				cfg.TokenEnv = v
			case "public_url":
				cfg.PublicURL = v
			default:
				return TunnelConfig{}, fmt.Errorf("[tunnel] unknown field %q for provider %q", k, provider)
			}
		}
	case ProviderRelay:
		for k, v := range kv {
			switch k {
			case "provider":
			case "relay_url":
				cfg.RelayURL = v
			case "subdomain":
				cfg.Subdomain = v
			case "token_file":
				cfg.TokenFile = v
			case "public_url":
				cfg.PublicURL = v
			default:
				return TunnelConfig{}, fmt.Errorf("[tunnel] unknown field %q for provider %q", k, provider)
			}
		}
	default:
		return TunnelConfig{}, fmt.Errorf("[tunnel] unknown provider %q (expected \"cloudflare\" or \"relay\")", provider)
	}

	return cfg, nil
}

// ValidateTunnelConfig checks static `[tunnel]` configuration invariants
// without reading secret files or environment variables yet.
func ValidateTunnelConfig(cfg TunnelConfig) error {
	switch cfg.Provider {
	case ProviderCloudflare:
		hasFile := cfg.TokenFile != ""
		hasEnv := cfg.TokenEnv != ""
		switch {
		case hasFile && hasEnv:
			return errors.New("[tunnel] set either token_file or token_env for provider = \"cloudflare\", not both")
		case !hasFile && !hasEnv:
			return errors.New("[tunnel] provider = \"cloudflare\" requires token_file or token_env (never put a plaintext token in hub.toml)")
		case hasFile:
			if strings.TrimSpace(cfg.TokenFile) == "" {
				return errors.New("[tunnel] token_file cannot be empty")
			}
			return nil
		default:
			if !isValidEnvName(cfg.TokenEnv) {
				return fmt.Errorf("[tunnel] token_env %q is not a valid environment variable name", cfg.TokenEnv)
			}
			return nil
		}

	case ProviderRelay:
		if _, err := ValidateRelayURL(cfg.RelayURL); err != nil {
			return err
		}
		if !IsValidSubdomain(cfg.Subdomain) {
			return fmt.Errorf("[tunnel] subdomain %q must be 1-63 lowercase letters, digits, or hyphens (starting and ending with a letter or digit, and not reserved)", cfg.Subdomain)
		}
		if strings.TrimSpace(cfg.TokenFile) == "" {
			return errors.New("[tunnel] token_file cannot be empty")
		}
		return nil

	default:
		return fmt.Errorf("[tunnel] unknown provider %q", cfg.Provider)
	}
}

func isValidEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		b := name[i]
		isAlpha := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
		isDigit := b >= '0' && b <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isDigit {
			return false
		}
	}
	return true
}

// ValidateRelayURL validates a relay_url: `https://...`, or loopback
// `http://127.0.0.1` / `http://localhost` / `http://[::1]`, with no embedded credentials.
func ValidateRelayURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("[tunnel] invalid relay_url %q: %w", raw, err)
	}
	if u.User != nil {
		return nil, errors.New("[tunnel] relay_url must not contain embedded credentials")
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("[tunnel] relay_url %q has no host", raw)
	}
	switch u.Scheme {
	case "https":
		return u, nil
	case "http":
		isLoopback := strings.EqualFold(host, "localhost")
		if !isLoopback {
			if ip, ipErr := netip.ParseAddr(host); ipErr == nil && ip.IsLoopback() {
				isLoopback = true
			}
		}
		if !isLoopback {
			return nil, errors.New("[tunnel] relay_url must use https:// (plain http:// is only allowed for loopback addresses)")
		}
		return u, nil
	default:
		return nil, fmt.Errorf("[tunnel] relay_url scheme %q is unsupported (use https://)", u.Scheme)
	}
}

// NormalizeLocalAddr maps an unspecified bind address (0.0.0.0 or [::]) to its
// loopback counterpart (127.0.0.1 or [::1]).
func NormalizeLocalAddr(addr netip.AddrPort) netip.AddrPort {
	ip := addr.Addr()
	if ip.IsUnspecified() {
		if ip.Is4() {
			return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), addr.Port())
		}
		return netip.AddrPortFrom(netip.IPv6Loopback(), addr.Port())
	}
	return addr
}

func normalizeLocalAddrString(raw string) (string, error) {
	ap, err := netip.ParseAddrPort(raw)
	if err != nil {
		return "", fmt.Errorf("invalid local address %q: %w", raw, err)
	}
	return NormalizeLocalAddr(ap).String(), nil
}

// ReadTokenFile opens path without following symlinks on any ancestor or target
// (`O_NOFOLLOW | O_NONBLOCK` + `(dev, ino)` verification), enforces Unix `0600`
// permissions and `MaxTokenFileBytes` on the opened file descriptor, validates
// UTF-8 and token syntax, and returns a redacted TunnelToken while zeroing
// intermediate byte buffers.
func ReadTokenFile(path string) (TunnelToken, error) {
	if err := safefs.CheckNoSymlinksAlong(path); err != nil {
		if errors.Is(err, safefs.ErrSymlink) {
			return TunnelToken{}, fmt.Errorf("tunnel token file %s must not be a symlink: %w", path, err)
		}
		return TunnelToken{}, fmt.Errorf("can't read tunnel token file %s: %w", path, err)
	}

	linfo, err := os.Lstat(path)
	if err != nil {
		return TunnelToken{}, fmt.Errorf("can't read tunnel token file %s: %w", path, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return TunnelToken{}, fmt.Errorf("tunnel token file %s must not be a symlink: %w", path, safefs.ErrSymlink)
	}
	if !linfo.Mode().IsRegular() {
		return TunnelToken{}, fmt.Errorf("tunnel token file %s must be a regular file: %w", path, safefs.ErrNotRegular)
	}

	//nolint:gosec // G304: path verified via CheckNoSymlinksAlong, O_NOFOLLOW|O_NONBLOCK, and (dev, ino) match.
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return TunnelToken{}, fmt.Errorf("tunnel token file %s must not be a symlink: %w", path, safefs.ErrSymlink)
		}
		return TunnelToken{}, fmt.Errorf("can't read tunnel token file %s: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	finfo, err := f.Stat()
	if err != nil {
		return TunnelToken{}, fmt.Errorf("can't inspect tunnel token file %s: %w", path, err)
	}
	if !finfo.Mode().IsRegular() {
		return TunnelToken{}, fmt.Errorf("tunnel token file %s must be a regular file: %w", path, safefs.ErrNotRegular)
	}
	if !sameStatDevIno(linfo, finfo) {
		return TunnelToken{}, fmt.Errorf("tunnel token file %s changed while opening: %w", path, safefs.ErrChanged)
	}
	mode := finfo.Mode().Perm()
	if mode&0o077 != 0 {
		return TunnelToken{}, fmt.Errorf("tunnel token file %s has permissions %04o; refusing group- or world-readable token file (run `chmod 600 %s`)", path, mode, path)
	}
	if finfo.Size() > MaxTokenFileBytes {
		return TunnelToken{}, fmt.Errorf("tunnel token file %s is too large (%d bytes)", path, finfo.Size())
	}

	raw, err := io.ReadAll(io.LimitReader(f, MaxTokenFileBytes+1))
	if err != nil {
		clear(raw)
		return TunnelToken{}, fmt.Errorf("can't read tunnel token file %s: %w", path, err)
	}
	defer clear(raw)
	if int64(len(raw)) > MaxTokenFileBytes {
		return TunnelToken{}, fmt.Errorf("tunnel token file %s is too large (> %d bytes)", path, MaxTokenFileBytes)
	}
	if !utf8.Valid(raw) {
		return TunnelToken{}, fmt.Errorf("tunnel token file %s is not valid UTF-8", path)
	}

	trimmed := bytes.TrimSpace(raw)
	cp := make([]byte, len(trimmed))
	copy(cp, trimmed)
	tok, err := AdoptTunnelTokenBytes(cp)
	if err != nil {
		return TunnelToken{}, fmt.Errorf("tunnel token file %s: %w", path, err)
	}
	return tok, nil
}

// ValidateTunnelTokenBytes validates raw tunnel token bytes in-place without
// converting them to a Go string.
func ValidateTunnelTokenBytes(raw []byte) error {
	if len(raw) == 0 {
		return errors.New("tunnel token cannot be empty")
	}
	if len(raw) > MaxTokenBytes {
		return errors.New("tunnel token is too long")
	}
	if !utf8.Valid(raw) {
		return errors.New("tunnel token is not valid UTF-8")
	}
	for _, b := range raw {
		if b < 0x20 || b == 0x7f {
			return errors.New("tunnel token contains invalid control characters")
		}
	}
	return nil
}

// AdoptTunnelTokenBytes validates raw directly in bytes and adopts ownership
// without converting to a Go string, zeroing raw on validation failure.
func AdoptTunnelTokenBytes(raw []byte) (TunnelToken, error) {
	if err := ValidateTunnelTokenBytes(raw); err != nil {
		clear(raw)
		return TunnelToken{}, err
	}
	return TunnelToken{raw: mcrypto.AdoptSecretBytes(raw)}, nil
}

// DetectCloudflared checks whether the `cloudflared` binary (or
// MIXTAPE_CLOUDFLARED override) is available and executable.
func DetectCloudflared() (found bool, resolvedPath string) {
	if custom := strings.TrimSpace(os.Getenv("MIXTAPE_CLOUDFLARED")); custom != "" {
		if ValidateCloudflaredBinary(custom) != nil {
			return false, ""
		}
		if strings.ContainsRune(custom, '/') {
			if abs, err := filepath.Abs(custom); err == nil {
				return true, abs
			}
			return true, custom
		}
		if lp, err := exec.LookPath(custom); err == nil {
			return true, lp
		}
		return false, ""
	}
	lp, err := exec.LookPath("cloudflared")
	if err != nil {
		return false, ""
	}
	if ValidateCloudflaredBinary(lp) != nil {
		return false, ""
	}
	return true, lp
}

// SanitizeTunnelError removes raw token values, Bearer/TUNNEL_TOKEN fragments,
// stack traces, and control characters from a supervisor error message so it is
// safe to surface in TunnelStatus.LastError. Redaction runs strictly on []byte
// buffers so token bytes are never copied into a Go string.
func SanitizeTunnelError(raw string, token TunnelToken) string {
	buf := []byte(raw)
	defer func() { clear(buf) }()

	if token.raw != nil {
		if tokBytes := token.raw.Bytes(); len(tokBytes) > 0 {
			replaced := bytes.ReplaceAll(buf, tokBytes, []byte("<redacted>"))
			clear(buf)
			buf = replaced
		}
	}
	scrubbed := scrubSecretAssignments(buf)
	clear(buf)
	buf = scrubbed

	var chosen []byte
	for line := range bytes.SplitSeq(buf, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if isStackTraceLineBytes(line) {
			continue
		}
		chosen = line
		break
	}
	if len(chosen) == 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(chosen), 200))
	prevSpace := false
	for i := 0; i < len(chosen); {
		c := chosen[i]
		if c < 0x20 || c == 0x7f {
			if !prevSpace {
				if b.Len()+1 > 200 {
					break
				}
				b.WriteByte(' ')
				prevSpace = true
			}
			i++
			continue
		}
		if c == ' ' {
			if prevSpace {
				i++
				continue
			}
			if b.Len()+1 > 200 {
				break
			}
			b.WriteByte(' ')
			prevSpace = true
			i++
			continue
		}
		prevSpace = false
		if c < utf8.RuneSelf {
			if b.Len()+1 > 200 {
				break
			}
			b.WriteByte(c)
			i++
			continue
		}
		_, size := utf8.DecodeRune(chosen[i:])
		if size <= 0 {
			size = 1
		}
		if b.Len()+size > 200 {
			break
		}
		b.Write(chosen[i : i+size])
		i += size
	}
	return strings.TrimSpace(b.String())
}

func isStackTraceLineBytes(line []byte) bool {
	if bytes.HasPrefix(line, []byte("goroutine ")) {
		return true
	}
	if bytes.HasPrefix(line, []byte("panic:")) || bytes.HasPrefix(line, []byte("runtime.")) {
		return true
	}
	if bytes.Contains(line, []byte(".go:")) && (bytes.Contains(line, []byte("/")) || bytes.Contains(line, []byte("+0x"))) {
		return true
	}
	return false
}

func asciiLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func hasASCIIPrefixFold(b, lowerPrefix []byte) bool {
	if len(b) < len(lowerPrefix) {
		return false
	}
	for i := range len(lowerPrefix) {
		if asciiLowerByte(b[i]) != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func isSecretValueDelimiter(b byte) bool {
	return b <= 0x20 || b == '"' || b == '\'' || b == ',' || b == ';' || b == ')' || b == ']' || b == '}'
}

func scrubSecretAssignments(in []byte) []byte {
	markers := [][]byte{
		[]byte("tunnel_token="),
		[]byte("bearer "),
		[]byte("bearer\t"),
		[]byte("token="),
	}
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); {
		var matched []byte
		for _, m := range markers {
			if hasASCIIPrefixFold(in[i:], m) {
				matched = m
				break
			}
		}
		if matched == nil {
			out = append(out, in[i])
			i++
			continue
		}

		pos := i + len(matched)
		out = append(out, in[i:pos]...)

		wsStart := pos
		for pos < len(in) && (in[pos] == ' ' || in[pos] == '\t') {
			pos++
		}
		out = append(out, in[wsStart:pos]...)

		if pos >= len(in) {
			i = pos
			break
		}

		if in[pos] == '"' || in[pos] == '\'' {
			quote := in[pos]
			out = append(out, quote)
			pos++
			valStart := pos
			for pos < len(in) && in[pos] != quote && in[pos] != '\n' && in[pos] != '\r' {
				if in[pos] == '\\' && pos+1 < len(in) && in[pos+1] != '\n' && in[pos+1] != '\r' {
					pos += 2
					continue
				}
				pos++
			}
			if pos > valStart {
				out = append(out, "<redacted>"...)
			}
			if pos < len(in) && in[pos] == quote {
				out = append(out, quote)
				pos++
			}
			i = pos
			continue
		}

		end := pos
		for end < len(in) && !isSecretValueDelimiter(in[end]) {
			end++
		}
		if end == pos {
			// Empty value (e.g. "token= ; token=secret"); advance past marker/ws without breaking.
			i = pos
			continue
		}
		out = append(out, "<redacted>"...)
		i = end
	}
	return out
}

func sameStatDevIno(a, b os.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && sa != nil && sb != nil && sa.Dev == sb.Dev && sa.Ino == sb.Ino
}

func expandHomePath(home, p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return p
}

// ValidateCloudflaredBinary validates the binary path for cloudflared supervision.
// Bare binary names are accepted for PATH resolution; explicit paths must not
// contain NUL/control characters or parent traversal and must reference an
// existing regular executable file.
func ValidateCloudflaredBinary(binary string) error {
	if binary == "" || strings.ContainsRune(binary, 0) {
		return errors.New("cloudflared binary path cannot be empty")
	}
	for i := range len(binary) {
		if binary[i] < 0x20 || binary[i] == 0x7f {
			return errors.New("cloudflared binary path contains control characters")
		}
	}
	if !strings.ContainsRune(binary, '/') {
		return nil
	}
	for part := range strings.SplitSeq(binary, "/") {
		if part == ".." {
			return fmt.Errorf("cloudflared binary path %q must not contain parent traversal", binary)
		}
	}
	// #nosec G703 -- binary path is validated above against NUL/control chars and '..' traversal
	info, err := os.Stat(binary)
	if err != nil {
		return fmt.Errorf("cloudflared binary %q is not accessible: %w", binary, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cloudflared binary %q must be a regular file", binary)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("cloudflared binary %q is not executable", binary)
	}
	return nil
}

// BuildCloudflaredCommand builds the `cloudflared tunnel --no-autoupdate run`
// command, passing token strictly via TUNNEL_TOKEN env (never CLI argv), with
// Stdin set to /dev/null and process group isolation for clean shutdown.
func BuildCloudflaredCommand(ctx context.Context, binary string, token TunnelToken) *exec.Cmd {
	// #nosec G204 -- binary is validated by ValidateCloudflaredBinary and args are fixed constants
	cmd := exec.CommandContext(ctx, binary, "tunnel", "--no-autoupdate", "run")
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "TUNNEL_TOKEN=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "TUNNEL_TOKEN="+token.Expose())
	cmd.Env = env
	return cmd
}

type cappedBuffer struct {
	mu          sync.Mutex
	max         int
	buf         bytes.Buffer
	linePending []byte
	onLine      func(string)
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	var lines []string
	b.mu.Lock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		take := min(len(p), rem)
		_, _ = b.buf.Write(p[:take])
	}
	if b.onLine != nil {
		for _, ch := range p {
			if ch == '\n' {
				lines = append(lines, string(b.linePending))
				b.linePending = b.linePending[:0]
			} else if len(b.linePending) < 1024 {
				b.linePending = append(b.linePending, ch)
			}
		}
	}
	onLine := b.onLine
	b.mu.Unlock()
	if onLine != nil {
		for _, line := range lines {
			onLine(line)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// PreparedTunnel is a validated, credential-loaded outbound tunnel runtime.
// Value receivers guarantee formatting or marshaling never leaks the token.
type PreparedTunnel struct {
	Provider  TunnelProvider
	Binary    string
	RelayURL  *url.URL
	Subdomain string
	Token     TunnelToken
	TLSConfig *tls.Config
	Observer  TunnelObserver
}

// String redacts token material using a value receiver.
func (p PreparedTunnel) String() string {
	return fmt.Sprintf("relay.PreparedTunnel(provider=%s, subdomain=%q, token=<redacted>)", p.Provider, p.Subdomain)
}

// GoString redacts token material using a value receiver.
func (p PreparedTunnel) GoString() string { return p.String() }

// MarshalJSON refuses serialization by value or pointer.
func (p PreparedTunnel) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses serialization by value or pointer.
func (p PreparedTunnel) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

// Close zeroes the held tunnel token in memory.
func (p *PreparedTunnel) Close() {
	if p == nil {
		return
	}
	p.Token.Zero()
}

// PrepareTunnel validates cfg and eagerly loads credentials (`0600` token file
// or environment variable) so misconfiguration fails fast at hub startup.
func PrepareTunnel(home string, cfg TunnelConfig) (*PreparedTunnel, error) {
	if err := ValidateTunnelConfig(cfg); err != nil {
		return nil, err
	}

	switch cfg.Provider {
	case ProviderCloudflare:
		var tok TunnelToken
		var err error
		if cfg.TokenFile != "" {
			tok, err = ReadTokenFile(expandHomePath(home, cfg.TokenFile))
			if err != nil {
				return nil, err
			}
		} else {
			raw, ok := os.LookupEnv(cfg.TokenEnv)
			if !ok {
				return nil, fmt.Errorf("[tunnel] environment variable %s is not set for Cloudflare tunnel", cfg.TokenEnv)
			}
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				return nil, fmt.Errorf("[tunnel] environment variable %s is empty", cfg.TokenEnv)
			}
			tok, err = NewTunnelToken(trimmed)
			if err != nil {
				return nil, fmt.Errorf("[tunnel] environment variable %s: %w", cfg.TokenEnv, err)
			}
		}

		binary := "cloudflared"
		if custom := os.Getenv("MIXTAPE_CLOUDFLARED"); custom != "" {
			binary = custom
		}
		if err := ValidateCloudflaredBinary(binary); err != nil {
			tok.Zero()
			return nil, err
		}
		return &PreparedTunnel{
			Provider: ProviderCloudflare,
			Binary:   binary,
			Token:    tok,
		}, nil

	case ProviderRelay:
		u, err := ValidateRelayURL(cfg.RelayURL)
		if err != nil {
			return nil, err
		}
		tok, err := ReadTokenFile(expandHomePath(home, cfg.TokenFile))
		if err != nil {
			return nil, err
		}
		return &PreparedTunnel{
			Provider:  ProviderRelay,
			RelayURL:  u,
			Subdomain: cfg.Subdomain,
			Token:     tok,
		}, nil

	default:
		return nil, fmt.Errorf("[tunnel] unknown provider %q", cfg.Provider)
	}
}

// Start spawns the supervised outbound tunnel goroutine targeting localAddr
// and returns a channel closed when supervision exits cleanly after ctx is cancelled.
func (p *PreparedTunnel) Start(ctx context.Context, localAddr string) <-chan struct{} {
	var obs TunnelObserver
	if p != nil {
		obs = p.Observer
	}
	return p.StartWithObserver(ctx, localAddr, obs)
}

// StartWithObserver spawns the supervised outbound tunnel goroutine targeting
// localAddr and reports sanitized lifecycle transitions to observer.
func (p *PreparedTunnel) StartWithObserver(ctx context.Context, localAddr string, observer TunnelObserver) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if p == nil {
			return
		}
		switch p.Provider {
		case ProviderCloudflare:
			superviseCloudflared(ctx, p.Binary, p.Token, observer)
		case ProviderRelay:
			norm, err := normalizeLocalAddrString(localAddr)
			if err != nil {
				emitTunnelEvent(observer, TunnelEvent{
					State: TunnelStateError,
					Err:   SanitizeTunnelError(err.Error(), p.Token),
				})
				return
			}
			superviseRelay(ctx, p.RelayURL, p.Subdomain, p.Token, norm, p.TLSConfig, observer)
		}
	}()
	return done
}

func emitTunnelEvent(observer TunnelObserver, ev TunnelEvent) {
	if observer != nil {
		observer(ev)
	}
}

func isCloudflaredConnectedLine(line string) bool {
	lower := strings.ToLower(line)
	if strings.Contains(lower, "registered tunnel connection") {
		return true
	}
	return strings.Contains(lower, "connection ") && strings.Contains(lower, " registered")
}

func waitBackoff(ctx context.Context, delay time.Duration) bool {
	if ctx.Err() != nil {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return true
	case <-timer.C:
		return ctx.Err() != nil
	}
}

func superviseCloudflared(ctx context.Context, binary string, token TunnelToken, observer TunnelObserver) {
	backoff := time.Second
	maxBackoff := 30 * time.Second
	attempt := 0

	for ctx.Err() == nil {
		state := TunnelStateConnecting
		if attempt > 0 {
			state = TunnelStateReconnecting
		}
		attempt++
		emitTunnelEvent(observer, TunnelEvent{State: state})

		started := time.Now()
		var connectedOnce sync.Once
		connected := false
		output, runErr := runCloudflaredOnce(ctx, binary, token, func() {
			connectedOnce.Do(func() {
				connected = true
				emitTunnelEvent(observer, TunnelEvent{
					State:       TunnelStateConnected,
					ConnectedAt: time.Now().UTC(),
				})
			})
		})
		if ctx.Err() != nil {
			emitTunnelEvent(observer, TunnelEvent{State: TunnelStateStopped})
			return
		}
		errMsg := SanitizeTunnelError(output, token)
		if errMsg == "" && runErr != nil {
			errMsg = SanitizeTunnelError(runErr.Error(), token)
		}
		if errMsg == "" {
			errMsg = "cloudflared exited unexpectedly"
		}
		nextState := TunnelStateError
		if connected {
			nextState = TunnelStateReconnecting
		}
		emitTunnelEvent(observer, TunnelEvent{
			State: nextState,
			Err:   errMsg,
		})
		if time.Since(started) >= 30*time.Second {
			backoff = time.Second
		}
		if waitBackoff(ctx, backoff) {
			emitTunnelEvent(observer, TunnelEvent{State: TunnelStateStopped})
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
	emitTunnelEvent(observer, TunnelEvent{State: TunnelStateStopped})
}

// runCloudflaredOnce spawns one cloudflared child with bounded output capture,
// kills its process group cleanly on ctx cancellation, and always reaps the child.
func runCloudflaredOnce(ctx context.Context, binary string, token TunnelToken, onConnected func()) (string, error) {
	// Use background context for exec so we control graceful SIGTERM -> SIGKILL
	// across the whole process group and always reap cleanly.
	cmd := BuildCloudflaredCommand(context.Background(), binary, token)
	outCap := &cappedBuffer{
		max: MaxCloudflaredOutputBytes,
		onLine: func(line string) {
			if onConnected != nil && isCloudflaredConnectedLine(line) {
				onConnected()
			}
		},
	}
	cmd.Stdout = outCap
	cmd.Stderr = outCap

	if err := cmd.Start(); err != nil {
		return "", err
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	select {
	case waitErr := <-waitCh:
		return outCap.String(), waitErr
	case <-ctx.Done():
		if cmd.Process != nil {
			pid := cmd.Process.Pid
			if pid > 0 {
				if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
					_ = err
				}
			}
		}
		timer := time.NewTimer(cloudflaredStopGrace)
		select {
		case waitErr := <-waitCh:
			timer.Stop()
			return outCap.String(), waitErr
		case <-timer.C:
			if cmd.Process != nil {
				pid := cmd.Process.Pid
				if pid > 0 {
					if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
						_ = err
					}
				}
			}
			waitErr := <-waitCh
			return outCap.String(), waitErr
		}
	}
}

type hubStream struct {
	mu         sync.Mutex
	bodyCh     chan []byte
	bodyClosed bool
	bodyBytes  int64
	cancel     context.CancelFunc
}

func (s *hubStream) trySendBody(data []byte) (delivered, closed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bodyClosed {
		return false, true
	}
	select {
	case s.bodyCh <- data:
		return true, false
	default:
		return false, false
	}
}

func (s *hubStream) closeBody() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.bodyClosed {
		s.bodyClosed = true
		close(s.bodyCh)
	}
}

func (s *hubStream) abort() {
	s.closeBody()
	s.cancel()
}

// RunRelayOnce executes a single authenticated outbound relay tunnel session
// until disconnect or ctx cancellation. Cleans up all stream goroutines and
// closes the WebSocket connection before returning (zero goroutine leaks).
func RunRelayOnce(
	ctx context.Context,
	relayURL *url.URL,
	subdomain string,
	token TunnelToken,
	localAddr string,
	tlsCfg *tls.Config,
) error {
	return runRelayOnce(ctx, relayURL, subdomain, token, localAddr, tlsCfg, nil)
}

func runRelayOnce(
	ctx context.Context,
	relayURL *url.URL,
	subdomain string,
	token TunnelToken,
	localAddr string,
	tlsCfg *tls.Config,
	onConnected func(),
) error {
	normLocal, err := normalizeLocalAddrString(localAddr)
	if err != nil {
		return &ConnectError{Cause: err.Error()}
	}

	wsConn, err := ConnectWebSocket(ctx, relayURL, subdomain, token, tlsCfg)
	if err != nil {
		return err
	}
	if onConnected != nil {
		onConnected()
	}

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	// Pin DialContext strictly to normLocal so no crafted URI/Host can trigger SSRF.
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(dCtx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(dCtx, "tcp", normLocal)
		},
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: LocalHeaderTimeout,
		MaxIdleConnsPerHost:   MaxConcurrentStreams,
	}
	defer transport.CloseIdleConnections()

	httpClient := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	outbox := StartWSOutbox(wsConn.Writer, wsConn, WSOutboxCap)

	// Unblock wsConn.Reader.NextEvent() when sessCtx cancels.
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		<-sessCtx.Done()
		if closeErr := wsConn.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	var activeMu sync.Mutex
	active := make(map[uint32]*hubStream)
	var streamsWG sync.WaitGroup

	removeActive := func(id uint32) *hubStream {
		activeMu.Lock()
		st := active[id]
		delete(active, id)
		activeMu.Unlock()
		return st
	}

	var runErr error
	sendClose := false

	for {
		ev, readErr := wsConn.Reader.NextEvent()
		if readErr != nil {
			if ctx.Err() != nil {
				sendClose = true
				runErr = nil
			} else if !errors.Is(readErr, io.EOF) {
				runErr = &ConnectError{Cause: fmt.Sprintf("tunnel read error: %v", readErr)}
			}
			break
		}
		switch ev.Kind {
		case WSEventPing:
			_, _ = outbox.TrySend(WSOutbound{Kind: WSEventPong, Payload: ev.Payload})
		case WSEventPong:
		case WSEventClose:
			goto cleanup
		case WSEventBinary:
			frame, decErr := DecodeTunnelFrame(ev.Payload)
			if decErr != nil {
				runErr = &ConnectError{Cause: fmt.Sprintf("invalid tunnel frame: %v", decErr)}
				goto cleanup
			}
			handleHubIncomingFrame(
				sessCtx,
				frame,
				&activeMu,
				active,
				&streamsWG,
				removeActive,
				httpClient,
				normLocal,
				outbox,
			)
		}
	}

cleanup:
	sessCancel()

	activeMu.Lock()
	remaining := make([]*hubStream, 0, len(active))
	for id, st := range active {
		remaining = append(remaining, st)
		delete(active, id)
	}
	activeMu.Unlock()
	for _, st := range remaining {
		st.abort()
	}

	outbox.CloseAndDrain(WriterShutdownGrace, sendClose)
	streamsWG.Wait()
	<-watchDone
	return runErr
}

func handleHubIncomingFrame(
	sessCtx context.Context,
	frame TunnelFrame,
	activeMu *sync.Mutex,
	active map[uint32]*hubStream,
	streamsWG *sync.WaitGroup,
	removeActive func(uint32) *hubStream,
	httpClient *http.Client,
	normLocal string,
	outbox *WSOutbox,
) {
	switch frame.Tag {
	case TagReqHead:
		if frame.ReqHead == nil {
			outbox.TrySendRst(frame.ID, "malformed request head")
			return
		}
		activeMu.Lock()
		if len(active) >= MaxConcurrentStreams {
			activeMu.Unlock()
			outbox.TrySendRst(frame.ID, "hub stream limit reached")
			return
		}
		if _, dup := active[frame.ID]; dup {
			activeMu.Unlock()
			return
		}
		reqCtx, reqCancel := context.WithCancel(sessCtx)
		st := &hubStream{
			bodyCh: make(chan []byte, StreamBodyCap),
			cancel: reqCancel,
		}
		active[frame.ID] = st
		activeMu.Unlock()

		head := *frame.ReqHead
		streamsWG.Add(1)
		go func(streamID uint32, h ReqHead, s *hubStream) {
			defer streamsWG.Done()
			defer func() {
				removeActive(streamID)
				s.abort()
			}()
			proxyLocalRequest(reqCtx, streamID, h, s, httpClient, normLocal, outbox)
		}(frame.ID, head, st)

	case TagReqBody:
		activeMu.Lock()
		st := active[frame.ID]
		activeMu.Unlock()
		if st == nil {
			return
		}
		st.mu.Lock()
		st.bodyBytes += int64(len(frame.Data))
		overLimit := st.bodyBytes > MaxRequestBodyBytes
		st.mu.Unlock()
		if overLimit {
			if removed := removeActive(frame.ID); removed != nil {
				removed.abort()
			}
			outbox.TrySendRst(frame.ID, "request body exceeds limit")
			return
		}
		delivered, closed := st.trySendBody(frame.Data)
		if !delivered {
			if removed := removeActive(frame.ID); removed != nil {
				removed.abort()
			}
			if closed {
				outbox.TrySendRst(frame.ID, "upstream closed")
			} else {
				outbox.TrySendRst(frame.ID, "stream request buffer full")
			}
		}

	case TagReqEnd:
		activeMu.Lock()
		st := active[frame.ID]
		activeMu.Unlock()
		if st != nil {
			st.closeBody()
		}

	case TagRst:
		if removed := removeActive(frame.ID); removed != nil {
			removed.abort()
		}

	case TagResHead, TagResBody, TagResEnd:
		// Hub ignores server-only response tags.
	}
}

func isValidHTTPMethod(m string) bool {
	if m == "" || len(m) > 32 {
		return false
	}
	for i := range len(m) {
		c := m[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

func sanitizeRequestURI(raw string) (string, error) {
	for i := range len(raw) {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", errors.New("request URI contains control characters")
		}
	}
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	return raw, nil
}

func proxyLocalRequest(
	ctx context.Context,
	id uint32,
	head ReqHead,
	st *hubStream,
	httpClient *http.Client,
	normLocal string,
	outbox *WSOutbox,
) {
	if !isValidHTTPMethod(head.Method) {
		outbox.SendRst(ctx, id, "invalid HTTP method")
		return
	}
	uri, err := sanitizeRequestURI(head.URI)
	if err != nil {
		outbox.SendRst(ctx, id, err.Error())
		return
	}
	parsedURI, err := url.ParseRequestURI(uri)
	if err != nil {
		outbox.SendRst(ctx, id, "invalid request URI")
		return
	}
	targetURL := &url.URL{
		Scheme:   "http",
		Host:     normLocal,
		Path:     parsedURI.Path,
		RawPath:  parsedURI.RawPath,
		RawQuery: parsedURI.RawQuery,
	}

	filteredReqHeaders := FilterRequestHeaders(head.Headers)
	var contentLen int64 = -1
	for _, h := range filteredReqHeaders {
		if strings.EqualFold(h[0], "content-length") {
			if n, parseErr := strconv.ParseInt(strings.TrimSpace(h[1]), 10, 64); parseErr == nil && n >= 0 {
				contentLen = n
			}
		}
	}

	useNoBody := contentLen == 0 || (contentLen < 0 && (head.Method == http.MethodGet || head.Method == http.MethodHead))
	var reqBody io.Reader
	if useNoBody {
		reqBody = http.NoBody
	} else {
		pipeCtx, pipeCancel := context.WithCancel(ctx)
		pr, pw := io.Pipe()
		pipeDone := make(chan struct{})
		go func() {
			defer close(pipeDone)
			defer func() {
				if closeErr := pw.Close(); closeErr != nil {
					_ = closeErr
				}
			}()
			for {
				select {
				case <-pipeCtx.Done():
					_ = pw.CloseWithError(pipeCtx.Err())
					return
				case chunk, open := <-st.bodyCh:
					if !open {
						return
					}
					if len(chunk) > 0 {
						if _, writeErr := pw.Write(chunk); writeErr != nil {
							return
						}
					}
				}
			}
		}()
		defer func() {
			pipeCancel()
			if closeErr := pr.Close(); closeErr != nil {
				_ = closeErr
			}
			<-pipeDone
		}()
		reqBody = pr
	}

	req, err := http.NewRequestWithContext(ctx, head.Method, targetURL.String(), reqBody)
	if err != nil {
		outbox.SendRst(ctx, id, "invalid local request")
		return
	}
	if contentLen > 0 {
		req.ContentLength = contentLen
	}
	for _, h := range filteredReqHeaders {
		if h[0] == "" {
			continue
		}
		if strings.EqualFold(h[0], "host") {
			req.Host = h[1]
			continue
		}
		req.Header.Add(h[0], h[1])
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			outbox.SendRst(ctx, id, fmt.Sprintf("upstream error: %v", err))
		}
		return
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	rawRespHeaders := make([]HeaderPair, 0, len(resp.Header))
	for k, vals := range resp.Header {
		for _, v := range vals {
			rawRespHeaders = append(rawRespHeaders, HeaderPair{strings.ToLower(k), v})
		}
	}
	filteredRespHeaders := FilterResponseHeaders(rawRespHeaders)

	status := uint16(http.StatusBadGateway)
	if resp.StatusCode >= 100 && resp.StatusCode <= 599 {
		status = uint16(resp.StatusCode) // #nosec G115 -- bounded 100..599
	}
	if !outbox.SendFrame(ctx, TunnelFrame{
		Tag: TagResHead,
		ID:  id,
		ResHead: &ResHead{
			Status:  status,
			Headers: filteredRespHeaders,
		},
	}) {
		return
	}

	buf := make([]byte, BodyChunkSize)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			if !outbox.SendFrame(ctx, TunnelFrame{Tag: TagResBody, ID: id, Data: chunk}) {
				return
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			if ctx.Err() == nil {
				outbox.SendRst(ctx, id, fmt.Sprintf("upstream stream error: %v", readErr))
			}
			return
		}
	}

	_ = outbox.SendFrame(ctx, TunnelFrame{Tag: TagResEnd, ID: id})
}

func superviseRelay(
	ctx context.Context,
	relayURL *url.URL,
	subdomain string,
	token TunnelToken,
	localAddr string,
	tlsCfg *tls.Config,
	observer TunnelObserver,
) {
	backoff := 250 * time.Millisecond
	maxBackoff := 30 * time.Second
	attempt := 0

	for ctx.Err() == nil {
		state := TunnelStateConnecting
		if attempt > 0 {
			state = TunnelStateReconnecting
		}
		attempt++
		emitTunnelEvent(observer, TunnelEvent{State: state})

		started := time.Now()
		connected := false
		err := runRelayOnce(ctx, relayURL, subdomain, token, localAddr, tlsCfg, func() {
			connected = true
			emitTunnelEvent(observer, TunnelEvent{
				State:       TunnelStateConnected,
				ConnectedAt: time.Now().UTC(),
			})
		})
		if ctx.Err() != nil {
			emitTunnelEvent(observer, TunnelEvent{State: TunnelStateStopped})
			return
		}
		var ce *ConnectError
		rejected := errors.As(err, &ce) && ce.Rejected
		errMsg := ""
		if err != nil {
			errMsg = SanitizeTunnelError(err.Error(), token)
		} else {
			errMsg = "relay closed connection"
		}
		switch {
		case rejected:
			emitTunnelEvent(observer, TunnelEvent{
				State: TunnelStateError,
				Err:   errMsg,
			})
			backoff = maxBackoff
		case connected:
			emitTunnelEvent(observer, TunnelEvent{
				State: TunnelStateReconnecting,
				Err:   errMsg,
			})
		default:
			emitTunnelEvent(observer, TunnelEvent{
				State: TunnelStateError,
				Err:   errMsg,
			})
		}
		if time.Since(started) >= 30*time.Second {
			backoff = 250 * time.Millisecond
		}
		if waitBackoff(ctx, backoff) {
			emitTunnelEvent(observer, TunnelEvent{State: TunnelStateStopped})
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
	emitTunnelEvent(observer, TunnelEvent{State: TunnelStateStopped})
}
