package hubapi

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// IsKnownProjectInstructionFile reports whether file is one of the canonical
// project-level instruction filenames managed by Mixtape.
func IsKnownProjectInstructionFile(file string) bool {
	switch file {
	case "AGENTS.md", "CLAUDE.md", "CLAUDE.local.md":
		return true
	default:
		return false
	}
}

// ResolveInstructionPath resolves (scopeStr, file) to a repository root, relative
// path, and RepoKind. It refuses traversal, agent scopes, and non-markdown files.
func ResolveInstructionPath(s *State, scopeStr, file string) (root, rel string, repoKind catalog.RepoKind, ok bool) {
	if s == nil {
		return "", "", nil, false
	}
	if isAgentScope(scopeStr) || file == "" || strings.Contains(file, "/") || strings.Contains(file, "\\") || strings.Contains(file, "..") || strings.HasPrefix(file, ".") {
		return "", "", nil, false
	}
	low := strings.ToLower(file)
	if !strings.HasSuffix(low, ".md") && !strings.HasSuffix(low, ".mdc") {
		return "", "", nil, false
	}
	if scopeStr == "" || scopeStr == "global" {
		if s.Sources.Knowledge == "" {
			return "", "", nil, false
		}
		return s.Sources.Knowledge, file, catalog.RepoKnowledge{}, true
	}
	slug, err := kernel.NewSlug(strings.TrimPrefix(scopeStr, "project:"))
	if err != nil {
		return "", "", nil, false
	}
	for _, p := range s.Sources.Projects {
		if p.Name == slug {
			return p.Root, file, catalog.RepoProject{Slug: slug}, true
		}
	}
	return "", "", nil, false
}

// ProjectRootBySlug returns the configured root directory for a project slug.
func ProjectRootBySlug(s *State, slug string) string {
	if s == nil {
		return ""
	}
	for _, p := range s.Sources.Projects {
		if p.Name.String() == slug {
			return p.Root
		}
	}
	return ""
}

// IsLocalBridgeAgentsMD reports whether <projRoot>/AGENTS.md is a local bridge
// symlink pointing directly to CLAUDE.md.
func IsLocalBridgeAgentsMD(projRoot, fileName string) bool {
	if fileName != "AGENTS.md" || projRoot == "" {
		return false
	}
	fi, err := os.Lstat(filepath.Join(projRoot, "AGENTS.md"))
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	target, err := os.Readlink(filepath.Join(projRoot, "AGENTS.md"))
	return err == nil && target == "CLAUDE.md"
}

