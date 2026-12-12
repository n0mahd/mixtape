//! The owner's CLI API (`/api/admin/*` beyond machines): everything the hub's pages do,
//! for `mxtp` and scripts, as JSON.
//!
//! Every route checks the owner's CLI token first (`Authorization: Bearer`, compared by
//! SHA-256 hash in constant time in [`crate::tokens::CliTokens`]): no token, or a revoked
//! one, is `401`; a hub that can't write (no state folder, so no tokens either) is `403`.
//! Requests still pass the hub's Tailscale login check like every other.
//!
//! Each handler only reads its input, calls the same operation the pages or the built-in
//! MCP server call (`core_mcp::read` and `core_mcp::write`, `skill_ops`, `skills_place`,
//! `memory_ops`, `import`, `proposal_review`, `updates`, `mcp`), with
//! [`Actor::Cli`], and answers. What a CLI token may do, and what it may never do:
//! - It commits to git (`Mixtape-Change: cli`) and, while background sync is on, the hub
//!   sends it as a delegated update, exactly like a save in the pages (decision 0108). It
//!   can pause background sync.
//! - It can never sign with a passkey, resume background sync, enrol or remove a passkey,
//!   or get a new passkey list or a new mxtp build to machines: those need the owner's
//!   tap on the hub, and a change waiting for one is answered with `needs_passkey: true`
//!   and the hub's address.
//! - It can set or remove an MCP key in the keystore (write-only): a key's value is never
//!   answered, logged or listed, only its name.

use std::collections::BTreeSet;
use std::sync::Arc;

use axum::Json;
use axum::Router;
use axum::extract::{FromRequestParts, Path, Query, State};
use axum::http::StatusCode;
use axum::http::request::Parts;
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post, put};
use mixtape_core::catalog::{ClaudeAgentsMd, MachineMode, SkillHome, validate_machine_name};
use mixtape_core::kernel::{HarnessKind, Slug};
use mixtape_keystore::Secret;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use crate::change::{self, Actor, ChangeError, Outcome};
use crate::core_mcp::write::{Refusal, WriteResult};
use crate::core_mcp::{ToolOutcome, read, write};
use crate::distribute::AutoReleaseOutcome;
use crate::edit::{Settings, Writer};
use crate::tokens::CliAuth;
use crate::{AppState, import, memory_ops, proposal_review, skills_place, updates};

/// The CLI's routes. `lib.rs` merges them into the hub's router.
pub(crate) fn routes() -> Router<AppState> {
    Router::new()
        .route("/api/admin/skills", get(skills_list))
        .route("/api/admin/skills/github", post(skills_github))
        .route("/api/admin/skills/outside", get(skills_outside))
        .route("/api/admin/skills/import", post(skills_import))
        .route("/api/admin/skills/updates/check", post(updates_check))
        .route("/api/admin/skills/updates/apply", post(updates_apply))
        .route(
            "/api/admin/skills/{home}/{name}",
            get(skill_get).put(skill_put).delete(skill_delete),
        )
        .route("/api/admin/skills/{home}/{name}/agents", post(skill_agents))
        .route(
            "/api/admin/skills/{home}/{name}/machines",
            get(skill_machines_get).post(skill_machines_post),
        )
        .route("/api/admin/skills/{home}/{name}/scope", post(skill_scope))
        .route("/api/admin/instructions", get(instructions_list))
        .route("/api/admin/instructions/claude-mode", post(claude_mode))
        .route("/api/admin/instructions/outside", get(instructions_outside))
        .route("/api/admin/instructions/import", post(instructions_import))
        .route(
            "/api/admin/instructions/{scope}/{file}/agents",
            post(instruction_agents),
        )
        .route(
            "/api/admin/instructions/{scope}",
            get(instruction_get).put(instruction_put),
        )
        .route("/api/admin/memory", get(memory_list))
        .route("/api/admin/memory/outside", get(memory_outside))
        .route("/api/admin/memory/import", post(memory_import))
        .route(
            "/api/admin/memory/{*name}",
            get(memory_get).put(memory_put).delete(memory_delete),
        )
        .route("/api/admin/hooks", get(hooks_list))
        .route("/api/admin/hooks/import", post(hooks_import))
        .route(
            "/api/admin/hooks/{scope}/{name}",
            get(hook_get).put(hook_put).delete(hook_delete),
        )
        .route(
            "/api/admin/hooks/{scope}/{name}/enabled",
            post(hook_set_enabled),
        )
        .route("/api/admin/mcp", get(mcp_list))
        .route("/api/admin/mcp/outside", get(mcp_outside))
        .route("/api/admin/mcp/import", post(mcp_import))
        .route("/api/admin/mcp/secrets", get(secrets_list))
        .route(
            "/api/admin/mcp/secrets/{name}",
            put(secret_put).delete(secret_delete),
        )
        .route("/api/admin/mcp/{name}", put(mcp_put).delete(mcp_delete))
        .route("/api/admin/subagents", get(subagents_list))
        .route("/api/admin/subagents/outside", get(subagents_outside))
        .route("/api/admin/subagents/import", post(subagents_import))
        .route("/api/admin/proposals", get(proposals_list))
        .route("/api/admin/proposals/{id}/approve", post(proposal_approve))
        .route("/api/admin/proposals/{id}/decline", post(proposal_decline))
        .route(
            "/api/admin/settings",
            get(settings_get).patch(settings_patch),
        )
        .route("/api/admin/dream", get(dream_get).patch(dream_patch))
        .route("/api/admin/sync", get(sync_status))
        .route("/api/admin/sync/lock", post(sync_lock))
        .route("/api/admin/sync/pause", post(sync_lock))
}

// ---------------------------------------------------------------- access and answers

/// The CLI's checked token and the hub's writer. A handler on `/api/admin/*` takes one,
/// so it can't run, read the store or check its body without an active CLI token.
pub(crate) struct Cli {
    pub(crate) w: Arc<Writer>,
    pub(crate) auth: CliAuth,
}

impl FromRequestParts<AppState> for Cli {
    type Rejection = Response;

    /// Refused: `403` on a read-only hub, `401` without an active CLI token.
    fn from_request_parts(
        parts: &mut Parts,
        s: &AppState,
    ) -> impl Future<Output = Result<Self, Response>> + Send {
        let checked = match s.writer.as_ref() {
            None => Err(error(
                StatusCode::FORBIDDEN,
                "This hub is read-only, so it has no CLI tokens and changes nothing.",
            )),
            Some(w) => w
                .tokens
                .check(&parts.headers)
                .map(|auth| Self {
                    w: Arc::clone(w),
                    auth,
                })
                .ok_or_else(|| {
                    error(
                        StatusCode::UNAUTHORIZED,
                        "Invalid or missing CLI token. Create one in Settings → CLI tokens, then run `mxtp login <hub-url>`.",
                    )
                }),
        };
        std::future::ready(checked)
    }
}

/// A refusal on its way out (boxed: a `Response` is large next to what succeeds).
type Refused = Box<Response>;

fn error(status: StatusCode, message: &str) -> Response {
    crate::change::json_error(status, message)
}

pub(crate) fn change_error(e: ChangeError) -> Response {
    match e {
        ChangeError::ReadOnly => error(StatusCode::FORBIDDEN, "This hub is read-only."),
        ChangeError::Forbidden => error(StatusCode::UNAUTHORIZED, "Not authorised."),
        ChangeError::Refused(m) => error(StatusCode::CONFLICT, &m),
    }
}

fn refusal(r: &Refusal) -> Response {
    let status = match r.reason {
        "not found" => StatusCode::NOT_FOUND,
        "invalid arguments" | "invalid input" | "secret detected" => StatusCode::BAD_REQUEST,
        "read-only hub" => StatusCode::FORBIDDEN,
        "forbidden" => StatusCode::UNAUTHORIZED,
        _ => StatusCode::CONFLICT,
    };
    error(status, &r.message)
}

/// A read tool's answer as the API's.
fn read_answer(out: ToolOutcome) -> Response {
    match out {
        ToolOutcome::Ok(v) => Json(v).into_response(),
        ToolOutcome::Err { message, .. } if message.contains("not found") => {
            error(StatusCode::NOT_FOUND, &message)
        }
        ToolOutcome::Err {
            audit_reason,
            message,
        } => refusal(&Refusal {
            reason: audit_reason,
            message,
        }),
        ToolOutcome::Unknown => error(StatusCode::NOT_FOUND, "Unknown."),
    }
}

/// What a CLI write did, for `mxtp` to print and scripts to read.
#[derive(Debug, Serialize, Deserialize)]
pub(crate) struct Saved {
    /// A commit was made.
    pub committed: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub commit_sha: Option<String>,
    pub files: Vec<String>,
    /// Background sync sent it to the machines as a delegated update.
    pub sent: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub update: Option<u64>,
    /// It reaches machines only after the owner's passkey tap on the hub.
    pub needs_passkey: bool,
    /// Why background sync couldn't send it, when it tried.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub reasons: Vec<String>,
    pub hub_url: String,
    /// One line to print.
    pub message: String,
}

/// The answer to a change the CLI made: committed, and sent by background sync when it is
/// on (any change but a new passkey list), or waiting for the owner to resume it.
pub(crate) async fn saved(
    s: &AppState,
    w: &Writer,
    outcome: &Outcome,
    files: Vec<String>,
) -> Response {
    Json(saved_body(s, w, outcome, files).await).into_response()
}

async fn saved_body(
    s: &AppState,
    w: &Writer,
    outcome: &Outcome,
    files: Vec<String>,
) -> serde_json::Value {
    let hub_url = w.origin().to_owned();
    let mut out = Saved {
        committed: false,
        commit_sha: None,
        files,
        sent: false,
        update: None,
        needs_passkey: false,
        reasons: Vec::new(),
        hub_url: hub_url.clone(),
        message: "Nothing changed.".to_owned(),
    };
    let Outcome::Committed { sha, .. } = outcome else {
        return json!(out);
    };
    out.committed = true;
    out.commit_sha = Some(sha.clone());
    match crate::distribute::try_auto_release(s).await {
        AutoReleaseOutcome::Released(n) => {
            out.sent = true;
            out.update = Some(n);
            out.message = format!("Saved to hub and sent to your machines as update {n}.");
        }
        AutoReleaseOutcome::UpToDate => {
            "Saved to hub; your machines already have it.".clone_into(&mut out.message);
        }
        AutoReleaseOutcome::NeedsPasskey(reasons) => {
            out.needs_passkey = true;
            out.reasons = reasons;
            out.message = format!(
                "Saved to hub. Your passkeys changed, so the next update needs your passkey: open {hub_url}/settings#updates."
            );
        }
        AutoReleaseOutcome::Failed(e) => {
            out.message = format!("Saved to hub. Background sync sends it once it can: {e}");
            out.reasons = vec![e];
        }
        AutoReleaseOutcome::NotDelegated => {
            out.needs_passkey = true;
            out.message = format!(
                "Saved to hub. Background sync is paused: resume it with your passkey at {hub_url}/settings#sync."
            );
        }
    }
    json!(out)
}

async fn written(s: &AppState, w: &Writer, result: WriteResult) -> Response {
    match result {
        Ok(done) => saved(s, w, &done.outcome, done.files).await,
        Err(r) => refusal(&r),
    }
}

async fn changed(
    s: &AppState,
    w: &Writer,
    result: Result<Outcome, ChangeError>,
    files: Vec<String>,
) -> Response {
    match result {
        Ok(outcome) => saved(s, w, &outcome, files).await,
        Err(e) => change_error(e),
    }
}

fn parse_home(s: &AppState, raw: &str) -> Result<SkillHome, Refused> {
    read::parse_skill_home(s, raw).map_err(|m| Box::new(error(StatusCode::BAD_REQUEST, &m)))
}

fn slug(raw: &str, what: &str) -> Result<Slug, Refused> {
    Slug::new(raw.trim()).map_err(|_| {
        Box::new(error(
            StatusCode::BAD_REQUEST,
            &format!("That isn't a {what} name."),
        ))
    })
}

// ---------------------------------------------------------------- skills

#[derive(Default, Deserialize)]
struct ScopeQuery {
    #[serde(default)]
    scope: Option<String>,
    #[serde(default)]
    file: Option<String>,
}

async fn skills_list(State(s): State<AppState>, _: Cli, Query(q): Query<ScopeQuery>) -> Response {
    read_answer(read::list_skills(&s, json!({ "scope": q.scope })).await)
}

async fn skill_get(
    State(s): State<AppState>,
    _: Cli,
    Path((home, name)): Path<(String, String)>,
    Query(q): Query<ScopeQuery>,
) -> Response {
    let mut args = json!({ "name": name, "scope": home });
    if let Some(f) = q.file {
        args["file"] = json!(f);
    }
    read_answer(read::read_skill(&s, args).await)
}

#[derive(Deserialize)]
struct SkillBody {
    content: String,
    #[serde(default)]
    files: Vec<Value>,
}

async fn skill_put(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path((home, name)): Path<(String, String)>,
    Json(body): Json<SkillBody>,
) -> Response {
    let args = json!({ "name": name, "scope": home, "content": body.content, "files": body.files });
    let result = write::upsert_skill(&s, Actor::Cli(&auth), args).await;
    written(&s, &w, result).await
}

async fn skill_delete(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path((home, name)): Path<(String, String)>,
) -> Response {
    let result = write::delete_skill(
        &s,
        Actor::Cli(&auth),
        json!({ "name": name, "scope": home }),
    )
    .await;
    written(&s, &w, result).await
}

#[derive(Deserialize)]
struct AgentsBody {
    /// An agent's id (`claude-code`, `codex`, …); none for every agent.
    #[serde(default)]
    agent: Option<String>,
    on: bool,
}

/// The skill named, as the store has it now.
async fn known_skill(s: &AppState, home: &SkillHome, name: &Slug) -> Result<(), Refused> {
    let snap = s.snapshot().await.map_err(|_| {
        Box::new(error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the store.",
        ))
    })?;
    if snap
        .catalog
        .skills
        .iter()
        .any(|k| &k.home == home && &k.name == name)
    {
        Ok(())
    } else {
        Err(Box::new(error(
            StatusCode::NOT_FOUND,
            &format!("Skill {name} isn't in {}.", home.key()),
        )))
    }
}

async fn skill_agents(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path((home, name)): Path<(String, String)>,
    Json(body): Json<AgentsBody>,
) -> Response {
    let (home, name) = match (parse_home(&s, &home), slug(&name, "skill")) {
        (Ok(h), Ok(n)) => (h, n),
        (Err(r), _) | (_, Err(r)) => return *r,
    };
    if let Err(r) = known_skill(&s, &home, &name).await {
        return *r;
    }
    let agent = match body.agent.as_deref().map(str::trim) {
        None | Some("" | "all") => None,
        Some(id) => match id.parse::<HarnessKind>().ok().filter(|k| !k.is_host()) {
            Some(k) => Some(k),
            None => return error(StatusCode::BAD_REQUEST, &format!("Unknown agent {id:?}.")),
        },
    };
    let result =
        skills_place::set_agents(&s, Actor::Cli(&auth), vec![(home, name)], agent, body.on).await;
    changed(
        &s,
        &w,
        result,
        vec![mixtape_core::catalog::PLACEMENTS_FILE.to_owned()],
    )
    .await
}

#[derive(Deserialize)]
struct SkillMachinesBody {
    #[serde(default)]
    machine: Option<String>,
    #[serde(default)]
    mode: Option<String>,
    #[serde(default)]
    reset: bool,
}

async fn skill_machines_get(
    State(s): State<AppState>,
    Cli { w, .. }: Cli,
    Path((home, name)): Path<(String, String)>,
) -> Response {
    let (home, name) = match (parse_home(&s, &home), slug(&name, "skill")) {
        (Ok(h), Ok(n)) => (h, n),
        (Err(r), _) | (_, Err(r)) => return *r,
    };
    let Ok(snap) = s.snapshot().await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the store.",
        );
    };
    let Some(skill) = snap
        .catalog
        .skills
        .iter()
        .find(|k| k.home == home && k.name == name)
    else {
        return error(
            StatusCode::NOT_FOUND,
            &format!("Skill {name} isn't in {}.", home.key()),
        );
    };
    let placement = snap.catalog.placements.of(&skill.home, &skill.name);
    let clients = w.clients.list();
    let machine_requires: &[String] = match skill.home {
        SkillHome::Project(_) => &[],
        _ => &skill.requires,
    };
    let view = crate::views::skill_machines(
        placement,
        skill.name.as_str(),
        machine_requires,
        &clients,
        &s.hub,
        false,
    );
    let machines: Vec<Value> = view
        .rows
        .iter()
        .map(|r| {
            json!({
                "name": r.name,
                "hub": r.hub,
                "active": r.active,
                "mode": r.mode,
                "subtitle": r.subtitle,
            })
        })
        .collect();
    Json(json!({
        "skill": skill.name.as_str(),
        "scope": skill.home.key(),
        "requires": skill.requires,
        "machines_off": placement.machines_off.iter().collect::<Vec<_>>(),
        "machines_on": placement.machines_on.iter().collect::<Vec<_>>(),
        "machines": machines,
    }))
    .into_response()
}

async fn skill_machines_post(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path((home, name)): Path<(String, String)>,
    Json(body): Json<SkillMachinesBody>,
) -> Response {
    let (home, name) = match (parse_home(&s, &home), slug(&name, "skill")) {
        (Ok(h), Ok(n)) => (h, n),
        (Err(r), _) | (_, Err(r)) => return *r,
    };
    if let Err(r) = known_skill(&s, &home, &name).await {
        return *r;
    }
    let result = if body.reset {
        if body.machine.is_some() || body.mode.is_some() {
            return error(
                StatusCode::BAD_REQUEST,
                "Cannot combine reset with machine or mode.",
            );
        }
        skills_place::reset_machines(&s, Actor::Cli(&auth), home, name).await
    } else {
        let Some(raw_machine) = body.machine.as_deref() else {
            return error(
                StatusCode::BAD_REQUEST,
                "Name a machine or pass reset: true.",
            );
        };
        let machine = match validate_machine_name(raw_machine) {
            Ok(clean) => clean.to_owned(),
            Err(msg) => return error(StatusCode::BAD_REQUEST, msg),
        };
        let Some(raw_mode) = body.mode.as_deref() else {
            return error(
                StatusCode::BAD_REQUEST,
                "Say mode: \"auto\", \"on\", or \"off\".",
            );
        };
        let Some(mode) = MachineMode::from_id(raw_mode) else {
            return error(
                StatusCode::BAD_REQUEST,
                &format!("Unknown mode {raw_mode:?}. Say \"auto\", \"on\", or \"off\"."),
            );
        };
        skills_place::set_machine(&s, Actor::Cli(&auth), home, name, machine, mode).await
    };
    changed(
        &s,
        &w,
        result,
        vec![mixtape_core::catalog::PLACEMENTS_FILE.to_owned()],
    )
    .await
}

