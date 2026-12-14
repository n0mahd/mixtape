//! Zero-terminal `mxtp` binary download, SHA-256 verification, atomic installation to
//! `~/.local/bin/mxtp`, and background sync / hub service setup.
//!
//! Security boundary (`#![forbid(unsafe_code)]`, zero shell piping):
//! - Never invokes `sh -c`; runs `curl`, `systemctl`, and `launchctl` directly with explicit
//!   argument arrays and waits/reaps every child process.
//! - Rejects non-HTTPS remote URLs (allowing `http://` only for loopback `127.0.0.1`,
//!   `localhost`, or Tailscale `.ts.net` hosts) and strips/forbids userinfo, fragments, and
//!   control characters.
//! - Enforces hard streaming byte limits (`MAX_BINARY_BYTES`, `MAX_TEXT_BYTES`) directly in
//!   Rust even when `Content-Length` is absent.
//! - Verifies SHA-256 against `<hub>/install/mxtp-<os>-<arch>.sha256` (or the checksum
//!   embedded in `<hub>/install`), and against `SHA256SUMS` for GitHub releases, failing
//!   closed on mismatch.
//! - Refuses symlink directory components (`~/.local`, `~/.local/bin`) and unexpected
//!   symlinks at `~/.local/bin/mxtp`, writing atomically with `create_new`, `0755`,
//!   `sync_all`, and `rename`.

use std::fmt::Write as _;
use std::fs;
use std::io::{ErrorKind, Read as _, Write as _};
#[cfg(unix)]
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::Duration;

use serde::Serialize;
use sha2::{Digest as _, Sha256};
use tauri::Url;

use crate::fs_util;
use crate::process::{self, RunOutput};

/// Hard cap on downloaded `mxtp` binary size (80 MiB).
pub const MAX_BINARY_BYTES: u64 = 80 * 1024 * 1024;
/// Hard cap on downloaded checksum or install-script text (256 KiB).
pub const MAX_TEXT_BYTES: u64 = 256 * 1024;
/// Timeout for downloading a checksum or small metadata response.
const META_TIMEOUT: Duration = Duration::from_secs(20);
/// Timeout for downloading the `mxtp` binary.
const BINARY_TIMEOUT: Duration = Duration::from_secs(120);
/// Official GitHub releases endpoint for Hub self-setup and Desktop updates.
pub(crate) const GITHUB_RELEASES_LATEST: &str = "https://github.com/n0mahd/mixtape/releases/latest";
pub(crate) const GITHUB_RELEASE_TAG_PREFIX: &str =
    "https://github.com/n0mahd/mixtape/releases/tag/";
pub(crate) const GITHUB_RELEASE_DOWNLOAD_PREFIX: &str =
    "https://github.com/n0mahd/mixtape/releases/download/";

/// Resolved Mixtape release metadata (tag, asset download base URL, and release page URL).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ResolvedRelease {
    pub tag: String,
    pub download_base: String,
    pub release_url: String,
}

#[cfg(target_os = "linux")]
const MXTP_SERVICE: &str = include_str!("../../deploy/mxtp.service");
#[cfg(target_os = "linux")]
const MXTP_TIMER: &str = include_str!("../../deploy/mxtp.timer");
#[cfg(target_os = "linux")]
const MXTP_WAKE_SERVICE: &str = include_str!("../../deploy/mxtp-wake.service");
#[cfg(target_os = "linux")]
const HUB_SERVICE: &str = include_str!("../../deploy/mixtape-hub.service");

#[cfg(target_os = "macos")]
const MXTP_PLIST: &str = include_str!("../../deploy/mxtp.plist");
#[cfg(target_os = "macos")]
const MXTP_WAKE_PLIST: &str = include_str!("../../deploy/mxtp-wake.plist");

/// Result of installing `mxtp` to `~/.local/bin/mxtp`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct InstallOutcome {
    pub path: PathBuf,
    pub target: String,
    pub bytes: u64,
    pub sha256: String,
    pub checksum_verified: bool,
}

/// Platform target string matching Mixtape's release and hub dist filenames
/// (`linux-x86_64`, `linux-aarch64`, `macos-x86_64`, `macos-aarch64`).
///
/// # Errors
/// Returns a plain-English error on unsupported OS/architecture combinations.
pub fn this_target() -> Result<&'static str, String> {
    let os = if cfg!(target_os = "linux") {
        "linux"
    } else if cfg!(target_os = "macos") {
        "macos"
    } else {
        return Err("Automatic mxtp installation is supported on Linux and macOS only.".to_owned());
    };
    let arch = if cfg!(target_arch = "x86_64") {
        "x86_64"
    } else if cfg!(target_arch = "aarch64") {
        "aarch64"
    } else {
        return Err(
            "Automatic mxtp installation is supported on x86_64 and aarch64 only.".to_owned(),
        );
    };
    match (os, arch) {
        ("linux", "x86_64") => Ok("linux-x86_64"),
        ("linux", "aarch64") => Ok("linux-aarch64"),
        ("macos", "x86_64") => Ok("macos-x86_64"),
        ("macos", "aarch64") => Ok("macos-aarch64"),
        _ => Err(format!("No mxtp build is available for {os}-{arch}.")),
    }
}

/// Whether a host is allowed over plain `http://` (`127.0.0.1`, `localhost`, or `*.ts.net`).
fn is_http_allowed_host(host: &str) -> bool {
    let lower = host.to_ascii_lowercase();
    if lower == "127.0.0.1" || lower == "localhost" {
        return true;
    }
    if let Some(prefix) = lower.strip_suffix(".ts.net") {
        return !prefix.is_empty()
            && prefix.split('.').all(|l| {
                !l.is_empty()
                    && l.len() <= 63
                    && !l.starts_with('-')
                    && !l.ends_with('-')
                    && l.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-')
            });
    }
    false
}

/// Validates a download URL: `https://` for any valid host, or `http://` only for
/// `127.0.0.1`, `localhost`, or a valid `.ts.net` Tailscale host.
///
/// # Errors
/// Rejects other schemes, non-HTTPS remote URLs, userinfo, fragments, whitespace, and
/// control characters.
pub fn validate_download_url(raw: &str) -> Result<Url, String> {
    if raw.is_empty() || raw.chars().any(|c| c.is_control() || c.is_whitespace()) {
        return Err("Invalid download URL.".to_owned());
    }
    let url = Url::parse(raw).map_err(|_| "Invalid download URL.".to_owned())?;
    if !url.username().is_empty() || url.password().is_some() || url.fragment().is_some() {
        return Err("Download URL must not include credentials or fragments.".to_owned());
    }
    let Some(host) = url.host_str() else {
        return Err("Download URL has no host.".to_owned());
    };
    match url.scheme() {
        "https" => Ok(url),
        "http" if is_http_allowed_host(host) => Ok(url),
        "http" => Err(
            "Refusing to download mxtp over unencrypted http:// (use https://, localhost, 127.0.0.1, or .ts.net)."
                .to_owned(),
        ),
        other => Err(format!("Unsupported download scheme {other:?}.")),
    }
}

fn is_sha256_hex(s: &str) -> bool {
    s.len() == 64 && s.bytes().all(|b| b.is_ascii_hexdigit())
}

/// Parses a `.sha256` or `SHA256SUMS` file.
///
/// Accepts either a bare 64-char hex digest (when `filename` is `None` or the file has one
/// bare digest) or `<64-hex>  <name>` / `<64-hex> *<name>` lines.
#[must_use]
pub fn parse_sha256_text(text: &str, filename: Option<&str>) -> Option<String> {
    let mut bare_single: Option<String> = None;
    let mut lines_seen = 0_usize;
    for raw in text.lines() {
        let line = raw.trim();
        if line.is_empty() || line.starts_with('#') {
            continue;
        }
        lines_seen += 1;
        let mut parts = line.split_whitespace();
        let Some(digest) = parts.next().filter(|d| is_sha256_hex(d)) else {
            continue;
        };
        let name = parts
            .next()
            .map(|n| n.trim_start_matches('*').trim_start_matches("./"));
        match (filename, name) {
            (Some(want), Some(found)) if found == want => return Some(digest.to_ascii_lowercase()),
            (None, _) => return Some(digest.to_ascii_lowercase()),
            (Some(_), None) if lines_seen == 1 => bare_single = Some(digest.to_ascii_lowercase()),
            _ => {}
        }
    }
    if lines_seen == 1 { bare_single } else { None }
}

/// Extracts the SHA-256 checksum for `target` (e.g. `linux-x86_64`) from a hub's `/install`
/// script (`  linux-x86_64) sum=<64-hex> ;;`).
#[must_use]
pub fn parse_install_script_sha256(script: &str, target: &str) -> Option<String> {
    let needle = format!("{target}) sum=");
    for line in script.lines() {
        let trimmed = line.trim();
        if let Some(rest) = trimmed.strip_prefix(&needle) {
            let hex = rest.split_whitespace().next()?;
            if is_sha256_hex(hex) {
                return Some(hex.to_ascii_lowercase());
            }
        }
    }
    None
}

