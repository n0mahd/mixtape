//! What the window and the tray show about this machine, read from the files mxtp
//! keeps (`~/.config/mixtape/client.toml`, `~/.local/state/mixtape-client/state.json` and
//! `last-update.json`). Read only, never written, and never the machine's token: the
//! [`Status`] the window gets has no field that could hold it.

use std::ffi::OsStr;
use std::fmt;
use std::path::{Path, PathBuf};

use mixtape_core::distribution::ContactError;
use serde::{Deserialize, Serialize};

use crate::agents::Agent;
use crate::services::{ServiceState, Services};

/// Said when this login was paired without the install script, which is what sets up the
/// every-minute pass.
pub const NO_TIMER: &str = "Background sync isn't set up, so updates arrive only when you press Sync now. Run the hub's install command in a terminal to add it.";

/// Where mxtp keeps its files for one login (the same paths as
/// `mixtape_client::config::Paths`).
#[derive(Clone, Debug)]
pub struct Files {
    pub config: PathBuf,
    pub state: PathBuf,
    pub last_update: PathBuf,
}

impl Files {
    #[must_use]
    pub fn new(home: &Path) -> Self {
        Self {
            config: home.join(".config/mixtape/client.toml"),
            state: home.join(".local/state/mixtape-client/state.json"),
            last_update: home.join(".local/state/mixtape-client/last-update.json"),
        }
    }
}

/// The machine's token, kept only to blank it out of anything mxtp prints before the
/// window sees it. No `Serialize`, and `Debug` hides it.
#[derive(Clone, Default, Deserialize)]
pub struct Token(String);

impl Token {
    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

impl fmt::Debug for Token {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("Token(<hidden>)")
    }
}

/// Default `DevTools` port for cookie injection, matching `mixtape_client::config::DEFAULT_CDP_PORT`.
const DEFAULT_CDP_PORT: u16 = 9223;

const fn default_cdp_port() -> u16 {
    DEFAULT_CDP_PORT
}

/// `[cookies]` in `client.toml` (kebab-case on disk).
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub struct CookiesFile {
    #[serde(default)]
    pub source: bool,
    #[serde(default)]
    pub sink: bool,
    #[serde(default = "default_cdp_port")]
    pub cdp_port: u16,
    #[serde(default)]
    pub browsers: Vec<String>,
}

impl Default for CookiesFile {
    fn default() -> Self {
        Self {
            source: false,
            sink: false,
            cdp_port: DEFAULT_CDP_PORT,
            browsers: Vec::new(),
        }
    }
}

/// What the window sees for local browser sign-in consent (`snake_case` JSON, never any token).
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct CookiesConsent {
    pub source: bool,
    pub sink: bool,
    pub cdp_port: u16,
    pub browsers: Vec<String>,
}

impl Default for CookiesConsent {
    fn default() -> Self {
        Self::from(&CookiesFile::default())
    }
}

impl From<&CookiesFile> for CookiesConsent {
    fn from(f: &CookiesFile) -> Self {
        Self {
            source: f.source,
            sink: f.sink,
            cdp_port: f.cdp_port,
            browsers: f.browsers.clone(),
        }
    }
}

/// Default loopback port for `mxtp t3-overlay`, matching `mixtape_client::config::DEFAULT_T3_OVERLAY_PORT`.
const DEFAULT_T3_OVERLAY_PORT: u16 = 47391;

const fn default_t3_overlay_port() -> u16 {
    DEFAULT_T3_OVERLAY_PORT
}

/// `[t3]` in `client.toml`.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(default)]
pub struct T3OverlayFile {
    pub overlay: bool,
    #[serde(default = "default_t3_overlay_port")]
    pub overlay_port: u16,
}

impl Default for T3OverlayFile {
    fn default() -> Self {
        Self {
            overlay: false,
            overlay_port: DEFAULT_T3_OVERLAY_PORT,
        }
    }
}

/// Status of the zero-fork T3 Code overlay on this machine, parsed from
/// `mxtp t3-overlay status --json` (never holds any secret).
#[allow(clippy::struct_excessive_bools)]
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct T3OverlayStatus {
    pub t3_detected: bool,
    pub enabled: bool,
    /// `"active"` or `"stopped"`.
    pub service: String,
    #[serde(default)]
    pub service_installed: bool,
    #[serde(default)]
    pub listening: bool,
    pub port: u16,
    pub url: String,
    pub fingerprint: Option<String>,
    pub desktop_configured: bool,
}

impl T3OverlayStatus {
    /// Fallback when T3 Code is detected locally (`~/.t3/userdata`) but `mxtp` is missing
    /// or older than `mxtp t3-overlay status --json`.
    #[must_use]
    pub fn fallback(t3: &T3OverlayFile) -> Self {
        let port = if t3.overlay_port > 0 {
            t3.overlay_port
        } else {
            DEFAULT_T3_OVERLAY_PORT
        };
        Self {
            t3_detected: true,
            enabled: t3.overlay,
            service: "stopped".to_owned(),
            service_installed: false,
            listening: false,
            port,
            url: format!("http://127.0.0.1:{port}"),
            fingerprint: None,
            desktop_configured: false,
        }
    }
}

/// The fields of `client.toml` the desktop reads; serde skips the rest.
#[derive(Clone, Debug, Deserialize)]
pub struct Pairing {
    pub hub: String,
    #[serde(default)]
    pub client_id: String,
    pub machine: String,
    #[serde(default)]
    pub token: Token,
    #[serde(default)]
    pub cookies: CookiesFile,
    #[serde(default)]
    pub t3: T3OverlayFile,
}

/// The fields of `state.json` the desktop reads, under mxtp's own names.
#[allow(clippy::struct_field_names)]
#[derive(Clone, Debug, Default, Deserialize)]
struct TrustState {
    last_applied: Option<u64>,
    #[serde(default)]
    last_hub_ok_at: Option<u64>,
    #[serde(default)]
    last_contact_error: Option<ContactError>,
}

/// The fields of `last-update.json` the desktop reads.
#[derive(Clone, Debug, Default, Deserialize)]
struct LastUpdate {
    #[serde(default)]
    at: u64,
    #[serde(default)]
    problems: Vec<String>,
}

/// The status light, in the words `documents/design.md` uses beside it.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum Led {
    /// Paired and holding the hub's update with no fault.
    Synced,
    /// A pass started here is running.
    Syncing,
    /// Paired, but no update has been applied yet.
    Waiting,
    /// A fault to fix on this machine.
    Attention,
    /// No `client.toml`.
    NotPaired,
}

