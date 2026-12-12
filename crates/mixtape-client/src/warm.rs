//! What `mxtp daemon` remembers between its passes, in memory only.
//!
//! Nothing here is ever written to disk: a remembered fingerprint in a file could be
//! forged by anything that can write the home, and a pass with nothing to do writes nothing
//! (decision 0042). A one-shot `mxtp run` starts [`Warm::cold`], which remembers
//! nothing and changes nothing about how a pass works.
//!
//! Two things are remembered:
//!
//! - **Each local copy's stamp** ([`CopyStamp`]): device, inode, mode, size and the
//!   modification and change times (to the nanosecond) of every file and folder in the
//!   copy, and of the parts of its `.git` that say what is checked out (`HEAD`, the index,
//!   `config`, `packed-refs`, `info/`, `refs/`, the folder itself). It is taken before and
//!   after a full check of the copy (git's own status, hidden entries, the commit last
//!   checked out); when both agree, nothing in the copy is newer than two seconds and
//!   every file and folder is read-only, the stamp is kept with the update's digest. The
//!   next pass of the same, already applied update takes the copy as checked when its stamp
//!   is the same and its `HEAD` and `refs/mixtape/applied`, read straight from `.git`,
//!   still name that commit: no git runs. Any difference at all (an edit, a `chmod`, a new
//!   or removed file, a planted link, a changed index or `HEAD`, another update) is a full
//!   check again, as every pass did before, keeping first whatever changed. Every
//!   [`FULL_EVERY`] the full check runs whatever the stamps say.
//! - **Outside skill folders' digests**, by a stamp of every entry in the folder, so a big
//!   folder of the owner's own skills is read once rather than every minute
//!   ([`crate::report::outside_with`]).
//!
//! The plan itself is never remembered: every pass plans afresh from the copies, so a link
//! removed or a config edited by hand is put right on the next pass.

use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant};

use mixtape_fs::read_cache::{ReadCache, StatKey};

/// How often a copy is checked in full whatever its stamp says.
pub const FULL_EVERY: Duration = Duration::from_mins(10);

/// At most this many entries are stamped in one copy or folder; past it nothing is kept.
const MAX_STAMPED: usize = 50_000;

/// Cached zero-secret inspection of one outside skill folder, remembered by [`TreeStamp`]
/// in memory only while `mxtp daemon` runs.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub(crate) struct OutsideSkillCache {
    pub digest: Option<String>,
    pub description: String,
    pub has_secret: bool,
    pub has_scripts: bool,
    pub has_flags: bool,
    pub blocked: Option<String>,
}

/// What `mxtp daemon` keeps between passes. [`Warm::cold`] (the default) keeps nothing.
#[derive(Debug, Default)]
pub struct Warm {
    enabled: bool,
    full_every: Duration,
    /// Keep stamps however new their entries are (tests only). Otherwise a stamp is kept
    /// only when every entry had settled ([`StatKey::settled_at`]: changed at least
    /// `RACY_WINDOW` before the stamp was taken), since an entry changed more recently
    /// could still change within the same tick of the file system's clock without its
    /// stamp moving.
    trust_fresh: bool,
    /// Copies taken as checked without running git, all told.
    taken: u64,
    copies: BTreeMap<String, CopyMark>,
    outside: BTreeMap<PathBuf, (TreeStamp, OutsideSkillCache)>,
}

/// A copy checked in full, and what it looked like then.
#[derive(Clone, Debug)]
struct CopyMark {
    digest: String,
    commit: String,
    tree: String,
    stamp: CopyStamp,
    at: Instant,
}

impl Warm {
    /// Remembers nothing: a one-shot run.
    #[must_use]
    pub fn cold() -> Self {
        Self::default()
    }

    /// Remembers between passes, checking each copy in full every [`FULL_EVERY`].
    #[must_use]
    pub fn daemon() -> Self {
        Self::every(FULL_EVERY)
    }

    /// Remembers between passes, checking each copy in full every `full_every`.
    #[must_use]
    pub fn every(full_every: Duration) -> Self {
        Self {
            enabled: true,
            full_every,
            ..Self::default()
        }
    }

