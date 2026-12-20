package harness

import "slices"

// Selection specifies whether an agent loads all matching instruction files or only the first.
type Selection int

const (
	// SelectionAll loads every existing instruction file.
	SelectionAll Selection = iota
	// SelectionFirst loads only the first existing instruction file in priority order.
	SelectionFirst
)

// ProjectFile describes one project-level instruction filename read by a harness.
type ProjectFile struct {
	Name     string
	Governed bool
}

// ProjectRules describes how a harness loads project-level instruction files.
type ProjectRules struct {
	Files        []ProjectFile
	Selection    Selection
	SkipsIgnored bool
}

// Join describes how global AGENTS.md reaches an agent's home instruction file.
type Join int

const (
	// JoinLink links the home instruction file directly to global AGENTS.md.
	JoinLink Join = iota
	// JoinImport imports global AGENTS.md via an @<path> line (Claude Code).
	JoinImport
)

// AlsoReads names another agent's home instruction file that an agent also reads.
type AlsoReads struct {
	File           string
	OnlyWithoutOwn bool
}

// HomeRules describes how a harness loads home-level instruction files.
type HomeRules struct {
	Files     []string
	Selection Selection
	Shared    string
	Join      Join
	AlsoReads []AlsoReads
}

// Readers holds one harness's project and home instruction file rules.
type Readers struct {
	Kind    Kind
	Project *ProjectRules
	Home    *HomeRules
}

func pf(name string) ProjectFile {
	return ProjectFile{Name: name}
}

func pfGoverned(name string) ProjectFile {
	return ProjectFile{Name: name, Governed: true}
}

