package hubapi

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// ParseSkillHome parses a skill home identifier ("global", "private", "public",
// "project:<slug>", or a project slug).
func ParseSkillHome(raw string) (catalog.SkillHome, bool) {
	switch strings.TrimSpace(raw) {
	case "", "global", "private":
		return catalog.PrivateHome(), true
	case "public":
		return catalog.PublicHome(), true
	default:
		p := strings.TrimPrefix(strings.TrimSpace(raw), "project:")
		slug, err := kernel.NewSlug(p)
		if err != nil {
			return catalog.SkillHome{}, false
		}
		return catalog.ProjectHome(slug), true
	}
}

// SkillFolderRel returns the repo-relative folder path for a skill in home.
func SkillFolderRel(home catalog.SkillHome, name kernel.Slug) string {
	switch home.Kind {
	case catalog.SkillHomePrivate:
		return "skills/" + name.String()
	case catalog.SkillHomePublic:
		return name.String()
	case catalog.SkillHomeProject:
		return ".agents/skills/" + name.String()
	default:
		return "skills/" + name.String()
	}
}

// ResolveSkillRepoRoot maps a SkillHome to its repository root directory and RepoKind.
func ResolveSkillRepoRoot(s *State, home catalog.SkillHome) (string, catalog.RepoKind, bool) {
	if s == nil {
		return "", nil, false
	}
	switch home.Kind {
	case catalog.SkillHomePrivate:
		if s.Sources.Knowledge == "" {
			return "", nil, false
		}
		return s.Sources.Knowledge, catalog.RepoKnowledge{}, true
	case catalog.SkillHomePublic:
		if s.Sources.PublicSkills == "" {
			return "", nil, false
		}
		return s.Sources.PublicSkills, catalog.RepoPublicSkills{}, true
	case catalog.SkillHomeProject:
		for _, p := range s.Sources.Projects {
			if p.Name == home.Project && p.Root != "" {
				return p.Root, catalog.RepoProject{Slug: home.Project}, true
			}
		}
		return "", nil, false
	default:
		return "", nil, false
	}
}

// SkillTarget identifies one skill in a specific home repository.
type SkillTarget struct {
	Home catalog.SkillHome
	Name kernel.Slug
}

// CreateSkillRequest describes creating a new skill folder with SKILL.md.
type CreateSkillRequest struct {
	Home        catalog.SkillHome
	Name        string
	Description string
	Body        string
}

// SaveSkillRequest describes editing an existing skill's SKILL.md.
type SaveSkillRequest struct {
	Home     catalog.SkillHome
	Name     string
	Text     string
	BaseHash string
	Message  string
}

// DuplicateSkillRequest describes duplicating an existing skill folder to a new slug.
type DuplicateSkillRequest struct {
	Home    catalog.SkillHome
	Name    string
	NewName string
}

// MoveSkillRequest describes moving a skill folder between repositories.
type MoveSkillRequest struct {
	Name      kernel.Slug
	SrcHome   catalog.SkillHome
	DstHome   catalog.SkillHome
	DestLabel string
}

// SkillWriteResult summarizes a completed skill write.
type SkillWriteResult struct {
	Home      catalog.SkillHome
	Slug      kernel.Slug
	Root      string
	FolderRel string
	RepoKind  catalog.RepoKind
	SHA       string
	Unchanged bool
}

