//! What an update would change on this machine before mxtp applies it, for Local
//! Mixtape: the next update the hub has, or one the owner is about to sign.
//!
//! A preview checkout of each pinned commit is made under `~/.cache/mixtape-client/preview`
//! (Mixtape's own copies are only read from) and checked against its pinned tree, and the pass's
//! own planning runs on it with the real copies counted as Mixtape's. Every path in the plan
//! is then moved from the preview to the real copies, and a step that comes out the same
//! as what is already there (a link repointed to where it already points, a file written
//! with the bytes it holds) is dropped. What is left is what `mxtp run` will do.

use std::fs;
use std::path::{Path, PathBuf};

use mixtape_core::release::{Manifest, SourceId};
use mixtape_git::{MAX_PACK_BYTES, Repo, TreeLimits};

use crate::config::{Config, Paths};
use crate::plan::{self, Action};
use crate::sources::{Hub as _, key};
use crate::{desired, http, pass};

/// What applying an update would do here, in words.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Preview {
    /// One sentence: "Update 4 would link 2 skills and rewrite 1 file here."
    pub headline: String,
    /// Each change, as a sentence.
    pub lines: Vec<String>,
    /// What it would leave alone or couldn't plan, in words.
    pub problems: Vec<String>,
}

fn label(id: &SourceId) -> &'static str {
    match id {
        SourceId::Knowledge => "the knowledge repo",
        SourceId::PublicSkills => "the public skills repo",
        SourceId::Project(_) => "a project",
    }
}

/// One preview at a time: two page loads would check out into the same folders.
static ONE_AT_A_TIME: std::sync::Mutex<()> = std::sync::Mutex::new(());

/// The commit in `repo` that holds `tree`, when already present (either `commit` itself,
/// checked against `tree`, or a fixed commit for `tree`).
fn existing_commit(
    repo: &Repo,
    commit: &str,
    tree: &str,
    what: &str,
) -> Result<Option<String>, String> {
    let fail = |e: mixtape_git::GitError| format!("couldn't read {what}: {e}");
    if repo.has_commit(commit) {
        let got = repo.tree_of(commit).map_err(fail)?;
        if got != tree {
            return Err(format!(
                "{what} at commit {commit} has tree {got}, but the update pins {tree}; it can't be shown"
            ));
        }
        return Ok(Some(commit.to_owned()));
    }
    if let Ok((head, head_tree)) = repo.head()
        && head_tree == tree
    {
        return Ok(Some(head));
    }
    if repo.has_tree(tree) {
        return repo.commit_for_tree(tree).map(Some).map_err(fail);
    }
    Ok(None)
}

/// Makes the preview checkout of each pinned source and checks its tree. Mixtape's real
/// copies are only read from; the hub's tree pack endpoint is tried first (supporting
/// repos with no remote), falling back to the update's optional remote without naming it a
/// remote on any copy, so an address in an update not yet applied (or not yet signed) never
/// reaches the copies mxtp uses.
fn checkouts(
    paths: &Paths,
    config: &Config,
    manifest: &Manifest,
) -> Result<Vec<(SourceId, PathBuf)>, String> {
    let hub = http::HubTrees {
        hub: config.hub.clone(),
        token: config.token.clone(),
    };
    let mut out = Vec::new();
    for source in &manifest.sources {
        if matches!(source.id, SourceId::Project(_)) {
            continue;
        }
        let what = label(&source.id);
        let fail = |e: mixtape_git::GitError| format!("couldn't fetch {what}: {e}");
        let commit = source.commit.as_str();
        let tree = source.tree.as_str();
        let real = paths.sources.join(key(&source.id));
        let dir = paths.preview.join(key(&source.id));
        let preview = Repo::init_or_open(&dir).map_err(fail)?;

        let checkout_commit = if let Some(c) = existing_commit(&preview, commit, tree, what)? {
            c
        } else {
            if real.join(".git").is_dir()
                && let Some(local) = real.to_str()
            {
                let _ = preview.fetch_from(local, commit);
            }
            if let Some(c) = existing_commit(&preview, commit, tree, what)? {
                c
            } else {
                let hub_result = hub.tree(&source.id.key(), commit).and_then(|mut pack| {
                    preview
                        .import_verified_pack(&mut pack, tree, MAX_PACK_BYTES, TreeLimits::DEFAULT)
                        .map_err(|e| e.to_string())
                });
                if hub_result.is_ok()
                    && let Some(c) = existing_commit(&preview, commit, tree, what)?
                {
                    c
                } else if let Some(remote) = source.remote.as_deref() {
                    preview.fetch_from(remote, commit).map_err(fail)?;
                    let got = preview.tree_of(commit).map_err(fail)?;
                    if got != tree {
                        return Err(format!(
                            "{what} at commit {commit} has tree {got}, but the update pins {tree}; it can't be shown"
                        ));
                    }
                    commit.to_owned()
                } else {
                    let why = hub_result
                        .err()
                        .unwrap_or_else(|| "it can't be read back".to_owned());
                    return Err(format!(
                        "couldn't fetch {what} from the hub ({why}), and the update names no remote for it"
                    ));
                }
            }
        };
        preview
            .checkout_detached(&checkout_commit, |_| Ok(()))
            .map_err(fail)?;
        out.push((source.id.clone(), dir));
    }
    Ok(out)
}

