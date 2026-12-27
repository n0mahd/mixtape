package hubapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// ---------------------------------------------------------------- Agents & Routines

// ConnectAgentWorkspaceRequest holds the validated fields for connecting one
// external agent workspace from either Web HTML or /api/ui/action.
type ConnectAgentWorkspaceRequest struct {
	Slug         string
	Provider     string
	DisplayName  string
	Mode         string
	Machine      string
	Endpoint     string
	SecretKey    string
	ExternalID   string
	Model        string
	ProviderName string
	AllowTailnet bool
}

// ConnectAgentWorkspace validates fields (stripping pull-only fields for Dot,
// refusing secret-shaped values, validating slug/provider/mode/endpoint/secret_key)
// and registers the workspace atomically via BatchConnectAgents.
func ConnectAgentWorkspace(ctx context.Context, s *State, actor Actor, req ConnectAgentWorkspaceRequest) (AgentBatchConnectResult, error) {
	if s == nil || s.Writer == nil {
		return AgentBatchConnectResult{}, &WriteError{Status: http.StatusNotFound, Message: "This hub is read-only."}
	}
	rawSlug := strings.TrimSpace(req.Slug)
	rawDisplayName := strings.TrimSpace(req.DisplayName)
	rawProvider := strings.TrimSpace(req.Provider)
	if rawProvider == "" {
		rawProvider = coreagents.ProviderOpenBot.ID()
	}
	rawMode := strings.TrimSpace(req.Mode)
	rawMachine := strings.TrimSpace(req.Machine)
	rawEndpoint := strings.TrimSpace(req.Endpoint)
	rawSecretKey := strings.TrimSpace(req.SecretKey)
	rawExternalID := strings.TrimSpace(req.ExternalID)
	rawModel := strings.TrimSpace(req.Model)
	rawProviderName := strings.TrimSpace(req.ProviderName)
	allowTailnet := req.AllowTailnet

	for _, field := range []string{rawSlug, rawDisplayName, rawEndpoint, rawMachine, rawExternalID, rawModel, rawProviderName} {
		if field != "" && secret.LooksLikeSecret(field) {
			return AgentBatchConnectResult{}, &WriteError{
				Status:  http.StatusConflict,
				Message: "Secrets cannot be stored in workspace configuration fields.",
			}
		}
	}
	slug, err := kernel.NewSlug(rawSlug)
	if err != nil {
		return AgentBatchConnectResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Workspace slug must be lowercase a-z, 0-9, and single hyphens.",
		}
	}
	provider, err := coreagents.ParseProviderKind(rawProvider)
	if err != nil {
		return AgentBatchConnectResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Choose a supported agent provider (OpenBot, GrokBot, Muse, or Dot).",
		}
	}
	if provider == coreagents.ProviderDot {
		rawMachine = ""
		rawEndpoint = ""
		rawSecretKey = ""
		allowTailnet = false
	}
	if rawMode != "" {
		parsedMode, mErr := coreagents.ParseSyncMode(rawMode)
		if mErr != nil || parsedMode != coreagents.SyncModeBackup {
			return AgentBatchConnectResult{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Only backup (read-only) mode is supported right now.",
			}
		}
	}
	if rawEndpoint != "" {
		if epErr := coreagents.ValidateEndpointWithOptions(rawEndpoint, allowTailnet); epErr != nil {
			return AgentBatchConnectResult{}, &WriteError{Status: http.StatusBadRequest, Message: epErr.Error(), Wrapped: epErr}
		}
	}
	if rawSecretKey != "" && (!coreagents.ValidSecretKeyName(rawSecretKey) || secret.LooksLikeSecret(rawSecretKey)) {
		return AgentBatchConnectResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Keystore secret name must be 1–64 chars of a-z, 0-9, '.', '_', or '-', starting with a-z or 0-9.",
		}
	}

	res, statusCode, bErr := s.BatchConnectAgents(ctx, actor, AgentBatchConnectRequest{
		Agents: []AgentConnectRequest{{
			Slug:         slug.String(),
			Provider:     provider.ID(),
			DisplayName:  rawDisplayName,
			Mode:         coreagents.SyncModeBackup.ID(),
			Machine:      rawMachine,
			Endpoint:     rawEndpoint,
			SecretKey:    rawSecretKey,
			ExternalID:   rawExternalID,
			Model:        rawModel,
			ProviderName: rawProviderName,
			AllowTailnet: allowTailnet,
		}},
		SyncNow: false,
	})
	if bErr != nil {
		var ce *ChangeError
		if errors.As(bErr, &ce) {
			return AgentBatchConnectResult{}, ce
		}
		if statusCode == 0 {
			statusCode = http.StatusBadRequest
		}
		return AgentBatchConnectResult{}, &WriteError{Status: statusCode, Message: bErr.Error(), Wrapped: bErr}
	}
	return res, nil
}

