//! The MCP gateway in the hub: where its servers come from, its routes, the machine
//! gateway tokens and the use log on the hub's pages.
//!
//! **What the gateway serves, and what the hub runs, comes only from the latest stored
//! signed update.** [`signed_servers`] takes the newest release in the hub's store, checks
//! its passkey signature (or, for background sync, the passkey-signed delegation and the
//! delegate's signature) again against the hub's enrolled keys, takes the Knowledge commit
//! it pins, checks that commit's tree against the pinned tree hash, and reads `mcp.toml`
//! from that commit with `git cat-file` (never from the working copy or HEAD). Only that
//! list reaches [`mixtape_gateway::Gateway::set_servers`], which is also what starts and
//! stops hub-run commands. An entry that is only in the working copy, in an unsent commit
//! or in a release that fails the check is never served and never run.

use std::sync::Arc;

use axum::body::Bytes;
use axum::extract::{Path, State};
use axum::http::{HeaderMap, Method, StatusCode};
use axum::response::{IntoResponse, Redirect, Response};
use axum::{Form, Json};
use mixtape_core::release::{SignedRelease, SourceId};
use mixtape_gateway::Gateway;
use mixtape_verify::VerifiedRelease;
use serde::{Deserialize, Serialize};

use crate::AppState;
use crate::edit::Writer;

/// A delegated stored release checked against the hub's passkeys and origin: `Some` when
/// its delegation has the full scope of background sync (so it may carry `mcp.toml`),
/// `None` for an older routine-only delegation.
fn verify_delegated(
    w: &Writer,
    release: &SignedRelease,
) -> Result<Option<VerifiedRelease>, String> {
    let previous = release.number.checked_sub(1).filter(|n| *n > 0);
    let verified = crate::distribute::verify_stored_delegated(
        release,
        w.origin(),
        &w.signer.owner_keys(),
        previous,
    )
    .map_err(|e| format!("its delegation doesn't check out against this hub's passkeys ({e})"))?;
    Ok(match verified.trust_level() {
        mixtape_verify::TrustLevel::Delegated {
            scope: mixtape_core::release::DelegationScope::Full,
            ..
        } => Some(verified),
        _ => None,
    })
}

/// The largest `mcp.toml` the hub reads.
const MAX_MCP_TOML: u64 = 256 * 1024;

/// The confirmation action for revoking a client's gateway token.
pub(crate) fn confirm_revoke(client: &str) -> String {
    format!("revoke_gateway:{client}")
}

/// Checks the release's signature against the hub's enrolled keys for this hub's origin,
/// returning a [`VerifiedRelease`] whose manifest was read from the exact signed bytes.
fn verify_stored(w: &Writer, release: SignedRelease) -> Result<VerifiedRelease, String> {
    let rp_id = mixtape_signer::Url::parse(w.origin())
        .ok()
        .and_then(|u| u.host_str().map(str::to_owned))
        .unwrap_or_default();
    let hub = mixtape_verify::Hub {
        origin: w.origin(),
        rp_id: &rp_id,
    };
    mixtape_verify::verify_release(release, &w.signer.owner_keys(), &hub)
        .map_err(|e| format!("its signature doesn't check out against this hub's passkeys ({e})"))
}

