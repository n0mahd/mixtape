//! The hub itself in the app's main window (decision "The desktop app shows the hub itself and signs in through the browser"): the same pages as in a browser,
//! loaded from the paired hub's own address. The page gets no Tauri commands (only the
//! local "This machine" window has a capability), and the window stays on the hub: a link
//! to anywhere else, or one that opens a new window, goes to the system browser instead.
//! Passkeys don't work in this webview, so the hub signs it in through the browser and
//! sends pages that need a tap there; it knows this window by [`USER_AGENT`].

use std::sync::{Arc, Mutex};

use tauri::webview::NewWindowResponse;
use tauri::{AppHandle, Emitter, Manager, Url, WebviewUrl, WebviewWindowBuilder};

use crate::biometric::OsUserVerifier;
use crate::browser;
use crate::passkey::PasskeyStore;
use crate::passkey_bridge::PasskeyBridge;

/// Active loopback passkey bridge bound to the current `hub` window's origin.
static ACTIVE_BRIDGE: Mutex<Option<PasskeyBridge>> = Mutex::new(None);

pub const LABEL: &str = "hub";

/// Ends with the token the hub's `passkey.js` (`MixtapeDesktop/`) and `mixtape.js`
/// (`MixtapeDesktop/2+` for `/_desktop/this-machine` interception) look for.
pub const USER_AGENT: &str =
    "Mozilla/5.0 AppleWebKit/605.1.15 (KHTML, like Gecko) Safari/605.1.15 MixtapeDesktop/2";

/// Same-origin link rendered only inside this window (`html.in-desktop-app`) to bring up
/// the local "This machine" dashboard without granting the hub page any Tauri capability.
pub const THIS_MACHINE_PATH: &str = "/_desktop/this-machine";

/// Maximum length accepted for a paired `client_id` in the User-Agent token. Real hub
/// client IDs are 16 lowercase hex chars; bounding at 32 also ensures a 64-char machine
/// token can never be placed here even if a config file were malformed.
const MAX_CLIENT_ID_LEN: usize = 32;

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
        || path.starts_with("//")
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

/// Opens `url` in the system browser when it may be opened from here.
fn elsewhere(url: &Url) {
    if let Err(e) = browser::open(url.as_str()) {
        eprintln!(
            "mixtape: not opening {}: {e}",
            url.origin().ascii_serialization()
        );
    }
}

fn open_this_machine(app: &AppHandle, url: &Url) {
    crate::app::show_window(app);
    if url.fragment() == Some("browser-signins") {
        let _ = app.emit("focus-cookies", ());
    } else {
        let _ = app.emit("show-dashboard", ());
    }
}

/// Destroys an existing hub window (for example after re-pairing or switching hubs) so
/// the next [`show`] opens fresh with the updated origin and `MixtapeClient/<id>` token.
pub fn reset(app: &AppHandle) {
    if let Some(w) = app.get_webview_window(LABEL) {
        let _ = w.destroy();
    }
    *ACTIVE_BRIDGE
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner) = None;
}

/// Shows the hub window, opening it at `origin` the first time.
///
/// # Errors
/// When the window can't be made.
pub fn show(app: &AppHandle, origin: &str, client_id: Option<&str>) -> tauri::Result<()> {
    show_url(app, origin, client_id, None)
}

/// Navigates the desktop hub window to a validated same-origin `path` (such as `/cookies`)
/// and focuses it, creating the window if needed.
///
/// # Errors
/// When `path` is invalid or the hub window can't be opened/navigated.
pub fn show_path(
    app: &AppHandle,
    origin: &str,
    client_id: Option<&str>,
    path: &str,
) -> Result<(), String> {
    let url = hub_path_url(origin, path)?;
    show_url(app, origin, client_id, Some(url))
        .map_err(|e| format!("Couldn't open the hub window: {e}"))
}

fn show_url(
    app: &AppHandle,
    origin: &str,
    client_id: Option<&str>,
    target: Option<Url>,
) -> tauri::Result<()> {
    if let Some(w) = app.get_webview_window(LABEL) {
        if let Some(url) = target {
            w.navigate(url)?;
        }
        let _ = w.unminimize();
        w.show()?;
        return w.set_focus();
    }
    let url = match target {
        Some(url) => url,
        None => Url::parse(origin).map_err(tauri::Error::InvalidUrl)?,
    };
    let stay = origin.to_owned();
    let stay_new = stay.clone();
    let app_nav = app.clone();
    let app_new = app.clone();
    let ua = user_agent(client_id);
    let bridge = start_passkey_bridge(origin);
    let mut builder = WebviewWindowBuilder::new(app, LABEL, WebviewUrl::External(url))
        .title("Mixtape")
        .inner_size(1240.0, 820.0)
        .min_inner_size(400.0, 560.0)
        .center()
        .user_agent(&ua)
        .on_navigation(move |url| {
            if is_this_machine(url, &stay) {
                open_this_machine(&app_nav, url);
                return false;
            }
            if on_hub(url, &stay) || url.scheme() == "about" {
                return true;
            }
            elsewhere(url);
            false
        })
        .on_new_window(move |url, _| {
            if is_this_machine(&url, &stay_new) {
                open_this_machine(&app_new, &url);
                return NewWindowResponse::Deny;
            }
            elsewhere(&url);
            NewWindowResponse::Deny
        });
    if let Some(ref b) = bridge {
        builder = builder.initialization_script(b.initialization_script());
    }
    let window = builder.build()?;
    *ACTIVE_BRIDGE
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner) = bridge;
    window.set_focus()
}

fn start_passkey_bridge(origin: &str) -> Option<PasskeyBridge> {
    let store = match PasskeyStore::open_default() {
        Ok(s) => Arc::new(s),
        Err(e) => {
            eprintln!("mixtape: native passkey store unavailable: {e}");
            return None;
        }
    };
    match PasskeyBridge::start(origin, store, Arc::new(OsUserVerifier)) {
        Ok(bridge) => Some(bridge),
        Err(e) => {
            eprintln!("mixtape: native passkey bridge unavailable: {e}");
            None
        }
    }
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
