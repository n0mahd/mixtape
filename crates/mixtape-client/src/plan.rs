//! The plan for one login: which links and files each present harness needs, in the
//! home and in the owner's project checkouts. Reading the current state happens here;
//! deciding is `mixtape-harness`'s pure functions.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io;
use std::path::{Component, Path, PathBuf};

use mixtape_core::catalog::ClaudeAgentsMd;
use mixtape_core::catalog::placement::InstructionBridgeKind;
use mixtape_core::kernel::HarnessKind;
use mixtape_harness::hooks::{
    ManagedHook, antigravity_hooks, claude_settings, codex_hooks, copilot_hooks, gemini_settings,
    replaced_antigravity_handlers, replaced_gemini_handlers, replaced_handlers,
};
use mixtape_harness::instructions::{
    InstructionAction, InstructionConflict, InstructionFile, claude_agents_md_setting, contained,
    is_mixtape_import, plan_claude_md, plan_instruction_link,
};
use mixtape_harness::placement::Reach;
use mixtape_harness::skills::{
    Entry, SkillConflict, SkillOp, SkillPlan, plan_skill_links, plan_skill_links_adopting,
};
use mixtape_harness::switches::{Base, SwitchOff, render_switches, switch_file};
use mixtape_harness::{Change, FormatError, Layout, in_mixtape_layout, layouts};

use crate::checkout::Checkout;
use crate::desired::Desired;
use crate::place::{Placed, Placer};
use crate::{display, project, tree};

mod mcp;
mod t3;

pub use mcp::{CODEX_RECORD, T3_RECORD, record_path as mcp_record_path};
pub use t3::{T3_THEMES_RECORD, read_themes_record, sha256_hex, write_themes_record};

const MAX_FILE: u64 = 1024 * 1024;

/// One change on disk.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Action {
    CreateDir(PathBuf),
    CreateLink {
        path: PathBuf,
        target: PathBuf,
    },
    ReplaceLink {
        path: PathBuf,
        from: PathBuf,
        to: PathBuf,
    },
    RemoveLink {
        path: PathBuf,
        target: PathBuf,
    },
    /// A config file planned from `was` (`None`: there was none) gets `bytes`; applying
    /// refuses if it no longer holds `was`. `keep`: the current file is copied first
    /// ([`crate::keep`]), because the new bytes don't hold all of its own, or the format
    /// edits it in place.
    WriteFile {
        path: PathBuf,
        was: Option<Vec<u8>>,
        bytes: Vec<u8>,
        why: &'static str,
        keep: bool,
        /// The whole file is rendered again in Mixtape's layout, so its own goes.
        reformats: bool,
        /// Mixtape hooks whose hand-made original this write removes (`replaces`).
        replaces: Vec<String>,
        /// What the write does to Mixtape's MCP entries, named for a dry run ("adds notes;
        /// removes cua"). Empty when there is nothing to name.
        detail: String,
        /// Explicit file permissions when set (e.g. `Some(0o600)` for newly created private
        /// T3 Antigravity profile hook configs); `None` preserves existing mode or umask default.
        mode: Option<u32>,
    },
    /// Removes an empty folder Mixtape made (its MCP plugin for Claude Code).
    RemoveDir {
        path: PathBuf,
        why: &'static str,
    },
    /// A config file whose only content was Mixtape's, planned from `was`, goes.
    RemoveFile {
        path: PathBuf,
        was: Vec<u8>,
        keep: bool,
    },
    /// Replace a real folder whose every file is in what Mixtape holds with a link to it.
    /// `digest` is what the folder held when planned; it is checked again before anything
    /// is removed. `keep`: the folder is copied first, because the link wouldn't show it
    /// byte for byte (an execute bit differs); applying copies it too if that turns out
    /// so then.
    AdoptDir {
        path: PathBuf,
        target: PathBuf,
        digest: String,
        keep: bool,
    },
    /// An instruction file planned from `was` (`None`: there was none) gets `bytes`. When
    /// the new text drops some of `was` (Claude's `CLAUDE.md` becoming just the import),
    /// `kept_in` names the store file that must still hold every dropped line when this
    /// is applied.
    WriteInstruction {
        path: PathBuf,
        was: Option<Vec<u8>>,
        bytes: Vec<u8>,
        kept_in: Option<PathBuf>,
        /// Lines of `was` that are Mixtape's own import of the global instructions (perhaps
        /// at an older path): they are replaced, so they needn't be in `kept_in`.
        imports: Vec<String>,
        why: &'static str,
        /// `was` is copied first, because the new text doesn't hold all of it as written
        /// (a line goes, or its order or line endings change).
        keep: bool,
        /// The lines of `was` the new text no longer has, as they were.
        dropped: Vec<String>,
    },
    /// A file mxtp renders in its own folder for an agent that doesn't read the store's
    /// format (`OpenCode`'s and Codex's subagents, `OpenCode`'s commands), planned from `was`;
    /// it is written read-only and linked from the agent's folder. `keep`: `was` is
    /// copied first, because it was made writable, so someone may have edited it.
    Render {
        path: PathBuf,
        was: Option<Vec<u8>>,
        bytes: Vec<u8>,
        /// Whose copy of what, in words.
        what: String,
        keep: bool,
    },
    /// A rendered file nothing links to any more goes, if it still holds `was`. `keep` as
    /// for [`Action::Render`].
    RemoveRendered {
        path: PathBuf,
        was: Vec<u8>,
        keep: bool,
    },
    /// An agent's own instruction file whose every line is in `target` becomes a link to
    /// it, if it still holds `was` and `target` still holds every line of it. `keep`:
    /// `was` is copied first, because `target` doesn't hold the same bytes.
    FileToLink {
        path: PathBuf,
        was: Vec<u8>,
        target: PathBuf,
        keep: bool,
    },
    /// A legacy Mixtape symlink (such as a T3 Code theme link rejected by `O_NOFOLLOW`)
    /// is atomically replaced with a regular file holding `bytes`.
    LinkToFile {
        path: PathBuf,
        target: PathBuf,
        bytes: Vec<u8>,
    },
    /// Synchronizes local git-excluded instruction bridges (`AGENTS.md -> CLAUDE.md`,
    /// `CLAUDE.md` `@AGENTS.md`, etc.) inside a project checkout via
    /// `mixtape_fs::instruction_links::sync_project_instruction_bridges`.
    SyncInstructionBridges {
        project_root: PathBuf,
        desired: Vec<InstructionBridgeKind>,
        detail: String,
    },
}

impl Action {
    /// The change in plain words. `kept_in` is where copies of what it replaces go
    /// (`Paths::replaced`).
    #[must_use]
    pub fn describe(&self, home: &Path, kept_in: &Path) -> String {
        let change = self.change(home);
        if self.keeps() {
            format!("keep a copy in {} and {change}", display(home, kept_in))
        } else {
            change
        }
    }

    /// Whether a copy of what this replaces is kept first.
    #[must_use]
    pub fn keeps(&self) -> bool {
        match self {
            Self::WriteFile { keep, .. }
            | Self::RemoveFile { keep, .. }
            | Self::AdoptDir { keep, .. }
            | Self::WriteInstruction { keep, .. }
            | Self::FileToLink { keep, .. }
            | Self::Render { keep, .. }
            | Self::RemoveRendered { keep, .. } => *keep,
            Self::CreateDir(_)
            | Self::CreateLink { .. }
            | Self::ReplaceLink { .. }
            | Self::RemoveLink { .. }
            | Self::RemoveDir { .. }
            | Self::LinkToFile { .. }
            | Self::SyncInstructionBridges { .. } => false,
        }
    }

