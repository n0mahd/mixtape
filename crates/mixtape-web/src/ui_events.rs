//! `GET /ui/events`: owner-only generation tick stream for zero-polling UI live refresh.
//!
//! Open signed-in hub tabs and Mixtape Desktop hold this stream open while visible (and
//! close it when hidden). The hub sends only one thing on it: a monotonic integer
//! generation counter as `event: state` with `data: {"gen":N}`, once on connect and again
//! whenever hub state mutates (`UiEvents::bump`), plus a `: keepalive` comment every
//! [`KEEPALIVE`]. Zero secrets, zero catalog content, zero git calls, zero HTML rendering.
//!
//! Each hub caps concurrent UI streams at [`MAX_UI_STREAMS`] (returning `503` when full),
//! and [`UiEvents::stop`] ends every open stream immediately on graceful shutdown.

use std::io::Read;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::task::{Context, Poll};
use std::time::Duration;

use axum::body::{Body, Bytes};
use axum::extract::State;
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use axum::response::{IntoResponse, Response};
use mixtape_core::artifacts::port::{ArtifactStore, GcReport, StoreError};
use mixtape_core::artifacts::wire::{
    NewComment, PublishFinish, PublishStart, PublishStarted, Published,
};
use mixtape_core::artifacts::{
    Artifact, BlobId, Comment, Domain, DomainTarget, Publisher, ShareLink, SiteSlug,
    VersionManifest, VersionNo, Visibility,
};
use tokio::sync::{broadcast, mpsc};

use crate::{AppError, AppState};

/// Internal request header set by `require_login` only on safe `GET` HTML pages (stripped
/// from untrusted requests first), so `edit::decorate` never emits `data-ui-gen` on
/// `POST`-rendered HTML responses or interactive wizard/review/editor pages.
pub(crate) const ALLOW_LIVE_REFRESH: &str = "x-mixtape-live-refresh";

/// Whether a `GET` page at `path` may opt into push-driven live refresh (`data-ui-gen`).
/// Excludes editors, confirmation/review/approval ceremonies, interactive wizards, and
/// auth pages.
#[must_use]
pub(crate) fn allow_live_refresh(path: &str) -> bool {
    if matches!(
        path,
        "/skills/add-github"
            | "/skills/updates/all"
            | "/skills/tidy"
            | "/skills/confirm"
            | "/memory/confirm"
            | "/mcp/bring-in/key"
            | "/send/check"
            | "/signin"
    ) {
        return false;
    }
    if path.starts_with("/skills/add-github/")
        || path.starts_with("/send/review/")
        || path.starts_with("/mcp/approve/")
        || path.starts_with("/mcp/connect/")
        || path.starts_with("/auth/")
        || path.starts_with("/setup/")
    {
        return false;
    }
    // `/instructions/{scope}/{file}/{action}` is a confirmation page (4+ slashes).
    if path.starts_with("/instructions/") && path.matches('/').count() >= 4 {
        return false;
    }
    for seg in path.split('/') {
        if matches!(
            seg,
            "edit"
                | "new"
                | "add"
                | "rename"
                | "delete"
                | "confirm"
                | "compare"
                | "compare-copies"
                | "update"
        ) {
            return false;
        }
    }
    true
}

/// How often an idle UI stream carries a comment line.
pub const KEEPALIVE: Duration = Duration::from_secs(30);
/// Maximum concurrent owner UI event streams held open by the hub.
pub const MAX_UI_STREAMS: usize = 16;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum UiEvent {
    State(u64),
    Stopping,
}

/// Monotonic UI state generation counter and broadcast channel. Cloning shares it.
#[derive(Clone, Debug)]
pub struct UiEvents {
    inner: Arc<Inner>,
}

#[derive(Debug)]
struct Inner {
    generation: AtomicU64,
    tx: broadcast::Sender<UiEvent>,
    open: AtomicUsize,
    stopping: AtomicBool,
}

impl Default for UiEvents {
    fn default() -> Self {
        Self::new()
    }
}

