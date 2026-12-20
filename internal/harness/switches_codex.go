package harness

import (
	"slices"
	"strings"
	"unicode/utf8"
)

const codexSwitchMarker = "# mixtape:"

type codexSelectorKind int

const (
	codexSelectorPath codexSelectorKind = iota
	codexSelectorName
)

type codexSelector struct {
	kind  codexSelectorKind
	value string
}

type codexSwitchKey struct {
	name string
	sel  codexSelector
}

func compareCodexSwitchKey(a, b codexSwitchKey) int {
	if a.name != b.name {
		if a.name < b.name {
			return -1
		}
		return 1
	}
	if a.sel.kind != b.sel.kind {
		if a.sel.kind < b.sel.kind {
			return -1
		}
		return 1
	}
	if a.sel.value < b.sel.value {
		return -1
	}
	if a.sel.value > b.sel.value {
		return 1
	}
	return 0
}

func codexSelectorFor(skill SwitchOff, reach Reach) (codexSelector, bool) {
	if skill.HasPath {
		return codexSelector{kind: codexSelectorPath, value: skill.Path}, true
	}
	if reach == ReachHome {
		return codexSelector{kind: codexSelectorName, value: skill.Name}, true
	}
	return codexSelector{}, false
}

func codexSelectorOf(sec *tomlSection) (codexSelector, bool) {
	pv, hasP := sec.getKey("path")
	nv, hasN := sec.getKey("name")
	pStr, okP := pv.asStr()
	nStr, okN := nv.asStr()
	if hasP && okP && !hasN {
		return codexSelector{kind: codexSelectorPath, value: pStr}, true
	}
	if hasN && okN && !hasP {
		return codexSelector{kind: codexSelectorName, value: nStr}, true
	}
	return codexSelector{}, false
}

func codexSwitchOurs(sec *tomlSection) (codexSwitchKey, bool) {
	trimmed := strings.TrimSpace(sec.suffix)
	name, ok := strings.CutPrefix(trimmed, codexSwitchMarker)
	if !ok {
		return codexSwitchKey{}, false
	}
	ev, hasE := sec.getKey("enabled")
	en, okB := ev.asBool()
	if !hasE || !okB || en {
		return codexSwitchKey{}, false
	}
	if _, err := NewSlug(name); err != nil {
		return codexSwitchKey{}, false
	}
	sel, okSel := codexSelectorOf(sec)
	if !okSel {
		return codexSwitchKey{}, false
	}
	return codexSwitchKey{name: name, sel: sel}, true
}

func codexSwitchCovers(sec *tomlSection, name string, sel codexSelector) bool {
	if nv, ok := sec.getKey("name"); ok {
		if nStr, okS := nv.asStr(); okS && nStr == name {
			return true
		}
	}
	pv, ok := sec.getKey("path")
	if !ok {
		return false
	}
	pStr, okS := pv.asStr()
	if !okS {
		return false
	}
	switch sel.kind {
	case codexSelectorPath:
		return pStr == sel.value
	case codexSelectorName:
		file := name + "/SKILL.md"
		return pStr == file || strings.HasSuffix(pStr, "/"+file)
	}
	return false
}

func newCodexSwitchSection(name string, sel codexSelector) *tomlSection {
	var keyName string
	switch sel.kind {
	case codexSelectorPath:
		keyName = "path"
	case codexSelectorName:
		keyName = "name"
	}
	return &tomlSection{
		isArray:    true,
		path:       []string{"skills", "config"},
		rawHeader:  "skills.config",
		autoPrefix: true,
		suffix:     " " + codexSwitchMarker + name,
		dirty:      true,
		entries: []tomlKV{
			{key: []string{keyName}, val: tomlVal{kind: tomlString, str: sel.value}},
			{key: []string{"enabled"}, val: tomlVal{kind: tomlBool, boolV: false}},
		},
		lineEnding: "\n",
	}
}

func isSkillsConfigSection(sec *tomlSection) bool {
	return sec.isArray && len(sec.path) == 2 && sec.path[0] == "skills" && sec.path[1] == "config"
}

