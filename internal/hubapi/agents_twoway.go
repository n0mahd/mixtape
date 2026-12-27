package hubapi

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/agents"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	agentPushQueueSubdir    = "push-queue"
	agentPushQueueTTLSecs   = 15 * 60 // 15-minute TTL for owner-confirmed local push payloads
	maxQueuedPushPayloads   = 64
	maxPushPayloadFileBytes = 4 << 20
)

// ConfirmAgentTwoWay returns the passkey confirmation action name for upgrading
// workspace slug to two-way sync mode.
func ConfirmAgentTwoWay(slug kernel.Slug) string {
	return "agent_two_way:" + string(slug)
}

// AgentModeRequest is the JSON payload accepted by `POST /api/admin/agents/{slug}/mode`.
type AgentModeRequest struct {
	Mode         string `json:"mode"`
	Confirm      bool   `json:"confirm,omitempty"`
	CSRF         string `json:"csrf,omitempty"`
	PasskeyGrant string `json:"passkey_grant,omitempty"`
}

// AgentModeUpdateOptions controls trust-asymmetry checks for SetAgentSyncMode.
type AgentModeUpdateOptions struct {
	Confirm         bool
	PasskeyVerified bool
}

// ErrAgentModeNeedsPasskey indicates upgrading a workspace to two-way sync
// requires owner passkey confirmation (trust asymmetry: CLI tokens can always
// downgrade to backup, never silently upgrade to two-way).
var ErrAgentModeNeedsPasskey = errors.New("enabling two-way sync requires owner passkey confirmation on the hub")

// SetAgentSyncMode switches slug between SyncModeBackup and SyncModeTwoWay
// with strict trust asymmetry (shared by Slice 2 Admin API and Slice 3 Web UI):
//   - Downgrading (two-way -> backup) is allowed immediately on owner CLI or
//     owner browser session without extra confirmation.
//   - Upgrading (backup -> two-way) requires explicit owner confirmation
//     (opts.Confirm == true) AND a verified owner passkey check
//     (opts.PasskeyVerified == true).
func (s *State) SetAgentSyncMode(
	ctx context.Context,
	actor Actor,
	slug kernel.Slug,
	targetMode coreagents.SyncMode,
	opts AgentModeUpdateOptions,
) (store.ChangeOutcome, coreagents.WorkspaceConfig, int, error) {
	_ = ctx
	if s.Writer == nil {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusForbidden, errors.New("this hub is read-only")
	}
	if !targetMode.Valid() {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusBadRequest, fmt.Errorf("invalid sync mode %q", targetMode)
	}

	unlock := s.lockAgentWorkspace(slug)
	defer unlock()

	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusNotFound, fmt.Errorf("agent workspace %q was not found", slug)
	}

	if targetMode == coreagents.SyncModeTwoWay && view.Config.Mode != coreagents.SyncModeTwoWay {
		if view.Config.Provider == coreagents.ProviderDot {
			return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusBadRequest, errors.New("dot workspaces use MCP push backups and do not support two-way sync")
		}
		if !opts.Confirm {
			return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusBadRequest, errors.New("enabling two-way sync requires explicit confirmation (confirm=true)")
		}
		if !opts.PasskeyVerified {
			return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusForbidden, ErrAgentModeNeedsPasskey
		}
	}

	if view.Config.Mode == targetMode {
		return store.ChangeOutcome{}, view.Config, http.StatusOK, nil
	}

	nextCfg := view.Config
	nextCfg.Mode = targetMode
	formatted, fmtErr := coreagents.FormatWorkspaceConfig(nextCfg)
	if fmtErr != nil {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusBadRequest, fmtErr
	}

	relConfig := path.Join(coreagents.WorkspacesDir, string(slug), coreagents.WorkspaceConfigFile)
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{relConfig},
		Message: fmt.Sprintf("Set %s agent workspace sync mode to %s", slug, targetMode.ID()),
	}}

	outcome, changeErr := CommitAs(s, actor, repos, func() error {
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
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusConflict, changeErr
	}
	return outcome, nextCfg, http.StatusOK, nil
}

// HandleAdminAgentMode serves `POST /api/admin/agents/{slug}/mode`.
// Accepts either an owner passkey browser session (+ CSRF, required for
// upgrading backup -> two-way) or a CLI admin token (permitted for downgrading
// two-way -> backup; upgrading via CLI token alone returns 403 needs_passkey).
func (s *State) HandleAdminAgentMode(w http.ResponseWriter, r *http.Request) {
	// Authenticate BEFORE reading/decoding the request body so unauthenticated
	// malformed requests always return 401/403 rather than 400.
	var (
		hasOwnerSession bool
		cliAuth         webauth.CLIAuth
	)
	if s.Writer != nil && s.Writer.Auth != nil {
		_, _, hasOwnerSession = s.Writer.Auth.SessionWithKey(r.Header)
	}
	if !hasOwnerSession {
		var okCLI bool
		cliAuth, okCLI = s.requireCLI(w, r)
		if !okCLI {
			return
		}
	}

	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	var req AgentModeRequest
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid mode change request JSON.")
		return
	}
	targetMode, mErr := coreagents.ParseSyncMode(req.Mode)
	if mErr != nil {
		writeJSONError(w, http.StatusBadRequest, mErr.Error())
		return
	}

	var (
		actor           Actor
		passkeyVerified bool
	)
	if hasOwnerSession {
		csrf := strings.TrimSpace(r.Header.Get("X-Mixtape-CSRF"))
		if csrf == "" {
			csrf = strings.TrimSpace(req.CSRF)
		}
		if csrf != "" {
			if sessKey, _, okSess := s.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.Writer.CurrentOrigin(), csrf); okSess {
				actor = OwnerActor(r.Header, csrf)
				if req.PasskeyGrant != "" {
					passkeyVerified = s.Writer.Auth.UseGrant(req.PasskeyGrant, sessKey, ConfirmAgentTwoWay(slug))
				}
				if !passkeyVerified {
					passkeyVerified = s.Writer.Auth.IsVerified(sessKey)
				}
			}
		}
		if actor.Kind == 0 {
			if tok, okTok := bearerFromHeader(r.Header); okTok && tok != "" {
				var okCLI bool
				cliAuth, okCLI = s.requireCLI(w, r)
				if !okCLI {
					return
				}
				actor = CLIActor(cliAuth)
			} else {
				writeJSONError(w, http.StatusForbidden, "Valid CSRF token and same-origin request required.")
				return
			}
		}
	} else {
		actor = CLIActor(cliAuth)
	}

	outcome, nextCfg, statusCode, modeErr := s.SetAgentSyncMode(r.Context(), actor, slug, targetMode, AgentModeUpdateOptions{
		Confirm:         req.Confirm,
		PasskeyVerified: passkeyVerified,
	})
	if modeErr != nil {
		if errors.Is(modeErr, ErrAgentModeNeedsPasskey) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error":         modeErr.Error(),
				"needs_passkey": true,
			})
			return
		}
		var ce *ChangeError
		if errors.As(modeErr, &ce) {
			WriteChangeError(w, r, ce)
			return
		}
		writeJSONError(w, statusCode, modeErr.Error())
		return
	}

	relConfig := path.Join(coreagents.WorkspacesDir, string(slug), coreagents.WorkspaceConfigFile)
	resp := s.savedResponseMap(r.Context(), outcome, []string{relConfig})
	resp["slug"] = string(slug)
	resp["mode"] = nextCfg.Mode.ID()
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------- Per-Agent Skills Assignment

