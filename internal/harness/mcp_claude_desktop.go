package harness

func claudeDesktopFingerprintOf(name string, val *JSONValue) (string, bool) {
	obj, ok := val.AsObject()
	if !ok {
		return "", false
	}
	for _, m := range obj.Members {
		if m.Key != "command" && m.Key != "args" && m.Key != "env" {
			return "", false
		}
	}
	command, okCmd := obj.Get("command").AsString()
	if !okCmd {
		return "", false
	}
	var args []string
	if argsVal := obj.Get("args"); argsVal != nil {
		arr, okA := argsVal.AsArray()
		if !okA {
			return "", false
		}
		args = make([]string, len(arr))
		for i, elem := range arr {
			s, okS := elem.AsString()
			if !okS {
				return "", false
			}
			args[i] = s
		}
	}
	env := make(map[string]string)
	if envVal := obj.Get("env"); envVal != nil {
		envObj, okE := envVal.AsObject()
		if !okE {
			return "", false
		}
		for _, em := range envObj.Members {
			s, okS := em.Value.AsString()
			if !okS {
				return "", false
			}
			env[em.Key] = s
		}
	}
	slug, err := NewSlug(name)
	if err != nil {
		return "", false
	}
	return Fingerprint(MCPEntry{
		Name:    slug,
		Command: command,
		Args:    args,
		Env:     env,
	}), true
}

func claudeDesktopMatchesKnown(name string, val *JSONValue, known Known) bool {
	fps, ok := known[name]
	if !ok {
		return false
	}
	fp, okFP := claudeDesktopFingerprintOf(name, val)
	if !okFP {
		return false
	}
	_, matched := fps[fp]
	return matched
}

func renderClaudeDesktopMCP(current []byte, servers []MCPEntry, leave map[string]struct{}, known Known) (MCPRender, error) {
	desired := make([]MCPEntry, 0, len(servers))
	for _, s := range servers {
		if s.Gateway == nil {
			desired = append(desired, s)
		}
	}
	return reconcileJSONMCPServers(
		current,
		desired,
		leave,
		"",
		false,
		func(name string, val *JSONValue, _ map[string]struct{}) bool {
			return claudeDesktopMatchesKnown(name, val, known)
		},
		func(name string, existing *JSONValue, s MCPEntry) bool {
			fp, ok := claudeDesktopFingerprintOf(name, existing)
			return ok && fp == Fingerprint(s)
		},
		func(s MCPEntry) *JSONValue { return mcpStdioObject(s, false) },
	)
}

func managedClaudeDesktopMCP(data []byte, known Known) []string {
	return managedJSONMCPServers(
		data,
		"",
		false,
		func(name string, val *JSONValue, _ map[string]struct{}) bool {
			return claudeDesktopMatchesKnown(name, val, known)
		},
	)
}
