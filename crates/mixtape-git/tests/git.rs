use std::fs;
use std::path::Path;
use std::process::Command;

use mixtape_git::{GitError, Repo};
use tempfile::TempDir;

fn sh(dir: &Path, args: &[&str]) -> String {
    let out = Command::new("git")
        .current_dir(dir)
        .args(args)
        .env_remove("GIT_DIR")
        .env_remove("GIT_WORK_TREE")
        .env_remove("GIT_INDEX_FILE")
        .output()
        .expect("run git");
    assert!(
        out.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout).into_owned()
}

/// A repo on branch `main` with a local identity and one commit of a, b, c.
fn fixture() -> TempDir {
    let dir = tempfile::tempdir().unwrap();
    let p = dir.path();
    sh(p, &["init", "--quiet", "--initial-branch=main"]);
    sh(p, &["config", "user.name", "Test"]);
    sh(p, &["config", "user.email", "test@example.invalid"]);
    sh(p, &["config", "commit.gpgsign", "false"]);
    for f in ["a.md", "b.md", "c.md"] {
        fs::write(p.join(f), format!("{f} v1\n")).unwrap();
    }
    sh(p, &["add", "."]);
    sh(p, &["commit", "--quiet", "-m", "init"]);
    dir
}

fn files_in(dir: &Path, rev: &str) -> String {
    sh(dir, &["show", "--name-only", "--format=", rev])
}

#[test]
fn commits_only_the_file_and_leaves_other_changes_alone() {
    let dir = fixture();
    let p = dir.path();
    fs::write(p.join("a.md"), "a v2\n").unwrap();
    fs::write(p.join("b.md"), "b dirty\n").unwrap();
    fs::write(p.join("c.md"), "c staged\n").unwrap();
    sh(p, &["add", "c.md"]);
    let before = sh(p, &["status", "--porcelain"]);

    let repo = Repo::open(p).unwrap();
    let sha = repo
        .commit_file(Path::new("a.md"), "Edit a", Some("main"))
        .unwrap();

    assert_eq!(sha, sh(p, &["rev-parse", "HEAD"]).trim());
    assert_eq!(sha.len(), 40);
    assert_eq!(files_in(p, "HEAD").trim(), "a.md");
    assert_eq!(sh(p, &["show", "HEAD:a.md"]), "a v2\n");
    assert_eq!(
        sh(p, &["log", "-1", "--format=%an <%ae>%n%B"]).trim(),
        "Test <test@example.invalid>\nEdit a\n\nMixtape-Change: hub"
    );
    let after = sh(p, &["status", "--porcelain"]);
    assert_eq!(after, " M b.md\nM  c.md\n");
    assert!(before.contains(" M b.md") && before.contains("M  c.md"));
    assert_eq!(sh(p, &["diff", "--cached", "--name-only"]).trim(), "c.md");
    assert!(repo.is_clean(Path::new("a.md")).unwrap());
    assert!(!repo.is_clean(Path::new("b.md")).unwrap());
    assert!(matches!(
        repo.ensure_clean(Path::new("c.md")),
        Err(GitError::Dirty(_))
    ));
}

#[test]
fn commits_a_new_untracked_file_alone() {
    let dir = fixture();
    let p = dir.path();
    fs::create_dir(p.join("notes")).unwrap();
    fs::write(p.join("notes/new.md"), "new\n").unwrap();
    fs::write(p.join("other.md"), "untracked too\n").unwrap();
    fs::write(p.join("c.md"), "c staged\n").unwrap();
    sh(p, &["add", "c.md"]);

    let repo = Repo::open(p).unwrap();
    assert!(!repo.is_clean(Path::new("notes/new.md")).unwrap());
    repo.commit_file(Path::new("notes/new.md"), "Add note", None)
        .unwrap();

    assert_eq!(files_in(p, "HEAD").trim(), "notes/new.md");
    assert_eq!(sh(p, &["status", "--porcelain"]), "M  c.md\n?? other.md\n");
}

#[test]
fn unchanged_file_is_nothing_to_commit() {
    let dir = fixture();
    let p = dir.path();
    let repo = Repo::open(p).unwrap();
    assert!(matches!(
        repo.commit_file(Path::new("a.md"), "noop", None),
        Err(GitError::NothingToCommit)
    ));
    // Staged change reverted in the working tree: the file itself equals HEAD.
    fs::write(p.join("a.md"), "a staged\n").unwrap();
    sh(p, &["add", "a.md"]);
    fs::write(p.join("a.md"), "a.md v1\n").unwrap();
    assert!(matches!(
        repo.commit_file(Path::new("a.md"), "noop", None),
        Err(GitError::NothingToCommit)
    ));
    assert_eq!(sh(p, &["rev-list", "--count", "HEAD"]).trim(), "1");
}

#[test]
fn wrong_branch_fails_before_committing() {
    let dir = fixture();
    let p = dir.path();
    sh(p, &["switch", "--quiet", "-c", "feature"]);
    fs::write(p.join("a.md"), "a v2\n").unwrap();
    let repo = Repo::open(p).unwrap();
    assert_eq!(repo.current_branch().unwrap().as_deref(), Some("feature"));
    match repo.commit_file(Path::new("a.md"), "Edit", Some("main")) {
        Err(GitError::WrongBranch { expected, actual }) => {
            assert_eq!(expected, "main");
            assert_eq!(actual.as_deref(), Some("feature"));
        }
        other => panic!("expected WrongBranch, got {other:?}"),
    }
    sh(p, &["switch", "--quiet", "--detach", "HEAD"]);
    assert_eq!(repo.current_branch().unwrap(), None);
    assert!(matches!(
        repo.commit_file(Path::new("a.md"), "Edit", Some("main")),
        Err(GitError::WrongBranch { actual: None, .. })
    ));
    assert_eq!(sh(p, &["rev-list", "--count", "HEAD"]).trim(), "1");
}

#[test]
fn open_refuses_subfolders_and_non_repos() {
    let dir = fixture();
    fs::create_dir(dir.path().join("sub")).unwrap();
    assert!(matches!(
        Repo::open(&dir.path().join("sub")),
        Err(GitError::NotARepo(_))
    ));
    let plain = tempfile::tempdir().unwrap();
    assert!(matches!(
        Repo::open(plain.path()),
        Err(GitError::NotARepo(_))
    ));
    assert!(matches!(
        Repo::open(&dir.path().join("missing")),
        Err(GitError::NotARepo(_))
    ));
    let repo = Repo::open(dir.path()).unwrap();
    assert_eq!(repo.root(), dir.path().canonicalize().unwrap());
}

#[test]
fn escaping_and_absolute_paths_are_refused() {
    let dir = fixture();
    let repo = Repo::open(dir.path()).unwrap();
    for bad in ["../a.md", "sub/../../x", "/etc/passwd", "", "./a.md"] {
        assert!(
            matches!(
                repo.commit_file(Path::new(bad), "x", None),
                Err(GitError::InvalidPath(_))
            ),
            "{bad} accepted"
        );
        assert!(matches!(
            repo.is_clean(Path::new(bad)),
            Err(GitError::InvalidPath(_))
        ));
    }
}