// EnsureGitInfoExclude idempotently adds pattern to <repoRoot>/.git/info/exclude.
func EnsureGitInfoExclude(repoRoot, pattern string) error {
	excludePath := filepath.Join(repoRoot, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil { // #nosec G301,G703 -- git info dir under registered project root
		return err
	}
	cur, rErr := safefs.ReadBoundedRegular(excludePath, 256*1024)
	if rErr != nil && !os.IsNotExist(rErr) {
		return rErr
	}
	text := string(cur)
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	text += pattern + "\n"
	return safefs.WriteAtomicPath(excludePath, []byte(text), 0o644)
}

// AppendInstructionSection appends addition (tagged with its source) to current
// unless addition is empty or already contained verbatim in current.
func AppendInstructionSection(current, from, addition string) string {
	own := strings.TrimSpace(addition)
	if own == "" || strings.Contains(current, own) {
		return current
	}
	joined := current
	if joined != "" && !strings.HasSuffix(joined, "\n") {
		joined += "\n"
	}
	if joined != "" {
		joined += "\n"
	}
	return joined + fmt.Sprintf("<!-- mixtape: from %s -->\n\n%s\n", from, own)
}

// CreateInstructionRequest describes creating a new instruction file.
type CreateInstructionRequest struct {
	Scope       string
	File        string
	Body        string
	PrepareBody bool
	AllowLocal  bool
}

// SaveInstructionRequest describes editing an existing instruction file.
type SaveInstructionRequest struct {
	Scope    string
	File     string
	Text     string
	BaseHash string
	Message  string
}

// InstructionAgentRequest describes toggling an instruction file for a harness.
type InstructionAgentRequest struct {
	Scope      string
	File       string
	Agent      kernel.HarnessKind
	AgentLabel string
	WantOn     bool
}

// InstructionActionRequest describes a higher-level instruction action
// (use-global, to-agents, to-global, from-global, create).
type InstructionActionRequest struct {
	Scope                 string
	File                  string
	Action                string
	Text                  string
	EnableClaudeAlongside bool
	ShortenPath           func(string) string
}

// InstructionWriteResult summarizes a completed instruction write.
type InstructionWriteResult struct {
	Scope     string
	File      string
	Root      string
	Rel       string
	Full      string
	RepoKind  catalog.RepoKind
	SHA       string
	Unchanged bool
	LocalOnly bool
	Redirect  string
	Message   string
}

// CreateInstruction creates a new instruction file, refusing secrets, symlinks,
// and existing files (Lstat duplicate guard under GitLock).
func CreateInstruction(s *State, actor Actor, req CreateInstructionRequest) (InstructionWriteResult, error) {
	scopeKey := strings.TrimSpace(req.Scope)
	if isAgentScope(scopeKey) {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusForbidden,
			Message: "Agent workspace instructions are read-only.",
		}
	}
	fileName := strings.TrimSpace(req.File)
	if fileName == "" {
		fileName = "AGENTS.md"
	}
	if strings.ContainsAny(fileName, "/\\") || fileName == ".." || strings.HasPrefix(fileName, ".") {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Invalid instruction file.",
		}
	}
	text := req.Body
	if req.PrepareBody {
		prepared, err := catalog.PrepareEdit(req.Body, false)
		if err != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Invalid instruction content.",
			}
		}
		text = prepared
	}
	if secErr := NoSecret(fileName, text); secErr != nil {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusConflict,
			Message: secErr.Error(),
			Secret:  true,
			Wrapped: secErr,
		}
	}
	var (
		repoKind catalog.RepoKind
		root     string
	)
	if scopeKey == "" || strings.EqualFold(scopeKey, "global") {
		if fileName != "AGENTS.md" {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Global instructions only support AGENTS.md.",
			}
		}
		scopeKey = "global"
		repoKind = catalog.RepoKnowledge{}
		if s != nil {
			root = s.Sources.Knowledge
		}
	} else {
		sl, slErr := kernel.NewSlug(scopeKey)
		if slErr != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Invalid scope.",
			}
		}
		if req.AllowLocal {
			if !IsKnownProjectInstructionFile(fileName) {
				return InstructionWriteResult{}, &WriteError{
					Status:  http.StatusBadRequest,
					Message: "Project instruction file must be AGENTS.md, CLAUDE.md, or CLAUDE.local.md.",
				}
			}
		} else if fileName != "AGENTS.md" && fileName != "CLAUDE.md" {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Project instruction file must be AGENTS.md or CLAUDE.md.",
			}
		}
		root = ProjectRootBySlug(s, sl.String())
		if root == "" {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "Project not found.",
			}
		}
		scopeKey = sl.String()
		repoKind = catalog.RepoProject{Slug: sl}
	}
	if root == "" {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Instruction repository is not configured.",
		}
	}
	dstFull := filepath.Join(root, fileName)
	if _, stErr := os.Lstat(dstFull); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- fileName allowlisted under configured repo root
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusConflict,
			Message: fmt.Sprintf("%s already has %s.", scopeKey, fileName),
		}
	}
	if fileName == "CLAUDE.local.md" {
		if err := actor.Authorise(s); err != nil {
			return InstructionWriteResult{}, err
		}
		if exErr := EnsureGitInfoExclude(root, "/CLAUDE.local.md"); exErr != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusInternalServerError,
				Message: exErr.Error(),
				Wrapped: exErr,
			}
		}
		if wErr := store.WriteFile(root, fileName, []byte(text)); wErr != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusConflict,
				Message: wErr.Error(),
				Wrapped: wErr,
			}
		}
		s.Invalidate()
		return InstructionWriteResult{
			Scope:     scopeKey,
			File:      fileName,
			Root:      root,
			Rel:       fileName,
			Full:      dstFull,
			RepoKind:  repoKind,
			LocalOnly: true,
			Redirect:  fmt.Sprintf("/instructions/%s/%s?local=1", scopeKey, fileName),
			Message:   "Instruction created locally.",
		}, nil
	}
	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{fileName},
		Message: fmt.Sprintf("Create %s in Mixtape", fileName),
	}}, func() error {
		if _, stErr := os.Lstat(dstFull); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- fileName allowlisted under configured repo root
			applyErr = &WriteError{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("%s already has %s.", scopeKey, fileName),
			}
			return applyErr
		}
		return store.WriteFile(root, fileName, []byte(text))
	})
	if applyErr != nil {
		return InstructionWriteResult{}, applyErr
	}
	if cErr != nil {
		return InstructionWriteResult{}, cErr
	}
	return InstructionWriteResult{
		Scope:    scopeKey,
		File:     fileName,
		Root:     root,
		Rel:      fileName,
		Full:     dstFull,
		RepoKind: repoKind,
		SHA:      outcome.SHA,
		Redirect: fmt.Sprintf("/instructions/%s/%s", scopeKey, fileName),
		Message:  "Instruction created.",
	}, nil
}

