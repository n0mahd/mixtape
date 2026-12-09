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
use mixtape_core::catalog::mcp::{GatewayMode, HarnessFilter, LocalServer, UNIFIED_GATEWAY_ENTRY};
use mixtape_core::catalog::mcp_gateway::{EnvValue, GatewayKind, GatewayServer};
use mixtape_core::catalog::secret::{HIDDEN, mask_command, secret_env};
use mixtape_core::kernel::{HarnessKind, Scope};
use mixtape_fs::mcp::{OutsideServer, ServerInput};

use crate::change::{ChangeError, Owner, RepoChange, respond};
use crate::review::{escaped, quoted};
use crate::views::Page;
use crate::{AppError, AppState, ListQuery};

/// The agents Mixtape writes MCP servers for (decision 0055 + T3 Code).
pub(crate) const MCP_AGENTS: [HarnessKind; 6] = [
    HarnessKind::ClaudeCode,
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

/// The agents mixtaped can point at the hub's gateway: they read the gateway token from a
/// file (Claude Code's `headersHelper`, `OpenCode`'s `{file:}`, Pi's `!cmd`). Codex and
/// Antigravity take a token only inline or from their environment, so they get none.
pub(crate) const GATEWAY_AGENTS: [HarnessKind; 3] = [
    HarnessKind::ClaudeCode,
    HarnessKind::OpenCode,
    HarnessKind::Pi,
];

const K_HUB: &str = r#"<svg class="kind-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="20" height="8" x="2" y="2" rx="1"/><rect width="20" height="8" x="2" y="14" rx="1"/><path d="M6 6h.01M6 18h.01"/></svg>"#;
const K_REMOTE: &str = r#"<svg class="kind-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="M2 12h20M12 2a15.3 15.3 0 0 1 0 20M12 2a15.3 15.3 0 0 0 0 20"/></svg>"#;

/// Shown for a remote server outside Mixtape that holds no key.
pub(crate) const REMOTE_BY_HAND: &str =
    "Stays here: add it to mcp.toml as kind = \"remote\" with its url.";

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
    /// `all`, `only` or `except`.
    pub mode: &'static str,
    pub marks: Vec<Agent>,
    pub meta: String,
    pub flag: String,
    pub grid: Vec<GridRow>,
    pub notes: Vec<String>,
}

