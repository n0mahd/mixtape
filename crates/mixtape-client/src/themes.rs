//! CLI-first 1-click Mixtape Light & Dark theme installation and live activation for
//! external host apps: Herdr Desktop (`herdr-app`) and T3 Code (`t3`).
//!
//! Mixtape never patches external apps. It only writes their documented user theme and
//! settings JSON files with symlink-refusal (`symlink_metadata` at every path component)
//! and atomic temp+rename writes (`crate::fsx::write_atomic`). Passive `status` checks
//! are strictly read-only and never create app config directories.

use std::collections::BTreeMap;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::process::{Command, ExitCode, Stdio};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use serde_json::{Map, Value, json};

pub use mixtape_core::status::{AppThemeStatus, AppThemesStatus as ThemesStatus};

use crate::builtin_t3;
use crate::config::{Config, Paths};
use crate::fsx;
use crate::keep::Keeper;
use crate::last::LastUpdate;
use crate::plan::{normalize, read_themes_record, sha256_hex, write_themes_record};

/// Built-in Herdr Desktop light theme slug (`mixtape-light.json`).
pub const HERDR_LIGHT_SLUG: &str = "mixtape-light";

/// Built-in Herdr Desktop dark theme slug (`mixtape-dark.json`).
pub const HERDR_DARK_SLUG: &str = "mixtape-dark";

/// Built-in Herdr Desktop layout and mod name (`layouts/mixtape.json`, `mods/mixtape/`).
/// NEVER create `themes/mixtape.json` alongside `layouts/mixtape.json`: Herdr hides any
/// theme whose name matches a layout name from all other layouts.
pub const HERDR_LAYOUT_NAME: &str = "mixtape";

/// Herdr Desktop's shipped default layout name (`main`).
pub const HERDR_DEFAULT_LAYOUT_NAME: &str = "main";

/// This build's `Mixtape Light` Herdr Desktop theme JSON.
pub const HERDR_LIGHT_JSON: &str = include_str!("../assets/herdr-themes/mixtape-light.json");

/// This build's `Mixtape Dark` Herdr Desktop theme JSON.
pub const HERDR_DARK_JSON: &str = include_str!("../assets/herdr-themes/mixtape-dark.json");

/// This build's Herdr Desktop `Mixtape` layout JSON (`layouts/mixtape.json`).
pub const HERDR_LAYOUT_JSON: &str = include_str!("../assets/herdr-look/layouts/mixtape.json");

/// This build's Herdr Desktop `Mixtape` mod manifest (`mods/mixtape/mod.json`).
pub const HERDR_MOD_MANIFEST_JSON: &str =
    include_str!("../assets/herdr-look/mods/mixtape/mod.json");

/// This build's Herdr Desktop `Mixtape` mod entry (`mods/mixtape/main.js`).
pub const HERDR_MOD_MAIN_JS: &str = include_str!("../assets/herdr-look/mods/mixtape/main.js");

/// This build's Herdr Desktop `Mixtape` shared GPUI kit (`mods/mixtape/kit.js`).
pub const HERDR_MOD_KIT_JS: &str = include_str!("../assets/herdr-look/mods/mixtape/kit.js");

/// This build's Herdr Desktop `Mixtape` sidebar state helpers (`mods/mixtape/sidebar.js`).
pub const HERDR_MOD_SIDEBAR_JS: &str = include_str!("../assets/herdr-look/mods/mixtape/sidebar.js");

/// This build's Herdr Desktop `Mixtape` sidebar views (`mods/mixtape/side.js`).
pub const HERDR_MOD_SIDE_JS: &str = include_str!("../assets/herdr-look/mods/mixtape/side.js");

/// This build's Herdr Desktop `Mixtape` tab deck view (`mods/mixtape/tabs.js`).
pub const HERDR_MOD_TABS_JS: &str = include_str!("../assets/herdr-look/mods/mixtape/tabs.js");

/// This build's Herdr Desktop `Mixtape` pane header view (`mods/mixtape/pane.js`).
pub const HERDR_MOD_PANE_JS: &str = include_str!("../assets/herdr-look/mods/mixtape/pane.js");

/// This build's Herdr Desktop `Mixtape` cassette emblem SVG (`mods/mixtape/mark.svg`).
pub const HERDR_MOD_MARK_SVG: &str = include_str!("../assets/herdr-look/mods/mixtape/mark.svg");

/// This build's Herdr Desktop `Mixtape` Look preview SVG (`mods/mixtape/preview.svg`).
pub const HERDR_MOD_PREVIEW_SVG: &str =
    include_str!("../assets/herdr-look/mods/mixtape/preview.svg");

/// All built-in Herdr Desktop themes as `(slug, json)` pairs.
pub const HERDR_THEMES: [(&str, &str); 2] = [
    (HERDR_LIGHT_SLUG, HERDR_LIGHT_JSON),
    (HERDR_DARK_SLUG, HERDR_DARK_JSON),
];

/// All built-in Herdr Desktop Look files as `(relative_path, content)` pairs under
/// `~/.config/herdr-app/`.
pub const HERDR_LOOK_FILES: [(&str, &str); 10] = [
    ("mods/mixtape/mod.json", HERDR_MOD_MANIFEST_JSON),
    ("mods/mixtape/main.js", HERDR_MOD_MAIN_JS),
    ("mods/mixtape/kit.js", HERDR_MOD_KIT_JS),
    ("mods/mixtape/sidebar.js", HERDR_MOD_SIDEBAR_JS),
    ("mods/mixtape/side.js", HERDR_MOD_SIDE_JS),
    ("mods/mixtape/tabs.js", HERDR_MOD_TABS_JS),
    ("mods/mixtape/pane.js", HERDR_MOD_PANE_JS),
    ("mods/mixtape/mark.svg", HERDR_MOD_MARK_SVG),
    ("mods/mixtape/preview.svg", HERDR_MOD_PREVIEW_SVG),
    ("layouts/mixtape.json", HERDR_LAYOUT_JSON),
];

/// Every token key expected in `herdr-app 0.1.21`'s `colors` map.
#[cfg(test)]
pub const HERDR_COLOR_KEYS: [&str; 21] = [
    "canvas",
    "chrome",
    "surface",
    "popover",
    "raised",
    "hover",
    "selected",
    "border",
    "input",
    "ring",
    "muted",
    "dim",
    "accent",
    "accent_foreground",
    "solid",
    "solid_foreground",
    "working",
    "blocked",
    "done",
    "idle",
    "unknown",
];

const HERDR_LIVE_TIMEOUT: Duration = Duration::from_secs(2);
const MAX_SETTINGS_BYTES: u64 = 4 * 1024 * 1024;

const THEMES_USAGE: &str = "\
usage:
  mxtp themes status [--json]                     show Mixtape theme detection, installation, and active mode
  mxtp themes apply <herdr-desktop|t3> [--mode auto|light|dark] [--install-only]
                                                  install Mixtape Light & Dark themes and activate them (default: --mode auto)
  mxtp themes remove <herdr-desktop|t3>           remove Mixtape's theme files and clear Mixtape theme settings";

/// External host app supported by `mxtp themes`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ThemeApp {
    HerdrDesktop,
    T3,
}

impl ThemeApp {
    /// Parses a CLI app identifier (`herdr-desktop` or `t3`).
    ///
    /// # Errors
    /// If `raw` is not a supported app name.
    pub fn parse(raw: &str) -> Result<Self, String> {
        match raw {
            "herdr-desktop" => Ok(Self::HerdrDesktop),
            "t3" => Ok(Self::T3),
            other => Err(format!(
                "unknown app {other:?}: expected `herdr-desktop` or `t3`"
            )),
        }
    }

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::HerdrDesktop => "herdr-desktop",
            Self::T3 => "t3",
        }
    }

    #[must_use]
    pub const fn display_name(self) -> &'static str {
        match self {
            Self::HerdrDesktop => "Herdr Desktop",
            Self::T3 => "T3 Code",
        }
    }
}

/// Appearance mode for `mxtp themes apply`.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum ThemeMode {
    #[default]
    Auto,
    Light,
    Dark,
}

impl ThemeMode {
    /// Parses a CLI `--mode` value (`auto`, `light`, or `dark`).
    ///
    /// # Errors
    /// If `raw` is not one of `auto`, `light`, or `dark`.
    pub fn parse(raw: &str) -> Result<Self, String> {
        match raw {
            "auto" => Ok(Self::Auto),
            "light" => Ok(Self::Light),
            "dark" => Ok(Self::Dark),
            other => Err(format!(
                "unknown mode {other:?}: expected `auto`, `light`, or `dark`"
            )),
        }
    }

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Auto => "auto",
            Self::Light => "light",
            Self::Dark => "dark",
        }
    }
}

/// Options for [`apply_app`].
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct ApplyOptions {
    pub mode: ThemeMode,
    pub install_only: bool,
}

/// Outcome of [`apply_app`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ApplyOutcome {
    pub app: ThemeApp,
    pub mode: ThemeMode,
    pub install_only: bool,
    pub files_written: Vec<PathBuf>,
    pub settings_updated: bool,
    pub live_notified: bool,
}

/// Outcome of [`remove_app`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RemoveOutcome {
    pub app: ThemeApp,
    pub files_removed: Vec<PathBuf>,
    pub settings_updated: bool,
}

/// Resolved environment paths used by `themes` operations. Keeping these in an explicit
/// struct lets tests run in complete isolation without mutating process environment variables.
#[derive(Clone, Debug)]
pub struct ThemeEnv {
    pub home: PathBuf,
    pub herdr_app_home: PathBuf,
    pub t3_home: PathBuf,
    pub path_dirs: Vec<PathBuf>,
    pub macos_app_paths: Vec<PathBuf>,
    pub managed_roots: Vec<PathBuf>,
}

impl ThemeEnv {
    /// Resolves paths from `paths` and process environment variables (`HERDR_APP_HOME`,
    /// `XDG_CONFIG_HOME`, `T3CODE_HOME`, `PATH`). Only consults process env overrides when
    /// `paths.home` matches `$HOME`, so isolated test homes never leak into the host login.
    #[must_use]
    pub fn from_paths(paths: &Paths) -> Self {
        let same_home = std::env::var_os("HOME").is_some_and(|h| Path::new(&h) == paths.home);
        let env_abs = |key: &str| -> Option<PathBuf> {
            same_home
                .then(|| std::env::var_os(key))
                .flatten()
                .filter(|v| !v.is_empty())
                .map(PathBuf::from)
                .filter(|p| p.is_absolute())
        };

        let herdr_app_home = env_abs("HERDR_APP_HOME").unwrap_or_else(|| {
            env_abs("XDG_CONFIG_HOME")
                .unwrap_or_else(|| paths.home.join(".config"))
                .join("herdr-app")
        });
        let t3_home = env_abs("T3CODE_HOME").unwrap_or_else(|| paths.home.join(".t3"));

        let mut path_dirs = vec![paths.home.join(".local/bin")];
        if same_home && let Some(path_os) = std::env::var_os("PATH") {
            for dir in std::env::split_paths(&path_os) {
                if !path_dirs.contains(&dir) {
                    path_dirs.push(dir);
                }
            }
        }

        let mut macos_app_paths = Vec::new();
        if cfg!(target_os = "macos") {
            if same_home {
                macos_app_paths.push(PathBuf::from("/Applications/Herdr.app"));
            }
            macos_app_paths.push(paths.home.join("Applications/Herdr.app"));
        }

        let mut managed_roots = vec![paths.sources.clone(), paths.builtin_t3_themes.clone()];
        if let Ok(cfg) = Config::load(&paths.config) {
            managed_roots.extend(cfg.adopt_roots(&paths.home));
        }

        Self {
            home: paths.home.clone(),
            herdr_app_home,
            t3_home,
            path_dirs,
            macos_app_paths,
            managed_roots,
        }
    }

    /// Creates an isolated environment rooted strictly under `home` (no process env vars).
    #[must_use]
    pub fn isolated(home: &Path) -> Self {
        let paths = Paths::new(home);
        Self {
            home: home.to_path_buf(),
            herdr_app_home: home.join(".config/herdr-app"),
            t3_home: home.join(".t3"),
            path_dirs: vec![home.join(".local/bin")],
            macos_app_paths: Vec::new(),
            managed_roots: vec![paths.sources, paths.builtin_t3_themes],
        }
    }

    fn t3_userdata(&self) -> PathBuf {
        self.t3_home.join("userdata")
    }
}

/// Dispatches `mxtp themes <args>`.
///
/// # Errors
/// If arguments are invalid or an operation fails.
pub fn run_cli(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    let env = ThemeEnv::from_paths(paths);
    match args {
        ["-h" | "--help" | "help"] | [] => {
            println!("{THEMES_USAGE}");
            Ok(ExitCode::SUCCESS)
        }
        ["status", rest @ ..] => run_status(&env, rest),
        ["apply", rest @ ..] => run_apply(&env, rest),
        ["remove", rest @ ..] => run_remove(&env, rest),
        _ => Err(THEMES_USAGE.to_owned()),
    }
}

