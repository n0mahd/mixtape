//! The hub's web UI.
//!
//! Every request reads a fresh snapshot of the store, so the pages always match git.
//! Access is either Tailscale-gated (behind `tailscale serve`, checking
//! `Tailscale-User-Login` on connections from [`mixtape_tailscale::Serve`]) or standalone
//! passkey-only ([`Access::PasskeyOnly`], fail-closed for all browser pages; API/gateway
//! routes enforce their own bearer token or pairing-code auth). Changes also need a
//! passkey session ([`edit`]).

mod admin_api;
mod app_signin;
mod artifacts;
mod artifacts_api;
mod assets;
mod auth;
mod board;
mod change;
pub mod clients;
mod compress;
mod cookies;
mod core_mcp;
pub mod delegation;
mod distribute;
mod dream;
mod edit;
pub mod events;
pub mod flag_acks;
#[cfg(test)]
mod fork_budget;
mod fragments;
mod gateway;
mod home;
mod hook_ops;
mod hook_pages;
mod hook_repair;
pub mod hub_update;
mod icons;
mod import;
pub mod install;
mod instructions_manage;
mod json_store;
mod library;
mod library_pages;
mod markdown;
mod mcp;
mod mcp_bring_key;
mod mcp_gateway_ui;
mod mcp_keys;
mod mcp_oauth;
mod memory_ops;
mod proposal_review;
mod proposals;
mod qr;
pub mod release;
mod snapshot;
// What an update changes, read from its pinned commits; shared with Local Mixtape.
use mixtape_fs::review;
#[cfg(test)]
mod passkey_only_tests;
mod skill_files;
mod skill_ops;
mod skills_place;
mod sse;
mod subagent_ops;
mod subagent_pages;
#[cfg(test)]
mod test_passkey;
#[cfg(test)]
mod test_repo;
mod tidy;
pub mod tokens;
pub mod trees;
pub mod ui_events;
mod updates;
pub mod views;

use std::sync::Arc;

use askama::Template;
use axum::Router;
use axum::extract::{ConnectInfo, Path, Query, Request, State};
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::middleware::{self, Next};
use axum::response::{Html, IntoResponse, Response};
use axum::routing::{any, delete, get, post, put};
use mixtape_fs::Sources;
use mixtape_tailscale::{Peer, Refused, Serve};
use serde::Deserialize;

use mixtape_core::kernel::Scope;

pub use crate::artifacts::{
    ArtifactConfig, DEFAULT_PUBLIC_BIND, PublicListenerControl, public_router,
};
pub use crate::edit::Writer;
pub use crate::updates::batch::{
    AutoReviewItem, AutoUpdateTickReport, DEFAULT_AUTO_UPDATE_INTERVAL, run_auto_update_tick,
};
use crate::views::{Page, Snapshot};

/// How the hub authenticates incoming requests.
#[derive(Clone, Debug)]
pub enum Access {
    /// Behind `tailscale serve` on a Unix socket: `Tailscale-User-Login` must match
    /// `allowed`, believed only on connections from `serve`'s user id (`SO_PEERCRED`).
    /// Reads are open to listed logins; writes also require a passkey session.
    Tailscale { allowed: Vec<String>, serve: Serve },
    /// Standalone passkey-only mode (no Tailscale): fail-closed for every hub page.
    /// Browser requests require a valid passkey session (else redirect to `/signin`);
    /// API and gateway routes enforce their own bearer token or one-time pairing code;
    /// `Tailscale-User-Login` and `X-Forwarded-User` headers are ignored.
    PasskeyOnly,
}

impl Access {
    /// Tailscale-gated access: only `allowed` logins on connections from `serve`.
    #[must_use]
    pub fn new(allowed: Vec<String>, serve: Serve) -> Self {
        Self::Tailscale { allowed, serve }
    }

    /// Standalone passkey-only access with zero Tailscale dependency.
    #[must_use]
    pub const fn passkey_only() -> Self {
        Self::PasskeyOnly
    }

    /// Whether the hub is running in standalone passkey-only mode.
    #[must_use]
    pub const fn is_passkey_only(&self) -> bool {
        matches!(self, Self::PasskeyOnly)
    }

    /// Whether the request's Tailscale login, which tailscaled must have set, is an
    /// allowed one.
    fn allows_tailscale(&self, req: &Request) -> Result<bool, Refused> {
        let Self::Tailscale { allowed, serve } = self else {
            return Ok(false);
        };
        // Where axum's `ConnectInfo` extractor looks: the socket's, else a test's stand-in.
        let ext = req.extensions();
        let peer = ext.get::<ConnectInfo<Peer>>().map(|c| c.0).or_else(|| {
            ext.get::<axum::extract::connect_info::MockConnectInfo<Peer>>()
                .map(|m| m.0)
        });
        let login = serve.login(peer.as_ref(), req.headers())?;
        Ok(allowed.iter().any(|a| a == login))
    }

    fn serve_uid(&self) -> Option<u32> {
        match self {
            Self::Tailscale { serve, .. } => Some(serve.uid()),
            Self::PasskeyOnly => None,
        }
    }
}

/// Shared state for the [`require_login`] gate middleware.
#[derive(Clone, Debug)]
struct Gate {
    access: Access,
    state: AppState,
}

#[derive(Clone, Debug)]
pub struct AppState {
    sources: Arc<Sources>,
    hub: Arc<str>,
    /// Other machines, shown as not paired until phase 3.
    others: Arc<[String]>,
    /// Passkeys, sessions and saving. None keeps the hub read-only.
    writer: Option<Arc<Writer>>,
    /// The reads of the store, slice by slice, shared by requests (`snapshot`).
    slices: Arc<snapshot::Slices>,
    /// The MCP gateway, when the hub can write (it needs the state folder).
    gateway: Option<Arc<mixtape_gateway::Gateway>>,
    /// Check for updates: the GitHub reader and the last check (`updates`).
    updates: Arc<updates::Updates>,
    /// Bounds concurrent `/api/source/{key}/{commit}` pack streams.
    tree_packs: Arc<tokio::sync::Semaphore>,
    /// Cookie sync's index and vault (decision 0110), when the hub can write.
    cookies: Option<Arc<cookies::CookieHub>>,
    /// Ephemeral Live Work Board store (`<state_dir>/board/`, never in git), when writable.
    board: Option<Arc<board::HubBoardStore>>,
    /// The artifact store (decision 0111), when the hub keeps one.
    artifacts: Option<Arc<dyn mixtape_core::artifacts::port::ArtifactStore>>,
    /// How artifacts are served, and what serving keeps between requests.
    artifact_rt: Arc<artifacts::Runtime>,
    /// True when serving in standalone [`Access::PasskeyOnly`] mode (set by [`router`]).
    passkey_only: bool,
    /// Monotonic generation counter and broadcast channel for owner `/ui/events` SSE streams.
    pub(crate) ui_events: ui_events::UiEvents,
    /// Quiet background release checker and fail-closed Hub/`dist/` self-updater.
    pub(crate) hub_updater: Arc<hub_update::HubUpdater>,
}

impl AppState {
    #[must_use]
    pub fn new(sources: Sources, hub: &str, others: Vec<String>, writer: Option<Writer>) -> Self {
        let updates = Arc::new(updates::Updates::new(
            &sources,
            writer.as_ref().map(|w| w.state_dir.as_path()),
        ));
        if let Some(w) = &writer {
            w.machines.seed(&others);
        }
        let sources = Arc::new(sources);
        let gateway = writer.as_ref().and_then(|w| {
            mixtape_gateway::Gateway::open(&w.state_dir, &sources.home)
                .map_err(|e| tracing::warn!("the MCP gateway is off: {e}"))
                .ok()
                .map(|gw| {
                    gw.set_hub_origin(&w.origin);
                    gw.set_guard(gateway::guard(Arc::clone(&sources)));
                    Arc::new(gw)
                })
        });
        let ui_events = ui_events::UiEvents::new();
        let cookies = writer.as_ref().and_then(|w| {
            cookies::CookieHub::open(&w.state_dir, &w.origin)
                .map_err(|e| tracing::warn!("cookie sync is off: {e}"))
                .ok()
                .map(|c| Arc::new(c.with_ui_events(ui_events.clone())))
        });
        let board = writer.as_ref().and_then(|w| {
            board::HubBoardStore::open(&w.state_dir)
                .map_err(|e| tracing::warn!("live work board store is off: {e}"))
                .ok()
                .map(|b| Arc::new(b.with_ui_events(ui_events.clone())))
        });
        let hub_updater = Arc::new(hub_update::HubUpdater::new(
            writer.as_ref().map(|w| w.state_dir.clone()),
            ui_events.clone(),
        ));
        Self {
            cookies,
            board,
            gateway,
            updates,
            sources,
            hub: Arc::from(hub),
            others: others.into(),
            writer: writer.map(Arc::new),
            slices: Arc::new(snapshot::Slices::default()),
            tree_packs: Arc::new(tokio::sync::Semaphore::new(trees::MAX_CONCURRENT_PACKS)),
            artifacts: None,
            artifact_rt: Arc::new(artifacts::Runtime::new(ArtifactConfig::default())),
            passkey_only: false,
            ui_events,
            hub_updater,
        }
    }

    /// The artifact store and how its public side is set up (`hub.toml`, merged with any
    /// UI-configured settings persisted in `<state_dir>/artifacts/public.json`). Without it
    /// the Artifacts switch, pages and public listener stay off.
    #[must_use]
    pub fn with_artifacts(
        mut self,
        store: Arc<dyn mixtape_core::artifacts::port::ArtifactStore>,
        mut config: ArtifactConfig,
    ) -> Self {
        if let Some(w) = self.writer.as_ref() {
            let hub_host = artifacts::settings::host_from_origin(w.origin());
            let domains = store.domains().unwrap_or_default();
            let persisted = artifacts::settings::load_public_settings(
                &w.state_dir,
                hub_host.as_deref(),
                &domains,
            );
            if config.bind.is_none() {
                config.bind = persisted.bind;
            }
            if config.public_url.is_none() {
                config.public_url = persisted.public_url;
            }
        }
        self.artifacts = Some(ui_events::NotifyingArtifactStore::wrap(
            store,
            self.ui_events.clone(),
        ));
        self.artifact_rt = Arc::new(artifacts::Runtime::new(config));
        self
    }

    /// Marks whether `artifact_bind` and/or `artifact_public_url` were explicitly configured
    /// in `hub.toml` (so the web UI displays them as config-file-managed and refuses to
    /// overwrite them).
    #[must_use]
    pub fn with_artifact_file_locks(
        self,
        bind_from_file: bool,
        public_url_from_file: bool,
    ) -> Self {
        self.artifact_rt
            .set_file_locks(bind_from_file, public_url_from_file);
        self
    }

    /// Wires live start/rebind/stop control for the isolated public artifact listener.
    #[must_use]
    pub fn with_public_listener_control(self, control: Arc<dyn PublicListenerControl>) -> Self {
        self.artifact_rt.set_listener_control(control);
        self
    }

