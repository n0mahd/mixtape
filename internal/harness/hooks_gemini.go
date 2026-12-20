package harness

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// GeminiEvent returns Gemini CLI's event name for a Mixtape HookEvent.
func GeminiEvent(event HookEvent) (string, bool) {
	switch event {
	case HookSessionStart:
		return "SessionStart", true
	case HookUserPrompt:
		return "BeforeAgent", true
	case HookPreToolUse:
		return "BeforeTool", true
	case HookPostToolUse:
		return "AfterTool", true
	case HookStop:
		return "AfterAgent", true
	}
	return "", false
}

var geminiToolNames = [][2]string{
	{"Edit", "replace"},
	{"Bash", "run_shell_command"},
	{"Read", "read_file"},
	{"Write", "write_file"},
	{"Glob", "glob"},
	{"Grep", "grep_search"},
	{"LS", "list_directory"},
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

// GeminiMatcher translates Claude Code tool names in a matcher into Gemini CLI tool names word by word.
func GeminiMatcher(matcher string) string {
	out := matcher
	for _, pair := range geminiToolNames {
		claudeName, geminiName := pair[0], pair[1]
		var next strings.Builder
		next.Grow(len(out))
		rest := out
		for {
			at := strings.Index(rest, claudeName)
			if at < 0 {
				break
			}
			next.WriteString(rest[:at])
			beforeWord := false
			if at > 0 {
				r, _ := utf8.DecodeLastRuneInString(rest[:at])
				beforeWord = isASCIIWordRune(r)
			}
			afterWord := false
			afterIdx := at + len(claudeName)
			if afterIdx < len(rest) {
				r, _ := utf8.DecodeRuneInString(rest[afterIdx:])
				afterWord = isASCIIWordRune(r)
			}
			if beforeWord || afterWord {
				next.WriteString(claudeName)
			} else {
				next.WriteString(geminiName)
			}
			rest = rest[afterIdx:]
		}
		next.WriteString(rest)
		out = next.String()
	}
	return out
}

func geminiGroup(hook ManagedHook) *JSONValue {
	var ms uint64
	if hook.HasTimeout {
		ms = uint64(hook.Timeout) * 1000
	}
	h := hookHandlerWithTimeout(HookCommandFor(hook), ms, hook.HasTimeout)
	m := ""
	if hook.HasMatcher {
		m = GeminiMatcher(hook.Matcher)
	}
	return hookMatcherGroup(m, hook.HasMatcher, h)
}

type geminiWanted struct {
	event            string
	name             string
	group            *JSONValue
	hook             ManagedHook
	geminiMatcher    string
	hasGeminiMatcher bool
}

func ceilDiv1000(ms uint64) uint64 {
	if ms == 0 {
		return 0
	}
	return (ms-1)/1000 + 1
}

func (w *geminiWanted) replaces(matcher string, hasMatcher bool, handler *JSONValue) bool {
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
		ms, okU := tVal.AsUint64()
		if !okU {
			return false
		}
		norm, hasNorm := NormalizeTimeoutSecs(ceilDiv1000(ms))
		if hasNorm != w.hook.HasTimeout || (hasNorm && norm != w.hook.Timeout) {
			return false
		}
	}
	rawHasMatcher := w.hook.HasMatcher && w.hook.Matcher != ""
	matcherOK := (hasMatcher == w.hasGeminiMatcher && (!hasMatcher || matcher == w.geminiMatcher)) ||
		(hasMatcher == rawHasMatcher && (!hasMatcher || matcher == w.hook.Matcher))
	return matcherOK
}

func buildGeminiWanted(desired []ManagedHook) []geminiWanted {
	out := make([]geminiWanted, 0, len(desired))
	for _, h := range desired {
		ev, ok := GeminiEvent(h.Event)
		if !ok {
			continue
		}
		gm := ""
		hasGM := h.HasMatcher && h.Matcher != ""
		if hasGM {
			gm = GeminiMatcher(h.Matcher)
		}
		out = append(out, geminiWanted{
			event:            ev,
			name:             h.Name.String(),
			group:            geminiGroup(h),
			hook:             h,
			geminiMatcher:    gm,
			hasGeminiMatcher: hasGM,
		})
	}
	return out
}

