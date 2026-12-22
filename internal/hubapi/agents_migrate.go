package hubapi

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/agents"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// AgentMigrateRequest is the JSON payload accepted by
// `POST /api/admin/agents/{slug}/migrate/preview` and
// `POST /api/admin/agents/{slug}/migrate`.
type AgentMigrateRequest struct {
	Target     coreagents.MigrationTarget      `json:"target"`
	Mode       string                          `json:"mode,omitempty"`
	Categories *coreagents.MigrationCategories `json:"categories,omitempty"`
	PlanHash   string                          `json:"plan_hash,omitempty"`
}

// AgentMigrateResult is the response payload returned by ExecuteAgentMigration.
type AgentMigrateResult struct {
	Plan     coreagents.MigrationPlan
	Outcome  store.ChangeOutcome
	UndoSHA  string
	Paths    []string
	MovedSrc bool
}

// AgentUndoResult is the response payload returned by UndoAgentMigration.
type AgentUndoResult struct {
	Outcome         store.ChangeOutcome
	RestoredFromSHA string
	RestoredPaths   []string
}

func parseMigrationCategoriesSlice(items []string) (coreagents.MigrationCategories, error) {
	if len(items) == 0 {
		return coreagents.MigrationCategories{}, errors.New("select at least one category to migrate")
	}
	var cats coreagents.MigrationCategories
	for _, raw := range items {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "all":
			return coreagents.AllMigrationCategories(), nil
		case "instructions":
			cats.Instructions = true
		case "skills":
			cats.Skills = true
		case "memory":
			cats.Memory = true
		case "routines":
			cats.Routines = true
		case "mcp":
			cats.MCP = true
		default:
			return coreagents.MigrationCategories{}, fmt.Errorf("unknown migration category %q", raw)
		}
	}
	if !cats.Any() {
		return coreagents.MigrationCategories{}, errors.New("select at least one category to migrate")
	}
	return cats, nil
}

func resolveMigrateRequest(req AgentMigrateRequest) (coreagents.MigrationTarget, coreagents.MigrationMode, coreagents.MigrationCategories, error) {
	if !req.Target.Kind.Valid() {
		return coreagents.MigrationTarget{}, "", coreagents.MigrationCategories{}, fmt.Errorf("invalid migration target %q", req.Target.Kind)
	}
	mode := coreagents.MigrationCopy
	if strings.TrimSpace(req.Mode) != "" {
		parsed, err := coreagents.ParseMigrationMode(req.Mode)
		if err != nil {
			return coreagents.MigrationTarget{}, "", coreagents.MigrationCategories{}, err
		}
		mode = parsed
	}
	cats := coreagents.AllMigrationCategories()
	if req.Categories != nil {
		cats = *req.Categories
	}
	if !cats.Any() {
		return coreagents.MigrationTarget{}, "", coreagents.MigrationCategories{}, errors.New("select at least one category to migrate")
	}
	return req.Target, mode, cats, nil
}

func migrationPlanSummaryMap(plan coreagents.MigrationPlan) map[string]any {
	var exactCount, adaptedCount, relinkCount int
	for _, item := range plan.Compatibility {
		switch item.Bucket {
		case coreagents.CompatExact:
			exactCount++
		case coreagents.CompatAdapted:
			adaptedCount++
		case coreagents.CompatRelink:
			relinkCount++
		}
	}
	files := make([]map[string]any, 0, len(plan.Files))
	for _, f := range plan.Files {
		files = append(files, map[string]any{
			"rel_path":       f.RelPath,
			"source_path":    f.SourcePath,
			"category":       f.Category,
			"sha256":         f.SHA256,
			"bytes":          len(f.Content),
			"non_executable": f.NonExecutable,
			"flag_count":     len(f.Flags),
		})
	}
	return map[string]any{
		"source_slug":     string(plan.SourceSlug),
		"source_provider": plan.SourceKind.ID(),
		"target":          plan.Target,
		"mode":            plan.Mode.ID(),
		"categories":      plan.Categories,
		"file_count":      len(plan.Files),
		"files":           files,
		"exact_count":     exactCount,
		"adapted_count":   adaptedCount,
		"relink_count":    relinkCount,
		"compatibility":   plan.Compatibility,
		"secret_blocks":   plan.SecretBlocks,
		"relink_notices":  plan.RelinkNotices,
		"warnings":        plan.Warnings,
		"plan_hash":       plan.PlanHash,
	}
}