#[derive(Deserialize)]
struct ScopeBody {
    /// Projects to use the skill in only; none (or empty) for every project.
    #[serde(default)]
    projects: Option<Vec<String>>,
}

async fn skill_scope(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path((home, name)): Path<(String, String)>,
    Json(body): Json<ScopeBody>,
) -> Response {
    let (home, name) = match (parse_home(&s, &home), slug(&name, "skill")) {
        (Ok(h), Ok(n)) => (h, n),
        (Err(r), _) | (_, Err(r)) => return *r,
    };
    if matches!(home, SkillHome::Project(_)) {
        return error(
            StatusCode::BAD_REQUEST,
            "A project's skill is used in its project only; scope applies to Global skills.",
        );
    }
    if let Err(r) = known_skill(&s, &home, &name).await {
        return *r;
    }
    let projects = match body.projects.filter(|p| !p.is_empty()) {
        None => None,
        Some(list) => {
            let mut set = BTreeSet::new();
            for raw in list {
                let Ok(p) = Slug::new(raw.trim()) else {
                    return error(
                        StatusCode::BAD_REQUEST,
                        &format!("{raw:?} isn't a project."),
                    );
                };
                if !s.sources.projects.iter().any(|x| x.name == p) {
                    return error(
                        StatusCode::BAD_REQUEST,
                        &format!("Project {p} isn't registered on this hub."),
                    );
                }
                set.insert(p);
            }
            Some(set)
        }
    };
    let result = skills_place::set_use(&s, Actor::Cli(&auth), home, name, projects).await;
    changed(
        &s,
        &w,
        result,
        vec![mixtape_core::catalog::PLACEMENTS_FILE.to_owned()],
    )
    .await
}

#[derive(Deserialize)]
struct GithubBody {
    /// `owner/repo`, a GitHub URL, or one with a folder (`…/tree/main/skills/pdf`).
    repo: String,
    #[serde(default)]
    git_ref: Option<String>,
    /// `private` (Global, the default) or a registered project.
    #[serde(default)]
    target: Option<String>,
    /// Skills to install by name; none installs every one found.
    #[serde(default)]
    names: Vec<String>,
}

async fn skills_github(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Json(body): Json<GithubBody>,
) -> Response {
    let result = updates::discover::install_named(
        &s,
        Actor::Cli(&auth),
        &body.repo,
        body.git_ref.as_deref(),
        body.target.as_deref().unwrap_or("private"),
        &body.names,
    )
    .await;
    match result {
        Ok((outcome, files)) => saved(&s, &w, &outcome, files).await,
        Err(e) => change_error(e),
    }
}

#[derive(Default, Deserialize)]
struct ImportBody {
    /// One item by name (or key for hooks); none brings every one that comes in plainly.
    #[serde(default)]
    name: Option<String>,
    /// For hooks: explicitly opt in to importing tool-owned outside hooks.
    #[serde(default)]
    allow_tool: bool,
}

#[derive(Deserialize, Default)]
struct SkillsOutsideQuery {
    #[serde(default)]
    machine: Option<String>,
}

/// Lists zero-secret outside skill metadata across the hub and paired remote machines.
#[allow(clippy::too_many_lines)]
async fn skills_outside(
    State(s): State<AppState>,
    Cli { .. }: Cli,
    axum::extract::Query(q): axum::extract::Query<SkillsOutsideQuery>,
) -> Response {
    let Ok(snap) = import::fresh(&s).await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the store.",
        );
    };
    let filter_machine = q
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());
    let mut out = Vec::new();

    if filter_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub)) {
        for o in &snap.outside.skills {
            if o.kept || o.clash.as_ref().is_some_and(|c| c.same) {
                continue;
            }
            let shown = o
                .entries
                .first()
                .cloned()
                .unwrap_or_else(|| o.shown_real.clone());
            let tool_owner = o.tool_name().unwrap_or_default();
            let insp = mixtape_fs::outside::read_skill_tree_safe(&s.sources.home, o, true)
                .ok()
                .map(|t| mixtape_fs::outside::inspect_skill_tree(&t));
            let has_secret = insp.as_ref().is_some_and(|i| i.has_secret);
            let has_scripts = insp.as_ref().is_some_and(|i| i.has_scripts);
            let has_flags = insp.as_ref().is_some_and(|i| i.has_flags);
            let description = insp.map_or_default(|i| i.description);
            let hard_blocked = o.hard_blocked().or_else(|| {
                has_secret.then(|| {
                    "Holds what looks like a secret; secrets never go in git. Remove the secret first"
                        .to_owned()
                })
            });
            let (state, importable) = if hard_blocked.is_some() {
                ("blocked", false)
            } else if !tool_owner.is_empty() {
                ("tool", o.can_copy_tool())
            } else if o.clash.is_some() {
                ("differs", false)
            } else {
                ("ready", true)
            };
            let agents: Vec<&'static str> = o.kinds.iter().map(|k| k.id()).collect();
            out.push(json!({
                "key": o.key,
                "keep_key": o.key,
                "name": o.name,
                "machine": s.hub.as_ref(),
                "shown": shown,
                "agents": agents,
                "description": description,
                "tool_owner": if tool_owner.is_empty() { Value::Null } else { json!(tool_owner) },
                "state": state,
                "has_secret": has_secret,
                "has_scripts": has_scripts,
                "has_flags": has_flags,
                "importable": importable,
                "allow_tool_required": !tool_owner.is_empty(),
                "blocked": hard_blocked,
                "proposal_id": null,
            }));
        }
    }

    let (remote, _) = import::remote_skill_rows(&s, &snap);
    for r in remote {
        if filter_machine.is_some_and(|m| !r.machine.eq_ignore_ascii_case(m)) {
            continue;
        }
        let blocked = if r.state == "blocked" {
            Some(r.note.clone())
        } else {
            None
        };
        let proposal_id = if r.proposal_id.is_empty() {
            None
        } else {
            Some(r.proposal_id.clone())
        };
        let importable = proposal_id.is_some() && matches!(r.state, "ready" | "tool");
        out.push(json!({
            "key": r.key,
            "keep_key": r.keep_key,
            "name": r.name,
            "machine": r.machine,
            "shown": r.path,
            "agents": r.agents,
            "description": r.description,
            "tool_owner": if r.tool_owner.is_empty() { Value::Null } else { json!(r.tool_owner) },
            "state": r.state,
            "has_secret": r.has_secret,
            "has_scripts": r.has_scripts,
            "has_flags": r.has_flags,
            "importable": importable,
            "allow_tool_required": !r.tool_owner.is_empty(),
            "blocked": blocked,
            "proposal_id": proposal_id,
        }));
    }

    Json(json!({ "count": out.len(), "skills": out })).into_response()
}

#[derive(Deserialize, Default)]
struct ImportSkillsBody {
    #[serde(default)]
    name: Option<String>,
    #[serde(default)]
    machine: Option<String>,
    #[serde(default)]
    allow_tool: bool,
    #[serde(default)]
    dry_run: bool,
}

/// Imports clean outside skills (hub-local skills and staged remote proposals from paired
/// machines) in one atomic commit. Tool-managed skills require explicit `allow_tool: true`.
#[allow(clippy::too_many_lines)]
async fn skills_import(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    body: Option<Json<ImportSkillsBody>>,
) -> Response {
    let body = body.map_or_default(|Json(b)| b);
    let Ok(snap) = import::fresh(&s).await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the store.",
        );
    };
    let target_name = body
        .name
        .as_deref()
        .map(str::trim)
        .filter(|n| !n.is_empty());
    let target_machine = body
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());

    let include_local = target_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub));
    let include_remote = target_machine.is_none_or(|m| !m.eq_ignore_ascii_case(&s.hub));

    let mut existing: std::collections::BTreeSet<String> = snap
        .catalog
        .skills
        .iter()
        .filter(|sk| sk.home.scope() == mixtape_core::kernel::Scope::Global)
        .map(|sk| sk.name.to_string())
        .collect();
    let mut writes: Vec<import::Write> = Vec::new();
    let mut planned_meta: Vec<Value> = Vec::new();
    let mut approved_ids: Vec<String> = Vec::new();
    let mut skipped: Vec<Value> = Vec::new();
    let mut matched_any = false;

    if include_local {
        for item in &snap.outside.skills {
            if item.kept {
                continue;
            }
            if target_name.is_some_and(|n| {
                item.name != n && item.key != n && !item.entries.iter().any(|e| e == n)
            }) {
                continue;
            }
            matched_any = true;
            if item.clash.as_ref().is_some_and(|c| c.same) {
                skipped.push(json!({
                    "name": item.name,
                    "machine": s.hub.as_ref(),
                    "reason": "already in Mixtape",
                }));
                continue;
            }
            if item.clash.is_some() || existing.contains(&item.name) {
                skipped.push(json!({
                    "name": item.name,
                    "machine": s.hub.as_ref(),
                    "reason": "Mixtape already has a skill of that name; compare on the hub",
                }));
                continue;
            }
            if item.is_tool() && !body.allow_tool {
                if target_name.is_some() {
                    skipped.push(json!({
                        "name": item.name,
                        "machine": s.hub.as_ref(),
                        "reason": format!(
                            "{}; pass --allow-tool to copy it into Mixtape",
                            item.tool_label().unwrap_or_else(|| "Installed by a tool".to_owned())
                        ),
                    }));
                }
                continue;
            }
            if let Some(why) = item.hard_blocked() {
                skipped.push(json!({
                    "name": item.name,
                    "machine": s.hub.as_ref(),
                    "reason": why,
                }));
                continue;
            }
            match import::read_source_with(&s, item, body.allow_tool) {
                Ok(tree) => {
                    existing.insert(item.name.clone());
                    planned_meta.push(json!({
                        "name": item.name,
                        "machine": s.hub.as_ref(),
                        "files": tree.files.len(),
                        "tool_owner": item.tool_name(),
                    }));
                    writes.push(import::Write::Tree {
                        rel: format!("skills/{}", item.name),
                        tree,
                        replace: false,
                    });
                }
                Err(why) => {
                    skipped.push(json!({
                        "name": item.name,
                        "machine": s.hub.as_ref(),
                        "reason": why,
                    }));
                }
            }
        }
    }

    if include_remote {
        let (remote, _) = import::remote_skill_rows(&s, &snap);
        for r in remote {
            if target_machine.is_some_and(|m| !r.machine.eq_ignore_ascii_case(m)) {
                continue;
            }
            if target_name
                .is_some_and(|n| r.name != n && r.key != n && r.keep_key != n && r.path != n)
            {
                continue;
            }
            matched_any = true;
            if r.state == "blocked" || r.has_secret {
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": r.note,
                }));
                continue;
            }
            if !r.tool_owner.is_empty() && !body.allow_tool {
                if target_name.is_some() {
                    skipped.push(json!({
                        "name": r.name,
                        "machine": r.machine,
                        "reason": format!(
                            "{}; pass --allow-tool to copy it into Mixtape",
                            r.tool_label
                        ),
                    }));
                }
                continue;
            }
            if r.proposal_id.is_empty() {
                let hint = if r.tool_owner.is_empty() {
                    format!(
                        "waiting to upload — run mxtp skills propose {} on {}",
                        r.name, r.machine
                    )
                } else {
                    format!(
                        "not staged yet — run mxtp skills propose {} --allow-tool on {}",
                        r.name, r.machine
                    )
                };
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": hint,
                }));
                continue;
            }
            if existing.contains(&r.name) || r.state == "differs" {
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": "Mixtape already has a skill of that name; review on the hub",
                }));
                continue;
            }
            let Some(stored) = w.proposals.get_waiting(&r.proposal_id) else {
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": "proposal is no longer waiting",
                }));
                continue;
            };
            if let Err(why) = crate::proposals::validate(&stored.proposal) {
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": why,
                }));
                continue;
            }
            let dest = mixtape_core::proposal::destination(&stored.proposal);
            if std::fs::symlink_metadata(s.sources.knowledge.join(&dest)).is_ok() {
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": "Mixtape already has a skill of that name",
                }));
                continue;
            }
            let Ok(files) = stored.files() else {
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": "proposal files could not be decoded",
                }));
                continue;
            };
            let tree = mixtape_fs::library::Tree {
                files: files
                    .into_iter()
                    .map(|(path, bytes, executable)| mixtape_fs::library::TreeFile {
                        rel: path.into(),
                        bytes,
                        executable,
                    })
                    .collect(),
                skipped: Vec::new(),
            };
            let insp = mixtape_fs::outside::inspect_skill_tree(&tree);
            if insp.has_secret {
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": insp.secret_detail.unwrap_or_else(|| "holds what looks like a secret".to_owned()),
                }));
                continue;
            }
            if let Some(auto_start) = insp.starts_by_itself {
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": format!("holds {auto_start}, which an agent would start by itself"),
                }));
                continue;
            }
            existing.insert(r.name.clone());
            planned_meta.push(json!({
                "name": r.name,
                "machine": r.machine,
                "files": tree.files.len(),
                "tool_owner": if r.tool_owner.is_empty() { Value::Null } else { json!(r.tool_owner) },
            }));
            writes.push(import::Write::Tree {
                rel: dest,
                tree,
                replace: false,
            });
            approved_ids.push(stored.id);
        }
    }

    if body.dry_run {
        return Json(json!({
            "dry_run": true,
            "would_import": planned_meta,
            "skipped": skipped,
        }))
        .into_response();
    }

    if writes.is_empty() {
        if let Some(n) = target_name {
            if let Some(skip) = skipped.first() {
                return error(
                    StatusCode::CONFLICT,
                    skip["reason"].as_str().unwrap_or("Could not import skill."),
                );
            }
            if !matched_any {
                return error(
                    StatusCode::NOT_FOUND,
                    &format!("No skill named {n} can be brought in directly; see the hub."),
                );
            }
        }
        let mut resp = saved_body(&s, &w, &Outcome::Unchanged, Vec::new()).await;
        if let Some(obj) = resp.as_object_mut() {
            obj.insert("imported".to_owned(), json!([]));
            obj.insert("skipped".to_owned(), json!(skipped));
        }
        return Json(resp).into_response();
    }

    let files: Vec<String> = writes.iter().map(|wr| wr.rel().to_owned()).collect();
    let msg = if writes.len() == 1 {
        format!(
            "Bring {} into Mixtape",
            planned_meta[0]["name"].as_str().unwrap_or("skill")
        )
    } else {
        format!("Bring {} skills into Mixtape", writes.len())
    };
    let (repos, apply) = import::to_change(vec![import::knowledge(&s, writes, msg)]);
    match change::commit_as(&s, Actor::Cli(&auth), repos, apply).await {
        Ok(outcome) => {
            for id in approved_ids {
                let _ = w.proposals.decide(
                    &id,
                    mixtape_core::proposal::State::Approved,
                    "Brought into Mixtape.",
                    crate::clients::now(),
                );
            }
            s.ui_events.bump();
            let mut resp = saved_body(&s, &w, &outcome, files).await;
            if let Some(obj) = resp.as_object_mut() {
                obj.insert("imported".to_owned(), json!(planned_meta));
                obj.insert("skipped".to_owned(), json!(skipped));
            }
            Json(resp).into_response()
        }
        Err(e) => change_error(e),
    }
}

async fn nothing_outside(s: &AppState, w: &Writer, name: Option<&str>, noun: &str) -> Response {
    match name {
        Some(n) => error(
            StatusCode::NOT_FOUND,
            &format!("No {noun} named {n} can be brought in directly; see the hub."),
        ),
        None => saved(s, w, &Outcome::Unchanged, Vec::new()).await,
    }
}

async fn commit_plans(
    s: &AppState,
    w: &Writer,
    auth: &CliAuth,
    plans: Vec<import::Plan>,
) -> Response {
    let files = plans
        .iter()
        .flat_map(|p| p.writes.iter().map(|w| w.rel().to_owned()))
        .collect();
    let (repos, apply) = import::to_change(plans);
    let result = change::commit_as(s, Actor::Cli(auth), repos, apply).await;
    changed(s, w, result, files).await
}

fn batch_json(preview: &updates::batch::BatchPreview) -> Value {
    let items: Vec<Value> = preview
        .items
        .iter()
        .map(|i| {
            json!({
                "home": i.home_key,
                "name": i.name,
                "source": i.source,
                "state": i.class.label(),
                "class": i.class.short().to_ascii_lowercase(),
                "detail": i.detail,
                "flags": i.flags,
                "can_apply": i.class.applicable(),
                "can_overwrite": i.class == updates::batch::BatchClass::Conflict,
            })
        })
        .collect();
    json!({
        "checked": preview.checked,
        "applicable": preview.applicable_count(),
        "conflicts": preview.conflict_count,
        "updates": items,
    })
}

async fn updates_check(State(s): State<AppState>, _: Cli) -> Response {
    if updates::run_check(&s).await.is_err() {
        return error(
            StatusCode::BAD_GATEWAY,
            "Checking GitHub for updates failed.",
        );
    }
    match updates::batch::build_batch_preview(&s).await {
        Ok(p) => Json(batch_json(&p)).into_response(),
        Err(_) => error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the updates.",
        ),
    }
}

#[derive(Default, Deserialize)]
struct ApplyBody {
    /// Skills to update by name; none updates every one that applies cleanly
    /// (plus clean conflicts when `overwrite_conflicts` is true).
    #[serde(default)]
    names: Vec<String>,
    /// Also overwrite clean local-edit conflicts (`BatchClass::Conflict`) with upstream.
    /// Never applies scanner-flagged, executable-script, auto-starting, or errored skills.
    #[serde(default)]
    overwrite_conflicts: bool,
}

async fn updates_apply(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Json(body): Json<ApplyBody>,
) -> Response {
    let Ok(preview) = updates::batch::build_batch_preview(&s).await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the updates.",
        );
    };
    if !preview.checked {
        return error(
            StatusCode::CONFLICT,
            "Check for updates first (`mxtp skills updates check`).",
        );
    }
    // The same fields Update all's form sends: each row with its two pins (and opt-in `o{n}`
    // for clean conflicts when `body.overwrite_conflicts` is true).
    let mut fields = Vec::new();
    let mut names = Vec::new();
    for item in preview.items.iter().filter(|i| {
        let allowed = i.class.applicable()
            || (body.overwrite_conflicts && i.class == updates::batch::BatchClass::Conflict);
        allowed && (body.names.is_empty() || body.names.contains(&i.name))
    }) {
        let n = names.len();
        let key = format!("{}/{}", item.home_key, item.name);
        fields.push((format!("s{n}"), key.clone()));
        fields.push((format!("l{n}"), item.local_pin.clone()));
        fields.push((format!("u{n}"), item.upstream_pin.clone()));
        if item.class == updates::batch::BatchClass::Conflict {
            fields.push((format!("o{n}"), key));
        }
        names.push(item.name.clone());
    }
    for wanted in &body.names {
        if !names.contains(wanted) {
            let hint = if preview
                .items
                .iter()
                .any(|i| &i.name == wanted && i.class == updates::batch::BatchClass::Conflict)
            {
                format!(
                    "{wanted} has local conflicts; pass --overwrite-conflicts to replace local edits with upstream, or review it on the hub's updates page."
                )
            } else {
                format!(
                    "{wanted} has no update that applies cleanly; review it on the hub's updates page."
                )
            };
            return error(StatusCode::CONFLICT, &hint);
        }
    }
    if names.is_empty() {
        return saved(&s, &w, &Outcome::Unchanged, Vec::new()).await;
    }
    match updates::batch::apply_all(&s, Actor::Cli(&auth), &fields).await {
        Ok(done) => saved(&s, &w, &done.outcome, done.updated).await,
        Err(e) => change_error(e),
    }
}

