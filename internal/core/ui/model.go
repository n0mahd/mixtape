package ui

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

// ListRow is a single row inside a Section list.
type ListRow struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Subtitle    string   `json:"subtitle,omitempty"`
	Meta        string   `json:"meta,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	AvatarColor string   `json:"avatar_color,omitempty"`
	Stripe      string   `json:"stripe,omitempty"`
	Badges      []Badge  `json:"badges,omitempty"`
	StatusTone  Tone     `json:"status_tone,omitempty"`
	Route       string   `json:"route,omitempty"`
	Actions     []Action `json:"actions,omitempty"`
	Muted       bool     `json:"muted,omitempty"`
}

// FieldKind identifies the input widget type for a Form field.
type FieldKind string

// Supported FieldKind values.
const (
	FieldText      FieldKind = "text"
	FieldTextarea  FieldKind = "textarea"
	FieldCode      FieldKind = "code"
	FieldToggle    FieldKind = "toggle"
	FieldSelect    FieldKind = "select"
	FieldSegmented FieldKind = "segmented"
	FieldSecret    FieldKind = "secret"
)

// FieldOption is a selectable choice in a select or segmented Field.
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
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Count       int             `json:"count,omitempty"`
	Stripe      string          `json:"stripe,omitempty"`
	Description string          `json:"description,omitempty"`
	InfoPopover string          `json:"info_popover,omitempty"`
	AdvancedCLI string          `json:"advanced_cli,omitempty"`
	Tiles       []Tile          `json:"tiles,omitempty"`
	Rows        []ListRow       `json:"rows,omitempty"`
	Form        *Form           `json:"form,omitempty"`
	Markdown    []MarkdownBlock `json:"markdown,omitempty"`
	Diff        []DiffHunk      `json:"diff,omitempty"`
	Actions     []Action        `json:"actions,omitempty"`
	EmptyText   string          `json:"empty_text,omitempty"`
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

// BoardReader holds the full-viewport thread view for the selected board thread.
type BoardReader struct {
	ThreadID string         `json:"thread_id"`
	Title    string         `json:"title"`
	Machine  string         `json:"machine,omitempty"`
	Project  string         `json:"project,omitempty"`
	Status   string         `json:"status,omitempty"`
	Messages []BoardMessage `json:"messages"`
	Actions  []Action       `json:"actions,omitempty"`
}

// BoardScreen holds the split-pane Live Work Board state.
type BoardScreen struct {
	Tabs             []Tab                `json:"tabs"`
	SelectedID       string               `json:"selected_id,omitempty"`
	Threads          []BoardThreadSummary `json:"threads"`
	Reader           *BoardReader         `json:"reader,omitempty"`
	ReplyPlaceholder string               `json:"reply_placeholder,omitempty"`
}

// Screen is the top-level declarative view model rendered by both Web and Desktop.
type Screen struct {
	Route           string       `json:"route"`
	Kind            string       `json:"kind"`
	Title           string       `json:"title"`
	IsDetailTitle   bool         `json:"is_detail_title,omitempty"`
	Stripe          string       `json:"stripe,omitempty"`
	CountLabel      string       `json:"count_label,omitempty"`
	BackRoute       string       `json:"back_route,omitempty"`
	SearchQuery     string       `json:"search_query,omitempty"`
	Tabs            []Tab        `json:"tabs,omitempty"`
	HeaderActions   []Action     `json:"header_actions,omitempty"`
	Banners         []Banner     `json:"banners,omitempty"`
	Sections        []Section    `json:"sections,omitempty"`
	Board           *BoardScreen `json:"board,omitempty"`
	Shell           Shell        `json:"shell"`
	GeneratedAtUnix int64        `json:"generated_at_unix,omitempty"`
}
