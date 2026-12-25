package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func (s *Server) agentStateMap() map[kernel.Slug]coreagents.SyncState {
	out := make(map[kernel.Slug]coreagents.SyncState)
	if s.state == nil || s.state.AgentStates == nil {
		return out
	}
	listed, err := s.state.AgentStates.List()
	if err != nil {
		return out
	}
	for _, st := range listed {
		out[st.Slug] = st
	}
	return out
}

func (s *Server) loadAgentState(slug kernel.Slug) *coreagents.SyncState {
	if s.state == nil || s.state.AgentStates == nil {
		return nil
	}
	st, ok, err := s.state.AgentStates.Load(slug)
	if err != nil || !ok {
		return nil
	}
	return &st
}

func (s *Server) availableKeystoreNames() []string {
	if s.state == nil || s.state.Gateway == nil || s.state.Gateway.Keystore() == nil {
		return nil
	}
	names, err := s.state.Gateway.Keystore().List()
	if err != nil {
		return nil
	}
	return names
}

func looksSensitiveInput(v string) bool {
	if v == "" {
		return false
	}
	if secret.LooksLikeSecret(v) {
		return true
	}
	_, hasSecret := secret.FirstLine(v)
	return hasSecret
}

func (s *Server) remoteMCPURL() string {
	if s.state != nil && s.state.Writer != nil {
		if origin := strings.TrimRight(strings.TrimSpace(s.state.Writer.Origin), "/"); origin != "" {
			return origin + "/mcp"
		}
	}
	return "/mcp"
}

func (s *Server) buildAgentsListView(
	snap *hubapi.Snapshot,
	openConnect bool,
	expandDiscovery bool,
	form webviews.AgentConnectForm,
	signIn webviews.AgentSignInForm,
	importBanner *webviews.AgentImportBanner,
	justImportedSlug string,
) webviews.AgentsListView {
	states := s.agentStateMap()
	rows := make([]webviews.AgentRow, 0, len(snap.Catalog.Workspaces))
	syncedCount := 0
	attentionCount := 0

	for i := range snap.Catalog.Workspaces {
		ws := &snap.Catalog.Workspaces[i]
		files := webviews.WorkspaceAllFiles(ws)
		hasInstr, notesCount, skillsCount, routinesCount, mcpCount := webviews.WorkspaceInventoryCounts(ws)
		var stPtr *coreagents.SyncState
		if st, ok := states[ws.Config.Slug]; ok {
			cp := st
			stPtr = &cp
		}
		badge, lastTxt, errTxt := webviews.AgentSyncBadgeOf(stPtr, len(files), formatRelTime)
		if ws.Config.Paused && badge.State != "error" && badge.State != "conflict" {
			badge = webviews.AgentSyncBadge{State: "paused", LED: "locked", Label: "Paused", Detail: "Source paused"}
		}
		switch badge.State {
		case "synced":
			syncedCount++
		case "error", "conflict":
			attentionCount++
		}
		conflictCount := 0
		if stPtr != nil {
			conflictCount = len(stPtr.Conflicts)
		}
		avatarHref, hasAvatar := webviews.AgentAvatarHref(ws.Config)
		rows = append(rows, webviews.AgentRow{
			Slug:          string(ws.Config.Slug),
			DisplayName:   ws.Config.EffectiveDisplayName(),
			Provider:      ws.Config.Provider.DisplayName(),
			ProviderID:    ws.Config.Provider.ID(),
			ModeLabel:     webviews.AgentModeLabel(ws.Config.Mode),
			IsTwoWay:      ws.Config.Mode == coreagents.SyncModeTwoWay,
			ConflictCount: conflictCount,
			Route:         webviews.AgentRouteSummary(ws.Config),
			Machine:       ws.Config.Machine,
			Paused:        ws.Config.Paused,
			MigratedTo:    ws.Config.MigratedTo,
			Sync:          badge,
			LastSyncText:  lastTxt,
			FileCount:     len(files),
			MemoryCount:   notesCount,
			SkillCount:    skillsCount,
			ChannelCount:  len(ws.Channels),
			RoutineCount:  routinesCount,
			MCPCount:      mcpCount,
			FlagCount:     len(ws.Flags),
			InventoryText: webviews.FormatAgentInventoryCounts(hasInstr, notesCount, skillsCount, routinesCount, mcpCount),
			ErrorText:     errTxt,
			Href:          "/agents/" + string(ws.Config.Slug),
			MigrateHref:   "/agents/" + string(ws.Config.Slug) + "?migrate=1#migrate-agent",
			JustImported:  justImportedSlug != "" && string(ws.Config.Slug) == justImportedSlug,
			HasAvatar:     hasAvatar,
			AvatarIsBloub: webviews.AgentAvatarIsBloub(ws.Config),
			AvatarHref:    avatarHref,
			Icon:          webviews.AgentProviderIcon(ws.Config.Provider),
		})
	}

	keystoreKeys := s.availableKeystoreNames()

	if form.Provider == "" {
		form.Provider = coreagents.ProviderOpenBot.ID()
	}
	form.IsDot = form.Provider == coreagents.ProviderDot.ID()
	form.Providers = webviews.AgentProvidersList(form.Provider)
	form.Machines = s.state.KnownMachines()
	form.KeystoreKeys = keystoreKeys
	prov, pErr := coreagents.ParseProviderKind(form.Provider)
	if pErr != nil {
		prov = coreagents.ProviderOpenBot
	}
	form.CLISnippet = webviews.AgentCLISyncSnippet(form.Slug, prov)
	form.RemoteMCPURL = s.remoteMCPURL()
	form.DotPrompt = webviews.AgentDotBackupPrompt(form.Slug, form.DisplayName)
	form.DotStdioSnippet = webviews.AgentDotStdioSnippet()

	if signIn.Provider == "" {
		signIn.Provider = coreagents.ProviderGrokBot.ID()
	}
	signIn.Providers = webviews.AgentSignInProvidersList(signIn.Provider)
	signIn.KeystoreKeys = keystoreKeys

	discoveredRaw := s.state.DiscoveredAgents()
	discoveredGroups := webviews.GroupDiscoveredAgents(discoveredRaw, expandDiscovery)

	return webviews.AgentsListView{
		Rows:            rows,
		TotalCount:      len(rows),
		SyncedCount:     syncedCount,
		AttentionCount:  attentionCount,
		DiscoveredTotal: len(discoveredRaw),
		Discovered:      discoveredGroups,
		ImportBanner:    importBanner,
		OpenConnect:     openConnect,
		Connect:         form,
		SignIn:          signIn,
		ConnectHref:     "/agents?connect=1#connect-agent",
		SignInHref:      "/agents?signin=1#platform-signin",
		CancelHref:      "/agents",
		CLISnippet:      webviews.AgentCLISyncSnippet("openbot-ops", coreagents.ProviderOpenBot),
		Icon:            webviews.IconPersistentAgent,
	}
}

func (s *Server) handleAgentsPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/agents", "", s.handleAgentsPageInner)
}

func (s *Server) handleAgentsPageInner(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	q := r.URL.Query()
	page := s.buildPageForRequest(r, "/agents", "Agents", snap, "global", false)

	var importBanner *webviews.AgentImportBanner
	justImportedSlug := ""
	if rawImported := strings.TrimSpace(q.Get("imported")); rawImported != "" {
		if n, pErr := strconv.Atoi(rawImported); pErr == nil && n > 0 {
			var openHref, openName string
			if rawFirst := strings.TrimSpace(q.Get("first")); rawFirst != "" {
				if slug, sErr := kernel.NewSlug(rawFirst); sErr == nil {
					if ws, found := webviews.FindWorkspaceBySlug(snap.Catalog.Workspaces, slug); found {
						openHref = "/agents/" + string(slug)
						openName = ws.Config.EffectiveDisplayName()
						justImportedSlug = string(slug)
					}
				}
			}
			title := fmt.Sprintf("Imported %s", webviews.Plural(n, "agent", "agents"))
			if n == 1 && openName != "" {
				title = fmt.Sprintf("Imported %s", openName)
			}
			importBanner = &webviews.AgentImportBanner{
				Title:         title,
				Sub:           "Workspaces are backed up in Mixtape git. Private sign-in tokens stay encrypted on your Hub.",
				OpenAgentHref: openHref,
				OpenAgentName: openName,
			}
		}
	} else if removed := strings.TrimSpace(q.Get("removed")); removed != "" {
		if slug, okErr := kernel.NewSlug(removed); okErr == nil {
			page.Flash = fmt.Sprintf("Disconnected %s and removed its backed-up workspace.", slug)
		} else {
			page.Flash = "Disconnected agent workspace."
		}
	} else if q.Get("sent") == "1" {
		page.Flash = "Saved"
	}

	openConnect := q.Get("connect") == "1"
	expandDiscovery := q.Get("discover") == "1"
	form := webviews.AgentConnectForm{
		Provider: strings.TrimSpace(q.Get("provider")),
	}
	signIn := webviews.AgentSignInForm{
		Open:     q.Get("signin") == "1",
		Provider: strings.TrimSpace(q.Get("signin_provider")),
	}
	v := s.buildAgentsListView(snap, openConnect, expandDiscovery, form, signIn, importBanner, justImportedSlug)
	page.Totals = fmt.Sprintf("%d connected", v.TotalCount)
	s.renderPageForRequest(w, r, "agents.html", page, webviews.AgentsPage{
		Page: page,
		V:    v,
	})
}

