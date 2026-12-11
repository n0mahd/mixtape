//! Per-agent switches and "Use in…" for skills: reading what each agent sees on this hub's
//! machine (through `mixtape_harness::placement::solve`) and changing a skill's entry in
//! `mixtape/placements.toml`.
//!
//! CONTRACT (decision 0027): `set_agents` is shared by the skill's own switches and the
//! list page's bulk and group switches. The placement worker implements it.
//!
//! The switches show what the placements file asks for, solved against the agents set up
//! on the hub's machine: an agent that can't be kept away from a skill (it reads the same
//! folder as a wanted agent and has no setting of its own) gets a disabled switch with the
//! reason. Every change goes through [`crate::change`], one commit in the knowledge repo.

use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};

use askama::Template;
use axum::extract::{Form, Path, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{Html, IntoResponse, Response};
use mixtape_core::catalog::{
    MachineMode, PLACEMENTS_FILE, Placement, Skill, SkillHome, validate_machine_name,
};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_fs::project_links::{
    ClaudeLinkBlock, ClaudeLinkState, LinkError, LinkOutcome, UnlinkOutcome, has_origin_remote,
    link_project_skill_for_claude, project_claude_link_state, unlink_project_skill_for_claude,
};
use mixtape_harness::placement::{Reach, Solved, solve};
use mixtape_harness::switches::can_switch_off;
use mixtape_harness::{Layout, layouts};
use serde::Deserialize;

use crate::change::{self, Actor, ChangeError, Outcome, Owner};
use crate::edit::wants_json;
use crate::views::{self, Page, Snapshot, join_names, short};
use crate::{AppError, AppState, skill_ops};

// ---------------------------------------------------------------- changing

/// Turns `skills` on or off for `agent`, or for every agent when `agent` is `None`, as
/// one change to the placements file (one commit). For project skills, toggling Claude
/// Code (or every agent) also links or unlinks `<project>/.claude/skills/<name>` locally
/// on the hub's checkout while keeping `.git/info/exclude` clean. Skills already in that
/// state are left as they are.
pub(crate) async fn set_agents(
    s: &AppState,
    actor: Actor<'_>,
    skills: Vec<(SkillHome, Slug)>,
    agent: Option<HarnessKind>,
    on: bool,
) -> Result<Outcome, ChangeError> {
    set_agents_with_local(s, actor, skills, agent, on)
        .await
        .map(|(outcome, _)| outcome)
}

fn claude_targets(
    s: &AppState,
    skills: &[(SkillHome, Slug)],
    agent: Option<HarnessKind>,
) -> Vec<(std::path::PathBuf, Slug)> {
    if agent.is_some() && agent != Some(HarnessKind::ClaudeCode) {
        return Vec::new();
    }
    skills
        .iter()
        .filter_map(|(home, name)| {
            let SkillHome::Project(proj) = home else {
                return None;
            };
            let root = s
                .sources
                .projects
                .iter()
                .find(|p| &p.name == proj)?
                .root
                .clone();
            Some((root, name.clone()))
        })
        .collect()
}

fn tracked_skill_usable(root: &std::path::Path, name: &str) -> bool {
    root.join(".claude/skills")
        .join(name)
        .join("SKILL.md")
        .is_file()
}

async fn check_local_claude_links(
    targets: Vec<(std::path::PathBuf, Slug)>,
) -> Result<(), ChangeError> {
    tokio::task::spawn_blocking(move || {
        for (root, name) in &targets {
            if let ClaudeLinkState::Blocked(block) = project_claude_link_state(root, name.as_str())
            {
                if block == ClaudeLinkBlock::Tracked && tracked_skill_usable(root, name.as_str()) {
                    continue;
                }
                return Err(block_note(name.as_str(), &block));
            }
        }
        Ok(())
    })
    .await
    .unwrap_or_else(|_| Err("The change stopped unexpectedly.".to_owned()))
    .map_err(ChangeError::Refused)
}

async fn apply_local_claude_links(
    targets: Vec<(std::path::PathBuf, Slug)>,
    on: bool,
) -> Result<bool, ChangeError> {
    tokio::task::spawn_blocking(move || {
        let mut changed = false;
        for (root, name) in &targets {
            if on {
                match link_project_skill_for_claude(root, name.as_str()) {
                    Ok(LinkOutcome::Linked) => changed = true,
                    Ok(LinkOutcome::AlreadyLinked) => {}
                    Err(LinkError::Tracked) if tracked_skill_usable(root, name.as_str()) => {}
                    Err(e) => return Err(e.to_string()),
                }
            } else {
                match unlink_project_skill_for_claude(root, name.as_str()) {
                    Ok(UnlinkOutcome::Unlinked) => changed = true,
                    Ok(UnlinkOutcome::NotLinked) => {}
                    Err(e) => return Err(e.to_string()),
                }
            }
        }
        Ok(changed)
    })
    .await
    .unwrap_or_else(|_| Err("The change stopped unexpectedly.".to_owned()))
    .map_err(ChangeError::Refused)
}

async fn set_agents_with_local(
    s: &AppState,
    actor: Actor<'_>,
    skills: Vec<(SkillHome, Slug)>,
    agent: Option<HarnessKind>,
    on: bool,
) -> Result<(Outcome, bool), ChangeError> {
    actor.authorise(s)?;
    let targets = claude_targets(s, &skills, agent);
    // Check for local Claude link conflicts before mutating placements.toml.
    if on && !targets.is_empty() {
        check_local_claude_links(targets.clone()).await?;
    }

    let message = agents_message(&skills, agent, on);
    let outcome = change::edit_placements(s, actor, message, move |p| {
        for (home, name) in &skills {
            let mut placement = p.of(home, name).clone();
            match (agent, on) {
                (Some(k), true) => {
                    placement.off.remove(&k);
                }
                (Some(k), false) => {
                    placement.off.insert(k);
                }
                (None, true) => placement.off.clear(),
                (None, false) => placement.off.extend(HarnessKind::agents()),
            }
            p.set(home, name, placement);
        }
        Ok(())
    })
    .await?;

    let mut local_changed = false;
    if !targets.is_empty() {
        local_changed = apply_local_claude_links(targets, on).await?;
        if local_changed {
            s.invalidate().await;
        }
    }

    Ok((outcome, local_changed))
}

/// Uses a global skill everywhere (`None`) or only in `projects`, as one commit.
pub(crate) async fn set_use(
    s: &AppState,
    actor: Actor<'_>,
    home: SkillHome,
    name: Slug,
    projects: Option<BTreeSet<Slug>>,
) -> Result<Outcome, ChangeError> {
    let message = match &projects {
        None => format!("Use {name} globally in Mixtape"),
        Some(p) => {
            let names: Vec<&str> = p.iter().map(Slug::as_str).collect();
            format!("Use {name} only in {} in Mixtape", and_list(&names))
        }
    };
    change::edit_placements(s, actor, message, move |p| {
        let mut placement = p.of(&home, &name).clone();
        placement.only_projects = projects;
        p.set(&home, &name, placement);
        Ok(())
    })
    .await
}

/// Sets a single machine's override mode (`Auto`, `Off`, or `On`) for a skill, as one commit.
pub(crate) async fn set_machine(
    s: &AppState,
    actor: Actor<'_>,
    home: SkillHome,
    name: Slug,
    machine: String,
    mode: MachineMode,
) -> Result<Outcome, ChangeError> {
    let clean = validate_machine_name(&machine)
        .map_err(|msg| ChangeError::Refused(msg.to_owned()))?
        .to_owned();
    let message = match mode {
        MachineMode::Off => format!("Turn {name} off on {clean} in Mixtape"),
        MachineMode::On => format!("Turn {name} on for {clean} in Mixtape"),
        MachineMode::Auto => format!("Reset {name} on {clean} to automatic in Mixtape"),
    };
    change::edit_placements(s, actor, message, move |p| {
        let mut placement = p.of(&home, &name).clone();
        placement
            .set_machine_mode(&clean, mode)
            .map_err(str::to_owned)?;
        p.set(&home, &name, placement);
        Ok(())
    })
    .await
}

/// Clears all per-machine overrides for a skill, returning every machine to automatic rules.
pub(crate) async fn reset_machines(
    s: &AppState,
    actor: Actor<'_>,
    home: SkillHome,
    name: Slug,
) -> Result<Outcome, ChangeError> {
    let message = format!("Reset {name} machines to automatic in Mixtape");
    change::edit_placements(s, actor, message, move |p| {
        let mut placement = p.of(&home, &name).clone();
        placement.reset_machines();
        p.set(&home, &name, placement);
        Ok(())
    })
    .await
}

fn and_list(items: &[&str]) -> String {
    match items {
        [] => String::new(),
        [one] => (*one).to_owned(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
    }
}

fn agents_message(skills: &[(SkillHome, Slug)], agent: Option<HarnessKind>, on: bool) -> String {
    let what = match skills {
        [(_, name)] => name.to_string(),
        many => format!("{} skills", many.len()),
    };
    let state = if on { "on" } else { "off" };
    let who = agent.map_or("every agent", short);
    format!("Turn {what} {state} for {who} in Mixtape")
}

// ---------------------------------------------------------------- reading

/// How a skill reaches agents, which decides the folders the solver may use.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Mode {
    /// A global skill used everywhere: links in the login's home folders.
    Home,
    /// A project's own skill: it sits in the repo's `.agents/skills`.
    ProjectOwn,
    /// A global skill used only in some projects: mxtp links it into each checkout.
    ProjectLinked,
}

const PROJECT_OWN: &[&str] = &[".agents/skills"];

impl Mode {
    fn of(home: &SkillHome, placement: &Placement) -> Self {
        match home {
            SkillHome::Project(_) => Self::ProjectOwn,
            _ if placement.global() => Self::Home,
            _ => Self::ProjectLinked,
        }
    }

    const fn reach(self) -> Reach {
        match self {
            Self::Home => Reach::Home,
            Self::ProjectOwn | Self::ProjectLinked => Reach::Project,
        }
    }

    const fn own(self) -> &'static [&'static str] {
        match self {
            Self::ProjectOwn => PROJECT_OWN,
            Self::Home | Self::ProjectLinked => &[],
        }
    }
}

