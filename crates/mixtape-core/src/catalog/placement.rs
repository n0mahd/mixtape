//! Where each skill goes: which agents get it and, for a global skill, whether it is used
//! everywhere or only in some projects. Stored in the knowledge repo as
//! `mixtape/placements.toml`, which lists only exceptions: a skill that isn't listed is on for
//! every agent, everywhere its home implies (decision 0027).
//!
//! ```toml
//! [global.pdf-tools]
//! off = ["codex", "pi"]           # these agents don't get it
//! only-projects = ["mixtape"]       # used in these projects only, not globally
//!
//! [project.mixtape.release-notes]  # a skill in mixtape's own .agents/skills
//! off = ["claude-code"]
//!
//! [command.review]                # a slash command (`commands/review.md`)
//! off = ["pi"]
//!
//! [agent.reviewer]                # a subagent (`agents/reviewer.md`)
//! off = ["open-code"]
//!
//! [keep]                          # outside items the owner chose to leave (Tidy up)
//! items = ["skill:~/.claude/skills/omarchy"]
//!
//! [instructions]                  # how agents read instruction files
//! claude-reads-agents-md = "alongside"
//! ```

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};

use super::{DefKind, SkillHome};
use crate::kernel::{HarnessKind, Scope, Slug};

/// The file's path inside the knowledge repo.
pub const PLACEMENTS_FILE: &str = "mixtape/placements.toml";

/// Maximum length in bytes for a machine name stored in `mixtape/placements.toml`.
pub const MAX_MACHINE_NAME_BYTES: usize = 128;

/// How a skill is enabled on a specific machine.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum MachineMode {
    /// Follow automatic rules (`requires` checks on that machine; on if no `requires`).
    #[default]
    Auto,
    /// Explicitly excluded on this machine (silent, no warning).
    Off,
    /// Explicitly enabled on this machine, even when `requires` entries are missing.
    On,
}

impl MachineMode {
    pub const ALL: [Self; 3] = [Self::Auto, Self::Off, Self::On];

    /// The lowercase identifier used in forms, JSON API, and CLI.
    #[must_use]
    pub const fn id(self) -> &'static str {
        match self {
            Self::Auto => "auto",
            Self::Off => "off",
            Self::On => "on",
        }
    }

    #[must_use]
    pub fn from_id(raw: &str) -> Option<Self> {
        let s = raw.trim();
        Self::ALL
            .into_iter()
            .find(|v| v.id().eq_ignore_ascii_case(s))
    }
}

/// Validates a machine name for `machines-off` / `machines-on`: non-empty when trimmed,
/// at most 128 bytes, and free of control characters or path separators (`/` or `\`).
///
/// # Errors
/// Returns a short plain-English reason if the machine name is invalid.
pub fn validate_machine_name(raw: &str) -> Result<&str, &'static str> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("Machine name cannot be empty.");
    }
    if trimmed.len() > MAX_MACHINE_NAME_BYTES {
        return Err("Machine name is too long.");
    }
    if trimmed.chars().any(char::is_control) {
        return Err("Machine name cannot contain control characters.");
    }
    if trimmed.contains(['/', '\\']) {
        return Err("Machine name cannot contain slashes.");
    }
    Ok(trimmed)
}

/// One skill's exceptions. The default (nothing set) means on for every agent, everywhere.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case", deny_unknown_fields)]
pub struct Placement {
    /// Agents that must not get the skill.
    #[serde(default, skip_serializing_if = "BTreeSet::is_empty")]
    pub off: BTreeSet<HarnessKind>,
    /// For a global skill: use it only inside these projects, not in the login's home.
    /// `None` means globally. Ignored for a project's own skill.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub only_projects: Option<BTreeSet<Slug>>,
    /// Per-skill auto-update override: `Some(true)` = on, `Some(false)` = off,
    /// `None` = follow `[updates] auto-update-all`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub auto_update: Option<bool>,
    /// Machines explicitly opted out of this skill (silent exclusion, no warning).
    #[serde(default, skip_serializing_if = "BTreeSet::is_empty")]
    pub machines_off: BTreeSet<String>,
    /// Machines explicitly opted into this skill (overrides missing `requires`).
    #[serde(default, skip_serializing_if = "BTreeSet::is_empty")]
    pub machines_on: BTreeSet<String>,
}

impl Placement {
    #[must_use]
    pub fn is_default(&self) -> bool {
        self.off.is_empty()
            && self.only_projects.is_none()
            && self.auto_update.is_none()
            && self.machines_off.is_empty()
            && self.machines_on.is_empty()
    }

    /// Whether `kind` should get the skill.
    #[must_use]
    pub fn wants(&self, kind: HarnessKind) -> bool {
        !self.off.contains(&kind)
    }

    /// Whether a global skill is used in the login's home (not only in some projects).
    #[must_use]
    pub const fn global(&self) -> bool {
        self.only_projects.is_none()
    }

    /// Whether a global skill is used inside `project`. A global skill reaches every
    /// project through the home folders already, so this is only true when it is
    /// limited to some projects and `project` is one of them.
    #[must_use]
    pub fn linked_into(&self, project: &Slug) -> bool {
        self.only_projects
            .as_ref()
            .is_some_and(|p| p.contains(project))
    }

    /// How this skill is configured for `machine` (case-insensitive match).
    #[must_use]
    pub fn machine_mode(&self, machine: &str) -> MachineMode {
        let m = machine.trim();
        if m.is_empty() {
            return MachineMode::Auto;
        }
        if self
            .machines_off
            .iter()
            .any(|x| x.trim().eq_ignore_ascii_case(m))
        {
            MachineMode::Off
        } else if self
            .machines_on
            .iter()
            .any(|x| x.trim().eq_ignore_ascii_case(m))
        {
            MachineMode::On
        } else {
            MachineMode::Auto
        }
    }