/// What `manifest` would change on this machine.
///
/// # Errors
/// A pinned commit couldn't be fetched or doesn't match its tree.
pub fn preview(paths: &Paths, config: &Config, manifest: &Manifest) -> Result<Preview, String> {
    let _one = ONE_AT_A_TIME
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    let dirs = checkouts(paths, config, manifest)?;
    let dir = |id: &SourceId| dirs.iter().find(|(i, _)| i == id).map(|(_, d)| d.as_path());
    let mut desired = desired::read(dir(&SourceId::Knowledge), dir(&SourceId::PublicSkills));
    let mut problems = desired.problems.clone();
    crate::builtin::add(&paths.builtin_skills, &mut desired, false, &mut problems);
    crate::builtin_t3::add(&paths.home, &mut desired);
    crate::builtin_artifacts::add(
        paths,
        dir(&SourceId::Knowledge),
        &mut desired,
        false,
        &mut problems,
    );
    crate::builtin_dream::add(
        paths,
        dir(&SourceId::Knowledge),
        &mut desired,
        false,
        &mut problems,
    );
    match crate::overrides::load(&paths.overrides) {
        Ok(off) => crate::overrides::apply(&off, &mut desired),
        Err(e) => problems.push(format!("{e}; nothing is turned off on this machine")),
    }
    let skipped = desired.keep_what_runs_here(&paths.home, &config.machine);
    problems.extend(skipped.into_iter().map(|p| p.text));
    if let Some(mcp) = desired.mcp.as_mut() {
        config.machine.clone_into(&mut mcp.machine);
        if crate::gateway::present(&paths.home) {
            mcp.access = Some(crate::gateway::Access {
                base: crate::gateway::base(&config.hub),
                dir: paths.home.join(crate::gateway::DIR),
            });
        }
    }
    // `sources/knowledge` alongside `sources` so `is_mixtape_import` recognizes an existing
    // `CLAUDE.md` import of the real copy's `AGENTS.md` (only a root's own `AGENTS.md` counts).
    let mut roots = vec![
        paths.preview.clone(),
        paths.sources.clone(),
        paths.sources.join(key(&SourceId::Knowledge)),
        paths.builtin_skills.clone(),
        paths.builtin_t3_themes.clone(),
    ];
    roots.extend(config.adopt_roots(&paths.home));
    let mut notes = Vec::new();
    let machine = pass::machine(paths, config, manifest, &mut notes);
    let planned = plan::plan_machine(&paths.home, &desired, &roots, &machine);
    problems.extend(planned.conflicts.iter().cloned());
    let actions: Vec<Action> = planned
        .actions
        .iter()
        .filter_map(|a| rebase(a, &paths.preview, &paths.sources))
        .collect();
    let mut lines: Vec<String> = actions
        .iter()
        .map(|a| sentence(&a.describe(&paths.home, &paths.replaced)))
        .collect();
    lines.extend(notes);
    Ok(Preview {
        headline: headline(manifest.number, &actions),
        lines,
        problems,
    })
}

fn moved(path: &Path, from: &Path, to: &Path) -> PathBuf {
    path.strip_prefix(from)
        .map_or_else(|_| path.to_path_buf(), |rest| to.join(rest))
}

/// `bytes` with every `from` replaced by `to`.
fn moved_bytes(bytes: &[u8], from: &Path, to: &Path) -> Vec<u8> {
    let (Some(from), Some(to)) = (from.to_str(), to.to_str()) else {
        return bytes.to_vec();
    };
    let (from, to) = (from.as_bytes(), to.as_bytes());
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i..].starts_with(from) {
            out.extend_from_slice(to);
            i += from.len();
        } else {
            out.push(bytes[i]);
            i += 1;
        }
    }
    out
}

