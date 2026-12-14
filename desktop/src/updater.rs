//! Zero-terminal, fail-closed in-app self-updater for Mixtape Desktop.
//!
//! Security boundary (`#![forbid(unsafe_code)]`, zero shell piping, zero telemetry):
//! - Checks only the public GitHub release redirect (`releases/latest`) or an HTTPS-only
//!   `MIXTAPE_RELEASE_URL` test/mirror override via `install.rs`'s HTTPS-only `curl`.
//! - Downloads `SHA256SUMS` and the platform archive into a private `0700` staging folder
//!   inside the install target's parent directory (same filesystem for atomic `rename`),
//!   enforcing hard byte and timeout caps.
//! - Verifies exact SHA-256 against `SHA256SUMS` BEFORE inspecting or extracting a single
//!   archive byte, failing closed on missing entries, mismatched digests, or oversized
//!   payloads.
//! - Validates EVERY tar entry in pure Rust (`flate2` + strict POSIX/PAX reader) BEFORE
//!   extracting anything: rejects leading `/`, `..`, symlinks, hardlinks, devices, FIFOs,
//!   PAX `linkpath`, `AppleDouble` `._*`, duplicate entries, and paths outside the platform
//!   allowlist, then audits the extracted tree with `symlink_metadata`.
//! - Checks target directory writability BEFORE downloading, swaps binaries/bundles
//!   atomically with rollback on error, and cleans up all temp dirs via RAII.

use std::cmp::Ordering;
use std::collections::HashSet;
use std::fs::{self, File, OpenOptions};
use std::io::{self, Read as _};
#[cfg(unix)]
use std::os::unix::fs::{DirBuilderExt as _, OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Component, Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::Mutex;
use std::sync::atomic::{AtomicBool, Ordering as AtomicOrdering};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use flate2::read::GzDecoder;
use serde::{Deserialize, Serialize};

use crate::fs_util;
use crate::install::{self, ResolvedRelease};

/// Hard cap on downloaded Desktop archive size (150 MiB).
pub const MAX_ARCHIVE_BYTES: u64 = 150 * 1024 * 1024;
/// Hard cap on total uncompressed tar payload size (256 MiB, guards against gzip bombs).
pub const MAX_EXTRACTED_BYTES: u64 = 256 * 1024 * 1024;
/// Maximum number of tar entries allowed in a Desktop release archive.
pub const MAX_ARCHIVE_ENTRIES: usize = 512;
/// Maximum PAX extended header bytes accepted per entry.
const MAX_PAX_HEADER_BYTES: usize = 64 * 1024;
/// Maximum GNU long-name path length accepted.
const MAX_LONG_NAME_BYTES: usize = 4096;
/// Timeout for downloading `SHA256SUMS`.
const META_TIMEOUT: Duration = Duration::from_secs(20);
/// Timeout for downloading a Desktop release archive.
const ARCHIVE_TIMEOUT: Duration = Duration::from_secs(180);

/// Fallback release page URL shown when an update cannot be resolved or on unsupported OSes.
pub const RELEASES_PAGE_URL: &str = install::GITHUB_RELEASES_LATEST;

/// Compile-time version of this Mixtape Desktop build, preferring `MIXTAPE_DESKTOP_VERSION`
/// (stamped by release builds from the `v*` git tag) and falling back to `CARGO_PKG_VERSION`.
#[must_use]
pub fn current_version() -> &'static str {
    option_env!("MIXTAPE_DESKTOP_VERSION")
        .map(str::trim)
        .map(|v| {
            v.strip_prefix('v')
                .or_else(|| v.strip_prefix('V'))
                .unwrap_or(v)
        })
        .filter(|v| !v.is_empty())
        .unwrap_or(env!("CARGO_PKG_VERSION"))
}

/// Whether background startup / periodic update checks are disabled via environment variable.
#[must_use]
pub fn is_background_check_disabled() -> bool {
    std::env::var("MIXTAPE_DISABLE_UPDATE_CHECK").is_ok_and(|raw| {
        let v = raw.trim();
        v == "1" || v.eq_ignore_ascii_case("true") || v.eq_ignore_ascii_case("yes")
    })
}

/// Strict numeric `MAJOR.MINOR.PATCH` semantic version with optional pre-release identifier.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SemVer {
    pub major: u64,
    pub minor: u64,
    pub patch: u64,
    pub pre: Option<String>,
}

/// Parses a strict `MAJOR.MINOR.PATCH[-prerelease][+build]` version string (stripping an
/// optional single leading `v` or `V`).
#[must_use]
pub fn parse_semver(raw: &str) -> Option<SemVer> {
    if raw.is_empty() || raw.chars().any(|c| c.is_control() || c.is_whitespace()) {
        return None;
    }
    let without_v = raw
        .strip_prefix('v')
        .or_else(|| raw.strip_prefix('V'))
        .unwrap_or(raw);
    let (without_build, build) = match without_v.split_once('+') {
        Some((head, b)) => (head, Some(b)),
        None => (without_v, None),
    };
    if let Some(b) = build
        && (b.is_empty()
            || !b.split('.').all(|id| {
                !id.is_empty() && id.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'-')
            }))
    {
        return None;
    }
    let (core, pre) = match without_build.split_once('-') {
        Some((c, p)) => (c, Some(p)),
        None => (without_build, None),
    };
    if let Some(p) = pre
        && (p.is_empty()
            || !p.split('.').all(|id| {
                !id.is_empty() && id.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'-')
            }))
    {
        return None;
    }
    let mut parts = core.split('.');
    let major = parse_numeric_part(parts.next()?)?;
    let minor = parse_numeric_part(parts.next()?)?;
    let patch = parse_numeric_part(parts.next()?)?;
    if parts.next().is_some() {
        return None;
    }
    Some(SemVer {
        major,
        minor,
        patch,
        pre: pre.map(str::to_owned),
    })
}

fn parse_numeric_part(part: &str) -> Option<u64> {
    if part.is_empty() || !part.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    part.parse::<u64>().ok()
}

fn cmp_prerelease(a: &str, b: &str) -> Ordering {
    let mut a_ids = a.split('.');
    let mut b_ids = b.split('.');
    loop {
        match (a_ids.next(), b_ids.next()) {
            (None, None) => return Ordering::Equal,
            (None, Some(_)) => return Ordering::Less,
            (Some(_), None) => return Ordering::Greater,
            (Some(ai), Some(bi)) => {
                let ord = match (parse_numeric_part(ai), parse_numeric_part(bi)) {
                    (Some(an), Some(bn)) => an.cmp(&bn),
                    (Some(_), None) => Ordering::Less,
                    (None, Some(_)) => Ordering::Greater,
                    (None, None) => ai.cmp(bi),
                };
                if ord != Ordering::Equal {
                    return ord;
                }
            }
        }
    }
}

impl Ord for SemVer {
    fn cmp(&self, other: &Self) -> Ordering {
        (self.major, self.minor, self.patch)
            .cmp(&(other.major, other.minor, other.patch))
            .then_with(|| match (&self.pre, &other.pre) {
                (None, None) => Ordering::Equal,
                (None, Some(_)) => Ordering::Greater,
                (Some(_), None) => Ordering::Less,
                (Some(a), Some(b)) => cmp_prerelease(a, b),
            })
    }
}

impl PartialOrd for SemVer {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

/// Returns `true` iff both `current` and `candidate` parse as valid semver strings and
/// `candidate` is strictly newer than `current` (equal or older tags never offer a downgrade).
#[must_use]
pub fn is_newer(current: &str, candidate: &str) -> bool {
    match (parse_semver(current), parse_semver(candidate)) {
        (Some(cur), Some(cand)) => cand > cur,
        _ => false,
    }
}

/// Strips an optional leading `v`/`V` for consistent display version strings (`"0.1.5"`).
#[must_use]
pub fn normalize_version_display(raw: &str) -> String {
    let trimmed = raw.trim();
    trimmed
        .strip_prefix('v')
        .or_else(|| trimmed.strip_prefix('V'))
        .unwrap_or(trimmed)
        .to_owned()
}

/// Lifecycle state of the Mixtape Desktop self-updater.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum UpdateState {
    Idle,
    Checking,
    UpToDate,
    Available,
    Downloading,
    Installing,
    ReadyToRestart,
    Unsupported,
    Error,
}

/// Read-only snapshot returned by `get_update_status`, `check_for_updates`, and
/// `install_app_update` IPC commands.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct UpdateStatus {
    pub state: UpdateState,
    pub current_version: String,
    pub latest_version: Option<String>,
    pub release_url: Option<String>,
    pub asset_name: Option<String>,
    pub checked_at_unix: Option<u64>,
    pub message: Option<String>,
    pub error: Option<String>,
    pub can_self_update: bool,
    pub can_restart: bool,
    pub unsupported_reason: Option<String>,
}

/// Supported self-update desktop release platforms.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum DesktopPlatform {
    LinuxX86_64,
    LinuxAarch64,
    MacosX86_64,
    MacosAarch64,
}

impl DesktopPlatform {
    /// Detects the current host OS and CPU architecture for Desktop self-updates.
    ///
    /// # Errors
    /// Returns a plain-English reason on unsupported operating systems (such as Windows) or
    /// unsupported CPU architectures.
    pub fn current() -> Result<Self, String> {
        match (std::env::consts::OS, std::env::consts::ARCH) {
            ("linux", "x86_64") => Ok(Self::LinuxX86_64),
            ("linux", "aarch64") => Ok(Self::LinuxAarch64),
            ("macos", "x86_64") => Ok(Self::MacosX86_64),
            ("macos", "aarch64") => Ok(Self::MacosAarch64),
            ("windows", _) => Err(
                "In-app updates aren't available on Windows yet. Download the latest release from GitHub."
                    .to_owned(),
            ),
            (os, arch) => Err(format!(
                "In-app updates aren't available for {os} ({arch}). Download the latest release from GitHub."
            )),
        }
    }

    /// Exact GitHub release archive filename matching `.github/workflows/release.yml`.
    #[must_use]
    pub const fn asset_name(self) -> &'static str {
        match self {
            Self::LinuxX86_64 => "mixtape-desktop-linux-x86_64.tar.gz",
            Self::LinuxAarch64 => "mixtape-desktop-linux-aarch64.tar.gz",
            Self::MacosX86_64 => "Mixtape-macos-x86_64.app.tar.gz",
            Self::MacosAarch64 => "Mixtape-macos-aarch64.app.tar.gz",
        }
    }

    /// Whether this platform packages a macOS `.app` bundle.
    #[must_use]
    pub const fn is_macos(self) -> bool {
        matches!(self, Self::MacosX86_64 | Self::MacosAarch64)
    }

    /// Whether this platform packages a Linux desktop tarball.
    #[must_use]
    pub const fn is_linux(self) -> bool {
        matches!(self, Self::LinuxX86_64 | Self::LinuxAarch64)
    }
}

/// Resolved on-disk installation target for atomic self-replacement.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum InstallTarget {
    /// Linux standalone executable (`.../mixtape-desktop`) and its parent directory.
    LinuxBinary {
        exe_path: PathBuf,
        install_dir: PathBuf,
        home: Option<PathBuf>,
    },
    /// macOS `.app` bundle (`.../Mixtape.app`) and its parent directory.
    MacosAppBundle {
        bundle_path: PathBuf,
        parent_dir: PathBuf,
        exe_path: PathBuf,
    },
}

impl InstallTarget {
    /// Parent directory that must be writable and will host private `0700` staging files on
    /// the same filesystem for atomic `rename`.
    #[must_use]
    pub fn staging_parent(&self) -> &Path {
        match self {
            Self::LinuxBinary { install_dir, .. } => install_dir,
            Self::MacosAppBundle { parent_dir, .. } => parent_dir,
        }
    }

    /// Converts this install target into the platform-specific relaunch target.
    #[must_use]
    pub fn relaunch_target(&self) -> RelaunchTarget {
        match self {
            Self::LinuxBinary { exe_path, .. } => RelaunchTarget::LinuxExecutable(exe_path.clone()),
            Self::MacosAppBundle { bundle_path, .. } => {
                RelaunchTarget::MacosAppBundle(bundle_path.clone())
            }
        }
    }
}

/// What `restart_to_update` spawns after releasing the Unix control socket.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum RelaunchTarget {
    LinuxExecutable(PathBuf),
    MacosAppBundle(PathBuf),
}

/// Launches a macOS `.app` bundle via `/usr/bin/open -n` synchronously and verifies exit
/// status `0` before the caller exits the running process. `open -n` returns immediately
/// once `LaunchServices` accepts or rejects the launch.
fn run_macos_open(open_bin: &Path, bundle: &Path) -> Result<(), String> {
    let out = Command::new(open_bin)
        .arg("-n")
        .arg(bundle)
        .stdin(Stdio::null())
        .output()
        .map_err(|e| format!("Couldn't relaunch {}: {e}", bundle.display()))?;
    if !out.status.success() {
        let stderr = String::from_utf8_lossy(&out.stderr);
        let detail = stderr.trim();
        return Err(if detail.is_empty() {
            format!(
                "Couldn't relaunch {} (open exited with {}).",
                bundle.display(),
                out.status
            )
        } else {
            format!("Couldn't relaunch {}: {detail}", bundle.display())
        });
    }
    Ok(())
}

/// Spawns the newly installed Mixtape Desktop detached with clean stdio and no arguments.
///
/// Callers MUST call `control_socket::ControlSocketGuard::release()` BEFORE invoking this
/// so the new process binds the control socket instead of activating the exiting instance.
///
/// # Errors
/// Returns a plain-English error if the updated binary or bundle cannot be launched.
pub fn spawn_relaunch(target: &RelaunchTarget) -> Result<(), String> {
    match target {
        RelaunchTarget::LinuxExecutable(exe) => Command::new(exe)
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .map(|_| ())
            .map_err(|e| format!("Couldn't relaunch {}: {e}", exe.display())),
        RelaunchTarget::MacosAppBundle(bundle) => {
            run_macos_open(Path::new("/usr/bin/open"), bundle)
        }
    }
}