#[derive(Clone, Debug)]
pub(crate) struct OutsideRow {
    pub agent: Agent,
    pub name: String,
    pub machine: String,
    pub file: String,
    pub shown: String,
    pub env_names: Vec<String>,
    /// Why it can't be brought in; empty when it can.
    pub stays: String,
    /// It holds a key that Bring in can move into the hub's keystore.
    pub keyed: bool,
    pub also_in_mixtape: bool,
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

pub(crate) struct FormView {
    /// The server's name before this edit; empty for a new one.
    pub old: String,
    pub name: String,
    pub description: String,
    pub command: String,
    pub args: String,
    pub env: String,
    pub requires: String,
    pub mode: String,
    pub agents: Vec<AgentChoice>,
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

/// The servers agents on the hub's own machine have outside Mixtape.
fn outside_rows(s: &AppState, hub: &str, names: &[&str]) -> Vec<OutsideRow> {
    let home = s.sources.home.to_string_lossy().into_owned();
    mixtape_fs::mcp::scan_outside(&s.sources.home)
        .into_iter()
        .map(|o: OutsideServer| OutsideRow {
            agent: agent(o.kind),
            also_in_mixtape: names.contains(&o.found.name.as_str()),
            keyed: o.found.key_held
                && crate::mcp_bring_key::movable(s, o.kind, &o.file, &o.found.name).is_ok(),
            stays: if o.found.key_held {
                crate::mcp_bring_key::movable(s, o.kind, &o.file, &o.found.name)
                    .err()
                    .map_or_else(String::new, |why| format!("Stays here: {why}"))
            } else if o.found.remote {
                REMOTE_BY_HAND.to_owned()
            } else {
                String::new()
            },
            name: o.found.name,
            machine: hub.to_owned(),
            file: o.file,
            shown: o
                .found
                .shown
                .split(' ')
                .map(|w| home_relative(w, &home))
                .collect::<Vec<_>>()
                .join(" "),
            env_names: o.found.env.into_keys().collect(),
        })
        .collect()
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
                &|_| true,
                &|k| sv.wants(k),
                &clients,
                hub,
            );
            let skipped_on: Vec<&str> = clients
                .iter()
                .filter(|c| {
                    c.report
                        .as_ref()
                        .is_some_and(|r| r.mcp_skipped.iter().any(|n| n == sv.name.as_str()))
                })
                .map(|c| c.machine.as_str())
                .collect();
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
    let outside = if signed_in {
        outside_rows(s, hub, &names)
    } else {
        Vec::new()
    };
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

fn blank_form(base: String) -> FormView {
    FormView {
        old: String::new(),
        name: String::new(),
        description: String::new(),
        command: String::new(),
        args: String::new(),
        env: String::new(),
        requires: String::new(),
        mode: "all".to_owned(),
        agents: MCP_AGENTS
            .iter()
            .map(|&k| AgentChoice {
                agent: agent(k),
                checked: false,
            })
            .collect(),
        base,
        error: String::new(),
    }
}

async fn show_form(
    s: &AppState,
    headers: &HeaderMap,
    f: FormView,
    title: &str,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let mut page = s.page(headers, "/mcp", title, &snap, &Scope::Global, false);
    "mcp.toml".clone_into(&mut page.totals);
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
) -> Result<Response, AppError> {
    let f = blank_form(current(&s).1);
    show_form(&s, &headers, f, "Add an MCP server").await
}

pub(crate) async fn edit_form(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let server = snap
        .catalog
        .mcp_servers
        .iter()
        .find(|sv| sv.name.as_str() == name)
        .ok_or(AppError::NotFound)?;
    let mut f = blank_form(current(&s).1);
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
    let (mode, marks) = mode_and_marks(server);
    mode.clone_into(&mut f.mode);
    for c in &mut f.agents {
        c.checked = marks.iter().any(|m| m.id == c.agent.id);
    }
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

/// The form as a server, or why it can't be one (never quoting a value).
fn input_of(form: &[(String, String)]) -> Result<ServerInput, String> {
    let mut env = BTreeMap::new();
    for line in lines(field(form, "env")) {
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
    let chosen: std::collections::BTreeSet<HarnessKind> = MCP_AGENTS
        .iter()
        .copied()
        .filter(|k| {
            form.iter()
                .any(|(key, _)| key == &format!("agent-{}", k.id()))
        })
        .collect();
    let harnesses = match field(form, "mode") {
        "only" | "except" if chosen.is_empty() => {
            return Err("Pick at least one agent, or choose Every agent.".to_owned());
        }
        "only" => Some(HarnessFilter::Only(chosen)),
        "except" => Some(HarnessFilter::Except(chosen)),
        _ => None,
    };
    let command = field(form, "command").trim().to_owned();
    if command.is_empty() {
        return Err("Give the command that starts the server.".to_owned());
    }
    Ok(ServerInput {
        description: field(form, "description").trim().to_owned(),
        command,
        args: lines(field(form, "args")),
        env,
        requires: lines(field(form, "requires")),
        harnesses,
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
    let input = match input_of(&form) {
        Ok(i) => i,
        Err(msg) => return Ok(refuse(msg)),
    };
    // Checked here first, so the refusal never waits on git.
    if let Err(e) = mixtape_fs::mcp::check_server(&name, &input) {
        return Ok(refuse(e.0));
    }
    if runs_from_repo(&s, &name, &input) {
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
            mixtape_fs::mcp::set_server(text, old_name.as_deref(), &edit_name, &input)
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

/// Copies a server an agent has outside Mixtape into `mcp.toml`. The server is read again
/// from the agent's file here; nothing the browser sends but its name and where it is.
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
    let found = mixtape_fs::mcp::scan_outside(&s.sources.home)
        .into_iter()
        .find(|o| o.kind.id() == agent_id && o.file == file && o.found.name == name);
    let Some(o) = found else {
        return Ok(refuse(
            "That server is no longer in the agent's config. Reload the page.",
        ));
    };
    let input = match outside_input(&s, &o) {
        Ok(input) => input,
        Err(why) => return Ok(refuse(&why)),
    };
    let new_name = name.to_owned();
    let outcome = change_file(
        &s,
        crate::change::Actor::Owner {
            headers: &headers,
            csrf: field(&form, "csrf"),
        },
        field(&form, "base"),
        format!("Bring the MCP server {name} into Mixtape"),
        Box::new(move |text| {
            mixtape_fs::mcp::set_server(text, None, &new_name, &input).map_err(|e| e.0)
        }),
    )
    .await;
    Ok(match outcome {
        Ok(o) => respond(&s, &headers, &o, &format!("/mcp#server-{name}")).await,
        Err(e) => e.into_response(&headers),
    })
}

#[cfg(test)]
mod tests {
    use axum::body::Body;
    use axum::http::{Request, StatusCode, header};

    use std::fmt::Write as _;

    use crate::distribute::tests::{SendHub, call, git};

    const ORIGIN: &str = "https://hub.test";
    const LOGIN: &str = "owner@github";
    /// Made up, shaped like a GitHub token; not a real credential.
    const FAKE: &str = "ghp_000000000000000000000000000000000000";

    fn post(hub: &SendHub, path: &str, body: &str) -> Request<Body> {
        Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::ACCEPT, "application/json")
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            )
            .body(Body::from(body.to_owned()))
            .unwrap()
    }

    fn enc(s: &str) -> String {
        s.bytes()
            .map(|b| {
                if b.is_ascii_alphanumeric() || b"-_.~".contains(&b) {
                    (b as char).to_string()
                } else {
                    format!("%{b:02X}")
                }
            })
            .collect()
    }

    fn base(hub: &SendHub) -> String {
        let text = std::fs::read_to_string(hub.knowledge.join("mcp.toml")).unwrap_or_default();
        mixtape_fs::edit::content_hash(&text)
    }

    fn form(hub: &SendHub, fields: &[(&str, &str)]) -> String {
        let mut out = format!("csrf={}&base={}", hub.csrf, base(hub));
        for (k, v) in fields {
            let _ = write!(out, "&{k}={}", enc(v));
        }
        out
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
}
