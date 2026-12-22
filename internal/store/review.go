package store

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/git"
)

const (
	reviewShowMax uint64 = 128 * 1024
)

// Review summarizes everything that changed between an optional previous Manifest
// and the next Manifest before sending an update.
type Review struct {
	Hooks   []HookChange
	MCP     []MCPChange
	Keys    []KeyChange
	Builds  []BuildChange
	Flagged []FlaggedFile
	Others  Others
}

// NeedsLook reports whether the update changes anything that executes code, alters
// trust/keys/builds, or triggered content-scanner flags.
func (r Review) NeedsLook() bool {
	return len(r.Hooks) > 0 || len(r.MCP) > 0 || len(r.Keys) > 0 || len(r.Builds) > 0 || len(r.Flagged) > 0
}

// HookFile is one new file shown in a HookChange preview.
type HookFile struct {
	Name string
	Text string
	Note string
}

// DiffLine is one formatted diff line ("file", "hunk", "add", "del", "ctx").
type DiffLine struct {
	Class string
	Text  string
}

// HookChange describes a new, modified, or unreadable hook or frontmatter hook in an update.
type HookChange struct {
	Name  string
	Place string
	New   bool
	When  string
	Link  string
	Files []HookFile
	Diff  []DiffLine
}

// KeyChange describes an added or removed owner signing key.
type KeyChange struct {
	Kind string // "added" or "removed"
	Text string
}

// BuildChange describes an added, updated, or removed pinned mxtp client build.
type BuildChange struct {
	Target string
	OldSHA string
	NewSHA string
}

// Text formats a BuildChange into a concise human-readable summary.
func (b BuildChange) Text() string {
	short := func(s string) string {
		if len(s) > 12 {
			return s[:12]
		}
		return s
	}
	switch {
	case b.OldSHA == "" && b.NewSHA != "":
		return fmt.Sprintf("New build %s", short(b.NewSHA))
	case b.OldSHA != "" && b.NewSHA == "":
		return fmt.Sprintf("No build named (was %s); machines keep theirs", short(b.OldSHA))
	default:
		return fmt.Sprintf("New build %s (was %s)", short(b.NewSHA), short(b.OldSHA))
	}
}

// FlaggedFile records scanner findings on a changed skill, note, instruction, or subagent.
type FlaggedFile struct {
	Source kernel.SourceID
	Path   string
	Flags  []scan.Flag
}

// ActedKind classifies non-executing files agents act on.
type ActedKind int

const (
	// ActedSkill is a changed skill folder.
	ActedSkill ActedKind = iota + 1
	// ActedNote is a changed memory note.
	ActedNote
	// ActedInstructions is a changed instruction file.
	ActedInstructions
	// ActedSubagent is a changed subagent definition.
	ActedSubagent
	// ActedWorkspace is a changed external agent workspace Markdown document.
	ActedWorkspace
)

// ActedItem identifies one non-executing item changed in an update.
type ActedItem struct {
	Kind ActedKind
	Name string
}

// Others aggregates non-executing changes (skills, notes, instructions, subagents).
type Others struct {
	Items   map[ActedItem]struct{}
	Outside bool
}

// Add records one ActedItem into o.
func (o *Others) Add(item ActedItem) {
	if o.Items == nil {
		o.Items = make(map[ActedItem]struct{})
	}
	o.Items[item] = struct{}{}
}

// Line returns the full sentence describing what non-executing items changed, or "" if none.
func (o Others) Line() string {
	parts := o.countParts()
	if len(parts) == 0 {
		return ""
	}
	joined := joinEnglish(parts)
	if o.Outside {
		return joined + " changed outside Mixtape"
	}
	return joined + " changed since the last update"
}

