//! Hub UI and admin routes for the upgraded MCP gateway features:
//! - Passkey-backed human tool approvals (`/mcp/approve/{id}`)
//! - Server health probes, Tools Explorer, and owner Try Tool playground (`/mcp/{name}/tools`, `/probe`, `/try`)
//! - Hub-managed `OAuth2` sign-in & callback (`/mcp/{name}/oauth/start`, `/callback`)
//! - Short-lived browser connection links (`/mcp/connect/{id}`)
//! - Filterable gateway activity log (`/mcp/activity`, `/api/admin/mcp/activity`)

use askama::Template;
use axum::extract::{Path, Query, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{Html, IntoResponse, Redirect, Response};
use axum::{Form, Json};
use mixtape_core::catalog::mcp_gateway::GatewayKind;
use mixtape_gateway::approval::{ApprovalState, PendingApproval};
use mixtape_gateway::catalog::{HealthStatus, ToolInfo};
use mixtape_gateway::log::{LogFilter, Verdict};
use mixtape_gateway::oauth::{
    ConnectKind, OAuthManager, PendingOAuth, build_authorize_url, discover_oauth, exchange_code,
    register_dynamic_client, save_bundle,
};
use mixtape_keystore::Secret;
use serde::Deserialize;
use serde_json::{Value, json};

use crate::admin_api::Cli;
use crate::change::Owner;
use crate::views::Page;
use crate::{AppError, AppState};

// ---------------------------------------------------------------- Approvals

#[derive(Template)]
#[template(path = "mcp_approve.html")]
struct ApprovePage {
    page: Page,
    req: Option<ApproveView>,
    flash: String,
    error: String,
}

struct ApproveView {
    id: String,
    call_ref: String,
    machine: String,
    server: String,
    tool: String,
    arguments_pretty: String,
    state_label: &'static str,
    pending: bool,
    expires: String,
}

impl ApproveView {
    fn from_req(r: PendingApproval) -> Self {
        Self {
            id: r.id,
            call_ref: r.call_ref,
            machine: r.machine,
            server: r.server,
            tool: r.tool,
            arguments_pretty: serde_json::to_string_pretty(&r.arguments).unwrap_or_default(),
            state_label: r.state.label(),
            pending: r.state == ApprovalState::Pending,
            expires: crate::edit::when(r.expires_at),
        }
    }
}

#[derive(Deserialize)]
pub(crate) struct DecideForm {
    #[serde(default)]
    csrf: String,
    decision: String,
}

crate::change::csrf_field!(DecideForm);

/// `GET /mcp/approve/{id}`
pub(crate) async fn approve_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
) -> Result<Response, AppError> {
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    let frame = s.frame().await?;
    let page = s.page_frame(&headers, "/mcp", "Review tool request", &frame);
    let req = gw.approvals.get(&id).map(ApproveView::from_req);
    let error = if req.is_none() {
        "That approval request wasn't found or has expired.".to_owned()
    } else {
        String::new()
    };
    let html = ApprovePage {
        page,
        req,
        flash: String::new(),
        error,
    }
    .render()?;
    Ok(Html(html).into_response())
}

/// `POST /mcp/approve/{id}`
pub(crate) async fn approve_decide(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    Owner { body: Form(f), .. }: Owner<Form<DecideForm>>,
) -> Result<Response, AppError> {
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    let approve = f.decision == "approve";
    let frame = s.frame().await?;
    let page = s.page_frame(&headers, "/mcp", "Review tool request", &frame);
    let (req, flash, error) = match gw.approvals.decide(&id, approve) {
        Ok(item) => {
            let verdict = if approve {
                Verdict::Approved
            } else {
                Verdict::Declined
            };
            gw.log.record(mixtape_gateway::log::Entry {
                at: mixtape_gateway::tokens::now(),
                machine: item.machine.clone(),
                server: item.server.clone(),
                tool: item.tool.clone(),
                allowed: approve,
                reason: if approve {
                    "approved by owner".to_owned()
                } else {
                    "declined by owner".to_owned()
                },
                times: 1,
                call_ref: item.call_ref.clone(),
                verdict: Some(verdict),
                duration_ms: None,
                http_status: None,
            });
            let msg = if approve {
                "Approved. Return to your agent so it can resume this tool call.".to_owned()
            } else {
                "Declined. The agent will not be allowed to run this tool call.".to_owned()
            };
            s.ui_events.bump();
            (Some(ApproveView::from_req(item)), msg, String::new())
        }
        Err(why) => (
            gw.approvals.get(&id).map(ApproveView::from_req),
            String::new(),
            why.to_owned(),
        ),
    };
    let html = ApprovePage {
        page,
        req,
        flash,
        error,
    }
    .render()?;
    Ok(Html(html).into_response())
}