// AgentSkillsRequest is the JSON payload accepted by `PUT /api/admin/agents/{slug}/skills`.
type AgentSkillsRequest struct {
	Skills []string `json:"skills"`
	CSRF   string   `json:"csrf,omitempty"`
}

// SetAgentWorkspaceSkills validates, deduplicates, sorts (bounded by
// coreagents.MaxSkills), and commits `skills = [...]` in
// `<knowledge>/workspaces/<slug>/workspace.toml` atomically in git with
// `Mixtape-Change: agent-skills`.
func (s *State) SetAgentWorkspaceSkills(
	ctx context.Context,
	actor Actor,
	slug kernel.Slug,
	rawSkills []string,
) (store.ChangeOutcome, coreagents.WorkspaceConfig, int, error) {
	_ = ctx
	if s.Writer == nil {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusForbidden, errors.New("this hub is read-only")
	}
	if authErr := actor.Authorise(s); authErr != nil {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusForbidden, authErr
	}
	validSlug, slugErr := kernel.NewSlug(string(slug))
	if slugErr != nil {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusBadRequest, fmt.Errorf("invalid workspace slug %q: %w", slug, slugErr)
	}
	if len(rawSkills) > coreagents.MaxSkills {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusBadRequest, fmt.Errorf("skills list exceeds maximum of %d entries", coreagents.MaxSkills)
	}

	normalized := make([]kernel.Slug, 0, len(rawSkills))
	for _, rawSkill := range rawSkills {
		sk, skErr := kernel.NewSlug(strings.TrimSpace(rawSkill))
		if skErr != nil {
			return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusBadRequest, fmt.Errorf("invalid skill slug %q: %w", rawSkill, skErr)
		}
		if _, hasSecret := secret.FirstLine(string(sk)); hasSecret {
			return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusBadRequest, errors.New("skill slug looks like a secret")
		}
		normalized = append(normalized, sk)
	}
	slices.SortFunc(normalized, func(a, b kernel.Slug) int {
		return cmp.Compare(string(a), string(b))
	})
	normalized = slices.Compact(normalized)
	if len(normalized) == 0 {
		normalized = nil
	}

	unlock := s.lockAgentWorkspace(validSlug)
	defer unlock()

	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, validSlug)
	if !found {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusNotFound, fmt.Errorf("agent workspace %q was not found", validSlug)
	}
	if slices.Equal(view.Config.Skills, normalized) {
		return store.ChangeOutcome{}, view.Config, http.StatusOK, nil
	}

	nextCfg := view.Config
	nextCfg.Skills = normalized
	formatted, fmtErr := coreagents.FormatWorkspaceConfig(nextCfg)
	if fmtErr != nil {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusBadRequest, fmtErr
	}

	relConfig := path.Join(coreagents.WorkspacesDir, string(validSlug), coreagents.WorkspaceConfigFile)
	commitMsg := formatAgentSkillsCommitMessage(actor, validSlug, len(normalized))
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{relConfig},
		Message: commitMsg,
	}}

	outcome, changeErr := CommitAs(s, actor, repos, func() error {
		kRoot, openErr := safefs.OpenRootNoSymlinkAncestors(s.Sources.Knowledge)
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(kRoot.Close()) }()
		wsRelDir := path.Join(coreagents.WorkspacesDir, string(validSlug))
		if mkErr := ensureSubdirsNoSymlink(kRoot, wsRelDir); mkErr != nil {
			return mkErr
		}
		return safefs.WriteAtomic(kRoot.Raw(), relConfig, []byte(formatted), 0o644)
	})
	if changeErr != nil {
		return store.ChangeOutcome{}, coreagents.WorkspaceConfig{}, http.StatusConflict, changeErr
	}
	return outcome, nextCfg, http.StatusOK, nil
}

func formatAgentSkillsCommitMessage(actor Actor, slug kernel.Slug, skillCount int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Update %s agent workspace skills (%d)\n\n%s: agent-skills\n%s: %s",
		slug, skillCount, git.MixtapeTrailerKey, git.TrailerAgent, slug)
	switch actor.Kind {
	case ActorOwner:
		// Owner browser saves carry Mixtape-Change: agent-skills without a CLI/MCP actor trailer.
	case ActorCLI:
		// Reuse git.WithCLITrailer's exact token-ID sanitization so both
		// Mixtape-Change: agent-skills and Mixtape-Cli-Token: <id> land in git log.
		cliMsg := git.WithCLITrailer("cli", actor.CLIAuth.ID)
		prefix := git.MixtapeCLITokenTrailerKey + ": "
		for _, line := range strings.Split(cliMsg, "\n") {
			if strings.HasPrefix(line, prefix) {
				b.WriteByte('\n')
				b.WriteString(line)
				break
			}
		}
	case ActorAgent:
		mcpMsg := git.WithMCPTrailer("mcp", actor.Machine)
		prefix := git.MixtapeMachineTrailerKey + ": "
		for _, line := range strings.Split(mcpMsg, "\n") {
			if strings.HasPrefix(line, prefix) {
				b.WriteByte('\n')
				b.WriteString(line)
				break
			}
		}
	}
	return b.String()
}

