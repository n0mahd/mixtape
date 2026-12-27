package ui

import "strings"

// SyncState represents the user-facing background sync LED status.
type SyncState string

// Supported SyncState values.
const (
	SyncSynced    SyncState = "synced"
	SyncSyncing   SyncState = "syncing"
	SyncPaused    SyncState = "paused"
	SyncOffline   SyncState = "offline"
	SyncAttention SyncState = "attention"
)

// AuthState describes unified session, edit-unlock, sync, and update state.
// There is intentionally no Local-vs-Live mode split or "View live on Hub" link.
type AuthState struct {
	SignedIn        bool      `json:"signed_in"`
	EditUnlocked    bool      `json:"edit_unlocked"`
	EditUntilUnix   int64     `json:"edit_until_unix,omitempty"`
	VerifyTTLSecs   int64     `json:"verify_ttl_secs,omitempty"`
	Offline         bool      `json:"offline"`
	HubURL          string    `json:"hub_url,omitempty"`
	UserLabel       string    `json:"user_label,omitempty"`
	SyncState       SyncState `json:"sync_state"`
	SyncLabel       string    `json:"sync_label,omitempty"`
	UpdateAvailable bool      `json:"update_available,omitempty"`
	UpdateVersion   string    `json:"update_version,omitempty"`
}

// NavGroup classifies where a navigation item sits in the sidebar rail.
type NavGroup string

// Supported NavGroup values.
const (
	NavGroupPrimary   NavGroup = "primary"
	NavGroupSecondary NavGroup = "secondary"
	NavGroupFooter    NavGroup = "footer"
)

// Tone classifies semantic styling for badges, banners, and rows.
type Tone string

// Supported Tone values.
const (
	ToneNeutral Tone = "neutral"
	ToneLive    Tone = "live"
	ToneWarn    Tone = "warn"
	ToneProblem Tone = "problem"
	ToneAccent  Tone = "accent"
)

// NavItem is a single entry in the left navigation rail.
type NavItem struct {
	ID        string   `json:"id"`
	Label     string   `json:"label"`
	Route     string   `json:"route"`
	Stripe    string   `json:"stripe,omitempty"`
	Icon      string   `json:"icon,omitempty"`
	Count     int      `json:"count,omitempty"`
	BadgeTone Tone     `json:"badge_tone,omitempty"`
	Active    bool     `json:"active,omitempty"`
	Sep       bool     `json:"sep,omitempty"`
	Group     NavGroup `json:"group"`
}

// Shell holds navigation chrome and session state around a Screen.
type Shell struct {
	Nav         []NavItem `json:"nav"`
	Auth        AuthState `json:"auth"`
	ActiveRoute string    `json:"active_route"`
	Theme       ThemeMode `json:"theme"`
}

// ActionKind identifies how an Action is executed.
type ActionKind string

// Supported ActionKind values.
const (
	ActionNavigate     ActionKind = "navigate"
	ActionMutate       ActionKind = "mutate"
	ActionUnlockEdit   ActionKind = "unlock_edit"
	ActionLockEdit     ActionKind = "lock_edit"
	ActionOpenExternal ActionKind = "open_external"
	ActionLocalCmd     ActionKind = "local_cmd"
)

// ActionTone classifies button emphasis.
type ActionTone string

// Supported ActionTone values.
const (
	ActionToneDefault ActionTone = "default"
	ActionTonePrimary ActionTone = "primary"
	ActionToneDanger  ActionTone = "danger"
)

// Action represents an interactive button, link, or mutation trigger.
type Action struct {
	ID                 string            `json:"id"`
	Label              string            `json:"label"`
	Kind               ActionKind        `json:"kind"`
	Method             string            `json:"method,omitempty"`
	Route              string            `json:"route,omitempty"`
	Target             string            `json:"target,omitempty"`
	Payload            map[string]string `json:"payload,omitempty"`
	Tone               ActionTone        `json:"tone,omitempty"`
	RequiresEditUnlock bool              `json:"requires_edit_unlock,omitempty"`
	ConfirmText        string            `json:"confirm_text,omitempty"`
}