var allReaders = []Readers{
	{
		Kind: HarnessClaudeCode,
		Project: &ProjectRules{
			Files: []ProjectFile{
				pf("CLAUDE.md"),
				pf(".claude/CLAUDE.md"),
				pf("CLAUDE.local.md"),
				pfGoverned("AGENTS.md"),
				pfGoverned(".claude/AGENTS.md"),
			},
			Selection: SelectionAll,
		},
		Home: &HomeRules{
			Files:     []string{".claude/CLAUDE.md"},
			Selection: SelectionAll,
			Shared:    ".claude/CLAUDE.md",
			Join:      JoinImport,
		},
	},
	{
		Kind: HarnessCodex,
		Project: &ProjectRules{
			Files:     []ProjectFile{pf("AGENTS.override.md"), pf("AGENTS.md")},
			Selection: SelectionFirst,
		},
		Home: &HomeRules{
			Files:     []string{".codex/AGENTS.override.md", ".codex/AGENTS.md"},
			Selection: SelectionFirst,
			Shared:    ".codex/AGENTS.md",
			Join:      JoinLink,
		},
	},
	{
		Kind: HarnessOpenCode,
		Project: &ProjectRules{
			Files:     []ProjectFile{pf("AGENTS.md"), pf("CLAUDE.md")},
			Selection: SelectionFirst,
		},
		Home: &HomeRules{
			Files:     []string{".config/opencode/AGENTS.md"},
			Selection: SelectionFirst,
			Shared:    ".config/opencode/AGENTS.md",
			Join:      JoinLink,
			AlsoReads: []AlsoReads{{File: ".claude/CLAUDE.md", OnlyWithoutOwn: true}},
		},
	},
	{
		Kind: HarnessPi,
		Project: &ProjectRules{
			Files: []ProjectFile{
				pf("AGENTS.override.md"),
				pf("AGENTS.md"),
				pf("AGENTS.MD"),
				pf("CLAUDE.md"),
				pf("CLAUDE.MD"),
			},
			Selection: SelectionFirst,
		},
		Home: &HomeRules{
			Files: []string{
				".pi/agent/AGENTS.override.md",
				".pi/agent/AGENTS.md",
				".pi/agent/AGENTS.MD",
				".pi/agent/CLAUDE.md",
				".pi/agent/CLAUDE.MD",
			},
			Selection: SelectionFirst,
			Shared:    ".pi/agent/AGENTS.md",
			Join:      JoinLink,
		},
	},
	{
		Kind: HarnessAntigravity,
		Project: &ProjectRules{
			Files: []ProjectFile{
				pf("AGENTS.md"),
				pf("GEMINI.md"),
				pf(".agents/AGENTS.md"),
				pf(".agents/GEMINI.md"),
			},
			Selection: SelectionAll,
		},
		Home: &HomeRules{
			Files:     []string{".gemini/config/AGENTS.md"},
			Selection: SelectionAll,
			Shared:    ".gemini/config/AGENTS.md",
			Join:      JoinLink,
		},
	},
	{
		Kind: HarnessAmp,
		Project: &ProjectRules{
			Files:     []ProjectFile{pf("AGENTS.md"), pf("AGENT.md"), pf("CLAUDE.md")},
			Selection: SelectionFirst,
		},
		Home: &HomeRules{
			Files:     []string{".config/amp/AGENTS.md", ".config/AGENTS.md"},
			Selection: SelectionAll,
			Shared:    ".config/amp/AGENTS.md",
			Join:      JoinLink,
		},
	},
	{
		Kind: HarnessMuse,
		Project: &ProjectRules{
			Files:     []ProjectFile{pf("AGENTS.md"), pf("CLAUDE.md")},
			Selection: SelectionFirst,
		},
		Home: &HomeRules{
			Files:     []string{".config/muse/AGENTS.md"},
			Selection: SelectionFirst,
			Shared:    ".config/muse/AGENTS.md",
			Join:      JoinLink,
		},
	},
	{
		Kind: HarnessGrok,
		Project: &ProjectRules{
			Files: []ProjectFile{
				pf("Agents.md"),
				pf("Claude.md"),
				pf("CLAUDE.md"),
				pf("CLAUDE.local.md"),
				pf("AGENT.md"),
				pf("AGENTS.md"),
				pf(".claude/CLAUDE.md"),
				pf(".claude/CLAUDE.local.md"),
			},
			Selection:    SelectionAll,
			SkipsIgnored: true,
		},
		Home: &HomeRules{
			Files:     []string{".grok/AGENTS.md", ".grok/Agents.md", ".grok/CLAUDE.md"},
			Selection: SelectionAll,
			Shared:    ".grok/AGENTS.md",
			Join:      JoinLink,
			AlsoReads: []AlsoReads{{File: ".claude/CLAUDE.md", OnlyWithoutOwn: false}},
		},
	},
	{
		Kind: HarnessCursor,
		Project: &ProjectRules{
			Files:     []ProjectFile{pf("AGENTS.md"), pf("CLAUDE.md"), pf("CLAUDE.local.md")},
			Selection: SelectionAll,
		},
	},
	{
		Kind: HarnessGemini,
		Project: &ProjectRules{
			Files:     []ProjectFile{pf("GEMINI.md")},
			Selection: SelectionAll,
		},
		Home: &HomeRules{
			Files:     []string{".gemini/GEMINI.md"},
			Selection: SelectionAll,
			Shared:    ".gemini/GEMINI.md",
			Join:      JoinLink,
		},
	},
	{
		Kind: HarnessCopilot,
		Project: &ProjectRules{
			Files: []ProjectFile{
				pf("AGENTS.md"),
				pf("CLAUDE.md"),
				pf(".claude/CLAUDE.md"),
				pf("GEMINI.md"),
				pf(".github/copilot-instructions.md"),
			},
			Selection: SelectionAll,
		},
		Home: &HomeRules{
			Files:     []string{".copilot/copilot-instructions.md"},
			Selection: SelectionAll,
			Shared:    ".copilot/copilot-instructions.md",
			Join:      JoinLink,
		},
	},
	{
		Kind: HarnessKiro,
		Project: &ProjectRules{
			Files:     []ProjectFile{pf("AGENTS.md")},
			Selection: SelectionAll,
		},
		Home: &HomeRules{
			Files:     []string{".kiro/steering/AGENTS.md"},
			Selection: SelectionAll,
			Shared:    ".kiro/steering/AGENTS.md",
			Join:      JoinLink,
		},
	},
}

