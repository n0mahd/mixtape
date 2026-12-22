package hubapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

func decodeOptionalBoundedJSON(r *http.Request, maxBytes int64, dst any) error {
	data, err := readBoundedBody(r, maxBytes)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, dst)
}

func firstNonEmptyTrim(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func (s *State) markApprovedProposals(ids []string, note string) {
	if s.Writer == nil || s.Writer.Proposals == nil || len(ids) == 0 {
		return
	}
	now := nowUnix()
	for _, id := range ids {
		ignoreErr(s.Writer.Proposals.MarkDecided(id, catalog.ProposalApproved, note, now))
	}
	s.UIEvents.Bump()
}

// ---------------------------------------------------------------- Skills Import

type adminImportSkillsReq struct {
	Name      string `json:"name,omitempty"`
	All       bool   `json:"all,omitempty"`
	Machine   string `json:"machine,omitempty"`
	AllowTool bool   `json:"allow_tool,omitempty"`
	DryRun    bool   `json:"dry_run,omitempty"`
}

type plannedSkillImport struct {
	name       string
	machine    string
	rel        string
	tree       store.Tree
	toolOwner  any
	proposalID string
}

func inspectTreeForImport(tree store.Tree) (string, bool) {
	if len(tree.Skipped) > 0 {
		return "folder contains symlinks or special files", false
	}
	hasSkillMD := false
	for _, f := range tree.Files {
		rel := filepath.ToSlash(f.Rel)
		if rel == "SKILL.md" {
			hasSkillMD = true
		}
		if harness.StartsByItself(strings.Split(rel, "/")) {
			return fmt.Sprintf("holds %s, which an agent would start by itself", rel), false
		}
		if utf8.Valid(f.Bytes) {
			txt := string(f.Bytes)
			if line, found := secret.FirstLine(txt); found {
				return fmt.Sprintf("line %d of %s looks like a secret; remove it first", line, rel), false
			}
			if secret.InScript(txt) {
				return fmt.Sprintf("%s holds what looks like a secret; remove it first", rel), false
			}
		}
	}
	if !hasSkillMD {
		return "missing SKILL.md", false
	}
	return "", true
}

// HandleAdminSkillsImport serves `POST /api/admin/skills/import`.
func (s *State) HandleAdminSkillsImport(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req adminImportSkillsReq
	if err := decodeOptionalBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid import request.")
		return
	}
	snap, err := s.Snapshot()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}

	targetName := strings.TrimSpace(req.Name)
	targetMachine := strings.TrimSpace(req.Machine)
	includeLocal := targetMachine == "" || strings.EqualFold(targetMachine, s.HubName)
	includeRemote := targetMachine == "" || !strings.EqualFold(targetMachine, s.HubName)

	existing := s.reviewGlobalSkillNames(snap.Catalog)
	var (
		planned    []plannedSkillImport
		skipped    []map[string]any
		matchedAny bool
	)

	if includeLocal {
		for _, item := range snap.Outside.Skills {
			if item.Kept {
				continue
			}
			if targetName != "" && item.Name != targetName && item.Key != targetName && item.Shown != targetName {
				continue
			}
			matchedAny = true
			if _, exists := existing[item.Name]; exists {
				skipped = append(skipped, map[string]any{
					"name":    item.Name,
					"machine": s.HubName,
					"reason":  "Mixtape already has a skill of that name; compare on the hub",
				})
				continue
			}
			if item.Place.Kind == store.PlaceTool && !req.AllowTool {
				if targetName != "" {
					label := "Installed by a tool"
					if tn := store.FormatToolName(item.Place.Tool); tn != "" {
						label = "Installed by " + tn
					}
					skipped = append(skipped, map[string]any{
						"name":    item.Name,
						"machine": s.HubName,
						"reason":  fmt.Sprintf("%s; pass --allow-tool to copy it into Mixtape", label),
					})
				}
				continue
			}
			if item.Place.Kind == store.PlaceClaudePlugin || item.Place.Kind == store.PlaceCodexSystem {
				skipped = append(skipped, map[string]any{
					"name":    item.Name,
					"machine": s.HubName,
					"reason":  "managed by a harness plugin",
				})
				continue
			}
			if item.Blocked != "" {
				skipped = append(skipped, map[string]any{
					"name":    item.Name,
					"machine": s.HubName,
					"reason":  item.Blocked,
				})
				continue
			}
			slug, serr := kernel.NewSlug(strings.ToLower(item.Name))
			if serr != nil || string(slug) == harness.ClaudePluginName {
				skipped = append(skipped, map[string]any{
					"name":    item.Name,
					"machine": s.HubName,
					"reason":  "skill name is not valid or is reserved",
				})
				continue
			}
			tree, terr := store.ReadSkillTreeSafe(s.Sources.Home, item, req.AllowTool)
			if terr != nil {
				skipped = append(skipped, map[string]any{
					"name":    item.Name,
					"machine": s.HubName,
					"reason":  terr.Error(),
				})
				continue
			}
			if why, clean := inspectTreeForImport(tree); !clean {
				skipped = append(skipped, map[string]any{
					"name":    item.Name,
					"machine": s.HubName,
					"reason":  why,
				})
				continue
			}
			var toolOwner any
			if item.Place.Kind == store.PlaceTool {
				if tn := store.FormatToolName(item.Place.Tool); tn != "" {
					toolOwner = tn
				}
			}
			existing[string(slug)] = struct{}{}
			planned = append(planned, plannedSkillImport{
				name:      string(slug),
				machine:   s.HubName,
				rel:       "skills/" + string(slug),
				tree:      tree,
				toolOwner: toolOwner,
			})
		}
	}

	if includeRemote && s.Writer != nil && s.Writer.Proposals != nil {
		for _, prop := range s.Writer.Proposals.Waiting() {
			if prop.Proposal.Kind != catalog.ProposalSkill {
				continue
			}
			if targetMachine != "" && !strings.EqualFold(prop.Machine, targetMachine) {
				continue
			}
			if targetName != "" && prop.Proposal.Name != targetName && prop.Proposal.Key != targetName && prop.ID != targetName && prop.Proposal.Found != targetName {
				continue
			}
			matchedAny = true
			if verr := ValidateProposal(prop.Proposal); verr != nil {
				skipped = append(skipped, map[string]any{
					"name":    prop.Proposal.Name,
					"machine": prop.Machine,
					"reason":  verr.Error(),
				})
				continue
			}
			slug, serr := kernel.NewSlug(strings.ToLower(prop.Proposal.Name))
			if serr != nil || string(slug) == harness.ClaudePluginName {
				skipped = append(skipped, map[string]any{
					"name":    prop.Proposal.Name,
					"machine": prop.Machine,
					"reason":  "skill name is not valid or is reserved",
				})
				continue
			}
			dest := "skills/" + string(slug)
			if _, exists := existing[string(slug)]; exists {
				skipped = append(skipped, map[string]any{
					"name":    prop.Proposal.Name,
					"machine": prop.Machine,
					"reason":  "Mixtape already has a skill of that name; review on the hub",
				})
				continue
			}
			if _, statErr := os.Lstat(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(dest))); statErr == nil {
				skipped = append(skipped, map[string]any{
					"name":    prop.Proposal.Name,
					"machine": prop.Machine,
					"reason":  "Mixtape already has a skill of that name",
				})
				continue
			}
			decoded, dErr := prop.DecodeFiles()
			if dErr != nil {
				skipped = append(skipped, map[string]any{
					"name":    prop.Proposal.Name,
					"machine": prop.Machine,
					"reason":  "proposal files could not be decoded",
				})
				continue
			}
			tree := store.Tree{Files: make([]store.TreeFile, 0, len(decoded))}
			for _, f := range decoded {
				tree.Files = append(tree.Files, store.TreeFile{
					Rel:        filepath.ToSlash(f.Path),
					Bytes:      f.Data,
					Executable: f.Executable,
				})
			}
			if why, clean := inspectTreeForImport(tree); !clean {
				skipped = append(skipped, map[string]any{
					"name":    prop.Proposal.Name,
					"machine": prop.Machine,
					"reason":  why,
				})
				continue
			}
			existing[string(slug)] = struct{}{}
			planned = append(planned, plannedSkillImport{
				name:       string(slug),
				machine:    prop.Machine,
				rel:        dest,
				tree:       tree,
				proposalID: prop.ID,
			})
		}
	}

	if skipped == nil {
		skipped = []map[string]any{}
	}
	plannedMeta := make([]map[string]any, 0, len(planned))
	for _, p := range planned {
		plannedMeta = append(plannedMeta, map[string]any{
			"name":       p.name,
			"machine":    p.machine,
			"files":      len(p.tree.Files),
			"tool_owner": p.toolOwner,
		})
	}
	if req.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"dry_run":      true,
			"would_import": plannedMeta,
			"skipped":      skipped,
		})
		return
	}
	if len(planned) == 0 {
		if targetName != "" {
			if len(skipped) > 0 {
				reason, okReason := skipped[0]["reason"].(string)
				if !okReason || reason == "" {
					reason = "Could not import skill."
				}
				writeJSONError(w, http.StatusConflict, reason)
				return
			}
			if !matchedAny {
				writeJSONError(w, http.StatusNotFound, fmt.Sprintf("No skill named %s can be brought in directly; see the hub.", targetName))
				return
			}
		}
		resp := s.savedResponseMap(r.Context(), store.ChangeOutcome{}, nil)
		resp["imported"] = []any{}
		resp["skipped"] = skipped
		writeJSON(w, http.StatusOK, resp)
		return
	}

	paths := make([]string, 0, len(planned))
	approvedIDs := make([]string, 0)
	for _, p := range planned {
		paths = append(paths, p.rel)
		if p.proposalID != "" {
			approvedIDs = append(approvedIDs, p.proposalID)
		}
	}
	msg := fmt.Sprintf("Bring %d skills into Mixtape", len(planned))
	if len(planned) == 1 {
		msg = fmt.Sprintf("Bring %s into Mixtape", planned[0].name)
	}
	outcome, cerr := CommitAs(s, CLIActor(auth), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   paths,
		Message: msg,
	}}, func() error {
		for _, p := range planned {
			if wErr := store.WriteTree(s.Sources.Knowledge, p.rel, p.tree); wErr != nil {
				return wErr
			}
			if iErr := store.InstallableFolder(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(p.rel)), "SKILL.md", s.Sources.Knowledge); iErr != nil {
				return iErr
			}
		}
		return nil
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.markApprovedProposals(approvedIDs, "Brought into Mixtape.")
	resp := s.savedResponseMap(r.Context(), outcome, paths)
	resp["imported"] = plannedMeta
	resp["skipped"] = skipped
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------- Instructions Import

