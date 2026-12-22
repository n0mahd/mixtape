package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/overlay"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// HowToPair is the user-facing pairing instruction shown when a login is unpaired.
const HowToPair = "To pair, choose Pair on the hub's Machines page and run the command it shows on this machine, or run `mxtp pair <hub-url> <code>`."

// DefaultCDPPort is the default loopback DevTools port for cookie sink injection.
const DefaultCDPPort uint16 = catalog.DefaultCDPPort

// DefaultT3OverlayPort is the default loopback port for `mxtp t3-overlay`.
const DefaultT3OverlayPort uint16 = catalog.DefaultT3OverlayPort

const maxConfigBytes int64 = 2 * 1024 * 1024
const maxStateBytes int64 = 4 * 1024 * 1024

// Paths holds every filesystem path used by mxtp, derived from the login's HOME.
type Paths struct {
	Home             string
	Config           string
	CLI              string
	State            string
	Sources          string
	BuiltinSkills    string
	BuiltinT3Themes  string
	Replaced         string
	LastUpdate       string
	UI               string
	Outbox           string
	Overrides        string
	BuiltinHooks     string
	Artifacts        string
	Preview          string
	T3OverlayKey     string
	DreamLock        string
	DreamLastAttempt string
	DreamLastCheck   string
	CookiesState     string
}

// NewPaths derives all mxtp paths from home.
func NewPaths(home string) Paths {
	return Paths{
		Home:             home,
		Config:           filepath.Join(home, ".config", "mixtape", "client.toml"),
		CLI:              filepath.Join(home, ".config", "mixtape", "cli.toml"),
		State:            filepath.Join(home, ".local", "state", "mixtape-client", "state.json"),
		Sources:          filepath.Join(home, ".local", "share", "mixtape", "sources"),
		BuiltinSkills:    filepath.Join(home, ".local", "share", "mixtape", "builtin-skills"),
		BuiltinT3Themes:  filepath.Join(home, ".local", "share", "mixtape", "builtin-t3-themes"),
		Replaced:         filepath.Join(home, ".local", "state", "mixtape-client", "replaced"),
		LastUpdate:       filepath.Join(home, ".local", "state", "mixtape-client", "last-update.json"),
		UI:               filepath.Join(home, ".local", "state", "mixtape-client", "ui"),
		Outbox:           filepath.Join(home, ".local", "state", "mixtape-client", "outbox"),
		Overrides:        filepath.Join(home, ".config", "mixtape", "overrides.toml"),
		BuiltinHooks:     filepath.Join(home, ".local", "share", "mixtape", "builtin-hooks"),
		Artifacts:        filepath.Join(home, ".local", "share", "mixtape", "artifacts"),
		Preview:          filepath.Join(home, ".cache", "mixtape-client", "preview"),
		T3OverlayKey:     filepath.Join(home, ".local", "state", "mixtape-client", "t3-overlay-key.bin"),
		DreamLock:        filepath.Join(home, ".local", "state", "mixtape-client", "dream.lock"),
		DreamLastAttempt: filepath.Join(home, ".local", "state", "mixtape-client", "dream-last-attempt"),
		DreamLastCheck:   filepath.Join(home, ".local", "state", "mixtape-client", "dream-last-check"),
		CookiesState:     filepath.Join(home, ".local", "state", "mixtape-client", "cookies.json"),
	}
}

// OverlayPaths converts Paths to internal/overlay.Paths.
func (p Paths) OverlayPaths() overlay.Paths {
	return overlay.NewPaths(p.Home)
}

// DisplayPath formats path with home replaced by "~".
func DisplayPath(home, path string) string {
	cleanHome := filepath.Clean(home)
	cleanPath := filepath.Clean(path)
	if cleanPath == cleanHome {
		return "~"
	}
	prefix := cleanHome + string(filepath.Separator)
	if rest, ok := strings.CutPrefix(cleanPath, prefix); ok {
		return "~/" + filepath.ToSlash(rest)
	}
	return path
}

// CLIConfig holds admin CLI credentials (~/.config/mixtape/cli.toml).
type CLIConfig struct {
	Hub   string
	Token SecretString
}

// LoadCLIConfig reads ~/.config/mixtape/cli.toml safely via safefs.
func LoadCLIConfig(path string) (CLIConfig, error) {
	raw, err := safefs.ReadBoundedRegular(path, maxConfigBytes)
	if err != nil {
		return CLIConfig{}, fmt.Errorf(
			"can't read %s: %w. Create a CLI token in Settings → CLI tokens, then run `mxtp login <hub-url>`",
			path, err,
		)
	}
	doc, err := parseSimpleTOMLStrict(string(raw))
	if err != nil {
		return CLIConfig{}, fmt.Errorf("%s isn't valid: %w", path, err)
	}
	hub := doc.getString("", "hub")
	tok := doc.getString("", "token")
	if hub == "" || tok == "" {
		return CLIConfig{}, fmt.Errorf("%s isn't valid: missing hub or token", path)
	}
	return CLIConfig{Hub: hub, Token: NewSecretString(tok)}, nil
}

// Save writes cli.toml atomically with mode 0600 (refusing symlinked paths).
func (c CLIConfig) Save(path string) error {
	var b strings.Builder
	b.WriteString("hub = " + tomlQuote(c.Hub) + "\n")
	b.WriteString("token = " + tomlQuote(c.Token.Expose()) + "\n")
	return writePrivateConfig(path, []byte(b.String()))
}

// CookiesConfig holds the `[cookies]` table in client.toml.
type CookiesConfig struct {
	Source   bool
	Sink     bool
	CDPPort  uint16
	Browsers []string
}

