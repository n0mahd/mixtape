//! One project checkout on this machine (decision 0027): links for the project's own
//! skills and for global skills used only in some projects, in the folders agents read
//! inside the repo; Mixtape's block in `.git/info/exclude`, so the owner's `git status`
//! stays clean; and Claude Code's memory folder for the repo, linked into the owner's
//! knowledge checkout. Mixtape never writes a path git tracks, and in a checkout removes
//! only links its block lists.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io;
use std::path::{Component, Path, PathBuf};

use mixtape_core::catalog::placement::{InstructionBridgeKind, bridge_for_project_instruction};
use mixtape_core::catalog::{MachineMode, SkillHome};
use mixtape_core::distribution::{ProblemKind, ReportedProblem};
use mixtape_core::kernel::{HarnessKind, Slug};
use mixtape_core::release::remote_key;
use mixtape_fs::instruction_links::{
    BRIDGE_EXCLUDE_END, BRIDGE_EXCLUDE_START, is_known_bridge_symlink,
    is_mixtape_instruction_bridge_content, render_claude_import_bridge,
};
use mixtape_fs::library::read_tree;
use mixtape_harness::Layout;
use mixtape_harness::placement::Reach;
use mixtape_harness::skills::{SkillConflict, SkillOp};

use crate::checkout::{self, Checkout};
use crate::desired::{self, Desired};
use crate::place::{self, Placer};
use crate::plan::{self, Action, Digests, MemoryStore, Plan};
use crate::{display, tree};

/// The project's own skills folder: it holds the skills themselves.
pub(crate) const OWN: &str = ".agents/skills";

/// Where one checkout's skills go.
pub(crate) struct Placed {
    pub placed: place::Placed,
    /// What couldn't be placed, with its kind.
    pub conflicts: Vec<ReportedProblem>,
}