/// The agents set up on the hub's machine and every answer the solver has given for this
/// page, so a page of many skills solves each distinct (wanted agents, mode) once.
struct Solver {
    present: Vec<&'static Layout>,
    solved: BTreeMap<(BTreeSet<HarnessKind>, Mode), Solved>,
}

impl Solver {
    fn new(snap: &Snapshot) -> Self {
        let here: BTreeSet<HarnessKind> = snap
            .harnesses
            .iter()
            .filter(|h| h.present && !h.kind.is_host())
            .map(|h| h.kind)
            .collect();
        Self {
            present: layouts()
                .iter()
                .filter(|l| here.contains(&l.kind))
                .collect(),
            solved: BTreeMap::new(),
        }
    }

    /// Present agents that load skills at this mode's reach, in layout order.
    fn listed(&self, mode: Mode) -> Vec<HarnessKind> {
        self.present
            .iter()
            .filter(|l| !mode.reach().dirs(l).is_empty())
            .map(|l| l.kind)
            .collect()
    }

    fn solve(&mut self, wanted: &BTreeSet<HarnessKind>, mode: Mode) -> Solved {
        let present = &self.present;
        self.solved
            .entry((wanted.clone(), mode))
            .or_insert_with(|| {
                let reach = mode.reach();
                solve(present, wanted, reach, mode.own(), |k| {
                    can_switch_off(k, reach)
                })
            })
            .clone()
    }