// Summary returns the concise one-line summary shown next to the publish tap.
func (o Others) Summary() string {
	if len(o.Items) == 0 {
		return ""
	}
	var notes, skills, subagents, workspaces int
	var instrs []string
	for it := range o.Items {
		switch it.Kind {
		case ActedNote:
			notes++
		case ActedSkill:
			skills++
		case ActedInstructions:
			instrs = append(instrs, it.Name)
		case ActedSubagent:
			subagents++
		case ActedWorkspace:
			workspaces++
		}
	}
	sort.Strings(instrs)
	var parts []string
	if len(instrs) == 1 {
		parts = append(parts, instrs[0])
	} else if len(instrs) > 1 {
		parts = append(parts, pluralCount(len(instrs), "instruction file", "instruction files"))
	}
	if notes > 0 {
		parts = append(parts, pluralCount(notes, "note", "notes"))
	}
	if skills > 0 {
		parts = append(parts, pluralCount(skills, "skill", "skills"))
	}
	if subagents > 0 {
		parts = append(parts, pluralCount(subagents, "subagent file", "subagent files"))
	}
	if workspaces > 0 {
		parts = append(parts, pluralCount(workspaces, "workspace file", "workspace files"))
	}
	return joinEnglish(parts) + " changed"
}

// Names returns sorted human-readable names of all non-executing items changed.
func (o Others) Names() []string {
	var out []string
	for it := range o.Items {
		switch it.Kind {
		case ActedSkill:
			out = append(out, it.Name+" (skill)")
		case ActedNote, ActedInstructions, ActedWorkspace:
			out = append(out, it.Name)
		case ActedSubagent:
			out = append(out, "agents/"+it.Name+".md")
		}
	}
	sort.Strings(out)
	return out
}

func (o Others) countParts() []string {
	var notes, skills, instrs, subagents, workspaces int
	for it := range o.Items {
		switch it.Kind {
		case ActedNote:
			notes++
		case ActedSkill:
			skills++
		case ActedInstructions:
			instrs++
		case ActedSubagent:
			subagents++
		case ActedWorkspace:
			workspaces++
		}
	}
	var parts []string
	if notes > 0 {
		parts = append(parts, pluralCount(notes, "note", "notes"))
	}
	if skills > 0 {
		parts = append(parts, pluralCount(skills, "skill", "skills"))
	}
	if instrs > 0 {
		parts = append(parts, pluralCount(instrs, "instruction file", "instruction files"))
	}
	if subagents > 0 {
		parts = append(parts, pluralCount(subagents, "subagent file", "subagent files"))
	}
	if workspaces > 0 {
		parts = append(parts, pluralCount(workspaces, "workspace file", "workspace files"))
	}
	return parts
}

func pluralCount(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func joinEnglish(parts []string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	case 2:
		return parts[0] + " and " + parts[1]
	default:
		return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
	}
}

// ReviewUpdate inspects the diff between previous (optional) and next Manifest across
// all pinned source repositories, MCP config, owner keys, and client builds.
func ReviewUpdate(srcs Sources, previous *catalog.Manifest, next catalog.Manifest) Review {
	var rev Review
	if previous != nil {
		rev.Builds = reviewBuildChanges(*previous, next)
		rev.Keys = reviewKeyChanges(*previous, next)
	}

	prevBySource := make(map[string]catalog.Source)
	if previous != nil {
		for _, s := range previous.Sources {
			prevBySource[sourceIDKey(s.ID)] = s
		}
	}

	for _, src := range next.Sources {
		repoPath := repoPathForSource(srcs, src.ID)
		if repoPath == "" {
			continue
		}
		var baseCommit string
		if prev, ok := prevBySource[sourceIDKey(src.ID)]; ok {
			baseCommit = prev.Commit.String()
		}
		headCommit := src.Commit.String()
		if baseCommit != "" && baseCommit == headCommit {
			continue
		}

		repo, err := git.Open(repoPath)
		if err != nil {
			rev.Hooks = append(rev.Hooks, unreadableRepoChange(src.ID))
			continue
		}
		reviewSourceRepo(repo, src.ID, baseCommit, headCommit, &rev)
		if cerr := repo.Close(); cerr != nil {
			// Best-effort close on read-only repo handle.
			continue
		}
	}
	return rev
}

func sourceIDKey(id kernel.SourceID) string {
	return id.Key()
}

func repoPathForSource(srcs Sources, id kernel.SourceID) string {
	switch v := id.Variant().(type) {
	case kernel.KnowledgeSource:
		return srcs.Knowledge
	case kernel.PublicSkillsSource:
		return srcs.PublicSkills
	case kernel.ProjectSource:
		for _, p := range srcs.Projects {
			if p.Name == v.Name {
				return p.Root
			}
		}
		return ""
	default:
		return ""
	}
}

