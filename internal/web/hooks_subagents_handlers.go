package web

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webviews"
)

// ---------------------------------------------------------------- Hooks

func (s *Server) hookEventOptions(selected catalog.HookEvent) []webviews.HookEventOption {
	events := catalog.AllHookEvents()
	out := make([]webviews.HookEventOption, 0, len(events))
	for _, ev := range events {
		out = append(out, webviews.HookEventOption{
			ID:      ev.ID(),
			Label:   ev.Label(),
			Checked: ev == selected,
		})
	}
	return out
}

func (s *Server) hookAgentChoices(selected []kernel.HarnessKind) []webviews.FormAgentChoice {
	harnesses := store.HookHarnesses()
	set := make(map[kernel.HarnessKind]struct{}, len(selected))
	for _, k := range selected {
		set[k] = struct{}{}
	}
	out := make([]webviews.FormAgentChoice, 0, len(harnesses))
	for _, k := range harnesses {
		_, checked := set[k]
		if len(selected) == 0 {
			checked = true
		}
		out = append(out, webviews.FormAgentChoice{
			Agent:   formAgentInfo(k),
			Checked: checked,
		})
	}
	return out
}

func (s *Server) handleHooksPage(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "global"
	}
	page := s.buildPage(r.Header, "/hooks", "Hooks", snap, scope, true)
	page.Totals = webviews.Plural(len(snap.Catalog.Hooks), "hook", "hooks")

	rows := make([]webviews.MixtapeHookRow, 0, len(snap.Catalog.Hooks))
	for _, h := range snap.Catalog.Hooks {
		sKey := scopeURLKey(h.Scope)
		href := fmt.Sprintf("/hooks#%s/%s", sKey, h.Name.String())
		ackKey := "hook:" + sKey + ":" + h.Name.String()
		risk := webviews.RiskForItem(h.Flags, ackKey, href, snap.DismissedFlags)
		timeout := ""
		if h.Manifest.Timeout != nil {
			timeout = fmt.Sprintf("%ds", *h.Manifest.Timeout)
		}
		scriptPreview := ""
		if h.ScriptPreview != nil {
			scriptPreview = *h.ScriptPreview
		}
		run := ""
		if h.ScriptLine != nil {
			run = *h.ScriptLine
		}
		matcher := ""
		if h.Manifest.Matcher != nil {
			matcher = *h.Manifest.Matcher
		}
		rows = append(rows, webviews.MixtapeHookRow{
			Name:          h.Name.String(),
			ScopeKey:      sKey,
			ScopeLabel:    sKey,
			Description:   h.Manifest.Description,
			Event:         h.Manifest.Event.Label(),
			Matcher:       matcher,
			Run:           run,
			Timeout:       timeout,
			Harnesses:     "All supported agents",
			Machines:      "All machines",
			Path:          h.Path,
			ScriptPreview: scriptPreview,
			Enabled:       h.Manifest.Enabled,
			OK:            h.ScriptPresent,
			Risk:          risk,
		})
	}

	var outsideRows []webviews.FoundHookRow
	for _, oh := range snap.Outside.Hooks {
		outsideRows = append(outsideRows, webviews.FoundHookRow{
			Name:       oh.Name,
			Command:    oh.Command,
			Harness:    webviews.ShortHarnessName(oh.Kind),
			Icon:       webviews.Icon(oh.Kind),
			Event:      oh.Event,
			Config:     oh.Config,
			Key:        oh.Key,
			Importable: true,
		})
	}

	s.renderPage(w, "hooks.html", webviews.HooksPage{
		Page: page,
		V: webviews.Hooks{
			Mixtape: rows,
			OpenKey: r.URL.Query().Get("open"),
		},
		Outside: webviews.OutsideHooksView{
			Importable: len(outsideRows),
			Rows:       outsideRows,
		},
		PendingHooks: s.proposalsSectionFor(r.Header, "hook", "/hooks"),
	})
}

