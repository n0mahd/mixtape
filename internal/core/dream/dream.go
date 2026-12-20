// Package dream implements Mixtape's memory dreaming policy (mixtape/dream.toml),
// client run report wire types, Decision 0109 skill auto-apply boundaries, and
// run-summary sanitization. Pure Go stdlib only — no I/O, no arbitrary shell commands.
package dream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// Policy path and validation bounds for mixtape/dream.toml and run reports.
const (
	// File is the path of the dreaming policy file inside the Knowledge repository.
	File = "mixtape/dream.toml"

	// DefaultSessionThreshold is the default number of agent sessions between automatic dreaming passes.
	DefaultSessionThreshold uint32 = 15
	// DefaultDeepIntervalDays is the default interval in days between Deep dreaming audits.
	DefaultDeepIntervalDays uint32 = 30
	// MinSessionThreshold is the minimum allowed session_threshold.
	MinSessionThreshold uint32 = 1
	// MaxSessionThreshold is the maximum allowed session_threshold.
	MaxSessionThreshold uint32 = 500
	// MinDeepIntervalDays is the minimum allowed deep_interval_days.
	MinDeepIntervalDays uint32 = 1
	// MaxDeepIntervalDays is the maximum allowed deep_interval_days.
	MaxDeepIntervalDays uint32 = 365
	// MaxSummaryBytes is the maximum UTF-8 byte length kept for a run report's summary.
	MaxSummaryBytes = 4096
	// MaxMachineLen is the maximum character count for a paired machine name.
	MaxMachineLen = 64

	daySecs  uint64 = 86_400
	weekSecs uint64 = 7 * daySecs
)

// ScopeMode is the autonomy level for a single Dreaming area (Memory, Instructions, or Skills).
type ScopeMode string

const (
	// ScopeOff means Dreaming does not touch this area.
	ScopeOff ScopeMode = "off"
	// ScopeSuggest means Dreaming stages reviewable proposals on /proposals for the owner.
	ScopeSuggest ScopeMode = "suggest"
	// ScopeOn means Dreaming applies clean changes directly (bounded by Decision 0109).
	ScopeOn ScopeMode = "on"
)

// AllScopeModes returns all modes in display order.
func AllScopeModes() [3]ScopeMode {
	return [3]ScopeMode{ScopeOff, ScopeSuggest, ScopeOn}
}

// ID returns the stable wire identifier ("off", "suggest", "on").
func (m ScopeMode) ID() string {
	switch m {
	case ScopeOff:
		return "off"
	case ScopeSuggest:
		return "suggest"
	case ScopeOn:
		return "on"
	}
	return ""
}

// String implements fmt.Stringer using the wire ID.
func (m ScopeMode) String() string { return m.ID() }

// ParseScopeMode parses a scope mode identifier (accepting "propose" for Suggest and "auto" for On).
func ParseScopeMode(s string) (ScopeMode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "off":
		return ScopeOff, true
	case "suggest", "propose":
		return ScopeSuggest, true
	case "on", "auto":
		return ScopeOn, true
	default:
		return "", false
	}
}

// Label returns the human-readable label for UI controls and CLI output.
func (m ScopeMode) Label() string {
	switch m {
	case ScopeOff:
		return "Off"
	case ScopeSuggest:
		return "Suggest"
	case ScopeOn:
		return "On"
	}
	return ""
}

func decodeStrictJSON(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON data")
		}
		return err
	}
	return nil
}

func (m ScopeMode) normalize() ScopeMode {
	switch m {
	case ScopeOff:
		return ScopeOff
	case ScopeSuggest:
		return ScopeSuggest
	case ScopeOn:
		return ScopeOn
	}
	return ScopeOff
}

// IsActive reports whether this scope participates in a Dreaming pass (Suggest or On).
func (m ScopeMode) IsActive() bool {
	return m == ScopeSuggest || m == ScopeOn
}

func (m ScopeMode) rank() uint8 {
	switch m {
	case ScopeOff:
		return 0
	case ScopeSuggest:
		return 1
	case ScopeOn:
		return 2
	}
	return 0
}

// Stricter returns the stricter (less permissive) of m and other (Off < Suggest < On).
// Unknown or empty ScopeMode values normalize to ScopeOff (fail-closed).
func (m ScopeMode) Stricter(other ScopeMode) ScopeMode {
	a := m.normalize()
	b := other.normalize()
	if a.rank() <= b.rank() {
		return a
	}
	return b
}

