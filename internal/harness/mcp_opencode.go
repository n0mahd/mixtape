package harness

import "unicode/utf8"

const (
	openCodeMCPSkeleton = "// Mixtape made this file for the OpenCode settings it manages, " +
		"and deletes it once nothing else is in it.\n{\n  \"$schema\": \"https://opencode.ai/config.json\"\n}\n"
	openCodeMCPKey = "mcp"
)

func openCodeMCPBody(s MCPEntry) string {
	o := NewOrderedObject()
	if s.Gateway != nil {
		o.Set("type", JSONStringVal("remote"))
		o.Set("url", JSONStringVal(s.Gateway.URL))
		hdrs := NewOrderedObject()
		hdrs.Set("Authorization", JSONStringVal("Bearer {file:"+s.Gateway.TokenFile+"}"))
		o.Set("headers", JSONObjectVal(hdrs))
		o.Set("enabled", JSONBoolVal(true))
		return quoteJSONString(s.Name.String()) + ": " + JSONObjectVal(o).EncodeCompact()
	}
	o.Set("type", JSONStringVal("local"))
	cmd := make([]*JSONValue, 0, 1+len(s.Args))
	cmd = append(cmd, JSONStringVal(s.Command))
	for _, a := range s.Args {
		cmd = append(cmd, JSONStringVal(a))
	}
	o.Set("command", JSONArrayVal(cmd))
	if len(s.Env) > 0 {
		o.Set("environment", JSONObjectVal(sortedStringMapToJSON(s.Env)))
	}
	o.Set("enabled", JSONBoolVal(true))
	return quoteJSONString(s.Name.String()) + ": " + JSONObjectVal(o).EncodeCompact()
}

func isOpenCodeMCPOurs(text string, m *jsoncMember) bool {
	if m.value.asObject() == nil {
		return false
	}
	note, hasNote := m.note(text)
	return hasNote && note == jsoncMixtapeNote(m.key)
}

func openCodeMCPOf(parsed *jsoncValue) (int, *jsoncObj, bool, error) {
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return -1, nil, false, err
	}
	return jsoncChildObject(root, openCodeMCPKey, openCodeMCPKey)
}

func openCodeMCPRemoveOne(text *string, servers []MCPEntry, leave map[string]struct{}) (bool, error) {
	parsed, err := parseJSONC(*text)
	if err != nil {
		return false, err
	}
	_, mcp, ok, err := openCodeMCPOf(parsed)
	if err != nil || !ok || mcp == nil {
		return false, err
	}
	seen := make(map[string]struct{})
	for i := range mcp.members {
		m := &mcp.members[i]
		if !isOpenCodeMCPOurs(*text, m) {
			continue
		}
		_, already := seen[m.key]
		seen[m.key] = struct{}{}
		first := !already

		var matched *MCPEntry
		for idx := range servers {
			if servers[idx].Name.String() == m.key {
				matched = &servers[idx]
				break
			}
		}
		stale := false
		if matched != nil {
			stale = !first || (*text)[m.start:m.value.end] != openCodeMCPBody(*matched)
		} else {
			_, shouldLeave := leave[m.key]
			stale = !first || !shouldLeave
		}
		if stale {
			*text = jsoncRemoveMember(*text, mcp, i)
			return true, nil
		}
	}
	return false, nil
}

func renderOpenCodeMCP(current []byte, servers []MCPEntry, leave map[string]struct{}) (MCPRender, error) {
	original, err := jsoncLoadOrSkeleton(current, openCodeMCPSkeleton)
	if err != nil {
		return MCPRender{Change: Unchanged()}, err
	}
	text := original
	removed := false
	for {
		did, errR := openCodeMCPRemoveOne(&text, servers, leave)
		if errR != nil {
			return MCPRender{Change: Unchanged()}, errR
		}
		if !did {
			break
		}
		removed = true
	}
	if removed {
		if errP := jsoncPruneEmptyPath(&text, []string{openCodeMCPKey}); errP != nil {
			return MCPRender{Change: Unchanged()}, errP
		}
	}

	parsed, err := parseJSONC(text)
	if err != nil {
		return MCPRender{Change: Unchanged()}, err
	}
	_, mcp, okMCP, err := openCodeMCPOf(parsed)
	if err != nil {
		return MCPRender{Change: Unchanged()}, err
	}
	var handMade []string
	var missing []jsoncNewMember
	for _, s := range servers {
		name := s.Name.String()
		var existing *jsoncMember
		if okMCP && mcp != nil {
			existing = mcp.get(name)
		}
		if existing != nil {
			if !isOpenCodeMCPOurs(text, existing) {
				handMade = append(handMade, name)
			}
			continue
		}
		missing = append(missing, jsoncNewMember{
			body:    openCodeMCPBody(s),
			note:    jsoncMixtapeNote(name),
			hasNote: true,
		})
	}
	if len(missing) > 0 {
		text, err = jsoncAppendAtObjectPath(text, []string{openCodeMCPKey}, missing)
		if err != nil {
			return MCPRender{Change: Unchanged()}, err
		}
	}

	var change Change
	switch text {
	case original:
		change = Unchanged()
	case openCodeMCPSkeleton, openCodeSwitchSkeleton:
		change = RemoveChange()
	default:
		change = WriteChange([]byte(text))
	}
	return MCPRender{Change: change, HandMade: handMade}, nil
}

func openCodeMCPNames(data []byte, onlyOurs bool) []string {
	if !utf8.Valid(data) {
		return nil
	}
	text := string(data)
	parsed, err := parseJSONC(text)
	if err != nil {
		return nil
	}
	_, mcp, ok, err := openCodeMCPOf(parsed)
	if err != nil || !ok || mcp == nil {
		return nil
	}
	var out []string
	for i := range mcp.members {
		m := &mcp.members[i]
		if !onlyOurs || isOpenCodeMCPOurs(text, m) {
			out = append(out, m.key)
		}
	}
	return out
}

func managedOpenCodeMCP(data []byte) []string {
	return openCodeMCPNames(data, true)
}

func allOpenCodeMCP(data []byte) []string {
	return openCodeMCPNames(data, false)
}