/// Folders inside the repo that show `name` to their readers whatever Mixtape does: the
/// project's own `.agents/skills`, and any agent folder where git tracks an entry of that
/// name (a committed link or copy Mixtape must not touch).
fn holders(harnesses: &[&'static Layout], co: &Checkout, name: &str) -> Vec<&'static str> {
    let mut own = vec![OWN];
    let Ok(tracked) = &co.tracked else {
        return own;
    };
    for dir in harnesses.iter().flat_map(|l| l.project_skill_dirs) {
        if !own.contains(dir) && tracked.covers(&format!("{dir}/{name}")) {
            own.push(dir);
        }
    }
    own
}

/// Where the project's own skills and the global skills it uses go in `co`.
pub(crate) fn place(harnesses: &[&'static Layout], desired: &Desired, co: &Checkout) -> Placed {
    let mut placer = Placer::new(harnesses, Reach::Project, &co.root);
    let mut skipped = Vec::new();
    let own_skills = desired::skills_in(&co.root.join(OWN), &co.root, &mut skipped);
    let mut conflicts = skipped;
    let home = SkillHome::Project(co.project.clone());
    for (name, source) in &own_skills {
        let (machine_off, off) = Slug::new(name.as_str()).map_or_else(
            |_| (false, BTreeSet::new()),
            |s| {
                let placement = desired.placements.of(&home, &s);
                if !desired.machine.is_empty()
                    && placement.machine_mode(&desired.machine) == MachineMode::Off
                {
                    (true, HarnessKind::agents().collect())
                } else {
                    (false, placement.off.clone())
                }
            },
        );
        let own = holders(harnesses, co, name);
        if machine_off {
            placer.add_best_effort(name, source, &off, &own);
        } else {
            placer.add(name, source, &off, &own);
        }
    }
    for (name, source) in &desired.skills {
        let placement = desired.placement(name);
        if !placement.linked_into(&co.project) {
            continue;
        }
        if own_skills.contains_key(name) {
            conflicts.push(ReportedProblem {
                kind: ProblemKind::SkillShadowed {
                    name: name.clone(),
                    project: co.project.to_string(),
                },
                text: format!(
                    "{} has its own skill {name}, so the global skill of that name isn't linked there",
                    co.root.display()
                ),
            });
            continue;
        }
        placer.add(name, source, &placement.off, &[]);
    }
    Placed {
        placed: placer.placed,
        conflicts,
    }
}

/// `target` as seen from `dir` (`../../.agents/skills/x`), for links that must keep
/// working wherever the checkout is moved or cloned.
fn relative(dir: &Path, target: &Path) -> PathBuf {
    let from: Vec<Component> = dir.components().collect();
    let to: Vec<Component> = target.components().collect();
    let common = from.iter().zip(&to).take_while(|(a, b)| a == b).count();
    let mut out = PathBuf::new();
    for _ in common..from.len() {
        out.push("..");
    }
    for c in &to[common..] {
        out.push(c);
    }
    out
}

/// One folder inside a checkout, for turning link operations into actions there.
struct Rel<'a> {
    co: &'a Checkout,
    tracked: &'a checkout::Tracked,
    listed: &'a BTreeSet<String>,
    folder: &'a str,
    dir: &'a Path,
}

impl Rel<'_> {
    /// Targets inside the checkout become relative, so links survive a move or clone.
    fn target(&self, t: PathBuf) -> PathBuf {
        if t.starts_with(&self.co.root) {
            relative(self.dir, &t)
        } else {
            t
        }
    }

    /// The action for `op`, None to skip it, or the name when git tracks its path. Only
    /// links Mixtape listed in its exclude block are ever removed.
    fn action(&self, op: SkillOp) -> Result<Option<Action>, String> {
        let tracked = |name: &str| self.tracked.covers(&format!("{}/{name}", self.folder));
        let (name, action) = match op {
            SkillOp::RemoveLink { name, target } => {
                let listed = self.listed.contains(&format!("{}/{name}", self.folder));
                return Ok((listed && !tracked(&name)).then(|| Action::RemoveLink {
                    path: self.dir.join(&name),
                    target,
                }));
            }
            SkillOp::CreateLink { name, target } => {
                let action = Action::CreateLink {
                    path: self.dir.join(&name),
                    target: self.target(target),
                };
                (name, action)
            }
            SkillOp::ReplaceLink { name, from, to } => {
                let action = Action::ReplaceLink {
                    path: self.dir.join(&name),
                    from,
                    to: self.target(to),
                };
                (name, action)
            }
            SkillOp::AdoptDir {
                name,
                target,
                digest,
            } => {
                let action = Action::AdoptDir {
                    path: self.dir.join(&name),
                    target: self.target(target),
                    digest,
                    // Planned only for an exact copy (same files, bytes and execute bits).
                    keep: false,
                };
                (name, action)
            }
        };
        if tracked(&name) {
            Err(name)
        } else {
            Ok(Some(action))
        }
    }
}

fn conflict_name(c: &SkillConflict) -> &str {
    match c {
        SkillConflict::NotALink { name }
        | SkillConflict::ForeignLink { name, .. }
        | SkillConflict::SourceOutsideRoots { name, .. } => name,
    }
}

/// Plans `co`'s links and its exclude block. `switch_files` are the files inside it that
/// Mixtape switches skills off in (they go in the block too).
pub(crate) fn links(
    plan: &mut Plan,
    home: &Path,
    managed: &[PathBuf],
    co: &Checkout,
    placed: &Placed,
    switch_files: &BTreeSet<String>,
    digests: &mut Digests,
) {
    let shown = display(home, &co.root);
    plan.conflicts
        .extend(placed.conflicts.iter().map(|p| p.text.clone()));
    plan.typed.extend(placed.conflicts.iter().cloned());
    plan.conflicts
        .extend(placed.placed.stuck.iter().map(|s| format!("{shown}: {s}")));
    let tracked = match &co.tracked {
        Ok(t) => t,
        Err(e) => {
            plan.conflicts.push(format!("{shown} was left alone: {e}"));
            return;
        }
    };
    let (exclude, was) = match checkout::read_exclude(&co.root) {
        Ok(Some(text)) => (text.clone(), Some(text.into_bytes())),
        Ok(None) => (String::new(), None),
        Err(e) => {
            plan.conflicts.push(format!("{shown} was left alone: {e}"));
            return;
        }
    };
    let listed = checkout::listed(&exclude);
    let skill_dirs: BTreeSet<&str> = mixtape_harness::layouts()
        .iter()
        .flat_map(|l| l.project_skill_dirs.iter().copied())
        .collect();
    let mut folders: Vec<(String, BTreeMap<String, PathBuf>)> = placed
        .placed
        .folders
        .iter()
        .map(|(f, m)| ((*f).to_owned(), m.clone()))
        .collect();
    // A folder no skill goes in any more still loses the links Mixtape listed there.
    for rel in &listed {
        if let Some((folder, _)) = rel.rsplit_once('/')
            && skill_dirs.contains(folder)
            && !folders.iter().any(|(f, _)| f == folder)
        {
            folders.push((folder.to_owned(), BTreeMap::new()));
        }
    }

    let mut keep: BTreeSet<String> = switch_files.clone();
    let mut actions = Vec::new();
    for (folder, wanted) in &folders {
        let dir = co.root.join(folder);
        let mut roots = managed.to_vec();
        if folder != OWN {
            roots.push(co.root.join(OWN));
        }
        let Some(planned) = plan::folder_plan(plan, home, &dir, wanted, &roots, digests, "skill")
        else {
            continue;
        };
        let dir_shown = display(home, &dir);
        let mut refused = BTreeSet::new();
        for c in planned.conflicts {
            refused.insert(conflict_name(&c).to_owned());
            plan.conflicts
                .push(plan::link_conflict(home, &dir_shown, "skill", c));
        }
        let rel = Rel {
            co,
            tracked,
            listed: &listed,
            folder,
            dir: &dir,
        };
        for op in planned.ops {
            match rel.action(op) {
                Ok(Some(action)) => actions.push(action),
                Ok(None) => {}
                Err(name) => {
                    plan.conflicts.push(format!(
                        "{dir_shown}/{name} is tracked by git, so Mixtape left it alone"
                    ));
                    refused.insert(name);
                }
            }
        }
        for name in wanted.keys().filter(|n| !refused.contains(*n)) {
            keep.insert(format!("{folder}/{name}"));
        }
    }
    // The block first, so a new link never shows in `git status`. Entries are only ever
    // added: the hub keeps its own there, and a line for a link that is gone is harmless.
    if let Some(text) = checkout::with_paths(&exclude, &keep) {
        let info = co.root.join(".git/info");
        plan.ensure_dir(&info);
        plan.actions.push(Action::WriteFile {
            path: info.join("exclude"),
            was,
            bytes: text.into_bytes(),
            why: "keep Mixtape's links out of git status",
            // Lines are only added to the owner's exclude file.
            keep: false,
            reformats: false,
            replaces: Vec::new(),
            detail: String::new(),
            mode: None,
        });
    }
    plan.actions.extend(actions);
}

/// Computes the deduplicated desired local instruction bridges for `project` from
/// `placements.instructions.project`. If two files claim the same output bridge filename
/// with conflicting targets, the first wins and a calm note is returned.
pub(crate) fn desired_instruction_bridges(
    desired: &Desired,
    project: &Slug,
) -> (Vec<InstructionBridgeKind>, Vec<String>) {
    let Some(files) = desired
        .placements
        .instructions
        .project
        .get(project.as_str())
    else {
        return (Vec::new(), Vec::new());
    };
    let mut by_output: BTreeMap<&'static str, InstructionBridgeKind> = BTreeMap::new();
    let mut notes = Vec::new();
    for (file, rule) in files {
        for &harness in &rule.bridge {
            let Some(bridge) = bridge_for_project_instruction(file, harness) else {
                continue;
            };
            let output = bridge.output_file();
            match by_output.get(output) {
                Some(existing) if *existing == bridge => {}
                Some(existing) => {
                    notes.push(format!(
                        "project {project}: skipped bridge {output} -> {} because {output} already bridges {}",
                        bridge.source_file(),
                        existing.source_file()
                    ));
                }
                None => {
                    by_output.insert(output, bridge);
                }
            }
        }
    }
    (by_output.into_values().collect(), notes)
}

fn read_bridge_exclude(root: &Path) -> Option<(BTreeSet<String>, bool)> {
    let dot_git = root.join(".git");
    let meta = fs::symlink_metadata(&dot_git).ok()?;
    let (common_dir, linked_worktree) = if meta.is_dir() {
        let worktrees = dot_git.join("worktrees");
        let has_wt = fs::read_dir(&worktrees).is_ok_and(|mut it| it.next().is_some());
        (dot_git, has_wt)
    } else if meta.is_file() {
        let text = fs::read_to_string(&dot_git).ok()?;
        let raw = text.trim().strip_prefix("gitdir:")?.trim();
        let git_dir = if Path::new(raw).is_absolute() {
            PathBuf::from(raw)
        } else {
            normalize(&root.join(raw))
        };
        let commondir = git_dir.join("commondir");
        let common = match fs::read_to_string(&commondir) {
            Ok(c) => {
                let c = c.trim();
                if Path::new(c).is_absolute() {
                    PathBuf::from(c)
                } else {
                    normalize(&git_dir.join(c))
                }
            }
            Err(_) => git_dir,
        };
        (common, true)
    } else {
        return None;
    };
    let exclude = fs::read_to_string(common_dir.join("info/exclude")).unwrap_or_default();
    let mut out = BTreeSet::new();
    let mut inside = false;
    for raw in exclude.lines() {
        let line = raw.trim_end();
        match line {
            BRIDGE_EXCLUDE_START => inside = true,
            BRIDGE_EXCLUDE_END => inside = false,
            l if inside => {
                if let Some(name) = l.strip_prefix('/')
                    && !name.is_empty()
                {
                    out.insert(name.to_owned());
                }
            }
            _ => {}
        }
    }
    Some((out, linked_worktree))
}

fn describe_bridge_short(b: &InstructionBridgeKind) -> String {
    match b {
        InstructionBridgeKind::Symlink { link_name, target } => format!("{link_name} -> {target}"),
        InstructionBridgeKind::ClaudeImport {
            file_name,
            import_target,
        } => format!("{file_name} (@{import_target})"),
    }
}

fn collect_stale_bridge_changes(
    root: &Path,
    tracked: &checkout::Tracked,
    currently_excluded: &BTreeSet<String>,
    active_names: &BTreeSet<String>,
    linked_worktree: bool,
    changes: &mut Vec<String>,
) {
    for stale in currently_excluded.difference(active_names) {
        if tracked.covers(stale) {
            if !linked_worktree {
                changes.push(format!("prune exclude /{stale}"));
            }
            continue;
        }
        let stale_path = root.join(stale);
        match fs::symlink_metadata(&stale_path) {
            Ok(meta) if meta.file_type().is_symlink() => {
                let is_ours =
                    fs::read_link(&stale_path).is_ok_and(|t| is_known_bridge_symlink(stale, &t));
                if is_ours {
                    changes.push(format!("remove {stale}"));
                } else if !linked_worktree {
                    changes.push(format!("prune exclude /{stale}"));
                }
            }
            Ok(meta) if meta.is_file() => {
                let is_ours = fs::read_to_string(&stale_path)
                    .is_ok_and(|t| is_mixtape_instruction_bridge_content(&t));
                if is_ours {
                    changes.push(format!("remove {stale}"));
                } else if !linked_worktree {
                    changes.push(format!("prune exclude /{stale}"));
                }
            }
            _ => {
                if !linked_worktree {
                    changes.push(format!("prune exclude /{stale}"));
                }
            }
        }
    }
}

/// Plans local git-excluded instruction bridges for `co` without writing on an idle pass
/// or turning skipped existing user/git-tracked files into `/machines` faults.
pub(crate) fn instruction_bridges(plan: &mut Plan, home: &Path, desired: &Desired, co: &Checkout) {
    let (bridges, notes) = desired_instruction_bridges(desired, &co.project);
    plan.standing_notes.extend(notes);
    let Some((currently_excluded, linked_worktree)) = read_bridge_exclude(&co.root) else {
        return;
    };
    if bridges.is_empty() && currently_excluded.is_empty() {
        return;
    }
    let Ok(tracked) = &co.tracked else {
        return;
    };
    let shown = display(home, &co.root);
    let mut active_names: BTreeSet<String> = BTreeSet::new();
    let mut changes: Vec<String> = Vec::new();

    for bridge in &bridges {
        let source_path = co.root.join(bridge.source_file());
        let source_ok = fs::symlink_metadata(&source_path)
            .is_ok_and(|m| !m.file_type().is_symlink() && m.is_file())
            && !fs::read_to_string(&source_path)
                .is_ok_and(|t| is_mixtape_instruction_bridge_content(&t));
        if !source_ok {
            continue;
        }
        let output = bridge.output_file();
        if tracked.covers(output) {
            plan.standing_notes.push(format!(
                "{shown}/{output} is tracked by git, so Mixtape skipped the local instruction bridge"
            ));
            continue;
        }
        let out_path = co.root.join(output);
        match fs::symlink_metadata(&out_path) {
            Err(e) if e.kind() == io::ErrorKind::NotFound => {
                changes.push(format!("create {}", describe_bridge_short(bridge)));
                active_names.insert(output.to_owned());
            }
            Err(_) => {}
            Ok(meta) if meta.file_type().is_symlink() => {
                let link_target = fs::read_link(&out_path).ok();
                let mixtape_owned = currently_excluded.contains(output)
                    && link_target
                        .as_deref()
                        .is_some_and(|t| is_known_bridge_symlink(output, t));
                if !mixtape_owned {
                    plan.standing_notes.push(format!(
                        "{shown}/{output} already exists, so Mixtape skipped the local instruction bridge"
                    ));
                    continue;
                }
                let matches = matches!(
                    (bridge, link_target.as_deref()),
                    (InstructionBridgeKind::Symlink { target, .. }, Some(cur))
                        if cur == Path::new(target)
                );
                if !matches {
                    changes.push(format!("update {}", describe_bridge_short(bridge)));
                }
                active_names.insert(output.to_owned());
            }
            Ok(meta) if meta.is_file() => {
                let text = fs::read_to_string(&out_path).ok();
                let Some(text) = text.filter(|t| is_mixtape_instruction_bridge_content(t)) else {
                    plan.standing_notes.push(format!(
                        "{shown}/{output} already exists, so Mixtape skipped the local instruction bridge"
                    ));
                    continue;
                };
                let matches = matches!(
                    bridge,
                    InstructionBridgeKind::ClaudeImport { import_target, .. }
                        if text == render_claude_import_bridge(import_target)
                );
                if !matches || !currently_excluded.contains(output) {
                    changes.push(format!("update {}", describe_bridge_short(bridge)));
                }
                active_names.insert(output.to_owned());
            }
            Ok(_) => {
                plan.standing_notes.push(format!(
                    "{shown}/{output} already exists, so Mixtape skipped the local instruction bridge"
                ));
            }
        }
    }

    collect_stale_bridge_changes(
        &co.root,
        tracked,
        &currently_excluded,
        &active_names,
        linked_worktree,
        &mut changes,
    );

    if !changes.is_empty() {
        plan.actions.push(Action::SyncInstructionBridges {
            project_root: co.root.clone(),
            desired: bridges,
            detail: changes.join("; "),
        });
    }
}

/// Resolves `.` and `..` without touching the filesystem.
fn normalize(path: &Path) -> PathBuf {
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

/// Makes Claude Code's memory folder for `co` a link to
/// `<store>/memory/projects/<project>/`, so new notes go straight to the owner's git
/// (decision 0008). A real folder becomes the link only when every note in it is already
/// there byte for byte (the hub's import put them there) and it holds nothing else.
pub(crate) fn memory(
    plan: &mut Plan,
    home: &Path,
    managed: &[PathBuf],
    co: &Checkout,
    store: &MemoryStore,
) {
    let store = match store {
        MemoryStore::None => return,
        MemoryStore::Unusable(why) => {
            if !plan.notes.contains(why) {
                plan.notes.push(why.clone());
            }
            return;
        }
        MemoryStore::At(store) => store,
    };
    let link = mixtape_harness::claude_project_memory(home, &co.root);
    let target = store.join("memory/projects").join(co.project.as_str());
    let shown = display(home, &link);
    let target_ok = fs::symlink_metadata(&target).is_ok_and(|m| m.is_dir());
    let parent = link.parent().unwrap_or(home);
    plan.look_for_leftovers(parent);
    match fs::symlink_metadata(&link) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => {
            if target_ok {
                plan.ensure_dir(parent);
                plan.actions.push(Action::CreateLink { path: link, target });
            }
        }
        Err(e) => plan.conflicts.push(format!("can't read {shown}: {e}")),
        Ok(m) if m.file_type().is_symlink() => {
            let Ok(raw) = fs::read_link(&link) else {
                plan.conflicts.push(format!("can't read {shown}"));
                return;
            };
            let at = normalize(&parent.join(raw));
            if at == normalize(&target) {
                return;
            }
            let ours = managed
                .iter()
                .chain([store])
                .any(|r| at.starts_with(normalize(r)));
            if !ours {
                plan.conflicts.push(format!(
                    "{shown} links to {}, which Mixtape doesn't manage, so it was left alone",
                    display(home, &at)
                ));
            } else if target_ok {
                plan.actions.push(Action::ReplaceLink {
                    path: link,
                    from: at,
                    to: target,
                });
            }
        }
        Ok(m) if m.is_dir() => adopt_notes(plan, &shown, link, target, target_ok),
        Ok(_) => plan
            .conflicts
            .push(format!("{shown} isn't a folder, so Mixtape left it alone")),
    }
}

fn adopt_notes(plan: &mut Plan, shown: &str, link: PathBuf, target: PathBuf, target_ok: bool) {
    let Some((tree, digest)) = tree::exact(&link) else {
        plan.conflicts.push(format!(
            "{shown} holds links or other things besides notes, so Mixtape left it alone"
        ));
        return;
    };
    let plain_note =
        |rel: &Path| rel.components().count() == 1 && rel.extension().is_some_and(|e| e == "md");
    if !tree.files.iter().all(|f| plain_note(&f.rel)) {
        plan.conflicts.push(format!(
            "{shown} holds files that aren't notes, so Mixtape left it alone"
        ));
        return;
    }
    let theirs: BTreeMap<PathBuf, (Vec<u8>, bool)> = target_ok
        .then(|| read_tree(&target).ok())
        .flatten()
        .map_or_else(BTreeMap::new, |t| {
            t.files
                .into_iter()
                .map(|f| (f.rel, (f.bytes, f.executable)))
                .collect()
        });
    let missing = tree
        .files
        .iter()
        .filter(|f| theirs.get(&f.rel).is_none_or(|(b, _)| *b != f.bytes))
        .count();
    // Every note's text is in the store; a different execute bit is all the link
    // wouldn't show, and then the folder is kept as it was too.
    let keep = tree
        .files
        .iter()
        .any(|f| theirs.get(&f.rel).is_some_and(|(_, x)| *x != f.executable));
    match missing {
        0 if target_ok => plan.actions.push(Action::AdoptDir {
            path: link,
            target,
            digest,
            keep,
        }),
        0 => {}
        n => {
            let text = if n == 1 {
                format!(
                    "1 note in {shown} isn't in Mixtape yet, so the folder stays; bring it in from the \
                     hub's Memory page"
                )
            } else {
                format!(
                    "{n} notes in {shown} aren't in Mixtape yet, so the folder stays; bring them in from \
                     the hub's Memory page"
                )
            };
            plan.typed.push(ReportedProblem {
                kind: ProblemKind::NotesToBringIn {
                    count: n,
                    folders: 1,
                },
                text: text.clone(),
            });
            plan.conflicts.push(text);
        }
    }
}

/// The owner's own checkout of the knowledge repo, for memory links: `memory_store` from
/// `client.toml` when set, else the first adopted folder inside such a checkout. It must
/// be a git checkout whose `origin` is the knowledge repo's remote, so new notes land in
/// a repo the owner's sync commits and pushes. Nothing inside `sources` (Mixtape's local
/// copies) ever qualifies: a copy is read-only and reset to the signed commit on every
/// pass.
#[must_use]
pub fn memory_store(
    explicit: Option<PathBuf>,
    adopted: &[PathBuf],
    (home, sources): (&Path, &Path),
    knowledge_remote: Option<&str>,
) -> MemoryStore {
    let Some(remote) = knowledge_remote else {
        return MemoryStore::None;
    };
    let key = remote_key(remote);
    let mixtape_own = |dir: &Path| {
        let real = |p: &Path| fs::canonicalize(p).unwrap_or_else(|_| normalize(p));
        real(dir).starts_with(real(sources))
    };
    let is_store = |dir: &Path| {
        !mixtape_own(dir) && checkout::origin(dir).is_some_and(|o| remote_key(&o) == key)
    };
    if let Some(dir) = explicit {
        if mixtape_own(&dir) {
            return MemoryStore::Unusable(format!(
                "memory_store {} in client.toml is inside Mixtape's read-only copies, so Claude \
                 Code's memory folders weren't linked; set it to your own checkout of the \
                 knowledge repo",
                display(home, &dir)
            ));
        }
        return if is_store(&dir) {
            MemoryStore::At(dir)
        } else {
            MemoryStore::Unusable(format!(
                "memory_store {} in client.toml isn't a checkout of the knowledge repo, so \
                 Claude Code's memory folders weren't linked",
                display(home, &dir)
            ))
        };
    }
    for root in adopted {
        let mut at = Some(root.as_path());
        while let Some(dir) = at {
            if dir == home || dir.parent().is_none() {
                break;
            }
            if is_store(dir) {
                return MemoryStore::At(dir.to_path_buf());
            }
            at = dir.parent();
        }
    }
    MemoryStore::Unusable(
        "Claude Code's memory folders weren't linked: set memory_store in client.toml to \
         your own checkout of the knowledge repo (Mixtape's local copy is read-only)"
            .to_owned(),
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn relative_links_climb_to_the_common_folder() {
        assert_eq!(
            relative(
                Path::new("/h/p/shop/.claude/skills"),
                Path::new("/h/p/shop/.agents/skills/x")
            ),
            PathBuf::from("../../.agents/skills/x")
        );
        assert_eq!(
            normalize(&Path::new("/h/p/shop/.claude/skills").join("../../.agents/skills/x")),
            PathBuf::from("/h/p/shop/.agents/skills/x")
        );
    }

    #[test]
    fn machine_off_on_project_skill_with_unswitchable_agents_emits_zero_stuck_faults() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().join("shop");
        let skill_dir = root.join(".agents/skills/stock");
        fs::create_dir_all(&skill_dir).unwrap();
        fs::write(
            skill_dir.join("SKILL.md"),
            "---\nname: stock\ndescription: Stock helper\n---\nBody\n",
        )
        .unwrap();

        let project = Slug::new("shop").unwrap();
        let mut placements = mixtape_core::catalog::Placements::default();
        let mut p = mixtape_core::catalog::Placement::default();
        p.set_machine_mode("workstation", MachineMode::Off).unwrap();
        placements.set(
            &SkillHome::Project(project.clone()),
            &Slug::new("stock").unwrap(),
            p,
        );

        let desired = Desired {
            machine: "workstation".to_owned(),
            placements,
            ..Desired::default()
        };
        let co = Checkout {
            project,
            root,
            tracked: Ok(checkout::Tracked::default()),
        };
        // Include link-based (ClaudeCode), project-switchable (Codex), and agents without
        // project-level switch files (Pi, OpenCode, Antigravity, Gemini, Copilot, Cursor,
        // Amp, Muse, Grok, Kiro).
        let all_layouts: Vec<&'static Layout> = mixtape_harness::layouts().iter().collect();
        let placed = place(&all_layouts, &desired, &co);

        assert!(
            placed.placed.stuck.is_empty(),
            "MachineMode::Off on a project skill must not emit stuck_on faults: {:?}",
            placed.placed.stuck
        );
        assert!(
            placed.conflicts.is_empty(),
            "unexpected conflicts: {:?}",
            placed.conflicts
        );
        // Link-based project agents (Claude Code, etc.) must NOT get a link created.
        assert!(
            placed
                .placed
                .folders
                .iter()
                .all(|(_, m)| !m.contains_key("stock")),
            "no project skill folder should link `stock`: {:?}",
            placed.placed.folders
        );
        // Switch-capable project agent (Codex) still switches it off cleanly.
        assert!(
            placed
                .placed
                .off
                .get(&HarnessKind::Codex)
                .is_some_and(|m| m.contains_key("stock")),
            "Codex should still switch off `stock` at project reach"
        );
    }
}