// UnmarshalJSON parses a canonical ScopeMode or its serde aliases ("propose", "auto").
func (m *ScopeMode) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch raw {
	case "off":
		*m = ScopeOff
	case "suggest", "propose":
		*m = ScopeSuggest
	case "on", "auto":
		*m = ScopeOn
	default:
		return fmt.Errorf("unknown dream scope mode %q", raw)
	}
	return nil
}

// Scope identifies one of the three areas a Dreaming pass may maintain.
type Scope uint8

const (
	// ScopeMemory maintains store memory notes (memory/).
	ScopeMemory Scope = iota + 1
	// ScopeInstructions maintains global and project instruction files.
	ScopeInstructions
	// ScopeSkills maintains private and project skills.
	ScopeSkills
)

// AllScopes returns all Dreaming areas in display order.
func AllScopes() [3]Scope {
	return [3]Scope{ScopeMemory, ScopeInstructions, ScopeSkills}
}

// ID returns the stable identifier ("memory", "instructions", "skills").
func (s Scope) ID() string {
	switch s {
	case ScopeMemory:
		return "memory"
	case ScopeInstructions:
		return "instructions"
	case ScopeSkills:
		return "skills"
	}
	return ""
}

// Label returns the human-readable label.
func (s Scope) Label() string {
	switch s {
	case ScopeMemory:
		return "Memory"
	case ScopeInstructions:
		return "Instructions"
	case ScopeSkills:
		return "Skills"
	}
	return ""
}

// Scopes holds per-area autonomy levels stored under [scopes] in mixtape/dream.toml.
type Scopes struct {
	Memory       ScopeMode `json:"memory"`
	Instructions ScopeMode `json:"instructions"`
	Skills       ScopeMode `json:"skills"`
}

// DefaultScopes returns the safe defaults: Memory=On, Instructions=Suggest, Skills=Suggest.
func DefaultScopes() Scopes {
	return Scopes{
		Memory:       ScopeOn,
		Instructions: ScopeSuggest,
		Skills:       ScopeSuggest,
	}
}

// UnmarshalJSON enforces strict unknown-field rejection, EOF verification, and per-field defaults.
func (s *Scopes) UnmarshalJSON(data []byte) error {
	out := DefaultScopes()
	type alias Scopes
	if err := decodeStrictJSON(data, (*alias)(&out)); err != nil {
		return err
	}
	*s = out
	return nil
}

// AnyActive reports whether at least one area is active (Suggest or On).
func (s Scopes) AnyActive() bool {
	return s.Memory.IsActive() || s.Instructions.IsActive() || s.Skills.IsActive()
}

// Mode returns the configured mode for scope, normalizing unknown/empty modes to ScopeOff.
func (s Scopes) Mode(scope Scope) ScopeMode {
	switch scope {
	case ScopeMemory:
		return s.Memory.normalize()
	case ScopeInstructions:
		return s.Instructions.normalize()
	case ScopeSkills:
		return s.Skills.normalize()
	}
	return ScopeOff
}

// IsActive reports whether scope is active (Suggest or On).
func (s Scopes) IsActive(scope Scope) bool {
	return s.Mode(scope).IsActive()
}

// IntersectStricter intersects s and other per surface, taking the stricter mode on each
// (Off < Suggest < On). Guarantees immediate Hub downgrades take effect while never
// allowing an unsigned Hub status response to escalate past signed local policy.
func (s Scopes) IntersectStricter(other Scopes) Scopes {
	return Scopes{
		Memory:       s.Memory.Stricter(other.Memory),
		Instructions: s.Instructions.Stricter(other.Instructions),
		Skills:       s.Skills.Stricter(other.Skills),
	}
}

// Cadence controls how often scheduled background dreaming should run.
type Cadence string

const (
	// CadenceBoth runs weekly or every N sessions, whichever comes first.
	CadenceBoth Cadence = "both"
	// CadenceDaily runs once a day (every 24 hours).
	CadenceDaily Cadence = "daily"
	// CadenceWeekly runs once a week (every 7 days).
	CadenceWeekly Cadence = "weekly"
	// CadenceSessions runs every N sessions.
	CadenceSessions Cadence = "sessions"
	// CadenceManual disables automatic scheduling (manual runs only).
	CadenceManual Cadence = "manual"
)

