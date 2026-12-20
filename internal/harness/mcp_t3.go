package harness

import "slices"

func t3MCPObject(s MCPEntry) *JSONValue {
	envKeys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		envKeys = append(envKeys, k)
	}
	slices.Sort(envKeys)
	envArr := make([]*JSONValue, len(envKeys))
	for i, k := range envKeys {
		pair := NewOrderedObject()
		pair.Set("name", JSONStringVal(k))
		pair.Set("value", JSONStringVal(s.Env[k]))
		pair.Set("sensitive", JSONBoolVal(false))
		envArr[i] = JSONObjectVal(pair)
	}
	argsArr := make([]*JSONValue, len(s.Args))
	for i, a := range s.Args {
		argsArr[i] = JSONStringVal(a)
	}

	transport := NewOrderedObject()
	transport.Set("type", JSONStringVal("stdio"))
	transport.Set("command", JSONStringVal(s.Command))
	transport.Set("args", JSONArrayVal(argsArr))
	transport.Set("env", JSONArrayVal(envArr))

	entry := NewOrderedObject()
	entry.Set("enabled", JSONBoolVal(true))
	entry.Set("transport", JSONObjectVal(transport))
	return JSONObjectVal(entry)
}

func parseT3EnvPair(item *JSONValue) (string, string, bool) {
	pair, ok := item.AsObject()
	if !ok {
		return "", "", false
	}
	if rawName := pair.Get("name"); rawName != nil {
		name, okN := rawName.AsString()
		val, okV := pair.Get("value").AsString()
		if !okN || !okV {
			return "", "", false
		}
		switch pair.Len() {
		case 2:
			return name, val, true
		case 3:
			if sens, okB := pair.Get("sensitive").AsBool(); okB && !sens {
				return name, val, true
			}
			return "", "", false
		default:
			return "", "", false
		}
	}
	if pair.Len() == 2 {
		key, okK := pair.Get("key").AsString()
		val, okV := pair.Get("value").AsString()
		if okK && okV {
			return key, val, true
		}
	}
	return "", "", false
}

func t3FingerprintOf(name string, val *JSONValue) (string, bool) {
	obj, ok := val.AsObject()
	if !ok || obj.Len() != 2 || !obj.Has("enabled") || !obj.Has("transport") {
		return "", false
	}
	en, okEn := obj.Get("enabled").AsBool()
	if !okEn || !en {
		return "", false
	}
	transport, okT := obj.Get("transport").AsObject()
	if !okT {
		return "", false
	}
	for _, m := range transport.Members {
		if m.Key != "type" && m.Key != "command" && m.Key != "args" && m.Key != "env" {
			return "", false
		}
	}
	tType, okType := transport.Get("type").AsString()
	if !okType || tType != "stdio" {
		return "", false
	}
	command, okCmd := transport.Get("command").AsString()
	if !okCmd {
		return "", false
	}
	var args []string
	if argsVal := transport.Get("args"); argsVal != nil {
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
	if envVal := transport.Get("env"); envVal != nil {
		arr, okA := envVal.AsArray()
		if !okA {
			return "", false
		}
		for _, item := range arr {
			k, v, okP := parseT3EnvPair(item)
			if !okP {
				return "", false
			}
			if _, dup := env[k]; dup {
				return "", false
			}
			env[k] = v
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

func t3MatchesKnown(name string, val *JSONValue, known Known) bool {
	fps, ok := known[name]
	if !ok {
		return false
	}
	fp, okFP := t3FingerprintOf(name, val)
	if !okFP {
		return false
	}
	_, matched := fps[fp]
	return matched
}

func renderT3MCP(current []byte, servers []MCPEntry, leave map[string]struct{}, known Known) (MCPRender, error) {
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
			return t3MatchesKnown(name, val, known)
		},
		func(name string, existing *JSONValue, s MCPEntry) bool {
			fp, ok := t3FingerprintOf(name, existing)
			return ok && fp == Fingerprint(s)
		},
		t3MCPObject,
	)
}

func managedT3MCP(data []byte, known Known) []string {
	return managedJSONMCPServers(
		data,
		"",
		false,
		func(name string, val *JSONValue, _ map[string]struct{}) bool {
			return t3MatchesKnown(name, val, known)
		},
	)
}
