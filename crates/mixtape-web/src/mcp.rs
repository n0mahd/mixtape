//! The MCP page: the servers in `<knowledge>/mcp.toml` with where each is set up (from the
//! machines' reports), the servers agents on the hub's machine have outside Mixtape, and the
//! form that adds, edits, removes or brings one in.
//!
//! Every change is one commit of `mcp.toml` through `crate::change` (passkey session, CSRF,
//! git lock, clean path), and Save sends like other Knowledge edits. Values are checked by
//! `mixtape_fs::mcp::check_server` before anything is written: one that looks like a key is
//! refused with `mixtape_core::catalog::secret::REFUSAL`, and no value is ever repeated in a
//! refusal. Outside servers that hold a key carry no values at all
//! (`mixtape_harness::mcp::Found`), so none can reach this page.

use std::collections::BTreeMap;
use std::path::PathBuf;

use askama::Template;
use axum::Form;
use axum::extract::{Path, Query, State};
use axum::http::HeaderMap;
use axum::response::{Html, IntoResponse, Response};
use mixtape_core::catalog::MCP_FILE;
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::catalog::mcp::{
    GatewayMode, HarnessFilter, LocalServer, UNIFIED_GATEWAY_ENTRY, paths_in,
};
use mixtape_core::catalog::mcp_gateway::{EnvValue, GatewayKind, GatewayServer, KeyHeader};
use mixtape_core::catalog::secret::{
    HIDDEN, key_like_name, looks_secret, mask_command, secret_env,
};
use mixtape_core::distribution::{OutsideMcpReport, OutsideMcpTransport, redact_mcp_url};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_fs::mcp::{
    McpEdit, McpEditKind, OutsideServer, RemoteAuth, ServerInput, suggest_mcp_slug,
};

use crate::change::{ChangeError, Owner, RepoChange, respond};
use crate::review::{escaped, quoted};
use crate::views::Page;
use crate::{AppError, AppState, ListQuery};

/// The agents Mixtape writes MCP servers for (decision 0055 + T3 Code + Claude Desktop).
pub(crate) const MCP_AGENTS: [HarnessKind; 7] = [
    HarnessKind::ClaudeCode,
    HarnessKind::ClaudeDesktop,
    HarnessKind::Codex,
    HarnessKind::OpenCode,
    HarnessKind::Pi,
    HarnessKind::Antigravity,
    HarnessKind::T3,
];

const ST_OK: &str = r#"<svg class="st-icon" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="6"/><path d="M3.3 6.2 5.1 8l3.6-4" fill="none" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/></svg>"#;
const ST_SKIPPED: &str = r#"<svg class="st-icon" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="6"/><path d="M3.5 6h5" fill="none" stroke-width="1.6" stroke-linecap="round"/></svg>"#;
const ST_WARN: &str = r#"<svg class="st-icon" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="6"/><path d="M6 3.1v3.6M6 8.9v.05" fill="none" stroke-width="1.7" stroke-linecap="round"/></svg>"#;
const ST_WAIT: &str = r#"<svg class="st-icon" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="5" fill="none" stroke-width="1.4" stroke-dasharray="2.3 1.7"/></svg>"#;
const ST_OFF: &str = r#"<svg class="st-icon" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="5.1" fill="none" stroke-width="1.2"/></svg>"#;
const K_LOCAL: &str = r#"<svg class="kind-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="18" height="12" x="3" y="4" rx="1"/><path d="M2 20h20"/></svg>"#;
const KEY: &str = r#"<svg class="chip-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2.586 17.414A2 2 0 0 0 2 18.828V21a1 1 0 0 0 1 1h3a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h1a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h.172a2 2 0 0 0 1.414-.586l.814-.814a6.5 6.5 0 1 0-4-4z"/><circle cx="16.5" cy="7.5" r=".5" fill="currentColor"/></svg>"#;

/// The agents mxtp can point at the hub's gateway in per-server mode: Claude Code's
/// `headersHelper`, `OpenCode`'s `{file:}`, Pi's `!cmd`, and Claude Desktop's local
/// `mxtp mcp-stdio` bridge. Codex, Antigravity, and T3 Code reach the gateway in unified mode.
pub(crate) const GATEWAY_AGENTS: [HarnessKind; 4] = [
    HarnessKind::ClaudeCode,
    HarnessKind::ClaudeDesktop,
    HarnessKind::OpenCode,
    HarnessKind::Pi,
];

const K_HUB: &str = r#"<svg class="kind-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="20" height="8" x="2" y="2" rx="1"/><rect width="20" height="8" x="2" y="14" rx="1"/><path d="M6 6h.01M6 18h.01"/></svg>"#;
const K_REMOTE: &str = r#"<svg class="kind-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="M2 12h20M12 2a15.3 15.3 0 0 1 0 20M12 2a15.3 15.3 0 0 0 0 20"/></svg>"#;

/// Shown for a remote server outside Mixtape that holds no key.
pub(crate) const REMOTE_BY_HAND: &str =
    "Stays here: add it with Add a server (Remote) using its URL.";

/// One agent column or mark.
#[derive(Clone, Debug)]
pub(crate) struct Agent {
    pub id: &'static str,
    pub name: &'static str,
    pub icon: &'static str,
}

pub(crate) fn agent(kind: HarnessKind) -> Agent {
    Agent {
        id: kind.id(),
        name: kind.display_name(),
        icon: crate::assets::agent_mark(kind),
    }
}

/// One cell of a server's grid.
#[derive(Clone, Debug)]
pub(crate) struct Cell {
    /// `ok`, `skipped`, `warn`, `off`, `wait` or `none`.
    pub class: &'static str,
    pub icon: &'static str,
    pub words: String,
}

#[derive(Clone, Debug)]
pub(crate) struct GridRow {
    pub machine: String,
    pub hub: bool,
    pub cells: Vec<Cell>,
}

#[derive(Clone, Debug)]
pub(crate) struct ServerRow {
    pub name: String,
    pub description: String,
    pub runs: String,
    /// Name and value, the value hidden when it looks like a key.
    pub env: Vec<(String, String)>,
    pub needs: String,
    pub machines: String,
    /// True when the server runs on all paired machines (`machines` unscoped) yet at least
    /// one paired machine skipped it because a `requires` path is missing.
    pub suggest_machine_scope: bool,
    /// `all`, `only` or `except`.
    pub mode: &'static str,
    pub marks: Vec<Agent>,
    pub meta: String,
    pub flag: String,
    pub grid: Vec<GridRow>,
    pub notes: Vec<String>,
}

#[allow(clippy::struct_excessive_bools)]
#[derive(Clone, Debug)]
pub(crate) struct OutsideRow {
    /// Stable `[keep]` key (`mcp:<agent>:<file>#<name>`).
    pub key: String,
    pub agent: Agent,
    pub name: String,
    pub machine: String,
    pub file: String,
    /// `"Local"` or `"Remote"`.
    pub transport: &'static str,
    pub is_remote: bool,
    pub shown: String,
    pub env_names: Vec<String>,
    /// Why it can't be brought in with 1 click; empty when it can.
    pub stays: String,
    /// Manual cleanup guidance when Mixtape imports the server without editing the agent file.
    pub manual_cleanup: String,
    /// It holds a key that Bring in can move into the hub's keystore.
    pub keyed: bool,
    /// It has no secrets and validates for 1-click import (stdio or remote URL).
    pub importable_keyless: bool,
    /// Prefilled `/mcp/new?...` URL when a server needs guided config + secret entry.
    pub guided_url: String,
    pub also_in_mixtape: bool,
}

/// One outside MCP server reported by another paired machine (`HarnessReport::mcp_outside`).
#[allow(clippy::struct_excessive_bools)]
#[derive(Clone, Debug)]
pub(crate) struct RemoteOutsideRow {
    /// Machine-scoped `[keep]` key (`mcp:<machine-lower>:<agent>:<config>#<name>`).
    pub keep_key: String,
    /// Client-reported key (`mcp:<agent>:<config>#<name>`), used to match the report on import.
    pub report_key: String,
    pub machine: String,
    pub agent: Agent,
    pub name: String,
    /// `"Local"`, `"Remote (HTTP)"`, or `"Remote (SSE)"`.
    pub transport: &'static str,
    /// Wire transport kind (`stdio`, `http`, or `sse`), preserved for the admin API.
    pub transport_kind: OutsideMcpTransport,
    pub is_remote_url: bool,
    pub target: String,
    pub config: String,
    pub has_secrets: bool,
    pub secret_env_keys: Vec<String>,
    pub cleanup_notice: String,
    pub also_in_mixtape: bool,
    /// Keyless `stdio` or keyless `http`/`sse` URL that validates for 1-click import.
    pub importable_keyless: bool,
    /// Keyed `http`/`sse` URL that supports 1-click non-secret config import → `#key-<name>`.
    pub importable_keyed_url: bool,
    /// Prefilled `/mcp/new?...` URL when guided setup is needed (e.g. remote keyed stdio).
    pub guided_url: String,
    /// Validation/stay note when not directly 1-click importable.
    pub stays: String,
}

/// A hub or remote server.
#[derive(Clone, Debug)]
pub(crate) struct GatewayRow {
    pub name: String,
    pub description: String,
    /// `Hub` or `Remote`.
    pub kind: &'static str,
    pub kind_icon: &'static str,
    /// The command the hub runs, or the URL it forwards to.
    pub runs: String,
    /// Plain env values of a hub command (keys are listed in `keys`, by name).
    pub env: Vec<(String, String)>,
    /// Key names and whether each is set.
    pub keys: Vec<(String, bool)>,
    pub tools: String,
    pub approve: String,
    pub is_oauth: bool,
    pub health_label: &'static str,
    pub health_class: &'static str,
    pub tool_count: usize,
    pub machines: String,
    pub mode: &'static str,
    pub marks: Vec<Agent>,
    pub flag: String,
    pub grid: Vec<GridRow>,
}

/// One pending tool approval shown at the top of `/mcp`.
#[derive(Clone, Debug)]
pub(crate) struct PendingApprovalRow {
    pub id: String,
    pub machine: String,
    pub server: String,
    pub tool: String,
    pub expires: String,
}

/// A key in the hub's keystore, or one `mcp.toml` names that isn't set yet.
#[derive(Clone, Debug)]
pub(crate) struct KeyRow {
    pub name: String,
    pub set: bool,
    pub used_by: Vec<String>,
}

impl KeyRow {
    /// Short secondary note shown under the secret's name when informative.
    /// Omits repeating the name when a single server shares the exact same identifier.
    pub(crate) fn usage_note(&self) -> String {
        if self.used_by.is_empty() {
            "Not used by any server".to_owned()
        } else if self.used_by.len() == 1 && self.used_by[0] == self.name {
            String::new()
        } else {
            format!("Used by {}", self.used_by.join(", "))
        }
    }
}

pub(crate) struct McpView {
    pub servers: Vec<ServerRow>,
    pub gateway: Vec<GatewayRow>,
    pub pending_approvals: Vec<PendingApprovalRow>,
    pub meta_url: String,
    pub keys: Vec<KeyRow>,
    /// The line after a key action.
    pub key_flash: String,
    pub outside: Vec<OutsideRow>,
    pub remote_outside: Vec<RemoteOutsideRow>,
    pub problems: Vec<String>,
    pub agents: Vec<Agent>,
    pub base: String,
    pub machines: usize,
    pub st_ok: &'static str,
    pub st_skipped: &'static str,
    pub st_warn: &'static str,
    pub st_wait: &'static str,
    pub st_off: &'static str,
    pub unified_gateway: bool,
    pub k_local: &'static str,
    /// What a hub-run server can reach, on its "Hub" mark.
    pub hub_reach: &'static str,
    pub key: &'static str,
    pub all_agents: &'static str,
}

#[derive(Template)]
#[template(path = "mcp.html")]
pub(crate) struct McpPage {
    pub page: Page,
    pub v: McpView,
}

/// One checkbox of the form's agent list.
pub(crate) struct AgentChoice {
    pub agent: Agent,
    pub checked: bool,
}

/// One checkbox of the form's machine list.
pub(crate) struct MachineChoice {
    pub name: String,
    pub checked: bool,
    pub paired: bool,
}

/// One stored or referenced secret for the Remote dropdown and Hub helper chips.
pub(crate) struct SecretChoice {
    pub name: String,
    pub set: bool,
}

#[allow(clippy::struct_excessive_bools)]
pub(crate) struct FormView {
    /// The server's name before this edit; empty for a new one.
    pub old: String,
    /// `"local"`, `"remote"`, or `"hub"`.
    pub kind: String,
    pub name: String,
    pub description: String,
    pub command: String,
    pub args: String,
    pub env: String,
    pub requires: String,
    pub url: String,
    /// `"none"`, `"key"`, or `"oauth2"`.
    pub auth_mode: String,
    pub key_select: String,
    pub key_custom: String,
    /// `"bearer"` or `"custom"`.
    pub header_mode: String,
    pub header_name: String,
    pub oauth_token_key: String,
    pub oauth_scopes: String,
    pub oauth_client_id: String,
    pub oauth_client_secret: String,
    pub oauth_authorize_url: String,
    pub oauth_token_url: String,
    pub has_oauth_overrides: bool,
    pub network: bool,
    pub tools: String,
    pub approve_tools: String,
    pub approve_destructive: bool,
    pub has_gateway_policy: bool,
    pub secrets: Vec<SecretChoice>,
    pub mode: String,
    pub agents: Vec<AgentChoice>,
    pub machines_mode: String,
    pub machines: Vec<MachineChoice>,
    pub machines_extra: String,
    pub base: String,
    pub error: String,
}

#[derive(Template)]
#[template(path = "mcp_form.html")]
pub(crate) struct McpFormPage {
    pub page: Page,
    pub f: FormView,
    pub send_on_save: bool,
}

pub(crate) fn mcp_path(s: &AppState) -> PathBuf {
    s.sources.knowledge.join(MCP_FILE)
}

/// `mcp.toml` as it stands, and the hash the forms carry so a stale page can't overwrite a
/// newer file.
pub(crate) fn current(s: &AppState) -> (String, String) {
    let text = std::fs::read_to_string(mcp_path(s)).unwrap_or_default();
    let hash = mixtape_fs::edit::content_hash(&text);
    (text, hash)
}

/// The command and its arguments as the check page shows them: each quoted, with control
/// and direction-changing characters escaped, a key-like argument hidden.
fn runs(server: &LocalServer) -> String {
    std::iter::once(quoted(&server.command))
        .chain(
            mask_command(Some(&server.command), &server.args)
                .iter()
                .map(|a| {
                    if a.contains(HIDDEN) {
                        a.clone()
                    } else {
                        quoted(a)
                    }
                }),
        )
        .collect::<Vec<_>>()
        .join(" ")
}

fn env_shown(env: &BTreeMap<String, String>) -> Vec<(String, String)> {
    env.iter()
        .map(|(k, v)| {
            let shown = if secret_env(k, v) {
                HIDDEN.to_owned()
            } else {
                quoted(v)
            };
            (k.clone(), shown)
        })
        .collect()
}

fn mode_and_marks(server: &LocalServer) -> (&'static str, Vec<Agent>) {
    match &server.harnesses {
        None => ("all", Vec::new()),
        Some(HarnessFilter::Only(l)) => ("only", l.iter().copied().map(agent).collect()),
        Some(HarnessFilter::Except(l)) => ("except", l.iter().copied().map(agent).collect()),
    }
}