/// The gateway's servers from the latest signed update, and a sentence per problem.
/// An owner-signed latest update is checked against the hub's passkeys. A delegated one
/// signed under background sync's full scope (decision 0108) may change `mcp.toml`, so it
/// is used once its delegation checks out against those passkeys and this hub. A delegated
/// one of the older routine-only scope could not change `mcp.toml`, so the hub reads it
/// from the latest owner-signed update instead (and still refuses if the latest update
/// itself is a forged owner-signed update). No update, or one that fails a check, means no
/// servers.
pub(crate) fn signed_servers(
    w: &Writer,
    knowledge: &std::path::Path,
) -> (Vec<mixtape_gateway::Server>, Vec<String>) {
    let Some(latest) = w.releases.latest() else {
        return (Vec::new(), Vec::new());
    };
    let refuse_for = |number: u64, why: String| {
        (
            Vec::new(),
            vec![format!("Update {number} isn't used for MCP servers: {why}")],
        )
    };
    let verified = if latest.delegated.is_some() {
        match verify_delegated(w, &latest) {
            Ok(Some(full)) => full,
            Ok(None) => {
                let Some(owner_rel) = w.releases.latest_owner() else {
                    return refuse_for(latest.number, "no owner-signed update exists".to_owned());
                };
                let number = owner_rel.number;
                match verify_stored(w, owner_rel) {
                    Ok(v) => v,
                    Err(e) => return refuse_for(number, e),
                }
            }
            Err(e) => {
                tracing::warn!(
                    "update {} delegation no longer checks out ({e}); falling back to latest owner-signed update",
                    latest.number
                );
                let Some(owner_rel) = w.releases.latest_owner() else {
                    return refuse_for(latest.number, e);
                };
                let number = owner_rel.number;
                match verify_stored(w, owner_rel) {
                    Ok(v) => v,
                    Err(owner_err) => return refuse_for(number, owner_err),
                }
            }
        }
    } else {
        let number = latest.number;
        match verify_stored(w, latest) {
            Ok(v) => v,
            Err(e) => return refuse_for(number, e),
        }
    };
    let number = verified.signed().number;
    let refuse = |why: String| refuse_for(number, why);
    let Some(source) = verified.manifest().source(&SourceId::Knowledge) else {
        return (Vec::new(), Vec::new());
    };
    let commit = source.commit.as_str();
    // One object session for the reads below: the commit, its tree and mcp.toml.
    let repo = match w.repo(knowledge) {
        Ok(r) => r.with_objects(),
        Err(e) => return refuse(e),
    };
    if !repo.has_commit(commit)
        && let Err(e) = repo.fetch_commit(commit)
    {
        return refuse(format!("its Knowledge commit isn't here: {e}"));
    }
    match repo.tree_of(commit) {
        Ok(tree) if tree == source.tree.as_str() => {}
        Ok(_) => return refuse("its Knowledge commit doesn't match the signed tree".to_owned()),
        Err(e) => return refuse(e.to_string()),
    }
    match repo.file_at(commit, "mcp.toml", MAX_MCP_TOML) {
        Ok(Some(bytes)) => mixtape_gateway::parse(&String::from_utf8_lossy(&bytes)),
        Ok(None) => (Vec::new(), Vec::new()),
        Err(e) => refuse(e.to_string()),
    }
}

/// Whether a hub-run command would run files from a checkout of the knowledge or public
/// skills repo: its command (and where it resolves on the PATH), its arguments and its
/// plain env values, by path. The hub runs no such command, as machines run no such
/// local server.
pub(crate) fn runs_from_repo(
    sources: &mixtape_fs::Sources,
    command: &mixtape_gateway::stdio::HubCommand,
) -> bool {
    use mixtape_core::catalog::mcp_gateway::EnvValue;
    let home = sources.home.to_string_lossy();
    let values = std::iter::once(command.command.as_str())
        .chain(command.args.iter().map(String::as_str))
        .chain(command.env.values().filter_map(|v| match v {
            EnvValue::Plain(p) => Some(p.as_str()),
            EnvValue::Secret(_) => None,
        }));
    let mut paths = mixtape_core::catalog::mcp::paths_in(values, &home);
    if let Some(at) = mixtape_gateway::stdio::resolve(&command.command, &sources.home) {
        paths.push(at.to_string_lossy().into_owned());
        if let Ok(real) = std::fs::canonicalize(&at) {
            paths.push(real.to_string_lossy().into_owned());
        }
    }
    mixtape_fs::mcp::Unpinned::for_hub(sources).holds(&paths)
}

/// The hub's rule for what it runs, checked when servers load and again just before each
/// child starts.
pub(crate) fn guard(sources: Arc<mixtape_fs::Sources>) -> mixtape_gateway::stdio::Guard {
    Arc::new(move |command| {
        if runs_from_repo(&sources, command) {
            Err(
                "it runs files from the knowledge or public skills repo, which the hub doesn't run"
                    .to_owned(),
            )
        } else {
            Ok(())
        }
    })
}

