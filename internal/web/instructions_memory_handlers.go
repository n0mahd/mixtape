package web

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

// ---------------------------------------------------------------- Instructions

func (s *Server) resolveInstructionPath(scopeStr, file string) (string, string, catalog.RepoKind, bool) {
	if strings.Contains(file, "/") || strings.Contains(file, "\\") || strings.Contains(file, "..") || file == "" {
		return "", "", nil, false
	}
	if scopeStr == "global" {
		return s.state.Sources.Knowledge, file, catalog.RepoKnowledge{}, true
	}
	slug, err := kernel.NewSlug(strings.TrimPrefix(scopeStr, "project:"))
	if err != nil {
		return "", "", nil, false
	}
	for _, p := range s.state.Sources.Projects {
		if p.Name == slug {
			return p.Root, file, catalog.RepoProject{Slug: slug}, true
		}
	}
	return "", "", nil, false
}

func scopeURLKey(sc kernel.Scope) string {
	if sc.IsGlobal() {
		return "global"
	}
	return sc.Project.String()
}

func (s *Server) handleInstructionsPage(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "global"
	}
	page := s.buildPage(r.Header, "/instructions", "Instructions", snap, scope, true)
	page.Totals = webviews.Plural(len(snap.Catalog.Instructions), "file", "files")

	var globalRows []webviews.InstructionRow
	projMap := make(map[string][]webviews.InstructionRow)
	for _, inst := range snap.Catalog.Instructions {
		sKey := scopeURLKey(inst.Scope)
		href := fmt.Sprintf("/instructions/%s/%s", sKey, inst.FileName)
		ackKey := "instruction:" + sKey + ":" + inst.FileName
		risk := webviews.RiskForItem(inst.Flags, ackKey, href, snap.DismissedFlags)
		sizeBytes := len(inst.Body.Raw())
		row := webviews.InstructionRow{
			DOM:        "inst-" + sKey + "-" + inst.FileName,
			Name:       inst.FileName,
			ScopeLabel: sKey,
			Href:       href,
			Editable:   true,
			Flag:       risk.Summary,
			Risk:       risk,
			SizeLabel:  humanBytes(uint64(sizeBytes)), // #nosec G115 -- non-negative slice length
			SizeWarn:   sizeBytes > 32*1024,
		}
		if inst.Scope.IsGlobal() {
			globalRows = append(globalRows, row)
		} else {
			projMap[inst.Scope.Project.String()] = append(projMap[inst.Scope.Project.String()], row)
		}
	}
	sections := []webviews.InstructionSection{{
		Num:   "01",
		Title: "Global",
		Empty: "No global instruction files yet.",
		Rows:  globalRows,
	}}
	idx := 2
	for pname, rows := range projMap {
		sections = append(sections, webviews.InstructionSection{
			Num:   fmt.Sprintf("%02d", idx),
			Title: pname,
			Rows:  rows,
		})
		idx++
	}

	var ownRows []webviews.OwnRow
	for _, oi := range snap.Outside.Instructions {
		ownRows = append(ownRows, webviews.OwnRow{
			Agent: webviews.ShortHarnessName(oi.Kind),
			Shown: oi.Path,
			Icon:  webviews.Icon(oi.Kind),
		})
	}

	s.renderPage(w, "instructions.html", webviews.InstructionsPage{
		Page: page,
		V: webviews.InstructionsList{
			Proposals:  s.proposalsSectionFor(r.Header, "instruction", "/instructions"),
			Sections:   sections,
			OwnNum:     fmt.Sprintf("%02d", idx),
			Own:        ownRows,
			Importable: len(ownRows),
		},
	})
}