fn hex_digest(bytes: &[u8]) -> String {
    bytes.iter().fold(String::with_capacity(64), |mut out, b| {
        let _ = write!(out, "{b:02x}");
        out
    })
}

fn curl_path() -> Result<PathBuf, String> {
    process::find_on_path("curl").ok_or_else(|| {
        "curl isn't installed on this machine, so Mixtape couldn't download mxtp.".to_owned()
    })
}

fn curl_args_for(url: &Url, timeout: Duration) -> Vec<String> {
    let mut args = vec![
        "--silent".to_owned(),
        "--show-error".to_owned(),
        "--fail".to_owned(),
        "--connect-timeout".to_owned(),
        "15".to_owned(),
        "--max-time".to_owned(),
        timeout.as_secs().max(1).to_string(),
    ];
    if url.scheme() == "https" {
        args.extend([
            "--location".to_owned(),
            "--max-redirs".to_owned(),
            "5".to_owned(),
            "--proto".to_owned(),
            "=https".to_owned(),
            "--proto-redir".to_owned(),
            "=https".to_owned(),
            "--tlsv1.2".to_owned(),
        ]);
    } else {
        // Never follow redirects on cleartext http:// (loopback / .ts.net only), so a 30x
        // response cannot redirect the download to an arbitrary unencrypted remote host.
        args.extend(["--proto".to_owned(), "=http".to_owned()]);
    }
    args.push("--".to_owned());
    args.push(url.as_str().to_owned());
    args
}

enum CurlStreamErr {
    Io(String),
    Overflow,
    TimedOut,
    Failed(String),
}

/// Streams a validated `curl` download through `on_chunk`, enforcing `max_bytes` and
/// `timeout` and always reaping the child process.
fn run_curl_stream<F>(
    url: &Url,
    max_bytes: u64,
    timeout: Duration,
    mut on_chunk: F,
) -> Result<u64, CurlStreamErr>
where
    F: FnMut(&[u8]) -> Result<(), String>,
{
    let curl = curl_path().map_err(CurlStreamErr::Failed)?;
    let args = curl_args_for(url, timeout);
    let mut child = Command::new(&curl)
        .args(&args)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| CurlStreamErr::Failed(format!("Couldn't start curl: {e}")))?;

    let mut stdout = child.stdout.take();
    let err_thread = process::spawn_bounded_reader(child.stderr.take(), 8192);

    let mut total: u64 = 0;
    let mut overflow = false;
    let mut io_err: Option<String> = None;
    if let Some(ref mut out) = stdout {
        let mut chunk = [0_u8; 8192];
        loop {
            match out.read(&mut chunk) {
                Ok(0) => break,
                Ok(n) => {
                    total = total.saturating_add(n as u64);
                    if total > max_bytes {
                        overflow = true;
                        let _ = child.kill();
                        break;
                    }
                    if let Err(msg) = on_chunk(&chunk[..n]) {
                        io_err = Some(msg);
                        let _ = child.kill();
                        break;
                    }
                }
                Err(e) if e.kind() == ErrorKind::Interrupted => {}
                Err(e) => {
                    io_err = Some(format!("Download interrupted: {e}"));
                    let _ = child.kill();
                    break;
                }
            }
        }
    }
    let status = process::wait_with_deadline(&mut child, timeout, Duration::from_millis(25));
    let err_bytes = err_thread.join().unwrap_or_default();
    let err_msg = String::from_utf8_lossy(&err_bytes).trim().to_owned();

    if let Some(msg) = io_err {
        Err(CurlStreamErr::Io(msg))
    } else if overflow {
        Err(CurlStreamErr::Overflow)
    } else if status.is_none() {
        Err(CurlStreamErr::TimedOut)
    } else if !status.is_some_and(|s| s.success()) {
        Err(CurlStreamErr::Failed(err_msg))
    } else {
        Ok(total)
    }
}

/// Downloads a small UTF-8 text resource with strict URL and byte-size bounds.
pub(crate) fn download_text(
    raw_url: &str,
    max_bytes: u64,
    timeout: Duration,
) -> Result<String, String> {
    let url = validate_download_url(raw_url)?;
    let mut bytes = Vec::new();
    match run_curl_stream(&url, max_bytes, timeout, |chunk| {
        bytes.extend_from_slice(chunk);
        Ok(())
    }) {
        Ok(_) => {
            String::from_utf8(bytes).map_err(|_| "Downloaded text was not valid UTF-8.".to_owned())
        }
        Err(CurlStreamErr::Overflow) => Err(format!(
            "Response from {} exceeded {max_bytes} bytes.",
            url.origin().ascii_serialization()
        )),
        Err(CurlStreamErr::TimedOut) => Err(format!(
            "Download timed out after {} seconds.",
            timeout.as_secs()
        )),
        Err(CurlStreamErr::Io(msg)) => Err(msg),
        Err(CurlStreamErr::Failed(err_msg)) => Err(if err_msg.is_empty() {
            format!("Couldn't download from {url}.")
        } else {
            process::clean(&err_msg, &[])
        }),
    }
}

/// Streams a binary/archive download directly to `tmp_path` while hashing with SHA-256 and
/// enforcing `max_bytes`. Deletes `tmp_path` on any failure.
pub(crate) fn download_file_to_path(
    raw_url: &str,
    tmp_path: &Path,
    max_bytes: u64,
    timeout: Duration,
    label: &str,
) -> Result<(u64, String), String> {
    let url = validate_download_url(raw_url)?;
    let mut file = fs_util::open_new_temp(tmp_path, 0o600)
        .map_err(|e| format!("Couldn't create temporary file {}: {e}", tmp_path.display()))?;
    let mut hasher = Sha256::new();

    let streamed = run_curl_stream(&url, max_bytes, timeout, |chunk| {
        hasher.update(chunk);
        file.write_all(chunk)
            .map_err(|e| format!("Couldn't write downloaded {label}: {e}"))
    });
    let result = match streamed {
        Ok(0) => Err(format!("The downloaded {label} was empty.")),
        Ok(total) => file
            .sync_all()
            .map(|()| (total, hex_digest(&hasher.finalize())))
            .map_err(|e| format!("Couldn't sync downloaded {label} to disk: {e}")),
        Err(CurlStreamErr::Io(msg)) => Err(msg),
        Err(CurlStreamErr::Overflow) => Err(format!(
            "The downloaded {label} exceeded the {} MiB safety limit.",
            max_bytes / (1024 * 1024)
        )),
        Err(CurlStreamErr::TimedOut) => Err(format!(
            "Downloading {label} timed out after {} seconds.",
            timeout.as_secs()
        )),
        Err(CurlStreamErr::Failed(err_msg)) => Err(if err_msg.is_empty() {
            format!("Couldn't download {label} from {url}.")
        } else {
            format!(
                "Couldn't download {label}: {}",
                process::clean(&err_msg, &[])
            )
        }),
    };

    drop(file);
    if result.is_err() {
        let _ = fs::remove_file(tmp_path);
    }
    result
}

/// Streams a binary download directly to `tmp_path` while hashing with SHA-256 and enforcing
/// `max_bytes`. Deletes `tmp_path` on any failure.
fn download_binary_to_file(
    raw_url: &str,
    tmp_path: &Path,
    max_bytes: u64,
    timeout: Duration,
) -> Result<(u64, String), String> {
    download_file_to_path(raw_url, tmp_path, max_bytes, timeout, "mxtp binary")
}

/// Lexically normalizes `.` and `..` components without following symlinks on disk.
fn normalize_lexical(path: &Path) -> PathBuf {
    use std::path::Component;
    let mut out = PathBuf::new();
    for comp in path.components() {
        match comp {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other.as_os_str()),
        }
    }
    out
}

/// Ensures `~/.local` and `~/.local/bin` are real directories (never symlinks) and verifies
/// `~/.local/bin/mxtp` is safe to atomically replace.
///
/// # Errors
/// Returns a plain-English error if `home` isn't absolute, any directory component is a
/// symlink, or `~/.local/bin/mxtp` is a directory or an unexpected symlink.
pub fn prepare_install_destination(home: &Path) -> Result<PathBuf, String> {
    if !home.is_absolute() {
        return Err("HOME must be an absolute path.".to_owned());
    }
    let local = home.join(".local");
    let bin_dir = local.join("bin");
    fs_util::ensure_real_dir(&local, 0o755)?;
    fs_util::ensure_real_dir(&bin_dir, 0o755)?;

    let dest = bin_dir.join("mxtp");
    match fs::symlink_metadata(&dest) {
        Ok(meta) => {
            if meta.is_dir() {
                return Err(format!(
                    "Refusing to replace directory at {}.",
                    dest.display()
                ));
            }
            if meta.file_type().is_symlink() {
                // Allow replacing mxtp's own self-update symlink inside ~/.local/lib/mixtape/,
                // normalizing `..` lexically so relative `../lib/mixtape/current` works while
                // traversal escapes like `../lib/mixtape/../../../outside` are refused.
                let allowed_prefix = normalize_lexical(&local.join("lib").join("mixtape"));
                let target = fs::read_link(&dest)
                    .map_err(|e| format!("Couldn't inspect symlink {}: {e}", dest.display()))?;
                let resolved = if target.is_absolute() {
                    target
                } else {
                    bin_dir.join(target)
                };
                let normalized = normalize_lexical(&resolved);
                if !normalized.starts_with(&allowed_prefix) {
                    return Err(format!(
                        "Refusing to overwrite symlink at {} pointing outside ~/.local/lib/mixtape.",
                        dest.display()
                    ));
                }
            }
        }
        Err(e) if e.kind() == ErrorKind::NotFound => {}
        Err(e) => return Err(format!("Couldn't inspect {}: {e}", dest.display())),
    }
    Ok(dest)
}