// HandleAdminAgentSkills serves `PUT /api/admin/agents/{slug}/skills`.
// Accepts either an owner browser session (+ CSRF + same-origin) or a CLI admin token.
func (s *State) HandleAdminAgentSkills(w http.ResponseWriter, r *http.Request) {
	// Authenticate BEFORE reading/decoding the request body so unauthenticated
	// malformed requests always return 401/403 rather than 400.
	var (
		hasOwnerSession bool
		cliAuth         webauth.CLIAuth
	)
	if s.Writer != nil && s.Writer.Auth != nil {
		_, _, hasOwnerSession = s.Writer.Auth.SessionWithKey(r.Header)
	}
	if !hasOwnerSession {
		var okCLI bool
		cliAuth, okCLI = s.requireCLI(w, r)
		if !okCLI {
			return
		}
	}

	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	var req AgentSkillsRequest
	if decErr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); decErr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid agent skills request JSON.")
		return
	}
	if req.Skills == nil {
		writeJSONError(w, http.StatusBadRequest, "Missing required skills array.")
		return
	}

	var actor Actor
	if hasOwnerSession {
		csrf := strings.TrimSpace(r.Header.Get("X-Mixtape-CSRF"))
		if csrf == "" {
			csrf = strings.TrimSpace(req.CSRF)
		}
		if csrf != "" {
			if _, _, okSess := s.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.Writer.CurrentOrigin(), csrf); okSess {
				actor = OwnerActor(r.Header, csrf)
			}
		}
		if actor.Kind == 0 {
			if tok, okTok := bearerFromHeader(r.Header); okTok && tok != "" {
				var okCLI bool
				cliAuth, okCLI = s.requireCLI(w, r)
				if !okCLI {
					return
				}
				actor = CLIActor(cliAuth)
			} else {
				writeJSONError(w, http.StatusForbidden, "Valid CSRF token and same-origin request required.")
				return
			}
		}
	} else {
		actor = CLIActor(cliAuth)
	}

	outcome, nextCfg, statusCode, skErr := s.SetAgentWorkspaceSkills(r.Context(), actor, slug, req.Skills)
	if skErr != nil {
		var ce *ChangeError
		if errors.As(skErr, &ce) {
			WriteChangeError(w, r, ce)
			return
		}
		writeJSONError(w, statusCode, skErr.Error())
		return
	}

	relConfig := path.Join(coreagents.WorkspacesDir, string(slug), coreagents.WorkspaceConfigFile)
	resp := s.savedResponseMap(r.Context(), outcome, []string{relConfig})
	resp["slug"] = string(slug)
	skillsOut := make([]string, len(nextCfg.Skills))
	for i, sk := range nextCfg.Skills {
		skillsOut[i] = string(sk)
	}
	resp["skills"] = skillsOut
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------- Conflict Resolution

// AgentResolveConflictRequest is the JSON payload accepted by
// `POST /api/admin/agents/{slug}/conflicts/resolve`.
type AgentResolveConflictRequest struct {
	RelPath string `json:"rel_path"`
	Choice  string `json:"choice"`
}

// ResolveAgentConflict applies coreagents.ApplyConflictResolution under per-slug
// lock and persists updated SyncState.
func (s *State) ResolveAgentConflict(slug kernel.Slug, relPath string, choice coreagents.ConflictChoice) (coreagents.SyncState, int, error) {
	if s.Writer == nil || s.AgentStates == nil {
		return coreagents.SyncState{}, http.StatusForbidden, errors.New("this hub is read-only")
	}
	unlock := s.lockAgentWorkspace(slug)
	defer unlock()

	if !workspaceDirExists(s.Sources.Knowledge, slug) {
		return coreagents.SyncState{}, http.StatusNotFound, fmt.Errorf("agent workspace %q was not found", slug)
	}
	st, has, loadErr := s.AgentStates.Load(slug)
	if loadErr != nil {
		return coreagents.SyncState{}, http.StatusInternalServerError, errors.New("failed to load workspace sync state")
	}
	if !has {
		return coreagents.SyncState{}, http.StatusNotFound, fmt.Errorf("no sync state found for workspace %q", slug)
	}
	next, err := coreagents.ApplyConflictResolution(st, relPath, choice)
	if err != nil {
		return coreagents.SyncState{}, http.StatusBadRequest, err
	}
	if saveErr := s.AgentStates.Save(next); saveErr != nil {
		return coreagents.SyncState{}, http.StatusInternalServerError, errors.New("failed to save updated sync state")
	}
	s.UIEvents.Bump()
	return next, http.StatusOK, nil
}

// HandleAdminAgentResolveConflict serves `POST /api/admin/agents/{slug}/conflicts/resolve`.
func (s *State) HandleAdminAgentResolveConflict(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	var req AgentResolveConflictRequest
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid conflict resolution JSON.")
		return
	}
	choice, cErr := coreagents.ParseConflictChoice(req.Choice)
	if cErr != nil {
		writeJSONError(w, http.StatusBadRequest, cErr.Error())
		return
	}
	next, statusCode, rErr := s.ResolveAgentConflict(slug, strings.TrimSpace(req.RelPath), choice)
	if rErr != nil {
		writeJSONError(w, statusCode, rErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"slug":                string(slug),
		"rel_path":            strings.TrimSpace(req.RelPath),
		"choice":              choice.String(),
		"remaining_conflicts": len(next.Conflicts),
		"sync_state":          next,
	})
}

// ---------------------------------------------------------------- Two-Way Push Preview, Execute & Paired Machine Push Queue

// AgentPushExecuteRequest is the JSON payload accepted by `POST /api/admin/agents/{slug}/push`.
type AgentPushExecuteRequest struct {
	PlanHash string `json:"plan_hash"`
}

// QueuedAgentPush is one bounded, secret-free, owner-confirmed push payload
// stored under <stateDir>/agents/push-queue/<id>.json (mode 0600, TTL 15 min)
// for a paired machine's local collector daemon (grokbot, muse, or local openbot).
type QueuedAgentPush struct {
	ID         string                  `json:"push_id"`
	Slug       kernel.Slug             `json:"slug"`
	Provider   coreagents.ProviderKind `json:"provider"`
	Machine    string                  `json:"machine"`
	ExternalID string                  `json:"external_id,omitempty"`
	PlanHash   string                  `json:"plan_hash"`
	CreatedAt  int64                   `json:"created_at"`
	ExpiresAt  int64                   `json:"expires_at"`
	Files      []coreagents.RemoteFile `json:"files"`
}

