//! mxtp replaces itself with a build the owner's passkey signed (decision "Signed
//! self-updating mxtp").
//!
//! An update the owner signed may name an mxtp build per target by its SHA-256
//! ([`Manifest::client_builds`](mixtape_core::release::Manifest::client_builds)). A delegated
//! update can never change them (`crate::scope`), so the builds a machine acts on are always
//! ones the owner signed. When the installed mxtp (what `~/.local/bin/mxtp`, which
//! the service runs, leads to) isn't the build named for this machine, [`update`] downloads
//! it from the hub, checks its digest before anything can run it, and
//! swaps it in, keeping the one it replaces:
//!
//! ```text
//! ~/.local/lib/mixtape/versions/<sha256-16>/mxtp     one folder per build, mode 0755
//! ~/.local/lib/mixtape/versions/<sha256-16>/.install-complete   written last
//! ~/.local/lib/mixtape/current  -> versions/<new>/mxtp
//! ~/.local/lib/mixtape/previous -> versions/<old>/mxtp
//! ~/.local/bin/mxtp         -> ~/.local/lib/mixtape/current
//! ~/.local/state/mixtape-client/update-state.json   (0600) how the last swap went
//! ```
//!
//! The new build must answer `--version`, then runs this pass itself
//! (`mxtp run --after-self-update`). If it fails, `current` goes back to the previous
//! build at once, the failure is recorded for that digest (so a broken build is tried once,
//! not every minute) and reported as a fault on the hub's Machines page. A pass whose
//! installed build already is the signed one, or whose update names none for this machine,
//! writes nothing and asks the hub for nothing more (decision 0042). Only a binary this
//! layout installed is ever replaced: the plain `~/.local/bin/mxtp` the install script
//! puts there, or a build under `versions/` it leads to. A `~/.local/bin/mxtp` that
//! leads anywhere else (a package, a build folder), or none at all, is left to whoever put
//! it there.

use std::fs;
use std::io::{self, Read as _, Write};
use std::os::unix::fs::{OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use mixtape_core::distribution::{ProblemKind, ReportedProblem};
use mixtape_core::release::{ClientBuild, SignedRelease};
use mixtape_fs::read_cache::{ReadCache, StatKey};
use mixtape_verify::{ApplicableRelease, TrustLevel};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use crate::config::State;
use crate::fsx;

/// The most a build download may be.
pub const MAX_BUILD_BYTES: u64 = 64 * 1024 * 1024;

/// How long a new build gets to answer `--version`.
const PROBE_TIMEOUT: Duration = Duration::from_secs(5);

/// How long a build whose download didn't match the signed digest waits before it is
/// downloaded again: the hub serves new builds before the owner signs them.
pub const RETRY_REFUSED_SECS: u64 = 3600;

/// The marker a build's folder gets once its binary is in place and checked.
const COMPLETE: &str = ".install-complete";

/// This machine's target as builds name it (`linux-x86_64`, `macos-aarch64`), or None
/// where no mxtp build is made.
#[must_use]
pub fn this_target() -> Option<&'static str> {
    let os = if cfg!(target_os = "linux") {
        "linux"
    } else if cfg!(target_os = "macos") {
        "macos"
    } else {
        return None;
    };
    let arch = if cfg!(target_arch = "x86_64") {
        "x86_64"
    } else if cfg!(target_arch = "aarch64") {
        "aarch64"
    } else {
        return None;
    };
    mixtape_core::release::CLIENT_TARGETS
        .into_iter()
        .find(|t| t.split_once('-') == Some((os, arch)))
}

/// Where the builds, the links to them and the record of the last swap live.
#[derive(Clone, Debug)]
pub struct Layout {
    /// `~/.local/lib/mixtape`
    pub lib: PathBuf,
    /// `~/.local/bin/mxtp`, which the service and the person run.
    pub bin_link: PathBuf,
    /// `~/.local/state/mixtape-client/update-state.json`
    pub state: PathBuf,
}

impl Layout {
    #[must_use]
    pub fn new(home: &Path) -> Self {
        Self {
            lib: home.join(".local/lib/mixtape"),
            bin_link: home.join(".local/bin/mxtp"),
            state: home.join(".local/state/mixtape-client/update-state.json"),
        }
    }

    #[must_use]
    pub fn versions(&self) -> PathBuf {
        self.lib.join("versions")
    }