// AllCadences returns all cadence choices in display order.
func AllCadences() [5]Cadence {
	return [5]Cadence{CadenceBoth, CadenceDaily, CadenceWeekly, CadenceSessions, CadenceManual}
}

// ID returns the stable wire identifier.
func (c Cadence) ID() string {
	switch c {
	case CadenceBoth:
		return "both"
	case CadenceDaily:
		return "daily"
	case CadenceWeekly:
		return "weekly"
	case CadenceSessions:
		return "sessions"
	case CadenceManual:
		return "manual"
	}
	return ""
}

// String implements fmt.Stringer.
func (c Cadence) String() string { return c.ID() }

// ParseCadence parses a cadence identifier.
func ParseCadence(s string) (Cadence, bool) {
	switch strings.TrimSpace(s) {
	case "both":
		return CadenceBoth, true
	case "daily":
		return CadenceDaily, true
	case "weekly":
		return CadenceWeekly, true
	case "sessions":
		return CadenceSessions, true
	case "manual":
		return CadenceManual, true
	default:
		return "", false
	}
}

// UsesSessions reports whether c evaluates session_threshold.
func (c Cadence) UsesSessions() bool {
	return c == CadenceBoth || c == CadenceSessions
}

// ChoiceLabel returns the concise select-option label omitting any concrete session number.
func (c Cadence) ChoiceLabel() string {
	switch c {
	case CadenceBoth:
		return "Weekly or by session count"
	case CadenceDaily:
		return "Daily"
	case CadenceWeekly:
		return "Weekly"
	case CadenceSessions:
		return "By session count"
	case CadenceManual:
		return "Manual only"
	}
	return ""
}

// Label returns a standalone plain-English summary including sessionThreshold.
func (c Cadence) Label(sessionThreshold uint32) string {
	switch c {
	case CadenceBoth:
		if sessionThreshold == 1 {
			return "Weekly or every session"
		}
		return fmt.Sprintf("Weekly or every %d sessions", sessionThreshold)
	case CadenceDaily:
		return "Daily"
	case CadenceWeekly:
		return "Weekly"
	case CadenceSessions:
		if sessionThreshold == 1 {
			return "Every session"
		}
		return fmt.Sprintf("Every %d sessions", sessionThreshold)
	case CadenceManual:
		return "Manual only"
	}
	return ""
}

// UnmarshalJSON rejects unknown cadence wire strings.
func (c *Cadence) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch Cadence(raw) {
	case CadenceBoth, CadenceDaily, CadenceWeekly, CadenceSessions, CadenceManual:
		*c = Cadence(raw)
		return nil
	default:
		return fmt.Errorf("unknown dream cadence %q", raw)
	}
}

// Agent is an allowlisted headless CLI harness that may run a dreaming pass.
// Never carries arbitrary shell commands.
type Agent string

const (
	// AgentClaudeCode runs via Claude Code CLI.
	AgentClaudeCode Agent = "claude-code"
	// AgentCodex runs via Codex CLI.
	AgentCodex Agent = "codex"
	// AgentOpenCode runs via OpenCode CLI (wire string "opencode").
	AgentOpenCode Agent = "opencode"
	// AgentAntigravity runs via Antigravity CLI.
	AgentAntigravity Agent = "antigravity"
	// AgentGemini runs via Gemini CLI.
	AgentGemini Agent = "gemini"
	// AgentPi runs via Pi CLI.
	AgentPi Agent = "pi"
)

// AllAgents returns all supported headless dreaming agents in display order.
func AllAgents() [6]Agent {
	return [6]Agent{
		AgentClaudeCode,
		AgentCodex,
		AgentOpenCode,
		AgentAntigravity,
		AgentGemini,
		AgentPi,
	}
}

// ID returns the stable wire identifier.
func (a Agent) ID() string {
	switch a {
	case AgentClaudeCode:
		return "claude-code"
	case AgentCodex:
		return "codex"
	case AgentOpenCode:
		return "opencode"
	case AgentAntigravity:
		return "antigravity"
	case AgentGemini:
		return "gemini"
	case AgentPi:
		return "pi"
	}
	return ""
}

// String implements fmt.Stringer.
func (a Agent) String() string { return a.ID() }