fn run_status(env: &ThemeEnv, args: &[&str]) -> Result<ExitCode, String> {
    let as_json = match args {
        [] => false,
        ["--json"] => true,
        _ => return Err("usage: mxtp themes status [--json]".to_owned()),
    };
    let status = collect_status(env);
    if as_json {
        let rendered = serde_json::to_string_pretty(&status).map_err(|e| e.to_string())?;
        println!("{rendered}");
    } else {
        print_app_status(ThemeApp::HerdrDesktop, &status.herdr_desktop);
        print_app_status(ThemeApp::T3, &status.t3);
    }
    Ok(ExitCode::SUCCESS)
}

fn print_app_status(app: ThemeApp, s: &AppThemeStatus) {
    let active_desc = match (s.active, s.mode.as_deref()) {
        (true, Some(mode)) => format!("yes ({mode})"),
        (true, None) => "yes".to_owned(),
        (false, _) => "no".to_owned(),
    };
    println!(
        "{}: detected={}, installed={}, active={}",
        app.display_name(),
        if s.detected { "yes" } else { "no" },
        if s.installed { "yes" } else { "no" },
        active_desc,
    );
}

fn run_apply(env: &ThemeEnv, args: &[&str]) -> Result<ExitCode, String> {
    let Some((&app_raw, rest)) = args.split_first() else {
        return Err(
            "usage: mxtp themes apply <herdr-desktop|t3> [--mode auto|light|dark] [--install-only]"
                .to_owned(),
        );
    };
    let app = ThemeApp::parse(app_raw)?;
    let mut opts = ApplyOptions::default();
    let mut i = 0;
    while i < rest.len() {
        match rest[i] {
            "--install-only" => {
                opts.install_only = true;
                i += 1;
            }
            "--mode" => {
                let raw = rest
                    .get(i + 1)
                    .ok_or_else(|| "--mode requires `auto`, `light`, or `dark`".to_owned())?;
                opts.mode = ThemeMode::parse(raw)?;
                i += 2;
            }
            flag if flag.starts_with("--mode=") => {
                opts.mode = ThemeMode::parse(flag.trim_start_matches("--mode="))?;
                i += 1;
            }
            other => {
                return Err(format!(
                    "unknown option {other:?} for `mxtp themes apply`\n{THEMES_USAGE}"
                ));
            }
        }
    }
    let outcome = apply_app(env, app, opts)?;
    if outcome.install_only {
        println!(
            "Installed Mixtape themes for {} ({} files).",
            app.display_name(),
            outcome.files_written.len()
        );
    } else {
        println!(
            "Applied Mixtape theme for {} (mode: {}).",
            app.display_name(),
            outcome.mode.as_str()
        );
    }
    Ok(ExitCode::SUCCESS)
}

fn run_remove(env: &ThemeEnv, args: &[&str]) -> Result<ExitCode, String> {
    let [app_raw] = args else {
        return Err("usage: mxtp themes remove <herdr-desktop|t3>".to_owned());
    };
    let app = ThemeApp::parse(app_raw)?;
    let outcome = remove_app(env, app)?;
    if outcome.files_removed.is_empty() && !outcome.settings_updated {
        println!(
            "No Mixtape themes were installed for {}.",
            app.display_name()
        );
    } else {
        println!(
            "Removed Mixtape themes for {} ({} files removed{}).",
            app.display_name(),
            outcome.files_removed.len(),
            if outcome.settings_updated {
                ", settings cleared"
            } else {
                ""
            }
        );
    }
    Ok(ExitCode::SUCCESS)
}

// ---------------------------------------------------------------- detection & status

/// Gathers read-only theme status for Herdr Desktop and T3 Code. Never creates any files
/// or directories.
#[must_use]
pub fn collect_status(env: &ThemeEnv) -> ThemesStatus {
    ThemesStatus {
        herdr_desktop: herdr_status(env),
        t3: t3_status(env),
    }
}

fn find_herdr_binary(env: &ThemeEnv) -> Option<PathBuf> {
    fsx::find_in_dirs("herdr-app", &env.path_dirs)
}

pub(crate) fn is_herdr_detected(env: &ThemeEnv) -> bool {
    env.herdr_app_home.exists()
        || env.home.join(".local/share/herdr-app").exists()
        || find_herdr_binary(env).is_some()
        || env.macos_app_paths.iter().any(|p| p.exists())
}

fn is_t3_detected(env: &ThemeEnv) -> bool {
    env.t3_userdata().exists() || env.t3_home.exists()
}

pub(crate) fn is_regular_non_symlink_file(anchor: &Path, path: &Path) -> bool {
    reject_symlinks_along(anchor, path, false).is_ok_and(|exists| exists)
}

fn read_settings_object_ro(anchor: &Path, path: &Path) -> Option<Map<String, Value>> {
    if !is_regular_non_symlink_file(anchor, path) {
        return None;
    }
    let meta = fs::symlink_metadata(path).ok()?;
    (meta.len() <= MAX_SETTINGS_BYTES)
        .then(|| fs::read(path).ok())
        .flatten()
        .and_then(|bytes| serde_json::from_slice::<Value>(&bytes).ok())
        .and_then(|v| v.as_object().cloned())
}

/// Renders `layouts/mixtape.json`, optionally omitting the `"mixtape"` (`mods/mixtape-overlay`)
/// child from `panel-body` when `mods/mixtape-overlay/` is not installed so `herdr-app check`
/// never sees a dangling mod reference.
#[must_use]
pub fn render_herdr_layout_json(include_mixtape_panel: bool) -> String {
    if include_mixtape_panel {
        return HERDR_LAYOUT_JSON.to_owned();
    }
    let Ok(mut root) = serde_json::from_str::<Value>(HERDR_LAYOUT_JSON) else {
        return HERDR_LAYOUT_JSON.to_owned();
    };
    strip_panel_child(&mut root, "panel-body", "mixtape");
    let mut rendered =
        serde_json::to_string_pretty(&root).unwrap_or_else(|_| HERDR_LAYOUT_JSON.to_owned());
    if !rendered.ends_with('\n') {
        rendered.push('\n');
    }
    rendered
}

fn strip_panel_child(node: &mut Value, stack_id: &str, child_id: &str) {
    let Some(obj) = node.as_object_mut() else {
        return;
    };
    let is_target = obj.get("id").and_then(Value::as_str) == Some(stack_id);
    if let Some(Value::Array(children)) = obj.get_mut("children") {
        if is_target {
            children.retain(|c| c.get("id").and_then(Value::as_str) != Some(child_id));
            return;
        }
        for child in children {
            strip_panel_child(child, stack_id, child_id);
        }
    }
}

fn layout_has_panel_child(node: &Value, stack_id: &str, child_id: &str) -> bool {
    let Some(obj) = node.as_object() else {
        return false;
    };
    let is_target = obj.get("id").and_then(Value::as_str) == Some(stack_id);
    let Some(Value::Array(children)) = obj.get("children") else {
        return false;
    };
    if is_target {
        return children
            .iter()
            .any(|c| c.get("id").and_then(Value::as_str) == Some(child_id));
    }
    children
        .iter()
        .any(|c| layout_has_panel_child(c, stack_id, child_id))
}

/// Read-only symlink-safe check for whether Mixtape Look's installed `layouts/mixtape.json`
/// includes the docked `"mixtape"` panel child.
#[must_use]
pub(crate) fn herdr_look_has_mixtape_panel(env: &ThemeEnv) -> bool {
    let anchor = safety_anchor(&env.home, &env.herdr_app_home);
    let layout_path = env
        .herdr_app_home
        .join("layouts")
        .join(format!("{HERDR_LAYOUT_NAME}.json"));
    read_settings_object_ro(anchor, &layout_path)
        .is_some_and(|obj| layout_has_panel_child(&Value::Object(obj), "panel-body", "mixtape"))
}

/// Updates an already-installed Mixtape Look `layouts/mixtape.json` to include or remove the
/// docked `"mixtape"` (`mods/mixtape-overlay`) right-panel child. Never creates Mixtape Look
/// if the user has not installed it.
///
/// # Errors
/// If any target path component is a symlink or non-regular file, or writing fails.
pub(crate) fn sync_herdr_look_mixtape_panel(
    env: &ThemeEnv,
    include_mixtape_panel: bool,
) -> Result<bool, String> {
    let anchor = safety_anchor(&env.home, &env.herdr_app_home);
    let layout_path = env
        .herdr_app_home
        .join("layouts")
        .join(format!("{HERDR_LAYOUT_NAME}.json"));
    if !reject_symlinks_along(anchor, &layout_path, false)? {
        return Ok(false);
    }
    let next = render_herdr_layout_json(include_mixtape_panel);
    if let Ok(cur) = fs::read(&layout_path)
        && cur == next.as_bytes()
    {
        return Ok(false);
    }
    let _ = reject_symlinks_along(anchor, &layout_path, false)?;
    fsx::write_atomic(&layout_path, next.as_bytes(), Some(0o644))
        .map_err(|e| format!("couldn't write {}: {e}", layout_path.display()))?;
    Ok(true)
}

fn herdr_install_entries(env: &ThemeEnv) -> Vec<(PathBuf, &'static str)> {
    let themes_dir = env.herdr_app_home.join("themes");
    HERDR_THEMES
        .iter()
        .map(|(slug, content)| (themes_dir.join(format!("{slug}.json")), *content))
        .chain(
            HERDR_LOOK_FILES
                .iter()
                .map(|(rel, content)| (env.herdr_app_home.join(rel), *content)),
        )
        .collect()
}

fn herdr_status(env: &ThemeEnv) -> AppThemeStatus {
    let anchor = safety_anchor(&env.home, &env.herdr_app_home);
    let installed = herdr_install_entries(env)
        .iter()
        .all(|(path, _)| is_regular_non_symlink_file(anchor, path));

    let shared_path = env.herdr_app_home.join("shared.json");
    let layout_ok = match reject_symlinks_along(anchor, &shared_path, false) {
        Ok(false) => true,
        Ok(true) => {
            read_settings_object_ro(anchor, &shared_path).is_some_and(|m| match m.get("layout") {
                None => true,
                Some(Value::String(s)) => s == HERDR_LAYOUT_NAME,
                Some(_) => false,
            })
        }
        Err(_) => false,
    };

    let settings = read_settings_object_ro(anchor, &env.herdr_app_home.join("settings.json"));
    let (active, mode) = if installed && layout_ok {
        match settings.as_ref().and_then(|m| m.get("theme")) {
            Some(Value::Object(t))
                if t.get("light").and_then(Value::as_str) == Some(HERDR_LIGHT_SLUG)
                    && t.get("dark").and_then(Value::as_str) == Some(HERDR_DARK_SLUG) =>
            {
                let mode = match settings
                    .as_ref()
                    .and_then(|m| m.get("appearance"))
                    .and_then(Value::as_str)
                {
                    Some("light") => "light",
                    Some("dark") => "dark",
                    _ => "auto",
                };
                (true, Some(mode.to_owned()))
            }
            Some(Value::String(s)) if s == HERDR_LIGHT_SLUG => (true, Some("light".to_owned())),
            Some(Value::String(s)) if s == HERDR_DARK_SLUG => (true, Some("dark".to_owned())),
            _ => (false, None),
        }
    } else {
        (false, None)
    };

    AppThemeStatus {
        detected: is_herdr_detected(env),
        installed,
        active,
        mode,
    }
}

fn t3_status(env: &ThemeEnv) -> AppThemeStatus {
    let anchor = safety_anchor(&env.home, &env.t3_home);
    let userdata = env.t3_userdata();
    let themes_dir = userdata.join("themes");
    let installed = builtin_t3::THEMES.iter().all(|(slug, _)| {
        is_regular_non_symlink_file(anchor, &themes_dir.join(format!("{slug}.json")))
    });

    let settings = read_settings_object_ro(anchor, &userdata.join("settings.json"));
    let default_theme = settings
        .as_ref()
        .and_then(|m| m.get("defaultTheme"))
        .and_then(Value::as_str);
    let default_appearance = settings
        .as_ref()
        .and_then(|m| m.get("defaultAppearance"))
        .and_then(Value::as_str);

    let (active, mode) = match default_theme {
        Some(builtin_t3::DUAL_SLUG) if installed => {
            let mode = match default_appearance {
                Some("light") => "light",
                Some("dark") => "dark",
                _ => "auto",
            };
            (true, Some(mode.to_owned()))
        }
        Some(slug)
            if builtin_t3::is_legacy_split_slug(slug)
                && is_regular_non_symlink_file(
                    anchor,
                    &themes_dir.join(format!("{slug}.json")),
                ) =>
        {
            let mode = if slug == "mixtape-light" {
                "light"
            } else {
                "dark"
            };
            (true, Some(mode.to_owned()))
        }
        _ => (false, None),
    };

    AppThemeStatus {
        detected: is_t3_detected(env),
        installed,
        active,
        mode,
    }
}

