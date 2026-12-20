package webviews

import "html/template"

// StoredSubagentRow is one Mixtape-managed subagent row on subagents.html.
type StoredSubagentRow struct {
	Name        string
	Description string
	Problem     string
}

// OutsideSubagentRow is a hub-local outside subagent row on subagents.html.
type OutsideSubagentRow struct {
	Name        string
	Agent       string
	Icon        template.HTML
	Shown       string
	Description string
	State       string
	Note        string
	Key         string
}

// RemoteOutsideSubagentRow is a paired-machine outside subagent row on subagents.html.
type RemoteOutsideSubagentRow struct {
	Name        string
	Agent       string
	Machine     string
	Icon        template.HTML
	Shown       string
	Description string
	State       string
	Note        string
	ProposalID  string
	KeepKey     string
}

// SubagentsList is the view model for the subagents.html body.
type SubagentsList struct {
	Proposals     ProposalsSection
	Stored        []StoredSubagentRow
	Outside       []OutsideSubagentRow
	RemoteOutside []RemoteOutsideSubagentRow
	Importable    int
	Kept          int
}

// SubagentsPage is the view model for subagents.html.
type SubagentsPage struct {
	Page Page
	V    SubagentsList
}

// SubagentsOffPage is the view model for subagents_off.html.
type SubagentsOffPage struct {
	Page Page
}

// SubagentDetail is the detail view model for subagent.html.
type SubagentDetail struct {
	Name        string
	Description string
	Problem     string
	Raw         string
	BodyHTML    template.HTML
	Fields      []FactPair
	File        string
}

// SubagentPage is the view model for subagent.html.
type SubagentPage struct {
	Page Page
	V    SubagentDetail
}

// SubagentNewPage is the view model for subagent_new.html.
type SubagentNewPage struct {
	Page        Page
	Error       string
	Name        string
	Description string
	Max         int
}
