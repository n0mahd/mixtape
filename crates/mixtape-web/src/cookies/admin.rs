//! The CLI's cookie routes, with a CLI token (`admin_api::Cli`):
//! - `GET /api/admin/cookies`: metadata only (domains, statuses, counts, machines' roles).
//! - `GET /api/admin/cookies/discovered`: non-sensitive, non-allowlisted browser domains seen
//!   read-only on sharing machines (domain names, machines, and browsers only).
//! - `POST /api/admin/cookies/revoke`: `{domain, name?, path?}`.
//! - `POST /api/admin/cookies/off`: cookie sync off, the vault emptied.
//!
//! A CLI token can stop cookie sync and take things away, never start it or widen it:
//! there is no keep, turn-on or revoke-all here. Those need the owner's passkey on the
//! hub's page.

use std::sync::Arc;

use axum::Json;
use axum::extract::State;
use axum::http::StatusCode;
use axum::response::{IntoResponse, Response};
use serde::{Deserialize, Serialize};
use serde_json::json;

use super::{CookieStore, CookieTarget, StoreError, pages};
use crate::AppState;
use crate::admin_api::Cli;

fn error(status: StatusCode, message: &str) -> Response {
    crate::change::json_error(status, message)
}

fn store_of(s: &AppState) -> Result<Arc<dyn CookieStore>, Box<Response>> {
    s.cookies
        .as_ref()
        .map(|h| Arc::clone(h) as Arc<dyn CookieStore>)
        .ok_or_else(|| {
            Box::new(error(
                StatusCode::NOT_FOUND,
                "This hub has no cookie store.",
            ))
        })
}

fn store_error(e: &StoreError) -> Response {
    match e {
        StoreError::Bad(m) => error(StatusCode::BAD_REQUEST, m),
        StoreError::Failed(m) => error(StatusCode::INTERNAL_SERVER_ERROR, m),
    }
}

#[derive(Serialize)]
struct DomainJson {
    domain: String,
    status: mixtape_core::cookies::Status,
    cookies: usize,
    names: Vec<String>,
    source: String,
    new: bool,
}

#[derive(Serialize)]
struct MachineJson {
    id: String,
    name: String,
    role: &'static str,
    consent_source: bool,
    consent_sink: bool,
}

/// `GET /api/admin/cookies`.
pub(crate) async fn list(State(s): State<AppState>, Cli { w, .. }: Cli) -> Response {
    let store = match store_of(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    let idx = match super::blocking(Arc::clone(&store), CookieStore::index).await {
        Ok(idx) => idx,
        Err(e) => return store_error(&e),
    };
    let v = pages::view(&idx, store.hub_host(), &w.clients.list(), "", "all", None);
    let domains: Vec<DomainJson> = v
        .rows
        .iter()
        .map(|r| DomainJson {
            domain: r.domain.clone(),
            status: r.status,
            cookies: r.count,
            names: idx.domains.get(&r.domain).map_or_else(Vec::new, |e| {
                e.cookies.iter().map(|c| c.key.name.clone()).collect()
            }),
            source: r.source.clone(),
            new: r.new,
        })
        .collect();
    let machines: Vec<MachineJson> = v
        .machines
        .iter()
        .map(|m| MachineJson {
            id: m.id.clone(),
            name: m.name.clone(),
            role: m.role,
            consent_source: m.consent_source,
            consent_sink: idx.machines.get(&m.id).is_some_and(|st| st.consent.sink),
        })
        .collect();
    Json(json!({
        "enabled": w.settings().cookies,
        "mode": idx.policy.mode,
        "policy_version": idx.policy.version,
        "domains_kept": v.domains_kept,
        "cookies_kept": v.cookies_kept,
        "revoked": v.revoked,
        "hub_host": store.hub_host(),
        "machines": machines,
        "domains": domains,
    }))
    .into_response()
}

#[derive(Serialize)]
struct DiscoveredJson {
    domain: String,
    machines: Vec<String>,
    browsers: Vec<String>,
}

/// `GET /api/admin/cookies/discovered`.
pub(crate) async fn discovered(State(s): State<AppState>, Cli { w, .. }: Cli) -> Response {
    let store = match store_of(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    if !w.settings().cookies {
        return Json(json!({
            "enabled": false,
            "domains": Vec::<DiscoveredJson>::new(),
        }))
        .into_response();
    }
    let idx = match super::blocking(Arc::clone(&store), CookieStore::index).await {
        Ok(idx) => idx,
        Err(e) => return store_error(&e),
    };
    let domains: Vec<DiscoveredJson> =
        pages::discovered_rows(&idx, store.hub_host(), &w.clients.list(), "")
            .into_iter()
            .map(|r| DiscoveredJson {
                domain: r.domain,
                machines: r.machines,
                browsers: r.browsers,
            })
            .collect();
    Json(json!({
        "enabled": true,
        "domains": domains,
    }))
    .into_response()
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct RevokeBody {
    domain: String,
    #[serde(default)]
    name: Option<String>,
    #[serde(default)]
    path: Option<String>,
}

/// `POST /api/admin/cookies/revoke`.
pub(crate) async fn revoke(
    State(s): State<AppState>,
    _cli: Cli,
    Json(b): Json<RevokeBody>,
) -> Response {
    let store = match store_of(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    let cookie = b.name.filter(|n| !n.is_empty()).map(|n| {
        CookieTarget::new(
            n,
            b.path
                .filter(|p| !p.is_empty())
                .unwrap_or_else(|| "/".to_owned()),
        )
    });
    let domain = b.domain;
    match super::blocking(store, move |st| st.revoke(&domain, cookie)).await {
        Ok(()) => Json(json!({ "revoked": true })).into_response(),
        Err(e) => store_error(&e),
    }
}

/// `POST /api/admin/cookies/off`.
pub(crate) async fn off(State(s): State<AppState>, Cli { w, .. }: Cli) -> Response {
    let store = match store_of(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    let mut settings = w.settings();
    settings.cookies = false;
    if let Err(e) = w.save_settings(settings) {
        tracing::warn!("settings not saved: {e}");
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Settings couldn't be saved.",
        );
    }
    match super::blocking(store, CookieStore::off).await {
        Ok(()) => {
            if let Err(e) = w.clients.clear_cookie_domains_discovered() {
                tracing::warn!("discovered cookie domains not cleared: {e}");
            }
            s.ui_events.bump();
            tracing::warn!("cookie sync turned off from the CLI; the vault was emptied");
            Json(json!({ "enabled": false })).into_response()
        }
        Err(e) => store_error(&e),
    }
}