/// Where `server` is set up, one row per paired login, from its last report.
fn grid(
    name: &str,
    is_gateway: bool,
    allows_machine: &dyn Fn(&str) -> bool,
    wants: &dyn Fn(HarnessKind) -> bool,
    clients: &[crate::clients::Client],
    hub: &str,
) -> Vec<GridRow> {
    let many: BTreeMap<&str, usize> = clients.iter().fold(BTreeMap::new(), |mut m, c| {
        *m.entry(c.machine.as_str()).or_default() += 1;
        m
    });
    clients
        .iter()
        .map(|c| {
            let machine = if many[c.machine.as_str()] > 1 {
                format!("{} · {}", c.machine, c.user)
            } else {
                c.machine.clone()
            };
            let machine_ok = allows_machine(&c.machine);
            let cells = MCP_AGENTS
                .iter()
                .map(|&kind| {
                    let agent_name = kind.display_name();
                    let cell = |class, icon, words: &str| Cell {
                        class,
                        icon,
                        words: format!("{agent_name} on {}: {words}", c.machine),
                    };
                    let Some(report) = &c.report else {
                        return cell("none", "", "no report yet");
                    };
                    let Some(h) = report.harnesses.iter().find(|h| h.kind == kind) else {
                        return cell("none", "", "not set up here");
                    };
                    let has_entry = h
                        .mcp_servers
                        .iter()
                        .any(|n| n == name || (is_gateway && n == UNIFIED_GATEWAY_ENTRY));
                    if !h.present {
                        cell("none", "", "not set up here")
                    } else if !machine_ok {
                        cell("off", ST_OFF, "not for this machine")
                    } else if !wants(kind) {
                        cell("off", ST_OFF, "not for this agent")
                    } else if report.mcp_skipped.iter().any(|n| n == name) {
                        cell("skipped", ST_SKIPPED, "skipped: needs a missing file")
                    } else if h.mcp_by_hand.iter().any(|n| n == name) {
                        cell("warn", ST_WARN, "also set up by hand")
                    } else if has_entry {
                        cell("ok", ST_OK, "on")
                    } else {
                        cell("wait", ST_WAIT, "not there yet")
                    }
                })
                .collect();
            GridRow {
                hub: c.machine == hub,
                machine,
                cells,
            }
        })
        .collect()
}

/// Builds a safe, secret-free prefilled `/mcp/new?...` URL for guided import & key setup.
fn guided_new_url(
    kind: &str,
    name: &str,
    url: Option<&str>,
    command: Option<&str>,
    secret_keys: &[String],
    has_secrets: bool,
    machine: Option<&str>,
) -> String {
    let mut ser = form_urlencoded::Serializer::new(String::new());
    ser.append_pair("kind", kind);
    if !name.is_empty() && !looks_secret(name) {
        ser.append_pair("name", name);
    }
    if kind == "remote" {
        if let Some(u) = url
            .and_then(|raw| redact_mcp_url(raw).url)
            .filter(|u| !u.contains('…'))
        {
            ser.append_pair("url", &u);
        }
        if has_secrets {
            ser.append_pair("auth", "key");
            if !name.is_empty() && !looks_secret(name) {
                ser.append_pair("secret_key", name);
            }
            if secret_keys.len() == 1 && !secret_keys[0].eq_ignore_ascii_case("authorization") {
                ser.append_pair("header", &secret_keys[0]);
            }
        }
    } else {
        if let Some(cmd) = command.filter(|c| !c.is_empty() && !looks_secret(c)) {
            ser.append_pair("command", cmd);
        }
        if has_secrets
            && let Some(env_key) = secret_keys.first().filter(|k| {
                !k.is_empty()
                    && !key_like_name(k)
                    && !looks_secret(k)
                    && mixtape_core::catalog::mcp_gateway::is_env_name(k)
            })
        {
            ser.append_pair("secret_env", env_key);
        }
        if let Some(m) = machine.filter(|m| !m.is_empty() && !looks_secret(m)) {
            ser.append_pair("machine", m);
        }
    }
    format!("/mcp/new?{}", ser.finish())
}

/// The servers agents on the hub's own machine have outside Mixtape.
#[allow(clippy::too_many_lines)]
fn outside_rows(
    s: &AppState,
    snap: &crate::views::Snapshot,
    hub: &str,
    names: &[&str],
) -> Vec<OutsideRow> {
    let home = s.sources.home.to_string_lossy().into_owned();
    let kept = &snap.catalog.placements.keep.items;
    mixtape_fs::mcp::scan_outside(&s.sources.home)
        .into_iter()
        .filter_map(|o: OutsideServer| {
            let key = format!("mcp:{}:{}#{}", o.kind.id(), o.file, o.found.name);
            if kept.contains(&key) {
                return None;
            }
            let suggested_name = if Slug::new(o.found.name.as_str()).is_ok() {
                o.found.name.clone()
            } else {
                suggest_mcp_slug(&o.found.name).unwrap_or_default()
            };
            let also_in_mixtape = names.contains(&o.found.name.as_str())
                || (!suggested_name.is_empty() && names.contains(&suggested_name.as_str()));
            let shown = if o.found.remote {
                o.found.shown.clone()
            } else {
                o.found
                    .shown
                    .split(' ')
                    .map(|w| home_relative(w, &home))
                    .collect::<Vec<_>>()
                    .join(" ")
            };
            let mut env_names: Vec<String> = o.found.env.keys().cloned().collect();
            for k in &o.found.secret_keys {
                if !env_names.contains(k) {
                    env_names.push(k.clone());
                }
            }
            let (keyed, manual_cleanup, importable_keyless, stays, guided_url) = if o.found.key_held
            {
                match crate::mcp_bring_key::movable(s, o.kind, &o.file, &o.found.name) {
                    Ok(cleanup) => (
                        true,
                        cleanup.unwrap_or_default(),
                        false,
                        String::new(),
                        String::new(),
                    ),
                    Err(why) => {
                        let guided = guided_new_url(
                            if o.found.remote { "remote" } else { "hub" },
                            &suggested_name,
                            o.found.url.as_deref(),
                            (!o.found.remote).then_some(shown.as_str()),
                            &o.found.secret_keys,
                            true,
                            None,
                        );
                        (
                            false,
                            String::new(),
                            false,
                            format!("Stays here: {why}"),
                            guided,
                        )
                    }
                }
            } else {
                match outside_edit(s, &o, None) {
                    Ok(_) => (false, String::new(), true, String::new(), String::new()),
                    Err(why) => {
                        let guided = guided_new_url(
                            if o.found.remote { "remote" } else { "local" },
                            &suggested_name,
                            o.found.url.as_deref(),
                            (!o.found.remote)
                                .then(|| home_relative(&o.found.command, &home))
                                .as_deref(),
                            &[],
                            false,
                            None,
                        );
                        (
                            false,
                            String::new(),
                            false,
                            format!("Stays here: {why}"),
                            guided,
                        )
                    }
                }
            };
            Some(OutsideRow {
                key,
                agent: agent(o.kind),
                also_in_mixtape,
                keyed,
                importable_keyless,
                manual_cleanup,
                stays,
                guided_url,
                name: o.found.name,
                machine: hub.to_owned(),
                file: o.file,
                transport: if o.found.remote { "Remote" } else { "Local" },
                is_remote: o.found.remote,
                shown,
                env_names,
            })
        })
        .collect()
}

/// Outside MCP servers reported by paired machines other than `hub`, secret-free and
/// excluding items left outside (`[keep]`).
#[allow(clippy::too_many_lines)]
pub(crate) fn remote_outside_rows(
    s: &AppState,
    snap: &crate::views::Snapshot,
    clients: &[crate::clients::Client],
    hub: &str,
    names: &[&str],
) -> Vec<RemoteOutsideRow> {
    let kept = &snap.catalog.placements.keep.items;
    let mut rows = Vec::new();
    let mut seen: std::collections::BTreeSet<(String, &'static str, String, String)> =
        std::collections::BTreeSet::new();
    for client in clients {
        if client.machine.eq_ignore_ascii_case(hub) {
            continue;
        }
        let Some(report) = client.report.as_ref() else {
            continue;
        };
        let machine_lower = client.machine.to_ascii_lowercase();
        for harness in &report.harnesses {
            for m in &harness.mcp_outside {
                let keep_key = format!(
                    "mcp:{machine_lower}:{}:{}#{}",
                    harness.kind.id(),
                    m.config,
                    m.name
                );
                if kept.contains(&keep_key) {
                    continue;
                }
                if !seen.insert((
                    machine_lower.clone(),
                    harness.kind.id(),
                    m.config.clone(),
                    m.name.clone(),
                )) {
                    continue;
                }
                let suggested_name = if Slug::new(m.name.as_str()).is_ok() {
                    m.name.clone()
                } else {
                    suggest_mcp_slug(&m.name).unwrap_or_default()
                };
                let also_in_mixtape = names.contains(&m.name.as_str())
                    || (!suggested_name.is_empty() && names.contains(&suggested_name.as_str()));
                let transport = match m.transport {
                    OutsideMcpTransport::Stdio => "Local",
                    OutsideMcpTransport::Http => "Remote (HTTP)",
                    OutsideMcpTransport::Sse => "Remote (SSE)",
                };
                let (importable_keyless, importable_keyed_url, stays, guided_url) =
                    if !m.has_secrets {
                        match remote_outside_edit(s, &client.machine, m, true, false, None) {
                            Ok(_) => (true, false, String::new(), String::new()),
                            Err(why) => {
                                let guided = guided_new_url(
                                    if m.transport.is_remote() {
                                        "remote"
                                    } else {
                                        "local"
                                    },
                                    &suggested_name,
                                    m.url.as_deref(),
                                    (!m.transport.is_remote()).then_some(m.command.as_str()),
                                    &[],
                                    false,
                                    Some(&client.machine),
                                );
                                (false, false, format!("Stays here: {why}"), guided)
                            }
                        }
                    } else if m.transport.is_remote()
                        && remote_outside_edit(s, &client.machine, m, false, true, None).is_ok()
                    {
                        (false, true, String::new(), String::new())
                    } else {
                        let guided = guided_new_url(
                            if m.transport.is_remote() {
                                "remote"
                            } else {
                                "hub"
                            },
                            &suggested_name,
                            m.url.as_deref(),
                            (!m.transport.is_remote())
                                .then(|| m.target.split_whitespace().next().unwrap_or_default()),
                            &m.secret_env_keys,
                            true,
                            Some(&client.machine),
                        );
                        (false, false, String::new(), guided)
                    };
                let cleanup_notice = m.cleanup_notice.as_deref().map_or_else(
                    || mixtape_fs::mcp::outside_cleanup_notice(harness.kind, &m.config, &m.name),
                    |n| n.replace('`', ""),
                );
                let report_key = if m.key.is_empty() {
                    format!("mcp:{}:{}#{}", harness.kind.id(), m.config, m.name)
                } else {
                    m.key.clone()
                };
                rows.push(RemoteOutsideRow {
                    keep_key,
                    report_key,
                    machine: client.machine.clone(),
                    agent: agent(harness.kind),
                    name: m.name.clone(),
                    transport,
                    transport_kind: m.transport,
                    is_remote_url: m.transport.is_remote(),
                    target: m.target.clone(),
                    config: m.config.clone(),
                    has_secrets: m.has_secrets,
                    secret_env_keys: m.secret_env_keys.clone(),
                    cleanup_notice,
                    also_in_mixtape,
                    importable_keyless,
                    importable_keyed_url,
                    guided_url,
                    stays,
                });
            }
        }
    }
    rows.sort_by(|a, b| {
        (
            a.machine.to_ascii_lowercase(),
            a.agent.name,
            a.name.as_str(),
        )
            .cmp(&(
                b.machine.to_ascii_lowercase(),
                b.agent.name,
                b.name.as_str(),
            ))
    });
    rows
}

fn machine_count(clients: &[crate::clients::Client]) -> usize {
    let mut m: Vec<&str> = clients.iter().map(|c| c.machine.as_str()).collect();
    m.sort_unstable();
    m.dedup();
    m.len()
}

#[allow(clippy::too_many_lines)]
pub(crate) fn view(
    s: &AppState,
    snap: &crate::views::Snapshot,
    hub: &str,
    signed_in: bool,
) -> McpView {
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    let servers: Vec<ServerRow> = snap
        .catalog
        .mcp_servers
        .iter()
        .map(|sv| {
            let (mode, marks) = mode_and_marks(sv);
            let grid = grid(
                sv.name.as_str(),
                false,
                &|m| sv.allows_machine(m),
                &|k| sv.wants(k),
                &clients,
                hub,
            );
            let mut skipped_on: Vec<&str> = Vec::new();
            for c in &clients {
                if sv.allows_machine(&c.machine)
                    && c.report
                        .as_ref()
                        .is_some_and(|r| r.mcp_skipped.iter().any(|n| n == sv.name.as_str()))
                    && !skipped_on
                        .iter()
                        .any(|m| m.eq_ignore_ascii_case(&c.machine))
                {
                    skipped_on.push(c.machine.as_str());
                }
            }
            let by_hand: Vec<String> = clients
                .iter()
                .flat_map(|c| {
                    c.report.iter().flat_map(move |r| {
                        r.harnesses
                            .iter()
                            .filter(|h| h.mcp_by_hand.iter().any(|n| n == sv.name.as_str()))
                            .map(move |h| {
                                format!("{} · also set up by hand in {}", c.machine, h.kind)
                            })
                    })
                })
                .collect();
            ServerRow {
                name: sv.name.to_string(),
                description: escaped(sv.description.as_deref().unwrap_or_default(), false),
                runs: runs(sv),
                env: env_shown(&sv.env),
                needs: sv
                    .requires
                    .iter()
                    .map(|r| quoted(r))
                    .collect::<Vec<_>>()
                    .join(", "),
                machines: sv.machines.as_ref().map_or_else(
                    || "All paired".to_owned(),
                    |l| l.iter().cloned().collect::<Vec<_>>().join(", "),
                ),
                suggest_machine_scope: sv.machines.is_none() && !skipped_on.is_empty(),
                mode,
                marks,
                meta: if skipped_on.is_empty() {
                    String::new()
                } else {
                    format!("{} skipped", skipped_on.join(", "))
                },
                flag: if by_hand.is_empty() {
                    String::new()
                } else {
                    "Also set up by hand".to_owned()
                },
                grid,
                notes: by_hand,
            }
        })
        .collect();
    let gateway_mode = snap.catalog.mcp_gateway_mode;
    let (gateway, keys) = gateway_rows(s, &snap.catalog.mcp_gateway, gateway_mode, &clients, hub);
    let names: Vec<&str> = servers
        .iter()
        .map(|r| r.name.as_str())
        .chain(gateway.iter().map(|r| r.name.as_str()))
        .collect();
    // What the hub's own agents hold is shown only with a passkey session.
    // Remote machines' outside MCP entries are already secret-free in clients.json.
    let outside = if signed_in {
        outside_rows(s, snap, hub, &names)
    } else {
        Vec::new()
    };
    let remote_outside = remote_outside_rows(s, snap, &clients, hub, &names);
    let problems = snap
        .catalog
        .problems
        .iter()
        .filter(|p| p.path.ends_with(MCP_FILE))
        .map(|p| p.message.clone())
        .collect();
    let machines = machine_count(&clients);
    let pending_approvals: Vec<PendingApprovalRow> = s.gateway.as_ref().map_or_default(|gw| {
        gw.approvals
            .list_pending()
            .into_iter()
            .map(|r| PendingApprovalRow {
                id: r.id,
                machine: r.machine,
                server: r.server,
                tool: r.tool,
                expires: crate::edit::when(r.expires_at),
            })
            .collect()
    });
    let meta_url = s
        .writer
        .as_ref()
        .map_or_default(|w| format!("{}/gateway/all", w.origin().trim_end_matches('/')));
    McpView {
        servers,
        gateway,
        pending_approvals,
        meta_url,
        keys,
        key_flash: String::new(),
        outside,
        remote_outside,
        problems,
        agents: MCP_AGENTS.iter().copied().map(agent).collect(),
        base: current(s).1,
        machines,
        st_ok: ST_OK,
        st_skipped: ST_SKIPPED,
        st_warn: ST_WARN,
        st_wait: ST_WAIT,
        st_off: ST_OFF,
        unified_gateway: gateway_mode == GatewayMode::Unified,
        k_local: K_LOCAL,
        hub_reach: crate::review::mcp::HUB_REACH,
        key: KEY,
        all_agents: crate::assets::all_agents_mark(),
    }
}

/// The hub and remote servers, and every key: those in the keystore and those `mcp.toml`
/// names. Names only; no key is read.
#[allow(clippy::too_many_lines)]
fn gateway_rows(
    s: &AppState,
    servers: &[GatewayServer],
    gateway_mode: GatewayMode,
    clients: &[crate::clients::Client],
    hub: &str,
) -> (Vec<GatewayRow>, Vec<KeyRow>) {
    let stored: Vec<String> = s
        .gateway
        .as_ref()
        .and_then(|gw| gw.keystore().names().ok())
        .unwrap_or_default();
    // Hub-run servers start only walled off; on a hub that can't, none starts.
    let refusal = s.gateway.as_ref().map_or(
        mixtape_gateway::sandbox::Isolation::Missing.refusal(),
        |gw| gw.isolation().refusal(),
    );
    let rows = servers
        .iter()
        .map(|sv| {
            let (kind, kind_icon, runs, env) = match &sv.kind {
                GatewayKind::Hub {
                    command, args, env, ..
                } => {
                    let plain: BTreeMap<String, String> = env
                        .iter()
                        .filter_map(|(k, v)| match v {
                            EnvValue::Plain(p) => Some((k.clone(), p.clone())),
                            EnvValue::Secret(_) => None,
                        })
                        .collect();
                    let line = std::iter::once(quoted(command))
                        .chain(mask_command(Some(command), args).iter().map(|a| {
                            if a.contains(HIDDEN) {
                                a.clone()
                            } else {
                                quoted(a)
                            }
                        }))
                        .collect::<Vec<_>>()
                        .join(" ");
                    ("Hub", K_HUB, line, env_shown(&plain))
                }
                GatewayKind::Remote { url, .. } => ("Remote", K_REMOTE, quoted(url), Vec::new()),
            };
            let keys: Vec<(String, bool)> = sv
                .key_names()
                .into_iter()
                .map(|k| {
                    let set = stored.contains(&k);
                    (k, set)
                })
                .collect();
            let (mode, marks) = match &sv.harnesses {
                None => ("all", Vec::new()),
                Some(HarnessFilter::Only(l)) => ("only", l.iter().copied().map(agent).collect()),
                Some(HarnessFilter::Except(l)) => {
                    ("except", l.iter().copied().map(agent).collect())
                }
            };
            let list = |set: &Option<std::collections::BTreeSet<String>>, all: &str| {
                set.as_ref().map_or_else(
                    || all.to_owned(),
                    |l| l.iter().cloned().collect::<Vec<_>>().join(", "),
                )
            };
            let missing: Vec<&str> = keys
                .iter()
                .filter(|(_, set)| !set)
                .map(|(k, _)| k.as_str())
                .collect();
            let approve = if sv.approve_destructive && !sv.approve_tools.is_empty() {
                format!(
                    "Destructive tools + {}",
                    sv.approve_tools
                        .iter()
                        .cloned()
                        .collect::<Vec<_>>()
                        .join(", ")
                )
            } else if sv.approve_destructive {
                "Destructive tools".to_owned()
            } else if !sv.approve_tools.is_empty() {
                sv.approve_tools
                    .iter()
                    .cloned()
                    .collect::<Vec<_>>()
                    .join(", ")
            } else {
                String::new()
            };
            let cached = s
                .gateway
                .as_ref()
                .and_then(|gw| gw.catalog.snapshot(sv.name.as_str()));
            let (health_label, health_class, tool_count) = match cached {
                Some(c) => {
                    let cls = match c.health.status {
                        mixtape_gateway::catalog::HealthStatus::Healthy => "ok",
                        mixtape_gateway::catalog::HealthStatus::Unknown => "quiet",
                        _ => "warn",
                    };
                    (c.health.status.label(), cls, c.tools.len())
                }
                None => ("Not checked", "quiet", 0),
            };
            GatewayRow {
                name: sv.name.to_string(),
                description: escaped(sv.description.as_deref().unwrap_or_default(), false),
                kind,
                kind_icon,
                runs,
                env,
                tools: list(&sv.tools, "All"),
                approve,
                is_oauth: sv.is_oauth(),
                health_label,
                health_class,
                tool_count,
                machines: list(&sv.machines, "All paired"),
                mode,
                marks,
                flag: match (kind, refusal) {
                    ("Hub", Some(why)) => why.to_owned(),
                    _ if missing.is_empty() => String::new(),
                    _ => format!("Secret not set: {}", missing.join(", ")),
                },
                grid: grid(
                    sv.name.as_str(),
                    true,
                    &|m| sv.allows_machine(m),
                    &|k| {
                        sv.wants(k)
                            && (gateway_mode == GatewayMode::Unified || GATEWAY_AGENTS.contains(&k))
                    },
                    clients,
                    hub,
                ),
                keys,
            }
        })
        .collect::<Vec<_>>();
    let keys = key_rows(&stored, &rows);
    (rows, keys)
}

/// Every stored key, and every key a server names that isn't stored yet, with its users.
fn key_rows(stored: &[String], rows: &[GatewayRow]) -> Vec<KeyRow> {
    let mut keys: Vec<KeyRow> = stored
        .iter()
        .map(|n| KeyRow {
            name: n.clone(),
            set: true,
            used_by: Vec::new(),
        })
        .collect();
    for r in rows {
        for (k, set) in &r.keys {
            match keys.iter_mut().find(|row| &row.name == k) {
                Some(row) => row.used_by.push(r.name.clone()),
                None => keys.push(KeyRow {
                    name: k.clone(),
                    set: *set,
                    used_by: vec![r.name.clone()],
                }),
            }
        }
    }
    keys.sort_by(|a, b| a.name.cmp(&b.name));
    keys
}

#[derive(Debug, Default, serde::Deserialize)]
pub(crate) struct KeyQuery {
    #[serde(default)]
    key: String,
    #[serde(default)]
    name: String,
}

pub(crate) async fn page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ListQuery>,
    Query(k): Query<KeyQuery>,
) -> Result<Html<String>, AppError> {
    let snap = s.snapshot().await?;
    let mut page = s.page(&headers, "/mcp", "MCP", &snap, &Scope::Global, false);
    let mut v = view(&s, &snap, &page.hub, page.signed_in);
    v.key_flash = crate::mcp_keys::flash(&k.key, &k.name);
    let plural =
        |n: usize, one: &str, many: &str| format!("{n} {}", if n == 1 { one } else { many });
    page.totals = format!(
        "{} · {}",
        plural(v.servers.len() + v.gateway.len(), "server", "servers"),
        plural(v.machines, "machine", "machines")
    );
    q.apply(&mut page, &s);
    Ok(Html(McpPage { page, v }.render()?))
}