/// Downloads `mxtp` for the current platform from `hub_origin`, verifies SHA-256 when
/// served, and installs it atomically (`0755`) to `~/.local/bin/mxtp`.
///
/// # Errors
/// Returns a plain-English error if the URL is invalid, the download fails or exceeds the
/// size cap, the SHA-256 mismatches, or the destination path is unsafe.
pub fn install_mxtp_from_hub(home: &Path, hub_origin: &str) -> Result<InstallOutcome, String> {
    let target = this_target()?;
    install_mxtp_from_hub_for_target(home, hub_origin, target, MAX_BINARY_BYTES)
}

/// Target- and limit-parameterized core of [`install_mxtp_from_hub`], for deterministic tests.
///
/// # Errors
/// Same as [`install_mxtp_from_hub`].
pub fn install_mxtp_from_hub_for_target(
    home: &Path,
    hub_origin: &str,
    target: &str,
    max_bytes: u64,
) -> Result<InstallOutcome, String> {
    let base = hub_origin.trim().trim_end_matches('/');
    let _ = validate_download_url(base)?;
    if !target
        .bytes()
        .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
        || target.is_empty()
    {
        return Err("Invalid platform target.".to_owned());
    }
    let filename = format!("mxtp-{target}");
    let binary_url = format!("{base}/install/{filename}");
    let sha_url = format!("{base}/install/{filename}.sha256");
    let script_url = format!("{base}/install");

    // 1. Prefer `<hub>/install/mxtp-<os>-<arch>.sha256` if served and valid; otherwise
    //    always fall back to extracting the build digest from `<hub>/install`. Fail closed
    //    if neither provides a valid 64-hex SHA-256 digest.
    let from_sha_file = download_text(&sha_url, 4096, META_TIMEOUT)
        .ok()
        .and_then(|sha_text| parse_sha256_text(&sha_text, Some(&filename)));

    let expected_sha = if let Some(digest) = from_sha_file {
        digest
    } else {
        let script_text = download_text(&script_url, MAX_TEXT_BYTES, META_TIMEOUT).map_err(
            |_| {
                format!(
                    "Couldn't fetch a SHA-256 checksum for {filename} from this hub. Nothing was installed."
                )
            },
        )?;
        if script_text.contains("No mxtp builds on this hub yet") {
            return Err(
                "This hub has no mxtp builds to hand out yet. Add client builds to your hub first."
                    .to_owned(),
            );
        }
        parse_install_script_sha256(&script_text, target).ok_or_else(|| {
            format!(
                "This hub didn't provide a valid SHA-256 checksum for {filename}. Nothing was installed."
            )
        })?
    };

    install_verified_binary(home, &binary_url, target, &expected_sha, max_bytes)
}

/// Resolves the latest Mixtape GitHub release tag (or `MIXTAPE_RELEASE_URL`), downloads
/// `SHA256SUMS` + `mxtp-<os>-<arch>`, requires an exact SHA-256 match, and installs
/// atomically (`0755`) to `~/.local/bin/mxtp`.
///
/// # Errors
/// Returns a plain-English error on network, release-resolution, checksum, or filesystem error.
pub fn install_mxtp_from_github(home: &Path) -> Result<InstallOutcome, String> {
    let target = this_target()?;
    let release_base = resolve_github_release_base()?;
    install_mxtp_from_release_base(home, &release_base, target, MAX_BINARY_BYTES)
}

/// Core of [`install_mxtp_from_github`] parameterized by release base URL and target,
/// always requiring a valid `SHA256SUMS` entry.
///
/// # Errors
/// Returns a plain-English error if `SHA256SUMS` is missing/invalid, checksum mismatches,
/// or installation fails.
pub fn install_mxtp_from_release_base(
    home: &Path,
    release_base: &str,
    target: &str,
    max_bytes: u64,
) -> Result<InstallOutcome, String> {
    let base = release_base.trim().trim_end_matches('/');
    let _ = validate_download_url(base)?;
    let filename = format!("mxtp-{target}");
    let sums_url = format!("{base}/SHA256SUMS");
    let sums_text = download_text(&sums_url, MAX_TEXT_BYTES, META_TIMEOUT)
        .map_err(|e| format!("Couldn't download release checksums (SHA256SUMS): {e}"))?;
    let expected = parse_sha256_text(&sums_text, Some(&filename)).ok_or_else(|| {
        format!(
            "The release SHA256SUMS file has no checksum for {filename}. Nothing was installed."
        )
    })?;
    let binary_url = format!("{base}/{filename}");
    install_verified_binary(home, &binary_url, target, &expected, max_bytes)
}

fn is_safe_release_tag(tag: &str) -> bool {
    !tag.is_empty()
        && tag != "."
        && tag != ".."
        && tag
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'-' | b'_'))
}

fn is_allowed_override_redirect_base(url: &Url) -> bool {
    if url.query().is_some() {
        return false;
    }
    if url.scheme() == "https" {
        return true;
    }
    #[cfg(test)]
    if url.scheme() == "http"
        && url
            .host_str()
            .is_some_and(|h| h == "127.0.0.1" || h.eq_ignore_ascii_case("localhost"))
    {
        return true;
    }
    false
}

/// Extracts a release from a `/releases/latest` redirect's effective URL, strictly pinned to
/// the production GitHub repository (`https://github.com/n0mahd/mixtape/releases/tag/<tag>`).
pub(crate) fn extract_release_from_effective_url(effective: &str) -> Option<ResolvedRelease> {
    let trimmed = effective.trim();
    let rest = trimmed.strip_prefix(GITHUB_RELEASE_TAG_PREFIX)?;
    let tag = rest.split(['?', '/', '#']).next().unwrap_or("");
    if !is_safe_release_tag(tag) {
        return None;
    }
    Some(ResolvedRelease {
        tag: tag.to_owned(),
        download_base: format!("{GITHUB_RELEASE_DOWNLOAD_PREFIX}{tag}"),
        release_url: format!("{GITHUB_RELEASE_TAG_PREFIX}{tag}"),
    })
}

/// Extracts a release from a `/releases/latest` redirect's effective URL, strictly pinned to
/// `<allowed_override_base>/releases/tag/<tag>` when `MIXTAPE_RELEASE_URL` is explicitly set.
pub(crate) fn extract_release_from_effective_url_for_override(
    effective: &str,
    raw_base: &str,
) -> Option<ResolvedRelease> {
    let trimmed = effective.trim();
    let base = raw_base.trim().trim_end_matches('/');
    let parsed_base = validate_download_url(base).ok()?;
    if !is_allowed_override_redirect_base(&parsed_base) {
        return None;
    }
    let tag_prefix = format!("{base}/releases/tag/");
    let rest = trimmed.strip_prefix(&tag_prefix)?;
    let tag = rest.split(['?', '/', '#']).next().unwrap_or("");
    if !is_safe_release_tag(tag) {
        return None;
    }
    Some(ResolvedRelease {
        tag: tag.to_owned(),
        download_base: format!("{base}/releases/download/{tag}"),
        release_url: format!("{tag_prefix}{tag}"),
    })
}

pub(crate) fn parse_release_override_url(raw: &str) -> Result<ResolvedRelease, String> {
    let trimmed = raw.trim().trim_end_matches('/');
    let parsed = validate_download_url(trimmed)?;
    if parsed.scheme() != "https" {
        return Err("MIXTAPE_RELEASE_URL must use https://.".to_owned());
    }
    let last_segment = parsed
        .path_segments()
        .and_then(|mut segs| segs.rfind(|s| !s.is_empty()))
        .unwrap_or("");
    let tag = if is_safe_release_tag(last_segment) {
        last_segment.to_owned()
    } else {
        String::new()
    };
    let release_url = if trimmed.starts_with(GITHUB_RELEASE_DOWNLOAD_PREFIX) && !tag.is_empty() {
        format!("{GITHUB_RELEASE_TAG_PREFIX}{tag}")
    } else {
        trimmed.to_owned()
    };
    Ok(ResolvedRelease {
        tag,
        download_base: trimmed.to_owned(),
        release_url,
    })
}

