//! One entry per harness: the files it reads, in the login's home folder and inside a
//! project repo, plus the pure formats mxtp uses to write them (desired entries +
//! current state → what the file should become). Nothing here does I/O.
//!
//! Where each fact comes from (checked on an installed harness, or only documented) is
//! recorded in `HARNESSES.md` next to this crate's `Cargo.toml`.

pub mod change;
pub mod commands;
pub mod hooks;
pub mod instructions;
mod json;
pub mod jsonc;
pub mod mcp;
pub mod placement;
pub mod readers;
pub mod skills;
pub mod switches;
pub mod t3;

use std::path::{Path, PathBuf};

pub use change::{Change, FormatError};
pub use json::in_mixtape_layout;

use mixtape_core::kernel::HarnessKind;

/// Where a harness looks. Home paths are relative to `$HOME`, project paths to the repo.
#[derive(Clone, Copy, Debug)]
pub struct Layout {
    pub kind: HarnessKind,
    /// Folders it loads global skills from.
    pub skill_dirs: &'static [&'static str],
    /// Its global instruction files.
    pub instruction_files: &'static [&'static str],
    /// The config file that holds its hooks, if it has hooks, or a folder whose `*.json`
    /// files each hold some (Grok Build, Copilot CLI).
    pub hook_config: Option<&'static str>,
    /// Folders it loads slash commands from, in its own order; each folder's format is
    /// [`commands::command_format`].
    pub command_dirs: &'static [&'static str],
    /// Folders it loads subagent definitions from, in its own order; each folder's format
    /// is [`commands::agent_format`].
    pub agent_dirs: &'static [&'static str],
    /// A path whose presence means the harness is set up for this login.
    pub marker: &'static str,
    /// Folders inside a repo it loads project skills from.
    pub project_skill_dirs: &'static [&'static str],
    /// Instruction files inside a repo it reads, first match wins.
    pub project_instructions: &'static [&'static str],
}

/// Claude Desktop's config directory relative to `$HOME` on the current platform.
#[cfg(target_os = "macos")]
pub const CLAUDE_DESKTOP_DIR: &str = "Library/Application Support/Claude";
/// Claude Desktop's config directory relative to `$HOME` on the current platform.
#[cfg(not(target_os = "macos"))]
pub const CLAUDE_DESKTOP_DIR: &str = ".config/Claude";

/// Claude Desktop's MCP config file relative to `$HOME` on the current platform.
#[cfg(target_os = "macos")]
pub const CLAUDE_DESKTOP_MCP_CONFIG: &str =
    "Library/Application Support/Claude/claude_desktop_config.json";
/// Claude Desktop's MCP config file relative to `$HOME` on the current platform.
#[cfg(not(target_os = "macos"))]
pub const CLAUDE_DESKTOP_MCP_CONFIG: &str = ".config/Claude/claude_desktop_config.json";

