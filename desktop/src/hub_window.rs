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
/// and clears the bound hub origin so the next [`show`] opens fresh inside `"shell"`.
pub fn reset(app: &AppHandle) {
    set_active_origin(None);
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

    if let Some(wv) = app.get_webview(LABEL) {
        if active_origin().as_deref() == Some(canonical_origin.as_str()) {
            return show_existing_hub(app, &shell, &wv, target);
        }
        // Origin changed externally (for example, re-pairing from CLI): reset so the
        // child webview and its init script bind cleanly to the new hub origin.
        reset(app);
    }
    let url = target.unwrap_or(parsed_origin);

    set_active_origin(Some(canonical_origin.clone()));
    let webview = match build_hub_webview(app, &shell, &canonical_origin, &rp_id, client_id, url) {
        Ok(w) => w,
        Err(e) => {
            set_active_origin(None);
            return Err(e);
        }
    };
    crate::app::hide_main_webview(app);
    let _ = webview.show();
    webview.set_focus()
}

const PASSKEY_INIT_SCRIPT_BODY: &str = r#"
  if (window !== window.top || window.location.origin !== HUB_ORIGIN) return;
  if (window.__MIXTAPE_NATIVE_PASSKEY__) return;

  var internals = window.__TAURI_INTERNALS__;
  if (!internals || typeof internals.invoke !== "function") return;
  var tauriInvoke = internals.invoke.bind(internals);

  // Capture intrinsics once at init-script startup before any page script executes.
  var PromiseCtor = window.Promise;
  var Uint8ArrayCtor = window.Uint8Array;
  var ArrayBufferCtor = window.ArrayBuffer;
  var ArrayBufferIsView = ArrayBufferCtor.isView;
  var ErrorCtor = window.Error;
  var TypeErrorCtor = window.TypeError;
  var DOMExceptionCtor = window.DOMException;
  var ObjectDefineProperty = Object.defineProperty;
  var ObjectFreeze = Object.freeze;
  var ArrayIsArray = Array.isArray;
  var NumberIsFinite = Number.isFinite;
  var MathFloor = Math.floor;
  var JsonParse = JSON.parse;
  var atobFn = window.atob.bind(window);
  var btoaFn = window.btoa.bind(window);
  var StringFromCharCode = String.fromCharCode;

  function toB64(input) {
    if (typeof input === "string") return input;
    var bytes;
    if (input instanceof ArrayBufferCtor) {
      bytes = new Uint8ArrayCtor(input);
    } else if (ArrayBufferIsView(input)) {
      bytes = new Uint8ArrayCtor(input.buffer, input.byteOffset, input.byteLength);
    } else {
      throw new TypeErrorCtor("Expected ArrayBuffer or TypedArray.");
    }
    var s = "";
    for (var i = 0; i < bytes.length; i++) s += StringFromCharCode(bytes[i]);
    return btoaFn(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  function toBuf(b64) {
    var s = String(b64).replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    var bin = atobFn(s);
    var out = new Uint8ArrayCtor(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  }

  function sanitizeTimeout(raw) {
    return typeof raw === "number" && NumberIsFinite(raw) && raw >= 0 && raw <= 9007199254740991
      ? MathFloor(raw)
      : undefined;
  }

  function ipcError(raw) {
    var payload = raw;
    if (typeof raw === "string") {
      try { payload = JsonParse(raw); } catch (_) { payload = { error: raw }; }
    }
    var msg = (payload && payload.error) || (payload && payload.message) || "Desktop passkey operation failed.";
    var domName = (payload && payload.domName) || "NotAllowedError";
    var err;
    try {
      err = new DOMExceptionCtor(msg, domName);
    } catch (_) {
      err = new ErrorCtor(msg);
      err.name = domName;
    }
    if (payload && payload.code === "no_local_credential") {
      err.mixtapeNoLocalPasskey = true;
    }
    return err;
  }

  function callIpc(cmd, args) {
    return tauriInvoke(cmd, args || {}).catch(function (err) {
      throw ipcError(err);
    });
  }

  function callDesktopIpc(cmd, args) {
    return tauriInvoke(cmd, args || {}).catch(function (err) {
      var msg = typeof err === "string"
        ? err
        : (err && (err.error || err.message)) || "Desktop action failed.";
      throw new ErrorCtor(msg);
    });
  }

  // Expose the strictly path-scoped desktop bridge ONLY on `/_desktop/this-machine`.
  if (window.location.pathname === "/_desktop/this-machine" && !window.__MIXTAPE_DESKTOP__) {
    var desktopApi = ObjectFreeze({
      getStatus: function () { return callDesktopIpc("get_status", {}); },
      syncNow: function () { return callDesktopIpc("sync_now", {}); },
      cliStatus: function () { return callDesktopIpc("cli_status", {}); },
      setCookieConsent: function (role, enabled) {
        return callDesktopIpc("set_cookie_consent", { role: role, enabled: !!enabled });
      },
      syncCookiesNow: function () { return callDesktopIpc("sync_cookies_now", {}); },
      launchCookieBrowser: function () { return callDesktopIpc("launch_cookie_browser", {}); },
      setT3Overlay: function (enabled) {
        return callDesktopIpc("set_t3_overlay", { enabled: !!enabled });
      },
      applyAppTheme: function (appId, mode, installOnly) {
        return callDesktopIpc("apply_app_theme", {
          appId: appId,
          mode: mode,
          installOnly: !!installOnly
        });
      },
      removeAppTheme: function (appId) {
        return callDesktopIpc("remove_app_theme", { appId: appId });
      },
      installLinuxHelper: function () { return callIpc("install_linux_passkey_helper", {}); }
    });
    try {
      ObjectDefineProperty(window, "__MIXTAPE_DESKTOP__", {
        value: desktopApi,
        writable: false,
        configurable: false,
        enumerable: false
      });
    } catch (_) {
      window.__MIXTAPE_DESKTOP__ = desktopApi;
    }
  }

  function nativeStatus(allowIds) {
    var args = ArrayIsArray(allowIds) ? { allowIds: allowIds.map(toB64) } : {};
    return callIpc("passkey_status", args);
  }

  function nativeInstallLinuxHelper() {
    return callIpc("install_linux_passkey_helper", {});
  }

  function nativeCreate(pk) {
    if (!pk || typeof pk !== "object") {
      return PromiseCtor.reject(new TypeErrorCtor("Missing publicKey options."));
    }
    var payload;
    try {
      payload = {
        challenge: toB64(pk.challenge),
        rp: pk.rp ? { id: pk.rp.id || undefined, name: pk.rp.name || undefined } : {},
        user: pk.user ? {
          id: toB64(pk.user.id),
          name: pk.user.name,
          displayName: pk.user.displayName
        } : undefined,
        pubKeyCredParams: ArrayIsArray(pk.pubKeyCredParams) ? pk.pubKeyCredParams.map(function (p) {
          return { type: p.type, alg: p.alg };
        }) : [],
        excludeCredentials: ArrayIsArray(pk.excludeCredentials) ? pk.excludeCredentials.map(function (c) {
          return { id: toB64(c.id), type: c.type || "public-key" };
        }) : [],
        timeout: sanitizeTimeout(pk.timeout)
      };
    } catch (e) {
      return PromiseCtor.reject(e);
    }
    return callIpc("passkey_create", { options: payload }).then(function (res) {
      var transports = ArrayIsArray(res.response && res.response.transports)
        ? res.response.transports.slice()
        : ["internal"];
      return {
        id: res.id,
        rawId: toBuf(res.rawId),
        type: res.type || "public-key",
        authenticatorAttachment: "platform",
        getClientExtensionResults: function () { return {}; },
        response: {
          attestationObject: toBuf(res.response.attestationObject),
          clientDataJSON: toBuf(res.response.clientDataJSON),
          getTransports: function () { return transports.slice(); }
        }
      };
    });
  }

  function nativeGet(pk) {
    if (!pk || typeof pk !== "object") {
      return PromiseCtor.reject(new TypeErrorCtor("Missing publicKey options."));
    }
    var payload;
    try {
      payload = {
        challenge: toB64(pk.challenge),
        rpId: pk.rpId || undefined,
        allowCredentials: ArrayIsArray(pk.allowCredentials) ? pk.allowCredentials.map(function (c) {
          return { id: toB64(c.id), type: c.type || "public-key" };
        }) : [],
        userVerification: pk.userVerification,
        timeout: sanitizeTimeout(pk.timeout)
      };
    } catch (e) {
      return PromiseCtor.reject(e);
    }
    return callIpc("passkey_get", { options: payload }).then(function (res) {
      return {
        id: res.id,
        rawId: toBuf(res.rawId),
        type: res.type || "public-key",
        authenticatorAttachment: "platform",
        getClientExtensionResults: function () { return {}; },
        response: {
          authenticatorData: toBuf(res.response.authenticatorData),
          clientDataJSON: toBuf(res.response.clientDataJSON),
          signature: toBuf(res.response.signature),
          userHandle: res.response.userHandle ? toBuf(res.response.userHandle) : null
        }
      };
    });
  }

  var api = ObjectFreeze({
    available: true,
    backend: BACKEND_NAME,
    credentialBackend: CREDENTIAL_BACKEND,
    status: nativeStatus,
    create: nativeCreate,
    get: nativeGet,
    installLinuxHelper: nativeInstallLinuxHelper
  });
  try {
    ObjectDefineProperty(window, "__MIXTAPE_NATIVE_PASSKEY__", {
      value: api,
      writable: false,
      configurable: false,
      enumerable: false
    });
  } catch (_) {
    window.__MIXTAPE_NATIVE_PASSKEY__ = api;
  }

  // Define or patch window.PublicKeyCredential (even on WKWebView/WebView2 where it already exists).
  var PKC = window.PublicKeyCredential;
  if (typeof PKC === "undefined") {
    PKC = function PublicKeyCredential() {};
    try {
      ObjectDefineProperty(window, "PublicKeyCredential", {
        value: PKC,
        configurable: true,
        writable: true
      });
    } catch (_) {
      window.PublicKeyCredential = PKC;
    }
  }
  var uvAvailable = function () { return PromiseCtor.resolve(true); };
  var condAvailable = function () { return PromiseCtor.resolve(false); };
  try {
    ObjectDefineProperty(PKC, "isUserVerifyingPlatformAuthenticatorAvailable", {
      value: uvAvailable,
      configurable: true,
      writable: true
    });
    ObjectDefineProperty(PKC, "isConditionalMediationAvailable", {
      value: condAvailable,
      configurable: true,
      writable: true
    });
  } catch (_) {
    try {
      PKC.isUserVerifyingPlatformAuthenticatorAvailable = uvAvailable;
      PKC.isConditionalMediationAvailable = condAvailable;
    } catch (__) {}
  }

  var existing = navigator.credentials;
  var origCreate = existing && typeof existing.create === "function" ? existing.create.bind(existing) : null;
  var origGet = existing && typeof existing.get === "function" ? existing.get.bind(existing) : null;
  var shimCreate = function (options) {
    if (options && options.publicKey) return nativeCreate(options.publicKey);
    if (origCreate) return origCreate(options);
    return PromiseCtor.reject(new DOMExceptionCtor("Unsupported credential request.", "NotSupportedError"));
  };
  var shimGet = function (options) {
    if (options && options.publicKey) return nativeGet(options.publicKey);
    if (origGet) return origGet(options);
    return PromiseCtor.reject(new DOMExceptionCtor("Unsupported credential request.", "NotSupportedError"));
  };

  if (existing) {
    try {
      ObjectDefineProperty(existing, "create", { value: shimCreate, configurable: true, writable: true });
      ObjectDefineProperty(existing, "get", { value: shimGet, configurable: true, writable: true });
    } catch (_) {
      try {
        ObjectDefineProperty(navigator, "credentials", {
          value: ObjectFreeze({ create: shimCreate, get: shimGet }),
          configurable: true
        });
      } catch (__) {}
    }
  } else {
    try {
      ObjectDefineProperty(navigator, "credentials", {
        value: ObjectFreeze({ create: shimCreate, get: shimGet }),
        configurable: true
      });
    } catch (_) {}
  }
})();"#;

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
    format!(
        "(function () {{\n  var HUB_ORIGIN = {origin_js};\n  var BACKEND_NAME = {backend_js};\n  var CREDENTIAL_BACKEND = {cred_backend_js};{PASSKEY_INIT_SCRIPT_BODY}"
    )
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
        assert!(script.contains("apply_app_theme"));
        assert!(script.contains("remove_app_theme"));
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
}
