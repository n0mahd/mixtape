// Package agents holds Mixtape's pure domain types, configuration parser/formatter,
// three-way reconciliation engine, and hexagonal ports for external agent workspaces
// (e.g. OpenBot, GrokBot, Muse) backed up or synchronized under <knowledge>/workspaces/<slug>/.
//
// This package is 100% pure Go (zero OS, filesystem, network, or process I/O).
package agents

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// Workspace layout constants and safety bounds.
const (
	// WorkspacesDir is the directory inside the Knowledge repository holding agent workspaces.
	WorkspacesDir = "workspaces"
	// WorkspaceConfigFile is the per-workspace configuration file name.
	WorkspaceConfigFile = "workspace.toml"
	// InstructionsFile is the top-level instructions document inside a workspace.
	InstructionsFile = "INSTRUCTIONS.md"
	// MCPServersFile is the top-level MCP servers summary inside a workspace.
	MCPServersFile = "mcp-servers.md"
	// SkillsDocFile is the top-level skills summary inside a workspace.
	SkillsDocFile = "skills.md"
	// MemoryDir is the subdirectory holding agent memory Markdown notes.
	MemoryDir = "memory"
	// ChannelsDir is the subdirectory holding agent channel Markdown documents.
	ChannelsDir = "channels"
	// RoutinesDir is the subdirectory holding agent routine Markdown documents.
	RoutinesDir = "routines"

	// MaxFileBytes is the maximum byte size of one workspace file (matches catalog.MaxEditBytes).
	MaxFileBytes = 512 * 1024
	// MaxConfigBytes is the maximum byte size of a workspace.toml file.
	MaxConfigBytes = 64 * 1024
	// MaxFilesPerWorkspace caps the number of files in a single workspace or remote snapshot.
	MaxFilesPerWorkspace = 500
	// MaxWorkspaceWalkDepth is the maximum subdirectory depth under memory/, channels/, or routines/
	// indexed by store.LoadWorkspaces and accepted by remote sync.
	MaxWorkspaceWalkDepth = 4
	// MaxRelPathLen caps the byte length of a workspace-relative path.
	MaxRelPathLen = 256
	// MaxDisplayNameLen caps rune count for a workspace display name.
	MaxDisplayNameLen = 128
	// MaxMachineLen caps rune count for a workspace machine label.
	MaxMachineLen = 64
	// MaxEndpointLen caps byte length for an agent provider endpoint URL.
	MaxEndpointLen = 512
	// MaxSecretKeyLen caps byte length for a keystore secret key name.
	MaxSecretKeyLen = 64
	// MaxExternalIDLen caps byte length for a provider-assigned agent identifier.
	MaxExternalIDLen = 128
	// MaxModelLen caps rune count for an agent model label.
	MaxModelLen = 128
	// MaxProviderNameLen caps rune count for an upstream model provider label.
	MaxProviderNameLen = 64
	// MaxSkills caps the opt-in Phase 2 skills list on a workspace config.
	MaxSkills = 200
	// MaxAvatarBytes is the hard 128 KiB cap for custom raster agent avatars.
	MaxAvatarBytes = 128 * 1024
	// MaxAvatarDimension is the maximum width or height in pixels for custom raster avatars.
	MaxAvatarDimension = 4096
	// MaxAvatarVariantLen caps byte length for derived avatar_variant values.
	MaxAvatarVariantLen = 32

	// Allowlisted custom raster avatar filenames inside workspaces/<slug>/.
	AvatarFilePNG  = "avatar.png"
	AvatarFileJPG  = "avatar.jpg"
	AvatarFileWebP = "avatar.webp"

	// Allowlisted custom raster avatar MIME types.
	AvatarMIMEPNG  = "image/png"
	AvatarMIMEJPEG = "image/jpeg"
	AvatarMIMEWebP = "image/webp"

	// DefaultPollIntervalSecs is the default polling cadence when PollIntervalSecs is unset (0).
	DefaultPollIntervalSecs uint32 = 300
	// MinPollIntervalSecs is the shortest allowed non-zero polling cadence.
	MinPollIntervalSecs uint32 = 10
	// MaxPollIntervalSecs is the longest allowed polling cadence (24 hours).
	MaxPollIntervalSecs uint32 = 86400
)

// ProviderKind identifies an external agent platform supported by Mixtape workspaces.
type ProviderKind string

const (
	// ProviderOpenBot is the OpenBot agent platform.
	ProviderOpenBot ProviderKind = "openbot"
	// ProviderGrokBot is the GrokBot agent platform.
	ProviderGrokBot ProviderKind = "grokbot"
	// ProviderMuse is the Muse agent platform.
	ProviderMuse ProviderKind = "muse"
	// ProviderDot is the OpenAI Dot cloud agent platform (MCP push backup).
	ProviderDot ProviderKind = "dot"
)

// AllProviders returns all supported agent provider kinds in canonical order.
func AllProviders() []ProviderKind {
	return []ProviderKind{ProviderOpenBot, ProviderGrokBot, ProviderMuse, ProviderDot}
}

// ParseProviderKind parses a canonical agent provider identifier (case-insensitive).
func ParseProviderKind(raw string) (ProviderKind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(ProviderOpenBot):
		return ProviderOpenBot, nil
	case string(ProviderGrokBot):
		return ProviderGrokBot, nil
	case string(ProviderMuse):
		return ProviderMuse, nil
	case string(ProviderDot):
		return ProviderDot, nil
	default:
		return "", fmt.Errorf("unknown agent provider %q", raw)
	}
}

// Valid reports whether p is a known ProviderKind.
func (p ProviderKind) Valid() bool {
	switch p {
	case ProviderOpenBot, ProviderGrokBot, ProviderMuse, ProviderDot:
		return true
	}
	return false
}

// ID returns the stable wire identifier.
func (p ProviderKind) ID() string {
	switch p {
	case ProviderOpenBot:
		return "openbot"
	case ProviderGrokBot:
		return "grokbot"
	case ProviderMuse:
		return "muse"
	case ProviderDot:
		return "dot"
	}
	return ""
}

// String implements fmt.Stringer.
func (p ProviderKind) String() string { return p.ID() }

// DisplayName returns the human-readable provider name.
func (p ProviderKind) DisplayName() string {
	switch p {
	case ProviderOpenBot:
		return "OpenBot"
	case ProviderGrokBot:
		return "GrokBot"
	case ProviderMuse:
		return "Muse"
	case ProviderDot:
		return "Dot"
	}
	return ""
}

// UnmarshalJSON rejects unknown provider identifiers.
func (p *ProviderKind) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseProviderKind(raw)
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

// UnmarshalText rejects unknown provider identifiers.
func (p *ProviderKind) UnmarshalText(text []byte) error {
	parsed, err := ParseProviderKind(string(text))
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

// SyncMode controls how Mixtape reconciles local Knowledge files with a remote agent provider.
type SyncMode string

const (
	// SyncModeBackup pulls remote changes into Knowledge as a read-mostly backup
	// and never overwrites local hand-edits or pushes local edits upstream.
	SyncModeBackup SyncMode = "backup"
	// SyncModeTwoWay synchronizes both remote pulls and local pushes with three-way conflict detection.
	SyncModeTwoWay SyncMode = "two-way"
)

// AllSyncModes returns all supported workspace sync modes in canonical order.
func AllSyncModes() []SyncMode {
	return []SyncMode{SyncModeBackup, SyncModeTwoWay}
}

// ParseSyncMode parses a canonical sync mode identifier (case-insensitive).
func ParseSyncMode(raw string) (SyncMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(SyncModeBackup):
		return SyncModeBackup, nil
	case string(SyncModeTwoWay):
		return SyncModeTwoWay, nil
	default:
		return "", fmt.Errorf("unknown sync mode %q", raw)
	}
}