// CreateSkill creates a new skill folder, enforcing slug validation, mandatory
// NoSecret, Lstat duplicate refusal under GitLock (no silent clobber), and store.WriteFile.
func CreateSkill(s *State, actor Actor, req CreateSkillRequest) (SkillWriteResult, error) {
	slug, err := kernel.NewSlug(strings.TrimSpace(req.Name))
	if err != nil {
		return SkillWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Skill name must be a lowercase slug (letters, numbers, hyphens).",
		}
	}
	root, repoKind, hasRoot := ResolveSkillRepoRoot(s, req.Home)
	if !hasRoot {
		return SkillWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Target repository is not configured.",
		}
	}
	folderRel := SkillFolderRel(req.Home, slug)
	fileRel := folderRel + "/SKILL.md"
	folderFull := filepath.Join(root, filepath.FromSlash(folderRel))
	fileFull := filepath.Join(root, filepath.FromSlash(fileRel))
	if _, stErr := os.Lstat(folderFull); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- validated kernel.Slug under repo root
		return SkillWriteResult{}, &WriteError{
			Status:   http.StatusConflict,
			Message:  fmt.Sprintf("A skill named %s already exists here.", slug.String()),
			Conflict: true,
		}
	}
	if _, stErr := os.Lstat(fileFull); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- validated kernel.Slug under repo root
		return SkillWriteResult{}, &WriteError{
			Status:   http.StatusConflict,
			Message:  fmt.Sprintf("A skill named %s already exists here.", slug.String()),
			Conflict: true,
		}
	}
	content := req.Body
	if strings.TrimSpace(content) == "" {
		desc := strings.TrimSpace(req.Description)
		content = fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n# %s\n", slug.String(), desc, slug.String())
	}
	if secErr := NoSecret("SKILL.md", content); secErr != nil {
		return SkillWriteResult{}, &WriteError{
			Status:  http.StatusConflict,
			Message: secErr.Error(),
			Secret:  true,
			Wrapped: secErr,
		}
	}
	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{fileRel},
		Message: "Create skill " + slug.String() + " in Mixtape",
	}}, func() error {
		if _, stErr := os.Lstat(folderFull); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- validated kernel.Slug under repo root
			applyErr = &WriteError{
				Status:   http.StatusConflict,
				Message:  fmt.Sprintf("A skill named %s already exists here.", slug.String()),
				Conflict: true,
			}
			return applyErr
		}
		return store.WriteFile(root, fileRel, []byte(content))
	})
	if applyErr != nil {
		return SkillWriteResult{}, applyErr
	}
	if cErr != nil {
		return SkillWriteResult{}, cErr
	}
	return SkillWriteResult{
		Home:      req.Home,
		Slug:      slug,
		Root:      root,
		FolderRel: folderRel,
		RepoKind:  repoKind,
		SHA:       outcome.SHA,
	}, nil
}

// SaveSkill updates an existing skill's SKILL.md with symlink refusal, optional
// BaseHash optimistic concurrency verification under GitLock, mandatory NoSecret,
// and store.SaveSkillFile.
func SaveSkill(s *State, actor Actor, req SaveSkillRequest) (SkillWriteResult, error) {
	slug, err := kernel.NewSlug(strings.TrimSpace(req.Name))
	if err != nil {
		return SkillWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Skill not found.",
		}
	}
	root, repoKind, hasRoot := ResolveSkillRepoRoot(s, req.Home)
	if !hasRoot {
		return SkillWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Skill repository not found.",
		}
	}
	folder := SkillFolderRel(req.Home, slug)
	res := SkillWriteResult{
		Home:      req.Home,
		Slug:      slug,
		Root:      root,
		FolderRel: folder,
		RepoKind:  repoKind,
	}
	opened, oErr := store.ReadSkillFileText(root, folder, "SKILL.md")
	if oErr != nil {
		var sfErr *store.SkillFileError
		if errors.As(oErr, &sfErr) {
			if sfErr.Kind == store.SkillFileErrLink {
				return res, &WriteError{Status: http.StatusConflict, Message: sfErr.Error(), Wrapped: oErr}
			}
			if sfErr.Kind == store.SkillFileErrMissing {
				return res, &WriteError{Status: http.StatusNotFound, Message: "Skill not found.", Wrapped: oErr}
			}
		}
		return res, &WriteError{Status: http.StatusNotFound, Message: "Skill not found.", Wrapped: oErr}
	}
	if req.BaseHash != "" && req.BaseHash != opened.Hash {
		return res, &WriteError{
			Status:      http.StatusConflict,
			Message:     "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
			Conflict:    true,
			CurrentHash: opened.Hash,
		}
	}
	if req.Text == opened.Text {
		res.Unchanged = true
		return res, nil
	}
	if secErr := NoSecret("SKILL.md", req.Text); secErr != nil {
		return res, &WriteError{
			Status:  http.StatusConflict,
			Message: secErr.Error(),
			Secret:  true,
			Wrapped: secErr,
		}
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		msg = "Edit skill " + slug.String() + " in Mixtape"
	}
	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{folder + "/SKILL.md"},
		Message: msg,
	}}, func() error {
		nowOpened, nErr := store.ReadSkillFileText(root, folder, "SKILL.md")
		if nErr != nil {
			applyErr = &WriteError{Status: http.StatusConflict, Message: nErr.Error(), Wrapped: nErr}
			return applyErr
		}
		expected := req.BaseHash
		if expected == "" {
			expected = nowOpened.Hash
		} else if expected != nowOpened.Hash {
			applyErr = &WriteError{
				Status:      http.StatusConflict,
				Message:     "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
				Conflict:    true,
				CurrentHash: nowOpened.Hash,
			}
			return applyErr
		}
		return store.SaveSkillFile(root, folder, "SKILL.md", req.Text, expected)
	})
	if applyErr != nil {
		return res, applyErr
	}
	if cErr != nil {
		return res, cErr
	}
	res.SHA = outcome.SHA
	return res, nil
}