func (s *Server) handleAgentConnect(w http.ResponseWriter, r *http.Request) {
	formVals, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}

	rawSlug := strings.TrimSpace(formVals.Get("slug"))
	rawDisplayName := strings.TrimSpace(formVals.Get("display_name"))
	rawProvider := strings.TrimSpace(formVals.Get("provider"))
	if rawProvider == "" {
		rawProvider = coreagents.ProviderOpenBot.ID()
	}
	rawMode := strings.TrimSpace(formVals.Get("mode"))
	rawMachine := strings.TrimSpace(formVals.Get("machine"))
	rawEndpoint := strings.TrimSpace(formVals.Get("endpoint"))
	rawSecretKey := strings.TrimSpace(formVals.Get("secret_key"))
	rawExternalID := strings.TrimSpace(formVals.Get("external_id"))
	rawModel := strings.TrimSpace(formVals.Get("model"))
	rawProviderName := strings.TrimSpace(formVals.Get("provider_name"))
	allowTailnet := isTruthyFormVal(formVals.Get("allow_tailnet"))

	connectForm := webviews.AgentConnectForm{
		Slug:         rawSlug,
		DisplayName:  rawDisplayName,
		Provider:     rawProvider,
		Machine:      rawMachine,
		Endpoint:     rawEndpoint,
		SecretKey:    rawSecretKey,
		ExternalID:   rawExternalID,
		Model:        rawModel,
		ProviderName: rawProviderName,
		AllowTailnet: allowTailnet,
	}

	renderValidationErr := func(msg string) {
		if wantsJSON(r.Header) {
			writeJSONError(w, http.StatusBadRequest, msg)
			return
		}
		if connectForm.SecretKey != "" && (!coreagents.ValidSecretKeyName(connectForm.SecretKey) || looksSensitiveInput(connectForm.SecretKey)) {
			connectForm.SecretKey = ""
		}
		if connectForm.Endpoint != "" && (strings.Contains(connectForm.Endpoint, "@") || looksSensitiveInput(connectForm.Endpoint)) {
			connectForm.Endpoint = ""
		}
		if looksSensitiveInput(connectForm.Slug) {
			connectForm.Slug = ""
		}
		if looksSensitiveInput(connectForm.Provider) {
			connectForm.Provider = coreagents.ProviderOpenBot.ID()
		}
		if looksSensitiveInput(connectForm.DisplayName) {
			connectForm.DisplayName = ""
		}
		if looksSensitiveInput(connectForm.Machine) {
			connectForm.Machine = ""
		}
		if looksSensitiveInput(connectForm.ExternalID) {
			connectForm.ExternalID = ""
		}
		if looksSensitiveInput(connectForm.Model) {
			connectForm.Model = ""
		}
		if looksSensitiveInput(connectForm.ProviderName) {
			connectForm.ProviderName = ""
		}
		snap, sErr := s.state.Snapshot()
		if sErr != nil {
			writePlain(w, http.StatusBadRequest, msg+"\n")
			return
		}
		page := s.buildPage(r.Header, "/agents", "Agents", snap, "global", false)
		connectForm.Error = msg
		v := s.buildAgentsListView(snap, true, false, connectForm, webviews.AgentSignInForm{}, nil, "")
		page.Totals = fmt.Sprintf("%d connected", v.TotalCount)
		s.renderPageStatus(w, http.StatusBadRequest, "agents.html", webviews.AgentsPage{
			Page: page,
			V:    v,
		})
	}

	slug, err := kernel.NewSlug(rawSlug)
	if err != nil {
		renderValidationErr("Workspace slug must be lowercase a-z, 0-9, and single hyphens.")
		return
	}
	provider, err := coreagents.ParseProviderKind(rawProvider)
	if err != nil {
		renderValidationErr("Choose a supported agent provider (OpenBot, GrokBot, Muse, or Dot).")
		return
	}
	if provider == coreagents.ProviderDot {
		rawMachine = ""
		rawEndpoint = ""
		rawSecretKey = ""
		allowTailnet = false
	}
	mode := coreagents.SyncModeBackup
	if rawMode != "" {
		parsedMode, mErr := coreagents.ParseSyncMode(rawMode)
		if mErr != nil || parsedMode != coreagents.SyncModeBackup {
			renderValidationErr("Only backup (read-only) mode is supported right now.")
			return
		}
		mode = parsedMode
	}
	if rawEndpoint != "" {
		if epErr := coreagents.ValidateEndpointWithOptions(rawEndpoint, allowTailnet); epErr != nil {
			renderValidationErr(epErr.Error())
			return
		}
	}
	if rawSecretKey != "" && !coreagents.ValidSecretKeyName(rawSecretKey) {
		renderValidationErr("Keystore secret name must be 1–64 chars of a-z, 0-9, '.', '_', or '-', starting with a-z or 0-9.")
		return
	}

	cfg := coreagents.WorkspaceConfig{
		Slug:         slug,
		Provider:     provider,
		DisplayName:  rawDisplayName,
		Mode:         mode,
		Machine:      rawMachine,
		Endpoint:     rawEndpoint,
		SecretKey:    rawSecretKey,
		ExternalID:   rawExternalID,
		Model:        rawModel,
		ProviderName: rawProviderName,
		AllowTailnet: allowTailnet,
	}
	if valErr := cfg.Validate(); valErr != nil {
		renderValidationErr(valErr.Error())
		return
	}
	formatted, fmtErr := coreagents.FormatWorkspaceConfig(cfg)
	if fmtErr != nil {
		renderValidationErr(fmtErr.Error())
		return
	}

	wsRelDir := path.Join(coreagents.WorkspacesDir, string(slug))
	relConfig := path.Join(wsRelDir, coreagents.WorkspaceConfigFile)
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{relConfig},
		Message: fmt.Sprintf("Connect %s agent workspace (%s)", slug, provider.ID()),
	}}

	unlock := s.state.LockAgentWorkspace(slug)
	defer unlock()

	// Refuse duplicate workspace slug inside the workspace lock + CommitChange
	// callback so concurrent connect/remove/sync calls serialize cleanly.
	alreadyExists := false
	_, changeErr := hubapi.CommitChange(s.state, r.Header, formVals.Get("csrf"), repos, func() error {
		kRoot, openErr := safefs.OpenRootNoSymlinkAncestors(s.state.Sources.Knowledge)
		if openErr != nil {
			return openErr
		}
		defer func() { ignoreErr(kRoot.Close()) }()

		if _, stErr := kRoot.Lstat(wsRelDir); stErr == nil {
			alreadyExists = true
			return fmt.Errorf("agent workspace %q is already connected", slug)
		} else if !errors.Is(stErr, os.ErrNotExist) {
			return stErr
		}

		if mkErr := ensureAgentSubdirsNoSymlink(kRoot, wsRelDir); mkErr != nil {
			return mkErr
		}
		return safefs.WriteAtomic(kRoot.Raw(), relConfig, []byte(formatted), 0o644)
	})
	if alreadyExists {
		renderValidationErr(fmt.Sprintf("Agent workspace %q is already connected.", slug))
		return
	}
	if changeErr != nil {
		hubapi.WriteChangeError(w, r, changeErr)
		return
	}

	s.finishSave(w, r, "/agents/"+string(slug)+"?connected=1")
}

// ---------------------------------------------------------------- Flow 1A: Batch Import Discovered Agents

