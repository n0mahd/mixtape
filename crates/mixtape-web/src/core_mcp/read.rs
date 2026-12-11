//! Read tools for the built-in Mixtape MCP server.

use std::path::PathBuf;

use mixtape_core::catalog::SkillHome;
use mixtape_core::catalog::mcp::{BUILTIN_SERVER, HarnessFilter};
use mixtape_core::catalog::mcp_gateway::GatewayKind;
use mixtape_core::kernel::{Scope, Slug};
use mixtape_fs::library::Saved;
use mixtape_fs::skill_files::{self, SKILL_MD};
use serde::Deserialize;
use serde_json::{Value, json};

use crate::AppState;
use crate::distribute::Waiting;
use crate::views;

use super::ToolOutcome;

fn filter_json(filter: Option<&HarnessFilter>) -> Value {
    match filter {
        None => Value::Null,
        Some(HarnessFilter::Only(set)) => {
            json!({ "only": set.iter().map(|k| k.id()).collect::<Vec<_>>() })
        }
        Some(HarnessFilter::Except(set)) => {
            json!({ "except": set.iter().map(|k| k.id()).collect::<Vec<_>>() })
        }
    }
}

fn scope_label(scope: &Scope) -> String {
    match scope {
        Scope::Global => "global".to_owned(),
        Scope::Project(p) => p.to_string(),
    }
}

pub(crate) fn parse_skill_home(s: &AppState, raw: &str) -> Result<SkillHome, String> {
    let raw = raw.trim();
    if raw.is_empty() || raw.eq_ignore_ascii_case("private") || raw.eq_ignore_ascii_case("global") {
        return Ok(SkillHome::Private);
    }
    if raw.eq_ignore_ascii_case("public") {
        return Ok(SkillHome::Public);
    }
    let slug = Slug::new(raw).map_err(|_| {
        format!("Unknown scope {raw:?}. Use \"private\", \"public\", or a registered project name.")
    })?;
    if s.sources.projects.iter().any(|p| p.name == slug) {
        Ok(SkillHome::Project(slug))
    } else {
        Err(format!("Project {raw:?} is not registered on this hub."))
    }
}

fn hub_url(s: &AppState) -> String {
    s.writer
        .as_ref()
        .map_or_else(String::new, |w| w.origin().to_owned())
}

fn review_summary(s: &AppState, snap: &views::Snapshot) -> Value {
    let paired = s.paired_machines();
    let this_machine = s.this_machine();
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    let pending = crate::proposal_review::pending_notes(s);
    let overview = views::overview(
        snap,
        &paired,
        &this_machine,
        false,
        &s.hub,
        &clients,
        &crate::proposal_review::returning(s),
        &pending,
    );
    let outside_skills = snap
        .outside
        .skills
        .iter()
        .filter(|i| crate::import::actionable(i))
        .count();
    let outside_hooks = snap.outside.hooks.iter().filter(|h| !h.kept).count();
    let outside_notes = snap
        .outside
        .memory
        .iter()
        .flat_map(|p| {
            p.notes.iter().filter(|n| {
                !n.kept
                    && matches!(n.state, mixtape_fs::outside::NoteState::New)
                    && !pending.contains(p.project.as_str(), &n.file, &p.shown)
            })
        })
        .count();
    let total = overview.problems.len() + overview.repairs.len() + overview.notices.len();
    json!({
        "total": total,
        "problems": overview.problems.len(),
        "hook_repairs": overview.repairs.len(),
        "notices": overview.notices.len(),
        "outside_skills": outside_skills,
        "outside_hooks": outside_hooks,
        "outside_notes": outside_notes,
    })
}