// RemoveAgentWorkspace removes an external agent workspace from Knowledge under
// LockAgentWorkspace with symlink-refused os.Root containment and deletes its
// persisted AgentStates record.
func RemoveAgentWorkspace(s *State, actor Actor, slug kernel.Slug) error {
	if s == nil || s.Writer == nil || s.Sources.Knowledge == "" {
		return &WriteError{Status: http.StatusNotFound, Message: "Agent workspaces are unavailable."}
	}

	unlock := s.LockAgentWorkspace(slug)
	defer unlock()

	wsParent := filepath.Join(s.Sources.Knowledge, coreagents.WorkspacesDir)
	checkRoot, openErr := safefs.OpenRootNoSymlinkAncestors(wsParent)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return &WriteError{Status: http.StatusNotFound, Message: "Agent workspace not found."}
		}
		return &WriteError{Status: http.StatusInternalServerError, Message: "Couldn't inspect agent workspaces.", Wrapped: openErr}
	}
	linfo, statErr := checkRoot.Lstat(string(slug))
	ignoreErr(checkRoot.Close())
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return &WriteError{Status: http.StatusNotFound, Message: "Agent workspace not found."}
		}
		return &WriteError{Status: http.StatusInternalServerError, Message: "Couldn't inspect agent workspace.", Wrapped: statErr}
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return &WriteError{Status: http.StatusBadRequest, Message: "Refused to remove symlinked workspace."}
	}

	wsRelDir := path.Join(coreagents.WorkspacesDir, string(slug))
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{wsRelDir},
		Message: fmt.Sprintf("Remove %s agent workspace", slug),
	}}
	if _, changeErr := CommitAs(s, actor, repos, func() error {
		wsRoot, rErr := safefs.OpenRootNoSymlinkAncestors(wsParent)
		if rErr != nil {
			return rErr
		}
		defer func() { ignoreErr(wsRoot.Close()) }()

		info, lErr := wsRoot.Lstat(string(slug))
		if lErr != nil {
			return lErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", safefs.ErrSymlink, wsRelDir)
		}
		return wsRoot.RemoveAll(string(slug))
	}); changeErr != nil {
		return changeErr
	}

	if s.AgentStates != nil {
		_, delErr := s.AgentStates.Delete(slug)
		ignoreErr(delErr)
	}
	s.Invalidate()
	return nil
}

// SaveRoutineBackupEnabled toggles automatic T3 Code task backup in Knowledge.
func SaveRoutineBackupEnabled(s *State, actor Actor, enabled bool) (store.ChangeOutcome, error) {
	if s == nil || s.Writer == nil || s.Sources.Knowledge == "" {
		return store.ChangeOutcome{}, &WriteError{Status: http.StatusNotFound, Message: "Routines are unavailable."}
	}
	next := ReadRoutineSettings(s.Sources.Knowledge)
	next.Schema = RoutineSettingsSchema
	next.T3Backup = enabled
	return SaveRoutineSettings(s, actor, next)
}

func readRoutineConfigForLock(knowledge string, slug kernel.Slug) (coreroutines.RoutineConfig, bool) {
	rtDir := filepath.Join(knowledge, coreroutines.RoutinesDir, string(slug))
	root, err := safefs.OpenRootNoSymlinkAncestors(rtDir)
	if err != nil {
		return coreroutines.RoutineConfig{}, false
	}
	defer func() { ignoreErr(root.Close()) }()
	raw, rErr := root.ReadFileCapped(coreroutines.ConfigFile, int64(coreroutines.MaxConfigBytes))
	if rErr != nil {
		return coreroutines.RoutineConfig{}, false
	}
	cfg, pErr := coreroutines.ParseRoutineConfig(slug, string(raw))
	if pErr != nil {
		return coreroutines.RoutineConfig{}, false
	}
	return cfg, true
}

