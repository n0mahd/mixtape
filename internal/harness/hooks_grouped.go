package harness

import "slices"

// ClaudeEvent returns Claude Code's event name for a Mixtape HookEvent.
func ClaudeEvent(event HookEvent) (string, bool) {
	switch event {
	case HookSessionStart:
		return "SessionStart", true
	case HookUserPrompt:
		return "UserPromptSubmit", true
	case HookPreToolUse:
		return "PreToolUse", true
	case HookPostToolUse:
		return "PostToolUse", true
	case HookStop:
		return "Stop", true
	}
	return "", false
}

// CodexEvent returns Codex's event name for a Mixtape HookEvent (same as Claude Code).
func CodexEvent(event HookEvent) (string, bool) {
	return ClaudeEvent(event)
}

// ClaudeHookSettings renders ~/.claude/settings.json with desired Mixtape hooks.
func ClaudeHookSettings(current []byte, desired []ManagedHook) (Change, error) {
	return renderGroupedHooks(current, desired, ClaudeEvent)
}

// CodexHooks renders ~/.codex/hooks.json with desired Mixtape hooks.
func CodexHooks(current []byte, desired []ManagedHook) (Change, error) {
	return renderGroupedHooks(current, desired, CodexEvent)
}

// ReplacedHandlers returns the names of hooks in desired whose hand-made original
// (Replaces) is present in current and will be removed by ClaudeHookSettings/CodexHooks.
func ReplacedHandlers(current []byte, desired []ManagedHook) []string {
	original, err := parseJSONObject(current)
	if err != nil {
		return nil
	}
	wanted := buildGroupedWanted(desired, ClaudeEvent)
	var names []string
	events, ok := original.Get("hooks").AsObject()
	if !ok {
		return nil
	}
	for _, em := range events.Members {
		groups, okG := em.Value.AsArray()
		if !okG {
			continue
		}
		for _, g := range groups {
			gObj, okObj := g.AsObject()
			if !okObj {
				continue
			}
			matcher, hasMatcher := gObj.Get("matcher").AsString()
			if matcher == "" {
				hasMatcher = false
			}
			handlers, okH := gObj.Get("hooks").AsArray()
			if !okH {
				continue
			}
			for _, h := range handlers {
				if _, managed := hookHandlerName(h); managed {
					continue
				}
				for i := range wanted {
					w := &wanted[i]
					if w.event == em.Key && w.replaces(matcher, hasMatcher, h) && !slices.Contains(names, w.name) {
						names = append(names, w.name)
					}
				}
			}
		}
	}
	return names
}

type groupedWanted struct {
	event string
	name  string
	group *JSONValue
	hook  ManagedHook
}

func (w *groupedWanted) replaces(matcher string, hasMatcher bool, handler *JSONValue) bool {
	if !w.hook.HasReplaces {
		return false
	}
	hObj, ok := handler.AsObject()
	if !ok {
		return false
	}
	if tv := hObj.Get("type"); tv != nil {
		s, okS := tv.AsString()
		if !okS || s != "command" {
			return false
		}
	}
	cmd, okCmd := hObj.Get("command").AsString()
	if !okCmd || cmd != w.hook.Replaces {
		return false
	}
	tVal := hObj.Get("timeout")
	if tVal == nil {
		if w.hook.HasTimeout {
			return false
		}
	} else {
		n, okU := tVal.AsUint64()
		if !okU || !w.hook.HasTimeout || n != uint64(w.hook.Timeout) {
			return false
		}
	}
	if hasMatcher != w.hook.HasMatcher {
		return false
	}
	return !hasMatcher || matcher == w.hook.Matcher
}

func buildGroupedWanted(desired []ManagedHook, eventName func(HookEvent) (string, bool)) []groupedWanted {
	out := make([]groupedWanted, 0, len(desired))
	for _, h := range desired {
		ev, ok := eventName(h.Event)
		if !ok {
			continue
		}
		g := hookMatcherGroup(h.Matcher, h.HasMatcher, hookHandler(h, HookCommandFor(h)))
		out = append(out, groupedWanted{
			event: ev,
			name:  h.Name.String(),
			group: g,
			hook:  h,
		})
	}
	return out
}