func (s *Server) handleInstructionDetail(w http.ResponseWriter, r *http.Request) {
	scopeStr := r.PathValue("scope")
	file := r.PathValue("file")
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	var found *catalog.InstructionFile
	for i := range snap.Catalog.Instructions {
		if scopeURLKey(snap.Catalog.Instructions[i].Scope) == scopeStr && snap.Catalog.Instructions[i].FileName == file {
			found = &snap.Catalog.Instructions[i]
			break
		}
	}
	if found == nil {
		s.handleNotFound(w, r)
		return
	}
	href := fmt.Sprintf("/instructions/%s/%s", scopeStr, file)
	page := s.buildPage(r.Header, "/instructions", file, snap, "global", false)
	page.BackHref = "/instructions"
	page.IsDetail = true
	if page.SignedIn {
		page.EditHref = href + "/edit"
	}
	raw := string(found.Body.Raw())
	ackKey := "instruction:" + scopeStr + ":" + file
	risk := webviews.RiskForItem(found.Flags, ackKey, href, snap.DismissedFlags)
	s.renderPage(w, "instruction.html", webviews.InstructionPage{
		Page: page,
		V: webviews.InstructionDetail{
			DOM:         "inst-" + scopeStr + "-" + file,
			Path:        found.Path,
			BodyHTML:    webviews.RenderMarkdown(raw, nil),
			RawMarkdown: raw,
			Risk:        risk,
			SizeSummary: humanBytes(uint64(len(raw))), // #nosec G115 -- non-negative string length
			SizeWarn:    len(raw) > 32*1024,
		},
	})
}