pub(crate) async fn mixtape_status(s: &AppState) -> ToolOutcome {
    let Ok(snap) = s.snapshot().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let waiting = crate::distribute::waiting(s).await;
    let can_send = waiting.as_ref().is_some_and(Waiting::sendable);
    let waiting_msg = waiting.as_ref().and_then(Waiting::text);
    let (unsent_status, unsent_count) = match &waiting {
        None | Some(Waiting::Empty) => ("empty", 0),
        Some(Waiting::NoUpstream) => ("no_upstream", 0),
        Some(Waiting::NeverSent) => ("never_sent", 0),
        Some(Waiting::Changes(0)) => ("up_to_date", 0),
        Some(Waiting::Changes(n)) => ("changes", *n),
    };

    let c = &snap.catalog;
    let private_skills = c
        .skills
        .iter()
        .filter(|sk| sk.home == SkillHome::Private)
        .count();
    let public_skills = c
        .skills
        .iter()
        .filter(|sk| sk.home == SkillHome::Public)
        .count();
    let project_skills = c
        .skills
        .iter()
        .filter(|sk| matches!(sk.home, SkillHome::Project(_)))
        .count();
    let store_memory = c.memory.iter().filter(|m| m.in_store()).count();
    let paired_count = s.writer.as_ref().map_or(0, |w| w.clients.list().len());
    let latest_update = s
        .writer
        .as_ref()
        .and_then(|w| w.releases.numbers().last().copied());
    let pending_review = review_summary(s, &snap);
    let artifacts_enabled = crate::artifacts::active(s).is_some();
    let subagents_enabled = crate::subagent_pages::enabled(s);
    let subagents_count = if subagents_enabled {
        let root = s.sources.knowledge.clone();
        tokio::task::spawn_blocking(move || mixtape_fs::subagents::list(&root).len())
            .await
            .unwrap_or(0)
    } else {
        0
    };

    let origin = hub_url(s);
    let next_step = if can_send && !origin.is_empty() {
        super::Reach::of(s)
            .waiting(&origin)
            .map(|why| format!("Unsent changes are waiting on the hub. {why}"))
    } else {
        None
    };

    ToolOutcome::ok(json!({
        "hub_name": &*s.hub,
        "hub_url": origin,
        "latest_update": latest_update,
        "artifacts_enabled": artifacts_enabled,
        "subagents_enabled": subagents_enabled,
        "counts": {
            "skills": {
                "total": c.skills.len(),
                "private": private_skills,
                "public": public_skills,
                "project": project_skills,
            },
            "instructions": c.instructions.len(),
            "memory": store_memory,
            "hooks": c.hooks.len(),
            "subagents": subagents_count,
            "mcp_servers": {
                "local": c.mcp_servers.len(),
                "gateway": c.mcp_gateway.len(),
                "builtin": 1,
                "total": c.mcp_servers.len() + c.mcp_gateway.len() + 1,
            },
            "paired_machines": paired_count,
            "unsent_changes": {
                "status": unsent_status,
                "count": unsent_count,
                "can_send": can_send,
                "message": waiting_msg,
            },
            "pending_review_items": pending_review,
        },
        "next_step": next_step,
    }))
}

#[derive(Deserialize, Default)]
struct ScopeFilterArgs {
    #[serde(default)]
    scope: Option<String>,
}

pub(crate) async fn list_skills(s: &AppState, args: Value) -> ToolOutcome {
    let args: ScopeFilterArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(catalog) = s.catalog().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let filter = args.scope.as_deref().map_or("all", str::trim);
    let skills: Vec<Value> = catalog
        .skills
        .iter()
        .filter(|sk| match filter {
            "" | "all" => true,
            "global" => sk.home.scope() == Scope::Global,
            "private" => sk.home == SkillHome::Private,
            "public" => sk.home == SkillHome::Public,
            other => matches!(&sk.home, SkillHome::Project(p) if p.as_str() == other),
        })
        .map(|sk| {
            let p = catalog.placements.of(&sk.home, &sk.name);
            json!({
                "name": sk.name.as_str(),
                "scope": sk.home.key(),
                "is_global": sk.home.scope() == Scope::Global,
                "description": sk.description,
                "path": sk.path,
                "files": sk.files,
                "executables": sk.executables,
                "requires": sk.requires,
                "placement": {
                    "agents_off": p.off.iter().map(|k| k.id()).collect::<Vec<_>>(),
                    "only_projects": p.only_projects.as_ref().map(|set| {
                        set.iter().map(Slug::as_str).collect::<Vec<_>>()
                    }),
                    "machines_off": p.machines_off.iter().collect::<Vec<_>>(),
                    "machines_on": p.machines_on.iter().collect::<Vec<_>>(),
                },
                "skipped": sk.skipped,
            })
        })
        .collect();
    ToolOutcome::ok(json!({ "count": skills.len(), "skills": skills }))
}

