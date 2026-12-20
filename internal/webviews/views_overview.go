package webviews

import "fmt"

// NoticeCategory groups Home's "To review" notices by priority.
type NoticeCategory string

const (
	// NoticeCategorySync marks sync pauses, failures, or passkey-tap updates.
	NoticeCategorySync NoticeCategory = "sync"
	// NoticeCategoryAttention marks flags, broken hooks, config problems, or agent issues.
	NoticeCategoryAttention NoticeCategory = "attention"
	// NoticeCategoryIncoming marks machine proposals, outside items, or held skill updates.
	NoticeCategoryIncoming NoticeCategory = "incoming"
)

// Tile is one summary count card on the Home page.
type Tile struct {
	Stripe string
	Label  string
	Count  int
	Detail string
	Href   string
}

// ProblemRow is a catalog or hook configuration problem shown in To review.
type ProblemRow struct {
	Path    string
	Message string
}

// FlaggedItem is one content-scanner flagged item in Home's To review.
type FlaggedItem struct {
	What    string
	Name    string
	Summary string
	Href    string
}

// Notice is one actionable row in Home's To review.
type Notice struct {
	Text     string
	Href     string
	Action   string
	Category NoticeCategory
}

// HookRepairRow describes a hook calling a script outside Mixtape.
type HookRepairRow struct {
	Name   string
	Action string
	Script string
	Why    string
}

// Overview holds Home's tiles, problems, repairs, flagged items, and notices.
type Overview struct {
	Tiles    []Tile
	Problems []ProblemRow
	Notices  []Notice
	Repairs  []HookRepairRow
	Flagged  []FlaggedItem
}

// NoticesIn returns notices matching the given category.
func (o Overview) NoticesIn(category NoticeCategory) []Notice {
	var out []Notice
	for _, n := range o.Notices {
		if n.Category == category {
			out = append(out, n)
		}
	}
	return out
}

// BoardOverviewBanner is the "Needs you" banner shown at the top of Home when Work Board
// items await owner input.
type BoardOverviewBanner struct {
	Count       int
	TopHeadline string
	TopContext  string
}

// Heading formats the banner count heading.
func (b BoardOverviewBanner) Heading() string {
	if b.Count == 1 {
		return "1 workstream needs you"
	}
	return fmt.Sprintf("%d workstreams need you", b.Count)
}

// OfferKind selects the CTA rendered on a Get started step.
type OfferKind string

const (
	// OfferNone renders no CTA button.
	OfferNone OfferKind = ""
	// OfferLink renders an anchor link with Label and Href.
	OfferLink OfferKind = "link"
	// OfferVerify renders the passkey "Turn on sync" button.
	OfferVerify OfferKind = "verify"
)

// StartStep is one numbered step in the Get started sheet.
type StartStep struct {
	Num       int
	Title     string
	Detail    string
	Done      bool
	Warn      bool
	Primary   bool
	OfferKind OfferKind
	OfferLbl  string
	OfferHref string
}

// StartGuide is the Get started checklist on a fresh hub.
type StartGuide struct {
	Done  int
	Steps []StartStep
}

// Verifies reports whether any step uses the passkey delegation unlock button.
func (g StartGuide) Verifies() bool {
	for _, s := range g.Steps {
		if s.OfferKind == OfferVerify {
			return true
		}
	}
	return false
}

// SyncNoticeKind selects which sync notice row renders in Home's To review.
type SyncNoticeKind string

const (
	// SyncNoticePaused means background sync is paused.
	SyncNoticePaused SyncNoticeKind = "paused"
	// SyncNoticeOff means background sync needs one passkey check.
	SyncNoticeOff SyncNoticeKind = "off"
	// SyncNoticeNeedsTap means a passkey-signed update waits to be sent.
	SyncNoticeNeedsTap SyncNoticeKind = "needs-tap"
	// SyncNoticeFailed means the last background sync round failed to push.
	SyncNoticeFailed SyncNoticeKind = "failed"
)

// SyncNotice is the sync status item inside Home's To review.
type SyncNotice struct {
	Kind SyncNoticeKind
	Text string
}

// Sends reports whether the notice triggers a passkey Send ceremony.
func (n SyncNotice) Sends() bool {
	return n.Kind == SyncNoticeNeedsTap
}

// HeldUpdate is a GitHub skill update held back for owner review.
type HeldUpdate struct {
	Name   string
	Href   string
	Reason string
	Source string
	Flags  []string
}

// OverviewPage is the view model for overview.html.
type OverviewPage struct {
	Page       Page
	V          Overview
	BoardNeeds *BoardOverviewBanner
	Start      *StartGuide
	SyncNotice *SyncNotice
	Held       []HeldUpdate
}