// ---------------------------------------------------------------- the form

#[derive(Debug, Default, serde::Deserialize)]
pub(crate) struct NewQuery {
    #[serde(default)]
    kind: String,
    #[serde(default)]
    name: String,
    #[serde(default)]
    url: String,
    #[serde(default)]
    command: String,
    #[serde(default)]
    auth: String,
    #[serde(default)]
    secret_key: String,
    #[serde(default)]
    header: String,
    #[serde(default)]
    secret_env: String,
    #[serde(default)]
    machine: String,
}

fn secret_choices(s: &AppState, snap: &crate::views::Snapshot) -> Vec<SecretChoice> {
    let stored: std::collections::BTreeSet<String> = s
        .gateway
        .as_ref()
        .and_then(|gw| gw.keystore().names().ok())
        .unwrap_or_default()
        .into_iter()
        .collect();
    let mut all = stored.clone();
    for sv in &snap.catalog.mcp_gateway {
        for k in sv.key_names() {
            all.insert(k);
        }
    }
    all.into_iter()
        .map(|name| {
            let set = stored.contains(&name);
            SecretChoice { name, set }
        })
        .collect()
}

fn machine_choices(
    s: &AppState,
    selected: Option<&std::collections::BTreeSet<String>>,
) -> Vec<MachineChoice> {
    let mut paired_by_lower: BTreeMap<String, String> = BTreeMap::new();
    if let Some(w) = &s.writer {
        for c in w.clients.list() {
            paired_by_lower
                .entry(c.machine.to_ascii_lowercase())
                .or_insert(c.machine);
        }
    }
    let mut out: Vec<MachineChoice> = paired_by_lower
        .iter()
        .map(|(lower, display)| MachineChoice {
            name: display.clone(),
            checked: selected.is_some_and(|sel| sel.contains(lower)),
            paired: true,
        })
        .collect();
    // Preserve any machine names already listed in mcp.toml that aren't currently paired.
    if let Some(sel) = selected {
        for m in sel {
            if !paired_by_lower.contains_key(m) {
                out.push(MachineChoice {
                    name: m.clone(),
                    checked: true,
                    paired: false,
                });
            }
        }
    }
    out
}

fn blank_form(s: &AppState, snap: &crate::views::Snapshot, kind: &str, base: String) -> FormView {
    let kind = match kind {
        "remote" | "hub" => kind,
        _ => "local",
    };
    FormView {
        old: String::new(),
        kind: kind.to_owned(),
        name: String::new(),
        description: String::new(),
        command: String::new(),
        args: String::new(),
        env: String::new(),
        requires: String::new(),
        url: String::new(),
        auth_mode: "none".to_owned(),
        key_select: String::new(),
        key_custom: String::new(),
        header_mode: "bearer".to_owned(),
        header_name: String::new(),
        oauth_token_key: String::new(),
        oauth_scopes: String::new(),
        oauth_client_id: String::new(),
        oauth_client_secret: String::new(),
        oauth_authorize_url: String::new(),
        oauth_token_url: String::new(),
        has_oauth_overrides: false,
        network: true,
        tools: String::new(),
        approve_tools: String::new(),
        approve_destructive: false,
        has_gateway_policy: false,
        secrets: secret_choices(s, snap),
        mode: "all".to_owned(),
        agents: MCP_AGENTS
            .iter()
            .map(|&k| AgentChoice {
                agent: agent(k),
                checked: false,
            })
            .collect(),
        machines_mode: "all".to_owned(),
        machines: machine_choices(s, None),
        machines_extra: String::new(),
        base,
        error: String::new(),
    }
}

fn apply_harnesses(f: &mut FormView, harnesses: Option<&HarnessFilter>) {
    let (mode, marks): (&'static str, Vec<Agent>) = match harnesses {
        None => ("all", Vec::new()),
        Some(HarnessFilter::Only(l)) => ("only", l.iter().copied().map(agent).collect()),
        Some(HarnessFilter::Except(l)) => ("except", l.iter().copied().map(agent).collect()),
    };
    mode.clone_into(&mut f.mode);
    for c in &mut f.agents {
        c.checked = marks.iter().any(|m| m.id == c.agent.id);
    }
}

fn apply_machines(
    f: &mut FormView,
    s: &AppState,
    machines: Option<&std::collections::BTreeSet<String>>,
) {
    if machines.is_some() { "only" } else { "all" }.clone_into(&mut f.machines_mode);
    f.machines = machine_choices(s, machines);
}

async fn show_form(
    s: &AppState,
    headers: &HeaderMap,
    f: FormView,
    title: &str,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let mut page = s.page(headers, "/mcp", title, &snap, &Scope::Global, false);
    "MCP server".clone_into(&mut page.totals);
    let send_on_save = s.writer.is_some();
    Ok(Html(
        McpFormPage {
            page,
            f,
            send_on_save,
        }
        .render()?,
    )
    .into_response())
}

pub(crate) async fn new_form(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<NewQuery>,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let mut f = blank_form(&s, &snap, &q.kind, current(&s).1);
    let safe_name = q.name.trim();
    if !safe_name.is_empty() && !looks_secret(safe_name) && Slug::new(safe_name).is_ok() {
        f.name = safe_name.to_owned();
    }
    if f.kind == "remote" {
        if let Some(u) = redact_mcp_url(&q.url).url {
            f.url = u;
        }
        if q.auth.trim() == "key" || !q.secret_key.trim().is_empty() {
            "key".clone_into(&mut f.auth_mode);
            let raw_key = q.secret_key.trim();
            let key_name = if !raw_key.is_empty()
                && !looks_secret(raw_key)
                && mixtape_core::catalog::mcp_gateway::valid_key_name(raw_key)
            {
                raw_key.to_owned()
            } else {
                f.name.clone()
            };
            if !key_name.is_empty() {
                if f.secrets.iter().any(|sec| sec.name == key_name) {
                    f.key_select = key_name;
                } else {
                    "__custom__".clone_into(&mut f.key_select);
                    f.key_custom = key_name;
                }
            }
            let header_val = q.header.trim();
            if !header_val.is_empty()
                && !looks_secret(header_val)
                && !header_val.eq_ignore_ascii_case("authorization")
            {
                "custom".clone_into(&mut f.header_mode);
                f.header_name = header_val.to_owned();
            }
        }
    } else {
        let cmd = q.command.trim();
        if !cmd.is_empty() && !looks_secret(cmd) {
            f.command = cmd.to_owned();
        }
        let env_k = q.secret_env.trim();
        if f.kind == "hub"
            && !env_k.is_empty()
            && !key_like_name(env_k)
            && !looks_secret(env_k)
            && mixtape_core::catalog::mcp_gateway::is_env_name(env_k)
        {
            let secret_slug = if f.name.is_empty() { "secret" } else { &f.name };
            f.env = format!("{env_k}={{secret:{secret_slug}}}");
        }
        let m = q.machine.trim();
        if !m.is_empty() && !looks_secret(m) && crate::clients::validate_machine_name(m).is_ok() {
            let mut set = std::collections::BTreeSet::new();
            set.insert(m.to_ascii_lowercase());
            apply_machines(&mut f, &s, Some(&set));
        }
    }
    show_form(&s, &headers, f, "Add an MCP server").await
}