func renderCodexSwitches(current []byte, off []SwitchOff, reach Reach) (Change, error) {
	var text string
	if current != nil {
		if !utf8.Valid(current) {
			return Unchanged(), notTextErr()
		}
		text = string(current)
	}
	doc, err := parseTOMLDoc(text)
	if err != nil {
		return Unchanged(), err
	}

	// Validate shape of `skills` and `skills.config`.
	if doc.rootHasScalarOrNonTable("skills") {
		return Unchanged(), shapeErr("skills", "a [skills] table")
	}
	for _, e := range doc.rootEntries {
		if len(e.key) >= 2 && e.key[0] == "skills" && e.key[1] == "config" {
			return Unchanged(), shapeErr("skills.config", "[[skills.config]] tables")
		}
	}
	for _, sec := range doc.sections {
		if len(sec.path) == 1 && sec.path[0] == "skills" {
			if sec.isArray {
				return Unchanged(), shapeErr("skills", "a [skills] table")
			}
			if _, hasCfg := sec.getKey("config"); hasCfg {
				return Unchanged(), shapeErr("skills.config", "[[skills.config]] tables")
			}
			for _, e := range sec.entries {
				if len(e.key) >= 1 && e.key[0] == "config" {
					return Unchanged(), shapeErr("skills.config", "[[skills.config]] tables")
				}
			}
		}
		if len(sec.path) == 2 && sec.path[0] == "skills" && sec.path[1] == "config" && !sec.isArray {
			return Unchanged(), shapeErr("skills.config", "[[skills.config]] tables")
		}
	}

	// Build wanted and held sets.
	wantedMap := make(map[codexSwitchKey]struct{})
	var wantedList []codexSwitchKey
	held := make(map[string]struct{})
	for _, skill := range off {
		if sel, ok := codexSelectorFor(skill, reach); ok {
			key := codexSwitchKey{name: skill.Name, sel: sel}
			if _, exists := wantedMap[key]; !exists {
				wantedMap[key] = struct{}{}
				wantedList = append(wantedList, key)
			}
		} else {
			held[skill.Name] = struct{}{}
		}
	}
	slices.SortFunc(wantedList, compareCodexSwitchKey)

	// Collect indices of existing [[skills.config]] sections in doc.sections.
	var cfgIndices []int
	for i, sec := range doc.sections {
		if isSkillsConfigSection(sec) {
			cfgIndices = append(cfgIndices, i)
		}
	}

	present := make(map[codexSwitchKey]struct{})
	stale := make([]bool, len(cfgIndices))
	for ci, secIdx := range cfgIndices {
		if key, isO := codexSwitchOurs(doc.sections[secIdx]); isO {
			_, inWanted := wantedMap[key]
			_, inHeld := held[key.name]
			if inWanted || inHeld {
				if _, already := present[key]; !already {
					present[key] = struct{}{}
					continue
				}
			}
			stale[ci] = true
		}
	}

	changed := false
	var added []*tomlSection
	for _, key := range wantedList {
		if _, ok := present[key]; ok {
			continue
		}
		ownerCovers := false
		for _, secIdx := range cfgIndices {
			sec := doc.sections[secIdx]
			if _, isO := codexSwitchOurs(sec); !isO && codexSwitchCovers(sec, key.name, key.sel) {
				ownerCovers = true
				break
			}
		}
		if ownerCovers {
			continue
		}
		// Reuse a stale table of the same name in place (preserving decor/position).
		reused := false
		for ci, secIdx := range cfgIndices {
			if !stale[ci] {
				continue
			}
			oldSec := doc.sections[secIdx]
			if oldKey, isO := codexSwitchOurs(oldSec); isO && oldKey.name == key.name {
				fresh := newCodexSwitchSection(key.name, key.sel)
				fresh.prefix = oldSec.prefix
				fresh.autoPrefix = false
				fresh.suffix = oldSec.suffix
				fresh.lineEnding = oldSec.lineEnding
				doc.sections[secIdx] = fresh
				stale[ci] = false
				reused = true
				break
			}
		}
		if !reused {
			added = append(added, newCodexSwitchSection(key.name, key.sel))
		}
		changed = true
	}

	// Collect removed sections (and any owner comments above them) and build remaining sections.
	type removedComment struct {
		origIndex int
		comments  string
	}
	var orphans []removedComment
	dropSet := make(map[int]bool)
	for ci, secIdx := range cfgIndices {
		if stale[ci] {
			dropSet[secIdx] = true
			changed = true
			if c, hasC := doc.sections[secIdx].ownersComments(); hasC {
				orphans = append(orphans, removedComment{origIndex: secIdx, comments: c})
			}
		}
	}

	if !changed {
		return Unchanged(), nil
	}

	// Track each surviving section's original index so we know where to insert `added`
	// and where to re-attach orphan comments.
	type indexedSec struct {
		origIdx int
		sec     *tomlSection
	}
	kept := make([]indexedSec, 0, len(doc.sections))
	lastCfgKeptPos := -1
	for i, sec := range doc.sections {
		if dropSet[i] {
			continue
		}
		if isSkillsConfigSection(sec) {
			lastCfgKeptPos = len(kept)
		}
		kept = append(kept, indexedSec{origIdx: i, sec: sec})
	}

	// Insert newly added [[skills.config]] tables right after the last existing [[skills.config]]
	// (or at the end if none existed).
	if len(added) > 0 {
		insertAt := len(kept)
		if lastCfgKeptPos >= 0 {
			insertAt = lastCfgKeptPos + 1
		}
		wrapped := make([]indexedSec, len(added))
		for i, s := range added {
			wrapped[i] = indexedSec{origIdx: -1, sec: s}
		}
		kept = append(kept[:insertAt], append(wrapped, kept[insertAt:]...)...)
	}

	// Re-attach orphan owner comments above the next section that originally followed
	// the removed table, or to doc.trailing if none follows.
	for _, orphan := range orphans {
		attached := false
		for i := range kept {
			if kept[i].origIdx > orphan.origIndex {
				if kept[i].sec.autoPrefix {
					kept[i].sec.prefix = "\n"
					kept[i].sec.autoPrefix = false
				}
				kept[i].sec.prefix = orphan.comments + kept[i].sec.prefix
				attached = true
				break
			}
		}
		if !attached {
			doc.trailing += orphan.comments
		}
	}

	newSections := make([]*tomlSection, len(kept))
	for i, k := range kept {
		newSections[i] = k.sec
	}
	doc.sections = newSections

	out := doc.render()
	if out == text {
		return Unchanged(), nil
	}
	if strings.TrimSpace(out) == "" {
		return RemoveChange(), nil
	}
	return WriteChange([]byte(out)), nil
}