fn resolve_release_via_redirect(
    latest_url: &str,
    allowed_override_base: Option<&str>,
) -> Result<ResolvedRelease, String> {
    let curl = curl_path()?;
    let out = process::run(
        &curl,
        &[
            "--proto",
            "=https",
            "--proto-redir",
            "=https",
            "--tlsv1.2",
            "--max-redirs",
            "5",
            "-fsSLI",
            "--connect-timeout",
            "15",
            "--max-time",
            "30",
            "-o",
            "/dev/null",
            "-w",
            "%{url_effective}",
            "--",
            latest_url,
        ],
        Duration::from_secs(35),
        &[],
    );
    if !out.ok {
        return Err(
            "Couldn't reach GitHub to find the latest Mixtape release. Check your internet connection."
                .to_owned(),
        );
    }
    let resolved = match allowed_override_base {
        Some(base) => extract_release_from_effective_url_for_override(&out.text, base),
        None => extract_release_from_effective_url(&out.text),
    };
    resolved.ok_or_else(|| {
        "No published Mixtape GitHub release was found yet. Install mxtp from source or check the release page."
            .to_owned()
    })
}

/// Resolves the latest Mixtape GitHub release tag, download base URL, and release page URL
/// (honoring an HTTPS-only `MIXTAPE_RELEASE_URL` test/mirror override).
pub(crate) fn resolve_github_release() -> Result<ResolvedRelease, String> {
    if let Ok(override_url) = std::env::var("MIXTAPE_RELEASE_URL") {
        let trimmed = override_url.trim().trim_end_matches('/');
        if !trimmed.is_empty() {
            let parsed = validate_download_url(trimmed)?;
            if parsed.scheme() != "https" {
                return Err("MIXTAPE_RELEASE_URL must use https://.".to_owned());
            }
            if let Some(override_base) = trimmed.strip_suffix("/releases/latest") {
                let parsed_base = validate_download_url(override_base)?;
                if parsed_base.scheme() != "https" || parsed_base.query().is_some() {
                    return Err(
                        "MIXTAPE_RELEASE_URL must use https:// without query parameters."
                            .to_owned(),
                    );
                }
                return resolve_release_via_redirect(trimmed, Some(override_base));
            }
            return parse_release_override_url(trimmed);
        }
    }
    resolve_release_via_redirect(GITHUB_RELEASES_LATEST, None)
}

fn resolve_github_release_base() -> Result<String, String> {
    resolve_github_release().map(|r| r.download_base)
}

fn install_verified_binary(
    home: &Path,
    binary_url: &str,
    target: &str,
    expected_sha: &str,
    max_bytes: u64,
) -> Result<InstallOutcome, String> {
    if !is_sha256_hex(expected_sha) {
        return Err(format!(
            "Invalid SHA-256 checksum for mxtp-{target}. Nothing was installed."
        ));
    }
    let dest = prepare_install_destination(home)?;
    let bin_dir = dest
        .parent()
        .ok_or_else(|| "Invalid install destination.".to_owned())?;
    let tmp = fs_util::random_tmp_path(bin_dir, "mxtp");

    let (bytes, actual_sha) = download_binary_to_file(binary_url, &tmp, max_bytes, BINARY_TIMEOUT)?;
    if !actual_sha.eq_ignore_ascii_case(expected_sha) {
        let _ = fs::remove_file(&tmp);
        return Err(format!(
            "SHA-256 verification failed for mxtp-{target}: expected {expected_sha}, got {actual_sha}. Nothing was installed."
        ));
    }

    #[cfg(unix)]
    if let Err(e) = fs::set_permissions(&tmp, fs::Permissions::from_mode(0o755)) {
        let _ = fs::remove_file(&tmp);
        return Err(format!("Couldn't mark downloaded binary executable: {e}"));
    }

    if let Err(e) = fs::rename(&tmp, &dest) {
        let _ = fs::remove_file(&tmp);
        return Err(format!("Couldn't install mxtp to {}: {e}", dest.display()));
    }

    Ok(InstallOutcome {
        path: dest,
        target: target.to_owned(),
        bytes,
        sha256: actual_sha,
        checksum_verified: true,
    })
}

/// Validates a `ReadWritePaths=-/...` line printed by `mxtp sandbox-paths`.
#[cfg(any(target_os = "linux", test))]
pub(crate) fn is_safe_sandbox_path_line(line: &str) -> bool {
    let Some(rest) = line.strip_prefix("ReadWritePaths=-/") else {
        return false;
    };
    !rest.is_empty()
        && rest
            .chars()
            .all(|c| !c.is_whitespace() && !c.is_control() && !matches!(c, '"' | '\\' | '%'))
}

#[cfg(unix)]
fn write_unit_file(path: &Path, content: &str) -> Result<(), String> {
    fs_util::write_atomic_file(path, content.as_bytes(), 0o644, Some((0o755, false)))
}

/// Enables Mixtape's background sync services (`mxtp.timer` + `mxtp-wake.service` on Linux,
/// `mxtp.plist` + `mxtp-wake.plist` on macOS) without any shell commands.
#[must_use]
pub fn enable_background_sync(home: &Path, mxtp: &Path) -> RunOutput {
    #[cfg(target_os = "linux")]
    {
        enable_linux_background_sync(home, mxtp)
    }
    #[cfg(target_os = "macos")]
    {
        let _ = mxtp;
        enable_macos_background_sync(home)
    }
    #[cfg(not(any(target_os = "linux", target_os = "macos")))]
    {
        let _ = (home, mxtp);
        RunOutput::failed("Background sync setup is supported on Linux and macOS.")
    }
}

#[cfg(target_os = "linux")]
fn systemd_user_dir(home: &Path) -> PathBuf {
    std::env::var_os("XDG_CONFIG_HOME")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute())
        .unwrap_or_else(|| home.join(".config"))
        .join("systemd/user")
}

#[cfg(target_os = "linux")]
fn enable_linux_background_sync(home: &Path, mxtp: &Path) -> RunOutput {
    let Some(systemctl) = process::find_on_path("systemctl") else {
        return RunOutput::failed(
            "systemd isn't available here, so background sync wasn't enabled.",
        );
    };
    let check = process::run(
        &systemctl,
        &["--user", "show-environment"],
        Duration::from_secs(5),
        &[],
    );
    if !check.ok {
        return RunOutput::failed(
            "systemd user services aren't active for this session, so updates will only run when you press Sync now.",
        );
    }

    let units = systemd_user_dir(home);
    let mut service_text = MXTP_SERVICE.to_owned();
    let sandbox = process::run(mxtp, &["sandbox-paths"], Duration::from_secs(10), &[]);
    if sandbox.ok {
        for line in sandbox.text.lines().map(str::trim) {
            if is_safe_sandbox_path_line(line) {
                if !service_text.ends_with('\n') {
                    service_text.push('\n');
                }
                service_text.push_str(line);
                service_text.push('\n');
            }
        }
    }

    if let Err(e) = write_unit_file(&units.join("mxtp.service"), &service_text)
        .and_then(|()| write_unit_file(&units.join("mxtp.timer"), MXTP_TIMER))
        .and_then(|()| write_unit_file(&units.join("mxtp-wake.service"), MXTP_WAKE_SERVICE))
    {
        return RunOutput::failed(e);
    }

    let reload = process::run(
        &systemctl,
        &["--user", "daemon-reload"],
        Duration::from_secs(15),
        &[],
    );
    if !reload.ok {
        return RunOutput::failed(format!(
            "Couldn't reload systemd user units: {}",
            reload.text
        ));
    }
    let timer = process::run(
        &systemctl,
        &["--user", "enable", "--now", "mxtp.timer"],
        Duration::from_secs(15),
        &[],
    );
    if !timer.ok {
        return RunOutput::failed(format!("Couldn't enable mxtp.timer: {}", timer.text));
    }
    let wake = process::run(
        &systemctl,
        &["--user", "enable", "--now", "mxtp-wake.service"],
        Duration::from_secs(15),
        &[],
    );
    let text = if wake.ok {
        "Background sync enabled (mxtp.timer and mxtp-wake.service).".to_owned()
    } else {
        "Background sync enabled (mxtp.timer active; instant wake listener couldn't start)."
            .to_owned()
    };
    RunOutput {
        ok: true,
        code: Some(0),
        text,
    }
}

