package web

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

// canonicalHookKeepKey returns the Rust-compatible hook keep key (`hook:<config>#<hex12>`).
// If rawKey already uses the canonical `hook:<config>#<fingerprint>` format it is kept as-is.
func canonicalHookKeepKey(kind kernel.HarnessKind, config, event string, matcher *string, command string, timeout *uint64, rawKey string) string {
	if strings.HasPrefix(rawKey, "hook:") && strings.Contains(rawKey, "#") {
		return rawKey
	}
	matcherStr := ""
	if matcher != nil {
		matcherStr = *matcher
	}
	timeoutStr := ""
	if timeout != nil {
		timeoutStr = strconv.FormatUint(*timeout, 10)
	}
	h := sha256.New()
	var lenBuf [8]byte
	for _, part := range []string{kind.ID(), event, matcherStr, command, timeoutStr} {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(part)))
		h.Write(lenBuf[:])
		h.Write([]byte(part))
	}
	sum := h.Sum(nil)
	return fmt.Sprintf("hook:%s#%s", config, hex.EncodeToString(sum[:6]))
}

// ---------------------------------------------------------------- Hooks

func hookEventFormLabel(ev catalog.HookEvent) string {
	switch ev {
	case catalog.HookPreToolUse:
		return "Before a tool"
	case catalog.HookPostToolUse:
		return "After a tool"
	case catalog.HookStop:
		return "Agent stops"
	case catalog.HookSessionStart, catalog.HookUserPrompt:
		return ev.Label()
	default:
		return ev.Label()
	}
}