// ---------------------------------------------------------------- apply & remove

/// Installs (and unless `opts.install_only`, activates) Mixtape themes for `app`.
///
/// # Errors
/// If any target path component is a symlink or non-regular file, if existing `settings.json`
/// is malformed or not a JSON object, or if writing fails.
pub fn apply_app(
    env: &ThemeEnv,
    app: ThemeApp,
    opts: ApplyOptions,
) -> Result<ApplyOutcome, String> {
    match app {
        ThemeApp::HerdrDesktop => apply_herdr(env, opts),
        ThemeApp::T3 => apply_t3(env, opts),
    }
}

/// Removes Mixtape's theme files for `app` and clears Mixtape theme keys from `settings.json`
/// if currently set to a Mixtape theme, leaving non-Mixtape themes and all other keys intact.
///
/// # Errors
/// If any target path component is a symlink or non-regular file, if existing `settings.json`
/// is malformed or not a JSON object, or if removing/writing fails.
pub fn remove_app(env: &ThemeEnv, app: ThemeApp) -> Result<RemoveOutcome, String> {
    match app {
        ThemeApp::HerdrDesktop => remove_herdr(env),
        ThemeApp::T3 => remove_t3(env),
    }
}

fn apply_herdr(env: &ThemeEnv, opts: ApplyOptions) -> Result<ApplyOutcome, String> {
    let anchor = safety_anchor(&env.home, &env.herdr_app_home);
    let themes_dir = env.herdr_app_home.join("themes");
    let layouts_dir = env.herdr_app_home.join("layouts");
    let mods_dir = env.herdr_app_home.join("mods");
    let mod_mixtape_dir = mods_dir.join(HERDR_LAYOUT_NAME);
    let settings_path = env.herdr_app_home.join("settings.json");
    let shared_path = env.herdr_app_home.join("shared.json");
    let entries = herdr_install_entries(env);

    // Pre-flight all paths & existing JSON files before creating or writing anything.
    for dir in [&themes_dir, &layouts_dir, &mods_dir, &mod_mixtape_dir] {
        let _ = reject_symlinks_along(anchor, dir, true)?;
    }
    for (dest, _) in &entries {
        let _ = reject_symlinks_along(anchor, dest, false)?;
    }
    let existing = if opts.install_only {
        None
    } else {
        Some((
            read_settings_for_edit(anchor, &settings_path)?,
            read_settings_for_edit(anchor, &shared_path)?,
        ))
    };

    for dir in [&themes_dir, &layouts_dir, &mod_mixtape_dir] {
        fs::create_dir_all(dir).map_err(|e| format!("couldn't create {}: {e}", dir.display()))?;
    }

    let layout_dest = layouts_dir.join(format!("{HERDR_LAYOUT_NAME}.json"));
    let include_mixtape_panel = crate::herdr_overlay::is_mod_installed(env);
    let rendered_layout = render_herdr_layout_json(include_mixtape_panel);

    let mut files_written = Vec::with_capacity(entries.len());
    for (dest, content) in entries {
        let _ = reject_symlinks_along(anchor, &dest, false)?;
        let bytes = if dest == layout_dest {
            rendered_layout.as_bytes()
        } else {
            content.as_bytes()
        };
        fsx::write_atomic(&dest, bytes, Some(0o644))
            .map_err(|e| format!("couldn't write {}: {e}", dest.display()))?;
        files_written.push(dest);
    }

    let mut settings_updated = false;
    let mut live_notified = false;
    if let Some((mut loaded_settings, mut loaded_shared)) = existing {
        loaded_settings.map.insert(
            "theme".to_owned(),
            json!({ "light": HERDR_LIGHT_SLUG, "dark": HERDR_DARK_SLUG }),
        );
        match opts.mode {
            ThemeMode::Auto => {
                loaded_settings.map.remove("appearance");
            }
            ThemeMode::Light | ThemeMode::Dark => {
                loaded_settings.map.insert(
                    "appearance".to_owned(),
                    Value::String(opts.mode.as_str().to_owned()),
                );
            }
        }
        settings_updated = loaded_settings.save_if_changed(anchor, &settings_path)?;

        // Order matters when Herdr is live: switch to the `mixtape` layout FIRST, then apply
        // Mixtape themes so `app.theme` never pollutes `layouts/.state/main.json`.
        live_notified = activate_herdr_live(env);
        if !live_notified {
            loaded_shared.map.insert(
                "layout".to_owned(),
                Value::String(HERDR_LAYOUT_NAME.to_owned()),
            );
            settings_updated |= loaded_shared.save_if_changed(anchor, &shared_path)?;
        }
    }

    Ok(ApplyOutcome {
        app: ThemeApp::HerdrDesktop,
        mode: opts.mode,
        install_only: opts.install_only,
        files_written,
        settings_updated,
        live_notified,
    })
}

fn herdr_live_binary(env: &ThemeEnv) -> Option<PathBuf> {
    let sock = env.herdr_app_home.join("herdr-app.sock");
    let meta = fs::symlink_metadata(&sock).ok()?;
    if meta.file_type().is_symlink() {
        return None;
    }
    find_herdr_binary(env)
}

fn activate_herdr_live(env: &ThemeEnv) -> bool {
    let Some(bin) = herdr_live_binary(env) else {
        return false;
    };
    if !run_with_timeout(
        &bin,
        &["do", "layout.switch", "--name", HERDR_LAYOUT_NAME],
        &env.herdr_app_home,
        HERDR_LIVE_TIMEOUT,
    ) {
        return false;
    }
    for slug in [HERDR_LIGHT_SLUG, HERDR_DARK_SLUG] {
        let _ = run_with_timeout(
            &bin,
            &["do", "app.theme", "--name", slug],
            &env.herdr_app_home,
            HERDR_LIVE_TIMEOUT,
        );
    }
    true
}

fn run_with_timeout(bin: &Path, args: &[&str], herdr_home: &Path, timeout: Duration) -> bool {
    let Ok(mut child) = Command::new(bin)
        .args(args)
        .env("HERDR_APP_HOME", herdr_home)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
    else {
        return false;
    };
    let deadline = Instant::now() + timeout;
    loop {
        match child.try_wait() {
            Ok(Some(status)) => return status.success(),
            Ok(None) => {
                if Instant::now() >= deadline {
                    let _ = child.kill();
                    let _ = child.wait();
                    return false;
                }
                std::thread::sleep(Duration::from_millis(20));
            }
            Err(_) => {
                let _ = child.kill();
                let _ = child.wait();
                return false;
            }
        }
    }
}

fn switch_herdr_away_before_remove(
    env: &ThemeEnv,
    anchor: &Path,
    shared_path: &Path,
    loaded_shared: Option<LoadedSettings>,
    layout_existed: bool,
) -> Result<bool, String> {
    let shared_layout = loaded_shared
        .as_ref()
        .and_then(|s| s.map.get("layout"))
        .and_then(Value::as_str);
    let shared_is_mixtape = shared_layout == Some(HERDR_LAYOUT_NAME);
    let live_switched = if shared_is_mixtape || (shared_layout.is_none() && layout_existed) {
        herdr_live_binary(env).is_some_and(|bin| {
            run_with_timeout(
                &bin,
                &["do", "layout.switch", "--name", HERDR_DEFAULT_LAYOUT_NAME],
                &env.herdr_app_home,
                HERDR_LIVE_TIMEOUT,
            )
        })
    } else {
        false
    };
    let Some(mut shared) = loaded_shared else {
        return Ok(false);
    };
    if !shared_is_mixtape {
        return Ok(false);
    }
    let still_mixtape = !live_switched
        || read_settings_object_ro(anchor, shared_path)
            .and_then(|m| m.get("layout").and_then(Value::as_str).map(str::to_owned))
            .as_deref()
            == Some(HERDR_LAYOUT_NAME);
    if !still_mixtape {
        return Ok(false);
    }
    shared.map.insert(
        "layout".to_owned(),
        Value::String(HERDR_DEFAULT_LAYOUT_NAME.to_owned()),
    );
    shared.save_if_changed(anchor, shared_path)
}

fn herdr_managed_files(env: &ThemeEnv) -> Vec<PathBuf> {
    let layouts_state_dir = env.herdr_app_home.join("layouts/.state");
    let mod_mixtape_dir = env.herdr_app_home.join("mods").join(HERDR_LAYOUT_NAME);
    let mut files: Vec<PathBuf> = herdr_install_entries(env)
        .into_iter()
        .map(|(path, _)| path)
        .collect();
    files.extend([
        layouts_state_dir.join(format!("{HERDR_LAYOUT_NAME}.json")),
        // Herdr 0.1.21 auto-generates these editor-typing files inside loaded mod folders.
        mod_mixtape_dir.join("gpui-kit.d.ts"),
        mod_mixtape_dir.join("jsconfig.json"),
    ]);
    files
}

fn remove_herdr(env: &ThemeEnv) -> Result<RemoveOutcome, String> {
    let anchor = safety_anchor(&env.home, &env.herdr_app_home);
    let themes_dir = env.herdr_app_home.join("themes");
    let layouts_dir = env.herdr_app_home.join("layouts");
    let layouts_state_dir = layouts_dir.join(".state");
    let mods_dir = env.herdr_app_home.join("mods");
    let mod_mixtape_dir = mods_dir.join(HERDR_LAYOUT_NAME);
    let settings_path = env.herdr_app_home.join("settings.json");
    let shared_path = env.herdr_app_home.join("shared.json");
    let main_state_path = layouts_state_dir.join(format!("{HERDR_DEFAULT_LAYOUT_NAME}.json"));
    let layout_file = layouts_dir.join(format!("{HERDR_LAYOUT_NAME}.json"));
    let managed_files = herdr_managed_files(env);

    // Pre-flight all managed directories, files, shared.json, and settings.json before
    // switching layouts or removing anything.
    for dir in [
        &themes_dir,
        &layouts_dir,
        &layouts_state_dir,
        &mods_dir,
        &mod_mixtape_dir,
    ] {
        let _ = reject_symlinks_along(anchor, dir, true)?;
    }
    let mut layout_existed = false;
    for path in &managed_files {
        let exists = reject_symlinks_along(anchor, path, false)?;
        if path == &layout_file {
            layout_existed = exists;
        }
    }
    let loaded_shared = read_existing_settings(anchor, &shared_path)?;
    let loaded_settings = read_existing_settings(anchor, &settings_path)?;
    let loaded_main_state = read_existing_settings(anchor, &main_state_path)?;

    // Step 1: Clear Mixtape theme & layout entries from settings.json (and any legacy
    // Mixtape theme pick saved in `layouts/.state/main.json`) BEFORE switching to `main`
    // and deleting theme files so a live Herdr instance never reloads a missing theme.
    let mut settings_updated = false;
    if let Some(mut loaded) = loaded_settings
        && (clear_herdr_mixtape_theme(&mut loaded.map)
            | clear_herdr_mixtape_layout(&mut loaded.map))
    {
        settings_updated |= loaded.save_if_changed(anchor, &settings_path)?;
    }
    if let Some(mut main_state) = loaded_main_state
        && clear_herdr_mixtape_theme(&mut main_state.map)
    {
        settings_updated |= main_state.save_if_changed(anchor, &main_state_path)?;
    }

    // Step 2: Switch away from `mixtape` layout BEFORE deleting `layouts/mixtape.json` or
    // `mods/mixtape/` so a live Herdr instance never reloads a missing layout.
    settings_updated |=
        switch_herdr_away_before_remove(env, anchor, &shared_path, loaded_shared, layout_existed)?;

    // Step 3: Symlink-safely remove all managed files and the empty `mods/mixtape` folder.
    let mut files_removed = Vec::new();
    for dest in managed_files {
        if reject_symlinks_along(anchor, &dest, false)? {
            fs::remove_file(&dest)
                .map_err(|e| format!("couldn't remove {}: {e}", dest.display()))?;
            files_removed.push(dest);
        }
    }
    if reject_symlinks_along(anchor, &mod_mixtape_dir, true)? {
        match fs::remove_dir(&mod_mixtape_dir) {
            Ok(()) => {}
            Err(e)
                if matches!(
                    e.kind(),
                    io::ErrorKind::NotFound | io::ErrorKind::DirectoryNotEmpty
                ) => {}
            Err(e) => {
                return Err(format!(
                    "couldn't remove {}: {e}",
                    mod_mixtape_dir.display()
                ));
            }
        }
    }

    Ok(RemoveOutcome {
        app: ThemeApp::HerdrDesktop,
        files_removed,
        settings_updated,
    })
}

fn clear_herdr_mixtape_layout(map: &mut Map<String, Value>) -> bool {
    let Some(Value::Object(layouts)) = map.get_mut("layouts") else {
        return false;
    };
    let removed = layouts.remove(HERDR_LAYOUT_NAME).is_some();
    if removed && layouts.is_empty() {
        map.remove("layouts");
    }
    removed
}