// PreviewAgentMigration computes a read-only cross-platform migration plan for slug.
func (s *State) PreviewAgentMigration(
	slug kernel.Slug,
	target coreagents.MigrationTarget,
	mode coreagents.MigrationMode,
	cats coreagents.MigrationCategories,
) (coreagents.MigrationPlan, int, error) {
	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		return coreagents.MigrationPlan{}, http.StatusNotFound, fmt.Errorf("agent workspace %q was not found", slug)
	}
	plan, err := coreagents.PlanMigration(view, target, mode, cats)
	if err != nil {
		return coreagents.MigrationPlan{}, http.StatusBadRequest, err
	}
	return plan, http.StatusOK, nil
}

// HandleAdminAgentMigratePreview serves `POST /api/admin/agents/{slug}/migrate/preview`.
func (s *State) HandleAdminAgentMigratePreview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	var req AgentMigrateRequest
	if decErr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); decErr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid migration preview request JSON.")
		return
	}
	target, mode, cats, err := resolveMigrateRequest(req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	plan, statusCode, pErr := s.PreviewAgentMigration(slug, target, mode, cats)
	if pErr != nil {
		writeJSONError(w, statusCode, pErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, migrationPlanSummaryMap(plan))
}

// ExecuteAgentMigration runs a cross-platform migration for slug under sorted
// per-slug locks, refusing any SecretBlocks, recording pre-migration Knowledge
// HEAD SHA in <stateDir>/agents/<slug>.json (LastMigrationUndoSHA), committing
// translated target files strictly as 0644 non-executable symlink-refused files,
// and on MigrationMove marking the source workspace config paused/migrated
// without deleting backup files.
func (s *State) ExecuteAgentMigration(
	ctx context.Context,
	actor Actor,
	slug kernel.Slug,
	req AgentMigrateRequest,
) (AgentMigrateResult, int, error) {
	_ = ctx
	if s.Writer == nil || s.AgentStates == nil {
		return AgentMigrateResult{}, http.StatusForbidden, errors.New("this hub is read-only")
	}
	target, mode, cats, err := resolveMigrateRequest(req)
	if err != nil {
		return AgentMigrateResult{}, http.StatusBadRequest, err
	}

	// Pre-compute target slug so we lock source + target together in sorted order
	// (eliminating any possibility of nested AB-BA lock deadlocks).
	prelimView, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		return AgentMigrateResult{}, http.StatusNotFound, fmt.Errorf("agent workspace %q was not found", slug)
	}
	prelimPlan, pErr := coreagents.PlanMigration(prelimView, target, mode, cats)
	if pErr != nil {
		return AgentMigrateResult{}, http.StatusBadRequest, pErr
	}
	lockSlugs := collectMigrationLockSlugs(slug, prelimPlan)
	heldLocks := slugSet(lockSlugs)

	unlock := s.lockAgentWorkspaces(lockSlugs...)
	defer unlock()

	// Re-read and re-plan under lock for TOCTOU safety.
	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		return AgentMigrateResult{}, http.StatusNotFound, fmt.Errorf("agent workspace %q was not found", slug)
	}
	plan, pErr := coreagents.PlanMigration(view, target, mode, cats)
	if pErr != nil {
		return AgentMigrateResult{}, http.StatusBadRequest, pErr
	}
	if !allSlugsCovered(collectMigrationLockSlugs(slug, plan), heldLocks) {
		return AgentMigrateResult{}, http.StatusConflict, errors.New("migration workspace set changed concurrently; retry migration")
	}
	if req.PlanHash != "" && req.PlanHash != plan.PlanHash {
		return AgentMigrateResult{}, http.StatusConflict, errors.New("migration plan changed since preview; preview again before applying")
	}
	if plan.HasSecretBlocks() {
		return AgentMigrateResult{}, http.StatusBadRequest, fmt.Errorf(
			"migration refused because secret-shaped content was detected in: %s",
			strings.Join(plan.SecretBlocks, ", "),
		)
	}
	if len(plan.Files) == 0 {
		return AgentMigrateResult{}, http.StatusBadRequest, errors.New("migration produced no files to write")
	}
	if _, isAgentTarget := plan.Target.Kind.ProviderKind(); isAgentTarget {
		if workspaceDirExists(s.Sources.Knowledge, plan.Target.Slug) {
			return AgentMigrateResult{}, http.StatusConflict, fmt.Errorf("target agent workspace %q already exists", plan.Target.Slug)
		}
	}

	repo, repoErr := s.Writer.Repo(s.Sources.Knowledge)
	if repoErr != nil {
		return AgentMigrateResult{}, http.StatusInternalServerError, errors.New("failed to open knowledge git repository")
	}

	type fileWrite struct {
		relPath string
		data    []byte
	}
	plannedWrites := make([]fileWrite, 0, len(plan.Files))
	commitPaths := make([]string, 0, len(plan.Files)+1)
	for _, pf := range plan.Files {
		if pathErr := coreagents.ValidateRelPath(pf.RelPath); pathErr != nil {
			return AgentMigrateResult{}, http.StatusBadRequest, fmt.Errorf("invalid migration path %q: %w", pf.RelPath, pathErr)
		}
		plannedWrites = append(plannedWrites, fileWrite{relPath: pf.RelPath, data: []byte(pf.Content)})
		commitPaths = append(commitPaths, pf.RelPath)
	}

	var srcMoveWrite *fileWrite
	movedSrc := false
	if mode == coreagents.MigrationMove {
		srcCfg := view.Config
		srcCfg.Paused = true
		if plan.Target.Kind == coreagents.TargetMixtapeGlobal {
			srcCfg.MigratedTo = coreagents.TargetMixtapeGlobal.ID()
		} else {
			srcCfg.MigratedTo = plan.Target.Kind.ID() + ":" + string(plan.Target.Slug)
		}
		formattedSrc, fmtErr := coreagents.FormatWorkspaceConfig(srcCfg)
		if fmtErr != nil {
			return AgentMigrateResult{}, http.StatusBadRequest, fmtErr
		}
		srcCfgPath := path.Join(coreagents.WorkspacesDir, string(slug), coreagents.WorkspaceConfigFile)
		srcMoveWrite = &fileWrite{relPath: srcCfgPath, data: []byte(formattedSrc)}
		commitPaths = append(commitPaths, srcCfgPath)
		movedSrc = true
	}

	slices.Sort(commitPaths)
	commitPaths = slices.Compact(commitPaths)

	targetDesc := plan.Target.Kind.ID()
	if plan.Target.Slug != "" {
		targetDesc += ":" + string(plan.Target.Slug)
	}
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   commitPaths,
		Message: fmt.Sprintf("Migrate %s agent workspace to %s (%s)", slug, targetDesc, mode.ID()),
	}}

	var headBefore git.CommitTree
	outcome, changeErr := CommitAs(s, actor, repos, func() error {
		// Capture pre-migration HEAD under GitLock before writing any files so
		// concurrent commits can never skew LastMigrationUndoSHA.
		head, headErr := repo.Head()
		if headErr != nil {
			return errors.New("failed to read pre-migration knowledge HEAD")
		}
		headBefore = head

		kRoot, openErr := safefs.OpenRootNoSymlinkAncestors(s.Sources.Knowledge)
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(kRoot.Close()) }()

		// Pre-flight check EVERY planned destination file before writing any
		// file so collisions or invalid targets never leave partial writes.
		finalData := make([][]byte, len(plannedWrites))
		var collisions []string
		globalMarker := fmt.Sprintf("<!-- mixtape:migrated-from:%s -->", slug)

		for i, fw := range plannedWrites {
			info, lErr := kRoot.Lstat(fw.relPath)
			if plan.Target.Kind == coreagents.TargetMixtapeGlobal && fw.relPath == "AGENTS.md" {
				if lErr == nil {
					if info.Mode()&os.ModeSymlink != 0 {
						return fmt.Errorf("%w: %s", safefs.ErrSymlink, fw.relPath)
					}
					if !info.Mode().IsRegular() {
						return fmt.Errorf("%w: %s", safefs.ErrNotRegular, fw.relPath)
					}
					existing, rErr := kRoot.ReadFileCapped(fw.relPath, int64(coreagents.MaxFileBytes))
					if rErr != nil {
						return rErr
					}
					if bytes.Contains(existing, []byte(globalMarker)) {
						return fmt.Errorf("global AGENTS.md already contains migrated instructions from %q", slug)
					}
					combined := appendGlobalAgentsSection(existing, globalMarker, fw.data)
					if len(combined) > coreagents.MaxFileBytes {
						return fmt.Errorf("global AGENTS.md would exceed %d-byte limit after appending migrated instructions", coreagents.MaxFileBytes)
					}
					if line, hasSecret := secret.FirstLine(string(combined)); hasSecret {
						return fmt.Errorf("global AGENTS.md line %d looks like a secret; migration refused", line)
					}
					finalData[i] = combined
					continue
				}
				if !errors.Is(lErr, os.ErrNotExist) {
					return lErr
				}
				combined := appendGlobalAgentsSection(nil, globalMarker, fw.data)
				if len(combined) > coreagents.MaxFileBytes {
					return fmt.Errorf("global AGENTS.md would exceed %d-byte limit", coreagents.MaxFileBytes)
				}
				if line, hasSecret := secret.FirstLine(string(combined)); hasSecret {
					return fmt.Errorf("global AGENTS.md line %d looks like a secret; migration refused", line)
				}
				finalData[i] = combined
				continue
			}

			if lErr == nil {
				collisions = append(collisions, fw.relPath)
				continue
			}
			if !errors.Is(lErr, os.ErrNotExist) {
				return lErr
			}
			finalData[i] = fw.data
		}

		if len(collisions) > 0 {
			slices.Sort(collisions)
			return fmt.Errorf("migration refused because destination path(s) already exist: %s", strings.Join(collisions, ", "))
		}

		for i, fw := range plannedWrites {
			if dir := path.Dir(fw.relPath); dir != "." && dir != "" {
				if mkErr := ensureSubdirsNoSymlink(kRoot, dir); mkErr != nil {
					return mkErr
				}
			}
			// Strictly 0644 non-executable atomic write with symlink refusal.
			if wErr := safefs.WriteAtomic(kRoot.Raw(), fw.relPath, finalData[i], 0o644); wErr != nil {
				return wErr
			}
		}
		if srcMoveWrite != nil {
			if dir := path.Dir(srcMoveWrite.relPath); dir != "." && dir != "" {
				if mkErr := ensureSubdirsNoSymlink(kRoot, dir); mkErr != nil {
					return mkErr
				}
			}
			if wErr := safefs.WriteAtomic(kRoot.Raw(), srcMoveWrite.relPath, srcMoveWrite.data, 0o644); wErr != nil {
				return wErr
			}
		}
		return nil
	})
	if changeErr != nil {
		return AgentMigrateResult{}, http.StatusConflict, changeErr
	}

	// Persist pre-migration HEAD SHA and touched paths for clean compensating undo.
	st, has, lErr := s.AgentStates.Load(slug)
	if lErr != nil || !has {
		st = coreagents.SyncState{
			Slug:     slug,
			Provider: view.Config.Provider,
			Files:    make(map[string]coreagents.FileSyncEntry),
		}
	}
	st.LastMigrationUndoSHA = headBefore.Commit
	st.LastMigrationCommitSHA = outcome.SHA
	st.LastMigrationPaths = slices.Clone(commitPaths)
	if saveErr := s.AgentStates.Save(st); saveErr != nil {
		return AgentMigrateResult{}, http.StatusInternalServerError, errors.New("migration committed, but failed to record undo snapshot SHA")
	}

	return AgentMigrateResult{
		Plan:     plan,
		Outcome:  outcome,
		UndoSHA:  headBefore.Commit,
		Paths:    commitPaths,
		MovedSrc: movedSrc,
	}, http.StatusOK, nil
}