#[test]
fn pathspec_magic_is_taken_literally() {
    let dir = fixture();
    let p = dir.path();
    fs::write(p.join("b.md"), "b dirty\n").unwrap();
    fs::write(p.join(":(glob)*.md"), "odd name\n").unwrap();
    let repo = Repo::open(p).unwrap();
    repo.commit_file(Path::new(":(glob)*.md"), "odd", None)
        .unwrap();
    assert_eq!(files_in(p, "HEAD").trim(), ":(glob)*.md");
    assert_eq!(sh(p, &["status", "--porcelain"]), " M b.md\n");
}

#[test]
fn ignored_names_what_git_ignores() {
    let dir = fixture();
    let p = dir.path();
    fs::write(p.join(".gitignore"), "*.local.md\na.md\n").unwrap();
    fs::write(p.join(".git/info/exclude"), "/notes.txt\n").unwrap();
    for f in ["CLAUDE.local.md", "notes.txt", "kept.md"] {
        fs::write(p.join(f), "x\n").unwrap();
    }
    fs::create_dir_all(p.join(".claude")).unwrap();
    fs::write(p.join(".claude/CLAUDE.local.md"), "x\n").unwrap();
    let repo = Repo::open(p).unwrap();
    let ignored = |rel: &str| repo.is_ignored(Path::new(rel)).unwrap();
    assert!(ignored("CLAUDE.local.md"));
    assert!(ignored(".claude/CLAUDE.local.md"));
    assert!(ignored("notes.txt"));
    assert!(!ignored("kept.md"));
    assert!(!ignored("missing.md"));
    // Tracked, so not ignored although a pattern matches it.
    assert!(!ignored("a.md"));
    assert!(matches!(
        repo.is_ignored(Path::new("../x")),
        Err(GitError::InvalidPath(_))
    ));
}

#[test]
fn repo_hooks_never_run() {
    let dir = fixture();
    let p = dir.path();
    let marker = p.join("hook-ran");
    let hook = format!("#!/bin/sh\ntouch '{}'\nexit 1\n", marker.display());
    for name in ["pre-commit", "commit-msg", "post-commit", "pre-push"] {
        let path = p.join(".git/hooks").join(name);
        fs::write(&path, &hook).unwrap();
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
        }
    }
    fs::write(p.join("a.md"), "a v2\n").unwrap();
    let repo = Repo::open(p).unwrap();
    repo.commit_file(Path::new("a.md"), "Edit", None).unwrap();
    assert!(!marker.exists(), "a repo hook ran");
    // Sanity check: the hook does run for a plain git commit.
    fs::write(p.join("b.md"), "b v2\n").unwrap();
    let plain = Command::new("git")
        .current_dir(p)
        .args(["commit", "-q", "-m", "x", "--", "b.md"])
        .output()
        .unwrap();
    assert!(!plain.status.success() && marker.exists());
}

#[test]
fn push_to_local_bare_remote() {
    let dir = fixture();
    let p = dir.path();
    let remote = tempfile::tempdir().unwrap();
    sh(remote.path(), &["init", "--quiet", "--bare"]);
    let url = remote.path().to_str().unwrap();
    sh(p, &["remote", "add", "origin", url]);
    sh(p, &["push", "--quiet", "-u", "origin", "main"]);

    fs::write(p.join("a.md"), "a v2\n").unwrap();
    let repo = Repo::open(p).unwrap();
    let sha = repo.commit_file(Path::new("a.md"), "Edit", None).unwrap();
    repo.push().unwrap();
    assert_eq!(sh(remote.path(), &["rev-parse", "main"]).trim(), sha);
}

#[test]
fn push_commit_pushes_only_the_pinned_commit() {
    let dir = fixture();
    let p = dir.path();
    let remote = tempfile::tempdir().unwrap();
    sh(remote.path(), &["init", "--quiet", "--bare"]);
    let url = remote.path().to_str().unwrap();
    sh(p, &["remote", "add", "origin", url]);
    sh(p, &["push", "--quiet", "-u", "origin", "main"]);
    let first = sh(p, &["rev-parse", "HEAD"]).trim().to_owned();

    let repo = Repo::open(p).unwrap();
    assert_eq!(repo.is_pushed(&first).unwrap(), Some(true));

    fs::write(p.join("a.md"), "a v2\n").unwrap();
    let pinned = repo.commit_file(Path::new("a.md"), "Pinned", None).unwrap();
    fs::write(p.join("a.md"), "a v3\n").unwrap();
    let later = repo.commit_file(Path::new("a.md"), "Later", None).unwrap();

    assert_eq!(repo.is_pushed(&pinned).unwrap(), Some(false));
    assert_eq!(repo.is_pushed(&later).unwrap(), Some(false));

    repo.push_commit(&pinned).unwrap();
    assert_eq!(sh(remote.path(), &["rev-parse", "main"]).trim(), pinned);
    assert_eq!(repo.is_pushed(&first).unwrap(), Some(true));
    assert_eq!(repo.is_pushed(&pinned).unwrap(), Some(true));
    assert_eq!(repo.is_pushed(&later).unwrap(), Some(false));
    assert_eq!(repo.unpushed().unwrap(), Some(1));
    assert!(matches!(
        repo.push_commit("not-an-oid"),
        Err(GitError::InvalidPath(_))
    ));
}

#[test]
fn push_without_upstream_fails_fast() {
    let dir = fixture();
    let repo = Repo::open(dir.path()).unwrap();
    let start = std::time::Instant::now();
    assert!(matches!(
        repo.push(),
        Err(GitError::NoUpstream { branch: Some(b) }) if b == "main"
    ));
    sh(
        dir.path(),
        &["remote", "add", "origin", "/nonexistent/remote.git"],
    );
    sh(dir.path(), &["config", "branch.main.remote", "origin"]);
    sh(
        dir.path(),
        &["config", "branch.main.merge", "refs/heads/main"],
    );
    assert!(matches!(repo.push(), Err(GitError::Command { .. })));
    assert!(start.elapsed().as_secs() < 10);
}

#[test]
fn head_and_remote_are_read() {
    let tmp = tempfile::tempdir().unwrap();
    let dir = tmp.path().join("r");
    std::fs::create_dir_all(&dir).unwrap();
    let git = |args: &[&str]| {
        let out = std::process::Command::new("git")
            .args(args)
            .current_dir(&dir)
            .output()
            .unwrap();
        assert!(out.status.success(), "{args:?}");
        String::from_utf8_lossy(&out.stdout).trim().to_owned()
    };
    git(&["init", "-q", "-b", "main"]);
    git(&["config", "user.name", "T"]);
    git(&["config", "user.email", "t@example.com"]);
    std::fs::write(dir.join("a"), "a").unwrap();
    git(&["add", "a"]);
    git(&["commit", "-qm", "a"]);
    let repo = mixtape_git::Repo::open(&dir).unwrap();
    assert_eq!(repo.remote_url().unwrap(), None);
    git(&["remote", "add", "origin", "https://git.example/r.git"]);
    assert_eq!(
        repo.remote_url().unwrap().as_deref(),
        Some("https://git.example/r.git")
    );
    let (commit, tree) = repo.head().unwrap();
    assert_eq!(commit, git(&["rev-parse", "HEAD"]));
    assert_eq!(tree, git(&["rev-parse", "HEAD^{tree}"]));
}

use std::os::unix::ffi::OsStrExt as _;

