//! Shared Server-Sent Events (SSE) transport base for [`crate::events`] (`/api/events`)
//! and [`crate::ui_events`] (`/ui/events`).
//!
//! Provides RAII connection-slot accounting (global and optional per-key caps), broadcast +
//! graceful-shutdown hub state, keepalive heartbeats, standard anti-buffering / anti-BREACH
//! response headers (`Content-Type: text/event-stream`, `Cache-Control: no-store`,
//! `X-Accel-Buffering: no`, [`crate::compress::NoCompress`]), and the streaming body.

use std::collections::HashMap;
use std::pin::Pin;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, MutexGuard};
use std::task::{Context, Poll};
use std::time::Duration;

use axum::body::{Body, Bytes};
use axum::http::{HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use tokio::sync::{broadcast, mpsc};

const KEEPALIVE_FRAME: &[u8] = b": keepalive\n\n";

/// Formats one SSE event frame: `event: <name>\ndata: <data>\n\n`.
#[must_use]
pub(crate) fn frame(event: &str, data: &str) -> Bytes {
    Bytes::from(format!("event: {event}\ndata: {data}\n\n"))
}

/// Builds a rate-limit / capacity error response with `Retry-After`.
#[must_use]
pub(crate) fn retry_after(status: StatusCode, secs: &'static str, body: &'static str) -> Response {
    let mut res = (status, body).into_response();
    res.headers_mut()
        .insert(header::RETRY_AFTER, HeaderValue::from_static(secs));
    res
}

/// What the SSE feed loop should do in response to one broadcast notification.
pub(crate) enum StreamAction {
    Send(Bytes),
    Skip,
    Close,
}

#[derive(Debug)]
struct SlotPool {
    max_open: usize,
    max_per_key: usize,
    open: Mutex<HashMap<String, usize>>,
}

impl SlotPool {
    fn counts(&self) -> MutexGuard<'_, HashMap<String, usize>> {
        self.open
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }
}

/// RAII connection slot released automatically when the SSE stream task ends.
#[derive(Debug)]
pub(crate) struct Slot {
    pool: Arc<SlotPool>,
    key: String,
}

impl Drop for Slot {
    fn drop(&mut self) {
        let mut open = self.pool.counts();
        if let Some(n) = open.get_mut(&self.key) {
            *n = n.saturating_sub(1);
            if *n == 0 {
                open.remove(&self.key);
            }
        }
    }
}

/// Shared broadcast channel, graceful-shutdown flag, and bounded RAII connection slots.
#[derive(Debug)]
pub(crate) struct Hub<E> {
    tx: broadcast::Sender<E>,
    pool: Arc<SlotPool>,
    stopping: AtomicBool,
}

impl<E: Clone> Hub<E> {
    #[must_use]
    pub(crate) fn new(capacity: usize, max_open: usize, max_per_key: usize) -> Self {
        let (tx, _) = broadcast::channel(capacity);
        Self {
            tx,
            pool: Arc::new(SlotPool {
                max_open,
                max_per_key,
                open: Mutex::new(HashMap::new()),
            }),
            stopping: AtomicBool::new(false),
        }
    }

    pub(crate) fn send(&self, event: E) {
        let _ = self.tx.send(event);
    }

    /// Marks the hub as stopping and broadcasts `event` so every open stream terminates.
    pub(crate) fn stop(&self, event: E) {
        self.stopping.store(true, Ordering::SeqCst);
        let _ = self.tx.send(event);
    }

    #[must_use]
    pub(crate) fn is_stopping(&self) -> bool {
        self.stopping.load(Ordering::SeqCst)
    }

    #[must_use]
    pub(crate) fn subscribe(&self) -> broadcast::Receiver<E> {
        self.tx.subscribe()
    }

    /// Acquires one slot for `key` if both global and per-key limits have room.
    #[must_use]
    pub(crate) fn take_slot(&self, key: &str) -> Option<Slot> {
        let mut open = self.pool.counts();
        let total: usize = open.values().sum();
        let mine = open.get(key).copied().unwrap_or(0);
        if total >= self.pool.max_open || mine >= self.pool.max_per_key {
            return None;
        }
        open.insert(key.to_owned(), mine + 1);
        Some(Slot {
            pool: Arc::clone(&self.pool),
            key: key.to_owned(),
        })
    }

    #[cfg(test)]
    #[must_use]
    pub(crate) fn open_streams(&self) -> usize {
        self.pool.counts().values().sum()
    }
}

/// Spawns the SSE feed task and returns the configured `text/event-stream` response.
pub(crate) fn spawn_stream<E, OnEvent, OnKeepalive>(
    slot: Slot,
    initial: Option<Bytes>,
    mut events: broadcast::Receiver<E>,
    keepalive: Duration,
    mut on_event: OnEvent,
    mut on_keepalive: OnKeepalive,
) -> Response
where
    E: Clone + Send + 'static,
    OnEvent: FnMut(Result<E, broadcast::error::RecvError>) -> StreamAction + Send + 'static,
    OnKeepalive: FnMut() -> bool + Send + 'static,
{
    let (tx, rx) = mpsc::channel(4);
    tokio::spawn(async move {
        let _slot = slot;
        if let Some(frame) = initial
            && tx.send(frame).await.is_err()
        {
            return;
        }
        let start = tokio::time::Instant::now() + keepalive;
        let mut tick = tokio::time::interval_at(start, keepalive);
        loop {
            let frame = tokio::select! {
                () = tx.closed() => return,
                event = events.recv() => match on_event(event) {
                    StreamAction::Send(f) => f,
                    StreamAction::Skip => continue,
                    StreamAction::Close => return,
                },
                _ = tick.tick() => {
                    if !on_keepalive() {
                        return;
                    }
                    Bytes::from_static(KEEPALIVE_FRAME)
                }
            };
            if tx.send(frame).await.is_err() {
                return;
            }
        }
    });
    let mut res = Body::new(EventBody { rx }).into_response();
    let h = res.headers_mut();
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    h.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    // Proxies that buffer by default pass each line on at once.
    h.insert("x-accel-buffering", HeaderValue::from_static("no"));
    res.extensions_mut().insert(crate::compress::NoCompress);
    res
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