// Badge is a compact status or provenance pill.
type Badge struct {
	Label string `json:"label"`
	Tone  Tone   `json:"tone,omitempty"`
	Icon  string `json:"icon,omitempty"`
}

// Tile is a summary count card (for example on Home).
type Tile struct {
	Title     string `json:"title"`
	Count     int    `json:"count"`
	Subtitle  string `json:"subtitle,omitempty"`
	Route     string `json:"route"`
	Stripe    string `json:"stripe,omitempty"`
	Icon      string `json:"icon,omitempty"`
	Attention int    `json:"attention,omitempty"`
}

// RowToggle represents an inline switch or toggle control attached to a ListRow.
type RowToggle struct {
	Checked bool   `json:"checked"`
	Action  Action `json:"action"`
}

// ToggleChip is a compact clickable icon+label toggle pill (e.g. "All Agents"
// and per-harness chips in "Who gets it" / "Who reads it").
type ToggleChip struct {
	ID     string  `json:"id"`
	Icon   string  `json:"icon,omitempty"`
	Label  string  `json:"label"`
	Active bool    `json:"active"`
	Accent bool    `json:"accent,omitempty"`
	Action *Action `json:"action,omitempty"`
}

// RowSegmentOption is one option in a ListRow's inline segmented control.
type RowSegmentOption struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Active bool   `json:"active,omitempty"`
	Action Action `json:"action"`
}

// RowSelect is an inline dropdown selector attached to a ListRow.
type RowSelect struct {
	Name    string        `json:"name"`
	Label   string        `json:"label,omitempty"`
	Value   string        `json:"value,omitempty"`
	Options []FieldOption `json:"options,omitempty"`
	Action  Action        `json:"action"`
}

// Fact is a single key/value metadata entry inside an expandable RowDetails drawer.
type Fact struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Mono  bool   `json:"mono,omitempty"`
}

// RowDetails holds expandable drawer content for a ListRow (summary, key/value facts,
// markdown notes, nested sections/forms, and footer actions).
type RowDetails struct {
	Summary  string          `json:"summary,omitempty"`
	Facts    []Fact          `json:"facts,omitempty"`
	Markdown []MarkdownBlock `json:"markdown,omitempty"`
	Sections []Section       `json:"sections,omitempty"`
	Actions  []Action        `json:"actions,omitempty"`
}

// ListRow is a single row inside a Section list.
type ListRow struct {
	ID          string             `json:"id"`
	Title       string             `json:"title"`
	Subtitle    string             `json:"subtitle,omitempty"`
	InfoPopover string             `json:"info_popover,omitempty"`
	WrapText    bool               `json:"wrap_text,omitempty"`
	Meta        string             `json:"meta,omitempty"`
	Icon        string             `json:"icon,omitempty"`
	AvatarColor string             `json:"avatar_color,omitempty"`
	Stripe      string             `json:"stripe,omitempty"`
	Badges      []Badge            `json:"badges,omitempty"`
	StatusTone  Tone               `json:"status_tone,omitempty"`
	Route       string             `json:"route,omitempty"`
	Actions     []Action           `json:"actions,omitempty"`
	Segmented   []RowSegmentOption `json:"segmented,omitempty"`
	Select      *RowSelect         `json:"select,omitempty"`
	Toggle      *RowToggle         `json:"toggle,omitempty"`
	Hint        string             `json:"hint,omitempty"`
	HintWarn    bool               `json:"hint_warn,omitempty"`
	HintCLI     string             `json:"hint_cli,omitempty"`
	Details     *RowDetails        `json:"details,omitempty"`
	Muted       bool               `json:"muted,omitempty"`
	Selectable  bool               `json:"selectable,omitempty"`
}

// FieldKind identifies the input widget type for a Form field.
type FieldKind string

// Supported FieldKind values.
const (
	FieldText       FieldKind = "text"
	FieldTextarea   FieldKind = "textarea"
	FieldCode       FieldKind = "code"
	FieldToggle     FieldKind = "toggle"
	FieldSelect     FieldKind = "select"
	FieldSegmented  FieldKind = "segmented"
	FieldSecret     FieldKind = "secret"
	FieldCheckboxes FieldKind = "checkboxes"
)