    fn change(&self, home: &Path) -> String {
        let d = |p: &Path| display(home, p);
        match self {
            Self::CreateDir(p) => format!("create folder {}", d(p)),
            Self::CreateLink { path, target } => format!("link {} → {}", d(path), d(target)),
            Self::ReplaceLink { path, from, to } => {
                format!("repoint {} from {} to {}", d(path), d(from), d(to))
            }
            Self::RemoveLink { path, target } => {
                format!("remove link {} (it pointed at {})", d(path), d(target))
            }
            Self::WriteFile {
                path,
                why,
                reformats,
                replaces,
                detail,
                ..
            } => {
                let mut also = Vec::new();
                if *reformats {
                    also.push("re-formatting the whole file in Mixtape's layout".to_owned());
                }
                if !replaces.is_empty() {
                    also.push(format!(
                        "removing your own copy of {} {}, which Mixtape runs now",
                        if replaces.len() == 1 { "hook" } else { "hooks" },
                        replaces.join(", ")
                    ));
                }
                let also = if also.is_empty() {
                    String::new()
                } else {
                    format!(", {}", also.join(" and "))
                };
                let detail = if detail.is_empty() {
                    String::new()
                } else {
                    format!(": {detail}")
                };
                format!("write {} ({why}{detail}){also}", d(path))
            }
            Self::RemoveDir { path, why } => format!("remove folder {} ({why})", d(path)),
            Self::WriteInstruction {
                path, why, dropped, ..
            } => format!("write {} ({why}){}", d(path), dropped_words(dropped)),
            Self::RemoveFile { path, .. } => {
                format!("remove {} (Mixtape's entries were all it held)", d(path))
            }
            Self::AdoptDir { path, target, .. } => format!(
                "replace folder {} with a link to {} (Mixtape has all its files)",
                d(path),
                d(target)
            ),
            Self::FileToLink { path, target, .. } => format!(
                "replace {} with a link to {} (all its text is there)",
                d(path),
                d(target)
            ),
            Self::LinkToFile { path, target, .. } => format!(
                "replace link {} (was {}) with a regular file",
                d(path),
                d(target)
            ),
            Self::SyncInstructionBridges {
                project_root,
                detail,
                ..
            } => format!("sync instruction bridges in {} ({detail})", d(project_root)),
            Self::Render { path, what, .. } => format!("write {} ({what})", d(path)),
            Self::RemoveRendered { path, .. } => {
                format!("remove {} (nothing uses Mixtape's copy now)", d(path))
            }
        }
    }
}

/// ", removing N lines: `a`, `b` and `c`" for the lines an instruction write drops.
fn dropped_words(dropped: &[String]) -> String {
    let shown: Vec<String> = dropped
        .iter()
        .take(3)
        .map(|l| format!("`{}`", l.trim_end()))
        .collect();
    let more = dropped.len().saturating_sub(3);
    match dropped.len() {
        0 => String::new(),
        1 => format!(", removing 1 line: {}", shown[0]),
        n if more > 0 => format!(", removing {n} lines: {} and {more} more", shown.join(", ")),
        n => format!(", removing {n} lines: {}", and_join(&shown)),
    }
}

fn and_join(items: &[String]) -> String {
    match items {
        [] => String::new(),
        [one] => one.clone(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
    }
}

#[derive(Clone, Debug, Default)]
pub struct Plan {
    pub actions: Vec<Action>,
    /// Things Mixtape wanted to change but won't, because they aren't its own.
    pub conflicts: Vec<String>,
    /// The kinds of those of `conflicts` whose kind is known (notes to bring in); the
    /// rest are faults.
    pub typed: Vec<mixtape_core::distribution::ReportedProblem>,
    /// The skills each agent is told to switch off, and where, whether or not its file
    /// changes this time.
    pub switches: Vec<SwitchIntent>,
    /// Worth saying, but not a problem.
    pub notes: Vec<String>,
    /// Standing non-fault notices (such as skipped local instruction bridges) that repeat
    /// on every pass while unchanged: shown in `--dry-run` and once on real passes, never
    /// triggering idle-pass output or `/machines` faults.
    pub standing_notes: Vec<String>,
    /// What runs that stopped part-way left in the folders this plan looked in: temp files
    /// and folders moved aside before their swap ([`crate::fsx::temp_of`]).
    pub leftovers: BTreeSet<PathBuf>,
    /// What the MCP part found, for the report.
    pub mcp: McpNotes,
    /// The folders already looked in for leftovers.
    looked: BTreeSet<PathBuf>,
}

/// MCP servers skipped on this machine and set up by hand, by name, for the report.
#[derive(Clone, Debug, Default)]
pub struct McpNotes {
    pub skipped: BTreeSet<String>,
    pub by_hand: BTreeMap<HarnessKind, BTreeSet<String>>,
}

/// What a pass plans from besides the desired state.
#[derive(Clone, Debug, Default)]
pub struct Machine {
    /// The owner's checkouts of registered projects on this machine.
    pub checkouts: Vec<Checkout>,
    /// Where Claude Code's per-repo memory folders link to.
    pub memory: MemoryStore,
    /// The knowledge and public skills repos' remotes, from the update: an MCP server may
    /// not run files from any checkout of them.
    pub store_remotes: Vec<String>,
}

/// The folder Claude Code's per-repo memory folders become links into.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub enum MemoryStore {
    /// Nothing to link.
    #[default]
    None,
    /// The owner's own checkout of the knowledge repo, which their sync commits from.
    At(PathBuf),
    /// Why no memory folder is linked.
    Unusable(String),
}

/// Skills an agent must not use although it reads a folder that holds them.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SwitchIntent {
    pub kind: HarnessKind,
    /// The agent's own settings file.
    pub file: PathBuf,
    /// The skills switched off there, each with the `SKILL.md` the agent loads.
    pub off: BTreeSet<SwitchOff>,
}

impl Plan {
    /// Notes what a run that stopped part-way left in `dir` (once per folder).
    pub(crate) fn look_for_leftovers(&mut self, dir: &Path) {
        if !self.looked.insert(dir.to_path_buf()) {
            return;
        }
        let Ok(entries) = fs::read_dir(dir) else {
            return;
        };
        for entry in entries.flatten().take(MAX_ENTRIES) {
            if entry
                .file_name()
                .to_str()
                .is_some_and(|n| crate::fsx::temp_of(n).is_some())
            {
                self.leftovers.insert(entry.path());
            }
        }
    }

    /// Each leftover as a problem, for the owner to look at.
    fn report_leftovers(&mut self, home: &Path) {
        for path in &self.leftovers {
            let name = path
                .file_name()
                .and_then(|n| n.to_str())
                .unwrap_or_default();
            let of = crate::fsx::temp_of(name).map_or_else(String::new, |base| {
                display(home, &path.with_file_name(base))
            });
            self.conflicts.push(format!(
                "{} was left by an mxtp run that stopped part-way; it may hold the original of \
                 {of}, so look inside before deleting it",
                display(home, path)
            ));
        }
    }

    pub(crate) fn ensure_dir(&mut self, dir: &Path) {
        let planned = self
            .actions
            .iter()
            .any(|a| matches!(a, Action::CreateDir(d) if d == dir));
        if !planned && fs::symlink_metadata(dir).is_err() {
            self.actions.push(Action::CreateDir(dir.to_path_buf()));
        }
    }
}

/// The file Mixtape writes a harness's hooks to. Grok Build and Copilot CLI read a folder of
/// hook files, so Mixtape keeps its own, `mixtape.json`, beside the owner's.
#[must_use]
pub fn hook_file(kind: HarnessKind, config: &Path) -> PathBuf {
    if matches!(kind, HarnessKind::Grok | HarnessKind::Copilot) {
        config.join("mixtape.json")
    } else {
        config.to_path_buf()
    }
}

/// The agents set up for this login. Hosts (T3 Code, Herdr) run the others and read
/// their files.
#[must_use]
pub fn present(home: &Path) -> Vec<&'static Layout> {
    layouts()
        .iter()
        .filter(|l| !l.kind.is_host() && mixtape_fs::is_present(home, l))
        .collect()
}

