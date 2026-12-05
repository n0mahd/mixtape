//! Reading many git objects with one process: a scoped `git cat-file --batch` (contents)
//! or `--batch-check` (type and size) child, started on first use with the same hardened
//! command line and environment as every other git process ([`Repo::command`]), answered
//! one object at a time, stopped when the session drops.
//!
//! Every answer is bounded: a request that takes longer than the session's timeout has its
//! git killed by a watchdog thread, and the session refuses further requests rather than
//! reading out of step. Contents larger than the caller's limit are read past (so the
//! stream stays in step) and refused, never kept.
//!
//! [`Repo::with_objects`] attaches one session to a repo handle together with caches for
//! the things a review of one update reads more than once (a tree's listing, one range's
//! log), all keyed by object ids, which never change.

use std::collections::HashMap;
use std::io::{BufRead as _, BufReader, Read as _, Write as _};
use std::process::{Child, ChildStdin, ChildStdout, Stdio};
use std::sync::{Arc, Condvar, Mutex};
use std::time::{Duration, Instant};

use super::{GitError, Repo};

/// What `--batch` or `--batch-check` said about one object name.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Object {
    /// The object exists: its id, type (`blob`, `tree`, `commit`, `tag`) and size.
    Found {
        oid: String,
        kind: String,
        size: u64,
        /// Its bytes: present for a `--batch` read within the limit asked.
        data: Option<Vec<u8>>,
    },
    /// No such object, or the name doesn't resolve (`<rev>:<path>` naming nothing).
    Missing,
}

#[derive(Default)]
struct Watch {
    /// When the request in flight started.
    busy_since: Option<Instant>,
    stop: bool,
    killed: bool,
}

/// One `git cat-file --batch` (or `--batch-check`) child and the thread that bounds it.
pub struct ObjectSession {
    stdin: Option<ChildStdin>,
    stdout: BufReader<ChildStdout>,
    watch: Arc<(Mutex<Watch>, Condvar)>,
    watchdog: Option<std::thread::JoinHandle<()>>,
    contents: bool,
    broken: bool,
}

impl std::fmt::Debug for ObjectSession {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ObjectSession")
            .field("contents", &self.contents)
            .field("broken", &self.broken)
            .finish_non_exhaustive()
    }
}

impl ObjectSession {
    /// Starts `git cat-file --batch` (`contents`) or `--batch-check` in `repo`, each answer
    /// bounded by `timeout`.
    ///
    /// # Errors
    /// git can't start.
    pub fn start(repo: &Repo, contents: bool, timeout: Duration) -> Result<Self, GitError> {
        let mode = if contents { "--batch" } else { "--batch-check" };
        let mut child = repo
            .command(&["cat-file", mode], true)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()?;
        let (Some(stdin), Some(stdout)) = (child.stdin.take(), child.stdout.take()) else {
            let _ = child.kill();
            let _ = child.wait();
            return Err(GitError::Io(std::io::Error::other(
                "git cat-file didn't start",
            )));
        };
        let watch = Arc::new((Mutex::new(Watch::default()), Condvar::new()));
        let watchdog = {
            let watch = Arc::clone(&watch);
            std::thread::Builder::new()
                .name("git-cat-file-watch".to_owned())
                .spawn(move || guard(child, &watch, timeout))?
        };
        Ok(Self {
            stdin: Some(stdin),
            stdout: BufReader::new(stdout),
            watch,
            watchdog: Some(watchdog),
            contents,
            broken: false,
        })
    }

    /// Looks up `name` (an object id, `<commit>^{tree}`, `<commit>:<path>`). With a
    /// `--batch` session, an object of at most `max` bytes comes back with its bytes; a
    /// larger one is read past and refused with `TooLarge`.
    ///
    /// # Errors
    /// `InvalidPath` for a name git would read as two lines, `TooLarge`, `Timeout` when
    /// the watchdog stopped git, or a broken stream.
    pub fn get(&mut self, name: &str, max: u64) -> Result<Object, GitError> {
        if name.is_empty() || name.contains(['\n', '\r', '\0']) || name.trim() != name {
            return Err(GitError::InvalidPath(name.into()));
        }
        if self.broken {
            return Err(GitError::Io(std::io::Error::other(
                "git cat-file stopped earlier",
            )));
        }
        self.set_busy(true);
        let answer = self.ask(name, max);
        let killed = self.set_busy(false);
        match answer {
            Err(_) if killed => {
                self.broken = true;
                Err(GitError::Timeout(format!("cat-file {name}")))
            }
            Err(GitError::TooLarge(p, n)) => Err(GitError::TooLarge(p, n)),
            Err(e) => {
                self.broken = true;
                Err(e)
            }
            Ok(found) => Ok(found),
        }
    }