    /// Returns the currently active public artifact listener bind address, if any.
    #[must_use]
    pub fn artifact_bind(&self) -> Option<String> {
        self.artifact_rt.bind()
    }

    /// Returns a snapshot of the current live artifact serving config.
    #[must_use]
    pub fn artifact_config(&self) -> ArtifactConfig {
        self.artifact_rt.config()
    }

    /// Clears the live in-memory `bind` address (used at startup if a UI-saved port cannot
    /// be bound so the hub still boots cleanly and the owner can pick another port).
    pub fn clear_artifact_bind(&self) {
        let mut cfg = self.artifact_rt.config();
        cfg.bind = None;
        self.artifact_rt.set_config(cfg);
    }

    /// Stops the live public artifact listener if one is running.
    pub async fn stop_public_listener(&self) {
        if let Some(ctrl) = self.artifact_rt.listener_control() {
            let _ = ctrl.apply(self.clone(), None).await;
        }
    }

    /// Starts the artifact store's daily upkeep (Recently deleted past 30 days, orphan
    /// blobs), when the hub has a store.
    #[must_use]
    pub fn spawn_artifact_upkeep(&self) -> Option<tokio::task::JoinHandle<()>> {
        self.artifacts.clone().map(artifacts::spawn_upkeep)
    }

    /// Attaches the in-place restart signal channel from `mixtape-hub` so a successful Hub
    /// self-update triggers graceful shutdown and `CommandExt::exec` into the new binary.
    #[must_use]
    pub fn with_restart_sender(
        self,
        tx: tokio::sync::watch::Sender<Option<std::path::PathBuf>>,
    ) -> Self {
        self.hub_updater.set_restart_sender(tx);
        self
    }

    /// Starts the quiet background Hub update check loop (15s startup delay + 6h cadence),
    /// returning `None` when `MIXTAPE_DISABLE_UPDATE_CHECK` is enabled.
    #[must_use]
    pub fn spawn_hub_update_loop(&self) -> Option<tokio::task::JoinHandle<()>> {
        hub_update::spawn_background_check(Arc::clone(&self.hub_updater))
    }

    /// For tests only: replaces the [`hub_update::HubUpdater`] with a test instance pointing
    /// at a local mock release server.
    #[cfg(any(test, feature = "testing"))]
    #[doc(hidden)]
    #[must_use]
    pub fn with_hub_updater(mut self, updater: Arc<hub_update::HubUpdater>) -> Self {
        self.hub_updater = updater;
        self
    }

    /// How the hub walls off the MCP servers it runs, found once by the binary at start.
    /// Without it no hub-run server starts.
    #[must_use]
    pub fn with_hub_walls(self, walls: mixtape_gateway::sandbox::Walls) -> Self {
        if let Some(gw) = &self.gateway {
            gw.set_walls(walls);
        }
        self
    }

    /// Where the `skills` CLI keeps its global lock on this machine. The binary works it
    /// out (the CLI honours `XDG_STATE_HOME`); without this, `~/.agents/.skill-lock.json`.
    #[must_use]
    pub fn with_skills_lock(mut self, global_lock: std::path::PathBuf) -> Self {
        self.updates = Arc::new(updates::Updates::with(
            updates::GITHUB_API,
            global_lock,
            self.writer.as_ref().map(|w| w.state_dir.as_path()),
        ));
        self
    }

    /// For tests only: reads skill sources from a stand-in for GitHub's API on
    /// `http://127.0.0.1:<port>` and the `skills` CLI's global lock from `global_lock`,
    /// so a test never reaches the network or the machine's own lock.
    ///
    /// # Panics
    /// If `api` isn't a loopback `http://127.0.0.1:` address.
    #[cfg(any(test, feature = "testing"))]
    #[doc(hidden)]
    #[must_use]
    pub fn with_github_stand_in(mut self, api: &str, global_lock: std::path::PathBuf) -> Self {
        assert!(
            api.starts_with("http://127.0.0.1:"),
            "the GitHub stand-in must be on 127.0.0.1"
        );
        self.updates = Arc::new(updates::Updates::with(
            api,
            global_lock,
            self.writer.as_ref().map(|w| w.state_dir.as_path()),
        ));
        self
    }

    /// For tests only: flushes queued gateway audit-log entries to `gateway-log.jsonl`
    /// synchronously so disk assertions never race the background writer.
    #[cfg(any(test, feature = "testing"))]
    #[doc(hidden)]
    pub fn flush_gateway_log(&self) {
        if let Some(gw) = &self.gateway {
            gw.log.flush();
        }
    }

    /// Current timed background sync delegation status (never includes secret keys).
    #[must_use]
    pub fn delegation_status(&self) -> delegation::DelegationStatus {
        self.writer
            .as_ref()
            .map_or_else(delegation::DelegationStatus::default, |w| {
                w.delegation.status(clients::now())
            })
    }

    /// The names machines were paired under (mxtp's `--machine`).
    pub(crate) fn paired_machines(&self) -> Vec<String> {
        self.writer
            .as_ref()
            .map_or_else(Vec::new, |w| w.clients.list())
            .into_iter()
            .map(|c| c.machine)
            .collect()
    }

    /// The name this hub's own machine was paired under, which a "this machine only" hook
    /// is limited to: the paired machine called like the hub (ignoring case). Err: no
    /// paired machine is, so such a limit would hold no machine.
    pub(crate) fn this_machine(&self) -> Result<String, String> {
        crate::hook_repair::paired_as(&self.hub, &self.paired_machines())
    }

    pub(crate) fn known_machines(&self) -> Vec<String> {
        self.writer
            .as_ref()
            .map_or_else(|| self.others.to_vec(), |w| w.machines.list())
    }

    /// Everything the pages show of the store ([`snapshot`]): read at most once at a
    /// time, shared for a few seconds, and never from before the last save.
    async fn snapshot(&self) -> Result<Arc<Snapshot>, AppError> {
        Ok(self.cached().await?.0)
    }

    /// [`AppState::snapshot`] with the slot that keeps the Instructions pages' facts for
    /// as long as that snapshot serves.
    async fn cached(&self) -> Result<(Arc<Snapshot>, instructions_manage::FactsSlot), AppError> {
        self.watch();
        let this = self.clone();
        let read: snapshot::Read<snapshot::Full> = Arc::new(move || {
            let s = this.clone();
            Box::pin(async move { s.read_full().await })
        });
        let full = self
            .slices
            .full
            .get(&self.slices.generation, read)
            .await
            .ok_or(AppError::Internal)?;
        Ok((Arc::clone(&full.snap), Arc::clone(&full.instructions)))
    }

    /// Reads the full snapshot, on the catalog slice (shared with the MCP server).
    async fn read_full(&self) -> Option<snapshot::Full> {
        let catalog = self.catalog().await.ok()?;
        let sources = Arc::clone(&self.sources);
        let lock = self.updates.global_lock().to_path_buf();
        let cache = Arc::clone(&self.slices.cache);
        let writer = self.writer.clone();
        let c = Arc::clone(&catalog);
        let snap = tokio::task::spawn_blocking(move || {
            let harnesses = mixtape_fs::scan_harnesses(&sources);
            let library = library::Index::read(&sources, &lock, &c, &harnesses, Some(&cache));
            let outside = mixtape_fs::outside::scan_with(
                &sources,
                &c,
                &harnesses,
                &mixtape_fs::outside::Rules::default(),
                Some(&cache),
            );
            let dismissed_flags = writer
                .as_ref()
                .map_or_else(std::collections::BTreeSet::new, |w| {
                    flag_acks::active_dismissals(&sources, &c, &w.flag_acks)
                });
            Snapshot {
                catalog: c,
                harnesses,
                projects: mixtape_fs::scan_projects(&sources),
                library,
                outside,
                delivered: false,
                dismissed_flags,
            }
        })
        .await
        .ok()?;
        Some(snapshot::Full {
            snap: Arc::new(Snapshot {
                delivered: distribute::delivered(self).await,
                ..snap
            }),
            instructions: instructions_manage::FactsSlot::default(),
        })
    }

    /// The store's items alone, without anything outside Mixtape or the agents' folders:
    /// what the built-in MCP server reads.
    async fn catalog(&self) -> Result<Arc<mixtape_core::catalog::Catalog>, AppError> {
        self.watch();
        let sources = Arc::clone(&self.sources);
        let cache = Arc::clone(&self.slices.cache);
        let read: snapshot::Read<mixtape_core::catalog::Catalog> = Arc::new(move || {
            let (sources, cache) = (Arc::clone(&sources), Arc::clone(&cache));
            Box::pin(async move {
                tokio::task::spawn_blocking(move || {
                    mixtape_fs::load_catalog_with(&sources, Some(&cache))
                })
                .await
                .ok()
            })
        });
        self.slices
            .catalog
            .get(&self.slices.generation, read)
            .await
            .ok_or(AppError::Internal)
    }

    /// What a page's header needs: the projects for the scope picker, and the problem
    /// count of the last catalog read when there has been one. It never reads the catalog.
    async fn frame(&self) -> Result<snapshot::Frame, AppError> {
        self.watch();
        let sources = Arc::clone(&self.sources);
        let read: snapshot::Read<Vec<mixtape_core::distribution::ProjectView>> =
            Arc::new(move || {
                let sources = Arc::clone(&sources);
                Box::pin(async move {
                    tokio::task::spawn_blocking(move || mixtape_fs::scan_projects(&sources))
                        .await
                        .ok()
                })
            });
        let projects = self
            .slices
            .projects
            .get(&self.slices.generation, read)
            .await
            .ok_or(AppError::Internal)?;
        let problems = self.slices.catalog.peek().map_or(0, |c| c.problems.len());
        Ok(snapshot::Frame { projects, problems })
    }

    /// This machine's agent folders, for the Machines page, without reading the store or
    /// comparing any folder.
    async fn machine_facts(&self) -> Result<Arc<snapshot::MachineFacts>, AppError> {
        self.watch();
        let sources = Arc::clone(&self.sources);
        let read: snapshot::Read<snapshot::MachineFacts> = Arc::new(move || {
            let sources = Arc::clone(&sources);
            Box::pin(async move {
                let harnesses =
                    tokio::task::spawn_blocking(move || mixtape_fs::scan_harnesses(&sources))
                        .await
                        .ok()?;
                Some(snapshot::MachineFacts { harnesses })
            })
        });
        self.slices
            .machine
            .get(&self.slices.generation, read)
            .await
            .ok_or(AppError::Internal)
    }

    /// Starts the store watcher, once, from inside the runtime.
    fn watch(&self) {
        let mut extra = vec![self.updates.global_lock().to_path_buf()];
        let fallback = mixtape_fs::lock::global_lock_path(&self.sources.home, None);
        if fallback != extra[0] {
            extra.push(fallback);
        }
        self.slices.watch(&self.sources, extra);
    }