    #[must_use]
    pub fn current(&self) -> PathBuf {
        self.lib.join("current")
    }

    #[must_use]
    pub fn previous(&self) -> PathBuf {
        self.lib.join("previous")
    }

    /// The binary of the build whose SHA-256 starts with `prefix`.
    #[must_use]
    pub fn binary(&self, prefix: &str) -> PathBuf {
        self.versions().join(prefix).join("mxtp")
    }
}

/// How the last swap went.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Status {
    /// Swapped in; its first run hasn't finished yet.
    Pending,
    /// Swapped in and its first run finished.
    Ok,
    /// It failed to start or its first run failed, so the previous build is back. Not tried
    /// again until an update names another build.
    RolledBack,
    /// What the hub served wasn't the signed build; nothing changed. Tried again after
    /// [`RETRY_REFUSED_SECS`].
    Refused,
}

/// `update-state.json`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct UpdateState {
    /// SHA-256 of the build that was installed.
    pub from_sha256: String,
    /// SHA-256 of the signed build it was replaced with, or meant to be.
    pub target_sha256: String,
    pub status: Status,
    /// What went wrong, in words.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
    /// When it was refused (Unix seconds), for the retry.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub at: Option<u64>,
}

impl UpdateState {
    /// The record, or None when there is none (or it can't be read).
    #[must_use]
    pub fn load(path: &Path) -> Option<Self> {
        serde_json::from_slice(&fs::read(path).ok()?).ok()
    }

    fn save(&self, path: &Path) -> Result<(), String> {
        let mut bytes = serde_json::to_vec_pretty(self).map_err(|e| e.to_string())?;
        bytes.push(b'\n');
        fsx::write_private(path, &bytes).map_err(|e| format!("can't write {}: {e}", path.display()))
    }

    /// The problem this record stands for, in words that stay the same pass after pass.
    #[must_use]
    pub fn said(&self) -> Option<String> {
        let to = short(&self.target_sha256);
        let from = short(&self.from_sha256);
        let detail = self.detail.as_deref().unwrap_or("it failed");
        match self.status {
            Status::RolledBack => Some(format!(
                "the mxtp build {to} your passkey signed didn't work here ({detail}), so this machine went back to build {from}; it won't try {to} again until an update signs a newer build"
            )),
            Status::Refused => Some(format!(
                "the hub's mxtp build isn't the one your passkey signed ({detail}), so this machine stays at build {from}; put the signed build back in the hub's dist folder, or send an update to sign the new one"
            )),
            Status::Pending | Status::Ok => None,
        }
    }

    /// [`Self::said`] with its kind, for the report.
    #[must_use]
    pub fn problem(&self) -> Option<ReportedProblem> {
        let kind = match self.status {
            Status::RolledBack => ProblemKind::BuildRolledBack,
            Status::Refused => ProblemKind::BuildRefused,
            Status::Pending | Status::Ok => return None,
        };
        Some(ReportedProblem {
            kind,
            text: self.said()?,
        })
    }
}

/// The first 8 hex digits, as builds are shown.
fn short(sha: &str) -> &str {
    sha.get(..8).unwrap_or(sha)
}

fn prefix(sha: &str) -> &str {
    sha.get(..16).unwrap_or(sha)
}

/// The build `release` names for `target`, only ever one the owner signed: an update the
/// passkey signed names its own; a delegated one can't change them (`crate::scope` refuses
/// it), so the builds the last owner-signed update named stand.
#[must_use]
pub fn wanted(release: &ApplicableRelease, state: &State, target: &str) -> Option<ClientBuild> {
    let builds = match release.trust_level() {
        TrustLevel::Owner => &release.manifest().client_builds,
        TrustLevel::Delegated { .. } => &state.last_client_builds,
    };
    builds.get(target).cloned()
}

/// Where a build comes from.
pub trait Source {
    /// Writes the build for `target` into `out`, failing past `limit` bytes.
    ///
    /// # Errors
    /// Why it couldn't be had, in words.
    fn download(&self, target: &str, out: &mut dyn Write, limit: u64) -> Result<(), String>;
}

/// The paired hub's `/install/mxtp-<target>`.
#[derive(Debug)]
pub struct FromHub<'a> {
    pub hub: &'a str,
}

impl Source for FromHub<'_> {
    fn download(&self, target: &str, out: &mut dyn Write, limit: u64) -> Result<(), String> {
        crate::http::client_build(self.hub, target, out, limit)
    }
}

