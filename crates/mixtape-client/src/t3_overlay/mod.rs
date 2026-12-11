//! Zero-fork T3 Code Mixtape Overlay (`mxtp t3-overlay`).
//!
//! Runs a loopback-only (`127.0.0.1:<port>`) signed custom-frontend proxy speaking T3 Code's
//! `View → Use Custom Frontend…` ML-DSA-44 protocol. Proxies T3's live stock UI from
//! `~/.t3/userdata/server-runtime.json`, injects a closed Shadow-DOM Mixtape pill & drawer
//! (`/ __mixtape__/overlay.js`), and serves a strict Origin/Host/Bearer-gated loopback JSON
//! API (`/__mixtape__/api/*`) bridged to `<hub>/gateway/mixtape`.

pub mod api;
pub mod crypto;
pub mod onboarding;
pub mod proxy;
pub mod session;
pub mod upstream;

use std::future::{Future, IntoFuture as _};
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicU16, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use axum::Router;
use axum::routing::get;
use mixtape_core::board::MachineBoardReport;
use tokio::sync::broadcast;
use zeroize::Zeroizing;

use crate::config::{DEFAULT_T3_OVERLAY_PORT, Paths};

pub use crypto::OverlayIdentity;
pub use session::{OverlaySession, OverlaySessionGuard, session_path};
pub use upstream::UpstreamOrigin;

/// Default loopback port for `mxtp t3-overlay`.
pub const DEFAULT_PORT: u16 = DEFAULT_T3_OVERLAY_PORT;

/// Optional test override for desktop detection in `/__mixtape__/api/open-hub`.
#[derive(Clone, Debug, Default)]
pub struct DesktopOpenConfig {
    /// Unix socket paths to try for focusing an already-running Mixtape Desktop instance.
    pub socket_candidates: Vec<PathBuf>,
    /// Binary paths (Linux) or `.app` bundle paths (macOS) to try launching.
    pub binary_candidates: Vec<PathBuf>,
    /// Whether to also search `$PATH` for `mixtape-desktop` on Linux.
    #[cfg(not(target_os = "macos"))]
    pub search_path: bool,
}

/// Monotonic-generation cache state for `/__mixtape__/api/board`.
///
/// An in-flight `GET /board` captures `generation` before running `sqlite3` and only populates
/// `entry` if `generation` has not been bumped by an intervening `POST /board/action`.
#[derive(Debug, Default)]
pub(crate) struct BoardCacheState {
    pub(crate) generation: u64,
    pub(crate) entry: Option<(Instant, MachineBoardReport)>,
}

/// Shared server state for the overlay proxy and loopback API.
#[derive(Debug)]
pub struct OverlayState {
    pub paths: Paths,
    pub identity: OverlayIdentity,
    pub upstream: UpstreamOrigin,
    pub http: reqwest::Client,
    /// Actual bound loopback port (updated after `TcpListener::bind` when port `0` is used).
    port: AtomicU16,
    /// Heartbeat cadence for `/@t3code/desktop-frontend` (15s in production; shorter in tests).
    pub heartbeat: Duration,
    /// Retry budget for cold-start upstream connects / `server-runtime.json` readiness (4s default).
    pub startup_retry_budget: Duration,
    /// Maximum upstream response bytes buffered before aborting with `502` (64 MiB default).
    pub max_bytes: usize,
    /// Optional test override `(hub_origin, gateway_token)` bypassing disk lookup.
    pub gateway_override: Option<(String, Zeroizing<String>)>,
    /// Optional test override for Mixtape Desktop socket/binary detection in `/open-hub`.
    pub desktop_open_override: Option<DesktopOpenConfig>,
    /// True while a local sync pass triggered from the drawer is running.
    pub syncing: AtomicBool,
    /// Disables spawning `mxtp run` during tests.
    pub disable_local_sync: bool,
    /// Optional test override for `~/.t3/userdata` when collecting Live Work Board state or previews.
    pub t3_userdata_override: Option<PathBuf>,
    /// Optional test override for the `t3` CLI binary used by `/__mixtape__/api/board/action`.
    pub board_t3_bin_override: Option<PathBuf>,
    /// Optional test override for the `sqlite3` CLI binary used by `/__mixtape__/api/board`.
    pub board_sqlite3_bin_override: Option<PathBuf>,
    /// Short in-memory TTL for caching `/__mixtape__/api/board` snapshots (2s default).
    pub board_cache_ttl: Duration,
    /// TTL for short-lived file-bound HMAC preview grants (5 minutes default).
    pub board_preview_grant_ttl: Duration,
    /// Cached Live Work Board snapshot with monotonic invalidation generation.
    pub(crate) board_cache: Mutex<BoardCacheState>,
    /// Broadcast channel closed/sent on shutdown so open SSE streams end cleanly.
    pub shutdown_tx: broadcast::Sender<()>,
}

