//! The hub itself inside the app's single OS window (`"shell"`): the same pages as in a
//! browser, loaded from the paired hub's own address in an isolated child webview (`"hub"`).
//!
//! Security boundary:
//! - The `hub` child webview receives ONLY the scoped `hub-passkey` Tauri v2 capability
//!   (`desktop/capabilities/hub-passkey.json`, targeted strictly via `"webviews": ["hub"]`
//!   with NO `"windows"` entry: passkey IPC + strictly path-gated `/_desktop/this-machine`
//!   dashboard commands — zero `core:*`, shell, fs, opener, or onboarding permissions).
//! - Every passkey IPC call fails closed in Rust unless `webview.label() == "hub"` AND
//!   `webview.url()` matches the exact paired hub origin (`scheme + host + port`).
//! - Every `this-machine` dashboard IPC call fails closed in Rust unless
//!   `webview.label() == "main"` (unpaired/offline fallback) OR `webview.label() == "hub"`
//!   on the exact paired hub origin AND `url.path() == "/_desktop/this-machine"`.
//! - The webview stays on the paired hub's origin: any link elsewhere, or one opening a
//!   new window, goes to the system browser instead.
//! - Native WebAuthn passkeys run through the scoped Tauri IPC shim injected into the
//!   `hub` webview's top frame; when no local passkey matches, `NoLocalCredential` allows
//!   `passkey.js` to fall back cleanly to the system browser hand-off.

use std::sync::Mutex;

use tauri::webview::{NewWindowResponse, WebviewBuilder};
use tauri::{AppHandle, LogicalPosition, LogicalSize, Manager, Url, Webview, WebviewUrl};

use crate::browser;
use crate::passkey::{BackendKind, PasskeyError, PasskeyStore};

pub const LABEL: &str = "hub";

/// Ends with the token the hub's `passkey.js` (`MixtapeDesktop/`) and `mixtape.js`
/// (`MixtapeDesktop/2+` for `/_desktop/this-machine` interception) look for.
pub const USER_AGENT: &str =
    "Mozilla/5.0 AppleWebKit/605.1.15 (KHTML, like Gecko) Safari/605.1.15 MixtapeDesktop/2";

/// Same-origin route rendered natively inside the `"hub"` webview (`html.in-desktop-app`)
/// for local sync, browser sign-ins, App themes, and integrations.
pub const THIS_MACHINE_PATH: &str = "/_desktop/this-machine";

/// Maximum length accepted for a paired `client_id` in the User-Agent token. Real hub
/// client IDs are 16 lowercase hex chars; bounding at 32 also ensures a 64-char machine
/// token can never be placed here even if a config file were malformed.
const MAX_CLIENT_ID_LEN: usize = 32;

/// Exact paired hub origin (`scheme://host[:port]`) currently bound to the `hub` window.
/// Cleared on [`reset`].
static ACTIVE_HUB_ORIGIN: Mutex<Option<String>> = Mutex::new(None);

/// Sanitized paired `client_id` currently embedded in the `hub` child webview's
/// `User-Agent` (`MixtapeClient/<id>`). Cleared on [`reset`].
static ACTIVE_CLIENT_ID: Mutex<Option<String>> = Mutex::new(None);

/// Validates a non-secret paired `client_id` for inclusion in a User-Agent product token.
#[must_use]
pub fn sanitize_client_id(raw: &str) -> Option<&str> {
    let id = raw.trim();
    let ok = !id.is_empty()
        && id.len() <= MAX_CLIENT_ID_LEN
        && id
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'));
    ok.then_some(id)
}

/// Builds the hub webview's User-Agent string, appending a sanitized
/// `MixtapeClient/<client_id>` product token when this machine's non-secret paired client
/// ID is known so the hub can identify which paired machine is running this desktop app.
#[must_use]
pub fn user_agent(client_id: Option<&str>) -> String {
    match client_id.and_then(sanitize_client_id) {
        Some(id) => format!("{USER_AGENT} MixtapeClient/{id}"),
        None => USER_AGENT.to_owned(),
    }
}