/// What [`consider`] or [`update`] came to.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Outcome {
    /// Nothing to do, and nothing was written.
    Idle,
    /// The signed build was swapped in and has run this pass itself: the caller stops.
    Updated,
    /// A fault for this pass to report: a failed or refused swap (with anything live put
    /// back), or one recorded earlier that still stands.
    Problem(ReportedProblem),
}

impl Outcome {
    /// A fault with no kind of its own.
    fn fault(text: String) -> Self {
        Self::Problem(ReportedProblem {
            kind: ProblemKind::Other,
            text,
        })
    }
}

/// What one swap needs.
#[derive(Debug)]
pub struct Request<'a> {
    pub layout: &'a Layout,
    pub target: &'a str,
    pub expected: &'a ClientBuild,
    /// What the new build runs for this pass, such as `run --after-self-update`.
    pub child_args: &'a [String],
    pub now: u64,
}

/// Checks `signed` against `state` as a pass would and, when it is the owner's (or carries
/// the owner's builds forward), brings this machine's mxtp to the build it names
/// ([`update`]). A release that doesn't check out is left to the pass to refuse.
#[must_use]
pub fn consider(
    layout: &Layout,
    hub: &str,
    state: &State,
    signed: &SignedRelease,
    (child_args, now): (&[String], u64),
    source: &dyn Source,
) -> Outcome {
    let Some(target) = this_target() else {
        return Outcome::Idle;
    };
    let Ok(checked) = crate::release::check_at(signed, state, hub, now) else {
        return Outcome::Idle;
    };
    let Some(expected) = wanted(&checked.release, state, target) else {
        return Outcome::Idle;
    };
    update(
        &Request {
            layout,
            target,
            expected: &expected,
            child_args,
            now,
        },
        source,
    )
}

/// Brings the installed mxtp to `req.expected`, as the module explains.
#[must_use]
pub fn update(req: &Request, source: &dyn Source) -> Outcome {
    update_with_post_swap(req, source, &|| restart_services_if_live_home(req.layout))
}

/// Like [`update`], running `on_settled` once a swap is verified and settled (or when a
/// previously interrupted `Pending` swap settles on the next pass).
#[must_use]
pub fn update_with_post_swap(req: &Request, source: &dyn Source, on_settled: &dyn Fn()) -> Outcome {
    let layout = req.layout;
    let Some(running) = installed(layout) else {
        return Outcome::Idle;
    };
    let Ok(running_sha) = running_sha256(&running) else {
        return Outcome::Idle;
    };
    let expected = req.expected.sha256.as_str();
    let recorded = UpdateState::load(&layout.state).filter(|r| r.target_sha256 == expected);
    if running_sha == expected {
        // A swap whose first run was cut short (the machine stopped while it ran): the
        // build runs fine now, so it's settled. Written once.
        if let Some(r) = recorded.filter(|r| r.status == Status::Pending) {
            let _ = settle(layout, r, on_settled);
        }
        return Outcome::Idle;
    }
    if let Some(r) = &recorded {
        let wait = match r.status {
            Status::RolledBack => true,
            Status::Refused => {
                r.at.is_some_and(|at| req.now < at.saturating_add(RETRY_REFUSED_SECS))
            }
            Status::Pending | Status::Ok => false,
        };
        if wait && let Some(said) = r.problem() {
            return Outcome::Problem(said);
        }
    }
    let _lock = match lock(layout) {
        Ok(Some(lock)) => lock,
        // Another mxtp is swapping builds right now.
        Ok(None) => return Outcome::Idle,
        Err(e) => return Outcome::fault(e),
    };
    swap(req, source, &running, &running_sha, on_settled)
}