type adminImportScopedReq struct {
	Name    string `json:"name,omitempty"`
	Target  string `json:"target,omitempty"`
	All     bool   `json:"all,omitempty"`
	Machine string `json:"machine,omitempty"`
	DryRun  bool   `json:"dry_run,omitempty"`
}

type plannedInstructionImport struct {
	agent       string
	shown       string
	machine     string
	sourceLabel string
	text        string
	proposalID  string
}

func appendInstructionSection(existing, sourceLabel, addition string) string {
	trimmedAdd := strings.TrimSpace(addition)
	if trimmedAdd == "" {
		return existing
	}
	trimmedBase := strings.TrimRight(existing, "\r\n")
	section := fmt.Sprintf("<!-- From %s -->\n\n%s\n", sourceLabel, trimmedAdd)
	if trimmedBase == "" {
		return section
	}
	return trimmedBase + "\n\n" + section
}

// HandleAdminInstructionsImport serves `POST /api/admin/instructions/import`.
func (s *State) HandleAdminInstructionsImport(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req adminImportScopedReq
	if err := decodeOptionalBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid import request.")
		return
	}
	targetName := firstNonEmptyTrim(req.Name, req.Target)
	targetMachine := strings.TrimSpace(req.Machine)
	includeLocal := targetMachine == "" || strings.EqualFold(targetMachine, s.HubName)
	includeRemote := targetMachine == "" || !strings.EqualFold(targetMachine, s.HubName)

	var keep catalog.Keep
	if pl, _, pErr := store.ReadPlacements(s.Sources.Knowledge); pErr == nil {
		keep = pl.Keep
	}

	var (
		planned    []plannedInstructionImport
		skipped    []map[string]any
		matchedAny bool
	)

	if includeLocal {
		for _, o := range store.ScanOutsideInstructions(s.Sources, keep) {
			if o.Kept {
				continue
			}
			if targetName != "" && o.Kind.ID() != targetName && o.Key != targetName && o.Shown != targetName {
				continue
			}
			matchedAny = true
			if o.ImportsGlobal && strings.TrimSpace(o.OwnText) == "" {
				skipped = append(skipped, map[string]any{
					"agent":   o.Kind.ID(),
					"shown":   o.Shown,
					"machine": s.HubName,
					"reason":  "already in Global AGENTS.md",
				})
				continue
			}
			if o.HasSecret {
				skipped = append(skipped, map[string]any{
					"agent":   o.Kind.ID(),
					"shown":   o.Shown,
					"machine": s.HubName,
					"reason":  "holds what looks like a secret; remove the secret first",
				})
				continue
			}
			if o.Blocked != "" {
				skipped = append(skipped, map[string]any{
					"agent":   o.Kind.ID(),
					"shown":   o.Shown,
					"machine": s.HubName,
					"reason":  o.Blocked,
				})
				continue
			}
			text, rErr := store.ReadOutsideInstructionOwnText(s.Sources, o.Path)
			if rErr != nil {
				skipped = append(skipped, map[string]any{
					"agent":   o.Kind.ID(),
					"shown":   o.Shown,
					"machine": s.HubName,
					"reason":  rErr.Error(),
				})
				continue
			}
			if line, found := secret.FirstLine(text); found {
				skipped = append(skipped, map[string]any{
					"agent":   o.Kind.ID(),
					"shown":   o.Shown,
					"machine": s.HubName,
					"reason":  fmt.Sprintf("line %d looks like a secret; remove it first", line),
				})
				continue
			}
			planned = append(planned, plannedInstructionImport{
				agent:       o.Kind.ID(),
				shown:       o.Shown,
				machine:     s.HubName,
				sourceLabel: o.Shown,
				text:        text,
			})
		}
	}

	if includeRemote && s.Writer != nil && s.Writer.Proposals != nil {
		for _, prop := range s.Writer.Proposals.Waiting() {
			if prop.Proposal.Kind != catalog.ProposalInstruction {
				continue
			}
			if targetMachine != "" && !strings.EqualFold(prop.Machine, targetMachine) {
				continue
			}
			if targetName != "" && prop.Proposal.Name != targetName && prop.Proposal.Key != targetName && prop.ID != targetName && prop.Proposal.Found != targetName {
				continue
			}
			matchedAny = true
			if verr := ValidateProposal(prop.Proposal); verr != nil {
				skipped = append(skipped, map[string]any{
					"agent":   prop.Proposal.Name,
					"shown":   prop.Proposal.Found,
					"machine": prop.Machine,
					"reason":  verr.Error(),
				})
				continue
			}
			files, dErr := prop.DecodeFiles()
			if dErr != nil || len(files) == 0 || !utf8.Valid(files[0].Data) {
				skipped = append(skipped, map[string]any{
					"agent":   prop.Proposal.Name,
					"shown":   prop.Proposal.Found,
					"machine": prop.Machine,
					"reason":  "proposal file could not be read",
				})
				continue
			}
			text := string(files[0].Data)
			if line, found := secret.FirstLine(text); found {
				skipped = append(skipped, map[string]any{
					"agent":   prop.Proposal.Name,
					"shown":   prop.Proposal.Found,
					"machine": prop.Machine,
					"reason":  fmt.Sprintf("line %d looks like a secret; remove it first", line),
				})
				continue
			}
			planned = append(planned, plannedInstructionImport{
				agent:       prop.Proposal.Name,
				shown:       prop.Proposal.Found,
				machine:     prop.Machine,
				sourceLabel: fmt.Sprintf("%s on %s", prop.Proposal.Found, prop.Machine),
				text:        text,
				proposalID:  prop.ID,
			})
		}
	}

	if skipped == nil {
		skipped = []map[string]any{}
	}
	meta := make([]map[string]any, 0, len(planned))
	for _, p := range planned {
		meta = append(meta, map[string]any{
			"agent":   p.agent,
			"shown":   p.shown,
			"machine": p.machine,
		})
	}
	if req.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"dry_run":      true,
			"would_import": meta,
			"skipped":      skipped,
		})
		return
	}
	if len(planned) == 0 {
		if targetName != "" {
			if len(skipped) > 0 {
				reason, okReason := skipped[0]["reason"].(string)
				if !okReason || reason == "" {
					reason = "Could not merge instruction file."
				}
				writeJSONError(w, http.StatusConflict, reason)
				return
			}
			if !matchedAny {
				writeJSONError(w, http.StatusNotFound, fmt.Sprintf("No outside instruction file matching %s found.", targetName))
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"committed": false,
			"imported":  []any{},
			"skipped":   skipped,
			"message":   "Nothing to import.",
		})
		return
	}

	approvedIDs := make([]string, 0)
	for _, p := range planned {
		if p.proposalID != "" {
			approvedIDs = append(approvedIDs, p.proposalID)
		}
	}
	msg := fmt.Sprintf("Merge %d instruction files into Global AGENTS.md", len(planned))
	if len(planned) == 1 {
		msg = "Merge 1 instruction file into Global AGENTS.md"
	}
	outcome, cerr := CommitAs(s, CLIActor(auth), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{"AGENTS.md"},
		Message: msg,
	}}, func() error {
		existingBytes, rErr := safefs.ReadBoundedRegular(filepath.Join(s.Sources.Knowledge, "AGENTS.md"), maxMCPFileBytes)
		if rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
			return rErr
		}
		merged := string(existingBytes)
		for _, p := range planned {
			merged = appendInstructionSection(merged, p.sourceLabel, p.text)
		}
		prepared, pErr := catalog.PrepareEdit(merged, false)
		if pErr != nil {
			return pErr
		}
		return store.WriteFileMode(s.Sources.Knowledge, "AGENTS.md", []byte(prepared), false)
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.markApprovedProposals(approvedIDs, "Merged into Global AGENTS.md.")
	resp := s.savedResponseMap(r.Context(), outcome, []string{"AGENTS.md"})
	resp["imported"] = meta
	resp["skipped"] = skipped
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------- Memory Import

