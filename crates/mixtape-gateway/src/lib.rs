//! The hub's MCP gateway. Agents speak MCP (Streamable HTTP) to
//! `<hub>/gateway/<server>` with `Authorization: Bearer <their machine's gateway token>`;
//! the gateway checks the token and its scope, applies the server's tool allowlist
//! (filtering `tools/list`, refusing `tools/call`), adds the upstream key from the
//! keystore and forwards. Keys never leave the hub except to the server they belong to.
//!
//! It is a transparent JSON-RPC forwarder rather than an MCP endpoint of its own
//! (decision "The MCP gateway forwards; it doesn't terminate MCP"): it reads only `method`, `params.name` and a `tools/list` result, so
//! it works with protocol 2025-11-25 and 2026-07-28 without negotiating either.
//!
//! The use log keeps machine, server, tool, time and the verdict. Arguments and results
//! are never logged, and nothing here logs a request or response body.

pub mod approval;
pub mod catalog;
pub mod log;
pub mod mask;
pub mod meta;
pub mod oauth;
pub mod rpc;
pub mod sandbox;
pub mod stdio;
pub mod tokens;

use std::collections::{BTreeMap, BTreeSet};
use std::path::Path;
use std::sync::{Arc, RwLock};
use std::time::{Duration, Instant};

use axum::body::Body;
use axum::http::{HeaderMap, HeaderName, HeaderValue, Method, StatusCode, header};
use axum::response::{IntoResponse, Response};
use bytes::Bytes;
use futures_util::TryStreamExt as _;
use mixtape_keystore::{Keystore, Secret};
use serde_json::{Value, json};

use crate::log::{Entry, UseLog, Verdict};
use crate::mask::MaskSet;
use crate::tokens::GatewayTokens;
pub use mixtape_core::catalog::mcp_gateway::GatewayServer as Server;
use mixtape_core::catalog::mcp_gateway::{EnvValue, GatewayKind, KeyHeader, OAuthSpec};

/// Request headers passed upstream; everything else (the agent's own `Authorization`,
/// cookies, Tailscale headers) stays at the gateway. Protocol 2026-07-28 (SEP-2243)'s
/// `Mcp-Method`, `Mcp-Name` and `Mcp-Param-*` go too, only with a posted message:
/// see [`upstream_headers`].
const FORWARD_UP: &[&str] = &[
    "content-type",
    "accept",
    "mcp-session-id",
    "mcp-protocol-version",
    "last-event-id",
];
/// Response headers passed back.
const FORWARD_DOWN: &[&str] = &["content-type", "mcp-session-id", "mcp-protocol-version"];
/// The largest `tools/list` answer the gateway reads to filter.
const MAX_LIST: usize = 8 * 1024 * 1024;
/// The longest an upstream may go quiet: as long as a hub-run server's call may take.
const READ_TIMEOUT: Duration = Duration::from_mins(5);

/// Everything the gateway needs, shared by every request.
pub struct Gateway {
    servers: RwLock<Arc<BTreeMap<String, Server>>>,
    hub_origin: RwLock<String>,
    keystore: Keystore,
    pub tokens: GatewayTokens,
    pub log: UseLog,
    pub catalog: catalog::CatalogCache,
    pub approvals: approval::ApprovalStore,
    pub oauth: oauth::OAuthManager,
    http: reqwest::Client,
    supervisor: stdio::Supervisor,
    /// One reload at a time, and the update number the servers came from: an older one
    /// never replaces a newer one.
    reload: tokio::sync::Mutex<Option<u64>>,
}

impl std::fmt::Debug for Gateway {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Gateway")
    }
}

/// Why a gateway couldn't be set up.
#[derive(Debug, thiserror::Error)]
pub enum OpenError {
    #[error("{0}")]
    Keystore(mixtape_keystore::KeystoreError),
    #[error("can't make the gateway's HTTP client: {0}")]
    Http(String),
}

/// A plain-text answer.
#[must_use]
pub fn plain(status: StatusCode, text: &'static str) -> Response {
    (status, text).into_response()
}

/// A JSON answer.
#[must_use]
pub fn json(status: StatusCode, v: &serde_json::Value) -> Response {
    (
        status,
        [(header::CONTENT_TYPE, "application/json")],
        serde_json::to_vec(v).unwrap_or_default(),
    )
        .into_response()
}

/// The token in an `Authorization: Bearer` header.
#[must_use]
pub fn bearer(headers: &HeaderMap) -> Option<&str> {
    headers
        .get(header::AUTHORIZATION)?
        .to_str()
        .ok()?
        .strip_prefix("Bearer ")
        .map(str::trim)
}

impl Gateway {
    /// The gateway's state in `state_dir` (tokens, log, keystore); hub-run servers start
    /// in `home`. It serves no server until [`Gateway::set_servers`].
    ///
    /// # Errors
    /// If the keystore can't be opened.
    pub fn open(state_dir: &Path, home: &Path) -> Result<Self, OpenError> {
        let keystore = Keystore::open(state_dir).map_err(OpenError::Keystore)?;
        let http = reqwest::Client::builder()
            // A redirect would carry the key to wherever it points.
            .redirect(reqwest::redirect::Policy::none())
            .connect_timeout(Duration::from_secs(10))
            .read_timeout(READ_TIMEOUT)
            .dns_resolver(Outward)
            .build()
            .map_err(|e| OpenError::Http(e.to_string()))?;
        Ok(Self {
            servers: RwLock::new(Arc::new(BTreeMap::new())),
            hub_origin: RwLock::new(String::new()),
            supervisor: stdio::Supervisor::new(keystore.clone(), home.to_path_buf(), state_dir),
            keystore,
            tokens: GatewayTokens::open(state_dir),
            log: UseLog::open(state_dir),
            catalog: catalog::CatalogCache::default(),
            approvals: approval::ApprovalStore::default(),
            oauth: oauth::OAuthManager::default(),
            http,
            reload: tokio::sync::Mutex::new(None),
        })
    }

