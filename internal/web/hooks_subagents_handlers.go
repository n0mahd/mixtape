package web

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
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
	case catalog.HookSessionStart:
		return "Session start"
	case catalog.HookUserPrompt:
		return "User prompt"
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

func (s *Server) hookCustomEventOptions(selected []catalog.HookEvent) []webviews.HookEventOption {
	events := catalog.AllHookEvents()
	set := make(map[catalog.HookEvent]struct{}, len(selected))
	for _, ev := range selected {
		set[ev] = struct{}{}
	}
	out := make([]webviews.HookEventOption, 0, len(events))
	for _, ev := range events {
		_, checked := set[ev]
		out = append(out, webviews.HookEventOption{
			ID:      ev.ID(),
			Label:   hookEventFormLabel(ev),
			Checked: checked,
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
		ackKey := (hubapi.AckTarget{Kind: hubapi.AckKindHook, Scope: h.Scope, Name: h.Name}).Key()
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
		harnessesLbl := webviews.HookHarnessesDefaultLabel(h.Manifest)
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
			IsCustom:      h.Manifest.IsCustom(),
			Event:         webviews.HookWhenLabel(h.Manifest),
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
		waitingHooks := dedupePendingProposals(s.state.Writer.Proposals.Waiting())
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
			HookMode:       catalog.HookModeStandard.ID(),
			Events:         s.hookEventOptions(catalog.HookPreToolUse),
			CustomEvents:   s.hookCustomEventOptions(nil),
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

const (
	hookStarterScript = "#!/bin/sh\nset -eu\n\n"
	maxImportedHooks  = 50
)

type hookImportError struct {
	secret  bool
	reflect bool
	message string
}

type hookEventSpec struct {
	event          catalog.HookEvent
	defaultMatcher string
	harnessHint    kernel.HarnessKind
	format         string
	msTimeout      bool
}

type rawImportedHook struct {
	explicitName string
	description  string
	event        catalog.HookEvent
	matcher      string
	timeout      *uint32
	harnesses    []kernel.HarnessKind
	command      string
	format       string
	notes        []string
}

type importedHook struct {
	name           string
	description    string
	event          catalog.HookEvent
	matcher        string
	timeout        *uint32
	harnesses      []kernel.HarnessKind
	run            string
	script         string
	format         string
	commandPreview string
	notes          []string
	warnings       []string
}

func parseImportEventKey(raw string) (hookEventSpec, bool) {
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "PreToolUse":
		return hookEventSpec{event: catalog.HookPreToolUse, format: "Claude Code JSON"}, true
	case "PostToolUse":
		return hookEventSpec{event: catalog.HookPostToolUse, format: "Claude Code JSON"}, true
	case "UserPromptSubmit":
		return hookEventSpec{event: catalog.HookUserPrompt, format: "Claude Code JSON"}, true
	case "SessionStart":
		return hookEventSpec{event: catalog.HookSessionStart, format: "Claude Code JSON"}, true
	case "Stop":
		return hookEventSpec{event: catalog.HookStop, format: "Claude Code JSON"}, true
	case "BeforeTool":
		return hookEventSpec{event: catalog.HookPreToolUse, format: "Hook JSON", msTimeout: true}, true
	case "AfterTool":
		return hookEventSpec{event: catalog.HookPostToolUse, format: "Hook JSON", msTimeout: true}, true
	case "BeforeAgent":
		return hookEventSpec{event: catalog.HookUserPrompt, format: "Hook JSON", msTimeout: true}, true
	case "AfterAgent":
		return hookEventSpec{event: catalog.HookStop, format: "Hook JSON", msTimeout: true}, true
	case "preToolUse":
		return hookEventSpec{event: catalog.HookPreToolUse, harnessHint: kernel.HarnessCopilot, format: "Copilot CLI JSON"}, true
	case "postToolUse":
		return hookEventSpec{event: catalog.HookPostToolUse, harnessHint: kernel.HarnessCopilot, format: "Copilot CLI JSON"}, true
	case "userPromptSubmitted":
		return hookEventSpec{event: catalog.HookUserPrompt, harnessHint: kernel.HarnessCopilot, format: "Copilot CLI JSON"}, true
	case "sessionStart":
		return hookEventSpec{event: catalog.HookSessionStart, harnessHint: kernel.HarnessCopilot, format: "Copilot CLI JSON"}, true
	case "stop":
		return hookEventSpec{event: catalog.HookStop, format: "Hook JSON"}, true
	case "pre_run_command":
		return hookEventSpec{event: catalog.HookPreToolUse, defaultMatcher: "Bash", harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	case "post_run_command":
		return hookEventSpec{event: catalog.HookPostToolUse, defaultMatcher: "Bash", harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	case "pre_write_code":
		return hookEventSpec{event: catalog.HookPreToolUse, defaultMatcher: "Write|Edit", harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	case "post_write_code":
		return hookEventSpec{event: catalog.HookPostToolUse, defaultMatcher: "Write|Edit", harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	case "pre_read_code":
		return hookEventSpec{event: catalog.HookPreToolUse, defaultMatcher: "Read", harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	case "post_read_code":
		return hookEventSpec{event: catalog.HookPostToolUse, defaultMatcher: "Read", harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	case "pre_mcp_tool_use":
		return hookEventSpec{event: catalog.HookPreToolUse, harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	case "post_mcp_tool_use":
		return hookEventSpec{event: catalog.HookPostToolUse, harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	case "pre_user_prompt", "pre_invocation", "PreInvocation":
		return hookEventSpec{event: catalog.HookUserPrompt, harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	case "post_agent_response":
		return hookEventSpec{event: catalog.HookStop, harnessHint: kernel.HarnessAntigravity, format: "Antigravity JSON"}, true
	default:
		if ev, err := catalog.ParseHookEvent(trimmed); err == nil {
			return hookEventSpec{event: ev, format: "Hook JSON"}, true
		}
		return hookEventSpec{}, false
	}
}

func slugifyHookImport(raw string) string {
	var b strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case !prevDash:
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 64 {
			break
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if _, err := kernel.NewSlug(out); err != nil {
		return ""
	}
	return out
}

func suggestHookImportSlug(explicitName, markerName string, ev catalog.HookEvent, command string) string {
	if s := slugifyHookImport(explicitName); s != "" {
		return s
	}
	if s := slugifyHookImport(markerName); s != "" {
		return s
	}
	firstLine := command
	for _, line := range strings.Split(command, "\n") {
		t := strings.TrimSpace(line)
		if t != "" && !strings.HasPrefix(t, "#") {
			firstLine = t
			break
		}
	}
	rawWords := strings.Fields(firstLine)
	words := make([]string, 0, len(rawWords))
	for _, w := range rawWords {
		words = append(words, strings.Trim(w, `"'`))
	}
	skipBins := func(stem string) bool {
		switch stem {
		case "sh", "bash", "zsh", "env", "python", "python3", "node", "exec":
			return true
		default:
			return false
		}
	}
	for _, w := range words {
		if !strings.ContainsAny(w, "/.") {
			continue
		}
		base := w
		if idx := strings.LastIndexByte(w, '/'); idx >= 0 {
			base = w[idx+1:]
		}
		stem := base
		if dot := strings.IndexByte(base, '.'); dot >= 0 {
			stem = base[:dot]
		}
		if skipBins(stem) {
			continue
		}
		if s := slugifyHookImport(stem); s != "" {
			return s
		}
	}
	if len(words) > 0 {
		if s := slugifyHookImport(words[0]); s != "" && !skipBins(s) {
			return s
		}
	}
	return ev.ID() + "-hook"
}

func oneLineHookPreview(text string, maxChars int) string {
	first := ""
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if t != "" && !strings.HasPrefix(t, "#") {
			first = t
			break
		}
	}
	if first == "" {
		for _, line := range strings.Split(text, "\n") {
			if t := strings.TrimSpace(line); t != "" {
				first = t
				break
			}
		}
	}
	var b strings.Builder
	count := 0
	for _, r := range first {
		if unicode.IsControl(r) {
			r = ' '
		}
		if count >= maxChars-1 && utf8.RuneCountInString(first) > maxChars {
			b.WriteRune('…')
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func jsonNumberU64(v any) (uint64, bool) {
	switch n := v.(type) {
	case float64:
		if n < 0 || n != float64(uint64(n)) {
			return 0, false
		}
		return uint64(n), true
	case int:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case int64:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	default:
		return 0, false
	}
}

func parseImportTimeout(handler map[string]any, msDefault bool, notes *[]string) *uint32 {
	var raw uint64
	explicitMS := false
	switch {
	case handler["timeout_ms"] != nil:
		v, ok := jsonNumberU64(handler["timeout_ms"])
		if !ok {
			return nil
		}
		raw, explicitMS = v, true
	case handler["timeoutMs"] != nil:
		v, ok := jsonNumberU64(handler["timeoutMs"])
		if !ok {
			return nil
		}
		raw, explicitMS = v, true
	case handler["timeoutSec"] != nil:
		v, ok := jsonNumberU64(handler["timeoutSec"])
		if !ok {
			return nil
		}
		raw = v
	case handler["timeout"] != nil:
		v, ok := jsonNumberU64(handler["timeout"])
		if !ok {
			return nil
		}
		raw, explicitMS = v, msDefault
	default:
		return nil
	}
	if raw == 0 {
		return nil
	}
	maxSec := uint64(store.MaxHookTimeout)
	var secs uint64
	switch {
	case explicitMS || (raw > maxSec && raw%1000 == 0):
		converted := (raw + 999) / 1000
		if converted < 1 {
			converted = 1
		}
		if converted > maxSec {
			converted = maxSec
		}
		*notes = append(*notes, fmt.Sprintf("Converted timeout from %d ms to %d s.", raw, converted))
		secs = converted
	case raw > maxSec:
		*notes = append(*notes, fmt.Sprintf("Clamped timeout to %d s (maximum allowed).", maxSec))
		secs = maxSec
	default:
		secs = raw
	}
	val := uint32(secs) // #nosec G115 -- clamped to store.MaxHookTimeout (3600)
	return &val
}

func parseImportHandlerHarnesses(obj map[string]any) []kernel.HarnessKind {
	arr, ok := obj["harnesses"].([]any)
	if !ok {
		return nil
	}
	allowed := store.HookHarnesses()
	var out []kernel.HarnessKind
	for _, item := range arr {
		s, okStr := item.(string)
		if !okStr {
			continue
		}
		hk, err := kernel.ParseHarnessKind(strings.TrimSpace(s))
		if err == nil && slices.Contains(allowed, hk) && !slices.Contains(out, hk) {
			out = append(out, hk)
		}
	}
	return out
}

func collectHookHandlersForEvent(spec hookEventSpec, outerName string, val any, out *[]rawImportedHook) {
	var items []map[string]any
	switch v := val.(type) {
	case []any:
		for _, elem := range v {
			if m, ok := elem.(map[string]any); ok {
				items = append(items, m)
			}
		}
	case map[string]any:
		items = []map[string]any{v}
	default:
		return
	}
	strField := func(m map[string]any, key string) string {
		if s, ok := m[key].(string); ok {
			return strings.TrimSpace(s)
		}
		return ""
	}
	matcherOf := func(m map[string]any) string {
		s := strField(m, "matcher")
		if s == "*" {
			return ""
		}
		return s
	}
	commandOf := func(m map[string]any) string {
		if s := strField(m, "command"); s != "" {
			return s
		}
		return strField(m, "bash")
	}
	for _, group := range items {
		groupMatcher := matcherOf(group)
		groupDesc := strField(group, "description")
		groupName := strField(group, "name")
		var handlers []map[string]any
		if arr, ok := group["hooks"].([]any); ok {
			for _, elem := range arr {
				if m, okM := elem.(map[string]any); okM {
					handlers = append(handlers, m)
				}
			}
		} else {
			handlers = []map[string]any{group}
		}
		for _, h := range handlers {
			if len(*out) >= maxImportedHooks {
				return
			}
			if typ := strField(h, "type"); typ != "" &&
				!strings.EqualFold(typ, "command") &&
				!strings.EqualFold(typ, "shell") &&
				!strings.EqualFold(typ, "bash") {
				continue
			}
			cmd := commandOf(h)
			if cmd == "" {
				continue
			}
			var notes []string
			timeout := parseImportTimeout(h, spec.msTimeout, &notes)
			rawMatcher := groupMatcher
			if rawMatcher == "" {
				rawMatcher = matcherOf(h)
			}
			if rawMatcher == "" {
				rawMatcher = spec.defaultMatcher
			}
			matcher := ""
			if spec.event.TakesMatcher() {
				matcher = rawMatcher
			}
			harnesses := parseImportHandlerHarnesses(h)
			if len(harnesses) == 0 {
				harnesses = parseImportHandlerHarnesses(group)
			}
			if len(harnesses) == 0 && spec.harnessHint != "" {
				harnesses = []kernel.HarnessKind{spec.harnessHint}
			}
			explicitName := strField(h, "name")
			if explicitName == "" {
				explicitName = groupName
			}
			if explicitName == "" && outerName != "" {
				explicitName = strings.TrimPrefix(outerName, "mixtape:")
			}
			desc := strField(h, "description")
			if desc == "" {
				desc = groupDesc
			}
			*out = append(*out, rawImportedHook{
				explicitName: explicitName,
				description:  desc,
				event:        spec.event,
				matcher:      matcher,
				timeout:      timeout,
				harnesses:    harnesses,
				command:      cmd,
				format:       spec.format,
				notes:        notes,
			})
		}
	}
}

func collectHookEventMap(m map[string]any, outerName, formatOverride string, harnessOverride kernel.HarnessKind, out *[]rawImportedHook) bool {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	matched := false
	for _, k := range keys {
		spec, ok := parseImportEventKey(k)
		if !ok {
			continue
		}
		matched = true
		if formatOverride != "" {
			spec.format = formatOverride
		}
		if harnessOverride != "" && spec.harnessHint == "" {
			spec.harnessHint = harnessOverride
		}
		collectHookHandlersForEvent(spec, outerName, m[k], out)
	}
	return matched
}

func collectHookWithDefaultEvent(val any, fallbackFormat string, out *[]rawImportedHook) {
	spec := hookEventSpec{event: catalog.HookPreToolUse, format: fallbackFormat}
	defaulted := true
	if obj, ok := val.(map[string]any); ok {
		if evStr, okEv := obj["event"].(string); okEv {
			if parsed, okP := parseImportEventKey(evStr); okP {
				spec = parsed
				defaulted = false
			}
		}
	}
	before := len(*out)
	collectHookHandlersForEvent(spec, "", val, out)
	if defaulted {
		for i := before; i < len(*out); i++ {
			(*out)[i].notes = append((*out)[i].notes, "Event wasn't named in the JSON; defaulted to Before a tool.")
		}
	}
}

func extractHooksFromJSON(val any) ([]rawImportedHook, *hookImportError) {
	var out []rawImportedHook
	switch v := val.(type) {
	case map[string]any:
		if hooksVal, ok := v["hooks"]; ok {
			if hooksMap, okM := hooksVal.(map[string]any); okM {
				if collectHookEventMap(hooksMap, "", "", "", &out) && len(out) > 0 {
					return out, nil
				}
			} else if _, okA := hooksVal.([]any); okA {
				collectHookWithDefaultEvent(v, "Hook JSON", &out)
				if len(out) > 0 {
					return out, nil
				}
			}
		}
		if collectHookEventMap(v, "", "", "", &out) && len(out) > 0 {
			return out, nil
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, hookKey := range keys {
			if innerMap, okM := v[hookKey].(map[string]any); okM {
				collectHookEventMap(innerMap, hookKey, "Antigravity JSON", kernel.HarnessAntigravity, &out)
			}
		}
		if len(out) > 0 {
			return out, nil
		}
		if v["command"] != nil || v["bash"] != nil {
			collectHookWithDefaultEvent(v, "Hook JSON", &out)
			if len(out) > 0 {
				return out, nil
			}
		}
	case []any:
		for _, elem := range v {
			collectHookWithDefaultEvent(elem, "Hook JSON", &out)
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return nil, &hookImportError{
		reflect: true,
		message: "No command hooks were found in that JSON. Paste a Claude Code, Codex, Gemini CLI, or Antigravity hooks block, or a shell command.",
	}
}

func looksLikeHookJSON(trimmed string) bool {
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return true
	}
	return (strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*")) &&
		(strings.Contains(trimmed, "{") || strings.Contains(trimmed, "["))
}

func parseHookSnippet(raw string) ([]importedHook, *hookImportError) {
	if len(raw) > store.MaxHookBytes {
		return nil, &hookImportError{
			reflect: false,
			message: fmt.Sprintf("That snippet is larger than %d KB.", store.MaxHookBytes/1024),
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, &hookImportError{
			reflect: true,
			message: "Paste a hook JSON snippet or shell command first.",
		}
	}
	if line, found := secret.FirstLine(trimmed); found {
		return nil, &hookImportError{
			secret:  true,
			reflect: false,
			message: fmt.Sprintf("Line %d looks like a key, token or password; secrets never go in git. Replace it with an environment variable such as \"$MY_TOKEN\" before importing.", line),
		}
	}
	if strings.ContainsRune(trimmed, 0) {
		return nil, &hookImportError{
			reflect: false,
			message: "The pasted snippet holds a NUL character; paste plain text.",
		}
	}

	var rawItems []rawImportedHook
	if looksLikeHookJSON(trimmed) {
		stripped := harness.StripJSONC(trimmed)
		var parsed any
		if err := json.Unmarshal([]byte(stripped), &parsed); err != nil {
			return nil, &hookImportError{
				reflect: true,
				message: "That looks like JSON, but it isn't valid JSON. Check brackets, quotes and commas.",
			}
		}
		var exErr *hookImportError
		rawItems, exErr = extractHooksFromJSON(parsed)
		if exErr != nil {
			return nil, exErr
		}
	} else {
		fmtLabel := "Shell command"
		if strings.HasPrefix(trimmed, "#!") {
			fmtLabel = "Shell script"
		}
		rawItems = []rawImportedHook{{
			event:   catalog.HookPreToolUse,
			command: trimmed,
			format:  fmtLabel,
			notes:   []string{"Defaulted event to Before a tool — pick when it should run below."},
		}}
	}

	usedNames := make(map[string]bool)
	out := make([]importedHook, 0, len(rawItems))
	for _, item := range rawItems {
		cleanCmd := strings.TrimSpace(strings.ReplaceAll(item.command, "\r\n", "\n"))
		markerSlug, _ := harness.HookManagedName(cleanCmd)
		script := cleanCmd + "\n"
		if !strings.HasPrefix(cleanCmd, "#!") {
			script = "#!/bin/sh\n" + cleanCmd + "\n"
		}
		baseName := suggestHookImportSlug(item.explicitName, markerSlug, item.event, cleanCmd)
		name := baseName
		for n := 2; usedNames[name]; n++ {
			suffix := fmt.Sprintf("-%d", n)
			prefix := baseName
			if len(prefix) > 64-len(suffix) {
				prefix = strings.TrimRight(prefix[:64-len(suffix)], "-")
			}
			name = prefix + suffix
		}
		usedNames[name] = true
		cmdPreview := oneLineHookPreview(cleanCmd, 72)
		desc := strings.TrimSpace(item.description)
		if desc == "" {
			if item.matcher != "" {
				desc = fmt.Sprintf("Run %s (%s)", name, item.matcher)
			} else {
				desc = fmt.Sprintf("Imported %s hook (%s)", strings.ToLower(item.event.Label()), name)
			}
		}
		var matcherPtr *string
		if item.matcher != "" && item.event.TakesMatcher() {
			m := item.matcher
			matcherPtr = &m
		}
		fields := store.HookFields{
			Description: desc,
			Event:       item.event,
			Matcher:     matcherPtr,
			Run:         store.HookScriptName,
			Timeout:     item.timeout,
			Harnesses:   item.harnesses,
			Enabled:     true,
		}
		manifestText, mErr := store.HookManifestText(fields)
		if mErr != nil {
			return nil, &hookImportError{reflect: true, message: mErr.Error()}
		}
		if sErr := store.CheckHookScript(script); sErr != nil {
			return nil, &hookImportError{reflect: true, message: sErr.Error()}
		}
		if sErr := hubapi.NoSecret("hook.toml", manifestText); sErr != nil {
			return nil, &hookImportError{secret: true, reflect: false, message: sErr.Error()}
		}
		if sErr := hubapi.NoSecret(store.HookScriptName, script); sErr != nil {
			return nil, &hookImportError{secret: true, reflect: false, message: sErr.Error()}
		}
		var warnings []string
		for _, fl := range scan.Scan(script, scan.FormatOf(store.HookScriptName)) {
			warnings = append(warnings, fmt.Sprintf("Line %d: %s — %s", fl.Line, fl.Label, fl.Reason))
		}
		for _, fl := range scan.Scan(manifestText, scan.FormatOf(store.HookManifestName)) {
			line := fmt.Sprintf("Hook config line %d: %s — %s", fl.Line, fl.Label, fl.Reason)
			if !slices.Contains(warnings, line) {
				warnings = append(warnings, line)
			}
		}
		out = append(out, importedHook{
			name:           name,
			description:    desc,
			event:          item.event,
			matcher:        item.matcher,
			timeout:        item.timeout,
			harnesses:      item.harnesses,
			run:            store.HookScriptName,
			script:         script,
			format:         item.format,
			commandPreview: cmdPreview,
			notes:          item.notes,
			warnings:       warnings,
		})
	}
	return out, nil
}

func (s *Server) handleHookImportSnippet(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	snippet := form.Get("snippet")
	pick := 0
	if rawPick := strings.TrimSpace(form.Get("pick")); rawPick != "" {
		if n, err := strconv.Atoi(rawPick); err == nil && n >= 0 {
			pick = n
		}
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/hooks", "New hook", frame)
	page.BackHref = "/hooks"
	f := webviews.HookForm{
		New:            true,
		Action:         "/hooks/new",
		Enabled:        true,
		Run:            "run.sh",
		HookMode:       catalog.HookModeStandard.ID(),
		Events:         s.hookEventOptions(catalog.HookPreToolUse),
		CustomEvents:   s.hookCustomEventOptions(nil),
		MaxDescription: 200,
		MaxTimeout:     store.MaxHookTimeout,
		Mode:           "all",
		Agents:         s.hookAgentChoices(nil),
	}
	hooks, parseErr := parseHookSnippet(snippet)
	if parseErr != nil {
		f.Import.Open = true
		if parseErr.reflect && !parseErr.secret && len(snippet) <= store.MaxHookBytes && !strings.ContainsRune(snippet, 0) {
			f.Import.Snippet = snippet
		}
		f.Import.Error = parseErr.message
		s.renderPageStatus(w, http.StatusConflict, "hook_form.html", webviews.HookFormPage{
			Page:       page,
			F:          f,
			SendOnSave: page.Sync != nil && page.Sync.On(),
		})
		return
	}
	idx := pick
	if idx >= len(hooks) {
		idx = len(hooks) - 1
	}
	total := len(hooks)
	chosen := hooks[idx]
	f.Name = chosen.name
	f.Description = chosen.description
	f.Events = s.hookEventOptions(chosen.event)
	f.Matcher = chosen.matcher
	f.Run = chosen.run
	if chosen.timeout != nil {
		f.Timeout = strconv.FormatUint(uint64(*chosen.timeout), 10)
	}
	if len(chosen.harnesses) > 0 {
		f.Mode = "only"
		f.Agents = s.hookAgentChoices(chosen.harnesses)
	}
	f.Script = chosen.script
	f.Import.Snippet = snippet
	f.Import.Open = total > 1
	summary := fmt.Sprintf("Loaded %s into the form — no secrets found. Review below and click Create.", chosen.name)
	if total > 1 {
		summary = fmt.Sprintf("Loaded hook %d of %d (%s) — no secrets found. Review below and click Create.", idx+1, total, chosen.name)
	}
	f.Import.Banner = &webviews.HookImportBanner{
		Format:   chosen.format,
		Summary:  summary,
		Notes:    chosen.notes,
		Warnings: chosen.warnings,
	}
	if total > 1 {
		choices := make([]webviews.HookImportChoice, 0, total)
		for i, h := range hooks {
			choices = append(choices, webviews.HookImportChoice{
				Index:          i,
				Name:           h.name,
				EventLabel:     hookEventFormLabel(h.event),
				Matcher:        h.matcher,
				CommandPreview: h.commandPreview,
				HasWarnings:    len(h.warnings) > 0,
				Selected:       i == idx,
			})
		}
		f.Import.Choices = choices
	}
	s.renderPage(w, "hook_form.html", webviews.HookFormPage{
		Page:       page,
		F:          f,
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleHookEditForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	scopeStr := r.PathValue("scope")
	if scopeStr != "global" {
		s.handleNotFound(w, r)
		return
	}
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
	replacesStr := ""
	if loaded.Manifest.Replaces != nil {
		replacesStr = *loaded.Manifest.Replaces
	}
	scriptText := loaded.Script
	if loaded.ScriptMissing {
		scriptText = hookStarterScript
	}
	stdEvent := loaded.Manifest.Event
	if stdEvent == "" {
		stdEvent = catalog.HookPreToolUse
	}
	s.renderPage(w, "hook_form.html", webviews.HookFormPage{
		Page: page,
		F: webviews.HookForm{
			New:            false,
			Action:         fmt.Sprintf("/hooks/%s/%s/edit", scopeStr, slug.String()),
			Base:           loaded.Base,
			Name:           slug.String(),
			Description:    loaded.Manifest.Description,
			MaxDescription: 200,
			Enabled:        loaded.Manifest.Enabled,
			HookMode:       loaded.Manifest.EffectiveMode().ID(),
			Events:         s.hookEventOptions(stdEvent),
			CustomEvents:   s.hookCustomEventOptions(loaded.Manifest.Events),
			Matcher:        matcherStr,
			Timeout:        timeoutStr,
			MaxTimeout:     store.MaxHookTimeout,
			Mode:           mode,
			Agents:         s.hookAgentChoices(loaded.Manifest.Harnesses),
			Machines:       strings.Join(loaded.Manifest.Machines, ", "),
			Replaces:       replacesStr,
			Run:            loaded.Manifest.Run,
			Script:         scriptText,
		},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleHookSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if r.PathValue("scope") != "global" {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Hook not found.")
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
	var existing *store.LoadedHook
	if !isNew {
		loaded, rErr := store.ReadHook(s.state.Sources.Knowledge, slug)
		if rErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, rErr.Error())
			return
		}
		existing = &loaded
	}

	var problems []string
	hookMode := catalog.HookModeStandard
	if rawHookMode := strings.TrimSpace(get("hook_mode")); rawHookMode != "" {
		parsedHM, hmErr := catalog.ParseHookMode(rawHookMode)
		if hmErr != nil {
			problems = append(problems, "Pick Standard or Custom (code) mode.")
		} else {
			hookMode = parsedHM
		}
	}

	var ev catalog.HookEvent
	var customEvents []catalog.HookEvent
	var matcherPtr *string
	matcherRaw := strings.TrimSpace(get("matcher"))
	matcherErr := false

	if hookMode == catalog.HookModeCustom {
		ev = catalog.HookPreToolUse
		if parsedStd, okStd := catalog.ParseHookEvent(get("event")); okStd == nil {
			ev = parsedStd
		}
		seenEv := make(map[catalog.HookEvent]struct{}, len(form["events"]))
		for _, rawEv := range form["events"] {
			parsedEv, pErr := catalog.ParseHookEvent(strings.TrimSpace(rawEv))
			if pErr != nil {
				problems = append(problems, fmt.Sprintf("Unknown event %q.", rawEv))
				continue
			}
			if _, dup := seenEv[parsedEv]; !dup {
				seenEv[parsedEv] = struct{}{}
				customEvents = append(customEvents, parsedEv)
			}
		}
		hasToolEvent := false
		for _, ce := range customEvents {
			if ce.TakesMatcher() {
				hasToolEvent = true
				break
			}
		}
		if matcherRaw != "" {
			if !hasToolEvent {
				matcherErr = true
				problems = append(problems, "A matcher only applies when a custom hook includes a tool event (before or after a tool runs).")
			} else {
				m := matcherRaw
				matcherPtr = &m
			}
		}
	} else {
		var evErr error
		ev, evErr = catalog.ParseHookEvent(get("event"))
		if evErr != nil {
			ev = catalog.HookPreToolUse
			problems = append(problems, "Pick when the hook runs.")
		}
		if matcherRaw != "" && ev.TakesMatcher() {
			m := matcherRaw
			matcherPtr = &m
		}
	}

	var timeoutPtr *uint32
	if rawT := strings.TrimSpace(get("timeout")); rawT != "" {
		n, err := strconv.ParseUint(rawT, 10, 32)
		if err != nil || n == 0 || n > uint64(store.MaxHookTimeout) {
			problems = append(problems, fmt.Sprintf("The timeout is a whole number of seconds, from 1 to %d.", store.MaxHookTimeout))
		} else {
			v := uint32(n)
			timeoutPtr = &v
		}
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
		if len(chosenHarnesses) == 0 {
			problems = append(problems, "Pick at least one agent, or choose Every agent.")
		}
	}
	runFile := strings.TrimSpace(get("run"))
	if !isNew && existing != nil {
		runFile = existing.Manifest.Run
	}
	if runFile == "" {
		runFile = "run.sh"
	}
	defaultEnabled := true
	if !isNew && existing != nil {
		defaultEnabled = existing.Manifest.Enabled
	}
	enabled := defaultEnabled
	if get("has_enabled") == "1" {
		enVal := get("enabled")
		enabled = enVal == "1" || enVal == "on" || enVal == "true"
	} else if isNew && get("enabled") != "" {
		enVal := get("enabled")
		enabled = enVal == "1" || enVal == "on" || enVal == "true"
	}
	var carriedMachines []string
	var carriedReplaces *string
	if !isNew && existing != nil {
		carriedMachines = slices.Clone(existing.Manifest.Machines)
		if hookMode != catalog.HookModeCustom {
			carriedReplaces = existing.Manifest.Replaces
		}
	}
	fields := store.HookFields{
		Description: strings.TrimSpace(get("description")),
		Mode:        hookMode,
		Matcher:     matcherPtr,
		Timeout:     timeoutPtr,
		Harnesses:   chosenHarnesses,
		Machines:    carriedMachines,
		Replaces:    carriedReplaces,
		Run:         runFile,
		Enabled:     enabled,
	}
	if hookMode == catalog.HookModeCustom {
		fields.Events = customEvents
	} else {
		fields.Event = ev
	}
	manifestText, mErr := store.HookManifestText(fields)
	script := strings.ReplaceAll(get("script"), "\r\n", "\n")
	capitalizeFirst := func(str string) string {
		if str == "" {
			return str
		}
		return strings.ToUpper(str[:1]) + str[1:]
	}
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
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, capitalizeFirst(sErr.Error()))
		return
	}
	if sErr := hubapi.NoSecret("the script", script); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, capitalizeFirst(sErr.Error()))
		return
	}
	if sErr := hubapi.NoSecret("the description", fields.Description); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, capitalizeFirst(sErr.Error()))
		return
	}
	if sErr := hubapi.NoSecret("the matcher", strings.TrimSpace(get("matcher"))); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, capitalizeFirst(sErr.Error()))
		return
	}
	if isNew {
		if sErr := hubapi.NoSecret("the hook name", strings.TrimSpace(get("name"))); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, capitalizeFirst(sErr.Error()))
			return
		}
	}

	var folderRel, folderFull, hookExistsMsg string
	if slug.String() != "" {
		folderRel = store.HookFolderRel(slug)
		folderFull = filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(folderRel))
		hookExistsMsg = fmt.Sprintf("A hook named %s already exists in Mixtape.", slug.String())
		if isNew {
			if _, stErr := os.Lstat(folderFull); stErr == nil || !os.IsNotExist(stErr) {
				problems = append(problems, hookExistsMsg)
			}
		}
	}

	reqBase := strings.TrimSpace(get("base"))
	if !isNew && existing != nil && get("intent") != "preview" && len(problems) == 0 {
		if reqBase != existing.Base {
			problems = append(problems, fmt.Sprintf("hooks/%s changed since you opened it. Copy what you need and reload.", slug.String()))
		}
	}

	renderHookForm := func(status int, errLine string, prev *webviews.HookFormPreview) {
		frame := s.frameOrEmpty()
		action := "/hooks/new"
		title := "New hook"
		nameVal := strings.TrimSpace(get("name"))
		if !isNew {
			action = fmt.Sprintf("/hooks/global/%s/edit", slug.String())
			title = "Edit " + slug.String()
			nameVal = slug.String()
		}
		page := s.buildFramePage(r.Header, "/hooks", title, frame)
		page.BackHref = "/hooks"
		replacesStr := ""
		if carriedReplaces != nil {
			replacesStr = *carriedReplaces
		}
		s.renderPageStatus(w, status, "hook_form.html", webviews.HookFormPage{
			Page: page,
			F: webviews.HookForm{
				New:            isNew,
				Action:         action,
				Base:           reqBase,
				Name:           nameVal,
				Description:    fields.Description,
				MaxDescription: 200,
				Enabled:        fields.Enabled,
				HookMode:       hookMode.ID(),
				Events:         s.hookEventOptions(ev),
				CustomEvents:   s.hookCustomEventOptions(customEvents),
				Matcher:        matcherRaw,
				MatcherError:   matcherErr,
				Timeout:        strings.TrimSpace(get("timeout")),
				MaxTimeout:     store.MaxHookTimeout,
				Mode:           mode,
				Agents:         s.hookAgentChoices(chosenHarnesses),
				Machines:       strings.Join(carriedMachines, ", "),
				Replaces:       replacesStr,
				Run:            runFile,
				Script:         script,
				Error:          errLine,
				Preview:        prev,
			},
			SendOnSave: page.Sync != nil && page.Sync.On(),
		})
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
		if get("intent") == "preview" {
			renderHookForm(http.StatusOK, "", &webviews.HookFormPreview{
				Problems: problems,
				Manifest: manifestText,
			})
			return
		}
		renderHookForm(http.StatusConflict, firstProblem, nil)
		return
	}

	manifestRel := folderRel + "/hook.toml"
	scriptRel := folderRel + "/" + runFile
	actionWord := "Edit"
	if isNew {
		actionWord = "Create"
	}
	var conflictMsg string
	if _, cErr := hubapi.CommitChange(s.state, r.Header, get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{manifestRel, scriptRel},
		Message: fmt.Sprintf("%s hook %s in Mixtape", actionWord, slug.String()),
	}}, func() error {
		if isNew {
			if _, stErr := os.Lstat(folderFull); stErr == nil || !os.IsNotExist(stErr) {
				conflictMsg = hookExistsMsg
				return errors.New("hook already exists")
			}
		} else {
			nowLoaded, rErr := store.ReadHook(s.state.Sources.Knowledge, slug)
			if rErr != nil {
				conflictMsg = rErr.Error()
				return rErr
			}
			if nowLoaded.Base != reqBase || nowLoaded.Manifest.Run != runFile {
				conflictMsg = fmt.Sprintf("hooks/%s changed since you opened it. Copy what you need and reload.", slug.String())
				return errors.New("hook changed since open")
			}
		}
		if mkErr := os.MkdirAll(folderFull, 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree hook folder constrained by validated kernel.Slug
			return mkErr
		}
		if wErr := safefs.WriteAtomicPath(filepath.Join(folderFull, "hook.toml"), []byte(manifestText), 0o644); wErr != nil {
			return wErr
		}
		return safefs.WriteAtomicPath(filepath.Join(folderFull, runFile), []byte(script), 0o755)
	}); cErr != nil {
		if conflictMsg != "" {
			if wantsJSON(r.Header) {
				writeJSONError(w, http.StatusConflict, conflictMsg)
				return
			}
			renderHookForm(http.StatusConflict, conflictMsg, nil)
			return
		}
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/hooks#hook-global-"+slug.String())
}

func (s *Server) resolveHookRepoScope(scope string) (catalog.RepoKind, string, string, string) {
	if scope == "global" {
		for _, p := range s.state.Sources.Projects {
			if p.Name.String() == "global" {
				return nil, "", "", "A project is named global, so Mixtape can't tell which hook this is; edit it by hand."
			}
		}
		return catalog.RepoKnowledge{}, s.state.Sources.Knowledge, store.HooksDir, ""
	}
	for _, p := range s.state.Sources.Projects {
		if p.Name.String() == scope {
			return catalog.RepoProject{Slug: p.Name}, p.Root, store.ProjectHooksDir, ""
		}
	}
	return nil, "", "", "That isn't a project Mixtape knows."
}

func (s *Server) handleHookSetEnabled(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	scope := r.PathValue("scope")
	slug, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Hook not found.")
		return
	}
	var enabled bool
	switch strings.TrimSpace(form.Get("on")) {
	case "1", "true", "on":
		enabled = true
	case "0", "false", "off":
		enabled = false
	default:
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Choose on or off for this hook.")
		return
	}
	repoKind, repoRoot, hooksDir, scopeErrMsg := s.resolveHookRepoScope(scope)
	if scopeErrMsg != "" {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, scopeErrMsg)
		return
	}
	loaded, rErr := store.ReadHookIn(repoRoot, hooksDir, slug)
	if rErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, rErr.Error())
		return
	}
	next := strings.TrimSpace(form.Get("back"))
	if next == "" {
		next = fmt.Sprintf("/hooks#hook-%s-%s", scope, slug.String())
	} else {
		next = webauth.SafeNext(next)
	}
	if loaded.Manifest.Enabled == enabled {
		s.finishSave(w, r, next)
		return
	}
	fields := store.HookFieldsOf(loaded.Manifest)
	fields.Enabled = enabled
	manifestText, mErr := store.HookManifestText(fields)
	if mErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, mErr.Error())
		return
	}
	manifestRel := store.HookFolderRelIn(hooksDir, slug) + "/hook.toml"
	full := filepath.Join(repoRoot, filepath.FromSlash(manifestRel))
	verb := "Pause"
	if enabled {
		verb = "Enable"
	}
	msg := fmt.Sprintf("%s hook %s in Mixtape", verb, slug.String())
	if scope != "global" {
		msg = fmt.Sprintf("%s hook %s in %s", verb, slug.String(), scope)
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    repoRoot,
		Paths:   []string{manifestRel},
		Message: msg,
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(manifestText), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, next)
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
	if chosen == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Outside hook not found.")
		return
	}
	allowToolVal := strings.TrimSpace(form.Get("allow_tool"))
	allowTool := allowToolVal == "1" || allowToolVal == "true" || allowToolVal == "on"
	blocked := chosen.Blocked()
	if allowTool {
		blocked = chosen.HardBlocked()
	}
	if blocked != "" {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, blocked+"; Mixtape doesn't bring it in.")
		return
	}
	if chosen.MixtapeEvent == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That hook event isn't supported by Mixtape.")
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
	for _, h := range snap.Catalog.Hooks {
		if h.Scope.IsGlobal() && h.Name == slug {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("Mixtape has a hook called %s already; pick another name.", slug.String()))
			return
		}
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
		_, isTool := oh.ToolOwner()
		if oh.Kept || isTool || oh.MixtapeEvent == nil || existingReplaces[oh.Command] || slices.Contains(keepItems, kKey) || (oh.Key != "" && slices.Contains(keepItems, oh.Key)) {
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
		waitingSubs := dedupePendingProposals(s.state.Writer.Proposals.Waiting())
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