/// Whether `path` already holds exactly `bytes`.
fn holds(path: &Path, bytes: &[u8]) -> bool {
    fs::symlink_metadata(path).is_ok_and(|m| m.is_file())
        && fs::read(path).is_ok_and(|now| now == bytes)
}

/// `action` with its paths moved from the preview to the real copies; None when that
/// makes it change nothing.
fn rebase(action: &Action, from: &Path, to: &Path) -> Option<Action> {
    let m = |p: &Path| moved(p, from, to);
    match action.clone() {
        Action::CreateDir(p) => {
            let p = m(&p);
            (!p.is_dir()).then_some(Action::CreateDir(p))
        }
        Action::CreateLink { path, target } => {
            let (path, target) = (m(&path), m(&target));
            (!fs::read_link(&path).is_ok_and(|now| now == target))
                .then_some(Action::CreateLink { path, target })
        }
        Action::ReplaceLink {
            path,
            from: was,
            to: now,
        } => {
            let (was, now) = (m(&was), m(&now));
            (was != now).then_some(Action::ReplaceLink {
                path: m(&path),
                from: was,
                to: now,
            })
        }
        Action::RemoveLink { path, target } => Some(Action::RemoveLink {
            path: m(&path),
            target: m(&target),
        }),
        Action::RemoveDir { path, why } => Some(Action::RemoveDir {
            path: m(&path),
            why,
        }),
        Action::RemoveFile { path, was, keep } => Some(Action::RemoveFile {
            path: m(&path),
            was,
            keep,
        }),
        Action::RemoveRendered { path, was, keep } => Some(Action::RemoveRendered {
            path: m(&path),
            was,
            keep,
        }),
        Action::AdoptDir {
            path,
            target,
            digest,
            keep,
        } => Some(Action::AdoptDir {
            path: m(&path),
            target: m(&target),
            digest,
            keep,
        }),
        Action::FileToLink {
            path,
            was,
            target,
            keep,
        } => Some(Action::FileToLink {
            path: m(&path),
            was,
            target: m(&target),
            keep,
        }),
        Action::LinkToFile {
            path,
            target,
            bytes,
        } => {
            let (path, target, bytes) = (m(&path), m(&target), moved_bytes(&bytes, from, to));
            (!holds(&path, &bytes)).then_some(Action::LinkToFile {
                path,
                target,
                bytes,
            })
        }
        other => rebase_write(other, from, to),
    }
}

fn rebase_write(action: Action, from: &Path, to: &Path) -> Option<Action> {
    let m = |p: &Path| moved(p, from, to);
    match action {
        Action::WriteFile {
            path,
            was,
            bytes,
            why,
            keep,
            reformats,
            replaces,
            detail,
            mode,
        } => {
            let (path, bytes) = (m(&path), moved_bytes(&bytes, from, to));
            (!holds(&path, &bytes)).then_some(Action::WriteFile {
                path,
                was,
                bytes,
                why,
                keep,
                reformats,
                replaces,
                detail,
                mode,
            })
        }
        Action::WriteInstruction {
            path,
            was,
            bytes,
            kept_in,
            imports,
            why,
            keep,
            dropped,
        } => {
            let (path, bytes) = (m(&path), moved_bytes(&bytes, from, to));
            (!holds(&path, &bytes)).then_some(Action::WriteInstruction {
                path,
                was,
                bytes,
                kept_in: kept_in.map(|k| m(&k)),
                imports,
                why,
                keep,
                dropped,
            })
        }
        Action::Render {
            path,
            was,
            bytes,
            what,
            keep,
        } => {
            let (path, bytes) = (m(&path), moved_bytes(&bytes, from, to));
            (!holds(&path, &bytes)).then_some(Action::Render {
                path,
                was,
                bytes,
                what,
                keep,
            })
        }
        other => Some(other),
    }
}

/// "link a → b" as a sentence: "Link a → b."
pub(crate) fn sentence(text: &str) -> String {
    let mut chars = text.chars();
    let Some(first) = chars.next() else {
        return String::new();
    };
    let text = format!("{}{}", first.to_uppercase(), chars.as_str());
    if text.ends_with('.') {
        text
    } else {
        format!("{text}.")
    }
}

fn count(n: usize, one: &str, many: &str) -> Option<String> {
    match n {
        0 => None,
        1 => Some(format!("1 {one}")),
        n => Some(format!("{n} {many}")),
    }
}

