//! Per-agent skill switches: an agent that reads a folder holding a skill it must not use
//! is told so in its own settings, as an entry Mixtape manages. Pure formats, like `hooks`:
//! current bytes + the skill names that must be off → new bytes.
//!
//! Decision 0027; the facts and where each comes from are in `HARNESSES.md` ("Skill
//! switches"):
//! - Claude Code: `skillOverrides: {"<name>": "off"}` in `~/.claude/settings.json`; in a
//!   repo `.claude/settings.local.json` (kept out of git). Strict JSON, so Mixtape lists the
//!   names it switched off under its own top-level key `mixtape:skillOverrides`.
//! - Codex: `[[skills.config]]` tables with `enabled = false` in `~/.codex/config.toml`,
//!   keyed by the skill's `SKILL.md` path, so the home file also switches off a project's
//!   skills without writing into the repo. Mixtape's tables end their header line with the
//!   comment `# mixtape:<name>`.
//! - `OpenCode`: `permission.skill.<name> = "deny"` in `opencode.jsonc` (else `opencode.json`)
//!   in the home config folder. Home only: a repo's `opencode.json` is usually tracked,
//!   and a switch is the owner's, not the team's. The owner's comments are kept; Mixtape's
//!   entries end with the comment `// mixtape:<name>`.
//! - Pi: `-skills/<name>/SKILL.md` in the `skills` list of `~/.pi/agent/settings.json`,
//!   home only (a repo's `.pi/settings.json` is usually committed). Strict JSON, so Mixtape
//!   lists its names under `mixtape:skills`.
//! - Gemini CLI: the name in `skills.disabled` of `~/.gemini/settings.json`; Copilot CLI:
//!   the name in `disabledSkills` of `~/.copilot/settings.json`. Both files allow
//!   comments, which Mixtape keeps; both agents rewrite the list themselves, so Mixtape lists
//!   its names under `mixtape:skills` and `mixtape:disabledSkills` (`listed`).
//!
//! Every format keeps what the owner wrote: an entry of the owner's for a skill (on or
//! off) is never changed or removed, and Mixtape adds none of its own beside it. Running a
//! format on its own output gives [`Change::Unchanged`].
//!
//! Antigravity, Amp, Muse, Grok Build, Cursor and Kiro have no such setting known to Mixtape, so their
//! switch is reported instead (`placement::Solved::stuck_on`).
//!
//! Several things share some of these files (Claude Code's `settings.json` also holds
//! Mixtape's hooks), so a caller renders every Mixtape part onto the same bytes in turn and
//! writes once. Codex's home and project switches share one file: render it once with
//! every skill that must be off there, as a second call would drop the first one's
//! entries. A skill is a [`SwitchOff`]: its name, and for Codex the `SKILL.md` it is
//! loaded from, so two skills of one name (two projects', or a global one and a
//! project's) are told apart.

mod claude;
mod codex;
mod listed;
mod opencode;
mod pi;

pub(crate) use opencode::SKELETON as OPENCODE_SKELETON;

use std::collections::BTreeSet;
use std::path::PathBuf;

use mixtape_core::kernel::{HarnessKind, Slug};
use serde_json::{Map, Value};

use crate::json::{recorded_names, set_recorded_names};
use crate::placement::Reach;
use crate::{Change, FormatError};

/// What a switch file's paths are relative to.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Base {
    /// The login's home folder.
    Home,
    /// The repo's top folder.
    Repo,
}

/// Where an agent's skill switches for one reach live.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct SwitchFile {
    pub base: Base,
    /// Candidate files in the agent's precedence order: the first that exists is the one
    /// Mixtape edits.
    pub candidates: &'static [&'static str],
    /// The file Mixtape creates when none of `candidates` exists; one of them.
    pub create: &'static str,
}

