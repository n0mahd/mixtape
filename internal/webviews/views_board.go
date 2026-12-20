package webviews

import "html/template"

// BoardFilterOption is one option in a compact project or machine <select> on board.html.
type BoardFilterOption struct {
	Value    string
	Label    string
	Selected bool
}

// BoardThreadTurn is one prior user or assistant turn in a thread's collapsible history.
type BoardThreadTurn struct {
	RoleLabel string
	RoleClass string
	TimeLabel string
	BodyHTML  template.HTML
}

// BoardPreviewCard is an image or sandboxed HTML preview attachment on board.html.
type BoardPreviewCard struct {
	KindLabel string
	Title     string
	URL       string
	IsHTML    bool
}

// BoardNeedItem is one Needs-you card in the full-page reader deck on board.html.
type BoardNeedItem struct {
	ID                   string
	ProjectSlug          string
	ProjectTitle         string
	MachineID            string
	MachineName          string
	KindLabel            string
	KindClass            string
	UpdatedLabel         string
	Headline             string
	ContextSnippet       string
	LatestMessageHTML    template.HTML
	EarlierMessages      []BoardThreadTurn
	TotalTurns           int
	Truncated            bool
	Branch               string
	PRURL                string
	PRNumber             *int
	SubagentsLabel       string
	Previews             []BoardPreviewCard
	IsLocalOnlyKind      bool
	LocalOnlyReason      string
	RemoteActionsEnabled bool
	IsThisMachine        bool
	IsWorkflowWait       bool
	WorkflowRunID        string
	WorkflowWaitName     string
	ThreadID             string
	Choices              []string
}

// BoardWorkstreamRow is one active workstream row (with full reader sheet data) on board.html.
type BoardWorkstreamRow struct {
	ReaderKey            string
	ID                   string
	MachineID            string
	MachineName          string
	ProjectSlug          string
	ProjectTitle         string
	Title                string
	PhaseClass           string
	LEDClass             string
	StatusTone           string
	StatusLabel          string
	Branch               string
	OwnedPaths           string
	Verification         string
	Notes                string
	PRURL                string
	PRNumber             *int
	SubagentsLabel       string
	UpdatedLabel         string
	ThreadID             string
	LatestMessageHTML    template.HTML
	EarlierMessages      []BoardThreadTurn
	TotalTurns           int
	Truncated            bool
	Previews             []BoardPreviewCard
	RemoteActionsEnabled bool
	IsThisMachine        bool
}

// BoardThreadItem is one live thread row (with full reader sheet data) on the Running tab.
type BoardThreadItem struct {
	ReaderKey            string
	ThreadID             string
	MachineID            string
	MachineName          string
	ProjectSlug          string
	ProjectTitle         string
	Title                string
	StatusClass          string
	LEDClass             string
	StatusTone           string
	StatusLabel          string
	Branch               string
	UpdatedLabel         string
	PRURL                string
	PRNumber             *int
	SubagentsLabel       string
	LatestMessageHTML    template.HTML
	EarlierMessages      []BoardThreadTurn
	TotalTurns           int
	Truncated            bool
	Previews             []BoardPreviewCard
	RemoteActionsEnabled bool
	IsThisMachine        bool
}

// BoardWorkstreamGroup groups active workstreams by phase on board.html.
type BoardWorkstreamGroup struct {
	Key      string
	Label    string
	Subtitle string
	LEDClass string
	Rows     []BoardWorkstreamRow
}

// BoardDoneItem is one recently completed workstream row on board.html.
type BoardDoneItem struct {
	ProjectSlug  string
	ProjectTitle string
	MachineID    string
	MachineName  string
	Title        string
	PRURL        string
	PROrCommit   string
	CompletedAt  string
}

// BoardMachineRow is one reporting machine row in the Done -> Machines sheet on board.html.
type BoardMachineRow struct {
	MachineID            string
	MachineName          string
	FreshnessClass       string
	FreshnessLabel       string
	LastSeen             string
	ProjectsCount        int
	ThreadsCount         int
	RemoteActionsEnabled bool
	IsThisMachine        bool
	PendingActions       int
}

// BoardReplyResult is one recent remote-action execution result on board.html.
type BoardReplyResult struct {
	OK      bool
	Message string
	When    string
}

// BoardPage is the view model for board.html.
type BoardPage struct {
	Page            Page
	ErrorBanner     string
	ActiveTab       string
	ProjectOptions  []BoardFilterOption
	MachineOptions  []BoardFilterOption
	SelectedProject string
	SelectedMachine string
	MultiMachine    bool
	TotalNeedsCount int
	Needs           []BoardNeedItem
	Groups          []BoardWorkstreamGroup
	RunningThreads  []BoardThreadItem
	Done            []BoardDoneItem
	Machines        []BoardMachineRow
	RecentResults   []BoardReplyResult
}

// NeedsCount returns the number of items waiting on the owner in the active filter view.
func (p BoardPage) NeedsCount() int {
	return len(p.Needs)
}

// RunningCount returns the number of active workstreams and live threads in the active filter view.
func (p BoardPage) RunningCount() int {
	n := len(p.RunningThreads)
	for _, g := range p.Groups {
		n += len(g.Rows)
	}
	return n
}

// DoneCount returns the number of recently completed items in the active filter view.
func (p BoardPage) DoneCount() int {
	return len(p.Done)
}

// ShowProjectFilter returns true only when at least 2 distinct projects exist.
func (p BoardPage) ShowProjectFilter() bool {
	return len(p.ProjectOptions) > 2
}

// ShowMachineFilter returns true only when at least 2 distinct machines exist.
func (p BoardPage) ShowMachineFilter() bool {
	return len(p.MachineOptions) > 2
}

// HasActiveFilters reports whether a project or machine filter is currently applied.
func (p BoardPage) HasActiveFilters() bool {
	return p.SelectedProject != "" || p.SelectedMachine != ""
}