// SaveInstruction updates an existing instruction file with symlink refusal,
// optional BaseHash conflict detection under GitLock, mandatory NoSecret, and store.WriteFile.
func SaveInstruction(s *State, actor Actor, req SaveInstructionRequest) (InstructionWriteResult, error) {
	scopeStr := strings.TrimSpace(req.Scope)
	if scopeStr == "" {
		scopeStr = "global"
	}
	if isAgentScope(scopeStr) {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusForbidden,
			Message: "Agent workspace instructions are read-only.",
		}
	}
	file := strings.TrimSpace(req.File)
	if file == "" || strings.ContainsAny(file, "/\\") || file == ".." || strings.HasPrefix(file, ".") {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Invalid instruction file.",
		}
	}
	root, rel, repoKind, valid := ResolveInstructionPath(s, scopeStr, file)
	if !valid {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Instruction file not found.",
		}
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	curRaw, rErr := safefs.ReadBoundedRegularUnder(root, full, 1024*1024)
	if symErr := checkNoSymlinkFileErr(rErr); symErr != nil {
		return InstructionWriteResult{Scope: scopeStr, File: file, Root: root, Rel: rel, Full: full, RepoKind: repoKind}, symErr
	}
	if rErr != nil {
		if os.IsNotExist(rErr) {
			if req.BaseHash != "" {
				return InstructionWriteResult{Scope: scopeStr, File: file, Root: root, Rel: rel, Full: full, RepoKind: repoKind}, &WriteError{
					Status:   http.StatusConflict,
					Message:  "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
					Conflict: true,
					Wrapped:  rErr,
				}
			}
			return InstructionWriteResult{Scope: scopeStr, File: file, Root: root, Rel: rel, Full: full, RepoKind: repoKind}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "Instruction file not found.",
				Wrapped: rErr,
			}
		}
		return InstructionWriteResult{Scope: scopeStr, File: file, Root: root, Rel: rel, Full: full, RepoKind: repoKind}, &WriteError{
			Status:  http.StatusConflict,
			Message: rErr.Error(),
			Wrapped: rErr,
		}
	}
	if req.BaseHash != "" {
		curHash, exists, hErr := FileSHA256Hash(root, rel)
		if hErr != nil {
			return InstructionWriteResult{Scope: scopeStr, File: file, Root: root, Rel: rel, Full: full, RepoKind: repoKind}, &WriteError{
				Status:  http.StatusConflict,
				Message: hErr.Error(),
				Wrapped: hErr,
			}
		}
		if !exists || req.BaseHash != curHash {
			return InstructionWriteResult{Scope: scopeStr, File: file, Root: root, Rel: rel, Full: full, RepoKind: repoKind}, &WriteError{
				Status:      http.StatusConflict,
				Message:     "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
				Conflict:    true,
				CurrentHash: curHash,
			}
		}
	}
	if req.Text == string(curRaw) {
		return InstructionWriteResult{
			Scope:     scopeStr,
			File:      file,
			Root:      root,
			Rel:       rel,
			Full:      full,
			RepoKind:  repoKind,
			Unchanged: true,
			Redirect:  fmt.Sprintf("/instructions/%s/%s", scopeStr, file),
		}, nil
	}
	if secErr := NoSecret(file, req.Text); secErr != nil {
		return InstructionWriteResult{Scope: scopeStr, File: file, Root: root, Rel: rel, Full: full, RepoKind: repoKind}, &WriteError{
			Status:  http.StatusConflict,
			Message: secErr.Error(),
			Secret:  true,
			Wrapped: secErr,
		}
	}
	commitMsg := strings.TrimSpace(req.Message)
	if commitMsg == "" {
		commitMsg = fmt.Sprintf("Edit %s %s in Mixtape", scopeStr, file)
	}
	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{rel},
		Message: commitMsg,
	}}, func() error {
		if req.BaseHash != "" {
			curHash, exists, hErr := FileSHA256Hash(root, rel)
			if hErr != nil {
				applyErr = &WriteError{Status: http.StatusConflict, Message: hErr.Error(), Wrapped: hErr}
				return applyErr
			}
			if !exists || req.BaseHash != curHash {
				applyErr = &WriteError{
					Status:      http.StatusConflict,
					Message:     "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
					Conflict:    true,
					CurrentHash: curHash,
				}
				return applyErr
			}
		}
		return store.WriteFile(root, rel, []byte(req.Text))
	})
	if applyErr != nil {
		return InstructionWriteResult{Scope: scopeStr, File: file, Root: root, Rel: rel, Full: full, RepoKind: repoKind}, applyErr
	}
	if cErr != nil {
		return InstructionWriteResult{Scope: scopeStr, File: file, Root: root, Rel: rel, Full: full, RepoKind: repoKind}, cErr
	}
	return InstructionWriteResult{
		Scope:    scopeStr,
		File:     file,
		Root:     root,
		Rel:      rel,
		Full:     full,
		RepoKind: repoKind,
		SHA:      outcome.SHA,
		Redirect: fmt.Sprintf("/instructions/%s/%s", scopeStr, file),
		Message:  "Instructions saved.",
	}, nil
}