impl Led {
    #[must_use]
    pub const fn word(self) -> &'static str {
        match self {
            Self::Synced => "Synced",
            Self::Syncing => "Syncing",
            Self::Waiting => "Waiting",
            Self::Attention => "Attention",
            Self::NotPaired => "Not paired",
        }
    }
}

/// One line of the Attention card. `fault` lines are for the owner to fix here; the rest
/// (notes to bring in, a hook skipped where its script isn't) are working as meant and are
/// never shown in red (decision 0089).
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct Problem {
    pub text: String,
    pub fault: bool,
}

/// Status of the optional Linux Polkit Fingerprint / Touch ID passkey helper on this
/// machine (present only on Linux when installed or staged for 1-click GUI setup).
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct LinuxPasskeyHelperStatus {
    pub installed: bool,
    pub can_install: bool,
}

/// Status of one external host app's Mixtape themes on this machine, matching
/// `mxtp themes status --json` (read-only, never holds any secret).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AppThemeStatus {
    pub detected: bool,
    pub installed: bool,
    pub active: bool,
    #[serde(default)]
    pub mode: Option<String>,
}

/// Combined status of external host apps supported by `mxtp themes` (Herdr Desktop and T3 Code).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AppThemesStatus {
    pub herdr_desktop: AppThemeStatus,
    pub t3: AppThemeStatus,
}

fn path_exists_readonly(path: &Path) -> bool {
    std::fs::symlink_metadata(path).is_ok()
}

fn is_regular_file_no_symlinks(root: &Path, rel: &[&str]) -> bool {
    let Ok(root_meta) = std::fs::symlink_metadata(root) else {
        return false;
    };
    if root_meta.file_type().is_symlink() || !root_meta.is_dir() {
        return false;
    }
    let mut cur = root.to_path_buf();
    for (idx, part) in rel.iter().enumerate() {
        cur.push(part);
        let Ok(m) = std::fs::symlink_metadata(&cur) else {
            return false;
        };
        if m.file_type().is_symlink() {
            return false;
        }
        let is_last = idx + 1 == rel.len();
        if is_last {
            return m.is_file();
        }
        if !m.is_dir() {
            return false;
        }
    }
    false
}

const MAX_THEME_SETTINGS_BYTES: u64 = 4 * 1024 * 1024;

/// Checks `anchor` and every existing path component down to `target` with `symlink_metadata`.
/// Returns `Ok(true)` if `target` exists as a regular non-symlink file, `Ok(false)` if any
/// component does not exist yet (with no symlinks above it), or `Err(())` on any symlink or
/// wrong file type.
fn check_regular_file_along(anchor: &Path, target: &Path) -> Result<bool, ()> {
    let rel = target.strip_prefix(anchor).map_err(|_| ())?;
    match std::fs::symlink_metadata(anchor) {
        Ok(m) if m.file_type().is_symlink() || !m.is_dir() => return Err(()),
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(false),
        Err(_) => return Err(()),
    }
    let mut cur = anchor.to_path_buf();
    let comps: Vec<_> = rel.components().collect();
    for (idx, comp) in comps.iter().enumerate() {
        cur.push(comp);
        let is_last = idx + 1 == comps.len();
        match std::fs::symlink_metadata(&cur) {
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(false),
            Err(_) => return Err(()),
            Ok(m) if m.file_type().is_symlink() => return Err(()),
            Ok(m) => {
                if is_last {
                    if !m.is_file() {
                        return Err(());
                    }
                } else if !m.is_dir() {
                    return Err(());
                }
            }
        }
    }
    Ok(true)
}

fn read_json_object_ro(
    anchor: &Path,
    path: &Path,
) -> Option<serde_json::Map<String, serde_json::Value>> {
    if check_regular_file_along(anchor, path) != Ok(true) {
        return None;
    }
    let meta = std::fs::symlink_metadata(path).ok()?;
    if meta.len() > MAX_THEME_SETTINGS_BYTES {
        return None;
    }
    std::fs::read(path)
        .ok()
        .and_then(|b| serde_json::from_slice::<serde_json::Value>(&b).ok())
        .and_then(|v| v.as_object().cloned())
}

fn read_herdr_fallback_status(home: &Path, herdr_base: &Path, detected: bool) -> AppThemeStatus {
    let anchor = if herdr_base.strip_prefix(home).is_ok() {
        home
    } else {
        herdr_base
    };
    let required = [
        herdr_base.join("themes/mixtape-light.json"),
        herdr_base.join("themes/mixtape-dark.json"),
        herdr_base.join("layouts/mixtape.json"),
        herdr_base.join("mods/mixtape/mod.json"),
        herdr_base.join("mods/mixtape/main.js"),
        herdr_base.join("mods/mixtape/kit.js"),
        herdr_base.join("mods/mixtape/sidebar.js"),
        herdr_base.join("mods/mixtape/side.js"),
        herdr_base.join("mods/mixtape/tabs.js"),
        herdr_base.join("mods/mixtape/pane.js"),
        herdr_base.join("mods/mixtape/mark.svg"),
        herdr_base.join("mods/mixtape/preview.svg"),
    ];
    let installed = required
        .iter()
        .all(|p| check_regular_file_along(anchor, p) == Ok(true));

    let shared_path = herdr_base.join("shared.json");
    let layout_ok = match check_regular_file_along(anchor, &shared_path) {
        Ok(false) => true,
        Ok(true) => {
            read_json_object_ro(anchor, &shared_path).is_some_and(|m| match m.get("layout") {
                None => true,
                Some(serde_json::Value::String(s)) => s == "mixtape",
                Some(_) => false,
            })
        }
        Err(()) => false,
    };

    let settings = read_json_object_ro(anchor, &herdr_base.join("settings.json"));
    let (active, mode) = if installed && layout_ok {
        match settings.as_ref().and_then(|m| m.get("theme")) {
            Some(serde_json::Value::Object(t))
                if t.get("light").and_then(serde_json::Value::as_str) == Some("mixtape-light")
                    && t.get("dark").and_then(serde_json::Value::as_str)
                        == Some("mixtape-dark") =>
            {
                let appearance = settings
                    .as_ref()
                    .and_then(|m| m.get("appearance"))
                    .and_then(serde_json::Value::as_str);
                let mode = match appearance {
                    Some("light") => "light",
                    Some("dark") => "dark",
                    _ => "auto",
                };
                (true, Some(mode.to_owned()))
            }
            Some(serde_json::Value::String(s)) if s == "mixtape-light" => {
                (true, Some("light".to_owned()))
            }
            Some(serde_json::Value::String(s)) if s == "mixtape-dark" => {
                (true, Some("dark".to_owned()))
            }
            _ => (false, None),
        }
    } else {
        (false, None)
    };

    AppThemeStatus {
        detected,
        installed,
        active,
        mode,
    }
}