impl OverlayState {
    /// Builds production state for `paths` bound on `127.0.0.1:<port>`.
    ///
    /// # Errors
    /// If the persistent ML-DSA-44 keypair or HTTP client cannot be initialized.
    pub fn new(paths: Paths, port: u16) -> Result<Self, String> {
        let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key)?;
        let upstream = UpstreamOrigin::from_home(&paths.home, port);
        Self::with_parts(paths, identity, upstream, port)
    }

    /// Builds state from explicit parts (used by [`Self::new`] and integration tests).
    ///
    /// # Errors
    /// If the HTTP client cannot be constructed.
    pub fn with_parts(
        paths: Paths,
        identity: OverlayIdentity,
        upstream: UpstreamOrigin,
        port: u16,
    ) -> Result<Self, String> {
        let http = reqwest::Client::builder()
            .no_proxy()
            .redirect(reqwest::redirect::Policy::none())
            .connect_timeout(Duration::from_secs(5))
            .build()
            .map_err(|e| format!("couldn't build HTTP client: {e}"))?;
        let (shutdown_tx, _) = broadcast::channel(4);
        Ok(Self {
            paths,
            identity,
            upstream,
            http,
            port: AtomicU16::new(port),
            heartbeat: proxy::DESKTOP_FRONTEND_HEARTBEAT,
            startup_retry_budget: proxy::DEFAULT_STARTUP_RETRY_BUDGET,
            max_bytes: proxy::DESKTOP_FRONTEND_MAX_BYTES,
            gateway_override: None,
            desktop_open_override: None,
            syncing: AtomicBool::new(false),
            disable_local_sync: false,
            t3_userdata_override: None,
            board_t3_bin_override: None,
            board_sqlite3_bin_override: None,
            board_cache_ttl: Duration::from_secs(2),
            board_preview_grant_ttl: Duration::from_secs(api::BOARD_PREVIEW_GRANT_TTL_SECS),
            board_cache: Mutex::new(BoardCacheState::default()),
            shutdown_tx,
        })
    }

    /// The bound loopback port.
    #[must_use]
    pub fn port(&self) -> u16 {
        self.port.load(Ordering::Relaxed)
    }
}

/// Constructs the full axum router for the T3 Code Mixtape overlay.
pub fn app(state: Arc<OverlayState>) -> Router {
    Router::new()
        .route(proxy::DESKTOP_FRONTEND_WATCH_PATH, get(proxy::handle_watch))
        .route(proxy::OVERLAY_SCRIPT_PATH, get(proxy::handle_overlay_js))
        .route(
            proxy::OVERLAY_CORE_SCRIPT_PATH,
            get(proxy::handle_overlay_core_js),
        )
        .route(proxy::OVERLAY_FONT_PATH, get(proxy::handle_overlay_font))
        .route(
            api::BOARD_PREVIEW_GRANT_ROUTE,
            get(api::get_board_preview_granted),
        )
        .fallback(proxy::handle_proxy)
        .with_state(Arc::clone(&state))
        .nest("/__mixtape__/api", api::router(state))
}

