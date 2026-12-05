//! The one way to commit a change to a store repo or a project checkout: switching a
//! skill for an agent, creating, moving or deleting a skill, importing something, an
//! approved proposal, a project skill edited in Local Mixtape. Every change follows the
//! save rules of decision 0016: one change at a time under the caller's git lock, project
//! repos only on `main`, no path the change touches may have uncommitted edits made outside
//! Mixtape, and one commit per repo of exactly those paths. If writing or a commit fails,
//! every touched path is put back as it was, so nothing is half-done.
//!
//! A multi-repo change (a skill moved from a project to Global) commits the repos in the
//! order given; callers list the repo that gains files first, so a failure part way
//! leaves an extra copy rather than a lost one, and the owner is told which repo kept it.
//!
//! The hub calls it behind its session and CSRF checks (`mixtape-web::change`); Local Mixtape
//! calls it for edits in this machine's checkouts.

use std::panic::{AssertUnwindSafe, catch_unwind};
use std::path::{Path, PathBuf};
use std::sync::Mutex;

use mixtape_core::catalog::Placements;
use mixtape_core::catalog::edit::RepoKind;

/// One repo's part of a change.
#[derive(Clone, Debug)]
pub struct RepoChange {
    pub kind: RepoKind,
    /// The repo's top folder.
    pub root: PathBuf,
    /// Files or folders, relative to `root`, that the change may write or remove. Paths
    /// the change leaves alone are fine (only changed ones are committed).
    pub paths: Vec<PathBuf>,
    /// The commit message, such as "Turn pdf-tools off for Codex in Mixtape".
    pub message: String,
}

/// Writes the change's files. Runs on a blocking thread, under the git lock, after the
/// checks pass. Return a sentence for the owner on failure.
pub type Apply = Box<dyn FnOnce() -> Result<(), String> + Send>;

#[derive(Debug, PartialEq, Eq)]
pub enum Outcome {
    /// At least one repo got a commit.
    Committed {
        kinds: Vec<RepoKind>,
        /// The first commit's sha, shown in the flash.
        sha: String,
        /// Whether a push after the commit worked, when one was attempted.
        pushed: Option<bool>,
    },
    /// The change wrote nothing new.
    Unchanged,
}

fn shown(root: &Path) -> String {
    root.file_name()
        .map_or_else(String::new, |n| n.to_string_lossy().into_owned())
}

/// The one way a change writes the placements file, for use inside an [`Apply`]: reads
/// it fresh, changes it with `edit`, and writes it back only when it differs, so a change
/// that changes nothing commits nothing (not even a new empty file). A file changed since
/// it was read, or one that doesn't parse, refuses the change.
///
/// # Errors
/// The file changed since it was read, doesn't parse, or `edit` refused.
pub fn rewrite_placements(
    knowledge: &Path,
    edit: impl FnOnce(&mut Placements) -> Result<(), String>,
) -> Result<(), String> {
    let fail = |e: crate::library::LibraryError| format!("{e}.");
    let (mut placements, hash) = crate::library::read_placements(knowledge).map_err(fail)?;
    let before = placements.clone();
    edit(&mut placements)?;
    if placements != before {
        crate::library::write_placements(knowledge, &placements, &hash).map_err(fail)?;
    }
    Ok(())
}

/// Opens each repo (with `open`) and checks the rules before anything is written: each
/// repo once, the branch, and no uncommitted changes in the touched paths (one `git
/// status` per repo for all of them).
fn open_checked(
    repos: &[RepoChange],
    open: &dyn Fn(&Path) -> Result<mixtape_git::Repo, String>,
) -> Result<Vec<mixtape_git::Repo>, String> {
    let mut opened: Vec<mixtape_git::Repo> = Vec::with_capacity(repos.len());
    for change in repos {
        let repo = open(&change.root)?;
        if opened.iter().any(|r| r.root() == repo.root()) {
            return Err(format!(
                "{} is listed twice in one change.",
                shown(&change.root)
            ));
        }
        if let Some(branch) = change.kind.required_branch() {
            let actual = repo.current_branch().map_err(|e| e.to_string())?;
            if actual.as_deref() != Some(branch) {
                return Err(format!(
                    "{} is on {}, not {branch}. Changes commit to {branch}; switch branch first. Nothing changed.",
                    shown(&change.root),
                    actual.unwrap_or_else(|| "no branch".to_owned())
                ));
            }
        }
        let paths: Vec<&Path> = change.paths.iter().map(PathBuf::as_path).collect();
        let dirty = repo.dirty_paths(&paths).map_err(|e| e.to_string())?;
        if let Some((rel, _)) = change.paths.iter().zip(dirty).find(|(_, d)| *d) {
            return Err(format!(
                "{} has uncommitted changes made outside Mixtape. Commit or discard them first; nothing changed.",
                Path::new(&shown(&change.root)).join(rel).display()
            ));
        }
        opened.push(repo);
    }
    Ok(opened)
}