// Valid reports whether m is a known SyncMode.
func (m SyncMode) Valid() bool {
	switch m {
	case SyncModeBackup, SyncModeTwoWay:
		return true
	}
	return false
}

// ID returns the stable wire identifier.
func (m SyncMode) ID() string {
	switch m {
	case SyncModeBackup:
		return "backup"
	case SyncModeTwoWay:
		return "two-way"
	}
	return ""
}

// String implements fmt.Stringer.
func (m SyncMode) String() string { return m.ID() }

// DisplayName returns the human-readable mode label.
func (m SyncMode) DisplayName() string {
	switch m {
	case SyncModeBackup:
		return "Backup"
	case SyncModeTwoWay:
		return "Two-way sync"
	}
	return ""
}

// UnmarshalJSON rejects unknown sync modes.
func (m *SyncMode) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseSyncMode(raw)
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// UnmarshalText rejects unknown sync modes.
func (m *SyncMode) UnmarshalText(text []byte) error {
	parsed, err := ParseSyncMode(string(text))
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// WorkspaceFileKind classifies a file within <knowledge>/workspaces/<slug>/.
type WorkspaceFileKind string

const (
	// FileKindInstruction is the workspace INSTRUCTIONS.md file.
	FileKindInstruction WorkspaceFileKind = "instruction"
	// FileKindMemory is a workspace memory note under memory/*.md.
	FileKindMemory WorkspaceFileKind = "memory"
	// FileKindChannel is a workspace channel file under channels/*.md.
	FileKindChannel WorkspaceFileKind = "channel"
	// FileKindRoutine is a workspace routine file under routines/*.md.
	FileKindRoutine WorkspaceFileKind = "routine"
	// FileKindMCP is the workspace mcp-servers.md summary.
	FileKindMCP WorkspaceFileKind = "mcp"
	// FileKindSkills is the workspace skills.md summary.
	FileKindSkills WorkspaceFileKind = "skills"
	// FileKindMeta is workspace metadata or an extra workspace file.
	FileKindMeta WorkspaceFileKind = "meta"
)

// AllWorkspaceFileKinds returns all valid WorkspaceFileKind values in canonical order.
func AllWorkspaceFileKinds() []WorkspaceFileKind {
	return []WorkspaceFileKind{
		FileKindInstruction,
		FileKindMemory,
		FileKindChannel,
		FileKindRoutine,
		FileKindMCP,
		FileKindSkills,
		FileKindMeta,
	}
}

// ParseWorkspaceFileKind parses a WorkspaceFileKind identifier.
func ParseWorkspaceFileKind(raw string) (WorkspaceFileKind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(FileKindInstruction):
		return FileKindInstruction, nil
	case string(FileKindMemory):
		return FileKindMemory, nil
	case string(FileKindChannel):
		return FileKindChannel, nil
	case string(FileKindRoutine):
		return FileKindRoutine, nil
	case string(FileKindMCP):
		return FileKindMCP, nil
	case string(FileKindSkills):
		return FileKindSkills, nil
	case string(FileKindMeta):
		return FileKindMeta, nil
	default:
		return "", fmt.Errorf("unknown workspace file kind %q", raw)
	}
}

// Valid reports whether k is a known WorkspaceFileKind.
func (k WorkspaceFileKind) Valid() bool {
	switch k {
	case FileKindInstruction, FileKindMemory, FileKindChannel, FileKindRoutine, FileKindMCP, FileKindSkills, FileKindMeta:
		return true
	}
	return false
}

// String implements fmt.Stringer.
func (k WorkspaceFileKind) String() string { return string(k) }

// UnmarshalJSON rejects unknown workspace file kinds.
func (k *WorkspaceFileKind) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseWorkspaceFileKind(raw)
	if err != nil {
		return err
	}
	*k = parsed
	return nil
}

// ClassifyWorkspacePath validates relPath and maps it to its WorkspaceFileKind.
func ClassifyWorkspacePath(relPath string) (WorkspaceFileKind, error) {
	if err := ValidateRelPath(relPath); err != nil {
		return "", err
	}
	switch {
	case relPath == InstructionsFile:
		return FileKindInstruction, nil
	case relPath == MCPServersFile:
		return FileKindMCP, nil
	case relPath == SkillsDocFile:
		return FileKindSkills, nil
	case strings.HasPrefix(relPath, MemoryDir+"/") && strings.HasSuffix(strings.ToLower(relPath), ".md"):
		return FileKindMemory, nil
	case strings.HasPrefix(relPath, ChannelsDir+"/") && strings.HasSuffix(strings.ToLower(relPath), ".md"):
		return FileKindChannel, nil
	case strings.HasPrefix(relPath, RoutinesDir+"/") && strings.HasSuffix(strings.ToLower(relPath), ".md"):
		return FileKindRoutine, nil
	default:
		return FileKindMeta, nil
	}
}

// WorkspaceConfig models <knowledge>/workspaces/<slug>/workspace.toml.
type WorkspaceConfig struct {
	Slug             kernel.Slug   `json:"slug"`
	Provider         ProviderKind  `json:"provider"`
	DisplayName      string        `json:"display_name,omitempty"`
	Mode             SyncMode      `json:"mode"`
	Machine          string        `json:"machine,omitempty"`
	Endpoint         string        `json:"endpoint,omitempty"`
	SecretKey        string        `json:"secret_key,omitempty"`
	ExternalID       string        `json:"external_id,omitempty"`
	Model            string        `json:"model,omitempty"`
	ProviderName     string        `json:"provider_name,omitempty"`
	PollIntervalSecs uint32        `json:"poll_interval_secs,omitempty"`
	Skills           []kernel.Slug `json:"skills,omitempty"`
	AllowTailnet     bool          `json:"allow_tailnet,omitempty"`
	Paused           bool          `json:"paused,omitempty"`
	MigratedTo       string        `json:"migrated_to,omitempty"`
	AvatarColor      string        `json:"avatar_color,omitempty"`
	AvatarVariant    string        `json:"avatar_variant,omitempty"`
	AvatarFile       string        `json:"avatar_file,omitempty"`
}

// EffectivePollIntervalSecs returns PollIntervalSecs when set, or DefaultPollIntervalSecs.
func (c WorkspaceConfig) EffectivePollIntervalSecs() uint32 {
	if c.PollIntervalSecs == 0 {
		return DefaultPollIntervalSecs
	}
	return c.PollIntervalSecs
}

// EffectiveDisplayName returns DisplayName when set, or the workspace slug.
func (c WorkspaceConfig) EffectiveDisplayName() string {
	if strings.TrimSpace(c.DisplayName) != "" {
		return c.DisplayName
	}
	return string(c.Slug)
}

