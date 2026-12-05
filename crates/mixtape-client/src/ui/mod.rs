//! Local Mixtape: `mixtaped ui` serves this login's page on `127.0.0.1` and opens it in the
//! system browser (`documents/local-mixtape.md`).
//!
//! Who can reach it is decided in [`gate`]: a per-start secret is the first part of every
//! path, `Host` must be this address, and every change must come from this origin with the
//! page's CSRF token. The browser is opened on a 0600 file that redirects to the address,
//! so the secret never appears in a process list. No cookies, because browsers send
//! loopback cookies to every port.

mod act;
mod assets;
mod gate;
// The hub's agent marks, built from its own file so both show the same ones.
#[path = "../../../mixtape-web/src/icons.rs"]
#[allow(dead_code)]
mod icons;
mod machine;
mod page;
mod project;

use std::future::IntoFuture as _;
use std::os::unix::fs::{OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Duration;

use axum::Router;
use axum::routing::{get, post};
use tower::Layer as _;

use crate::config::Paths;
use crate::fsx;

pub use gate::Gate;

#[cfg(test)]
mod tests {
    #[test]
    fn snap_browsers_are_told_apart() {
        assert_eq!(
            super::snap_of("firefox_firefox.desktop").as_deref(),
            Some("firefox")
        );
        assert_eq!(
            super::snap_of("chromium_chromium.desktop").as_deref(),
            Some("chromium")
        );
        assert_eq!(super::snap_of("firefox.desktop"), None);
        assert_eq!(super::snap_of("google-chrome.desktop"), None);
        assert_eq!(super::snap_of("../x_y.desktop"), None);
    }

    #[test]
    fn only_addresses_local_mixtape_makes_are_opened() {
        let secret = "a".repeat(64);
        assert!(super::well_formed(&format!(
            "http://127.0.0.1:4321/{secret}/"
        )));
        for bad in [
            format!("http://127.0.0.1:4321/{secret}"),
            format!("http://127.0.0.1:99999/{secret}/"),
            format!("http://evil.example:4321/{secret}/"),
            format!("http://127.0.0.1:4321/{}/", "z".repeat(64)),
            "http://127.0.0.1:4321/\"><script>/".to_owned(),
            String::new(),
        ] {
            assert!(!super::well_formed(&bad), "{bad}");
        }
    }
}

/// How long Local Mixtape waits for a request before it stops.
const IDLE: Duration = Duration::from_hours(1);

/// What `mixtaped ui` should do once the page is served.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Open {
    /// Open the system browser on it.
    Browser,
    /// Print the address (with its secret) for this login to paste.
    Print,
}

/// A fresh secret: 244 random bits from two v4 UUIDs, as the hub makes its tokens.
pub(crate) fn token() -> String {
    format!(
        "{}{}",
        uuid::Uuid::new_v4().simple(),
        uuid::Uuid::new_v4().simple()
    )
}

/// Where a running Local Mixtape is, and the page that sends the browser there.
struct Running {
    /// Held locked while Local Mixtape serves, and holding its address (with its secret):
    /// proof that the address is still ours. Empty while one is starting or after it stops.
    lock: PathBuf,
    /// A page that redirects to the address, for the browser to open.
    opener: PathBuf,
}

impl Running {
    fn new(dir: &Path, opener_dir: Option<PathBuf>) -> Self {
        Self {
            lock: dir.join("lock"),
            opener: opener_dir
                .unwrap_or_else(|| dir.to_path_buf())
                .join("mixtape-open.html"),
        }
    }

    /// The lock, held by this process from now on; Err(None) when another Local Mixtape
    /// holds it.
    fn take(&self) -> Result<std::fs::File, Option<String>> {
        let dir = self.lock.parent().unwrap_or(Path::new("."));
        fsx::private_dir(dir).map_err(|e| Some(format!("can't make {}: {e}", dir.display())))?;
        let file = std::fs::OpenOptions::new()
            .create(true)
            .truncate(false)
            .read(true)
            .write(true)
            .mode(0o600)
            .open(&self.lock)
            .map_err(|e| Some(format!("can't open {}: {e}", self.lock.display())))?;
        match file.try_lock() {
            Ok(()) => Ok(file),
            Err(std::fs::TryLockError::WouldBlock) => Err(None),
            Err(std::fs::TryLockError::Error(e)) => {
                Err(Some(format!("can't lock {}: {e}", self.lock.display())))
            }
        }
    }

    /// The address the Local Mixtape holding the lock wrote, waiting a moment for one that
    /// is still starting.
    fn address_of_holder(&self) -> Result<String, String> {
        for _ in 0..30 {
            let text = std::fs::read_to_string(&self.lock).unwrap_or_default();
            let address = text.trim();
            if well_formed(address) {
                return Ok(address.to_owned());
            }
            std::thread::sleep(Duration::from_millis(100));
        }
        Err("Local Mixtape is starting or stopping; try again in a moment".to_owned())
    }

