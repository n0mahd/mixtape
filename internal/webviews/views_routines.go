package webviews

import (
	"cmp"
	"fmt"
	"html/template"
	"net/url"
	"slices"
	"strings"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// WebhookBackupNotice is the calm muted copy shown for webhook-triggered routines.
const WebhookBackupNotice = "Webhook trigger — tokens and signing secrets are never backed up."

// GateBackupNotice explains that backed-up gate.sh copies are strictly non-executable.
const GateBackupNotice = "Stored read-only as 0644. Mixtape never executes backed-up gate scripts."

// RoutineSyncBadge describes the live sync status badge & LED for a routine.
type RoutineSyncBadge struct {
	State  string // "synced" | "drift" | "conflict" | "removed" | "error" | "pending"
	LED    string // "live" | "locked" | "conflict" | "offline"
	Label  string // "Synced" | "Drift" | "Conflict" | "Removed" | "Error" | "Pending"
	Detail string
}

// RoutineFilterPill is one selectable scope/source filter pill on /routines.
type RoutineFilterPill struct {
	Label  string
	Href   string
	Active bool
	Count  int
}

// RoutineRow is one global/machine routine row on /routines.
type RoutineRow struct {
	Slug              string
	Title             string
	Source            string
	SourceID          string
	Machine           string
	Project           string
	ScheduleText      string
	Enabled           bool
	HasGateScript     bool
	HasWebhookTrigger bool
	WebhookNote       string
	Sync              RoutineSyncBadge
	LastSyncText      string
	ErrorText         string
	Risk              Risk
	FlagCount         int
	Href              string
	Icon              template.HTML
}

// AgentRoutineRow is one agent-scoped routine row (workspaces/<agent>/routines/*.md) on /routines.
type AgentRoutineRow struct {
	Slug       string
	AgentSlug  string
	AgentName  string
	Provider   string
	ProviderID string
	ScopeLabel string
	RelPath    string
	SizeLabel  string
	Sync       RoutineSyncBadge
	Risk       Risk
	FlagCount  int
	Href       string
	Icon       template.HTML
}

// RoutinesListView is the view model body for routines.html.
type RoutinesListView struct {
	T3BackupEnabled bool
	Filters         []RoutineFilterPill
	ActiveFilter    string
	GlobalRows      []RoutineRow
	AgentRows       []AgentRoutineRow
	TotalCount      int
	ShownCount      int
	GlobalCount     int
	AgentCount      int
	AttentionCount  int
	CLISnippet      string
	Icon            template.HTML
	AgentIcon       template.HTML
}

// RoutinesPage is the full-page view model for routines.html.
type RoutinesPage struct {
	Page Page
	V    RoutinesListView
}

// RoutineDetailView is the view model body for routine_detail.html.
type RoutineDetailView struct {
	Slug              string
	Title             string
	Source            string
	SourceID          string
	Machine           string
	Project           string
	ExternalID        string
	ScheduleText      string
	ScheduleType      string
	Timezone          string
	Enabled           bool
	ExecutionSummary  string
	WorkspaceSummary  string
	ModelSummary      string
	CreatedBy         string
	CreationSource    string
	HasWebhookTrigger bool
	WebhookNote       string
	Sync              RoutineSyncBadge
	LastSyncText      string
	RemoteRev         string
	ErrorText         string
	DriftNotice       string
	ConflictNotice    string
	RemovedNotice     string
	ConfigWithheld    bool
	PromptHTML        template.HTML
	PromptPath        string
	PromptSize        string
	PromptRisk        Risk
	PromptWithheld    bool
	HasGateScript     bool
	GateContent       string
	GatePath          string
	GateSize          string
	GateRisk          Risk
	GateWithheld      bool
	GateOpenByDefault bool
	GateNonExecNotice string
	TotalFlags        int
	RemoveAction      string
	CLISnippet        string
	Icon              template.HTML
}

// RoutineDetailPage is the full-page view model for routine_detail.html.
type RoutineDetailPage struct {
	Page Page
	V    RoutineDetailView
}

// FormatRoutineSchedule formats a ScheduleSpec into concise, human-readable text
// (e.g., "Every 30m", "Mon/Wed/Fri at 09:00", "One-time", "Webhook trigger").
func FormatRoutineSchedule(spec coreroutines.ScheduleSpec) string {
	switch spec.Type {
	case coreroutines.ScheduleInterval:
		if spec.EveryMS <= 0 {
			return "Interval"
		}
		return formatIntervalMS(spec.EveryMS)
	case coreroutines.ScheduleFixedTime:
		days := formatWeekdays(spec.Weekdays)
		if spec.TimeOfDay != "" {
			return days + " at " + spec.TimeOfDay
		}
		return days
	case coreroutines.ScheduleOnce:
		if spec.RunAt != "" {
			return "One-time · " + spec.RunAt
		}
		return "One-time"
	case coreroutines.ScheduleCron:
		if spec.Cron != "" {
			return "Cron · " + spec.Cron
		}
		return "Cron"
	case coreroutines.ScheduleWebhook:
		return "Webhook trigger"
	case coreroutines.ScheduleEvent:
		if spec.Event != "" {
			return "Event · " + spec.Event
		}
		return "Event trigger"
	default:
		if spec.Type != "" {
			return spec.Type.DisplayName()
		}
		return "Scheduled"
	}
}

func formatIntervalMS(ms int64) string {
	const (
		sec  = int64(1000)
		min  = 60 * sec
		hour = 60 * min
		day  = 24 * hour
	)
	switch {
	case ms%day == 0:
		return fmt.Sprintf("Every %dd", ms/day)
	case ms%hour == 0:
		return fmt.Sprintf("Every %dh", ms/hour)
	case ms > hour && ms%min == 0:
		return fmt.Sprintf("Every %dh %dm", ms/hour, (ms%hour)/min)
	case ms%min == 0:
		return fmt.Sprintf("Every %dm", ms/min)
	case ms%sec == 0:
		return fmt.Sprintf("Every %ds", ms/sec)
	default:
		return fmt.Sprintf("Every %dms", ms)
	}
}

func formatWeekdays(days []int) string {
	if len(days) == 0 {
		return "Daily"
	}
	present := [7]bool{} // 0=Mon .. 5=Sat, 6=Sun
	count := 0
	for _, d := range days {
		var idx int
		switch d {
		case 1:
			idx = 0
		case 2:
			idx = 1
		case 3:
			idx = 2
		case 4:
			idx = 3
		case 5:
			idx = 4
		case 6:
			idx = 5
		case 0, 7:
			idx = 6
		default:
			continue
		}
		if !present[idx] {
			present[idx] = true
			count++
		}
	}
	if count == 0 || count == 7 {
		return "Daily"
	}
	names := [7]string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}
	out := make([]string, 0, count)
	for i, on := range present {
		if on {
			out = append(out, names[i])
		}
	}
	return strings.Join(out, "/")
}