// ParseAgent parses an allowlisted dreaming agent identifier.
func ParseAgent(s string) (Agent, bool) {
	switch strings.TrimSpace(s) {
	case "claude-code":
		return AgentClaudeCode, true
	case "codex":
		return AgentCodex, true
	case "opencode":
		return AgentOpenCode, true
	case "antigravity":
		return AgentAntigravity, true
	case "gemini":
		return AgentGemini, true
	case "pi":
		return AgentPi, true
	default:
		return "", false
	}
}

// DisplayName returns the human-readable agent name for UI labels.
func (a Agent) DisplayName() string {
	switch a {
	case AgentClaudeCode:
		return "Claude Code"
	case AgentCodex:
		return "Codex"
	case AgentOpenCode:
		return "OpenCode"
	case AgentAntigravity:
		return "Antigravity"
	case AgentGemini:
		return "Gemini CLI"
	case AgentPi:
		return "Pi"
	}
	return ""
}

// HarnessKind returns the corresponding kernel.HarnessKind used in machine reports.
func (a Agent) HarnessKind() kernel.HarnessKind {
	switch a {
	case AgentClaudeCode:
		return kernel.HarnessClaudeCode
	case AgentCodex:
		return kernel.HarnessCodex
	case AgentOpenCode:
		return kernel.HarnessOpenCode
	case AgentAntigravity:
		return kernel.HarnessAntigravity
	case AgentGemini:
		return kernel.HarnessGemini
	case AgentPi:
		return kernel.HarnessPi
	}
	return ""
}

// UnmarshalJSON rejects unknown agent names.
func (a *Agent) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch Agent(raw) {
	case AgentClaudeCode, AgentCodex, AgentOpenCode, AgentAntigravity, AgentGemini, AgentPi:
		*a = Agent(raw)
		return nil
	default:
		return fmt.Errorf("unknown dream agent %q", raw)
	}
}

// Mode is the depth of a dreaming pass.
type Mode string

const (
	// ModeLight runs an incremental consolidation pass.
	ModeLight Mode = "light"
	// ModeDeep runs a thorough periodic audit pass.
	ModeDeep Mode = "deep"
)

// ID returns the wire identifier ("light" or "deep").
func (m Mode) ID() string {
	switch m {
	case ModeLight:
		return "light"
	case ModeDeep:
		return "deep"
	}
	return ""
}

// String implements fmt.Stringer.
func (m Mode) String() string { return m.ID() }

// DisplayName returns the display label ("Light" or "Deep").
func (m Mode) DisplayName() string {
	switch m {
	case ModeLight:
		return "Light"
	case ModeDeep:
		return "Deep"
	}
	return ""
}

// UnmarshalJSON rejects unknown dream modes.
func (m *Mode) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch Mode(raw) {
	case ModeLight, ModeDeep:
		*m = Mode(raw)
		return nil
	default:
		return fmt.Errorf("unknown dream mode %q", raw)
	}
}

// Config is the stored policy in mixtape/dream.toml.
type Config struct {
	Enabled          bool    `json:"enabled"`
	Cadence          Cadence `json:"cadence"`
	SessionThreshold uint32  `json:"session_threshold"`
	DeepIntervalDays uint32  `json:"deep_interval_days"`
	Machine          *string `json:"machine,omitempty"`
	Agent            *Agent  `json:"agent,omitempty"`
	Scopes           Scopes  `json:"scopes"`
}

// DefaultConfig returns the safe default dreaming configuration.
func DefaultConfig() Config {
	return Config{
		Enabled:          false,
		Cadence:          CadenceBoth,
		SessionThreshold: DefaultSessionThreshold,
		DeepIntervalDays: DefaultDeepIntervalDays,
		Scopes:           DefaultScopes(),
	}
}

// UnmarshalJSON rejects unknown fields (such as arbitrary shell commands),
// verifies EOF, and applies defaults.
func (c *Config) UnmarshalJSON(data []byte) error {
	out := DefaultConfig()
	type alias Config
	if err := decodeStrictJSON(data, (*alias)(&out)); err != nil {
		return err
	}
	*c = out
	return nil
}

func validateMachineName(machine string) error {
	if machine == "" || machine != strings.TrimSpace(machine) {
		return errors.New("machine name can't be empty or have leading/trailing spaces")
	}
	if utf8.RuneCountInString(machine) > MaxMachineLen {
		return fmt.Errorf("machine name must be at most %d characters", MaxMachineLen)
	}
	for _, r := range machine {
		if unicode.IsControl(r) {
			return errors.New("machine name can't contain control characters")
		}
	}
	return nil
}

