//! The Tauri side: the window's commands, the tray icon and its menu, and closing the
//! window to the tray. Every command that runs something runs off the main thread.

use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use serde::Serialize;
use tauri::image::Image;
use tauri::menu::{Menu, MenuItem, PredefinedMenuItem};
use tauri::tray::TrayIconBuilder;
use tauri::webview::{Color, WebviewBuilder};
use tauri::{
    AppHandle, Emitter, LogicalPosition, LogicalSize, Manager, RunEvent, State, Theme, Webview,
    WebviewUrl, Window, WindowBuilder, WindowEvent, Wry,
};
use zeroize::Zeroizing;

use crate::pairing::{self, PairInput};
use crate::passkey::{
    CreateOptions, CreateResponse, GetOptions, GetResponse, IpcErrorPayload, PasskeyError,
    PasskeyStatus, PasskeyStore, PinPromptRequest,
};
use crate::passkey_prompt::{self, TauriPinProvider};
use crate::process::{self, RunOutput};
use crate::setup::{self, HubInitRequest, HubInitResult, HubSetup};
use crate::status::{self, Files, LinuxPasskeyHelperStatus, PairingSnapshot, Status, TraySummary};
use crate::updater::{self, UpdateState, UpdateStatus, UpdaterManager};
use crate::{agents, control_socket, install, services};
use crate::{browser, hub_window};

/// Single OS window hosting `"hub"` (paired app, including native `/_desktop/this-machine`)
/// or `"main"` (unpaired onboarding / offline fallback).
pub const SHELL_LABEL: &str = "shell";
/// Local unpaired onboarding and offline fallback child webview inside [`SHELL_LABEL`].
pub const MAIN_LABEL: &str = "main";
/// Default logical window dimensions for the unified Mixtape Desktop app.
const DEFAULT_WIDTH: f64 = 1100.0;
const DEFAULT_HEIGHT: f64 = 760.0;
const MIN_WIDTH: f64 = 640.0;
const MIN_HEIGHT: f64 = 520.0;

/// Exact Tactile Studio canvas ground colors (`--ground` in `mixtape.css` & `desktop/ui/app.css`).
pub const LIGHT_GROUND: Color = Color(0xF5, 0xF2, 0xEB, 255);
pub const DARK_GROUND: Color = Color(0x0D, 0x0C, 0x10, 255);

/// Resolves the Tactile Studio canvas background color for webviews and shell backing.
#[must_use]
pub const fn resolve_ground_color(system_theme: Option<Theme>) -> Color {
    match system_theme {
        Some(Theme::Dark) => DARK_GROUND,
        _ => LIGHT_GROUND,
    }
}

/// Converts a child webview's `bounds()` rect into logical `(width, height)` using `scale_factor`.
#[must_use]
pub fn room_logical_size_from_bounds(bounds: tauri::Rect, scale_factor: f64) -> Option<(f64, f64)> {
    if !scale_factor.is_finite() || scale_factor <= 0.0 {
        return None;
    }
    let logical = bounds.size.to_logical::<f64>(scale_factor);
    (logical.width.is_finite()
        && logical.height.is_finite()
        && logical.width > 1.0
        && logical.height > 1.0)
        .then_some((logical.width, logical.height))
}

/// How long each mxtp command may take.
const PAIR_LIMIT: Duration = Duration::from_secs(60);
const RUN_LIMIT: Duration = Duration::from_secs(300);
const STATUS_LIMIT: Duration = Duration::from_secs(120);
/// How often the tray rereads mxtp's files (a few small reads, no processes).
const TRAY_POLL: Duration = Duration::from_secs(15);
/// Initial delay before the quiet background desktop update check runs after startup.
const UPDATE_INITIAL_DELAY: Duration = Duration::from_secs(10);
/// Interval between periodic quiet background desktop update checks (6 hours).
const UPDATE_POLL_INTERVAL: Duration = Duration::from_hours(6);
/// Event emitted to `"main"` whenever desktop updater status changes.
const UPDATE_STATUS_CHANGED: &str = "update-status-changed";
/// How often the post-passkey local Hub watcher checks `<state_dir>/passkeys.json`.
const LOCAL_HUB_WATCH_POLL: Duration = Duration::from_millis(1500);
/// Maximum lifetime of a post-passkey local Hub watcher thread.
const LOCAL_HUB_WATCH_MAX: Duration = Duration::from_mins(30);
/// Grace period to wait for `SignInSync` (`delegation.json`) before refreshing `"hub"`.
const POST_PAIR_DELEGATION_GRACE: Duration = Duration::from_secs(10);
/// Upper bound to wait for an in-flight passkey ceremony or PIN modal before refreshing `"hub"`.
const POST_PAIR_PROMPT_MAX_WAIT: Duration = Duration::from_secs(120);
/// Post-ceremony window to wait for `passkey.js` to finish `POST /signin/finish` and write
/// `delegation.json` after `PasskeyCeremonyGuard` drops.
const POST_CEREMONY_DELEGATION_WAIT: Duration = Duration::from_secs(8);
/// Settle delay after `delegation.json` appears or a ceremony completes so session cookies
/// and redirects commit cleanly before `"hub"` refreshes its `User-Agent`.
const POST_CEREMONY_SETTLE: Duration = Duration::from_millis(1500);
/// Poll interval during grace and ceremony waits.
const POST_PAIR_POLL_INTERVAL: Duration = Duration::from_millis(500);
/// Poll interval during the post-ceremony `delegation.json` wait.
const POST_CEREMONY_POLL_INTERVAL: Duration = Duration::from_millis(250);
/// Maximum transient local-hub auto-pair retries before the watcher stops.
const LOCAL_HUB_WATCH_MAX_ATTEMPTS: usize = 3;
/// The event the window listens for to fetch the status again.
const STATUS_CHANGED: &str = "status-changed";

/// RAII guard that resets an [`AtomicBool`] flag to `false` on any exit path.
struct AtomicFlagGuard<'a>(&'a AtomicBool);

impl Drop for AtomicFlagGuard<'_> {
    fn drop(&mut self) {
        self.0.store(false, Ordering::SeqCst);
    }
}

/// RAII guard that tracks an active native passkey ceremony so background watchers never
/// recreate `"hub"` while a Touch ID / Polkit / PIN prompt is open.
struct PasskeyCeremonyGuard(Arc<Shared>);

impl Drop for PasskeyCeremonyGuard {
    fn drop(&mut self) {
        self.0.passkey_ceremonies.fetch_sub(1, Ordering::SeqCst);
    }
}

/// Pure startup / reopen / navigation decision for what Mixtape Desktop should display.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum StartupPlan {
    /// Machine is paired (`client.toml` has a valid hub URL); open the paired hub directly.
    Paired {
        origin: String,
        client_id: Option<String>,
    },
    /// Machine is unpaired, but a local Hub exists and already has at least one enrolled
    /// owner passkey: ensure the service is running, auto-pair, and open the local Hub.
    UnpairedLocalHubReadyToPair(setup::LocalHubInfo),
    /// Machine is unpaired and a local Hub exists with no passkey enrolled yet: ensure the
    /// service is running, mint a fresh `/setup/<hex>` link, open it, and watch for passkey.
    UnpairedLocalHubNeedsPasskey(setup::LocalHubInfo),
    /// Machine is neither paired nor hosting a local Hub: show local onboarding (`"main"`).
    UnpairedNoHub,
}

/// Decides what Mixtape Desktop should open on startup, dock reopen, tray click, or hub
/// navigation without performing any I/O.
#[must_use]
pub fn plan_startup_state(
    paired_origin: Option<String>,
    paired_client_id: Option<String>,
    local_hub: Option<setup::LocalHubInfo>,
    local_hub_has_passkey: bool,
) -> StartupPlan {
    if let Some(origin) = paired_origin {
        return StartupPlan::Paired {
            origin,
            client_id: paired_client_id,
        };
    }
    match local_hub {
        Some(info) if local_hub_has_passkey => StartupPlan::UnpairedLocalHubReadyToPair(info),
        Some(info) => StartupPlan::UnpairedLocalHubNeedsPasskey(info),
        None => StartupPlan::UnpairedNoHub,
    }
}

#[derive(Clone, Debug)]
enum HubTarget {
    Default,
    ThisMachine { section: Option<&'static str> },
    Path(String),
}

/// What every command shares.
#[derive(Debug)]
pub struct Shared {
    home: PathBuf,
    files: Files,
    syncing: AtomicBool,
    local_hub_watcher_active: AtomicBool,
    local_hub_heal_active: AtomicBool,
    local_hub_refresh_active: AtomicBool,
    local_hub_pairing: AtomicBool,
    passkey_ceremonies: AtomicUsize,
    passkeys: Mutex<Option<Arc<PasskeyStore>>>,
    pending_pair: Mutex<Option<PairInput>>,
    /// Origin opened for local Hub passkey setup before this machine is paired.
    local_setup_origin: Mutex<Option<String>>,
}

impl Shared {
    fn new(home: PathBuf, pending_pair: Option<PairInput>) -> Self {
        Self {
            files: Files::new(&home),
            home,
            syncing: AtomicBool::new(false),
            local_hub_watcher_active: AtomicBool::new(false),
            local_hub_heal_active: AtomicBool::new(false),
            local_hub_refresh_active: AtomicBool::new(false),
            local_hub_pairing: AtomicBool::new(false),
            passkey_ceremonies: AtomicUsize::new(0),
            passkeys: Mutex::new(None),
            pending_pair: Mutex::new(pending_pair),
            local_setup_origin: Mutex::new(None),
        }
    }

    fn local_hub_url(&self) -> Option<String> {
        setup::local_hub_info(&self.home).map(|info| info.origin)
    }

    fn is_passkey_busy(&self) -> bool {
        self.passkey_ceremonies.load(Ordering::SeqCst) > 0 || passkey_prompt::is_active()
    }

    fn startup_plan(&self) -> StartupPlan {
        let snap = self.pairing_snapshot();
        let paired_origin = snap.hub_url();
        let paired_client_id = snap.client_id().map(str::to_owned);
        let local_hub = if paired_origin.is_none() {
            setup::local_hub_info(&self.home)
        } else {
            None
        };
        let has_passkey = local_hub
            .as_ref()
            .is_some_and(|info| setup::local_hub_has_passkey(&info.state_root, &info.state_dir));
        plan_startup_state(paired_origin, paired_client_id, local_hub, has_passkey)
    }

    fn local_setup_origin(&self) -> Option<String> {
        self.local_setup_origin
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }

    fn set_local_setup_origin(&self, origin: Option<String>) {
        *self
            .local_setup_origin
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = origin;
    }

    fn passkey_store(&self) -> Result<Arc<PasskeyStore>, PasskeyError> {
        let mut slot = self
            .passkeys
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(ref existing) = *slot {
            return Ok(Arc::clone(existing));
        }
        let store = Arc::new(PasskeyStore::open_default()?);
        *slot = Some(Arc::clone(&store));
        Ok(store)
    }

    fn pairing_snapshot(&self) -> PairingSnapshot {
        PairingSnapshot::read(&self.files)
    }

    fn mxtp(&self) -> Option<PathBuf> {
        process::find_tool(&self.home, "mxtp")
    }

    fn tray_summary(&self, syncing: bool) -> TraySummary {
        if let Some(bin) = self.mxtp()
            && let Some(machine) = status::query_mxtp(&bin)
        {
            return TraySummary::from_machine(&machine, syncing);
        }
        self.pairing_snapshot().tray_summary(syncing)
    }

    fn status(&self) -> Status {
        let syncing = self.syncing.load(Ordering::SeqCst);
        let mxtp = self.mxtp();
        let services = services::check(&self.home);
        let linux_passkey_helper = {
            let installed = crate::linux_helper::is_helper_installed();
            let can_install = crate::linux_helper::can_install_linux_helper();
            (installed || can_install).then_some(LinuxPasskeyHelperStatus {
                installed,
                can_install,
            })
        };
        let herdr_overlay = mxtp
            .as_ref()
            .and_then(|bin| status::query_herdr_overlay(bin));
        if let Some(ref bin) = mxtp
            && let Some(machine) = status::query_mxtp(bin)
        {
            return Status::from_machine(machine, true, syncing, services, linux_passkey_helper)
                .with_herdr_overlay(herdr_overlay);
        }
        let snap = self.pairing_snapshot();
        let version = mxtp.as_ref().and_then(|m| {
            process::run_stdout(m, &["--version"], Duration::from_secs(5))
                .map(|s| s.trim().to_owned())
        });
        snap.fallback_status(
            syncing,
            agents::detect(&self.home),
            version,
            mxtp.is_some(),
            services,
            linux_passkey_helper,
        )
        .with_herdr_overlay(herdr_overlay)
    }

    /// Runs mxtp with the token blanked out of what it prints.
    fn run_mxtp(&self, args: &[&str], limit: Duration) -> RunOutput {
        let Some(bin) = self.mxtp() else {
            return RunOutput::failed(
                "mxtp isn't installed for this login. Run the hub's install command in a terminal first.",
            );
        };
        let snap = self.pairing_snapshot();
        let token = snap.token().unwrap_or_default().to_owned();
        let out = process::run(&bin, args, limit, &[&token]);
        // Pairing writes a new token; blank that one too.
        let after = self.pairing_snapshot();
        match after.token() {
            Some(t) if t != token => RunOutput {
                text: process::clean(&out.text, &[t]),
                ..out
            },
            _ => out,
        }
    }
}

type Handles = Arc<Shared>;

const TRAY_ID_STATUS: &str = "status";
const TRAY_ID_OPEN: &str = "open";
const TRAY_ID_HOME: &str = "home";
const TRAY_ID_RELOAD: &str = "reload";
const TRAY_ID_MACHINE: &str = "machine";
const TRAY_ID_HUB: &str = "hub";
const TRAY_ID_SYNC: &str = "sync";
const TRAY_ID_UPDATES: &str = "updates";
const TRAY_ID_QUIT: &str = "quit";

/// Pure tray menu label for the Desktop self-updater item.
#[must_use]
pub(crate) fn tray_update_label(status: &UpdateStatus) -> String {
    match status.state {
        UpdateState::ReadyToRestart => match status.latest_version.as_deref() {
            Some(v) if !v.trim().is_empty() => {
                format!(
                    "Restart to update (v{})",
                    updater::normalize_version_display(v)
                )
            }
            _ => "Restart to update".to_owned(),
        },
        UpdateState::Available => match status.latest_version.as_deref() {
            Some(v) if !v.trim().is_empty() => {
                format!(
                    "Update available (v{})",
                    updater::normalize_version_display(v)
                )
            }
            _ => "Update available".to_owned(),
        },
        UpdateState::Checking => "Checking for updates…".to_owned(),
        UpdateState::Downloading => "Downloading update…".to_owned(),
        UpdateState::Installing => "Installing update…".to_owned(),
        UpdateState::Idle
        | UpdateState::UpToDate
        | UpdateState::Unsupported
        | UpdateState::Error => "Check for updates…".to_owned(),
    }
}

/// Pure enabled/label state for the dynamic tray menu items.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) struct TrayMenuState {
    pub hub_actions_enabled: bool,
    pub hub_browser_enabled: bool,
    pub sync_enabled: bool,
    pub sync_label: &'static str,
}