func (s *Server) hookEventOptions(selected catalog.HookEvent) []webviews.HookEventOption {
	events := catalog.AllHookEvents()
	out := make([]webviews.HookEventOption, 0, len(events))
	for _, ev := range events {
		out = append(out, webviews.HookEventOption{
			ID:      ev.ID(),
			Label:   hookEventFormLabel(ev),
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
		out = append(out, webviews.FormAgentChoice{
			Agent:   formAgentInfo(k),
			Checked: checked,
		})
	}
	return out
}

func (s *Server) handleHooksPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/hooks", "", s.handleHooksPageInner)
}

func (s *Server) handleHooksPageInner(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "global"
	}
	page := s.buildPageForRequest(r, "/hooks", "Hooks", snap, scope, true)

	wrapped := s.cachedWrappedHooks(snap.Catalog)
	wrappedByName := make(map[string]wrappedHookInfo, len(wrapped))
	for _, w := range wrapped {
		wrappedByName[w.Name.String()] = w
	}

	rows := make([]webviews.MixtapeHookRow, 0, len(snap.Catalog.Hooks))
	for _, h := range snap.Catalog.Hooks {
		sKey := scopeURLKey(h.Scope)
		scopeLbl := sKey
		if h.Scope.IsGlobal() {
			scopeLbl = "Global"
		}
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
		run := h.Manifest.Run
		if run == "" && h.ScriptLine != nil {
			run = *h.ScriptLine
		}
		matcher := ""
		if h.Manifest.Matcher != nil {
			matcher = *h.Manifest.Matcher
		}
		harnessesLbl := "every agent with this event"
		if len(h.Manifest.Harnesses) > 0 {
			harnessesLbl = webviews.JoinNames(h.Manifest.Harnesses)
		}
		machinesLbl := "All machines"
		if len(h.Manifest.Machines) > 0 {
			machinesLbl = strings.Join(h.Manifest.Machines, ", ")
		}
		callsOutside := ""
		if h.Scope.IsGlobal() {
			if w, okW := wrappedByName[h.Name.String()]; okW {
				callsOutside = w.Script
			}
		}
		rows = append(rows, webviews.MixtapeHookRow{
			Name:          h.Name.String(),
			ScopeKey:      sKey,
			ScopeLabel:    scopeLbl,
			Description:   h.Manifest.Description,
			Event:         h.Manifest.Event.Label(),
			Matcher:       matcher,
			Run:           run,
			Timeout:       timeout,
			Harnesses:     harnessesLbl,
			Machines:      machinesLbl,
			Path:          s.shortenHome(h.Path),
			ScriptPreview: scriptPreview,
			Enabled:       h.Manifest.Enabled,
			OK:            h.ScriptPresent,
			CallsOutside:  callsOutside,
			Risk:          risk,
		})
	}

	var outsideRows []webviews.FoundHookRow
	existingReplaces := make(map[string]bool)
	for _, h := range snap.Catalog.Hooks {
		if h.Manifest.Replaces != nil && *h.Manifest.Replaces != "" {
			existingReplaces[*h.Manifest.Replaces] = true
		}
	}
	keepItems := snap.Catalog.Placements.Keep.Items
	for _, oh := range snap.Outside.Hooks {
		cfgShown := s.shortenHome(oh.Config)
		kKey := canonicalHookKeepKey(oh.Kind, cfgShown, oh.Event, oh.Matcher, oh.Command, oh.Timeout, oh.Key)
		if oh.Kept || existingReplaces[oh.Command] || slices.Contains(keepItems, kKey) || (oh.Key != "" && slices.Contains(keepItems, oh.Key)) {
			continue
		}
		ev := oh.Event
		if oh.Matcher != nil && *oh.Matcher != "" {
			ev += " · " + *oh.Matcher
		}
		timeout := ""
		if oh.Timeout != nil && *oh.Timeout > 0 {
			timeout = fmt.Sprintf("%ds", *oh.Timeout)
		}
		toolOwner := ""
		allowTool := false
		if to, okTO := oh.ToolOwner(); okTO && to != "" {
			toolOwner = "Added by " + strings.ToLower(to)
			allowTool = true
		}
		carries := ""
		if oh.Carry.File != nil && oh.Carry.Script != nil {
			carries = *oh.Carry.Script
		}
		machineOnly := ""
		if oh.Carry.MachineOnly != nil {
			machineOnly = *oh.Carry.MachineOnly
		}
		outsideRows = append(outsideRows, webviews.FoundHookRow{
			Name:        oh.Name,
			Command:     oh.Command,
			Harness:     webviews.ShortHarnessName(oh.Kind),
			Icon:        webviews.Icon(oh.Kind),
			Event:       ev,
			Config:      cfgShown,
			Timeout:     timeout,
			ToolOwner:   toolOwner,
			AllowTool:   allowTool,
			Key:         kKey,
			Importable:  oh.MixtapeEvent != nil,
			Carries:     carries,
			MachineOnly: machineOnly,
		})
	}

	var remoteHooks []webviews.RemoteOutsideHookRow
	if s.state.Writer != nil {
		waitingHooks := s.state.Writer.Proposals.Waiting()
		for _, cl := range s.state.Writer.Clients.List() {
			if cl.Report == nil || strings.EqualFold(cl.Machine, s.state.HubName) {
				continue
			}
			for _, hv := range cl.Report.Harnesses {
				for _, rh := range hv.HooksOutside {
					if existingReplaces[rh.Command] {
						continue
					}
					kKey := canonicalHookKeepKey(hv.Kind, rh.Config, rh.Event, rh.Matcher, rh.Command, rh.Timeout, rh.Key)
					if slices.Contains(keepItems, kKey) || (rh.Key != "" && slices.Contains(keepItems, rh.Key)) {
						continue
					}
					ev := rh.Event
					if rh.Matcher != nil && *rh.Matcher != "" {
						ev += " · " + *rh.Matcher
					}
					timeout := ""
					if rh.Timeout != nil && *rh.Timeout > 0 {
						timeout = fmt.Sprintf("%ds", *rh.Timeout)
					}
					toolOwner := ""
					if to, okTO := rh.EffectiveToolOwner(); okTO && to != "" {
						toolOwner = "Added by " + strings.ToLower(to)
					}
					name := rh.Name
					if name == "" {
						name = store.SuggestMCPSlug(rh.Command)
					}
					hasPending := false
					for _, p := range waitingHooks {
						if p.Proposal.Kind == catalog.ProposalHook && p.ClientID == cl.ID && p.Proposal.Name == name {
							hasPending = true
							break
						}
					}
					remoteHooks = append(remoteHooks, webviews.RemoteOutsideHookRow{
						Name:               name,
						Command:            rh.Command,
						Harness:            webviews.ShortHarnessName(hv.Kind),
						HarnessID:          hv.Kind.ID(),
						Icon:               webviews.Icon(hv.Kind),
						Event:              ev,
						Config:             rh.Config,
						Timeout:            timeout,
						Machine:            cl.Machine,
						ToolOwner:          toolOwner,
						Key:                kKey,
						Importable:         rh.Blocked == nil || *rh.Blocked == "",
						HasPendingProposal: hasPending,
					})
				}
			}
		}
	}
	page.RemoteOutsideHooks = remoteHooks

	page.Totals = fmt.Sprintf("%d in Mixtape · %d outside", len(rows), len(outsideRows)+len(remoteHooks))
	if r.URL.Query().Get("flash") == "removed" {
		page.Flash = "Removed from Mixtape."
	}

	s.renderPageForRequest(w, r, "hooks.html", page, webviews.HooksPage{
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
	if _, ok := s.requireOwnerPage(w, r); !ok {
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
			Run:            "run.sh",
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
	rawName := strings.TrimSpace(form.Get("name"))
	slug, err := kernel.NewSlug(rawName)
	if err != nil {
		if form.Get("intent") == "preview" {
			s.saveHookFromForm(w, r, form, kernel.Slug(""), true)
			return
		}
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
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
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
	mode := "all"
	if len(loaded.Manifest.Harnesses) > 0 {
		mode = "only"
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
			Mode:           mode,
			Agents:         s.hookAgentChoices(loaded.Manifest.Harnesses),
			Run:            loaded.Manifest.Run,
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
	mode := strings.TrimSpace(get("mode"))
	if mode == "" {
		mode = "all"
	}
	var chosenHarnesses []kernel.HarnessKind
	if mode == "only" {
		seenH := map[kernel.HarnessKind]struct{}{}
		for _, hk := range store.HookHarnesses() {
			if get("agent-"+hk.ID()) != "" {
				seenH[hk] = struct{}{}
				chosenHarnesses = append(chosenHarnesses, hk)
			}
		}
		for _, rawA := range form["agent"] {
			if hk, kErr := kernel.ParseHarnessKind(rawA); kErr == nil {
				if _, dup := seenH[hk]; !dup {
					seenH[hk] = struct{}{}
					chosenHarnesses = append(chosenHarnesses, hk)
				}
			}
		}
	}
	runFile := strings.TrimSpace(get("run"))
	if runFile == "" && !isNew {
		if existing, rErr := store.ReadHook(s.state.Sources.Knowledge, slug); rErr == nil && existing.Manifest.Run != "" {
			runFile = existing.Manifest.Run
		}
	}
	if runFile == "" {
		runFile = "run.sh"
	}
	fields := store.HookFields{
		Description: strings.TrimSpace(get("description")),
		Event:       ev,
		Matcher:     matcherPtr,
		Timeout:     timeoutPtr,
		Harnesses:   chosenHarnesses,
		Run:         runFile,
		Enabled:     get("enabled") == "" || get("enabled") == "1" || get("enabled") == "on" || get("enabled") == "true",
	}
	manifestText, mErr := store.HookManifestText(fields)
	script := get("script")
	capitalizeFirst := func(s string) string {
		if s == "" {
			return s
		}
		return strings.ToUpper(s[:1]) + s[1:]
	}
	var problems []string
	if isNew && slug.String() == "" {
		problems = append(problems, "Name the hook with lowercase letters, digits and hyphens.")
	}
	if mErr != nil {
		problems = append(problems, capitalizeFirst(mErr.Error()))
	}
	if sErr := store.CheckHookScript(script); sErr != nil {
		problems = append(problems, capitalizeFirst(sErr.Error()))
	}
	if sErr := hubapi.NoSecret("hook.toml", manifestText); sErr != nil {
		problems = append(problems, capitalizeFirst(sErr.Error()))
	}
	if sErr := hubapi.NoSecret("the script", script); sErr != nil {
		problems = append(problems, capitalizeFirst(sErr.Error()))
	}

	if get("intent") == "preview" || len(problems) > 0 {
		firstProblem := ""
		if len(problems) > 0 {
			firstProblem = problems[0]
		}
		if get("intent") != "preview" && wantsJSON(r.Header) {
			writeJSONError(w, http.StatusConflict, firstProblem)
			return
		}
		frame := s.frameOrEmpty()
		action := "/hooks/new"
		title := "New hook"
		if !isNew {
			action = fmt.Sprintf("/hooks/global/%s/edit", slug.String())
			title = "Edit " + slug.String()
		}
		page := s.buildFramePage(r.Header, "/hooks", title, frame)
		page.BackHref = "/hooks"
		status := http.StatusOK
		errLine := ""
		var prev *webviews.HookFormPreview
		if get("intent") == "preview" {
			prev = &webviews.HookFormPreview{
				Problems: problems,
				Manifest: manifestText,
			}
		} else {
			status = http.StatusConflict
			errLine = firstProblem
		}
		s.renderPageStatus(w, status, "hook_form.html", webviews.HookFormPage{
			Page: page,
			F: webviews.HookForm{
				New:            isNew,
				Action:         action,
				Base:           get("base"),
				Name:           strings.TrimSpace(get("name")),
				Description:    fields.Description,
				MaxDescription: 200,
				Enabled:        fields.Enabled,
				Events:         s.hookEventOptions(ev),
				Matcher:        strings.TrimSpace(get("matcher")),
				Timeout:        strings.TrimSpace(get("timeout")),
				MaxTimeout:     300,
				Mode:           mode,
				Agents:         s.hookAgentChoices(chosenHarnesses),
				Run:            runFile,
				Script:         script,
				Error:          errLine,
				Preview:        prev,
			},
			SendOnSave: page.Sync != nil && page.Sync.On(),
		})
		return
	}

	folderRel := store.HookFolderRel(slug)
	manifestRel := folderRel + "/hook.toml"
	scriptRel := folderRel + "/" + runFile
	folderFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(folderRel))
	actionWord := "Edit"
	if isNew {
		actionWord = "Create"
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{manifestRel, scriptRel},
		Message: fmt.Sprintf("%s hook %s in Mixtape", actionWord, slug.String()),
	}}, func() error {
		if mkErr := os.MkdirAll(folderFull, 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree hook folder constrained by validated kernel.Slug
			return mkErr
		}
		if wErr := safefs.WriteAtomicPath(filepath.Join(folderFull, "hook.toml"), []byte(manifestText), 0o644); wErr != nil {
			return wErr
		}
		return safefs.WriteAtomicPath(filepath.Join(folderFull, runFile), []byte(script), 0o755)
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
		Message: "Delete hook " + slug.String() + " in Mixtape",
	}}, func() error {
		return os.RemoveAll(full) // #nosec G703 -- path constrained by validated kernel.Slug under Knowledge root
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/hooks?flash=removed")
}

type wrappedHookInfo struct {
	Name     kernel.Slug
	Script   string
	Carry    store.HookCarry
	Machines []string
}

func pathInHomeDir(p catalog.PathAt, home string) bool {
	switch v := p.(type) {
	case catalog.PathAtHome:
		return true
	case catalog.PathAtAbsolute:
		if home == "" {
			return false
		}
		cleanHome := filepath.Clean(home)
		cleanAbs := filepath.Clean(v.Path)
		return cleanAbs == cleanHome || strings.HasPrefix(cleanAbs, cleanHome+string(filepath.Separator))
	case catalog.PathAtOwn:
		return false
	default:
		return false
	}
}

func wrappedHooks(home string, cat *catalog.StoreCatalog) []wrappedHookInfo {
	if cat == nil {
		return nil
	}
	var out []wrappedHookInfo
	for _, h := range cat.Hooks {
		if !h.Scope.IsGlobal() || h.ScriptLine == nil {
			continue
		}
		read, ok := h.Command()
		if !ok || read == nil {
			continue
		}
		local := false
		for _, sc := range read.ScriptsOutside() {
			if pathInHomeDir(sc.Path, home) {
				local = true
				break
			}
		}
		if !local {
			for _, ap := range read.AlsoAt {
				if pathInHomeDir(ap, home) {
					local = true
					break
				}
			}
		}
		if !local {
			for _, a := range read.Also {
				if strings.HasPrefix(a, "~") || strings.HasPrefix(a, ".") || strings.HasPrefix(a, "$") || strings.Contains(a, " ") {
					local = true
					break
				}
			}
		}
		outside := read.Outside()
		if !local || len(outside) == 0 {
			continue
		}
		out = append(out, wrappedHookInfo{
			Name:     h.Name,
			Script:   outside[0],
			Carry:    store.CarryHook(home, *h.ScriptLine),
			Machines: h.Manifest.Machines,
		})
	}
	return out
}

func hubPairedMachineName(hubName string, paired []string) (string, string) {
	hubTrim := strings.TrimSpace(hubName)
	for _, m := range paired {
		mTrim := strings.TrimSpace(m)
		if strings.EqualFold(mTrim, hubTrim) && mTrim != "" {
			return mTrim, ""
		}
	}
	return "", fmt.Sprintf("No paired machine is named %s. Pair this machine's mxtp as %s first to keep this hook here", hubName, hubName)
}

func hookRepairRows(wrapped []wrappedHookInfo, machineName, pairErr string) []webviews.HookRepairRow {
	var out []webviews.HookRepairRow
	for _, w := range wrapped {
		needsLimit := len(w.Machines) == 0 && (w.Carry.File == nil || w.Carry.MachineOnly != nil)
		if needsLimit && pairErr != "" && machineName == "" {
			out = append(out, webviews.HookRepairRow{
				Name:   w.Name.String(),
				Script: w.Script,
				Action: "pair",
				Why:    pairErr,
			})
			continue
		}
		if w.Carry.File != nil {
			out = append(out, webviews.HookRepairRow{
				Name:   w.Name.String(),
				Script: w.Script,
				Action: "script",
			})
		} else if len(w.Machines) == 0 {
			why := ""
			if w.Carry.MachineOnly != nil {
				why = *w.Carry.MachineOnly
			}
			out = append(out, webviews.HookRepairRow{
				Name:   w.Name.String(),
				Script: w.Script,
				Action: "machine",
				Why:    why,
			})
		}
	}
	return out
}

func replaceWrapperCommandLine(script, line, replacement string) (string, bool) {
	var b strings.Builder
	b.Grow(len(script) + len(replacement))
	done := false
	rest := script
	for len(rest) > 0 {
		var seg string
		if idx := strings.IndexByte(rest, '\n'); idx >= 0 {
			seg = rest[:idx+1]
			rest = rest[idx+1:]
		} else {
			seg = rest
			rest = ""
		}
		trimmed := strings.TrimSpace(seg)
		if !done && trimmed == line && !strings.HasPrefix(trimmed, "#") {
			b.WriteString(replacement)
			b.WriteByte('\n')
			done = true
		} else {
			b.WriteString(seg)
		}
	}
	out := b.String()
	return out, done && out != script
}

func appendHookMachinesLimit(manifestText, machine string) (string, error) {
	before, err := store.ParseHookManifest(manifestText)
	if err != nil {
		return "", fmt.Errorf("its hook.toml isn't valid: %w", err)
	}
	if len(before.Machines) > 0 {
		return manifestText, nil
	}
	out := manifestText
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	out += fmt.Sprintf("machines = [%q]\n", machine)
	after, err := store.ParseHookManifest(out)
	if err != nil || len(after.Machines) != 1 || after.Machines[0] != machine {
		return "", fmt.Errorf("its hook.toml can't take a machine limit; add it by hand")
	}
	return out, nil
}

func (s *Server) validateHookRepairScope(scope string) bool {
	if scope != "global" {
		return false
	}
	for _, p := range s.state.Sources.Projects {
		if p.Name.String() == "global" {
			return false
		}
	}
	return true
}

func (s *Server) handleHookRepairScript(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.validateHookRepairScope(r.PathValue("scope")) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Only Global hooks are repaired here.")
		return
	}
	slug, sErr := kernel.NewSlug(r.PathValue("name"))
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	var chosen *wrappedHookInfo
	for _, wh := range wrappedHooks(s.state.Sources.Home, snap.Catalog) {
		if wh.Name == slug {
			cp := wh
			chosen = &cp
			break
		}
	}
	if chosen == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	if chosen.Carry.File == nil {
		why := "it isn't on this machine"
		if chosen.Carry.MachineOnly != nil && *chosen.Carry.MachineOnly != "" {
			why = *chosen.Carry.MachineOnly
		}
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("%s can't be brought in: %s.", chosen.Script, why))
		return
	}
	folderRel := store.HookFolderRel(slug)
	folderFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(folderRel))
	manifestBytes, mErr := safefs.ReadBoundedRegular(filepath.Join(folderFull, store.HookManifestName), 64*1024)
	if mErr != nil || !utf8.Valid(manifestBytes) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	manifestText := string(manifestBytes)
	manifest, pErr := store.ParseHookManifest(manifestText)
	if pErr != nil || !catalog.PlainFileName(manifest.Run) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	runBytes, rErr := safefs.ReadBoundedRegular(filepath.Join(folderFull, manifest.Run), 64*1024)
	if rErr != nil || !utf8.Valid(runBytes) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	origLine, okLine := catalog.WrapperLine(string(runBytes))
	if !okLine {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	rewritten, okRep := replaceWrapperCommandLine(string(runBytes), origLine, strings.TrimSpace(chosen.Carry.Command))
	if !okRep {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	copyRel := chosen.Carry.File.Rel
	if !catalog.PlainFileName(copyRel) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That script's filename isn't supported.")
		return
	}
	copyFull := filepath.Join(folderFull, copyRel)
	if existingCopy, eErr := safefs.ReadBoundedRegular(copyFull, store.MaxCarryScriptBytes); eErr == nil && string(existingCopy) != string(chosen.Carry.File.Bytes) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("hooks/%s already holds a different %s; bring the script in by hand.", slug.String(), copyRel))
		return
	}
	if nsErr := hubapi.NoSecret(slug.String()+"/"+manifest.Run, rewritten); nsErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, nsErr.Error())
		return
	}
	if utf8.Valid(chosen.Carry.File.Bytes) {
		if nsErr := hubapi.NoSecret(slug.String()+"/"+copyRel, string(chosen.Carry.File.Bytes)); nsErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, nsErr.Error())
			return
		}
	}
	paths := []string{folderRel + "/" + manifest.Run, folderRel + "/" + copyRel}
	writeManifest := false
	updatedManifest := manifestText
	if chosen.Carry.MachineOnly != nil {
		machineName, pairErr := hubPairedMachineName(s.state.HubName, s.state.PairedMachines())
		if pairErr != "" {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, pairErr)
			return
		}
		var lErr error
		updatedManifest, lErr = appendHookMachinesLimit(manifestText, machineName)
		if lErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, lErr.Error())
			return
		}
		writeManifest = true
		paths = append(paths, folderRel+"/"+store.HookManifestName)
	}
	runMode := os.FileMode(0o755)
	if st, stErr := os.Lstat(filepath.Join(folderFull, manifest.Run)); stErr == nil && st.Mode()&0o111 == 0 { // #nosec G703 -- folderFull uses validated kernel.Slug and manifest.Run passed catalog.PlainFileName
		runMode = 0o644
	}
	copyMode := os.FileMode(0o644)
	if chosen.Carry.File.Executable {
		copyMode = 0o755
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   paths,
		Message: fmt.Sprintf("Bring %s's script %s into Mixtape", slug.String(), chosen.Script),
	}}, func() error {
		if wErr := safefs.WriteAtomicPath(filepath.Join(folderFull, manifest.Run), []byte(rewritten), runMode); wErr != nil {
			return wErr
		}
		if wErr := safefs.WriteAtomicPath(copyFull, chosen.Carry.File.Bytes, copyMode); wErr != nil {
			return wErr
		}
		if writeManifest {
			return safefs.WriteAtomicPath(filepath.Join(folderFull, store.HookManifestName), []byte(updatedManifest), 0o644)
		}
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/?done=script")
}