/// Validates an in-app hub path (such as `/cookies`) and resolves it against `origin`,
/// verifying the result stays strictly on the hub's origin.
///
/// # Errors
/// When `path` is not a plain relative path or `origin` is invalid.
pub fn hub_path_url(origin: &str, path: &str) -> Result<Url, String> {
    if !path.starts_with('/')
        || path.contains("//")
        || !path
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'/' | b'-' | b'_'))
    {
        return Err("Invalid hub path.".to_owned());
    }
    let url = Url::parse(&format!("{origin}{path}")).map_err(|_| "Invalid hub address.")?;
    if !on_hub(&url, origin) {
        return Err("Invalid hub path.".to_owned());
    }
    Ok(url)
}

/// Whether `url` is on the hub at `origin` (`https://host[:port]`).
#[must_use]
pub fn on_hub(url: &Url, origin: &str) -> bool {
    Url::parse(origin).is_ok_and(|o| o.origin() == url.origin())
}

/// Whether `url` asks this desktop app to show the local "This machine" window.
#[must_use]
pub fn is_this_machine(url: &Url, origin: &str) -> bool {
    on_hub(url, origin) && url.path() == THIS_MACHINE_PATH
}

/// Whether `url` is a first-run passkey setup page (`<origin>/setup/<token>`) on `origin`.
#[must_use]
pub fn is_setup_page(url: &Url, origin: &str) -> bool {
    on_hub(url, origin) && url.path().starts_with("/setup/") && url.path().len() > "/setup/".len()
}

/// Whether the `"hub"` child webview already exists and is currently showing a first-run
/// passkey setup page (`/setup/...`) on `origin`.
#[must_use]
pub fn hub_is_on_setup_page(app: &AppHandle, origin: &str) -> bool {
    app.get_webview(LABEL)
        .and_then(|wv| wv.url().ok())
        .is_some_and(|url| is_setup_page(&url, origin))
}

/// Brings `"shell"` and an already-open `"hub"` child webview to the front without
/// navigating, recreating, or resetting `"hub"`. Returns `true` if `"hub"` existed.
#[must_use]
pub fn present_existing(app: &AppHandle) -> bool {
    let Some(shell) = crate::app::present_shell(app) else {
        return false;
    };
    let Some(wv) = app.get_webview(LABEL) else {
        return false;
    };
    let _ = show_existing_hub(app, &shell, &wv, None);
    true
}

/// Pure origin and window-label gate for passkey IPC commands.
///
/// Fails closed unless `label == "hub"` AND `url` matches the exact paired
/// `expected_origin` (`scheme + host + port`).
///
/// # Errors
/// Returns [`PasskeyError::Security`] if the caller is not the `hub` webview on the
/// exact paired hub origin.
pub fn verify_ipc_origin(
    label: &str,
    url: &Url,
    expected_origin: Option<&str>,
) -> Result<String, PasskeyError> {
    if label != LABEL {
        return Err(PasskeyError::Security(
            "Passkey IPC is restricted to the hub window.".to_owned(),
        ));
    }
    let Some(expected) = expected_origin else {
        return Err(PasskeyError::Security(
            "No paired hub origin is active for passkey IPC.".to_owned(),
        ));
    };
    if !on_hub(url, expected) {
        return Err(PasskeyError::Security(
            "Webview origin does not match the paired hub.".to_owned(),
        ));
    }
    if is_untrusted_artifact_path(url.path()) {
        return Err(PasskeyError::Security(
            "Passkey IPC is disabled on artifact pages.".to_owned(),
        ));
    }
    Ok(expected.to_owned())
}

/// Returns true for user/agent-authored artifact serving paths (`/a`, `/a/...`,
/// `/s`, `/s/...`) that must never be allowed to invoke Desktop passkey IPC.
fn is_untrusted_artifact_path(path: &str) -> bool {
    path == "/a" || path.starts_with("/a/") || path == "/s" || path.starts_with("/s/")
}

/// Verifies a live Tauri [`Webview`] before servicing any `passkey_*` IPC command.
///
/// # Errors
/// Fails closed with [`PasskeyError::Security`] if the webview label, URL, or active
/// paired hub origin do not match.
pub fn verify_hub_ipc(webview: &Webview) -> Result<String, PasskeyError> {
    let url = webview.url().map_err(|_| {
        PasskeyError::Security("Couldn't verify the webview's current origin.".to_owned())
    })?;
    let expected = ACTIVE_HUB_ORIGIN
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .clone();
    verify_ipc_origin(webview.label(), &url, expected.as_deref())
}