// DefaultCookiesConfig returns CookiesConfig with default CDPPort.
func DefaultCookiesConfig() CookiesConfig {
	return CookiesConfig{
		CDPPort:  DefaultCDPPort,
		Browsers: []string{},
	}
}

// IsDefault reports whether c equals DefaultCookiesConfig.
func (c CookiesConfig) IsDefault() bool {
	return !c.Source && !c.Sink && (c.CDPPort == 0 || c.CDPPort == DefaultCDPPort) && len(c.Browsers) == 0
}

// Active reports whether either source or sink consent is enabled locally.
func (c CookiesConfig) Active() bool {
	return c.Source || c.Sink
}

// EffectiveCDPPort returns CDPPort or DefaultCDPPort when unset.
func (c CookiesConfig) EffectiveCDPPort() uint16 {
	if c.CDPPort == 0 {
		return DefaultCDPPort
	}
	return c.CDPPort
}

// Consent returns the wire Consent value for the hub.
func (c CookiesConfig) Consent() cookies.Consent {
	return cookies.Consent{Source: c.Source, Sink: c.Sink}
}

// ArtifactsConfig holds the `[artifacts]` table in client.toml.
type ArtifactsConfig struct {
	Mirror bool
	MaxMB  uint64
}

// DefaultArtifactsConfig returns the default Artifacts mirror configuration.
func DefaultArtifactsConfig() ArtifactsConfig {
	return ArtifactsConfig{Mirror: true, MaxMB: 2048}
}

// IsDefault reports whether a matches DefaultArtifactsConfig.
func (a ArtifactsConfig) IsDefault() bool {
	return a.Mirror && a.MaxMB == 2048
}

// MaxBytes returns MaxMB converted to bytes without overflow.
func (a ArtifactsConfig) MaxBytes() uint64 {
	const mib = 1024 * 1024
	if a.MaxMB > ^uint64(0)/mib {
		return ^uint64(0)
	}
	return a.MaxMB * mib
}

// T3Config mirrors the optional `[t3]` table in client.toml.
type T3Config = overlay.T3Config

// DefaultT3Config returns default T3Config.
func DefaultT3Config() T3Config {
	return overlay.DefaultT3Config()
}

// LoadT3Config reads the optional `[t3]` section from client.toml.
func LoadT3Config(path string) (T3Config, error) {
	return overlay.LoadT3Config(path)
}

// UpdateT3Config atomically updates `[t3]` in client.toml preserving other sections/comments.
func UpdateT3Config(path string, mutate func(*T3Config)) (T3Config, error) {
	return overlay.UpdateT3Config(path, mutate)
}

// DefaultProjectRoots returns the default project checkout search roots.
func DefaultProjectRoots() []string {
	return []string{"~/Projects"}
}

// AgentSyncEntry configures one opt-in external agent backup source in
// client.toml (`[[agents]]`). Absent by default so machines without external
// agents incur zero sync overhead.
type AgentSyncEntry struct {
	Slug         string
	Provider     string
	DataDir      string
	WorkspaceDir string
	ExternalID   string
	IntervalSecs uint32
	AllowPush    bool
}

// EffectiveIntervalSecs returns IntervalSecs when set, or DefaultPollIntervalSecs.
func (a AgentSyncEntry) EffectiveIntervalSecs() uint32 {
	if a.IntervalSecs == 0 {
		return coreagents.DefaultPollIntervalSecs
	}
	return a.IntervalSecs
}

// DataDirPath returns the expanded absolute path for a.DataDir.
func (a AgentSyncEntry) DataDirPath(home string) (string, bool) {
	if strings.TrimSpace(a.DataDir) == "" {
		return "", false
	}
	return expandHome(home, a.DataDir)
}

// WorkspaceDirPath returns the expanded absolute path for a.WorkspaceDir, if set.
func (a AgentSyncEntry) WorkspaceDirPath(home string) (string, bool) {
	if strings.TrimSpace(a.WorkspaceDir) == "" {
		return "", false
	}
	return expandHome(home, a.WorkspaceDir)
}

// DefaultRoutineSyncIntervalSecs is the default poll interval for T3 routine backup checks (5 minutes).
const DefaultRoutineSyncIntervalSecs uint32 = 300

// MinRoutineSyncIntervalSecs and MaxRoutineSyncIntervalSecs bound [routines].interval_secs.
const (
	MinRoutineSyncIntervalSecs uint32 = 30
	MaxRoutineSyncIntervalSecs uint32 = 86400
)

// RoutinesConfig holds the optional `[routines]` table in client.toml.
// T3Backup is a *bool so nil defers to Hub-synced <sources>/knowledge/mixtape/routines.toml
// while explicit true/false overrides locally on this machine.
type RoutinesConfig struct {
	T3Backup      *bool
	T3UserdataDir string
	IntervalSecs  uint32
}

// DefaultRoutinesConfig returns default RoutinesConfig (nil T3Backup defers to Hub).
func DefaultRoutinesConfig() RoutinesConfig {
	return RoutinesConfig{
		IntervalSecs: DefaultRoutineSyncIntervalSecs,
	}
}

// IsDefault reports whether r has no explicit overrides set.
func (r RoutinesConfig) IsDefault() bool {
	return r.T3Backup == nil &&
		strings.TrimSpace(r.T3UserdataDir) == "" &&
		(r.IntervalSecs == 0 || r.IntervalSecs == DefaultRoutineSyncIntervalSecs)
}

// EffectiveIntervalSecs returns IntervalSecs when set, or DefaultRoutineSyncIntervalSecs.
func (r RoutinesConfig) EffectiveIntervalSecs() uint32 {
	if r.IntervalSecs == 0 {
		return DefaultRoutineSyncIntervalSecs
	}
	return r.IntervalSecs
}