/// Where `kind` keeps skill switches for skills it loads at `reach`, if anywhere.
#[must_use]
pub const fn switch_file(kind: HarnessKind, reach: Reach) -> Option<SwitchFile> {
    const fn one(base: Base, file: &'static [&'static str; 1]) -> SwitchFile {
        SwitchFile {
            base,
            candidates: file,
            create: file[0],
        }
    }
    if matches!(reach, Reach::Commands | Reach::Agents) {
        // No agent switches a single command or subagent off.
        return None;
    }
    let file = match (kind, reach) {
        (HarnessKind::ClaudeCode, Reach::Home) => one(Base::Home, &[".claude/settings.json"]),
        (HarnessKind::ClaudeCode, Reach::Project) => {
            one(Base::Repo, &[".claude/settings.local.json"])
        }
        (HarnessKind::Codex, _) => one(Base::Home, &[".codex/config.toml"]),
        // OpenCode merges `opencode.json` then `opencode.jsonc`, so a `.jsonc` has the last
        // word when both exist. With neither, `.jsonc` is created too: OpenCode rewrites a
        // `.json` with JSON.stringify when it saves settings, which would drop Mixtape's
        // comment marks and leave its entries looking like the owner's.
        (HarnessKind::OpenCode, Reach::Home) => SwitchFile {
            base: Base::Home,
            candidates: &[
                ".config/opencode/opencode.jsonc",
                ".config/opencode/opencode.json",
            ],
            create: ".config/opencode/opencode.jsonc",
        },
        (HarnessKind::Pi, Reach::Home) => one(Base::Home, &[".pi/agent/settings.json"]),
        // Home only for both: a repo's `.gemini/settings.json` and
        // `.github/copilot/settings.json` are usually committed, and a name entry in the
        // home file would also switch off a global skill of that name.
        (HarnessKind::Gemini, Reach::Home) => one(Base::Home, &[".gemini/settings.json"]),
        (HarnessKind::Copilot, Reach::Home) => one(Base::Home, &[".copilot/settings.json"]),
        _ => return None,
    };
    Some(file)
}

/// Whether Mixtape can switch a skill off for `kind` at this reach.
#[must_use]
pub const fn can_switch_off(kind: HarnessKind, reach: Reach) -> bool {
    switch_file(kind, reach).is_some()
}

/// A skill Mixtape wants switched off in one switch file.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct SwitchOff {
    /// The skill's name: its folder name, which Mixtape's skills keep equal to the `name`
    /// in their header. The formats keyed by name (Claude Code, `OpenCode`, Pi) go by it
    /// alone.
    pub name: String,
    /// The `SKILL.md` the agent loads, for formats keyed by path (Codex); a path through
    /// a link into the skill's folder is fine. `None` names the skill by name, which for
    /// Codex switches off every skill of that name: at `Reach::Project` such a skill is
    /// skipped, and a project's skill should always carry its path.
    pub path: Option<PathBuf>,
}

impl SwitchOff {
    /// A skill named by name only.
    #[must_use]
    pub fn named(name: impl Into<String>) -> Self {
        Self {
            name: name.into(),
            path: None,
        }
    }

    /// A skill loaded from `path` (its `SKILL.md`).
    #[must_use]
    pub fn at(name: impl Into<String>, path: impl Into<PathBuf>) -> Self {
        Self {
            name: name.into(),
            path: Some(path.into()),
        }
    }
}

