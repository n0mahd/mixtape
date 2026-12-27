package hubapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/agents"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// maxAgentSyncBodyBytes caps POST /api/agents/sync request bodies at 4 MiB.
	maxAgentSyncBodyBytes int64 = 4 << 20
	// maxBatchConnectAgents caps POST /api/admin/agents/batch-connect batch size.
	maxBatchConnectAgents = 32
)

// AgentSyncRequest is the JSON payload accepted by `POST /api/agents/sync`.
type AgentSyncRequest struct {
	Slug     string                    `json:"slug"`
	Snapshot coreagents.RemoteSnapshot `json:"snapshot"`
}

// AgentSyncResponse is the JSON payload returned by `POST /api/agents/sync`.
type AgentSyncResponse struct {
	OK            bool                  `json:"ok"`
	Slug          string                `json:"slug"`
	Committed     bool                  `json:"committed"`
	CommitSHA     string                `json:"commit_sha,omitempty"`
	Written       int                   `json:"written"`
	Skipped       int                   `json:"skipped"`
	Conflicted    int                   `json:"conflicted"`
	Removed       int                   `json:"removed"`
	SecretBlocked int                   `json:"secret_blocked"`
	LocalDrift    int                   `json:"local_drift"`
	Warnings      []string              `json:"warnings,omitempty"`
	Conflicts     []coreagents.Conflict `json:"conflicts,omitempty"`
}

// AgentConnectRequest is the JSON payload accepted by `POST /api/admin/agents`.
type AgentConnectRequest struct {
	Slug             string   `json:"slug"`
	Provider         string   `json:"provider"`
	DisplayName      string   `json:"display_name,omitempty"`
	Mode             string   `json:"mode,omitempty"`
	Machine          string   `json:"machine,omitempty"`
	Endpoint         string   `json:"endpoint,omitempty"`
	SecretKey        string   `json:"secret_key,omitempty"`
	ExternalID       string   `json:"external_id,omitempty"`
	Model            string   `json:"model,omitempty"`
	ProviderName     string   `json:"provider_name,omitempty"`
	PollIntervalSecs uint32   `json:"poll_interval_secs,omitempty"`
	AllowTailnet     bool     `json:"allow_tailnet,omitempty"`
	Skills           []string `json:"skills,omitempty"`
	AvatarColor      string   `json:"avatar_color,omitempty"`
	AvatarVariant    string   `json:"avatar_variant,omitempty"`
}

// LockAgentWorkspace acquires a per-workspace mutex on State so sync, connect,
// and remove operations on the same slug serialize cleanly without racing
// between git commits and <stateDir>/agents/<slug>.json state updates.
func (s *State) LockAgentWorkspace(slug kernel.Slug) func() {
	return s.lockAgentWorkspace(slug)
}

// lockAgentWorkspaces acquires per-slug locks in deterministic lexicographical
// order (deduplicated) and unlocks them in reverse order so multi-slug
// operations (batch-connect, migrate, migrate-undo) can never AB-BA deadlock.
func (s *State) lockAgentWorkspaces(slugs ...kernel.Slug) func() {
	if len(slugs) == 0 {
		return func() {}
	}
	sorted := make([]kernel.Slug, 0, len(slugs))
	for _, sl := range slugs {
		if sl != "" {
			sorted = append(sorted, sl)
		}
	}
	slices.SortFunc(sorted, func(a, b kernel.Slug) int {
		return cmp.Compare(string(a), string(b))
	})
	sorted = slices.Compact(sorted)
	unlocks := make([]func(), 0, len(sorted))
	for _, sl := range sorted {
		unlocks = append(unlocks, s.lockAgentWorkspace(sl))
	}
	return func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}
}

// lockAgentWorkspace acquires a per-workspace mutex on State so sync, create,
// and delete operations on the same slug serialize cleanly without racing
// between git commits and <stateDir>/agents/<slug>.json state updates.
func (s *State) lockAgentWorkspace(slug kernel.Slug) func() {
	s.agentLocksMu.Lock()
	if s.agentLocks == nil {
		s.agentLocks = make(map[kernel.Slug]*agentSlugLock)
	}
	entry, ok := s.agentLocks[slug]
	if !ok {
		entry = &agentSlugLock{}
		s.agentLocks[slug] = entry
	}
	entry.refs++
	s.agentLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.agentLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(s.agentLocks, slug)
		}
		s.agentLocksMu.Unlock()
	}
}