    /// Why `kind` sees the skill although it shouldn't: which wanted agents read the
    /// same folder.
    fn why_stuck(
        &self,
        kind: HarnessKind,
        solved: &Solved,
        wanted: &BTreeSet<HarnessKind>,
        mode: Mode,
    ) -> String {
        let reach = mode.reach();
        let reads = |l: &Layout, d: &str| reach.dirs(l).contains(&d);
        let Some(layout) = self.present.iter().find(|l| l.kind == kind) else {
            return String::new();
        };
        let shared: Vec<&str> = solved
            .folders
            .iter()
            .copied()
            .chain(mode.own().iter().copied())
            .filter(|d| reads(layout, d))
            .collect();
        let others: Vec<HarnessKind> = self
            .present
            .iter()
            .filter(|l| l.kind != kind && wanted.contains(&l.kind))
            .filter(|l| shared.iter().any(|d| reads(l, d)))
            .map(|l| l.kind)
            .collect();
        if others.is_empty() {
            format!(
                "{} reads the folder the skill is in and has no setting for this",
                short(kind)
            )
        } else {
            format!(
                "{} reads the same folder as {} and has no setting for this",
                short(kind),
                join_names(&others)
            )
        }
    }
}

/// One agent's switch for one skill.
#[derive(Debug, Clone)]
pub struct Switch {
    pub id: &'static str,
    pub name: &'static str,
    pub icon: &'static str,
    pub on: bool,
    /// Why it can't be turned off here, when it can't.
    pub locked: Option<String>,
    /// Off, but it still sees the skill on this machine, and why.
    pub note: Option<String>,
}

/// A project to tick under "Only these projects".
#[derive(Debug, Clone)]
pub struct ProjectPick {
    pub name: String,
    pub checked: bool,
}

/// Where a switch's form goes back to.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Back {
    List,
    Page,
}

impl Back {
    fn parse(s: &str) -> Self {
        if s == "page" { Self::Page } else { Self::List }
    }

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::List => "list",
            Self::Page => "page",
        }
    }
}

/// Whether the switches work for whoever is looking.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Access {
    /// Signed in and the placements file is readable.
    Change,
    /// Signed out on a hub with passkeys: offer to sign in.
    SignIn,
    /// A read-only hub, or a placements file that must be fixed first.
    Read,
}

/// Everything the switches and "Use in…" show for one skill.
#[derive(Debug, Clone)]
pub struct SkillPlace {
    pub name: String,
    /// `<home>/<name>`, for bulk forms such as Move to Global.
    pub key: String,
    /// `/skills/<home>/<name>`; the forms post below it.
    pub action: String,
    /// `<home>--<name>`, for element ids (slugs never hold `--`).
    pub dom: String,
    pub all_on: bool,
    /// "On for every agent here", "On for 2 of 3 agents" or "Off for every agent here".
    pub summary: String,
    pub switches: Vec<Switch>,
    /// `project`, `global` or `only`.
    pub use_mode: &'static str,
    /// The project "This project only" means, when the page has one.
    pub current: Option<String>,
    pub projects: Vec<ProjectPick>,
    /// "2 projects" for a global skill used only in some projects.
    pub badge: Option<String>,
    pub back: &'static str,
    /// Safe `/skills...` URL to return to after moving a project skill to Global.
    pub move_back: String,
    /// The scope the page shows, carried back after a change.
    pub scope: String,
    pub access: Access,
    /// Saving sends the change too (the page script asks for the passkey).
    pub send: bool,
    /// Put focus on the switch after a change, so the page returns to this row.
    pub focus: bool,
    /// The placements file can't be read, so nothing can change until it's fixed.
    pub problem: Option<String>,
    /// The sign-in page, coming back to the skill.
    pub signin: String,
}

/// What the page around the switches needs to know.
pub(crate) struct Ctx<'a> {
    pub back: Back,
    pub scope: &'a Scope,
    pub page: &'a Page,
    pub send: bool,
    pub projects: &'a [Slug],
    pub problem: Option<&'a str>,
}

/// Observed gap for a project skill that `placements.toml` wants Claude Code to have,
/// when Claude Code does not currently see it in the hub's project checkout.
struct ProjectClaudeGap {
    state: ClaudeLinkState,
    has_origin: bool,
}

fn block_note(name: &str, block: &ClaudeLinkBlock) -> String {
    match block {
        ClaudeLinkBlock::Tracked => {
            format!("Blocked: .claude/skills/{name} is tracked by git.")
        }
        ClaudeLinkBlock::Exists => {
            format!("Blocked: .claude/skills/{name} already exists.")
        }
        ClaudeLinkBlock::Unavailable(why) => format!("Blocked: {why}"),
    }
}