type plannedMemoryImport struct {
	file       string
	scope      string
	machine    string
	rel        string
	bytes      []byte
	proposalID string
}

// HandleAdminMemoryImport serves `POST /api/admin/memory/import`.
func (s *State) HandleAdminMemoryImport(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req adminImportScopedReq
	if err := decodeOptionalBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid import request.")
		return
	}
	snap, err := s.Snapshot()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}

	targetName := firstNonEmptyTrim(req.Name, req.Target)
	targetMachine := strings.TrimSpace(req.Machine)
	includeLocal := targetMachine == "" || strings.EqualFold(targetMachine, s.HubName)
	includeRemote := targetMachine == "" || !strings.EqualFold(targetMachine, s.HubName)

	var (
		planned    []plannedMemoryImport
		skipped    []map[string]any
		seenRels   = map[string]struct{}{}
		matchedAny bool
	)

	if includeLocal {
		for _, group := range snap.Outside.ProjectNotes {
			if group.Kept {
				continue
			}
			for _, file := range group.Files {
				shown := group.Shown + "/" + file
				stem := strings.TrimSuffix(file, ".md")
				if targetName != "" && file != targetName && stem != targetName && (group.Project+"/"+file) != targetName && shown != targetName {
					continue
				}
				matchedAny = true
				rel := filepath.ToSlash(filepath.Join("memory", "projects", group.Project, file))
				text, rErr := store.ReadStrayNote(s.Sources.Home, group.Dir, file)
				if rErr != nil {
					skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": rErr.Error()})
					continue
				}
				if line, found := secret.FirstLine(text); found {
					skipped = append(skipped, map[string]any{
						"file":    file,
						"machine": s.HubName,
						"reason":  fmt.Sprintf("line %d looks like a secret; remove it first", line),
					})
					continue
				}
				if existingBytes, eErr := safefs.ReadBoundedRegular(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(rel)), maxMCPFileBytes); eErr == nil {
					if string(existingBytes) == text {
						skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": "already in Mixtape"})
					} else {
						skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": "Mixtape has another copy; review on /memory#outside"})
					}
					continue
				}
				if _, dup := seenRels[rel]; dup {
					skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": "another note in this batch uses the same destination"})
					continue
				}
				prepared, pErr := catalog.PrepareEdit(text, false)
				if pErr != nil {
					skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": pErr.Error()})
					continue
				}
				seenRels[rel] = struct{}{}
				planned = append(planned, plannedMemoryImport{
					file:    file,
					scope:   group.Project,
					machine: s.HubName,
					rel:     rel,
					bytes:   []byte(prepared),
				})
			}
		}

		for _, stray := range snap.Outside.StrayNotes {
			if stray.Kept {
				continue
			}
			for _, file := range stray.Files {
				shown := stray.Shown + "/" + file
				stem := strings.TrimSuffix(file, ".md")
				if targetName != "" && file != targetName && stem != targetName && (stray.Key+"/"+file) != targetName && shown != targetName {
					continue
				}
				matchedAny = true
				slug := noteSlugFromFile(file)
				rel := "memory/" + slug + ".md"
				text, rErr := store.ReadStrayNote(s.Sources.Home, stray.Dir, file)
				if rErr != nil {
					skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": rErr.Error()})
					continue
				}
				if line, found := secret.FirstLine(text); found {
					skipped = append(skipped, map[string]any{
						"file":    file,
						"machine": s.HubName,
						"reason":  fmt.Sprintf("line %d looks like a secret; remove it first", line),
					})
					continue
				}
				if existingBytes, eErr := safefs.ReadBoundedRegular(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(rel)), maxMCPFileBytes); eErr == nil {
					if string(existingBytes) == text {
						skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": "already in Mixtape"})
					} else {
						skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": "Mixtape has another copy; review on /memory#outside"})
					}
					continue
				}
				if _, dup := seenRels[rel]; dup {
					skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": "another note in this batch uses the same destination"})
					continue
				}
				prepared, pErr := catalog.PrepareEdit(text, false)
				if pErr != nil {
					skipped = append(skipped, map[string]any{"file": file, "machine": s.HubName, "reason": pErr.Error()})
					continue
				}
				seenRels[rel] = struct{}{}
				planned = append(planned, plannedMemoryImport{
					file:    file,
					scope:   "global",
					machine: s.HubName,
					rel:     rel,
					bytes:   []byte(prepared),
				})
			}
		}
	}

	if includeRemote && s.Writer != nil && s.Writer.Proposals != nil {
		for _, prop := range s.Writer.Proposals.Waiting() {
			if prop.Proposal.Kind != catalog.ProposalNote {
				continue
			}
			if targetMachine != "" && !strings.EqualFold(prop.Machine, targetMachine) {
				continue
			}
			fileName := prop.Proposal.Name + ".md"
			if len(prop.Proposal.Files) > 0 && prop.Proposal.Files[0].Path != "" {
				fileName = prop.Proposal.Files[0].Path
			}
			projStr := ""
			if prop.Proposal.Project != nil {
				projStr = prop.Proposal.Project.String()
			}
			if targetName != "" && fileName != targetName && prop.Proposal.Name != targetName && prop.Proposal.Key != targetName && prop.ID != targetName && (projStr+"/"+fileName) != targetName && prop.Proposal.Found != targetName {
				continue
			}
			matchedAny = true
			if verr := ValidateProposal(prop.Proposal); verr != nil {
				skipped = append(skipped, map[string]any{"file": fileName, "machine": prop.Machine, "reason": verr.Error()})
				continue
			}
			files, dErr := prop.DecodeFiles()
			if dErr != nil || len(files) == 0 || !utf8.Valid(files[0].Data) {
				skipped = append(skipped, map[string]any{"file": fileName, "machine": prop.Machine, "reason": "proposal file could not be read"})
				continue
			}
			text := string(files[0].Data)
			if line, found := secret.FirstLine(text); found {
				skipped = append(skipped, map[string]any{
					"file":    fileName,
					"machine": prop.Machine,
					"reason":  fmt.Sprintf("line %d looks like a secret; remove it first", line),
				})
				continue
			}
			dest := catalog.ProposalDestination(prop.Proposal)
			rel := files[0].Path
			if dest != "" {
				rel = dest + "/" + files[0].Path
			}
			if _, statErr := os.Lstat(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(rel))); statErr == nil {
				skipped = append(skipped, map[string]any{
					"file":    fileName,
					"machine": prop.Machine,
					"reason":  "Mixtape already has a note there; review the proposal on /memory",
				})
				continue
			}
			if _, dup := seenRels[rel]; dup {
				skipped = append(skipped, map[string]any{
					"file":    fileName,
					"machine": prop.Machine,
					"reason":  "another note in this batch uses the same destination",
				})
				continue
			}
			scope := "global"
			if projStr != "" {
				scope = projStr
			}
			seenRels[rel] = struct{}{}
			planned = append(planned, plannedMemoryImport{
				file:       fileName,
				scope:      scope,
				machine:    prop.Machine,
				rel:        rel,
				bytes:      files[0].Data,
				proposalID: prop.ID,
			})
		}
	}

	if skipped == nil {
		skipped = []map[string]any{}
	}
	meta := make([]map[string]any, 0, len(planned))
	for _, p := range planned {
		meta = append(meta, map[string]any{
			"file":    p.file,
			"scope":   p.scope,
			"machine": p.machine,
		})
	}
	if req.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"dry_run":      true,
			"would_import": meta,
			"skipped":      skipped,
		})
		return
	}
	if len(planned) == 0 {
		if targetName != "" {
			if len(skipped) > 0 {
				reason, okReason := skipped[0]["reason"].(string)
				if !okReason || reason == "" {
					reason = "Could not import memory note."
				}
				writeJSONError(w, http.StatusConflict, reason)
				return
			}
			if !matchedAny {
				writeJSONError(w, http.StatusNotFound, fmt.Sprintf("No outside memory note matching %s found.", targetName))
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"committed": false,
			"imported":  []any{},
			"skipped":   skipped,
			"message":   "Nothing to import.",
		})
		return
	}

	paths := make([]string, 0, len(planned))
	approvedIDs := make([]string, 0)
	for _, p := range planned {
		paths = append(paths, p.rel)
		if p.proposalID != "" {
			approvedIDs = append(approvedIDs, p.proposalID)
		}
	}
	msg := fmt.Sprintf("Bring %d Claude Code notes into Mixtape", len(planned))
	if len(planned) == 1 {
		msg = "Bring 1 Claude Code note into Mixtape"
	}
	outcome, cerr := CommitAs(s, CLIActor(auth), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   paths,
		Message: msg,
	}}, func() error {
		for _, p := range planned {
			if wErr := store.WriteFileMode(s.Sources.Knowledge, p.rel, p.bytes, false); wErr != nil {
				return wErr
			}
		}
		return nil
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.markApprovedProposals(approvedIDs, "Brought into Mixtape.")
	resp := s.savedResponseMap(r.Context(), outcome, paths)
	resp["imported"] = meta
	resp["skipped"] = skipped
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------- Hooks Import

type adminImportHooksReq struct {
	Name      string `json:"name,omitempty"`
	Key       string `json:"key,omitempty"`
	All       bool   `json:"all,omitempty"`
	AllowTool bool   `json:"allow_tool,omitempty"`
}

type plannedHookImport struct {
	slug     kernel.Slug
	folder   string
	manifest string
	script   string
	carried  *store.TreeFile
}

// HandleAdminHooksImport serves `POST /api/admin/hooks/import`.
func (s *State) HandleAdminHooksImport(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req adminImportHooksReq
	if err := decodeOptionalBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid import request.")
		return
	}
	snap, err := s.Snapshot()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Couldn't read the store.")
		return
	}

	target := firstNonEmptyTrim(req.Name, req.Key)
	var planned []plannedHookImport
	seenSlugs := map[string]struct{}{}
	for _, hk := range snap.Outside.Hooks {
		if hk.Kept {
			continue
		}
		if target != "" && hk.Name != target && hk.Key != target {
			continue
		}
		blocked := hk.Blocked()
		if req.AllowTool {
			blocked = hk.HardBlocked()
		}
		if blocked != "" {
			if target != "" {
				writeJSONError(w, http.StatusConflict, blocked)
				return
			}
			continue
		}
		if !req.AllowTool && hk.Owner.Kind != store.HookOwnerUser {
			if target != "" {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("Hook %s is owned by a tool; pass --allow-tool to import it.", hk.Name))
				return
			}
			continue
		}
		slug, serr := kernel.NewSlug(strings.ToLower(hk.Name))
		if serr != nil {
			if target != "" {
				writeJSONError(w, http.StatusConflict, "Hook name is not a valid slug.")
				return
			}
			continue
		}
		if _, dup := seenSlugs[string(slug)]; dup {
			continue
		}
		folder := store.HookFolderRel(slug)
		if _, statErr := os.Lstat(filepath.Join(s.Sources.Knowledge, filepath.FromSlash(folder))); statErr == nil {
			if target != "" {
				writeJSONError(w, http.StatusConflict, fmt.Sprintf("Mixtape already has a hook named %s.", slug))
				return
			}
			continue
		}
		manifestText, merr := store.HookManifestForOutside(hk, s.HubName)
		if merr != nil {
			if target != "" {
				writeJSONError(w, http.StatusConflict, merr.Error())
				return
			}
			continue
		}
		scriptText := store.HookScriptForOutside(hk)
		if nerr := NoSecret("hook.toml", manifestText); nerr != nil {
			if target != "" {
				writeJSONError(w, http.StatusConflict, nerr.Error())
				return
			}
			continue
		}
		if nerr := NoSecret(store.HookScriptName, scriptText); nerr != nil {
			if target != "" {
				writeJSONError(w, http.StatusConflict, nerr.Error())
				return
			}
			continue
		}
		if hk.Carry.File != nil {
			if utf8.Valid(hk.Carry.File.Bytes) {
				if nerr := NoSecret(hk.Carry.File.Rel, string(hk.Carry.File.Bytes)); nerr != nil {
					if target != "" {
						writeJSONError(w, http.StatusConflict, nerr.Error())
						return
					}
					continue
				}
			}
		}
		seenSlugs[string(slug)] = struct{}{}
		planned = append(planned, plannedHookImport{
			slug:     slug,
			folder:   folder,
			manifest: manifestText,
			script:   scriptText,
			carried:  hk.Carry.File,
		})
	}

	if len(planned) == 0 {
		if target != "" {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("No hook named %s can be brought in directly; see the hub.", target))
			return
		}
		s.writeSavedResponse(r.Context(), w, store.ChangeOutcome{}, nil)
		return
	}

	paths := make([]string, 0, len(planned)*2)
	for _, p := range planned {
		paths = append(paths, p.folder+"/hook.toml", p.folder+"/"+store.HookScriptName)
		if p.carried != nil {
			paths = append(paths, filepath.ToSlash(filepath.Join(p.folder, filepath.ToSlash(p.carried.Rel))))
		}
	}
	msg := fmt.Sprintf("Bring %d hooks into Mixtape", len(planned))
	if len(planned) == 1 {
		msg = fmt.Sprintf("Bring hook %s into Mixtape", planned[0].slug)
	}
	outcome, cerr := CommitAs(s, CLIActor(auth), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   paths,
		Message: msg,
	}}, func() error {
		for _, p := range planned {
			if wErr := store.WriteFileMode(s.Sources.Knowledge, p.folder+"/hook.toml", []byte(p.manifest), false); wErr != nil {
				return wErr
			}
			if wErr := store.WriteFileMode(s.Sources.Knowledge, p.folder+"/"+store.HookScriptName, []byte(p.script), true); wErr != nil {
				return wErr
			}
			if p.carried != nil {
				rel := filepath.ToSlash(filepath.Join(p.folder, filepath.ToSlash(p.carried.Rel)))
				if wErr := store.WriteFileMode(s.Sources.Knowledge, rel, p.carried.Bytes, p.carried.Executable); wErr != nil {
					return wErr
				}
			}
		}
		return nil
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, paths)
}