func (s *Server) handleHookRepairMachine(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.validateHookRepairScope(r.PathValue("scope")) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Only Global hooks are repaired here.")
		return
	}
	machineName, pairErr := hubPairedMachineName(s.state.HubName, s.state.PairedMachines())
	if pairErr != "" {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, pairErr)
		return
	}
	slug, sErr := kernel.NewSlug(r.PathValue("name"))
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	var chosen *wrappedHookInfo
	for _, wh := range wrappedHooks(s.state.Sources.Home, snap.Catalog) {
		if wh.Name == slug {
			cp := wh
			chosen = &cp
			break
		}
	}
	if chosen == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	if len(chosen.Machines) > 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("%s is limited to machines already.", slug.String()))
		return
	}
	folderRel := store.HookFolderRel(slug)
	folderFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(folderRel))
	manifestBytes, mErr := safefs.ReadBoundedRegular(filepath.Join(folderFull, store.HookManifestName), 64*1024)
	if mErr != nil || !utf8.Valid(manifestBytes) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook changed or isn't in Mixtape any more. Reload the page; nothing was saved.")
		return
	}
	updated, lErr := appendHookMachinesLimit(string(manifestBytes), machineName)
	if lErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, lErr.Error())
		return
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{folderRel + "/" + store.HookManifestName},
		Message: fmt.Sprintf("Run the hook %s on %s only", slug.String(), machineName),
	}}, func() error {
		return safefs.WriteAtomicPath(filepath.Join(folderFull, store.HookManifestName), []byte(updated), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/?done=machine")
}

func (s *Server) handleImportHook(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(form.Get("key"))
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	var chosen *store.OutsideHook
	for i := range snap.Outside.Hooks {
		oh := &snap.Outside.Hooks[i]
		kKey := canonicalHookKeepKey(oh.Kind, s.shortenHome(oh.Config), oh.Event, oh.Matcher, oh.Command, oh.Timeout, oh.Key)
		if oh.Key == key || kKey == key {
			chosen = oh
			break
		}
	}
	if chosen == nil || chosen.MixtapeEvent == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Outside hook not found.")
		return
	}
	rawName := strings.TrimSpace(form.Get("name"))
	if rawName == "" {
		rawName = chosen.Name
	}
	slug, sErr := kernel.NewSlug(rawName)
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Hook name must be a lowercase slug.")
		return
	}
	var timeoutPtr *uint32
	if chosen.Timeout != nil && *chosen.Timeout > 0 && *chosen.Timeout <= 300 {
		v := uint32(*chosen.Timeout)
		timeoutPtr = &v
	}
	replaces := chosen.Command
	runCommand := chosen.Command
	var carryFile *store.TreeFile
	var machinesLimit []string
	if chosen.Carry.File != nil && catalog.PlainFileName(chosen.Carry.File.Rel) {
		carryFile = chosen.Carry.File
		runCommand = chosen.Carry.Command
	}
	if chosen.Carry.MachineOnly != nil {
		if mName, pairErr := hubPairedMachineName(s.state.HubName, s.state.PairedMachines()); pairErr == "" && mName != "" {
			machinesLimit = []string{mName}
		}
	}
	fields := store.HookFields{
		Description: fmt.Sprintf("Brought in from %s's %s", webviews.ShortHarnessName(chosen.Kind), s.shortenHome(chosen.Config)),
		Event:       *chosen.MixtapeEvent,
		Matcher:     chosen.Matcher,
		Timeout:     timeoutPtr,
		Harnesses:   []kernel.HarnessKind{chosen.Kind},
		Machines:    machinesLimit,
		Run:         "run.sh",
		Enabled:     true,
		Replaces:    &replaces,
	}
	manifestText, mErr := store.HookManifestText(fields)
	if mErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, mErr.Error())
		return
	}
	scriptText := fmt.Sprintf("#!/bin/sh\n# Brought into Mixtape from %s (%s).\n%s\n", s.shortenHome(chosen.Config), chosen.Event, runCommand)
	if sErr := hubapi.NoSecret(slug.String()+"/hook.toml", manifestText); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
		return
	}
	if sErr := hubapi.NoSecret(slug.String()+"/run.sh", scriptText); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
		return
	}
	if carryFile != nil && utf8.Valid(carryFile.Bytes) {
		if sErr := hubapi.NoSecret(slug.String()+"/"+carryFile.Rel, string(carryFile.Bytes)); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
	}
	folderRel := store.HookFolderRel(slug)
	folderFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(folderRel))
	commitPaths := []string{folderRel + "/hook.toml", folderRel + "/run.sh"}
	if carryFile != nil {
		commitPaths = append(commitPaths, folderRel+"/"+carryFile.Rel)
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   commitPaths,
		Message: fmt.Sprintf("Bring the hook %s into Mixtape from %s", slug.String(), s.shortenHome(chosen.Config)),
	}}, func() error {
		if mkErr := os.MkdirAll(folderFull, 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree hook folder
			return mkErr
		}
		if wErr := safefs.WriteAtomicPath(filepath.Join(folderFull, "hook.toml"), []byte(manifestText), 0o644); wErr != nil {
			return wErr
		}
		if carryFile != nil {
			cMode := os.FileMode(0o644)
			if carryFile.Executable {
				cMode = 0o755
			}
			if wErr := safefs.WriteAtomicPath(filepath.Join(folderFull, carryFile.Rel), carryFile.Bytes, cMode); wErr != nil {
				return wErr
			}
		}
		return safefs.WriteAtomicPath(filepath.Join(folderFull, "run.sh"), []byte(scriptText), 0o755)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/hooks?done=hook")
}