/// Reloads the gateway's servers from the latest signed update: at start and after each
/// update is stored.
pub(crate) async fn reload(s: &AppState) {
    let (Some(w), Some(gw)) = (s.writer.clone(), s.gateway.clone()) else {
        return;
    };
    let knowledge = s.sources.knowledge.clone();
    let sources = Arc::clone(&s.sources);
    gw.reload_with(async move || {
        let number = w.releases.numbers().last().copied().unwrap_or(0);
        let (mut servers, problems) =
            tokio::task::spawn_blocking(move || signed_servers(&w, &knowledge))
                .await
                .ok()?;
        servers.retain(|sv| match &sv.kind {
            mixtape_core::catalog::mcp_gateway::GatewayKind::Hub {
                command,
                args,
                env,
                network,
            } => {
                let cmd = mixtape_gateway::stdio::HubCommand {
                    command: command.clone(),
                    args: args.clone(),
                    env: env.clone(),
                    network: *network,
                };
                let from_repo = runs_from_repo(&sources, &cmd);
                if from_repo {
                    tracing::warn!(
                        "hub server {} not run: it runs files from the knowledge or public skills repo",
                        sv.name
                    );
                }
                !from_repo
            }
            mixtape_core::catalog::mcp_gateway::GatewayKind::Remote { .. } => true,
        });
        for p in &problems {
            tracing::warn!("mcp.toml: {p}");
        }
        tracing::info!(
            "gateway serves {} MCP servers from the latest update",
            servers.len()
        );
        Some((number, servers))
    })
    .await;
}

// ---------------------------------------------------------------- routes

/// The most `/gateway/mixtape` reads of one request: an Artifacts publish carries up to
/// [`mixtape_core::artifacts::limits::MAX_INLINE_MCP_BYTES`] inline, base64 and all.
pub(crate) const BUILTIN_BODY: usize = 12 << 20;

/// `/gateway/mixtape`: the built-in Core Mixtape MCP server, with a body limit of its own
/// ([`BUILTIN_BODY`]); every other server keeps the default. The token is checked before
/// the body is read: a request without a known one never makes the hub hold its body, and
/// gets the same refusal with none.
pub(crate) async fn serve_builtin(
    State(s): State<AppState>,
    req: axum::extract::Request,
) -> Response {
    let (parts, body) = req.into_parts();
    let known = s.gateway.as_ref().is_some_and(|gw| {
        mixtape_gateway::bearer(&parts.headers).is_some_and(|t| gw.tokens.authenticate(t).is_some())
    });
    let body = if known {
        match axum::body::to_bytes(body, BUILTIN_BODY).await {
            Ok(b) => b,
            Err(_) => {
                return (
                    StatusCode::PAYLOAD_TOO_LARGE,
                    "That request is too large.\n",
                )
                    .into_response();
            }
        }
    } else {
        Bytes::new()
    };
    crate::core_mcp::handle(&s, parts.method, parts.headers, body).await
}

/// `/gateway/all`: unified lazy MCP meta-endpoint (`search`, `describe`, `call`, `resume`).
pub(crate) async fn serve_meta(
    State(s): State<AppState>,
    method: Method,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    match &s.gateway {
        Some(gw) => gw.handle_meta(method, headers, body).await,
        None => StatusCode::NOT_FOUND.into_response(),
    }
}

/// `/gateway/<server>`: Streamable HTTP for agents, with their machine's gateway token.
/// `/gateway/mixtape` serves the built-in Core Mixtape MCP server; `/gateway/all` serves
/// the unified lazy meta-endpoint.
pub(crate) async fn serve(
    State(s): State<AppState>,
    Path(server): Path<String>,
    method: Method,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    if server == mixtape_core::catalog::mcp::BUILTIN_SERVER {
        return crate::core_mcp::handle(&s, method, headers, body).await;
    }
    if server == mixtape_core::catalog::mcp::META_SERVER {
        return match &s.gateway {
            Some(gw) => gw.handle_meta(method, headers, body).await,
            None => StatusCode::NOT_FOUND.into_response(),
        };
    }
    match &s.gateway {
        Some(gw) => gw.handle(&server, method, headers, body).await,
        None => StatusCode::NOT_FOUND.into_response(),
    }
}

#[derive(Serialize)]
struct Issued {
    token: String,
    /// Agents reach server `x` at `<url>x`.
    url: String,
}