    /// Sets the hub's public origin (`https://...`), used when formatting approval and
    /// browser connection URLs.
    pub fn set_hub_origin(&self, origin: &str) {
        if let Ok(mut slot) = self.hub_origin.write() {
            origin.trim_end_matches('/').clone_into(&mut slot);
        }
    }

    #[must_use]
    pub fn hub_origin(&self) -> String {
        self.hub_origin
            .read()
            .map_or_else(|_| String::new(), |s| s.clone())
    }

    #[must_use]
    pub fn http_client(&self) -> &reqwest::Client {
        &self.http
    }

    /// The check every hub-run command passes again just before it starts.
    pub fn set_guard(&self, guard: stdio::Guard) {
        self.supervisor.set_guard(guard);
    }

    /// How hub-run servers are walled off, found once when the hub starts. Until this is
    /// called none starts.
    pub fn set_walls(&self, walls: sandbox::Walls) {
        self.supervisor.set_walls(walls);
    }

    /// How hub-run servers are walled off on this hub.
    #[must_use]
    pub fn isolation(&self) -> sandbox::Isolation {
        self.supervisor.isolation()
    }

    /// Starts again the hub-run servers that use key `name`, after it is set, replaced or
    /// removed. Needs a tokio runtime.
    pub fn key_changed(&self, name: &str) {
        self.supervisor.restart_using(name);
    }

    #[must_use]
    pub fn keystore(&self) -> &Keystore {
        &self.keystore
    }

    /// Serves exactly these servers from now on, and starts or stops hub-run children to
    /// match. Call it only with servers from a signed update. Needs a tokio runtime.
    pub fn set_servers(&self, servers: Vec<Server>) {
        let map: BTreeMap<String, Server> = servers
            .into_iter()
            .map(|s| (s.name.to_string(), s))
            .collect();
        let hub: BTreeMap<_, _> = map
            .iter()
            .filter_map(|(n, s)| match &s.kind {
                GatewayKind::Hub {
                    command,
                    args,
                    env,
                    network,
                } => Some((
                    n.clone(),
                    stdio::HubCommand {
                        command: command.clone(),
                        args: args.clone(),
                        env: env.clone(),
                        network: *network,
                    },
                )),
                GatewayKind::Remote { .. } => None,
            })
            .collect();
        self.supervisor.sync(&hub);
        let active: BTreeSet<String> = map.keys().cloned().collect();
        self.catalog.prune(&active);
        if let Ok(mut slot) = self.servers.write() {
            *slot = Arc::new(map);
        }
    }

    /// Runs `load` (which reads the latest signed update) with no other reload at the same
    /// time, and serves what it gives only if its update number isn't older than the one
    /// served now.
    pub async fn reload_with<F>(&self, load: F)
    where
        F: AsyncFnOnce() -> Option<(u64, Vec<Server>)>,
    {
        let mut last = self.reload.lock().await;
        let Some((number, servers)) = load().await else {
            return;
        };
        if last.is_some_and(|l| number < l) {
            return;
        }
        *last = Some(number);
        self.set_servers(servers);
    }

    #[must_use]
    pub fn servers(&self) -> Arc<BTreeMap<String, Server>> {
        self.servers
            .read()
            .map_or_else(|_| Arc::new(BTreeMap::new()), |s| Arc::clone(&s))
    }

    #[allow(clippy::too_many_arguments)]
    fn note_full(
        &self,
        call_ref: &str,
        machine: &str,
        server: &str,
        tool: &str,
        verdict: Verdict,
        reason: &str,
        duration_ms: Option<u64>,
        http_status: Option<u16>,
    ) {
        self.log.record(Entry {
            at: tokens::now(),
            machine: log::clean(machine, 64),
            server: log::clean(server, 64),
            tool: log::clean(tool, 128),
            allowed: matches!(verdict, Verdict::Allowed | Verdict::Approved),
            reason: reason.to_owned(),
            times: 1,
            call_ref: call_ref.to_owned(),
            verdict: Some(verdict),
            duration_ms,
            http_status,
        });
    }

    fn note(&self, machine: &str, server: &str, tool: &str, refused: Option<&str>) {
        let verdict = if refused.is_some() {
            Verdict::Denied
        } else {
            Verdict::Allowed
        };
        self.note_full(
            &log::new_call_ref(),
            machine,
            server,
            tool,
            verdict,
            refused.unwrap_or_default(),
            None,
            None,
        );
    }

    /// Unified lazy MCP meta-endpoint (`/gateway/all`).
    pub async fn handle_meta(&self, method: Method, headers: HeaderMap, body: Bytes) -> Response {
        let origin = self.hub_origin();
        meta::handle(self, &origin, method, headers, body).await
    }