// ReplacedGeminiHandlers returns the names of hooks in desired whose hand-made original
// is present in current and will be removed by GeminiHookSettings.
func ReplacedGeminiHandlers(current []byte, desired []ManagedHook) []string {
	if current == nil || !utf8.Valid(current) {
		return nil
	}
	val, err := JSONCToValue(string(current))
	if err != nil {
		return nil
	}
	rootObj, ok := val.AsObject()
	if !ok {
		return nil
	}
	events, okE := rootObj.Get("hooks").AsObject()
	if !okE {
		return nil
	}
	wanted := buildGeminiWanted(desired)
	var names []string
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

type geminiEditKind int

const (
	geminiEditGroup geminiEditKind = iota
	geminiEditHandler
)

type geminiEdit struct {
	kind    geminiEditKind
	event   int
	item    int
	handler int
}

func geminiHooksOf(root *jsoncObj) (int, *jsoncObj, bool, error) {
	return jsoncChildObject(root, "hooks", "hooks")
}

func geminiEventList(m *jsoncMember) (*jsoncObj, error) {
	arr := m.value.asArray()
	if arr == nil {
		return nil, shapeErr("hooks."+m.key, "a list")
	}
	return arr, nil
}

func geminiNextEdit(text string, hooks *jsoncObj, wanted []geminiWanted, kept map[int]struct{}) (geminiEdit, bool, error) {
	clear(kept)
	for e := range hooks.members {
		member := &hooks.members[e]
		list, err := geminiEventList(member)
		if err != nil {
			return geminiEdit{}, false, err
		}
		for i := range list.members {
			item := &list.members[i]
			val := jsoncValueOf(text, item.start, &item.value)
			if val == nil {
				continue
			}
			valObj, okObj := val.AsObject()
			if !okObj {
				continue
			}
			handlers, okH := valObj.Get("hooks").AsArray()
			if !okH {
				continue
			}
			matcher, hasMatcher := valObj.Get("matcher").AsString()
			if matcher == "" {
				hasMatcher = false
			}
			var managed []int
			for k, h := range handlers {
				if _, isM := hookHandlerName(h); isM {
					managed = append(managed, k)
				}
			}
			if len(managed) > 0 {
				if len(handlers) == 1 {
					matchedIdx := -1
					for wIdx := range wanted {
						if _, already := kept[wIdx]; already {
							continue
						}
						if wanted[wIdx].event == member.key && wanted[wIdx].group.Equal(val) {
							matchedIdx = wIdx
							break
						}
					}
					if matchedIdx >= 0 {
						kept[matchedIdx] = struct{}{}
					} else {
						return geminiEdit{kind: geminiEditGroup, event: e, item: i}, true, nil
					}
				} else {
					return geminiEdit{kind: geminiEditHandler, event: e, item: i, handler: managed[0]}, true, nil
				}
				continue
			}
			for k, h := range handlers {
				isRep := false
				for wIdx := range wanted {
					if wanted[wIdx].event == member.key && wanted[wIdx].replaces(matcher, hasMatcher, h) {
						isRep = true
						break
					}
				}
				if isRep {
					if len(handlers) == 1 {
						return geminiEdit{kind: geminiEditGroup, event: e, item: i}, true, nil
					}
					return geminiEdit{kind: geminiEditHandler, event: e, item: i, handler: k}, true, nil
				}
			}
		}
	}
	return geminiEdit{}, false, nil
}

func geminiApplyEdit(text string, edit geminiEdit) (string, error) {
	parsed, err := parseJSONC(text)
	if err != nil {
		return "", err
	}
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return "", err
	}
	_, hooks, ok, err := geminiHooksOf(root)
	if err != nil {
		return "", err
	}
	if !ok || hooks == nil {
		return text, nil
	}
	var out string
	var eventKey string
	switch edit.kind {
	case geminiEditGroup:
		eventKey = hooks.members[edit.event].key
		list, errL := geminiEventList(&hooks.members[edit.event])
		if errL != nil {
			return "", errL
		}
		out = jsoncRemoveMember(text, list, edit.item)
	case geminiEditHandler:
		list, errL := geminiEventList(&hooks.members[edit.event])
		if errL != nil {
			return "", errL
		}
		groupObj := list.members[edit.item].value.asObject()
		if groupObj == nil {
			return "", shapeErr("a hook group", "an object")
		}
		innerMem := groupObj.get("hooks")
		var inner *jsoncObj
		if innerMem != nil {
			inner = innerMem.value.asArray()
		}
		if inner == nil {
			return "", shapeErr("a hook group's hooks", "a list")
		}
		out = jsoncRemoveMember(text, inner, edit.handler)
	}
	if eventKey != "" {
		if err := jsoncPruneEmptyPath(&out, []string{"hooks", eventKey}); err != nil {
			return "", err
		}
	}
	return out, nil
}