/// Present harnesses that have an MCP config Mixtape manages (including hosts such as T3
/// Code that maintain their own `mcpServers` config).
fn present_mcp(home: &Path) -> Vec<&'static Layout> {
    layouts()
        .iter()
        .filter(|l| {
            mixtape_harness::mcp::mcp_config(l.kind).is_some() && mixtape_fs::is_present(home, l)
        })
        .collect()
}

/// Plans every present harness: skill, command and subagent links, skill switches,
/// instruction files and hook configs. Links into `managed_roots` are Mixtape's; the first
/// is its own local copies, which only mxtp links into.
#[must_use]
pub fn plan(home: &Path, desired: &Desired, managed_roots: &[PathBuf]) -> Plan {
    plan_machine(home, desired, managed_roots, &Machine::default())
}

/// [`plan`], plus each project checkout on this machine: its links, its exclude block,
/// its switches and Claude Code's memory folder for it.
#[must_use]
pub fn plan_machine(
    home: &Path,
    desired: &Desired,
    managed_roots: &[PathBuf],
    machine: &Machine,
) -> Plan {
    let mut plan = Plan::default();
    let harnesses = present(home);
    let managed = managed_roots;
    let skills_on = !desired.placements_invalid;
    // Where every skill goes, home and projects, before anything is planned: Codex keeps
    // the switches of both in one file, which is rendered once.
    let home_placed = skills_on.then(|| home_skills(&harnesses, desired, home));
    let projects: Vec<Option<project::Placed>> = machine
        .checkouts
        .iter()
        .map(|co| skills_on.then(|| project::place(&harnesses, desired, co)))
        .collect();
    let mut slots = Slots::default();
    if let Some(placed) = &home_placed {
        slots.add(&mut plan, home, &harnesses, Reach::Home, None, &placed.off);
    }
    for (co, placed) in machine.checkouts.iter().zip(&projects) {
        if let Some(p) = placed {
            slots.add(
                &mut plan,
                home,
                &harnesses,
                Reach::Project,
                Some(co),
                &p.placed.off,
            );
        }
    }

    let mut digests = Digests::default();
    if let Some(placed) = home_placed {
        home_links(
            &mut plan,
            home,
            &harnesses,
            placed,
            desired,
            managed,
            &mut digests,
        );
    }
    if skills_on {
        crate::defs::plan_defs(&mut plan, home, &harnesses, desired, managed, &mut digests);
    }
    harness_files(&mut plan, home, &harnesses, desired, managed, &mut slots);
    let claude = harnesses.iter().any(|l| l.kind == HarnessKind::ClaudeCode);
    for ((co, placed), slot_files) in machine
        .checkouts
        .iter()
        .zip(&projects)
        .zip(machine.checkouts.iter().map(|co| slots.in_repo(co)))
    {
        if claude {
            project::memory(&mut plan, home, managed, co, &machine.memory);
        }
        if let Some(placed) = placed {
            project::links(
                &mut plan,
                home,
                managed,
                co,
                placed,
                &slot_files,
                &mut digests,
            );
        }
        if skills_on {
            project::instruction_bridges(&mut plan, home, desired, co);
        }
    }
    // T3 Code themes and optional keybindings (only when ~/.t3 exists).
    t3::plan_t3(&mut plan, home, desired, managed);
    plan_mcp_and_slots(&mut plan, home, desired, managed, machine, slots);
    plan.report_leftovers(home);
    plan
}

fn plan_mcp_and_slots(
    plan: &mut Plan,
    home: &Path,
    desired: &Desired,
    managed: &[PathBuf],
    machine: &Machine,
    mut slots: Slots,
) {
    // MCP servers: Claude Code's plugin now; a step for each other agent's file, which
    // joins the skill switches when they share it (Codex's config.toml, OpenCode's .jsonc).
    let mcp_harnesses = present_mcp(home);
    let (mut mcp_steps, pending) = match &desired.mcp {
        Some(servers) => {
            // The knowledge folder by its usual name too, wherever mxtp was told it is.
            let mut repos = managed.to_vec();
            repos.push(home.join("Knowledge"));
            if let MemoryStore::At(knowledge) = &machine.memory {
                repos.push(knowledge.clone());
            }
            let unpinned = mixtape_fs::mcp::Unpinned::new(repos, machine.store_remotes.clone());
            mcp::plan(plan, home, &mcp_harnesses, servers, &unpinned)
        }
        None => Default::default(),
    };
    for (file, slot) in std::mem::take(&mut slots.0) {
        if let Some(repo) = &slot.repo
            && repo.tracked
        {
            if !slot.off.is_empty() {
                plan.conflicts.push(format!(
                    "{} is tracked by git, so Mixtape didn't switch skills off there",
                    display(home, &file)
                ));
            }
            continue;
        }
        let mut steps = vec![slot.step(plan, &file)];
        steps.extend(mcp_steps.remove(&file));
        edit_config(plan, home, &file, &steps);
    }
    for (file, step) in mcp_steps {
        edit_config(plan, home, &file, &[step]);
    }
    mcp::finish(plan, home, pending);
}

/// Resolves `.` and `..` without touching the filesystem.
pub(crate) fn normalize(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for c in path.components() {
        match c {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other),
        }
    }
    out
}

