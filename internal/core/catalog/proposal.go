package catalog

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// Proposal limits shared between client queueing and hub validation.
const (
	ProposalMaxFiles        = 200
	ProposalMaxBytes        = 1024 * 1024
	ProposalMaxDepth        = 8
	ProposalMaxPath         = 255
	ProposalMaxBody         = 2 * 1024 * 1024
	ProposalMaxOpenPerLogin = 20
	ProposalMaxOpenAgent    = 20
	ProposalMaxOpen         = 200
	ProposalMaxFound        = 300
)

// ProposalKind identifies what a proposal brings into Knowledge or edits.
type ProposalKind string

const (
	// ProposalSkill is a skill folder containing SKILL.md.
	ProposalSkill ProposalKind = "skill"
	// ProposalSubagent is a single subagent <name>.md file.
	ProposalSubagent ProposalKind = "subagent"
	// ProposalHook is a hook folder containing hook.toml.
	ProposalHook ProposalKind = "hook"
	// ProposalNote is a single memory note <name>.md file.
	ProposalNote ProposalKind = "note"
	// ProposalInstruction is a single non-executable .md file to merge into Global AGENTS.md.
	ProposalInstruction ProposalKind = "instruction"
	// ProposalEdit modifies existing Knowledge files by path.
	ProposalEdit ProposalKind = "edit"
)

// Word returns the display word for k.
func (k ProposalKind) Word() string {
	switch k {
	case ProposalSkill:
		return "skill"
	case ProposalSubagent:
		return "subagent"
	case ProposalHook:
		return "hook"
	case ProposalNote:
		return "note"
	case ProposalInstruction:
		return "instruction"
	case ProposalEdit:
		return "edit"
	}
	return ""
}

// UnmarshalJSON validates ProposalKind.
func (k *ProposalKind) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch ProposalKind(raw) {
	case ProposalSkill, ProposalSubagent, ProposalHook, ProposalNote, ProposalInstruction, ProposalEdit:
		*k = ProposalKind(raw)
		return nil
	default:
		return fmt.Errorf("unknown proposal kind %q", raw)
	}
}

// ProposalFile is one base64-encoded file carried by a proposal.
type ProposalFile struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	Executable bool   `json:"executable"`
}

// NewProposal is the wire request sent by a machine or agent to stage a proposal.
type NewProposal struct {
	Key     string           `json:"key"`
	Kind    ProposalKind     `json:"kind"`
	Name    string           `json:"name"`
	Files   []ProposalFile   `json:"files"`
	Base    *kernel.CommitID `json:"base,omitempty"`
	Found   string           `json:"found"`
	Project *kernel.Slug     `json:"project,omitempty"`
}

// ProposalState tracks a proposal's review lifecycle.
type ProposalState string

const (
	// ProposalWaiting means awaiting owner decision.
	ProposalWaiting ProposalState = "waiting"
	// ProposalApproved means approved and committed to Knowledge.
	ProposalApproved ProposalState = "approved"
	// ProposalDeclined means declined by the owner.
	ProposalDeclined ProposalState = "declined"
)

// ProposalStatus is the hub's status report for one proposal.
type ProposalStatus struct {
	Key   string        `json:"key"`
	Kind  ProposalKind  `json:"kind"`
	Name  string        `json:"name"`
	State ProposalState `json:"state"`
	At    uint64        `json:"at"`
	Note  string        `json:"note,omitempty"`
}

// ProposalRefusedKind categorizes why a proposal was rejected.
type ProposalRefusedKind uint8

const (
	// ProposalErrKey indicates key is not 32 lowercase hex digits.
	ProposalErrKey ProposalRefusedKind = iota + 1
	// ProposalErrName indicates an invalid item name.
	ProposalErrName
	// ProposalErrEmpty indicates zero files.
	ProposalErrEmpty
	// ProposalErrTooManyFiles indicates > ProposalMaxFiles files.
	ProposalErrTooManyFiles
	// ProposalErrTooBig indicates decoded bytes > ProposalMaxBytes.
	ProposalErrTooBig
	// ProposalErrPath indicates an unsafe or non-plain relative path.
	ProposalErrPath
	// ProposalErrCase indicates two paths differ only by case.
	ProposalErrCase
	// ProposalErrOneFile indicates a single-file kind had the wrong file shape.
	ProposalErrOneFile
	// ProposalErrNoSkillMd indicates a skill proposal lacks SKILL.md.
	ProposalErrNoSkillMd
	// ProposalErrNoHookToml indicates a hook proposal lacks hook.toml.
	ProposalErrNoHookToml
	// ProposalErrEditOutside indicates an edit touched a non-editable Knowledge path.
	ProposalErrEditOutside
	// ProposalErrBase indicates a non-edit proposal supplied Base.
	ProposalErrBase
	// ProposalErrFound indicates Found is too long or contains control characters.
	ProposalErrFound
	// ProposalErrProject indicates a non-note proposal supplied Project.
	ProposalErrProject
)