// Validate checks all bounds and field invariants on c.
func (c Config) Validate() error {
	if c.SessionThreshold < MinSessionThreshold || c.SessionThreshold > MaxSessionThreshold {
		return fmt.Errorf("session threshold must be between %d and %d", MinSessionThreshold, MaxSessionThreshold)
	}
	if c.DeepIntervalDays < MinDeepIntervalDays || c.DeepIntervalDays > MaxDeepIntervalDays {
		return fmt.Errorf("deep audit interval must be between %d and %d days", MinDeepIntervalDays, MaxDeepIntervalDays)
	}
	if c.Machine != nil {
		if err := validateMachineName(*c.Machine); err != nil {
			return err
		}
	}
	return nil
}

// AnyActive reports whether dreaming is enabled and at least one scope is active.
func (c Config) AnyActive() bool {
	return c.Enabled && c.Scopes.AnyActive()
}

// EffectiveMode returns the effective mode for scope, or ScopeOff whenever dreaming is disabled.
func (c Config) EffectiveMode(scope Scope) ScopeMode {
	if !c.Enabled {
		return ScopeOff
	}
	return c.Scopes.Mode(scope)
}

func saturatingSubU64(a, b uint64) uint64 {
	if a <= b {
		return 0
	}
	return a - b
}

// IsDue reports whether a scheduled background dreaming pass is currently due.
func (c Config) IsDue(now uint64, lastDreamAt *uint64, sessionsSinceLast uint32) bool {
	if !c.AnyActive() {
		return false
	}
	sessionsDue := c.SessionThreshold > 0 && sessionsSinceLast >= c.SessionThreshold
	switch c.Cadence {
	case CadenceManual:
		return false
	case CadenceDaily:
		return lastDreamAt == nil || saturatingSubU64(now, *lastDreamAt) >= daySecs
	case CadenceWeekly:
		return lastDreamAt == nil || saturatingSubU64(now, *lastDreamAt) >= weekSecs
	case CadenceSessions:
		return sessionsDue
	case CadenceBoth:
		timeDue := lastDreamAt == nil || saturatingSubU64(now, *lastDreamAt) >= weekSecs
		return timeDue || sessionsDue
	}
	return false
}

// RecommendedMode returns ModeDeep if no Deep pass has succeeded yet or at least
// deep_interval_days have elapsed since lastDeepAt; otherwise ModeLight.
func (c Config) RecommendedMode(now uint64, lastDeepAt *uint64) Mode {
	days := c.DeepIntervalDays
	if days < MinDeepIntervalDays {
		days = MinDeepIntervalDays
	}
	interval := uint64(days) * daySecs
	if lastDeepAt == nil || saturatingSubU64(now, *lastDeepAt) >= interval {
		return ModeDeep
	}
	return ModeLight
}

// RunReport is the wire report sent by a paired client to POST /api/dream/report.
type RunReport struct {
	At              uint64  `json:"at"`
	Machine         string  `json:"machine"`
	Agent           Agent   `json:"agent"`
	Mode            Mode    `json:"mode"`
	OK              bool    `json:"ok"`
	Summary         string  `json:"summary"`
	SessionsScanned uint32  `json:"sessions_scanned"`
	NotesBefore     *uint32 `json:"notes_before,omitempty"`
	NotesAfter      *uint32 `json:"notes_after,omitempty"`
}

// UnmarshalJSON enforces strict unknown-field rejection, required agent/mode fields,
// and EOF verification on RunReport.
func (r *RunReport) UnmarshalJSON(data []byte) error {
	var wire struct {
		At              uint64  `json:"at"`
		Machine         string  `json:"machine"`
		Agent           *Agent  `json:"agent"`
		Mode            *Mode   `json:"mode"`
		OK              bool    `json:"ok"`
		Summary         string  `json:"summary"`
		SessionsScanned uint32  `json:"sessions_scanned"`
		NotesBefore     *uint32 `json:"notes_before,omitempty"`
		NotesAfter      *uint32 `json:"notes_after,omitempty"`
	}
	if err := decodeStrictJSON(data, &wire); err != nil {
		return err
	}
	if wire.Agent == nil || *wire.Agent == "" {
		return errors.New("missing required dream run report field \"agent\"")
	}
	if wire.Mode == nil || *wire.Mode == "" {
		return errors.New("missing required dream run report field \"mode\"")
	}
	*r = RunReport{
		At:              wire.At,
		Machine:         wire.Machine,
		Agent:           *wire.Agent,
		Mode:            *wire.Mode,
		OK:              wire.OK,
		Summary:         wire.Summary,
		SessionsScanned: wire.SessionsScanned,
		NotesBefore:     wire.NotesBefore,
		NotesAfter:      wire.NotesAfter,
	}
	return nil
}

