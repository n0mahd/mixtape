package harness

import (
	"slices"
	"strings"
)

// AntigravityPrefix is the top-level key prefix for Mixtape hooks in Antigravity's hooks.json.
const AntigravityPrefix = "mixtape:"

// AntigravityEvent returns Antigravity's event name for a Mixtape HookEvent.
func AntigravityEvent(event HookEvent) (string, bool) {
	switch event {
	case HookSessionStart:
		return "SessionStart", true
	case HookUserPrompt:
		return "PreInvocation", true
	case HookPreToolUse:
		return "PreToolUse", true
	case HookPostToolUse:
		return "PostToolUse", true
	case HookStop:
		return "Stop", true
	}
	return "", false
}

// AntigravityEventFromName maps Antigravity PascalCase or snake_case event names to HookEvent.
func AntigravityEventFromName(event string) (HookEvent, bool) {
	switch event {
	case "SessionStart", "session_start":
		return HookSessionStart, true
	case "PreInvocation", "pre_invocation", "pre_user_prompt":
		return HookUserPrompt, true
	case "PreToolUse", "pre_run_command", "pre_write_code", "pre_read_code", "pre_mcp_tool_use":
		return HookPreToolUse, true
	case "PostToolUse", "post_run_command", "post_write_code", "post_read_code", "post_mcp_tool_use":
		return HookPostToolUse, true
	case "Stop", "stop", "post_cascade_response":
		return HookStop, true
	default:
		return 0, false
	}
}

func isAntigravityToolEvent(event HookEvent) bool {
	return event == HookPreToolUse || event == HookPostToolUse
}

func antigravityEventItem(hook ManagedHook) *JSONValue {
	h := hookHandler(hook, hookScriptCommand(hook))
	if isAntigravityToolEvent(hook.Event) {
		m := "*"
		if hook.HasMatcher {
			m = hook.Matcher
		}
		return hookMatcherGroup(m, true, h)
	}
	return h
}

func matcherOfJSON(v *JSONValue) (string, bool) {
	obj, ok := v.AsObject()
	if !ok {
		return "", false
	}
	m, okM := obj.Get("matcher").AsString()
	if !okM || m == "" {
		return "", false
	}
	return m, true
}

func antigravityHookReplaces(hook ManagedHook, eventKey, matcher string, hasMatcher bool, h *JSONValue) bool {
	if _, ok := AntigravityEvent(hook.Event); !ok {
		return false
	}
	if !hook.HasReplaces {
		return false
	}
	ev, okEv := AntigravityEventFromName(eventKey)
	if !okEv || ev != hook.Event {
		return false
	}
	hObj, okObj := h.AsObject()
	if !okObj {
		return false
	}
	if tv := hObj.Get("type"); tv != nil {
		s, okS := tv.AsString()
		if !okS || s != "command" {
			return false
		}
	}
	cmd := ""
	hasCmd := false
	for _, k := range []string{"command", "bash"} {
		if s, okS := hObj.Get(k).AsString(); okS {
			cmd = s
			hasCmd = true
			break
		}
	}
	if !hasCmd || cmd != hook.Replaces {
		return false
	}
	tVal := hObj.Get("timeout")
	if tVal == nil {
		tVal = hObj.Get("timeoutSec")
	}
	if tVal == nil {
		if hook.HasTimeout {
			return false
		}
	} else {
		secs, okU := tVal.AsUint64()
		if !okU {
			return false
		}
		norm, hasNorm := NormalizeTimeoutSecs(secs)
		if hasNorm != hook.HasTimeout || (hasNorm && norm != hook.Timeout) {
			return false
		}
	}
	hookHasMatcher := hook.HasMatcher && hook.Matcher != ""
	if hasMatcher != hookHasMatcher {
		return false
	}
	return !hasMatcher || matcher == hook.Matcher
}

func antigravityMatchingNames(active []ManagedHook, eventKey, matcher string, hasMatcher bool, h *JSONValue, names *[]string) {
	for _, hook := range active {
		if antigravityHookReplaces(hook, eventKey, matcher, hasMatcher, h) && !slices.Contains(*names, hook.Name.String()) {
			*names = append(*names, hook.Name.String())
		}
	}
}

func antigravityScanEventArray(active []ManagedHook, eventKey string, items []*JSONValue, names *[]string) {
	for _, item := range items {
		groupMatcher, hasGroupMatcher := matcherOfJSON(item)
		if itemObj, okObj := item.AsObject(); okObj {
			if handlers, okH := itemObj.Get("hooks").AsArray(); okH {
				for _, h := range handlers {
					m, hasM := groupMatcher, hasGroupMatcher
					if !hasM {
						m, hasM = matcherOfJSON(h)
					}
					antigravityMatchingNames(active, eventKey, m, hasM, h, names)
				}
				continue
			}
		}
		antigravityMatchingNames(active, eventKey, groupMatcher, hasGroupMatcher, item, names)
	}
}