// ---------------------------------------------------------------- Tools Explorer & Try Tool

#[derive(Template)]
#[template(path = "mcp_tools.html")]
struct ToolsPage {
    page: Page,
    server: String,
    kind: &'static str,
    is_oauth: bool,
    oauth_connected: bool,
    health_class: &'static str,
    health_label: &'static str,
    health_error: String,
    checked_when: String,
    tools: Vec<ToolRowView>,
    try_tool: String,
    try_input: String,
    try_output: String,
    try_error: String,
}

struct ToolRowView {
    name: String,
    description: String,
    effect_label: &'static str,
    requires_approval: bool,
    params: String,
    sample_json: String,
    schema_pretty: String,
}

impl ToolRowView {
    fn from_info(t: ToolInfo, requires_approval: bool) -> Self {
        let params = t.param_names().join(", ");
        let mut sample = serde_json::Map::new();
        if let Some(props) = t.input_schema.get("properties").and_then(Value::as_object) {
            for (k, v) in props {
                let default_val = match v.get("type").and_then(Value::as_str) {
                    Some("integer" | "number") => json!(0),
                    Some("boolean") => json!(false),
                    Some("array") => json!([]),
                    Some("object") => json!({}),
                    _ => json!(""),
                };
                sample.insert(k.clone(), default_val);
            }
        }
        Self {
            name: t.name,
            description: t.description,
            effect_label: t.effect.label(),
            requires_approval,
            params,
            sample_json: serde_json::to_string_pretty(&Value::Object(sample))
                .unwrap_or_else(|_| "{}".to_owned()),
            schema_pretty: serde_json::to_string_pretty(&t.input_schema).unwrap_or_default(),
        }
    }
}

fn health_css(status: HealthStatus) -> &'static str {
    match status {
        HealthStatus::Healthy => "ok",
        HealthStatus::AuthFailed
        | HealthStatus::MissingKey
        | HealthStatus::OAuthNeeded
        | HealthStatus::Unreachable => "warn",
        HealthStatus::Unknown => "quiet",
    }
}

async fn render_tools_page(
    s: &AppState,
    headers: &HeaderMap,
    name: &str,
    try_tool: String,
    try_input: String,
    try_output: String,
    try_error: String,
) -> Result<Response, AppError> {
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    let servers = gw.servers();
    let Some(sv) = servers.get(name).cloned() else {
        return Err(AppError::NotFound);
    };
    let kind = match &sv.kind {
        GatewayKind::Hub { .. } => "Hub",
        GatewayKind::Remote { .. } => "Remote",
    };
    let oauth_connected = match &sv.kind {
        GatewayKind::Remote {
            oauth: Some(spec), ..
        } => gw
            .keystore()
            .names()
            .is_ok_and(|list| list.iter().any(|n| n == &spec.token_key)),
        _ => false,
    };
    let cached = gw.catalog.snapshot(name).unwrap_or_default();
    let tools: Vec<ToolRowView> = cached
        .tools
        .into_iter()
        .map(|t| {
            let req = sv.requires_approval(&t.name, t.effect.is_destructive());
            ToolRowView::from_info(t, req)
        })
        .collect();
    let checked_when = if cached.health.checked_at > 0 {
        crate::edit::when(cached.health.checked_at)
    } else {
        "Never checked".to_owned()
    };
    let frame = s.frame().await?;
    let page = s.page_frame(headers, "/mcp", format!("{name} tools"), &frame);
    let html = ToolsPage {
        page,
        server: name.to_owned(),
        kind,
        is_oauth: sv.is_oauth(),
        oauth_connected,
        health_class: health_css(cached.health.status),
        health_label: cached.health.status.label(),
        health_error: cached.health.error.unwrap_or_default(),
        checked_when,
        tools,
        try_tool,
        try_input,
        try_output,
        try_error,
    }
    .render()?;
    Ok(Html(html).into_response())
}

/// `GET /mcp/{name}/tools`
pub(crate) async fn tools_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
) -> Result<Response, AppError> {
    render_tools_page(
        &s,
        &headers,
        &name,
        String::new(),
        "{}".to_owned(),
        String::new(),
        String::new(),
    )
    .await
}

#[derive(Deserialize)]
pub(crate) struct CsrfOnly {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    back: String,
}

crate::change::csrf_field!(CsrfOnly);

