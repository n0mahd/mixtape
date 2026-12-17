//! Fail-closed self-updater for Mixtape Hub and its `dist/` client build cache.
//!
//! Security boundary (`#![forbid(unsafe_code)]`, zero shell piping, zero telemetry):
//! - Production checks only `https://github.com/n0mahd/mixtape/releases/latest` and allows
//!   HTTPS redirects ONLY to `github.com/n0mahd/mixtape/releases/...`,
//!   `objects.githubusercontent.com`, and `release-assets.githubusercontent.com`. Never
//!   downgrades to `http://` and never follows redirects to arbitrary hosts.
//! - Optional `MIXTAPE_RELEASE_URL` override stays strictly pinned to its own origin and
//!   path prefix (HTTPS-only in production; loopback `http://127.0.0.1` / `http://localhost`
//!   permitted only under `#[cfg(test)]` or test helpers).
//! - Enforces hard byte caps (`256 KiB` for `SHA256SUMS`, `64 MiB` per `mxtp-*` binary)
//!   and request/connect timeouts.
//! - Verifies EVERY downloaded `mxtp-*` binary's exact SHA-256 against `SHA256SUMS` AND
//!   probes the host target's staged binary (`<staged> --version`) inside a private `0700`
//!   staging directory BEFORE moving anything into `<state_dir>/dist/` or replacing the
//!   running Hub binary.
//! - When `current_exe()` is read-only (Docker, `/usr/local/bin`, system package), staging
//!   `<state_dir>/dist/` for connected machines still succeeds cleanly without failing the
//!   update, reporting `restarting: false` and a calm `hub_managed_reason`.
//! - Core update logic ([`HubUpdater`]) takes no axum or `AppState` types; thin route
//!   handlers at the bottom enforce `Owner` session, CSRF, and fresh-tap
//!   `CONFIRM_HUB_UPDATE` passkey confirmation before calling into it.

use std::collections::BTreeMap;
use std::fmt::Write as _;
use std::fs::{self, File, OpenOptions};
use std::io::Write as _;
#[cfg(unix)]
use std::os::unix::fs::{DirBuilderExt as _, OpenOptionsExt as _, PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use axum::Json;
use axum::body::Bytes;
use axum::extract::State;
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use mixtape_core::release::CLIENT_TARGETS;
use mixtape_core::version::{current_version, is_newer, normalize_version_display, parse_semver};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

use crate::change::{self, Owner};
use crate::edit::{CONFIRM_HUB_UPDATE, writer};
use crate::ui_events::UiEvents;
use crate::{AppError, AppState};

/// Official GitHub releases endpoint for Mixtape Hub & `mxtp` binaries.
pub const GITHUB_RELEASES_LATEST: &str = "https://github.com/n0mahd/mixtape/releases/latest";
const GITHUB_RELEASE_TAG_PREFIX: &str = "https://github.com/n0mahd/mixtape/releases/tag/";
const GITHUB_RELEASE_DOWNLOAD_PREFIX: &str = "https://github.com/n0mahd/mixtape/releases/download/";

/// Hard cap on downloaded `SHA256SUMS` manifest (256 KiB).
pub const MAX_SHA256SUMS_BYTES: usize = 256 * 1024;
/// Hard cap on each downloaded `mxtp-*` binary (64 MiB).
pub const MAX_BINARY_BYTES: u64 = 64 * 1024 * 1024;
/// Maximum HTTP redirect hops followed during release resolution or asset download.
const MAX_REDIRECTS: usize = 5;
/// TCP/TLS connect timeout.
const CONNECT_TIMEOUT: Duration = Duration::from_secs(15);
/// Timeout for resolving `/releases/latest` or downloading `SHA256SUMS`.
const META_TIMEOUT: Duration = Duration::from_secs(20);
/// Timeout for downloading one `mxtp-*` binary.
const BINARY_TIMEOUT: Duration = Duration::from_secs(120);
/// Timeout for probing a staged host binary with `--version`.
const PROBE_TIMEOUT: Duration = Duration::from_secs(5);
/// Initial delay before the quiet background check runs after Hub startup.
pub const STARTUP_CHECK_DELAY: Duration = Duration::from_secs(15);
/// Interval between quiet background update checks (6 hours).
pub const CHECK_INTERVAL: Duration = Duration::from_hours(6);
/// Grace window allowing HTTP 200 JSON from `POST /updates/apply` to flush before restart.
const RESTART_FLUSH_DELAY: Duration = Duration::from_millis(300);

/// Lifecycle state of the Mixtape Hub self-updater.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum HubUpdateState {
    Idle,
    Checking,
    UpToDate,
    Available,
    Downloading,
    Applying,
    Restarting,
    Error,
}

/// Cached read-only snapshot of Hub self-updater state.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct HubUpdateStatus {
    pub state: HubUpdateState,
    pub current_version: String,
    pub latest_version: Option<String>,
    pub checked_at_unix: Option<u64>,
    pub can_self_update_hub: bool,
    pub can_stage_clients: bool,
    pub hub_managed_reason: Option<String>,
    pub staged_targets: Vec<String>,
    pub error: Option<String>,
}

/// Outcome of a successful [`HubUpdater::apply_update`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ApplyUpdateOutcome {
    pub restarting: bool,
    pub target_version: String,
    pub staged_targets: Vec<String>,
    pub hub_managed_reason: Option<String>,
    pub exec_path: Option<PathBuf>,
}

/// Failure modes returned by [`HubUpdater::apply_update`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ApplyError {
    /// Another apply is already running (single-flight lock).
    Busy(String),
    /// Validation, network, checksum, probe, or filesystem failure (fail-closed).
    Failed(String),
}

impl ApplyError {
    #[must_use]
    pub fn message(&self) -> &str {
        match self {
            Self::Busy(m) | Self::Failed(m) => m,
        }
    }
}

/// Resolved Mixtape release tag and asset download base URL.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ResolvedRelease {
    pub tag: String,
    pub version: String,
    pub download_base: reqwest::Url,
}

/// Where Hub release metadata and binaries are fetched from.
#[derive(Clone, Debug)]
pub enum ReleaseSource {
    /// Production GitHub Releases (`github.com/n0mahd/mixtape/releases/...`).
    GitHub,
    /// Explicit override (`MIXTAPE_RELEASE_URL`), strictly pinned to its own origin and
    /// path prefix.
    Override {
        /// Base URL without trailing slash (used for prefix pinning).
        base_url: reqwest::Url,
        /// Optional direct tag download directory (when `MIXTAPE_RELEASE_URL` already points
        /// to `.../releases/download/<tag>`).
        direct_tag: Option<String>,
    },
}

impl ReleaseSource {
    /// Reads `MIXTAPE_RELEASE_URL` if set; falls back to [`Self::GitHub`].
    ///
    /// Production builds strictly require `https://` for any override. Loopback `http://`
    /// is permitted only under `#[cfg(test)]`.
    ///
    /// # Errors
    /// Returns an error if `MIXTAPE_RELEASE_URL` is set to an invalid or disallowed URL.
    pub fn from_env() -> Result<Self, String> {
        let Ok(raw) = std::env::var("MIXTAPE_RELEASE_URL") else {
            return Ok(Self::GitHub);
        };
        if raw.trim().is_empty() {
            return Ok(Self::GitHub);
        }
        Self::parse_override(&raw, cfg!(test))
    }

    /// Parses an explicit release override URL.
    ///
    /// # Errors
    /// Rejects non-HTTPS URLs (unless `allow_loopback_http` is true and host is
    /// `127.0.0.1` or `localhost`), credentials, queries, fragments, or missing hosts.
    pub fn parse_override(raw: &str, allow_loopback_http: bool) -> Result<Self, String> {
        let trimmed = raw.trim().trim_end_matches('/');
        if trimmed.is_empty() || trimmed.chars().any(|c| c.is_control() || c.is_whitespace()) {
            return Err("MIXTAPE_RELEASE_URL isn't a valid URL.".to_owned());
        }
        let parsed = reqwest::Url::parse(trimmed)
            .map_err(|_| "MIXTAPE_RELEASE_URL isn't a valid URL.".to_owned())?;
        if !parsed.username().is_empty()
            || parsed.password().is_some()
            || parsed.query().is_some()
            || parsed.fragment().is_some()
        {
            return Err(
                "MIXTAPE_RELEASE_URL must not include credentials, queries, or fragments."
                    .to_owned(),
            );
        }
        let Some(host) = parsed.host_str() else {
            return Err("MIXTAPE_RELEASE_URL has no host.".to_owned());
        };
        let scheme_ok = match parsed.scheme() {
            "https" => true,
            "http" if allow_loopback_http && is_loopback_host(host) => true,
            _ => false,
        };
        if !scheme_ok {
            return Err("MIXTAPE_RELEASE_URL must use https://.".to_owned());
        }

        // Normalize `.../releases/latest` down to its root mirror URL.
        if let Some(stripped) = trimmed.strip_suffix("/releases/latest") {
            let root = reqwest::Url::parse(stripped)
                .map_err(|_| "MIXTAPE_RELEASE_URL isn't a valid URL.".to_owned())?;
            return Ok(Self::Override {
                base_url: root,
                direct_tag: None,
            });
        }

        // Detect direct tag download URL (`.../releases/download/<tag>`).
        if let Some((_, tag)) = trimmed.rsplit_once("/releases/download/")
            && is_safe_release_tag(tag)
        {
            return Ok(Self::Override {
                base_url: parsed,
                direct_tag: Some(tag.to_owned()),
            });
        }

        Ok(Self::Override {
            base_url: parsed,
            direct_tag: None,
        })
    }

    /// Validates a redirect or download URL against this source's strict allowlist.
    ///
    /// # Errors
    /// Rejects protocol downgrades (`http://`), credentials, fragments, and any host or
    /// path outside the allowlist.
    pub fn validate_download_url(&self, url: &reqwest::Url) -> Result<(), String> {
        if !url.username().is_empty() || url.password().is_some() || url.fragment().is_some() {
            return Err("Refusing release URL with credentials or fragment.".to_owned());
        }
        match self {
            Self::GitHub => validate_github_download_url(url),
            Self::Override { base_url, .. } => validate_override_url(url, base_url),
        }
    }