/// Pure origin, path, and webview-label gate for `/_desktop/this-machine` dashboard IPC.
///
/// Fails closed unless:
/// 1. `label == "main"` (unpaired/offline local webview), OR
/// 2. `label == "hub"` AND `url` matches the exact paired `expected_origin` AND
///    `url.path() == "/_desktop/this-machine"`.
///
/// # Errors
/// Returns [`PasskeyError::Security`] for any other webview, origin, or hub path.
pub fn verify_this_machine_origin(
    label: &str,
    url: &Url,
    expected_origin: Option<&str>,
) -> Result<(), PasskeyError> {
    if label == crate::app::MAIN_LABEL {
        return Ok(());
    }
    let expected = verify_ipc_origin(label, url, expected_origin)?;
    if !is_this_machine(url, &expected) {
        return Err(PasskeyError::Security(
            "This machine IPC is restricted to /_desktop/this-machine.".to_owned(),
        ));
    }
    Ok(())
}

/// Verifies a live Tauri [`Webview`] before servicing any `this-machine` dashboard IPC command.
///
/// # Errors
/// Fails closed with [`PasskeyError::Security`] unless called from `"main"` or from `"hub"`
/// on the exact paired hub origin at `/_desktop/this-machine`.
pub fn verify_this_machine_ipc(webview: &Webview) -> Result<(), PasskeyError> {
    if webview.label() == crate::app::MAIN_LABEL {
        return Ok(());
    }
    let url = webview.url().map_err(|_| {
        PasskeyError::Security("Couldn't verify the webview's current origin.".to_owned())
    })?;
    let expected = active_origin();
    verify_this_machine_origin(webview.label(), &url, expected.as_deref())
}

/// Pure origin, path, and webview-label gate for `install_linux_passkey_helper`: allowed
/// from `"main"`, or from `"hub"` on the exact paired origin at `/_desktop/this-machine`
/// or `/settings`.
///
/// # Errors
/// Returns [`PasskeyError::Security`] for any other webview, origin, or path.
pub fn verify_linux_helper_origin(
    label: &str,
    url: &Url,
    expected_origin: Option<&str>,
) -> Result<Option<String>, PasskeyError> {
    if label == crate::app::MAIN_LABEL {
        return Ok(None);
    }
    let expected = verify_ipc_origin(label, url, expected_origin)?;
    if url.path() != THIS_MACHINE_PATH && url.path() != "/settings" {
        return Err(PasskeyError::Security(
            "Linux passkey helper IPC is restricted to /_desktop/this-machine and /settings."
                .to_owned(),
        ));
    }
    Ok(Some(expected))
}

/// Verifies a live Tauri [`Webview`] before servicing `install_linux_passkey_helper`.
///
/// # Errors
/// Fails closed with [`PasskeyError::Security`] unless called from `"main"` or from `"hub"`
/// on the exact paired hub origin at `/_desktop/this-machine` or `/settings`.
pub fn verify_linux_helper_ipc(webview: &Webview) -> Result<Option<String>, PasskeyError> {
    if webview.label() == crate::app::MAIN_LABEL {
        return Ok(None);
    }
    let url = webview.url().map_err(|_| {
        PasskeyError::Security("Couldn't verify the webview's current origin.".to_owned())
    })?;
    let expected = active_origin();
    verify_linux_helper_origin(webview.label(), &url, expected.as_deref())
}

/// Returns the active paired hub origin bound to the `hub` window, if any.
#[must_use]
pub fn active_origin() -> Option<String> {
    ACTIVE_HUB_ORIGIN
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .clone()
}

fn set_active_origin(origin: Option<String>) {
    let old = {
        let mut guard = ACTIVE_HUB_ORIGIN
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        std::mem::replace(&mut *guard, origin)
    };
    drop(old);
}

/// Returns the sanitized paired `client_id` currently bound to the `hub` window, if any.
#[must_use]
pub fn active_client_id() -> Option<String> {
    ACTIVE_CLIENT_ID
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .clone()
}

fn set_active_client_id(client_id: Option<String>) {
    let old = {
        let mut guard = ACTIVE_CLIENT_ID
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        std::mem::replace(&mut *guard, client_id)
    };
    drop(old);
}