// RemoveRoutineBackup removes a routine backup directory from Knowledge under
// LockRoutineSource with symlink-refused os.Root containment and prunes its
// state entries from RoutineStates.
func RemoveRoutineBackup(s *State, actor Actor, slug kernel.Slug) error {
	if s == nil || s.Writer == nil || s.Sources.Knowledge == "" {
		return &WriteError{Status: http.StatusNotFound, Message: "Routines are unavailable."}
	}

	var (
		lockedKey kernel.Slug
		unlock    func()
	)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	if cfg, okCfg := readRoutineConfigForLock(s.Sources.Knowledge, slug); okCfg && cfg.Source.Valid() {
		lockedKey = RoutineSourceKey(cfg.Source, cfg.Machine)
		unlock = s.LockRoutineSource(lockedKey)
	}

	rtParent := filepath.Join(s.Sources.Knowledge, coreroutines.RoutinesDir)
	checkRoot, openErr := safefs.OpenRootNoSymlinkAncestors(rtParent)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return &WriteError{Status: http.StatusNotFound, Message: "Routine backup not found."}
		}
		return &WriteError{Status: http.StatusInternalServerError, Message: "Couldn't inspect routines directory.", Wrapped: openErr}
	}
	linfo, statErr := checkRoot.Lstat(string(slug))
	ignoreErr(checkRoot.Close())
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return &WriteError{Status: http.StatusNotFound, Message: "Routine backup not found."}
		}
		return &WriteError{Status: http.StatusInternalServerError, Message: "Couldn't inspect routine backup.", Wrapped: statErr}
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return &WriteError{Status: http.StatusBadRequest, Message: "Refused to remove symlinked routine backup."}
	}

	rtRelDir := path.Join(coreroutines.RoutinesDir, string(slug))
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{rtRelDir},
		Message: fmt.Sprintf("Remove %s routine backup", slug),
	}}
	if _, changeErr := CommitAs(s, actor, repos, func() error {
		rtRoot, rErr := safefs.OpenRootNoSymlinkAncestors(rtParent)
		if rErr != nil {
			return rErr
		}
		defer func() { ignoreErr(rtRoot.Close()) }()

		info, lErr := rtRoot.Lstat(string(slug))
		if lErr != nil {
			return lErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", safefs.ErrSymlink, rtRelDir)
		}
		return rtRoot.RemoveAll(string(slug))
	}); changeErr != nil {
		return changeErr
	}

	if lockedKey != "" {
		s.PruneRoutineFromStates(slug, lockedKey)
	}
	if unlock != nil {
		unlock()
		unlock = nil
	}
	s.PruneRoutineFromStates(slug, "")
	s.Invalidate()
	return nil
}

// ---------------------------------------------------------------- Dreaming

// DreamUpdateRequest carries parsed Dreaming settings from either Web forms or
// /api/ui/action. When Enabled is explicitly false, UpdateDreamConfig performs
// a 1-click disable that preserves saved policy choices.
type DreamUpdateRequest struct {
	Enabled           *bool
	FullUpdate        bool
	Cadence           string
	SessionThreshold  *uint32
	DeepIntervalDays  *uint32
	MachineSet        bool
	Machine           string
	AgentSet          bool
	Agent             string
	MemoryScope       string
	InstructionsScope string
	SkillsScope       string
}

