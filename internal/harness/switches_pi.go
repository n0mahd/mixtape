package harness

import (
	"slices"
	"strings"
)

const piSwitchRecord = "mixtape:skills"

func piSwitchEntry(name string) string {
	return "-skills/" + name + "/SKILL.md"
}

func piNamesSkill(entry, name string) bool {
	var p string
	switch {
	case strings.HasPrefix(entry, "-"):
		p = entry[1:]
	case strings.HasPrefix(entry, "+"):
		p = entry[1:]
	default:
		return false
	}
	p = strings.TrimPrefix(p, "./")
	folder := "skills/" + name
	file := folder + "/SKILL.md"
	return p == folder || p == file || strings.HasSuffix(p, "/"+folder) || strings.HasSuffix(p, "/"+file)
}

func renderPiSwitches(current []byte, off map[string]struct{}) (Change, error) {
	original, err := parseJSONObject(current)
	if err != nil {
		return Unchanged(), err
	}
	doc := original.Clone()
	skills := make([]string, 0)
	if existing := doc.Get("skills"); existing != nil {
		arr, ok := existing.AsArray()
		if !ok {
			return Unchanged(), shapeErr("skills", "a list of paths")
		}
		skills = make([]string, len(arr))
		for i, item := range arr {
			s, okS := item.AsString()
			if !okS {
				return Unchanged(), shapeErr("skills", "a list of paths")
			}
			skills[i] = s
		}
	}

	rec, err := recordedNames(doc, piSwitchRecord, "a list of skill names")
	if err != nil {
		return Unchanged(), err
	}
	ours := make(map[string]struct{})
	for name := range rec {
		if slices.Contains(skills, piSwitchEntry(name)) {
			ours[name] = struct{}{}
		}
	}
	hadEntries := len(skills) > 0
	kept := make(map[string]struct{})
	for _, name := range sortedKeys(ours) {
		if _, want := off[name]; want {
			kept[name] = struct{}{}
		} else {
			wantEntry := piSwitchEntry(name)
			for i := len(skills) - 1; i >= 0; i-- {
				if skills[i] == wantEntry {
					skills = append(skills[:i], skills[i+1:]...)
					break
				}
			}
		}
	}
	for _, name := range sortedKeys(off) {
		if _, isOurs := ours[name]; isOurs {
			continue
		}
		namedByOwner := false
		for _, e := range skills {
			if piNamesSkill(e, name) {
				namedByOwner = true
				break
			}
		}
		if !namedByOwner {
			skills = append(skills, piSwitchEntry(name))
			kept[name] = struct{}{}
		}
	}

	if len(skills) > 0 {
		list := make([]*JSONValue, len(skills))
		for i, s := range skills {
			list[i] = JSONStringVal(s)
		}
		doc.Set("skills", JSONArrayVal(list))
	} else if hadEntries {
		doc.Delete("skills")
	}
	setRecordedNames(doc, piSwitchRecord, kept)
	return finishJSON(original, doc), nil
}