    /// Sets `machine` to `mode`, enforcing mutual exclusivity between `machines_off` and
    /// `machines_on` (removing any case-insensitive matches from both sets first).
    ///
    /// # Errors
    /// Returns an error if `machine` fails [`validate_machine_name`].
    pub fn set_machine_mode(
        &mut self,
        machine: &str,
        mode: MachineMode,
    ) -> Result<(), &'static str> {
        let clean = validate_machine_name(machine)?;
        self.machines_off
            .retain(|x| !x.trim().eq_ignore_ascii_case(clean));
        self.machines_on
            .retain(|x| !x.trim().eq_ignore_ascii_case(clean));
        match mode {
            MachineMode::Auto => {}
            MachineMode::Off => {
                self.machines_off.insert(clean.to_owned());
            }
            MachineMode::On => {
                self.machines_on.insert(clean.to_owned());
            }
        }
        Ok(())
    }

    /// Clears all per-machine overrides, returning every machine to automatic behaviour.
    pub fn reset_machines(&mut self) {
        self.machines_off.clear();
        self.machines_on.clear();
    }

    /// Whether any machine has an explicit `off` or `on` override.
    #[must_use]
    pub fn has_machine_overrides(&self) -> bool {
        !self.machines_off.is_empty() || !self.machines_on.is_empty()
    }
}

/// Outside items the owner chose to leave where they are, so Tidy up stops offering them.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Keep {
    /// `<kind>:<path as shown>`, such as `skill:~/.claude/skills/omarchy`. Build keys with
    /// [`Keep::key`] so every page writes the same form.
    #[serde(default, skip_serializing_if = "BTreeSet::is_empty")]
    pub items: BTreeSet<String>,
}

/// What an outside item is, for its [`Keep`] key.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum KeepKind {
    Skill,
    Instruction,
    Memory,
    Hook,
    Command,
    Agent,
    /// A subagent definition in an agent's own folder (`~/.claude/agents/<name>.md`).
    Subagent,
}

impl Keep {
    /// The key for an item: its kind and its path as the hub shows it, with the home as
    /// `~` (never an absolute home path, which would put a username in git).
    #[must_use]
    pub fn key(kind: KeepKind, shown: &str) -> String {
        let kind = match kind {
            KeepKind::Skill => "skill",
            KeepKind::Instruction => "instruction",
            KeepKind::Memory => "memory",
            KeepKind::Hook => "hook",
            KeepKind::Command => "command",
            KeepKind::Agent => "agent",
            KeepKind::Subagent => "subagent",
        };
        format!("{kind}:{shown}")
    }

    #[must_use]
    pub fn keeps(&self, kind: KeepKind, shown: &str) -> bool {
        self.items.contains(&Self::key(kind, shown))
    }

    /// Machine-qualified key for a remote machine's outside item (`<kind>:<machine_lower>:<shown>`),
    /// so leaving an item outside on one machine does not hide a different machine's item.
    #[must_use]
    pub fn remote_key(kind: KeepKind, machine: &str, shown: &str) -> String {
        let kind = match kind {
            KeepKind::Skill => "skill",
            KeepKind::Instruction => "instruction",
            KeepKind::Memory => "memory",
            KeepKind::Hook => "hook",
            KeepKind::Command => "command",
            KeepKind::Agent => "agent",
            KeepKind::Subagent => "subagent",
        };
        format!("{kind}:{}:{shown}", machine.to_ascii_lowercase())
    }

    #[must_use]
    pub fn keeps_remote(&self, kind: KeepKind, machine: &str, shown: &str) -> bool {
        self.items.contains(&Self::remote_key(kind, machine, shown))
    }
}

/// The whole `mixtape/placements.toml`.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Placements {
    /// Global skills (private and public homes share one namespace), by name.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub global: BTreeMap<Slug, Placement>,
    /// A project's own skills, by project then skill name.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub project: BTreeMap<Slug, BTreeMap<Slug, Placement>>,
    /// Slash commands, by name. Only `off` applies: commands go in the home folders.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub command: BTreeMap<Slug, Placement>,
    /// Subagents, by name. Only `off` applies, as for commands.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub agent: BTreeMap<Slug, Placement>,
    #[serde(default, skip_serializing_if = "keep_is_empty")]
    pub keep: Keep,
    #[serde(default, skip_serializing_if = "InstructionSettings::is_default")]
    pub instructions: InstructionSettings,
    #[serde(default, skip_serializing_if = "UpdatesConfig::is_default")]
    pub updates: UpdatesConfig,
}

/// Skill auto-update settings (`[updates]` in `mixtape/placements.toml`).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case", deny_unknown_fields)]
pub struct UpdatesConfig {
    /// When true, every GitHub-tracked skill auto-updates unless its own `auto-update = false`.
    #[serde(default, skip_serializing_if = "is_false")]
    pub auto_update_all: bool,
}

#[allow(clippy::trivially_copy_pass_by_ref)]
fn is_false(b: &bool) -> bool {
    !*b
}

impl UpdatesConfig {
    #[must_use]
    pub const fn is_default(&self) -> bool {
        !self.auto_update_all
    }
}

fn keep_is_empty(k: &Keep) -> bool {
    k.items.is_empty()
}

/// When Claude Code reads a project's `AGENTS.md`. Claude Code's own setting (its built-in
/// AGENTS.md plugin's `instructionFiles` option); mxtp writes it into
/// `~/.claude/settings.json` on every machine.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum ClaudeAgentsMd {
    /// Only in a project with no `CLAUDE.md` (Claude Code's default).
    #[default]
    WhenNoClaudeMd,
    /// Beside `CLAUDE.md`.
    Alongside,
    /// Never.
    Never,
}

impl ClaudeAgentsMd {
    pub const ALL: [Self; 3] = [Self::WhenNoClaudeMd, Self::Alongside, Self::Never];