impl TrayMenuState {
    #[must_use]
    pub const fn home_enabled(self) -> bool {
        self.hub_actions_enabled
    }

    #[must_use]
    pub const fn reload_enabled(self) -> bool {
        self.hub_actions_enabled
    }
}

/// Computes the dynamic tray item states from pairing and sync flags without any I/O.
#[must_use]
pub(crate) const fn compute_tray_menu_state(
    paired: bool,
    has_hub_origin: bool,
    syncing: bool,
) -> TrayMenuState {
    TrayMenuState {
        hub_actions_enabled: paired,
        hub_browser_enabled: has_hub_origin,
        sync_enabled: paired && !syncing,
        sync_label: if syncing { "Syncing…" } else { "Sync now" },
    }
}

/// Pure routing decision for `open <path>` from startup argv or the single-instance control socket.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum OpenPathAction<'a> {
    ThisMachine,
    ShowOrRecoverDefault,
    NavigatePath(&'a str),
}

/// Decides how [`open_hub_path_or_default`] should route a validated relative hub `path`.
#[must_use]
pub(crate) fn plan_open_hub_path(path: &str) -> OpenPathAction<'_> {
    if path == hub_window::THIS_MACHINE_PATH {
        OpenPathAction::ThisMachine
    } else if path == "/" {
        OpenPathAction::ShowOrRecoverDefault
    } else {
        OpenPathAction::NavigatePath(path)
    }
}

/// The tray menu items whose text or state changes.
struct TrayItems {
    status: MenuItem<Wry>,
    home: MenuItem<Wry>,
    reload: MenuItem<Wry>,
    hub: MenuItem<Wry>,
    sync: MenuItem<Wry>,
    updates: MenuItem<Wry>,
    last: Mutex<String>,
}

/// Pairing's zero-terminal steps, for the window.
#[derive(Clone, Debug, Serialize)]
pub struct PairResult {
    pub installed: Option<RunOutput>,
    pub pair: RunOutput,
    pub first_run: Option<RunOutput>,
    pub background_sync: Option<RunOutput>,
}

/// Live progress update emitted to `"main"` during zero-terminal pair or Hub setup.
#[derive(Clone, Debug, Serialize)]
struct StepEvent<'a> {
    step: &'a str,
    state: &'a str,
}

fn emit_step(app: &AppHandle, event: &str, step: &str, state: &str) {
    let _ = app.emit_to(MAIN_LABEL, event, StepEvent { step, state });
}

fn verify_main_only_ipc(webview: &Webview) -> Result<(), String> {
    if webview.label() == MAIN_LABEL {
        Ok(())
    } else {
        Err("This command is restricted to the local onboarding window.".to_owned())
    }
}

#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands commands owned values.
fn take_pending_pair(
    webview: Webview,
    shared: State<'_, Handles>,
) -> Result<Option<PairInput>, String> {
    verify_main_only_ipc(&webview)?;
    Ok(shared
        .pending_pair
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .take())
}

async fn blocking<T: Send + 'static>(f: impl FnOnce() -> T + Send + 'static) -> Result<T, String> {
    tauri::async_runtime::spawn_blocking(f)
        .await
        .map_err(|e| e.to_string())
}

#[tauri::command]
async fn get_status(webview: Webview, shared: State<'_, Handles>) -> Result<Status, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let s = Arc::clone(&shared);
    blocking(move || s.status()).await
}

#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands commands owned values.
fn parse_pair_input(webview: Webview, text: String) -> Result<PairInput, String> {
    verify_main_only_ipc(&webview)?;
    pairing::parse_command(&text)
}

fn run_pair_flow(
    app_steps: &AppHandle,
    s: &Shared,
    input: &PairInput,
    machine: Option<&str>,
) -> PairResult {
    let installed = if s.mxtp().is_some() {
        emit_step(app_steps, "pair-step", "install", "done");
        None
    } else {
        emit_step(app_steps, "pair-step", "install", "running");
        match install::install_mxtp_from_hub(&s.home, &input.hub) {
            Ok(outcome) => {
                emit_step(app_steps, "pair-step", "install", "done");
                Some(RunOutput {
                    ok: true,
                    code: Some(0),
                    text: format!(
                        "Installed mxtp ({}, {} bytes, SHA-256 verified) to {}.",
                        outcome.target,
                        outcome.bytes,
                        outcome.path.display()
                    ),
                })
            }
            Err(err) => {
                emit_step(app_steps, "pair-step", "install", "failed");
                return PairResult {
                    installed: Some(RunOutput::failed(err.clone())),
                    pair: RunOutput::failed(err),
                    first_run: None,
                    background_sync: None,
                };
            }
        }
    };

    emit_step(app_steps, "pair-step", "pair", "running");
    let mut args = vec!["pair", input.hub.as_str(), input.code.as_str()];
    if let Some(m) = machine {
        args.extend(["--machine", m]);
    }
    let pair = s.run_mxtp(&args, PAIR_LIMIT);
    emit_step(
        app_steps,
        "pair-step",
        "pair",
        if pair.ok { "done" } else { "failed" },
    );
    if !pair.ok {
        return PairResult {
            installed,
            pair,
            first_run: None,
            background_sync: None,
        };
    }

    emit_step(app_steps, "pair-step", "run", "running");
    let first_run = s.run_mxtp(&["run", "--summary"], RUN_LIMIT);
    emit_step(
        app_steps,
        "pair-step",
        "run",
        if first_run.ok { "done" } else { "failed" },
    );

    emit_step(app_steps, "pair-step", "background", "running");
    let background_sync = s
        .mxtp()
        .map(|bin| install::enable_background_sync(&s.home, &bin));
    let bg_ok = background_sync.as_ref().is_some_and(|r| r.ok);
    emit_step(
        app_steps,
        "pair-step",
        "background",
        if bg_ok { "done" } else { "failed" },
    );

    PairResult {
        installed,
        pair,
        first_run: Some(first_run),
        background_sync,
    }
}

#[tauri::command]
async fn pair_machine(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    hub: String,
    code: String,
    machine: String,
) -> Result<PairResult, String> {
    verify_main_only_ipc(&webview)?;
    let input = pairing::pair_input(&hub, &code)?;
    let machine = pairing::machine_name(&machine)?;
    let s = Arc::clone(&shared);
    if s.syncing.swap(true, Ordering::SeqCst) {
        return Err("A sync is running. Try again when it finishes.".to_owned());
    }
    let app_steps = app.clone();
    let result = blocking(move || {
        let out = run_pair_flow(&app_steps, &s, &input, machine.as_deref());
        s.syncing.store(false, Ordering::SeqCst);
        out
    })
    .await;
    shared.syncing.store(false, Ordering::SeqCst);
    changed(&app);
    if result.as_ref().is_ok_and(|r| r.pair.ok) {
        shared.set_local_setup_origin(None);
        hub_window::reset(&app);
        show_mixtape(&app);
    }
    result
}

#[tauri::command]
async fn sync_now(app: AppHandle, webview: Webview) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    blocking(move || run_sync(&app)).await
}

/// One pass, from the window or the tray; a second press while one runs waits for nothing.
fn run_sync(app: &AppHandle) -> RunOutput {
    let shared = app.state::<Handles>().inner().clone();
    if shared.syncing.swap(true, Ordering::SeqCst) {
        return RunOutput::failed("A sync is already running.");
    }
    changed(app);
    let out = shared.run_mxtp(&["run", "--summary"], RUN_LIMIT);
    shared.syncing.store(false, Ordering::SeqCst);
    changed(app);
    let _ = app.emit_to(MAIN_LABEL, "sync-finished", &out);
    out
}

#[tauri::command]
async fn cli_status(webview: Webview, shared: State<'_, Handles>) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let s = Arc::clone(&shared);
    blocking(move || s.run_mxtp(&["status"], STATUS_LIMIT)).await
}

/// Reveals the `hub` child webview inside the single OS window and hides the `main`
/// child webview with zero OS window hide/show flash.
#[tauri::command]
async fn open_hub(app: AppHandle, webview: Webview) -> Result<(), String> {
    verify_main_only_ipc(&webview)?;
    if show_hub(&app) {
        Ok(())
    } else {
        Err("This machine isn't paired with a hub yet.".to_owned())
    }
}

/// Navigates the `hub` child webview to a validated same-origin `path` (such as `/skills`
/// or `/cookies`) inside the single OS window, keeping in-app hub navigation flash-free.
#[tauri::command]
async fn open_hub_path(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    path: String,
) -> Result<(), String> {
    verify_main_only_ipc(&webview)?;
    match shared.startup_plan() {
        StartupPlan::Paired { origin, client_id } => {
            hub_window::show_path(&app, &origin, client_id.as_deref(), &path)
        }
        StartupPlan::UnpairedLocalHubReadyToPair(info) => {
            let _ = hub_window::hub_path_url(&info.origin, &path)?;
            spawn_local_hub_heal(app, info, true, HubTarget::Path(path));
            Ok(())
        }
        StartupPlan::UnpairedLocalHubNeedsPasskey(info) => {
            spawn_local_hub_heal(app, info, false, HubTarget::Default);
            Ok(())
        }
        StartupPlan::UnpairedNoHub => {
            reset_hub_if_unpaired(&app, None);
            Err("This machine isn't paired with a hub yet.".to_owned())
        }
    }
}

fn friendly_cookie_output(out: RunOutput) -> RunOutput {
    if !out.ok {
        if out.text.contains("cli.toml")
            || out.text.contains("unknown: mxtp cookies")
            || out.text.contains("unknown: mixtaped cookies")
            || out.text.contains("isn't an mxtp command")
            || out.text.contains("isn't a mixtaped command")
        {
            return RunOutput::failed(
                "This machine's mxtp is too old for local browser sign-ins. Send a signed update from the hub's Settings → Updates, then try again.",
            );
        }
        if out.text.contains("no Chromium browser") {
            return RunOutput::failed(
                "No Chromium browser (Chrome, Chromium, Brave, or Edge) was found on this computer. Install one of those browsers to open a synced browser.",
            );
        }
        if out.text.contains("DevTools didn't answer") {
            return RunOutput::failed(
                "The synced browser started, but didn't finish opening in time. Close any extra Mixtape browser window and try again.",
            );
        }
    }
    out
}

#[tauri::command]
async fn set_cookie_consent(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    role: String,
    enabled: bool,
) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let flag = match role.as_str() {
        "source" => "--source",
        "sink" => "--sink",
        _ => return Err("Role must be source or sink.".to_owned()),
    };
    let verb = if enabled { "enable" } else { "disable" };
    let s = Arc::clone(&shared);
    let out =
        blocking(move || friendly_cookie_output(s.run_mxtp(&["cookies", verb, flag], PAIR_LIMIT)))
            .await?;
    changed(&app);
    Ok(out)
}

#[tauri::command]
async fn sync_cookies_now(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let s = Arc::clone(&shared);
    let out = blocking(move || friendly_cookie_output(s.run_mxtp(&["cookies", "sync"], RUN_LIMIT)))
        .await?;
    changed(&app);
    Ok(out)
}

#[tauri::command]
async fn launch_cookie_browser(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let s = Arc::clone(&shared);
    let out =
        blocking(move || friendly_cookie_output(s.run_mxtp(&["cookies", "launch"], PAIR_LIMIT)))
            .await?;
    changed(&app);
    Ok(out)
}

fn friendly_t3_overlay_output(out: RunOutput) -> RunOutput {
    if !out.ok
        && (out.text.contains("usage: mxtp t3-overlay [--port 47391]")
            || out.text.contains("isn't an mxtp command"))
    {
        return RunOutput::failed(
            "This machine's mxtp is too old for 1-click T3 Code overlay setup. Send a signed update from the hub's Settings → Updates, then try again.",
        );
    }
    out
}

#[tauri::command]
async fn set_t3_overlay(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    enabled: bool,
) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let s = Arc::clone(&shared);
    let args: &[&str] = if enabled {
        &["t3-overlay", "enable", "--configure-t3-desktop"]
    } else {
        &["t3-overlay", "disable"]
    };
    let out = blocking(move || friendly_t3_overlay_output(s.run_mxtp(args, PAIR_LIMIT))).await?;
    changed(&app);
    Ok(out)
}

fn friendly_herdr_overlay_output(out: RunOutput) -> RunOutput {
    if !out.ok
        && (out.text.contains("unknown: mxtp herdr-overlay")
            || out.text.contains("isn't an mxtp command")
            || out.text.contains("usage:\n  mxtp pair"))
    {
        return RunOutput::failed(
            "This machine's mxtp is too old for 1-click Herdr Desktop overlay setup. Send a signed update from the hub's Settings → Updates, then try again.",
        );
    }
    out
}

#[tauri::command]
async fn set_herdr_overlay(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    enabled: bool,
) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let s = Arc::clone(&shared);
    let args: &[&str] = if enabled {
        &["herdr-overlay", "enable"]
    } else {
        &["herdr-overlay", "disable"]
    };
    let out = blocking(move || friendly_herdr_overlay_output(s.run_mxtp(args, PAIR_LIMIT))).await?;
    changed(&app);
    Ok(out)
}

fn friendly_board_remote_actions_output(out: RunOutput) -> RunOutput {
    if !out.ok
        && (out.text.contains("unknown: mxtp board")
            || out.text.contains("unknown: mixtaped board")
            || out.text.contains("isn't an mxtp command")
            || out.text.contains("isn't a mixtaped command")
            || out.text.contains("usage:\n  mxtp pair"))
    {
        return RunOutput::failed(
            "This machine's mxtp is too old for Work Board remote replies. Send a signed update from the hub's Settings → Updates, then try again.",
        );
    }
    out
}

fn combine_board_toggle_and_sync(mut toggle: RunOutput, sync: &RunOutput) -> RunOutput {
    if !toggle.ok {
        return toggle;
    }
    if sync.ok {
        let sync_line = sync.text.trim();
        if !sync_line.is_empty() {
            if toggle.text.trim().is_empty() {
                sync_line.clone_into(&mut toggle.text);
            } else {
                toggle.text = format!("{}\n{sync_line}", toggle.text.trim());
            }
        }
    } else {
        let note = "Note: saved on this machine, but syncing with the hub didn't finish yet. It will update on the next sync.";
        if toggle.text.trim().is_empty() {
            note.clone_into(&mut toggle.text);
        } else {
            toggle.text = format!("{}\n{note}", toggle.text.trim());
        }
    }
    toggle
}