// ---------------------------------------------------------------- MCP Import

type adminImportMCPReq struct {
	Name           string `json:"name,omitempty"`
	All            bool   `json:"all,omitempty"`
	Machine        string `json:"machine,omitempty"`
	WithoutSecrets bool   `json:"without_secrets,omitempty"`
	DryRun         bool   `json:"dry_run,omitempty"`
}

type plannedMCPImport struct {
	slug        string
	input       store.ServerInput
	needsSecret bool
}

func mcpServerInputFromOutside(o store.OutsideServer, withoutSecrets bool) (store.ServerInput, bool, string) {
	slug := store.SuggestMCPSlug(o.Name)
	if slug == "" {
		return store.ServerInput{}, false, fmt.Sprintf("%q isn't a valid MCP server name", o.Name)
	}
	if o.KeyHeld && !withoutSecrets {
		keys := ""
		if len(o.SecretKeys) > 0 {
			keys = fmt.Sprintf(" (%s)", strings.Join(o.SecretKeys, ", "))
		}
		return store.ServerInput{}, false, fmt.Sprintf("holds a secret%s; import with its key on /mcp#outside-mixtape, or pass --without-secrets and run `mxtp mcp secrets set %s`", keys, slug)
	}
	if o.Remote {
		rawURL := strings.TrimSpace(o.URL)
		if rawURL == "" {
			return store.ServerInput{}, false, "has no URL to import"
		}
		if strings.Contains(rawURL, "[redacted]") || strings.Contains(rawURL, "REDACTED") {
			return store.ServerInput{}, false, "URL contains a redacted secret and must be added manually on /mcp"
		}
		if _, found := secret.FirstLine(rawURL); found {
			return store.ServerInput{}, false, "URL looks like it holds a secret"
		}
		in := store.ServerInput{
			Name: slug,
			Kind: catalog.MCPKindRemote,
			URL:  rawURL,
		}
		if o.KeyHeld && withoutSecrets {
			header := ""
			if len(o.SecretKeys) == 1 && !strings.EqualFold(o.SecretKeys[0], "authorization") {
				header = o.SecretKeys[0]
			}
			in.Auth = store.RemoteAuth{
				Key:    slug,
				Header: header,
			}
		}
		if err := store.CheckMCPServer(in); err != nil {
			return store.ServerInput{}, false, err.Error()
		}
		return in, o.KeyHeld, ""
	}
	if o.KeyHeld && withoutSecrets {
		cmd := strings.TrimSpace(o.Shown)
		if cmd == "" {
			return store.ServerInput{}, false, "its command couldn't be extracted without secrets; add it with Add a server"
		}
		if _, found := secret.FirstLine(cmd); found {
			return store.ServerInput{}, false, "command looks like it holds a secret"
		}
		env := map[string]string{}
		for _, k := range o.SecretKeys {
			if catalog.IsEnvName(k) && !secret.LooksLikeSecret(k) {
				env[k] = fmt.Sprintf("{secret:%s}", slug)
			}
		}
		netOn := true
		in := store.ServerInput{
			Name:    slug,
			Kind:    catalog.MCPKindHub,
			Command: cmd,
			Env:     env,
			Network: &netOn,
		}
		if err := store.CheckMCPServer(in); err != nil {
			return store.ServerInput{}, false, err.Error()
		}
		return in, true, ""
	}
	if strings.TrimSpace(o.Command) == "" {
		return store.ServerInput{}, false, "has no command to import"
	}
	if _, found := secret.FirstLine(o.Command); found {
		return store.ServerInput{}, false, "command looks like it holds a secret"
	}
	for _, a := range o.Args {
		if _, found := secret.FirstLine(a); found {
			return store.ServerInput{}, false, "arguments look like they hold a secret"
		}
	}
	cleanEnv := map[string]string{}
	secretSet := map[string]struct{}{}
	for _, k := range o.SecretKeys {
		secretSet[k] = struct{}{}
	}
	for k, v := range o.Env {
		if _, isSec := secretSet[k]; isSec {
			continue
		}
		if _, found := secret.FirstLine(v); found {
			if withoutSecrets {
				continue
			}
			return store.ServerInput{}, false, fmt.Sprintf("environment variable %s looks like a secret", k)
		}
		cleanEnv[k] = v
	}
	in := store.ServerInput{
		Name:    slug,
		Kind:    catalog.MCPKindLocal,
		Command: o.Command,
		Args:    append([]string(nil), o.Args...),
		Env:     cleanEnv,
	}
	if err := store.CheckMCPServer(in); err != nil {
		return store.ServerInput{}, false, err.Error()
	}
	return in, o.KeyHeld, ""
}

