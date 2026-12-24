//go:build unix

package overlay

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// DefaultPort is the default loopback port for `mxtp t3-overlay`.
const DefaultPort uint16 = catalog.DefaultT3OverlayPort

const (
	gatewayRelDir       = ".local/state/mixtape-client/gateway"
	t3ThemesRecordRel   = ".local/state/mixtape-client/t3-themes.json"
	maxConfigFileBytes  = 1024 * 1024
	maxStateFileBytes   = 4 * 1024 * 1024
	maxGatewayTokenSize = 16 * 1024
)

// SecretToken wraps sensitive bearer/gateway token material with value receivers
// on String/GoString/MarshalJSON/MarshalText so secrets never leak into logs or JSON.
type SecretToken struct {
	raw *crypto.SecretBytes
}

// NewSecretToken wraps token in a redacted SecretToken.
func NewSecretToken(token string) SecretToken {
	return SecretToken{raw: crypto.NewSecretBytes([]byte(token))}
}

// Expose returns the raw token string for explicit auth headers or constant-time checks.
func (s SecretToken) Expose() string {
	if s.raw == nil {
		return ""
	}
	return string(s.raw.Bytes())
}

// Bytes returns the underlying secret byte slice (nil if zeroed/empty).
func (s SecretToken) Bytes() []byte {
	if s.raw == nil {
		return nil
	}
	return s.raw.Bytes()
}

// IsEmpty reports whether the token has zero length.
func (s SecretToken) IsEmpty() bool {
	return s.raw == nil || s.raw.Len() == 0
}

// Zero clears secret bytes from memory.
func (s SecretToken) Zero() {
	if s.raw != nil {
		s.raw.Zero()
	}
}

// String implements fmt.Stringer and always redacts secret material.
func (s SecretToken) String() string { return "<redacted>" }

// GoString implements fmt.GoStringer and always redacts secret material.
func (s SecretToken) GoString() string { return "overlay.SecretToken(<redacted>)" }

// MarshalJSON always refuses to serialize secret tokens.
func (s SecretToken) MarshalJSON() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// MarshalText always refuses to serialize secret tokens.
func (s SecretToken) MarshalText() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// Paths holds standard Mixtape client file locations for one user home directory
// (matching crates/mixtape-client/src/config.rs::Paths).
type Paths struct {
	Home            string
	Config          string
	State           string
	Sources         string
	BuiltinT3Themes string
	Replaced        string
	LastUpdate      string
	T3OverlayKey    string
}

// NewPaths returns the canonical Mixtape client paths rooted under home.
func NewPaths(home string) Paths {
	return Paths{
		Home:            home,
		Config:          filepath.Join(home, ".config", "mixtape", "client.toml"),
		State:           filepath.Join(home, ".local", "state", "mixtape-client", "state.json"),
		Sources:         filepath.Join(home, ".local", "share", "mixtape", "sources"),
		BuiltinT3Themes: filepath.Join(home, ".local", "share", "mixtape", "builtin-t3-themes"),
		Replaced:        filepath.Join(home, ".local", "state", "mixtape-client", "replaced"),
		LastUpdate:      filepath.Join(home, ".local", "state", "mixtape-client", "last-update.json"),
		T3OverlayKey:    filepath.Join(home, ".local", "state", "mixtape-client", "t3-overlay-key.bin"),
	}
}

// StateDir returns the parent directory of State (falling back to Home).
func (p Paths) StateDir() string {
	if p.State == "" {
		return p.Home
	}
	dir := filepath.Dir(p.State)
	if dir == "" || dir == "." {
		return p.Home
	}
	return dir
}

// T3Config holds the optional `[t3]` section of `~/.config/mixtape/client.toml`.
type T3Config struct {
	Overlay            bool
	OverlayPort        uint16
	OverlayFrontendDir string
}

// DefaultT3Config returns the default `[t3]` settings (disabled, port 47391).
func DefaultT3Config() T3Config {
	return T3Config{
		Overlay:     false,
		OverlayPort: DefaultPort,
	}
}