// FormatRoutineExecution formats ExecutionSpec for the metadata grid.
func FormatRoutineExecution(ex coreroutines.ExecutionSpec) string {
	if ex.IsZero() {
		return ""
	}
	var parts []string
	if ex.RuntimeMode != "" {
		parts = append(parts, ex.RuntimeMode)
	}
	if ex.InteractionMode != "" {
		parts = append(parts, ex.InteractionMode)
	}
	if ex.ThreadMode != "" {
		parts = append(parts, ex.ThreadMode)
	}
	if ex.SendMode != "" {
		parts = append(parts, ex.SendMode)
	}
	return strings.Join(parts, " · ")
}

// FormatRoutineWorkspaceStrategy formats WorkspaceStrategySpec for the metadata grid.
func FormatRoutineWorkspaceStrategy(ws coreroutines.WorkspaceStrategySpec) string {
	if ws.IsZero() {
		return ""
	}
	var parts []string
	if ws.Type != "" {
		parts = append(parts, ws.Type)
	}
	if ws.BaseRef != "" {
		parts = append(parts, "base: "+ws.BaseRef)
	}
	if ws.StartFromOrigin {
		parts = append(parts, "from origin")
	}
	return strings.Join(parts, " · ")
}

// FormatRoutineModel formats ModelSpec for the metadata grid.
func FormatRoutineModel(m coreroutines.ModelSpec) string {
	if m.IsZero() {
		return ""
	}
	head := ""
	switch {
	case m.Provider != "" && m.Model != "":
		head = m.Provider + " / " + m.Model
	case m.Model != "":
		head = m.Model
	case m.Provider != "":
		head = m.Provider
	}
	var extras []string
	if m.ReasoningEffort != "" {
		extras = append(extras, "reasoning: "+m.ReasoningEffort)
	}
	if m.FastMode != nil && *m.FastMode {
		extras = append(extras, "fast mode")
	}
	if head == "" {
		return strings.Join(extras, ", ")
	}
	if len(extras) == 0 {
		return head
	}
	return head + " (" + strings.Join(extras, ", ") + ")"
}

