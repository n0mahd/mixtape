//! Native local Tauri modal window (`passkey-prompt`) for Tier B encrypted-vault PIN entry.
//!
//! Runs strictly on the local `tauri://` origin inside its own window with an isolated
//! capability (`desktop/capabilities/passkey-prompt.json`), so remote hub JavaScript can
//! never observe or intercept the user's unlock PIN/passphrase.

use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Mutex, mpsc};
use std::time::Duration;

use tauri::{AppHandle, Manager, WebviewUrl, WebviewWindowBuilder, WindowEvent};
use zeroize::Zeroizing;

use crate::passkey::{MIN_PIN_LEN, PasskeyError, PinPromptRequest, PinProvider};

/// Window label for the native local passkey PIN modal.
pub const LABEL: &str = "passkey-prompt";
const PROMPT_TIMEOUT: Duration = Duration::from_secs(120);

static NEXT_PROMPT_ID: AtomicU64 = AtomicU64::new(1);

struct ActivePrompt {
    id: u64,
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
        // Check concurrency first, then destroy any leftover modal window BEFORE installing
        // the new ActivePrompt so stale Destroyed events can never race with the new prompt.
        {
            let slot = ACTIVE_PROMPT
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if slot.is_some() {
                return Err(PasskeyError::NotAllowed(
                    "Another passkey prompt is already open.".to_owned(),
                ));
            }
        }
        close_prompt_window(&self.app);

        let (tx, rx) = mpsc::sync_channel(1);
        let prompt_id = install_prompt(req.clone(), tx)?;

        if let Err(e) = open_prompt_window(&self.app, prompt_id) {
            clear_prompt_if_id(
                prompt_id,
                Some(Err(PasskeyError::NotAllowed(format!(
                    "Couldn't open passkey unlock window: {e}"
                )))),
            );
            return Err(PasskeyError::NotAllowed(format!(
                "Couldn't open passkey unlock window: {e}"
            )));
        }

        let outcome = if let Ok(res) = rx.recv_timeout(PROMPT_TIMEOUT) {
            res
        } else {
            clear_prompt_if_id(prompt_id, None);
            Err(PasskeyError::NotAllowed(
                "Passkey unlock prompt timed out.".to_owned(),
            ))
        };

        // Only close the window if no newer prompt has already taken over the slot.
        close_prompt_window_if_not_replaced(&self.app, prompt_id);
        outcome
    }
}

fn install_prompt(
    request: PinPromptRequest,
    responder: mpsc::SyncSender<Result<Zeroizing<String>, PasskeyError>>,
) -> Result<u64, PasskeyError> {
    let mut slot = ACTIVE_PROMPT
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    if slot.is_some() {
        return Err(PasskeyError::NotAllowed(
            "Another passkey prompt is already open.".to_owned(),
        ));
    }
    let id = NEXT_PROMPT_ID.fetch_add(1, Ordering::SeqCst);
    *slot = Some(ActivePrompt {
        id,
        request,
        responder,
    });
    Ok(id)
}

fn open_prompt_window(app: &AppHandle, prompt_id: u64) -> tauri::Result<()> {
    let window =
        WebviewWindowBuilder::new(app, LABEL, WebviewUrl::App("passkey-prompt.html".into()))
            .title("Mixtape · Passkey")
            .inner_size(420.0, 380.0)
            .min_inner_size(380.0, 340.0)
            .resizable(false)
            .always_on_top(true)
            .center()
            .build()?;

    window.on_window_event(move |event| {
        if matches!(
            event,
            WindowEvent::CloseRequested { .. } | WindowEvent::Destroyed
        ) {
            let _ = cancel_if_id(prompt_id, "Passkey prompt was closed.");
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

fn close_prompt_window_if_not_replaced(app: &AppHandle, prompt_id: u64) {
    let replaced = {
        let slot = ACTIVE_PROMPT
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        slot.as_ref().is_some_and(|a| a.id != prompt_id)
    };
    if !replaced {
        close_prompt_window(app);
    }
}

fn clear_prompt_if_id(
    prompt_id: u64,
    reply: Option<Result<Zeroizing<String>, PasskeyError>>,
) -> bool {
    let prev = {
        let mut slot = ACTIVE_PROMPT
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if slot.as_ref().is_some_and(|a| a.id == prompt_id) {
            slot.take()
        } else {
            None
        }
    };
    if let Some(active) = prev {
        if let Some(msg) = reply {
            let _ = active.responder.try_send(msg);
        }
        true
    } else {
        false
    }
}

/// Cancels the active prompt ONLY if its monotonic `prompt_id` matches.
/// Prevents async `Destroyed`/`CloseRequested` events from an older window from cancelling
/// a newly opened back-to-back prompt.
#[must_use]
pub fn cancel_if_id(prompt_id: u64, reason: &str) -> bool {
    clear_prompt_if_id(
        prompt_id,
        Some(Err(PasskeyError::NotAllowed(reason.to_owned()))),
    )
}

/// Returns whether a native passkey PIN prompt modal is currently active.
#[must_use]
pub fn is_active() -> bool {
    ACTIVE_PROMPT
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .is_some()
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
    let prev = {
        let mut slot = ACTIVE_PROMPT
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        slot.take()
    };
    if let Some(active) = prev {
        let _ = active
            .responder
            .try_send(Err(PasskeyError::NotAllowed(reason.to_owned())));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::passkey::PinPromptKind;

    #[test]
    fn stale_window_destroy_event_never_cancels_new_back_to_back_prompt() {
        // Ensure clean slot before testing.
        cancel_active("reset");

        let req1 = PinPromptRequest {
            kind: PinPromptKind::CreateFirstPin,
            origin: "https://hub.example.ts.net:7443".to_owned(),
            rp_id: "hub.example.ts.net".to_owned(),
            linux_helper_hint: false,
        };
        let (tx1, rx1) = mpsc::sync_channel(1);
        let id1 = install_prompt(req1.clone(), tx1).unwrap();
        submit_pin(Zeroizing::new("secret-pin-1".to_owned())).unwrap();
        assert_eq!(rx1.recv().unwrap().unwrap().as_str(), "secret-pin-1");

        // Prompt #2 opens immediately (e.g. enrol -> verify).
        let (tx2, rx2) = mpsc::sync_channel(1);
        let id2 = install_prompt(req1, tx2).unwrap();
        assert!(id2 > id1);

        // Delayed Destroyed/CloseRequested event from Prompt #1 MUST NOT cancel Prompt #2!
        assert!(!cancel_if_id(id1, "old window destroyed"));
        assert!(current_info().is_ok());

        // Matching cancel_if_id(id2) DOES cancel Prompt #2 cleanly.
        assert!(cancel_if_id(id2, "user closed prompt 2"));
        assert!(matches!(
            rx2.recv().unwrap(),
            Err(PasskeyError::NotAllowed(_))
        ));
    }
}