#[allow(clippy::too_many_lines)]
pub(crate) async fn edit_form(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    if let Some(server) = snap
        .catalog
        .mcp_servers
        .iter()
        .find(|sv| sv.name.as_str() == name)
    {
        let mut f = blank_form(&s, &snap, "local", current(&s).1);
        f.old = name.clone();
        f.name = name;
        f.description = server.description.clone().unwrap_or_default();
        f.command = server.command.clone();
        f.args = server.args.join("\n");
        f.env = server
            .env
            .iter()
            .map(|(k, v)| format!("{k}={v}"))
            .collect::<Vec<_>>()
            .join("\n");
        f.requires = server.requires.join("\n");
        apply_harnesses(&mut f, server.harnesses.as_ref());
        apply_machines(&mut f, &s, server.machines.as_ref());
        return show_form(&s, &headers, f, "Edit an MCP server").await;
    }
    let server = snap
        .catalog
        .mcp_gateway
        .iter()
        .find(|sv| sv.name.as_str() == name)
        .ok_or(AppError::NotFound)?;
    let kind = match &server.kind {
        GatewayKind::Remote { .. } => "remote",
        GatewayKind::Hub { .. } => "hub",
    };
    let mut f = blank_form(&s, &snap, kind, current(&s).1);
    f.old = name.clone();
    f.name = name.clone();
    f.description = server.description.clone().unwrap_or_default();
    f.tools = server
        .tools
        .as_ref()
        .map_or_default(|t| t.iter().cloned().collect::<Vec<_>>().join("\n"));
    f.approve_tools = server
        .approve_tools
        .iter()
        .cloned()
        .collect::<Vec<_>>()
        .join("\n");
    f.approve_destructive = server.approve_destructive;
    f.has_gateway_policy =
        !f.tools.is_empty() || !f.approve_tools.is_empty() || f.approve_destructive;
    match &server.kind {
        GatewayKind::Remote {
            url,
            key,
            header,
            oauth,
        } => {
            f.url.clone_from(url);
            if let Some(spec) = oauth {
                "oauth2".clone_into(&mut f.auth_mode);
                let default_key = format!("oauth.{name}");
                if spec.token_key != default_key {
                    f.oauth_token_key.clone_from(&spec.token_key);
                }
                f.oauth_scopes = spec.scopes.join(" ");
                f.oauth_client_id = spec.client_id.clone().unwrap_or_default();
                f.oauth_client_secret = spec.client_secret_key.clone().unwrap_or_default();
                f.oauth_authorize_url = spec.authorize_url.clone().unwrap_or_default();
                f.oauth_token_url = spec.token_url.clone().unwrap_or_default();
                f.has_oauth_overrides = !f.oauth_token_key.is_empty()
                    || !f.oauth_scopes.is_empty()
                    || !f.oauth_client_id.is_empty()
                    || !f.oauth_client_secret.is_empty()
                    || !f.oauth_authorize_url.is_empty()
                    || !f.oauth_token_url.is_empty();
            } else if let Some(k) = key {
                "key".clone_into(&mut f.auth_mode);
                if f.secrets.iter().any(|sec| sec.name == *k) {
                    f.key_select.clone_from(k);
                } else {
                    "__custom__".clone_into(&mut f.key_select);
                    f.key_custom.clone_from(k);
                }
                match header {
                    KeyHeader::Bearer => "bearer".clone_into(&mut f.header_mode),
                    KeyHeader::Named(h) => {
                        "custom".clone_into(&mut f.header_mode);
                        f.header_name.clone_from(h);
                    }
                }
            } else {
                "none".clone_into(&mut f.auth_mode);
            }
        }
        GatewayKind::Hub {
            command,
            args,
            env,
            network,
        } => {
            f.command.clone_from(command);
            f.args = args.join("\n");
            f.env = env
                .iter()
                .map(|(k, v)| match v {
                    EnvValue::Plain(p) => format!("{k}={p}"),
                    EnvValue::Secret(n) => format!("{k}={{secret:{n}}}"),
                })
                .collect::<Vec<_>>()
                .join("\n");
            f.network = *network;
        }
    }
    apply_harnesses(&mut f, server.harnesses.as_ref());
    apply_machines(&mut f, &s, server.machines.as_ref());
    show_form(&s, &headers, f, "Edit an MCP server").await
}

pub(crate) fn field<'a>(form: &'a [(String, String)], key: &str) -> &'a str {
    form.iter()
        .find(|(k, _)| k == key)
        .map_or("", |(_, v)| v.as_str())
}

fn lines(text: &str) -> Vec<String> {
    text.lines()
        .map(str::trim)
        .filter(|l| !l.is_empty())
        .map(str::to_owned)
        .collect()
}

fn parse_env(text: &str) -> Result<BTreeMap<String, String>, String> {
    let mut env = BTreeMap::new();
    for line in lines(text) {
        let Some((k, v)) = line.split_once('=') else {
            return Err("Write each env line as NAME=value.".to_owned());
        };
        let k = k.trim();
        let plain = k.len() <= 128
            && k.chars()
                .next()
                .is_some_and(|c| c.is_ascii_alphabetic() || c == '_')
            && k.chars().all(|c| c.is_ascii_alphanumeric() || c == '_');
        if !plain {
            return Err(
                "Write each env line as NAME=value, the name letters, digits and _ only."
                    .to_owned(),
            );
        }
        env.insert(k.to_owned(), v.trim().to_owned());
    }
    Ok(env)
}

fn parse_harnesses(form: &[(String, String)]) -> Result<Option<HarnessFilter>, String> {
    let chosen: std::collections::BTreeSet<HarnessKind> = MCP_AGENTS
        .iter()
        .copied()
        .filter(|k| {
            form.iter()
                .any(|(key, _)| key == &format!("agent-{}", k.id()))
        })
        .collect();
    match field(form, "mode") {
        "only" | "except" if chosen.is_empty() => {
            Err("Pick at least one agent, or choose Every agent.".to_owned())
        }
        "only" => Ok(Some(HarnessFilter::Only(chosen))),
        "except" => Ok(Some(HarnessFilter::Except(chosen))),
        _ => Ok(None),
    }
}

fn parse_machines(form: &[(String, String)]) -> Result<Option<Vec<String>>, String> {
    if field(form, "machines_mode") != "only" {
        return Ok(None);
    }
    let mut by_lower: BTreeMap<String, String> = BTreeMap::new();
    let mut push_raw = |raw: &str| -> Result<(), String> {
        let trimmed = raw.trim();
        if trimmed.is_empty() {
            return Ok(());
        }
        // Check secrets BEFORE lowercasing so case-sensitive prefixes (e.g. AKIA...)
        // and mixed-case tokens can never be obscured by normalization.
        if mixtape_core::catalog::secret::looks_secret(trimmed) {
            return Err(mixtape_core::catalog::secret::REFUSAL.to_owned());
        }
        by_lower
            .entry(trimmed.to_ascii_lowercase())
            .or_insert_with(|| trimmed.to_owned());
        Ok(())
    };
    for (k, v) in form {
        if k == "machine" {
            push_raw(v)?;
        }
    }
    for part in field(form, "machines_extra").split(|c: char| c == ',' || c.is_whitespace()) {
        push_raw(part)?;
    }
    if by_lower.is_empty() {
        return Err("Pick at least one machine, or choose All machines.".to_owned());
    }
    Ok(Some(by_lower.into_values().collect()))
}

fn opt_lines(text: &str) -> Option<Vec<String>> {
    let v = lines(text);
    (!v.is_empty()).then_some(v)
}

fn opt_field(form: &[(String, String)], key: &str) -> Option<String> {
    let v = field(form, key).trim();
    (!v.is_empty()).then(|| v.to_owned())
}

/// The form as a local, remote, or hub server edit, or why it can't be one (never quoting a value).
#[allow(clippy::too_many_lines)]
fn edit_of(form: &[(String, String)]) -> Result<McpEdit, String> {
    let harnesses = parse_harnesses(form)?;
    let machines = parse_machines(form)?;
    let description = field(form, "description").trim().to_owned();
    let kind_str = field(form, "kind").trim();
    let kind = match kind_str {
        "" | "local" => {
            let command = field(form, "command").trim().to_owned();
            if command.is_empty() {
                return Err("Give the command that starts the server.".to_owned());
            }
            McpEditKind::Local {
                command,
                args: lines(field(form, "args")),
                env: parse_env(field(form, "env"))?,
                requires: lines(field(form, "requires")),
            }
        }
        "remote" => {
            let url = field(form, "url").trim().to_owned();
            if url.is_empty() {
                return Err("Give the HTTPS URL for this remote server.".to_owned());
            }
            let auth = match field(form, "auth_mode").trim() {
                "key" => {
                    let selected = field(form, "key_select").trim();
                    let custom = field(form, "key_custom").trim();
                    let key = if !selected.is_empty() && selected != "__custom__" {
                        selected.to_owned()
                    } else if !custom.is_empty() {
                        custom.to_owned()
                    } else {
                        return Err(
                            "Pick a stored secret name or enter a new secret name, or choose None."
                                .to_owned(),
                        );
                    };
                    let header = if field(form, "header_mode").trim() == "custom" {
                        let h = field(form, "header_name").trim();
                        if h.is_empty() {
                            return Err(
                                "Give the custom header name (for example X-Api-Key), or choose Authorization: Bearer."
                                    .to_owned(),
                            );
                        }
                        Some(h.to_owned())
                    } else {
                        None
                    };
                    RemoteAuth::Key { key, header }
                }
                "oauth2" => {
                    let scopes: Vec<String> = field(form, "oauth_scopes")
                        .split(|c: char| c.is_whitespace() || c == ',')
                        .map(str::trim)
                        .filter(|s| !s.is_empty())
                        .map(str::to_owned)
                        .collect();
                    RemoteAuth::OAuth2 {
                        token_key: opt_field(form, "oauth_token_key"),
                        scopes,
                        client_id: opt_field(form, "oauth_client_id"),
                        client_secret_key: opt_field(form, "oauth_client_secret"),
                        authorize_url: opt_field(form, "oauth_authorize_url"),
                        token_url: opt_field(form, "oauth_token_url"),
                    }
                }
                _ => RemoteAuth::None,
            };
            McpEditKind::Remote {
                url,
                auth,
                tools: opt_lines(field(form, "tools")),
                approve_tools: opt_lines(field(form, "approve_tools")),
                approve_destructive: !field(form, "approve_destructive").is_empty(),
            }
        }
        "hub" => {
            let command = field(form, "command").trim().to_owned();
            if command.is_empty() {
                return Err("Give the command that starts the server on the hub.".to_owned());
            }
            let network = if field(form, "network_present").is_empty() {
                true
            } else {
                !field(form, "network").is_empty()
            };
            McpEditKind::Hub {
                command,
                args: lines(field(form, "args")),
                env: parse_env(field(form, "env"))?,
                network,
                tools: opt_lines(field(form, "tools")),
                approve_tools: opt_lines(field(form, "approve_tools")),
                approve_destructive: !field(form, "approve_destructive").is_empty(),
            }
        }
        _ => return Err("Choose Local, Remote, or Hub for the server type.".to_owned()),
    };
    Ok(McpEdit {
        description,
        harnesses,
        machines,
        kind,
    })
}

/// What the page says when a server would run files from the knowledge repo.
const FROM_REPO: &str = "A server can't run files from the knowledge repo yet. Install them on each machine and point to them there.";

/// Whether `input` names a file in the knowledge repo (the hub's checkout or a machine's
/// copy of it).
fn runs_from_repo(s: &AppState, name: &str, input: &ServerInput) -> bool {
    let def = mixtape_core::catalog::mcp::McpServerDef {
        kind: mixtape_core::catalog::mcp::McpKind::Local,
        command: input.command.clone(),
        args: input.args.clone(),
        env: input.env.clone(),
        requires: Vec::new(),
        machines: None,
        harnesses: None,
        description: None,
    };
    let Ok(server) = LocalServer::new(name, def) else {
        return false;
    };
    let home = s.sources.home.to_string_lossy();
    mixtape_fs::mcp::Unpinned::for_hub(&s.sources)
        .holds(&mixtape_core::catalog::mcp::paths_named(&server, &home))
}

/// Whether a local or hub edit names a file in the knowledge or public skills repo.
fn runs_from_repo_edit(s: &AppState, edit: &McpEdit) -> bool {
    let home = s.sources.home.to_string_lossy();
    let paths = match &edit.kind {
        McpEditKind::Local {
            command, args, env, ..
        } => paths_in(
            std::iter::once(command.as_str())
                .chain(args.iter().map(String::as_str))
                .chain(env.values().map(String::as_str)),
            &home,
        ),
        McpEditKind::Hub {
            command, args, env, ..
        } => paths_in(
            std::iter::once(command.as_str())
                .chain(args.iter().map(String::as_str))
                .chain(
                    env.values()
                        .map(String::as_str)
                        .filter(|v| mixtape_core::catalog::mcp_gateway::secret_ref(v).is_none()),
                ),
            &home,
        ),
        McpEditKind::Remote { .. } => return false,
    };
    mixtape_fs::mcp::Unpinned::for_hub(&s.sources).holds(&paths)
}

/// Turns the file's text into its new text, or says why not.
pub(crate) type EditText = Box<dyn FnOnce(&str) -> Result<String, String> + Send>;

/// Rewrites `mcp.toml` with `edit` and commits it as one change, unless the file changed
/// since the page was opened.
pub(crate) async fn change_file(
    s: &AppState,
    actor: crate::change::Actor<'_>,
    base: &str,
    message: String,
    edit: EditText,
) -> Result<crate::change::Outcome, ChangeError> {
    let path = mcp_path(s);
    let knowledge = s.sources.knowledge.clone();
    let base = base.to_owned();
    let repos = vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: s.sources.knowledge.clone(),
        paths: vec![PathBuf::from(MCP_FILE)],
        message,
    }];
    let apply = Box::new(move || {
        if std::fs::symlink_metadata(&path).is_ok_and(|m| m.file_type().is_symlink()) {
            return Err("mcp.toml is a link, so Mixtape won't write through it.".to_owned());
        }
        let text = std::fs::read_to_string(&path).unwrap_or_default();
        if mixtape_fs::edit::content_hash(&text) != base {
            return Err(
                "mcp.toml changed since you opened this page. Reload and try again.".to_owned(),
            );
        }
        let next = edit(&text)?;
        mixtape_fs::library::write_file(&knowledge, MCP_FILE, next.as_bytes())
            .map_err(|e| e.to_string())
    });
    crate::change::commit_as(s, actor, repos, apply).await
}

/// Adds or replaces local server `name` in `mcp.toml` as one commit by `actor`, after the
/// same checks the page's Save runs. Machines start it only once an update the owner's
/// passkey signed carries it.
pub(crate) async fn set_server_as(
    s: &AppState,
    actor: crate::change::Actor<'_>,
    name: &str,
    input: mixtape_fs::mcp::ServerInput,
) -> Result<crate::change::Outcome, ChangeError> {
    actor.authorise(s)?;
    mixtape_fs::mcp::check_server(name, &input).map_err(|e| ChangeError::Refused(e.0))?;
    if runs_from_repo(s, name, &input) {
        return Err(ChangeError::Refused(FROM_REPO.to_owned()));
    }
    let text = std::fs::read_to_string(mcp_path(s)).unwrap_or_default();
    let existed = toml::from_str::<toml::Table>(&text).is_ok_and(|t| {
        t.get("servers")
            .and_then(toml::Value::as_table)
            .is_some_and(|servers| servers.contains_key(name))
    });
    let old = existed.then(|| name.to_owned());
    let edit_name = name.to_owned();
    let verb = if existed { "Edit" } else { "Add" };
    change_file(
        s,
        actor,
        &mixtape_fs::edit::content_hash(&text),
        format!("{verb} the MCP server {name} in Mixtape"),
        Box::new(move |text| {
            mixtape_fs::mcp::set_server(text, old.as_deref(), &edit_name, &input).map_err(|e| e.0)
        }),
    )
    .await
}

/// Removes server `name` from `mcp.toml` as one commit by `actor`.
pub(crate) async fn remove_server_as(
    s: &AppState,
    actor: crate::change::Actor<'_>,
    name: &str,
) -> Result<crate::change::Outcome, ChangeError> {
    actor.authorise(s)?;
    let text = std::fs::read_to_string(mcp_path(s)).unwrap_or_default();
    let target = name.to_owned();
    change_file(
        s,
        actor,
        &mixtape_fs::edit::content_hash(&text),
        format!("Remove the MCP server {name} in Mixtape"),
        Box::new(move |text| mixtape_fs::mcp::remove_server(text, &target).map_err(|e| e.0)),
    )
    .await
}

