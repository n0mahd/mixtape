//! Drives the `git` CLI: the hub commits edits, pushes them and packs pinned trees;
//! a client fetches or unpacks its copies and checks them out.
//!
//! Every command runs without hooks, without prompts and with literal pathspecs,
//! because the repositories may hold hostile content.

use std::collections::BTreeMap;
use std::ffi::OsStr;
use std::io::{self, Read, Write as _};
use std::os::unix::ffi::OsStrExt as _;
use std::path::{Component, Path, PathBuf};
use std::process::{Command, Output, Stdio};
use std::time::Duration;

mod objects;
pub use objects::{Object, ObjectSession};

const LOCAL_TIMEOUT: Duration = Duration::from_secs(30);
const RAW_DIFF: &[&str] = &[
    "--no-optional-locks",
    "-c",
    "diff.autoRefreshIndex=false",
    "diff",
    "--raw",
    "-z",
    "--no-renames",
    "--no-abbrev",
];

/// The git trailer key that marks a commit the hub made.
pub const MIXTAPE_TRAILER_KEY: &str = "Mixtape-Change";
/// The trailer every commit the hub makes ends with, so later reads can tell the owner's
/// own commits (made by hand) from Mixtape's, whatever its subject says.
pub const MIXTAPE_TRAILER: &str = "Mixtape-Change: hub";
/// The trailer commits made through the built-in Mixtape MCP server carry.
pub const MIXTAPE_MCP_TRAILER: &str = "Mixtape-Change: mcp";
/// The trailer commits made by the hub's background skill auto-updater carry.
pub const MIXTAPE_AUTO_UPDATE_TRAILER: &str = "Mixtape-Change: auto-update";
/// The trailer commits the owner's CLI (`mixtaped`, with a CLI token) makes carry. Background
/// sync may send them like the hub's own saves, under the same routine-only rules.
pub const MIXTAPE_CLI_TRAILER: &str = "Mixtape-Change: cli";
/// The trailer commits bringing in a hook or an edit a machine proposed carry: background
/// sync never sends them, so they wait for a passkey tap.
pub const MIXTAPE_PROPOSAL_TRAILER: &str = "Mixtape-Change: proposal";

fn has_mixtape_trailer(message: &str) -> bool {
    let prefix = format!("{MIXTAPE_TRAILER_KEY}:");
    message.lines().any(|l| l.trim().starts_with(&prefix))
}

/// `message` with [`MIXTAPE_TRAILER`] as its last paragraph (once), preserving any
/// existing `Mixtape-Change:` trailer such as [`MIXTAPE_MCP_TRAILER`] or
/// [`MIXTAPE_AUTO_UPDATE_TRAILER`].
#[must_use]
pub fn with_mixtape_trailer(message: &str) -> String {
    if has_mixtape_trailer(message) {
        return message.to_owned();
    }
    format!("{}\n\n{MIXTAPE_TRAILER}", message.trim_end())
}

/// `message` with [`MIXTAPE_AUTO_UPDATE_TRAILER`] as its last paragraph (once).
#[must_use]
pub fn with_auto_update_trailer(message: &str) -> String {
    if has_mixtape_trailer(message) {
        return message.to_owned();
    }
    format!("{}\n\n{MIXTAPE_AUTO_UPDATE_TRAILER}", message.trim_end())
}

/// `message` with [`MIXTAPE_PROPOSAL_TRAILER`] as its last paragraph (once).
#[must_use]
pub fn with_proposal_trailer(message: &str) -> String {
    if has_mixtape_trailer(message) {
        return message.to_owned();
    }
    format!("{}\n\n{MIXTAPE_PROPOSAL_TRAILER}", message.trim_end())
}

/// The git trailer key recording which CLI token (its id, never the token) made a commit.
pub const MIXTAPE_CLI_TOKEN_TRAILER_KEY: &str = "Mixtape-Cli-Token";

/// `message` with [`MIXTAPE_CLI_TRAILER`] and the CLI token's id as its last paragraph
/// (once).
#[must_use]
pub fn with_cli_trailer(message: &str, token_id: &str) -> String {
    if has_mixtape_trailer(message) {
        return message.to_owned();
    }
    let id: String = token_id
        .chars()
        .filter(char::is_ascii_alphanumeric)
        .take(32)
        .collect();
    if id.is_empty() {
        format!("{}\n\n{MIXTAPE_CLI_TRAILER}", message.trim_end())
    } else {
        format!(
            "{}\n\n{MIXTAPE_CLI_TRAILER}\n{MIXTAPE_CLI_TOKEN_TRAILER_KEY}: {id}",
            message.trim_end()
        )
    }
}

/// The git trailer key recording which paired machine submitted an MCP commit.
pub const MIXTAPE_MACHINE_TRAILER_KEY: &str = "Mixtape-Machine";

/// `message` with [`MIXTAPE_MCP_TRAILER`] and the calling machine name as its last paragraph
/// (once).
#[must_use]
pub fn with_mcp_trailer(message: &str, machine: &str) -> String {
    if has_mixtape_trailer(message) {
        return message.to_owned();
    }
    let clean_machine: String = machine
        .chars()
        .filter(|c| !c.is_control())
        .take(64)
        .collect::<String>()
        .trim()
        .to_owned();
    if clean_machine.is_empty() {
        format!("{}\n\n{MIXTAPE_MCP_TRAILER}", message.trim_end())
    } else {
        format!(
            "{}\n\n{MIXTAPE_MCP_TRAILER}\n{MIXTAPE_MACHINE_TRAILER_KEY}: {clean_machine}",
            message.trim_end()
        )
    }
}
const PUSH_TIMEOUT: Duration = Duration::from_secs(90);

/// Environment variables that could point git at another repo, index or object store.
const CLEARED_ENV: &[&str] = &[
    "GIT_DIR",
    "GIT_WORK_TREE",
    "GIT_INDEX_FILE",
    "GIT_OBJECT_DIRECTORY",
    "GIT_ALTERNATE_OBJECT_DIRECTORIES",
    "GIT_COMMON_DIR",
    "GIT_NAMESPACE",
    "GIT_PREFIX",
];

/// Maximum pack size accepted when streaming from or unpacking a hub tree pack (256 MiB).
pub const MAX_PACK_BYTES: u64 = 256 * 1024 * 1024;

/// Bounds on a pinned tree served by the hub or unpacked by mixtaped.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct TreeLimits {
    /// Maximum number of entries (files and symlinks) in the tree.
    pub max_files: usize,
    /// Maximum total uncompressed size of all blobs in the tree (bytes).
    pub max_bytes: u64,
    /// Maximum size of a single symlink target blob (bytes).
    pub max_symlink_bytes: u64,
}

impl TreeLimits {
    /// Default limits for hub-served trees: 20,000 files, 256 MiB uncompressed, 4 KiB per link.
    pub const DEFAULT: Self = Self {
        max_files: 20_000,
        max_bytes: 256 * 1024 * 1024,
        max_symlink_bytes: 4096,
    };
}

#[derive(Debug, thiserror::Error)]
pub enum GitError {
    #[error("{0} is not the top level of a git repository")]
    NotARepo(PathBuf),
    #[error("{0} has uncommitted changes")]
    Dirty(PathBuf),
    #[error("path {0} must be relative and stay inside the repository")]
    InvalidPath(PathBuf),
    #[error("expected branch {expected}, but HEAD is {}", actual.as_deref().unwrap_or("detached"))]
    WrongBranch {
        expected: String,
        actual: Option<String>,
    },
    #[error("nothing to commit")]
    NothingToCommit,
    #[error("branch {} has no upstream to push to", branch.as_deref().unwrap_or("(detached HEAD)"))]
    NoUpstream { branch: Option<String> },
    #[error("git {} failed: {stderr}", args.join(" "))]
    Command { args: Vec<String>, stderr: String },
    #[error("{0:?} is too large to read ({1} bytes)")]
    TooLarge(PathBuf, u64),
    #[error("what it sent isn't the tree the update pins")]
    WrongTree,
    #[error("unsafe tree: {0}")]
    UnsafeTree(String),
    #[error("git {0} timed out")]
    Timeout(String),
    #[error("{0}, so the copy was left as it is")]
    NotKept(String),
    #[error(transparent)]
    Io(#[from] std::io::Error),
}

/// How a file changed between two commits.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Change {
    Added,
    Modified,
    Deleted,
}

/// One file that differs between two commits.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ChangedPath {
    pub change: Change,
    /// From the repo's top, with `/` separators.
    pub path: String,
}

/// What [`Repo::files_at`] read.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct FilesAt {
    /// Each file read, with its path.
    pub files: Vec<(String, Vec<u8>)>,
    /// Files there that weren't read: over the size limit or the budget, or unreadable.
    pub skipped: Vec<String>,
}

/// What [`Repo::remote_info`] read: where HEAD is, its upstream and the remote it pushes to.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct RemoteInfo {
    /// The current branch; None when HEAD is detached.
    pub branch: Option<String>,
    /// HEAD's commit and tree; None before the first commit.
    pub head: Option<(String, String)>,
    /// The upstream's commit and tree; None when the branch tracks nothing (or it's gone).
    pub upstream: Option<(String, String)>,
    /// Commits HEAD has that its upstream doesn't; None without an upstream.
    pub ahead: Option<u32>,
    /// `branch.<branch>.remote` and `branch.<branch>.merge`.
    pub remote: Option<String>,
    pub merge: Option<String>,
    /// The URL of the remote the branch tracks, else `origin`'s ([`Repo::remote_url`]).
    pub url: Option<String>,
    /// Whether `core.sshCommand` is set (a push then leaves ssh's options alone).
    ssh_command: bool,
}

/// One entry that differs between two trees ([`Repo::diff_tree`]).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct TreeChange {
    pub change: Change,
    /// From the tree's top, with `/` separators.
    pub path: String,
    /// Mode and object id before and after; None where the entry doesn't exist.
    pub old: Option<(String, String)>,
    pub new: Option<(String, String)>,
}

/// A git working tree, addressed by its top-level directory.
///
/// A handle made with [`Repo::with_objects`] also carries one `git cat-file --batch`
/// session and caches (a tree's listing, one range's log) shared by its clones, so a review
/// that reads many objects starts git once rather than once per object.
#[derive(Debug, Clone)]
pub struct Repo {
    root: PathBuf,
    objects: Option<std::sync::Arc<objects::Objects>>,
}

impl Repo {
    /// Opens the repo whose top level is exactly `root` (canonicalised).
    ///
    /// # Errors
    /// `NotARepo` if `root` is not a repo, or is a subfolder of one.
    pub fn open(root: &Path) -> Result<Repo, GitError> {
        let root = root
            .canonicalize()
            .map_err(|_| GitError::NotARepo(root.to_path_buf()))?;
        let repo = Repo {
            root,
            objects: None,
        };
        let out = repo
            .run(&["rev-parse", "--show-toplevel"], LOCAL_TIMEOUT)
            .map_err(|_| GitError::NotARepo(repo.root.clone()))?;
        if !out.status.success() {
            return Err(GitError::NotARepo(repo.root));
        }
        let top = PathBuf::from(trimmed(&out.stdout));
        match top.canonicalize() {
            Ok(top) if top == repo.root => Ok(repo),
            _ => Err(GitError::NotARepo(repo.root)),
        }
    }

    #[must_use]
    pub fn root(&self) -> &Path {
        &self.root
    }

    /// The same repo with one `git cat-file --batch` session (started on first use) and
    /// caches attached, shared by its clones: blobs, `<commit>:<path>` reads, commit and
    /// tree lookups go through the session, and each tree's listing and each range's log
    /// is read once. For work that reads many objects (an update's review). The session
    /// ends when the last clone drops.
    #[must_use]
    pub fn with_objects(&self) -> Repo {
        Repo {
            root: self.root.clone(),
            objects: Some(std::sync::Arc::new(objects::Objects::default())),
        }
    }

    /// Reads `name` through the attached session. None when no session is attached.
    fn object(&self, name: &str, max: u64) -> Option<Result<Object, GitError>> {
        self.objects.as_ref().map(|o| o.get(self, name, max))
    }

    /// Current branch name, `None` when HEAD is detached.
    ///
    /// # Errors
    /// `Command`, `Timeout` or `Io` if git fails.
    pub fn current_branch(&self) -> Result<Option<String>, GitError> {
        let args = ["symbolic-ref", "--quiet", "--short", "HEAD"];
        let out = self.run(&args, LOCAL_TIMEOUT)?;
        match out.status.code() {
            Some(0) => Ok(Some(trimmed(&out.stdout))),
            Some(1) => Ok(None),
            _ => Err(command_error(&args, &out)),
        }
    }

    /// True if `rel` has no staged or unstaged changes and is not untracked.
    ///
    /// # Errors
    /// `InvalidPath` for an absolute or escaping path; otherwise git failures.
    pub fn is_clean(&self, rel: &Path) -> Result<bool, GitError> {
        check_rel(rel)?;
        Ok(self.status_of(rel)?.is_empty())
    }

    /// True if git ignores `rel` (`.gitignore`, `.git/info/exclude`, the global excludes
    /// file). A tracked file is never ignored.
    ///
    /// # Errors
    /// `InvalidPath` for an absolute or escaping path; otherwise git failures.
    pub fn is_ignored(&self, rel: &Path) -> Result<bool, GitError> {
        check_rel(rel)?;
        // check-ignore takes pathnames and refuses --literal-pathspecs; it accepts no
        // pathspec magic but `:/`, which only means the top folder.
        let args = [os("check-ignore"), os("-q"), os("--"), rel.as_os_str()];
        let out = self.run_with(&args, LOCAL_TIMEOUT, false, |_| {})?;
        match out.status.code() {
            Some(0) => Ok(true),
            Some(1) => Ok(false),
            _ => Err(command_error(&args, &out)),
        }
    }

    /// True if `rel`, or anything inside it, is something git ignores: it has no history,
    /// so a change that removes it could never be undone.
    ///
    /// # Errors
    /// `InvalidPath` for an absolute or escaping path; otherwise git failures.
    pub fn has_ignored(&self, rel: &Path) -> Result<bool, GitError> {
        check_rel(rel)?;
        let out = self.git(
            &[
                os("status"),
                os("--porcelain=v1"),
                os("-z"),
                os("--untracked-files=all"),
                os("--ignored=matching"),
                os("--"),
                rel.as_os_str(),
            ],
            LOCAL_TIMEOUT,
        )?;
        Ok(out
            .stdout
            .split(|&b| b == 0)
            .any(|entry| entry.starts_with(b"!! ")))
    }

    /// For each of `paths` (files or folders), whether it has staged or unstaged changes or
    /// untracked files under it, from one `git status` for all of them.
    ///
    /// # Errors
    /// `InvalidPath` for an absolute or escaping path; otherwise git failures.
    pub fn dirty_paths(&self, paths: &[&Path]) -> Result<Vec<bool>, GitError> {
        if paths.is_empty() {
            return Ok(Vec::new());
        }
        for rel in paths {
            check_rel(rel)?;
        }
        // Pathspecs are literal (`command`), so each entry belongs to a path by name.
        let mut args: Vec<&OsStr> = [
            "status",
            "--porcelain=v1",
            "-z",
            "--untracked-files=all",
            "--ignored=no",
            "--",
        ]
        .iter()
        .map(|s| os(s))
        .collect();
        args.extend(paths.iter().map(|p| p.as_os_str()));
        let out = self.git(&args, LOCAL_TIMEOUT)?;
        let mut dirty = vec![false; paths.len()];
        let mut fields = out.stdout.split(|&b| b == 0).filter(|f| !f.is_empty());
        while let Some(entry) = fields.next() {
            // "XY path"; a rename or copy carries its source as the next field.
            let (status, path) = (entry.get(..2).unwrap_or_default(), entry.get(3..));
            let mut named: Vec<&[u8]> = path.into_iter().collect();
            if status.contains(&b'R') || status.contains(&b'C') {
                named.extend(fields.next());
            }
            for path in named {
                let mut matched = false;
                for (i, rel) in paths.iter().enumerate() {
                    let rel = rel.as_os_str().as_bytes();
                    let rel = rel.strip_suffix(b"/").unwrap_or(rel);
                    if path == rel
                        || (path.len() > rel.len()
                            && path.starts_with(rel)
                            && path[rel.len()] == b'/')
                    {
                        dirty[i] = true;
                        matched = true;
                    }
                }
                // A change git reports under a spelling none of the paths has (a
                // case-insensitive file system, say): every path counts as changed.
                if !matched {
                    dirty.fill(true);
                }
            }
        }
        Ok(dirty)
    }

    /// Like [`Repo::is_clean`], but returns `Dirty` when `rel` has changes.
    ///
    /// # Errors
    /// `Dirty` if the file has uncommitted changes; otherwise as `is_clean`.
    pub fn ensure_clean(&self, rel: &Path) -> Result<(), GitError> {
        if self.is_clean(rel)? {
            Ok(())
        } else {
            Err(GitError::Dirty(rel.to_path_buf()))
        }
    }

    /// Commits exactly `rel` (its working-tree content) with `message`.
    ///
    /// Other staged and unstaged changes stay as they were and are not part of the
    /// commit. Uses the repo's configured identity. Returns the new commit's sha.
    ///
    /// # Errors
    /// `InvalidPath`, `WrongBranch` (checked before anything is changed),
    /// `NothingToCommit` if `rel` is unchanged, or git failures.
    pub fn commit_file(
        &self,
        rel: &Path,
        message: &str,
        require_branch: Option<&str>,
    ) -> Result<String, GitError> {
        check_rel(rel)?;
        if let Some(expected) = require_branch {
            let actual = self.current_branch()?;
            if actual.as_deref() != Some(expected) {
                return Err(GitError::WrongBranch {
                    expected: expected.to_owned(),
                    actual,
                });
            }
        }
        if self.root.join(rel).is_dir() {
            return Err(GitError::InvalidPath(rel.to_path_buf()));
        }
        let status = self.status_of(rel)?;
        if status.is_empty() {
            return Err(GitError::NothingToCommit);
        }
        let untracked = status.starts_with(b"??");
        // " M": nothing staged and the file differs from the index, which equals HEAD, so it
        // certainly differs from HEAD; only other states need the slower check.
        let plainly_modified = status.starts_with(b" M");
        if !untracked && !plainly_modified && self.head_exists()? && self.matches_head(rel)? {
            return Err(GitError::NothingToCommit);
        }
        if untracked {
            self.git(&[os("add"), os("--"), rel.as_os_str()], LOCAL_TIMEOUT)?;
        }
        let message = with_mixtape_trailer(message);
        let commit = [
            os("commit"),
            os("--only"),
            os("--no-verify"),
            os("--quiet"),
            os("-m"),
            os(&message),
            os("--"),
            rel.as_os_str(),
        ];
        if let Err(err) = self.git(&commit, LOCAL_TIMEOUT) {
            if untracked {
                // Best effort: leave the index as we found it.
                let _ = self.run(
                    &[
                        os("rm"),
                        os("--cached"),
                        os("--quiet"),
                        os("--"),
                        rel.as_os_str(),
                    ],
                    LOCAL_TIMEOUT,
                );
            }
            return Err(err);
        }
        let out = self.git(&["rev-parse", "HEAD"], LOCAL_TIMEOUT)?;
        Ok(trimmed(&out.stdout))
    }