// AllReaders returns every agent's instruction file reader rules.
func AllReaders() []Readers {
	return allReaders
}

// ReadersOf returns the Readers entry for kind, or nil for hosts without instruction files.
func ReadersOf(kind Kind) *Readers {
	for i := range allReaders {
		if allReaders[i].Kind == kind {
			return &allReaders[i]
		}
	}
	return nil
}

// ProjectNames returns the sorted set of all project-level instruction filenames read by any agent.
func ProjectNames() []string {
	seen := make(map[string]struct{})
	for _, r := range allReaders {
		if r.Project == nil {
			continue
		}
		for _, f := range r.Project.Files {
			seen[f.Name] = struct{}{}
		}
	}
	return sortedKeys(seen)
}

// FileFacts describes what sits at one project instruction filename.
type FileFacts struct {
	LinksTo string
	Imports map[string]struct{}
	Ignored bool
}

// PresentFiles maps existing project instruction filenames to their FileFacts.
type PresentFiles map[string]FileFacts

// AccessKind classifies how an agent reaches an instruction file.
type AccessKind int

const (
	// AccessDirect means the agent reads the file directly under its own name.
	AccessDirect AccessKind = iota
	// AccessLink means the agent reads another file that symlinks to this one.
	AccessLink
	// AccessImport means the agent reads another file that @-imports this one.
	AccessImport
	// AccessSetting means Claude Code reads it via its AGENTS.md plugin setting.
	AccessSetting
	// AccessNone means the agent does not read the file.
	AccessNone
)

// WhyKind classifies why an agent does not read an instruction file.
type WhyKind int

const (
	// WhyNotItsName means the agent does not read files of this name.
	WhyNotItsName WhyKind = iota
	// WhyEarlier means an earlier file in priority order shadows this one.
	WhyEarlier
	// WhySettingOff means Claude Code's AGENTS.md setting is Never.
	WhySettingOff
	// WhyClaudeFiles means Claude Code's setting is WhenNoClaudeMD and a Claude file exists.
	WhyClaudeFiles
	// WhyIgnored means the agent skips git-ignored files.
	WhyIgnored
	// WhyNoFiles means the agent has no instruction files of this kind.
	WhyNoFiles
)

// Access describes whether and how one agent reaches an instruction file.
type Access struct {
	Kind    AccessKind
	Via     string
	Why     WhyKind
	Blocker string
}

// Reads reports whether the agent reaches the file.
func (a Access) Reads() bool {
	return a.Kind != AccessNone
}

// ProjectAccess determines how kind reaches project instruction file name.
func ProjectAccess(kind Kind, name string, present PresentFiles, setting ClaudeAgentsMD) Access {
	r := ReadersOf(kind)
	if r == nil || r.Project == nil {
		return Access{Kind: AccessNone, Why: WhyNoFiles}
	}
	rules := r.Project

	via := func() (Access, bool) {
		for _, other := range rules.Files {
			if other.Name == name {
				continue
			}
			if _, _, blocked := directProjectAccess(kind, rules, other.Name, present, setting); blocked {
				continue
			}
			facts, ok := present[other.Name]
			if !ok {
				continue
			}
			if facts.LinksTo == name {
				return Access{Kind: AccessLink, Via: other.Name}, true
			}
			if kind == HarnessClaudeCode {
				if _, imp := facts.Imports[name]; imp {
					return Access{Kind: AccessImport, Via: other.Name}, true
				}
			}
		}
		return Access{}, false
	}

	why, blocker, blocked := directProjectAccess(kind, rules, name, present, setting)
	if !blocked {
		governed := false
		for _, f := range rules.Files {
			if f.Name == name {
				governed = f.Governed
				break
			}
		}
		if governed {
			if a, ok := via(); ok {
				return a
			}
			return Access{Kind: AccessSetting}
		}
		return Access{Kind: AccessDirect}
	}
	if a, ok := via(); ok {
		return a
	}
	return Access{Kind: AccessNone, Why: why, Blocker: blocker}
}