/// Probes whether `dir` is a real directory that the current user can create/rename files in,
/// without guessing permissions from mode bits or using `unsafe` FFI.
pub(crate) fn probe_dir_writable(dir: &Path) -> Result<(), String> {
    let meta = fs::symlink_metadata(dir)
        .map_err(|e| format!("Couldn't inspect {}: {e}", dir.display()))?;
    if meta.file_type().is_symlink() || !meta.is_dir() {
        return Err(format!(
            "Install folder {} isn't a regular directory.",
            dir.display()
        ));
    }
    let probe = fs_util::random_tmp_path(dir, "mixtape-update-probe");
    match fs_util::open_new_temp(&probe, 0o600) {
        Ok(file) => {
            drop(file);
            let _ = fs::remove_file(&probe);
            Ok(())
        }
        Err(_) => Err(format!(
            "Mixtape Desktop is installed in {}, which isn't writable by your account. Update it through your package manager or download the latest release manually.",
            dir.display()
        )),
    }
}

/// Resolves and validates the on-disk [`InstallTarget`] for `current_exe` on `platform`,
/// checking bundle layout (macOS) and directory writability BEFORE any download starts.
///
/// # Errors
/// Returns a plain-English remediation message if the installation cannot be self-updated
/// safely (for example, a root-owned `/usr/bin` or `/Applications`, or a raw macOS dev binary).
pub fn detect_install_target(
    current_exe: &Path,
    platform: DesktopPlatform,
    home: Option<PathBuf>,
) -> Result<InstallTarget, String> {
    let real_exe = fs::canonicalize(current_exe).map_err(|e| {
        format!(
            "Couldn't resolve the running Mixtape Desktop binary {}: {e}",
            current_exe.display()
        )
    })?;
    let exe_meta = fs::symlink_metadata(&real_exe)
        .map_err(|e| format!("Couldn't inspect {}: {e}", real_exe.display()))?;
    if exe_meta.file_type().is_symlink() || !exe_meta.file_type().is_file() {
        return Err(format!(
            "Running executable {} isn't a regular file, so in-app updates are disabled.",
            real_exe.display()
        ));
    }

    if platform.is_macos() {
        let Some(macos_dir) = real_exe.parent() else {
            return Err(
                "In-app updates require running Mixtape from a Mixtape.app bundle.".to_owned(),
            );
        };
        let Some(contents_dir) = macos_dir.parent() else {
            return Err(
                "In-app updates require running Mixtape from a Mixtape.app bundle.".to_owned(),
            );
        };
        let Some(bundle_path) = contents_dir.parent() else {
            return Err(
                "In-app updates require running Mixtape from a Mixtape.app bundle.".to_owned(),
            );
        };
        let is_bundle = macos_dir.file_name().is_some_and(|n| n == "MacOS")
            && contents_dir.file_name().is_some_and(|n| n == "Contents")
            && bundle_path
                .extension()
                .is_some_and(|ext| ext.eq_ignore_ascii_case("app"));
        if !is_bundle {
            return Err(
                "In-app updates require running Mixtape from a Mixtape.app bundle (not a standalone development binary)."
                    .to_owned(),
            );
        }
        if bundle_path.to_string_lossy().contains("/AppTranslocation/") {
            return Err(
                "Mixtape.app is running from a read-only macOS App Translocation folder. Move Mixtape.app to /Applications or ~/Applications to enable in-app updates."
                    .to_owned(),
            );
        }
        let bundle_meta = fs::symlink_metadata(bundle_path)
            .map_err(|e| format!("Couldn't inspect {}: {e}", bundle_path.display()))?;
        if bundle_meta.file_type().is_symlink() || !bundle_meta.is_dir() {
            return Err(format!(
                "Refusing to replace symlink or non-directory at {}.",
                bundle_path.display()
            ));
        }
        let Some(parent_dir) = bundle_path.parent() else {
            return Err("Couldn't determine parent directory of Mixtape.app.".to_owned());
        };
        if probe_dir_writable(parent_dir).is_err() {
            return Err(format!(
                "Mixtape.app is installed in {}, which isn't writable by your account. Move Mixtape.app to ~/Applications or download the latest release manually.",
                parent_dir.display()
            ));
        }
        let bundle_path = bundle_path.to_path_buf();
        let parent_dir = parent_dir.to_path_buf();
        return Ok(InstallTarget::MacosAppBundle {
            bundle_path,
            parent_dir,
            exe_path: real_exe,
        });
    }

    let Some(install_dir) = real_exe.parent().map(Path::to_path_buf) else {
        return Err("Couldn't determine Mixtape Desktop's install directory.".to_owned());
    };
    probe_dir_writable(&install_dir)?;
    Ok(InstallTarget::LinuxBinary {
        exe_path: real_exe,
        install_dir,
        home,
    })
}

/// Detects the current process's platform and install target capability.
#[derive(Clone, Debug)]
struct LocalCapability {
    platform: Option<DesktopPlatform>,
    target: Option<InstallTarget>,
    unsupported_reason: Option<String>,
}

impl LocalCapability {
    fn detect(home: Option<PathBuf>) -> Self {
        let platform = match DesktopPlatform::current() {
            Ok(p) => p,
            Err(reason) => {
                return Self {
                    platform: None,
                    target: None,
                    unsupported_reason: Some(reason),
                };
            }
        };
        let exe = match std::env::current_exe() {
            Ok(p) => p,
            Err(e) => {
                return Self {
                    platform: Some(platform),
                    target: None,
                    unsupported_reason: Some(format!(
                        "Couldn't locate the running Mixtape Desktop binary: {e}"
                    )),
                };
            }
        };
        match detect_install_target(&exe, platform, home) {
            Ok(target) => Self {
                platform: Some(platform),
                target: Some(target),
                unsupported_reason: None,
            },
            Err(reason) => Self {
                platform: Some(platform),
                target: None,
                unsupported_reason: Some(reason),
            },
        }
    }

    fn asset_name(&self) -> Option<String> {
        self.platform.map(|p| p.asset_name().to_owned())
    }

    fn can_self_update(&self) -> bool {
        self.platform.is_some() && self.target.is_some()
    }
}

/// Parses a `SHA256SUMS` manifest and requires an explicit `<64-hex>  <asset_name>` or
/// `<64-hex> *<asset_name>` entry matching `asset_name` exactly (never accepting a bare
/// hash with no filename).
#[must_use]
pub fn parse_sha256sums_entry(text: &str, asset_name: &str) -> Option<String> {
    if asset_name.is_empty() {
        return None;
    }
    for raw in text.lines() {
        let line = raw.trim();
        if line.is_empty() || line.starts_with('#') {
            continue;
        }
        let mut parts = line.split_whitespace();
        let Some(digest) = parts.next() else {
            continue;
        };
        if digest.len() != 64 || !digest.bytes().all(|b| b.is_ascii_hexdigit()) {
            continue;
        }
        let Some(name_token) = parts.next() else {
            continue;
        };
        if parts.next().is_some() {
            continue;
        }
        let normalized = name_token.trim_start_matches('*').trim_start_matches("./");
        if normalized == asset_name {
            return Some(digest.to_ascii_lowercase());
        }
    }
    None
}

/// RAII temporary directory guard that always deletes its folder on drop.
struct TempDirGuard {
    path: PathBuf,
}

impl TempDirGuard {
    fn create_private_in(parent: &Path, prefix: &str) -> Result<Self, String> {
        let path = fs_util::random_tmp_path(parent, prefix);
        let mut builder = fs::DirBuilder::new();
        #[cfg(unix)]
        builder.mode(0o700);
        builder
            .create(&path)
            .map_err(|e| format!("Couldn't create staging directory {}: {e}", path.display()))?;
        let meta = fs::symlink_metadata(&path)
            .map_err(|e| format!("Couldn't inspect staging directory {}: {e}", path.display()))?;
        if meta.file_type().is_symlink() || !meta.is_dir() {
            let _ = fs::remove_dir_all(&path);
            return Err(format!(
                "Refusing symlinked staging directory {}.",
                path.display()
            ));
        }
        #[cfg(unix)]
        if let Err(e) = fs::set_permissions(&path, fs::Permissions::from_mode(0o700)) {
            let _ = fs::remove_dir_all(&path);
            return Err(format!(
                "Couldn't secure staging directory {}: {e}",
                path.display()
            ));
        }
        Ok(Self { path })
    }

    fn path(&self) -> &Path {
        &self.path
    }
}

impl Drop for TempDirGuard {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.path);
    }
}

/// Pure-Rust POSIX ustar / PAX tar entry metadata.
#[derive(Clone, Debug, PartialEq, Eq)]
struct TarEntryMeta {
    path: String,
    is_dir: bool,
    size: u64,
    mode: u32,
}

fn read_exact_or_eof<R: io::Read>(reader: &mut R, buf: &mut [u8]) -> io::Result<bool> {
    let mut filled = 0;
    while filled < buf.len() {
        match reader.read(&mut buf[filled..]) {
            Ok(0) => {
                if filled == 0 {
                    return Ok(false);
                }
                return Err(io::Error::new(
                    io::ErrorKind::UnexpectedEof,
                    "truncated tar archive",
                ));
            }
            Ok(n) => filled += n,
            Err(e) if e.kind() == io::ErrorKind::Interrupted => {}
            Err(e) => return Err(e),
        }
    }
    Ok(true)
}

fn parse_octal_field(field: &[u8]) -> Result<u64, String> {
    if field.first().is_some_and(|&b| b & 0x80 != 0) {
        // GNU/POSIX base-256 unsigned integer encoding.
        if field[0] == 0xff {
            return Err("Negative tar numeric field is not allowed.".to_owned());
        }
        let mut val = u64::from(field[0] & 0x7f);
        for &b in &field[1..] {
            val = val
                .checked_shl(8)
                .and_then(|v| v.checked_add(u64::from(b)))
                .ok_or_else(|| "Tar numeric field overflow.".to_owned())?;
        }
        return Ok(val);
    }
    let end = field.iter().position(|&b| b == 0).unwrap_or(field.len());
    let s = std::str::from_utf8(&field[..end])
        .map_err(|_| "Tar header contains non-UTF-8 numeric field.".to_owned())?
        .trim();
    if s.is_empty() {
        return Ok(0);
    }
    u64::from_str_radix(s, 8).map_err(|_| format!("Invalid octal tar field {s:?}."))
}

fn verify_tar_checksum(block: &[u8; 512]) -> Result<(), String> {
    let stored = parse_octal_field(&block[148..156])?;
    let mut unsigned_sum: u64 = 0;
    let mut signed_sum: i64 = 0;
    for (idx, &b) in block.iter().enumerate() {
        let byte = if (148..156).contains(&idx) { b' ' } else { b };
        unsigned_sum += u64::from(byte);
        signed_sum += i64::from(i8::from_ne_bytes([byte]));
    }
    let signed_matches = u64::try_from(signed_sum).is_ok_and(|s| s == stored);
    if stored == unsigned_sum || signed_matches {
        Ok(())
    } else {
        Err("Invalid tar header checksum.".to_owned())
    }
}

fn parse_cstr_field(field: &[u8]) -> Result<&str, String> {
    let end = field.iter().position(|&b| b == 0).unwrap_or(field.len());
    std::str::from_utf8(&field[..end]).map_err(|_| "Tar header contains non-UTF-8 path.".to_owned())
}

fn parse_pax_records(
    data: &[u8],
    allow_path: bool,
) -> Result<(Option<String>, Option<u64>), String> {
    let mut path: Option<String> = None;
    let mut size: Option<u64> = None;
    let mut offset = 0;
    while offset < data.len() {
        let rest = &data[offset..];
        let Some(sp) = rest.iter().position(|&b| b == b' ') else {
            return Err("Malformed PAX extended header.".to_owned());
        };
        let len_str = std::str::from_utf8(&rest[..sp])
            .map_err(|_| "Malformed PAX header length.".to_owned())?;
        let rec_len: usize = len_str
            .parse()
            .map_err(|_| "Invalid PAX header record length.".to_owned())?;
        if rec_len <= sp + 2 || rec_len > rest.len() {
            return Err("Out-of-bounds PAX header record.".to_owned());
        }
        let record = &rest[sp + 1..rec_len];
        if !record.ends_with(b"\n") {
            return Err("PAX header record missing newline.".to_owned());
        }
        let body = &record[..record.len() - 1];
        let Some(eq) = body.iter().position(|&b| b == b'=') else {
            return Err("PAX header record missing '='.".to_owned());
        };
        let key =
            std::str::from_utf8(&body[..eq]).map_err(|_| "Non-UTF-8 PAX header key.".to_owned())?;
        let val_bytes = &body[eq + 1..];
        match key {
            "linkpath" => {
                return Err("Refusing archive containing PAX linkpath entry.".to_owned());
            }
            "path" => {
                if !allow_path {
                    return Err("Refusing archive with PAX global path override.".to_owned());
                }
                if val_bytes.len() > MAX_LONG_NAME_BYTES {
                    return Err("Archive path exceeds maximum length.".to_owned());
                }
                let val =
                    std::str::from_utf8(val_bytes).map_err(|_| "Non-UTF-8 PAX path.".to_owned())?;
                path = Some(val.to_owned());
            }
            "size" => {
                let val =
                    std::str::from_utf8(val_bytes).map_err(|_| "Non-UTF-8 PAX size.".to_owned())?;
                let parsed: u64 = val
                    .parse()
                    .map_err(|_| "Invalid PAX size value.".to_owned())?;
                size = Some(parsed);
            }
            _ => {}
        }
        offset += rec_len;
    }
    Ok((path, size))
}