fn run_git(dir: &std::path::Path, args: &[&str]) -> String {
    let out = std::process::Command::new("git")
        .args(args)
        .current_dir(dir)
        .output()
        .unwrap();
    assert!(
        out.status.success(),
        "{args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout).trim().to_owned()
}

/// A source repo with two commits of file `a` ("one", then "two"), and their ids.
fn two_commits(src: &std::path::Path) -> (String, String) {
    let git = run_git;
    std::fs::create_dir_all(src).unwrap();
    git(src, &["init", "-q", "-b", "main"]);
    git(src, &["config", "user.name", "T"]);
    git(src, &["config", "user.email", "t@example.com"]);
    std::fs::write(src.join("a"), "one").unwrap();
    git(src, &["add", "a"]);
    git(src, &["commit", "-qm", "one"]);
    let first = git(src, &["rev-parse", "HEAD"]);
    std::fs::write(src.join("a"), "two").unwrap();
    git(src, &["commit", "-qam", "two"]);
    (first, git(src, &["rev-parse", "HEAD"]))
}

/// Makes a path in a sealed copy writable again, as an older mixtaped left its copies.
fn unseal(path: &std::path::Path) {
    use std::os::unix::fs::PermissionsExt as _;
    let mode = std::fs::symlink_metadata(path)
        .unwrap()
        .permissions()
        .mode();
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(mode | 0o200)).unwrap();
}

/// Gives every folder under a path its write bit back when dropped, so the temp folder
/// holding a sealed copy can be removed.
struct Unseal(std::path::PathBuf);

impl Drop for Unseal {
    fn drop(&mut self) {
        let mut dirs = vec![self.0.clone()];
        while let Some(d) = dirs.pop() {
            if std::fs::symlink_metadata(&d).is_ok_and(|m| m.is_dir()) {
                unseal(&d);
                dirs.extend(
                    std::fs::read_dir(&d)
                        .into_iter()
                        .flatten()
                        .flatten()
                        .map(|e| e.path()),
                );
            }
        }
    }
}

/// A copy of a two-commit source, checked out at the first commit.
fn copy_at_first(tmp: &std::path::Path) -> (std::path::PathBuf, mixtape_git::Repo, String, String) {
    let src = tmp.join("src");
    let (first, second) = two_commits(&src);
    let copy = tmp.join("cache/src");
    let repo = mixtape_git::Repo::clone_or_open(src.to_str().unwrap(), &copy).unwrap();
    repo.fetch_commit(&second).unwrap();
    repo.checkout_detached(&first, |_| Ok(())).unwrap();
    (copy, repo, first, second)
}

/// What a checkout offered to keep: each path with the bytes it holds.
type Offered = std::cell::RefCell<Vec<(Vec<u8>, Vec<u8>)>>;

fn offer(offered: &Offered) -> impl FnMut(&[mixtape_git::LocalChange]) -> Result<(), String> + '_ {
    move |changes| {
        for c in changes {
            let bytes = match &c.content {
                mixtape_git::Content::OnDisk(p) => std::fs::read(p).unwrap(),
                mixtape_git::Content::InGit { bytes, .. } => bytes.clone(),
            };
            offered
                .borrow_mut()
                .push((c.path.as_os_str().as_encoded_bytes().to_vec(), bytes));
        }
        Ok(())
    }
}

#[test]
fn a_client_copy_follows_a_pinned_commit() {
    let tmp = tempfile::tempdir().unwrap();
    let _unseal = Unseal(tmp.path().to_path_buf());
    let (copy, repo, first, second) = copy_at_first(tmp.path());
    let git = run_git;
    assert_eq!(std::fs::read_to_string(copy.join("a")).unwrap(), "one");
    // Files and folders are read-only: no edit, new file, rename or delete gets in.
    assert!(std::fs::write(copy.join("a"), "edited").is_err());
    assert!(std::fs::write(copy.join("new"), "x").is_err());
    assert!(std::fs::rename(copy.join("a"), copy.join("b")).is_err());
    assert!(std::fs::remove_file(copy.join("a")).is_err());

    // To the next commit, nothing to keep.
    let offered = Offered::default();
    repo.checkout_detached(&second, offer(&offered)).unwrap();
    assert_eq!(std::fs::read_to_string(copy.join("a")).unwrap(), "two");
    assert!(offered.borrow().is_empty());

    // Already there and untouched: nothing is written, not even the index or the config.
    let written = |p: &str| std::fs::metadata(copy.join(p)).unwrap().modified().unwrap();
    let (index, config) = (written(".git/index"), written(".git/config"));
    std::thread::sleep(std::time::Duration::from_millis(20));
    let repo = mixtape_git::Repo::clone_or_open(
        git(&copy, &["remote", "get-url", "origin"]).as_str(),
        &copy,
    )
    .unwrap();
    repo.checkout_detached(&second, |_| Err("nothing to keep".into()))
        .unwrap();
    assert_eq!(
        (written(".git/index"), written(".git/config")),
        (index, config)
    );

    // A keep that refuses leaves everything as it is.
    unseal(&copy.join("a"));
    std::fs::write(copy.join("a"), "edited").unwrap();
    let refused = repo.checkout_detached(&second, |_| Err("no room".to_owned()));
    assert!(
        matches!(&refused, Err(mixtape_git::GitError::NotKept(e)) if e == "no room"),
        "{refused:?}"
    );
    assert_eq!(std::fs::read_to_string(copy.join("a")).unwrap(), "edited");
    let offered = Offered::default();
    repo.checkout_detached(&second, offer(&offered)).unwrap();
    assert_eq!(
        offered.borrow().as_slice(),
        [(b"a".to_vec(), b"edited".to_vec())]
    );
    assert_eq!(std::fs::read_to_string(copy.join("a")).unwrap(), "two");
    assert!(repo.checkout_detached("--help", |_| Ok(())).is_err());
    assert!(mixtape_git::Repo::clone_or_open("--upload-pack=x", &tmp.path().join("bad")).is_err());
    let _ = first;
}

#[test]
fn what_only_git_holds_in_a_copy_is_offered_too() {
    let tmp = tempfile::tempdir().unwrap();
    let _unseal = Unseal(tmp.path().to_path_buf());
    let (copy, repo, first, _) = copy_at_first(tmp.path());
    let git = |args: &[&str]| {
        run_git(
            &copy,
            &[
                &["-c", "user.name=T", "-c", "user.email=t@example.com"][..],
                args,
            ]
            .concat(),
        )
    };
    // A commit made in the copy: HEAD moves there and the working tree matches it.
    unseal(&copy);
    unseal(&copy.join("a"));
    std::fs::write(copy.join("a"), "committed").unwrap();
    git(&["commit", "-qam", "mine"]);
    // A file staged and then deleted: only the index holds it.
    std::fs::write(copy.join("staged"), "staged only").unwrap();
    git(&["add", "staged"]);
    std::fs::remove_file(copy.join("staged")).unwrap();
    // A name that isn't UTF-8, where the file system allows one (macOS's don't).
    let odd = copy.join(std::ffi::OsStr::from_bytes(b"notes-\xff.md"));
    let odd_made = std::fs::write(&odd, "odd").is_ok();
    assert!(odd_made || cfg!(target_os = "macos"));

    let offered = Offered::default();
    repo.checkout_detached(&first, offer(&offered)).unwrap();
    let mut got = offered.borrow().clone();
    got.sort();
    let mut want = vec![
        (b"a".to_vec(), b"committed".to_vec()),
        (b"staged".to_vec(), b"staged only".to_vec()),
    ];
    if odd_made {
        want.insert(1, (b"notes-\xff.md".to_vec(), b"odd".to_vec()));
    }
    assert_eq!(got, want);
    assert_eq!(std::fs::read_to_string(copy.join("a")).unwrap(), "one");
    assert_eq!(
        run_git(&copy, &["rev-parse", "HEAD"]),
        first,
        "back at the commit Mixtape checked out"
    );
    assert!(std::fs::symlink_metadata(&odd).is_err());
}