func geminiAddGroup(text, event string, group *JSONValue) (string, error) {
	parsed, err := parseJSONC(text)
	if err != nil {
		return "", err
	}
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return "", err
	}
	unit := jsoncIndentUnit(text)
	_, hooks, ok, err := geminiHooksOf(root)
	if err != nil {
		return "", err
	}
	if !ok || hooks == nil {
		events := NewOrderedObject()
		events.Set(event, JSONArrayVal([]*JSONValue{group.Clone()}))
		body := quoteJSONString("hooks") + ": " + jsoncPretty(JSONObjectVal(events), unit)
		return jsoncAppendMembers(text, root, []jsoncNewMember{{body: body}}), nil
	}
	if m := hooks.get(event); m != nil {
		list, errL := geminiEventList(m)
		if errL != nil {
			return "", errL
		}
		return jsoncAppendMembers(text, list, []jsoncNewMember{{body: jsoncPretty(group, unit)}}), nil
	}
	body := quoteJSONString(event) + ": " + jsoncPretty(JSONArrayVal([]*JSONValue{group.Clone()}), unit)
	return jsoncAppendMembers(text, hooks, []jsoncNewMember{{body: body}}), nil
}

// GeminiHookSettings renders ~/.gemini/settings.json with desired Mixtape hooks in place,
// preserving comments and emitting no trailing commas.
func GeminiHookSettings(current []byte, desired []ManagedHook) (Change, error) {
	original, text, blank, err := jsoncLoadOrEmpty(current)
	if err != nil {
		return Unchanged(), err
	}
	wanted := buildGeminiWanted(desired)
	kept := make(map[int]struct{})
	for {
		parsed, errP := parseJSONC(text)
		if errP != nil {
			return Unchanged(), errP
		}
		root, errR := jsoncRootObject(parsed)
		if errR != nil {
			return Unchanged(), errR
		}
		_, hooks, okH, errH := geminiHooksOf(root)
		if errH != nil {
			return Unchanged(), errH
		}
		if !okH || hooks == nil {
			clear(kept)
			break
		}
		edit, hasEdit, errN := geminiNextEdit(text, hooks, wanted, kept)
		if errN != nil {
			return Unchanged(), errN
		}
		if !hasEdit {
			break
		}
		text, err = geminiApplyEdit(text, edit)
		if err != nil {
			return Unchanged(), err
		}
	}
	for wIdx := range wanted {
		if _, ok := kept[wIdx]; !ok {
			text, err = geminiAddGroup(text, wanted[wIdx].event, wanted[wIdx].group)
			if err != nil {
				return Unchanged(), err
			}
		}
	}
	return jsoncFinishBlankOrBare(original, text, blank)
}