fn swap(
    req: &Request,
    source: &dyn Source,
    running: &Path,
    running_sha: &str,
    on_settled: &dyn Fn(),
) -> Outcome {
    let layout = req.layout;
    let expected = req.expected.sha256.as_str();
    let record = |status: Status, detail: Option<String>, at: Option<u64>| UpdateState {
        from_sha256: running_sha.to_owned(),
        target_sha256: expected.to_owned(),
        status,
        detail,
        at,
    };
    let new_bin = match install(layout, source, req.target, expected) {
        Ok(bin) => bin,
        Err(Install::Failed(e)) => {
            return Outcome::fault(format!(
                "couldn't get the mxtp build {} your passkey signed: {e}; this machine stays at build {}",
                short(expected),
                short(running_sha)
            ));
        }
        Err(Install::Mismatch(got)) => {
            let r = record(
                Status::Refused,
                Some(format!(
                    "it has SHA-256 {}…, not {}…",
                    short(&got),
                    short(expected)
                )),
                Some(req.now),
            );
            return problem(layout, &r);
        }
    };
    if let Err(e) = probe(&new_bin) {
        let _ = fs::remove_dir_all(layout.versions().join(prefix(expected)));
        return problem(
            layout,
            &record(
                Status::RolledBack,
                Some(format!("it didn't start: {e}")),
                None,
            ),
        );
    }
    let old_bin = match keep_running(layout, running, running_sha) {
        Ok(bin) => bin,
        Err(e) => {
            return Outcome::fault(format!(
                "couldn't keep the installed mxtp build {} before replacing it: {e}; nothing was changed",
                short(running_sha)
            ));
        }
    };
    if let Err(e) = point(layout, prefix(running_sha), prefix(expected)) {
        let _ = point_current(layout, prefix(running_sha));
        return Outcome::fault(format!(
            "couldn't swap in the mxtp build {}: {e}; this machine stays at build {}",
            short(expected),
            short(running_sha)
        ));
    }
    if let Err(e) = record(Status::Pending, None, None).save(&layout.state) {
        let _ = point_current(layout, prefix(running_sha));
        return Outcome::fault(e);
    }
    let ran = Command::new(&new_bin)
        .args(req.child_args)
        .stdin(Stdio::null())
        .status();
    match ran {
        Ok(status) if status.success() => {
            let _ = settle(layout, record(Status::Pending, None, None), on_settled);
            Outcome::Updated
        }
        failed => {
            let detail = match failed {
                Ok(status) => format!("its first run ended with {status}"),
                Err(e) => format!("its first run couldn't start: {e}"),
            };
            if let Err(e) = point_current(layout, prefix(running_sha)) {
                return Outcome::fault(format!(
                    "the mxtp build {} failed its first run here ({detail}) and putting back build {} failed too ({e}); run {} by hand to fix it",
                    short(expected),
                    short(running_sha),
                    old_bin.display()
                ));
            }
            let _ = fs::remove_dir_all(layout.versions().join(prefix(expected)));
            problem(layout, &record(Status::RolledBack, Some(detail), None))
        }
    }
}

/// Records `r` and says it.
fn problem(layout: &Layout, r: &UpdateState) -> Outcome {
    let Some(mut said) = r.problem() else {
        return Outcome::fault(String::new());
    };
    if let Err(e) = r.save(&layout.state) {
        said.text = format!("{} ({e})", said.text);
    }
    Outcome::Problem(said)
}

/// The swap held: recorded, builds other than `current` and `previous` go, and any
/// long-lived helper services (`mxtp-t3-overlay`) reload into the newly installed build.
fn settle(layout: &Layout, mut r: UpdateState, on_settled: &dyn Fn()) -> Result<(), String> {
    r.status = Status::Ok;
    r.detail = None;
    let saved = r.save(&layout.state);
    if saved.is_ok() {
        prune(layout);
    }
    on_settled();
    saved
}

/// Best-effort restart of active long-lived user services (`mxtp-t3-overlay`) after a swap
/// in the process's real `$HOME`. Isolated test layouts (tempdir homes) and callers setting
/// `MIXTAPE_SKIP_SERVICE_RESTART` skip touching the host's service manager.
fn restart_services_if_live_home(layout: &Layout) {
    if std::env::var_os("MIXTAPE_SKIP_SERVICE_RESTART").is_some() {
        return;
    }
    let Some(home) = std::env::var_os("HOME").map(PathBuf::from) else {
        return;
    };
    if Layout::new(&home).lib != layout.lib {
        return;
    }
    let _ = crate::t3_overlay::onboarding::restart_overlay_service_if_active(&home);
}

/// The installed `mxtp`, resolved, when this layout put it there: the plain
/// `~/.local/bin/mxtp` the install script writes, or a build under `versions/` that it
/// leads to. The service runs it, so it is the running build on any machine set up by the
/// install script.
fn installed(layout: &Layout) -> Option<PathBuf> {
    let meta = fs::symlink_metadata(&layout.bin_link).ok()?;
    if meta.is_file() {
        return fs::canonicalize(&layout.bin_link).ok();
    }
    let target = fs::canonicalize(&layout.bin_link).ok()?;
    let versions = fs::canonicalize(layout.versions()).ok()?;
    (meta.is_symlink() && target.starts_with(versions) && target.is_file()).then_some(target)
}