// Validate checks every field invariant on WorkspaceConfig, rejecting malformed
// slugs, unknown providers/modes, invalid endpoints, bad keystore key names,
// out-of-range poll intervals, and secret-shaped field values.
func (c WorkspaceConfig) Validate() error {
	if _, err := kernel.NewSlug(string(c.Slug)); err != nil {
		return fmt.Errorf("invalid workspace slug: %w", err)
	}
	if !c.Provider.Valid() {
		return fmt.Errorf("invalid provider %q", c.Provider)
	}
	if !c.Mode.Valid() {
		return fmt.Errorf("invalid sync mode %q", c.Mode)
	}
	if c.DisplayName != "" {
		if err := validatePlainLabel("display_name", c.DisplayName, MaxDisplayNameLen); err != nil {
			return err
		}
	}
	if c.Machine != "" {
		if err := validatePlainLabel("machine", c.Machine, MaxMachineLen); err != nil {
			return err
		}
	}
	if c.Endpoint != "" {
		if err := ValidateEndpointWithOptions(c.Endpoint, c.AllowTailnet); err != nil {
			return err
		}
	}
	if c.SecretKey != "" {
		if !ValidSecretKeyName(c.SecretKey) {
			return errors.New("secret_key must be 1..64 chars of [a-z0-9._-], starting with a-z or 0-9")
		}
		if _, hasSecret := secret.FirstLine(c.SecretKey); hasSecret || secret.LooksLikeSecret(c.SecretKey) {
			return errors.New("secret_key looks like a raw secret rather than a keystore key name")
		}
	}
	if c.ExternalID != "" {
		if err := validateExternalID(c.ExternalID); err != nil {
			return err
		}
	}
	if c.Model != "" {
		if err := validatePlainLabel("model", c.Model, MaxModelLen); err != nil {
			return err
		}
	}
	if c.ProviderName != "" {
		if err := validatePlainLabel("provider_name", c.ProviderName, MaxProviderNameLen); err != nil {
			return err
		}
	}
	if c.MigratedTo != "" {
		if err := validatePlainLabel("migrated_to", c.MigratedTo, MaxDisplayNameLen); err != nil {
			return err
		}
	}
	if c.AvatarColor != "" {
		if err := ValidateAvatarColor(c.AvatarColor); err != nil {
			return err
		}
	}
	if c.AvatarVariant != "" {
		if err := ValidateAvatarVariant(c.AvatarVariant); err != nil {
			return err
		}
	}
	if c.AvatarFile != "" {
		if err := ValidateAvatarFile(c.AvatarFile); err != nil {
			return err
		}
	}
	if c.PollIntervalSecs != 0 && (c.PollIntervalSecs < MinPollIntervalSecs || c.PollIntervalSecs > MaxPollIntervalSecs) {
		return fmt.Errorf("poll_interval_secs must be 0 or between %d and %d", MinPollIntervalSecs, MaxPollIntervalSecs)
	}
	if len(c.Skills) > MaxSkills {
		return fmt.Errorf("skills list exceeds maximum of %d entries", MaxSkills)
	}
	for _, sk := range c.Skills {
		if _, err := kernel.NewSlug(string(sk)); err != nil {
			return fmt.Errorf("invalid skill slug %q: %w", sk, err)
		}
		if _, hasSecret := secret.FirstLine(string(sk)); hasSecret {
			return errors.New("skills entry looks like a secret")
		}
	}
	return nil
}

// ValidSecretKeyName validates a keystore key name without importing internal/keystore:
// 1 to 64 lowercase ASCII letters, digits, '.', '-', or '_', starting with a-z or 0-9.
func ValidSecretKeyName(name string) bool {
	if name == "" || len(name) > MaxSecretKeyLen {
		return false
	}
	b0 := name[0]
	if (b0 < 'a' || b0 > 'z') && (b0 < '0' || b0 > '9') {
		return false
	}
	for i := 1; i < len(name); i++ {
		b := name[i]
		ok := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-'
		if !ok {
			return false
		}
	}
	return true
}

// ValidateDisplayName validates a workspace or snapshot display_name label.
func ValidateDisplayName(s string) error {
	return validatePlainLabel("display_name", s, MaxDisplayNameLen)
}

func validatePlainLabel(field, value string, maxRunes int) error {
	if value != strings.TrimSpace(value) {
		return fmt.Errorf("%s cannot have leading or trailing whitespace", field)
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("%s must be valid UTF-8", field)
	}
	if utf8.RuneCountInString(value) > maxRunes {
		return fmt.Errorf("%s must be at most %d characters", field, maxRunes)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("%s cannot contain control characters", field)
		}
	}
	if _, hasSecret := secret.FirstLine(value); hasSecret {
		return fmt.Errorf("%s looks like a secret and cannot be stored in workspace.toml", field)
	}
	return nil
}

// knownSecretExternalIDPrefixes lists prefixes that must never be exempted by
// IsPrefixedUUIDExternalID even when followed by a canonical UUID.
var knownSecretExternalIDPrefixes = map[string]struct{}{
	"sk":         {},
	"pk":         {},
	"rk":         {},
	"github_pat": {},
	"ghp":        {},
	"gho":        {},
	"ghu":        {},
	"ghs":        {},
	"ghr":        {},
	"atg":        {},
	"mxtp":       {},
	"xox":        {},
	"pat":        {},
	"glpat":      {},
	"akia":       {},
	"asia":       {},
	"aiza":       {},
	"npm":        {},
	"pypi":       {},
	"hf":         {},
	"key":        {},
	"tok":        {},
	"token":      {},
	"secret":     {},
	"pass":       {},
	"pwd":        {},
	"auth":       {},
	"bearer":     {},
	"tskey":      {},
	"whsec":      {},
	"sg":         {},
	"gsk":        {},
	"xai":        {},
	"r8":         {},
	"dop":        {},
	"lin":        {},
	"ntn":        {},
	"sbp":        {},
	"shpat":      {},
	"ya29":       {},
}

// IsPrefixedUUIDExternalID reports whether s matches the strict structured
// external ID format `^[a-z][a-z0-9_-]{0,15}-[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`
// while explicitly rejecting any known secret or credential prefix.
func IsPrefixedUUIDExternalID(s string) bool {
	// Minimum: 1-byte prefix + '-' + 36-byte UUID = 38 bytes.
	// Maximum: 16-byte prefix + '-' + 36-byte UUID = 53 bytes.
	const uuidLen = 36
	if len(s) < 1+1+uuidLen || len(s) > 16+1+uuidLen {
		return false
	}
	sepIdx := len(s) - uuidLen - 1
	if s[sepIdx] != '-' {
		return false
	}
	prefix := s[:sepIdx]
	uuidPart := s[sepIdx+1:]

	if prefix[0] < 'a' || prefix[0] > 'z' {
		return false
	}
	for i := 1; i < len(prefix); i++ {
		b := prefix[i]
		ok := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
		if !ok {
			return false
		}
	}
	if !isCanonicalUUID(uuidPart) {
		return false
	}
	return !isSecretExternalIDPrefix(prefix)
}

func isCanonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		switch i {
		case 8, 13, 18, 23:
			if b != '-' {
				return false
			}
		default:
			if !isASCIIHex(b) {
				return false
			}
		}
	}
	return true
}

func isASCIIHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isSecretExternalIDPrefix(prefix string) bool {
	if _, bad := knownSecretExternalIDPrefixes[prefix]; bad {
		return true
	}
	if strings.HasPrefix(prefix, "xox") {
		return true
	}
	if secret.IsName(prefix) {
		return true
	}
	start := 0
	for i := 0; i <= len(prefix); i++ {
		if i < len(prefix) && prefix[i] != '-' && prefix[i] != '_' {
			continue
		}
		seg := prefix[start:i]
		if seg != "" {
			if _, bad := knownSecretExternalIDPrefixes[seg]; bad {
				return true
			}
			if strings.HasPrefix(seg, "xox") {
				return true
			}
		}
		start = i + 1
	}
	return false
}

// ValidateExternalID validates a provider-assigned external_id string.
func ValidateExternalID(id string) error {
	return validateExternalID(id)
}