func (s *Server) handleAgentsImportDiscovered(w http.ResponseWriter, r *http.Request) {
	formVals, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	selectedKeys := formVals["agent"]
	if len(selectedKeys) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Select at least one discovered agent to import.")
		return
	}

	discovered := s.state.DiscoveredAgents()
	byKey := make(map[string]coreagents.DiscoveredAgent, len(discovered))
	for _, d := range discovered {
		byKey[webviews.DiscoveredAgentKey(d)] = d
	}

	seen := make(map[string]struct{}, len(selectedKeys))
	batchItems := make([]hubapi.AgentConnectRequest, 0, len(selectedKeys))
	for _, rawKey := range selectedKeys {
		key := strings.TrimSpace(rawKey)
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		d, found := byKey[key]
		if !found {
			continue
		}
		seen[key] = struct{}{}
		batchItems = append(batchItems, hubapi.AgentConnectRequest{
			// Leave Slug empty so BatchConnectAgents derives a collision-free slug
			// automatically via DeriveWorkspaceSlug (zero hand-typed slugs!).
			Provider:    d.Provider.ID(),
			DisplayName: d.DisplayName,
			Mode:        coreagents.SyncModeBackup.ID(),
			Machine:     d.Machine,
			Endpoint:    d.Endpoint,
			ExternalID:  d.ExternalID,
		})
	}
	if len(batchItems) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "None of the selected discovered agents are still waiting to import.")
		return
	}

	csrf := formVals.Get("csrf")
	if csrf == "" {
		csrf = csrfHeader(r.Header)
	}
	res, statusCode, bErr := s.state.BatchConnectAgents(
		r.Context(),
		hubapi.OwnerActor(r.Header, csrf),
		hubapi.AgentBatchConnectRequest{Agents: batchItems, SyncNow: false},
	)
	if bErr != nil {
		var ce *hubapi.ChangeError
		if errors.As(bErr, &ce) {
			hubapi.WriteChangeError(w, r, ce)
			return
		}
		s.writeForbiddenOrJSON(w, r, statusCode, bErr.Error())
		return
	}

	next := fmt.Sprintf("/agents?imported=%d", len(res.Connected))
	if len(res.Connected) > 0 {
		next += "&first=" + url.QueryEscape(res.Connected[0].Slug)
	}
	s.finishSave(w, r, next)
}

// ---------------------------------------------------------------- Flow 1B: Direct Platform Sign-In (Probe & Import)

func (s *Server) handleAgentsSignInProbe(w http.ResponseWriter, r *http.Request) {
	webauth.MarkNoCompress(w)
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return
	}

	var (
		provider     string
		endpoint     string
		allowTailnet bool
		secretKey    string
		secretBuf    []byte
		isJSONReq    bool
	)
	defer func() { clear(secretBuf) }()

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		isJSONReq = true
		if _, ok := s.requireOwnerHeader(w, r); !ok {
			return
		}
		rawBody, readErr := io.ReadAll(io.LimitReader(r.Body, maxSmallJSONBytes+1))
		defer clear(rawBody)
		if readErr != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid sign-in request.")
			return
		}
		if int64(len(rawBody)) > maxSmallJSONBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Sign-in request exceeds size limit.")
			return
		}
		var req hubapi.AgentProbeRequest
		defer req.SecretValue.Clear()
		if err := json.Unmarshal(rawBody, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid sign-in probe JSON.")
			return
		}
		provider = strings.TrimSpace(req.Provider)
		endpoint = strings.TrimSpace(req.Endpoint)
		allowTailnet = req.AllowTailnet
		secretKey = strings.TrimSpace(req.SecretKey)
		if req.SecretValue.Len() > 0 {
			secretBuf = append([]byte(nil), req.SecretValue.Bytes()...)
		}
	} else {
		rawBody, readErr := io.ReadAll(io.LimitReader(r.Body, maxSmallJSONBytes+1))
		defer clear(rawBody)
		if readErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid sign-in request.")
			return
		}
		if int64(len(rawBody)) > maxSmallJSONBytes {
			s.writeForbiddenOrJSON(w, r, http.StatusRequestEntityTooLarge, "Sign-in request exceeds size limit.")
			return
		}
		vals, secBytes, pErr := parseFormBytesWithSecret(rawBody, "secret_value")
		if pErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid sign-in form submission.")
			return
		}
		secretBuf = secBytes
		csrf := vals.Get("csrf")
		if csrf == "" {
			csrf = csrfHeader(r.Header)
		}
		if _, _, ok := s.state.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.state.Writer.Origin, csrf); !ok {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
			return
		}
		provider = strings.TrimSpace(vals.Get("provider"))
		endpoint = strings.TrimSpace(vals.Get("endpoint"))
		allowTailnet = isTruthyFormVal(vals.Get("allow_tailnet"))
		secretKey = strings.TrimSpace(vals.Get("secret_key"))
	}

	if provider == "" {
		provider = coreagents.ProviderGrokBot.ID()
	}

	// Zero-terminal convenience: if the owner pasted a write-only sign-in token
	// without specifying an explicit keystore key name, derive a clean, valid
	// keystore key name automatically (never containing the token itself).
	if len(bytes.TrimSpace(secretBuf)) > 0 && secretKey == "" {
		secretKey = deriveAgentSecretKeyName(provider, endpoint, s.availableKeystoreNames())
	}

	res, statusCode, errMsg := s.state.ProbeRemoteAgents(
		r.Context(),
		provider,
		endpoint,
		allowTailnet,
		secretKey,
		secretBuf,
		"",
		"",
	)
	if errMsg != "" {
		safeErr := webviews.SanitizeAgentError(errMsg)
		if safeErr == "" {
			safeErr = "Could not connect to the remote agent server."
		}
		if isJSONReq || wantsJSON(r.Header) {
			writeJSONNoCompress(w, statusCode, map[string]string{"error": safeErr})
			return
		}
		s.renderSignInFallback(w, r, statusCode, webviews.AgentSignInForm{
			Open:         true,
			Provider:     safeProviderID(provider),
			Endpoint:     safeEchoEndpoint(endpoint),
			AllowTailnet: allowTailnet,
			SecretKey:    safeEchoSecretKey(secretKey),
			Error:        safeErr,
		})
		return
	}

	if isJSONReq || wantsJSON(r.Header) {
		writeJSONNoCompress(w, http.StatusOK, map[string]any{
			"ok":            true,
			"provider":      res.Provider,
			"endpoint":      res.Endpoint,
			"allow_tailnet": res.AllowTailnet,
			"secret_key":    res.SecretKey,
			"secret_saved":  res.SecretSaved,
			"count":         len(res.Discovered),
			"discovered":    res.Discovered,
		})
		return
	}

	probed := make([]webviews.DiscoveredAgentItem, 0, len(res.Discovered))
	for _, d := range res.Discovered {
		selJSON, mErr := json.Marshal(signInImportAgentSelection{
			DisplayName: d.DisplayName,
			ExternalID:  d.ExternalID,
			Machine:     d.Machine,
			Role:        d.Role,
		})
		if mErr != nil {
			continue
		}
		probed = append(probed, webviews.DiscoveredAgentItem{
			Key:           webviews.DiscoveredAgentKey(d),
			DisplayName:   d.DisplayName,
			Provider:      d.Provider.DisplayName(),
			ProviderID:    d.Provider.ID(),
			Role:          d.Role,
			Machine:       d.Machine,
			ExternalID:    d.ExternalID,
			SuggestedSlug: string(d.SuggestedSlug),
			Endpoint:      res.Endpoint,
			NotesCount:    d.NotesCount,
			SkillsCount:   d.SkillsCount,
			RoutinesCount: d.RoutinesCount,
			MCPCount:      d.MCPCount,
			CountsSummary: webviews.FormatAgentInventoryCounts(true, d.NotesCount, d.SkillsCount, d.RoutinesCount, d.MCPCount),
			SelectionJSON: string(selJSON),
		})
	}
	probedHost := res.Endpoint
	if u, uErr := url.Parse(res.Endpoint); uErr == nil && u.Host != "" {
		probedHost = u.Host
	}
	var errNotice string
	if len(probed) == 0 {
		errNotice = "Connected to server, but no agents were returned."
	}
	s.renderSignInFallback(w, r, http.StatusOK, webviews.AgentSignInForm{
		Open:         true,
		Provider:     res.Provider,
		Endpoint:     res.Endpoint,
		AllowTailnet: res.AllowTailnet,
		SecretKey:    res.SecretKey,
		SecretSaved:  res.SecretSaved,
		Error:        errNotice,
		Probed:       probed,
		ProbedHost:   probedHost,
	})
}

func (s *Server) renderSignInFallback(w http.ResponseWriter, r *http.Request, status int, signIn webviews.AgentSignInForm) {
	snap, sErr := s.state.Snapshot()
	if sErr != nil {
		writePlain(w, status, "Something went wrong.\n")
		return
	}
	page := s.buildPage(r.Header, "/agents", "Agents", snap, "global", false)
	v := s.buildAgentsListView(snap, false, false, webviews.AgentConnectForm{}, signIn, nil, "")
	page.Totals = fmt.Sprintf("%d connected", v.TotalCount)
	s.renderPageStatus(w, status, "agents.html", webviews.AgentsPage{
		Page: page,
		V:    v,
	})
}