    /// Loads the MCP gateway's servers from the latest signed update, starting any that
    /// the hub runs. The hub calls this once before serving; sending an update calls it
    /// again.
    pub async fn load_gateway(&self) {
        gateway::reload(self).await;
    }

    /// Spawns the background skill auto-update loop, checking opted-in skills every
    /// `interval`.
    #[must_use]
    pub fn spawn_auto_update_loop(
        &self,
        interval: std::time::Duration,
    ) -> tokio::task::JoinHandle<()> {
        updates::Updates::spawn_auto_update_loop(self.clone(), interval)
    }

    /// Starts background sync's watcher (decision 0108): it sends what waits at start, and
    /// then every commit made outside the hub's pages (an agent's write, a `git commit` in
    /// a terminal) once the repos' refs move, retrying a failed push with a growing pause.
    /// None on a read-only hub.
    #[must_use]
    pub fn spawn_background_sync(&self) -> Option<tokio::task::JoinHandle<()>> {
        distribute::worker::watch(self)
    }

    /// Ends every machine's wake stream (`GET /api/events`) and every owner UI stream
    /// (`GET /ui/events`) and opens no more, so the hub's graceful shutdown isn't held
    /// open by them. The hub calls this when it is asked to stop.
    pub fn stop_events(&self) {
        if let Some(w) = &self.writer {
            w.wake.stop();
        }
        self.ui_events.stop();
    }

    /// Marks every read of the store out of date, so the next page shows a change just
    /// made, and notifies open owner UI streams. It waits for nothing
    /// (`snapshot::Slices::invalidate`); it stays `async` so its callers needn't change.
    #[allow(clippy::unused_async)]
    async fn invalidate(&self) {
        self.slices.invalidate();
        self.ui_events.bump();
    }

    fn page(
        &self,
        headers: &HeaderMap,
        section: &'static str,
        title: impl Into<String>,
        snap: &Snapshot,
        scope: &Scope,
        scoped: bool,
    ) -> Page {
        self.page_scoped(
            headers,
            section,
            title,
            snap,
            &views::ViewScope::from(scope),
            scoped,
        )
    }

    fn page_scoped(
        &self,
        headers: &HeaderMap,
        section: &'static str,
        title: impl Into<String>,
        snap: &Snapshot,
        scope: &views::ViewScope,
        scoped: bool,
    ) -> Page {
        let others = self.known_machines();
        let clients = self
            .writer
            .as_ref()
            .map_or_else(Vec::new, |w| w.clients.list());
        let mut page = Page::new_scoped(
            section,
            title,
            &self.hub,
            &others,
            &clients,
            (&snap.projects, snap.catalog.problems.len()),
            scope,
            scoped,
        );
        if section == "/hooks" {
            page.remote_outside_hooks =
                views::remote_outside_hooks(&self.hub, &clients, &snap.catalog);
        }
        page.with_subagents(subagent_pages::enabled(self));
        page.with_cookies(cookies::pages::enabled(self));
        page.passkey_only = self.passkey_only;
        board::decorate_nav(&mut page, self, section);
        artifacts::pages::decorate_nav(&mut page, self, section);
        edit::decorate(&mut page, self, headers);
        page
    }

    /// [`AppState::page`] for a page that shows nothing of the store but its header.
    fn page_frame(
        &self,
        headers: &HeaderMap,
        section: &'static str,
        title: impl Into<String>,
        frame: &snapshot::Frame,
    ) -> Page {
        let others = self.known_machines();
        let clients = self
            .writer
            .as_ref()
            .map_or_else(Vec::new, |w| w.clients.list());
        let mut page = Page::new(
            section,
            title,
            &self.hub,
            &others,
            &clients,
            (&frame.projects, frame.problems),
            &Scope::Global,
            false,
        );
        page.with_subagents(subagent_pages::enabled(self));
        page.with_cookies(cookies::pages::enabled(self));
        page.passkey_only = self.passkey_only;
        board::decorate_nav(&mut page, self, section);
        artifacts::pages::decorate_nav(&mut page, self, section);
        edit::decorate(&mut page, self, headers);
        page
    }
}

/// Live Work Board pages, sandboxed previews, paired-machine sync, and CLI admin routes.
fn board_routes() -> Router<AppState> {
    Router::new()
        .route("/board", get(board::pages::board_page))
        .route("/board/action", post(board::pages::post_action))
        .route(
            "/board/preview/{machine_id}/{file}",
            get(board::pages::get_preview),
        )
        .route(
            "/api/board/report",
            post(board::api::post_report).layer(axum::extract::DefaultBodyLimit::max(
                mixtape_core::board::MAX_REPORT_BYTES,
            )),
        )
        .route(
            "/api/board/previews/{file}",
            put(board::api::put_preview).layer(axum::extract::DefaultBodyLimit::max(
                usize::try_from(mixtape_fs::board::MAX_IMAGE_PREVIEW_BYTES).unwrap_or(4 << 20),
            )),
        )
        .route(
            "/api/board/actions/{id}/result",
            post(board::api::post_action_result).layer(axum::extract::DefaultBodyLimit::max(
                board::api::MAX_ACTION_RESULT_BODY_BYTES,
            )),
        )
        .route("/api/admin/board", get(board::api::api_admin_board))
        .route(
            "/api/admin/board/action",
            post(board::api::api_admin_board_action).layer(axum::extract::DefaultBodyLimit::max(
                board::api::MAX_ACTION_ENQUEUE_BODY_BYTES,
            )),
        )
}

/// Cookie sync's pages and forms, the machines' routes and the CLI's (decision 0110).
/// Form actions also live under `/browser-signins/*` and `/settings/browser-signins` so
/// generic browser cookie-banner blockers don't hide Mixtape's own controls.
fn cookie_routes() -> Router<AppState> {
    Router::new()
        .route("/cookies", get(cookies::pages::page))
        .route("/cookies/d/{domain}/drawer", get(cookies::pages::drawer))
        .route(
            "/browser-signins/d/{domain}/drawer",
            get(cookies::pages::drawer),
        )
        .route("/settings/cookies", post(cookies::pages::toggle))
        .route("/settings/browser-signins", post(cookies::pages::toggle))
        .route("/cookies/keep", post(cookies::pages::keep))
        .route("/browser-signins/keep", post(cookies::pages::keep))
        .route("/cookies/remove", post(cookies::pages::remove))
        .route("/browser-signins/remove", post(cookies::pages::remove))
        .route("/cookies/revoke", post(cookies::pages::revoke))
        .route("/browser-signins/revoke", post(cookies::pages::revoke))
        .route("/cookies/revoke-all", post(cookies::pages::revoke_all))
        .route(
            "/browser-signins/revoke-all",
            post(cookies::pages::revoke_all),
        )
        .route("/cookies/policy", post(cookies::pages::policy))
        .route("/browser-signins/policy", post(cookies::pages::policy))
        .route("/cookies/machines/{id}/role", post(cookies::pages::role))
        .route(
            "/browser-signins/machines/{id}/role",
            post(cookies::pages::role),
        )
        .route("/api/cookies/policy", get(cookies::api::policy))
        .route(
            "/api/cookies/sync",
            post(cookies::api::sync).layer(axum::extract::DefaultBodyLimit::max(
                mixtape_core::cookies::MAX_BODY,
            )),
        )
        .route("/api/admin/cookies", get(cookies::admin::list))
        .route(
            "/api/admin/cookies/discovered",
            get(cookies::admin::discovered),
        )
        .route("/api/admin/cookies/revoke", post(cookies::admin::revoke))
        .route("/api/admin/cookies/off", post(cookies::admin::off))
}

fn instruction_routes() -> Router<AppState> {
    Router::new()
        .route("/instructions", get(instructions_manage::list))
        .route(
            "/instructions/{scope}/{file}",
            get(instructions_manage::detail),
        )
        .route(
            "/instructions/{scope}/{file}/agents",
            post(instructions_manage::set_agents),
        )
        .route(
            "/instructions/{scope}/{file}/{action}",
            get(instructions_manage::confirm).post(instructions_manage::run),
        )
        .route(
            "/instructions/claude-agents-md",
            post(instructions_manage::claude_option),
        )
}

/// The skills, instructions and import pages (decision 0027).
fn catalog_routes() -> Router<AppState> {
    Router::new()
        .route("/skills", get(skills))
        .route(
            "/skills/new",
            get(library_pages::new_form).post(library_pages::new_save),
        )
        .route("/skills/add-github", get(updates::add_github_form))
        .route(
            "/skills/add-github/discover",
            post(updates::add_github_discover),
        )
        .route(
            "/skills/add-github/install",
            post(updates::add_github_install),
        )
        .route("/skills/confirm", get(library_pages::confirm))
        .route("/skills/bulk", post(library_pages::bulk))
        .route(
            "/skills/{home}/{name}/files/{*path}",
            get(library_pages::file_view),
        )
        .route("/skills/tidy", get(tidy::page).post(tidy::run))
        .route("/skills/{home}/{name}", get(skill_detail))
        .route(
            "/skills/{home}/{name}/duplicate",
            post(library_pages::duplicate_skill),
        )
        .route("/skills/{home}/{name}/drawer", get(skill_drawer))
        .route(
            "/skills/{home}/{name}/agents",
            post(skills_place::post_agents),
        )
        .route(
            "/skills/{home}/{name}/machines",
            post(skills_place::post_machines),
        )
        .route("/skills/{home}/{name}/use", post(skills_place::post_use))
        .route(
            "/skills/{home}/{name}/edit/{*path}",
            get(skill_files::edit_page).post(skill_files::save),
        )
        .route("/skills/{home}/{name}/add", get(skill_files::add_page))
        .route(
            "/skills/{home}/{name}/rename/{*path}",
            get(skill_files::rename_page),
        )
        .route(
            "/skills/{home}/{name}/delete/{*path}",
            get(skill_files::delete_page),
        )
        .route(
            "/skills/{home}/{name}/files",
            post(skill_files::change_files),
        )
        .route("/skills/updates", get(updates::list))
        .route("/skills/updates/check", post(updates::check))
        .route(
            "/skills/updates/all",
            get(updates::batch_preview_page).post(updates::batch_apply),
        )
        .route("/skills/updates/auto", post(updates::toggle_auto_update))
        .route(
            "/skills/{home}/{name}/update",
            get(updates::preview).post(updates::apply),
        )
        .merge(instruction_routes())
        .route("/import/skill", post(import::bring_skill))
        .route("/import/skill/theirs", post(import::take_theirs))
        .route("/import/skills", post(import::bring_all_skills))
        .route("/import/note", post(import::bring_note))
        .route("/import/stray-note", post(import::bring_stray_note))
        .route("/import/notes", post(import::bring_all_notes))
        .route("/import/instructions", post(import::bring_all_instructions))
        .route("/import/hook", post(import::bring_hook))
        .route("/import/remote-hook", post(import::bring_remote_hook))
        .route("/import/hooks", post(import::bring_all_hooks))
        .route("/import/keep", post(import::keep))
        .route("/import/compare", get(import::compare))
        .route("/import/compare-copies", get(tidy::compare_copies))
        .route("/import/subagent", post(subagent_pages::bring_in))
        .route("/import/subagents", post(subagent_pages::bring_all))
        .route("/import/subagent/keep", post(subagent_pages::keep))
        .route("/import/subagent/compare", get(subagent_pages::compare))
        .route("/settings/subagents", post(subagent_pages::settings_save))
        .route("/subagents", get(subagent_pages::list))
        .route(
            "/subagents/new",
            get(subagent_pages::new_form).post(subagent_pages::create),
        )
        .route("/subagents/{name}", get(subagent_pages::detail))
        .route(
            "/subagents/{name}/edit",
            get(subagent_pages::edit_form).post(subagent_pages::save),
        )
        .route("/subagents/{name}/delete", post(subagent_pages::delete))
}