/// `POST /mcp/{name}/probe`
pub(crate) async fn probe_server(
    State(s): State<AppState>,
    Path(name): Path<String>,
    Owner { body: Form(f), .. }: Owner<Form<CsrfOnly>>,
) -> Result<Response, AppError> {
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    let _ = gw.probe_server(&name).await;
    if f.back == "mcp" {
        Ok(Redirect::to(&format!("/mcp#server-{name}")).into_response())
    } else {
        Ok(Redirect::to(&format!("/mcp/{name}/tools")).into_response())
    }
}

#[derive(Deserialize)]
pub(crate) struct TryToolForm {
    #[serde(default)]
    csrf: String,
    tool: String,
    #[serde(default)]
    arguments: String,
}

crate::change::csrf_field!(TryToolForm);

/// `POST /mcp/{name}/try`
pub(crate) async fn try_tool(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<TryToolForm>>,
) -> Result<Response, AppError> {
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    let raw_input = if f.arguments.trim().is_empty() {
        "{}".to_owned()
    } else {
        f.arguments.clone()
    };
    let args: Value = match serde_json::from_str::<Value>(&raw_input) {
        Ok(v) if v.is_object() => v,
        _ => {
            return render_tools_page(
                &s,
                &headers,
                &name,
                f.tool,
                raw_input,
                String::new(),
                "Arguments must be a JSON object (for example, {\"query\": \"test\"}).".to_owned(),
            )
            .await;
        }
    };
    match gw
        .invoke_tool_for_machine("hub-owner", &name, f.tool.trim(), args, w.origin(), true)
        .await
    {
        Ok(val) => {
            let pretty = serde_json::to_string_pretty(&val).unwrap_or_default();
            render_tools_page(
                &s,
                &headers,
                &name,
                f.tool,
                raw_input,
                pretty,
                String::new(),
            )
            .await
        }
        Err(err) => {
            render_tools_page(&s, &headers, &name, f.tool, raw_input, String::new(), err).await
        }
    }
}

// ---------------------------------------------------------------- Hub-Managed OAuth2

/// `POST /mcp/{name}/oauth/start`
pub(crate) async fn oauth_start(
    State(s): State<AppState>,
    Path(name): Path<String>,
    Owner { w, .. }: Owner<Form<CsrfOnly>>,
) -> Result<Response, AppError> {
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    let servers = gw.servers();
    let Some(sv) = servers.get(&name).cloned() else {
        return Err(AppError::NotFound);
    };
    let GatewayKind::Remote {
        url,
        oauth: Some(spec),
        ..
    } = &sv.kind
    else {
        return Err(AppError::Bad(
            "This server isn't configured with auth = \"oauth2\".".to_owned(),
        ));
    };
    let discovered = discover_oauth(gw.http_client(), url, spec)
        .await
        .map_err(AppError::Bad)?;
    let redirect_uri = format!(
        "{}/mcp/{name}/oauth/callback",
        w.origin().trim_end_matches('/')
    );
    let client_id = if let Some(cid) = &spec.client_id {
        cid.clone()
    } else if let Some(reg) = &discovered.registration_url {
        register_dynamic_client(gw.http_client(), reg, &redirect_uri)
            .await
            .map_err(AppError::Bad)?
    } else {
        return Err(AppError::Bad(
            "Server does not advertise dynamic client registration; open Edit on this server to set its OAuth Client ID.".to_owned(),
        ));
    };
    let (verifier, challenge) = OAuthManager::pkce_pair();
    let state = OAuthManager::new_state();
    let auth_url = build_authorize_url(
        &discovered.authorize_url,
        &client_id,
        &redirect_uri,
        &state,
        &challenge,
        &discovered.scopes,
    );
    gw.oauth.save_pending(PendingOAuth {
        state,
        server: name.clone(),
        token_key: spec.token_key.clone(),
        verifier,
        token_url: discovered.token_url,
        client_id,
        client_secret_key: spec.client_secret_key.clone(),
        redirect_uri,
        expires_at: mixtape_gateway::tokens::now() + mixtape_gateway::oauth::OAUTH_STATE_TTL_SECS,
    });
    Ok(Redirect::to(&auth_url).into_response())
}

#[derive(Deserialize)]
pub(crate) struct OAuthCallbackQuery {
    code: Option<String>,
    state: Option<String>,
    error: Option<String>,
}