fn skip_exact<R: io::Read>(reader: &mut R, mut remaining: u64) -> Result<(), String> {
    let mut scratch = [0_u8; 8192];
    while remaining > 0 {
        let want = usize::try_from(remaining.min(scratch.len() as u64)).unwrap_or(scratch.len());
        match reader.read(&mut scratch[..want]) {
            Ok(0) => return Err("Unexpected EOF while reading tar archive.".to_owned()),
            Ok(n) => remaining -= n as u64,
            Err(e) if e.kind() == io::ErrorKind::Interrupted => {}
            Err(e) => return Err(format!("Couldn't read tar archive: {e}")),
        }
    }
    Ok(())
}

/// Validates and normalizes a single tar entry path against traversal, special segments, and
/// the platform's strict release asset allowlist (mirroring `site/public/install.sh`).
pub(crate) fn validate_archive_entry_path(
    raw_path: &str,
    is_dir: bool,
    platform: DesktopPlatform,
) -> Result<String, String> {
    if raw_path.is_empty() {
        return Err("Refusing archive with empty entry path.".to_owned());
    }
    if raw_path
        .bytes()
        .any(|b| b == 0 || b == b'\\' || b < 0x20 || b == 0x7f)
    {
        return Err(format!(
            "Refusing archive entry with unsafe characters: {raw_path:?}"
        ));
    }
    if raw_path.starts_with('/') {
        return Err(format!(
            "Refusing archive entry with absolute path: {raw_path:?}"
        ));
    }
    let normalized = if is_dir {
        raw_path.strip_suffix('/').unwrap_or(raw_path)
    } else {
        if raw_path.ends_with('/') {
            return Err(format!(
                "Refusing regular file archive entry ending with '/': {raw_path:?}"
            ));
        }
        raw_path
    };
    if normalized.is_empty() {
        return Err("Refusing archive entry resolving to root.".to_owned());
    }
    for seg in normalized.split('/') {
        if seg.is_empty() || seg == "." || seg == ".." || seg.starts_with("._") {
            return Err(format!(
                "Refusing archive entry with unsafe path segment: {raw_path:?}"
            ));
        }
    }
    if !Path::new(normalized)
        .components()
        .all(|c| matches!(c, Component::Normal(_)))
    {
        return Err(format!(
            "Refusing archive entry with non-normal path component: {raw_path:?}"
        ));
    }

    if platform.is_linux() {
        if is_dir || normalized.contains('/') {
            return Err(format!(
                "Refusing unexpected directory or nested path in Linux archive: {normalized:?}"
            ));
        }
        match normalized {
            "mixtape-desktop" | "mixtape-passkey-helper" | "mixtape.desktop" | "icon-512.png" => {
                Ok(normalized.to_owned())
            }
            _ => Err(format!(
                "Refusing unexpected file in Linux desktop archive: {normalized:?}"
            )),
        }
    } else {
        if normalized == "Mixtape.app" {
            if !is_dir {
                return Err("Refusing non-directory Mixtape.app entry in archive.".to_owned());
            }
            return Ok(normalized.to_owned());
        }
        if !normalized.starts_with("Mixtape.app/") {
            return Err(format!(
                "Refusing archive entry outside Mixtape.app: {normalized:?}"
            ));
        }
        Ok(normalized.to_owned())
    }
}

#[derive(Default)]
struct PendingTarExt {
    pax_path: Option<String>,
    pax_size: Option<u64>,
    gnu_long_name: Option<String>,
}

impl PendingTarExt {
    fn is_empty(&self) -> bool {
        self.pax_path.is_none() && self.pax_size.is_none() && self.gnu_long_name.is_none()
    }
}

fn tar_pad(size: u64) -> u64 {
    let rem = size % 512;
    if rem == 0 { 0 } else { 512 - rem }
}

fn consume_tar_type_or_ext(
    typeflag: u8,
    header_size: u64,
    gz: &mut GzDecoder<File>,
    pending: &mut PendingTarExt,
) -> Result<bool, String> {
    match typeflag {
        b'x' => {
            let sz = usize::try_from(header_size)
                .ok()
                .filter(|&s| s <= MAX_PAX_HEADER_BYTES)
                .ok_or_else(|| "PAX extended header exceeds safety limit.".to_owned())?;
            let mut data = vec![0_u8; sz];
            gz.read_exact(&mut data)
                .map_err(|e| format!("Couldn't read PAX header: {e}"))?;
            skip_exact(gz, tar_pad(header_size))?;
            let (p, s) = parse_pax_records(&data, true)?;
            if p.is_some() {
                pending.pax_path = p;
            }
            if s.is_some() {
                pending.pax_size = s;
            }
            Ok(true)
        }
        b'g' => {
            let sz = usize::try_from(header_size)
                .ok()
                .filter(|&s| s <= MAX_PAX_HEADER_BYTES)
                .ok_or_else(|| "PAX global header exceeds safety limit.".to_owned())?;
            let mut data = vec![0_u8; sz];
            gz.read_exact(&mut data)
                .map_err(|e| format!("Couldn't read PAX global header: {e}"))?;
            skip_exact(gz, tar_pad(header_size))?;
            let _ = parse_pax_records(&data, false)?;
            Ok(true)
        }
        b'L' => {
            let sz = usize::try_from(header_size)
                .ok()
                .filter(|&s| s <= MAX_LONG_NAME_BYTES)
                .ok_or_else(|| "GNU long filename exceeds safety limit.".to_owned())?;
            let mut data = vec![0_u8; sz];
            gz.read_exact(&mut data)
                .map_err(|e| format!("Couldn't read GNU long filename: {e}"))?;
            skip_exact(gz, tar_pad(header_size))?;
            while data.last() == Some(&0) {
                data.pop();
            }
            let name = String::from_utf8(data)
                .map_err(|_| "GNU long filename is not valid UTF-8.".to_owned())?;
            pending.gnu_long_name = Some(name);
            Ok(true)
        }
        0 | b'0' | b'5' => Ok(false),
        b'1' => Err("Refusing archive containing hardlink entry.".to_owned()),
        b'2' => Err("Refusing archive containing symlink entry.".to_owned()),
        b'3' | b'4' => Err("Refusing archive containing device node entry.".to_owned()),
        b'6' => Err("Refusing archive containing FIFO entry.".to_owned()),
        b'K' => Err("Refusing archive containing GNU long-link entry.".to_owned()),
        other => Err(format!(
            "Refusing archive containing unsupported entry type 0x{other:02x}."
        )),
    }
}

fn build_tar_entry_meta(
    block: &[u8; 512],
    header_size: u64,
    platform: DesktopPlatform,
    pending: &mut PendingTarExt,
) -> Result<TarEntryMeta, String> {
    if !parse_cstr_field(&block[157..257])?.is_empty() {
        return Err("Refusing archive entry with non-empty link target.".to_owned());
    }
    let is_dir = block[156] == b'5';
    let raw_name = if let Some(p) = pending.pax_path.take() {
        pending.gnu_long_name = None;
        p
    } else if let Some(p) = pending.gnu_long_name.take() {
        p
    } else {
        let name = parse_cstr_field(&block[0..100])?;
        let prefix = if &block[257..263] == b"ustar\0" {
            parse_cstr_field(&block[345..500])?
        } else {
            ""
        };
        if prefix.is_empty() {
            name.to_owned()
        } else {
            format!("{prefix}/{name}")
        }
    };

    let size = pending.pax_size.take().unwrap_or(header_size);
    if is_dir && size != 0 {
        return Err(format!(
            "Refusing directory entry with non-zero payload: {raw_name:?}"
        ));
    }
    let mode_raw = parse_octal_field(&block[100..108])?;
    let mode = u32::try_from(mode_raw & 0o777).unwrap_or(0o644);
    let path = validate_archive_entry_path(&raw_name, is_dir, platform)?;
    Ok(TarEntryMeta {
        path,
        is_dir,
        size,
        mode,
    })
}

/// Streams a `.tar.gz` archive through `on_entry` after strict header/type/path validation.
fn walk_tar_gz<F>(
    archive_path: &Path,
    platform: DesktopPlatform,
    mut on_entry: F,
) -> Result<Vec<TarEntryMeta>, String>
where
    F: FnMut(&TarEntryMeta, &mut io::Take<&mut GzDecoder<File>>) -> Result<(), String>,
{
    let file = File::open(archive_path)
        .map_err(|e| format!("Couldn't open archive {}: {e}", archive_path.display()))?;
    let mut gz = GzDecoder::new(file);

    let mut entries = Vec::new();
    let mut seen_paths = HashSet::new();
    let mut total_bytes: u64 = 0;
    let mut pending = PendingTarExt::default();
    let mut block = [0_u8; 512];

    loop {
        let got_block = read_exact_or_eof(&mut gz, &mut block)
            .map_err(|e| format!("Couldn't read archive header: {e}"))?;
        if !got_block || block.iter().all(|&b| b == 0) {
            break;
        }
        verify_tar_checksum(&block)?;
        let header_size = parse_octal_field(&block[124..136])?;
        if consume_tar_type_or_ext(block[156], header_size, &mut gz, &mut pending)? {
            continue;
        }

        let meta = build_tar_entry_meta(&block, header_size, platform, &mut pending)?;
        if !seen_paths.insert(meta.path.clone()) {
            return Err(format!(
                "Refusing archive with duplicate entry {:?}.",
                meta.path
            ));
        }
        if entries.len() >= MAX_ARCHIVE_ENTRIES {
            return Err("Archive contains too many entries.".to_owned());
        }
        total_bytes = total_bytes
            .checked_add(meta.size)
            .filter(|&t| t <= MAX_EXTRACTED_BYTES)
            .ok_or_else(|| "Archive uncompressed payload exceeds safety limit.".to_owned())?;

        {
            let mut limited = (&mut gz).take(meta.size);
            on_entry(&meta, &mut limited)?;
            let left = limited.limit();
            if left > 0 {
                skip_exact(&mut limited, left)?;
            }
        }
        skip_exact(&mut gz, tar_pad(meta.size))?;
        entries.push(meta);
    }

    if !pending.is_empty() {
        return Err("Refusing archive with dangling extended header.".to_owned());
    }
    if entries.is_empty() {
        return Err("Refusing empty release archive.".to_owned());
    }
    Ok(entries)
}

/// Validates EVERY entry in `archive_path` without extracting any files, then extracts into
/// `extract_dir` using `create_new` and audits the extracted tree for zero symlinks/specials.
///
/// # Errors
/// Fails closed if any entry is unsafe, duplicate, oversized, or missing the required binary.
pub fn validate_and_extract_archive(
    archive_path: &Path,
    extract_dir: &Path,
    platform: DesktopPlatform,
) -> Result<(), String> {
    // Pass 1: validate EVERY tar header and path BEFORE creating a single file on disk.
    let entries = walk_tar_gz(archive_path, platform, |_meta, limited| {
        let mut scratch = [0_u8; 8192];
        loop {
            match limited.read(&mut scratch) {
                Ok(0) => return Ok(()),
                Ok(_) => {}
                Err(e) if e.kind() == io::ErrorKind::Interrupted => {}
                Err(e) => return Err(format!("Couldn't read archive payload: {e}")),
            }
        }
    })?;

    let required_bin = if platform.is_macos() {
        "Mixtape.app/Contents/MacOS/mixtape-desktop"
    } else {
        "mixtape-desktop"
    };
    if !entries
        .iter()
        .any(|e| !e.is_dir && e.path == required_bin && e.size > 0)
    {
        return Err(format!(
            "Release archive did not contain a valid {required_bin}."
        ));
    }

    // Pass 2: extract validated entries into `extract_dir` with `create_new` and clamped modes.
    let _ = walk_tar_gz(archive_path, platform, |meta, limited| {
        let dest = extract_dir.join(&meta.path);
        ensure_relative_ancestors_safe(extract_dir, Path::new(&meta.path))?;
        if meta.is_dir {
            fs::create_dir_all(&dest)
                .map_err(|e| format!("Couldn't create directory {}: {e}", dest.display()))?;
            #[cfg(unix)]
            let _ = fs::set_permissions(&dest, fs::Permissions::from_mode(0o755));
            return Ok(());
        }
        if let Some(parent) = dest.parent() {
            fs::create_dir_all(parent)
                .map_err(|e| format!("Couldn't create directory {}: {e}", parent.display()))?;
        }
        // Clamp mode: strip setuid/setgid/sticky/group-write/world-write; keep owner rw + exec.
        let safe_mode = (meta.mode & 0o755) | 0o600;
        let mut opts = OpenOptions::new();
        opts.create_new(true).write(true);
        #[cfg(unix)]
        opts.mode(safe_mode);
        let mut out = opts
            .open(&dest)
            .map_err(|e| format!("Couldn't extract {}: {e}", dest.display()))?;
        let written = io::copy(limited, &mut out)
            .map_err(|e| format!("Couldn't write extracted {}: {e}", dest.display()))?;
        if written != meta.size {
            return Err(format!(
                "Truncated payload while extracting {}: expected {} bytes, got {written}.",
                meta.path, meta.size
            ));
        }
        #[cfg(unix)]
        out.set_permissions(fs::Permissions::from_mode(safe_mode))
            .map_err(|e| format!("Couldn't set permissions on {}: {e}", dest.display()))?;
        out.sync_all()
            .map_err(|e| format!("Couldn't sync extracted {}: {e}", dest.display()))?;
        Ok(())
    })?;

    // Defense in depth: verify the extracted tree contains ONLY regular files and directories.
    verify_extracted_tree(extract_dir)?;

    let bin_path = extract_dir.join(required_bin);
    if !fs_util::is_non_empty_regular_file(&bin_path) {
        return Err(format!(
            "Extracted release archive is missing regular file {required_bin}."
        ));
    }
    Ok(())
}