func unreadableRepoChange(id kernel.SourceID) HookChange {
	return HookChange{
		Name:  sourceIDKey(id),
		Place: "repository",
		Link:  "Couldn't read what this update changes.",
	}
}

func reviewBuildChanges(before, after catalog.Manifest) []BuildChange {
	targets := make(map[string]struct{})
	for t := range before.ClientBuilds {
		targets[t] = struct{}{}
	}
	for t := range after.ClientBuilds {
		targets[t] = struct{}{}
	}
	sorted := sortedKeys(targets)
	var out []BuildChange
	for _, t := range sorted {
		oldB, hasOld := before.ClientBuilds[t]
		newB, hasNew := after.ClientBuilds[t]
		var oldSHA, newSHA string
		if hasOld {
			oldSHA = oldB.SHA256
		}
		if hasNew {
			newSHA = newB.SHA256
		}
		if oldSHA == newSHA {
			continue
		}
		out = append(out, BuildChange{
			Target: t,
			OldSHA: oldSHA,
			NewSHA: newSHA,
		})
	}
	return out
}

func reviewKeyChanges(before, after catalog.Manifest) []KeyChange {
	beforeSet := make(map[string]struct{}, len(before.OwnerKeys))
	for _, k := range before.OwnerKeys {
		beforeSet[k.PublicKey] = struct{}{}
	}
	afterSet := make(map[string]struct{}, len(after.OwnerKeys))
	for _, k := range after.OwnerKeys {
		afterSet[k.PublicKey] = struct{}{}
	}
	var out []KeyChange
	for _, k := range after.OwnerKeys {
		if _, existed := beforeSet[k.PublicKey]; !existed {
			out = append(out, KeyChange{
				Kind: "added",
				Text: "Added owner key " + shortKeyLabel(k.PublicKey),
			})
		}
	}
	for _, k := range before.OwnerKeys {
		if _, stays := afterSet[k.PublicKey]; !stays {
			out = append(out, KeyChange{
				Kind: "removed",
				Text: "Removed owner key " + shortKeyLabel(k.PublicKey),
			})
		}
	}
	return out
}

func shortKeyLabel(pub string) string {
	if len(pub) > 16 {
		return pub[:16]
	}
	return pub
}

func reviewSourceRepo(repo *git.Repo, id kernel.SourceID, base, head string, rev *Review) {
	if !repo.HasCommit(head) {
		rev.Hooks = append(rev.Hooks, unreadableRepoChange(id))
		return
	}

	var changedPaths []string
	if base == "" {
		paths, err := repo.PathsInCommit(head)
		if err != nil {
			rev.Hooks = append(rev.Hooks, unreadableRepoChange(id))
			return
		}
		changedPaths = paths
	} else {
		if !repo.HasCommit(base) {
			rev.Hooks = append(rev.Hooks, unreadableRepoChange(id))
			return
		}
		cp, err := repo.ChangedPaths(base, head)
		if err != nil {
			rev.Hooks = append(rev.Hooks, unreadableRepoChange(id))
			return
		}
		for _, c := range cp {
			changedPaths = append(changedPaths, c.Path)
		}
		// Check whether any commits between base and head came from outside Mixtape.
		if commits, err := repo.CommitsBetween(base, head); err == nil {
			for _, ci := range commits {
				if !HubSubject(ci.Subject) {
					rev.Others.Outside = true
					break
				}
			}
		}
	}

	seenHooks := make(map[string]struct{})
	mcpChanged := false
	for _, p := range changedPaths {
		if _, isKnowledge := id.Variant().(kernel.KnowledgeSource); isKnowledge && p == catalog.MCPFile {
			mcpChanged = true
			continue
		}
		cls := ClassifyReviewPath(id, p)
		switch cls.Category {
		case ReviewCatHook:
			if _, dup := seenHooks[cls.Name]; !dup {
				seenHooks[cls.Name] = struct{}{}
				if hc, ok := buildHookChange(repo, base, head, cls.Name); ok {
					rev.Hooks = append(rev.Hooks, hc)
				}
			}
		case ReviewCatHooksFolder:
			rev.Hooks = append(rev.Hooks, HookChange{
				Name:  "hooks",
				Place: "hooks folder",
				Link:  "The hooks folder entry changed.",
			})
		case ReviewCatActed:
			rev.Others.Add(cls.Acted)
			scanChangedFile(repo, id, head, p, rev)
			if cls.Acted.Kind != ActedWorkspace && (cls.Acted.Kind == ActedSubagent || strings.HasSuffix(p, "/SKILL.md") || p == "SKILL.md") {
				if hc, ok := frontmatterHookChange(repo, base, head, p, cls.Acted.Name); ok {
					rev.Hooks = append(rev.Hooks, hc)
				}
			}
		case ReviewCatOther:
			// Metadata/config paths are not listed in hooks or acted-on changes.
		}
	}

	if mcpChanged {
		var oldText, newText string
		if base != "" {
			if data, ok, err := repo.FileAt(base, catalog.MCPFile, reviewShowMax); err == nil && ok {
				oldText = string(data)
			}
		}
		if data, ok, err := repo.FileAt(head, catalog.MCPFile, reviewShowMax); err == nil && ok {
			newText = string(data)
		}
		rev.MCP = append(rev.MCP, ReviewMCPChanges(oldText, newText)...)
	}
}