func workspaceDirExists(knowledge string, slug kernel.Slug) bool {
	wsParent := filepath.Join(knowledge, coreagents.WorkspacesDir)
	root, err := safefs.OpenRootNoSymlinkAncestors(wsParent)
	if err != nil {
		return false
	}
	defer func() { ignoreErr(root.Close()) }()
	info, statErr := root.Lstat(string(slug))
	return statErr == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

// ---------------------------------------------------------------- Paired Machine Agent Sync API

// HandleAPIAgentsSync handles `POST /api/agents/sync` from paired machines.
// Runs three-way reconciliation strictly in Phase 1 backup-only mode, writes
// changed workspace files atomically via safefs.WriteAtomic in a single git
// commit carrying Mixtape-Change: agent-sync + Mixtape-Agent: <slug>, updates
// out-of-git state under <stateDir>/agents/<slug>.json, and notifies UI streams.
func (s *State) HandleAPIAgentsSync(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.AgentStates == nil {
		writeJSONError(w, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "Unknown client token.")
		return
	}

	var req AgentSyncRequest
	if err := decodeBoundedJSON(r, maxAgentSyncBodyBytes, &req); err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Agent sync snapshot exceeds 4 MiB limit.")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "Invalid agent sync request JSON.")
		return
	}

	slug, err := kernel.NewSlug(strings.TrimSpace(req.Slug))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	if valErr := req.Snapshot.Validate(); valErr != nil {
		writeJSONError(w, http.StatusBadRequest, valErr.Error())
		return
	}
	for _, f := range req.Snapshot.Files {
		if pathErr := coreagents.ValidateIndexedMarkdownPath(f.RelPath); pathErr != nil {
			writeJSONError(w, http.StatusBadRequest, pathErr.Error())
			return
		}
	}

	_, recErr := s.Writer.Clients.Record(client.ID, nil, ClientBuildOf(r.Header))
	ignoreErr(recErr)

	unlock := s.lockAgentWorkspace(slug)
	defer unlock()

	resp, statusCode, errMsg := s.applyAgentPullSnapshotLocked(slug, req.Snapshot)
	if errMsg != "" {
		writeJSONError(w, statusCode, errMsg)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// applyAgentPullSnapshotLocked runs backup-direction 3-way reconciliation,
// commits changed Markdown files atomically with agent-sync trailers, persists
// <stateDir>/agents/<slug>.json, and notifies UI streams. Caller MUST hold
// s.lockAgentWorkspace(slug).
func (s *State) applyAgentPullSnapshotLocked(
	slug kernel.Slug,
	snap coreagents.RemoteSnapshot,
) (AgentSyncResponse, int, string) {
	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		return AgentSyncResponse{}, http.StatusNotFound, fmt.Sprintf("Agent workspace %q is not configured on this hub.", slug)
	}
	if view.Config.Provider == coreagents.ProviderDot {
		return AgentSyncResponse{}, http.StatusBadRequest, "Dot workspaces sync via MCP (backup_agent_workspace) rather than paired-machine pull sync."
	}

	if snap.Provider == "" {
		snap.Provider = view.Config.Provider
	} else if snap.Provider != view.Config.Provider {
		return AgentSyncResponse{}, http.StatusBadRequest, fmt.Sprintf(
			"Snapshot provider %q does not match workspace %q provider %q.",
			snap.Provider, slug, view.Config.Provider,
		)
	}
	now := int64(nowUnix()) //nolint:gosec // current Unix timestamp fits int64
	if snap.FetchedAt <= 0 {
		snap.FetchedAt = now
	}

	var (
		avatarBytes    []byte
		avatarFilename string
	)
	if snap.Avatar != nil {
		var aErr error
		avatarBytes, avatarFilename, aErr = snap.Avatar.DecodeAndValidate()
		if aErr != nil {
			return AgentSyncResponse{}, http.StatusBadRequest, aErr.Error()
		}
	}

	nextCfg := view.Config
	if nextCfg.ExternalID == "" {
		incomingExtID := strings.TrimSpace(snap.ExternalID)
		if incomingExtID == "" {
			incomingExtID = strings.TrimSpace(snap.ResolvedExternalID)
		}
		if incomingExtID != "" && coreagents.ValidateExternalID(incomingExtID) == nil {
			nextCfg.ExternalID = incomingExtID
		}
	}
	if snap.DisplayName != "" {
		cleanName := strings.TrimSpace(snap.DisplayName)
		if cleanName == "" {
			return AgentSyncResponse{}, http.StatusBadRequest, "display_name cannot be whitespace-only"
		}
		if vErr := coreagents.ValidateDisplayName(cleanName); vErr != nil {
			return AgentSyncResponse{}, http.StatusBadRequest, vErr.Error()
		}
		if _, hasSecret := secret.FirstLine(cleanName); hasSecret {
			return AgentSyncResponse{}, http.StatusBadRequest, "display_name looks like a secret and cannot be stored in workspace.toml"
		}
		if cleanName != nextCfg.DisplayName {
			nextCfg.DisplayName = cleanName
		}
	}
	if snap.AvatarColor != "" {
		normColor, okColor := coreagents.NormalizeAvatarColor(snap.AvatarColor)
		if !okColor {
			return AgentSyncResponse{}, http.StatusBadRequest, "avatar_color must be a 6-digit hex color like #3b82f6"
		}
		nextCfg.AvatarColor = normColor
	}
	if snap.AvatarVariant != "" {
		if vErr := coreagents.ValidateAvatarVariant(snap.AvatarVariant); vErr != nil {
			return AgentSyncResponse{}, http.StatusBadRequest, vErr.Error()
		}
		nextCfg.AvatarVariant = snap.AvatarVariant
	}

	wsDir := filepath.Join(s.Sources.Knowledge, coreagents.WorkspacesDir, string(slug))
	var (
		writeAvatar       bool
		removeAvatarFiles []string
	)
	avatarPlanErr := func() error {
		wsRoot, rootErr := safefs.OpenRootNoSymlinkAncestors(wsDir)
		if rootErr != nil {
			return rootErr
		}
		defer func() { ignoreErr(wsRoot.Close()) }()

		allAvatarFiles := [...]string{
			coreagents.AvatarFilePNG,
			coreagents.AvatarFileJPG,
			coreagents.AvatarFileWebP,
		}
		existingAvatar := make(map[string]bool, len(allAvatarFiles))
		for _, name := range allAvatarFiles {
			info, lErr := wsRoot.Lstat(name)
			if lErr != nil {
				if errors.Is(lErr, os.ErrNotExist) {
					continue
				}
				return lErr
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %s", safefs.ErrSymlink, name)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%w: %s", safefs.ErrNotRegular, name)
			}
			existingAvatar[name] = true
		}

		if snap.Avatar != nil {
			nextCfg.AvatarFile = avatarFilename
			if existingAvatar[avatarFilename] {
				curBytes, rErr := wsRoot.ReadFileCapped(avatarFilename, coreagents.MaxAvatarBytes)
				if rErr != nil || !bytes.Equal(curBytes, avatarBytes) {
					writeAvatar = true
				}
			} else {
				writeAvatar = true
			}
			for _, other := range allAvatarFiles {
				if other != avatarFilename && existingAvatar[other] {
					removeAvatarFiles = append(removeAvatarFiles, other)
				}
			}
		} else if snap.AvatarSynced {
			for _, name := range allAvatarFiles {
				if existingAvatar[name] {
					removeAvatarFiles = append(removeAvatarFiles, name)
				}
			}
			nextCfg.AvatarFile = ""
		}
		return nil
	}()
	if avatarPlanErr != nil {
		return AgentSyncResponse{}, http.StatusConflict, "Failed to inspect workspace avatar files safely."
	}

	configChanged := nextCfg.ExternalID != view.Config.ExternalID ||
		nextCfg.DisplayName != view.Config.DisplayName ||
		nextCfg.AvatarColor != view.Config.AvatarColor ||
		nextCfg.AvatarVariant != view.Config.AvatarVariant ||
		nextCfg.AvatarFile != view.Config.AvatarFile
	var formattedCfg string
	if configChanged {
		var fmtErr error
		formattedCfg, fmtErr = coreagents.FormatWorkspaceConfig(nextCfg)
		if fmtErr != nil {
			return AgentSyncResponse{}, http.StatusBadRequest, fmtErr.Error()
		}
	}

	base, hasBase, loadErr := s.AgentStates.Load(slug)
	if loadErr != nil {
		return AgentSyncResponse{}, http.StatusInternalServerError, "Failed to load workspace sync state."
	}
	if !hasBase {
		base = coreagents.SyncState{
			Slug:     slug,
			Provider: view.Config.Provider,
			Files:    make(map[string]coreagents.FileSyncEntry),
		}
	}

	localFiles := workspaceViewToLocalMap(&view)

	// Pull path always runs backup-direction reconciliation (never silently
	// overwrites local hand-edits or pushes upstream during a pull).
	plan := coreagents.Reconcile(base, localFiles, snap, coreagents.SyncModeBackup)

	autoHealScoping := view.Config.ExternalID == "" && nextCfg.ExternalID != "" && snap.CompleteInventory

	var (
		writes        []coreagents.ReconcileAction
		prunePaths    []string
		prunedSet     map[string]struct{}
		skippedCount  int
		conflictCount int
		removedCount  int
		conflicts     []coreagents.Conflict
	)
	for _, act := range plan.Actions {
		switch act.Kind {
		case coreagents.ActionWriteLocal:
			writes = append(writes, act)
		case coreagents.ActionPushRemote:
			skippedCount++
		case coreagents.ActionRecordConflict:
			conflictCount++
			if act.Conflict != nil {
				conflicts = append(conflicts, *act.Conflict)
			}
		case coreagents.ActionMarkRemoteRemoved:
			removedCount++
			if autoHealScoping {
				if localEntry, hasLocal := localFiles[act.RelPath]; hasLocal {
					if baseEntry, hasBaseEntry := base.Files[act.RelPath]; hasBaseEntry &&
						baseEntry.BaseSHA256 != "" &&
						localEntry.EffectiveSHA256() == baseEntry.BaseSHA256 {
						prunePaths = append(prunePaths, act.RelPath)
						if prunedSet == nil {
							prunedSet = make(map[string]struct{})
						}
						prunedSet[act.RelPath] = struct{}{}
					}
				}
			}
		case coreagents.ActionSkipNoop:
			skippedCount++
		}
	}

	var outcome store.ChangeOutcome
	hasChanges := len(writes) > 0 || len(prunePaths) > 0 || configChanged || writeAvatar || len(removeAvatarFiles) > 0
	if hasChanges {
		relRepoPaths := make([]string, 0, len(writes)+len(prunePaths)+len(removeAvatarFiles)+2)
		for _, act := range writes {
			relRepoPaths = append(relRepoPaths, path.Join(coreagents.WorkspacesDir, string(slug), act.RelPath))
		}
		for _, rem := range prunePaths {
			relRepoPaths = append(relRepoPaths, path.Join(coreagents.WorkspacesDir, string(slug), rem))
		}
		if configChanged {
			relRepoPaths = append(relRepoPaths, path.Join(coreagents.WorkspacesDir, string(slug), coreagents.WorkspaceConfigFile))
		}
		if writeAvatar {
			relRepoPaths = append(relRepoPaths, path.Join(coreagents.WorkspacesDir, string(slug), avatarFilename))
		}
		for _, rem := range removeAvatarFiles {
			relRepoPaths = append(relRepoPaths, path.Join(coreagents.WorkspacesDir, string(slug), rem))
		}

		msgText := fmt.Sprintf("Sync %s agent workspace metadata", slug)
		switch {
		case len(writes) > 0 && len(prunePaths) > 0:
			msgText = fmt.Sprintf("Sync %s agent workspace (%d files, pruned %d cross-agent files)", slug, len(writes), len(prunePaths))
		case len(writes) > 0:
			msgText = fmt.Sprintf("Sync %s agent workspace (%d files)", slug, len(writes))
		case len(prunePaths) > 0:
			msgText = fmt.Sprintf("Sync %s agent workspace (pruned %d cross-agent files)", slug, len(prunePaths))
		}
		commitMsg := git.WithAgentSyncTrailer(msgText, string(slug))
		repos := []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   relRepoPaths,
			Message: commitMsg,
		}}

		var changeErr error
		outcome, changeErr = store.RunChangeWith(&s.Writer.GitLock, false, repos, func() error {
			wsRoot, rootErr := safefs.OpenRootNoSymlinkAncestors(wsDir)
			if rootErr != nil {
				return rootErr
			}
			defer func() { ignoreErr(wsRoot.Close()) }()

			for _, act := range writes {
				if dir := path.Dir(act.RelPath); dir != "." && dir != "" {
					if mkErr := ensureSubdirsNoSymlink(wsRoot, dir); mkErr != nil {
						return mkErr
					}
				}
				if wErr := safefs.WriteAtomic(wsRoot.Raw(), act.RelPath, []byte(act.Content), 0o644); wErr != nil {
					return wErr
				}
			}
			for _, rem := range prunePaths {
				if dir := path.Dir(rem); dir != "." && dir != "" {
					if chkErr := verifySubdirsNoSymlink(wsRoot, dir); chkErr != nil {
						return chkErr
					}
				}
				info, lErr := wsRoot.Lstat(rem)
				if lErr != nil {
					if errors.Is(lErr, os.ErrNotExist) {
						continue
					}
					return lErr
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("%w: %s", safefs.ErrSymlink, rem)
				}
				if !info.Mode().IsRegular() {
					return fmt.Errorf("%w: %s", safefs.ErrNotRegular, rem)
				}
				if rmErr := wsRoot.Remove(rem); rmErr != nil {
					return rmErr
				}
			}
			if writeAvatar {
				if info, lErr := wsRoot.Lstat(avatarFilename); lErr == nil {
					if info.Mode()&os.ModeSymlink != 0 {
						return fmt.Errorf("%w: %s", safefs.ErrSymlink, avatarFilename)
					}
					if !info.Mode().IsRegular() {
						return fmt.Errorf("%w: %s", safefs.ErrNotRegular, avatarFilename)
					}
				} else if !errors.Is(lErr, os.ErrNotExist) {
					return lErr
				}
				if wErr := safefs.WriteAtomic(wsRoot.Raw(), avatarFilename, avatarBytes, 0o644); wErr != nil {
					return wErr
				}
			}
			for _, rem := range removeAvatarFiles {
				info, lErr := wsRoot.Lstat(rem)
				if lErr != nil {
					if errors.Is(lErr, os.ErrNotExist) {
						continue
					}
					return lErr
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("%w: %s", safefs.ErrSymlink, rem)
				}
				if !info.Mode().IsRegular() {
					return fmt.Errorf("%w: %s", safefs.ErrNotRegular, rem)
				}
				if rmErr := wsRoot.Remove(rem); rmErr != nil {
					return rmErr
				}
			}
			if configChanged {
				if wErr := safefs.WriteAtomic(wsRoot.Raw(), coreagents.WorkspaceConfigFile, []byte(formattedCfg), 0o644); wErr != nil {
					return wErr
				}
			}
			return nil
		}, s.Writer.Repo)
		if changeErr != nil {
			if !workspaceDirExists(s.Sources.Knowledge, slug) {
				return AgentSyncResponse{}, http.StatusNotFound, fmt.Sprintf("Agent workspace %q is not configured on this hub.", slug)
			}
			base.LastError = "Failed to commit synced workspace files."
			ignoreErr(s.AgentStates.Save(base))
			return AgentSyncResponse{}, http.StatusConflict, "Failed to commit synced workspace files."
		}
	}

	if !workspaceDirExists(s.Sources.Knowledge, slug) {
		return AgentSyncResponse{}, http.StatusNotFound, fmt.Sprintf("Agent workspace %q is not configured on this hub.", slug)
	}
	nextState := buildNextSyncState(base, nextCfg, snap, plan, prunedSet, now)
	if saveErr := s.AgentStates.Save(nextState); saveErr != nil {
		return AgentSyncResponse{}, http.StatusInternalServerError, "Failed to save workspace sync state."
	}

	if outcome.Committed {
		s.Invalidate()
		if s.Writer.Delegation != nil && s.Writer.Delegation.IsActive(nowUnix()) {
			NudgeSync(s)
		}
	} else {
		s.UIEvents.Bump()
	}

	return AgentSyncResponse{
		OK:            true,
		Slug:          string(slug),
		Committed:     outcome.Committed,
		CommitSHA:     outcome.SHA,
		Written:       len(writes),
		Skipped:       skippedCount,
		Conflicted:    conflictCount,
		Removed:       removedCount,
		SecretBlocked: len(plan.SecretBlocks),
		LocalDrift:    len(plan.LocalDrift),
		Warnings:      plan.Warnings,
		Conflicts:     conflicts,
	}, http.StatusOK, ""
}