/// One sentence for the whole preview, from what it would do.
fn headline(number: u64, actions: &[Action]) -> String {
    let mut links = 0;
    let mut repoints = 0;
    let mut removes = 0;
    let mut writes = 0;
    let mut replaces = 0;
    let mut keeps = 0;
    for a in actions {
        if a.keeps() {
            keeps += 1;
        }
        match a {
            Action::CreateLink { .. } | Action::SyncInstructionBridges { .. } => links += 1,
            Action::ReplaceLink { .. } => repoints += 1,
            Action::RemoveLink { .. }
            | Action::RemoveFile { .. }
            | Action::RemoveDir { .. }
            | Action::RemoveRendered { .. } => removes += 1,
            Action::WriteFile { .. }
            | Action::WriteInstruction { .. }
            | Action::Render { .. }
            | Action::LinkToFile { .. } => {
                writes += 1;
            }
            Action::AdoptDir { .. } | Action::FileToLink { .. } => replaces += 1,
            Action::CreateDir(_) => {}
        }
    }
    let parts: Vec<String> = [
        count(links, "new link", "new links"),
        count(repoints, "link moved", "links moved"),
        count(removes, "link or file removed", "links or files removed"),
        count(writes, "file rewritten", "files rewritten"),
        count(
            replaces,
            "copy of yours swapped for Mixtape's link",
            "copies of yours swapped for Mixtape's links",
        ),
    ]
    .into_iter()
    .flatten()
    .collect();
    if parts.is_empty() {
        return format!("Update {number} would change nothing on this machine.");
    }
    let what = match parts.as_slice() {
        [one] => one.clone(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
        [] => String::new(),
    };
    let kept = if keeps > 0 {
        format!(
            "; mxtp would keep a copy of {} first",
            if keeps == 1 {
                "what it replaces"
            } else {
                "each thing it replaces"
            }
        )
    } else {
        "; nothing of yours would be deleted".to_owned()
    };
    format!("Update {number} would make {what} here{kept}.")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn paths_and_bytes_move_from_the_preview() {
        let from = Path::new("/h/.cache/mixtape-client/preview");
        let to = Path::new("/h/.local/share/mixtape/sources");
        assert_eq!(
            moved(&from.join("knowledge/skills/a"), from, to),
            to.join("knowledge/skills/a")
        );
        assert_eq!(
            moved(Path::new("/h/.claude/skills/a"), from, to),
            Path::new("/h/.claude/skills/a")
        );
        assert_eq!(
            moved_bytes(
                b"x /h/.cache/mixtape-client/preview/knowledge/hooks/g y",
                from,
                to
            ),
            b"x /h/.local/share/mixtape/sources/knowledge/hooks/g y".to_vec()
        );
        let same = Action::ReplaceLink {
            path: "/h/.claude/skills/a".into(),
            from: to.join("knowledge/skills/a"),
            to: from.join("knowledge/skills/a"),
        };
        assert_eq!(
            rebase(&same, from, to),
            None,
            "a link that already points there is no change"
        );
    }

    #[test]
    fn the_headline_counts_in_words() {
        assert_eq!(
            headline(3, &[]),
            "Update 3 would change nothing on this machine."
        );
        let link = Action::CreateLink {
            path: "/h/.claude/skills/a".into(),
            target: "/s/a".into(),
        };
        assert_eq!(
            headline(4, &[link.clone(), link]),
            "Update 4 would make 2 new links here; nothing of yours would be deleted."
        );
    }

    #[test]
    fn preview_keeps_claude_md_already_importing_the_real_store() {
        let dir = tempfile::tempdir().unwrap();
        let paths = Paths::new(dir.path());
        fs::create_dir_all(paths.home.join(".claude")).unwrap();
        let real_agents = paths.sources.join("knowledge/AGENTS.md");
        fs::create_dir_all(real_agents.parent().unwrap()).unwrap();
        fs::write(&real_agents, "# Global\n").unwrap();
        let preview_agents = paths.preview.join("knowledge/AGENTS.md");
        fs::create_dir_all(preview_agents.parent().unwrap()).unwrap();
        fs::write(&preview_agents, "# Global\n").unwrap();
        let claude_md = paths.home.join(".claude/CLAUDE.md");
        fs::write(&claude_md, format!("@{}\n", real_agents.display())).unwrap();

        let desired = desired::read(Some(&paths.preview.join("knowledge")), None);
        let roots = vec![
            paths.preview.clone(),
            paths.sources.clone(),
            paths.sources.join(key(&SourceId::Knowledge)),
        ];
        let planned = plan::plan_machine(&paths.home, &desired, &roots, &plan::Machine::default());
        let actions: Vec<Action> = planned
            .actions
            .iter()
            .filter_map(|a| rebase(a, &paths.preview, &paths.sources))
            .collect();
        assert!(
            actions.is_empty(),
            "CLAUDE.md already imports the real copy: {actions:?}"
        );
    }
}