// HubSubject reports whether a git commit subject was authored by Mixtape Hub.
func HubSubject(subject string) bool {
	return strings.HasSuffix(subject, " in Mixtape") || strings.HasSuffix(subject, " into Mixtape")
}

// ReviewCategory classifies a changed path inside a pinned repository.
type ReviewCategory int

const (
	// ReviewCatOther is config/metadata not shown in code/acted lists.
	ReviewCatOther ReviewCategory = iota
	// ReviewCatHook is a hook folder under hooks/<name>.
	ReviewCatHook
	// ReviewCatHooksFolder is the hooks/ root entry itself.
	ReviewCatHooksFolder
	// ReviewCatActed is a skill, memory note, instruction file, or subagent.
	ReviewCatActed
)

// ClassifiedPath is the classification result of ClassifyReviewPath.
type ClassifiedPath struct {
	Category ReviewCategory
	Name     string
	Acted    ActedItem
}

// ClassifyReviewPath sorts a repository-relative path into running hooks vs acted-on files vs other.
func ClassifyReviewPath(id kernel.SourceID, path string) ClassifiedPath {
	switch id.Variant().(type) {
	case kernel.KnowledgeSource:
		if path == "hooks" {
			return ClassifiedPath{Category: ReviewCatHooksFolder}
		}
		if strings.HasPrefix(path, "hooks/") {
			rest := strings.TrimPrefix(path, "hooks/")
			name := rest
			if idx := strings.IndexByte(rest, '/'); idx >= 0 {
				name = rest[:idx]
			}
			return ClassifiedPath{Category: ReviewCatHook, Name: name}
		}
		if strings.HasPrefix(path, "skills/") {
			rest := strings.TrimPrefix(path, "skills/")
			if idx := strings.IndexByte(rest, '/'); idx > 0 {
				return ClassifiedPath{
					Category: ReviewCatActed,
					Acted:    ActedItem{Kind: ActedSkill, Name: rest[:idx]},
				}
			}
		}
		if strings.HasPrefix(path, "memory/") {
			return ClassifiedPath{
				Category: ReviewCatActed,
				Acted:    ActedItem{Kind: ActedNote, Name: path},
			}
		}
		if strings.HasPrefix(path, "agents/") && strings.HasSuffix(path, ".md") {
			name := strings.TrimSuffix(strings.TrimPrefix(path, "agents/"), ".md")
			return ClassifiedPath{
				Category: ReviewCatActed,
				Acted:    ActedItem{Kind: ActedSubagent, Name: name},
			}
		}
		if path == "AGENTS.md" || path == "CLAUDE.md" {
			return ClassifiedPath{
				Category: ReviewCatActed,
				Acted:    ActedItem{Kind: ActedInstructions, Name: path},
			}
		}
		if rest, ok := strings.CutPrefix(path, "workspaces/"); ok {
			if slug, sub, hasSub := strings.Cut(rest, "/"); hasSub && sub != "" {
				if _, slugErr := kernel.NewSlug(slug); slugErr == nil {
					if sub == "workspace.toml" {
						return ClassifiedPath{Category: ReviewCatOther}
					}
					if strings.HasSuffix(sub, ".md") {
						return ClassifiedPath{
							Category: ReviewCatActed,
							Acted:    ActedItem{Kind: ActedWorkspace, Name: path},
						}
					}
				}
			}
			return ClassifiedPath{Category: ReviewCatOther}
		}
		return ClassifiedPath{Category: ReviewCatOther}

	case kernel.PublicSkillsSource:
		if idx := strings.IndexByte(path, '/'); idx > 0 {
			return ClassifiedPath{
				Category: ReviewCatActed,
				Acted:    ActedItem{Kind: ActedSkill, Name: path[:idx]},
			}
		}
		return ClassifiedPath{Category: ReviewCatOther}

	case kernel.ProjectSource:
		if strings.HasPrefix(path, "skills/") || strings.HasPrefix(path, ".agents/skills/") || strings.HasPrefix(path, ".claude/skills/") {
			parts := strings.Split(path, "/")
			for i, p := range parts {
				if p == "skills" && i+1 < len(parts) {
					return ClassifiedPath{
						Category: ReviewCatActed,
						Acted:    ActedItem{Kind: ActedSkill, Name: parts[i+1]},
					}
				}
			}
		}
		if path == "AGENTS.md" || path == "CLAUDE.md" {
			return ClassifiedPath{
				Category: ReviewCatActed,
				Acted:    ActedItem{Kind: ActedInstructions, Name: path},
			}
		}
		if rest, ok := strings.CutPrefix(path, "workspaces/"); ok {
			if slug, sub, hasSub := strings.Cut(rest, "/"); hasSub && sub != "" {
				if _, slugErr := kernel.NewSlug(slug); slugErr == nil {
					if sub == "workspace.toml" {
						return ClassifiedPath{Category: ReviewCatOther}
					}
					if strings.HasSuffix(sub, ".md") {
						return ClassifiedPath{
							Category: ReviewCatActed,
							Acted:    ActedItem{Kind: ActedWorkspace, Name: path},
						}
					}
				}
			}
			return ClassifiedPath{Category: ReviewCatOther}
		}
		return ClassifiedPath{Category: ReviewCatOther}
	}
	return ClassifiedPath{Category: ReviewCatOther}
}