// T3UserdataDirPath returns the expanded absolute path for r.T3UserdataDir, if set.
func (r RoutinesConfig) T3UserdataDirPath(home string) (string, bool) {
	if strings.TrimSpace(r.T3UserdataDir) == "" {
		return "", false
	}
	return expandHome(home, r.T3UserdataDir)
}

// Config holds this login's pairing and local settings (~/.config/mixtape/client.toml).
type Config struct {
	Hub                string
	ClientID           string
	Token              SecretString
	Machine            string
	Adopt              []string
	ProjectRoots       []string
	MemoryStore        string
	Cookies            CookiesConfig
	Artifacts          ArtifactsConfig
	BoardRemoteActions bool
	Agents             []AgentSyncEntry
	Routines           RoutinesConfig
}

// String formats Config without revealing Token.
func (c Config) String() string {
	return fmt.Sprintf("Config{Hub:%q ClientID:%q Token:<hidden> Machine:%q}", c.Hub, c.ClientID, c.Machine)
}

// LoadConfig reads ~/.config/mixtape/client.toml safely via safefs.
func LoadConfig(path string) (Config, error) {
	raw, err := safefs.ReadBoundedRegular(path, maxConfigBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Config{}, fmt.Errorf("this login isn't paired with a hub yet. Missing %s. %s", path, HowToPair)
		}
		return Config{}, fmt.Errorf("can't read %s: %w", path, err)
	}
	cfg, parseErr := ParseConfigTOML(string(raw))
	if parseErr != nil {
		return Config{}, fmt.Errorf("%s isn't valid: %w", path, parseErr)
	}
	return cfg, nil
}

// ParseConfigTOML parses client.toml text into Config.
func ParseConfigTOML(text string) (Config, error) {
	doc, parseErr := parseSimpleTOMLStrict(text)
	if parseErr != nil {
		return Config{}, parseErr
	}
	hub := doc.getString("", "hub")
	clientID := doc.getString("", "client_id")
	tok := doc.getString("", "token")
	machine := doc.getString("", "machine")
	if hub == "" || clientID == "" || tok == "" || machine == "" {
		return Config{}, errors.New("missing required hub, client_id, token, or machine")
	}

	roots := DefaultProjectRoots()
	if doc.has("", "project_roots") {
		var err error
		roots, err = doc.getStringSliceStrict("", "project_roots")
		if err != nil {
			return Config{}, fmt.Errorf("project_roots: %w", err)
		}
	}
	var adopt []string
	if doc.has("", "adopt") {
		var err error
		adopt, err = doc.getStringSliceStrict("", "adopt")
		if err != nil {
			return Config{}, fmt.Errorf("adopt: %w", err)
		}
	}
	memStore := doc.getString("", "memory_store")
	boardRemote := doc.getBool("", "board_remote_actions", false)

	ck := DefaultCookiesConfig()
	if doc.has("cookies", "source") {
		ck.Source = doc.getBool("cookies", "source", false)
	}
	if doc.has("cookies", "sink") {
		ck.Sink = doc.getBool("cookies", "sink", false)
	}
	if doc.has("cookies", "cdp-port") {
		port := doc.getUint64("cookies", "cdp-port", uint64(DefaultCDPPort))
		if port > 65535 {
			return Config{}, fmt.Errorf("cookies.cdp-port out of range: %d", port)
		}
		ck.CDPPort = uint16(port)
	} else if doc.has("cookies", "cdp_port") {
		port := doc.getUint64("cookies", "cdp_port", uint64(DefaultCDPPort))
		if port > 65535 {
			return Config{}, fmt.Errorf("cookies.cdp_port out of range: %d", port)
		}
		ck.CDPPort = uint16(port)
	}
	if doc.has("cookies", "browsers") {
		var err error
		ck.Browsers, err = doc.getStringSliceStrict("cookies", "browsers")
		if err != nil {
			return Config{}, fmt.Errorf("cookies.browsers: %w", err)
		}
	}

	art := DefaultArtifactsConfig()
	if doc.has("artifacts", "mirror") {
		art.Mirror = doc.getBool("artifacts", "mirror", true)
	}
	if doc.has("artifacts", "max_mb") {
		art.MaxMB = doc.getUint64("artifacts", "max_mb", 2048)
	}

	rtCfg := DefaultRoutinesConfig()
	if doc.has("routines", "t3_backup") {
		rawVal := strings.TrimSpace(doc.values["routines"]["t3_backup"])
		switch rawVal {
		case "true":
			v := true
			rtCfg.T3Backup = &v
		case "false":
			v := false
			rtCfg.T3Backup = &v
		default:
			return Config{}, fmt.Errorf("routines.t3_backup must be true or false, got %q", rawVal)
		}
	}
	if doc.has("routines", "t3_userdata_dir") {
		rtCfg.T3UserdataDir = strings.TrimSpace(doc.getString("routines", "t3_userdata_dir"))
	}
	if doc.has("routines", "interval_secs") {
		cleaned := strings.ReplaceAll(strings.TrimSpace(doc.values["routines"]["interval_secs"]), "_", "")
		n, pErr := strconv.ParseUint(cleaned, 10, 32)
		if pErr != nil {
			return Config{}, fmt.Errorf("routines.interval_secs is invalid: %w", pErr)
		}
		if n != 0 && (n < uint64(MinRoutineSyncIntervalSecs) || n > uint64(MaxRoutineSyncIntervalSecs)) {
			return Config{}, fmt.Errorf("routines.interval_secs must be 0 or between %d and %d", MinRoutineSyncIntervalSecs, MaxRoutineSyncIntervalSecs)
		}
		if n == 0 {
			rtCfg.IntervalSecs = DefaultRoutineSyncIntervalSecs
		} else {
			rtCfg.IntervalSecs = uint32(n)
		}
	}

	var agentEntries []AgentSyncEntry
	seenAgentSlugs := make(map[string]struct{}, len(doc.arrays["agents"]))
	for i, rawEntry := range doc.arrays["agents"] {
		slugRaw := strings.TrimSpace(unquoteTOMLString(rawEntry["slug"]))
		slug, slugErr := kernel.NewSlug(slugRaw)
		if slugErr != nil {
			return Config{}, fmt.Errorf("agents[%d].slug %q is invalid: %w", i, slugRaw, slugErr)
		}
		if _, dup := seenAgentSlugs[string(slug)]; dup {
			return Config{}, fmt.Errorf("agents[%d].slug %q is duplicated", i, slug)
		}
		seenAgentSlugs[string(slug)] = struct{}{}
		provRaw := strings.TrimSpace(unquoteTOMLString(rawEntry["provider"]))
		if provRaw == "" {
			provRaw = string(coreagents.ProviderOpenBot)
		}
		prov, provErr := coreagents.ParseProviderKind(provRaw)
		if provErr != nil {
			return Config{}, fmt.Errorf("agents[%d].provider: %w", i, provErr)
		}
		dataDir := strings.TrimSpace(unquoteTOMLString(rawEntry["data_dir"]))
		if dataDir == "" {
			return Config{}, fmt.Errorf("agents[%d].data_dir is required", i)
		}
		wsDir := strings.TrimSpace(unquoteTOMLString(rawEntry["workspace_dir"]))
		extID := strings.TrimSpace(unquoteTOMLString(rawEntry["external_id"]))
		var intervalSecs uint32
		if rawInt, hasInt := rawEntry["interval_secs"]; hasInt {
			cleaned := strings.ReplaceAll(strings.TrimSpace(rawInt), "_", "")
			n, pErr := strconv.ParseUint(cleaned, 10, 32)
			if pErr != nil {
				return Config{}, fmt.Errorf("agents[%d].interval_secs is invalid: %w", i, pErr)
			}
			if n != 0 && (n < uint64(coreagents.MinPollIntervalSecs) || n > uint64(coreagents.MaxPollIntervalSecs)) {
				return Config{}, fmt.Errorf("agents[%d].interval_secs must be 0 or between %d and %d", i, coreagents.MinPollIntervalSecs, coreagents.MaxPollIntervalSecs)
			}
			intervalSecs = uint32(n)
		}
		var allowPush bool
		if rawPush, hasPush := rawEntry["allow_push"]; hasPush {
			switch strings.TrimSpace(rawPush) {
			case "true":
				allowPush = true
			case "false":
				allowPush = false
			default:
				return Config{}, fmt.Errorf("agents[%d].allow_push must be true or false, got %q", i, strings.TrimSpace(rawPush))
			}
		}
		agentEntries = append(agentEntries, AgentSyncEntry{
			Slug:         string(slug),
			Provider:     prov.ID(),
			DataDir:      dataDir,
			WorkspaceDir: wsDir,
			ExternalID:   extID,
			IntervalSecs: intervalSecs,
			AllowPush:    allowPush,
		})
	}

	return Config{
		Hub:                hub,
		ClientID:           clientID,
		Token:              NewSecretString(tok),
		Machine:            machine,
		Adopt:              adopt,
		ProjectRoots:       roots,
		MemoryStore:        memStore,
		Cookies:            ck,
		Artifacts:          art,
		BoardRemoteActions: boardRemote,
		Agents:             agentEntries,
		Routines:           rtCfg,
	}, nil
}

