package kernel

import (
	"encoding/json"
	"fmt"
)

// HarnessKind identifies an agent harness or host whose config Mixtape writes.
// Mixtape never patches a harness; it only writes each harness's own config files.
type HarnessKind string

const (
	// HarnessClaudeCode is Claude Code.
	HarnessClaudeCode HarnessKind = "claude-code"
	// HarnessCodex is Codex.
	HarnessCodex HarnessKind = "codex"
	// HarnessOpenCode is OpenCode.
	HarnessOpenCode HarnessKind = "open-code"
	// HarnessPi is Pi.
	HarnessPi HarnessKind = "pi"
	// HarnessAntigravity is Antigravity.
	HarnessAntigravity HarnessKind = "antigravity"
	// HarnessAmp is Amp.
	HarnessAmp HarnessKind = "amp"
	// HarnessMuse is Muse.
	HarnessMuse HarnessKind = "muse"
	// HarnessGrok is Grok Build.
	HarnessGrok HarnessKind = "grok"
	// HarnessCursor is Cursor.
	HarnessCursor HarnessKind = "cursor"
	// HarnessCopilot is Copilot CLI.
	HarnessCopilot HarnessKind = "copilot"
	// HarnessKiro is Kiro.
	HarnessKiro HarnessKind = "kiro"
	// HarnessT3 is T3 Code.
	HarnessT3 HarnessKind = "t3"
	// HarnessHerdr is Herdr.
	HarnessHerdr HarnessKind = "herdr"
	// HarnessClaudeDesktop is Claude Desktop.
	HarnessClaudeDesktop HarnessKind = "claude-desktop"
)

// AllHarnesses returns every supported harness in canonical UI/config order.
func AllHarnesses() [14]HarnessKind {
	return [14]HarnessKind{
		HarnessClaudeCode,
		HarnessCodex,
		HarnessOpenCode,
		HarnessPi,
		HarnessAntigravity,
		HarnessAmp,
		HarnessMuse,
		HarnessGrok,
		HarnessCursor,
		HarnessCopilot,
		HarnessKiro,
		HarnessT3,
		HarnessHerdr,
		HarnessClaudeDesktop,
	}
}

// IsRetiredHarness reports whether s names a retired harness ID whose legacy
// entries in persisted state, client reports, or TOML configs should be
// silently ignored during decoding rather than failing load.
func IsRetiredHarness(s string) bool {
	return s == "gemini" || s == "gemini-cli"
}

// UnknownHarnessError explains why a harness id was rejected.
type UnknownHarnessError struct {
	Value string
}

func (e UnknownHarnessError) Error() string {
	return fmt.Sprintf("unknown harness %q", e.Value)
}

// ParseHarnessKind parses a stable kebab-case harness id.
func ParseHarnessKind(s string) (HarnessKind, error) {
	for _, h := range AllHarnesses() {
		if h.ID() == s {
			return h, nil
		}
	}
	return "", UnknownHarnessError{Value: s}
}

// ID returns the stable kebab-case identifier used in files and URLs.
func (h HarnessKind) ID() string {
	switch h {
	case HarnessClaudeCode:
		return "claude-code"
	case HarnessClaudeDesktop:
		return "claude-desktop"
	case HarnessCodex:
		return "codex"
	case HarnessOpenCode:
		return "open-code"
	case HarnessPi:
		return "pi"
	case HarnessAntigravity:
		return "antigravity"
	case HarnessAmp:
		return "amp"
	case HarnessMuse:
		return "muse"
	case HarnessGrok:
		return "grok"
	case HarnessCursor:
		return "cursor"
	case HarnessCopilot:
		return "copilot"
	case HarnessKiro:
		return "kiro"
	case HarnessT3:
		return "t3"
	case HarnessHerdr:
		return "herdr"
	}
	return ""
}

// IsHost returns true for hosts and MCP-only desktop clients (T3 Code, Herdr,
// Claude Desktop) that load no local skill/instruction/hook folders of their own.
func (h HarnessKind) IsHost() bool {
	switch h {
	case HarnessT3, HarnessHerdr, HarnessClaudeDesktop:
		return true
	case HarnessClaudeCode, HarnessCodex, HarnessOpenCode, HarnessPi,
		HarnessAntigravity, HarnessAmp, HarnessMuse, HarnessGrok,
		HarnessCursor, HarnessCopilot, HarnessKiro:
		return false
	}
	return false
}

// AgentHarnesses returns every harness that is an agent (not a host).
func AgentHarnesses() []HarnessKind {
	all := AllHarnesses()
	out := make([]HarnessKind, 0, len(all))
	for _, h := range all {
		if !h.IsHost() {
			out = append(out, h)
		}
	}
	return out
}

// DisplayName returns the human-readable harness name shown in the UI.
func (h HarnessKind) DisplayName() string {
	switch h {
	case HarnessClaudeCode:
		return "Claude Code"
	case HarnessClaudeDesktop:
		return "Claude Desktop"
	case HarnessCodex:
		return "Codex"
	case HarnessOpenCode:
		return "OpenCode"
	case HarnessPi:
		return "Pi"
	case HarnessAntigravity:
		return "Antigravity"
	case HarnessAmp:
		return "Amp"
	case HarnessMuse:
		return "Muse"
	case HarnessGrok:
		return "Grok Build"
	case HarnessCursor:
		return "Cursor"
	case HarnessCopilot:
		return "Copilot CLI"
	case HarnessKiro:
		return "Kiro"
	case HarnessT3:
		return "T3 Code"
	case HarnessHerdr:
		return "Herdr"
	}
	return ""
}

// String implements fmt.Stringer using DisplayName (matching Rust Display).
func (h HarnessKind) String() string {
	return h.DisplayName()
}

// MarshalText implements encoding.TextMarshaler using the stable kebab-case ID.
func (h HarnessKind) MarshalText() ([]byte, error) {
	id := h.ID()
	if id == "" {
		return nil, UnknownHarnessError{Value: string(h)}
	}
	return []byte(id), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (h *HarnessKind) UnmarshalText(text []byte) error {
	parsed, err := ParseHarnessKind(string(text))
	if err != nil {
		return err
	}
	*h = parsed
	return nil
}

// MarshalJSON implements json.Marshaler using the stable kebab-case ID.
func (h HarnessKind) MarshalJSON() ([]byte, error) {
	id := h.ID()
	if id == "" {
		return nil, UnknownHarnessError{Value: string(h)}
	}
	return json.Marshal(id)
}

// UnmarshalJSON implements json.Unmarshaler.
func (h *HarnessKind) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseHarnessKind(raw)
	if err != nil {
		return err
	}
	*h = parsed
	return nil
}