#[cfg(target_os = "macos")]
fn enable_macos_background_sync(home: &Path) -> RunOutput {
    let Some(launchctl) = process::find_on_path("launchctl") else {
        return RunOutput::failed("launchctl isn't available here.");
    };
    let Some(uid) = process::output("id", &["-u"]).map(|s| s.trim().to_owned()) else {
        return RunOutput::failed("Couldn't determine your user ID for launchd.");
    };
    let home_str = home.to_string_lossy();
    let agents = home.join("Library/LaunchAgents");
    let logs = home.join("Library/Logs");
    if let Err(e) = fs::create_dir_all(&agents).and_then(|()| fs::create_dir_all(&logs)) {
        return RunOutput::failed(format!("Couldn't prepare LaunchAgents folder: {e}"));
    }
    let plist_path = agents.join("mxtp.plist");
    let wake_path = agents.join("mxtp-wake.plist");
    let plist = MXTP_PLIST.replace("__HOME__", &home_str);
    let wake_plist = MXTP_WAKE_PLIST.replace("__HOME__", &home_str);
    if let Err(e) =
        write_unit_file(&plist_path, &plist).and_then(|()| write_unit_file(&wake_path, &wake_plist))
    {
        return RunOutput::failed(e);
    }

    let gui_domain = format!("gui/{uid}");
    let user_domain = format!("user/{uid}");
    let plist_str = plist_path.to_string_lossy().into_owned();
    let wake_str = wake_path.to_string_lossy().into_owned();

    let _ = process::run(
        &launchctl,
        &["bootout", &format!("{gui_domain}/dev.mxtp.mxtp")],
        Duration::from_secs(10),
        &[],
    );
    let _ = process::run(
        &launchctl,
        &["bootout", &format!("{user_domain}/dev.mxtp.mxtp")],
        Duration::from_secs(10),
        &[],
    );
    let boot = process::run(
        &launchctl,
        &["bootstrap", &gui_domain, &plist_str],
        Duration::from_secs(10),
        &[],
    );
    let timer_ok = boot.ok
        || process::run(
            &launchctl,
            &["bootstrap", &user_domain, &plist_str],
            Duration::from_secs(10),
            &[],
        )
        .ok;
    if !timer_ok {
        return RunOutput::failed("Couldn't start the launchd background sync agent.");
    }

    let _ = process::run(
        &launchctl,
        &["bootout", &format!("{gui_domain}/dev.mxtp.mxtp-wake")],
        Duration::from_secs(10),
        &[],
    );
    let _ = process::run(
        &launchctl,
        &["bootout", &format!("{user_domain}/dev.mxtp.mxtp-wake")],
        Duration::from_secs(10),
        &[],
    );
    let wake_ok = process::run(
        &launchctl,
        &["bootstrap", &gui_domain, &wake_str],
        Duration::from_secs(10),
        &[],
    )
    .ok || process::run(
        &launchctl,
        &["bootstrap", &user_domain, &wake_str],
        Duration::from_secs(10),
        &[],
    )
    .ok;

    RunOutput {
        ok: true,
        code: Some(0),
        text: if wake_ok {
            "Background sync enabled (launchd agents active).".to_owned()
        } else {
            "Background sync enabled (every-minute launchd agent active).".to_owned()
        },
    }
}

/// Installs and starts `mixtape-hub.service` via `systemctl --user` on Linux.
///
/// # Errors
/// Returns an error if the unit file cannot be written or systemd refuses to start it.
#[cfg(target_os = "linux")]
pub fn enable_linux_hub_service(home: &Path) -> Result<String, String> {
    let Some(systemctl) = process::find_on_path("systemctl") else {
        return Err("systemctl isn't available on this machine.".to_owned());
    };
    let check = process::run(
        &systemctl,
        &["--user", "show-environment"],
        Duration::from_secs(5),
        &[],
    );
    if !check.ok {
        return Err("systemd user services aren't active for this session.".to_owned());
    }
    let unit_path = systemd_user_dir(home).join("mixtape-hub.service");
    write_unit_file(&unit_path, HUB_SERVICE)?;
    let reload = process::run(
        &systemctl,
        &["--user", "daemon-reload"],
        Duration::from_secs(15),
        &[],
    );
    if !reload.ok {
        return Err(format!(
            "Couldn't reload systemd user units: {}",
            reload.text
        ));
    }
    let enable = process::run(
        &systemctl,
        &["--user", "enable", "--now", "mixtape-hub.service"],
        Duration::from_secs(15),
        &[],
    );
    if !enable.ok {
        return Err(format!(
            "Couldn't start mixtape-hub.service: {}",
            enable.text
        ));
    }
    Ok("Started mixtape-hub.service.".to_owned())
}

/// Escapes XML text special characters for macOS launchd plists.
#[cfg(unix)]
fn xml_escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for ch in s.chars() {
        match ch {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&apos;"),
            c => out.push(c),
        }
    }
    out
}

/// Path to the macOS launchd Hub agent plist (`~/Library/LaunchAgents/dev.mxtp.hub.plist`).
#[must_use]
pub fn macos_hub_plist_path(home: &Path) -> PathBuf {
    home.join("Library/LaunchAgents")
        .join(crate::services::MACOS_HUB_PLIST)
}

/// Renders the macOS launchd agent plist for `dev.mxtp.hub`
/// (`~/Library/LaunchAgents/dev.mxtp.hub.plist`).
///
/// `mxtp hub` reads its config path from `MIXTAPE_HUB_CONFIG` (defaulting to
/// `~/.config/mixtape/hub.toml`), so `ProgramArguments` invokes `[<mxtp>, "hub"]` and
/// `EnvironmentVariables` pins `HOME`, `MIXTAPE_HUB_CONFIG`, and a Homebrew-aware `PATH`.
///
/// # Errors
/// Returns an error if any path is relative, non-UTF-8, or contains ASCII control characters.
#[cfg(unix)]
pub fn render_macos_hub_plist(
    home: &Path,
    mxtp: &Path,
    hub_config: &Path,
) -> Result<String, String> {
    let validate = |p: &Path, name: &str| -> Result<String, String> {
        if !p.is_absolute() {
            return Err(format!("{name} must be an absolute path: {}", p.display()));
        }
        let s = p
            .to_str()
            .ok_or_else(|| format!("{name} isn't valid UTF-8: {}", p.display()))?;
        if s.chars().any(char::is_control) {
            return Err(format!(
                "{name} contains control characters: {}",
                p.display()
            ));
        }
        Ok(s.to_owned())
    };
    let home_raw = validate(home, "HOME")?;
    let home_trimmed = home_raw.trim_end_matches('/');
    if home_trimmed.is_empty() {
        return Err("HOME cannot be the root directory.".to_owned());
    }
    let mxtp_raw = validate(mxtp, "mxtp binary path")?;
    let cfg_raw = validate(hub_config, "hub config path")?;

    let home_xml = xml_escape(home_trimmed);
    let mxtp_xml = xml_escape(&mxtp_raw);
    let cfg_xml = xml_escape(&cfg_raw);
    let label = crate::services::MACOS_HUB_LABEL;

    Ok(format!(
        "\
<?xml version=\"1.0\" encoding=\"UTF-8\"?>
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">
<!-- Mixtape Hub on macOS: launchd user agent managed by Mixtape Desktop. -->
<plist version=\"1.0\">
<dict>
  <key>Label</key>
  <string>{label}</string>
  <key>ProgramArguments</key>
  <array>
    <string>{mxtp_xml}</string>
    <string>hub</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>{home_xml}</string>
    <key>MIXTAPE_HUB_CONFIG</key>
    <string>{cfg_xml}</string>
    <key>PATH</key>
    <string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>5</integer>
  <key>Umask</key>
  <integer>63</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>{home_xml}/Library/Logs/mixtape-hub.log</string>
  <key>StandardErrorPath</key>
  <string>{home_xml}/Library/Logs/mixtape-hub.log</string>
</dict>
</plist>
"
    ))
}

/// Atomically writes `~/Library/LaunchAgents/dev.mxtp.hub.plist` with mode `0600`,
/// refusing symlinks along `~/Library`, `~/Library/LaunchAgents`, `~/Library/Logs`,
/// `~/Library/Logs/mixtape-hub.log`, and the plist destination itself.
///
/// # Errors
/// Returns an error if any path is invalid, a symlink or non-regular file is encountered,
/// or writing fails.
#[cfg(unix)]
pub fn write_macos_hub_plist(
    home: &Path,
    mxtp: &Path,
    hub_config: &Path,
) -> Result<PathBuf, String> {
    let plist = render_macos_hub_plist(home, mxtp, hub_config)?;
    let library = home.join("Library");
    let agents = library.join("LaunchAgents");
    let logs = library.join("Logs");
    fs_util::ensure_real_dir(&library, 0o755)?;
    fs_util::ensure_real_dir(&agents, 0o755)?;
    fs_util::ensure_real_dir(&logs, 0o755)?;
    fs_util::ensure_regular_or_absent(&logs.join("mixtape-hub.log"), "hub log")?;

    let plist_path = macos_hub_plist_path(home);
    fs_util::write_atomic_file(&plist_path, plist.as_bytes(), 0o600, None)?;
    Ok(plist_path)
}

#[cfg(target_os = "macos")]
const MACOS_LAUNCHCTL: &str = "/bin/launchctl";
#[cfg(target_os = "macos")]
const MACOS_ID: &str = "/usr/bin/id";