fn project_claude_gap(
    s: &AppState,
    snap: &Snapshot,
    skill: &Skill,
    placement: &Placement,
    origin_cache: &mut HashMap<Slug, bool>,
) -> Option<ProjectClaudeGap> {
    let SkillHome::Project(proj) = &skill.home else {
        return None;
    };
    if !placement.wants(HarnessKind::ClaudeCode) {
        return None;
    }
    let has_claude = snap
        .projects
        .iter()
        .find(|v| &v.project == proj)
        .is_some_and(|v| {
            v.harnesses.iter().any(|h| {
                h.kind == HarnessKind::ClaudeCode
                    && h.skills.iter().any(|n| n == skill.name.as_str())
            })
        });
    if has_claude {
        return None;
    }
    let root = &s.sources.projects.iter().find(|p| &p.name == proj)?.root;
    let state = project_claude_link_state(root, skill.name.as_str());
    let has_origin = *origin_cache
        .entry(proj.clone())
        .or_insert_with(|| has_origin_remote(root));
    Some(ProjectClaudeGap { state, has_origin })
}

fn claude_gap_note(name: &str, gap: &ProjectClaudeGap) -> String {
    match &gap.state {
        ClaudeLinkState::Linkable | ClaudeLinkState::Linked => {
            if gap.has_origin {
                "Not linked in .claude/skills yet — turn Claude on to link it.".to_owned()
            } else {
                "Not linked in .claude/skills yet (no git origin remote) — turn Claude on to link it here."
                    .to_owned()
            }
        }
        ClaudeLinkState::Blocked(block) => block_note(name, block),
    }
}

fn build_switches(
    solver: &mut Solver,
    skill: &Skill,
    placement: &Placement,
    claude_gap: Option<&ProjectClaudeGap>,
) -> Vec<Switch> {
    let mode = Mode::of(&skill.home, placement);
    let listed = solver.listed(mode);
    let wanted: BTreeSet<HarnessKind> = listed
        .iter()
        .copied()
        .filter(|&k| placement.wants(k))
        .collect();
    let now = solver.solve(&wanted, mode);
    listed
        .iter()
        .map(|&k| {
            let missing_project_claude = k == HarnessKind::ClaudeCode && claude_gap.is_some();
            let on = wanted.contains(&k) && !missing_project_claude;
            let (locked, note) = if on {
                let mut without = wanted.clone();
                without.remove(&k);
                let probe = solver.solve(&without, mode);
                let locked = probe.stuck_on.contains(&k).then(|| {
                    format!(
                        "Can't be turned off here: {}.",
                        solver.why_stuck(k, &probe, &without, mode)
                    )
                });
                (locked, None)
            } else if let Some(gap) = claude_gap.filter(|_| missing_project_claude) {
                (None, Some(claude_gap_note(skill.name.as_str(), gap)))
            } else {
                let note = now.stuck_on.contains(&k).then(|| {
                    format!(
                        "Still sees it here: {}.",
                        solver.why_stuck(k, &now, &wanted, mode)
                    )
                });
                (None, note)
            };
            Switch {
                id: k.id(),
                name: short(k),
                icon: crate::assets::agent_mark(k),
                on,
                locked,
                note,
            }
        })
        .collect()
}

fn place_for(
    solver: &mut Solver,
    skill: &Skill,
    placement: &Placement,
    claude_gap: Option<&ProjectClaudeGap>,
    ctx: &Ctx<'_>,
) -> SkillPlace {
    let switches = build_switches(solver, skill, placement, claude_gap);
    let on_count = switches.iter().filter(|s| s.on).count();
    let summary = if on_count == switches.len() {
        "On for every agent here".to_owned()
    } else if on_count == 0 {
        "Off for every agent here".to_owned()
    } else {
        format!("On for {on_count} of {} agents", switches.len())
    };
    let only = placement.only_projects.as_ref();
    let current = match &skill.home {
        SkillHome::Project(p) => Some(p.to_string()),
        _ => ctx.scope.project().map(ToString::to_string),
    };
    let key = format!("{}/{}", skill.home.key(), skill.name);
    let move_back = match ctx.back {
        Back::Page => "/skills?scope=global".to_owned(),
        Back::List => format!("/skills?scope={}", ctx.page.scope),
    };
    SkillPlace {
        name: skill.name.to_string(),
        key,
        action: format!("/skills/{}/{}", skill.home.key(), skill.name),
        dom: format!("{}--{}", skill.home.key(), skill.name),
        all_on: on_count == switches.len(),
        summary,
        switches,
        use_mode: match (&skill.home, only) {
            (SkillHome::Project(_), _) => "project",
            (_, Some(_)) => "only",
            (_, None) => "global",
        },
        current,
        projects: ctx
            .projects
            .iter()
            .map(|p| ProjectPick {
                name: p.to_string(),
                checked: only.is_some_and(|o| o.contains(p)),
            })
            .collect(),
        badge: only.map(|o| match o.len() {
            0 => "No projects".to_owned(),
            1 => "1 project".to_owned(),
            n => format!("{n} projects"),
        }),
        back: ctx.back.as_str(),
        move_back,
        scope: ctx.page.scope.clone(),
        access: if ctx.problem.is_some() {
            Access::Read
        } else if ctx.page.signed_in {
            Access::Change
        } else if ctx.page.can_sign_in {
            Access::SignIn
        } else {
            Access::Read
        },
        send: ctx.send,
        focus: false,
        problem: ctx.problem.map(ToOwned::to_owned),
        signin: crate::auth::signin_href(&format!("/skills/{}/{}", skill.home.key(), skill.name)),
    }
}