// AgentPushAckRequest is the JSON payload accepted by `POST /api/agents/push-ack`.
type AgentPushAckRequest struct {
	PushID       string              `json:"push_id"`
	OK           bool                `json:"ok"`
	Error        string              `json:"error,omitempty"`
	AppliedFiles []AgentPushAckEntry `json:"applied_files,omitempty"`
}

// AgentPushAckEntry records one file successfully applied by the paired machine.
type AgentPushAckEntry struct {
	RelPath   string `json:"rel_path"`
	SHA256    string `json:"sha256,omitempty"`
	RemoteRev string `json:"remote_rev,omitempty"`
}

type computedPushPlan struct {
	view      coreagents.WorkspaceView
	base      coreagents.SyncState
	plan      coreagents.ReconcilePlan
	confirm   coreagents.PushConfirmation
	pushFiles []coreagents.RemoteFile
	transport string
}

func (s *State) computeAgentPushPlanLocked(ctx context.Context, slug kernel.Slug) (computedPushPlan, int, error) {
	view, found := loadWorkspaceViewBySlug(s.Sources.Knowledge, slug)
	if !found {
		return computedPushPlan{}, http.StatusNotFound, fmt.Errorf("agent workspace %q was not found", slug)
	}
	if view.Config.Provider == coreagents.ProviderDot {
		return computedPushPlan{}, http.StatusBadRequest, errors.New("dot workspaces use MCP push backups and do not support hub-initiated pushes")
	}
	base, hasBase, loadErr := s.AgentStates.Load(slug)
	if loadErr != nil {
		return computedPushPlan{}, http.StatusInternalServerError, errors.New("failed to load workspace sync state")
	}
	if !hasBase {
		base = coreagents.SyncState{
			Slug:     slug,
			Provider: view.Config.Provider,
			Files:    make(map[string]coreagents.FileSyncEntry),
		}
	}

	localFiles := workspaceViewToLocalMap(&view)

	var (
		plan      coreagents.ReconcilePlan
		transport string
	)
	if strings.TrimSpace(view.Config.Endpoint) != "" {
		transport = "remote"
		var auth *kernel.SecretString
		if view.Config.SecretKey != "" {
			loaded, loadKeyErr := s.loadAgentKeystoreSecret(view.Config.SecretKey)
			if loadKeyErr != nil {
				return computedPushPlan{}, http.StatusBadRequest, loadKeyErr
			}
			auth = loaded
			defer auth.Clear()
		}
		snap, fetchErr := agents.NewRemoteProvider(view.Config.Provider).Fetch(ctx, view.Config, auth)
		if fetchErr != nil {
			status := http.StatusBadGateway
			if errors.Is(fetchErr, agents.ErrRemoteBlockedIP) || errors.Is(fetchErr, agents.ErrRemoteRedirectRefused) {
				status = http.StatusBadRequest
			}
			return computedPushPlan{}, status, errors.New(sanitizeRemoteErrMessage(fetchErr))
		}
		plan = coreagents.Reconcile(base, localFiles, snap, coreagents.SyncModeTwoWay)
		// Preserve any still-open recorded conflicts in base as blocking conflicts.
		if len(base.Conflicts) > 0 && !plan.HasConflicts() {
			for i := range base.Conflicts {
				c := base.Conflicts[i]
				plan.Actions = append(plan.Actions, coreagents.ReconcileAction{
					Kind:     coreagents.ActionRecordConflict,
					RelPath:  c.RelPath,
					Conflict: &c,
				})
			}
		}
	} else {
		transport = "push-queue"
		plan = buildLocalCollectorPushPlan(view.Config.Provider, base, localFiles)
	}

	confirm := coreagents.BuildPushConfirmation(slug, plan)
	pushFiles := make([]coreagents.RemoteFile, 0, len(confirm.Items))
	for _, act := range plan.Actions {
		if act.Kind != coreagents.ActionPushRemote {
			continue
		}
		remoteRev := act.RemoteRev
		if remoteRev == "" {
			if entry, ok := base.Files[act.RelPath]; ok {
				remoteRev = entry.RemoteRev
			}
		}
		pushFiles = append(pushFiles, coreagents.RemoteFile{
			RelPath:   act.RelPath,
			Kind:      act.FileKind,
			Content:   act.Content,
			SHA256:    act.SHA256,
			RemoteRev: remoteRev,
		})
	}
	slices.SortFunc(pushFiles, func(a, b coreagents.RemoteFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})

	return computedPushPlan{
		view:      view,
		base:      base,
		plan:      plan,
		confirm:   confirm,
		pushFiles: pushFiles,
		transport: transport,
	}, http.StatusOK, nil
}

func isLocalOpenBotWorkspace(cfg coreagents.WorkspaceConfig) bool {
	return cfg.Provider == coreagents.ProviderOpenBot && strings.TrimSpace(cfg.Endpoint) == ""
}

func isLocalOpenBotPushAllowedPath(relPath string) bool {
	return relPath == coreagents.InstructionsFile
}

