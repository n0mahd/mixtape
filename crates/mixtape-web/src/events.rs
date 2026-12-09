//! `GET /api/events`: a paired machine's wake-up line (decision "Instant sync wake over
//! server-sent events").
//!
//! A machine's `mxtp wake` holds this stream open with its machine token. The hub sends
//! one thing on it: the newest update's number, as `event: release` with
//! `data: {"latest":N}`, once on connect and again each time an update is stored (signed
//! by the passkey or by background sync's delegation). Nothing else ever goes down it: no
//! command, argument, address or update content. The number is what `GET /api/release`
//! already tells the same token (`x-mixtape-latest`), so the stream adds no privilege; the
//! machine still fetches, verifies and applies the update through its ordinary pass.
//!
//! A comment line every [`KEEPALIVE`] keeps idle connections open through proxies, and
//! lets the hub notice a machine that went away. Unpairing a machine ends its streams at
//! once. Each machine holds at most [`MAX_PER_CLIENT`] streams and the hub [`MAX_OPEN`],
//! so a client stuck in a reconnect loop can't use up the hub's file descriptors. When the
//! hub stops, every stream ends, so its graceful shutdown isn't held open.

use std::collections::HashMap;
use std::pin::Pin;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll};
use std::time::Duration;

use axum::body::{Body, Bytes};
use axum::extract::State;
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use tokio::sync::{broadcast, mpsc};

use crate::{AppError, AppState};

/// How often an idle stream carries a comment line.
pub const KEEPALIVE: Duration = Duration::from_secs(25);
/// Streams one paired machine may hold open at once.
pub const MAX_PER_CLIENT: usize = 4;
/// Streams the hub holds open at once, across every machine.
pub const MAX_OPEN: usize = 64;

/// Something a machine's stream may need to hear about. Only [`WakeEvent::Release`] ever
/// reaches a machine, and only as its number.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum WakeEvent {
    /// An update with this number was stored.
    Release(u64),
    /// This client was unpaired (or replaced by pairing again): its streams end.
    Unpaired(String),
    /// The hub is stopping: every stream ends.
    Stopping,
}

/// The hub's wake-up channel and the streams open on it. Cloning shares it.
#[derive(Clone, Debug)]
pub struct Wake {
    inner: Arc<Inner>,
}

#[derive(Debug)]
struct Inner {
    tx: broadcast::Sender<WakeEvent>,
    /// Open streams per client id.
    open: Mutex<HashMap<String, usize>>,
    stopping: AtomicBool,
}

impl Default for Wake {
    fn default() -> Self {
        Self::new()
    }
}

impl Wake {
    #[must_use]
    pub fn new() -> Self {
        // A slow stream that falls this far behind reads the newest number again instead.
        let (tx, _) = broadcast::channel(16);
        Self {
            inner: Arc::new(Inner {
                tx,
                open: Mutex::new(HashMap::new()),
                stopping: AtomicBool::new(false),
            }),
        }
    }

    /// Update `number` was stored.
    pub(crate) fn release(&self, number: u64) {
        let _ = self.inner.tx.send(WakeEvent::Release(number));
    }

    /// Client `id` no longer holds a token.
    pub(crate) fn unpaired(&self, id: &str) {
        let _ = self.inner.tx.send(WakeEvent::Unpaired(id.to_owned()));
    }

    /// Ends every stream, and refuses new ones: the hub is stopping.
    pub fn stop(&self) {
        self.inner.stopping.store(true, Ordering::SeqCst);
        let _ = self.inner.tx.send(WakeEvent::Stopping);
    }

    fn subscribe(&self) -> broadcast::Receiver<WakeEvent> {
        self.inner.tx.subscribe()
    }

    fn counts(&self) -> std::sync::MutexGuard<'_, HashMap<String, usize>> {
        self.inner
            .open
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// A place for one more stream from `client`, or None when it or the hub holds the
    /// most allowed.
    fn take_slot(&self, client: &str) -> Option<Slot> {
        let mut open = self.counts();
        let total: usize = open.values().sum();
        let mine = open.get(client).copied().unwrap_or(0);
        if total >= MAX_OPEN || mine >= MAX_PER_CLIENT {
            return None;
        }
        open.insert(client.to_owned(), mine + 1);
        Some(Slot {
            wake: self.clone(),
            client: client.to_owned(),
        })
    }

    /// Streams open now, for tests.
    #[cfg(test)]
    fn open_streams(&self) -> usize {
        self.counts().values().sum()
    }
}

/// One open stream's place, given back when the stream ends.
#[derive(Debug)]
struct Slot {
    wake: Wake,
    client: String,
}