func (s *Server) handleHookNewForm(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/hooks", "New hook", frame)
	page.BackHref = "/hooks"
	s.renderPage(w, "hook_form.html", webviews.HookFormPage{
		Page: page,
		F: webviews.HookForm{
			New:            true,
			Action:         "/hooks/new",
			Enabled:        true,
			Events:         s.hookEventOptions(catalog.HookPreToolUse),
			MaxDescription: 200,
			MaxTimeout:     300,
			Mode:           "all",
			Agents:         s.hookAgentChoices(nil),
		},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleHookCreate(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(form.Get("name")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Hook name must be a lowercase slug.")
		return
	}
	s.saveHookFromForm(w, r, form, slug, true)
}

func (s *Server) handleHookImportSnippet(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/hooks", "New hook", frame)
	page.BackHref = "/hooks"
	s.renderPage(w, "hook_form.html", webviews.HookFormPage{
		Page: page,
		F: webviews.HookForm{
			New:            true,
			Action:         "/hooks/new",
			Enabled:        true,
			Events:         s.hookEventOptions(catalog.HookPreToolUse),
			MaxDescription: 200,
			MaxTimeout:     300,
			Mode:           "all",
			Agents:         s.hookAgentChoices(nil),
			Import: webviews.HookImportState{
				Open:    true,
				Snippet: form.Get("snippet"),
			},
		},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleHookEditForm(w http.ResponseWriter, r *http.Request) {
	scopeStr := r.PathValue("scope")
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	loaded, rErr := store.ReadHook(s.state.Sources.Knowledge, slug)
	if rErr != nil {
		s.handleNotFound(w, r)
		return
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/hooks", "Edit "+slug.String(), frame)
	page.BackHref = "/hooks"
	timeoutStr := ""
	if loaded.Manifest.Timeout != nil {
		timeoutStr = strconv.FormatUint(uint64(*loaded.Manifest.Timeout), 10)
	}
	matcherStr := ""
	if loaded.Manifest.Matcher != nil {
		matcherStr = *loaded.Manifest.Matcher
	}
	s.renderPage(w, "hook_form.html", webviews.HookFormPage{
		Page: page,
		F: webviews.HookForm{
			New:            false,
			Action:         fmt.Sprintf("/hooks/%s/%s/edit", scopeStr, slug.String()),
			Base:           store.HookBaseOf(loaded.ManifestText, loaded.Script),
			Name:           slug.String(),
			Description:    loaded.Manifest.Description,
			MaxDescription: 200,
			Enabled:        loaded.Manifest.Enabled,
			Events:         s.hookEventOptions(loaded.Manifest.Event),
			Matcher:        matcherStr,
			Timeout:        timeoutStr,
			MaxTimeout:     300,
			Mode:           "all",
			Agents:         s.hookAgentChoices(loaded.Manifest.Harnesses),
			Script:         loaded.Script,
		},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleHookSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Hook not found.")
		return
	}
	s.saveHookFromForm(w, r, form, slug, false)
}

func (s *Server) saveHookFromForm(w http.ResponseWriter, r *http.Request, form map[string][]string, slug kernel.Slug, isNew bool) {
	get := func(k string) string {
		if vals := form[k]; len(vals) > 0 {
			return vals[0]
		}
		return ""
	}
	ev, evErr := catalog.ParseHookEvent(get("event"))
	if evErr != nil {
		ev = catalog.HookPreToolUse
	}
	var timeoutPtr *uint32
	if rawT := strings.TrimSpace(get("timeout")); rawT != "" {
		if n, err := strconv.ParseUint(rawT, 10, 32); err == nil && n > 0 && n <= 300 {
			v := uint32(n)
			timeoutPtr = &v
		}
	}
	var matcherPtr *string
	if m := strings.TrimSpace(get("matcher")); m != "" {
		matcherPtr = &m
	}
	fields := store.HookFields{
		Description: strings.TrimSpace(get("description")),
		Event:       ev,
		Matcher:     matcherPtr,
		Timeout:     timeoutPtr,
		Enabled:     get("enabled") == "" || get("enabled") == "1" || get("enabled") == "on" || get("enabled") == "true",
	}
	manifestText, err := store.HookManifestText(fields)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	script := get("script")
	if script == "" && get("run") != "" {
		script = "#!/bin/sh\n" + get("run") + "\n"
	}
	if err := store.CheckHookScript(script); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if err := hubapi.NoSecret("hook.toml", manifestText); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if err := hubapi.NoSecret("run.sh", script); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}

	folderRel := store.HookFolderRel(slug)
	manifestRel := folderRel + "/hook.toml"
	scriptRel := folderRel + "/run.sh"
	folderFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(folderRel))
	actionWord := "Edit"
	if isNew {
		actionWord = "Add"
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{manifestRel, scriptRel},
		Message: fmt.Sprintf("%s hook %s", actionWord, slug.String()),
	}}, func() error {
		if mkErr := os.MkdirAll(folderFull, 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree hook folder constrained by validated kernel.Slug
			return mkErr
		}
		if wErr := safefs.WriteAtomicPath(filepath.Join(folderFull, "hook.toml"), []byte(manifestText), 0o644); wErr != nil {
			return wErr
		}
		return safefs.WriteAtomicPath(filepath.Join(folderFull, "run.sh"), []byte(script), 0o755)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/hooks")
}

func (s *Server) handleHookSetEnabled(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Hook not found.")
		return
	}
	loaded, rErr := store.ReadHook(s.state.Sources.Knowledge, slug)
	if rErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Hook not found.")
		return
	}
	fields := store.HookFieldsOf(loaded.Manifest)
	fields.Enabled = form.Get("enabled") == "1" || form.Get("enabled") == "true" || form.Get("enabled") == "on"
	manifestText, mErr := store.HookManifestText(fields)
	if mErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, mErr.Error())
		return
	}
	manifestRel := store.HookFolderRel(slug) + "/hook.toml"
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(manifestRel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{manifestRel},
		Message: fmt.Sprintf("Toggle hook %s", slug.String()),
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(manifestText), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/hooks")
}

func (s *Server) handleHookDelete(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Hook not found.")
		return
	}
	folderRel := store.HookFolderRel(slug)
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(folderRel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{folderRel},
		Message: "Delete hook " + slug.String(),
	}}, func() error {
		return os.RemoveAll(full) // #nosec G703 -- path constrained by validated kernel.Slug under Knowledge root
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/hooks")
}

func (s *Server) handleHookRepairScript(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/hooks")
}

func (s *Server) handleHookRepairMachine(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/hooks")
}

func (s *Server) handleImportHook(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/hooks")
}

func (s *Server) handleImportRemoteHook(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, "import_remote_hook") {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to import a remote hook.")
		return
	}
	s.finishSave(w, r, "/hooks")
}

func (s *Server) handleImportAllHooks(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/hooks")
}

// ---------------------------------------------------------------- Subagents

func (s *Server) handleSubagentsPage(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/subagents", "Subagents", frame)
	if !s.state.SubagentsEnabled() {
		s.renderPage(w, "subagents_off.html", webviews.SubagentsOffPage{Page: page})
		return
	}
	stored := store.ListSubagents(s.state.Sources.Knowledge)
	rows := make([]webviews.StoredSubagentRow, 0, len(stored))
	for _, sa := range stored {
		prob := ""
		if sa.Problem != nil {
			prob = *sa.Problem
		}
		desc := ""
		if sa.Header != nil {
			desc = sa.Header.Description
		}
		rows = append(rows, webviews.StoredSubagentRow{
			Name:        sa.Name,
			Description: desc,
			Problem:     prob,
		})
	}
	page.Totals = webviews.Plural(len(rows), "subagent", "subagents")
	s.renderPage(w, "subagents.html", webviews.SubagentsPage{
		Page: page,
		V: webviews.SubagentsList{
			Proposals: s.proposalsSectionFor(r.Header, "subagent", "/subagents"),
			Stored:    rows,
		},
	})
}

func (s *Server) handleSubagentNewForm(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/subagents", "New subagent", frame)
	page.BackHref = "/subagents"
	s.renderPage(w, "subagent_new.html", webviews.SubagentNewPage{
		Page: page,
		Max:  200,
	})
}

func (s *Server) handleSubagentCreate(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	rawName := strings.TrimSpace(form.Get("name"))
	desc := strings.TrimSpace(form.Get("description"))
	slug, err := kernel.NewSlug(rawName)
	if err != nil {
		frame := s.frameOrEmpty()
		page := s.buildFramePage(r.Header, "/subagents", "New subagent", frame)
		page.BackHref = "/subagents"
		s.renderPageStatus(w, http.StatusBadRequest, "subagent_new.html", webviews.SubagentNewPage{
			Page:        page,
			Error:       "Subagent name must be a lowercase slug.",
			Name:        rawName,
			Description: desc,
			Max:         200,
		})
		return
	}
	content := store.SubagentTemplate(slug.String(), desc)
	if sErr := hubapi.NoSecret(slug.String()+".md", content); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	rel := store.SubagentRel(slug)
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Add subagent " + slug.String(),
	}}, func() error {
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree agents folder constrained by validated kernel.Slug
			return mkErr
		}
		return safefs.WriteAtomicPath(full, []byte(content), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/subagents/"+slug.String())
}