/// `POST /api/gateway/token`: mxtp, with its own client token, gets its machine's
/// gateway token. Each call replaces the last; a revoked client gets none.
pub(crate) async fn api_token(State(s): State<AppState>, headers: HeaderMap) -> Response {
    let (Some(w), Some(gw)) = (&s.writer, &s.gateway) else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let Some(client) = w.clients.authenticate(&headers) else {
        return (StatusCode::UNAUTHORIZED, "Unknown client token.\n").into_response();
    };
    match gw.tokens.issue(&client.id, &client.machine, &client.user) {
        Ok(token) => {
            s.ui_events.bump();
            Json(Issued {
                token,
                url: format!("{}/gateway/", w.origin()),
            })
            .into_response()
        }
        Err(mixtape_gateway::tokens::IssueError::Revoked) => (
            StatusCode::FORBIDDEN,
            "This machine's gateway token was revoked. Pair it again to get a new one.\n",
        )
            .into_response(),
        Err(mixtape_gateway::tokens::IssueError::Save(e)) => {
            tracing::warn!("gateway token not saved: {e}");
            StatusCode::INTERNAL_SERVER_ERROR.into_response()
        }
    }
}

#[derive(Deserialize)]
pub(crate) struct RevokeForm {
    #[serde(default)]
    csrf: String,
    /// A fresh tap from an enrolled passkey.
    #[serde(default)]
    grant: String,
}

/// Revokes a client's gateway token after a fresh passkey tap (decision 0038's pattern).
pub(crate) async fn revoke(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    crate::change::Owner {
        w, body: Form(f), ..
    }: crate::change::Owner<Form<RevokeForm>>,
) -> Result<Response, crate::AppError> {
    let Some(session) = w.auth.session_key(&headers) else {
        return Ok(crate::edit::forbidden(
            "Sign in again to revoke a gateway token.\n",
        ));
    };
    if !w.auth.use_grant(&f.grant, &session, &confirm_revoke(&id)) {
        return Ok(Redirect::to("/machines?flash=unconfirmed").into_response());
    }
    let Some(gw) = &s.gateway else {
        return Err(crate::AppError::NotFound);
    };
    gw.tokens.revoke(&id).map_err(crate::AppError::Bad)?;
    s.ui_events.bump();
    tracing::warn!("gateway token revoked for client {id}");
    Ok(Redirect::to("/machines?flash=revoked").into_response())
}

/// Drops the gateway tokens of clients that are no longer paired. Called wherever a
/// client or machine is removed, and when pairing replaces a client.
pub(crate) fn forget_unpaired(s: &AppState) {
    if let (Some(w), Some(gw)) = (&s.writer, &s.gateway) {
        let paired: Vec<String> = w.clients.list().into_iter().map(|c| c.id).collect();
        if let Err(e) = gw.tokens.keep_only(&paired) {
            tracing::warn!("gateway tokens not saved: {e}");
        }
    }
}

// ---------------------------------------------------------------- on the pages

/// One client's gateway token, as the Machines page shows it.
pub(crate) fn token_line(gw: Option<&Arc<Gateway>>, client: &str) -> (String, bool) {
    let Some(r) = gw.and_then(|g| g.tokens.list().into_iter().find(|r| r.client == client)) else {
        return ("No gateway token".to_owned(), false);
    };
    if let Some(at) = r.revoked {
        return (
            format!("Gateway token revoked {}", crate::edit::day_month(at)),
            false,
        );
    }
    (
        r.last_used.map_or_else(
            || format!("Gateway token · {}", crate::edit::day_month(r.issued)),
            |t| format!("Gateway token · used {}", crate::edit::day_month(t)),
        ),
        true,
    )
}

/// Concise summary of recent MCP gateway tool calls shown in Settings.
#[derive(Debug, Default)]
pub(crate) struct GatewaySummary {
    pub total: usize,
    pub allowed: usize,
    pub refused: usize,
    pub latest_server: String,
    pub latest_tool: String,
    pub latest_when: String,
    pub latest_allowed: bool,
}

impl GatewaySummary {
    /// Plain-English summary line, e.g. "3 recent calls · 2 allowed, 1 denied".
    pub(crate) fn headline(&self) -> String {
        let calls = if self.total == 1 {
            "1 recent call".to_owned()
        } else {
            format!("{} recent calls", self.total)
        };
        match (self.allowed, self.refused) {
            (a, 0) if a > 0 => format!("{calls} · all allowed"),
            (0, r) if r > 0 => format!("{calls} · {r} denied"),
            (a, r) => format!("{calls} · {a} allowed, {r} denied"),
        }
    }
}