    /// Validates the redirect target of `/releases/latest` and extracts its tag and
    /// download base URL.
    ///
    /// # Errors
    /// Rejects any redirect outside the expected `/releases/tag/<safe_tag>` prefix.
    pub fn extract_latest_release(&self, target: &reqwest::Url) -> Result<ResolvedRelease, String> {
        if !target.username().is_empty()
            || target.password().is_some()
            || target.fragment().is_some()
        {
            return Err("Refusing release redirect with credentials or fragment.".to_owned());
        }
        match self {
            Self::GitHub => {
                if target.scheme() != "https" {
                    return Err(
                        "Refusing non-HTTPS redirect while checking for Mixtape updates."
                            .to_owned(),
                    );
                }
                let s = target.as_str();
                let rest = s.strip_prefix(GITHUB_RELEASE_TAG_PREFIX).ok_or_else(|| {
                    "Unexpected redirect target while checking for Mixtape updates.".to_owned()
                })?;
                let tag = rest.split(['?', '/', '#']).next().unwrap_or("");
                if !is_safe_release_tag(tag) {
                    return Err("Release tag isn't valid.".to_owned());
                }
                let download_base =
                    reqwest::Url::parse(&format!("{GITHUB_RELEASE_DOWNLOAD_PREFIX}{tag}"))
                        .map_err(|_| "Invalid release download URL.".to_owned())?;
                Ok(ResolvedRelease {
                    tag: tag.to_owned(),
                    version: normalize_version_display(tag),
                    download_base,
                })
            }
            Self::Override { base_url, .. } => {
                validate_override_url(target, base_url)?;
                let root = base_url.as_str().trim_end_matches('/');
                let tag_prefix = format!("{root}/releases/tag/");
                let rest = target.as_str().strip_prefix(&tag_prefix).ok_or_else(|| {
                    "Unexpected redirect target from release override server.".to_owned()
                })?;
                let tag = rest.split(['?', '/', '#']).next().unwrap_or("");
                if !is_safe_release_tag(tag) {
                    return Err("Release tag isn't valid.".to_owned());
                }
                let download_base = reqwest::Url::parse(&format!("{root}/releases/download/{tag}"))
                    .map_err(|_| "Invalid release download URL.".to_owned())?;
                Ok(ResolvedRelease {
                    tag: tag.to_owned(),
                    version: normalize_version_display(tag),
                    download_base,
                })
            }
        }
    }

    fn latest_check_url(&self) -> Result<reqwest::Url, String> {
        match self {
            Self::GitHub => reqwest::Url::parse(GITHUB_RELEASES_LATEST)
                .map_err(|_| "Invalid GitHub releases URL.".to_owned()),
            Self::Override { base_url, .. } => {
                let root = base_url.as_str().trim_end_matches('/');
                reqwest::Url::parse(&format!("{root}/releases/latest"))
                    .map_err(|_| "Invalid release override URL.".to_owned())
            }
        }
    }
}

fn is_loopback_host(host: &str) -> bool {
    host == "127.0.0.1" || host.eq_ignore_ascii_case("localhost")
}

fn is_safe_release_tag(tag: &str) -> bool {
    !tag.is_empty()
        && tag != "."
        && tag != ".."
        && tag
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'-' | b'_'))
}

/// Validates a production GitHub release download/redirect URL.
///
/// Strictly permits HTTPS (port 443 / default only) on:
/// - `github.com/n0mahd/mixtape/releases/...`
/// - `objects.githubusercontent.com/...`
/// - `release-assets.githubusercontent.com/...`
///
/// # Errors
/// Rejects non-HTTPS schemes, non-standard ports, missing hosts, or untrusted hosts/paths.
pub fn validate_github_download_url(url: &reqwest::Url) -> Result<(), String> {
    if url.scheme() != "https" {
        return Err("Refusing non-HTTPS release download URL.".to_owned());
    }
    if url.port().is_some_and(|p| p != 443) {
        return Err("Refusing release download URL with non-standard port.".to_owned());
    }
    let Some(host) = url.host_str() else {
        return Err("Release download URL has no host.".to_owned());
    };
    let host_lower = host.to_ascii_lowercase();
    let allowed = match host_lower.as_str() {
        "github.com" => url.path().starts_with("/n0mahd/mixtape/releases/"),
        "objects.githubusercontent.com" | "release-assets.githubusercontent.com" => true,
        _ => false,
    };
    if !allowed {
        return Err(format!(
            "Refusing release redirect to untrusted host {host_lower}."
        ));
    }
    Ok(())
}

fn validate_override_url(url: &reqwest::Url, base_url: &reqwest::Url) -> Result<(), String> {
    if url.scheme() != base_url.scheme() || url.origin() != base_url.origin() {
        return Err("Refusing redirect outside the configured release override origin.".to_owned());
    }
    let base_path = base_url.path().trim_end_matches('/');
    let url_path = url.path();
    let path_ok = if base_path.is_empty() {
        url_path.starts_with('/')
    } else {
        url_path == base_path
            || url_path
                .strip_prefix(base_path)
                .is_some_and(|rest| rest.starts_with('/'))
    };
    if !path_ok {
        return Err("Refusing redirect outside the configured release override path.".to_owned());
    }
    Ok(())
}

/// Whether background Hub update checks are disabled via `MIXTAPE_DISABLE_UPDATE_CHECK`.
#[must_use]
pub fn is_background_check_disabled() -> bool {
    std::env::var("MIXTAPE_DISABLE_UPDATE_CHECK").is_ok_and(|raw| {
        let v = raw.trim();
        v == "1" || v.eq_ignore_ascii_case("true") || v.eq_ignore_ascii_case("yes")
    })
}

/// Current host OS/arch target string matching `mxtp-<target>` release assets.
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
    CLIENT_TARGETS
        .into_iter()
        .find(|t| t.split_once('-') == Some((os, arch)))
}

/// How this running Hub binary can be updated on disk.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum HubSwapMode {
    /// `~/.local/lib/mixtape/versions/<sha16>/<bin_name>` behind a `<lib>/current` symlink
    /// (matching `mixtape-client/src/self_update.rs`).
    VersionedSymlink { lib_dir: PathBuf, bin_name: String },
    /// Standalone writable executable (for example `~/.local/bin/mxtp`) replaced via
    /// atomic sibling temp file + `rename`.
    AtomicInPlace { exe_path: PathBuf },
    /// Read-only / externally managed binary (Docker, `/usr/local/bin`, system package).
    /// Client `dist/` staging still works; only Hub self-replacement & restart are skipped.
    ManagedReadOnly { reason: String },
}

impl HubSwapMode {
    #[must_use]
    pub const fn can_self_update(&self) -> bool {
        !matches!(self, Self::ManagedReadOnly { .. })
    }

    #[must_use]
    pub fn managed_reason(&self) -> Option<String> {
        match self {
            Self::ManagedReadOnly { reason } => Some(reason.clone()),
            Self::VersionedSymlink { .. } | Self::AtomicInPlace { .. } => None,
        }
    }
}

fn random_suffix() -> String {
    let mut bytes = [0_u8; 8];
    let _ = getrandom::fill(&mut bytes);
    bytes.iter().fold(String::with_capacity(16), |mut s, b| {
        let _ = write!(s, "{b:02x}");
        s
    })
}

fn probe_dir_writable(dir: &Path) -> Result<(), String> {
    let meta = fs::symlink_metadata(dir)
        .map_err(|e| format!("Couldn't inspect {}: {e}", dir.display()))?;
    if meta.file_type().is_symlink() || !meta.is_dir() {
        return Err(format!("{} isn't a regular directory.", dir.display()));
    }
    let probe = dir.join(format!(".mixtape-hub-probe-{}", random_suffix()));
    let mut opts = OpenOptions::new();
    opts.write(true).create_new(true);
    #[cfg(unix)]
    opts.mode(0o600);
    match opts.open(&probe) {
        Ok(file) => {
            drop(file);
            let _ = fs::remove_file(&probe);
            Ok(())
        }
        Err(_) => Err(format!(
            "Mixtape Hub is installed in {}, which isn't writable by this account (for example, Docker or a system package). Client builds for your machines will still be staged.",
            dir.display()
        )),
    }
}

/// Detects how `exe_path` can be swapped on disk without using `unsafe` or guessing mode bits.
#[must_use]
pub fn detect_hub_swap_mode(exe_path: &Path, host_target: Option<&str>) -> HubSwapMode {
    if host_target.is_none() {
        return HubSwapMode::ManagedReadOnly {
            reason: "In-place Hub updates aren't supported on this OS or architecture. Client builds for your machines can still be staged.".to_owned(),
        };
    }
    let Ok(real_exe) = fs::canonicalize(exe_path) else {
        return HubSwapMode::ManagedReadOnly {
            reason: "Couldn't resolve the running Hub binary path; Hub self-restart is disabled. Client builds for your machines will still be staged.".to_owned(),
        };
    };
    let Ok(meta) = fs::symlink_metadata(&real_exe) else {
        return HubSwapMode::ManagedReadOnly {
            reason: "Couldn't inspect the running Hub binary; Hub self-restart is disabled."
                .to_owned(),
        };
    };
    if meta.file_type().is_symlink() || !meta.file_type().is_file() {
        return HubSwapMode::ManagedReadOnly {
            reason: "The running Hub binary isn't a regular file; Hub self-restart is disabled."
                .to_owned(),
        };
    }

    // Check for versioned symlink layout (`<lib>/versions/<sha16>/<bin_name>` + `<lib>/current`).
    if let Some(ver_dir) = real_exe.parent()
        && let Some(versions_dir) = ver_dir.parent()
        && versions_dir.file_name().is_some_and(|n| n == "versions")
        && let Some(lib_dir) = versions_dir.parent()
        && fs::symlink_metadata(lib_dir.join("current")).is_ok_and(|m| m.file_type().is_symlink())
        && let Some(bin_name) = real_exe.file_name().and_then(|n| n.to_str())
        && probe_dir_writable(versions_dir).is_ok()
        && probe_dir_writable(lib_dir).is_ok()
    {
        return HubSwapMode::VersionedSymlink {
            lib_dir: lib_dir.to_path_buf(),
            bin_name: bin_name.to_owned(),
        };
    }

    let Some(parent) = real_exe.parent() else {
        return HubSwapMode::ManagedReadOnly {
            reason: "Couldn't determine the Hub binary's install directory.".to_owned(),
        };
    };
    match probe_dir_writable(parent) {
        Ok(()) => HubSwapMode::AtomicInPlace { exe_path: real_exe },
        Err(reason) => HubSwapMode::ManagedReadOnly { reason },
    }
}

