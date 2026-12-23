package harness

// CopilotEvent returns Copilot CLI's event name for a Mixtape HookEvent (same as Claude Code).
func CopilotEvent(event HookEvent) (string, bool) {
	return ClaudeEvent(event)
}

func copilotHookHandler(hook ManagedHook) *JSONValue {
	h := NewOrderedObject()
	h.Set("type", JSONStringVal("command"))
	h.Set("command", JSONStringVal(HookCommandFor(hook)))
	if hook.HasMatcher {
		h.Set("matcher", JSONStringVal(hook.Matcher))
	}
	if hook.HasTimeout {
		h.Set("timeoutSec", JSONUintVal(uint64(hook.Timeout)))
	}
	return JSONObjectVal(h)
}

func isCopilotOurs(h *JSONValue) bool {
	obj, ok := h.AsObject()
	if !ok {
		return false
	}
	for _, k := range []string{"command", "bash"} {
		if s, okS := obj.Get(k).AsString(); okS {
			if _, managed := HookManagedName(s); managed {
				return true
			}
		}
	}
	return false
}

// CopilotHooks renders ~/.copilot/hooks/mixtape.json with desired Mixtape hooks.
func CopilotHooks(current []byte, desired []ManagedHook) (Change, error) {
	original, err := parseJSONObject(current)
	if err != nil {
		return Unchanged(), err
	}
	doc := original.Clone()
	var events *OrderedObject
	if removed, existed := doc.Delete("hooks"); existed {
		evObj, ok := removed.AsObject()
		if !ok {
			return Unchanged(), shapeErr("hooks", "an object")
		}
		events = evObj
	} else {
		events = NewOrderedObject()
	}

	for idx := range events.Members {
		em := &events.Members[idx]
		if em.Value.Kind != JSONArray {
			return Unchanged(), shapeErr("hooks."+em.Key, "a list")
		}
		filtered := make([]*JSONValue, 0, len(em.Value.Array))
		for _, h := range em.Value.Array {
			if !isCopilotOurs(h) {
				filtered = append(filtered, h)
			}
		}
		em.Value.Array = filtered
	}

	var emptied []string
	origHooks, _ := original.Get("hooks").AsObject()
	for _, em := range events.Members {
		if em.Value.Kind == JSONArray && len(em.Value.Array) == 0 && origHooks != nil {
			if origArr, okA := origHooks.Get(em.Key).AsArray(); okA && len(origArr) > 0 {
				emptied = append(emptied, em.Key)
			}
		}
	}
	for _, k := range emptied {
		events.Delete(k)
	}

	placed := make(map[eventNamePair]struct{}, len(desired))
	for _, hook := range desired {
		ev, ok := CopilotEvent(hook.Event)
		if !ok {
			continue
		}
		pair := eventNamePair{event: ev, name: hook.Name.String()}
		if _, dup := placed[pair]; dup {
			continue
		}
		placed[pair] = struct{}{}
		evVal := events.Get(ev)
		if evVal == nil {
			events.Set(ev, JSONArrayVal([]*JSONValue{copilotHookHandler(hook)}))
		} else {
			evVal.Array = append(evVal.Array, copilotHookHandler(hook))
		}
	}

	if events.IsEmpty() {
		if doc.Len() == 1 {
			if v, okU := doc.Get("version").AsUint64(); okU && v == 1 {
				doc.Delete("version")
			}
		}
	} else {
		if !doc.Has("version") {
			doc.Set("version", JSONIntVal(1))
		}
		doc.Set("hooks", JSONObjectVal(events))
	}
	return finishJSON(original, doc), nil
}