func (s *Server) handleImportRemoteHook(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, webauth.ConfirmImportRemoteHook) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to import a remote hook.")
		return
	}
	machine := strings.TrimSpace(form.Get("machine"))
	harnessID := strings.TrimSpace(form.Get("harness"))
	key := strings.TrimSpace(form.Get("key"))
	var found *catalog.OutsideHookSummary
	var foundMachine string
	var foundKind kernel.HarnessKind
	for _, cl := range s.state.Writer.Clients.List() {
		if cl.Report == nil || !strings.EqualFold(cl.Machine, machine) {
			continue
		}
		for _, hv := range cl.Report.Harnesses {
			if harnessID != "" && hv.Kind.ID() != harnessID {
				continue
			}
			for i := range hv.HooksOutside {
				rh := &hv.HooksOutside[i]
				rhKey := canonicalHookKeepKey(hv.Kind, rh.Config, rh.Event, rh.Matcher, rh.Command, rh.Timeout, rh.Key)
				if rhKey == key || rh.Key == key || rh.Name == key {
					found = rh
					foundMachine = cl.Machine
					foundKind = hv.Kind
					break
				}
			}
			if found != nil {
				break
			}
		}
		if found != nil {
			break
		}
	}
	if found == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Remote hook not found.")
		return
	}
	rawName := strings.TrimSpace(form.Get("name"))
	if rawName == "" {
		rawName = found.Name
	}
	slug, sErr := kernel.NewSlug(rawName)
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Hook name must be a lowercase slug.")
		return
	}
	ev, okEv := store.MixtapeEvent(found.Event)
	if !okEv {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "That hook event isn't supported by Mixtape.")
		return
	}
	if sErr := hubapi.NoSecret("run.sh", found.Command); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
		return
	}
	moRaw := strings.TrimSpace(form.Get("machine_only"))
	machineOnly := moRaw == "1" || moRaw == "on" || moRaw == "true" || (moRaw == "" && form.Get("has_machine_only") != "1")
	var b strings.Builder
	fmt.Fprintf(&b, "description = %q\n", "Imported from "+foundMachine)
	fmt.Fprintf(&b, "event = %q\n", ev.ID())
	if found.Matcher != nil && *found.Matcher != "" {
		fmt.Fprintf(&b, "matcher = %q\n", *found.Matcher)
	}
	b.WriteString("run = \"run.sh\"\n")
	if found.Timeout != nil && *found.Timeout > 0 {
		fmt.Fprintf(&b, "timeout = %d\n", *found.Timeout)
	}
	fmt.Fprintf(&b, "harnesses = [%q]\n", foundKind.ID())
	if machineOnly && foundMachine != "" {
		fmt.Fprintf(&b, "machines = [%q]\n", foundMachine)
	}
	fmt.Fprintf(&b, "replaces = %q\n", found.Command)
	manifestText := b.String()
	scriptText := "#!/bin/sh\n" + found.Command + "\n"
	folderRel := "hooks/" + slug.String()
	folderFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(folderRel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{folderRel + "/hook.toml", folderRel + "/run.sh"},
		Message: fmt.Sprintf("Import hook %s from %s into Mixtape", slug.String(), foundMachine),
	}}, func() error {
		if mkErr := os.MkdirAll(folderFull, 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree hook folder constrained by validated kernel.Slug
			return mkErr
		}
		if wErr := safefs.WriteAtomicPath(filepath.Join(folderFull, "hook.toml"), []byte(manifestText), 0o644); wErr != nil {
			return wErr
		}
		return safefs.WriteAtomicPath(filepath.Join(folderFull, "run.sh"), []byte(scriptText), 0o755)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/hooks?done=hook")
}