fn can_stage_in_state_dir(state_dir: Option<&Path>) -> bool {
    let Some(state) = state_dir else {
        return false;
    };
    let dist = state.join("dist");
    if dist.exists() {
        probe_dir_writable(&dist).is_ok()
    } else {
        probe_dir_writable(state).is_ok()
    }
}

/// Parses a `SHA256SUMS` file into `filename -> lowercase_64_hex_sha256`.
///
/// Strictly requires two whitespace-separated fields (`<64-hex> <name>` or `<64-hex> *<name>`)
/// and ignores comments and blank lines.
#[must_use]
pub fn parse_sha256sums(text: &str) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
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
        if !normalized.is_empty() {
            out.insert(normalized.to_owned(), digest.to_ascii_lowercase());
        }
    }
    out
}

/// RAII private `0700` staging directory removed unconditionally on drop.
struct TempDirGuard {
    path: PathBuf,
}

impl TempDirGuard {
    fn create_private_in(parent: &Path, prefix: &str) -> Result<Self, String> {
        let path = parent.join(format!(".{prefix}-{}", random_suffix()));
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

struct ApplyingGuard<'a> {
    flag: &'a AtomicBool,
    disarmed: bool,
}

impl<'a> ApplyingGuard<'a> {
    fn new(flag: &'a AtomicBool) -> Self {
        Self {
            flag,
            disarmed: false,
        }
    }

    /// Keeps `applying` latched as `true` on drop (used once an in-place restart has been
    /// committed so no concurrent `apply_update` or `check_latest` can run during the flush
    /// and shutdown window).
    fn disarm(&mut self) {
        self.disarmed = true;
    }
}

impl Drop for ApplyingGuard<'_> {
    fn drop(&mut self) {
        if !self.disarmed {
            self.flag.store(false, Ordering::SeqCst);
        }
    }
}

const fn is_apply_or_restart_state(state: HubUpdateState) -> bool {
    matches!(
        state,
        HubUpdateState::Downloading | HubUpdateState::Applying | HubUpdateState::Restarting
    )
}

fn now_unix() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

fn build_http_client(current_ver: &str) -> Result<reqwest::Client, String> {
    reqwest::Client::builder()
        .user_agent(format!("mixtape-hub/{current_ver}"))
        .connect_timeout(CONNECT_TIMEOUT)
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .map_err(|e| format!("Couldn't initialize HTTP client: {e}"))
}

async fn fetch_allowlisted(
    client: &reqwest::Client,
    start_url: reqwest::Url,
    source: &ReleaseSource,
    timeout: Duration,
) -> Result<reqwest::Response, String> {
    let mut url = start_url;
    source.validate_download_url(&url)?;
    for _ in 0..=MAX_REDIRECTS {
        let res = client
            .get(url.clone())
            .timeout(timeout)
            .send()
            .await
            .map_err(|e| format!("Couldn't reach release server: {e}"))?;
        let status = res.status();
        if matches!(
            status,
            reqwest::StatusCode::MOVED_PERMANENTLY
                | reqwest::StatusCode::FOUND
                | reqwest::StatusCode::SEE_OTHER
                | reqwest::StatusCode::TEMPORARY_REDIRECT
                | reqwest::StatusCode::PERMANENT_REDIRECT
        ) {
            let loc = res
                .headers()
                .get(reqwest::header::LOCATION)
                .and_then(|v| v.to_str().ok())
                .ok_or_else(|| {
                    "Release server sent a redirect without a Location header.".to_owned()
                })?;
            let next = url
                .join(loc)
                .map_err(|_| "Release server sent an invalid redirect URL.".to_owned())?;
            source.validate_download_url(&next)?;
            url = next;
            continue;
        }
        if !status.is_success() {
            return Err(format!("Release server returned HTTP {}.", status.as_u16()));
        }
        return Ok(res);
    }
    Err("Too many redirects while downloading Mixtape release.".to_owned())
}

async fn resolve_latest_release(
    client: &reqwest::Client,
    source: &ReleaseSource,
) -> Result<ResolvedRelease, String> {
    if let ReleaseSource::Override {
        base_url,
        direct_tag: Some(tag),
    } = source
    {
        return Ok(ResolvedRelease {
            tag: tag.clone(),
            version: normalize_version_display(tag),
            download_base: base_url.clone(),
        });
    }
    let start = source.latest_check_url()?;
    let res = client
        .get(start.clone())
        .timeout(META_TIMEOUT)
        .send()
        .await
        .map_err(|e| format!("Couldn't check for Mixtape updates: {e}"))?;
    let status = res.status();
    if matches!(
        status,
        reqwest::StatusCode::MOVED_PERMANENTLY
            | reqwest::StatusCode::FOUND
            | reqwest::StatusCode::SEE_OTHER
            | reqwest::StatusCode::TEMPORARY_REDIRECT
            | reqwest::StatusCode::PERMANENT_REDIRECT
    ) {
        let loc = res
            .headers()
            .get(reqwest::header::LOCATION)
            .and_then(|v| v.to_str().ok())
            .ok_or_else(|| {
                "Release server sent a redirect without a Location header.".to_owned()
            })?;
        let target = start
            .join(loc)
            .map_err(|_| "Release server sent an invalid redirect URL.".to_owned())?;
        return source.extract_latest_release(&target);
    }
    Err(format!(
        "Couldn't resolve latest Mixtape release (HTTP {}).",
        status.as_u16()
    ))
}

async fn read_text_capped(mut res: reqwest::Response, max_bytes: usize) -> Result<String, String> {
    let expected_len = res.content_length();
    if let Some(cl) = expected_len
        && cl > max_bytes as u64
    {
        return Err("SHA256SUMS exceeded the maximum allowed size.".to_owned());
    }
    let mut buf = Vec::new();
    while let Some(chunk) = res
        .chunk()
        .await
        .map_err(|e| format!("Couldn't read SHA256SUMS: {e}"))?
    {
        if buf.len().saturating_add(chunk.len()) > max_bytes {
            return Err("SHA256SUMS exceeded the maximum allowed size.".to_owned());
        }
        buf.extend_from_slice(&chunk);
    }
    if let Some(cl) = expected_len
        && buf.len() as u64 != cl
    {
        return Err("SHA256SUMS download was truncated.".to_owned());
    }
    String::from_utf8(buf).map_err(|_| "SHA256SUMS wasn't valid UTF-8.".to_owned())
}

async fn download_binary_verified(
    mut res: reqwest::Response,
    dest: &Path,
    expected_sha256: &str,
    max_bytes: u64,
    asset_name: &str,
) -> Result<(), String> {
    let expected_len = res.content_length();
    if let Some(cl) = expected_len
        && cl > max_bytes
    {
        return Err(format!("{asset_name} exceeded the maximum allowed size."));
    }
    let mut opts = OpenOptions::new();
    opts.write(true).create_new(true);
    #[cfg(unix)]
    opts.mode(0o600);
    let mut file = opts
        .open(dest)
        .map_err(|e| format!("Couldn't create staging file {}: {e}", dest.display()))?;

    let mut hasher = Sha256::new();
    let mut written: u64 = 0;
    let stream_res: Result<(), String> = async {
        while let Some(chunk) = res
            .chunk()
            .await
            .map_err(|e| format!("Couldn't download {asset_name}: {e}"))?
        {
            written = written.saturating_add(chunk.len() as u64);
            if written > max_bytes {
                return Err(format!("{asset_name} exceeded the maximum allowed size."));
            }
            hasher.update(&chunk);
            file.write_all(&chunk)
                .map_err(|e| format!("Couldn't write {asset_name}: {e}"))?;
        }
        if written == 0 {
            return Err(format!("{asset_name} download was empty."));
        }
        if let Some(cl) = expected_len
            && written != cl
        {
            return Err(format!("{asset_name} download was truncated."));
        }
        file.flush()
            .and_then(|()| file.sync_all())
            .map_err(|e| format!("Couldn't flush {asset_name}: {e}"))?;
        Ok(())
    }
    .await;

    drop(file);
    if let Err(err) = stream_res {
        let _ = fs::remove_file(dest);
        return Err(err);
    }

    let actual = hasher
        .finalize()
        .iter()
        .fold(String::with_capacity(64), |mut s, b| {
            let _ = write!(s, "{b:02x}");
            s
        });
    if actual != expected_sha256 {
        let _ = fs::remove_file(dest);
        return Err(format!(
            "SHA-256 verification failed for {asset_name}; nothing was installed."
        ));
    }

    #[cfg(unix)]
    fs::set_permissions(dest, fs::Permissions::from_mode(0o755))
        .map_err(|e| format!("Couldn't mark {asset_name} executable: {e}"))?;
    Ok(())
}

/// Probes `<staged> --version` with a bounded timeout before replacing anything.
async fn probe_staged_binary(staged: &Path) -> Result<String, String> {
    let mut attempts = 0_u8;
    let out = loop {
        let mut cmd = tokio::process::Command::new(staged);
        cmd.arg("--version")
            .stdin(Stdio::null())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .kill_on_drop(true);
        match tokio::time::timeout(PROBE_TIMEOUT, cmd.output()).await {
            Ok(Ok(out)) => break out,
            Ok(Err(e)) if e.kind() == std::io::ErrorKind::ExecutableFileBusy && attempts < 5 => {
                // On Linux, a concurrent fork() in another thread can momentarily inherit
                // the writable staging fd before its execve() closes O_CLOEXEC fds (ETXTBSY).
                attempts += 1;
                tokio::time::sleep(Duration::from_millis(25)).await;
            }
            Ok(Err(e)) => {
                return Err(format!(
                    "Downloaded binary couldn't run --version ({e}); nothing was replaced."
                ));
            }
            Err(_) => {
                return Err(
                    "Downloaded binary timed out during --version check; nothing was replaced."
                        .to_owned(),
                );
            }
        }
    };
    if !out.status.success() {
        return Err(format!(
            "Downloaded binary failed --version (exit {}); nothing was replaced.",
            out.status
        ));
    }
    let stdout = String::from_utf8(out.stdout).map_err(|_| {
        "Downloaded binary returned non-UTF-8 --version output; nothing was replaced.".to_owned()
    })?;
    let trimmed = stdout.trim();
    if !trimmed.starts_with("mxtp ") {
        return Err(
            "Downloaded binary returned unexpected --version output; nothing was replaced."
                .to_owned(),
        );
    }
    Ok(trimmed.to_owned())
}