func (s *Server) handleEditInstructionPage(w http.ResponseWriter, r *http.Request) {
	scopeStr := r.PathValue("scope")
	file := r.PathValue("file")
	root, rel, _, ok := s.resolveInstructionPath(scopeStr, file)
	if !ok {
		s.handleNotFound(w, r)
		return
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	raw, err := safefs.ReadBoundedRegular(full, 1024*1024)
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	base, _, hashErr := hubapi.FileSHA256Hash(root, rel)
	ignoreErr(hashErr)
	frame := s.frameOrEmpty()
	href := fmt.Sprintf("/instructions/%s/%s", scopeStr, file)
	page := s.buildFramePage(r.Header, "/instructions", "Edit "+file, frame)
	page.BackHref = href
	s.renderPage(w, "edit.html", webviews.EditPage{
		Page:       page,
		Shown:      rel,
		Base:       base,
		Back:       href,
		Text:       string(raw),
		SendOnSave: page.Sync != nil && page.Sync.On(),
		Preview:    true,
	})
}

func (s *Server) handleSaveInstructionPage(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	scopeStr := r.PathValue("scope")
	file := r.PathValue("file")
	root, rel, repoKind, valid := s.resolveInstructionPath(scopeStr, file)
	if !valid {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Instruction file not found.")
		return
	}
	text := form.Get("text")
	if sErr := hubapi.NoSecret(file, text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{rel},
		Message: "Edit " + rel,
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(text), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/instructions/%s/%s", scopeStr, file))
}

func (s *Server) handleInstructionAgents(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/instructions"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleInstructionConfirm(w http.ResponseWriter, r *http.Request) {
	scopeStr := r.PathValue("scope")
	file := r.PathValue("file")
	action := r.PathValue("action")
	frame := s.frameOrEmpty()
	href := fmt.Sprintf("/instructions/%s/%s", scopeStr, file)
	page := s.buildFramePage(r.Header, "/instructions", "Confirm instruction change", frame)
	page.BackHref = href
	s.renderPage(w, "instruction_confirm.html", webviews.InstructionConfirmPage{
		Page: page,
		C: webviews.InstructionConfirm{
			Action: fmt.Sprintf("/instructions/%s/%s/%s", scopeStr, file, action),
			Back:   href,
			Button: "Confirm",
		},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleInstructionAction(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/instructions"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleClaudeAgentsMD(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	mode := form.Get("mode")
	if _, err := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), "Update Claude Code AGENTS.md option", func(pl *catalog.Placements) error {
		switch mode {
		case "always", "alongside", "on":
			v := catalog.ClaudeAgentsMdAlongside
			pl.Instructions.ClaudeReadsAgentsMd = &v
		case "off", "never":
			v := catalog.ClaudeAgentsMdNever
			pl.Instructions.ClaudeReadsAgentsMd = &v
		default:
			v := catalog.ClaudeAgentsMdWhenNoClaudeMd
			pl.Instructions.ClaudeReadsAgentsMd = &v
		}
		return nil
	}); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/instructions"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleImportAllInstructions(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/instructions")
}

// ---------------------------------------------------------------- Memory & Dreaming

func (s *Server) buildDreamView() webviews.DreamView {
	cfg := hubapi.ReadDreamConfig(s.state.Sources.Knowledge)
	scopeRow := func(id, label, desc, field string, cur dream.ScopeMode) webviews.DreamScopeRow {
		return webviews.DreamScopeRow{
			ID:    id,
			Label: label,
			Desc:  desc,
			Field: field,
			Options: []webviews.Choice{
				{Value: "off", Label: "Off", Checked: cur == dream.ScopeOff},
				{Value: "suggest", Label: "Suggest", Checked: cur == dream.ScopeSuggest},
				{Value: "on", Label: "On", Checked: cur == dream.ScopeOn},
			},
		}
	}
	scopes := []webviews.DreamScopeRow{
		scopeRow("memory", "Memory", "Consolidate notes, merge duplicates, and prune stale memory.", "scope_memory", cfg.Scopes.Memory),
		scopeRow("instructions", "Instructions", "Prune obsolete rules and lighten instruction files.", "scope_instructions", cfg.Scopes.Instructions),
		scopeRow("skills", "Skills", "Refine and consolidate skills after repeated corrections.", "scope_skills", cfg.Scopes.Skills),
	}
	cadences := []webviews.Choice{
		{Value: "sessions", Label: "After N sessions", Checked: cfg.Cadence == dream.CadenceSessions},
		{Value: "daily", Label: "Daily", Checked: cfg.Cadence == dream.CadenceDaily},
		{Value: "weekly", Label: "Weekly", Checked: cfg.Cadence == dream.CadenceWeekly},
	}
	isAgent := func(a dream.Agent) bool {
		return cfg.Agent != nil && *cfg.Agent == a
	}
	agents := []webviews.DreamAgentChoice{
		{Value: "claude-code", Name: "Claude Code", Label: "Claude Code", Checked: isAgent(dream.AgentClaudeCode)},
		{Value: "codex", Name: "Codex", Label: "Codex", Checked: isAgent(dream.AgentCodex)},
		{Value: "opencode", Name: "OpenCode", Label: "OpenCode", Checked: isAgent(dream.AgentOpenCode)},
		{Value: "antigravity", Name: "Antigravity", Label: "Antigravity", Checked: isAgent(dream.AgentAntigravity)},
	}
	var machines []webviews.DreamMachineChoice
	for _, m := range s.state.KnownMachines() {
		checked := cfg.Machine != nil && strings.EqualFold(*cfg.Machine, m)
		machines = append(machines, webviews.DreamMachineChoice{
			Value:   m,
			Label:   m,
			Checked: checked,
		})
	}
	var recentRuns []webviews.DreamRunView
	var lastRun *webviews.DreamRunView
	if s.state.Writer != nil && s.state.Writer.DreamRuns != nil {
		for _, run := range s.state.Writer.DreamRuns.List() {
			rv := webviews.DreamRunView{
				Date:    formatDay(run.At),
				Mode:    string(run.Mode),
				Machine: run.Machine,
				Summary: run.Summary,
				OK:      run.OK,
			}
			recentRuns = append(recentRuns, rv)
		}
		if len(recentRuns) > 0 {
			cp := recentRuns[0]
			lastRun = &cp
		}
	}
	summaryParts := []string{
		fmt.Sprintf("Memory: %s", cfg.Scopes.Memory),
		fmt.Sprintf("Instructions: %s", cfg.Scopes.Instructions),
		fmt.Sprintf("Skills: %s", cfg.Scopes.Skills),
	}
	return webviews.DreamView{
		Enabled:          cfg.Enabled,
		ScopesSummary:    strings.Join(summaryParts, " · "),
		AnyScopeActive:   cfg.Scopes.Memory != dream.ScopeOff || cfg.Scopes.Instructions != dream.ScopeOff || cfg.Scopes.Skills != dream.ScopeOff,
		Scopes:           scopes,
		Cadences:         cadences,
		UsesSessions:     cfg.Cadence == dream.CadenceSessions,
		SessionThreshold: int(cfg.SessionThreshold),
		Machines:         machines,
		Agents:           agents,
		DeepIntervalDays: int(cfg.DeepIntervalDays),
		LastRun:          lastRun,
		RecentRuns:       recentRuns,
	}
}

func (s *Server) handleMemoryPage(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "global"
	}
	selectMode := r.URL.Query().Get("select") == "1"
	page := s.buildPage(r.Header, "/memory", "Memory", snap, scope, true)
	page.Totals = webviews.Plural(len(snap.Catalog.Memory), "note", "notes")

	rows := make([]webviews.MemoryRow, 0, len(snap.Catalog.Memory))
	for _, n := range snap.Catalog.Memory {
		if q != "" && !strings.Contains(strings.ToLower(n.Name+" "+n.Description), strings.ToLower(q)) {
			continue
		}
		href := "/memory/" + n.Name
		ackKey := "memory:" + n.Name
		risk := webviews.RiskForItem(n.Flags, ackKey, href, snap.DismissedFlags)
		var srcMark *webviews.AgentMark
		if n.KeptBy != nil {
			srcMark = &webviews.AgentMark{
				Icon:  webviews.AgentMarkSVG(*n.KeptBy),
				Label: webviews.ShortHarnessName(*n.KeptBy),
			}
		}
		rows = append(rows, webviews.MemoryRow{
			Name:        n.Name,
			File:        n.File,
			Href:        href,
			Description: n.Description,
			Source:      srcMark,
			Risk:        risk,
			Host:        n.Host,
			Kind:        n.Kind.Label(),
		})
	}

	s.renderPage(w, "memory.html", webviews.MemoryPage{
		Page: page,
		V: webviews.MemoryList{
			Q:          q,
			Select:     selectMode,
			SelectHref: "/memory?select=1",
			Back:       "/memory",
			Total:      len(snap.Catalog.Memory),
			Rows:       rows,
			IsFiltered: q != "",
		},
		Dream: s.buildDreamView(),
		From:  s.proposalsSectionFor(r.Header, "memory", "/memory"),
		Outside: webviews.OutsideMemoryView{
			Importable: len(snap.Outside.ProjectNotes) + len(snap.Outside.StrayNotes),
		},
	})
}

func (s *Server) handleMemoryDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	var note *catalog.MemoryPage
	memSet := make(map[string]struct{}, len(snap.Catalog.Memory))
	for i := range snap.Catalog.Memory {
		memSet[snap.Catalog.Memory[i].Name] = struct{}{}
		if snap.Catalog.Memory[i].Name == name {
			note = &snap.Catalog.Memory[i]
		}
	}
	if note == nil {
		s.handleNotFound(w, r)
		return
	}
	href := "/memory/" + name
	page := s.buildPage(r.Header, "/memory", name, snap, "global", false)
	page.BackHref = "/memory"
	page.IsDetail = true
	if page.SignedIn {
		page.EditHref = href + "/edit"
	}
	raw := string(note.Body.Raw())
	ackKey := "memory:" + name
	risk := webviews.RiskForItem(note.Flags, ackKey, href, snap.DismissedFlags)
	links := make([]webviews.LinkRow, 0, len(note.Links))
	for _, l := range note.Links {
		_, exists := memSet[l]
		links = append(links, webviews.LinkRow{Name: l, Exists: exists})
	}
	s.renderPage(w, "memory_page.html", webviews.MemoryDetailPage{
		Page: page,
		V: webviews.MemoryDetail{
			Name:        note.Name,
			File:        note.File,
			CopySlug:    note.Name,
			Description: note.Description,
			BodyHTML:    webviews.RenderMarkdown(raw, memSet),
			RawMarkdown: raw,
			Risk:        risk,
			Kind:        note.Kind.Label(),
			Host:        note.Host,
			Path:        note.Path,
			CanDelete:   true,
			Links:       links,
		},
	})
}