// HandleAdminAgentMigrate serves `POST /api/admin/agents/{slug}/migrate`.
func (s *State) HandleAdminAgentMigrate(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	var req AgentMigrateRequest
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid migration request JSON.")
		return
	}
	res, statusCode, mErr := s.ExecuteAgentMigration(r.Context(), CLIActor(auth), slug, req)
	if mErr != nil {
		var ce *ChangeError
		if errors.As(mErr, &ce) {
			WriteChangeError(w, r, ce)
			return
		}
		writeJSONError(w, statusCode, mErr.Error())
		return
	}
	resp := s.savedResponseMap(r.Context(), res.Outcome, res.Paths)
	resp["plan_hash"] = res.Plan.PlanHash
	resp["undo_sha"] = res.UndoSHA
	resp["target"] = res.Plan.Target
	resp["mode"] = res.Plan.Mode.ID()
	resp["moved_source"] = res.MovedSrc
	resp["relink_notices"] = res.Plan.RelinkNotices
	resp["compatibility"] = res.Plan.Compatibility
	writeJSON(w, http.StatusOK, resp)
}

// UndoAgentMigration verifies LastMigrationUndoSHA recorded in
// <stateDir>/agents/<slug>.json and creates a clean compensating git commit
// restoring the exact pre-migration snapshot (NEVER git reset --hard or force-push).
func (s *State) UndoAgentMigration(
	ctx context.Context,
	actor Actor,
	slug kernel.Slug,
) (AgentUndoResult, int, error) {
	_ = ctx
	if s.Writer == nil || s.AgentStates == nil {
		return AgentUndoResult{}, http.StatusForbidden, errors.New("this hub is read-only")
	}

	prelimState, hasState, loadErr := s.AgentStates.Load(slug)
	if loadErr != nil {
		return AgentUndoResult{}, http.StatusInternalServerError, errors.New("failed to load agent workspace state")
	}
	if !hasState || strings.TrimSpace(prelimState.LastMigrationUndoSHA) == "" {
		return AgentUndoResult{}, http.StatusNotFound, fmt.Errorf("no recorded migration undo snapshot for workspace %q", slug)
	}

	lockSlugs := collectUndoLockSlugs(slug, prelimState.LastMigrationPaths)
	heldLocks := slugSet(lockSlugs)
	unlock := s.lockAgentWorkspaces(lockSlugs...)
	defer unlock()

	// Re-load under lock and verify all touched workspace slugs remain covered.
	st, hasState, loadErr := s.AgentStates.Load(slug)
	if loadErr != nil {
		return AgentUndoResult{}, http.StatusInternalServerError, errors.New("failed to load agent workspace state")
	}
	undoSHA := strings.TrimSpace(st.LastMigrationUndoSHA)
	if !hasState || undoSHA == "" {
		return AgentUndoResult{}, http.StatusNotFound, fmt.Errorf("no recorded migration undo snapshot for workspace %q", slug)
	}
	commitSHA := strings.TrimSpace(st.LastMigrationCommitSHA)
	if commitSHA == "" {
		return AgentUndoResult{}, http.StatusConflict, errors.New("recorded migration commit SHA is missing; cannot verify post-migration edits")
	}
	if !allSlugsCovered(collectUndoLockSlugs(slug, st.LastMigrationPaths), heldLocks) {
		return AgentUndoResult{}, http.StatusConflict, errors.New("recorded migration workspace set changed concurrently; retry undo")
	}
	if err := git.CheckOID(undoSHA); err != nil {
		return AgentUndoResult{}, http.StatusConflict, errors.New("recorded migration undo SHA is invalid")
	}
	if err := git.CheckOID(commitSHA); err != nil {
		return AgentUndoResult{}, http.StatusConflict, errors.New("recorded migration commit SHA is invalid")
	}

	repo, repoErr := s.Writer.Repo(s.Sources.Knowledge)
	if repoErr != nil {
		return AgentUndoResult{}, http.StatusInternalServerError, errors.New("failed to open knowledge git repository")
	}
	if !repo.HasCommit(undoSHA) || !repo.HasCommit(commitSHA) {
		return AgentUndoResult{}, http.StatusConflict, errors.New("recorded migration commit or undo snapshot is no longer present in knowledge git")
	}

	affectedPaths := slices.Clone(st.LastMigrationPaths)
	if len(affectedPaths) == 0 {
		if changed, cErr := repo.ChangedPaths(undoSHA, commitSHA); cErr == nil {
			for _, ch := range changed {
				affectedPaths = append(affectedPaths, ch.Path)
			}
		}
	}
	if len(affectedPaths) == 0 {
		return AgentUndoResult{}, http.StatusConflict, errors.New("no migration paths recorded to restore")
	}
	slices.Sort(affectedPaths)
	affectedPaths = slices.Compact(affectedPaths)
	if !allSlugsCovered(collectUndoLockSlugs(slug, affectedPaths), heldLocks) {
		return AgentUndoResult{}, http.StatusConflict, errors.New("recorded migration workspace set changed concurrently; retry undo")
	}

	type restoreOp struct {
		relPath         string
		undoExisted     bool
		undoContent     []byte
		migratedExisted bool
		migratedContent []byte
	}
	ops := make([]restoreOp, 0, len(affectedPaths))
	for _, rel := range affectedPaths {
		if err := coreagents.ValidateRelPath(rel); err != nil {
			return AgentUndoResult{}, http.StatusBadRequest, fmt.Errorf("invalid recorded undo path %q: %w", rel, err)
		}
		undoData, undoExisted, fErr := repo.FileAt(undoSHA, rel, uint64(coreagents.MaxFileBytes))
		if fErr != nil {
			return AgentUndoResult{}, http.StatusInternalServerError, fmt.Errorf("failed to read %q from pre-migration commit", rel)
		}
		migData, migExisted, mErr := repo.FileAt(commitSHA, rel, uint64(coreagents.MaxFileBytes))
		if mErr != nil {
			return AgentUndoResult{}, http.StatusInternalServerError, fmt.Errorf("failed to read %q from migration commit", rel)
		}
		ops = append(ops, restoreOp{
			relPath:         rel,
			undoExisted:     undoExisted,
			undoContent:     undoData,
			migratedExisted: migExisted,
			migratedContent: migData,
		})
	}

	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   affectedPaths,
		Message: fmt.Sprintf("Undo migration for %s agent workspace (restore %s)", slug, undoSHA[:min(12, len(undoSHA))]),
	}}

	outcome, changeErr := CommitAs(s, actor, repos, func() error {
		kRoot, openErr := safefs.OpenRootNoSymlinkAncestors(s.Sources.Knowledge)
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(kRoot.Close()) }()

		// Under GitLock, verify EVERY affected path still matches its exact
		// existence and content at LastMigrationCommitSHA so post-migration
		// edits are never overwritten or deleted.
		var drifted []string
		for _, op := range ops {
			linfo, lErr := kRoot.Lstat(op.relPath)
			if lErr != nil {
				if errors.Is(lErr, os.ErrNotExist) {
					if op.migratedExisted {
						drifted = append(drifted, op.relPath)
					}
					continue
				}
				return lErr
			}
			if linfo.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %s", safefs.ErrSymlink, op.relPath)
			}
			if !op.migratedExisted || !linfo.Mode().IsRegular() {
				drifted = append(drifted, op.relPath)
				continue
			}
			curBytes, rErr := kRoot.ReadFileCapped(op.relPath, int64(coreagents.MaxFileBytes))
			if rErr != nil {
				if errors.Is(rErr, safefs.ErrTooLarge) {
					drifted = append(drifted, op.relPath)
					continue
				}
				return rErr
			}
			if !bytes.Equal(curBytes, op.migratedContent) {
				drifted = append(drifted, op.relPath)
			}
		}
		if len(drifted) > 0 {
			slices.Sort(drifted)
			return fmt.Errorf("cannot undo migration because path(s) were modified after migration: %s", strings.Join(drifted, ", "))
		}

		var removedDirs []string
		for _, op := range ops {
			if op.undoExisted {
				if dir := path.Dir(op.relPath); dir != "." && dir != "" {
					if mkErr := ensureSubdirsNoSymlink(kRoot, dir); mkErr != nil {
						return mkErr
					}
				}
				if wErr := safefs.WriteAtomic(kRoot.Raw(), op.relPath, op.undoContent, 0o644); wErr != nil {
					return wErr
				}
				continue
			}
			linfo, lErr := kRoot.Lstat(op.relPath)
			if lErr != nil {
				if errors.Is(lErr, os.ErrNotExist) {
					continue
				}
				return lErr
			}
			if linfo.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %s", safefs.ErrSymlink, op.relPath)
			}
			if rmErr := kRoot.Remove(op.relPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return rmErr
			}
			if dir := path.Dir(op.relPath); dir != "." && dir != "" {
				removedDirs = append(removedDirs, dir)
			}
		}

		// Prune empty directories created by the undone migration (deepest first),
		// never removing top-level store roots.
		slices.SortFunc(removedDirs, func(a, b string) int {
			if c := cmp.Compare(len(b), len(a)); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
		removedDirs = slices.Compact(removedDirs)
		for _, d := range removedDirs {
			pruneEmptyMigrationDirs(kRoot, d)
		}
		return nil
	})
	if changeErr != nil {
		return AgentUndoResult{}, http.StatusConflict, changeErr
	}

	st.LastMigrationUndoSHA = ""
	st.LastMigrationCommitSHA = ""
	st.LastMigrationPaths = nil
	if saveErr := s.AgentStates.Save(st); saveErr != nil {
		return AgentUndoResult{}, http.StatusInternalServerError, errors.New("undo commit succeeded, but failed to update workspace state")
	}

	return AgentUndoResult{
		Outcome:         outcome,
		RestoredFromSHA: undoSHA,
		RestoredPaths:   affectedPaths,
	}, http.StatusOK, nil
}