type signInImportJSONReq struct {
	Provider     string                       `json:"provider"`
	Endpoint     string                       `json:"endpoint"`
	AllowTailnet bool                         `json:"allow_tailnet,omitempty"`
	SecretKey    string                       `json:"secret_key,omitempty"`
	Agents       []signInImportAgentSelection `json:"agents"`
}

type signInImportAgentSelection struct {
	DisplayName string `json:"display_name"`
	ExternalID  string `json:"external_id,omitempty"`
	Machine     string `json:"machine,omitempty"`
	Role        string `json:"role,omitempty"`
}

func (s *Server) handleAgentsSignInImport(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return
	}

	var (
		provider     string
		endpoint     string
		allowTailnet bool
		secretKey    string
		csrf         string
		selections   []signInImportAgentSelection
		isJSONReq    bool
	)

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		isJSONReq = true
		if _, ok := s.requireOwnerHeader(w, r); !ok {
			return
		}
		var req signInImportJSONReq
		if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid import request JSON.")
			return
		}
		provider = strings.TrimSpace(req.Provider)
		endpoint = strings.TrimSpace(req.Endpoint)
		allowTailnet = req.AllowTailnet
		secretKey = strings.TrimSpace(req.SecretKey)
		selections = req.Agents
		csrf = csrfHeader(r.Header)
	} else {
		formVals, _, ok := s.requireOwnerForm(w, r)
		if !ok {
			return
		}
		provider = strings.TrimSpace(formVals.Get("provider"))
		endpoint = strings.TrimSpace(formVals.Get("endpoint"))
		allowTailnet = isTruthyFormVal(formVals.Get("allow_tailnet"))
		secretKey = strings.TrimSpace(formVals.Get("secret_key"))
		csrf = formVals.Get("csrf")
		if csrf == "" {
			csrf = csrfHeader(r.Header)
		}
		for _, rawSel := range formVals["selected_agent"] {
			var sel signInImportAgentSelection
			if err := json.Unmarshal([]byte(rawSel), &sel); err == nil {
				selections = append(selections, sel)
			}
		}
	}

	prov, pErr := coreagents.ParseProviderKind(provider)
	if pErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Choose a supported agent provider (OpenBot, GrokBot, or Muse).")
		return
	}
	if epErr := coreagents.ValidateEndpointWithOptions(endpoint, allowTailnet); epErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, epErr.Error())
		return
	}
	if secretKey != "" && (!coreagents.ValidSecretKeyName(secretKey) || secret.LooksLikeSecret(secretKey)) {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid Hub keystore secret name.")
		return
	}
	if len(selections) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Select at least one remote agent to import.")
		return
	}

	hostLabel := ""
	if u, uErr := url.Parse(endpoint); uErr == nil && u.Hostname() != "" {
		hostLabel = u.Hostname()
	}

	batchItems := make([]hubapi.AgentConnectRequest, 0, len(selections))
	for _, sel := range selections {
		name := strings.TrimSpace(sel.DisplayName)
		extID := strings.TrimSpace(sel.ExternalID)
		mach := strings.TrimSpace(sel.Machine)
		if mach == "" {
			mach = hostLabel
		}
		if looksSensitiveInput(name) || looksSensitiveInput(extID) || looksSensitiveInput(mach) {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Agent metadata cannot contain secret-shaped values.")
			return
		}
		batchItems = append(batchItems, hubapi.AgentConnectRequest{
			Provider:     prov.ID(),
			DisplayName:  name,
			Mode:         coreagents.SyncModeBackup.ID(),
			Machine:      mach,
			Endpoint:     endpoint,
			SecretKey:    secretKey,
			ExternalID:   extID,
			AllowTailnet: allowTailnet,
		})
	}

	res, statusCode, bErr := s.state.BatchConnectAgents(
		r.Context(),
		hubapi.OwnerActor(r.Header, csrf),
		hubapi.AgentBatchConnectRequest{Agents: batchItems, SyncNow: true},
	)
	if bErr != nil {
		var ce *hubapi.ChangeError
		if errors.As(bErr, &ce) {
			hubapi.WriteChangeError(w, r, ce)
			return
		}
		s.writeForbiddenOrJSON(w, r, statusCode, bErr.Error())
		return
	}

	next := fmt.Sprintf("/agents?imported=%d", len(res.Connected))
	if len(res.Connected) > 0 {
		next += "&first=" + url.QueryEscape(res.Connected[0].Slug)
	}
	if isJSONReq || wantsJSON(r.Header) {
		if s.state.Writer != nil {
			hubapi.NudgeSync(s.state)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"count":     len(res.Connected),
			"connected": res.Connected,
			"redirect":  next,
		})
		return
	}
	s.finishSave(w, r, next)
}

// ---------------------------------------------------------------- Flow 2: Tabbed Agent Detail Inspector

func (s *Server) handleAgentDetail(w http.ResponseWriter, r *http.Request) {
	s.renderAgentDetailWithPreview(w, r, http.StatusOK, nil, "")
}