// ---------------------------------------------------------------- instructions

async fn instructions_list(State(s): State<AppState>, _: Cli) -> Response {
    read_answer(read::list_instructions(&s, json!({})).await)
}

async fn instruction_get(
    State(s): State<AppState>,
    _: Cli,
    Path(scope): Path<String>,
    Query(q): Query<ScopeQuery>,
) -> Response {
    let mut args = json!({ "scope": scope });
    if let Some(f) = q.file {
        args["file"] = json!(f);
    }
    read_answer(read::read_instruction(&s, args).await)
}

#[derive(Deserialize)]
struct InstructionBody {
    content: String,
    #[serde(default)]
    file: Option<String>,
}

async fn instruction_put(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path(scope): Path<String>,
    Json(body): Json<InstructionBody>,
) -> Response {
    let args = json!({ "scope": scope, "file": body.file, "content": body.content });
    let result = write::upsert_instruction(&s, Actor::Cli(&auth), args).await;
    written(&s, &w, result).await
}

#[derive(Deserialize)]
struct ClaudeModeBody {
    /// One of `ClaudeAgentsMd`'s ids.
    value: String,
}

async fn claude_mode(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Json(body): Json<ClaudeModeBody>,
) -> Response {
    let Some(choice) = ClaudeAgentsMd::from_id(body.value.trim()) else {
        return error(StatusCode::BAD_REQUEST, "Unknown choice.");
    };
    let result = crate::instructions_manage::set_claude_choice(&s, Actor::Cli(&auth), choice).await;
    changed(
        &s,
        &w,
        result,
        vec![mixtape_core::catalog::PLACEMENTS_FILE.to_owned()],
    )
    .await
}

#[derive(Deserialize)]
struct InstructionAgentsBody {
    #[serde(default)]
    on: Vec<String>,
    #[serde(default)]
    off: Vec<String>,
    #[serde(default)]
    clear: Vec<String>,
}

async fn instruction_agents(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path((scope, file)): Path<(String, String)>,
    Json(body): Json<InstructionAgentsBody>,
) -> Response {
    let mut updates = Vec::new();
    for (list, mode) in [
        (&body.on, crate::instructions_manage::AgentToggle::On),
        (&body.off, crate::instructions_manage::AgentToggle::Off),
        (&body.clear, crate::instructions_manage::AgentToggle::Clear),
    ] {
        for raw in list {
            let id = raw.trim();
            match id.parse::<HarnessKind>().ok().filter(|k| !k.is_host()) {
                Some(k) => updates.push((k, mode)),
                None => return error(StatusCode::BAD_REQUEST, &format!("Unknown agent {id:?}.")),
            }
        }
    }
    if updates.is_empty() {
        return error(
            StatusCode::BAD_REQUEST,
            "Name at least one agent with on, off, or clear.",
        );
    }
    let result = crate::instructions_manage::update_instruction_agents(
        &s,
        Actor::Cli(&auth),
        &scope,
        &file,
        updates,
    )
    .await;
    changed(
        &s,
        &w,
        result,
        vec![mixtape_core::catalog::PLACEMENTS_FILE.to_owned()],
    )
    .await
}

#[derive(Deserialize, Default)]
struct MachineOutsideQuery {
    #[serde(default)]
    machine: Option<String>,
}

/// Lists zero-secret outside instruction file metadata across the hub and paired remote machines.
async fn instructions_outside(
    State(s): State<AppState>,
    Cli { .. }: Cli,
    Query(q): Query<MachineOutsideQuery>,
) -> Response {
    let filter_machine = q
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    let mut out = Vec::new();

    if filter_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub)) {
        for o in
            mixtape_fs::outside_instructions::scan(&s.sources.home, &s.sources.knowledge, &keep)
        {
            if o.kept {
                continue;
            }
            let state = if o.has_secret || o.blocked.is_some() {
                "blocked"
            } else if o.already_in_global {
                "same"
            } else {
                "new"
            };
            let blocked = if o.has_secret {
                Some("Holds what looks like a secret; secrets never go in git.".to_owned())
            } else {
                o.blocked.clone()
            };
            out.push(json!({
                "key": o.key,
                "keep_key": o.key,
                "machine": s.hub.as_ref(),
                "agent": o.kind.id(),
                "shown": o.shown,
                "size_bytes": o.bytes,
                "imports_global": o.imports_global,
                "state": state,
                "has_secret": o.has_secret,
                "importable": state == "new",
                "blocked": blocked,
                "proposal_id": null,
            }));
        }
    }

    let (remote, _) = crate::views::remote_own_rows(&s, &keep);
    for r in remote {
        if filter_machine.is_some_and(|m| !r.machine.eq_ignore_ascii_case(m)) {
            continue;
        }
        let blocked = (r.state == "blocked").then(|| r.note.clone());
        let proposal_id = (!r.proposal_id.is_empty()).then(|| r.proposal_id.clone());
        out.push(json!({
            "key": r.key,
            "keep_key": r.keep_key,
            "machine": r.machine,
            "agent": r.agent_id,
            "shown": r.shown,
            "imports_global": r.imports_global,
            "state": r.state,
            "has_secret": r.has_secret,
            "importable": r.state == "new" && proposal_id.is_some() && !r.has_secret,
            "blocked": blocked,
            "proposal_id": proposal_id,
        }));
    }

    Json(json!({ "count": out.len(), "instructions": out })).into_response()
}

#[derive(Deserialize, Default)]
struct ImportScopedBody {
    #[serde(default)]
    name: Option<String>,
    #[serde(default)]
    machine: Option<String>,
    #[serde(default)]
    dry_run: bool,
}

struct PlannedInstruction {
    agent: String,
    shown: String,
    machine: String,
    source_label: String,
    text: String,
    proposal_id: Option<String>,
}

/// Merges clean outside instruction files (hub-local and staged remote proposals) into Global
/// `AGENTS.md` in one atomic commit. Never accepts or leaks raw secrets.
#[allow(clippy::too_many_lines)]
async fn instructions_import(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    body: Option<Json<ImportScopedBody>>,
) -> Response {
    let body = body.map_or_default(|Json(b)| b);
    let target_name = body
        .name
        .as_deref()
        .map(str::trim)
        .filter(|n| !n.is_empty());
    let target_machine = body
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());

    let include_local = target_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub));
    let include_remote = target_machine.is_none_or(|m| !m.eq_ignore_ascii_case(&s.hub));

    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);

    let mut planned: Vec<PlannedInstruction> = Vec::new();
    let mut skipped: Vec<Value> = Vec::new();
    let mut matched_any = false;

    if include_local {
        for o in
            mixtape_fs::outside_instructions::scan(&s.sources.home, &s.sources.knowledge, &keep)
        {
            if o.kept {
                continue;
            }
            if target_name.is_some_and(|n| o.kind.id() != n && o.key != n && o.shown != n) {
                continue;
            }
            matched_any = true;
            if o.already_in_global {
                skipped.push(json!({
                    "agent": o.kind.id(),
                    "shown": o.shown,
                    "machine": s.hub.as_ref(),
                    "reason": "already in Global AGENTS.md",
                }));
                continue;
            }
            if o.has_secret {
                skipped.push(json!({
                    "agent": o.kind.id(),
                    "shown": o.shown,
                    "machine": s.hub.as_ref(),
                    "reason": "holds what looks like a secret; remove the secret first",
                }));
                continue;
            }
            if let Some(why) = &o.blocked {
                skipped.push(json!({
                    "agent": o.kind.id(),
                    "shown": o.shown,
                    "machine": s.hub.as_ref(),
                    "reason": why,
                }));
                continue;
            }
            match mixtape_fs::outside_instructions::read_own_text(&o, &s.sources.knowledge) {
                Ok(text) => {
                    if let Some(line) = mixtape_core::catalog::secret::secret_line(&text) {
                        skipped.push(json!({
                            "agent": o.kind.id(),
                            "shown": o.shown,
                            "machine": s.hub.as_ref(),
                            "reason": format!("line {line} looks like a secret; remove it first"),
                        }));
                        continue;
                    }
                    planned.push(PlannedInstruction {
                        agent: o.kind.id().to_owned(),
                        shown: o.shown.clone(),
                        machine: s.hub.to_string(),
                        source_label: o.shown,
                        text,
                        proposal_id: None,
                    });
                }
                Err(why) => {
                    skipped.push(json!({
                        "agent": o.kind.id(),
                        "shown": o.shown,
                        "machine": s.hub.as_ref(),
                        "reason": why,
                    }));
                }
            }
        }
    }

    if include_remote {
        let (remote, _) = crate::views::remote_own_rows(&s, &keep);
        for r in remote {
            if target_machine.is_some_and(|m| !r.machine.eq_ignore_ascii_case(m)) {
                continue;
            }
            if target_name
                .is_some_and(|n| r.agent_id != n && r.key != n && r.keep_key != n && r.shown != n)
            {
                continue;
            }
            matched_any = true;
            if r.state == "same" {
                skipped.push(json!({
                    "agent": r.agent_id,
                    "shown": r.shown,
                    "machine": r.machine,
                    "reason": "already in Global AGENTS.md",
                }));
                continue;
            }
            if r.state == "blocked" || r.has_secret {
                skipped.push(json!({
                    "agent": r.agent_id,
                    "shown": r.shown,
                    "machine": r.machine,
                    "reason": r.note,
                }));
                continue;
            }
            if r.proposal_id.is_empty() {
                skipped.push(json!({
                    "agent": r.agent_id,
                    "shown": r.shown,
                    "machine": r.machine,
                    "reason": format!(
                        "waiting for proposal from {}; run mxtp instructions propose {} on {}",
                        r.machine, r.agent_id, r.machine
                    ),
                }));
                continue;
            }
            let Some(prop) = w.proposals.get_waiting(&r.proposal_id) else {
                skipped.push(json!({
                    "agent": r.agent_id,
                    "shown": r.shown,
                    "machine": r.machine,
                    "reason": "proposal is no longer waiting",
                }));
                continue;
            };
            if let Err(why) = crate::proposals::validate(&prop.proposal) {
                skipped.push(json!({
                    "agent": r.agent_id,
                    "shown": r.shown,
                    "machine": r.machine,
                    "reason": why,
                }));
                continue;
            }
            let Some(text) = prop
                .files()
                .ok()
                .and_then(|f| f.into_iter().next())
                .and_then(|(_, b, _)| String::from_utf8(b).ok())
            else {
                skipped.push(json!({
                    "agent": r.agent_id,
                    "shown": r.shown,
                    "machine": r.machine,
                    "reason": "proposal file could not be read",
                }));
                continue;
            };
            if let Some(line) = mixtape_core::catalog::secret::secret_line(&text) {
                skipped.push(json!({
                    "agent": r.agent_id,
                    "shown": r.shown,
                    "machine": r.machine,
                    "reason": format!("line {line} looks like a secret; remove it first"),
                }));
                continue;
            }
            planned.push(PlannedInstruction {
                agent: r.agent_id.to_owned(),
                shown: r.shown.clone(),
                machine: r.machine.clone(),
                source_label: format!("{} on {}", r.shown, r.machine),
                text,
                proposal_id: Some(prop.id),
            });
        }
    }

    if body.dry_run {
        let would_import: Vec<Value> = planned
            .iter()
            .map(|p| {
                json!({
                    "agent": p.agent,
                    "shown": p.shown,
                    "machine": p.machine,
                })
            })
            .collect();
        return Json(json!({
            "dry_run": true,
            "would_import": would_import,
            "skipped": skipped,
        }))
        .into_response();
    }

    if planned.is_empty() {
        if let Some(n) = target_name {
            if let Some(skip) = skipped.first() {
                return error(
                    StatusCode::CONFLICT,
                    skip["reason"]
                        .as_str()
                        .unwrap_or("Could not merge instruction file."),
                );
            }
            if !matched_any {
                return error(
                    StatusCode::NOT_FOUND,
                    &format!("No outside instruction file matching {n} found."),
                );
            }
        }
        return Json(json!({
            "committed": false,
            "imported": [],
            "skipped": skipped,
            "message": "Nothing to import.",
        }))
        .into_response();
    }

    let imported_meta: Vec<Value> = planned
        .iter()
        .map(|p| {
            json!({
                "agent": p.agent,
                "shown": p.shown,
                "machine": p.machine,
            })
        })
        .collect();
    let approved_proposals: Vec<String> = planned
        .iter()
        .filter_map(|p| p.proposal_id.clone())
        .collect();
    let writes: Vec<import::Write> = planned
        .into_iter()
        .map(|p| import::Write::AppendInstruction {
            source_label: p.source_label,
            text: p.text,
        })
        .collect();
    let message = format!(
        "Merge {} into Global AGENTS.md",
        crate::views::plural(writes.len(), "instruction file", "instruction files")
    );
    let plan = import::knowledge(&s, writes, message);
    let (repos, apply) = import::to_change(vec![plan]);
    match change::commit_as(&s, Actor::Cli(&auth), repos, apply).await {
        Ok(outcome) => {
            if !approved_proposals.is_empty() {
                let now = crate::clients::now();
                for id in approved_proposals {
                    let _ = w.proposals.decide(
                        &id,
                        mixtape_core::proposal::State::Approved,
                        "Merged into Global AGENTS.md.",
                        now,
                    );
                }
                s.ui_events.bump();
            }
            let mut resp = saved_body(&s, &w, &outcome, vec!["AGENTS.md".to_owned()]).await;
            if let Some(obj) = resp.as_object_mut() {
                obj.insert("imported".to_owned(), json!(imported_meta));
                obj.insert("skipped".to_owned(), json!(skipped));
            }
            Json(resp).into_response()
        }
        Err(e) => change_error(e),
    }
}

// ---------------------------------------------------------------- memory

async fn memory_list(State(s): State<AppState>, _: Cli) -> Response {
    read_answer(read::list_memory(&s, json!({})).await)
}

async fn memory_get(State(s): State<AppState>, _: Cli, Path(name): Path<String>) -> Response {
    read_answer(read::read_memory(&s, json!({ "name": name })).await)
}

#[derive(Deserialize)]
struct ContentBody {
    content: String,
}

async fn memory_put(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path(name): Path<String>,
    Json(body): Json<ContentBody>,
) -> Response {
    let result = write::upsert_memory(
        &s,
        Actor::Cli(&auth),
        json!({ "name": name, "content": body.content }),
    )
    .await;
    written(&s, &w, result).await
}

async fn memory_delete(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path(name): Path<String>,
) -> Response {
    let Ok(snap) = import::fresh(&s).await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the store.",
        );
    };
    // A note by its file (`memory/x.md`, `x.md`, `x`) or its frontmatter name.
    let name = name.trim();
    let as_file = [
        name.to_owned(),
        format!("memory/{name}"),
        format!("memory/{name}.md"),
    ];
    let target = snap
        .catalog
        .memory
        .iter()
        .find(|m| as_file.contains(&m.file))
        .map_or_else(
            || memory_ops::resolve_single(&snap.catalog, name, ""),
            |m| memory_ops::resolve_single(&snap.catalog, &m.name, &m.file),
        );
    let target = match target {
        Ok(t) => t,
        Err(m) => return error(StatusCode::NOT_FOUND, &m),
    };
    let file = target.file.clone();
    let (repo, apply) = match memory_ops::plan_delete(&s.sources, &[target]) {
        Ok(p) => p,
        Err(m) => return error(StatusCode::CONFLICT, &m),
    };
    let result = change::commit_as(&s, Actor::Cli(&auth), vec![repo], apply).await;
    changed(&s, &w, result, vec![file]).await
}

/// Lists zero-secret outside memory note metadata across the hub and paired remote machines.
#[allow(clippy::too_many_lines)]
async fn memory_outside(
    State(s): State<AppState>,
    Cli { .. }: Cli,
    Query(q): Query<MachineOutsideQuery>,
) -> Response {
    let Ok(snap) = import::fresh(&s).await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the store.",
        );
    };
    let filter_machine = q
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());
    let mut out = Vec::new();

    if filter_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub)) {
        for g in &snap.outside.memory {
            for n in g.notes.iter().filter(|n| !n.kept) {
                let state = match n.state {
                    mixtape_fs::outside::NoteState::New => "new",
                    mixtape_fs::outside::NoteState::Same => "same",
                    mixtape_fs::outside::NoteState::Differs => "differs",
                };
                out.push(json!({
                    "key": n.key,
                    "keep_key": n.key,
                    "machine": s.hub.as_ref(),
                    "scope": g.project.as_str(),
                    "file": n.file,
                    "shown": format!("{}/{}", g.shown, n.file),
                    "state": state,
                    "has_secret": false,
                    "importable": state == "new",
                    "blocked": null,
                    "proposal_id": null,
                }));
            }
        }
        for st in &snap.outside.stray_memory {
            for n in st.items.iter().filter(|n| !n.kept) {
                let (state, blocked) = if let Some(why) = &n.blocked {
                    ("blocked", Some(why.clone()))
                } else {
                    match n.state {
                        mixtape_fs::outside::NoteState::New => ("new", None),
                        mixtape_fs::outside::NoteState::Same => ("same", None),
                        mixtape_fs::outside::NoteState::Differs => ("differs", None),
                    }
                };
                out.push(json!({
                    "key": n.key,
                    "keep_key": n.key,
                    "machine": s.hub.as_ref(),
                    "scope": "global",
                    "slug": n.slug.as_str(),
                    "file": n.file,
                    "shown": n.shown,
                    "state": state,
                    "has_secret": n.has_secret,
                    "importable": state == "new" && !n.has_secret,
                    "blocked": blocked,
                    "proposal_id": null,
                }));
            }
        }
    }

    let global = mixtape_core::kernel::Scope::Global;
    let (remote, _) = import::remote_memory_rows(&s, &global, &snap.catalog.placements.keep);
    for r in remote {
        if filter_machine.is_some_and(|m| !r.machine.eq_ignore_ascii_case(m)) {
            continue;
        }
        let blocked = (r.state == "blocked").then(|| r.note.clone());
        let proposal_id = (!r.proposal_id.is_empty()).then(|| r.proposal_id.clone());
        let scope = if r.project.is_empty() {
            "global"
        } else {
            r.project.as_str()
        };
        out.push(json!({
            "key": r.key,
            "keep_key": r.keep_key,
            "machine": r.machine,
            "scope": scope,
            "file": r.file,
            "shown": r.shown,
            "state": r.state,
            "has_secret": r.has_secret,
            "importable": r.state == "new" && proposal_id.is_some() && !r.has_secret,
            "blocked": blocked,
            "proposal_id": proposal_id,
        }));
    }

    Json(json!({ "count": out.len(), "notes": out })).into_response()
}

