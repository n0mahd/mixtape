package harness

import (
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	codexMCPKey    = "mcp_servers"
	codexMCPMarker = "# mixtape:"
)

func codexMCPMark(name string) string {
	return " " + codexMCPMarker + name
}

func codexMCPIsOurs(name string, sec *tomlSection) bool {
	return strings.TrimSpace(sec.suffix) == codexMCPMarker+name
}

type codexServerSections struct {
	name          string
	mainIdx       int
	envIdx        int // -1 if none
	extraSubs     bool
	inlineEntries []tomlKV
	hasInline     bool
	hasRootInline bool
	nonTable      bool
	mcpSecIndices []int // [mcp_servers] section indices holding entries for this server
}

func collectCodexMCPServers(doc *tomlDoc) []codexServerSections {
	var order []string
	byName := make(map[string]*codexServerSections)
	getOrCreate := func(name string) *codexServerSections {
		entry, ok := byName[name]
		if !ok {
			entry = &codexServerSections{name: name, mainIdx: -1, envIdx: -1}
			byName[name] = entry
			order = append(order, name)
		}
		return entry
	}

	// Root dotted keys: `mcp_servers.<name> = { ... }` or `mcp_servers.<name>.<k> = ...`.
	for _, e := range doc.rootEntries {
		if len(e.key) < 2 || e.key[0] != codexMCPKey {
			continue
		}
		entry := getOrCreate(e.key[1])
		entry.hasInline = true
		entry.hasRootInline = true
		if len(e.key) == 2 {
			if tbl, okTbl := e.val.asInlineTable(); okTbl {
				entry.inlineEntries = append(entry.inlineEntries, tbl...)
			} else {
				entry.nonTable = true
			}
		} else {
			entry.inlineEntries = append(entry.inlineEntries, tomlKV{key: e.key[2:], val: e.val})
		}
	}

	for i, sec := range doc.sections {
		if sec.isArray || len(sec.path) == 0 || sec.path[0] != codexMCPKey {
			continue
		}
		// Child keys directly inside `[mcp_servers]` (inline tables or dotted keys).
		if len(sec.path) == 1 {
			for _, e := range sec.entries {
				if len(e.key) == 0 {
					continue
				}
				entry := getOrCreate(e.key[0])
				entry.hasInline = true
				if !slices.Contains(entry.mcpSecIndices, i) {
					entry.mcpSecIndices = append(entry.mcpSecIndices, i)
				}
				if len(e.key) == 1 {
					if tbl, okTbl := e.val.asInlineTable(); okTbl {
						entry.inlineEntries = append(entry.inlineEntries, tbl...)
					} else {
						entry.nonTable = true
					}
				} else {
					entry.inlineEntries = append(entry.inlineEntries, tomlKV{key: e.key[1:], val: e.val})
				}
			}
			continue
		}

		name := sec.path[1]
		entry := getOrCreate(name)
		if len(sec.path) == 2 {
			entry.mainIdx = i
		} else if len(sec.path) == 3 && sec.path[2] == "env" {
			entry.envIdx = i
		} else {
			entry.extraSubs = true
		}
	}
	out := make([]codexServerSections, 0, len(order))
	for _, name := range order {
		if srv, ok := byName[name]; ok && srv != nil {
			out = append(out, *srv)
		}
	}
	return out
}