pub(crate) async fn save(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        body: Form(form), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let name = field(&form, "name").trim().to_owned();
    let old = field(&form, "old").trim().to_owned();
    let refuse = |msg: String| ChangeError::Refused(msg).into_response(&headers);
    let edit = match edit_of(&form) {
        Ok(i) => i,
        Err(msg) => return Ok(refuse(msg)),
    };
    // Checked here first, so the refusal never waits on git.
    if let Err(e) = mixtape_fs::mcp::check_edit(&name, &edit) {
        return Ok(refuse(e.0));
    }
    if runs_from_repo_edit(&s, &edit) {
        return Ok(refuse(FROM_REPO.to_owned()));
    }
    let old_name = (!old.is_empty()).then(|| old.clone());
    let edit_name = name.clone();
    let verb = if old.is_empty() { "Add" } else { "Edit" };
    let outcome = change_file(
        &s,
        crate::change::Actor::Owner {
            headers: &headers,
            csrf: field(&form, "csrf"),
        },
        field(&form, "base"),
        format!("{verb} the MCP server {name} in Mixtape"),
        Box::new(move |text| {
            mixtape_fs::mcp::upsert_server(text, old_name.as_deref(), &edit_name, &edit)
                .map_err(|e| e.0)
        }),
    )
    .await;
    Ok(match outcome {
        Ok(o) => respond(&s, &headers, &o, &format!("/mcp#server-{name}")).await,
        Err(e) => e.into_response(&headers),
    })
}

pub(crate) async fn remove(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Form(form): Form<Vec<(String, String)>>,
) -> Result<Response, AppError> {
    let target = name.clone();
    let outcome = change_file(
        &s,
        crate::change::Actor::Owner {
            headers: &headers,
            csrf: field(&form, "csrf"),
        },
        field(&form, "base"),
        format!("Remove the MCP server {name} in Mixtape"),
        Box::new(move |text| mixtape_fs::mcp::remove_server(text, &target).map_err(|e| e.0)),
    )
    .await;
    Ok(match outcome {
        Ok(o) => respond(&s, &headers, &o, "/mcp").await,
        Err(e) => e.into_response(&headers),
    })
}

/// `/home/u/x` as `~/x`, so a path brought in holds no username and works on every
/// machine.
pub(crate) fn home_relative(value: &str, home: &str) -> String {
    let home = home.trim_end_matches('/');
    let one = |v: &str| match v.strip_prefix(home) {
        Some(rest) if rest.starts_with('/') => format!("~{rest}"),
        Some("") => "~".to_owned(),
        _ => v.to_owned(),
    };
    // `--dir=/home/u/x` too: each `=`-separated part.
    value.split('=').map(one).collect::<Vec<_>>().join("=")
}

/// What bringing outside server `o` into `mcp.toml` would write: its command, arguments and
/// environment with the home folder written `~`, after the checks the page's Save runs.
/// The page's Import and an agent's `bring_in` both use it.
///
/// # Errors
/// Its config holds a key (that moves only through its own confirmed step), it is remote,
/// it fails `check_server`, or it runs a file from the knowledge repo.
pub(crate) fn outside_input(
    s: &AppState,
    o: &mixtape_fs::mcp::OutsideServer,
) -> Result<ServerInput, String> {
    if o.found.key_held {
        // A key moves only through its own confirmed step (`mcp_bring_key`).
        return Err(mixtape_core::catalog::secret::REFUSAL.to_owned());
    }
    if o.found.remote {
        return Err(REMOTE_BY_HAND.to_owned());
    }
    let home = s.sources.home.to_string_lossy().into_owned();
    let input = ServerInput {
        description: String::new(),
        command: home_relative(&o.found.command, &home),
        args: o
            .found
            .args
            .iter()
            .map(|a| home_relative(a, &home))
            .collect(),
        env: o
            .found
            .env
            .iter()
            .map(|(k, v)| (k.clone(), home_relative(v, &home)))
            .collect(),
        requires: Vec::new(),
        harnesses: None,
    };
    mixtape_fs::mcp::check_server(&o.found.name, &input).map_err(|e| e.0)?;
    if runs_from_repo(s, &o.found.name, &input) {
        return Err(FROM_REPO.to_owned());
    }
    Ok(input)
}

/// Picks the target slug for an outside server: explicit `as_name`, else the server's own
/// name when already a valid slug, else a normalized slug suggestion.
fn resolve_outside_slug(raw_name: &str, as_name: Option<&str>) -> Result<String, String> {
    let chosen = as_name
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or(raw_name);
    if Slug::new(chosen).is_ok() {
        return Ok(chosen.to_owned());
    }
    if as_name.is_some() {
        return Err(
            "The server name must be lowercase a-z, 0-9 and single hyphens, up to 64 characters."
                .to_owned(),
        );
    }
    suggest_mcp_slug(raw_name).ok_or_else(|| {
        "Its name must be lowercase a-z, 0-9 and single hyphens; add it with Add a server."
            .to_owned()
    })
}

/// Rejects missing, redacted (path-token `…`), or truncated (`…`) URLs so 1-click import
/// never writes a broken placeholder URL into `mcp.toml`.
fn usable_outside_url(url: Option<&str>, missing_msg: &str) -> Result<String, String> {
    let url = url
        .map(str::trim)
        .filter(|u| !u.is_empty())
        .ok_or_else(|| missing_msg.to_owned())?;
    if url.contains('…') {
        return Err(
            "Its URL had a redacted path token or was truncated; enter the full URL on the Add a server screen."
                .to_owned(),
        );
    }
    Ok(url.to_owned())
}

/// Builds a validated [`McpEdit`] for a keyless local outside MCP server (either `stdio` or
/// keyless `http`/`sse` remote URL).
pub(crate) fn outside_edit(
    s: &AppState,
    o: &mixtape_fs::mcp::OutsideServer,
    as_name: Option<&str>,
) -> Result<(String, McpEdit), String> {
    if o.found.key_held {
        return Err(mixtape_core::catalog::secret::REFUSAL.to_owned());
    }
    let slug = resolve_outside_slug(&o.found.name, as_name)?;
    let edit = if o.found.remote {
        let url = usable_outside_url(o.found.url.as_deref(), REMOTE_BY_HAND)?;
        McpEdit {
            description: String::new(),
            harnesses: None,
            machines: None,
            kind: McpEditKind::Remote {
                url,
                auth: RemoteAuth::None,
                tools: None,
                approve_tools: None,
                approve_destructive: false,
            },
        }
    } else {
        let home = s.sources.home.to_string_lossy().into_owned();
        McpEdit {
            description: String::new(),
            harnesses: None,
            machines: None,
            kind: McpEditKind::Local {
                command: home_relative(&o.found.command, &home),
                args: o
                    .found
                    .args
                    .iter()
                    .map(|a| home_relative(a, &home))
                    .collect(),
                env: o
                    .found
                    .env
                    .iter()
                    .map(|(k, v)| (k.clone(), home_relative(v, &home)))
                    .collect(),
                requires: Vec::new(),
            },
        }
    };
    mixtape_fs::mcp::check_edit(&slug, &edit).map_err(|e| e.0)?;
    if runs_from_repo_edit(s, &edit) {
        return Err(FROM_REPO.to_owned());
    }
    Ok((slug, edit))
}

/// Builds a non-secret [`McpEdit`] for a hub-local keyed outside MCP server when the caller
/// opts into `--without-secrets` (never reading or writing any raw secret value).
pub(crate) fn outside_local_without_secrets_edit(
    s: &AppState,
    o: &mixtape_fs::mcp::OutsideServer,
) -> Result<(String, McpEdit), String> {
    let slug = resolve_outside_slug(&o.found.name, None)?;
    let edit = if o.found.remote {
        let url = usable_outside_url(
            o.found.url.as_deref(),
            "Its URL couldn't be sanitized for secret-free import; add it with Add a server.",
        )?;
        let header = (o.found.secret_keys.len() == 1
            && !o.found.secret_keys[0].eq_ignore_ascii_case("authorization"))
        .then(|| o.found.secret_keys[0].clone());
        McpEdit {
            description: String::new(),
            harnesses: None,
            machines: None,
            kind: McpEditKind::Remote {
                url,
                auth: RemoteAuth::Key {
                    key: slug.clone(),
                    header,
                },
                tools: None,
                approve_tools: None,
                approve_destructive: false,
            },
        }
    } else {
        let home = s.sources.home.to_string_lossy().into_owned();
        let command = home_relative(o.found.shown.trim(), &home);
        if command.is_empty() {
            return Err(
                "Its command couldn't be extracted without secrets; add it with Add a server."
                    .to_owned(),
            );
        }
        let mut env = BTreeMap::new();
        for k in &o.found.secret_keys {
            if mixtape_core::catalog::mcp_gateway::is_env_name(k)
                && !key_like_name(k)
                && !looks_secret(k)
            {
                env.insert(k.clone(), format!("{{secret:{slug}}}"));
            }
        }
        McpEdit {
            description: String::new(),
            harnesses: None,
            machines: None,
            kind: McpEditKind::Hub {
                command,
                args: Vec::new(),
                env,
                network: true,
                tools: None,
                approve_tools: None,
                approve_destructive: false,
            },
        }
    };
    mixtape_fs::mcp::check_edit(&slug, &edit).map_err(|e| e.0)?;
    if runs_from_repo_edit(s, &edit) {
        return Err(FROM_REPO.to_owned());
    }
    Ok((slug, edit))
}

/// Builds a validated [`McpEdit`] for a remote machine's reported [`OutsideMcpReport`].
/// Returns `(slug, edit, needs_secret)`. Never accepts or writes raw secrets.
#[allow(clippy::too_many_lines)]
pub(crate) fn remote_outside_edit(
    s: &AppState,
    machine: &str,
    m: &OutsideMcpReport,
    machine_only: bool,
    allow_without_secrets: bool,
    as_name: Option<&str>,
) -> Result<(String, McpEdit, bool), String> {
    let slug = resolve_outside_slug(&m.name, as_name)?;
    if !m.has_secrets {
        let edit = if m.transport.is_remote() {
            let url = usable_outside_url(
                m.url.as_deref(),
                "Its URL couldn't be read cleanly; add it with Add a server (Remote).",
            )?;
            McpEdit {
                description: String::new(),
                harnesses: None,
                machines: None,
                kind: McpEditKind::Remote {
                    url,
                    auth: RemoteAuth::None,
                    tools: None,
                    approve_tools: None,
                    approve_destructive: false,
                },
            }
        } else {
            if m.command.trim().is_empty() {
                return Err(
                    "Its command was redacted or missing; add it with Add a server.".to_owned(),
                );
            }
            McpEdit {
                description: String::new(),
                harnesses: None,
                machines: machine_only.then(|| vec![machine.to_owned()]),
                kind: McpEditKind::Local {
                    command: m.command.clone(),
                    args: m.args.clone(),
                    env: m.env.clone(),
                    requires: Vec::new(),
                },
            }
        };
        mixtape_fs::mcp::check_edit(&slug, &edit).map_err(|e| e.0)?;
        if runs_from_repo_edit(s, &edit) {
            return Err(FROM_REPO.to_owned());
        }
        return Ok((slug, edit, false));
    }

    if !allow_without_secrets {
        let keys = if m.secret_env_keys.is_empty() {
            String::new()
        } else {
            format!(" ({})", m.secret_env_keys.join(", "))
        };
        return Err(format!(
            "{} holds a secret{keys}. Pass --without-secrets to import its non-secret config, then set the secret with `mxtp mcp secrets set {slug}` or on /mcp#keys.",
            m.name
        ));
    }

    let edit = if m.transport.is_remote() {
        let url = usable_outside_url(
            m.url.as_deref(),
            "Its URL couldn't be sanitized for secret-free import; add it with Add a server.",
        )?;
        let header = (m.secret_env_keys.len() == 1
            && !m.secret_env_keys[0].eq_ignore_ascii_case("authorization"))
        .then(|| m.secret_env_keys[0].clone());
        McpEdit {
            description: String::new(),
            harnesses: None,
            machines: None,
            kind: McpEditKind::Remote {
                url,
                auth: RemoteAuth::Key {
                    key: slug.clone(),
                    header,
                },
                tools: None,
                approve_tools: None,
                approve_destructive: false,
            },
        }
    } else {
        let command = m
            .target
            .split_whitespace()
            .next()
            .unwrap_or_default()
            .to_owned();
        if command.is_empty() {
            return Err(
                "Its command couldn't be extracted without secrets; add it with Add a server."
                    .to_owned(),
            );
        }
        let mut env = BTreeMap::new();
        for k in &m.secret_env_keys {
            if mixtape_core::catalog::mcp_gateway::is_env_name(k)
                && !key_like_name(k)
                && !looks_secret(k)
            {
                env.insert(k.clone(), format!("{{secret:{slug}}}"));
            }
        }
        McpEdit {
            description: String::new(),
            harnesses: None,
            machines: None,
            kind: McpEditKind::Hub {
                command,
                args: Vec::new(),
                env,
                network: true,
                tools: None,
                approve_tools: None,
                approve_destructive: false,
            },
        }
    };
    mixtape_fs::mcp::check_edit(&slug, &edit).map_err(|e| e.0)?;
    if runs_from_repo_edit(s, &edit) {
        return Err(FROM_REPO.to_owned());
    }
    Ok((slug, edit, true))
}

/// Copies a server an agent on the hub machine has outside Mixtape into `mcp.toml` (local
/// `stdio` or keyless `http`/`sse` remote URL). The server is read again from the agent's
/// file here; nothing the browser sends but its identity and optional target name.
pub(crate) async fn bring_in(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        body: Form(form), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let refuse = |msg: &str| ChangeError::Refused(msg.to_owned()).into_response(&headers);
    let (agent_id, file, name) = (
        field(&form, "agent"),
        field(&form, "file"),
        field(&form, "name"),
    );
    let as_name = opt_field(&form, "as_name");
    let found = mixtape_fs::mcp::scan_outside(&s.sources.home)
        .into_iter()
        .find(|o| o.kind.id() == agent_id && o.file == file && o.found.name == name);
    let Some(o) = found else {
        return Ok(refuse(
            "That server is no longer in the agent's config. Reload the page.",
        ));
    };
    let (slug, edit) = match outside_edit(&s, &o, as_name.as_deref()) {
        Ok(pair) => pair,
        Err(why) => return Ok(refuse(&why)),
    };
    let new_name = slug.clone();
    let outcome = change_file(
        &s,
        crate::change::Actor::Owner {
            headers: &headers,
            csrf: field(&form, "csrf"),
        },
        field(&form, "base"),
        format!("Bring the MCP server {slug} into Mixtape"),
        Box::new(move |text| {
            mixtape_fs::mcp::upsert_server(text, None, &new_name, &edit).map_err(|e| e.0)
        }),
    )
    .await;
    Ok(match outcome {
        Ok(o) => respond(&s, &headers, &o, &format!("/mcp#server-{slug}")).await,
        Err(e) => e.into_response(&headers),
    })
}