#[tauri::command]
async fn set_board_remote_actions(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    enabled: bool,
) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let s = Arc::clone(&shared);
    let verb = if enabled { "enable" } else { "disable" };
    let out = blocking(move || {
        let toggle = friendly_board_remote_actions_output(
            s.run_mxtp(&["board", "remote-actions", verb], PAIR_LIMIT),
        );
        if !toggle.ok {
            return toggle;
        }
        let sync = s.run_mxtp(&["board", "sync"], Duration::from_secs(30));
        combine_board_toggle_and_sync(toggle, &sync)
    })
    .await?;
    changed(&app);
    Ok(out)
}

/// Validates a strictly allowlisted `mxtp themes` app id (`"herdr-desktop"` or `"t3"`).
///
/// # Errors
/// Rejects any other app identifier.
pub fn validate_app_theme_app(app_id: &str) -> Result<&'static str, String> {
    match app_id {
        "herdr-desktop" => Ok("herdr-desktop"),
        "t3" => Ok("t3"),
        _ => Err("App must be herdr-desktop or t3.".to_owned()),
    }
}

/// Validates a strictly allowlisted `mxtp themes` mode (`"auto"`, `"light"`, or `"dark"`).
///
/// # Errors
/// Rejects any other mode string.
pub fn validate_app_theme_mode(mode: &str) -> Result<&'static str, String> {
    match mode {
        "auto" => Ok("auto"),
        "light" => Ok("light"),
        "dark" => Ok("dark"),
        _ => Err("Mode must be auto, light, or dark.".to_owned()),
    }
}

fn friendly_themes_output(out: RunOutput) -> RunOutput {
    if !out.ok
        && (out.text.contains("unknown: mxtp themes")
            || out.text.contains("unknown: mixtaped themes")
            || out.text.contains("isn't an mxtp command")
            || out.text.contains("isn't a mixtaped command")
            || out.text.contains("unknown subcommand"))
    {
        return RunOutput::failed(
            "This machine's mxtp is too old for App themes. Send a signed update from the hub's Settings → Updates, then try again.",
        );
    }
    out
}

#[tauri::command]
async fn apply_app_theme(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    app_id: String,
    mode: String,
    install_only: bool,
) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let app_arg = validate_app_theme_app(&app_id)?;
    let mode_arg = validate_app_theme_mode(&mode)?;
    let s = Arc::clone(&shared);
    let out = blocking(move || {
        let mut args = vec!["themes", "apply", app_arg, "--mode", mode_arg];
        if install_only {
            args.push("--install-only");
        }
        friendly_themes_output(s.run_mxtp(&args, PAIR_LIMIT))
    })
    .await?;
    changed(&app);
    Ok(out)
}

#[tauri::command]
async fn remove_app_theme(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    app_id: String,
) -> Result<RunOutput, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let app_arg = validate_app_theme_app(&app_id)?;
    let s = Arc::clone(&shared);
    let out = blocking(move || {
        friendly_themes_output(s.run_mxtp(&["themes", "remove", app_arg], PAIR_LIMIT))
    })
    .await?;
    changed(&app);
    Ok(out)
}

#[tauri::command]
async fn connect_local_hub(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
) -> Result<Status, String> {
    hub_window::verify_this_machine_ipc(&webview).map_err(|e| e.to_string())?;
    let s = Arc::clone(&shared);
    let status = blocking(move || {
        let info = setup::local_hub_info(&s.home)
            .ok_or_else(|| "No local hub is configured on this machine.".to_owned())?;
        if !setup::local_hub_has_passkey(&info.state_root, &info.state_dir) {
            return Err(
                "Enroll your first passkey on the hub before connecting this machine.".to_owned(),
            );
        }
        if s.local_hub_pairing.swap(true, Ordering::SeqCst) {
            return Err("Connecting to the local hub is already in progress.".to_owned());
        }
        let _guard = AtomicFlagGuard(&s.local_hub_pairing);
        let mxtp = s
            .mxtp()
            .ok_or_else(|| "mxtp isn't installed on this machine yet.".to_owned())?;
        let _ = setup::ensure_local_hub_running(&s.home, &mxtp, info.listen_port);
        setup::pair_local_hub(&s.home, &mxtp)?;
        s.set_local_setup_origin(None);
        Ok::<Status, String>(s.status())
    })
    .await??;
    changed(&app);
    Ok(status)
}

#[tauri::command]
async fn hub_setup_checks(
    webview: Webview,
    shared: State<'_, Handles>,
) -> Result<HubSetup, String> {
    verify_main_only_ipc(&webview)?;
    let s = Arc::clone(&shared);
    blocking(move || setup::check(&s.home)).await
}

#[tauri::command]
async fn open_hub_first_run(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
) -> Result<(), String> {
    verify_main_only_ipc(&webview)?;
    let s = Arc::clone(&shared);
    let (origin, setup_path) = blocking(move || setup::first_run_setup_path(&s.home)).await??;
    shared.set_local_setup_origin(Some(origin.clone()));
    if hub_window::show_path(&app, &origin, None, &setup_path).is_ok() {
        spawn_local_hub_auto_pair_watcher(app);
        Ok(())
    } else {
        shared.set_local_setup_origin(None);
        let opened = browser::open(&format!("{origin}{setup_path}"));
        if opened.is_ok() {
            spawn_local_hub_auto_pair_watcher(app);
        }
        opened
    }
}

#[cfg(any(target_os = "linux", target_os = "macos"))]
fn run_setup_local_hub(
    app_steps: &AppHandle,
    s: &Shared,
    request: &HubInitRequest,
) -> Result<(HubInitResult, Option<(String, String)>), String> {
    let checks = setup::check(&s.home);
    let plan = setup::build_hub_init_plan(&s.home, request, checks.tailscale_name.as_deref())?;

    let mut mxtp_installed_now = false;
    let mut log_parts: Vec<String> = Vec::new();
    let mxtp = if let Some(bin) = s.mxtp() {
        emit_step(app_steps, "hub-setup-step", "install", "done");
        bin
    } else {
        emit_step(app_steps, "hub-setup-step", "install", "running");
        match install::install_mxtp_from_github(&s.home) {
            Ok(installed) => {
                mxtp_installed_now = true;
                log_parts.push(format!(
                    "Downloaded and verified mxtp ({}, {} bytes).",
                    installed.target, installed.bytes
                ));
                emit_step(app_steps, "hub-setup-step", "install", "done");
                installed.path
            }
            Err(e) => {
                emit_step(app_steps, "hub-setup-step", "install", "failed");
                return Err(e);
            }
        }
    };

    emit_step(app_steps, "hub-setup-step", "init", "running");
    if let Some(ref token_path) = plan.cloudflare_token_path {
        setup::write_private_token_file(token_path, &request.cloudflare_token)?;
    }
    let arg_refs: Vec<&str> = plan.args.iter().map(String::as_str).collect();
    let trimmed_token = request.cloudflare_token.trim();
    let secrets: Vec<&str> = if trimmed_token.is_empty() {
        Vec::new()
    } else {
        vec![trimmed_token]
    };
    let init_out = process::run(&mxtp, &arg_refs, PAIR_LIMIT, &secrets);
    if !init_out.text.trim().is_empty() {
        log_parts.push(init_out.text.trim().to_owned());
    }
    if !init_out.ok {
        emit_step(app_steps, "hub-setup-step", "init", "failed");
        return Ok((
            HubInitResult {
                ok: false,
                hub_url: Some(plan.public_url),
                mxtp_installed_now,
                setup_opened: false,
                notes: Vec::new(),
                output: log_parts.join("\n\n"),
            },
            None,
        ));
    }
    emit_step(app_steps, "hub-setup-step", "init", "done");

    emit_step(app_steps, "hub-setup-step", "start", "running");
    let notes = match setup::start_local_hub(&s.home, &mxtp, &plan) {
        Ok(n) => n,
        Err(e) => {
            emit_step(app_steps, "hub-setup-step", "start", "failed");
            return Err(e);
        }
    };
    emit_step(app_steps, "hub-setup-step", "start", "done");

    emit_step(app_steps, "hub-setup-step", "open", "running");
    let setup_target = setup::first_run_setup_path(&s.home).ok();
    let res = HubInitResult {
        ok: true,
        hub_url: Some(plan.public_url),
        mxtp_installed_now,
        setup_opened: setup_target.is_some(),
        notes,
        output: log_parts.join("\n\n"),
    };
    Ok((res, setup_target))
}

#[tauri::command]
async fn setup_local_hub(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    request: HubInitRequest,
) -> Result<HubInitResult, String> {
    verify_main_only_ipc(&webview)?;
    if !cfg!(any(target_os = "linux", target_os = "macos")) {
        return Err(
            "Setting up a Hub directly is supported on macOS and Linux only. Pair this computer with your Hub instead."
                .to_owned(),
        );
    }
    #[cfg(not(any(target_os = "linux", target_os = "macos")))]
    {
        let _ = (app, shared, request);
        unreachable!()
    }
    #[cfg(any(target_os = "linux", target_os = "macos"))]
    {
        let s = Arc::clone(&shared);
        let app_steps = app.clone();
        let (mut res, setup_target) =
            blocking(move || run_setup_local_hub(&app_steps, &s, &request)).await??;
        if let Some((origin, path)) = setup_target {
            shared.set_local_setup_origin(Some(origin.clone()));
            let opened = if hub_window::show_path(&app, &origin, None, &path).is_ok() {
                true
            } else {
                shared.set_local_setup_origin(None);
                browser::open(&format!("{origin}{path}")).is_ok()
            };
            emit_step(
                &app,
                "hub-setup-step",
                "open",
                if opened { "done" } else { "failed" },
            );
            res.setup_opened = opened;
            if opened {
                spawn_local_hub_auto_pair_watcher(app.clone());
            }
        } else if res.ok {
            emit_step(&app, "hub-setup-step", "open", "failed");
        }
        changed(&app);
        Ok(res)
    }
}

#[tauri::command]
async fn passkey_status(
    webview: Webview,
    shared: State<'_, Handles>,
    allow_ids: Option<Vec<String>>,
) -> Result<PasskeyStatus, IpcErrorPayload> {
    let origin = hub_window::verify_hub_ipc(&webview).map_err(|e| e.to_ipc_payload())?;
    let rp_id = tauri::Url::parse(&origin)
        .ok()
        .and_then(|u| u.host_str().map(str::to_ascii_lowercase))
        .ok_or_else(|| {
            PasskeyError::Security("Invalid paired hub origin.".to_owned()).to_ipc_payload()
        })?;
    let s = Arc::clone(&shared);
    let allow = allow_ids.unwrap_or_default();
    blocking(move || {
        let store = s.passkey_store()?;
        Ok::<_, PasskeyError>(store.status_for(&rp_id, &allow))
    })
    .await
    .map_err(|e| PasskeyError::Store(e).to_ipc_payload())?
    .map_err(|e| e.to_ipc_payload())
}

#[tauri::command]
async fn passkey_create(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    options: CreateOptions,
) -> Result<CreateResponse, IpcErrorPayload> {
    let origin = hub_window::verify_hub_ipc(&webview).map_err(|e| e.to_ipc_payload())?;
    let s = Arc::clone(&shared);
    s.passkey_ceremonies.fetch_add(1, Ordering::SeqCst);
    let ceremony = PasskeyCeremonyGuard(Arc::clone(&s));
    let provider = TauriPinProvider::new(app);
    blocking(move || {
        let _ceremony = ceremony;
        let store = s.passkey_store()?;
        store.create(&origin, &options, &provider)
    })
    .await
    .map_err(|e| PasskeyError::Store(e).to_ipc_payload())?
    .map_err(|e| e.to_ipc_payload())
}

#[tauri::command]
async fn passkey_get(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    options: GetOptions,
) -> Result<GetResponse, IpcErrorPayload> {
    let origin = hub_window::verify_hub_ipc(&webview).map_err(|e| e.to_ipc_payload())?;
    let s = Arc::clone(&shared);
    s.passkey_ceremonies.fetch_add(1, Ordering::SeqCst);
    let ceremony = PasskeyCeremonyGuard(Arc::clone(&s));
    let provider = TauriPinProvider::new(app);
    blocking(move || {
        let _ceremony = ceremony;
        let store = s.passkey_store()?;
        store.get(&origin, &options, &provider)
    })
    .await
    .map_err(|e| PasskeyError::Store(e).to_ipc_payload())?
    .map_err(|e| e.to_ipc_payload())
}

#[tauri::command]
async fn install_linux_passkey_helper(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
) -> Result<PasskeyStatus, IpcErrorPayload> {
    // Strictly scoped: callable ONLY from the local `main` fallback window or the
    // origin-verified `hub` window on `/_desktop/this-machine` or `/settings`.
    let origin = hub_window::verify_linux_helper_ipc(&webview)
        .map_err(|e| e.to_ipc_payload())?
        .or_else(|| shared.pairing_snapshot().hub_url());
    let rp_id = origin
        .as_deref()
        .and_then(|o| tauri::Url::parse(o).ok())
        .and_then(|u| u.host_str().map(str::to_ascii_lowercase))
        .unwrap_or_default();

    let s = Arc::clone(&shared);
    let status = blocking(move || {
        crate::linux_helper::install_helper_via_pkexec()?;
        let store = s.passkey_store()?;
        Ok::<_, PasskeyError>(store.status_for(&rp_id, &[]))
    })
    .await
    .map_err(|e| PasskeyError::Store(e).to_ipc_payload())?
    .map_err(|e| e.to_ipc_payload())?;
    changed(&app);
    Ok(status)
}

#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands commands owned Webview values.
fn passkey_prompt_info(webview: Webview) -> Result<PinPromptRequest, String> {
    if webview.label() != passkey_prompt::LABEL {
        return Err("Unauthorized window.".to_owned());
    }
    passkey_prompt::current_info()
}

#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands commands owned values.
fn passkey_prompt_submit(webview: Webview, pin: String) -> Result<(), String> {
    if webview.label() != passkey_prompt::LABEL {
        return Err("Unauthorized window.".to_owned());
    }
    passkey_prompt::submit_pin(Zeroizing::new(pin))
}

