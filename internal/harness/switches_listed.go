package harness

import "strings"

type listedSwitchSpec struct {
	path    []string
	record  string
	anyCase bool
}

var listedGemini = listedSwitchSpec{
	path:    []string{"skills", "disabled"},
	record:  "mixtape:skills",
	anyCase: true,
}

var listedCopilot = listedSwitchSpec{
	path:    []string{"disabledSkills"},
	record:  "mixtape:disabledSkills",
	anyCase: true,
}

func listedStrings(m *jsoncMember, at string) ([]string, error) {
	arr := m.value.asArray()
	if arr == nil {
		return nil, shapeErr(at, "a list of skill names")
	}
	out := make([]string, len(arr.members))
	for i := range arr.members {
		s, ok := arr.members[i].value.asStr()
		if !ok {
			return nil, shapeErr(at, "a list of skill names")
		}
		out[i] = s
	}
	return out, nil
}

type listedFound struct {
	list   []string
	record []string
}

func listedRead(spec listedSwitchSpec, text string) (listedFound, error) {
	parsed, err := parseJSONC(text)
	if err != nil {
		return listedFound{}, err
	}
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return listedFound{}, err
	}
	parents := spec.path[:len(spec.path)-1]
	leafKey := spec.path[len(spec.path)-1]
	chain, err := jsoncWalkObjects(root, parents)
	if err != nil {
		return listedFound{}, err
	}
	var list []string
	if len(chain) == len(parents) {
		holder := root
		if len(chain) > 0 {
			holder = chain[len(chain)-1].obj
		}
		if m := holder.get(leafKey); m != nil {
			list, err = listedStrings(m, strings.Join(spec.path, "."))
			if err != nil {
				return listedFound{}, err
			}
		}
	}
	var record []string
	if m := root.get(spec.record); m != nil {
		record, err = listedStrings(m, spec.record)
		if err != nil {
			return listedFound{}, err
		}
	}
	return listedFound{list: list, record: record}, nil
}

func listedAdd(spec listedSwitchSpec, text, name string) (string, error) {
	parsed, err := parseJSONC(text)
	if err != nil {
		return "", err
	}
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return "", err
	}
	parents := spec.path[:len(spec.path)-1]
	leafKey := spec.path[len(spec.path)-1]
	chain, err := jsoncWalkObjects(root, parents)
	if err != nil {
		return "", err
	}
	holder := root
	if len(chain) > 0 {
		holder = chain[len(chain)-1].obj
	}
	if len(chain) == len(parents) {
		if m := holder.get(leafKey); m != nil {
			arr := m.value.asArray()
			if arr == nil {
				return "", shapeErr(strings.Join(spec.path, "."), "a list of skill names")
			}
			return jsoncAppendMembers(text, arr, []jsoncNewMember{{body: quoteJSONString(name)}}), nil
		}
	}
	unit := jsoncIndentUnit(text)
	body := jsoncNestedArrayMember(spec.path[len(chain):], quoteJSONString(name), unit)
	return jsoncAppendMembers(text, holder, []jsoncNewMember{{body: body}}), nil
}

func listedRemove(spec listedSwitchSpec, text, name string) (string, error) {
	parsed, err := parseJSONC(text)
	if err != nil {
		return "", err
	}
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return "", err
	}
	parents := spec.path[:len(spec.path)-1]
	leafKey := spec.path[len(spec.path)-1]
	chain, err := jsoncWalkObjects(root, parents)
	if err != nil {
		return "", err
	}
	if len(chain) != len(parents) {
		return text, nil
	}
	holder := root
	if len(chain) > 0 {
		holder = chain[len(chain)-1].obj
	}
	m := holder.get(leafKey)
	if m == nil {
		return text, nil
	}
	arr := m.value.asArray()
	if arr == nil {
		return text, nil
	}
	at := -1
	for i := len(arr.members) - 1; i >= 0; i-- {
		if s, ok := arr.members[i].value.asStr(); ok && s == name {
			at = i
			break
		}
	}
	if at < 0 {
		return text, nil
	}
	out := jsoncRemoveMember(text, arr, at)
	if err := jsoncPruneEmptyPath(&out, spec.path); err != nil {
		return "", err
	}
	return out, nil
}

func listedSetRecord(spec listedSwitchSpec, text string, names map[string]struct{}) (string, error) {
	parsed, err := parseJSONC(text)
	if err != nil {
		return "", err
	}
	root, err := jsoncRootObject(parsed)
	if err != nil {
		return "", err
	}
	out := text
	if idx, ok := root.position(spec.record); ok {
		out = jsoncRemoveMember(text, root, idx)
	}
	if len(names) > 0 {
		parsed2, err2 := parseJSONC(out)
		if err2 != nil {
			return "", err2
		}
		root2, errR := jsoncRootObject(parsed2)
		if errR != nil {
			return "", errR
		}
		sorted := sortedKeys(names)
		quotedList := make([]string, len(sorted))
		for i, n := range sorted {
			quotedList[i] = quoteJSONString(n)
		}
		body := quoteJSONString(spec.record) + ": [" + strings.Join(quotedList, ", ") + "]"
		out = jsoncAppendMembers(out, root2, []jsoncNewMember{{body: body}})
	}
	return out, nil
}

func renderListedSwitches(spec listedSwitchSpec, current []byte, off map[string]struct{}) (Change, error) {
	original, text, blank, err := jsoncLoadOrEmpty(current)
	if err != nil {
		return Unchanged(), err
	}
	found, err := listedRead(spec, text)
	if err != nil {
		return Unchanged(), err
	}
	same := func(a, b string) bool {
		if spec.anyCase {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	ours := make(map[string]struct{})
	for _, n := range found.record {
		for _, e := range found.list {
			if e == n {
				ours[n] = struct{}{}
				break
			}
		}
	}
	kept := make(map[string]struct{})
	for _, name := range sortedKeys(ours) {
		if _, want := off[name]; want {
			kept[name] = struct{}{}
		} else {
			text, err = listedRemove(spec, text, name)
			if err != nil {
				return Unchanged(), err
			}
		}
	}
	for _, name := range sortedKeys(off) {
		if _, isOurs := ours[name]; isOurs {
			continue
		}
		alreadyListed := false
		for _, e := range found.list {
			if same(e, name) {
				alreadyListed = true
				break
			}
		}
		if !alreadyListed {
			text, err = listedAdd(spec, text, name)
			if err != nil {
				return Unchanged(), err
			}
			kept[name] = struct{}{}
		}
	}
	recorded := make(map[string]struct{}, len(found.record))
	for _, r := range found.record {
		recorded[r] = struct{}{}
	}
	if !stringSetsEqual(kept, recorded) {
		text, err = listedSetRecord(spec, text, kept)
		if err != nil {
			return Unchanged(), err
		}
	}
	return jsoncFinishBlankOrBare(original, text, blank)
}

func stringSetsEqual(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}