    /// Commits exactly the working-tree state of `paths` (files or folders, including
    /// additions and deletions under them) as one commit. Other changes in the repo stay
    /// as they were and are not part of the commit. For changes that span files, such as
    /// creating, moving or deleting a skill folder.
    ///
    /// # Errors
    /// `InvalidPath`, `WrongBranch` (checked before anything is changed),
    /// `NothingToCommit` if none of `paths` changed, or git failures (the index is then
    /// put back as it was for those paths).
    pub fn commit_paths(
        &self,
        paths: &[&Path],
        message: &str,
        require_branch: Option<&str>,
    ) -> Result<String, GitError> {
        if paths.is_empty() {
            return Err(GitError::NothingToCommit);
        }
        for rel in paths {
            check_rel(rel)?;
        }
        if let Some(expected) = require_branch {
            let actual = self.current_branch()?;
            if actual.as_deref() != Some(expected) {
                return Err(GitError::WrongBranch {
                    expected: expected.to_owned(),
                    actual,
                });
            }
        }
        // Only paths that changed: git refuses a pathspec that matches nothing, such as a
        // file the change could have written but didn't. One status for all of them.
        let changed = self.dirty_paths(paths)?;
        let dirty: Vec<&Path> = paths
            .iter()
            .zip(changed)
            .filter_map(|(rel, d)| d.then_some(*rel))
            .collect();
        if dirty.is_empty() {
            return Err(GitError::NothingToCommit);
        }
        let with_paths = |head: &[&'static str]| -> Vec<&OsStr> {
            head.iter()
                .map(|s| os(s))
                .chain(dirty.iter().map(|p| p.as_os_str()))
                .collect()
        };
        self.git(&with_paths(&["add", "-A", "--"]), LOCAL_TIMEOUT)?;
        let mut commit: Vec<&OsStr> = ["commit", "--no-verify", "--quiet", "-m"]
            .iter()
            .map(|s| os(s))
            .collect();
        let message = with_mixtape_trailer(message);
        commit.push(os(&message));
        commit.push(os("--"));
        commit.extend(dirty.iter().map(|p| p.as_os_str()));
        if let Err(err) = self.git(&commit, LOCAL_TIMEOUT) {
            // Best effort: leave the index for these paths as it was.
            let undo: &[&'static str] = if self.head_exists()? {
                &["reset", "-q", "HEAD", "--"]
            } else {
                &["rm", "-r", "-q", "--cached", "--ignore-unmatch", "--"]
            };
            let _ = self.run(&with_paths(undo), LOCAL_TIMEOUT);
            return Err(err);
        }
        let out = self.git(&["rev-parse", "HEAD"], LOCAL_TIMEOUT)?;
        Ok(trimmed(&out.stdout))
    }

    /// Puts `paths` back exactly as HEAD has them: tracked files restored, files git
    /// doesn't track removed, the index for them reset. Only for paths that were clean
    /// before a change began, so nothing of the owner's is lost.
    ///
    /// # Errors
    /// `InvalidPath`, or git failures.
    pub fn restore_paths(&self, paths: &[&Path]) -> Result<(), GitError> {
        for rel in paths {
            check_rel(rel)?;
        }
        let head = self.head_exists()?;
        // Every path is attempted even when one fails; the first error is returned.
        let mut first_err = None;
        for rel in paths {
            if let Err(e) = self.restore_one(rel, head) {
                first_err.get_or_insert(e);
            }
        }
        first_err.map_or(Ok(()), Err)
    }

    fn restore_one(&self, rel: &Path, head: bool) -> Result<(), GitError> {
        let undo_index = if head {
            [os("reset"), os("-q"), os("HEAD"), os("--")].to_vec()
        } else {
            [
                os("rm"),
                os("-r"),
                os("-q"),
                os("--cached"),
                os("--ignore-unmatch"),
                os("--"),
            ]
            .to_vec()
        };
        let mut undo_index = undo_index;
        undo_index.push(rel.as_os_str());
        let _ = self.run(&undo_index, LOCAL_TIMEOUT);
        let in_head = head && {
            let listed = self.git(
                &[
                    os("ls-tree"),
                    os("--name-only"),
                    os("HEAD"),
                    os("--"),
                    rel.as_os_str(),
                ],
                LOCAL_TIMEOUT,
            )?;
            !listed.stdout.is_empty()
        };
        // The path was clean before the change, so untracked files under it are the
        // change's. Remove them first (git clean spares ignored files, which may be the
        // owner's), so a file the change turned into a folder or back can be checked out.
        self.git(
            &[os("clean"), os("-fdq"), os("--"), rel.as_os_str()],
            LOCAL_TIMEOUT,
        )?;
        if in_head {
            self.git(
                &[os("checkout"), os("HEAD"), os("--"), rel.as_os_str()],
                LOCAL_TIMEOUT,
            )?;
        }
        Ok(())
    }

    /// Clones `remote` into `dir` (no checkout) the first time; afterwards opens the clone
    /// and points `origin` at `remote`. For a client's local copies of release sources.
    ///
    /// # Errors
    /// A remote that looks like an option, a failed clone, or a `dir` that isn't a clone.
    pub fn clone_or_open(remote: &str, dir: &Path) -> Result<Repo, GitError> {
        check_remote(remote)?;
        if !dir.join(".git").exists() {
            let parent = dir
                .parent()
                .ok_or_else(|| GitError::InvalidPath(dir.to_path_buf()))?;
            std::fs::create_dir_all(parent)?;
            let at = Repo {
                root: parent.to_path_buf(),
                objects: None,
            };
            at.git(
                &[
                    os("clone"),
                    os("--quiet"),
                    os("--no-checkout"),
                    os("--"),
                    os(remote),
                    dir.as_os_str(),
                ],
                PUSH_TIMEOUT,
            )?;
        }
        let repo = Repo::open(dir)?;
        repo.neutral_attributes()?;
        repo.set_origin(remote)?;
        Ok(repo)
    }

    /// Makes a copy's checkout write exactly the bytes git holds: `.git/info/attributes`
    /// (which outranks any `.gitattributes` in the tree) turns off filters, which would run
    /// programs from this login's git config (git-lfs among them), and line-ending, `ident`
    /// and encoding conversions, which would change what agents read. Written only when it
    /// differs, so an idle run still writes nothing.
    ///
    /// # Errors
    /// The file couldn't be written.
    pub fn neutral_attributes(&self) -> Result<(), GitError> {
        const NEUTRAL: &str = "* -text -eol -ident -filter -working-tree-encoding\n";
        let out = self.git(
            &["rev-parse", "--git-path", "info/attributes"],
            LOCAL_TIMEOUT,
        )?;
        let rel = trimmed(&out.stdout);
        let p = Path::new(&rel);
        let file = if p.is_absolute() {
            p.to_path_buf()
        } else {
            self.root.join(p)
        };
        if std::fs::read_to_string(&file).is_ok_and(|t| t == NEUTRAL) {
            return Ok(());
        }
        if let Some(dir) = file.parent() {
            std::fs::create_dir_all(dir)?;
            let tmp = dir.join(".attributes.mixtape");
            std::fs::write(&tmp, NEUTRAL)?;
            std::fs::rename(&tmp, &file)?;
        }
        Ok(())
    }

    /// Fetches `commit` from `url` without naming it a remote or changing any config,
    /// unless it's already here. For a copy that mustn't take on an untrusted address.
    ///
    /// # Errors
    /// A URL that looks like an option, not a full commit id, or the fetch failed.
    pub fn fetch_from(&self, url: &str, commit: &str) -> Result<(), GitError> {
        check_oid(commit)?;
        check_remote(url)?;
        if self.has_commit(commit) {
            return Ok(());
        }
        self.git(
            &[
                "fetch",
                "--quiet",
                "--no-tags",
                "--no-write-fetch-head",
                "--",
                url,
                commit,
            ],
            PUSH_TIMEOUT,
        )?;
        Ok(())
    }

    /// Points `origin` at `remote`, adding it when the repo has none (a copy that so far
    /// came only from the hub). Writes nothing when it already points there.
    ///
    /// # Errors
    /// A remote that looks like an option, or git fails.
    pub fn set_origin(&self, remote: &str) -> Result<(), GitError> {
        check_remote(remote)?;
        // Only when it changed: `set-url` rewrites the config file even when it's the same.
        match self.config("remote.origin.url")? {
            Some(url) if url == remote => {}
            Some(_) => {
                self.git(&["remote", "set-url", "origin", remote], LOCAL_TIMEOUT)?;
            }
            None => {
                self.git(&["remote", "add", "origin", remote], LOCAL_TIMEOUT)?;
            }
        }
        Ok(())
    }

    /// Opens the repo at `dir`, or makes an empty one there the first time. For a client's
    /// local copy of a source: its objects come from the hub, or from a remote added later.
    ///
    /// # Errors
    /// `dir` can't be made, or it isn't a repo's top level.
    pub fn init_or_open(dir: &Path) -> Result<Repo, GitError> {
        if !dir.join(".git").exists() {
            std::fs::create_dir_all(dir)?;
            let at = Repo {
                root: dir.to_path_buf(),
                objects: None,
            };
            at.git(&["init", "--quiet"], LOCAL_TIMEOUT)?;
        }
        let repo = Repo::open(dir)?;
        repo.neutral_attributes()?;
        Ok(repo)
    }

    /// Initializes a brand-new starter knowledge repository at `dir` on branch `main` with
    /// `AGENTS.md`, `skills/`, `memory/`, `hooks/`, `agents/` and an initial commit.
    ///
    /// Refuses if `dir` already exists and is non-empty, so an existing directory is never
    /// overwritten. Uses the caller's configured git `user.name`/`user.email` when present,
    /// falling back to a local Mixtape identity so first-time setup succeeds without global
    /// git config.
    ///
    /// # Errors
    /// Creating directories/files fails, `dir` already holds files, or `git` fails.
    pub fn init_starter(dir: &Path) -> Result<Repo, GitError> {
        if dir.exists() {
            let mut entries = std::fs::read_dir(dir)?;
            if entries.next().is_some() {
                return Err(GitError::NotARepo(dir.to_path_buf()));
            }
        }
        for sub in ["skills", "memory", "hooks", "agents"] {
            let folder = dir.join(sub);
            std::fs::create_dir_all(&folder)?;
            std::fs::write(folder.join(".gitkeep"), b"")?;
        }
        std::fs::write(
            dir.join("AGENTS.md"),
            "# Agent instructions\n\nMixtape gives these instructions to every agent on every machine it manages. Edit them in the hub.\n",
        )?;
        let at = Repo {
            root: dir.to_path_buf(),
            objects: None,
        };
        at.git(&["init", "--quiet", "-b", "main"], LOCAL_TIMEOUT)?;
        at.git(&["add", "-A"], LOCAL_TIMEOUT)?;
        let has_name = at
            .run(&["config", "user.name"], LOCAL_TIMEOUT)
            .is_ok_and(|o| o.status.success() && !trimmed(&o.stdout).is_empty());
        let has_email = at
            .run(&["config", "user.email"], LOCAL_TIMEOUT)
            .is_ok_and(|o| o.status.success() && !trimmed(&o.stdout).is_empty());
        let mut args: Vec<&str> = vec!["-c", "commit.gpgsign=false"];
        if !has_name {
            args.extend(["-c", "user.name=Mixtape"]);
        }
        if !has_email {
            args.extend(["-c", "user.email=mixtape@localhost"]);
        }
        args.extend([
            "commit",
            "--quiet",
            "--no-verify",
            "-m",
            "Start the knowledge repo",
        ]);
        at.git(&args, LOCAL_TIMEOUT)?;
        Repo::open(dir)
    }

    /// Fetches `commit` from `origin` unless it's already here.
    ///
    /// # Errors
    /// Not a full commit id, or the remote doesn't have it.
    pub fn fetch_commit(&self, commit: &str) -> Result<(), GitError> {
        check_oid(commit)?;
        let have = self.run(
            &["cat-file", "-e", &format!("{commit}^{{commit}}")],
            LOCAL_TIMEOUT,
        )?;
        if have.status.success() {
            return Ok(());
        }
        // Most hosts serve a commit by id; otherwise fetch the branches and look again.
        if self
            .git(
                &["fetch", "--quiet", "--no-tags", "origin", commit],
                PUSH_TIMEOUT,
            )
            .is_err()
        {
            self.git(&["fetch", "--quiet", "--no-tags", "origin"], PUSH_TIMEOUT)?;
        }
        Ok(())
    }

    /// Brings one of Mixtape's own copies (never a user's repo) to `commit`, detached, with
    /// nothing else in its working tree, and leaves every file and folder in it read-only,
    /// so an edit, a new file, a rename or a delete made through a link into it fails when
    /// it is made. Write permission is given back only for this checkout.
    ///
    /// Nothing is ever reset in place: the old tree is moved aside in one rename, so nothing
    /// can change it meanwhile; `keep` gets every [`LocalChange`] it holds against the commit
    /// last checked out here ([`APPLIED`], not HEAD, which a commit made in the copy moves),
    /// and only if it returns Ok is a fresh tree checked out and the old one removed. On any
    /// failure the old tree goes back where it was. A copy already detached at `commit` with
    /// nothing changed, staged, committed, untracked or ignored is left alone (a file or
    /// folder that regained its write bit loses it again), so a run with nothing new writes
    /// nothing. A git lock left by a crash more than [`STALE_LOCK`] ago is removed first.
    ///
    /// # Errors
    /// Not a full commit id, git fails, `keep` refused ([`GitError::NotKept`]), or the tree
    /// couldn't be moved or its permissions set.
    pub fn checkout_detached(
        &self,
        commit: &str,
        mut keep: impl FnMut(&[LocalChange]) -> Result<(), String>,
    ) -> Result<(), GitError> {
        check_oid(commit)?;
        clear_stale_locks(&self.root.join(".git"))?;
        let status = self.local_status()?;
        let applied = self.applied()?;
        let at_commit = status.head.as_deref() == Some(commit)
            && status.detached
            && status.changes == 0
            && !self.has_hidden_entries()?;
        if at_commit && applied.as_deref() == Some(commit) {
            return read_only(&self.root, true);
        }
        let head = self.head_state()?;
        let aside = aside_of(&self.root)?;
        set_writable(&self.root, true)?;
        std::fs::rename(&self.root, &aside)?;
        let old = Repo {
            root: aside.clone(),
            objects: None,
        };
        // What the old tree holds now, so anything written into it later is seen too.
        let listed = listing(&aside);
        let kept = old
            .local_changes(Some(commit))
            .and_then(|changes| keep(&changes).map_err(GitError::NotKept));
        if let Err(e) = kept {
            return Err(put_back(&aside, &self.root, e));
        }
        let before = Before {
            head: head.as_deref(),
            applied: applied.as_deref(),
        };
        if let Err(e) = self.fresh_checkout(&aside, commit, &before, &mut keep) {
            return Err(put_back(&aside, &self.root, e));
        }
        read_only(&self.root, true)?;
        // Saved into the old tree since it was listed (a folder someone made writable):
        // kept too before the old tree goes; if that fails, it stays where it is.
        let late = late_changes(&aside, &listed);
        if !late.is_empty() {
            keep(&late).map_err(|e| {
                GitError::NotKept(format!("{e}; the copy as it was is at {}", aside.display()))
            })?;
        }
        read_only(&aside, false)?;
        std::fs::remove_dir_all(&aside)?;
        Ok(())
    }

    /// Whether git was told to hide any entry's changes (assume-unchanged, skip-worktree),
    /// so `git status` can't be trusted to show them.
    fn has_hidden_entries(&self) -> Result<bool, GitError> {
        Ok(!self.hidden_entries()?.is_empty())
    }

    /// The entries git was told to hide changes of, as bytes paths.
    fn hidden_entries(&self) -> Result<Vec<PathBuf>, GitError> {
        let out = self.git(
            &["--no-optional-locks", "ls-files", "-v", "-z"],
            LOCAL_TIMEOUT,
        )?;
        Ok(out
            .stdout
            .split(|b| *b == 0)
            .filter_map(|e| {
                let (&tag, rest) = e.split_first()?;
                let path = rest.strip_prefix(b" ")?;
                (tag.is_ascii_lowercase() || tag == b'S')
                    .then(|| PathBuf::from(OsStr::from_bytes(path)))
            })
            .collect())
    }

    /// Where HEAD points now: a branch (`refs/heads/…`) or a commit.
    fn head_state(&self) -> Result<Option<String>, GitError> {
        let branch = self.run(&["symbolic-ref", "-q", "HEAD"], LOCAL_TIMEOUT)?;
        if branch.status.success() {
            return Ok(Some(trimmed(&branch.stdout)));
        }
        Ok(self
            .head_exists()?
            .then(|| self.head())
            .transpose()?
            .map(|(c, _)| c))
    }