#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands commands owned Webview values.
fn passkey_prompt_cancel(webview: Webview) -> Result<(), String> {
    if webview.label() != passkey_prompt::LABEL {
        return Err("Unauthorized window.".to_owned());
    }
    passkey_prompt::cancel_active("Passkey prompt was cancelled.");
    Ok(())
}

fn json_for_script<T: Serialize + ?Sized>(value: &T) -> Option<String> {
    Some(
        serde_json::to_string(value)
            .ok()?
            .replace('\u{2028}', "\\u2028")
            .replace('\u{2029}', "\\u2029")
            .replace("</", "<\\/"),
    )
}

/// Builds a top-frame, origin- and path-checked script that delivers a Desktop `UpdateStatus`
/// snapshot to the paired Hub webview (`hub_window::LABEL`) without granting `core:event:*`
/// permissions to remote Hub pages.
pub(crate) fn build_hub_update_status_push_script(
    hub_origin: &str,
    status: &UpdateStatus,
) -> Option<String> {
    let origin_js = json_for_script(hub_origin)?;
    let payload_js = json_for_script(status)?;
    Some(format!(
        r#"(function () {{
  var HUB_ORIGIN = {origin_js};
  if (window !== window.top || window.location.origin !== HUB_ORIGIN) return;
  var p = (window.location.pathname || "").toLowerCase();
  if (p === "/a" || p.indexOf("/a/") === 0 || p === "/s" || p.indexOf("/s/") === 0 || p === "/board/preview" || p.indexOf("/board/preview/") === 0) return;
  if (!window.__MIXTAPE_DESKTOP__) return;
  try {{
    document.dispatchEvent(new CustomEvent("mixtape:desktop-update", {{ detail: {payload_js} }}));
  }} catch (_) {{}}
}})();"#
    ))
}

fn notify_hub_update_changed(app: &AppHandle, status: &UpdateStatus) {
    let Some(wv) = app.get_webview(hub_window::LABEL) else {
        return;
    };
    let Ok(url) = wv.url() else {
        return;
    };
    let Some(origin) = hub_window::active_origin() else {
        return;
    };
    if hub_window::verify_update_status_origin(hub_window::LABEL, &url, Some(&origin)).is_err() {
        return;
    }
    if let Some(script) = build_hub_update_status_push_script(&origin, status) {
        let _ = wv.eval(script);
    }
}

fn notify_update_changed(app: &AppHandle, status: &UpdateStatus) {
    refresh_tray(app);
    let _ = app.emit_to(MAIN_LABEL, UPDATE_STATUS_CHANGED, status);
    notify_hub_update_changed(app, status);
}

#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands commands owned Webview values.
fn get_update_status(
    webview: Webview,
    updater: State<'_, Arc<UpdaterManager>>,
) -> Result<UpdateStatus, String> {
    hub_window::verify_update_status_ipc(&webview).map_err(|e| e.to_string())?;
    Ok(updater.status())
}

#[tauri::command]
async fn check_for_updates(
    app: AppHandle,
    webview: Webview,
    updater: State<'_, Arc<UpdaterManager>>,
) -> Result<UpdateStatus, String> {
    hub_window::verify_update_action_ipc(&webview).map_err(|e| e.to_string())?;
    let mgr = Arc::clone(&updater);
    blocking(move || {
        mgr.check_for_updates(false, |st| {
            notify_update_changed(&app, st);
        })
    })
    .await?
}

#[tauri::command]
async fn install_app_update(
    app: AppHandle,
    webview: Webview,
    updater: State<'_, Arc<UpdaterManager>>,
) -> Result<UpdateStatus, String> {
    hub_window::verify_update_action_ipc(&webview).map_err(|e| e.to_string())?;
    let mgr = Arc::clone(&updater);
    blocking(move || {
        mgr.install_update(|st| {
            notify_update_changed(&app, st);
        })
    })
    .await?
}

#[tauri::command]
async fn restart_to_update(
    app: AppHandle,
    webview: Webview,
    updater: State<'_, Arc<UpdaterManager>>,
    control: State<'_, Arc<control_socket::ControlSocketGuard>>,
) -> Result<(), String> {
    hub_window::verify_update_action_ipc(&webview).map_err(|e| e.to_string())?;
    let target = updater.begin_restart()?;
    let mgr = Arc::clone(&updater);
    let ctrl = Arc::clone(&control);
    let app_for_relaunch = app.clone();
    let relaunch_res = blocking(move || {
        // Release the single-instance Unix control socket BEFORE spawning the updated binary
        // so the new instance binds the socket cleanly instead of activating this exiting process.
        ctrl.release();
        if let Err(err) = updater::spawn_relaunch(&target) {
            #[cfg(unix)]
            {
                let control_handle = app_for_relaunch;
                if let Err(rebind_err) = ctrl.rebind(move |cmd| {
                    handle_control_command(&control_handle, cmd);
                }) {
                    eprintln!(
                        "mixtape: failed to restore control socket after relaunch failure: {rebind_err}"
                    );
                }
            }
            #[cfg(not(unix))]
            let _ = app_for_relaunch;
            mgr.cancel_restart();
            return Err(err);
        }
        Ok(())
    })
    .await;
    match relaunch_res {
        Ok(Ok(())) => {}
        Ok(Err(err)) => return Err(err),
        Err(join_err) => {
            updater.cancel_restart();
            return Err(join_err);
        }
    }
    std::thread::spawn(move || {
        std::thread::sleep(Duration::from_millis(150));
        app.exit(0);
    });
    Ok(())
}

/// Tells the `"main"` dashboard webview and the tray that something changed.
fn changed(app: &AppHandle) {
    refresh_tray(app);
    let _ = app.emit_to(MAIN_LABEL, STATUS_CHANGED, ());
}

/// Ensures the single OS window (`"shell"`) is visible, unminimized, and focused without
/// hiding or recreating it when it is already on screen.
pub(crate) fn present_shell(app: &AppHandle) -> Option<Window> {
    let shell = app.get_window(SHELL_LABEL)?;
    if shell.is_minimized().unwrap_or(false) {
        let _ = shell.unminimize();
    }
    if !shell.is_visible().unwrap_or(false) {
        let _ = shell.show();
    }
    let _ = shell.set_focus();
    Some(shell)
}

/// Current logical inner bounds of `"shell"` rooted at `(0, 0)` for child webviews.
///
/// Uses logical coordinates so `wry` never divides physical pixels by a stale `scale_factor`
/// on hidden or unrealized `HiDPI` child webviews.
#[cfg(not(target_os = "linux"))]
fn shell_inner_bounds(shell: &Window) -> Option<tauri::Rect> {
    let size = shell.inner_size().ok()?;
    let sf = shell.scale_factor().ok()?;
    if size.width == 0 || size.height == 0 || sf <= 0.0 {
        return None;
    }
    let logical = size.to_logical::<f64>(sf);
    Some(tauri::Rect {
        position: LogicalPosition::new(0.0, 0.0).into(),
        size: LogicalSize::new(logical.width, logical.height).into(),
    })
}

/// Current logical inner size of `"shell"`, falling back to the default dimensions.
pub(crate) fn shell_logical_size(shell: &Window) -> (f64, f64) {
    shell
        .inner_size()
        .ok()
        .zip(shell.scale_factor().ok())
        .filter(|(s, sf)| s.width > 0 && s.height > 0 && *sf > 0.0)
        .map_or((DEFAULT_WIDTH, DEFAULT_HEIGHT), |(s, sf)| {
            let logical = s.to_logical::<f64>(sf);
            (logical.width, logical.height)
        })
}

/// Resolves the current Tactile Studio canvas color for `"shell"`, `"hub"`, and `"main"`.
pub(crate) fn current_ground_color(app: &AppHandle) -> Color {
    let system_theme = app.get_window(SHELL_LABEL).and_then(|w| w.theme().ok());
    resolve_ground_color(system_theme)
}

/// Updates backing colors on `"shell"`, `"hub"`, and `"main"` so `WebKitGTK` / `WKWebView`
/// never flashes white during theme switches or resizes.
pub(crate) fn apply_ground_colors(app: &AppHandle) {
    let bg = current_ground_color(app);
    if let Some(shell) = app.get_window(SHELL_LABEL) {
        let _ = shell.set_background_color(Some(bg));
    }
    if let Some(hub_wv) = app.get_webview(hub_window::LABEL) {
        let _ = hub_wv.set_background_color(Some(bg));
    }
    if let Some(main_wv) = app.get_webview(MAIN_LABEL) {
        let _ = main_wv.set_background_color(Some(bg));
    }
}

/// Preferred logical size when attaching a child webview (`"hub"` or `"main"`) inside `"shell"`.
pub(crate) fn child_logical_size(app: &AppHandle, shell: &Window) -> (f64, f64) {
    if let Ok(sf) = shell.scale_factor() {
        for label in [hub_window::LABEL, MAIN_LABEL] {
            if let Some(wv) = app.get_webview(label)
                && let Ok(bounds) = wv.bounds()
                && let Some(room) = room_logical_size_from_bounds(bounds, sf)
            {
                return room;
            }
        }
    }
    shell_logical_size(shell)
}

/// Prevents GTK3's top-level `window.show_all()` (queued by `tao` on `Window::show()`)
/// from recursively unhiding `"main"` while it is supposed to stay hidden.
#[cfg(target_os = "linux")]
fn protect_main_webview_from_show_all(wv: &Webview) {
    use gtk::prelude::WidgetExt as _;
    let _ = wv.with_webview(|pw| {
        pw.inner().set_no_show_all(true);
    });
}

/// Shows a child webview widget while keeping it excluded from GTK3's top-level
/// `window.show_all()` on Linux (`gtk_widget_show` ignores `no_show_all`).
pub(crate) fn show_child_webview_widget(wv: &Webview) {
    #[cfg(target_os = "linux")]
    {
        use gtk::prelude::WidgetExt as _;
        let _ = wv.with_webview(|pw| {
            let w = pw.inner();
            w.set_no_show_all(true);
            w.show();
            w.queue_resize();
        });
    }
    #[cfg(not(target_os = "linux"))]
    {
        let _ = wv.show();
    }
}

/// Hides a child webview widget and marks it `no_show_all` on Linux so a queued
/// `tao` `Window::show()` (`window.show_all()`) can never unhide it.
pub(crate) fn hide_child_webview_widget(wv: &Webview) {
    #[cfg(target_os = "linux")]
    {
        use gtk::prelude::WidgetExt as _;
        let _ = wv.with_webview(|pw| {
            let w = pw.inner();
            w.set_no_show_all(true);
            w.hide();
        });
    }
    #[cfg(not(target_os = "linux"))]
    {
        let _ = wv.hide();
    }
}

fn show_main_webview_widget(wv: &Webview) {
    show_child_webview_widget(wv);
}

fn hide_main_webview_widget(wv: &Webview) {
    hide_child_webview_widget(wv);
}

fn build_main_webview(app: &AppHandle, shell: &Window) -> tauri::Result<Webview> {
    let bg = current_ground_color(app);
    let (width, height) = child_logical_size(app, shell);
    let builder = WebviewBuilder::new(MAIN_LABEL, WebviewUrl::App("index.html".into()))
        .auto_resize()
        .background_color(bg);
    let wv = shell.add_child(
        builder,
        LogicalPosition::new(0.0, 0.0),
        LogicalSize::new(width, height),
    )?;
    #[cfg(target_os = "linux")]
    protect_main_webview_from_show_all(&wv);
    Ok(wv)
}

/// Syncs one child webview's logical bounds to `"shell"` on non-Linux platforms.
///
/// On Linux/Wayland, GTK's `WebviewContainer` + `.auto_resize()` owns full-room bounds so
/// calling `set_bounds(shell.inner_size())` is skipped there.
pub(crate) fn sync_webview_to_shell(shell: &Window, wv: &Webview) {
    #[cfg(not(target_os = "linux"))]
    if let Some(bounds) = shell_inner_bounds(shell) {
        let _ = wv.set_bounds(bounds);
    }
    #[cfg(target_os = "linux")]
    let _ = (shell, wv);
}

/// Hides the local `"main"` child webview immediately so `"hub"` is the sole visible view.
pub(crate) fn hide_main_webview(app: &AppHandle) {
    if let Some(wv) = app.get_webview(MAIN_LABEL) {
        hide_main_webview_widget(&wv);
    }
}

/// Reveals `"main"` across the full window strictly for unpaired onboarding, deep-link
/// pairing (`mixtape://pair`), or offline fallback when `"hub"` cannot open.
fn show_main_full(app: &AppHandle, section: Option<&str>) {
    let Some(shell) = present_shell(app) else {
        return;
    };
    let main_wv = if let Some(wv) = app.get_webview(MAIN_LABEL) {
        sync_webview_to_shell(&shell, &wv);
        wv
    } else if let Ok(wv) = build_main_webview(app, &shell) {
        wv
    } else {
        return;
    };

    let _ = main_wv.set_background_color(Some(current_ground_color(app)));
    match section {
        Some("browser-signins") => {
            let _ = app.emit_to(MAIN_LABEL, "focus-cookies", ());
        }
        Some("app-updates") => {
            let _ = app.emit_to(MAIN_LABEL, "focus-app-updates", ());
        }
        _ => {
            let _ = app.emit_to(MAIN_LABEL, "show-dashboard", ());
        }
    }
    show_main_webview_widget(&main_wv);
    let _ = main_wv.set_focus();
}

fn open_hub_target(
    app: &AppHandle,
    origin: &str,
    client_id: Option<&str>,
    target: &HubTarget,
) -> bool {
    match target {
        HubTarget::Default => hub_window::show(app, origin, client_id).is_ok(),
        HubTarget::ThisMachine { section } => {
            hub_window::show_this_machine_section(app, origin, client_id, *section).is_ok()
        }
        HubTarget::Path(path) => hub_window::show_path(app, origin, client_id, path).is_ok(),
    }
}

#[derive(Clone, Copy)]
struct PostPairWaitConfig {
    grace: Duration,
    prompt_max: Duration,
    post_ceremony_wait: Duration,
    grace_poll: Duration,
    post_poll: Duration,
    settle: Duration,
}

const DEFAULT_POST_PAIR_WAIT: PostPairWaitConfig = PostPairWaitConfig {
    grace: POST_PAIR_DELEGATION_GRACE,
    prompt_max: POST_PAIR_PROMPT_MAX_WAIT,
    post_ceremony_wait: POST_CEREMONY_DELEGATION_WAIT,
    grace_poll: POST_PAIR_POLL_INTERVAL,
    post_poll: POST_CEREMONY_POLL_INTERVAL,
    settle: POST_CEREMONY_SETTLE,
};

