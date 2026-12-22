// Package routines holds Mixtape's pure domain types, deterministic TOML
// routine.toml parser/formatter, slug helper, backup-only three-way
// reconciler, and hexagonal StateStore port for scheduled tasks and routines
// backed up under <knowledge>/routines/<slug>/.
//
// This package is 100% pure Go (zero OS, filesystem, network, or process I/O).
package routines

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// errSecretInConfig marks validation failures caused by secret-shaped config values.
var errSecretInConfig = errors.New("secret-shaped value")

// Routine layout constants and safety bounds.
const (
	// RoutinesDir is the directory inside the Knowledge repository holding routines.
	RoutinesDir = "routines"
	// ConfigFile is the per-routine configuration file name.
	ConfigFile = "routine.toml"
	// PromptFile is the per-routine Markdown prompt file name.
	PromptFile = "PROMPT.md"
	// GateScriptFile is the optional non-executable (0644) gate script backup file name.
	GateScriptFile = "gate.sh"
	// SchemaVersion is the supported routine.toml schema version.
	SchemaVersion = 1

	// MaxRoutines caps the number of routines loaded or synced in one snapshot.
	MaxRoutines = 500
	// MaxPromptBytes caps the byte size of one PROMPT.md file.
	MaxPromptBytes = 512 * 1024
	// MaxGateScriptBytes caps the byte size of one gate.sh file.
	MaxGateScriptBytes = 64 * 1024
	// MaxConfigBytes caps the byte size of one routine.toml file.
	MaxConfigBytes = 64 * 1024

	// MaxTitleLen caps rune count for a routine title.
	MaxTitleLen = 256
	// MaxMachineLen caps rune count for a machine label.
	MaxMachineLen = 64
	// MaxExternalIDLen caps byte length for an external routine identifier.
	MaxExternalIDLen = 128
	// MaxProjectLen caps rune count for a sanitized project slug/title.
	MaxProjectLen = 128
	// MaxLabelLen caps rune count for short metadata labels.
	MaxLabelLen = 128
	// MaxModelLen caps rune count for a model label.
	MaxModelLen = 128
	// MaxScheduleFieldLen caps rune count for schedule string fields.
	MaxScheduleFieldLen = 256
	// MaxBaseRefLen caps rune count for a workspace strategy base ref.
	MaxBaseRefLen = 128
	// MaxTimestampLen caps rune count for timestamp/revision strings.
	MaxTimestampLen = 64
	// MaxWeekdays caps the number of weekday entries in a fixed_time schedule.
	MaxWeekdays = 7
)

// SourceKind identifies where a routine originated.
type SourceKind string

const (
	// SourceT3 is a scheduled task collected read-only from T3 Code.
	SourceT3 SourceKind = "t3"
	// SourceManual is a routine authored or maintained manually in Knowledge.
	SourceManual SourceKind = "manual"
)

// AllSourceKinds returns all supported SourceKind values in canonical order.
func AllSourceKinds() []SourceKind {
	return []SourceKind{SourceT3, SourceManual}
}

// ParseSourceKind parses a canonical source identifier (case-insensitive).
func ParseSourceKind(raw string) (SourceKind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(SourceT3):
		return SourceT3, nil
	case string(SourceManual):
		return SourceManual, nil
	default:
		return "", fmt.Errorf("unknown routine source %q", raw)
	}
}

// Valid reports whether s is a known SourceKind.
func (s SourceKind) Valid() bool {
	switch s {
	case SourceT3, SourceManual:
		return true
	}
	return false
}

// ID returns the stable wire identifier.
func (s SourceKind) ID() string {
	switch s {
	case SourceT3:
		return "t3"
	case SourceManual:
		return "manual"
	}
	return ""
}

// String implements fmt.Stringer.
func (s SourceKind) String() string { return s.ID() }

