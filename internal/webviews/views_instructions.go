package webviews

import "html/template"

// ActionLink is a label/href pair used for instruction action links.
type ActionLink struct {
	Label string
	Href  string
}

// InstructionSwitch is one per-agent switch inside instruction_place.html.
type InstructionSwitch struct {
	ID         string
	Name       string
	Icon       template.HTML
	On         bool
	NextMode   string
	Locked     string
	CanSilence bool
	Class      string
	State      string
	BridgeHint string
}

// InstructionReader is an uninstalled agent reader line inside instruction_place.html.
type InstructionReader struct {
	Icon  template.HTML
	Name  string
	State string
	Class string
}

// InstructionPlace holds the "Who reads it" controls for an instruction file.
type InstructionPlace struct {
	DOM         string
	Action      string
	Back        string
	FileName    string
	Signin      string
	Problem     string
	Switches    []InstructionSwitch
	Uninstalled []InstructionReader
}

// InstructionPlaceData wraps Page + InstructionPlace for instruction_place.html.
type InstructionPlaceData struct {
	Page Page
	P    InstructionPlace
}

// InstructionRow is one instruction file row on instructions.html.
type InstructionRow struct {
	DOM        string
	Name       string
	ScopeLabel string
	Href       string
	Editable   bool
	Flag       string
	Risk       Risk
	SizeLabel  string
	SizeTitle  string
	SizeWarn   bool
	Marks      []AgentMark
	Place      InstructionPlace
}

// InstructionSection groups instruction rows (Global, project, etc.).
type InstructionSection struct {
	Num     string
	Title   string
	Empty   string
	Rows    []InstructionRow
	Actions []ActionLink
}

// OwnRow is an agent's own local instruction file on instructions.html.
type OwnRow struct {
	Agent string
	Href  string
	Shown string
	Note  string
	Icon  template.HTML
}

// RemoteOwnRow is a paired machine's own instruction file on instructions.html.
type RemoteOwnRow struct {
	Machine    string
	Agent      string
	AgentID    string
	Icon       template.HTML
	Shown      string
	SizeLabel  string
	State      string
	Note       string
	ProposalID string
	KeepKey    string
}

// ClaudeOption holds the global "Claude Code reads a project's AGENTS.md" setting state.
type ClaudeOption struct {
	Num                string
	Back               string
	Choices            []Choice
	Note               string
	EffectiveAlongside bool
}

// InstructionsList is the view model for the instructions.html body.
type InstructionsList struct {
	Proposals  ProposalsSection
	AgentScope *AgentScopeView
	Sections   []InstructionSection
	OwnNum     string
	Own        []OwnRow
	RemoteOwn  []RemoteOwnRow
	Importable int
	Kept       int
	Claude     *ClaudeOption
}

// InstructionsPage is the view model for instructions.html.
type InstructionsPage struct {
	Page Page
	V    InstructionsList
}

// InstructionDetail is the detail view model for instruction.html.
type InstructionDetail struct {
	DOM         string
	Path        string
	BodyHTML    template.HTML
	RawMarkdown string
	Risk        Risk
	SizeSummary string
	SizeHint    string
	SizeWarn    bool
	Place       InstructionPlace
	Claude      *ClaudeOption
	Actions     []ActionLink
}

// InstructionPage is the view model for instruction.html.
type InstructionPage struct {
	Page Page
	V    InstructionDetail
}

// InstructionConfirm holds the form fields for instruction_confirm.html.
type InstructionConfirm struct {
	Action      string
	Base        string
	Lines       []string
	Create      bool
	Preview     string
	OfferClaude string
	Undo        string
	Back        string
	Button      string
}

// InstructionConfirmPage is the view model for instruction_confirm.html.
type InstructionConfirmPage struct {
	Page       Page
	C          InstructionConfirm
	SendOnSave bool
}