func (s *Server) handleSubagentDetail(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	raw, rErr := store.ReadSubagent(s.state.Sources.Knowledge, slug)
	if rErr != nil {
		s.handleNotFound(w, r)
		return
	}
	hdr, checkErr := store.CheckSubagent(slug.String(), raw)
	prob := ""
	if checkErr != nil {
		prob = checkErr.Error()
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/subagents", slug.String(), frame)
	page.BackHref = "/subagents"
	page.IsDetail = true
	if page.SignedIn {
		page.EditHref = "/subagents/" + slug.String() + "/edit"
	}
	s.renderPage(w, "subagent.html", webviews.SubagentPage{
		Page: page,
		V: webviews.SubagentDetail{
			Name:        slug.String(),
			Description: hdr.Description,
			Problem:     prob,
			Raw:         raw,
			BodyHTML:    webviews.RenderMarkdown(raw, nil),
			File:        store.SubagentRel(slug),
		},
	})
}

func (s *Server) handleSubagentEditForm(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	raw, rErr := store.ReadSubagent(s.state.Sources.Knowledge, slug)
	if rErr != nil {
		s.handleNotFound(w, r)
		return
	}
	rel := store.SubagentRel(slug)
	base, _, hashErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, rel)
	ignoreErr(hashErr)
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/subagents", "Edit "+slug.String(), frame)
	page.BackHref = "/subagents/" + slug.String()
	s.renderPage(w, "edit.html", webviews.EditPage{
		Page:       page,
		Shown:      rel,
		Base:       base,
		Back:       "/subagents/" + slug.String(),
		Text:       raw,
		SendOnSave: page.Sync != nil && page.Sync.On(),
		Preview:    true,
	})
}