/// Why the switches are off, when the snapshot's placements file can't be read. Pages
/// read placements from the snapshot; only a change reads the file again (under the git
/// lock, in [`change::rewrite_placements`]).
fn placements_problem(snap: &Snapshot) -> Option<String> {
    snap.catalog
        .placements_error
        .as_ref()
        .map(|e| format!("Switches are off until {PLACEMENTS_FILE} is fixed: {e}."))
}

fn send_on_save(s: &AppState) -> bool {
    s.writer.is_some()
}

fn registered(s: &AppState) -> Vec<Slug> {
    s.sources.projects.iter().map(|p| p.name.clone()).collect()
}

impl SkillPlace {
    #[must_use]
    pub fn can_change(&self) -> bool {
        self.access == Access::Change
    }

    #[must_use]
    pub fn can_sign_in(&self) -> bool {
        self.access == Access::SignIn
    }
}

/// The switches for every skill in the store, for the Skills list.
pub struct ListPlace {
    rows: HashMap<String, SkillPlace>,
    /// Rows (`<home>/<name>`) whose drawers are drawn now even while closed: the ones a
    /// page script is about to show again (`crate::fragments`).
    eager: HashSet<String>,
}

impl ListPlace {
    /// The switches for a row, found by the row's link (`/skills/<home>/<name>`).
    #[must_use]
    pub fn row(&self, href: Option<&str>) -> Option<&SkillPlace> {
        self.rows.get(href?)
    }

    /// Whether the row should open: it is the one just changed.
    #[must_use]
    pub fn is_open(&self, href: Option<&str>) -> bool {
        self.row(href).is_some_and(|p| p.focus)
    }

    /// Whether a row's drawer waits until it is opened (decision "Immutable static assets,
    /// BREACH-gated compression, SVG sprites, lazy drawers, and POST fragment settles"): a
    /// closed row of a skill in Mixtape carries only its summary and a link to the skill's
    /// page, and the page script fetches the drawer when it opens. The row named by
    /// `?open=` is drawn whole, as is any row asked for eagerly.
    #[must_use]
    pub fn lazy(&self, r: &views::SkillRow) -> bool {
        r.href.is_some()
            && !r.home.is_empty()
            && !self.is_open(r.href.as_deref())
            && !self.eager.contains(&r.key())
    }

    /// Draws these rows' drawers now (keys `<home>/<name>`).
    #[must_use]
    pub fn with_eager(mut self, keys: impl IntoIterator<Item = String>) -> Self {
        self.eager.extend(keys);
        self
    }
}

/// Builds the list's switches. `open` is `<home>/<name>` of the row just changed.
pub(crate) fn list(
    s: &AppState,
    snap: &Snapshot,
    scope: &Scope,
    page: &Page,
    open: &str,
) -> ListPlace {
    let placements = &snap.catalog.placements;
    let problem = placements_problem(snap);
    let projects = registered(s);
    let ctx = Ctx {
        back: Back::List,
        scope,
        page,
        send: send_on_save(s),
        projects: &projects,
        problem: problem.as_deref(),
    };
    let mut solver = Solver::new(snap);
    let mut origin_cache = HashMap::new();
    let rows = snap
        .catalog
        .skills
        .iter()
        .map(|skill| {
            let placement = placements.of(&skill.home, &skill.name);
            let claude_gap = project_claude_gap(s, snap, skill, placement, &mut origin_cache);
            let mut place = place_for(&mut solver, skill, placement, claude_gap.as_ref(), &ctx);
            place.focus = !open.is_empty() && place.action == format!("/skills/{open}");
            (place.action.clone(), place)
        })
        .collect();
    ListPlace {
        rows,
        eager: HashSet::new(),
    }
}

/// The list's switches for one skill alone, for its drawer opened later.
pub(crate) fn list_one(
    s: &AppState,
    snap: &Snapshot,
    skill: &Skill,
    scope: &Scope,
    page: &Page,
) -> ListPlace {
    let problem = placements_problem(snap);
    let projects = registered(s);
    let ctx = Ctx {
        back: Back::List,
        scope,
        page,
        send: send_on_save(s),
        projects: &projects,
        problem: problem.as_deref(),
    };
    let mut solver = Solver::new(snap);
    let mut origin_cache = HashMap::new();
    let placement = snap.catalog.placements.of(&skill.home, &skill.name);
    let claude_gap = project_claude_gap(s, snap, skill, placement, &mut origin_cache);
    let place = place_for(&mut solver, skill, placement, claude_gap.as_ref(), &ctx);
    let key = format!("{}/{}", skill.home.key(), skill.name);
    ListPlace {
        rows: HashMap::from([(place.action.clone(), place)]),
        eager: HashSet::from([key]),
    }
}

/// The switches on a skill's own page.
pub(crate) fn detail(
    s: &AppState,
    snap: &Snapshot,
    skill: &Skill,
    scope: &Scope,
    page: &Page,
) -> SkillPlace {
    let placements = &snap.catalog.placements;
    let problem = placements_problem(snap);
    let projects = registered(s);
    let ctx = Ctx {
        back: Back::Page,
        scope,
        page,
        send: send_on_save(s),
        projects: &projects,
        problem: problem.as_deref(),
    };
    let mut solver = Solver::new(snap);
    let mut origin_cache = HashMap::new();
    let placement = placements.of(&skill.home, &skill.name);
    let claude_gap = project_claude_gap(s, snap, skill, placement, &mut origin_cache);
    place_for(&mut solver, skill, placement, claude_gap.as_ref(), &ctx)
}

