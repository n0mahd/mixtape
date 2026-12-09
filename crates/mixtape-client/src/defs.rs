//! Slash commands and subagents in the home folders (decision "Slash commands and
//! cross-agent subagents"). Folders come from the skills' solver over each agent's command
//! or subagent folders; a folder in the store's format (Claude Code's) gets a link to the
//! store file, and any other format a link to the file `mixtape_harness::commands` renders
//! for it, which mxtp keeps in its own folder (`<sources>/rendered/`, read-only). Every
//! entry Mixtape makes in an agent's folder is therefore a link into its own folders, under
//! the same rules as skill links: only links into managed roots are created, repointed or
//! removed, and an own file is left alone unless it is the same bytes as what Mixtape
//! would link there.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use mixtape_core::catalog::DefKind;
use mixtape_harness::Layout;
use mixtape_harness::commands::{Format, Rendered, format_of, render};
use mixtape_harness::placement::Reach;

use crate::desired::Desired;
use crate::display;
use crate::place::Placer;
use crate::plan::{Action, Digests, Plan, link_dir, unlink_all};

/// Rendered files are at most this big (the store files are bounded at 256 KiB, and
/// rendering only drops keys).
const MAX_RENDERED: u64 = 1024 * 1024;

/// The folder under the first managed root (mxtp's copies) that holds rendered files,
/// as `<format>/<commands|agents>/<entry>`.
#[must_use]
pub fn rendered_root(own: &Path) -> PathBuf {
    own.join("rendered")
}

/// Entry name → the link's target, and the bytes Mixtape renders there (`None`: the store
/// file itself).
type Wanted = BTreeMap<String, (PathBuf, Option<Vec<u8>>)>;

const fn reach(kind: DefKind) -> Reach {
    match kind {
        DefKind::Command => Reach::Commands,
        DefKind::Agent => Reach::Agents,
    }
}