func scanChangedFile(repo *git.Repo, id kernel.SourceID, head, rel string, rev *Review) {
	data, ok, err := repo.FileAt(head, rel, uint64(scan.MaxScanBytes)+1)
	if err != nil || !ok {
		return
	}
	if len(data) > scan.MaxScanBytes {
		rev.Flagged = append(rev.Flagged, FlaggedFile{
			Source: id,
			Path:   rel,
			Flags:  []scan.Flag{scan.NotScanned("file exceeds scanner size limit")},
		})
		return
	}
	if !utf8.Valid(data) {
		return
	}
	flags := scan.Scan(string(data), scan.FormatOf(rel))
	if len(flags) > 0 {
		rev.Flagged = append(rev.Flagged, FlaggedFile{
			Source: id,
			Path:   rel,
			Flags:  flags,
		})
	}
}

func buildHookChange(repo *git.Repo, base, head, name string) (HookChange, bool) {
	dir := "hooks/" + name
	change := HookChange{
		Name:  name,
		Place: dir,
	}
	if data, ok, err := repo.FileAt(head, dir+"/hook.toml", reviewShowMax); err == nil && ok {
		if m, err := ParseHookManifest(string(data)); err == nil {
			change.When = WhenEvent(m.Event, m.Matcher)
		}
	}

	if base == "" {
		change.New = true
		entries, err := repo.TreeEntries(head, dir)
		if err != nil {
			change.Link = "Couldn't read hook files."
			return change, true
		}
		for _, e := range entries {
			if e.Mode == "120000" {
				change.Link = "Contains a symlink."
				continue
			}
			data, ok, err := repo.FileAt(head, e.Path, reviewShowMax)
			if err != nil || !ok {
				continue
			}
			relName := strings.TrimPrefix(e.Path, dir+"/")
			if utf8.Valid(data) {
				change.Files = append(change.Files, HookFile{
					Name: relName,
					Text: Escaped(string(data)),
				})
			} else {
				change.Files = append(change.Files, HookFile{
					Name: relName,
					Note: "Binary file",
				})
			}
		}
		return change, true
	}

	// Existing base commit: compute diff for hooks/<name>.
	if oldEntries, err := repo.TreeEntries(base, dir); err == nil && len(oldEntries) == 0 {
		change.New = true
	}
	diffText, err := repo.Diff(base, head, dir)
	if err != nil {
		change.Link = "Couldn't read what this update changes."
		return change, true
	}
	change.Diff = ParseDiff(diffText, dir)
	return change, true
}