/// The first touched path that held something before the change and is gone now.
fn vanished<'a>(root: &Path, saved: &'a [(String, crate::library::Saved)]) -> Option<&'a str> {
    saved
        .iter()
        .find(|(rel, s)| {
            !matches!(s, crate::library::Saved::Missing)
                && std::fs::symlink_metadata(root.join(rel)).is_err()
        })
        .map(|(rel, _)| rel.as_str())
}

/// The owner's sentence for a removal git couldn't record, saying which repos kept their
/// part.
fn not_in_git(root: &Path, rel: &str, committed_in: &[String]) -> String {
    let mut msg = format!(
        "{} isn't in git, so Mixtape couldn't undo deleting it; delete it by hand.",
        Path::new(&shown(root)).join(rel).display()
    );
    if committed_in.is_empty() {
        msg.push_str(" Nothing changed.");
    } else {
        msg.push(' ');
        msg.push_str(&committed_in.join(" and "));
        msg.push_str(" already has its part committed.");
    }
    msg
}

/// The owner's sentence for a failed commit, saying which repos kept their part.
fn commit_failed(root: &Path, e: &mixtape_git::GitError, committed_in: &[String]) -> String {
    use std::fmt::Write as _;
    let text = e.to_string();
    let mut msg = if text.contains("tell me who you are") || text.contains("empty ident") {
        format!(
            "{} has no git name and email set, so git won't commit. Set user.name and user.email in it, then try again.",
            shown(root)
        )
    } else {
        format!("The commit in {} failed: {text}", shown(root))
    };
    if committed_in.is_empty() {
        msg.push_str(" Nothing changed.");
    } else {
        let _ = write!(
            msg,
            " {} already has its part committed, so the item is in both places for now; nothing is lost.",
            committed_in.join(" and ")
        );
    }
    msg
}

/// Runs a change under `lock`: checks every repo (each once, its required branch, no
/// uncommitted edits in the touched paths), runs `apply`, commits each repo's paths, and
/// pushes those `RepoKind::may_push` allows. On any failure every touched path is put
/// back as it was, so nothing is half-done. The error is a sentence for the owner.
///
/// # Errors
/// A rule refused it, `apply` failed or panicked, or a commit failed; in words, saying
/// which repos kept their part.
pub fn run(
    lock: &Mutex<()>,
    push_after_save: bool,
    repos: &[RepoChange],
    apply: Apply,
) -> Result<Outcome, String> {
    run_with(lock, push_after_save, repos, apply, &|root| {
        mixtape_git::Repo::open(root).map_err(|e| e.to_string())
    })
}