    /// A new working tree at `commit` where this copy was, from the `.git` of the old tree
    /// at `aside`. The old index is set aside first (and where HEAD pointed is noted
    /// beside it), so no entry's hidden flag and no sparse pattern carries over; both stay
    /// there only while the checkout is unfinished, which is how [`Repo::recover`] knows
    /// one was interrupted. Nothing is cleaned afterwards: the tree is brand new, so
    /// anything in it by then was saved there and is kept on the next pass. On failure,
    /// whatever differs from `commit` in the new tree is kept first (or, if that fails, the
    /// new tree is moved aside rather than removed); then HEAD and the index go back,
    /// `.git` goes back to `aside` and the new tree goes.
    fn fresh_checkout(
        &self,
        aside: &Path,
        commit: &str,
        before: &Before<'_>,
        keep: &mut dyn FnMut(&[LocalChange]) -> Result<(), String>,
    ) -> Result<(), GitError> {
        let index = aside.join(".git/index");
        let old_index = aside.join(".git").join(OLD_INDEX);
        let undo = aside.join(".git").join(UNDO);
        std::fs::create_dir(&self.root)?;
        let moved = (|| {
            // What undoing this checkout needs, beside the old index: where HEAD and the
            // recorded commit were, and which old tree this one replaced.
            let tree = aside.file_name().unwrap_or_default().to_string_lossy();
            std::fs::write(
                &undo,
                format!(
                    "head={}\napplied={}\ntree={tree}\n",
                    before.head.unwrap_or_default(),
                    before.applied.unwrap_or_default()
                ),
            )?;
            if index.exists() {
                std::fs::rename(&index, &old_index)?;
            } else {
                std::fs::write(&old_index, "")?;
            }
            std::fs::rename(aside.join(".git"), self.root.join(".git"))
        })();
        if let Err(e) = moved {
            if std::fs::metadata(&old_index).is_ok_and(|m| m.len() > 0) {
                let _ = std::fs::rename(&old_index, &index);
            }
            let _ = std::fs::remove_file(&old_index);
            let _ = std::fs::remove_file(&undo);
            let _ = std::fs::remove_dir(&self.root);
            return Err(e.into());
        }
        let done = self
            .no_conversions()
            .and_then(|()| {
                self.git(
                    // The working tree holds the committed bytes: no smudge filter (LFS or any
                    // other), no line-ending conversion and no attributes file outside the repo
                    // get to change them (`info/attributes` turns off the rest).
                    &[
                        "-c",
                        "advice.detachedHead=false",
                        "-c",
                        "core.autocrlf=false",
                        "-c",
                        "filter.lfs.smudge=",
                        "-c",
                        "filter.lfs.process=",
                        "-c",
                        "filter.lfs.required=false",
                        "-c",
                        "core.attributesFile=/dev/null",
                        "-c",
                        "core.sparseCheckout=false",
                        "-c",
                        "core.sparseCheckoutCone=false",
                        "checkout",
                        "--quiet",
                        "--force",
                        "--detach",
                        commit,
                    ],
                    LOCAL_TIMEOUT,
                )
            })
            .and_then(|_| self.git(&["update-ref", APPLIED, commit], LOCAL_TIMEOUT));
        let git = self.root.join(".git");
        if let Err(e) = done {
            // Anything saved into the new tree meanwhile is kept before it goes.
            let kept = self.keep_fresh(commit, keep);
            undo_checkout(&git, before);
            let _ = set_writable(&self.root, true);
            if let Err(moved) = std::fs::rename(&git, aside.join(".git")) {
                // Never remove a tree that still holds `.git`.
                return Err(GitError::Io(io::Error::other(format!(
                    "{e}; and its .git couldn't go back ({moved}), so the copy is at {}",
                    self.root.display()
                ))));
            }
            return Err(match kept {
                Ok(()) => {
                    let _ = read_only(&self.root, false);
                    let _ = std::fs::remove_dir_all(&self.root);
                    e
                }
                Err(why) => {
                    let at = unkept_of(&self.root).ok();
                    let moved = at
                        .as_ref()
                        .is_some_and(|at| std::fs::rename(&self.root, at).is_ok());
                    GitError::Io(io::Error::other(format!(
                        "{e}; what was saved in the new tree couldn't be kept ({why}), so it is at {}",
                        if moved {
                            at.unwrap_or_default().display().to_string()
                        } else {
                            self.root.display().to_string()
                        }
                    )))
                }
            });
        }
        let _ = std::fs::remove_file(git.join(OLD_INDEX));
        let _ = std::fs::remove_file(git.join(UNDO));
        Ok(())
    }

    /// Before a new tree at `commit` (this copy's working tree) is removed: seals it so
    /// nothing more gets in, keeps whatever in it differs from `commit`, then lists it again
    /// and keeps anything that changed meanwhile.
    fn keep_fresh(
        &self,
        commit: &str,
        keep: &mut dyn FnMut(&[LocalChange]) -> Result<(), String>,
    ) -> Result<(), String> {
        read_only(&self.root, true).map_err(|e| e.to_string())?;
        let listed = listing(&self.root);
        let changes = self.fresh_changes(commit).map_err(|e| e.to_string())?;
        if !changes.is_empty() {
            keep(&changes)?;
        }
        let late: Vec<LocalChange> = late_changes(&self.root, &listed)
            .into_iter()
            .filter(|c| !changes.iter().any(|k| k.path == c.path))
            .collect();
        if !late.is_empty() {
            keep(&late)?;
        }
        Ok(())
    }

    /// Every file in this working tree whose bytes differ from `commit`'s, or that it
    /// doesn't have: what was saved there. The files are hashed in batches by one `git
    /// hash-object` each; links count when their target differs.
    fn fresh_changes(&self, commit: &str) -> Result<Vec<LocalChange>, GitError> {
        check_oid(commit)?;
        let out = self.git(
            &["ls-tree", "-r", "-z", "--full-tree", commit],
            LOCAL_TIMEOUT,
        )?;
        let mut tree = std::collections::BTreeMap::new();
        for entry in out.stdout.split(|b| *b == 0).filter(|e| !e.is_empty()) {
            let Some(tab) = entry.iter().position(|b| *b == b'\t') else {
                continue;
            };
            let head = String::from_utf8_lossy(&entry[..tab]).into_owned();
            let oid = head.rsplit(' ').next().unwrap_or_default().to_owned();
            tree.insert(PathBuf::from(OsStr::from_bytes(&entry[tab + 1..])), oid);
        }
        let mut differ = Vec::new();
        let mut to_hash = Vec::new();
        for rel in listing(&self.root).into_keys() {
            let at = self.root.join(&rel);
            match (tree.get(&rel), std::fs::symlink_metadata(&at)) {
                (Some(oid), Ok(m)) if m.file_type().is_symlink() => {
                    let same = std::fs::read_link(&at)
                        .is_ok_and(|t| self.blob(oid).is_ok_and(|b| b == t.as_os_str().as_bytes()));
                    if !same {
                        differ.push(rel);
                    }
                }
                (Some(_), Ok(m)) if m.is_file() => to_hash.push(rel),
                _ => differ.push(rel),
            }
        }
        for chunk in to_hash.chunks(500) {
            let mut args: Vec<&OsStr> = vec![
                OsStr::new("hash-object"),
                OsStr::new("--no-filters"),
                OsStr::new("--"),
            ];
            args.extend(chunk.iter().map(|p| p.as_os_str()));
            let out = self.git(&args, LOCAL_TIMEOUT)?;
            let hashes: Vec<String> = String::from_utf8_lossy(&out.stdout)
                .lines()
                .map(str::to_owned)
                .collect();
            for (i, rel) in chunk.iter().enumerate() {
                if hashes.get(i) != tree.get(rel) {
                    differ.push(rel.clone());
                }
            }
        }
        Ok(differ
            .into_iter()
            .map(|rel| LocalChange {
                content: Content::OnDisk(self.root.join(&rel)),
                path: rel,
            })
            .collect())
    }

    /// Puts back a copy left aside by a run that stopped part-way (a crash, a kill), for
    /// the copy at `dir`:
    /// - an old tree still holding `.git` goes back where it was (its changes are kept on
    ///   the next checkout);
    /// - a checkout that was interrupted (the copy holds `.git` with the old index still
    ///   set aside beside it) is undone: whatever differs from HEAD in the new tree is kept
    ///   through `keep`, HEAD and the index go back as they were, `.git` goes back into the
    ///   old tree, the new tree goes and the old one is put back;
    /// - an old tree whose `.git` already moved into a finished new tree had its changes
    ///   kept before that, and is left for the owner, since something may have been saved
    ///   into it since.
    #[must_use]
    pub fn recover(
        dir: &Path,
        mut keep: impl FnMut(&[LocalChange]) -> Result<(), String>,
    ) -> Vec<Recovered> {
        let mut done = Vec::new();
        let (Some(parent), Some(name)) = (dir.parent(), dir.file_name()) else {
            return done;
        };
        let prefix = format!(".{}.mixtape-", name.to_string_lossy());
        let Ok(entries) = std::fs::read_dir(parent) else {
            return done;
        };
        let mut asides: Vec<PathBuf> = entries
            .flatten()
            .filter(|e| e.file_name().to_string_lossy().starts_with(&prefix))
            .map(|e| e.path())
            .filter(|p| std::fs::symlink_metadata(p).is_ok_and(|m| m.is_dir()))
            .collect();
        asides.sort();
        // An interrupted checkout first, into the very tree it replaced.
        let git = dir.join(".git");
        if git.join(OLD_INDEX).exists() {
            let record = Undo::read(&git);
            let replaced = record
                .tree
                .as_deref()
                .map(|t| parent.join(t))
                .filter(|t| asides.contains(t) && !t.join(".git").exists());
            match replaced {
                Some(tree) => {
                    asides.retain(|a| *a != tree);
                    done.push(match undo_unfinished(dir, &tree, &record, &mut keep) {
                        Ok(()) => Recovered::Undone(tree),
                        Err(e) => Recovered::Failed(tree, e),
                    });
                }
                None => done.push(Recovered::Failed(
                    dir.to_path_buf(),
                    "an update was interrupted, but the old copy it replaced isn't there"
                        .to_owned(),
                )),
            }
        }
        for aside in asides {
            let has_git = aside.join(".git").is_dir();
            let unkept = aside.to_string_lossy().contains(UNKEPT);
            done.push(if has_git && !dir.join(".git").exists() {
                let _ = read_only(dir, false);
                let _ = std::fs::remove_dir_all(dir);
                match std::fs::rename(&aside, dir) {
                    Ok(()) => {
                        let _ = read_only(dir, true);
                        Recovered::PutBack(aside)
                    }
                    Err(e) => Recovered::Failed(aside, e.to_string()),
                }
            } else if has_git {
                Recovered::Failed(aside, "the copy is there too".to_owned())
            } else if unkept {
                Recovered::Unkept(aside)
            } else {
                Recovered::Left(aside)
            });
        }
        done
    }

    /// The commit last checked out in this copy ([`APPLIED`]), if Mixtape recorded one.
    fn applied(&self) -> Result<Option<String>, GitError> {
        let out = self.run(
            &[
                "rev-parse",
                "--verify",
                "--quiet",
                &format!("{APPLIED}^{{commit}}"),
            ],
            LOCAL_TIMEOUT,
        )?;
        Ok(out.status.success().then(|| trimmed(&out.stdout)))
    }

    /// Every path whose content in this copy differs from the commit last checked out
    /// here ([`APPLIED`], or HEAD when none is recorded): files changed or added in the
    /// working tree (untracked and ignored ones too), and what only git holds, a version
    /// staged or committed in the copy that the working tree doesn't have. Paths that are
    /// simply gone hold nothing and aren't listed. Read only: no lock, no index refresh.
    ///
    /// # Errors
    /// Git fails.
    pub fn local_changes(&self, target: Option<&str>) -> Result<Vec<LocalChange>, GitError> {
        let Some(base) = self.base(target)? else {
            return Ok(Vec::new());
        };
        let mut changes = Vec::new();
        let mut on_disk = std::collections::BTreeSet::new();
        let worktree = self.git(
            &[RAW_DIFF, &["--ignore-submodules=none", &base]].concat(),
            LOCAL_TIMEOUT,
        )?;
        for r in parse_raw(&worktree.stdout) {
            if r.status == b'D' || self.same_bytes(&r.old_oid, &self.root.join(&r.path))? {
                // Gone, or the same bytes with only another mode: nothing to keep.
                continue;
            }
            on_disk.insert(r.path.clone());
            changes.push(LocalChange {
                content: Content::OnDisk(self.root.join(&r.path)),
                path: r.path,
            });
        }
        // Entries git was told to hide changes of: compared with the base by their bytes.
        for path in self.hidden_entries()? {
            let at = self.root.join(&path);
            if on_disk.contains(&path) || !std::fs::symlink_metadata(&at).is_ok_and(|m| m.is_file())
            {
                continue;
            }
            let oid = self.blob_at(&base, &path)?;
            if oid
                .as_deref()
                .is_some_and(|o| self.same_bytes(o, &at).unwrap_or(false))
            {
                continue;
            }
            on_disk.insert(path.clone());
            changes.push(LocalChange {
                content: Content::OnDisk(at),
                path,
            });
        }
        let others = self.git(
            &["--no-optional-locks", "ls-files", "-z", "--others"],
            LOCAL_TIMEOUT,
        )?;
        for path in others.stdout.split(|b| *b == 0).filter(|p| !p.is_empty()) {
            let path = PathBuf::from(OsStr::from_bytes(path));
            if on_disk.insert(path.clone()) {
                changes.push(LocalChange {
                    content: Content::OnDisk(self.root.join(&path)),
                    path,
                });
            }
        }
        let mut in_git = Vec::new();
        let staged = self.git(&[RAW_DIFF, &["--cached", &base]].concat(), LOCAL_TIMEOUT)?;
        in_git.extend(
            parse_raw(&staged.stdout)
                .into_iter()
                .map(|r| (r, Origin::Index)),
        );
        let head = self.head()?.0;
        if head != base {
            let committed = self.git(&[RAW_DIFF, &[&base, &head]].concat(), LOCAL_TIMEOUT)?;
            in_git.extend(
                parse_raw(&committed.stdout)
                    .into_iter()
                    .map(|r| (r, Origin::Commit)),
            );
        }
        for (r, from) in in_git {
            if r.status == b'D' || r.new_mode == "160000" {
                continue;
            }
            let bytes = self.blob(&r.new_oid)?;
            // Already kept from the working tree, or from the index, with these bytes.
            let same = |c: &LocalChange| {
                c.path == r.path
                    && match &c.content {
                        Content::OnDisk(p) => std::fs::read(p).is_ok_and(|b| b == bytes),
                        Content::InGit { bytes: b, .. } => *b == bytes,
                    }
            };
            if changes.iter().any(same) {
                continue;
            }
            changes.push(LocalChange {
                path: r.path,
                content: Content::InGit {
                    bytes,
                    executable: r.new_mode == "100755",
                    from,
                },
            });
        }
        Ok(changes)
    }

    /// Whether the file at `at` holds exactly blob `oid`'s bytes.
    fn same_bytes(&self, oid: &str, at: &Path) -> Result<bool, GitError> {
        if check_oid(oid).is_err() || oid.bytes().all(|b| b == b'0') {
            return Ok(false);
        }
        let Ok(bytes) = std::fs::read(at) else {
            return Ok(false);
        };
        Ok(self.blob(oid)? == bytes)
    }

    /// The blob at `path` in `commit`, if there is one.
    fn blob_at(&self, commit: &str, path: &Path) -> Result<Option<String>, GitError> {
        let mut spec = std::ffi::OsString::from(format!("{commit}:"));
        spec.push(path.as_os_str());
        let out = self.run(
            &[
                OsStr::new("rev-parse"),
                OsStr::new("--verify"),
                OsStr::new("--quiet"),
                &spec,
            ],
            LOCAL_TIMEOUT,
        )?;
        Ok(out.status.success().then(|| trimmed(&out.stdout)))
    }

    /// The newest commit HEAD's reflog shows mixtaped checking out: an entry whose subject
    /// is `checkout: moving from … to <its own full id>` (mixtaped checks out by full id, so
    /// a person's `git checkout <branch>` doesn't count). What an older mixtaped last checked
    /// out, before Mixtape recorded it in [`APPLIED`].
    fn last_checkout(&self) -> Result<Option<String>, GitError> {
        let out = self.run(
            &[
                "--no-optional-locks",
                "log",
                "-g",
                "-z",
                "--format=%H %gs",
                "HEAD",
            ],
            LOCAL_TIMEOUT,
        )?;
        if !out.status.success() {
            return Ok(None);
        }
        Ok(out
            .stdout
            .split(|b| *b == 0)
            .map(|e| String::from_utf8_lossy(e).trim().to_owned())
            .find_map(|e| {
                let (oid, subject) = e.split_once(' ')?;
                (subject.starts_with("checkout: moving from ")
                    && subject.ends_with(&format!(" to {oid}"))
                    && check_oid(oid).is_ok())
                .then(|| oid.to_owned())
            }))
    }

    /// What this copy's changes are taken against: the commit Mixtape recorded, else the one
    /// mixtaped's newest checkout moved to, else the newest common ancestor of HEAD and
    /// `target` (the commit about to be checked out; `target` itself when they share none),
    /// else HEAD. None: no commit at all.
    fn base(&self, target: Option<&str>) -> Result<Option<String>, GitError> {
        if let Some(c) = self.applied()? {
            return Ok(Some(c));
        }
        if let Some(c) = self.last_checkout()? {
            return Ok(Some(c));
        }
        if !self.head_exists()? {
            return Ok(None);
        }
        if let Some(t) = target.filter(|t| self.has_commit(t)) {
            // No common ancestor (the hub's history was rewritten): everything that differs
            // from the new commit itself.
            return Ok(Some(self.merge_base(t)?.unwrap_or_else(|| t.to_owned())));
        }
        Ok(Some(self.head()?.0))
    }

    /// The newest common ancestor of HEAD and `target`, when `target` is here.
    fn merge_base(&self, target: &str) -> Result<Option<String>, GitError> {
        check_oid(target)?;
        let out = self.run(&["merge-base", "HEAD", target], LOCAL_TIMEOUT)?;
        Ok(out.status.success().then(|| trimmed(&out.stdout)))
    }

    fn blob(&self, oid: &str) -> Result<Vec<u8>, GitError> {
        check_oid(oid)?;
        Ok(self.git(&["cat-file", "blob", oid], LOCAL_TIMEOUT)?.stdout)
    }

    /// Writes the copy's own attributes (`info/attributes`, which outranks the repo's
    /// `.gitattributes`) so no file is converted or filtered on checkout.
    fn no_conversions(&self) -> Result<(), GitError> {
        self.neutral_attributes()
    }

