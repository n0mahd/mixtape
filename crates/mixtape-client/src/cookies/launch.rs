//! Launching a dedicated Chromium-family browser for cookie sink injection on
//! `127.0.0.1:<port>`.
//!
//! Chrome/Chromium 136+ ignores `--remote-debugging-port` on the default profile folder,
//! so `mixtaped cookies launch` starts an installed Chromium browser with its own
//! `0700` `--user-data-dir` under Mixtape's state folder and `--remote-debugging-address=127.0.0.1`.

use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use mixtape_core::cookies::{Browser, BrowserFamily};

use crate::config::Paths;

use super::cdp;
use super::discover::Os;

/// How long to wait for the launched browser's `DevTools` socket to answer.
const READY_TIMEOUT: Duration = Duration::from_secs(8);
const POLL_STEP: Duration = Duration::from_millis(200);

/// Result of launching (or finding an already-open) sink browser.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Launched {
    pub browser: String,
    pub port: u16,
    pub already_running: bool,
    pub profile_dir: PathBuf,
}

/// Candidate Linux binary names per Chromium-family browser.
fn linux_bins(browser: Browser) -> &'static [&'static str] {
    match browser {
        Browser::Chrome => &["google-chrome-stable", "google-chrome"],
        Browser::Chromium => &["chromium", "chromium-browser"],
        Browser::Brave => &["brave-browser", "brave"],
        Browser::Edge => &["microsoft-edge-stable", "microsoft-edge"],
        _ => &[],
    }
}

/// Candidate macOS `.app` executable paths (relative to `/Applications` or `~/Applications`).
fn macos_apps(browser: Browser) -> &'static [&'static str] {
    match browser {
        Browser::Chrome => &["Google Chrome.app/Contents/MacOS/Google Chrome"],
        Browser::Chromium => &["Chromium.app/Contents/MacOS/Chromium"],
        Browser::Brave => &["Brave Browser.app/Contents/MacOS/Brave Browser"],
        Browser::Edge => &["Microsoft Edge.app/Contents/MacOS/Microsoft Edge"],
        _ => &[],
    }
}

/// The default order browsers are searched when the user didn't pick one.
const SEARCH_ORDER: [Browser; 4] = [
    Browser::Chrome,
    Browser::Chromium,
    Browser::Brave,
    Browser::Edge,
];

fn is_executable(path: &Path) -> bool {
    let Ok(meta) = std::fs::metadata(path) else {
        return false;
    };
    if !meta.is_file() {
        return false;
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt as _;
        meta.permissions().mode() & 0o111 != 0
    }
    #[cfg(not(unix))]
    {
        true
    }
}

fn find_on_linux(home: &Path, browser: Browser) -> Option<PathBuf> {
    let names = linux_bins(browser);
    if names.is_empty() {
        return None;
    }
    let mut dirs: Vec<PathBuf> =
        std::env::var_os("PATH").map_or_default(|p| std::env::split_paths(&p).collect());
    for extra in [
        home.join(".local/bin"),
        PathBuf::from("/usr/local/bin"),
        PathBuf::from("/usr/bin"),
        PathBuf::from("/snap/bin"),
    ] {
        if !dirs.contains(&extra) {
            dirs.push(extra);
        }
    }
    for name in names {
        for dir in &dirs {
            let candidate = dir.join(name);
            if is_executable(&candidate) {
                return Some(candidate);
            }
        }
    }
    None
}

fn find_on_macos(home: &Path, browser: Browser) -> Option<PathBuf> {
    let rels = macos_apps(browser);
    let roots = [PathBuf::from("/Applications"), home.join("Applications")];
    for rel in rels {
        for root in &roots {
            let candidate = root.join(rel);
            if is_executable(&candidate) {
                return Some(candidate);
            }
        }
    }
    None
}

/// Finds an executable Chromium-family browser binary on `os`.
#[must_use]
pub fn find_binary(home: &Path, os: Os, browser: Browser) -> Option<PathBuf> {
    match os {
        Os::Linux => find_on_linux(home, browser),
        Os::MacOs => find_on_macos(home, browser),
    }
}

/// Picks a launchable Chromium-family browser, honoring `preferred` if set.
///
/// # Errors
/// No supported Chromium-family browser is installed, or `preferred` isn't a sink browser.
pub fn pick_browser(
    home: &Path,
    os: Os,
    preferred: Option<Browser>,
    configured: &[String],
) -> Result<(Browser, PathBuf), String> {
    if let Some(b) = preferred {
        if b.family() != BrowserFamily::Chromium
            || (linux_bins(b).is_empty() && macos_apps(b).is_empty())
        {
            return Err(format!(
                "{} can't be launched as a cookie sink; use Chrome, Chromium, Brave or Edge",
                b.name()
            ));
        }
        return find_binary(home, os, b)
            .map(|p| (b, p))
            .ok_or_else(|| format!("{} isn't installed on this machine", b.name()));
    }
    let mut order: Vec<Browser> = configured
        .iter()
        .filter_map(|s| Browser::from_slug(s.split(':').next().unwrap_or_default()))
        .filter(|b| SEARCH_ORDER.contains(b))
        .collect();
    for b in SEARCH_ORDER {
        if !order.contains(&b) {
            order.push(b);
        }
    }
    for b in order {
        if let Some(path) = find_binary(home, os, b) {
            return Ok((b, path));
        }
    }
    Err(
        "no Chromium browser (Chrome, Chromium, Brave or Edge) was found on this machine; install one to receive synced cookies"
            .to_owned(),
    )
}