    /// One request to `/gateway/<server>`.
    #[allow(clippy::too_many_lines)]
    pub async fn handle(
        &self,
        server: &str,
        method: Method,
        headers: HeaderMap,
        body: Bytes,
    ) -> Response {
        let call_ref = log::new_call_ref();
        let started = Instant::now();
        let Some(token) = bearer(&headers) else {
            return plain(
                StatusCode::UNAUTHORIZED,
                "Send this machine's Mixtape gateway token as a Bearer token.\n",
            );
        };
        let Some(who) = self.tokens.authenticate(token) else {
            self.note_full(
                &call_ref,
                "unknown",
                server,
                "",
                Verdict::Denied,
                "unknown or revoked token",
                None,
                Some(401),
            );
            return plain(
                StatusCode::UNAUTHORIZED,
                "That gateway token is unknown or was revoked.\n",
            );
        };
        let servers = self.servers();
        let Some(s) = servers.get(server) else {
            self.note_full(
                &call_ref,
                &who.machine,
                server,
                "",
                Verdict::Denied,
                "no such server",
                None,
                Some(404),
            );
            return plain(
                StatusCode::NOT_FOUND,
                "No server by that name in the latest signed update.\n",
            );
        };
        if !s.allows_machine(&who.machine) {
            self.note_full(
                &call_ref,
                &who.machine,
                server,
                "",
                Verdict::Denied,
                "machine not allowed",
                None,
                Some(403),
            );
            return plain(
                StatusCode::FORBIDDEN,
                "This machine may not use that server.\n",
            );
        }
        // POST carries messages and is checked in full. GET (the server's stream) and
        // DELETE (the session's end) carry nothing; anything else, or a body with them, is
        // refused before it reaches the server.
        let canonical_method = method == Method::POST
            || ((method == Method::GET || method == Method::DELETE) && body.is_empty());
        if !canonical_method {
            self.note_full(
                &call_ref,
                &who.machine,
                server,
                "",
                Verdict::Denied,
                "method not allowed",
                None,
                Some(405),
            );
            return plain(
                StatusCode::METHOD_NOT_ALLOWED,
                "The gateway takes POST, and GET or DELETE without a body.\n",
            );
        }
        let mut filter = false;
        let mut message = rpc::Message::default();
        let mut body = body;
        if method == Method::POST {
            message = match rpc::read(&body) {
                Ok(m) => m,
                Err(why) => return plain(StatusCode::BAD_REQUEST, why),
            };
            body = Bytes::from(message.canonical.clone());
            // A server or proxy may route on these headers, so they must say what the
            // body says, or a refused tool could be reached under an allowed name.
            if !rpc::headers_agree(&headers, &message) {
                self.note_full(
                    &call_ref,
                    &who.machine,
                    server,
                    message.tool.as_deref().unwrap_or(""),
                    Verdict::Denied,
                    "headers disagree with the body",
                    None,
                    Some(400),
                );
                return plain(
                    StatusCode::BAD_REQUEST,
                    "Mcp-Method or Mcp-Name doesn't match the message.\n",
                );
            }
            if let Some(no) = self.refuse_unscoped(&who.machine, server, s, &message) {
                return no;
            }
            if let Some(tool) = &message.tool {
                if !s.allows_tool(tool) {
                    self.note_full(
                        &call_ref,
                        &who.machine,
                        server,
                        tool,
                        Verdict::Denied,
                        "tool not allowed",
                        None,
                        Some(200),
                    );
                    return json(
                        StatusCode::OK,
                        &rpc::error(
                            message.id.as_ref(),
                            rpc::INVALID_PARAMS,
                            &format!(
                                "The Mixtape gateway doesn't allow the tool {:?} on {server} (ref: {call_ref}).",
                                log::clean(tool, 128)
                            ),
                        ),
                    );
                }
                let is_destructive = self.catalog.tool_effect(server, tool).is_destructive();
                if s.requires_approval(tool, is_destructive) {
                    let args = message
                        .parsed
                        .get("params")
                        .and_then(|p| p.get("arguments"))
                        .cloned()
                        .unwrap_or_else(|| json!({}));
                    let req =
                        self.approvals
                            .create(call_ref.clone(), &who.machine, server, tool, args);
                    self.note_full(
                        &call_ref,
                        &who.machine,
                        server,
                        tool,
                        Verdict::ApprovalPending,
                        "waiting for owner approval",
                        None,
                        Some(200),
                    );
                    let origin = self.hub_origin();
                    let approval_url = format!("{origin}/mcp/approve/{}", req.id);
                    let payload = json!({
                        "status": "approval_required",
                        "request_id": req.id,
                        "call_ref": call_ref,
                        "server": server,
                        "tool": tool,
                        "approval_url": approval_url,
                        "expires_at": req.expires_at,
                        "instructions": "Ask the hub owner to open approval_url and approve or decline, then call `resume` on /gateway/all with request_id."
                    });
                    return json(
                        StatusCode::OK,
                        &json!({
                            "jsonrpc": "2.0",
                            "id": message.id.as_ref(),
                            "result": {
                                "content": [{ "type": "text", "text": serde_json::to_string_pretty(&payload).unwrap_or_default() }],
                                "structuredContent": payload,
                                "isError": true
                            }
                        }),
                    );
                }
            }
            filter = message.method.as_deref() == Some("tools/list");
        }
        let response = match &s.kind {
            GatewayKind::Remote {
                url,
                key,
                header,
                oauth,
            } => {
                let upstream = Upstream {
                    url,
                    key: key.as_deref(),
                    header,
                    oauth: oauth.as_deref(),
                };
                let up = upstream_headers(&headers, (method == Method::POST).then_some(&message));
                self.forward(s, &upstream, method, up, body, filter).await
            }
            GatewayKind::Hub { .. } => self.bridge(s, &method, &message, filter).await,
        };
        if let Some(tool) = &message.tool {
            let ms = u64::try_from(started.elapsed().as_millis()).unwrap_or(u64::MAX);
            let status_code = response.status().as_u16();
            let verdict = if response.status().is_success() {
                Verdict::Allowed
            } else {
                Verdict::Error
            };
            let reason = if verdict == Verdict::Error {
                format!("HTTP {status_code}")
            } else {
                String::new()
            };
            self.note_full(
                &call_ref,
                &who.machine,
                server,
                tool,
                verdict,
                &reason,
                Some(ms),
                Some(status_code),
            );
        }
        response
    }

    /// With a `tools` list, a method outside the tool methods is answered here with
    /// JSON-RPC -32601 and logged.
    fn refuse_unscoped(
        &self,
        machine: &str,
        server: &str,
        s: &Server,
        message: &rpc::Message,
    ) -> Option<Response> {
        if s.tools.is_none() || rpc::scoped_method_allowed(message.method.as_deref()) {
            return None;
        }
        let method = message.method.as_deref().unwrap_or("");
        self.note(machine, server, method, Some("method not allowed"));
        Some(json(
            StatusCode::OK,
            &rpc::error(
                message.id.as_ref(),
                rpc::METHOD_NOT_FOUND,
                "The Mixtape gateway offers only this server's allowed tools.",
            ),
        ))
    }