fn copy_atomic_executable(src: &Path, dest: &Path, tmp_prefix: &str) -> Result<(), String> {
    let Some(parent) = dest.parent() else {
        return Err(format!("{} has no parent directory.", dest.display()));
    };
    let tmp = parent.join(format!(".{tmp_prefix}.new.{}", random_suffix()));
    let mut opts = OpenOptions::new();
    opts.write(true).create_new(true);
    #[cfg(unix)]
    opts.mode(0o755);
    let mut dst_file = opts
        .open(&tmp)
        .map_err(|e| format!("Couldn't open {}: {e}", tmp.display()))?;
    let copy_res = File::open(src)
        .and_then(|mut src_file| std::io::copy(&mut src_file, &mut dst_file))
        .and_then(|_| dst_file.flush())
        .and_then(|()| dst_file.sync_all());
    drop(dst_file);
    if let Err(e) = copy_res {
        let _ = fs::remove_file(&tmp);
        return Err(format!("Couldn't stage {}: {e}", dest.display()));
    }
    #[cfg(unix)]
    if let Err(e) = fs::set_permissions(&tmp, fs::Permissions::from_mode(0o755)) {
        let _ = fs::remove_file(&tmp);
        return Err(format!(
            "Couldn't set permissions on {}: {e}",
            tmp.display()
        ));
    }
    if let Err(e) = fs::rename(&tmp, dest) {
        let _ = fs::remove_file(&tmp);
        return Err(format!("Couldn't install {}: {e}", dest.display()));
    }
    Ok(())
}

#[cfg(unix)]
fn atomic_symlink(target: &Path, link_path: &Path) -> Result<(), String> {
    let Some(parent) = link_path.parent() else {
        return Err(format!("{} has no parent directory.", link_path.display()));
    };
    let tmp = parent.join(format!(".link.new.{}", random_suffix()));
    symlink(target, &tmp).map_err(|e| format!("Couldn't create symlink {}: {e}", tmp.display()))?;
    if let Err(e) = fs::rename(&tmp, link_path) {
        let _ = fs::remove_file(&tmp);
        return Err(format!(
            "Couldn't update symlink {}: {e}",
            link_path.display()
        ));
    }
    Ok(())
}

fn install_hub_binary(
    mode: &HubSwapMode,
    staged_host_bin: &Path,
    sha256: &str,
) -> Result<Option<PathBuf>, String> {
    match mode {
        HubSwapMode::ManagedReadOnly { .. } => Ok(None),
        HubSwapMode::AtomicInPlace { exe_path } => {
            copy_atomic_executable(staged_host_bin, exe_path, "mxtp")?;
            Ok(Some(exe_path.clone()))
        }
        HubSwapMode::VersionedSymlink { lib_dir, bin_name } => {
            #[cfg(unix)]
            {
                let sha16 = sha256.get(..16).unwrap_or(sha256);
                let ver_dir = lib_dir.join("versions").join(sha16);
                fs::create_dir_all(&ver_dir).map_err(|e| {
                    format!("Couldn't create version folder {}: {e}", ver_dir.display())
                })?;
                let dest_bin = ver_dir.join(bin_name);
                copy_atomic_executable(staged_host_bin, &dest_bin, bin_name)?;
                let complete = ver_dir.join(".install-complete");
                let _ = mixtape_fs::atomic::write_atomic(&complete, b"ok\n", Some(0o644));
                let current_link = lib_dir.join("current");
                if let Ok(prev_target) = fs::read_link(&current_link) {
                    let _ = atomic_symlink(&prev_target, &lib_dir.join("previous"));
                }
                let rel_target = PathBuf::from("versions").join(sha16).join(bin_name);
                atomic_symlink(&rel_target, &current_link)?;
                Ok(Some(current_link))
            }
            #[cfg(not(unix))]
            {
                let _ = (lib_dir, bin_name, staged_host_bin, sha256);
                Ok(None)
            }
        }
    }
}

/// Shared, axum-free Hub self-updater engine.
#[derive(Debug)]
pub struct HubUpdater {
    current_version: String,
    host_target: Option<&'static str>,
    state_dir: Option<PathBuf>,
    current_exe: Option<PathBuf>,
    source: Result<ReleaseSource, String>,
    ui_events: UiEvents,
    restart_tx: Mutex<Option<tokio::sync::watch::Sender<Option<PathBuf>>>>,
    status: Mutex<HubUpdateStatus>,
    applying: AtomicBool,
    max_binary_bytes: u64,
}

impl HubUpdater {
    /// Constructs the production updater engine from the current executable, state folder,
    /// `MIXTAPE_VERSION`, and optional `MIXTAPE_RELEASE_URL`.
    #[must_use]
    pub fn new(state_dir: Option<PathBuf>, ui_events: UiEvents) -> Self {
        let current_ver = normalize_version_display(current_version());
        let host_target = this_target();
        let current_exe = std::env::current_exe().ok();
        let source = ReleaseSource::from_env();
        Self::with_parts(
            current_ver,
            host_target,
            state_dir,
            current_exe,
            source,
            ui_events,
            MAX_BINARY_BYTES,
        )
    }

    /// Parameterized constructor for tests (allows injecting version, exe path, mock release
    /// source, and binary size cap without touching global env vars or real binaries).
    #[cfg(any(test, feature = "testing"))]
    #[doc(hidden)]
    #[must_use]
    pub fn for_testing(
        current_version: &str,
        host_target: Option<&'static str>,
        state_dir: Option<PathBuf>,
        current_exe: Option<PathBuf>,
        source: ReleaseSource,
        ui_events: UiEvents,
    ) -> Self {
        Self::with_parts(
            normalize_version_display(current_version),
            host_target,
            state_dir,
            current_exe,
            Ok(source),
            ui_events,
            MAX_BINARY_BYTES,
        )
    }

    fn with_parts(
        current_version: String,
        host_target: Option<&'static str>,
        state_dir: Option<PathBuf>,
        current_exe: Option<PathBuf>,
        source: Result<ReleaseSource, String>,
        ui_events: UiEvents,
        max_binary_bytes: u64,
    ) -> Self {
        let swap_mode = current_exe.as_deref().map_or_else(
            || HubSwapMode::ManagedReadOnly {
                reason: "Couldn't locate the running Hub binary; Hub self-restart is disabled."
                    .to_owned(),
            },
            |exe| detect_hub_swap_mode(exe, host_target),
        );
        let initial = HubUpdateStatus {
            state: HubUpdateState::Idle,
            current_version: current_version.clone(),
            latest_version: None,
            checked_at_unix: None,
            can_self_update_hub: swap_mode.can_self_update(),
            can_stage_clients: can_stage_in_state_dir(state_dir.as_deref()),
            hub_managed_reason: swap_mode.managed_reason(),
            staged_targets: Vec::new(),
            error: None,
        };
        Self {
            current_version,
            host_target,
            state_dir,
            current_exe,
            source,
            ui_events,
            restart_tx: Mutex::new(None),
            status: Mutex::new(initial),
            applying: AtomicBool::new(false),
            max_binary_bytes,
        }
    }

    /// Attaches the Hub's in-place restart signal channel (`mixtape-hub` receives
    /// `Some(exec_path)` after graceful shutdown and calls `CommandExt::exec`).
    pub fn set_restart_sender(&self, tx: tokio::sync::watch::Sender<Option<PathBuf>>) {
        let mut guard = self
            .restart_tx
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        *guard = Some(tx);
    }

    /// Current cached snapshot (zero network I/O, zero catalog reads).
    #[must_use]
    pub fn status(&self) -> HubUpdateStatus {
        self.status
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }

    /// Current stamped Hub version string.
    #[must_use]
    pub fn current_version(&self) -> &str {
        &self.current_version
    }

    fn swap_mode(&self) -> HubSwapMode {
        self.current_exe.as_deref().map_or_else(
            || HubSwapMode::ManagedReadOnly {
                reason: "Couldn't locate the running Hub binary; Hub self-restart is disabled."
                    .to_owned(),
            },
            |exe| detect_hub_swap_mode(exe, self.host_target),
        )
    }

    fn update_status(&self, f: impl FnOnce(&mut HubUpdateStatus)) -> HubUpdateStatus {
        let mut guard = self
            .status
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        f(&mut guard);
        guard.clone()
    }

    fn refresh_capabilities(&self, st: &mut HubUpdateStatus) {
        let swap = self.swap_mode();
        st.can_self_update_hub = swap.can_self_update();
        st.can_stage_clients = can_stage_in_state_dir(self.state_dir.as_deref());
        st.hub_managed_reason = swap.managed_reason();
    }

    fn has_restart_sender(&self) -> bool {
        self.restart_tx
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .is_some()
    }

    /// Checks for a newer Mixtape release.
    ///
    /// When `quiet` is `true` (background timer), a transient network failure is logged
    /// without clobbering an existing `Available` status with `Error`. Whenever a newly
    /// available version is discovered, bumps `ui_events` so open tabs display the update
    /// button immediately without reloading.
    pub async fn check_latest(&self, quiet: bool) -> HubUpdateStatus {
        let prev = self.status();
        if self.applying.load(Ordering::SeqCst) || is_apply_or_restart_state(prev.state) {
            return prev;
        }
        if !quiet {
            let mut skipped = false;
            let st = self.update_status(|st| {
                if self.applying.load(Ordering::SeqCst) || is_apply_or_restart_state(st.state) {
                    skipped = true;
                    return;
                }
                self.refresh_capabilities(st);
                st.state = HubUpdateState::Checking;
                st.error = None;
            });
            if skipped {
                return st;
            }
        }

        let resolved = match &self.source {
            Ok(source) => match build_http_client(&self.current_version) {
                Ok(client) => resolve_latest_release(&client, source).await,
                Err(e) => Err(e),
            },
            Err(e) => Err(e.clone()),
        };

        let checked_at = now_unix();
        match resolved {
            Ok(rel) => {
                let newer = is_newer(&self.current_version, &rel.version);
                let next_state = if newer {
                    HubUpdateState::Available
                } else {
                    HubUpdateState::UpToDate
                };
                let became_available = newer
                    && (prev.state != HubUpdateState::Available
                        || prev.latest_version.as_deref() != Some(rel.version.as_str()));
                let mut updated = false;
                let st = self.update_status(|st| {
                    if self.applying.load(Ordering::SeqCst) || is_apply_or_restart_state(st.state) {
                        return;
                    }
                    self.refresh_capabilities(st);
                    st.state = next_state;
                    st.latest_version = Some(rel.version.clone());
                    st.checked_at_unix = Some(checked_at);
                    st.error = None;
                    updated = true;
                });
                if updated && became_available {
                    self.ui_events.bump();
                }
                st
            }
            Err(err) => {
                if quiet {
                    tracing::debug!("background hub update check failed: {err}");
                    self.update_status(|st| {
                        if self.applying.load(Ordering::SeqCst)
                            || is_apply_or_restart_state(st.state)
                            || st.state == HubUpdateState::Available
                        {
                            return;
                        }
                        self.refresh_capabilities(st);
                        st.checked_at_unix = Some(checked_at);
                    })
                } else {
                    self.update_status(|st| {
                        if self.applying.load(Ordering::SeqCst)
                            || is_apply_or_restart_state(st.state)
                        {
                            return;
                        }
                        self.refresh_capabilities(st);
                        st.state = HubUpdateState::Error;
                        st.checked_at_unix = Some(checked_at);
                        st.error = Some(err);
                    })
                }
            }
        }
    }