impl Drop for Slot {
    fn drop(&mut self) {
        let mut open = self.wake.counts();
        if let Some(n) = open.get_mut(&self.client) {
            *n = n.saturating_sub(1);
            if *n == 0 {
                open.remove(&self.client);
            }
        }
    }
}

/// The one message a machine ever receives. Built from an integer, so it can carry
/// nothing else.
fn release_frame(number: u64) -> Bytes {
    Bytes::from(format!("event: release\ndata: {{\"latest\":{number}}}\n\n"))
}

const KEEPALIVE_FRAME: &[u8] = b": keepalive\n\n";

/// `GET /api/events`, with the machine's `Authorization: Bearer` token.
pub(crate) async fn api_events(
    State(s): State<AppState>,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    let w = Arc::clone(crate::edit::writer(&s)?);
    let Some(client) = w.clients.authenticate(&headers) else {
        return Ok((StatusCode::UNAUTHORIZED, "Unknown client token.\n").into_response());
    };
    // Seen, and which build it runs: written at most once a minute, as for `/api/release`.
    let _ = w
        .clients
        .record(&client.id, None, &crate::clients::Build::of(&headers));
    if w.wake.inner.stopping.load(Ordering::SeqCst) {
        return Ok((StatusCode::SERVICE_UNAVAILABLE, "The hub is stopping.\n").into_response());
    }
    let Some(slot) = w.wake.take_slot(&client.id) else {
        let mut res = (
            StatusCode::TOO_MANY_REQUESTS,
            "Too many open event streams for this machine.\n",
        )
            .into_response();
        res.headers_mut()
            .insert(header::RETRY_AFTER, HeaderValue::from_static("60"));
        return Ok(res);
    };
    // Listening before reading the newest number, so an update stored in between is
    // still heard.
    let events = w.wake.subscribe();
    let latest = w.releases.latest().map(|r| r.number);
    let (tx, rx) = mpsc::channel(4);
    tokio::spawn(feed(Arc::clone(&w), client.id, slot, events, latest, tx));
    let mut res = Body::new(EventBody { rx }).into_response();
    let h = res.headers_mut();
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    // Proxies that buffer by default pass each line on at once.
    h.insert("x-accel-buffering", HeaderValue::from_static("no"));
    Ok(res)
}