    async fn resolve_remote_secret(
        &self,
        s: &Server,
        r: &Upstream<'_>,
    ) -> Result<Option<(HeaderName, HeaderValue, Secret<String>)>, Box<Response>> {
        if let Some(spec) = r.oauth {
            let token = match self
                .oauth
                .resolve_access_token(&self.http, &self.keystore, spec)
                .await
            {
                Ok(t) => t,
                Err(msg) => {
                    self.catalog.record_health(
                        s.name.as_str(),
                        catalog::HealthStatus::OAuthNeeded,
                        Some(msg.to_owned()),
                    );
                    return Err(Box::new(
                        (StatusCode::SERVICE_UNAVAILABLE, format!("{msg}\n")).into_response(),
                    ));
                }
            };
            let Some((name, value)) = key_header(&KeyHeader::Bearer, &token) else {
                return Err(Box::new(plain(
                    StatusCode::INTERNAL_SERVER_ERROR,
                    "The stored OAuth token can't be sent as a header.\n",
                )));
            };
            return Ok(Some((name, value, token)));
        }
        let Some(key_name) = r.key else {
            return Ok(None);
        };
        // Reading a key opens two files and decrypts one: off the async workers.
        let (keystore, name) = (self.keystore.clone(), key_name.to_owned());
        let read = tokio::task::spawn_blocking(move || keystore.get(&name))
            .await
            .unwrap_or_else(|e| Err(std::io::Error::other(e.to_string()).into()));
        let key = match read {
            Ok(Some(k)) => k,
            Ok(None) => {
                self.catalog.record_health(
                    s.name.as_str(),
                    catalog::HealthStatus::MissingKey,
                    Some(format!("Secret `{key_name}` isn't set yet.")),
                );
                return Err(Box::new(plain(
                    StatusCode::SERVICE_UNAVAILABLE,
                    "The hub has no key for this server yet. Set it on the hub.\n",
                )));
            }
            Err(e) => {
                tracing::warn!("gateway {}: {e}", s.name);
                return Err(Box::new(plain(
                    StatusCode::INTERNAL_SERVER_ERROR,
                    "The hub's key couldn't be read.\n",
                )));
            }
        };
        let Some((name, value)) = key_header(r.header, &key) else {
            return Err(Box::new(plain(
                StatusCode::INTERNAL_SERVER_ERROR,
                "The stored key can't be sent as a header.\n",
            )));
        };
        Ok(Some((name, value, key)))
    }

    async fn load_hub_secrets(&self, s: &Server) -> MaskSet {
        let names: Vec<String> = match &s.kind {
            GatewayKind::Hub { env, .. } => env
                .values()
                .filter_map(|v| match v {
                    EnvValue::Secret(n) => Some(n.clone()),
                    EnvValue::Plain(_) => None,
                })
                .collect(),
            GatewayKind::Remote { .. } => Vec::new(),
        };
        if names.is_empty() {
            return MaskSet::from_secrets(&[]);
        }
        let ks = self.keystore.clone();
        let secrets = tokio::task::spawn_blocking(move || {
            names
                .into_iter()
                .filter_map(|n| ks.get(&n).ok().flatten())
                .collect::<Vec<_>>()
        })
        .await
        .unwrap_or_default();
        MaskSet::from_secrets(&secrets)
    }

