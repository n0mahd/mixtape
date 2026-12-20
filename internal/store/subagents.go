//go:build unix

package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Subagent store constants matching crates/mixtape-fs/src/subagents.rs.
const (
	SubagentsDir      = "agents"
	MaxSubagentBytes  = 256 * 1024
	maxSubagentListed = 500
)

const secretBlockedMsg = "Holds what looks like a secret; secrets never go in git. Remove the secret first"

// SubagentHeader holds parsed frontmatter fields of a subagent definition.
type SubagentHeader struct {
	Description string
	Fields      [][2]string
}

// SubagentRel returns the Knowledge-repo relative path for subagent name.
func SubagentRel(name kernel.Slug) string {
	return fmt.Sprintf("%s/%s.md", SubagentsDir, name)
}

// CheckSubagent validates subagent Markdown text for slug name, requiring YAML
// frontmatter with matching `name` and non-empty `description`.
func CheckSubagent(name, text string) (SubagentHeader, error) {
	if _, err := kernel.NewSlug(name); err != nil {
		return SubagentHeader{}, &userError{msg: "Name it with lowercase letters, digits and single hyphens, such as code-reviewer (at most 64)."}
	}
	if len(text) > MaxSubagentBytes {
		return SubagentHeader{}, &userError{msg: fmt.Sprintf("A subagent is at most %d KB; this one is longer.", MaxSubagentBytes/1024)}
	}
	if strings.ContainsRune(text, 0) {
		return SubagentHeader{}, &userError{msg: "The text holds a NUL character; subagents are plain text."}
	}
	fm, hasFM, _, err := catalog.SplitFrontmatter(text)
	if err != nil || !hasFM {
		return SubagentHeader{}, &userError{msg: fmt.Sprintf("Start it with a frontmatter block: ---, then name: %s and a description, then ---.", name)}
	}
	m, yErr := parseYAMLMapping(string(fm))
	if yErr != nil {
		if strings.Contains(yErr.Error(), "not a mapping") {
			return SubagentHeader{}, &userError{msg: fmt.Sprintf("The frontmatter must be a list of keys, starting with name: %s.", name)}
		}
		return SubagentHeader{}, &userError{msg: fmt.Sprintf("The frontmatter isn't valid YAML: %s.", yErr)}
	}
	if m.kind != yamlMap {
		return SubagentHeader{}, &userError{msg: fmt.Sprintf("The frontmatter must be a list of keys, starting with name: %s.", name)}
	}
	nameVal, okName := m.vals["name"]
	if !okName || nameVal.kind != yamlString {
		return SubagentHeader{}, &userError{msg: fmt.Sprintf("Add name: %s to the frontmatter.", name)}
	}
	if nameVal.str != name {
		return SubagentHeader{}, &userError{msg: fmt.Sprintf("Its frontmatter name (%s) must match its file name (%s.md).", nameVal.str, name)}
	}
	desc := ""
	if dv, okD := m.vals["description"]; okD && dv.kind == yamlString {
		desc = strings.TrimSpace(dv.str)
	}
	if desc == "" {
		return SubagentHeader{}, &userError{msg: "Add a description to the frontmatter: agents read it to decide when to use the subagent."}
	}
	var fields [][2]string
	for _, k := range m.keys {
		if k == "name" || k == "description" {
			continue
		}
		fields = append(fields, [2]string{k, yamlOneLine(m.vals[k])})
	}
	return SubagentHeader{Description: desc, Fields: fields}, nil
}

// CheckSubagentBytes validates UTF-8 bytes as a subagent definition.
func CheckSubagentBytes(name string, data []byte) (string, SubagentHeader, error) {
	if !utf8.Valid(data) {
		return "", SubagentHeader{}, &userError{msg: "It isn't UTF-8 text, so Mixtape can't show or edit it."}
	}
	text := string(data)
	header, err := CheckSubagent(name, text)
	if err != nil {
		return "", SubagentHeader{}, err
	}
	return text, header, nil
}

// SubagentTemplate generates the starter Markdown text for a new subagent.
func SubagentTemplate(name, description string) string {
	quoted, err := json.Marshal(description)
	if err != nil {
		quoted = []byte(`""`)
	}
	return fmt.Sprintf(
		"---\nname: %s\ndescription: %s\n---\n\nYou are %s. Say what this subagent does, step by step, and what it reports back.\n",
		name, string(quoted), name,
	)
}

// StoredSubagent describes one file in <knowledge>/agents/.
type StoredSubagent struct {
	Name    string
	File    string
	Header  *SubagentHeader
	Body    string
	Problem *string
}