// Validate checks report bounds and required fields before persisting.
func (r RunReport) Validate() error {
	if err := validateMachineName(r.Machine); err != nil {
		return err
	}
	if r.Agent.ID() == "" {
		return fmt.Errorf("unknown dream agent %q", r.Agent)
	}
	if r.Mode.ID() == "" {
		return fmt.Errorf("unknown dream mode %q", r.Mode)
	}
	if len(r.Summary) > MaxSummaryBytes {
		return fmt.Errorf("summary must be at most %d bytes", MaxSummaryBytes)
	}
	return nil
}

// Status is the fleet-wide dreaming status returned by GET /api/dream/status.
type Status struct {
	Enabled          bool       `json:"enabled"`
	Cadence          Cadence    `json:"cadence"`
	SessionThreshold uint32     `json:"session_threshold"`
	DeepIntervalDays uint32     `json:"deep_interval_days"`
	Machine          *string    `json:"machine"`
	Agent            *Agent     `json:"agent"`
	Scopes           Scopes     `json:"scopes"`
	LastRun          *RunReport `json:"last_run"`
	LastDeepAt       *uint64    `json:"last_deep_at"`
}

// UnmarshalJSON defaults omitted scopes to DefaultScopes for backward compatibility.
func (s *Status) UnmarshalJSON(data []byte) error {
	out := Status{Scopes: DefaultScopes()}
	type alias Status
	if err := json.Unmarshal(data, (*alias)(&out)); err != nil {
		return err
	}
	*s = out
	return nil
}

// SkillAutoApplyFile is one candidate file checked against the Decision 0109
// automated Skills = On safety boundary.
type SkillAutoApplyFile struct {
	Path           string
	Text           string
	Executable     bool
	StartsByItself bool
}

// SkillAutoApplyBlock explains why an automated Skills = On write cannot auto-apply directly.
//
//sumtype:decl
type SkillAutoApplyBlock interface {
	isSkillAutoApplyBlock()
	// IsHardRefusal reports whether this violation must be hard-refused rather than staged.
	IsHardRefusal() bool
	// Summary returns a plain-English explanation naming only path/line/rule (never secrets).
	Summary() string
}

// BlockSecret means a file holds a secret-shaped line (hard refused).
type BlockSecret struct {
	Path string
	Line int
}

func (BlockSecret) isSkillAutoApplyBlock() {}

// IsHardRefusal returns true for secrets.
func (BlockSecret) IsHardRefusal() bool { return true }

// Summary formats the refusal reason.
func (b BlockSecret) Summary() string {
	return fmt.Sprintf("%s line %d looks like a secret; secrets never go in git.", b.Path, b.Line)
}

// BlockStartsByItself means a file starts automatically when loaded by an agent (hard refused).
type BlockStartsByItself struct {
	Path string
}

func (BlockStartsByItself) isSkillAutoApplyBlock() {}

// IsHardRefusal returns true for auto-start files.
func (BlockStartsByItself) IsHardRefusal() bool { return true }

// Summary formats the refusal reason.
func (b BlockStartsByItself) Summary() string {
	return fmt.Sprintf("%s starts by itself when an agent loads a skill and cannot be written by an agent.", b.Path)
}

// BlockExecutable means a file carries an execute bit (falls back to owner review).
type BlockExecutable struct {
	Path string
}

func (BlockExecutable) isSkillAutoApplyBlock() {}

// IsHardRefusal returns false (may be staged for owner review).
func (BlockExecutable) IsHardRefusal() bool { return false }

// Summary formats the block reason.
func (b BlockExecutable) Summary() string {
	return fmt.Sprintf("%s is executable; automated skill updates apply clean Markdown only.", b.Path)
}

// BlockNonMarkdown means a file is a script or non-Markdown file (falls back to owner review).
type BlockNonMarkdown struct {
	Path string
}