fn ensure_relative_ancestors_safe(root: &Path, rel: &Path) -> Result<(), String> {
    let mut cur = root.to_path_buf();
    let components: Vec<_> = rel.components().collect();
    for comp in components.iter().take(components.len().saturating_sub(1)) {
        let Component::Normal(part) = comp else {
            return Err(format!("Unsafe path component in {}.", rel.display()));
        };
        cur.push(part);
        match fs::symlink_metadata(&cur) {
            Ok(meta) => {
                if meta.file_type().is_symlink() || !meta.is_dir() {
                    return Err(format!(
                        "Refusing symlink or non-directory ancestor {}.",
                        cur.display()
                    ));
                }
            }
            Err(e) if e.kind() == io::ErrorKind::NotFound => {}
            Err(e) => return Err(format!("Couldn't inspect {}: {e}", cur.display())),
        }
    }
    Ok(())
}

/// Recursively audits `root` with `symlink_metadata`, failing closed if any symlink, FIFO,
/// socket, or device node is present.
pub(crate) fn verify_extracted_tree(root: &Path) -> Result<(), String> {
    let meta = fs::symlink_metadata(root).map_err(|e| {
        format!(
            "Couldn't inspect extracted directory {}: {e}",
            root.display()
        )
    })?;
    if meta.file_type().is_symlink() || !meta.is_dir() {
        return Err(format!(
            "Refusing unsafe extracted root {}.",
            root.display()
        ));
    }
    let mut stack = vec![root.to_path_buf()];
    while let Some(dir) = stack.pop() {
        let entries = fs::read_dir(&dir)
            .map_err(|e| format!("Couldn't read extracted directory {}: {e}", dir.display()))?;
        for entry in entries {
            let entry =
                entry.map_err(|e| format!("Couldn't inspect entry in {}: {e}", dir.display()))?;
            let path = entry.path();
            let lmeta = fs::symlink_metadata(&path)
                .map_err(|e| format!("Couldn't stat {}: {e}", path.display()))?;
            let ft = lmeta.file_type();
            if ft.is_symlink() || (!ft.is_file() && !ft.is_dir()) {
                return Err(format!(
                    "Refusing extracted archive containing unsafe entry {}.",
                    path.display()
                ));
            }
            if ft.is_dir() {
                stack.push(path);
            }
        }
    }
    Ok(())
}

fn copy_file_to_staged(src: &Path, staged: &Path, mode: u32) -> Result<(), String> {
    let mut src_file =
        File::open(src).map_err(|e| format!("Couldn't open extracted {}: {e}", src.display()))?;
    let mut dst_file = fs_util::open_new_temp(staged, 0o600)
        .map_err(|e| format!("Couldn't create staged file {}: {e}", staged.display()))?;
    let copy_res = (|| -> io::Result<()> {
        io::copy(&mut src_file, &mut dst_file)?;
        #[cfg(unix)]
        dst_file.set_permissions(fs::Permissions::from_mode(mode))?;
        #[cfg(not(unix))]
        let _ = mode;
        dst_file.sync_all()?;
        Ok(())
    })();
    drop(dst_file);
    if let Err(e) = copy_res {
        let _ = fs::remove_file(staged);
        return Err(format!("Couldn't stage {}: {e}", staged.display()));
    }
    Ok(())
}

fn rewrite_desktop_entry(template: &str, exe_path: &Path) -> String {
    let raw = exe_path.to_string_lossy();
    let mut escaped = String::with_capacity(raw.len());
    for c in raw.chars() {
        match c {
            '\\' => escaped.push_str("\\\\"),
            '"' => escaped.push_str("\\\""),
            '$' => escaped.push_str("\\$"),
            '`' => escaped.push_str("\\`"),
            '%' => escaped.push_str("%%"),
            other => escaped.push(other),
        }
    }
    let mut out = String::with_capacity(template.len() + escaped.len());
    for line in template.lines() {
        if line == "Exec=mixtape-desktop %u" {
            out.push_str("Exec=\"");
            out.push_str(&escaped);
            out.push_str("\" %u\n");
        } else {
            out.push_str(line);
            out.push('\n');
        }
    }
    out
}

fn update_linux_desktop_metadata_best_effort(
    extract_dir: &Path,
    exe_path: &Path,
    home: Option<&Path>,
) {
    let data_home = std::env::var_os("XDG_DATA_HOME")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute())
        .or_else(|| home.map(|h| h.join(".local/share")));
    let Some(data_home) = data_home else {
        return;
    };

    let desktop_src = extract_dir.join("mixtape.desktop");
    if fs_util::is_non_empty_regular_file(&desktop_src)
        && let Ok(text) = fs::read_to_string(&desktop_src)
    {
        let rendered = rewrite_desktop_entry(&text, exe_path);
        let apps_dir = data_home.join("applications");
        let _ = fs_util::write_atomic_file(
            &apps_dir.join("mixtape.desktop"),
            rendered.as_bytes(),
            0o644,
            Some((0o755, false)),
        );
    }

    let icon_src = extract_dir.join("icon-512.png");
    if fs_util::is_non_empty_regular_file(&icon_src)
        && let Ok(bytes) = fs::read(&icon_src)
    {
        let icons_dir = data_home.join("icons/hicolor/512x512/apps");
        let _ = fs_util::write_atomic_file(
            &icons_dir.join("mixtape.png"),
            &bytes,
            0o644,
            Some((0o755, false)),
        );
    }
}

/// Atomically installs Linux `mixtape-desktop` and sibling `mixtape-passkey-helper` (if
/// present in `extract_dir`), rolling back cleanly if the primary executable rename fails.
fn apply_linux_extracted_with_rename<R>(
    extract_dir: &Path,
    exe_path: &Path,
    install_dir: &Path,
    home: Option<&Path>,
    mut rename_fn: R,
) -> Result<(), String>
where
    R: FnMut(&Path, &Path) -> io::Result<()>,
{
    let new_exe_src = extract_dir.join("mixtape-desktop");
    if !fs_util::is_non_empty_regular_file(&new_exe_src) {
        return Err("Extracted Linux archive is missing mixtape-desktop.".to_owned());
    }
    fs_util::ensure_regular_or_absent(exe_path, "mixtape-desktop")?;

    let helper_src = extract_dir.join("mixtape-passkey-helper");
    let has_helper = fs_util::is_non_empty_regular_file(&helper_src);
    let helper_dst = install_dir.join("mixtape-passkey-helper");
    if has_helper {
        fs_util::ensure_regular_or_absent(&helper_dst, "mixtape-passkey-helper")?;
    }

    let exe_staged = fs_util::random_tmp_path(install_dir, "mixtape-desktop.new");
    copy_file_to_staged(&new_exe_src, &exe_staged, 0o755)?;

    let helper_staged = if has_helper {
        let p = fs_util::random_tmp_path(install_dir, "mixtape-passkey-helper.new");
        if let Err(e) = copy_file_to_staged(&helper_src, &p, 0o755) {
            let _ = fs::remove_file(&exe_staged);
            return Err(e);
        }
        Some(p)
    } else {
        None
    };

    // If a helper is included, move any existing helper aside first so a failure replacing
    // `mixtape-desktop` leaves BOTH binaries cleanly rolled back to their original bytes.
    let mut helper_backup: Option<PathBuf> = None;
    let mut helper_installed = false;
    if let Some(ref staged_helper) = helper_staged {
        if fs::symlink_metadata(&helper_dst).is_ok() {
            let backup = fs_util::random_tmp_path(install_dir, "mixtape-passkey-helper.prev");
            if let Err(e) = rename_fn(&helper_dst, &backup) {
                let _ = fs::remove_file(&exe_staged);
                let _ = fs::remove_file(staged_helper);
                return Err(format!(
                    "Couldn't back up existing mixtape-passkey-helper: {e}"
                ));
            }
            helper_backup = Some(backup);
        }
        if let Err(e) = rename_fn(staged_helper, &helper_dst) {
            let _ = fs::remove_file(&exe_staged);
            let _ = fs::remove_file(staged_helper);
            if let Some(ref backup) = helper_backup {
                let _ = fs::rename(backup, &helper_dst);
            }
            return Err(format!(
                "Couldn't install updated mixtape-passkey-helper: {e}"
            ));
        }
        helper_installed = true;
    }

    if let Err(e) = rename_fn(&exe_staged, exe_path) {
        let _ = fs::remove_file(&exe_staged);
        if helper_installed {
            if let Some(ref backup) = helper_backup {
                let _ = fs::rename(backup, &helper_dst);
            } else {
                let _ = fs::remove_file(&helper_dst);
            }
        }
        return Err(format!(
            "Couldn't replace {} (restored previous installation): {e}",
            exe_path.display()
        ));
    }

    if let Some(ref backup) = helper_backup {
        let _ = fs::remove_file(backup);
    }
    if let Ok(dir) = File::open(install_dir) {
        let _ = dir.sync_all();
    }

    update_linux_desktop_metadata_best_effort(extract_dir, exe_path, home);
    Ok(())
}

/// Atomically swaps `Mixtape.app` using sibling staging + backup-and-restore rollback.
fn apply_macos_extracted_with_rename<R>(
    extract_dir: &Path,
    bundle_path: &Path,
    parent_dir: &Path,
    mut rename_fn: R,
) -> Result<(), String>
where
    R: FnMut(&Path, &Path) -> io::Result<()>,
{
    let extracted_bundle = extract_dir.join("Mixtape.app");
    let extracted_meta = fs::symlink_metadata(&extracted_bundle)
        .map_err(|_| "Extracted macOS archive is missing Mixtape.app.".to_owned())?;
    if extracted_meta.file_type().is_symlink() || !extracted_meta.is_dir() {
        return Err("Extracted Mixtape.app isn't a valid directory.".to_owned());
    }
    let extracted_exe = extracted_bundle.join("Contents/MacOS/mixtape-desktop");
    if !fs_util::is_non_empty_regular_file(&extracted_exe) {
        return Err("Extracted Mixtape.app is missing Contents/MacOS/mixtape-desktop.".to_owned());
    }
    #[cfg(unix)]
    fs::set_permissions(&extracted_exe, fs::Permissions::from_mode(0o755))
        .map_err(|e| format!("Couldn't mark Mixtape.app binary executable: {e}"))?;

    let existing_meta = fs::symlink_metadata(bundle_path)
        .map_err(|e| format!("Couldn't inspect {}: {e}", bundle_path.display()))?;
    if existing_meta.file_type().is_symlink() || !existing_meta.is_dir() {
        return Err(format!(
            "Refusing to replace symlink or non-directory at {}.",
            bundle_path.display()
        ));
    }

    // Move extracted bundle to a sibling path beside `Mixtape.app` (same filesystem).
    let staged_bundle = fs_util::random_tmp_path(parent_dir, "Mixtape.app.new");
    fs::rename(&extracted_bundle, &staged_bundle).map_err(|e| {
        format!(
            "Couldn't stage Mixtape.app in {}: {e}",
            parent_dir.display()
        )
    })?;

    // Clear com.apple.quarantine best-effort before swapping in on macOS.
    #[cfg(target_os = "macos")]
    {
        let xattr = Path::new("/usr/bin/xattr");
        if xattr.is_file() {
            let staged_str = staged_bundle.to_string_lossy();
            let _ = crate::process::run(
                xattr,
                &["-dr", "com.apple.quarantine", &staged_str],
                Duration::from_secs(10),
                &[],
            );
        }
    }

    let backup_bundle = fs_util::random_tmp_path(parent_dir, "Mixtape.app.prev");
    if let Err(e) = rename_fn(bundle_path, &backup_bundle) {
        let _ = fs::remove_dir_all(&staged_bundle);
        return Err(format!(
            "Couldn't prepare {} for replacement: {e}",
            bundle_path.display()
        ));
    }

    if let Err(e) = rename_fn(&staged_bundle, bundle_path) {
        let _ = fs::remove_dir_all(&staged_bundle);
        if fs::rename(&backup_bundle, bundle_path).is_ok() {
            return Err(format!(
                "Couldn't replace {} (restored previous version): {e}",
                bundle_path.display()
            ));
        }
        return Err(format!(
            "Couldn't replace {} or restore the previous version ({e}). Previous bundle preserved at {}.",
            bundle_path.display(),
            backup_bundle.display()
        ));
    }

    let _ = fs::remove_dir_all(&backup_bundle);
    Ok(())
}

/// Applies an already-extracted release directory to `target`.
fn apply_extracted_to_target(extract_dir: &Path, target: &InstallTarget) -> Result<(), String> {
    match target {
        InstallTarget::LinuxBinary {
            exe_path,
            install_dir,
            home,
        } => apply_linux_extracted_with_rename(
            extract_dir,
            exe_path,
            install_dir,
            home.as_deref(),
            |src, dst| fs::rename(src, dst),
        ),
        InstallTarget::MacosAppBundle {
            bundle_path,
            parent_dir,
            ..
        } => apply_macos_extracted_with_rename(extract_dir, bundle_path, parent_dir, |src, dst| {
            fs::rename(src, dst)
        }),
    }
}

/// Outcome of a successful [`download_and_apply_from_release`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ApplyOutcome {
    pub version: String,
    pub asset_name: String,
    pub sha256: String,
    pub bytes: u64,
    pub relaunch_target: RelaunchTarget,
}