func openSubagentsStoreRoot(knowledge string) (*safefs.Root, bool) {
	root, err := safefs.OpenRoot(knowledge)
	if err != nil {
		return nil, false
	}
	info, err := root.Lstat(SubagentsDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		closeQuiet(root)
		return nil, false
	}
	sub, err := root.OpenRoot(SubagentsDir)
	closeQuiet(root)
	if err != nil {
		return nil, false
	}
	return sub, true
}

func readSubagentInDir(dir *safefs.Root, file string) ([]byte, error) {
	info, err := dir.Lstat(file)
	if err != nil {
		return nil, errors.New("it is missing")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("it is a link, so machines skip it")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("it isn't a regular file")
	}
	if info.Size() > MaxSubagentBytes {
		return nil, fmt.Errorf("it is over %d KB", MaxSubagentBytes/1024)
	}
	data, err := dir.ReadFileCapped(file, MaxSubagentBytes)
	if err != nil {
		if errors.Is(err, safefs.ErrTooLarge) {
			return nil, fmt.Errorf("it is over %d KB", MaxSubagentBytes/1024)
		}
		return nil, err
	}
	return data, nil
}

// ListSubagents lists every *.md definition in <knowledge>/agents/, reporting
// symlinks and invalid files with Problem instead of hiding them.
func ListSubagents(knowledge string) []StoredSubagent {
	dir, ok := openSubagentsStoreRoot(knowledge)
	if !ok {
		return nil
	}
	defer closeQuiet(dir)

	f, err := dir.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return nil
	}
	entries, err := f.ReadDir(-1)
	closeQuiet(f)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if len(names) >= maxSubagentListed {
			break
		}
		n := e.Name()
		if !strings.HasPrefix(n, ".") && strings.HasSuffix(n, ".md") {
			names = append(names, n)
		}
	}
	slices.Sort(names)

	out := make([]StoredSubagent, 0, len(names))
	for _, file := range names {
		name := strings.TrimSuffix(file, ".md")
		item := StoredSubagent{
			Name: name,
			File: SubagentsDir + "/" + file,
		}
		raw, rErr := readSubagentInDir(dir, file)
		if rErr != nil {
			msg := rErr.Error()
			item.Problem = &msg
			out = append(out, item)
			continue
		}
		text, header, cErr := CheckSubagentBytes(name, raw)
		if cErr != nil {
			msg := cErr.Error()
			item.Problem = &msg
			out = append(out, item)
			continue
		}
		_, _, body, splitErr := catalog.SplitFrontmatter(text)
		if splitErr != nil {
			msg := splitErr.Error()
			item.Problem = &msg
			out = append(out, item)
			continue
		}
		item.Body = body
		item.Header = &header
		out = append(out, item)
	}
	return out
}

// ReadSubagent reads one subagent's UTF-8 text from <knowledge>/agents/<name>.md.
func ReadSubagent(knowledge string, name kernel.Slug) (string, error) {
	dir, ok := openSubagentsStoreRoot(knowledge)
	if !ok {
		return "", &userError{msg: "There's no agents folder."}
	}
	defer closeQuiet(dir)

	data, err := readSubagentInDir(dir, string(name)+".md")
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", errors.New("it isn't UTF-8 text")
	}
	return string(data), nil
}

// SubagentExists reports whether <knowledge>/agents/<name>.md exists (file or symlink).
func SubagentExists(knowledge string, name kernel.Slug) bool {
	_, err := os.Lstat(filepath.Join(knowledge, filepath.FromSlash(SubagentRel(name))))
	return err == nil
}

// SubagentStateKind classifies how an outside subagent compares with the store.
type SubagentStateKind uint8

const (
	// SubagentStateNew means no subagent of that name exists in the store.
	SubagentStateNew SubagentStateKind = iota + 1
	// SubagentStateSame means the store already holds identical content.
	SubagentStateSame
	// SubagentStateDiffers means the store holds different content under that name.
	SubagentStateDiffers
	// SubagentStateBlocked means the file cannot be imported as-is.
	SubagentStateBlocked
)

// SubagentState holds a SubagentStateKind and optional block reason.
type SubagentState struct {
	Kind   SubagentStateKind
	Reason string
}

// OutsideAgent describes a subagent file found in an agent's own folder outside Mixtape.
type OutsideAgent struct {
	Key         string
	Name        string
	Shown       string
	Home        string
	Path        string
	Kind        kernel.HarnessKind
	Format      harness.DefFormat
	Description string
	HasSecret   bool
	State       SubagentState
	Kept        bool
}