/// Dedicated profile directory for the Mixtape-launched sink browser.
#[must_use]
pub fn profile_dir(paths: &Paths) -> PathBuf {
    paths.state.with_file_name("cookies-browser")
}

/// Validates an optional starting URL: `https://` or `http://` only, never a CLI flag.
///
/// # Errors
/// The URL doesn't start with `https://` or `http://` or contains control characters.
pub fn validate_url(url: &str) -> Result<&str, String> {
    let trimmed = url.trim();
    if !(trimmed.starts_with("https://") || trimmed.starts_with("http://"))
        || trimmed.chars().any(|c| c.is_control() || c.is_whitespace())
    {
        return Err("--url must be an http:// or https:// address".to_owned());
    }
    Ok(trimmed)
}

/// Ensures a Chromium browser is running on `127.0.0.1:<port>`, launching one with a
/// dedicated Mixtape profile if nothing answers yet.
///
/// # Errors
/// No browser binary was found, the profile folder couldn't be created, spawning failed,
/// or the browser didn't open its `DevTools` port in time.
pub fn open(
    paths: &Paths,
    port: u16,
    os: Os,
    preferred: Option<Browser>,
    configured: &[String],
    url: Option<&str>,
) -> Result<Launched, String> {
    let dir = profile_dir(paths);
    if let Ok(v) = cdp::version(port) {
        return Ok(Launched {
            browser: v.browser,
            port,
            already_running: true,
            profile_dir: dir,
        });
    }
    let url = url.map(validate_url).transpose()?;
    let (browser, bin) = pick_browser(&paths.home, os, preferred, configured)?;
    std::fs::create_dir_all(&dir)
        .map_err(|e| format!("can't create browser profile folder {}: {e}", dir.display()))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt as _;
        let _ = std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700));
    }
    let mut cmd = Command::new(&bin);
    cmd.arg(format!("--remote-debugging-port={port}"))
        .arg("--remote-debugging-address=127.0.0.1")
        .arg(format!("--user-data-dir={}", dir.display()))
        .arg("--no-first-run")
        .arg("--no-default-browser-check");
    if let Some(u) = url {
        cmd.arg(u);
    }
    cmd.stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null());
    cmd.spawn()
        .map_err(|e| format!("couldn't start {} ({}): {e}", browser.name(), bin.display()))?;

    let deadline = Instant::now() + READY_TIMEOUT;
    loop {
        if let Ok(v) = cdp::version(port) {
            return Ok(Launched {
                browser: v.browser,
                port,
                already_running: false,
                profile_dir: dir,
            });
        }
        if Instant::now() >= deadline {
            return Err(format!(
                "started {}, but DevTools didn't answer on 127.0.0.1:{port} within {}s",
                browser.name(),
                READY_TIMEOUT.as_secs()
            ));
        }
        std::thread::sleep(POLL_STEP);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rejects_non_chromium_or_bad_urls() {
        let home = tempfile::tempdir().unwrap();
        assert!(pick_browser(home.path(), Os::Linux, Some(Browser::Firefox), &[]).is_err());
        assert!(pick_browser(home.path(), Os::Linux, Some(Browser::Safari), &[]).is_err());
        assert!(validate_url("https://github.com").is_ok());
        assert!(validate_url("http://127.0.0.1:8080").is_ok());
        assert!(validate_url("--evil-flag").is_err());
        assert!(validate_url("javascript:alert(1)").is_err());
        assert!(validate_url("https://a.com\n--flag").is_err());
    }

    #[test]
    fn finds_macos_app_bundle_in_user_applications() {
        let home = tempfile::tempdir().unwrap();
        let bin = home
            .path()
            .join("Applications/Chromium.app/Contents/MacOS/Chromium");
        std::fs::create_dir_all(bin.parent().unwrap()).unwrap();
        std::fs::write(&bin, b"#!/bin/sh\n").unwrap();
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt as _;
            std::fs::set_permissions(&bin, std::fs::Permissions::from_mode(0o755)).unwrap();
        }
        let found = find_binary(home.path(), Os::MacOs, Browser::Chromium);
        assert_eq!(found.as_deref(), Some(bin.as_path()));
    }
}