fn read_t3_fallback_status(t3_base: &Path, detected: bool) -> AppThemeStatus {
    let installed = is_regular_file_no_symlinks(t3_base, &["userdata", "themes", "mixtape.json"]);
    let settings_path = t3_base.join("userdata/settings.json");
    let settings = if is_regular_file_no_symlinks(t3_base, &["userdata", "settings.json"])
        && std::fs::symlink_metadata(&settings_path)
            .is_ok_and(|m| m.len() <= MAX_THEME_SETTINGS_BYTES)
    {
        std::fs::read(&settings_path)
            .ok()
            .and_then(|b| serde_json::from_slice::<serde_json::Value>(&b).ok())
            .and_then(|v| v.as_object().cloned())
    } else {
        None
    };
    let default_theme = settings
        .as_ref()
        .and_then(|m| m.get("defaultTheme"))
        .and_then(serde_json::Value::as_str);
    let default_appearance = settings
        .as_ref()
        .and_then(|m| m.get("defaultAppearance"))
        .and_then(serde_json::Value::as_str);
    let (active, mode) = match default_theme {
        Some("mixtape") if installed => {
            let mode = match default_appearance {
                Some("light") => "light",
                Some("dark") => "dark",
                _ => "auto",
            };
            (true, Some(mode.to_owned()))
        }
        Some("mixtape-light")
            if is_regular_file_no_symlinks(
                t3_base,
                &["userdata", "themes", "mixtape-light.json"],
            ) =>
        {
            (true, Some("light".to_owned()))
        }
        Some("mixtape-dark")
            if is_regular_file_no_symlinks(
                t3_base,
                &["userdata", "themes", "mixtape-dark.json"],
            ) =>
        {
            (true, Some("dark".to_owned()))
        }
        _ => (false, None),
    };
    AppThemeStatus {
        detected,
        installed,
        active,
        mode,
    }
}

fn env_dir_exists(val: Option<&OsStr>, suffix: Option<&str>) -> bool {
    let Some(raw) = val.filter(|v| !v.is_empty()) else {
        return false;
    };
    let base = PathBuf::from(raw);
    let target = suffix.map_or(base.clone(), |s| base.join(s));
    path_exists_readonly(&target)
}

impl AppThemesStatus {
    /// Strictly read-only local fallback detection when `mxtp` is missing or older than
    /// `mxtp themes status --json`. Never creates directories or writes files.
    #[must_use]
    pub fn fallback_detect(home: &Path) -> Self {
        let herdr_home = std::env::var_os("HERDR_APP_HOME")
            .filter(|v| !v.is_empty() && Path::new(v).is_absolute())
            .or_else(|| {
                std::env::var_os("XDG_CONFIG_HOME")
                    .filter(|v| !v.is_empty() && Path::new(v).is_absolute())
                    .map(|xdg| PathBuf::from(xdg).join("herdr-app").into_os_string())
            });
        let t3_home = std::env::var_os("T3CODE_HOME");
        let herdr_on_path = crate::process::find_on_path("herdr-app").is_some();
        let mac_bundles = [
            PathBuf::from("/Applications/Herdr.app"),
            home.join("Applications/Herdr.app"),
        ];
        Self::fallback_detect_with(
            home,
            herdr_home.as_deref(),
            t3_home.as_deref(),
            herdr_on_path,
            &mac_bundles,
        )
    }

    #[must_use]
    pub(crate) fn fallback_detect_with(
        home: &Path,
        herdr_app_home: Option<&OsStr>,
        t3code_home: Option<&OsStr>,
        herdr_on_path: bool,
        mac_app_bundles: &[PathBuf],
    ) -> Self {
        let herdr_base = herdr_app_home
            .filter(|v| !v.is_empty())
            .map_or_else(|| home.join(".config/herdr-app"), PathBuf::from);
        let herdr_detected = herdr_on_path
            || env_dir_exists(herdr_app_home, None)
            || path_exists_readonly(&home.join(".config/herdr-app"))
            || path_exists_readonly(&home.join(".local/share/herdr-app"))
            || path_exists_readonly(&home.join(".local/bin/herdr-app"))
            || mac_app_bundles.iter().any(|p| path_exists_readonly(p));
        let t3_base = t3code_home
            .filter(|v| !v.is_empty())
            .map_or_else(|| home.join(".t3"), PathBuf::from);
        let t3_detected = env_dir_exists(t3code_home, Some("userdata"))
            || path_exists_readonly(&home.join(".t3/userdata"))
            || path_exists_readonly(&home.join(".t3"));
        Self {
            herdr_desktop: read_herdr_fallback_status(home, &herdr_base, herdr_detected),
            t3: read_t3_fallback_status(&t3_base, t3_detected),
        }
    }
}

/// Everything the window shows. Built only from the fields above: there is deliberately
/// no way to put the token in it.
#[derive(Clone, Debug, Serialize)]
pub struct Status {
    pub paired: bool,
    pub led: Led,
    /// "Synced · Update 14", for the tray and the window's header.
    pub headline: String,
    /// The hub's origin (`https://host:port`), never a path or query.
    pub hub_url: Option<String>,
    /// The hub's host name alone, for display.
    pub hub_host: Option<String>,
    pub machine_name: Option<String>,
    pub applied_update: Option<u64>,
    /// Seconds since the Unix epoch.
    pub last_ok_at: Option<u64>,
    pub last_change_at: Option<u64>,
    pub problems: Vec<Problem>,
    pub agents: Vec<Agent>,
    pub mxtp_version: Option<String>,
    pub mxtp_found: bool,
    pub services: Services,
    pub cookies: CookiesConsent,
    /// Present only when T3 Code (`~/.t3/userdata`) is detected on this machine.
    pub t3_overlay: Option<T3OverlayStatus>,
    /// Status of Mixtape Light & Dark themes for detected host apps (Herdr Desktop, T3 Code).
    pub app_themes: Option<AppThemesStatus>,
    /// Present only on Linux when the Polkit Fingerprint passkey helper is installed or
    /// staged and ready for 1-click GUI installation.
    pub linux_passkey_helper: Option<LinuxPasskeyHelperStatus>,
    /// A file that exists but couldn't be read.
    pub read_error: Option<String>,
}

impl Status {
    /// Attaches detected App themes status.
    #[must_use]
    pub fn with_app_themes(mut self, themes: Option<AppThemesStatus>) -> Self {
        self.app_themes = themes;
        self
    }