func buildLocalCollectorPushPlan(provider coreagents.ProviderKind, base coreagents.SyncState, local map[string]coreagents.LocalFileState) coreagents.ReconcilePlan {
	plan := coreagents.ReconcilePlan{Mode: coreagents.SyncModeTwoWay}
	conflictPaths := make(map[string]coreagents.Conflict, len(base.Conflicts))
	for _, c := range base.Conflicts {
		conflictPaths[c.RelPath] = c
	}

	paths := make([]string, 0, len(local))
	for p := range local {
		paths = append(paths, p)
	}
	slices.Sort(paths)

	for _, relPath := range paths {
		if err := coreagents.ValidateIndexedMarkdownPath(relPath); err != nil {
			continue
		}
		if c, hasC := conflictPaths[relPath]; hasC {
			cp := c
			plan.Actions = append(plan.Actions, coreagents.ReconcileAction{
				Kind:     coreagents.ActionRecordConflict,
				RelPath:  relPath,
				Conflict: &cp,
			})
			continue
		}
		l := local[relPath]
		localHash := l.EffectiveSHA256()
		if b, hasBase := base.Files[relPath]; hasBase && b.BaseSHA256 == localHash && !b.RemoteRemoved {
			plan.Actions = append(plan.Actions, coreagents.ReconcileAction{
				Kind:       coreagents.ActionSkipNoop,
				RelPath:    relPath,
				FileKind:   l.Kind,
				SHA256:     localHash,
				SkipReason: coreagents.SkipUnchanged,
			})
			continue
		}
		if provider == coreagents.ProviderOpenBot && !isLocalOpenBotPushAllowedPath(relPath) {
			msg := fmt.Sprintf("%s: read-only backup on local OpenBot (only %s is pushable; openbot.db is never modified)", relPath, coreagents.InstructionsFile)
			plan.LocalDrift = append(plan.LocalDrift, relPath)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, coreagents.ReconcileAction{
				Kind:       coreagents.ActionSkipNoop,
				RelPath:    relPath,
				FileKind:   l.Kind,
				SHA256:     localHash,
				SkipReason: coreagents.SkipLocalDrift,
				Warning:    msg,
			})
			continue
		}
		if len(l.Content) > coreagents.MaxFileBytes || !utf8.ValidString(l.Content) || strings.ContainsRune(l.Content, 0) {
			plan.RefusedFiles = append(plan.RefusedFiles, relPath)
			plan.Actions = append(plan.Actions, coreagents.ReconcileAction{
				Kind:       coreagents.ActionSkipNoop,
				RelPath:    relPath,
				FileKind:   l.Kind,
				SkipReason: coreagents.SkipInvalidFile,
			})
			continue
		}
		if line, hasSecret := secret.FirstLine(l.Content); hasSecret {
			msg := fmt.Sprintf("%s: refused remote push because line %d looks like a secret", relPath, line)
			plan.SecretBlocks = append(plan.SecretBlocks, relPath)
			plan.Warnings = append(plan.Warnings, msg)
			plan.Actions = append(plan.Actions, coreagents.ReconcileAction{
				Kind:       coreagents.ActionSkipNoop,
				RelPath:    relPath,
				FileKind:   l.Kind,
				SkipReason: coreagents.SkipSecretRefused,
				Warning:    msg,
			})
			continue
		}
		rawFlags := scan.Scan(l.Content, scan.FormatOf(relPath))
		var flags []scan.Flag
		if len(rawFlags) > 0 {
			flags = make([]scan.Flag, len(rawFlags))
			for i, fl := range rawFlags {
				flags[i] = fl.InFile(relPath)
			}
		}
		remoteRev := ""
		if b, hasBase := base.Files[relPath]; hasBase {
			remoteRev = b.RemoteRev
		}
		plan.Actions = append(plan.Actions, coreagents.ReconcileAction{
			Kind:      coreagents.ActionPushRemote,
			RelPath:   relPath,
			FileKind:  l.Kind,
			Content:   l.Content,
			SHA256:    localHash,
			RemoteRev: remoteRev,
			Flags:     flags,
		})
	}

	// Include any open conflicts on paths no longer present locally.
	for _, c := range base.Conflicts {
		if _, exists := local[c.RelPath]; !exists {
			cp := c
			plan.Actions = append(plan.Actions, coreagents.ReconcileAction{
				Kind:     coreagents.ActionRecordConflict,
				RelPath:  c.RelPath,
				Conflict: &cp,
			})
		}
	}
	return plan
}

// AgentPushPreviewResult is the deterministic preview summary shared by
// POST /api/admin/agents/{slug}/push/preview and POST /agents/{slug}/push/preview.
type AgentPushPreviewResult struct {
	Slug         string                       `json:"slug"`
	Mode         string                       `json:"mode"`
	Transport    string                       `json:"transport"`
	CanExecute   bool                         `json:"can_execute"`
	Reason       string                       `json:"reason,omitempty"`
	Items        []coreagents.PushPreviewItem `json:"items"`
	SecretBlocks []string                     `json:"secret_blocks,omitempty"`
	HasConflicts bool                         `json:"has_conflicts"`
	PlanHash     string                       `json:"plan_hash"`
	Warnings     []string                     `json:"warnings,omitempty"`
}