    /// Keeps stamps however new their entries are. Only for tests, which can't wait two
    /// seconds after every change; `mxtp daemon` never does this.
    #[must_use]
    pub fn trusting_fresh_stamps(mut self) -> Self {
        self.trust_fresh = true;
        self
    }

    /// How many times a copy was taken as checked without running git.
    #[must_use]
    pub fn copies_taken_unchanged(&self) -> u64 {
        self.taken
    }

    /// How many copies are remembered as checked.
    #[must_use]
    pub fn copies_remembered(&self) -> usize {
        self.copies.len()
    }

    /// Whether the copy `key` at `dir`, for the update with `digest` pinning `tree`, is
    /// exactly as it was when last checked in full, recently enough. Reads only.
    pub(crate) fn copy_unchanged(
        &mut self,
        key: &str,
        dir: &Path,
        digest: &str,
        tree: &str,
    ) -> bool {
        let Some(mark) = self.copies.get(key) else {
            return false;
        };
        if !self.enabled
            || mark.digest != digest
            || mark.tree != tree
            || mark.at.elapsed() >= self.full_every
        {
            return false;
        }
        let Ok(now) = CopyStamp::of(dir) else {
            return false;
        };
        let same = now == mark.stamp
            && head_commit(dir).as_deref() == Some(mark.commit.as_str())
            && applied_commit(dir).as_deref() == Some(mark.commit.as_str());
        if same {
            self.taken += 1;
        }
        same
    }

    /// The stamp of the copy at `dir` before a full check, when anything is remembered,
    /// with the time taken just before it.
    pub(crate) fn before_check(&self, dir: &Path) -> Option<(i128, CopyStamp)> {
        let seen_ns = ReadCache::now();
        self.enabled
            .then(|| CopyStamp::of(dir).ok().map(|stamp| (seen_ns, stamp)))
            .flatten()
    }

    /// After a full check of the copy `key` at `dir` brought it to `commit`: remembered
    /// when its stamp is what it was before the check, settled and read-only; else
    /// forgotten, so the next pass checks it in full too.
    pub(crate) fn checked(
        &mut self,
        key: &str,
        dir: &Path,
        before: Option<(i128, CopyStamp)>,
        (digest, commit, tree): (&str, &str, &str),
    ) {
        self.copies.remove(key);
        let Some((seen_ns, before)) = before else {
            return;
        };
        let Ok(after) = CopyStamp::of(dir) else {
            return;
        };
        if after != before || !after.keepable(seen_ns, self.trust_fresh) {
            return;
        }
        if head_commit(dir).as_deref() != Some(commit)
            || applied_commit(dir).as_deref() != Some(commit)
        {
            return;
        }
        self.copies.insert(
            key.to_owned(),
            CopyMark {
                digest: digest.to_owned(),
                commit: commit.to_owned(),
                tree: tree.to_owned(),
                stamp: after,
                at: Instant::now(),
            },
        );
    }

    /// Forgets the copy `key`: a full check failed or wasn't made.
    pub(crate) fn forget_copy(&mut self, key: &str) {
        self.copies.remove(key);
    }

    /// The zero-secret metadata & digest of the folder at `dir` remembered for its stamp,
    /// or `compute`'s answer (remembered when the folder is settled). Without remembering,
    /// `compute` alone.
    pub(crate) fn outside_skill(
        &mut self,
        dir: &Path,
        compute: impl FnOnce() -> OutsideSkillCache,
    ) -> OutsideSkillCache {
        if !self.enabled {
            return compute();
        }
        let seen_ns = ReadCache::now();
        let Ok(stamp) = TreeStamp::of(dir) else {
            self.outside.remove(dir);
            return compute();
        };
        if let Some((seen, cached)) = self.outside.get(dir)
            && *seen == stamp
        {
            return cached.clone();
        }
        let cached = compute();
        if self.trust_fresh || stamp.settled_at(seen_ns) {
            self.outside
                .insert(dir.to_path_buf(), (stamp, cached.clone()));
        } else {
            self.outside.remove(dir);
        }
        cached
    }

