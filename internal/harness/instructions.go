package harness

import (
	"strings"
	"unicode"
)

// InstructionFileKind classifies what currently sits at an instruction file path.
type InstructionFileKind int

const (
	// InstructionMissing means no file exists at the path.
	InstructionMissing InstructionFileKind = iota
	// InstructionLink means a symlink sits at the path.
	InstructionLink
	// InstructionRegular means a regular file with text sits at the path.
	InstructionRegular
)

// InstructionFile describes the existing state at a harness's instruction file path.
type InstructionFile struct {
	Kind   InstructionFileKind
	Target string // for InstructionLink
	Text   string // for InstructionRegular
}

// InstructionActionKind classifies the planned action for an instruction file.
type InstructionActionKind int

const (
	// InstructionKeep leaves the file untouched.
	InstructionKeep InstructionActionKind = iota
	// InstructionCreateLink creates a new symlink to Target.
	InstructionCreateLink
	// InstructionReplaceLink repoints an existing Mixtape symlink from From to To.
	InstructionReplaceLink
	// InstructionWrite writes Bytes to the file (Claude Code CLAUDE.md).
	InstructionWrite
	// InstructionReplaceFileWithLink replaces a redundant regular file with a symlink to Target.
	InstructionReplaceFileWithLink
	// InstructionActionConflict reports a conflict that prevents automatic update.
	InstructionActionConflict
)

// InstructionConflictKind classifies why Mixtape refused to modify an instruction file.
type InstructionConflictKind int

const (
	// InstructionConflictUserFile means a regular file contains lines not in the store file.
	InstructionConflictUserFile InstructionConflictKind = iota
	// InstructionConflictForeignLink means a symlink points outside Mixtape's roots.
	InstructionConflictForeignLink
	// InstructionConflictUnimportablePath means the store path contains whitespace.
	InstructionConflictUnimportablePath
)

// InstructionAction is the planned outcome for an instruction file.
type InstructionAction struct {
	Kind     InstructionActionKind
	Target   string
	From     string
	To       string
	Bytes    []byte
	Conflict InstructionConflictKind
}

// PlanInstructionLink plans symlink reconciliation for direct AGENTS.md harnesses.
func PlanInstructionLink(
	file string,
	current InstructionFile,
	store string,
	storeText string,
	managedRoots []string,
) InstructionAction {
	normStore := normalizePath(store)
	switch current.Kind {
	case InstructionMissing:
		return InstructionAction{Kind: InstructionCreateLink, Target: normStore}
	case InstructionRegular:
		if Contained(current.Text, storeText, func(string) bool { return false }) {
			return InstructionAction{Kind: InstructionReplaceFileWithLink, Target: normStore}
		}
		return InstructionAction{Kind: InstructionActionConflict, Conflict: InstructionConflictUserFile}
	case InstructionLink:
		target := resolveInstructionLink(file, current.Target)
		if target == normStore {
			return InstructionAction{Kind: InstructionKeep}
		}
		for _, r := range managedRoots {
			if pathHasComponentPrefix(target, normalizePath(r)) {
				return InstructionAction{Kind: InstructionReplaceLink, From: target, To: normStore}
			}
		}
		return InstructionAction{
			Kind:     InstructionActionConflict,
			Conflict: InstructionConflictForeignLink,
			Target:   target,
		}
	}
	return InstructionAction{Kind: InstructionKeep}
}

// ClaudeImport formats the @<store> import line Claude Code reads.
func ClaudeImport(store string) string {
	return "@" + store
}

// PlanClaudeMD plans reconciliation of Claude Code's ~/.claude/CLAUDE.md.
func PlanClaudeMD(
	file string,
	current InstructionFile,
	store string,
	storeText string,
	managedRoots []string,
	home string,
) InstructionAction {
	normStore := normalizePath(store)
	imp := ClaudeImport(normStore)
	if strings.ContainsFunc(imp, unicode.IsSpace) {
		return InstructionAction{
			Kind:     InstructionActionConflict,
			Conflict: InstructionConflictUnimportablePath,
		}
	}
	switch current.Kind {
	case InstructionMissing:
		return InstructionAction{Kind: InstructionWrite, Bytes: []byte(imp + "\n")}
	case InstructionLink:
		target := resolveInstructionLink(file, current.Target)
		if target == normStore {
			return InstructionAction{Kind: InstructionKeep}
		}
		return InstructionAction{
			Kind:     InstructionActionConflict,
			Conflict: InstructionConflictForeignLink,
			Target:   target,
		}
	case InstructionRegular:
		dir := pathParent(file)
		if dir == "" {
			dir = "/"
		}
		isMix := func(line string) bool {
			return IsMixtapeImport(line, normStore, managedRoots, dir, home)
		}
		srcLines := splitRustLines(current.Text)
		hasOwn := false
		for _, l := range srcLines {
			if strings.TrimSpace(l) != "" && !isMix(l) {
				hasOwn = true
				break
			}
		}
		if hasOwn && Contained(current.Text, storeText, isMix) {
			return InstructionAction{Kind: InstructionWrite, Bytes: []byte(imp + "\n")}
		}
		placed := false
		var lines []string
		for _, line := range srcLines {
			if !isMix(line) {
				lines = append(lines, line)
				continue
			}
			if !placed {
				if p, ok := ImportsPath(line, dir, home); ok && p == normStore {
					lines = append(lines, line)
				} else {
					lines = append(lines, imp)
				}
				placed = true
			}
		}
		if !placed {
			lines = append(lines, imp)
		}
		out := strings.Join(lines, "\n") + "\n"
		if out == current.Text || (!strings.HasSuffix(current.Text, "\n") && strings.TrimRight(out, "\n") == current.Text) {
			return InstructionAction{Kind: InstructionKeep}
		}
		return InstructionAction{Kind: InstructionWrite, Bytes: []byte(out)}
	}
	return InstructionAction{Kind: InstructionKeep}
}