/// Imports clean outside memory notes (hub-local project notes, hub-local stray notes into
/// Global, and staged non-replacing remote proposals) in one atomic commit.
#[allow(clippy::too_many_lines)]
async fn memory_import(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    body: Option<Json<ImportScopedBody>>,
) -> Response {
    let body = body.map_or_default(|Json(b)| b);
    let Ok(snap) = import::fresh(&s).await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the store.",
        );
    };
    let target_name = body
        .name
        .as_deref()
        .map(str::trim)
        .filter(|n| !n.is_empty());
    let target_machine = body
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());

    let include_local = target_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub));
    let include_remote = target_machine.is_none_or(|m| !m.eq_ignore_ascii_case(&s.hub));

    let pending = crate::proposal_review::pending_notes(&s);
    let mut writes: Vec<import::Write> = Vec::new();
    let mut seen_rels: BTreeSet<String> = BTreeSet::new();
    let mut imported_meta: Vec<Value> = Vec::new();
    let mut approved_proposals: Vec<String> = Vec::new();
    let mut skipped: Vec<Value> = Vec::new();
    let mut matched_any = false;

    if include_local {
        for group in &snap.outside.memory {
            for n in group.notes.iter().filter(|n| !n.kept) {
                let shown = format!("{}/{}", group.shown, n.file);
                if target_name.is_some_and(|w| {
                    n.file != w
                        && n.file.strip_suffix(".md") != Some(w)
                        && format!("{}/{}", group.project, n.file) != w
                        && n.key != w
                        && shown != w
                }) {
                    continue;
                }
                if target_name.is_none()
                    && pending.contains(group.project.as_str(), &n.file, &group.shown)
                {
                    continue;
                }
                matched_any = true;
                match n.state {
                    mixtape_fs::outside::NoteState::Same => {
                        skipped.push(json!({
                            "file": n.file,
                            "machine": s.hub.as_ref(),
                            "reason": "already in Mixtape",
                        }));
                        continue;
                    }
                    mixtape_fs::outside::NoteState::Differs => {
                        skipped.push(json!({
                            "file": n.file,
                            "machine": s.hub.as_ref(),
                            "reason": "Mixtape has another copy; review on /memory#outside",
                        }));
                        continue;
                    }
                    mixtape_fs::outside::NoteState::New => {}
                }
                match import::note_writes(&s, group, std::slice::from_ref(&n.file)) {
                    Ok(gw) => {
                        let secret_hit = gw.iter().find_map(|w| match w {
                            import::Write::File { bytes, .. } => std::str::from_utf8(bytes)
                                .ok()
                                .and_then(mixtape_core::catalog::secret::secret_line),
                            _ => None,
                        });
                        if let Some(line) = secret_hit {
                            skipped.push(json!({
                                "file": n.file,
                                "machine": s.hub.as_ref(),
                                "reason": format!("line {line} looks like a secret; remove it first"),
                            }));
                            continue;
                        }
                        let mut added = false;
                        for write in gw {
                            if seen_rels.insert(write.rel().to_owned()) {
                                writes.push(write);
                                added = true;
                            }
                        }
                        if added {
                            imported_meta.push(json!({
                                "file": n.file,
                                "scope": group.project.as_str(),
                                "machine": s.hub.as_ref(),
                            }));
                        }
                    }
                    Err(why) => {
                        skipped.push(json!({
                            "file": n.file,
                            "machine": s.hub.as_ref(),
                            "reason": why,
                        }));
                    }
                }
            }
        }

        for stray in &snap.outside.stray_memory {
            for n in stray.items.iter().filter(|n| !n.kept) {
                if target_name.is_some_and(|w| {
                    n.key != w
                        && n.shown != w
                        && n.file != w
                        && n.slug.as_str() != w
                        && format!("{}/{}", stray.key, n.file) != w
                }) {
                    continue;
                }
                if target_name.is_none() && pending.contains("", &n.file, &stray.shown) {
                    continue;
                }
                matched_any = true;
                if let Some(why) = &n.blocked {
                    skipped.push(json!({
                        "file": n.file,
                        "machine": s.hub.as_ref(),
                        "reason": why,
                    }));
                    continue;
                }
                if n.has_secret {
                    skipped.push(json!({
                        "file": n.file,
                        "machine": s.hub.as_ref(),
                        "reason": "holds what looks like a secret; remove it first",
                    }));
                    continue;
                }
                match n.state {
                    mixtape_fs::outside::NoteState::Same => {
                        skipped.push(json!({
                            "file": n.file,
                            "machine": s.hub.as_ref(),
                            "reason": "already in Mixtape",
                        }));
                        continue;
                    }
                    mixtape_fs::outside::NoteState::Differs => {
                        skipped.push(json!({
                            "file": n.file,
                            "machine": s.hub.as_ref(),
                            "reason": "Mixtape has another copy; review on /memory#outside",
                        }));
                        continue;
                    }
                    mixtape_fs::outside::NoteState::New => {}
                }
                let rel = format!("memory/{}.md", n.slug);
                if !seen_rels.insert(rel.clone()) {
                    skipped.push(json!({
                        "file": n.file,
                        "machine": s.hub.as_ref(),
                        "reason": "another note in this batch uses the same destination",
                    }));
                    continue;
                }
                match mixtape_fs::outside::read_stray_note(&s.sources.home, &stray.key, &n.file) {
                    Ok(bytes) => {
                        let Ok(text) = std::str::from_utf8(&bytes) else {
                            skipped.push(json!({
                                "file": n.file,
                                "machine": s.hub.as_ref(),
                                "reason": "not valid UTF-8 text",
                            }));
                            continue;
                        };
                        if let Some(line) = mixtape_core::catalog::secret::secret_line(text) {
                            skipped.push(json!({
                                "file": n.file,
                                "machine": s.hub.as_ref(),
                                "reason": format!("line {line} looks like a secret; remove it first"),
                            }));
                            continue;
                        }
                        writes.push(import::Write::File { rel, bytes });
                        imported_meta.push(json!({
                            "file": n.file,
                            "scope": "global",
                            "slug": n.slug.as_str(),
                            "machine": s.hub.as_ref(),
                        }));
                    }
                    Err(why) => {
                        skipped.push(json!({
                            "file": n.file,
                            "machine": s.hub.as_ref(),
                            "reason": why,
                        }));
                    }
                }
            }
        }
    }

    if include_remote {
        let global = mixtape_core::kernel::Scope::Global;
        let (remote, _) = import::remote_memory_rows(&s, &global, &snap.catalog.placements.keep);
        for r in remote {
            if target_machine.is_some_and(|m| !r.machine.eq_ignore_ascii_case(m)) {
                continue;
            }
            if target_name.is_some_and(|n| {
                r.file != n
                    && r.key != n
                    && r.keep_key != n
                    && r.shown != n
                    && format!("{}/{}", r.project, r.file) != n
            }) {
                continue;
            }
            matched_any = true;
            if r.state == "same" {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": "already in Mixtape",
                }));
                continue;
            }
            if r.state == "differs" {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": "Mixtape has another copy; review the proposal on /memory",
                }));
                continue;
            }
            if r.state == "blocked" || r.has_secret {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": r.note,
                }));
                continue;
            }
            if r.proposal_id.is_empty() {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": format!(
                        "waiting for proposal from {}; run mxtp memory propose {} on {}",
                        r.machine, r.file, r.machine
                    ),
                }));
                continue;
            }
            let Some(prop) = w.proposals.get_waiting(&r.proposal_id) else {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": "proposal is no longer waiting",
                }));
                continue;
            };
            if let Err(why) = crate::proposals::validate(&prop.proposal) {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": why,
                }));
                continue;
            }
            let Some((file_name, bytes, _)) = prop.files().ok().and_then(|f| f.into_iter().next())
            else {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": "proposal file could not be read",
                }));
                continue;
            };
            if let Ok(text) = std::str::from_utf8(&bytes)
                && let Some(line) = mixtape_core::catalog::secret::secret_line(text)
            {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": format!("line {line} looks like a secret; remove it first"),
                }));
                continue;
            }
            let dest = mixtape_core::proposal::destination(&prop.proposal);
            let rel = if dest.is_empty() {
                file_name
            } else {
                format!("{dest}/{file_name}")
            };
            if std::fs::symlink_metadata(s.sources.knowledge.join(&rel)).is_ok() {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": "Mixtape already has a note there; review the proposal on /memory",
                }));
                continue;
            }
            if !seen_rels.insert(rel.clone()) {
                skipped.push(json!({
                    "file": r.file,
                    "machine": r.machine,
                    "reason": "another note in this batch uses the same destination",
                }));
                continue;
            }
            let scope = if r.project.is_empty() {
                "global"
            } else {
                r.project.as_str()
            };
            writes.push(import::Write::File { rel, bytes });
            approved_proposals.push(prop.id);
            imported_meta.push(json!({
                "file": r.file,
                "scope": scope,
                "machine": r.machine,
            }));
        }
    }

    if body.dry_run {
        return Json(json!({
            "dry_run": true,
            "would_import": imported_meta,
            "skipped": skipped,
        }))
        .into_response();
    }

    if writes.is_empty() {
        if let Some(n) = target_name {
            if let Some(skip) = skipped.first() {
                return error(
                    StatusCode::CONFLICT,
                    skip["reason"]
                        .as_str()
                        .unwrap_or("Could not import memory note."),
                );
            }
            if !matched_any {
                return error(
                    StatusCode::NOT_FOUND,
                    &format!("No outside memory note matching {n} found."),
                );
            }
        }
        return Json(json!({
            "committed": false,
            "imported": [],
            "skipped": skipped,
            "message": "Nothing to import.",
        }))
        .into_response();
    }

    let files: Vec<String> = writes.iter().map(|wr| wr.rel().to_owned()).collect();
    let message = format!(
        "Bring {} into Mixtape",
        crate::views::plural(imported_meta.len(), "Claude Code note", "Claude Code notes")
    );
    let plan = import::knowledge(&s, writes, message);
    let (repos, apply) = import::to_change(vec![plan]);
    match change::commit_as(&s, Actor::Cli(&auth), repos, apply).await {
        Ok(outcome) => {
            if !approved_proposals.is_empty() {
                let now = crate::clients::now();
                for id in approved_proposals {
                    let _ = w.proposals.decide(
                        &id,
                        mixtape_core::proposal::State::Approved,
                        "Brought into Mixtape.",
                        now,
                    );
                }
                s.ui_events.bump();
            }
            let mut resp = saved_body(&s, &w, &outcome, files).await;
            if let Some(obj) = resp.as_object_mut() {
                obj.insert("imported".to_owned(), json!(imported_meta));
                obj.insert("skipped".to_owned(), json!(skipped));
            }
            Json(resp).into_response()
        }
        Err(e) => change_error(e),
    }
}

// ---------------------------------------------------------------- hooks

async fn hooks_list(State(s): State<AppState>, _: Cli) -> Response {
    read_answer(read::list_hooks(&s, json!({})).await)
}

async fn hook_get(
    State(s): State<AppState>,
    _: Cli,
    Path((scope, name)): Path<(String, String)>,
) -> Response {
    read_answer(read::read_hook(&s, json!({ "name": name, "scope": scope })).await)
}

async fn hook_put(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path((scope, name)): Path<(String, String)>,
    Json(mut body): Json<Value>,
) -> Response {
    if scope != "global" {
        return error(
            StatusCode::BAD_REQUEST,
            "Only Global hooks are written here; a project's hooks live in its repo.",
        );
    }
    let Some(obj) = body.as_object_mut() else {
        return error(StatusCode::BAD_REQUEST, "Send the hook as a JSON object.");
    };
    obj.insert("name".to_owned(), json!(name));
    let result = crate::hook_ops::upsert_hook(&s, Actor::Cli(&auth), body).await;
    written(&s, &w, result).await
}

#[derive(Deserialize)]
struct HookEnabledBody {
    enabled: bool,
}

async fn hook_set_enabled(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path((scope, name)): Path<(String, String)>,
    Json(body): Json<HookEnabledBody>,
) -> Response {
    let (repos, apply) =
        match crate::hook_ops::plan_set_enabled(&s.sources, &scope, &name, body.enabled) {
            Ok(p) => p,
            Err(m) => {
                let status = if m.contains("isn't a folder")
                    || m.contains("isn't a project")
                    || m.contains("isn't a hook")
                {
                    StatusCode::NOT_FOUND
                } else {
                    StatusCode::CONFLICT
                };
                return error(status, &m);
            }
        };
    let files: Vec<String> = repos
        .iter()
        .flat_map(|r| r.paths.iter().map(|p| p.display().to_string()))
        .collect();
    let result = crate::change::commit_as(&s, Actor::Cli(&auth), repos, apply).await;
    changed(&s, &w, result, files).await
}

async fn hook_delete(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path((scope, name)): Path<(String, String)>,
) -> Response {
    let Ok(snap) = import::fresh(&s).await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the store.",
        );
    };
    match crate::hook_ops::plan_delete_hook(&s.sources, &snap.catalog, &scope, &name) {
        Ok(plan) => commit_plans(&s, &w, &auth, vec![plan]).await,
        Err(m) => error(StatusCode::NOT_FOUND, &m),
    }
}

async fn hooks_import(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Json(body): Json<ImportBody>,
) -> Response {
    let Ok(snap) = import::fresh(&s).await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Couldn't read the store.",
        );
    };
    match import::plan_bring_hooks(&s, &snap, body.name.as_deref(), body.allow_tool) {
        Err(m) => error(StatusCode::CONFLICT, &m),
        Ok(None) => nothing_outside(&s, &w, body.name.as_deref(), "hook").await,
        Ok(Some(plan)) => commit_plans(&s, &w, &auth, vec![plan]).await,
    }
}

// ---------------------------------------------------------------- MCP servers and keys

async fn mcp_list(State(s): State<AppState>, _: Cli) -> Response {
    read_answer(read::list_mcp_servers(&s).await)
}

#[derive(Deserialize, Default)]
struct McpOutsideQuery {
    #[serde(default)]
    machine: Option<String>,
}

/// Lists secret-free outside MCP servers across the hub and paired remote machines.
async fn mcp_outside(
    State(s): State<AppState>,
    Cli { w, .. }: Cli,
    axum::extract::Query(q): axum::extract::Query<McpOutsideQuery>,
) -> Response {
    let Ok(snap) = s.snapshot().await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Could not read the hub catalog.",
        );
    };
    let existing: BTreeSet<String> = snap
        .catalog
        .mcp_servers
        .iter()
        .map(|sv| sv.name.to_string())
        .chain(
            snap.catalog
                .mcp_gateway
                .iter()
                .map(|sv| sv.name.to_string()),
        )
        .collect();
    let kept = &snap.catalog.placements.keep.items;
    let home = s.sources.home.to_string_lossy().into_owned();
    let filter_machine = q
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());

    let mut out = Vec::new();
    if filter_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub)) {
        for o in mixtape_fs::mcp::scan_outside(&s.sources.home) {
            let key = format!("mcp:{}:{}#{}", o.kind.id(), o.file, o.found.name);
            if kept.contains(&key) {
                continue;
            }
            let already = existing.contains(&o.found.name);
            let importable =
                !already && !o.found.key_held && crate::mcp::outside_edit(&s, &o, None).is_ok();
            let target = if o.found.remote {
                o.found.shown.clone()
            } else {
                o.found
                    .shown
                    .split(' ')
                    .map(|word| crate::mcp::home_relative(word, &home))
                    .collect::<Vec<_>>()
                    .join(" ")
            };
            out.push(json!({
                "key": key,
                "name": o.found.name,
                "machine": s.hub.as_ref(),
                "agent": o.kind.id(),
                "transport": o.found.transport.label(),
                "target": target,
                "config": o.file,
                "has_secrets": o.found.key_held,
                "secret_env_keys": o.found.secret_keys,
                "already_in_mixtape": already,
                "importable": importable,
            }));
        }
    }

    let names: Vec<&str> = existing.iter().map(String::as_str).collect();
    for r in crate::mcp::remote_outside_rows(&s, &snap, &w.clients.list(), &s.hub, &names) {
        if filter_machine.is_some_and(|m| !r.machine.eq_ignore_ascii_case(m)) {
            continue;
        }
        out.push(json!({
            "key": r.report_key,
            "name": r.name,
            "machine": r.machine,
            "agent": r.agent.id,
            "transport": r.transport_kind.label(),
            "target": r.target,
            "config": r.config,
            "has_secrets": r.has_secrets,
            "secret_env_keys": r.secret_env_keys,
            "already_in_mixtape": r.also_in_mixtape,
            "importable": !r.also_in_mixtape && r.importable_keyless,
        }));
    }
    Json(json!({ "count": out.len(), "servers": out })).into_response()
}

#[derive(Deserialize, Default)]
struct ImportMcpBody {
    #[serde(default)]
    name: Option<String>,
    #[serde(default)]
    dry_run: bool,
    #[serde(default)]
    without_secrets: bool,
    #[serde(default)]
    machine: Option<String>,
}