    /// Fail-closed download, SHA-256 verification, `--version` probe, atomic `<state_dir>/dist/`
    /// staging, and (when writable) atomic Hub binary swap + restart scheduling.
    ///
    /// # Errors
    /// Returns [`ApplyError::Busy`] if another apply is already running, or
    /// [`ApplyError::Failed`] on any security, checksum, probe, or filesystem error (leaving
    /// `dist/` and the running Hub binary untouched).
    pub async fn apply_update(&self) -> Result<ApplyUpdateOutcome, ApplyError> {
        if self
            .applying
            .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
            .is_err()
        {
            return Err(ApplyError::Busy(
                "An update is already in progress.".to_owned(),
            ));
        }
        let mut guard = ApplyingGuard::new(&self.applying);

        let result = self.run_apply_inner().await;
        match result {
            Ok(outcome) => {
                if outcome.restarting {
                    guard.disarm();
                }
                self.ui_events.bump();
                Ok(outcome)
            }
            Err(err) => {
                self.update_status(|st| {
                    self.refresh_capabilities(st);
                    st.state = HubUpdateState::Error;
                    st.error = Some(err.clone());
                });
                Err(ApplyError::Failed(err))
            }
        }
    }

    async fn fetch_verified_targets(
        &self,
        client: &reqwest::Client,
        source: &ReleaseSource,
        resolved: &ResolvedRelease,
        swap_mode: &HubSwapMode,
        staging_dir: &Path,
    ) -> Result<Vec<(&'static str, PathBuf, String)>, String> {
        let download_root = resolved.download_base.as_str().trim_end_matches('/');
        let sums_url = reqwest::Url::parse(&format!("{download_root}/SHA256SUMS"))
            .map_err(|_| "Invalid SHA256SUMS URL.".to_owned())?;
        let sums_res = fetch_allowlisted(client, sums_url, source, META_TIMEOUT).await?;
        let sums_text = read_text_capped(sums_res, MAX_SHA256SUMS_BYTES).await?;
        let sums = parse_sha256sums(&sums_text);

        let mut targets_to_fetch: Vec<(&'static str, String, String)> = Vec::new();
        for target in CLIENT_TARGETS {
            let asset = format!("mxtp-{target}");
            if let Some(expected_sha) = sums.get(&asset) {
                targets_to_fetch.push((target, asset, expected_sha.clone()));
            }
        }
        if targets_to_fetch.is_empty() {
            return Err(
                "Release SHA256SUMS doesn't list any mxtp binaries; nothing was installed."
                    .to_owned(),
            );
        }
        if swap_mode.can_self_update()
            && let Some(host) = self.host_target
            && !targets_to_fetch.iter().any(|(t, _, _)| *t == host)
        {
            return Err(format!(
                "Release SHA256SUMS is missing the mxtp-{host} binary for this hub; nothing was installed."
            ));
        }

        let mut verified = Vec::with_capacity(targets_to_fetch.len());
        for (target, asset, expected_sha) in targets_to_fetch {
            let asset_url = reqwest::Url::parse(&format!("{download_root}/{asset}"))
                .map_err(|_| format!("Invalid download URL for {asset}."))?;
            let res = fetch_allowlisted(client, asset_url, source, BINARY_TIMEOUT).await?;
            let staged_path = staging_dir.join(&asset);
            download_binary_verified(
                res,
                &staged_path,
                &expected_sha,
                self.max_binary_bytes,
                &asset,
            )
            .await?;
            verified.push((target, staged_path, expected_sha));
        }
        Ok(verified)
    }

    async fn run_apply_inner(&self) -> Result<ApplyUpdateOutcome, String> {
        let state_dir = self
            .state_dir
            .as_deref()
            .ok_or_else(|| "This hub is read-only and cannot stage updates.".to_owned())?;
        let source = self.source.as_ref().map_err(Clone::clone)?;
        let client = build_http_client(&self.current_version)?;

        let swap_mode = self.swap_mode();
        self.update_status(|st| {
            self.refresh_capabilities(st);
            st.state = HubUpdateState::Downloading;
            st.error = None;
        });

        let resolved = resolve_latest_release(&client, source).await?;
        let Some(cand_ver) = parse_semver(&resolved.version) else {
            return Err(format!(
                "Release tag {:?} isn't a valid semantic version.",
                resolved.tag
            ));
        };
        let Some(cur_ver) = parse_semver(&self.current_version) else {
            return Err(format!(
                "Current hub version {:?} isn't a valid semantic version; refusing to apply update.",
                self.current_version
            ));
        };
        if cand_ver < cur_ver {
            return Err(format!(
                "Release v{} is older than this hub (v{}); refusing to downgrade.",
                resolved.version, self.current_version
            ));
        }
        if cand_ver == cur_ver {
            return Err(format!(
                "Mixtape Hub is already on v{}.",
                self.current_version
            ));
        }

        let dist_dir = ensure_dist_dir(state_dir)?;
        let staging = TempDirGuard::create_private_in(&dist_dir, "update-staging")?;
        let verified = self
            .fetch_verified_targets(&client, source, &resolved, &swap_mode, staging.path())
            .await?;

        let host_staged = self.host_target.and_then(|host| {
            verified
                .iter()
                .find(|(t, _, _)| *t == host)
                .map(|(_, path, sha)| (path.clone(), sha.clone()))
        });
        if let Some((ref host_path, _)) = host_staged {
            let _ = probe_staged_binary(host_path).await?;
        }

        self.update_status(|st| {
            st.state = HubUpdateState::Applying;
            st.latest_version = Some(resolved.version.clone());
            st.checked_at_unix = Some(now_unix());
        });

        let mut staged_targets = Vec::with_capacity(verified.len());
        for (target, staged_path, _) in &verified {
            let dest = dist_dir.join(format!("mxtp-{target}"));
            copy_atomic_executable(staged_path, &dest, &format!("mxtp-{target}"))?;
            staged_targets.push((*target).to_owned());
        }

        let installed_exe = if let Some((ref host_path, ref host_sha)) = host_staged {
            install_hub_binary(&swap_mode, host_path, host_sha)?
        } else {
            None
        };
        let installed = installed_exe.is_some();
        let restarting = installed && self.has_restart_sender();
        let exec_path = if restarting { installed_exe } else { None };
        let hub_managed_reason = swap_mode.managed_reason().or_else(|| {
            (installed && !restarting).then(|| {
                "Updated Hub binary was installed on disk, but automatic restart isn't configured; restart Mixtape Hub to switch versions.".to_owned()
            })
        });

        self.update_status(|st| {
            st.state = if restarting {
                HubUpdateState::Restarting
            } else {
                HubUpdateState::Available
            };
            st.latest_version = Some(resolved.version.clone());
            st.checked_at_unix = Some(now_unix());
            st.can_self_update_hub = swap_mode.can_self_update();
            st.can_stage_clients = true;
            st.hub_managed_reason.clone_from(&hub_managed_reason);
            st.staged_targets.clone_from(&staged_targets);
            st.error = None;
        });

        Ok(ApplyUpdateOutcome {
            restarting,
            target_version: resolved.version,
            staged_targets,
            hub_managed_reason,
            exec_path,
        })
    }

    /// Schedules the Hub's in-place restart after [`RESTART_FLUSH_DELAY`] so the HTTP 200
    /// JSON response reaches the browser cleanly first.
    pub fn schedule_restart(&self, exec_path: PathBuf) {
        let tx = self
            .restart_tx
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone();
        if let Some(tx) = tx {
            tokio::spawn(async move {
                tokio::time::sleep(RESTART_FLUSH_DELAY).await;
                let _ = tx.send(Some(exec_path));
            });
        }
    }
}

/// Spawns the quiet Hub update checker (15s startup delay + 6h cadence), returning `None`
/// when `MIXTAPE_DISABLE_UPDATE_CHECK` is set.
#[must_use]
pub fn spawn_background_check(updater: Arc<HubUpdater>) -> Option<tokio::task::JoinHandle<()>> {
    if is_background_check_disabled() {
        return None;
    }
    Some(tokio::spawn(async move {
        tokio::time::sleep(STARTUP_CHECK_DELAY).await;
        loop {
            let _ = updater.check_latest(true).await;
            tokio::time::sleep(CHECK_INTERVAL).await;
        }
    }))
}

// ---------------------------------------------------------------- thin HTTP route handlers

#[derive(Debug, Serialize)]
struct StatusResponse {
    #[serde(flatten)]
    status: HubUpdateStatus,
    builds_waiting: usize,
}

#[derive(Debug, Serialize)]
struct VersionResponse<'a> {
    version: &'a str,
}

#[derive(Debug, Deserialize)]
struct ApplyJson {
    #[serde(default)]
    grant: String,
}

#[derive(Debug, Serialize)]
struct ApplyResponse {
    ok: bool,
    restarting: bool,
    target_version: String,
    staged_targets: Vec<String>,
    builds_waiting: usize,
    hub_managed_reason: Option<String>,
}

fn ensure_dist_dir(state_dir: &Path) -> Result<PathBuf, String> {
    let dist_dir = state_dir.join("dist");
    if dist_dir.exists() {
        let meta = fs::symlink_metadata(&dist_dir)
            .map_err(|e| format!("Couldn't inspect {}: {e}", dist_dir.display()))?;
        if meta.file_type().is_symlink() || !meta.is_dir() {
            return Err(format!("{} isn't a regular directory.", dist_dir.display()));
        }
    } else {
        fs::create_dir_all(&dist_dir)
            .map_err(|e| format!("Couldn't create {}: {e}", dist_dir.display()))?;
    }
    Ok(dist_dir)
}