func (s *Server) renderAgentDetailWithPreview(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	pushPreview *webviews.AgentPushPreviewView,
	flashOverride string,
) {
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	q := r.URL.Query()
	fileParam := strings.TrimSpace(q.Get("file"))
	if fileParam != "" {
		if pathErr := coreagents.ValidateIndexedMarkdownPath(fileParam); pathErr != nil {
			writePlain(w, http.StatusBadRequest, "Invalid workspace file path.\n")
			return
		}
	}
	tabParam := strings.TrimSpace(q.Get("tab"))
	activeTab := webviews.NormalizeAgentTab(tabParam, fileParam)

	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	ws, found := webviews.FindWorkspaceBySlug(snap.Catalog.Workspaces, slug)
	if !found {
		s.handleNotFound(w, r)
		return
	}

	allFiles := webviews.WorkspaceAllFiles(ws)
	selectedPath := fileParam
	if selectedPath == "" && len(allFiles) > 0 {
		selectedPath = allFiles[0].RelPath
	}

	var matched *coreagents.WorkspaceFile
	fileRows := make([]webviews.AgentFileRow, 0, len(allFiles))
	for i := range allFiles {
		f := &allFiles[i]
		active := f.RelPath == selectedPath
		if active {
			cp := *f
			matched = &cp
		}
		raw := string(f.Body.Raw())
		href := webviews.AgentFileHref(string(slug), f.RelPath)
		risk := webviews.RiskOf(f.Flags)
		fileRows = append(fileRows, webviews.AgentFileRow{
			RelPath:   f.RelPath,
			Name:      f.Name,
			Kind:      string(f.Kind),
			KindLabel: webviews.AgentFileKindLabel(*f),
			SizeLabel: humanDecimalBytes(uint64(len(raw))), // #nosec G115 -- non-negative string length
			Href:      href,
			Active:    active,
			FlagCount: len(f.Flags),
			Risk:      risk,
		})
	}
	if fileParam != "" && matched == nil {
		s.handleNotFound(w, r)
		return
	}

	var preview *webviews.AgentFilePreview
	if matched != nil {
		diskRaw, rErr := webviews.ReadAgentWorkspaceMarkdown(s.state.Sources.Knowledge, slug, matched.RelPath)
		if rErr != nil {
			if errors.Is(rErr, safefs.ErrSymlink) {
				writePlain(w, http.StatusBadRequest, "Refused to read symlinked workspace file.\n")
				return
			}
			s.handleNotFound(w, r)
			return
		}
		href := webviews.AgentFileHref(string(slug), matched.RelPath)
		bodyWithheld := false
		sizeLabel := ""
		var bodyHTML template.HTML
		if _, hasSec := secret.FirstLine(diskRaw); hasSec {
			bodyWithheld = true
		} else {
			sizeLabel = humanDecimalBytes(uint64(len(diskRaw))) // #nosec G115 -- non-negative string length
			bodyHTML = webviews.RenderMarkdown(diskRaw, nil)
		}
		preview = &webviews.AgentFilePreview{
			RelPath:      matched.RelPath,
			Name:         matched.Name,
			KindLabel:    webviews.AgentFileKindLabel(*matched),
			SizeLabel:    sizeLabel,
			BodyHTML:     bodyHTML,
			BodyWithheld: bodyWithheld,
			Risk:         webviews.RiskOf(matched.Flags),
			Href:         href,
			Path:         s.shortenHome(matched.Path),
		}
	}

	readDisk := func(relPath string) (string, error) {
		return webviews.ReadAgentWorkspaceMarkdown(s.state.Sources.Knowledge, slug, relPath)
	}
	hasInstr, notesCount, skillsCount, routinesCount, mcpCount := webviews.WorkspaceInventoryCounts(ws)
	inventoryText := webviews.FormatAgentInventoryCounts(hasInstr, notesCount, skillsCount, routinesCount, mcpCount)
	identityDocs, memoryItems, skillItems, skillsDoc, routineItems, mcpDoc := webviews.BuildAgentTabContent(ws, readDisk, s.state.Sources.Home, "")
	skillItems = webviews.EnrichAgentSkillItems(skillItems, snap.Catalog.Skills)
	skillPicker := webviews.BuildAgentSkillPicker(snap.Catalog.Skills, ws.Config.Skills)

	stPtr := s.loadAgentState(slug)
	badge, lastTxt, errTxt := webviews.AgentSyncBadgeOf(stPtr, len(allFiles), formatRelTime)
	if ws.Config.Paused && badge.State != "error" && badge.State != "conflict" {
		badge = webviews.AgentSyncBadge{State: "paused", LED: "locked", Label: "Paused", Detail: "Source paused"}
	}
	conflictCount := 0
	var conflictRows []webviews.AgentConflictRow
	undoSHA := ""
	undoShortSHA := ""
	if stPtr != nil {
		conflictCount = len(stPtr.Conflicts)
		conflictRows = webviews.BuildAgentConflictRows(stPtr.Conflicts)
		undoSHA = strings.TrimSpace(stPtr.LastMigrationUndoSHA)
		if len(undoSHA) > 10 {
			undoShortSHA = undoSHA[:10]
		} else {
			undoShortSHA = undoSHA
		}
	}

	page := s.buildPage(r.Header, "/agents", ws.Config.EffectiveDisplayName(), snap, "global", false)
	page.IsDetail = true
	page.BackHref = "/agents"
	page.Totals = webviews.Plural(len(allFiles), "file", "files")

	var migrationBanner, migrationTargetHref, migrationTargetName string
	if flashOverride != "" {
		page.Flash = flashOverride
	} else if rawMigrated := strings.TrimSpace(q.Get("migrated")); rawMigrated != "" {
		if tk, tkErr := coreagents.ParseMigrationTargetKind(rawMigrated); tkErr == nil {
			migrationBanner = fmt.Sprintf("Migrated %s to %s with an automatic git restore point.", ws.Config.EffectiveDisplayName(), tk.DisplayName())
			if rawTarget := strings.TrimSpace(q.Get("target_slug")); rawTarget != "" {
				if tSlug, tsErr := kernel.NewSlug(rawTarget); tsErr == nil {
					if tws, okTarget := webviews.FindWorkspaceBySlug(snap.Catalog.Workspaces, tSlug); okTarget {
						migrationTargetHref = "/agents/" + string(tSlug)
						migrationTargetName = tws.Config.EffectiveDisplayName()
					}
				}
			}
		}
	} else if rawModeUpdated := strings.TrimSpace(q.Get("mode_updated")); rawModeUpdated != "" {
		if rawModeUpdated == coreagents.SyncModeTwoWay.ID() {
			page.Flash = "Two-way sync enabled. Review changes before sending whenever you're ready."
		} else if rawModeUpdated == coreagents.SyncModeBackup.ID() {
			page.Flash = "Switched back to backup (read-only) mode."
		}
	} else if q.Get("conflict_resolved") == "1" {
		page.Flash = "Conflict resolved."
	} else if rawPushed := strings.TrimSpace(q.Get("pushed")); rawPushed != "" {
		if n, pErr := strconv.Atoi(rawPushed); pErr == nil && n >= 0 {
			if q.Get("transport") == "push-queue" {
				page.Flash = fmt.Sprintf("Queued %s for the paired machine (expires in 15 min).", webviews.Plural(n, "file", "files"))
			} else if n == 0 {
				page.Flash = "Nothing changed to push."
			} else {
				page.Flash = fmt.Sprintf("Pushed %s to %s.", webviews.Plural(n, "file", "files"), ws.Config.EffectiveDisplayName())
			}
		}
	} else if q.Get("skills_saved") == "1" {
		page.Flash = fmt.Sprintf("Updated synced skills for %s.", ws.Config.EffectiveDisplayName())
	} else if q.Get("undone") == "1" {
		page.Flash = "Migration undone. Pre-migration snapshot restored cleanly in git."
	} else if q.Get("connected") == "1" {
		page.Flash = fmt.Sprintf("Connected %s in backup (read-only) mode.", ws.Config.EffectiveDisplayName())
	} else if q.Get("sent") == "1" {
		page.Flash = "Saved"
	}

	sublineParts := make([]string, 0, 2)
	if ws.Config.Machine != "" {
		sublineParts = append(sublineParts, ws.Config.Machine)
	}
	if ws.Config.Model != "" {
		sublineParts = append(sublineParts, ws.Config.Model)
	} else if ws.Config.ProviderName != "" {
		sublineParts = append(sublineParts, ws.Config.ProviderName)
	}

	migTargets, defaultDest := webviews.AgentMigrationTargets(ws.Config.Provider)
	isTwoWay := ws.Config.Mode == coreagents.SyncModeTwoWay
	isLocalOpenBot := ws.Config.Provider == coreagents.ProviderOpenBot && strings.TrimSpace(ws.Config.Endpoint) == ""
	canTwoWay := webviews.AgentCanTwoWay(ws.Config)
	avatarHref, hasAvatar := webviews.AgentAvatarHref(ws.Config)

	s.renderPageStatus(w, status, "agent_detail.html", webviews.AgentDetailPage{
		Page: page,
		V: webviews.AgentDetailView{
			Slug:                  string(slug),
			DisplayName:           ws.Config.EffectiveDisplayName(),
			Provider:              ws.Config.Provider.DisplayName(),
			ProviderID:            ws.Config.Provider.ID(),
			Mode:                  ws.Config.Mode.ID(),
			ModeLabel:             webviews.AgentModeLabel(ws.Config.Mode),
			IsTwoWay:              isTwoWay,
			IsLocalOpenBot:        isLocalOpenBot,
			IsDot:                 ws.Config.Provider == coreagents.ProviderDot,
			CanTwoWay:             canTwoWay,
			CanPushNow:            isTwoWay && canTwoWay && conflictCount == 0,
			NeedsLocalAllowPush:   webviews.AgentNeedsLocalAllowPush(ws.Config),
			AllowPushSnippet:      webviews.AgentAllowPushCLISnippet(string(slug), ws.Config.Provider),
			RemoteMCPURL:          s.remoteMCPURL(),
			DotPrompt:             webviews.AgentDotBackupPrompt(string(slug), ws.Config.DisplayName),
			DotStdioSnippet:       webviews.AgentDotStdioSnippet(),
			Paused:                ws.Config.Paused,
			MigratedTo:            ws.Config.MigratedTo,
			Machine:               ws.Config.Machine,
			Endpoint:              ws.Config.Endpoint,
			SecretKey:             ws.Config.SecretKey,
			ExternalID:            ws.Config.ExternalID,
			Model:                 ws.Config.Model,
			ProviderName:          ws.Config.ProviderName,
			AllowTailnet:          ws.Config.AllowTailnet,
			PollIntervalSecs:      ws.Config.EffectivePollIntervalSecs(),
			Sync:                  badge,
			LastSyncText:          lastTxt,
			ErrorText:             errTxt,
			ConflictCount:         conflictCount,
			Conflicts:             conflictRows,
			PushPreview:           pushPreview,
			ActiveTab:             activeTab,
			Tabs:                  webviews.AgentDetailTabs(string(slug), activeTab, notesCount, skillsCount, routinesCount, mcpCount, len(allFiles)),
			InventoryText:         inventoryText,
			SublineText:           strings.Join(sublineParts, " · "),
			IdentityDocs:          identityDocs,
			MemoryItems:           memoryItems,
			SkillItems:            skillItems,
			SkillPicker:           skillPicker,
			SkillsDoc:             skillsDoc,
			RoutineItems:          routineItems,
			MCPDoc:                mcpDoc,
			Files:                 fileRows,
			Selected:              preview,
			FileCount:             len(allFiles),
			MemoryCount:           notesCount,
			SkillCount:            skillsCount,
			ChannelCount:          len(ws.Channels),
			RoutineCount:          routinesCount,
			MCPCount:              mcpCount,
			FlagCount:             len(ws.Flags),
			CLISyncSnippet:        webviews.AgentCLISyncSnippet(string(slug), ws.Config.Provider),
			RemoveAction:          "/agents/" + string(slug) + "/remove",
			ModeAction:            "/agents/" + string(slug) + "/mode",
			SkillsAction:          "/agents/" + string(slug) + "/skills",
			SignInHref:            webauth.SignInHref("/agents/" + string(slug) + "?tab=skills"),
			ConflictResolveAction: "/agents/" + string(slug) + "/conflicts/resolve",
			PushPreviewAction:     "/agents/" + string(slug) + "/push/preview",
			PushAction:            "/agents/" + string(slug) + "/push",
			InstructionsHref:      "/instructions?scope=" + url.QueryEscape("agent:"+string(slug)),
			MemoryHref:            "/memory?scope=" + url.QueryEscape("agent:"+string(slug)),
			MigrateHref:           "/agents/" + string(slug) + "?migrate=1#migrate-agent",
			BundleHref:            "/agents/" + string(slug) + "/bundle.zip",
			MigrateAction:         "/agents/" + string(slug) + "/migrate",
			MigratePreviewHref:    "/agents/" + string(slug) + "/migrate/preview",
			MigrateUndoAction:     "/agents/" + string(slug) + "/migrate/undo",
			OpenMigrate:           q.Get("migrate") == "1",
			DefaultMigrateDest:    defaultDest,
			MigrationTargets:      migTargets,
			UndoSHA:               undoSHA,
			UndoShortSHA:          undoShortSHA,
			MigrationBanner:       migrationBanner,
			MigrationTargetHref:   migrationTargetHref,
			MigrationTargetName:   migrationTargetName,
			HasAvatar:             hasAvatar,
			AvatarIsBloub:         webviews.AgentAvatarIsBloub(ws.Config),
			AvatarHref:            avatarHref,
			Icon:                  webviews.AgentProviderIcon(ws.Config.Provider),
		},
	})
}