// DeleteSkills deletes one or more skill folders, grouped atomically per repository,
// using store.RemoveTree (os.Root, symlink-refused).
func DeleteSkills(s *State, actor Actor, targets []SkillTarget) (store.ChangeOutcome, error) {
	if len(targets) == 0 {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Pick at least one skill first.",
		}
	}
	type repoGroup struct {
		kind  catalog.RepoKind
		root  string
		paths []string
		names []string
	}
	groups := make(map[string]*repoGroup)
	var order []string
	for _, item := range targets {
		root, repoKind, hasRoot := ResolveSkillRepoRoot(s, item.Home)
		if !hasRoot {
			if len(targets) == 1 {
				return store.ChangeOutcome{}, &WriteError{
					Status:  http.StatusNotFound,
					Message: "Skill not found.",
				}
			}
			continue
		}
		folder := SkillFolderRel(item.Home, item.Name)
		g, exists := groups[root]
		if !exists {
			g = &repoGroup{kind: repoKind, root: root}
			groups[root] = g
			order = append(order, root)
		}
		g.paths = append(g.paths, folder)
		g.names = append(g.names, item.Name.String())
	}
	if len(order) == 0 {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Skill not found.",
		}
	}
	var lastOutcome store.ChangeOutcome
	for _, root := range order {
		g := groups[root]
		msg := fmt.Sprintf("Delete %s in Mixtape", strings.Join(g.names, ", "))
		if len(g.names) == 1 {
			msg = "Delete skill " + g.names[0] + " in Mixtape"
		}
		outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    g.kind,
			Root:    g.root,
			Paths:   g.paths,
			Message: msg,
		}}, func() error {
			for _, folder := range g.paths {
				if err := store.RemoveTree(g.root, folder); err != nil {
					return err
				}
			}
			return nil
		})
		if cErr != nil {
			return store.ChangeOutcome{}, cErr
		}
		lastOutcome = outcome
	}
	return lastOutcome, nil
}

type copiedSkillFile struct {
	rel  string
	data []byte
	exec bool
}

func collectSkillFolderForCopy(srcRoot, srcFolderRel, dstFolderRel string, rewriteSlug string) ([]copiedSkillFile, []string, error) {
	srcDir := filepath.Join(srcRoot, filepath.FromSlash(srcFolderRel))
	if fi, stErr := os.Lstat(srcDir); stErr != nil {
		return nil, nil, &WriteError{Status: http.StatusNotFound, Message: "Skill not found.", Wrapped: stErr}
	} else if fi.Mode()&os.ModeSymlink != 0 {
		return nil, nil, &WriteError{Status: http.StatusConflict, Message: "Skill folder is a symlink; Mixtape only copies real folders."}
	}

	var toWrite []copiedSkillFile
	var touched []string
	walkErr := filepath.WalkDir(srcDir, func(p string, d os.DirEntry, wErr error) error { // #nosec G703 -- srcDir constrained by validated kernel.Slug under repo root
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return &WriteError{Status: http.StatusConflict, Message: "Skill contains a symlink; Mixtape refuses to copy symlinks."}
		}
		if d.IsDir() {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return iErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relFromSrc, rErr := filepath.Rel(srcDir, p)
		if rErr != nil {
			return rErr
		}
		relSlash := filepath.ToSlash(relFromSrc)
		raw, rdErr := safefs.ReadBoundedRegularUnder(srcRoot, p, 4*1024*1024)
		if rdErr != nil {
			if symErr := checkNoSymlinkFileErr(rdErr); symErr != nil {
				return symErr
			}
			return rdErr
		}
		if rewriteSlug != "" && relSlash == "SKILL.md" {
			raw = []byte(rewriteFrontmatterName(string(raw), rewriteSlug))
		}
		if secErr := NoSecret(relSlash, string(raw)); secErr != nil {
			return &WriteError{
				Status:  http.StatusConflict,
				Message: secErr.Error(),
				Secret:  true,
				Wrapped: secErr,
			}
		}
		dstRel := dstFolderRel + "/" + relSlash
		toWrite = append(toWrite, copiedSkillFile{
			rel:  dstRel,
			data: raw,
			exec: info.Mode()&0o111 != 0,
		})
		touched = append(touched, dstRel)
		return nil
	})
	if walkErr != nil {
		return nil, nil, walkErr
	}
	if len(toWrite) == 0 {
		return nil, nil, &WriteError{Status: http.StatusNotFound, Message: "Could not read skill files."}
	}
	return toWrite, touched, nil
}