/// The Hooks page, its editor and Home's one-time repairs.
fn hook_routes() -> Router<AppState> {
    Router::new()
        .route("/hooks", get(hooks))
        .route(
            "/hooks/new",
            get(hook_pages::new_form).post(hook_pages::create),
        )
        .route(
            "/hooks/new/import",
            post(hook_pages::import_snippet)
                .layer(axum::extract::DefaultBodyLimit::max(256 * 1024)),
        )
        .route(
            "/hooks/{scope}/{name}/edit",
            get(hook_pages::edit_form).post(hook_pages::save),
        )
        .route(
            "/hooks/{scope}/{name}/enabled",
            post(hook_pages::set_enabled),
        )
        .route("/hooks/{scope}/{name}/delete", post(import::delete_hook))
        .route(
            "/hooks/{scope}/{name}/script",
            post(hook_repair::bring_script),
        )
        .route(
            "/hooks/{scope}/{name}/machine",
            post(hook_repair::this_machine),
        )
}

fn distribute_routes() -> Router<AppState> {
    Router::new()
        .route("/releases", get(distribute::releases_moved))
        .route("/send/start", post(distribute::send_start))
        .route("/send/finish", post(distribute::send_finish))
        .route("/delegation/start", post(delegation::start))
        .route("/delegation/finish", post(delegation::finish))
        .route("/delegation/revoke", post(delegation::revoke))
        .route("/delegation/status", get(delegation::status))
        .route("/send/review", post(distribute::review_build))
        .route("/send/check", get(distribute::check_page))
        .route("/api/pending", get(distribute::api_pending))
        .route("/send/review/{id}", get(distribute::review_page))
        .route("/machines/pair", post(distribute::pair_code))
        .route("/machines/forget", post(distribute::forget_machine_ui))
        .route("/machines/{id}/remove", post(distribute::unpair))
        .route("/machines/{id}/gateway/revoke", post(gateway::revoke))
        .route(
            "/gateway/mixtape",
            any(gateway::serve_builtin)
                .layer(axum::extract::DefaultBodyLimit::max(gateway::BUILTIN_BODY)),
        )
        .route("/gateway/all", any(gateway::serve_meta))
        .route("/gateway/{server}", any(gateway::serve))
        .route(
            "/mcp/approve/{id}",
            get(mcp_gateway_ui::approve_page).post(mcp_gateway_ui::approve_decide),
        )
        .route("/mcp/{name}/tools", get(mcp_gateway_ui::tools_page))
        .route("/mcp/{name}/probe", post(mcp_gateway_ui::probe_server))
        .route("/mcp/{name}/try", post(mcp_gateway_ui::try_tool))
        .route("/mcp/{name}/oauth/start", post(mcp_gateway_ui::oauth_start))
        .route(
            "/mcp/{name}/oauth/callback",
            get(mcp_gateway_ui::oauth_callback),
        )
        .route(
            "/mcp/connect/{id}",
            get(mcp_gateway_ui::connect_page).post(mcp_gateway_ui::connect_save),
        )
        .route("/mcp/activity", get(mcp_gateway_ui::activity_page))
        .route(
            "/api/admin/mcp/activity",
            get(mcp_gateway_ui::api_admin_activity),
        )
        .route("/api/gateway/token", post(gateway::api_token))
        .route("/install", get(install::script))
        .route("/install/{name}", get(install::binary))
        .route("/api/pair", post(distribute::api_pair))
        .route("/api/release", get(distribute::api_release))
        .route("/api/events", get(events::api_events))
        .route("/api/source/{key}/{commit}", get(trees::api_source))
        .route("/api/report", post(distribute::api_report))
        .route(
            "/api/dream/report",
            post(dream::api_report).layer(axum::extract::DefaultBodyLimit::max(16 * 1024)),
        )
        .route("/api/dream/status", get(dream::api_status))
        .route(
            "/api/proposals",
            get(proposals::api_list).post(proposals::api_submit),
        )
        .route(
            "/api/admin/machines",
            get(distribute::api_admin_machines).post(distribute::api_admin_add_machine),
        )
        .route(
            "/api/admin/machines/{target}",
            delete(distribute::api_admin_remove_machine),
        )
        .route(
            "/api/admin/pair-code",
            post(distribute::api_admin_pair_code),
        )
}

/// Sign-in, passkey ceremonies, desktop app hand-offs, and Settings routes.
fn auth_settings_routes() -> Router<AppState> {
    Router::new()
        .route("/signin", get(edit::signin_page))
        .route("/setup/{token}", get(edit::setup_link))
        .route("/auth/enrol/start", post(edit::enrol_start))
        .route("/auth/enrol/finish", post(edit::enrol_finish))
        .route("/auth/signin/start", post(edit::signin_start))
        .route("/auth/signin/finish", post(edit::signin_finish))
        .route("/auth/signout", post(edit::signout))
        .route("/auth/confirm/start", post(edit::confirm_start))
        .route("/auth/confirm/finish", post(edit::confirm_finish))
        .route("/auth/app/start", post(app_signin::start))
        .route("/auth/app/poll", post(app_signin::poll))
        .route(
            "/auth/app/approve/{id}",
            get(app_signin::approve_page).post(app_signin::approve),
        )
        .route("/auth/app/confirm/start", post(app_signin::confirm_start))
        .route("/auth/app/confirm/poll", post(app_signin::confirm_poll))
        .route(
            "/auth/app/confirm/{id}",
            get(app_signin::confirm_page).post(app_signin::confirm_approve),
        )
        .route(
            "/settings/signout-everywhere",
            post(edit::signout_everywhere),
        )
        .route("/settings/passkey-window", post(edit::save_passkey_window))
        .route(
            "/settings/passkey-lock",
            post(edit::lock_passkey_verification),
        )
        .route(
            "/settings",
            get(edit::settings_page).post(edit::settings_save),
        )
        .route("/settings/dream", post(dream::save_settings))
        .route("/settings/sync/pause", post(delegation::revoke))
        .route("/settings/keys/{id}/remove", post(edit::remove_key))
        .route("/settings/tokens", post(edit::create_token))
        .route("/settings/tokens/{id}/remove", post(edit::remove_token))
}

/// Builds the hub's router.
pub fn router(mut state: AppState, access: Access) -> Router {
    state.passkey_only = access.is_passkey_only();
    let emit_hsts = !state
        .writer
        .as_ref()
        .is_some_and(|w| auth::is_local_http_origin(w.origin()));
    let gate = Arc::new(Gate {
        access,
        state: state.clone(),
    });
    let not_found_state = state.clone();
    assets::warm();
    Router::new()
        .route("/", get(overview))
        .route("/ui/events", get(ui_events::ui_events))
        .route("/updates/status", get(hub_update::get_status))
        .route("/updates/version", get(hub_update::get_version))
        .route("/updates/check", post(hub_update::post_check))
        .route("/updates/apply", post(hub_update::post_apply))
        .merge(catalog_routes())
        .route("/memory", get(memory))
        .route("/memory/dream", post(dream::save_memory))
        .route("/memory/confirm", get(memory_ops::confirm))
        .route("/memory/bulk", post(memory_ops::bulk))
        .route("/memory/{name}", get(memory_detail))
        .route("/memory/{name}/duplicate", post(memory_ops::duplicate_one))
        .route("/memory/{name}/delete", post(memory_ops::delete_one))
        .route("/proposals", get(proposals_page))
        .route("/proposals/{id}/approve", post(proposal_review::approve))
        .route("/proposals/{id}/decline", post(proposal_review::decline))
        .route("/flags/dismiss", post(flag_acks::dismiss))
        .route("/flags/restore", post(flag_acks::restore))
        .route(
            "/mcp",
            get(mcp_oauth::get_mcp_or_page)
                .fallback(mcp_oauth::serve_remote_mcp)
                .layer(axum::extract::DefaultBodyLimit::max(gateway::BUILTIN_BODY)),
        )
        .route("/mcp/new", get(mcp::new_form))
        .route("/mcp/save", post(mcp::save))
        .route("/mcp/bring-in", post(mcp::bring_in))
        .route("/mcp/bring-in/remote", post(mcp::bring_in_remote))
        .route(
            "/mcp/bring-in/key",
            get(mcp_bring_key::review).post(mcp_bring_key::confirm),
        )
        .route("/mcp/keys", post(mcp_keys::set))
        .route("/mcp/keys/{name}/remove", post(mcp_keys::remove))
        .route("/mcp/{name}/edit", get(mcp::edit_form))
        .route("/mcp/{name}/remove", post(mcp::remove))
        .merge(hook_routes())
        .route("/machines", get(machines))
        .route("/machines/list", get(machines_list))
        .route("/_desktop/this-machine", get(desktop_this_machine))
        .merge(auth_settings_routes())
        .merge(distribute_routes())
        .merge(mcp_oauth::routes())
        .merge(admin_api::routes())
        .merge(board_routes())
        .merge(cookie_routes())
        .merge(artifacts::pages::routes(&state))
        .merge(artifacts_api::routes(&state))
        .route(
            "/skills/{home}/{name}/edit",
            get(edit::edit_skill).post(edit::save_skill),
        )
        .route(
            "/memory/{name}/edit",
            get(edit::edit_memory).post(edit::save_memory),
        )
        .route(
            "/instructions/{scope}/{file}/edit",
            get(edit::edit_instructions).post(edit::save_instructions),
        )
        .route(
            "/preview/markdown",
            post(edit::preview_markdown).layer(axum::extract::DefaultBodyLimit::max(512 * 1024)),
        )
        .route("/static/{*path}", get(assets::serve))
        .route("/sw.js", get(assets::service_worker))
        .fallback(not_found)
        .with_state(state)
        .layer(middleware::from_fn_with_state(
            not_found_state,
            html_not_found,
        ))
        // Compression sits inside the gate, which strips `Accept-Encoding` from requests
        // that may not get a compressed answer (`compress`).
        .layer(compress::layer())
        .layer(middleware::from_fn(compress::gate))
        .layer(middleware::from_fn_with_state(gate, require_login))
        .layer(middleware::from_fn_with_state(emit_hsts, security_headers))
}