func (s *Server) handleImportAllHooks(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	type hookToWrite struct {
		folderRel string
		manifest  string
		script    string
	}
	var batch []hookToWrite
	var paths []string
	used := map[string]bool{}
	existingReplaces := map[string]bool{}
	for _, h := range snap.Catalog.Hooks {
		used[h.Name.String()] = true
		if h.Manifest.Replaces != nil && *h.Manifest.Replaces != "" {
			existingReplaces[*h.Manifest.Replaces] = true
		}
	}
	keepItems := snap.Catalog.Placements.Keep.Items
	for _, oh := range snap.Outside.Hooks {
		kKey := canonicalHookKeepKey(oh.Kind, s.shortenHome(oh.Config), oh.Event, oh.Matcher, oh.Command, oh.Timeout, oh.Key)
		if oh.Kept || oh.MixtapeEvent == nil || existingReplaces[oh.Command] || slices.Contains(keepItems, kKey) || (oh.Key != "" && slices.Contains(keepItems, oh.Key)) {
			continue
		}
		baseName := oh.Name
		if _, sErr := kernel.NewSlug(baseName); sErr != nil {
			baseName = "hook"
		}
		cand := baseName
		for n := 2; used[cand]; n++ {
			cand = fmt.Sprintf("%s-%d", baseName, n)
		}
		slug, sErr := kernel.NewSlug(cand)
		if sErr != nil {
			continue
		}
		used[slug.String()] = true
		existingReplaces[oh.Command] = true
		var timeoutPtr *uint32
		if oh.Timeout != nil && *oh.Timeout > 0 && *oh.Timeout <= 300 {
			v := uint32(*oh.Timeout)
			timeoutPtr = &v
		}
		replaces := oh.Command
		fields := store.HookFields{
			Description: fmt.Sprintf("Brought in from %s's %s", webviews.ShortHarnessName(oh.Kind), s.shortenHome(oh.Config)),
			Event:       *oh.MixtapeEvent,
			Matcher:     oh.Matcher,
			Timeout:     timeoutPtr,
			Harnesses:   []kernel.HarnessKind{oh.Kind},
			Run:         "run.sh",
			Enabled:     true,
			Replaces:    &replaces,
		}
		manifestText, mErr := store.HookManifestText(fields)
		if mErr != nil {
			continue
		}
		scriptText := "#!/bin/sh\nset -e\n" + oh.Command + "\n"
		if sErr := hubapi.NoSecret(slug.String()+"/hook.toml", manifestText); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		if sErr := hubapi.NoSecret(slug.String()+"/run.sh", scriptText); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		folderRel := store.HookFolderRel(slug)
		batch = append(batch, hookToWrite{
			folderRel: folderRel,
			manifest:  manifestText,
			script:    scriptText,
		})
		paths = append(paths, folderRel+"/hook.toml", folderRel+"/run.sh")
	}
	if len(batch) > 0 {
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.state.Sources.Knowledge,
			Paths:   paths,
			Message: "Import hooks into Mixtape",
		}}, func() error {
			for _, item := range batch {
				full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(item.folderRel))
				if mkErr := os.MkdirAll(full, 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree hook folder
					return mkErr
				}
				if wErr := safefs.WriteAtomicPath(filepath.Join(full, "hook.toml"), []byte(item.manifest), 0o644); wErr != nil {
					return wErr
				}
				if wErr := safefs.WriteAtomicPath(filepath.Join(full, "run.sh"), []byte(item.script), 0o755); wErr != nil {
					return wErr
				}
			}
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
	}
	s.finishSave(w, r, "/hooks")
}