// FieldOption is a selectable choice in a select, segmented, or checkbox Field.
type FieldOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Field defines a single form control.
type Field struct {
	Name        string        `json:"name"`
	Label       string        `json:"label"`
	Kind        FieldKind     `json:"kind"`
	Value       string        `json:"value,omitempty"`
	Values      []string      `json:"values,omitempty"`
	Placeholder string        `json:"placeholder,omitempty"`
	Help        string        `json:"help,omitempty"`
	Options     []FieldOption `json:"options,omitempty"`
	ReadOnly    bool          `json:"read_only,omitempty"`
	Required    bool          `json:"required,omitempty"`
}

// Form represents a declarative editable form.
type Form struct {
	ID                 string   `json:"id"`
	Title              string   `json:"title,omitempty"`
	SubmitLabel        string   `json:"submit_label"`
	Action             Action   `json:"action"`
	Fields             []Field  `json:"fields"`
	SecondaryActions   []Action `json:"secondary_actions,omitempty"`
	RequiresEditUnlock bool     `json:"requires_edit_unlock,omitempty"`
}

// DiffLineKind classifies a single line inside a DiffHunk.
type DiffLineKind string

// Supported DiffLineKind values.
const (
	DiffLineContext DiffLineKind = "context"
	DiffLineAdd     DiffLineKind = "add"
	DiffLineDel     DiffLineKind = "del"
)

// DiffLine is one line in a DiffHunk.
type DiffLine struct {
	Kind DiffLineKind `json:"kind"`
	Text string       `json:"text"`
}

// DiffHunk is a unified diff hunk rendered on dark code-bg in both themes.
type DiffHunk struct {
	Header string     `json:"header"`
	Lines  []DiffLine `json:"lines"`
}

// Section is a Tactile Studio sheet containing tiles, rows, a form, markdown, or diffs.
type Section struct {
	ID                   string          `json:"id"`
	Title                string          `json:"title"`
	GroupLabel           string          `json:"group_label,omitempty"`
	Icon                 string          `json:"icon,omitempty"`
	Badges               []Badge         `json:"badges,omitempty"`
	Count                int             `json:"count,omitempty"`
	Stripe               string          `json:"stripe,omitempty"`
	Description          string          `json:"description,omitempty"`
	InfoPopover          string          `json:"info_popover,omitempty"`
	AdvancedCLI          string          `json:"advanced_cli,omitempty"`
	SearchPlaceholder    string          `json:"search_placeholder,omitempty"`
	Tabs                 []Tab           `json:"tabs,omitempty"`
	FormFirst            bool            `json:"form_first,omitempty"`
	Tiles                []Tile          `json:"tiles,omitempty"`
	ToggleChips          []ToggleChip    `json:"toggle_chips,omitempty"`
	Rows                 []ListRow       `json:"rows,omitempty"`
	Form                 *Form           `json:"form,omitempty"`
	Markdown             []MarkdownBlock `json:"markdown,omitempty"`
	Diff                 []DiffHunk      `json:"diff,omitempty"`
	Actions              []Action        `json:"actions,omitempty"`
	OverflowActions      []Action        `json:"overflow_actions,omitempty"`
	EmptyText            string          `json:"empty_text,omitempty"`
	PageLimit            int             `json:"page_limit,omitempty"`
	RowsCollapsibleTitle string          `json:"rows_collapsible_title,omitempty"`
	RowsDefaultCollapsed bool            `json:"rows_default_collapsed,omitempty"`
	Collapsible          bool            `json:"collapsible,omitempty"`
	Collapsed            bool            `json:"collapsed,omitempty"`
}

// Tab is a navigation or filter tab within a Screen or BoardScreen.
type Tab struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Route  string `json:"route"`
	Count  int    `json:"count,omitempty"`
	Active bool   `json:"active,omitempty"`
}