/// Waits for `SignInSync` (`delegation.json`) and any in-flight passkey ceremony +
/// `POST /signin/finish` round-trip to finish cleanly. Returns `true` when it is safe to
/// schedule a `"hub"` refresh, or `false` if a passkey ceremony is still active.
fn wait_for_post_pair_settlement<D, B, S>(
    cfg: PostPairWaitConfig,
    mut has_delegation: D,
    mut is_busy: B,
    mut sleep: S,
) -> bool
where
    D: FnMut() -> bool,
    B: FnMut() -> bool,
    S: FnMut(Duration),
{
    let mut delegation_seen = false;
    let mut waited_on_ceremony = false;
    let mut grace_elapsed = Duration::ZERO;
    while grace_elapsed < cfg.grace {
        if is_busy() {
            waited_on_ceremony = true;
        }
        if has_delegation() {
            delegation_seen = true;
            break;
        }
        sleep(cfg.grace_poll);
        grace_elapsed += cfg.grace_poll;
    }

    let mut prompt_elapsed = Duration::ZERO;
    while is_busy() && prompt_elapsed < cfg.prompt_max {
        waited_on_ceremony = true;
        sleep(cfg.grace_poll);
        prompt_elapsed += cfg.grace_poll;
    }
    if is_busy() {
        return false;
    }

    if waited_on_ceremony && !delegation_seen {
        // `PasskeyCeremonyGuard` drops when `store.get()` returns to `passkey.js`, BEFORE
        // `POST /signin/finish` completes and the Hub writes `delegation.json`. Poll for a
        // post-ceremony window, pausing if another ceremony begins.
        let mut post_elapsed = Duration::ZERO;
        while post_elapsed < cfg.post_ceremony_wait {
            if is_busy() {
                while is_busy() && prompt_elapsed < cfg.prompt_max {
                    sleep(cfg.grace_poll);
                    prompt_elapsed += cfg.grace_poll;
                }
                if is_busy() {
                    return false;
                }
                post_elapsed = Duration::ZERO;
                continue;
            }
            if has_delegation() {
                delegation_seen = true;
                break;
            }
            sleep(cfg.post_poll);
            post_elapsed += cfg.post_poll;
        }
    }

    if delegation_seen || waited_on_ceremony {
        // Settle sleep so `POST /signin/finish`, session cookie persistence, and redirect
        // commit cleanly before `"hub"` refreshes its User-Agent.
        sleep(cfg.settle);
    }
    !is_busy()
}

/// Waits safely after auto-pairing a local Hub so an immediate `SignInSync` passkey prompt
/// or `POST /signin/finish` request is never interrupted, then refreshes `"hub"` with the
/// new `MixtapeClient/<id>` User-Agent once settled.
fn wait_and_refresh_hub_after_local_pair(
    app: &AppHandle,
    shared: &Shared,
    state_root: &std::path::Path,
    state_dir: &std::path::Path,
) {
    let safe_to_refresh = wait_for_post_pair_settlement(
        DEFAULT_POST_PAIR_WAIT,
        || setup::local_hub_has_delegation(state_root, state_dir),
        || shared.is_passkey_busy(),
        std::thread::sleep,
    );
    if !safe_to_refresh {
        return;
    }

    let snap = shared.pairing_snapshot();
    let Some(origin) = snap.hub_url() else {
        return;
    };
    let client_id = snap.client_id().map(str::to_owned);
    let app_ui = app.clone();
    let _ = app.run_on_main_thread(move || {
        // Re-check on the main thread right before recreating `"hub"` so a ceremony started
        // after the background wait is never interrupted.
        if app_ui.state::<Handles>().is_passkey_busy() {
            return;
        }
        if app_ui.get_webview(hub_window::LABEL).is_none() {
            return;
        }
        if hub_window::active_client_id().as_deref() == client_id.as_deref() {
            return;
        }
        let shell_visible = app_ui
            .get_window(SHELL_LABEL)
            .is_some_and(|shell| shell.is_visible().unwrap_or(false));
        if shell_visible {
            let _ = hub_window::show(&app_ui, &origin, client_id.as_deref());
        } else {
            // Hidden in tray: reset quietly so the next reopen creates `"hub"` with the
            // new client ID without popping up a hidden window.
            hub_window::reset(&app_ui);
        }
    });
}

/// Spawns a deduplicated background thread that waits for any active passkey ceremony and
/// `POST /signin/finish` to settle before upgrading `"hub"`'s `User-Agent`.
fn spawn_deferred_hub_refresh(app: AppHandle, state_root: PathBuf, state_dir: PathBuf) {
    let shared = app.state::<Handles>().inner().clone();
    if shared.local_hub_refresh_active.swap(true, Ordering::SeqCst) {
        return;
    }
    let shared_reset = Arc::clone(&shared);
    let spawned = std::thread::Builder::new()
        .name("local-hub-refresh".to_owned())
        .spawn(move || {
            let _guard = AtomicFlagGuard(&shared.local_hub_refresh_active);
            wait_and_refresh_hub_after_local_pair(&app, &shared, &state_root, &state_dir);
        });
    if spawned.is_err() {
        shared_reset
            .local_hub_refresh_active
            .store(false, Ordering::SeqCst);
    }
}

/// Spawns a deduplicated, bounded-lifetime background watcher during local Hub first-run
/// passkey setup. Once `<state_dir>/passkeys.json` records at least one owner passkey,
/// automatically runs `setup::pair_local_hub`, refreshes the tray, and safely upgrades the
/// `"hub"` webview's `User-Agent` once `SignInSync` settles.
fn spawn_local_hub_auto_pair_watcher(app: AppHandle) {
    let shared = app.state::<Handles>().inner().clone();
    if shared.local_hub_watcher_active.swap(true, Ordering::SeqCst) {
        return;
    }
    let shared_reset = Arc::clone(&shared);
    let spawned = std::thread::Builder::new()
        .name("local-hub-watch".to_owned())
        .spawn(move || {
            let _watch_guard = AtomicFlagGuard(&shared.local_hub_watcher_active);
            let started = Instant::now();
            let mut attempts = 0_usize;

            while started.elapsed() < LOCAL_HUB_WATCH_MAX {
                if shared.pairing_snapshot().paired() {
                    shared.set_local_setup_origin(None);
                    changed(&app);
                    return;
                }
                let Some(info) = setup::local_hub_info(&shared.home) else {
                    return;
                };
                if setup::local_hub_has_passkey(&info.state_root, &info.state_dir) {
                    if shared.local_hub_pairing.swap(true, Ordering::SeqCst) {
                        std::thread::sleep(LOCAL_HUB_WATCH_POLL);
                        continue;
                    }
                    let pair_res = {
                        let _pair_guard = AtomicFlagGuard(&shared.local_hub_pairing);
                        if shared.pairing_snapshot().paired() {
                            Ok(())
                        } else if let Some(mxtp) = shared.mxtp() {
                            setup::pair_local_hub(&shared.home, &mxtp)
                        } else {
                            return;
                        }
                    };
                    match pair_res {
                        Ok(()) => {
                            shared.set_local_setup_origin(None);
                            changed(&app);
                            spawn_deferred_hub_refresh(app, info.state_root, info.state_dir);
                            return;
                        }
                        Err(err) => {
                            attempts += 1;
                            eprintln!(
                                "mixtape: post-passkey local hub auto-pair attempt {attempts} failed: {err}"
                            );
                            if attempts >= LOCAL_HUB_WATCH_MAX_ATTEMPTS {
                                return;
                            }
                        }
                    }
                }
                std::thread::sleep(LOCAL_HUB_WATCH_POLL);
            }
        });
    if spawned.is_err() {
        shared_reset
            .local_hub_watcher_active
            .store(false, Ordering::SeqCst);
    }
}

fn heal_local_hub_ready_to_pair(
    app: &AppHandle,
    shared: &Shared,
    info: &setup::LocalHubInfo,
    target: HubTarget,
) {
    // Wait briefly if another local-hub pair attempt (e.g. watcher) is already running so
    // startup and watcher never race each other.
    let wait_deadline = Instant::now() + Duration::from_secs(10);
    while shared.local_hub_pairing.load(Ordering::SeqCst) && Instant::now() < wait_deadline {
        std::thread::sleep(Duration::from_millis(200));
    }

    let mut paired_mxtp: Option<PathBuf> = None;
    if !shared.pairing_snapshot().paired() && !shared.local_hub_pairing.swap(true, Ordering::SeqCst)
    {
        let _pair_guard = AtomicFlagGuard(&shared.local_hub_pairing);
        if let Some(mxtp) = shared.mxtp() {
            if let Err(err) = setup::ensure_local_hub_running(&shared.home, &mxtp, info.listen_port)
            {
                eprintln!("mixtape: couldn't start local hub service: {err}");
            }
            match setup::pair_local_hub_without_first_run(&shared.home, &mxtp) {
                Ok(()) => {
                    shared.set_local_setup_origin(None);
                    paired_mxtp = Some(mxtp);
                }
                Err(err) => {
                    eprintln!("mixtape: local hub auto-pair failed: {err}");
                    shared.set_local_setup_origin(Some(info.origin.clone()));
                }
            }
        } else {
            shared.set_local_setup_origin(Some(info.origin.clone()));
        }
    }

    changed(app);
    let snap = shared.pairing_snapshot();
    let (origin, client_id) = if let Some(url) = snap.hub_url() {
        shared.set_local_setup_origin(None);
        (url, snap.client_id().map(str::to_owned))
    } else {
        shared.set_local_setup_origin(Some(info.origin.clone()));
        (info.origin.clone(), None)
    };

    if app.get_webview(hub_window::LABEL).is_some() && shared.is_passkey_busy() {
        // Never reset/recreate `"hub"` mid-ceremony: focus the existing view and defer the
        // `MixtapeClient/<id>` UA refresh until the ceremony and `POST /signin/finish` settle.
        let app_ui = app.clone();
        let _ = app.run_on_main_thread(move || {
            if !hub_window::present_existing(&app_ui) {
                let _ = present_shell(&app_ui);
            }
        });
        spawn_deferred_hub_refresh(app.clone(), info.state_root.clone(), info.state_dir.clone());
    } else {
        let app_ui = app.clone();
        let state_root_defer = info.state_root.clone();
        let state_dir_defer = info.state_dir.clone();
        let _ = app.run_on_main_thread(move || {
            if app_ui.get_webview(hub_window::LABEL).is_some()
                && app_ui.state::<Handles>().is_passkey_busy()
            {
                if !hub_window::present_existing(&app_ui) {
                    let _ = present_shell(&app_ui);
                }
                spawn_deferred_hub_refresh(app_ui, state_root_defer, state_dir_defer);
                return;
            }
            if !open_hub_target(&app_ui, &origin, client_id.as_deref(), &target) {
                let section = match target {
                    HubTarget::ThisMachine { section } => section,
                    _ => None,
                };
                show_main_full(&app_ui, section);
            }
        });
    }

    // Run the best-effort initial `mxtp run --summary` asynchronously after pairing & opening
    // `"hub"` so startup never blocks the blank `"shell"` window for up to 60 seconds.
    if let Some(mxtp) = paired_mxtp {
        let app_sync = app.clone();
        let _ = std::thread::Builder::new()
            .name("local-hub-first-run".to_owned())
            .spawn(move || {
                let shared_sync = app_sync.state::<Handles>().inner().clone();
                if shared_sync.syncing.swap(true, Ordering::SeqCst) {
                    return;
                }
                {
                    let _sync_guard = AtomicFlagGuard(&shared_sync.syncing);
                    setup::run_best_effort_initial_sync(&mxtp);
                }
                changed(&app_sync);
            });
    }
}

fn heal_local_hub_needs_passkey(app: AppHandle, shared: &Shared, info: &setup::LocalHubInfo) {
    if let Some(mxtp) = shared.mxtp()
        && let Err(err) = setup::ensure_local_hub_running(&shared.home, &mxtp, info.listen_port)
    {
        eprintln!("mixtape: couldn't start local hub service: {err}");
    }
    match setup::first_run_setup_path(&shared.home) {
        Ok((origin, setup_path)) => {
            shared.set_local_setup_origin(Some(origin.clone()));
            changed(&app);
            let app_ui = app.clone();
            let _ = app.run_on_main_thread(move || {
                if hub_window::hub_is_on_setup_page(&app_ui, &origin)
                    || app_ui.state::<Handles>().is_passkey_busy()
                {
                    let _ = hub_window::present_existing(&app_ui);
                    return;
                }
                if hub_window::show_path(&app_ui, &origin, None, &setup_path).is_err() {
                    let _ = browser::open(&format!("{origin}{setup_path}"));
                }
            });
            spawn_local_hub_auto_pair_watcher(app);
        }
        Err(err) => {
            eprintln!("mixtape: couldn't mint local hub setup link: {err}");
            shared.set_local_setup_origin(Some(info.origin.clone()));
            changed(&app);
            let origin = info.origin.clone();
            let app_ui = app.clone();
            let _ = app.run_on_main_thread(move || {
                if hub_window::hub_is_on_setup_page(&app_ui, &origin)
                    || app_ui.state::<Handles>().is_passkey_busy()
                {
                    let _ = hub_window::present_existing(&app_ui);
                    return;
                }
                if hub_window::show(&app_ui, &origin, None).is_err() {
                    show_main_full(&app_ui, None);
                }
            });
            spawn_local_hub_auto_pair_watcher(app);
        }
    }
}

/// Async startup / reopen / tray auto-heal for an existing local Hub that isn't paired in
/// `client.toml` yet: ensures the local Hub service is running, either auto-pairs (when a
/// passkey is already enrolled) or mints a fresh `/setup/<hex>` link (when no passkey exists
/// yet), and opens the local Hub without dumping the user back onto the onboarding wizard.
fn spawn_local_hub_heal(
    app: AppHandle,
    info: setup::LocalHubInfo,
    has_passkey: bool,
    target: HubTarget,
) {
    let shared = app.state::<Handles>().inner().clone();
    // Never abort an active `/setup/<token>` enrollment or passkey prompt on Dock reopen or
    // tray click by minting a fresh setup token and navigating `"hub"` away.
    if !has_passkey
        && (hub_window::hub_is_on_setup_page(&app, &info.origin) || shared.is_passkey_busy())
    {
        if !hub_window::present_existing(&app) {
            let _ = present_shell(&app);
        }
        spawn_local_hub_auto_pair_watcher(app);
        return;
    }
    if shared.local_hub_heal_active.swap(true, Ordering::SeqCst) {
        if !hub_window::present_existing(&app) {
            let _ = present_shell(&app);
        }
        return;
    }
    let _ = present_shell(&app);
    let shared_reset = Arc::clone(&shared);
    let spawned = std::thread::Builder::new()
        .name("local-hub-heal".to_owned())
        .spawn(move || {
            let _heal_guard = AtomicFlagGuard(&shared.local_hub_heal_active);
            if has_passkey {
                heal_local_hub_ready_to_pair(&app, &shared, &info, target);
            } else {
                heal_local_hub_needs_passkey(app, &shared, &info);
            }
        });
    if spawned.is_err() {
        shared_reset
            .local_hub_heal_active
            .store(false, Ordering::SeqCst);
    }
}