/// Pure decision helper for [`show_url`]: returns `true` when the existing `"hub"` child
/// webview must be recreated because either the hub origin changed or the paired
/// `client_id` embedded in its `User-Agent` changed (e.g. `None -> Some(id)` after local
/// auto-pairing or `Some(old) -> Some(new)` after re-pairing).
#[must_use]
pub fn should_recreate_hub_webview(
    active_origin: Option<&str>,
    next_origin: &str,
    active_client_id: Option<&str>,
    next_client_id: Option<&str>,
) -> bool {
    let origin_matches = active_origin == Some(next_origin);
    let active_id = active_client_id.and_then(sanitize_client_id);
    let next_id = next_client_id.and_then(sanitize_client_id);
    !origin_matches || active_id != next_id
}

/// Opens `url` in the system browser when it may be opened from here.
fn elsewhere(url: &Url) {
    if let Err(e) = browser::open(url.as_str()) {
        eprintln!(
            "mixtape: not opening {}: {e}",
            url.origin().ascii_serialization()
        );
    }
}

/// Closes an existing `hub` child webview (for example after re-pairing or switching hubs)
/// and clears the bound hub origin and client ID so the next [`show`] opens fresh inside
/// `"shell"`.
pub fn reset(app: &AppHandle) {
    set_active_origin(None);
    set_active_client_id(None);
    if let Some(wv) = app.get_webview(LABEL) {
        let _ = wv.close();
    }
}

/// Shows the `hub` child webview inside the single OS window, creating it at `origin` the
/// first time.
///
/// # Errors
/// When the child webview can't be created or shown.
pub fn show(app: &AppHandle, origin: &str, client_id: Option<&str>) -> tauri::Result<()> {
    show_url(app, origin, client_id, None)
}

/// Navigates the `hub` child webview to a validated same-origin `path` (such as `/cookies`)
/// and reveals it inside the single OS window, creating the child webview if needed.
///
/// # Errors
/// When `path` is invalid or the hub webview can't be opened/navigated.
pub fn show_path(
    app: &AppHandle,
    origin: &str,
    client_id: Option<&str>,
    path: &str,
) -> Result<(), String> {
    let url = hub_path_url(origin, path)?;
    show_url(app, origin, client_id, Some(url))
        .map_err(|e| format!("Couldn't open the hub view: {e}"))
}

/// Navigates the `"hub"` child webview to `/_desktop/this-machine` (or
/// `/_desktop/this-machine#browser-signins` when `focus_cookies` is set) inside `"shell"`.
///
/// # Errors
/// When the hub webview cannot be created or navigated.
pub fn show_this_machine(
    app: &AppHandle,
    origin: &str,
    client_id: Option<&str>,
    focus_cookies: bool,
) -> Result<(), String> {
    let mut url = hub_path_url(origin, THIS_MACHINE_PATH)?;
    if focus_cookies {
        url.set_fragment(Some("browser-signins"));
    }
    show_url(app, origin, client_id, Some(url))
        .map_err(|e| format!("Couldn't open the hub view: {e}"))
}

fn show_existing_hub(
    app: &AppHandle,
    shell: &tauri::Window,
    wv: &Webview,
    target: Option<Url>,
) -> tauri::Result<()> {
    crate::app::sync_webview_to_shell(shell, wv);
    crate::app::hide_main_webview(app);
    crate::app::show_child_webview_widget(wv);
    if let Some(url) = target {
        wv.navigate(url)?;
    }
    wv.set_focus()
}

fn build_hub_webview(
    app: &AppHandle,
    shell: &tauri::Window,
    canonical_origin: &str,
    rp_id: &str,
    client_id: Option<&str>,
    url: Url,
) -> tauri::Result<Webview> {
    let stay = canonical_origin.to_owned();
    let stay_new = stay.clone();
    let app_new = app.clone();
    let ua = user_agent(client_id);

    let (backend, credential_backend) = PasskeyStore::open_default()
        .map_or((BackendKind::EncryptedVault, None), |s| {
            (s.active_backend(), s.credential_backend_for(rp_id, &[]))
        });
    let init_script = build_passkey_init_script(canonical_origin, backend, credential_backend);
    let (width, height) = crate::app::child_logical_size(app, shell);
    let bg = crate::app::current_ground_color(app);

    let builder = WebviewBuilder::new(LABEL, WebviewUrl::External(url))
        .auto_resize()
        .background_color(bg)
        .user_agent(&ua)
        .initialization_script(init_script)
        .on_navigation(move |url| {
            if on_hub(url, &stay) || url.scheme() == "about" {
                return true;
            }
            elsewhere(url);
            false
        })
        .on_new_window(move |url, _| {
            if is_this_machine(&url, &stay_new) {
                if let Some(hub_wv) = app_new.get_webview(LABEL) {
                    let _ = hub_wv.navigate(url);
                }
                return NewWindowResponse::Deny;
            }
            elsewhere(&url);
            NewWindowResponse::Deny
        });

    shell.add_child(
        builder,
        LogicalPosition::new(0.0, 0.0),
        LogicalSize::new(width, height),
    )
}