// Banner is a top-of-screen status, warning, or error notice.
type Banner struct {
	Tone    Tone     `json:"tone"`
	Title   string   `json:"title"`
	Body    string   `json:"body,omitempty"`
	Actions []Action `json:"actions,omitempty"`
}

// BoardThreadSummary is one thread row in the Live Work Board list.
type BoardThreadSummary struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Machine     string  `json:"machine,omitempty"`
	Project     string  `json:"project,omitempty"`
	Status      string  `json:"status,omitempty"`
	StatusTone  Tone    `json:"status_tone,omitempty"`
	Preview     string  `json:"preview,omitempty"`
	UpdatedUnix int64   `json:"updated_unix,omitempty"`
	Unread      bool    `json:"unread,omitempty"`
	Route       string  `json:"route,omitempty"`
	Badges      []Badge `json:"badges,omitempty"`
}

// BoardMessage is one turn inside a BoardReader thread.
type BoardMessage struct {
	ID             string          `json:"id"`
	Role           string          `json:"role"`
	Author         string          `json:"author,omitempty"`
	TimestampUnix  int64           `json:"timestamp_unix,omitempty"`
	Markdown       []MarkdownBlock `json:"markdown,omitempty"`
	HTMLPreviewURL string          `json:"html_preview_url,omitempty"`
}

// AgentTip is a dismissible prompt card inviting the user to let a connected
// coding agent tidy outside items and flags.
type AgentTip struct {
	Title      string `json:"title"`
	Body       string `json:"body"`
	Prompt     string `json:"prompt"`
	CopyLabel  string `json:"copy_label,omitempty"`
	DismissKey string `json:"dismiss_key,omitempty"`
}

// SelectPicker describes a compact scope, host, or machine selector in a Screen header or toolbar.
type SelectPicker struct {
	Name     string        `json:"name"`
	Label    string        `json:"label,omitempty"`
	Selected string        `json:"selected,omitempty"`
	Options  []FieldOption `json:"options,omitempty"`
	Route    string        `json:"route,omitempty"`
}

// BoardReader holds the full-viewport thread view for the selected board thread.
type BoardReader struct {
	ThreadID             string         `json:"thread_id"`
	Title                string         `json:"title"`
	Machine              string         `json:"machine,omitempty"`
	MachineID            string         `json:"machine_id,omitempty"`
	Project              string         `json:"project,omitempty"`
	Branch               string         `json:"branch,omitempty"`
	PRURL                string         `json:"pr_url,omitempty"`
	Kind                 string         `json:"kind,omitempty"`
	Status               string         `json:"status,omitempty"`
	Messages             []BoardMessage `json:"messages"`
	EarlierMessages      []BoardMessage `json:"earlier_messages,omitempty"`
	Actions              []Action       `json:"actions,omitempty"`
	RemoteActionsEnabled bool           `json:"remote_actions_enabled,omitempty"`
	WorkflowRunID        string         `json:"workflow_run_id,omitempty"`
	WaitName             string         `json:"wait_name,omitempty"`
}

// BoardScreen holds the split-pane Live Work Board state.
type BoardScreen struct {
	Tabs             []Tab                `json:"tabs"`
	SelectedID       string               `json:"selected_id,omitempty"`
	SelectedProject  string               `json:"selected_project,omitempty"`
	SelectedMachine  string               `json:"selected_machine,omitempty"`
	ProjectOptions   []FieldOption        `json:"project_options,omitempty"`
	MachineOptions   []FieldOption        `json:"machine_options,omitempty"`
	Threads          []BoardThreadSummary `json:"threads"`
	RunningGroups    []Section            `json:"running_groups,omitempty"`
	RecentResults    []ListRow            `json:"recent_results,omitempty"`
	Machines         []ListRow            `json:"machines,omitempty"`
	Reader           *BoardReader         `json:"reader,omitempty"`
	ReplyPlaceholder string               `json:"reply_placeholder,omitempty"`
}