    /// Attaches Linux Polkit passkey helper status when applicable.
    #[must_use]
    pub const fn with_linux_passkey_helper(
        mut self,
        helper: Option<LinuxPasskeyHelperStatus>,
    ) -> Self {
        self.linux_passkey_helper = helper;
        self
    }
}

/// What the files say, before the slower facts (agents, mxtp, services) are added.
#[derive(Clone, Debug, Default)]
pub struct Snapshot {
    pub pairing: Option<Pairing>,
    trust: TrustState,
    last: LastUpdate,
    pub read_error: Option<String>,
}

impl Snapshot {
    /// Reads the three files. A missing `client.toml` means not paired; a missing
    /// `state.json` or `last-update.json` just means nothing happened yet.
    #[must_use]
    pub fn read(files: &Files) -> Self {
        let mut out = Self::default();
        match std::fs::read_to_string(&files.config) {
            Ok(text) => match toml::from_str::<Pairing>(&text) {
                Ok(p) => out.pairing = Some(p),
                Err(_) => out.read_error = Some(format!("{} isn't valid", files.config.display())),
            },
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
            Err(e) => out.read_error = Some(format!("can't read {}: {e}", files.config.display())),
        }
        match std::fs::read(&files.state) {
            Ok(bytes) => match serde_json::from_slice(&bytes) {
                Ok(s) => out.trust = s,
                Err(_) => {
                    out.read_error
                        .get_or_insert_with(|| format!("{} isn't valid", files.state.display()));
                }
            },
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
            Err(e) => {
                out.read_error
                    .get_or_insert_with(|| format!("can't read {}: {e}", files.state.display()));
            }
        }
        if let Ok(bytes) = std::fs::read(&files.last_update)
            && let Ok(l) = serde_json::from_slice(&bytes)
        {
            out.last = l;
        }
        out
    }

    #[must_use]
    pub fn paired(&self) -> bool {
        self.pairing.is_some()
    }

    /// The token, to blank out of mxtp's output.
    #[must_use]
    pub fn token(&self) -> Option<&str> {
        self.pairing
            .as_ref()
            .map(|p| p.token.as_str())
            .filter(|t| !t.is_empty())
    }

    /// This machine's non-secret paired client id on the hub (from `client.toml`), never a token.
    #[must_use]
    pub fn client_id(&self) -> Option<&str> {
        self.pairing
            .as_ref()
            .map(|p| p.client_id.as_str())
            .filter(|id| !id.is_empty())
    }

    #[must_use]
    pub fn hub_url(&self) -> Option<String> {
        self.pairing
            .as_ref()
            .and_then(|p| crate::pairing::hub_origin(&p.hub).ok())
    }

    /// The Attention card's lines: the contact error first, then the last update's
    /// problems, faults before notes. Benign `requires`-skipped items (optional skills
    /// whose CLI isn't installed here, and unscoped MCP servers whose `requires` path is
    /// missing here) are omitted so the Attention card stays hidden when nothing needs
    /// action on this machine.
    #[must_use]
    pub fn problems(&self) -> Vec<Problem> {
        let mut out = Vec::new();
        if let Some(e) = self.trust.last_contact_error {
            out.push(Problem {
                text: format!("Can't reach the hub ({}).", e.kind.label()),
                fault: true,
            });
        }
        let mut lines: Vec<Problem> = self
            .last
            .problems
            .iter()
            .filter(|t| !mixtape_core::distribution::is_benign_requires_skip(t))
            .map(|t| Problem {
                text: t.clone(),
                fault: is_fault(t),
            })
            .collect();
        lines.sort_by_key(|p| !p.fault);
        out.extend(lines);
        if let Some(e) = &self.read_error {
            out.insert(
                0,
                Problem {
                    text: e.clone(),
                    fault: true,
                },
            );
        }
        out
    }

    #[must_use]
    pub fn led(&self, syncing: bool) -> Led {
        if self.pairing.is_none() && self.read_error.is_none() {
            Led::NotPaired
        } else if syncing {
            Led::Syncing
        } else if self.problems().iter().any(|p| p.fault) {
            Led::Attention
        } else if self.trust.last_applied.is_none() {
            Led::Waiting
        } else {
            Led::Synced
        }
    }

    /// The status line at the top of the tray menu and the window.
    #[must_use]
    pub fn headline(&self, syncing: bool) -> String {
        headline(self.led(syncing), self.trust.last_applied)
    }

    /// Adds what isn't in the files.
    #[must_use]
    pub fn status(
        &self,
        syncing: bool,
        agents: Vec<Agent>,
        mxtp_version: Option<String>,
        mxtp_found: bool,
        services: Services,
        t3_overlay: Option<T3OverlayStatus>,
    ) -> Status {
        let hub_url = self.hub_url();
        let mut problems = self.problems();
        if self.paired() && services.timer == ServiceState::Missing {
            problems.push(Problem {
                text: NO_TIMER.to_owned(),
                fault: false,
            });
        }
        Status {
            paired: self.paired(),
            led: self.led(syncing),
            headline: self.headline(syncing),
            hub_host: hub_url.as_deref().map(display_host),
            hub_url,
            machine_name: self.pairing.as_ref().map(|p| p.machine.clone()),
            applied_update: self.trust.last_applied,
            last_ok_at: self.trust.last_hub_ok_at,
            last_change_at: (self.last.at > 0).then_some(self.last.at),
            problems,
            agents,
            mxtp_version,
            mxtp_found,
            services,
            cookies: self
                .pairing
                .as_ref()
                .map_or_default(|p| CookiesConsent::from(&p.cookies)),
            t3_overlay,
            app_themes: None,
            linux_passkey_helper: None,
            read_error: self.read_error.clone(),
        }
    }
}

/// "Synced · Update 14", "Not paired", "Attention · Update 14" …
#[must_use]
pub fn headline(led: Led, applied: Option<u64>) -> String {
    match (led, applied) {
        (Led::NotPaired, _) => "Not paired".to_owned(),
        (Led::Waiting, _) => "Paired · waiting for the first update".to_owned(),
        (Led::Attention, None) => "Attention needed".to_owned(),
        (led, Some(n)) => format!("{} · Update {n}", led.word()),
        (led, None) => led.word().to_owned(),
    }
}

/// The tray icon's tooltip: the headline, and the machine and hub when paired.
#[must_use]
pub fn tooltip(headline: &str, machine: Option<&str>, hub_host: Option<&str>) -> String {
    match (machine, hub_host) {
        (Some(m), Some(h)) => format!("Mixtape: {headline}\n{m} on {h}"),
        _ => format!("Mixtape: {headline}"),
    }
}