fn show_url(
    app: &AppHandle,
    origin: &str,
    client_id: Option<&str>,
    target: Option<Url>,
) -> tauri::Result<()> {
    let parsed_origin = Url::parse(origin).map_err(tauri::Error::InvalidUrl)?;
    let canonical_origin = parsed_origin.origin().ascii_serialization();
    let rp_id = parsed_origin
        .host_str()
        .map_or_default(str::to_ascii_lowercase);
    let shell = crate::app::present_shell(app).ok_or(tauri::Error::WebviewNotFound)?;

    let normalized_client_id = client_id.and_then(sanitize_client_id).map(str::to_owned);
    let mut preserved_url: Option<Url> = None;
    if let Some(wv) = app.get_webview(LABEL) {
        if !should_recreate_hub_webview(
            active_origin().as_deref(),
            &canonical_origin,
            active_client_id().as_deref(),
            normalized_client_id.as_deref(),
        ) {
            return show_existing_hub(app, &shell, &wv, target);
        }
        if target.is_none()
            && active_origin().as_deref() == Some(canonical_origin.as_str())
            && let Ok(cur) = wv.url()
            && on_hub(&cur, &canonical_origin)
            && !cur.path().starts_with("/setup/")
        {
            preserved_url = Some(cur);
        }
        // Origin or paired client_id changed (for example, auto-pairing a local hub or
        // re-pairing from CLI): reset so the child webview binds cleanly to the new
        // origin, init script, and `MixtapeClient/<id>` User-Agent.
        reset(app);
    }
    let url = target.or(preserved_url).unwrap_or(parsed_origin);

    set_active_origin(Some(canonical_origin.clone()));
    set_active_client_id(normalized_client_id.clone());
    let webview = match build_hub_webview(
        app,
        &shell,
        &canonical_origin,
        &rp_id,
        normalized_client_id.as_deref(),
        url,
    ) {
        Ok(w) => w,
        Err(e) => {
            set_active_origin(None);
            set_active_client_id(None);
            return Err(e);
        }
    };
    crate::app::hide_main_webview(app);
    let _ = webview.show();
    webview.set_focus()
}

const PASSKEY_BRIDGE_TEMPLATE: &str = include_str!("../ui/passkey-bridge.js");