func checkNoSymlinksUnderAnchor(anchor, target string, expectDir bool) (bool, error) {
	rel, err := filepath.Rel(anchor, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return false, fmt.Errorf("%s escapes %s", target, anchor)
	}
	cur := anchor
	info, err := os.Lstat(cur)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%s is a symlink", cur)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s is not a directory", cur)
	}
	if rel == "." {
		return true, nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return false, fmt.Errorf("%s contains parent traversal", target)
		}
		cur = filepath.Join(cur, seg)
		cinfo, cErr := os.Lstat(cur)
		if cErr != nil {
			if errors.Is(cErr, os.ErrNotExist) {
				return false, nil
			}
			return false, cErr
		}
		if cinfo.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("%s is a symlink", cur)
		}
		isLast := i == len(parts)-1
		if !isLast {
			if !cinfo.IsDir() {
				return false, fmt.Errorf("%s is not a directory", cur)
			}
		} else if expectDir && !cinfo.IsDir() {
			return false, fmt.Errorf("%s is not a directory", cur)
		} else if !expectDir && !cinfo.Mode().IsRegular() {
			return false, fmt.Errorf("%s is not a regular file", cur)
		}
	}
	return true, nil
}

func readHomeSubagentFile(home, path string) ([]byte, error) {
	ok, err := checkNoSymlinksUnderAnchor(home, path, false)
	if err != nil {
		if strings.Contains(err.Error(), "symlink") {
			return nil, errors.New("it is a link, so Mixtape doesn't read it")
		}
		return nil, errors.New("it isn't a regular file")
	}
	if !ok {
		return nil, errors.New("it is gone")
	}
	data, rErr := safefs.ReadBoundedRegular(path, MaxSubagentBytes)
	if rErr != nil {
		if errors.Is(rErr, safefs.ErrTooLarge) {
			return nil, fmt.Errorf("it is over %d KB", MaxSubagentBytes/1024)
		}
		if errors.Is(rErr, os.ErrNotExist) {
			return nil, errors.New("it is gone")
		}
		if errors.Is(rErr, safefs.ErrSymlink) {
			return nil, errors.New("it is a link, so Mixtape doesn't read it")
		}
		return nil, rErr
	}
	return data, nil
}

func subagentFormatExt(f harness.DefFormat) string {
	switch f {
	case harness.DefFormatCodex:
		return "toml"
	case harness.DefFormatClaude, harness.DefFormatOpenCode:
		return "md"
	}
	return "md"
}

func capitalizeFirst(s string) string {
	if s == "" {
		return ""
	}
	r, size := utf8.DecodeRuneInString(s)
	return strings.ToUpper(string(r)) + s[size:]
}

func parseOutsideSubagentBytes(format harness.DefFormat, name string, data []byte) (storeText string, header SubagentHeader, hasSecret bool, err error) {
	if !utf8.Valid(data) {
		return "", SubagentHeader{}, false, &userError{msg: "It isn't UTF-8 text, so Mixtape can't show or edit it."}
	}
	raw := string(data)
	if strings.ContainsRune(raw, 0) {
		return "", SubagentHeader{}, false, &userError{msg: "The text holds a NUL character; subagents are plain text."}
	}
	if _, found := secret.FirstLine(raw); found {
		return "", SubagentHeader{}, true, errors.New(secretBlockedMsg)
	}
	switch format {
	case harness.DefFormatClaude:
		storeText = raw
	case harness.DefFormatOpenCode, harness.DefFormatCodex:
		converted, cErr := harness.ToStore(harness.DefKindAgent, format, name, raw)
		if cErr != nil {
			return "", SubagentHeader{}, false, errors.New(capitalizeFirst(cErr.Error()))
		}
		storeText = converted
	}
	if _, found := secret.FirstLine(storeText); found {
		return "", SubagentHeader{}, true, errors.New(secretBlockedMsg)
	}
	header, cErr := CheckSubagent(name, storeText)
	if cErr != nil {
		return "", SubagentHeader{}, false, cErr
	}
	return storeText, header, false, nil
}

// OutsideSubagents scans regular subagent files across all subagent-capable
// harness folders on the hub's own machine.
func OutsideSubagents(home, knowledge string, keep catalog.Keep) []OutsideAgent {
	return OutsideSubagentsForMachine(home, knowledge, keep, "")
}