// DuplicateSkill duplicates a skill folder within the same repository, refusing
// symlinks, secrets (NoSecret on every file), and collisions (Lstat under GitLock),
// and writing via store.WriteFileMode.
func DuplicateSkill(s *State, actor Actor, req DuplicateSkillRequest) (SkillWriteResult, error) {
	name, err := kernel.NewSlug(strings.TrimSpace(req.Name))
	if err != nil {
		return SkillWriteResult{}, &WriteError{Status: http.StatusNotFound, Message: "Skill not found."}
	}
	root, repoKind, hasRoot := ResolveSkillRepoRoot(s, req.Home)
	if !hasRoot {
		return SkillWriteResult{}, &WriteError{Status: http.StatusNotFound, Message: "Repository not found."}
	}
	srcFolderRel := SkillFolderRel(req.Home, name)
	if _, oErr := store.ReadSkillFileText(root, srcFolderRel, "SKILL.md"); oErr != nil {
		var sfErr *store.SkillFileError
		if errors.As(oErr, &sfErr) && sfErr.Kind == store.SkillFileErrLink {
			return SkillWriteResult{}, &WriteError{Status: http.StatusConflict, Message: sfErr.Error(), Wrapped: oErr}
		}
		return SkillWriteResult{}, &WriteError{Status: http.StatusNotFound, Message: "Skill not found."}
	}
	rawDst := strings.TrimSpace(req.NewName)
	if rawDst == "" {
		rawDst = name.String() + "-copy"
	}
	copySlug, sErr := kernel.NewSlug(rawDst)
	if sErr != nil {
		return SkillWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Skill name must be lowercase letters, digits, and hyphens.",
		}
	}
	dstFolderRel := SkillFolderRel(req.Home, copySlug)
	dstDir := filepath.Join(root, filepath.FromSlash(dstFolderRel))
	if _, statErr := os.Lstat(dstDir); statErr == nil || !os.IsNotExist(statErr) { // #nosec G703 -- validated kernel.Slug under repo root
		return SkillWriteResult{}, &WriteError{
			Status:   http.StatusConflict,
			Message:  "A skill with that name already exists.",
			Conflict: true,
		}
	}
	toWrite, touched, cErr := collectSkillFolderForCopy(root, srcFolderRel, dstFolderRel, copySlug.String())
	if cErr != nil {
		return SkillWriteResult{}, cErr
	}
	var applyErr *WriteError
	outcome, cmErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   touched,
		Message: fmt.Sprintf("Duplicate skill %s as %s in Mixtape", name.String(), copySlug.String()),
	}}, func() error {
		if _, statErr := os.Lstat(dstDir); statErr == nil || !os.IsNotExist(statErr) { // #nosec G703 -- validated kernel.Slug under repo root
			applyErr = &WriteError{
				Status:   http.StatusConflict,
				Message:  "A skill with that name already exists.",
				Conflict: true,
			}
			return applyErr
		}
		for _, cf := range toWrite {
			if wErr := store.WriteFileMode(root, cf.rel, cf.data, cf.exec); wErr != nil {
				return wErr
			}
		}
		return nil
	})
	if applyErr != nil {
		return SkillWriteResult{}, applyErr
	}
	if cmErr != nil {
		return SkillWriteResult{}, cmErr
	}
	return SkillWriteResult{
		Home:      req.Home,
		Slug:      copySlug,
		Root:      root,
		FolderRel: dstFolderRel,
		RepoKind:  repoKind,
		SHA:       outcome.SHA,
	}, nil
}