// UpdateDreamConfig validates paired machine, agent, scopes, cadence, and
// thresholds consistently across Web and /api/ui/action, supporting 1-click
// disable (preserving saved choices), and commits mixtape/dream.toml.
func UpdateDreamConfig(s *State, actor Actor, req DreamUpdateRequest) (dream.Config, error) {
	if s == nil || s.Writer == nil || s.Sources.Knowledge == "" {
		return dream.Config{}, &WriteError{Status: http.StatusNotFound, Message: "Dreaming is unavailable."}
	}
	prev := ReadDreamConfig(s.Sources.Knowledge)
	next := prev

	// 1-click disable preserves saved schedule, machine, agent, and scope choices.
	if req.Enabled != nil && !*req.Enabled {
		next.Enabled = false
		if vErr := next.Validate(); vErr != nil {
			return dream.Config{}, &WriteError{Status: http.StatusBadRequest, Message: vErr.Error(), Wrapped: vErr}
		}
		if _, err := SaveDreamConfig(s, actor, next, prev.Enabled); err != nil {
			return dream.Config{}, err
		}
		return next, nil
	}

	if rawCad := strings.TrimSpace(req.Cadence); rawCad != "" {
		cad, ok := dream.ParseCadence(rawCad)
		if !ok {
			return dream.Config{}, &WriteError{Status: http.StatusBadRequest, Message: "Pick a valid Dreaming schedule."}
		}
		next.Cadence = cad
	}
	if req.SessionThreshold != nil {
		next.SessionThreshold = *req.SessionThreshold
	}
	if req.DeepIntervalDays != nil {
		next.DeepIntervalDays = *req.DeepIntervalDays
	}

	paired := s.Writer.Clients.List()
	findPaired := func(name string) (string, bool) {
		for _, cl := range paired {
			if strings.EqualFold(cl.Machine, name) {
				return cl.Machine, true
			}
		}
		return "", false
	}

	rawMachine := strings.TrimSpace(req.Machine)
	switch {
	case rawMachine == "__none__" || (req.MachineSet && rawMachine == "") || (req.FullUpdate && rawMachine == ""):
		next.Machine = nil
	case rawMachine == "":
		if prev.Machine != nil {
			if matched, found := findPaired(*prev.Machine); found {
				mCopy := matched
				next.Machine = &mCopy
			} else {
				next.Machine = nil
			}
		}
	default:
		matched, found := findPaired(rawMachine)
		if !found {
			return dream.Config{}, &WriteError{Status: http.StatusBadRequest, Message: "Pick a paired machine for Dreaming."}
		}
		mCopy := matched
		next.Machine = &mCopy
	}

	rawAgent := strings.TrimSpace(req.Agent)
	switch {
	case rawAgent == "__none__" || (req.AgentSet && rawAgent == "") || (req.FullUpdate && rawAgent == ""):
		next.Agent = nil
	case rawAgent == "":
		next.Agent = prev.Agent
	default:
		if rawAgent == "claude" {
			rawAgent = "claude-code"
		}
		a, okA := dream.ParseAgent(rawAgent)
		if !okA {
			return dream.Config{}, &WriteError{Status: http.StatusBadRequest, Message: "Pick a supported Dreaming agent."}
		}
		next.Agent = &a
	}

	parseScope := func(raw string, current dream.ScopeMode, label string) (dream.ScopeMode, error) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return current, nil
		}
		mode, ok := dream.ParseScopeMode(trimmed)
		if !ok {
			return current, &WriteError{Status: http.StatusBadRequest, Message: fmt.Sprintf("%s mode must be Off, Suggest, or On.", label)}
		}
		return mode, nil
	}
	var scErr error
	if next.Scopes.Memory, scErr = parseScope(req.MemoryScope, prev.Scopes.Memory, "Memory"); scErr != nil {
		return dream.Config{}, scErr
	}
	if next.Scopes.Instructions, scErr = parseScope(req.InstructionsScope, prev.Scopes.Instructions, "Instructions"); scErr != nil {
		return dream.Config{}, scErr
	}
	if next.Scopes.Skills, scErr = parseScope(req.SkillsScope, prev.Scopes.Skills, "Skills"); scErr != nil {
		return dream.Config{}, scErr
	}

	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	} else {
		next.Enabled = next.Scopes.AnyActive()
	}

	if vErr := next.Validate(); vErr != nil {
		return dream.Config{}, &WriteError{Status: http.StatusBadRequest, Message: vErr.Error(), Wrapped: vErr}
	}
	if _, err := SaveDreamConfig(s, actor, next, prev.Enabled); err != nil {
		return dream.Config{}, err
	}
	return next, nil
}

// ---------------------------------------------------------------- Cookies

