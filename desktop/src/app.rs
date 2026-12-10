//! The Tauri side: the window's commands, the tray icon and its menu, and closing the
//! window to the tray. Every command that runs something runs off the main thread.

use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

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
use crate::status::{self, Files, LinuxPasskeyHelperStatus, Snapshot, Status, T3OverlayStatus};
use crate::{agents, control_socket, install, services};
use crate::{browser, hub_window};

/// Single OS window hosting both isolated child webviews (`"main"` and `"hub"`).
pub const SHELL_LABEL: &str = "shell";
/// Local `"This machine"` / onboarding child webview inside [`SHELL_LABEL`].
pub const MAIN_LABEL: &str = "main";
/// Default logical window dimensions for the unified Mixtape Desktop app.
const DEFAULT_WIDTH: f64 = 1100.0;
const DEFAULT_HEIGHT: f64 = 760.0;
const MIN_WIDTH: f64 = 640.0;
const MIN_HEIGHT: f64 = 520.0;

/// Exact Tactile Studio canvas ground colors (`--ground` in `mixtape.css` & `desktop/ui/app.css`).
pub const LIGHT_GROUND: Color = Color(0xF5, 0xF2, 0xEB, 255);
pub const DARK_GROUND: Color = Color(0x0D, 0x0C, 0x10, 255);

/// Hub's exact `.rail` geometry and responsive breakpoints from `crates/mixtape-web/static/mixtape.css`.
pub const HUB_TRIM_HEIGHT: f64 = 3.0;
pub const HUB_RAIL_WIDE_WIDTH: f64 = 204.0;
pub const HUB_RAIL_MEDIUM_WIDTH: f64 = 184.0;
pub const HUB_MEDIUM_MAX_WIDTH: f64 = 1000.0;
pub const HUB_COMPACT_MAX_WIDTH: f64 = 720.0;
/// Compact top bar (`<= 720px`): 3px top trim + 48px `.rail-inner` + 1px `border-bottom`.
pub const HUB_COMPACT_BAR_HEIGHT: f64 = 52.0;

/// Safety timeout before hiding `"main"` if a Hub navigation is slow to finish loading.
const HIDE_MAIN_FALLBACK_DELAY: Duration = Duration::from_millis(350);

/// Post-layout resync intervals on Linux/Wayland so docked `"main"` tracks GTK3's
/// `WebviewContainer::size_allocate` after `GdkFrameClock` commits a resize or tile change.
#[cfg(target_os = "linux")]
const LINUX_POST_LAYOUT_DELAYS: [Duration; 2] =
    [Duration::from_millis(40), Duration::from_millis(80)];

/// Validated Hub appearance preference synced via `sync_hub_theme`.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum ThemeMode {
    #[default]
    System,
    Light,
    Dark,
}

impl ThemeMode {
    /// Parses a strictly allowlisted theme mode (`"system"`, `"light"`, `"dark"`).
    ///
    /// # Errors
    /// Rejects any value outside the three allowlisted strings.
    pub fn parse(raw: &str) -> Result<Self, String> {
        match raw {
            "system" => Ok(Self::System),
            "light" => Ok(Self::Light),
            "dark" => Ok(Self::Dark),
            _ => Err("Theme mode must be system, light, or dark.".to_owned()),
        }
    }

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::System => "system",
            Self::Light => "light",
            Self::Dark => "dark",
        }
    }
}

/// Resolves the Tactile Studio canvas background color for webviews and shell backing.
#[must_use]
pub const fn resolve_ground_color(mode: ThemeMode, system_theme: Option<Theme>) -> Color {
    match mode {
        ThemeMode::Light => LIGHT_GROUND,
        ThemeMode::Dark => DARK_GROUND,
        ThemeMode::System => match system_theme {
            Some(Theme::Dark) => DARK_GROUND,
            _ => LIGHT_GROUND,
        },
    }
}

/// Active layout bucket for `"main"`, synced to `body[data-dock-layout]` so `"main"`'s
/// padding matches Hub's parent-window breakpoints regardless of its docked pane width.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum DockLayout {
    #[default]
    Full,
    Wide,
    Medium,
    Compact,
}

/// Pure logical rectangle for child webview placement.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct LogicalRect {
    pub x: f64,
    pub y: f64,
    pub width: f64,
    pub height: f64,
}

impl From<LogicalRect> for tauri::Rect {
    fn from(r: LogicalRect) -> Self {
        Self {
            position: LogicalPosition::new(r.x, r.y).into(),
            size: LogicalSize::new(r.width, r.height).into(),
        }
    }
}

/// Computed placement for `"main"` inside `"shell"`.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct MainPlacement {
    pub docked: bool,
    pub layout: DockLayout,
    pub rect: LogicalRect,
}

/// Docked layout + synced theme snapshot sent to `"main"`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
pub struct ShellUiState {
    pub docked: bool,
    pub layout: DockLayout,
    pub theme: ThemeMode,
}

/// Computes `"main"`'s exact logical bounds given the logical room size `(room_w, room_h)`
/// of `"shell"` / GTK `WebviewContainer` and whether `"main"` is docked beside live `"hub"`.
#[must_use]
pub fn compute_main_placement(room_w: f64, room_h: f64, docked: bool) -> MainPlacement {
    let w = if room_w.is_finite() {
        room_w.max(1.0)
    } else {
        DEFAULT_WIDTH
    };
    let h = if room_h.is_finite() {
        room_h.max(1.0)
    } else {
        DEFAULT_HEIGHT
    };
    if !docked {
        return MainPlacement {
            docked: false,
            layout: DockLayout::Full,
            rect: LogicalRect {
                x: 0.0,
                y: 0.0,
                width: w,
                height: h,
            },
        };
    }
    if w > HUB_MEDIUM_MAX_WIDTH {
        MainPlacement {
            docked: true,
            layout: DockLayout::Wide,
            rect: LogicalRect {
                x: HUB_RAIL_WIDE_WIDTH,
                y: HUB_TRIM_HEIGHT,
                width: (w - HUB_RAIL_WIDE_WIDTH).max(1.0),
                height: (h - HUB_TRIM_HEIGHT).max(1.0),
            },
        }
    } else if w > HUB_COMPACT_MAX_WIDTH {
        MainPlacement {
            docked: true,
            layout: DockLayout::Medium,
            rect: LogicalRect {
                x: HUB_RAIL_MEDIUM_WIDTH,
                y: HUB_TRIM_HEIGHT,
                width: (w - HUB_RAIL_MEDIUM_WIDTH).max(1.0),
                height: (h - HUB_TRIM_HEIGHT).max(1.0),
            },
        }
    } else {
        MainPlacement {
            docked: true,
            layout: DockLayout::Compact,
            rect: LogicalRect {
                x: 0.0,
                y: HUB_COMPACT_BAR_HEIGHT,
                width: w,
                height: (h - HUB_COMPACT_BAR_HEIGHT).max(1.0),
            },
        }
    }
}

