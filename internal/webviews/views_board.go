package webviews

import "html/template"

// BoardFilterOption is one option in a compact project or machine <select> on board.html.
type BoardFilterOption struct {
	Value    string
	Label    string
	Selected bool
}

// BoardFeatureSummary is one calm Level 1 feature progress card on the Running tab.
type BoardFeatureSummary struct {
	Slug        string
	Title       string
	StatusLabel string // "Live", "Ready to deploy", "In progress"
	Tone        string // "live", "deploy", "progress"
	DoneCount   int
	TotalCount  int
	Selected    bool
}

// BoardActiveLock is one plain-English busy resource entry inside the Activity drawer.
type BoardActiveLock struct {
	ResourceLabel string
	ShortLabel    string
	TaskLabel     string
	TTLLabel      string
	ExpiresUnix   int64
}

// BoardAgentNoteSegment is a plain text or masked-token span inside an agent note body.
type BoardAgentNoteSegment struct {
	Text     string
	IsMasked bool
}

// BoardAgentNote is one plain-English agent note inside the Activity drawer.
type BoardAgentNote struct {
	TopicLabel string
	TimeLabel  string
	TimeUnix   int64
	Segments   []BoardAgentNoteSegment
	Redacted   bool
}

// BoardThreadTurn is one prior user or assistant turn in a thread's collapsible history.
type BoardThreadTurn struct {
	MessageID string
	RoleLabel string
	RoleClass string
	TimeLabel string
	TimeUnix  int64
	BodyHTML  template.HTML
}

// BoardPreviewCard is an image or sandboxed HTML preview attachment on board.html.
type BoardPreviewCard struct {
	KindLabel string
	Title     string
	URL       string
	IsHTML    bool
}

// BoardNeedItem is one Needs-you card in the uncluttered single-focus deck on board.html.
type BoardNeedItem struct {
	ID                   string
	ProjectSlug          string
	ProjectTitle         string
	FeatureSlug          string
	FeatureTitle         string
	MachineID            string
	MachineName          string
	KindLabel            string
	KindClass            string
	UpdatedLabel         string
	UpdatedUnix          int64
	Headline             string
	ContextSnippet       string
	EnvironmentID        string
	LatestMessageID      string
	LatestMessageRole    string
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
	Hydrated             bool
	HubURL               string
}

// BoardWorkstreamRow is one active, ready-to-deploy, or up-next row (with full reader sheet data) on board.html.
type BoardWorkstreamRow struct {
	ReaderKey            string
	ID                   string
	MachineID            string
	MachineName          string
	ProjectSlug          string
	ProjectTitle         string
	FeatureSlug          string
	FeatureTitle         string
	Title                string
	PhaseClass           string
	LEDClass             string
	StatusTone           string
	StatusLabel          string
	Branch               string
	Verification         string
	Notes                string
	PRURL                string
	PRNumber             *int
	SubagentsLabel       string
	UpdatedLabel         string
	UpdatedUnix          int64
	ThreadID             string
	EnvironmentID        string
	LatestMessageID      string
	LatestMessageRole    string
	LatestMessageHTML    template.HTML
	EarlierMessages      []BoardThreadTurn
	TotalTurns           int
	Truncated            bool
	Previews             []BoardPreviewCard
	RemoteActionsEnabled bool
	IsThisMachine        bool
	HubURL               string
}

// BoardThreadItem is one live thread row (with full reader sheet data) on the Running tab.
type BoardThreadItem struct {
	ReaderKey            string
	ThreadID             string
	MachineID            string
	MachineName          string
	ProjectSlug          string
	ProjectTitle         string
	FeatureSlug          string
	FeatureTitle         string
	Title                string
	StatusClass          string
	LEDClass             string
	StatusTone           string
	StatusLabel          string
	Branch               string
	UpdatedLabel         string
	UpdatedUnix          int64
	PRURL                string
	PRNumber             *int
	SubagentsLabel       string
	EnvironmentID        string
	LatestMessageID      string
	LatestMessageRole    string
	LatestMessageHTML    template.HTML
	EarlierMessages      []BoardThreadTurn
	TotalTurns           int
	Truncated            bool
	Previews             []BoardPreviewCard
	RemoteActionsEnabled bool
	IsThisMachine        bool
	HubURL               string
}