// ToggleCookies enables or disables browser sign-in sync, propagating any
// Cookies.On/Off error, persisting hub settings, invalidating cached views,
// and nudging background sync.
func ToggleCookies(s *State, enabled bool) error {
	if s == nil || s.Writer == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "This hub is read-only."}
	}
	if s.Cookies != nil {
		var cErr error
		if enabled {
			cErr = s.Cookies.On()
		} else {
			cErr = s.Cookies.Off()
		}
		if cErr != nil {
			return &WriteError{Status: http.StatusInternalServerError, Message: cErr.Error(), Wrapped: cErr}
		}
	}
	st := s.Writer.Settings()
	st.Cookies = enabled
	if err := s.Writer.SaveSettings(st); err != nil {
		return &WriteError{Status: http.StatusInternalServerError, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	NudgeSync(s)
	return nil
}

// SetCookiesMode updates the cookie sync policy mode (allowlist or blocklist)
// and invalidates Hub views/SSE listeners.
func SetCookiesMode(s *State, rawMode string) (cookies.Mode, error) {
	if s == nil || s.Cookies == nil {
		return "", &WriteError{Status: http.StatusNotFound, Message: "Cookies unavailable."}
	}
	mode := cookies.Mode(strings.TrimSpace(rawMode))
	if mode != cookies.ModeAllowlist && mode != cookies.ModeBlocklist {
		return "", &WriteError{Status: http.StatusBadRequest, Message: "Invalid cookie sync mode."}
	}
	if err := s.Cookies.SetMode(mode); err != nil {
		return "", &WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return mode, nil
}

// SetCookiesMachineRole validates client membership, role, and optional browser
// slug, applies the cookie role, and invalidates Hub views/SSE listeners.
func SetCookiesMachineRole(s *State, clientID, rawRole, rawBrowser string) error {
	if s == nil || s.Cookies == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "Cookies unavailable."}
	}
	cid := strings.TrimSpace(clientID)
	if s.Writer == nil || !s.Writer.Clients.Knows(cid) {
		return &WriteError{Status: http.StatusNotFound, Message: "Machine not found."}
	}
	var role cookies.Role
	switch strings.TrimSpace(rawRole) {
	case "off":
		role = cookies.RoleOff
	case "source":
		role = cookies.RoleSource
	case "sink":
		role = cookies.RoleSink
	case "both":
		role = cookies.RoleBoth
	default:
		return &WriteError{Status: http.StatusBadRequest, Message: "Choose Off, Shares sign-ins, Receives sign-ins, or Both."}
	}
	var browser *cookies.Browser
	if bSlug := strings.TrimSpace(rawBrowser); bSlug != "" {
		b, okB := cookies.BrowserFromSlug(bSlug)
		if !okB {
			return &WriteError{Status: http.StatusBadRequest, Message: "That browser isn't one Mixtape reads."}
		}
		browser = &b
	}
	if err := s.Cookies.SetRole(cid, role, browser); err != nil {
		return &WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return nil
}

// KeepCookieSite adds or re-allows a cookie domain/target and invalidates cache.
func KeepCookieSite(s *State, domain string, target *cookies.CookieTarget) error {
	if s == nil || s.Cookies == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "Cookies unavailable."}
	}
	if err := s.Cookies.Keep(strings.TrimSpace(domain), target); err != nil {
		return &WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return nil
}

// RevokeCookieSite blocks a cookie domain/target and invalidates cache.
func RevokeCookieSite(s *State, domain string, target *cookies.CookieTarget) error {
	if s == nil || s.Cookies == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "Cookies unavailable."}
	}
	if err := s.Cookies.Revoke(strings.TrimSpace(domain), target); err != nil {
		return &WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return nil
}

// RemoveCookieSite removes a cookie domain from policy and invalidates cache.
func RemoveCookieSite(s *State, domain string) error {
	if s == nil || s.Cookies == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "Cookies unavailable."}
	}
	if _, err := s.Cookies.Remove(strings.TrimSpace(domain)); err != nil {
		return &WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return nil
}

// RevokeAllCookies clears all synced cookie vault blobs and invalidates cache.
func RevokeAllCookies(s *State) error {
	if s == nil || s.Cookies == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "Cookies unavailable."}
	}
	if _, err := s.Cookies.RevokeAll(); err != nil {
		return &WriteError{Status: http.StatusInternalServerError, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return nil
}

// ---------------------------------------------------------------- Settings & Artifacts Toggle

// HubSettingsRequest holds optional updates to Hub settings and artifacts.toml.
type HubSettingsRequest struct {
	PushAfterSave *bool
	Cookies       *bool
	Artifacts     *bool
}

// SaveHubSettings updates Hub settings (propagating Cookies.On/Off errors),
// commits mixtape/artifacts.toml via symlink-safe store.WriteFile when changed,
// invalidates cached snapshots/UIEvents, and nudges sync.
func SaveHubSettings(s *State, actor Actor, req HubSettingsRequest) error {
	if s == nil || s.Writer == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "This hub is read-only."}
	}
	st := s.Writer.Settings()
	prevCookies := st.Cookies
	settingsChanged := false

	if req.PushAfterSave != nil {
		st.PushAfterSave = *req.PushAfterSave
		settingsChanged = true
	}
	if req.Cookies != nil {
		st.Cookies = *req.Cookies
		settingsChanged = true
		if st.Cookies != prevCookies && s.Cookies != nil {
			var cErr error
			if st.Cookies {
				cErr = s.Cookies.On()
			} else {
				cErr = s.Cookies.Off()
			}
			if cErr != nil {
				return &WriteError{Status: http.StatusInternalServerError, Message: cErr.Error(), Wrapped: cErr}
			}
		}
	}
	if settingsChanged {
		if err := s.Writer.SaveSettings(st); err != nil {
			return &WriteError{Status: http.StatusInternalServerError, Message: err.Error(), Wrapped: err}
		}
	}
	if req.Artifacts != nil && s.Sources.Knowledge != "" {
		cfgText := store.ArtifactConfigTOML(artifacts.Settings{Enabled: *req.Artifacts})
		if _, err := CommitAs(s, actor, []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.Sources.Knowledge,
			Paths:   []string{artifacts.ArtifactsFile},
			Message: "Update artifacts setting",
		}}, func() error {
			return store.WriteFile(s.Sources.Knowledge, artifacts.ArtifactsFile, []byte(cfgText))
		}); err != nil {
			return err
		}
	}
	s.Invalidate()
	NudgeSync(s)
	return nil
}