    /// The word in `mixtape/placements.toml` and in forms.
    #[must_use]
    pub const fn id(self) -> &'static str {
        match self {
            Self::WhenNoClaudeMd => "when-no-claude-md",
            Self::Alongside => "alongside",
            Self::Never => "never",
        }
    }

    #[must_use]
    pub fn from_id(id: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|v| v.id() == id)
    }
}

/// Per-project instruction file overrides (`[instructions.project.<slug>."<file>"]` in
/// `mixtape/placements.toml`).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case", deny_unknown_fields)]
pub struct ProjectInstructionRule {
    /// Agents explicitly opted out / silenced for this project instruction file.
    #[serde(default, skip_serializing_if = "BTreeSet::is_empty")]
    pub off: BTreeSet<HarnessKind>,
    /// Agents explicitly opted into a local git-excluded bridge for this file.
    #[serde(default, skip_serializing_if = "BTreeSet::is_empty")]
    pub bridge: BTreeSet<HarnessKind>,
}

impl ProjectInstructionRule {
    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.off.is_empty() && self.bridge.is_empty()
    }
}

/// How agents read instruction files, where the owner chose.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case", deny_unknown_fields)]
pub struct InstructionSettings {
    /// `None`: Mixtape leaves Claude Code's setting as each machine has it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub claude_reads_agents_md: Option<ClaudeAgentsMd>,
    /// Agents opted out of Global `AGENTS.md`.
    #[serde(default, skip_serializing_if = "BTreeSet::is_empty")]
    pub global_off: BTreeSet<HarnessKind>,
    /// Per-project instruction file rules, keyed by project slug -> instruction filename
    /// (for example `"CLAUDE.md"`, `"AGENTS.md"`, `"GEMINI.md"`, `"CLAUDE.local.md"`).
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub project: BTreeMap<String, BTreeMap<String, ProjectInstructionRule>>,
}

impl InstructionSettings {
    #[must_use]
    pub fn is_default(&self) -> bool {
        self.claude_reads_agents_md.is_none()
            && self.global_off.is_empty()
            && self
                .project
                .values()
                .all(|files| files.values().all(ProjectInstructionRule::is_empty))
    }

    /// Whether `h` is opted out of Global `AGENTS.md`.
    #[must_use]
    pub fn instruction_global_off(&self, h: HarnessKind) -> bool {
        self.global_off.contains(&h)
    }

    /// Opts `h` out of (`off == true`) or back into (`off == false`) Global `AGENTS.md`.
    /// Returns `true` if the stored set changed.
    pub fn set_instruction_global_off(&mut self, h: HarnessKind, off: bool) -> bool {
        if off {
            self.global_off.insert(h)
        } else {
            self.global_off.remove(&h)
        }
    }

    /// Returns the non-empty rule for `(slug, file)`, if any.
    #[must_use]
    pub fn project_instruction_rule(
        &self,
        slug: &str,
        file: &str,
    ) -> Option<&ProjectInstructionRule> {
        self.project
            .get(slug)
            .and_then(|files| files.get(file))
            .filter(|rule| !rule.is_empty())
    }

    /// Sets whether `h` is explicitly opted out of project `slug`'s instruction `file`.
    /// Mutually exclusive with `bridge`; auto-prunes empty rules and empty project maps.
    /// Returns `true` if the stored rules changed.
    pub fn set_project_instruction_off(
        &mut self,
        slug: &str,
        file: &str,
        h: HarnessKind,
        off: bool,
    ) -> bool {
        if off {
            let rule = self
                .project
                .entry(slug.to_owned())
                .or_default()
                .entry(file.to_owned())
                .or_default();
            let cleared_bridge = rule.bridge.remove(&h);
            let inserted_off = rule.off.insert(h);
            cleared_bridge || inserted_off
        } else {
            let Some(files) = self.project.get_mut(slug) else {
                return false;
            };
            let Some(rule) = files.get_mut(file) else {
                return false;
            };
            let removed = rule.off.remove(&h);
            if rule.is_empty() {
                files.remove(file);
            }
            if files.is_empty() {
                self.project.remove(slug);
            }
            removed
        }
    }

    /// Sets whether `h` is explicitly opted into a local git-excluded bridge for project
    /// `slug`'s instruction `file`. Mutually exclusive with `off`; auto-prunes empty rules
    /// and empty project maps. Returns `true` if the stored rules changed.
    pub fn set_project_instruction_bridge(
        &mut self,
        slug: &str,
        file: &str,
        h: HarnessKind,
        on: bool,
    ) -> bool {
        if on {
            let rule = self
                .project
                .entry(slug.to_owned())
                .or_default()
                .entry(file.to_owned())
                .or_default();
            let cleared_off = rule.off.remove(&h);
            let inserted_bridge = rule.bridge.insert(h);
            cleared_off || inserted_bridge
        } else {
            let Some(files) = self.project.get_mut(slug) else {
                return false;
            };
            let Some(rule) = files.get_mut(file) else {
                return false;
            };
            let removed = rule.bridge.remove(&h);
            if rule.is_empty() {
                files.remove(file);
            }
            if files.is_empty() {
                self.project.remove(slug);
            }
            removed
        }
    }
}

/// A local git-excluded bridge in a project root that lets an agent read an instruction
/// file whose filename that agent does not load natively.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum InstructionBridgeKind {
    /// Relative symlink `<project_root>/<link_name> -> <target>`.
    Symlink {
        link_name: &'static str,
        target: String,
    },
    /// Claude Code import file `<project_root>/<file_name>` containing the Mixtape bridge
    /// marker and `@<import_target>`.
    ClaudeImport {
        file_name: &'static str,
        import_target: String,
    },
}

impl InstructionBridgeKind {
    /// The output filename created in the project root (`link_name` or `file_name`).
    #[must_use]
    pub const fn output_file(&self) -> &'static str {
        match self {
            Self::Symlink { link_name, .. } => link_name,
            Self::ClaudeImport { file_name, .. } => file_name,
        }
    }

    /// The source instruction filename in the project root that this bridge points to.
    #[must_use]
    pub fn source_file(&self) -> &str {
        match self {
            Self::Symlink { target, .. } => target,
            Self::ClaudeImport { import_target, .. } => import_target,
        }
    }
}