/// Where this machine's agents differ from the switches, in words ("missing for Pi and
/// Codex", "Grok still has it"). Empty until this machine has applied everything the owner
/// saved (`delivered`), and empty when the hub machine itself does not receive this skill
/// (`!hub_receives`: skipped via `requires` or excluded via `machines-off`).
#[must_use]
pub fn machine_differs(
    switches: &[Switch],
    agents: &[views::AgentState],
    delivered: bool,
    hub_receives: bool,
) -> Vec<String> {
    if !delivered || !hub_receives {
        return Vec::new();
    }
    let mut missing = Vec::new();
    let mut extra = Vec::new();
    for sw in switches {
        let Some(a) = agents.iter().find(|a| a.name == sw.name) else {
            continue;
        };
        match (sw.on, a.class) {
            (true, "warn") => missing.push(a.name),
            (false, "ok") => extra.push(a.name),
            _ => {}
        }
    }
    let and = |names: &[&str]| match names {
        [one] => (*one).to_owned(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
        [] => String::new(),
    };
    let mut out = Vec::new();
    if !missing.is_empty() {
        out.push(format!("missing for {}", and(&missing)));
    }
    match extra.as_slice() {
        [] => {}
        [one] => out.push(format!("{one} still has it")),
        many => out.push(format!("{} still have it", and(many))),
    }
    out
}

/// The flash line after a change, from the redirect's own validated parameters (never
/// free text from the address).
#[must_use]
pub fn did_text(turned: &str, agent: &str, used: &str) -> Option<String> {
    match (turned, used) {
        ("on" | "off", _) => {
            let who = if agent == "all" {
                "every agent".to_owned()
            } else {
                let k: HarnessKind = agent.parse().ok().filter(|k: &HarnessKind| !k.is_host())?;
                short(k).to_owned()
            };
            Some(format!("Turned {turned} for {who}"))
        }
        (_, "global") => Some("Now used globally".to_owned()),
        (_, "only") => Some("Now used only in the projects you chose".to_owned()),
        (_, "project") => Some("Moved into the project".to_owned()),
        _ => None,
    }
}

// ---------------------------------------------------------------- pages

/// A step between a form and its change: why a change was refused.
#[derive(Template)]
#[template(path = "skill_place_step.html")]
struct StepPage {
    page: Page,
    refused: String,
    back_href: String,
}

fn find<'a>(snap: &'a Snapshot, home: &str, name: &str) -> Option<&'a Skill> {
    snap.catalog
        .skills
        .iter()
        .find(|s| s.home.key() == home && s.name.as_str() == name)
}

/// Where to go after a change: the skill's page, or the list (keeping the row open when
/// a switch inside its drawer was used). Built only from validated values.
fn next_href(
    back: Back,
    home: &SkillHome,
    name: &Slug,
    scope: &views::ViewScope,
    did: &str,
    keep_open: bool,
) -> String {
    let scope_key = scope.key();
    match back {
        Back::Page => format!("/skills/{}/{name}?scope={scope_key}&{did}", home.key()),
        Back::List if keep_open => {
            format!("/skills?scope={scope_key}&open={}/{name}&{did}", home.key())
        }
        Back::List => format!("/skills?scope={scope_key}&{did}"),
    }
}

fn back_href(back: Back, skill: &Skill, scope: &views::ViewScope) -> String {
    let scope_key = scope.key();
    match back {
        Back::Page => format!(
            "/skills/{}/{}?scope={scope_key}",
            skill.home.key(),
            skill.name
        ),
        Back::List => format!(
            "/skills?scope={scope_key}&open={}/{}",
            skill.home.key(),
            skill.name
        ),
    }
}

async fn step(
    s: &AppState,
    headers: &HeaderMap,
    status: StatusCode,
    title: String,
    refused: String,
    back_href: String,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let page = s.page(headers, "/skills", title, &snap, &Scope::Global, false);
    Ok((
        status,
        Html(
            StepPage {
                page,
                refused,
                back_href,
            }
            .render()?,
        ),
    )
        .into_response())
}

async fn finish(
    s: &AppState,
    headers: &HeaderMap,
    result: Result<Outcome, ChangeError>,
    next: &str,
    back: String,
) -> Result<Response, AppError> {
    match result {
        Ok(outcome) => Ok(change::respond(s, headers, &outcome, next).await),
        // The page script shows a refusal in place; a page here would make it post again.
        Err(e @ (ChangeError::Forbidden | ChangeError::ReadOnly)) => Ok(e.into_response(headers)),
        Err(e @ ChangeError::Refused(_)) if wants_json(headers) => Ok(e.into_response(headers)),
        Err(ChangeError::Refused(msg)) => {
            step(
                s,
                headers,
                StatusCode::CONFLICT,
                "Nothing changed".to_owned(),
                msg,
                back,
            )
            .await
        }
    }
}

#[derive(Deserialize)]
pub struct AgentsForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    agent: String,
    #[serde(default)]
    on: String,
    #[serde(default)]
    back: String,
    #[serde(default)]
    scope: String,
}

fn bad(msg: &str) -> AppError {
    AppError::Bad(msg.to_owned())
}

/// `POST /skills/{home}/{name}/agents`: one agent's switch (`agent=<id>`) or the switch
/// for every agent (`agent=all`), `on=1` or `on=0`.
pub(crate) async fn post_agents(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
    Owner { body: Form(f), .. }: Owner<Form<AgentsForm>>,
) -> Response {
    agents(&s, &headers, &home, &name, f)
        .await
        .unwrap_or_else(|e| change::form_error(&headers, e))
}