func (BlockNonMarkdown) isSkillAutoApplyBlock() {}

// IsHardRefusal returns false (may be staged for owner review).
func (BlockNonMarkdown) IsHardRefusal() bool { return false }

// Summary formats the block reason.
func (b BlockNonMarkdown) Summary() string {
	return fmt.Sprintf("%s is not a Markdown (.md) file; automated skill updates apply clean Markdown only.", b.Path)
}

// BlockScannerFlag means the content scanner flagged risky text (falls back to owner review).
type BlockScannerFlag struct {
	Path   string
	Line   int
	Label  string
	Reason string
}

func (BlockScannerFlag) isSkillAutoApplyBlock() {}

// IsHardRefusal returns false (may be staged for owner review).
func (BlockScannerFlag) IsHardRefusal() bool { return false }

// Summary formats the scanner flag summary.
func (b BlockScannerFlag) Summary() string {
	return fmt.Sprintf("%s line %d: %s (%s)", b.Path, b.Line, b.Label, strings.TrimRight(b.Reason, "."))
}

func isPlainMarkdownPath(path string) bool {
	if err := catalog.CheckProposalPath(path); err != nil {
		return false
	}
	fileName := path
	if idx := strings.LastIndexByte(path, '/'); idx >= 0 {
		fileName = path[idx+1:]
	}
	dot := strings.LastIndexByte(fileName, '.')
	return dot > 0 && fileName[dot+1:] == "md"
}