impl UiEvents {
    #[must_use]
    pub fn new() -> Self {
        let (tx, _) = broadcast::channel(32);
        Self {
            inner: Arc::new(Inner {
                generation: AtomicU64::new(0),
                tx,
                open: AtomicUsize::new(0),
                stopping: AtomicBool::new(false),
            }),
        }
    }

    /// Current monotonic UI state generation.
    #[must_use]
    pub fn current(&self) -> u64 {
        self.inner.generation.load(Ordering::SeqCst)
    }

    /// Advances the generation counter by 1 and notifies open UI streams.
    /// Strictly in-memory: one atomic increment and a copy-value broadcast send.
    pub fn bump(&self) {
        let next = self.inner.generation.fetch_add(1, Ordering::SeqCst) + 1;
        let _ = self.inner.tx.send(UiEvent::State(next));
    }

    /// Ends every open UI stream and refuses new ones: the hub is stopping.
    pub fn stop(&self) {
        self.inner.stopping.store(true, Ordering::SeqCst);
        let _ = self.inner.tx.send(UiEvent::Stopping);
    }

    fn subscribe(&self) -> broadcast::Receiver<UiEvent> {
        self.inner.tx.subscribe()
    }

    fn take_slot(&self) -> Option<Slot> {
        let mut cur = self.inner.open.load(Ordering::SeqCst);
        loop {
            if cur >= MAX_UI_STREAMS {
                return None;
            }
            match self.inner.open.compare_exchange_weak(
                cur,
                cur + 1,
                Ordering::SeqCst,
                Ordering::SeqCst,
            ) {
                Ok(_) => {
                    return Some(Slot {
                        events: self.clone(),
                    });
                }
                Err(actual) => cur = actual,
            }
        }
    }

    #[cfg(test)]
    pub(crate) fn open_streams(&self) -> usize {
        self.inner.open.load(Ordering::SeqCst)
    }
}

#[derive(Debug)]
struct Slot {
    events: UiEvents,
}

impl Drop for Slot {
    fn drop(&mut self) {
        self.events.inner.open.fetch_sub(1, Ordering::SeqCst);
    }
}

/// The only data frame emitted on `/ui/events`: a single integer generation counter.
fn state_frame(generation: u64) -> Bytes {
    Bytes::from(format!("event: state\ndata: {{\"gen\":{generation}}}\n\n"))
}

const KEEPALIVE_FRAME: &[u8] = b": keepalive\n\n";

/// `GET /ui/events` (and `HEAD /ui/events` for lightweight auth probes): owner-only SSE
/// stream emitting `event: state` with `data: {"gen":N}`.
pub(crate) async fn ui_events(
    State(s): State<AppState>,
    method: Method,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    // Defense in depth alongside `require_login`: in PasskeyOnly mode an active owner
    // passkey session is mandatory; in Tailscale mode `require_login` already verified
    // an allowed Tailscale login from tailscaled.
    let session_key = s.writer.as_ref().and_then(|w| w.auth.session_key(&headers));
    if s.passkey_only && session_key.is_none() {
        return Ok((StatusCode::UNAUTHORIZED, "Sign in with a passkey first.\n").into_response());
    }
    if s.ui_events.inner.stopping.load(Ordering::SeqCst) {
        return Ok((StatusCode::SERVICE_UNAVAILABLE, "The hub is stopping.\n").into_response());
    }
    // Lightweight auth probe used by the client after a fatal EventSource error to
    // distinguish 401/403 (stop reconnecting) from transient disconnects: zero slots,
    // zero spawned tasks.
    if method == Method::HEAD {
        let mut res = StatusCode::OK.into_response();
        res.extensions_mut().insert(crate::compress::NoCompress);
        return Ok(res);
    }
    let Some(slot) = s.ui_events.take_slot() else {
        let mut res = (
            StatusCode::SERVICE_UNAVAILABLE,
            "Too many open UI event streams.\n",
        )
            .into_response();
        res.headers_mut()
            .insert(header::RETRY_AFTER, HeaderValue::from_static("30"));
        return Ok(res);
    };
    // Subscribe BEFORE reading the current generation so a bump in between is never missed,
    // and re-check `stopping` after subscribing so a concurrent `stop()` never strands a stream.
    let rx_events = s.ui_events.subscribe();
    if s.ui_events.inner.stopping.load(Ordering::SeqCst) {
        return Ok((StatusCode::SERVICE_UNAVAILABLE, "The hub is stopping.\n").into_response());
    }
    let initial = s.ui_events.current();
    let (tx, rx) = mpsc::channel(4);
    let session_guard = if s.passkey_only {
        s.writer
            .as_ref()
            .zip(session_key)
            .map(|(w, k)| (Arc::clone(w), k))
    } else {
        None
    };
    tokio::spawn(feed(
        s.ui_events.clone(),
        slot,
        rx_events,
        initial,
        session_guard,
        tx,
    ));
    let mut res = Body::new(EventBody { rx }).into_response();
    let h = res.headers_mut();
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    h.insert("x-accel-buffering", HeaderValue::from_static("no"));
    res.extensions_mut().insert(crate::compress::NoCompress);
    Ok(res)
}