func validateExternalID(id string) error {
	if id != strings.TrimSpace(id) {
		return errors.New("external_id cannot have leading or trailing whitespace")
	}
	if len(id) > MaxExternalIDLen {
		return fmt.Errorf("external_id must be at most %d bytes", MaxExternalIDLen)
	}
	for i := range len(id) {
		b := id[i]
		if b <= 0x20 || b >= 0x7f || b == '/' || b == '\\' {
			return errors.New("external_id must be printable ASCII without spaces or path separators")
		}
	}
	if strings.Contains(id, "..") {
		return errors.New("external_id cannot contain '..'")
	}
	if !IsPrefixedUUIDExternalID(id) {
		if _, hasSecret := secret.FirstLine(id); hasSecret || secret.LooksLikeSecret(id) {
			return errors.New("external_id looks like a secret and cannot be stored in workspace.toml")
		}
	}
	return nil
}

// NormalizeAvatarColor trims and validates a 6-digit hex RGB color (`^#[0-9a-fA-F]{6}$`),
// returning its normalized lowercase form (`#rrggbb`).
func NormalizeAvatarColor(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) != 7 || s[0] != '#' {
		return "", false
	}
	for i := 1; i < 7; i++ {
		if !isASCIIHex(s[i]) {
			return "", false
		}
	}
	return strings.ToLower(s), true
}

// ValidateAvatarColor strictly validates a 6-digit hex RGB color (`^#[0-9a-fA-F]{6}$`).
func ValidateAvatarColor(s string) error {
	if s != strings.TrimSpace(s) {
		return errors.New("avatar_color cannot have leading or trailing whitespace")
	}
	if _, ok := NormalizeAvatarColor(s); !ok {
		return errors.New("avatar_color must be a 6-digit hex color like #3b82f6")
	}
	return nil
}

// ValidateAvatarVariant strictly validates a safe avatar_variant (`^[a-z0-9][a-z0-9-]{0,31}$`).
func ValidateAvatarVariant(s string) error {
	if s == "" || len(s) > MaxAvatarVariantLen {
		return fmt.Errorf("avatar_variant must be 1..%d chars of [a-z0-9-], starting with a-z or 0-9", MaxAvatarVariantLen)
	}
	b0 := s[0]
	if (b0 < 'a' || b0 > 'z') && (b0 < '0' || b0 > '9') {
		return fmt.Errorf("avatar_variant must be 1..%d chars of [a-z0-9-], starting with a-z or 0-9", MaxAvatarVariantLen)
	}
	for i := 1; i < len(s); i++ {
		b := s[i]
		ok := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
		if !ok {
			return fmt.Errorf("avatar_variant must be 1..%d chars of [a-z0-9-], starting with a-z or 0-9", MaxAvatarVariantLen)
		}
	}
	if _, hasSecret := secret.FirstLine(s); hasSecret || secret.LooksLikeSecret(s) {
		return errors.New("avatar_variant looks like a secret")
	}
	return nil
}

// DeriveAvatarVariant deterministically derives a safe, non-reversible avatar_variant
// (`v-<8hex>`) from optional avatar seed, hue, and agent ID via SHA-256 so raw
// seed tokens or UUIDs are never persisted in git or hub state.
func DeriveAvatarVariant(seed, hue, agentID string) string {
	s := strings.TrimSpace(seed)
	h := strings.TrimSpace(hue)
	id := strings.TrimSpace(agentID)
	if s == "" && h == "" && id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("mixtape-avatar-v1\x00" + s + "\x00" + h + "\x00" + id))
	return "v-" + hex.EncodeToString(sum[:4])
}

// ValidateAvatarFile strictly checks that s is one of the allowlisted raster
// avatar filenames (`avatar.png`, `avatar.jpg`, or `avatar.webp`).
func ValidateAvatarFile(s string) error {
	switch s {
	case AvatarFilePNG, AvatarFileJPG, AvatarFileWebP:
		return nil
	default:
		return errors.New("avatar_file must be avatar.png, avatar.jpg, or avatar.webp")
	}
}

// AvatarFileForMIME maps an allowlisted raster image MIME type to its canonical filename.
func AvatarFileForMIME(mime string) (string, bool) {
	switch mime {
	case AvatarMIMEPNG:
		return AvatarFilePNG, true
	case AvatarMIMEJPEG:
		return AvatarFileJPG, true
	case AvatarMIMEWebP:
		return AvatarFileWebP, true
	default:
		return "", false
	}
}

// DetectRasterAvatarMIME verifies size bounds (<= 128 KiB) and strict raster
// container/bitstream structure (PNG, JPEG, or WebP with non-zero dimensions
// <= 4096x4096), strictly refusing SVG, HTML, polyglots, truncated files, and
// unknown formats.
func DetectRasterAvatarMIME(data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("avatar image is empty")
	}
	if len(data) > MaxAvatarBytes {
		return "", fmt.Errorf("avatar image exceeds maximum size of %d bytes", MaxAvatarBytes)
	}
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || !isValidAvatarDimensions(cfg.Width, cfg.Height) {
			return "", errors.New("avatar image is not a valid PNG")
		}
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			return "", errors.New("avatar image is not a valid PNG")
		}
		return AvatarMIMEPNG, nil
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || !isValidAvatarDimensions(cfg.Width, cfg.Height) {
			return "", errors.New("avatar image is not a valid JPEG")
		}
		if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
			return "", errors.New("avatar image is not a valid JPEG")
		}
		return AvatarMIMEJPEG, nil
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		if !validateWebPRaster(data) {
			return "", errors.New("avatar image is not a valid WebP")
		}
		return AvatarMIMEWebP, nil
	}
	return "", errors.New("avatar image must be a valid PNG, JPEG, or WebP raster file")
}

func isValidAvatarDimensions(w, h int) bool {
	return w >= 1 && w <= MaxAvatarDimension && h >= 1 && h <= MaxAvatarDimension
}

func validateWebPRaster(data []byte) bool {
	if len(data) < 20 {
		return false
	}
	if string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return false
	}
	riffSize := int64(binary.LittleEndian.Uint32(data[4:8]))
	if riffSize != int64(len(data)-8) {
		return false
	}

	firstChunkID, firstPayload, nextOff, ok := readWebPChunk(data, 12)
	if !ok {
		return false
	}
	switch firstChunkID {
	case "VP8 ":
		return nextOff == len(data) && validateWebPVP8Lossy(firstPayload)
	case "VP8L":
		return nextOff == len(data) && validateWebPVP8Lossless(firstPayload)
	case "VP8X":
		if !validateWebPVP8X(firstPayload) {
			return false
		}
		hasImageChunk := false
		for off := nextOff; off < len(data); {
			chunkID, payload, next, chunkOK := readWebPChunk(data, off)
			if !chunkOK {
				return false
			}
			switch chunkID {
			case "VP8 ":
				if !validateWebPVP8Lossy(payload) {
					return false
				}
				hasImageChunk = true
			case "VP8L":
				if !validateWebPVP8Lossless(payload) {
					return false
				}
				hasImageChunk = true
			case "ANMF":
				if len(payload) < 16 {
					return false
				}
				hasImageChunk = true
			case "ALPH", "ANIM", "ICCP", "EXIF", "XMP ":
				// Standard WebP extended metadata, alpha, and animation chunks.
			default:
				return false
			}
			off = next
		}
		return hasImageChunk
	default:
		return false
	}
}

func readWebPChunk(data []byte, off int) (string, []byte, int, bool) {
	if off < 0 || off+8 > len(data) {
		return "", nil, 0, false
	}
	chunkID := string(data[off : off+4])
	chunkSize := int64(binary.LittleEndian.Uint32(data[off+4 : off+8]))
	payloadStart := int64(off) + 8
	payloadEnd := payloadStart + chunkSize
	paddedEnd := payloadEnd + (chunkSize & 1)
	if chunkSize < 0 || paddedEnd > int64(len(data)) {
		return "", nil, 0, false
	}
	if chunkSize&1 == 1 && data[payloadEnd] != 0 {
		return "", nil, 0, false
	}
	return chunkID, data[payloadStart:payloadEnd], int(paddedEnd), true
}

