//! Copies of what mixtaped replaces or removes when what takes its place doesn't hold the
//! same bytes, so nothing is lost (strategy, priority 1).
//!
//! A copy goes to `<replaced>/<UTC date>/<path inside the home>`, or `abs/<path>` for a
//! path outside it, before the original changes. It is written atomically (a temp file or
//! folder, then a rename), never through a link and within the `mixtape_fs::library`
//! limits. A copy is never overwritten: when one with other content is already there,
//! the new one gets `.1`, `.2` … after its name; one with the same content is reused.
//! Copying it back to the original path restores it.

use std::fs;
use std::io;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use mixtape_fs::library::{Tree, read_tree, write_file, write_tree};

/// How many copies of one path one day can hold.
const MAX_SUFFIX: u32 = 1000;
/// Copies are kept for this many days on which mixtaped kept anything, counted back from the
/// newest such day (not by the clock, so a clock that jumps removes nothing); older days
/// are removed the next time a copy is kept.
pub const RETENTION_DAYS: usize = 90;
/// When the copies hold more than this, the oldest days are removed the next time a copy
/// is kept, never the newest day, and never to make room for a newest day that is bigger
/// than this by itself.
pub const MAX_TOTAL_BYTES: u64 = 512 * 1024 * 1024;
/// Edits kept on this many most recent days are reported ([`Keeper::recent_under`]).
pub const RECENT_DAYS: u64 = 7;
/// At most this many entries are looked at to list kept copies.
const MAX_LOOKED: usize = 5000;

/// Where this pass keeps its copies.
#[derive(Clone, Debug)]
pub struct Keeper {
    root: PathBuf,
    home: PathBuf,
    date: String,
    now: u64,
    /// Old copies were pruned this pass.
    pruned: std::cell::Cell<bool>,
}

impl Keeper {
    /// Copies go under `root` (`Paths::replaced`), in a folder named for the UTC date of
    /// `now` (seconds since the Unix epoch).
    #[must_use]
    pub fn new(root: &Path, home: &Path, now: u64) -> Self {
        Self {
            root: root.to_path_buf(),
            home: home.to_path_buf(),
            date: utc_date(now),
            now,
            pruned: std::cell::Cell::new(false),
        }
    }

    /// The folder every copy goes under.
    #[must_use]
    pub fn root(&self) -> &Path {
        &self.root
    }

    /// Where a copy of the folder `original` goes today, for a writer that moves files there
    /// itself (the Artifacts mirror).
    #[must_use]
    pub fn folder_for(&self, original: &Path) -> PathBuf {
        self.root.join(self.rel(original))
    }

    /// The home folder copies' paths are given inside.
    #[must_use]
    pub fn home(&self) -> &Path {
        &self.home
    }

    /// Keeps a copy of a file that held `bytes`. Returns where it is.
    ///
    /// # Errors
    /// The copy couldn't be written; the caller then leaves the original alone.
    pub fn file(&self, original: &Path, bytes: &[u8], executable: bool) -> Result<PathBuf, String> {
        let mode = |m: &fs::Metadata| m.permissions().mode() & 0o111 != 0;
        self.place(
            original,
            |at| {
                fs::symlink_metadata(at).is_ok_and(|m| {
                    m.is_file() && m.len() == bytes.len() as u64 && mode(&m) == executable
                }) && fs::read(at).is_ok_and(|b| b == bytes)
            },
            |rel| {
                write_file(&self.root, rel, bytes).map_err(|e| e.to_string())?;
                if executable {
                    let at = self.root.join(rel);
                    let m = fs::symlink_metadata(&at).map_err(|e| e.to_string())?;
                    if m.is_file() {
                        let x = m.permissions().mode() | 0o111;
                        fs::set_permissions(&at, fs::Permissions::from_mode(x))
                            .map_err(|e| e.to_string())?;
                    }
                }
                Ok(())
            },
        )
    }