func (s *Server) handleEditMemoryPage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		s.handleNotFound(w, r)
		return
	}
	rel := "memory/" + name + ".md"
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	raw, err := safefs.ReadBoundedRegular(full, 1024*1024)
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	base, _, hashErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, rel)
	ignoreErr(hashErr)
	frame := s.frameOrEmpty()
	href := "/memory/" + name
	page := s.buildFramePage(r.Header, "/memory", "Edit "+name, frame)
	page.BackHref = href
	s.renderPage(w, "edit.html", webviews.EditPage{
		Page:       page,
		Shown:      rel,
		Base:       base,
		Back:       href,
		Text:       string(raw),
		SendOnSave: page.Sync != nil && page.Sync.On(),
		Preview:    true,
	})
}

func (s *Server) handleSaveMemoryPage(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid memory note name.")
		return
	}
	text := form.Get("text")
	if sErr := hubapi.NoSecret(name+".md", text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	rel := "memory/" + name + ".md"
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Edit memory note " + name,
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(text), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/memory/"+name)
}

func (s *Server) handleMemoryDuplicate(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid memory note name.")
		return
	}
	src := filepath.Join(s.state.Sources.Knowledge, "memory", name+".md")
	raw, err := safefs.ReadBoundedRegular(src, 1024*1024)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Memory note not found.")
		return
	}
	dstName := name + "-copy"
	rel := "memory/" + dstName + ".md"
	dst := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Duplicate memory note " + name,
	}}, func() error {
		return safefs.WriteAtomicPath(dst, raw, 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/memory/"+dstName)
}

func (s *Server) handleMemoryDelete(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid memory note name.")
		return
	}
	rel := "memory/" + name + ".md"
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Delete memory note " + name,
	}}, func() error {
		return os.Remove(full) // #nosec G703 -- name validated against path separators and '..' under Knowledge/memory
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/memory")
}