// SetInstructionAgent updates per-harness placement for an instruction file,
// including the local git-excluded AGENTS.md -> CLAUDE.md bridge when enabling
// or disabling non-Claude harnesses on a project's CLAUDE.md.
func SetInstructionAgent(s *State, actor Actor, req InstructionAgentRequest) (store.ChangeOutcome, error) {
	scopeStr := strings.TrimSpace(req.Scope)
	if scopeStr == "" {
		scopeStr = "global"
	}
	if isAgentScope(scopeStr) {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusForbidden,
			Message: "Agent workspace instructions are read-only.",
		}
	}
	label := strings.TrimSpace(req.AgentLabel)
	if label == "" {
		label = req.Agent.ID()
	}
	if scopeStr == "global" {
		stateWord := "off"
		if req.WantOn {
			stateWord = "on"
		}
		msg := fmt.Sprintf("Turn Global AGENTS.md %s for %s in Mixtape", stateWord, label)
		return EditPlacements(s, actor, msg, func(pl *catalog.Placements) error {
			pl.Instructions.SetInstructionGlobalOff(req.Agent, !req.WantOn)
			return nil
		})
	}
	projSlug, sErr := kernel.NewSlug(scopeStr)
	if sErr != nil || !IsKnownProjectInstructionFile(req.File) {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Invalid project scope or instruction file.",
		}
	}
	projRoot := ProjectRootBySlug(s, projSlug.String())
	if req.File == "CLAUDE.md" && req.Agent != kernel.HarnessClaudeCode && projRoot != "" {
		if err := actor.Authorise(s); err != nil {
			return store.ChangeOutcome{}, err
		}
		return applyProjectClaudeBridge(s, actor, projSlug.String(), projRoot, req.File, req.Agent, label, req.WantOn)
	}
	msg := fmt.Sprintf("Update %s/%s for %s in Mixtape", projSlug.String(), req.File, label)
	return EditPlacements(s, actor, msg, func(pl *catalog.Placements) error {
		pl.Instructions.SetProjectInstructionOff(projSlug.String(), req.File, req.Agent, !req.WantOn)
		return nil
	})
}