// ---------------------------------------------------------------- Machines, Board & Auth Ops

// UnpairMachineClient removes a paired client, cleans up orphaned gateway/board
// state, and invalidates cached views/SSE listeners.
func UnpairMachineClient(s *State, clientID string) error {
	if s == nil || s.Writer == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "This hub is read-only."}
	}
	id := strings.TrimSpace(clientID)
	if id == "" {
		return &WriteError{Status: http.StatusBadRequest, Message: "Client ID is required."}
	}
	if err := s.Writer.Clients.Remove(id); err != nil {
		return &WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	ForgetUnpairedGateway(s)
	ForgetUnpairedBoard(s)
	s.Invalidate()
	return nil
}

// ForgetMachine removes a non-hub machine and all its paired clients, cleans up
// orphaned gateway/board state, and invalidates cached views/SSE listeners.
func ForgetMachine(s *State, name string) error {
	if s == nil || s.Writer == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "This hub is read-only."}
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return &WriteError{Status: http.StatusBadRequest, Message: "Machine name is required."}
	}
	if strings.EqualFold(trimmed, s.HubName) {
		return &WriteError{Status: http.StatusBadRequest, Message: "Cannot forget the hub machine."}
	}
	_, mErr := s.Writer.Machines.Remove(trimmed)
	ignoreErr(mErr)
	_, cErr := s.Writer.Clients.RemoveMachine(trimmed)
	ignoreErr(cErr)
	ForgetUnpairedGateway(s)
	ForgetUnpairedBoard(s)
	s.Invalidate()
	return nil
}