/// The host of an origin, without scheme or port.
#[must_use]
pub fn display_host(origin: &str) -> String {
    let rest = origin.split_once("://").map_or(origin, |(_, r)| r);
    rest.split(':').next().unwrap_or(rest).to_owned()
}

/// Whether a line from mxtp is a machine-sync fault to fix here. Notes waiting to be
/// brought in, skipped hooks, unmanaged local skill/instruction files, and hand-configured
/// MCP servers belong in their own tabs or Home, never as red machine faults (decision 0089).
#[must_use]
pub fn is_fault(text: &str) -> bool {
    let notes = text.contains("in Mixtape yet") && text.contains("bring");
    let hook_skipped = text.starts_with("hook ")
        && (text.contains(" skipped here") || text.contains(" skipped: "));
    let skill_skipped = (text.starts_with("skill ")
        || text.starts_with("command ")
        || text.starts_with("subagent "))
        && (text.contains(" skipped: ")
            || text.contains(" skipped here: ")
            || text.contains(" is in both the knowledge repo and the public skills repo"));
    let shadowed = text.contains(" has its own skill ")
        && text.ends_with("the global skill of that name isn't linked there");
    let unmanaged_link = text.contains(" links to ")
        && text.ends_with(", which Mixtape doesn't manage, so it was left alone");
    let own_folder = text.contains(" is your own folder or file, so Mixtape didn't link ");
    let unmanaged_file = text.ends_with(" isn't a file Mixtape made, so it was left alone");
    let mcp_notice = (text.starts_with("MCP server ")
        && (text.contains(" is set up by hand in ")
            || text.contains(" isn't set up on this machine")
            || text.contains(" skipped: ")
            || text.contains(" refused: ")))
        || text.contains(" is also set up by hand in ");
    !(notes
        || hook_skipped
        || skill_skipped
        || shadowed
        || unmanaged_link
        || own_folder
        || unmanaged_file
        || mcp_notice)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::services::Services;

    fn files(dir: &Path) -> Files {
        Files::new(dir)
    }

    fn write(path: &Path, text: &str) {
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, text).unwrap();
    }

    const CLIENT: &str = r#"