func buildNextSyncState(
	base coreagents.SyncState,
	cfg coreagents.WorkspaceConfig,
	snap coreagents.RemoteSnapshot,
	plan coreagents.ReconcilePlan,
	prunedPaths map[string]struct{},
	now int64,
) coreagents.SyncState {
	nextFiles := make(map[string]coreagents.FileSyncEntry, len(base.Files)+len(plan.Actions))
	for k, v := range base.Files {
		nextFiles[k] = v
	}

	var conflicts []coreagents.Conflict
	for _, act := range plan.Actions {
		switch act.Kind {
		case coreagents.ActionWriteLocal:
			nextFiles[act.RelPath] = coreagents.FileSyncEntry{
				RelPath:       act.RelPath,
				Kind:          act.FileKind,
				BaseSHA256:    act.SHA256,
				RemoteRev:     act.RemoteRev,
				LastSyncedAt:  now,
				RemoteRemoved: false,
			}
		case coreagents.ActionPushRemote:
			// Phase 1 is backup-only; no remote push baseline updates.
		case coreagents.ActionMarkRemoteRemoved:
			if _, pruned := prunedPaths[act.RelPath]; pruned {
				delete(nextFiles, act.RelPath)
				continue
			}
			entry := nextFiles[act.RelPath]
			entry.RelPath = act.RelPath
			entry.Kind = act.FileKind
			entry.RemoteRemoved = true
			entry.LastSyncedAt = now
			nextFiles[act.RelPath] = entry
		case coreagents.ActionRecordConflict:
			if act.Conflict != nil {
				conflicts = append(conflicts, *act.Conflict)
			}
		case coreagents.ActionSkipNoop:
			if act.SkipReason == coreagents.SkipUnchanged && act.SHA256 != "" && act.RelPath != "" {
				entry := nextFiles[act.RelPath]
				entry.RelPath = act.RelPath
				entry.Kind = act.FileKind
				if entry.BaseSHA256 == "" {
					entry.BaseSHA256 = act.SHA256
				}
				if act.RemoteRev != "" {
					entry.RemoteRev = act.RemoteRev
				}
				entry.LastSyncedAt = now
				nextFiles[act.RelPath] = entry
			}
		}
	}

	slices.SortFunc(conflicts, func(a, b coreagents.Conflict) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})

	extID := snap.ExternalID
	if extID == "" {
		extID = snap.ResolvedExternalID
	}
	if extID == "" {
		extID = cfg.ExternalID
	}
	if extID == "" {
		extID = base.ExternalID
	}

	return coreagents.SyncState{
		Slug:                   cfg.Slug,
		Provider:               cfg.Provider,
		ExternalID:             extID,
		LastSyncAt:             now,
		LastError:              "",
		LastMigrationUndoSHA:   base.LastMigrationUndoSHA,
		LastMigrationCommitSHA: base.LastMigrationCommitSHA,
		LastMigrationPaths:     slices.Clone(base.LastMigrationPaths),
		Files:                  nextFiles,
		Conflicts:              conflicts,
	}
}

func loadWorkspaceViewBySlug(knowledge string, slug kernel.Slug) (coreagents.WorkspaceView, bool) {
	views, _ := store.LoadWorkspaces(knowledge)
	for _, v := range views {
		if v.Config.Slug == slug {
			return v, true
		}
	}
	return coreagents.WorkspaceView{}, false
}

func workspaceViewToLocalMap(v *coreagents.WorkspaceView) map[string]coreagents.LocalFileState {
	out := make(map[string]coreagents.LocalFileState)
	add := func(wf *coreagents.WorkspaceFile) {
		if wf == nil {
			return
		}
		text := string(wf.Body.Raw())
		out[wf.RelPath] = coreagents.LocalFileState{
			RelPath: wf.RelPath,
			Kind:    wf.Kind,
			Content: text,
			SHA256:  coreagents.ContentSHA256(text),
		}
	}
	add(v.Instructions)
	add(v.MCPServers)
	add(v.SkillsDoc)
	for i := range v.Memory {
		add(&v.Memory[i])
	}
	for i := range v.Channels {
		add(&v.Channels[i])
	}
	for i := range v.Routines {
		add(&v.Routines[i])
	}
	for i := range v.ExtraFiles {
		add(&v.ExtraFiles[i])
	}
	return out
}

func workspaceViewAllFiles(v *coreagents.WorkspaceView) []coreagents.WorkspaceFile {
	var files []coreagents.WorkspaceFile
	if v.Instructions != nil {
		files = append(files, *v.Instructions)
	}
	if v.MCPServers != nil {
		files = append(files, *v.MCPServers)
	}
	if v.SkillsDoc != nil {
		files = append(files, *v.SkillsDoc)
	}
	files = append(files, v.Memory...)
	files = append(files, v.Channels...)
	files = append(files, v.Routines...)
	files = append(files, v.ExtraFiles...)
	slices.SortFunc(files, func(a, b coreagents.WorkspaceFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	return files
}

func verifySubdirsNoSymlink(root *safefs.Root, relDir string) error {
	parts := strings.Split(relDir, "/")
	prefix := ""
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("invalid subdirectory segment %q", seg)
		}
		if prefix == "" {
			prefix = seg
		} else {
			prefix = prefix + "/" + seg
		}
		info, err := root.Lstat(prefix)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", safefs.ErrSymlink, prefix)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: %s", safefs.ErrNotDir, prefix)
		}
	}
	return nil
}

func ensureSubdirsNoSymlink(root *safefs.Root, relDir string) error {
	parts := strings.Split(relDir, "/")
	prefix := ""
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("invalid subdirectory segment %q", seg)
		}
		if prefix == "" {
			prefix = seg
		} else {
			prefix = prefix + "/" + seg
		}
		info, err := root.Lstat(prefix)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %s", safefs.ErrSymlink, prefix)
			}
			if !info.IsDir() {
				return fmt.Errorf("%w: %s", safefs.ErrNotDir, prefix)
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if mkErr := root.Mkdir(prefix, 0o750); mkErr != nil {
			return mkErr
		}
	}
	return nil
}

// ---------------------------------------------------------------- Admin JSON APIs (`/api/admin/agents*`)

// HandleAdminAgentsList serves `GET /api/admin/agents`.
func (s *State) HandleAdminAgentsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	args := map[string]any{}
	if p := strings.TrimSpace(r.URL.Query().Get("provider")); p != "" {
		args["provider"] = p
	}
	writeToolOutcomeAsAdmin(w, s.toolListAgentWorkspaces(args))
}

// HandleAdminAgentGet serves `GET /api/admin/agents/{slug}`.
func (s *State) HandleAdminAgentGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	args := map[string]any{
		"slug": r.PathValue("slug"),
	}
	if f := strings.TrimSpace(r.URL.Query().Get("file")); f != "" {
		args["file"] = f
	}
	writeToolOutcomeAsAdmin(w, s.toolReadAgentWorkspace(args))
}

// HandleAdminAgentCreate serves `POST /api/admin/agents` to create or update
// `<knowledge>/workspaces/<slug>/workspace.toml` via one atomic git commit.
func (s *State) HandleAdminAgentCreate(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req AgentConnectRequest
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid agent workspace payload.")
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(req.Slug))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Workspace slug must be lowercase a-z, 0-9, and single hyphens.")
		return
	}
	provider, err := coreagents.ParseProviderKind(req.Provider)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	mode := coreagents.SyncModeBackup
	if strings.TrimSpace(req.Mode) != "" {
		parsedMode, mErr := coreagents.ParseSyncMode(req.Mode)
		if mErr != nil {
			writeJSONError(w, http.StatusBadRequest, mErr.Error())
			return
		}
		if parsedMode != coreagents.SyncModeBackup {
			writeJSONError(w, http.StatusBadRequest, "Only backup mode is supported for agent workspaces right now.")
			return
		}
		mode = parsedMode
	}
	var skillSlugs []kernel.Slug
	for _, rawSkill := range req.Skills {
		sk, skErr := kernel.NewSlug(strings.TrimSpace(rawSkill))
		if skErr != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Invalid skill slug %q.", rawSkill))
			return
		}
		skillSlugs = append(skillSlugs, sk)
	}

	avatarColor := strings.TrimSpace(req.AvatarColor)
	if norm, okColor := coreagents.NormalizeAvatarColor(avatarColor); okColor {
		avatarColor = norm
	}
	cfg := coreagents.WorkspaceConfig{
		Slug:             slug,
		Provider:         provider,
		DisplayName:      strings.TrimSpace(req.DisplayName),
		Mode:             mode,
		Machine:          strings.TrimSpace(req.Machine),
		Endpoint:         strings.TrimSpace(req.Endpoint),
		SecretKey:        strings.TrimSpace(req.SecretKey),
		ExternalID:       strings.TrimSpace(req.ExternalID),
		Model:            strings.TrimSpace(req.Model),
		ProviderName:     strings.TrimSpace(req.ProviderName),
		PollIntervalSecs: req.PollIntervalSecs,
		AllowTailnet:     req.AllowTailnet,
		Skills:           skillSlugs,
		AvatarColor:      avatarColor,
		AvatarVariant:    strings.TrimSpace(req.AvatarVariant),
	}
	if cfg.SecretKey != "" && !coreagents.ValidSecretKeyName(cfg.SecretKey) {
		writeJSONError(w, http.StatusBadRequest, "secret_key must be 1..64 chars of [a-z0-9._-], starting with a-z or 0-9.")
		return
	}
	if valErr := cfg.Validate(); valErr != nil {
		writeJSONError(w, http.StatusBadRequest, valErr.Error())
		return
	}
	formatted, fmtErr := coreagents.FormatWorkspaceConfig(cfg)
	if fmtErr != nil {
		writeJSONError(w, http.StatusBadRequest, fmtErr.Error())
		return
	}

	relConfig := path.Join(coreagents.WorkspacesDir, string(slug), coreagents.WorkspaceConfigFile)
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{relConfig},
		Message: fmt.Sprintf("Connect %s agent workspace (%s)", slug, provider.ID()),
	}}

	unlock := s.lockAgentWorkspace(slug)
	defer unlock()

	outcome, changeErr := CommitAs(s, CLIActor(auth), repos, func() error {
		kRoot, openErr := safefs.OpenRootNoSymlinkAncestors(s.Sources.Knowledge)
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(kRoot.Close()) }()

		wsRelDir := path.Join(coreagents.WorkspacesDir, string(slug))
		if mkErr := ensureSubdirsNoSymlink(kRoot, wsRelDir); mkErr != nil {
			return mkErr
		}
		return safefs.WriteAtomic(kRoot.Raw(), relConfig, []byte(formatted), 0o644)
	})
	if changeErr != nil {
		WriteChangeError(w, r, changeErr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{relConfig})
}