/// Imports keyless outside MCP servers (or non-secret config with `without_secrets: true`)
/// into `mcp.toml`. Raw secrets are never accepted or written here.
#[allow(clippy::too_many_lines)]
async fn mcp_import(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    body: Option<Json<ImportMcpBody>>,
) -> Response {
    let body = body.map_or_default(|Json(b)| b);
    let Ok(snap) = s.snapshot().await else {
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Could not read the hub catalog.",
        );
    };
    let mut existing: BTreeSet<String> = snap
        .catalog
        .mcp_servers
        .iter()
        .map(|sv| sv.name.to_string())
        .chain(
            snap.catalog
                .mcp_gateway
                .iter()
                .map(|sv| sv.name.to_string()),
        )
        .collect();
    let kept = &snap.catalog.placements.keep.items;
    let target_name = body
        .name
        .as_deref()
        .map(str::trim)
        .filter(|n| !n.is_empty());
    let target_machine = body
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());

    let mut planned: Vec<(String, mixtape_fs::mcp::McpEdit, bool)> = Vec::new();
    let mut skipped: Vec<serde_json::Value> = Vec::new();
    let mut matched_any = false;

    let include_local = target_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub));
    let include_remote = target_machine.is_none_or(|m| !m.eq_ignore_ascii_case(&s.hub));

    if include_local {
        for o in mixtape_fs::mcp::scan_outside(&s.sources.home) {
            let key = format!("mcp:{}:{}#{}", o.kind.id(), o.file, o.found.name);
            if kept.contains(&key) {
                continue;
            }
            if target_name.is_some_and(|n| o.found.name != n && key != n) {
                continue;
            }
            matched_any = true;
            if existing.contains(&o.found.name) {
                skipped.push(json!({ "name": o.found.name, "reason": "already in Mixtape" }));
                continue;
            }
            if o.found.key_held {
                if body.without_secrets {
                    match crate::mcp::outside_local_without_secrets_edit(&s, &o) {
                        Ok((slug, edit)) => {
                            if existing.contains(&slug) {
                                skipped.push(
                                    json!({ "name": o.found.name, "reason": "already in Mixtape" }),
                                );
                                continue;
                            }
                            existing.insert(slug.clone());
                            planned.push((slug, edit, true));
                        }
                        Err(reason) => {
                            skipped.push(json!({ "name": o.found.name, "reason": reason }));
                        }
                    }
                } else {
                    let keys = if o.found.secret_keys.is_empty() {
                        String::new()
                    } else {
                        format!(" ({})", o.found.secret_keys.join(", "))
                    };
                    let slug = mixtape_fs::mcp::suggest_mcp_slug(&o.found.name)
                        .unwrap_or_else(|| o.found.name.clone());
                    skipped.push(json!({
                        "name": o.found.name,
                        "reason": format!(
                            "holds a secret{keys}; import with its key on /mcp#outside-mixtape, or pass --without-secrets and run `mxtp mcp secrets set {slug}`"
                        ),
                    }));
                }
                continue;
            }
            match crate::mcp::outside_edit(&s, &o, None) {
                Ok((slug, edit)) => {
                    if existing.contains(&slug) {
                        skipped
                            .push(json!({ "name": o.found.name, "reason": "already in Mixtape" }));
                        continue;
                    }
                    existing.insert(slug.clone());
                    planned.push((slug, edit, false));
                }
                Err(reason) => {
                    skipped.push(json!({ "name": o.found.name, "reason": reason }));
                }
            }
        }
    }

    if include_remote {
        let mut seen_remote: BTreeSet<(String, &'static str, String, String)> = BTreeSet::new();
        for c in w.clients.list() {
            if c.machine.eq_ignore_ascii_case(&s.hub)
                || target_machine.is_some_and(|m| !c.machine.eq_ignore_ascii_case(m))
            {
                continue;
            }
            let Some(report) = c.report.as_ref() else {
                continue;
            };
            let machine_lower = c.machine.to_ascii_lowercase();
            for h in &report.harnesses {
                for m in &h.mcp_outside {
                    let keep_key = format!(
                        "mcp:{machine_lower}:{}:{}#{}",
                        h.kind.id(),
                        m.config,
                        m.name
                    );
                    if kept.contains(&keep_key) {
                        continue;
                    }
                    if !seen_remote.insert((
                        machine_lower.clone(),
                        h.kind.id(),
                        m.config.clone(),
                        m.name.clone(),
                    )) {
                        continue;
                    }
                    if target_name.is_some_and(|n| m.name != n && m.key != n && keep_key != n) {
                        continue;
                    }
                    matched_any = true;
                    if existing.contains(&m.name) {
                        skipped.push(json!({ "name": m.name, "reason": "already in Mixtape" }));
                        continue;
                    }
                    match crate::mcp::remote_outside_edit(
                        &s,
                        &c.machine,
                        m,
                        !m.transport.is_remote(),
                        body.without_secrets,
                        None,
                    ) {
                        Ok((slug, edit, needs_secret)) => {
                            if existing.contains(&slug) {
                                skipped.push(
                                    json!({ "name": m.name, "reason": "already in Mixtape" }),
                                );
                                continue;
                            }
                            existing.insert(slug.clone());
                            planned.push((slug, edit, needs_secret));
                        }
                        Err(reason) => {
                            skipped.push(json!({ "name": m.name, "reason": reason }));
                        }
                    }
                }
            }
        }
    }

    let kind_label = |edit: &mixtape_fs::mcp::McpEdit| match edit.kind {
        mixtape_fs::mcp::McpEditKind::Local { .. } => "local",
        mixtape_fs::mcp::McpEditKind::Remote { .. } => "remote",
        mixtape_fs::mcp::McpEditKind::Hub { .. } => "hub",
    };

    if body.dry_run {
        let would_import: Vec<serde_json::Value> = planned
            .iter()
            .map(|(slug, edit, needs_secret)| {
                json!({
                    "name": slug,
                    "kind": kind_label(edit),
                    "needs_secret": needs_secret,
                    "note": if *needs_secret {
                        format!("secret must be set separately (`mxtp mcp secrets set {slug}` or /mcp#keys)")
                    } else {
                        String::new()
                    },
                })
            })
            .collect();
        return Json(json!({
            "dry_run": true,
            "would_import": would_import,
            "skipped": skipped,
        }))
        .into_response();
    }

    if planned.is_empty() {
        if let Some(n) = target_name {
            if let Some(skip) = skipped.first() {
                return error(
                    StatusCode::CONFLICT,
                    skip["reason"]
                        .as_str()
                        .unwrap_or("Could not import server."),
                );
            }
            if !matched_any {
                return error(
                    StatusCode::NOT_FOUND,
                    &format!("No outside MCP server named {n} found."),
                );
            }
        }
        return Json(json!({
            "committed": false,
            "imported": [],
            "skipped": skipped,
            "message": "Nothing to import.",
        }))
        .into_response();
    }

    let imported_meta: Vec<serde_json::Value> = planned
        .iter()
        .map(|(slug, edit, needs_secret)| {
            json!({
                "name": slug,
                "kind": kind_label(edit),
                "needs_secret": needs_secret,
            })
        })
        .collect();
    let needs_secrets: Vec<String> = planned
        .iter()
        .filter(|(_, _, needs)| *needs)
        .map(|(slug, _, _)| slug.clone())
        .collect();
    let names_imported: Vec<String> = planned.iter().map(|(s, _, _)| s.clone()).collect();
    let commit_msg = if names_imported.len() == 1 {
        format!("Bring the MCP server {} into Mixtape", names_imported[0])
    } else {
        format!("Bring {} MCP servers into Mixtape", names_imported.len())
    };
    let (_, base) = crate::mcp::current(&s);
    let outcome = crate::mcp::change_file(
        &s,
        Actor::Cli(&auth),
        &base,
        commit_msg,
        Box::new(move |text| {
            let mut next = text.to_owned();
            for (slug, edit, _) in &planned {
                next = mixtape_fs::mcp::upsert_server(&next, None, slug, edit).map_err(|e| e.0)?;
            }
            Ok(next)
        }),
    )
    .await;
    match outcome {
        Ok(outcome) => {
            let mut resp = saved_body(
                &s,
                &w,
                &outcome,
                vec![mixtape_core::catalog::MCP_FILE.to_owned()],
            )
            .await;
            if let Some(obj) = resp.as_object_mut() {
                obj.insert("imported".to_owned(), json!(imported_meta));
                obj.insert("skipped".to_owned(), json!(skipped));
                if !needs_secrets.is_empty() {
                    let cmds: Vec<String> = needs_secrets
                        .iter()
                        .map(|n| format!("`mxtp mcp secrets set {n}`"))
                        .collect();
                    obj.insert(
                        "message".to_owned(),
                        json!(format!(
                            "Imported {} without secrets. Set each secret with {} or on /mcp#keys.",
                            names_imported.join(", "),
                            cmds.join(", ")
                        )),
                    );
                }
            }
            Json(resp).into_response()
        }
        Err(e) => change_error(e),
    }
}

/// Lists subagent definitions stored in Mixtape (`<knowledge>/agents/*.md`).
async fn subagents_list(State(s): State<AppState>, Cli { .. }: Cli) -> Response {
    let items: Vec<serde_json::Value> = mixtape_fs::subagents::list(&s.sources.knowledge)
        .into_iter()
        .map(|d| {
            let fields: std::collections::BTreeMap<String, String> = d
                .header
                .as_ref()
                .map_or_default(|h| h.fields.iter().cloned().collect());
            json!({
                "name": d.name,
                "file": d.file,
                "description": d.header.map_or_default(|h| h.description),
                "fields": fields,
                "problem": d.problem,
            })
        })
        .collect();
    Json(json!({
        "enabled": crate::subagent_pages::enabled(&s),
        "count": items.len(),
        "subagents": items,
    }))
    .into_response()
}

#[derive(Deserialize, Default)]
struct SubagentsOutsideQuery {
    #[serde(default)]
    machine: Option<String>,
}

/// Lists zero-secret outside subagent metadata across the hub and paired remote machines.
async fn subagents_outside(
    State(s): State<AppState>,
    Cli { .. }: Cli,
    axum::extract::Query(q): axum::extract::Query<SubagentsOutsideQuery>,
) -> Response {
    let filter_machine = q
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());
    let stored = mixtape_fs::subagents::list(&s.sources.knowledge);
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    let mut out = Vec::new();

    if filter_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub)) {
        for o in mixtape_fs::subagents::outside(&s.sources.home, &s.sources.knowledge, &keep) {
            if o.kept {
                continue;
            }
            let (state, blocked) = match &o.state {
                mixtape_fs::subagents::State::New => ("new", None),
                mixtape_fs::subagents::State::Same => ("same", None),
                mixtape_fs::subagents::State::Differs => ("differs", None),
                mixtape_fs::subagents::State::Blocked(why) => ("blocked", Some(why.clone())),
            };
            out.push(json!({
                "key": o.key,
                "keep_key": o.key,
                "name": o.name,
                "machine": s.hub.as_ref(),
                "agent": o.kind.id(),
                "format": o.format.id(),
                "shown": o.shown,
                "description": o.description,
                "state": state,
                "has_secret": o.has_secret,
                "importable": o.state == mixtape_fs::subagents::State::New,
                "blocked": blocked,
                "proposal_id": null,
            }));
        }
    }

    let (remote, _) = crate::subagent_pages::remote_outside_rows(&s, &stored, &keep);
    for r in remote {
        if filter_machine.is_some_and(|m| !r.machine.eq_ignore_ascii_case(m)) {
            continue;
        }
        let blocked = if r.state == "blocked" {
            Some(r.note.clone())
        } else {
            None
        };
        let proposal_id = if r.proposal_id.is_empty() {
            None
        } else {
            Some(r.proposal_id.clone())
        };
        out.push(json!({
            "key": r.key,
            "keep_key": r.keep_key,
            "name": r.name,
            "machine": r.machine,
            "agent": r.agent_id,
            "format": r.format,
            "shown": r.shown,
            "description": r.description,
            "state": r.state,
            "has_secret": r.has_secret,
            "importable": r.state == "new" && proposal_id.is_some(),
            "blocked": blocked,
            "proposal_id": proposal_id,
        }));
    }

    Json(json!({ "count": out.len(), "subagents": out })).into_response()
}

#[derive(Deserialize, Default)]
struct ImportSubagentsBody {
    #[serde(default)]
    name: Option<String>,
    #[serde(default)]
    machine: Option<String>,
    #[serde(default)]
    dry_run: bool,
}

/// Imports clean outside subagents (hub-local Claude/Codex/OpenCode/Grok files and staged
/// remote proposals from paired machines) in one atomic commit. Never accepts raw secrets.
#[allow(clippy::too_many_lines)]
async fn subagents_import(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    body: Option<Json<ImportSubagentsBody>>,
) -> Response {
    let body = body.map_or_default(|Json(b)| b);
    let target_name = body
        .name
        .as_deref()
        .map(str::trim)
        .filter(|n| !n.is_empty());
    let target_machine = body
        .machine
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());

    let include_local = target_machine.is_none_or(|m| m.eq_ignore_ascii_case(&s.hub));
    let include_remote = target_machine.is_none_or(|m| !m.eq_ignore_ascii_case(&s.hub));

    let stored = mixtape_fs::subagents::list(&s.sources.knowledge);
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    let mut existing: BTreeSet<String> = stored.iter().map(|d| d.name.clone()).collect();

    let mut planned: Vec<(Slug, String, String, String, Option<String>)> = Vec::new();
    let mut skipped: Vec<serde_json::Value> = Vec::new();
    let mut matched_any = false;

    if include_local {
        for o in mixtape_fs::subagents::outside(&s.sources.home, &s.sources.knowledge, &keep) {
            if o.kept {
                continue;
            }
            if target_name.is_some_and(|n| o.name != n && o.key != n && o.shown != n) {
                continue;
            }
            matched_any = true;
            match &o.state {
                mixtape_fs::subagents::State::Same => {
                    skipped.push(json!({ "name": o.name, "machine": s.hub.as_ref(), "reason": "already in Mixtape" }));
                    continue;
                }
                mixtape_fs::subagents::State::Differs => {
                    skipped.push(json!({ "name": o.name, "machine": s.hub.as_ref(), "reason": "Mixtape has another copy; compare on /subagents first" }));
                    continue;
                }
                mixtape_fs::subagents::State::Blocked(why) => {
                    skipped
                        .push(json!({ "name": o.name, "machine": s.hub.as_ref(), "reason": why }));
                    continue;
                }
                mixtape_fs::subagents::State::New => {}
            }
            let Ok(slug) = Slug::new(&o.name) else {
                skipped.push(json!({ "name": o.name, "machine": s.hub.as_ref(), "reason": "invalid subagent name" }));
                continue;
            };
            if existing.contains(slug.as_str()) {
                skipped.push(json!({ "name": o.name, "machine": s.hub.as_ref(), "reason": "already in Mixtape" }));
                continue;
            }
            match mixtape_fs::subagents::outside_text(&o) {
                Ok(text) => {
                    existing.insert(slug.as_str().to_owned());
                    planned.push((slug, text, o.shown, s.hub.to_string(), None));
                }
                Err(why) => {
                    skipped
                        .push(json!({ "name": o.name, "machine": s.hub.as_ref(), "reason": why }));
                }
            }
        }
    }

    if include_remote {
        let (remote, _) = crate::subagent_pages::remote_outside_rows(&s, &stored, &keep);
        for r in remote {
            if target_machine.is_some_and(|m| !r.machine.eq_ignore_ascii_case(m)) {
                continue;
            }
            if target_name
                .is_some_and(|n| r.name != n && r.key != n && r.keep_key != n && r.shown != n)
            {
                continue;
            }
            matched_any = true;
            if r.state == "same" {
                skipped.push(
                    json!({ "name": r.name, "machine": r.machine, "reason": "already in Mixtape" }),
                );
                continue;
            }
            if r.state == "differs" {
                skipped.push(json!({ "name": r.name, "machine": r.machine, "reason": "Mixtape has another copy; review and approve on /subagents#subagent-proposals" }));
                continue;
            }
            if r.state == "blocked" {
                skipped.push(json!({ "name": r.name, "machine": r.machine, "reason": r.note }));
                continue;
            }
            if r.proposal_id.is_empty() {
                skipped.push(json!({
                    "name": r.name,
                    "machine": r.machine,
                    "reason": format!("waiting for proposal from {}; run mxtp subagents propose {} on {}", r.machine, r.name, r.machine),
                }));
                continue;
            }
            let Some(prop) = w.proposals.get_waiting(&r.proposal_id) else {
                skipped.push(json!({ "name": r.name, "machine": r.machine, "reason": "proposal is no longer waiting" }));
                continue;
            };
            if let Err(why) = crate::proposals::validate(&prop.proposal) {
                skipped.push(json!({ "name": r.name, "machine": r.machine, "reason": why }));
                continue;
            }
            let Ok(slug) = Slug::new(&prop.proposal.name) else {
                skipped.push(json!({ "name": r.name, "machine": r.machine, "reason": "invalid subagent name" }));
                continue;
            };
            if existing.contains(slug.as_str()) {
                skipped.push(
                    json!({ "name": r.name, "machine": r.machine, "reason": "already in Mixtape" }),
                );
                continue;
            }
            let Some(text) = prop
                .files()
                .ok()
                .and_then(|f| f.into_iter().next())
                .and_then(|(_, b, _)| String::from_utf8(b).ok())
            else {
                skipped.push(json!({ "name": r.name, "machine": r.machine, "reason": "proposal file could not be read" }));
                continue;
            };
            existing.insert(slug.as_str().to_owned());
            planned.push((
                slug,
                text,
                format!("{} ({})", r.shown, r.machine),
                r.machine,
                Some(prop.id),
            ));
        }
    }

    if body.dry_run {
        let would_import: Vec<serde_json::Value> = planned
            .iter()
            .map(|(slug, _, origin, machine, _)| {
                json!({
                    "name": slug.as_str(),
                    "machine": machine,
                    "origin": origin,
                })
            })
            .collect();
        return Json(json!({
            "dry_run": true,
            "would_import": would_import,
            "skipped": skipped,
        }))
        .into_response();
    }

    if planned.is_empty() {
        if let Some(n) = target_name {
            if let Some(skip) = skipped.first() {
                return error(
                    StatusCode::CONFLICT,
                    skip["reason"]
                        .as_str()
                        .unwrap_or("Could not import subagent."),
                );
            }
            if !matched_any {
                return error(
                    StatusCode::NOT_FOUND,
                    &format!("No outside subagent named {n} found."),
                );
            }
        }
        return Json(json!({
            "committed": false,
            "imported": [],
            "skipped": skipped,
            "message": "Nothing to import.",
        }))
        .into_response();
    }

    let imported_meta: Vec<serde_json::Value> = planned
        .iter()
        .map(|(slug, _, origin, machine, _)| {
            json!({
                "name": slug.as_str(),
                "machine": machine,
                "origin": origin,
            })
        })
        .collect();
    let files: Vec<String> = planned
        .iter()
        .map(|(slug, _, _, _, _)| mixtape_fs::subagents::rel(slug))
        .collect();
    let approved_proposals: Vec<String> = planned
        .iter()
        .filter_map(|(_, _, _, _, pid)| pid.clone())
        .collect();
    let batch_entries: Vec<(Slug, String, String)> = planned
        .into_iter()
        .map(|(slug, text, origin, _, _)| (slug, text, origin))
        .collect();

    let (repos, apply) =
        match crate::subagent_ops::plan_bring_batch(&s.sources.knowledge, batch_entries) {
            Ok(Some(p)) => p,
            Ok(None) => {
                return Json(json!({
                    "committed": false,
                    "imported": [],
                    "skipped": skipped,
                    "message": "Nothing to import.",
                }))
                .into_response();
            }
            Err(why) => return error(StatusCode::CONFLICT, &why),
        };

    match crate::change::commit_as(&s, Actor::Cli(&auth), repos, apply).await {
        Ok(outcome) => {
            if !approved_proposals.is_empty() {
                let now = crate::clients::now();
                for id in approved_proposals {
                    let _ = w.proposals.decide(
                        &id,
                        mixtape_core::proposal::State::Approved,
                        "Brought into Mixtape.",
                        now,
                    );
                }
                s.ui_events.bump();
            }
            let mut resp = saved_body(&s, &w, &outcome, files).await;
            if let Some(obj) = resp.as_object_mut() {
                obj.insert("imported".to_owned(), json!(imported_meta));
                obj.insert("skipped".to_owned(), json!(skipped));
            }
            Json(resp).into_response()
        }
        Err(e) => change_error(e),
    }
}