    /// Keeps a copy of a folder that held `tree` (read within the library's limits, with
    /// nothing in it skipped). Returns where it is.
    ///
    /// # Errors
    /// The copy couldn't be written; the caller then leaves the original alone.
    pub fn folder(&self, original: &Path, tree: &Tree) -> Result<PathBuf, String> {
        if !tree.skipped.is_empty() {
            return Err("it holds links or other things a copy can't carry".to_owned());
        }
        let digest = tree.digest();
        self.place(
            original,
            |at| {
                fs::symlink_metadata(at).is_ok_and(|m| m.is_dir())
                    && read_tree(at)
                        .ok()
                        .and_then(|t| t.exact_digest())
                        .is_some_and(|d| d == digest)
            },
            |rel| write_tree(&self.root, rel, tree).map_err(|e| e.to_string()),
        )
    }

    /// Finds the first free name for `original`'s copy (or one already holding the same
    /// content) and writes it there.
    fn place(
        &self,
        original: &Path,
        same: impl Fn(&Path) -> bool,
        write: impl Fn(&str) -> Result<(), String>,
    ) -> Result<PathBuf, String> {
        let rel = self.rel(original);
        self.ready_root()?;
        self.prune();
        for n in 0..=MAX_SUFFIX {
            let candidate = if n == 0 {
                rel.clone()
            } else {
                format!("{rel}.{n}")
            };
            let at = self.root.join(&candidate);
            match fs::symlink_metadata(&at) {
                Ok(_) if same(&at) => return Ok(at),
                Ok(_) => {}
                Err(e) if e.kind() == io::ErrorKind::NotFound => {
                    write(&candidate)?;
                    private(&at).map_err(|e| e.to_string())?;
                    return Ok(at);
                }
                Err(e) => return Err(e.to_string()),
            }
        }
        Err(format!(
            "{MAX_SUFFIX} other copies of it were already kept today"
        ))
    }

    /// Where copies of `original` go under each day's folder: the path inside the home,
    /// or `abs/` and the whole path.
    fn inside(&self, original: &Path) -> PathBuf {
        match original.strip_prefix(&self.home) {
            Ok(rest) if !rest.as_os_str().is_empty() => rest.to_path_buf(),
            _ => Path::new("abs").join(original.strip_prefix("/").unwrap_or(original)),
        }
    }

    /// The copy's path inside the root: the date, then [`Self::inside`], with any byte of
    /// a name that isn't UTF-8 written as `%XX`.
    fn rel(&self, original: &Path) -> String {
        use std::os::unix::ffi::OsStrExt as _;
        let rel = Path::new(&self.date).join(self.inside(original));
        let mut out = String::new();
        for chunk in rel.as_os_str().as_bytes().utf8_chunks() {
            out.push_str(chunk.valid());
            for b in chunk.invalid() {
                use std::fmt::Write as _;
                let _ = write!(out, "%{b:02X}");
            }
        }
        out
    }

    /// Removes all but the newest [`RETENTION_DAYS`] day folders, then the oldest days while
    /// the copies hold more than [`MAX_TOTAL_BYTES`] (never the newest, and not at all when
    /// the newest alone is bigger than that). Once per pass, only when a copy is about to be
    /// kept, before it is written.
    fn prune(&self) {
        if self.pruned.replace(true) {
            return;
        }
        let mut days = self.days();
        days.sort_unstable();
        let too_many = days.len().saturating_sub(RETENTION_DAYS);
        for day in days.drain(..too_many) {
            let _ = fs::remove_dir_all(self.root.join(day));
        }
        let Some(newest) = days.pop() else {
            return;
        };
        let newest_size = size_of(&self.root.join(&newest));
        if newest_size > MAX_TOTAL_BYTES {
            return;
        }
        let sizes: Vec<(String, u64)> = days
            .into_iter()
            .map(|d| {
                let n = size_of(&self.root.join(&d));
                (d, n)
            })
            .collect();
        let mut total = newest_size + sizes.iter().map(|(_, n)| n).sum::<u64>();
        for (day, n) in sizes {
            if total <= MAX_TOTAL_BYTES {
                break;
            }
            if fs::remove_dir_all(self.root.join(day)).is_ok() {
                total = total.saturating_sub(n);
            }
        }
    }

