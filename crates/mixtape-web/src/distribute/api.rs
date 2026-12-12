//! Machine client API (`/api/pair`, `/api/release`, `/api/report`) and admin CLI
//! machines/pairing API (`/api/admin/machines*`, `/api/admin/pair-code`).

use axum::Json;
use axum::extract::{Path, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use mixtape_core::distribution::{
    AddMachineRequest, ClientSummary, MachineSummary, MachinesListResponse, PairCodeResponse,
    PairRequest, PairResponse, RemoveMachineResponse, Report,
};
use serde::Deserialize;

use super::pair::issue_pairing_code;
use crate::edit::{forbidden, writer};
use crate::install::{PAIRING_TTL, install_command};
use crate::{AppError, AppState, release};

// ---------------------------------------------------------------- admin CLI API

pub(crate) async fn api_admin_machines(
    State(s): State<AppState>,
    cli: crate::admin_api::Cli,
) -> Result<Response, AppError> {
    let w = cli.w.as_ref();
    let clients = w.clients.list();
    let latest_release = w.releases.numbers().last().copied();
    let mut names: Vec<String> = s
        .known_machines()
        .into_iter()
        .filter(|n| !n.eq_ignore_ascii_case(&s.hub))
        .collect();
    for c in &clients {
        if !c.machine.eq_ignore_ascii_case(&s.hub)
            && !names.iter().any(|n| n.eq_ignore_ascii_case(&c.machine))
        {
            names.push(c.machine.clone());
        }
    }
    let to_summary = |machine: &str, hub: bool| MachineSummary {
        name: machine.to_owned(),
        hub,
        clients: clients
            .iter()
            .filter(|c| c.machine.eq_ignore_ascii_case(machine))
            .map(|c| ClientSummary {
                id: c.id.clone(),
                user: c.user.clone(),
                paired: c.paired,
                last_seen: c.last_seen,
                release: c.report.as_ref().and_then(|r| r.release),
                problems: c
                    .report
                    .as_ref()
                    .map_or_else(Vec::new, |r| r.problems.clone()),
            })
            .collect(),
    };
    let mut machines = vec![to_summary(&s.hub, true)];
    machines.extend(names.iter().map(|n| to_summary(n, false)));
    Ok(Json(MachinesListResponse {
        hub: s.hub.to_string(),
        origin: w.origin().to_owned(),
        latest_release,
        machines,
    })
    .into_response())
}

pub(crate) async fn api_admin_pair_code(
    State(s): State<AppState>,
    cli: crate::admin_api::Cli,
) -> Result<Response, AppError> {
    let w = cli.w.as_ref();
    let code = issue_pairing_code(w)?;
    let origin = w.origin().to_owned();
    let command = if crate::has_builds(&s) {
        install_command(&origin, &code)
    } else {
        format!("mxtp pair {origin} {code}")
    };
    Ok(Json(PairCodeResponse {
        origin,
        code,
        command,
        ttl_seconds: PAIRING_TTL.as_secs(),
    })
    .into_response())
}

pub(crate) async fn api_admin_add_machine(
    State(s): State<AppState>,
    cli: crate::admin_api::Cli,
    Json(req): Json<AddMachineRequest>,
) -> Result<Response, AppError> {
    let w = cli.w.as_ref();
    let trimmed = req.name.trim();
    if trimmed.eq_ignore_ascii_case(&s.hub) {
        return Err(AppError::Bad(format!("{trimmed} is already this hub.")));
    }
    let name = w.machines.add(trimmed).map_err(AppError::Bad)?;
    s.ui_events.bump();
    Ok((StatusCode::CREATED, Json(AddMachineRequest { name })).into_response())
}

pub(crate) async fn api_admin_remove_machine(
    State(s): State<AppState>,
    cli: crate::admin_api::Cli,
    Path(target): Path<String>,
) -> Result<Response, AppError> {
    let w = cli.w.as_ref();
    let target = target.trim();
    if target.is_empty() {
        return Err(AppError::Bad("Give a machine name or client id.".into()));
    }
    if w.clients.list().iter().any(|c| c.id == target) {
        w.clients.remove(target).map_err(AppError::Bad)?;
        crate::gateway::forget_unpaired(&s);
        crate::board::forget_unpaired(&s);
        s.ui_events.bump();
        return Ok(Json(RemoveMachineResponse {
            removed_machine: false,
            removed_clients: 1,
        })
        .into_response());
    }
    if target.eq_ignore_ascii_case(&s.hub) {
        return Err(AppError::Bad(format!(
            "{target} is this hub; unpair a specific client id if needed."
        )));
    }
    let removed_machine = w.machines.remove(target).map_err(AppError::Bad)?;
    let removed_clients = w.clients.remove_machine(target).map_err(AppError::Bad)?;
    crate::gateway::forget_unpaired(&s);
    crate::board::forget_unpaired(&s);
    if !removed_machine && removed_clients == 0 {
        return Ok((
            StatusCode::NOT_FOUND,
            format!("No machine or paired client named \"{target}\".\n"),
        )
            .into_response());
    }
    s.ui_events.bump();
    Ok(Json(RemoveMachineResponse {
        removed_machine,
        removed_clients,
    })
    .into_response())
}

// ---------------------------------------------------------------- client API

pub(crate) async fn api_pair(
    State(s): State<AppState>,
    Json(req): Json<PairRequest>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    // Refuse a wrong address before the code is spent, so the owner can simply retry.
    if !req.hub.is_empty() && req.hub.trim_end_matches('/') != w.origin() {
        return Err(AppError::Bad(format!(
            "This hub's address is {}; pair using that.",
            w.origin()
        )));
    }
    match mixtape_signer::setup::redeem_pairing(&w.state_dir, &req.code)
        .map_err(|e| AppError::Bad(e.to_string()))?
    {
        mixtape_signer::setup::Pairing::Paired => {}
        mixtape_signer::setup::Pairing::Wrong => {
            tracing::warn!("a wrong pairing code was tried");
            return Ok(forbidden(
                "That pairing code is wrong, has expired or was already used. Make a new one on the hub's Machines page.\n",
            ));
        }
        mixtape_signer::setup::Pairing::TooMany => {
            tracing::warn!("pairing refused: too many wrong codes in the last minute");
            return Ok((
                StatusCode::TOO_MANY_REQUESTS,
                "Too many wrong codes. Wait a minute and try again.\n",
            )
                .into_response());
        }
    }
    let paired = w
        .clients
        .pair(&req.machine, &req.user, req.replaces.as_deref())
        .map_err(AppError::Bad)?;
    tracing::warn!("paired {} ({})", paired.machine, req.user);
    crate::gateway::forget_unpaired(&s);
    s.ui_events.bump();
    Ok(Json(PairResponse {
        client_id: paired.id,
        token: paired.token,
        hub: w.origin().to_owned(),
        owner_keys: w.signer.owner_keys(),
        machine: Some(paired.machine),
        latest_release: w.releases.latest().map(|r| r.number),
    })
    .into_response())
}

#[derive(Deserialize)]
pub(crate) struct ReleaseQuery {
    /// The update the machine last applied, or `none`. Older mxtp leave it out.
    #[serde(default)]
    applied: Option<String>,
}

/// The newest update's number, so mxtp that was handed an older owner-signed one to
/// start from knows to ask again at once.
pub(crate) const LATEST_HEADER: &str = "x-mixtape-latest";
/// What the hub holds for this client's gateway token (`sha256:<hex>`, `revoked` or
/// `none`), so mxtp can replace a token the hub no longer knows. Never the token.
pub(crate) const GATEWAY_HEADER: &str = "x-mixtape-gateway";

/// `GET /api/release`: the update for this machine (see [`release::Store::for_machine`]),
/// with the newest number and the gateway token's state in headers.
pub(crate) async fn api_release(
    State(s): State<AppState>,
    headers: HeaderMap,
    axum::extract::Query(q): axum::extract::Query<ReleaseQuery>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    let Some(client) = w.clients.authenticate(&headers) else {
        return Ok((StatusCode::UNAUTHORIZED, "Unknown client token.\n").into_response());
    };
    let _ = w
        .clients
        .record(&client.id, None, &crate::clients::Build::of(&headers));
    let applied = release::Applied::parse(q.applied.as_deref());
    let mut resp = match w.releases.for_machine(applied) {
        Some(r) => Json(r).into_response(),
        None => StatusCode::NO_CONTENT.into_response(),
    };
    let answer = resp.headers_mut();
    if let Some(latest) = w.releases.latest() {
        answer.insert(LATEST_HEADER, latest.number.into());
    }
    if let Some(held) = s.gateway.as_ref().and_then(|gw| gw.tokens.held(&client.id))
        && let Ok(value) = held.header().parse()
    {
        answer.insert(GATEWAY_HEADER, value);
    }
    Ok(resp)
}

pub(crate) async fn api_report(
    State(s): State<AppState>,
    headers: HeaderMap,
    Json(mut report): Json<Report>,
) -> Result<Response, AppError> {
    let w = writer(&s)?;
    let Some(client) = w.clients.authenticate(&headers) else {
        return Ok((StatusCode::UNAUTHORIZED, "Unknown client token.\n").into_response());
    };
    if !w.settings().cookies {
        report.cookie_domains_discovered.clear();
    } else if let Some(store) = &s.cookies {
        let hub_host = mixtape_core::cookies::port::CookieStore::hub_host(store.as_ref());
        let Ok(index) = mixtape_core::cookies::port::CookieStore::index(store.as_ref()) else {
            report.cookie_domains_discovered.clear();
            let news = w
                .clients
                .record_news(
                    &client.id,
                    Some(report),
                    &crate::clients::Build::of(&headers),
                )
                .map_err(AppError::Bad)?;
            if news {
                s.ui_events.bump();
            }
            return Ok(StatusCode::NO_CONTENT.into_response());
        };
        let revoked_rules: Vec<String> = index
            .policy
            .rules
            .iter()
            .filter(|r| r.verdict == mixtape_core::cookies::Verdict::Revoke)
            .map(|r| r.pattern.clone())
            .collect();
        let is_blocked = |raw: &str| {
            let trimmed = raw.trim();
            let normalized = mixtape_core::cookies::normalize_domain(trimmed)
                .unwrap_or_else(|_| trimmed.to_ascii_lowercase());
            (!hub_host.is_empty()
                && (mixtape_core::cookies::rule_matches(hub_host, &normalized)
                    || mixtape_core::cookies::rule_matches(hub_host, trimmed)))
                || revoked_rules.iter().any(|p| {
                    mixtape_core::cookies::rule_matches(p, &normalized)
                        || mixtape_core::cookies::rule_matches(p, trimmed)
                })
        };
        report
            .cookie_domains_discovered
            .retain(|d| !is_blocked(&d.domain));
        report.cookie_domains_discovered =
            mixtape_core::distribution::sanitize_discovered_cookie_domains(std::mem::take(
                &mut report.cookie_domains_discovered,
            ));
        report
            .cookie_domains_discovered
            .retain(|d| !is_blocked(&d.domain));
    } else {
        report.cookie_domains_discovered.clear();
    }
    let news = w
        .clients
        .record_news(
            &client.id,
            Some(report),
            &crate::clients::Build::of(&headers),
        )
        .map_err(AppError::Bad)?;
    if news {
        s.ui_events.bump();
    }
    Ok(StatusCode::NO_CONTENT.into_response())
}