/// The router as tests use it: every request arrives as if `tailscale serve` (a stand-in
/// user id) made the connection, the way `mixtape-hub` serves it with `Peer` connect info.
#[cfg(test)]
pub(crate) fn test_router(state: AppState, logins: &[&str]) -> Router {
    const PROXY_UID: u32 = 4242;
    let logins = logins.iter().map(|l| (*l).to_owned()).collect();
    router(state, Access::new(logins, Serve::new(PROXY_UID))).layer(
        axum::extract::connect_info::MockConnectInfo(Peer::with_uid(PROXY_UID)),
    )
}

/// Routes reachable without a browser passkey session in [`Access::PasskeyOnly`] mode.
///
/// Every non-public route permitted here enforces its own authentication inside its handler
/// (constant-time hashed bearer token, rate-limited one-time pairing code, HMAC-signed
/// preview grant, or WebAuthn origin/setup-token check) and leaks zero catalog data when
/// unauthenticated.
fn passkey_only_exempt(method: &axum::http::Method, path: &str) -> bool {
    if path.contains("..") {
        return false;
    }
    let read_only = matches!(*method, axum::http::Method::GET | axum::http::Method::HEAD);
    // Static assets (no catalog data, no secrets).
    if read_only
        && (path.starts_with("/static/")
            || matches!(path, "/sw.js" | "/favicon.ico" | "/manifest.webmanifest"))
    {
        return true;
    }
    // Sign-in, one-time setup links, and WebAuthn/app auth ceremonies.
    if path == "/signin" || path.starts_with("/setup/") || path.starts_with("/auth/") {
        return true;
    }
    // Client, CLI, cookie, artifact, and pairing APIs (all enforce bearer token or
    // rate-limited one-time pairing code).
    if path.starts_with("/api/") {
        return true;
    }
    // MCP Gateway Streamable HTTP endpoints (all enforce gateway bearer tokens).
    if path.starts_with("/gateway/") {
        return true;
    }
    // Machine install script and client binaries (`curl -fsSL <hub>/install | sh -s -- <code>`).
    if read_only && (path == "/install" || path.starts_with("/install/")) {
        return true;
    }
    // Sandboxed artifact preview subresources carrying an HMAC-signed preview grant
    // (opaque-origin iframes cannot send session cookies; `preview` verifies the grant).
    if read_only && path.starts_with("/a/~") {
        return true;
    }
    false
}

async fn require_login(State(gate): State<Arc<Gate>>, mut req: Request, next: Next) -> Response {
    // Strip any client-supplied internal marker before deciding whether this safe GET
    // page may opt into live refresh (`edit::decorate`).
    req.headers_mut().remove(ui_events::ALLOW_LIVE_REFRESH);
    if *req.method() == axum::http::Method::GET && ui_events::allow_live_refresh(req.uri().path()) {
        req.headers_mut()
            .insert(ui_events::ALLOW_LIVE_REFRESH, HeaderValue::from_static("1"));
    }
    // Public OAuth 2.1 discovery / DCR / token endpoints and `/mcp` (which enforces its own
    // OAuth bearer token and returns RFC 9728 401 WWW-Authenticate) bypass Tailscale and
    // browser session gates in both auth modes. `/oauth/authorize` is NOT exempt here and
    // always requires the signed-in owner.
    if mcp_oauth::is_public_endpoint(req.method(), req.uri().path(), req.headers()) {
        return next.run(req).await;
    }
    match &gate.access {
        Access::Tailscale { .. } => match gate.access.allows_tailscale(&req) {
            Ok(true) => next.run(req).await,
            Err(Refused::NotTailscaled { uid }) => {
                let uid = uid.map_or_else(|| "unknown".to_owned(), |u| u.to_string());
                let expected = gate.access.serve_uid().unwrap_or(Serve::DEFAULT_UID);
                tracing::warn!(
                    "refused a request from user id {uid}: only tailscaled (user id {expected}) can say who a request is from"
                );
                (
                    StatusCode::FORBIDDEN,
                    "Mixtape answers only requests that come through tailscale serve.\n",
                )
                    .into_response()
            }
            Ok(false) | Err(Refused::NoLogin | Refused::SeveralLogins | Refused::Funnel) => (
                StatusCode::FORBIDDEN,
                "Mixtape is open only to its owner's Tailscale login.\n",
            )
                .into_response(),
        },
        Access::PasskeyOnly => {
            if passkey_only_exempt(req.method(), req.uri().path()) {
                return next.run(req).await;
            }
            let signed_in = gate
                .state
                .writer
                .as_ref()
                .is_some_and(|w| w.auth.session(req.headers()).is_some());
            if signed_in {
                return next.run(req).await;
            }
            if matches!(
                *req.method(),
                axum::http::Method::GET | axum::http::Method::HEAD
            ) && req.uri().path() != "/ui/events"
                && !req.uri().path().starts_with("/updates/")
            {
                let target = req
                    .uri()
                    .path_and_query()
                    .map_or("/", axum::http::uri::PathAndQuery::as_str);
                return axum::response::Redirect::to(&auth::signin_href(target)).into_response();
            }
            (StatusCode::UNAUTHORIZED, "Sign in with a passkey first.\n").into_response()
        }
    }
}

const CSP: &str = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; \
img-src 'self' data:; connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

/// [`CSP`] for the one page that frames an artifact's sandboxed preview
/// (`/artifacts/{slug}`, marked [`artifacts::gate::FramesSelf`]): it may frame this
/// origin, and is still framed by nothing.
const CSP_FRAMES_SELF: &str = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; \
img-src 'self' data:; connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-src 'self'; frame-ancestors 'none'";

fn is_safe_csp_origin(origin: &str) -> bool {
    (origin.starts_with("https://") || origin.starts_with("http://"))
        && origin.bytes().all(|b| {
            b.is_ascii_alphanumeric() || matches!(b, b'.' | b':' | b'/' | b'[' | b']' | b'-')
        })
}

async fn security_headers(State(emit_hsts): State<bool>, req: Request, next: Next) -> Response {
    // Built-in files set their own caching (`assets`); everything else is never stored.
    let is_static = req.uri().path().starts_with("/static/") || req.uri().path() == "/sw.js";
    let mut res = next.run(req).await;
    // An artifact's own answer carries its sandbox and headers (`artifacts::gate`).
    if res
        .extensions()
        .get::<artifacts::gate::ArtifactResponse>()
        .is_some()
    {
        if !emit_hsts {
            res.headers_mut().remove(header::STRICT_TRANSPORT_SECURITY);
        }
        return res;
    }
    let csp_header = if let Some(origin) = res.extensions().get::<mcp_oauth::FormActionOrigin>() {
        if is_safe_csp_origin(&origin.0) {
            let custom = CSP.replace(
                "form-action 'self'",
                &format!("form-action 'self' {}", origin.0),
            );
            HeaderValue::from_str(&custom).unwrap_or_else(|_| HeaderValue::from_static(CSP))
        } else {
            HeaderValue::from_static(CSP)
        }
    } else if res
        .extensions()
        .get::<artifacts::gate::FramesSelf>()
        .is_some()
    {
        HeaderValue::from_static(CSP_FRAMES_SELF)
    } else {
        HeaderValue::from_static(CSP)
    };
    let h = res.headers_mut();
    h.insert(header::CONTENT_SECURITY_POLICY, csp_header);
    h.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    h.insert(
        header::REFERRER_POLICY,
        HeaderValue::from_static("same-origin"),
    );
    h.insert(header::X_FRAME_OPTIONS, HeaderValue::from_static("DENY"));
    h.insert(
        "permissions-policy",
        HeaderValue::from_static("camera=(), microphone=(), geolocation=(), interest-cohort=()"),
    );
    h.insert(
        "cross-origin-opener-policy",
        HeaderValue::from_static("same-origin"),
    );
    // No other site may load the hub's answers as an image, script or frame.
    h.insert(
        "cross-origin-resource-policy",
        HeaderValue::from_static("same-origin"),
    );
    if emit_hsts {
        // The hub is reached over HTTPS; a browser that has seen it once never tries plain
        // HTTP for a year. Omitted on `http://localhost` local hubs.
        h.insert(
            header::STRICT_TRANSPORT_SECURITY,
            HeaderValue::from_static("max-age=31536000"),
        );
    }
    // A blob an artifact names never changes, so it keeps its own caching
    // (`artifacts_api`).
    let immutable = res.extensions().get::<artifacts_api::Immutable>().is_some();
    if !is_static && !immutable {
        res.headers_mut()
            .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    }
    res
}

// ---------------------------------------------------------------- errors

#[derive(Debug)]
enum AppError {
    NotFound,
    Internal,
    /// A request Mixtape refuses, with a reason the owner can act on.
    Bad(String),
}

impl From<askama::Error> for AppError {
    fn from(e: askama::Error) -> Self {
        tracing::error!("template failed: {e}");
        Self::Internal
    }
}

/// Marks a plain-text [`AppError::NotFound`] response eligible for styled HTML 404
/// rendering when a browser requests `text/html` on a page route.
#[derive(Clone, Copy, Debug)]
struct PlainNotFound;

impl IntoResponse for AppError {
    fn into_response(self) -> Response {
        match self {
            Self::NotFound => {
                let mut res = (StatusCode::NOT_FOUND, "Not in the mixtape.\n").into_response();
                res.extensions_mut().insert(PlainNotFound);
                res
            }
            Self::Bad(msg) => (StatusCode::BAD_REQUEST, format!("{msg}\n")).into_response(),
            Self::Internal => {
                (StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n").into_response()
            }
        }
    }
}

type PageResult = Result<Html<String>, AppError>;

async fn not_found() -> AppError {
    AppError::NotFound
}

#[derive(Template)]
#[template(path = "not_found.html")]
struct NotFoundPage {
    page: Page,
}

fn accepts_html(headers: &HeaderMap) -> bool {
    headers
        .get_all(header::ACCEPT)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(','))
        .any(|part| {
            let mut params = part.split(';');
            let media = params.next().map_or("", str::trim);
            if !media.eq_ignore_ascii_case("text/html") {
                return false;
            }
            !params.any(|p| {
                p.trim().split_once('=').is_some_and(|(k, v)| {
                    k.trim().eq_ignore_ascii_case("q")
                        && v.trim().parse::<f32>().is_ok_and(|q| q <= 0.0)
                })
            })
        })
}

fn is_non_html_path(path: &str) -> bool {
    matches!(
        path,
        "/api"
            | "/gateway"
            | "/static"
            | "/install"
            | "/a"
            | "/mcp"
            | "/oauth"
            | "/ui/events"
            | "/sw.js"
            | "/favicon.ico"
            | "/manifest.webmanifest"
    ) || path.starts_with("/api/")
        || path.starts_with("/gateway/")
        || path.starts_with("/static/")
        || path.starts_with("/install/")
        || path.starts_with("/a/")
        || path.starts_with("/board/preview/")
        || path.starts_with("/oauth/")
        || path.starts_with("/updates/")
        || path.starts_with("/.well-known/")
}