func (s *Server) handleMemoryConfirm(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/memory", "Confirm memory delete", frame)
	page.BackHref = "/memory"
	var targets []webviews.MemoryConfirmTarget
	for _, n := range r.URL.Query()["note"] {
		targets = append(targets, webviews.MemoryConfirmTarget{Name: n, File: n + ".md"})
	}
	s.renderPage(w, "memory_confirm.html", webviews.MemoryConfirmPage{
		Page:    page,
		Back:    "/memory",
		Targets: targets,
		Button:  "Delete notes",
	})
}

func (s *Server) handleMemoryBulk(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	for _, name := range form["note"] {
		if strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") || name == "" {
			continue
		}
		rel := "memory/" + name + ".md"
		full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.state.Sources.Knowledge,
			Paths:   []string{rel},
			Message: "Delete memory note " + name,
		}}, func() error {
			return os.Remove(full) // #nosec G703 -- name validated against path separators and '..' under Knowledge/memory
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
	}
	s.finishSave(w, r, "/memory")
}

func (s *Server) handleSaveDreamMemory(w http.ResponseWriter, r *http.Request) {
	s.saveDreamForm(w, r, "/memory")
}

func (s *Server) handleSaveDreamSettings(w http.ResponseWriter, r *http.Request) {
	s.saveDreamForm(w, r, "/settings#dream")
}

func parseDreamScopeMode(raw string, fallback dream.ScopeMode) dream.ScopeMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off":
		return dream.ScopeOff
	case "suggest":
		return dream.ScopeSuggest
	case "on":
		return dream.ScopeOn
	default:
		return fallback
	}
}