// RoutineSyncBadgeOf computes the live Sync badge, relative last-sync text,
// sanitized error text, and optional status notices for a global routine.
func RoutineSyncBadgeOf(
	rv *coreroutines.RoutineView,
	st *coreroutines.SyncState,
	relTimeFn func(uint64) string,
) (badge RoutineSyncBadge, lastTxt, errTxt, driftNote, conflictNote, removedNote, remoteRev string) {
	if rv == nil {
		return RoutineSyncBadge{State: "synced", LED: "live", Label: "Synced", Detail: "Backed up in git"}, "Backed up in git", "", "", "", "", ""
	}

	formatTS := func(ts int64) string {
		if ts <= 0 {
			return ""
		}
		if relTimeFn != nil {
			return relTimeFn(uint64(ts)) // #nosec G115 -- checked > 0
		}
		return FormatDay(uint64(ts)) // #nosec G115 -- checked > 0
	}

	var entry coreroutines.RoutineSyncEntry
	hasEntry := false
	if st != nil {
		if e, ok := st.Routines[rv.Config.Slug]; ok {
			entry = e
			hasEntry = true
			remoteRev = e.RemoteRev
		}
	}

	switch {
	case hasEntry && entry.LastSyncedAt > 0:
		lastTxt = formatTS(entry.LastSyncedAt)
	case st != nil && st.LastSyncAt > 0:
		lastTxt = formatTS(st.LastSyncAt)
	default:
		lastTxt = "Backed up in git"
	}

	// 1. Explicit per-routine conflict takes top priority.
	if st != nil {
		for _, cf := range st.Conflicts {
			if cf.Slug != rv.Config.Slug {
				continue
			}
			reason := SanitizeAgentError(cf.Reason)
			if reason == "" {
				reason = "Both local backup and remote routine changed since last sync; local backup preserved."
			}
			return RoutineSyncBadge{
				State:  "conflict",
				LED:    "conflict",
				Label:  "Conflict",
				Detail: reason,
			}, lastTxt, "", "", reason, "", remoteRev
		}
	}

	// 2. Source-level sync error.
	if st != nil && strings.TrimSpace(st.LastError) != "" {
		cleanErr := SanitizeAgentError(st.LastError)
		return RoutineSyncBadge{
			State:  "error",
			LED:    "conflict",
			Label:  "Error",
			Detail: cleanErr,
		}, lastTxt, cleanErr, "", "", "", remoteRev
	}

	// 3. Remote removed (local backup kept intact in git).
	if hasEntry && entry.RemoteRemoved {
		note := "This routine was removed on its source machine. Mixtape preserved its backup in git."
		return RoutineSyncBadge{
			State:  "removed",
			LED:    "offline",
			Label:  "Removed",
			Detail: "Removed upstream",
		}, lastTxt, "", "", "", note, remoteRev
	}

	// 4. Local drift (hand-edited in git since last synced baseline).
	if hasEntry {
		baseCombined := entry.EffectiveBaseCombinedSHA()
		if baseCombined != "" {
			promptSHA := ""
			if rv.Prompt != nil {
				promptSHA = rv.Prompt.SHA256
			}
			gateSHA := ""
			if rv.GateScript != nil {
				gateSHA = rv.GateScript.SHA256
			}
			localCombined := coreroutines.CombinedRoutineSHA256(rv.ConfigSHA256, promptSHA, gateSHA)
			if localCombined != baseCombined {
				note := "Local backup files were edited in git since the last sync. Backup mode preserves your local copy without overwriting it."
				return RoutineSyncBadge{
					State:  "drift",
					LED:    "locked",
					Label:  "Drift",
					Detail: "Local edits preserved",
				}, lastTxt, "", note, "", "", remoteRev
			}
		}
	}

	// 5. Healthy synced backup.
	return RoutineSyncBadge{
		State:  "synced",
		LED:    "live",
		Label:  "Synced",
		Detail: lastTxt,
	}, lastTxt, "", "", "", "", remoteRev
}