fn wants_html_not_found(method: &axum::http::Method, path: &str, headers: &HeaderMap) -> bool {
    matches!(*method, axum::http::Method::GET | axum::http::Method::HEAD)
        && !is_non_html_path(path)
        && accepts_html(headers)
}

async fn render_not_found_page(
    s: &AppState,
    headers: &HeaderMap,
    head_only: bool,
) -> Option<Response> {
    let unauthenticated_passkey_only = s.passkey_only
        && s.writer
            .as_ref()
            .is_none_or(|w| w.auth.session(headers).is_none());
    let page = if unauthenticated_passkey_only {
        // Fail-closed: never read the store or expose hub name, nav flags, projects,
        // machines, or problem counts before the owner authenticates.
        Page {
            title: "Not found".to_owned(),
            section: "/not-found",
            can_sign_in: true,
            passkey_only: true,
            ..Page::default()
        }
    } else {
        let frame = s.frame().await.ok()?;
        let mut page_headers = headers.clone();
        page_headers.insert(crate::fragments::INTERNAL, HeaderValue::from_static("1"));
        s.page_frame(&page_headers, "/not-found", "Not found", &frame)
    };
    let html = NotFoundPage { page }.render().ok()?;
    if head_only {
        return Some(
            (
                StatusCode::NOT_FOUND,
                [
                    (
                        header::CONTENT_TYPE,
                        HeaderValue::from_static("text/html; charset=utf-8"),
                    ),
                    (header::CONTENT_LENGTH, HeaderValue::from(html.len())),
                ],
                axum::body::Body::empty(),
            )
                .into_response(),
        );
    }
    Some((StatusCode::NOT_FOUND, Html(html)).into_response())
}

/// Upgrades plain-text [`AppError::NotFound`] responses to the styled Tactile Studio 404
/// page for browser `GET`/`HEAD` requests accepting `text/html` on non-API paths, so
/// Mixtape Desktop (no address bar or back button) and browsers always have a one-click
/// **Back to Home** path while API/CLI/non-HTML callers keep `text/plain`.
async fn html_not_found(State(s): State<AppState>, req: Request, next: Next) -> Response {
    let candidate =
        wants_html_not_found(req.method(), req.uri().path(), req.headers()).then(|| {
            (
                req.headers().clone(),
                *req.method() == axum::http::Method::HEAD,
            )
        });
    let res = next.run(req).await;
    if let Some((headers, head_only)) = candidate
        && res.status() == StatusCode::NOT_FOUND
        && res.extensions().get::<PlainNotFound>().is_some()
        && let Some(html_res) = render_not_found_page(&s, &headers, head_only).await
    {
        return html_res;
    }
    res
}

// ---------------------------------------------------------------- templates

#[derive(Template)]
#[template(path = "overview.html")]
struct OverviewPage {
    page: Page,
    v: views::Overview,
    /// Get started, until the hub is set up (`home`).
    start: Option<home::GetStarted>,
    /// To review's line about background sync, only when it needs the owner (paused,
    /// never turned on, an update that needs their own passkey, a push that failed).
    sync_notice: Option<home::SyncNotice>,
    /// Skill updates the auto-update loop held back for the owner (edits, clashes, flags).
    held: Vec<AutoReviewItem>,
    /// Compact "Needs you" banner at the top of `/` when any Live Work Board item waits.
    board_needs: Option<board::NeedsBanner>,
}

impl OverviewPage {
    fn review_count(&self) -> usize {
        self.v.flagged.len()
            + self.v.notices.len()
            + self.v.problems.len()
            + self.v.repairs.len()
            + self.held.len()
            + usize::from(self.sync_notice.is_some())
    }

    fn has_sync(&self) -> bool {
        self.sync_notice.is_some()
            || self
                .v
                .notices
                .iter()
                .any(|n| n.category == views::NoticeCategory::Sync)
    }

    fn has_attention(&self) -> bool {
        !self.v.flagged.is_empty()
            || !self.v.repairs.is_empty()
            || !self.v.problems.is_empty()
            || self
                .v
                .notices
                .iter()
                .any(|n| n.category == views::NoticeCategory::Attention)
    }

    fn has_incoming(&self) -> bool {
        !self.held.is_empty()
            || self
                .v
                .notices
                .iter()
                .any(|n| n.category == views::NoticeCategory::Incoming)
    }

    fn show_review_groups(&self) -> bool {
        usize::from(self.has_sync())
            + usize::from(self.has_attention())
            + usize::from(self.has_incoming())
            >= 2
    }
}

#[derive(Template)]
#[template(path = "skills.html")]
struct SkillsPage {
    page: Page,
    v: views::SkillsList,
    outside: import::SkillsOutside,
    proposals: proposal_review::FromMachines,
    place: skills_place::ListPlace,
    /// Auto-update switches for tracked skills' drawers.
    auto: updates::AutoUpdates,
    /// Add from GitHub, keeping the project in view.
    add_github_href: String,
}

#[derive(Template)]
#[template(path = "skill.html")]
struct SkillPage {
    page: Page,
    v: views::SkillDetail,
    files: library_pages::FileTree,
    /// Who gets the skill: the switches and "Use in…".
    p: skills_place::SkillPlace,
    /// Its Check for updates page, for a skill installed from GitHub.
    update_href: Option<String>,
    /// Where this machine's agents differ from the switches (`machine_differs`).
    differs: Vec<String>,
}

#[derive(Template)]
#[template(path = "memory.html")]
struct MemoryPage {
    page: Page,
    v: views::MemoryList,
    dream: views::DreamView,
    outside: import::MemoryOutside,
    /// Notes paired machines sent, waiting for the owner.
    from: proposal_review::FromMachines,
}

#[derive(Template)]
#[template(path = "proposals.html")]
struct ProposalsPage {
    page: Page,
    from: proposal_review::FromMachines,
}

#[derive(Template)]
#[template(path = "memory_page.html")]
struct MemoryDetailPage {
    page: Page,
    v: views::MemoryDetail,
}

#[derive(Template)]
#[template(path = "hooks.html")]
struct HooksPage {
    page: Page,
    v: views::Hooks,
    pending_hooks: proposal_review::FromMachines,
    outside: import::HooksOutside,
}

/// A new or changed file the content scanner flags, formatted for `send_review.html`.
#[derive(Clone, Debug)]
pub(crate) struct FlaggedFileView {
    pub name: String,
    pub risk: views::Risk,
}

/// The check before sending an update that adds or changes hooks.
#[derive(Template)]
#[template(path = "send_review.html")]
pub(crate) struct SendReviewPage {
    pub page: Page,
    /// The check code of the bytes the tap signs, which Local Mixtape shows too.
    pub code: String,
    /// The pending update this page shows.
    pub id: String,
    pub next: String,
    pub back: String,
    pub hooks: Vec<review::HookChange>,
    pub mcp: Vec<review::McpChange>,
    pub keys: Vec<review::KeyChange>,
    pub trusted: Vec<String>,
    /// mxtp builds machines will swap in, or stop being given.
    pub builds: Vec<review::BuildChange>,
    pub others: Option<views::OthersView>,
    /// New or changed files the content scanner flags.
    pub flagged: Vec<FlaggedFileView>,
    /// Section numerals: mxtp builds, hooks, then MCP servers, then flagged files
    /// (after Passkeys when shown).
    pub builds_num: &'static str,
    pub hooks_num: &'static str,
    pub mcp_num: &'static str,
    pub flagged_num: &'static str,
}

/// Where Local Mixtape sends the owner to build an update and check it on a machine.
#[derive(Template)]
#[template(path = "send_check.html")]
pub(crate) struct SendCheckPage {
    pub page: Page,
}

impl SendReviewPage {
    /// The Hooks section shows when hooks changed, or as "no hooks" when nothing else is
    /// listed.
    pub(crate) fn show_hooks(&self) -> bool {
        !self.hooks.is_empty()
            || (self.keys.is_empty()
                && self.builds.is_empty()
                && self.mcp.is_empty()
                && self.flagged.is_empty())
    }
}

#[derive(Template)]
#[template(path = "machines.html")]
struct MachinesPage {
    page: Page,
    machines: Vec<views::Machine>,
    pair_command: Option<String>,
    pair_code: Option<String>,
    pair_hub_url: Option<String>,
    pair_deep_link: Option<String>,
    pair_qr_svg: Option<String>,
    /// Gentle one-time tip when any paired machine detects T3 Code without the overlay enabled.
    t3_tip: Option<views::T3OverlayTip>,
    /// The machine whose inline forget confirmation is open (empty when none).
    confirm_forget: String,
}

/// The machine ledgers alone, polled by the Machines page.
#[derive(Template)]
#[template(path = "machines_list.html")]
struct MachinesList {
    page: Page,
    machines: Vec<views::Machine>,
    confirm_forget: String,
}

/// Extra state rendered on `/machines` after a form post.
#[derive(Default)]
pub(crate) struct MachinesView {
    pub pair_command: Option<String>,
    pub pair_code: Option<String>,
    pub pair_hub_url: Option<String>,
    pub pair_deep_link: Option<String>,
    pub pair_qr_svg: Option<String>,
    pub confirm_forget: Option<String>,
    /// A line for the top of the page, such as "Gateway token revoked."
    pub flash: &'static str,
}

/// Whether this hub has mxtp builds to hand out.
pub(crate) fn has_builds(s: &AppState) -> bool {
    s.writer
        .as_ref()
        .is_some_and(|w| install::has_builds(&w.state_dir))
}

// ---------------------------------------------------------------- handlers

#[derive(Debug, Default, Deserialize)]
struct ListQuery {
    #[serde(default)]
    scope: String,
    #[serde(default)]
    q: String,
    #[serde(default)]
    kind: String,
    #[serde(default)]
    host: String,
    /// Skills: only those that need attention.
    #[serde(default)]
    attention: Option<String>,
    /// Skills: show checkboxes and the bulk bar.
    #[serde(default)]
    select: Option<String>,
    /// After a save: the commit, and what happened to the push.
    #[serde(default)]
    saved: String,
    #[serde(default)]
    pushed: Option<String>,
    #[serde(default)]
    pushfailed: Option<String>,
    #[serde(default)]
    unchanged: Option<String>,
    /// A public skill was saved: it reaches machines once pushed by hand.
    #[serde(default)]
    public: Option<String>,
    /// After sending: it went out, or the passkey prompt was closed.
    #[serde(default)]
    sent: Option<String>,
    #[serde(default)]
    notsent: Option<String>,
    /// After bringing something into Mixtape: what to add to the notice (`import::done_text`).
    #[serde(default)]
    done: String,
    /// After a skill's switch or "Use in…": what changed (`turned` and `agent`, or `used`).
    #[serde(default)]
    turned: String,
    #[serde(default)]
    agent: String,
    #[serde(default)]
    used: String,
    /// The Skills list row to open, as `<home>/<name>`.
    #[serde(default)]
    open: String,
}

