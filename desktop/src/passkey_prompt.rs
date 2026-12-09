//! Native local Tauri modal window (`passkey-prompt`) for Tier B encrypted-vault PIN entry.
//!
//! Runs strictly on the local `tauri://` origin inside its own window with an isolated
//! capability (`desktop/capabilities/passkey-prompt.json`), so remote hub JavaScript can
//! never observe or intercept the user's unlock PIN/passphrase.

use std::sync::{Mutex, mpsc};
use std::time::Duration;

use tauri::{AppHandle, Manager, WebviewUrl, WebviewWindowBuilder, WindowEvent};
use zeroize::Zeroizing;

use crate::passkey::{MIN_PIN_LEN, PasskeyError, PinPromptRequest, PinProvider};

/// Window label for the native local passkey PIN modal.
pub const LABEL: &str = "passkey-prompt";
const PROMPT_TIMEOUT: Duration = Duration::from_secs(120);

struct ActivePrompt {
    request: PinPromptRequest,
    responder: mpsc::SyncSender<Result<Zeroizing<String>, PasskeyError>>,
}

static ACTIVE_PROMPT: Mutex<Option<ActivePrompt>> = Mutex::new(None);

/// Production [`PinProvider`] backed by the local `passkey-prompt` Tauri modal window.
#[derive(Clone, Debug)]
pub struct TauriPinProvider {
    app: AppHandle,
}

impl TauriPinProvider {
    #[must_use]
    pub const fn new(app: AppHandle) -> Self {
        Self { app }
    }
}

impl PinProvider for TauriPinProvider {
    fn request_pin(&self, req: &PinPromptRequest) -> Result<Zeroizing<String>, PasskeyError> {
        let (tx, rx) = mpsc::sync_channel(1);

        {
            let mut slot = ACTIVE_PROMPT
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if slot.is_some() {
                return Err(PasskeyError::NotAllowed(
                    "Another passkey prompt is already open.".to_owned(),
                ));
            }
            *slot = Some(ActivePrompt {
                request: req.clone(),
                responder: tx,
            });
        }

        if let Err(e) = open_prompt_window(&self.app) {
            clear_prompt(Some(Err(PasskeyError::NotAllowed(format!(
                "Couldn't open passkey unlock window: {e}"
            )))));
            return Err(PasskeyError::NotAllowed(format!(
                "Couldn't open passkey unlock window: {e}"
            )));
        }

        let outcome = if let Ok(res) = rx.recv_timeout(PROMPT_TIMEOUT) {
            res
        } else {
            clear_prompt(None);
            close_prompt_window(&self.app);
            Err(PasskeyError::NotAllowed(
                "Passkey unlock prompt timed out.".to_owned(),
            ))
        };
        close_prompt_window(&self.app);
        outcome
    }
}

fn open_prompt_window(app: &AppHandle) -> tauri::Result<()> {
    if let Some(existing) = app.get_webview_window(LABEL) {
        let _ = existing.destroy();
    }
    let window =
        WebviewWindowBuilder::new(app, LABEL, WebviewUrl::App("passkey-prompt.html".into()))
            .title("Mixtape · Passkey")
            .inner_size(420.0, 380.0)
            .min_inner_size(380.0, 340.0)
            .resizable(false)
            .always_on_top(true)
            .center()
            .build()?;

    window.on_window_event(|event| {
        if matches!(
            event,
            WindowEvent::CloseRequested { .. } | WindowEvent::Destroyed
        ) {
            cancel_active("Passkey prompt was closed.");
        }
    });
    let _ = window.show();
    let _ = window.set_focus();
    Ok(())
}

fn close_prompt_window(app: &AppHandle) {
    if let Some(w) = app.get_webview_window(LABEL) {
        let _ = w.destroy();
    }
}

fn clear_prompt(reply: Option<Result<Zeroizing<String>, PasskeyError>>) {
    let prev = {
        let mut slot = ACTIVE_PROMPT
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        slot.take()
    };
    if let (Some(active), Some(msg)) = (prev, reply) {
        let _ = active.responder.try_send(msg);
    }
}

/// Returns the active prompt's non-secret metadata for the local `passkey-prompt` window.
///
/// # Errors
/// When no prompt is active.
pub fn current_info() -> Result<PinPromptRequest, String> {
    let guard = ACTIVE_PROMPT
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    guard
        .as_ref()
        .map(|a| a.request.clone())
        .ok_or_else(|| "No passkey prompt is active.".to_owned())
}

/// Submits the user's unlock PIN/passphrase from the local `passkey-prompt` window.
///
/// # Errors
/// When the PIN is too short or no prompt is active.
pub fn submit_pin(pin: Zeroizing<String>) -> Result<(), String> {
    if pin.chars().count() < MIN_PIN_LEN {
        return Err(format!("Use at least {MIN_PIN_LEN} characters."));
    }
    let prev = {
        let mut slot = ACTIVE_PROMPT
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        slot.take()
    };
    let Some(active) = prev else {
        return Err("No passkey prompt is active.".to_owned());
    };
    let _ = active.responder.try_send(Ok(pin));
    Ok(())
}

/// Cancels any active passkey PIN prompt cleanly (failing closed).
pub fn cancel_active(reason: &str) {
    clear_prompt(Some(Err(PasskeyError::NotAllowed(reason.to_owned()))));
}