func directProjectAccess(
	kind Kind,
	rules *ProjectRules,
	name string,
	present PresentFiles,
	setting ClaudeAgentsMD,
) (WhyKind, string, bool) {
	pos := -1
	for i, f := range rules.Files {
		if f.Name == name {
			pos = i
			break
		}
	}
	if pos < 0 {
		return WhyNotItsName, "", true
	}
	file := rules.Files[pos]
	if rules.SkipsIgnored {
		if f, ok := present[name]; ok && f.Ignored {
			return WhyIgnored, "", true
		}
	}
	if rules.Selection == SelectionFirst {
		for _, e := range rules.Files[:pos] {
			if f, ok := present[e.Name]; ok && (!rules.SkipsIgnored || !f.Ignored) {
				return WhyEarlier, e.Name, true
			}
		}
	}
	if file.Governed && kind == HarnessClaudeCode {
		switch setting {
		case ClaudeAgentsMDNever:
			return WhySettingOff, "", true
		case ClaudeAgentsMDAlongside:
		case ClaudeAgentsMDWhenNoClaudeMD:
			for _, f := range rules.Files {
				if !f.Governed {
					if _, exists := present[f.Name]; exists {
						return WhyClaudeFiles, f.Name, true
					}
				}
			}
		}
	}
	return 0, "", false
}

// HomeFileKind classifies what sits at a home instruction file relative to global AGENTS.md.
type HomeFileKind int

const (
	// HomeFileLinksGlobal means the file symlinks to global AGENTS.md.
	HomeFileLinksGlobal HomeFileKind = iota
	// HomeFileImportsGlobal means the file imports global AGENTS.md via @<path>.
	HomeFileImportsGlobal
	// HomeFileOwn means the file holds only the agent's own text.
	HomeFileOwn
	// HomeFileOther means something else Mixtape does not follow.
	HomeFileOther
)

// HomeFile describes one home instruction file's status.
type HomeFile struct {
	Kind HomeFileKind
	Own  bool
}

// HomeAccess determines how kind reaches global AGENTS.md given existing home files.
func HomeAccess(kind Kind, files map[string]HomeFile) Access {
	r := ReadersOf(kind)
	if r == nil || r.Home == nil {
		return Access{Kind: AccessNone, Why: WhyNoFiles}
	}
	home := r.Home
	var own []string
	for _, f := range home.Files {
		if _, ok := files[f]; ok {
			own = append(own, f)
		}
	}
	var read []string
	switch home.Selection {
	case SelectionFirst:
		if len(own) > 0 {
			read = own[:1]
		}
	case SelectionAll:
		read = slices.Clone(own)
	}
	var also []string
	for _, a := range home.AlsoReads {
		if !a.OnlyWithoutOwn || len(own) == 0 {
			also = append(also, a.File)
		}
	}
	through := func(file string) (Access, bool) {
		hf, ok := files[file]
		if !ok {
			return Access{}, false
		}
		switch hf.Kind {
		case HomeFileLinksGlobal:
			return Access{Kind: AccessLink, Via: file}, true
		case HomeFileImportsGlobal:
			if kind == HarnessClaudeCode {
				return Access{Kind: AccessImport, Via: file}, true
			}
		case HomeFileOwn, HomeFileOther:
		}
		return Access{}, false
	}
	for _, f := range read {
		if a, ok := through(f); ok {
			return a
		}
	}
	for _, f := range also {
		if a, ok := through(f); ok {
			return a
		}
	}
	if home.Selection == SelectionFirst && len(read) > 0 && read[0] != home.Shared {
		if _, exists := files[home.Shared]; exists {
			return Access{Kind: AccessNone, Why: WhyEarlier, Blocker: read[0]}
		}
	}
	return Access{Kind: AccessNone, Why: WhyNoFiles}
}