/// The home's skill links, and the removal of Mixtape's links from folders no skill goes
/// in any more.
fn home_links(
    plan: &mut Plan,
    home: &Path,
    harnesses: &[&'static Layout],
    placed: Placed,
    desired: &Desired,
    managed: &[PathBuf],
    digests: &mut Digests,
) {
    for (dir, skills) in &placed.folders {
        link_dir(
            plan,
            home,
            &home.join(dir),
            skills,
            managed,
            digests,
            "skill",
        );
    }
    let mut seen: BTreeSet<&str> = placed.folders.iter().map(|(f, _)| *f).collect();
    let managed_names: BTreeSet<&str> = placed
        .folders
        .iter()
        .flat_map(|(_, skills)| skills.keys().map(String::as_str))
        .chain(desired.skills.keys().map(String::as_str))
        .chain(desired.excluded_skills.iter().map(String::as_str))
        .collect();
    for dir in harnesses.iter().flat_map(|l| l.skill_dirs) {
        if seen.insert(dir)
            && let Some(own) = managed.first()
        {
            unlink_unused_skill_dir(plan, &home.join(dir), own, &managed[1..], &managed_names);
        }
    }
    plan.conflicts.extend(placed.stuck);
}

/// Each present harness's instruction files and hook file (with Claude Code's switches,
/// which share it).
fn harness_files(
    plan: &mut Plan,
    home: &Path,
    harnesses: &[&'static Layout],
    desired: &Desired,
    managed: &[PathBuf],
    slots: &mut Slots,
) {
    let claude = harnesses.iter().any(|l| l.kind == HarnessKind::ClaudeCode);
    let store_text = desired
        .instructions
        .as_deref()
        .map(|s| read_store_text(plan, home, s));
    for layout in harnesses {
        if let (Some(store), Some(text)) = (&desired.instructions, &store_text) {
            let opted_out = !desired.placements_invalid
                && desired.placements.instruction_global_off(layout.kind);
            for file in layout.instruction_files {
                if opted_out {
                    remove_instruction(plan, home, layout.kind, &home.join(file), store, managed);
                } else {
                    instruction(
                        plan,
                        home,
                        layout.kind,
                        &home.join(file),
                        (store, text),
                        managed,
                    );
                }
            }
        }
        if let Some(config) = layout.hook_config {
            let mut wanted = desired.hooks_for(layout.kind);
            if layout.kind == HarnessKind::Grok && claude {
                // Grok Build also runs ~/.claude/settings.json's hooks, so only hooks Claude's
                // copy doesn't carry go in its own file; the rest would run twice.
                let via_claude = desired.hooks_for(HarnessKind::ClaudeCode);
                wanted.retain(|h| !via_claude.iter().any(|c| c.name == h.name));
            }
            let file = hook_file(layout.kind, &home.join(config));
            let mut steps: Vec<Step> = hook_step(layout.kind, wanted).into_iter().collect();
            // Claude Code keeps its switches and its AGENTS.md option beside its hooks:
            // all three edit the same bytes, in this order, for one write.
            if let Some(slot) = slots.0.remove(&file) {
                steps.push(slot.step(plan, &file));
            }
            if layout.kind == HarnessKind::ClaudeCode
                && let Some(choice) = desired.claude_agents_md
            {
                steps.push(agents_md_step(choice));
            }
            edit_config(plan, home, &file, &steps);
        }
        if layout.kind == HarnessKind::Antigravity {
            plan_t3_antigravity_profiles(plan, home, desired, store_text.as_deref(), managed);
        }
    }
}

/// Reconciles `<hash>/config/AGENTS.md` and `<hash>/config/hooks.json` for every T3 Code
/// isolated Antigravity profile under `~/.t3/userdata/providers/antigravity/<64-hex>/config/`.
///
/// Strictly refuses symlinked ancestor directories and never touches root `<hash>/AGENTS.md`
/// (which T3 deletes if `~/.gemini/AGENTS.md` is missing) or any private profile state
/// (`antigravity-acp/`, `usage-home/`, `t3-runtime-modes.json`, `config.json`, `projects/`).
fn plan_t3_antigravity_profiles(
    plan: &mut Plan,
    home: &Path,
    desired: &Desired,
    store_text: Option<&str>,
    managed: &[PathBuf],
) {
    let opted_out = !desired.placements_invalid
        && desired
            .placements
            .instruction_global_off(HarnessKind::Antigravity);
    for config_dir in mixtape_fs::t3_antigravity_config_dirs(home) {
        if !mixtape_fs::verify_t3_antigravity_config_dir(home, &config_dir) {
            continue;
        }
        // `<hash>/config/AGENTS.md` (never `<hash>/AGENTS.md`).
        if let (Some(store), Some(text)) = (&desired.instructions, store_text) {
            let profile_agents = config_dir.join("AGENTS.md");
            if opted_out {
                remove_instruction(
                    plan,
                    home,
                    HarnessKind::Antigravity,
                    &profile_agents,
                    store,
                    managed,
                );
            } else {
                let linked_to_global_store = mixtape_fs::symlink_points_to_global(
                    home,
                    &profile_agents,
                    ".gemini/config/AGENTS.md",
                ) && fs::canonicalize(&profile_agents)
                    .is_ok_and(|c| fs::canonicalize(store).is_ok_and(|s| c == s));
                if !linked_to_global_store {
                    instruction(
                        plan,
                        home,
                        HarnessKind::Antigravity,
                        &profile_agents,
                        (store, text),
                        managed,
                    );
                }
            }
        }
        // `<hash>/config/hooks.json` (0600 on creation to match Antigravity's private config files).
        let profile_hooks = config_dir.join("hooks.json");
        if !mixtape_fs::symlink_points_to_global(home, &profile_hooks, ".gemini/config/hooks.json")
        {
            let wanted = desired.hooks_for(HarnessKind::Antigravity);
            let steps: Vec<Step> = hook_step(HarnessKind::Antigravity, wanted)
                .into_iter()
                .collect();
            edit_config_with_mode(plan, home, &profile_hooks, &steps, Some(0o600));
        }
    }
}

/// The switch files of this pass, by path, and what each must switch off.
#[derive(Default)]
struct Slots(BTreeMap<PathBuf, Slot>);

struct Slot {
    kind: HarnessKind,
    reach: Reach,
    /// The skills to switch off, each with the `SKILL.md` the agent loads.
    off: BTreeSet<SwitchOff>,
    /// For a file inside a checkout: where, and whether git tracks it.
    repo: Option<InRepo>,
}

struct InRepo {
    root: PathBuf,
    rel: String,
    tracked: bool,
}

/// The first candidate that exists (they are in the agent's precedence order), else the
/// file to create.
fn resolve(base: &Path, sf: &mixtape_harness::switches::SwitchFile) -> (PathBuf, String) {
    let found = sf
        .candidates
        .iter()
        .find(|c| fs::symlink_metadata(base.join(c)).is_ok())
        .copied()
        .unwrap_or(sf.create);
    (base.join(found), found.to_owned())
}

impl Slots {
    /// A slot for every present agent's switch file at `reach`, so Mixtape's entries leave
    /// a file once nothing there is off, and `off`'s skills in each.
    fn add(
        &mut self,
        plan: &mut Plan,
        home: &Path,
        harnesses: &[&'static Layout],
        reach: Reach,
        checkout: Option<&Checkout>,
        off: &BTreeMap<HarnessKind, BTreeMap<String, PathBuf>>,
    ) {
        for layout in harnesses {
            let Some(sf) = switch_file(layout.kind, reach) else {
                continue;
            };
            let (base, render_reach) = match (sf.base, checkout) {
                (Base::Home, _) => (home, Reach::Home),
                (Base::Repo, Some(co)) => (co.root.as_path(), Reach::Project),
                (Base::Repo, None) => continue,
            };
            let (file, rel) = resolve(base, &sf);
            let slot = self.0.entry(file.clone()).or_insert_with(|| Slot {
                kind: layout.kind,
                reach: render_reach,
                off: BTreeSet::new(),
                repo: checkout.filter(|_| sf.base == Base::Repo).map(|co| InRepo {
                    root: co.root.clone(),
                    tracked: co.tracked.as_ref().is_ok_and(|t| t.covers(&rel)),
                    rel,
                }),
            });
            // Codex keys its switches by the skill's path, so same-named skills in
            // different places are told apart; the other formats go by name alone.
            let by_path = layout.kind == HarnessKind::Codex;
            for (name, dir) in off.get(&layout.kind).into_iter().flatten() {
                let target = SwitchOff::at(name.clone(), dir.join("SKILL.md"));
                let same_name = slot
                    .off
                    .iter()
                    .find(|t| t.name == *name && t.path != target.path);
                match same_name {
                    Some(first) if !by_path => plan.conflicts.push(format!(
                        "skill {name} is off for {} at both {} and {}, but {} can switch off \
                         only one skill of a name; only the first is off",
                        layout.kind,
                        first
                            .path
                            .as_deref()
                            .and_then(Path::parent)
                            .map_or_else(String::new, |p| display(home, p)),
                        display(home, dir),
                        display(home, &file)
                    )),
                    _ => {
                        slot.off.insert(target);
                    }
                }
            }
        }
    }

    /// The files inside `co` Mixtape switches skills off in, relative to it, for its
    /// exclude block.
    fn in_repo(&self, co: &Checkout) -> BTreeSet<String> {
        self.0
            .values()
            .filter_map(|s| {
                s.repo
                    .as_ref()
                    .filter(|_| !s.off.is_empty())
                    .map(|r| (r, s))
            })
            .filter(|(r, _)| r.root == co.root && !r.tracked)
            .map(|(r, _)| r.rel.clone())
            .collect()
    }
}

impl Slot {
    /// The render that switches this slot's skills off, recorded in the plan.
    fn step(&self, plan: &mut Plan, file: &Path) -> Step {
        if !self.off.is_empty() {
            plan.switches.push(SwitchIntent {
                kind: self.kind,
                file: file.to_path_buf(),
                off: self.off.clone(),
            });
        }
        switch_step(self.kind, self.reach, self.off.clone())
    }
}

/// Where each global skill used in the home goes. Skills used only in some projects get
/// no home links.
fn home_skills(harnesses: &[&'static Layout], desired: &Desired, home: &Path) -> Placed {
    let mut placer = Placer::new(harnesses, Reach::Home, home);
    placer.seed(&[]);
    for (name, source) in &desired.skills {
        let placement = desired.placement(name);
        if placement.global() {
            placer.add(name, source, &placement.off, &[]);
        }
    }
    placer.placed
}

/// More entries than this in one skills folder and Mixtape leaves the folder alone.
const MAX_ENTRIES: usize = 5000;

fn read_entries(dir: &Path) -> io::Result<BTreeMap<String, Entry>> {
    let mut out = BTreeMap::new();
    for (i, entry) in fs::read_dir(dir)?.enumerate() {
        if i >= MAX_ENTRIES {
            return Err(io::Error::other(format!(
                "it has more than {MAX_ENTRIES} entries"
            )));
        }
        let entry = entry?;
        let Ok(name) = entry.file_name().into_string() else {
            continue;
        };
        if name.starts_with('.') {
            continue;
        }
        let path = entry.path();
        let meta = fs::symlink_metadata(&path)?;
        let item = if meta.file_type().is_symlink() {
            let target = fs::read_link(&path)?;
            if fs::metadata(&path).is_ok() {
                Entry::Link(target)
            } else {
                Entry::BrokenLink(target)
            }
        } else if meta.is_dir() {
            Entry::Dir
        } else {
            Entry::File
        };
        out.insert(name, item);
    }
    Ok(out)
}

/// What a folder of links holds now, or why Mixtape leaves it alone. None: the folder
/// doesn't exist.
fn current_entries(
    dir: &Path,
    shown: &str,
    noun: &str,
) -> Result<Option<BTreeMap<String, Entry>>, String> {
    match fs::symlink_metadata(dir) {
        Ok(m) if m.file_type().is_symlink() => Err(format!(
            "{shown} is a link to another folder; Mixtape leaves it and its {noun}s alone"
        )),
        Ok(m) if !m.is_dir() => Err(format!("{shown} isn't a folder; Mixtape leaves it alone")),
        Ok(_) => read_entries(dir)
            .map(Some)
            .map_err(|e| format!("can't read {shown}: {e}")),
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(e) => Err(format!("can't read {shown}: {e}")),
    }
}

/// Digests of the skill sources an exact copy was compared with, so each is read once
/// per pass.
#[derive(Default)]
pub(crate) struct Digests(BTreeMap<PathBuf, Option<String>>);

impl Digests {
    fn of(&mut self, source: &Path) -> Option<String> {
        self.0
            .entry(source.to_path_buf())
            .or_insert_with(|| tree::digest(source))
            .clone()
    }
}

/// Fingerprints the real folders in `current` that have a wanted skill's name (only
/// those, so a pass doesn't read every folder), and the sources they may be copies of.
fn fingerprint(
    dir: &Path,
    current: &mut BTreeMap<String, Entry>,
    skills: &BTreeMap<String, PathBuf>,
    digests: &mut Digests,
) -> BTreeMap<String, String> {
    let mut sources = BTreeMap::new();
    for (name, entry) in current.iter_mut() {
        let Some(source) = skills.get(name) else {
            continue;
        };
        if *entry != Entry::Dir {
            continue;
        }
        if let Some((_, digest)) = tree::exact(&dir.join(name)) {
            if let Some(d) = digests.of(source) {
                sources.insert(name.clone(), d);
            }
            *entry = Entry::DirDigest(digest);
        }
    }
    sources
}

/// Reads one folder of links and plans it by the skill-link rules (exact copies at a
/// wanted name become links). None when the folder is left alone, which is reported.
pub(crate) fn folder_plan(
    plan: &mut Plan,
    home: &Path,
    dir: &Path,
    wanted: &BTreeMap<String, PathBuf>,
    roots: &[PathBuf],
    digests: &mut Digests,
    noun: &str,
) -> Option<SkillPlan> {
    let shown = display(home, dir);
    plan.look_for_leftovers(dir);
    let mut current = match current_entries(dir, &shown, noun) {
        Ok(Some(entries)) => entries,
        Ok(None) => {
            if !wanted.is_empty() {
                plan.ensure_dir(dir);
            }
            BTreeMap::new()
        }
        Err(e) => {
            plan.conflicts.push(e);
            return None;
        }
    };
    let sources = fingerprint(dir, &mut current, wanted, digests);
    Some(plan_skill_links_adopting(
        dir, &current, wanted, &sources, roots,
    ))
}

/// A link conflict in words.
pub(crate) fn link_conflict(home: &Path, shown: &str, noun: &str, c: SkillConflict) -> String {
    match c {
        SkillConflict::NotALink { name } => format!(
            "{shown}/{name} is your own folder or file, so Mixtape didn't link its {noun} {name} there"
        ),
        SkillConflict::ForeignLink { name, target } => format!(
            "{shown}/{name} links to {}, which Mixtape doesn't manage, so it was left alone",
            display(home, &target)
        ),
        SkillConflict::SourceOutsideRoots { name, source } => format!(
            "{noun} {name} at {} is outside Mixtape's folders, so it wasn't linked",
            display(home, &source)
        ),
    }
}

/// Links `wanted` (entry name → source) into `dir` by the skill-link rules; `noun` says
/// what they are in the conflicts.
pub(crate) fn link_dir(
    plan: &mut Plan,
    home: &Path,
    dir: &Path,
    wanted: &BTreeMap<String, PathBuf>,
    roots: &[PathBuf],
    digests: &mut Digests,
    noun: &str,
) {
    let Some(planned) = folder_plan(plan, home, dir, wanted, roots, digests, noun) else {
        return;
    };
    let shown = display(home, dir);
    for op in planned.ops {
        plan.actions.push(match op {
            SkillOp::CreateLink { name, target } => Action::CreateLink {
                path: dir.join(name),
                target,
            },
            SkillOp::ReplaceLink { name, from, to } => Action::ReplaceLink {
                path: dir.join(name),
                from,
                to,
            },
            SkillOp::RemoveLink { name, target } => Action::RemoveLink {
                path: dir.join(name),
                target,
            },
            SkillOp::AdoptDir {
                name,
                target,
                digest,
            } => Action::AdoptDir {
                path: dir.join(name),
                target,
                digest,
                // Planned only for an exact copy (same files, bytes and execute bits).
                keep: false,
            },
        });
    }
    for c in planned.conflicts {
        // A file (a subagent definition) that holds exactly what Mixtape holds becomes the
        // link, as an exact copy of a skill's folder does; apply checks the bytes again.
        if let SkillConflict::NotALink { name } = &c
            && let Some(source) = wanted.get(name)
            && let Some(was) = same_file(&dir.join(name), source)
        {
            plan.actions.push(Action::FileToLink {
                path: dir.join(name),
                was,
                target: source.clone(),
                keep: false,
            });
            continue;
        }
        plan.conflicts.push(match c {
            SkillConflict::NotALink { name } => format!(
                "{shown}/{name} is your own folder or file, so Mixtape didn't link its {noun} {name} there"
            ),
            SkillConflict::ForeignLink { name, target } => format!(
                "{shown}/{name} links to {}, which Mixtape doesn't manage, so it was left alone",
                display(home, &target)
            ),
            SkillConflict::SourceOutsideRoots { name, source } => format!(
                "{noun} {name} at {} is outside Mixtape's folders, so it wasn't linked",
                display(home, &source)
            ),
        });
    }
}

/// The bytes of `path` when it is a regular file (not a link) of at most [`MAX_FILE`]
/// holding exactly what `source` holds; None otherwise.
pub(super) fn same_file(path: &Path, source: &Path) -> Option<Vec<u8>> {
    let small = |p: &Path, follow: bool| {
        let m = if follow {
            fs::metadata(p)
        } else {
            fs::symlink_metadata(p)
        }
        .ok()?;
        (m.is_file() && m.len() <= MAX_FILE).then(|| fs::read(p).ok())?
    };
    let was = small(path, false)?;
    (small(source, true)? == was).then_some(was)
}

/// Removes every link into `own` from a folder Mixtape no longer places skills in, plus
/// any adopted link (`adopt_roots`) whose skill is managed by Mixtape (placed elsewhere,
/// turned off on this machine, or skipped via `requires`) or whose target sits inside an
/// adopted Mixtape skills folder (`<adopt_root>/skills/...`). Unrelated links (outside
/// `own` and `adopt_roots`, or unmanaged items directly in an adopted folder) stay untouched.
fn unlink_unused_skill_dir(
    plan: &mut Plan,
    dir: &Path,
    own: &Path,
    adopt_roots: &[PathBuf],
    managed_names: &BTreeSet<&str>,
) {
    plan.look_for_leftovers(dir);
    let Ok(Some(current)) = current_entries(dir, "", "skill") else {
        return;
    };
    let own = normalize(own);
    let mut roots = Vec::with_capacity(1 + adopt_roots.len());
    roots.push(own.clone());
    roots.extend_from_slice(adopt_roots);
    let adopted_skills_dirs: Vec<PathBuf> = adopt_roots
        .iter()
        .map(|r| normalize(&r.join("skills")))
        .collect();
    let planned = plan_skill_links(dir, &current, &BTreeMap::new(), &roots);
    for op in planned.ops {
        if let SkillOp::RemoveLink { name, target } = op {
            let into_own = target.starts_with(&own);
            let into_adopted_skills = adopted_skills_dirs.iter().any(|s| target.starts_with(s));
            if into_own || managed_names.contains(name.as_str()) || into_adopted_skills {
                plan.actions.push(Action::RemoveLink {
                    path: dir.join(name),
                    target,
                });
            }
        }
    }
}

/// Removes every link into `own` from a folder Mixtape no longer places skills in. Nothing
/// else there is touched or reported.
pub(crate) fn unlink_all(plan: &mut Plan, dir: &Path, own: &Path) {
    plan.look_for_leftovers(dir);
    let Ok(Some(current)) = current_entries(dir, "", "skill") else {
        return;
    };
    let planned = plan_skill_links(dir, &current, &BTreeMap::new(), &[own.to_path_buf()]);
    for op in planned.ops {
        if let SkillOp::RemoveLink { name, target } = op {
            plan.actions.push(Action::RemoveLink {
                path: dir.join(name),
                target,
            });
        }
    }
}

/// What sits at an instruction file's path, or why Mixtape won't touch it.
fn read_instruction(file: &Path) -> Result<InstructionFile, String> {
    match fs::symlink_metadata(file) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(InstructionFile::Missing),
        Err(e) => Err(e.to_string()),
        Ok(m) if m.file_type().is_symlink() => fs::read_link(file)
            .map(InstructionFile::Link)
            .map_err(|e| e.to_string()),
        Ok(m) if !m.is_file() => Err("it isn't a regular file".to_owned()),
        Ok(m) if m.len() > MAX_FILE => Err("it is larger than 1 MiB".to_owned()),
        Ok(_) => fs::read_to_string(file)
            .map(InstructionFile::File)
            .map_err(|e| e.to_string()),
    }
}

/// The store's `AGENTS.md` text, read once per plan. Unreadable counts as empty, so only
/// empty files can be swapped for the link.
fn read_store_text(plan: &mut Plan, home: &Path, store: &Path) -> String {
    match read_instruction(store) {
        Ok(InstructionFile::File(text)) => text,
        Ok(_) => String::new(),
        Err(e) => {
            plan.conflicts.push(format!(
                "can't read {}: {e}; only empty instruction files will be linked",
                display(home, store)
            ));
            String::new()
        }
    }
}

fn instruction(
    plan: &mut Plan,
    home: &Path,
    kind: HarnessKind,
    file: &Path,
    (store, store_text): (&Path, &str),
    roots: &[PathBuf],
) {
    let shown = display(home, file);
    plan.look_for_leftovers(file.parent().unwrap_or(home));
    let current = match read_instruction(file) {
        Ok(c) => c,
        Err(e) => {
            plan.conflicts.push(format!("{shown} was left alone: {e}"));
            return;
        }
    };
    let action = if kind == HarnessKind::ClaudeCode {
        plan_claude_md(file, &current, store, store_text, roots, home)
    } else {
        plan_instruction_link(file, &current, store, store_text, roots)
    };
    let was = match &current {
        InstructionFile::File(text) => Some(text.clone().into_bytes()),
        _ => None,
    };
    let parent = file.parent().unwrap_or(home);
    match action {
        InstructionAction::Keep => {}
        InstructionAction::CreateLink { target } => {
            plan.ensure_dir(parent);
            plan.actions.push(Action::CreateLink {
                path: file.to_path_buf(),
                target,
            });
        }
        InstructionAction::ReplaceLink { from, to } => plan.actions.push(Action::ReplaceLink {
            path: file.to_path_buf(),
            from,
            to,
        }),
        InstructionAction::Write(bytes) => {
            plan.ensure_dir(parent);
            // Every line the old text had and the new one lacks must be in the store,
            // except Mixtape's own import, which the new text replaces.
            let old = was
                .as_deref()
                .map_or_else(Default::default, String::from_utf8_lossy);
            let ours = |l: &str| is_mixtape_import(l, store, roots, parent, home);
            let imports: Vec<String> = old.lines().filter(|l| ours(l)).map(str::to_owned).collect();
            let new = String::from_utf8_lossy(&bytes);
            let drops = !contained(&old, &new, ours);
            // Any line that goes (Mixtape's own import at an older path included) means a
            // copy of the file as it was.
            let dropped = removed_lines(&old, &new);
            let keep = was.is_some() && !dropped.is_empty();
            plan.actions.push(Action::WriteInstruction {
                path: file.to_path_buf(),
                was,
                keep,
                dropped,
                kept_in: drops.then(|| store.to_path_buf()),
                imports,
                why: if drops {
                    "its own text is all in the global instructions now, so just the import stays"
                } else {
                    "add the import of the global instructions"
                },
                bytes,
            });
        }
        InstructionAction::ReplaceFileWithLink { target } => {
            if let Some(was) = was {
                // The link shows the store's text: nothing to keep when that is these bytes.
                let keep = was != store_text.as_bytes();
                plan.actions.push(Action::FileToLink {
                    path: file.to_path_buf(),
                    was,
                    target,
                    keep,
                });
            }
        }
        InstructionAction::Conflict(c) => plan.conflicts.push(match c {
            InstructionConflict::UserFile => format!(
                "{shown} has text that isn't in the global instructions, so Mixtape kept it unlinked; Use Global instead on the hub's Instructions page adds that text first"
            ),
            InstructionConflict::ForeignLink { target } => format!(
                "{shown} links to {}, which Mixtape doesn't manage, so it was left alone",
                display(home, &target)
            ),
            InstructionConflict::UnimportablePath => format!(
                "{shown}: the global instructions' path has a space, so Claude Code can't import it"
            ),
        }),
    }
}

/// Removes ONLY Mixtape's own global instruction link or Claude `@<store>` import line when
/// `kind` is opted out in `[instructions] global-off`. Never touches user-authored content
/// or foreign symlinks.
fn remove_instruction(
    plan: &mut Plan,
    home: &Path,
    kind: HarnessKind,
    file: &Path,
    store: &Path,
    roots: &[PathBuf],
) {
    let parent = file.parent().unwrap_or(home);
    plan.look_for_leftovers(parent);
    let Ok(current) = read_instruction(file) else {
        return;
    };
    let store_norm = normalize(store);
    match current {
        InstructionFile::Link(raw_target) => {
            let target = normalize(&parent.join(&raw_target));
            let ours =
                target == store_norm || roots.iter().any(|r| target.starts_with(normalize(r)));
            if ours {
                plan.actions.push(Action::RemoveLink {
                    path: file.to_path_buf(),
                    target,
                });
            }
        }
        InstructionFile::File(text) if kind == HarnessKind::ClaudeCode => {
            let ours = |l: &str| is_mixtape_import(l, &store_norm, roots, parent, home);
            let imports: Vec<String> = text
                .lines()
                .filter(|l| ours(l))
                .map(str::to_owned)
                .collect();
            if imports.is_empty() {
                return;
            }
            let kept: Vec<&str> = text.lines().filter(|l| !ours(l)).collect();
            let has_own = kept.iter().any(|l| !l.trim().is_empty());
            if !has_own {
                plan.actions.push(Action::RemoveFile {
                    path: file.to_path_buf(),
                    was: text.into_bytes(),
                    keep: false,
                });
                return;
            }
            let mut new_text = kept.join("\n");
            if text.ends_with('\n') {
                new_text.push('\n');
            }
            let dropped = removed_lines(&text, &new_text);
            plan.actions.push(Action::WriteInstruction {
                path: file.to_path_buf(),
                was: Some(text.into_bytes()),
                bytes: new_text.into_bytes(),
                kept_in: None,
                imports,
                why: "remove Mixtape's import of the global instructions",
                keep: true,
                dropped,
            });
        }
        InstructionFile::Missing | InstructionFile::File(_) => {}
    }
}

/// The lines of `old` that `new` doesn't keep, in order: `new` must hold every line of
/// `old` as written (its line ending included, `\r` too), in the same order, for nothing
/// to be lost. A last line without a newline counts as one with it.
fn removed_lines(old: &str, new: &str) -> Vec<String> {
    let lines = |t: &str| -> Vec<String> {
        t.split_inclusive('\n')
            .map(|l| l.strip_suffix('\n').unwrap_or(l).to_owned())
            .collect()
    };
    let new = lines(new);
    let mut at = 0;
    let mut removed = Vec::new();
    for line in lines(old) {
        match new[at..].iter().position(|n| *n == line) {
            Some(i) => at += i + 1,
            None => removed.push(line),
        }
    }
    removed
}

/// A format over a config file's current bytes.
type Render = Box<dyn Fn(Option<&[u8]>) -> Result<Change, FormatError>>;

/// The Mixtape hooks whose hand-made original a render removes, from the bytes it is given.
type Replaces = Box<dyn Fn(Option<&[u8]>) -> Vec<String>>;

/// One rewrite of a config file: a format applied to the bytes the step before left.
pub(crate) struct Step {
    /// What Mixtape keeps there, for messages: "hooks" or "skill switches".
    what: &'static str,
    /// Mixtape has entries to put there, so a link at the path is worth reporting.
    wanted: bool,
    /// The format renders the whole file again (strict JSON), so the file's own layout
    /// goes; false for the formats that edit the text in place (TOML, JSONC).
    rerenders: bool,
    render: Render,
    /// For hook formats that drop a hand-made hook Mixtape's replaces.
    replaces: Option<Replaces>,
    /// Filled in by `render` when it changes the file: what it did, and whether the owner's
    /// file must be copied first (Mixtape's first edit of an agent's own MCP config).
    said: Option<std::rc::Rc<std::cell::RefCell<Said>>>,
}

/// What a step says about the change it made, for the plan.
#[derive(Clone, Debug, Default)]
pub(crate) struct Said {
    pub detail: String,
    pub keep: bool,
}

/// Claude Code's option for reading a project's `AGENTS.md` (decision 0029), set in
/// `~/.claude/settings.json` after Mixtape's hooks and switches.
fn agents_md_step(choice: ClaudeAgentsMd) -> Step {
    Step {
        what: "Claude Code's AGENTS.md option",
        wanted: true,
        rerenders: true,
        render: Box::new(move |current| claude_agents_md_setting(current, choice)),
        replaces: None,
        said: None,
    }
}

/// Mixtape writes hooks only in these formats; other harnesses' hook files are only read.
/// Grok Build's hook files use Claude Code's shape.
fn hook_step(kind: HarnessKind, wanted: Vec<ManagedHook>) -> Option<Step> {
    let render = match kind {
        HarnessKind::ClaudeCode | HarnessKind::Grok => claude_settings,
        HarnessKind::Codex => codex_hooks,
        HarnessKind::Antigravity => antigravity_hooks,
        HarnessKind::Gemini => gemini_settings,
        HarnessKind::Copilot => copilot_hooks,
        _ => return None,
    };
    // Copilot CLI writes `mixtape.json` beside user hook files, so it never strips another
    // file; Claude Code, Codex, Grok (`mixtape.json`), Antigravity and Gemini CLI support
    // in-file `replaces` cleanup.
    let replaces: Option<Replaces> = match kind {
        HarnessKind::ClaudeCode | HarnessKind::Grok | HarnessKind::Codex => {
            let wanted = wanted.clone();
            Some(Box::new(move |current: Option<&[u8]>| {
                replaced_handlers(current, &wanted)
            }))
        }
        HarnessKind::Antigravity => {
            let wanted = wanted.clone();
            Some(Box::new(move |current: Option<&[u8]>| {
                replaced_antigravity_handlers(current, &wanted)
            }))
        }
        HarnessKind::Gemini => {
            let wanted = wanted.clone();
            Some(Box::new(move |current: Option<&[u8]>| {
                replaced_gemini_handlers(current, &wanted)
            }))
        }
        _ => None,
    };
    Some(Step {
        what: "hooks",
        wanted: !wanted.is_empty(),
        // Gemini CLI's settings file allows comments, so it is edited in place.
        rerenders: kind != HarnessKind::Gemini,
        render: Box::new(move |current| render(current, &wanted)),
        replaces,
        said: None,
    })
}

/// Switches `off` off in `kind`'s own setting, and Mixtape's other switches in that file
/// back on. The formats find Mixtape's earlier entries by their marks in the file, so
/// nothing is kept between passes.
fn switch_step(kind: HarnessKind, reach: Reach, off: BTreeSet<SwitchOff>) -> Step {
    Step {
        what: "skill switches",
        wanted: !off.is_empty(),
        rerenders: !matches!(
            kind,
            HarnessKind::Codex | HarnessKind::OpenCode | HarnessKind::Gemini | HarnessKind::Copilot
        ),
        render: Box::new(move |current| {
            if current.is_none() && off.is_empty() {
                return Ok(Change::Unchanged);
            }
            render_switches(kind, reach, current, &off)
        }),
        replaces: None,
        said: None,
    }
}

/// Why a config file is written, from the parts that changed in it.
fn why(changed: &[&str]) -> &'static str {
    let has = |w: &str| changed.contains(&w);
    if has("MCP servers") {
        return if changed.len() == 1 {
            "update Mixtape's MCP servers"
        } else {
            "update Mixtape's MCP servers and skill switches"
        };
    }
    match (
        has("hooks"),
        has("skill switches"),
        has("Claude Code's AGENTS.md option"),
    ) {
        (true, false, false) => "update Mixtape's hooks",
        (false, true, false) => "update Mixtape's skill switches",
        (false, false, true) => "set Claude Code's AGENTS.md option",
        (true, true, false) => "update Mixtape's hooks and skill switches",
        (true, false, true) => "update Mixtape's hooks and Claude Code's AGENTS.md option",
        (false, true, true) => "update Mixtape's skill switches and Claude Code's AGENTS.md option",
        _ => "update Mixtape's hooks, skill switches and Claude Code's AGENTS.md option",
    }
}

/// Runs `steps` in order over one config file's bytes and plans a single write (or
/// removal) with the result, so formats sharing a file never undo each other.
pub(crate) fn edit_config(plan: &mut Plan, home: &Path, config: &Path, steps: &[Step]) {
    edit_config_with_mode(plan, home, config, steps, None);
}

/// [`edit_config`], setting `create_mode` on [`Action::WriteFile`] when creating a new file.
pub(crate) fn edit_config_with_mode(
    plan: &mut Plan,
    home: &Path,
    config: &Path,
    steps: &[Step],
    create_mode: Option<u32>,
) {
    if steps.is_empty() {
        return;
    }
    let shown = display(home, config);
    plan.look_for_leftovers(config.parent().unwrap_or(home));
    let current = match fs::symlink_metadata(config) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => None,
        Err(e) => {
            plan.conflicts.push(format!("can't read {shown}: {e}"));
            return;
        }
        Ok(m) if m.file_type().is_symlink() => {
            let wanted: Vec<&str> = steps.iter().filter(|s| s.wanted).map(|s| s.what).collect();
            if !wanted.is_empty() {
                plan.conflicts.push(format!(
                    "{shown} is a link; Mixtape doesn't write {} through it",
                    wanted.join(" or ")
                ));
            }
            return;
        }
        Ok(m) if !m.is_file() || m.len() > MAX_FILE => {
            plan.conflicts
                .push(format!("{shown} isn't a small regular file; left alone"));
            return;
        }
        Ok(_) => match fs::read(config) {
            Ok(bytes) => Some(bytes),
            Err(e) => {
                plan.conflicts.push(format!("can't read {shown}: {e}"));
                return;
            }
        },
    };
    // A file in its own layout loses that when a strict JSON format renders it again.
    let own_layout = current.as_deref().is_some_and(|b| !in_mixtape_layout(b));
    let mut bytes = current.clone();
    let mut changed: Vec<&str> = Vec::new();
    let (mut rerendered, mut in_place) = (false, false);
    let mut replaces = Vec::new();
    let (mut details, mut keep_first): (Vec<String>, bool) = (Vec::new(), false);
    for step in steps {
        let before = bytes.clone();
        match (step.render)(bytes.as_deref()) {
            Ok(Change::Unchanged) => continue,
            Ok(Change::Write(b)) => bytes = Some(b),
            Ok(Change::Remove) => bytes = None,
            Err(e) => {
                plan.conflicts.push(format!("{shown} was left alone: {e}"));
                return;
            }
        }
        changed.push(step.what);
        rerendered |= step.rerenders;
        in_place |= !step.rerenders;
        if let Some(named) = &step.replaces {
            replaces.extend(named(before.as_deref()));
        }
        if let Some(said) = &step.said {
            let said = said.borrow();
            if !said.detail.is_empty() {
                details.push(said.detail.clone());
            }
            keep_first |= said.keep;
        }
    }
    if changed.is_empty() {
        return;
    }
    let reformats = own_layout && rerendered;
    // A copy of the file as it was whenever the new bytes don't hold all of it as written,
    // or a format edits the owner's text in place.
    let keep = current.is_some() && (reformats || in_place || keep_first || !replaces.is_empty());
    match (bytes, current) {
        (Some(bytes), was) => {
            plan.ensure_dir(config.parent().unwrap_or(home));
            let mode = if was.is_none() { create_mode } else { None };
            plan.actions.push(Action::WriteFile {
                path: config.to_path_buf(),
                was,
                bytes,
                why: why(&changed),
                keep,
                reformats,
                replaces,
                detail: details.join("; "),
                mode,
            });
        }
        (None, Some(was)) => plan.actions.push(Action::RemoveFile {
            path: config.to_path_buf(),
            was,
            keep,
        }),
        (None, None) => {}
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn step(what: &'static str, add: &'static str) -> Step {
        Step {
            what,
            wanted: true,
            rerenders: true,
            render: Box::new(move |current| {
                let mut b = current.unwrap_or_default().to_vec();
                b.extend_from_slice(add.as_bytes());
                Ok(Change::Write(b))
            }),
            replaces: None,
            said: None,
        }
    }

    #[test]
    fn formats_sharing_a_file_build_on_each_other() {
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("settings.json");
        fs::write(&file, "mine;").unwrap();
        let mut plan = Plan::default();
        edit_config(
            &mut plan,
            dir.path(),
            &file,
            &[step("hooks", "hooks;"), step("skill switches", "switches;")],
        );
        assert_eq!(
            plan.actions,
            [Action::WriteFile {
                path: file.clone(),
                was: Some(b"mine;".to_vec()),
                bytes: b"mine;hooks;switches;".to_vec(),
                why: "update Mixtape's hooks and skill switches",
                keep: true,
                reformats: true,
                replaces: Vec::new(),
                detail: String::new(),
                mode: None,
            }],
            "one write, with both formats' entries and the owner's"
        );

        let unchanged = Step {
            what: "hooks",
            wanted: false,
            rerenders: true,
            render: Box::new(|_| Ok(Change::Unchanged)),
            replaces: None,
            said: None,
        };
        let mut plan = Plan::default();
        edit_config(
            &mut plan,
            dir.path(),
            &file,
            &[unchanged, step("skill switches", "s;")],
        );
        assert!(matches!(
            &plan.actions[..],
            [Action::WriteFile {
                why: "update Mixtape's skill switches",
                ..
            }]
        ));
    }

    #[test]
    fn claudes_hooks_switches_and_agents_md_option_share_one_write() {
        // The real formats, in the order plan_machine runs them on settings.json.
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("settings.json");
        fs::write(&file, "{\n  \"model\": \"opus\"\n}\n").unwrap();
        let hook = ManagedHook {
            name: mixtape_core::kernel::Slug::new("guard").unwrap(),
            event: mixtape_core::catalog::HookEvent::PreToolUse,
            matcher: Some("Bash".into()),
            script: "/srv/guard.sh".into(),
            timeout: None,
            replaces: None,
        };
        let off = BTreeSet::from([SwitchOff::at("pdf", "/u/.claude/skills/pdf/SKILL.md")]);
        let mut plan = Plan::default();
        let steps = [
            hook_step(HarnessKind::ClaudeCode, vec![hook]).unwrap(),
            switch_step(HarnessKind::ClaudeCode, Reach::Home, off),
            agents_md_step(ClaudeAgentsMd::Alongside),
        ];
        edit_config(&mut plan, dir.path(), &file, &steps);
        let [
            Action::WriteFile {
                bytes, why, keep, ..
            },
        ] = &plan.actions[..]
        else {
            panic!("one write: {:?}", plan.actions);
        };
        assert!(
            !keep,
            "the file was in Mixtape's layout, and the owner's setting stays"
        );
        assert_eq!(
            *why,
            "update Mixtape's hooks, skill switches and Claude Code's AGENTS.md option"
        );
        let v: serde_json::Value = serde_json::from_slice(bytes).unwrap();
        assert_eq!(v["model"], "opus", "the owner's setting stays");
        assert!(v["hooks"]["PreToolUse"].is_array(), "{v}");
        assert_eq!(v["skillOverrides"]["pdf"], "off", "{v}");
        assert_eq!(
            v["pluginConfigs"]["cc-plugin-agents-md@builtin"]["options"]["instructionFiles"],
            "claude-md-and-agents-md",
            "{v}"
        );

        // Applied, the same three steps have nothing left to do.
        fs::write(&file, bytes).unwrap();
        let mut again = Plan::default();
        edit_config(&mut again, dir.path(), &file, &steps);
        assert_eq!(again.actions, [], "{:?}", again.conflicts);
    }

    #[test]
    fn hosts_are_never_planned_as_agents() {
        let home = tempfile::tempdir().unwrap();
        for marker in [".t3", ".config/herdr", ".claude"] {
            fs::create_dir_all(home.path().join(marker)).unwrap();
        }
        let kinds: Vec<HarnessKind> = present(home.path()).iter().map(|l| l.kind).collect();
        assert_eq!(kinds, [HarnessKind::ClaudeCode]);
    }

    #[test]
    fn a_failing_format_leaves_the_whole_file() {
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("settings.json");
        fs::write(&file, "{").unwrap();
        let broken = Step {
            what: "skill switches",
            wanted: true,
            rerenders: true,
            render: Box::new(|_| {
                Err(FormatError::UnexpectedShape {
                    at: "settings".into(),
                    expected: "an object",
                })
            }),
            replaces: None,
            said: None,
        };
        let mut plan = Plan::default();
        edit_config(&mut plan, dir.path(), &file, &[step("hooks", "h"), broken]);
        assert_eq!(plan.actions, []);
        assert_eq!(plan.conflicts.len(), 1, "{:?}", plan.conflicts);
    }
}