async fn feed(
    ui: UiEvents,
    slot: Slot,
    mut events: broadcast::Receiver<UiEvent>,
    initial: u64,
    session_guard: Option<(Arc<crate::Writer>, String)>,
    tx: mpsc::Sender<Bytes>,
) {
    let _slot = slot;
    let mut last_sent = initial;
    if tx.send(state_frame(initial)).await.is_err() {
        return;
    }
    let start = tokio::time::Instant::now() + KEEPALIVE;
    let mut tick = tokio::time::interval_at(start, KEEPALIVE);
    loop {
        let frame = tokio::select! {
            () = tx.closed() => return,
            event = events.recv() => match event {
                Ok(UiEvent::State(n)) if n > last_sent => {
                    last_sent = n;
                    state_frame(n)
                }
                Ok(UiEvent::State(_)) => continue,
                Ok(UiEvent::Stopping) | Err(broadcast::error::RecvError::Closed) => return,
                Err(broadcast::error::RecvError::Lagged(_)) => {
                    let cur = ui.current();
                    if cur > last_sent {
                        last_sent = cur;
                        state_frame(cur)
                    } else {
                        continue;
                    }
                }
            },
            _ = tick.tick() => {
                if let Some((w, key)) = &session_guard
                    && !w.auth.has_session_key(key)
                {
                    return;
                }
                Bytes::from_static(KEEPALIVE_FRAME)
            }
        };
        if tx.send(frame).await.is_err() {
            return;
        }
    }
}

struct EventBody {
    rx: mpsc::Receiver<Bytes>,
}

impl http_body::Body for EventBody {
    type Data = Bytes;
    type Error = std::convert::Infallible;

    fn poll_frame(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<http_body::Frame<Bytes>, Self::Error>>> {
        self.rx
            .poll_recv(cx)
            .map(|chunk| chunk.map(|b| Ok(http_body::Frame::data(b))))
    }
}

/// Thin [`ArtifactStore`] decorator that bumps [`UiEvents`] whenever any mutating
/// artifact store operation succeeds, keeping all artifact handlers decoupled.
#[derive(Debug)]
pub(crate) struct NotifyingArtifactStore {
    inner: Arc<dyn ArtifactStore>,
    ui_events: UiEvents,
}

impl NotifyingArtifactStore {
    pub(crate) fn wrap(
        inner: Arc<dyn ArtifactStore>,
        ui_events: UiEvents,
    ) -> Arc<dyn ArtifactStore> {
        Arc::new(Self { inner, ui_events })
    }
}

impl ArtifactStore for NotifyingArtifactStore {
    fn list(&self, deleted: bool) -> Result<Vec<Artifact>, StoreError> {
        self.inner.list(deleted)
    }

    fn get(&self, slug: &SiteSlug) -> Result<Option<Artifact>, StoreError> {
        self.inner.get(slug)
    }

    fn manifest(
        &self,
        slug: &SiteSlug,
        v: VersionNo,
    ) -> Result<Option<VersionManifest>, StoreError> {
        self.inner.manifest(slug, v)
    }

    fn open_blob(&self, id: &BlobId) -> Result<Box<dyn Read + Send>, StoreError> {
        self.inner.open_blob(id)
    }