// ReplacedAntigravityHandlers returns the names of hooks in desired whose hand-made
// original is present in current and will be removed by AntigravityHooks.
func ReplacedAntigravityHandlers(current []byte, desired []ManagedHook) []string {
	original, err := parseJSONObject(current)
	if err != nil {
		return nil
	}
	var active []ManagedHook
	for _, h := range desired {
		if _, ok := AntigravityEvent(h.Event); ok && h.HasReplaces {
			active = append(active, h)
		}
	}
	if len(active) == 0 {
		return nil
	}
	var names []string
	for _, tm := range original.Members {
		if strings.HasPrefix(tm.Key, AntigravityPrefix) {
			continue
		}
		if items, okArr := tm.Value.AsArray(); okArr {
			antigravityScanEventArray(active, tm.Key, items, &names)
		} else if specObj, okObj := tm.Value.AsObject(); okObj {
			for _, sm := range specObj.Members {
				if items, okSub := sm.Value.AsArray(); okSub {
					antigravityScanEventArray(active, sm.Key, items, &names)
				}
			}
		}
	}
	return names
}

func stripReplacedAntigravityArray(active []ManagedHook, eventKey string, items *[]*JSONValue) bool {
	removedAny := false
	kept := make([]*JSONValue, 0, len(*items))
	for _, item := range *items {
		groupMatcher, hasGroupMatcher := matcherOfJSON(item)
		if itemObj, okObj := item.AsObject(); okObj {
			if handlersVal := itemObj.Get("hooks"); handlersVal != nil && handlersVal.Kind == JSONArray {
				before := len(handlersVal.Array)
				filtered := make([]*JSONValue, 0, before)
				for _, h := range handlersVal.Array {
					m, hasM := groupMatcher, hasGroupMatcher
					if !hasM {
						m, hasM = matcherOfJSON(h)
					}
					replaced := false
					for _, w := range active {
						if antigravityHookReplaces(w, eventKey, m, hasM, h) {
							replaced = true
							break
						}
					}
					if !replaced {
						filtered = append(filtered, h)
					}
				}
				handlersVal.Array = filtered
				if len(filtered) < before {
					removedAny = true
					if len(filtered) == 0 {
						continue
					}
				}
				kept = append(kept, item)
				continue
			}
		}
		isReplaced := false
		for _, w := range active {
			if antigravityHookReplaces(w, eventKey, groupMatcher, hasGroupMatcher, item) {
				isReplaced = true
				break
			}
		}
		if isReplaced {
			removedAny = true
		} else {
			kept = append(kept, item)
		}
	}
	*items = kept
	return removedAny
}

// AntigravityHooks renders ~/.gemini/config/hooks.json with desired Mixtape hooks.
func AntigravityHooks(current []byte, desired []ManagedHook) (Change, error) {
	original, err := parseJSONObject(current)
	if err != nil {
		return Unchanged(), err
	}
	type wantedSpec struct {
		key  string
		spec *OrderedObject
	}
	var wanted []wantedSpec
	wantedByKey := make(map[string]*OrderedObject)
	var activeReplaces []ManagedHook
	for _, h := range desired {
		ev, ok := AntigravityEvent(h.Event)
		if !ok {
			continue
		}
		key := AntigravityPrefix + h.Name.String()
		specObj, exists := wantedByKey[key]
		if !exists {
			specObj = NewOrderedObject()
			wantedByKey[key] = specObj
			wanted = append(wanted, wantedSpec{key: key, spec: specObj})
		}
		if specObj.Get(ev) == nil {
			specObj.Set(ev, JSONArrayVal([]*JSONValue{antigravityEventItem(h)}))
		}
		if h.HasReplaces {
			activeReplaces = append(activeReplaces, h)
		}
	}

	obj := original.Clone()
	keptMembers := make([]JSONMember, 0, len(obj.Members))
	for _, m := range obj.Members {
		if strings.HasPrefix(m.Key, AntigravityPrefix) {
			if _, inWanted := wantedByKey[m.Key]; !inWanted {
				continue
			}
		}
		keptMembers = append(keptMembers, m)
	}
	obj.Members = keptMembers

	if len(activeReplaces) > 0 {
		var emptiedTop []string
		for idx := range obj.Members {
			tm := &obj.Members[idx]
			if strings.HasPrefix(tm.Key, AntigravityPrefix) {
				continue
			}
			if tm.Value.Kind == JSONArray {
				if stripReplacedAntigravityArray(activeReplaces, tm.Key, &tm.Value.Array) && len(tm.Value.Array) == 0 {
					emptiedTop = append(emptiedTop, tm.Key)
				}
			} else if specObj, okObj := tm.Value.AsObject(); okObj {
				var emptiedEvents []string
				for sIdx := range specObj.Members {
					sm := &specObj.Members[sIdx]
					if sm.Value.Kind == JSONArray {
						if stripReplacedAntigravityArray(activeReplaces, sm.Key, &sm.Value.Array) && len(sm.Value.Array) == 0 {
							emptiedEvents = append(emptiedEvents, sm.Key)
						}
					}
				}
				for _, ev := range emptiedEvents {
					specObj.Delete(ev)
				}
				if len(emptiedEvents) > 0 {
					hasAnyArray := false
					for _, sm := range specObj.Members {
						if sm.Value.Kind == JSONArray {
							hasAnyArray = true
							break
						}
					}
					if !hasAnyArray {
						emptiedTop = append(emptiedTop, tm.Key)
					}
				}
			}
		}
		for _, k := range emptiedTop {
			obj.Delete(k)
		}
	}

	for _, w := range wanted {
		obj.Set(w.key, JSONObjectVal(w.spec))
	}
	return finishJSON(original, obj), nil
}
