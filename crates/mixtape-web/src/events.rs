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

use std::sync::Arc;
use std::time::Duration;

use axum::body::Bytes;
use axum::extract::State;
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use tokio::sync::broadcast::error::RecvError;

use crate::sse::{self, StreamAction};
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
    hub: Arc<sse::Hub<WakeEvent>>,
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
        Self {
            hub: Arc::new(sse::Hub::new(16, MAX_OPEN, MAX_PER_CLIENT)),
        }
    }

    /// Update `number` was stored.
    pub(crate) fn release(&self, number: u64) {
        self.hub.send(WakeEvent::Release(number));
    }

    /// Client `id` no longer holds a token.
    pub(crate) fn unpaired(&self, id: &str) {
        self.hub.send(WakeEvent::Unpaired(id.to_owned()));
    }

    /// Ends every stream, and refuses new ones: the hub is stopping.
    pub fn stop(&self) {
        self.hub.stop(WakeEvent::Stopping);
    }

    /// Streams open now, for tests.
    #[cfg(test)]
    fn open_streams(&self) -> usize {
        self.hub.open_streams()
    }
}

/// The one message a machine ever receives. Built from an integer, so it can carry
/// nothing else.
fn release_frame(number: u64) -> Bytes {
    sse::frame("release", &format!("{{\"latest\":{number}}}"))
}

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
    if w.wake.hub.is_stopping() {
        return Ok((StatusCode::SERVICE_UNAVAILABLE, "The hub is stopping.\n").into_response());
    }
    let Some(slot) = w.wake.hub.take_slot(&client.id) else {
        return Ok(sse::retry_after(
            StatusCode::TOO_MANY_REQUESTS,
            "60",
            "Too many open event streams for this machine.\n",
        ));
    };
    // Listening before reading the newest number, so an update stored in between is
    // still heard.
    let events = w.wake.hub.subscribe();
    if w.wake.hub.is_stopping() {
        return Ok((StatusCode::SERVICE_UNAVAILABLE, "The hub is stopping.\n").into_response());
    }
    let initial = w.releases.latest().map(|r| release_frame(r.number));
    let client_id = client.id;
    let w_events = Arc::clone(&w);
    let client_ev = client_id.clone();
    Ok(sse::spawn_stream(
        slot,
        initial,
        events,
        KEEPALIVE,
        move |event| match event {
            Ok(WakeEvent::Release(n)) => StreamAction::Send(release_frame(n)),
            Ok(WakeEvent::Unpaired(id)) if id == client_ev => StreamAction::Close,
            Ok(WakeEvent::Unpaired(_)) => StreamAction::Skip,
            Ok(WakeEvent::Stopping) | Err(RecvError::Closed) => StreamAction::Close,
            // Fell behind: the newest number says all the missed ones did.
            Err(RecvError::Lagged(_)) => match w_events.releases.latest() {
                Some(r) => StreamAction::Send(release_frame(r.number)),
                None => StreamAction::Skip,
            },
        },
        // A token removed some way that sent no event still ends the stream.
        move || w.clients.knows(&client_id),
    ))
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::body::Body;
    use axum::http::{Request, header};
    use tower::ServiceExt as _;

    use crate::test_repo::{
        LOGIN, ORIGIN, empty_hub, empty_release, next_sse as next, quiet_sse as quiet,
        within_sse as within,
    };

    struct Hub {
        _tmp: tempfile::TempDir,
        state: AppState,
        app: axum::Router,
        passkey: crate::test_passkey::Authenticator,
    }

    impl Hub {
        fn new() -> Self {
            let (tmp, state, app) = empty_hub(&[], false);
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
            let release = empty_release(&mut self.passkey, ORIGIN, number);
            self.writer().releases.save(&release).unwrap();
        }

        async fn open(&self, token: Option<&str>) -> Response {
            let mut req = Request::get("/api/events")
                .header("tailscale-user-login", LOGIN)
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