/// Downloads `SHA256SUMS` + target archive from `release`, verifies exact SHA-256 BEFORE
/// extraction, validates every tar entry, extracts to a private `0700` dir on the same
/// filesystem, and atomically replaces `target`.
///
/// # Errors
/// Fails closed with a plain-English error without mutating `target` on any error.
pub fn download_and_apply_from_release<F>(
    release: &ResolvedRelease,
    platform: DesktopPlatform,
    target: &InstallTarget,
    max_bytes: u64,
    mut on_stage: F,
) -> Result<ApplyOutcome, String>
where
    F: FnMut(UpdateState),
{
    // Re-check target writability BEFORE downloading a single byte.
    probe_dir_writable(target.staging_parent())?;

    let asset_name = platform.asset_name();
    let base = release.download_base.trim().trim_end_matches('/');
    let _ = install::validate_download_url(base)?;

    on_stage(UpdateState::Downloading);

    let sums_url = format!("{base}/SHA256SUMS");
    let sums_text = install::download_text(&sums_url, install::MAX_TEXT_BYTES, META_TIMEOUT)
        .map_err(|e| format!("Couldn't download release checksums (SHA256SUMS): {e}"))?;
    let expected_sha = parse_sha256sums_entry(&sums_text, asset_name).ok_or_else(|| {
        format!(
            "This release's SHA256SUMS file has no checksum for {asset_name}. Nothing was changed."
        )
    })?;

    // Private 0700 staging directory inside target's parent (same filesystem, auto-cleaned on drop).
    let stage = TempDirGuard::create_private_in(target.staging_parent(), "mixtape-update-stage")?;
    let archive_path = stage.path().join(asset_name);
    let asset_url = format!("{base}/{asset_name}");
    let (bytes, actual_sha) = install::download_file_to_path(
        &asset_url,
        &archive_path,
        max_bytes,
        ARCHIVE_TIMEOUT,
        "Mixtape Desktop update",
    )?;
    if !actual_sha.eq_ignore_ascii_case(&expected_sha) {
        return Err(format!(
            "SHA-256 verification failed for {asset_name}: expected {expected_sha}, got {actual_sha}. Nothing was changed."
        ));
    }

    on_stage(UpdateState::Installing);

    let extract_dir = stage.path().join("extract");
    let mut dir_builder = fs::DirBuilder::new();
    #[cfg(unix)]
    dir_builder.mode(0o700);
    dir_builder
        .create(&extract_dir)
        .map_err(|e| format!("Couldn't create extraction folder: {e}"))?;

    validate_and_extract_archive(&archive_path, &extract_dir, platform)?;
    apply_extracted_to_target(&extract_dir, target)?;

    let version = normalize_version_display(&release.tag);
    Ok(ApplyOutcome {
        version,
        asset_name: asset_name.to_owned(),
        sha256: actual_sha,
        bytes,
        relaunch_target: target.relaunch_target(),
    })
}

fn now_unix() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

/// Evaluates `current_ver` against a resolved GitHub release and local capability to produce
/// a pure [`UpdateStatus`] snapshot.
#[must_use]
fn evaluate_release_status(
    current_ver: &str,
    release: &ResolvedRelease,
    cap: &LocalCapability,
    checked_at_unix: u64,
) -> UpdateStatus {
    let latest_display =
        (!release.tag.trim().is_empty()).then(|| normalize_version_display(&release.tag));
    let asset_name = cap.asset_name();

    // Unsupported OS/arch (no Desktop asset for this platform).
    if cap.platform.is_none() {
        return UpdateStatus {
            state: UpdateState::Unsupported,
            current_version: current_ver.to_owned(),
            latest_version: latest_display,
            release_url: Some(release.release_url.clone()),
            asset_name: None,
            checked_at_unix: Some(checked_at_unix),
            message: cap.unsupported_reason.clone(),
            error: None,
            can_self_update: false,
            can_restart: false,
            unsupported_reason: cap.unsupported_reason.clone(),
        };
    }

    let Some(ref latest) = latest_display else {
        return UpdateStatus {
            state: UpdateState::Error,
            current_version: current_ver.to_owned(),
            latest_version: None,
            release_url: Some(release.release_url.clone()),
            asset_name,
            checked_at_unix: Some(checked_at_unix),
            message: None,
            error: Some("The latest Mixtape release had no version tag.".to_owned()),
            can_self_update: cap.can_self_update(),
            can_restart: false,
            unsupported_reason: cap.unsupported_reason.clone(),
        };
    };

    if parse_semver(latest).is_none() {
        return UpdateStatus {
            state: UpdateState::Error,
            current_version: current_ver.to_owned(),
            latest_version: Some(latest.clone()),
            release_url: Some(release.release_url.clone()),
            asset_name,
            checked_at_unix: Some(checked_at_unix),
            message: None,
            error: Some(format!("Unrecognized release version {latest:?}.")),
            can_self_update: cap.can_self_update(),
            can_restart: false,
            unsupported_reason: cap.unsupported_reason.clone(),
        };
    }

    if is_newer(current_ver, latest) {
        let message = if cap.can_self_update() {
            format!("Mixtape Desktop v{latest} is available.")
        } else {
            format!("Mixtape Desktop v{latest} is available (manual update required).")
        };
        UpdateStatus {
            state: UpdateState::Available,
            current_version: current_ver.to_owned(),
            latest_version: Some(latest.clone()),
            release_url: Some(release.release_url.clone()),
            asset_name,
            checked_at_unix: Some(checked_at_unix),
            message: Some(message),
            error: None,
            can_self_update: cap.can_self_update(),
            can_restart: false,
            unsupported_reason: cap.unsupported_reason.clone(),
        }
    } else {
        UpdateStatus {
            state: UpdateState::UpToDate,
            current_version: current_ver.to_owned(),
            latest_version: Some(latest.clone()),
            release_url: Some(release.release_url.clone()),
            asset_name,
            checked_at_unix: Some(checked_at_unix),
            message: Some(format!("Mixtape Desktop v{current_ver} is up to date.")),
            error: None,
            can_self_update: cap.can_self_update(),
            can_restart: false,
            unsupported_reason: cap.unsupported_reason.clone(),
        }
    }
}

/// Checks the latest Mixtape Desktop release using HTTPS-only `curl` (zero telemetry).
#[must_use]
pub fn check_latest(home: Option<PathBuf>) -> UpdateStatus {
    let cur = current_version();
    let cap = LocalCapability::detect(home);
    let now = now_unix();
    if cap.platform.is_none() {
        let release_url = install::resolve_github_release()
            .map_or_else(|_| RELEASES_PAGE_URL.to_owned(), |r| r.release_url);
        return UpdateStatus {
            state: UpdateState::Unsupported,
            current_version: cur.to_owned(),
            latest_version: None,
            release_url: Some(release_url),
            asset_name: None,
            checked_at_unix: Some(now),
            message: cap.unsupported_reason.clone(),
            error: None,
            can_self_update: false,
            can_restart: false,
            unsupported_reason: cap.unsupported_reason,
        };
    }
    match install::resolve_github_release() {
        Ok(release) => evaluate_release_status(cur, &release, &cap, now),
        Err(err) => UpdateStatus {
            state: UpdateState::Error,
            current_version: cur.to_owned(),
            latest_version: None,
            release_url: Some(RELEASES_PAGE_URL.to_owned()),
            asset_name: cap.asset_name(),
            checked_at_unix: Some(now),
            message: None,
            error: Some(err),
            can_self_update: cap.can_self_update(),
            can_restart: false,
            unsupported_reason: cap.unsupported_reason,
        },
    }
}

/// RAII single-flight lock guard for [`UpdaterManager`].
struct SingleFlightGuard<'a>(&'a AtomicBool);

impl Drop for SingleFlightGuard<'_> {
    fn drop(&mut self) {
        self.0.store(false, AtomicOrdering::SeqCst);
    }
}

#[derive(Debug)]
struct UpdaterInner {
    status: UpdateStatus,
    resolved_release: Option<ResolvedRelease>,
    relaunch_target: Option<RelaunchTarget>,
}

/// Shared Tauri-managed state coordinating update checks, single-flight downloads/installs,
/// and ready-to-restart relaunch state.
#[derive(Debug)]
pub struct UpdaterManager {
    home: PathBuf,
    inner: Mutex<UpdaterInner>,
    in_flight: AtomicBool,
    restarting: AtomicBool,
}

impl UpdaterManager {
    /// Creates an initial `idle` (or `unsupported` on unsupported OSes) updater manager.
    #[must_use]
    pub fn new(home: PathBuf) -> Self {
        let cap = LocalCapability::detect(Some(home.clone()));
        let state = if cap.platform.is_none() {
            UpdateState::Unsupported
        } else {
            UpdateState::Idle
        };
        let status = UpdateStatus {
            state,
            current_version: current_version().to_owned(),
            latest_version: None,
            release_url: if cap.platform.is_none() {
                Some(RELEASES_PAGE_URL.to_owned())
            } else {
                None
            },
            asset_name: cap.asset_name(),
            checked_at_unix: None,
            message: if cap.platform.is_none() {
                cap.unsupported_reason.clone()
            } else {
                None
            },
            error: None,
            can_self_update: cap.can_self_update(),
            can_restart: false,
            unsupported_reason: cap.unsupported_reason,
        };
        Self {
            home,
            inner: Mutex::new(UpdaterInner {
                status,
                resolved_release: None,
                relaunch_target: None,
            }),
            in_flight: AtomicBool::new(false),
            restarting: AtomicBool::new(false),
        }
    }

    /// Returns the latest cached [`UpdateStatus`] snapshot (zero network I/O).
    #[must_use]
    pub fn status(&self) -> UpdateStatus {
        self.inner
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .status
            .clone()
    }

    fn update_status(&self, status: &UpdateStatus, on_change: &mut impl FnMut(&UpdateStatus)) {
        {
            let mut guard = self
                .inner
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            guard.status = status.clone();
        }
        on_change(status);
    }

    fn build_unsupported_status(
        cur: &str,
        cap: &LocalCapability,
        cached_release: Option<&ResolvedRelease>,
    ) -> UpdateStatus {
        let release_url =
            cached_release.map_or_else(|| RELEASES_PAGE_URL.to_owned(), |r| r.release_url.clone());
        UpdateStatus {
            state: UpdateState::Unsupported,
            current_version: cur.to_owned(),
            latest_version: cached_release
                .filter(|r| !r.tag.is_empty())
                .map(|r| normalize_version_display(&r.tag)),
            release_url: Some(release_url),
            asset_name: cap.asset_name(),
            checked_at_unix: Some(now_unix()),
            message: cap.unsupported_reason.clone(),
            error: None,
            can_self_update: false,
            can_restart: false,
            unsupported_reason: cap.unsupported_reason.clone(),
        }
    }

    fn resolve_release_for_install(
        &self,
        cur: &str,
        cached_release: Option<ResolvedRelease>,
    ) -> Result<ResolvedRelease, String> {
        if let Some(r) = cached_release
            && is_newer(cur, &r.tag)
        {
            return Ok(r);
        }
        let fresh = install::resolve_github_release()?;
        let mut guard = self
            .inner
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard.resolved_release = Some(fresh.clone());
        Ok(fresh)
    }

    fn record_install_outcome(
        &self,
        cur: &str,
        platform: DesktopPlatform,
        release: &ResolvedRelease,
        checked_at_unix: Option<u64>,
        apply_res: Result<ApplyOutcome, String>,
        on_change: &mut impl FnMut(&UpdateStatus),
    ) -> UpdateStatus {
        match apply_res {
            Ok(outcome) => {
                let ready = UpdateStatus {
                    state: UpdateState::ReadyToRestart,
                    current_version: cur.to_owned(),
                    latest_version: Some(outcome.version.clone()),
                    release_url: Some(release.release_url.clone()),
                    asset_name: Some(outcome.asset_name),
                    checked_at_unix,
                    message: Some(format!(
                        "Mixtape Desktop v{} is installed. Restart to finish updating.",
                        outcome.version
                    )),
                    error: None,
                    can_self_update: false,
                    can_restart: true,
                    unsupported_reason: None,
                };
                {
                    let mut guard = self
                        .inner
                        .lock()
                        .unwrap_or_else(std::sync::PoisonError::into_inner);
                    guard.status = ready.clone();
                    guard.relaunch_target = Some(outcome.relaunch_target);
                }
                on_change(&ready);
                ready
            }
            Err(err) => {
                let failed = UpdateStatus {
                    state: UpdateState::Error,
                    current_version: cur.to_owned(),
                    latest_version: Some(normalize_version_display(&release.tag)),
                    release_url: Some(release.release_url.clone()),
                    asset_name: Some(platform.asset_name().to_owned()),
                    checked_at_unix,
                    message: None,
                    error: Some(err),
                    can_self_update: true,
                    can_restart: false,
                    unsupported_reason: None,
                };
                self.update_status(&failed, on_change);
                failed
            }
        }
    }

