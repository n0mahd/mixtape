package hubapi

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	// maxAgentSyncBodyBytes caps POST /api/agents/sync request bodies at 4 MiB.
	maxAgentSyncBodyBytes int64 = 4 << 20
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
}

// LockAgentWorkspace acquires a per-workspace mutex on State so sync, connect,
// and remove operations on the same slug serialize cleanly without racing
// between git commits and <stateDir>/agents/<slug>.json state updates.
func (s *State) LockAgentWorkspace(slug kernel.Slug) func() {
	return s.lockAgentWorkspace(slug)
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

	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Agent workspace %q is not configured on this hub.", slug))
		return
	}

	snap := req.Snapshot
	if snap.Provider == "" {
		snap.Provider = view.Config.Provider
	} else if snap.Provider != view.Config.Provider {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf(
			"Snapshot provider %q does not match workspace %q provider %q.",
			snap.Provider, slug, view.Config.Provider,
		))
		return
	}
	now := int64(nowUnix()) //nolint:gosec // current Unix timestamp fits int64
	if snap.FetchedAt <= 0 {
		snap.FetchedAt = now
	}

	base, hasBase, loadErr := s.AgentStates.Load(slug)
	if loadErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to load workspace sync state.")
		return
	}
	if !hasBase {
		base = coreagents.SyncState{
			Slug:     slug,
			Provider: view.Config.Provider,
			Files:    make(map[string]coreagents.FileSyncEntry),
		}
	}

	localFiles := workspaceViewToLocalMap(&view)

	// Phase 1 invariant: strictly backup-only reconciliation.
	plan := coreagents.Reconcile(base, localFiles, snap, coreagents.SyncModeBackup)

	var (
		writes        []coreagents.ReconcileAction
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
			// Backup mode never pushes; treat defensively as skipped.
			skippedCount++
		case coreagents.ActionRecordConflict:
			conflictCount++
			if act.Conflict != nil {
				conflicts = append(conflicts, *act.Conflict)
			}
		case coreagents.ActionMarkRemoteRemoved:
			removedCount++
		case coreagents.ActionSkipNoop:
			skippedCount++
		}
	}

	var outcome store.ChangeOutcome
	if len(writes) > 0 {
		relRepoPaths := make([]string, 0, len(writes))
		for _, act := range writes {
			relRepoPaths = append(relRepoPaths, path.Join(coreagents.WorkspacesDir, string(slug), act.RelPath))
		}
		commitMsg := git.WithAgentSyncTrailer(
			fmt.Sprintf("Sync %s agent workspace (%d files)", slug, len(writes)),
			string(slug),
		)
		repos := []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   relRepoPaths,
			Message: commitMsg,
		}}

		wsDir := filepath.Join(s.Sources.Knowledge, coreagents.WorkspacesDir, string(slug))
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
			return nil
		}, s.Writer.Repo)
		if changeErr != nil {
			if !workspaceDirExists(s.Sources.Knowledge, slug) {
				writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Agent workspace %q is not configured on this hub.", slug))
				return
			}
			base.LastError = "Failed to commit synced workspace files."
			ignoreErr(s.AgentStates.Save(base))
			writeJSONError(w, http.StatusConflict, "Failed to commit synced workspace files.")
			return
		}
	}

	if !workspaceDirExists(s.Sources.Knowledge, slug) {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Agent workspace %q is not configured on this hub.", slug))
		return
	}
	nextState := buildNextSyncState(base, view.Config, snap, plan, now)
	if saveErr := s.AgentStates.Save(nextState); saveErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to save workspace sync state.")
		return
	}

	if outcome.Committed {
		s.Invalidate()
		if s.Writer.Delegation != nil && s.Writer.Delegation.IsActive(nowUnix()) {
			NudgeSync(s)
		}
	} else {
		s.UIEvents.Bump()
	}

	writeJSON(w, http.StatusOK, AgentSyncResponse{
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
	})
}

func buildNextSyncState(
	base coreagents.SyncState,
	cfg coreagents.WorkspaceConfig,
	snap coreagents.RemoteSnapshot,
	plan coreagents.ReconcilePlan,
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
		extID = cfg.ExternalID
	}
	if extID == "" {
		extID = base.ExternalID
	}

	return coreagents.SyncState{
		Slug:       cfg.Slug,
		Provider:   cfg.Provider,
		ExternalID: extID,
		LastSyncAt: now,
		LastError:  "",
		Files:      nextFiles,
		Conflicts:  conflicts,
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