func mcpServerInputFromRemote(m catalog.OutsideMCPReport, withoutSecrets bool) (store.ServerInput, bool, string) {
	slug := store.SuggestMCPSlug(m.Name)
	if slug == "" {
		return store.ServerInput{}, false, fmt.Sprintf("%q isn't a valid MCP server name", m.Name)
	}
	if m.HasSecrets && !withoutSecrets {
		keys := ""
		if len(m.SecretEnvKeys) > 0 {
			keys = fmt.Sprintf(" (%s)", strings.Join(m.SecretEnvKeys, ", "))
		}
		return store.ServerInput{}, false, fmt.Sprintf("holds a secret%s; import with its key on /mcp#outside-mixtape, or pass --without-secrets and run `mxtp mcp secrets set %s`", keys, slug)
	}
	isRemote := m.Transport.IsRemote() || (m.URL != nil && strings.TrimSpace(*m.URL) != "")
	if isRemote {
		rawURL := ""
		if m.URL != nil {
			rawURL = strings.TrimSpace(*m.URL)
		}
		if rawURL == "" {
			rawURL = strings.TrimSpace(m.Target)
		}
		if rawURL == "" {
			return store.ServerInput{}, false, "has no URL to import"
		}
		if strings.Contains(rawURL, "[redacted]") || strings.Contains(rawURL, "REDACTED") {
			return store.ServerInput{}, false, "URL contains a redacted secret and must be added manually on /mcp"
		}
		if _, found := secret.FirstLine(rawURL); found {
			return store.ServerInput{}, false, "URL looks like it holds a secret"
		}
		in := store.ServerInput{
			Name: slug,
			Kind: catalog.MCPKindRemote,
			URL:  rawURL,
		}
		if m.HasSecrets && withoutSecrets {
			header := ""
			if len(m.SecretEnvKeys) == 1 && !strings.EqualFold(m.SecretEnvKeys[0], "authorization") {
				header = m.SecretEnvKeys[0]
			}
			in.Auth = store.RemoteAuth{
				Key:    slug,
				Header: header,
			}
		}
		if err := store.CheckMCPServer(in); err != nil {
			return store.ServerInput{}, false, err.Error()
		}
		return in, m.HasSecrets, ""
	}
	if m.HasSecrets && withoutSecrets {
		cmd := strings.TrimSpace(m.Target)
		if cmd == "" {
			return store.ServerInput{}, false, "cannot import local server without command metadata (secrets were withheld)"
		}
		if _, found := secret.FirstLine(cmd); found {
			return store.ServerInput{}, false, "command looks like it holds a secret"
		}
		env := map[string]string{}
		for _, k := range m.SecretEnvKeys {
			if catalog.IsEnvName(k) && !secret.LooksLikeSecret(k) {
				env[k] = fmt.Sprintf("{secret:%s}", slug)
			}
		}
		netOn := true
		in := store.ServerInput{
			Name:    slug,
			Kind:    catalog.MCPKindHub,
			Command: cmd,
			Env:     env,
			Network: &netOn,
		}
		if err := store.CheckMCPServer(in); err != nil {
			return store.ServerInput{}, false, err.Error()
		}
		return in, true, ""
	}
	if strings.TrimSpace(m.Command) == "" {
		return store.ServerInput{}, false, "cannot import local server without command metadata (secrets were withheld)"
	}
	if _, found := secret.FirstLine(m.Command); found {
		return store.ServerInput{}, false, "command looks like it holds a secret"
	}
	for _, a := range m.Args {
		if _, found := secret.FirstLine(a); found {
			return store.ServerInput{}, false, "arguments look like they hold a secret"
		}
	}
	cleanEnv := map[string]string{}
	for k, v := range m.Env {
		if slices.Contains(m.SecretEnvKeys, k) {
			continue
		}
		if _, found := secret.FirstLine(v); found {
			if withoutSecrets {
				continue
			}
			return store.ServerInput{}, false, fmt.Sprintf("environment variable %s looks like a secret", k)
		}
		cleanEnv[k] = v
	}
	in := store.ServerInput{
		Name:    slug,
		Kind:    catalog.MCPKindLocal,
		Command: m.Command,
		Args:    append([]string(nil), m.Args...),
		Env:     cleanEnv,
	}
	if err := store.CheckMCPServer(in); err != nil {
		return store.ServerInput{}, false, err.Error()
	}
	return in, m.HasSecrets, ""
}