/// Concise summary of the newest entries in the use log for Settings.
pub(crate) fn log_summary(s: &AppState, n: usize) -> GatewaySummary {
    let Some(gw) = s.gateway.as_ref() else {
        return GatewaySummary::default();
    };
    let entries = gw.log.recent(n);
    if entries.is_empty() {
        return GatewaySummary::default();
    }
    let allowed = entries.iter().filter(|e| e.allowed).count();
    let refused = entries.len().saturating_sub(allowed);
    let latest = &entries[0];
    GatewaySummary {
        total: entries.len(),
        allowed,
        refused,
        latest_server: latest.server.clone(),
        latest_tool: if latest.tool.is_empty() {
            "—".to_owned()
        } else {
            latest.tool.clone()
        },
        latest_when: crate::edit::when(latest.at),
        latest_allowed: latest.allowed,
    }
}

crate::change::csrf_field!(RevokeForm);

#[cfg(test)]
mod tests {
    use std::path::Path;
    use std::time::Duration;

    use axum::body::Body;
    use axum::http::{Request, StatusCode, header};

    use crate::distribute::tests::{LOGIN, ORIGIN, SendHub, call, git};

    const KEY: &str = "test-key-not-real-0001";

    fn starts(marker: &Path) -> usize {
        std::fs::read_to_string(marker).map_or(0, |t| t.lines().count())
    }

    fn served(hub: &SendHub) -> Vec<String> {
        hub.state
            .gateway
            .as_ref()
            .unwrap()
            .servers()
            .keys()
            .cloned()
            .collect()
    }

    /// A hub server that, when started, notes it in its own folder (the one the hub can
    /// see; [`marker`]) and stays up.
    fn hub_entry(name: &str) -> String {
        format!(
            "[servers.{name}]\nkind = \"hub\"\ncommand = \"/bin/sh\"\nargs = [\"-c\", \"echo started >> ../home/started; exec sleep 60\"]\n"
        )
    }

    /// Where hub server `name` notes its starts.
    fn marker(hub: &SendHub, name: &str) -> std::path::PathBuf {
        hub.writer()
            .state_dir
            .join("mcp-servers")
            .join(name)
            .join("home/started")
    }

    /// Walls hub-run servers off as the hub does at start.
    fn walled(hub: &SendHub) {
        let isolation = mixtape_gateway::sandbox::Isolation::detect(None);
        assert!(
            matches!(isolation, mixtape_gateway::sandbox::Isolation::Bwrap(_)),
            "this test needs bubblewrap (bwrap) in /usr/bin or /bin: {isolation:?}"
        );
        hub.state
            .gateway
            .as_ref()
            .unwrap()
            .set_walls(mixtape_gateway::sandbox::Walls {
                isolation,
                hidden: Vec::new(),
            });
    }

    fn write_mcp(hub: &SendHub, text: &str) {
        std::fs::write(
            hub.knowledge.join("mcp.toml"),
            format!("version = 1\n{text}"),
        )
        .unwrap();
    }

    fn commit_all(hub: &SendHub, msg: &str) {
        git(&hub.knowledge, &["add", "-A"]);
        git(&hub.knowledge, &["commit", "-q", "-m", msg]);
    }