func applyProjectClaudeBridge(s *State, actor Actor, projSlug, projRoot, file string, target kernel.HarnessKind, label string, wantOn bool) (store.ChangeOutcome, error) {
	bridgePath := filepath.Join(projRoot, "AGENTS.md")
	if wantOn {
		if err := EnsureGitInfoExclude(projRoot, "/AGENTS.md"); err != nil {
			return store.ChangeOutcome{}, &WriteError{
				Status:  http.StatusInternalServerError,
				Message: err.Error(),
				Wrapped: err,
			}
		}
		if _, stErr := os.Lstat(bridgePath); os.IsNotExist(stErr) {
			if symErr := os.Symlink("CLAUDE.md", bridgePath); symErr != nil {
				return store.ChangeOutcome{}, &WriteError{
					Status:  http.StatusInternalServerError,
					Message: symErr.Error(),
					Wrapped: symErr,
				}
			}
		}
		msg := fmt.Sprintf("Bridge %s/CLAUDE.md for %s in Mixtape", projSlug, label)
		return EditPlacements(s, actor, msg, func(pl *catalog.Placements) error {
			pl.Instructions.SetProjectInstructionBridge(projSlug, file, target, true)
			return nil
		})
	}
	if IsLocalBridgeAgentsMD(projRoot, "AGENTS.md") {
		if rmErr := os.Remove(bridgePath); rmErr != nil && !os.IsNotExist(rmErr) { // #nosec G703 -- verified local AGENTS.md -> CLAUDE.md bridge symlink under registered project root
			return store.ChangeOutcome{}, &WriteError{
				Status:  http.StatusInternalServerError,
				Message: rmErr.Error(),
				Wrapped: rmErr,
			}
		}
	}
	msg := fmt.Sprintf("Turn %s/CLAUDE.md off for %s in Mixtape", projSlug, label)
	return EditPlacements(s, actor, msg, func(pl *catalog.Placements) error {
		pl.Instructions.SetProjectInstructionOff(projSlug, file, target, true)
		return nil
	})
}

// SetClaudeAgentsMD updates the global Claude Code AGENTS.md preference in placements.toml.
func SetClaudeAgentsMD(s *State, actor Actor, rawValue string) (catalog.ClaudeAgentsMd, store.ChangeOutcome, error) {
	raw := strings.TrimSpace(rawValue)
	val, valid := catalog.ParseClaudeAgentsMd(raw)
	if !valid {
		switch raw {
		case "always", "on":
			val = catalog.ClaudeAgentsMdAlongside
		case "off":
			val = catalog.ClaudeAgentsMdNever
		default:
			val = catalog.ClaudeAgentsMdWhenNoClaudeMd
		}
	}
	msg := "Claude Code reads AGENTS.md: " + val.ID()
	outcome, err := EditPlacements(s, actor, msg, func(pl *catalog.Placements) error {
		v := val
		pl.Instructions.ClaudeReadsAgentsMd = &v
		return nil
	})
	return val, outcome, err
}