#[derive(Deserialize)]
struct ReadSkillArgs {
    name: String,
    #[serde(default)]
    scope: Option<String>,
    #[serde(default)]
    file: Option<String>,
}

pub(crate) async fn read_skill(s: &AppState, args: Value) -> ToolOutcome {
    let args: ReadSkillArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(slug) = Slug::new(args.name.trim()) else {
        return ToolOutcome::err("invalid input", "Skill name must be a valid slug.");
    };
    let home = match parse_skill_home(s, args.scope.as_deref().unwrap_or("private")) {
        Ok(h) => h,
        Err(msg) => return ToolOutcome::err("invalid input", msg),
    };
    let file = args
        .file
        .as_deref()
        .map(str::trim)
        .filter(|f| !f.is_empty())
        .unwrap_or(SKILL_MD)
        .to_owned();
    if let Err(e) = skill_files::check_path(&file) {
        return ToolOutcome::err("invalid input", format!("{e}."));
    }
    let Ok(catalog) = s.catalog().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let Some(skill) = catalog
        .skills
        .iter()
        .find(|sk| sk.home == home && sk.name == slug)
    else {
        let others: Vec<&str> = catalog
            .skills
            .iter()
            .filter(|sk| sk.name == slug)
            .map(|sk| sk.home.key())
            .collect();
        let hint = if others.is_empty() {
            String::new()
        } else {
            format!(" Found in scope(s): {}.", others.join(", "))
        };
        return ToolOutcome::err(
            "not found",
            format!(
                "Skill {slug} was not found in scope {}.{}",
                home.key(),
                hint
            ),
        );
    };
    let Some((root, folder)) = mixtape_fs::skill_folder::locate(&s.sources, &home, slug.as_str())
    else {
        return ToolOutcome::err("not found", format!("Skill {slug} folder is missing."));
    };
    let files_list = skill.files.clone();
    let file_clone = file.clone();
    let opened =
        tokio::task::spawn_blocking(move || skill_files::read_text(&root, &folder, &file_clone))
            .await;
    match opened {
        Ok(Ok(o)) => ToolOutcome::ok(json!({
            "name": slug.as_str(),
            "scope": home.key(),
            "file": file,
            "executable": o.executable,
            "content": o.text,
            "files": files_list,
        })),
        Ok(Err(e)) => ToolOutcome::err("read error", format!("{e}.")),
        Err(_) => ToolOutcome::err("internal error", "Reading the skill stopped unexpectedly."),
    }
}

pub(crate) async fn list_hooks(s: &AppState, args: Value) -> ToolOutcome {
    let args: ScopeFilterArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(catalog) = s.catalog().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let filter = args.scope.as_deref().map_or("all", str::trim);
    let hooks: Vec<Value> = catalog
        .hooks
        .iter()
        .filter(|h| match filter {
            "" | "all" => true,
            "global" => h.scope == Scope::Global,
            other => matches!(&h.scope, Scope::Project(p) if p.as_str() == other),
        })
        .map(|h| {
            json!({
                "name": h.name.as_str(),
                "scope": scope_label(&h.scope),
                "description": h.manifest.description,
                "event": h.manifest.event.id(),
                "matcher": h.manifest.matcher,
                "run": h.manifest.run,
                "timeout": h.manifest.timeout,
                "harnesses": h.manifest.harnesses.as_ref().map(|v| {
                    v.iter().map(|k| k.id()).collect::<Vec<_>>()
                }),
                "machines": h.manifest.machines,
                "enabled": h.manifest.enabled,
                "script_present": h.script_present,
                "path": h.path,
            })
        })
        .collect();
    ToolOutcome::ok(json!({ "count": hooks.len(), "hooks": hooks }))
}

#[derive(Deserialize)]
struct ReadHookArgs {
    name: String,
    #[serde(default)]
    scope: Option<String>,
}

