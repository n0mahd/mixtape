package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/harness"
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
	Name        string
	Place       string
	New         bool
	When        string
	Link        string
	NotRunnable bool
	Files       []HookFile
	Diff        []DiffLine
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
	// ActedWorkspace is a changed external agent workspace file.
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

	if base != "" && !repo.HasCommit(base) {
		rev.Hooks = append(rev.Hooks, unreadableRepoChange(id))
		return
	}
	changed, err := repo.ChangedPaths(base, head)
	if err != nil {
		rev.Hooks = append(rev.Hooks, unreadableRepoChange(id))
		return
	}
	if base != "" {
		// Check whether any commits between base and head came from outside Mixtape.
		if commits, cErr := repo.CommitsBetween(base, head); cErr == nil {
			for _, ci := range commits {
				if !ci.ByHub && !HubSubject(ci.Subject) {
					rev.Others.Outside = true
					break
				}
			}
		}
	}

	seenHooks := make(map[string]struct{})
	seenStarting := make(map[string]string)  // skill name -> skill dir
	seenVariants := make(map[string]bool)    // variant name -> removed
	changedSkills := make(map[string]string) // skill name -> skill dir
	mcpChanged := false
	for _, c := range changed {
		p := c.Path
		if _, isKnowledge := id.Variant().(kernel.KnowledgeSource); isKnowledge && p == catalog.MCPFile {
			mcpChanged = true
			continue
		}
		cls := ClassifyReviewPath(id, p)
		switch cls.Category {
		case ReviewCatHook:
			if c.Change != git.ChangeDeleted {
				scanChangedFile(repo, id, head, p, rev)
			}
			if _, dup := seenHooks[cls.Name]; !dup {
				seenHooks[cls.Name] = struct{}{}
				if hc, ok := buildHookChange(repo, base, head, cls.Name); ok {
					rev.Hooks = append(rev.Hooks, hc)
				}
			}
		case ReviewCatHooksFolder:
			linkMsg := "The hooks folder entry changed."
			if mode, okMode, mErr := repo.ModeAt(head, "hooks"); mErr == nil && okMode && mode == "120000" {
				linkMsg = "The hooks folder is a link, so your machines will skip every hook."
			}
			rev.Hooks = append(rev.Hooks, HookChange{
				Name:  "hooks",
				Place: "hooks folder",
				New:   true,
				Link:  linkMsg,
			})
		case ReviewCatSkillStarts:
			if c.Change != git.ChangeDeleted {
				scanChangedFile(repo, id, head, p, rev)
			}
			if _, dup := seenStarting[cls.Name]; !dup {
				seenStarting[cls.Name] = skillDirForPath(id, cls.Name, p)
			}
		case ReviewCatCaseVariant:
			if _, dup := seenVariants[cls.Name]; !dup {
				seenVariants[cls.Name] = c.Change == git.ChangeDeleted
			} else if c.Change != git.ChangeDeleted {
				seenVariants[cls.Name] = false
			}
		case ReviewCatActed:
			rev.Others.Add(cls.Acted)
			if c.Change != git.ChangeDeleted {
				scanChangedFile(repo, id, head, p, rev)
			}
			switch cls.Acted.Kind {
			case ActedSkill:
				if _, dup := changedSkills[cls.Acted.Name]; !dup {
					changedSkills[cls.Acted.Name] = skillDirForPath(id, cls.Acted.Name, p)
				}
			case ActedSubagent:
				if hc, ok := frontmatterHookChange(repo, base, head, p, cls.Acted.Name); ok {
					rev.Hooks = append(rev.Hooks, hc)
				}
			case ActedNote, ActedInstructions, ActedWorkspace:
			}
		case ReviewCatOther:
			// Metadata/config paths are not listed in hooks or acted-on changes.
		}
	}

	if len(seenVariants) > 0 {
		vNames := make([]string, 0, len(seenVariants))
		for vn := range seenVariants {
			vNames = append(vNames, vn)
		}
		sort.Strings(vNames)
		for _, vn := range vNames {
			rev.Hooks = append(rev.Hooks, caseVariantHookChange(vn, seenVariants[vn]))
		}
	}

	if len(seenStarting) > 0 {
		sNames := make([]string, 0, len(seenStarting))
		for sn := range seenStarting {
			sNames = append(sNames, sn)
		}
		sort.Strings(sNames)
		for _, sn := range sNames {
			rev.Hooks = append(rev.Hooks, startingSkillChange(repo, base, head, seenStarting[sn], sn))
		}
	}

	if len(changedSkills) > 0 {
		skillNames := make([]string, 0, len(changedSkills))
		for sn := range changedSkills {
			skillNames = append(skillNames, sn)
		}
		sort.Strings(skillNames)
		for _, sn := range skillNames {
			if hc, ok := skillHookChange(repo, base, head, changedSkills[sn], sn); ok {
				rev.Hooks = append(rev.Hooks, hc)
			}
		}
	}

	if mcpChanged {
		var oldText, newText string
		var baseErr, headErr error
		if base != "" {
			var data []byte
			var ok bool
			data, ok, baseErr = repo.FileAt(base, catalog.MCPFile, maxMCPFileBytes)
			if baseErr == nil && ok {
				oldText = string(data)
			}
		}
		{
			var data []byte
			var ok bool
			data, ok, headErr = repo.FileAt(head, catalog.MCPFile, maxMCPFileBytes)
			if headErr == nil && ok {
				newText = string(data)
			}
		}
		if baseErr != nil || headErr != nil {
			errToReport := headErr
			if errToReport == nil {
				errToReport = baseErr
			}
			summary := "Couldn't read mcp.toml to review changes."
			if errors.Is(errToReport, git.ErrTooLarge) {
				summary = "mcp.toml is too large to review here."
			}
			rev.MCP = append(rev.MCP, MCPChange{
				Name:    catalog.MCPFile,
				Action:  "changed",
				Kind:    "unparsed",
				Summary: summary,
			})
		} else {
			rev.MCP = append(rev.MCP, ReviewMCPChanges(oldText, newText)...)
		}
	}
}