func validateWebPVP8Lossy(payload []byte) bool {
	if len(payload) < 10 {
		return false
	}
	// Bit 0 of the 24-bit frame tag must be 0 (keyframe).
	if payload[0]&1 != 0 {
		return false
	}
	// Keyframe start code: 0x9d 0x01 0x2a.
	if payload[3] != 0x9d || payload[4] != 0x01 || payload[5] != 0x2a {
		return false
	}
	width := int(binary.LittleEndian.Uint16(payload[6:8]) & 0x3fff)
	height := int(binary.LittleEndian.Uint16(payload[8:10]) & 0x3fff)
	return isValidAvatarDimensions(width, height)
}

func validateWebPVP8Lossless(payload []byte) bool {
	if len(payload) < 5 {
		return false
	}
	// VP8L signature byte must be 0x2f.
	if payload[0] != 0x2f {
		return false
	}
	bits := binary.LittleEndian.Uint32(payload[1:5])
	// Version bits (bits 29..31) must be 0 per RFC 9649.
	if (bits>>29)&0x7 != 0 {
		return false
	}
	width := int(bits&0x3fff) + 1
	height := int((bits>>14)&0x3fff) + 1
	return isValidAvatarDimensions(width, height)
}

func validateWebPVP8X(payload []byte) bool {
	if len(payload) != 10 {
		return false
	}
	width := (int(payload[4]) | int(payload[5])<<8 | int(payload[6])<<16) + 1
	height := (int(payload[7]) | int(payload[8])<<8 | int(payload[9])<<16) + 1
	return isValidAvatarDimensions(width, height)
}

// AgentAvatarPayload carries an optional custom raster avatar image separately
// from UTF-8 Markdown Files on a RemoteSnapshot.
type AgentAvatarPayload struct {
	MIME string `json:"mime"`
	Data string `json:"data"`
}

// DecodeAndValidate enforces the 128 KiB size cap, base64 validity, allowlisted
// MIME type, and exact magic-byte match, returning the raw raster bytes and
// canonical allowlisted filename (`avatar.png`, `avatar.jpg`, or `avatar.webp`).
func (p *AgentAvatarPayload) DecodeAndValidate() ([]byte, string, error) {
	if p == nil {
		return nil, "", errors.New("avatar payload is nil")
	}
	filename, ok := AvatarFileForMIME(p.MIME)
	if !ok {
		return nil, "", fmt.Errorf("unsupported avatar MIME type %q", p.MIME)
	}
	encoded := strings.TrimSpace(p.Data)
	if encoded == "" {
		return nil, "", errors.New("avatar image data is empty")
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(MaxAvatarBytes) {
		return nil, "", fmt.Errorf("avatar image exceeds maximum size of %d bytes", MaxAvatarBytes)
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, "", errors.New("avatar image data is not valid base64")
	}
	detectedMIME, err := DetectRasterAvatarMIME(raw)
	if err != nil {
		return nil, "", err
	}
	if detectedMIME != p.MIME {
		return nil, "", fmt.Errorf("avatar image bytes (%s) do not match declared MIME type %q", detectedMIME, p.MIME)
	}
	return raw, filename, nil
}

// ValidateEndpoint validates an agent provider endpoint URL with Tailnet
// cleartext HTTP disallowed (default strict mode).
func ValidateEndpoint(raw string) error {
	return ValidateEndpointWithOptions(raw, false)
}

// ValidateEndpointWithOptions validates an agent provider endpoint URL.
//
// Permitted forms:
//   - https://<host>[:<port>][/<path>] for any valid non-reserved ASCII hostname, IPv4, or [IPv6] literal
//   - http://<loopback>[:<port>][/<path>] where host is localhost, 127.0.0.0/8, or IPv6 loopback (::1)
//   - http://<tailnet-ip>[:<port>][/<path>] ONLY when allowTailnet is true and host is in Tailscale's
//     CGNAT range (100.64.0.0/10) or Tailscale ULA range (fd7a:115c:a1e0::/48)
//
// Unconditionally rejects (even over https://) link-local (169.254.0.0/16, fe80::/10),
// unspecified (0.0.0.0/8, ::), multicast/broadcast IPs, numeric/hex disguised hostnames,
// invalid UTF-8, control characters, whitespace, backslashes, userinfo (@),
// query strings (?), fragments (#), non-ASCII authorities, path traversal segments (., ..,
// %2e, %2f, %5c, %00), and secret-shaped strings.
func ValidateEndpointWithOptions(raw string, allowTailnet bool) error {
	if raw == "" {
		return errors.New("endpoint cannot be empty")
	}
	if len(raw) > MaxEndpointLen {
		return fmt.Errorf("endpoint exceeds %d bytes", MaxEndpointLen)
	}
	if !utf8.ValidString(raw) {
		return errors.New("endpoint must be valid UTF-8")
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' {
			return errors.New("endpoint cannot contain whitespace, control characters, or backslashes")
		}
	}
	if strings.ContainsAny(raw, "?#") {
		return errors.New("endpoint cannot contain query strings or fragments")
	}
	if strings.Contains(raw, "{secret:") {
		return errors.New("endpoint cannot contain secret placeholders")
	}
	if _, hasSecret := secret.FirstLine(raw); hasSecret || secret.LooksLikeSecret(raw) {
		return errors.New("endpoint looks like it contains a secret")
	}

	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || rest == "" {
		return errors.New("endpoint must include a scheme (https:// or http://)")
	}
	schemeLower := strings.ToLower(scheme)
	if schemeLower != "https" && schemeLower != "http" {
		return fmt.Errorf("endpoint scheme %q is not allowed (use https or http for loopback)", scheme)
	}

	authority := rest
	path := ""
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		authority = rest[:idx]
		path = rest[idx:]
	}
	if authority == "" {
		return errors.New("endpoint is missing a host")
	}
	for i := range len(authority) {
		if authority[i] >= 0x80 {
			return errors.New("endpoint host must be ASCII (use punycode)")
		}
	}
	if strings.Contains(authority, "@") {
		return errors.New("endpoint cannot contain userinfo")
	}

	host, port, err := splitAuthority(authority)
	if err != nil {
		return err
	}
	if port != "" {
		if !allASCIIDigits(port) {
			return errors.New("endpoint port must be a number from 1 to 65535")
		}
		n, parseErr := strconv.ParseUint(port, 10, 16)
		if parseErr != nil || n == 0 {
			return errors.New("endpoint port must be a number from 1 to 65535")
		}
	}

	if path != "" {
		for seg := range strings.SplitSeq(path, "/") {
			if seg == "." || seg == ".." {
				return errors.New("endpoint path cannot contain '.' or '..' segments")
			}
		}
		lowerPath := strings.ToLower(path)
		if strings.Contains(lowerPath, "%2e") ||
			strings.Contains(lowerPath, "%2f") ||
			strings.Contains(lowerPath, "%5c") ||
			strings.Contains(lowerPath, "%00") {
			return errors.New("endpoint path cannot contain percent-encoded '.', '/', '\\', or NUL")
		}
	}

	var isLoopback, isTailnet bool
	switch {
	case strings.HasPrefix(host, "["):
		ip6, ok6 := parseIPv6(host[1 : len(host)-1])
		if !ok6 {
			return errors.New("endpoint IPv6 host must be a valid address in [...]")
		}
		if isForbiddenIPv6(ip6) {
			return errors.New("endpoint IPv6 address is in a disallowed range (link-local, unspecified, or multicast)")
		}
		isLoopback = isIPv6Loopback(ip6)
		isTailnet = isIPv6Tailnet(ip6)
	default:
		if ip4, ok4 := parseIPv4(host); ok4 {
			if isForbiddenIPv4(ip4) {
				return errors.New("endpoint IPv4 address is in a disallowed range (link-local, unspecified, multicast, or broadcast)")
			}
			isLoopback = isIPv4Loopback(ip4)
			isTailnet = isIPv4Tailnet(ip4)
		} else {
			if !isValidHostname(host) {
				return errors.New("endpoint host must be a valid hostname or IP address")
			}
			isLoopback = strings.EqualFold(host, "localhost")
		}
	}

	if schemeLower == "http" && !isLoopback && (!allowTailnet || !isTailnet) {
		if isTailnet {
			return errors.New("http endpoints on Tailscale addresses require allow_tailnet = true (or use https)")
		}
		return errors.New("http endpoints are only allowed for loopback (or Tailscale IPs when allow_tailnet = true); use https")
	}

	return nil
}