// ---------------------------------------------------------------- Subagents

func (s *Server) handleSubagentsPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/subagents", "", s.handleSubagentsPageInner)
}

func (s *Server) handleSubagentsPageInner(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPageForRequest(r, "/subagents", "Subagents", snap, "global", false)
	if !s.state.SubagentsEnabled() {
		s.renderPageForRequest(w, r, "subagents_off.html", page, webviews.SubagentsOffPage{Page: page})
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
	outsideAgents := store.OutsideSubagents(s.state.Sources.Home, s.state.Sources.Knowledge, snap.Catalog.Placements.Keep)
	outsideRows := make([]webviews.OutsideSubagentRow, 0, len(outsideAgents))
	keptCount := 0
	importableCount := 0
	for _, oa := range outsideAgents {
		if oa.Kept {
			keptCount++
			continue
		}
		stStr := "new"
		note := ""
		switch oa.State.Kind {
		case store.SubagentStateNew:
			stStr = "new"
			importableCount++
		case store.SubagentStateSame:
			stStr = "same"
			note = "Same as Mixtape's; the next update links Mixtape's copy in its place."
		case store.SubagentStateDiffers:
			stStr = "differs"
			note = "Mixtape already holds a subagent with this name; compare before replacing it."
		case store.SubagentStateBlocked:
			stStr = "blocked"
			note = oa.State.Reason
		}
		outsideRows = append(outsideRows, webviews.OutsideSubagentRow{
			Name:        oa.Name,
			Agent:       webviews.ShortHarnessName(oa.Kind),
			Icon:        webviews.Icon(oa.Kind),
			Shown:       s.shortenHome(oa.Shown),
			Description: oa.Description,
			State:       stStr,
			Note:        note,
			Key:         oa.Key,
		})
	}
	storedNames := make(map[string]bool, len(stored))
	for _, sa := range stored {
		storedNames[sa.Name] = true
	}
	var remoteOutside []webviews.RemoteOutsideSubagentRow
	if s.state.Writer != nil {
		keepItems := snap.Catalog.Placements.Keep.Items
		waitingSubs := s.state.Writer.Proposals.Waiting()
		seenRemote := make(map[string]struct{})
		for _, cl := range s.state.Writer.Clients.List() {
			if cl.Report == nil || strings.EqualFold(cl.Machine, s.state.HubName) {
				continue
			}
			for _, hv := range cl.Report.Harnesses {
				for _, sub := range hv.SubagentsOutside {
					keepKey := catalog.RemoteKeepKey(catalog.KeepSubagent, cl.Machine, sub.Shown)
					if slices.Contains(keepItems, keepKey) {
						keptCount++
						continue
					}
					dedup := strings.ToLower(cl.Machine) + "\x00" + hv.Kind.ID() + "\x00" + sub.Shown
					if _, dup := seenRemote[dedup]; dup {
						continue
					}
					seenRemote[dedup] = struct{}{}
					inMixtape := storedNames[sub.Name]
					var matched *hubapi.StoredProposal
					for i := range waitingSubs {
						p := &waitingSubs[i]
						if p.Proposal.Kind != catalog.ProposalSubagent || p.ClientID != cl.ID {
							continue
						}
						if (p.Proposal.Found != "" && p.Proposal.Found == sub.Shown) || p.Proposal.Name == sub.Name {
							matched = p
							break
						}
					}
					state := "pending"
					note := fmt.Sprintf("Waiting for %s to stage its contents on its next check-in.", cl.Machine)
					propID := ""
					switch {
					case sub.HasSecret || (sub.Blocked != nil && *sub.Blocked != ""):
						state = "blocked"
						if sub.Blocked != nil && *sub.Blocked != "" {
							note = *sub.Blocked
						} else {
							note = "Holds what looks like a secret; secrets never go in git. Remove the secret first."
						}
					case matched != nil:
						propID = matched.ID
						if inMixtape {
							state = "differs"
							note = fmt.Sprintf("Mixtape has another subagent of this name. Review the proposal from %s above.", cl.Machine)
						} else {
							state = "new"
							note = fmt.Sprintf("Staged from %s. Import copies it into Mixtape and syncs it to your machines.", cl.Machine)
							importableCount++
						}
					case inMixtape:
						state = "same"
						note = "A subagent of this name is already in Mixtape."
					}
					remoteOutside = append(remoteOutside, webviews.RemoteOutsideSubagentRow{
						Machine:     cl.Machine,
						KeepKey:     keepKey,
						Name:        sub.Name,
						Shown:       sub.Shown,
						Agent:       webviews.ShortHarnessName(hv.Kind),
						Icon:        webviews.Icon(hv.Kind),
						Description: sub.Description,
						State:       state,
						Note:        note,
						ProposalID:  propID,
					})
				}
			}
		}
		sort.Slice(remoteOutside, func(i, j int) bool {
			if remoteOutside[i].Machine != remoteOutside[j].Machine {
				return strings.ToLower(remoteOutside[i].Machine) < strings.ToLower(remoteOutside[j].Machine)
			}
			return remoteOutside[i].Name < remoteOutside[j].Name
		})
	}
	page.Totals = fmt.Sprintf("%d in Mixtape · %d outside", len(rows), len(outsideRows)+len(remoteOutside))
	switch {
	case r.URL.Query().Get("done") == "kept":
		page.Flash = "It stays outside Mixtape."
	case r.URL.Query().Get("done") == "imported":
		page.Flash = "Imported into Mixtape."
	case r.URL.Query().Get("flash") == "removed":
		page.Flash = "Removed from Mixtape."
	}
	s.renderPageForRequest(w, r, "subagents.html", page, webviews.SubagentsPage{
		Page: page,
		V: webviews.SubagentsList{
			Proposals:     s.proposalsSectionFor(r.Header, "subagent", "/subagents"),
			Stored:        rows,
			Outside:       outsideRows,
			RemoteOutside: remoteOutside,
			Kept:          keptCount,
			Importable:    importableCount,
		},
	})
}

func (s *Server) handleSubagentNewForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPage(r.Header, "/subagents", "New subagent", snap, "global", false)
	page.BackHref = "/subagents"
	page.Totals = "Claude Code"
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
	outcome, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Create subagent " + slug.String() + " in Mixtape",
	}}, func() error {
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree agents folder constrained by validated kernel.Slug
			return mkErr
		}
		return safefs.WriteAtomicPath(full, []byte(content), 0o644)
	})
	if cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishEditSave(w, r, "/subagents/"+slug.String(), outcome.SHA, catalog.RepoKnowledge{})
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
	var fields []webviews.FactPair
	for _, f := range hdr.Fields {
		fields = append(fields, webviews.FactPair{Key: f[0], Value: f[1]})
	}
	s.renderPage(w, "subagent.html", webviews.SubagentPage{
		Page: page,
		V: webviews.SubagentDetail{
			Name:        slug.String(),
			Description: hdr.Description,
			Problem:     prob,
			Raw:         raw,
			BodyHTML:    webviews.RenderMarkdown(raw, nil),
			Fields:      fields,
			File:        store.SubagentRel(slug),
		},
	})
}