func validateRawFrontendDir(raw string) error {
	if raw == "" {
		return nil
	}
	for i := range len(raw) {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return errors.New("must not contain control characters")
		}
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return errors.New("must not contain control characters")
		}
	}
	if strings.ContainsRune(raw, '\\') {
		return errors.New("must not contain backslashes")
	}
	for seg := range strings.SplitSeq(raw, "/") {
		if seg == ".." {
			return errors.New("must not contain '..' path segments")
		}
	}
	switch {
	case strings.HasPrefix(raw, "~/"):
		rest := strings.TrimPrefix(raw, "~/")
		if strings.Trim(rest, "/") == "" || filepath.Clean(rest) == "." {
			return errors.New("must name a subdirectory under ~/")
		}
		return nil
	case strings.HasPrefix(raw, "/"):
		if filepath.Clean(raw) == "/" {
			return errors.New("must not be filesystem root '/'")
		}
		return nil
	default:
		return errors.New("must be an absolute path or start with '~/'")
	}
}

// ResolveFrontendDir validates raw and expands a leading "~/" against home.
// Returns "" when raw is empty.
func ResolveFrontendDir(home, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if err := validateRawFrontendDir(raw); err != nil {
		return "", fmt.Errorf("invalid frontend directory: %w", err)
	}
	if strings.HasPrefix(raw, "~/") {
		if home == "" || !filepath.IsAbs(home) {
			return "", errors.New("invalid frontend directory: home directory must be an absolute path")
		}
		for i := range len(home) {
			if home[i] < 0x20 || home[i] == 0x7f {
				return "", errors.New("invalid frontend directory: home directory contains control characters")
			}
		}
		if strings.ContainsRune(home, '\\') {
			return "", errors.New("invalid frontend directory: home directory contains backslashes")
		}
		for seg := range strings.SplitSeq(home, "/") {
			if seg == ".." {
				return "", errors.New("invalid frontend directory: home directory contains '..'")
			}
		}
		rest := strings.TrimPrefix(raw, "~/")
		cleaned := filepath.Clean(filepath.Join(home, rest))
		if !filepath.IsAbs(cleaned) || cleaned == "/" {
			return "", errors.New("invalid frontend directory: resolved path must be an absolute non-root directory")
		}
		return cleaned, nil
	}
	cleaned := filepath.Clean(raw)
	if !filepath.IsAbs(cleaned) || cleaned == "/" {
		return "", errors.New("invalid frontend directory: must be an absolute non-root directory")
	}
	return cleaned, nil
}

// ParseT3Config parses the optional `[t3]` table from a client.toml string.
func ParseT3Config(tomlText string) (T3Config, error) {
	cfg := DefaultT3Config()
	inT3 := false
	for line := range strings.SplitSeq(tomlText, "\n") {
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			sec := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			inT3 = sec == "t3"
			continue
		}
		if !inT3 {
			continue
		}
		key, rawVal, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		k := strings.TrimSpace(key)
		v := strings.TrimSpace(rawVal)
		switch k {
		case "overlay":
			switch v {
			case "true":
				cfg.Overlay = true
			case "false":
				cfg.Overlay = false
			default:
				return T3Config{}, fmt.Errorf("isn't valid: [t3].overlay must be true or false")
			}
		case "overlay_port":
			n, err := strconv.ParseUint(v, 10, 16)
			if err != nil || n == 0 {
				return T3Config{}, fmt.Errorf("isn't valid: [t3].overlay_port must be between 1 and 65535")
			}
			cfg.OverlayPort = uint16(n)
		case "overlay_frontend_dir":
			s, okStr := unquoteTOML(v)
			if !okStr {
				return T3Config{}, fmt.Errorf("isn't valid: [t3].overlay_frontend_dir must be a quoted string")
			}
			if err := validateRawFrontendDir(s); err != nil {
				return T3Config{}, fmt.Errorf("isn't valid: [t3].overlay_frontend_dir %w", err)
			}
			cfg.OverlayFrontendDir = s
		}
	}
	return cfg, nil
}

// LoadT3Config reads the optional `[t3]` table from configPath. Returns DefaultT3Config
// when the file or `[t3]` section is absent.
func LoadT3Config(configPath string) (T3Config, error) {
	data, err := safefs.ReadBoundedRegular(configPath, maxConfigFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultT3Config(), nil
		}
		return T3Config{}, fmt.Errorf("can't read %s: %w", configPath, err)
	}
	cfg, err := ParseT3Config(string(data))
	if err != nil {
		return T3Config{}, fmt.Errorf("%s %w", configPath, err)
	}
	return cfg, nil
}