    /// HEAD, whether it is detached, and every path that differs from it, from one
    /// `git status` that takes no lock and doesn't refresh the index, so it writes nothing.
    /// Ignored files are listed one by one, as untracked ones are.
    fn local_status(&self) -> Result<LocalStatus, GitError> {
        let out = self.git(
            &[
                "--no-optional-locks",
                "status",
                "--porcelain=v2",
                "-z",
                "--branch",
                "--untracked-files=all",
                "--ignored=traditional",
                "--ignore-submodules=none",
            ],
            LOCAL_TIMEOUT,
        )?;
        let mut status = LocalStatus::default();
        for field in out.stdout.split(|b| *b == 0).filter(|f| !f.is_empty()) {
            match field.strip_prefix(b"# ") {
                Some(h) => {
                    if let Some(oid) = h.strip_prefix(b"branch.oid ") {
                        status.head = Some(String::from_utf8_lossy(oid).into_owned());
                    } else if h == b"branch.head (detached)" {
                        status.detached = true;
                    }
                }
                None => status.changes += 1,
            }
        }
        Ok(status)
    }

    /// The tree of `commit`.
    ///
    /// # Errors
    /// Not a full commit id, or it isn't here.
    pub fn tree_of(&self, commit: &str) -> Result<String, GitError> {
        check_oid(commit)?;
        let name = format!("{commit}^{{tree}}");
        if let Some(found) = self.object(&name, u64::MAX) {
            return match found? {
                Object::Found { oid, kind, .. } if kind == "tree" => Ok(oid),
                _ => Err(GitError::Command {
                    args: vec!["rev-parse".to_owned(), name],
                    stderr: "no such commit here".to_owned(),
                }),
            };
        }
        let out = self.git(
            &["rev-parse", "--verify", &format!("{commit}^{{tree}}")],
            LOCAL_TIMEOUT,
        )?;
        Ok(trimmed(&out.stdout))
    }

    /// Whether this repo holds `tree` and everything in it, so it can be checked out.
    /// Reads only.
    #[must_use]
    pub fn has_tree(&self, tree: &str) -> bool {
        if check_oid(tree).is_err() {
            return false;
        }
        let is_tree = self
            .run(&["cat-file", "-t", tree], LOCAL_TIMEOUT)
            .is_ok_and(|o| o.status.success() && trimmed(&o.stdout) == "tree");
        is_tree
            && self
                .run(&["rev-list", "--objects", "--quiet", tree], LOCAL_TIMEOUT)
                .is_ok_and(|o| o.status.success())
    }

    /// Checks that `tree` is safe to serve or unpack:
    /// - complete and within [`TreeLimits`] (file count, total uncompressed bytes, link size);
    /// - every entry is a plain file (`100644`), executable (`100755`) or symlink (`120000`),
    ///   never a gitlink (`160000`) or special/unknown mode;
    /// - every path is relative, normalized, and contains no `..`, `.`, leading `/`, NUL or
    ///   `.git` component;
    /// - no two paths are the same when ASCII case is ignored (`skills/Foo` and
    ///   `skills/foo`, or a file `Docs` beside a folder `docs/`), since a case-insensitive
    ///   filesystem (macOS, Windows) would check them out over each other;
    /// - every symlink target (including chained symlinks, matched ignoring ASCII case as
    ///   such a filesystem would) stays inside the tree and never targets `.git`.
    ///
    /// # Errors
    /// `InvalidPath`, `TooLarge`, `UnsafeTree`, or git failures.
    pub fn validate_tree(&self, tree: &str, limits: TreeLimits) -> Result<(), GitError> {
        check_oid(tree)?;
        if !self.has_tree(tree) {
            return Err(GitError::WrongTree);
        }
        let out = self.git(&["ls-tree", "-r", "-l", "-z", tree], LOCAL_TIMEOUT)?;
        let mut count: usize = 0;
        let mut total_bytes: u64 = 0;
        let mut symlinks: Vec<(Vec<Vec<u8>>, String)> = Vec::new();
        let mut folded = CaseFolded::default();
        for entry in out.stdout.split(|&b| b == 0).filter(|e| !e.is_empty()) {
            count += 1;
            if count > limits.max_files {
                return Err(GitError::UnsafeTree(format!(
                    "tree has more than {} files",
                    limits.max_files
                )));
            }
            let Some(tab) = entry.iter().position(|&b| b == b'\t') else {
                return Err(GitError::UnsafeTree("malformed tree entry".to_owned()));
            };
            let meta = std::str::from_utf8(&entry[..tab])
                .map_err(|_| GitError::UnsafeTree("non-UTF-8 tree metadata".to_owned()))?;
            let path = &entry[tab + 1..];
            let mut parts = meta.split_whitespace();
            let (Some(mode), Some(kind), Some(oid), Some(size_str), None) = (
                parts.next(),
                parts.next(),
                parts.next(),
                parts.next(),
                parts.next(),
            ) else {
                return Err(GitError::UnsafeTree("malformed tree metadata".to_owned()));
            };
            let components = validate_tree_path(path)?;
            folded.insert(&components)?;
            if !matches!(mode, "100644" | "100755" | "120000") || kind != "blob" {
                return Err(GitError::UnsafeTree(format!(
                    "disallowed entry mode {mode} ({kind}) at {}",
                    String::from_utf8_lossy(path)
                )));
            }
            check_oid(oid)?;
            let size: u64 = size_str.parse().map_err(|_| {
                GitError::UnsafeTree(format!(
                    "unreadable blob size for {}",
                    String::from_utf8_lossy(path)
                ))
            })?;
            total_bytes = total_bytes.saturating_add(size);
            if total_bytes > limits.max_bytes {
                return Err(GitError::TooLarge(PathBuf::from(tree), total_bytes));
            }
            if mode == "120000" {
                if size > limits.max_symlink_bytes {
                    return Err(GitError::UnsafeTree(format!(
                        "symlink target too large at {}",
                        String::from_utf8_lossy(path)
                    )));
                }
                symlinks.push((components, oid.to_owned()));
            }
        }
        if !symlinks.is_empty() {
            let oids: Vec<&str> = symlinks.iter().map(|(_, oid)| oid.as_str()).collect();
            let targets = self.batch_blobs(&oids, limits.max_symlink_bytes)?;
            let mut map: BTreeMap<Vec<Vec<u8>>, Vec<u8>> = BTreeMap::new();
            for ((path, _), target) in symlinks.into_iter().zip(targets) {
                map.insert(fold(&path), target);
            }
            validate_symlinks(&map)?;
        }
        Ok(())
    }

    /// Reads several blobs in one `git cat-file --batch` call, checking each against `max`.
    fn batch_blobs(&self, oids: &[&str], max: u64) -> Result<Vec<Vec<u8>>, GitError> {
        if self.objects.is_some() {
            return oids
                .iter()
                .map(|oid| {
                    check_oid(oid)?;
                    match self.object(oid, max) {
                        Some(Ok(Object::Found {
                            kind,
                            data: Some(data),
                            ..
                        })) if kind == "blob" => Ok(data),
                        Some(Err(GitError::TooLarge(_, n))) => {
                            Err(GitError::TooLarge(PathBuf::from("symlink"), n))
                        }
                        Some(Err(e)) => Err(e),
                        _ => Err(GitError::UnsafeTree(
                            "missing blob in cat-file --batch".to_owned(),
                        )),
                    }
                })
                .collect();
        }
        let mut input = String::new();
        for oid in oids {
            check_oid(oid)?;
            input.push_str(oid);
            input.push('\n');
        }
        let out = self.run_input(&["cat-file", "--batch"], input.as_bytes(), LOCAL_TIMEOUT)?;
        if !out.status.success() {
            return Err(command_error(&["cat-file", "--batch"], &out));
        }
        let bytes = &out.stdout;
        let mut pos = 0usize;
        let mut blobs = Vec::with_capacity(oids.len());
        for _ in oids {
            let Some(nl) = bytes[pos..].iter().position(|&b| b == b'\n') else {
                return Err(GitError::UnsafeTree(
                    "truncated cat-file --batch output".to_owned(),
                ));
            };
            let header = std::str::from_utf8(&bytes[pos..pos + nl])
                .map_err(|_| GitError::UnsafeTree("malformed cat-file header".to_owned()))?;
            pos += nl + 1;
            let mut parts = header.split(' ');
            let (_oid, Some(kind), Some(size_str)) = (parts.next(), parts.next(), parts.next())
            else {
                return Err(GitError::UnsafeTree(
                    "missing blob in cat-file --batch".to_owned(),
                ));
            };
            if kind != "blob" {
                return Err(GitError::UnsafeTree(format!(
                    "expected blob for symlink, got {kind}"
                )));
            }
            let size_u64: u64 = size_str
                .parse()
                .map_err(|_| GitError::UnsafeTree("malformed blob size".to_owned()))?;
            if size_u64 > max {
                return Err(GitError::TooLarge(PathBuf::from("symlink"), size_u64));
            }
            let size = usize::try_from(size_u64)
                .map_err(|_| GitError::TooLarge(PathBuf::from("symlink"), size_u64))?;
            if pos + size + 1 > bytes.len() || bytes[pos + size] != b'\n' {
                return Err(GitError::UnsafeTree(
                    "truncated blob in cat-file --batch".to_owned(),
                ));
            }
            blobs.push(bytes[pos..pos + size].to_vec());
            pos += size + 1;
        }
        Ok(blobs)
    }

    /// A commit of `tree` with no parent and a fixed, made-up author and date, so the
    /// same tree always gives the same commit. For a copy whose objects came from the
    /// hub, which sends trees but no commits. Written only when it isn't here yet.
    ///
    /// # Errors
    /// Not a full object id, or git fails.
    pub fn commit_for_tree(&self, tree: &str) -> Result<String, GitError> {
        check_oid(tree)?;
        let body = format!(
            "tree {tree}\nauthor Mixtape <mixtape@invalid> 0 +0000\ncommitter Mixtape <mixtape@invalid> 0 +0000\n\nThe tree of a Mixtape update\n"
        );
        let hash = |write: bool| -> Result<String, GitError> {
            let mut args = vec!["hash-object", "-t", "commit", "--stdin"];
            if write {
                args.insert(1, "-w");
            }
            let out = self.run_input(&args, body.as_bytes(), LOCAL_TIMEOUT)?;
            if !out.status.success() {
                return Err(command_error(&args, &out));
            }
            Ok(trimmed(&out.stdout))
        };
        let id = hash(false)?;
        if self.has_commit(&id) {
            return Ok(id);
        }
        hash(true)
    }

    /// Reads a git pack from `pack` into this repo with `git index-pack --strict`, refusing
    /// more than `max` bytes; git checks every object's hash and structure as it goes.
    /// Returns the pack's name, for [`Repo::drop_pack`].
    ///
    /// # Errors
    /// `TooLarge` past `max`, `Timeout`, a read error, or git refuses the pack.
    pub fn import_pack(&self, pack: &mut dyn Read, max: u64) -> Result<String, GitError> {
        const PIPE_CAP: u64 = 64 * 1024;
        let max_arg = format!("--max-input-size={max}");
        let args = ["index-pack", "--stdin", "--strict", max_arg.as_str()];
        let mut child = self
            .command(&args, true)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .spawn()?;
        let stdout = child.stdout.take();
        let stderr = child.stderr.take();
        let stdin = child.stdin.take();

        // Drain stdout and stderr concurrently so `git index-pack --strict` can never block
        // on a full pipe while we write the pack to stdin.
        let (copied, out_bytes, err_bytes) = std::thread::scope(|s| {
            let out_h = s.spawn(move || {
                let mut buf = Vec::new();
                if let Some(r) = stdout {
                    let _ = r.take(PIPE_CAP).read_to_end(&mut buf);
                }
                buf
            });
            let err_h = s.spawn(move || {
                let mut buf = Vec::new();
                if let Some(r) = stderr {
                    let _ = r.take(PIPE_CAP).read_to_end(&mut buf);
                }
                buf
            });
            let copied = match stdin {
                Some(mut stdin) => {
                    let limit = max.saturating_add(1);
                    io::copy(&mut pack.take(limit), &mut stdin)
                }
                None => Err(io::Error::other("git index-pack has no input")),
            };
            // `stdin` is dropped here, closing EOF before waiting on pipe readers.
            let stop = |child: &mut std::process::Child| {
                let _ = child.kill();
                let _ = child.wait();
            };
            let copied = match copied {
                Ok(n) if n > max => {
                    stop(&mut child);
                    Err(GitError::TooLarge(PathBuf::from("pack"), n))
                }
                Ok(n) => Ok(n),
                Err(e) => {
                    // If git exited early (e.g. strict fsck / max-input-size rejected the
                    // pack before EOF), BrokenPipe is expected: let git's exit status speak.
                    if e.kind() == io::ErrorKind::BrokenPipe {
                        Ok(0)
                    } else {
                        stop(&mut child);
                        Err(GitError::Io(e))
                    }
                }
            };
            let out_bytes = out_h.join().unwrap_or_default();
            let err_bytes = err_h.join().unwrap_or_default();
            (copied, out_bytes, err_bytes)
        });
        copied?;

        // Wait for `git index-pack` to exit with a bounded timeout after EOF.
        let deadline = std::time::Instant::now() + PUSH_TIMEOUT;
        let status = loop {
            match child.try_wait()? {
                Some(status) => break status,
                None if std::time::Instant::now() >= deadline => {
                    let _ = child.kill();
                    let _ = child.wait();
                    return Err(GitError::Timeout(describe(&args)));
                }
                None => std::thread::sleep(Duration::from_millis(10)),
            }
        };
        if !status.success() {
            let stderr = String::from_utf8_lossy(&err_bytes).trim().to_owned();
            if stderr.contains("maximum input size") || stderr.contains("too big") {
                return Err(GitError::TooLarge(PathBuf::from("pack"), max));
            }
            return Err(GitError::Command {
                args: args.iter().map(|a| (*a).to_owned()).collect(),
                stderr,
            });
        }
        let text = trimmed(&out_bytes);
        let name = text
            .strip_prefix("pack\t")
            .or_else(|| text.strip_prefix("keep\t"))
            .unwrap_or(&text);
        check_oid(name)?;
        Ok(name.to_owned())
    }

    /// Unpacks `pack` in an isolated staging repo beside this copy, verifies that it holds
    /// `expected_tree` completely and passes [`Repo::validate_tree`], and ONLY THEN moves the
    /// verified pack files into this copy's `.git/objects/pack/`.
    ///
    /// A tampered, malformed, oversized or unsafe pack never touches this copy's object store.
    ///
    /// # Errors
    /// `WrongTree`, `UnsafeTree`, `TooLarge`, `Timeout`, or git/IO failures.
    pub fn import_verified_pack(
        &self,
        pack: &mut dyn Read,
        expected_tree: &str,
        max_pack: u64,
        limits: TreeLimits,
    ) -> Result<(), GitError> {
        self.import_verified_pack_named(pack, expected_tree, max_pack, limits)
            .map(|_| ())
    }

    /// Like [`Repo::import_verified_pack`], returning the imported pack name so the caller
    /// can drop it with [`Repo::drop_pack`] if a higher-level check refuses the tree.
    ///
    /// # Errors
    /// `WrongTree`, `UnsafeTree`, `TooLarge`, `Timeout`, or git/IO failures.
    pub fn import_verified_pack_named(
        &self,
        pack: &mut dyn Read,
        expected_tree: &str,
        max_pack: u64,
        limits: TreeLimits,
    ) -> Result<String, GitError> {
        self.import_staged(pack, expected_tree, max_pack, limits, false)
    }

    /// Like [`Repo::import_verified_pack_named`], for a pack that may hold only what this
    /// copy lacks ([`Repo::pack_tree_since`]): the staging repo borrows this copy's objects
    /// (`objects/info/alternates`, read-only), so the check is still of the complete tree:
    /// every object `expected_tree` reaches must be in the pack or already here, and the
    /// whole tree must pass [`Repo::validate_tree`] before the pack moves in. A full pack
    /// works here too.
    ///
    /// # Errors
    /// As [`Repo::import_verified_pack_named`].
    pub fn import_verified_pack_onto(
        &self,
        pack: &mut dyn Read,
        expected_tree: &str,
        max_pack: u64,
        limits: TreeLimits,
    ) -> Result<String, GitError> {
        self.import_staged(pack, expected_tree, max_pack, limits, true)
    }

    fn import_staged(
        &self,
        pack: &mut dyn Read,
        expected_tree: &str,
        max_pack: u64,
        limits: TreeLimits,
        borrow_objects: bool,
    ) -> Result<String, GitError> {
        check_oid(expected_tree)?;
        let stage = StageRepo::new(&self.root)?;
        if borrow_objects {
            stage.borrow_objects_of(&self.root)?;
        }
        let name = stage.repo.import_pack(pack, max_pack)?;
        // Checks the tree is complete (`WrongTree` if not) before its limits.
        stage.repo.validate_tree(expected_tree, limits)?;

        let src_dir = stage.repo.root.join(".git/objects/pack");
        let dst_dir = self.root.join(".git/objects/pack");
        std::fs::create_dir_all(&dst_dir)?;
        // Move `.pack` before `.idx` so git never observes an index without its pack.
        for ext in ["pack", "rev", "idx"] {
            let file = format!("pack-{name}.{ext}");
            let src = src_dir.join(&file);
            if src.exists() {
                std::fs::rename(&src, dst_dir.join(&file))?;
            }
        }
        Ok(name)
    }

    /// Deletes a pack [`Repo::import_pack`] read, when what it held turned out wrong.
    ///
    /// # Errors
    /// Not a pack name.
    pub fn drop_pack(&self, name: &str) -> Result<(), GitError> {
        check_oid(name)?;
        let dir = self.root.join(".git/objects/pack");
        for ext in ["pack", "idx", "rev", "keep"] {
            let _ = std::fs::remove_file(dir.join(format!("pack-{name}.{ext}")));
        }
        Ok(())
    }