#[test]
fn nothing_written_while_changes_are_kept_reaches_the_old_tree() {
    let tmp = tempfile::tempdir().unwrap();
    let _unseal = Unseal(tmp.path().to_path_buf());
    let (copy, repo, _, second) = copy_at_first(tmp.path());
    unseal(&copy);
    std::fs::write(copy.join("first"), "FIRST").unwrap();
    let late = |changes: &[mixtape_git::LocalChange]| {
        assert_eq!(changes.len(), 1);
        // The copy's path is empty while its old tree is kept: a save there fails.
        assert!(std::fs::write(copy.join("late"), "LATE").is_err());
        Ok(())
    };
    repo.checkout_detached(&second, late).unwrap();
    assert!(!copy.join("late").exists() && !copy.join("first").exists());
}

#[test]
fn a_stale_lock_is_cleared_and_an_interrupted_run_is_put_back() {
    let tmp = tempfile::tempdir().unwrap();
    let _unseal = Unseal(tmp.path().to_path_buf());
    let (copy, repo, _, second) = copy_at_first(tmp.path());
    let lock = copy.join(".git/index.lock");
    std::fs::write(&lock, "").unwrap();
    assert!(
        repo.checkout_detached(&second, |_| Ok(())).is_err(),
        "a fresh lock may be in use"
    );
    assert_eq!(
        std::fs::read_to_string(copy.join("a")).unwrap(),
        "one",
        "left as it was"
    );
    let old =
        std::time::SystemTime::now() - mixtape_git::STALE_LOCK - std::time::Duration::from_secs(1);
    std::fs::File::options()
        .write(true)
        .open(&lock)
        .unwrap()
        .set_modified(old)
        .unwrap();
    repo.checkout_detached(&second, |_| Ok(())).unwrap();
    assert_eq!(std::fs::read_to_string(copy.join("a")).unwrap(), "two");

    // A run killed with the old tree aside: it goes back, and is kept next time.
    let aside = copy.with_file_name(".src.mixtape-1-0");
    unseal(&copy);
    std::fs::rename(&copy, &aside).unwrap();
    let said = mixtape_git::Repo::recover(&copy, |_| Ok(()));
    assert!(
        matches!(&said[..], [mixtape_git::Recovered::PutBack(p)] if *p == aside),
        "{said:?}"
    );
    assert_eq!(std::fs::read_to_string(copy.join("a")).unwrap(), "two");
    assert!(std::fs::symlink_metadata(&aside).is_err());
}

#[test]
fn upstream_and_waiting_commits() {
    let tmp = tempfile::tempdir().unwrap();
    let bare = tmp.path().join("remote.git");
    let dir = tmp.path().join("work");
    let git = |at: &std::path::Path, args: &[&str]| {
        let out = std::process::Command::new("git")
            .args(args)
            .current_dir(at)
            .output()
            .unwrap();
        assert!(
            out.status.success(),
            "{args:?}: {}",
            String::from_utf8_lossy(&out.stderr)
        );
        String::from_utf8_lossy(&out.stdout).trim().to_owned()
    };
    std::fs::create_dir_all(&bare).unwrap();
    git(&bare, &["init", "-q", "--bare", "-b", "main"]);
    std::fs::create_dir_all(&dir).unwrap();
    git(&dir, &["init", "-q", "-b", "main"]);
    git(&dir, &["config", "user.name", "T"]);
    git(&dir, &["config", "user.email", "t@example.com"]);
    git(&dir, &["commit", "-q", "--allow-empty", "-m", "one"]);
    let repo = mixtape_git::Repo::open(&dir).unwrap();
    assert_eq!(repo.upstream_head().unwrap(), None);
    git(&dir, &["remote", "add", "origin", bare.to_str().unwrap()]);
    git(&dir, &["push", "-q", "-u", "origin", "main"]);
    let one = git(&dir, &["rev-parse", "HEAD"]);
    git(&dir, &["commit", "-q", "--allow-empty", "-m", "two"]);
    let (up, _) = repo.upstream_head().unwrap().unwrap();
    assert_eq!(up, one, "the upstream is what machines can fetch");
    assert_eq!(repo.commits_since(&one).unwrap(), Some(1));
    assert_eq!(repo.commits_since(&"0".repeat(40)).unwrap(), None);
}

#[test]
fn restore_puts_paths_back_as_head_has_them() {
    let dir = fixture();
    let p = dir.path();
    fs::create_dir_all(p.join("skills/kept")).unwrap();
    fs::write(p.join("skills/kept/SKILL.md"), "kept\n").unwrap();
    sh(p, &["add", "."]);
    sh(p, &["commit", "--quiet", "-m", "add kept"]);
    // A half-done change: a tracked folder deleted, a new one written and staged.
    fs::remove_dir_all(p.join("skills/kept")).unwrap();
    fs::create_dir_all(p.join("skills/new")).unwrap();
    fs::write(p.join("skills/new/SKILL.md"), "new\n").unwrap();
    sh(p, &["add", "skills/new"]);
    fs::write(p.join("b.md"), "b dirty\n").unwrap();

    let repo = Repo::open(p).unwrap();
    repo.restore_paths(&[Path::new("skills/kept"), Path::new("skills/new")])
        .unwrap();

    assert_eq!(
        fs::read_to_string(p.join("skills/kept/SKILL.md")).unwrap(),
        "kept\n"
    );
    assert!(!p.join("skills/new").exists());
    assert_eq!(sh(p, &["status", "--porcelain"]), " M b.md\n");
}

#[test]
fn commits_a_folder_move_as_one_commit_and_leaves_the_rest() {
    let dir = fixture();
    let p = dir.path();
    fs::create_dir_all(p.join("skills/old")).unwrap();
    fs::write(p.join("skills/old/SKILL.md"), "old\n").unwrap();
    sh(p, &["add", "."]);
    sh(p, &["commit", "--quiet", "-m", "add old"]);
    // Move skills/old to skills/new, with unrelated staged and unstaged changes around.
    fs::create_dir_all(p.join("skills/new")).unwrap();
    fs::rename(p.join("skills/old/SKILL.md"), p.join("skills/new/SKILL.md")).unwrap();
    fs::remove_dir(p.join("skills/old")).unwrap();
    fs::write(p.join("b.md"), "b dirty\n").unwrap();
    fs::write(p.join("c.md"), "c staged\n").unwrap();
    sh(p, &["add", "c.md"]);

    let repo = Repo::open(p).unwrap();
    repo.commit_paths(
        &[Path::new("skills/old"), Path::new("skills/new")],
        "Move old",
        Some("main"),
    )
    .unwrap();

    let files = sh(
        p,
        &["show", "--no-renames", "--name-only", "--format=", "HEAD"],
    );
    assert!(
        files.contains("skills/old/SKILL.md") && files.contains("skills/new/SKILL.md"),
        "{files}"
    );
    assert!(
        !files.contains("b.md") && !files.contains("c.md"),
        "{files}"
    );
    let status = sh(p, &["status", "--porcelain"]);
    assert!(
        status.contains(" M b.md") && status.contains("M  c.md"),
        "{status}"
    );
    assert!(matches!(
        repo.commit_paths(&[Path::new("skills/new")], "again", None),
        Err(GitError::NothingToCommit)
    ));
    assert!(matches!(
        repo.commit_paths(&[Path::new("../x")], "bad", None),
        Err(GitError::InvalidPath(_))
    ));
}