// MoveSkillFolder moves a skill folder across repositories (destination committed
// first, then source removed via store.RemoveTree), refusing symlinks, secrets
// (NoSecret on every file), and destination collisions.
func MoveSkillFolder(s *State, actor Actor, req MoveSkillRequest) error {
	if req.SrcHome == req.DstHome {
		return nil
	}
	srcRoot, srcRepoKind, hasSrc := ResolveSkillRepoRoot(s, req.SrcHome)
	dstRoot, dstRepoKind, hasDst := ResolveSkillRepoRoot(s, req.DstHome)
	if !hasSrc || !hasDst {
		return &WriteError{Status: http.StatusNotFound, Message: "Repository not found."}
	}
	srcFolderRel := SkillFolderRel(req.SrcHome, req.Name)
	dstFolderRel := SkillFolderRel(req.DstHome, req.Name)
	dstDir := filepath.Join(dstRoot, filepath.FromSlash(dstFolderRel))
	if _, stErr := os.Lstat(dstDir); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- validated kernel.Slug under repo root
		return &WriteError{
			Status:   http.StatusConflict,
			Message:  fmt.Sprintf("A skill named %s already exists at the destination.", req.Name.String()),
			Conflict: true,
		}
	}
	toWrite, dstPaths, cErr := collectSkillFolderForCopy(srcRoot, srcFolderRel, dstFolderRel, "")
	if cErr != nil {
		return cErr
	}
	destLabel := strings.TrimSpace(req.DestLabel)
	if destLabel == "" {
		destLabel = req.DstHome.Key()
	}
	msg := fmt.Sprintf("Move %s to %s in Mixtape", req.Name.String(), destLabel)
	// 1. Commit destination FIRST so nothing is lost on failure.
	var applyErr *WriteError
	if _, cmErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    dstRepoKind,
		Root:    dstRoot,
		Paths:   dstPaths,
		Message: msg,
	}}, func() error {
		if _, stErr := os.Lstat(dstDir); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- validated kernel.Slug under repo root
			applyErr = &WriteError{
				Status:   http.StatusConflict,
				Message:  fmt.Sprintf("A skill named %s already exists at the destination.", req.Name.String()),
				Conflict: true,
			}
			return applyErr
		}
		for _, cf := range toWrite {
			if wErr := store.WriteFileMode(dstRoot, cf.rel, cf.data, cf.exec); wErr != nil {
				return wErr
			}
		}
		return nil
	}); cmErr != nil {
		if applyErr != nil {
			return applyErr
		}
		return cmErr
	}
	// 2. Delete source folder using symlink-refused store.RemoveTree.
	_, rmErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    srcRepoKind,
		Root:    srcRoot,
		Paths:   []string{srcFolderRel},
		Message: msg,
	}}, func() error {
		return store.RemoveTree(srcRoot, srcFolderRel)
	})
	return rmErr
}

// SetSkillsAgents atomically enables or disables one agent (or all agents when
// agentID is "" or "all") across multiple skills in a single placements.toml commit.
// It validates every target slug and home, refusing public or unknown homes.
func SetSkillsAgents(s *State, actor Actor, targets []SkillTarget, agentID string, wantOn bool) (store.ChangeOutcome, error) {
	if len(targets) == 0 {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Pick at least one skill first.",
		}
	}
	seen := make(map[string]struct{}, len(targets))
	clean := make([]SkillTarget, 0, len(targets))
	for _, item := range targets {
		slug, sErr := kernel.NewSlug(strings.TrimSpace(item.Name.String()))
		if sErr != nil {
			return store.ChangeOutcome{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Invalid skill name.",
			}
		}
		if item.Home.Kind == catalog.SkillHomePublic {
			return store.ChangeOutcome{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Invalid skill home.",
			}
		}
		if _, _, ok := ResolveSkillRepoRoot(s, item.Home); !ok {
			return store.ChangeOutcome{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Invalid skill home.",
			}
		}
		canon := item.Home.Key() + "/" + slug.String()
		if _, dup := seen[canon]; dup {
			continue
		}
		seen[canon] = struct{}{}
		clean = append(clean, SkillTarget{Home: item.Home, Name: slug})
	}
	if len(clean) == 0 {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Pick at least one skill first.",
		}
	}

	agentID = strings.TrimSpace(agentID)
	allAgents := agentID == "" || agentID == "all"
	var singleTarget kernel.HarnessKind
	if !allAgents {
		k, kErr := kernel.ParseHarnessKind(agentID)
		if kErr != nil {
			return store.ChangeOutcome{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Choose an agent first.",
			}
		}
		singleTarget = k
	}

	var allOff []kernel.HarnessKind
	if allAgents && !wantOn {
		for _, k := range kernel.AllHarnesses() {
			if k.IsHost() || k == kernel.HarnessClaudeDesktop {
				continue
			}
			allOff = append(allOff, k)
		}
	}

	stateWord := "off"
	if wantOn {
		stateWord = "on"
	}
	countLbl := fmt.Sprintf("%d skills", len(clean))
	if len(clean) == 1 {
		countLbl = clean[0].Name.String()
	}
	msg := fmt.Sprintf("Turn %s %s for all agents in Mixtape", countLbl, stateWord)
	if !allAgents {
		msg = fmt.Sprintf("Turn %s %s for %s in Mixtape", countLbl, stateWord, singleTarget.DisplayName())
	}

	return EditPlacements(s, actor, msg, func(pl *catalog.Placements) error {
		for _, item := range clean {
			rule := pl.Of(item.Home, item.Name)
			if allAgents {
				if wantOn {
					rule.Off = nil
				} else {
					rule.Off = slices.Clone(allOff)
				}
			} else {
				filtered := make([]kernel.HarnessKind, 0, len(rule.Off)+1)
				for _, existing := range rule.Off {
					if existing != singleTarget {
						filtered = append(filtered, existing)
					}
				}
				if !wantOn {
					filtered = append(filtered, singleTarget)
				}
				rule.Off = filtered
			}
			pl.Set(item.Home, item.Name, rule)
		}
		return nil
	})
}