// RunInstructionAction executes use-global, to-agents, to-global, from-global, or create
// using symlink-refused reads/writes/removes and mandatory NoSecret enforcement.
func RunInstructionAction(s *State, actor Actor, req InstructionActionRequest) (InstructionWriteResult, error) {
	scopeStr := strings.TrimSpace(req.Scope)
	file := strings.TrimSpace(req.File)
	action := strings.TrimSpace(req.Action)
	if isAgentScope(scopeStr) {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusForbidden,
			Message: "Agent workspace instructions are read-only.",
		}
	}
	if file == "" || strings.Contains(file, "/") || strings.Contains(file, "\\") || strings.Contains(file, "..") {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Instruction file not found.",
		}
	}
	shorten := req.ShortenPath
	if shorten == nil {
		shorten = func(p string) string { return p }
	}
	if scopeStr == "global" {
		if action != "use-global" {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "Instruction action not found.",
			}
		}
		snap, err := s.Snapshot()
		if err != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusInternalServerError,
				Message: "Something went wrong.",
				Wrapped: err,
			}
		}
		var found *store.OutsideInstruction
		for i := range snap.Outside.Instructions {
			if snap.Outside.Instructions[i].Kind.ID() == file {
				found = &snap.Outside.Instructions[i]
				break
			}
		}
		if found == nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "Agent file not found.",
			}
		}
		ownRaw, rErr := safefs.ReadBoundedRegular(found.Path, 512*1024)
		if rErr != nil {
			if symErr := checkNoSymlinkFileErr(rErr); symErr != nil {
				return InstructionWriteResult{}, symErr
			}
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "Agent file could not be read.",
				Wrapped: rErr,
			}
		}
		ownText := strings.TrimSpace(string(ownRaw))
		shownFound := shorten(found.Path)
		if secErr := NoSecret(shownFound, ownText); secErr != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusConflict,
				Message: secErr.Error(),
				Secret:  true,
				Wrapped: secErr,
			}
		}
		globalPath := filepath.Join(s.Sources.Knowledge, "AGENTS.md")
		curRaw, gErr := safefs.ReadBoundedRegularUnder(s.Sources.Knowledge, globalPath, 1024*1024)
		if gErr != nil && !os.IsNotExist(gErr) {
			if symErr := checkNoSymlinkFileErr(gErr); symErr != nil {
				return InstructionWriteResult{}, symErr
			}
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusInternalServerError,
				Message: gErr.Error(),
				Wrapped: gErr,
			}
		}
		curText := string(curRaw)
		joined := curText
		if ownText != "" && !strings.Contains(curText, ownText) {
			joined = AppendInstructionSection(curText, shownFound, ownText)
		}
		var sha string
		if joined != curText {
			outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
				Kind:    catalog.RepoKnowledge{},
				Root:    s.Sources.Knowledge,
				Paths:   []string{"AGENTS.md"},
				Message: fmt.Sprintf("Add %s's instructions to Global", shownFound),
			}}, func() error {
				return store.WriteFile(s.Sources.Knowledge, "AGENTS.md", []byte(joined))
			})
			if cErr != nil {
				return InstructionWriteResult{}, cErr
			}
			sha = outcome.SHA
		}
		return InstructionWriteResult{
			Scope:    "global",
			File:     "AGENTS.md",
			Root:     s.Sources.Knowledge,
			Rel:      "AGENTS.md",
			RepoKind: catalog.RepoKnowledge{},
			SHA:      sha,
			Redirect: "/instructions/global/AGENTS.md",
			Message:  "Merged into Global AGENTS.md.",
		}, nil
	}

	projRoot := ProjectRootBySlug(s, scopeStr)
	projSlug, sErr := kernel.NewSlug(scopeStr)
	if projRoot == "" || sErr != nil || !IsKnownProjectInstructionFile(file) {
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Instruction file not found.",
		}
	}
	repoKind := catalog.RepoProject{Slug: projSlug}
	switch action {
	case "to-agents":
		if file != "CLAUDE.md" {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "Instruction file not found.",
			}
		}
		claudeRaw, rErr := safefs.ReadBoundedRegularUnder(projRoot, filepath.Join(projRoot, "CLAUDE.md"), 1024*1024)
		if rErr != nil {
			if symErr := checkNoSymlinkFileErr(rErr); symErr != nil {
				return InstructionWriteResult{}, symErr
			}
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "CLAUDE.md not found.",
				Wrapped: rErr,
			}
		}
		if secErr := NoSecret("CLAUDE.md", string(claudeRaw)); secErr != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusConflict,
				Message: secErr.Error(),
				Secret:  true,
				Wrapped: secErr,
			}
		}
		agentsIsBridge := IsLocalBridgeAgentsMD(projRoot, "AGENTS.md")
		hasRealAgents := false
		var curAgents []byte
		if !agentsIsBridge {
			if raw, aErr := safefs.ReadBoundedRegularUnder(projRoot, filepath.Join(projRoot, "AGENTS.md"), 1024*1024); aErr == nil {
				hasRealAgents = true
				curAgents = raw
			} else if symErr := checkNoSymlinkFileErr(aErr); symErr != nil {
				return InstructionWriteResult{}, symErr
			}
		}
		finalAgents := string(claudeRaw)
		msg := "Rename CLAUDE.md to AGENTS.md in Mixtape"
		if hasRealAgents {
			finalAgents = AppendInstructionSection(string(curAgents), "CLAUDE.md", string(claudeRaw))
			msg = "Merge CLAUDE.md into AGENTS.md in Mixtape"
		}
		if secErr := NoSecret("AGENTS.md", finalAgents); secErr != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusConflict,
				Message: secErr.Error(),
				Secret:  true,
				Wrapped: secErr,
			}
		}
		var applyErr *WriteError
		outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    repoKind,
			Root:    projRoot,
			Paths:   []string{"AGENTS.md", "CLAUDE.md"},
			Message: msg,
		}}, func() error {
			if agentsIsBridge {
				if IsLocalBridgeAgentsMD(projRoot, "AGENTS.md") {
					if rmErr := os.Remove(filepath.Join(projRoot, "AGENTS.md")); rmErr != nil && !os.IsNotExist(rmErr) { // #nosec G703 -- verified local AGENTS.md -> CLAUDE.md bridge symlink
						return rmErr
					}
				} else if _, stErr := os.Lstat(filepath.Join(projRoot, "AGENTS.md")); !os.IsNotExist(stErr) { // #nosec G703 -- path under configured project root
					applyErr = &WriteError{
						Status:  http.StatusConflict,
						Message: "AGENTS.md changed while moving CLAUDE.md; reload and try again.",
					}
					return applyErr
				}
			}
			if wErr := store.WriteFile(projRoot, "AGENTS.md", []byte(finalAgents)); wErr != nil {
				return wErr
			}
			return store.RemoveFile(projRoot, "CLAUDE.md")
		})
		if applyErr != nil {
			return InstructionWriteResult{}, applyErr
		}
		if cErr != nil {
			return InstructionWriteResult{}, cErr
		}
		if req.EnableClaudeAlongside {
			if _, pErr := EditPlacements(s, actor, "Let Claude Code read AGENTS.md beside CLAUDE.md", func(pl *catalog.Placements) error {
				v := catalog.ClaudeAgentsMdAlongside
				pl.Instructions.ClaudeReadsAgentsMd = &v
				return nil
			}); pErr != nil {
				return InstructionWriteResult{}, pErr
			}
		}
		return InstructionWriteResult{
			Scope:    scopeStr,
			File:     "AGENTS.md",
			Root:     projRoot,
			Rel:      "AGENTS.md",
			RepoKind: repoKind,
			SHA:      outcome.SHA,
			Redirect: fmt.Sprintf("/instructions/%s/AGENTS.md", scopeStr),
			Message:  "Moved CLAUDE.md to AGENTS.md.",
		}, nil

	case "to-global":
		srcRaw, rErr := safefs.ReadBoundedRegularUnder(projRoot, filepath.Join(projRoot, file), 1024*1024)
		if rErr != nil {
			if symErr := checkNoSymlinkFileErr(rErr); symErr != nil {
				return InstructionWriteResult{}, symErr
			}
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusNotFound,
				Message: file + " not found.",
				Wrapped: rErr,
			}
		}
		if secErr := NoSecret(file, string(srcRaw)); secErr != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusConflict,
				Message: secErr.Error(),
				Secret:  true,
				Wrapped: secErr,
			}
		}
		curGlobal, gErr := safefs.ReadBoundedRegularUnder(s.Sources.Knowledge, filepath.Join(s.Sources.Knowledge, "AGENTS.md"), 1024*1024)
		if gErr != nil && !os.IsNotExist(gErr) {
			if symErr := checkNoSymlinkFileErr(gErr); symErr != nil {
				return InstructionWriteResult{}, symErr
			}
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusInternalServerError,
				Message: gErr.Error(),
				Wrapped: gErr,
			}
		}
		from := scopeStr + "/" + file
		joined := AppendInstructionSection(string(curGlobal), from, string(srcRaw))
		if secErr := NoSecret("AGENTS.md", joined); secErr != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusConflict,
				Message: secErr.Error(),
				Secret:  true,
				Wrapped: secErr,
			}
		}
		// 1. Commit Global FIRST so nothing is lost on failure.
		if _, cErr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   []string{"AGENTS.md"},
			Message: fmt.Sprintf("Add %s to Global", from),
		}}, func() error {
			return store.WriteFile(s.Sources.Knowledge, "AGENTS.md", []byte(joined))
		}); cErr != nil {
			return InstructionWriteResult{}, cErr
		}
		// 2. Delete from project (commit unless CLAUDE.local.md).
		if file == "CLAUDE.local.md" {
			if rmErr := store.RemoveFile(projRoot, file); rmErr != nil && !os.IsNotExist(rmErr) {
				return InstructionWriteResult{}, &WriteError{
					Status:  http.StatusConflict,
					Message: rmErr.Error(),
					Wrapped: rmErr,
				}
			}
			s.Invalidate()
		} else {
			if _, cErr := CommitAs(s, actor, []store.RepoChange{{
				Kind:    repoKind,
				Root:    projRoot,
				Paths:   []string{file},
				Message: fmt.Sprintf("Move %s to Global in Mixtape", file),
			}}, func() error {
				return store.RemoveFile(projRoot, file)
			}); cErr != nil {
				return InstructionWriteResult{}, cErr
			}
		}
		return InstructionWriteResult{
			Scope:    "global",
			File:     "AGENTS.md",
			Root:     s.Sources.Knowledge,
			Rel:      "AGENTS.md",
			RepoKind: catalog.RepoKnowledge{},
			Redirect: "/instructions/global/AGENTS.md",
			Message:  "Moved to Global AGENTS.md.",
		}, nil

	case "from-global":
		if file != "AGENTS.md" {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "Instruction file not found.",
			}
		}
		globalRaw, rErr := safefs.ReadBoundedRegularUnder(s.Sources.Knowledge, filepath.Join(s.Sources.Knowledge, "AGENTS.md"), 1024*1024)
		if rErr != nil {
			if symErr := checkNoSymlinkFileErr(rErr); symErr != nil {
				return InstructionWriteResult{}, symErr
			}
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "Global AGENTS.md not found.",
				Wrapped: rErr,
			}
		}
		if secErr := NoSecret("AGENTS.md", string(globalRaw)); secErr != nil {
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusConflict,
				Message: secErr.Error(),
				Secret:  true,
				Wrapped: secErr,
			}
		}
		curAgents, aErr := safefs.ReadBoundedRegularUnder(projRoot, filepath.Join(projRoot, "AGENTS.md"), 1024*1024)
		if aErr != nil && !os.IsNotExist(aErr) {
			if symErr := checkNoSymlinkFileErr(aErr); symErr != nil {
				return InstructionWriteResult{}, symErr
			}
			return InstructionWriteResult{}, &WriteError{
				Status:  http.StatusInternalServerError,
				Message: aErr.Error(),
				Wrapped: aErr,
			}
		}
		joined := AppendInstructionSection(string(curAgents), "Global AGENTS.md", string(globalRaw))
		outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
			Kind:    repoKind,
			Root:    projRoot,
			Paths:   []string{"AGENTS.md"},
			Message: "Copy Global's instructions into AGENTS.md in Mixtape",
		}}, func() error {
			return store.WriteFile(projRoot, "AGENTS.md", []byte(joined))
		})
		if cErr != nil {
			return InstructionWriteResult{}, cErr
		}
		return InstructionWriteResult{
			Scope:    scopeStr,
			File:     "AGENTS.md",
			Root:     projRoot,
			Rel:      "AGENTS.md",
			RepoKind: repoKind,
			SHA:      outcome.SHA,
			Redirect: fmt.Sprintf("/instructions/%s/AGENTS.md", scopeStr),
			Message:  "Copied Global instructions.",
		}, nil

	case "create":
		return CreateInstruction(s, actor, CreateInstructionRequest{
			Scope:      scopeStr,
			File:       file,
			Body:       req.Text,
			AllowLocal: true,
		})

	default:
		return InstructionWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Instruction action not found.",
		}
	}
}