#[test]
fn a_named_path_that_was_never_written_does_not_fail_the_commit() {
    let dir = fixture();
    let p = dir.path();
    fs::write(p.join("a.md"), "a v2\n").unwrap();
    let repo = Repo::open(p).unwrap();
    // A change may name a file it could write (the placements file) but didn't.
    repo.commit_paths(
        &[Path::new("a.md"), Path::new("mixtape/placements.toml")],
        "Edit a",
        None,
    )
    .unwrap();
    assert_eq!(files_in(p, "HEAD").trim(), "a.md");
}

#[test]
fn reads_what_changed_between_two_commits() {
    let dir = fixture();
    let p = dir.path();
    let repo = Repo::open(p).unwrap();
    let base = sh(p, &["rev-parse", "HEAD"]).trim().to_owned();
    fs::write(p.join("a.md"), "a v2\n").unwrap();
    fs::remove_file(p.join("b.md")).unwrap();
    fs::create_dir_all(p.join("hooks/guard")).unwrap();
    fs::write(p.join("hooks/guard/run.sh"), "echo hi\n").unwrap();
    // Made through Mixtape, with a subject that doesn't say so: the trailer does.
    repo.commit_paths(
        &[Path::new("a.md"), Path::new("b.md"), Path::new("hooks")],
        "Bring a into Mixtape from elsewhere",
        None,
    )
    .unwrap();
    fs::write(p.join("c.md"), "c v2\n").unwrap();
    sh(p, &["commit", "--quiet", "-am", "by hand"]);
    let head = sh(p, &["rev-parse", "HEAD"]).trim().to_owned();

    let mut changed = repo.changed_paths(Some(&base), &head).unwrap();
    changed.sort_by(|a, b| a.path.cmp(&b.path));
    let got: Vec<_> = changed
        .iter()
        .map(|c| (c.change, c.path.as_str()))
        .collect();
    assert_eq!(
        got,
        vec![
            (mixtape_git::Change::Modified, "a.md"),
            (mixtape_git::Change::Deleted, "b.md"),
            (mixtape_git::Change::Modified, "c.md"),
            (mixtape_git::Change::Added, "hooks/guard/run.sh"),
        ]
    );
    let all = repo.changed_paths(None, &head).unwrap();
    assert!(all.iter().all(|c| c.change == mixtape_git::Change::Added));
    assert_eq!(all.len(), 3, "{all:?}");

    assert_eq!(
        repo.file_at(&head, "hooks/guard/run.sh", 1024)
            .unwrap()
            .unwrap(),
        b"echo hi\n"
    );
    assert!(
        repo.file_at(&base, "hooks/guard/run.sh", 1024)
            .unwrap()
            .is_none()
    );
    assert!(
        repo.file_at(&head, "hooks", 1024).unwrap().is_none(),
        "a folder"
    );
    assert!(matches!(
        repo.file_at(&head, "hooks/guard/run.sh", 3),
        Err(GitError::TooLarge(..))
    ));
    assert!(repo.file_at(&head, "../x", 1024).is_err());
    assert_eq!(
        repo.tree_entries(&head, "hooks/guard").unwrap(),
        vec![("100644".to_owned(), "hooks/guard/run.sh".to_owned())]
    );
    assert_eq!(
        repo.mode_at(&head, "hooks/guard/run.sh")
            .unwrap()
            .as_deref(),
        Some("100644")
    );
    let diff = repo.diff(&base, &head, "a.md").unwrap();
    assert!(
        diff.contains("-a.md v1") && diff.contains("+a v2"),
        "{diff}"
    );

    let commits = repo.commits_between(&base, &head).unwrap();
    let subjects: Vec<_> = commits.iter().map(|c| c.1.as_str()).collect();
    assert_eq!(
        subjects,
        vec!["by hand", "Bring a into Mixtape from elsewhere"]
    );
    // Commits Mixtape makes carry its trailer whatever their subject; the owner's don't.
    let by_mixtape: Vec<bool> = commits.iter().map(|c| c.2).collect();
    assert_eq!(by_mixtape, vec![false, true]);
    assert_eq!(repo.paths_in_commit(&commits[0].0).unwrap(), vec!["c.md"]);
    assert!(repo.has_commit(&base));
    assert!(!repo.has_commit(&"0".repeat(40)));
    assert!(
        repo.changed_paths(Some("HEAD"), &head).is_err(),
        "only full ids"
    );
}

#[test]
fn a_checkout_holds_the_committed_bytes_whatever_the_attributes_say() {
    let tmp = tempfile::tempdir().unwrap();
    let src = tmp.path().join("src");
    fs::create_dir_all(&src).unwrap();
    sh(&src, &["init", "-q", "-b", "main"]);
    sh(&src, &["config", "user.name", "T"]);
    sh(&src, &["config", "user.email", "t@example.invalid"]);
    fs::write(
        src.join(".gitattributes"),
        "mcp.toml filter=lfs\nrun.sh text eol=crlf\nhook.toml filter=mine ident\n",
    )
    .unwrap();
    fs::write(src.join("mcp.toml"), "version = 1\n").unwrap();
    fs::write(src.join("run.sh"), "#!/bin/sh\nexit 0\n").unwrap();
    fs::write(src.join("hook.toml"), "id = \"$Id$\"\nrun = \"a\"\n").unwrap();
    sh(&src, &["add", "-A"]);
    sh(&src, &["commit", "-qm", "one"]);
    let head = sh(&src, &["rev-parse", "HEAD"]).trim().to_owned();

    let copy = tmp.path().join("copy");
    let repo = Repo::clone_or_open(src.to_str().unwrap(), &copy).unwrap();
    // The copy's own config defines a smudge filter that would rewrite the file.
    sh(&copy, &["config", "filter.lfs.smudge", "sed s/1/2/"]);
    sh(&copy, &["config", "filter.lfs.process", ""]);
    // And any other filter, line-ending conversion or keyword expansion.
    sh(&copy, &["config", "filter.mine.smudge", "sed s/a/b/"]);
    sh(&copy, &["config", "core.autocrlf", "true"]);
    repo.fetch_commit(&head).unwrap();
    repo.checkout_detached(&head, |_| Ok(())).unwrap();
    // Exactly the blob the commit holds (where git-lfs is installed, its pointer).
    for file in ["mcp.toml", "run.sh", "hook.toml"] {
        let blob = sh(&src, &["cat-file", "-p", &format!("HEAD:{file}")]);
        assert_eq!(fs::read_to_string(copy.join(file)).unwrap(), blob, "{file}");
    }
}