// HandleAdminAgentDelete serves `DELETE /api/admin/agents/{slug}`.
func (s *State) HandleAdminAgentDelete(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}

	unlock := s.lockAgentWorkspace(slug)
	defer unlock()

	wsRelDir := path.Join(coreagents.WorkspacesDir, string(slug))
	wsParent := filepath.Join(s.Sources.Knowledge, coreagents.WorkspacesDir)
	checkRoot, openCheckErr := safefs.OpenRootNoSymlinkAncestors(wsParent)
	if openCheckErr != nil {
		if errors.Is(openCheckErr, os.ErrNotExist) {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Agent workspace %q was not found.", slug))
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "Couldn't inspect agent workspaces directory.")
		return
	}
	_, statErr := checkRoot.Lstat(string(slug))
	ignoreErr(checkRoot.Close())
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Agent workspace %q was not found.", slug))
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "Couldn't inspect agent workspace.")
		return
	}

	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{wsRelDir},
		Message: fmt.Sprintf("Remove %s agent workspace", slug),
	}}
	outcome, changeErr := CommitAs(s, CLIActor(auth), repos, func() error {
		wsRoot, openErr := safefs.OpenRootNoSymlinkAncestors(filepath.Join(s.Sources.Knowledge, coreagents.WorkspacesDir))
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(wsRoot.Close()) }()

		linfo, lErr := wsRoot.Lstat(string(slug))
		if lErr != nil {
			return lErr
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", safefs.ErrSymlink, wsRelDir)
		}
		return wsRoot.RemoveAll(string(slug))
	})
	if changeErr != nil {
		WriteChangeError(w, r, changeErr)
		return
	}
	if s.AgentStates != nil {
		_, delErr := s.AgentStates.Delete(slug)
		ignoreErr(delErr)
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{wsRelDir})
}

// ---------------------------------------------------------------- Read-Only Core MCP Tools (mixtape:read safe)

func (s *State) agentStateMap() map[kernel.Slug]coreagents.SyncState {
	out := make(map[kernel.Slug]coreagents.SyncState)
	if s == nil || s.AgentStates == nil {
		return out
	}
	listed, err := s.AgentStates.List()
	if err != nil {
		return out
	}
	for _, st := range listed {
		out[st.Slug] = st
	}
	return out
}

func summarizeSyncState(st *coreagents.SyncState) map[string]any {
	if st == nil {
		return nil
	}
	return map[string]any{
		"last_sync_at":   st.LastSyncAt,
		"last_error":     st.LastError,
		"external_id":    st.ExternalID,
		"tracked_files":  len(st.Files),
		"conflict_count": len(st.Conflicts),
	}
}

func (s *State) toolListAgentWorkspaces(args map[string]any) ToolOutcome {
	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	providerFilter := strings.ToLower(strings.TrimSpace(strArg(args, "provider")))
	if providerFilter != "" && providerFilter != "all" {
		if _, pErr := coreagents.ParseProviderKind(providerFilter); pErr != nil {
			return toolErr("invalid input", pErr.Error())
		}
	}

	states := s.agentStateMap()
	out := make([]map[string]any, 0, len(cat.Workspaces))
	for i := range cat.Workspaces {
		ws := &cat.Workspaces[i]
		if providerFilter != "" && providerFilter != "all" && ws.Config.Provider.ID() != providerFilter {
			continue
		}
		var statePtr *coreagents.SyncState
		if st, ok := states[ws.Config.Slug]; ok {
			cp := st
			statePtr = &cp
		}
		files := workspaceViewAllFiles(ws)
		out = append(out, map[string]any{
			"slug":               string(ws.Config.Slug),
			"display_name":       ws.Config.EffectiveDisplayName(),
			"provider":           ws.Config.Provider.ID(),
			"mode":               ws.Config.Mode.ID(),
			"machine":            ws.Config.Machine,
			"endpoint":           ws.Config.Endpoint,
			"secret_key":         ws.Config.SecretKey,
			"external_id":        ws.Config.ExternalID,
			"avatar_color":       ws.Config.AvatarColor,
			"avatar_variant":     ws.Config.AvatarVariant,
			"avatar_file":        ws.Config.AvatarFile,
			"model":              ws.Config.Model,
			"provider_name":      ws.Config.ProviderName,
			"poll_interval_secs": ws.Config.EffectivePollIntervalSecs(),
			"allow_tailnet":      ws.Config.AllowTailnet,
			"file_count":         len(files),
			"flag_count":         len(ws.Flags),
			"sync_state":         summarizeSyncState(statePtr),
		})
	}
	return toolOK(map[string]any{
		"count":      len(out),
		"workspaces": out,
	})
}

func (s *State) toolReadAgentWorkspace(args map[string]any) ToolOutcome {
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "slug")))
	if err != nil {
		return toolErr("invalid input", "Agent workspace slug must be lowercase a-z, 0-9, and single hyphens.")
	}
	reqFile := strings.TrimSpace(strArg(args, "file"))
	if reqFile != "" {
		if pErr := coreagents.ValidateRelPath(reqFile); pErr != nil {
			return toolErr("invalid input", pErr.Error())
		}
	}

	cat, err := s.Catalog()
	if err != nil {
		return toolErr("snapshot failed", "Couldn't read the Mixtape store.")
	}
	var ws *coreagents.WorkspaceView
	for i := range cat.Workspaces {
		if cat.Workspaces[i].Config.Slug == slug {
			cp := cat.Workspaces[i]
			ws = &cp
			break
		}
	}
	if ws == nil {
		return toolErr("not found", fmt.Sprintf("Agent workspace %q was not found.", slug))
	}

	var syncState any
	if s.AgentStates != nil {
		if st, ok, lErr := s.AgentStates.Load(slug); lErr == nil && ok {
			syncState = st
		}
	}

	allFiles := workspaceViewAllFiles(ws)
	fileSummaries := make([]map[string]any, 0, len(allFiles))
	var matchedFile *coreagents.WorkspaceFile
	for i := range allFiles {
		f := &allFiles[i]
		fileSummaries = append(fileSummaries, map[string]any{
			"rel_path": f.RelPath,
			"name":     f.Name,
			"kind":     string(f.Kind),
			"sha256":   f.SHA256,
			"flags":    len(f.Flags),
		})
		if reqFile != "" && f.RelPath == reqFile {
			cp := *f
			matchedFile = &cp
		}
	}

	resp := map[string]any{
		"slug":       string(ws.Config.Slug),
		"config":     ws.Config,
		"files":      fileSummaries,
		"flag_count": len(ws.Flags),
		"sync_state": syncState,
	}

	if reqFile != "" {
		if matchedFile != nil {
			resp["file"] = matchedFile.RelPath
			resp["kind"] = string(matchedFile.Kind)
			resp["sha256"] = matchedFile.SHA256
			resp["content"] = string(matchedFile.Body.Raw())
			return toolOK(resp)
		}
		if reqFile == coreagents.WorkspaceConfigFile {
			formatted, fmtErr := coreagents.FormatWorkspaceConfig(ws.Config)
			if fmtErr != nil {
				return toolErr("read error", fmtErr.Error())
			}
			resp["file"] = coreagents.WorkspaceConfigFile
			resp["kind"] = string(coreagents.FileKindMeta)
			resp["sha256"] = coreagents.ContentSHA256(formatted)
			resp["content"] = formatted
			return toolOK(resp)
		}
		return toolErr("not found", fmt.Sprintf("File %q was not found in agent workspace %q.", reqFile, slug))
	}

	return toolOK(resp)
}

// DreamWorkspaceSummary is a read-only summary of a connected agent workspace
// exposed on Dreaming status/admin read paths without ever mutating workspaces.
type DreamWorkspaceSummary struct {
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	Provider    string `json:"provider"`
	Mode        string `json:"mode"`
	FileCount   int    `json:"file_count"`
}

func (s *State) readOnlyDreamWorkspaces() []DreamWorkspaceSummary {
	cat, err := s.Catalog()
	if err != nil || len(cat.Workspaces) == 0 {
		return []DreamWorkspaceSummary{}
	}
	out := make([]DreamWorkspaceSummary, 0, len(cat.Workspaces))
	for i := range cat.Workspaces {
		ws := &cat.Workspaces[i]
		out = append(out, DreamWorkspaceSummary{
			Slug:        string(ws.Config.Slug),
			DisplayName: ws.Config.EffectiveDisplayName(),
			Provider:    ws.Config.Provider.ID(),
			Mode:        ws.Config.Mode.ID(),
			FileCount:   len(workspaceViewAllFiles(ws)),
		})
	}
	return out
}

// ---------------------------------------------------------------- Phase 2 Discovery, Probe, Batch Connect & Hub-Initiated Remote Sync

// WipeableJSONSecret decodes a write-only JSON string into a zeroizable []byte
// buffer so credential values are never held in immutable Go strings.
type WipeableJSONSecret struct {
	buf []byte
}

type wipeableJSONSecret = WipeableJSONSecret

// UnmarshalJSON decodes a JSON string into a wipeable byte buffer.
func (s *WipeableJSONSecret) UnmarshalJSON(data []byte) error {
	s.Clear()
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return errors.New("expected JSON string for secret value")
	}
	inner := trimmed[1 : len(trimmed)-1]
	out := make([]byte, 0, len(inner))
	for i := 0; i < len(inner); {
		b := inner[i]
		if b < 0x20 {
			clear(out)
			return errors.New("unescaped control character in JSON string")
		}
		if b == '"' {
			clear(out)
			return errors.New("unexpected unescaped quote in JSON string")
		}
		if b != '\\' {
			if b < 0x80 {
				out = append(out, b)
				i++
				continue
			}
			r, size := utf8.DecodeRune(inner[i:])
			if r == utf8.RuneError && size == 1 {
				clear(out)
				return errors.New("invalid UTF-8 in JSON string")
			}
			out = append(out, inner[i:i+size]...)
			i += size
			continue
		}
		i++
		if i >= len(inner) {
			clear(out)
			return errors.New("unterminated escape sequence in JSON string")
		}
		switch inner[i] {
		case '"':
			out = append(out, '"')
			i++
		case '\\':
			out = append(out, '\\')
			i++
		case '/':
			out = append(out, '/')
			i++
		case 'b':
			out = append(out, '\b')
			i++
		case 'f':
			out = append(out, '\f')
			i++
		case 'n':
			out = append(out, '\n')
			i++
		case 'r':
			out = append(out, '\r')
			i++
		case 't':
			out = append(out, '\t')
			i++
		case 'u':
			if i+5 > len(inner) {
				clear(out)
				return errors.New("truncated unicode escape in JSON string")
			}
			r1, ok := parseJSONHex4(inner[i+1 : i+5])
			if !ok {
				clear(out)
				return errors.New("invalid unicode escape in JSON string")
			}
			i += 5
			if utf16.IsSurrogate(r1) {
				if r1 >= 0xD800 && r1 <= 0xDBFF && i+6 <= len(inner) && inner[i] == '\\' && inner[i+1] == 'u' {
					if r2, ok2 := parseJSONHex4(inner[i+2 : i+6]); ok2 && r2 >= 0xDC00 && r2 <= 0xDFFF {
						out = utf8.AppendRune(out, utf16.DecodeRune(r1, r2))
						i += 6
						continue
					}
				}
				out = utf8.AppendRune(out, utf8.RuneError)
				continue
			}
			out = utf8.AppendRune(out, r1)
		default:
			clear(out)
			return errors.New("invalid escape sequence in JSON string")
		}
	}
	s.buf = out
	return nil
}