func resolveInstructionLink(file, target string) string {
	dir := pathParent(file)
	if dir == "" {
		dir = "/"
	}
	return normalizePath(pathJoin(dir, target))
}

func splitRustLines(s string) []string {
	if s == "" {
		return []string{}
	}
	trimmed := strings.TrimSuffix(s, "\n")
	raw := strings.Split(trimmed, "\n")
	for i, l := range raw {
		raw[i] = strings.TrimSuffix(l, "\r")
	}
	return raw
}

func trimEndSpace(line string) string {
	return strings.TrimRightFunc(line, unicode.IsSpace)
}

// Contained reports whether every non-blank, non-skipped line of text appears verbatim
// (ignoring trailing whitespace) in global.
func Contained(text, global string, skip func(string) bool) bool {
	have := make(map[string]struct{})
	for _, l := range splitRustLines(global) {
		have[trimEndSpace(l)] = struct{}{}
	}
	for _, l := range splitRustLines(text) {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if skip != nil && skip(l) {
			continue
		}
		if _, ok := have[trimEndSpace(l)]; !ok {
			return false
		}
	}
	return true
}

// SectionMarker returns the HTML comment marker placed before appended instruction text.
func SectionMarker(from string) string {
	clean := strings.ReplaceAll(from, "--", "-")
	clean = strings.ReplaceAll(clean, "\n", " ")
	clean = strings.ReplaceAll(clean, "\r", " ")
	return "<!-- mixtape: from " + clean + " -->"
}

// AppendSection appends text under a SectionMarker to into unless text is blank or
// already contained in into.
func AppendSection(into, from, text string) string {
	lines := splitRustLines(text)
	start := -1
	end := -1
	for i, l := range lines {
		if strings.TrimSpace(l) != "" {
			if start < 0 {
				start = i
			}
			end = i
		}
	}
	if start < 0 {
		return into
	}
	if Contained(text, into, nil) {
		return into
	}
	body := strings.Join(lines[start:end+1], "\n")
	var out strings.Builder
	if strings.TrimSpace(into) != "" {
		out.WriteString(into)
		if !strings.HasSuffix(into, "\n") {
			out.WriteByte('\n')
		}
		out.WriteByte('\n')
	}
	out.WriteString(SectionMarker(from))
	out.WriteString("\n\n")
	out.WriteString(body)
	out.WriteByte('\n')
	return out.String()
}

// WithoutImportsOf returns text with standalone @-import lines pointing to target removed.
func WithoutImportsOf(text, target, dir, home string) string {
	normTarget := normalizePath(target)
	var kept []string
	for _, l := range splitRustLines(text) {
		if p, ok := ImportsPath(l, dir, home); ok && p == normTarget {
			continue
		}
		kept = append(kept, l)
	}
	out := strings.Join(kept, "\n")
	if out != "" && strings.HasSuffix(text, "\n") {
		out += "\n"
	}
	return out
}

// IsMixtapeImport reports whether line is Mixtape's own @-import of global instructions.
func IsMixtapeImport(line, store string, managedRoots []string, dir, home string) bool {
	normStore := normalizePath(store)
	p, ok := ImportsPath(line, dir, home)
	if !ok {
		return false
	}
	if p == normStore {
		return true
	}
	for _, r := range managedRoots {
		if p == pathJoin(normalizePath(r), "AGENTS.md") {
			return true
		}
	}
	return false
}

// ImportsPath returns the normalized path imported by a standalone "@<path>" line.
func ImportsPath(line, dir, home string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	p, ok := strings.CutPrefix(trimmed, "@")
	if !ok || p == "" || strings.ContainsFunc(p, unicode.IsSpace) {
		return "", false
	}
	if rest, tilde := strings.CutPrefix(p, "~/"); tilde {
		return normalizePath(pathJoin(home, rest)), true
	}
	return normalizePath(pathJoin(dir, p)), true
}

// Claude Code AGENTS.md plugin setting constants.
const (
	ClaudeAgentsMDPlugin       = "cc-plugin-agents-md@builtin"
	ClaudeAgentsMDLegacyPlugin = "agents-md@builtin"
	ClaudeAgentsMDOption       = "instructionFiles"
)