// Save writes client.toml atomically (0600), preserving comments and any existing
// unknown or `[t3]` sections when updating an existing file.
func (c Config) Save(path string) error {
	existing, err := safefs.ReadBoundedRegular(path, maxConfigBytes)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("can't inspect %s: %w", path, err)
	}
	rendered := renderConfigTOML(string(existing), c)
	return writePrivateConfig(path, []byte(rendered))
}

// AdoptRoots returns expanded absolute paths for Config.Adopt.
func (c Config) AdoptRoots(home string) []string {
	out := make([]string, 0, len(c.Adopt))
	for _, a := range c.Adopt {
		if p, ok := expandHome(home, a); ok {
			out = append(out, p)
		}
	}
	return out
}

// ProjectRootPaths returns expanded absolute paths for Config.ProjectRoots.
func (c Config) ProjectRootPaths(home string) []string {
	out := make([]string, 0, len(c.ProjectRoots))
	for _, r := range c.ProjectRoots {
		if p, ok := expandHome(home, r); ok {
			out = append(out, p)
		}
	}
	return out
}

// MemoryStorePath returns the expanded absolute path for Config.MemoryStore, if set.
func (c Config) MemoryStorePath(home string) (string, bool) {
	if c.MemoryStore == "" {
		return "", false
	}
	return expandHome(home, c.MemoryStore)
}

// SandboxPathResult holds either a systemd-safe directory path or the reason it cannot be named.
type SandboxPathResult struct {
	Path string
	Err  string
}