#[test]
fn says_whether_a_path_holds_anything_git_ignores() {
    let dir = fixture();
    let p = dir.path();
    fs::write(p.join(".gitignore"), "*.env\nstash/\n").unwrap();
    fs::create_dir_all(p.join("hook")).unwrap();
    fs::write(p.join("hook/run.sh"), "#!/bin/sh\n").unwrap();
    sh(p, &["add", "-A"]);
    sh(p, &["commit", "-q", "-m", "hook"]);
    let repo = Repo::open(p).unwrap();
    assert!(!repo.has_ignored(Path::new("hook")).unwrap());
    fs::write(p.join("hook/token.env"), "secret\n").unwrap();
    assert!(repo.has_ignored(Path::new("hook")).unwrap());
    assert!(repo.has_ignored(Path::new("hook/token.env")).unwrap());
    assert!(!repo.has_ignored(Path::new("hook/run.sh")).unwrap());
    fs::create_dir_all(p.join("stash")).unwrap();
    fs::write(p.join("stash/notes.md"), "only here\n").unwrap();
    assert!(repo.has_ignored(Path::new("stash")).unwrap());
    assert!(!repo.has_ignored(Path::new("missing")).unwrap());
    assert!(repo.has_ignored(Path::new("../x")).is_err());
}

#[test]
fn file_at_errors_when_a_listed_blob_is_missing() {
    let dir = fixture();
    let p = dir.path();
    let head = sh(p, &["rev-parse", "HEAD"]).trim().to_owned();
    let blob = sh(p, &["rev-parse", "HEAD:a.md"]).trim().to_owned();
    fs::remove_file(p.join(".git/objects").join(&blob[..2]).join(&blob[2..])).unwrap();
    let repo = Repo::open(p).unwrap();
    assert!(matches!(
        repo.file_at(&head, "a.md", 1024),
        Err(GitError::Command { .. })
    ));
}

/// The objects `git rev-list --objects` lists for `rev`, without names.
fn objects(dir: &Path, rev: &str) -> std::collections::BTreeSet<String> {
    sh(dir, &["rev-list", "--objects", "--no-object-names", rev])
        .lines()
        .map(str::to_owned)
        .collect()
}

/// Every object a repo holds, packed or loose.
fn all_objects(dir: &Path) -> std::collections::BTreeSet<String> {
    sh(
        dir,
        &[
            "cat-file",
            "--batch-all-objects",
            "--batch-check=%(objectname)",
        ],
    )
    .lines()
    .map(str::to_owned)
    .collect()
}

#[test]
fn a_tree_travels_as_a_pack_without_history() {
    use std::io::Read as _;
    use std::os::unix::fs::{PermissionsExt as _, symlink};
    let src = fixture();
    let p = src.path();
    let older = sh(p, &["rev-parse", "HEAD"]).trim().to_owned();
    fs::create_dir_all(p.join("hooks/guard")).unwrap();
    fs::write(p.join("hooks/guard/run.sh"), "#!/bin/sh\nexit 0\n").unwrap();
    fs::set_permissions(
        p.join("hooks/guard/run.sh"),
        fs::Permissions::from_mode(0o755),
    )
    .unwrap();
    symlink("a.md", p.join("link.md")).unwrap();
    sh(p, &["add", "-A"]);
    sh(p, &["commit", "--quiet", "-m", "second"]);
    let tree = sh(p, &["rev-parse", "HEAD^{tree}"]).trim().to_owned();

    let hub = Repo::open(p).unwrap();
    assert!(hub.has_tree(&tree));
    hub.validate_tree(&tree, mixtape_git::TreeLimits::DEFAULT)
        .unwrap();
    let mut pack = Vec::new();
    hub.pack_tree(&tree, mixtape_git::MAX_PACK_BYTES)
        .unwrap()
        .read_to_end(&mut pack)
        .unwrap();

    // TreePack enforces its byte cap while streaming.
    let mut too_small = Vec::new();
    assert!(
        hub.pack_tree(&tree, 16)
            .unwrap()
            .read_to_end(&mut too_small)
            .is_err(),
        "pack_tree stops past max_bytes"
    );

    let tmp = tempfile::tempdir().unwrap();
    let dir = tmp.path().join("copy");
    let copy = Repo::init_or_open(&dir).unwrap();
    assert!(!copy.has_tree(&tree));
    assert!(
        copy.import_pack(&mut &pack[..], 16).is_err(),
        "over the limit"
    );
    copy.import_verified_pack(
        &mut &pack[..],
        &tree,
        1 << 20,
        mixtape_git::TreeLimits::DEFAULT,
    )
    .unwrap();
    assert!(copy.has_tree(&tree));
    // Exactly the tree: no commit, so neither the pinned commit nor an older one.
    assert_eq!(all_objects(&dir), objects(p, &tree));
    assert!(!copy.has_commit(&older));

    let commit = copy.commit_for_tree(&tree).unwrap();
    assert_eq!(
        copy.commit_for_tree(&tree).unwrap(),
        commit,
        "same tree, same commit"
    );
    assert_eq!(copy.tree_of(&commit).unwrap(), tree);
    copy.checkout_detached(&commit, |_| Ok(())).unwrap();
    assert_eq!(
        sh(&dir, &["ls-files", "-s", "hooks/guard/run.sh", "link.md"])
            .lines()
            .map(|l| l.split(' ').next().unwrap().to_owned())
            .collect::<Vec<_>>(),
        ["100755", "120000"]
    );
    let mode = fs::metadata(dir.join("hooks/guard/run.sh"))
        .unwrap()
        .permissions()
        .mode();
    assert_eq!(mode & 0o111, 0o111, "the script is executable");
    assert_eq!(mode & 0o222, 0, "the checked out copy is read-only");
    assert_eq!(
        fs::read_link(dir.join("link.md")).unwrap(),
        Path::new("a.md")
    );
    assert_eq!(sh(&dir, &["status", "--porcelain"]), "");
    assert_eq!(sh(&dir, &["remote"]), "", "no remote");
    assert!(Repo::init_or_open(&dir).is_ok(), "opens again");
}

#[test]
fn a_tree_with_missing_contents_does_not_count() {
    let src = fixture();
    let p = src.path();
    let tree = sh(p, &["rev-parse", "HEAD^{tree}"]).trim().to_owned();
    let raw = Command::new("git")
        .current_dir(p)
        .args(["cat-file", "tree", &tree])
        .output()
        .unwrap()
        .stdout;
    let tmp = tempfile::tempdir().unwrap();
    let copy = Repo::init_or_open(&tmp.path().join("copy")).unwrap();
    let mut hash = Command::new("git")
        .current_dir(copy.root())
        .args(["hash-object", "-t", "tree", "-w", "--stdin"])
        .stdin(std::process::Stdio::piped())
        .stdout(std::process::Stdio::piped())
        .spawn()
        .unwrap();
    std::io::Write::write_all(&mut hash.stdin.take().unwrap(), &raw).unwrap();
    assert!(hash.wait().unwrap().success());
    assert!(!copy.has_tree(&tree), "the tree alone, without its files");
    assert!(!copy.has_tree("--all"));
    let commit = sh(p, &["rev-parse", "HEAD"]).trim().to_owned();
    assert!(
        !Repo::open(p).unwrap().has_tree(&commit),
        "a commit isn't a tree"
    );
}

#[test]
fn a_copy_without_a_remote_gets_one_added_later() {
    let src = fixture();
    let tmp = tempfile::tempdir().unwrap();
    let dir = tmp.path().join("copy");
    let copy = Repo::init_or_open(&dir).unwrap();
    let remote = src.path().to_str().unwrap();
    let same = Repo::clone_or_open(remote, &dir).unwrap();
    assert_eq!(sh(&dir, &["remote", "get-url", "origin"]).trim(), remote);
    let head = sh(src.path(), &["rev-parse", "HEAD"]).trim().to_owned();
    same.fetch_commit(&head).unwrap();
    assert!(copy.has_commit(&head));
    assert!(copy.set_origin("--upload-pack=x").is_err());
}