/// Installs and starts `dev.mxtp.hub` via `launchctl` on macOS.
///
/// # Errors
/// Returns an error if the plist cannot be written or `launchctl` fails to load or start it.
#[cfg(target_os = "macos")]
pub fn enable_macos_hub_service(home: &Path, mxtp: &Path) -> Result<String, String> {
    let launchctl = Path::new(MACOS_LAUNCHCTL);
    if !process::is_safe_executable(launchctl) {
        return Err(format!("{MACOS_LAUNCHCTL} isn't available on this Mac."));
    }
    let id_bin = Path::new(MACOS_ID);
    if !process::is_safe_executable(id_bin) {
        return Err(format!("{MACOS_ID} isn't available on this Mac."));
    }
    let uid_out = process::run(id_bin, &["-u"], Duration::from_secs(5), &[]);
    if !uid_out.ok {
        return Err("Couldn't determine your user ID for launchd.".to_owned());
    }
    let uid = uid_out.text.trim();
    if uid.is_empty() || !uid.bytes().all(|b| b.is_ascii_digit()) {
        return Err(format!("Unexpected user ID for launchd: {uid:?}."));
    }
    let hub_config = home.join(".config/mixtape/hub.toml");
    let plist_path = write_macos_hub_plist(home, mxtp, &hub_config)?;
    let plist_str = plist_path
        .to_str()
        .ok_or_else(|| format!("{} isn't valid UTF-8.", plist_path.display()))?;

    let label = crate::services::MACOS_HUB_LABEL;
    let gui_domain = format!("gui/{uid}");
    let user_domain = format!("user/{uid}");
    let _ = process::run(
        launchctl,
        &["bootout", &format!("{gui_domain}/{label}")],
        Duration::from_secs(10),
        &[],
    );
    let _ = process::run(
        launchctl,
        &["bootout", &format!("{user_domain}/{label}")],
        Duration::from_secs(10),
        &[],
    );

    let gui_boot = process::run(
        launchctl,
        &["bootstrap", &gui_domain, plist_str],
        Duration::from_secs(10),
        &[],
    );
    let domain = if gui_boot.ok {
        gui_domain
    } else {
        let user_boot = process::run(
            launchctl,
            &["bootstrap", &user_domain, plist_str],
            Duration::from_secs(10),
            &[],
        );
        if !user_boot.ok {
            let detail = if user_boot.text.trim().is_empty() {
                gui_boot.text.trim()
            } else {
                user_boot.text.trim()
            };
            return Err(if detail.is_empty() {
                format!("Couldn't load {label} with launchctl.")
            } else {
                format!("Couldn't load {label} with launchctl: {detail}")
            });
        }
        user_domain
    };

    let target = format!("{domain}/{label}");
    let kick = process::run(
        launchctl,
        &["kickstart", &target],
        Duration::from_secs(10),
        &[],
    );
    if !kick.ok {
        let detail = kick.text.trim();
        return Err(if detail.is_empty() {
            format!("Couldn't start {label} with launchctl.")
        } else {
            format!("Couldn't start {label} with launchctl: {detail}")
        });
    }
    Ok(format!("Started {label} launchd service."))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::net::TcpListener;

    fn sha256_of(bytes: &[u8]) -> String {
        hex_digest(&Sha256::digest(bytes))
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
    fn download_url_validator_enforces_https_except_loopback_and_tailscale() {
        for ok in [
            "https://hub.example.com/install/mxtp-linux-x86_64",
            "https://box.tailnet.ts.net:7443/install/mxtp-macos-aarch64",
            "http://127.0.0.1:7443/install/mxtp-linux-x86_64",
            "http://localhost:7443/install/mxtp-linux-x86_64",
            "http://box.tailnet.ts.net:7443/install/mxtp-linux-x86_64",
        ] {
            assert!(validate_download_url(ok).is_ok(), "rejected {ok}");
        }
        for bad in [
            "",
            "http://hub.example.com/install/mxtp-linux-x86_64",
            "http://box.ts.net.evil.com/install/mxtp-linux-x86_64",
            "http://.ts.net/install/mxtp-linux-x86_64",
            "file:///etc/passwd",
            "ftp://hub.example.com/mxtp",
            "https://user:pass@hub.example.com/mxtp",
            "https://hub.example.com/mxtp#frag",
            "https://hub.example.com/mxtp --output /tmp/x",
            "https://hub.example.com/mxtp\n",
        ] {
            assert!(validate_download_url(bad).is_err(), "accepted {bad:?}");
        }
    }

    #[test]
    fn parses_sha256_files_and_install_scripts() {
        let hex = "a".repeat(64);
        assert_eq!(
            parse_sha256_text(&hex, Some("mxtp-linux-x86_64")),
            Some(hex.clone())
        );
        assert_eq!(
            parse_sha256_text(
                &format!("{hex}  mxtp-linux-x86_64\n"),
                Some("mxtp-linux-x86_64")
            ),
            Some(hex.clone())
        );
        assert_eq!(
            parse_sha256_text(
                &format!("{}  other\n{hex} *mxtp-macos-aarch64\n", "b".repeat(64)),
                Some("mxtp-macos-aarch64")
            ),
            Some(hex.clone())
        );
        assert_eq!(
            parse_sha256_text(&format!("{hex}  other\n"), Some("mxtp-linux-x86_64")),
            None
        );

        let script = format!(
            "case \"$os-$arch\" in\n  linux-x86_64) sum={hex} ;;\n  macos-aarch64) sum={} ;;\nesac\n",
            "c".repeat(64)
        );
        assert_eq!(
            parse_install_script_sha256(&script, "linux-x86_64"),
            Some(hex)
        );
        assert_eq!(
            parse_install_script_sha256(&script, "macos-aarch64"),
            Some("c".repeat(64))
        );
        assert_eq!(parse_install_script_sha256(&script, "windows-x86_64"), None);
    }

    #[test]
    fn validates_sandbox_path_lines_strictly() {
        assert!(is_safe_sandbox_path_line("ReadWritePaths=-/srv/projects"));
        for bad in [
            "ReadWritePaths=/srv/projects",
            "ReadWritePaths=-relative/path",
            "ReadWritePaths=-/srv/a b",
            "ReadWritePaths=-/srv/%h",
            "ReadWritePaths=-/srv/\"x\"",
            "ExecStart=/bin/sh",
        ] {
            assert!(!is_safe_sandbox_path_line(bad), "accepted {bad:?}");
        }
    }

    #[cfg(unix)]
    #[test]
    fn installs_from_hub_with_sha256_file_and_script_fallback() {
        let payload = b"#!/bin/sh\necho mxtp-test\n".to_vec();
        let sum = sha256_of(&payload);

        // 1. Direct `.sha256` file served alongside binary.
        let hub1 = spawn_mock_http(vec![
            (
                "/install/mxtp-linux-x86_64.sha256".into(),
                200,
                format!("{sum}  mxtp-linux-x86_64\n").into_bytes(),
            ),
            ("/install/mxtp-linux-x86_64".into(), 200, payload.clone()),
        ]);
        let home1 = tempfile::tempdir().unwrap();
        let outcome =
            install_mxtp_from_hub_for_target(home1.path(), &hub1, "linux-x86_64", MAX_BINARY_BYTES)
                .unwrap();
        assert!(outcome.checksum_verified);
        assert_eq!(outcome.sha256, sum);
        assert_eq!(outcome.bytes, payload.len() as u64);
        assert_eq!(fs::read(&outcome.path).unwrap(), payload);
        assert_eq!(
            fs::metadata(&outcome.path).unwrap().permissions().mode() & 0o777,
            0o755
        );

        // 2. Fallback to `/install` script checksum (how current hubs serve checksums).
        let script = format!("#!/bin/sh\n  linux-x86_64) sum={sum} ;;\n");
        let hub2 = spawn_mock_http(vec![
            ("/install".into(), 200, script.into_bytes()),
            ("/install/mxtp-linux-x86_64".into(), 200, payload.clone()),
        ]);
        let home2 = tempfile::tempdir().unwrap();
        let outcome2 =
            install_mxtp_from_hub_for_target(home2.path(), &hub2, "linux-x86_64", MAX_BINARY_BYTES)
                .unwrap();
        assert!(outcome2.checksum_verified);
        assert_eq!(outcome2.sha256, sum);
        assert_eq!(fs::read(&outcome2.path).unwrap(), payload);
    }

    #[cfg(unix)]
    #[test]
    fn fails_closed_on_sha256_mismatch_and_oversized_binary() {
        let payload = b"not-the-expected-binary".to_vec();
        let wrong_sum = "0".repeat(64);
        let hub = spawn_mock_http(vec![
            (
                "/install/mxtp-linux-x86_64.sha256".into(),
                200,
                wrong_sum.into_bytes(),
            ),
            ("/install/mxtp-linux-x86_64".into(), 200, payload),
        ]);
        let home = tempfile::tempdir().unwrap();
        let err =
            install_mxtp_from_hub_for_target(home.path(), &hub, "linux-x86_64", MAX_BINARY_BYTES)
                .unwrap_err();
        assert!(err.contains("SHA-256 verification failed"), "{err}");
        assert!(!home.path().join(".local/bin/mxtp").exists());
        // No leftover temp files.
        let leftover: Vec<_> = fs::read_dir(home.path().join(".local/bin"))
            .unwrap()
            .collect();
        assert!(leftover.is_empty(), "leftover files: {leftover:?}");

        // Oversized download is aborted and cleaned up.
        let big = vec![b'A'; 4096];
        let big_sum = sha256_of(&big);
        let hub_big = spawn_mock_http(vec![
            (
                "/install/mxtp-linux-x86_64.sha256".into(),
                200,
                big_sum.into_bytes(),
            ),
            ("/install/mxtp-linux-x86_64".into(), 200, big),
        ]);
        let home_big = tempfile::tempdir().unwrap();
        let err_big =
            install_mxtp_from_hub_for_target(home_big.path(), &hub_big, "linux-x86_64", 1024)
                .unwrap_err();
        assert!(err_big.contains("safety limit"), "{err_big}");
        assert!(!home_big.path().join(".local/bin/mxtp").exists());
    }

    #[cfg(unix)]
    #[test]
    fn refuses_symlink_directory_or_external_target_symlink() {
        use std::os::unix::fs::symlink;

        let home = tempfile::tempdir().unwrap();
        let outside = tempfile::tempdir().unwrap();
        fs::create_dir_all(home.path().join(".local")).unwrap();
        symlink(outside.path(), home.path().join(".local/bin")).unwrap();
        let err = prepare_install_destination(home.path()).unwrap_err();
        assert!(err.contains("symlink"), "{err}");

        let home2 = tempfile::tempdir().unwrap();
        let bin_dir = home2.path().join(".local/bin");
        fs::create_dir_all(&bin_dir).unwrap();
        let victim = outside.path().join("victim");
        fs::write(&victim, b"precious").unwrap();
        symlink(&victim, bin_dir.join("mxtp")).unwrap();
        let err2 = prepare_install_destination(home2.path()).unwrap_err();
        assert!(err2.contains("symlink"), "{err2}");
        assert_eq!(fs::read(&victim).unwrap(), b"precious");

        // Self-update symlink inside ~/.local/lib/mixtape/ IS allowed to be atomically replaced
        // (both absolute and relative `../lib/mixtape/current`).
        let home3 = tempfile::tempdir().unwrap();
        let bin3 = home3.path().join(".local/bin");
        let lib3 = home3.path().join(".local/lib/mixtape");
        fs::create_dir_all(&bin3).unwrap();
        fs::create_dir_all(&lib3).unwrap();
        symlink(lib3.join("current"), bin3.join("mxtp")).unwrap();
        assert!(prepare_install_destination(home3.path()).is_ok());

        fs::remove_file(bin3.join("mxtp")).unwrap();
        symlink("../lib/mixtape/current", bin3.join("mxtp")).unwrap();
        assert!(prepare_install_destination(home3.path()).is_ok());

        // Traversal escape out of ~/.local/lib/mixtape via `..` MUST be refused.
        fs::remove_file(bin3.join("mxtp")).unwrap();
        symlink(lib3.join("../../../outside/victim"), bin3.join("mxtp")).unwrap();
        let err_escape = prepare_install_destination(home3.path()).unwrap_err();
        assert!(err_escape.contains("symlink"), "{err_escape}");

        fs::remove_file(bin3.join("mxtp")).unwrap();
        symlink("../lib/mixtape/../../../outside/victim", bin3.join("mxtp")).unwrap();
        let err_rel_escape = prepare_install_destination(home3.path()).unwrap_err();
        assert!(err_rel_escape.contains("symlink"), "{err_rel_escape}");
    }

    #[test]
    fn http_downloads_never_pass_curl_location_flag() {
        let http_local = Url::parse("http://127.0.0.1:7443/install/mxtp-linux-x86_64").unwrap();
        let http_args = curl_args_for(&http_local, Duration::from_secs(30));
        assert!(!http_args.iter().any(|a| a == "--location" || a == "-L"));
        assert!(!http_args.iter().any(|a| a == "--proto-redir"));
        assert!(http_args.windows(2).any(|w| w == ["--proto", "=http"]));

        let http_ts =
            Url::parse("http://box.tailnet.ts.net:7443/install/mxtp-linux-x86_64").unwrap();
        let ts_args = curl_args_for(&http_ts, Duration::from_secs(30));
        assert!(!ts_args.iter().any(|a| a == "--location" || a == "-L"));

        let https_url = Url::parse("https://hub.example.com/install/mxtp-linux-x86_64").unwrap();
        let https_args = curl_args_for(&https_url, Duration::from_secs(30));
        assert!(https_args.iter().any(|a| a == "--location"));
        assert!(https_args.windows(2).any(|w| w == ["--max-redirs", "5"]));
        assert!(https_args.windows(2).any(|w| w == ["--proto", "=https"]));
        assert!(
            https_args
                .windows(2)
                .any(|w| w == ["--proto-redir", "=https"])
        );
        assert!(https_args.iter().any(|a| a == "--tlsv1.2"));
    }

    #[cfg(unix)]
    #[test]
    fn fails_closed_when_hub_serves_missing_or_corrupt_checksum() {
        let payload = b"#!/bin/sh\necho unverified\n".to_vec();
        let sum = sha256_of(&payload);

        // 1. Neither `.sha256` nor `/install` served -> fails closed, nothing installed.
        let hub_missing = spawn_mock_http(vec![(
            "/install/mxtp-linux-x86_64".into(),
            200,
            payload.clone(),
        )]);
        let home1 = tempfile::tempdir().unwrap();
        let err1 = install_mxtp_from_hub_for_target(
            home1.path(),
            &hub_missing,
            "linux-x86_64",
            MAX_BINARY_BYTES,
        )
        .unwrap_err();
        assert!(err1.contains("SHA-256 checksum"), "{err1}");
        assert!(!home1.path().join(".local/bin/mxtp").exists());

        // 2. Corrupt HTTP 200 `.sha256` falls back to `/install` and succeeds when valid.
        let script = format!("#!/bin/sh\n  linux-x86_64) sum={sum} ;;\n");
        let hub_fallback = spawn_mock_http(vec![
            (
                "/install/mxtp-linux-x86_64.sha256".into(),
                200,
                b"<html>not a checksum</html>".to_vec(),
            ),
            ("/install".into(), 200, script.into_bytes()),
            ("/install/mxtp-linux-x86_64".into(), 200, payload.clone()),
        ]);
        let home2 = tempfile::tempdir().unwrap();
        let outcome = install_mxtp_from_hub_for_target(
            home2.path(),
            &hub_fallback,
            "linux-x86_64",
            MAX_BINARY_BYTES,
        )
        .unwrap();
        assert!(outcome.checksum_verified);
        assert_eq!(fs::read(&outcome.path).unwrap(), payload);

        // 3. Corrupt HTTP 200 `.sha256` with unparseable `/install` fails closed.
        let hub_corrupt = spawn_mock_http(vec![
            (
                "/install/mxtp-linux-x86_64.sha256".into(),
                200,
                b"not-hex".to_vec(),
            ),
            (
                "/install".into(),
                200,
                b"#!/bin/sh\necho no sums\n".to_vec(),
            ),
            ("/install/mxtp-linux-x86_64".into(), 200, payload),
        ]);
        let home3 = tempfile::tempdir().unwrap();
        let err3 = install_mxtp_from_hub_for_target(
            home3.path(),
            &hub_corrupt,
            "linux-x86_64",
            MAX_BINARY_BYTES,
        )
        .unwrap_err();
        assert!(err3.contains("valid SHA-256 checksum"), "{err3}");
        assert!(!home3.path().join(".local/bin/mxtp").exists());
    }

    #[cfg(unix)]
    #[test]
    fn installs_from_release_base_requiring_sha256sums() {
        let payload = b"#!/bin/sh\necho release-mxtp\n".to_vec();
        let sum = sha256_of(&payload);
        let release = spawn_mock_http(vec![
            (
                "/SHA256SUMS".into(),
                200,
                format!("{sum}  mxtp-linux-x86_64\n").into_bytes(),
            ),
            ("/mxtp-linux-x86_64".into(), 200, payload.clone()),
        ]);
        let home = tempfile::tempdir().unwrap();
        let outcome =
            install_mxtp_from_release_base(home.path(), &release, "linux-x86_64", MAX_BINARY_BYTES)
                .unwrap();
        assert!(outcome.checksum_verified);
        assert_eq!(fs::read(&outcome.path).unwrap(), payload);

        // Missing entry in SHA256SUMS fails closed.
        let bad_release = spawn_mock_http(vec![
            (
                "/SHA256SUMS".into(),
                200,
                format!("{sum}  other-file\n").into_bytes(),
            ),
            ("/mxtp-linux-x86_64".into(), 200, payload),
        ]);
        let home2 = tempfile::tempdir().unwrap();
        let err = install_mxtp_from_release_base(
            home2.path(),
            &bad_release,
            "linux-x86_64",
            MAX_BINARY_BYTES,
        )
        .unwrap_err();
        assert!(err.contains("SHA256SUMS"), "{err}");
    }

    #[cfg(unix)]
    #[test]
    fn macos_hub_plist_renders_escaped_xml_and_validates_paths() {
        let home = Path::new("/Users/alice/");
        let mxtp = Path::new("/Users/alice/.local/bin/mxtp");
        let cfg = Path::new("/Users/alice/.config/mixtape/hub.toml");
        let plist = render_macos_hub_plist(home, mxtp, cfg).unwrap();

        assert!(plist.contains("<string>dev.mxtp.hub</string>"));
        assert!(plist.contains(
            "<key>ProgramArguments</key>\n  <array>\n    <string>/Users/alice/.local/bin/mxtp</string>\n    <string>hub</string>\n  </array>"
        ));
        assert!(plist.contains("<key>HOME</key>\n    <string>/Users/alice</string>"));
        assert!(
            plist.contains(
                "<key>MIXTAPE_HUB_CONFIG</key>\n    <string>/Users/alice/.config/mixtape/hub.toml</string>"
            )
        );
        assert!(plist.contains("<key>RunAtLoad</key>\n  <true/>"));
        assert!(plist.contains("<key>KeepAlive</key>\n  <true/>"));
        assert!(plist.contains("<key>Umask</key>\n  <integer>63</integer>"));
        assert!(plist.contains("<string>/Users/alice/Library/Logs/mixtape-hub.log</string>"));

        // XML special characters in user/binary/config paths are strictly escaped.
        let special_home = Path::new("/Users/a&b<c>\"d'e");
        let special_mxtp = special_home.join(".local/bin/mxtp");
        let special_cfg = special_home.join(".config/mixtape/hub.toml");
        let escaped = render_macos_hub_plist(special_home, &special_mxtp, &special_cfg).unwrap();
        let want = "/Users/a&amp;b&lt;c&gt;&quot;d&apos;e";
        assert!(escaped.contains(&format!("<string>{want}/.local/bin/mxtp</string>")));
        assert!(escaped.contains(&format!("<string>{want}/.config/mixtape/hub.toml</string>")));
        assert!(escaped.contains(&format!(
            "<string>{want}/Library/Logs/mixtape-hub.log</string>"
        )));
        assert!(!escaped.contains("<c>"));

        // Relative paths, root HOME, and control characters are rejected.
        assert!(render_macos_hub_plist(Path::new("relative"), mxtp, cfg).is_err());
        assert!(render_macos_hub_plist(Path::new("/"), mxtp, cfg).is_err());
        assert!(render_macos_hub_plist(home, Path::new("mxtp"), cfg).is_err());
        assert!(render_macos_hub_plist(home, mxtp, Path::new("hub.toml")).is_err());
        assert!(render_macos_hub_plist(Path::new("/Users/bad\nname"), mxtp, cfg).is_err());
    }

    #[cfg(unix)]
    #[test]
    fn macos_hub_plist_writer_enforces_0600_and_refuses_symlinks() {
        use std::os::unix::fs::symlink;

        let home = tempfile::tempdir().unwrap();
        let mxtp = home.path().join(".local/bin/mxtp");
        let cfg = home.path().join(".config/mixtape/hub.toml");

        let plist_path = write_macos_hub_plist(home.path(), &mxtp, &cfg).unwrap();
        assert_eq!(
            plist_path,
            home.path().join("Library/LaunchAgents/dev.mxtp.hub.plist")
        );
        assert_eq!(
            fs::metadata(&plist_path).unwrap().permissions().mode() & 0o777,
            0o600
        );
        let body = fs::read_to_string(&plist_path).unwrap();
        assert!(body.contains("<string>dev.mxtp.hub</string>"));
        assert!(body.contains(&mxtp.to_string_lossy().into_owned()));

        // Re-writing atomically replaces an existing regular plist file.
        let mxtp2 = home.path().join(".local/bin/mxtp-new");
        write_macos_hub_plist(home.path(), &mxtp2, &cfg).unwrap();
        assert!(
            fs::read_to_string(&plist_path)
                .unwrap()
                .contains("mxtp-new")
        );

        // Symlink at ~/Library/LaunchAgents/dev.mxtp.hub.plist is refused.
        let outside = tempfile::tempdir().unwrap();
        let victim = outside.path().join("victim.plist");
        fs::write(&victim, "keep-me").unwrap();
        fs::remove_file(&plist_path).unwrap();
        symlink(&victim, &plist_path).unwrap();
        let err = write_macos_hub_plist(home.path(), &mxtp, &cfg).unwrap_err();
        assert!(err.contains("symlink"), "{err}");
        assert_eq!(fs::read_to_string(&victim).unwrap(), "keep-me");

        // Symlinked ~/Library/LaunchAgents directory is refused.
        let home2 = tempfile::tempdir().unwrap();
        fs::create_dir_all(home2.path().join("Library")).unwrap();
        symlink(outside.path(), home2.path().join("Library/LaunchAgents")).unwrap();
        let err2 = write_macos_hub_plist(home2.path(), &mxtp, &cfg).unwrap_err();
        assert!(err2.contains("symlink"), "{err2}");

        // Symlinked ~/Library directory is refused.
        let home3 = tempfile::tempdir().unwrap();
        symlink(outside.path(), home3.path().join("Library")).unwrap();
        let err3 = write_macos_hub_plist(home3.path(), &mxtp, &cfg).unwrap_err();
        assert!(err3.contains("symlink"), "{err3}");

        // Existing regular ~/Library/Logs/mixtape-hub.log is allowed.
        let home4 = tempfile::tempdir().unwrap();
        let logs4 = home4.path().join("Library/Logs");
        fs::create_dir_all(&logs4).unwrap();
        fs::write(logs4.join("mixtape-hub.log"), "existing log\n").unwrap();
        assert!(write_macos_hub_plist(home4.path(), &mxtp, &cfg).is_ok());

        // Symlink at ~/Library/Logs/mixtape-hub.log is refused.
        let log_victim = outside.path().join("log-victim");
        fs::write(&log_victim, "do-not-touch").unwrap();
        fs::remove_file(logs4.join("mixtape-hub.log")).unwrap();
        symlink(&log_victim, logs4.join("mixtape-hub.log")).unwrap();
        let err4 = write_macos_hub_plist(home4.path(), &mxtp, &cfg).unwrap_err();
        assert!(err4.contains("symlink"), "{err4}");
        assert_eq!(fs::read_to_string(&log_victim).unwrap(), "do-not-touch");

        // Non-regular file (directory) at ~/Library/Logs/mixtape-hub.log is refused.
        fs::remove_file(logs4.join("mixtape-hub.log")).unwrap();
        fs::create_dir(logs4.join("mixtape-hub.log")).unwrap();
        let err5 = write_macos_hub_plist(home4.path(), &mxtp, &cfg).unwrap_err();
        assert!(err5.contains("non-regular"), "{err5}");
    }

    #[test]
    fn production_release_redirect_pins_strictly_to_official_github_https_prefix() {
        // Official GitHub HTTPS tag URL is accepted.
        let ok = extract_release_from_effective_url(
            "https://github.com/n0mahd/mixtape/releases/tag/v0.2.3",
        )
        .unwrap();
        assert_eq!(ok.tag, "v0.2.3");
        assert_eq!(
            ok.download_base,
            "https://github.com/n0mahd/mixtape/releases/download/v0.2.3"
        );
        assert_eq!(
            ok.release_url,
            "https://github.com/n0mahd/mixtape/releases/tag/v0.2.3"
        );

        // Arbitrary third-party hosts, plain HTTP, other GitHub repos, and unsafe tags MUST fail.
        for bad in [
            "https://evil.example/foo/releases/tag/v9.9.9",
            "http://github.com/n0mahd/mixtape/releases/tag/v9.9.9",
            "https://github.com/other/mixtape/releases/tag/v9.9.9",
            "https://github.com/n0mahd/mixtape/releases/latest",
            "https://github.com/n0mahd/mixtape/releases/tag/..",
            "http://127.0.0.1:8080/releases/tag/v9.9.9",
        ] {
            assert_eq!(
                extract_release_from_effective_url(bad),
                None,
                "production redirect parser unexpectedly accepted {bad}"
            );
        }
    }

    #[test]
    fn override_release_redirect_pins_strictly_to_validated_override_base() {
        let base = "https://mirror.example/mixtape";
        let ok = extract_release_from_effective_url_for_override(
            "https://mirror.example/mixtape/releases/tag/v1.2.3",
            base,
        )
        .unwrap();
        assert_eq!(ok.tag, "v1.2.3");
        assert_eq!(
            ok.download_base,
            "https://mirror.example/mixtape/releases/download/v1.2.3"
        );
        assert_eq!(
            ok.release_url,
            "https://mirror.example/mixtape/releases/tag/v1.2.3"
        );

        // Redirect escaping the configured override base or downgrading to HTTP is rejected.
        for bad in [
            "https://evil.example/mixtape/releases/tag/v9.9.9",
            "http://mirror.example/mixtape/releases/tag/v1.2.3",
            "https://mirror.example/other/releases/tag/v1.2.3",
            "https://github.com/n0mahd/mixtape/releases/tag/v1.2.3",
        ] {
            assert_eq!(
                extract_release_from_effective_url_for_override(bad, base),
                None,
                "override redirect parser unexpectedly accepted {bad}"
            );
        }

        // Non-HTTPS non-loopback override base is rejected even if effective matches it.
        assert_eq!(
            extract_release_from_effective_url_for_override(
                "http://evil.example/foo/releases/tag/v9.9.9",
                "http://evil.example/foo",
            ),
            None
        );

        // In tests, loopback HTTP mock override base stays pinned to that exact host:port/path.
        let local_base = "http://127.0.0.1:18080/mock";
        let local_ok = extract_release_from_effective_url_for_override(
            "http://127.0.0.1:18080/mock/releases/tag/v0.9.0",
            local_base,
        )
        .unwrap();
        assert_eq!(local_ok.tag, "v0.9.0");
        assert_eq!(
            extract_release_from_effective_url_for_override(
                "http://127.0.0.1:18081/mock/releases/tag/v0.9.0",
                local_base,
            ),
            None
        );
    }
}