// DisplayName returns a human-readable label for the source.
func (s SourceKind) DisplayName() string {
	switch s {
	case SourceT3:
		return "T3 Code"
	case SourceManual:
		return "Manual"
	}
	return ""
}

// UnmarshalJSON rejects unknown source identifiers.
func (s *SourceKind) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseSourceKind(raw)
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

// UnmarshalText rejects unknown source identifiers.
func (s *SourceKind) UnmarshalText(text []byte) error {
	parsed, err := ParseSourceKind(string(text))
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

// ScheduleType identifies how a routine is triggered or scheduled.
type ScheduleType string

const (
	// ScheduleInterval triggers periodically every N milliseconds.
	ScheduleInterval ScheduleType = "interval"
	// ScheduleFixedTime triggers at a fixed time of day (optionally on specific weekdays).
	ScheduleFixedTime ScheduleType = "fixed_time"
	// ScheduleOnce triggers once at a specific timestamp.
	ScheduleOnce ScheduleType = "once"
	// ScheduleCron triggers on a cron expression.
	ScheduleCron ScheduleType = "cron"
	// ScheduleWebhook triggers from an inbound webhook (boolean metadata only; never secrets).
	ScheduleWebhook ScheduleType = "webhook"
	// ScheduleEvent triggers from an internal or external event name.
	ScheduleEvent ScheduleType = "event"
)

// AllScheduleTypes returns all supported ScheduleType values in canonical order.
func AllScheduleTypes() []ScheduleType {
	return []ScheduleType{
		ScheduleInterval,
		ScheduleFixedTime,
		ScheduleOnce,
		ScheduleCron,
		ScheduleWebhook,
		ScheduleEvent,
	}
}

// ParseScheduleType parses a canonical schedule type identifier (case-insensitive).
func ParseScheduleType(raw string) (ScheduleType, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(ScheduleInterval):
		return ScheduleInterval, nil
	case string(ScheduleFixedTime):
		return ScheduleFixedTime, nil
	case string(ScheduleOnce):
		return ScheduleOnce, nil
	case string(ScheduleCron):
		return ScheduleCron, nil
	case string(ScheduleWebhook):
		return ScheduleWebhook, nil
	case string(ScheduleEvent):
		return ScheduleEvent, nil
	default:
		return "", fmt.Errorf("unknown schedule type %q", raw)
	}
}

// Valid reports whether t is a known ScheduleType.
func (t ScheduleType) Valid() bool {
	switch t {
	case ScheduleInterval, ScheduleFixedTime, ScheduleOnce, ScheduleCron, ScheduleWebhook, ScheduleEvent:
		return true
	}
	return false
}

// ID returns the stable wire identifier.
func (t ScheduleType) ID() string {
	switch t {
	case ScheduleInterval:
		return "interval"
	case ScheduleFixedTime:
		return "fixed_time"
	case ScheduleOnce:
		return "once"
	case ScheduleCron:
		return "cron"
	case ScheduleWebhook:
		return "webhook"
	case ScheduleEvent:
		return "event"
	}
	return ""
}

// String implements fmt.Stringer.
func (t ScheduleType) String() string { return t.ID() }

// DisplayName returns a human-readable label for the schedule type.
func (t ScheduleType) DisplayName() string {
	switch t {
	case ScheduleInterval:
		return "Interval"
	case ScheduleFixedTime:
		return "Fixed time"
	case ScheduleOnce:
		return "One-time"
	case ScheduleCron:
		return "Cron"
	case ScheduleWebhook:
		return "Webhook"
	case ScheduleEvent:
		return "Event"
	}
	return ""
}

// UnmarshalJSON rejects unknown schedule types.
func (t *ScheduleType) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseScheduleType(raw)
	if err != nil {
		return err
	}
	*t = parsed
	return nil
}

// UnmarshalText rejects unknown schedule types.
func (t *ScheduleType) UnmarshalText(text []byte) error {
	parsed, err := ParseScheduleType(string(text))
	if err != nil {
		return err
	}
	*t = parsed
	return nil
}

