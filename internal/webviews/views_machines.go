package webviews

import (
	"html/template"
	"strings"
)

// ClientNote is one fault reported by a paired machine on machines_list.html.
type ClientNote struct {
	Headline        string
	DetailText      string
	RecoveryNote    string
	RecoveryCommand string
	Whole           bool
}

// Detail returns the full detail sentence for an expandable fault note.
func (n ClientNote) Detail() string {
	return n.DetailText
}

// PairedClient is one paired account row inside a machine ledger on machines_list.html.
type PairedClient struct {
	ID          string
	User        string
	Status      string
	Class       string
	Next        string
	Version     string
	KeptEdits   string
	SuggestRun  bool
	Problems    []ClientNote
	Gateway     string
	GatewayLive bool
}

// HarnessLine is one detected harness row inside a machine ledger on machines_list.html.
type HarnessLine struct {
	Icon              template.HTML
	Name              string
	Skills            string
	SkillsOutside     string
	SkillsBroken      string
	SkillsBrokenClass string
	Instructions      string
	InstructionsClass string
	Hooks             string
	Dirs              []string
}

// HookParts splits Hooks on " · " for clean badge wrapping.
func (h HarnessLine) HookParts() []string {
	if h.Hooks == "" {
		return nil
	}
	return strings.Split(h.Hooks, " · ")
}

// Machine is one machine ledger on machines_list.html.
type Machine struct {
	Name      string
	Hub       bool
	Summary   string
	Clients   []PairedClient
	Harnesses []HarnessLine
	Absent    []string
}

// T3OverlayTip is the T3 Code overlay discovery banner on machines.html.
type T3OverlayTip struct {
	Machines string
}

// MachinesPage is the view model for machines.html.
type MachinesPage struct {
	Page          Page
	Machines      []Machine
	ConfirmForget string
	PairCode      string
	PairHubURL    string
	PairDeepLink  string
	// PairQRSVG is trusted inline SVG from the hub's QR generator (never untrusted user input).
	PairQRSVG   template.HTML
	PairCommand string
	T3Tip       *T3OverlayTip
}

// MachinesListFragment is the view model for machines_list.html when polled standalone.
type MachinesListFragment struct {
	Page          Page
	Machines      []Machine
	ConfirmForget string
}