func frontmatterHookChange(repo *git.Repo, base, head, path, name string) (HookChange, bool) {
	readFM := func(commit string) (string, bool) {
		if commit == "" {
			return "", false
		}
		data, ok, err := repo.FileAt(commit, path, reviewShowMax)
		if err != nil || !ok || !utf8.Valid(data) {
			return "", false
		}
		return FrontmatterHooks(string(data))
	}
	now, hasNow := readFM(head)
	if !hasNow {
		return HookChange{}, false
	}
	before, hasBefore := readFM(base)
	if hasBefore && before == now {
		return HookChange{}, false
	}
	file := filepath.Base(path)
	change := HookChange{
		Name:  name,
		Place: "in the subagent " + name,
		New:   !hasBefore,
		When:  "While the subagent is in use",
	}
	if !hasBefore {
		change.Files = []HookFile{{Name: file, Text: Escaped(now)}}
	} else {
		change.Diff = append(change.Diff, DiffLine{Class: "file", Text: file})
		change.Diff = append(change.Diff, LineDiff(before, now)...)
	}
	return change, true
}

// WhenEvent describes when a Mixtape hook event fires.
func WhenEvent(ev catalog.HookEvent, matcher *string) string {
	var base string
	switch ev {
	case catalog.HookSessionStart:
		base = "When a session starts"
	case catalog.HookUserPrompt:
		base = "When you send a prompt"
	case catalog.HookPreToolUse:
		base = "Before a tool runs"
	case catalog.HookPostToolUse:
		base = "After a tool runs"
	case catalog.HookStop:
		base = "When a response finishes"
	default:
		base = string(ev)
	}
	if matcher != nil && strings.TrimSpace(*matcher) != "" {
		return base + " (" + *matcher + ")"
	}
	return base
}

// FrontmatterHooks extracts the raw `hooks:` block from YAML frontmatter if present.
func FrontmatterHooks(text string) (string, bool) {
	fm, hasFM, _, err := catalog.SplitFrontmatter(text)
	if err != nil || !hasFM {
		return "", false
	}
	lines := strings.Split(string(fm), "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		if strings.HasPrefix(trimmed, "hooks:") || strings.HasPrefix(trimmed, `"hooks":`) || strings.HasPrefix(trimmed, `'hooks':`) {
			end := i + 1
			for end < len(lines) {
				next := lines[end]
				if next != "" && !strings.HasPrefix(next, " ") && !strings.HasPrefix(next, "\t") {
					break
				}
				end++
			}
			block := strings.TrimRight(strings.Join(lines[i:end], "\n"), "\n")
			return block, true
		}
	}
	return "", false
}

// CarriedScripts lists filenames referenced via `"$(dirname "$0")/<file>"` in a shell wrapper.
func CarriedScripts(script string) []string {
	if !isShellScript(script) {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		parsed := catalog.ReadHookCommand(trimmed)
		for _, sc := range parsed.Scripts {
			if own, ok := sc.Path.(catalog.PathAtOwn); ok && own.File != "" {
				if _, dup := seen[own.File]; !dup {
					seen[own.File] = struct{}{}
					out = append(out, own.File)
				}
			}
		}
		for _, ref := range parsed.AlsoAt {
			if own, ok := ref.(catalog.PathAtOwn); ok && own.File != "" {
				if _, dup := seen[own.File]; !dup {
					seen[own.File] = struct{}{}
					out = append(out, own.File)
				}
			}
		}
	}
	return out
}

