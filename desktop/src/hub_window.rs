//! The hub itself in the app's main window (decision "The desktop app shows the hub itself and signs in through the browser"): the same pages as in a browser,
//! loaded from the paired hub's own address. The page gets no Tauri commands (only the
//! local "This machine" window has a capability), and the window stays on the hub: a link
//! to anywhere else, or one that opens a new window, goes to the system browser instead.
//! Passkeys don't work in this webview, so the hub signs it in through the browser and
//! sends pages that need a tap there; it knows this window by [`USER_AGENT`].

use tauri::webview::NewWindowResponse;
use tauri::{AppHandle, Emitter, Manager, Url, WebviewUrl, WebviewWindowBuilder};

use crate::browser;

pub const LABEL: &str = "hub";

/// Ends with the token the hub's `passkey.js` (`MixtapeDesktop/`) and `mixtape.js`
/// (`MixtapeDesktop/2+` for `/_desktop/this-machine` interception) look for.
pub const USER_AGENT: &str =
    "Mozilla/5.0 AppleWebKit/605.1.15 (KHTML, like Gecko) Safari/605.1.15 MixtapeDesktop/2";

/// Same-origin link rendered only inside this window (`html.in-desktop-app`) to bring up
/// the local "This machine" dashboard without granting the hub page any Tauri capability.
pub const THIS_MACHINE_PATH: &str = "/_desktop/this-machine";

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

/// Shows the hub window, opening it at `origin` the first time.
///
/// # Errors
/// When the window can't be made.
pub fn show(app: &AppHandle, origin: &str) -> tauri::Result<()> {
    if let Some(w) = app.get_webview_window(LABEL) {
        let _ = w.unminimize();
        w.show()?;
        return w.set_focus();
    }
    let url = Url::parse(origin).map_err(tauri::Error::InvalidUrl)?;
    let stay = origin.to_owned();
    let stay_new = stay.clone();
    let app_nav = app.clone();
    let app_new = app.clone();
    WebviewWindowBuilder::new(app, LABEL, WebviewUrl::External(url))
        .title("Mixtape")
        .inner_size(1240.0, 820.0)
        .min_inner_size(400.0, 560.0)
        .center()
        .user_agent(USER_AGENT)
        .on_navigation(move |url| {
            if is_this_machine(url, &stay) {
                crate::app::show_window(&app_nav);
                if url.fragment() == Some("browser-signins") {
                    let _ = app_nav.emit("focus-cookies", ());
                }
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
                crate::app::show_window(&app_new);
                if url.fragment() == Some("browser-signins") {
                    let _ = app_new.emit("focus-cookies", ());
                }
                return NewWindowResponse::Deny;
            }
            elsewhere(&url);
            NewWindowResponse::Deny
        })
        .build()?
        .set_focus()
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