/// `GET /mcp/{name}/oauth/callback`
pub(crate) async fn oauth_callback(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Query(q): Query<OAuthCallbackQuery>,
) -> Result<Response, AppError> {
    let (Some(w), Some(gw)) = (&s.writer, &s.gateway) else {
        return Err(AppError::NotFound);
    };
    if w.session_id(&headers).is_none() {
        return Ok(Redirect::to(&format!("/signin?next=/mcp/{name}/tools")).into_response());
    }
    if let Some(err) = q.error {
        return Err(AppError::Bad(format!(
            "OAuth sign-in was cancelled or refused ({err})."
        )));
    }
    let (Some(code), Some(state)) = (q.code, q.state) else {
        return Err(AppError::Bad(
            "OAuth callback is missing code or state.".to_owned(),
        ));
    };
    let Some(pending) = gw.oauth.take_pending(&state) else {
        return Err(AppError::Bad(
            "OAuth state expired or was already used. Start again.".to_owned(),
        ));
    };
    if pending.server != name {
        return Err(AppError::Bad(
            "OAuth state doesn't match this server.".to_owned(),
        ));
    }
    let bundle = exchange_code(gw.http_client(), gw.keystore(), &pending, &code)
        .await
        .map_err(AppError::Bad)?;
    save_bundle(gw.keystore(), &pending.token_key, &bundle)
        .await
        .map_err(|e| AppError::Bad(e.to_owned()))?;
    s.ui_events.bump();
    let _ = gw.probe_server(&name).await;
    Ok(Redirect::to(&format!("/mcp/{name}/tools")).into_response())
}

// ---------------------------------------------------------------- Browser Connection Links

#[derive(Template)]
#[template(path = "mcp_connect.html")]
struct ConnectPage {
    page: Page,
    link_id: String,
    requested_by: String,
    note: String,
    secret_name: String,
    oauth_server: String,
    used: bool,
    flash: String,
    error: String,
}

/// `GET /mcp/connect/{id}`
pub(crate) async fn connect_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
) -> Result<Response, AppError> {
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    let frame = s.frame().await?;
    let page = s.page_frame(&headers, "/mcp", "Connect credential", &frame);
    let Some(link) = gw.oauth.get_connect_link(&id) else {
        let html = ConnectPage {
            page,
            link_id: id,
            requested_by: String::new(),
            note: String::new(),
            secret_name: String::new(),
            oauth_server: String::new(),
            used: true,
            flash: String::new(),
            error: "That connection link wasn't found or has expired.".to_owned(),
        }
        .render()?;
        return Ok(Html(html).into_response());
    };
    let (secret_name, oauth_server) = match link.kind {
        ConnectKind::Secret { key_name } => (key_name, String::new()),
        ConnectKind::OAuth { server } => (String::new(), server),
    };
    let html = ConnectPage {
        page,
        link_id: link.id,
        requested_by: link.requested_by,
        note: link.note,
        secret_name,
        oauth_server,
        used: link.used,
        flash: String::new(),
        error: String::new(),
    }
    .render()?;
    Ok(Html(html).into_response())
}

#[derive(Deserialize)]
pub(crate) struct ConnectSecretForm {
    #[serde(default)]
    csrf: String,
    value: String,
}

crate::change::csrf_field!(ConnectSecretForm);

/// `POST /mcp/connect/{id}` — saves a secret via a one-time agent browser connection link.
pub(crate) async fn connect_save(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    Owner { body: Form(f), .. }: Owner<Form<ConnectSecretForm>>,
) -> Result<Response, AppError> {
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    let Some(link) = gw.oauth.get_connect_link(&id) else {
        return Err(AppError::Bad(
            "That connection link wasn't found or has expired.".to_owned(),
        ));
    };
    if link.used {
        return Err(AppError::Bad(
            "That connection link was already used.".to_owned(),
        ));
    }
    let ConnectKind::Secret { key_name } = link.kind else {
        return Err(AppError::Bad(
            "This link is for OAuth sign-in, not a secret value.".to_owned(),
        ));
    };
    let value = Secret::new(f.value);
    let ks = gw.keystore().clone();
    let kname = key_name.clone();
    tokio::task::spawn_blocking(move || ks.set(&kname, &value))
        .await
        .map_err(|_| AppError::Bad("Failed to save secret.".to_owned()))?
        .map_err(|e| AppError::Bad(e.to_string()))?;
    gw.key_changed(&key_name);
    gw.oauth.mark_connect_link_used(&id);
    s.ui_events.bump();

    let frame = s.frame().await?;
    let page = s.page_frame(&headers, "/mcp", "Connect credential", &frame);
    let html = ConnectPage {
        page,
        link_id: id,
        requested_by: link.requested_by,
        note: link.note,
        secret_name: key_name,
        oauth_server: String::new(),
        used: true,
        flash: "Saved to the hub keystore. You can close this tab and go back to your agent."
            .to_owned(),
        error: String::new(),
    }
    .render()?;
    Ok(Html(html).into_response())
}