func (s *Server) handleSubagentEditForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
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
	outcome, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Edit subagent " + slug.String() + " in Mixtape",
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(text), 0o644)
	})
	if cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishEditSave(w, r, "/subagents/"+slug.String(), outcome.SHA, catalog.RepoKnowledge{})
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
		Message: "Delete subagent " + slug.String() + " in Mixtape",
	}}, func() error {
		return os.Remove(full) // #nosec G703 -- path constrained by validated kernel.Slug under Knowledge root
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/subagents?flash=removed")
}

func (s *Server) handleSettingsSubagents(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	rawMode := form.Get("mode")
	if rawMode == "" {
		rawMode = form.Get("enabled")
	}
	st := s.state.Writer.Settings()
	st.Subagents = rawMode == "1" || rawMode == "on" || rawMode == "true"
	if err := s.state.Writer.SaveSettings(st); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.Invalidate()
	next := "/settings#subagents"
	if rawNext := strings.TrimSpace(form.Get("next")); rawNext != "" {
		next = webauth.SafeNext(rawNext)
	} else if st.Subagents {
		next = "/subagents"
	}
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, hubapi.NewDone(next, false, nil))
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther) // #nosec G710 -- next validated via webauth.SafeNext
}

func (s *Server) handleImportSubagent(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(form.Get("key"))
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	outside := store.OutsideSubagents(s.state.Sources.Home, s.state.Sources.Knowledge, snap.Catalog.Placements.Keep)
	var chosen *store.OutsideAgent
	for i := range outside {
		if outside[i].Key == key {
			chosen = &outside[i]
			break
		}
	}
	if chosen == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Outside subagent not found.")
		return
	}
	text, tErr := store.OutsideSubagentText(*chosen)
	if tErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, tErr.Error())
		return
	}
	slug, sErr := kernel.NewSlug(chosen.Name)
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid subagent name.")
		return
	}
	if sErr := hubapi.NoSecret(slug.String()+".md", text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
		return
	}
	rel := store.SubagentRel(slug)
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	shown := s.shortenHome(chosen.Shown)
	msg := fmt.Sprintf("Bring subagent %s into Mixtape from %s", slug.String(), shown)
	if chosen.State.Kind == store.SubagentStateDiffers {
		msg = fmt.Sprintf("Take %s's copy of subagent %s into Mixtape", shown, slug.String())
	}
	outcome, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: msg,
	}}, func() error {
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree agents dir
			return mkErr
		}
		return safefs.WriteAtomicPath(full, []byte(text), 0o644)
	})
	if cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishEditSave(w, r, "/subagents/"+slug.String(), outcome.SHA, catalog.RepoKnowledge{})
}