fn hook_location(s: &AppState, scope: &Scope, name: &Slug) -> Option<(PathBuf, String)> {
    match scope {
        Scope::Global => Some((s.sources.knowledge.clone(), format!("hooks/{name}"))),
        Scope::Project(p) => s
            .sources
            .projects
            .iter()
            .find(|x| &x.name == p)
            .map(|x| (x.root.clone(), format!(".agents/hooks/{name}"))),
    }
}

pub(crate) async fn read_hook(s: &AppState, args: Value) -> ToolOutcome {
    let args: ReadHookArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(slug) = Slug::new(args.name.trim()) else {
        return ToolOutcome::err("invalid input", "Hook name must be a valid slug.");
    };
    let scope_raw = args.scope.as_deref().map_or("global", str::trim);
    let scope = if scope_raw.is_empty() || scope_raw.eq_ignore_ascii_case("global") {
        Scope::Global
    } else {
        let Ok(p) = Slug::new(scope_raw) else {
            return ToolOutcome::err(
                "invalid input",
                "Hook scope must be \"global\" or a project slug.",
            );
        };
        if !s.sources.projects.iter().any(|x| x.name == p) {
            return ToolOutcome::err(
                "not found",
                format!("Project {scope_raw:?} is not registered on this hub."),
            );
        }
        Scope::Project(p)
    };
    let Ok(catalog) = s.catalog().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let Some(hook_def) = catalog
        .hooks
        .iter()
        .find(|h| h.scope == scope && h.name == slug)
    else {
        return ToolOutcome::err(
            "not found",
            format!(
                "Hook {slug} was not found in scope {}.",
                scope_label(&scope)
            ),
        );
    };
    let Some((root, rel)) = hook_location(s, &scope, &slug) else {
        return ToolOutcome::err("not found", "Hook folder is missing.");
    };
    let run_name = hook_def.manifest.run.clone();
    let display_path = hook_def.path.clone();
    let loaded =
        tokio::task::spawn_blocking(move || mixtape_fs::library::save_path(&root, &rel)).await;
    match loaded {
        Ok(Ok(Saved::Folder(tree))) => {
            let mut hook_toml = None;
            let mut run_sh = None;
            let mut files = Vec::new();
            for f in tree.files {
                if f.rel
                    .components()
                    .any(|c| c.as_os_str().to_string_lossy().starts_with('.'))
                {
                    continue;
                }
                let rel_str = f.rel.to_string_lossy().replace('\\', "/");
                let text = String::from_utf8(f.bytes).ok();
                if rel_str == "hook.toml" {
                    hook_toml = text;
                } else if rel_str == run_name {
                    run_sh = text;
                } else {
                    files.push(json!({
                        "path": rel_str,
                        "executable": f.executable,
                        "content": text,
                    }));
                }
            }
            ToolOutcome::ok(json!({
                "name": slug.as_str(),
                "scope": scope_label(&scope),
                "enabled": hook_def.manifest.enabled,
                "path": display_path,
                "run": run_name,
                "hook_toml": hook_toml,
                "run_sh": run_sh,
                "files": files,
            }))
        }
        Ok(Ok(_)) => ToolOutcome::err("not found", format!("Hook {slug} folder is missing.")),
        Ok(Err(e)) => ToolOutcome::err("read error", format!("Couldn't read hook safely: {e}.")),
        Err(_) => ToolOutcome::err("internal error", "Reading the hook stopped unexpectedly."),
    }
}

pub(crate) async fn list_instructions(s: &AppState, args: Value) -> ToolOutcome {
    let args: ScopeFilterArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(catalog) = s.catalog().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let filter = args.scope.as_deref().map_or("all", str::trim);
    let instructions: Vec<Value> = catalog
        .instructions
        .iter()
        .filter(|inst| match filter {
            "" | "all" => true,
            "global" => inst.scope == Scope::Global,
            other => matches!(&inst.scope, Scope::Project(p) if p.as_str() == other),
        })
        .map(|inst| {
            json!({
                "scope": scope_label(&inst.scope),
                "file": inst.file_name,
                "path": inst.path,
                "bytes": inst.body.raw().as_str().len(),
            })
        })
        .collect();
    ToolOutcome::ok(json!({ "count": instructions.len(), "instructions": instructions }))
}