// ---------------------------------------------------------------- Filterable Activity Log

#[derive(Deserialize, Default)]
pub(crate) struct ActivityQuery {
    #[serde(default)]
    q: String,
    #[serde(default)]
    server: String,
    #[serde(default)]
    machine: String,
    #[serde(default)]
    verdict: String,
}

#[derive(Template)]
#[template(path = "mcp_activity.html")]
struct ActivityPage {
    page: Page,
    q: String,
    server: String,
    machine: String,
    verdict: String,
    servers: Vec<String>,
    machines: Vec<String>,
    rows: Vec<ActivityRow>,
    pending_count: usize,
}

impl ActivityPage {
    fn has_filters(&self) -> bool {
        !self.q.trim().is_empty()
            || !self.server.trim().is_empty()
            || !self.machine.trim().is_empty()
            || !self.verdict.trim().is_empty()
    }
}

struct ActivityRow {
    when: String,
    call_ref: String,
    machine: String,
    server: String,
    tool: String,
    verdict_label: &'static str,
    verdict_class: &'static str,
    duration: String,
    reason: String,
}

const fn verdict_class(v: Verdict) -> &'static str {
    match v {
        Verdict::Allowed | Verdict::Approved => "badge-ok",
        Verdict::ApprovalPending => "badge-warn",
        Verdict::Denied | Verdict::Declined | Verdict::Error => "badge-problem",
    }
}

/// `GET /mcp/activity`
pub(crate) async fn activity_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ActivityQuery>,
) -> Result<Response, AppError> {
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    let all = gw.log.recent(mixtape_gateway::log::KEEP);
    let mut servers: Vec<String> = all
        .iter()
        .map(|e| e.server.clone())
        .filter(|s| !s.is_empty())
        .collect();
    servers.sort();
    servers.dedup();
    let mut machines: Vec<String> = all
        .iter()
        .map(|e| e.machine.clone())
        .filter(|s| !s.is_empty())
        .collect();
    machines.sort();
    machines.dedup();

    let filter = LogFilter {
        q: (!q.q.trim().is_empty()).then(|| q.q.clone()),
        server: (!q.server.trim().is_empty()).then(|| q.server.clone()),
        machine: (!q.machine.trim().is_empty()).then(|| q.machine.clone()),
        verdict: Verdict::from_slug(q.verdict.trim()),
        limit: mixtape_gateway::log::KEEP,
    };
    let rows: Vec<ActivityRow> = gw
        .log
        .query(&filter)
        .into_iter()
        .map(|e| {
            let v = e.effective_verdict();
            ActivityRow {
                when: crate::edit::when(e.at),
                call_ref: e.call_ref,
                machine: e.machine,
                server: e.server,
                tool: if e.tool.is_empty() {
                    "—".to_owned()
                } else {
                    e.tool
                },
                verdict_label: v.label(),
                verdict_class: verdict_class(v),
                duration: e
                    .duration_ms
                    .map_or_else(|| "—".to_owned(), |ms| format!("{ms} ms")),
                reason: if e.times > 1 {
                    format!("{} (×{})", e.reason, e.times)
                } else {
                    e.reason
                },
            }
        })
        .collect();

    let frame = s.frame().await?;
    let page = s.page_frame(&headers, "/mcp", "MCP Activity", &frame);
    let html = ActivityPage {
        page,
        q: q.q,
        server: q.server,
        machine: q.machine,
        verdict: q.verdict,
        servers,
        machines,
        rows,
        pending_count: gw.approvals.list_pending().len(),
    }
    .render()?;
    Ok(Html(html).into_response())
}

/// `GET /api/admin/mcp/activity` — CLI & agent-friendly JSON activity query.
pub(crate) async fn api_admin_activity(
    State(s): State<AppState>,
    _cli: Cli,
    Query(q): Query<ActivityQuery>,
) -> Response {
    let Some(gw) = &s.gateway else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let filter = LogFilter {
        q: (!q.q.trim().is_empty()).then(|| q.q.clone()),
        server: (!q.server.trim().is_empty()).then(|| q.server.clone()),
        machine: (!q.machine.trim().is_empty()).then(|| q.machine.clone()),
        verdict: Verdict::from_slug(q.verdict.trim()),
        limit: 100,
    };
    let entries = gw.log.query(&filter);
    Json(json!({ "entries": entries })).into_response()
}