    async fn eventually(mut ok: impl FnMut() -> bool) {
        for _ in 0..100 {
            if ok() {
                return;
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        panic!("timed out");
    }

    /// The guarantee in this module's header: the hub runs a command only from the
    /// latest signed update's pinned `mcp.toml`.
    #[tokio::test(flavor = "multi_thread")]
    async fn the_hub_runs_a_command_only_from_the_signed_update() {
        let hub = SendHub::new();
        walled(&hub);
        let unsigned = marker(&hub, "early");
        let signed = marker(&hub, "tools");

        // In the working copy only, then committed but not sent: never run.
        write_mcp(&hub, &hub_entry("early"));
        hub.state.load_gateway().await;
        commit_all(&hub, "an unsent hub server");
        hub.state.load_gateway().await;
        tokio::time::sleep(Duration::from_millis(800)).await;
        assert_eq!(starts(&unsigned), 0);
        assert_eq!(served(&hub), Vec::<String>::new());

        // Signed and sent: it runs, once.
        write_mcp(&hub, &hub_entry("tools"));
        commit_all(&hub, "a hub server");
        hub.send_all().await;
        eventually(|| starts(&signed) == 1).await;
        assert_eq!(served(&hub), ["tools"]);

        // A later edit, committed but unsent, changes nothing that runs.
        write_mcp(
            &hub,
            &format!("{}{}", hub_entry("tools"), hub_entry("early")),
        );
        commit_all(&hub, "another, unsent");
        hub.state.load_gateway().await;
        tokio::time::sleep(Duration::from_millis(800)).await;
        assert_eq!(starts(&unsigned), 0);
        assert_eq!(served(&hub), ["tools"]);

        // A stored update whose signature no longer checks out serves nothing.
        let w = hub.writer();
        let n = w.releases.numbers().last().copied().unwrap();
        let path = w.state_dir.join(format!("releases/{n:08}.json"));
        let mut release: serde_json::Value =
            serde_json::from_slice(&std::fs::read(&path).unwrap()).unwrap();
        release["signature"]["signature"] = "AAAA".into();
        std::fs::write(&path, release.to_string()).unwrap();
        hub.state.load_gateway().await;
        assert_eq!(served(&hub), Vec::<String>::new());
    }

    /// The hub runs no command that lives in, or reads from, the knowledge repo: those files
    /// change without a signed update.
    #[tokio::test(flavor = "multi_thread")]
    async fn the_hub_runs_nothing_from_the_knowledge_repo() {
        let hub = SendHub::new();
        let dir = tempfile::tempdir().unwrap();
        let marker = dir.path().join("ran");
        let script = hub.knowledge.join("bin/server.sh");
        std::fs::create_dir_all(script.parent().unwrap()).unwrap();
        std::fs::write(
            &script,
            format!(
                "#!/bin/sh\necho ran >> {}\nexec sleep 60\n",
                marker.display()
            ),
        )
        .unwrap();
        {
            use std::os::unix::fs::PermissionsExt as _;
            std::fs::set_permissions(&script, std::fs::Permissions::from_mode(0o755)).unwrap();
        }
        write_mcp(
            &hub,
            &format!(
                "[servers.inrepo]\nkind = \"hub\"\ncommand = \"{}\"\n\n[servers.reads]\nkind = \"hub\"\ncommand = \"/bin/sh\"\nargs = [\"{}\"]\n",
                script.display(),
                script.display()
            ),
        );
        commit_all(&hub, "hub servers from the repo");
        hub.send_all().await;
        tokio::time::sleep(Duration::from_millis(1200)).await;
        assert_eq!(served(&hub), Vec::<String>::new());
        assert_eq!(starts(&marker), 0);

        // And the guard refuses it just before a start, whatever was loaded.
        let cmd = mixtape_gateway::stdio::HubCommand {
            command: script.display().to_string(),
            args: Vec::new(),
            env: std::collections::BTreeMap::new(),
            network: true,
        };
        assert!((super::guard(std::sync::Arc::clone(&hub.state.sources)))(&cmd).is_err());
        let fine = mixtape_gateway::stdio::HubCommand {
            command: "/bin/true".to_owned(),
            args: Vec::new(),
            env: std::collections::BTreeMap::new(),
            network: true,
        };
        assert!((super::guard(std::sync::Arc::clone(&hub.state.sources)))(&fine).is_ok());
    }

    fn bearer(path: &str, token: &str, body: &str) -> Request<Body> {
        Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(body.to_owned()))
            .unwrap()
    }

    fn form(hub: &SendHub, path: &str, body: &str) -> Request<Body> {
        Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            )
            .body(Body::from(body.to_owned()))
            .unwrap()
    }