// ClaudeAgentsMDValue returns Claude Code's string value for choice.
func ClaudeAgentsMDValue(choice ClaudeAgentsMD) string {
	switch choice {
	case ClaudeAgentsMDWhenNoClaudeMD:
		return "claude-md-or-agents-md"
	case ClaudeAgentsMDAlongside:
		return "claude-md-and-agents-md"
	case ClaudeAgentsMDNever:
		return "claude-md"
	}
	return ""
}

// ReadClaudeAgentsMD reads Claude Code's AGENTS.md option string from settings.json bytes.
func ReadClaudeAgentsMD(current []byte) (string, bool) {
	obj, err := parseJSONObject(current)
	if err != nil {
		return "", false
	}
	pc, ok := obj.Get("pluginConfigs").AsObject()
	if !ok {
		return "", false
	}
	for _, id := range []string{ClaudeAgentsMDPlugin, ClaudeAgentsMDLegacyPlugin} {
		plugin, okP := pc.Get(id).AsObject()
		if !okP {
			continue
		}
		opts, okO := plugin.Get("options").AsObject()
		if !okO {
			continue
		}
		if s, okS := opts.Get(ClaudeAgentsMDOption).AsString(); okS {
			return s, true
		}
	}
	return "", false
}

// ClaudeAgentsMDChoice converts a Claude Code setting string back to ClaudeAgentsMD.
func ClaudeAgentsMDChoice(value string) (ClaudeAgentsMD, bool) {
	for _, c := range AllClaudeAgentsMD {
		if ClaudeAgentsMDValue(c) == value {
			return c, true
		}
	}
	return 0, false
}

// ClaudeAgentsMDSetting updates Claude Code's AGENTS.md setting inside settings.json.
func ClaudeAgentsMDSetting(current []byte, choice ClaudeAgentsMD) (Change, error) {
	original, err := parseJSONObject(current)
	if err != nil {
		return Unchanged(), err
	}
	edited := original.Clone()
	val := JSONStringVal(ClaudeAgentsMDValue(choice))
	configs, err := ensureJSONObject(edited, "pluginConfigs", "pluginConfigs")
	if err != nil {
		return Unchanged(), err
	}
	legacySet := false
	if lp, okP := configs.Get(ClaudeAgentsMDLegacyPlugin).AsObject(); okP {
		if lo, okO := lp.Get("options").AsObject(); okO && lo.Has(ClaudeAgentsMDOption) {
			legacySet = true
		}
	}
	ids := []string{ClaudeAgentsMDPlugin}
	if legacySet {
		ids = append(ids, ClaudeAgentsMDLegacyPlugin)
	}
	for _, id := range ids {
		at := "pluginConfigs." + id
		plugin, errP := ensureJSONObject(configs, id, at)
		if errP != nil {
			return Unchanged(), errP
		}
		opts, errO := ensureJSONObject(plugin, "options", at+".options")
		if errO != nil {
			return Unchanged(), errO
		}
		opts.Set(ClaudeAgentsMDOption, val.Clone())
	}
	return finishJSON(original, edited), nil
}

func ensureJSONObject(parent *OrderedObject, key, at string) (*OrderedObject, error) {
	existing := parent.Get(key)
	if existing == nil {
		obj := NewOrderedObject()
		parent.Set(key, JSONObjectVal(obj))
		return obj, nil
	}
	obj, ok := existing.AsObject()
	if !ok {
		return nil, shapeErr(at, "an object")
	}
	return obj, nil
}

// .git/info/exclude managed block markers.
const (
	ExcludeBegin = "# mixtape:begin"
	ExcludeEnd   = "# mixtape:end"
)

// ExcludeWith updates Mixtape's managed block in .git/info/exclude with add entries.
func ExcludeWith(current string, add []string) string {
	lines := splitRustLines(current)
	begin := -1
	for i, l := range lines {
		if trimEndSpace(l) == ExcludeBegin {
			begin = i
			break
		}
	}
	if begin < 0 {
		if len(add) == 0 {
			return current
		}
		return renderExclude(lines, nil, add, nil)
	}
	end := len(lines)
	for i := begin; i < len(lines); i++ {
		if trimEndSpace(lines[i]) == ExcludeEnd {
			end = i
			break
		}
	}
	var after []string
	if end+1 <= len(lines) {
		after = lines[end+1:]
	}
	block := append([]string(nil), lines[begin+1:end]...)
	return renderExclude(lines[:begin], block, add, after)
}

func renderExclude(before, block, add, after []string) string {
	for _, a := range add {
		found := false
		for _, l := range block {
			if trimEndSpace(l) == a {
				found = true
				break
			}
		}
		if !found {
			block = append(block, a)
		}
	}
	out := make([]string, 0, len(before)+len(block)+len(after)+2)
	out = append(out, before...)
	out = append(out, ExcludeBegin)
	out = append(out, block...)
	out = append(out, ExcludeEnd)
	out = append(out, after...)
	return strings.Join(out, "\n") + "\n"
}