    /// Starts writing a git pack of `tree` and everything in it: trees and blobs only, no
    /// commit, so no history. Read it from the returned [`TreePack`]; check
    /// [`Repo::validate_tree`] first. Stops with an error if the pack exceeds `max_bytes`.
    ///
    /// # Errors
    /// Not a full object id, or git can't start.
    pub fn pack_tree(&self, tree: &str, max_bytes: u64) -> Result<TreePack, GitError> {
        self.pack_tree_since(tree, None, max_bytes)
    }

    /// Like [`Repo::pack_tree`], leaving out everything `have` (a tree the receiving copy
    /// already holds) reaches: `git pack-objects --revs` with `^<have>`. Still trees and
    /// blobs only, no commit. The receiver unpacks it onto its own objects
    /// ([`Repo::import_verified_pack_onto`]) and checks the complete tree. The caller
    /// decides `have` may be trusted (the hub honours only a tree an update it stored pins).
    ///
    /// # Errors
    /// Not full object ids, or git can't start.
    pub fn pack_tree_since(
        &self,
        tree: &str,
        have: Option<&str>,
        max_bytes: u64,
    ) -> Result<TreePack, GitError> {
        check_oid(tree)?;
        if let Some(have) = have {
            check_oid(have)?;
        }
        let input = match have.filter(|h| *h != tree) {
            Some(have) => format!("{tree}\n^{have}\n"),
            None => format!("{tree}\n"),
        };
        let mut child = self
            .command(&["pack-objects", "--stdout", "--revs", "-q"], true)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()?;
        // A tree among `--revs` input stands for itself and everything it holds.
        let fed = match child.stdin.take() {
            Some(mut stdin) => stdin.write_all(input.as_bytes()),
            None => Err(io::Error::other("git pack-objects has no input")),
        };
        let stdout = child.stdout.take();
        let (Ok(()), Some(stdout)) = (fed, stdout) else {
            let _ = child.kill();
            let _ = child.wait();
            return Err(GitError::Io(io::Error::other(
                "git pack-objects didn't start",
            )));
        };
        Ok(TreePack {
            child,
            stdout,
            sent: 0,
            max_bytes,
            done: false,
        })
    }

    /// How many commits HEAD is ahead of its upstream: `Some(0)` when pushed, None when
    /// the branch tracks nothing.
    ///
    /// # Errors
    /// If git fails for another reason.
    pub fn unpushed(&self) -> Result<Option<u32>, GitError> {
        let out = self.run(&["rev-list", "--count", "@{upstream}..HEAD"], LOCAL_TIMEOUT)?;
        if !out.status.success() {
            return Ok(None);
        }
        Ok(trimmed(&out.stdout).parse().ok())
    }

    /// The commit the branch's upstream points at and its tree: what a machine fetching
    /// the remote would get. None when the branch tracks nothing.
    ///
    /// # Errors
    /// If git fails for another reason.
    pub fn upstream_head(&self) -> Result<Option<(String, String)>, GitError> {
        let out = self.run(
            &["rev-parse", "@{upstream}", "@{upstream}^{tree}"],
            LOCAL_TIMEOUT,
        )?;
        if !out.status.success() {
            return Ok(None);
        }
        let text = String::from_utf8_lossy(&out.stdout);
        let mut lines = text.lines().map(str::trim);
        Ok(match (lines.next(), lines.next()) {
            (Some(c), Some(t)) if !c.is_empty() && !t.is_empty() => {
                Some((c.to_owned(), t.to_owned()))
            }
            _ => None,
        })
    }

    /// Whether `commit` is already reachable from the current branch's upstream.
    /// `Some(true)` when the upstream holds it (equals it or is a descendant), `Some(false)`
    /// when a push would carry it, `None` when the branch tracks nothing.
    ///
    /// # Errors
    /// Not a full commit id, or git fails for another reason.
    pub fn is_pushed(&self, commit: &str) -> Result<Option<bool>, GitError> {
        check_oid(commit)?;
        let Some((upstream, _)) = self.upstream_head()? else {
            return Ok(None);
        };
        self.is_ancestor_of(commit, &upstream)
    }

    /// [`Repo::is_pushed`] with the upstream already read ([`Repo::remote_info`]): no
    /// process at all when the upstream is `commit` itself.
    ///
    /// # Errors
    /// Not a full commit id, or git fails.
    pub fn is_pushed_with(
        &self,
        info: &RemoteInfo,
        commit: &str,
    ) -> Result<Option<bool>, GitError> {
        check_oid(commit)?;
        let ahead_head = info.ahead.unwrap_or(0) > 0
            && info.head.as_ref().is_some_and(|(head, _)| head == commit);
        match &info.upstream {
            None => Ok(None),
            Some((upstream, _)) if upstream == commit => Ok(Some(true)),
            // HEAD has commits its upstream lacks, so HEAD itself isn't in it.
            Some(_) if ahead_head => Ok(Some(false)),
            Some((upstream, _)) => self.is_ancestor_of(commit, upstream),
        }
    }

    fn is_ancestor_of(&self, commit: &str, upstream: &str) -> Result<Option<bool>, GitError> {
        let args = ["merge-base", "--is-ancestor", commit, upstream];
        let out = self.run(&args, LOCAL_TIMEOUT)?;
        match out.status.code() {
            Some(0) => Ok(Some(true)),
            Some(1) => Ok(Some(false)),
            _ => Err(command_error(&args, &out)),
        }
    }

    /// The commits pushing `commit` would carry that change `rel`: those `commit` has that
    /// the current branch's upstream doesn't, or every commit in `commit`'s history when the
    /// branch tracks nothing. Newest first.
    ///
    /// # Errors
    /// Not a full commit id, or git fails.
    pub fn unpushed_touching_to(&self, commit: &str, rel: &str) -> Result<Vec<String>, GitError> {
        check_oid(commit)?;
        self.unpushed_touching_rev(commit, rel)
    }

    /// [`Repo::unpushed_touching_to`] with the upstream already read
    /// ([`Repo::remote_info`]), so only the history walk starts a process.
    ///
    /// # Errors
    /// Not full commit ids, or git fails.
    pub fn unpushed_touching_with(
        &self,
        info: &RemoteInfo,
        commit: &str,
        rel: &str,
    ) -> Result<Vec<String>, GitError> {
        check_oid(commit)?;
        let upstream = info.upstream.as_ref().map(|(c, _)| c.as_str());
        self.touching_since(upstream, commit, rel)
    }

    fn unpushed_touching_rev(&self, rev: &str, rel: &str) -> Result<Vec<String>, GitError> {
        let upstream = self.upstream_head()?.map(|(c, _)| c);
        self.touching_since(upstream.as_deref(), rev, rel)
    }

    fn touching_since(
        &self,
        upstream: Option<&str>,
        rev: &str,
        rel: &str,
    ) -> Result<Vec<String>, GitError> {
        let range = match upstream {
            Some(upstream) => {
                check_oid(upstream)?;
                format!("{upstream}..{rev}")
            }
            None => rev.to_owned(),
        };
        let out = self.git(
            &["rev-list", "--full-history", &range, "--", rel],
            LOCAL_TIMEOUT,
        )?;
        Ok(String::from_utf8_lossy(&out.stdout)
            .lines()
            .map(str::trim)
            .filter(|l| !l.is_empty())
            .map(str::to_owned)
            .collect())
    }

    /// How many commits HEAD has that `base` doesn't. None if `base` isn't known here.
    ///
    /// # Errors
    /// Not a full commit id.
    pub fn commits_since(&self, base: &str) -> Result<Option<u32>, GitError> {
        check_oid(base)?;
        let out = self.run(
            &["rev-list", "--count", &format!("{base}..HEAD")],
            LOCAL_TIMEOUT,
        )?;
        if !out.status.success() {
            return Ok(None);
        }
        Ok(trimmed(&out.stdout).parse().ok())
    }

    /// The commit HEAD points at and its tree, as full object ids.
    ///
    /// # Errors
    /// No commits yet, or git fails.
    pub fn head(&self) -> Result<(String, String), GitError> {
        let out = self.git(&["rev-parse", "HEAD", "HEAD^{tree}"], LOCAL_TIMEOUT)?;
        let text = String::from_utf8_lossy(&out.stdout);
        let mut lines = text.lines().map(str::trim);
        match (lines.next(), lines.next()) {
            (Some(commit), Some(tree)) if !commit.is_empty() && !tree.is_empty() => {
                Ok((commit.to_owned(), tree.to_owned()))
            }
            _ => Err(GitError::Command {
                args: vec!["rev-parse".into(), "HEAD".into()],
                stderr: "no HEAD".into(),
            }),
        }
    }

    /// The URL of the remote the current branch tracks, else `origin`'s. None when the
    /// repo has neither.
    ///
    /// # Errors
    /// If git fails.
    pub fn remote_url(&self) -> Result<Option<String>, GitError> {
        Ok(self.remote_info()?.url)
    }

    /// The branch, HEAD, its upstream, how far HEAD is ahead of it and the remote it
    /// pushes to, read together: one `git for-each-ref` and one `git config` (plus one
    /// `git symbolic-ref` when HEAD names no commit or no branch). What sending an update
    /// asks of a repo, without the half a dozen separate reads it took before.
    ///
    /// # Errors
    /// git fails.
    pub fn remote_info(&self) -> Result<RemoteInfo, GitError> {
        struct RefLine {
            current: bool,
            name: String,
            commit: String,
            tree: String,
            upstream: String,
            track: String,
        }
        let format = "--format=%(HEAD)%00%(refname)%00%(objectname)%00%(tree)%00%(upstream)%00%(upstream:track,nobracket)";
        let out = self.git(
            &["for-each-ref", format, "refs/heads", "refs/remotes"],
            LOCAL_TIMEOUT,
        )?;
        let refs: Vec<RefLine> = String::from_utf8_lossy(&out.stdout)
            .lines()
            .filter_map(|line| {
                let mut f = line.split('\0');
                Some(RefLine {
                    current: f.next()? == "*",
                    name: f.next()?.to_owned(),
                    commit: f.next()?.to_owned(),
                    tree: f.next()?.to_owned(),
                    upstream: f.next()?.to_owned(),
                    track: f.next().unwrap_or_default().to_owned(),
                })
            })
            .collect();
        let mut info = RemoteInfo::default();
        let current = refs.iter().find(|r| r.current);
        if let Some(cur) = current {
            info.branch = cur.name.strip_prefix("refs/heads/").map(str::to_owned);
            if check_oid(&cur.commit).is_ok() && check_oid(&cur.tree).is_ok() {
                info.head = Some((cur.commit.clone(), cur.tree.clone()));
            }
            if !cur.upstream.is_empty() {
                info.upstream = refs
                    .iter()
                    .find(|r| r.name == cur.upstream)
                    .filter(|r| check_oid(&r.commit).is_ok() && check_oid(&r.tree).is_ok())
                    .map(|r| (r.commit.clone(), r.tree.clone()));
                if info.upstream.is_some() {
                    info.ahead = Some(
                        cur.track
                            .split(", ")
                            .find_map(|t| t.strip_prefix("ahead ")?.parse().ok())
                            .unwrap_or(0),
                    );
                }
            }
        } else {
            // Detached, or a branch with no commits yet.
            info.branch = self.current_branch()?;
            if let Ok(head) = self.head() {
                info.head = Some(head);
            }
        }
        let config = self.run(
            &[
                "config",
                "-z",
                "--get-regexp",
                r"^(branch\..*\.(remote|merge)|remote\..*\.url|core\.sshcommand)$",
            ],
            LOCAL_TIMEOUT,
        )?;
        // 1: nothing set at all.
        if !matches!(config.status.code(), Some(0 | 1)) {
            return Err(command_error(&["config", "--get-regexp"], &config));
        }
        let mut values: BTreeMap<String, String> = BTreeMap::new();
        for entry in config.stdout.split(|&b| b == 0).filter(|e| !e.is_empty()) {
            let text = String::from_utf8_lossy(entry);
            let (key, value) = text.split_once('\n').unwrap_or((&text, ""));
            // As `git config --get`: the last value wins.
            values.insert(key.to_owned(), value.to_owned());
        }
        // Section and key names come back in lower case; branch and remote names as written.
        let get = |section: &str, sub: &str, key: &str| {
            values
                .get(&format!("{section}.{sub}.{key}"))
                .filter(|v| !v.is_empty())
                .cloned()
        };
        if let Some(b) = &info.branch {
            info.remote = get("branch", b, "remote");
            info.merge = get("branch", b, "merge");
        }
        let remote = info.remote.clone().unwrap_or_else(|| "origin".to_owned());
        info.url = get("remote", &remote, "url");
        info.ssh_command = values.contains_key("core.sshcommand");
        Ok(info)
    }

    /// Pushes the current branch to its configured upstream, never prompting.
    ///
    /// # Errors
    /// `NoUpstream` if HEAD is detached or the branch has no upstream;
    /// `Command` (e.g. rejected, no credentials) or `Timeout` after 90 s.
    pub fn push(&self) -> Result<(), GitError> {
        self.push_ref(None)
    }

    /// Pushes `commit` (not necessarily HEAD) to the current branch's configured upstream,
    /// never prompting. Used so a commit pinned before a passkey tap is pushed without
    /// carrying later unreviewed commits.
    ///
    /// # Errors
    /// `InvalidPath` if `commit` is not a full object id; `NoUpstream` if HEAD is detached
    /// or the branch has no upstream; `Command` (e.g. rejected, no credentials) or `Timeout`
    /// after 90 s.
    pub fn push_commit(&self, commit: &str) -> Result<(), GitError> {
        check_oid(commit)?;
        self.push_ref(Some(commit))
    }

    /// Like [`Repo::push_commit`], with what [`Repo::remote_info`] already read: the push
    /// is the only git started. Pushes exactly `commit`, never HEAD.
    ///
    /// # Errors
    /// As [`Repo::push_commit`].
    pub fn push_commit_with(&self, info: &RemoteInfo, commit: &str) -> Result<(), GitError> {
        check_oid(commit)?;
        self.push_with(info, Some(commit))
    }

    fn push_ref(&self, commit: Option<&str>) -> Result<(), GitError> {
        let info = self.remote_info()?;
        self.push_with(&info, commit)
    }

    fn push_with(&self, info: &RemoteInfo, commit: Option<&str>) -> Result<(), GitError> {
        let branch = info.branch.clone();
        let Some(name) = branch.clone() else {
            return Err(GitError::NoUpstream { branch });
        };
        let (Some(remote), Some(merge)) = (info.remote.clone(), info.merge.clone()) else {
            return Err(GitError::NoUpstream { branch });
        };
        if remote.starts_with('-') || remote == "." || merge.starts_with('-') {
            return Err(GitError::NoUpstream { branch });
        }
        let refspec = match commit {
            Some(oid) => format!("{oid}:{merge}"),
            None => format!("refs/heads/{name}:{merge}"),
        };
        let args = [
            "push",
            "--porcelain",
            "--no-verify",
            remote.as_str(),
            refspec.as_str(),
        ];
        let batch_ssh = !info.ssh_command
            && std::env::var_os("GIT_SSH_COMMAND").is_none()
            && std::env::var_os("GIT_SSH").is_none();
        let out = self.run_with(&args, PUSH_TIMEOUT, true, |cmd| {
            if batch_ssh {
                cmd.env("GIT_SSH_COMMAND", "ssh -o BatchMode=yes");
            }
        })?;
        if out.status.success() {
            Ok(())
        } else {
            Err(command_error(&args, &out))
        }
    }

    /// Whether `commit` is a commit this repo has.
    #[must_use]
    pub fn has_commit(&self, commit: &str) -> bool {
        if check_oid(commit).is_err() {
            return false;
        }
        if let Some(found) = self.object(&format!("{commit}^{{commit}}"), u64::MAX) {
            return matches!(found, Ok(Object::Found { kind, .. }) if kind == "commit");
        }
        self.run(
            &["cat-file", "-e", &format!("{commit}^{{commit}}")],
            LOCAL_TIMEOUT,
        )
        .is_ok_and(|o| o.status.success())
    }

    /// What differs between `base` and `head`, file by file (renames show as a delete and
    /// an add). With no `base`, every file in `head` counts as added.
    ///
    /// # Errors
    /// Not full commit ids, or git fails.
    pub fn changed_paths(
        &self,
        base: Option<&str>,
        head: &str,
    ) -> Result<Vec<ChangedPath>, GitError> {
        check_oid(head)?;
        let Some(base) = base else {
            let out = self.git(
                &["ls-tree", "-r", "-z", "--name-only", "--full-tree", head],
                LOCAL_TIMEOUT,
            )?;
            return Ok(nul_split(&out.stdout)
                .map(|path| ChangedPath {
                    change: Change::Added,
                    path,
                })
                .collect());
        };
        check_oid(base)?;
        if self.objects.is_some() {
            if base == head {
                return Ok(Vec::new());
            }
            let (old, new) = (self.tree_of(base)?, self.tree_of(head)?);
            return Ok(self
                .diff_tree(&old, &new)?
                .into_iter()
                .map(|c| ChangedPath {
                    change: c.change,
                    path: c.path,
                })
                .collect());
        }
        let out = self.git(
            &[
                "diff",
                "--name-status",
                "-z",
                "--no-renames",
                "--no-ext-diff",
                base,
                head,
            ],
            LOCAL_TIMEOUT,
        )?;
        let mut parts = nul_split(&out.stdout);
        let mut changed = Vec::new();
        while let (Some(status), Some(path)) = (parts.next(), parts.next()) {
            let change = match status.as_bytes().first() {
                Some(b'A') => Change::Added,
                Some(b'D') => Change::Deleted,
                _ => Change::Modified,
            };
            changed.push(ChangedPath { change, path });
        }
        Ok(changed)
    }