func (s *Server) handleAgentAvatar(w http.ResponseWriter, r *http.Request) {
	webauth.MarkNoCompress(w)
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writePlain(w, http.StatusNotFound, "Avatar not found.\n")
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	ws, found := webviews.FindWorkspaceBySlug(snap.Catalog.Workspaces, slug)
	if !found {
		writePlain(w, http.StatusNotFound, "Avatar not found.\n")
		return
	}
	data, contentType, _, rErr := webviews.ReadAgentAvatar(s.state.Sources.Knowledge, ws)
	if rErr != nil {
		writePlain(w, http.StatusNotFound, "Avatar not found.\n")
		return
	}
	markCustomCSP(w, "default-src 'none'; sandbox")
	markCustomCacheControl(w, "private, max-age=300")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		ignoreErr(writeAll(w, data))
	}
}

// ---------------------------------------------------------------- Flow 4: Two-Way Sync Mode, Conflict Resolution & PlanHash-Bound Push

func (s *Server) handleAgentMode(w http.ResponseWriter, r *http.Request) {
	var (
		modeRaw      string
		confirm      bool
		passkeyGrant string
		csrf         string
		sessKey      string
		isJSON       bool
	)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		isJSON = true
		var authOK bool
		sessKey, authOK = s.requireOwnerHeader(w, r)
		if !authOK {
			return
		}
		var req hubapi.AgentModeRequest
		if decErr := decodeBoundedJSON(r, maxSmallJSONBytes, &req); decErr != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid sync mode request JSON.")
			return
		}
		modeRaw = strings.TrimSpace(req.Mode)
		confirm = req.Confirm
		passkeyGrant = strings.TrimSpace(req.PasskeyGrant)
		csrf = csrfHeader(r.Header)
	} else {
		formVals, sk, authOK := s.requireOwnerForm(w, r)
		if !authOK {
			return
		}
		sessKey = sk
		modeRaw = strings.TrimSpace(formVals.Get("mode"))
		confirm = isTruthyFormVal(formVals.Get("confirm"))
		passkeyGrant = strings.TrimSpace(formVals.Get("passkey_grant"))
		if passkeyGrant == "" {
			passkeyGrant = strings.TrimSpace(formVals.Get("grant"))
		}
		csrf = formVals.Get("csrf")
		if csrf == "" {
			csrf = csrfHeader(r.Header)
		}
	}

	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}

	targetMode, mErr := coreagents.ParseSyncMode(modeRaw)
	if mErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Choose backup or two-way sync mode.")
		return
	}

	passkeyVerified := false
	if s.state != nil && s.state.Writer != nil && s.state.Writer.Auth != nil {
		if passkeyGrant != "" {
			passkeyVerified = s.state.Writer.Auth.UseGrant(passkeyGrant, sessKey, hubapi.ConfirmAgentTwoWay(slug))
		}
		if !passkeyVerified {
			passkeyVerified = s.state.Writer.Auth.IsVerified(sessKey)
		}
	}

	_, nextCfg, statusCode, modeErr := s.state.SetAgentSyncMode(
		r.Context(),
		hubapi.OwnerActor(r.Header, csrf),
		slug,
		targetMode,
		hubapi.AgentModeUpdateOptions{
			Confirm:         confirm,
			PasskeyVerified: passkeyVerified,
		},
	)
	if modeErr != nil {
		if errors.Is(modeErr, hubapi.ErrAgentModeNeedsPasskey) {
			if isJSON || wantsJSON(r.Header) {
				writeJSON(w, http.StatusForbidden, map[string]any{
					"error":         modeErr.Error(),
					"needs_passkey": true,
				})
				return
			}
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, modeErr.Error())
			return
		}
		var ce *hubapi.ChangeError
		if errors.As(modeErr, &ce) {
			hubapi.WriteChangeError(w, r, ce)
			return
		}
		s.writeForbiddenOrJSON(w, r, statusCode, modeErr.Error())
		return
	}

	next := "/agents/" + string(slug) + "?mode_updated=" + url.QueryEscape(nextCfg.Mode.ID())
	if isJSON || wantsJSON(r.Header) {
		if s.state.Writer != nil {
			hubapi.NudgeSync(s.state)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"slug":     string(slug),
			"mode":     nextCfg.Mode.ID(),
			"redirect": next,
		})
		return
	}
	s.finishSave(w, r, next)
}

func (s *Server) handleAgentSkills(w http.ResponseWriter, r *http.Request) {
	formVals, _, authOK := s.requireOwnerForm(w, r)
	if !authOK {
		return
	}

	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}

	csrf := formVals.Get("csrf")
	if csrf == "" {
		csrf = csrfHeader(r.Header)
	}

	rawSkills := formVals["skill"]
	_, _, statusCode, skErr := s.state.SetAgentWorkspaceSkills(
		r.Context(),
		hubapi.OwnerActor(r.Header, csrf),
		slug,
		rawSkills,
	)
	if skErr != nil {
		var ce *hubapi.ChangeError
		if errors.As(skErr, &ce) {
			hubapi.WriteChangeError(w, r, ce)
			return
		}
		s.writeForbiddenOrJSON(w, r, statusCode, skErr.Error())
		return
	}

	s.finishSave(w, r, "/agents/"+string(slug)+"?tab=skills&skills_saved=1")
}

func (s *Server) handleAgentConflictResolve(w http.ResponseWriter, r *http.Request) {
	var (
		relPath   string
		choiceRaw string
		isJSON    bool
	)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		isJSON = true
		if _, authOK := s.requireOwnerHeader(w, r); !authOK {
			return
		}
		var req hubapi.AgentResolveConflictRequest
		if decErr := decodeBoundedJSON(r, maxSmallJSONBytes, &req); decErr != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid conflict resolution JSON.")
			return
		}
		relPath = strings.TrimSpace(req.RelPath)
		choiceRaw = strings.TrimSpace(req.Choice)
	} else {
		formVals, _, authOK := s.requireOwnerForm(w, r)
		if !authOK {
			return
		}
		relPath = strings.TrimSpace(formVals.Get("rel_path"))
		choiceRaw = strings.TrimSpace(formVals.Get("choice"))
	}

	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}

	choice, cErr := coreagents.ParseConflictChoice(choiceRaw)
	if cErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Choose keep-local or keep-remote.")
		return
	}

	nextState, statusCode, rErr := s.state.ResolveAgentConflict(slug, relPath, choice)
	if rErr != nil {
		s.writeForbiddenOrJSON(w, r, statusCode, rErr.Error())
		return
	}

	next := "/agents/" + string(slug) + "?conflict_resolved=1"
	if isJSON || wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                  true,
			"slug":                string(slug),
			"rel_path":            relPath,
			"choice":              choice.String(),
			"remaining_conflicts": len(nextState.Conflicts),
			"redirect":            next,
		})
		return
	}
	s.finishSave(w, r, next)
}