// ReviewCount returns the total number of items waiting in To review.
func (p OverviewPage) ReviewCount() int {
	n := len(p.V.Flagged) + len(p.V.Notices) + len(p.V.Problems) + len(p.V.Repairs) + len(p.Held)
	if p.SyncNotice != nil {
		n++
	}
	return n
}

// HasSync reports whether To review contains any sync-group items.
func (p OverviewPage) HasSync() bool {
	if p.SyncNotice != nil {
		return true
	}
	return len(p.V.NoticesIn(NoticeCategorySync)) > 0
}

// HasAttention reports whether To review contains any attention-group items.
func (p OverviewPage) HasAttention() bool {
	return len(p.V.Flagged) > 0 || len(p.V.Repairs) > 0 || len(p.V.Problems) > 0 || len(p.V.NoticesIn(NoticeCategoryAttention)) > 0
}

// HasIncoming reports whether To review contains any incoming-group items.
func (p OverviewPage) HasIncoming() bool {
	return len(p.Held) > 0 || len(p.V.NoticesIn(NoticeCategoryIncoming)) > 0
}

// ShowReviewGroups reports whether at least two review groups are populated.
func (p OverviewPage) ShowReviewGroups() bool {
	groups := 0
	if p.HasSync() {
		groups++
	}
	if p.HasAttention() {
		groups++
	}
	if p.HasIncoming() {
		groups++
	}
	return groups >= 2
}

// DiffLine is one colored line in a unified diff block.
type DiffLine struct {
	Class string
	Text  string
}

// FactPair is a key/value entry in a <dl class="facts"> block.
type FactPair struct {
	Key   string
	Value string
}

// ReviewKeyRow is an added or removed owner passkey shown on send_review.html.
type ReviewKeyRow struct {
	Added bool
	Text  string
}

// ReviewBuildRow is an updated mxtp binary digest shown on send_review.html.
type ReviewBuildRow struct {
	Target string
	Text   string
}

// ReviewFileView is one file preview inside a new hook on send_review.html.
type ReviewFileView struct {
	Name string
	Text string
	Note string
}

// ReviewHookRow is one new or changed hook shown on send_review.html.
type ReviewHookRow struct {
	New         bool
	Name        string
	Place       string
	Description string
	When        string
	Matcher     string
	Link        string
	NotRunnable bool
	Carries     []string
	Outside     []string
	Machines    string
	Files       []ReviewFileView
	Diff        []DiffLine
}

// ReviewMCPRow is one new or changed MCP server shown on send_review.html.
type ReviewMCPRow struct {
	New         bool
	Name        string
	Description string
	Flag        string
	Notes       []string
	Facts       []FactPair
	Diff        []DiffLine
}

// ReviewFlaggedFile is a scanner-flagged file shown on send_review.html.
type ReviewFlaggedFile struct {
	Name string
	Risk Risk
}

// SendReviewPage is the view model for send_review.html.
type SendReviewPage struct {
	Page       Page
	ID         string
	Next       string
	Back       string
	Code       string
	Keys       []ReviewKeyRow
	Trusted    []string
	Builds     []ReviewBuildRow
	BuildsNum  string
	Hooks      []ReviewHookRow
	HooksNum   string
	ShowHooks  bool
	MCP        []ReviewMCPRow
	MCPNum     string
	Flagged    []ReviewFlaggedFile
	FlaggedNum string
	Others     *OthersView
}

// SendCheckPage is the view model for send_check.html.
type SendCheckPage struct {
	Page Page
}

// EditPage is the view model for edit.html.
type EditPage struct {
	Page       Page
	Shown      string
	Base       string
	Back       string
	Text       string
	Error      string
	Note       string
	SendOnSave bool
	Preview    bool
}

// CompareFileRow is one file comparison status row on compare.html.
type CompareFileRow struct {
	Name  string
	State string
	Label string
}

// CompareTextBlock is a side-by-side text comparison block on compare.html.
type CompareTextBlock struct {
	Num   string
	Name  string
	Left  string
	Right string
}

// CompareView holds the comparison data for compare.html.
type CompareView struct {
	Files []CompareFileRow
	Texts []CompareTextBlock
	Left  string
	Right string
	Key   string
	Take  string
	Back  string
}

// ComparePage is the view model for compare.html.
type ComparePage struct {
	Page Page
	V    CompareView
}

// ConfirmPage is the view model for confirm.html (bulk skill actions).
type ConfirmPage struct {
	Page   Page
	Error  string
	Back   string
	Lines  []string
	Notes  []string
	Action string
	Skills []string
	Agent  string
	To     string
	Button string
	Danger bool
}

