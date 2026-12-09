//! Mixtape's own copies: a checkout writes exactly the bytes git holds, never running a
//! filter program, and an untrusted address can be fetched from without becoming the
//! copy's remote.

use std::fs;
use std::path::Path;
use std::process::Command;

use mixtape_git::Repo;

fn sh(dir: &Path, args: &[&str]) -> String {
    let out = Command::new("git")
        .current_dir(dir)
        .args(args)
        .env_remove("GIT_DIR")
        .env_remove("GIT_WORK_TREE")
        .output()
        .expect("run git");
    assert!(
        out.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout).trim().to_owned()
}

/// A repo whose tree asks for a filter, line-ending conversion and `ident` expansion.
fn source(dir: &Path, text: &str) -> String {
    sh(dir, &["init", "--quiet", "--initial-branch=main"]);
    sh(dir, &["config", "user.name", "Test"]);
    sh(dir, &["config", "user.email", "test@example.invalid"]);
    fs::write(
        dir.join(".gitattributes"),
        "* filter=evil\n*.md text eol=crlf\n*.txt ident\n",
    )
    .unwrap();
    fs::write(dir.join("a.md"), text).unwrap();
    fs::write(dir.join("b.txt"), "$Id$\n").unwrap();
    sh(dir, &["add", "."]);
    sh(dir, &["commit", "--quiet", "-m", "init"]);
    sh(dir, &["rev-parse", "HEAD"])
}

#[test]
fn a_checkout_runs_no_filter_and_converts_nothing() {
    let tmp = tempfile::tempdir().unwrap();
    let src = tmp.path().join("src");
    fs::create_dir_all(&src).unwrap();
    let head = source(&src, "one\ntwo\n");
    let copy = tmp.path().join("copy");
    let repo = Repo::clone_or_open(src.to_str().unwrap(), &copy).unwrap();
    // As if this login's git config defined the filter the tree names (git-lfs does).
    let marker = tmp.path().join("filter-ran");
    let program = format!("touch {}; cat", marker.display());
    sh(&copy, &["config", "filter.evil.smudge", &program]);
    sh(&copy, &["config", "filter.evil.clean", &program]);
    sh(&copy, &["config", "filter.evil.required", "true"]);
    repo.fetch_commit(&head).unwrap();
    repo.checkout_detached(&head, |_| Ok(())).unwrap();
    assert!(!marker.exists(), "the filter program ran");
    assert_eq!(
        fs::read(copy.join("a.md")).unwrap(),
        b"one\ntwo\n",
        "no CRLF"
    );
    assert_eq!(fs::read(copy.join("b.txt")).unwrap(), b"$Id$\n", "no ident");
    let attributes = fs::read_to_string(copy.join(".git/info/attributes")).unwrap();
    assert!(attributes.contains("-filter"), "{attributes}");
}

#[test]
fn an_untrusted_address_is_fetched_without_becoming_the_remote() {
    let tmp = tempfile::tempdir().unwrap();
    let src = tmp.path().join("src");
    fs::create_dir_all(&src).unwrap();
    let first = source(&src, "one\n");
    let copy = tmp.path().join("copy");
    let repo = Repo::clone_or_open(src.to_str().unwrap(), &copy).unwrap();
    let config = fs::read(copy.join(".git/config")).unwrap();

    let other = tmp.path().join("other");
    fs::create_dir_all(&other).unwrap();
    let theirs = source(&other, "theirs\n");
    assert_ne!(first, theirs);
    repo.fetch_from(other.to_str().unwrap(), &theirs).unwrap();
    assert!(repo.has_commit(&theirs));
    assert_eq!(
        fs::read(copy.join(".git/config")).unwrap(),
        config,
        "no remote or config changed"
    );
    assert!(!copy.join(".git/FETCH_HEAD").exists());

    for bad in ["-oProxyCommand=x", "ext::sh -c x", "fd::0"] {
        assert!(repo.fetch_from(bad, &"a".repeat(40)).is_err(), "{bad}");
    }
}

#[test]
fn remote_helpers_beyond_gits_own_are_refused() {
    let tmp = tempfile::tempdir().unwrap();
    let err = Repo::clone_or_open("fd::0", &tmp.path().join("copy")).unwrap_err();
    assert!(err.to_string().contains("not allowed"), "{err}");
}

#[test]
fn local_changes_does_not_refresh_the_git_index() {
    use std::os::unix::fs::PermissionsExt as _;

    let tmp = tempfile::tempdir().unwrap();
    let src = tmp.path().join("src");
    fs::create_dir_all(&src).unwrap();
    let head = source(&src, "one\n");
    let copy = tmp.path().join("copy");
    let repo = Repo::clone_or_open(src.to_str().unwrap(), &copy).unwrap();
    repo.fetch_commit(&head).unwrap();
    repo.checkout_detached(&head, |_| Ok(())).unwrap();
    // Advance ctime past the index's cached stat timestamp (as happens across a second
    // boundary on APFS/ext4 when checkout_detached seals files read-only).
    std::thread::sleep(std::time::Duration::from_millis(1100));
    fs::set_permissions(copy.join("a.md"), fs::Permissions::from_mode(0o444)).unwrap();

    let index = copy.join(".git/index");
    let before = fs::read(&index).unwrap();
    let changes = repo.local_changes(Some(&head)).unwrap();
    assert!(changes.is_empty(), "{changes:?}");
    assert_eq!(
        fs::read(&index).unwrap(),
        before,
        "local_changes must be strictly read-only and never rewrite .git/index"
    );
}