/// Converts a child webview's `bounds()` rect into logical `(width, height)` using `scale_factor`.
///
/// Works identically whether the backend reports `Size::Logical` (GTK3, macOS) or
/// `Size::Physical` (Windows, 2× `HiDPI`).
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
/// The event the window listens for to fetch the status again.
const STATUS_CHANGED: &str = "status-changed";

/// What every command shares.
#[derive(Debug)]
pub struct Shared {
    home: PathBuf,
    files: Files,
    syncing: AtomicBool,
    passkeys: Mutex<Option<Arc<PasskeyStore>>>,
    pending_pair: Mutex<Option<PairInput>>,
    /// Origin opened for local Hub passkey setup before this machine is paired.
    local_setup_origin: Mutex<Option<String>>,
    /// Hub sidebar theme choice mirrored to `"main"` and webview backing colors.
    hub_theme: Mutex<ThemeMode>,
    /// Whether `"main"` is currently displayed to the user.
    main_visible: AtomicBool,
    /// Whether `"main"` is currently docked beside live `"hub"`.
    main_docked: AtomicBool,
    /// Last applied layout bucket for `"main"`.
    main_layout: Mutex<DockLayout>,
    /// Last applied logical rect for `"main"` (deduplicates post-layout resync passes).
    main_rect: Mutex<Option<LogicalRect>>,
    /// Monotonic generation counters guaranteeing `"main"` is stacked above `"hub"`.
    hub_gen: AtomicU64,
    main_gen: AtomicU64,
    /// Zero-flash hide handshake when navigating from docked `"This machine"` back to a Hub tab.
    pending_hide_main: AtomicBool,
    hide_seq: AtomicU64,
    /// Coalescing sequence counter for Linux/Wayland post-layout resize resyncs.
    #[cfg(target_os = "linux")]
    resize_seq: AtomicU64,
    /// Last observed logical `WebviewContainer` room from `"hub"` on Linux/Wayland so undocking
    /// after an external unpair keeps a 1:1 CSD ratio instead of falling back to `inner_size`.
    #[cfg(target_os = "linux")]
    last_hub_room: Mutex<Option<(f64, f64)>>,
}

impl Shared {
    fn new(home: PathBuf, pending_pair: Option<PairInput>) -> Self {
        Self {
            files: Files::new(&home),
            home,
            syncing: AtomicBool::new(false),
            passkeys: Mutex::new(None),
            pending_pair: Mutex::new(pending_pair),
            local_setup_origin: Mutex::new(None),
            hub_theme: Mutex::new(ThemeMode::System),
            main_visible: AtomicBool::new(false),
            main_docked: AtomicBool::new(false),
            main_layout: Mutex::new(DockLayout::Full),
            main_rect: Mutex::new(None),
            hub_gen: AtomicU64::new(0),
            main_gen: AtomicU64::new(0),
            pending_hide_main: AtomicBool::new(false),
            hide_seq: AtomicU64::new(0),
            #[cfg(target_os = "linux")]
            resize_seq: AtomicU64::new(0),
            #[cfg(target_os = "linux")]
            last_hub_room: Mutex::new(None),
        }
    }

    fn set_main_rect(&self, rect: Option<LogicalRect>) {
        *self
            .main_rect
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = rect;
    }

    pub(crate) fn is_main_visible(&self) -> bool {
        self.main_visible.load(Ordering::SeqCst)
    }

    /// Cancels any armed hide handshake and invalidates in-flight fallback timers.
    fn cancel_pending_hide_main(&self) {
        self.pending_hide_main.store(false, Ordering::SeqCst);
        self.hide_seq.fetch_add(1, Ordering::SeqCst);
    }

    /// Records `"main"` as hidden immediately and invalidates in-flight fallback timers.
    fn mark_main_hidden(&self) {
        self.main_visible.store(false, Ordering::SeqCst);
        self.cancel_pending_hide_main();
    }

    /// Records `"main"` as visible and invalidates in-flight fallback timers.
    fn mark_main_shown(&self) {
        self.cancel_pending_hide_main();
        self.main_visible.store(true, Ordering::SeqCst);
    }

    /// Arms a zero-flash hide handshake when `"main"` is currently visible, returning its
    /// sequence number for the fallback timer, or `None` when `"main"` is already hidden.
    fn arm_hide_main(&self) -> Option<u64> {
        if !self.main_visible.load(Ordering::SeqCst) {
            return None;
        }
        let seq = self.hide_seq.fetch_add(1, Ordering::SeqCst).wrapping_add(1);
        self.pending_hide_main.store(true, Ordering::SeqCst);
        Some(seq)
    }

    /// Consumes an armed hide handshake on `PageLoadEvent::Finished`.
    fn consume_pending_hide_main(&self) -> bool {
        if self.pending_hide_main.swap(false, Ordering::SeqCst) {
            self.hide_seq.fetch_add(1, Ordering::SeqCst);
            self.main_visible.store(false, Ordering::SeqCst);
            return true;
        }
        false
    }

    /// Consumes an armed hide handshake from the fallback timer if no newer transition
    /// invalidated `seq`.
    fn consume_hide_main_if_seq(&self, seq: u64) -> bool {
        if self.hide_seq.load(Ordering::SeqCst) == seq
            && self.pending_hide_main.swap(false, Ordering::SeqCst)
        {
            self.main_visible.store(false, Ordering::SeqCst);
            return true;
        }
        false
    }

    fn replace_main_rect_if_changed(&self, rect: LogicalRect) -> bool {
        let mut guard = self
            .main_rect
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if *guard == Some(rect) {
            return false;
        }
        *guard = Some(rect);
        true
    }

    #[cfg(target_os = "linux")]
    fn cache_hub_room(&self, room: (f64, f64)) {
        *self
            .last_hub_room
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(room);
    }

