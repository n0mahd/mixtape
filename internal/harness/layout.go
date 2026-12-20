package harness

import "strings"

// Layout describes where a harness reads its global (home-relative) and project (repo-relative) files.
type Layout struct {
	Kind                Kind
	SkillDirs           []string
	InstructionFiles    []string
	HookConfig          string
	HasHookConfig       bool
	CommandDirs         []string
	AgentDirs           []string
	Marker              string
	ProjectSkillDirs    []string
	ProjectInstructions []string
}

var allLayouts = []Layout{
	{
		Kind:                HarnessClaudeCode,
		SkillDirs:           []string{".claude/skills"},
		InstructionFiles:    []string{".claude/CLAUDE.md"},
		HookConfig:          ".claude/settings.json",
		HasHookConfig:       true,
		CommandDirs:         []string{".claude/commands"},
		AgentDirs:           []string{".claude/agents"},
		Marker:              ".claude",
		ProjectSkillDirs:    []string{".claude/skills"},
		ProjectInstructions: []string{"CLAUDE.md", "AGENTS.md"},
	},
	{
		Kind:                HarnessCodex,
		SkillDirs:           []string{".agents/skills", ".codex/skills"},
		InstructionFiles:    []string{".codex/AGENTS.md"},
		HookConfig:          ".codex/hooks.json",
		HasHookConfig:       true,
		Marker:              ".codex",
		AgentDirs:           []string{".codex/agents"},
		ProjectSkillDirs:    []string{".agents/skills"},
		ProjectInstructions: []string{"AGENTS.md"},
	},
	{
		Kind:                HarnessOpenCode,
		SkillDirs:           []string{".config/opencode/skills", ".claude/skills", ".agents/skills"},
		InstructionFiles:    []string{".config/opencode/AGENTS.md"},
		CommandDirs:         []string{".config/opencode/commands"},
		AgentDirs:           []string{".config/opencode/agents"},
		Marker:              ".config/opencode",
		ProjectSkillDirs:    []string{".opencode/skills", ".claude/skills", ".agents/skills"},
		ProjectInstructions: []string{"AGENTS.md", "CLAUDE.md"},
	},
	{
		Kind:                HarnessPi,
		SkillDirs:           []string{".pi/agent/skills", ".agents/skills"},
		InstructionFiles:    []string{".pi/agent/AGENTS.md"},
		CommandDirs:         []string{".pi/agent/prompts"},
		Marker:              ".pi/agent",
		ProjectSkillDirs:    []string{".pi/skills", ".agents/skills"},
		ProjectInstructions: []string{"AGENTS.md", "CLAUDE.md"},
	},
	{
		Kind:                HarnessAntigravity,
		SkillDirs:           []string{".gemini/config/skills", ".gemini/antigravity-cli/skills"},
		InstructionFiles:    []string{".gemini/config/AGENTS.md"},
		HookConfig:          ".gemini/config/hooks.json",
		HasHookConfig:       true,
		Marker:              ".gemini/config",
		ProjectSkillDirs:    []string{".gemini/skills", ".agents/skills", ".agent/skills"},
		ProjectInstructions: []string{"AGENTS.md", "GEMINI.md"},
	},
	{
		Kind:                HarnessAmp,
		SkillDirs:           []string{".config/agents/skills", ".agents/skills", ".config/amp/skills", ".claude/skills"},
		InstructionFiles:    []string{".config/amp/AGENTS.md", ".config/AGENTS.md"},
		Marker:              ".config/amp",
		ProjectSkillDirs:    []string{".agents/skills", ".claude/skills"},
		ProjectInstructions: []string{"AGENTS.md", "AGENT.md", "CLAUDE.md"},
	},
	{
		Kind:                HarnessMuse,
		SkillDirs:           []string{".config/muse/skills", ".agents/skills", ".claude/skills", ".codex/skills"},
		InstructionFiles:    []string{".config/muse/AGENTS.md"},
		HookConfig:          ".config/muse/settings.json",
		HasHookConfig:       true,
		Marker:              ".config/muse",
		ProjectSkillDirs:    []string{".agents/skills", ".claude/skills", ".codex/skills"},
		ProjectInstructions: []string{"AGENTS.md", "CLAUDE.md"},
	},
	{
		Kind:                HarnessGrok,
		SkillDirs:           []string{".grok/skills", ".agents/skills", ".claude/skills", ".cursor/skills"},
		InstructionFiles:    []string{".grok/AGENTS.md"},
		HookConfig:          ".grok/hooks",
		HasHookConfig:       true,
		CommandDirs:         []string{".grok/commands", ".agents/commands", ".claude/commands", ".cursor/commands"},
		AgentDirs:           []string{".grok/agents", ".claude/agents"},
		Marker:              ".grok",
		ProjectSkillDirs:    []string{".grok/skills", ".agents/skills", ".claude/skills", ".cursor/skills"},
		ProjectInstructions: []string{"AGENTS.md", "AGENT.md", "CLAUDE.md", "CLAUDE.local.md"},
	},
	{
		Kind:                HarnessCursor,
		SkillDirs:           []string{".cursor/skills", ".claude/skills", ".codex/skills", ".grok/skills", ".agents/skills"},
		Marker:              ".cursor",
		ProjectSkillDirs:    []string{".cursor/skills", ".claude/skills", ".codex/skills", ".grok/skills", ".agents/skills"},
		ProjectInstructions: []string{"AGENTS.md", "CLAUDE.md", "CLAUDE.local.md"},
	},
	{
		Kind:                HarnessGemini,
		SkillDirs:           []string{".gemini/skills", ".agents/skills"},
		InstructionFiles:    []string{".gemini/GEMINI.md"},
		HookConfig:          ".gemini/settings.json",
		HasHookConfig:       true,
		Marker:              ".gemini/tmp",
		ProjectSkillDirs:    []string{".gemini/skills", ".agents/skills"},
		ProjectInstructions: []string{"GEMINI.md"},
	},
	{
		Kind:                HarnessCopilot,
		SkillDirs:           []string{".copilot/skills", ".agents/skills"},
		InstructionFiles:    []string{".copilot/copilot-instructions.md"},
		HookConfig:          ".copilot/hooks",
		HasHookConfig:       true,
		Marker:              ".copilot",
		ProjectSkillDirs:    []string{".github/skills", ".agents/skills", ".claude/skills"},
		ProjectInstructions: []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md", ".github/copilot-instructions.md"},
	},
	{
		Kind:                HarnessKiro,
		SkillDirs:           []string{".kiro/skills"},
		InstructionFiles:    []string{".kiro/steering/AGENTS.md"},
		Marker:              ".kiro",
		ProjectSkillDirs:    []string{".kiro/skills"},
		ProjectInstructions: []string{"AGENTS.md"},
	},
	{
		Kind:   HarnessT3,
		Marker: ".t3",
	},
	{
		Kind:   HarnessHerdr,
		Marker: ".config/herdr",
	},
	{
		Kind:   HarnessClaudeDesktop,
		Marker: ClaudeDesktopDir,
	},
}

// Layouts returns the canonical slice of all 15 harness layouts.
func Layouts() []Layout {
	return allLayouts
}

// ClaudeProjectMemory returns Claude Code's memory folder for a project:
// "<home>/.claude/projects/<sanitized-repo>/memory".
func ClaudeProjectMemory(home, repo string) string {
	var key strings.Builder
	key.Grow(len(repo))
	for _, r := range repo {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			key.WriteRune(r)
		} else {
			key.WriteByte('-')
		}
	}
	return pathJoin(pathJoin(pathJoin(home, ".claude/projects"), key.String()), "memory")
}