const LAYOUTS: [Layout; 15] = [
    Layout {
        kind: HarnessKind::ClaudeCode,
        skill_dirs: &[".claude/skills"],
        instruction_files: &[".claude/CLAUDE.md"],
        hook_config: Some(".claude/settings.json"),
        command_dirs: &[".claude/commands"],
        agent_dirs: &[".claude/agents"],
        marker: ".claude",
        project_skill_dirs: &[".claude/skills"],
        // Claude Code reads AGENTS.md only when the repo has no CLAUDE.md.
        project_instructions: &["CLAUDE.md", "AGENTS.md"],
    },
    Layout {
        kind: HarnessKind::Codex,
        skill_dirs: &[".agents/skills", ".codex/skills"],
        instruction_files: &[".codex/AGENTS.md"],
        hook_config: Some(".codex/hooks.json"),
        command_dirs: &[],
        agent_dirs: &[".codex/agents"],
        marker: ".codex",
        project_skill_dirs: &[".agents/skills"],
        project_instructions: &["AGENTS.md"],
    },
    Layout {
        kind: HarnessKind::OpenCode,
        skill_dirs: &[
            ".config/opencode/skills",
            ".claude/skills",
            ".agents/skills",
        ],
        instruction_files: &[".config/opencode/AGENTS.md"],
        hook_config: None,
        command_dirs: &[".config/opencode/commands"],
        agent_dirs: &[".config/opencode/agents"],
        marker: ".config/opencode",
        project_skill_dirs: &[".opencode/skills", ".claude/skills", ".agents/skills"],
        project_instructions: &["AGENTS.md", "CLAUDE.md"],
    },
    Layout {
        kind: HarnessKind::Pi,
        // Checked on Pi 1.7.0: it also loads `~/.agents/skills`, and its switch covers both.
        skill_dirs: &[".pi/agent/skills", ".agents/skills"],
        instruction_files: &[".pi/agent/AGENTS.md"],
        hook_config: None,
        command_dirs: &[".pi/agent/prompts"],
        agent_dirs: &[],
        marker: ".pi/agent",
        project_skill_dirs: &[".pi/skills", ".agents/skills"],
        project_instructions: &["AGENTS.md", "CLAUDE.md"],
    },
    // Paths from T3 Code's Antigravity driver.
    Layout {
        kind: HarnessKind::Antigravity,
        skill_dirs: &[".gemini/config/skills", ".gemini/antigravity-cli/skills"],
        instruction_files: &[".gemini/config/AGENTS.md"],
        hook_config: Some(".gemini/config/hooks.json"),
        command_dirs: &[],
        agent_dirs: &[],
        // Its files all live in `~/.gemini/config`; Gemini CLI shares `~/.gemini` but
        // never makes that folder, so `~/.gemini` alone would count it twice.
        marker: ".gemini/config",
        project_skill_dirs: &[".gemini/skills", ".agents/skills", ".agent/skills"],
        project_instructions: &["AGENTS.md", "GEMINI.md"],
    },
    // Paths from Amp's manual (ampcode.com/docs: Skills, AGENTS.md, Configuration), in
    // Amp's own precedence order. Hooks are TypeScript plugins, not a command config.
    // MCP servers: `amp.mcpServers` in `.config/amp/settings.json` (decision 0021).
    Layout {
        kind: HarnessKind::Amp,
        skill_dirs: &[
            ".config/agents/skills",
            ".agents/skills",
            ".config/amp/skills",
            ".claude/skills",
        ],
        instruction_files: &[".config/amp/AGENTS.md", ".config/AGENTS.md"],
        hook_config: None,
        command_dirs: &[],
        agent_dirs: &[],
        marker: ".config/amp",
        project_skill_dirs: &[".agents/skills", ".claude/skills"],
        project_instructions: &["AGENTS.md", "AGENT.md", "CLAUDE.md"],
    },
    // Paths checked against Muse Code 1.4.25 itself (decision 0021). Its hooks use Claude
    // Code's shape under `hooks` in settings.json, next to `mcpServers`.
    Layout {
        kind: HarnessKind::Muse,
        skill_dirs: &[
            ".config/muse/skills",
            ".agents/skills",
            ".claude/skills",
            ".codex/skills",
        ],
        instruction_files: &[".config/muse/AGENTS.md"],
        hook_config: Some(".config/muse/settings.json"),
        command_dirs: &[],
        agent_dirs: &[],
        marker: ".config/muse",
        project_skill_dirs: &[".agents/skills", ".claude/skills", ".codex/skills"],
        project_instructions: &["AGENTS.md", "CLAUDE.md"],
    },
    // Paths checked against Grok Build 1.0.92 itself with `grok inspect` (decision 0022), in
    // the order it lists them. It loads every instruction file it finds, not just the first;
    // its hooks are a folder of JSON files in Claude Code's shape. MCP servers sit under
    // `[mcp_servers]` in `.grok/config.toml`.
    Layout {
        kind: HarnessKind::Grok,
        skill_dirs: &[
            ".grok/skills",
            ".agents/skills",
            ".claude/skills",
            ".cursor/skills",
        ],
        instruction_files: &[".grok/AGENTS.md"],
        hook_config: Some(".grok/hooks"),
        command_dirs: &[
            ".grok/commands",
            ".agents/commands",
            ".claude/commands",
            ".cursor/commands",
        ],
        agent_dirs: &[".grok/agents", ".claude/agents"],
        marker: ".grok",
        project_skill_dirs: &[
            ".grok/skills",
            ".agents/skills",
            ".claude/skills",
            ".cursor/skills",
        ],
        project_instructions: &["AGENTS.md", "AGENT.md", "CLAUDE.md", "CLAUDE.local.md"],
    },
    // Cursor (the editor's agent and `cursor-agent`), from the CLI's bundle (2026.11.22):
    // it reads its own folder, then Claude Code's, Codex's and Grok Build's, then
    // `.agents/skills` (the editor reads the three others' only with Third-Party Imports on).
    // User Rules live in the editor's settings, not a file, so there is no global
    // instruction file. Its `hooks.json` is not written (decision 0076).
    Layout {
        kind: HarnessKind::Cursor,
        skill_dirs: &[
            ".cursor/skills",
            ".claude/skills",
            ".codex/skills",
            ".grok/skills",
            ".agents/skills",
        ],
        instruction_files: &[],
        hook_config: None,
        command_dirs: &[],
        agent_dirs: &[],
        marker: ".cursor",
        project_skill_dirs: &[
            ".cursor/skills",
            ".claude/skills",
            ".codex/skills",
            ".grok/skills",
            ".agents/skills",
        ],
        project_instructions: &["AGENTS.md", "CLAUDE.md", "CLAUDE.local.md"],
    },
    // Gemini CLI, checked on 0.71.1 with a throwaway home (`gemini skills list`, its
    // bundled docs). It shares `~/.gemini` with Antigravity, so its marker is the `tmp`
    // folder every run makes, which Antigravity doesn't. It reads `GEMINI.md`, not
    // `AGENTS.md`, unless `context.fileName` says otherwise.
    Layout {
        kind: HarnessKind::Gemini,
        skill_dirs: &[".gemini/skills", ".agents/skills"],
        instruction_files: &[".gemini/GEMINI.md"],
        hook_config: Some(".gemini/settings.json"),
        command_dirs: &[],
        agent_dirs: &[],
        marker: ".gemini/tmp",
        project_skill_dirs: &[".gemini/skills", ".agents/skills"],
        project_instructions: &["GEMINI.md"],
    },
    // GitHub Copilot CLI, checked on 1.0.117 with a throwaway home (`copilot skill list`,
    // `copilot help config`, `copilot help hooks`). Hooks are a folder of JSON files, so
    // Mixtape keeps its own `mixtape.json` there.
    Layout {
        kind: HarnessKind::Copilot,
        skill_dirs: &[".copilot/skills", ".agents/skills"],
        instruction_files: &[".copilot/copilot-instructions.md"],
        hook_config: Some(".copilot/hooks"),
        command_dirs: &[],
        agent_dirs: &[],
        marker: ".copilot",
        project_skill_dirs: &[".github/skills", ".agents/skills", ".claude/skills"],
        project_instructions: &[
            "AGENTS.md",
            "CLAUDE.md",
            "GEMINI.md",
            ".github/copilot-instructions.md",
        ],
    },
    // Kiro (IDE and `kiro-cli`), from kiro.dev's docs: skills only in its own folder, and
    // `AGENTS.md` in the global steering folder. Its hook files aren't written: which
    // shell runs them, and whether they allow comments, isn't documented.
    Layout {
        kind: HarnessKind::Kiro,
        skill_dirs: &[".kiro/skills"],
        instruction_files: &[".kiro/steering/AGENTS.md"],
        hook_config: None,
        command_dirs: &[],
        agent_dirs: &[],
        marker: ".kiro",
        project_skill_dirs: &[".kiro/skills"],
        project_instructions: &["AGENTS.md"],
    },
    // T3 Code runs the other harnesses and reads their files.
    Layout {
        kind: HarnessKind::T3,
        skill_dirs: &[],
        instruction_files: &[],
        hook_config: None,
        command_dirs: &[],
        agent_dirs: &[],
        marker: ".t3",
        project_skill_dirs: &[],
        project_instructions: &[],
    },
    // Herdr is a terminal workspace for the other harnesses, like T3 Code; its
    // `config.toml` holds layout and keys, not skills, instructions or MCP servers.
    Layout {
        kind: HarnessKind::Herdr,
        skill_dirs: &[],
        instruction_files: &[],
        hook_config: None,
        command_dirs: &[],
        agent_dirs: &[],
        marker: ".config/herdr",
        project_skill_dirs: &[],
        project_instructions: &[],
    },
    // Claude Desktop consumes skills, memory, and instructions through the `mixtape` MCP
    // server over stdio (`mxtp mcp-stdio`), so it has no local skill/instruction/hook folders.
    Layout {
        kind: HarnessKind::ClaudeDesktop,
        skill_dirs: &[],
        instruction_files: &[],
        hook_config: None,
        command_dirs: &[],
        agent_dirs: &[],
        marker: CLAUDE_DESKTOP_DIR,
        project_skill_dirs: &[],
        project_instructions: &[],
    },
];