// RevokeMachineGatewayToken revokes a paired client's gateway token and
// invalidates cached views/SSE listeners.
func RevokeMachineGatewayToken(s *State, clientID string) error {
	if s == nil || s.Gateway == nil {
		return &WriteError{Status: http.StatusBadRequest, Message: "Gateway token target is required."}
	}
	id := strings.TrimSpace(clientID)
	if id == "" {
		return &WriteError{Status: http.StatusBadRequest, Message: "Gateway token target is required."}
	}
	if _, err := s.Gateway.Tokens.Revoke(id); err != nil {
		return &WriteError{Status: http.StatusInternalServerError, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return nil
}

// BoardActionInput carries transport-neutral parameters for constructing a
// Work Board action (reply or workflow signal/resume/withdraw).
type BoardActionInput struct {
	ActionType string
	Target     string
	ThreadID   string
	RunID      string
	WaitName   string
	ValueJSON  string
	Message    string
	Reason     string
}

// BuildBoardAction builds a canonical board.Action shared across Web HTML and
// /api/ui/action.
func BuildBoardAction(in BoardActionInput) board.Action {
	actionType := strings.TrimSpace(in.ActionType)
	target := strings.TrimSpace(in.Target)
	runID := strings.TrimSpace(in.RunID)
	if runID == "" {
		runID = target
	}
	var act board.Action
	switch actionType {
	case "signal_workflow":
		valJSON := strings.TrimSpace(in.ValueJSON)
		if valJSON == "" {
			valJSON = fmt.Sprintf("%q", strings.TrimSpace(in.Message))
		}
		act.Value = board.ActionSignalWorkflow{
			RunID:     runID,
			WaitName:  strings.TrimSpace(in.WaitName),
			ValueJSON: valJSON,
		}
	case "resume_workflow":
		act.Value = board.ActionResumeWorkflow{
			RunID: runID,
		}
	case "withdraw_workflow":
		var reason *string
		if rStr := strings.TrimSpace(in.Reason); rStr != "" {
			reason = &rStr
		}
		act.Value = board.ActionWithdrawWorkflow{
			RunID:    runID,
			WaitName: strings.TrimSpace(in.WaitName),
			Reason:   reason,
		}
	default:
		threadID := strings.TrimSpace(in.ThreadID)
		if threadID == "" {
			threadID = target
		}
		act.Value = board.ActionReplyThread{
			ThreadID: threadID,
			Message:  strings.TrimSpace(in.Message),
		}
	}
	return act
}

// PauseSyncDelegation revokes the active background-sync delegation immediately
// and invalidates Hub views/SSE listeners.
func PauseSyncDelegation(s *State) error {
	if s == nil || s.Writer == nil || s.Writer.Delegation == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "Background sync delegation is unavailable."}
	}
	if err := s.Writer.Delegation.Pause(); err != nil {
		return &WriteError{Status: http.StatusInternalServerError, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return nil
}

// RemovePasskey removes an owner passkey, ends all sessions tied to it, and
// invalidates Hub views/SSE listeners.
func RemovePasskey(s *State, keyID string) error {
	if s == nil || s.Writer == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "Passkeys unavailable."}
	}
	sig := s.Writer.CurrentSigner()
	if sig == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "Passkeys unavailable."}
	}
	id := strings.TrimSpace(keyID)
	if id == "" {
		return &WriteError{Status: http.StatusBadRequest, Message: "Passkey ID is required."}
	}
	if err := sig.Remove(id); err != nil {
		return &WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	if s.Writer.Auth != nil {
		s.Writer.Auth.EndSessionsOf(id)
	}
	s.Invalidate()
	return nil
}

// SignOutEverywhere ends all active owner sessions and invalidates views.
func SignOutEverywhere(s *State) error {
	if s == nil || s.Writer == nil || s.Writer.Auth == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "This hub is read-only."}
	}
	s.Writer.Auth.EndAll()
	s.Invalidate()
	return nil
}

// CreateCLIToken mints a named CLI token and invalidates Hub views.
func CreateCLIToken(s *State, name string) (webauth.CLIToken, webauth.SecretString, error) {
	if s == nil || s.Writer == nil || s.Writer.Tokens == nil {
		return webauth.CLIToken{}, webauth.SecretString{}, &WriteError{Status: http.StatusNotFound, Message: "CLI tokens unavailable."}
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return webauth.CLIToken{}, webauth.SecretString{}, &WriteError{Status: http.StatusBadRequest, Message: "Name the CLI token first."}
	}
	rec, rawTok, err := s.Writer.Tokens.Create(trimmed)
	if err != nil {
		return webauth.CLIToken{}, webauth.SecretString{}, &WriteError{Status: http.StatusInternalServerError, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return rec, rawTok, nil
}

// RevokeCLIToken removes a CLI token by ID and invalidates Hub views.
func RevokeCLIToken(s *State, id string) error {
	if s == nil || s.Writer == nil || s.Writer.Tokens == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "CLI tokens unavailable."}
	}
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return &WriteError{Status: http.StatusBadRequest, Message: "Token ID is required."}
	}
	if _, err := s.Writer.Tokens.Remove(trimmed); err != nil {
		return &WriteError{Status: http.StatusInternalServerError, Message: err.Error(), Wrapped: err}
	}
	s.Invalidate()
	return nil
}

// RevokeConnectedApp revokes an OAuth grant by ID and invalidates Hub views.
func RevokeConnectedApp(s *State, id string) (bool, error) {
	if s == nil || s.Writer == nil || s.Writer.OAuth == nil {
		return false, &WriteError{Status: http.StatusNotFound, Message: "Connected apps unavailable."}
	}
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return false, &WriteError{Status: http.StatusBadRequest, Message: "Connected app ID is required."}
	}
	removed, err := s.Writer.OAuth.RevokeGrant(trimmed)
	if err != nil {
		return false, &WriteError{Status: http.StatusInternalServerError, Message: err.Error(), Wrapped: err}
	}
	if removed {
		s.Invalidate()
	}
	return removed, nil
}