func workspaceSlugFromRepoPath(rel string) (kernel.Slug, bool) {
	rest, ok := strings.CutPrefix(rel, coreagents.WorkspacesDir+"/")
	if !ok {
		return "", false
	}
	seg, _, _ := strings.Cut(rest, "/")
	slug, err := kernel.NewSlug(seg)
	if err != nil {
		return "", false
	}
	return slug, true
}

func collectMigrationLockSlugs(sourceSlug kernel.Slug, plan coreagents.MigrationPlan) []kernel.Slug {
	slugs := []kernel.Slug{sourceSlug}
	if plan.Target.Slug != "" {
		slugs = append(slugs, plan.Target.Slug)
	}
	for _, pf := range plan.Files {
		if wsSlug, ok := workspaceSlugFromRepoPath(pf.RelPath); ok {
			slugs = append(slugs, wsSlug)
		}
	}
	return slugs
}

func collectUndoLockSlugs(sourceSlug kernel.Slug, paths []string) []kernel.Slug {
	slugs := []kernel.Slug{sourceSlug}
	for _, p := range paths {
		if wsSlug, ok := workspaceSlugFromRepoPath(p); ok {
			slugs = append(slugs, wsSlug)
		}
	}
	return slugs
}

func slugSet(slugs []kernel.Slug) map[kernel.Slug]struct{} {
	m := make(map[kernel.Slug]struct{}, len(slugs))
	for _, sl := range slugs {
		if sl != "" {
			m[sl] = struct{}{}
		}
	}
	return m
}