    /// Runs an update check against GitHub Releases (or `MIXTAPE_RELEASE_URL`).
    ///
    /// When `quiet` is `true` (startup / 6-hour background check):
    /// - Skips cleanly if another check/install is in flight or an update is already staged
    ///   (`ReadyToRestart`).
    /// - Leaves an `Idle`/`UpToDate` state quiet on transient offline errors instead of
    ///   surfacing a red error banner.
    ///
    /// # Errors
    /// Returns an error only when a manual check is rejected because another update operation
    /// is already running.
    pub fn check_for_updates(
        &self,
        quiet: bool,
        mut on_change: impl FnMut(&UpdateStatus),
    ) -> Result<UpdateStatus, String> {
        {
            let guard = self
                .inner
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if guard.status.state == UpdateState::ReadyToRestart {
                return Ok(guard.status.clone());
            }
        }
        if self
            .in_flight
            .compare_exchange(false, true, AtomicOrdering::SeqCst, AtomicOrdering::SeqCst)
            .is_err()
        {
            if quiet {
                return Ok(self.status());
            }
            return Err("An update check or installation is already in progress.".to_owned());
        }
        let _flight = SingleFlightGuard(&self.in_flight);

        // Re-check `ReadyToRestart` AFTER acquiring `in_flight` to close the TOCTOU window
        // where an in-flight install staged an update right before our CAS succeeded.
        let prev = {
            let guard = self
                .inner
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if guard.status.state == UpdateState::ReadyToRestart {
                return Ok(guard.status.clone());
            }
            guard.status.clone()
        };

        let cur = current_version();
        let cap = LocalCapability::detect(Some(self.home.clone()));

        if !quiet && cap.platform.is_some() {
            let mut checking = prev.clone();
            checking.state = UpdateState::Checking;
            checking.error = None;
            checking.message = Some("Checking for updates…".to_owned());
            checking.can_self_update = cap.can_self_update();
            checking
                .unsupported_reason
                .clone_from(&cap.unsupported_reason);
            self.update_status(&checking, &mut on_change);
        }

        let now = now_unix();
        match install::resolve_github_release() {
            Ok(release) => {
                let next = evaluate_release_status(cur, &release, &cap, now);
                {
                    let mut guard = self
                        .inner
                        .lock()
                        .unwrap_or_else(std::sync::PoisonError::into_inner);
                    guard.status = next.clone();
                    guard.resolved_release = Some(release);
                }
                on_change(&next);
                Ok(next)
            }
            Err(err) => {
                if quiet {
                    eprintln!("mixtape: background update check failed: {err}");
                    return Ok(prev);
                }
                let next = if cap.platform.is_none() {
                    UpdateStatus {
                        state: UpdateState::Unsupported,
                        current_version: cur.to_owned(),
                        latest_version: prev.latest_version,
                        release_url: Some(RELEASES_PAGE_URL.to_owned()),
                        asset_name: None,
                        checked_at_unix: Some(now),
                        message: cap.unsupported_reason.clone(),
                        error: None,
                        can_self_update: false,
                        can_restart: false,
                        unsupported_reason: cap.unsupported_reason,
                    }
                } else {
                    UpdateStatus {
                        state: UpdateState::Error,
                        current_version: cur.to_owned(),
                        latest_version: prev.latest_version,
                        release_url: prev
                            .release_url
                            .or_else(|| Some(RELEASES_PAGE_URL.to_owned())),
                        asset_name: cap.asset_name(),
                        checked_at_unix: Some(now),
                        message: None,
                        error: Some(err),
                        can_self_update: cap.can_self_update(),
                        can_restart: false,
                        unsupported_reason: cap.unsupported_reason,
                    }
                };
                self.update_status(&next, &mut on_change);
                Ok(next)
            }
        }
    }

    /// Downloads, verifies via `SHA256SUMS`, validates, and atomically installs the latest
    /// Mixtape Desktop release, transitioning to `ready_to_restart` on success.
    ///
    /// # Errors
    /// Returns an error if another update check or installation is already running.
    pub fn install_update(
        &self,
        mut on_change: impl FnMut(&UpdateStatus),
    ) -> Result<UpdateStatus, String> {
        {
            let guard = self
                .inner
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if guard.status.state == UpdateState::ReadyToRestart {
                return Ok(guard.status.clone());
            }
        }
        if self
            .in_flight
            .compare_exchange(false, true, AtomicOrdering::SeqCst, AtomicOrdering::SeqCst)
            .is_err()
        {
            return Err("An update check or installation is already in progress.".to_owned());
        }
        let _flight = SingleFlightGuard(&self.in_flight);

        // Re-check `ReadyToRestart` AFTER acquiring `in_flight` to close the TOCTOU window
        // where a concurrent install finished staging right before our CAS succeeded.
        let cached_release = {
            let guard = self
                .inner
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if guard.status.state == UpdateState::ReadyToRestart {
                return Ok(guard.status.clone());
            }
            guard.resolved_release.clone()
        };

        let cur = current_version();
        let cap = LocalCapability::detect(Some(self.home.clone()));

        let (Some(platform), Some(target)) = (cap.platform, cap.target.clone()) else {
            let next = Self::build_unsupported_status(cur, &cap, cached_release.as_ref());
            self.update_status(&next, &mut on_change);
            return Ok(next);
        };

        let release = match self.resolve_release_for_install(cur, cached_release) {
            Ok(r) => r,
            Err(err) => {
                let next = UpdateStatus {
                    state: UpdateState::Error,
                    current_version: cur.to_owned(),
                    latest_version: None,
                    release_url: Some(RELEASES_PAGE_URL.to_owned()),
                    asset_name: Some(platform.asset_name().to_owned()),
                    checked_at_unix: Some(now_unix()),
                    message: None,
                    error: Some(err),
                    can_self_update: true,
                    can_restart: false,
                    unsupported_reason: None,
                };
                self.update_status(&next, &mut on_change);
                return Ok(next);
            }
        };

        let checked = evaluate_release_status(cur, &release, &cap, now_unix());
        if checked.state != UpdateState::Available {
            self.update_status(&checked, &mut on_change);
            return Ok(checked);
        }

        let latest_display = normalize_version_display(&release.tag);
        let apply_res =
            download_and_apply_from_release(&release, platform, &target, MAX_ARCHIVE_BYTES, |st| {
                let msg = match st {
                    UpdateState::Downloading => {
                        format!("Downloading Mixtape Desktop v{latest_display}…")
                    }
                    UpdateState::Installing => {
                        format!("Installing Mixtape Desktop v{latest_display}…")
                    }
                    _ => String::new(),
                };
                let progress = UpdateStatus {
                    state: st,
                    current_version: cur.to_owned(),
                    latest_version: Some(latest_display.clone()),
                    release_url: Some(release.release_url.clone()),
                    asset_name: Some(platform.asset_name().to_owned()),
                    checked_at_unix: checked.checked_at_unix,
                    message: (!msg.is_empty()).then_some(msg),
                    error: None,
                    can_self_update: true,
                    can_restart: false,
                    unsupported_reason: None,
                };
                self.update_status(&progress, &mut on_change);
            });

        Ok(self.record_install_outcome(
            cur,
            platform,
            &release,
            checked.checked_at_unix,
            apply_res,
            &mut on_change,
        ))
    }

    /// Acquires the one-shot restart lock and returns the staged [`RelaunchTarget`] if an
    /// update is ready to restart.
    ///
    /// # Errors
    /// Returns an error if no update is staged or a restart is already in progress.
    pub fn begin_restart(&self) -> Result<RelaunchTarget, String> {
        let target = {
            let guard = self
                .inner
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if guard.status.state != UpdateState::ReadyToRestart {
                return Err("No update is ready to restart yet.".to_owned());
            }
            guard
                .relaunch_target
                .clone()
                .ok_or_else(|| "Missing relaunch target for installed update.".to_owned())?
        };
        if self
            .restarting
            .compare_exchange(false, true, AtomicOrdering::SeqCst, AtomicOrdering::SeqCst)
            .is_err()
        {
            return Err("Mixtape Desktop is already restarting.".to_owned());
        }
        Ok(target)
    }

    /// Clears the restart lock if spawning the updated binary failed so the user can retry.
    pub fn cancel_restart(&self) {
        self.restarting.store(false, AtomicOrdering::SeqCst);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use flate2::Compression;
    use flate2::write::GzEncoder;
    use sha2::{Digest as _, Sha256};
    use std::fmt::Write as _;
    use std::io::Write as _;
    use std::net::TcpListener;

    fn sha256_hex(bytes: &[u8]) -> String {
        Sha256::digest(bytes)
            .iter()
            .fold(String::with_capacity(64), |mut out, b| {
                let _ = write!(out, "{b:02x}");
                out
            })
    }

    /// Builds a valid POSIX ustar `.tar.gz` in pure Rust for deterministic security tests.
    struct TarEntrySpec<'a> {
        name: &'a str,
        typeflag: u8,
        mode: u32,
        linkname: &'a str,
        data: &'a [u8],
    }