// ProposalRefused explains why CheckProposal rejected a proposal.
type ProposalRefused struct {
	Kind     ProposalRefusedKind
	Detail   string
	ItemKind string
	Expected string
}

func (e ProposalRefused) Error() string {
	switch e.Kind {
	case ProposalErrKey:
		return "its key isn't 32 lowercase hex digits"
	case ProposalErrName:
		return fmt.Sprintf("%q isn't a name Mixtape can use (lowercase a-z, 0-9 and hyphens)", e.Detail)
	case ProposalErrEmpty:
		return "it has no files"
	case ProposalErrTooManyFiles:
		return fmt.Sprintf("it has more than %d files", ProposalMaxFiles)
	case ProposalErrTooBig:
		return "its files come to more than 1 MB"
	case ProposalErrPath:
		return fmt.Sprintf("the path %q isn't a plain path inside the item", e.Detail)
	case ProposalErrCase:
		return fmt.Sprintf("%q and another file differ only by upper and lower case", e.Detail)
	case ProposalErrOneFile:
		return fmt.Sprintf("a %s must be exactly one file, %s", e.ItemKind, e.Expected)
	case ProposalErrNoSkillMd:
		return "a skill needs a SKILL.md at its top"
	case ProposalErrNoHookToml:
		return "a hook needs a hook.toml at its top"
	case ProposalErrEditOutside:
		return fmt.Sprintf("an edit may change only skills, commands, subagents, hooks, memory notes and AGENTS.md, not %q", e.Detail)
	case ProposalErrBase:
		return "only an edit names the commit it started from"
	case ProposalErrFound:
		return "the line saying where it was found is too long"
	case ProposalErrProject:
		return "only a memory note belongs to a project"
	}
	return "proposal refused"
}

// CheckProposalPath validates that path consists of plain non-hidden segments
// at most ProposalMaxDepth deep and ProposalMaxPath bytes, free of control chars, '\', ':'.
func CheckProposalPath(path string) error {
	if path == "" || len(path) > ProposalMaxPath {
		return ProposalRefused{Kind: ProposalErrPath, Detail: path}
	}
	parts := strings.Split(path, "/")
	if len(parts) > ProposalMaxDepth+1 {
		return ProposalRefused{Kind: ProposalErrPath, Detail: path}
	}
	for _, part := range parts {
		if part == "" || strings.HasPrefix(part, ".") {
			return ProposalRefused{Kind: ProposalErrPath, Detail: path}
		}
		for _, r := range part {
			if unicode.IsControl(r) || r == '\\' || r == ':' {
				return ProposalRefused{Kind: ProposalErrPath, Detail: path}
			}
		}
	}
	return nil
}

func isLowerMarkdown(path string) bool {
	idx := strings.LastIndexByte(path, '.')
	if idx <= 0 {
		return false
	}
	return path[idx+1:] == "md"
}

// EditableProposalPath reports whether a Kind::Edit proposal may modify path inside Knowledge.
func EditableProposalPath(path string) bool {
	if path == "AGENTS.md" {
		return true
	}
	dir, rest, ok := strings.Cut(path, "/")
	if !ok {
		return false
	}
	switch dir {
	case "skills", "hooks":
		return strings.Contains(rest, "/")
	case "agents", "commands":
		return !strings.Contains(rest, "/") && isLowerMarkdown(rest)
	case "memory":
		return isLowerMarkdown(rest)
	default:
		return false
	}
}