// SetSkillAutoUpdate updates global or per-skill auto-update settings in placements.toml.
func SetSkillAutoUpdate(s *State, actor Actor, scope, mode string, wantOn bool) (store.ChangeOutcome, error) {
	scope = strings.TrimSpace(scope)
	mode = strings.TrimSpace(mode)
	msg := "Turn auto-update off in Mixtape"
	if wantOn {
		msg = "Turn auto-update on in Mixtape"
	}
	return EditPlacements(s, actor, msg, func(pl *catalog.Placements) error {
		if scope == "" || scope == "all" {
			pl.Updates.AutoUpdateAll = wantOn
			return nil
		}
		homePart, namePart, hasSlash := strings.Cut(scope, "/")
		if !hasSlash {
			return errors.New("invalid skill scope")
		}
		slug, sErr := kernel.NewSlug(namePart)
		if sErr != nil {
			return sErr
		}
		sc := kernel.GlobalScope()
		if homePart != "private" && homePart != "public" && homePart != "global" {
			if pSlug, pErr := kernel.NewSlug(strings.TrimPrefix(homePart, "project:")); pErr == nil {
				sc = kernel.ProjectScope(pSlug)
			}
		}
		if mode == "default" {
			pl.SetAutoUpdate(sc, slug, nil)
		} else {
			v := wantOn
			pl.SetAutoUpdate(sc, slug, &v)
		}
		return nil
	})
}

func hasControlRune(str string) bool {
	for _, r := range str {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ValidateKeepKey validates a keep-outside key, rejecting control characters,
// empty values, and keys longer than 256 bytes.
func ValidateKeepKey(rawKey string) (string, error) {
	if hasControlRune(rawKey) {
		return "", &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Keep key cannot contain control characters.",
		}
	}
	key := strings.TrimSpace(rawKey)
	if key == "" {
		return "", &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Keep key is required.",
		}
	}
	if len(key) > 256 {
		return "", &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Keep key exceeds 256 bytes.",
		}
	}
	return key, nil
}

// KeepOutsideItem validates rawKey and records it in placements.toml keep.items.
func KeepOutsideItem(s *State, actor Actor, rawKey string) (string, store.ChangeOutcome, error) {
	key, err := ValidateKeepKey(rawKey)
	if err != nil {
		return "", store.ChangeOutcome{}, err
	}
	outcome, cErr := EditPlacements(s, actor, "Leave "+key+" outside Mixtape", func(pl *catalog.Placements) error {
		if !slices.Contains(pl.Keep.Items, key) {
			pl.Keep.Items = append(pl.Keep.Items, key)
			sort.Strings(pl.Keep.Items)
		}
		return nil
	})
	if cErr != nil {
		return "", store.ChangeOutcome{}, cErr
	}
	return key, outcome, nil
}