    fn build_tar_gz(entries: &[TarEntrySpec<'_>]) -> Vec<u8> {
        let mut tar_bytes = Vec::new();
        for e in entries {
            let mut hdr = [0_u8; 512];
            let name_bytes = e.name.as_bytes();
            assert!(name_bytes.len() <= 100, "test entry name > 100 bytes");
            hdr[..name_bytes.len()].copy_from_slice(name_bytes);
            let mode_str = format!("{:07o}\0", e.mode);
            hdr[100..108].copy_from_slice(mode_str.as_bytes());
            hdr[108..116].copy_from_slice(b"0000000\0");
            hdr[116..124].copy_from_slice(b"0000000\0");
            let size_str = format!("{:011o}\0", e.data.len());
            hdr[124..136].copy_from_slice(size_str.as_bytes());
            hdr[136..148].copy_from_slice(b"00000000000\0");
            hdr[148..156].copy_from_slice(b"        ");
            hdr[156] = e.typeflag;
            let link_bytes = e.linkname.as_bytes();
            assert!(link_bytes.len() <= 100);
            hdr[157..157 + link_bytes.len()].copy_from_slice(link_bytes);
            hdr[257..263].copy_from_slice(b"ustar\0");
            hdr[263..265].copy_from_slice(b"00");

            let sum: u32 = hdr.iter().map(|&b| u32::from(b)).sum();
            let cksum = format!("{sum:06o}\0 ");
            hdr[148..156].copy_from_slice(cksum.as_bytes());

            tar_bytes.extend_from_slice(&hdr);
            tar_bytes.extend_from_slice(e.data);
            let rem = e.data.len() % 512;
            if rem != 0 {
                tar_bytes.resize(tar_bytes.len() + (512 - rem), 0);
            }
        }
        // Two 512-byte zero blocks terminate a tar archive.
        tar_bytes.resize(tar_bytes.len() + 1024, 0);

        let mut encoder = GzEncoder::new(Vec::new(), Compression::default());
        encoder.write_all(&tar_bytes).unwrap();
        encoder.finish().unwrap()
    }

    fn spawn_mock_http(routes: Vec<(String, u16, Vec<u8>)>) -> String {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap();
        std::thread::spawn(move || {
            for stream in listener.incoming().flatten() {
                let mut stream = stream;
                let _ = stream.set_read_timeout(Some(Duration::from_secs(2)));
                let mut req = [0_u8; 4096];
                let Ok(n) = stream.read(&mut req) else {
                    continue;
                };
                let first_line = String::from_utf8_lossy(&req[..n])
                    .lines()
                    .next()
                    .unwrap_or("")
                    .to_owned();
                let path = first_line.split_whitespace().nth(1).unwrap_or("/");
                let (status, body) = routes
                    .iter()
                    .find(|(p, _, _)| p == path)
                    .map_or((404, b"not found".to_vec()), |(_, s, b)| (*s, b.clone()));
                let reason = if status == 200 { "OK" } else { "Not Found" };
                let header = format!(
                    "HTTP/1.1 {status} {reason}\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
                    body.len()
                );
                let _ = stream.write_all(header.as_bytes());
                let _ = stream.write_all(&body);
                let _ = stream.flush();
            }
        });
        format!("http://127.0.0.1:{}", addr.port())
    }

    #[test]
    fn current_version_falls_back_to_cargo_pkg_version() {
        let ver = current_version();
        assert_ne!(ver, "");
        assert!(parse_semver(ver).is_some(), "unparseable version {ver:?}");
    }

    #[test]
    fn semver_comparison_handles_v_prefix_numeric_order_prerelease_and_no_downgrade() {
        assert!(is_newer("0.1.3", "0.1.4"));
        assert!(is_newer("0.1.3", "v0.1.4"));
        assert!(is_newer("v0.1.9", "v0.1.10"));
        assert!(is_newer("0.1.9", "0.1.10"));
        assert!(is_newer("0.9.9", "0.10.0"));
        assert!(is_newer("0.9.9", "1.0.0"));

        // Equal or older tags NEVER offer a downgrade.
        assert!(!is_newer("0.1.4", "0.1.4"));
        assert!(!is_newer("0.1.4", "v0.1.4"));
        assert!(!is_newer("0.1.4", "0.1.3"));
        assert!(!is_newer("0.1.10", "0.1.9"));
        assert!(!is_newer("1.0.0", "0.99.99"));

        // Pre-release ordering: pre-release < final release, numeric ids compared numerically.
        assert!(is_newer("0.2.0-rc.1", "0.2.0"));
        assert!(is_newer("0.2.0-rc.2", "0.2.0-rc.10"));
        assert!(!is_newer("0.2.0", "0.2.0-rc.1"));
        assert!(!is_newer("0.2.0-rc.10", "0.2.0-rc.2"));

        // Malformed versions rejected cleanly.
        for bad in ["", "v", "1.2", "1.2.3.4", "0.1.x", "v0.1.4\n", "0.1.4-"] {
            assert_eq!(parse_semver(bad), None, "accepted {bad:?}");
            assert!(!is_newer("0.1.0", bad));
        }
    }

    #[test]
    fn sha256sums_parser_requires_exact_named_asset_entry() {
        let hex_a = "a".repeat(64);
        let hex_b = "b".repeat(64);
        let sums = format!(
            "{hex_a}  mixtape-desktop-linux-x86_64.tar.gz\n{hex_b} *Mixtape-macos-aarch64.app.tar.gz\n"
        );
        assert_eq!(
            parse_sha256sums_entry(&sums, "mixtape-desktop-linux-x86_64.tar.gz"),
            Some(hex_a.clone())
        );
        assert_eq!(
            parse_sha256sums_entry(&sums, "Mixtape-macos-aarch64.app.tar.gz"),
            Some(hex_b)
        );
        // Missing asset fails closed.
        assert_eq!(
            parse_sha256sums_entry(&sums, "mixtape-desktop-linux-aarch64.tar.gz"),
            None
        );
        // Bare hash without filename MUST NOT match.
        assert_eq!(
            parse_sha256sums_entry(&hex_a, "mixtape-desktop-linux-x86_64.tar.gz"),
            None
        );
    }

    fn assert_malicious_archive_rejected(
        label: &str,
        platform: DesktopPlatform,
        specs: &[TarEntrySpec<'_>],
    ) {
        let tmp = tempfile::tempdir().unwrap();
        let archive = tmp.path().join("bad.tar.gz");
        let extract = tmp.path().join("extract");
        fs::create_dir_all(&extract).unwrap();
        fs::write(&archive, build_tar_gz(specs)).unwrap();

        let err = validate_and_extract_archive(&archive, &extract, platform).unwrap_err();
        assert_ne!(err, "", "expected error for {label}");
        let remaining: Vec<_> = fs::read_dir(&extract).unwrap().collect();
        assert!(
            remaining.is_empty(),
            "case {label} extracted files before rejection: {remaining:?}"
        );
    }

    #[test]
    fn malicious_tar_paths_and_unexpected_files_are_rejected_before_extraction() {
        assert_malicious_archive_rejected(
            "parent traversal",
            DesktopPlatform::MacosAarch64,
            &[TarEntrySpec {
                name: "Mixtape.app/../evil",
                typeflag: b'0',
                mode: 0o755,
                linkname: "",
                data: b"evil",
            }],
        );
        assert_malicious_archive_rejected(
            "leading slash",
            DesktopPlatform::LinuxX86_64,
            &[TarEntrySpec {
                name: "/etc/passwd",
                typeflag: b'0',
                mode: 0o644,
                linkname: "",
                data: b"evil",
            }],
        );
        assert_malicious_archive_rejected(
            "unexpected file in linux archive",
            DesktopPlatform::LinuxX86_64,
            &[
                TarEntrySpec {
                    name: "mixtape-desktop",
                    typeflag: b'0',
                    mode: 0o755,
                    linkname: "",
                    data: b"bin",
                },
                TarEntrySpec {
                    name: "evil.sh",
                    typeflag: b'0',
                    mode: 0o755,
                    linkname: "",
                    data: b"#!/bin/sh",
                },
            ],
        );
        assert_malicious_archive_rejected(
            "unexpected path outside Mixtape.app",
            DesktopPlatform::MacosAarch64,
            &[
                TarEntrySpec {
                    name: "Mixtape.app/Contents/MacOS/mixtape-desktop",
                    typeflag: b'0',
                    mode: 0o755,
                    linkname: "",
                    data: b"bin",
                },
                TarEntrySpec {
                    name: "Other.app/evil",
                    typeflag: b'0',
                    mode: 0o755,
                    linkname: "",
                    data: b"evil",
                },
            ],
        );
    }

    #[test]
    fn malicious_tar_symlinks_hardlinks_fifos_and_pax_links_are_rejected() {
        assert_malicious_archive_rejected(
            "symlink entry",
            DesktopPlatform::LinuxX86_64,
            &[
                TarEntrySpec {
                    name: "mixtape-desktop",
                    typeflag: b'0',
                    mode: 0o755,
                    linkname: "",
                    data: b"bin",
                },
                TarEntrySpec {
                    name: "icon-512.png",
                    typeflag: b'2',
                    mode: 0o777,
                    linkname: "/etc/passwd",
                    data: b"",
                },
            ],
        );
        assert_malicious_archive_rejected(
            "hardlink entry",
            DesktopPlatform::LinuxX86_64,
            &[
                TarEntrySpec {
                    name: "mixtape-desktop",
                    typeflag: b'0',
                    mode: 0o755,
                    linkname: "",
                    data: b"bin",
                },
                TarEntrySpec {
                    name: "mixtape-passkey-helper",
                    typeflag: b'1',
                    mode: 0o755,
                    linkname: "mixtape-desktop",
                    data: b"",
                },
            ],
        );
        assert_malicious_archive_rejected(
            "fifo entry",
            DesktopPlatform::MacosAarch64,
            &[TarEntrySpec {
                name: "Mixtape.app/pipe",
                typeflag: b'6',
                mode: 0o600,
                linkname: "",
                data: b"",
            }],
        );
        assert_malicious_archive_rejected(
            "pax linkpath attack",
            DesktopPlatform::MacosAarch64,
            &[
                TarEntrySpec {
                    name: "PaxHeader",
                    typeflag: b'x',
                    mode: 0o644,
                    linkname: "",
                    data: b"24 linkpath=/etc/passwd\n",
                },
                TarEntrySpec {
                    name: "Mixtape.app/Contents/MacOS/mixtape-desktop",
                    typeflag: b'0',
                    mode: 0o755,
                    linkname: "",
                    data: b"bin",
                },
            ],
        );
    }

    #[cfg(unix)]
    #[test]
    fn linux_atomic_swap_updates_binary_helper_metadata_and_rolls_back_on_error() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let bin_dir = home.join(".local/bin");
        fs::create_dir_all(&bin_dir).unwrap();

        let exe_path = bin_dir.join("mixtape-desktop");
        let helper_path = bin_dir.join("mixtape-passkey-helper");
        fs::write(&exe_path, b"OLD-DESKTOP-BIN").unwrap();
        fs::write(&helper_path, b"OLD-HELPER-BIN").unwrap();
        fs::set_permissions(&exe_path, fs::Permissions::from_mode(0o755)).unwrap();
        fs::set_permissions(&helper_path, fs::Permissions::from_mode(0o755)).unwrap();

        let extract = tmp.path().join("extract");
        fs::create_dir_all(&extract).unwrap();
        fs::write(extract.join("mixtape-desktop"), b"NEW-DESKTOP-BIN").unwrap();
        fs::write(extract.join("mixtape-passkey-helper"), b"NEW-HELPER-BIN").unwrap();
        fs::write(
            extract.join("mixtape.desktop"),
            "[Desktop Entry]\nName=Mixtape\nExec=mixtape-desktop %u\n",
        )
        .unwrap();
        fs::write(extract.join("icon-512.png"), b"PNGDATA").unwrap();

        // 1. Simulated failure on the final `exe_path` rename MUST roll back helper too.
        let err = apply_linux_extracted_with_rename(
            &extract,
            &exe_path,
            &bin_dir,
            Some(&home),
            |src, dst| {
                if dst == exe_path {
                    Err(io::Error::new(io::ErrorKind::PermissionDenied, "injected"))
                } else {
                    fs::rename(src, dst)
                }
            },
        )
        .unwrap_err();
        assert!(err.contains("restored"), "{err}");
        assert_eq!(fs::read(&exe_path).unwrap(), b"OLD-DESKTOP-BIN");
        assert_eq!(fs::read(&helper_path).unwrap(), b"OLD-HELPER-BIN");
        // No leaked temp files.
        let bin_entries: Vec<_> = fs::read_dir(&bin_dir)
            .unwrap()
            .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
            .collect();
        assert_eq!(bin_entries.len(), 2, "leftover temp files: {bin_entries:?}");

        // 2. Successful atomic swap updates BOTH binaries (`0755`) and desktop metadata.
        apply_linux_extracted_with_rename(
            &extract,
            &exe_path,
            &bin_dir,
            Some(&home),
            |src, dst| fs::rename(src, dst),
        )
        .unwrap();
        assert_eq!(fs::read(&exe_path).unwrap(), b"NEW-DESKTOP-BIN");
        assert_eq!(fs::read(&helper_path).unwrap(), b"NEW-HELPER-BIN");
        assert_eq!(
            fs::metadata(&exe_path).unwrap().permissions().mode() & 0o777,
            0o755
        );
        assert_eq!(
            fs::metadata(&helper_path).unwrap().permissions().mode() & 0o777,
            0o755
        );
        let desktop_file = home.join(".local/share/applications/mixtape.desktop");
        if desktop_file.exists() {
            let text = fs::read_to_string(&desktop_file).unwrap();
            assert!(text.contains(&exe_path.to_string_lossy().into_owned()));
        }
        let bin_entries_after: Vec<_> = fs::read_dir(&bin_dir).unwrap().collect();
        assert_eq!(bin_entries_after.len(), 2);
    }

    #[cfg(unix)]
    #[test]
    fn macos_bundle_swap_replaces_atomically_and_rolls_back_on_error() {
        let tmp = tempfile::tempdir().unwrap();
        let apps = tmp.path().join("Applications");
        let bundle = apps.join("Mixtape.app");
        fs::create_dir_all(bundle.join("Contents/MacOS")).unwrap();
        fs::write(bundle.join("Contents/MacOS/mixtape-desktop"), b"OLD-MACOS").unwrap();
        fs::set_permissions(
            bundle.join("Contents/MacOS/mixtape-desktop"),
            fs::Permissions::from_mode(0o755),
        )
        .unwrap();

        // Detection works for valid `.app` bundle and refuses standalone dev binary.
        let detected = detect_install_target(
            &bundle.join("Contents/MacOS/mixtape-desktop"),
            DesktopPlatform::MacosAarch64,
            None,
        )
        .unwrap();
        assert_eq!(
            detected,
            InstallTarget::MacosAppBundle {
                bundle_path: fs::canonicalize(&bundle).unwrap(),
                parent_dir: fs::canonicalize(&apps).unwrap(),
                exe_path: fs::canonicalize(bundle.join("Contents/MacOS/mixtape-desktop")).unwrap(),
            }
        );

        let raw_bin = tmp.path().join("mixtape-desktop");
        fs::write(&raw_bin, b"DEV").unwrap();
        let raw_err =
            detect_install_target(&raw_bin, DesktopPlatform::MacosAarch64, None).unwrap_err();
        assert!(raw_err.contains("Mixtape.app bundle"), "{raw_err}");

        // 1. Simulated failure when moving staged `.app` into place restores old bundle.
        let extract1 = tmp.path().join("extract1");
        fs::create_dir_all(extract1.join("Mixtape.app/Contents/MacOS")).unwrap();
        fs::write(
            extract1.join("Mixtape.app/Contents/MacOS/mixtape-desktop"),
            b"NEW-MACOS",
        )
        .unwrap();
        let err = apply_macos_extracted_with_rename(&extract1, &bundle, &apps, |src, dst| {
            if dst == bundle {
                Err(io::Error::new(io::ErrorKind::PermissionDenied, "injected"))
            } else {
                fs::rename(src, dst)
            }
        })
        .unwrap_err();
        assert!(err.contains("restored previous version"), "{err}");
        assert_eq!(
            fs::read(bundle.join("Contents/MacOS/mixtape-desktop")).unwrap(),
            b"OLD-MACOS"
        );
        assert_eq!(fs::read_dir(&apps).unwrap().count(), 1);

        // 2. Successful swap replaces bundle and removes backup cleanly.
        let extract2 = tmp.path().join("extract2");
        fs::create_dir_all(extract2.join("Mixtape.app/Contents/MacOS")).unwrap();
        fs::write(
            extract2.join("Mixtape.app/Contents/MacOS/mixtape-desktop"),
            b"NEW-MACOS",
        )
        .unwrap();
        apply_macos_extracted_with_rename(&extract2, &bundle, &apps, |src, dst| {
            fs::rename(src, dst)
        })
        .unwrap();
        assert_eq!(
            fs::read(bundle.join("Contents/MacOS/mixtape-desktop")).unwrap(),
            b"NEW-MACOS"
        );
        assert_eq!(
            fs::metadata(bundle.join("Contents/MacOS/mixtape-desktop"))
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o755
        );
        assert_eq!(fs::read_dir(&apps).unwrap().count(), 1);
    }

    #[cfg(unix)]
    #[test]
    fn non_writable_install_dir_is_rejected_before_downloading_or_mutating() {
        // Skip only if running as root (UID 0 bypasses 0555 mode bits).
        if fs::metadata("/proc/self").is_ok_and(|m| {
            use std::os::unix::fs::MetadataExt as _;
            m.uid() == 0
        }) {
            return;
        }
        let tmp = tempfile::tempdir().unwrap();
        let ro_dir = tmp.path().join("readonly-bin");
        fs::create_dir_all(&ro_dir).unwrap();
        let exe = ro_dir.join("mixtape-desktop");
        fs::write(&exe, b"ORIGINAL").unwrap();
        fs::set_permissions(&exe, fs::Permissions::from_mode(0o755)).unwrap();
        fs::set_permissions(&ro_dir, fs::Permissions::from_mode(0o555)).unwrap();

        let detect_err =
            detect_install_target(&exe, DesktopPlatform::LinuxX86_64, None).unwrap_err();
        assert!(detect_err.contains("isn't writable"), "{detect_err}");

        // Even if someone passes a constructed InstallTarget directly to download_and_apply,
        // writability is checked BEFORE hitting the network (URL is unreachable, error is
        // writability — never network!).
        let target = InstallTarget::LinuxBinary {
            exe_path: exe.clone(),
            install_dir: ro_dir.clone(),
            home: None,
        };
        let release = ResolvedRelease {
            tag: "v0.9.9".to_owned(),
            download_base: "http://127.0.0.1:1".to_owned(),
            release_url: "https://github.com/n0mahd/mixtape/releases/tag/v0.9.9".to_owned(),
        };
        let apply_err = download_and_apply_from_release(
            &release,
            DesktopPlatform::LinuxX86_64,
            &target,
            MAX_ARCHIVE_BYTES,
            |_| {},
        )
        .unwrap_err();
        assert!(apply_err.contains("isn't writable"), "{apply_err}");
        assert_eq!(fs::read(&exe).unwrap(), b"ORIGINAL");

        // Restore write permission so tempfile cleanup succeeds.
        fs::set_permissions(&ro_dir, fs::Permissions::from_mode(0o755)).unwrap();
    }

    #[cfg(unix)]
    fn make_linux_test_archive() -> (Vec<u8>, String) {
        let bytes = build_tar_gz(&[
            TarEntrySpec {
                name: "mixtape-desktop",
                typeflag: b'0',
                mode: 0o755,
                linkname: "",
                data: b"UPDATED-DESKTOP-V0.2.0",
            },
            TarEntrySpec {
                name: "mixtape-passkey-helper",
                typeflag: b'0',
                mode: 0o755,
                linkname: "",
                data: b"UPDATED-HELPER-V0.2.0",
            },
        ]);
        let sha = sha256_hex(&bytes);
        (bytes, sha)
    }

    #[cfg(unix)]
    #[test]
    fn end_to_end_mock_release_verifies_sha256sums_and_applies_update() {
        let (archive_bytes, good_sha) = make_linux_test_archive();
        let asset = DesktopPlatform::LinuxX86_64.asset_name();
        let base_ok = spawn_mock_http(vec![
            (
                "/SHA256SUMS".into(),
                200,
                format!("{good_sha}  {asset}\n").into_bytes(),
            ),
            (format!("/{asset}"), 200, archive_bytes),
        ]);
        let tmp = tempfile::tempdir().unwrap();
        let bin_dir = tmp.path().join("bin");
        fs::create_dir_all(&bin_dir).unwrap();
        let exe = bin_dir.join("mixtape-desktop");
        fs::write(&exe, b"OLD-V0.1.0").unwrap();
        fs::set_permissions(&exe, fs::Permissions::from_mode(0o755)).unwrap();

        let target = InstallTarget::LinuxBinary {
            exe_path: exe.clone(),
            install_dir: bin_dir.clone(),
            home: Some(tmp.path().to_path_buf()),
        };
        let release_ok = ResolvedRelease {
            tag: "v0.2.0".to_owned(),
            download_base: base_ok,
            release_url: "https://github.com/n0mahd/mixtape/releases/tag/v0.2.0".to_owned(),
        };
        let mut stages = Vec::new();
        let outcome = download_and_apply_from_release(
            &release_ok,
            DesktopPlatform::LinuxX86_64,
            &target,
            MAX_ARCHIVE_BYTES,
            |s| stages.push(s),
        )
        .unwrap();
        assert_eq!(
            stages,
            vec![UpdateState::Downloading, UpdateState::Installing]
        );
        assert_eq!(outcome.version, "0.2.0");
        assert_eq!(outcome.sha256, good_sha);
        assert_eq!(fs::read(&exe).unwrap(), b"UPDATED-DESKTOP-V0.2.0");
        assert_eq!(
            fs::read(bin_dir.join("mixtape-passkey-helper")).unwrap(),
            b"UPDATED-HELPER-V0.2.0"
        );
        assert_eq!(fs::read_dir(&bin_dir).unwrap().count(), 2);
    }

    #[cfg(unix)]
    #[test]
    fn end_to_end_mock_release_fails_closed_on_bad_or_missing_sha256sums() {
        let (archive_bytes, good_sha) = make_linux_test_archive();
        let asset = DesktopPlatform::LinuxX86_64.asset_name();
        let tmp = tempfile::tempdir().unwrap();
        let bin_dir = tmp.path().join("bin");
        fs::create_dir_all(&bin_dir).unwrap();
        let exe = bin_dir.join("mixtape-desktop");
        fs::write(&exe, b"KEEP-EXISTING").unwrap();
        fs::set_permissions(&exe, fs::Permissions::from_mode(0o755)).unwrap();
        let target = InstallTarget::LinuxBinary {
            exe_path: exe.clone(),
            install_dir: bin_dir.clone(),
            home: Some(tmp.path().to_path_buf()),
        };

        let bad_sha = "0".repeat(64);
        let base_bad = spawn_mock_http(vec![
            (
                "/SHA256SUMS".into(),
                200,
                format!("{bad_sha}  {asset}\n").into_bytes(),
            ),
            (format!("/{asset}"), 200, archive_bytes),
        ]);
        let err_sha = download_and_apply_from_release(
            &ResolvedRelease {
                tag: "v0.3.0".to_owned(),
                download_base: base_bad,
                release_url: "https://github.com/n0mahd/mixtape/releases/tag/v0.3.0".to_owned(),
            },
            DesktopPlatform::LinuxX86_64,
            &target,
            MAX_ARCHIVE_BYTES,
            |_| {},
        )
        .unwrap_err();
        assert!(err_sha.contains("SHA-256 verification failed"), "{err_sha}");
        assert_eq!(fs::read(&exe).unwrap(), b"KEEP-EXISTING");
        assert_eq!(fs::read_dir(&bin_dir).unwrap().count(), 1);

        let base_missing = spawn_mock_http(vec![(
            "/SHA256SUMS".into(),
            200,
            format!("{good_sha}  other-asset.tar.gz\n").into_bytes(),
        )]);
        let err_missing = download_and_apply_from_release(
            &ResolvedRelease {
                tag: "v0.3.0".to_owned(),
                download_base: base_missing,
                release_url: "https://github.com/n0mahd/mixtape/releases/tag/v0.3.0".to_owned(),
            },
            DesktopPlatform::LinuxX86_64,
            &target,
            MAX_ARCHIVE_BYTES,
            |_| {},
        )
        .unwrap_err();
        assert!(err_missing.contains("SHA256SUMS"), "{err_missing}");
        assert_eq!(fs::read(&exe).unwrap(), b"KEEP-EXISTING");
    }

    #[test]
    fn release_override_and_redirect_parsing_enforces_https() {
        let gh = install::extract_release_from_effective_url(
            "https://github.com/n0mahd/mixtape/releases/tag/v0.1.5",
        )
        .unwrap();
        assert_eq!(gh.tag, "v0.1.5");
        assert_eq!(
            gh.download_base,
            "https://github.com/n0mahd/mixtape/releases/download/v0.1.5"
        );
        assert_eq!(
            gh.release_url,
            "https://github.com/n0mahd/mixtape/releases/tag/v0.1.5"
        );

        let ov = install::parse_release_override_url(
            "https://github.com/n0mahd/mixtape/releases/download/v0.2.1/",
        )
        .unwrap();
        assert_eq!(ov.tag, "v0.2.1");
        assert_eq!(
            ov.release_url,
            "https://github.com/n0mahd/mixtape/releases/tag/v0.2.1"
        );

        // Non-HTTPS override rejected.
        assert!(install::parse_release_override_url("http://127.0.0.1:8080/v0.2.1").is_err());
    }

    #[test]
    fn single_flight_and_restart_guards_prevent_concurrent_operations() {
        let tmp = tempfile::tempdir().unwrap();
        let mgr = UpdaterManager::new(tmp.path().to_path_buf());

        // Cannot restart before ReadyToRestart.
        assert!(mgr.begin_restart().is_err());

        // Simulate in-flight lock held -> manual check & install both fail cleanly.
        mgr.in_flight.store(true, AtomicOrdering::SeqCst);
        assert!(mgr.check_for_updates(false, |_| {}).is_err());
        assert!(mgr.install_update(|_| {}).is_err());
        // Quiet check returns cached status without erroring.
        assert!(mgr.check_for_updates(true, |_| {}).is_ok());
        mgr.in_flight.store(false, AtomicOrdering::SeqCst);

        // Stage ReadyToRestart -> begin_restart succeeds once, second concurrent call fails.
        {
            let mut inner = mgr.inner.lock().unwrap();
            inner.status.state = UpdateState::ReadyToRestart;
            inner.status.can_restart = true;
            inner.status.latest_version = Some("9.9.9".to_owned());
            inner.relaunch_target = Some(RelaunchTarget::LinuxExecutable(PathBuf::from(
                "/tmp/mixtape-desktop",
            )));
        }

        // Neither manual/quiet checks nor install_update may overwrite a staged ReadyToRestart.
        let mut callbacks = 0_usize;
        let st_check = mgr.check_for_updates(false, |_| callbacks += 1).unwrap();
        assert_eq!(st_check.state, UpdateState::ReadyToRestart);
        let st_quiet = mgr.check_for_updates(true, |_| callbacks += 1).unwrap();
        assert_eq!(st_quiet.state, UpdateState::ReadyToRestart);
        let st_install = mgr.install_update(|_| callbacks += 1).unwrap();
        assert_eq!(st_install.state, UpdateState::ReadyToRestart);
        assert_eq!(callbacks, 0);
        assert!(!mgr.in_flight.load(AtomicOrdering::SeqCst));

        let target = mgr.begin_restart().unwrap();
        assert_eq!(
            target,
            RelaunchTarget::LinuxExecutable(PathBuf::from("/tmp/mixtape-desktop"))
        );
        assert!(mgr.begin_restart().is_err());
        mgr.cancel_restart();
        assert!(mgr.begin_restart().is_ok());
    }

    #[cfg(unix)]
    #[test]
    fn macos_open_relaunch_checks_exit_status_and_reports_stderr() {
        let tmp = tempfile::tempdir().unwrap();
        let ok_open = tmp.path().join("open-ok");
        fs::write(&ok_open, "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(&ok_open, fs::Permissions::from_mode(0o755)).unwrap();

        let fail_open = tmp.path().join("open-fail");
        fs::write(
            &fail_open,
            "#!/bin/sh\necho 'LSOpenURLsWithRole() failed with error -10810' >&2\nexit 1\n",
        )
        .unwrap();
        fs::set_permissions(&fail_open, fs::Permissions::from_mode(0o755)).unwrap();

        let bundle = tmp.path().join("Mixtape.app");
        assert!(run_macos_open(&ok_open, &bundle).is_ok());
        let err = run_macos_open(&fail_open, &bundle).unwrap_err();
        assert!(
            err.contains("LSOpenURLsWithRole() failed with error -10810"),
            "{err}"
        );
    }

    #[cfg(unix)]
    #[test]
    fn system_tar_created_linux_and_macos_archives_extract_cleanly() {
        let Some(tar_bin) = crate::process::find_on_path("tar") else {
            return;
        };

        // 1. Linux archive created with system `tar -czf` (matching release.yml).
        let tmp = tempfile::tempdir().unwrap();
        let stage_linux = tmp.path().join("stage-linux");
        fs::create_dir_all(&stage_linux).unwrap();
        fs::write(stage_linux.join("mixtape-desktop"), b"ELF-DESKTOP").unwrap();
        fs::write(stage_linux.join("mixtape-passkey-helper"), b"ELF-HELPER").unwrap();
        fs::write(
            stage_linux.join("mixtape.desktop"),
            "[Desktop Entry]\nExec=mixtape-desktop %u\n",
        )
        .unwrap();
        fs::write(stage_linux.join("icon-512.png"), b"PNG").unwrap();

        let linux_tar = tmp.path().join("linux.tar.gz");
        let status = Command::new(&tar_bin)
            .env("COPYFILE_DISABLE", "1")
            .args([
                "-C",
                stage_linux.to_str().unwrap(),
                "-czf",
                linux_tar.to_str().unwrap(),
                "icon-512.png",
                "mixtape-desktop",
                "mixtape-passkey-helper",
                "mixtape.desktop",
            ])
            .status()
            .unwrap();
        assert!(status.success());

        let extract_linux = tmp.path().join("extract-linux");
        fs::create_dir_all(&extract_linux).unwrap();
        validate_and_extract_archive(&linux_tar, &extract_linux, DesktopPlatform::LinuxX86_64)
            .unwrap();
        assert_eq!(
            fs::read(extract_linux.join("mixtape-desktop")).unwrap(),
            b"ELF-DESKTOP"
        );
        assert_eq!(
            fs::read(extract_linux.join("mixtape-passkey-helper")).unwrap(),
            b"ELF-HELPER"
        );

        // 2. macOS `.app` bundle archive created with system `tar -czf` (matching release.yml).
        let stage_mac = tmp.path().join("stage-mac");
        let app = stage_mac.join("Mixtape.app");
        fs::create_dir_all(app.join("Contents/MacOS")).unwrap();
        fs::create_dir_all(app.join("Contents/Resources")).unwrap();
        fs::write(app.join("Contents/MacOS/mixtape-desktop"), b"MACHO-BIN").unwrap();
        fs::write(app.join("Contents/Info.plist"), b"<plist/>").unwrap();
        fs::write(app.join("Contents/Resources/icon.icns"), b"ICNS").unwrap();

        let mac_tar = tmp.path().join("macos.app.tar.gz");
        let status = Command::new(&tar_bin)
            .env("COPYFILE_DISABLE", "1")
            .args([
                "-C",
                stage_mac.to_str().unwrap(),
                "-czf",
                mac_tar.to_str().unwrap(),
                "Mixtape.app",
            ])
            .status()
            .unwrap();
        assert!(status.success());

        let extract_mac = tmp.path().join("extract-mac");
        fs::create_dir_all(&extract_mac).unwrap();
        validate_and_extract_archive(&mac_tar, &extract_mac, DesktopPlatform::MacosAarch64)
            .unwrap();
        assert_eq!(
            fs::read(extract_mac.join("Mixtape.app/Contents/MacOS/mixtape-desktop")).unwrap(),
            b"MACHO-BIN"
        );
    }
}