    /// The day folders under the root.
    fn days(&self) -> Vec<String> {
        fs::read_dir(&self.root)
            .into_iter()
            .flatten()
            .flatten()
            .filter_map(|e| e.file_name().into_string().ok())
            .filter(|n| n.len() == 10 && n.bytes().all(|b| b.is_ascii_digit() || b == b'-'))
            .collect()
    }

    /// The copies kept on the last [`RECENT_DAYS`] days of files that were inside the
    /// folder `original`, each with the path it was kept from: newest day first, at most
    /// `max`. Read only; links aren't followed.
    #[must_use]
    pub fn recent_under(&self, original: &Path, max: usize) -> Vec<(PathBuf, PathBuf)> {
        let inside = self.inside(original);
        let since = utc_date(self.now.saturating_sub((RECENT_DAYS - 1) * 86_400));
        let mut days: Vec<String> = self.days().into_iter().filter(|d| *d >= since).collect();
        days.sort_unstable_by(|a, b| b.cmp(a));
        let mut out = Vec::new();
        let mut looked = 0;
        for day in days {
            let base = self.root.join(day).join(&inside);
            let mut dirs = vec![PathBuf::new()];
            while let Some(rel) = dirs.pop() {
                let Ok(entries) = fs::read_dir(base.join(&rel)) else {
                    continue;
                };
                let mut names: Vec<_> = entries.flatten().map(|e| e.file_name()).collect();
                names.sort();
                for name in names {
                    looked += 1;
                    if out.len() >= max || looked > MAX_LOOKED {
                        return out;
                    }
                    let rel = rel.join(name);
                    match fs::symlink_metadata(base.join(&rel)) {
                        Ok(m) if m.is_dir() => dirs.push(rel),
                        Ok(m) if m.is_file() => out.push((original.join(&rel), base.join(&rel))),
                        _ => {}
                    }
                }
            }
        }
        out
    }

    /// Creates the root as a private folder (0700) if it is missing. Refuses a link
    /// there, so copies never land somewhere else.
    fn ready_root(&self) -> Result<(), String> {
        match fs::symlink_metadata(&self.root) {
            // Private every time, not only when made: copies can hold what the owner's
            // files held.
            Ok(m) if m.is_dir() => {
                fs::set_permissions(&self.root, fs::Permissions::from_mode(0o700))
                    .map_err(|e| e.to_string())
            }
            Ok(_) => Err(format!("{} isn't a folder", self.root.display())),
            Err(e) if e.kind() == io::ErrorKind::NotFound => fs::create_dir_all(&self.root)
                .and_then(|()| fs::set_permissions(&self.root, fs::Permissions::from_mode(0o700)))
                .map_err(|e| e.to_string()),
            Err(e) => Err(e.to_string()),
        }
    }
}

/// Makes a kept copy readable by its owner only: files 0600 (0700 when executable),
/// folders 0700, all the way down. Links are left alone.
fn private(path: &Path) -> io::Result<()> {
    let meta = fs::symlink_metadata(path)?;
    if meta.file_type().is_symlink() {
        return Ok(());
    }
    if meta.is_dir() {
        fs::set_permissions(path, fs::Permissions::from_mode(0o700))?;
        for entry in fs::read_dir(path)? {
            private(&entry?.path())?;
        }
        Ok(())
    } else {
        // The owner's bits only, execute kept (a copy must show what the file was).
        let mode = (meta.permissions().mode() & 0o700) | 0o600;
        fs::set_permissions(path, fs::Permissions::from_mode(mode))
    }
}

/// The bytes of the files under `dir`, without following links.
fn size_of(dir: &Path) -> u64 {
    let mut total = 0;
    let mut dirs = vec![dir.to_path_buf()];
    while let Some(d) = dirs.pop() {
        for e in fs::read_dir(&d).into_iter().flatten().flatten() {
            match fs::symlink_metadata(e.path()) {
                Ok(m) if m.is_dir() => dirs.push(e.path()),
                Ok(m) => total += m.len(),
                Err(_) => {}
            }
        }
    }
    total
}