/// Serves the overlay router on an already-bound loopback `listener`, publishing the private
/// `0600` `<state_dir>/run/overlay-session.json` before accepting requests and removing it
/// cleanly when `shutdown` completes (only if still owned by this process/token).
///
/// `/__mixtape__/api/*` serves cleanly even when T3 Code is not running (`server-runtime.json`
/// is absent), enabling standalone loopback clients such as Herdr Desktop Mods.
///
/// # Errors
/// If `overlay-session.json` cannot be published safely or the HTTP server fails.
pub async fn serve_with_session(
    listener: tokio::net::TcpListener,
    state: Arc<OverlayState>,
    shutdown: impl Future<Output = ()>,
) -> Result<(), String> {
    let actual_port = listener.local_addr().map_err(|e| e.to_string())?.port();
    state.port.store(actual_port, Ordering::Relaxed);
    let mut session_guard =
        OverlaySessionGuard::publish(&state.paths, actual_port, state.identity.api_token())?;
    let router = app(Arc::clone(&state));
    let serve = axum::serve(listener, router.into_make_service()).into_future();
    let res = tokio::select! {
        r = serve => r.map_err(|e| e.to_string()),
        () = shutdown => {
            let _ = state.shutdown_tx.send(());
            Ok(())
        }
    };
    let _ = session_guard.cleanup();
    res
}

/// Runs `mxtp t3-overlay [--port PORT]` on `127.0.0.1:<port>` until Ctrl-C or SIGTERM.
///
/// # Errors
/// If the ML-DSA-44 keypair, loopback socket, session file, or Tokio runtime cannot be
/// initialized.
pub fn run(paths: &Paths, port: u16) -> Result<(), String> {
    let listener = std::net::TcpListener::bind(("127.0.0.1", port))
        .map_err(|e| format!("can't listen on 127.0.0.1:{port}: {e}"))?;
    let actual_port = listener.local_addr().map_err(|e| e.to_string())?.port();
    listener.set_nonblocking(true).map_err(|e| e.to_string())?;

    let state = Arc::new(OverlayState::new(paths.clone(), actual_port)?);
    println!("Mixtape T3 Code overlay listening at http://127.0.0.1:{actual_port}");
    println!("Frontend fingerprint: {}", state.identity.fingerprint());
    println!(
        "In T3 Code, open View → Use Custom Frontend…, paste http://127.0.0.1:{actual_port}, and choose Trust and Use."
    );

    let runtime = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .map_err(|e| e.to_string())?;
    let res = runtime.block_on(async {
        let listener = tokio::net::TcpListener::from_std(listener).map_err(|e| e.to_string())?;
        serve_with_session(listener, Arc::clone(&state), shutdown_signal()).await
    });
    drop(runtime);
    res
}

/// Runs the T3 overlay silently on a background thread inside `mxtp daemon` when `[t3] overlay = true`.
pub fn spawn_in_daemon(paths: Paths, port: u16) {
    std::thread::spawn(move || {
        let listener = match std::net::TcpListener::bind(("127.0.0.1", port)) {
            Ok(l) => l,
            Err(e) => {
                eprintln!("mxtp: t3-overlay couldn't listen on 127.0.0.1:{port}: {e}");
                return;
            }
        };
        let Ok(actual_port) = listener.local_addr().map(|a| a.port()) else {
            return;
        };
        if listener.set_nonblocking(true).is_err() {
            return;
        }
        let state = match OverlayState::new(paths, actual_port) {
            Ok(s) => Arc::new(s),
            Err(e) => {
                eprintln!("mxtp: t3-overlay couldn't start: {e}");
                return;
            }
        };
        let _session_guard = match OverlaySessionGuard::publish(
            &state.paths,
            actual_port,
            state.identity.api_token(),
        ) {
            Ok(g) => Some(g),
            Err(e) => {
                eprintln!("mxtp: t3-overlay couldn't write overlay-session.json: {e}");
                None
            }
        };
        println!(
            "T3 Code overlay listening at http://127.0.0.1:{actual_port} (fingerprint {}).",
            state.identity.fingerprint()
        );
        let Ok(runtime) = tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
        else {
            return;
        };
        runtime.block_on(async {
            let Ok(listener) = tokio::net::TcpListener::from_std(listener) else {
                return;
            };
            let router = app(Arc::clone(&state));
            let _ = axum::serve(listener, router.into_make_service()).await;
        });
    });
}

async fn shutdown_signal() {
    use tokio::signal::unix::{SignalKind, signal};
    let on = |kind| async move {
        match signal(kind) {
            Ok(mut s) => {
                s.recv().await;
            }
            Err(_) => std::future::pending::<()>().await,
        }
    };
    tokio::select! {
        _ = tokio::signal::ctrl_c() => {}
        () = on(SignalKind::terminate()) => {}
    }
}