// CheckProposal validates a proposal whose file contents have been decoded to sizes.
func CheckProposal(p NewProposal, sizes []int) error {
	if !kernel.IsHex(p.Key, 32) {
		return ProposalRefused{Kind: ProposalErrKey}
	}
	if utf8.RuneCountInString(p.Found) > ProposalMaxFound || strings.ContainsFunc(p.Found, unicode.IsControl) {
		return ProposalRefused{Kind: ProposalErrFound}
	}
	if p.Project != nil && p.Kind != ProposalNote {
		return ProposalRefused{Kind: ProposalErrProject}
	}
	if p.Kind != ProposalEdit {
		if p.Base != nil {
			return ProposalRefused{Kind: ProposalErrBase}
		}
		if p.Project != nil {
			plain := p.Name != "" &&
				utf8.RuneCountInString(p.Name) <= 120 &&
				!strings.Contains(p.Name, "/") &&
				CheckProposalPath(p.Name+".md") == nil
			if !plain {
				return ProposalRefused{Kind: ProposalErrName, Detail: p.Name}
			}
		} else {
			if _, err := kernel.NewSlug(p.Name); err != nil {
				return ProposalRefused{Kind: ProposalErrName, Detail: p.Name}
			}
		}
	} else {
		if p.Name == "" || utf8.RuneCountInString(p.Name) > 120 || strings.ContainsFunc(p.Name, unicode.IsControl) {
			return ProposalRefused{Kind: ProposalErrName, Detail: p.Name}
		}
	}
	if len(p.Files) == 0 {
		return ProposalRefused{Kind: ProposalErrEmpty}
	}
	if len(p.Files) > ProposalMaxFiles {
		return ProposalRefused{Kind: ProposalErrTooManyFiles}
	}
	total := 0
	for _, sz := range sizes {
		if sz < 0 || total > ProposalMaxBytes-sz {
			return ProposalRefused{Kind: ProposalErrTooBig}
		}
		total += sz
	}

	seen := make(map[string]struct{}, len(p.Files))
	hasFile := func(name string) bool {
		for _, f := range p.Files {
			if f.Path == name {
				return true
			}
		}
		return false
	}
	for _, f := range p.Files {
		if err := CheckProposalPath(f.Path); err != nil {
			return err
		}
		lower := strings.ToLower(f.Path)
		if _, dup := seen[lower]; dup {
			return ProposalRefused{Kind: ProposalErrCase, Detail: f.Path}
		}
		seen[lower] = struct{}{}
	}

	switch p.Kind {
	case ProposalSkill:
		if !hasFile("SKILL.md") {
			return ProposalRefused{Kind: ProposalErrNoSkillMd}
		}
		return nil
	case ProposalHook:
		if !hasFile("hook.toml") {
			return ProposalRefused{Kind: ProposalErrNoHookToml}
		}
		return nil
	case ProposalSubagent, ProposalNote:
		expected := p.Name + ".md"
		if len(p.Files) == 1 && p.Files[0].Path == expected {
			return nil
		}
		return ProposalRefused{Kind: ProposalErrOneFile, ItemKind: p.Kind.Word(), Expected: expected}
	case ProposalInstruction:
		if len(p.Files) == 1 &&
			!strings.Contains(p.Files[0].Path, "/") &&
			isLowerMarkdown(p.Files[0].Path) &&
			!p.Files[0].Executable {
			return nil
		}
		return ProposalRefused{
			Kind:     ProposalErrOneFile,
			ItemKind: p.Kind.Word(),
			Expected: "a single non-executable .md file",
		}
	case ProposalEdit:
		for _, f := range p.Files {
			if !EditableProposalPath(f.Path) {
				return ProposalRefused{Kind: ProposalErrEditOutside, Detail: f.Path}
			}
		}
		return nil
	}
	return ProposalRefused{Kind: ProposalErrEmpty}
}

// ProposalDestination returns the folder (or file) inside Knowledge where p lands.
func ProposalDestination(p NewProposal) string {
	switch p.Kind {
	case ProposalSkill:
		return "skills/" + p.Name
	case ProposalHook:
		return "hooks/" + p.Name
	case ProposalSubagent:
		return "agents"
	case ProposalNote:
		if p.Project != nil {
			return "memory/projects/" + p.Project.String()
		}
		return "memory"
	case ProposalInstruction:
		return "AGENTS.md"
	case ProposalEdit:
		return ""
	}
	return ""
}