/// Plans every command and subagent link, the rendered files they point at, and the
/// removal of what no longer belongs.
pub(crate) fn plan_defs(
    plan: &mut Plan,
    home: &Path,
    harnesses: &[&'static Layout],
    desired: &Desired,
    managed: &[PathBuf],
    digests: &mut Digests,
) {
    let Some(own) = managed.first() else {
        return;
    };
    let root = rendered_root(own);
    let mut rendered: BTreeSet<PathBuf> = BTreeSet::new();
    for kind in DefKind::ALL {
        one_kind(
            plan,
            (home, &root),
            harnesses,
            desired,
            kind,
            managed,
            digests,
            &mut rendered,
        );
    }
    prune_rendered(plan, &root, &rendered);
}

#[expect(
    clippy::too_many_arguments,
    reason = "the plan's state, passed through"
)]
fn one_kind(
    plan: &mut Plan,
    (home, root): (&Path, &Path),
    harnesses: &[&'static Layout],
    desired: &Desired,
    kind: DefKind,
    managed: &[PathBuf],
    digests: &mut Digests,
    rendered: &mut BTreeSet<PathBuf>,
) {
    let noun = kind.noun();
    let reach = reach(kind);
    let defs = desired.defs(kind);
    let mut solver = Placer::new(harnesses, reach, home).named(noun);
    solver.seed(&[]);
    for (name, d) in defs {
        solver.add(name, &d.path, &desired.def_placement(kind, name).off, &[]);
    }
    let placed = solver.placed;

    // What each chosen folder holds: entry name → link target, and the bytes the target
    // must hold (for an own file that may already be the same).
    let mut folders: Vec<(&'static str, Wanted)> = Vec::new();
    let mut writes: BTreeMap<PathBuf, (Vec<u8>, String)> = BTreeMap::new();
    for (dir, names) in &placed.folders {
        let Some(format) = format_of(kind, dir) else {
            continue;
        };
        let mut wanted = BTreeMap::new();
        for name in names.keys() {
            let Some(d) = defs.get(name) else { continue };
            let entry = format.entry_name(name);
            match render(kind, format, name, &d.def) {
                Rendered::Store => {
                    wanted.insert(entry, (d.path.clone(), None));
                }
                Rendered::File(bytes) => {
                    let path = root.join(format.id()).join(kind.store_dir()).join(&entry);
                    let what = format!(
                        "Mixtape's {} copy of {noun} {name}",
                        readers(harnesses, reach, dir)
                    );
                    writes
                        .entry(path.clone())
                        .or_insert_with(|| (bytes.clone(), what));
                    wanted.insert(entry, (path, Some(bytes)));
                }
                Rendered::Skip(why) => plan.conflicts.push(format!(
                    "{noun} {name} isn't written for {}: {why}",
                    readers(harnesses, reach, dir)
                )),
            }
        }
        folders.push((dir, wanted));
    }

    for (path, (bytes, what)) in writes {
        write_rendered(plan, home, &path, bytes, what);
        rendered.insert(path);
    }
    for (dir, wanted) in folders {
        let folder = home.join(dir);
        let mut links = BTreeMap::new();
        for (entry, (target, bytes)) in wanted {
            let path = folder.join(&entry);
            if let Some(was) = same_file(&path, &target, bytes.as_deref()) {
                plan.actions.push(Action::FileToLink {
                    path,
                    was,
                    target,
                    keep: false,
                });
            } else {
                links.insert(entry, target);
            }
        }
        link_dir(plan, home, &folder, &links, managed, digests, noun);
    }
    let mut seen: BTreeSet<&str> = placed.folders.iter().map(|(f, _)| *f).collect();
    for l in harnesses {
        for dir in reach.dirs(l) {
            if seen.insert(dir) {
                unlink_all(plan, &home.join(dir), own_root(managed));
            }
        }
    }
    plan.conflicts.extend(placed.stuck);
}

fn own_root(managed: &[PathBuf]) -> &Path {
    managed
        .first()
        .map_or_else(|| Path::new("/"), PathBuf::as_path)
}

/// The present agents that read `dir`, in words.
fn readers(harnesses: &[&'static Layout], reach: Reach, dir: &str) -> String {
    let names: Vec<&str> = harnesses
        .iter()
        .filter(|l| reach.dirs(l).contains(&dir))
        .map(|l| l.kind.display_name())
        .collect();
    names.join(" and ")
}

/// An own file at `path` whose bytes are exactly what Mixtape would link there: its bytes,
/// so the file can become the link without anything being lost.
fn same_file(path: &Path, target: &Path, bytes: Option<&[u8]>) -> Option<Vec<u8>> {
    let meta = fs::symlink_metadata(path).ok()?;
    if !meta.is_file() || meta.len() > MAX_RENDERED {
        return None;
    }
    let held = fs::read(path).ok()?;
    let want = match bytes {
        Some(b) => b.to_vec(),
        None => fs::read(target).ok()?,
    };
    (held == want).then_some(held)
}

/// Plans writing one rendered file in mxtp's own folder, unless it already holds
/// `bytes`.
fn write_rendered(plan: &mut Plan, home: &Path, path: &Path, bytes: Vec<u8>, what: String) {
    let was = match fs::symlink_metadata(path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => None,
        Ok(m) if m.is_file() && m.len() <= MAX_RENDERED => match fs::read(path) {
            Ok(held) => {
                if held == bytes {
                    return;
                }
                // Mixtape writes these read-only; one that is writable was edited.
                let edited = m.permissions().mode() & 0o222 != 0;
                Some((held, edited))
            }
            Err(e) => {
                plan.conflicts
                    .push(format!("can't read {}: {e}", display(home, path)));
                return;
            }
        },
        _ => {
            plan.conflicts.push(format!(
                "{} isn't a file Mixtape made, so it was left alone",
                display(home, path)
            ));
            return;
        }
    };
    if let Some(parent) = path.parent() {
        plan.ensure_dir(parent);
    }
    let keep = was.as_ref().is_some_and(|(_, edited)| *edited);
    plan.actions.push(Action::Render {
        path: path.to_path_buf(),
        was: was.map(|(held, _)| held),
        bytes,
        what,
        keep,
    });
}

/// Removes rendered files no command or subagent needs any more.
fn prune_rendered(plan: &mut Plan, root: &Path, keep: &BTreeSet<PathBuf>) {
    let formats = [Format::OpenCode, Format::Codex, Format::Claude];
    for format in formats {
        for kind in DefKind::ALL {
            let dir = root.join(format.id()).join(kind.store_dir());
            let Ok(entries) = fs::read_dir(&dir) else {
                continue;
            };
            for entry in entries.flatten().take(5000) {
                let path = entry.path();
                if keep.contains(&path) {
                    continue;
                }
                let Ok(meta) = fs::symlink_metadata(&path) else {
                    continue;
                };
                if !meta.is_file() || meta.len() > MAX_RENDERED {
                    continue;
                }
                if let Ok(was) = fs::read(&path) {
                    let keep = meta.permissions().mode() & 0o222 != 0;
                    plan.actions
                        .push(Action::RemoveRendered { path, was, keep });
                }
            }
        }
    }
}
