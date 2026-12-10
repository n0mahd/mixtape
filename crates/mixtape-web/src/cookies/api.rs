//! The machines' cookie routes, each with the machine's client token
//! (`Authorization: Bearer`, as `/api/report`):
//! - `GET /api/cookies/policy[?v=<version>]`: the policy, the machine's role and the hard
//!   blocks; `304` when `v` is already the current version.
//! - `POST /api/cookies/sync`: a source's push and a sink's pull in one (`wire`). Its body
//!   is capped at [`mixtape_core::cookies::MAX_BODY`]; its answer is never compressed or
//!   stored. With cookie sync off it still answers, `enabled: false` with "remove
//!   everything you injected", so a sink wipes what it holds.

use std::sync::Arc;

use axum::Json;
use axum::body::{Body, Bytes};
use axum::extract::{Query, State};
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use serde::Deserialize;

use super::wire::{SyncRequest, Wiped};
use super::{CookieHub, CookieStore, StoreError};
use crate::AppState;
use crate::edit::Writer;

fn refused(status: StatusCode, msg: &'static str) -> Response {
    (status, msg).into_response()
}

/// The writer, the cookie store and the paired client a request is from.
fn machine(
    s: &AppState,
    headers: &HeaderMap,
) -> Result<(Arc<Writer>, Arc<CookieHub>, crate::clients::Client), Box<Response>> {
    let (Some(w), Some(hub)) = (s.writer.as_ref(), s.cookies.as_ref()) else {
        return Err(Box::new(refused(
            StatusCode::NOT_FOUND,
            "Not in the mixtape.\n",
        )));
    };
    let Some(client) = w.clients.authenticate(headers) else {
        return Err(Box::new(refused(
            StatusCode::UNAUTHORIZED,
            "Unknown client token.\n",
        )));
    };
    Ok((Arc::clone(w), Arc::clone(hub), client))
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct PolicyQuery {
    #[serde(default)]
    v: Option<u64>,
}

/// `GET /api/cookies/policy`.
pub(crate) async fn policy(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<PolicyQuery>,
) -> Response {
    let (w, hub, client) = match machine(&s, &headers) {
        Ok(m) => m,
        Err(r) => return *r,
    };
    let store: Arc<dyn CookieStore> = hub;
    let id = client.id;
    let enabled = w.settings().cookies;
    let answer = match super::blocking(store, move |st| st.policy_answer(&id, enabled)).await {
        Ok(a) => a,
        Err(e) => {
            tracing::warn!("cookie policy read failed: {}", e.message());
            return refused(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n");
        }
    };
    if q.v == Some(answer.policy.version) {
        return StatusCode::NOT_MODIFIED.into_response();
    }
    Json(answer).into_response()
}

/// `POST /api/cookies/sync`.
pub(crate) async fn sync(State(s): State<AppState>, headers: HeaderMap, body: Bytes) -> Response {
    let (w, hub, client) = match machine(&s, &headers) {
        Ok(m) => m,
        Err(r) => return *r,
    };
    // The body is read past, never echoed: a refusal names no value.
    let Ok(mut req) = serde_json::from_slice::<SyncRequest>(&body) else {
        return refused(
            StatusCode::BAD_REQUEST,
            "That isn't a cookie sync request.\n",
        );
    };
    drop(body);
    if req.protocol != mixtape_core::cookies::PROTOCOL {
        return refused(
            StatusCode::BAD_REQUEST,
            "This hub speaks cookie protocol 1. Update mxtp or the hub.\n",
        );
    }
    let _ = w
        .clients
        .record(&client.id, None, &crate::clients::Build::of(&headers));
    let enabled = w.settings().cookies;
    let id = client.id.clone();
    let hub2 = Arc::clone(&hub);
    let result = hub
        .run_with_notify(move |idx, cx| {
            let (pushed, persist) = if enabled {
                super::store::push(idx, cx, &id, &mut req)?
            } else {
                (super::store::Pushed::default(), false)
            };
            let notify = pushed.changed;
            let policy = hub2.policy_answer_for(idx, &id, enabled);
            let answer = super::store::answer(idx, cx, &id, &req, policy, pushed);
            Ok((answer.to_json(), persist, notify))
        })
        .await;
    let json = match result {
        Ok(Some(json)) => json,
        Ok(None) => return refused(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n"),
        Err(StoreError::Bad(m)) => {
            return (StatusCode::BAD_REQUEST, format!("{m}\n")).into_response();
        }
        Err(e) => {
            tracing::warn!(
                "cookie sync from {} failed: {}",
                client.machine,
                e.message()
            );
            return refused(StatusCode::INTERNAL_SERVER_ERROR, "Something went wrong.\n");
        }
    };
    let mut res = Response::new(Body::from(Bytes::from_owner(Wiped(json))));
    let h = res.headers_mut();
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    h.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    res.extensions_mut().insert(crate::compress::NoCompress);
    res
}