// BoardDoneItem is one shipped & live item (with compact detail reader sheet) on board.html.
type BoardDoneItem struct {
	ReaderKey     string
	ProjectSlug   string
	ProjectTitle  string
	FeatureSlug   string
	FeatureTitle  string
	MachineID     string
	MachineName   string
	Title         string
	ReleaseLabel  string
	Verification  string
	Summary       string
	PRURL         string
	PROrCommit    string
	CompletedAt   string
	CompletedUnix int64
}

// BoardMachineRow is one reporting machine row in the Done -> Machines sheet on board.html.
type BoardMachineRow struct {
	MachineID            string
	MachineName          string
	FreshnessClass       string
	FreshnessLabel       string
	LastSeen             string
	LastSeenUnix         int64
	ProjectsCount        int
	ThreadsCount         int
	RemoteActionsEnabled bool
	IsThisMachine        bool
	PendingActions       int
}

// BoardReplyResult is one recent remote-action execution result on board.html.
type BoardReplyResult struct {
	OK       bool
	Message  string
	When     string
	WhenUnix int64
}

// BoardPage is the view model for board.html.
type BoardPage struct {
	Page                 Page
	BoardEmbed           bool
	EmbedTheme           string
	BoardEventsURL       string
	HubBoardOrigin       string
	ErrorBanner          string
	ActiveTab            string
	ProjectOptions       []BoardFilterOption
	MachineOptions       []BoardFilterOption
	SelectedProject      string
	SelectedMachine      string
	SelectedFeature      string
	SelectedFeatureTitle string
	ActiveNeedID         string
	OpenReaderKey        string
	MultiMachine         bool
	MultiProject         bool
	TotalNeedsCount      int
	FeatureSummaries     []BoardFeatureSummary
	ActiveLocks          []BoardActiveLock
	AgentNotes           []BoardAgentNote
	ActivityBusyLabel    string
	Needs                []BoardNeedItem
	ReadyToDeploy        []BoardWorkstreamRow
	WorkingRows          []BoardWorkstreamRow
	RunningThreads       []BoardThreadItem
	UpNext               []BoardWorkstreamRow
	Done                 []BoardDoneItem
	Machines             []BoardMachineRow
	RecentResults        []BoardReplyResult
}

// NeedsCount returns the number of items waiting on the owner in the active filter view.
func (p BoardPage) NeedsCount() int {
	return len(p.Needs)
}

// WorkingNowCount returns the combined count of active workstreams and live threads.
func (p BoardPage) WorkingNowCount() int {
	return len(p.WorkingRows) + len(p.RunningThreads)
}

// HasWorkingNow reports whether there is at least one active workstream or live thread.
func (p BoardPage) HasWorkingNow() bool {
	return len(p.WorkingRows) > 0 || len(p.RunningThreads) > 0
}

// RunningCount returns the number of Ready-to-deploy and Working-now items.
func (p BoardPage) RunningCount() int {
	return len(p.ReadyToDeploy) + len(p.WorkingRows) + len(p.RunningThreads)
}

// HasAnyRunningContent reports whether the Running tab has any items (including Up next).
func (p BoardPage) HasAnyRunningContent() bool {
	return len(p.ReadyToDeploy) > 0 || len(p.WorkingRows) > 0 || len(p.RunningThreads) > 0 || len(p.UpNext) > 0
}

// DoneCount returns the number of shipped & live items in the active filter view.
func (p BoardPage) DoneCount() int {
	return len(p.Done)
}

// HasFeatureSummaries reports whether Level 1 feature progress cards should render.
func (p BoardPage) HasFeatureSummaries() bool {
	return len(p.FeatureSummaries) > 0
}

// ShowActivity reports whether the quiet Activity button and slide-over drawer should render.
func (p BoardPage) ShowActivity() bool {
	return len(p.ActiveLocks) > 0 || len(p.AgentNotes) > 0
}

// HasBusyLocks reports whether at least one exclusive lock is currently active.
func (p BoardPage) HasBusyLocks() bool {
	return len(p.ActiveLocks) > 0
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
