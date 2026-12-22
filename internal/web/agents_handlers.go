package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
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

func (s *Server) buildAgentsListView(snap *hubapi.Snapshot, openConnect bool, form webviews.AgentConnectForm) webviews.AgentsListView {
	states := s.agentStateMap()
	rows := make([]webviews.AgentRow, 0, len(snap.Catalog.Workspaces))
	syncedCount := 0
	attentionCount := 0

	for i := range snap.Catalog.Workspaces {
		ws := &snap.Catalog.Workspaces[i]
		files := webviews.WorkspaceAllFiles(ws)
		var stPtr *coreagents.SyncState
		if st, ok := states[ws.Config.Slug]; ok {
			cp := st
			stPtr = &cp
		}
		badge, lastTxt, errTxt := webviews.AgentSyncBadgeOf(stPtr, len(files), formatRelTime)
		switch badge.State {
		case "synced":
			syncedCount++
		case "error", "conflict":
			attentionCount++
		}
		rows = append(rows, webviews.AgentRow{
			Slug:         string(ws.Config.Slug),
			DisplayName:  ws.Config.EffectiveDisplayName(),
			Provider:     ws.Config.Provider.DisplayName(),
			ProviderID:   ws.Config.Provider.ID(),
			ModeLabel:    "Backup (read-only)",
			Route:        webviews.AgentRouteSummary(ws.Config),
			Sync:         badge,
			LastSyncText: lastTxt,
			FileCount:    len(files),
			MemoryCount:  len(ws.Memory),
			ChannelCount: len(ws.Channels),
			RoutineCount: len(ws.Routines),
			FlagCount:    len(ws.Flags),
			ErrorText:    errTxt,
			Href:         "/agents/" + string(ws.Config.Slug),
			Icon:         webviews.IconPersistentAgent,
		})
	}

	if form.Provider == "" {
		form.Provider = coreagents.ProviderOpenBot.ID()
	}
	form.Providers = webviews.AgentProvidersList(form.Provider)
	form.Machines = s.state.KnownMachines()
	form.KeystoreKeys = s.availableKeystoreNames()
	prov, pErr := coreagents.ParseProviderKind(form.Provider)
	if pErr != nil {
		prov = coreagents.ProviderOpenBot
	}
	form.CLISnippet = webviews.AgentCLISyncSnippet(form.Slug, prov)

	return webviews.AgentsListView{
		Rows:           rows,
		TotalCount:     len(rows),
		SyncedCount:    syncedCount,
		AttentionCount: attentionCount,
		OpenConnect:    openConnect,
		Connect:        form,
		ConnectHref:    "/agents?connect=1#connect-agent",
		CancelHref:     "/agents",
		CLISnippet:     webviews.AgentCLISyncSnippet("openbot-ops", coreagents.ProviderOpenBot),
		Icon:           webviews.IconPersistentAgent,
		SubagentIcon:   webviews.SectionIcon("Subagents"),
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
	page := s.buildPageForRequest(r, "/agents", "Agents", snap, "global", false)
	if removed := strings.TrimSpace(r.URL.Query().Get("removed")); removed != "" {
		if slug, okErr := kernel.NewSlug(removed); okErr == nil {
			page.Flash = fmt.Sprintf("Disconnected %s and removed its backed-up workspace.", slug)
		} else {
			page.Flash = "Disconnected agent workspace."
		}
	} else if r.URL.Query().Get("sent") == "1" {
		page.Flash = "Saved"
	}

	openConnect := r.URL.Query().Get("connect") == "1"
	form := webviews.AgentConnectForm{
		Provider: strings.TrimSpace(r.URL.Query().Get("provider")),
	}
	v := s.buildAgentsListView(snap, openConnect, form)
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
	allowTailnet := formVals.Get("allow_tailnet") == "1" || strings.EqualFold(formVals.Get("allow_tailnet"), "true") || strings.EqualFold(formVals.Get("allow_tailnet"), "on")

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

	looksSensitive := func(v string) bool {
		if v == "" {
			return false
		}
		if secret.LooksLikeSecret(v) {
			return true
		}
		_, hasSecret := secret.FirstLine(v)
		return hasSecret
	}

	renderValidationErr := func(msg string) {
		if wantsJSON(r.Header) {
			writeJSONError(w, http.StatusBadRequest, msg)
			return
		}
		if connectForm.SecretKey != "" && (!coreagents.ValidSecretKeyName(connectForm.SecretKey) || looksSensitive(connectForm.SecretKey)) {
			connectForm.SecretKey = ""
		}
		if connectForm.Endpoint != "" && (strings.Contains(connectForm.Endpoint, "@") || looksSensitive(connectForm.Endpoint)) {
			connectForm.Endpoint = ""
		}
		if looksSensitive(connectForm.Slug) {
			connectForm.Slug = ""
		}
		if looksSensitive(connectForm.Provider) {
			connectForm.Provider = coreagents.ProviderOpenBot.ID()
		}
		if looksSensitive(connectForm.DisplayName) {
			connectForm.DisplayName = ""
		}
		if looksSensitive(connectForm.Machine) {
			connectForm.Machine = ""
		}
		if looksSensitive(connectForm.ExternalID) {
			connectForm.ExternalID = ""
		}
		if looksSensitive(connectForm.Model) {
			connectForm.Model = ""
		}
		if looksSensitive(connectForm.ProviderName) {
			connectForm.ProviderName = ""
		}
		snap, sErr := s.state.Snapshot()
		if sErr != nil {
			writePlain(w, http.StatusBadRequest, msg+"\n")
			return
		}
		page := s.buildPage(r.Header, "/agents", "Agents", snap, "global", false)
		connectForm.Error = msg
		v := s.buildAgentsListView(snap, true, connectForm)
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
		renderValidationErr("Choose a supported agent provider (OpenBot, GrokBot, or Muse).")
		return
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

func (s *Server) handleAgentDetail(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	fileParam := strings.TrimSpace(r.URL.Query().Get("file"))
	if fileParam != "" {
		if pathErr := coreagents.ValidateIndexedMarkdownPath(fileParam); pathErr != nil {
			writePlain(w, http.StatusBadRequest, "Invalid workspace file path.\n")
			return
		}
	}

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

	stPtr := s.loadAgentState(slug)
	badge, lastTxt, errTxt := webviews.AgentSyncBadgeOf(stPtr, len(allFiles), formatRelTime)
	conflictCount := 0
	if stPtr != nil {
		conflictCount = len(stPtr.Conflicts)
	}

	page := s.buildPage(r.Header, "/agents", ws.Config.EffectiveDisplayName(), snap, "global", false)
	page.IsDetail = true
	page.BackHref = "/agents"
	page.Totals = webviews.Plural(len(allFiles), "file", "files")
	if r.URL.Query().Get("connected") == "1" {
		page.Flash = fmt.Sprintf("Connected %s in backup (read-only) mode.", ws.Config.EffectiveDisplayName())
	} else if r.URL.Query().Get("sent") == "1" {
		page.Flash = "Saved"
	}

	s.renderPage(w, "agent_detail.html", webviews.AgentDetailPage{
		Page: page,
		V: webviews.AgentDetailView{
			Slug:             string(slug),
			DisplayName:      ws.Config.EffectiveDisplayName(),
			Provider:         ws.Config.Provider.DisplayName(),
			ProviderID:       ws.Config.Provider.ID(),
			ModeLabel:        "Synced backup (read-only)",
			Machine:          ws.Config.Machine,
			Endpoint:         ws.Config.Endpoint,
			SecretKey:        ws.Config.SecretKey,
			ExternalID:       ws.Config.ExternalID,
			Model:            ws.Config.Model,
			ProviderName:     ws.Config.ProviderName,
			AllowTailnet:     ws.Config.AllowTailnet,
			PollIntervalSecs: ws.Config.EffectivePollIntervalSecs(),
			Sync:             badge,
			LastSyncText:     lastTxt,
			ErrorText:        errTxt,
			ConflictCount:    conflictCount,
			Files:            fileRows,
			Selected:         preview,
			FileCount:        len(allFiles),
			MemoryCount:      len(ws.Memory),
			ChannelCount:     len(ws.Channels),
			RoutineCount:     len(ws.Routines),
			FlagCount:        len(ws.Flags),
			CLISyncSnippet:   webviews.AgentCLISyncSnippet(string(slug), ws.Config.Provider),
			RemoveAction:     "/agents/" + string(slug) + "/remove",
			InstructionsHref: "/instructions?scope=" + url.QueryEscape("agent:"+string(slug)),
			MemoryHref:       "/memory?scope=" + url.QueryEscape("agent:"+string(slug)),
			Icon:             webviews.IconPersistentAgent,
		},
	})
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