// HandleAdminMCPImport serves `POST /api/admin/mcp/import`.
func (s *State) HandleAdminMCPImport(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req adminImportMCPReq
	if err := decodeOptionalBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid import request.")
		return
	}
	snap, err := s.Snapshot()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Could not read the hub catalog.")
		return
	}

	existing := s.reviewMixtapeMCPNames(snap.Catalog)
	targetName := strings.TrimSpace(req.Name)
	targetMachine := strings.TrimSpace(req.Machine)
	includeLocal := targetMachine == "" || strings.EqualFold(targetMachine, s.HubName)
	includeRemote := targetMachine == "" || !strings.EqualFold(targetMachine, s.HubName)

	var (
		planned    []plannedMCPImport
		skipped    []map[string]any
		matchedAny bool
	)

	if includeLocal {
		for _, o := range snap.Outside.MCP {
			if o.Kept {
				continue
			}
			if targetName != "" && o.Name != targetName && o.Key != targetName {
				continue
			}
			matchedAny = true
			if _, exists := existing[o.Name]; exists {
				skipped = append(skipped, map[string]any{"name": o.Name, "reason": "already in Mixtape"})
				continue
			}
			in, needsSec, why := mcpServerInputFromOutside(o, req.WithoutSecrets)
			if why != "" {
				skipped = append(skipped, map[string]any{"name": o.Name, "reason": why})
				continue
			}
			if _, exists := existing[in.Name]; exists {
				skipped = append(skipped, map[string]any{"name": o.Name, "reason": "already in Mixtape"})
				continue
			}
			existing[in.Name] = struct{}{}
			planned = append(planned, plannedMCPImport{
				slug:        in.Name,
				input:       in,
				needsSecret: needsSec,
			})
		}
	}

	if includeRemote && s.Writer != nil && s.Writer.Clients != nil {
		type remoteKey struct {
			machine string
			kind    kernel.HarnessKind
			config  string
			name    string
		}
		seenRemote := map[remoteKey]struct{}{}
		for _, cl := range s.Writer.Clients.List() {
			if strings.EqualFold(cl.Machine, s.HubName) {
				continue
			}
			if targetMachine != "" && !strings.EqualFold(cl.Machine, targetMachine) {
				continue
			}
			if cl.Report == nil {
				continue
			}
			for _, h := range cl.Report.Harnesses {
				for _, m := range h.MCPOutside {
					if slices.Contains(snap.Catalog.Placements.Keep.Items, m.Key) ||
						slices.Contains(snap.Catalog.Placements.Keep.Items, "mcp:"+strings.ToLower(cl.Machine)+":"+m.Key) {
						continue
					}
					rk := remoteKey{strings.ToLower(cl.Machine), h.Kind, m.Config, m.Name}
					if _, dup := seenRemote[rk]; dup {
						continue
					}
					seenRemote[rk] = struct{}{}
					if targetName != "" && m.Name != targetName && m.Key != targetName {
						continue
					}
					matchedAny = true
					if _, exists := existing[m.Name]; exists {
						skipped = append(skipped, map[string]any{"name": m.Name, "reason": "already in Mixtape"})
						continue
					}
					in, needsSec, why := mcpServerInputFromRemote(m, req.WithoutSecrets)
					if why != "" {
						skipped = append(skipped, map[string]any{"name": m.Name, "reason": why})
						continue
					}
					if _, exists := existing[in.Name]; exists {
						skipped = append(skipped, map[string]any{"name": m.Name, "reason": "already in Mixtape"})
						continue
					}
					existing[in.Name] = struct{}{}
					planned = append(planned, plannedMCPImport{
						slug:        in.Name,
						input:       in,
						needsSecret: needsSec,
					})
				}
			}
		}
	}

	if skipped == nil {
		skipped = []map[string]any{}
	}
	if req.DryRun {
		wouldImport := make([]map[string]any, 0, len(planned))
		for _, p := range planned {
			note := ""
			if p.needsSecret {
				note = fmt.Sprintf("secret must be set separately (`mxtp mcp secrets set %s` or /mcp#keys)", p.slug)
			}
			wouldImport = append(wouldImport, map[string]any{
				"name":         p.slug,
				"kind":         string(p.input.Kind),
				"needs_secret": p.needsSecret,
				"note":         note,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"dry_run":      true,
			"would_import": wouldImport,
			"skipped":      skipped,
		})
		return
	}

	if len(planned) == 0 {
		if targetName != "" {
			if len(skipped) > 0 {
				reason, okReason := skipped[0]["reason"].(string)
				if !okReason || reason == "" {
					reason = "Could not import server."
				}
				writeJSONError(w, http.StatusConflict, reason)
				return
			}
			if !matchedAny {
				writeJSONError(w, http.StatusNotFound, fmt.Sprintf("No outside MCP server named %s found.", targetName))
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"committed": false,
			"imported":  []any{},
			"skipped":   skipped,
			"message":   "Nothing to import.",
		})
		return
	}

	importedMeta := make([]map[string]any, 0, len(planned))
	var namesImported, needsSecrets []string
	for _, p := range planned {
		importedMeta = append(importedMeta, map[string]any{
			"name":         p.slug,
			"kind":         string(p.input.Kind),
			"needs_secret": p.needsSecret,
		})
		namesImported = append(namesImported, p.slug)
		if p.needsSecret {
			needsSecrets = append(needsSecrets, p.slug)
		}
	}
	sort.Strings(namesImported)

	commitMsg := fmt.Sprintf("Bring %d MCP servers into Mixtape", len(planned))
	if len(planned) == 1 {
		commitMsg = fmt.Sprintf("Bring the MCP server %s into Mixtape", planned[0].slug)
	}
	outcome, cerr := CommitAs(s, CLIActor(auth), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{catalog.MCPFile},
		Message: commitMsg,
	}}, func() error {
		cur, rErr := store.ReadMCPFile(s.Sources.Knowledge)
		if rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
			return rErr
		}
		next := cur
		for _, p := range planned {
			var uErr error
			next, uErr = store.UpsertMCPServer(next, p.input)
			if uErr != nil {
				return uErr
			}
		}
		if store.MCPHoldsKey(next) {
			return errors.New("refusing to write a secret into mcp.toml")
		}
		return store.WriteFileMode(s.Sources.Knowledge, catalog.MCPFile, []byte(next), false)
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	resp := s.savedResponseMap(r.Context(), outcome, []string{catalog.MCPFile})
	resp["imported"] = importedMeta
	resp["skipped"] = skipped
	if len(needsSecrets) > 0 {
		cmds := make([]string, 0, len(needsSecrets))
		for _, n := range needsSecrets {
			cmds = append(cmds, fmt.Sprintf("`mxtp mcp secrets set %s`", n))
		}
		resp["message"] = fmt.Sprintf("Imported %s without secrets. Set each secret with %s or on /mcp#keys.",
			strings.Join(namesImported, ", "), strings.Join(cmds, ", "))
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------- Subagents Import

type plannedSubagentImport struct {
	slug       kernel.Slug
	text       string
	origin     string
	machine    string
	proposalID string
}

// HandleAdminSubagentsImport serves `POST /api/admin/subagents/import`.
func (s *State) HandleAdminSubagentsImport(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req adminImportScopedReq
	if err := decodeOptionalBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid import request.")
		return
	}
	targetName := firstNonEmptyTrim(req.Name, req.Target)
	targetMachine := strings.TrimSpace(req.Machine)
	includeLocal := targetMachine == "" || strings.EqualFold(targetMachine, s.HubName)
	includeRemote := targetMachine == "" || !strings.EqualFold(targetMachine, s.HubName)

	var keep catalog.Keep
	if pl, _, pErr := store.ReadPlacements(s.Sources.Knowledge); pErr == nil {
		keep = pl.Keep
	}
	existing := map[string]struct{}{}
	for _, d := range store.ListSubagents(s.Sources.Knowledge) {
		existing[d.Name] = struct{}{}
	}

	var (
		planned    []plannedSubagentImport
		skipped    []map[string]any
		matchedAny bool
	)

	if includeLocal {
		for _, o := range store.OutsideSubagents(s.Sources.Home, s.Sources.Knowledge, keep) {
			if o.Kept {
				continue
			}
			if targetName != "" && o.Name != targetName && o.Key != targetName && o.Shown != targetName {
				continue
			}
			matchedAny = true
			switch o.State.Kind {
			case store.SubagentStateSame:
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": "already in Mixtape"})
				continue
			case store.SubagentStateDiffers:
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": "Mixtape has another copy; compare on /subagents first"})
				continue
			case store.SubagentStateBlocked:
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": o.State.Reason})
				continue
			case store.SubagentStateNew:
			}
			if o.HasSecret {
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": "holds what looks like a secret; remove it first"})
				continue
			}
			slug, serr := kernel.NewSlug(o.Name)
			if serr != nil {
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": "invalid subagent name"})
				continue
			}
			if _, exists := existing[string(slug)]; exists {
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": "already in Mixtape"})
				continue
			}
			if symErr := safefs.CheckNoSymlinksAlong(o.Path); symErr != nil {
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": symErr.Error()})
				continue
			}
			text, rErr := store.OutsideSubagentText(o)
			if rErr != nil {
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": rErr.Error()})
				continue
			}
			if nerr := NoSecret(o.Shown, text); nerr != nil {
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": nerr.Error()})
				continue
			}
			if _, chkErr := store.CheckSubagent(string(slug), text); chkErr != nil {
				skipped = append(skipped, map[string]any{"name": o.Name, "machine": s.HubName, "reason": chkErr.Error()})
				continue
			}
			existing[string(slug)] = struct{}{}
			planned = append(planned, plannedSubagentImport{
				slug:    slug,
				text:    text,
				origin:  o.Shown,
				machine: s.HubName,
			})
		}
	}

	if includeRemote && s.Writer != nil && s.Writer.Proposals != nil {
		for _, prop := range s.Writer.Proposals.Waiting() {
			if prop.Proposal.Kind != catalog.ProposalSubagent {
				continue
			}
			if targetMachine != "" && !strings.EqualFold(prop.Machine, targetMachine) {
				continue
			}
			if targetName != "" && prop.Proposal.Name != targetName && prop.Proposal.Key != targetName && prop.ID != targetName && prop.Proposal.Found != targetName {
				continue
			}
			matchedAny = true
			if verr := ValidateProposal(prop.Proposal); verr != nil {
				skipped = append(skipped, map[string]any{"name": prop.Proposal.Name, "machine": prop.Machine, "reason": verr.Error()})
				continue
			}
			slug, serr := kernel.NewSlug(prop.Proposal.Name)
			if serr != nil {
				skipped = append(skipped, map[string]any{"name": prop.Proposal.Name, "machine": prop.Machine, "reason": "invalid subagent name"})
				continue
			}
			if _, exists := existing[string(slug)]; exists {
				skipped = append(skipped, map[string]any{"name": prop.Proposal.Name, "machine": prop.Machine, "reason": "Mixtape has another copy; review and approve on /subagents#subagent-proposals"})
				continue
			}
			files, dErr := prop.DecodeFiles()
			if dErr != nil || len(files) == 0 || !utf8.Valid(files[0].Data) {
				skipped = append(skipped, map[string]any{"name": prop.Proposal.Name, "machine": prop.Machine, "reason": "proposal file could not be read"})
				continue
			}
			text := string(files[0].Data)
			if nerr := NoSecret(prop.Proposal.Found, text); nerr != nil {
				skipped = append(skipped, map[string]any{"name": prop.Proposal.Name, "machine": prop.Machine, "reason": nerr.Error()})
				continue
			}
			if _, chkErr := store.CheckSubagent(string(slug), text); chkErr != nil {
				skipped = append(skipped, map[string]any{"name": prop.Proposal.Name, "machine": prop.Machine, "reason": chkErr.Error()})
				continue
			}
			existing[string(slug)] = struct{}{}
			planned = append(planned, plannedSubagentImport{
				slug:       slug,
				text:       text,
				origin:     fmt.Sprintf("%s (%s)", prop.Proposal.Found, prop.Machine),
				machine:    prop.Machine,
				proposalID: prop.ID,
			})
		}
	}

	if skipped == nil {
		skipped = []map[string]any{}
	}
	meta := make([]map[string]any, 0, len(planned))
	for _, p := range planned {
		meta = append(meta, map[string]any{
			"name":    string(p.slug),
			"machine": p.machine,
			"origin":  p.origin,
		})
	}
	if req.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"dry_run":      true,
			"would_import": meta,
			"skipped":      skipped,
		})
		return
	}
	if len(planned) == 0 {
		if targetName != "" {
			if len(skipped) > 0 {
				reason, okReason := skipped[0]["reason"].(string)
				if !okReason || reason == "" {
					reason = "Could not import subagent."
				}
				writeJSONError(w, http.StatusConflict, reason)
				return
			}
			if !matchedAny {
				writeJSONError(w, http.StatusNotFound, fmt.Sprintf("No outside subagent named %s found.", targetName))
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"committed": false,
			"imported":  []any{},
			"skipped":   skipped,
			"message":   "Nothing to import.",
		})
		return
	}

	paths := make([]string, 0, len(planned))
	approvedIDs := make([]string, 0)
	for _, p := range planned {
		paths = append(paths, store.SubagentRel(p.slug))
		if p.proposalID != "" {
			approvedIDs = append(approvedIDs, p.proposalID)
		}
	}
	msg := fmt.Sprintf("Bring %d subagents into Mixtape", len(planned))
	if len(planned) == 1 {
		msg = fmt.Sprintf("Bring subagent %s into Mixtape", planned[0].slug)
	}
	outcome, cerr := CommitAs(s, CLIActor(auth), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   paths,
		Message: msg,
	}}, func() error {
		for _, p := range planned {
			if wErr := store.WriteFileMode(s.Sources.Knowledge, store.SubagentRel(p.slug), []byte(p.text), false); wErr != nil {
				return wErr
			}
		}
		return nil
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.markApprovedProposals(approvedIDs, "Brought into Mixtape.")
	resp := s.savedResponseMap(r.Context(), outcome, paths)
	resp["imported"] = meta
	resp["skipped"] = skipped
	writeJSON(w, http.StatusOK, resp)
}