    /// The files at `paths` in `commit`, each at most `max` bytes, read with two git
    /// processes however many there are. Paths that aren't files there are left out; files
    /// that are larger, would pass `budget` bytes in all, or couldn't be read are listed
    /// in [`FilesAt::skipped`], never dropped quietly.
    ///
    /// # Errors
    /// `InvalidPath` for `commit`, or git fails.
    pub fn files_at(
        &self,
        commit: &str,
        paths: &[String],
        max: u64,
        budget: u64,
    ) -> Result<FilesAt, GitError> {
        check_oid(commit)?;
        let mut out = FilesAt::default();
        let (wanted, odd): (Vec<&String>, Vec<&String>) = paths
            .iter()
            .partition(|p| !p.contains('\n') && check_rel(Path::new(p.as_str())).is_ok());
        out.skipped.extend(odd.into_iter().cloned());
        if wanted.is_empty() {
            return Ok(out);
        }
        if self.objects.is_some() {
            let mut total = 0u64;
            for path in wanted {
                match self.object(&format!("{commit}:{path}"), max) {
                    Some(Ok(Object::Found {
                        kind,
                        size,
                        data: Some(data),
                        ..
                    })) if kind == "blob" => {
                        if total + size <= budget {
                            total += size;
                            out.files.push((path.clone(), data));
                        } else {
                            out.skipped.push(path.clone());
                        }
                    }
                    Some(Ok(_)) => {}
                    _ => out.skipped.push(path.clone()),
                }
            }
            return Ok(out);
        }
        let ask: String = wanted
            .iter()
            .map(|p| [commit, ":", p, "\n"].concat())
            .collect();
        let check = self.git_with_input(
            &[
                "cat-file",
                "--batch-check=%(objectname) %(objecttype) %(objectsize)",
            ],
            ask.into_bytes(),
        )?;
        let answers = String::from_utf8_lossy(&check.stdout);
        let mut answers = answers.lines();
        let mut blobs: Vec<(&String, String)> = Vec::new();
        let mut total = 0u64;
        for path in wanted {
            let Some(line) = answers.next() else {
                out.skipped.push(path.clone());
                continue;
            };
            let mut f = line.split(' ');
            let (Some(oid), Some("blob"), Some(size)) = (f.next(), f.next(), f.next()) else {
                continue;
            };
            match size.parse::<u64>() {
                Ok(size) if size <= max && total + size <= budget => {
                    total += size;
                    blobs.push((path, oid.to_owned()));
                }
                _ => out.skipped.push(path.clone()),
            }
        }
        if blobs.is_empty() {
            return Ok(out);
        }
        let ask: String = blobs.iter().map(|(_, oid)| [oid, "\n"].concat()).collect();
        let read = self.git_with_input(&["cat-file", "--batch"], ask.into_bytes())?;
        // Each answer is "<oid> blob <size>\n", the bytes, then "\n".
        let mut rest = read.stdout.as_slice();
        for (path, _) in blobs {
            let size = rest.iter().position(|b| *b == b'\n').and_then(|nl| {
                let header = String::from_utf8_lossy(&rest[..nl]).into_owned();
                rest = &rest[nl + 1..];
                header.split(' ').nth(2)?.parse::<usize>().ok()
            });
            match size {
                Some(size) if rest.len() >= size => {
                    out.files.push((path.clone(), rest[..size].to_vec()));
                    rest = rest.get(size + 1..).unwrap_or_default();
                }
                _ => {
                    out.skipped.push(path.clone());
                    rest = &[];
                }
            }
        }
        Ok(out)
    }

    /// The bytes of the file at `rel` in `commit`. None when there is no file there.
    ///
    /// # Errors
    /// `InvalidPath`, `TooLarge` past `max` bytes, or git fails (including when the
    /// commit's tree lists the file but its blob object can't be read).
    pub fn file_at(&self, commit: &str, rel: &str, max: u64) -> Result<Option<Vec<u8>>, GitError> {
        check_oid(commit)?;
        check_rel(Path::new(rel))?;
        if self.objects.is_some() && !rel.contains(['\n', '\r']) && rel.trim() == rel {
            return self.file_at_session(commit, rel, max);
        }
        let listed = self.git(
            &[
                os("ls-tree"),
                os("-z"),
                os("--full-tree"),
                os(commit),
                os("--"),
                os(rel),
            ],
            LOCAL_TIMEOUT,
        )?;
        let oid = nul_split(&listed.stdout).find_map(|entry| {
            let (meta, path) = entry.split_once('\t')?;
            if path != rel {
                return None;
            }
            let mut parts = meta.split(' ');
            let _mode = parts.next()?;
            let kind = parts.next()?;
            let oid = parts.next()?;
            (kind == "blob").then(|| oid.to_owned())
        });
        let Some(oid) = oid else {
            return Ok(None);
        };
        let size = self.git(&["cat-file", "-s", &oid], LOCAL_TIMEOUT)?;
        let size: u64 = trimmed(&size.stdout).parse().unwrap_or(u64::MAX);
        if size > max {
            return Err(GitError::TooLarge(PathBuf::from(rel), size));
        }
        let out = self.git(&["cat-file", "blob", &oid], LOCAL_TIMEOUT)?;
        Ok(Some(out.stdout))
    }

    /// [`Repo::file_at`] through the attached session. A name that resolves to nothing is
    /// told apart from a file whose blob can't be read by reading its folder's tree: only
    /// a path its folder doesn't list is "no file there".
    fn file_at_session(
        &self,
        commit: &str,
        rel: &str,
        max: u64,
    ) -> Result<Option<Vec<u8>>, GitError> {
        let unreadable = |why: &str| GitError::Command {
            args: vec!["cat-file".to_owned(), format!("{commit}:{rel}")],
            stderr: why.to_owned(),
        };
        let found = self
            .object(&format!("{commit}:{rel}"), max)
            .unwrap_or_else(|| Err(unreadable("no session")));
        match found {
            Ok(Object::Found {
                kind,
                data: Some(data),
                ..
            }) if kind == "blob" => return Ok(Some(data)),
            Ok(Object::Found { .. }) => return Ok(None),
            Err(GitError::TooLarge(_, size)) => {
                return Err(GitError::TooLarge(PathBuf::from(rel), size));
            }
            Err(e) => return Err(e),
            Ok(Object::Missing) => {}
        }
        let (dir, name) = match rel.rsplit_once('/') {
            Some((dir, name)) => (format!("{commit}:{dir}"), name),
            None => (format!("{commit}^{{tree}}"), rel),
        };
        match self
            .object(&dir, u64::MAX)
            .unwrap_or_else(|| Err(unreadable("no session")))?
        {
            Object::Found {
                kind,
                data: Some(tree),
                oid,
                ..
            } if kind == "tree" => {
                if raw_tree_names(&tree, oid.len() / 2).any(|n| n == name.as_bytes()) {
                    Err(unreadable("listed in its tree, but its blob can't be read"))
                } else {
                    Ok(None)
                }
            }
            // The folder is a file, or isn't there: no file at `rel`, if the commit is.
            Object::Found { .. } => Ok(None),
            Object::Missing if self.has_commit(commit) => Ok(None),
            Object::Missing => Err(unreadable("no such commit here")),
        }
    }

    /// The tree object id of the commit last checked out by mixtaped
    /// (`refs/mixtape/applied^{tree}`), or `None` if nothing has been applied here yet.
    ///
    /// # Errors
    /// Git failures.
    pub fn applied_tree(&self) -> Result<Option<String>, GitError> {
        let Some(commit) = self.applied()? else {
            return Ok(None);
        };
        self.tree_of(&commit).map(Some)
    }

    /// Every entry in `tree_oid` recursively as `(mode, blob_oid, path)` via
    /// `git ls-tree -r -z`.
    ///
    /// # Errors
    /// `InvalidPath`, `UnsafeTree` (malformed or non-UTF-8 entry), or git failures.
    pub fn list_tree(&self, tree_oid: &str) -> Result<Vec<(String, String, String)>, GitError> {
        Ok(self.listing(tree_oid)?.as_ref().clone())
    }

    /// [`Repo::list_tree`], read once per tree for a handle with a session attached.
    fn listing(&self, tree_oid: &str) -> Result<objects::Listing, GitError> {
        check_oid(tree_oid)?;
        if let Some(objects) = &self.objects
            && let Some(hit) = objects
                .trees
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .get(tree_oid)
        {
            return Ok(std::sync::Arc::clone(hit));
        }
        let listed = std::sync::Arc::new(if self.objects.is_some() {
            let mut entries = Vec::new();
            self.list_tree_through_session(tree_oid, "", 0, &mut entries)?;
            entries
        } else {
            self.list_tree_uncached(tree_oid)?
        });
        if let Some(objects) = &self.objects {
            objects
                .trees
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .insert(tree_oid.to_owned(), std::sync::Arc::clone(&listed));
        }
        Ok(listed)
    }

    /// What differs between trees `old` and `new`, entry by entry, with each side's mode
    /// and object id: from the two listings ([`Repo::list_tree`], read once per tree with
    /// a session attached), sorted by path. A path that is a file on one side and a folder
    /// on the other shows as the file deleted (or added) and the folder's files added (or
    /// deleted), as `git diff --no-renames` shows it.
    ///
    /// # Errors
    /// Not full object ids, or git fails.
    pub fn diff_tree(&self, old: &str, new: &str) -> Result<Vec<TreeChange>, GitError> {
        let (old, new) = (self.listing(old)?, self.listing(new)?);
        let map = |l: &objects::Listing| -> BTreeMap<String, (String, String)> {
            l.iter()
                .map(|(mode, oid, path)| (path.clone(), (mode.clone(), oid.clone())))
                .collect()
        };
        let (old, new) = (map(&old), map(&new));
        let mut out = Vec::new();
        for (path, before) in &old {
            match new.get(path) {
                None => out.push(TreeChange {
                    change: Change::Deleted,
                    path: path.clone(),
                    old: Some(before.clone()),
                    new: None,
                }),
                Some(after) if after != before => out.push(TreeChange {
                    change: Change::Modified,
                    path: path.clone(),
                    old: Some(before.clone()),
                    new: Some(after.clone()),
                }),
                Some(_) => {}
            }
        }
        for (path, after) in &new {
            if !old.contains_key(path) {
                out.push(TreeChange {
                    change: Change::Added,
                    path: path.clone(),
                    old: None,
                    new: Some(after.clone()),
                });
            }
        }
        out.sort_by(|a, b| a.path.cmp(&b.path));
        Ok(out)
    }

    /// `git ls-tree -r` read through the attached session: each tree object once, its
    /// entries in tree order, folders walked in place (and not listed themselves), modes as
    /// git prints them.
    fn list_tree_through_session(
        &self,
        tree_oid: &str,
        prefix: &str,
        depth: usize,
        out: &mut Vec<(String, String, String)>,
    ) -> Result<(), GitError> {
        /// Deeper than any tree a store holds; refused rather than walked.
        const MAX_DEPTH: usize = 256;
        /// Larger than any one folder's tree object a store holds.
        const MAX_TREE_OBJECT: u64 = 64 << 20;
        if depth > MAX_DEPTH {
            return Err(GitError::UnsafeTree("tree nested too deeply".to_owned()));
        }
        let data = match self.object(tree_oid, MAX_TREE_OBJECT) {
            Some(Ok(Object::Found {
                kind,
                data: Some(data),
                ..
            })) if kind == "tree" => data,
            Some(Err(e)) => return Err(e),
            _ => {
                return Err(GitError::Command {
                    args: vec!["ls-tree".to_owned(), tree_oid.to_owned()],
                    stderr: "not a tree here".to_owned(),
                });
            }
        };
        let id_len = tree_oid.len() / 2;
        let mut rest = &data[..];
        while !rest.is_empty() {
            let malformed = || GitError::UnsafeTree("malformed tree object".to_owned());
            let space = rest.iter().position(|&b| b == b' ').ok_or_else(malformed)?;
            let nul = rest.iter().position(|&b| b == 0).ok_or_else(malformed)?;
            if nul < space || rest.len() < nul + 1 + id_len {
                return Err(malformed());
            }
            let mode = std::str::from_utf8(&rest[..space])
                .ok()
                .and_then(|m| u32::from_str_radix(m, 8).ok())
                .ok_or_else(malformed)?;
            let name = std::str::from_utf8(&rest[space + 1..nul])
                .map_err(|_| GitError::UnsafeTree("non-UTF-8 path in tree".to_owned()))?;
            let oid = rest[nul + 1..nul + 1 + id_len].iter().fold(
                String::with_capacity(id_len * 2),
                |mut s, b| {
                    use std::fmt::Write as _;
                    let _ = write!(s, "{b:02x}");
                    s
                },
            );
            rest = &rest[nul + 1 + id_len..];
            let path = if prefix.is_empty() {
                name.to_owned()
            } else {
                format!("{prefix}/{name}")
            };
            // As git's `canon_mode`, which `ls-tree` prints.
            match mode & 0o170_000 {
                0o040_000 => self.list_tree_through_session(&oid, &path, depth + 1, out)?,
                0o100_000 => {
                    let mode = if mode & 0o111 == 0 {
                        "100644"
                    } else {
                        "100755"
                    };
                    out.push((mode.to_owned(), oid, path));
                }
                0o120_000 => out.push(("120000".to_owned(), oid, path)),
                _ => out.push(("160000".to_owned(), oid, path)),
            }
        }
        Ok(())
    }

    fn list_tree_uncached(
        &self,
        tree_oid: &str,
    ) -> Result<Vec<(String, String, String)>, GitError> {
        let out = self.git(&["ls-tree", "-r", "-z", tree_oid], LOCAL_TIMEOUT)?;
        let mut entries = Vec::new();
        for raw in out.stdout.split(|&b| b == 0).filter(|e| !e.is_empty()) {
            let Some(tab) = raw.iter().position(|&b| b == b'\t') else {
                return Err(GitError::UnsafeTree("malformed ls-tree entry".to_owned()));
            };
            let meta = std::str::from_utf8(&raw[..tab])
                .map_err(|_| GitError::UnsafeTree("non-UTF-8 ls-tree metadata".to_owned()))?;
            let path = std::str::from_utf8(&raw[tab + 1..])
                .map_err(|_| GitError::UnsafeTree("non-UTF-8 path in tree".to_owned()))?;
            let mut parts = meta.split_whitespace();
            let (Some(mode), Some(_kind), Some(oid), None) =
                (parts.next(), parts.next(), parts.next(), parts.next())
            else {
                return Err(GitError::UnsafeTree(
                    "malformed ls-tree metadata".to_owned(),
                ));
            };
            check_oid(oid)?;
            entries.push((mode.to_owned(), oid.to_owned(), path.to_owned()));
        }
        Ok(entries)
    }

    /// The first line (subject) of `commit`'s message, or `None` when the commit isn't in
    /// this repo or has no message. Uses the handle's batched `cat-file` session when
    /// [`Self::with_objects`] attached one.
    ///
    /// # Errors
    /// `InvalidPath` when `commit` isn't a full SHA-1 object id, or git fails.
    pub fn commit_subject(&self, commit: &str) -> Result<Option<String>, GitError> {
        const MAX_COMMIT_BYTES: u64 = 64 * 1024;
        check_oid(commit)?;
        if let Some(found) = self.object(commit, MAX_COMMIT_BYTES) {
            return match found {
                Ok(Object::Found {
                    kind,
                    data: Some(data),
                    ..
                }) if kind == "commit" => Ok(parse_commit_subject(&data)),
                Ok(Object::Missing | Object::Found { .. }) | Err(GitError::TooLarge(..)) => {
                    Ok(None)
                }
                Err(e) => Err(e),
            };
        }
        let out = match self.git(&["log", "-1", "--format=%s", commit], LOCAL_TIMEOUT) {
            Ok(out) => out,
            Err(GitError::Command { .. }) => return Ok(None),
            Err(e) => return Err(e),
        };
        let subject = trimmed(&out.stdout);
        Ok((!subject.is_empty()).then_some(subject))
    }

    /// Reads blob `oid` up to `max_bytes`.
    ///
    /// # Errors
    /// `InvalidPath`, `TooLarge` when the blob exceeds `max_bytes`, or git failures.
    pub fn read_blob(&self, oid: &str, max_bytes: u64) -> Result<Vec<u8>, GitError> {
        check_oid(oid)?;
        if let Some(found) = self.object(oid, max_bytes) {
            return match found {
                Ok(Object::Found {
                    kind,
                    data: Some(data),
                    ..
                }) if kind == "blob" => Ok(data),
                Err(GitError::TooLarge(_, size)) => {
                    Err(GitError::TooLarge(PathBuf::from(oid), size))
                }
                Err(e) => Err(e),
                Ok(_) => Err(GitError::Command {
                    args: vec!["cat-file".to_owned(), "blob".to_owned(), oid.to_owned()],
                    stderr: "not a blob here".to_owned(),
                }),
            };
        }
        let size_out = self.git(&["cat-file", "-s", oid], LOCAL_TIMEOUT)?;
        let size: u64 = trimmed(&size_out.stdout)
            .parse()
            .map_err(|_| GitError::UnsafeTree("unreadable blob size".to_owned()))?;
        if size > max_bytes {
            return Err(GitError::TooLarge(PathBuf::from(oid), size));
        }
        let out = self.git(&["cat-file", "blob", oid], LOCAL_TIMEOUT)?;
        if out.stdout.len() as u64 > max_bytes {
            return Err(GitError::TooLarge(
                PathBuf::from(oid),
                out.stdout.len() as u64,
            ));
        }
        Ok(out.stdout)
    }

    /// Every file under folder `rel` in `commit` with its tree mode (`100644`, `100755`,
    /// `120000` for a link), as paths from the repo's top.
    ///
    /// # Errors
    /// `InvalidPath`, or git fails.
    pub fn tree_entries(&self, commit: &str, rel: &str) -> Result<Vec<(String, String)>, GitError> {
        check_oid(commit)?;
        check_rel(Path::new(rel))?;
        let out = self.git(
            &[
                os("ls-tree"),
                os("-r"),
                os("-z"),
                os("--full-tree"),
                os(commit),
                os("--"),
                os(rel),
            ],
            LOCAL_TIMEOUT,
        )?;
        Ok(nul_split(&out.stdout)
            .filter_map(|entry| {
                let (meta, path) = entry.split_once('\t')?;
                Some((meta.split(' ').next()?.to_owned(), path.to_owned()))
            })
            .collect())
    }

    /// The tree mode of the file at `rel` in `commit`, such as `100755` for an executable
    /// file. None when there is nothing there.
    ///
    /// # Errors
    /// `InvalidPath`, or git fails.
    pub fn mode_at(&self, commit: &str, rel: &str) -> Result<Option<String>, GitError> {
        check_oid(commit)?;
        check_rel(Path::new(rel))?;
        let out = self.git(
            &[
                os("ls-tree"),
                os("-z"),
                os("--full-tree"),
                os(commit),
                os("--"),
                os(rel),
            ],
            LOCAL_TIMEOUT,
        )?;
        Ok(nul_split(&out.stdout).find_map(|entry| {
            let (meta, path) = entry.split_once('\t')?;
            (path == rel).then(|| meta.split(' ').next().unwrap_or_default().to_owned())
        }))
    }