#[derive(Deserialize)]
struct ReadInstructionArgs {
    #[serde(default)]
    scope: Option<String>,
    #[serde(default)]
    file: Option<String>,
}

pub(crate) async fn read_instruction(s: &AppState, args: Value) -> ToolOutcome {
    let args: ReadInstructionArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let scope_raw = args.scope.as_deref().map_or("global", str::trim);
    let file = args
        .file
        .as_deref()
        .map(str::trim)
        .filter(|f| !f.is_empty())
        .unwrap_or("AGENTS.md");
    let scope = if scope_raw.is_empty() || scope_raw.eq_ignore_ascii_case("global") {
        if file != "AGENTS.md" {
            return ToolOutcome::err("invalid input", "Global instructions only use AGENTS.md.");
        }
        Scope::Global
    } else {
        let Ok(slug) = Slug::new(scope_raw) else {
            return ToolOutcome::err(
                "invalid input",
                "Scope must be \"global\" or a project slug.",
            );
        };
        if !matches!(file, "AGENTS.md" | "CLAUDE.md") {
            return ToolOutcome::err(
                "invalid input",
                "Project instruction file must be AGENTS.md or CLAUDE.md.",
            );
        }
        Scope::Project(slug)
    };
    let Ok(catalog) = s.catalog().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let Some(inst) = catalog
        .instructions
        .iter()
        .find(|i| i.scope == scope && i.file_name == file)
    else {
        return ToolOutcome::err(
            "not found",
            format!(
                "Instruction file {file} was not found in scope {}.",
                scope_label(&scope)
            ),
        );
    };
    ToolOutcome::ok(json!({
        "scope": scope_label(&inst.scope),
        "file": inst.file_name,
        "path": inst.path,
        "content": inst.body.raw().as_str(),
    }))
}

#[derive(Deserialize, Default)]
struct ListMemoryArgs {
    #[serde(default)]
    kind: Option<String>,
    #[serde(default)]
    host: Option<String>,
    #[serde(default)]
    query: Option<String>,
}

pub(crate) async fn list_memory(s: &AppState, args: Value) -> ToolOutcome {
    let args: ListMemoryArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(catalog) = s.catalog().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let kind_f = args.kind.as_deref().map_or("", str::trim);
    let host_f = args.host.as_deref().map_or("", str::trim);
    let query_f = args
        .query
        .as_deref()
        .map_or_default(|q| q.trim().to_ascii_lowercase());
    let notes: Vec<Value> = catalog
        .memory
        .iter()
        .filter(|m| m.in_store())
        .filter(|m| kind_f.is_empty() || m.kind.label().eq_ignore_ascii_case(kind_f))
        .filter(|m| host_f.is_empty() || m.host.eq_ignore_ascii_case(host_f))
        .filter(|m| {
            query_f.is_empty()
                || m.name.to_ascii_lowercase().contains(&query_f)
                || m.description.to_ascii_lowercase().contains(&query_f)
                || m.file.to_ascii_lowercase().contains(&query_f)
        })
        .map(|m| {
            json!({
                "name": m.name,
                "file": m.file,
                "description": m.description,
                "kind": m.kind.label(),
                "host": m.host,
                "path": m.path,
                "links": m.links,
            })
        })
        .collect();
    ToolOutcome::ok(json!({ "count": notes.len(), "memory": notes }))
}

#[derive(Deserialize)]
struct ReadMemoryArgs {
    name: String,
}