func (s *Server) saveDreamForm(w http.ResponseWriter, r *http.Request, defaultNext string) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	prev := hubapi.ReadDreamConfig(s.state.Sources.Knowledge)
	next := prev
	next.Enabled = form.Get("enabled") == "1" || form.Get("enabled") == "on" || form.Get("enabled") == "true"
	next.Scopes.Memory = parseDreamScopeMode(form.Get("scope_memory"), prev.Scopes.Memory)
	next.Scopes.Instructions = parseDreamScopeMode(form.Get("scope_instructions"), prev.Scopes.Instructions)
	next.Scopes.Skills = parseDreamScopeMode(form.Get("scope_skills"), prev.Scopes.Skills)
	if !prev.Enabled && next.Enabled {
		if grant := form.Get("grant"); grant != "" {
			if !s.state.Writer.Auth.UseGrant(grant, sessKey, confirmDream) {
				s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to turn on Dreaming.")
				return
			}
		}
	}
	switch form.Get("cadence") {
	case "daily":
		next.Cadence = dream.CadenceDaily
	case "weekly":
		next.Cadence = dream.CadenceWeekly
	case "sessions":
		next.Cadence = dream.CadenceSessions
	}
	switch form.Get("agent") {
	case "claude", "claude-code":
		a := dream.AgentClaudeCode
		next.Agent = &a
	case "codex":
		a := dream.AgentCodex
		next.Agent = &a
	case "opencode":
		a := dream.AgentOpenCode
		next.Agent = &a
	case "antigravity":
		a := dream.AgentAntigravity
		next.Agent = &a
	}
	if m := strings.TrimSpace(form.Get("machine")); m != "" {
		mCopy := m
		next.Machine = &mCopy
	}
	if _, err := hubapi.SaveDreamConfig(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), next, prev.Enabled); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	back := form.Get("back")
	if back == "" {
		back = defaultNext
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleImportNote(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/memory")
}

func (s *Server) handleImportStrayNote(w http.ResponseWriter, r *http.Request) {
	s.handleImportNote(w, r)
}

func (s *Server) handleImportAllNotes(w http.ResponseWriter, r *http.Request) {
	s.handleImportNote(w, r)
}

// ---------------------------------------------------------------- Proposals

func (s *Server) proposalsSectionFor(_ http.Header, filterKind, back string) webviews.ProposalsSection {
	if s.state == nil || s.state.Writer == nil {
		return webviews.ProposalsSection{All: filterKind == "", Back: back}
	}
	waiting := s.state.Writer.Proposals.Waiting()
	rows := make([]webviews.ProposalRow, 0, len(waiting))
	for _, p := range waiting {
		kindStr := string(p.Proposal.Kind)
		if filterKind != "" && !strings.Contains(strings.ToLower(kindStr), strings.ToLower(filterKind)) {
			continue
		}
		var codeFiles []webviews.ProposalCodeFile
		var diffs []webviews.ProposalDiffBlock
		if files, dErr := p.DecodeFiles(); dErr == nil {
			for _, f := range files {
				text := string(f.Data)
				codeFiles = append(codeFiles, webviews.ProposalCodeFile{
					Path: f.Path,
					Text: text,
				})
				lines := strings.Split(text, "\n")
				diffLines := make([]webviews.DiffLine, 0, len(lines))
				for _, ln := range lines {
					diffLines = append(diffLines, webviews.DiffLine{Class: "add", Text: "+" + ln})
				}
				diffs = append(diffs, webviews.ProposalDiffBlock{
					Path:  f.Path,
					IsNew: true,
					Added: len(lines),
					Lines: diffLines,
				})
			}
		}
		desc := ""
		if p.Summary != nil {
			desc = *p.Summary
		}
		rows = append(rows, webviews.ProposalRow{
			ID:          p.ID,
			Title:       p.Proposal.Name,
			Description: desc,
			Kind:        kindStr,
			Machine:     p.Machine,
			ScopeLabel:  "Global",
			Found:       formatDay(p.ReceivedAt),
			Code:        codeFiles,
			Diffs:       diffs,
			IsAgent:     p.AgentProposed,
			NeedsTap:    p.AgentProposed && p.Proposal.Kind == catalog.ProposalHook,
		})
	}
	return webviews.ProposalsSection{
		All:  filterKind == "",
		Back: back,
		Rows: rows,
	}
}

func (s *Server) handleProposalsPage(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/proposals", "From machines", frame)
	s.renderPage(w, "proposals.html", webviews.ProposalsPage{
		Page: page,
		From: s.proposalsSectionFor(r.Header, "", "/proposals"),
	})
}

func (s *Server) handleProposalApprove(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if prop, exists := s.state.Writer.Proposals.Get(id); exists && prop.State == catalog.ProposalWaiting && prop.AgentProposed && prop.Proposal.Kind == catalog.ProposalHook {
		if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmApprovePrefix+id) {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to approve a hook proposal.")
			return
		}
	}
	if _, _, err := hubapi.ApproveProposal(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), id); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/proposals"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleProposalDecline(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := hubapi.DeclineProposal(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), id, form.Get("note")); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/proposals"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleEditRedirect(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimLeft(r.PathValue("rest"), "/")
	if rest == "" || strings.ContainsAny(rest, "\\\r\n") {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	target := webauth.SafeNext("/" + rest + "/edit")
	http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- SafeNext constrains target to same-origin relative path
}