    /// The digest of the folder at `dir` remembered for its stamp, or `compute`'s answer
    /// (remembered when the folder is settled). Without remembering, `compute` alone.
    #[cfg(test)]
    pub(crate) fn outside_digest(
        &mut self,
        dir: &Path,
        compute: impl FnOnce() -> Option<String>,
    ) -> Option<String> {
        self.outside_skill(dir, || OutsideSkillCache {
            digest: compute(),
            ..OutsideSkillCache::default()
        })
        .digest
    }

    /// Forgets outside folders not seen in the last report.
    pub(crate) fn keep_outside(&mut self, seen: &[PathBuf]) {
        self.outside.retain(|p, _| seen.contains(p));
    }

    /// How many outside folders' digests are remembered.
    #[cfg(test)]
    #[must_use]
    pub fn outside_remembered(&self) -> usize {
        self.outside.len()
    }
}

/// Which `.git` folders a [`walk`] stamps without entering.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Git {
    /// None: every folder is entered.
    Enter,
    /// The one at the top (a copy's own).
    Top,
    /// Any (what [`mixtape_fs::library::read_tree`] skips).
    Any,
}

/// Every entry under a folder, by path inside it, links never followed.
fn walk(root: &Path, git: Git) -> Result<Vec<(PathBuf, StatKey)>, ()> {
    let top = fs::symlink_metadata(root).map_err(|_| ())?;
    if !top.is_dir() {
        return Err(());
    }
    let mut out = vec![(PathBuf::new(), StatKey::of(&top))];
    let mut dirs = vec![PathBuf::new()];
    while let Some(rel) = dirs.pop() {
        let mut names: Vec<_> = fs::read_dir(root.join(&rel))
            .map_err(|_| ())?
            .map(|e| e.map(|e| e.file_name()).map_err(|_| ()))
            .collect::<Result<_, _>>()?;
        names.sort();
        for name in names {
            let entry = rel.join(&name);
            let m = fs::symlink_metadata(root.join(&entry)).map_err(|_| ())?;
            let skipped = name == ".git"
                && match git {
                    Git::Enter => false,
                    Git::Top => rel.as_os_str().is_empty(),
                    Git::Any => true,
                };
            let enter = m.is_dir() && !skipped;
            out.push((entry.clone(), StatKey::of(&m)));
            if out.len() > MAX_STAMPED {
                return Err(());
            }
            if enter {
                dirs.push(entry);
            }
        }
    }
    Ok(out)
}

/// What a local copy looks like: every entry of its working tree, and the parts of its
/// `.git` that say what is checked out and how.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct CopyStamp {
    tree: Vec<(PathBuf, StatKey)>,
    git: Vec<(PathBuf, StatKey)>,
}

impl CopyStamp {
    /// The stamp of the copy at `dir`. Err when it can't be read whole, or `.git` isn't a
    /// real folder.
    pub(crate) fn of(dir: &Path) -> Result<Self, ()> {
        let tree = walk(dir, Git::Top)?;
        let git_dir = dir.join(".git");
        if !fs::symlink_metadata(&git_dir).is_ok_and(|m| m.is_dir()) {
            return Err(());
        }
        // The top of `.git` (each entry itself, so anything planted there shows), and
        // everything under refs/ and info/. Objects only add; they never change what is
        // checked out, and there can be many, so they aren't entered.
        let mut git = vec![(
            PathBuf::new(),
            StatKey::of(&fs::symlink_metadata(&git_dir).map_err(|_| ())?),
        )];
        let mut names: Vec<_> = fs::read_dir(&git_dir)
            .map_err(|_| ())?
            .map(|e| e.map(|e| e.file_name()).map_err(|_| ()))
            .collect::<Result<_, _>>()?;
        names.sort();
        for name in names {
            let at = git_dir.join(&name);
            let m = fs::symlink_metadata(&at).map_err(|_| ())?;
            if m.is_dir() && (name == "refs" || name == "info") {
                for (rel, stat) in walk(&at, Git::Enter)? {
                    git.push((PathBuf::from(&name).join(rel), stat));
                }
            } else {
                git.push((PathBuf::from(&name), StatKey::of(&m)));
            }
        }
        Ok(Self { tree, git })
    }