/// Feeds one stream until the machine goes away, is unpaired or the hub stops.
async fn feed(
    w: Arc<crate::Writer>,
    client: String,
    slot: Slot,
    mut events: broadcast::Receiver<WakeEvent>,
    latest: Option<u64>,
    tx: mpsc::Sender<Bytes>,
) {
    let _slot = slot;
    if let Some(n) = latest
        && tx.send(release_frame(n)).await.is_err()
    {
        return;
    }
    let start = tokio::time::Instant::now() + KEEPALIVE;
    let mut tick = tokio::time::interval_at(start, KEEPALIVE);
    loop {
        let frame = tokio::select! {
            () = tx.closed() => return,
            event = events.recv() => match event {
                Ok(WakeEvent::Release(n)) => release_frame(n),
                Ok(WakeEvent::Unpaired(id)) if id == client => return,
                Ok(WakeEvent::Unpaired(_)) => continue,
                Ok(WakeEvent::Stopping) | Err(broadcast::error::RecvError::Closed) => return,
                // Fell behind: the newest number says all the missed ones did.
                Err(broadcast::error::RecvError::Lagged(_)) => {
                    match w.releases.latest() {
                        Some(r) => release_frame(r.number),
                        None => continue,
                    }
                }
            },
            _ = tick.tick() => {
                // A token removed some way that sent no event still ends the stream.
                if !w.clients.knows(&client) {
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

/// The stream's body: whatever [`feed`] sends, as it sends it.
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

#[cfg(test)]
mod tests {
    use super::*;
    use axum::http::Request;
    use mixtape_core::release::{FORMAT, Manifest};
    use tower::ServiceExt as _;

    const ORIGIN: &str = "https://hub.test";

    struct Hub {
        _tmp: tempfile::TempDir,
        state: AppState,
        app: axum::Router,
        passkey: crate::test_passkey::Authenticator,
    }

    impl Hub {
        fn new() -> Self {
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
            let app = crate::test_router(state.clone(), &["owner@github"]);
            Self {
                _tmp: tmp,
                state,
                app,
                passkey: crate::test_passkey::Authenticator::new(
                    7,
                    crate::test_passkey::Kind::Es256,
                    ORIGIN,
                ),
            }
        }

        fn writer(&self) -> &crate::Writer {
            self.state.writer.as_deref().unwrap()
        }

        fn pair(&self, machine: &str) -> (String, String) {
            let p = self.writer().clients.pair(machine, "me", None).unwrap();
            (p.id, p.token)
        }

        fn store(&mut self, number: u64) {
            let release = self.passkey.verified_release(&Manifest {
                format: FORMAT,
                number,
                created: 0,
                hub: ORIGIN.to_owned(),
                sources: Vec::new(),
                owner_keys: Vec::new(),
                projects: Vec::new(),
                delegations_not_before: None,
                client_builds: std::collections::BTreeMap::new(),
            });
            self.writer().releases.save(&release).unwrap();
        }

        async fn open(&self, token: Option<&str>) -> Response {
            let mut req = Request::get("/api/events")
                .header("tailscale-user-login", "owner@github")
                .header(header::USER_AGENT, "mxtp/9.9.9");
            if let Some(t) = token {
                req = req.header(header::AUTHORIZATION, format!("Bearer {t}"));
            }
            self.app
                .clone()
                .oneshot(req.body(Body::empty()).unwrap())
                .await
                .unwrap()
        }
    }

    /// The next chunk of a stream, or None when it ended; panics if nothing comes soon.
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

    /// Nothing more arrives for a moment.
    async fn quiet(body: &mut Body) {
        let more = tokio::time::timeout(
            Duration::from_millis(200),
            std::future::poll_fn(|cx| http_body::Body::poll_frame(Pin::new(&mut *body), cx)),
        )
        .await;
        assert!(more.is_err(), "expected nothing, got {more:?}");
    }

    #[tokio::test]
    async fn without_a_paired_token_the_stream_is_refused() {
        let hub = Hub::new();
        assert_eq!(hub.open(None).await.status(), StatusCode::UNAUTHORIZED);
        let wrong = "a".repeat(64);
        assert_eq!(
            hub.open(Some(&wrong)).await.status(),
            StatusCode::UNAUTHORIZED
        );
        let (id, token) = hub.pair("laptop");
        hub.writer().clients.remove(&id).unwrap();
        assert_eq!(
            hub.open(Some(&token)).await.status(),
            StatusCode::UNAUTHORIZED,
            "an unpaired machine's token"
        );
        assert_eq!(hub.writer().wake.open_streams(), 0);
    }

    #[tokio::test]
    async fn says_the_newest_number_on_connect_then_each_new_one_and_nothing_else() {
        let mut hub = Hub::new();
        hub.store(1);
        hub.store(2);
        let (id, token) = hub.pair("laptop");
        let res = hub.open(Some(&token)).await;
        assert_eq!(res.status(), StatusCode::OK);
        assert_eq!(
            res.headers()[header::CONTENT_TYPE],
            "text/event-stream",
            "{:?}",
            res.headers()
        );
        let mut body = res.into_body();
        assert_eq!(
            next(&mut body).await.unwrap(),
            "event: release\ndata: {\"latest\":2}\n\n"
        );
        quiet(&mut body).await;
        hub.store(3);
        assert_eq!(
            next(&mut body).await.unwrap(),
            "event: release\ndata: {\"latest\":3}\n\n"
        );
        // Another machine unpaired is no news here.
        let (other, _) = hub.pair("desk");
        hub.writer().clients.remove(&other).unwrap();
        quiet(&mut body).await;
        // The build it runs is recorded, as on `/api/release`.
        let seen = hub.writer().clients.list();
        let me = seen.iter().find(|c| c.id == id).unwrap();
        assert_eq!(me.client_version.as_deref(), Some("9.9.9"));
    }

    #[tokio::test]
    async fn a_hub_with_no_update_says_nothing_until_one_is_stored() {
        let mut hub = Hub::new();
        let (_, token) = hub.pair("laptop");
        let mut body = hub.open(Some(&token)).await.into_body();
        quiet(&mut body).await;
        hub.store(1);
        assert_eq!(
            next(&mut body).await.unwrap(),
            "event: release\ndata: {\"latest\":1}\n\n"
        );
    }

    #[tokio::test]
    async fn every_message_is_a_release_number_and_nothing_more() {
        let mut hub = Hub::new();
        let (_, token) = hub.pair("laptop");
        let mut body = hub.open(Some(&token)).await.into_body();
        for n in 1..=5 {
            hub.store(n);
        }
        for n in 1..=5 {
            let frame = next(&mut body).await.unwrap();
            let lines: Vec<&str> = frame.trim_end().lines().collect();
            assert_eq!(
                lines,
                ["event: release", &format!("data: {{\"latest\":{n}}}")]
            );
            let data: serde_json::Value =
                serde_json::from_str(lines[1].strip_prefix("data: ").unwrap()).unwrap();
            assert_eq!(data, serde_json::json!({ "latest": n }));
        }
    }

    #[tokio::test]
    async fn unpairing_the_machine_ends_its_stream_at_once() {
        let mut hub = Hub::new();
        hub.store(1);
        let (id, token) = hub.pair("laptop");
        let mut body = hub.open(Some(&token)).await.into_body();
        assert!(next(&mut body).await.is_some());
        assert_eq!(hub.writer().wake.open_streams(), 1);
        hub.writer().clients.remove(&id).unwrap();
        assert_eq!(next(&mut body).await, None, "the stream ended");
        assert_eq!(
            hub.writer().wake.open_streams(),
            0,
            "its place is given back"
        );
        assert_eq!(
            hub.open(Some(&token)).await.status(),
            StatusCode::UNAUTHORIZED
        );
    }

    #[tokio::test]
    async fn removing_a_machine_by_name_or_pairing_again_ends_the_old_stream() {
        let hub = Hub::new();
        let (_, token) = hub.pair("laptop");
        let mut body = hub.open(Some(&token)).await.into_body();
        hub.writer().clients.remove_machine("LAPTOP").unwrap();
        assert_eq!(next(&mut body).await, None);

        let (_, token) = hub.pair("desk");
        let mut body = hub.open(Some(&token)).await.into_body();
        hub.writer()
            .clients
            .pair("desk", "me", Some(&token))
            .unwrap();
        assert_eq!(next(&mut body).await, None, "the replaced token's stream");
    }

    #[tokio::test]
    async fn a_machine_holds_at_most_four_streams_and_gets_them_back_when_they_close() {
        let hub = Hub::new();
        let (_, token) = hub.pair("laptop");
        let mut open = Vec::new();
        for _ in 0..MAX_PER_CLIENT {
            let res = hub.open(Some(&token)).await;
            assert_eq!(res.status(), StatusCode::OK);
            open.push(res);
        }
        let refused = hub.open(Some(&token)).await;
        assert_eq!(refused.status(), StatusCode::TOO_MANY_REQUESTS);
        assert_eq!(refused.headers()[header::RETRY_AFTER], "60");
        // Another machine isn't held back by this one.
        let (_, other) = hub.pair("desk");
        assert_eq!(hub.open(Some(&other)).await.status(), StatusCode::OK);
        // A machine that goes away gives its place back.
        open.pop();
        tokio::time::timeout(Duration::from_secs(5), async {
            while hub.writer().wake.open_streams() > MAX_PER_CLIENT - 1 {
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
        })
        .await
        .unwrap();
        assert_eq!(hub.open(Some(&token)).await.status(), StatusCode::OK);
    }

    #[tokio::test]
    async fn the_hub_holds_at_most_sixty_four_streams() {
        let hub = Hub::new();
        let mut open = Vec::new();
        for n in 0..MAX_OPEN / MAX_PER_CLIENT {
            let (_, token) = hub.pair(&format!("m{n}"));
            for _ in 0..MAX_PER_CLIENT {
                open.push(hub.open(Some(&token)).await);
            }
        }
        assert!(open.iter().all(|r| r.status() == StatusCode::OK));
        let (_, late) = hub.pair("late");
        assert_eq!(
            hub.open(Some(&late)).await.status(),
            StatusCode::TOO_MANY_REQUESTS
        );
    }

    #[tokio::test]
    async fn stopping_the_hub_ends_every_stream_and_opens_no_more() {
        let hub = Hub::new();
        let (_, token) = hub.pair("laptop");
        let mut body = hub.open(Some(&token)).await.into_body();
        hub.state.stop_events();
        assert_eq!(next(&mut body).await, None);
        assert_eq!(
            hub.open(Some(&token)).await.status(),
            StatusCode::SERVICE_UNAVAILABLE
        );
    }

    #[tokio::test(start_paused = true)]
    async fn an_idle_stream_carries_a_comment_every_twenty_five_seconds() {
        let hub = Hub::new();
        let (_, token) = hub.pair("laptop");
        let mut body = hub.open(Some(&token)).await.into_body();
        let started = tokio::time::Instant::now();
        let wait = Duration::from_secs(60);
        assert_eq!(within(wait, &mut body).await.unwrap(), ": keepalive\n\n");
        assert_eq!(started.elapsed(), KEEPALIVE);
        assert_eq!(within(wait, &mut body).await.unwrap(), ": keepalive\n\n");
        assert_eq!(started.elapsed(), 2 * KEEPALIVE);
    }
}