/// A local server, as the MCP page's form takes it.
#[derive(Deserialize)]
struct ServerBody {
    command: String,
    #[serde(default)]
    description: String,
    #[serde(default)]
    args: Vec<String>,
    #[serde(default)]
    env: std::collections::BTreeMap<String, String>,
    #[serde(default)]
    requires: Vec<String>,
    /// Only these agents' ids.
    #[serde(default)]
    only: Vec<String>,
    /// Every agent but these.
    #[serde(default)]
    except: Vec<String>,
}

fn agents_set(list: &[String]) -> Result<BTreeSet<HarnessKind>, String> {
    list.iter()
        .map(|id| {
            id.trim()
                .parse::<HarnessKind>()
                .ok()
                .filter(|k| !k.is_host())
                .ok_or_else(|| format!("Unknown agent {id:?}."))
        })
        .collect()
}

async fn mcp_put(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path(name): Path<String>,
    Json(body): Json<ServerBody>,
) -> Response {
    use mixtape_core::catalog::mcp::HarnessFilter;
    let harnesses = match (agents_set(&body.only), agents_set(&body.except)) {
        (Err(m), _) | (_, Err(m)) => return error(StatusCode::BAD_REQUEST, &m),
        (Ok(only), Ok(except)) => match (only.is_empty(), except.is_empty()) {
            (true, true) => None,
            (false, true) => Some(HarnessFilter::Only(only)),
            (true, false) => Some(HarnessFilter::Except(except)),
            (false, false) => {
                return error(StatusCode::BAD_REQUEST, "Give only or except, not both.");
            }
        },
    };
    let input = mixtape_fs::mcp::ServerInput {
        description: body.description.trim().to_owned(),
        command: body.command.trim().to_owned(),
        args: body.args,
        env: body.env,
        requires: body.requires,
        harnesses,
    };
    match crate::mcp::set_server_as(&s, Actor::Cli(&auth), &name, input).await {
        Ok(outcome) => {
            saved(
                &s,
                &w,
                &outcome,
                vec![mixtape_core::catalog::MCP_FILE.to_owned()],
            )
            .await
        }
        Err(e) => change_error(e),
    }
}

async fn mcp_delete(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path(name): Path<String>,
) -> Response {
    let result = crate::mcp::remove_server_as(&s, Actor::Cli(&auth), &name).await;
    changed(
        &s,
        &w,
        result,
        vec![mixtape_core::catalog::MCP_FILE.to_owned()],
    )
    .await
}

/// The keystore's key names (never a value).
async fn secrets_list(State(s): State<AppState>, _: Cli) -> Response {
    let Some(gw) = &s.gateway else {
        return error(StatusCode::NOT_FOUND, "The MCP gateway is off on this hub.");
    };
    match gw.keystore().names() {
        Ok(names) => Json(json!({ "count": names.len(), "secrets": names })).into_response(),
        Err(_) => error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "The keystore can't be read.",
        ),
    }
}

/// `{"value": "…"}`, taken into a `Secret` at once. No `Debug`, so it can't be logged.
#[derive(Deserialize)]
struct SecretBody {
    value: String,
}

async fn secret_put(
    State(s): State<AppState>,
    Cli { auth, .. }: Cli,
    Path(name): Path<String>,
    Json(body): Json<SecretBody>,
) -> Response {
    let value = Secret::new(body.value);
    let Some(gw) = &s.gateway else {
        return error(StatusCode::NOT_FOUND, "The MCP gateway is off on this hub.");
    };
    if let Some(no) = bad_key_name(&name) {
        return no;
    }
    let replaced = gw.keystore().has(&name);
    match gw.keystore().set(&name, &value) {
        Ok(()) => {
            gw.key_changed(&name);
            s.ui_events.bump();
            let did = if replaced { "replaced" } else { "set" };
            tracing::warn!("MCP key {name} {did} with CLI token {}", auth.id);
            Json(json!({
                "name": name,
                "replaced": replaced,
                "message": format!("Key {name} {did} in the hub's keystore. It is never shown again; reference it as {{secret:{name}}}."),
            }))
            .into_response()
        }
        Err(mixtape_keystore::KeystoreError::BadValue) => error(
            StatusCode::BAD_REQUEST,
            "That value can't be stored (empty, too long, or with a line break).",
        ),
        Err(mixtape_keystore::KeystoreError::NameLooksLikeKey) => error(
            StatusCode::BAD_REQUEST,
            "That name looks like a key itself; name it after the service instead.",
        ),
        Err(e) => {
            tracing::warn!("MCP key {name} not saved: {e}");
            error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "The key couldn't be saved.",
            )
        }
    }
}

/// Refuses a key name the keystore can't hold or that looks like a key itself, before it
/// is used, logged or echoed.
fn bad_key_name(name: &str) -> Option<Response> {
    (!mixtape_keystore::valid_name(name)
        || mixtape_core::catalog::secret::looks_secret(name))
    .then(|| {
        error(
            StatusCode::BAD_REQUEST,
            "A key's name is lowercase letters, digits, '.', '-' and '_' (at most 64), and not a key itself.",
        )
    })
}

async fn secret_delete(
    State(s): State<AppState>,
    Cli { auth, .. }: Cli,
    Path(name): Path<String>,
) -> Response {
    let Some(gw) = &s.gateway else {
        return error(StatusCode::NOT_FOUND, "The MCP gateway is off on this hub.");
    };
    if let Some(no) = bad_key_name(&name) {
        return no;
    }
    match gw.keystore().remove(&name) {
        Ok(true) => {
            gw.key_changed(&name);
            s.ui_events.bump();
            tracing::warn!("MCP key {name} removed with CLI token {}", auth.id);
            Json(json!({ "name": name, "removed": true })).into_response()
        }
        Ok(false) => error(StatusCode::NOT_FOUND, &format!("No key called {name}.")),
        Err(e) => {
            tracing::warn!("MCP key {name} not removed: {e}");
            error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "The key couldn't be removed.",
            )
        }
    }
}

// ---------------------------------------------------------------- proposals

async fn proposals_list(State(s): State<AppState>, _: Cli) -> Response {
    let list = proposal_review::listed(&s);
    Json(json!({ "count": list.len(), "proposals": list })).into_response()
}

async fn proposal_approve(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Path(id): Path<String>,
) -> Response {
    let result = proposal_review::approve_as(&s, Actor::Cli(&auth), &id).await;
    changed(&s, &w, result, Vec::new()).await
}

async fn proposal_decline(State(s): State<AppState>, _: Cli, Path(id): Path<String>) -> Response {
    match proposal_review::decline_checked(&s, &id) {
        Ok(()) => Json(json!({ "id": id, "declined": true })).into_response(),
        Err(e) => change_error(e),
    }
}

// ---------------------------------------------------------------- settings and sync

/// Settings as the CLI reads and writes them.
#[derive(Debug, Serialize, Deserialize, PartialEq, Eq)]
pub(crate) struct SettingsJson {
    pub push_after_save: bool,
    /// `[updates] auto-update-all` in `mixtape/placements.toml`.
    pub auto_update_all: bool,
    /// Opt-in Subagents section visibility.
    #[serde(default)]
    pub subagents: bool,
}

fn settings_json(s: &AppState, w: &Writer) -> SettingsJson {
    let now = w.settings();
    let auto = mixtape_fs::library::read_placements(&s.sources.knowledge)
        .is_ok_and(|(p, _)| p.updates.auto_update_all);
    SettingsJson {
        push_after_save: now.push_after_save,
        auto_update_all: auto,
        subagents: now.subagents,
    }
}

async fn settings_get(State(s): State<AppState>, Cli { w, .. }: Cli) -> Response {
    Json(settings_json(&s, &w)).into_response()
}

#[derive(Default, Deserialize)]
#[serde(deny_unknown_fields)]
struct SettingsPatch {
    #[serde(default)]
    push_after_save: Option<bool>,
    #[serde(default)]
    auto_update_all: Option<bool>,
    #[serde(default)]
    subagents: Option<bool>,
    /// Gone with decision 0108 (every save syncs; background sync has no expiry). Still
    /// accepted from older CLIs, and ignored.
    #[serde(default, rename = "send_on_save")]
    _send_on_save: Option<bool>,
    #[serde(default, rename = "delegation_ttl")]
    _delegation_ttl: Option<String>,
}

async fn settings_patch(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Json(p): Json<SettingsPatch>,
) -> Response {
    let now = w.settings();
    let next = Settings {
        push_after_save: p.push_after_save.unwrap_or(now.push_after_save),
        subagents: p.subagents.unwrap_or(now.subagents),
        ..now.clone()
    };
    if next != now {
        if let Err(e) = w.save_settings(next) {
            tracing::warn!("settings not saved: {e}");
            return error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "Settings couldn't be saved.",
            );
        }
        s.ui_events.bump();
    }
    if let Some(on) = p.auto_update_all
        && settings_json(&s, &w).auto_update_all != on
    {
        let word = if on { "on" } else { "off" };
        let result = change::edit_placements(
            &s,
            Actor::Cli(&auth),
            format!("Turn auto-update {word} for all skills"),
            move |pl| {
                pl.updates.auto_update_all = on;
                Ok(())
            },
        )
        .await;
        if let Err(e) = result {
            return change_error(e);
        }
    }
    Json(settings_json(&s, &w)).into_response()
}

async fn dream_get(State(s): State<AppState>, Cli { w, .. }: Cli) -> Response {
    let cfg = crate::dream::read_config(&s.sources.knowledge);
    Json(json!({
        "enabled": cfg.enabled,
        "cadence": cfg.cadence,
        "session_threshold": cfg.session_threshold,
        "deep_interval_days": cfg.deep_interval_days,
        "machine": cfg.machine,
        "agent": cfg.agent,
        "scopes": cfg.scopes,
        "last_run": w.dream_runs.last_run(),
        "last_deep_at": w.dream_runs.last_deep_at(),
        "recent_runs": w.dream_runs.list(),
    }))
    .into_response()
}

async fn dream_patch(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Json(patch): Json<crate::dream::DreamAdminPatch>,
) -> Response {
    let current = crate::dream::read_config(&s.sources.knowledge);
    let paired = w.clients.list();
    let next = match crate::dream::apply_admin_patch(&current, &patch, &paired) {
        Ok(cfg) => cfg,
        Err(msg) => return error(StatusCode::BAD_REQUEST, &msg),
    };
    let result =
        crate::dream::save_config(&s, Actor::Cli(&auth), next.clone(), current.enabled).await;
    match result {
        Ok(outcome) => {
            let mut body = saved_body(
                &s,
                &w,
                &outcome,
                vec![mixtape_core::dream::DREAM_FILE.to_owned()],
            )
            .await;
            if let Some(obj) = body.as_object_mut() {
                obj.insert("dream".to_owned(), json!(next));
            }
            Json(body).into_response()
        }
        Err(e) => change_error(e),
    }
}

async fn sync_status(State(s): State<AppState>, Cli { w, .. }: Cli) -> Response {
    let status = s.delegation_status();
    let state = crate::delegation::SyncState::of(&w, crate::clients::now());
    let waiting = crate::distribute::waiting(&s).await.and_then(|w| w.text());
    Json(json!({
        "live": status.active,
        "active": status.active,
        "paused": status.paused,
        "state": state.key(),
        "expires_at": status.expires_at,
        "never_expires": status.never_expires,
        "post_quantum": status.post_quantum,
        "latest_update": w.releases.numbers().last().copied(),
        "waiting": waiting,
        "hub_url": w.origin(),
        "unlock": format!("Background sync is turned on only with your passkey: open {}/settings#sync.", w.origin()),
    }))
    .into_response()
}

/// `POST /api/admin/sync/pause` (and `/lock`, its old name): Pause sync, as Settings does.
async fn sync_lock(State(s): State<AppState>, Cli { w, auth }: Cli) -> Response {
    if let Err(e) = w.delegation.pause() {
        tracing::error!("{e}");
        return error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Background sync stopped, but the pause couldn't be saved to disk.",
        );
    }
    s.ui_events.bump();
    tracing::warn!("background sync paused with CLI token {}", auth.id);
    Json(json!({
        "live": false,
        "active": false,
        "paused": true,
        "message": "Background sync paused. Resuming it needs your passkey on the hub."
    }))
    .into_response()
}

#[cfg(test)]
mod tests {
    use axum::body::Body;
    use axum::http::{Request, StatusCode};
    use serde_json::{Value, json};

    use crate::distribute::tests::{LOGIN, SendHub, assertion, call, git};
    use crate::test_repo::bearer_json;

    fn token(hub: &SendHub) -> (String, String) {
        let (made, raw) = hub.writer().tokens.create("desk").unwrap();
        (made.id, raw)
    }

    fn req(method: &str, path: &str, token: Option<&str>, body: Option<Value>) -> Request<Body> {
        bearer_json(method, path, token, body.map(|b| b.to_string()))
    }

    async fn api(hub: &SendHub, t: &str, method: &str, path: &str, body: Option<Value>) -> Value {
        let (status, text) = call(&hub.app, req(method, path, Some(t), body)).await;
        assert!(status.is_success(), "{method} {path}: {status} {text}");
        serde_json::from_str(&text).unwrap()
    }

    fn last_commit(hub: &SendHub) -> String {
        git(&hub.knowledge, &["log", "-1", "--format=%B"])
    }