impl ListQuery {
    /// The flash line, and whether it offers a Send button.
    fn flash(&self) -> (String, bool) {
        if self.unchanged.is_some() {
            return (
                "Nothing changed, so nothing was committed.".to_owned(),
                false,
            );
        }
        if let Some(did) = skills_place::did_text(&self.turned, &self.agent, &self.used) {
            if self.sent.is_some() {
                return (did, false);
            }
            if self.notsent.is_some() {
                return (format!("{did}. Not on your machines yet"), true);
            }
            return (did, false);
        }
        let saved = !self.saved.is_empty() && self.saved.bytes().all(|b| b.is_ascii_hexdigit());
        if self.sent.is_some() {
            let text = if saved { "Saved" } else { "Sent" };
            return (text.to_owned(), false);
        }
        if !saved {
            return (String::new(), false);
        }
        if self.notsent.is_some() {
            return ("Saved. Not on your machines yet".to_owned(), true);
        }
        if self.public.is_some() {
            return (
                "Saved. Public skills reach your machines after you push them".to_owned(),
                false,
            );
        }
        let sha = &self.saved;
        let text = if self.pushed.is_some() {
            format!("Saved and pushed as {sha}.")
        } else if self.pushfailed.is_some() {
            format!("Saved as {sha}, but the push failed; it stays committed here.")
        } else {
            format!("Saved and committed as {sha}.")
        };
        (text, false)
    }

    fn apply(&self, page: &mut Page, s: &AppState) {
        let (mut text, send) = self.flash();
        if let Some(extra) = import::done_text(&self.done) {
            text = if text.is_empty() {
                extra
            } else if text.ends_with('.') {
                format!("{text} {extra}")
            } else {
                format!("{text}. {extra}")
            };
        }
        page.flash = text;
        page.flash_action = send.then_some("Send");
        if self.sent.is_some() {
            page.flash_more = distribute::sent_others(s);
        }
    }
}

async fn overview(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ListQuery>,
) -> PageResult {
    let snap = s.snapshot().await?;
    let mut page = s.page(&headers, "/", "Home", &snap, &Scope::Global, false);
    page.totals = format!("Hub · {}", page.hub);
    q.apply(&mut page, &s);
    let pending = proposal_review::pending_notes(&s);
    let start = home::facts(&s, &snap, page.signed_in, &pending)
        .as_ref()
        .and_then(home::get_started);
    let sync = delegation::SyncView::of(&s, page.signed_in);
    let waiting = match &sync {
        Some(_) => distribute::waiting(&s).await.and_then(|w| w.text()),
        None => None,
    };
    let sync_notice = home::sync_notice(
        sync.as_ref(),
        waiting.as_deref(),
        start.as_ref().is_some_and(home::GetStarted::verifies),
    );
    let bringing_in = start.as_ref().is_some_and(|g| g.bringing_in);
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    let mut v = views::overview(
        &snap,
        &s.paired_machines(),
        &s.this_machine(),
        bringing_in,
        &s.hub,
        &clients,
        &proposal_review::returning(&s),
        &pending,
    );
    // What machines sent comes first: each line is something to decide.
    let mut from = proposal_review::home_notices(&s);
    from.append(&mut v.notices);
    v.notices = from;
    // New mxtp builds wait for the passkey, never for background sync.
    if let Some(text) = distribute::builds_waiting(&s).await {
        v.notices.push(views::Notice {
            text,
            href: "/settings#updates".to_owned(),
            action: "Send update",
            category: views::NoticeCategory::Sync,
        });
    }
    // Subagents is opt-in; when on, its tile sits right after MCP (wearing indigo).
    if subagent_pages::enabled(&s) {
        if !v.tiles.is_empty() {
            let sub = subagent_pages::home_tile(&s);
            let at = v
                .tiles
                .iter()
                .position(|t| t.href == "/mcp")
                .map_or(v.tiles.len(), |i| i + 1);
            v.tiles.insert(at, sub);
        } else if let Some(sub) = subagent_pages::home_tile_if_any(&s) {
            v.tiles.push(sub);
        }
    }
    // Cookie sync's tile (magenta) and the domains sources saw that wait for a decision.
    if let Some(c) = cookies::pages::home(&s).await {
        v.tiles.push(views::Tile {
            stripe: views::stripe("/cookies"),
            label: "Cookies",
            count: c.cookies,
            detail: c.detail,
            href: "/cookies",
        });
        for text in c.new {
            v.notices.push(views::Notice {
                text,
                href: "/cookies?show=new".to_owned(),
                action: "Review",
                category: views::NoticeCategory::Incoming,
            });
        }
    }
    if let Some(t) = artifacts::pages::home_tile(&s).await {
        v.tiles.push(t);
    }
    let held = s.updates.review_items_for(&snap).await;
    let board_needs = board::needs_banner(&s);
    Ok(Html(
        OverviewPage {
            page,
            v,
            start,
            sync_notice,
            held,
            board_needs,
        }
        .render()?,
    ))
}

async fn skills(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ListQuery>,
    open: Option<axum::Extension<fragments::Open>>,
) -> PageResult {
    let snap = s.snapshot().await?;
    let scope = views::resolve_view_scope(&snap, &q.scope);
    let mut v = views::skills_library(
        &snap,
        &scope,
        &q.q,
        q.attention.is_some(),
        q.select.is_some(),
    );
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    views::annotate_skill_machines(&mut v, &snap.catalog.placements, &clients, &s.hub);
    let mut page = s.page_scoped(&headers, "/skills", "Skills", &snap, &scope, true);
    let artifacts_active = artifacts::active(&s).is_some();
    let outside = import::skills_outside_page(
        &s,
        &snap,
        &scope,
        &q.q,
        q.attention.is_some(),
        artifacts_active,
    );
    let mut proposals = if outside.show {
        proposal_review::for_skills(&s)
    } else {
        proposal_review::FromMachines::default()
    };
    let q_trim = q.q.trim().to_lowercase();
    if !q_trim.is_empty() {
        proposals.rows.retain(|r| {
            r.title.to_lowercase().contains(&q_trim)
                || r.description.to_lowercase().contains(&q_trim)
                || r.machine.to_lowercase().contains(&q_trim)
                || r.found.to_lowercase().contains(&q_trim)
        });
    }
    page.totals = if v.total == 0 && outside.show && outside.mixtape_builtins > 0 {
        views::plural(
            outside.mixtape_builtins,
            "built-in skill",
            "built-in skills",
        )
    } else {
        views::plural(v.total, "skill", "skills")
    };
    q.apply(&mut page, &s);
    let place_scope = scope.as_scope();
    let place = skills_place::list(&s, &snap, &place_scope, &page, &q.open)
        .with_eager(open.map_or_else(Vec::new, |o| o.0.0));
    let auto = updates::AutoUpdates::of(&s, &snap, page.signed_in);
    let add_github_href = scope.project().map_or_else(
        || "/skills/add-github".to_owned(),
        |p| format!("/skills/add-github?scope={p}"),
    );
    Ok(Html(
        SkillsPage {
            page,
            v,
            outside,
            proposals,
            place,
            auto,
            add_github_href,
        }
        .render()?,
    ))
}

/// One row's drawer on the Skills list (`skill_drawer_fragment.html`), drawn when the
/// owner opens a row whose drawer waited (`skills_place::ListPlace::lazy`).
#[derive(Template)]
#[template(path = "skill_drawer_fragment.html")]
struct SkillDrawer {
    page: Page,
    v: views::SkillsList,
    r: views::SkillRow,
    place: skills_place::ListPlace,
    auto: updates::AutoUpdates,
}

/// `GET /skills/{home}/{name}/drawer?scope=&attention=`: the drawer of one row of the
/// Skills list, exactly as the list draws it for an open row.
async fn skill_drawer(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
    Query(q): Query<ListQuery>,
) -> PageResult {
    let snap = s.snapshot().await?;
    let skill = snap
        .catalog
        .skills
        .iter()
        .find(|k| k.home.key() == home && k.name.as_str() == name)
        .ok_or(AppError::NotFound)?;
    let scope = views::resolve_view_scope(&snap, &q.scope);
    let key = format!("{home}/{name}");
    // The list narrowed to this name, so only its rows are built.
    let mut v = views::skills_library(&snap, &scope, &name, q.attention.is_some(), false);
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    views::annotate_skill_machines(&mut v, &snap.catalog.placements, &clients, &s.hub);
    let r = v
        .sections
        .iter_mut()
        .flat_map(|sec| {
            let groups = sec.groups.iter_mut().flat_map(|g| g.rows.drain(..));
            sec.rows.drain(..).chain(groups).collect::<Vec<_>>()
        })
        .find(|r| r.key() == key)
        .ok_or(AppError::NotFound)?;
    let mut drawer_headers = headers;
    drawer_headers.insert(crate::fragments::INTERNAL, HeaderValue::from_static("1"));
    let page = s.page_scoped(&drawer_headers, "/skills", "Skills", &snap, &scope, true);
    let place_scope = scope.as_scope();
    let place = skills_place::list_one(&s, &snap, skill, &place_scope, &page);
    let auto = updates::AutoUpdates::of(&s, &snap, page.signed_in);
    Ok(Html(
        SkillDrawer {
            page,
            v,
            r,
            place,
            auto,
        }
        .render()?,
    ))
}

async fn skill_detail(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
    Query(q): Query<ListQuery>,
) -> PageResult {
    let snap = s.snapshot().await?;
    let mut v = views::skill_detail(&snap, &home, &name).ok_or(AppError::NotFound)?;
    let skill = snap
        .catalog
        .skills
        .iter()
        .find(|s| s.home.key() == home && s.name.as_str() == name)
        .ok_or(AppError::NotFound)?;
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    let placement = snap.catalog.placements.of(&skill.home, &skill.name);
    let machine_requires: &[String] = match skill.home {
        mixtape_core::catalog::SkillHome::Project(_) => &[],
        _ => &v.requires,
    };
    v.machines = views::skill_machines(
        placement,
        &name,
        machine_requires,
        &clients,
        &s.hub,
        q.open == "machines",
    );
    let hub_receives =
        views::hub_receives_skill(placement, &name, machine_requires, &clients, &s.hub);
    // A link from a project's list carries it, so "This project only" means that one.
    let scope = views::resolve_scope(&snap, if q.scope.is_empty() { &home } else { &q.scope });
    let mut page = s.page(&headers, "/skills", v.name.clone(), &snap, &scope, false);
    page.is_detail = true;
    q.apply(&mut page, &s);
    page.edit_href = s
        .writer
        .is_some()
        .then(|| format!("/skills/{home}/{name}/edit"));
    let files = library_pages::file_tree(&snap, &home, &name, page.signed_in);
    let p = skills_place::detail(&s, &snap, skill, &scope, &page);
    // Only a skill installed from GitHub in the primary lock has anything to check.
    let update_href = (s.writer.is_some()
        && snap
            .library
            .source(&skill.home, skill.name.as_str())
            .is_some())
    .then(|| format!("/skills/{home}/{name}/update"));
    let differs =
        skills_place::machine_differs(&p.switches, &v.agents, snap.delivered, hub_receives);
    Ok(Html(
        SkillPage {
            page,
            v,
            files,
            p,
            update_href,
            differs,
        }
        .render()?,
    ))
}