/// Returns whether `name` is a plain single-segment root filename without path separators,
/// traversal (`..`), or control characters (including NUL).
fn is_plain_root_filename(name: &str) -> bool {
    !name.is_empty()
        && name != "."
        && name != ".."
        && !name.contains(['/', '\\', '\0'])
        && !name.contains("..")
        && !name.chars().any(char::is_control)
}

/// Returns the local git-excluded bridge that lets `harness` read `source_file` in a
/// project root, or `None` if `harness` already loads `source_file` natively, is a host
/// without project instruction files, or `source_file` is not a supported plain root
/// instruction filename.
///
/// Aligned with `mixtape-harness::readers`:
/// - `CLAUDE.md`: Codex, Antigravity, Kiro -> symlink `AGENTS.md`; Gemini -> symlink
///   `GEMINI.md`. (Claude Code, `OpenCode`, Pi, Amp, Muse, Grok, Cursor, Copilot read it
///   natively.)
/// - `CLAUDE.local.md`: Codex, `OpenCode`, Pi, Antigravity, Amp, Muse, Copilot, Kiro ->
///   symlink `AGENTS.md`; Gemini -> symlink `GEMINI.md`. (Claude Code, Grok, Cursor read
///   it natively.)
/// - `AGENTS.md`: Claude Code -> `CLAUDE.md` import (`@AGENTS.md`); Gemini -> symlink
///   `GEMINI.md`. (All other 10 agents read `AGENTS.md` natively.)
/// - `GEMINI.md`: Codex, `OpenCode`, Pi, Amp, Muse, Cursor, Kiro -> symlink `AGENTS.md`;
///   Claude Code -> `CLAUDE.md` import (`@GEMINI.md`). (Antigravity, Gemini, Copilot read
///   `GEMINI.md` natively; Grok skips git-ignored files so a local git-excluded bridge
///   would be ignored.)
#[must_use]
pub fn bridge_for_project_instruction(
    source_file: &str,
    harness: HarnessKind,
) -> Option<InstructionBridgeKind> {
    if !is_plain_root_filename(source_file) || harness.is_host() {
        return None;
    }
    match source_file {
        "CLAUDE.md" => match harness {
            HarnessKind::Codex | HarnessKind::Antigravity | HarnessKind::Kiro => {
                Some(InstructionBridgeKind::Symlink {
                    link_name: "AGENTS.md",
                    target: source_file.to_owned(),
                })
            }
            HarnessKind::Gemini => Some(InstructionBridgeKind::Symlink {
                link_name: "GEMINI.md",
                target: source_file.to_owned(),
            }),
            _ => None,
        },
        "CLAUDE.local.md" => match harness {
            HarnessKind::Codex
            | HarnessKind::OpenCode
            | HarnessKind::Pi
            | HarnessKind::Antigravity
            | HarnessKind::Amp
            | HarnessKind::Muse
            | HarnessKind::Copilot
            | HarnessKind::Kiro => Some(InstructionBridgeKind::Symlink {
                link_name: "AGENTS.md",
                target: source_file.to_owned(),
            }),
            HarnessKind::Gemini => Some(InstructionBridgeKind::Symlink {
                link_name: "GEMINI.md",
                target: source_file.to_owned(),
            }),
            _ => None,
        },
        "AGENTS.md" => match harness {
            HarnessKind::ClaudeCode => Some(InstructionBridgeKind::ClaudeImport {
                file_name: "CLAUDE.md",
                import_target: "AGENTS.md".to_owned(),
            }),
            HarnessKind::Gemini => Some(InstructionBridgeKind::Symlink {
                link_name: "GEMINI.md",
                target: "AGENTS.md".to_owned(),
            }),
            _ => None,
        },
        "GEMINI.md" => match harness {
            HarnessKind::Codex
            | HarnessKind::OpenCode
            | HarnessKind::Pi
            | HarnessKind::Amp
            | HarnessKind::Muse
            | HarnessKind::Cursor
            | HarnessKind::Kiro => Some(InstructionBridgeKind::Symlink {
                link_name: "AGENTS.md",
                target: "GEMINI.md".to_owned(),
            }),
            HarnessKind::ClaudeCode => Some(InstructionBridgeKind::ClaudeImport {
                file_name: "CLAUDE.md",
                import_target: "GEMINI.md".to_owned(),
            }),
            _ => None,
        },
        _ => None,
    }
}

static DEFAULT: Placement = Placement {
    off: BTreeSet::new(),
    only_projects: None,
    auto_update: None,
    machines_off: BTreeSet::new(),
    machines_on: BTreeSet::new(),
};

impl Placements {
    /// The placement of a skill; the default when it isn't listed.
    #[must_use]
    pub fn of(&self, home: &SkillHome, name: &Slug) -> &Placement {
        let found = match home {
            SkillHome::Private | SkillHome::Public => self.global.get(name),
            SkillHome::Project(p) => self.project.get(p).and_then(|m| m.get(name)),
        };
        found.unwrap_or(&DEFAULT)
    }

    /// Sets a skill's placement, dropping the entry when it is back to the default so the
    /// file keeps listing only exceptions.
    pub fn set(&mut self, home: &SkillHome, name: &Slug, placement: Placement) {
        let mut placement = placement;
        if matches!(home, SkillHome::Project(_)) {
            placement.only_projects = None;
        }
        match home {
            SkillHome::Private | SkillHome::Public => {
                if placement.is_default() {
                    self.global.remove(name);
                } else {
                    self.global.insert(name.clone(), placement);
                }
            }
            SkillHome::Project(p) => {
                let map = self.project.entry(p.clone()).or_default();
                if placement.is_default() {
                    map.remove(name);
                } else {
                    map.insert(name.clone(), placement);
                }
                if map.is_empty() {
                    self.project.remove(p);
                }
            }
        }
    }