// OutsideHomeWrites returns project_roots and memory_store directories outside home
// that need ReadWritePaths= entries under Linux ProtectSystem=strict.
func (c Config) OutsideHomeWrites(home string) []SandboxPathResult {
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		realHome = home
	}
	candidates := c.ProjectRootPaths(home)
	if ms, ok := c.MemoryStorePath(home); ok {
		candidates = append(candidates, ms)
	}
	var out []SandboxPathResult
	for _, p := range candidates {
		resolved, resErr := filepath.EvalSymlinks(p)
		if resErr != nil {
			resolved = p
		}
		if hasPathPrefix(resolved, home) || hasPathPrefix(resolved, realHome) {
			continue
		}
		res := validateSandboxPath(resolved)
		if !slices.Contains(out, res) {
			out = append(out, res)
		}
	}
	return out
}

// UnitLine formats a systemd ReadWritePaths= directive for a validated path.
func UnitLine(path string) string {
	return "ReadWritePaths=-" + path
}

func validateSandboxPath(p string) SandboxPathResult {
	if !filepath.IsAbs(p) || p == "/" || strings.Contains(p, "..") {
		return SandboxPathResult{Err: fmt.Sprintf("%s isn't a plain absolute folder", p)}
	}
	for _, r := range p {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '"' || r == '\'' || r == '\\' || r == '%' {
			return SandboxPathResult{Err: fmt.Sprintf("%s holds %q, which systemd would misread", p, r)}
		}
	}
	trimmed := strings.TrimRight(p, "/")
	if trimmed == "" {
		return SandboxPathResult{Err: fmt.Sprintf("%s isn't a plain absolute folder", p)}
	}
	return SandboxPathResult{Path: trimmed}
}

func hasPathPrefix(path, prefix string) bool {
	cp := filepath.Clean(path)
	cpre := filepath.Clean(prefix)
	if cp == cpre {
		return true
	}
	return strings.HasPrefix(cp, cpre+string(filepath.Separator))
}

func expandHome(home, raw string) (string, bool) {
	var p string
	switch {
	case raw == "~":
		p = home
	case strings.HasPrefix(raw, "~/"):
		p = filepath.Join(home, strings.TrimPrefix(raw, "~/"))
	default:
		p = raw
	}
	if !filepath.IsAbs(p) {
		return "", false
	}
	return p, true
}

// State holds this login's trust state (~/.local/state/mixtape-client/state.json).
type State struct {
	OwnerKeys            []crypto.OwnerKey             `json:"owner_keys"`
	LastApplied          *uint64                       `json:"last_applied"`
	LastDigest           *string                       `json:"last_digest,omitempty"`
	LastProjects         []crypto.ProjectRef           `json:"last_projects,omitempty"`
	LastSources          []crypto.Source               `json:"last_sources,omitempty"`
	LastHubOKAt          *uint64                       `json:"last_hub_ok_at,omitempty"`
	LastContactError     *catalog.ContactError         `json:"last_contact_error,omitempty"`
	DelegationsNotBefore *uint64                       `json:"delegations_not_before,omitempty"`
	LastClientBuilds     map[string]crypto.ClientBuild `json:"last_client_builds,omitempty"`
}

// Clone returns a deep copy of s.
func (s State) Clone() State {
	out := State{
		OwnerKeys: slices.Clone(s.OwnerKeys),
	}
	if s.LastApplied != nil {
		v := *s.LastApplied
		out.LastApplied = &v
	}
	if s.LastDigest != nil {
		v := *s.LastDigest
		out.LastDigest = &v
	}
	out.LastProjects = slices.Clone(s.LastProjects)
	if len(s.LastSources) > 0 {
		out.LastSources = make([]crypto.Source, len(s.LastSources))
		for i, src := range s.LastSources {
			cp := src
			if src.Remote != nil {
				r := *src.Remote
				cp.Remote = &r
			}
			out.LastSources[i] = cp
		}
	}
	if s.LastHubOKAt != nil {
		v := *s.LastHubOKAt
		out.LastHubOKAt = &v
	}
	if s.LastContactError != nil {
		v := *s.LastContactError
		out.LastContactError = &v
	}
	if s.DelegationsNotBefore != nil {
		v := *s.DelegationsNotBefore
		out.DelegationsNotBefore = &v
	}
	if len(s.LastClientBuilds) > 0 {
		out.LastClientBuilds = make(map[string]crypto.ClientBuild, len(s.LastClientBuilds))
		for k, b := range s.LastClientBuilds {
			cp := b
			if b.Version != nil {
				v := *b.Version
				cp.Version = &v
			}
			out.LastClientBuilds[k] = cp
		}
	}
	return out
}

// Equal reports whether s and other are semantically identical.
func (s State) Equal(other State) bool {
	a, errA := json.Marshal(s)
	b, errB := json.Marshal(other)
	if errA != nil || errB != nil {
		return false
	}
	return string(a) == string(b)
}

// LoadState reads state.json safely via safefs.
func LoadState(path string) (State, error) {
	raw, err := safefs.ReadBoundedRegular(path, maxStateBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return State{}, fmt.Errorf("this login isn't paired with a hub yet. Missing %s. %s", path, HowToPair)
		}
		return State{}, fmt.Errorf("can't read %s: %w", path, err)
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return State{}, fmt.Errorf("%s isn't valid: %w", path, err)
	}
	if st.OwnerKeys == nil {
		st.OwnerKeys = []crypto.OwnerKey{}
	}
	return st, nil
}