/// Preserves the active `"hub"` webview when a passkey ceremony (or post-pair
/// `SignInSync` settlement on the same origin) is in flight so Dock/tray/socket
/// actions never abort an active login or recreate `"hub"` mid-ceremony.
fn preserve_busy_hub_webview(app: &AppHandle, shared: &Shared, origin: &str) -> bool {
    if app.get_webview(hub_window::LABEL).is_none() {
        return false;
    }
    let same_origin = hub_window::active_origin()
        .and_then(|active| canonical_origin(&active))
        .zip(canonical_origin(origin))
        .is_some_and(|(active, next)| active == next);
    let busy = shared.is_passkey_busy()
        || (same_origin && shared.local_hub_refresh_active.load(Ordering::SeqCst));
    if !busy {
        return false;
    }
    if !hub_window::present_existing(app) {
        let _ = present_shell(app);
    }
    true
}

/// Opens `"This machine"` natively inside the single `"hub"` webview when paired (or heals
/// an existing local Hub), optionally focusing a section fragment (`"browser-signins"` or
/// `"app-updates"`), falling back to full-window `"main"` when unpaired with no local Hub.
pub(crate) fn show_this_machine_section(app: &AppHandle, section: Option<&'static str>) {
    let shared = app.state::<Handles>();
    match shared.startup_plan() {
        StartupPlan::Paired { origin, client_id } => {
            if preserve_busy_hub_webview(app, &shared, &origin) {
                return;
            }
            if hub_window::show_this_machine_section(app, &origin, client_id.as_deref(), section)
                .is_ok()
            {
                return;
            }
            show_main_full(app, section);
        }
        StartupPlan::UnpairedLocalHubReadyToPair(info) => {
            spawn_local_hub_heal(app.clone(), info, true, HubTarget::ThisMachine { section });
        }
        StartupPlan::UnpairedLocalHubNeedsPasskey(info) => {
            spawn_local_hub_heal(app.clone(), info, false, HubTarget::ThisMachine { section });
        }
        StartupPlan::UnpairedNoHub => show_main_full(app, section),
    }
}

/// Opens `"This machine"` natively inside the single `"hub"` webview when paired (or heals
/// an existing local Hub), falling back to full-window `"main"` only when unpaired with no
/// local Hub or when `"hub"` cannot open.
pub(crate) fn show_this_machine(app: &AppHandle, focus_cookies: bool) {
    show_this_machine_section(app, focus_cookies.then_some("browser-signins"));
}

/// Opens `/_desktop/this-machine#app-updates` (or native `"main"` window if unpaired) and
/// brings the window to front.
fn show_app_updates(app: &AppHandle) {
    show_this_machine_section(app, Some("app-updates"));
}

fn canonical_origin(raw: &str) -> Option<String> {
    tauri::Url::parse(raw)
        .ok()
        .map(|u| u.origin().ascii_serialization())
}

/// Decides whether an unpaired machine should tear down the active `"hub"` webview.
///
/// Preserves the `"hub"` webview when it is actively hosting local Hub first-run passkey
/// setup (`hub.toml`'s `public_url` or an active local-setup origin), while still resetting
/// a stale remote hub after an external `mxtp unpair`.
#[must_use]
pub(crate) fn should_reset_hub(
    paired_hub_url: Option<&str>,
    active_origin: Option<&str>,
    local_hub_url: Option<&str>,
    local_setup_origin: Option<&str>,
) -> bool {
    if paired_hub_url.is_some() {
        return false;
    }
    let Some(active) = active_origin.and_then(canonical_origin) else {
        return active_origin.is_some();
    };
    let matches_local = local_hub_url
        .and_then(canonical_origin)
        .is_some_and(|local| local == active);
    let matches_setup = local_setup_origin
        .and_then(canonical_origin)
        .is_some_and(|setup| setup == active);
    !(matches_local || matches_setup)
}

/// Closes any lingering `"hub"` child webview and clears its bound `ACTIVE_HUB_ORIGIN` when
/// this machine is no longer paired (for example after an external `mxtp unpair`), except
/// while the user is actively completing local Hub first-run passkey setup.
///
/// Whenever `"hub"` is closed while `"shell"` is visible, reveals `"main"` so the user is
/// never left staring at a blank window.
fn reset_hub_if_unpaired(app: &AppHandle, hub_url: Option<&str>) {
    let active = hub_window::active_origin();
    let shared = app.state::<Handles>();
    let local_hub = shared.local_hub_url();
    let setup_origin = shared.local_setup_origin();
    if should_reset_hub(
        hub_url,
        active.as_deref(),
        local_hub.as_deref(),
        setup_origin.as_deref(),
    ) {
        shared.set_local_setup_origin(None);
        hub_window::reset(app);
        if app
            .get_window(SHELL_LABEL)
            .is_some_and(|shell| shell.is_visible().unwrap_or(false))
        {
            show_main_full(app, None);
        }
    }
}

/// Shows the `hub` child webview (or starts local-Hub auto-heal when a local Hub exists);
/// returns `false` only when there is neither a paired hub nor a local Hub to show.
fn show_hub(app: &AppHandle) -> bool {
    let shared = app.state::<Handles>();
    match shared.startup_plan() {
        StartupPlan::Paired { origin, client_id } => {
            if preserve_busy_hub_webview(app, &shared, &origin) {
                return true;
            }
            if let Err(e) = hub_window::show(app, &origin, client_id.as_deref()) {
                eprintln!("mixtape: couldn't open the hub view: {e}");
                return false;
            }
            true
        }
        StartupPlan::UnpairedLocalHubReadyToPair(info) => {
            spawn_local_hub_heal(app.clone(), info, true, HubTarget::Default);
            true
        }
        StartupPlan::UnpairedLocalHubNeedsPasskey(info) => {
            spawn_local_hub_heal(app.clone(), info, false, HubTarget::Default);
            true
        }
        StartupPlan::UnpairedNoHub => {
            reset_hub_if_unpaired(app, None);
            false
        }
    }
}

/// Shows the hub once paired (or heals an existing local Hub), else the local onboarding webview.
fn show_mixtape(app: &AppHandle) {
    if !show_hub(app) {
        show_main_full(app, None);
    }
}

/// Explicitly navigates the `"hub"` webview to `/` and reveals the window.
fn show_hub_home(app: &AppHandle) {
    let shared = app.state::<Handles>();
    match shared.startup_plan() {
        StartupPlan::Paired { origin, client_id } => {
            if preserve_busy_hub_webview(app, &shared, &origin) {
                return;
            }
            if let Err(e) = hub_window::show_path(app, &origin, client_id.as_deref(), "/") {
                eprintln!("mixtape: couldn't open hub home: {e}");
                show_main_full(app, None);
            }
        }
        StartupPlan::UnpairedLocalHubReadyToPair(info) => {
            spawn_local_hub_heal(app.clone(), info, true, HubTarget::Path("/".to_owned()));
        }
        StartupPlan::UnpairedLocalHubNeedsPasskey(info) => {
            spawn_local_hub_heal(app.clone(), info, false, HubTarget::Default);
        }
        StartupPlan::UnpairedNoHub => {
            reset_hub_if_unpaired(app, None);
            show_main_full(app, None);
        }
    }
}

/// Reloads the active `"hub"` webview (or opens Mixtape if `"hub"` is not yet created).
fn reload_hub(app: &AppHandle) {
    let shared = app.state::<Handles>();
    match shared.startup_plan() {
        StartupPlan::Paired { origin, client_id } => {
            if preserve_busy_hub_webview(app, &shared, &origin) {
                return;
            }
            if let Err(e) = hub_window::reload(app, &origin, client_id.as_deref()) {
                eprintln!("mixtape: couldn't reload the hub view: {e}");
                show_main_full(app, None);
            }
        }
        StartupPlan::UnpairedLocalHubReadyToPair(info) => {
            spawn_local_hub_heal(app.clone(), info, true, HubTarget::Default);
        }
        StartupPlan::UnpairedLocalHubNeedsPasskey(info) => {
            spawn_local_hub_heal(app.clone(), info, false, HubTarget::Default);
        }
        StartupPlan::UnpairedNoHub => {
            reset_hub_if_unpaired(app, None);
            show_main_full(app, None);
        }
    }
}

/// Opens a validated relative hub path (or default hub view with stuck-document recovery for
/// `"/"`) in the running desktop app, healing an existing local Hub when present or falling
/// back to local onboarding if this machine has no hub yet.
fn open_hub_path_or_default(app: &AppHandle, path: &str) {
    let target_path = match plan_open_hub_path(path) {
        OpenPathAction::ThisMachine => {
            show_this_machine(app, false);
            return;
        }
        OpenPathAction::ShowOrRecoverDefault => {
            show_mixtape(app);
            return;
        }
        OpenPathAction::NavigatePath(p) => p,
    };
    let shared = app.state::<Handles>();
    match shared.startup_plan() {
        StartupPlan::Paired { origin, client_id } => {
            if preserve_busy_hub_webview(app, &shared, &origin) {
                return;
            }
            if let Err(e) = hub_window::show_path(app, &origin, client_id.as_deref(), target_path) {
                eprintln!("mixtape: couldn't open hub path {target_path:?}: {e}");
                show_mixtape(app);
            }
        }
        StartupPlan::UnpairedLocalHubReadyToPair(info) => {
            spawn_local_hub_heal(
                app.clone(),
                info,
                true,
                HubTarget::Path(target_path.to_owned()),
            );
        }
        StartupPlan::UnpairedLocalHubNeedsPasskey(info) => {
            spawn_local_hub_heal(app.clone(), info, false, HubTarget::Default);
        }
        StartupPlan::UnpairedNoHub => {
            reset_hub_if_unpaired(app, None);
            show_main_full(app, None);
        }
    }
}

fn refresh_tray(app: &AppHandle) {
    let shared = app.state::<Handles>();
    let syncing = shared.syncing.load(Ordering::SeqCst);
    let summary = shared.tray_summary(syncing);
    let hub_origin = summary.hub_url.clone().or_else(|| shared.local_hub_url());
    reset_hub_if_unpaired(app, summary.hub_url.as_deref());
    let (Some(items), Some(tray)) = (app.try_state::<TrayItems>(), app.tray_by_id("main")) else {
        return;
    };
    let update_label = app.try_state::<Arc<UpdaterManager>>().map_or_else(
        || "Check for updates…".to_owned(),
        |u| tray_update_label(&u.status()),
    );
    let key = format!(
        "{}|{:?}|{:?}|{syncing}|{}|{}|{update_label}",
        summary.headline,
        summary.hub_host,
        summary.machine_name,
        hub_origin.is_some(),
        summary.paired,
    );
    let mut last = items
        .last
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    if *last == key {
        return;
    }
    *last = key;
    let state = compute_tray_menu_state(summary.paired, hub_origin.is_some(), syncing);
    let _ = items.status.set_text(&summary.headline);
    let _ = items.home.set_enabled(state.home_enabled());
    let _ = items.reload.set_enabled(state.reload_enabled());
    let _ = items.hub.set_enabled(state.hub_browser_enabled);
    let _ = items.sync.set_enabled(state.sync_enabled);
    let _ = items.sync.set_text(state.sync_label);
    let _ = items.updates.set_text(&update_label);
    let _ = tray.set_tooltip(Some(status::tooltip(
        &summary.headline,
        summary.machine_name.as_deref(),
        summary.hub_host.as_deref(),
    )));
}

fn build_tray(app: &AppHandle) -> tauri::Result<()> {
    let status = MenuItem::with_id(app, TRAY_ID_STATUS, "Mixtape", false, None::<&str>)?;
    let open = MenuItem::with_id(app, TRAY_ID_OPEN, "Open Mixtape", true, None::<&str>)?;
    let home = MenuItem::with_id(app, TRAY_ID_HOME, "Home", false, None::<&str>)?;
    let reload = MenuItem::with_id(app, TRAY_ID_RELOAD, "Reload", false, None::<&str>)?;
    let machine = MenuItem::with_id(app, TRAY_ID_MACHINE, "This machine", true, None::<&str>)?;
    let hub = MenuItem::with_id(
        app,
        TRAY_ID_HUB,
        "Open Mixtape in browser",
        false,
        None::<&str>,
    )?;
    let sync = MenuItem::with_id(app, TRAY_ID_SYNC, "Sync now", false, None::<&str>)?;
    let updates = MenuItem::with_id(
        app,
        TRAY_ID_UPDATES,
        "Check for updates…",
        true,
        None::<&str>,
    )?;
    let quit = MenuItem::with_id(app, TRAY_ID_QUIT, "Quit Mixtape", true, None::<&str>)?;
    let menu = Menu::with_items(
        app,
        &[
            &status,
            &PredefinedMenuItem::separator(app)?,
            &open,
            &home,
            &reload,
            &machine,
            &hub,
            &sync,
            &updates,
            &PredefinedMenuItem::separator(app)?,
            &quit,
        ],
    )?;
    TrayIconBuilder::with_id("main")
        .icon(Image::from_bytes(include_bytes!(
            "../../crates/mixtape-web/static/favicon.png"
        ))?)
        .tooltip("Mixtape")
        .menu(&menu)
        .on_menu_event(|app, event| match event.id.as_ref() {
            TRAY_ID_OPEN => show_mixtape(app),
            TRAY_ID_HOME => show_hub_home(app),
            TRAY_ID_RELOAD => reload_hub(app),
            TRAY_ID_MACHINE => show_this_machine(app, false),
            TRAY_ID_HUB => {
                let shared = app.state::<Handles>();
                let url = shared
                    .pairing_snapshot()
                    .hub_url()
                    .or_else(|| shared.local_hub_url());
                if let Some(url) = url {
                    let _ = browser::open(&url);
                }
            }
            TRAY_ID_SYNC => {
                let app = app.clone();
                std::thread::spawn(move || {
                    let _ = run_sync(&app);
                });
            }
            TRAY_ID_UPDATES => {
                show_app_updates(app);
                if !updater::is_background_check_disabled()
                    && let Some(mgr) = app.try_state::<Arc<UpdaterManager>>()
                    && matches!(
                        mgr.status().state,
                        UpdateState::Idle | UpdateState::UpToDate | UpdateState::Error
                    )
                {
                    let mgr = Arc::clone(mgr.inner());
                    let handle = app.clone();
                    std::thread::spawn(move || {
                        let _ = mgr.check_for_updates(false, |st| {
                            notify_update_changed(&handle, st);
                        });
                    });
                }
            }
            TRAY_ID_QUIT => app.exit(0),
            _ => {}
        })
        .build(app)?;
    app.manage(TrayItems {
        status,
        home,
        reload,
        hub,
        sync,
        updates,
        last: Mutex::new(String::new()),
    });
    refresh_tray(app);
    Ok(())
}