#[must_use]
pub fn layouts() -> &'static [Layout] {
    &LAYOUTS
}

/// Claude Code's own memory folder for a project: `~/.claude/projects/<path>/memory`,
/// where `<path>` is the repo's absolute path with every other character turned into `-`.
#[must_use]
pub fn claude_project_memory(home: &Path, repo: &Path) -> PathBuf {
    let key: String = repo
        .to_string_lossy()
        .chars()
        .map(|c| if c.is_ascii_alphanumeric() { c } else { '-' })
        .collect();
    home.join(".claude/projects").join(key).join("memory")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn every_harness_has_exactly_one_layout() {
        for kind in HarnessKind::ALL {
            assert_eq!(
                LAYOUTS.iter().filter(|l| l.kind == kind).count(),
                1,
                "{kind}"
            );
        }
    }

    #[test]
    fn paths_are_relative_and_stay_inside() {
        for l in &LAYOUTS {
            let all = l
                .skill_dirs
                .iter()
                .chain(l.instruction_files)
                .chain(l.hook_config.iter())
                .chain(l.command_dirs)
                .chain(l.agent_dirs)
                .chain(l.project_skill_dirs)
                .chain(l.project_instructions);
            for p in all.chain([&l.marker]) {
                assert!(
                    !p.starts_with('/') && !p.split('/').any(|s| s == ".."),
                    "{p}"
                );
            }
        }
    }

    #[test]
    fn harness_facts_table_covers_every_home_path() {
        let doc = include_str!("../HARNESSES.md");
        for l in &LAYOUTS {
            for p in l
                .skill_dirs
                .iter()
                .chain(l.instruction_files)
                .chain(l.hook_config.iter())
                .chain(l.command_dirs)
                .chain(l.agent_dirs)
            {
                assert!(doc.contains(&format!("`{p}`")), "HARNESSES.md lacks {p}");
            }
        }
    }

    #[test]
    fn claude_memory_folder_matches_claude_code() {
        assert_eq!(
            claude_project_memory(Path::new("/home/u"), Path::new("/home/u/Projects/my.app")),
            PathBuf::from("/home/u/.claude/projects/-home-u-Projects-my-app/memory")
        );
    }
}
