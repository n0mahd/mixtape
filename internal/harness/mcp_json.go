package harness

const (
	mcpJSONRecordKey = "mixtape:mcpServers"
	mcpJSONKey       = "mcpServers"
)

func reconcileJSONMCPServers(
	current []byte,
	servers []MCPEntry,
	leave map[string]struct{},
	recordKey string,
	hasRecordKey bool,
	isOurs func(name string, val *JSONValue, recorded map[string]struct{}) bool,
	adoptExisting func(name string, existing *JSONValue, s MCPEntry) bool,
	toValue func(s MCPEntry) *JSONValue,
) (MCPRender, error) {
	original, err := parseJSONObject(current)
	if err != nil {
		return MCPRender{Change: Unchanged()}, err
	}
	doc := original.Clone()
	var entries *OrderedObject
	if existing := doc.Get(mcpJSONKey); existing != nil {
		obj, ok := existing.AsObject()
		if !ok {
			return MCPRender{Change: Unchanged()}, shapeErr(mcpJSONKey, "an object")
		}
		entries = obj.Clone()
	} else {
		entries = NewOrderedObject()
	}
	recorded := make(map[string]struct{})
	if hasRecordKey {
		recorded, err = recordedNames(doc, recordKey, "a list of server names")
		if err != nil {
			return MCPRender{Change: Unchanged()}, err
		}
	}

	ours := make(map[string]struct{})
	for _, m := range entries.Members {
		if isOurs(m.Key, m.Value, recorded) {
			ours[m.Key] = struct{}{}
		}
	}
	hadOurs := len(ours) > 0

	kept := make(map[string]struct{})
	for _, name := range sortedKeys(ours) {
		var matched *MCPEntry
		for i := range servers {
			if servers[i].Name.String() == name {
				matched = &servers[i]
				break
			}
		}
		if matched != nil {
			want := toValue(*matched)
			if cur := entries.Get(name); cur == nil || !cur.Equal(want) {
				entries.Set(name, want)
			}
			kept[name] = struct{}{}
		} else if _, shouldLeave := leave[name]; shouldLeave {
			kept[name] = struct{}{}
		} else {
			entries.Delete(name)
		}
	}

	var handMade []string
	for _, s := range servers {
		name := s.Name.String()
		if _, isO := ours[name]; isO {
			continue
		}
		if existing := entries.Get(name); existing != nil {
			if adoptExisting(name, existing, s) {
				want := toValue(s)
				if !existing.Equal(want) {
					entries.Set(name, want)
				}
				kept[name] = struct{}{}
			} else {
				handMade = append(handMade, name)
			}
		} else {
			entries.Set(name, toValue(s))
			kept[name] = struct{}{}
		}
	}

	if !entries.IsEmpty() || (doc.Has(mcpJSONKey) && !hadOurs) {
		doc.Set(mcpJSONKey, JSONObjectVal(entries))
	} else {
		doc.Delete(mcpJSONKey)
	}
	if hasRecordKey {
		setRecordedNames(doc, recordKey, kept)
	}

	return MCPRender{
		Change:   finishJSONKeepEmpty(original, doc),
		HandMade: handMade,
	}, nil
}

func managedJSONMCPServers(
	data []byte,
	recordKey string,
	hasRecordKey bool,
	isOurs func(name string, val *JSONValue, recorded map[string]struct{}) bool,
) []string {
	doc, err := parseJSONObject(data)
	if err != nil {
		return nil
	}
	entries, ok := doc.Get(mcpJSONKey).AsObject()
	if !ok {
		return nil
	}
	recorded := make(map[string]struct{})
	if hasRecordKey {
		if rec, errR := recordedNames(doc, recordKey, "a list of server names"); errR == nil {
			recorded = rec
		}
	}
	var out []string
	for _, m := range entries.Members {
		if isOurs(m.Key, m.Value, recorded) {
			out = append(out, m.Key)
		}
	}
	return out
}

func renderJSONMCP(current []byte, servers []MCPEntry, leave map[string]struct{}) (MCPRender, error) {
	return reconcileJSONMCPServers(
		current,
		servers,
		leave,
		mcpJSONRecordKey,
		true,
		func(name string, _ *JSONValue, rec map[string]struct{}) bool {
			_, ok := rec[name]
			return ok
		},
		func(string, *JSONValue, MCPEntry) bool { return false },
		func(s MCPEntry) *JSONValue { return mcpStdioObject(s, false) },
	)
}

func managedJSONMCP(data []byte) []string {
	return managedJSONMCPServers(
		data,
		mcpJSONRecordKey,
		true,
		func(name string, _ *JSONValue, rec map[string]struct{}) bool {
			_, ok := rec[name]
			return ok
		},
	)
}