// Save writes state.json atomically with mode 0600.
func (s State) Save(path string) error {
	toSave := s
	if toSave.OwnerKeys == nil {
		toSave.OwnerKeys = []crypto.OwnerKey{}
	}
	data, err := json.MarshalIndent(toSave, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writePrivateConfig(path, data)
}

// PairedState computes the initial trust state after pairing with a hub.
// Re-pairing with the same hub preserves applied release state unless the hub's
// latest release went backwards (e.g. hub reset).
func PairedState(earlier *State, ownerKeys []crypto.OwnerKey, latest *uint64) State {
	var base State
	if earlier != nil {
		keep := earlier.LastApplied == nil || (latest != nil && *latest >= *earlier.LastApplied)
		if keep {
			base = earlier.Clone()
		}
	}
	base.OwnerKeys = slices.Clone(ownerKeys)
	if base.OwnerKeys == nil {
		base.OwnerKeys = []crypto.OwnerKey{}
	}
	return base
}

// ExistingPairing holds read-only metadata about an existing client pairing.
type ExistingPairing struct {
	Origin          string
	ClientID        string
	Machine         string
	HasState        bool
	HasGatewayToken bool
}

// InspectExistingPairing inspects existing client.toml, state.json, and gateway
// token files read-only.
func InspectExistingPairing(home string) (ExistingPairing, bool) {
	paths := NewPaths(home)
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return ExistingPairing{}, false
	}
	origin, _, err := OriginAndRP(cfg.Hub)
	if err != nil {
		return ExistingPairing{}, false
	}
	_, stErr := LoadState(paths.State)
	return ExistingPairing{
		Origin:          origin,
		ClientID:        cfg.ClientID,
		Machine:         cfg.Machine,
		HasState:        stErr == nil,
		HasGatewayToken: GatewayPresent(paths.Home),
	}, true
}

func writePrivateConfig(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return fmt.Errorf("can't prepare %s: %w", dir, err)
	}
	if err := safefs.WriteAtomicPath(path, data, 0o600); err != nil {
		return fmt.Errorf("can't write %s: %w", path, err)
	}
	return nil
}

func ensurePrivateDir(dir string) error {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s is not a real directory", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if chErr := os.Chmod(dir, 0o700); chErr != nil { //nolint:gosec // private 0700 directory
			return chErr
		}
	}
	return nil
}

// --- Comment-preserving TOML helpers ---

type simpleTOML struct {
	values map[string]map[string]string
	arrays map[string][]map[string]string
}

func parseSimpleTOML(text string) simpleTOML {
	doc, err := parseSimpleTOMLStrict(text)
	if err != nil {
		return doc
	}
	return doc
}

func parseSimpleTOMLStrict(text string) (simpleTOML, error) {
	doc := simpleTOML{
		values: map[string]map[string]string{"": {}},
		arrays: map[string][]map[string]string{},
	}
	text = strings.TrimPrefix(text, "\xef\xbb\xbf")
	section := ""
	arraySection := ""
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")

	for i := 0; i < len(lines); i++ {
		lineNum := i + 1
		line := strings.TrimSpace(stripTOMLComment(lines[i]))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[[") {
			if !strings.HasSuffix(line, "]]") {
				return doc, fmt.Errorf("line %d: invalid array-of-tables header", lineNum)
			}
			sec := strings.TrimSpace(line[2 : len(line)-2])
			sec = strings.Trim(sec, `"'`)
			if sec == "" || strings.ContainsAny(sec, "[]") {
				return doc, fmt.Errorf("line %d: invalid array-of-tables header", lineNum)
			}
			arraySection = sec
			section = ""
			doc.arrays[arraySection] = append(doc.arrays[arraySection], map[string]string{})
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return doc, fmt.Errorf("line %d: invalid section header", lineNum)
			}
			sec := strings.TrimSpace(line[1 : len(line)-1])
			sec = strings.Trim(sec, `"'`)
			if sec == "" || strings.ContainsAny(sec, "[]") {
				return doc, fmt.Errorf("line %d: invalid section header", lineNum)
			}
			section = sec
			arraySection = ""
			if _, ok := doc.values[section]; !ok {
				doc.values[section] = map[string]string{}
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return doc, fmt.Errorf("line %d: expected key = value", lineNum)
		}
		key := strings.Trim(strings.TrimSpace(k), `"'`)
		if key == "" {
			return doc, fmt.Errorf("line %d: empty key", lineNum)
		}
		val := strings.TrimSpace(v)
		if val == "" {
			return doc, fmt.Errorf("line %d: missing value for %q", lineNum, key)
		}

		// Accumulate multi-line arrays (`[...]`) across subsequent lines,
		// ignoring `#` comments outside quoted strings on every line.
		if strings.HasPrefix(val, "[") {
			var acc strings.Builder
			acc.WriteString(val)
			depth, inStr, err := scanTOMLArrayChunk(val, 0)
			if err != nil {
				return doc, fmt.Errorf("line %d: %w", lineNum, err)
			}
			if inStr {
				return doc, fmt.Errorf("line %d: unterminated string in array for %q", lineNum, key)
			}
			for depth > 0 {
				i++
				if i >= len(lines) {
					return doc, fmt.Errorf("line %d: unterminated array for %q", lineNum, key)
				}
				nextLine := strings.TrimSpace(stripTOMLComment(lines[i]))
				if nextLine == "" {
					continue
				}
				acc.WriteByte(' ')
				acc.WriteString(nextLine)
				var chunkErr error
				depth, inStr, chunkErr = scanTOMLArrayChunk(nextLine, depth)
				if chunkErr != nil {
					return doc, fmt.Errorf("line %d: %w", i+1, chunkErr)
				}
				if inStr {
					return doc, fmt.Errorf("line %d: unterminated string in array for %q", i+1, key)
				}
			}
			val = strings.TrimSpace(acc.String())
		} else if strings.HasPrefix(val, `"`) || strings.HasPrefix(val, `'`) {
			if err := validateTOMLQuotedString(val); err != nil {
				return doc, fmt.Errorf("line %d: invalid string for %q: %w", lineNum, key, err)
			}
		}

		if arraySection != "" {
			arr := doc.arrays[arraySection]
			if len(arr) > 0 {
				arr[len(arr)-1][key] = val
			}
			continue
		}
		if _, ok := doc.values[section]; !ok {
			doc.values[section] = map[string]string{}
		}
		doc.values[section][key] = val
	}
	return doc, nil
}

// scanTOMLArrayChunk updates bracket nesting depth across one comment-stripped line
// of a TOML array value. Returns an error if extra tokens appear after depth returns to 0.
func scanTOMLArrayChunk(chunk string, depth int) (int, bool, error) {
	inDouble := false
	inSingle := false
	escaped := false
	closed := false
	for i := 0; i < len(chunk); i++ {
		c := chunk[i]
		if closed {
			if c != ' ' && c != '\t' {
				return 0, false, errors.New("unexpected trailing characters after closing ']'")
			}
			continue
		}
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
		case '[':
			depth++
		case ']':
			depth--
			if depth < 0 {
				return 0, false, errors.New("unexpected ']'")
			}
			if depth == 0 {
				closed = true
			}
		}
	}
	return depth, inDouble || inSingle || escaped, nil
}