pub(crate) async fn read_memory(s: &AppState, args: Value) -> ToolOutcome {
    let args: ReadMemoryArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let needle = args.name.trim();
    if needle.is_empty() {
        return ToolOutcome::err("invalid input", "Memory note name is required.");
    }
    let Ok(catalog) = s.catalog().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let Some(page) = catalog
        .memory
        .iter()
        .find(|m| m.in_store() && (m.name == needle || (!m.file.is_empty() && m.file == needle)))
    else {
        return ToolOutcome::err(
            "not found",
            format!("Memory note {needle:?} was not found."),
        );
    };
    if page.file.is_empty() || !crate::memory_ops::validate_memory_rel(&page.file) {
        return ToolOutcome::err("invalid input", "That memory note path can't be read.");
    }
    let root = s.sources.knowledge.clone();
    let file = page.file.clone();
    let loaded =
        tokio::task::spawn_blocking(move || mixtape_fs::library::save_path(&root, &file)).await;
    let content = match loaded {
        Ok(Ok(Saved::File { bytes, .. })) => match String::from_utf8(bytes) {
            Ok(text) => text,
            Err(_) => return ToolOutcome::err("read error", "Memory note is not valid UTF-8."),
        },
        Ok(Ok(_)) => return ToolOutcome::err("not found", "Memory note is missing on disk."),
        Ok(Err(e)) => return ToolOutcome::err("read error", format!("Couldn't read note: {e}.")),
        Err(_) => {
            return ToolOutcome::err("internal error", "Reading the note stopped unexpectedly.");
        }
    };
    ToolOutcome::ok(json!({
        "name": page.name,
        "file": page.file,
        "description": page.description,
        "kind": page.kind.label(),
        "host": page.host,
        "path": page.path,
        "links": page.links,
        "content": content,
    }))
}

pub(crate) async fn list_mcp_servers(s: &AppState) -> ToolOutcome {
    let Ok(catalog) = s.catalog().await else {
        return ToolOutcome::err("snapshot failed", "Couldn't read the Mixtape store.");
    };
    let active = s.gateway.as_ref().map_or_default(|gw| gw.servers());
    let key_names: Vec<String> = s
        .gateway
        .as_ref()
        .and_then(|gw| gw.keystore().names().ok())
        .unwrap_or_default();
    let origin = hub_url(s);

    let local: Vec<Value> = catalog
        .mcp_servers
        .iter()
        .map(|sv| {
            json!({
                "name": sv.name.as_str(),
                "kind": "local",
                "command": sv.command,
                "args": sv.args,
                "env_keys": sv.env.keys().collect::<Vec<_>>(),
                "requires": sv.requires,
                "harnesses": filter_json(sv.harnesses.as_ref()),
                "description": sv.description,
            })
        })
        .collect();

    let gateway: Vec<Value> = catalog
        .mcp_gateway
        .iter()
        .map(|sv| {
            let (kind, target, auth) = match &sv.kind {
                GatewayKind::Hub { command, args, .. } => (
                    "hub",
                    json!({ "command": command, "args": args }),
                    Value::Null,
                ),
                GatewayKind::Remote { url, oauth, .. } => (
                    "remote",
                    json!({ "url": url }),
                    if oauth.is_some() {
                        Value::String("oauth2".to_owned())
                    } else {
                        Value::Null
                    },
                ),
            };
            json!({
                "name": sv.name.as_str(),
                "kind": kind,
                "auth": auth,
                "target": target,
                "key_names": sv.key_names(),
                "tools": sv.tools.as_ref().map(|t| t.iter().collect::<Vec<_>>()),
                "machines": sv.machines.as_ref().map(|m| m.iter().collect::<Vec<_>>()),
                "harnesses": filter_json(sv.harnesses.as_ref()),
                "description": sv.description,
                "active_in_signed_update": active.contains_key(sv.name.as_str()),
            })
        })
        .collect();

    let builtin = json!({
        "name": BUILTIN_SERVER,
        "kind": "builtin",
        "url": if origin.is_empty() {
            format!("/gateway/{BUILTIN_SERVER}")
        } else {
            format!("{origin}/gateway/{BUILTIN_SERVER}")
        },
        "description": "Built-in Mixtape hub MCP server",
    });

    ToolOutcome::ok(json!({
        "builtin": builtin,
        "local": local,
        "gateway": gateway,
        "keystore_key_names": key_names,
    }))
}