    #[tokio::test]
    async fn a_machine_gets_a_gateway_token_and_revoking_it_needs_a_fresh_tap() {
        let hub = SendHub::new();
        let w = hub.writer();
        let paired = w.clients.pair("laptop", "me", None).unwrap();
        let (client, client_token) = (paired.id, paired.token);

        // mxtp asks with its own token; the gateway token is a different one.
        let (status, body) = call(&hub.app, bearer("/api/gateway/token", &client_token, "")).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let issued: serde_json::Value = serde_json::from_str(&body).unwrap();
        let token = issued["token"].as_str().unwrap().to_owned();
        assert!(token.starts_with("atg_") && !token.contains(&client_token));
        assert_eq!(issued["url"], format!("{ORIGIN}/gateway/"));
        let (status, _) = call(&hub.app, bearer("/api/gateway/token", &token, "")).await;
        assert_eq!(
            status,
            StatusCode::UNAUTHORIZED,
            "a gateway token can't mint tokens"
        );

        // The gateway knows the token (no servers yet, so: not found, not unauthorised).
        let list = r#"{"jsonrpc":"2.0","id":1,"method":"tools/list"}"#;
        let (status, _) = call(&hub.app, bearer("/gateway/x", &token, list)).await;
        assert_eq!(status, StatusCode::NOT_FOUND);

        // The Machines page offers revoking, behind a passkey confirmation.
        let (_, page) = call(&hub.app, hub.get("/machines")).await;
        assert!(
            page.contains(&format!("data-confirm=\"revoke_gateway:{client}\"")),
            "{page}"
        );
        assert!(page.contains("Gateway token · "));
        assert!(!page.contains(&token[4..]), "the token is never shown");

        let csrf = &hub.csrf;
        let path = format!("/machines/{client}/gateway/revoke");
        let (status, _) = call(
            &hub.app,
            form(&hub, &path, &format!("csrf={csrf}&grant=made-up")),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        let (status, _) = call(&hub.app, bearer("/gateway/x", &token, list)).await;
        assert_eq!(status, StatusCode::NOT_FOUND, "still live without a tap");

        let mut h = axum::http::HeaderMap::new();
        h.insert(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, hub.cookie)
                .parse()
                .unwrap(),
        );
        let session = w.auth.session_key(&h).unwrap();
        let wrong = w.auth.grant(&session, "create_token");
        let (_, _) = call(
            &hub.app,
            form(&hub, &path, &format!("csrf={csrf}&grant={wrong}")),
        )
        .await;
        let (status, _) = call(&hub.app, bearer("/gateway/x", &token, list)).await;
        assert_eq!(
            status,
            StatusCode::NOT_FOUND,
            "a grant for another action doesn't do"
        );

        let grant = w.auth.grant(&session, &super::confirm_revoke(&client));
        let (status, _) = call(
            &hub.app,
            form(&hub, &path, &format!("csrf={csrf}&grant={grant}")),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        let (status, _) = call(&hub.app, bearer("/gateway/x", &token, list)).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED, "revoked at once");
        let (status, _) = call(&hub.app, bearer("/api/gateway/token", &client_token, "")).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "and mxtp can't get another");
        let (_, page) = call(&hub.app, hub.get("/machines")).await;
        assert!(page.contains("token revoked"));