// BulkSelectConfig enables multi-select mode and a bulk action bar on a list Screen.
type BulkSelectConfig struct {
	ToggleLabel  string `json:"toggle_label,omitempty"`
	DoneLabel    string `json:"done_label,omitempty"`
	RemoveLabel  string `json:"remove_label,omitempty"`
	RemoveAction string `json:"remove_action"`
	ItemSingular string `json:"item_singular,omitempty"`
	ItemPlural   string `json:"item_plural,omitempty"`
}

// Screen is the top-level declarative view model rendered by both Web and Desktop.
type Screen struct {
	Route           string            `json:"route"`
	Kind            string            `json:"kind"`
	Title           string            `json:"title"`
	HideMasthead    bool              `json:"hide_masthead,omitempty"`
	IsDetailTitle   bool              `json:"is_detail_title,omitempty"`
	Stripe          string            `json:"stripe,omitempty"`
	CountLabel      string            `json:"count_label,omitempty"`
	BackRoute       string            `json:"back_route,omitempty"`
	SearchQuery     string            `json:"search_query,omitempty"`
	ScopePicker     *SelectPicker     `json:"scope_picker,omitempty"`
	MachinePicker   *SelectPicker     `json:"machine_picker,omitempty"`
	Tabs            []Tab             `json:"tabs,omitempty"`
	FilterChips     []Tab             `json:"filter_chips,omitempty"`
	ToolbarActions  []Action          `json:"toolbar_actions,omitempty"`
	HeaderActions   []Action          `json:"header_actions,omitempty"`
	BulkSelect      *BulkSelectConfig `json:"bulk_select,omitempty"`
	Banners         []Banner          `json:"banners,omitempty"`
	AgentTip        *AgentTip         `json:"agent_tip,omitempty"`
	Sections        []Section         `json:"sections,omitempty"`
	Aside           []Section         `json:"aside,omitempty"`
	Board           *BoardScreen      `json:"board,omitempty"`
	Shell           Shell             `json:"shell"`
	GeneratedAtUnix int64             `json:"generated_at_unix,omitempty"`
}

// StripMarkdownSummary strips raw Markdown formatting (list prefixes, headings,
// blockquotes, links, backticks, **bold**, and __bold__) from a multi-line or
// single-line run summary so both Web Hub and Native Desktop render crisp plain text.
func StripMarkdownSummary(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	rawLines := strings.Split(normalized, "\n")

	cleaned := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		// Strip leading heading markers (#, ##, ...).
		if strings.HasPrefix(s, "#") {
			trimmed := strings.TrimLeft(s, "#")
			if trimmed == "" || trimmed[0] == ' ' || trimmed[0] == '\t' {
				s = strings.TrimSpace(trimmed)
			}
		}
		// Strip leading blockquote and unordered list markers (- , * , + ).
		for {
			switch {
			case strings.HasPrefix(s, "> "):
				s = strings.TrimSpace(s[2:])
			case strings.HasPrefix(s, "- "), strings.HasPrefix(s, "* "), strings.HasPrefix(s, "+ "):
				s = strings.TrimSpace(s[2:])
			default:
				goto strippedPrefix
			}
		}
	strippedPrefix:
		if s == "" {
			continue
		}
		// Unwrap Markdown links [label](url) -> label.
		for {
			openBr := strings.IndexByte(s, '[')
			if openBr < 0 {
				break
			}
			mid := strings.Index(s[openBr+1:], "](")
			if mid < 0 {
				break
			}
			mid += openBr + 1
			closeParen := strings.IndexByte(s[mid+2:], ')')
			if closeParen < 0 {
				break
			}
			closeParen += mid + 2
			s = s[:openBr] + s[openBr+1:mid] + s[closeParen+1:]
		}
		// Strip backticks and bold markers (including any unmatched trailing markers from truncation).
		s = strings.ReplaceAll(s, "```", "")
		s = strings.ReplaceAll(s, "`", "")
		s = strings.ReplaceAll(s, "**", "")
		s = strings.ReplaceAll(s, "__", "")
		s = strings.Join(strings.Fields(s), " ")
		if s != "" {
			cleaned = append(cleaned, s)
		}
	}
	return strings.Join(cleaned, " · ")
}