// OutsideSubagentsForMachine is OutsideSubagents scoped to machine (when non-empty,
// only machine-qualified [keep] keys apply).
func OutsideSubagentsForMachine(home, knowledge string, keep catalog.Keep, machine string) []OutsideAgent {
	var out []OutsideAgent
	seenDirs := make(map[string]struct{})
	for _, layout := range harness.Layouts() {
		for _, dirRel := range layout.AgentDirs {
			if _, dup := seenDirs[dirRel]; dup {
				continue
			}
			seenDirs[dirRel] = struct{}{}
			format, okFmt := harness.AgentFormat(dirRel)
			if !okFmt {
				continue
			}
			suffix := "." + subagentFormatExt(format)
			dir := filepath.Join(home, filepath.FromSlash(dirRel))
			okDir, err := checkNoSymlinksUnderAnchor(home, dir, true)
			if err != nil || !okDir {
				continue
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			type filePair struct {
				name string
				path string
			}
			var files []filePair
			for i, e := range entries {
				if i >= maxSubagentListed {
					break
				}
				n := e.Name()
				if strings.HasPrefix(n, ".") {
					continue
				}
				stem, hasSuf := strings.CutSuffix(n, suffix)
				if !hasSuf || stem == "" {
					continue
				}
				p := filepath.Join(dir, n)
				if _, isReg := isRegularNoSymlink(p); !isReg {
					continue
				}
				files = append(files, filePair{name: n, path: p})
			}
			slices.SortFunc(files, func(a, b filePair) int {
				return strings.Compare(a.name, b.name)
			})
			for _, fp := range files {
				name := strings.TrimSuffix(fp.name, suffix)
				shown := fmt.Sprintf("~/%s/%s", dirRel, fp.name)
				state, desc, hasSec := inspectOutsideSubagent(home, knowledge, format, name, fp.path)
				var kept bool
				if machine != "" {
					kept = keep.KeepsRemote(catalog.KeepSubagent, machine, shown)
				} else {
					kept = keep.Keeps(catalog.KeepSubagent, shown) || keep.Keeps(catalog.KeepAgent, shown)
				}
				out = append(out, OutsideAgent{
					Key:         catalog.KeepKey(catalog.KeepSubagent, shown),
					Name:        name,
					Shown:       shown,
					Home:        home,
					Path:        fp.path,
					Kind:        harnessKindToKernel(layout.Kind),
					Format:      format,
					Description: desc,
					HasSecret:   hasSec,
					State:       state,
					Kept:        kept,
				})
			}
		}
	}
	return out
}

func inspectOutsideSubagent(home, knowledge string, format harness.DefFormat, name, path string) (SubagentState, string, bool) {
	slug, err := kernel.NewSlug(name)
	if err != nil {
		return SubagentState{Kind: SubagentStateBlocked, Reason: "Its name isn't lowercase-with-hyphens; rename it first"}, "", false
	}
	data, rErr := readHomeSubagentFile(home, path)
	if rErr != nil {
		return SubagentState{Kind: SubagentStateBlocked, Reason: rErr.Error()}, "", false
	}
	theirs, header, hasSec, pErr := parseOutsideSubagentBytes(format, name, data)
	if pErr != nil {
		return SubagentState{Kind: SubagentStateBlocked, Reason: pErr.Error()}, "", hasSec
	}
	if !SubagentExists(knowledge, slug) {
		return SubagentState{Kind: SubagentStateNew}, header.Description, false
	}
	ours, rdErr := ReadSubagent(knowledge, slug)
	if rdErr == nil {
		if ours == theirs {
			return SubagentState{Kind: SubagentStateSame}, header.Description, false
		}
		if format != harness.DefFormatClaude {
			if def, pDefErr := harness.ParseDefinition(ours); pDefErr == nil {
				rendered := harness.RenderDefinition(harness.DefKindAgent, format, name, def)
				if rendered.Kind == harness.RenderedFile && string(rendered.Bytes) == string(data) {
					return SubagentState{Kind: SubagentStateSame}, header.Description, false
				}
			}
		}
	}
	return SubagentState{Kind: SubagentStateDiffers}, header.Description, false
}

// OutsideSubagentText re-reads and validates an OutsideAgent's canonical store
// markdown text through symlink-refusing bounded helpers.
func OutsideSubagentText(item OutsideAgent) (string, error) {
	data, err := readHomeSubagentFile(item.Home, item.Path)
	if err != nil {
		return "", &userError{msg: fmt.Sprintf("%s: %s.", item.Shown, err)}
	}
	text, _, _, pErr := parseOutsideSubagentBytes(item.Format, item.Name, data)
	if pErr != nil {
		return "", fmt.Errorf("%s: %w", item.Shown, pErr)
	}
	return text, nil
}