/// The running build's SHA-256, remembered in memory for as long as its file keeps the
/// same stat ([`StatKey`]): an idle pass of `mxtp daemon` reads the build once, not every
/// minute (on a Raspberry Pi that is most of an idle pass). A file changed in the last
/// two seconds is read again every time. Nothing is written anywhere.
///
/// # Errors
/// The file can't be read.
pub fn running_sha256(path: &Path) -> io::Result<String> {
    static SEEN: std::sync::Mutex<Option<(PathBuf, StatKey, String)>> = std::sync::Mutex::new(None);
    // Links followed: the running build is reached through `current`.
    let stamp_of = |p: &Path| fs::metadata(p).map(|m| StatKey::of(&m));
    let seen_ns = ReadCache::now();
    let stamp = stamp_of(path)?;
    let mut seen = SEEN
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    if let Some((p, s, sha)) = seen.as_ref()
        && p == path
        && *s == stamp
    {
        return Ok(sha.clone());
    }
    let sha = sha256_file(path)?;
    // Kept only when the file is the same after reading it, and had settled before.
    *seen = (stamp_of(path).ok() == Some(stamp) && stamp.settled_at(seen_ns))
        .then(|| (path.to_path_buf(), stamp, sha.clone()));
    Ok(sha)
}

/// SHA-256 of a file, lowercase hex.
///
/// # Errors
/// The file can't be read.
pub fn sha256_file(path: &Path) -> io::Result<String> {
    let mut file = fs::File::open(path)?;
    let mut hasher = Sha256::new();
    let mut buf = vec![0; 64 * 1024];
    loop {
        let n = file.read(&mut buf)?;
        if n == 0 {
            break;
        }
        hasher.update(&buf[..n]);
    }
    Ok(hex(&hasher.finalize()))
}

fn hex(bytes: &[u8]) -> String {
    use std::fmt::Write as _;
    bytes.iter().fold(String::with_capacity(64), |mut s, b| {
        let _ = write!(s, "{b:02x}");
        s
    })
}

/// One swap at a time.
fn lock(layout: &Layout) -> Result<Option<fs::File>, String> {
    let fail = |e: io::Error| format!("couldn't take {}: {e}", layout.lib.display());
    fs::create_dir_all(layout.versions()).map_err(fail)?;
    let file = fs::OpenOptions::new()
        .create(true)
        .truncate(false)
        .write(true)
        .mode(0o600)
        .open(layout.lib.join(".lock"))
        .map_err(fail)?;
    match file.try_lock() {
        Ok(()) => Ok(Some(file)),
        Err(fs::TryLockError::WouldBlock) => Ok(None),
        Err(fs::TryLockError::Error(e)) => Err(fail(e)),
    }
}

enum Install {
    Failed(String),
    /// The SHA-256 of what arrived.
    Mismatch(String),
}

/// A folder holding a build whose binary is in place and checked.
fn complete(layout: &Layout, sha: &str) -> bool {
    let dir = layout.versions().join(prefix(sha));
    dir.join(COMPLETE).is_file() && sha256_file(&dir.join("mxtp")).is_ok_and(|got| got == sha)
}

/// Writes through to the file while hashing what passes.
struct Hashing<'a> {
    file: &'a mut fs::File,
    hasher: Sha256,
}

impl Write for Hashing<'_> {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        let n = self.file.write(buf)?;
        self.hasher.update(&buf[..n]);
        Ok(n)
    }

    fn flush(&mut self) -> io::Result<()> {
        self.file.flush()
    }
}