    #[allow(clippy::too_many_lines)]
    async fn forward(
        &self,
        s: &Server,
        r: &Upstream<'_>,
        method: Method,
        mut up: HeaderMap,
        body: Bytes,
        filter: bool,
    ) -> Response {
        let mut secrets = Vec::new();
        match self.resolve_remote_secret(s, r).await {
            Ok(Some((name, value, secret))) => {
                up.insert(name, value);
                secrets.push(secret);
            }
            Ok(None) => {}
            Err(resp) => return *resp,
        }
        let mask = MaskSet::from_secrets(&secrets);
        let sent = self
            .http
            .request(method, r.url)
            .headers(up)
            .body(body)
            .send()
            .await;
        let res = match sent {
            Ok(res) => res,
            Err(e) => {
                // Without its URL; the key is in a header, never in the URL, either way.
                tracing::warn!(
                    "gateway {}: upstream unreachable: {}",
                    s.name,
                    e.without_url()
                );
                self.catalog.record_health(
                    s.name.as_str(),
                    catalog::HealthStatus::Unreachable,
                    Some("Could not reach server from the hub.".to_owned()),
                );
                return plain(
                    StatusCode::BAD_GATEWAY,
                    "The server couldn't be reached from the hub.\n",
                );
            }
        };
        let status = res.status();
        if status == StatusCode::UNAUTHORIZED || status == StatusCode::FORBIDDEN {
            tracing::warn!(
                "gateway {}: upstream refused the hub's key ({status})",
                s.name
            );
            self.catalog.record_health(
                s.name.as_str(),
                catalog::HealthStatus::AuthFailed,
                Some(format!("Server rejected credentials (HTTP {status}).")),
            );
            return plain(
                StatusCode::BAD_GATEWAY,
                "The server refused the hub's key for it.\n",
            );
        }
        if status.is_redirection() {
            return plain(
                StatusCode::BAD_GATEWAY,
                "The server answered with a redirect, which the gateway doesn't follow.\n",
            );
        }
        if !status.is_success() {
            // A failing server's own words could repeat what it was sent, so only its
            // status comes back.
            return plain(status, "The server refused the request.\n");
        }
        let mut down = HeaderMap::new();
        for name in FORWARD_DOWN {
            if let Some(v) = res.headers().get(*name) {
                down.insert(HeaderName::from_static(name), v.clone());
            }
        }
        mask.scrub_headers(&mut down);
        let sse = down
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|t| t.starts_with("text/event-stream"));
        let content_len = res.content_length();
        let body = if filter && status.is_success() {
            match read_bounded(res, MAX_LIST).await {
                Ok(buf) => {
                    let filtered = rpc::filter_body(&buf, sse, &|t| s.allows_tool(t));
                    let scrubbed = mask.scrub_bytes(&filtered);
                    self.catalog
                        .record_from_body(s.name.as_str(), &scrubbed, sse, &|t| s.allows_tool(t));
                    Body::from(scrubbed)
                }
                Err(why) => return plain(StatusCode::BAD_GATEWAY, why),
            }
        } else if !mask.is_empty()
            && !sse
            && content_len
                .is_none_or(|n| usize::try_from(n).is_ok_and(|u| u <= mask::MAX_MASK_BYTES))
        {
            match read_bounded(res, mask::MAX_MASK_BYTES).await {
                Ok(buf) => Body::from(mask.scrub_bytes(&buf)),
                Err(why) => return plain(StatusCode::BAD_GATEWAY, why),
            }
        } else {
            Body::from_stream(res.bytes_stream())
        };
        let mut out = Response::new(body);
        *out.status_mut() = status;
        *out.headers_mut() = down;
        out
    }

    async fn bridge(
        &self,
        s: &Server,
        method: &Method,
        message: &rpc::Message,
        filter: bool,
    ) -> Response {
        if method != Method::POST {
            return plain(
                StatusCode::METHOD_NOT_ALLOWED,
                "This server sends nothing unasked; POST requests only.\n",
            );
        }
        if !message.is_request() {
            return StatusCode::ACCEPTED.into_response();
        }
        let id = message.id.as_ref();
        if let Some(why) = self.supervisor.isolation().refusal() {
            return json(StatusCode::OK, &rpc::error(id, rpc::INTERNAL, why));
        }
        let Some(handle) = self.supervisor.handle(s.name.as_str()) else {
            return plain(
                StatusCode::SERVICE_UNAVAILABLE,
                "That server isn't running on the hub.\n",
            );
        };
        let mask = self.load_hub_secrets(s).await;
        let mut answer = match message.method.as_deref() {
            Some("initialize") => match handle.init(Duration::from_secs(10)).await {
                Some(init) => json!({"jsonrpc": "2.0", "id": id, "result": &*init}),
                None => rpc::error(
                    id,
                    rpc::INTERNAL,
                    "The server isn't running on the hub right now; try again shortly.",
                ),
            },
            // The bridge speaks the initialize handshake; a 2026-07-28 client falls back.
            Some("server/discover") => rpc::error(id, rpc::METHOD_NOT_FOUND, "Use initialize."),
            Some("ping") => json!({"jsonrpc": "2.0", "id": id, "result": {}}),
            _ => {
                let mut answer =
                    handle
                        .request(message.parsed.clone())
                        .await
                        .unwrap_or_else(|| {
                            rpc::error(id, rpc::INTERNAL, "The server didn't answer in time.")
                        });
                if filter {
                    rpc::filter_tools(&mut answer, &|t| s.allows_tool(t));
                    self.catalog
                        .record_from_value(s.name.as_str(), &answer, &|t| s.allows_tool(t));
                }
                answer
            }
        };
        mask.scrub_json(&mut answer);
        json(StatusCode::OK, &answer)
    }

    /// Actively probes one signed server (`initialize` + `tools/list`, never calling any
    /// tool), refreshes its cached tools + effect badges, and returns its health status.
    #[allow(clippy::too_many_lines)]
    pub async fn probe_server(&self, server_name: &str) -> catalog::ServerHealth {
        let servers = self.servers();
        let Some(s) = servers.get(server_name).cloned() else {
            return catalog::ServerHealth {
                status: catalog::HealthStatus::Unreachable,
                checked_at: tokens::now(),
                tool_count: 0,
                error: Some("Not in the latest signed update.".to_owned()),
            };
        };
        match &s.kind {
            GatewayKind::Hub { .. } => {
                if let Some(why) = self.supervisor.isolation().refusal() {
                    self.catalog.record_health(
                        server_name,
                        catalog::HealthStatus::Unreachable,
                        Some(why.to_owned()),
                    );
                } else if let Some(handle) = self.supervisor.handle(server_name) {
                    if handle.init(Duration::from_secs(10)).await.is_none() {
                        self.catalog.record_health(
                            server_name,
                            catalog::HealthStatus::Unreachable,
                            Some("Hub server didn't answer initialize.".to_owned()),
                        );
                    } else {
                        let req = json!({ "jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {} });
                        if let Some(mut ans) = handle.request(req).await {
                            let mask = self.load_hub_secrets(&s).await;
                            mask.scrub_json(&mut ans);
                            if ans.get("error").is_some() {
                                self.catalog.record_health(
                                    server_name,
                                    catalog::HealthStatus::Unreachable,
                                    Some("tools/list returned an error.".to_owned()),
                                );
                            } else {
                                rpc::filter_tools(&mut ans, &|t| s.allows_tool(t));
                                self.catalog
                                    .record_from_value(server_name, &ans, &|t| s.allows_tool(t));
                            }
                        } else {
                            self.catalog.record_health(
                                server_name,
                                catalog::HealthStatus::Unreachable,
                                Some("tools/list timed out.".to_owned()),
                            );
                        }
                    }
                } else {
                    self.catalog.record_health(
                        server_name,
                        catalog::HealthStatus::Unreachable,
                        Some("Server isn't running on the hub.".to_owned()),
                    );
                }
            }
            GatewayKind::Remote {
                url,
                key,
                header,
                oauth,
            } => {
                let upstream = Upstream {
                    url,
                    key: key.as_deref(),
                    header,
                    oauth: oauth.as_deref(),
                };
                let mut base_headers = HeaderMap::new();
                base_headers.insert(
                    header::CONTENT_TYPE,
                    HeaderValue::from_static("application/json"),
                );
                base_headers.insert(
                    header::ACCEPT,
                    HeaderValue::from_static("application/json, text/event-stream"),
                );
                let init_body = Bytes::from(
                    json!({
                        "jsonrpc": "2.0",
                        "id": 1,
                        "method": "initialize",
                        "params": {
                            "protocolVersion": "2025-03-26",
                            "capabilities": {},
                            "clientInfo": { "name": "mixtape-hub", "version": env!("CARGO_PKG_VERSION") }
                        }
                    })
                    .to_string(),
                );
                let init_res = self
                    .forward(
                        &s,
                        &upstream,
                        Method::POST,
                        base_headers.clone(),
                        init_body,
                        false,
                    )
                    .await;
                if !init_res.status().is_success() {
                    return self
                        .catalog
                        .snapshot(server_name)
                        .map_or_default(|c| c.health);
                }
                let mut list_headers = base_headers;
                if let Some(sid) = init_res.headers().get("mcp-session-id") {
                    list_headers.insert(HeaderName::from_static("mcp-session-id"), sid.clone());
                }
                let list_body = Bytes::from(
                    json!({ "jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {} })
                        .to_string(),
                );
                let list_res = self
                    .forward(&s, &upstream, Method::POST, list_headers, list_body, true)
                    .await;
                if list_res.status().is_success()
                    && self
                        .catalog
                        .snapshot(server_name)
                        .is_none_or(|c| c.health.status != catalog::HealthStatus::Healthy)
                {
                    self.catalog
                        .record_health(server_name, catalog::HealthStatus::Healthy, None);
                }
            }
        }
        self.catalog
            .snapshot(server_name)
            .map_or_default(|c| c.health)
    }

    /// Invokes one tool on `server` for `machine` (or `"hub-owner"` from the Try tool UI),
    /// enforcing allowlists, approvals (unless `bypass_approval` is true), secret injection,
    /// response secret-masking, and activity logging.
    ///
    /// # Errors
    /// Returns a human-readable error message (including `call_ref` when logged).
    #[allow(clippy::too_many_lines)]
    pub async fn invoke_tool_for_machine(
        &self,
        machine: &str,
        server: &str,
        tool: &str,
        arguments: Value,
        hub_origin: &str,
        bypass_approval: bool,
    ) -> Result<Value, String> {
        let call_ref = log::new_call_ref();
        let started = Instant::now();
        let servers = self.servers();
        let Some(s) = servers.get(server).cloned() else {
            self.note_full(
                &call_ref,
                machine,
                server,
                tool,
                Verdict::Denied,
                "no such server",
                None,
                Some(404),
            );
            return Err(format!(
                "No server named {server:?} in the latest signed update (ref: {call_ref})."
            ));
        };
        if !bypass_approval && !s.allows_machine(machine) {
            self.note_full(
                &call_ref,
                machine,
                server,
                tool,
                Verdict::Denied,
                "machine not allowed",
                None,
                Some(403),
            );
            return Err(format!(
                "This machine may not use {server} (ref: {call_ref})."
            ));
        }
        if !s.allows_tool(tool) {
            self.note_full(
                &call_ref,
                machine,
                server,
                tool,
                Verdict::Denied,
                "tool not allowed",
                None,
                Some(200),
            );
            return Err(format!(
                "Tool {tool:?} isn't allowed on {server} (ref: {call_ref})."
            ));
        }
        let is_destructive = self.catalog.tool_effect(server, tool).is_destructive();
        if !bypass_approval && s.requires_approval(tool, is_destructive) {
            let req = self
                .approvals
                .create(call_ref.clone(), machine, server, tool, arguments);
            self.note_full(
                &call_ref,
                machine,
                server,
                tool,
                Verdict::ApprovalPending,
                "waiting for owner approval",
                None,
                Some(200),
            );
            let origin = if hub_origin.is_empty() {
                self.hub_origin()
            } else {
                hub_origin.trim_end_matches('/').to_owned()
            };
            return Ok(json!({
                "status": "approval_required",
                "request_id": req.id,
                "call_ref": call_ref,
                "server": server,
                "tool": tool,
                "approval_url": format!("{origin}/mcp/approve/{}", req.id),
                "expires_at": req.expires_at,
                "instructions": "Ask the hub owner to open approval_url and approve or decline, then call `resume` with request_id."
            }));
        }

        let rpc_req = json!({
            "jsonrpc": "2.0",
            "id": 1,
            "method": "tools/call",
            "params": { "name": tool, "arguments": arguments }
        });
        let resp = match &s.kind {
            GatewayKind::Hub { .. } => {
                let msg = rpc::read(&serde_json::to_vec(&rpc_req).unwrap_or_default())
                    .map_err(str::to_owned)?;
                self.bridge(&s, &Method::POST, &msg, false).await
            }
            GatewayKind::Remote {
                url,
                key,
                header,
                oauth,
            } => {
                let upstream = Upstream {
                    url,
                    key: key.as_deref(),
                    header,
                    oauth: oauth.as_deref(),
                };
                let mut h = HeaderMap::new();
                h.insert(
                    header::CONTENT_TYPE,
                    HeaderValue::from_static("application/json"),
                );
                h.insert(
                    header::ACCEPT,
                    HeaderValue::from_static("application/json, text/event-stream"),
                );
                // Initialize session first when needed (many Streamable HTTP servers require a session ID).
                let init_body = Bytes::from(
                    json!({
                        "jsonrpc": "2.0",
                        "id": 0,
                        "method": "initialize",
                        "params": {
                            "protocolVersion": "2025-03-26",
                            "capabilities": {},
                            "clientInfo": { "name": "mixtape-gateway", "version": env!("CARGO_PKG_VERSION") }
                        }
                    })
                    .to_string(),
                );
                let init_res = self
                    .forward(&s, &upstream, Method::POST, h.clone(), init_body, false)
                    .await;
                if let Some(sid) = init_res.headers().get("mcp-session-id") {
                    h.insert(HeaderName::from_static("mcp-session-id"), sid.clone());
                }
                let call_body = Bytes::from(rpc_req.to_string());
                self.forward(&s, &upstream, Method::POST, h, call_body, false)
                    .await
            }
        };

        let status = resp.status();
        let sse = resp
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|t| t.starts_with("text/event-stream"));
        let bytes = axum::body::to_bytes(resp.into_body(), MAX_LIST)
            .await
            .map_err(|_| format!("Upstream response too large (ref: {call_ref})."))?;
        let ms = u64::try_from(started.elapsed().as_millis()).unwrap_or(u64::MAX);
        if !status.is_success() {
            let reason = String::from_utf8_lossy(&bytes).trim().to_owned();
            self.note_full(
                &call_ref,
                machine,
                server,
                tool,
                Verdict::Error,
                &format!("HTTP {}", status.as_u16()),
                Some(ms),
                Some(status.as_u16()),
            );
            return Err(format!(
                "{} (ref: {call_ref})",
                if reason.is_empty() {
                    format!("Server returned HTTP {status}")
                } else {
                    reason
                }
            ));
        }
        let parsed = catalog::extract_json_from_body(&bytes, sse).ok_or_else(|| {
            self.note_full(
                &call_ref,
                machine,
                server,
                tool,
                Verdict::Error,
                "invalid JSON",
                Some(ms),
                Some(status.as_u16()),
            );
            format!("Server didn't return JSON (ref: {call_ref}).")
        })?;
        if let Some(err) = parsed.get("error") {
            let msg = err
                .get("message")
                .and_then(Value::as_str)
                .unwrap_or("tool error");
            self.note_full(
                &call_ref,
                machine,
                server,
                tool,
                Verdict::Error,
                "rpc error",
                Some(ms),
                Some(status.as_u16()),
            );
            return Err(format!("{msg} (ref: {call_ref})"));
        }
        let verdict = if bypass_approval && machine != "hub-owner" {
            Verdict::Approved
        } else {
            Verdict::Allowed
        };
        self.note_full(
            &call_ref,
            machine,
            server,
            tool,
            verdict,
            "",
            Some(ms),
            Some(status.as_u16()),
        );
        Ok(parsed.get("result").cloned().unwrap_or(parsed))
    }

    /// Executes an approved `apr_...` tool call once for the originating machine.
    ///
    /// # Errors
    /// If the approval doesn't exist, isn't approved yet, belongs to another machine, or execution fails.
    pub async fn resume_approval(
        &self,
        machine: &str,
        request_id: &str,
        hub_origin: &str,
    ) -> Result<Value, String> {
        let req = self
            .approvals
            .consume_for_machine(request_id, machine)
            .map_err(|e| e.to_string())?;
        self.invoke_tool_for_machine(
            machine,
            &req.server,
            &req.tool,
            req.arguments,
            hub_origin,
            true,
        )
        .await
    }
}

/// A whole answer, up to `max_bytes`.
async fn read_bounded(res: reqwest::Response, max_bytes: usize) -> Result<Vec<u8>, &'static str> {
    let mut buf = Vec::new();
    let mut stream = res.bytes_stream();
    while let Some(chunk) = stream
        .try_next()
        .await
        .map_err(|_| "The server's answer broke off.\n")?
    {
        if buf.len() + chunk.len() > max_bytes {
            return Err("The server's response is too large.\n");
        }
        buf.extend_from_slice(&chunk);
    }
    Ok(buf)
}

/// The agent's headers that go upstream: the protocol's own, nothing else. Those that
/// repeat a message (`Mcp-Method`, `Mcp-Param-*`, and `Mcp-Name` for a tool call) go only
/// with the `posted` message they were checked against.
fn upstream_headers(headers: &HeaderMap, posted: Option<&rpc::Message>) -> HeaderMap {
    let mut up = HeaderMap::new();
    for (name, v) in headers {
        let n = name.as_str();
        let goes = match n {
            "mcp-method" => posted.is_some(),
            "mcp-name" => posted.is_some_and(|m| m.tool.is_some()),
            _ if n.starts_with("mcp-param-") => posted.is_some(),
            _ => FORWARD_UP.contains(&n),
        };
        if goes {
            up.append(name.clone(), v.clone());
        }
    }
    up
}

/// Resolves a remote server's host name, refusing it when any address it gives leads
/// inward, so a name (or a rebinding of it) can't carry a key to the hub, its network or
/// a cloud's metadata service. An address written in `mcp.toml` itself isn't resolved and
/// isn't judged here: the owner chose it. The hub's artifact domain check resolves through
/// it too, so a domain can't point the check at the hub's own network.
#[derive(Debug, Clone, Copy)]
pub struct Outward;

impl reqwest::dns::Resolve for Outward {
    fn resolve(&self, name: reqwest::dns::Name) -> reqwest::dns::Resolving {
        let host = name.as_str().to_owned();
        Box::pin(async move {
            let addrs: Vec<std::net::SocketAddr> =
                tokio::net::lookup_host((host.as_str(), 0)).await?.collect();
            if addrs.is_empty() || addrs.iter().any(|a| inward(a.ip())) {
                return Err("the host resolves to an address the gateway won't reach".into());
            }
            Ok(Box::new(addrs.into_iter()) as reqwest::dns::Addrs)
        })
    }
}

/// Whether a resolved address leads anywhere but the internet: loopback, private and
/// unique local, link-local (cloud metadata), Tailscale's 100.64/10, multicast, broadcast
/// or unspecified, IPv4 written as IPv6 included.
fn inward(ip: std::net::IpAddr) -> bool {
    let v4 = match ip {
        std::net::IpAddr::V4(v4) => v4,
        std::net::IpAddr::V6(v6) => {
            let Some(v4) = v6.to_ipv4() else {
                let first = v6.segments()[0];
                return v6.is_loopback()
                    || v6.is_unspecified()
                    || v6.is_multicast()
                    || first & 0xfe00 == 0xfc00
                    || first & 0xffc0 == 0xfe80;
            };
            v4
        }
    };
    let [a, b, ..] = v4.octets();
    v4.is_loopback()
        || v4.is_private()
        || v4.is_link_local()
        || v4.is_multicast()
        || v4.is_broadcast()
        || a == 0
        || (a == 100 && b & 0xc0 == 64)
}

/// Where a remote server's requests go and how its key is sent.
struct Upstream<'a> {
    url: &'a str,
    key: Option<&'a str>,
    header: &'a KeyHeader,
    oauth: Option<&'a OAuthSpec>,
}