// TidyOutsideRow is an outside skill choice row on tidy.html.
type TidyOutsideRow struct {
	Name    string
	Source  string
	Field   string
	Key     string
	LeftOut string
}

// TidyLinkRow is a name + href row (e.g., differs copy on tidy.html).
type TidyLinkRow struct {
	Name string
	Href string
}

// TidyDuplicateRow is a duplicate project/global skill row on tidy.html.
type TidyDuplicateRow struct {
	Name    string
	Note    string
	Compare string
	Field   string
	ID      string
}

// TidyCheckRow is a checkbox action row (Claude-only move or re-enable) on tidy.html.
type TidyCheckRow struct {
	ID       string
	Name     string
	Note     string
	Disabled bool
}

// TidyProjectSection groups per-project tidy choices on tidy.html.
type TidyProjectSection struct {
	Num         string
	Name        string
	Duplicates  []TidyDuplicateRow
	ClaudeOnly  []TidyCheckRow
	SwitchedOff []TidyCheckRow
}

// TidyView holds all tidy choices for tidy.html.
type TidyView struct {
	Outside  []TidyOutsideRow
	Differs  []TidyLinkRow
	Projects []TidyProjectSection
}

// IsEmpty reports whether there is nothing to tidy.
func (t TidyView) IsEmpty() bool {
	return len(t.Outside) == 0 && len(t.Differs) == 0 && len(t.Projects) == 0
}

// TidyPage is the view model for tidy.html.
type TidyPage struct {
	Page Page
	V    TidyView
}

// UpdateRow is one GitHub-tracked skill row on updates.html.
type UpdateRow struct {
	Name         string
	HomeKey      string
	State        string
	Source       string
	Problem      bool
	AutoUpdates  bool
	AutoOverride string
	Href         string
}

// UpdatesPage is the view model for updates.html.
type UpdatesPage struct {
	Page          Page
	Updatable     int
	AutoUpdateAll bool
	SendOnSave    bool
	Checked       string
	LeftOut       int
	Rows          []UpdateRow
}

// UpdateFileView is one changed file inside update.html.
type UpdateFileView struct {
	N      int
	Path   string
	Change string
	Fate   string
	Clash  bool
	Note   string
	Lines  []DiffLine
}

// UpdatePage is the view model for update.html.
type UpdatePage struct {
	Page        Page
	Source      string
	State       string
	Checked     bool
	CanApply    bool
	SendOnSave  bool
	Action      string
	LocalPin    string
	UpstreamPin string
	Files       []UpdateFileView
	LockNote    string
}

// UpdatesAllRow is one skill row on updates_all.html.
type UpdatesAllRow struct {
	Index       *int
	IsConflict  bool
	LocalPin    string
	UpstreamPin string
	Key         string
	Name        string
	ClassLabel  string
	Detail      string
	Source      string
	Short       string
	Href        string
	Flags       []string
}

// UpdatesAllPage is the view model for updates_all.html.
type UpdatesAllPage struct {
	Page       Page
	Checked    bool
	Applicable int
	Conflicts  int
	Flagged    int
	Errors     int
	SendOnSave bool
	SyncActive bool
	Rows       []UpdatesAllRow
}

// TargetOption is a value/label option for skill install targets on add_github.html.
type TargetOption struct {
	Value string
	Label string
}

// DiscoveredSkillRow is one discovered GitHub skill on add_github.html.
type DiscoveredSkillRow struct {
	Slug          string
	Folder        string
	Description   string
	TreeSHA       string
	FileCount     int
	AlreadyExists bool
	Flags         []string
	GitHubURL     string
}

// RejectedFolderRow is one refused folder on add_github.html.
type RejectedFolderRow struct {
	Folder string
	Reason string
}

// AddGitHubPage is the view model for add_github.html.
type AddGitHubPage struct {
	Page              Page
	Error             string
	RepoInput         string
	GitRef            string
	Target            string
	Targets           []TargetOption
	DiscoveredRepo    string
	DiscoveredRef     string
	DiscoveredSubpath string
	Truncated         bool
	SendOnSave        bool
	Skills            []DiscoveredSkillRow
	Rejected          []RejectedFolderRow
}

// SelectableCount returns the number of discovered skills not already in Mixtape.
func (p AddGitHubPage) SelectableCount() int {
	n := 0
	for _, s := range p.Skills {
		if !s.AlreadyExists {
			n++
		}
	}
	return n
}

// InitialSelected returns the number of clean, selectable skills pre-ticked by default.
func (p AddGitHubPage) InitialSelected() int {
	n := 0
	for _, s := range p.Skills {
		if !s.AlreadyExists && len(s.Flags) == 0 {
			n++
		}
	}
	return n
}