func codexMCPFingerprintOf(doc *tomlDoc, srv codexServerSections) (string, bool) {
	if srv.nonTable || srv.extraSubs {
		return "", false
	}
	if srv.mainIdx < 0 && !srv.hasInline {
		return "", false
	}
	var entries []tomlKV
	if srv.mainIdx >= 0 {
		entries = append(entries, doc.sections[srv.mainIdx].entries...)
	}
	if len(srv.inlineEntries) > 0 {
		entries = append(entries, srv.inlineEntries...)
	}
	for _, k := range kvsTopKeys(entries) {
		if k != "command" && k != "args" && k != "env" {
			return "", false
		}
	}
	cmdVal, hasCmd := kvsGetKey(entries, "command")
	command, okCmd := cmdVal.asStr()
	if !hasCmd || !okCmd {
		return "", false
	}
	var args []string
	if argsVal, hasArgs := kvsGetKey(entries, "args"); hasArgs {
		if arr, okArr := argsVal.asArray(); okArr {
			for _, elem := range arr {
				if s, okS := elem.asStr(); okS {
					args = append(args, s)
				}
			}
		}
	}
	env := make(map[string]string)
	if envKVs, okEnv := kvsGetSubtableKeys(entries, "env"); okEnv {
		for _, kv := range envKVs {
			if len(kv.key) == 1 {
				if s, okS := kv.val.asStr(); okS {
					env[kv.key[0]] = s
				}
			}
		}
	}
	if srv.envIdx >= 0 {
		for _, kv := range doc.sections[srv.envIdx].entries {
			if len(kv.key) == 1 {
				if s, okS := kv.val.asStr(); okS {
					env[kv.key[0]] = s
				}
			}
		}
	}
	slug, err := NewSlug(srv.name)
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

func codexMCPOursIn(doc *tomlDoc, srv codexServerSections, known Known) bool {
	if srv.mainIdx >= 0 && codexMCPIsOurs(srv.name, doc.sections[srv.mainIdx]) {
		return true
	}
	fps, ok := known[srv.name]
	if !ok {
		return false
	}
	fp, okFP := codexMCPFingerprintOf(doc, srv)
	if !okFP {
		return false
	}
	_, matched := fps[fp]
	return matched
}

func codexMCPSame(doc *tomlDoc, srv codexServerSections, s MCPEntry) bool {
	if srv.mainIdx < 0 || srv.extraSubs {
		return false
	}
	sec := doc.sections[srv.mainIdx]
	for _, k := range sec.topKeys() {
		if k != "command" && k != "args" && k != "env" {
			return false
		}
	}
	cmdVal, hasCmd := sec.getKey("command")
	cmd, okCmd := cmdVal.asStr()
	if !hasCmd || !okCmd || cmd != s.Command {
		return false
	}
	argsVal, hasArgs := sec.getKey("args")
	if !hasArgs {
		return false
	}
	arr, okArr := argsVal.asArray()
	if !okArr || len(arr) != len(s.Args) {
		return false
	}
	for i, elem := range arr {
		aStr, okS := elem.asStr()
		if !okS || aStr != s.Args[i] {
			return false
		}
	}

	// Check env matches s.Env.
	hasInlineEnv := false
	for _, k := range sec.topKeys() {
		if k == "env" {
			hasInlineEnv = true
			break
		}
	}
	if len(s.Env) == 0 {
		return srv.envIdx < 0 && !hasInlineEnv
	}
	if srv.envIdx < 0 || hasInlineEnv {
		return false
	}
	envSec := doc.sections[srv.envIdx]
	if len(envSec.entries) != len(s.Env) {
		return false
	}
	for k, v := range s.Env {
		ev, okE := envSec.getKey(k)
		es, okS := ev.asStr()
		if !okE || !okS || es != v {
			return false
		}
	}
	return true
}

func newCodexMCPMainSection(s MCPEntry) *tomlSection {
	name := s.Name.String()
	argsVals := make([]tomlVal, len(s.Args))
	for i, a := range s.Args {
		argsVals[i] = tomlVal{kind: tomlString, str: a}
	}
	return &tomlSection{
		isArray:    false,
		path:       []string{codexMCPKey, name},
		rawHeader:  formatTOMLKeyPath([]string{codexMCPKey, name}),
		autoPrefix: true,
		suffix:     codexMCPMark(name),
		dirty:      true,
		entries: []tomlKV{
			{key: []string{"command"}, val: tomlVal{kind: tomlString, str: s.Command}},
			{key: []string{"args"}, val: tomlVal{kind: tomlArray, arr: argsVals}},
		},
		lineEnding: "\n",
	}
}

func newCodexMCPEnvSection(s MCPEntry) *tomlSection {
	name := s.Name.String()
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	entries := make([]tomlKV, len(keys))
	for i, k := range keys {
		entries[i] = tomlKV{
			key: []string{k},
			val: tomlVal{kind: tomlString, str: s.Env[k]},
		}
	}
	return &tomlSection{
		isArray:    false,
		path:       []string{codexMCPKey, name, "env"},
		rawHeader:  formatTOMLKeyPath([]string{codexMCPKey, name, "env"}),
		autoPrefix: true,
		suffix:     codexMCPMark(name),
		dirty:      true,
		entries:    entries,
		lineEnding: "\n",
	}
}

func renderCodexMCP(current []byte, servers []MCPEntry, leave map[string]struct{}, known Known) (MCPRender, error) {
	var text string
	if current != nil {
		if !utf8.Valid(current) {
			return MCPRender{Change: Unchanged()}, notTextErr()
		}
		text = string(current)
	}
	doc, err := parseTOMLDoc(text)
	if err != nil {
		return MCPRender{Change: Unchanged()}, err
	}

	if doc.rootHasScalarOrNonTable(codexMCPKey) {
		return MCPRender{Change: Unchanged()}, shapeErr(codexMCPKey, "[mcp_servers.<name>] tables")
	}
	for _, sec := range doc.sections {
		if len(sec.path) == 1 && sec.path[0] == codexMCPKey && sec.isArray {
			return MCPRender{Change: Unchanged()}, shapeErr(codexMCPKey, "[mcp_servers.<name>] tables")
		}
	}

	existing := collectCodexMCPServers(doc)
	existingByName := make(map[string]codexServerSections, len(existing))
	var ours []codexServerSections
	oursSet := make(map[string]struct{})
	for _, srv := range existing {
		existingByName[srv.name] = srv
		if codexMCPOursIn(doc, srv, known) {
			ours = append(ours, srv)
			oursSet[srv.name] = struct{}{}
		}
	}

	dropIndices := make(map[int]bool)
	var appendSections []*tomlSection

	for _, srv := range ours {
		var matched *MCPEntry
		for i := range servers {
			if servers[i].Name.String() == srv.name {
				matched = &servers[i]
				break
			}
		}
		if matched != nil {
			if srv.mainIdx < 0 {
				continue
			}
			marked := codexMCPIsOurs(srv.name, doc.sections[srv.mainIdx])
			if !codexMCPSame(doc, srv, *matched) || !marked {
				oldMain := doc.sections[srv.mainIdx]
				freshMain := newCodexMCPMainSection(*matched)
				freshMain.prefix = oldMain.prefix
				freshMain.autoPrefix = false
				freshMain.lineEnding = oldMain.lineEnding
				doc.sections[srv.mainIdx] = freshMain

				if len(matched.Env) > 0 {
					freshEnv := newCodexMCPEnvSection(*matched)
					if srv.envIdx >= 0 {
						oldEnv := doc.sections[srv.envIdx]
						freshEnv.prefix = oldEnv.prefix
						freshEnv.autoPrefix = false
						freshEnv.lineEnding = oldEnv.lineEnding
						doc.sections[srv.envIdx] = freshEnv
					} else {
						appendSections = append(appendSections, freshEnv)
					}
				} else if srv.envIdx >= 0 {
					dropIndices[srv.envIdx] = true
				}
			}
			continue
		}
		if _, shouldLeave := leave[srv.name]; shouldLeave {
			continue
		}
		if srv.mainIdx >= 0 {
			dropIndices[srv.mainIdx] = true
		}
		if srv.envIdx >= 0 {
			dropIndices[srv.envIdx] = true
		}
		for _, secIdx := range srv.mcpSecIndices {
			sec := doc.sections[secIdx]
			keptEntries := make([]tomlKV, 0, len(sec.entries))
			for _, e := range sec.entries {
				if len(e.key) > 0 && e.key[0] == srv.name {
					continue
				}
				keptEntries = append(keptEntries, e)
			}
			if len(keptEntries) != len(sec.entries) {
				sec.entries = keptEntries
				sec.dirty = true
			}
		}
		if srv.hasRootInline {
			keptRoot := make([]tomlKV, 0, len(doc.rootEntries))
			for _, e := range doc.rootEntries {
				if len(e.key) >= 2 && e.key[0] == codexMCPKey && e.key[1] == srv.name {
					continue
				}
				keptRoot = append(keptRoot, e)
			}
			if len(keptRoot) != len(doc.rootEntries) {
				doc.rootEntries = keptRoot
				doc.rebuildRootRaw()
			}
		}
	}

	var handMade []string
	for _, s := range servers {
		name := s.Name.String()
		if _, isO := oursSet[name]; isO {
			continue
		}
		if _, exists := existingByName[name]; exists {
			handMade = append(handMade, name)
			continue
		}
		appendSections = append(appendSections, newCodexMCPMainSection(s))
		if len(s.Env) > 0 {
			appendSections = append(appendSections, newCodexMCPEnvSection(s))
		}
	}

	if len(dropIndices) > 0 || len(appendSections) > 0 {
		kept := make([]*tomlSection, 0, len(doc.sections)-len(dropIndices)+len(appendSections))
		for i, sec := range doc.sections {
			if dropIndices[i] {
				continue
			}
			kept = append(kept, sec)
		}
		kept = append(kept, appendSections...)
		doc.sections = kept
	}

	out := doc.render()
	var change Change
	if out == text {
		change = Unchanged()
	} else if strings.TrimSpace(out) == "" {
		change = RemoveChange()
	} else {
		change = WriteChange([]byte(out))
	}
	return MCPRender{Change: change, HandMade: handMade}, nil
}

func managedCodexMCPKnown(data []byte, known Known) []string {
	if !utf8.Valid(data) {
		return nil
	}
	doc, err := parseTOMLDoc(string(data))
	if err != nil {
		return nil
	}
	var out []string
	for _, srv := range collectCodexMCPServers(doc) {
		if codexMCPOursIn(doc, srv, known) {
			out = append(out, srv.name)
		}
	}
	return out
}