/// The tree a fixture commits after `build` makes its files.
fn committed_tree(build: impl FnOnce(&Path)) -> (TempDir, String) {
    let src = fixture();
    build(src.path());
    sh(src.path(), &["add", "-A"]);
    sh(src.path(), &["commit", "-q", "-m", "case"]);
    let tree = sh(src.path(), &["rev-parse", "HEAD^{tree}"])
        .trim()
        .to_owned();
    (src, tree)
}

/// A tree built straight through git's index so case-colliding entries can be created on
/// case-insensitive filesystems (macOS APFS) as well as Linux.
fn index_tree(entries: &[(&str, &str)]) -> (TempDir, String) {
    let src = fixture();
    let blob = src.path().join(".git/mixtape-test-blob");
    for (rel, content) in entries {
        fs::write(&blob, content).unwrap();
        let oid = sh(src.path(), &["hash-object", "-w", ".git/mixtape-test-blob"])
            .trim()
            .to_owned();
        sh(
            src.path(),
            &[
                "-c",
                "core.ignorecase=false",
                "update-index",
                "--add",
                "--cacheinfo",
                &format!("100644,{oid},{rel}"),
            ],
        );
    }
    let _ = fs::remove_file(&blob);
    let tree = sh(src.path(), &["-c", "core.ignorecase=false", "write-tree"])
        .trim()
        .to_owned();
    (src, tree)
}

#[test]
fn validate_tree_refuses_paths_that_collide_when_case_is_ignored() {
    use mixtape_git::TreeLimits;
    let refused = |entries: &[(&str, &str)]| {
        let (src, tree) = index_tree(entries);
        let repo = Repo::open(src.path()).unwrap();
        match repo.validate_tree(&tree, TreeLimits::DEFAULT) {
            Err(GitError::UnsafeTree(why)) => why,
            other => panic!("expected a refusal, got {other:?}"),
        }
    };
    // Two skill folders a Mac would check out as one.
    let why = refused(&[
        ("skills/Foo/SKILL.md", "skills/Foo"),
        ("skills/foo/SKILL.md", "skills/foo"),
    ]);
    assert!(why.contains("ignores case"), "{why}");
    // Two files differing only in case.
    refused(&[("README.md", "a"), ("readme.md", "b")]);
    // A file and a folder of the same name, either way round.
    refused(&[("Docs", "a"), ("docs/x.md", "b")]);
    refused(&[("Docs/deep/x.md", "a"), ("docs", "b")]);

    // Names that merely share a prefix, or folders of different case at different
    // depths, are fine.
    let (src, tree) = index_tree(&[
        ("skills/foo/SKILL.md", "a"),
        ("skills/foo-bar/SKILL.md", "b"),
        ("Notes/foo/x.md", "c"),
    ]);
    let repo = Repo::open(src.path()).unwrap();
    repo.validate_tree(&tree, TreeLimits::DEFAULT).unwrap();
}

#[test]
fn validate_tree_follows_chained_links_as_a_case_insensitive_filesystem_would() {
    use mixtape_git::TreeLimits;
    use std::os::unix::fs::symlink;
    // On APFS `X` opens the link `x`, which climbs to the root; two more `..` leave it.
    let (src, tree) = committed_tree(|root| {
        fs::create_dir_all(root.join("sub")).unwrap();
        symlink("..", root.join("sub/x")).unwrap();
        symlink("X/../..", root.join("sub/s")).unwrap();
    });
    let repo = Repo::open(src.path()).unwrap();
    assert!(
        matches!(
            repo.validate_tree(&tree, TreeLimits::DEFAULT),
            Err(GitError::UnsafeTree(ref why)) if why.contains("escapes the tree")
        ),
        "a mixed-case chain out of the tree is refused"
    );

    // The same shape that stays inside is fine.
    let (src, tree) = committed_tree(|root| {
        fs::create_dir_all(root.join("sub/deeper")).unwrap();
        fs::write(root.join("sub/deeper/keep.md"), "x").unwrap();
        symlink("deeper", root.join("sub/x")).unwrap();
        symlink("X/..", root.join("sub/s")).unwrap();
    });
    let repo = Repo::open(src.path()).unwrap();
    repo.validate_tree(&tree, TreeLimits::DEFAULT).unwrap();
}

#[test]
fn validate_tree_rejects_unsafe_symlinks_and_gitlinks() {
    use mixtape_git::TreeLimits;
    use std::os::unix::fs::symlink;

    // 1. Absolute symlink target is rejected.
    let src = fixture();
    symlink("/etc/passwd", src.path().join("abs.md")).unwrap();
    sh(src.path(), &["add", "-A"]);
    sh(src.path(), &["commit", "-q", "-m", "abs symlink"]);
    let tree = sh(src.path(), &["rev-parse", "HEAD^{tree}"])
        .trim()
        .to_owned();
    let repo = Repo::open(src.path()).unwrap();
    assert!(matches!(
        repo.validate_tree(&tree, TreeLimits::DEFAULT),
        Err(GitError::UnsafeTree(_))
    ));

    // 2. Relative symlink escaping the tree is rejected.
    let src = fixture();
    fs::create_dir_all(src.path().join("skills/a")).unwrap();
    symlink("../../../etc/passwd", src.path().join("skills/a/leak.md")).unwrap();
    sh(src.path(), &["add", "-A"]);
    sh(src.path(), &["commit", "-q", "-m", "escape symlink"]);
    let tree = sh(src.path(), &["rev-parse", "HEAD^{tree}"])
        .trim()
        .to_owned();
    let repo = Repo::open(src.path()).unwrap();
    assert!(matches!(
        repo.validate_tree(&tree, TreeLimits::DEFAULT),
        Err(GitError::UnsafeTree(_))
    ));

    // 3. Chained symlink escaping the tree is rejected.
    let src = fixture();
    fs::create_dir_all(src.path().join("a")).unwrap();
    symlink("..", src.path().join("a/up")).unwrap();
    symlink("a/up/../outside", src.path().join("chain")).unwrap();
    sh(src.path(), &["add", "-A"]);
    sh(src.path(), &["commit", "-q", "-m", "chained escape"]);
    let tree = sh(src.path(), &["rev-parse", "HEAD^{tree}"])
        .trim()
        .to_owned();
    let repo = Repo::open(src.path()).unwrap();
    assert!(matches!(
        repo.validate_tree(&tree, TreeLimits::DEFAULT),
        Err(GitError::UnsafeTree(_))
    ));

    // 4. Symlink targeting `.git` is rejected.
    let src = fixture();
    symlink(".git/config", src.path().join("cfg")).unwrap();
    sh(src.path(), &["add", "-A"]);
    sh(src.path(), &["commit", "-q", "-m", "dotgit symlink"]);
    let tree = sh(src.path(), &["rev-parse", "HEAD^{tree}"])
        .trim()
        .to_owned();
    let repo = Repo::open(src.path()).unwrap();
    assert!(matches!(
        repo.validate_tree(&tree, TreeLimits::DEFAULT),
        Err(GitError::UnsafeTree(_))
    ));

    // 5. Gitlink (submodule mode 160000) is rejected.
    let src = fixture();
    let sub_oid = sh(src.path(), &["rev-parse", "HEAD"]).trim().to_owned();
    sh(
        src.path(),
        &[
            "update-index",
            "--add",
            "--cacheinfo",
            &format!("160000,{sub_oid},sub"),
        ],
    );
    sh(src.path(), &["commit", "-q", "-m", "gitlink"]);
    let tree = sh(src.path(), &["rev-parse", "HEAD^{tree}"])
        .trim()
        .to_owned();
    let repo = Repo::open(src.path()).unwrap();
    assert!(matches!(
        repo.validate_tree(&tree, TreeLimits::DEFAULT),
        Err(GitError::UnsafeTree(_))
    ));
}