// IsLoopbackEndpoint reports whether a validated endpoint targets loopback
// (localhost, 127.0.0.0/8, or IPv6 loopback ::1 in any canonical/expanded form).
func IsLoopbackEndpoint(raw string) bool {
	if ValidateEndpointWithOptions(raw, false) != nil {
		return false
	}
	_, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return false
	}
	authority := rest
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		authority = rest[:idx]
	}
	host, _, err := splitAuthority(authority)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if strings.HasPrefix(host, "[") {
		ip6, ok6 := parseIPv6(host[1 : len(host)-1])
		return ok6 && isIPv6Loopback(ip6)
	}
	ip4, ok4 := parseIPv4(host)
	return ok4 && isIPv4Loopback(ip4)
}

func splitAuthority(authority string) (host, port string, err error) {
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		if end <= 1 {
			return "", "", errors.New("endpoint IPv6 host must be a valid address in [...]")
		}
		if _, ok := parseIPv6(authority[1:end]); !ok {
			return "", "", errors.New("endpoint IPv6 host must be a valid address in [...]")
		}
		host = authority[:end+1]
		after := authority[end+1:]
		if after == "" {
			return host, "", nil
		}
		p, hasColon := strings.CutPrefix(after, ":")
		if !hasColon || p == "" {
			return "", "", errors.New("endpoint has invalid port syntax after IPv6 address")
		}
		return host, p, nil
	}
	if strings.ContainsAny(authority, "[]") {
		return "", "", errors.New("endpoint has malformed brackets in host")
	}
	if h, p, hasColon := strings.Cut(authority, ":"); hasColon {
		if h == "" || p == "" {
			return "", "", errors.New("endpoint host and port must be non-empty")
		}
		return h, p, nil
	}
	return authority, "", nil
}

func isValidHostname(host string) bool {
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	var lastLabel string
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for i := range len(label) {
			b := label[i]
			ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-'
			if !ok {
				return false
			}
		}
		lastLabel = label
	}
	// Reject hostnames with an all-numeric final label or hex 0x... label
	// (catches octal/decimal/hex/short IPv4 disguises like 0177.0.0.1, 2130706433, 0x7f000001, 127.1, 999.0.0.1).
	if allASCIIDigits(lastLabel) || isHexNumericLabel(lastLabel) {
		return false
	}
	return true
}

func isHexNumericLabel(s string) bool {
	if len(s) <= 2 || s[0] != '0' || (s[1] != 'x' && s[1] != 'X') {
		return false
	}
	for i := 2; i < len(s); i++ {
		b := s[i]
		ok := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
		if !ok {
			return false
		}
	}
	return true
}

func parseIPv4(s string) ([4]byte, bool) {
	var out [4]byte
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return out, false
	}
	for i, p := range parts {
		if p == "" || len(p) > 3 || (len(p) > 1 && p[0] == '0') || !allASCIIDigits(p) {
			return out, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return out, false
		}
		out[i] = byte(n)
	}
	return out, true
}

func isIPv4Loopback(ip [4]byte) bool {
	return ip[0] == 127
}

func isIPv4Tailnet(ip [4]byte) bool {
	// Tailscale CGNAT 100.64.0.0/10 (100.64.0.0 - 100.127.255.255).
	return ip[0] == 100 && (ip[1]&0xc0) == 64
}

func isForbiddenIPv4(ip [4]byte) bool {
	// Unspecified 0.0.0.0/8.
	if ip[0] == 0 {
		return true
	}
	// Link-local 169.254.0.0/16 (includes cloud metadata 169.254.169.254).
	if ip[0] == 169 && ip[1] == 254 {
		return true
	}
	// Multicast 224.0.0.0/4 and reserved/broadcast 240.0.0.0/4 (includes 255.255.255.255).
	if ip[0] >= 224 {
		return true
	}
	return false
}

func parseIPv6(s string) ([16]byte, bool) {
	var out [16]byte
	if s == "" || strings.Count(s, "::") > 1 {
		return out, false
	}
	parseGroup := func(g string) (uint16, bool) {
		if g == "" || len(g) > 4 {
			return 0, false
		}
		var v uint16
		for i := range len(g) {
			b := g[i]
			var d uint16
			switch {
			case b >= '0' && b <= '9':
				d = uint16(b - '0')
			case b >= 'a' && b <= 'f':
				d = uint16(b-'a') + 10
			case b >= 'A' && b <= 'F':
				d = uint16(b-'A') + 10
			default:
				return 0, false
			}
			v = (v << 4) | d
		}
		return v, true
	}

	var groups [8]uint16
	if left, right, compressed := strings.Cut(s, "::"); compressed {
		var leftGroups, rightGroups []uint16
		if left != "" {
			for g := range strings.SplitSeq(left, ":") {
				v, ok := parseGroup(g)
				if !ok {
					return out, false
				}
				leftGroups = append(leftGroups, v)
			}
		}
		if right != "" {
			for g := range strings.SplitSeq(right, ":") {
				v, ok := parseGroup(g)
				if !ok {
					return out, false
				}
				rightGroups = append(rightGroups, v)
			}
		}
		if len(leftGroups)+len(rightGroups) >= 8 {
			return out, false
		}
		copy(groups[:], leftGroups)
		copy(groups[8-len(rightGroups):], rightGroups)
	} else {
		parts := strings.Split(s, ":")
		if len(parts) != 8 {
			return out, false
		}
		for i, g := range parts {
			v, ok := parseGroup(g)
			if !ok {
				return out, false
			}
			groups[i] = v
		}
	}

	for i, v := range groups {
		out[2*i] = byte(v >> 8)
		out[2*i+1] = byte(v & 0xff)
	}
	return out, true
}

func isIPv6Unspecified(ip [16]byte) bool {
	return ip == [16]byte{}
}

func isIPv6Loopback(ip [16]byte) bool {
	for i := range 15 {
		if ip[i] != 0 {
			return false
		}
	}
	return ip[15] == 1
}

func isIPv6LinkLocal(ip [16]byte) bool {
	// fe80::/10
	return ip[0] == 0xfe && (ip[1]&0xc0) == 0x80
}

func isIPv6Multicast(ip [16]byte) bool {
	// ff00::/8
	return ip[0] == 0xff
}

func isIPv6Tailnet(ip [16]byte) bool {
	// Tailscale ULA fd7a:115c:a1e0::/48.
	return ip[0] == 0xfd && ip[1] == 0x7a && ip[2] == 0x11 && ip[3] == 0x5c && ip[4] == 0xa1 && ip[5] == 0xe0
}