/// The signed build in its folder, downloaded and checked unless a checked copy is there
/// already. Nothing can run it before its digest matched: it is written 0600 and made
/// runnable only then.
fn install(
    layout: &Layout,
    source: &dyn Source,
    target: &str,
    sha: &str,
) -> Result<PathBuf, Install> {
    let bin = layout.binary(prefix(sha));
    if complete(layout, sha) {
        return Ok(bin);
    }
    let dir = layout.versions().join(prefix(sha));
    let tmp = layout
        .versions()
        .join(format!("{}.tmp.{}", prefix(sha), std::process::id()));
    let failed = |e: io::Error| Install::Failed(e.to_string());
    let got = (|| {
        let _ = fs::remove_file(&tmp);
        let mut file = fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&tmp)
            .map_err(failed)?;
        let mut out = Hashing {
            file: &mut file,
            hasher: Sha256::new(),
        };
        source
            .download(target, &mut out, MAX_BUILD_BYTES)
            .map_err(Install::Failed)?;
        let got = hex(&out.hasher.finalize());
        file.sync_all().map_err(failed)?;
        Ok(got)
    })();
    let got = match got {
        Ok(got) if got == sha => got,
        Ok(got) => {
            let _ = fs::remove_file(&tmp);
            return Err(Install::Mismatch(got));
        }
        Err(e) => {
            let _ = fs::remove_file(&tmp);
            return Err(e);
        }
    };
    place(layout, &tmp, &dir, &got).map_err(|e| {
        let _ = fs::remove_file(&tmp);
        failed(e)
    })?;
    Ok(bin)
}

/// Moves a checked binary at `tmp` into `dir` as `mxtp` (0755), then writes the marker.
fn place(layout: &Layout, tmp: &Path, dir: &Path, sha: &str) -> io::Result<()> {
    fs::set_permissions(tmp, fs::Permissions::from_mode(0o755))?;
    if fs::symlink_metadata(dir).is_ok() {
        fs::remove_dir_all(dir)?;
    }
    fs::create_dir_all(layout.versions())?;
    fs::create_dir(dir)?;
    fs::rename(tmp, dir.join("mxtp"))?;
    fsx::write_atomic(
        &dir.join(COMPLETE),
        format!("{sha}\n").as_bytes(),
        Some(0o644),
    )
}

/// The new build answers `mxtp --version` within a few seconds.
fn probe(bin: &Path) -> Result<(), String> {
    let mut child = Command::new(bin)
        .arg("--version")
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .map_err(|e| e.to_string())?;
    let until = Instant::now() + PROBE_TIMEOUT;
    let status = loop {
        match child.try_wait().map_err(|e| e.to_string())? {
            Some(status) => break status,
            None if Instant::now() < until => std::thread::sleep(Duration::from_millis(20)),
            None => {
                let _ = child.kill();
                let _ = child.wait();
                return Err("`mxtp --version` didn't answer within 5 seconds".to_owned());
            }
        }
    };
    let mut out = String::new();
    if let Some(mut stdout) = child.stdout.take() {
        let _ = stdout.read_to_string(&mut out);
    }
    if !status.success() {
        return Err(format!("`mxtp --version` ended with {status}"));
    }
    if !out.starts_with("mxtp ") {
        return Err("`mxtp --version` didn't say it is mxtp".to_owned());
    }
    Ok(())
}

/// The installed build in its own folder, so `previous` always leads to a binary that
/// works: copied there (and checked) when it is the plain `~/.local/bin/mxtp`.
fn keep_running(layout: &Layout, running: &Path, sha: &str) -> io::Result<PathBuf> {
    let bin = layout.binary(prefix(sha));
    if complete(layout, sha) {
        return Ok(bin);
    }
    let dir = layout.versions().join(prefix(sha));
    let tmp = layout
        .versions()
        .join(format!("{}.tmp.{}", prefix(sha), std::process::id()));
    let _ = fs::remove_file(&tmp);
    fs::copy(running, &tmp)?;
    if sha256_file(&tmp)? != sha {
        let _ = fs::remove_file(&tmp);
        return Err(io::Error::other(
            "the copy doesn't match the installed binary",
        ));
    }
    place(layout, &tmp, &dir, sha).inspect_err(|_| {
        let _ = fs::remove_file(&tmp);
    })?;
    Ok(bin)
}

/// `previous` to the old build, `current` to the new one, and `~/.local/bin/mxtp` to
/// `current`, each link replaced in one step.
fn point(layout: &Layout, old: &str, new: &str) -> io::Result<()> {
    fsx::replace_link(&layout.previous(), &relative(old))?;
    point_current(layout, new)?;
    let current = layout.current();
    if fs::read_link(&layout.bin_link).ok().as_deref() != Some(current.as_path()) {
        if let Some(dir) = layout.bin_link.parent() {
            fs::create_dir_all(dir)?;
        }
        fsx::replace_link(&layout.bin_link, &current)?;
    }
    Ok(())
}

fn point_current(layout: &Layout, prefix: &str) -> io::Result<()> {
    fsx::replace_link(&layout.current(), &relative(prefix))
}