/// Builds the single OS window (`"shell"`). Paired users see only `"hub"` (including native
/// `/_desktop/this-machine`); unpaired first-run and offline fallback show `"main"` full-window.
fn build_shell_window(app: &tauri::App) -> tauri::Result<()> {
    let shell = WindowBuilder::new(app, SHELL_LABEL)
        .title("Mixtape")
        .inner_size(DEFAULT_WIDTH, DEFAULT_HEIGHT)
        .min_inner_size(MIN_WIDTH, MIN_HEIGHT)
        .resizable(true)
        .center()
        .visible(false)
        .background_color(LIGHT_GROUND)
        .build()?;
    let bg = resolve_ground_color(shell.theme().ok());
    let _ = shell.set_background_color(Some(bg));
    Ok(())
}

/// Handles a validated startup or single-instance control socket command.
fn handle_control_command(app: &AppHandle, cmd: control_socket::ControlCommand) {
    match cmd {
        control_socket::ControlCommand::Open(path) => open_hub_path_or_default(app, &path),
        control_socket::ControlCommand::Pair(input) => {
            *app.state::<Handles>()
                .pending_pair
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(input.clone());
            // Hide `"hub"` with `no_show_all` protection so Linux GTK3 `window.show_all()`
            // cannot unhide `"hub"` over `"main"` when waking from the tray for `mixtape://pair`.
            if let Some(hub_wv) = app.get_webview(hub_window::LABEL) {
                hide_child_webview_widget(&hub_wv);
            }
            show_main_full(app, None);
            if let Some(hub_wv) = app.get_webview(hub_window::LABEL) {
                hide_child_webview_widget(&hub_wv);
            }
            let _ = app.emit_to(MAIN_LABEL, "prefill-pair", &input);
        }
    }
}

/// Handles single-instance activation or binds the control socket on Unix.
///
/// Returns `None` when an already-running instance handled the activation and this process
/// should exit `0` cleanly.
#[cfg(unix)]
fn acquire_control_socket(
    home: &std::path::Path,
    initial_cmd: &control_socket::ControlCommand,
) -> Option<(
    Option<std::os::unix::net::UnixListener>,
    control_socket::ControlSocketGuard,
)> {
    let socket_path = control_socket::default_socket_path(home);
    if control_socket::try_activate_existing_command(&socket_path, initial_cmd) {
        return None;
    }
    match control_socket::bind_listener(&socket_path) {
        Ok((listener, guard)) => Some((Some(listener), guard)),
        Err(err) => {
            // Another instance may have won the bind race between probe and bind.
            if control_socket::try_activate_existing_command(&socket_path, initial_cmd) {
                return None;
            }
            eprintln!("mixtape: control socket unavailable: {err}");
            Some((None, control_socket::ControlSocketGuard::empty()))
        }
    }
}

fn handle_window_event(window: &Window, event: &WindowEvent) {
    match event {
        WindowEvent::Resized(_) | WindowEvent::ScaleFactorChanged { .. }
            if window.label() == SHELL_LABEL =>
        {
            #[cfg(not(target_os = "linux"))]
            {
                if let Some(hub_wv) = window.app_handle().get_webview(hub_window::LABEL) {
                    sync_webview_to_shell(window, &hub_wv);
                }
                if let Some(main_wv) = window.app_handle().get_webview(MAIN_LABEL) {
                    sync_webview_to_shell(window, &main_wv);
                }
            }
        }
        WindowEvent::ThemeChanged(_) if window.label() == SHELL_LABEL => {
            apply_ground_colors(window.app_handle());
        }
        // Closing the unified window keeps Mixtape in the tray; Quit is in the tray's
        // menu. The transient local passkey PIN modal closes normally and fails closed.
        WindowEvent::CloseRequested { api, .. } if window.label() != passkey_prompt::LABEL => {
            api.prevent_close();
            let _ = window.hide();
        }
        _ => {}
    }
}

fn spawn_tray_poller(handle: AppHandle) {
    std::thread::spawn(move || {
        loop {
            std::thread::sleep(TRAY_POLL);
            refresh_tray(&handle);
        }
    });
}

fn spawn_update_checker(handle: AppHandle) {
    if updater::is_background_check_disabled() {
        return;
    }
    let _ = std::thread::Builder::new()
        .name("app-update-checker".to_owned())
        .spawn(move || {
            std::thread::sleep(UPDATE_INITIAL_DELAY);
            loop {
                if let Some(mgr) = handle.try_state::<Arc<UpdaterManager>>() {
                    let mgr = Arc::clone(mgr.inner());
                    let _ = mgr.check_for_updates(true, |st| {
                        notify_update_changed(&handle, st);
                    });
                }
                std::thread::sleep(UPDATE_POLL_INTERVAL);
            }
        });
}

/// Builds the embedded Tauri application context once so both [`run`] and unit tests
/// inspect the exact compiled bundle metadata and `default_window_icon`.
fn app_context() -> tauri::Context {
    tauri::generate_context!()
}

fn finish_app_setup(
    app: &tauri::App,
    startup_cmd: Option<control_socket::ControlCommand>,
    #[cfg(unix)] listener_slot: &Mutex<Option<std::os::unix::net::UnixListener>>,
    #[cfg(unix)] control_shutdown: Arc<AtomicBool>,
) -> tauri::Result<()> {
    build_shell_window(app)?;
    build_tray(app.handle())?;
    if let Some(cmd) = startup_cmd {
        handle_control_command(app.handle(), cmd);
    } else {
        show_mixtape(app.handle());
    }

    #[cfg(unix)]
    if let Some(listener) = listener_slot
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .take()
    {
        let control_handle = app.handle().clone();
        let _ = control_socket::spawn_command_listener_with_shutdown(
            listener,
            control_shutdown,
            move |cmd| {
                handle_control_command(&control_handle, cmd);
            },
        );
    }

    spawn_tray_poller(app.handle().clone());
    spawn_update_checker(app.handle().clone());
    Ok(())
}

/// Starts the app.
///
/// # Panics
/// When there is no home folder, or Tauri can't start (no display, say).
pub fn run() {
    let home = std::env::var_os("HOME")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute())
        .expect("HOME is set");

    let args: Vec<String> = std::env::args().collect();
    let requested_cmd = match control_socket::parse_startup_arg(&args) {
        Ok(cmd) => cmd,
        Err(e) => {
            eprintln!("mixtape: {e}");
            None
        }
    };
    let initial_cmd = requested_cmd
        .clone()
        .unwrap_or_else(|| control_socket::ControlCommand::Open("/".to_owned()));

    #[cfg(unix)]
    let Some((control_listener, control_guard)) = acquire_control_socket(&home, &initial_cmd)
    else {
        return;
    };
    #[cfg(not(unix))]
    let control_guard = control_socket::ControlSocketGuard::empty();

    let initial_pending_pair = match &requested_cmd {
        Some(control_socket::ControlCommand::Pair(p)) => Some(p.clone()),
        _ => None,
    };

    let control_guard = Arc::new(control_guard);
    let updater_mgr = Arc::new(UpdaterManager::new(home.clone()));
    let shared: Handles = Arc::new(Shared::new(home, initial_pending_pair));
    let startup_cmd = requested_cmd;

    #[cfg(unix)]
    let listener_slot = Mutex::new(control_listener);
    #[cfg(unix)]
    let control_shutdown = control_guard.shutdown_flag();
    let exit_control_guard = Arc::clone(&control_guard);

    let app = tauri::Builder::default()
        .manage(shared)
        .manage(updater_mgr)
        .manage(control_guard)
        .invoke_handler(tauri::generate_handler![
            get_status,
            take_pending_pair,
            parse_pair_input,
            pair_machine,
            sync_now,
            cli_status,
            open_hub,
            open_hub_path,
            set_cookie_consent,
            sync_cookies_now,
            launch_cookie_browser,
            set_t3_overlay,
            set_herdr_overlay,
            set_board_remote_actions,
            apply_app_theme,
            remove_app_theme,
            connect_local_hub,
            hub_setup_checks,
            open_hub_first_run,
            setup_local_hub,
            passkey_status,
            passkey_create,
            passkey_get,
            install_linux_passkey_helper,
            passkey_prompt_info,
            passkey_prompt_submit,
            passkey_prompt_cancel,
            get_update_status,
            check_for_updates,
            install_app_update,
            restart_to_update,
        ])
        .setup(move |app| {
            finish_app_setup(
                app,
                startup_cmd,
                #[cfg(unix)]
                &listener_slot,
                #[cfg(unix)]
                control_shutdown,
            )?;
            Ok(())
        })
        .on_window_event(handle_window_event)
        .build(app_context())
        .expect("Mixtape's window to start");

    app.run(move |app_handle, event| match event {
        RunEvent::Exit => exit_control_guard.cleanup(),
        #[cfg(target_os = "macos")]
        RunEvent::Reopen {
            has_visible_windows: false,
            ..
        } => show_mixtape(app_handle),
        _ => {
            let _ = app_handle;
        }
    });
}

#[cfg(test)]
mod tests {
    use std::path::PathBuf;

    use tauri::{LogicalPosition, LogicalSize, PhysicalPosition, PhysicalSize, Rect, Theme};

    use super::{
        DARK_GROUND, DEFAULT_POST_PAIR_WAIT, LIGHT_GROUND, OpenPathAction, PostPairWaitConfig,
        StartupPlan, TRAY_ID_HOME, TRAY_ID_OPEN, TRAY_ID_RELOAD, TrayMenuState, app_context,
        compute_tray_menu_state, friendly_herdr_overlay_output, friendly_themes_output,
        plan_open_hub_path, plan_startup_state, resolve_ground_color,
        room_logical_size_from_bounds, should_reset_hub, validate_app_theme_app,
        validate_app_theme_mode, wait_for_post_pair_settlement,
    };
    use crate::process::RunOutput;
    use crate::setup::LocalHubInfo;

    #[test]
    fn default_window_icon_is_high_resolution_for_cmd_tab_and_windows() {
        let context = app_context();
        let icon = context
            .default_window_icon()
            .expect("bundled default_window_icon must be present");
        assert!(
            icon.width() >= 512 && icon.height() >= 512,
            "default_window_icon must be at least 512x512 (got {}x{}) so macOS Cmd+Tab and desktop switchers stay crisp",
            icon.width(),
            icon.height()
        );
        assert_eq!((icon.width(), icon.height()), (1024, 1024));
        assert_eq!(
            icon.rgba().len(),
            (icon.width() as usize) * (icon.height() as usize) * 4
        );
    }

    #[test]
    fn room_logical_size_handles_logical_and_physical_2x_hidpi_bounds() {
        let logical_bounds = Rect {
            position: LogicalPosition::new(0.0, 0.0).into(),
            size: LogicalSize::new(1100.0, 760.0).into(),
        };
        assert_eq!(
            room_logical_size_from_bounds(logical_bounds, 2.0),
            Some((1100.0, 760.0))
        );

        let physical_2x = Rect {
            position: PhysicalPosition::new(0, 0).into(),
            size: PhysicalSize::new(2200, 1520).into(),
        };
        let (w, h) = room_logical_size_from_bounds(physical_2x, 2.0).unwrap();
        assert!((w - 1100.0).abs() < f64::EPSILON);
        assert!((h - 760.0).abs() < f64::EPSILON);

        let unallocated = Rect {
            position: LogicalPosition::new(0.0, 0.0).into(),
            size: LogicalSize::new(1.0, 1.0).into(),
        };
        assert_eq!(room_logical_size_from_bounds(unallocated, 1.0), None);
        assert_eq!(room_logical_size_from_bounds(logical_bounds, 0.0), None);
        assert_eq!(
            room_logical_size_from_bounds(logical_bounds, f64::NAN),
            None
        );
    }

    #[test]
    fn ground_color_follows_system_theme() {
        assert_eq!(resolve_ground_color(Some(Theme::Dark)), DARK_GROUND);
        assert_eq!(resolve_ground_color(Some(Theme::Light)), LIGHT_GROUND);
        assert_eq!(resolve_ground_color(None), LIGHT_GROUND);
    }

    #[test]
    fn app_theme_allowlist_and_friendly_old_mxtp_error() {
        assert_eq!(validate_app_theme_app("herdr-desktop"), Ok("herdr-desktop"));
        assert_eq!(validate_app_theme_app("t3"), Ok("t3"));
        for bad in ["", "herdr", "t3-code", "T3", "--all", "herdr-desktop;id"] {
            assert!(validate_app_theme_app(bad).is_err(), "accepted {bad:?}");
        }

        assert_eq!(validate_app_theme_mode("auto"), Ok("auto"));
        assert_eq!(validate_app_theme_mode("light"), Ok("light"));
        assert_eq!(validate_app_theme_mode("dark"), Ok("dark"));
        for bad in ["", "system", "Auto", "DARK", "--install-only"] {
            assert!(validate_app_theme_mode(bad).is_err(), "accepted {bad:?}");
        }

        let old = friendly_themes_output(RunOutput::failed("unknown: mxtp themes"));
        assert!(!old.ok);
        assert!(old.text.contains("Settings → Updates"), "{}", old.text);
        let other = friendly_themes_output(RunOutput::failed("permission denied"));
        assert_eq!(other.text, "permission denied");

        let old_herdr = friendly_herdr_overlay_output(RunOutput::failed("usage:\n  mxtp pair"));
        assert!(!old_herdr.ok);
        assert!(
            old_herdr.text.contains("Settings → Updates"),
            "{}",
            old_herdr.text
        );
        let other_herdr = friendly_herdr_overlay_output(RunOutput::failed("pair first"));
        assert_eq!(other_herdr.text, "pair first");
    }