func ipv4MappedIPv6(ip [16]byte) ([4]byte, bool) {
	for i := range 10 {
		if ip[i] != 0 {
			return [4]byte{}, false
		}
	}
	if ip[10] != 0xff || ip[11] != 0xff {
		return [4]byte{}, false
	}
	return [4]byte{ip[12], ip[13], ip[14], ip[15]}, true
}

func isForbiddenIPv6(ip [16]byte) bool {
	if isIPv6Unspecified(ip) || isIPv6LinkLocal(ip) || isIPv6Multicast(ip) {
		return true
	}
	if ip4, mapped := ipv4MappedIPv6(ip); mapped && isForbiddenIPv4(ip4) {
		return true
	}
	return false
}

func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ValidateRelPath validates a forward-slash workspace-relative path, rejecting
// empty paths, absolute paths, traversal ("." / ".."), NUL/control bytes,
// backslashes, empty segments, and reserved ".git" components.
func ValidateRelPath(relPath string) error {
	if relPath == "" {
		return errors.New("relative path cannot be empty")
	}
	if len(relPath) > MaxRelPathLen {
		return fmt.Errorf("relative path exceeds %d bytes", MaxRelPathLen)
	}
	if !utf8.ValidString(relPath) {
		return errors.New("relative path must be valid UTF-8")
	}
	if strings.HasPrefix(relPath, "/") || strings.HasSuffix(relPath, "/") {
		return errors.New("relative path must not start or end with '/'")
	}
	for _, r := range relPath {
		if r == 0 || r == '\\' || unicode.IsControl(r) {
			return errors.New("relative path contains forbidden control characters or backslash")
		}
	}
	for seg := range strings.SplitSeq(relPath, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("relative path contains empty or traversal segment")
		}
		if strings.EqualFold(seg, ".git") {
			return errors.New("relative path cannot target reserved .git directory")
		}
	}
	return nil
}

// ValidateRemoteRelPath validates a relative path arriving from or pushed to a
// remote agent provider. In addition to ValidateRelPath, it forbids overwriting
// Mixtape's own workspace.toml configuration file.
func ValidateRemoteRelPath(relPath string) error {
	if err := ValidateRelPath(relPath); err != nil {
		return err
	}
	if strings.EqualFold(relPath, WorkspaceConfigFile) {
		return errors.New("remote sync cannot modify workspace.toml")
	}
	return nil
}

// ValidateIndexedMarkdownPath validates that relPath matches the exact Markdown
// layout indexed by store.LoadWorkspaces:
//   - a visible top-level *.md file (case-insensitive .md, non-dotfile), or
//   - a visible *.md file under memory/, channels/, or routines/ with subdirectory depth <= MaxWorkspaceWalkDepth
//     (no dot-prefixed segments).
func ValidateIndexedMarkdownPath(relPath string) error {
	if err := ValidateRemoteRelPath(relPath); err != nil {
		return err
	}
	segs := strings.Split(relPath, "/")
	for _, seg := range segs {
		if strings.HasPrefix(seg, ".") {
			return fmt.Errorf("path %q cannot contain hidden dot-prefixed segments", relPath)
		}
	}
	base := segs[len(segs)-1]
	if len(base) <= 3 || !strings.EqualFold(base[len(base)-3:], ".md") {
		return fmt.Errorf("path %q must be a Markdown (.md) file", relPath)
	}
	if len(segs) == 1 {
		return nil
	}
	if segs[0] != MemoryDir && segs[0] != ChannelsDir && segs[0] != RoutinesDir {
		return fmt.Errorf("path %q must be top-level *.md or under %s/, %s/, or %s/", relPath, MemoryDir, ChannelsDir, RoutinesDir)
	}
	dirDepth := len(segs) - 2
	if dirDepth > MaxWorkspaceWalkDepth {
		return fmt.Errorf("path %q exceeds maximum subdirectory depth of %d", relPath, MaxWorkspaceWalkDepth)
	}
	return nil
}

// ValidateMCPBackupRelPath strictly validates a relative path accepted by the
// Core MCP `backup_agent_workspace` tool (Dot MCP push backups):
//   - INSTRUCTIONS.md
//   - skills.md
//   - mcp-servers.md
//   - memory/**/*.md (depth <= MaxWorkspaceWalkDepth, no hidden segments)
//   - routines/**/*.md (depth <= MaxWorkspaceWalkDepth, no hidden segments)
func ValidateMCPBackupRelPath(relPath string) error {
	if err := ValidateIndexedMarkdownPath(relPath); err != nil {
		return err
	}
	switch {
	case relPath == InstructionsFile, relPath == SkillsDocFile, relPath == MCPServersFile:
		return nil
	case strings.HasPrefix(relPath, MemoryDir+"/"), strings.HasPrefix(relPath, RoutinesDir+"/"):
		return nil
	default:
		return fmt.Errorf(
			"path %q is not allowlisted for backup_agent_workspace (allowed: %s, %s/*.md, %s/*.md, %s, %s)",
			relPath, InstructionsFile, MemoryDir, RoutinesDir, SkillsDocFile, MCPServersFile,
		)
	}
}

// ContentSHA256 computes the lowercase hex SHA-256 digest of UTF-8 content.
func ContentSHA256(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		ok := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f')
		if !ok {
			return false
		}
	}
	return true
}

// RemoteFile is one bounded UTF-8 file fetched from or pushed to an agent provider.
type RemoteFile struct {
	RelPath    string            `json:"rel_path"`
	Kind       WorkspaceFileKind `json:"kind"`
	Content    string            `json:"content"`
	SHA256     string            `json:"sha256,omitempty"`
	RemoteRev  string            `json:"remote_rev,omitempty"`
	ModifiedAt int64             `json:"modified_at,omitempty"`
}

// EffectiveSHA256 returns f.SHA256 when set, or computes ContentSHA256(f.Content).
func (f RemoteFile) EffectiveSHA256() string {
	if f.SHA256 != "" {
		return f.SHA256
	}
	return ContentSHA256(f.Content)
}

// Validate checks path safety, size bounds, UTF-8/NUL cleanliness, kind, and SHA-256 consistency.
func (f RemoteFile) Validate() error {
	if err := ValidateRemoteRelPath(f.RelPath); err != nil {
		return err
	}
	if f.Kind != "" && !f.Kind.Valid() {
		return fmt.Errorf("invalid file kind %q for %s", f.Kind, f.RelPath)
	}
	if len(f.Content) > MaxFileBytes {
		return fmt.Errorf("%s exceeds maximum size of %d bytes", f.RelPath, MaxFileBytes)
	}
	if !utf8.ValidString(f.Content) {
		return fmt.Errorf("%s is not valid UTF-8", f.RelPath)
	}
	if strings.ContainsRune(f.Content, 0) {
		return fmt.Errorf("%s contains a NUL byte", f.RelPath)
	}
	if f.SHA256 != "" {
		if !isValidSHA256Hex(f.SHA256) {
			return fmt.Errorf("%s has invalid sha256 digest", f.RelPath)
		}
		if f.SHA256 != ContentSHA256(f.Content) {
			return fmt.Errorf("%s sha256 does not match content", f.RelPath)
		}
	}
	return nil
}

