package catalog

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
)

// HookEvent identifies when a Mixtape hook runs (Decision 0011).
type HookEvent string

const (
	// HookSessionStart runs when an agent session starts.
	HookSessionStart HookEvent = "session-start"
	// HookUserPrompt runs on user prompt submission.
	HookUserPrompt HookEvent = "user-prompt"
	// HookPreToolUse runs before a tool executes.
	HookPreToolUse HookEvent = "pre-tool-use"
	// HookPostToolUse runs after a tool executes.
	HookPostToolUse HookEvent = "post-tool-use"
	// HookStop runs when an agent stops.
	HookStop HookEvent = "stop"
)

// AllHookEvents returns every hook event in editor display order.
func AllHookEvents() [5]HookEvent {
	return [5]HookEvent{
		HookSessionStart,
		HookUserPrompt,
		HookPreToolUse,
		HookPostToolUse,
		HookStop,
	}
}

// ID returns the kebab-case event id written in hook.toml.
func (e HookEvent) ID() string {
	switch e {
	case HookSessionStart:
		return "session-start"
	case HookUserPrompt:
		return "user-prompt"
	case HookPreToolUse:
		return "pre-tool-use"
	case HookPostToolUse:
		return "post-tool-use"
	case HookStop:
		return "stop"
	}
	return ""
}

// TakesMatcher reports whether a tool matcher applies to e.
func (e HookEvent) TakesMatcher() bool {
	switch e {
	case HookPreToolUse, HookPostToolUse:
		return true
	case HookSessionStart, HookUserPrompt, HookStop:
		return false
	}
	return false
}

// Label returns the plain-English event description.
func (e HookEvent) Label() string {
	switch e {
	case HookSessionStart:
		return "session start"
	case HookUserPrompt:
		return "user prompt"
	case HookPreToolUse:
		return "before a tool runs"
	case HookPostToolUse:
		return "after a tool runs"
	case HookStop:
		return "agent stops"
	}
	return ""
}

// ParseHookEvent parses a kebab-case hook event id.
func ParseHookEvent(id string) (HookEvent, error) {
	all := AllHookEvents()
	for _, e := range all {
		if e.ID() == id {
			return e, nil
		}
	}
	ids := make([]string, len(all))
	for i, e := range all {
		ids[i] = e.ID()
	}
	return "", fmt.Errorf("unknown hook event %q; use one of: %s", id, strings.Join(ids, ", "))
}

// UnmarshalJSON validates HookEvent on decode.
func (e *HookEvent) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseHookEvent(raw)
	if err != nil {
		return err
	}
	*e = parsed
	return nil
}

// HookManifest models hook.toml for one hook definition.
type HookManifest struct {
	Description string               `json:"description"`
	Event       HookEvent            `json:"event"`
	Matcher     *string              `json:"matcher,omitempty"`
	Run         string               `json:"run"`
	Timeout     *uint32              `json:"timeout,omitempty"`
	Harnesses   []kernel.HarnessKind `json:"harnesses,omitempty"`
	Replaces    *string              `json:"replaces,omitempty"`
	Machines    []string             `json:"machines,omitempty"`
	Enabled     bool                 `json:"enabled"`
}

// UnmarshalJSON decodes HookManifest while gracefully dropping retired harness IDs.
func (m *HookManifest) UnmarshalJSON(data []byte) error {
	type hookManifestAlias HookManifest
	var raw struct {
		*hookManifestAlias
		Harnesses []string `json:"harnesses,omitempty"`
	}
	var out HookManifest
	raw.hookManifestAlias = (*hookManifestAlias)(&out)
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.Harnesses) > 0 {
		hs, err := parseHarnessSliceSkippingRetired(raw.Harnesses)
		if err != nil {
			return err
		}
		if len(hs) == 0 {
			out.Enabled = false
		} else {
			out.Harnesses = hs
		}
	}
	*m = out
	return nil
}

// HookDef represents a hook folder together with its parsed manifest and scanned script metadata.
type HookDef struct {
	Name          kernel.Slug
	Scope         kernel.Scope
	Manifest      HookManifest
	Path          string
	ScriptPresent bool
	ScriptLine    *string
	ScriptPreview *string
	Flags         []scan.Flag
}

// Command parses the hook's one-line wrapper command, if present.
func (h HookDef) Command() (*CommandLine, bool) {
	if h.ScriptLine == nil {
		return nil, false
	}
	cmd := ReadHookCommand(*h.ScriptLine)
	return &cmd, true
}