func validateTOMLQuotedString(s string) error {
	if len(s) < 2 {
		return errors.New("unterminated string")
	}
	quote := s[0]
	if quote == '\'' {
		idx := strings.IndexByte(s[1:], '\'')
		if idx < 0 || idx+1 != len(s)-1 {
			return errors.New("unterminated or malformed literal string")
		}
		return nil
	}
	if quote == '"' {
		for i := 1; i < len(s); i++ {
			c := s[i]
			if c == '"' {
				if i != len(s)-1 {
					return errors.New("unexpected trailing characters after string")
				}
				if _, err := strconv.Unquote(s); err != nil {
					return fmt.Errorf("invalid string escape: %w", err)
				}
				return nil
			}
			if c == '\\' {
				if i+1 >= len(s) {
					return errors.New("unterminated escape sequence")
				}
				i++
				switch s[i] {
				case 'b', 't', 'n', 'f', 'r', '"', '\\':
				case 'u':
					if err := validateTOMLHexUnicode(s, i+1, 4); err != nil {
						return err
					}
					i += 4
				case 'U':
					if err := validateTOMLHexUnicode(s, i+1, 8); err != nil {
						return err
					}
					i += 8
				default:
					return fmt.Errorf("invalid escape sequence \\%c", s[i])
				}
				continue
			}
			if (c < 0x20 && c != '\t') || c == 0x7f {
				return fmt.Errorf("unescaped control character 0x%02x in string", c)
			}
		}
		return errors.New("unterminated string")
	}
	return errors.New("expected quoted string")
}

func validateTOMLHexUnicode(s string, start, digits int) error {
	if start+digits > len(s) {
		return fmt.Errorf("short unicode escape (need %d hex digits)", digits)
	}
	hexPart := s[start : start+digits]
	v, err := strconv.ParseUint(hexPart, 16, 32)
	if err != nil {
		return fmt.Errorf("invalid unicode escape %q", hexPart)
	}
	if v > utf8.MaxRune || !utf8.ValidRune(rune(v)) {
		return fmt.Errorf("invalid unicode scalar value U+%04X", v)
	}
	return nil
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

func (d simpleTOML) has(sec, key string) bool {
	m, ok := d.values[sec]
	if !ok {
		return false
	}
	_, exists := m[key]
	return exists
}

func (d simpleTOML) getString(sec, key string) string {
	m, ok := d.values[sec]
	if !ok {
		return ""
	}
	return unquoteTOMLString(m[key])
}

func (d simpleTOML) getBool(sec, key string, def bool) bool {
	m, ok := d.values[sec]
	if !ok {
		return def
	}
	switch strings.TrimSpace(m[key]) {
	case "true":
		return true
	case "false":
		return false
	default:
		return def
	}
}

func (d simpleTOML) getUint64(sec, key string, def uint64) uint64 {
	m, ok := d.values[sec]
	if !ok {
		return def
	}
	raw := strings.ReplaceAll(strings.TrimSpace(m[key]), "_", "")
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return def
	}
	return n
}

func (d simpleTOML) getStringSlice(sec, key string) []string {
	out, err := d.getStringSliceStrict(sec, key)
	if err != nil {
		return nil
	}
	return out
}

func (d simpleTOML) getStringSliceStrict(sec, key string) ([]string, error) {
	m, ok := d.values[sec]
	if !ok {
		return nil, nil
	}
	rawVal, exists := m[key]
	if !exists {
		return nil, nil
	}
	raw := strings.TrimSpace(rawVal)
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return nil, fmt.Errorf("expected array value, got %q", raw)
	}
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return []string{}, nil
	}
	var out []string
	var cur strings.Builder
	inDouble := false
	inSingle := false
	escaped := false
	flushItem := func(trailing bool) error {
		token := strings.TrimSpace(cur.String())
		cur.Reset()
		if token == "" {
			if trailing {
				return nil
			}
			return errors.New("empty element in array")
		}
		if err := validateTOMLQuotedString(token); err != nil {
			return fmt.Errorf("array element %q: %w", token, err)
		}
		out = append(out, unquoteTOMLString(token))
		return nil
	}
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if inDouble {
			cur.WriteByte(c)
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			cur.WriteByte(c)
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
			cur.WriteByte(c)
		case '\'':
			inSingle = true
			cur.WriteByte(c)
		case ',':
			if err := flushItem(false); err != nil {
				return nil, err
			}
		default:
			cur.WriteByte(c)
		}
	}
	if inDouble || inSingle || escaped {
		return nil, errors.New("unterminated string in array")
	}
	if err := flushItem(true); err != nil {
		return nil, err
	}
	return out, nil
}