    #[tokio::test]
    async fn refused_without_a_live_token_and_on_a_read_only_hub() {
        let hub = SendHub::new();
        let get = |t: Option<&str>| req("GET", "/api/admin/skills", t, None);
        assert_eq!(call(&hub.app, get(None)).await.0, StatusCode::UNAUTHORIZED);
        assert_eq!(
            call(&hub.app, get(Some("not-a-token"))).await.0,
            StatusCode::UNAUTHORIZED
        );
        // The owner's signed-in session isn't a CLI token either.
        let (status, _) = call(&hub.app, hub.get("/api/admin/skills")).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);
        let (id, raw) = token(&hub);
        assert_eq!(call(&hub.app, get(Some(&raw))).await.0, StatusCode::OK);
        assert!(hub.writer().tokens.remove(&id).unwrap());
        let (status, body) = call(&hub.app, get(Some(&raw))).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED, "revoked");
        assert!(body.contains("mxtp login"), "{body}");

        let read_only = crate::AppState::new((*hub.state.sources).clone(), "hub", Vec::new(), None);
        let app = crate::test_router(read_only, &[LOGIN]);
        let put = req(
            "PUT",
            "/api/admin/memory/x",
            Some(&raw),
            Some(json!({ "content": "x" })),
        );
        assert_eq!(call(&app, put).await.0, StatusCode::FORBIDDEN);
    }

    #[tokio::test]
    async fn skills_memory_instructions_and_settings_round_trip_as_cli_commits() {
        let hub = SendHub::new();
        let (id, t) = token(&hub);
        let skill = "---\nname: notes\ndescription: Takes notes\n---\n# Notes\n";
        let saved = api(
            &hub,
            &t,
            "PUT",
            "/api/admin/skills/private/notes",
            Some(json!({ "content": skill, "files": [{ "path": "ref.md", "content": "r\n" }] })),
        )
        .await;
        assert_eq!(saved["committed"], true, "{saved}");
        let msg = last_commit(&hub);
        assert!(msg.contains("Mixtape-Change: cli"), "{msg}");
        assert!(msg.contains(&format!("Mixtape-Cli-Token: {id}")), "{msg}");
        assert!(!msg.contains(&t), "the raw token never goes in git");

        let list = api(&hub, &t, "GET", "/api/admin/skills", None).await;
        assert!(
            list["skills"]
                .as_array()
                .unwrap()
                .iter()
                .any(|k| k["name"] == "notes" && k["scope"] == "private"),
            "{list}"
        );
        let shown = api(&hub, &t, "GET", "/api/admin/skills/private/notes", None).await;
        assert_eq!(shown["content"], skill);
        // An edit without files keeps the others.
        let edited = skill.replace("# Notes", "# Notes, edited");
        api(
            &hub,
            &t,
            "PUT",
            "/api/admin/skills/private/notes",
            Some(json!({ "content": edited })),
        )
        .await;
        assert!(hub.knowledge.join("skills/notes/ref.md").is_file());
        api(
            &hub,
            &t,
            "POST",
            "/api/admin/skills/private/notes/agents",
            Some(json!({ "agent": "codex", "on": false })),
        )
        .await;
        let placements =
            std::fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
        assert!(placements.contains("codex"), "{placements}");

        api(
            &hub,
            &t,
            "PUT",
            "/api/admin/memory/deploy-notes",
            Some(json!({ "content": "# Deploy\nRun tests.\n" })),
        )
        .await;
        let note = api(&hub, &t, "GET", "/api/admin/memory/deploy-notes", None).await;
        assert!(note["content"].as_str().unwrap().contains("Run tests."));
        api(&hub, &t, "DELETE", "/api/admin/memory/deploy-notes", None).await;
        assert!(!hub.knowledge.join("memory/deploy-notes.md").exists());

        api(
            &hub,
            &t,
            "PUT",
            "/api/admin/instructions/global",
            Some(json!({ "content": "# Global\nBe brief.\n" })),
        )
        .await;
        let global = api(&hub, &t, "GET", "/api/admin/instructions/global", None).await;
        assert_eq!(global["content"], "# Global\nBe brief.\n");

        let old = json!({ "push_after_save": true, "send_on_save": false, "delegation_ttl": "1w" });
        let patched = api(&hub, &t, "PATCH", "/api/admin/settings", Some(old)).await;
        // Send on save and the delegation lifetime are gone since decision 0108.
        assert_eq!(
            (
                patched["push_after_save"].as_bool(),
                patched.get("send_on_save")
            ),
            (Some(true), None)
        );
        let (status, _) = call(
            &hub.app,
            req(
                "PATCH",
                "/api/admin/settings",
                Some(&t),
                Some(json!({ "owner_keys": [] })),
            ),
        )
        .await;
        assert!(status.is_client_error(), "unknown settings are refused");

        let proposals = api(&hub, &t, "GET", "/api/admin/proposals", None).await;
        assert_eq!(proposals["proposals"], json!([]));
        let (status, _) = call(
            &hub.app,
            req("POST", "/api/admin/proposals/nope/approve", Some(&t), None),
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT, "no longer waiting");
    }

    #[tokio::test]
    async fn an_mcp_key_is_write_only() {
        let hub = SendHub::new();
        let (_, t) = token(&hub);
        let value = "value-that-must-never-come-back-7f3a";
        let (status, body) = call(
            &hub.app,
            req(
                "PUT",
                "/api/admin/mcp/secrets/search",
                Some(&t),
                Some(json!({ "value": value })),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert!(!body.contains(value), "{body}");
        let (_, list) = call(
            &hub.app,
            req("GET", "/api/admin/mcp/secrets", Some(&t), None),
        )
        .await;
        assert!(
            list.contains("\"search\"") && !list.contains(value),
            "{list}"
        );
        let logged = git(&hub.knowledge, &["log", "-p", "--all"]);
        assert!(!logged.contains(value), "never in git");
        // No route reads a key back.
        let (status, body) = call(
            &hub.app,
            req("GET", "/api/admin/mcp/secrets/search", Some(&t), None),
        )
        .await;
        assert!(
            !body.contains(value) && status != StatusCode::OK,
            "{status}"
        );

        api(&hub, &t, "DELETE", "/api/admin/mcp/secrets/search", None).await;
        let (status, _) = call(
            &hub.app,
            req("DELETE", "/api/admin/mcp/secrets/search", Some(&t), None),
        )
        .await;
        assert_eq!(status, StatusCode::NOT_FOUND);

        // A name that isn't a key name, or looks like a key, is refused before it is
        // used or echoed back.
        let fake = "ghp_000000000000000000000000000000000000";
        for bad in ["..", "Upper", "a%2Fb", fake] {
            let (status, body) = call(
                &hub.app,
                req(
                    "DELETE",
                    &format!("/api/admin/mcp/secrets/{bad}"),
                    Some(&t),
                    None,
                ),
            )
            .await;
            assert_eq!(status, StatusCode::BAD_REQUEST, "{bad}: {body}");
            assert!(!body.contains(fake), "{body}");
        }
    }

    /// The owner turns background sync on with a passkey; the token's saves, hooks
    /// included, then sync on their own. The token can pause it but never resume it.
    #[tokio::test]
    async fn a_cli_token_syncs_saves_in_the_background_but_never_resumes_it() {
        let hub = SendHub::new();
        let (_, t) = token(&hub);
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Seeded by the test\n").unwrap();
        git(&hub.knowledge, &["add", "-A"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "seed"]);
        hub.send_all().await;
        assert_eq!(hub.writer().releases.numbers(), vec![1]);

        // Not on yet: a save is committed and waits for the owner to turn sync on.
        let saved = api(
            &hub,
            &t,
            "PUT",
            "/api/admin/memory/one",
            Some(json!({ "content": "# One\n" })),
        )
        .await;
        assert_eq!(
            (&saved["committed"], &saved["sent"], &saved["needs_passkey"]),
            (&json!(true), &json!(false), &json!(true)),
            "{saved}"
        );
        let message = saved["message"].as_str().unwrap();
        assert!(
            message.contains("https://hub.test/settings#sync"),
            "{message}"
        );

        // The token can't start background sync: there is no such route for it, and the
        // owner's ceremony needs the signed-in session.
        for path in ["/api/admin/sync/unlock", "/api/admin/sync/start"] {
            let (status, _) = call(&hub.app, req("POST", path, Some(&t), None)).await;
            assert!(status.is_client_error(), "{path}: {status}");
        }
        let (status, _) = call(
            &hub.app,
            req("POST", "/delegation/start", Some(&t), Some(json!({}))),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        for path in ["/passkeys/enroll/start", "/release/sign"] {
            let (status, _) = call(&hub.app, req("POST", path, Some(&t), Some(json!({})))).await;
            assert!(status.is_client_error(), "{path}: {status}");
        }
        assert_eq!(hub.writer().releases.numbers(), vec![1]);

        // The owner unlocks with a passkey.
        let (status, body) = call(&hub.app, hub.post("/delegation/start", "{}", true)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let start: Value = serde_json::from_str(&body).unwrap();
        let challenge =
            crate::distribute::decode_b64(start["challenge"].as_str().unwrap()).unwrap();
        let finish = assertion(&challenge, start["pending"].as_str().unwrap());
        let (status, body) = call(&hub.app, hub.post("/delegation/finish", &finish, true)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let after_unlock = *hub.writer().releases.numbers().last().unwrap();

        let saved = api(
            &hub,
            &t,
            "PUT",
            "/api/admin/memory/two",
            Some(json!({ "content": "# Two\n" })),
        )
        .await;
        assert_eq!(saved["sent"], true, "{saved}");
        assert_eq!(saved["update"], after_unlock + 1);

        // A hook with its script syncs too (decision 0108).
        let hook = json!({
            "event": "pre-tool-use",
            "script_filename": "guard.sh",
            "script_content": "#!/bin/sh\nexit 0\n"
        });
        let saved = api(&hub, &t, "PUT", "/api/admin/hooks/global/guard", Some(hook)).await;
        assert_eq!(
            (&saved["committed"], &saved["sent"], &saved["needs_passkey"]),
            (&json!(true), &json!(true), &json!(false)),
            "{saved}"
        );
        assert_eq!(saved["update"], after_unlock + 2, "{saved}");

        let status = api(&hub, &t, "GET", "/api/admin/sync", None).await;
        assert_eq!(status["live"], true);
        assert_eq!(status["never_expires"], true, "{status}");
        api(&hub, &t, "POST", "/api/admin/sync/pause", None).await;
        let status = api(&hub, &t, "GET", "/api/admin/sync", None).await;
        assert_eq!(status["live"], false);
        assert_eq!(status["paused"], true, "{status}");
        assert_eq!(status["state"], "paused", "{status}");
        assert!(!hub.writer().delegation.is_active(crate::clients::now()));
        // The old name still pauses.
        api(&hub, &t, "POST", "/api/admin/sync/lock", None).await;
        assert!(hub.writer().delegation.is_paused());
    }

    #[tokio::test]
    async fn cli_token_can_pause_and_re_enable_hooks() {
        let hub = SendHub::new();
        let (_, t) = token(&hub);

        let hook = json!({
            "event": "pre-tool-use",
            "script_filename": "guard.sh",
            "script_content": "#!/bin/sh\nexit 0\n"
        });
        let saved = api(&hub, &t, "PUT", "/api/admin/hooks/global/guard", Some(hook)).await;
        assert_eq!(saved["committed"], true, "{saved}");

        let paused = api(
            &hub,
            &t,
            "POST",
            "/api/admin/hooks/global/guard/enabled",
            Some(json!({ "enabled": false })),
        )
        .await;
        assert_eq!(paused["committed"], true, "{paused}");
        let listed = api(&hub, &t, "GET", "/api/admin/hooks", None).await;
        assert_eq!(listed["hooks"][0]["enabled"], false, "{listed}");
        let shown = api(&hub, &t, "GET", "/api/admin/hooks/global/guard", None).await;
        assert_eq!(shown["enabled"], false, "{shown}");

        // Pausing again is Unchanged (committed == false).
        let again = api(
            &hub,
            &t,
            "POST",
            "/api/admin/hooks/global/guard/enabled",
            Some(json!({ "enabled": false })),
        )
        .await;
        assert_eq!(again["committed"], false, "{again}");

        // Re-enabling commits and restores enabled: true.
        let resumed = api(
            &hub,
            &t,
            "POST",
            "/api/admin/hooks/global/guard/enabled",
            Some(json!({ "enabled": true })),
        )
        .await;
        assert_eq!(resumed["committed"], true, "{resumed}");
        let listed = api(&hub, &t, "GET", "/api/admin/hooks", None).await;
        assert_eq!(listed["hooks"][0]["enabled"], true, "{listed}");
    }

    #[tokio::test]
    async fn cli_token_can_toggle_instruction_agents() {
        let hub = SendHub::new();
        let (_, t) = token(&hub);

        // Opt Codex out of Global AGENTS.md.
        let off = api(
            &hub,
            &t,
            "POST",
            "/api/admin/instructions/global/AGENTS.md/agents",
            Some(json!({ "off": ["codex"] })),
        )
        .await;
        assert_eq!(off["committed"], true, "{off}");
        let toml = std::fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
        assert!(toml.contains("global-off = [\"codex\"]"), "{toml}");

        // Clear Codex back to default.
        let on = api(
            &hub,
            &t,
            "POST",
            "/api/admin/instructions/global/AGENTS.md/agents",
            Some(json!({ "on": ["codex"] })),
        )
        .await;
        assert_eq!(on["committed"], true, "{on}");
        let toml_after =
            std::fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
        assert!(!toml_after.contains("global-off"), "{toml_after}");

        // Empty body is refused with 400.
        let (status, _) = call(
            &hub.app,
            req(
                "POST",
                "/api/admin/instructions/global/AGENTS.md/agents",
                Some(&t),
                Some(json!({})),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
    }

    async fn seed_apple_skill_hub() -> (SendHub, String) {
        let hub = SendHub::new();
        let (_, t) = token(&hub);
        let put = api(
            &hub,
            &t,
            "PUT",
            "/api/admin/skills/private/apple-release",
            Some(json!({
                "content": "---\nname: apple-release\ndescription: Ship iOS builds\nrequires:\n  - xcodebuild\n---\n# Apple\n"
            })),
        )
        .await;
        assert_eq!(put["committed"], true, "{put}");
        let _ = hub
            .writer()
            .clients
            .pair("macbook-air", "me", None)
            .unwrap();
        let om = hub
            .writer()
            .clients
            .pair("workstation", "me", None)
            .unwrap();
        let skip_msg =
            "skill apple-release skipped here: requires xcodebuild (not installed)".to_owned();
        hub.writer()
            .clients
            .record(
                &om.id,
                Some(mixtape_core::distribution::Report {
                    release: Some(1),
                    at: crate::clients::now(),
                    harnesses: Vec::new(),
                    problems: vec![skip_msg.clone()],
                    problem_items: vec![mixtape_core::distribution::ReportedProblem {
                        kind: mixtape_core::distribution::ProblemKind::SkillSkipped {
                            name: "apple-release".to_owned(),
                        },
                        text: skip_msg,
                    }],
                    ..Default::default()
                }),
                &crate::clients::Build::default(),
            )
            .unwrap();
        (hub, t)
    }

    #[tokio::test]
    async fn skill_machines_admin_api_round_trip_and_validation() {
        let (hub, t) = seed_apple_skill_hub().await;

        let (status, html) = call(&hub.app, hub.get("/skills/private/apple-release")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(!html.contains("<dt>Skipped on</dt>"), "{html}");
        assert!(html.contains("<dt>Needs</dt>"), "{html}");
        assert!(
            html.contains(r#"<details id="machines" class="aside-machines" open>"#),
            "{html}"
        );
        assert!(html.contains("xcodebuild not installed"), "{html}");
        assert!(html.contains("1 of 2"), "{html}");

        let got = api(
            &hub,
            &t,
            "GET",
            "/api/admin/skills/private/apple-release/machines",
            None,
        )
        .await;
        assert_eq!(got["machines"].as_array().unwrap().len(), 2, "{got}");
        assert_eq!(got["machines"][1]["subtitle"], "xcodebuild not installed");

        let on = api(
            &hub,
            &t,
            "POST",
            "/api/admin/skills/private/apple-release/machines",
            Some(json!({ "machine": "workstation", "mode": "on" })),
        )
        .await;
        assert_eq!(on["committed"], true, "{on}");
        let toml = std::fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
        assert!(toml.contains("machines-on = [\"workstation\"]"), "{toml}");

        let (status, html) = call(&hub.app, hub.get("/skills/private/apple-release")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(html.contains("On without xcodebuild"), "{html}");
        assert!(html.contains("Reset to automatic"), "{html}");

        for bad in [
            json!({ "machine": "workstation", "mode": "bogus" }),
            json!({ "machine": "bad/name", "mode": "off" }),
            json!({ "machine": "workstation", "mode": "off", "reset": true }),
        ] {
            let (status, _) = call(
                &hub.app,
                req(
                    "POST",
                    "/api/admin/skills/private/apple-release/machines",
                    Some(&t),
                    Some(bad),
                ),
            )
            .await;
            assert_eq!(status, StatusCode::BAD_REQUEST);
        }
    }

    #[tokio::test]
    async fn skill_machines_web_form_route_enforces_csrf_toggles_and_resets() {
        let (hub, _) = seed_apple_skill_hub().await;
        let form_req = |cookie: Option<String>, body: String| {
            let mut b = axum::http::Request::builder()
                .method("POST")
                .uri("/skills/private/apple-release/machines")
                .header("tailscale-user-login", crate::test_repo::LOGIN)
                .header("origin", crate::test_repo::ORIGIN)
                .header("content-type", "application/x-www-form-urlencoded");
            if let Some(c) = cookie {
                b = b.header("cookie", c);
            }
            b.body(axum::body::Body::from(body)).unwrap()
        };

        let (status, _) = call(
            &hub.app,
            form_req(None, "csrf=bad&machine=macbook-air&mode=off".to_owned()),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);

        let cookie = format!("{}={}", crate::auth::COOKIE, hub.cookie);
        let res = tower::ServiceExt::oneshot(
            hub.app.clone(),
            form_req(
                Some(cookie.clone()),
                format!(
                    "csrf={}&machine=macbook-air&mode=off&scope=global",
                    hub.csrf
                ),
            ),
        )
        .await
        .unwrap();
        assert_eq!(res.status(), StatusCode::SEE_OTHER);
        let loc = res.headers().get("location").unwrap().to_str().unwrap();
        assert!(
            loc.starts_with("/skills/private/apple-release?")
                && loc.contains("open=machines")
                && loc.ends_with("#machines"),
            "{loc}"
        );
        let toml = std::fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
        assert!(toml.contains("machines-off = [\"macbook-air\"]"), "{toml}");

        let res = tower::ServiceExt::oneshot(
            hub.app.clone(),
            form_req(
                Some(cookie),
                format!("csrf={}&reset=1&scope=global", hub.csrf),
            ),
        )
        .await
        .unwrap();
        assert_eq!(res.status(), StatusCode::SEE_OTHER);
        let toml_after = std::fs::read_to_string(hub.knowledge.join("mixtape/placements.toml"))
            .unwrap_or_default();
        assert!(
            !toml_after.contains("machines-off") && !toml_after.contains("machines-on"),
            "{toml_after}"
        );
    }

    #[tokio::test]
    async fn mcp_outside_and_import_api_covers_dry_run_keyless_and_without_secrets() {
        let fake = "ghp_000000000000000000000000000000000000";
        let hub = SendHub::new();
        let (_, t) = token(&hub);

        std::fs::create_dir_all(hub.home.join(".cursor")).unwrap();
        std::fs::write(
            hub.home.join(".cursor/mcp.json"),
            format!(
                r#"{{"mcpServers":{{"docs":{{"type":"http","url":"https://docs.example.com/mcp"}},"gh":{{"command":"gh-mcp","env":{{"GITHUB_TOKEN":"{fake}"}}}}}}}}"#
            ),
        )
        .unwrap();

        let listed = api(&hub, &t, "GET", "/api/admin/mcp/outside", None).await;
        assert_eq!(listed["count"], 2, "{listed}");
        assert!(!listed.to_string().contains(fake));

        // Dry run writes nothing.
        let dry = api(
            &hub,
            &t,
            "POST",
            "/api/admin/mcp/import",
            Some(json!({ "dry_run": true })),
        )
        .await;
        assert_eq!(dry["dry_run"], true, "{dry}");
        assert_eq!(dry["would_import"][0]["name"], "docs");
        assert_eq!(dry["skipped"][0]["name"], "gh");
        assert!(!hub.knowledge.join("mcp.toml").exists());

        // Attempting to import keyed server without --without-secrets returns 409 with guidance.
        let (status, body) = call(
            &hub.app,
            req(
                "POST",
                "/api/admin/mcp/import",
                Some(&t),
                Some(json!({ "name": "gh" })),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT, "{body}");
        assert!(
            body.contains("--without-secrets") && !body.contains(fake),
            "{body}"
        );

        // Importing keyless server succeeds.
        let imported = api(
            &hub,
            &t,
            "POST",
            "/api/admin/mcp/import",
            Some(json!({ "name": "docs" })),
        )
        .await;
        assert_eq!(imported["committed"], true, "{imported}");
        assert_eq!(imported["imported"][0]["name"], "docs");
        assert_eq!(imported["imported"][0]["kind"], "remote");

        // Importing keyed server with --without-secrets creates secret-free hub config.
        let without = api(
            &hub,
            &t,
            "POST",
            "/api/admin/mcp/import",
            Some(json!({ "name": "gh", "without_secrets": true })),
        )
        .await;
        assert_eq!(without["committed"], true, "{without}");
        assert!(
            without["message"]
                .as_str()
                .unwrap()
                .contains("mxtp mcp secrets set gh")
        );
        let toml = std::fs::read_to_string(hub.knowledge.join("mcp.toml")).unwrap();
        assert!(toml.contains("GITHUB_TOKEN = \"{secret:gh}\""), "{toml}");
        assert!(!toml.contains(fake));
    }

    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn mcp_import_scans_local_and_remote_preserves_sse_and_rejects_redacted_urls() {
        let fake = "ghp_000000000000000000000000000000000000";
        let hub = SendHub::new();
        let (_, t) = token(&hub);

        // Hub-local: keyless stdio (`hub-tool`), path-token URL (`local-redacted`), and a
        // server `shared` that we will dismiss in `[keep]`.
        std::fs::write(
            hub.home.join(".claude.json"),
            format!(
                r#"{{"mcpServers":{{"hub-tool":{{"command":"hub-mcp"}},"local-redacted":{{"type":"http","url":"https://api.example.com/v1/{fake}/mcp"}},"shared":{{"command":"local-shared"}}}}}}"#
            ),
        )
        .unwrap();
        std::fs::create_dir_all(hub.knowledge.join("mixtape")).unwrap();
        std::fs::write(
            hub.knowledge.join("mixtape/placements.toml"),
            "[keep]\nitems = [\"mcp:claude-code:~/.claude.json#shared\"]\n",
        )
        .unwrap();
        git(&hub.knowledge, &["add", "mixtape/placements.toml"]);
        git(&hub.knowledge, &["commit", "-m", "keep local shared"]);

        // Paired remote machine `workstation` with keyless SSE, keyless stdio (`remote-tool`),
        // same-named `shared` server, and a path-token redacted URL (`remote-redacted`).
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
                            "key": "mcp:claude-code:~/.claude.json#events-sse",
                            "name": "events-sse",
                            "transport": "sse",
                            "target": "https://events.example.com/sse",
                            "url": "https://events.example.com/sse",
                            "config": "~/.claude.json"
                        },
                        {
                            "key": "mcp:claude-code:~/.claude.json#remote-tool",
                            "name": "remote-tool",
                            "transport": "stdio",
                            "target": "~/bin/remote-mcp",
                            "command": "~/bin/remote-mcp",
                            "config": "~/.claude.json"
                        },
                        {
                            "key": "mcp:claude-code:~/.claude.json#shared",
                            "name": "shared",
                            "transport": "stdio",
                            "target": "remote-shared",
                            "command": "remote-shared",
                            "config": "~/.claude.json"
                        },
                        {
                            "key": "mcp:claude-code:~/.claude.json#remote-redacted",
                            "name": "remote-redacted",
                            "transport": "http",
                            "target": format!("https://mcp.example.com/v1/{fake}/mcp"),
                            "url": format!("https://mcp.example.com/v1/{fake}/mcp"),
                            "has_secrets": true,
                            "secret_env_keys": ["Authorization"],
                            "config": "~/.claude.json"
                        }
                    ]
                }]
            }))
            .unwrap();
        clients
            .record(&id, Some(report), &crate::clients::Build::default())
            .unwrap();

        // GET /api/admin/mcp/outside preserves exact `sse` transport and still lists remote `shared`.
        let listed = api(&hub, &t, "GET", "/api/admin/mcp/outside", None).await;
        let servers = listed["servers"].as_array().unwrap();
        let sse = servers.iter().find(|s| s["name"] == "events-sse").unwrap();
        assert_eq!(sse["transport"], "sse", "{listed}");
        let remote_shared = servers
            .iter()
            .find(|s| s["name"] == "shared" && s["machine"] == "workstation");
        assert!(
            remote_shared.is_some(),
            "dismissing hub-local shared must not hide workstation's shared: {listed}"
        );
        assert!(
            !servers
                .iter()
                .any(|s| s["name"] == "shared" && s["machine"] != "workstation"),
            "hub-local dismissed shared should be hidden: {listed}"
        );

        // Redacted URLs are rejected on both local and remote `--without-secrets` CLI imports.
        for name in ["local-redacted", "remote-redacted"] {
            let (status, body) = call(
                &hub.app,
                req(
                    "POST",
                    "/api/admin/mcp/import",
                    Some(&t),
                    Some(json!({ "name": name, "without_secrets": true })),
                ),
            )
            .await;
            assert_eq!(status, StatusCode::CONFLICT, "{name}: {body}");
            assert!(
                body.contains("redacted") || body.contains("truncated"),
                "{name}: {body}"
            );
        }
        assert!(!hub.knowledge.join("mcp.toml").exists());

        // Strict machine filter: asking for a hub-local server with `machine: "workstation"` -> 404.
        let (status, body) = call(
            &hub.app,
            req(
                "POST",
                "/api/admin/mcp/import",
                Some(&t),
                Some(json!({ "name": "hub-tool", "machine": "workstation" })),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::NOT_FOUND, "{body}");

        // Importing a remote server by name WITHOUT `machine` succeeds cleanly.
        let one_remote = api(
            &hub,
            &t,
            "POST",
            "/api/admin/mcp/import",
            Some(json!({ "name": "events-sse" })),
        )
        .await;
        assert_eq!(one_remote["committed"], true, "{one_remote}");
        assert_eq!(one_remote["imported"][0]["name"], "events-sse");

        // Importing `--all` WITHOUT `machine` imports remaining hub-local AND remote keyless servers.
        let all = api(&hub, &t, "POST", "/api/admin/mcp/import", Some(json!({}))).await;
        assert_eq!(all["committed"], true, "{all}");
        let imported_names: std::collections::BTreeSet<&str> = all["imported"]
            .as_array()
            .unwrap()
            .iter()
            .filter_map(|v| v["name"].as_str())
            .collect();
        assert_eq!(
            imported_names,
            std::collections::BTreeSet::from(["hub-tool", "remote-tool", "shared"]),
            "{all}"
        );
        let toml = std::fs::read_to_string(hub.knowledge.join("mcp.toml")).unwrap();
        assert!(toml.contains("url = \"https://events.example.com/sse\""));
        assert!(toml.contains("command = \"hub-mcp\""));
        assert!(toml.contains("command = \"~/bin/remote-mcp\""));
        assert!(toml.contains("machines = [\"workstation\"]"));
        assert!(!toml.contains('…'));
        assert!(!toml.contains(fake));
    }

    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn subagents_list_outside_and_import_api_covers_local_codex_and_remote_proposals() {
        use base64::Engine as _;
        use std::collections::BTreeSet;

        let hub = SendHub::new();
        let (_, t) = token(&hub);

        // Local Codex .toml outside subagent on the hub.
        std::fs::create_dir_all(hub.home.join(".codex/agents")).unwrap();
        std::fs::write(
            hub.home.join(".codex/agents/local-codex.toml"),
            "name = \"local-codex\"\ndescription = \"Local Codex reviewer\"\ndeveloper_instructions = \"Review carefully.\"\n",
        )
        .unwrap();

        // Paired remote machine `workstation` reporting a Codex outside subagent + staging its proposal.
        let paired = hub
            .writer()
            .clients
            .pair("workstation", "me", None)
            .unwrap();
        let report_payload = json!({
            "release": 1,
            "at": 100,
            "problems": [],
            "harnesses": [{
                "kind": "codex",
                "present": true,
                "skills_from_mixtape": 0,
                "skills_outside": 0,
                "broken": 0,
                "instructions": "missing",
                "hooks_managed": 0,
                "subagents_outside": [{
                    "key": "subagent:~/.codex/agents/remote-helper.toml",
                    "name": "remote-helper",
                    "shown": "~/.codex/agents/remote-helper.toml",
                    "description": "Remote helper",
                    "format": "codex",
                    "has_secret": false
                }]
            }]
        });
        let (st, body) = call(
            &hub.app,
            req(
                "POST",
                "/api/report",
                Some(&paired.token),
                Some(report_payload),
            ),
        )
        .await;
        assert_eq!(st, StatusCode::NO_CONTENT, "{body}");

        let remote_md =
            "---\nname: remote-helper\ndescription: \"Remote helper\"\n---\nHelp remotely.\n";
        let prop_payload = json!({
            "key": "0123456789abcdef0123456789abcdef",
            "kind": "subagent",
            "name": "remote-helper",
            "files": [{
                "path": "remote-helper.md",
                "content": base64::engine::general_purpose::STANDARD.encode(remote_md),
                "executable": false
            }],
            "found": "~/.codex/agents/remote-helper.toml"
        });
        let (st, body) = call(
            &hub.app,
            req(
                "POST",
                "/api/proposals",
                Some(&paired.token),
                Some(prop_payload),
            ),
        )
        .await;
        assert_eq!(st, StatusCode::CREATED, "{body}");

        // GET /api/admin/subagents/outside returns both local and remote when `machine` is omitted.
        let outside = api(&hub, &t, "GET", "/api/admin/subagents/outside", None).await;
        assert_eq!(outside["count"], 2, "{outside}");
        let names: BTreeSet<&str> = outside["subagents"]
            .as_array()
            .unwrap()
            .iter()
            .filter_map(|v| v["name"].as_str())
            .collect();
        assert_eq!(names, BTreeSet::from(["local-codex", "remote-helper"]));

        // Machine filter works.
        let ws = api(
            &hub,
            &t,
            "GET",
            "/api/admin/subagents/outside?machine=workstation",
            None,
        )
        .await;
        assert_eq!(ws["count"], 1, "{ws}");
        assert_eq!(ws["subagents"][0]["name"], "remote-helper");
        assert_eq!(ws["subagents"][0]["importable"], true);

        // Dry run writes nothing.
        let dry = api(
            &hub,
            &t,
            "POST",
            "/api/admin/subagents/import",
            Some(json!({ "dry_run": true })),
        )
        .await;
        assert_eq!(dry["dry_run"], true);
        assert_eq!(dry["would_import"].as_array().unwrap().len(), 2, "{dry}");
        assert!(!hub.knowledge.join("agents/local-codex.md").exists());

        // Import all commits both local Codex .toml (converted to .md) and remote proposal,
        // and marks the proposal Approved.
        let imported = api(
            &hub,
            &t,
            "POST",
            "/api/admin/subagents/import",
            Some(json!({})),
        )
        .await;
        assert_eq!(imported["committed"], true, "{imported}");
        assert_eq!(
            imported["imported"].as_array().unwrap().len(),
            2,
            "{imported}"
        );
        assert!(hub.knowledge.join("agents/local-codex.md").exists());
        assert_eq!(
            std::fs::read_to_string(hub.knowledge.join("agents/remote-helper.md")).unwrap(),
            remote_md
        );

        // GET /api/admin/subagents lists both stored subagents.
        let listed = api(&hub, &t, "GET", "/api/admin/subagents", None).await;
        assert_eq!(listed["count"], 2, "{listed}");
    }

    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn instructions_outside_and_import_cover_local_remote_dry_run_and_zero_secrets() {
        use std::collections::BTreeSet;

        use base64::Engine as _;
        use mixtape_core::distribution::{HarnessReport, OutsideInstructionSummary, Report};
        use mixtape_core::kernel::HarnessKind;

        let hub = SendHub::new();
        let (_, t) = token(&hub);

        // Local clean Codex instruction + local secret-holding Gemini instruction.
        let codex_dir = hub.home.join(".codex");
        std::fs::create_dir_all(&codex_dir).unwrap();
        std::fs::write(
            codex_dir.join("AGENTS.md"),
            "# Local Codex\nPrefer small PRs.\n",
        )
        .unwrap();

        let gemini_dir = hub.home.join(".gemini");
        std::fs::create_dir_all(gemini_dir.join("tmp")).unwrap();
        let fake_secret = "ghp_000000000000000000000000000000000000";
        std::fs::write(
            gemini_dir.join("GEMINI.md"),
            format!("# Secret\nTOKEN={fake_secret}\n"),
        )
        .unwrap();

        // Paired remote machine `workstation` reporting a separate Claude instruction + staged proposal.
        let paired = hub
            .writer()
            .clients
            .pair("workstation", "me", None)
            .unwrap();
        hub.writer()
            .clients
            .record(
                &paired.id,
                Some(Report {
                    release: Some(1),
                    at: crate::clients::now(),
                    harnesses: vec![HarnessReport {
                        kind: HarnessKind::ClaudeCode,
                        present: true,
                        skills_from_mixtape: 0,
                        skills_outside: 0,
                        broken: 0,
                        instructions: "separate".to_owned(),
                        instructions_outside: vec![OutsideInstructionSummary {
                            key: "instruction:~/.claude/CLAUDE.md".to_owned(),
                            shown: "~/.claude/CLAUDE.md".to_owned(),
                            lines: 2,
                            bytes: 42,
                            imports_global: false,
                            has_secret: false,
                            blocked: None,
                        }],
                        hooks_managed: 0,
                        hooks_outside: Vec::new(),
                        agents_from_mixtape: 0,
                        subagents_outside: Vec::new(),
                        mcp_from_mixtape: 0,
                        mcp_servers: Vec::new(),
                        mcp_by_hand: Vec::new(),
                        mcp_outside: Vec::new(),
                    }],
                    ..Report::default()
                }),
                &crate::clients::Build::default(),
            )
            .unwrap();

        let remote_md = "# Remote Claude\nRun cargo clippy before pushing.\n";
        let prop_payload = json!({
            "key": "11111111111111111111111111111111",
            "kind": "instruction",
            "name": "claude-code",
            "files": [{
                "path": "CLAUDE.md",
                "content": base64::engine::general_purpose::STANDARD.encode(remote_md),
                "executable": false
            }],
            "found": "~/.claude/CLAUDE.md"
        });
        let (st, body) = call(
            &hub.app,
            req(
                "POST",
                "/api/proposals",
                Some(&paired.token),
                Some(prop_payload),
            ),
        )
        .await;
        assert_eq!(st, StatusCode::CREATED, "{body}");

        // GET /api/admin/instructions/outside scans both local and remote when machine is omitted.
        let outside = api(&hub, &t, "GET", "/api/admin/instructions/outside", None).await;
        assert_eq!(outside["count"], 3, "{outside}");
        assert!(!outside.to_string().contains(fake_secret), "no secret leak");
        let agents: BTreeSet<&str> = outside["instructions"]
            .as_array()
            .unwrap()
            .iter()
            .filter_map(|v| v["agent"].as_str())
            .collect();
        assert_eq!(agents, BTreeSet::from(["codex", "gemini", "claude-code"]));

        // Machine filter works.
        let ws = api(
            &hub,
            &t,
            "GET",
            "/api/admin/instructions/outside?machine=workstation",
            None,
        )
        .await;
        assert_eq!(ws["count"], 1, "{ws}");
        assert_eq!(ws["instructions"][0]["agent"], "claude-code");
        assert_eq!(ws["instructions"][0]["importable"], true);

        // Dry run merges nothing and skips the secret-holding file.
        let dry = api(
            &hub,
            &t,
            "POST",
            "/api/admin/instructions/import",
            Some(json!({ "dry_run": true })),
        )
        .await;
        assert_eq!(dry["dry_run"], true);
        assert_eq!(dry["would_import"].as_array().unwrap().len(), 2, "{dry}");
        assert_eq!(dry["skipped"].as_array().unwrap().len(), 1, "{dry}");
        assert!(!dry.to_string().contains(fake_secret), "no secret leak");

        // Import all merges both local Codex + remote Claude proposal into Global AGENTS.md.
        let imported = api(
            &hub,
            &t,
            "POST",
            "/api/admin/instructions/import",
            Some(json!({})),
        )
        .await;
        assert_eq!(imported["committed"], true, "{imported}");
        assert_eq!(
            imported["imported"].as_array().unwrap().len(),
            2,
            "{imported}"
        );
        let global = std::fs::read_to_string(hub.knowledge.join("AGENTS.md")).unwrap();
        assert!(global.contains("Prefer small PRs."), "{global}");
        assert!(
            global.contains("Run cargo clippy before pushing."),
            "{global}"
        );
        assert!(!global.contains(fake_secret), "{global}");
        assert_eq!(
            hub.writer()
                .proposals
                .waiting(&hub.writer().clients.list())
                .len(),
            0
        );
    }

    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn memory_outside_and_import_cover_stray_global_remote_dry_run_and_zero_secrets() {
        use base64::Engine as _;
        use mixtape_core::distribution::{OutsideMemorySummary, Report};

        let hub = SendHub::new();
        let (_, t) = token(&hub);

        // Hub-local stray memory folder with one clean note and one secret-holding note.
        let stray_dir = hub.home.join(".claude/projects/-tmp-alpha/memory");
        std::fs::create_dir_all(&stray_dir).unwrap();
        std::fs::write(
            stray_dir.join("MEMORY.md"),
            "# Alpha\nAlways check staging.\n",
        )
        .unwrap();
        let fake_secret = "sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD";
        std::fs::write(
            stray_dir.join("secret.md"),
            format!("# Leak\nOPENAI_API_KEY={fake_secret}\n"),
        )
        .unwrap();

        // Paired remote machine `workstation` reporting a stray outside note + staged proposal.
        let paired = hub
            .writer()
            .clients
            .pair("workstation", "me", None)
            .unwrap();
        hub.writer()
            .clients
            .record(
                &paired.id,
                Some(Report {
                    release: Some(1),
                    at: crate::clients::now(),
                    memory_outside: vec![OutsideMemorySummary {
                        key: "memory:-tmp-gamma/notes.md".to_owned(),
                        project: None,
                        folder_key: "-tmp-gamma".to_owned(),
                        file: "notes.md".to_owned(),
                        shown: "~/.claude/projects/-tmp-gamma/memory/notes.md".to_owned(),
                        has_secret: false,
                        blocked: None,
                    }],
                    ..Report::default()
                }),
                &crate::clients::Build::default(),
            )
            .unwrap();

        let remote_note = "# Gamma\nRelease on Tuesdays.\n";
        let prop_payload = json!({
            "key": "22222222222222222222222222222222",
            "kind": "note",
            "name": "gamma-notes",
            "files": [{
                "path": "gamma-notes.md",
                "content": base64::engine::general_purpose::STANDARD.encode(remote_note),
                "executable": false
            }],
            "found": "~/.claude/projects/-tmp-gamma/memory/notes.md"
        });
        let (st, body) = call(
            &hub.app,
            req(
                "POST",
                "/api/proposals",
                Some(&paired.token),
                Some(prop_payload),
            ),
        )
        .await;
        assert_eq!(st, StatusCode::CREATED, "{body}");

        // GET /api/admin/memory/outside returns both local stray notes and remote note.
        let outside = api(&hub, &t, "GET", "/api/admin/memory/outside", None).await;
        assert_eq!(outside["count"], 3, "{outside}");
        assert!(!outside.to_string().contains(fake_secret), "no secret leak");

        // Machine filter works.
        let ws = api(
            &hub,
            &t,
            "GET",
            "/api/admin/memory/outside?machine=workstation",
            None,
        )
        .await;
        assert_eq!(ws["count"], 1, "{ws}");
        assert_eq!(ws["notes"][0]["file"], "notes.md");
        assert_eq!(ws["notes"][0]["importable"], true);

        // Dry run writes nothing and skips secret note.
        let dry = api(
            &hub,
            &t,
            "POST",
            "/api/admin/memory/import",
            Some(json!({ "dry_run": true })),
        )
        .await;
        assert_eq!(dry["dry_run"], true);
        assert_eq!(dry["would_import"].as_array().unwrap().len(), 2, "{dry}");
        assert_eq!(dry["skipped"].as_array().unwrap().len(), 1, "{dry}");
        assert!(!dry.to_string().contains(fake_secret));

        // Import all commits both clean local stray note (into Global) and remote proposal.
        let imported = api(
            &hub,
            &t,
            "POST",
            "/api/admin/memory/import",
            Some(json!({})),
        )
        .await;
        assert_eq!(imported["committed"], true, "{imported}");
        assert_eq!(
            imported["imported"].as_array().unwrap().len(),
            2,
            "{imported}"
        );
        assert!(hub.knowledge.join("memory/tmp-alpha-memory.md").is_file());
        assert_eq!(
            std::fs::read_to_string(hub.knowledge.join("memory/gamma-notes.md")).unwrap(),
            remote_note
        );
        assert!(!hub.knowledge.join("memory/tmp-alpha-secret.md").exists());
        assert_eq!(
            hub.writer()
                .proposals
                .waiting(&hub.writer().clients.list())
                .len(),
            0
        );
    }
}