/// Builds the top-frame origin-checked `initialization_script` injected solely into the
/// `hub` webview, bridging WebAuthn calls through Tauri v2's scoped `hub-passkey` IPC.
#[must_use]
pub fn build_passkey_init_script(
    hub_origin: &str,
    backend: BackendKind,
    credential_backend: Option<BackendKind>,
) -> String {
    let origin_js = serde_json::to_string(hub_origin).unwrap_or_else(|_| "\"\"".to_owned());
    let backend_js = serde_json::to_string(backend.as_str())
        .unwrap_or_else(|_| "\"encrypted-vault\"".to_owned());
    let cred_backend_js = credential_backend.map_or_else(
        || "null".to_owned(),
        |b| serde_json::to_string(b.as_str()).unwrap_or_else(|_| "null".to_owned()),
    );
    PASSKEY_BRIDGE_TEMPLATE
        .replace("__CREDENTIAL_BACKEND__", &cred_backend_js)
        .replace("__BACKEND_NAME__", &backend_js)
        .replace("__HUB_ORIGIN__", &origin_js)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_the_hubs_own_origin_stays_in_the_window() {
        let hub = "https://hub.example.ts.net:7443";
        let at = |s: &str| Url::parse(s).unwrap();
        assert!(on_hub(
            &at("https://hub.example.ts.net:7443/skills?x=1"),
            hub
        ));
        assert!(
            !on_hub(&at("https://hub.example.ts.net/skills"), hub),
            "other port"
        );
        assert!(
            !on_hub(&at("http://hub.example.ts.net:7443/"), hub),
            "plain http"
        );
        assert!(!on_hub(
            &at("https://hub.example.ts.net.evil.test:7443/"),
            hub
        ));
        assert!(!on_hub(&at("https://github.com/n0mahd"), hub));
    }

    #[test]
    fn verify_ipc_origin_accepts_only_hub_window_on_exact_paired_origin() {
        let hub = "https://hub.example.ts.net:7443";
        let at = |s: &str| Url::parse(s).unwrap();

        assert_eq!(
            verify_ipc_origin(
                "hub",
                &at("https://hub.example.ts.net:7443/settings"),
                Some(hub)
            ),
            Ok(hub.to_owned())
        );
        // Wrong window label rejected.
        assert!(matches!(
            verify_ipc_origin("main", &at("https://hub.example.ts.net:7443/"), Some(hub)),
            Err(PasskeyError::Security(_))
        ));
        assert!(matches!(
            verify_ipc_origin(
                "passkey-prompt",
                &at("https://hub.example.ts.net:7443/"),
                Some(hub)
            ),
            Err(PasskeyError::Security(_))
        ));
        // Cleared/missing active origin rejected.
        assert!(matches!(
            verify_ipc_origin("hub", &at("https://hub.example.ts.net:7443/"), None),
            Err(PasskeyError::Security(_))
        ));
        // Wrong host, port, or scheme rejected.
        for bad in [
            "https://evil.example/",
            "https://hub.example.ts.net/",
            "http://hub.example.ts.net:7443/",
            "tauri://localhost/index.html",
        ] {
            assert!(
                matches!(
                    verify_ipc_origin("hub", &at(bad), Some(hub)),
                    Err(PasskeyError::Security(_))
                ),
                "accepted {bad}"
            );
        }
        // User/agent-authored artifact paths (`/a`, `/a/...`, `/s`, `/s/...`) must fail closed.
        for artifact in [
            "https://hub.example.ts.net:7443/a",
            "https://hub.example.ts.net:7443/a/demo/index.html",
            "https://hub.example.ts.net:7443/s",
            "https://hub.example.ts.net:7443/s/token/index.html",
        ] {
            assert!(
                matches!(
                    verify_ipc_origin("hub", &at(artifact), Some(hub)),
                    Err(PasskeyError::Security(_))
                ),
                "accepted artifact path {artifact}"
            );
        }
        // Hub's own `/artifacts` management UI remains allowed.
        assert_eq!(
            verify_ipc_origin(
                "hub",
                &at("https://hub.example.ts.net:7443/artifacts"),
                Some(hub)
            ),
            Ok(hub.to_owned())
        );
    }

    #[test]
    fn verify_this_machine_origin_gates_to_main_or_exact_hub_this_machine_path() {
        let hub = "https://hub.example.ts.net:7443";
        let at = |s: &str| Url::parse(s).unwrap();

        // Local fallback webview `"main"` is allowed.
        assert_eq!(
            verify_this_machine_origin("main", &at("tauri://localhost/index.html"), None),
            Ok(())
        );
        // `"hub"` on exact paired origin + `/_desktop/this-machine` (with or without fragment) is allowed.
        assert_eq!(
            verify_this_machine_origin(
                "hub",
                &at("https://hub.example.ts.net:7443/_desktop/this-machine"),
                Some(hub)
            ),
            Ok(())
        );
        assert_eq!(
            verify_this_machine_origin(
                "hub",
                &at("https://hub.example.ts.net:7443/_desktop/this-machine#browser-signins"),
                Some(hub)
            ),
            Ok(())
        );
        // Any other hub path is rejected.
        for other_path in [
            "https://hub.example.ts.net:7443/",
            "https://hub.example.ts.net:7443/skills",
            "https://hub.example.ts.net:7443/cookies",
            "https://hub.example.ts.net:7443/settings",
            "https://hub.example.ts.net:7443/_desktop/this-machine/",
            "https://hub.example.ts.net:7443/_desktop/this-machine/extra",
        ] {
            assert!(
                matches!(
                    verify_this_machine_origin("hub", &at(other_path), Some(hub)),
                    Err(PasskeyError::Security(_))
                ),
                "accepted hub path {other_path}"
            );
        }
        // Foreign origins, wrong port/scheme, missing active origin, or prompt window are rejected.
        for bad in [
            "https://evil.example/_desktop/this-machine",
            "https://hub.example.ts.net/_desktop/this-machine",
            "http://hub.example.ts.net:7443/_desktop/this-machine",
        ] {
            assert!(
                matches!(
                    verify_this_machine_origin("hub", &at(bad), Some(hub)),
                    Err(PasskeyError::Security(_))
                ),
                "accepted foreign {bad}"
            );
        }
        assert!(matches!(
            verify_this_machine_origin(
                "hub",
                &at("https://hub.example.ts.net:7443/_desktop/this-machine"),
                None
            ),
            Err(PasskeyError::Security(_))
        ));
        assert!(matches!(
            verify_this_machine_origin(
                "passkey-prompt",
                &at("https://hub.example.ts.net:7443/_desktop/this-machine"),
                Some(hub)
            ),
            Err(PasskeyError::Security(_))
        ));
    }

    #[test]
    fn verify_linux_helper_origin_allows_main_this_machine_and_settings_only() {
        let hub = "https://hub.example.ts.net:7443";
        let at = |s: &str| Url::parse(s).unwrap();

        assert_eq!(
            verify_linux_helper_origin("main", &at("tauri://localhost/index.html"), None),
            Ok(None)
        );
        assert_eq!(
            verify_linux_helper_origin(
                "hub",
                &at("https://hub.example.ts.net:7443/_desktop/this-machine"),
                Some(hub)
            ),
            Ok(Some(hub.to_owned()))
        );
        assert_eq!(
            verify_linux_helper_origin(
                "hub",
                &at("https://hub.example.ts.net:7443/settings"),
                Some(hub)
            ),
            Ok(Some(hub.to_owned()))
        );
        for bad in [
            "https://hub.example.ts.net:7443/skills",
            "https://hub.example.ts.net:7443/cookies",
            "https://hub.example.ts.net:7443/a/demo/index.html",
            "https://evil.example/settings",
        ] {
            assert!(
                matches!(
                    verify_linux_helper_origin("hub", &at(bad), Some(hub)),
                    Err(PasskeyError::Security(_))
                ),
                "accepted {bad}"
            );
        }
    }

    #[test]
    fn init_script_uses_scoped_tauri_ipc_and_never_loopback_http() {
        let script = build_passkey_init_script(
            "https://hub.example.ts.net:7443",
            BackendKind::MacosTouchId,
            Some(BackendKind::EncryptedVault),
        );
        assert!(script.contains("window !== window.top || window.location.origin !== HUB_ORIGIN"));
        assert!(script.contains("window.__TAURI_INTERNALS__"));
        assert!(script.contains("var BACKEND_NAME = \"macos-touch-id\";"));
        assert!(script.contains("var CREDENTIAL_BACKEND = \"encrypted-vault\";"));
        assert!(script.contains("passkey_status"));
        assert!(script.contains("passkey_create"));
        assert!(script.contains("passkey_get"));
        assert!(script.contains("install_linux_passkey_helper"));
        assert!(script.contains("window.location.pathname === \"/_desktop/this-machine\""));
        assert!(script.contains("__MIXTAPE_DESKTOP__"));
        assert!(script.contains("set_herdr_overlay"));
        assert!(script.contains("apply_app_theme"));
        assert!(script.contains("remove_app_theme"));
        assert!(script.contains("connect_local_hub"));
        assert!(!script.contains("sync_hub_theme"));
        assert!(!script.contains("__MIXTAPE_DESKTOP_THEME__"));
        assert!(script.contains("mixtapeNoLocalPasskey = true"));
        assert!(script.contains("isUserVerifyingPlatformAuthenticatorAvailable"));
        assert!(!script.contains("127.0.0.1"));
        assert!(!script.contains("localStorage"));
    }

    #[test]
    fn the_hub_can_tell_this_window_apart() {
        // passkey.js: /\bMixtapeDesktop\//; mixtape.js: /\bMixtapeDesktop\/([2-9]|\d{2,})\b/
        assert!(USER_AGENT.contains(" MixtapeDesktop/2"));
        assert_eq!(user_agent(None), USER_AGENT);
        let with_id = user_agent(Some("a1b2c3d4e5f60708"));
        assert!(with_id.contains(" MixtapeDesktop/2 "));
        assert!(with_id.ends_with(" MixtapeClient/a1b2c3d4e5f60708"));
        assert_eq!(
            user_agent(Some(" c-1_ok ")),
            format!("{USER_AGENT} MixtapeClient/c-1_ok")
        );
    }

    #[test]
    fn user_agent_rejects_unsafe_or_token_sized_client_ids() {
        let token_64 = "a".repeat(64);
        for bad in [
            "",
            "   ",
            "id with spaces",
            "id/slash",
            "id\r\nX-Injected: 1",
            "id(paren)",
            "id;semi",
            token_64.as_str(),
        ] {
            assert_eq!(sanitize_client_id(bad), None, "{bad:?}");
            assert_eq!(user_agent(Some(bad)), USER_AGENT, "{bad:?}");
        }
    }

    #[test]
    fn hub_path_url_stays_on_hub_origin() {
        let hub = "https://hub.example.ts.net:7443";
        assert_eq!(
            hub_path_url(hub, "/cookies").unwrap().as_str(),
            "https://hub.example.ts.net:7443/cookies"
        );
        assert_eq!(
            hub_path_url(hub, "/browser-signins").unwrap().as_str(),
            "https://hub.example.ts.net:7443/browser-signins"
        );
        for bad in [
            "",
            "cookies",
            "//evil.example/cookies",
            "/skills//extra",
            "/cookies?a=1",
            "/cookies#frag",
            "/cookies/..",
            "/a b",
        ] {
            assert!(hub_path_url(hub, bad).is_err(), "accepted {bad:?}");
        }
    }

    #[test]
    fn this_machine_link_only_matches_hub_origin() {
        let hub = "https://hub.example.ts.net:7443";
        let at = |s: &str| Url::parse(s).unwrap();
        assert!(is_this_machine(
            &at("https://hub.example.ts.net:7443/_desktop/this-machine"),
            hub
        ));
        assert!(!is_this_machine(
            &at("https://hub.example.ts.net:7443/cookies"),
            hub
        ));
        assert!(!is_this_machine(
            &at("https://evil.example/_desktop/this-machine"),
            hub
        ));
    }

    #[test]
    fn setup_page_detection_matches_only_hub_origin_and_non_empty_setup_token() {
        let hub = "https://hub.example.ts.net:7443";
        let at = |s: &str| Url::parse(s).unwrap();
        assert!(is_setup_page(
            &at("https://hub.example.ts.net:7443/setup/0a1b2c3d"),
            hub
        ));
        assert!(is_setup_page(
            &at("https://hub.example.ts.net:7443/setup/deadbeef?step=1"),
            hub
        ));
        for non_setup in [
            "https://hub.example.ts.net:7443/",
            "https://hub.example.ts.net:7443/setup",
            "https://hub.example.ts.net:7443/setup/",
            "https://hub.example.ts.net:7443/settings",
            "https://evil.example/setup/0a1b2c3d",
            "http://hub.example.ts.net:7443/setup/0a1b2c3d",
            "https://hub.example.ts.net/setup/0a1b2c3d",
        ] {
            assert!(
                !is_setup_page(&at(non_setup), hub),
                "matched non-setup URL {non_setup}"
            );
        }
    }

    #[test]
    fn should_recreate_hub_webview_detects_origin_and_client_id_changes() {
        let hub = "https://hub.example.ts.net:7443";
        let other = "https://other.example.ts.net:7443";

        // Same origin + same client_id -> reuse existing webview.
        assert!(!should_recreate_hub_webview(
            Some(hub),
            hub,
            Some("a1b2c3d4"),
            Some("a1b2c3d4")
        ));
        assert!(!should_recreate_hub_webview(
            Some(hub),
            hub,
            Some(" a1b2c3d4 "),
            Some("a1b2c3d4")
        ));
        assert!(!should_recreate_hub_webview(Some(hub), hub, None, None));

        // Client ID transitions (None -> Some, Some(a) -> Some(b), Some(a) -> None) -> recreate!
        assert!(should_recreate_hub_webview(
            Some(hub),
            hub,
            None,
            Some("a1b2c3d4")
        ));
        assert!(should_recreate_hub_webview(
            Some(hub),
            hub,
            Some("a1b2c3d4"),
            Some("deadbeef")
        ));
        assert!(should_recreate_hub_webview(
            Some(hub),
            hub,
            Some("a1b2c3d4"),
            None
        ));

        // Origin change or cleared active origin -> recreate!
        assert!(should_recreate_hub_webview(
            Some(other),
            hub,
            Some("a1b2c3d4"),
            Some("a1b2c3d4")
        ));
        assert!(should_recreate_hub_webview(
            None,
            hub,
            Some("a1b2c3d4"),
            Some("a1b2c3d4")
        ));
    }
}
