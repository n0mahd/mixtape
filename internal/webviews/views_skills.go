package webviews

import (
	"html/template"
	"net/url"
)

// SkillMachineMeta is the compact machine summary badge on a skill row.
type SkillMachineMeta struct {
	Text  string
	Title string
}

// SkillDrawerMachines is the machine availability summary inside a skill drawer.
type SkillDrawerMachines struct {
	Headline   string
	Detail     string
	ManageHref string
}

// SkillMachineRow is one per-machine toggle row on the skill detail page.
type SkillMachineRow struct {
	Name         string
	Hub          bool
	Subtitle     string
	Active       bool
	NextMode     string
	FlipOnValue  string
	FlipOffValue string
}

// SkillMachines holds the Machines accordion state on the skill detail page.
type SkillMachines struct {
	Show       bool
	Open       bool
	Summary    string
	Helper     string
	ResetLabel string
	Rows       []SkillMachineRow
}

// SkillRow is one skill entry on the Skills list page.
type SkillRow struct {
	Name            string
	Home            string
	Href            string
	Description     string
	ScopeLabel      string
	ToolTag         string
	UpdateBadge     string
	UpdateBadgeTone string
	Source          string
	DisplaySource   string
	Author          string
	Homepage        string
	GitHubURL       string
	Path            string
	Files           int
	AlsoGlobal      bool
	Conflict        bool
	Flag            string
	Reasons         []string
	Risk            Risk
	All             bool
	Marks           []AgentMark
	Agents          []AgentState
	MachineMeta     *SkillMachineMeta
	DrawerMachines  *SkillDrawerMachines
}

// Key returns the checkbox/hidden-field identifier `home/name`.
func (r SkillRow) Key() string {
	return r.Home + "/" + r.Name
}

// OtherReasons returns reasons beyond those already rendered in Risk.Items.
func (r SkillRow) OtherReasons() []string {
	n := len(r.Risk.Items)
	if n >= len(r.Reasons) {
		return nil
	}
	return r.Reasons[n:]
}

// HasProvenance reports whether the drawer has provenance metadata to display.
func (r SkillRow) HasProvenance() bool {
	return r.ToolTag != "" || r.DisplaySource != "" || r.Author != "" || r.Homepage != ""
}

// SkillGroup groups skills installed from the same GitHub source inside a section.
type SkillGroup struct {
	ID              string
	Source          string
	AutoLabel       string
	AutoLive        bool
	UpdatesCount    int
	EnabledCount    int
	OffCount        int
	ToggleableCount int
	Collapsed       bool
	Rows            []SkillRow
}

// SkillSection is one collapsible section on the Skills list page.
type SkillSection struct {
	ID     string
	Num    string
	Title  string
	Rows   []SkillRow
	Notice string
	Groups []SkillGroup
}

// AllRows returns every row in the section (ungrouped rows followed by grouped rows).
func (s SkillSection) AllRows() []SkillRow {
	total := len(s.Rows)
	for _, g := range s.Groups {
		total += len(g.Rows)
	}
	out := make([]SkillRow, 0, total)
	out = append(out, s.Rows...)
	for _, g := range s.Groups {
		out = append(out, g.Rows...)
	}
	return out
}

// Shown returns the total number of displayed rows in the section.
func (s SkillSection) Shown() int {
	n := len(s.Rows)
	for _, g := range s.Groups {
		n += len(g.Rows)
	}
	return n
}

// InMixtape reports whether the section holds Mixtape-managed skills.
func (s SkillSection) InMixtape() bool {
	return s.ID != "outside"
}

// IsProject reports whether the section lists a project's own skills.
func (s SkillSection) IsProject() bool {
	return s.InMixtape() && s.ID != "global" && s.ID != "github"
}

// SkillsList is the view model for the Skills list body.
type SkillsList struct {
	Sections       []SkillSection
	Total          int
	Q              string
	Attention      bool
	AttentionCount int
	AttentionHref  string
	Select         bool
	SelectHref     string
	NewHref        string
	Agents         []Choice
	Destinations   []Choice
	Back           string
	BackEnc        string
	DrawerQuery    string
}