    #[test]
    fn should_reset_hub_preserves_local_hub_setup_and_resets_stale_remote_hub() {
        // Paired machine never resets.
        assert!(!should_reset_hub(
            Some("https://hub.example.ts.net:7443"),
            Some("https://hub.example.ts.net:7443"),
            None,
            None,
        ));
        // Unpaired with no active hub webview never resets.
        assert!(!should_reset_hub(None, None, None, None));
        // Unpaired, actively viewing local hub.toml origin (first-run passkey setup) -> preserve!
        assert!(!should_reset_hub(
            None,
            Some("http://localhost:7443"),
            Some("http://localhost:7443/"),
            None,
        ));
        // Unpaired, actively viewing explicit local_setup_origin -> preserve!
        assert!(!should_reset_hub(
            None,
            Some("https://box.tailnet.ts.net:7443"),
            None,
            Some("https://box.tailnet.ts.net:7443"),
        ));
        // Unpaired externally while an old remote hub origin is still bound -> reset!
        assert!(should_reset_hub(
            None,
            Some("https://old.example.ts.net:7443"),
            Some("http://localhost:7443"),
            None,
        ));
        assert!(should_reset_hub(
            None,
            Some("https://old.example.ts.net:7443"),
            None,
            None,
        ));
    }

    #[test]
    fn startup_planner_distinguishes_paired_local_hub_and_unpaired_states() {
        let local = LocalHubInfo {
            origin: "http://localhost:7443".to_owned(),
            config_path: PathBuf::from("/home/alice/.config/mixtape/hub.toml"),
            state_root: PathBuf::from("/home/alice"),
            state_dir: PathBuf::from("/home/alice/.local/state/mixtape-hub"),
            listen_port: 7443,
        };

        // 1. Paired always wins (even if a local hub is also configured on this machine).
        assert_eq!(
            plan_startup_state(
                Some("https://hub.example.ts.net:7443".to_owned()),
                Some("client-1".to_owned()),
                Some(local.clone()),
                true,
            ),
            StartupPlan::Paired {
                origin: "https://hub.example.ts.net:7443".to_owned(),
                client_id: Some("client-1".to_owned()),
            }
        );

        // 2. Unpaired + local hub with passkey enrolled -> ready to auto-pair & heal.
        assert_eq!(
            plan_startup_state(None, None, Some(local.clone()), true),
            StartupPlan::UnpairedLocalHubReadyToPair(local.clone())
        );

        // 3. Unpaired + local hub without passkey -> resume first-run passkey setup.
        assert_eq!(
            plan_startup_state(None, None, Some(local.clone()), false),
            StartupPlan::UnpairedLocalHubNeedsPasskey(local)
        );

        // 4. Unpaired + no local hub -> onboarding wizard.
        assert_eq!(
            plan_startup_state(None, None, None, false),
            StartupPlan::UnpairedNoHub
        );
        assert_eq!(
            plan_startup_state(None, None, None, true),
            StartupPlan::UnpairedNoHub
        );
    }

    #[test]
    fn post_pair_settlement_protects_long_ceremony_and_signin_finish() {
        use std::cell::Cell;
        use std::time::Duration;

        // 1. User starts SignInSync during 10s grace and takes 15s on Touch ID; after
        //    PasskeyCeremonyGuard drops at t=15s, POST /signin/finish writes delegation.json
        //    at t=17s. Settlement must wait through the post-ceremony poll AND the 1.5s settle.
        let now = Cell::new(Duration::ZERO);
        let mut sleeps = Vec::new();
        let ok = wait_for_post_pair_settlement(
            DEFAULT_POST_PAIR_WAIT,
            || now.get() >= Duration::from_secs(17),
            || now.get() >= Duration::from_secs(2) && now.get() < Duration::from_secs(15),
            |d| {
                sleeps.push(d);
                now.set(now.get() + d);
            },
        );
        assert!(ok);
        assert!(
            now.get() >= Duration::from_millis(18_500),
            "expected post-ceremony poll + 1.5s settle, total waited {:?}",
            now.get()
        );
        assert_eq!(sleeps.last().copied(), Some(Duration::from_millis(1500)));

        // 2. A second ceremony starts during the post-ceremony window: must pause for it,
        //    then observe delegation.json and settle cleanly.
        let now2 = Cell::new(Duration::ZERO);
        let mut sleeps2 = Vec::new();
        let ok2 = wait_for_post_pair_settlement(
            DEFAULT_POST_PAIR_WAIT,
            || now2.get() >= Duration::from_secs(20),
            || {
                let t = now2.get();
                (t >= Duration::from_secs(1) && t < Duration::from_secs(12))
                    || (t >= Duration::from_secs(13) && t < Duration::from_secs(18))
            },
            |d| {
                sleeps2.push(d);
                now2.set(now2.get() + d);
            },
        );
        assert!(ok2);
        assert!(
            now2.get() >= Duration::from_millis(21_500),
            "waited {:?}",
            now2.get()
        );
        assert_eq!(sleeps2.last().copied(), Some(Duration::from_millis(1500)));

        // 3. Ceremony still active past prompt_max -> aborts safely (false).
        let cfg = PostPairWaitConfig {
            grace: Duration::from_secs(2),
            prompt_max: Duration::from_secs(3),
            post_ceremony_wait: Duration::from_secs(2),
            grace_poll: Duration::from_millis(500),
            post_poll: Duration::from_millis(250),
            settle: Duration::from_millis(500),
        };
        assert!(!wait_for_post_pair_settlement(
            cfg,
            || false,
            || true,
            |_| {}
        ));

        // 4. New ceremony starts during the final settle sleep -> aborts safely (false).
        let now4 = Cell::new(Duration::ZERO);
        let ok4 = wait_for_post_pair_settlement(
            cfg,
            || true,
            || now4.get() >= Duration::from_millis(500),
            |d| now4.set(now4.get() + d),
        );
        assert!(!ok4);
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn gtk_no_show_all_shields_hidden_child_while_allowing_explicit_show_and_parent_toggle() {
        use gtk::prelude::{ContainerExt as _, WidgetExt as _};

        // Headless CI has no display server; skip cleanly when GTK cannot initialize.
        if gtk::init().is_err() {
            return;
        }

        // Use an unparented GtkFixed (exact container type Tauri uses for child webviews)
        // so this verifies real GTK3 no_show_all semantics without mapping any OS window.
        let fixed = gtk::Fixed::new();
        let child = gtk::Box::new(gtk::Orientation::Vertical, 0);
        fixed.add(&child);

        // (a) Calling show_all() on the parent while child is hidden with no_show_all(true)
        //     must leave child hidden.
        child.set_no_show_all(true);
        child.hide();
        assert!(!child.get_visible());
        assert!(!child.is_visible());
        fixed.show_all();
        assert!(
            !child.get_visible() && !child.is_visible(),
            "parent show_all() must not unhide a child with no_show_all(true)"
        );

        // (b) Explicit child.show() + queue_resize() while no_show_all(true) is set DOES
        //     make child visible (gtk_widget_show ignores no_show_all).
        child.set_no_show_all(true);
        child.show();
        child.queue_resize();
        assert!(
            child.get_visible() && child.is_visible(),
            "explicit show() must display child even with no_show_all(true)"
        );

        // (c) Hiding the parent container and calling parent.show_all() while child IS visible
        //     preserves child's visible flag and makes child effectively visible again.
        fixed.hide();
        assert!(child.get_visible());
        assert!(!child.is_visible());
        fixed.show_all();
        assert!(
            child.get_visible() && child.is_visible(),
            "parent hide() -> show_all() must keep an already-visible child visible"
        );
    }

    #[test]
    fn tray_menu_state_enables_home_and_reload_only_when_paired() {
        assert_eq!(TRAY_ID_OPEN, "open");
        assert_eq!(TRAY_ID_HOME, "home");
        assert_eq!(TRAY_ID_RELOAD, "reload");

        // Unpaired with no hub: Home, Reload, browser link, and Sync are all disabled.
        let unpaired = compute_tray_menu_state(false, false, false);
        assert_eq!(
            unpaired,
            TrayMenuState {
                hub_actions_enabled: false,
                hub_browser_enabled: false,
                sync_enabled: false,
                sync_label: "Sync now",
            }
        );
        assert!(!unpaired.home_enabled());
        assert!(!unpaired.reload_enabled());

        // Unpaired with a local hub configured: only "Open Mixtape in browser" is enabled.
        let local_unpaired = compute_tray_menu_state(false, true, false);
        assert_eq!(
            local_unpaired,
            TrayMenuState {
                hub_actions_enabled: false,
                hub_browser_enabled: true,
                sync_enabled: false,
                sync_label: "Sync now",
            }
        );
        assert!(!local_unpaired.home_enabled());
        assert!(!local_unpaired.reload_enabled());

        // Paired and idle: Home, Reload, browser link, and Sync are all enabled.
        let paired_idle = compute_tray_menu_state(true, true, false);
        assert_eq!(
            paired_idle,
            TrayMenuState {
                hub_actions_enabled: true,
                hub_browser_enabled: true,
                sync_enabled: true,
                sync_label: "Sync now",
            }
        );
        assert!(paired_idle.home_enabled());
        assert!(paired_idle.reload_enabled());

        // Paired while syncing: Home and Reload remain enabled so the user can always recover.
        let paired_syncing = compute_tray_menu_state(true, true, true);
        assert_eq!(
            paired_syncing,
            TrayMenuState {
                hub_actions_enabled: true,
                hub_browser_enabled: true,
                sync_enabled: false,
                sync_label: "Syncing…",
            }
        );
        assert!(paired_syncing.home_enabled());
        assert!(paired_syncing.reload_enabled());
    }

    #[test]
    fn open_hub_path_routing_distinguishes_root_recovery_this_machine_and_deep_paths() {
        assert_eq!(
            plan_open_hub_path("/"),
            OpenPathAction::ShowOrRecoverDefault
        );
        assert_eq!(
            plan_open_hub_path("/_desktop/this-machine"),
            OpenPathAction::ThisMachine
        );
        assert_eq!(
            plan_open_hub_path("/skills"),
            OpenPathAction::NavigatePath("/skills")
        );
        assert_eq!(
            plan_open_hub_path("/settings"),
            OpenPathAction::NavigatePath("/settings")
        );
    }

    #[test]
    fn board_remote_actions_helpers_handle_old_mxtp_and_sync_fallback() {
        let old = super::friendly_board_remote_actions_output(RunOutput::failed(
            "unknown: mxtp board remote-actions enable",
        ));
        assert!(!old.ok);
        assert!(old.text.contains("too old for Work Board remote replies"));

        let ok_toggle = RunOutput {
            ok: true,
            code: Some(0),
            text: "Remote Work Board replies enabled on this machine.".to_owned(),
        };
        let ok_sync = RunOutput {
            ok: true,
            code: Some(0),
            text: "Work Board synced (updated, 0 previews uploaded, 0 remote actions executed)."
                .to_owned(),
        };
        let combined = super::combine_board_toggle_and_sync(ok_toggle.clone(), &ok_sync);
        assert!(combined.ok);
        assert!(combined.text.contains("Work Board synced"));

        let failed_sync = RunOutput::failed("hub unreachable");
        let kept = super::combine_board_toggle_and_sync(ok_toggle, &failed_sync);
        assert!(kept.ok);
        assert!(kept.text.contains("saved on this machine"));
    }

    #[test]
    fn tray_update_label_reflects_available_staged_and_progress_states() {
        use crate::updater::{UpdateState, UpdateStatus};

        let make = |state: UpdateState, latest: Option<&str>| UpdateStatus {
            state,
            current_version: "0.1.0".to_owned(),
            latest_version: latest.map(str::to_owned),
            release_url: None,
            asset_name: None,
            checked_at_unix: None,
            message: None,
            error: None,
            can_self_update: true,
            can_restart: state == UpdateState::ReadyToRestart,
            unsupported_reason: None,
        };

        assert_eq!(super::TRAY_ID_UPDATES, "updates");
        assert_eq!(
            super::tray_update_label(&make(UpdateState::Idle, None)),
            "Check for updates…"
        );
        assert_eq!(
            super::tray_update_label(&make(UpdateState::UpToDate, Some("0.1.0"))),
            "Check for updates…"
        );
        assert_eq!(
            super::tray_update_label(&make(UpdateState::Checking, None)),
            "Checking for updates…"
        );
        assert_eq!(
            super::tray_update_label(&make(UpdateState::Available, Some("0.1.5"))),
            "Update available (v0.1.5)"
        );
        assert_eq!(
            super::tray_update_label(&make(UpdateState::Available, Some("v0.1.5"))),
            "Update available (v0.1.5)"
        );
        assert_eq!(
            super::tray_update_label(&make(UpdateState::Downloading, Some("0.1.5"))),
            "Downloading update…"
        );
        assert_eq!(
            super::tray_update_label(&make(UpdateState::Installing, Some("0.1.5"))),
            "Installing update…"
        );
        assert_eq!(
            super::tray_update_label(&make(UpdateState::ReadyToRestart, Some("0.1.5"))),
            "Restart to update (v0.1.5)"
        );
        assert_eq!(
            super::tray_update_label(&make(UpdateState::Unsupported, None)),
            "Check for updates…"
        );
        assert_eq!(
            super::tray_update_label(&make(UpdateState::Error, None)),
            "Check for updates…"
        );
    }

    #[test]
    fn hub_update_status_push_script_guards_origin_paths_and_escapes_payload() {
        use crate::updater::{UpdateState, UpdateStatus};

        let status = UpdateStatus {
            state: UpdateState::Available,
            current_version: "0.1.4".to_owned(),
            latest_version: Some("0.2.0".to_owned()),
            release_url: None,
            asset_name: None,
            checked_at_unix: Some(1_700_000_000),
            message: Some("Ready</script>\u{2028}now".to_owned()),
            error: None,
            can_self_update: true,
            can_restart: false,
            unsupported_reason: None,
        };
        let script =
            super::build_hub_update_status_push_script("https://hub.example.ts.net:7443", &status)
                .expect("push script");
        assert!(script.contains("var HUB_ORIGIN = \"https://hub.example.ts.net:7443\";"));
        assert!(script.contains("window !== window.top || window.location.origin !== HUB_ORIGIN"));
        assert!(script.contains("p.indexOf(\"/a/\") === 0"));
        assert!(script.contains("p.indexOf(\"/s/\") === 0"));
        assert!(script.contains("p.indexOf(\"/board/preview/\") === 0"));
        assert!(script.contains("if (!window.__MIXTAPE_DESKTOP__) return;"));
        assert!(script.contains("mixtape:desktop-update"));
        assert!(script.contains("\"latest_version\":\"0.2.0\""));
        assert!(!script.contains("</script>"));
        assert!(!script.contains('\u{2028}'));

        let escaped_origin_script = super::build_hub_update_status_push_script(
            "https://hub.example.ts.net/</script>\u{2028}\u{2029}",
            &status,
        )
        .expect("push script with special origin chars");
        assert!(!escaped_origin_script.contains("</script>"));
        assert!(!escaped_origin_script.contains('\u{2028}'));
        assert!(!escaped_origin_script.contains('\u{2029}'));
    }
}