func (s *Server) handleAgentPushPreview(w http.ResponseWriter, r *http.Request) {
	isJSON := false
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") || (ct == "" && wantsJSON(r.Header)) {
		isJSON = true
		if _, authOK := s.requireOwnerHeader(w, r); !authOK {
			return
		}
	} else {
		if _, _, authOK := s.requireOwnerForm(w, r); !authOK {
			return
		}
	}

	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}

	res, statusCode, pErr := s.state.PreviewAgentPush(r.Context(), slug)
	if pErr != nil {
		s.writeForbiddenOrJSON(w, r, statusCode, pErr.Error())
		return
	}

	if isJSON || wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, res)
		return
	}

	items := make([]webviews.AgentPushPreviewItemView, 0, len(res.Items))
	for _, it := range res.Items {
		shortSHA := it.SHA256
		if len(shortSHA) > 12 {
			shortSHA = shortSHA[:12]
		}
		items = append(items, webviews.AgentPushPreviewItemView{
			RelPath:   it.RelPath,
			KindLabel: string(it.FileKind),
			SizeLabel: humanDecimalBytes(uint64(max(it.Bytes, 0))), // #nosec G115 -- clamped >= 0
			SHA256:    it.SHA256,
			ShortSHA:  shortSHA,
			Risk:      webviews.RiskOf(it.Flags),
		})
	}
	shortPlan := res.PlanHash
	if len(shortPlan) > 16 {
		shortPlan = shortPlan[:16]
	}
	previewView := &webviews.AgentPushPreviewView{
		PlanHash:      res.PlanHash,
		PlanShortHash: shortPlan,
		Transport:     res.Transport,
		CanExecute:    res.CanExecute,
		Reason:        res.Reason,
		Items:         items,
		SecretBlocks:  res.SecretBlocks,
		HasConflicts:  res.HasConflicts,
		Warnings:      res.Warnings,
	}
	s.renderAgentDetailWithPreview(w, r, http.StatusOK, previewView, "")
}

func (s *Server) handleAgentPushExecute(w http.ResponseWriter, r *http.Request) {
	var (
		planHash string
		isJSON   bool
	)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		isJSON = true
		if _, authOK := s.requireOwnerHeader(w, r); !authOK {
			return
		}
		var req hubapi.AgentPushExecuteRequest
		if decErr := decodeBoundedJSON(r, maxSmallJSONBytes, &req); decErr != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid push request JSON.")
			return
		}
		planHash = strings.TrimSpace(req.PlanHash)
	} else {
		formVals, _, authOK := s.requireOwnerForm(w, r)
		if !authOK {
			return
		}
		planHash = strings.TrimSpace(formVals.Get("plan_hash"))
	}

	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}

	res, statusCode, eErr := s.state.ExecuteAgentPush(r.Context(), slug, planHash)
	if eErr != nil {
		s.writeForbiddenOrJSON(w, r, statusCode, eErr.Error())
		return
	}

	next := fmt.Sprintf("/agents/%s?pushed=%d&transport=%s", slug, res.Pushed, url.QueryEscape(res.Transport))
	if isJSON || wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         res.OK,
			"slug":       res.Slug,
			"transport":  res.Transport,
			"queued":     res.Queued,
			"push_id":    res.PushID,
			"machine":    res.Machine,
			"expires_at": res.ExpiresAt,
			"pushed":     res.Pushed,
			"plan_hash":  res.PlanHash,
			"message":    res.Message,
			"redirect":   next,
		})
		return
	}
	s.finishSave(w, r, next)
}

// ---------------------------------------------------------------- Flow 3: Cross-Platform Migration Preview, Execute, Undo & Bundle Export

func (s *Server) parseWebMigrateRequest(w http.ResponseWriter, r *http.Request) (req hubapi.AgentMigrateRequest, csrf string, isJSON bool, ok bool) {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		if _, authOK := s.requireOwnerHeader(w, r); !authOK {
			return hubapi.AgentMigrateRequest{}, "", true, false
		}
		if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid migration request JSON.")
			return hubapi.AgentMigrateRequest{}, "", true, false
		}
		return req, csrfHeader(r.Header), true, true
	}

	formVals, _, authOK := s.requireOwnerForm(w, r)
	if !authOK {
		return hubapi.AgentMigrateRequest{}, "", false, false
	}
	csrf = formVals.Get("csrf")
	if csrf == "" {
		csrf = csrfHeader(r.Header)
	}
	tk, err := coreagents.ParseMigrationTargetKind(formVals.Get("target"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return hubapi.AgentMigrateRequest{}, "", false, false
	}
	var targetSlug kernel.Slug
	if rawTS := strings.TrimSpace(formVals.Get("target_slug")); rawTS != "" {
		ts, tsErr := kernel.NewSlug(rawTS)
		if tsErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Target workspace slug must be lowercase a-z, 0-9, and single hyphens.")
			return hubapi.AgentMigrateRequest{}, "", false, false
		}
		targetSlug = ts
	}
	var cats *coreagents.MigrationCategories
	if rawCats := formVals["category"]; len(rawCats) > 0 {
		parsed, cErr := hubapi.ParseMigrationCategoriesSlice(rawCats)
		if cErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, cErr.Error())
			return hubapi.AgentMigrateRequest{}, "", false, false
		}
		cats = &parsed
	} else if formVals.Get("categories_present") == "1" {
		empty := coreagents.MigrationCategories{}
		cats = &empty
	}
	req = hubapi.AgentMigrateRequest{
		Target: coreagents.MigrationTarget{
			Kind:        tk,
			Slug:        targetSlug,
			DisplayName: strings.TrimSpace(formVals.Get("display_name")),
			Machine:     strings.TrimSpace(formVals.Get("machine")),
		},
		Mode:       strings.TrimSpace(formVals.Get("mode")),
		Categories: cats,
		PlanHash:   strings.TrimSpace(formVals.Get("plan_hash")),
	}
	return req, csrf, false, true
}

func (s *Server) handleAgentMigratePreview(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	req, _, _, ok := s.parseWebMigrateRequest(w, r)
	if !ok {
		return
	}
	mode := coreagents.MigrationCopy
	if strings.TrimSpace(req.Mode) != "" {
		parsedMode, mErr := coreagents.ParseMigrationMode(req.Mode)
		if mErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, mErr.Error())
			return
		}
		mode = parsedMode
	}
	cats := coreagents.AllMigrationCategories()
	if req.Categories != nil {
		cats = *req.Categories
	}
	if !cats.Any() {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Select at least one category to migrate.")
		return
	}
	plan, statusCode, pErr := s.state.PreviewAgentMigration(slug, req.Target, mode, cats)
	if pErr != nil {
		s.writeForbiddenOrJSON(w, r, statusCode, pErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, hubapi.MigrationPlanSummaryMap(plan))
}

func (s *Server) handleAgentMigrateExecute(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}
	req, csrf, isJSON, ok := s.parseWebMigrateRequest(w, r)
	if !ok {
		return
	}

	res, statusCode, mErr := s.state.ExecuteAgentMigration(
		r.Context(),
		hubapi.OwnerActor(r.Header, csrf),
		slug,
		req,
	)
	if mErr != nil {
		var ce *hubapi.ChangeError
		if errors.As(mErr, &ce) {
			hubapi.WriteChangeError(w, r, ce)
			return
		}
		s.writeForbiddenOrJSON(w, r, statusCode, mErr.Error())
		return
	}

	targetHref := ""
	targetName := res.Plan.Target.Kind.DisplayName()
	if res.Plan.Target.Kind == coreagents.TargetMixtapeGlobal {
		targetHref = "/instructions"
	} else if res.Plan.Target.Slug != "" {
		targetHref = "/agents/" + string(res.Plan.Target.Slug)
		if res.Plan.Target.DisplayName != "" {
			targetName = res.Plan.Target.DisplayName
		}
	}

	if isJSON || wantsJSON(r.Header) {
		if s.state.Writer != nil {
			hubapi.NudgeSync(s.state)
		}
		summary := hubapi.MigrationPlanSummaryMap(res.Plan)
		summary["ok"] = true
		summary["undo_sha"] = res.UndoSHA
		summary["commit_sha"] = res.Outcome.SHA
		summary["moved_source"] = res.MovedSrc
		summary["target_href"] = targetHref
		summary["target_name"] = targetName
		writeJSON(w, http.StatusOK, summary)
		return
	}

	next := "/agents/" + string(slug) + "?migrated=" + url.QueryEscape(res.Plan.Target.Kind.ID())
	if res.Plan.Target.Slug != "" {
		next += "&target_slug=" + url.QueryEscape(string(res.Plan.Target.Slug))
	}
	s.finishSave(w, r, next)
}