/// Copies an outside MCP server reported by a paired remote machine into `mcp.toml`.
/// Re-reads the entry from the hub's stored client report (never trusting command/URL from
/// the form body) and validates through `check_edit` + `upsert_server`.
/// For keyed remote URLs, writes the non-secret config (`key = "<slug>"`) and redirects to
/// `/mcp?key=need&name=<slug>#key-<slug>` so the owner can paste the key into the keystore.
pub(crate) async fn bring_in_remote(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w,
        body: Form(form),
        ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let refuse = |msg: &str| ChangeError::Refused(msg.to_owned()).into_response(&headers);
    let (machine_q, agent_id, key_q) = (
        field(&form, "machine").trim(),
        field(&form, "agent").trim(),
        field(&form, "key").trim(),
    );
    let as_name = opt_field(&form, "as_name");
    let machine_only = match opt_field(&form, "machine_only").as_deref() {
        Some("1" | "on" | "true") => true,
        Some("0" | "off" | "false") => false,
        _ => field(&form, "has_machine_only") != "1",
    };
    let Ok(harness_kind) = agent_id.parse::<HarnessKind>() else {
        return Ok(refuse("Unknown agent."));
    };
    let found = w.clients.list().into_iter().find_map(|c| {
        if c.machine.eq_ignore_ascii_case(&s.hub) || !c.machine.eq_ignore_ascii_case(machine_q) {
            return None;
        }
        let report = c.report.as_ref()?;
        report.harnesses.iter().find_map(|h| {
            if h.kind != harness_kind {
                return None;
            }
            h.mcp_outside
                .iter()
                .find(|m| {
                    let computed = format!("mcp:{}:{}#{}", h.kind.id(), m.config, m.name);
                    (!m.key.is_empty() && m.key == key_q) || computed == key_q
                })
                .map(|m| (c.machine.clone(), m.clone()))
        })
    });
    let Some((machine, report)) = found else {
        return Ok(refuse(
            "That server is no longer reported by that machine. Reload the page.",
        ));
    };
    let snap = s.snapshot().await?;
    let keep_key = format!(
        "mcp:{}:{}:{}#{}",
        machine.to_ascii_lowercase(),
        harness_kind.id(),
        report.config,
        report.name
    );
    if snap.catalog.placements.keep.items.contains(&keep_key) {
        return Ok(refuse(
            "That server was left outside Mixtape. Reload the page.",
        ));
    }
    let allow_without_secrets = report.has_secrets && report.transport.is_remote();
    let (slug, edit, needs_secret) = match remote_outside_edit(
        &s,
        &machine,
        &report,
        machine_only,
        allow_without_secrets,
        as_name.as_deref(),
    ) {
        Ok(triple) => triple,
        Err(why) => return Ok(refuse(&why)),
    };
    let new_name = slug.clone();
    let outcome = change_file(
        &s,
        crate::change::Actor::Owner {
            headers: &headers,
            csrf: field(&form, "csrf"),
        },
        field(&form, "base"),
        format!("Bring the MCP server {slug} from {machine} into Mixtape"),
        Box::new(move |text| {
            mixtape_fs::mcp::upsert_server(text, None, &new_name, &edit).map_err(|e| e.0)
        }),
    )
    .await;
    let next = if needs_secret {
        format!("/mcp?key=need&name={slug}#key-{slug}")
    } else {
        format!("/mcp#server-{slug}")
    };
    Ok(match outcome {
        Ok(o) => respond(&s, &headers, &o, &next).await,
        Err(e) => e.into_response(&headers),
    })
}

#[cfg(test)]
mod tests {
    use axum::body::Body;
    use axum::http::{Request, StatusCode};

    use crate::distribute::tests::{LOGIN, SendHub, call, git};

    /// Made up, shaped like a GitHub token; not a real credential.
    const FAKE: &str = "ghp_000000000000000000000000000000000000";

    fn post(hub: &SendHub, path: &str, body: &str) -> Request<Body> {
        hub.form_json(path, body)
    }

    fn base(hub: &SendHub) -> String {
        let text = std::fs::read_to_string(hub.knowledge.join("mcp.toml")).unwrap_or_default();
        mixtape_fs::edit::content_hash(&text)
    }

    fn form(hub: &SendHub, fields: &[(&str, &str)]) -> String {
        let mut s = form_urlencoded::Serializer::new(String::new());
        s.append_pair("csrf", &hub.csrf)
            .append_pair("base", &base(hub));
        for (k, v) in fields {
            s.append_pair(k, v);
        }
        s.finish()
    }

    fn mcp_toml(hub: &SendHub) -> String {
        std::fs::read_to_string(hub.knowledge.join("mcp.toml")).unwrap_or_default()
    }

    fn last_commit(hub: &SendHub) -> String {
        git(&hub.knowledge, &["log", "-1", "--format=%s"])
    }

    async fn page(hub: &SendHub) -> String {
        let (status, body) = call(&hub.app, hub.get("/mcp")).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        body
    }