func skillDirForPath(id kernel.SourceID, name, path string) string {
	switch id.Variant().(type) {
	case kernel.KnowledgeSource:
		return "skills/" + name
	case kernel.PublicSkillsSource:
		return name
	case kernel.ProjectSource:
		for _, prefix := range []string{".agents/skills/", ".claude/skills/", "skills/"} {
			if strings.HasPrefix(path, prefix+name+"/") {
				return prefix + name
			}
		}
		return "skills/" + name
	default:
		return "skills/" + name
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
	// ReviewCatSkillStarts is a file in a skill folder that an agent starts by itself
	// (.claude-plugin/..., .mcp.json, hooks/hooks.json).
	ReviewCatSkillStarts
	// ReviewCatCaseVariant is mcp.toml or hooks written in another case (e.g. MCP.toml, Hooks).
	ReviewCatCaseVariant
)

// ClassifiedPath is the classification result of ClassifyReviewPath.
type ClassifiedPath struct {
	Category ReviewCategory
	Name     string
	Acted    ActedItem
}

// ClassifyReviewPath sorts a repository-relative path into running hooks vs acted-on files vs other.
func ClassifyReviewPath(id kernel.SourceID, path string) ClassifiedPath {
	parts := strings.Split(path, "/")
	switch id.Variant().(type) {
	case kernel.KnowledgeSource:
		if path == "hooks" {
			return ClassifiedPath{Category: ReviewCatHooksFolder}
		}
		if len(parts) > 0 {
			first := parts[0]
			if (strings.EqualFold(first, catalog.MCPFile) && first != catalog.MCPFile) ||
				(strings.EqualFold(first, "hooks") && first != "hooks") {
				return ClassifiedPath{Category: ReviewCatCaseVariant, Name: first}
			}
		}
		if strings.HasPrefix(path, "hooks/") {
			rest := strings.TrimPrefix(path, "hooks/")
			name := rest
			if idx := strings.IndexByte(rest, '/'); idx >= 0 {
				name = rest[:idx]
			}
			return ClassifiedPath{Category: ReviewCatHook, Name: name}
		}
		if len(parts) >= 3 && parts[0] == "skills" && parts[1] != "" && !strings.HasPrefix(parts[1], ".") {
			if harness.StartsByItself(parts[2:]) {
				return ClassifiedPath{Category: ReviewCatSkillStarts, Name: parts[1]}
			}
			return ClassifiedPath{
				Category: ReviewCatActed,
				Acted:    ActedItem{Kind: ActedSkill, Name: parts[1]},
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
					return ClassifiedPath{
						Category: ReviewCatActed,
						Acted:    ActedItem{Kind: ActedWorkspace, Name: path},
					}
				}
			}
			return ClassifiedPath{Category: ReviewCatOther}
		}
		return ClassifiedPath{Category: ReviewCatOther}

	case kernel.PublicSkillsSource:
		if len(parts) >= 2 && parts[0] != "" && !strings.HasPrefix(parts[0], ".") {
			if harness.StartsByItself(parts[1:]) {
				return ClassifiedPath{Category: ReviewCatSkillStarts, Name: parts[0]}
			}
			return ClassifiedPath{
				Category: ReviewCatActed,
				Acted:    ActedItem{Kind: ActedSkill, Name: parts[0]},
			}
		}
		return ClassifiedPath{Category: ReviewCatOther}

	case kernel.ProjectSource:
		if strings.HasPrefix(path, "skills/") || strings.HasPrefix(path, ".agents/skills/") || strings.HasPrefix(path, ".claude/skills/") {
			for i, p := range parts {
				if p == "skills" && i+1 < len(parts) && parts[i+1] != "" && !strings.HasPrefix(parts[i+1], ".") {
					if i+2 < len(parts) && harness.StartsByItself(parts[i+2:]) {
						return ClassifiedPath{Category: ReviewCatSkillStarts, Name: parts[i+1]}
					}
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
		return ClassifiedPath{Category: ReviewCatOther}
	}
	return ClassifiedPath{Category: ReviewCatOther}
}

func scanChangedFile(repo *git.Repo, id kernel.SourceID, head, rel string, rev *Review) {
	data, ok, err := repo.FileAt(head, rel, uint64(scan.MaxScanBytes))
	if err != nil {
		reason := "file could not be read for scanning"
		if errors.Is(err, git.ErrTooLarge) {
			reason = "file exceeds scanner size limit"
		}
		rev.Flagged = append(rev.Flagged, FlaggedFile{
			Source: id,
			Path:   rel,
			Flags:  []scan.Flag{scan.NotScanned(reason)},
		})
		return
	}
	if !ok {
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

const gitModeSymlink = "120000"

func buildHookChange(repo *git.Repo, base, head, name string) (HookChange, bool) {
	dir := "hooks/" + name
	if mode, okMode, mErr := repo.ModeAt(head, dir); mErr == nil && okMode && mode == gitModeSymlink {
		target := ""
		if data, okF, fErr := repo.FileAt(head, dir, reviewShowMax); fErr == nil && okF {
			target = Escaped(string(data))
		}
		return HookChange{
			Name:  name,
			Place: dir,
			New:   true,
			Link:  fmt.Sprintf("Its folder is a link (to %s), so your machines will skip this hook.", target),
		}, true
	}

	tomlPath := dir + "/hook.toml"
	tomlBytes, hasToml, fErr := repo.FileAt(head, tomlPath, reviewShowMax)
	if fErr != nil {
		hadHook := false
		if base != "" {
			if _, okOld, errOld := repo.FileAt(base, tomlPath, reviewShowMax); errOld != nil || okOld {
				hadHook = true
			}
		}
		link := "Couldn't read its hook.toml to review this hook."
		if errors.Is(fErr, git.ErrTooLarge) {
			link = "Its hook.toml is too large to read for review."
		}
		return HookChange{
			Name:  name,
			Place: dir,
			New:   !hadHook,
			When:  "Couldn't read hook.toml",
			Link:  link,
		}, true
	}
	if !hasToml {
		return HookChange{}, false
	}

	var whenText, runFile string
	if utf8.Valid(tomlBytes) {
		if m, parseErr := ParseHookManifest(string(tomlBytes)); parseErr == nil {
			whenText = WhenManifest(m)
			runFile = m.Run
		} else {
			whenText = "Its hook.toml isn't valid, so machines will skip it"
		}
	} else {
		whenText = "Its hook.toml isn't valid, so machines will skip it"
	}

	entries, entriesErr := repo.TreeEntries(head, dir)
	scriptPath := ""
	if runFile != "" {
		scriptPath = dir + "/" + runFile
	}
	scriptMode := ""
	firstLinkRel := ""
	for _, e := range entries {
		if scriptPath != "" && e.Path == scriptPath {
			scriptMode = e.Mode
		}
		if e.Mode == gitModeSymlink && firstLinkRel == "" {
			firstLinkRel = strings.TrimPrefix(e.Path, dir+"/")
		}
	}
	var linkNote string
	switch {
	case scriptPath != "" && scriptMode == gitModeSymlink:
		linkNote = "Its script is a link, so your machines will skip this hook."
	case firstLinkRel != "":
		linkNote = fmt.Sprintf("Its folder holds a link (%s), so your machines will skip this hook.", firstLinkRel)
	}
	notRunnable := runFile != "" && scriptMode == "100644"

	hadHook := false
	if base != "" {
		if _, okOld, errOld := repo.FileAt(base, tomlPath, reviewShowMax); errOld != nil || okOld {
			hadHook = true
		}
	}

	change := HookChange{
		Name:        name,
		Place:       dir,
		New:         !hadHook,
		When:        whenText,
		Link:        linkNote,
		NotRunnable: notRunnable,
	}

	if hadHook && base != "" {
		diffText, diffErr := repo.Diff(base, head, dir)
		if diffErr != nil {
			if change.Link == "" {
				change.Link = "Couldn't read what this update changes."
			}
			return change, true
		}
		change.Diff = ParseDiff(diffText, dir)
		return change, true
	}

	if entriesErr != nil {
		if change.Link == "" {
			change.Link = "Couldn't read hook files."
		}
		return change, true
	}
	ordered := make([]git.ModePath, 0, len(entries))
	for _, e := range entries {
		if e.Path == tomlPath {
			continue
		}
		ordered = append(ordered, e)
	}
	sort.Slice(ordered, func(i, j int) bool {
		iScript := scriptPath != "" && ordered[i].Path == scriptPath
		jScript := scriptPath != "" && ordered[j].Path == scriptPath
		if iScript != jScript {
			return iScript
		}
		return ordered[i].Path < ordered[j].Path
	})
	for _, e := range ordered {
		relName := strings.TrimPrefix(e.Path, dir+"/")
		data, ok, rErr := repo.FileAt(head, e.Path, reviewShowMax)
		if rErr != nil {
			note := "Couldn't read this file."
			if errors.Is(rErr, git.ErrTooLarge) {
				note = "Too large to show here."
			}
			change.Files = append(change.Files, HookFile{
				Name: relName,
				Note: note,
			})
			continue
		}
		if !ok {
			continue
		}
		if e.Mode == gitModeSymlink {
			change.Files = append(change.Files, HookFile{
				Name: relName,
				Note: "A link to " + Escaped(string(data)),
			})
			continue
		}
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
	if len(change.Files) == 0 && runFile != "" {
		change.Files = append(change.Files, HookFile{
			Name: runFile,
			Note: "Its script is missing, so machines will skip it.",
		})
	}
	return change, true
}

func caseVariantHookChange(name string, removed bool) HookChange {
	what := "mcp.toml"
	effect := "your machines will leave their MCP servers as they are"
	if strings.EqualFold(name, "hooks") {
		what = "hooks"
		effect = "your machines will skip every hook"
	}
	var link string
	if removed {
		link = fmt.Sprintf("%s is removed. A disk that ignores case read it as %s, so check what your machines will run now.", name, what)
	} else {
		link = fmt.Sprintf("%s differs from %s only in case, so %s.", name, what, effect)
	}
	return HookChange{
		Name: name,
		New:  true,
		Link: link,
	}
}

func startingSkillChange(repo *git.Repo, base, head, dir, name string) HookChange {
	short := func(p string) string {
		return strings.TrimPrefix(p, dir+"/")
	}
	isStartPath := func(p string) bool {
		rel := short(p)
		return harness.StartsByItself(strings.Split(rel, "/"))
	}
	heldBefore := false
	if base != "" {
		if oldEntries, err := repo.TreeEntries(base, dir); err == nil {
			for _, e := range oldEntries {
				if isStartPath(e.Path) {
					heldBefore = true
					break
				}
			}
		}
	}
	change := HookChange{
		Name:  name,
		Place: "in the skill " + name,
		New:   !heldBefore,
		When:  "Starts with your agents",
		Link:  "It holds files an agent would start by itself, so your machines won't install this skill.",
	}
	if heldBefore && base != "" {
		if diffText, err := repo.Diff(base, head, dir); err == nil {
			change.Diff = ParseDiff(diffText, dir)
		}
		return change
	}
	if entries, err := repo.TreeEntries(head, dir); err == nil {
		for _, e := range entries {
			if !isStartPath(e.Path) {
				continue
			}
			data, ok, rErr := repo.FileAt(head, e.Path, reviewShowMax)
			if rErr != nil || !ok {
				continue
			}
			relName := short(e.Path)
			if e.Mode == gitModeSymlink {
				change.Files = append(change.Files, HookFile{
					Name: relName,
					Note: "A link to " + Escaped(string(data)),
				})
				continue
			}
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
	}
	return change
}

func skillHookChange(repo *git.Repo, base, head, dir, name string) (HookChange, bool) {
	md := dir + "/SKILL.md"
	readFM := func(commit string) (string, bool, error) {
		if commit == "" {
			return "", false, nil
		}
		data, ok, err := repo.FileAt(commit, md, uint64(catalogMaxFileBytes))
		if err != nil {
			return "", false, err
		}
		if !ok || !utf8.Valid(data) {
			return "", false, nil
		}
		fm, has := FrontmatterHooks(string(data))
		return fm, has, nil
	}
	now, hasNow, headErr := readFM(head)
	_, hasBefore, baseErr := readFM(base)
	if headErr != nil || baseErr != nil {
		errToReport := headErr
		if errToReport == nil {
			errToReport = baseErr
		}
		link := "Couldn't read SKILL.md to check for frontmatter hooks."
		if errors.Is(errToReport, git.ErrTooLarge) {
			link = "SKILL.md is too large to check for frontmatter hooks."
		}
		return HookChange{
			Name:  name,
			Place: "in the skill " + name,
			New:   !hasBefore && baseErr == nil,
			When:  "While the skill is in use",
			Link:  link,
		}, true
	}
	if !hasNow && !hasBefore {
		return HookChange{}, false
	}
	short := func(p string) string {
		return strings.TrimPrefix(p, dir+"/")
	}
	entries, _ := repo.TreeEntries(head, dir) //nolint:errcheck // best-effort listing for review preview
	link := ""
	for _, e := range entries {
		if e.Mode == gitModeSymlink {
			link = fmt.Sprintf("Its folder holds a link (%s), so a change there wouldn't show here.", short(e.Path))
			break
		}
	}
	change := HookChange{
		Name:  name,
		Place: "in the skill " + name,
		New:   !hasBefore,
		When:  "While the skill is in use",
		Link:  link,
	}
	if base != "" {
		if diffText, err := repo.Diff(base, head, dir); err == nil {
			change.Diff = ParseDiff(diffText, dir)
		}
		return change, true
	}
	change.Files = append(change.Files, HookFile{
		Name: "SKILL.md",
		Text: Escaped(now),
	})
	for _, e := range entries {
		if e.Path == md {
			continue
		}
		data, ok, rErr := repo.FileAt(head, e.Path, reviewShowMax)
		if rErr != nil || !ok {
			continue
		}
		relName := short(e.Path)
		if e.Mode == gitModeSymlink {
			change.Files = append(change.Files, HookFile{
				Name: relName,
				Note: "A link to " + Escaped(string(data)),
			})
			continue
		}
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

func frontmatterHookChange(repo *git.Repo, base, head, path, name string) (HookChange, bool) {
	readFM := func(commit string) (string, bool, error) {
		if commit == "" {
			return "", false, nil
		}
		data, ok, err := repo.FileAt(commit, path, uint64(catalogMaxFileBytes))
		if err != nil {
			return "", false, err
		}
		if !ok || !utf8.Valid(data) {
			return "", false, nil
		}
		fm, has := FrontmatterHooks(string(data))
		return fm, has, nil
	}
	now, hasNow, headErr := readFM(head)
	before, hasBefore, baseErr := readFM(base)
	if headErr != nil || baseErr != nil {
		errToReport := headErr
		if errToReport == nil {
			errToReport = baseErr
		}
		file := filepath.Base(path)
		link := fmt.Sprintf("Couldn't read %s to check for frontmatter hooks.", file)
		if errors.Is(errToReport, git.ErrTooLarge) {
			link = fmt.Sprintf("%s is too large to check for frontmatter hooks.", file)
		}
		return HookChange{
			Name:  name,
			Place: "in the subagent " + name,
			New:   !hasBefore && baseErr == nil,
			When:  "While the subagent is in use",
			Link:  link,
		}, true
	}
	if !hasNow {
		return HookChange{}, false
	}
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

// WhenManifest describes when a Mixtape hook fires in standard or custom mode.
func WhenManifest(m catalog.HookManifest) string {
	if !m.IsCustom() {
		return WhenEvent(m.Event, m.Matcher)
	}
	events := m.EffectiveEvents()
	if len(events) == 0 {
		return ""
	}
	parts := make([]string, 0, len(events))
	for _, ev := range events {
		var matcher *string
		if ev.TakesMatcher() {
			matcher = m.Matcher
		}
		parts = append(parts, WhenEvent(ev, matcher))
	}
	return strings.Join(parts, ", ")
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