func soleManagedGroup(group *JSONValue) (string, bool) {
	obj, ok := group.AsObject()
	if !ok {
		return "", false
	}
	arr, okA := obj.Get("hooks").AsArray()
	if !okA || len(arr) != 1 {
		return "", false
	}
	return hookHandlerName(arr[0])
}

type eventNamePair struct {
	event string
	name  string
}

func renderGroupedHooks(
	current []byte,
	desired []ManagedHook,
	eventName func(HookEvent) (string, bool),
) (Change, error) {
	original, err := parseJSONObject(current)
	if err != nil {
		return Unchanged(), err
	}
	wanted := buildGroupedWanted(desired, eventName)

	obj := original.Clone()
	hadKey := obj.Has("hooks")
	hadEntries := false
	if existingHooks, okH := obj.Get("hooks").AsObject(); okH && !existingHooks.IsEmpty() {
		hadEntries = true
	}
	hooksObj, err := ensureJSONObject(obj, "hooks", "hooks")
	if err != nil {
		return Unchanged(), err
	}

	placed := make(map[eventNamePair]struct{})
	var emptied []string

	for idx := range hooksObj.Members {
		em := &hooksObj.Members[idx]
		groups, okG := em.Value.AsArray()
		if !okG {
			continue
		}
		hadGroups := len(groups) > 0
		kept := make([]*JSONValue, 0, len(groups))
		for _, g := range groups {
			if name, isSole := soleManagedGroup(g); isSole {
				var matched *groupedWanted
				for i := range wanted {
					w := &wanted[i]
					if w.event == em.Key && w.name == name {
						if _, done := placed[eventNamePair{w.event, w.name}]; !done {
							matched = w
							break
						}
					}
				}
				if matched != nil {
					placed[eventNamePair{matched.event, matched.name}] = struct{}{}
					kept = append(kept, matched.group.Clone())
					continue
				}
			}

			gObj, okObj := g.AsObject()
			matcher := ""
			hasMatcher := false
			if okObj {
				if m, okM := gObj.Get("matcher").AsString(); okM && m != "" {
					matcher = m
					hasMatcher = true
				}
			}
			if okObj {
				if handlersVal := gObj.Get("hooks"); handlersVal != nil && handlersVal.Kind == JSONArray {
					before := len(handlersVal.Array)
					filtered := make([]*JSONValue, 0, before)
					for _, h := range handlersVal.Array {
						if _, managed := hookHandlerName(h); managed {
							continue
						}
						isReplaced := false
						for i := range wanted {
							w := &wanted[i]
							if w.event == em.Key && w.replaces(matcher, hasMatcher, h) {
								isReplaced = true
								break
							}
						}
						if !isReplaced {
							filtered = append(filtered, h)
						}
					}
					handlersVal.Array = filtered
					if before > 0 && len(filtered) == 0 {
						continue
					}
				}
			}
			kept = append(kept, g)
		}
		em.Value.Array = kept
		if hadGroups && len(kept) == 0 {
			emptied = append(emptied, em.Key)
		}
	}
	for _, ev := range emptied {
		hooksObj.Delete(ev)
	}

	for i := range wanted {
		w := &wanted[i]
		key := eventNamePair{w.event, w.name}
		if _, exists := placed[key]; exists {
			continue
		}
		placed[key] = struct{}{}
		evVal := hooksObj.Get(w.event)
		if evVal == nil {
			hooksObj.Set(w.event, JSONArrayVal([]*JSONValue{w.group.Clone()}))
			continue
		}
		if evVal.Kind != JSONArray {
			return Unchanged(), shapeErr("hooks."+w.event, "an array")
		}
		evVal.Array = append(evVal.Array, w.group.Clone())
	}

	if hooksObj.IsEmpty() && (hadEntries || !hadKey) {
		obj.Delete("hooks")
	}
	return finishJSON(original, obj), nil
}