// UpdateT3Config atomically updates `[t3]` in configPath while preserving all other keys,
// sections, and comments verbatim. Refuses symlinks and writes mode 0600 via safefs.
func UpdateT3Config(configPath string, mutate func(*T3Config)) (T3Config, error) {
	if err := safefs.CheckNoSymlinksAlong(configPath); err != nil {
		return T3Config{}, err
	}
	existing := ""
	existed := false
	data, err := safefs.ReadBoundedRegular(configPath, maxConfigFileBytes)
	if err == nil {
		existing = string(data)
		existed = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return T3Config{}, fmt.Errorf("can't read %s: %w", configPath, err)
	}

	cfg, err := ParseT3Config(existing)
	if err != nil {
		return T3Config{}, fmt.Errorf("%s %w", configPath, err)
	}
	mutate(&cfg)
	if cfg.OverlayPort == 0 {
		return T3Config{}, errors.New("[t3].overlay_port must be between 1 and 65535")
	}
	if err := validateRawFrontendDir(cfg.OverlayFrontendDir); err != nil {
		return T3Config{}, fmt.Errorf("[t3].overlay_frontend_dir %w", err)
	}

	next := upsertT3Section(existing, cfg)
	if existed && next == existing {
		return cfg, nil
	}
	if err := ensurePrivateDir(filepath.Dir(configPath), 0o700); err != nil {
		return T3Config{}, err
	}
	if err := safefs.WriteAtomicPath(configPath, []byte(next), 0o600); err != nil {
		return T3Config{}, fmt.Errorf("can't write %s: %w", configPath, err)
	}
	return cfg, nil
}

func upsertT3Section(existing string, cfg T3Config) string {
	lines := strings.Split(existing, "\n")
	if strings.HasSuffix(existing, "\n") {
		lines = lines[:len(lines)-1]
	}

	t3Start := -1
	t3End := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			sec := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			if sec == "t3" {
				t3Start = i
				continue
			}
			if t3Start >= 0 {
				t3End = i
				break
			}
		}
	}

	overlayLine := fmt.Sprintf("overlay = %t", cfg.Overlay)
	portLine := fmt.Sprintf("overlay_port = %d", cfg.OverlayPort)
	frontendDirLine := ""
	if cfg.OverlayFrontendDir != "" {
		frontendDirLine = "overlay_frontend_dir = " + strconv.Quote(cfg.OverlayFrontendDir)
	}

	if t3Start < 0 {
		var out []string
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) > 0 {
			out = append(out, lines...)
			out = append(out, "")
		}
		out = append(out, "[t3]", overlayLine)
		if cfg.OverlayPort != DefaultPort {
			out = append(out, portLine)
		}
		if frontendDirLine != "" {
			out = append(out, frontendDirLine)
		}
		return strings.Join(out, "\n") + "\n"
	}

	section := make([]string, 0, t3End-t3Start+3)
	sawOverlay := false
	sawPort := false
	sawFrontendDir := false
	for i := t3Start; i < t3End; i++ {
		trimmed := strings.TrimSpace(stripTOMLComment(lines[i]))
		if k, _, ok := strings.Cut(trimmed, "="); ok && i > t3Start {
			switch strings.TrimSpace(k) {
			case "overlay":
				section = append(section, overlayLine)
				sawOverlay = true
				continue
			case "overlay_port":
				section = append(section, portLine)
				sawPort = true
				continue
			case "overlay_frontend_dir":
				if frontendDirLine != "" {
					section = append(section, frontendDirLine)
				}
				sawFrontendDir = true
				continue
			}
		}
		section = append(section, lines[i])
	}
	// Trim trailing blank lines inside [t3] before appending missing keys.
	var trailingBlanks []string
	for len(section) > 1 && strings.TrimSpace(section[len(section)-1]) == "" {
		trailingBlanks = append(trailingBlanks, section[len(section)-1])
		section = section[:len(section)-1]
	}
	if !sawOverlay {
		section = append(section, overlayLine)
	}
	if !sawPort && cfg.OverlayPort != DefaultPort {
		section = append(section, portLine)
	}
	if !sawFrontendDir && frontendDirLine != "" {
		section = append(section, frontendDirLine)
	}
	section = append(section, trailingBlanks...)

	out := make([]string, 0, len(lines)+2)
	out = append(out, lines[:t3Start]...)
	out = append(out, section...)
	out = append(out, lines[t3End:]...)
	return strings.Join(out, "\n") + "\n"
}