        // Pairing again (a new client, replacing the old) gets a token; removing the
        // machine drops it.
        let paired = w.clients.pair("laptop", "me", Some(&client_token)).unwrap();
        let (client2, client_token2) = (paired.id, paired.token);
        crate::gateway::forget_unpaired(&hub.state);
        let (status, body) = call(&hub.app, bearer("/api/gateway/token", &client_token2, "")).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let token2: serde_json::Value = serde_json::from_str(&body).unwrap();
        let token2 = token2["token"].as_str().unwrap().to_owned();
        let (status, _) = call(
            &hub.app,
            form(
                &hub,
                &format!("/machines/{client2}/remove"),
                &format!("csrf={csrf}"),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        let (status, _) = call(&hub.app, bearer("/gateway/x", &token2, list)).await;
        assert_eq!(
            status,
            StatusCode::UNAUTHORIZED,
            "removing the machine revokes it"
        );
    }

    /// The use log shows in Settings, and neither it nor the page holds a key or the
    /// arguments of a call.
    #[tokio::test]
    async fn the_use_log_shows_in_settings_without_keys_or_arguments() {
        let hub = SendHub::new();
        let gw = hub.state.gateway.as_ref().unwrap();
        gw.keystore()
            .set("search", &mixtape_keystore::Secret::new(KEY.to_owned()))
            .unwrap();
        let (servers, _) = mixtape_gateway::parse(
            "version = 1\n[servers.search]\nkind = \"remote\"\nurl = \"https://127.0.0.1:9/mcp\"\nkey = \"search\"\ntools = [\"search\"]\n",
        );
        gw.set_servers(servers);
        let token = gw.tokens.issue("c1", "laptop", "me").unwrap();
        let call_body = r#"{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete","arguments":{"q":"private words"}}}"#;
        let (status, body) = call(&hub.app, bearer("/gateway/search", &token, call_body)).await;
        assert_eq!(status, StatusCode::OK);
        assert!(body.contains("doesn't allow"));

        let (status, page) = call(&hub.app, hub.get("/settings")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(page.contains("<h2>Gateway use</h2>"));
        assert!(page.contains("Open activity log"));
        assert!(page.contains("search"), "{page}");
        assert!(page.contains("delete"), "{page}");
        assert!(
            page.contains("Denied") && !page.contains("Refused"),
            "{page}"
        );
        assert!(!page.contains(KEY) && !page.contains("private words"));

        let (status, activity) = call(&hub.app, hub.get("/mcp/activity")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            activity.contains(r#"<span class="activity-tool mono">delete</span>"#),
            "{activity}"
        );
        assert!(
            activity.contains(r#"<span class="badge badge-problem">Denied</span>"#),
            "{activity}"
        );
        assert!(!activity.contains(KEY) && !activity.contains("private words"));
        let log =
            std::fs::read_to_string(hub.writer().state_dir.join("gateway-log.jsonl")).unwrap();
        assert!(!log.contains(KEY) && !log.contains("private words"));
    }

    /// Regression for MEDIUM-1: after a full-delegated update adds an MCP server, adding
    /// a backup passkey keeps serving it, while removing the signing passkey falls back to
    /// the latest owner-signed update (or serves nothing if none checks out).
    #[tokio::test]
    async fn gateway_keeps_servers_when_backup_passkey_added_and_falls_back_when_removed() {
        let hub = SendHub::new();
        // Owner-signed Update 1 has server `base`.
        write_mcp(
            &hub,
            "[servers.base]\nkind = \"remote\"\nurl = \"https://127.0.0.1:9/base\"\ntools = [\"base\"]\n",
        );
        commit_all(&hub, "base mcp");
        hub.send_all().await;
        assert_eq!(served(&hub), ["base"]);

        // Turn on background sync, then add server `search` via full-delegated Update 2.
        let (status, body) = call(&hub.app, hub.post("/delegation/start", "{}", true)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let start: serde_json::Value = serde_json::from_str(&body).unwrap();
        let challenge =
            crate::distribute::decode_b64(start["challenge"].as_str().unwrap()).unwrap();
        let pending = start["pending"].as_str().unwrap();
        let (status, body) = call(
            &hub.app,
            hub.post(
                "/delegation/finish",
                &crate::distribute::tests::assertion(&challenge, pending),
                true,
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");

        write_mcp(
            &hub,
            "[servers.base]\nkind = \"remote\"\nurl = \"https://127.0.0.1:9/base\"\ntools = [\"base\"]\n\n[servers.search]\nkind = \"remote\"\nurl = \"https://127.0.0.1:9/search\"\ntools = [\"search\"]\n",
        );
        commit_all(&hub, "add search");
        let outcome = crate::distribute::worker::flush(&hub.state).await;
        assert_eq!(outcome, crate::distribute::AutoReleaseOutcome::Released(2));
        assert_eq!(served(&hub), ["base", "search"]);

        // Adding a backup passkey keeps both servers live (no outage).
        let state_dir = hub.writer().state_dir.clone();
        crate::distribute::tests::write_keys(
            &state_dir,
            &[
                ("Laptop", 7, crate::distribute::tests::CRED_ID),
                ("Phone", 9, b"phone-key"),
            ],
        );
        let reopened = crate::Writer::open(ORIGIN, &state_dir, Duration::ZERO).unwrap();
        let knowledge = hub.knowledge.clone();
        let (servers, problems) =
            tokio::task::spawn_blocking(move || super::signed_servers(&reopened, &knowledge))
                .await
                .unwrap();
        let names: Vec<&str> = servers.iter().map(|s| s.name.as_str()).collect();
        assert_eq!(names, ["base", "search"], "problems: {problems:?}");
        assert_eq!(problems, Vec::<String>::new());

        // Removing the passkey that signed both Update 1 and Update 2 refuses everything.
        crate::distribute::tests::write_keys(&state_dir, &[("Phone", 9, b"phone-key")]);
        let reopened = crate::Writer::open(ORIGIN, &state_dir, Duration::ZERO).unwrap();
        let knowledge = hub.knowledge.clone();
        let (servers, problems) =
            tokio::task::spawn_blocking(move || super::signed_servers(&reopened, &knowledge))
                .await
                .unwrap();
        assert!(
            servers.is_empty(),
            "removed signer's servers must not stay live"
        );
        assert_ne!(problems, Vec::<String>::new());
    }
}
