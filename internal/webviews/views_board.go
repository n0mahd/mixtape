package webviews

// BoardFilterChip is one project or machine filter link on board.html.
type BoardFilterChip struct {
	Value     string
	Label     string
	Href      string
	Active    bool
	Freshness string
}

// BoardPreviewCard is an image or sandboxed HTML preview attachment on board.html.
type BoardPreviewCard struct {
	KindLabel string
	Title     string
	URL       string
	IsHTML    bool
}

// BoardNeedItem is one Needs-you card in the card stack on board.html.
type BoardNeedItem struct {
	ID                   string
	ProjectSlug          string
	ProjectTitle         string
	MachineID            string
	MachineName          string
	KindLabel            string
	UpdatedLabel         string
	Headline             string
	ContextSnippet       string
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

// BoardWorkstreamRow is one active workstream row on board.html.
type BoardWorkstreamRow struct {
	ID           string
	MachineID    string
	MachineName  string
	ProjectSlug  string
	ProjectTitle string
	Title        string
	PhaseClass   string
	LEDClass     string
	StatusTone   string
	StatusLabel  string
	Preview      *BoardPreviewCard
	Branch       string
	OwnedPaths   string
	Verification string
	Notes        string
	PRURL        string
	PRNumber     *int
}

// BoardWorkstreamGroup groups active workstreams by project/phase on board.html.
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
	Title        string
	PRURL        string
	PROrCommit   string
	CompletedAt  string
}

// BoardMachineRow is one reporting machine row at the bottom of board.html.
type BoardMachineRow struct {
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
	Page                 Page
	ErrorBanner          string
	ProjectFilters       []BoardFilterChip
	MachineFilters       []BoardFilterChip
	SelectedProject      string
	MultiMachine         bool
	HasActiveWorkstreams bool
	Needs                []BoardNeedItem
	Groups               []BoardWorkstreamGroup
	Done                 []BoardDoneItem
	Machines             []BoardMachineRow
	RecentResults        []BoardReplyResult
}

// NeedsCount returns the number of items waiting on the owner.
func (p BoardPage) NeedsCount() int {
	return len(p.Needs)
}

// DeckClass returns the stack CSS class matching the number of queued Needs items.
func (p BoardPage) DeckClass() string {
	switch len(p.Needs) {
	case 0, 1:
		return "needs-deck"
	case 2:
		return "needs-deck deck-2"
	default:
		return "needs-deck deck-3"
	}
}