    #[cfg(target_os = "linux")]
    fn cached_hub_room(&self) -> Option<(f64, f64)> {
        *self
            .last_hub_room
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    fn local_hub_url(&self) -> Option<String> {
        std::fs::read_to_string(self.home.join(".config/mixtape/hub.toml"))
            .ok()
            .and_then(|t| setup::read_public_url(&t))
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

    fn hub_theme(&self) -> ThemeMode {
        *self
            .hub_theme
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    fn set_hub_theme(&self, mode: ThemeMode) {
        *self
            .hub_theme
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = mode;
    }

    fn shell_ui_state(&self) -> ShellUiState {
        ShellUiState {
            docked: self.main_docked.load(Ordering::SeqCst),
            layout: *self
                .main_layout
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner),
            theme: self.hub_theme(),
        }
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
    fn snapshot(&self) -> Snapshot {
        Snapshot::read(&self.files)
    }

    fn mxtp(&self) -> Option<PathBuf> {
        process::find_tool(&self.home, "mxtp")
    }

    fn t3_overlay_status(
        &self,
        snap: &Snapshot,
        mxtp: Option<&PathBuf>,
    ) -> Option<T3OverlayStatus> {
        if !self.home.join(".t3/userdata").is_dir() {
            return None;
        }
        if let Some(bin) = mxtp {
            let out = process::run(
                bin,
                &["t3-overlay", "status", "--json"],
                Duration::from_secs(5),
                &[],
            );
            if out.ok
                && let Ok(parsed) = serde_json::from_str::<T3OverlayStatus>(out.text.trim())
            {
                return Some(parsed);
            }
        }
        let t3_cfg = snap.pairing.as_ref().map_or_default(|p| p.t3.clone());
        Some(T3OverlayStatus::fallback(&t3_cfg))
    }

    fn status(&self) -> Status {
        let snap = self.snapshot();
        let mxtp = self.mxtp();
        let version = mxtp.as_ref().and_then(|m| {
            let out = process::run(m, &["--version"], Duration::from_secs(5), &[]);
            out.ok.then(|| out.text.trim().to_owned())
        });
        let t3_overlay = self.t3_overlay_status(&snap, mxtp.as_ref());
        let linux_passkey_helper = {
            let installed = crate::linux_helper::is_helper_installed();
            let can_install = crate::linux_helper::can_install_linux_helper();
            (installed || can_install).then_some(LinuxPasskeyHelperStatus {
                installed,
                can_install,
            })
        };
        snap.status(
            self.syncing.load(Ordering::SeqCst),
            agents::detect(&self.home),
            version,
            mxtp.is_some(),
            services::check(&self.home),
            t3_overlay,
        )
        .with_linux_passkey_helper(linux_passkey_helper)
    }

    /// Runs mxtp with the token blanked out of what it prints.
    fn run_mxtp(&self, args: &[&str], limit: Duration) -> RunOutput {
        let Some(bin) = self.mxtp() else {
            return RunOutput::failed(
                "mxtp isn't installed for this login. Run the hub's install command in a terminal first.",
            );
        };
        let snap = self.snapshot();
        let token = snap.token().unwrap_or_default().to_owned();
        let out = process::run(&bin, args, limit, &[&token]);
        // Pairing writes a new token; blank that one too.
        let after = self.snapshot();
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

/// The tray menu items whose text or state changes.
struct TrayItems {
    status: MenuItem<Wry>,
    hub: MenuItem<Wry>,
    sync: MenuItem<Wry>,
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

#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands State by value.
fn take_pending_pair(shared: State<'_, Handles>) -> Option<PairInput> {
    shared
        .pending_pair
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .take()
}

async fn blocking<T: Send + 'static>(f: impl FnOnce() -> T + Send + 'static) -> Result<T, String> {
    tauri::async_runtime::spawn_blocking(f)
        .await
        .map_err(|e| e.to_string())
}

#[tauri::command]
async fn get_status(shared: State<'_, Handles>) -> Result<Status, String> {
    let s = Arc::clone(&shared);
    blocking(move || s.status()).await
}

#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands State by value.
fn get_shell_state(shared: State<'_, Handles>) -> ShellUiState {
    shared.shell_ui_state()
}

/// Strictly-scoped theme-sync bridge called from `"hub"` when the user switches
/// `[System | Light | Dark]` in the real Hub sidebar.
#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands commands owned values.
fn sync_hub_theme(
    app: AppHandle,
    webview: Webview,
    shared: State<'_, Handles>,
    mode: String,
) -> Result<(), String> {
    hub_window::verify_hub_ipc(&webview).map_err(|e| e.to_string())?;
    let parsed = ThemeMode::parse(&mode)?;
    shared.set_hub_theme(parsed);
    apply_ground_colors(&app);
    let _ = app.emit_to(MAIN_LABEL, "hub-theme", parsed.as_str());
    Ok(())
}

#[tauri::command]
#[allow(clippy::needless_pass_by_value)] // Tauri hands commands owned values.
fn parse_pair_input(text: String) -> Result<PairInput, String> {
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
    shared: State<'_, Handles>,
    hub: String,
    code: String,
    machine: String,
) -> Result<PairResult, String> {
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
async fn sync_now(app: AppHandle) -> Result<RunOutput, String> {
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
async fn cli_status(shared: State<'_, Handles>) -> Result<RunOutput, String> {
    let s = Arc::clone(&shared);
    blocking(move || s.run_mxtp(&["status"], STATUS_LIMIT)).await
}

/// Reveals the `hub` child webview inside the single OS window and hides the `main`
/// child webview with zero OS window hide/show flash.
#[tauri::command]
async fn open_hub(app: AppHandle) -> Result<(), String> {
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
    shared: State<'_, Handles>,
    path: String,
) -> Result<(), String> {
    let snap = shared.snapshot();
    let Some(url) = snap.hub_url() else {
        reset_hub_if_unpaired(&app, None);
        return Err("This machine isn't paired with a hub yet.".to_owned());
    };
    hub_window::show_path(&app, &url, snap.client_id(), &path)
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
    shared: State<'_, Handles>,
    role: String,
    enabled: bool,
) -> Result<RunOutput, String> {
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
async fn sync_cookies_now(app: AppHandle, shared: State<'_, Handles>) -> Result<RunOutput, String> {
    let s = Arc::clone(&shared);
    let out = blocking(move || friendly_cookie_output(s.run_mxtp(&["cookies", "sync"], RUN_LIMIT)))
        .await?;
    changed(&app);
    Ok(out)
}

#[tauri::command]
async fn launch_cookie_browser(
    app: AppHandle,
    shared: State<'_, Handles>,
) -> Result<RunOutput, String> {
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
    shared: State<'_, Handles>,
    enabled: bool,
) -> Result<RunOutput, String> {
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

#[tauri::command]
async fn hub_setup_checks(shared: State<'_, Handles>) -> Result<HubSetup, String> {
    let s = Arc::clone(&shared);
    blocking(move || setup::check(&s.home)).await
}

#[tauri::command]
async fn open_hub_first_run(app: AppHandle, shared: State<'_, Handles>) -> Result<(), String> {
    let s = Arc::clone(&shared);
    let (origin, setup_path) = blocking(move || setup::first_run_setup_path(&s.home)).await??;
    shared.set_local_setup_origin(Some(origin.clone()));
    if hub_window::show_path(&app, &origin, None, &setup_path).is_ok() {
        Ok(())
    } else {
        shared.set_local_setup_origin(None);
        browser::open(&format!("{origin}{setup_path}"))
    }
}

#[cfg(target_os = "linux")]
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
    shared: State<'_, Handles>,
    request: HubInitRequest,
) -> Result<HubInitResult, String> {
    if !cfg!(target_os = "linux") {
        return Err(
            "Setting up a Hub directly is supported on Linux only. Pair this computer with your Linux Hub instead."
                .to_owned(),
        );
    }
    #[cfg(not(target_os = "linux"))]
    {
        let _ = (app, shared, request);
        unreachable!()
    }
    #[cfg(target_os = "linux")]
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
    let provider = TauriPinProvider::new(app);
    blocking(move || {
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
    let provider = TauriPinProvider::new(app);
    blocking(move || {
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
    // Strictly scoped: callable ONLY from the local `main` ("This machine") window or the
    // origin-verified `hub` window. Takes ZERO untrusted paths or arguments from JS.
    let origin = if webview.label() == "main" {
        shared.snapshot().hub_url()
    } else {
        Some(hub_window::verify_hub_ipc(&webview).map_err(|e| e.to_ipc_payload())?)
    };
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
    let mode = app.state::<Handles>().hub_theme();
    let system_theme = app.get_window(SHELL_LABEL).and_then(|w| w.theme().ok());
    resolve_ground_color(mode, system_theme)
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

/// Records that a fresh `"hub"` child webview was just attached to `"shell"`, advancing
/// its z-order generation so [`ensure_main_above_hub`] keeps `"main"` stacked above it.
pub(crate) fn record_hub_created(app: &AppHandle) {
    app.state::<Handles>()
        .hub_gen
        .fetch_add(1, Ordering::SeqCst);
}

/// Preferred logical size when attaching a sibling child webview (`"hub"`) inside `"shell"`.
///
/// Prefers an existing full-room webview's logical bounds when available so `"hub"` matches
/// GTK's `WebviewContainer` dimensions 1:1 even under Wayland CSD, falling back to
/// [`shell_logical_size`].
pub(crate) fn child_logical_size(app: &AppHandle, shell: &Window) -> (f64, f64) {
    if let Ok(sf) = shell.scale_factor() {
        if let Some(hub_wv) = app.get_webview(hub_window::LABEL)
            && let Ok(bounds) = hub_wv.bounds()
            && let Some(room) = room_logical_size_from_bounds(bounds, sf)
        {
            #[cfg(target_os = "linux")]
            app.state::<Handles>().cache_hub_room(room);
            return room;
        }
        let shared = app.state::<Handles>();
        if !shared.main_docked.load(Ordering::SeqCst)
            && let Some(main_wv) = app.get_webview(MAIN_LABEL)
            && let Ok(bounds) = main_wv.bounds()
            && let Some(room) = room_logical_size_from_bounds(bounds, sf)
        {
            return room;
        }
    }
    shell_logical_size(shell)
}

/// Selects the authoritative logical room on Linux/Wayland without trusting a docked
/// `"main"`'s narrower bounds when `"hub"` has been closed.
#[cfg(any(target_os = "linux", test))]
#[must_use]
fn select_linux_room(
    hub_room: Option<(f64, f64)>,
    main_room: Option<(f64, f64)>,
    main_docked: bool,
    cached_hub_room: Option<(f64, f64)>,
    shell_room: (f64, f64),
) -> (f64, f64) {
    if let Some(room) = hub_room {
        return room;
    }
    if !main_docked && let Some(room) = main_room {
        return room;
    }
    cached_hub_room.unwrap_or(shell_room)
}

/// Logical room size for placing `"main"` inside `"shell"`.
///
/// On Linux/Wayland, prefers `"hub"`'s `bounds()` (which tracks GTK's CSD-adjusted
/// `WebviewContainer` room 1:1), falling back to an undocked `"main"`'s bounds or the last
/// cached `WebviewContainer` room so external unpairs never inflate `auto_resize` ratios
/// above `1.0`. On macOS/Windows, uses `shell_logical_size` directly so resize events never
/// lag behind a `bounds()` round-trip.
fn room_logical_size_for_main(app: &AppHandle, shell: &Window) -> (f64, f64) {
    #[cfg(target_os = "linux")]
    {
        let shared = app.state::<Handles>();
        let sf = shell.scale_factor().ok();
        let hub_room = sf.and_then(|sf| {
            let hub_wv = app.get_webview(hub_window::LABEL)?;
            let room = room_logical_size_from_bounds(hub_wv.bounds().ok()?, sf)?;
            shared.cache_hub_room(room);
            Some(room)
        });
        let main_docked = shared.main_docked.load(Ordering::SeqCst);
        let main_room = if main_docked {
            None
        } else {
            sf.and_then(|sf| {
                let main_wv = app.get_webview(MAIN_LABEL)?;
                room_logical_size_from_bounds(main_wv.bounds().ok()?, sf)
            })
        };
        select_linux_room(
            hub_room,
            main_room,
            main_docked,
            shared.cached_hub_room(),
            shell_logical_size(shell),
        )
    }
    #[cfg(not(target_os = "linux"))]
    {
        let _ = app;
        shell_logical_size(shell)
    }
}

/// Captures `"hub"`'s current logical `WebviewContainer` room before closing `"hub"` on Linux.
#[cfg(target_os = "linux")]
fn snapshot_hub_room(app: &AppHandle) {
    if let (Some(shell), Some(hub_wv)) = (
        app.get_window(SHELL_LABEL),
        app.get_webview(hub_window::LABEL),
    ) && let (Ok(sf), Ok(bounds)) = (shell.scale_factor(), hub_wv.bounds())
        && let Some(room) = room_logical_size_from_bounds(bounds, sf)
    {
        app.state::<Handles>().cache_hub_room(room);
    }
}

/// Schedules a coalesced post-layout resync on Linux/Wayland (`~40ms` and `~120ms` after
/// `Resized` / `ScaleFactorChanged` / docking) so docked `"main"` always snaps to GTK3's
/// final `WebviewContainer::size_allocate` bounds after `GdkFrameClock` commits.
#[cfg(target_os = "linux")]
fn schedule_linux_post_layout_resync(app: &AppHandle) {
    let seq = app
        .state::<Handles>()
        .resize_seq
        .fetch_add(1, Ordering::SeqCst)
        .wrapping_add(1);
    let app_now = app.clone();
    let _ = app.run_on_main_thread(move || {
        if app_now.state::<Handles>().resize_seq.load(Ordering::SeqCst) == seq
            && let Some(s) = app_now.get_window(SHELL_LABEL)
        {
            sync_main_bounds_for_shell(&s);
        }
    });
    let app_delayed = app.clone();
    std::thread::spawn(move || {
        for delay in LINUX_POST_LAYOUT_DELAYS {
            std::thread::sleep(delay);
            if app_delayed
                .state::<Handles>()
                .resize_seq
                .load(Ordering::SeqCst)
                != seq
            {
                return;
            }
            let app_tick = app_delayed.clone();
            let _ = app_delayed.run_on_main_thread(move || {
                if app_tick
                    .state::<Handles>()
                    .resize_seq
                    .load(Ordering::SeqCst)
                    == seq
                    && let Some(s) = app_tick.get_window(SHELL_LABEL)
                {
                    sync_main_bounds_for_shell(&s);
                }
            });
        }
    });
}

fn emit_dock_state(app: &AppHandle) {
    let state = app.state::<Handles>().shell_ui_state();
    let _ = app.emit_to(MAIN_LABEL, "dock-state", state);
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

/// Shows the `"main"` child webview widget while keeping it excluded from GTK3's
/// top-level `window.show_all()` on Linux (`gtk_widget_show` ignores `no_show_all`).
fn show_main_webview_widget(wv: &Webview) {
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

/// Hides the `"main"` child webview widget and marks it `no_show_all` on Linux so a
/// queued `tao` `Window::show()` (`window.show_all()`) can never unhide it.
fn hide_main_webview_widget(wv: &Webview) {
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

/// Returns whether `"main"` is currently shown to the user.
pub(crate) fn is_main_visible(app: &AppHandle) -> bool {
    app.state::<Handles>().is_main_visible()
}

fn build_main_webview(
    app: &AppHandle,
    shell: &Window,
    placement: MainPlacement,
) -> tauri::Result<Webview> {
    let bg = current_ground_color(app);
    let mut builder =
        WebviewBuilder::new(MAIN_LABEL, WebviewUrl::App("index.html".into())).background_color(bg);
    if !placement.docked {
        builder = builder.auto_resize();
    }
    let wv = shell.add_child(
        builder,
        LogicalPosition::new(placement.rect.x, placement.rect.y),
        LogicalSize::new(placement.rect.width, placement.rect.height),
    )?;
    #[cfg(target_os = "linux")]
    protect_main_webview_from_show_all(&wv);
    let shared = app.state::<Handles>();
    let target_gen = shared.hub_gen.load(Ordering::SeqCst).saturating_add(1);
    shared.main_gen.store(target_gen, Ordering::SeqCst);
    shared.set_main_rect(Some(placement.rect));
    Ok(wv)
}

/// Ensures `"main"` exists and is stacked strictly ABOVE `"hub"` in child z-order (both
/// GTK3 `gtk::Fixed` and macOS `NSView` paint later children on top of earlier children).
pub(crate) fn ensure_main_above_hub(app: &AppHandle, shell: &Window) -> Option<Webview> {
    let shared = app.state::<Handles>();
    let hub_gen = shared.hub_gen.load(Ordering::SeqCst);
    if let Some(existing) = app.get_webview(MAIN_LABEL) {
        if shared.main_gen.load(Ordering::SeqCst) > hub_gen {
            return Some(existing);
        }
        // `"main"` was created before `"hub"` (for example during unpaired first-run).
        // Recreate it once AFTER `"hub"` so `"main"` always renders on top when docked.
        // Pending pair state lives in Rust `Shared`, not in JS.
        let _ = existing.close();
    }
    let has_hub = app.get_webview(hub_window::LABEL).is_some();
    let (room_w, room_h) = room_logical_size_for_main(app, shell);
    let placement = compute_main_placement(room_w, room_h, has_hub);
    shared.main_docked.store(placement.docked, Ordering::SeqCst);
    *shared
        .main_layout
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner) = placement.layout;
    build_main_webview(app, shell, placement).ok()
}

/// Syncs one child webview's logical bounds to `"shell"` on non-Linux platforms.
///
/// On Linux/Wayland, GTK's `WebviewContainer` + `.auto_resize()` owns `"hub"`'s full-room
/// bounds so calling `set_bounds(shell.inner_size())` on `"hub"` is skipped there.
pub(crate) fn sync_webview_to_shell(shell: &Window, wv: &Webview) {
    #[cfg(not(target_os = "linux"))]
    if let Some(bounds) = shell_inner_bounds(shell) {
        let _ = wv.set_bounds(bounds);
    }
    #[cfg(target_os = "linux")]
    let _ = (shell, wv);
}

/// Re-computes and applies `"main"`'s docked (or undocked full-room) bounds inside `"shell"`.
fn sync_main_bounds_for_shell(shell: &Window) {
    let app = shell.app_handle();
    let Some(main_wv) = app.get_webview(MAIN_LABEL) else {
        return;
    };
    let shared = app.state::<Handles>();
    let docked =
        shared.main_docked.load(Ordering::SeqCst) && app.get_webview(hub_window::LABEL).is_some();

    if !docked {
        #[cfg(not(target_os = "linux"))]
        if let Some(bounds) = shell_inner_bounds(shell) {
            let _ = main_wv.set_bounds(bounds);
        }
        return;
    }

    let (room_w, room_h) = room_logical_size_for_main(app, shell);
    let placement = compute_main_placement(room_w, room_h, true);
    if shared.replace_main_rect_if_changed(placement.rect) {
        let _ = main_wv.set_bounds(placement.rect.into());
    }

    let prev_layout = {
        let mut guard = shared
            .main_layout
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        std::mem::replace(&mut *guard, placement.layout)
    };
    if prev_layout != placement.layout {
        emit_dock_state(app);
    }
}

/// Hides the local `"main"` child webview immediately and clears any pending hide timer.
///
/// If `"main"` has not been created yet, this updates the visibility state without eagerly
/// building `"main"`.
pub(crate) fn hide_main_webview(app: &AppHandle) {
    app.state::<Handles>().mark_main_hidden();
    if let Some(wv) = app.get_webview(MAIN_LABEL) {
        hide_main_webview_widget(&wv);
    }
}

/// Arms zero-flash hiding of `"main"` when `"hub"` begins navigating away from
/// `/_desktop/this-machine` to any real Hub page.
///
/// `"main"` hides immediately in `on_page_load(PageLoadEvent::Finished)`, with a 350ms
/// fallback timer so slow pages never feel unresponsive.
pub(crate) fn schedule_hide_main_on_hub_load(app: &AppHandle) {
    let Some(seq) = app.state::<Handles>().arm_hide_main() else {
        return;
    };
    let app_fallback = app.clone();
    std::thread::spawn(move || {
        std::thread::sleep(HIDE_MAIN_FALLBACK_DELAY);
        // Serialize the sequence check, state transition, and webview hide/focus strictly
        // on the main thread so a rapid click back to `"This machine"` cannot race with it.
        let app_main = app_fallback.clone();
        let _ = app_fallback.run_on_main_thread(move || {
            if app_main.state::<Handles>().consume_hide_main_if_seq(seq) {
                if let Some(main_wv) = app_main.get_webview(MAIN_LABEL) {
                    hide_main_webview_widget(&main_wv);
                }
                if let Some(hub_wv) = app_main.get_webview(hub_window::LABEL) {
                    let _ = hub_wv.set_focus();
                }
            }
        });
    });
}

/// Consumes an armed hide request when `"hub"` finishes loading a real Hub page.
/// Returns `true` if `"main"` was just hidden and `"hub"` should take focus.
pub(crate) fn finish_pending_hide_main(app: &AppHandle) -> bool {
    if app.state::<Handles>().consume_pending_hide_main() {
        if let Some(main_wv) = app.get_webview(MAIN_LABEL) {
            hide_main_webview_widget(&main_wv);
        }
        return true;
    }
    false
}

/// Docks and reveals `"main"` over the content pane of live `"hub"` (leaving `"hub"` visible
/// so the single real Hub sidebar stays live, untouched, and flash-free).
pub(crate) fn dock_main_over_hub(app: &AppHandle, focus_cookies: bool) {
    let Some(shell) = present_shell(app) else {
        return;
    };
    let shared = app.state::<Handles>();
    shared.cancel_pending_hide_main();

    if app.get_webview(hub_window::LABEL).is_none() {
        show_main_undocked(app, &shell, focus_cookies);
        return;
    }

    let Some(main_wv) = ensure_main_above_hub(app, &shell) else {
        return;
    };
    let (room_w, room_h) = room_logical_size_for_main(app, &shell);
    let placement = compute_main_placement(room_w, room_h, true);
    shared.main_docked.store(true, Ordering::SeqCst);
    shared.mark_main_shown();
    *shared
        .main_layout
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner) = placement.layout;

    let _ = main_wv.set_auto_resize(false);
    shared.set_main_rect(Some(placement.rect));
    let _ = main_wv.set_bounds(placement.rect.into());
    let _ = main_wv.set_background_color(Some(current_ground_color(app)));
    emit_dock_state(app);
    if focus_cookies {
        let _ = app.emit_to(MAIN_LABEL, "focus-cookies", ());
    } else {
        let _ = app.emit_to(MAIN_LABEL, "show-dashboard", ());
    }
    show_main_webview_widget(&main_wv);
    let _ = main_wv.set_focus();

    #[cfg(target_os = "linux")]
    schedule_linux_post_layout_resync(app);
}

/// Reveals `"main"` across the full window (unpaired onboarding or offline fallback when
/// `"hub"` is not active).
fn show_main_undocked(app: &AppHandle, shell: &Window, focus_cookies: bool) {
    let shared = app.state::<Handles>();
    shared.cancel_pending_hide_main();

    // Resolve the full room BEFORE clearing `main_docked` so Linux falls through to
    // `cached_hub_room()` rather than reading `"main"`'s narrower docked bounds.
    let (room_w, room_h) = room_logical_size_for_main(app, shell);
    let was_docked = shared.main_docked.swap(false, Ordering::SeqCst);
    let placement = compute_main_placement(room_w, room_h, false);
    *shared
        .main_layout
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner) = DockLayout::Full;

    // On Linux/Wayland, only enable `auto_resize` when the room came from a real
    // `WebviewContainer` measurement (never raw CSD `shell.inner_size()`), avoiding ratios > 1.0.
    #[cfg(target_os = "linux")]
    let enable_auto_resize = !(was_docked && shared.cached_hub_room().is_none());
    #[cfg(not(target_os = "linux"))]
    let enable_auto_resize = {
        let _ = was_docked;
        true
    };

    let main_wv = if let Some(wv) = app.get_webview(MAIN_LABEL) {
        shared.set_main_rect(Some(placement.rect));
        let _ = wv.set_bounds(placement.rect.into());
        let _ = wv.set_auto_resize(enable_auto_resize);
        wv
    } else if let Ok(wv) = build_main_webview(app, shell, placement) {
        wv
    } else {
        return;
    };

    shared.mark_main_shown();
    let _ = main_wv.set_background_color(Some(current_ground_color(app)));
    emit_dock_state(app);
    if focus_cookies {
        let _ = app.emit_to(MAIN_LABEL, "focus-cookies", ());
    } else {
        let _ = app.emit_to(MAIN_LABEL, "show-dashboard", ());
    }
    show_main_webview_widget(&main_wv);
    let _ = main_wv.set_focus();
}

/// Opens `"This machine"` — docked beside the live Hub sidebar when paired, or full-window
/// when unpaired / when `"hub"` is unavailable.
pub(crate) fn show_this_machine(app: &AppHandle, focus_cookies: bool) {
    let snap = app.state::<Handles>().snapshot();
    if let Some(url) = snap.hub_url()
        && hub_window::ensure_on_this_machine(app, &url, snap.client_id()).is_ok()
    {
        dock_main_over_hub(app, focus_cookies);
        return;
    }
    if let Some(shell) = present_shell(app) {
        show_main_undocked(app, &shell, focus_cookies);
    }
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
        #[cfg(target_os = "linux")]
        snapshot_hub_room(app);
        shared.set_local_setup_origin(None);
        hub_window::reset(app);
        if app
            .get_window(SHELL_LABEL)
            .is_some_and(|shell| shell.is_visible().unwrap_or(false))
        {
            show_window(app);
        }
    }
}

/// Shows the `hub` child webview; returns `false` when there's no paired hub to show.
fn show_hub(app: &AppHandle) -> bool {
    let snap = app.state::<Handles>().snapshot();
    let Some(url) = snap.hub_url() else {
        reset_hub_if_unpaired(app, None);
        return false;
    };
    if let Err(e) = hub_window::show(app, &url, snap.client_id()) {
        eprintln!("mixtape: couldn't open the hub view: {e}");
        return false;
    }
    true
}

/// Shows the hub once paired, else the local onboarding/dashboard webview.
fn show_mixtape(app: &AppHandle) {
    if !show_hub(app) {
        show_window(app);
    }
}

/// Opens a validated relative hub path (or default hub view for `"/"`) in the running
/// desktop app, falling back to `"This machine"` if this machine isn't paired yet.
fn open_hub_path_or_default(app: &AppHandle, path: &str) {
    if path == hub_window::THIS_MACHINE_PATH {
        show_this_machine(app, false);
        return;
    }
    if path == "/" {
        show_mixtape(app);
        return;
    }
    let snap = app.state::<Handles>().snapshot();
    let Some(url) = snap.hub_url() else {
        reset_hub_if_unpaired(app, None);
        show_window(app);
        return;
    };
    if let Err(e) = hub_window::show_path(app, &url, snap.client_id(), path) {
        eprintln!("mixtape: couldn't open hub path {path:?}: {e}");
        show_mixtape(app);
    }
}

/// Reveals the local `"main"` (`"This machine"`) child webview inside the single OS window,
/// docked over `"hub"` when paired or full-window when unpaired.
pub(crate) fn show_window(app: &AppHandle) {
    show_this_machine(app, false);
}

fn refresh_tray(app: &AppHandle) {
    let shared = app.state::<Handles>();
    let snap = shared.snapshot();
    let hub = snap.hub_url();
    reset_hub_if_unpaired(app, hub.as_deref());
    let (Some(items), Some(tray)) = (app.try_state::<TrayItems>(), app.tray_by_id("main")) else {
        return;
    };
    let syncing = shared.syncing.load(Ordering::SeqCst);
    let headline = snap.headline(syncing);
    let host = hub.as_deref().map(status::display_host);
    let machine = snap.pairing.as_ref().map(|p| p.machine.clone());
    let key = format!("{headline}|{host:?}|{machine:?}|{syncing}");
    let mut last = items
        .last
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    if *last == key {
        return;
    }
    *last = key;
    let _ = items.status.set_text(&headline);
    let _ = items.hub.set_enabled(hub.is_some());
    let _ = items.sync.set_enabled(snap.paired() && !syncing);
    let _ = items
        .sync
        .set_text(if syncing { "Syncing…" } else { "Sync now" });
    let _ = tray.set_tooltip(Some(status::tooltip(
        &headline,
        machine.as_deref(),
        host.as_deref(),
    )));
}

fn build_tray(app: &AppHandle) -> tauri::Result<()> {
    let status = MenuItem::with_id(app, "status", "Mixtape", false, None::<&str>)?;
    let hub = MenuItem::with_id(app, "hub", "Open Mixtape in browser", false, None::<&str>)?;
    let open = MenuItem::with_id(app, "open", "Open Mixtape", true, None::<&str>)?;
    let machine = MenuItem::with_id(app, "machine", "This machine", true, None::<&str>)?;
    let sync = MenuItem::with_id(app, "sync", "Sync now", false, None::<&str>)?;
    let quit = MenuItem::with_id(app, "quit", "Quit Mixtape", true, None::<&str>)?;
    let menu = Menu::with_items(
        app,
        &[
            &status,
            &PredefinedMenuItem::separator(app)?,
            &open,
            &machine,
            &hub,
            &sync,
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
            "open" => show_mixtape(app),
            "machine" => show_this_machine(app, false),
            "hub" => {
                let url = app.state::<Handles>().snapshot().hub_url();
                if let Some(url) = url {
                    let _ = browser::open(&url);
                }
            }
            "sync" => {
                let app = app.clone();
                std::thread::spawn(move || {
                    let _ = run_sync(&app);
                });
            }
            "quit" => app.exit(0),
            _ => {}
        })
        .build(app)?;
    app.manage(TrayItems {
        status,
        hub,
        sync,
        last: Mutex::new(String::new()),
    });
    refresh_tray(app);
    Ok(())
}

/// Builds the single OS window (`"shell"`). Child webviews (`"hub"` bottom, `"main"` top)
/// are attached lazily in z-order so `"main"` always paints above `"hub"` when docked.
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
    let bg = resolve_ground_color(ThemeMode::System, shell.theme().ok());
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
            show_window(app);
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
            if let Some(hub_wv) = window.app_handle().get_webview(hub_window::LABEL) {
                sync_webview_to_shell(window, &hub_wv);
            }
            sync_main_bounds_for_shell(window);
            #[cfg(target_os = "linux")]
            schedule_linux_post_layout_resync(window.app_handle());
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

    let shared: Handles = Arc::new(Shared::new(home, initial_pending_pair));
    let startup_cmd = requested_cmd;

    #[cfg(unix)]
    let listener_slot = Mutex::new(control_listener);

    let app = tauri::Builder::default()
        .manage(shared)
        .invoke_handler(tauri::generate_handler![
            get_status,
            get_shell_state,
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
            hub_setup_checks,
            open_hub_first_run,
            setup_local_hub,
            passkey_status,
            passkey_create,
            passkey_get,
            install_linux_passkey_helper,
            sync_hub_theme,
            passkey_prompt_info,
            passkey_prompt_submit,
            passkey_prompt_cancel,
        ])
        .setup(move |app| {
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
                control_socket::spawn_command_listener(listener, move |cmd| {
                    handle_control_command(&control_handle, cmd);
                });
            }

            spawn_tray_poller(app.handle().clone());
            Ok(())
        })
        .on_window_event(handle_window_event)
        .build(tauri::generate_context!())
        .expect("Mixtape's window to start");

    app.run(move |app_handle, event| match event {
        RunEvent::Exit => control_guard.cleanup(),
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
    use tauri::{LogicalPosition, LogicalSize, PhysicalPosition, PhysicalSize, Rect, Theme};

    use super::{
        DARK_GROUND, DockLayout, HUB_COMPACT_BAR_HEIGHT, HUB_RAIL_MEDIUM_WIDTH,
        HUB_RAIL_WIDE_WIDTH, HUB_TRIM_HEIGHT, LIGHT_GROUND, LogicalRect, MainPlacement, ThemeMode,
        compute_main_placement, resolve_ground_color, room_logical_size_from_bounds,
        should_reset_hub,
    };

    #[test]
    fn compute_main_placement_handles_wide_medium_compact_and_undocked() {
        // Wide desktop (> 1000px): docks at x=204, y=3 (preserving Hub's single continuous 3px trim).
        assert_eq!(
            compute_main_placement(1100.0, 760.0, true),
            MainPlacement {
                docked: true,
                layout: DockLayout::Wide,
                rect: LogicalRect {
                    x: HUB_RAIL_WIDE_WIDTH,
                    y: HUB_TRIM_HEIGHT,
                    width: 896.0,
                    height: 757.0,
                },
            }
        );
        assert_eq!(
            compute_main_placement(1001.0, 700.0, true).layout,
            DockLayout::Wide
        );

        // Medium desktop (720px < w <= 1000px): Hub rail narrows to 184px.
        assert_eq!(
            compute_main_placement(1000.0, 700.0, true),
            MainPlacement {
                docked: true,
                layout: DockLayout::Medium,
                rect: LogicalRect {
                    x: HUB_RAIL_MEDIUM_WIDTH,
                    y: HUB_TRIM_HEIGHT,
                    width: 816.0,
                    height: 697.0,
                },
            }
        );
        assert_eq!(
            compute_main_placement(721.0, 600.0, true).layout,
            DockLayout::Medium
        );

        // Compact (<= 720px): Hub collapses to top horizontal bar (3px trim + 48px bar + 1px border = 52px).
        assert_eq!(
            compute_main_placement(720.0, 640.0, true),
            MainPlacement {
                docked: true,
                layout: DockLayout::Compact,
                rect: LogicalRect {
                    x: 0.0,
                    y: HUB_COMPACT_BAR_HEIGHT,
                    width: 720.0,
                    height: 588.0,
                },
            }
        );
        assert_eq!(
            compute_main_placement(640.0, 520.0, true),
            MainPlacement {
                docked: true,
                layout: DockLayout::Compact,
                rect: LogicalRect {
                    x: 0.0,
                    y: HUB_COMPACT_BAR_HEIGHT,
                    width: 640.0,
                    height: 468.0,
                },
            }
        );

        // Undocked (unpaired or offline fallback): full window at (0, 0).
        assert_eq!(
            compute_main_placement(1100.0, 760.0, false),
            MainPlacement {
                docked: false,
                layout: DockLayout::Full,
                rect: LogicalRect {
                    x: 0.0,
                    y: 0.0,
                    width: 1100.0,
                    height: 760.0,
                },
            }
        );
    }

    #[test]
    fn room_logical_size_handles_logical_and_physical_2x_hidpi_bounds() {
        // Logical bounds (GTK3 / macOS) stay exact logical pixels regardless of 2x HiDPI scale.
        let logical_bounds = Rect {
            position: LogicalPosition::new(0.0, 0.0).into(),
            size: LogicalSize::new(1100.0, 760.0).into(),
        };
        assert_eq!(
            room_logical_size_from_bounds(logical_bounds, 2.0),
            Some((1100.0, 760.0))
        );

        // Physical bounds (Windows / HiDPI) divide cleanly by 2.0 scale factor.
        let physical_2x = Rect {
            position: PhysicalPosition::new(0, 0).into(),
            size: PhysicalSize::new(2200, 1520).into(),
        };
        let (w, h) = room_logical_size_from_bounds(physical_2x, 2.0).unwrap();
        assert!((w - 1100.0).abs() < f64::EPSILON);
        assert!((h - 760.0).abs() < f64::EPSILON);
        let placed = compute_main_placement(w, h, true);
        assert_eq!(placed.layout, DockLayout::Wide);
        assert_eq!(placed.rect.x, 204.0);
        assert_eq!(placed.rect.width, 896.0);

        // Unallocated 1x1 GTK placeholder or invalid scale factors are rejected.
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
    fn theme_mode_accepts_only_allowlisted_modes_and_resolves_ground_colors() {
        assert_eq!(ThemeMode::parse("system"), Ok(ThemeMode::System));
        assert_eq!(ThemeMode::parse("light"), Ok(ThemeMode::Light));
        assert_eq!(ThemeMode::parse("dark"), Ok(ThemeMode::Dark));
        for bad in ["", "auto", "Dark", "LIGHT", "system ", "<script>"] {
            assert!(ThemeMode::parse(bad).is_err(), "accepted {bad:?}");
        }

        assert_eq!(
            resolve_ground_color(ThemeMode::Light, Some(Theme::Dark)),
            LIGHT_GROUND
        );
        assert_eq!(
            resolve_ground_color(ThemeMode::Dark, Some(Theme::Light)),
            DARK_GROUND
        );
        assert_eq!(
            resolve_ground_color(ThemeMode::System, Some(Theme::Dark)),
            DARK_GROUND
        );
        assert_eq!(
            resolve_ground_color(ThemeMode::System, Some(Theme::Light)),
            LIGHT_GROUND
        );
        assert_eq!(resolve_ground_color(ThemeMode::System, None), LIGHT_GROUND);
    }

    #[test]
    fn main_rect_dedup_and_cached_hub_room_work_cleanly() {
        let tmp = tempfile::tempdir().unwrap();
        let shared = super::Shared::new(tmp.path().to_path_buf(), None);
        let r1 = compute_main_placement(1100.0, 760.0, true).rect;
        let r2 = compute_main_placement(900.0, 700.0, true).rect;

        assert!(shared.replace_main_rect_if_changed(r1));
        assert!(
            !shared.replace_main_rect_if_changed(r1),
            "identical rect must not trigger redundant set_bounds"
        );
        assert!(shared.replace_main_rect_if_changed(r2));
        assert!(!shared.replace_main_rect_if_changed(r2));

        #[cfg(target_os = "linux")]
        {
            assert_eq!(shared.cached_hub_room(), None);
            shared.cache_hub_room((1084.0, 712.0));
            assert_eq!(shared.cached_hub_room(), Some((1084.0, 712.0)));
        }

        // When undocking after `"hub"` closed while `"main"` was docked, `select_linux_room`
        // must ignore `"main"`'s narrower docked bounds and use `cached_hub_room`.
        assert_eq!(
            super::select_linux_room(
                None,
                Some((880.0, 709.0)),
                true,
                Some((1084.0, 712.0)),
                (1100.0, 760.0),
            ),
            (1084.0, 712.0)
        );
        // When `"main"` is already undocked and `"hub"` is absent, prefer `"main"`'s full room.
        assert_eq!(
            super::select_linux_room(
                None,
                Some((1084.0, 712.0)),
                false,
                Some((900.0, 600.0)),
                (1100.0, 760.0),
            ),
            (1084.0, 712.0)
        );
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
    fn main_visibility_state_machine_handles_hide_show_and_armed_handshake() {
        let tmp = tempfile::tempdir().unwrap();
        let shared = super::Shared::new(tmp.path().to_path_buf(), None);

        // Fresh state starts hidden; arming or finishing a hide while hidden is a no-op.
        assert!(!shared.is_main_visible());
        assert_eq!(shared.arm_hide_main(), None);
        assert!(!shared.consume_pending_hide_main());

        // Showing `"main"` enables zero-flash hide arming; newer arms supersede older timers.
        shared.mark_main_shown();
        assert!(shared.is_main_visible());
        let seq1 = shared.arm_hide_main().expect("armed when visible");
        assert!(
            shared.is_main_visible(),
            "main stays visible until hub page finishes loading"
        );
        let seq2 = shared.arm_hide_main().expect("re-armed when visible");
        assert_ne!(seq1, seq2);
        assert!(
            !shared.consume_hide_main_if_seq(seq1),
            "superseded fallback timer must not hide main"
        );
        assert!(shared.is_main_visible());

        // PageLoadEvent::Finished consumes the armed hide and invalidates the fallback timer.
        assert!(shared.consume_pending_hide_main());
        assert!(!shared.is_main_visible());
        assert!(!shared.consume_hide_main_if_seq(seq2));
        assert!(!shared.consume_pending_hide_main());

        // Fallback timer consumes an armed hide when the sequence still matches.
        shared.mark_main_shown();
        let seq3 = shared.arm_hide_main().expect("armed for fallback");
        assert!(shared.consume_hide_main_if_seq(seq3));
        assert!(!shared.is_main_visible());
        assert!(!shared.consume_pending_hide_main());

        // Rapidly returning to `"This machine"` cancels any in-flight hide handshake.
        shared.mark_main_shown();
        let seq4 = shared.arm_hide_main().expect("armed before quick return");
        shared.mark_main_shown();
        assert!(!shared.consume_hide_main_if_seq(seq4));
        assert!(!shared.consume_pending_hide_main());
        assert!(shared.is_main_visible());

        // Immediate hide clears both visibility and any pending handshake.
        let seq5 = shared.arm_hide_main().expect("armed before immediate hide");
        shared.mark_main_hidden();
        assert!(!shared.is_main_visible());
        assert!(!shared.consume_hide_main_if_seq(seq5));
        assert!(!shared.consume_pending_hide_main());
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
}