func parseJSONHex4(b []byte) (rune, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v rune
	for _, c := range b {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			v |= rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= rune(c-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}

// Bytes returns the underlying secret bytes (callers must wipe via Clear).
func (s *WipeableJSONSecret) Bytes() []byte {
	if s == nil {
		return nil
	}
	return s.buf
}

// Len returns the byte length of the buffered secret.
func (s *WipeableJSONSecret) Len() int {
	if s == nil {
		return 0
	}
	return len(s.buf)
}

// Clear zeroes and releases the buffered secret bytes.
func (s *WipeableJSONSecret) Clear() {
	if s == nil {
		return
	}
	clear(s.buf)
	s.buf = nil
}

// String redacts the secret when formatted.
func (s WipeableJSONSecret) String() string { return "[REDACTED]" }

// GoString redacts the secret when formatted with %#v.
func (s WipeableJSONSecret) GoString() string { return "wipeableJSONSecret([REDACTED])" }

// AgentProbeRequest is the JSON payload accepted by `POST /api/admin/agents/probe`
// and Hub web platform sign-in probing.
type AgentProbeRequest struct {
	Provider     string             `json:"provider,omitempty"`
	Endpoint     string             `json:"endpoint"`
	AllowTailnet bool               `json:"allow_tailnet,omitempty"`
	SecretKey    string             `json:"secret_key,omitempty"`
	SecretValue  WipeableJSONSecret `json:"secret_value,omitempty"`
	DisplayName  string             `json:"display_name,omitempty"`
	Machine      string             `json:"machine,omitempty"`
}

// AgentProbeResult is returned by ProbeRemoteAgents after successful discovery.
type AgentProbeResult struct {
	Provider     string                       `json:"provider"`
	Endpoint     string                       `json:"endpoint"`
	AllowTailnet bool                         `json:"allow_tailnet"`
	SecretKey    string                       `json:"secret_key"`
	SecretSaved  bool                         `json:"secret_saved"`
	Discovered   []coreagents.DiscoveredAgent `json:"discovered"`
}

// AgentBatchConnectedItem summarizes one workspace created by BatchConnectAgents.
type AgentBatchConnectedItem struct {
	Slug        string `json:"slug"`
	Provider    string `json:"provider"`
	DisplayName string `json:"display_name"`
	Machine     string `json:"machine,omitempty"`
	Endpoint    string `json:"endpoint,omitempty"`
	Synced      *bool  `json:"synced,omitempty"`
	Written     int    `json:"written,omitempty"`
	SyncError   string `json:"sync_error,omitempty"`
}

// AgentBatchConnectResult is returned by BatchConnectAgents.
type AgentBatchConnectResult struct {
	Outcome   store.ChangeOutcome
	Paths     []string
	Connected []AgentBatchConnectedItem
}

// AgentBatchConnectRequest is the JSON payload accepted by `POST /api/admin/agents/batch-connect`.
type AgentBatchConnectRequest struct {
	Agents  []AgentConnectRequest `json:"agents"`
	SyncNow bool                  `json:"sync_now,omitempty"`
}

func (s *State) loadAgentKeystoreSecret(keyName string) (*kernel.SecretString, error) {
	keyName = strings.TrimSpace(keyName)
	if keyName == "" {
		return nil, errors.New("secret_key is empty")
	}
	if !coreagents.ValidSecretKeyName(keyName) || !gateway.ValidKeyName(keyName) {
		return nil, errors.New("invalid keystore secret_key name")
	}
	if s.Gateway == nil || s.Gateway.Keystore() == nil {
		return nil, errors.New("hub keystore is unavailable")
	}
	sb, found, err := s.Gateway.Keystore().Get(keyName)
	if err != nil {
		return nil, errors.New("failed to read secret from hub keystore")
	}
	if !found || sb == nil {
		return nil, fmt.Errorf("keystore key %q was not found", keyName)
	}
	defer sb.Zero()
	return kernel.NewSecretStringBytes(sb.Bytes()), nil
}

// HandleAdminAgentsDiscovered serves `GET /api/admin/agents/discovered`.
func (s *State) HandleAdminAgentsDiscovered(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	args := map[string]any{}
	if p := strings.TrimSpace(r.URL.Query().Get("provider")); p != "" {
		args["provider"] = p
	}
	if m := strings.TrimSpace(r.URL.Query().Get("machine")); m != "" {
		args["machine"] = m
	}
	writeToolOutcomeAsAdmin(w, s.toolListDiscoveredAgents(args))
}

// HandleAdminAgentsProbe serves `POST /api/admin/agents/probe`.
// Validates endpoint SSRF/Tailnet rules, optionally persists a write-only
// secret_value under a validated keystore secret_key (wiped immediately), and
// probes remote agent discovery via RemoteProvider.Discover without ever
// echoing credential values in responses, errors, or logs.
func (s *State) HandleAdminAgentsProbe(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	rawBody, readErr := readBoundedBody(r, DefaultMaxSmallJSONBody)
	defer clear(rawBody)
	if readErr != nil {
		if errors.Is(readErr, ErrBodyTooLarge) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Probe request body exceeds size limit.")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "Invalid probe request JSON.")
		return
	}
	if len(bytes.TrimSpace(rawBody)) == 0 {
		writeJSONError(w, http.StatusBadRequest, "Invalid probe request JSON.")
		return
	}
	var req AgentProbeRequest
	defer req.SecretValue.Clear()
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid probe request JSON.")
		return
	}

	res, statusCode, errMsg := s.ProbeRemoteAgents(r.Context(), req.Provider, req.Endpoint, req.AllowTailnet, req.SecretKey, req.SecretValue.Bytes(), req.DisplayName, req.Machine)
	if errMsg != "" {
		writeJSONError(w, statusCode, errMsg)
		return
	}
	webauth.MarkNoCompress(w)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"provider":     res.Provider,
		"endpoint":     res.Endpoint,
		"secret_key":   res.SecretKey,
		"secret_saved": res.SecretSaved,
		"count":        len(res.Discovered),
		"discovered":   res.Discovered,
	})
}

// ProbeRemoteAgents validates endpoint SSRF/Tailnet rules, constructs an
// ephemeral wiped credential buffer from secretValue (or loads secretKey from
// the Hub keystore), probes RemoteProvider.Discover, and only persists
// secretValue to the Hub keystore AFTER discovery succeeds. Never echoes raw
// credentials in return values or error strings.
func (s *State) ProbeRemoteAgents(
	ctx context.Context,
	rawProvider string,
	rawEndpoint string,
	allowTailnet bool,
	rawSecretKey string,
	secretValue []byte,
	displayName string,
	machine string,
) (AgentProbeResult, int, string) {
	prov := coreagents.ProviderOpenBot
	if strings.TrimSpace(rawProvider) != "" {
		parsed, err := coreagents.ParseProviderKind(rawProvider)
		if err != nil {
			return AgentProbeResult{}, http.StatusBadRequest, err.Error()
		}
		prov = parsed
	}
	if prov == coreagents.ProviderDot {
		return AgentProbeResult{}, http.StatusBadRequest, "Dot connects to Mixtape over MCP and does not support remote probing or polling."
	}
	endpoint := strings.TrimSpace(rawEndpoint)
	if err := coreagents.ValidateEndpointWithOptions(endpoint, allowTailnet); err != nil {
		return AgentProbeResult{}, http.StatusBadRequest, err.Error()
	}

	secretKey := strings.TrimSpace(rawSecretKey)
	var trimmedSecret []byte
	defer func() { clear(trimmedSecret) }()

	var auth *kernel.SecretString
	defer func() {
		if auth != nil {
			auth.Clear()
		}
	}()

	if len(secretValue) > 0 {
		trimmedSecret = append([]byte(nil), bytes.TrimSpace(secretValue)...)
		if len(trimmedSecret) == 0 {
			return AgentProbeResult{}, http.StatusBadRequest, "secret_value cannot be blank or whitespace-only."
		}
		if secretKey == "" {
			return AgentProbeResult{}, http.StatusBadRequest, "secret_key is required when saving secret_value to the hub keystore."
		}
		if !coreagents.ValidSecretKeyName(secretKey) || !gateway.ValidKeyName(secretKey) || secret.LooksLikeSecret(secretKey) {
			return AgentProbeResult{}, http.StatusBadRequest, "secret_key must be 1..64 chars of [a-z0-9._-], starting with a-z or 0-9, and cannot look like a raw secret."
		}
		if s.Gateway == nil || s.Gateway.Keystore() == nil {
			return AgentProbeResult{}, http.StatusNotFound, "Hub keystore is unavailable."
		}
		// Construct ephemeral auth directly from trimmedSecret without mutating
		// the keystore until remote discovery succeeds.
		auth = kernel.NewSecretStringBytes(trimmedSecret)
	} else if secretKey != "" {
		loaded, loadErr := s.loadAgentKeystoreSecret(secretKey)
		if loadErr != nil {
			return AgentProbeResult{}, http.StatusBadRequest, loadErr.Error()
		}
		auth = loaded
	}

	probeCfg := coreagents.WorkspaceConfig{
		Slug:         kernel.Slug("probe"),
		Provider:     prov,
		DisplayName:  strings.TrimSpace(displayName),
		Mode:         coreagents.SyncModeBackup,
		Machine:      strings.TrimSpace(machine),
		Endpoint:     endpoint,
		SecretKey:    secretKey,
		AllowTailnet: allowTailnet,
	}
	discovered, err := agents.NewRemoteProvider(prov).Discover(ctx, probeCfg, auth)
	if err != nil {
		msg := sanitizeRemoteErrMessage(err)
		status := http.StatusBadGateway
		if errors.Is(err, agents.ErrRemoteBlockedIP) || errors.Is(err, agents.ErrRemoteRedirectRefused) {
			status = http.StatusBadRequest
		}
		return AgentProbeResult{}, status, msg
	}

	secretSaved := false
	if len(trimmedSecret) > 0 {
		sb := mcrypto.NewSecretBytes(trimmedSecret)
		setErr := s.Gateway.Keystore().Set(secretKey, sb)
		sb.Zero()
		if setErr != nil {
			return AgentProbeResult{}, http.StatusBadRequest, "Failed to save secret to hub keystore."
		}
		s.Gateway.KeyChanged(secretKey)
		s.UIEvents.Bump()
		secretSaved = true
	}
	if discovered == nil {
		discovered = []coreagents.DiscoveredAgent{}
	}
	return AgentProbeResult{
		Provider:     prov.ID(),
		Endpoint:     endpoint,
		AllowTailnet: allowTailnet,
		SecretKey:    secretKey,
		SecretSaved:  secretSaved,
		Discovered:   discovered,
	}, http.StatusOK, ""
}