    fn defs_mut(&mut self, kind: DefKind) -> &mut BTreeMap<Slug, Placement> {
        match kind {
            DefKind::Command => &mut self.command,
            DefKind::Agent => &mut self.agent,
        }
    }

    /// The placement of a command or subagent; the default when it isn't listed.
    #[must_use]
    pub fn of_def(&self, kind: DefKind, name: &Slug) -> &Placement {
        let map = match kind {
            DefKind::Command => &self.command,
            DefKind::Agent => &self.agent,
        };
        map.get(name).unwrap_or(&DEFAULT)
    }

    /// Sets which agents a command or subagent is off for, dropping the entry when none
    /// are. `only_projects` doesn't apply to them and is dropped.
    pub fn set_def(&mut self, kind: DefKind, name: &Slug, placement: Placement) {
        let map = self.defs_mut(kind);
        if placement.off.is_empty() {
            map.remove(name);
        } else {
            map.insert(
                name.clone(),
                Placement {
                    off: placement.off,
                    only_projects: None,
                    auto_update: None,
                    machines_off: BTreeSet::new(),
                    machines_on: BTreeSet::new(),
                },
            );
        }
    }

    /// Forgets a skill (after it is deleted or moved to another home).
    pub fn remove(&mut self, home: &SkillHome, name: &Slug) {
        self.set(home, name, Placement::default());
    }

    /// Whether background auto-update is enabled for the skill in `scope`:
    /// per-skill `auto_update` override when set, otherwise `updates.auto_update_all`.
    #[must_use]
    pub fn auto_updates_skill(&self, scope: &Scope, name: &Slug) -> bool {
        let placement = match scope {
            Scope::Global => self.global.get(name),
            Scope::Project(p) => self.project.get(p).and_then(|m| m.get(name)),
        };
        placement
            .and_then(|p| p.auto_update)
            .unwrap_or(self.updates.auto_update_all)
    }

    /// Sets or clears a skill's per-skill `auto_update` override, removing the table
    /// when it returns to default so the file stays minimal.
    pub fn set_auto_update(&mut self, scope: &Scope, name: &Slug, value: Option<bool>) {
        let home = match scope {
            Scope::Global => SkillHome::Private,
            Scope::Project(p) => SkillHome::Project(p.clone()),
        };
        let mut p = self.of(&home, name).clone();
        p.auto_update = value;
        self.set(&home, name, p);
    }

    /// Whether `h` is opted out of Global `AGENTS.md`.
    #[must_use]
    pub fn instruction_global_off(&self, h: HarnessKind) -> bool {
        self.instructions.instruction_global_off(h)
    }

    /// Opts `h` out of (`off == true`) or back into (`off == false`) Global `AGENTS.md`.
    /// Returns `true` if the stored set changed.
    pub fn set_instruction_global_off(&mut self, h: HarnessKind, off: bool) -> bool {
        self.instructions.set_instruction_global_off(h, off)
    }

    /// Returns the non-empty instruction rule for project `slug` and `file`, if any.
    #[must_use]
    pub fn project_instruction_rule(
        &self,
        slug: &str,
        file: &str,
    ) -> Option<&ProjectInstructionRule> {
        self.instructions.project_instruction_rule(slug, file)
    }

    /// Sets whether `h` is explicitly opted out of project `slug`'s instruction `file`.
    /// Mutually exclusive with `bridge`; auto-prunes empty rules and empty project maps.
    pub fn set_project_instruction_off(
        &mut self,
        slug: &str,
        file: &str,
        h: HarnessKind,
        off: bool,
    ) -> bool {
        self.instructions
            .set_project_instruction_off(slug, file, h, off)
    }