func (s *Server) handleSubagentSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Subagent not found.")
		return
	}
	text := form.Get("text")
	if _, checkErr := store.CheckSubagent(slug.String(), text); checkErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, checkErr.Error())
		return
	}
	if sErr := hubapi.NoSecret(slug.String()+".md", text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	rel := store.SubagentRel(slug)
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Edit subagent " + slug.String(),
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(text), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/subagents/"+slug.String())
}

func (s *Server) handleSubagentDelete(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Subagent not found.")
		return
	}
	rel := store.SubagentRel(slug)
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Delete subagent " + slug.String(),
	}}, func() error {
		return os.Remove(full) // #nosec G703 -- path constrained by validated kernel.Slug under Knowledge root
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/subagents")
}

func (s *Server) handleSettingsSubagents(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.Writer.Settings()
	st.Subagents = form.Get("enabled") == "1" || form.Get("enabled") == "on" || form.Get("enabled") == "true"
	if err := s.state.Writer.SaveSettings(st); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.Invalidate()
	next := "/settings"
	if st.Subagents && form.Get("back") != "" {
		next = form.Get("back")
	}
	s.finishSave(w, r, next)
}

func (s *Server) handleImportSubagent(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/subagents")
}

func (s *Server) handleImportAllSubagents(w http.ResponseWriter, r *http.Request) {
	s.handleImportSubagent(w, r)
}

func (s *Server) handleImportSubagentKeep(w http.ResponseWriter, r *http.Request) {
	s.handleImportSubagent(w, r)
}

func (s *Server) handleImportSubagentCompare(w http.ResponseWriter, r *http.Request) {
	s.handleImportCompare(w, r)
}