func sanitizeRemoteErrMessage(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, agents.ErrRemoteBlockedIP):
		return "Remote endpoint targets a blocked or private IP address."
	case errors.Is(err, agents.ErrRemoteRedirectRefused):
		return "Remote endpoint attempted an HTTP redirect, which is refused for credential safety."
	case errors.Is(err, agents.ErrRemoteResponseTooLarge):
		return "Remote endpoint response exceeded the 4 MiB safety limit."
	case errors.Is(err, agents.ErrPushUnsupported):
		return "Remote endpoint does not support push (HTTP 404/405)."
	case errors.Is(err, agents.ErrPushConflict):
		return "Remote agent files changed concurrently (revision mismatch); pull and retry."
	}
	msg := err.Error()
	if _, hasSecret := secret.FirstLine(msg); hasSecret || secret.LooksLikeSecret(msg) {
		return "Remote agent request failed."
	}
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return msg
}

// HandleAdminAgentsBatchConnect serves `POST /api/admin/agents/batch-connect`,
// atomically creating 1..32 workspace.toml files in ONE git commit using
// DeriveWorkspaceSlug for any omitted slugs, and optionally triggering
// immediate remote sync for endpoint-backed entries.
func (s *State) HandleAdminAgentsBatchConnect(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req AgentBatchConnectRequest
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid batch-connect request JSON.")
		return
	}
	res, statusCode, bErr := s.BatchConnectAgents(r.Context(), CLIActor(auth), req)
	if bErr != nil {
		var ce *ChangeError
		if errors.As(bErr, &ce) {
			WriteChangeError(w, r, ce)
			return
		}
		writeJSONError(w, statusCode, bErr.Error())
		return
	}

	connected := make([]map[string]any, 0, len(res.Connected))
	for _, item := range res.Connected {
		row := map[string]any{
			"slug":         item.Slug,
			"provider":     item.Provider,
			"display_name": item.DisplayName,
			"machine":      item.Machine,
			"endpoint":     item.Endpoint,
		}
		if item.Synced != nil {
			row["synced"] = *item.Synced
			if *item.Synced {
				row["written"] = item.Written
			} else if item.SyncError != "" {
				row["sync_error"] = item.SyncError
			}
		}
		connected = append(connected, row)
	}

	resp := s.savedResponseMap(r.Context(), res.Outcome, res.Paths)
	resp["count"] = len(connected)
	resp["connected"] = connected
	writeJSON(w, http.StatusOK, resp)
}

// BatchConnectAgents atomically creates 1..32 workspace.toml files in ONE git
// commit using DeriveWorkspaceSlug for omitted slugs, and optionally triggers
// immediate remote sync for endpoint-backed entries when req.SyncNow is true.
func (s *State) BatchConnectAgents(
	ctx context.Context,
	actor Actor,
	req AgentBatchConnectRequest,
) (AgentBatchConnectResult, int, error) {
	if s.Writer == nil {
		return AgentBatchConnectResult{}, http.StatusForbidden, errors.New("this hub is read-only")
	}
	if len(req.Agents) == 0 || len(req.Agents) > maxBatchConnectAgents {
		return AgentBatchConnectResult{}, http.StatusBadRequest, fmt.Errorf("give between 1 and %d agents to connect", maxBatchConnectAgents)
	}

	existingViews, _ := store.LoadWorkspaces(s.Sources.Knowledge)
	taken := make(map[kernel.Slug]struct{}, len(existingViews)+len(req.Agents))
	for i := range existingViews {
		taken[existingViews[i].Config.Slug] = struct{}{}
	}

	type preparedConnect struct {
		cfg       coreagents.WorkspaceConfig
		formatted string
		relConfig string
	}
	prepared := make([]preparedConnect, 0, len(req.Agents))
	slugs := make([]kernel.Slug, 0, len(req.Agents))
	paths := make([]string, 0, len(req.Agents))

	for i, item := range req.Agents {
		prov, pErr := coreagents.ParseProviderKind(item.Provider)
		if pErr != nil {
			return AgentBatchConnectResult{}, http.StatusBadRequest, fmt.Errorf("agents[%d]: %s", i, pErr.Error())
		}
		mode := coreagents.SyncModeBackup
		if strings.TrimSpace(item.Mode) != "" {
			parsedMode, mErr := coreagents.ParseSyncMode(item.Mode)
			if mErr != nil {
				return AgentBatchConnectResult{}, http.StatusBadRequest, fmt.Errorf("agents[%d]: %s", i, mErr.Error())
			}
			if parsedMode != coreagents.SyncModeBackup {
				return AgentBatchConnectResult{}, http.StatusBadRequest, fmt.Errorf("agents[%d]: newly connected workspaces start in backup mode", i)
			}
		}

		var slug kernel.Slug
		if rawSlug := strings.TrimSpace(item.Slug); rawSlug != "" {
			parsed, sErr := kernel.NewSlug(rawSlug)
			if sErr != nil {
				return AgentBatchConnectResult{}, http.StatusBadRequest, fmt.Errorf("agents[%d]: invalid slug %q", i, rawSlug)
			}
			if _, exists := taken[parsed]; exists {
				return AgentBatchConnectResult{}, http.StatusConflict, fmt.Errorf("agents[%d]: workspace %q already exists", i, parsed)
			}
			slug = parsed
		} else {
			slug = coreagents.DeriveWorkspaceSlug(strings.TrimSpace(item.DisplayName), strings.TrimSpace(item.ExternalID), taken)
		}
		taken[slug] = struct{}{}

		var skillSlugs []kernel.Slug
		for _, rawSkill := range item.Skills {
			sk, skErr := kernel.NewSlug(strings.TrimSpace(rawSkill))
			if skErr != nil {
				return AgentBatchConnectResult{}, http.StatusBadRequest, fmt.Errorf("agents[%d]: invalid skill slug %q", i, rawSkill)
			}
			skillSlugs = append(skillSlugs, sk)
		}

		avatarColor := strings.TrimSpace(item.AvatarColor)
		if norm, okColor := coreagents.NormalizeAvatarColor(avatarColor); okColor {
			avatarColor = norm
		}
		cfg := coreagents.WorkspaceConfig{
			Slug:             slug,
			Provider:         prov,
			DisplayName:      strings.TrimSpace(item.DisplayName),
			Mode:             mode,
			Machine:          strings.TrimSpace(item.Machine),
			Endpoint:         strings.TrimSpace(item.Endpoint),
			SecretKey:        strings.TrimSpace(item.SecretKey),
			ExternalID:       strings.TrimSpace(item.ExternalID),
			Model:            strings.TrimSpace(item.Model),
			ProviderName:     strings.TrimSpace(item.ProviderName),
			PollIntervalSecs: item.PollIntervalSecs,
			AllowTailnet:     item.AllowTailnet,
			Skills:           skillSlugs,
			AvatarColor:      avatarColor,
			AvatarVariant:    strings.TrimSpace(item.AvatarVariant),
		}
		if cfg.SecretKey != "" && (!coreagents.ValidSecretKeyName(cfg.SecretKey) || secret.LooksLikeSecret(cfg.SecretKey)) {
			return AgentBatchConnectResult{}, http.StatusBadRequest, fmt.Errorf("agents[%d]: invalid keystore secret_key name", i)
		}
		if valErr := cfg.Validate(); valErr != nil {
			return AgentBatchConnectResult{}, http.StatusBadRequest, fmt.Errorf("agents[%d]: %s", i, valErr.Error())
		}
		formatted, fmtErr := coreagents.FormatWorkspaceConfig(cfg)
		if fmtErr != nil {
			return AgentBatchConnectResult{}, http.StatusBadRequest, fmt.Errorf("agents[%d]: %s", i, fmtErr.Error())
		}
		relConfig := path.Join(coreagents.WorkspacesDir, string(slug), coreagents.WorkspaceConfigFile)
		prepared = append(prepared, preparedConnect{cfg: cfg, formatted: formatted, relConfig: relConfig})
		slugs = append(slugs, slug)
		paths = append(paths, relConfig)
	}

	commitMsg := fmt.Sprintf("Connect %d agent workspaces", len(prepared))
	if len(prepared) == 1 {
		commitMsg = fmt.Sprintf("Connect %s agent workspace (%s)", prepared[0].cfg.Slug, prepared[0].cfg.Provider.ID())
	}
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   paths,
		Message: commitMsg,
	}}

	unlock := s.lockAgentWorkspaces(slugs...)
	for _, item := range prepared {
		if workspaceDirExists(s.Sources.Knowledge, item.cfg.Slug) {
			unlock()
			return AgentBatchConnectResult{}, http.StatusConflict, fmt.Errorf("workspace %q already exists", item.cfg.Slug)
		}
	}
	outcome, changeErr := CommitAs(s, actor, repos, func() error {
		kRoot, openErr := safefs.OpenRootNoSymlinkAncestors(s.Sources.Knowledge)
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(kRoot.Close()) }()

		for _, item := range prepared {
			wsRelDir := path.Join(coreagents.WorkspacesDir, string(item.cfg.Slug))
			if mkErr := ensureSubdirsNoSymlink(kRoot, wsRelDir); mkErr != nil {
				return mkErr
			}
			if wErr := safefs.WriteAtomic(kRoot.Raw(), item.relConfig, []byte(item.formatted), 0o644); wErr != nil {
				return wErr
			}
		}
		return nil
	})
	unlock()
	if changeErr != nil {
		return AgentBatchConnectResult{}, http.StatusConflict, changeErr
	}

	connected := make([]AgentBatchConnectedItem, 0, len(prepared))
	for _, item := range prepared {
		row := AgentBatchConnectedItem{
			Slug:        string(item.cfg.Slug),
			Provider:    item.cfg.Provider.ID(),
			DisplayName: item.cfg.EffectiveDisplayName(),
			Machine:     item.cfg.Machine,
			Endpoint:    item.cfg.Endpoint,
		}
		if req.SyncNow && item.cfg.Endpoint != "" {
			syncResp, _, syncErr := s.SyncRemoteAgentWorkspace(ctx, item.cfg.Slug)
			synced := syncErr == ""
			row.Synced = &synced
			if syncErr != "" {
				row.SyncError = syncErr
			} else {
				row.Written = syncResp.Written
			}
		}
		connected = append(connected, row)
	}

	return AgentBatchConnectResult{
		Outcome:   outcome,
		Paths:     paths,
		Connected: connected,
	}, http.StatusOK, nil
}