async fn agents(
    s: &AppState,
    headers: &HeaderMap,
    home: &str,
    name: &str,
    f: AgentsForm,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let skill = find(&snap, home, name).ok_or(AppError::NotFound)?;
    let agent = match f.agent.as_str() {
        "all" => None,
        id => Some(
            id.parse::<HarnessKind>()
                .ok()
                .filter(|k| !k.is_host())
                .ok_or_else(|| bad("That isn't an agent Mixtape knows. Nothing changed."))?,
        ),
    };
    let on = match f.on.as_str() {
        "1" => true,
        "0" => false,
        _ => return Err(bad("Say on or off. Nothing changed.")),
    };
    let scope = views::resolve_view_scope(&snap, &f.scope);
    let back = Back::parse(&f.back);
    let back_to = back_href(back, skill, &scope);

    let did = format!(
        "turned={}&agent={}",
        if on { "on" } else { "off" },
        agent.map_or("all", HarnessKind::id)
    );
    let next = next_href(
        back,
        &skill.home,
        &skill.name,
        &scope,
        &did,
        agent.is_some(),
    );
    let result = set_agents_with_local(
        s,
        Actor::Owner {
            headers,
            csrf: &f.csrf,
        },
        vec![(skill.home.clone(), skill.name.clone())],
        agent,
        on,
    )
    .await;
    match result {
        Ok((Outcome::Unchanged, true)) => Ok(change::respond_local(s, headers, &next).await),
        Ok((outcome, _)) => finish(s, headers, Ok(outcome), &next, back_to).await,
        Err(err) => finish(s, headers, Err(err), &next, back_to).await,
    }
}

/// Where "Use in…" puts a skill.
enum UseChoice {
    /// Moved into this project's `.agents/skills`.
    Project(Slug),
    /// Global, in the home folders.
    Global,
    /// One global copy, linked into these projects only.
    Only(BTreeSet<Slug>),
}

impl UseChoice {
    const fn word(&self) -> &'static str {
        match self {
            Self::Project(_) => "project",
            Self::Global => "global",
            Self::Only(_) => "only",
        }
    }
}

/// Carries out a "Use in…" choice. Returns the outcome and the skill's home afterwards.
async fn change_use(
    s: &AppState,
    headers: &HeaderMap,
    csrf: &str,
    from: SkillHome,
    name: Slug,
    choice: UseChoice,
) -> (Result<Outcome, ChangeError>, SkillHome) {
    let in_project = matches!(from, SkillHome::Project(_));
    match choice {
        UseChoice::Project(p) => {
            let to = SkillHome::Project(p);
            if from == to {
                return (Ok(Outcome::Unchanged), to);
            }
            let result =
                skill_ops::move_skills(s, headers, csrf, vec![(from, name)], to.clone()).await;
            (result, to)
        }
        UseChoice::Global if in_project => {
            let to = SkillHome::Private;
            let result =
                skill_ops::move_skills(s, headers, csrf, vec![(from, name)], to.clone()).await;
            (result, to)
        }
        UseChoice::Global => {
            let result = set_use(s, Actor::Owner { headers, csrf }, from.clone(), name, None).await;
            (result, from)
        }
        UseChoice::Only(chosen) if in_project => {
            // A project's skill becomes a global one used only in `chosen`, in one change.
            let to = SkillHome::Private;
            let result =
                skill_ops::move_to_global_only_in(s, headers, csrf, from, name, chosen).await;
            (result, to)
        }
        UseChoice::Only(chosen) => {
            let result = set_use(
                s,
                Actor::Owner { headers, csrf },
                from.clone(),
                name,
                Some(chosen),
            )
            .await;
            (result, from)
        }
    }
}