/// Rewrites one switch file so exactly `off` are switched off by Mixtape.
///
/// - Entries the owner wrote are kept, including the owner's own "off" for a skill.
///   Every format marks Mixtape's entries in the file itself (a comment, or for strict JSON
///   a list under Mixtape's own key): the file is the record, and an entry the owner had
///   before Mixtape wanted the same skill off is never taken for Mixtape's.
/// - Formats keyed by name write one entry per name, whatever the paths. Codex writes one
///   per [`SwitchOff`], by path when it has one, and an owner's entry covers a skill only
///   when it names that skill's exact path, or its name.
/// - Only names that are slugs (Mixtape's skill names) are written: Mixtape's marks hold the
///   name, and a slug can't make a wildcard (`OpenCode`) or end a comment early.
/// - `Change::Remove` only when nothing is left but what Mixtape made: an empty object or
///   table, or the file Mixtape created with no entries in it.
///
/// # Errors
/// The current file can't be parsed, or holds the setting in a shape Mixtape doesn't edit;
/// Mixtape then leaves it alone and reports it.
pub fn render_switches(
    kind: HarnessKind,
    reach: Reach,
    current: Option<&[u8]>,
    off: &BTreeSet<SwitchOff>,
) -> Result<Change, FormatError> {
    if !can_switch_off(kind, reach) {
        return Ok(Change::Unchanged);
    }
    let off: BTreeSet<&SwitchOff> = off
        .iter()
        .filter(|s| Slug::new(s.name.as_str()).is_ok())
        .collect();
    let names: BTreeSet<String> = off.iter().map(|s| s.name.clone()).collect();
    match kind {
        HarnessKind::ClaudeCode => claude::render(current, &names),
        HarnessKind::Codex => codex::render(current, &off, reach),
        HarnessKind::OpenCode => opencode::render(current, &names),
        HarnessKind::Pi => pi::render(current, &names),
        HarnessKind::Gemini => listed::render(&listed::GEMINI, current, &names),
        HarnessKind::Copilot => listed::render(&listed::COPILOT, current, &names),
        _ => Ok(Change::Unchanged),
    }
}

/// The names Mixtape recorded under `key` (its own top-level list in a JSON file).
fn recorded(doc: &Map<String, Value>, key: &str) -> Result<BTreeSet<String>, FormatError> {
    recorded_names(doc, key, "a list of skill names")
}

/// Stores Mixtape's list under `key`, or drops the key when the list is empty.
fn record(doc: &mut Map<String, Value>, key: &str, names: &BTreeSet<String>) {
    set_recorded_names(doc, key, names);
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn every_switch_path_stays_inside_and_project_files_are_untracked_by_design() {
        for kind in HarnessKind::ALL {
            for reach in [Reach::Home, Reach::Project] {
                let Some(f) = switch_file(kind, reach) else {
                    continue;
                };
                assert!(f.candidates.contains(&f.create), "{kind}");
                for p in f.candidates {
                    assert!(!p.starts_with('/') && !p.split('/').any(|s| s == ".."));
                    if f.base == Base::Repo {
                        assert!(p.contains(".local."), "{p} must be a local-only file");
                    }
                }
            }
        }
        assert!(can_switch_off(HarnessKind::Codex, Reach::Project));
        assert!(!can_switch_off(HarnessKind::OpenCode, Reach::Project));
    }

    #[test]
    fn opencode_edits_the_file_it_reads_last() {
        // OpenCode merges `opencode.json` then `opencode.jsonc`, so with both present the
        // `.jsonc` wins, and it rewrites a `.json` without comments: Mixtape edits and
        // creates the `.jsonc`.
        let f = switch_file(HarnessKind::OpenCode, Reach::Home).unwrap();
        assert_eq!(
            f.candidates,
            [
                ".config/opencode/opencode.jsonc",
                ".config/opencode/opencode.json"
            ]
        );
        assert_eq!(f.create, ".config/opencode/opencode.jsonc");
    }

    #[test]
    fn harness_facts_table_covers_every_switch_file() {
        let doc = include_str!("../HARNESSES.md");
        for kind in HarnessKind::ALL {
            for reach in [Reach::Home, Reach::Project] {
                for p in switch_file(kind, reach).map_or(&[][..], |f| f.candidates) {
                    assert!(doc.contains(&format!("`{p}`")), "HARNESSES.md lacks {p}");
                }
            }
        }
    }

    #[test]
    fn agents_without_a_setting_are_left_alone() {
        let off = BTreeSet::from([SwitchOff::named("pdf")]);
        for (kind, reach) in [
            (HarnessKind::Grok, Reach::Home),
            (HarnessKind::Antigravity, Reach::Home),
            (HarnessKind::OpenCode, Reach::Project),
            (HarnessKind::Pi, Reach::Project),
        ] {
            assert!(!can_switch_off(kind, reach));
            assert_eq!(
                render_switches(kind, reach, Some(b"{}"), &off).unwrap(),
                Change::Unchanged
            );
        }
    }
}