/// [`run`] with the caller's way of opening each repo, such as the hub's handles opened
/// once at start, so a change doesn't look each repo up again.
///
/// # Errors
/// As [`run`].
pub fn run_with(
    lock: &Mutex<()>,
    push_after_save: bool,
    repos: &[RepoChange],
    apply: Apply,
    open: &dyn Fn(&Path) -> Result<mixtape_git::Repo, String>,
) -> Result<Outcome, String> {
    // A change that panicked was rolled back below, so a poisoned lock is safe to take.
    let _guard = lock
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    let opened = open_checked(repos, open)?;
    // What every touched path holds now, so a failure puts back exactly these bytes
    // without needing git (whose index may be the reason the commit failed).
    let mut saved: Vec<Vec<(String, crate::library::Saved)>> = Vec::with_capacity(repos.len());
    for change in repos {
        let mut kept = Vec::with_capacity(change.paths.len());
        for rel in &change.paths {
            let rel = rel.to_string_lossy().into_owned();
            let s = crate::library::save_path(&change.root, &rel).map_err(|e| {
                format!(
                    "{} can't be changed safely ({e}); nothing changed.",
                    Path::new(&shown(&change.root)).join(&rel).display()
                )
            })?;
            kept.push((rel, s));
        }
        saved.push(kept);
    }
    // Restores the repos from `from` on, each with its own paths: the saved bytes first,
    // then git's index for those paths when git can.
    let restore_from = |from: usize| {
        for ((repo, change), kept) in opened.iter().zip(repos).zip(&saved).skip(from) {
            for (rel, s) in kept {
                if let Err(e) = crate::library::put_back(&change.root, rel, s) {
                    tracing::error!(
                        "putting {rel} back in {} after a failed change: {e}",
                        shown(&change.root)
                    );
                }
            }
            let paths: Vec<&Path> = change.paths.iter().map(PathBuf::as_path).collect();
            if let Err(e) = repo.restore_paths(&paths) {
                tracing::warn!(
                    "git's index for {} after a failed change: {e}",
                    shown(&change.root)
                );
            }
        }
    };
    match catch_unwind(AssertUnwindSafe(apply)) {
        Ok(Ok(())) => {}
        Ok(Err(msg)) => {
            restore_from(0);
            return Err(format!("{msg} Nothing changed."));
        }
        Err(_) => {
            restore_from(0);
            return Err("The change stopped unexpectedly. Nothing changed.".to_owned());
        }
    }
    let mut kinds = Vec::new();
    let mut first_sha = None;
    let mut committed_in: Vec<String> = Vec::new();
    for (i, (repo, change)) in opened.iter().zip(repos).enumerate() {
        let paths: Vec<&Path> = change.paths.iter().map(PathBuf::as_path).collect();
        match repo.commit_paths(&paths, &change.message, change.kind.required_branch()) {
            Ok(sha) => {
                first_sha.get_or_insert(sha);
                kinds.push(change.kind.clone());
                committed_in.push(shown(&change.root));
            }
            Err(mixtape_git::GitError::NothingToCommit) => {
                // Git saw nothing, yet a path this change touched is gone: it held only
                // files git doesn't keep, so the removal could never be undone.
                if let Some(rel) = vanished(&change.root, &saved[i]) {
                    restore_from(i);
                    return Err(not_in_git(&change.root, rel, &committed_in));
                }
            }
            Err(e) => {
                restore_from(i);
                return Err(commit_failed(&change.root, &e, &committed_in));
            }
        }
    }
    let Some(sha) = first_sha else {
        return Ok(Outcome::Unchanged);
    };
    let mut pushed = None;
    for (repo, change) in opened.iter().zip(repos) {
        if kinds.contains(&change.kind) && change.kind.may_push(push_after_save) {
            let ok = repo
                .push()
                .map_err(|e| tracing::warn!("push after change failed: {e}"))
                .is_ok();
            pushed = Some(pushed.unwrap_or(true) && ok);
        }
    }
    Ok(Outcome::Committed { kinds, sha, pushed })
}

#[cfg(test)]
mod tests {
    use std::fs;
    use std::process::Command;

    use super::*;

    fn git(dir: &Path, args: &[&str]) -> String {
        let out = Command::new("git")
            .current_dir(dir)
            .args(args)
            .env_remove("GIT_DIR")
            .env_remove("GIT_WORK_TREE")
            .env_remove("GIT_INDEX_FILE")
            .output()
            .unwrap();
        assert!(
            out.status.success(),
            "git {args:?}: {}",
            String::from_utf8_lossy(&out.stderr)
        );
        String::from_utf8_lossy(&out.stdout).into_owned()
    }

    /// A repo with its own identity, so nothing depends on the machine's git settings.
    /// Tests make a commit fail with a held `index.lock`, not a missing identity.
    fn repo() -> tempfile::TempDir {
        let dir = tempfile::tempdir().unwrap();
        let p = dir.path();
        git(p, &["init", "--quiet", "--initial-branch=main"]);
        git(p, &["config", "commit.gpgsign", "false"]);
        git(p, &["config", "user.name", "Test"]);
        git(p, &["config", "user.email", "test@example.invalid"]);
        fs::create_dir_all(p.join("skills/a")).unwrap();
        fs::write(p.join("skills/a/SKILL.md"), "a\n").unwrap();
        fs::write(p.join("notes.md"), "mine\n").unwrap();
        git(p, &["add", "."]);
        git(p, &["commit", "--quiet", "-m", "init"]);
        dir
    }

    fn change(dir: &Path, kind: RepoKind, paths: &[&str]) -> RepoChange {
        RepoChange {
            kind,
            root: dir.to_path_buf(),
            paths: paths.iter().map(PathBuf::from).collect(),
            message: "Move a in Mixtape".to_owned(),
        }
    }