/// `POST /skills/{home}/{name}/use`: `use=project` (with `project`), `use=global`, or
/// `use=only` (with one `projects` field per project).
pub(crate) async fn post_use(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
    Owner {
        body: Form(fields), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Response {
    use_in(&s, &headers, &home, &name, &fields)
        .await
        .unwrap_or_else(|e| change::form_error(&headers, e))
}

async fn use_in(
    s: &AppState,
    headers: &HeaderMap,
    home: &str,
    name: &str,
    fields: &[(String, String)],
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let skill = find(&snap, home, name).ok_or(AppError::NotFound)?;
    let field = |key: &str| {
        fields
            .iter()
            .find(|(k, _)| k == key)
            .map_or("", |(_, v)| v.as_str())
    };
    let projects = registered(s);
    let project = |value: &str| -> Result<Slug, AppError> {
        projects
            .iter()
            .find(|p| p.as_str() == value)
            .cloned()
            .ok_or_else(|| bad("That isn't a project Mixtape knows. Nothing changed."))
    };
    let choice = match field("use") {
        "project" => UseChoice::Project(project(field("project"))?),
        "global" => UseChoice::Global,
        "only" => {
            let chosen = fields
                .iter()
                .filter(|(k, _)| k == "projects")
                .map(|(_, v)| project(v))
                .collect::<Result<BTreeSet<Slug>, AppError>>()?;
            if chosen.is_empty() {
                return Err(bad("Pick at least one project. Nothing changed."));
            }
            UseChoice::Only(chosen)
        }
        _ => return Err(bad("Choose where to use it. Nothing changed.")),
    };
    let scope = views::resolve_view_scope(&snap, field("scope"));
    let back = Back::parse(field("back"));
    let back_to = back_href(back, skill, &scope);
    // After moving into a project, the list shows that project.
    let to_scope = match &choice {
        UseChoice::Project(p) => views::ViewScope::Project(p.clone()),
        _ => scope,
    };
    let used = format!("used={}", choice.word());
    let (result, to_home) = change_use(
        s,
        headers,
        field("csrf"),
        skill.home.clone(),
        skill.name.clone(),
        choice,
    )
    .await;
    let next = next_href(back, &to_home, &skill.name, &to_scope, &used, true);
    finish(s, headers, result, &next, back_to).await
}

#[derive(Deserialize)]
pub struct MachinesForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    machine: String,
    #[serde(default)]
    mode: String,
    #[serde(default)]
    reset: String,
    #[serde(default)]
    scope: String,
}

/// `POST /skills/{home}/{name}/machines`: toggles one machine (`machine=<name>`,
/// `mode=auto|on|off`) or resets all machine overrides (`reset=1`).
pub(crate) async fn post_machines(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
    Owner { body: Form(f), .. }: Owner<Form<MachinesForm>>,
) -> Response {
    machines(&s, &headers, &home, &name, f)
        .await
        .unwrap_or_else(|e| change::form_error(&headers, e))
}

async fn machines(
    s: &AppState,
    headers: &HeaderMap,
    home: &str,
    name: &str,
    f: MachinesForm,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let skill = find(&snap, home, name).ok_or(AppError::NotFound)?;
    let scope = views::resolve_view_scope(&snap, &f.scope);
    let back_to = back_href(Back::Page, skill, &scope);
    let next = format!(
        "/skills/{}/{}?scope={}&open=machines#machines",
        skill.home.key(),
        skill.name,
        scope.key()
    );
    let actor = Actor::Owner {
        headers,
        csrf: &f.csrf,
    };
    let result = if f.reset == "1" || f.reset.eq_ignore_ascii_case("true") {
        reset_machines(s, actor, skill.home.clone(), skill.name.clone()).await
    } else {
        let mode = MachineMode::from_id(&f.mode)
            .ok_or_else(|| bad("Say auto, on, or off. Nothing changed."))?;
        let machine = validate_machine_name(&f.machine).map_err(bad)?.to_owned();
        set_machine(
            s,
            actor,
            skill.home.clone(),
            skill.name.clone(),
            machine,
            mode,
        )
        .await
    };
    finish(s, headers, result, &next, back_to).await
}

change::csrf_field!(AgentsForm);
change::csrf_field!(MachinesForm);

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn messages_read_as_english() {
        let one = vec![(SkillHome::Private, Slug::new("pdf-tools").unwrap())];
        assert_eq!(
            agents_message(&one, Some(HarnessKind::Codex), false),
            "Turn pdf-tools off for Codex in Mixtape"
        );
        let two = vec![one[0].clone(), (SkillHome::Public, Slug::new("x").unwrap())];
        assert_eq!(
            agents_message(&two, None, true),
            "Turn 2 skills on for every agent in Mixtape"
        );
    }

    #[test]
    fn flash_text_comes_only_from_known_values() {
        assert_eq!(
            did_text("off", "codex", "").as_deref(),
            Some("Turned off for Codex")
        );
        assert_eq!(
            did_text("on", "all", "").as_deref(),
            Some("Turned on for every agent")
        );
        assert_eq!(did_text("off", "<script>", ""), None);
        assert_eq!(did_text("off", "t3", ""), None);
        assert_eq!(did_text("maybe", "codex", ""), None);
        assert_eq!(
            did_text("", "", "global").as_deref(),
            Some("Now used globally")
        );
    }

    fn snap_with(kinds: &[HarnessKind]) -> Snapshot {
        use mixtape_core::distribution::HarnessView;
        Snapshot {
            delivered: false,
            catalog: std::sync::Arc::default(),
            harnesses: kinds
                .iter()
                .map(|&kind| HarnessView {
                    kind,
                    present: true,
                    skill_dirs: Vec::new(),
                    instructions: Vec::new(),
                    hook_config: None,
                    hooks: Vec::new(),
                })
                .collect(),
            projects: Vec::new(),
            library: crate::library::Index::default(),
            outside: mixtape_fs::outside::Outside::default(),
            dismissed_flags: BTreeSet::new(),
        }
    }

    #[test]
    fn a_page_of_default_skills_solves_once_per_wanted_set() {
        let snap = snap_with(&HarnessKind::agents().collect::<Vec<_>>());
        let mut solver = Solver::new(&snap);
        let listed = solver.listed(Mode::Home);
        let all: BTreeSet<HarnessKind> = listed.iter().copied().collect();
        for _ in 0..100 {
            solver.solve(&all, Mode::Home);
            for k in &listed {
                let mut w = all.clone();
                w.remove(k);
                solver.solve(&w, Mode::Home);
            }
        }
        assert_eq!(solver.solved.len(), 1 + listed.len());
    }

    #[test]
    fn an_agent_sharing_a_folder_without_a_setting_is_locked_with_the_reason() {
        use HarnessKind::{Codex, Grok};
        let snap = snap_with(&[Codex, Grok]);
        let mut solver = Solver::new(&snap);
        let wanted = BTreeSet::from([Codex]);
        let probe = solver.solve(&wanted, Mode::ProjectOwn);
        assert!(probe.stuck_on.contains(&Grok));
        assert_eq!(
            solver.why_stuck(Grok, &probe, &wanted, Mode::ProjectOwn),
            "Grok reads the same folder as Codex and has no setting for this"
        );
    }
}
