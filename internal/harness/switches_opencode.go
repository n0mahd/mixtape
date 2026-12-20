package harness

import "strings"

const openCodeSwitchSkeleton = "// Mixtape made this file to switch skills off for OpenCode, " +
	"and deletes it once nothing else is in it.\n{\n  \"$schema\": \"https://opencode.ai/config.json\"\n}\n"

var openCodeSkillPath = []string{"permission", "skill"}

func isOpenCodeSwitchOurs(text string, m *jsoncMember) bool {
	s, ok := m.value.asStr()
	if !ok || s != "deny" {
		return false
	}
	note, hasNote := m.note(text)
	return hasNote && note == jsoncMixtapeNote(m.key)
}

func openCodeSkillObject(parsed *jsoncValue) (*jsoncObj, bool, error) {
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return nil, false, err
	}
	chain, err := jsoncWalkObjects(root, openCodeSkillPath)
	if err != nil {
		return nil, false, err
	}
	if len(chain) == len(openCodeSkillPath) {
		return chain[1].obj, true, nil
	}
	return nil, false, nil
}

func openCodeRemoveOneSwitch(text *string, off map[string]struct{}) (bool, error) {
	parsed, err := parseJSONC(*text)
	if err != nil {
		return false, err
	}
	skill, okSkill, err := openCodeSkillObject(parsed)
	if err != nil || !okSkill || skill == nil {
		return false, err
	}
	seen := make(map[string]struct{})
	for i := range skill.members {
		m := &skill.members[i]
		if !isOpenCodeSwitchOurs(*text, m) {
			continue
		}
		_, want := off[m.key]
		_, already := seen[m.key]
		seen[m.key] = struct{}{}
		if !want || already {
			*text = jsoncRemoveMember(*text, skill, i)
			return true, nil
		}
	}
	return false, nil
}

func isEmptyJSONCDoc(text string) (bool, error) {
	parsed, err := parseJSONC(text)
	if err != nil {
		return false, err
	}
	o := parsed.asObject()
	if o == nil {
		return false, nil
	}
	return o.isBare(text) && strings.TrimSpace(text[:o.open]) == "" && strings.TrimSpace(text[o.close+1:]) == "", nil
}

func renderOpenCodeSwitches(current []byte, off map[string]struct{}) (Change, error) {
	original, err := jsoncLoadOrSkeleton(current, openCodeSwitchSkeleton)
	if err != nil {
		return Unchanged(), err
	}
	text := original
	removed := false
	for {
		did, errR := openCodeRemoveOneSwitch(&text, off)
		if errR != nil {
			return Unchanged(), errR
		}
		if !did {
			break
		}
		removed = true
	}
	if removed {
		if errP := jsoncPruneEmptyPath(&text, openCodeSkillPath); errP != nil {
			return Unchanged(), errP
		}
	}

	parsed, err := parseJSONC(text)
	if err != nil {
		return Unchanged(), err
	}
	skill, okSkill, err := openCodeSkillObject(parsed)
	if err != nil {
		return Unchanged(), err
	}
	var missing []jsoncNewMember
	for _, n := range sortedKeys(off) {
		if !okSkill || skill == nil || skill.get(n) == nil {
			missing = append(missing, jsoncNewMember{
				body:    quoteJSONString(n) + `: "deny"`,
				note:    jsoncMixtapeNote(n),
				hasNote: true,
			})
		}
	}
	if len(missing) > 0 {
		text, err = jsoncAppendAtObjectPath(text, openCodeSkillPath, missing)
		if err != nil {
			return Unchanged(), err
		}
	}

	if text == original {
		return Unchanged(), nil
	}
	if text == openCodeSwitchSkeleton {
		return RemoveChange(), nil
	}
	empty, err := isEmptyJSONCDoc(text)
	if err != nil {
		return Unchanged(), err
	}
	if empty {
		return RemoveChange(), nil
	}
	return WriteChange([]byte(text)), nil
}