    /// Worth keeping: no file or folder in the working tree can be written (links aside,
    /// whose own mode means nothing, and `.git`, which checkouts leave writable), and
    /// nothing anywhere is too new to trust.
    fn keepable(&self, seen_ns: i128, trust_fresh: bool) -> bool {
        let read_only = self.tree.iter().all(|(rel, s)| {
            rel == Path::new(".git") || s.mode & 0o170_000 == 0o120_000 || s.mode & 0o222 == 0
        });
        let settled = trust_fresh
            || self
                .tree
                .iter()
                .chain(&self.git)
                .all(|(_, s)| s.settled_at(seen_ns));
        read_only && settled
    }
}

/// What an outside folder looks like: every entry in it, `.git` folders stamped but not
/// entered ([`mixtape_fs::library::read_tree`] skips them).
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct TreeStamp {
    /// Where the folder really is: another link target is another folder.
    root: PathBuf,
    entries: Vec<(PathBuf, StatKey)>,
}

impl TreeStamp {
    /// The stamp of the folder at `dir` (followed when `dir` itself is a link). Err when
    /// it can't be read whole.
    pub(crate) fn of(dir: &Path) -> Result<Self, ()> {
        let root = fs::canonicalize(dir).map_err(|_| ())?;
        let entries = walk(&root, Git::Any)?;
        Ok(Self { root, entries })
    }

    fn settled_at(&self, seen_ns: i128) -> bool {
        self.entries.iter().all(|(_, s)| s.settled_at(seen_ns))
    }
}

/// The largest ref or `HEAD` file read.
const MAX_REF: u64 = 4096;
/// The largest `packed-refs` read.
const MAX_PACKED_REFS: u64 = 1024 * 1024;

/// A small regular file inside the copy's real `.git` folder, never through a link.
fn git_file(dir: &Path, rel: &str, max: u64) -> Option<String> {
    use std::io::Read as _;
    let git = dir.join(".git");
    if !fs::symlink_metadata(&git).is_ok_and(|m| m.is_dir()) {
        return None;
    }
    let mut at = git.clone();
    for part in rel.split('/') {
        at.push(part);
        // No link anywhere on the way.
        if fs::symlink_metadata(&at).is_ok_and(|m| m.file_type().is_symlink()) {
            return None;
        }
    }
    let m = fs::symlink_metadata(&at).ok()?;
    if !m.is_file() || m.len() > max {
        return None;
    }
    let mut text = String::new();
    fs::File::open(&at)
        .ok()?
        .take(max)
        .read_to_string(&mut text)
        .ok()?;
    Some(text)
}

