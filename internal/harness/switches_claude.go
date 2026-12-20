package harness

import "slices"

const claudeSwitchRecord = "mixtape:skillOverrides"

var claudeSwitchStates = []string{"on", "name-only", "user-invocable-only", "off"}

func renderClaudeSwitches(current []byte, off map[string]struct{}) (Change, error) {
	original, err := parseJSONObject(current)
	if err != nil {
		return Unchanged(), err
	}
	doc := original.Clone()
	var overrides *OrderedObject
	if existing := doc.Get("skillOverrides"); existing != nil {
		obj, ok := existing.AsObject()
		if !ok {
			return Unchanged(), shapeErr("skillOverrides", "an object")
		}
		overrides = obj.Clone()
	} else {
		overrides = NewOrderedObject()
	}
	for _, m := range overrides.Members {
		s, ok := m.Value.AsString()
		if !ok || !slices.Contains(claudeSwitchStates, s) {
			return Unchanged(), shapeErr(
				"skillOverrides."+m.Key,
				`"on", "name-only", "user-invocable-only" or "off"`,
			)
		}
	}

	rec, err := recordedNames(doc, claudeSwitchRecord, "a list of skill names")
	if err != nil {
		return Unchanged(), err
	}
	ours := make(map[string]struct{})
	for name := range rec {
		if s, ok := overrides.Get(name).AsString(); ok && s == "off" {
			ours[name] = struct{}{}
		}
	}
	hadEntries := !overrides.IsEmpty()
	kept := make(map[string]struct{})
	for _, name := range sortedKeys(ours) {
		if _, want := off[name]; want {
			kept[name] = struct{}{}
		} else {
			overrides.Delete(name)
		}
	}
	for _, name := range sortedKeys(off) {
		if !overrides.Has(name) {
			overrides.Set(name, JSONStringVal("off"))
			kept[name] = struct{}{}
		}
	}

	if !overrides.IsEmpty() {
		doc.Set("skillOverrides", JSONObjectVal(overrides))
	} else if hadEntries {
		doc.Delete("skillOverrides")
	}
	setRecordedNames(doc, claudeSwitchRecord, kept)
	return finishJSON(original, doc), nil
}