    fn generation(&self) -> u64 {
        self.inner.generation()
    }

    fn grant_key(&self) -> [u8; 32] {
        self.inner.grant_key()
    }

    fn usage_bytes(&self) -> u64 {
        self.inner.usage_bytes()
    }

    fn quota_bytes(&self) -> u64 {
        self.inner.quota_bytes()
    }

    fn missing(&self, blobs: &[BlobId]) -> Vec<BlobId> {
        self.inner.missing(blobs)
    }

    fn put_blob(
        &self,
        by: &Publisher,
        expected: Option<&BlobId>,
        max: u64,
        data: &mut dyn Read,
    ) -> Result<BlobId, StoreError> {
        self.inner.put_blob(by, expected, max, data)
    }

    fn start(&self, by: &Publisher, req: PublishStart) -> Result<PublishStarted, StoreError> {
        self.inner.start(by, req)
    }

    fn finish(&self, by: &Publisher, req: PublishFinish) -> Result<Published, StoreError> {
        let out = self.inner.finish(by, req)?;
        self.ui_events.bump();
        Ok(out)
    }

    fn promote(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        v: VersionNo,
    ) -> Result<Artifact, StoreError> {
        let out = self.inner.promote(by, slug, v)?;
        self.ui_events.bump();
        Ok(out)
    }

    fn set_visibility(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        vis: Visibility,
    ) -> Result<Artifact, StoreError> {
        let out = self.inner.set_visibility(by, slug, vis)?;
        self.ui_events.bump();
        Ok(out)
    }

    fn shares(&self, slug: &SiteSlug) -> Result<Vec<ShareLink>, StoreError> {
        self.inner.shares(slug)
    }

    fn find_share(
        &self,
        token_hash: &[u8; 32],
    ) -> Result<Option<(SiteSlug, ShareLink)>, StoreError> {
        self.inner.find_share(token_hash)
    }

    fn create_share(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        link: ShareLink,
    ) -> Result<ShareLink, StoreError> {
        let out = self.inner.create_share(by, slug, link)?;
        self.ui_events.bump();
        Ok(out)
    }

    fn revoke_share(&self, by: &Publisher, slug: &SiteSlug, id: &str) -> Result<(), StoreError> {
        self.inner.revoke_share(by, slug, id)?;
        self.ui_events.bump();
        Ok(())
    }

    fn comments(&self, slug: &SiteSlug) -> Result<Vec<Comment>, StoreError> {
        self.inner.comments(slug)
    }

    fn add_comment(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        c: NewComment,
    ) -> Result<Comment, StoreError> {
        let out = self.inner.add_comment(by, slug, c)?;
        self.ui_events.bump();
        Ok(out)
    }

    fn resolve_comment(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        id: &str,
        resolved: bool,
    ) -> Result<(), StoreError> {
        self.inner.resolve_comment(by, slug, id, resolved)?;
        self.ui_events.bump();
        Ok(())
    }

    fn domains(&self) -> Result<Vec<Domain>, StoreError> {
        self.inner.domains()
    }

    fn upsert_domain(&self, by: &Publisher, d: Domain) -> Result<(), StoreError> {
        self.inner.upsert_domain(by, d)?;
        self.ui_events.bump();
        Ok(())
    }

    fn remove_domain(&self, by: &Publisher, name: &str) -> Result<(), StoreError> {
        self.inner.remove_domain(by, name)?;
        self.ui_events.bump();
        Ok(())
    }

    fn attach_domain(
        &self,
        by: &Publisher,
        name: &str,
        target: DomainTarget,
    ) -> Result<(), StoreError> {
        self.inner.attach_domain(by, name, target)?;
        self.ui_events.bump();
        Ok(())
    }

    fn delete(&self, by: &Publisher, slug: &SiteSlug) -> Result<(), StoreError> {
        self.inner.delete(by, slug)?;
        self.ui_events.bump();
        Ok(())
    }

    fn restore(&self, by: &Publisher, slug: &SiteSlug) -> Result<(), StoreError> {
        self.inner.restore(by, slug)?;
        self.ui_events.bump();
        Ok(())
    }