    /// Sets whether `h` is explicitly opted into a local git-excluded bridge for project
    /// `slug`'s instruction `file`. Mutually exclusive with `off`; auto-prunes empty rules
    /// and empty project maps.
    pub fn set_project_instruction_bridge(
        &mut self,
        slug: &str,
        file: &str,
        h: HarnessKind,
        on: bool,
    ) -> bool {
        self.instructions
            .set_project_instruction_bridge(slug, file, h, on)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn slug(s: &str) -> Slug {
        Slug::new(s).unwrap()
    }

    #[test]
    fn unlisted_skills_are_on_everywhere() {
        let p = Placements::default();
        let got = p.of(&SkillHome::Private, &slug("x"));
        assert!(got.wants(HarnessKind::Codex) && got.global());
    }

    #[test]
    fn setting_the_default_removes_the_entry() {
        let mut p = Placements::default();
        let home = SkillHome::Project(slug("mixtape"));
        let mut off = Placement::default();
        off.off.insert(HarnessKind::ClaudeCode);
        p.set(&home, &slug("x"), off);
        assert!(!p.of(&home, &slug("x")).wants(HarnessKind::ClaudeCode));
        p.set(&home, &slug("x"), Placement::default());
        assert_eq!(p, Placements::default());
    }

    #[test]
    fn claude_choice_ids_round_trip() {
        for v in ClaudeAgentsMd::ALL {
            assert_eq!(ClaudeAgentsMd::from_id(v.id()), Some(v));
        }
        assert_eq!(ClaudeAgentsMd::from_id("sometimes"), None);
        assert!(Placements::default().instructions.is_default());
    }

    #[test]
    fn commands_and_subagents_list_only_agents_off() {
        let mut p = Placements::default();
        let off = |k: &[HarnessKind]| Placement {
            off: k.iter().copied().collect(),
            only_projects: Some(BTreeSet::from([slug("ignored")])),
            auto_update: None,
            machines_off: BTreeSet::new(),
            machines_on: BTreeSet::new(),
        };
        p.set_def(DefKind::Command, &slug("review"), off(&[HarnessKind::Pi]));
        p.set_def(DefKind::Agent, &slug("review"), off(&[HarnessKind::Codex]));
        assert!(
            !p.of_def(DefKind::Command, &slug("review"))
                .wants(HarnessKind::Pi)
        );
        assert!(
            p.of_def(DefKind::Command, &slug("review"))
                .wants(HarnessKind::Codex)
        );
        assert!(
            !p.of_def(DefKind::Agent, &slug("review"))
                .wants(HarnessKind::Codex)
        );
        assert!(p.of_def(DefKind::Agent, &slug("review")).global());
        p.set_def(DefKind::Command, &slug("review"), Placement::default());
        p.set_def(DefKind::Agent, &slug("review"), Placement::default());
        assert_eq!(p, Placements::default());
        assert_eq!(
            Keep::key(KeepKind::Command, "~/.claude/commands/x.md"),
            "command:~/.claude/commands/x.md"
        );
    }

    #[test]
    fn a_project_skill_cannot_be_limited_to_projects() {
        let mut p = Placements::default();
        let home = SkillHome::Project(slug("mixtape"));
        p.set(
            &home,
            &slug("x"),
            Placement {
                off: BTreeSet::new(),
                only_projects: Some(BTreeSet::from([slug("other")])),
                auto_update: None,
                machines_off: BTreeSet::new(),
                machines_on: BTreeSet::new(),
            },
        );
        assert_eq!(p, Placements::default());
    }

    #[test]
    fn auto_update_settings_follow_overrides_and_elide_defaults() {
        let mut p = Placements::default();
        let skill = slug("socratic-tutor");
        let proj = slug("shop");
        let pskill = slug("charts");

        // Off by default everywhere.
        assert!(!p.auto_updates_skill(&Scope::Global, &skill));
        assert!(!p.auto_updates_skill(&Scope::Project(proj.clone()), &pskill));
        assert_eq!(serde_json::to_string(&p).unwrap(), "{}");

        // Turning auto_update_all on enables every skill unless explicitly opted out.
        p.updates.auto_update_all = true;
        assert!(p.auto_updates_skill(&Scope::Global, &skill));
        assert!(p.auto_updates_skill(&Scope::Project(proj.clone()), &pskill));
        let json = serde_json::to_string(&p).unwrap();
        assert!(
            json.contains("\"updates\":{\"auto-update-all\":true}"),
            "{json}"
        );
        assert_eq!(serde_json::from_str::<Placements>(&json).unwrap(), p);

        // Per-skill opt-out overrides auto_update_all.
        p.set_auto_update(&Scope::Global, &skill, Some(false));
        assert!(!p.auto_updates_skill(&Scope::Global, &skill));
        let json = serde_json::to_string(&p).unwrap();
        assert!(json.contains("\"auto-update\":false"), "{json}");
        assert_eq!(serde_json::from_str::<Placements>(&json).unwrap(), p);

        // Per-skill opt-in overrides auto_update_all = false.
        p.updates.auto_update_all = false;
        p.set_auto_update(&Scope::Global, &skill, Some(true));
        p.set_auto_update(&Scope::Project(proj.clone()), &pskill, Some(true));
        assert!(p.auto_updates_skill(&Scope::Global, &skill));
        assert!(p.auto_updates_skill(&Scope::Project(proj.clone()), &pskill));
        let json = serde_json::to_string(&p).unwrap();
        assert!(
            !json.contains("\"updates\""),
            "default updates elided: {json}"
        );
        assert_eq!(serde_json::from_str::<Placements>(&json).unwrap(), p);

        // Clearing back to None drops the tables completely.
        p.set_auto_update(&Scope::Global, &skill, None);
        p.set_auto_update(&Scope::Project(proj.clone()), &pskill, None);
        assert_eq!(p, Placements::default());
        assert_eq!(serde_json::to_string(&p).unwrap(), "{}");
    }

    #[test]
    fn instruction_settings_roundtrip_mutual_exclusivity_and_pruning() {
        let mut p = Placements::default();
        assert!(p.instructions.is_default());
        assert!(!p.instruction_global_off(HarnessKind::Codex));
        assert_eq!(p.project_instruction_rule("mixtape", "CLAUDE.md"), None);
        assert_eq!(serde_json::to_string(&p).unwrap(), "{}");

        // Global off toggle and idempotency.
        assert!(p.set_instruction_global_off(HarnessKind::Codex, true));
        assert!(!p.set_instruction_global_off(HarnessKind::Codex, true));
        assert!(p.instruction_global_off(HarnessKind::Codex));
        assert!(!p.instructions.is_default());

        // Project bridge and off are mutually exclusive.
        assert!(p.set_project_instruction_bridge("mixtape", "CLAUDE.md", HarnessKind::Codex, true));
        assert!(!p.set_project_instruction_bridge(
            "mixtape",
            "CLAUDE.md",
            HarnessKind::Codex,
            true
        ));
        let rule = p.project_instruction_rule("mixtape", "CLAUDE.md").unwrap();
        assert!(rule.bridge.contains(&HarnessKind::Codex));
        assert!(rule.off.is_empty());

        // Setting `off = true` removes the same harness from `bridge`.
        assert!(p.set_project_instruction_off("mixtape", "CLAUDE.md", HarnessKind::Codex, true));
        let rule = p.project_instruction_rule("mixtape", "CLAUDE.md").unwrap();
        assert!(rule.off.contains(&HarnessKind::Codex));
        assert!(!rule.bridge.contains(&HarnessKind::Codex));

        // Setting `bridge = true` removes the same harness from `off`.
        assert!(p.set_project_instruction_bridge("mixtape", "CLAUDE.md", HarnessKind::Codex, true));
        assert!(p.set_project_instruction_bridge(
            "mixtape",
            "CLAUDE.md",
            HarnessKind::Gemini,
            true
        ));
        let rule = p.project_instruction_rule("mixtape", "CLAUDE.md").unwrap();
        assert!(rule.off.is_empty());
        assert_eq!(
            rule.bridge,
            BTreeSet::from([HarnessKind::Codex, HarnessKind::Gemini])
        );

        // Serde round-trip preserves exact kebab-case keys.
        p.instructions.claude_reads_agents_md = Some(ClaudeAgentsMd::Alongside);
        let json = serde_json::to_string(&p).unwrap();
        assert!(json.contains("\"global-off\":[\"codex\"]"), "{json}");
        assert!(
            json.contains("\"claude-reads-agents-md\":\"alongside\""),
            "{json}"
        );
        assert!(json.contains("\"CLAUDE.md\""), "{json}");
        assert_eq!(serde_json::from_str::<Placements>(&json).unwrap(), p);

        // Clearing everything back to defaults prunes nested project maps and elides [instructions].
        p.instructions.claude_reads_agents_md = None;
        assert!(p.set_instruction_global_off(HarnessKind::Codex, false));
        assert!(!p.set_instruction_global_off(HarnessKind::Codex, false));
        assert!(p.set_project_instruction_bridge(
            "mixtape",
            "CLAUDE.md",
            HarnessKind::Codex,
            false
        ));
        assert!(p.set_project_instruction_bridge(
            "mixtape",
            "CLAUDE.md",
            HarnessKind::Gemini,
            false
        ));
        assert!(!p.set_project_instruction_bridge(
            "mixtape",
            "CLAUDE.md",
            HarnessKind::Gemini,
            false
        ));
        assert!(!p.set_project_instruction_off("mixtape", "CLAUDE.md", HarnessKind::Codex, false));
        assert!(p.instructions.project.is_empty());
        assert!(p.instructions.is_default());
        assert_eq!(p, Placements::default());
        assert_eq!(serde_json::to_string(&p).unwrap(), "{}");
    }

    #[test]
    fn bridge_for_project_instruction_covers_all_harnesses_and_rejects_bad_paths() {
        use HarnessKind::{
            Amp, Antigravity, ClaudeCode, ClaudeDesktop, Codex, Copilot, Cursor, Gemini, Grok,
            Herdr, Kiro, Muse, OpenCode, Pi, T3,
        };
        use InstructionBridgeKind::{ClaudeImport, Symlink};

        let sym = |link: &'static str, target: &str| {
            Some(Symlink {
                link_name: link,
                target: target.to_owned(),
            })
        };
        let imp = |file: &'static str, target: &str| {
            Some(ClaudeImport {
                file_name: file,
                import_target: target.to_owned(),
            })
        };