fn extract_grant(body: &Bytes, headers: &HeaderMap) -> String {
    let is_json = headers
        .get(axum::http::header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|ct| ct.to_ascii_lowercase().contains("application/json"));
    if (is_json || body.first().is_some_and(|&b| b == b'{'))
        && let Ok(parsed) = serde_json::from_slice::<ApplyJson>(body)
    {
        return parsed.grant;
    }
    form_urlencoded::parse(body)
        .find(|(k, _)| k == "grant")
        .map_or_else(String::new, |(_, v)| v.into_owned())
}

async fn builds_waiting_count(s: &AppState) -> usize {
    let Some(w) = s.writer.as_ref() else {
        return 0;
    };
    let Some(latest) = w
        .releases
        .latest()
        .and_then(|r| crate::distribute::decode_manifest(&r))
    else {
        return 0;
    };
    let dist = w.state_dir.join("dist");
    tokio::task::spawn_blocking(move || {
        crate::release::builds_to_send(
            &crate::release::client_builds_shown(&dist),
            &latest.client_builds,
        )
        .len()
    })
    .await
    .unwrap_or(0)
}

/// `GET /updates/status`: owner-authenticated read-only JSON snapshot of Hub update status
/// plus `builds_waiting` count. Never reads the catalog.
pub(crate) async fn get_status(
    State(s): State<AppState>,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if w.auth.session(&headers).is_none() {
        return Ok(change::json_error(
            StatusCode::UNAUTHORIZED,
            "Sign in with a passkey first.",
        ));
    }
    let status = s.hub_updater.status();
    let builds_waiting = builds_waiting_count(&s).await;
    Ok(Json(StatusResponse {
        status,
        builds_waiting,
    })
    .into_response())
}

/// `GET /updates/version`: lightweight owner-authenticated version JSON `{ "version": "..." }`
/// for clean post-restart polling until the updated Hub answers. Never reads the catalog.
pub(crate) async fn get_version(
    State(s): State<AppState>,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    if w.auth.session(&headers).is_none() {
        return Ok(change::json_error(
            StatusCode::UNAUTHORIZED,
            "Sign in with a passkey first.",
        ));
    }
    Ok(Json(VersionResponse {
        version: s.hub_updater.current_version(),
    })
    .into_response())
}

/// `POST /updates/check`: owner + CSRF on-demand check for a newer Mixtape release.
pub(crate) async fn post_check(
    State(s): State<AppState>,
    _owner: Owner<Bytes>,
) -> Result<Response, AppError> {
    let status = s.hub_updater.check_latest(false).await;
    let builds_waiting = builds_waiting_count(&s).await;
    Ok(Json(StatusResponse {
        status,
        builds_waiting,
    })
    .into_response())
}

