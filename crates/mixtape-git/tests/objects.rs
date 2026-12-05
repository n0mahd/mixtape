//! A repo handle with an object session ([`Repo::with_objects`]) answers exactly as one
//! without; the batched reads behind the hub's update review, `remote_info`, one status for
//! many paths, and packs that leave out what a copy already holds.

use std::fs;
use std::io::Read as _;
use std::path::Path;
use std::process::Command;

use mixtape_git::{Change, GitError, Repo, TreeLimits};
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
    String::from_utf8_lossy(&out.stdout).trim().to_owned()
}

fn fixture() -> TempDir {
    let dir = tempfile::tempdir().unwrap();
    let p = dir.path();
    sh(p, &["init", "--quiet", "--initial-branch=main"]);
    sh(p, &["config", "user.name", "Test"]);
    sh(p, &["config", "user.email", "test@example.invalid"]);
    sh(p, &["config", "commit.gpgsign", "false"]);
    fs::create_dir_all(p.join("skills/notes")).unwrap();
    fs::write(p.join("skills/notes/SKILL.md"), "notes v1\n").unwrap();
    fs::write(p.join("AGENTS.md"), "# Rules\n").unwrap();
    fs::write(p.join("big.md"), "x".repeat(5000)).unwrap();
    sh(p, &["add", "-A"]);
    sh(p, &["commit", "--quiet", "-m", "init"]);
    dir
}

fn commit(p: &Path, message: &str, edit: impl FnOnce(&Path)) -> String {
    edit(p);
    sh(p, &["add", "-A"]);
    sh(p, &["commit", "--quiet", "-m", message]);
    sh(p, &["rev-parse", "HEAD"])
}

#[test]
fn a_handle_with_a_session_reads_exactly_what_one_without_does() {
    let dir = fixture();
    let p = dir.path();
    let base = sh(p, &["rev-parse", "HEAD"]);
    let head = commit(p, "second\n\nMixtape-Change: hub", |p| {
        fs::write(p.join("skills/notes/SKILL.md"), "notes v2\n").unwrap();
        fs::remove_file(p.join("AGENTS.md")).unwrap();
        fs::create_dir_all(p.join("hooks/guard")).unwrap();
        fs::write(p.join("hooks/guard/run.sh"), "echo hi\n").unwrap();
    });
    let plain = Repo::open(p).unwrap();
    let batched = plain.with_objects();
    let missing = "0".repeat(40);
    for repo in [&plain, &batched] {
        assert!(repo.has_commit(&base) && repo.has_commit(&head));
        assert!(!repo.has_commit(&missing));
        assert_eq!(
            repo.tree_of(&head).unwrap(),
            sh(p, &["rev-parse", "HEAD^{tree}"])
        );
        assert!(repo.tree_of(&missing).is_err());
        assert_eq!(
            repo.file_at(&head, "skills/notes/SKILL.md", 1024).unwrap(),
            Some(b"notes v2\n".to_vec())
        );
        assert_eq!(repo.file_at(&head, "AGENTS.md", 1024).unwrap(), None);
        assert_eq!(repo.file_at(&head, "skills", 1024).unwrap(), None);
        assert_eq!(repo.file_at(&head, "nope/deeper.md", 1024).unwrap(), None);
        assert!(matches!(
            repo.file_at(&head, "big.md", 100),
            Err(GitError::TooLarge(..))
        ));
        assert!(repo.file_at(&missing, "AGENTS.md", 1024).is_err());
        let blob = sh(p, &["rev-parse", "HEAD:big.md"]);
        assert_eq!(repo.read_blob(&blob, 1 << 20).unwrap().len(), 5000);
        assert!(matches!(
            repo.read_blob(&blob, 10),
            Err(GitError::TooLarge(..))
        ));
        // After a refusal the session is still in step.
        assert_eq!(
            repo.file_at(&base, "AGENTS.md", 1024).unwrap(),
            Some(b"# Rules\n".to_vec())
        );
        let mut changed = repo.changed_paths(Some(&base), &head).unwrap();
        changed.sort_by(|a, b| a.path.cmp(&b.path));
        let got: Vec<_> = changed
            .iter()
            .map(|c| (c.change, c.path.as_str()))
            .collect();
        assert_eq!(
            got,
            vec![
                (Change::Deleted, "AGENTS.md"),
                (Change::Added, "hooks/guard/run.sh"),
                (Change::Modified, "skills/notes/SKILL.md"),
            ]
        );
        let read = repo
            .files_at(
                &head,
                &["big.md".to_owned(), "hooks/guard/run.sh".to_owned()],
                1024,
                1 << 20,
            )
            .unwrap();
        assert_eq!(read.files.len(), 1);
        assert_eq!(read.skipped, vec!["big.md".to_owned()]);
        let trailers = repo.commit_change_trailers(&base, &head, 8).unwrap();
        assert_eq!(trailers, vec![(head.clone(), vec!["hub".to_owned()])]);
        assert!(
            repo.commit_change_trailers(&head, &base, 8).is_err(),
            "head isn't an ancestor of base"
        );
        assert_eq!(
            repo.commit_change_trailers(&head, &head, 8).unwrap(),
            vec![]
        );
        assert_eq!(repo.commits_between(&base, &head).unwrap().len(), 1);
    }
}