/// A build's binary as `current` and `previous` name it, inside the layout's folder.
fn relative(prefix: &str) -> PathBuf {
    Path::new("versions").join(prefix).join("mxtp")
}

/// The build folder a link in the layout leads to.
fn linked(link: &Path) -> Option<String> {
    let target = fs::read_link(link).ok()?;
    let mut parts = target.components().rev().skip(1);
    parts
        .next()
        .map(|c| c.as_os_str().to_string_lossy().into_owned())
}

/// Removes every build but the ones `current` and `previous` lead to, and anything a
/// stopped download left.
fn prune(layout: &Layout) {
    let keep: Vec<String> = [layout.current(), layout.previous()]
        .iter()
        .filter_map(|l| linked(l))
        .collect();
    if keep.is_empty() {
        return;
    }
    let Ok(entries) = fs::read_dir(layout.versions()) else {
        return;
    };
    for entry in entries.flatten() {
        let name = entry.file_name().to_string_lossy().into_owned();
        if keep.contains(&name) {
            continue;
        }
        let path = entry.path();
        if entry.file_type().is_ok_and(|t| t.is_dir()) {
            let _ = fs::remove_dir_all(path);
        } else {
            let _ = fs::remove_file(path);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn this_machine_has_a_target_builds_are_made_for() {
        if cfg!(any(target_os = "linux", target_os = "macos"))
            && cfg!(any(target_arch = "x86_64", target_arch = "aarch64"))
        {
            let t = this_target().unwrap();
            assert!(mixtape_core::release::CLIENT_TARGETS.contains(&t), "{t}");
        }
    }

    #[test]
    fn the_record_reads_back_and_says_the_same_each_time() {
        let r = UpdateState {
            from_sha256: "a".repeat(64),
            target_sha256: "b".repeat(64),
            status: Status::RolledBack,
            detail: Some("its first run ended with exit status: 3".into()),
            at: None,
        };
        let json = serde_json::to_string(&r).unwrap();
        assert!(json.contains(r#""status":"rolled_back""#), "{json}");
        assert!(!json.contains("\"at\""), "{json}");
        assert_eq!(serde_json::from_str::<UpdateState>(&json).unwrap(), r);
        let said = r.said().unwrap();
        assert!(said.contains("bbbbbbbb"), "{said}");
        assert!(said.contains("went back to build aaaaaaaa"), "{said}");
        assert_eq!(r.said(), Some(said));
        assert_eq!(
            UpdateState {
                status: Status::Ok,
                ..r
            }
            .said(),
            None
        );
    }

    #[test]
    fn the_running_builds_digest_follows_its_bytes_whatever_was_remembered() {
        let tmp = tempfile::tempdir().unwrap();
        let bin = tmp.path().join("mxtp");
        fs::write(&bin, b"one").unwrap();
        let one = running_sha256(&bin).unwrap();
        assert_eq!(one, sha256_file(&bin).unwrap());
        assert_eq!(running_sha256(&bin).unwrap(), one);
        // Rewritten in place, then swapped for another file: read afresh each time.
        fs::write(&bin, b"two").unwrap();
        let two = running_sha256(&bin).unwrap();
        assert_ne!(two, one);
        assert_eq!(two, sha256_file(&bin).unwrap());
        let other = tmp.path().join("other");
        fs::write(&other, b"three").unwrap();
        fs::rename(&other, &bin).unwrap();
        assert_eq!(running_sha256(&bin).unwrap(), sha256_file(&bin).unwrap());
        // An old build (this test's own binary) is remembered and still answers right.
        let exe = std::env::current_exe().unwrap();
        let exe_sha = sha256_file(&exe).unwrap();
        assert_eq!(running_sha256(&exe).unwrap(), exe_sha);
        assert_eq!(running_sha256(&exe).unwrap(), exe_sha);
    }

    #[test]
    fn a_file_changed_in_the_last_two_seconds_is_never_trusted_by_its_stamp() {
        let second = 1_000_000_000;
        let stamp = StatKey {
            dev: 1,
            ino: 2,
            size: 3,
            mode: 0o100_755,
            mtime_ns: 100 * second,
            ctime_ns: 100 * second + 5,
        };
        assert!(!stamp.settled_at(101 * second));
        assert!(!stamp.settled_at(102 * second));
        assert!(stamp.settled_at(102 * second + 5));
    }
}