    /// Records the address in the held lock file and writes the opening page.
    fn write(&self, lock: &mut std::fs::File, address: &str) -> std::io::Result<()> {
        use std::io::Write as _;
        std::fs::set_permissions(&self.lock, std::fs::Permissions::from_mode(0o600))?;
        lock.set_len(0)?;
        lock.write_all(format!("{address}\n").as_bytes())?;
        lock.sync_all()?;
        self.write_opener(address)
    }

    fn write_opener(&self, address: &str) -> std::io::Result<()> {
        let page = format!(
            "<!doctype html><meta charset=\"utf-8\"><meta name=\"referrer\" content=\"no-referrer\">\
<meta http-equiv=\"refresh\" content=\"0;url={address}\"><title>Mixtape</title>\
<p>Opening Mixtape…</p>\n"
        );
        fsx::write_private(&self.opener, page.as_bytes())
    }

    fn remove(&self, lock: &std::fs::File) {
        let _ = lock.set_len(0);
        let _ = std::fs::remove_file(&self.opener);
    }
}

/// An address Local Mixtape itself makes: `http://127.0.0.1:<port>/<hex secret>/`, nothing
/// else (it goes into a page as a redirect).
fn well_formed(address: &str) -> bool {
    let Some(rest) = address.strip_prefix("http://127.0.0.1:") else {
        return false;
    };
    let Some((port, secret)) = rest.split_once('/') else {
        return false;
    };
    let secret = secret.strip_suffix('/').unwrap_or("");
    port.parse::<u16>().is_ok()
        && secret.len() == 64
        && secret.bytes().all(|b| b.is_ascii_hexdigit())
}

/// Where the page that opens Local Mixtape goes: a 0700 folder the browser can read. On
/// Linux that is the login's runtime folder, or, when the default browser is a snap
/// (which can't read hidden folders in the home), that snap's own folder inside it.
fn opener_dir(runtime: Option<&Path>) -> Option<PathBuf> {
    if cfg!(target_os = "macos") {
        return None;
    }
    let runtime = runtime?;
    let snap = std::process::Command::new("xdg-settings")
        .args(["get", "default-web-browser"])
        .stdin(std::process::Stdio::null())
        .stderr(std::process::Stdio::null())
        .output()
        .ok()
        .and_then(|o| String::from_utf8(o.stdout).ok())
        .and_then(|desktop| snap_of(desktop.trim()));
    Some(match snap {
        Some(name) if Path::new("/snap").join(&name).is_dir() => {
            runtime.join(format!("snap.{name}"))
        }
        _ => runtime.to_path_buf(),
    })
}

/// The snap a desktop file belongs to: snaps name theirs `<snap>_<app>.desktop`.
fn snap_of(desktop: &str) -> Option<String> {
    let stem = desktop.strip_suffix(".desktop")?;
    let (snap, _) = stem.split_once('_')?;
    let plain = !snap.is_empty()
        && snap
            .chars()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '-');
    plain.then(|| snap.to_owned())
}

/// Runs `mixtaped ui`: opens a Local Mixtape that is already running, or serves a new one
/// until it has had no request for an hour (or is stopped). `runtime` is the login's
/// runtime folder (`XDG_RUNTIME_DIR`), where the opening page goes on Linux.
///
/// # Errors
/// The address couldn't be bound or its files written.
pub fn run(paths: &Paths, open: Open, runtime: Option<&Path>) -> Result<(), String> {
    let running = Running::new(&paths.ui, opener_dir(runtime));
    let mut lock = match running.take() {
        Ok(lock) => lock,
        Err(None) => {
            let address = running.address_of_holder()?;
            running
                .write_opener(&address)
                .map_err(|e| format!("can't write the page that opens Local Mixtape: {e}"))?;
            show(&running, &address, open);
            return Ok(());
        }
        Err(Some(e)) => return Err(e),
    };
    let listener = std::net::TcpListener::bind(("127.0.0.1", 0))
        .map_err(|e| format!("can't listen on 127.0.0.1: {e}"))?;
    let port = listener.local_addr().map_err(|e| e.to_string())?.port();
    listener.set_nonblocking(true).map_err(|e| e.to_string())?;
    let gate = Arc::new(Gate::new(port));
    let address = gate.address();
    running
        .write(&mut lock, &address)
        .map_err(|e| format!("can't write Local Mixtape's address: {e}"))?;

    let runtime = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .map_err(|e| e.to_string())?;
    let result = runtime.block_on(async {
        let listener = tokio::net::TcpListener::from_std(listener).map_err(|e| e.to_string())?;
        let app = app(Arc::new(paths.clone()), Arc::clone(&gate));
        show(&running, &address, open);
        // Not a graceful shutdown: a half-sent request from anyone on the machine would
        // keep it open for good. Open connections are dropped with the runtime.
        let serve = axum::serve(listener, app.into_make_service()).into_future();
        tokio::select! {
            r = serve => r.map_err(|e| e.to_string()),
            () = stop(Arc::clone(&gate)) => Ok(()),
        }
    });
    running.remove(&lock);
    drop(runtime);
    result
}