// OpenHref returns the Skills list URL with the given row key opened.
func (s SkillsList) OpenHref(key string) string {
	sep := "?"
	if len(s.Back) > 0 && containsChar(s.Back, '?') {
		sep = "&"
	}
	return s.Back + sep + "open=" + url.QueryEscape(key)
}

func containsChar(s string, c byte) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return true
		}
	}
	return false
}

// PlaceAgentSwitch is one per-agent switch inside skill_place.html.
type PlaceAgentSwitch struct {
	ID     string
	Name   string
	Icon   template.HTML
	On     bool
	Locked string
	Note   string
}

// PlaceProjectChoice is one project checkbox/option inside skill_place.html.
type PlaceProjectChoice struct {
	Name    string
	Checked bool
}

// SkillPlace holds the "Who gets it" placement controls for a skill.
type SkillPlace struct {
	DOM       string
	Name      string
	Key       string
	Action    string
	Back      string
	MoveBack  string
	Scope     string
	Send      bool
	AllOn     bool
	Summary   string
	Focus     bool
	Problem   string
	Badge     string
	UseMode   string
	Current   string
	Signin    string
	CanEdit   bool
	ShowLogin bool
	Switches  []PlaceAgentSwitch
	Projects  []PlaceProjectChoice
}

// CanChange reports whether the owner can toggle switches on this placement block.
func (p SkillPlace) CanChange() bool {
	return p.CanEdit
}

// CanSignIn reports whether the "Sign in to change who gets it" prompt should be shown.
func (p SkillPlace) CanSignIn() bool {
	return p.ShowLogin
}

// ListPlace indexes per-row placement controls and lazy/open drawer state on the Skills list.
type ListPlace struct {
	Rows    map[string]*SkillPlace
	Open    map[string]bool
	LazyAll bool
}

// Row looks up the placement controls for a skill href.
func (lp ListPlace) Row(href string) *SkillPlace {
	if href == "" || lp.Rows == nil {
		return nil
	}
	return lp.Rows[href]
}

// IsOpen reports whether the given skill href's drawer starts open.
func (lp ListPlace) IsOpen(href string) bool {
	if href == "" || lp.Open == nil {
		return false
	}
	return lp.Open[href]
}

// Lazy reports whether the given skill row's drawer is fetched lazily on expand.
func (lp ListPlace) Lazy(r SkillRow) bool {
	if !lp.LazyAll || r.Href == "" {
		return false
	}
	return !lp.IsOpen(r.Href)
}

// AutoUpdateRow holds the per-skill auto-update switch state inside a skill drawer.
type AutoUpdateRow struct {
	Scope      string
	On         bool
	Overridden bool
}

// State returns the human-readable auto-update switch label matching Rust.
func (a AutoUpdateRow) State() string {
	if a.Overridden {
		if a.On {
			return "On (override)"
		}
		return "Off (override)"
	}
	if a.On {
		return "On · follows the default"
	}
	return "Off · follows the default"
}

// AutoUpdatesList maps skill keys to their auto-update switch state.
type AutoUpdatesList struct {
	Send bool
	Rows map[string]*AutoUpdateRow
}

// Row looks up a skill's auto-update state by key (`home/name`).
func (a AutoUpdatesList) Row(key string) *AutoUpdateRow {
	if a.Rows == nil {
		return nil
	}
	return a.Rows[key]
}

// OutsideSkillRow is a hub-local outside skill row in outside_skills.html.
type OutsideSkillRow struct {
	Name        string
	Key         string
	State       string
	Flag        string
	Source      string
	SourceTitle string
	LeftOut     string
	Project     string
	Compare     string
	All         bool
	Marks       []AgentMark
}

// RemoteOutsideSkillRow is a paired-machine outside skill row in outside_skills.html.
type RemoteOutsideSkillRow struct {
	Name        string
	Machine     string
	ToolLabel   string
	Description string
	State       string
	Path        string
	Target      string
	HasScripts  bool
	Note        string
	HasFlags    bool
	HasSecret   bool
	ProposalID  string
	KeepKey     string
	All         bool
	Marks       []AgentMark
}