fn clear_herdr_mixtape_theme(map: &mut Map<String, Value>) -> bool {
    let Some(theme_val) = map.get_mut("theme") else {
        return false;
    };
    match theme_val {
        Value::String(s) if s == HERDR_LIGHT_SLUG || s == HERDR_DARK_SLUG => {
            map.remove("theme");
            true
        }
        Value::Object(obj) => {
            let mut changed = false;
            if obj.get("light").and_then(Value::as_str) == Some(HERDR_LIGHT_SLUG) {
                obj.remove("light");
                changed = true;
            }
            if obj.get("dark").and_then(Value::as_str) == Some(HERDR_DARK_SLUG) {
                obj.remove("dark");
                changed = true;
            }
            if changed && obj.is_empty() {
                map.remove("theme");
            }
            changed
        }
        _ => false,
    }
}

/// Classification of an entry in a T3 managed directory (`themes/` or `keybindings.json`).
/// Shared between `themes.rs` (`mxtp themes`) and `plan::t3` (passive `mxtp run`).
pub(crate) enum ManagedEntry {
    Missing,
    Regular(u64),
    ManagedSymlink(PathBuf),
    ForeignSymlink(PathBuf),
    NonRegular,
}

/// Inspects `dest` without following symlinks, resolving any symlink relative to `base_dir`
/// and classifying whether it points inside Mixtape-managed roots.
pub(crate) fn inspect_managed_entry(
    base_dir: &Path,
    dest: &Path,
    is_managed: &impl Fn(&Path) -> bool,
) -> io::Result<ManagedEntry> {
    match fs::symlink_metadata(dest) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(ManagedEntry::Missing),
        Err(e) => Err(e),
        Ok(m) if m.file_type().is_symlink() => {
            let resolved = normalize(&base_dir.join(fs::read_link(dest)?));
            if is_managed(&resolved) {
                Ok(ManagedEntry::ManagedSymlink(resolved))
            } else {
                Ok(ManagedEntry::ForeignSymlink(resolved))
            }
        }
        Ok(m) if m.is_file() => Ok(ManagedEntry::Regular(m.len())),
        Ok(_) => Ok(ManagedEntry::NonRegular),
    }
}

/// Whether a regular T3 theme file `bytes` named `filename` is safe for Mixtape to prune
/// (either matches our ownership ledger `record` or a known legacy split theme digest).
pub(crate) fn is_removable_t3_theme(
    bytes: &[u8],
    filename: &str,
    record: &BTreeMap<String, String>,
) -> bool {
    let tracked = record.get(filename).map(String::as_str);
    let legacy = builtin_t3::legacy_split_sha_for_filename(filename);
    if tracked.is_none() && legacy.is_none() {
        return false;
    }
    let sha = sha256_hex(bytes);
    tracked == Some(sha.as_str()) || legacy == Some(sha.as_str())
}

/// Lists stale legacy split T3 theme staging files (`mixtape-light.json`, `mixtape-dark.json`)
/// under `~/.local/share/mixtape/builtin-t3-themes/`, refusing any symlink along the path.
pub(crate) fn stale_legacy_t3_staging_files(
    home: &Path,
    max_bytes: u64,
) -> Vec<(PathBuf, Vec<u8>)> {
    let staging_dir = Paths::new(home).builtin_t3_themes;
    if !reject_symlinks_along(home, &staging_dir, true).unwrap_or(false) {
        return Vec::new();
    }
    builtin_t3::LEGACY_SPLIT_THEMES
        .iter()
        .filter_map(|(slug, _)| {
            let stale = staging_dir.join(format!("{slug}.json"));
            let m = fs::symlink_metadata(&stale).ok()?;
            (!m.file_type().is_symlink() && m.is_file() && m.len() <= max_bytes)
                .then(|| fs::read(&stale).ok().map(|b| (stale, b)))
                .flatten()
        })
        .collect()
}

fn is_managed_root(managed_roots: &[PathBuf]) -> impl Fn(&Path) -> bool + '_ {
    move |resolved: &Path| {
        managed_roots
            .iter()
            .any(|r| resolved.starts_with(normalize(r)))
    }
}

/// Backs up an existing user-customized T3 theme file into `<state_dir>/replaced/<YYYY-MM-DD>/...`
/// atomically (mode `0600`, non-clobbering numeric suffix) before explicit replacement.
fn backup_custom_t3_theme(
    paths: &Paths,
    dest: &Path,
    filename: &str,
    new_bytes: &[u8],
    record: &BTreeMap<String, String>,
) -> Result<(), String> {
    let Ok(meta) = fs::symlink_metadata(dest) else {
        return Ok(());
    };
    if !meta.is_file() || meta.file_type().is_symlink() {
        return Ok(());
    }
    if meta.len() > MAX_SETTINGS_BYTES {
        return Err(format!(
            "{} is larger than 4 MiB; refusing to overwrite it without a backup",
            dest.display()
        ));
    }
    let existing_bytes =
        fs::read(dest).map_err(|e| format!("couldn't read {}: {e}", dest.display()))?;
    if existing_bytes == new_bytes
        || record
            .get(filename)
            .is_some_and(|s| s == &sha256_hex(&existing_bytes))
    {
        return Ok(());
    }
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs();
    Keeper::new(&paths.replaced, &paths.home, now)
        .file(dest, &existing_bytes, fsx::is_executable_meta(&meta))
        .map_err(|e| {
            format!(
                "couldn't back up existing {} before replacing it: {e}",
                dest.display()
            )
        })?;
    Ok(())
}

/// Removes legacy split T3 themes (`mixtape-light.json`, `mixtape-dark.json`) in `themes_dir`
/// ONLY if they are Mixtape-managed symlinks OR regular files matching
/// [`builtin_t3::LEGACY_SPLIT_THEMES`] OR their ledger entry in `record` — never deleting a
/// user-customized file. Also cleans up those slugs from `record` and removes stale legacy
/// files under `~/.local/share/mixtape/builtin-t3-themes/`.
fn cleanup_legacy_t3_split_themes(
    env: &ThemeEnv,
    themes_dir: &Path,
    record: &mut BTreeMap<String, String>,
    files_removed: &mut Vec<PathBuf>,
) -> Result<bool, String> {
    let is_managed = is_managed_root(&env.managed_roots);
    let mut record_changed = false;
    for (slug, _) in builtin_t3::LEGACY_SPLIT_THEMES {
        let filename = format!("{slug}.json");
        let dest = themes_dir.join(&filename);
        let should_remove = match inspect_managed_entry(themes_dir, &dest, &is_managed) {
            Ok(ManagedEntry::ManagedSymlink(_)) => true,
            Ok(ManagedEntry::Regular(len)) if len <= MAX_SETTINGS_BYTES => {
                fs::read(&dest).is_ok_and(|bytes| is_removable_t3_theme(&bytes, &filename, record))
            }
            _ => false,
        };
        if should_remove {
            fs::remove_file(&dest)
                .map_err(|e| format!("couldn't remove {}: {e}", dest.display()))?;
            files_removed.push(dest);
        }
        record_changed |= record.remove(&filename).is_some();
    }

    for (stale, _) in stale_legacy_t3_staging_files(&env.home, MAX_SETTINGS_BYTES) {
        let _ = fs::remove_file(&stale);
    }
    Ok(record_changed)
}

/// Clears stale built-in T3 theme conflict lines from `last-update.json` after an explicit
/// `mxtp themes apply t3` succeeds. Leaves all other problems and missing/symlinked/oversized
/// files (including symlinked ancestor directories) intact.
fn clear_stale_t3_theme_problems(home: &Path, last_update_path: &Path) {
    if !is_regular_non_symlink_file(home, last_update_path) {
        return;
    }
    let Ok(meta) = fs::symlink_metadata(last_update_path) else {
        return;
    };
    if meta.len() > MAX_SETTINGS_BYTES {
        return;
    }
    let Some(mut last) = LastUpdate::load(last_update_path) else {
        return;
    };
    let before = last.problems.len();
    last.problems.retain(|line| {
        !(line.contains(".t3/userdata/themes/mixtape.json")
            || line.contains(".t3/userdata/themes/mixtape-light.json")
            || line.contains(".t3/userdata/themes/mixtape-dark.json"))
    });
    if last.problems.len() != before {
        let _ = last.save(last_update_path);
    }
}

fn load_t3_record(env: &ThemeEnv) -> (bool, BTreeMap<String, String>) {
    let is_default_t3 = env.t3_home == env.home.join(".t3");
    let record = if is_default_t3 {
        read_themes_record(&env.home).1
    } else {
        BTreeMap::new()
    };
    (is_default_t3, record)
}

fn check_t3_theme_dest(
    themes_dir: &Path,
    dest: &Path,
    managed_roots: &[PathBuf],
    verb: &str,
) -> Result<bool, String> {
    let is_managed = is_managed_root(managed_roots);
    match inspect_managed_entry(themes_dir, dest, &is_managed)
        .map_err(|e| format!("couldn't inspect {}: {e}", dest.display()))?
    {
        ManagedEntry::Missing => Ok(false),
        ManagedEntry::Regular(_) | ManagedEntry::ManagedSymlink(_) => Ok(true),
        ManagedEntry::ForeignSymlink(_) => Err(format!(
            "{} is a symlink outside Mixtape; refusing to {verb} it",
            dest.display()
        )),
        ManagedEntry::NonRegular => Err(format!(
            "{} is not a regular file; refusing to {verb} it",
            dest.display()
        )),
    }
}

fn apply_t3(env: &ThemeEnv, opts: ApplyOptions) -> Result<ApplyOutcome, String> {
    let anchor = safety_anchor(&env.home, &env.t3_home);
    let userdata = env.t3_userdata();
    let themes_dir = userdata.join("themes");
    let settings_path = userdata.join("settings.json");
    let paths = Paths::new(&env.home);
    let (is_default_t3, mut record) = load_t3_record(env);

    // Pre-flight all paths & existing settings.json before creating or writing anything.
    let _ = reject_symlinks_along(anchor, &themes_dir, true)?;
    for (slug, _) in builtin_t3::THEMES {
        let dest = themes_dir.join(format!("{slug}.json"));
        let _ = check_t3_theme_dest(&themes_dir, &dest, &env.managed_roots, "modify")?;
    }
    let existing_settings = (!opts.install_only)
        .then(|| read_settings_for_edit(anchor, &settings_path))
        .transpose()?;

    fs::create_dir_all(&themes_dir)
        .map_err(|e| format!("couldn't create {}: {e}", themes_dir.display()))?;

    let mut files_written = Vec::new();
    for (slug, content) in builtin_t3::THEMES {
        let filename = format!("{slug}.json");
        let dest = themes_dir.join(&filename);
        let _ = check_t3_theme_dest(&themes_dir, &dest, &env.managed_roots, "modify")?;
        backup_custom_t3_theme(&paths, &dest, &filename, content.as_bytes(), &record)?;
        fsx::write_atomic(&dest, content.as_bytes(), Some(0o644))
            .map_err(|e| format!("couldn't write {}: {e}", dest.display()))?;
        record.insert(filename, sha256_hex(content.as_bytes()));
        files_written.push(dest);
    }
    let mut legacy_removed = Vec::new();
    cleanup_legacy_t3_split_themes(env, &themes_dir, &mut record, &mut legacy_removed)?;
    if is_default_t3 {
        // Keep mxtp's passive-sync ownership record aligned when operating on ~/.t3.
        let _ = write_themes_record(&env.home, &record);
        clear_stale_t3_theme_problems(&env.home, &paths.last_update);
    }

    let mut settings_updated = false;
    if let Some(mut loaded) = existing_settings {
        let appearance = match opts.mode {
            ThemeMode::Auto => "system",
            ThemeMode::Light => "light",
            ThemeMode::Dark => "dark",
        };
        let stamp = fresh_timestamp(&loaded.map);
        for (k, v) in [
            ("defaultTheme", builtin_t3::DUAL_SLUG),
            ("defaultAppearance", appearance),
            ("defaultThemeSetAt", stamp.as_str()),
            ("defaultAppearanceSetAt", stamp.as_str()),
        ] {
            loaded.map.insert(k.to_owned(), Value::String(v.to_owned()));
        }
        settings_updated = loaded.save_if_changed(anchor, &settings_path)?;
    }

    Ok(ApplyOutcome {
        app: ThemeApp::T3,
        mode: opts.mode,
        install_only: opts.install_only,
        files_written,
        settings_updated,
        live_notified: false,
    })
}