        for (file, harness, want) in [
            // CLAUDE.md
            ("CLAUDE.md", ClaudeCode, None),
            ("CLAUDE.md", Codex, sym("AGENTS.md", "CLAUDE.md")),
            ("CLAUDE.md", OpenCode, None),
            ("CLAUDE.md", Pi, None),
            ("CLAUDE.md", Antigravity, sym("AGENTS.md", "CLAUDE.md")),
            ("CLAUDE.md", Amp, None),
            ("CLAUDE.md", Muse, None),
            ("CLAUDE.md", Grok, None),
            ("CLAUDE.md", Cursor, None),
            ("CLAUDE.md", Gemini, sym("GEMINI.md", "CLAUDE.md")),
            ("CLAUDE.md", Copilot, None),
            ("CLAUDE.md", Kiro, sym("AGENTS.md", "CLAUDE.md")),
            // CLAUDE.local.md
            ("CLAUDE.local.md", ClaudeCode, None),
            (
                "CLAUDE.local.md",
                Codex,
                sym("AGENTS.md", "CLAUDE.local.md"),
            ),
            (
                "CLAUDE.local.md",
                OpenCode,
                sym("AGENTS.md", "CLAUDE.local.md"),
            ),
            ("CLAUDE.local.md", Pi, sym("AGENTS.md", "CLAUDE.local.md")),
            (
                "CLAUDE.local.md",
                Antigravity,
                sym("AGENTS.md", "CLAUDE.local.md"),
            ),
            ("CLAUDE.local.md", Amp, sym("AGENTS.md", "CLAUDE.local.md")),
            ("CLAUDE.local.md", Muse, sym("AGENTS.md", "CLAUDE.local.md")),
            ("CLAUDE.local.md", Grok, None),
            ("CLAUDE.local.md", Cursor, None),
            (
                "CLAUDE.local.md",
                Gemini,
                sym("GEMINI.md", "CLAUDE.local.md"),
            ),
            (
                "CLAUDE.local.md",
                Copilot,
                sym("AGENTS.md", "CLAUDE.local.md"),
            ),
            ("CLAUDE.local.md", Kiro, sym("AGENTS.md", "CLAUDE.local.md")),
            // AGENTS.md
            ("AGENTS.md", ClaudeCode, imp("CLAUDE.md", "AGENTS.md")),
            ("AGENTS.md", Codex, None),
            ("AGENTS.md", OpenCode, None),
            ("AGENTS.md", Pi, None),
            ("AGENTS.md", Antigravity, None),
            ("AGENTS.md", Amp, None),
            ("AGENTS.md", Muse, None),
            ("AGENTS.md", Grok, None),
            ("AGENTS.md", Cursor, None),
            ("AGENTS.md", Gemini, sym("GEMINI.md", "AGENTS.md")),
            ("AGENTS.md", Copilot, None),
            ("AGENTS.md", Kiro, None),
            // GEMINI.md
            ("GEMINI.md", ClaudeCode, imp("CLAUDE.md", "GEMINI.md")),
            ("GEMINI.md", Codex, sym("AGENTS.md", "GEMINI.md")),
            ("GEMINI.md", OpenCode, sym("AGENTS.md", "GEMINI.md")),
            ("GEMINI.md", Pi, sym("AGENTS.md", "GEMINI.md")),
            ("GEMINI.md", Antigravity, None),
            ("GEMINI.md", Amp, sym("AGENTS.md", "GEMINI.md")),
            ("GEMINI.md", Muse, sym("AGENTS.md", "GEMINI.md")),
            ("GEMINI.md", Grok, None),
            ("GEMINI.md", Cursor, sym("AGENTS.md", "GEMINI.md")),
            ("GEMINI.md", Gemini, None),
            ("GEMINI.md", Copilot, None),
            ("GEMINI.md", Kiro, sym("AGENTS.md", "GEMINI.md")),
            // Hosts never bridge.
            ("CLAUDE.md", T3, None),
            ("CLAUDE.md", Herdr, None),
            ("CLAUDE.md", ClaudeDesktop, None),
            ("AGENTS.md", T3, None),
            ("GEMINI.md", Herdr, None),
        ] {
            assert_eq!(
                bridge_for_project_instruction(file, harness),
                want,
                "{file} / {harness}"
            );
        }
    }

    #[test]
    fn bridge_for_project_instruction_rejects_bad_and_unknown_paths() {
        for bad in [
            "",
            ".",
            "..",
            "../CLAUDE.md",
            ".claude/CLAUDE.md",
            "sub/AGENTS.md",
            "CLAUDE.md/..",
            "a\\CLAUDE.md",
            "CLAUDE..md",
            "README.md",
            "CLAUDE.md\0",
            "CLAUDE.md\n",
            "CLAUDE.md\r",
            "CLAUDE.md\t",
            "CLAUDE.md\x1b",
        ] {
            for h in HarnessKind::ALL {
                assert_eq!(bridge_for_project_instruction(bad, h), None, "{bad:?} {h}");
            }
        }
    }

    #[test]
    fn legacy_instructions_settings_deserialize_with_empty_defaults() {
        let legacy: Placements =
            serde_json::from_str(r#"{"instructions":{"claude-reads-agents-md":"alongside"}}"#)
                .unwrap();
        assert_eq!(
            legacy.instructions.claude_reads_agents_md,
            Some(ClaudeAgentsMd::Alongside)
        );
        assert!(legacy.instructions.global_off.is_empty());
        assert!(legacy.instructions.project.is_empty());
        assert!(!legacy.instructions.is_default());
    }

    #[test]
    fn machine_modes_round_trip_case_insensitive_exclusive_and_validated() {
        let mut p = Placement::default();
        assert!(p.is_default());
        assert!(!p.has_machine_overrides());
        assert_eq!(p.machine_mode("workstation"), MachineMode::Auto);

        p.set_machine_mode("  workstation  ", MachineMode::Off)
            .unwrap();
        assert!(!p.is_default());
        assert!(p.has_machine_overrides());
        assert_eq!(p.machine_mode("workstation"), MachineMode::Off);
        assert_eq!(p.machine_mode("WORKSTATION"), MachineMode::Off);
        assert!(p.machines_off.contains("workstation"));
        assert!(p.machines_on.is_empty());

        // Switching the same machine (even with different case) to On removes it from Off.
        p.set_machine_mode("Workstation", MachineMode::On).unwrap();
        assert_eq!(p.machine_mode("workstation"), MachineMode::On);
        assert!(p.machines_off.is_empty());
        assert_eq!(p.machines_on.len(), 1);
        assert!(p.machines_on.contains("Workstation"));

        // Second machine Off alongside first machine On.
        p.set_machine_mode("macbook-air", MachineMode::Off).unwrap();
        assert_eq!(p.machine_mode("macbook-air"), MachineMode::Off);
        assert_eq!(p.machine_mode("workstation"), MachineMode::On);
        assert_eq!(p.machine_mode("other-box"), MachineMode::Auto);

        // JSON/serde round-trip preserves kebab-case keys.
        let mut all = Placements::default();
        all.set(&SkillHome::Private, &slug("apple-release"), p.clone());
        let json = serde_json::to_string(&all).unwrap();
        assert!(
            json.contains("\"machines-off\":[\"macbook-air\"]"),
            "{json}"
        );
        assert!(json.contains("\"machines-on\":[\"Workstation\"]"), "{json}");
        let back: Placements = serde_json::from_str(&json).unwrap();
        assert_eq!(back, all);

        // Clearing back to Auto removes from both sets.
        p.set_machine_mode("WORKSTATION", MachineMode::Auto)
            .unwrap();
        assert_eq!(p.machine_mode("workstation"), MachineMode::Auto);
        assert!(p.machines_on.is_empty());
        assert_eq!(p.machines_off.len(), 1);

        // Reset clears both sets and restores is_default().
        p.reset_machines();
        assert!(p.is_default());
        assert!(!p.has_machine_overrides());

        // Setting default back on Placements prunes the table completely.
        all.set(&SkillHome::Private, &slug("apple-release"), p.clone());
        assert_eq!(all, Placements::default());
        assert_eq!(serde_json::to_string(&all).unwrap(), "{}");

        // MachineMode id round-trip.
        for mode in MachineMode::ALL {
            assert_eq!(MachineMode::from_id(mode.id()), Some(mode));
        }
        assert_eq!(MachineMode::from_id("ON"), Some(MachineMode::On));
        assert_eq!(MachineMode::from_id("invalid"), None);

        // Invalid machine names are rejected.
        for bad in [
            "",
            "   ",
            "a/b",
            "a\\b",
            "bad\nname",
            "bad\0name",
            "bad\tname",
            &"x".repeat(MAX_MACHINE_NAME_BYTES + 1),
        ] {
            assert!(
                validate_machine_name(bad).is_err(),
                "expected invalid machine name: {bad:?}"
            );
            assert!(
                p.set_machine_mode(bad, MachineMode::Off).is_err(),
                "expected set_machine_mode error for {bad:?}"
            );
        }
        assert!(validate_machine_name(&"x".repeat(MAX_MACHINE_NAME_BYTES)).is_ok());
    }
}