type clientConfigBasic struct {
	hub      string
	clientID string
	machine  string
}

func loadClientConfigBasic(configPath string) (clientConfigBasic, bool) {
	data, err := safefs.ReadBoundedRegular(configPath, maxConfigFileBytes)
	if err != nil {
		return clientConfigBasic{}, false
	}
	var out clientConfigBasic
	inTop := true
	for line := range strings.SplitSeq(string(data), "\n") {
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			inTop = false
			continue
		}
		if !inTop {
			continue
		}
		key, rawVal, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		k := strings.TrimSpace(key)
		v := strings.TrimSpace(rawVal)
		switch k {
		case "hub":
			if s, okStr := unquoteTOML(v); okStr {
				out.hub = strings.TrimRight(s, "/")
			}
		case "client_id":
			if s, okStr := unquoteTOML(v); okStr {
				out.clientID = strings.TrimSpace(s)
			}
		case "machine":
			if s, okStr := unquoteTOML(v); okStr {
				out.machine = s
			}
		}
	}
	return out, out.hub != ""
}

type clientStateBasic struct {
	LastApplied      *uint64               `json:"last_applied"`
	LastContactError *catalog.ContactError `json:"last_contact_error"`
}

func loadClientStateBasic(statePath string) (clientStateBasic, bool) {
	data, err := safefs.ReadBoundedRegular(statePath, maxStateFileBytes)
	if err != nil {
		return clientStateBasic{}, false
	}
	var st clientStateBasic
	if err := json.Unmarshal(data, &st); err != nil {
		return clientStateBasic{}, false
	}
	return st, true
}

// LastUpdate mirrors ~/.local/state/mixtape-client/last-update.json.
type LastUpdate struct {
	Number   uint64   `json:"number"`
	At       uint64   `json:"at"`
	Summary  []string `json:"summary"`
	Lines    []string `json:"lines"`
	Problems []string `json:"problems"`
}

func loadLastUpdate(path string) (LastUpdate, bool) {
	data, err := safefs.ReadBoundedRegular(path, maxStateFileBytes)
	if err != nil {
		return LastUpdate{}, false
	}
	var u LastUpdate
	if err := json.Unmarshal(data, &u); err != nil {
		return LastUpdate{}, false
	}
	return u, true
}

func saveLastUpdate(path string, u LastUpdate) error {
	raw, err := json.MarshalIndent(u, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := ensurePrivateDir(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return safefs.WriteAtomicPath(path, raw, 0o600)
}

func ensurePrivateDir(dir string, perm os.FileMode) error {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, perm); err != nil {
		return fmt.Errorf("couldn't create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, perm); err != nil {
		return fmt.Errorf("couldn't secure %s: %w", dir, err)
	}
	return nil
}

func stripTOMLComment(line string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := range len(line) {
		b := line[i]
		if escaped {
			escaped = false
			continue
		}
		switch {
		case inDouble:
			switch b {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
		case inSingle:
			if b == '\'' {
				inSingle = false
			}
		default:
			switch b {
			case '"':
				inDouble = true
			case '\'':
				inSingle = true
			case '#':
				return line[:i]
			}
		}
	}
	return line
}

func unquoteTOML(raw string) (string, bool) {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		var b strings.Builder
		inner := raw[1 : len(raw)-1]
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' && i+1 < len(inner) {
				i++
				switch inner[i] {
				case '"', '\\':
					b.WriteByte(inner[i])
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte('\\')
					b.WriteByte(inner[i])
				}
			} else {
				b.WriteByte(inner[i])
			}
		}
		return b.String(), true
	}
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return raw[1 : len(raw)-1], true
	}
	return "", false
}