fn remove_t3(env: &ThemeEnv) -> Result<RemoveOutcome, String> {
    let anchor = safety_anchor(&env.home, &env.t3_home);
    let userdata = env.t3_userdata();
    let themes_dir = userdata.join("themes");
    let settings_path = userdata.join("settings.json");
    let (is_default_t3, mut record) = load_t3_record(env);

    let _ = reject_symlinks_along(anchor, &themes_dir, true)?;

    let mut record_changed = false;
    let mut files_removed = Vec::new();

    for (slug, _) in builtin_t3::THEMES {
        let filename = format!("{slug}.json");
        let dest = themes_dir.join(&filename);
        if check_t3_theme_dest(&themes_dir, &dest, &env.managed_roots, "remove")? {
            fs::remove_file(&dest)
                .map_err(|e| format!("couldn't remove {}: {e}", dest.display()))?;
            files_removed.push(dest);
        }
        record_changed |= record.remove(&filename).is_some();
    }
    record_changed |=
        cleanup_legacy_t3_split_themes(env, &themes_dir, &mut record, &mut files_removed)?;
    if record_changed && is_default_t3 {
        let _ = write_themes_record(&env.home, &record);
    }

    let mut settings_updated = false;
    if let Some(mut loaded) = read_existing_settings(anchor, &settings_path)? {
        let is_mixtape = loaded
            .map
            .get("defaultTheme")
            .and_then(Value::as_str)
            .is_some_and(|s| s == builtin_t3::DUAL_SLUG || builtin_t3::is_legacy_split_slug(s));
        if is_mixtape {
            for k in [
                "defaultTheme",
                "defaultAppearance",
                "defaultThemeSetAt",
                "defaultAppearanceSetAt",
            ] {
                loaded.map.remove(k);
            }
            settings_updated = loaded.save_if_changed(anchor, &settings_path)?;
        }
    }

    Ok(RemoveOutcome {
        app: ThemeApp::T3,
        files_removed,
        settings_updated,
    })
}

// ---------------------------------------------------------------- settings & path safety helpers

/// Picks the ancestor from which every path component is checked with `symlink_metadata`.
/// Uses `home` when `app_root` is inside `home`, otherwise `app_root` itself (so macOS
/// system symlinks like `/var -> /private/var` above custom external dirs never false-fail,
/// while `app_root` and every component inside it are still checked strictly).
pub(crate) fn safety_anchor<'a>(home: &'a Path, app_root: &'a Path) -> &'a Path {
    if app_root.strip_prefix(home).is_ok() {
        home
    } else {
        app_root
    }
}

fn check_entry_kind(path: &Path, want_dir: bool) -> Result<bool, String> {
    match fs::symlink_metadata(path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(false),
        Err(e) => Err(format!("couldn't inspect {}: {e}", path.display())),
        Ok(m) if m.file_type().is_symlink() => Err(format!(
            "{} is a symlink; refusing to modify it",
            path.display()
        )),
        Ok(m) if want_dir && !m.is_dir() => Err(format!(
            "{} is not a directory; refusing to modify it",
            path.display()
        )),
        Ok(m) if !want_dir && !m.is_file() => Err(format!(
            "{} is not a regular file; refusing to modify it",
            path.display()
        )),
        Ok(_) => Ok(true),
    }
}

/// Checks `anchor` and every existing component from `anchor` down to `target` with
/// `symlink_metadata`. Returns `Ok(true)` if `target` exists with the expected kind,
/// `Ok(false)` if `target` does not exist yet, or `Err` on any symlink or wrong file type.
pub(crate) fn reject_symlinks_along(
    anchor: &Path,
    target: &Path,
    expect_dir: bool,
) -> Result<bool, String> {
    let rel = target.strip_prefix(anchor).map_err(|_| {
        format!(
            "internal path error: {} is outside {}",
            target.display(),
            anchor.display()
        )
    })?;
    let mut cur = anchor.to_path_buf();
    if !check_entry_kind(&cur, true)? {
        return Ok(false);
    }
    let comps: Vec<_> = rel.components().collect();
    for (idx, comp) in comps.iter().enumerate() {
        cur.push(comp);
        if !check_entry_kind(&cur, idx + 1 < comps.len() || expect_dir)? {
            return Ok(false);
        }
    }
    Ok(true)
}

struct LoadedSettings {
    map: Map<String, Value>,
    original: Option<Vec<u8>>,
}

impl LoadedSettings {
    fn save_if_changed(&self, anchor: &Path, settings_path: &Path) -> Result<bool, String> {
        let mut rendered = serde_json::to_vec_pretty(&Value::Object(self.map.clone()))
            .map_err(|e| e.to_string())?;
        rendered.push(b'\n');
        if self.original.as_deref() == Some(rendered.as_slice()) {
            return Ok(false);
        }
        if let Some(parent) = settings_path.parent() {
            fs::create_dir_all(parent)
                .map_err(|e| format!("couldn't create {}: {e}", parent.display()))?;
        }
        let _ = reject_symlinks_along(anchor, settings_path, false)?;
        fsx::write_atomic(settings_path, &rendered, None)
            .map_err(|e| format!("couldn't write {}: {e}", settings_path.display()))?;
        Ok(true)
    }
}

fn read_existing_settings(anchor: &Path, path: &Path) -> Result<Option<LoadedSettings>, String> {
    if reject_symlinks_along(anchor, path, false)? {
        read_settings_for_edit(anchor, path).map(Some)
    } else {
        Ok(None)
    }
}

fn read_settings_for_edit(anchor: &Path, settings_path: &Path) -> Result<LoadedSettings, String> {
    if !reject_symlinks_along(anchor, settings_path, false)? {
        return Ok(LoadedSettings {
            map: Map::new(),
            original: None,
        });
    }
    let meta = fs::symlink_metadata(settings_path)
        .map_err(|e| format!("couldn't inspect {}: {e}", settings_path.display()))?;
    if meta.len() > MAX_SETTINGS_BYTES {
        return Err(format!(
            "{} is larger than 4 MiB; refusing to modify it",
            settings_path.display()
        ));
    }
    let bytes = fs::read(settings_path)
        .map_err(|e| format!("couldn't read {}: {e}", settings_path.display()))?;
    let value: Value = serde_json::from_slice(&bytes)
        .map_err(|e| format!("{} isn't valid JSON: {e}", settings_path.display()))?;
    let map = value.as_object().cloned().ok_or_else(|| {
        format!(
            "{} must contain a top-level JSON object",
            settings_path.display()
        )
    })?;
    Ok(LoadedSettings {
        map,
        original: Some(bytes),
    })
}

/// Formats `dur` (since Unix epoch) as RFC-3339 / ISO-8601 UTC with milliseconds:
/// `YYYY-MM-DDTHH:MM:SS.sssZ`.
#[must_use]
pub fn format_utc_millis(dur: Duration) -> String {
    let total_secs = dur.as_secs();
    let millis = dur.subsec_millis();
    let days = total_secs / 86_400;
    let rem = total_secs % 86_400;
    let hour = rem / 3_600;
    let min = (rem % 3_600) / 60;
    let sec = rem % 60;
    // Howard Hinnant's `civil_from_days` algorithm (UTC).
    let z = i64::try_from(days).unwrap_or(i64::MAX / 2) + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let day = doy - (153 * mp + 2) / 5 + 1;
    let month = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = yoe + era * 400 + i64::from(month <= 2);
    format!("{year:04}-{month:02}-{day:02}T{hour:02}:{min:02}:{sec:02}.{millis:03}Z")
}