// RoutineCLISnippet builds the Advanced / CLI snippet tucked into a collapsible
// disclosure on /routines.
func RoutineCLISnippet() string {
	return "mxtp routines sync\n\n# Optional per-machine override in ~/.config/mixtape/client.toml:\n[routines]\nt3_backup = true\n# t3_userdata_dir = \"~/.t3/userdata\"\n# interval_secs = 300"
}

// RoutineDetailCLISnippet builds the Advanced / CLI snippet for a routine detail page.
func RoutineDetailCLISnippet(slug string) string {
	if slug == "" {
		slug = "my-routine"
	}
	return fmt.Sprintf("mxtp routines show %s\nmxtp routines sync", slug)
}

// FindRoutineBySlug returns a copy of the RoutineView matching slug, if present.
func FindRoutineBySlug(routines []coreroutines.RoutineView, slug kernel.Slug) (*coreroutines.RoutineView, bool) {
	for i := range routines {
		if routines[i].Config.Slug == slug {
			cp := routines[i]
			return &cp, true
		}
	}
	return nil, false
}

// LookupRoutineSyncState finds the matching SyncState for a routine view from a
// list of persisted routine sync states.
func LookupRoutineSyncState(states []coreroutines.SyncState, rv *coreroutines.RoutineView) *coreroutines.SyncState {
	if rv == nil || len(states) == 0 {
		return nil
	}
	for i := range states {
		st := &states[i]
		if _, ok := st.Routines[rv.Config.Slug]; ok {
			cp := *st
			return &cp
		}
		for _, cf := range st.Conflicts {
			if cf.Slug == rv.Config.Slug {
				cp := *st
				return &cp
			}
		}
	}
	// Fall back to matching by source + machine when a source errored before recording the slug.
	for i := range states {
		st := &states[i]
		if st.Source == rv.Config.Source &&
			rv.Config.Machine != "" &&
			strings.EqualFold(strings.TrimSpace(st.Machine), strings.TrimSpace(rv.Config.Machine)) {
			cp := *st
			return &cp
		}
	}
	return nil
}