func (s *Server) handleImportAllSubagents(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	outside := store.OutsideSubagents(s.state.Sources.Home, s.state.Sources.Knowledge, snap.Catalog.Placements.Keep)
	var paths []string
	toWrite := map[string]string{}
	hadSecret := false
	for _, oa := range outside {
		if oa.Kept {
			continue
		}
		if oa.HasSecret {
			hadSecret = true
			continue
		}
		if oa.State.Kind != store.SubagentStateNew {
			continue
		}
		slug, sErr := kernel.NewSlug(oa.Name)
		if sErr != nil {
			continue
		}
		text, tErr := store.OutsideSubagentText(oa)
		if tErr != nil {
			continue
		}
		if sErr := hubapi.NoSecret(slug.String()+".md", text); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		rel := store.SubagentRel(slug)
		if _, dup := toWrite[rel]; dup {
			continue
		}
		toWrite[rel] = text
		paths = append(paths, rel)
	}
	var remotePropIDs []string
	if s.state.Writer != nil {
		keepItems := snap.Catalog.Placements.Keep.Items
		storedList := store.ListSubagents(s.state.Sources.Knowledge)
		storedSet := make(map[string]bool, len(storedList))
		for _, sa := range storedList {
			storedSet[sa.Name] = true
		}
		for _, p := range s.state.Writer.Proposals.Waiting() {
			if p.Proposal.Kind != catalog.ProposalSubagent {
				continue
			}
			if storedSet[p.Proposal.Name] {
				continue
			}
			if p.Proposal.Found != "" && slices.Contains(keepItems, catalog.RemoteKeepKey(catalog.KeepSubagent, p.Machine, p.Proposal.Found)) {
				continue
			}
			slug, sErr := kernel.NewSlug(p.Proposal.Name)
			if sErr != nil {
				continue
			}
			files, dErr := p.DecodeFiles()
			if dErr != nil || len(files) == 0 {
				continue
			}
			text := string(files[0].Data)
			if sErr := hubapi.NoSecret(slug.String()+".md", text); sErr != nil {
				continue
			}
			rel := store.SubagentRel(slug)
			if _, dup := toWrite[rel]; dup {
				continue
			}
			toWrite[rel] = text
			paths = append(paths, rel)
			remotePropIDs = append(remotePropIDs, p.ID)
		}
	}
	if len(paths) == 0 && hadSecret {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Outside subagent contains a secret and cannot be imported.")
		return
	}
	if len(paths) > 0 {
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.state.Sources.Knowledge,
			Paths:   paths,
			Message: "Import subagents into Mixtape",
		}}, func() error {
			for rel, text := range toWrite {
				full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
				if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree agents dir
					return mkErr
				}
				if wErr := safefs.WriteAtomicPath(full, []byte(text), 0o644); wErr != nil {
					return wErr
				}
			}
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		for _, pid := range remotePropIDs {
			ignoreErr(s.state.Writer.Proposals.MarkDecided(pid, catalog.ProposalApproved, "Approved", nowUnix()))
		}
	}
	s.finishSave(w, r, "/subagents?done=imported")
}

func (s *Server) handleImportSubagentKeep(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(form.Get("key"))
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	outside := store.OutsideSubagents(s.state.Sources.Home, s.state.Sources.Knowledge, snap.Catalog.Placements.Keep)
	var keepEntry string
	var label string
	for i := range outside {
		if outside[i].Key == key {
			keepEntry = catalog.KeepKey(catalog.KeepSubagent, outside[i].Shown)
			label = outside[i].Name
			break
		}
	}
	if keepEntry == "" && strings.HasPrefix(key, "subagent:") && s.state.Writer != nil {
		for _, cl := range s.state.Writer.Clients.List() {
			if cl.Report == nil || strings.EqualFold(cl.Machine, s.state.HubName) {
				continue
			}
			for _, hv := range cl.Report.Harnesses {
				for _, sub := range hv.SubagentsOutside {
					rk := catalog.RemoteKeepKey(catalog.KeepSubagent, cl.Machine, sub.Shown)
					if rk == key {
						keepEntry = rk
						label = sub.Name + " on " + cl.Machine
						break
					}
				}
				if keepEntry != "" {
					break
				}
			}
			if keepEntry != "" {
				break
			}
		}
	}
	if keepEntry != "" {
		if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), "Leave subagent "+label+" outside Mixtape", func(pl *catalog.Placements) error {
			for _, existing := range pl.Keep.Items {
				if existing == keepEntry {
					return nil
				}
			}
			pl.Keep.Items = append(pl.Keep.Items, keepEntry)
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
	}
	s.finishSave(w, r, "/subagents?done=kept")
}

func (s *Server) handleImportSubagentCompare(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	unesc, uErr := url.QueryUnescape(key)
	if uErr != nil {
		unesc = ""
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	outside := store.OutsideSubagents(s.state.Sources.Home, s.state.Sources.Knowledge, snap.Catalog.Placements.Keep)
	var chosen *store.OutsideAgent
	for i := range outside {
		if outside[i].Key == key || (unesc != "" && outside[i].Key == unesc) {
			chosen = &outside[i]
			break
		}
	}
	if chosen == nil {
		s.handleNotFound(w, r)
		return
	}
	theirs, tErr := store.OutsideSubagentText(*chosen)
	if tErr != nil {
		theirs = ""
	}
	ours := ""
	if slug, sErr := kernel.NewSlug(chosen.Name); sErr == nil {
		if raw, rErr := store.ReadSubagent(s.state.Sources.Knowledge, slug); rErr == nil {
			ours = raw
		}
	}
	page := s.buildPage(r.Header, "/subagents", "Compare "+chosen.Name, snap, "global", false)
	page.BackHref = "/subagents"
	fileName := chosen.Name + ".md"
	s.renderPage(w, "compare.html", webviews.ComparePage{
		Page: page,
		V: webviews.CompareView{
			Left:  "In Mixtape",
			Right: s.shortenHome(chosen.Shown),
			Files: []webviews.CompareFileRow{{Name: fileName, State: "differs", Label: "Differs"}},
			Texts: []webviews.CompareTextBlock{{Num: "II", Name: fileName, Left: ours, Right: theirs}},
			Key:   chosen.Key,
			Take:  "/import/subagent",
			Back:  "/subagents",
		},
	})
}