/// `mcp.toml`'s hub and remote servers, for tests and callers that hold the file's text
/// (the same parser mixtaped and the hub's catalog use).
#[must_use]
pub fn parse(text: &str) -> (Vec<Server>, Vec<String>) {
    match mixtape_fs::mcp::parse_mcp(text) {
        Ok(list) => (
            list.gateway,
            list.problems
                .into_iter()
                .map(|(n, m)| format!("{n}: {m}"))
                .collect(),
        ),
        Err(e) => (Vec::new(), vec![e.to_string()]),
    }
}

/// The header that carries `key` upstream, marked sensitive so `http` never prints it.
fn key_header(
    form: &KeyHeader,
    key: &mixtape_keystore::Secret<String>,
) -> Option<(HeaderName, HeaderValue)> {
    let (name, value) = match form {
        KeyHeader::Bearer => {
            let mut text = zeroize::Zeroizing::new(String::with_capacity(7 + key.expose().len()));
            text.push_str("Bearer ");
            // The one place a remote server's key leaves the keystore.
            text.push_str(key.expose());
            (header::AUTHORIZATION, HeaderValue::from_str(&text).ok()?)
        }
        KeyHeader::Named(n) => (
            HeaderName::from_bytes(n.as_bytes()).ok()?,
            HeaderValue::from_str(key.expose()).ok()?,
        ),
    };
    let mut value = value;
    value.set_sensitive(true);
    Some((name, value))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn names_that_resolve_inward_are_refused() {
        for ip in [
            "127.0.0.1",
            "127.8.9.10",
            "10.1.2.3",
            "172.16.0.1",
            "172.31.255.255",
            "192.168.1.1",
            "169.254.169.254",
            "100.64.0.1",
            "100.127.255.254",
            "0.0.0.0",
            "0.1.2.3",
            "255.255.255.255",
            "224.0.0.1",
            "::1",
            "::",
            "fe80::1",
            "fd00::1",
            "fc00::1",
            "ff02::1",
            "::ffff:127.0.0.1",
            "::ffff:169.254.169.254",
        ] {
            assert!(inward(ip.parse().unwrap()), "{ip}");
        }
        for ip in [
            "1.1.1.1",
            "8.8.8.8",
            "100.63.255.255",
            "100.128.0.1",
            "172.32.0.1",
            "2606:4700::1111",
        ] {
            assert!(!inward(ip.parse().unwrap()), "{ip}");
        }
    }

    #[tokio::test]
    async fn the_resolver_refuses_a_name_for_the_hub_itself() {
        use reqwest::dns::Resolve as _;
        let name: reqwest::dns::Name = "localhost".parse().unwrap();
        assert!(Outward.resolve(name).await.is_err());
    }

    #[tokio::test]
    async fn a_key_never_goes_to_a_name_that_resolves_to_the_hub() {
        let state = tempfile::tempdir().unwrap();
        let gw = Gateway::open(state.path(), Path::new("/nonexistent")).unwrap();
        let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let port = l.local_addr().unwrap().port();
        let sent = gw
            .http
            .get(format!("http://localhost:{port}/mcp"))
            .send()
            .await;
        assert!(sent.is_err(), "refused before it connects");
        let literal = gw
            .http
            .get(format!("http://127.0.0.1:{port}/mcp"))
            .timeout(Duration::from_millis(200))
            .send()
            .await;
        assert!(
            literal.is_err_and(|e| e.is_timeout()),
            "a literal address in mcp.toml is connected to (and here never answers)"
        );
    }

    #[test]
    fn message_headers_go_only_with_the_message_they_repeat() {
        let mut h = HeaderMap::new();
        for (k, v) in [
            ("content-type", "application/json"),
            ("mcp-method", "tools/list"),
            ("mcp-name", "search"),
            ("mcp-param-q", "x"),
            ("authorization", "Bearer agent"),
            ("cookie", "c"),
        ] {
            h.insert(k, HeaderValue::from_static(v));
        }
        let names = |up: HeaderMap| up.keys().map(|k| k.as_str().to_owned()).collect::<Vec<_>>();
        assert_eq!(names(upstream_headers(&h, None)), ["content-type"]);
        let list = rpc::read(br#"{"jsonrpc":"2.0","id":1,"method":"tools/list"}"#).unwrap();
        assert_eq!(
            names(upstream_headers(&h, Some(&list))),
            ["content-type", "mcp-method", "mcp-param-q"]
        );
        let call = rpc::read(
            br#"{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search"}}"#,
        )
        .unwrap();
        assert_eq!(
            names(upstream_headers(&h, Some(&call))),
            ["content-type", "mcp-method", "mcp-name", "mcp-param-q"]
        );
    }
}
