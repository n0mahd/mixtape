package webviews

import (
	"html/template"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
)

// HookWhenLabel returns the plain-English event summary for a hook manifest.
func HookWhenLabel(m catalog.HookManifest) string {
	evs := m.EffectiveEvents()
	if len(evs) == 0 {
		return ""
	}
	labels := make([]string, 0, len(evs))
	for _, ev := range evs {
		if l := ev.Label(); l != "" {
			labels = append(labels, l)
		}
	}
	return strings.Join(labels, ", ")
}

// HookWhenIDs returns the comma-separated canonical event IDs for a hook manifest.
func HookWhenIDs(m catalog.HookManifest) string {
	evs := m.EffectiveEvents()
	if len(evs) == 0 {
		return ""
	}
	ids := make([]string, 0, len(evs))
	for _, ev := range evs {
		if id := ev.ID(); id != "" {
			ids = append(ids, id)
		}
	}
	return strings.Join(ids, ", ")
}

// HookHarnessesDefaultLabel returns the default Agents label when harnesses is unrestricted.
func HookHarnessesDefaultLabel(m catalog.HookManifest) string {
	if len(m.EffectiveEvents()) > 1 {
		return "every agent with these events"
	}
	return "every agent with this event"
}

// MixtapeHookRow is one Mixtape-managed hook row on hooks.html.
type MixtapeHookRow struct {
	Name            string
	ScopeKey        string
	ScopeLabel      string
	Description     string
	IsCustom        bool
	Event           string
	Matcher         string
	Run             string
	Timeout         string
	Harnesses       string
	Machines        string
	Also            string
	Path            string
	ScriptPreview   string
	MachinesProblem string
	CallsOutside    string
	Enabled         bool
	OK              bool
	Risk            Risk
}

// Hooks holds the Mixtape-managed hooks list and open-row state for hooks.html.
type Hooks struct {
	Mixtape []MixtapeHookRow
	OpenKey string
}

// IsOpen reports whether the hook drawer for scopeKey/name should render open.
func (h Hooks) IsOpen(scopeKey, name string) bool {
	return h.OpenKey != "" && h.OpenKey == scopeKey+"/"+name
}

// FoundHookRow is one hub-local outside hook row in outside_hooks.html.
type FoundHookRow struct {
	Name          string
	Command       string
	Harness       string
	Icon          template.HTML
	Event         string
	Config        string
	Timeout       string
	Project       string
	ToolOwner     string
	Flag          string
	CleanupNotice string
	Carries       string
	MachineOnly   string
	Key           string
	Importable    bool
	AllowTool     bool
}

// RemoteOutsideHookRow is one paired-machine outside hook row in outside_hooks.html.
type RemoteOutsideHookRow struct {
	Name                string
	Command             string
	Harness             string
	HarnessID           string
	Icon                template.HTML
	Event               string
	Config              string
	Timeout             string
	Machine             string
	ToolOwner           string
	Flag                string
	CleanupNotice       string
	Key                 string
	ShortenedOrRedacted bool
	Importable          bool
	HasPendingProposal  bool
}

// OutsideHooksView holds the hub-local outside hooks section for hooks.html.
type OutsideHooksView struct {
	Importable int
	Rows       []FoundHookRow
}

// HooksPage is the view model for hooks.html.
type HooksPage struct {
	Page         Page
	V            Hooks
	Outside      OutsideHooksView
	PendingHooks ProposalsSection
}

// HookImportChoice is one parsed hook candidate on hook_form.html.
type HookImportChoice struct {
	Index          int
	Name           string
	EventLabel     string
	Matcher        string
	CommandPreview string
	HasWarnings    bool
	Selected       bool
}

// HookImportBanner summarizes an imported hook snippet on hook_form.html.
type HookImportBanner struct {
	Format   string
	Summary  string
	Notes    []string
	Warnings []string
}

// HookImportState holds the paste-import accordion state on hook_form.html.
type HookImportState struct {
	Open    bool
	Error   string
	Snippet string
	Choices []HookImportChoice
	Banner  *HookImportBanner
}

// HookFormPreview holds the dry-run preview block on hook_form.html.
type HookFormPreview struct {
	Problems []string
	Manifest string
}

// HookEventOption is one event radio option on hook_form.html.
type HookEventOption struct {
	ID      string
	Label   string
	Checked bool
}

// FormAgentInfo identifies an agent checkbox in hook_form.html and mcp_form.html.
type FormAgentInfo struct {
	ID   string
	Name string
	Icon template.HTML
}

// FormAgentChoice is one agent checkbox option in hook_form.html and mcp_form.html.
type FormAgentChoice struct {
	Agent   FormAgentInfo
	Checked bool
}

// HookForm holds the form fields for hook_form.html.
type HookForm struct {
	New            bool
	Action         string
	Base           string
	Error          string
	Name           string
	Description    string
	MaxDescription int
	Enabled        bool
	HookMode       string
	Events         []HookEventOption
	CustomEvents   []HookEventOption
	Matcher        string
	MatcherError   bool
	Timeout        string
	MaxTimeout     int
	Mode           string
	Agents         []FormAgentChoice
	Machines       string
	Replaces       string
	Run            string
	Script         string
	Import         HookImportState
	Preview        *HookFormPreview
}

// HookFormPage is the view model for hook_form.html.
type HookFormPage struct {
	Page       Page
	F          HookForm
	SendOnSave bool
}