pub(crate) fn list_machines(s: &AppState) -> ToolOutcome {
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    let latest_update = s
        .writer
        .as_ref()
        .and_then(|w| w.releases.numbers().last().copied());
    let gw_records = s
        .gateway
        .as_ref()
        .map_or_else(Vec::new, |gw| gw.tokens.list());

    let paired: Vec<Value> = clients
        .iter()
        .map(|c| {
            let token_state = match gw_records.iter().find(|r| r.client == c.id) {
                None => "none",
                Some(r) if r.revoked.is_some() => "revoked",
                Some(r) if r.active() => "active",
                Some(_) => "inactive",
            };
            let report = c.report.as_ref().map(|r| {
                json!({
                    "release": r.release,
                    "up_to_date": latest_update.is_some() && r.release == latest_update,
                    "at": r.at,
                    "problems": r.problems,
                    "mcp_skipped": r.mcp_skipped,
                    "kept_edits_count": r.kept_edits.len(),
                    "harnesses": r.harnesses.iter().map(|h| json!({
                        "kind": h.kind.id(),
                        "present": h.present,
                        "skills_from_mixtape": h.skills_from_mixtape,
                        "hooks_managed": h.hooks_managed,
                        "agents_from_mixtape": h.agents_from_mixtape,
                        "mcp_servers": h.mcp_servers,
                        "mcp_by_hand": h.mcp_by_hand,
                    })).collect::<Vec<_>>(),
                })
            });
            json!({
                "id": c.id,
                "machine": c.machine,
                "user": c.user,
                "paired_at": c.paired,
                "last_seen": c.last_seen,
                "gateway_token": token_state,
                "last_report": report,
            })
        })
        .collect();

    ToolOutcome::ok(json!({
        "hub_name": &*s.hub,
        "latest_update": latest_update,
        "tracked_machines": s.known_machines(),
        "paired_clients": paired,
    }))
}

pub(crate) async fn list_subagents(s: &AppState) -> ToolOutcome {
    if !crate::subagent_pages::enabled(s) {
        return ToolOutcome::err(
            "subagents off",
            "Subagents is off on this hub; the owner can turn it on in Settings.",
        );
    }
    let root = s.sources.knowledge.clone();
    let Ok(list) = tokio::task::spawn_blocking(move || mixtape_fs::subagents::list(&root)).await
    else {
        return ToolOutcome::err("internal error", "Reading subagents stopped unexpectedly.");
    };
    let subagents: Vec<Value> = list
        .into_iter()
        .map(|d| {
            let (description, fields) = match d.header {
                Some(h) => (
                    h.description,
                    h.fields
                        .into_iter()
                        .map(|(k, v)| json!({ "key": k, "value": v }))
                        .collect::<Vec<_>>(),
                ),
                None => (String::new(), Vec::new()),
            };
            json!({
                "name": d.name,
                "file": d.file,
                "description": description,
                "fields": fields,
                "problem": d.problem,
            })
        })
        .collect();
    ToolOutcome::ok(json!({ "count": subagents.len(), "subagents": subagents }))
}

#[derive(Deserialize)]
struct ReadSubagentArgs {
    name: String,
}

pub(crate) async fn read_subagent(s: &AppState, args: Value) -> ToolOutcome {
    if !crate::subagent_pages::enabled(s) {
        return ToolOutcome::err(
            "subagents off",
            "Subagents is off on this hub; the owner can turn it on in Settings.",
        );
    }
    let args: ReadSubagentArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(slug) = Slug::new(args.name.trim()) else {
        return ToolOutcome::err("invalid input", "Subagent name must be a valid slug.");
    };
    let root = s.sources.knowledge.clone();
    let slug_for_read = slug.clone();
    let loaded =
        tokio::task::spawn_blocking(move || mixtape_fs::subagents::read(&root, &slug_for_read))
            .await;
    let content = match loaded {
        Ok(Ok(text)) => text,
        Ok(Err(why)) => {
            return ToolOutcome::err("not found", format!("Subagent {slug}: {why}."));
        }
        Err(_) => {
            return ToolOutcome::err(
                "internal error",
                "Reading the subagent stopped unexpectedly.",
            );
        }
    };
    let header = mixtape_fs::subagents::check(slug.as_str(), &content).ok();
    let (description, fields) = match header {
        Some(h) => (
            h.description,
            h.fields
                .into_iter()
                .map(|(k, v)| json!({ "key": k, "value": v }))
                .collect::<Vec<_>>(),
        ),
        None => (String::new(), Vec::new()),
    };
    ToolOutcome::ok(json!({
        "name": slug.as_str(),
        "file": mixtape_fs::subagents::rel(&slug),
        "description": description,
        "fields": fields,
        "content": content,
    }))
}