// BuiltInSkillRow is an agent/tool built-in skill row in outside_skills.html.
type BuiltInSkillRow struct {
	Name        string
	State       string
	Flag        string
	Source      string
	SourceTitle string
	Note        string
	Path        string
	Key         string
	CanCopy     bool
	All         bool
	Marks       []AgentMark
}

// OutsideSkillsView holds the Outside Mixtape + Agent & tool skills sections on skills.html.
type OutsideSkillsView struct {
	Show             bool
	Tidy             string
	MixtapeBuiltins  int
	Kept             int
	Importable       int
	RemoteImportable int
	Rows             []OutsideSkillRow
	Remote           []RemoteOutsideSkillRow
	BuiltIn          []BuiltInSkillRow
}

// SkillsPage is the view model for skills.html.
type SkillsPage struct {
	Page          Page
	V             SkillsList
	Place         ListPlace
	Auto          AutoUpdatesList
	Outside       OutsideSkillsView
	Proposals     ProposalsSection
	AddGitHubHref string
}

// SkillRowData passes row context into skill_row.html and skill_drawer.html.
type SkillRowData struct {
	Page     Page
	V        SkillsList
	Place    ListPlace
	PlaceRow *SkillPlace
	Auto     AutoUpdatesList
	R        SkillRow
}

// SkillDrawerFragment is the view model for skill_drawer_fragment.html.
type SkillDrawerFragment struct {
	Page  Page
	V     SkillsList
	Place ListPlace
	Auto  AutoUpdatesList
	R     SkillRow
}

// SkillFileEntry is one entry in a skill's Files tree (skill_files.html).
type SkillFileEntry struct {
	Href   string
	Rel    string
	Dir    string
	Leaf   string
	Script bool
}

// SkillFilesView holds the Files section of a skill detail page.
type SkillFilesView struct {
	Base       string
	Scripts    []string
	Entries    []SkillFileEntry
	Truncated  bool
	Folder     string
	AddHref    string
	DeleteHref string
}

// SkillDetail is the detail view model for skill.html.
type SkillDetail struct {
	Name         string
	Home         string
	Description  string
	BodyHTML     template.HTML
	RawMarkdown  string
	CopySlug     string
	LivesIn      string
	Path         string
	ToolTag      string
	Source       string
	Author       string
	Homepage     string
	GitHubURL    string
	Requires     []string
	DeclaredName string
	Risk         Risk
	Agents       []AgentState
	Machines     SkillMachines
}

// SkillPage is the view model for skill.html.
type SkillPage struct {
	Page       Page
	V          SkillDetail
	P          SkillPlace
	Files      SkillFilesView
	Differs    []string
	UpdateHref string
}

// SkillPlaceData wraps Page + SkillPlace for skill_place.html.
type SkillPlaceData struct {
	Page Page
	P    SkillPlace
}

// SkillPlaceStepPage is the view model for skill_place_step.html.
type SkillPlaceStepPage struct {
	Page     Page
	Refused  string
	BackHref string
}

// SkillFilePage is the view model for skill_file.html.
type SkillFilePage struct {
	Page       Page
	HTML       template.HTML
	Text       string
	Script     bool
	Notice     string
	Skill      string
	SkillHref  string
	Shown      string
	RenameHref string
	DeleteHref string
}

// SkillFileChangePage is the view model for skill_file_change.html.
type SkillFileChangePage struct {
	Page    Page
	Blocked bool
	Stage   string
	Action  string
	Op      string
	Error   string
	Path    string
	Folder  string
	Text    string
	To      string
	Cancel  string
	Lines   []string
	Notes   []string
	Button  string
	Danger  bool
	Note    string
}

// SkillNewPage is the view model for skill_new.html.
type SkillNewPage struct {
	Page        Page
	Error       string
	Name        string
	Description string
	Max         int
	Place       string
	Project     string
}