// ScheduleSpec describes when or how a routine runs (strictly non-secret metadata).
type ScheduleSpec struct {
	Type                  ScheduleType `json:"type"`
	EveryMS               int64        `json:"every_ms,omitempty"`
	TimeOfDay             string       `json:"time_of_day,omitempty"`
	Weekdays              []int        `json:"weekdays,omitempty"`
	RunAt                 string       `json:"run_at,omitempty"`
	Cron                  string       `json:"cron,omitempty"`
	Timezone              string       `json:"timezone,omitempty"`
	Event                 string       `json:"event,omitempty"`
	HasSignature          bool         `json:"has_signature,omitempty"`
	MaxDeliveryAgeMinutes int64        `json:"max_delivery_age_minutes,omitempty"`
}

// Validate checks every invariant on ScheduleSpec.
func (s ScheduleSpec) Validate() error {
	if !s.Type.Valid() {
		return fmt.Errorf("invalid schedule type %q", s.Type)
	}
	if s.EveryMS < 0 {
		return errors.New("schedule.every_ms must be non-negative")
	}
	if s.MaxDeliveryAgeMinutes < 0 {
		return errors.New("schedule.max_delivery_age_minutes must be non-negative")
	}
	if s.TimeOfDay != "" {
		if err := validatePlainLabel("schedule.time_of_day", s.TimeOfDay, MaxScheduleFieldLen); err != nil {
			return err
		}
	}
	if len(s.Weekdays) > MaxWeekdays {
		return fmt.Errorf("schedule.weekdays exceeds maximum of %d entries", MaxWeekdays)
	}
	for _, wd := range s.Weekdays {
		if wd < 0 || wd > 7 {
			return fmt.Errorf("schedule.weekdays value %d must be between 0 and 7", wd)
		}
	}
	if s.RunAt != "" {
		if err := validatePlainLabel("schedule.run_at", s.RunAt, MaxScheduleFieldLen); err != nil {
			return err
		}
	}
	if s.Cron != "" {
		if err := validatePlainLabel("schedule.cron", s.Cron, MaxScheduleFieldLen); err != nil {
			return err
		}
	}
	if s.Timezone != "" {
		if err := validatePlainLabel("schedule.timezone", s.Timezone, MaxScheduleFieldLen); err != nil {
			return err
		}
	}
	if s.Event != "" {
		if err := validatePlainLabel("schedule.event", s.Event, MaxScheduleFieldLen); err != nil {
			return err
		}
	}
	return nil
}

// ExecutionSpec describes runtime execution modes for a routine.
type ExecutionSpec struct {
	RuntimeMode     string `json:"runtime_mode,omitempty"`
	InteractionMode string `json:"interaction_mode,omitempty"`
	ThreadMode      string `json:"thread_mode,omitempty"`
	SendMode        string `json:"send_mode,omitempty"`
	ThreadID        string `json:"thread_id,omitempty"`
}

// IsZero reports whether all ExecutionSpec fields are empty.
func (e ExecutionSpec) IsZero() bool {
	return e.RuntimeMode == "" &&
		e.InteractionMode == "" &&
		e.ThreadMode == "" &&
		e.SendMode == "" &&
		e.ThreadID == ""
}

// Validate checks every invariant on ExecutionSpec.
func (e ExecutionSpec) Validate() error {
	for _, pair := range [...]struct {
		field string
		val   string
	}{
		{"execution.runtime_mode", e.RuntimeMode},
		{"execution.interaction_mode", e.InteractionMode},
		{"execution.thread_mode", e.ThreadMode},
		{"execution.send_mode", e.SendMode},
	} {
		if pair.val != "" {
			if err := validatePlainLabel(pair.field, pair.val, MaxLabelLen); err != nil {
				return err
			}
		}
	}
	if e.ThreadID != "" {
		if err := validateIdentifier("execution.thread_id", e.ThreadID, MaxExternalIDLen); err != nil {
			return err
		}
	}
	return nil
}