// RemoteSnapshot is a bounded point-in-time file inventory fetched from an agent provider.
type RemoteSnapshot struct {
	Provider           ProviderKind        `json:"provider"`
	ExternalID         string              `json:"external_id,omitempty"`
	ResolvedExternalID string              `json:"resolved_external_id,omitempty"`
	DisplayName        string              `json:"display_name,omitempty"`
	AvatarColor        string              `json:"avatar_color,omitempty"`
	AvatarVariant      string              `json:"avatar_variant,omitempty"`
	Avatar             *AgentAvatarPayload `json:"avatar,omitempty"`
	AvatarSynced       bool                `json:"avatar_synced,omitempty"`
	FetchedAt          int64               `json:"fetched_at"`
	CompleteInventory  bool                `json:"complete_inventory"`
	Files              []RemoteFile        `json:"files"`
}

// Validate checks snapshot bounds (max 500 files, no duplicates, no case-folding
// file/folder collisions, no file-vs-directory prefix collisions) and validates every file.
func (s RemoteSnapshot) Validate() error {
	if s.Provider != "" && !s.Provider.Valid() {
		return fmt.Errorf("invalid snapshot provider %q", s.Provider)
	}
	if s.ExternalID != "" {
		if err := validateExternalID(s.ExternalID); err != nil {
			return err
		}
	}
	if s.ResolvedExternalID != "" {
		if err := validateExternalID(s.ResolvedExternalID); err != nil {
			return err
		}
	}
	if s.DisplayName != "" {
		if err := ValidateDisplayName(s.DisplayName); err != nil {
			return err
		}
	}
	if s.AvatarColor != "" {
		if err := ValidateAvatarColor(s.AvatarColor); err != nil {
			return err
		}
	}
	if s.AvatarVariant != "" {
		if err := ValidateAvatarVariant(s.AvatarVariant); err != nil {
			return err
		}
	}
	if s.Avatar != nil {
		if _, _, err := s.Avatar.DecodeAndValidate(); err != nil {
			return err
		}
	}
	if len(s.Files) > MaxFilesPerWorkspace {
		return fmt.Errorf("remote snapshot exceeds maximum of %d files", MaxFilesPerWorkspace)
	}
	seen := make(map[string]struct{}, len(s.Files))
	folded := make(map[string]string, len(s.Files))
	dirs := make(map[string]string)
	for _, f := range s.Files {
		if err := f.Validate(); err != nil {
			return err
		}
		if _, dup := seen[f.RelPath]; dup {
			return fmt.Errorf("remote snapshot contains duplicate path %q", f.RelPath)
		}
		lower := strings.ToLower(f.RelPath)
		if other, ok := folded[lower]; ok {
			return fmt.Errorf("remote snapshot paths %q and %q differ only in case", f.RelPath, other)
		}
		if dir, ok := dirs[lower]; ok {
			return fmt.Errorf("remote snapshot path %q is a file while %q is a directory", f.RelPath, dir)
		}
		type dirPair struct{ key, orig string }
		var newDirs []dirPair
		for i := range len(f.RelPath) {
			if f.RelPath[i] != '/' {
				continue
			}
			dir := f.RelPath[:i]
			key := strings.ToLower(dir)
			if file, ok := folded[key]; ok {
				return fmt.Errorf("remote snapshot path %q is a file while %q is a directory", file, dir)
			}
			if existing, ok := dirs[key]; ok {
				if existing != dir {
					return fmt.Errorf("remote snapshot directories %q and %q differ only in case", dir, existing)
				}
			} else {
				newDirs = append(newDirs, dirPair{key: key, orig: dir})
			}
		}
		for _, nd := range newDirs {
			dirs[nd.key] = nd.orig
		}
		folded[lower] = f.RelPath
		seen[f.RelPath] = struct{}{}
	}
	return nil
}

// LocalFileState represents the current on-disk state of a workspace file inside Knowledge.
type LocalFileState struct {
	RelPath string            `json:"rel_path"`
	Kind    WorkspaceFileKind `json:"kind"`
	Content string            `json:"content"`
	SHA256  string            `json:"sha256,omitempty"`
}

// EffectiveSHA256 computes ContentSHA256(l.Content) so reconciliation never
// trusts a potentially stale caller-supplied digest.
func (l LocalFileState) EffectiveSHA256() string {
	return ContentSHA256(l.Content)
}

// FileSyncEntry records the last-synchronized baseline for one workspace file.
type FileSyncEntry struct {
	RelPath       string            `json:"rel_path"`
	Kind          WorkspaceFileKind `json:"kind"`
	BaseSHA256    string            `json:"base_sha256"`
	RemoteRev     string            `json:"remote_rev,omitempty"`
	LastSyncedAt  int64             `json:"last_synced_at,omitempty"`
	RemoteRemoved bool              `json:"remote_removed,omitempty"`
}

// Conflict records a three-way divergence where neither side may be silently overwritten.
type Conflict struct {
	RelPath      string `json:"rel_path"`
	BaseSHA256   string `json:"base_sha256,omitempty"`
	LocalSHA256  string `json:"local_sha256,omitempty"`
	RemoteSHA256 string `json:"remote_sha256,omitempty"`
	RemoteRev    string `json:"remote_rev,omitempty"`
	DetectedAt   int64  `json:"detected_at"`
	Reason       string `json:"reason,omitempty"`
}

// SyncState holds the persisted synchronization baseline and open conflicts for one workspace.
type SyncState struct {
	Slug                   kernel.Slug              `json:"slug"`
	Provider               ProviderKind             `json:"provider"`
	ExternalID             string                   `json:"external_id,omitempty"`
	LastSyncAt             int64                    `json:"last_sync_at,omitempty"`
	LastError              string                   `json:"last_error,omitempty"`
	LastMigrationUndoSHA   string                   `json:"last_migration_undo_sha,omitempty"`
	LastMigrationCommitSHA string                   `json:"last_migration_commit_sha,omitempty"`
	LastMigrationPaths     []string                 `json:"last_migration_paths,omitempty"`
	Files                  map[string]FileSyncEntry `json:"files"`
	Conflicts              []Conflict               `json:"conflicts,omitempty"`
}

// WorkspaceFile is one Markdown or metadata file read from <knowledge>/workspaces/<slug>/.
type WorkspaceFile struct {
	RelPath string                            `json:"rel_path"`
	Name    string                            `json:"name"`
	Path    string                            `json:"path"`
	Kind    WorkspaceFileKind                 `json:"kind"`
	Body    kernel.Untrusted[kernel.Markdown] `json:"-"`
	SHA256  string                            `json:"sha256,omitempty"`
	Flags   []scan.Flag                       `json:"flags,omitempty"`
}

// WorkspaceView is the read-only catalog representation of an agent workspace.
type WorkspaceView struct {
	Config       WorkspaceConfig `json:"config"`
	Path         string          `json:"path"`
	Instructions *WorkspaceFile  `json:"instructions,omitempty"`
	Memory       []WorkspaceFile `json:"memory,omitempty"`
	Channels     []WorkspaceFile `json:"channels,omitempty"`
	Routines     []WorkspaceFile `json:"routines,omitempty"`
	MCPServers   *WorkspaceFile  `json:"mcp_servers,omitempty"`
	SkillsDoc    *WorkspaceFile  `json:"skills_doc,omitempty"`
	Flags        []scan.Flag     `json:"flags,omitempty"`
	ExtraFiles   []WorkspaceFile `json:"extra_files,omitempty"`
}

// Sort puts all file lists in v into deterministic path order.
func (v *WorkspaceView) Sort() {
	cmpFile := func(a, b WorkspaceFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	}
	slices.SortFunc(v.Memory, cmpFile)
	slices.SortFunc(v.Channels, cmpFile)
	slices.SortFunc(v.Routines, cmpFile)
	slices.SortFunc(v.ExtraFiles, cmpFile)
}