    fn ask(&mut self, name: &str, max: u64) -> Result<Object, GitError> {
        let stdin = self
            .stdin
            .as_mut()
            .ok_or_else(|| GitError::Io(std::io::Error::other("git cat-file has no input")))?;
        stdin.write_all(name.as_bytes())?;
        stdin.write_all(b"\n")?;
        stdin.flush()?;
        let mut header = Vec::new();
        self.stdout.read_until(b'\n', &mut header)?;
        if header.last() != Some(&b'\n') {
            return Err(GitError::Io(std::io::Error::other(
                "git cat-file ended mid-answer",
            )));
        }
        header.pop();
        let header = String::from_utf8_lossy(&header).into_owned();
        if let Some(rest) = header.strip_prefix(name)
            && matches!(rest, " missing" | " ambiguous")
        {
            return Ok(Object::Missing);
        }
        let mut parts = header.split(' ');
        let (Some(oid), Some(kind), Some(size), None) =
            (parts.next(), parts.next(), parts.next(), parts.next())
        else {
            return Err(GitError::Io(std::io::Error::other(format!(
                "unexpected cat-file answer {header:?}"
            ))));
        };
        super::check_oid(oid)?;
        let size: u64 = size
            .parse()
            .map_err(|_| GitError::Io(std::io::Error::other("unreadable object size")))?;
        let found = |data| Object::Found {
            oid: oid.to_owned(),
            kind: kind.to_owned(),
            size,
            data,
        };
        if !self.contents {
            return Ok(found(None));
        }
        // The bytes and a newline follow whatever the size; past `max` they are read and
        // dropped, so the next answer starts where it should.
        if size > max {
            let skipped = std::io::copy(
                &mut (&mut self.stdout).take(size.saturating_add(1)),
                &mut std::io::sink(),
            )?;
            if skipped != size.saturating_add(1) {
                return Err(GitError::Io(std::io::Error::other(
                    "git cat-file ended mid-object",
                )));
            }
            return Err(GitError::TooLarge(name.into(), size));
        }
        let len = usize::try_from(size).map_err(|_| GitError::TooLarge(name.into(), size))?;
        let mut data = vec![0; len + 1];
        self.stdout.read_exact(&mut data)?;
        if data.pop() != Some(b'\n') {
            return Err(GitError::Io(std::io::Error::other(
                "git cat-file answer out of step",
            )));
        }
        Ok(found(Some(data)))
    }

    /// Marks a request in flight (or done); returns whether the watchdog killed git.
    fn set_busy(&self, busy: bool) -> bool {
        let (lock, cv) = &*self.watch;
        let mut w = lock
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        w.busy_since = busy.then(Instant::now);
        cv.notify_all();
        w.killed
    }
}

impl Drop for ObjectSession {
    fn drop(&mut self) {
        // End of input lets git finish on its own; the watchdog then reaps it (or kills it).
        self.stdin = None;
        {
            let (lock, cv) = &*self.watch;
            let mut w = lock
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            w.stop = true;
            cv.notify_all();
        }
        if let Some(t) = self.watchdog.take() {
            let _ = t.join();
        }
    }
}

/// Owns the child: kills it when a request outlives `timeout`, and reaps it at the end.
fn guard(mut child: Child, watch: &(Mutex<Watch>, Condvar), timeout: Duration) {
    let (lock, cv) = watch;
    let mut w = lock
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    loop {
        if w.stop {
            break;
        }
        let wait = match w.busy_since {
            Some(since) if since.elapsed() >= timeout => {
                let _ = child.kill();
                w.killed = true;
                w.busy_since = None;
                timeout
            }
            Some(since) => timeout.saturating_sub(since.elapsed()),
            None => timeout,
        };
        w = cv
            .wait_timeout(w, wait)
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .0;
    }
    drop(w);
    // Input is closed by now: git exits by itself. Give it a moment, then make sure.
    let deadline = Instant::now() + Duration::from_secs(2);
    loop {
        match child.try_wait() {
            Ok(Some(_)) | Err(_) => return,
            Ok(None) if Instant::now() >= deadline => break,
            Ok(None) => std::thread::sleep(Duration::from_millis(2)),
        }
    }
    let _ = child.kill();
    let _ = child.wait();
}

/// One recursive listing of a tree: `(mode, oid, path)` per entry.
pub(crate) type Listing = Arc<Vec<(String, String, String)>>;

/// The commits of one range, newest first, from a single `git log --boundary`.
#[derive(Clone, Debug, Default)]
pub(crate) struct RangeLog {
    /// `(id, Mixtape-Change trailer values, subject)` for each commit in the range.
    pub commits: Vec<(String, Vec<String>, String)>,
    /// Commits just outside the range whose children are in it.
    pub boundary: Vec<String>,
}

/// What [`Repo::with_objects`] attaches: the sessions (started on first use) and the
/// caches. Shared by clones of the handle.
#[derive(Default)]
pub(crate) struct Objects {
    contents: Mutex<Option<ObjectSession>>,
    pub(crate) trees: Mutex<HashMap<String, Listing>>,
    pub(crate) logs: Mutex<HashMap<(String, String), Arc<RangeLog>>>,
}

impl std::fmt::Debug for Objects {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Objects").finish_non_exhaustive()
    }
}

impl Objects {
    /// Reads `name` through this handle's `--batch` session, starting it on first use.
    pub(crate) fn get(&self, repo: &Repo, name: &str, max: u64) -> Result<Object, GitError> {
        let mut slot = self
            .contents
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if slot.as_ref().is_none_or(|s| s.broken) {
            *slot = Some(ObjectSession::start(repo, true, super::LOCAL_TIMEOUT)?);
        }
        match slot.as_mut() {
            Some(s) => s.get(name, max),
            None => Err(GitError::Io(std::io::Error::other("no cat-file session"))),
        }
    }
}