// WorkspaceStrategySpec describes how a routine prepares its git workspace.
type WorkspaceStrategySpec struct {
	Type            string `json:"type,omitempty"`
	BaseRef         string `json:"base_ref,omitempty"`
	StartFromOrigin bool   `json:"start_from_origin,omitempty"`
}

// IsZero reports whether all WorkspaceStrategySpec fields are unset.
func (w WorkspaceStrategySpec) IsZero() bool {
	return w.Type == "" && w.BaseRef == "" && !w.StartFromOrigin
}

// Validate checks every invariant on WorkspaceStrategySpec.
func (w WorkspaceStrategySpec) Validate() error {
	if w.Type != "" {
		if err := validatePlainLabel("workspace_strategy.type", w.Type, MaxLabelLen); err != nil {
			return err
		}
	}
	if w.BaseRef != "" {
		if err := validatePlainLabel("workspace_strategy.base_ref", w.BaseRef, MaxBaseRefLen); err != nil {
			return err
		}
	}
	return nil
}

// ModelSpec describes the allowlisted model selection metadata for a routine.
type ModelSpec struct {
	Provider        string `json:"provider,omitempty"`
	InstanceID      string `json:"instance_id,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	FastMode        *bool  `json:"fast_mode,omitempty"`
}

// IsZero reports whether all ModelSpec fields are unset.
func (m ModelSpec) IsZero() bool {
	return m.Provider == "" &&
		m.InstanceID == "" &&
		m.Model == "" &&
		m.ReasoningEffort == "" &&
		m.FastMode == nil
}

// Validate checks every invariant on ModelSpec.
func (m ModelSpec) Validate() error {
	if m.Provider != "" {
		if err := validatePlainLabel("model.provider", m.Provider, MaxLabelLen); err != nil {
			return err
		}
	}
	if m.InstanceID != "" {
		if err := validateIdentifier("model.instance_id", m.InstanceID, MaxExternalIDLen); err != nil {
			return err
		}
	}
	if m.Model != "" {
		if err := validatePlainLabel("model.model", m.Model, MaxModelLen); err != nil {
			return err
		}
	}
	if m.ReasoningEffort != "" {
		if err := validatePlainLabel("model.reasoning_effort", m.ReasoningEffort, MaxLabelLen); err != nil {
			return err
		}
	}
	return nil
}

// RoutineConfig models <knowledge>/routines/<slug>/routine.toml (schema v1).
type RoutineConfig struct {
	Schema            int                   `json:"schema"`
	Slug              kernel.Slug           `json:"slug"`
	Source            SourceKind            `json:"source"`
	Machine           string                `json:"machine,omitempty"`
	ExternalID        string                `json:"external_id,omitempty"`
	Title             string                `json:"title"`
	Enabled           bool                  `json:"enabled"`
	Project           string                `json:"project,omitempty"`
	HasGateScript     bool                  `json:"has_gate_script,omitempty"`
	HasWebhookTrigger bool                  `json:"has_webhook_trigger,omitempty"`
	CreatedBy         string                `json:"created_by,omitempty"`
	CreationSource    string                `json:"creation_source,omitempty"`
	Schedule          ScheduleSpec          `json:"schedule"`
	Execution         ExecutionSpec         `json:"execution,omitempty"`
	WorkspaceStrategy WorkspaceStrategySpec `json:"workspace_strategy,omitempty"`
	Model             ModelSpec             `json:"model,omitempty"`
}

// EffectiveTitle returns Title when set, or the routine slug.
func (c RoutineConfig) EffectiveTitle() string {
	if strings.TrimSpace(c.Title) != "" {
		return c.Title
	}
	return string(c.Slug)
}

// Validate checks every invariant on RoutineConfig, rejecting unknown schema
// versions, invalid slugs/sources, raw absolute paths in project, control
// characters, and secret-shaped field values.
func (c RoutineConfig) Validate() error {
	if c.Schema != SchemaVersion {
		return fmt.Errorf("unsupported routine.toml schema %d (expected %d)", c.Schema, SchemaVersion)
	}
	if _, err := kernel.NewSlug(string(c.Slug)); err != nil {
		return fmt.Errorf("invalid routine slug: %w", err)
	}
	if !c.Source.Valid() {
		return fmt.Errorf("invalid routine source %q", c.Source)
	}
	if c.Machine != "" {
		if err := validatePlainLabel("machine", c.Machine, MaxMachineLen); err != nil {
			return err
		}
	}
	if c.ExternalID != "" {
		if err := validateIdentifier("external_id", c.ExternalID, MaxExternalIDLen); err != nil {
			return err
		}
	}
	if strings.TrimSpace(c.Title) == "" {
		return errors.New("title is required")
	}
	if err := validatePlainLabel("title", c.Title, MaxTitleLen); err != nil {
		return err
	}
	if c.Project != "" {
		if err := ValidateProjectLabel(c.Project); err != nil {
			return err
		}
	}
	if c.CreatedBy != "" {
		if err := validatePlainLabel("created_by", c.CreatedBy, MaxLabelLen); err != nil {
			return err
		}
	}
	if c.CreationSource != "" {
		if err := validatePlainLabel("creation_source", c.CreationSource, MaxLabelLen); err != nil {
			return err
		}
	}
	if err := c.Schedule.Validate(); err != nil {
		return err
	}
	if err := c.Execution.Validate(); err != nil {
		return err
	}
	if err := c.WorkspaceStrategy.Validate(); err != nil {
		return err
	}
	if err := c.Model.Validate(); err != nil {
		return err
	}
	return nil
}

// ValidateProjectLabel verifies that project is a sanitized slug or display title
// and never a raw filesystem path (absolute, home-relative, drive-letter, or
// containing path separators or traversal segments).
func ValidateProjectLabel(project string) error {
	if err := validatePlainLabel("project", project, MaxProjectLen); err != nil {
		return err
	}
	if strings.HasPrefix(project, "/") ||
		strings.HasPrefix(project, "\\") ||
		strings.HasPrefix(project, "~") ||
		strings.ContainsAny(project, `/\`) ||
		strings.Contains(project, "..") {
		return errors.New("project must be a sanitized slug or title, not a filesystem path")
	}
	if len(project) >= 2 &&
		((project[0] >= 'a' && project[0] <= 'z') || (project[0] >= 'A' && project[0] <= 'Z')) &&
		project[1] == ':' {
		return errors.New("project must be a sanitized slug or title, not a filesystem path")
	}
	return nil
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
		return fmt.Errorf("%w: %s looks like a secret and cannot be stored in routine.toml", errSecretInConfig, field)
	}
	return nil
}

func validateIdentifier(field, id string, maxBytes int) error {
	if id != strings.TrimSpace(id) {
		return fmt.Errorf("%s cannot have leading or trailing whitespace", field)
	}
	if len(id) > maxBytes {
		return fmt.Errorf("%s must be at most %d bytes", field, maxBytes)
	}
	for i := range len(id) {
		b := id[i]
		if b <= 0x20 || b >= 0x7f || b == '/' || b == '\\' {
			return fmt.Errorf("%s must be printable ASCII without spaces or path separators", field)
		}
	}
	if strings.Contains(id, "..") {
		return fmt.Errorf("%s cannot contain '..'", field)
	}
	if _, hasSecret := secret.FirstLine(id); hasSecret {
		return fmt.Errorf("%w: %s looks like a secret and cannot be stored in routine.toml", errSecretInConfig, field)
	}
	return nil
}

// DeriveRoutineSlug constructs a deterministic, collision-resistant kernel.Slug
// of the form `<machine-slug>-<title-slug>-<short-id6>`, clamped to kernel.MaxSlugLen (64).
func DeriveRoutineSlug(machine, title, externalID string) kernel.Slug {
	const (
		shortIDLen    = 6
		maxMachineSeg = 20
		maxPrefixLen  = kernel.MaxSlugLen - 1 - shortIDLen // 57
	)

	hashInput := strings.TrimSpace(externalID)
	if hashInput == "" {
		hashInput = strings.TrimSpace(machine) + "\x00" + strings.TrimSpace(title)
	}
	sum := sha256.Sum256([]byte(hashInput))
	shortID := hex.EncodeToString(sum[:3]) // 6 lowercase hex chars

	machineSlug := slugifyFragment(machine)
	titleSlug := slugifyFragment(title)

	var prefix string
	switch {
	case machineSlug != "" && titleSlug != "":
		m := clampSlugFragment(machineSlug, maxMachineSeg)
		rem := maxPrefixLen - len(m) - 1
		t := clampSlugFragment(titleSlug, rem)
		if t != "" {
			prefix = m + "-" + t
		} else {
			prefix = m
		}
	case machineSlug != "":
		prefix = clampSlugFragment(machineSlug, maxPrefixLen)
	case titleSlug != "":
		prefix = clampSlugFragment(titleSlug, maxPrefixLen)
	default:
		prefix = "routine"
	}

	raw := prefix + "-" + shortID
	slug, err := kernel.NewSlug(raw)
	if err != nil {
		return kernel.Slug("routine-" + shortID)
	}
	return slug
}

func slugifyFragment(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	lastHyphen := true
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastHyphen = false
		} else if !lastHyphen {
			b.WriteByte('-')
			lastHyphen = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func clampSlugFragment(s string, maxLen int) string {
	if maxLen <= 0 || s == "" {
		return ""
	}
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	return strings.TrimRight(s, "-")
}

// ContentSHA256 computes the lowercase hex SHA-256 digest of UTF-8 content.
func ContentSHA256(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// CombinedRoutineSHA256 computes a deterministic combined digest covering
// routine.toml, PROMPT.md, and optional gate.sh (empty string when absent).
func CombinedRoutineSHA256(configSHA, promptSHA, gateScriptSHA string) string {
	return ContentSHA256(configSHA + "\x00" + promptSHA + "\x00" + gateScriptSHA)
}

// RoutineFile holds one text file (PROMPT.md or gate.sh) loaded from <knowledge>/routines/<slug>/.
type RoutineFile struct {
	RelPath string                   `json:"rel_path"`
	Path    string                   `json:"path"`
	Body    kernel.Untrusted[string] `json:"-"`
	SHA256  string                   `json:"sha256,omitempty"`
	Flags   []scan.Flag              `json:"flags,omitempty"`
}

// RoutineView is the read-only catalog representation of a backed-up routine.
type RoutineView struct {
	Config       RoutineConfig `json:"config"`
	Path         string        `json:"path"`
	ConfigSHA256 string        `json:"config_sha256,omitempty"`
	Prompt       *RoutineFile  `json:"prompt,omitempty"`
	GateScript   *RoutineFile  `json:"gate_script,omitempty"`
	Flags        []scan.Flag   `json:"flags,omitempty"`
}

// RemoteRoutine is one bounded, redacted routine collected from an external source.
type RemoteRoutine struct {
	Slug       kernel.Slug   `json:"slug"`
	Config     RoutineConfig `json:"config"`
	Prompt     string        `json:"prompt"`
	GateScript string        `json:"gate_script,omitempty"`
	RemoteRev  string        `json:"remote_rev,omitempty"`
	CreatedAt  string        `json:"created_at,omitempty"`
	UpdatedAt  string        `json:"updated_at,omitempty"`
}

// Validate checks slug, config, size bounds, UTF-8/NUL cleanliness, and metadata fields.
func (r RemoteRoutine) Validate() error {
	validSlug, err := kernel.NewSlug(string(r.Slug))
	if err != nil {
		return fmt.Errorf("invalid routine slug: %w", err)
	}
	cfg := r.Config
	if cfg.Slug == "" {
		cfg.Slug = validSlug
	} else if cfg.Slug != validSlug {
		return fmt.Errorf("routine config slug %q does not match routine slug %q", cfg.Slug, validSlug)
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if len(r.Prompt) > MaxPromptBytes {
		return fmt.Errorf("%s prompt exceeds maximum size of %d bytes", validSlug, MaxPromptBytes)
	}
	if !utf8.ValidString(r.Prompt) {
		return fmt.Errorf("%s prompt is not valid UTF-8", validSlug)
	}
	if strings.ContainsRune(r.Prompt, 0) {
		return fmt.Errorf("%s prompt contains a NUL byte", validSlug)
	}
	if len(r.GateScript) > MaxGateScriptBytes {
		return fmt.Errorf("%s gate.sh exceeds maximum size of %d bytes", validSlug, MaxGateScriptBytes)
	}
	if !utf8.ValidString(r.GateScript) {
		return fmt.Errorf("%s gate.sh is not valid UTF-8", validSlug)
	}
	if strings.ContainsRune(r.GateScript, 0) {
		return fmt.Errorf("%s gate.sh contains a NUL byte", validSlug)
	}
	if r.GateScript != "" && !cfg.HasGateScript {
		return fmt.Errorf("%s provides gate_script but config.has_gate_script is false", validSlug)
	}
	if r.GateScript == "" && cfg.HasGateScript {
		return fmt.Errorf("%s sets config.has_gate_script true but provides no gate_script", validSlug)
	}
	for _, pair := range [...]struct {
		field string
		val   string
	}{
		{"remote_rev", r.RemoteRev},
		{"created_at", r.CreatedAt},
		{"updated_at", r.UpdatedAt},
	} {
		if pair.val != "" {
			if err := validatePlainLabel(pair.field, pair.val, MaxTimestampLen); err != nil {
				return err
			}
		}
	}
	return nil
}

// RemoteSnapshot is a bounded point-in-time routine inventory collected from one source.
type RemoteSnapshot struct {
	Source            SourceKind      `json:"source"`
	Machine           string          `json:"machine,omitempty"`
	FetchedAt         int64           `json:"fetched_at"`
	CompleteInventory bool            `json:"complete_inventory"`
	Routines          []RemoteRoutine `json:"routines"`
}

// Validate checks snapshot bounds, source validity, duplicate slugs, and every routine.
func (s RemoteSnapshot) Validate() error {
	if !s.Source.Valid() {
		return fmt.Errorf("invalid snapshot source %q", s.Source)
	}
	if s.Machine != "" {
		if err := validatePlainLabel("machine", s.Machine, MaxMachineLen); err != nil {
			return err
		}
	}
	if len(s.Routines) > MaxRoutines {
		return fmt.Errorf("remote snapshot exceeds maximum of %d routines", MaxRoutines)
	}
	seenSlugs := make(map[kernel.Slug]struct{}, len(s.Routines))
	seenExtIDs := make(map[string]kernel.Slug, len(s.Routines))
	for _, rt := range s.Routines {
		if err := rt.Validate(); err != nil {
			return err
		}
		if rt.Config.Source != s.Source {
			return fmt.Errorf("routine %q source %q does not match snapshot source %q", rt.Slug, rt.Config.Source, s.Source)
		}
		if _, dup := seenSlugs[rt.Slug]; dup {
			return fmt.Errorf("remote snapshot contains duplicate routine slug %q", rt.Slug)
		}
		seenSlugs[rt.Slug] = struct{}{}
		if rt.Config.ExternalID != "" {
			if prev, dup := seenExtIDs[rt.Config.ExternalID]; dup {
				return fmt.Errorf("remote snapshot contains duplicate external_id %q (%q and %q)", rt.Config.ExternalID, prev, rt.Slug)
			}
			seenExtIDs[rt.Config.ExternalID] = rt.Slug
		}
	}
	return nil
}

// LocalRoutineState represents the current on-disk state of one routine folder
// under <knowledge>/routines/<slug>/.
type LocalRoutineState struct {
	Slug          kernel.Slug `json:"slug"`
	ConfigTOML    string      `json:"config_toml"`
	Prompt        string      `json:"prompt"`
	GateScript    string      `json:"gate_script,omitempty"`
	HasGateScript bool        `json:"has_gate_script,omitempty"`
}

// Hashes computes fresh SHA-256 digests directly from the on-disk file bytes.
func (l LocalRoutineState) Hashes() (configSHA, promptSHA, gateSHA, combined string) {
	configSHA = ContentSHA256(l.ConfigTOML)
	promptSHA = ContentSHA256(l.Prompt)
	if l.HasGateScript || l.GateScript != "" {
		gateSHA = ContentSHA256(l.GateScript)
	}
	combined = CombinedRoutineSHA256(configSHA, promptSHA, gateSHA)
	return configSHA, promptSHA, gateSHA, combined
}

// RoutineSyncEntry records the last-synchronized baseline for one routine slug.
type RoutineSyncEntry struct {
	Slug             kernel.Slug `json:"slug"`
	ExternalID       string      `json:"external_id,omitempty"`
	BaseConfigSHA256 string      `json:"base_config_sha256"`
	BasePromptSHA256 string      `json:"base_prompt_sha256"`
	BaseGateSHA256   string      `json:"base_gate_sha256,omitempty"`
	BaseCombinedSHA  string      `json:"base_combined_sha256"`
	RemoteRev        string      `json:"remote_rev,omitempty"`
	LastSyncedAt     int64       `json:"last_synced_at,omitempty"`
	RemoteRemoved    bool        `json:"remote_removed,omitempty"`
}

// EffectiveBaseCombinedSHA returns BaseCombinedSHA when set, or recomputes it
// from the individual base file digests.
func (e RoutineSyncEntry) EffectiveBaseCombinedSHA() string {
	if e.BaseCombinedSHA != "" {
		return e.BaseCombinedSHA
	}
	if e.BaseConfigSHA256 == "" && e.BasePromptSHA256 == "" && e.BaseGateSHA256 == "" {
		return ""
	}
	return CombinedRoutineSHA256(e.BaseConfigSHA256, e.BasePromptSHA256, e.BaseGateSHA256)
}

// Conflict records a three-way divergence where local edits are preserved and
// never silently overwritten.
type Conflict struct {
	Slug         kernel.Slug `json:"slug"`
	BaseSHA256   string      `json:"base_sha256,omitempty"`
	LocalSHA256  string      `json:"local_sha256,omitempty"`
	RemoteSHA256 string      `json:"remote_sha256,omitempty"`
	RemoteRev    string      `json:"remote_rev,omitempty"`
	DetectedAt   int64       `json:"detected_at"`
	Reason       string      `json:"reason,omitempty"`
}

// SyncState holds the out-of-git synchronization baseline and open conflicts
// for one routine source key (persisted under <stateDir>/routines/<source-key>.json).
type SyncState struct {
	SourceKey  kernel.Slug                      `json:"source_key"`
	Source     SourceKind                       `json:"source"`
	Machine    string                           `json:"machine,omitempty"`
	LastSyncAt int64                            `json:"last_sync_at,omitempty"`
	LastError  string                           `json:"last_error,omitempty"`
	Routines   map[kernel.Slug]RoutineSyncEntry `json:"routines"`
	Conflicts  []Conflict                       `json:"conflicts,omitempty"`
}

func cloneWeekdaysSorted(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}