    #[test]
    fn a_failed_second_commit_restores_only_its_own_paths() {
        let dest = repo();
        // The source's commit fails because git's index is locked, and the lock stays
        // while Mixtape restores it, so the restore can't lean on git.
        let src = repo();
        // The owner has an uncommitted file in the source repo at a path the destination
        // part names; restoring the source must never touch it.
        fs::create_dir_all(src.path().join("skills/b")).unwrap();
        fs::write(src.path().join("skills/b/draft.md"), "unsaved\n").unwrap();
        let repos = vec![
            change(dest.path(), RepoKind::Knowledge, &["skills/b"]),
            change(
                src.path(),
                RepoKind::Project(mixtape_core::kernel::Slug::new("p").unwrap()),
                &["skills/a"],
            ),
        ];
        let (d, s) = (dest.path().to_path_buf(), src.path().to_path_buf());
        let got = run(
            &Mutex::new(()),
            false,
            &repos,
            Box::new(move || {
                fs::create_dir_all(d.join("skills/b")).unwrap();
                fs::write(d.join("skills/b/SKILL.md"), "b\n").unwrap();
                fs::remove_dir_all(s.join("skills/a")).unwrap();
                fs::write(s.join(".git/index.lock"), "").unwrap();
                Ok(())
            }),
        );
        let Err(msg) = got else { panic!("{got:?}") };
        assert!(msg.contains("already has its part committed"), "{msg}");
        fs::remove_file(src.path().join(".git/index.lock")).unwrap();
        assert_eq!(
            git(src.path(), &["status", "--porcelain", "--", "skills/a"]),
            "",
            "skills/a is exactly as committed"
        );
        // The source is back as HEAD has it, and the owner's draft is untouched.
        assert_eq!(
            fs::read_to_string(src.path().join("skills/a/SKILL.md")).unwrap(),
            "a\n"
        );
        assert_eq!(
            fs::read_to_string(src.path().join("skills/b/draft.md")).unwrap(),
            "unsaved\n"
        );
        // The destination kept its commit.
        assert!(git(dest.path(), &["log", "--oneline"]).contains("Move a in Mixtape"));
    }

    /// A removal git can't record (the folder holds only files git ignores) would be
    /// reported as "nothing changed" while the files were gone for good: it is put back.
    #[test]
    fn a_removal_git_cannot_record_is_put_back() {
        let r = repo();
        fs::write(r.path().join(".gitignore"), "stash/\n").unwrap();
        git(r.path(), &["add", ".gitignore"]);
        git(r.path(), &["commit", "--quiet", "-m", "ignore"]);
        fs::create_dir_all(r.path().join("stash")).unwrap();
        fs::write(r.path().join("stash/only.md"), "only copy\n").unwrap();
        let repos = vec![change(r.path(), RepoKind::Knowledge, &["stash"])];
        let p = r.path().to_path_buf();
        let got = run(
            &Mutex::new(()),
            false,
            &repos,
            Box::new(move || {
                fs::remove_dir_all(p.join("stash")).unwrap();
                Ok(())
            }),
        );
        let Err(msg) = got else { panic!("{got:?}") };
        assert!(msg.contains("isn't in git"), "{msg}");
        assert_eq!(
            fs::read_to_string(r.path().join("stash/only.md")).unwrap(),
            "only copy\n"
        );
    }

    #[test]
    fn a_failing_or_panicking_apply_changes_nothing() {
        let r = repo();
        let repos = vec![change(
            r.path(),
            RepoKind::Knowledge,
            &["skills/a", "mixtape/placements.toml"],
        )];
        for panics in [false, true] {
            let p = r.path().to_path_buf();
            let got = run(
                &Mutex::new(()),
                false,
                &repos,
                Box::new(move || {
                    fs::remove_dir_all(p.join("skills/a")).unwrap();
                    assert!(!panics, "boom");
                    Err("It didn't work.".to_owned())
                }),
            );
            assert!(got.is_err(), "{got:?}");
            assert_eq!(
                fs::read_to_string(r.path().join("skills/a/SKILL.md")).unwrap(),
                "a\n"
            );
            assert_eq!(git(r.path(), &["status", "--porcelain"]), "");
        }
    }

    #[test]
    fn dirty_paths_refuse_before_anything_is_written() {
        let r = repo();
        fs::write(r.path().join("notes.md"), "edited by hand\n").unwrap();
        let repos = vec![change(r.path(), RepoKind::Knowledge, &["notes.md"])];
        let got = run(
            &Mutex::new(()),
            false,
            &repos,
            Box::new(|| panic!("must not run")),
        );
        assert!(matches!(got, Err(m) if m.contains("uncommitted")));
        assert_eq!(
            fs::read_to_string(r.path().join("notes.md")).unwrap(),
            "edited by hand\n"
        );
    }

    #[test]
    fn a_new_file_and_an_untouched_path_commit_together() {
        let r = repo();
        let repos = vec![change(
            r.path(),
            RepoKind::Knowledge,
            &["skills/a", "mixtape/placements.toml"],
        )];
        let p = r.path().to_path_buf();
        let got = run(
            &Mutex::new(()),
            false,
            &repos,
            Box::new(move || {
                fs::write(p.join("skills/a/extra.md"), "x\n").unwrap();
                Ok(())
            }),
        )
        .unwrap();
        assert!(matches!(got, Outcome::Committed { pushed: None, .. }));
        assert_eq!(git(r.path(), &["status", "--porcelain"]), "");
    }
}