// SyncRemoteAgentWorkspace performs a Hub-initiated remote pull for an
// endpoint-backed workspace, reading any keystore secret into a wiped buffer,
// fetching via RemoteProvider.Fetch, and applying backup-direction 3-way
// reconciliation under per-slug LockAgentWorkspace.
func (s *State) SyncRemoteAgentWorkspace(ctx context.Context, slug kernel.Slug) (AgentSyncResponse, int, string) {
	if s.Writer == nil || s.AgentStates == nil {
		return AgentSyncResponse{}, http.StatusNotFound, "Not in the mixtape."
	}
	unlock := s.lockAgentWorkspace(slug)
	defer unlock()

	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		return AgentSyncResponse{}, http.StatusNotFound, fmt.Sprintf("Agent workspace %q is not configured on this hub.", slug)
	}
	if view.Config.Provider == coreagents.ProviderDot {
		return AgentSyncResponse{}, http.StatusBadRequest, "Dot workspaces sync via MCP push (backup_agent_workspace) and cannot be pulled remotely."
	}
	if strings.TrimSpace(view.Config.Endpoint) == "" {
		return AgentSyncResponse{}, http.StatusBadRequest, fmt.Sprintf("Agent workspace %q has no remote endpoint configured.", slug)
	}

	var auth *kernel.SecretString
	if view.Config.SecretKey != "" {
		loaded, loadErr := s.loadAgentKeystoreSecret(view.Config.SecretKey)
		if loadErr != nil {
			return AgentSyncResponse{}, http.StatusBadRequest, loadErr.Error()
		}
		auth = loaded
		defer auth.Clear()
	}

	snap, fetchErr := agents.NewRemoteProvider(view.Config.Provider).Fetch(ctx, view.Config, auth)
	if fetchErr != nil {
		errMsg := sanitizeRemoteErrMessage(fetchErr)
		if st, has, lErr := s.AgentStates.Load(slug); lErr == nil {
			if !has {
				st = coreagents.SyncState{
					Slug:     slug,
					Provider: view.Config.Provider,
					Files:    make(map[string]coreagents.FileSyncEntry),
				}
			}
			st.LastError = errMsg
			ignoreErr(s.AgentStates.Save(st))
		}
		status := http.StatusBadGateway
		if errors.Is(fetchErr, agents.ErrRemoteBlockedIP) || errors.Is(fetchErr, agents.ErrRemoteRedirectRefused) {
			status = http.StatusBadRequest
		}
		return AgentSyncResponse{}, status, errMsg
	}

	return s.applyAgentPullSnapshotLocked(slug, snap)
}

// HandleAdminAgentSyncRemote serves `POST /api/admin/agents/{slug}/sync-remote`.
func (s *State) HandleAdminAgentSyncRemote(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	resp, statusCode, errMsg := s.SyncRemoteAgentWorkspace(r.Context(), slug)
	if errMsg != "" {
		writeJSONError(w, statusCode, errMsg)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *State) toolListDiscoveredAgents(args map[string]any) ToolOutcome {
	providerFilter := strings.ToLower(strings.TrimSpace(strArg(args, "provider")))
	if providerFilter != "" && providerFilter != "all" {
		if _, pErr := coreagents.ParseProviderKind(providerFilter); pErr != nil {
			return toolErr("invalid input", pErr.Error())
		}
	}
	machineFilter := strings.TrimSpace(strArg(args, "machine"))

	all := s.DiscoveredAgents()
	out := make([]coreagents.DiscoveredAgent, 0, len(all))
	for _, item := range all {
		if providerFilter != "" && providerFilter != "all" && item.Provider.ID() != providerFilter {
			continue
		}
		if machineFilter != "" && !strings.EqualFold(item.Machine, machineFilter) {
			continue
		}
		out = append(out, item)
	}
	return toolOK(map[string]any{
		"count":      len(out),
		"discovered": out,
	})
}

func (s *State) toolPreviewAgentMigration(args map[string]any) ToolOutcome {
	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "slug")))
	if err != nil {
		return toolErr("invalid input", "Agent workspace slug must be lowercase a-z, 0-9, and single hyphens.")
	}
	targetKind, err := coreagents.ParseMigrationTargetKind(strArg(args, "target"))
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	mode := coreagents.MigrationCopy
	if rawMode := strings.TrimSpace(strArg(args, "mode")); rawMode != "" {
		parsedMode, mErr := coreagents.ParseMigrationMode(rawMode)
		if mErr != nil {
			return toolErr("invalid input", mErr.Error())
		}
		mode = parsedMode
	}
	var targetSlug kernel.Slug
	if rawTargetSlug := strings.TrimSpace(strArg(args, "target_slug")); rawTargetSlug != "" {
		ts, tsErr := kernel.NewSlug(rawTargetSlug)
		if tsErr != nil {
			return toolErr("invalid input", "target_slug must be lowercase a-z, 0-9, and single hyphens.")
		}
		targetSlug = ts
	}

	cats := coreagents.AllMigrationCategories()
	if rawCats, hasCats := strSliceArg(args, "categories"); hasCats {
		parsedCats, cErr := parseMigrationCategoriesSlice(rawCats)
		if cErr != nil {
			return toolErr("invalid input", cErr.Error())
		}
		cats = parsedCats
	}

	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		return toolErr("not found", fmt.Sprintf("Agent workspace %q was not found.", slug))
	}
	plan, pErr := coreagents.PlanMigration(view, coreagents.MigrationTarget{
		Kind:        targetKind,
		Slug:        targetSlug,
		DisplayName: strings.TrimSpace(strArg(args, "display_name")),
		Machine:     strings.TrimSpace(strArg(args, "machine")),
	}, mode, cats)
	if pErr != nil {
		return toolErr("invalid input", pErr.Error())
	}
	return toolOK(migrationPlanSummaryMap(plan))
}

const maxMCPBackupTotalBytes = 8 << 20

type backupWorkspaceFile struct {
	RelPath string
	Kind    coreagents.WorkspaceFileKind
	Content string
	SHA256  string
}

type backupScannerWarning struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Label  string `json:"label"`
	Reason string `json:"reason"`
}