async fn memory(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ListQuery>,
) -> PageResult {
    let snap = s.snapshot().await?;
    let scope = views::resolve_scope(&snap, &q.scope);
    let v = views::memory(&snap, &scope, &q.q, &q.kind, &q.host, q.select.is_some());
    let mut page = s.page(&headers, "/memory", "Memory", &snap, &scope, true);
    page.totals = views::plural(v.total, "note", "notes");
    q.apply(&mut page, &s);
    let pending = proposal_review::pending_notes(&s);
    let outside = import::memory_outside_page(&s, &snap, &scope, &pending);
    let from = proposal_review::for_memory(&s, &scope);
    let dream_cfg = dream::read_config(&s.sources.knowledge);
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    let dream_runs = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.dream_runs.list());
    let dream = views::dream(&dream_cfg, &clients, &dream_runs, &s.hub, &snap.harnesses);
    Ok(Html(
        MemoryPage {
            page,
            v,
            dream,
            outside,
            from,
        }
        .render()?,
    ))
}

/// Everything paired machines sent that waits for the owner, every kind.
async fn proposals_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ListQuery>,
) -> PageResult {
    let snap = s.snapshot().await?;
    let from = proposal_review::for_page(&s);
    let mut page = s.page(
        &headers,
        "/",
        "From your machines",
        &snap,
        &Scope::Global,
        false,
    );
    page.totals = format!("{} waiting", from.rows.len());
    q.apply(&mut page, &s);
    Ok(Html(ProposalsPage { page, from }.render()?))
}

async fn memory_detail(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Query(q): Query<ListQuery>,
) -> PageResult {
    let snap = s.snapshot().await?;
    let scope = views::resolve_scope(&snap, &q.scope);
    let v = views::memory_detail(&snap, &scope, &name).ok_or(AppError::NotFound)?;
    let mut page = s.page(&headers, "/memory", v.name.clone(), &snap, &scope, false);
    page.is_detail = true;
    q.apply(&mut page, &s);
    // Any store-backed note (global or imported `memory/projects/<project>/...`) can be edited.
    let name_pct = library::pct(&name);
    page.edit_href = (s.writer.is_some() && v.can_delete).then(|| match &scope {
        Scope::Global => format!("/memory/{name_pct}/edit"),
        Scope::Project(p) => format!("/memory/{name_pct}/edit?scope={p}"),
    });
    Ok(Html(MemoryDetailPage { page, v }.render()?))
}

async fn hooks(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ListQuery>,
) -> PageResult {
    let snap = s.snapshot().await?;
    let mut v = views::hooks(&snap, &s.paired_machines());
    v.open.clone_from(&q.open);
    let pending_hooks = proposal_review::for_hooks(&s);
    let outside = import::hooks_outside(&snap, &s.this_machine());
    let mut page = s.page(&headers, "/hooks", "Hooks", &snap, &Scope::Global, false);
    for r in &mut page.remote_outside_hooks {
        r.has_pending_proposal = r.importable
            && pending_hooks.rows.iter().any(|p| {
                let Some(hook_view) = p.hook.as_ref() else {
                    return false;
                };
                if hook_view.is_edit || !p.machine.eq_ignore_ascii_case(&r.machine) {
                    return false;
                }
                if let Some(replaces) = hook_view.replaces.as_deref() {
                    replaces == r.command
                } else {
                    p.title == r.name
                        && !r.config.is_empty()
                        && p.found.contains(&r.config)
                        && p.found.contains(&r.raw_event)
                }
            });
    }
    let outside_total = outside.rows.len() + page.remote_outside_hooks.len();
    page.totals = if pending_hooks.rows.is_empty() {
        format!("{} in Mixtape · {} outside", v.mixtape.len(), outside_total)
    } else {
        format!(
            "{} in Mixtape · {} pending · {} outside",
            v.mixtape.len(),
            pending_hooks.rows.len(),
            outside_total
        )
    };
    q.apply(&mut page, &s);
    Ok(Html(
        HooksPage {
            page,
            v,
            pending_hooks,
            outside,
        }
        .render()?,
    ))
}

#[derive(Debug, Default, Deserialize)]
struct MachinesQuery {
    #[serde(default)]
    flash: String,
}

async fn machines(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<MachinesQuery>,
) -> Result<Response, AppError> {
    let flash = match q.flash.as_str() {
        "revoked" => "Gateway token revoked.",
        "unconfirmed" => "Confirm with your passkey to revoke a gateway token.",
        _ => "",
    };
    let view = MachinesView {
        flash,
        ..MachinesView::default()
    };
    machines_page(&s, &headers, view).await
}

/// The machine list, polled every 10 seconds so a newly paired machine appears.
async fn machines_list(
    State(s): State<AppState>,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    let (page, machines, _) = machines_data(&s, &headers).await?;
    change::render_html(MachinesList {
        page,
        machines,
        confirm_forget: String::new(),
    })
}

/// The page frame and the machines, for the Machines page and its polled list.
async fn machines_data(
    s: &AppState,
    headers: &HeaderMap,
) -> Result<(Page, Vec<views::Machine>, Option<views::T3OverlayTip>), AppError> {
    let (frame, facts) = tokio::try_join!(s.frame(), s.machine_facts())?;
    let mut page = s.page_frame(headers, "/machines", "Machines", &frame);
    let (clients, latest) = s.writer.as_ref().map_or_else(
        || (Vec::new(), None),
        |w| (w.clients.list(), w.releases.numbers().last().copied()),
    );
    let t3_tip = views::t3_overlay_tip(&clients);
    let others = s.known_machines();
    let unsigned_builds = distribute::builds_waiting(s).await.is_some();
    let mut machines = views::machines(
        &facts.harnesses,
        &s.hub,
        &others,
        &clients,
        (latest, unsigned_builds),
    );
    for c in machines.iter_mut().flat_map(|m| m.clients.iter_mut()) {
        (c.gateway, c.gateway_live) = gateway::token_line(s.gateway.as_ref(), &c.id);
    }
    // Paired isn't reporting: a machine counts once one of its clients has sent a report.
    let reporting = machines
        .iter()
        .filter(|m| m.hub || m.clients.iter().any(|c| c.reporting))
        .count();
    let count = views::plural(machines.len(), "machine", "machines");
    page.totals = format!("{count} · {reporting} reporting");
    Ok((page, machines, t3_tip))
}

#[derive(Template)]
#[template(path = "desktop_this_machine.html")]
struct DesktopThisMachinePage {
    page: Page,
    in_desktop_app: bool,
}

pub(crate) fn is_desktop_v2_ua(ua: &str) -> bool {
    ua.split_ascii_whitespace().any(|tok| {
        tok.strip_prefix("MixtapeDesktop/")
            .and_then(|v| v.parse::<u32>().ok())
            .is_some_and(|v| v >= 2)
    })
}

pub(crate) fn is_desktop_v2(headers: &HeaderMap) -> bool {
    headers
        .get(header::USER_AGENT)
        .and_then(|v| v.to_str().ok())
        .is_some_and(is_desktop_v2_ua)
}

/// Native "This machine" page for `MixtapeDesktop/2+` (populated via the path-scoped
/// `window.__MIXTAPE_DESKTOP__` bridge in `/static/this-machine.js`), or plain-English
/// fallback instructions for regular browsers and older desktop builds.
async fn desktop_this_machine(
    State(s): State<AppState>,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    let frame = s.frame().await?;
    let in_desktop_app = is_desktop_v2(&headers);
    let page = s.page_frame(&headers, "/_desktop/this-machine", "This machine", &frame);
    change::render_html(DesktopThisMachinePage {
        page,
        in_desktop_app,
    })
}

/// The Machines page; `view` carries any one-time pairing command or machine awaiting
/// confirmation to be forgotten.
pub(crate) async fn machines_page(
    s: &AppState,
    headers: &HeaderMap,
    view: MachinesView,
) -> Result<Response, AppError> {
    let (mut page, machines, t3_tip) = machines_data(s, headers).await?;
    view.flash.clone_into(&mut page.flash);
    let confirm_forget = view.confirm_forget.unwrap_or_default();
    change::render_html(MachinesPage {
        page,
        machines,
        pair_command: view.pair_command,
        pair_code: view.pair_code,
        pair_hub_url: view.pair_hub_url,
        pair_deep_link: view.pair_deep_link,
        pair_qr_svg: view.pair_qr_svg,
        t3_tip,
        confirm_forget,
    })
}

#[cfg(test)]
mod security_header_tests {
    use super::*;
    use tower::ServiceExt as _;

    fn artifact_app(emit_hsts: bool) -> Router {
        let handler = || async {
            let mut res = "<html>ok</html>".into_response();
            artifacts::gate::apply(artifacts::gate::Surface::Hub, res.headers_mut());
            res.extensions_mut()
                .insert(artifacts::gate::ArtifactResponse);
            res
        };
        Router::new()
            .fallback(handler)
            .layer(middleware::from_fn_with_state(emit_hsts, security_headers))
    }

    #[tokio::test]
    async fn artifact_response_omits_hsts_on_local_http_and_keeps_it_on_https() {
        let local = artifact_app(false)
            .oneshot(
                axum::http::Request::get("/a/demo")
                    .body(axum::body::Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert!(
            local
                .headers()
                .get(header::STRICT_TRANSPORT_SECURITY)
                .is_none()
        );
        assert!(
            local
                .headers()
                .get(header::CONTENT_SECURITY_POLICY)
                .is_some()
        );

        let https = artifact_app(true)
            .oneshot(
                axum::http::Request::get("/a/demo")
                    .body(axum::body::Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(
            https
                .headers()
                .get(header::STRICT_TRANSPORT_SECURITY)
                .and_then(|v| v.to_str().ok()),
            Some("max-age=31536000")
        );
    }

    #[test]
    fn safe_csp_origin_rejects_injection_characters() {
        for ok in [
            "https://chatgpt.com",
            "https://claude.ai:8443",
            "http://127.0.0.1:8765",
            "http://[::1]:8765",
            "http://localhost:3000",
        ] {
            assert!(is_safe_csp_origin(ok), "expected safe origin: {ok}");
        }
        for bad in [
            "",
            "javascript:alert(1)",
            "https://a.example;sandbox",
            "https://a.example,default-src",
            "https://a.example'foo'",
            "https://a.example\"foo\"",
            "https://a.example foo",
            "https://a.example\\evil",
            "https://user@a.example",
            "ftp://a.example",
        ] {
            assert!(!is_safe_csp_origin(bad), "expected unsafe origin: {bad}");
        }
    }
}