#[test]
fn validate_tree_enforces_file_and_byte_caps() {
    use mixtape_git::TreeLimits;
    use std::os::unix::fs::symlink;

    // File count and byte caps are enforced, while a valid relative symlink passes.
    let src = fixture();
    fs::create_dir_all(src.path().join("skills/a")).unwrap();
    fs::write(src.path().join("skills/a/SKILL.md"), "0123456789abcdef").unwrap();
    symlink("a/SKILL.md", src.path().join("skills/alias.md")).unwrap();
    sh(src.path(), &["add", "-A"]);
    sh(src.path(), &["commit", "-q", "-m", "valid tree"]);
    let tree = sh(src.path(), &["rev-parse", "HEAD^{tree}"])
        .trim()
        .to_owned();
    let repo = Repo::open(src.path()).unwrap();
    repo.validate_tree(&tree, TreeLimits::DEFAULT).unwrap();
    assert!(matches!(
        repo.validate_tree(
            &tree,
            TreeLimits {
                max_files: 2,
                ..TreeLimits::DEFAULT
            }
        ),
        Err(GitError::UnsafeTree(_))
    ));
    assert!(matches!(
        repo.validate_tree(
            &tree,
            TreeLimits {
                max_bytes: 8,
                ..TreeLimits::DEFAULT
            }
        ),
        Err(GitError::TooLarge(_, _))
    ));
}

#[test]
fn import_verified_pack_leaves_live_copy_untouched_on_refusal() {
    use mixtape_git::TreeLimits;
    use std::io::Read as _;
    use std::os::unix::fs::symlink;

    let src = fixture();
    let good_tree = sh(src.path(), &["rev-parse", "HEAD^{tree}"])
        .trim()
        .to_owned();
    symlink("/etc/passwd", src.path().join("bad.md")).unwrap();
    sh(src.path(), &["add", "-A"]);
    sh(src.path(), &["commit", "-q", "-m", "bad"]);
    let bad_tree = sh(src.path(), &["rev-parse", "HEAD^{tree}"])
        .trim()
        .to_owned();

    let hub = Repo::open(src.path()).unwrap();
    let mut bad_pack = Vec::new();
    hub.pack_tree(&bad_tree, mixtape_git::MAX_PACK_BYTES)
        .unwrap()
        .read_to_end(&mut bad_pack)
        .unwrap();

    let tmp = tempfile::tempdir().unwrap();
    let copy_dir = tmp.path().join("knowledge");
    let copy = Repo::init_or_open(&copy_dir).unwrap();

    // Wrong tree hash -> WrongTree, zero packs installed, no staging dir left.
    assert!(matches!(
        copy.import_verified_pack(&mut &bad_pack[..], &good_tree, 1 << 20, TreeLimits::DEFAULT),
        Err(GitError::WrongTree)
    ));
    // Matching tree hash, but contains escaping symlink -> UnsafeTree, zero packs installed.
    assert!(matches!(
        copy.import_verified_pack(&mut &bad_pack[..], &bad_tree, 1 << 20, TreeLimits::DEFAULT),
        Err(GitError::UnsafeTree(_))
    ));
    assert_eq!(
        fs::read_dir(copy_dir.join(".git/objects/pack"))
            .unwrap()
            .count(),
        0
    );
    let siblings: Vec<_> = fs::read_dir(tmp.path())
        .unwrap()
        .flatten()
        .map(|e| e.file_name().to_string_lossy().into_owned())
        .collect();
    assert_eq!(siblings, vec!["knowledge"], "staging dirs are cleaned up");
}

#[test]
fn many_files_are_read_at_a_commit_in_one_go() {
    let dir = fixture();
    let p = dir.path();
    fs::create_dir_all(p.join("memory")).unwrap();
    // More than a pipe holds, so the request list itself must stream.
    let mut paths = Vec::new();
    for i in 0..3000 {
        let rel = format!("memory/note-with-a-long-name-{i:04}.md");
        fs::write(p.join(&rel), format!("note {i}\n")).unwrap();
        paths.push(rel);
    }
    fs::write(p.join("big.md"), "x".repeat(5000)).unwrap();
    fs::write(p.join("with space.md"), "spaced\n").unwrap();
    sh(p, &["add", "."]);
    sh(p, &["commit", "--quiet", "-m", "notes"]);
    let head = sh(p, &["rev-parse", "HEAD"]).trim().to_owned();
    // Changed after the commit: the commit's text is what's read.
    fs::write(p.join("a.md"), "changed\n").unwrap();
    let repo = Repo::open(p).unwrap();
    paths.extend(
        [
            "a.md",
            "big.md",
            "with space.md",
            "missing.md",
            "memory",
            "../x",
        ]
        .map(String::from),
    );
    let read = repo.files_at(&head, &paths, 1024, 1 << 20).unwrap();
    let files = &read.files;
    assert_eq!(files.len(), 3002, "every note, a.md and the spaced name");
    let text = |name: &str| {
        files
            .iter()
            .find(|(p, _)| p == name)
            .map(|(_, b)| String::from_utf8_lossy(b).into_owned())
    };
    assert_eq!(text("a.md").as_deref(), Some("a.md v1\n"));
    assert_eq!(text("with space.md").as_deref(), Some("spaced\n"));
    assert_eq!(
        text("memory/note-with-a-long-name-2999.md").as_deref(),
        Some("note 2999\n")
    );
    assert_eq!(text("big.md"), None, "larger than the limit");
    assert_eq!(text("memory"), None, "a folder is not a file");
    // What wasn't read is said, never dropped: the big file and the path that can't be
    // asked for. Missing files and folders aren't files there, so they aren't listed.
    assert_eq!(read.skipped, vec!["../x".to_owned(), "big.md".to_owned()]);
    let budget = repo.files_at(&head, &paths, 1024, 30).unwrap();
    assert!(budget.files.len() < 5, "the budget caps the bytes read");
    assert_eq!(
        budget.files.len() + budget.skipped.len(),
        3004,
        "every file is either read or listed as skipped"
    );
}

#[test]
fn commit_subject_reads_with_and_without_objects_session() {
    let dir = fixture();
    let p = dir.path();
    fs::write(p.join("note.md"), "hello\n").unwrap();
    sh(p, &["add", "-A"]);
    sh(
        p,
        &[
            "commit",
            "-q",
            "-m",
            "Edit memory deploy-notes in Mixtape\n\nMixtape-Change: hub",
        ],
    );
    let head = sh(p, &["rev-parse", "HEAD"]).trim().to_owned();
    let plain = Repo::open(p).unwrap();
    let batched = plain.with_objects();

    assert_eq!(
        plain.commit_subject(&head).unwrap().as_deref(),
        Some("Edit memory deploy-notes in Mixtape")
    );
    assert_eq!(
        batched.commit_subject(&head).unwrap().as_deref(),
        Some("Edit memory deploy-notes in Mixtape")
    );
    assert_eq!(
        batched
            .commit_subject("0000000000000000000000000000000000000000")
            .unwrap(),
        None
    );
}