func parseBackupFilesArg(args map[string]any) ([]backupWorkspaceFile, []backupScannerWarning, string, string) {
	raw, exists := args["files"]
	if !exists || raw == nil {
		return nil, nil, "invalid input", "`files` is required and must be a non-empty array of { path, content } objects."
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, nil, "invalid input", "`files` must be an array of { path, content } objects."
	}
	if len(items) == 0 {
		return nil, nil, "invalid input", "`files` must contain at least one Markdown file."
	}
	if len(items) > coreagents.MaxFilesPerWorkspace {
		return nil, nil, "invalid input", fmt.Sprintf("`files` exceeds maximum of %d files per workspace.", coreagents.MaxFilesPerWorkspace)
	}

	files := make([]backupWorkspaceFile, 0, len(items))
	seenExact := make(map[string]struct{}, len(items))
	seenFolded := make(map[string]string, len(items))
	seenDirs := make(map[string]string)
	var totalBytes int64
	var warnings []backupScannerWarning

	for idx, it := range items {
		obj, ook := it.(map[string]any)
		if !ook {
			return nil, nil, "invalid input", fmt.Sprintf("files[%d] must be an object with string path and content.", idx)
		}
		for k := range obj {
			if k != "path" && k != "content" {
				return nil, nil, "invalid input", fmt.Sprintf("files[%d] contains unexpected property %q.", idx, k)
			}
		}
		relPath, pok := obj["path"].(string)
		content, cok := obj["content"].(string)
		if !pok || !cok {
			return nil, nil, "invalid input", fmt.Sprintf("files[%d] must include string path and content.", idx)
		}
		if err := coreagents.ValidateMCPBackupRelPath(relPath); err != nil {
			return nil, nil, "invalid input", err.Error()
		}
		if _, dup := seenExact[relPath]; dup {
			return nil, nil, "invalid input", fmt.Sprintf("duplicate file path %q in backup payload.", relPath)
		}
		lower := strings.ToLower(relPath)
		if other, col := seenFolded[lower]; col {
			return nil, nil, "invalid input", fmt.Sprintf("colliding paths %q and %q differ only in case.", relPath, other)
		}
		if dir, col := seenDirs[lower]; col {
			return nil, nil, "invalid input", fmt.Sprintf("path %q collides with directory %q.", relPath, dir)
		}
		for i := range len(relPath) {
			if relPath[i] != '/' {
				continue
			}
			dir := relPath[:i]
			dirKey := strings.ToLower(dir)
			if file, col := seenFolded[dirKey]; col {
				return nil, nil, "invalid input", fmt.Sprintf("directory %q collides with file %q.", dir, file)
			}
			if existingDir, col := seenDirs[dirKey]; col && existingDir != dir {
				return nil, nil, "invalid input", fmt.Sprintf("directories %q and %q differ only in case.", dir, existingDir)
			}
			seenDirs[dirKey] = dir
		}
		seenExact[relPath] = struct{}{}
		seenFolded[lower] = relPath

		if len(content) > coreagents.MaxFileBytes {
			return nil, nil, "invalid input", fmt.Sprintf("%s exceeds maximum size of %d bytes.", relPath, coreagents.MaxFileBytes)
		}
		if !utf8.ValidString(content) {
			return nil, nil, "invalid input", fmt.Sprintf("%s must be valid UTF-8.", relPath)
		}
		if strings.ContainsRune(content, 0) {
			return nil, nil, "invalid input", fmt.Sprintf("%s cannot contain NUL bytes.", relPath)
		}
		totalBytes += int64(len(content))
		if totalBytes > maxMCPBackupTotalBytes {
			return nil, nil, "invalid input", fmt.Sprintf("backup payload exceeds maximum total size of %d bytes.", maxMCPBackupTotalBytes)
		}

		// Strict zero-secrets gate before writing anything to disk or git.
		// Never echo or log secret values — report only the offending relative path and line.
		if line, hasSecret := secret.FirstLine(content); hasSecret {
			return nil, nil, "secret refused", fmt.Sprintf(
				"Refused backup: %s contains secret-shaped content on line %d. Remove secrets before backing up to Mixtape git.",
				relPath, line,
			)
		}
		flags := scan.Scan(content, scan.FormatMarkdown)
		for _, fl := range flags {
			if fl.Label == scan.LabelSecret {
				return nil, nil, "secret refused", fmt.Sprintf(
					"Refused backup: %s contains secret-shaped content on line %d. Remove secrets before backing up to Mixtape git.",
					relPath, fl.Line,
				)
			}
			warnings = append(warnings, backupScannerWarning{
				File:   relPath,
				Line:   fl.Line,
				Label:  fl.Label,
				Reason: fl.Reason,
			})
		}

		kind, kErr := coreagents.ClassifyWorkspacePath(relPath)
		if kErr != nil {
			return nil, nil, "invalid input", kErr.Error()
		}
		files = append(files, backupWorkspaceFile{
			RelPath: relPath,
			Kind:    kind,
			Content: content,
			SHA256:  coreagents.ContentSHA256(content),
		})
	}

	slices.SortFunc(files, func(a, b backupWorkspaceFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	return files, warnings, "", ""
}

func checkBackupExistingCollisions(submitted []backupWorkspaceFile, keptExisting []string) error {
	if len(keptExisting) == 0 {
		return nil
	}
	keptFolded := make(map[string]string, len(keptExisting))
	keptDirs := make(map[string]string)
	for _, p := range keptExisting {
		keptFolded[strings.ToLower(p)] = p
		for i := range len(p) {
			if p[i] != '/' {
				continue
			}
			dir := p[:i]
			keptDirs[strings.ToLower(dir)] = dir
		}
	}
	for _, f := range submitted {
		lower := strings.ToLower(f.RelPath)
		if other, ok := keptFolded[lower]; ok && other != f.RelPath {
			return fmt.Errorf("path %q collides in case with existing workspace file %q", f.RelPath, other)
		}
		if dir, ok := keptDirs[lower]; ok {
			return fmt.Errorf("path %q collides with existing directory %q", f.RelPath, dir)
		}
		for i := range len(f.RelPath) {
			if f.RelPath[i] != '/' {
				continue
			}
			dir := f.RelPath[:i]
			dirKey := strings.ToLower(dir)
			if file, ok := keptFolded[dirKey]; ok {
				return fmt.Errorf("directory %q collides with existing file %q", dir, file)
			}
			if otherDir, ok := keptDirs[dirKey]; ok && otherDir != dir {
				return fmt.Errorf("directory %q collides in case with existing directory %q", dir, otherDir)
			}
		}
	}
	return nil
}

// toolBackupAgentWorkspace implements the write-scoped Core MCP tool
// `backup_agent_workspace` for OpenAI Dot MCP push backups.
func (s *State) toolBackupAgentWorkspace(machine string, args map[string]any) ToolOutcome {
	if s.Writer == nil {
		return toolErr("read-only", "This hub is read-only.")
	}

	slug, err := kernel.NewSlug(strings.TrimSpace(strArg(args, "slug")))
	if err != nil {
		return toolErr("invalid input", "Agent workspace slug must be lowercase a-z, 0-9, and single hyphens.")
	}

	var (
		hasDisplayName bool
		displayName    string
	)
	if rawDN, exists := args["display_name"]; exists && rawDN != nil {
		dn, ok := rawDN.(string)
		if !ok {
			return toolErr("invalid input", "`display_name` must be a string.")
		}
		displayName = strings.TrimSpace(dn)
		hasDisplayName = displayName != ""
	}

	replaceMissing := false
	if rawRM, exists := args["replace_missing"]; exists && rawRM != nil {
		rm, ok := rawRM.(bool)
		if !ok {
			return toolErr("invalid input", "`replace_missing` must be a boolean.")
		}
		replaceMissing = rm
	}

	// Validate all submitted files and enforce strict secret refusal BEFORE
	// touching disk or git.
	submitted, scannerWarnings, errReason, errMsg := parseBackupFilesArg(args)
	if errMsg != "" {
		return toolErr(errReason, errMsg)
	}

	unlock := s.lockAgentWorkspace(slug)
	defer unlock()

	dirExists := workspaceDirExists(s.Sources.Knowledge, slug)
	existingView, loaded := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if dirExists && !loaded {
		return toolErr("workspace conflict", fmt.Sprintf("Agent workspace %q already exists on disk with an unreadable workspace.toml and cannot be overwritten.", slug))
	}
	if loaded && existingView.Config.Provider != coreagents.ProviderDot {
		return toolErr("provider mismatch", fmt.Sprintf(
			"Refused backup: workspace %q belongs to %s; backup_agent_workspace only writes Dot workspaces and never overwrites another platform.",
			slug, existingView.Config.Provider.DisplayName(),
		))
	}

	created := !loaded
	var cfg coreagents.WorkspaceConfig
	cfgChanged := false
	if created {
		cfg = coreagents.WorkspaceConfig{
			Slug:        slug,
			Provider:    coreagents.ProviderDot,
			DisplayName: displayName,
			Mode:        coreagents.SyncModeBackup,
		}
		cfgChanged = true
	} else {
		cfg = existingView.Config
		if hasDisplayName && displayName != cfg.DisplayName {
			cfg.DisplayName = displayName
			cfgChanged = true
		}
	}
	if valErr := cfg.Validate(); valErr != nil {
		return toolErr("invalid input", valErr.Error())
	}
	var formattedCfg string
	if cfgChanged {
		var fmtErr error
		formattedCfg, fmtErr = coreagents.FormatWorkspaceConfig(cfg)
		if fmtErr != nil {
			return toolErr("invalid input", fmtErr.Error())
		}
	}

	submittedSet := make(map[string]struct{}, len(submitted))
	for _, f := range submitted {
		submittedSet[f.RelPath] = struct{}{}
	}

	var (
		removePaths  []string
		keptExisting []string
	)
	if loaded {
		for _, ef := range workspaceViewAllFiles(&existingView) {
			if _, inBatch := submittedSet[ef.RelPath]; inBatch {
				continue
			}
			if replaceMissing {
				removePaths = append(removePaths, ef.RelPath)
			} else {
				keptExisting = append(keptExisting, ef.RelPath)
			}
		}
		slices.Sort(removePaths)
	}

	if err := checkBackupExistingCollisions(submitted, keptExisting); err != nil {
		return toolErr("invalid input", err.Error())
	}
	if len(keptExisting)+len(submitted) > coreagents.MaxFilesPerWorkspace {
		return toolErr("invalid input", fmt.Sprintf(
			"backup would leave %d files in workspace %q (limit %d).",
			len(keptExisting)+len(submitted), slug, coreagents.MaxFilesPerWorkspace,
		))
	}

	wsRelDir := path.Join(coreagents.WorkspacesDir, string(slug))
	relRepoPaths := make([]string, 0, len(submitted)+len(removePaths)+1)
	if cfgChanged {
		relRepoPaths = append(relRepoPaths, path.Join(wsRelDir, coreagents.WorkspaceConfigFile))
	}
	writtenPaths := make([]string, 0, len(submitted))
	for _, f := range submitted {
		writtenPaths = append(writtenPaths, f.RelPath)
		relRepoPaths = append(relRepoPaths, path.Join(wsRelDir, f.RelPath))
	}
	for _, rem := range removePaths {
		relRepoPaths = append(relRepoPaths, path.Join(wsRelDir, rem))
	}

	commitTitle := fmt.Sprintf("Back up %s Dot workspace (%d files)", slug, len(submitted))
	if created {
		commitTitle = fmt.Sprintf("Create and back up %s Dot workspace (%d files)", slug, len(submitted))
	} else if len(removePaths) > 0 {
		commitTitle = fmt.Sprintf("Back up %s Dot workspace (%d files, removed %d)", slug, len(submitted), len(removePaths))
	}
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   relRepoPaths,
		Message: commitTitle,
	}}

	outcome, changeErr := CommitAs(s, AgentActor(machine), repos, func() error {
		kRoot, openErr := safefs.OpenRootNoSymlinkAncestors(s.Sources.Knowledge)
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(kRoot.Close()) }()

		if mkErr := ensureSubdirsNoSymlink(kRoot, wsRelDir); mkErr != nil {
			return mkErr
		}
		if cfgChanged {
			relCfg := path.Join(wsRelDir, coreagents.WorkspaceConfigFile)
			if wErr := safefs.WriteAtomic(kRoot.Raw(), relCfg, []byte(formattedCfg), 0o644); wErr != nil {
				return wErr
			}
		}

		wsRoot, wsErr := safefs.OpenRootNoSymlinkAncestors(filepath.Join(s.Sources.Knowledge, wsRelDir))
		if wsErr != nil {
			return wsErr
		}
		defer func() { ignoreErr(wsRoot.Close()) }()

		for _, f := range submitted {
			if dir := path.Dir(f.RelPath); dir != "." && dir != "" {
				if mkErr := ensureSubdirsNoSymlink(wsRoot, dir); mkErr != nil {
					return mkErr
				}
			}
			if wErr := safefs.WriteAtomic(wsRoot.Raw(), f.RelPath, []byte(f.Content), 0o644); wErr != nil {
				return wErr
			}
		}
		for _, rem := range removePaths {
			if dir := path.Dir(rem); dir != "." && dir != "" {
				if chkErr := verifySubdirsNoSymlink(wsRoot, dir); chkErr != nil {
					return chkErr
				}
			}
			info, lErr := wsRoot.Lstat(rem)
			if lErr != nil {
				if errors.Is(lErr, os.ErrNotExist) {
					continue
				}
				return lErr
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %s", safefs.ErrSymlink, rem)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%w: %s", safefs.ErrNotRegular, rem)
			}
			if rmErr := wsRoot.Remove(rem); rmErr != nil {
				return rmErr
			}
		}
		return nil
	})
	if changeErr != nil {
		return toolErr("commit failed", changeErr.Error())
	}

	now := int64(nowUnix()) //nolint:gosec // current Unix timestamp fits int64
	if s.AgentStates != nil {
		nextState, hasState, loadErr := s.AgentStates.Load(slug)
		if loadErr != nil || !hasState {
			nextState = coreagents.SyncState{
				Slug:     slug,
				Provider: coreagents.ProviderDot,
				Files:    make(map[string]coreagents.FileSyncEntry),
			}
		}
		if nextState.Files == nil {
			nextState.Files = make(map[string]coreagents.FileSyncEntry)
		}
		for _, rem := range removePaths {
			delete(nextState.Files, rem)
		}
		for _, f := range submitted {
			nextState.Files[f.RelPath] = coreagents.FileSyncEntry{
				RelPath:       f.RelPath,
				Kind:          f.Kind,
				BaseSHA256:    f.SHA256,
				LastSyncedAt:  now,
				RemoteRemoved: false,
			}
		}
		nextState.Provider = coreagents.ProviderDot
		nextState.LastSyncAt = now
		nextState.LastError = ""
		nextState.Conflicts = nil
		if saveErr := s.AgentStates.Save(nextState); saveErr != nil {
			return toolErr("state save failed", "Committed workspace backup to git, but failed to save sync metadata.")
		}
	}

	// Bump snapshot and UI event generations after saving AgentStates so /agents
	// HTML micro-caches reflect the updated backup timestamp immediately.
	s.Invalidate()
	if outcome.Committed && s.Writer.Delegation != nil && s.Writer.Delegation.IsActive(nowUnix()) {
		NudgeSync(s)
	}

	hubURL := "/agents/" + string(slug)
	if origin := strings.TrimRight(s.Writer.CurrentOrigin(), "/"); origin != "" {
		hubURL = origin + hubURL
	}
	var commitSHA any
	if outcome.Committed && outcome.SHA != "" {
		commitSHA = outcome.SHA
	}
	resp := map[string]any{
		"ok":              true,
		"slug":            string(slug),
		"provider":        coreagents.ProviderDot.ID(),
		"display_name":    cfg.EffectiveDisplayName(),
		"created":         created,
		"committed":       outcome.Committed,
		"commit_sha":      commitSHA,
		"written":         len(submitted),
		"removed":         len(removePaths),
		"replace_missing": replaceMissing,
		"file_count":      len(keptExisting) + len(submitted),
		"files":           writtenPaths,
		"hub_url":         hubURL,
	}
	if len(removePaths) > 0 {
		resp["removed_files"] = removePaths
	}
	if len(scannerWarnings) > 0 {
		resp["scanner_warnings"] = scannerWarnings
	}
	return toolOK(resp)
}
