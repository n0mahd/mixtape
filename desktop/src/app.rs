//! The Tauri side: the window's commands, the tray icon and its menu, and closing the
//! window to the tray. Every command that runs something runs off the main thread.

use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use serde::Serialize;
use tauri::image::Image;
use tauri::menu::{Menu, MenuItem, PredefinedMenuItem};
use tauri::tray::TrayIconBuilder;
use tauri::webview::WebviewBuilder;
use tauri::{
    AppHandle, Emitter, LogicalPosition, LogicalSize, Manager, RunEvent, State, Webview,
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
}

impl Shared {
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

/// Preferred logical size when attaching a sibling child webview (`"hub"`) inside `"shell"`.
///
/// Prefers the existing `"main"` child's logical bounds when available so `"hub"` matches
/// GTK's `WebviewContainer` dimensions 1:1 even under Wayland CSD, falling back to
/// [`shell_logical_size`].
pub(crate) fn child_logical_size(app: &AppHandle, shell: &Window) -> (f64, f64) {
    if let (Some(main_wv), Ok(sf)) = (app.get_webview(MAIN_LABEL), shell.scale_factor())
        && sf > 0.0
        && let Ok(bounds) = main_wv.bounds()
    {
        let logical = bounds.size.to_logical::<f64>(sf);
        if logical.width > 0.0 && logical.height > 0.0 {
            return (logical.width, logical.height);
        }
    }
    shell_logical_size(shell)
}

/// Syncs one child webview's logical bounds to `"shell"` on non-Linux platforms.
///
/// On Linux/Wayland, GTK's `WebviewContainer` + `.auto_resize()` owns child bounds so
/// calling `set_bounds(shell.inner_size())` must be avoided to preserve CSD ratios and
/// avoid stale `scale_factor` clipping on hidden `HiDPI` webviews.
pub(crate) fn sync_webview_to_shell(shell: &Window, wv: &Webview) {
    #[cfg(not(target_os = "linux"))]
    if let Some(bounds) = shell_inner_bounds(shell) {
        let _ = wv.set_bounds(bounds);
    }
    #[cfg(target_os = "linux")]
    let _ = (shell, wv);
}

/// Keeps every child webview inside `"shell"` synced to its logical inner size on non-Linux.
#[cfg(not(target_os = "linux"))]
fn sync_child_bounds(window: &Window) {
    let Some(bounds) = shell_inner_bounds(window) else {
        return;
    };
    for webview in window.webviews() {
        let _ = webview.set_bounds(bounds);
    }
}

/// Hides the local `"main"` child webview after `"hub"` has been revealed.
pub(crate) fn hide_main_webview(app: &AppHandle) {
    if let Some(wv) = app.get_webview(MAIN_LABEL) {
        let _ = wv.hide();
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
        show_window(app);
        let _ = app.emit_to(MAIN_LABEL, "show-dashboard", ());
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

/// Reveals the local `"main"` (`"This machine"`) child webview inside the single OS window
/// and hides the `"hub"` child webview with zero OS window flash.
pub(crate) fn show_window(app: &AppHandle) {
    let Some(shell) = present_shell(app) else {
        return;
    };
    if let Some(main_wv) = app.get_webview(MAIN_LABEL) {
        sync_webview_to_shell(&shell, &main_wv);
        let _ = main_wv.show();
        if let Some(hub_wv) = app.get_webview(hub_window::LABEL) {
            let _ = hub_wv.hide();
        }
        let _ = main_wv.set_focus();
    }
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
            "machine" => {
                show_window(app);
                let _ = app.emit_to(MAIN_LABEL, "show-dashboard", ());
            }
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

/// Builds the single OS window (`"shell"`) and attaches the local `"main"` child webview.
fn build_shell_window(app: &tauri::App) -> tauri::Result<()> {
    let shell = WindowBuilder::new(app, SHELL_LABEL)
        .title("Mixtape")
        .inner_size(DEFAULT_WIDTH, DEFAULT_HEIGHT)
        .min_inner_size(MIN_WIDTH, MIN_HEIGHT)
        .resizable(true)
        .center()
        .visible(false)
        .build()?;

    let main_wv = shell.add_child(
        WebviewBuilder::new(MAIN_LABEL, WebviewUrl::App("index.html".into())).auto_resize(),
        LogicalPosition::new(0.0, 0.0),
        LogicalSize::new(DEFAULT_WIDTH, DEFAULT_HEIGHT),
    )?;
    let _ = main_wv.hide();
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
        // On non-Linux (macOS/Windows), keep both isolated child webviews synced in logical
        // coordinates on resize and display scale changes. On Linux/Wayland, GTK's
        // WebviewContainer + `.auto_resize()` owns child bounds so CSD ratios stay intact.
        #[cfg(not(target_os = "linux"))]
        WindowEvent::Resized(_) | WindowEvent::ScaleFactorChanged { .. }
            if window.label() == SHELL_LABEL =>
        {
            sync_child_bounds(window);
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

    let shared: Handles = Arc::new(Shared {
        files: Files::new(&home),
        home,
        syncing: AtomicBool::new(false),
        passkeys: Mutex::new(None),
        pending_pair: Mutex::new(initial_pending_pair),
        local_setup_origin: Mutex::new(None),
    });
    let startup_cmd = requested_cmd;

    #[cfg(unix)]
    let listener_slot = Mutex::new(control_listener);

    let app = tauri::Builder::default()
        .manage(shared)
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
    use super::should_reset_hub;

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
}