/// Opens the browser on the redirect file, or prints the address.
fn show(running: &Running, address: &str, open: Open) {
    if open == Open::Print || !open_browser(&running.opener) {
        println!("Local Mixtape is at {address}");
        println!(
            "Open it in a browser on this machine. Anyone with this address can use it as you."
        );
    }
}

/// Asks the desktop to open `file` in the default browser. False when there's no way.
fn open_browser(file: &Path) -> bool {
    let program = if cfg!(target_os = "macos") {
        "open"
    } else {
        "xdg-open"
    };
    std::process::Command::new(program)
        .arg(file)
        .stdin(std::process::Stdio::null())
        .stdout(std::process::Stdio::null())
        .stderr(std::process::Stdio::null())
        .status()
        .is_ok_and(|s| s.success())
}

/// Resolves when the page has had no request for [`IDLE`], or on Ctrl-C, a closed
/// terminal or a request to stop.
async fn stop(gate: Arc<Gate>) {
    use tokio::signal::unix::{SignalKind, signal};
    let quiet = async {
        loop {
            tokio::time::sleep(Duration::from_mins(1)).await;
            if gate.idle_for() >= IDLE.as_secs() {
                break;
            }
        }
    };
    let on = |kind| async move {
        match signal(kind) {
            Ok(mut s) => {
                s.recv().await;
            }
            Err(_) => std::future::pending::<()>().await,
        }
    };
    tokio::select! {
        () = quiet => {}
        _ = tokio::signal::ctrl_c() => {}
        () = on(SignalKind::terminate()) => {}
        () = on(SignalKind::hangup()) => {}
    }
}

/// The shared state of every page.
#[derive(Clone, Debug)]
pub(crate) struct Ui {
    pub paths: Arc<Paths>,
    pub gate: Arc<Gate>,
}

/// The router, behind the gate. Every path below is reached as `/<secret>/...`; the gate
/// strips the secret before the routes see the request.
pub fn app(paths: Arc<Paths>, gate: Arc<Gate>) -> Router {
    let ui = Ui {
        paths,
        gate: Arc::clone(&gate),
    };
    let pages = Router::new()
        .route("/", get(machine::page))
        .route("/next", get(machine::next))
        .route("/bring", post(act::bring))
        .route("/proposals", get(act::proposals))
        .route("/proposals/hub", get(act::proposals_hub))
        .route("/proposals/send", post(act::send_now))
        .route("/proposals/remove", post(act::remove))
        .route("/off", get(act::off_page).post(act::switch))
        .route("/projects", get(project::list))
        .route(
            "/projects/{project}/{skill}",
            get(project::open).post(project::save),
        )
        .route("/alive", get(|| async { gate::ALIVE }))
        .route("/static/{*path}", get(assets::serve))
        .fallback(gate::not_found)
        .with_state(ui);
    let gated = axum::middleware::from_fn_with_state(gate, gate::check).layer(pages);
    Router::new().fallback_service(gated)
}

#[derive(askama::Template)]
#[template(path = "ui/message.html")]
struct MessagePage {
    page: page::Frame,
    message: String,
}

/// A page that only says something, with a way back: a change that couldn't be made.
pub(crate) fn message_page(ui: &Ui, title: &str, message: &str) -> String {
    use askama::Template as _;
    let page = page::Frame::new(ui, "", title);
    MessagePage {
        page,
        message: message.to_owned(),
    }
    .render()
    .unwrap_or_else(|_| message.to_owned())
}

/// The answer when a page can't be made.
pub(crate) fn failed() -> axum::response::Response {
    use axum::response::IntoResponse as _;
    (
        axum::http::StatusCode::INTERNAL_SERVER_ERROR,
        "Something went wrong.\n",
    )
        .into_response()
}

/// How long ago `at` was, in words: "just now", "3 minutes ago", "2 days ago".
pub(crate) fn when(at: u64, now: u64) -> String {
    let ago = now.saturating_sub(at);
    let (n, one, many) = match ago {
        0..60 => return "just now".to_owned(),
        60..3600 => (ago / 60, "minute", "minutes"),
        3600..86_400 => (ago / 3600, "hour", "hours"),
        _ => (ago / 86_400, "day", "days"),
    };
    format!("{n} {} ago", if n == 1 { one } else { many })
}

/// When the page last had a request, for [`IDLE`].
#[derive(Debug, Default)]
pub(crate) struct Clock(AtomicU64);

impl Clock {
    pub(crate) fn now() -> u64 {
        crate::release::now_secs()
    }

    pub(crate) fn touch(&self) {
        self.0.store(Self::now(), Ordering::Relaxed);
    }

    pub(crate) fn idle_for(&self) -> u64 {
        Self::now().saturating_sub(self.0.load(Ordering::Relaxed))
    }
}