/// Returns a fresh UTC millisecond timestamp strictly distinct from any existing
/// `defaultThemeSetAt` / `defaultAppearanceSetAt` value in `map`.
fn fresh_timestamp(map: &Map<String, Value>) -> String {
    let mut dur = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default();
    let mut stamp = format_utc_millis(dur);
    let existing = [
        map.get("defaultThemeSetAt").and_then(Value::as_str),
        map.get("defaultAppearanceSetAt").and_then(Value::as_str),
    ];
    if existing.contains(&Some(stamp.as_str())) {
        dur += Duration::from_millis(1);
        stamp = format_utc_millis(dur);
    }
    stamp
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::PermissionsExt as _;

    use super::*;

    fn is_strict_rrggbb(s: &str) -> bool {
        let Some(hex) = s.strip_prefix('#') else {
            return false;
        };
        hex.len() == 6 && hex.bytes().all(|b| b.is_ascii_hexdigit())
    }

    fn relative_luminance(hex: &str) -> f64 {
        let h = hex.strip_prefix('#').unwrap();
        let ch = |range: std::ops::Range<usize>| {
            let c = f64::from(u8::from_str_radix(&h[range], 16).unwrap()) / 255.0;
            if c <= 0.03928 {
                c / 12.92
            } else {
                ((c + 0.055) / 1.055).powf(2.4)
            }
        };
        0.2126 * ch(0..2) + 0.7152 * ch(2..4) + 0.0722 * ch(4..6)
    }

    fn contrast_ratio(fg: &str, bg: &str) -> f64 {
        let l1 = relative_luminance(fg);
        let l2 = relative_luminance(bg);
        let (hi, lo) = if l1 >= l2 { (l1, l2) } else { (l2, l1) };
        (hi + 0.05) / (lo + 0.05)
    }

    #[test]
    fn herdr_builtin_themes_match_schema_luminance_and_wcag_aa_contrast() {
        for (slug, raw, expect_light) in [
            (HERDR_LIGHT_SLUG, HERDR_LIGHT_JSON, true),
            (HERDR_DARK_SLUG, HERDR_DARK_JSON, false),
        ] {
            let v: Value = serde_json::from_str(raw)
                .unwrap_or_else(|e| panic!("{slug} is not valid JSON: {e}"));
            let obj = v.as_object().expect("top-level JSON object");

            // Exact top-level fields required by herdr-app 0.1.21 (`#rrggbb` only, no alpha).
            for key in ["background", "foreground", "selection", "cursor"] {
                let hex = obj
                    .get(key)
                    .and_then(Value::as_str)
                    .unwrap_or_else(|| panic!("{slug} missing top-level `{key}`"));
                assert!(
                    is_strict_rrggbb(hex),
                    "{slug} top-level `{key}` must be #rrggbb: {hex}"
                );
            }

            let ansi = obj
                .get("ansi")
                .and_then(Value::as_array)
                .unwrap_or_else(|| panic!("{slug} missing `ansi` array"));
            assert_eq!(ansi.len(), 16, "{slug} must have exactly 16 ANSI colors");
            for (idx, item) in ansi.iter().enumerate() {
                let hex = item
                    .as_str()
                    .unwrap_or_else(|| panic!("{slug} ansi[{idx}] must be string"));
                assert!(
                    is_strict_rrggbb(hex),
                    "{slug} ansi[{idx}] must be #rrggbb: {hex}"
                );
            }

            // CRITICAL luminance classification check (`herdr-app` classifies Light vs Dark
            // from top-level `background` luminance).
            let bg = obj["background"].as_str().unwrap();
            let bg_lum = relative_luminance(bg);
            if expect_light {
                assert!(
                    bg_lum > 0.5,
                    "{slug} top-level background {bg} must be light (luminance {bg_lum:.3})"
                );
            } else {
                assert!(
                    bg_lum < 0.2,
                    "{slug} top-level background {bg} must be dark (luminance {bg_lum:.3})"
                );
            }

            // Exact 21-token colors map.
            let colors = obj
                .get("colors")
                .and_then(Value::as_object)
                .unwrap_or_else(|| panic!("{slug} missing `colors` object"));
            assert_eq!(
                colors.len(),
                HERDR_COLOR_KEYS.len(),
                "{slug} colors map key count"
            );
            for key in HERDR_COLOR_KEYS {
                let hex = colors
                    .get(key)
                    .and_then(Value::as_str)
                    .unwrap_or_else(|| panic!("{slug} missing colors.{key}"));
                assert!(
                    is_strict_rrggbb(hex),
                    "{slug} colors.{key} must be #rrggbb: {hex}"
                );
            }

            // WCAG AA (>= 4.5:1) on primary text, accent, and solid pairs.
            let fg = obj["foreground"].as_str().unwrap();
            let sel = obj["selection"].as_str().unwrap();
            let cur = obj["cursor"].as_str().unwrap();
            let c = |k: &str| colors[k].as_str().unwrap();
            for (label, a, b) in [
                ("foreground/background", fg, bg),
                ("foreground/selection", fg, sel),
                ("cursor/background", cur, bg),
                ("foreground/canvas", fg, c("canvas")),
                ("foreground/chrome", fg, c("chrome")),
                ("foreground/surface", fg, c("surface")),
                ("foreground/raised", fg, c("raised")),
                ("foreground/hover", fg, c("hover")),
                ("foreground/selected", fg, c("selected")),
                ("muted/canvas", c("muted"), c("canvas")),
                ("muted/surface", c("muted"), c("surface")),
                ("accent/canvas", c("accent"), c("canvas")),
                ("accent/surface", c("accent"), c("surface")),
                (
                    "accent_foreground/accent",
                    c("accent_foreground"),
                    c("accent"),
                ),
                ("solid_foreground/solid", c("solid_foreground"), c("solid")),
            ] {
                let ratio = contrast_ratio(a, b);
                assert!(
                    ratio >= 4.5,
                    "{slug} {label} ({a} on {b}) contrast {ratio:.2} < 4.5"
                );
            }

            assert_herdr_border_and_input_contrast(slug, bg, colors);
        }
    }

    fn assert_herdr_border_and_input_contrast(slug: &str, bg: &str, colors: &Map<String, Value>) {
        assert_ne!(
            slug, HERDR_LAYOUT_NAME,
            "HERDR_THEMES must never include a theme matching layout name `{HERDR_LAYOUT_NAME}`"
        );
        let c = |k: &str| colors[k].as_str().unwrap();
        // In Herdr's GPUI renderer `colors.input` is a border color, NOT an input fill.
        for (other_name, other_hex) in [
            ("surface", c("surface")),
            ("background", bg),
            ("chrome", c("chrome")),
        ] {
            assert_ne!(
                c("input"),
                other_hex,
                "{slug} colors.input must be a border color, not equal to {other_name}"
            );
        }
        for (label, a, b, min_ratio) in [
            ("border/chrome", c("border"), c("chrome"), 1.4),
            ("border/background", c("border"), bg, 1.5),
            ("input/surface", c("input"), c("surface"), 1.8),
            ("input/chrome", c("input"), c("chrome"), 1.8),
        ] {
            let ratio = contrast_ratio(a, b);
            assert!(
                ratio >= min_ratio,
                "{slug} {label} ({a} on {b}) contrast {ratio:.2} < {min_ratio:.2}"
            );
        }
    }

    fn collect_layout_node_ids(node: &Value, out: &mut Vec<String>) {
        if let Some(id) = node.get("id").and_then(Value::as_str) {
            out.push(id.to_owned());
        }
        if let Some(children) = node.get("children").and_then(Value::as_array) {
            for child in children {
                collect_layout_node_ids(child, out);
            }
        }
    }

    fn find_layout_node<'a>(node: &'a Value, id: &str) -> Option<&'a Value> {
        if node.get("id").and_then(Value::as_str) == Some(id) {
            return Some(node);
        }
        node.get("children")
            .and_then(Value::as_array)?
            .iter()
            .find_map(|child| find_layout_node(child, id))
    }

    #[test]
    fn herdr_builtin_look_layout_mod_and_preview_match_schema() {
        let layout: Value = serde_json::from_str(HERDR_LAYOUT_JSON).expect("valid layout JSON");
        assert_eq!(layout["id"], "root");
        assert_eq!(layout["type"], "column");
        assert_eq!(layout["resizable"], false);
        assert_eq!(layout["titlebar"], "none");
        assert_eq!(layout["preview"], "mods/mixtape/preview.svg");
        assert_eq!(layout["traffic_lights"], json!([12, 19]));
        assert!(layout.get("font").is_none(), "must not lock user font");
        assert!(
            layout.get("ui_font").is_none(),
            "must not lock user ui_font"
        );
        assert!(
            layout.get("theme").is_none(),
            "must leave theme unset so settings.json light/dark auto-switching works"
        );

        let options = layout["options"].as_object().expect("options object");
        for opt in [
            "brand_trim",
            "tactile_texture",
            "pane_gaps",
            "sidebar_button",
            "space_marks",
            "helpers",
        ] {
            assert!(options.contains_key(opt), "missing layout option `{opt}`");
        }
        assert_eq!(options["brand_trim"]["kind"], "switch");
        assert_eq!(options["brand_trim"]["default"], true);
        assert_eq!(
            options["brand_trim"]["set"]["off"]["brand-trim"]["hidden"],
            true
        );
        assert_eq!(options["tactile_texture"]["kind"], "switch");
        assert_eq!(options["tactile_texture"]["default"], true);
        assert_eq!(options["pane_gaps"]["default"], "8");

        let mut ids = Vec::new();
        collect_layout_node_ids(&layout, &mut ids);
        for required in [
            "root",
            "brand-trim",
            "shell",
            "sidebar",
            "sheet-left-margin",
            "sheet",
            "main",
            "panel",
            "panel-body",
            "files",
            "changes",
        ] {
            assert!(
                ids.iter().any(|id| id == required),
                "missing required layout node id `{required}`"
            );
        }

        let shell = find_layout_node(&layout, "shell").expect("shell node");
        assert_eq!(shell["type"], "row");
        assert!(
            shell.get("resizable").is_none(),
            "shell row must omit resizable so sidebar drag-resize works"
        );

        assert_herdr_builtin_look_nodes(&layout, options);
        assert_herdr_builtin_look_mod();
    }

    fn assert_herdr_builtin_look_nodes(layout: &Value, options: &Map<String, Value>) {
        for (node_id, expected_part) in [
            ("brand-trim", "trim"),
            ("sidebar-top", "top"),
            ("spaces", "spaces"),
            ("agents", "agents"),
            ("sidebar-footer", "foot"),
            ("tabs", "tabs"),
        ] {
            let node = find_layout_node(layout, node_id)
                .unwrap_or_else(|| panic!("missing node `{node_id}`"));
            assert_eq!(node["content"]["mod"], HERDR_LAYOUT_NAME, "{node_id}");
            assert_eq!(
                node["content"]["props"]["part"], expected_part,
                "{node_id} part"
            );
        }
        let trim = find_layout_node(layout, "brand-trim").expect("brand-trim node");
        assert_eq!(trim["size"]["px"], 3);
        assert_eq!(layout["background"], "canvas");

        let sidebar = find_layout_node(layout, "sidebar").expect("sidebar node");
        assert_eq!(sidebar["background"], "chrome");

        let work = find_layout_node(layout, "work").expect("work node");
        assert_eq!(work["background"], "canvas");

        let main = find_layout_node(layout, "main").expect("main node");
        assert_eq!(main["background"], "canvas");
        assert_eq!(main["content"]["pane"]["gap"], 8);
        assert_eq!(main["content"]["pane"]["veil"], 0);
        assert_eq!(
            main["content"]["pane"]["corners"]["radii"],
            json!([8, 8, 8, 8])
        );
        assert_eq!(main["content"]["pane"]["corners"]["outside"], "canvas");
        assert_eq!(
            main["content"]["pane"]["header"]["content"]["mod"],
            HERDR_LAYOUT_NAME
        );
        assert_eq!(
            main["content"]["pane"]["header"]["content"]["props"]["part"],
            "pane"
        );
        assert_eq!(main["content"]["pane"]["header"]["height"], 34);

        let sheet = find_layout_node(layout, "sheet").expect("sheet node");
        assert_eq!(sheet["background"], "canvas");
        assert_eq!(sheet["gap"], 8);
        assert!(
            sheet.get("corners").is_none()
                && sheet.get("border").is_none()
                && sheet.get("shadow").is_none()
                && sheet.get("radius").is_none(),
            "sheet node must not combine conflicting border/shadow/radius/corners in card mode"
        );

        let panel = find_layout_node(layout, "panel").expect("panel node");
        assert_eq!(panel["background"], "surface");
        assert_eq!(panel["corners"]["radii"], json!([8, 8, 8, 8]));
        assert_eq!(panel["corners"]["outside"], "canvas");

        assert_eq!(
            options["pane_gaps"]["set"]["off"]["sheet"]["corners"]["radii"],
            json!([8, 8, 8, 8])
        );
        assert_eq!(
            options["pane_gaps"]["set"]["off"]["sheet"]["corners"]["outside"],
            "canvas"
        );
        assert_eq!(
            options["pane_gaps"]["set"]["off"]["panel"]["background"],
            "surface"
        );
        for gap in ["4", "8", "12"] {
            let set = &options["pane_gaps"]["set"][gap];
            assert_eq!(set["sheet"]["background"], "canvas");
            assert_eq!(set["main"]["background"], "canvas");
            assert_eq!(
                set["main"]["content"]["pane"]["corners"]["radii"],
                json!([8, 8, 8, 8])
            );
            assert_eq!(
                set["main"]["content"]["pane"]["corners"]["outside"],
                "canvas"
            );
            assert_eq!(set["panel"]["background"], "surface");
            assert_eq!(set["panel"]["corners"]["radii"], json!([8, 8, 8, 8]));
            assert_eq!(set["panel"]["corners"]["outside"], "canvas");
        }
    }

    fn assert_herdr_builtin_look_mod() {
        let manifest: Value =
            serde_json::from_str(HERDR_MOD_MANIFEST_JSON).expect("valid mod.json");
        assert_eq!(manifest["id"], "mixtape");
        assert_eq!(manifest["name"], "Mixtape");
        assert_eq!(manifest["version"], "0.2.0");
        assert_eq!(manifest["entry"], "main.js");
        assert_eq!(manifest["place"], "none");

        for stripe in ["#FF4436", "#FF8A1F", "#FFB800", "#3DBE7A", "#3EC6E0"] {
            assert!(
                HERDR_MOD_KIT_JS.contains(stripe),
                "kit.js missing brand stripe {stripe}"
            );
            assert!(
                HERDR_MOD_MARK_SVG.contains(stripe),
                "mark.svg missing brand stripe {stripe}"
            );
            assert!(
                HERDR_MOD_PREVIEW_SVG.contains(stripe),
                "preview.svg missing brand stripe {stripe}"
            );
        }
        assert!(HERDR_MOD_MAIN_JS.contains("brand_trim"));
        assert!(HERDR_MOD_KIT_JS.contains("tactile_texture"));
        assert!(HERDR_MOD_KIT_JS.contains("globalThis.window.paint_path"));
        assert!(HERDR_MOD_PREVIEW_SVG.contains("viewBox=\"0 0 162 86\""));
        assert!(
            !HERDR_MOD_PREVIEW_SVG.contains("<clipPath"),
            "preview.svg must not use <clipPath> (unsupported in GPUI SVG renderer)"
        );
        assert!(
            !HERDR_MOD_MARK_SVG.contains("<clipPath"),
            "mark.svg must not use <clipPath> (unsupported in GPUI SVG renderer)"
        );
    }

    #[test]
    fn herdr_tabs_renders_multicolor_mixtape_mark_via_image() {
        assert!(
            HERDR_MOD_TABS_JS.contains(
                "panelSegment(\"mixtape\", \"Mixtape\", \"mods/mixtape/mark.svg\", true)"
            ),
            "tabs.js must render the multi-color Mixtape panel icon via image()"
        );
        assert!(
            HERDR_MOD_TABS_JS.contains("image(iconPath).w(14).h(14).flex_none()"),
            "tabs.js panelSegment must use image() for multi-color icons"
        );
    }

    #[test]
    fn herdr_matte_texture_parity_forbids_glass_sheen_checkerboard_and_veil() {
        let overlay_main_js = crate::herdr_overlay::HERDR_OVERLAY_MAIN_JS;
        let js_sources = [
            ("mods/mixtape/main.js", HERDR_MOD_MAIN_JS),
            ("mods/mixtape/kit.js", HERDR_MOD_KIT_JS),
            ("mods/mixtape/sidebar.js", HERDR_MOD_SIDEBAR_JS),
            ("mods/mixtape/side.js", HERDR_MOD_SIDE_JS),
            ("mods/mixtape/tabs.js", HERDR_MOD_TABS_JS),
            ("mods/mixtape/pane.js", HERDR_MOD_PANE_JS),
            ("mods/mixtape-overlay/main.js", overlay_main_js),
        ];

        for (name, src) in js_sources {
            for forbidden in [
                "Background.checkerboard",
                "keySheenTop",
                "keySheenBot",
                "washTop",
                "washBot",
                "keyFoot",
                "wellLip",
                "shadow_xs",
            ] {
                assert!(
                    !src.contains(forbidden),
                    "{name} must not contain glass/grain artifact `{forbidden}`"
                );
            }
            assert_eq!(
                src.matches("Background.linear_gradient").count(),
                src.matches(".color_space(\"srgb\")").count(),
                "{name} must use sRGB color_space on every Background.linear_gradient"
            );
        }

        // Layout must never dim inactive panes with a frosted 0.15 veil.
        assert!(
            !HERDR_LAYOUT_JSON.contains("\"veil\": 0.15"),
            "layouts/mixtape.json must not apply frosted pane veil 0.15"
        );
        let layout: Value = serde_json::from_str(HERDR_LAYOUT_JSON).expect("valid layout JSON");
        let main = find_layout_node(&layout, "main").expect("main node");
        let veil = main["content"]["pane"]["veil"].as_f64().unwrap_or(0.0);
        assert!(
            veil == 0.0,
            "layouts/mixtape.json pane veil must be 0, got {veil}"
        );

        // mixtape-light.json top-level background must be #FFFFFF so #FAF7F0 pane headers separate cleanly.
        let light: Value = serde_json::from_str(HERDR_LIGHT_JSON).expect("valid light theme JSON");
        assert_eq!(
            light["background"], "#FFFFFF",
            "mixtape-light.json top-level background must be #FFFFFF"
        );

        // Overlay must ground itself on t?.canvas (#F5F2EB / #0D0C10), never t?.background.
        assert!(
            overlay_main_js.contains("ground: t?.canvas ?? \"#0D0C10\"")
                && overlay_main_js.contains("ground: t?.canvas ?? \"#F5F2EB\""),
            "herdr-overlay/main.js must use t?.canvas for ground in both dark and light themes"
        );

        // Tab strip must sit seamlessly on P.ground (#F5F2EB / #0D0C10), not P.plate.
        assert!(
            HERDR_MOD_TABS_JS.contains(".bg(P.ground)"),
            "tabs.js must paint tab strip in P.ground to match canvas workspace stage"
        );

        // Keycap outer wrap owns id/click/stop_propagation so the 2px skirt is clickable
        // and never leaks clicks; face keeps its own state id for hover/active styling.
        for (name, src) in [
            ("mods/mixtape/kit.js", HERDR_MOD_KIT_JS),
            ("mods/mixtape-overlay/main.js", overlay_main_js),
        ] {
            assert!(
                src.contains("let wrap = div()\n    .id(id)")
                    && src.contains(".id(`${id}-face`)")
                    && src.contains("wrap = wrap.on_click("),
                "{name} keycap() must bind id/on_click on outer wrap and give face `${{id}}-face`"
            );
        }

        // Danger keycaps must keep red contrast when pressed (.active) on light & dark themes.
        assert!(
            HERDR_MOD_KIT_JS.contains("opts.danger ? P.dangerHover : P.keyActive"),
            "kit.js keycap() must keep dangerHover background in .active() for danger buttons"
        );
    }

    #[test]
    fn utc_millis_formatter_produces_valid_rfc3339_timestamps() {
        assert_eq!(
            format_utc_millis(Duration::ZERO),
            "1970-01-01T00:00:00.000Z"
        );
        assert_eq!(
            format_utc_millis(Duration::from_millis(1_735_689_599_999)),
            "2024-12-31T23:59:59.999Z"
        );
        // Leap day 2024-02-29T12:34:56.789Z = 1709210096.789s
        assert_eq!(
            format_utc_millis(Duration::new(1_709_210_096, 789_000_000)),
            "2024-02-29T12:34:56.789Z"
        );
    }

    fn read_json(path: &Path) -> Value {
        serde_json::from_str(&fs::read_to_string(path).unwrap()).unwrap()
    }

    #[test]
    fn herdr_detection_status_apply_modes_and_preserve_keys() {
        use std::os::unix::fs::PermissionsExt as _;

        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let env = ThemeEnv::isolated(home);

        // Undetected initially; status MUST NOT create ~/.config/herdr-app.
        let s0 = collect_status(&env);
        assert!(
            !s0.herdr_desktop.detected && !s0.herdr_desktop.installed && !s0.herdr_desktop.active
        );
        assert_eq!(s0.herdr_desktop.mode, None);
        assert!(!env.herdr_app_home.exists());

        // Detected via ~/.local/bin/herdr-app without config dir existing.
        let bin_dir = home.join(".local/bin");
        fs::create_dir_all(&bin_dir).unwrap();
        let fake_bin = bin_dir.join("herdr-app");
        fs::write(&fake_bin, "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(&fake_bin, fs::Permissions::from_mode(0o755)).unwrap();
        assert!(collect_status(&env).herdr_desktop.detected);
        assert!(!env.herdr_app_home.exists());

        // Seed unrelated settings.json keys (zoom, sounds, appearance).
        fs::create_dir_all(&env.herdr_app_home).unwrap();
        let settings = env.herdr_app_home.join("settings.json");
        fs::write(
            &settings,
            "{\n  \"zoom\": 1.1,\n  \"sounds\": { \"enabled\": true },\n  \"appearance\": \"dark\"\n}\n",
        )
        .unwrap();

        // --install-only writes all 12 managed files (2 themes + 10 Look files) and leaves
        // settings.json and shared.json untouched.
        let install_only = apply_app(
            &env,
            ThemeApp::HerdrDesktop,
            ApplyOptions {
                mode: ThemeMode::Auto,
                install_only: true,
            },
        )
        .unwrap();
        assert_eq!(install_only.files_written.len(), 12);
        assert!(!install_only.settings_updated);
        assert!(!env.herdr_app_home.join("themes/mixtape.json").exists());
        assert!(!env.herdr_app_home.join("shared.json").exists());
        let s_inst = collect_status(&env).herdr_desktop;
        assert!(s_inst.installed && !s_inst.active && s_inst.mode.is_none());

        // Seed shared.json with unrelated keys to verify preservation.
        let shared = env.herdr_app_home.join("shared.json");
        fs::write(&shared, "{\n  \"sidebar.width\": 280\n}\n").unwrap();

        // Apply auto, light, and dark modes while preserving zoom/sounds and setting
        // shared.json layout = "mixtape".
        for (mode, expect_appearance) in [
            (ThemeMode::Auto, None),
            (ThemeMode::Light, Some("light")),
            (ThemeMode::Dark, Some("dark")),
        ] {
            apply_app(
                &env,
                ThemeApp::HerdrDesktop,
                ApplyOptions {
                    mode,
                    install_only: false,
                },
            )
            .unwrap();
            let v = read_json(&settings);
            assert_eq!(v["zoom"], 1.1);
            assert_eq!(v["sounds"]["enabled"], true);
            assert_eq!(v["theme"]["light"], HERDR_LIGHT_SLUG);
            assert_eq!(v["theme"]["dark"], HERDR_DARK_SLUG);
            assert_eq!(
                v.get("appearance").and_then(Value::as_str),
                expect_appearance
            );
            let sv = read_json(&shared);
            assert_eq!(sv["layout"], HERDR_LAYOUT_NAME);
            assert_eq!(sv["sidebar.width"], 280);
            let s = collect_status(&env).herdr_desktop;
            assert!(s.installed && s.active);
            assert_eq!(s.mode.as_deref(), Some(mode.as_str()));
        }

        // Switching shared.json layout to "main" must honestly report active = false.
        fs::write(&shared, "{\n  \"layout\": \"main\"\n}\n").unwrap();
        let s_other_layout = collect_status(&env).herdr_desktop;
        assert!(s_other_layout.installed);
        assert!(!s_other_layout.active);
        assert_eq!(s_other_layout.mode, None);

        // Removing layouts/mixtape.json (like v1 flat themes) reports installed = false, active = false.
        fs::write(&shared, "{\n  \"layout\": \"mixtape\"\n}\n").unwrap();
        fs::remove_file(env.herdr_app_home.join("layouts/mixtape.json")).unwrap();
        let s_v1 = collect_status(&env).herdr_desktop;
        assert!(!s_v1.installed);
        assert!(!s_v1.active);
        assert_eq!(s_v1.mode, None);
    }

    #[test]
    fn herdr_remove_clears_mixtape_only_and_keeps_custom_themes() {
        let tmp = tempfile::tempdir().unwrap();
        let env = ThemeEnv::isolated(tmp.path());
        fs::create_dir_all(&env.herdr_app_home).unwrap();
        let settings = env.herdr_app_home.join("settings.json");
        let shared = env.herdr_app_home.join("shared.json");
        fs::write(
            &settings,
            "{\n  \"zoom\": 1.1,\n  \"layouts\": {\n    \"main\": { \"pane_gaps\": \"4\" },\n    \"mixtape\": { \"brand_trim\": false }\n  }\n}\n",
        )
        .unwrap();
        fs::write(&shared, "{\n  \"sidebar.width\": 296\n}\n").unwrap();

        apply_app(&env, ThemeApp::HerdrDesktop, ApplyOptions::default()).unwrap();
        assert_eq!(read_json(&shared)["layout"], HERDR_LAYOUT_NAME);

        // Simulate runtime layout state files (including a legacy Mixtape theme saved in
        // layouts/.state/main.json) and an unrelated custom theme.
        let layout_state = env.herdr_app_home.join("layouts/.state/mixtape.json");
        fs::create_dir_all(layout_state.parent().unwrap()).unwrap();
        fs::write(&layout_state, "{}\n").unwrap();
        let main_state = env.herdr_app_home.join("layouts/.state/main.json");
        fs::write(
            &main_state,
            "{\n  \"theme\": { \"light\": \"mixtape-light\", \"dark\": \"mixtape-dark\" },\n  \"file\": { \"id\": \"root\" }\n}\n",
        )
        .unwrap();
        let custom = env.herdr_app_home.join("themes/other.json");
        fs::write(&custom, "{}\n").unwrap();

        let rem = remove_app(&env, ThemeApp::HerdrDesktop).unwrap();
        assert_eq!(rem.files_removed.len(), 13);
        assert!(rem.settings_updated);
        assert!(custom.is_file());
        assert!(!layout_state.exists());
        let main_state_after = read_json(&main_state);
        assert!(main_state_after.get("theme").is_none());
        assert_eq!(main_state_after["file"]["id"], "root");
        assert!(!env.herdr_app_home.join("layouts/mixtape.json").exists());
        assert!(
            !env.herdr_app_home.join("mods/mixtape").exists(),
            "empty mods/mixtape dir must be removed"
        );
        let shared_after = read_json(&shared);
        assert_eq!(shared_after["layout"], HERDR_DEFAULT_LAYOUT_NAME);
        assert_eq!(shared_after["sidebar.width"], 296);
        let v_after = read_json(&settings);
        assert!(v_after.get("theme").is_none());
        assert_eq!(v_after["zoom"], 1.1);
        assert!(v_after["layouts"].get("mixtape").is_none());
        assert_eq!(v_after["layouts"]["main"]["pane_gaps"], "4");
        let status_after = collect_status(&env).herdr_desktop;
        assert!(!status_after.installed && !status_after.active && status_after.mode.is_none());

        // Non-Mixtape theme & layout in settings.json / shared.json stay untouched by remove.
        fs::write(
            &settings,
            "{\n  \"theme\": { \"light\": \"catppuccin-latte\", \"dark\": \"catppuccin-mocha\" }\n}\n",
        )
        .unwrap();
        fs::write(&shared, "{\n  \"layout\": \"terminals\"\n}\n").unwrap();
        let rem2 = remove_app(&env, ThemeApp::HerdrDesktop).unwrap();
        assert!(!rem2.settings_updated);
        assert_eq!(read_json(&settings)["theme"]["dark"], "catppuccin-mocha");
        assert_eq!(read_json(&shared)["layout"], "terminals");

        // Clearing ONLY a legacy Mixtape theme from layouts/.state/main.json still reports
        // settings_updated = true while preserving unrelated state keys.
        fs::write(
            &main_state,
            "{\n  \"theme\": \"mixtape-dark\",\n  \"file\": { \"id\": \"root\" }\n}\n",
        )
        .unwrap();
        let rem3 = remove_app(&env, ThemeApp::HerdrDesktop).unwrap();
        assert_eq!(rem3.files_removed, Vec::<PathBuf>::new());
        assert!(rem3.settings_updated);
        let main_state_rem3 = read_json(&main_state);
        assert!(main_state_rem3.get("theme").is_none());
        assert_eq!(main_state_rem3["file"]["id"], "root");
    }

    #[test]
    fn herdr_look_title_and_remove_cleans_herdr_generated_mod_typings() {
        use std::os::unix::fs::symlink;

        let layout: Value = serde_json::from_str(HERDR_LAYOUT_JSON).expect("valid layout JSON");
        assert_eq!(layout["title"], "Mixtape");

        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let env = ThemeEnv::isolated(home);
        let mod_dir = env.herdr_app_home.join("mods/mixtape");
        let gpui_dts = mod_dir.join("gpui-kit.d.ts");
        let jsconfig = mod_dir.join("jsconfig.json");

        // Auto-generated Herdr 0.1.21 mod typing files and mods/mixtape/ dir are removed.
        apply_app(&env, ThemeApp::HerdrDesktop, ApplyOptions::default()).unwrap();
        fs::write(&gpui_dts, "// generated\n").unwrap();
        fs::write(&jsconfig, "{}\n").unwrap();

        let rem = remove_app(&env, ThemeApp::HerdrDesktop).unwrap();
        assert!(rem.files_removed.contains(&gpui_dts));
        assert!(rem.files_removed.contains(&jsconfig));
        assert!(!gpui_dts.exists() && !jsconfig.exists());
        assert!(
            !mod_dir.exists(),
            "mods/mixtape/ must be removed once Herdr-generated typing files are cleaned"
        );

        // Symlinked gpui-kit.d.ts or jsconfig.json must be refused before deleting anything.
        let outside = home.join("outside.txt");
        fs::write(&outside, "keep\n").unwrap();
        for name in ["gpui-kit.d.ts", "jsconfig.json"] {
            apply_app(&env, ThemeApp::HerdrDesktop, ApplyOptions::default()).unwrap();
            let link = mod_dir.join(name);
            symlink(&outside, &link).unwrap();
            let err = remove_app(&env, ThemeApp::HerdrDesktop).unwrap_err();
            assert!(err.contains("symlink"), "{name} remove: {err}");
            assert!(
                outside.is_file(),
                "{name} symlink target must remain untouched"
            );
            assert!(
                mod_dir.join("mod.json").is_file(),
                "{name} pre-flight refusal must not remove managed files"
            );
            fs::remove_file(&link).unwrap();
        }

        // Unknown user files in mods/mixtape/ stay untouched (keeping the non-empty directory).
        let user_note = mod_dir.join("notes.txt");
        fs::write(&gpui_dts, "// generated\n").unwrap();
        fs::write(&jsconfig, "{}\n").unwrap();
        fs::write(&user_note, "my note\n").unwrap();
        let rem2 = remove_app(&env, ThemeApp::HerdrDesktop).unwrap();
        assert!(rem2.files_removed.contains(&gpui_dts));
        assert!(rem2.files_removed.contains(&jsconfig));
        assert!(!gpui_dts.exists() && !jsconfig.exists());
        assert!(!mod_dir.join("mod.json").exists());
        assert_eq!(fs::read_to_string(&user_note).unwrap(), "my note\n");
        assert!(mod_dir.is_dir());
    }

    #[test]
    fn herdr_detection_also_checks_local_share_and_macos_app_paths() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let mut env = ThemeEnv::isolated(home);
        assert!(!collect_status(&env).herdr_desktop.detected);

        let share = home.join(".local/share/herdr-app");
        fs::create_dir_all(&share).unwrap();
        assert!(collect_status(&env).herdr_desktop.detected);
        fs::remove_dir_all(&share).unwrap();
        assert!(!collect_status(&env).herdr_desktop.detected);

        let fake_bundle = home.join("Applications/Herdr.app");
        env.macos_app_paths.push(fake_bundle.clone());
        fs::create_dir_all(&fake_bundle).unwrap();
        assert!(collect_status(&env).herdr_desktop.detected);
    }

    #[test]
    fn t3_apply_modes_timestamps_legacy_cleanup_and_remove() {
        use std::os::unix::fs::symlink;

        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let env = ThemeEnv::isolated(home);
        assert!(!collect_status(&env).t3.detected && !env.t3_home.exists());

        // Seed ~/.t3/userdata with legacy split Mixtape symlink + staging file + settings.json.
        let userdata = env.t3_userdata();
        let themes_dir = userdata.join("themes");
        fs::create_dir_all(&themes_dir).unwrap();
        let legacy_src = home.join(".local/share/mixtape/builtin-t3-themes/mixtape-dark.json");
        fs::create_dir_all(legacy_src.parent().unwrap()).unwrap();
        fs::write(&legacy_src, "{}").unwrap();
        symlink(&legacy_src, themes_dir.join("mixtape-dark.json")).unwrap();
        // Also seed a user-customized mixtape-light.json — must NEVER be deleted!
        let user_custom_light = "{\"name\":\"My Custom Light\"}\n";
        fs::write(themes_dir.join("mixtape-light.json"), user_custom_light).unwrap();

        let settings = userdata.join("settings.json");
        fs::write(
            &settings,
            "{\n  \"favorites\": [\"/tmp/a\"],\n  \"mcpServers\": { \"demo\": { \"enabled\": true } }\n}\n",
        )
        .unwrap();

        // Symlink / missing mixtape.json does NOT count as installed.
        let s_pre = collect_status(&env).t3;
        assert!(s_pre.detected && !s_pre.installed);

        // Apply auto, light, and dark modes: ONLY mixtape.json is written, `defaultTheme` is
        // always `"mixtape"`, `defaultAppearance` switches system/light/dark, legacy symlink
        // and staging file are removed, and user-customized mixtape-light.json is untouched.
        let mut prev_ts = String::new();
        for (mode, want_appearance) in [
            (ThemeMode::Auto, "system"),
            (ThemeMode::Light, "light"),
            (ThemeMode::Dark, "dark"),
        ] {
            let out = apply_app(
                &env,
                ThemeApp::T3,
                ApplyOptions {
                    mode,
                    install_only: false,
                },
            )
            .unwrap();
            assert_eq!(out.files_written.len(), 1);
            assert_eq!(out.files_written[0], themes_dir.join("mixtape.json"));
            assert!(out.settings_updated);
            let v = read_json(&settings);
            assert_eq!(v["defaultTheme"], "mixtape");
            assert_eq!(v["defaultAppearance"], want_appearance);
            assert_eq!(v["mcpServers"]["demo"]["enabled"], true);
            assert_eq!(v["favorites"][0], "/tmp/a");
            let ts = v["defaultThemeSetAt"].as_str().unwrap().to_owned();
            assert_eq!(v["defaultAppearanceSetAt"].as_str(), Some(ts.as_str()));
            assert!(ts.ends_with('Z') && ts.len() == 24, "bad timestamp {ts}");
            assert_ne!(ts, prev_ts, "timestamps must refresh on re-apply");
            prev_ts = ts;
            let st = collect_status(&env).t3;
            assert!(st.installed && st.active && st.mode.as_deref() == Some(mode.as_str()));
        }
        let m = fs::symlink_metadata(themes_dir.join("mixtape.json")).unwrap();
        assert!(m.is_file() && !m.file_type().is_symlink());
        assert!(
            fs::symlink_metadata(themes_dir.join("mixtape-dark.json")).is_err(),
            "legacy managed symlink mixtape-dark.json must be removed"
        );
        assert!(
            !legacy_src.exists(),
            "stale legacy staging file mixtape-dark.json must be removed"
        );
        assert_eq!(
            fs::read_to_string(themes_dir.join("mixtape-light.json")).unwrap(),
            user_custom_light,
            "user-customized mixtape-light.json must never be deleted"
        );

        // Remove deletes mixtape.json and clears Mixtape keys while preserving mcpServers
        // and user-customized files.
        let custom = themes_dir.join("hand-made.json");
        fs::write(&custom, "{}\n").unwrap();
        let rem = remove_app(&env, ThemeApp::T3).unwrap();
        assert_eq!(rem.files_removed, vec![themes_dir.join("mixtape.json")]);
        assert!(rem.settings_updated && custom.is_file());
        assert_eq!(
            fs::read_to_string(themes_dir.join("mixtape-light.json")).unwrap(),
            user_custom_light
        );
        let v4 = read_json(&settings);
        assert!(v4.get("defaultTheme").is_none() && v4.get("defaultAppearance").is_none());
        assert!(
            v4.get("defaultThemeSetAt").is_none() && v4.get("defaultAppearanceSetAt").is_none()
        );
        assert_eq!(v4["mcpServers"]["demo"]["enabled"], true);

        // Legacy defaultTheme ("mixtape-dark") in settings.json is also cleared by remove.
        fs::write(
            &settings,
            "{\n  \"defaultTheme\": \"mixtape-dark\",\n  \"defaultAppearance\": \"dark\"\n}\n",
        )
        .unwrap();
        assert!(remove_app(&env, ThemeApp::T3).unwrap().settings_updated);
        assert!(read_json(&settings).get("defaultTheme").is_none());

        // Non-Mixtape theme in settings.json stays untouched by remove.
        fs::write(
            &settings,
            "{\n  \"defaultTheme\": \"catppuccin\",\n  \"defaultAppearance\": \"dark\"\n}\n",
        )
        .unwrap();
        assert!(!remove_app(&env, ThemeApp::T3).unwrap().settings_updated);
        assert_eq!(read_json(&settings)["defaultTheme"], "catppuccin");
    }

    #[test]
    fn t3_apply_backs_up_custom_mixtape_json_without_clobbering_and_clears_stale_problem() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let env = ThemeEnv::isolated(home);
        let paths = Paths::new(home);
        let themes_dir = env.t3_userdata().join("themes");
        fs::create_dir_all(&themes_dir).unwrap();

        // Seed a user-customized mixtape.json (not tracked in t3-themes.json) and a stale
        // Attention warning in last-update.json alongside an unrelated problem.
        let custom_v1 = b"{\"name\":\"My Custom Mixtape v1\"}\n";
        fs::write(themes_dir.join("mixtape.json"), custom_v1).unwrap();
        LastUpdate {
            number: 12,
            at: 1_764_900_000,
            summary: vec!["Applied update 12.".into()],
            lines: vec![],
            problems: vec![
                "~/.t3/userdata/themes/mixtape.json is your own file, so Mixtape didn't overwrite it; remove it or run `mxtp themes apply t3` to replace it".into(),
                "can't write ~/.codex/config.toml: permission denied".into(),
            ],
        }
        .save(&paths.last_update)
        .unwrap();

        apply_app(&env, ThemeApp::T3, ApplyOptions::default()).unwrap();

        // Built-in theme is installed and backup of custom_v1 exists under replaced/<date>/...
        assert_eq!(
            fs::read(themes_dir.join("mixtape.json")).unwrap(),
            builtin_t3::DUAL_JSON.as_bytes()
        );
        let day_dir = fs::read_dir(&paths.replaced)
            .unwrap()
            .next()
            .unwrap()
            .unwrap()
            .path();
        let backup1 = day_dir.join(".t3/userdata/themes/mixtape.json");
        assert_eq!(fs::read(&backup1).unwrap(), custom_v1);
        assert_eq!(
            fs::symlink_metadata(&backup1).unwrap().permissions().mode() & 0o777,
            0o600
        );

        // Stale mixtape.json problem is cleared while unrelated problem stays intact.
        let loaded = LastUpdate::load(&paths.last_update).unwrap();
        assert_eq!(
            loaded.problems,
            vec!["can't write ~/.codex/config.toml: permission denied"]
        );

        // A second custom edit replaced on the same day gets a `.1` suffix (never clobbers backup1).
        let custom_v2 = b"{\"name\":\"My Custom Mixtape v2\"}\n";
        fs::write(themes_dir.join("mixtape.json"), custom_v2).unwrap();
        apply_app(&env, ThemeApp::T3, ApplyOptions::default()).unwrap();
        let backup2 = day_dir.join(".t3/userdata/themes/mixtape.json.1");
        assert_eq!(fs::read(&backup1).unwrap(), custom_v1);
        assert_eq!(fs::read(&backup2).unwrap(), custom_v2);
    }

    #[test]
    fn symlinks_are_refused_for_both_apps() {
        use std::os::unix::fs::symlink;

        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let env = ThemeEnv::isolated(home);
        let outside = home.join("outside.json");
        let outside_dir = home.join("outside-dir");
        fs::write(&outside, "{}\n").unwrap();
        fs::create_dir_all(&outside_dir).unwrap();
        fs::create_dir_all(&env.herdr_app_home).unwrap();

        let assert_symlink_refused =
            |link: &Path, target: &Path, app: ThemeApp, check_rem: bool| {
                if let Some(parent) = link.parent() {
                    fs::create_dir_all(parent).unwrap();
                }
                symlink(target, link).unwrap();
                let err = apply_app(&env, app, ApplyOptions::default()).unwrap_err();
                assert!(err.contains("symlink"), "{} apply: {err}", link.display());
                if check_rem {
                    let err = remove_app(&env, app).unwrap_err();
                    assert!(err.contains("symlink"), "{} remove: {err}", link.display());
                }
                fs::remove_file(link).unwrap();
            };

        for (rel, target, check_rem) in [
            ("settings.json", &outside, false),
            ("themes", &outside_dir, false),
            ("layouts", &outside_dir, true),
            ("mods", &outside_dir, true),
            ("mods/mixtape", &outside_dir, true),
            ("shared.json", &outside, true),
        ] {
            assert_symlink_refused(
                &env.herdr_app_home.join(rel),
                target,
                ThemeApp::HerdrDesktop,
                check_rem,
            );
        }
        fs::create_dir_all(env.herdr_app_home.join("layouts")).unwrap();
        let state_link = env.herdr_app_home.join("layouts/.state");
        symlink(&outside_dir, &state_link).unwrap();
        let err = remove_app(&env, ThemeApp::HerdrDesktop).unwrap_err();
        assert!(err.contains("symlink"), "layouts/.state remove: {err}");
        fs::remove_file(&state_link).unwrap();

        let userdata = env.t3_userdata();
        fs::create_dir_all(userdata.join("themes")).unwrap();
        for rel in ["settings.json", "themes/mixtape.json"] {
            assert_symlink_refused(&userdata.join(rel), &outside, ThemeApp::T3, false);
        }
    }

    #[test]
    fn t3_status_not_active_when_theme_missing_or_symlinked() {
        use std::os::unix::fs::symlink;

        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let env = ThemeEnv::isolated(home);
        let userdata = env.t3_userdata();
        let themes_dir = userdata.join("themes");
        fs::create_dir_all(&themes_dir).unwrap();
        fs::write(
            userdata.join("settings.json"),
            "{\n  \"defaultTheme\": \"mixtape\",\n  \"defaultAppearance\": \"dark\"\n}\n",
        )
        .unwrap();

        let missing = collect_status(&env).t3;
        assert!(missing.detected);
        assert!(!missing.installed);
        assert!(!missing.active);
        assert!(missing.mode.is_none());

        let target = home.join("other-theme.json");
        fs::write(&target, builtin_t3::DUAL_JSON).unwrap();
        symlink(&target, themes_dir.join("mixtape.json")).unwrap();

        let symlinked = collect_status(&env).t3;
        assert!(symlinked.detected);
        assert!(!symlinked.installed);
        assert!(!symlinked.active);
        assert!(symlinked.mode.is_none());
    }
}