// CheckSkillAutoApply checks whether files satisfy Decision 0109's clean-Markdown-only
// boundary for automated Skills = On writes:
//   - Every file is a plain .md file (!IsScriptPath, !Executable, !StartsByItself).
//   - Zero secret-shaped lines (secret.FirstLine).
//   - Zero content-scanner flags (scan.Scan).
//
// Returns nil when all files pass; otherwise returns every violation found across files.
func CheckSkillAutoApply(files []SkillAutoApplyFile) []SkillAutoApplyBlock {
	var blocks []SkillAutoApplyBlock
	for _, f := range files {
		if line, found := secret.FirstLine(f.Text); found {
			blocks = append(blocks, BlockSecret{Path: f.Path, Line: line})
		}
		if f.StartsByItself {
			blocks = append(blocks, BlockStartsByItself{Path: f.Path})
		}
		if f.Executable {
			blocks = append(blocks, BlockExecutable{Path: f.Path})
		}
		if catalog.IsScriptPath(f.Path) || !isPlainMarkdownPath(f.Path) {
			blocks = append(blocks, BlockNonMarkdown{Path: f.Path})
		}
		for _, flag := range scan.Scan(f.Text, scan.FormatOf(f.Path)) {
			blocks = append(blocks, BlockScannerFlag{
				Path:   f.Path,
				Line:   flag.Line,
				Label:  flag.Label,
				Reason: flag.Reason,
			})
		}
	}
	return blocks
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func stripANSIAndControls(line string) string {
	var out strings.Builder
	out.Grow(len(line))
	i := 0
	for i < len(line) {
		if line[i] == 0x1b {
			if i+1 >= len(line) {
				break
			}
			switch line[i+1] {
			case '[':
				// CSI: ESC [ <param 0x30..=0x3F>* <inter 0x20..=0x2F>* <final 0x40..=0x7E>
				i += 2
				for i < len(line) && line[i] >= 0x20 && line[i] <= 0x3F {
					i++
				}
				if i < len(line) && line[i] >= 0x40 && line[i] <= 0x7E {
					i++
				}
			case ']':
				// OSC: ESC ] ... (BEL | ESC \)
				i += 2
				for i < len(line) {
					if line[i] == 0x07 {
						i++
						break
					}
					if line[i] == 0x1b && i+1 < len(line) && line[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				// Consume a second byte only when ASCII so i always lands on a UTF-8 boundary.
				if line[i+1] < 0x80 {
					i += 2
				} else {
					i++
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(line[i:])
		if !unicode.IsControl(r) || r == '\t' {
			out.WriteRune(r)
		}
		i += size
	}
	return out.String()
}

func isPrivateKeyBegin(line string) bool {
	const prefix = "-----BEGIN "
	rest := line
	for {
		idx := strings.Index(rest, prefix)
		if idx < 0 {
			return false
		}
		afterPrefix := rest[idx+len(prefix):]
		kindLen := 0
		for kindLen < len(afterPrefix) {
			b := afterPrefix[kindLen]
			if (b >= 'A' && b <= 'Z') || b == ' ' {
				kindLen++
			} else {
				break
			}
		}
		kind := afterPrefix[:kindLen]
		after := afterPrefix[kindLen:]
		if (strings.HasSuffix(kind, "PRIVATE KEY") || strings.HasSuffix(kind, "PRIVATE KEY BLOCK")) &&
			strings.HasPrefix(after, "-----") {
			return true
		}
		rest = afterPrefix
	}
}

func isArmorEnd(line string) bool {
	const prefix = "-----END "
	rest := line
	for {
		idx := strings.Index(rest, prefix)
		if idx < 0 {
			return false
		}
		afterPrefix := rest[idx+len(prefix):]
		kindLen := 0
		for kindLen < len(afterPrefix) {
			b := afterPrefix[kindLen]
			if (b >= 'A' && b <= 'Z') || b == ' ' {
				kindLen++
			} else {
				break
			}
		}
		if kindLen > 0 && strings.HasPrefix(afterPrefix[kindLen:], "-----") {
			return true
		}
		rest = afterPrefix
	}
}

func isBase64BodyLine(line string) bool {
	t := strings.TrimSpace(line)
	if len(t) < 16 {
		return false
	}
	for i := 0; i < len(t); i++ {
		b := t[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '+' || b == '/' || b == '='
		if !ok {
			return false
		}
	}
	return true
}

type keyBlockState uint8

const (
	keyBlockNone keyBlockState = iota
	keyBlockUntilEnd
	keyBlockTruncated
)

func splitRustLines(s string) []string {
	if s == "" {
		return nil
	}
	raw := strings.Split(s, "\n")
	if len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	for i, line := range raw {
		raw[i] = strings.TrimSuffix(line, "\r")
	}
	return raw
}

// SanitizeSummary sanitizes a dream run summary before sending or persisting:
//   - Strips ANSI CSI/OSC escape sequences and control characters (preserving tabs/newlines).
//   - Redacts entire multi-line PEM, OpenSSH, encrypted PEM, and PGP private key blocks.
//   - Masks inline secret-shaped tokens via secret.MaskSecrets and checks residuals with
//     2-line lookahead via secret.FirstLine.
//   - Truncates to at most maxBytes on a valid UTF-8 boundary.
func SanitizeSummary(raw string, maxBytes int) string {
	rawLines := splitRustLines(raw)
	cleaned := make([]string, len(rawLines))
	for i, l := range rawLines {
		cleaned[i] = stripANSIAndControls(l)
	}

	lines := make([]string, 0, len(cleaned))
	state := keyBlockNone

	for i := 0; i < len(cleaned); i++ {
		clean := cleaned[i]
		switch state {
		case keyBlockUntilEnd:
			if isArmorEnd(clean) {
				state = keyBlockNone
			}
			continue
		case keyBlockTruncated:
			if strings.TrimSpace(clean) == "" {
				bodyFollows := i+1 < len(cleaned) && isBase64BodyLine(cleaned[i+1])
				if !bodyFollows {
					state = keyBlockNone
					lines = append(lines, "")
				}
			} else if isArmorEnd(clean) {
				state = keyBlockNone
			}
			continue
		case keyBlockNone:
		}

		if isPrivateKeyBegin(clean) {
			lines = append(lines, "[redacted secret]")
			if !isArmorEnd(clean) {
				hasEnd := false
				for _, later := range cleaned[i+1:] {
					if isArmorEnd(later) {
						hasEnd = true
						break
					}
				}
				if hasEnd {
					state = keyBlockUntilEnd
				} else {
					state = keyBlockTruncated
				}
			}
			continue
		}

		masked := secret.MaskSecrets(clean)
		residual := strings.ReplaceAll(masked, secret.Hidden, "")
		flagged := false
		if i+1 < len(cleaned) {
			line, found := secret.FirstLine(residual + "\n" + cleaned[i+1])
			flagged = found && line == 1
		} else {
			_, flagged = secret.FirstLine(residual)
		}
		if flagged {
			lines = append(lines, "[redacted secret]")
		} else {
			lines = append(lines, masked)
		}
	}

	joined := strings.Join(lines, "\n")
	return truncateUTF8(strings.TrimSpace(joined), maxBytes)
}
