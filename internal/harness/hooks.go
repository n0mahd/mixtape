package harness

import (
	"math"
	"strings"
)

// HookMarker is the trailing shell comment Mixtape appends to managed hook commands.
const HookMarker = " # mixtape:"

// HookEventEnvVar is the environment variable passed to custom hooks to identify
// the canonical Mixtape event that triggered the script.
const HookEventEnvVar = "MIXTAPE_HOOK_EVENT"

// ManagedHook represents one Mixtape hook resolved for a machine.
type ManagedHook struct {
	Name         Slug
	Event        HookEvent
	Matcher      string
	HasMatcher   bool
	Script       string
	Timeout      uint32
	HasTimeout   bool
	Replaces     string
	HasReplaces  bool
	PassEventEnv bool
}

// NormalizeTimeoutSecs normalizes a hook timeout in seconds to the positive uint32 range
// stored in hook.toml (1..=math.MaxUint32). Zero and overflowing values normalize to absent.
func NormalizeTimeoutSecs(secs uint64) (uint32, bool) {
	if secs == 0 || secs > math.MaxUint32 {
		return 0, false
	}
	return uint32(secs), true
}

func hookScriptCommand(hook ManagedHook) string {
	quoted := shellQuoteHook(hook.Script)
	if hook.PassEventEnv {
		if evID := hook.Event.ID(); evID != "" {
			return HookEventEnvVar + "=" + evID + " " + quoted
		}
	}
	return quoted
}

// HookCommandFor formats the command line Mixtape writes for a hook:
// optional MIXTAPE_HOOK_EVENT=<event-id> prefix (for custom hooks),
// shell-quoted script path, followed by " # mixtape:<name>".
func HookCommandFor(hook ManagedHook) string {
	return hookScriptCommand(hook) + HookMarker + hook.Name.String()
}

// HookManagedName extracts the Mixtape hook slug from a managed command string.
func HookManagedName(command string) (string, bool) {
	idx := strings.LastIndex(command, HookMarker)
	if idx < 0 {
		return "", false
	}
	name := command[idx+len(HookMarker):]
	if _, err := NewSlug(name); err != nil {
		return "", false
	}
	return name, true
}

func shellQuoteHook(s string) string {
	if s != "" {
		plain := true
		for i := 0; i < len(s); i++ {
			b := s[i]
			ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
				strings.IndexByte("/._-+=:,@", b) >= 0
			if !ok {
				plain = false
				break
			}
		}
		if plain {
			return s
		}
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func hookHandlerWithTimeout(command string, timeout uint64, hasTimeout bool) *JSONValue {
	h := NewOrderedObject()
	h.Set("type", JSONStringVal("command"))
	h.Set("command", JSONStringVal(command))
	if hasTimeout {
		h.Set("timeout", JSONUintVal(timeout))
	}
	return JSONObjectVal(h)
}

func hookHandler(hook ManagedHook, command string) *JSONValue {
	return hookHandlerWithTimeout(command, uint64(hook.Timeout), hook.HasTimeout)
}

func hookMatcherGroup(matcher string, hasMatcher bool, handlerVal *JSONValue) *JSONValue {
	g := NewOrderedObject()
	if hasMatcher {
		g.Set("matcher", JSONStringVal(matcher))
	}
	g.Set("hooks", JSONArrayVal([]*JSONValue{handlerVal}))
	return JSONObjectVal(g)
}

func hookHandlerName(h *JSONValue) (string, bool) {
	obj, ok := h.AsObject()
	if !ok {
		return "", false
	}
	cmd, okCmd := obj.Get("command").AsString()
	if !okCmd {
		return "", false
	}
	return HookManagedName(cmd)
}