// AgentPushExecuteResult is the outcome shared by POST /api/admin/agents/{slug}/push
// and POST /agents/{slug}/push.
type AgentPushExecuteResult struct {
	OK        bool   `json:"ok"`
	Slug      string `json:"slug"`
	Transport string `json:"transport"`
	Queued    bool   `json:"queued,omitempty"`
	PushID    string `json:"push_id,omitempty"`
	Machine   string `json:"machine,omitempty"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
	Pushed    int    `json:"pushed"`
	PlanHash  string `json:"plan_hash"`
	Message   string `json:"message"`
}

// PreviewAgentPush computes a deterministic two-way push preview and PlanHash
// under per-slug lock without mutating remote state or the push queue.
func (s *State) PreviewAgentPush(ctx context.Context, slug kernel.Slug) (AgentPushPreviewResult, int, error) {
	if s.Writer == nil || s.AgentStates == nil {
		return AgentPushPreviewResult{}, http.StatusNotFound, errors.New("not in the mixtape")
	}
	unlock := s.lockAgentWorkspace(slug)
	defer unlock()

	computed, statusCode, cErr := s.computeAgentPushPlanLocked(ctx, slug)
	if cErr != nil {
		return AgentPushPreviewResult{}, statusCode, cErr
	}
	hasConflicts := computed.confirm.HasConflicts || len(computed.base.Conflicts) > 0
	canExecute := computed.view.Config.Mode == coreagents.SyncModeTwoWay &&
		!hasConflicts &&
		len(computed.confirm.SecretBlocks) == 0

	reason := ""
	switch {
	case computed.view.Config.Mode != coreagents.SyncModeTwoWay:
		reason = "Workspace is in backup mode; enable two-way sync before pushing."
	case hasConflicts:
		reason = "Resolve all open sync conflicts before pushing."
	case len(computed.confirm.SecretBlocks) > 0:
		reason = "Remove secret-shaped lines before pushing."
	}

	items := computed.confirm.Items
	if items == nil {
		items = []coreagents.PushPreviewItem{}
	}
	return AgentPushPreviewResult{
		Slug:         string(slug),
		Mode:         computed.view.Config.Mode.ID(),
		Transport:    computed.transport,
		CanExecute:   canExecute,
		Reason:       reason,
		Items:        items,
		SecretBlocks: computed.confirm.SecretBlocks,
		HasConflicts: hasConflicts,
		PlanHash:     computed.confirm.PlanHash,
		Warnings:     computed.plan.Warnings,
	}, http.StatusOK, nil
}

// ExecuteAgentPush verifies PlanHash, two-way mode, zero open conflicts, and
// independent secret.FirstLine checks under per-slug lock, then pushes directly
// to remote endpoints or enqueues a bounded 15-minute paired-machine push.
func (s *State) ExecuteAgentPush(ctx context.Context, slug kernel.Slug, reqHash string) (AgentPushExecuteResult, int, error) {
	if s.Writer == nil || s.AgentStates == nil {
		return AgentPushExecuteResult{}, http.StatusNotFound, errors.New("not in the mixtape")
	}
	reqHash = strings.TrimSpace(reqHash)
	if reqHash == "" {
		return AgentPushExecuteResult{}, http.StatusBadRequest, errors.New("plan_hash from push/preview is required")
	}

	unlock := s.lockAgentWorkspace(slug)
	defer unlock()

	computed, statusCode, cErr := s.computeAgentPushPlanLocked(ctx, slug)
	if cErr != nil {
		return AgentPushExecuteResult{}, statusCode, cErr
	}
	if computed.view.Config.Mode != coreagents.SyncModeTwoWay {
		return AgentPushExecuteResult{}, http.StatusConflict, errors.New("workspace must be in two-way sync mode before pushing")
	}
	if computed.confirm.HasConflicts || len(computed.base.Conflicts) > 0 {
		return AgentPushExecuteResult{}, http.StatusConflict, errors.New("resolve all open sync conflicts before pushing")
	}
	if len(computed.confirm.SecretBlocks) > 0 {
		return AgentPushExecuteResult{}, http.StatusBadRequest, fmt.Errorf("push refused because secret-shaped content was detected in: %s", strings.Join(computed.confirm.SecretBlocks, ", "))
	}
	if subtle.ConstantTimeCompare([]byte(reqHash), []byte(computed.confirm.PlanHash)) != 1 {
		return AgentPushExecuteResult{}, http.StatusConflict, errors.New("push plan_hash does not match current workspace state; run push/preview again")
	}

	// Strict file allowlist on local OpenBot + independent secret.FirstLine check across every outgoing file.
	for _, f := range computed.pushFiles {
		if isLocalOpenBotWorkspace(computed.view.Config) && !isLocalOpenBotPushAllowedPath(f.RelPath) {
			return AgentPushExecuteResult{}, http.StatusBadRequest, fmt.Errorf("push refused: local OpenBot only permits %s (refused %q; memory, routines, channels, mcp-servers, and openbot.db are read-only backup)", coreagents.InstructionsFile, f.RelPath)
		}
		if line, hasSecret := secret.FirstLine(f.Content); hasSecret {
			return AgentPushExecuteResult{}, http.StatusBadRequest, fmt.Errorf("push refused: %s line %d looks like a secret", f.RelPath, line)
		}
	}

	if len(computed.pushFiles) == 0 {
		return AgentPushExecuteResult{
			OK:        true,
			Slug:      string(slug),
			Transport: computed.transport,
			Pushed:    0,
			PlanHash:  computed.confirm.PlanHash,
			Message:   "Nothing changed to push.",
		}, http.StatusOK, nil
	}

	now := int64(nowUnix()) //nolint:gosec // current Unix timestamp fits int64
	if computed.transport == "remote" {
		var auth *kernel.SecretString
		if computed.view.Config.SecretKey != "" {
			loaded, loadErr := s.loadAgentKeystoreSecret(computed.view.Config.SecretKey)
			if loadErr != nil {
				return AgentPushExecuteResult{}, http.StatusBadRequest, loadErr
			}
			auth = loaded
			defer auth.Clear()
		}
		pushErr := agents.NewRemoteProvider(computed.view.Config.Provider).Push(ctx, computed.view.Config, auth, computed.pushFiles)
		if pushErr != nil {
			status := http.StatusBadGateway
			switch {
			case errors.Is(pushErr, agents.ErrPushUnsupported):
				status = http.StatusNotImplemented
			case errors.Is(pushErr, agents.ErrPushConflict):
				status = http.StatusConflict
			case errors.Is(pushErr, agents.ErrRemoteBlockedIP), errors.Is(pushErr, agents.ErrRemoteRedirectRefused):
				status = http.StatusBadRequest
			}
			return AgentPushExecuteResult{}, status, errors.New(sanitizeRemoteErrMessage(pushErr))
		}

		nextState := computed.base
		if nextState.Files == nil {
			nextState.Files = make(map[string]coreagents.FileSyncEntry)
		}
		for _, f := range computed.pushFiles {
			entry := nextState.Files[f.RelPath]
			entry.RelPath = f.RelPath
			entry.Kind = f.Kind
			entry.BaseSHA256 = f.EffectiveSHA256()
			entry.LastSyncedAt = now
			entry.RemoteRemoved = false
			nextState.Files[f.RelPath] = entry
		}
		nextState.LastSyncAt = now
		nextState.LastError = ""
		if saveErr := s.AgentStates.Save(nextState); saveErr != nil {
			return AgentPushExecuteResult{}, http.StatusInternalServerError, errors.New("remote push succeeded, but failed to update sync state")
		}
		s.UIEvents.Bump()
		return AgentPushExecuteResult{
			OK:        true,
			Slug:      string(slug),
			Transport: "remote",
			Pushed:    len(computed.pushFiles),
			PlanHash:  computed.confirm.PlanHash,
			Message:   fmt.Sprintf("Pushed %d file(s) to %s.", len(computed.pushFiles), slug),
		}, http.StatusOK, nil
	}

	// Local-collector agent (grokbot, muse): persist bounded secret-free
	// owner-confirmed push payload under <stateDir>/agents/push-queue/
	// with mode 0600 and 15-minute TTL for the paired machine daemon.
	machine := strings.TrimSpace(computed.view.Config.Machine)
	if machine == "" {
		return AgentPushExecuteResult{}, http.StatusBadRequest, errors.New("workspace has no remote endpoint or assigned machine")
	}
	pushID, err := randomHex(16)
	if err != nil {
		return AgentPushExecuteResult{}, http.StatusInternalServerError, errors.New("failed to generate push ID")
	}
	queued := QueuedAgentPush{
		ID:         pushID,
		Slug:       slug,
		Provider:   computed.view.Config.Provider,
		Machine:    machine,
		ExternalID: computed.view.Config.ExternalID,
		PlanHash:   computed.confirm.PlanHash,
		CreatedAt:  now,
		ExpiresAt:  now + agentPushQueueTTLSecs,
		Files:      computed.pushFiles,
	}
	if qErr := s.saveQueuedAgentPush(queued, now); qErr != nil {
		return AgentPushExecuteResult{}, http.StatusConflict, qErr
	}
	s.UIEvents.Bump()
	return AgentPushExecuteResult{
		OK:        true,
		Slug:      string(slug),
		Transport: "push-queue",
		Queued:    true,
		PushID:    queued.ID,
		Machine:   queued.Machine,
		ExpiresAt: queued.ExpiresAt,
		Pushed:    len(queued.Files),
		PlanHash:  queued.PlanHash,
		Message:   fmt.Sprintf("Queued %d file(s) to push to %s on %s (expires in 15 min).", len(queued.Files), slug, queued.Machine),
	}, http.StatusOK, nil
}

// HandleAdminAgentPushPreview serves `POST /api/admin/agents/{slug}/push/preview`.
func (s *State) HandleAdminAgentPushPreview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	res, statusCode, pErr := s.PreviewAgentPush(r.Context(), slug)
	if pErr != nil {
		writeJSONError(w, statusCode, pErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// HandleAdminAgentPush serves `POST /api/admin/agents/{slug}/push`.
// Enforces TOCTOU-safe PlanHash equality, mode == "two-way", zero open
// conflicts, and clean secret.FirstLine checks on every pushed file.
func (s *State) HandleAdminAgentPush(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	var req AgentPushExecuteRequest
	if decErr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); decErr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid push execute request JSON.")
		return
	}
	res, statusCode, eErr := s.ExecuteAgentPush(r.Context(), slug, req.PlanHash)
	if eErr != nil {
		writeJSONError(w, statusCode, eErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------------------------------------------------------------- Paired Machine Push Queue APIs

func (s *State) agentPushQueueDir() string {
	if s.AgentStates != nil && s.AgentStates.Dir() != "" {
		return filepath.Join(s.AgentStates.Dir(), agentPushQueueSubdir)
	}
	if s.Writer != nil && s.Writer.StateDir != "" {
		return filepath.Join(s.Writer.StateDir, "agents", agentPushQueueSubdir)
	}
	return ""
}

func isValidPushID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func ensurePushQueueDir(dir string) (*safefs.Root, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("agent push queue directory is unavailable")
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("agent push queue path is not a real directory")
	}
	if info.Mode().Perm()&0o077 != 0 {
		if chErr := os.Chmod(dir, 0o700); chErr != nil { //nolint:gosec // private 0700 push queue dir
			return nil, chErr
		}
	}
	return safefs.OpenRootNoSymlinkAncestors(dir)
}

func (s *State) saveQueuedAgentPush(item QueuedAgentPush, now int64) error {
	for _, f := range item.Files {
		if err := coreagents.ValidateIndexedMarkdownPath(f.RelPath); err != nil {
			return fmt.Errorf("invalid queued file path %q: %w", f.RelPath, err)
		}
		if item.Provider == coreagents.ProviderOpenBot && !isLocalOpenBotPushAllowedPath(f.RelPath) {
			return fmt.Errorf("local OpenBot push only permits %s (refused %q; memory, routines, channels, mcp-servers, and openbot.db are read-only backup)", coreagents.InstructionsFile, f.RelPath)
		}
		if line, hasSecret := secret.FirstLine(f.Content); hasSecret {
			return fmt.Errorf("refused queued push file %q: line %d looks like a secret", f.RelPath, line)
		}
	}
	data, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		return errors.New("failed to encode push queue payload")
	}
	data = append(data, '\n')
	if len(data) > maxPushPayloadFileBytes {
		return errors.New("push payload exceeds 4 MiB limit")
	}

	s.agentPushQueueMu.Lock()
	defer s.agentPushQueueMu.Unlock()

	root, err := ensurePushQueueDir(s.agentPushQueueDir())
	if err != nil {
		return err
	}
	defer func() { ignoreErr(root.Close()) }()

	activeCount := pruneAndCountQueuedPushes(root, now)
	if activeCount >= maxQueuedPushPayloads {
		return fmt.Errorf("push queue is full (%d pending payloads); wait for paired machines to apply or expire", maxQueuedPushPayloads)
	}
	return safefs.WriteAtomic(root.Raw(), item.ID+".json", data, 0o600)
}

func pruneAndCountQueuedPushes(root *safefs.Root, now int64) int {
	f, err := root.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return 0
	}
	entries, readErr := f.ReadDir(-1)
	ignoreErr(f.Close())
	if readErr != nil {
		return 0
	}
	active := 0
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		stem, ok := strings.CutSuffix(name, ".json")
		if !ok || !isValidPushID(stem) {
			continue
		}
		raw, rErr := root.ReadFileCapped(name, maxPushPayloadFileBytes)
		if rErr != nil {
			continue
		}
		var item QueuedAgentPush
		if json.Unmarshal(raw, &item) != nil || item.ExpiresAt <= now {
			ignoreErr(root.Remove(name))
			continue
		}
		active++
	}
	return active
}

// HandleAPIAgentsPendingPushes serves `GET /api/agents/pending-pushes` for
// paired machines, strictly scoped to client.Machine so machine A can never
// read machine B's queued pushes.
func (s *State) HandleAPIAgentsPendingPushes(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.AgentStates == nil {
		writeJSONError(w, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "Unknown client token.")
		return
	}
	_, recErr := s.Writer.Clients.Record(client.ID, nil, ClientBuildOf(r.Header))
	ignoreErr(recErr)

	webauth.MarkNoCompress(w)
	now := int64(nowUnix()) //nolint:gosec // current Unix timestamp fits int64

	out, statusCode, errMsg := func() ([]QueuedAgentPush, int, string) {
		s.agentPushQueueMu.Lock()
		defer s.agentPushQueueMu.Unlock()

		queueDir := s.agentPushQueueDir()
		root, openErr := safefs.OpenRootNoSymlinkAncestors(queueDir)
		if openErr != nil {
			if errors.Is(openErr, os.ErrNotExist) {
				return []QueuedAgentPush{}, http.StatusOK, ""
			}
			return nil, http.StatusInternalServerError, "Failed to inspect push queue."
		}
		defer func() { ignoreErr(root.Close()) }()

		f, fErr := root.OpenFile(".", os.O_RDONLY, 0)
		if fErr != nil {
			return nil, http.StatusInternalServerError, "Failed to list push queue."
		}
		entries, readErr := f.ReadDir(-1)
		ignoreErr(f.Close())
		if readErr != nil {
			return nil, http.StatusInternalServerError, "Failed to list push queue."
		}

		items := make([]QueuedAgentPush, 0)
		for _, entry := range entries {
			name := entry.Name()
			stem, okSuffix := strings.CutSuffix(name, ".json")
			if !okSuffix || !isValidPushID(stem) {
				continue
			}
			raw, rErr := root.ReadFileCapped(name, maxPushPayloadFileBytes)
			if rErr != nil {
				continue
			}
			var item QueuedAgentPush
			if json.Unmarshal(raw, &item) != nil {
				continue
			}
			if item.ExpiresAt <= now {
				ignoreErr(root.Remove(name))
				continue
			}
			// Strict machine isolation: machine A never sees machine B's pushes.
			if !strings.EqualFold(item.Machine, client.Machine) {
				continue
			}
			// Defense-in-depth secret and local-OpenBot allowlist check before emitting queued payload.
			clean := true
			for _, pf := range item.Files {
				if item.Provider == coreagents.ProviderOpenBot && !isLocalOpenBotPushAllowedPath(pf.RelPath) {
					clean = false
					break
				}
				if _, hasSecret := secret.FirstLine(pf.Content); hasSecret {
					clean = false
					break
				}
			}
			if !clean {
				ignoreErr(root.Remove(name))
				continue
			}
			items = append(items, item)
		}
		return items, http.StatusOK, ""
	}()
	if errMsg != "" {
		writeJSONError(w, statusCode, errMsg)
		return
	}
	slices.SortFunc(out, func(a, b QueuedAgentPush) int {
		if c := cmp.Compare(a.CreatedAt, b.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"machine": client.Machine,
		"pushes":  out,
	})
}

// HandleAPIAgentsPushAck serves `POST /api/agents/push-ack` for paired
// machines, strictly scoped to client.Machine so machine A can never ACK or
// consume machine B's queued push.
func (s *State) HandleAPIAgentsPushAck(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.AgentStates == nil {
		writeJSONError(w, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "Unknown client token.")
		return
	}
	var req AgentPushAckRequest
	if decErr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); decErr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid push-ack JSON.")
		return
	}
	pushID := strings.TrimSpace(req.PushID)
	if !isValidPushID(pushID) {
		writeJSONError(w, http.StatusBadRequest, "Invalid push_id.")
		return
	}

	// Leaf-only lock scope: release agentPushQueueMu before acquiring
	// lockAgentWorkspace(item.Slug) so lock order stays strictly
	// lockAgentWorkspace -> agentPushQueueMu (zero AB-BA lock inversion).
	item, statusCode, errMsg := func() (QueuedAgentPush, int, string) {
		s.agentPushQueueMu.Lock()
		defer s.agentPushQueueMu.Unlock()

		root, openErr := safefs.OpenRootNoSymlinkAncestors(s.agentPushQueueDir())
		if openErr != nil {
			if errors.Is(openErr, os.ErrNotExist) {
				return QueuedAgentPush{}, http.StatusNotFound, "Pending push not found."
			}
			return QueuedAgentPush{}, http.StatusInternalServerError, "Failed to open push queue."
		}
		defer func() { ignoreErr(root.Close()) }()

		filename := pushID + ".json"
		raw, rErr := root.ReadFileCapped(filename, maxPushPayloadFileBytes)
		if rErr != nil {
			if errors.Is(rErr, os.ErrNotExist) {
				return QueuedAgentPush{}, http.StatusNotFound, "Pending push not found."
			}
			return QueuedAgentPush{}, http.StatusInternalServerError, "Failed to read pending push."
		}
		var queued QueuedAgentPush
		if json.Unmarshal(raw, &queued) != nil {
			return QueuedAgentPush{}, http.StatusInternalServerError, "Corrupted push queue entry."
		}
		// Strict machine isolation: refuse cross-machine ACKs as 404 (no existence oracle).
		if !strings.EqualFold(queued.Machine, client.Machine) {
			return QueuedAgentPush{}, http.StatusNotFound, "Pending push not found."
		}
		if rmErr := root.Remove(filename); rmErr != nil {
			if errors.Is(rmErr, os.ErrNotExist) {
				return QueuedAgentPush{}, http.StatusNotFound, "Pending push not found."
			}
			return QueuedAgentPush{}, http.StatusInternalServerError, "Failed to remove acknowledged push."
		}
		return queued, http.StatusOK, ""
	}()
	if errMsg != "" {
		writeJSONError(w, statusCode, errMsg)
		return
	}

	now := int64(nowUnix()) //nolint:gosec // current Unix timestamp fits int64
	unlock := s.lockAgentWorkspace(item.Slug)
	defer unlock()

	if workspaceDirExists(s.Sources.Knowledge, item.Slug) {
		st, has, lErr := s.AgentStates.Load(item.Slug)
		if lErr == nil {
			if !has {
				st = coreagents.SyncState{
					Slug:     item.Slug,
					Provider: item.Provider,
					Files:    make(map[string]coreagents.FileSyncEntry),
				}
			}
			if st.Files == nil {
				st.Files = make(map[string]coreagents.FileSyncEntry)
			}
			if req.OK {
				appliedByPath := make(map[string]AgentPushAckEntry, len(req.AppliedFiles))
				for _, af := range req.AppliedFiles {
					appliedByPath[af.RelPath] = af
				}
				for _, f := range item.Files {
					entry := st.Files[f.RelPath]
					entry.RelPath = f.RelPath
					entry.Kind = f.Kind
					entry.BaseSHA256 = f.EffectiveSHA256()
					if af, hasAF := appliedByPath[f.RelPath]; hasAF && af.RemoteRev != "" {
						entry.RemoteRev = af.RemoteRev
					}
					entry.LastSyncedAt = now
					entry.RemoteRemoved = false
					st.Files[f.RelPath] = entry
				}
				st.LastSyncAt = now
				st.LastError = ""
			} else {
				errText := strings.TrimSpace(req.Error)
				if errText == "" {
					errText = "Paired machine reported push failure."
				}
				if _, hasSecret := secret.FirstLine(errText); hasSecret || secret.LooksLikeSecret(errText) {
					errText = "Paired machine reported push failure."
				}
				if len(errText) > 200 {
					errText = errText[:200]
				}
				st.LastError = errText
			}
			ignoreErr(s.AgentStates.Save(st))
		}
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"push_id": pushID,
		"slug":    string(item.Slug),
	})
}