// NamesOutside lists home-relative or absolute paths referenced by a shell hook script.
func NamesOutside(script string) []string {
	if !isShellScript(script) {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		parsed := catalog.ReadHookCommand(trimmed)
		for _, shown := range parsed.Outside() {
			if _, dup := seen[shown]; !dup {
				seen[shown] = struct{}{}
				out = append(out, shown)
			}
		}
	}
	return out
}

func isShellScript(script string) bool {
	first, _, _ := strings.Cut(script, "\n")
	if !strings.HasPrefix(first, "#!") {
		return false
	}
	shebang := strings.ToLower(strings.TrimSpace(first[2:]))
	return strings.HasSuffix(shebang, "/sh") ||
		strings.HasSuffix(shebang, "/bash") ||
		strings.HasSuffix(shebang, "/zsh") ||
		strings.Contains(shebang, " sh") ||
		strings.Contains(shebang, " bash")
}

// LineDiff computes an LCS line-by-line diff between oldText and newText.
func LineDiff(oldText, newText string) []DiffLine {
	a := splitLinesNonEmpty(oldText)
	b := splitLinesNonEmpty(newText)
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var out []DiffLine
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			out = append(out, DiffLine{Class: "ctx", Text: " " + a[i]})
			i++
			j++
		case i < len(a) && (j == len(b) || lcs[i+1][j] >= lcs[i][j+1]):
			out = append(out, DiffLine{Class: "del", Text: "-" + a[i]})
			i++
		default:
			out = append(out, DiffLine{Class: "add", Text: "+" + b[j]})
			j++
		}
	}
	return out
}

func splitLinesNonEmpty(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// ParseDiff parses unified `git diff` output into structured DiffLine records relative to dir.
func ParseDiff(text, dir string) []DiffLine {
	var out []DiffLine
	var oldName string
	prefix := dir + "/"
	short := func(p string) string {
		p = strings.TrimPrefix(p, "a/")
		p = strings.TrimPrefix(p, "b/")
		p = strings.TrimPrefix(p, prefix)
		return p
	}
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "--- "):
			oldName = short(strings.TrimPrefix(line, "--- "))
		case strings.HasPrefix(line, "+++ "):
			p := strings.TrimPrefix(line, "+++ ")
			var label string
			switch {
			case p == "/dev/null":
				label = oldName + " · removed"
			case oldName == "/dev/null":
				label = short(p) + " · new"
			default:
				label = short(p)
			}
			out = append(out, DiffLine{Class: "file", Text: label})
		case strings.HasPrefix(line, "diff --git"),
			strings.HasPrefix(line, "index "),
			strings.HasPrefix(line, "new file mode"),
			strings.HasPrefix(line, "deleted file mode"),
			strings.HasPrefix(line, "old mode"),
			strings.HasPrefix(line, "new mode"),
			strings.HasPrefix(line, "similarity"):
			// Skip git metadata headers.
		case strings.HasPrefix(line, "Binary files"):
			out = append(out, DiffLine{
				Class: "hunk",
				Text:  "Not text, so the change can't be shown here.",
			})
		case strings.HasPrefix(line, "@@"):
			out = append(out, DiffLine{Class: "hunk", Text: line})
		default:
			class := "ctx"
			if strings.HasPrefix(line, "+") {
				class = "add"
			} else if strings.HasPrefix(line, "-") {
				class = "del"
			}
			out = append(out, DiffLine{Class: class, Text: Escaped(line)})
		}
	}
	return out
}

// Escaped replaces dangerous bidirectional override and invisible control runes with
// explicit visible `\u{...}` escapes so review previews cannot conceal code.
func Escaped(text string) string {
	var b strings.Builder
	for _, r := range text {
		if isDangerousReviewRune(r) {
			fmt.Fprintf(&b, `\u{%X}`, r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isDangerousReviewRune(r rune) bool {
	// Bidirectional control characters (Trojan Source) + C0 controls except \t, \n, \r.
	if (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F || r == 0x061C {
		return true
	}
	if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
		return true
	}
	return r == 0x7f
}

// Quoted wraps a string in quotes for display after escaping bidi/control characters.
func Quoted(text string) string {
	return fmt.Sprintf("%q", Escaped(text))
}