fn object_id(text: &str) -> Option<String> {
    let t = text.trim();
    ((t.len() == 40 || t.len() == 64) && t.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f')))
        .then(|| t.to_owned())
}

/// The commit a copy's `HEAD` names when it is detached (every copy mxtp checks out
/// is), read straight from `.git/HEAD`.
#[must_use]
pub(crate) fn head_commit(dir: &Path) -> Option<String> {
    object_id(&git_file(dir, "HEAD", MAX_REF)?)
}

/// The commit last checked out in a copy (`refs/mixtape/applied`), read straight from
/// `.git`: the loose ref, else `packed-refs`.
#[must_use]
pub(crate) fn applied_commit(dir: &Path) -> Option<String> {
    if let Some(text) = git_file(dir, mixtape_git::APPLIED, MAX_REF) {
        return object_id(&text);
    }
    let packed = git_file(dir, "packed-refs", MAX_PACKED_REFS)?;
    packed.lines().find_map(|line| {
        let (oid, name) = line.split_once(' ')?;
        (name.trim() == mixtape_git::APPLIED)
            .then(|| object_id(oid))
            .flatten()
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt as _;

    type Change = Box<dyn Fn(&Path)>;

    #[test]
    fn a_stamp_sees_every_kind_of_change() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("copy");
        fs::create_dir_all(dir.join(".git/refs/mixtape")).unwrap();
        fs::create_dir_all(dir.join("skills/a")).unwrap();
        fs::write(dir.join("skills/a/SKILL.md"), "a").unwrap();
        fs::write(dir.join(".git/HEAD"), "x").unwrap();
        let base = CopyStamp::of(&dir).unwrap();
        assert_eq!(CopyStamp::of(&dir).unwrap(), base, "nothing changed");

        let changes: Vec<(&str, Change)> = vec![
            (
                "an edit",
                Box::new(|d: &Path| fs::write(d.join("skills/a/SKILL.md"), "b").unwrap()),
            ),
            (
                "a chmod",
                Box::new(|d: &Path| {
                    fs::set_permissions(
                        d.join("skills/a/SKILL.md"),
                        fs::Permissions::from_mode(0o444),
                    )
                    .unwrap();
                }),
            ),
            (
                "a new file",
                Box::new(|d: &Path| fs::write(d.join("skills/a/new.md"), "n").unwrap()),
            ),
            (
                "a planted link",
                Box::new(|d: &Path| {
                    std::os::unix::fs::symlink("/etc", d.join("skills/evil")).unwrap();
                }),
            ),
            (
                "a removed file",
                Box::new(|d: &Path| fs::remove_file(d.join("skills/a/SKILL.md")).unwrap()),
            ),
            (
                "HEAD moved",
                Box::new(|d: &Path| fs::write(d.join(".git/HEAD"), "y").unwrap()),
            ),
            (
                "an index written",
                Box::new(|d: &Path| fs::write(d.join(".git/index"), "i").unwrap()),
            ),
            (
                "a ref set",
                Box::new(|d: &Path| {
                    fs::write(d.join(".git/refs/mixtape/applied"), "z").unwrap();
                }),
            ),
            (
                "info/exclude written",
                Box::new(|d: &Path| {
                    fs::create_dir_all(d.join(".git/info")).unwrap();
                    fs::write(d.join(".git/info/exclude"), "*").unwrap();
                }),
            ),
        ];
        for (what, change) in changes {
            let before = CopyStamp::of(&dir).unwrap();
            change(&dir);
            assert_ne!(CopyStamp::of(&dir).unwrap(), before, "{what}");
        }
        // `.git` swapped for a link: no stamp at all.
        let real = tmp.path().join("real-git");
        fs::rename(dir.join(".git"), &real).unwrap();
        std::os::unix::fs::symlink(&real, dir.join(".git")).unwrap();
        assert!(CopyStamp::of(&dir).is_err());
    }

    #[test]
    fn only_a_read_only_settled_copy_is_kept() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("copy");
        fs::create_dir_all(dir.join(".git")).unwrap();
        fs::write(dir.join("f"), "a").unwrap();
        fs::write(dir.join(".git/HEAD"), "x").unwrap();
        let stamp = CopyStamp::of(&dir).unwrap();
        let later = ReadCache::now() + 10_000_000_000;
        assert!(!stamp.keepable(later, false), "a writable file");
        fs::set_permissions(dir.join("f"), fs::Permissions::from_mode(0o444)).unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o555)).unwrap();
        let stamp = CopyStamp::of(&dir).unwrap();
        assert!(stamp.keepable(later, false));
        assert!(
            !stamp.keepable(ReadCache::now(), false),
            "just changed: not settled"
        );
        // Changed 1.9 s before the stamp was taken: still inside the racy window.
        let racy = ReadCache::now() + 1_900_000_000;
        assert!(!stamp.keepable(racy, false));
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o755)).unwrap();
    }

    #[test]
    fn head_and_the_applied_ref_are_read_straight_and_never_through_a_link() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("copy");
        let oid = "a".repeat(40);
        fs::create_dir_all(dir.join(".git/refs/mixtape")).unwrap();
        fs::write(dir.join(".git/HEAD"), format!("{oid}\n")).unwrap();
        assert_eq!(head_commit(&dir), Some(oid.clone()));
        assert_eq!(applied_commit(&dir), None);
        fs::write(
            dir.join(".git/packed-refs"),
            format!("# pack-refs with: peeled\n{oid} refs/mixtape/applied\n"),
        )
        .unwrap();
        assert_eq!(applied_commit(&dir), Some(oid.clone()));
        let other = "b".repeat(40);
        fs::write(dir.join(".git/refs/mixtape/applied"), &other).unwrap();
        assert_eq!(applied_commit(&dir), Some(other), "the loose ref first");
        fs::write(dir.join(".git/HEAD"), "ref: refs/heads/main\n").unwrap();
        assert_eq!(head_commit(&dir), None, "not detached");
        // A HEAD that is a link to somewhere else is never read.
        let elsewhere = tmp.path().join("HEAD");
        fs::write(&elsewhere, &oid).unwrap();
        fs::remove_file(dir.join(".git/HEAD")).unwrap();
        std::os::unix::fs::symlink(&elsewhere, dir.join(".git/HEAD")).unwrap();
        assert_eq!(head_commit(&dir), None);
    }

    #[test]
    fn an_outside_folders_digest_is_remembered_until_anything_in_it_changes() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("mine");
        fs::create_dir_all(&dir).unwrap();
        fs::write(dir.join("SKILL.md"), "one").unwrap();
        let mut warm = Warm::daemon();
        let calls = std::cell::Cell::new(0);
        let digest = |w: &mut Warm| {
            w.outside_digest(&dir, || {
                calls.set(calls.get() + 1);
                Some(fs::read_to_string(dir.join("SKILL.md")).unwrap())
            })
        };
        assert_eq!(digest(&mut warm).as_deref(), Some("one"));
        // Just written: too new to remember.
        assert_eq!(warm.outside_remembered(), 0);
        assert_eq!(digest(&mut warm).as_deref(), Some("one"));
        assert_eq!(calls.get(), 2);
        // Remembered once settled (a stamp from the past stands in for waiting).
        let stamp = TreeStamp::of(&dir).unwrap();
        warm.outside.insert(
            dir.clone(),
            (
                stamp,
                OutsideSkillCache {
                    digest: Some("one".to_owned()),
                    ..OutsideSkillCache::default()
                },
            ),
        );
        assert_eq!(digest(&mut warm).as_deref(), Some("one"));
        assert_eq!(calls.get(), 2, "read from memory");
        // Anything that changes the folder is read again: an edit, a touch (the time
        // alone), a chmod (the change time alone), the file swapped for another inode.
        let remember = |w: &mut Warm| {
            let stamp = TreeStamp::of(&dir).unwrap();
            let digest = fs::read_to_string(dir.join("SKILL.md")).ok();
            w.outside.insert(
                dir.clone(),
                (
                    stamp,
                    OutsideSkillCache {
                        digest,
                        ..OutsideSkillCache::default()
                    },
                ),
            );
        };
        let changes: Vec<(&str, Change)> = vec![
            (
                "an edit",
                Box::new(|d: &Path| fs::write(d.join("SKILL.md"), "two").unwrap()),
            ),
            (
                "a touch",
                Box::new(|d: &Path| {
                    let f = fs::File::options()
                        .write(true)
                        .open(d.join("SKILL.md"))
                        .unwrap();
                    f.set_modified(std::time::SystemTime::UNIX_EPOCH).unwrap();
                }),
            ),
            (
                "a chmod",
                Box::new(|d: &Path| {
                    fs::set_permissions(d.join("SKILL.md"), fs::Permissions::from_mode(0o600))
                        .unwrap();
                }),
            ),
            (
                "another inode",
                Box::new(|d: &Path| {
                    fs::write(d.join(".new"), "three").unwrap();
                    fs::rename(d.join(".new"), d.join("SKILL.md")).unwrap();
                }),
            ),
            (
                "a new file",
                Box::new(|d: &Path| fs::write(d.join("extra.md"), "x").unwrap()),
            ),
        ];
        for (what, change) in changes {
            remember(&mut warm);
            let before = calls.get();
            assert!(digest(&mut warm).is_some());
            assert_eq!(calls.get(), before, "remembered before {what}");
            change(&dir);
            digest(&mut warm);
            assert_eq!(calls.get(), before + 1, "{what} is read again");
        }
        // A cold run never remembers.
        let mut cold = Warm::cold();
        cold.outside_digest(&dir, || None);
        assert_eq!(cold.outside_remembered(), 0);
    }
}
