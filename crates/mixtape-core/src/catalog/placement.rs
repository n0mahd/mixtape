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
}

impl Placement {
    #[must_use]
    pub fn is_default(&self) -> bool {
        self.off.is_empty() && self.only_projects.is_none() && self.auto_update.is_none()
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

/// How agents read instruction files, where the owner chose.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case", deny_unknown_fields)]
pub struct InstructionSettings {
    /// `None`: Mixtape leaves Claude Code's setting as each machine has it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub claude_reads_agents_md: Option<ClaudeAgentsMd>,
}

impl InstructionSettings {
    #[must_use]
    pub const fn is_default(&self) -> bool {
        self.claude_reads_agents_md.is_none()
    }
}

static DEFAULT: Placement = Placement {
    off: BTreeSet::new(),
    only_projects: None,
    auto_update: None,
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
}