func allSlugsCovered(required []kernel.Slug, held map[kernel.Slug]struct{}) bool {
	for _, sl := range required {
		if sl == "" {
			continue
		}
		if _, ok := held[sl]; !ok {
			return false
		}
	}
	return true
}

func appendGlobalAgentsSection(existing []byte, marker string, planned []byte) []byte {
	trimmedExisting := bytes.TrimRight(existing, "\n")
	if len(trimmedExisting) == 0 {
		out := make([]byte, 0, len(marker)+1+len(planned))
		out = append(out, marker...)
		out = append(out, '\n')
		out = append(out, planned...)
		return out
	}
	out := make([]byte, 0, len(trimmedExisting)+2+len(marker)+1+len(planned))
	out = append(out, trimmedExisting...)
	out = append(out, "\n\n"...)
	out = append(out, marker...)
	out = append(out, '\n')
	out = append(out, planned...)
	return out
}

func pruneEmptyMigrationDirs(root *safefs.Root, relDir string) {
	cur := relDir
	for cur != "" && cur != "." && cur != "/" {
		// Never prune top-level Knowledge directories.
		if !strings.Contains(cur, "/") {
			return
		}
		info, err := root.Lstat(cur)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return
		}
		if rmErr := root.Remove(cur); rmErr != nil {
			// Non-empty or permission error: stop climbing.
			return
		}
		cur = path.Dir(cur)
	}
}