func (s *Server) handleAgentMigrateUndo(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}

	var (
		csrf   string
		isJSON bool
	)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") || (ct == "" && wantsJSON(r.Header)) {
		isJSON = true
		if _, ok := s.requireOwnerHeader(w, r); !ok {
			return
		}
		csrf = csrfHeader(r.Header)
	} else {
		formVals, _, ok := s.requireOwnerForm(w, r)
		if !ok {
			return
		}
		csrf = formVals.Get("csrf")
		if csrf == "" {
			csrf = csrfHeader(r.Header)
		}
	}

	res, statusCode, uErr := s.state.UndoAgentMigration(
		r.Context(),
		hubapi.OwnerActor(r.Header, csrf),
		slug,
	)
	if uErr != nil {
		var ce *hubapi.ChangeError
		if errors.As(uErr, &ce) {
			hubapi.WriteChangeError(w, r, ce)
			return
		}
		s.writeForbiddenOrJSON(w, r, statusCode, uErr.Error())
		return
	}

	next := "/agents/" + string(slug) + "?undone=1"
	if isJSON || wantsJSON(r.Header) {
		if s.state.Writer != nil {
			hubapi.NudgeSync(s.state)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                true,
			"restored_from_sha": res.RestoredFromSHA,
			"restored_paths":    res.RestoredPaths,
			"redirect":          next,
		})
		return
	}
	s.finishSave(w, r, next)
}

func (s *Server) handleAgentBundleZip(w http.ResponseWriter, r *http.Request) {
	webauth.MarkNoCompress(w)
	if s.state == nil || s.state.Writer == nil {
		writePlain(w, http.StatusNotFound, "This hub is read-only.\n")
		return
	}
	if _, ok := s.state.Writer.Auth.Session(r.Header); !ok {
		if wantsJSON(r.Header) {
			writeJSONError(w, http.StatusForbidden, "Sign in with a passkey first.")
			return
		}
		http.Redirect(w, r, webauth.SignInHref(r.URL.RequestURI()), http.StatusSeeOther) // #nosec G710 -- SignInHref returns validated relative path
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	cats := coreagents.AllMigrationCategories()
	if rawCats := strings.TrimSpace(r.URL.Query().Get("categories")); rawCats != "" {
		parsedCats, cErr := hubapi.ParseMigrationCategoriesSlice(strings.Split(rawCats, ","))
		if cErr != nil {
			writePlain(w, http.StatusBadRequest, cErr.Error()+"\n")
			return
		}
		cats = parsedCats
	}
	zipBytes, statusCode, zErr := s.state.BuildPortableBundleZip(slug, cats)
	if zErr != nil {
		writePlain(w, statusCode, zErr.Error()+"\n")
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-bundle.zip"`, slug))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	ignoreErr(writeAll(w, zipBytes))
}

func (s *Server) handleAgentRemove(w http.ResponseWriter, r *http.Request) {
	formVals, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid workspace slug.")
		return
	}

	unlock := s.state.LockAgentWorkspace(slug)
	defer unlock()

	wsParent := filepath.Join(s.state.Sources.Knowledge, coreagents.WorkspacesDir)
	checkRoot, openErr := safefs.OpenRootNoSymlinkAncestors(wsParent)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Agent workspace not found.")
			return
		}
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Couldn't inspect agent workspaces.")
		return
	}
	linfo, statErr := checkRoot.Lstat(string(slug))
	ignoreErr(checkRoot.Close())
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Agent workspace not found.")
			return
		}
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Couldn't inspect agent workspace.")
		return
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Refused to remove symlinked workspace.")
		return
	}

	wsRelDir := path.Join(coreagents.WorkspacesDir, string(slug))
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{wsRelDir},
		Message: fmt.Sprintf("Remove %s agent workspace", slug),
	}}
	_, changeErr := hubapi.CommitChange(s.state, r.Header, formVals.Get("csrf"), repos, func() error {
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
	})
	if changeErr != nil {
		hubapi.WriteChangeError(w, r, changeErr)
		return
	}

	if s.state.AgentStates != nil {
		_, delErr := s.state.AgentStates.Delete(slug)
		ignoreErr(delErr)
	}
	s.finishSave(w, r, "/agents?removed="+url.QueryEscape(string(slug)))
}

// ---------------------------------------------------------------- Helpers

func isTruthyFormVal(v string) bool {
	trimmed := strings.TrimSpace(v)
	return trimmed == "1" || strings.EqualFold(trimmed, "true") || strings.EqualFold(trimmed, "on")
}

func safeProviderID(raw string) string {
	if p, err := coreagents.ParseProviderKind(raw); err == nil {
		return p.ID()
	}
	return coreagents.ProviderGrokBot.ID()
}

func safeEchoEndpoint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "@") || looksSensitiveInput(trimmed) {
		return ""
	}
	return trimmed
}

func safeEchoSecretKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !coreagents.ValidSecretKeyName(trimmed) || looksSensitiveInput(trimmed) {
		return ""
	}
	return trimmed
}

// deriveAgentSecretKeyName computes a safe, valid Hub keystore key name for a
// write-only sign-in token when the user did not supply a manual key name.
func deriveAgentSecretKeyName(provider, endpoint string, existing []string) string {
	prov := safeProviderID(provider)
	hostPart := "remote"
	if u, err := url.Parse(strings.TrimSpace(endpoint)); err == nil && u.Hostname() != "" {
		var b strings.Builder
		lastDash := true
		for _, r := range strings.ToLower(u.Hostname()) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
				lastDash = false
			} else if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
			if b.Len() >= 28 {
				break
			}
		}
		if cleaned := strings.Trim(b.String(), "-"); cleaned != "" {
			hostPart = cleaned
		}
	}
	base := prov + "-" + hostPart + "-token"
	if len(base) > 56 {
		base = strings.TrimRight(base[:56], "-")
	}
	taken := make(map[string]struct{}, len(existing))
	for _, n := range existing {
		taken[n] = struct{}{}
	}
	if _, exists := taken[base]; !exists && coreagents.ValidSecretKeyName(base) && gateway.ValidKeyName(base) && !secret.LooksLikeSecret(base) {
		return base
	}
	for n := 2; n < 1000; n++ {
		cand := fmt.Sprintf("%s-%d", base, n)
		if _, exists := taken[cand]; !exists && coreagents.ValidSecretKeyName(cand) && gateway.ValidKeyName(cand) && !secret.LooksLikeSecret(cand) {
			return cand
		}
	}
	return prov + "-agent-token"
}

// parseFormBytesWithSecret parses an application/x-www-form-urlencoded body
// directly from bytes, extracting secretField into a wipeable []byte without
// ever creating an immutable Go string holding the secret value.
func parseFormBytesWithSecret(raw []byte, secretField string) (url.Values, []byte, error) {
	vals := make(url.Values)
	var secretOut []byte
	for _, pair := range bytes.Split(raw, []byte("&")) {
		if len(pair) == 0 {
			continue
		}
		kRaw, vRaw, _ := bytes.Cut(pair, []byte("="))
		k, kErr := url.QueryUnescape(string(kRaw))
		if kErr != nil {
			clear(secretOut)
			return nil, nil, kErr
		}
		if k == secretField {
			decoded, err := urlQueryUnescapeBytes(vRaw)
			if err != nil {
				clear(secretOut)
				return nil, nil, err
			}
			clear(secretOut)
			secretOut = decoded
			continue
		}
		v, vErr := url.QueryUnescape(string(vRaw))
		if vErr != nil {
			clear(secretOut)
			return nil, nil, vErr
		}
		vals.Add(k, v)
	}
	return vals, secretOut, nil
}

func urlQueryUnescapeBytes(in []byte) ([]byte, error) {
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		switch in[i] {
		case '+':
			out = append(out, ' ')
		case '%':
			if i+2 >= len(in) {
				clear(out)
				return nil, errors.New("invalid percent-encoding")
			}
			hi, ok1 := fromHexByte(in[i+1])
			lo, ok2 := fromHexByte(in[i+2])
			if !ok1 || !ok2 {
				clear(out)
				return nil, errors.New("invalid percent-encoding")
			}
			out = append(out, (hi<<4)|lo)
			i += 2
		default:
			out = append(out, in[i])
		}
	}
	return out, nil
}

func fromHexByte(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func ensureAgentSubdirsNoSymlink(root *safefs.Root, relDir string) error {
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

// refuseAgentScopeWrite responds with 405 Method Not Allowed when a mutating
// POST targets a read-only agent workspace scope in Phase 1.
func (s *Server) refuseAgentScopeWrite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "GET, HEAD")
	s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Agent workspaces are read-only backups in Phase 1.")
}