#[test]
fn a_listed_blob_that_cant_be_read_is_an_error_not_an_absent_file() {
    let dir = fixture();
    let p = dir.path();
    let head = sh(p, &["rev-parse", "HEAD"]);
    let blob = sh(p, &["rev-parse", "HEAD:AGENTS.md"]);
    fs::remove_file(p.join(".git/objects").join(&blob[..2]).join(&blob[2..])).unwrap();
    let repo = Repo::open(p).unwrap().with_objects();
    assert!(matches!(
        repo.file_at(&head, "AGENTS.md", 1024),
        Err(GitError::Command { .. })
    ));
    assert_eq!(repo.file_at(&head, "absent.md", 1024).unwrap(), None);
}

#[test]
fn diff_tree_gives_each_side_of_every_changed_entry() {
    let dir = fixture();
    let p = dir.path();
    let old = sh(p, &["rev-parse", "HEAD^{tree}"]);
    commit(p, "x", |p| {
        fs::write(p.join("AGENTS.md"), "# More\n").unwrap();
        fs::remove_file(p.join("big.md")).unwrap();
        fs::create_dir_all(p.join("big.md")).unwrap();
        fs::write(p.join("big.md/inside.md"), "a folder now\n").unwrap();
    });
    let new = sh(p, &["rev-parse", "HEAD^{tree}"]);
    let repo = Repo::open(p).unwrap().with_objects();
    let diff = repo.diff_tree(&old, &new).unwrap();
    let got: Vec<_> = diff
        .iter()
        .map(|c| (c.change, c.path.as_str(), c.old.is_some(), c.new.is_some()))
        .collect();
    assert_eq!(
        got,
        vec![
            (Change::Modified, "AGENTS.md", true, true),
            (Change::Deleted, "big.md", true, false),
            (Change::Added, "big.md/inside.md", false, true),
        ]
    );
    assert_eq!(diff[0].new.as_ref().unwrap().0, "100644");
    assert_eq!(repo.diff_tree(&old, &old).unwrap(), vec![]);
}

#[test]
fn remote_info_reads_what_its_single_parts_do() {
    let tmp = tempfile::tempdir().unwrap();
    let dir = fixture();
    let p = dir.path();
    let bare = tmp.path().join("remote.git");
    sh(
        tmp.path(),
        &["init", "-q", "--bare", bare.to_str().unwrap()],
    );
    let repo = Repo::open(p).unwrap();
    let info = repo.remote_info().unwrap();
    assert_eq!(info.branch.as_deref(), Some("main"));
    assert_eq!(info.url, None);
    assert_eq!(info.upstream, None);
    assert_eq!(info.ahead, None);
    assert_eq!(info.head, Some(repo.head().unwrap()));

    sh(p, &["remote", "add", "origin", bare.to_str().unwrap()]);
    sh(p, &["push", "-q", "-u", "origin", "main"]);
    commit(p, "ahead", |p| {
        fs::write(p.join("AGENTS.md"), "# 2\n").unwrap();
    });
    let info = repo.remote_info().unwrap();
    assert_eq!(info.url, repo.remote_url().unwrap());
    assert_eq!(info.url.as_deref(), bare.to_str());
    assert_eq!(info.upstream, repo.upstream_head().unwrap());
    assert_eq!(info.ahead, repo.unpushed().unwrap());
    assert_eq!(info.ahead, Some(1));
    assert_eq!(info.remote.as_deref(), Some("origin"));
    assert_eq!(info.merge.as_deref(), Some("refs/heads/main"));
    // Pushing exactly HEAD with what was read starts only the push.
    let (head, _) = info.head.clone().unwrap();
    repo.push_commit_with(&info, &head).unwrap();
    assert_eq!(
        sh(&bare, &["rev-parse", "refs/heads/main"]),
        head,
        "the remote holds the commit"
    );

    sh(p, &["checkout", "-q", "--detach"]);
    let detached = repo.remote_info().unwrap();
    assert_eq!(detached.branch, None);
    assert_eq!(detached.head, Some(repo.head().unwrap()));
    assert!(matches!(
        repo.push_commit_with(&detached, &head),
        Err(GitError::NoUpstream { .. })
    ));
}