// BuildRoutinesListView builds the unified Global / Machine + Agent routines list
// and Scope/Source filter pills shared by both Hub web UI and Desktop localui.
func BuildRoutinesListView(
	routines []coreroutines.RoutineView,
	workspaces []coreagents.WorkspaceView,
	routineStates []coreroutines.SyncState,
	agentStates map[kernel.Slug]coreagents.SyncState,
	t3BackupEnabled bool,
	scopeFilter string,
	sourceFilter string,
	relTimeFn func(uint64) string,
) RoutinesListView {
	normScope := strings.TrimSpace(scopeFilter)
	normSource := strings.ToLower(strings.TrimSpace(sourceFilter))

	var activeAgent kernel.Slug
	activeFilterKey := "all"
	if slug, ok := ParseAgentScope(normScope); ok {
		activeAgent = slug
		activeFilterKey = "agent:" + string(slug)
	} else {
		switch normSource {
		case "t3", "openbot", "manual":
			activeFilterKey = "source:" + normSource
		default:
			normSource = ""
		}
	}

	allGlobal := make([]RoutineRow, 0, len(routines))
	t3Count := 0
	manualCount := 0
	attentionCount := 0
	for i := range routines {
		rv := &routines[i]
		switch rv.Config.Source {
		case coreroutines.SourceT3:
			t3Count++
		case coreroutines.SourceManual:
			manualCount++
		}
		stPtr := LookupRoutineSyncState(routineStates, rv)
		badge, lastTxt, errTxt, _, _, _, _ := RoutineSyncBadgeOf(rv, stPtr, relTimeFn)
		if badge.State == "error" || badge.State == "conflict" || badge.State == "drift" || len(rv.Flags) > 0 {
			attentionCount++
		}
		isWebhook := rv.Config.HasWebhookTrigger || rv.Config.Schedule.Type == coreroutines.ScheduleWebhook
		webhookNote := ""
		if isWebhook {
			webhookNote = WebhookBackupNotice
		}
		configWithheld := false
		if err := rv.Config.Validate(); err != nil {
			configWithheld = true
		} else if _, err := coreroutines.FormatRoutineConfig(rv.Config); err != nil {
			configWithheld = true
		}
		title := string(rv.Config.Slug)
		machine := ""
		project := ""
		scheduleText := "Withheld"
		if !configWithheld {
			title = rv.Config.EffectiveTitle()
			machine = rv.Config.Machine
			project = rv.Config.Project
			scheduleText = FormatRoutineSchedule(rv.Config.Schedule)
		}
		allGlobal = append(allGlobal, RoutineRow{
			Slug:              string(rv.Config.Slug),
			Title:             title,
			Source:            rv.Config.Source.DisplayName(),
			SourceID:          rv.Config.Source.ID(),
			Machine:           machine,
			Project:           project,
			ScheduleText:      scheduleText,
			Enabled:           rv.Config.Enabled,
			HasGateScript:     rv.GateScript != nil || rv.Config.HasGateScript,
			HasWebhookTrigger: isWebhook,
			WebhookNote:       webhookNote,
			Sync:              badge,
			LastSyncText:      lastTxt,
			ErrorText:         errTxt,
			Risk:              RiskOf(rv.Flags),
			FlagCount:         len(rv.Flags),
			Href:              "/routines/" + url.PathEscape(string(rv.Config.Slug)),
			Icon:              IconRoutines,
		})
	}
	slices.SortFunc(allGlobal, func(a, b RoutineRow) int {
		if a.Enabled != b.Enabled {
			if a.Enabled {
				return -1
			}
			return 1
		}
		return cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	})

	allAgent := make([]AgentRoutineRow, 0)
	openbotCount := 0
	agentCounts := make(map[kernel.Slug]int)
	agentOrder := make([]kernel.Slug, 0, len(workspaces))
	for i := range workspaces {
		ws := &workspaces[i]
		if len(ws.Routines) == 0 && ws.Config.Slug != activeAgent {
			continue
		}
		agentOrder = append(agentOrder, ws.Config.Slug)
		var astPtr *coreagents.SyncState
		if agentStates != nil {
			if st, ok := agentStates[ws.Config.Slug]; ok {
				cp := st
				astPtr = &cp
			}
		}
		ab, _, _ := AgentSyncBadgeOf(astPtr, len(WorkspaceAllFiles(ws)), relTimeFn)
		rtBadge := RoutineSyncBadge(ab)
		for j := range ws.Routines {
			rf := &ws.Routines[j]
			agentCounts[ws.Config.Slug]++
			if ws.Config.Provider == coreagents.ProviderOpenBot {
				openbotCount++
			}
			if len(rf.Flags) > 0 || rtBadge.State == "error" || rtBadge.State == "conflict" {
				attentionCount++
			}
			raw := string(rf.Body.Raw())
			allAgent = append(allAgent, AgentRoutineRow{
				Slug:       rf.Name,
				AgentSlug:  string(ws.Config.Slug),
				AgentName:  ws.Config.EffectiveDisplayName(),
				Provider:   ws.Config.Provider.DisplayName(),
				ProviderID: ws.Config.Provider.ID(),
				ScopeLabel: "agent:" + string(ws.Config.Slug),
				RelPath:    rf.RelPath,
				SizeLabel:  HumanDecimalBytes(uint64(len(raw))), // #nosec G115 -- non-negative string length
				Sync:       rtBadge,
				Risk:       RiskOf(rf.Flags),
				FlagCount:  len(rf.Flags),
				Href:       AgentFileHref(string(ws.Config.Slug), rf.RelPath),
				Icon:       IconPersistentAgent,
			})
		}
	}
	slices.SortFunc(allAgent, func(a, b AgentRoutineRow) int {
		if c := cmp.Compare(a.AgentSlug, b.AgentSlug); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.Slug), strings.ToLower(b.Slug))
	})

	totalCount := len(allGlobal) + len(allAgent)

	// Build Scope/Source filter pills: All, T3 Code, OpenBot, optional Manual, plus agent:<slug> when present.
	filters := []RoutineFilterPill{
		{
			Label:  "All",
			Href:   "/agents#routines",
			Active: activeFilterKey == "all",
			Count:  totalCount,
		},
		{
			Label:  "T3 Code",
			Href:   "/agents?source=t3#routines",
			Active: activeFilterKey == "source:t3",
			Count:  t3Count,
		},
		{
			Label:  "OpenBot",
			Href:   "/agents?source=openbot#routines",
			Active: activeFilterKey == "source:openbot",
			Count:  openbotCount,
		},
	}
	if manualCount > 0 || activeFilterKey == "source:manual" {
		filters = append(filters, RoutineFilterPill{
			Label:  "Manual",
			Href:   "/agents?source=manual#routines",
			Active: activeFilterKey == "source:manual",
			Count:  manualCount,
		})
	}
	for _, agSlug := range agentOrder {
		scopeVal := "agent:" + string(agSlug)
		filters = append(filters, RoutineFilterPill{
			Label:  scopeVal,
			Href:   "/agents?scope=" + url.QueryEscape(scopeVal) + "#routines",
			Active: activeFilterKey == scopeVal,
			Count:  agentCounts[agSlug],
		})
	}

	// Apply active filter.
	var filteredGlobal []RoutineRow
	var filteredAgent []AgentRoutineRow
	switch {
	case activeAgent != "":
		for _, ar := range allAgent {
			if ar.AgentSlug == string(activeAgent) {
				filteredAgent = append(filteredAgent, ar)
			}
		}
	case normSource != "":
		for _, gr := range allGlobal {
			if gr.SourceID == normSource {
				filteredGlobal = append(filteredGlobal, gr)
			}
		}
		for _, ar := range allAgent {
			if ar.ProviderID == normSource {
				filteredAgent = append(filteredAgent, ar)
			}
		}
	default:
		filteredGlobal = allGlobal
		filteredAgent = allAgent
	}

	return RoutinesListView{
		T3BackupEnabled: t3BackupEnabled,
		Filters:         filters,
		ActiveFilter:    activeFilterKey,
		GlobalRows:      filteredGlobal,
		AgentRows:       filteredAgent,
		TotalCount:      totalCount,
		ShownCount:      len(filteredGlobal) + len(filteredAgent),
		GlobalCount:     len(allGlobal),
		AgentCount:      len(allAgent),
		AttentionCount:  attentionCount,
		CLISnippet:      RoutineCLISnippet(),
		Icon:            IconRoutines,
		AgentIcon:       IconPersistentAgent,
	}
}