    /// A unified diff of `rel` (a file or folder) from `base` to `head`, without colour,
    /// external diff tools or text conversion.
    ///
    /// # Errors
    /// `InvalidPath`, or git fails.
    pub fn diff(&self, base: &str, head: &str, rel: &str) -> Result<String, GitError> {
        check_oid(base)?;
        check_oid(head)?;
        check_rel(Path::new(rel))?;
        let out = self.git(
            &[
                os("diff"),
                os("--no-color"),
                os("--no-ext-diff"),
                os("--no-textconv"),
                os("--no-renames"),
                os(base),
                os(head),
                os("--"),
                os(rel),
            ],
            LOCAL_TIMEOUT,
        )?;
        Ok(String::from_utf8_lossy(&out.stdout).into_owned())
    }

    /// The commits `head` has that `base` doesn't, newest first, as (id, subject, whether
    /// the hub made it: its message carries the [`MIXTAPE_TRAILER`]).
    ///
    /// # Errors
    /// Not full commit ids, or git fails.
    pub fn commits_between(
        &self,
        base: &str,
        head: &str,
    ) -> Result<Vec<(String, String, bool)>, GitError> {
        let log = self.range_log(base, head)?;
        Ok(log
            .commits
            .iter()
            .map(|(id, trailers, subject)| {
                (
                    id.clone(),
                    subject.clone(),
                    trailers.iter().any(|v| v == "hub"),
                )
            })
            .collect())
    }

    /// Walks commits reachable from `head` and not from `base`, verifying `base` is an
    /// ancestor of `head` and returning each commit's OID plus every trimmed
    /// `Mixtape-Change` trailer value. Fails closed if `base` is not an ancestor of `head`
    /// or if more than `max_commits` commits lie between them. One `git log` (shared with
    /// [`Repo::commits_between`] over the same range when a session is attached).
    ///
    /// # Errors
    /// Invalid OIDs, non-ancestor `base`, too many commits, or git failure.
    pub fn commit_change_trailers(
        &self,
        base: &str,
        head: &str,
        max_commits: usize,
    ) -> Result<Vec<(String, Vec<String>)>, GitError> {
        let log = self.range_log(base, head)?;
        // `base` is an ancestor of `head` exactly when it is `head` or one of the commits
        // just outside the range whose children are in it.
        if base != head && !log.boundary.iter().any(|b| b == base) {
            return Err(GitError::Command {
                args: vec!["merge-base".to_owned(), "--is-ancestor".to_owned()],
                stderr: format!("{base} is not an ancestor of {head}"),
            });
        }
        if log.commits.len() > max_commits {
            return Err(GitError::Command {
                args: vec!["log".to_owned()],
                stderr: format!("more than {max_commits} commits between {base} and {head}"),
            });
        }
        Ok(log
            .commits
            .iter()
            .map(|(id, trailers, _)| (id.clone(), trailers.clone()))
            .collect())
    }

    /// The commits `head` has that `base` doesn't, newest first, with their
    /// `Mixtape-Change` trailer values and subjects, and the boundary commits: one
    /// `git log --boundary`, kept for the handle's session when one is attached.
    fn range_log(
        &self,
        base: &str,
        head: &str,
    ) -> Result<std::sync::Arc<objects::RangeLog>, GitError> {
        check_oid(base)?;
        check_oid(head)?;
        let key = (base.to_owned(), head.to_owned());
        if let Some(objects) = &self.objects
            && let Some(hit) = objects
                .logs
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .get(&key)
        {
            return Ok(std::sync::Arc::clone(hit));
        }
        let format = format!(
            "--format=%m%H%x1f%(trailers:key={MIXTAPE_TRAILER_KEY},valueonly,unfold,separator=%x1e)%x1f%s"
        );
        let out = self.git(
            &[
                "log",
                "-z",
                "--boundary",
                "--no-color",
                "--no-show-signature",
                &format,
                &format!("{base}..{head}"),
            ],
            LOCAL_TIMEOUT,
        )?;
        let mut log = objects::RangeLog::default();
        for record in out.stdout.split(|&b| b == 0).filter(|r| !r.is_empty()) {
            let record = String::from_utf8_lossy(record);
            let mut parts = record.split('\x1f');
            let (Some(mark_id), Some(trailer), Some(subject), None) =
                (parts.next(), parts.next(), parts.next(), parts.next())
            else {
                // Malformed record: mark as an untrusted commit with no trailers.
                log.commits.push((String::new(), Vec::new(), String::new()));
                continue;
            };
            if let Some(id) = mark_id.strip_prefix('-') {
                log.boundary.push(id.to_owned());
                continue;
            }
            let id = mark_id.trim_start_matches(['>', '<']);
            let values: Vec<String> = if trailer.contains('\t') {
                Vec::new()
            } else {
                trailer
                    .split('\x1e')
                    .map(str::trim)
                    .filter(|v| !v.is_empty())
                    .map(str::to_owned)
                    .collect()
            };
            log.commits
                .push((id.to_owned(), values, subject.to_owned()));
        }
        let log = std::sync::Arc::new(log);
        if let Some(objects) = &self.objects {
            objects
                .logs
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .insert(key, std::sync::Arc::clone(&log));
        }
        Ok(log)
    }

    /// The files `commit` changed compared with its first parent.
    ///
    /// # Errors
    /// Not a full commit id, a commit without a parent, or git fails.
    pub fn paths_in_commit(&self, commit: &str) -> Result<Vec<String>, GitError> {
        check_oid(commit)?;
        let out = self.git(
            &[
                "diff",
                "--name-only",
                "-z",
                "--no-renames",
                "--no-ext-diff",
                &format!("{commit}^1"),
                commit,
            ],
            LOCAL_TIMEOUT,
        )?;
        Ok(nul_split(&out.stdout).collect())
    }

    fn status_of(&self, rel: &Path) -> Result<Vec<u8>, GitError> {
        let out = self.git(
            &[
                os("status"),
                os("--porcelain=v1"),
                os("-z"),
                os("--untracked-files=all"),
                os("--ignored=no"),
                os("--"),
                rel.as_os_str(),
            ],
            LOCAL_TIMEOUT,
        )?;
        Ok(out.stdout)
    }

    fn head_exists(&self) -> Result<bool, GitError> {
        let out = self.run(&["rev-parse", "--verify", "--quiet", "HEAD"], LOCAL_TIMEOUT)?;
        Ok(out.status.success())
    }

    /// True when the working-tree content of `rel` equals HEAD's.
    fn matches_head(&self, rel: &Path) -> Result<bool, GitError> {
        let args = [
            os("diff"),
            os("--quiet"),
            os("--no-ext-diff"),
            os("--no-textconv"),
            os("HEAD"),
            os("--"),
            rel.as_os_str(),
        ];
        let out = self.run(&args, LOCAL_TIMEOUT)?;
        match out.status.code() {
            Some(0) => Ok(true),
            Some(1) => Ok(false),
            _ => Err(command_error(&args, &out)),
        }
    }

    fn config(&self, key: &str) -> Result<Option<String>, GitError> {
        let args = ["config", "--get", key];
        let out = self.run(&args, LOCAL_TIMEOUT)?;
        match out.status.code() {
            Some(0) => Ok(Some(trimmed(&out.stdout))),
            Some(1) => Ok(None),
            _ => Err(command_error(&args, &out)),
        }
    }

    fn git<S: AsRef<OsStr>>(&self, args: &[S], timeout: Duration) -> Result<Output, GitError> {
        let out = self.run(args, timeout)?;
        if out.status.success() {
            Ok(out)
        } else {
            Err(command_error(args, &out))
        }
    }

    /// Runs git with `input` on its stdin, written from another thread so a large input
    /// can't fill the pipe while git's output waits to be read.
    fn git_with_input(&self, args: &[&str], input: Vec<u8>) -> Result<Output, GitError> {
        use std::io::Write as _;
        let (reader, mut writer) = io::pipe()?;
        let feeder = std::thread::spawn(move || {
            // git may stop reading early; a broken pipe then is not an error here.
            let _ = writer.write_all(&input);
        });
        let out = self.run_with(args, LOCAL_TIMEOUT, true, |cmd| {
            cmd.stdin(Stdio::from(reader));
        });
        let _ = feeder.join();
        let out = out?;
        if out.status.success() {
            Ok(out)
        } else {
            Err(command_error(args, &out))
        }
    }

    fn run<S: AsRef<OsStr>>(&self, args: &[S], timeout: Duration) -> Result<Output, GitError> {
        self.run_with(args, timeout, true, |_| {})
    }

    /// Runs git with `input` on its standard input.
    fn run_input<S: AsRef<OsStr>>(
        &self,
        args: &[S],
        input: &[u8],
        timeout: Duration,
    ) -> Result<Output, GitError> {
        let mut cmd = tokio::process::Command::from(self.command(args, true));
        cmd.stdin(Stdio::piped()).kill_on_drop(true);
        let waited = RUNTIME.with(|rt| match rt {
            Ok(rt) => Ok(rt.block_on(async {
                tokio::time::timeout(timeout, async {
                    use tokio::io::AsyncWriteExt as _;
                    let mut child = cmd.spawn()?;
                    if let Some(mut stdin) = child.stdin.take() {
                        stdin.write_all(input).await?;
                    }
                    child.wait_with_output().await
                })
                .await
            })),
            Err(e) => Err(GitError::Io(io::Error::other(e.to_string()))),
        })?;
        match waited {
            Ok(output) => Ok(output?),
            Err(_) => Err(GitError::Timeout(describe(args))),
        }
    }

    /// git in this repo, with hooks, prompts and other repos shut out; output piped.
    /// `literal_pathspecs` is off only for commands that refuse it and take plain
    /// pathnames, not pathspecs (`check-ignore`).
    fn command<S: AsRef<OsStr>>(&self, args: &[S], literal_pathspecs: bool) -> Command {
        let mut cmd = Command::new("git");
        cmd.current_dir(&self.root);
        if literal_pathspecs {
            cmd.arg("--literal-pathspecs");
        }
        cmd.args([
            "-c",
            "core.hooksPath=/dev/null",
            "-c",
            "core.editor=true",
            "-c",
            "core.fsmonitor=false",
            // No background `git gc` or maintenance started by a commit while the hub
            // holds its git lock.
            "-c",
            "maintenance.auto=false",
            // Only git's own transports: no `<helper>::` remote, which would start whatever
            // git-remote-<helper> program is installed.
            "-c",
            "protocol.allow=never",
            "-c",
            "protocol.https.allow=always",
            "-c",
            "protocol.http.allow=always",
            "-c",
            "protocol.ssh.allow=always",
            "-c",
            "protocol.git.allow=always",
            "-c",
            "protocol.file.allow=always",
        ])
        .args(args)
        .env("GIT_TERMINAL_PROMPT", "0")
        .env("GIT_ASKPASS", "")
        .env("SSH_ASKPASS", "")
        .env("SSH_ASKPASS_REQUIRE", "never")
        .env("GCM_INTERACTIVE", "never")
        .env("LC_ALL", "C")
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
        for var in CLEARED_ENV {
            cmd.env_remove(var);
        }
        cmd
    }

    /// `literal_pathspecs` is off only for commands that refuse it and take plain
    /// pathnames, not pathspecs (`check-ignore`).
    fn run_with<S: AsRef<OsStr>>(
        &self,
        args: &[S],
        timeout: Duration,
        literal_pathspecs: bool,
        extra: impl FnOnce(&mut Command),
    ) -> Result<Output, GitError> {
        let mut cmd = self.command(args, literal_pathspecs);
        extra(&mut cmd);
        // Wait for git on a small per-thread runtime: the kernel tells us when it exits and
        // both pipes are read without extra threads; on timeout git is killed with it.
        let mut cmd = tokio::process::Command::from(cmd);
        cmd.kill_on_drop(true);
        let waited = RUNTIME.with(|rt| match rt {
            // Built inside the runtime: tokio starts the child as soon as `output` is called.
            Ok(rt) => Ok(rt.block_on(async { tokio::time::timeout(timeout, cmd.output()).await })),
            Err(e) => Err(GitError::Io(io::Error::other(e.to_string()))),
        })?;
        match waited {
            Ok(output) => Ok(output?),
            Err(_) => Err(GitError::Timeout(describe(args))),
        }
    }
}

/// What `git status` says of a working tree.
#[derive(Debug, Default)]
struct LocalStatus {
    head: Option<String>,
    detached: bool,
    /// How many entries differ from HEAD.
    changes: usize,
}

/// The ref that records the commit Mixtape last checked out in one of its copies.
pub const APPLIED: &str = "refs/mixtape/applied";
/// In a copy's `.git` while a checkout is unfinished: the index from before it.
const OLD_INDEX: &str = "index.mixtape-old";
/// Beside it: what undoing the checkout needs ([`Undo`]).
const UNDO: &str = "mixtape-undo";
/// In the name of a new tree moved aside because what was saved in it couldn't be kept.
const UNKEPT: &str = ".mixtape-unkept-";

/// Where a copy's HEAD and recorded commit were before a checkout.
struct Before<'a> {
    head: Option<&'a str>,
    applied: Option<&'a str>,
}

/// What an unfinished checkout wrote beside the old index.
#[derive(Default)]
struct Undo {
    head: Option<String>,
    applied: Option<String>,
    /// The name of the old tree it replaced, beside the copy.
    tree: Option<String>,
}

impl Undo {
    fn read(git: &Path) -> Self {
        let text = std::fs::read_to_string(git.join(UNDO)).unwrap_or_default();
        let get = |key: &str| {
            text.lines()
                .find_map(|l| l.strip_prefix(key)?.strip_prefix('='))
                .map(str::trim)
                .filter(|v| !v.is_empty())
                .map(str::to_owned)
        };
        Self {
            head: get("head"),
            applied: get("applied"),
            tree: get("tree"),
        }
    }
}

/// A fresh hidden name beside `dir` for a new tree whose saves couldn't be kept.
fn unkept_of(dir: &Path) -> Result<PathBuf, GitError> {
    let aside = aside_of(dir)?;
    let name = aside.file_name().unwrap_or_default().to_string_lossy();
    Ok(aside.with_file_name(name.replacen(".mixtape-", UNKEPT, 1)))
}

/// What [`Repo::recover`] found beside a copy.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Recovered {
    /// An old tree, put back where it was.
    PutBack(PathBuf),
    /// An interrupted checkout, undone: the old tree is back, `.git` and all.
    Undone(PathBuf),
    /// An old tree whose changes were kept, which may hold something saved since: the
    /// owner's to look at and remove.
    Left(PathBuf),
    /// A new tree moved aside because what was saved in it couldn't be kept: the owner's to
    /// look at and remove.
    Unkept(PathBuf),
    /// Left as it is, and why.
    Failed(PathBuf, String),
}

/// Puts HEAD, the recorded commit ([`APPLIED`]) and the index of the `.git` at `git` back
/// as they were before a checkout (`before`, and the index set aside beside it).
fn undo_checkout(git: &Path, before: &Before<'_>) {
    let repo = Repo {
        root: git.parent().unwrap_or(git).to_path_buf(),
        objects: None,
    };
    match before.head {
        Some(r) if r.starts_with("refs/") => {
            let _ = repo.run(&["symbolic-ref", "HEAD", r], LOCAL_TIMEOUT);
        }
        Some(c) if !c.is_empty() => {
            let _ = repo.run(&["update-ref", "--no-deref", "HEAD", c], LOCAL_TIMEOUT);
        }
        _ => {}
    }
    match before.applied {
        Some(c) if !c.is_empty() => {
            let _ = repo.run(&["update-ref", APPLIED, c], LOCAL_TIMEOUT);
        }
        _ => {
            let _ = repo.run(&["update-ref", "-d", APPLIED], LOCAL_TIMEOUT);
        }
    }
    let _ = std::fs::remove_file(git.join("index"));
    let old = git.join(OLD_INDEX);
    if std::fs::metadata(&old).is_ok_and(|m| m.len() > 0) {
        let _ = std::fs::rename(&old, git.join("index"));
    }
    let _ = std::fs::remove_file(&old);
    let _ = std::fs::remove_file(git.join(UNDO));
}

/// Undoes a checkout a crash interrupted: `dir` holds `.git` (with the old index still set
/// aside) and perhaps part of a new tree; `aside` is the old tree it replaced, without its
/// `.git`, as `record` names it.
fn undo_unfinished(
    dir: &Path,
    aside: &Path,
    record: &Undo,
    keep: &mut dyn FnMut(&[LocalChange]) -> Result<(), String>,
) -> Result<(), String> {
    let git = dir.join(".git");
    let repo = Repo {
        root: dir.to_path_buf(),
        objects: None,
    };
    // Whatever was saved in the new tree, against what HEAD holds now.
    if repo.head_exists().unwrap_or(false) {
        let now = repo.head().map_err(|e| e.to_string())?.0;
        repo.keep_fresh(&now, keep)?;
    }
    undo_checkout(
        &git,
        &Before {
            head: record.head.as_deref(),
            applied: record.applied.as_deref(),
        },
    );
    let _ = set_writable(aside, true);
    let _ = set_writable(dir, true);
    std::fs::rename(&git, aside.join(".git")).map_err(|e| e.to_string())?;
    let _ = read_only(dir, false);
    std::fs::remove_dir_all(dir).map_err(|e| e.to_string())?;
    std::fs::rename(aside, dir).map_err(|e| e.to_string())?;
    read_only(dir, true).map_err(|e| e.to_string())
}

/// A git lock (`*.lock`) older than this in one of Mixtape's copies is left by a crash.
pub const STALE_LOCK: Duration = Duration::from_mins(5);

/// One path in one of Mixtape's copies that differs from the commit last checked out there.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct LocalChange {
    /// Relative to the copy, as its bytes on disk.
    pub path: PathBuf,
    pub content: Content,
}

/// Where a [`LocalChange`]'s content is.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Content {
    /// What is at this path holds it: a file, or anything else (a link, a folder) that the
    /// caller must decide about.
    OnDisk(PathBuf),
    /// Only git holds it.
    InGit {
        bytes: Vec<u8>,
        executable: bool,
        from: Origin,
    },
}