// HandleAdminAgentMigrateUndo serves `POST /api/admin/agents/{slug}/migrate/undo`.
func (s *State) HandleAdminAgentMigrateUndo(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	res, statusCode, uErr := s.UndoAgentMigration(r.Context(), CLIActor(auth), slug)
	if uErr != nil {
		var ce *ChangeError
		if errors.As(uErr, &ce) {
			WriteChangeError(w, r, ce)
			return
		}
		writeJSONError(w, statusCode, uErr.Error())
		return
	}
	resp := s.savedResponseMap(r.Context(), res.Outcome, res.RestoredPaths)
	resp["restored_from_sha"] = res.RestoredFromSHA
	resp["restored_paths"] = res.RestoredPaths
	writeJSON(w, http.StatusOK, resp)
}

// ParseMigrationCategoriesSlice parses a list of migration category identifiers.
func ParseMigrationCategoriesSlice(items []string) (coreagents.MigrationCategories, error) {
	return parseMigrationCategoriesSlice(items)
}

// MigrationPlanSummaryMap builds the canonical JSON summary map for a MigrationPlan.
func MigrationPlanSummaryMap(plan coreagents.MigrationPlan) map[string]any {
	return migrationPlanSummaryMap(plan)
}

// BuildPortableBundleZip streams a deterministic secret-free portable .zip
// archive for slug into memory using agents.WritePortableBundleZip.
func (s *State) BuildPortableBundleZip(slug kernel.Slug, cats coreagents.MigrationCategories) ([]byte, int, error) {
	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		return nil, http.StatusNotFound, fmt.Errorf("agent workspace %q was not found", slug)
	}
	var buf bytes.Buffer
	if _, zErr := agents.WritePortableBundleZip(&buf, view, cats); zErr != nil {
		return nil, http.StatusBadRequest, zErr
	}
	return buf.Bytes(), http.StatusOK, nil
}

// HandleAdminAgentBundleZip serves `GET /api/admin/agents/{slug}/bundle.zip`,
// streaming a deterministic secret-free portable `.zip` archive via
// agents.WritePortableBundleZip with safe download headers.
func (s *State) HandleAdminAgentBundleZip(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	cats := coreagents.AllMigrationCategories()
	if rawCats := strings.TrimSpace(r.URL.Query().Get("categories")); rawCats != "" {
		parsedCats, cErr := parseMigrationCategoriesSlice(strings.Split(rawCats, ","))
		if cErr != nil {
			writeJSONError(w, http.StatusBadRequest, cErr.Error())
			return
		}
		cats = parsedCats
	}

	zipBytes, statusCode, zErr := s.BuildPortableBundleZip(slug, cats)
	if zErr != nil {
		writeJSONError(w, statusCode, zErr.Error())
		return
	}

	webauth.MarkNoCompress(w)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-bundle.zip"`, slug))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, wErr := w.Write(zipBytes) // #nosec G705 -- binary application/zip attachment with nosniff header
	ignoreErr(wErr)
}