// BuildRoutineDetailViewModel projects a RoutineView + verified prompt/gate text
// into RoutineDetailView with defense-in-depth secret withholding (never echoing
// raw secrets into rendered HTML).
func BuildRoutineDetailViewModel(
	rv *coreroutines.RoutineView,
	promptText string,
	gateText string,
	hasGate bool,
	st *coreroutines.SyncState,
	homeDir string,
	base string,
	relTimeFn func(uint64) string,
) RoutineDetailView {
	if rv == nil {
		return RoutineDetailView{}
	}

	// Defense-in-depth: validate and format config before exposing any metadata.
	configWithheld := false
	if err := rv.Config.Validate(); err != nil {
		configWithheld = true
	} else if _, err := coreroutines.FormatRoutineConfig(rv.Config); err != nil {
		configWithheld = true
	}

	badge, lastTxt, errTxt, driftNote, conflictNote, removedNote, remoteRev := RoutineSyncBadgeOf(rv, st, relTimeFn)

	title := string(rv.Config.Slug)
	sourceLabel := rv.Config.Source.DisplayName()
	sourceID := rv.Config.Source.ID()
	machine := ""
	project := ""
	externalID := ""
	scheduleText := ""
	scheduleType := "Withheld"
	timezone := ""
	execSummary := ""
	wsSummary := ""
	modelSummary := ""
	createdBy := ""
	creationSource := ""
	isWebhook := rv.Config.HasWebhookTrigger || rv.Config.Schedule.Type == coreroutines.ScheduleWebhook
	if !configWithheld {
		title = rv.Config.EffectiveTitle()
		machine = rv.Config.Machine
		project = rv.Config.Project
		externalID = rv.Config.ExternalID
		scheduleText = FormatRoutineSchedule(rv.Config.Schedule)
		scheduleType = rv.Config.Schedule.Type.DisplayName()
		timezone = rv.Config.Schedule.Timezone
		execSummary = FormatRoutineExecution(rv.Config.Execution)
		wsSummary = FormatRoutineWorkspaceStrategy(rv.Config.WorkspaceStrategy)
		modelSummary = FormatRoutineModel(rv.Config.Model)
		createdBy = rv.Config.CreatedBy
		creationSource = rv.Config.CreationSource
	}

	webhookNote := ""
	if isWebhook {
		webhookNote = WebhookBackupNotice
	}

	promptWithheld := false
	var promptHTML template.HTML
	promptPath := ""
	promptSize := HumanDecimalBytes(uint64(len(promptText))) // #nosec G115 -- non-negative string length
	var promptRisk Risk
	if rv.Prompt != nil {
		promptPath = ShortenHome(homeDir, rv.Prompt.Path)
		promptRisk = RiskOf(rv.Prompt.Flags)
	}
	if _, hasSec := secret.FirstLine(promptText); hasSec {
		promptWithheld = true
		promptSize = ""
	} else {
		promptHTML = RenderMarkdownWithBase(promptText, nil, base)
	}

	gateWithheld := false
	safeGate := ""
	gatePath := ""
	gateSize := ""
	var gateRisk Risk
	if hasGate {
		if rv.GateScript != nil {
			gatePath = ShortenHome(homeDir, rv.GateScript.Path)
			gateRisk = RiskOf(rv.GateScript.Flags)
		}
		if _, hasSec := secret.FirstLine(gateText); hasSec {
			gateWithheld = true
		} else {
			safeGate = gateText
			gateSize = HumanDecimalBytes(uint64(len(gateText))) // #nosec G115 -- non-negative string length
		}
	}

	return RoutineDetailView{
		Slug:              string(rv.Config.Slug),
		Title:             title,
		Source:            sourceLabel,
		SourceID:          sourceID,
		Machine:           machine,
		Project:           project,
		ExternalID:        externalID,
		ScheduleText:      scheduleText,
		ScheduleType:      scheduleType,
		Timezone:          timezone,
		Enabled:           rv.Config.Enabled,
		ExecutionSummary:  execSummary,
		WorkspaceSummary:  wsSummary,
		ModelSummary:      modelSummary,
		CreatedBy:         createdBy,
		CreationSource:    creationSource,
		HasWebhookTrigger: isWebhook,
		WebhookNote:       webhookNote,
		Sync:              badge,
		LastSyncText:      lastTxt,
		RemoteRev:         remoteRev,
		ErrorText:         errTxt,
		DriftNotice:       driftNote,
		ConflictNotice:    conflictNote,
		RemovedNotice:     removedNote,
		ConfigWithheld:    configWithheld,
		PromptHTML:        promptHTML,
		PromptPath:        promptPath,
		PromptSize:        promptSize,
		PromptRisk:        promptRisk,
		PromptWithheld:    promptWithheld,
		HasGateScript:     hasGate,
		GateContent:       safeGate,
		GatePath:          gatePath,
		GateSize:          gateSize,
		GateRisk:          gateRisk,
		GateWithheld:      gateWithheld,
		GateOpenByDefault: hasGate && !gateRisk.IsEmpty(),
		GateNonExecNotice: GateBackupNotice,
		TotalFlags:        len(rv.Flags),
		RemoveAction:      "/routines/" + url.PathEscape(string(rv.Config.Slug)) + "/remove",
		CLISnippet:        RoutineDetailCLISnippet(string(rv.Config.Slug)),
		Icon:              IconRoutines,
	}
}