    fn purge_expired(&self, now: u64) -> Result<usize, StoreError> {
        let n = self.inner.purge_expired(now)?;
        if n > 0 {
            self.ui_events.bump();
        }
        Ok(n)
    }

    fn gc(&self) -> Result<GcReport, StoreError> {
        self.inner.gc()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::http::Request;
    use tower::ServiceExt as _;

    const ORIGIN: &str = "https://hub.test";

    struct Hub {
        _tmp: tempfile::TempDir,
        state: AppState,
        app: axum::Router,
    }

    impl Hub {
        fn tailscale() -> Self {
            let (tmp, state) = Self::state();
            let app = crate::test_router(state.clone(), &["owner@github"]);
            Self {
                _tmp: tmp,
                state,
                app,
            }
        }

        fn passkey_only() -> Self {
            let (tmp, state) = Self::state();
            let app = crate::router(state.clone(), crate::Access::passkey_only());
            Self {
                _tmp: tmp,
                state,
                app,
            }
        }

        fn state() -> (tempfile::TempDir, AppState) {
            let tmp = tempfile::tempdir().unwrap();
            let home = tmp.path().to_path_buf();
            let knowledge = home.join("Knowledge");
            std::fs::create_dir_all(&knowledge).unwrap();
            let sources = mixtape_fs::Sources {
                home: home.clone(),
                knowledge,
                public_skills: None,
                projects: Vec::new(),
            };
            let writer = crate::Writer::open(ORIGIN, &home.join("state"), Duration::ZERO).unwrap();
            let state = AppState::new(sources, "hub", Vec::new(), Some(writer));
            (tmp, state)
        }

        fn sign_in(&self) -> String {
            let token = self
                .state
                .writer
                .as_ref()
                .unwrap()
                .auth
                .sign_in("test-key", None);
            format!("{}={token}", crate::auth::COOKIE)
        }

        async fn open_tailscale(&self, login: Option<&str>) -> Response {
            let mut req = Request::get("/ui/events").header("sec-fetch-site", "same-origin");
            if let Some(l) = login {
                req = req.header("tailscale-user-login", l);
            }
            self.app
                .clone()
                .oneshot(req.body(Body::empty()).unwrap())
                .await
                .unwrap()
        }

        async fn open_passkey(&self, cookie: Option<&str>) -> Response {
            let mut req = Request::get("/ui/events").header("sec-fetch-site", "same-origin");
            if let Some(c) = cookie {
                req = req.header(header::COOKIE, c);
            }
            self.app
                .clone()
                .oneshot(req.body(Body::empty()).unwrap())
                .await
                .unwrap()
        }
    }

    async fn next(body: &mut Body) -> Option<String> {
        within(Duration::from_secs(5), body).await
    }

    async fn within(wait: Duration, body: &mut Body) -> Option<String> {
        let frame = tokio::time::timeout(
            wait,
            std::future::poll_fn(|cx| http_body::Body::poll_frame(Pin::new(&mut *body), cx)),
        )
        .await
        .expect("the stream said nothing in time");
        frame.map(|f| String::from_utf8(f.unwrap().into_data().unwrap().to_vec()).unwrap())
    }

    async fn quiet(body: &mut Body) {
        let more = tokio::time::timeout(
            Duration::from_millis(200),
            std::future::poll_fn(|cx| http_body::Body::poll_frame(Pin::new(&mut *body), cx)),
        )
        .await;
        assert!(more.is_err(), "expected nothing, got {more:?}");
    }

    #[tokio::test]
    async fn strangers_are_refused_in_tailscale_and_passkey_only_modes() {
        let ts = Hub::tailscale();
        assert_eq!(
            ts.open_tailscale(None).await.status(),
            StatusCode::FORBIDDEN
        );
        assert_eq!(
            ts.open_tailscale(Some("stranger@github")).await.status(),
            StatusCode::FORBIDDEN
        );
        assert_eq!(ts.state.ui_events.open_streams(), 0);

        let pk = Hub::passkey_only();
        let res = pk.open_passkey(None).await;
        assert_eq!(res.status(), StatusCode::UNAUTHORIZED);
        let res = pk.open_passkey(Some("__Host-mixtape=bogus")).await;
        assert_eq!(res.status(), StatusCode::UNAUTHORIZED);
        // HEAD probe also fails closed with 401 when unauthenticated.
        let head = pk
            .app
            .clone()
            .oneshot(Request::head("/ui/events").body(Body::empty()).unwrap())
            .await
            .unwrap();
        assert_eq!(head.status(), StatusCode::UNAUTHORIZED);
        assert_eq!(pk.state.ui_events.open_streams(), 0);
    }

    #[tokio::test]
    async fn emits_initial_generation_then_monotonic_ticks_and_never_compresses() {
        let pk = Hub::passkey_only();
        let cookie = pk.sign_in();
        // Bump twice before connect so initial gen is 2.
        pk.state.ui_events.bump();
        pk.state.ui_events.bump();
        assert_eq!(pk.state.ui_events.current(), 2);

        // HEAD probe succeeds without claiming a stream slot.
        let head = pk
            .app
            .clone()
            .oneshot(
                Request::head("/ui/events")
                    .header(header::COOKIE, &cookie)
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(head.status(), StatusCode::OK);
        assert_eq!(pk.state.ui_events.open_streams(), 0);

        let req = Request::get("/ui/events")
            .header(header::COOKIE, &cookie)
            .header(header::ACCEPT_ENCODING, "br, gzip")
            .header("sec-fetch-site", "same-origin")
            .body(Body::empty())
            .unwrap();
        let res = pk.app.clone().oneshot(req).await.unwrap();
        assert_eq!(res.status(), StatusCode::OK);
        assert_eq!(res.headers()[header::CONTENT_TYPE], "text/event-stream");
        assert_eq!(res.headers()["x-accel-buffering"], "no");
        assert_eq!(res.headers()[header::CACHE_CONTROL], "no-store");
        assert!(res.headers().get(header::CONTENT_ENCODING).is_none());

        let mut body = res.into_body();
        assert_eq!(
            next(&mut body).await.unwrap(),
            "event: state\ndata: {\"gen\":2}\n\n"
        );
        quiet(&mut body).await;

        pk.state.ui_events.bump();
        assert_eq!(pk.state.ui_events.current(), 3);
        let frame = next(&mut body).await.unwrap();
        assert_eq!(frame, "event: state\ndata: {\"gen\":3}\n\n");
        let lines: Vec<&str> = frame.trim_end().lines().collect();
        let data: serde_json::Value =
            serde_json::from_str(lines[1].strip_prefix("data: ").unwrap()).unwrap();
        assert_eq!(data, serde_json::json!({ "gen": 3 }));
    }

    #[tokio::test]
    async fn enforces_max_ui_streams_and_reclaims_slots_on_drop() {
        let hub = Hub::tailscale();
        let mut open = Vec::new();
        for _ in 0..MAX_UI_STREAMS {
            let res = hub.open_tailscale(Some("owner@github")).await;
            assert_eq!(res.status(), StatusCode::OK);
            open.push(res);
        }
        assert_eq!(hub.state.ui_events.open_streams(), MAX_UI_STREAMS);
        let refused = hub.open_tailscale(Some("owner@github")).await;
        assert_eq!(refused.status(), StatusCode::SERVICE_UNAVAILABLE);
        assert_eq!(refused.headers()[header::RETRY_AFTER], "30");

        open.pop();
        tokio::time::timeout(Duration::from_secs(5), async {
            while hub.state.ui_events.open_streams() >= MAX_UI_STREAMS {
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
        })
        .await
        .unwrap();
        assert_eq!(
            hub.open_tailscale(Some("owner@github")).await.status(),
            StatusCode::OK
        );
    }

    #[tokio::test]
    async fn stopping_the_hub_ends_every_ui_stream_and_refuses_new_ones() {
        let hub = Hub::tailscale();
        let mut body = hub.open_tailscale(Some("owner@github")).await.into_body();
        assert_eq!(
            next(&mut body).await.unwrap(),
            "event: state\ndata: {\"gen\":0}\n\n"
        );
        hub.state.stop_events();
        assert_eq!(next(&mut body).await, None);
        assert_eq!(
            hub.open_tailscale(Some("owner@github")).await.status(),
            StatusCode::SERVICE_UNAVAILABLE
        );
    }

    #[tokio::test(start_paused = true)]
    async fn idle_ui_stream_emits_keepalive_every_thirty_seconds() {
        let hub = Hub::tailscale();
        let mut body = hub.open_tailscale(Some("owner@github")).await.into_body();
        assert_eq!(
            next(&mut body).await.unwrap(),
            "event: state\ndata: {\"gen\":0}\n\n"
        );
        let started = tokio::time::Instant::now();
        let wait = Duration::from_secs(60);
        assert_eq!(within(wait, &mut body).await.unwrap(), ": keepalive\n\n");
        assert_eq!(started.elapsed(), KEEPALIVE);
        assert_eq!(within(wait, &mut body).await.unwrap(), ": keepalive\n\n");
        assert_eq!(started.elapsed(), 2 * KEEPALIVE);
    }

    #[tokio::test]
    async fn signed_in_html_page_carries_data_ui_gen_and_signed_out_does_not() {
        let hub = Hub::tailscale();
        hub.state.ui_events.bump();
        hub.state.ui_events.bump();
        let cookie = hub.sign_in();

        let signed_in = hub
            .app
            .clone()
            .oneshot(
                Request::get("/")
                    .header("tailscale-user-login", "owner@github")
                    .header(header::COOKIE, &cookie)
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        let html = axum::body::to_bytes(signed_in.into_body(), 1024 * 1024)
            .await
            .unwrap();
        let html = String::from_utf8(html.to_vec()).unwrap();
        assert!(html.contains(r#"<body data-ui-gen="2">"#), "{html}");

        let signed_out = hub
            .app
            .clone()
            .oneshot(
                Request::get("/")
                    .header("tailscale-user-login", "owner@github")
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        let html = axum::body::to_bytes(signed_out.into_body(), 1024 * 1024)
            .await
            .unwrap();
        let html = String::from_utf8(html.to_vec()).unwrap();
        assert!(!html.contains("data-ui-gen"), "{html}");

        // Interactive wizard/review GET pages and spoofed internal headers never get data-ui-gen.
        for path in [
            "/skills/add-github",
            "/skills/updates/all",
            "/skills/tidy",
            "/mcp/new",
        ] {
            let res = hub
                .app
                .clone()
                .oneshot(
                    Request::get(path)
                        .header("tailscale-user-login", "owner@github")
                        .header(header::COOKIE, &cookie)
                        .header(ALLOW_LIVE_REFRESH, "1")
                        .body(Body::empty())
                        .unwrap(),
                )
                .await
                .unwrap();
            let html = axum::body::to_bytes(res.into_body(), 1024 * 1024)
                .await
                .unwrap();
            let html = String::from_utf8(html.to_vec()).unwrap();
            assert!(!html.contains("data-ui-gen"), "{path}: {html}");
        }

        // POST-rendered HTML responses never carry data-ui-gen even if the client tries to spoof the header.
        let csrf = hub
            .state
            .writer
            .as_ref()
            .unwrap()
            .auth
            .session(&{
                let mut h = HeaderMap::new();
                h.insert(header::COOKIE, cookie.parse().unwrap());
                h
            })
            .unwrap()
            .csrf;
        let post_res = hub
            .app
            .clone()
            .oneshot(
                Request::post("/machines/pair")
                    .header("tailscale-user-login", "owner@github")
                    .header(header::ORIGIN, ORIGIN)
                    .header(header::COOKIE, &cookie)
                    .header(ALLOW_LIVE_REFRESH, "1")
                    .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                    .body(Body::from(format!("csrf={csrf}")))
                    .unwrap(),
            )
            .await
            .unwrap();
        let post_html = axum::body::to_bytes(post_res.into_body(), 1024 * 1024)
            .await
            .unwrap();
        let post_html = String::from_utf8(post_html.to_vec()).unwrap();
        assert!(!post_html.contains("data-ui-gen"), "{post_html}");
    }
}