hub = "https://hub.example.ts.net:7443"
client_id = "c-1"
token = "SECRET-MACHINE-TOKEN-1234567890"
machine = "work-laptop"
project_roots = ["~/Projects"]
"#;

    fn status_json(snapshot: &Snapshot) -> String {
        serde_json::to_string(&snapshot.status(
            false,
            Vec::new(),
            Some("mxtp 0.1.0".into()),
            true,
            Services::default(),
            None,
        ))
        .unwrap()
    }

    #[test]
    fn no_client_toml_is_not_paired() {
        let home = tempfile::tempdir().unwrap();
        let s = Snapshot::read(&files(home.path()));
        assert!(!s.paired());
        assert_eq!(s.led(false), Led::NotPaired);
        assert_eq!(s.headline(false), "Not paired");
        assert_eq!(s.problems(), Vec::<Problem>::new());
    }

    #[test]
    fn reads_cookies_consent_from_client_toml() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(
            &f.config,
            &format!(
                "{CLIENT}\n[cookies]\nsource = true\nsink = false\ncdp-port = 9333\nbrowsers = [\"chrome\"]\n"
            ),
        );
        let s = Snapshot::read(&f);
        let st = s.status(false, Vec::new(), None, true, Services::default(), None);
        assert!(st.cookies.source);
        assert!(!st.cookies.sink);
        assert_eq!(st.cookies.cdp_port, 9333);
        assert_eq!(st.cookies.browsers, vec!["chrome".to_owned()]);
        let json = status_json(&s);
        assert!(json.contains("\"cdp_port\":9333"), "{json}");
        assert!(!json.contains("\"cdp-port\""), "{json}");
    }

    fn load_capability(root: &Path, name: &str) -> (Vec<String>, Vec<String>, Vec<String>) {
        let cap_json: serde_json::Value = serde_json::from_str(
            &std::fs::read_to_string(root.join("capabilities").join(name)).unwrap(),
        )
        .unwrap();
        let list = |key: &str| -> Vec<String> {
            cap_json
                .get(key)
                .and_then(serde_json::Value::as_array)
                .map_or_default(|arr| {
                    arr.iter()
                        .filter_map(|v| v.as_str().map(str::to_owned))
                        .collect()
                })
        };
        (list("windows"), list("webviews"), list("permissions"))
    }

    #[test]
    fn every_command_is_registered_in_build_rs_and_capabilities() {
        let root = Path::new(env!("CARGO_MANIFEST_DIR"));
        let app_rs = std::fs::read_to_string(root.join("src/app.rs")).unwrap();
        let build_rs = std::fs::read_to_string(root.join("build.rs")).unwrap();

        let (main_wins, main_wvs, main_perms) = load_capability(root, "default.json");
        let (hub_wins, hub_wvs, hub_perms) = load_capability(root, "hub-passkey.json");
        let (prompt_wins, prompt_wvs, prompt_perms) = load_capability(root, "passkey-prompt.json");

        // Multi-webview single OS window (`"shell"`): capabilities MUST target exact child
        // webview labels via `"webviews"` and omit `"windows"` so `"hub"` can NEVER inherit
        // `"main"` permissions (nor vice versa).
        assert!(
            main_wins.is_empty(),
            "default.json must omit windows on multi-webview shell"
        );
        assert_eq!(main_wvs, vec!["main"]);
        assert!(
            hub_wins.is_empty(),
            "hub-passkey.json must omit windows on multi-webview shell"
        );
        assert_eq!(hub_wvs, vec!["hub"]);
        assert_eq!(prompt_wins, vec!["passkey-prompt"]);
        assert_eq!(prompt_wvs, Vec::<String>::new());

        // Strict cross-window isolation: hub receives ONLY passkey IPC + strictly path-gated
        // `/_desktop/this-machine` dashboard commands (zero core:*, shell, fs, opener, or onboarding).
        assert_eq!(
            hub_perms,
            vec![
                "allow-passkey-status",
                "allow-passkey-create",
                "allow-passkey-get",
                "allow-install-linux-passkey-helper",
                "allow-get-status",
                "allow-sync-now",
                "allow-cli-status",
                "allow-set-cookie-consent",
                "allow-sync-cookies-now",
                "allow-launch-cookie-browser",
                "allow-set-t3-overlay",
                "allow-apply-app-theme",
                "allow-remove-app-theme",
            ]
        );
        for forbidden in [
            "allow-pair-machine",
            "allow-setup-local-hub",
            "allow-hub-setup-checks",
            "allow-open-hub-first-run",
            "allow-parse-pair-input",
            "allow-take-pending-pair",
            "allow-open-hub",
            "allow-open-hub-path",
        ] {
            assert!(
                !hub_perms.contains(&forbidden.to_owned()),
                "hub capability must never hold onboarding command `{forbidden}`"
            );
        }
        assert!(
            hub_perms.iter().all(|p| !p.starts_with("core:")),
            "hub capability must never hold core:* permissions"
        );
        assert!(
            main_perms.iter().all(|p| !p.starts_with("allow-passkey-")),
            "dashboard capability must not hold passkey commands"
        );
        assert!(
            prompt_perms
                .iter()
                .all(|p| p.starts_with("allow-passkey-prompt-")),
            "prompt capability must hold only passkey-prompt commands"
        );

        let all_perms: Vec<&str> = main_perms
            .iter()
            .chain(&hub_perms)
            .chain(&prompt_perms)
            .map(String::as_str)
            .collect();

        let start =
            app_rs.find("tauri::generate_handler![").unwrap() + "tauri::generate_handler![".len();
        let end = app_rs[start..].find("])").unwrap() + start;
        let commands: Vec<&str> = app_rs[start..end]
            .split(',')
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .collect();
        assert_ne!(commands, Vec::<&str>::new());
        for cmd in &commands {
            assert!(
                build_rs.contains(&format!("\"{cmd}\"")),
                "command `{cmd}` missing from desktop/build.rs"
            );
            let perm = format!("allow-{}", cmd.replace('_', "-"));
            assert!(
                all_perms.contains(&perm.as_str()),
                "permission `{perm}` missing from desktop/capabilities/*.json"
            );
        }
    }

    #[test]
    fn the_token_never_reaches_the_window() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, CLIENT);
        let s = Snapshot::read(&f);
        assert_eq!(s.token(), Some("SECRET-MACHINE-TOKEN-1234567890"));
        assert_eq!(s.client_id(), Some("c-1"));
        let json = status_json(&s);
        assert!(!json.contains("SECRET-MACHINE-TOKEN"), "{json}");
        assert!(!json.to_lowercase().contains("token"), "{json}");
        assert!(!format!("{s:?}").contains("SECRET-MACHINE-TOKEN"));
        assert!(json.contains("\"machine_name\":\"work-laptop\""), "{json}");
        assert!(
            json.contains("\"hub_url\":\"https://hub.example.ts.net:7443\""),
            "{json}"
        );
        assert!(
            json.contains("\"hub_host\":\"hub.example.ts.net\""),
            "{json}"
        );
    }

    #[test]
    fn paired_with_an_update_is_synced() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, CLIENT);
        write(
            &f.state,
            r#"{"owner_keys":[],"last_applied":14,"last_digest":"ab","last_hub_ok_at":1764900000}"#,
        );
        let s = Snapshot::read(&f);
        assert_eq!(s.led(false), Led::Synced);
        assert_eq!(s.headline(false), "Synced · Update 14");
        assert_eq!(s.headline(true), "Syncing · Update 14");
        let st = s.status(false, Vec::new(), None, false, Services::default(), None);
        assert_eq!(st.applied_update, Some(14));
        assert_eq!(st.last_ok_at, Some(1_764_900_000));
    }

    #[test]
    fn a_missing_timer_is_a_note() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, CLIENT);
        write(&f.state, r#"{"owner_keys":[],"last_applied":2}"#);
        let services = Services {
            timer: ServiceState::Missing,
            ..Services::default()
        };
        let st = Snapshot::read(&f).status(false, Vec::new(), None, true, services, None);
        assert_eq!(
            st.problems,
            vec![Problem {
                text: NO_TIMER.into(),
                fault: false
            }]
        );
        assert_eq!(st.led, Led::Synced);
    }

    #[test]
    fn paired_without_an_update_waits() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, CLIENT);
        write(&f.state, r#"{"owner_keys":[],"last_applied":null}"#);
        let s = Snapshot::read(&f);
        assert_eq!(s.led(false), Led::Waiting);
        assert_eq!(s.headline(false), "Paired · waiting for the first update");
    }

    #[test]
    fn a_contact_error_needs_attention() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, CLIENT);
        write(
            &f.state,
            r#"{"owner_keys":[],"last_applied":3,"last_contact_error":{"at":1764900000,"kind":"dns"}}"#,
        );
        let s = Snapshot::read(&f);
        assert_eq!(s.led(false), Led::Attention);
        assert_eq!(s.headline(false), "Attention · Update 3");
        assert_eq!(
            s.problems(),
            vec![Problem {
                text: "Can't reach the hub (DNS).".into(),
                fault: true
            }]
        );
    }

    #[test]
    fn notes_to_bring_in_are_not_faults() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, CLIENT);
        write(&f.state, r#"{"owner_keys":[],"last_applied":5}"#);
        write(
            &f.last_update,
            r#"{"number":5,"at":1764900100,"summary":[],"lines":[],"problems":[
              "2 notes in ~/.claude/projects/x/memory aren't in Mixtape yet, so the folder stays; bring them in from the hub's Memory page",
              "hook fmt skipped here: cargo isn't installed",
              "~/.claude/skills/cua-driver links to ~/.cua-driver/skills/cua-driver, which Mixtape doesn't manage, so it was left alone",
              "cua-driver is also set up by hand in Claude Code; remove it there to avoid duplicates",
              "MCP server cua-driver is set up by hand in ~/.gemini/config/mcp_config.json, so Mixtape left it alone; remove it there to let Mixtape manage it",
              "can't write ~/.codex/config.toml: permission denied"
            ]}"#,
        );
        let s = Snapshot::read(&f);
        let p = s.problems();
        assert_eq!(p.len(), 6);
        assert!(p[0].fault && p[0].text.starts_with("can't write"));
        assert!(p[1..].iter().all(|item| !item.fault));
        assert_eq!(s.led(false), Led::Attention);
    }

    #[test]
    fn only_notes_stay_synced() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, CLIENT);
        write(&f.state, r#"{"owner_keys":[],"last_applied":5}"#);
        write(
            &f.last_update,
            r#"{"number":5,"at":1,"summary":[],"lines":[],"problems":["1 note in ~/x isn't in Mixtape yet, so the folder stays; bring it in from the hub's Memory page"]}"#,
        );
        assert_eq!(Snapshot::read(&f).led(false), Led::Synced);
    }

    #[test]
    fn benign_requires_skips_are_omitted_from_attention_card() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, CLIENT);
        write(&f.state, r#"{"owner_keys":[],"last_applied":8}"#);
        write(
            &f.last_update,
            r#"{"number":8,"at":1764900200,"summary":[],"lines":[],"problems":[
              "MCP server cua-driver isn't set up on this machine: a path it requires is missing",
              "skill apple-release skipped here: requires xcodebuild (not installed)"
            ]}"#,
        );
        let s = Snapshot::read(&f);
        assert_eq!(s.problems(), Vec::<Problem>::new());
        assert_eq!(s.led(false), Led::Synced);
        let st = s.status(false, Vec::new(), None, true, Services::default(), None);
        assert_eq!(st.problems, Vec::<Problem>::new());
        assert_eq!(st.led, Led::Synced);
    }

    #[test]
    fn pinned_mcp_missing_requires_and_real_faults_remain_in_attention_card() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, CLIENT);
        write(&f.state, r#"{"owner_keys":[],"last_applied":9}"#);
        write(
            &f.last_update,
            r#"{"number":9,"at":1764900300,"summary":[],"lines":[],"problems":[
              "MCP server optional-tool isn't set up on this machine: a path it requires is missing",
              "skill apple-release skipped here: requires xcodebuild (not installed)",
              "MCP server cua-driver is pinned to this machine, but a path it requires is missing",
              "cua-driver is also set up by hand in Claude Code; remove it there to avoid duplicates",
              "can't write ~/.codex/config.toml: permission denied"
            ]}"#,
        );
        let s = Snapshot::read(&f);
        let p = s.problems();
        assert_eq!(p.len(), 3, "{p:?}");
        assert!(p[0].fault && p[0].text.contains("is pinned to this machine"));
        assert!(p[1].fault && p[1].text.starts_with("can't write"));
        assert!(!p[2].fault && p[2].text.contains("also set up by hand"));
        assert_eq!(s.led(false), Led::Attention);
    }

    #[test]
    fn a_broken_file_is_said_without_its_contents() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(
            &f.config,
            "token = \"SECRET-MACHINE-TOKEN\"\nnot toml at all [",
        );
        let s = Snapshot::read(&f);
        assert!(!s.paired());
        assert_eq!(s.led(false), Led::Attention);
        let json = status_json(&s);
        assert!(json.contains("isn't valid"), "{json}");
        assert!(!json.contains("SECRET-MACHINE-TOKEN"), "{json}");
    }

    #[test]
    fn tray_labels() {
        assert_eq!(headline(Led::Synced, Some(14)), "Synced · Update 14");
        assert_eq!(headline(Led::NotPaired, Some(14)), "Not paired");
        assert_eq!(headline(Led::Attention, None), "Attention needed");
        assert_eq!(headline(Led::Syncing, None), "Syncing");
        assert_eq!(
            tooltip(
                "Synced · Update 14",
                Some("work-laptop"),
                Some("hub.example.ts.net")
            ),
            "Mixtape: Synced · Update 14\nwork-laptop on hub.example.ts.net"
        );
        assert_eq!(tooltip("Not paired", None, None), "Mixtape: Not paired");
        assert_eq!(
            display_host("https://hub.example.ts.net:7443"),
            "hub.example.ts.net"
        );
    }

    #[test]
    fn t3_overlay_status_parses_cli_json_and_exposes_no_token() {
        let home = tempfile::tempdir().unwrap();
        let f = files(home.path());
        write(&f.config, &format!("{CLIENT}\n[t3]\noverlay = true\n"));
        let s = Snapshot::read(&f);
        let cli_json = r#"{
            "t3_detected": true,
            "enabled": true,
            "service": "active",
            "service_installed": true,
            "listening": true,
            "port": 47391,
            "url": "http://127.0.0.1:47391",
            "fingerprint": "abcd 1234 ef56 7890 abcd 1234",
            "desktop_configured": true
        }"#;
        let overlay: T3OverlayStatus = serde_json::from_str(cli_json).unwrap();
        assert!(overlay.t3_detected);
        assert!(overlay.enabled);
        assert_eq!(overlay.service, "active");
        assert!(overlay.desktop_configured);
        let st = s.status(
            false,
            Vec::new(),
            Some("mxtp 0.1.0".into()),
            true,
            Services::default(),
            Some(overlay),
        );
        let json = serde_json::to_string(&st).unwrap();
        assert!(!json.contains("SECRET-MACHINE-TOKEN"), "{json}");
        assert!(!json.to_lowercase().contains("token"), "{json}");
        assert!(json.contains("\"desktop_configured\":true"), "{json}");

        let fallback = T3OverlayStatus::fallback(&s.pairing.as_ref().unwrap().t3);
        assert!(fallback.t3_detected);
        assert!(fallback.enabled);
        assert_eq!(fallback.port, DEFAULT_T3_OVERLAY_PORT);
        assert_eq!(fallback.service, "stopped");
    }

    #[test]
    fn app_themes_status_parses_cli_json_and_fallback_detection_is_readonly() {
        let parsed: AppThemesStatus = serde_json::from_str(
            r#"{
                "herdr_desktop": {"detected": true, "installed": true, "active": true, "mode": "auto"},
                "t3": {"detected": true, "installed": false, "active": false, "mode": null}
            }"#,
        )
        .unwrap();
        assert!(parsed.herdr_desktop.detected);
        assert!(parsed.herdr_desktop.installed);
        assert!(parsed.herdr_desktop.active);
        assert_eq!(parsed.herdr_desktop.mode.as_deref(), Some("auto"));
        assert!(parsed.t3.detected);
        assert!(!parsed.t3.installed);
        assert!(!parsed.t3.active);
        assert_eq!(parsed.t3.mode, None);

        // Empty home: neither app detected, and zero directories are created.
        let empty_home = tempfile::tempdir().unwrap();
        let empty_status = AppThemesStatus::fallback_detect_with(
            empty_home.path(),
            None,
            None,
            false,
            &[empty_home.path().join("Applications/Herdr.app")],
        );
        assert!(!empty_status.herdr_desktop.detected);
        assert!(!empty_status.t3.detected);
        assert!(!empty_home.path().join(".config/herdr-app").exists());
        assert!(!empty_home.path().join(".local/share/herdr-app").exists());
        assert!(!empty_home.path().join(".t3").exists());

        // Herdr detected via ~/.config/herdr-app and T3 via T3CODE_HOME/userdata.
        let home = tempfile::tempdir().unwrap();
        std::fs::create_dir_all(home.path().join(".config/herdr-app")).unwrap();
        let custom_t3 = tempfile::tempdir().unwrap();
        std::fs::create_dir_all(custom_t3.path().join("userdata")).unwrap();
        let detected = AppThemesStatus::fallback_detect_with(
            home.path(),
            None,
            Some(custom_t3.path().as_os_str()),
            false,
            &[],
        );
        assert!(detected.herdr_desktop.detected);
        assert!(!detected.herdr_desktop.active);
        assert!(detected.t3.detected);
        assert!(!detected.t3.installed);

        // Herdr detected via HERDR_APP_HOME, PATH, or macOS app bundle; T3 via ~/.t3.
        let herdr_env = tempfile::tempdir().unwrap();
        let mac_home = tempfile::tempdir().unwrap();
        std::fs::create_dir_all(mac_home.path().join(".t3")).unwrap();
        let bundle = mac_home.path().join("Applications/Herdr.app");
        std::fs::create_dir_all(&bundle).unwrap();
        let via_env = AppThemesStatus::fallback_detect_with(
            empty_home.path(),
            Some(herdr_env.path().as_os_str()),
            None,
            false,
            &[],
        );
        assert!(via_env.herdr_desktop.detected);
        let via_path =
            AppThemesStatus::fallback_detect_with(empty_home.path(), None, None, true, &[]);
        assert!(via_path.herdr_desktop.detected);
        let via_bundle =
            AppThemesStatus::fallback_detect_with(mac_home.path(), None, None, false, &[bundle]);
        assert!(via_bundle.herdr_desktop.detected);
        assert!(via_bundle.t3.detected);

        // T3 fallback checks single `mixtape.json` (not requiring split light/dark files)
        // and rejects symlinks.
        let t3_home = tempfile::tempdir().unwrap();
        let themes_dir = t3_home.path().join("userdata/themes");
        std::fs::create_dir_all(&themes_dir).unwrap();
        std::fs::write(themes_dir.join("mixtape.json"), "{}\n").unwrap();
        std::fs::write(
            t3_home.path().join("userdata/settings.json"),
            r#"{"defaultTheme":"mixtape","defaultAppearance":"light"}"#,
        )
        .unwrap();
        let single_dual = AppThemesStatus::fallback_detect_with(
            empty_home.path(),
            None,
            Some(t3_home.path().as_os_str()),
            false,
            &[],
        );
        assert!(single_dual.t3.detected);
        assert!(single_dual.t3.installed);
        assert!(single_dual.t3.active);
        assert_eq!(single_dual.t3.mode.as_deref(), Some("light"));

        // Symlinked mixtape.json must NOT count as installed (O_NOFOLLOW).
        let target = t3_home.path().join("outside.json");
        std::fs::write(&target, "{}\n").unwrap();
        std::fs::remove_file(themes_dir.join("mixtape.json")).unwrap();
        std::os::unix::fs::symlink(&target, themes_dir.join("mixtape.json")).unwrap();
        let symlinked = AppThemesStatus::fallback_detect_with(
            empty_home.path(),
            None,
            Some(t3_home.path().as_os_str()),
            false,
            &[],
        );
        assert!(symlinked.t3.detected);
        assert!(!symlinked.t3.installed);
        assert!(!symlinked.t3.active);
        assert!(symlinked.t3.mode.is_none());
    }

    #[test]
    fn herdr_fallback_status_tracks_full_look_shared_layout_and_symlinks() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let herdr = home.join(".config/herdr-app");
        write(&herdr.join("themes/mixtape-light.json"), "{}\n");
        write(&herdr.join("themes/mixtape-dark.json"), "{}\n");
        write(
            &herdr.join("settings.json"),
            r#"{"theme":{"light":"mixtape-light","dark":"mixtape-dark"},"appearance":"dark"}"#,
        );

        // v1 flat themes alone (missing layouts/mixtape.json and mods/mixtape/*) are NOT installed.
        let v1 = AppThemesStatus::fallback_detect_with(home, None, None, false, &[]).herdr_desktop;
        assert!(v1.detected);
        assert!(!v1.installed);
        assert!(!v1.active);
        assert!(v1.mode.is_none());

        // Complete Mixtape Look + shared.json layout = "mixtape" => installed & active ("dark").
        write(&herdr.join("layouts/mixtape.json"), "{}\n");
        for rel in [
            "mods/mixtape/mod.json",
            "mods/mixtape/main.js",
            "mods/mixtape/kit.js",
            "mods/mixtape/sidebar.js",
            "mods/mixtape/side.js",
            "mods/mixtape/tabs.js",
            "mods/mixtape/pane.js",
            "mods/mixtape/mark.svg",
            "mods/mixtape/preview.svg",
        ] {
            write(&herdr.join(rel), "//\n");
        }
        write(&herdr.join("shared.json"), r#"{"layout":"mixtape"}"#);
        let full =
            AppThemesStatus::fallback_detect_with(home, None, None, false, &[]).herdr_desktop;
        assert!(full.detected);
        assert!(full.installed);
        assert!(full.active);
        assert_eq!(full.mode.as_deref(), Some("dark"));

        // Explicit non-Mixtape layout in shared.json must honestly report active = false.
        write(&herdr.join("shared.json"), r#"{"layout":"main"}"#);
        let other_layout =
            AppThemesStatus::fallback_detect_with(home, None, None, false, &[]).herdr_desktop;
        assert!(other_layout.installed);
        assert!(!other_layout.active);
        assert!(other_layout.mode.is_none());

        // Symlinked shared.json fails closed (active = false).
        let outside = home.join("outside.json");
        std::fs::write(&outside, r#"{"layout":"mixtape"}"#).unwrap();
        std::fs::remove_file(herdr.join("shared.json")).unwrap();
        std::os::unix::fs::symlink(&outside, herdr.join("shared.json")).unwrap();
        let symlink_shared =
            AppThemesStatus::fallback_detect_with(home, None, None, false, &[]).herdr_desktop;
        assert!(symlink_shared.installed);
        assert!(!symlink_shared.active);
        assert!(symlink_shared.mode.is_none());

        // Symlinked layouts/mixtape.json fails closed (installed = false, active = false).
        std::fs::remove_file(herdr.join("shared.json")).unwrap();
        std::fs::remove_file(herdr.join("layouts/mixtape.json")).unwrap();
        std::os::unix::fs::symlink(&outside, herdr.join("layouts/mixtape.json")).unwrap();
        let symlink_layout =
            AppThemesStatus::fallback_detect_with(home, None, None, false, &[]).herdr_desktop;
        assert!(!symlink_layout.installed);
        assert!(!symlink_layout.active);
        assert!(symlink_layout.mode.is_none());
    }
}