/// `POST /updates/apply`: owner + CSRF + fresh-tap `CONFIRM_HUB_UPDATE` passkey grant.
/// Never callable by MCP or CLI tokens.
pub(crate) async fn post_apply(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Bytes>,
) -> Result<Response, AppError> {
    let grant = extract_grant(&owner.body, &headers);
    if grant.is_empty() || !owner.use_grant(&headers, &grant, CONFIRM_HUB_UPDATE) {
        return Ok(change::json_error(
            StatusCode::FORBIDDEN,
            "Confirm with a fresh passkey tap to update Mixtape Hub.",
        ));
    }

    match s.hub_updater.apply_update().await {
        Ok(outcome) => {
            let builds_waiting = builds_waiting_count(&s).await;
            if outcome.restarting
                && let Some(exec_path) = outcome.exec_path
            {
                s.hub_updater.schedule_restart(exec_path);
            }
            Ok(Json(ApplyResponse {
                ok: true,
                restarting: outcome.restarting,
                target_version: outcome.target_version,
                staged_targets: outcome.staged_targets,
                builds_waiting,
                hub_managed_reason: outcome.hub_managed_reason,
            })
            .into_response())
        }
        Err(ApplyError::Busy(msg)) => Ok(change::json_error(StatusCode::CONFLICT, &msg)),
        Err(ApplyError::Failed(msg)) => Ok(change::json_error(StatusCode::BAD_GATEWAY, &msg)),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::Router;
    use axum::http::header;
    use axum::routing::get;
    use tokio::net::TcpListener;

    fn sha256_hex(bytes: &[u8]) -> String {
        Sha256::digest(bytes)
            .iter()
            .fold(String::with_capacity(64), |mut s, b| {
                let _ = write!(s, "{b:02x}");
                s
            })
    }

    fn make_script(body: &str) -> Vec<u8> {
        format!("#!/bin/sh\n{body}\n").into_bytes()
    }

    #[test]
    fn github_redirect_allowlist_enforces_https_and_exact_hosts() {
        let ok_urls = [
            "https://github.com/n0mahd/mixtape/releases/latest",
            "https://github.com/n0mahd/mixtape/releases/download/v0.1.5/SHA256SUMS",
            "https://objects.githubusercontent.com/github-production-release-asset-123/mxtp",
            "https://release-assets.githubusercontent.com/github-production-release-asset/mxtp",
        ];
        for raw in ok_urls {
            let url = reqwest::Url::parse(raw).unwrap();
            assert!(
                ReleaseSource::GitHub.validate_download_url(&url).is_ok(),
                "expected allowed: {raw}"
            );
        }

        let bad_urls = [
            "http://github.com/n0mahd/mixtape/releases/download/v0.1.5/SHA256SUMS",
            "http://objects.githubusercontent.com/asset",
            "https://evil.example.com/n0mahd/mixtape/releases/download/v0.1.5/SHA256SUMS",
            "https://github.com/other/repo/releases/download/v0.1.5/SHA256SUMS",
            "https://github.com:8443/n0mahd/mixtape/releases/download/v0.1.5/SHA256SUMS",
            "https://user:pass@github.com/n0mahd/mixtape/releases/download/v0.1.5/SHA256SUMS",
            "https://objects.githubusercontent.com/asset#frag",
            "https://objects.githubusercontent.com.evil.test/asset",
        ];
        for raw in bad_urls {
            let url = reqwest::Url::parse(raw).unwrap();
            assert!(
                ReleaseSource::GitHub.validate_download_url(&url).is_err(),
                "expected rejected: {raw}"
            );
        }
    }

    #[test]
    fn override_url_rejects_http_when_loopback_disallowed_and_pins_prefix() {
        assert!(ReleaseSource::parse_override("http://127.0.0.1:8080", false).is_err());
        assert!(ReleaseSource::parse_override("http://evil.example.com", true).is_err());
        let src = ReleaseSource::parse_override("https://mirror.example.com/mixtape", false)
            .expect("valid https override");
        let ok = reqwest::Url::parse(
            "https://mirror.example.com/mixtape/releases/download/v0.1.5/SHA256SUMS",
        )
        .unwrap();
        assert!(src.validate_download_url(&ok).is_ok());
        for bad in [
            "http://mirror.example.com/mixtape/releases/download/v0.1.5/SHA256SUMS",
            "https://mirror.example.com/other/SHA256SUMS",
            "https://evil.example.com/mixtape/SHA256SUMS",
        ] {
            let url = reqwest::Url::parse(bad).unwrap();
            assert!(src.validate_download_url(&url).is_err(), "accepted {bad}");
        }
    }

    async fn spawn_mock_server(app: Router) -> (String, tokio::task::JoinHandle<()>) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let handle = tokio::spawn(async move {
            let _ = axum::serve(listener, app).await;
        });
        (format!("http://{addr}"), handle)
    }

    #[tokio::test]
    async fn mock_release_rejects_evil_host_and_http_downgrade_redirects() {
        let app = Router::new()
            .route(
                "/releases/latest",
                get(|| async {
                    (
                        StatusCode::FOUND,
                        [(header::LOCATION, "/releases/tag/v0.1.5")],
                    )
                }),
            )
            .route(
                "/releases/download/v0.1.5/SHA256SUMS",
                get(|| async {
                    (
                        StatusCode::FOUND,
                        [(header::LOCATION, "https://evil.example.com/SHA256SUMS")],
                    )
                }),
            );
        let (base, server) = spawn_mock_server(app).await;
        let tmp = tempfile::tempdir().unwrap();
        let fake_exe = tmp.path().join("mxtp");
        fs::write(&fake_exe, make_script("echo mxtp 0.1.4")).unwrap();
        #[cfg(unix)]
        fs::set_permissions(&fake_exe, fs::Permissions::from_mode(0o755)).unwrap();

        let source = ReleaseSource::parse_override(&base, true).unwrap();
        let updater = HubUpdater::for_testing(
            "0.1.4",
            this_target(),
            Some(tmp.path().join("state")),
            Some(fake_exe),
            source,
            UiEvents::new(),
        );
        fs::create_dir_all(tmp.path().join("state")).unwrap();

        let err = updater.apply_update().await.unwrap_err();
        assert!(
            err.message().contains("override origin"),
            "unexpected error: {err:?}"
        );
        server.abort();
    }

    #[tokio::test]
    async fn mock_release_sha256_mismatch_fails_closed_without_touching_dist_or_exe() {
        let host = this_target().unwrap();
        let good_bin = make_script("echo 'mxtp 0.1.5'");
        let wrong_sha = "0".repeat(64);
        let sums = format!("{wrong_sha}  mxtp-{host}\n");

        let app = Router::new()
            .route(
                "/releases/latest",
                get(|| async {
                    (
                        StatusCode::FOUND,
                        [(header::LOCATION, "/releases/tag/v0.1.5")],
                    )
                }),
            )
            .route(
                "/releases/download/v0.1.5/SHA256SUMS",
                get(move || {
                    let s = sums.clone();
                    async move { s }
                }),
            )
            .route(
                &format!("/releases/download/v0.1.5/mxtp-{host}"),
                get(move || {
                    let b = good_bin.clone();
                    async move { b }
                }),
            );
        let (base, server) = spawn_mock_server(app).await;
        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join("state");
        fs::create_dir_all(&state).unwrap();
        let fake_exe = tmp.path().join("mxtp");
        let original = make_script("echo 'mxtp 0.1.4'");
        fs::write(&fake_exe, &original).unwrap();
        #[cfg(unix)]
        fs::set_permissions(&fake_exe, fs::Permissions::from_mode(0o755)).unwrap();

        let updater = HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state.clone()),
            Some(fake_exe.clone()),
            ReleaseSource::parse_override(&base, true).unwrap(),
            UiEvents::new(),
        );

        let err = updater.apply_update().await.unwrap_err();
        assert!(
            err.message().contains("SHA-256 verification failed"),
            "{err:?}"
        );
        assert!(!state.join("dist").join(format!("mxtp-{host}")).exists());
        assert_eq!(fs::read(&fake_exe).unwrap(), original);
        server.abort();
    }

    #[tokio::test]
    async fn mock_release_version_probe_failure_fails_closed() {
        let host = this_target().unwrap();
        let bad_bin = make_script("exit 1");
        let sums = format!("{}  mxtp-{host}\n", sha256_hex(&bad_bin));

        let app = Router::new()
            .route(
                "/releases/latest",
                get(|| async {
                    (
                        StatusCode::FOUND,
                        [(header::LOCATION, "/releases/tag/v0.1.5")],
                    )
                }),
            )
            .route(
                "/releases/download/v0.1.5/SHA256SUMS",
                get(move || {
                    let s = sums.clone();
                    async move { s }
                }),
            )
            .route(
                &format!("/releases/download/v0.1.5/mxtp-{host}"),
                get(move || {
                    let b = bad_bin.clone();
                    async move { b }
                }),
            );
        let (base, server) = spawn_mock_server(app).await;
        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join("state");
        fs::create_dir_all(&state).unwrap();
        let fake_exe = tmp.path().join("mxtp");
        let original = make_script("echo 'mxtp 0.1.4'");
        fs::write(&fake_exe, &original).unwrap();
        #[cfg(unix)]
        fs::set_permissions(&fake_exe, fs::Permissions::from_mode(0o755)).unwrap();

        let updater = HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state.clone()),
            Some(fake_exe.clone()),
            ReleaseSource::parse_override(&base, true).unwrap(),
            UiEvents::new(),
        );

        let err = updater.apply_update().await.unwrap_err();
        assert!(err.message().contains("failed --version"), "{err:?}");
        assert!(!state.join("dist").join(format!("mxtp-{host}")).exists());
        assert_eq!(fs::read(&fake_exe).unwrap(), original);
        server.abort();
    }

    #[tokio::test]
    async fn mock_release_stages_dist_and_swaps_writable_hub_binary_and_bumps_ui_events() {
        let host = this_target().unwrap();
        let other = if host == "macos-aarch64" {
            "linux-x86_64"
        } else {
            "macos-aarch64"
        };
        let host_bin = make_script("echo 'mxtp 0.1.5'");
        let other_bin = b"fake-other-arch-binary-bytes".to_vec();
        let sums = format!(
            "{}  mxtp-{host}\n{}  mxtp-{other}\n",
            sha256_hex(&host_bin),
            sha256_hex(&other_bin),
        );

        let host_clone = host_bin.clone();
        let other_clone = other_bin.clone();
        let app = Router::new()
            .route(
                "/releases/latest",
                get(|| async {
                    (
                        StatusCode::FOUND,
                        [(header::LOCATION, "/releases/tag/v0.1.5")],
                    )
                }),
            )
            .route(
                "/releases/download/v0.1.5/SHA256SUMS",
                get(move || {
                    let s = sums.clone();
                    async move { s }
                }),
            )
            .route(
                &format!("/releases/download/v0.1.5/mxtp-{host}"),
                get(move || {
                    let b = host_clone.clone();
                    async move { b }
                }),
            )
            .route(
                &format!("/releases/download/v0.1.5/mxtp-{other}"),
                get(move || {
                    let b = other_clone.clone();
                    async move { b }
                }),
            );
        let (base, server) = spawn_mock_server(app).await;
        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join("state");
        fs::create_dir_all(&state).unwrap();
        let fake_exe = tmp.path().join("mxtp");
        fs::write(&fake_exe, make_script("echo 'mxtp 0.1.4'")).unwrap();
        #[cfg(unix)]
        fs::set_permissions(&fake_exe, fs::Permissions::from_mode(0o755)).unwrap();

        let ui_events = UiEvents::new();
        let updater = HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state.clone()),
            Some(fake_exe.clone()),
            ReleaseSource::parse_override(&base, true).unwrap(),
            ui_events.clone(),
        );
        let (restart_tx, _restart_rx) = tokio::sync::watch::channel(None::<PathBuf>);
        updater.set_restart_sender(restart_tx);

        // Background check transitions to Available and bumps ui_events.
        let checked = updater.check_latest(true).await;
        assert_eq!(checked.state, HubUpdateState::Available);
        assert_eq!(checked.latest_version.as_deref(), Some("0.1.5"));
        assert!(checked.can_self_update_hub);
        assert!(checked.can_stage_clients);
        assert_eq!(ui_events.current(), 1);

        // Apply verifies, probes, stages both dist/ binaries, and swaps the hub binary.
        let outcome = updater.apply_update().await.unwrap();
        assert!(outcome.restarting);
        assert_eq!(outcome.target_version, "0.1.5");
        assert!(outcome.staged_targets.contains(&host.to_owned()));
        assert!(outcome.staged_targets.contains(&other.to_owned()));
        assert_eq!(outcome.exec_path.as_deref(), Some(fake_exe.as_path()));
        assert_eq!(
            fs::read(state.join("dist").join(format!("mxtp-{host}"))).unwrap(),
            host_bin
        );
        assert_eq!(
            fs::read(state.join("dist").join(format!("mxtp-{other}"))).unwrap(),
            other_bin
        );
        assert_eq!(fs::read(&fake_exe).unwrap(), host_bin);
        assert_eq!(updater.status().state, HubUpdateState::Restarting);
        assert_eq!(ui_events.current(), 2);
        server.abort();
    }

    #[tokio::test]
    async fn readonly_hub_exe_still_stages_dist_cleanly_without_restarting() {
        let host = this_target().unwrap();
        let host_bin = make_script("echo 'mxtp 0.1.5'");
        let sums = format!("{}  mxtp-{host}\n", sha256_hex(&host_bin));

        let host_clone = host_bin.clone();
        let app = Router::new()
            .route(
                "/releases/latest",
                get(|| async {
                    (
                        StatusCode::FOUND,
                        [(header::LOCATION, "/releases/tag/v0.1.5")],
                    )
                }),
            )
            .route(
                "/releases/download/v0.1.5/SHA256SUMS",
                get(move || {
                    let s = sums.clone();
                    async move { s }
                }),
            )
            .route(
                &format!("/releases/download/v0.1.5/mxtp-{host}"),
                get(move || {
                    let b = host_clone.clone();
                    async move { b }
                }),
            );
        let (base, server) = spawn_mock_server(app).await;
        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join("state");
        fs::create_dir_all(&state).unwrap();
        let ro_dir = tmp.path().join("ro-bin");
        fs::create_dir_all(&ro_dir).unwrap();
        let ro_exe = ro_dir.join("mxtp");
        let original = make_script("echo 'mxtp 0.1.4'");
        fs::write(&ro_exe, &original).unwrap();
        #[cfg(unix)]
        {
            fs::set_permissions(&ro_exe, fs::Permissions::from_mode(0o755)).unwrap();
            fs::set_permissions(&ro_dir, fs::Permissions::from_mode(0o555)).unwrap();
        }

        let updater = HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state.clone()),
            Some(ro_exe.clone()),
            ReleaseSource::parse_override(&base, true).unwrap(),
            UiEvents::new(),
        );

        let st = updater.status();
        assert!(!st.can_self_update_hub);
        assert!(st.can_stage_clients);
        assert!(st.hub_managed_reason.is_some());

        let outcome = updater.apply_update().await.unwrap();
        assert!(!outcome.restarting);
        assert!(outcome.exec_path.is_none());
        assert!(outcome.hub_managed_reason.is_some());
        assert_eq!(outcome.staged_targets, vec![host.to_owned()]);
        assert_eq!(
            fs::read(state.join("dist").join(format!("mxtp-{host}"))).unwrap(),
            host_bin
        );
        assert_eq!(fs::read(&ro_exe).unwrap(), original);

        // Restore dir permissions so TempDir cleans up cleanly.
        #[cfg(unix)]
        let _ = fs::set_permissions(&ro_dir, fs::Permissions::from_mode(0o755));
        server.abort();
    }

    #[tokio::test]
    async fn versioned_symlink_layout_swaps_current_and_keeps_previous() {
        let host = this_target().unwrap();
        let new_bin = make_script("echo 'mxtp 0.1.5'");
        let new_sha = sha256_hex(&new_bin);
        let sums = format!("{new_sha}  mxtp-{host}\n");

        let new_clone = new_bin.clone();
        let app = Router::new()
            .route(
                "/releases/latest",
                get(|| async {
                    (
                        StatusCode::FOUND,
                        [(header::LOCATION, "/releases/tag/v0.1.5")],
                    )
                }),
            )
            .route(
                "/releases/download/v0.1.5/SHA256SUMS",
                get(move || {
                    let s = sums.clone();
                    async move { s }
                }),
            )
            .route(
                &format!("/releases/download/v0.1.5/mxtp-{host}"),
                get(move || {
                    let b = new_clone.clone();
                    async move { b }
                }),
            );
        let (base, server) = spawn_mock_server(app).await;
        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join("state");
        fs::create_dir_all(&state).unwrap();

        let lib_dir = tmp.path().join("lib/mixtape");
        let old_ver_dir = lib_dir.join("versions/aaaaaaaaaaaaaaaa");
        fs::create_dir_all(&old_ver_dir).unwrap();
        let old_bin = old_ver_dir.join("mxtp");
        fs::write(&old_bin, make_script("echo 'mxtp 0.1.4'")).unwrap();
        #[cfg(unix)]
        {
            fs::set_permissions(&old_bin, fs::Permissions::from_mode(0o755)).unwrap();
            symlink("versions/aaaaaaaaaaaaaaaa/mxtp", lib_dir.join("current")).unwrap();
        }

        let updater = HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state.clone()),
            Some(lib_dir.join("current")),
            ReleaseSource::parse_override(&base, true).unwrap(),
            UiEvents::new(),
        );
        let (restart_tx, _restart_rx) = tokio::sync::watch::channel(None::<PathBuf>);
        updater.set_restart_sender(restart_tx);

        let outcome = updater.apply_update().await.unwrap();
        assert!(outcome.restarting);
        let current_link = lib_dir.join("current");
        assert_eq!(outcome.exec_path.as_deref(), Some(current_link.as_path()));
        let expected_rel = PathBuf::from("versions").join(&new_sha[..16]).join("mxtp");
        assert_eq!(fs::read_link(&current_link).unwrap(), expected_rel);
        assert_eq!(
            fs::read_link(lib_dir.join("previous")).unwrap(),
            PathBuf::from("versions/aaaaaaaaaaaaaaaa/mxtp")
        );
        assert_eq!(fs::read(&current_link).unwrap(), new_bin);
        server.abort();
    }

    #[tokio::test]
    async fn restarting_latches_applying_and_unwired_restart_sender_does_not_wedge() {
        let host = this_target().unwrap();
        let new_bin = make_script("echo 'mxtp 0.1.5'");
        let sums = format!("{}  mxtp-{host}\n", sha256_hex(&new_bin));

        let new_clone = new_bin.clone();
        let app = Router::new()
            .route(
                "/releases/latest",
                get(|| async {
                    (
                        StatusCode::FOUND,
                        [(header::LOCATION, "/releases/tag/v0.1.5")],
                    )
                }),
            )
            .route(
                "/releases/download/v0.1.5/SHA256SUMS",
                get(move || {
                    let s = sums.clone();
                    async move { s }
                }),
            )
            .route(
                &format!("/releases/download/v0.1.5/mxtp-{host}"),
                get(move || {
                    let b = new_clone.clone();
                    async move { b }
                }),
            );
        let (base, server) = spawn_mock_server(app).await;

        // Case 1: With `restart_tx` wired, `apply_update` transitions to `Restarting` and
        // latches `applying == true` so a second `apply_update` returns `ApplyError::Busy`.
        let tmp1 = tempfile::tempdir().unwrap();
        let state1 = tmp1.path().join("state");
        fs::create_dir_all(&state1).unwrap();
        let exe1 = tmp1.path().join("mxtp");
        fs::write(&exe1, make_script("echo 'mxtp 0.1.4'")).unwrap();
        #[cfg(unix)]
        fs::set_permissions(&exe1, fs::Permissions::from_mode(0o755)).unwrap();

        let wired = HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state1),
            Some(exe1),
            ReleaseSource::parse_override(&base, true).unwrap(),
            UiEvents::new(),
        );
        let (tx, _rx) = tokio::sync::watch::channel(None::<PathBuf>);
        wired.set_restart_sender(tx);

        let outcome = wired.apply_update().await.unwrap();
        assert!(outcome.restarting);
        assert_eq!(wired.status().state, HubUpdateState::Restarting);
        assert!(matches!(
            wired.apply_update().await,
            Err(ApplyError::Busy(_))
        ));

        // Case 2: Without `restart_tx` wired, `outcome.restarting` is `false`, `exec_path` is
        // `None`, and `applying` is NOT permanently wedged.
        let tmp2 = tempfile::tempdir().unwrap();
        let state2 = tmp2.path().join("state");
        fs::create_dir_all(&state2).unwrap();
        let exe2 = tmp2.path().join("mxtp");
        fs::write(&exe2, make_script("echo 'mxtp 0.1.4'")).unwrap();
        #[cfg(unix)]
        fs::set_permissions(&exe2, fs::Permissions::from_mode(0o755)).unwrap();

        let unwired = HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state2),
            Some(exe2),
            ReleaseSource::parse_override(&base, true).unwrap(),
            UiEvents::new(),
        );
        let outcome2 = unwired.apply_update().await.unwrap();
        assert!(!outcome2.restarting);
        assert!(outcome2.exec_path.is_none());
        assert!(outcome2.hub_managed_reason.is_some());
        assert_ne!(unwired.status().state, HubUpdateState::Restarting);
        // Not wedged: a second call proceeds instead of returning Busy.
        assert!(unwired.apply_update().await.is_ok());

        server.abort();
    }

    #[tokio::test]
    async fn in_flight_check_latest_does_not_clobber_restarting_state_on_success_or_error() {
        use std::sync::atomic::AtomicUsize;
        use tokio::sync::Notify;

        let host = this_target().unwrap();
        let new_bin = make_script("echo 'mxtp 0.1.5'");
        let sums = format!("{}  mxtp-{host}\n", sha256_hex(&new_bin));

        let check_entered = Arc::new(Notify::new());
        let check_release = Arc::new(Notify::new());
        let err_entered = Arc::new(Notify::new());
        let err_release = Arc::new(Notify::new());
        let req_count = Arc::new(AtomicUsize::new(0));

        let ce = Arc::clone(&check_entered);
        let cr = Arc::clone(&check_release);
        let ee = Arc::clone(&err_entered);
        let er = Arc::clone(&err_release);
        let rc = Arc::clone(&req_count);
        let new_clone = new_bin.clone();
        let app = Router::new()
            .route(
                "/releases/latest",
                get(move || {
                    let ce = Arc::clone(&ce);
                    let cr = Arc::clone(&cr);
                    let ee = Arc::clone(&ee);
                    let er = Arc::clone(&er);
                    let n = rc.fetch_add(1, Ordering::SeqCst);
                    async move {
                        if n == 0 {
                            // First check_latest: pause in-flight until apply finishes, then succeed.
                            ce.notify_one();
                            cr.notified().await;
                            (
                                StatusCode::FOUND,
                                [(header::LOCATION, "/releases/tag/v0.1.5")],
                            )
                        } else if n == 1 {
                            // Second check_latest: pause in-flight until apply finishes, then fail.
                            ee.notify_one();
                            er.notified().await;
                            (StatusCode::INTERNAL_SERVER_ERROR, [(header::LOCATION, "")])
                        } else {
                            // apply_update's own resolve succeeds immediately.
                            (
                                StatusCode::FOUND,
                                [(header::LOCATION, "/releases/tag/v0.1.5")],
                            )
                        }
                    }
                }),
            )
            .route(
                "/releases/download/v0.1.5/SHA256SUMS",
                get(move || {
                    let s = sums.clone();
                    async move { s }
                }),
            )
            .route(
                &format!("/releases/download/v0.1.5/mxtp-{host}"),
                get(move || {
                    let b = new_clone.clone();
                    async move { b }
                }),
            );
        let (base, server) = spawn_mock_server(app).await;

        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join("state");
        fs::create_dir_all(&state).unwrap();
        let fake_exe = tmp.path().join("mxtp");
        fs::write(&fake_exe, make_script("echo 'mxtp 0.1.4'")).unwrap();
        #[cfg(unix)]
        fs::set_permissions(&fake_exe, fs::Permissions::from_mode(0o755)).unwrap();

        let updater = Arc::new(HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state),
            Some(fake_exe),
            ReleaseSource::parse_override(&base, true).unwrap(),
            UiEvents::new(),
        ));
        let (tx, _rx) = tokio::sync::watch::channel(None::<PathBuf>);
        updater.set_restart_sender(tx);

        // Start two in-flight `check_latest` calls (one that will succeed, one that will error).
        let u1 = Arc::clone(&updater);
        let ok_check = tokio::spawn(async move { u1.check_latest(false).await });
        check_entered.notified().await;

        let u2 = Arc::clone(&updater);
        let err_check = tokio::spawn(async move { u2.check_latest(false).await });
        err_entered.notified().await;

        // While both checks are in-flight, run `apply_update` to `Restarting`.
        let outcome = updater.apply_update().await.unwrap();
        assert!(outcome.restarting);
        assert_eq!(updater.status().state, HubUpdateState::Restarting);

        // Release both in-flight checks and verify neither clobbers `Restarting` or `error`.
        check_release.notify_one();
        err_release.notify_one();
        let st_ok = ok_check.await.unwrap();
        let st_err = err_check.await.unwrap();
        assert_eq!(st_ok.state, HubUpdateState::Restarting);
        assert!(st_ok.error.is_none());
        assert_eq!(st_err.state, HubUpdateState::Restarting);
        assert!(st_err.error.is_none());
        assert_eq!(updater.status().state, HubUpdateState::Restarting);
        assert!(updater.status().error.is_none());

        server.abort();
    }

    #[tokio::test]
    async fn probe_staged_binary_rejects_unexpected_version_prefix_and_invalid_current_version_fails_closed()
     {
        let host = this_target().unwrap();
        let wrong_probe_bin = make_script("echo 'not-mixtape 0.1.5'");
        let sums = format!("{}  mxtp-{host}\n", sha256_hex(&wrong_probe_bin));

        let app = Router::new()
            .route(
                "/releases/latest",
                get(|| async {
                    (
                        StatusCode::FOUND,
                        [(header::LOCATION, "/releases/tag/v0.1.5")],
                    )
                }),
            )
            .route(
                "/releases/download/v0.1.5/SHA256SUMS",
                get(move || {
                    let s = sums.clone();
                    async move { s }
                }),
            )
            .route(
                &format!("/releases/download/v0.1.5/mxtp-{host}"),
                get(move || {
                    let b = wrong_probe_bin.clone();
                    async move { b }
                }),
            );
        let (base, server) = spawn_mock_server(app).await;

        let tmp = tempfile::tempdir().unwrap();
        let state = tmp.path().join("state");
        fs::create_dir_all(&state).unwrap();
        let fake_exe = tmp.path().join("mxtp");
        let original = make_script("echo 'mxtp 0.1.4'");
        fs::write(&fake_exe, &original).unwrap();
        #[cfg(unix)]
        fs::set_permissions(&fake_exe, fs::Permissions::from_mode(0o755)).unwrap();

        // Wrong `--version` prefix must fail closed without installing anything.
        let updater = HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state.clone()),
            Some(fake_exe.clone()),
            ReleaseSource::parse_override(&base, true).unwrap(),
            UiEvents::new(),
        );
        let err = updater.apply_update().await.unwrap_err();
        assert!(
            err.message().contains("unexpected --version output"),
            "{err:?}"
        );
        assert!(!state.join("dist").join(format!("mxtp-{host}")).exists());
        assert_eq!(fs::read(&fake_exe).unwrap(), original);

        // Unparseable `current_version` must fail closed before downloading anything.
        let bad_ver_updater = HubUpdater::for_testing(
            "not-a-semver",
            Some(host),
            Some(state.clone()),
            Some(fake_exe.clone()),
            ReleaseSource::parse_override(&base, true).unwrap(),
            UiEvents::new(),
        );
        let err = bad_ver_updater.apply_update().await.unwrap_err();
        assert!(
            err.message().contains("isn't a valid semantic version"),
            "{err:?}"
        );
        assert!(!state.join("dist").join(format!("mxtp-{host}")).exists());
        assert_eq!(fs::read(&fake_exe).unwrap(), original);

        server.abort();
    }
}