func unquoteTOMLString(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1]
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
		return s[1 : len(s)-1]
	}
	return s
}

func tomlQuote(s string) string {
	return strconv.Quote(s)
}

func tomlStringSlice(items []string) string {
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = tomlQuote(item)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// renderConfigTOML updates client.toml while preserving comments and any
// unrecognized sections (such as `[t3]`).
func renderConfigTOML(existing string, c Config) string {
	var extraSections []string
	var leadingComments []string
	if strings.TrimSpace(existing) != "" {
		lines := strings.Split(strings.TrimRight(existing, "\n"), "\n")
		curSection := ""
		var buf []string
		flush := func() {
			if curSection != "" && curSection != "cookies" && curSection != "artifacts" && curSection != "routines" && curSection != "[[agents]]" && len(buf) > 0 {
				extraSections = append(extraSections, strings.Join(buf, "\n"))
			}
			buf = nil
		}
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			headerLine := strings.TrimSpace(stripTOMLComment(line))
			if strings.HasPrefix(headerLine, "[[") && strings.HasSuffix(headerLine, "]]") {
				flush()
				inner := strings.Trim(strings.TrimSpace(headerLine[2:len(headerLine)-2]), `"'`)
				curSection = "[[" + inner + "]]"
				buf = []string{line}
				continue
			}
			if strings.HasPrefix(headerLine, "[") && strings.HasSuffix(headerLine, "]") {
				flush()
				curSection = strings.Trim(strings.TrimSpace(headerLine[1:len(headerLine)-1]), `"'`)
				buf = []string{line}
				continue
			}
			if curSection == "" {
				if strings.HasPrefix(trimmed, "#") {
					leadingComments = append(leadingComments, line)
				}
			} else {
				buf = append(buf, line)
			}
		}
		flush()
	}

	var b strings.Builder
	for _, comment := range leadingComments {
		b.WriteString(comment + "\n")
	}
	b.WriteString("hub = " + tomlQuote(c.Hub) + "\n")
	b.WriteString("client_id = " + tomlQuote(c.ClientID) + "\n")
	b.WriteString("token = " + tomlQuote(c.Token.Expose()) + "\n")
	b.WriteString("machine = " + tomlQuote(c.Machine) + "\n")
	if len(c.Adopt) > 0 {
		b.WriteString("adopt = " + tomlStringSlice(c.Adopt) + "\n")
	}
	if c.ProjectRoots != nil {
		b.WriteString("project_roots = " + tomlStringSlice(c.ProjectRoots) + "\n")
	}
	if c.MemoryStore != "" {
		b.WriteString("memory_store = " + tomlQuote(c.MemoryStore) + "\n")
	}
	if c.BoardRemoteActions {
		b.WriteString("board_remote_actions = true\n")
	}
	if !c.Cookies.IsDefault() {
		b.WriteString("\n[cookies]\n")
		b.WriteString("source = " + strconv.FormatBool(c.Cookies.Source) + "\n")
		b.WriteString("sink = " + strconv.FormatBool(c.Cookies.Sink) + "\n")
		b.WriteString("cdp-port = " + strconv.FormatUint(uint64(c.Cookies.EffectiveCDPPort()), 10) + "\n")
		if len(c.Cookies.Browsers) > 0 {
			b.WriteString("browsers = " + tomlStringSlice(c.Cookies.Browsers) + "\n")
		}
	}
	if !c.Artifacts.IsDefault() {
		b.WriteString("\n[artifacts]\n")
		b.WriteString("mirror = " + strconv.FormatBool(c.Artifacts.Mirror) + "\n")
		b.WriteString("max_mb = " + strconv.FormatUint(c.Artifacts.MaxMB, 10) + "\n")
	}
	if !c.Routines.IsDefault() {
		b.WriteString("\n[routines]\n")
		if c.Routines.T3Backup != nil {
			b.WriteString("t3_backup = " + strconv.FormatBool(*c.Routines.T3Backup) + "\n")
		}
		if strings.TrimSpace(c.Routines.T3UserdataDir) != "" {
			b.WriteString("t3_userdata_dir = " + tomlQuote(strings.TrimSpace(c.Routines.T3UserdataDir)) + "\n")
		}
		if c.Routines.IntervalSecs != 0 {
			b.WriteString("interval_secs = " + strconv.FormatUint(uint64(c.Routines.IntervalSecs), 10) + "\n")
		}
	}
	for _, ag := range c.Agents {
		b.WriteString("\n[[agents]]\n")
		b.WriteString("slug = " + tomlQuote(ag.Slug) + "\n")
		if ag.Provider != "" {
			b.WriteString("provider = " + tomlQuote(ag.Provider) + "\n")
		}
		b.WriteString("data_dir = " + tomlQuote(ag.DataDir) + "\n")
		if ag.WorkspaceDir != "" {
			b.WriteString("workspace_dir = " + tomlQuote(ag.WorkspaceDir) + "\n")
		}
		if ag.ExternalID != "" {
			b.WriteString("external_id = " + tomlQuote(ag.ExternalID) + "\n")
		}
		if ag.IntervalSecs != 0 {
			b.WriteString("interval_secs = " + strconv.FormatUint(uint64(ag.IntervalSecs), 10) + "\n")
		}
		if ag.AllowPush {
			b.WriteString("allow_push = true\n")
		}
	}
	for _, sec := range extraSections {
		b.WriteString("\n" + strings.TrimSpace(sec) + "\n")
	}
	return b.String()
}