    #[tokio::test]
    async fn add_edit_rename_and_remove_a_server() {
        let hub = SendHub::new();
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/save",
                &form(
                    &hub,
                    &[
                        ("name", "browser"),
                        ("description", "The machine's own browser"),
                        ("command", "npx"),
                        (
                            "args",
                            "@playwright/mcp\n--cdp-endpoint\nhttp://127.0.0.1:9222",
                        ),
                        ("env", "LEVEL=info"),
                        ("requires", "~/.local/bin/chromium"),
                        ("mode", "except"),
                        ("agent-antigravity", "on"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let json: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            json["next"].as_str().unwrap().starts_with("/mcp?saved="),
            "{json}"
        );
        assert_eq!(json["send"], false, "a save never asks for a tap");
        let text = mcp_toml(&hub);
        assert!(text.contains("[servers.browser]"), "{text}");
        assert!(
            text.contains("harnesses = { except = [\"antigravity\"] }"),
            "{text}"
        );
        assert_eq!(last_commit(&hub), "Add the MCP server browser in Mixtape");

        let body = page(&hub).await;
        for t in [
            "id=\"server-browser\"",
            "&#34;npx&#34; &#34;@playwright/mcp&#34; &#34;--cdp-endpoint&#34; &#34;http://127.0.0.1:9222&#34;",
            "LEVEL = &#34;info&#34;",
            "&#34;~/.local/bin/chromium&#34;",
            "All except",
            "No machine has reported yet.",
            "href=\"/mcp/browser/edit\"",
        ] {
            assert!(body.contains(t), "{t}: {body}");
        }
        let (status, body) = call(&hub.app, hub.get("/mcp/browser/edit")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            body.contains("value=\"browser\"") && body.contains("@playwright/mcp\n--cdp-endpoint"),
            "{body}"
        );

        // Rename it.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/save",
                &form(
                    &hub,
                    &[
                        ("old", "browser"),
                        ("name", "web"),
                        ("command", "npx"),
                        ("mode", "all"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let text = mcp_toml(&hub);
        assert!(
            text.contains("[servers.web]") && !text.contains("browser"),
            "{text}"
        );

        let (status, body) = call(&hub.app, post(&hub, "/mcp/web/remove", &form(&hub, &[]))).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(!mcp_toml(&hub).contains("[servers.web]"));
        assert_eq!(last_commit(&hub), "Remove the MCP server web in Mixtape");
    }

    #[tokio::test]
    async fn a_key_is_refused_in_plain_words_and_never_repeated() {
        let hub = SendHub::new();
        for fields in [
            vec![
                ("name", "gh"),
                ("command", "gh-mcp"),
                ("env", &*format!("GITHUB_TOKEN={FAKE}")),
            ],
            vec![
                ("name", "gh"),
                ("command", "gh-mcp"),
                ("args", &*format!("--api-key\n{FAKE}")),
            ],
            vec![
                ("name", "gh"),
                ("command", "gh-mcp"),
                ("env", &*format!("PLAIN={FAKE}")),
            ],
            // A base64 key pasted with its `=` padding reads as NAME=value.
            vec![
                ("name", "gh"),
                ("command", "gh-mcp"),
                ("env", "QWxhZGRpbjpvcGVuIHNlcmFtZQ=="),
            ],
        ] {
            let (status, body) =
                call(&hub.app, post(&hub, "/mcp/save", &form(&hub, &fields))).await;
            assert_eq!(status, StatusCode::CONFLICT, "{body}");
            let json: serde_json::Value = serde_json::from_str(&body).unwrap();
            assert_eq!(
                json["error"],
                "This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the MCP page and name it as {secret:<name>} in a hub or remote server."
            );
            assert!(!body.contains(FAKE));
        }
        assert_eq!(mcp_toml(&hub), "", "nothing written");
    }

    #[tokio::test]
    async fn a_server_running_files_from_the_repo_is_refused() {
        let hub = SendHub::new();
        let inside = format!("{}/mcp/server.sh", hub.knowledge.display());
        for fields in [
            vec![("name", "x"), ("command", inside.as_str()), ("mode", "all")],
            vec![
                ("name", "x"),
                ("command", "node"),
                ("args", "--root=~/Knowledge/mcp"),
                ("mode", "all"),
            ],
            vec![
                ("name", "x"),
                ("command", "~/.local/share/mixtape/sources/knowledge/x.sh"),
                ("mode", "all"),
            ],
            vec![
                ("name", "x"),
                ("command", "node"),
                ("env", "NODE_OPTIONS=--require ~/knowledge/x.js"),
                ("mode", "all"),
            ],
        ] {
            let (status, body) =
                call(&hub.app, post(&hub, "/mcp/save", &form(&hub, &fields))).await;
            assert_eq!(status, StatusCode::CONFLICT, "{body}");
            assert!(
                body.contains("can&#39;t run files from the knowledge repo yet")
                    || body.contains("can't run files from the knowledge repo yet"),
                "{body}"
            );
        }
        assert_eq!(mcp_toml(&hub), "");
    }

    #[tokio::test]
    async fn the_outside_list_needs_a_session_and_bring_in_checks_it_first() {
        let hub = SendHub::new();
        std::fs::create_dir_all(hub.home.join(".codex")).unwrap();
        std::fs::write(
            hub.home.join(".codex/config.toml"),
            "[mcp_servers.docs]\ncommand = \"docs-mcp\"\n",
        )
        .unwrap();
        let signed_out = Request::get("/mcp")
            .header("tailscale-user-login", LOGIN)
            .body(Body::empty())
            .unwrap();
        let (status, body) = call(&hub.app, signed_out).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            body.contains("Sign in to see the servers agents on"),
            "{body}"
        );
        assert!(
            !body.contains("docs-mcp") && !body.contains(">docs<"),
            "{body}"
        );
        let wrong = "csrf=wrong&base=x&agent=codex&file=~/.codex/config.toml&name=docs";
        let (status, _) = call(&hub.app, post(&hub, "/mcp/bring-in", wrong)).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_eq!(mcp_toml(&hub), "");
    }

    #[test]
    fn home_paths_become_tilde_paths_inside_flags_too() {
        assert_eq!(super::home_relative("/home/u/x", "/home/u"), "~/x");
        assert_eq!(
            super::home_relative("--dir=/home/u/x", "/home/u"),
            "--dir=~/x"
        );
        assert_eq!(
            super::home_relative("/home/user2/x", "/home/u"),
            "/home/user2/x"
        );
    }

    #[tokio::test]
    async fn stale_pages_and_strangers_change_nothing() {
        let hub = SendHub::new();
        let stale = format!("csrf={}&base=0000&name=a&command=a&mode=all", hub.csrf);
        let (status, body) = call(&hub.app, post(&hub, "/mcp/save", &stale)).await;
        assert_eq!(status, StatusCode::CONFLICT, "{body}");
        assert!(
            body.contains("mcp.toml changed since you opened this page"),
            "{body}"
        );
        let wrong = format!("csrf=wrong&base={}&name=a&command=a&mode=all", base(&hub));
        let (status, _) = call(&hub.app, post(&hub, "/mcp/save", &wrong)).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_eq!(mcp_toml(&hub), "");
    }

    #[tokio::test]
    async fn outside_servers_are_listed_and_brought_in_without_keys() {
        let hub = SendHub::new();
        let home = hub.home.display().to_string();
        std::fs::write(
            hub.home.join(".claude.json"),
            format!(
                r#"{{"mcpServers": {{"github": {{"command": "gh-mcp", "env": {{"GITHUB_TOKEN": "{FAKE}"}}}}}}}}"#
            ),
        )
        .unwrap();
        std::fs::create_dir_all(hub.home.join(".codex")).unwrap();
        std::fs::write(
            hub.home.join(".codex/config.toml"),
            format!("[mcp_servers.docs]\ncommand = \"{home}/.local/bin/docs-mcp\"\nargs = [\"--root\", \"{home}/docs\"]\n"),
        )
        .unwrap();
        let body = page(&hub).await;
        for t in [
            "<h2>Outside Mixtape</h2>",
            ">github<",
            "GITHUB_TOKEN",
            "Mixtape never edits ~/.claude.json",
            ">docs<",
            "action=\"/mcp/bring-in\"",
            "~/.codex/config.toml",
        ] {
            assert!(body.contains(t), "{t}: {body}");
        }
        assert!(!body.contains(FAKE), "a key reached the page");
        assert_eq!(
            body.matches("action=\"/mcp/bring-in\"").count(),
            1,
            "only docs can come in"
        );

        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/bring-in",
                &form(
                    &hub,
                    &[
                        ("agent", "claude-code"),
                        ("file", "~/.claude.json"),
                        ("name", "github"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT);
        assert!(
            body.contains("This looks like a key or token,") && !body.contains(FAKE),
            "{body}"
        );

        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/bring-in",
                &form(
                    &hub,
                    &[
                        ("agent", "codex"),
                        ("file", "~/.codex/config.toml"),
                        ("name", "docs"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let text = mcp_toml(&hub);
        assert!(
            text.contains("command = \"~/.local/bin/docs-mcp\""),
            "{text}"
        );
        assert!(text.contains("args = [\"--root\", \"~/docs\"]"), "{text}");
        assert!(!text.contains(&home), "no home path in git: {text}");
        assert_eq!(last_commit(&hub), "Bring the MCP server docs into Mixtape");
        let body = page(&hub).await;
        assert!(body.contains("Also in Mixtape"), "{body}");
    }

    #[tokio::test]
    async fn the_grid_reads_each_machines_report() {
        let hub = SendHub::new();
        std::fs::write(
            hub.knowledge.join("mcp.toml"),
            "version = 1\n[servers.notes]\nkind = \"local\"\ncommand = \"notes-mcp\"\nharnesses = { except = [\"pi\"] }\n",
        )
        .unwrap();
        git(&hub.knowledge, &["add", "-A"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "mcp"]);
        let clients = &hub.writer().clients;
        let crate::clients::Paired { id, .. } = clients.pair("laptop", "me", None).unwrap();
        let harness = |kind: &str, servers: &[&str], by_hand: &[&str]| {
            serde_json::json!({
                "kind": kind, "present": true, "skills_from_mixtape": 0, "skills_outside": 0,
                "broken": 0, "instructions": "missing", "hooks_managed": 0,
                "mcp_from_mixtape": servers.len(), "mcp_servers": servers, "mcp_by_hand": by_hand,
            })
        };
        let report = serde_json::from_value(serde_json::json!({
            "release": 1, "at": 0, "problems": [],
            "harnesses": [
                harness("claude-code", &["notes"], &["notes"]),
                harness("codex", &["notes"], &[]),
                harness("pi", &[], &[]),
                harness("open-code", &[], &[]),
            ],
        }))
        .unwrap();
        clients
            .record(&id, Some(report), &crate::clients::Build::default())
            .unwrap();
        let body = page(&hub).await;
        for t in [
            "title=\"Claude Code on laptop: also set up by hand\"",
            "title=\"Codex on laptop: on\"",
            "title=\"Pi on laptop: not for this agent\"",
            "title=\"OpenCode on laptop: not there yet\"",
            "title=\"Antigravity on laptop: not set up here\"",
            "laptop · also set up by hand in Claude Code",
            "1 server · 1 machine",
        ] {
            assert!(body.contains(t), "{t}: {body}");
        }
    }

    #[test]
    fn key_row_usage_note_omits_duplicate_server_name() {
        let row = |name: &str, used_by: &[&str]| super::KeyRow {
            name: name.to_owned(),
            set: true,
            used_by: used_by.iter().map(|s| (*s).to_owned()).collect(),
        };
        assert_eq!(row("unused", &[]).usage_note(), "Not used by any server");
        assert_eq!(row("github", &["github"]).usage_note(), "");
        assert_eq!(
            row("linear-api", &["linear"]).usage_note(),
            "Used by linear"
        );
        assert_eq!(
            row("shared", &["alpha", "beta"]).usage_note(),
            "Used by alpha, beta"
        );
    }

    #[tokio::test]
    async fn unified_gateway_server_shows_on_for_configured_agents_and_off_for_excluded() {
        let hub = SendHub::new();
        std::fs::write(
            hub.knowledge.join("mcp.toml"),
            concat!(
                "version = 1\n",
                "gateway_mode = \"unified\"\n",
                "[servers.linear]\n",
                "kind = \"remote\"\n",
                "url = \"https://mcp.example.test/linear\"\n",
                "harnesses = { only = [\"claude-code\", \"codex\", \"pi\"] }\n",
                "machines = [\"laptop\"]\n",
            ),
        )
        .unwrap();
        git(&hub.knowledge, &["add", "-A"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "unified gateway"]);
        let clients = &hub.writer().clients;
        let crate::clients::Paired { id: lap_id, .. } = clients.pair("laptop", "me", None).unwrap();
        let crate::clients::Paired { id: desk_id, .. } =
            clients.pair("desktop", "me", None).unwrap();
        let harness = |kind: &str, servers: &[&str]| {
            serde_json::json!({
                "kind": kind, "present": true, "skills_from_mixtape": 0, "skills_outside": 0,
                "broken": 0, "instructions": "missing", "hooks_managed": 0,
                "mcp_from_mixtape": servers.len(), "mcp_servers": servers, "mcp_by_hand": [],
            })
        };
        let unified = &["mixtape", "mixtape-gateway"];
        let make_report = || {
            serde_json::from_value(serde_json::json!({
                "release": 1, "at": 0, "problems": [],
                "harnesses": [
                    harness("claude-code", unified),
                    harness("codex", unified),
                    harness("open-code", unified),
                    harness("pi", unified),
                    harness("antigravity", unified),
                ],
            }))
            .unwrap()
        };
        clients
            .record(
                &lap_id,
                Some(make_report()),
                &crate::clients::Build::default(),
            )
            .unwrap();
        clients
            .record(
                &desk_id,
                Some(make_report()),
                &crate::clients::Build::default(),
            )
            .unwrap();
        let body = page(&hub).await;
        for expected in [
            "<td class=\"st ok\" title=\"Claude Code on laptop: on\"",
            "<td class=\"st ok\" title=\"Codex on laptop: on\"",
            "<td class=\"st off\" title=\"OpenCode on laptop: not for this agent\"",
            "<td class=\"st ok\" title=\"Pi on laptop: on\"",
            "<td class=\"st off\" title=\"Antigravity on laptop: not for this agent\"",
            "<td class=\"st off\" title=\"Claude Code on desktop: not for this machine\"",
        ] {
            assert!(body.contains(expected), "{expected}: {body}");
        }
    }

    #[tokio::test]
    async fn pending_local_server_distinguishes_wait_from_not_for_this_agent() {
        let hub = SendHub::new();
        std::fs::write(
            hub.knowledge.join("mcp.toml"),
            concat!(
                "version = 1\n",
                "[servers.docs]\n",
                "kind = \"local\"\n",
                "command = \"docs-mcp\"\n",
                "harnesses = { only = [\"claude-code\", \"codex\", \"pi\"] }\n",
            ),
        )
        .unwrap();
        git(&hub.knowledge, &["add", "-A"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "local mcp"]);
        let clients = &hub.writer().clients;
        let crate::clients::Paired { id, .. } = clients.pair("laptop", "me", None).unwrap();
        let harness = |kind: &str| {
            serde_json::json!({
                "kind": kind, "present": true, "skills_from_mixtape": 0, "skills_outside": 0,
                "broken": 0, "instructions": "missing", "hooks_managed": 0,
                "mcp_from_mixtape": 0, "mcp_servers": [], "mcp_by_hand": [],
            })
        };
        let report = serde_json::from_value(serde_json::json!({
            "release": 1, "at": 0, "problems": [],
            "harnesses": [
                harness("claude-code"),
                harness("codex"),
                harness("open-code"),
                harness("pi"),
                harness("antigravity"),
            ],
        }))
        .unwrap();
        clients
            .record(&id, Some(report), &crate::clients::Build::default())
            .unwrap();
        let body = page(&hub).await;
        assert!(
            body.contains("Pending sync"),
            "legend includes pending sync"
        );
        for expected in [
            "<td class=\"st wait\" title=\"Claude Code on laptop: not there yet\"",
            "<td class=\"st wait\" title=\"Codex on laptop: not there yet\"",
            "<td class=\"st off\" title=\"OpenCode on laptop: not for this agent\"",
            "<td class=\"st wait\" title=\"Pi on laptop: not there yet\"",
            "<td class=\"st off\" title=\"Antigravity on laptop: not for this agent\"",
        ] {
            assert!(body.contains(expected), "{expected}: {body}");
        }
        assert!(
            body.contains("stroke-dasharray="),
            "pending sync icon must visually differ from solid off circle"
        );
    }

    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn add_and_edit_remote_server_with_key_header_oauth_and_policies() {
        let hub = SendHub::new();
        // Store a secret in the hub keystore so it populates the Remote dropdown.
        hub.state
            .gateway
            .as_ref()
            .unwrap()
            .keystore()
            .set(
                "search-key",
                &mixtape_keystore::Secret::new("dummy-val".into()),
            )
            .unwrap();
        let clients = &hub.writer().clients;
        clients.pair("laptop", "me", None).unwrap();
        clients.pair("desktop", "me", None).unwrap();

        // /mcp/new?kind=remote lists the stored secret in the dropdown and both paired machines.
        let (status, new_page) = call(&hub.app, hub.get("/mcp/new?kind=remote")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(new_page.contains("value=\"search-key\""), "{new_page}");
        assert!(new_page.contains("value=\"laptop\""), "{new_page}");
        assert!(new_page.contains("value=\"desktop\""), "{new_page}");

        // Add Remote server with stored key, custom header, tool policy, approval, and machine scope.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/save",
                &form(
                    &hub,
                    &[
                        ("kind", "remote"),
                        ("name", "search"),
                        ("description", "Web search"),
                        ("url", "https://mcp.example.com/mcp"),
                        ("auth_mode", "key"),
                        ("key_select", "search-key"),
                        ("header_mode", "custom"),
                        ("header_name", "X-Api-Key"),
                        ("tools", "search\nfetch"),
                        ("approve_tools", "fetch"),
                        ("approve_destructive", "on"),
                        ("mode", "only"),
                        ("agent-claude-code", "on"),
                        ("machines_mode", "only"),
                        ("machine", "laptop"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let toml = mcp_toml(&hub);
        assert!(toml.contains("kind = \"remote\""), "{toml}");
        assert!(
            toml.contains("url = \"https://mcp.example.com/mcp\""),
            "{toml}"
        );
        assert!(toml.contains("key = \"search-key\""), "{toml}");
        assert!(toml.contains("header = \"X-Api-Key\""), "{toml}");
        assert!(toml.contains("tools = [\"search\", \"fetch\"]"), "{toml}");
        assert!(toml.contains("approve_tools = [\"fetch\"]"), "{toml}");
        assert!(toml.contains("approve_destructive = true"), "{toml}");
        assert!(toml.contains("machines = [\"laptop\"]"), "{toml}");

        // /mcp shows a real Edit button for the gateway server, never "Edit in mcp.toml.".
        let list_html = page(&hub).await;
        assert!(
            list_html.contains("href=\"/mcp/search/edit\""),
            "{list_html}"
        );
        assert!(!list_html.contains("Edit in mcp.toml."), "{list_html}");
        assert!(!list_html.contains("from mcp.toml?"), "{list_html}");
        assert!(list_html.contains("Advanced / CLI"), "{list_html}");
        assert!(list_html.contains("Config file"), "{list_html}");

        // GET /mcp/search/edit pre-populates every field accurately.
        let (status, edit_html) = call(&hub.app, hub.get("/mcp/search/edit")).await;
        assert_eq!(status, StatusCode::OK);
        for want in [
            "value=\"remote\" checked",
            "value=\"https://mcp.example.com/mcp\"",
            "value=\"key\" checked",
            "value=\"search-key\" selected",
            "value=\"custom\" checked",
            "value=\"X-Api-Key\"",
            "fetch\nsearch",
            "name=\"approve_destructive\" value=\"on\" checked",
            "value=\"only\" checked",
            "value=\"laptop\" checked",
        ] {
            assert!(edit_html.contains(want), "missing {want} in {edit_html}");
        }

        // Switch the Remote server to OAuth 2.0 with overrides and verify round-trip.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/save",
                &form(
                    &hub,
                    &[
                        ("old", "search"),
                        ("kind", "remote"),
                        ("name", "search"),
                        ("description", "Web search OAuth"),
                        ("url", "https://mcp.example.com/mcp"),
                        ("auth_mode", "oauth2"),
                        ("oauth_scopes", "read write"),
                        ("oauth_client_id", "mixtape-client"),
                        ("oauth_client_secret", "search-key"),
                        ("oauth_authorize_url", "https://auth.example.com/authorize"),
                        ("oauth_token_url", "https://auth.example.com/token"),
                        ("tools", "search"),
                        ("approve_destructive", "on"),
                        ("mode", "all"),
                        ("machines_mode", "all"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let toml = mcp_toml(&hub);
        assert!(toml.contains("auth = \"oauth2\""), "{toml}");
        assert!(
            toml.contains("oauth_scopes = [\"read\", \"write\"]"),
            "{toml}"
        );
        assert!(
            toml.contains("oauth_client_id = \"mixtape-client\""),
            "{toml}"
        );
        assert!(
            toml.contains("oauth_client_secret = \"search-key\""),
            "{toml}"
        );
        assert!(
            !toml.contains("machines ="),
            "all machines omits field: {toml}"
        );

        let (status, oauth_edit) = call(&hub.app, hub.get("/mcp/search/edit")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            oauth_edit.contains("value=\"oauth2\" checked"),
            "{oauth_edit}"
        );
        assert!(oauth_edit.contains("value=\"read write\""), "{oauth_edit}");
        assert!(
            oauth_edit.contains("value=\"mixtape-client\""),
            "{oauth_edit}"
        );
        assert!(
            oauth_edit.contains("value=\"https://auth.example.com/token\""),
            "{oauth_edit}"
        );
    }

    #[tokio::test]
    async fn add_and_edit_hub_server_with_secret_refs_and_network_toggle() {
        let hub = SendHub::new();
        hub.state
            .gateway
            .as_ref()
            .unwrap()
            .keystore()
            .set("github", &mixtape_keystore::Secret::new("dummy-val".into()))
            .unwrap();

        // /mcp/new?kind=hub shows helper chip for the stored secret.
        let (status, new_page) = call(&hub.app, hub.get("/mcp/new?kind=hub")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            new_page.contains("data-insert-secret=\"{secret:github}\""),
            "{new_page}"
        );

        // Literal key in Hub env is refused without echoing it.
        let (status, bad_body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/save",
                &form(
                    &hub,
                    &[
                        ("kind", "hub"),
                        ("name", "github"),
                        ("command", "github-mcp-server"),
                        ("env", &format!("GITHUB_TOKEN={FAKE}")),
                        ("network_present", "1"),
                        ("mode", "all"),
                        ("machines_mode", "all"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT, "{bad_body}");
        assert!(!bad_body.contains(FAKE), "{bad_body}");

        // Valid Hub server with {secret:github}, network disabled, and extra machine name.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/save",
                &form(
                    &hub,
                    &[
                        ("kind", "hub"),
                        ("name", "github"),
                        ("description", "GitHub MCP"),
                        ("command", "github-mcp-server"),
                        ("args", "stdio"),
                        ("env", "GITHUB_TOKEN={secret:github}\nREAD_ONLY=1"),
                        ("network_present", "1"),
                        ("tools", "list_issues"),
                        ("mode", "all"),
                        ("machines_mode", "only"),
                        ("machines_extra", "work-box"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let toml = mcp_toml(&hub);
        assert!(toml.contains("kind = \"hub\""), "{toml}");
        assert!(
            toml.contains("GITHUB_TOKEN = \"{secret:github}\""),
            "{toml}"
        );
        assert!(toml.contains("network = false"), "{toml}");
        assert!(toml.contains("machines = [\"work-box\"]"), "{toml}");

        // GET /mcp/github/edit preserves {secret:github}, network=false, tools, and unpaired machine.
        let (status, edit_html) = call(&hub.app, hub.get("/mcp/github/edit")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(edit_html.contains("value=\"hub\" checked"), "{edit_html}");
        assert!(
            edit_html.contains("GITHUB_TOKEN={secret:github}"),
            "{edit_html}"
        );
        assert!(
            !edit_html.contains("name=\"network\" value=\"on\" checked"),
            "{edit_html}"
        );
        assert!(
            edit_html.contains("value=\"work-box\" checked"),
            "{edit_html}"
        );
        assert!(edit_html.contains("not paired"), "{edit_html}");
    }

    #[tokio::test]
    async fn local_server_machine_scoping_updates_drawer_and_grid() {
        let hub = SendHub::new();
        let clients = &hub.writer().clients;
        let crate::clients::Paired { id: mac_id, .. } =
            clients.pair("macbook", "me", None).unwrap();
        let crate::clients::Paired { id: lin_id, .. } =
            clients.pair("linux-box", "me", None).unwrap();

        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/save",
                &form(
                    &hub,
                    &[
                        ("kind", "local"),
                        ("name", "cua-driver"),
                        ("command", "~/.local/bin/cua-driver"),
                        ("requires", "~/.local/bin/cua-driver"),
                        ("mode", "all"),
                        ("machines_mode", "only"),
                        ("machine", "macbook"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let toml = mcp_toml(&hub);
        assert!(toml.contains("machines = [\"macbook\"]"), "{toml}");

        let harness = |kind: &str, servers: &[&str]| {
            serde_json::json!({
                "kind": kind, "present": true, "skills_from_mixtape": 0, "skills_outside": 0,
                "broken": 0, "instructions": "missing", "hooks_managed": 0,
                "mcp_from_mixtape": servers.len(), "mcp_servers": servers, "mcp_by_hand": [],
            })
        };
        let mac_report = serde_json::from_value(serde_json::json!({
            "release": 1, "at": 0, "problems": [],
            "harnesses": [harness("claude-code", &["cua-driver"])],
        }))
        .unwrap();
        let lin_report = serde_json::from_value(serde_json::json!({
            "release": 1, "at": 0, "problems": [],
            "harnesses": [harness("claude-code", &[])],
        }))
        .unwrap();
        clients
            .record(&mac_id, Some(mac_report), &crate::clients::Build::default())
            .unwrap();
        clients
            .record(&lin_id, Some(lin_report), &crate::clients::Build::default())
            .unwrap();

        let html = page(&hub).await;
        assert!(html.contains("<dt>Machines</dt><dd>macbook</dd>"), "{html}");
        assert!(
            html.contains("<td class=\"st ok\" title=\"Claude Code on macbook: on\""),
            "{html}"
        );
        assert!(
            html.contains(
                "<td class=\"st off\" title=\"Claude Code on linux-box: not for this machine\""
            ),
            "{html}"
        );

        // Editing preserves machine selection.
        let (status, edit_html) = call(&hub.app, hub.get("/mcp/cua-driver/edit")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            edit_html.contains("value=\"macbook\" checked"),
            "{edit_html}"
        );
        assert!(
            !edit_html.contains("value=\"linux-box\" checked"),
            "{edit_html}"
        );
    }

    #[tokio::test]
    async fn case_sensitive_secrets_in_machines_are_refused_before_lowercasing() {
        let hub = SendHub::new();
        // Made up: AWS key prefix + mixed-case high-entropy token.
        let aws_fake = "AKIAIOSFODNN7EXAMPLE";
        let mixed_fake = "Zx8Qw3Lp0Rt7Yv2Nm5Kb9Hc4";
        for (field_name, secret) in [
            ("machines_extra", aws_fake),
            ("machines_extra", mixed_fake),
            ("machine", aws_fake),
            ("machine", mixed_fake),
        ] {
            let (status, body) = call(
                &hub.app,
                post(
                    &hub,
                    "/mcp/save",
                    &form(
                        &hub,
                        &[
                            ("kind", "local"),
                            ("name", "cua-driver"),
                            ("command", "cua-driver"),
                            ("mode", "all"),
                            ("machines_mode", "only"),
                            (field_name, secret),
                        ],
                    ),
                ),
            )
            .await;
            assert_eq!(
                status,
                StatusCode::CONFLICT,
                "{field_name}={secret}: {body}"
            );
            let json: serde_json::Value = serde_json::from_str(&body).unwrap();
            assert_eq!(json["error"], mixtape_core::catalog::secret::REFUSAL);
            assert!(
                !body.contains(secret) && !body.contains(&secret.to_ascii_lowercase()),
                "{body}"
            );
        }
        assert_eq!(mcp_toml(&hub), "", "nothing written to mcp.toml");
    }

    #[tokio::test]
    async fn unscoped_local_server_skipped_on_a_machine_shows_scoping_hint() {
        let hub = SendHub::new();
        let clients = &hub.writer().clients;
        let crate::clients::Paired { id: mac_id, .. } =
            clients.pair("macbook", "me", None).unwrap();
        let crate::clients::Paired { id: lin_id, .. } =
            clients.pair("linux-box", "me", None).unwrap();

        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/save",
                &form(
                    &hub,
                    &[
                        ("kind", "local"),
                        ("name", "cua-driver"),
                        ("command", "~/.local/bin/cua-driver"),
                        ("requires", "~/.local/bin/cua-driver"),
                        ("mode", "all"),
                        ("machines_mode", "all"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");

        let harness = |kind: &str, servers: &[&str]| {
            serde_json::json!({
                "kind": kind, "present": true, "skills_from_mixtape": 0, "skills_outside": 0,
                "broken": 0, "instructions": "missing", "hooks_managed": 0,
                "mcp_from_mixtape": servers.len(), "mcp_servers": servers, "mcp_by_hand": [],
            })
        };
        let mac_report = serde_json::from_value(serde_json::json!({
            "release": 1, "at": 0, "problems": [],
            "harnesses": [harness("claude-code", &["cua-driver"])],
        }))
        .unwrap();
        let lin_report = serde_json::from_value(serde_json::json!({
            "release": 1, "at": 0, "problems": [],
            "mcp_skipped": ["cua-driver"],
            "harnesses": [harness("claude-code", &[])],
        }))
        .unwrap();
        clients
            .record(&mac_id, Some(mac_report), &crate::clients::Build::default())
            .unwrap();
        clients
            .record(&lin_id, Some(lin_report), &crate::clients::Build::default())
            .unwrap();

        // Unscoped + skipped on linux-box -> actionable hint linking straight to #machines.
        let html = page(&hub).await;
        assert!(html.contains("linux-box skipped"), "{html}");
        assert!(
            html.contains("<dt>Machines</dt><dd>All paired</dd>"),
            "{html}"
        );
        assert!(html.contains("Only installed on some machines?"), "{html}");
        assert!(
            html.contains(
                r#"<a class="link-cap" href="/mcp/cua-driver/edit#machines">Limit to specific machines</a>"#
            ),
            "{html}"
        );

        // The edit page exposes the #machines anchor on the Machines fieldset.
        let (status, edit_html) = call(&hub.app, hub.get("/mcp/cua-driver/edit")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            edit_html.contains(r#"<fieldset class="field agents-pick" id="machines">"#),
            "{edit_html}"
        );

        // Once scoped to macbook, the hint disappears.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/save",
                &form(
                    &hub,
                    &[
                        ("old", "cua-driver"),
                        ("kind", "local"),
                        ("name", "cua-driver"),
                        ("command", "~/.local/bin/cua-driver"),
                        ("requires", "~/.local/bin/cua-driver"),
                        ("mode", "all"),
                        ("machines_mode", "only"),
                        ("machine", "macbook"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let scoped_html = page(&hub).await;
        assert!(
            !scoped_html.contains("Only installed on some machines?"),
            "{scoped_html}"
        );
        assert!(
            !scoped_html.contains("Limit to specific machines"),
            "{scoped_html}"
        );
    }

    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn keyless_local_remote_url_and_remote_machine_outside_mcp_import_and_keep() {
        let hub = SendHub::new();
        // 1. Keyless remote HTTPS server in Cursor on the hub machine.
        std::fs::create_dir_all(hub.home.join(".cursor")).unwrap();
        std::fs::write(
            hub.home.join(".cursor/mcp.json"),
            r#"{"mcpServers":{"cursor-docs":{"type":"http","url":"https://docs.example.com/mcp"}}}"#,
        )
        .unwrap();

        // 2. Paired remote machine with keyless URL, keyless stdio, keyed URL, and keyed stdio.
        let clients = &hub.writer().clients;
        let crate::clients::Paired { id, .. } = clients.pair("workstation", "me", None).unwrap();
        let report: mixtape_core::distribution::Report =
            serde_json::from_value(serde_json::json!({
                "release": 1,
                "at": 100,
                "problems": [],
                "harnesses": [{
                    "kind": "claude-code",
                    "present": true,
                    "skills_from_mixtape": 0,
                    "skills_outside": 0,
                    "broken": 0,
                    "instructions": "missing",
                    "hooks_managed": 0,
                    "mcp_outside": [
                        {
                            "key": "mcp:claude-code:~/.claude.json#remote-docs",
                            "name": "remote-docs",
                            "transport": "http",
                            "target": "https://mcp.example.com/mcp",
                            "url": "https://mcp.example.com/mcp",
                            "config": "~/.claude.json"
                        },
                        {
                            "key": "mcp:claude-code:~/.claude.json#remote-tool",
                            "name": "remote-tool",
                            "transport": "stdio",
                            "target": "~/bin/tool-mcp --stdio",
                            "command": "~/bin/tool-mcp",
                            "args": ["--stdio"],
                            "config": "~/.claude.json"
                        },
                        {
                            "key": "mcp:claude-code:~/.claude.json#linear",
                            "name": "linear",
                            "transport": "http",
                            "target": format!("https://mcp.linear.app/mcp?api_key={FAKE}"),
                            "url": format!("https://mcp.linear.app/mcp?api_key={FAKE}"),
                            "has_secrets": true,
                            "secret_env_keys": ["Authorization"],
                            "config": "~/.claude.json"
                        },
                        {
                            "key": "mcp:claude-code:~/.claude.json#gh-stdio",
                            "name": "gh-stdio",
                            "transport": "stdio",
                            "target": "gh-mcp",
                            "has_secrets": true,
                            "secret_env_keys": ["GITHUB_TOKEN"],
                            "config": "~/.claude.json"
                        }
                    ]
                }]
            }))
            .unwrap();
        clients
            .record(&id, Some(report), &crate::clients::Build::default())
            .unwrap();

        // Signed out sees remote outside servers with Sign in to import, never hub-local or secrets.
        let signed_out = Request::get("/mcp")
            .header("tailscale-user-login", LOGIN)
            .body(Body::empty())
            .unwrap();
        let (status, out_html) = call(&hub.app, signed_out).await;
        assert_eq!(status, StatusCode::OK);
        assert!(out_html.contains("remote-docs"), "{out_html}");
        assert!(out_html.contains("workstation"), "{out_html}");
        assert!(out_html.contains("Sign in to import"), "{out_html}");
        assert!(!out_html.contains("cursor-docs"), "{out_html}");
        assert!(!out_html.contains(FAKE), "{out_html}");

        // Signed in sees both local and remote outside servers, with guided link for keyed stdio.
        let html = page(&hub).await;
        assert!(html.contains("cursor-docs") && html.contains("https://docs.example.com/mcp"));
        assert!(html.contains("Import config &amp; add key"), "{html}");
        assert!(
            html.contains(
                "/mcp/new?kind=hub&#38;name=gh-stdio&#38;command=gh-mcp&#38;secret_env=GITHUB_TOKEN"
            ),
            "{html}"
        );
        assert!(!html.contains(FAKE));

        // 1-click import of local keyless remote HTTPS server (Cursor).
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/bring-in",
                &form(
                    &hub,
                    &[
                        ("agent", "cursor"),
                        ("file", "~/.cursor/mcp.json"),
                        ("name", "cursor-docs"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(mcp_toml(&hub).contains("url = \"https://docs.example.com/mcp\""));

        // 1-click import of remote keyless HTTPS server.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/bring-in/remote",
                &form(
                    &hub,
                    &[
                        ("machine", "workstation"),
                        ("agent", "claude-code"),
                        ("key", "mcp:claude-code:~/.claude.json#remote-docs"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(mcp_toml(&hub).contains("url = \"https://mcp.example.com/mcp\""));

        // 1-click import of remote keyless stdio (scoped to workstation).
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/bring-in/remote",
                &form(
                    &hub,
                    &[
                        ("machine", "workstation"),
                        ("agent", "claude-code"),
                        ("key", "mcp:claude-code:~/.claude.json#remote-tool"),
                        ("has_machine_only", "1"),
                        ("machine_only", "1"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let toml = mcp_toml(&hub);
        assert!(toml.contains("command = \"~/bin/tool-mcp\""), "{toml}");
        assert!(toml.contains("machines = [\"workstation\"]"), "{toml}");

        // 1-click guided import of remote keyed URL -> redirects to ?key=need&name=linear#key-linear.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/bring-in/remote",
                &form(
                    &hub,
                    &[
                        ("machine", "workstation"),
                        ("agent", "claude-code"),
                        ("key", "mcp:claude-code:~/.claude.json#linear"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let json: serde_json::Value = serde_json::from_str(&body).unwrap();
        let next = json["next"].as_str().unwrap();
        assert!(
            next.contains("key=need") && next.contains("name=linear"),
            "{next}"
        );
        let toml = mcp_toml(&hub);
        assert!(
            toml.contains("key = \"linear\"") && !toml.contains(FAKE),
            "{toml}"
        );

        // Leave it outside hides gh-stdio via /import/keep.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/import/keep",
                &format!(
                    "csrf={}&key=mcp%3Aworkstation%3Aclaude-code%3A~%2F.claude.json%23gh-stdio",
                    hub.csrf
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let after = page(&hub).await;
        assert!(!after.contains("gh-stdio"), "{after}");
    }

    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn redacted_urls_fall_back_to_guided_setup_and_keep_keys_are_machine_scoped() {
        let hub = SendHub::new();

        // 1. Hub-local server with a >300-char URL (truncated with `…`) and a shared-name server.
        let long_path = "a".repeat(320);
        std::fs::write(
            hub.home.join(".claude.json"),
            format!(
                r#"{{"mcpServers":{{"trunc-local":{{"type":"http","url":"https://docs.example.com/{long_path}"}},"shared":{{"command":"local-shared"}}}}}}"#
            ),
        )
        .unwrap();

        // 2. Paired remote machine with:
        //    - path-token URL redacted to `https://mcp.example.com/…`
        //    - keyed URL with clean URL (should render cleanup_notice without backticks)
        //    - same-named `shared` server in ~/.claude.json
        let clients = &hub.writer().clients;
        let crate::clients::Paired { id, .. } = clients.pair("workstation", "me", None).unwrap();
        let report: mixtape_core::distribution::Report =
            serde_json::from_value(serde_json::json!({
                "release": 1,
                "at": 100,
                "problems": [],
                "harnesses": [{
                    "kind": "claude-code",
                    "present": true,
                    "skills_from_mixtape": 0,
                    "skills_outside": 0,
                    "broken": 0,
                    "instructions": "missing",
                    "hooks_managed": 0,
                    "mcp_outside": [
                        {
                            "key": "mcp:claude-code:~/.claude.json#path-tok",
                            "name": "path-tok",
                            "transport": "http",
                            "target": format!("https://mcp.example.com/v1/{FAKE}/mcp"),
                            "url": format!("https://mcp.example.com/v1/{FAKE}/mcp"),
                            "has_secrets": true,
                            "secret_env_keys": ["Authorization"],
                            "config": "~/.claude.json"
                        },
                        {
                            "key": "mcp:claude-code:~/.claude.json#keyed-clean",
                            "name": "keyed-clean",
                            "transport": "http",
                            "target": "https://clean.example.com/mcp",
                            "url": "https://clean.example.com/mcp",
                            "has_secrets": true,
                            "secret_env_keys": ["Authorization"],
                            "config": "~/.claude.json"
                        },
                        {
                            "key": "mcp:claude-code:~/.claude.json#shared",
                            "name": "shared",
                            "transport": "stdio",
                            "target": "remote-shared",
                            "command": "remote-shared",
                            "config": "~/.claude.json"
                        }
                    ]
                }]
            }))
            .unwrap();
        clients
            .record(&id, Some(report), &crate::clients::Build::default())
            .unwrap();

        let html = page(&hub).await;
        // Redacted path-token URL falls back to guided `/mcp/new` without prefilling `…`.
        assert!(
            html.contains(
                "/mcp/new?kind=remote&#38;name=path-tok&#38;auth=key&#38;secret_key=path-tok"
            ),
            "expected guided link without redacted URL for path-tok: {html}"
        );
        // Truncated local URL also falls back to guided `/mcp/new` without `…`.
        assert!(
            html.contains("/mcp/new?kind=remote&#38;name=trunc-local"),
            "expected guided link for trunc-local: {html}"
        );
        // Keyed clean URL card displays cleanup_notice with no literal backticks.
        assert!(
            html.contains("Run claude mcp remove keyed-clean -s user"),
            "expected cleanup_notice on importable_keyed_url card: {html}"
        );
        assert!(
            !html.contains("`claude mcp remove"),
            "literal backticks should not appear in cleanup copy: {html}"
        );

        // Direct 1-click POST for local truncated URL is refused and never writes `…` into mcp.toml.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/bring-in",
                &form(
                    &hub,
                    &[
                        ("agent", "claude-code"),
                        ("file", "~/.claude.json"),
                        ("name", "trunc-local"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT, "{body}");
        assert!(!mcp_toml(&hub).contains('…'));

        // Direct 1-click POST for remote path-token redacted URL is refused and never writes `…`.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/mcp/bring-in/remote",
                &form(
                    &hub,
                    &[
                        ("machine", "workstation"),
                        ("agent", "claude-code"),
                        ("key", "mcp:claude-code:~/.claude.json#path-tok"),
                    ],
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT, "{body}");
        assert!(!mcp_toml(&hub).contains('…'));

        // Dismissing hub-local `shared` must NOT hide remote `workstation`'s `shared`.
        let (status, body) = call(
            &hub.app,
            post(
                &hub,
                "/import/keep",
                &format!(
                    "csrf={}&key=mcp%3Aclaude-code%3A~%2F.claude.json%23shared",
                    hub.csrf
                ),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let after = page(&hub).await;
        assert!(
            !after.contains("data-key=\"claude-code/shared\""),
            "hub-local shared should be hidden: {after}"
        );
        assert!(
            after.contains("data-key=\"remote/workstation/claude-code/shared\""),
            "remote workstation shared must still be visible: {after}"
        );
    }
}