/// Where a version only git holds came from.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Origin {
    /// Staged in the copy's index.
    Index,
    /// In a commit made in the copy.
    Commit,
}

/// One record of `git diff --raw -z`.
struct Raw {
    new_mode: String,
    old_oid: String,
    new_oid: String,
    status: u8,
    path: PathBuf,
}

fn parse_raw(out: &[u8]) -> Vec<Raw> {
    let mut records = Vec::new();
    let mut fields = out.split(|b| *b == 0);
    while let (Some(head), Some(path)) = (fields.next(), fields.next()) {
        let head = String::from_utf8_lossy(head);
        let parts: Vec<&str> = head.trim_start_matches(':').split(' ').collect();
        if let [_, new_mode, old_oid, new_oid, status] = parts[..] {
            records.push(Raw {
                new_mode: new_mode.to_owned(),
                old_oid: old_oid.to_owned(),
                new_oid: new_oid.to_owned(),
                status: status.bytes().next().unwrap_or(b'M'),
                path: PathBuf::from(OsStr::from_bytes(path)),
            });
        }
    }
    records
}

/// A fresh hidden name beside `dir` to move its tree to: `.<name>.mixtape-<pid>-<n>`.
fn aside_of(dir: &Path) -> Result<PathBuf, GitError> {
    static N: std::sync::atomic::AtomicU32 = std::sync::atomic::AtomicU32::new(0);
    let (Some(parent), Some(name)) = (dir.parent(), dir.file_name()) else {
        return Err(GitError::InvalidPath(dir.to_path_buf()));
    };
    let n = N.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
    Ok(parent.join(format!(
        ".{}.mixtape-{}-{n}",
        name.to_string_lossy(),
        std::process::id()
    )))
}

/// Moves the old tree at `aside` back to `dir` (sealed again), returning `e`, or saying
/// where it is when it can't go back.
fn put_back(aside: &Path, dir: &Path, e: GitError) -> GitError {
    if std::fs::symlink_metadata(dir).is_err() && std::fs::rename(aside, dir).is_ok() {
        let _ = read_only(dir, true);
        return e;
    }
    GitError::Io(io::Error::other(format!(
        "{e}; the copy as it was is at {}",
        aside.display()
    )))
}

/// Removes every `*.lock` in `git_dir` (refs included, objects not) older than
/// [`STALE_LOCK`]: under mixtaped's own lock, nothing of Mixtape's holds one that long.
fn clear_stale_locks(git_dir: &Path) -> Result<(), GitError> {
    let mut dirs = vec![git_dir.to_path_buf()];
    while let Some(dir) = dirs.pop() {
        let Ok(entries) = std::fs::read_dir(&dir) else {
            continue;
        };
        for entry in entries.flatten() {
            let path = entry.path();
            let Ok(meta) = std::fs::symlink_metadata(&path) else {
                continue;
            };
            if meta.is_dir() {
                if entry.file_name() != "objects" {
                    dirs.push(path);
                }
                continue;
            }
            let old = meta
                .modified()
                .ok()
                .and_then(|t| t.elapsed().ok())
                .is_some_and(|age| age > STALE_LOCK);
            if meta.is_file() && old && path.extension().is_some_and(|e| e == "lock") {
                std::fs::remove_file(&path)?;
            }
        }
    }
    Ok(())
}

/// What a tree holds, path by path: size, change time and mode, without following links.
fn listing(root: &Path) -> std::collections::BTreeMap<PathBuf, (u64, i64, i64, u32)> {
    use std::os::unix::fs::MetadataExt as _;
    let mut out = std::collections::BTreeMap::new();
    let mut dirs = vec![PathBuf::new()];
    while let Some(rel) = dirs.pop() {
        for entry in std::fs::read_dir(root.join(&rel))
            .into_iter()
            .flatten()
            .flatten()
        {
            if rel.as_os_str().is_empty() && entry.file_name() == ".git" {
                continue;
            }
            let rel = rel.join(entry.file_name());
            let Ok(m) = std::fs::symlink_metadata(root.join(&rel)) else {
                continue;
            };
            if m.is_dir() {
                dirs.push(rel);
            } else {
                out.insert(rel, (m.len(), m.mtime(), m.mtime_nsec(), m.mode()));
            }
        }
    }
    out
}

/// Entries of the tree at `root` that are new or changed since `before` was listed.
fn late_changes(
    root: &Path,
    before: &std::collections::BTreeMap<PathBuf, (u64, i64, i64, u32)>,
) -> Vec<LocalChange> {
    listing(root)
        .into_iter()
        .filter(|(rel, now)| before.get(rel) != Some(now))
        .map(|(rel, _)| LocalChange {
            content: Content::OnDisk(root.join(&rel)),
            path: rel,
        })
        .collect()
}

/// Gives the owner's write bit to the folder `dir` itself, or takes it away.
fn set_writable(dir: &Path, writable: bool) -> Result<(), GitError> {
    use std::os::unix::fs::PermissionsExt as _;
    let mode = std::fs::symlink_metadata(dir)?.permissions().mode();
    let want = if writable {
        mode | 0o200
    } else {
        mode & !0o222
    };
    if want != mode {
        std::fs::set_permissions(dir, std::fs::Permissions::from_mode(want))?;
    }
    Ok(())
}

/// Takes the write bits off every file and folder in the working tree at `root`, the
/// folder itself included (`lock`), or gives the owner's back. Links aren't followed and
/// `.git` isn't touched; an entry already as wanted isn't written to.
fn read_only(root: &Path, lock: bool) -> Result<(), GitError> {
    use std::os::unix::fs::PermissionsExt as _;
    let mut dirs = vec![root.to_path_buf()];
    while let Some(dir) = dirs.pop() {
        // Writable first when unlocking, so its entries can be seen to; locked last.
        if !lock {
            set_writable(&dir, true)?;
        }
        for entry in std::fs::read_dir(&dir)? {
            let entry = entry?;
            if entry.file_name() == ".git" {
                continue;
            }
            let path = entry.path();
            let meta = std::fs::symlink_metadata(&path)?;
            if meta.is_dir() {
                dirs.push(path);
            } else if meta.is_file() {
                let mode = meta.permissions().mode();
                let want = if lock { mode & !0o222 } else { mode | 0o200 };
                if want != mode {
                    std::fs::set_permissions(&path, std::fs::Permissions::from_mode(want))?;
                }
            }
        }
        if lock {
            set_writable(&dir, false)?;
        }
    }
    Ok(())
}

thread_local! {
    /// One tiny runtime per blocking thread, reused across git commands. Callers run on
    /// `spawn_blocking` threads (or plain threads in tests), never inside async code.
    static RUNTIME: Result<tokio::runtime::Runtime, io::Error> =
        tokio::runtime::Builder::new_current_thread().enable_io().enable_time().build();
}

/// A pack of one tree being written by `git pack-objects`. Reading it streams the pack;
/// a git that failed or exceeds `max_bytes` shows as a read error. Dropping it stops git.
#[derive(Debug)]
pub struct TreePack {
    child: std::process::Child,
    stdout: std::process::ChildStdout,
    sent: u64,
    max_bytes: u64,
    done: bool,
}

impl Read for TreePack {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        if self.done {
            return Ok(0);
        }
        let n = self.stdout.read(buf)?;
        if n == 0 && !buf.is_empty() {
            self.done = true;
            let status = self.child.wait()?;
            if !status.success() {
                return Err(io::Error::other(format!(
                    "git pack-objects failed: {status}"
                )));
            }
            return Ok(0);
        }
        self.sent = self.sent.saturating_add(n as u64);
        if self.sent > self.max_bytes {
            self.done = true;
            let _ = self.child.kill();
            let _ = self.child.wait();
            return Err(io::Error::other(format!(
                "tree pack exceeds limit of {} bytes",
                self.max_bytes
            )));
        }
        Ok(n)
    }
}

impl Drop for TreePack {
    fn drop(&mut self) {
        if !self.done {
            let _ = self.child.kill();
            let _ = self.child.wait();
        }
    }
}

/// An isolated temporary git repository beside a copy, used to unpack and verify a hub
/// pack before moving its `.pack`/`.idx` into the live copy. Always removed on drop.
/// Its name uses `.stage-` rather than `.mixtape-`, so [`Repo::recover`] never mistakes it
/// for a moved-aside copy.
struct StageRepo {
    dir: PathBuf,
    repo: Repo,
}

impl StageRepo {
    fn new(copy_root: &Path) -> Result<Self, GitError> {
        use std::os::unix::fs::DirBuilderExt as _;
        static N: std::sync::atomic::AtomicU32 = std::sync::atomic::AtomicU32::new(0);
        let (Some(parent), Some(name)) = (copy_root.parent(), copy_root.file_name()) else {
            return Err(GitError::InvalidPath(copy_root.to_path_buf()));
        };
        let n = N.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let dir = parent.join(format!(
            ".{}.stage-{}-{n}",
            name.to_string_lossy(),
            std::process::id()
        ));
        std::fs::DirBuilder::new().mode(0o700).create(&dir)?;
        let repo = Repo {
            root: dir.clone(),
            objects: None,
        };
        if let Err(e) = repo.git(&["init", "--quiet"], LOCAL_TIMEOUT) {
            let _ = std::fs::remove_dir_all(&dir);
            return Err(e);
        }
        Ok(Self { dir, repo })
    }
}

impl StageRepo {
    /// Lets the staging repo read (never write) `copy_root`'s objects through
    /// `objects/info/alternates`, so a pack holding only what the copy lacks still checks
    /// as a complete tree. Nothing of the stage's is ever written into the copy's store.
    fn borrow_objects_of(&self, copy_root: &Path) -> Result<(), GitError> {
        let objects = copy_root.join(".git/objects").canonicalize()?;
        let line = objects.as_os_str().as_bytes();
        if line.contains(&b'\n') {
            return Err(GitError::InvalidPath(objects));
        }
        let info = self.repo.root.join(".git/objects/info");
        std::fs::create_dir_all(&info)?;
        let mut text = line.to_vec();
        text.push(b'\n');
        std::fs::write(info.join("alternates"), text)?;
        Ok(())
    }
}

impl Drop for StageRepo {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.dir);
    }
}

/// Checks a git tree entry path: non-empty, relative, no NUL, no `.` / `..` / empty
/// segments, and no `.git` component (case-insensitive). Returns its segments.
fn validate_tree_path(path: &[u8]) -> Result<Vec<Vec<u8>>, GitError> {
    if path.is_empty()
        || path.contains(&0)
        || path.starts_with(b"/")
        || path.starts_with(b"\\")
        || path.ends_with(b"/")
    {
        return Err(GitError::UnsafeTree(format!(
            "unsafe path {:?}",
            String::from_utf8_lossy(path)
        )));
    }
    let mut parts = Vec::new();
    for seg in path.split(|&b| b == b'/') {
        if seg.is_empty()
            || seg == b"."
            || seg == b".."
            || seg.eq_ignore_ascii_case(b".git")
            || seg.contains(&b'\\')
        {
            return Err(GitError::UnsafeTree(format!(
                "unsafe path {:?}",
                String::from_utf8_lossy(path)
            )));
        }
        parts.push(seg.to_vec());
    }
    Ok(parts)
}

/// A path with ASCII letters lowered: how a case-insensitive filesystem (APFS, NTFS)
/// looks a name up. Unicode case and normalisation aren't folded.
fn fold(parts: &[Vec<u8>]) -> Vec<Vec<u8>> {
    parts.iter().map(|p| p.to_ascii_lowercase()).collect()
}

/// Every file path and every folder above one, ASCII case folded, to find two paths a
/// case-insensitive filesystem would check out as one.
#[derive(Default)]
struct CaseFolded {
    files: std::collections::HashSet<Vec<Vec<u8>>>,
    dirs: std::collections::HashSet<Vec<Vec<u8>>>,
}

impl CaseFolded {
    fn insert(&mut self, parts: &[Vec<u8>]) -> Result<(), GitError> {
        let folded = fold(parts);
        let clash = |what: &str| {
            GitError::UnsafeTree(format!(
                "{} {what} on a filesystem that ignores case",
                join_path(parts)
            ))
        };
        if self.files.contains(&folded) || self.dirs.contains(&folded) {
            return Err(clash("collides with another path"));
        }
        for end in 1..folded.len() {
            let dir = &folded[..end];
            if self.files.contains(dir) {
                return Err(clash("sits under a file of the same name"));
            }
            self.dirs.insert(dir.to_vec());
        }
        self.files.insert(folded);
        Ok(())
    }
}

/// Checks that every symlink in `symlinks` (keyed by its case-folded path) stays inside the
/// tree (no absolute targets, no NUL, no `.git` component, no escaping via `..` even through
/// chained symlinks, no loops).
fn validate_symlinks(symlinks: &BTreeMap<Vec<Vec<u8>>, Vec<u8>>) -> Result<(), GitError> {
    const MAX_HOPS: usize = 40;
    for (link_path, initial_target) in symlinks {
        let mut stack: Vec<Vec<u8>> = link_path[..link_path.len() - 1].to_vec();
        let mut queue: std::collections::VecDeque<Vec<u8>> =
            parse_symlink_target(link_path, initial_target)?;
        let mut hops = 0usize;
        while let Some(seg) = queue.pop_front() {
            if seg.is_empty() || seg == b"." {
                continue;
            }
            if seg == b".." {
                if stack.pop().is_none() {
                    return Err(GitError::UnsafeTree(format!(
                        "symlink {} escapes the tree",
                        join_path(link_path)
                    )));
                }
                continue;
            }
            if seg.eq_ignore_ascii_case(b".git") {
                return Err(GitError::UnsafeTree(format!(
                    "symlink {} points into .git",
                    join_path(link_path)
                )));
            }
            // Looked up case folded, as macOS and Windows resolve `X` to a link named `x`.
            stack.push(seg.to_ascii_lowercase());
            if let Some(chained) = symlinks.get(&stack) {
                hops += 1;
                if hops > MAX_HOPS {
                    return Err(GitError::UnsafeTree(format!(
                        "symlink loop at {}",
                        join_path(link_path)
                    )));
                }
                let next_segs = parse_symlink_target(&stack, chained)?;
                stack.pop();
                for s in next_segs.into_iter().rev() {
                    queue.push_front(s);
                }
            }
        }
    }
    Ok(())
}

fn parse_symlink_target(
    link_path: &[Vec<u8>],
    target: &[u8],
) -> Result<std::collections::VecDeque<Vec<u8>>, GitError> {
    if target.is_empty()
        || target.contains(&0)
        || target.starts_with(b"/")
        || target.starts_with(b"\\")
        || target.contains(&b'\\')
    {
        return Err(GitError::UnsafeTree(format!(
            "symlink {} has an absolute or invalid target",
            join_path(link_path)
        )));
    }
    Ok(target.split(|&b| b == b'/').map(<[u8]>::to_vec).collect())
}

fn join_path(parts: &[Vec<u8>]) -> String {
    parts
        .iter()
        .map(|p| String::from_utf8_lossy(p).into_owned())
        .collect::<Vec<_>>()
        .join("/")
}

/// Refuses a remote git could take for an option or a command.
fn check_remote(remote: &str) -> Result<(), GitError> {
    if remote.starts_with('-') || remote.contains(['\n', '\0']) || remote.starts_with("ext::") {
        return Err(GitError::InvalidPath(PathBuf::from(remote)));
    }
    Ok(())
}

/// Accepts only full lowercase hex object ids, so nothing reaches git as an option.
///
/// # Errors
/// `InvalidPath` for anything else.
pub fn check_oid(oid: &str) -> Result<(), GitError> {
    let hex = oid
        .bytes()
        .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
    if hex && matches!(oid.len(), 40 | 64) {
        Ok(())
    } else {
        Err(GitError::InvalidPath(PathBuf::from(oid)))
    }
}

/// Accepts only non-empty relative paths made of plain components.
fn check_rel(rel: &Path) -> Result<(), GitError> {
    let plain = rel.components().all(|c| matches!(c, Component::Normal(_)));
    if rel.as_os_str().is_empty() || !plain {
        return Err(GitError::InvalidPath(rel.to_path_buf()));
    }
    Ok(())
}

/// The entry names of a raw tree object (`<mode> <name>\0<id bytes>` each), whose ids are
/// `id_len` bytes long. Stops at anything malformed.
fn raw_tree_names(tree: &[u8], id_len: usize) -> impl Iterator<Item = &[u8]> + '_ {
    let mut rest = tree;
    std::iter::from_fn(move || {
        let space = rest.iter().position(|&b| b == b' ')?;
        let nul = rest.iter().position(|&b| b == 0)?;
        if nul < space || rest.len() < nul + 1 + id_len {
            return None;
        }
        let name = &rest[space + 1..nul];
        rest = &rest[nul + 1 + id_len..];
        Some(name)
    })
}

/// The non-empty NUL-separated fields of `-z` output.
fn nul_split(bytes: &[u8]) -> impl Iterator<Item = String> + '_ {
    bytes
        .split(|b| *b == 0)
        .filter(|p| !p.is_empty())
        .map(|p| String::from_utf8_lossy(p).into_owned())
}

fn os(s: &str) -> &OsStr {
    OsStr::new(s)
}

fn parse_commit_subject(data: &[u8]) -> Option<String> {
    let text = std::str::from_utf8(data).ok()?;
    let (_, body) = text.split_once("\n\n")?;
    body.lines()
        .map(str::trim)
        .find(|l| !l.is_empty())
        .map(ToOwned::to_owned)
}

fn trimmed(bytes: &[u8]) -> String {
    String::from_utf8_lossy(bytes)
        .trim_end_matches(['\n', '\r'])
        .to_owned()
}

fn describe<S: AsRef<OsStr>>(args: &[S]) -> String {
    args.iter()
        .map(|a| a.as_ref().to_string_lossy().into_owned())
        .collect::<Vec<_>>()
        .join(" ")
}

fn command_error<S: AsRef<OsStr>>(args: &[S], out: &Output) -> GitError {
    GitError::Command {
        args: args
            .iter()
            .map(|a| a.as_ref().to_string_lossy().into_owned())
            .collect(),
        stderr: String::from_utf8_lossy(&out.stderr).trim().to_owned(),
    }
}