/// `YYYY-MM-DD` for the UTC day holding `secs` since the Unix epoch.
fn utc_date(secs: u64) -> String {
    // Howard Hinnant's `civil_from_days`, for days since 1970-01-01.
    let z = i64::try_from(secs / 86_400).unwrap_or(i64::MAX / 2) + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let y = yoe + era * 400 + i64::from(m <= 2);
    format!("{y:04}-{m:02}-{d:02}")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn copies_are_private_and_their_folder_stays_so() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let root = home.join("replaced");
        fs::create_dir_all(&root).unwrap();
        fs::set_permissions(&root, fs::Permissions::from_mode(0o755)).unwrap();
        let keeper = Keeper::new(&root, &home, 0);
        let copy = keeper
            .file(&home.join(".codex/config.toml"), b"x", false)
            .unwrap();
        let mode = |p: &Path| fs::metadata(p).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode(&copy), 0o600);
        assert_eq!(mode(&root), 0o700);
    }

    #[test]
    fn dates_are_utc_days() {
        assert_eq!(utc_date(0), "1970-01-01");
        assert_eq!(utc_date(86_399), "1970-01-01");
        assert_eq!(utc_date(951_782_400), "2000-02-29");
        assert_eq!(utc_date(1_709_251_199), "2024-02-29");
        assert_eq!(utc_date(1_709_251_200), "2024-03-01");
        assert_eq!(utc_date(1_798_761_599), "2026-12-31");
    }

    #[test]
    fn copies_are_never_overwritten() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let keeper = Keeper::new(&home.join("state/replaced"), &home, 0);
        let original = home.join(".codex/AGENTS.md");
        let first = keeper.file(&original, b"one", false).unwrap();
        assert_eq!(
            first,
            home.join("state/replaced/1970-01-01/.codex/AGENTS.md")
        );
        assert_eq!(
            keeper.file(&original, b"one", false).unwrap(),
            first,
            "reused"
        );
        let second = keeper.file(&original, b"two", false).unwrap();
        assert_eq!(second, first.with_file_name("AGENTS.md.1"));
        assert_eq!(fs::read(&first).unwrap(), b"one");
        assert_eq!(fs::read(&second).unwrap(), b"two");
        assert_eq!(
            fs::metadata(home.join("state/replaced"))
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o700
        );

        let outside = keeper
            .file(Path::new("/srv/x/AGENTS.md"), b"o", false)
            .unwrap();
        assert_eq!(
            outside,
            home.join("state/replaced/1970-01-01/abs/srv/x/AGENTS.md")
        );

        std::os::unix::fs::symlink(tmp.path(), home.join("state/replaced/1970-01-01/.claude"))
            .unwrap();
        assert!(
            keeper
                .file(&home.join(".claude/CLAUDE.md"), b"c", false)
                .is_err(),
            "never through a link"
        );
        assert!(!tmp.path().join("CLAUDE.md").exists());
    }

    #[test]
    fn copies_keep_execute_bits_and_odd_names_and_old_days_go() {
        use std::os::unix::ffi::OsStrExt as _;
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let root = home.join("state/replaced");
        let day = 86_400;
        let old = Keeper::new(&root, &home, 0);
        let src = home.join("src");
        old.file(&src.join("a.sh"), b"#!/bin/sh\n", true).unwrap();
        let now = 10 * day;
        let keeper = Keeper::new(&root, &home, now);
        let script = keeper
            .file(&src.join("run.sh"), b"#!/bin/sh\n", true)
            .unwrap();
        assert_ne!(
            fs::metadata(&script).unwrap().permissions().mode() & 0o111,
            0
        );
        let plain = keeper
            .file(&src.join("run.sh"), b"#!/bin/sh\n", false)
            .unwrap();
        assert_ne!(plain, script, "another mode is another copy");
        assert!(
            root.join("1970-01-01").exists(),
            "within the newest days that hold copies"
        );
        let odd = src.join(std::ffi::OsStr::from_bytes(b"notes-\xff.md"));
        let at = keeper.file(&odd, b"odd", false).unwrap();
        assert!(at.ends_with("notes-%FF.md"), "{}", at.display());
        assert_eq!(keeper.recent_under(&src, 10).len(), 3);
        let later = Keeper::new(&root, &home, now + RECENT_DAYS * day);
        assert_eq!(
            later.recent_under(&src, 10),
            [],
            "only recent edits are reported"
        );
    }
}
