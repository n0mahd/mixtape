package webviews

import "html/template"

// ProposalCodeFile is a path + source preview inside a proposal drawer.
type ProposalCodeFile struct {
	Path string
	Text string
}

// ProposalDiffBlock is a unified diff for one file in a proposal drawer.
type ProposalDiffBlock struct {
	Path    string
	IsNew   bool
	Added   int
	Removed int
	Lines   []DiffLine
}

// HookProposalDetails holds hook-specific fields inside a ProposalRow.
type HookProposalDetails struct {
	IsEdit     bool
	IsCustom   bool
	Provenance string
	Event      string
	EventID    string
	Matcher    string
	Run        string
	Timeout    string
	Harnesses  string
	Machines   string
	Diffs      []ProposalDiffBlock
}

// ProposalRow is one staged machine or agent proposal row (used on /proposals, /memory, /skills, /instructions, /subagents, /hooks).
type ProposalRow struct {
	ID            string
	Title         string
	Description   string
	Kind          string
	Machine       string
	Project       string
	ScopeLabel    string
	Found         string
	ReceivedLabel string
	Dest          string
	PreviewHTML   template.HTML
	Code          []ProposalCodeFile
	Diffs         []ProposalDiffBlock
	Binary        []string
	Risk          Risk
	HasScripts    bool
	Replaces      bool
	Same          bool
	IsAgent       bool
	NeedsTap      bool
	Blocked       string
	Hook          *HookProposalDetails
}

// ProposalsSection groups pending proposals for a page.
type ProposalsSection struct {
	All  bool
	Back string
	Rows []ProposalRow
}

// HookProposalRowData passes row context into _hook_proposal_row.html.
type HookProposalRowData struct {
	Page         Page
	R            ProposalRow
	H            HookProposalDetails
	ProposalBack string
}

// DreamRunView summarizes one Dreaming run in Settings and Memory.
type DreamRunView struct {
	Date       string
	Mode       string
	Machine    string
	Summary    string
	NotesDelta string
	OK         bool
}

// DreamScopeRow is one Dreaming surface scope (Memory, Instructions, Skills) on settings.html.
type DreamScopeRow struct {
	ID      string
	Label   string
	Desc    string
	Field   string
	Options []Choice
}

// DreamAgentChoice is an agent option for Dreaming on settings.html.
type DreamAgentChoice struct {
	Value   string
	Name    string
	Label   string
	Checked bool
}

// DreamMachineChoice is a machine option for Dreaming on settings.html.
type DreamMachineChoice struct {
	Value           string
	Label           string
	InstalledAgents string
	MissingAgents   string
	Checked         bool
}

// DreamView holds the Dreaming configuration & summary shown on memory.html and settings.html.
type DreamView struct {
	Enabled          bool
	ScopesSummary    string
	AnyScopeActive   bool
	Scopes           []DreamScopeRow
	Cadences         []Choice
	UsesSessions     bool
	SessionThreshold int
	Machines         []DreamMachineChoice
	Agents           []DreamAgentChoice
	AgentWarning     string
	DeepIntervalDays int
	LastRun          *DreamRunView
	RecentRuns       []DreamRunView
}

// MemoryRow is one note row in the Memory list.
type MemoryRow struct {
	Name        string
	File        string
	Href        string
	Description string
	Source      *AgentMark
	Risk        Risk
	Host        string
	Kind        string
	KindClass   string
}

// MemoryList is the view model for the memory.html body.
type MemoryList struct {
	Q          string
	Select     bool
	SelectHref string
	Back       string
	Project    string
	AgentScope *AgentScopeMemoryView
	Total      int
	Hosts      []Choice
	Kinds      []Choice
	KeptBy     *AgentMark
	Rows       []MemoryRow
	IsFiltered bool
}

// Filtered reports whether a search, host, or kind filter is active.
func (m MemoryList) Filtered() bool {
	return m.IsFiltered || m.Q != ""
}

// OutsideNoteRow is one local project memory note outside Mixtape.
type OutsideNoteRow struct {
	File  string
	State string
	Label string
	Key   string
}

// OutsideNoteGroup groups local project memory notes by project.
type OutsideNoteGroup struct {
	Project string
	Folder  string
	Problem string
	Rows    []OutsideNoteRow
}

// StrayNoteRow is one stray memory note outside Mixtape (from an unregistered repo).
type StrayNoteRow struct {
	File    string
	Slug    string
	State   string
	Label   string
	Blocked string
	Key     string
}

// StrayNoteGroup groups stray memory notes by source folder.
type StrayNoteGroup struct {
	Name   string
	Key    string
	Folder string
	Rows   []StrayNoteRow
}

// RemoteOutsideNoteRow is a memory note reported by another paired machine.
type RemoteOutsideNoteRow struct {
	File       string
	Machine    string
	ScopeLabel string
	Shown      string
	State      string
	Note       string
	ProposalID string
	KeepKey    string
}

// OutsideMemoryView holds the Outside Mixtape section on memory.html.
type OutsideMemoryView struct {
	Project    string
	Importable int
	Kept       int
	Groups     []OutsideNoteGroup
	Stray      []StrayNoteGroup
	Remote     []RemoteOutsideNoteRow
}

// MemoryPage is the view model for memory.html.
type MemoryPage struct {
	Page    Page
	V       MemoryList
	Dream   DreamView
	From    ProposalsSection
	Outside OutsideMemoryView
}

// ProposalsPage is the view model for proposals.html.
type ProposalsPage struct {
	Page Page
	From ProposalsSection
}

// LinkRow is one outgoing wiki-link from a memory note.
type LinkRow struct {
	Name   string
	Exists bool
}

// MemoryImport describes the Import action for an outside memory note detail view.
type MemoryImport struct {
	Key        string
	Scope      string
	Differs    bool
	SigninHref string
}

// MemoryDetail is the detail view model for memory_page.html.
type MemoryDetail struct {
	Name        string
	File        string
	CopySlug    string
	Description string
	BodyHTML    template.HTML
	RawMarkdown string
	Risk        Risk
	Source      *AgentMark
	Kind        string
	KindClass   string
	Host        string
	Path        string
	Import      *MemoryImport
	SigninHref  string
	CanDelete   bool
	Links       []LinkRow
	Backlinks   []string
}

// MemoryDetailPage is the view model for memory_page.html.
type MemoryDetailPage struct {
	Page Page
	V    MemoryDetail
}

// MemoryConfirmTarget is one note scheduled for bulk deletion on memory_confirm.html.
type MemoryConfirmTarget struct {
	Name string
	File string
}

// MemoryConfirmPage is the view model for memory_confirm.html.
type MemoryConfirmPage struct {
	Page    Page
	Error   string
	Back    string
	Targets []MemoryConfirmTarget
	Button  string
}