#[test]
fn one_status_says_which_of_many_paths_changed() {
    let dir = fixture();
    let p = dir.path();
    fs::write(p.join("AGENTS.md"), "edited\n").unwrap();
    fs::create_dir_all(p.join("memory")).unwrap();
    fs::write(p.join("memory/new.md"), "new\n").unwrap();
    let repo = Repo::open(p).unwrap();
    let paths = [
        Path::new("AGENTS.md"),
        Path::new("skills/notes"),
        Path::new("memory"),
        Path::new("mixtape/placements.toml"),
        Path::new("AGENTS"),
    ];
    assert_eq!(
        repo.dirty_paths(&paths).unwrap(),
        vec![true, false, true, false, false]
    );
    for (rel, dirty) in paths.iter().zip(repo.dirty_paths(&paths).unwrap()) {
        assert_eq!(!repo.is_clean(rel).unwrap(), dirty, "{rel:?}");
    }
    assert!(repo.dirty_paths(&[Path::new("../x")]).is_err());
}

/// A pack that leaves out what the copy holds is small, unpacks onto the copy's own
/// objects and checks as the complete tree; without those objects it is refused.
#[test]
fn a_pack_since_a_tree_the_copy_holds_carries_only_the_difference() {
    let dir = fixture();
    let p = dir.path();
    // Enough content that a full pack is clearly larger than the change.
    for i in 0..200 {
        fs::write(
            p.join(format!("skills/notes/page-{i:03}.md")),
            format!("page {i} {}\n", "words ".repeat(40)),
        )
        .unwrap();
    }
    sh(p, &["add", "-A"]);
    sh(p, &["commit", "-q", "-m", "pages"]);
    let old = sh(p, &["rev-parse", "HEAD^{tree}"]);
    commit(p, "one line", |p| {
        fs::write(p.join("AGENTS.md"), "# Rules\nOne more line.\n").unwrap();
    });
    let new = sh(p, &["rev-parse", "HEAD^{tree}"]);
    let hub = Repo::open(p).unwrap();
    let read = |pack: mixtape_git::TreePack| {
        let mut bytes = Vec::new();
        let mut pack = pack;
        pack.read_to_end(&mut bytes).unwrap();
        bytes
    };
    let full = read(hub.pack_tree(&new, mixtape_git::MAX_PACK_BYTES).unwrap());
    let delta = read(
        hub.pack_tree_since(&new, Some(&old), mixtape_git::MAX_PACK_BYTES)
            .unwrap(),
    );
    assert!(
        delta.len() * 10 < full.len(),
        "delta {} bytes, full {} bytes",
        delta.len(),
        full.len()
    );
    assert!(
        delta.len() < 2048,
        "a one-line change: {} bytes",
        delta.len()
    );
    assert!(hub.pack_tree_since(&new, Some("HEAD"), 1 << 20).is_err());

    let tmp = tempfile::tempdir().unwrap();
    // A copy that holds the old tree takes the small pack and has the whole new tree.
    let copy = Repo::init_or_open(&tmp.path().join("copy")).unwrap();
    let old_pack = read(hub.pack_tree(&old, mixtape_git::MAX_PACK_BYTES).unwrap());
    copy.import_verified_pack(&mut &old_pack[..], &old, 1 << 24, TreeLimits::DEFAULT)
        .unwrap();
    copy.import_verified_pack_onto(&mut &delta[..], &new, 1 << 24, TreeLimits::DEFAULT)
        .unwrap();
    assert!(copy.has_tree(&new));
    // The limits still judge the complete tree, not just the pack.
    let tight = TreeLimits {
        max_files: 10,
        ..TreeLimits::DEFAULT
    };
    let other = Repo::init_or_open(&tmp.path().join("other")).unwrap();
    other
        .import_verified_pack(&mut &old_pack[..], &old, 1 << 24, TreeLimits::DEFAULT)
        .unwrap();
    assert!(matches!(
        other.import_verified_pack_onto(&mut &delta[..], &new, 1 << 24, tight),
        Err(GitError::UnsafeTree(_))
    ));
    // A copy without the old tree can't complete it from the small pack.
    let empty = Repo::init_or_open(&tmp.path().join("empty")).unwrap();
    assert!(
        empty
            .import_verified_pack_onto(&mut &delta[..], &new, 1 << 24, TreeLimits::DEFAULT)
            .is_err()
    );
    assert!(!empty.has_tree(&new));
    assert_eq!(
        fs::read_dir(tmp.path().join("empty/.git/objects/pack"))
            .unwrap()
            .count(),
        0,
        "nothing moved in"
    );
    // The plain import never borrows the copy's objects: a partial pack is refused even
    // by a copy that holds the rest.
    for repo in [&copy, &empty] {
        assert!(
            repo.import_verified_pack(&mut &delta[..], &new, 1 << 24, TreeLimits::DEFAULT)
                .is_err()
        );
    }
}
