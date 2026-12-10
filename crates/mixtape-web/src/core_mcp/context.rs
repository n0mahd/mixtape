//! Enriched MCP Chat Context on `/gateway/mixtape` and `/mcp`:
//! - Bounded `initialize` `instructions` combining Mixtape usage guidance, the owner's
//!   clean Global Instructions (`AGENTS.md`), and a compact index of enabled global skills
//!   and memory notes (capped at [`MAX_INSTRUCTIONS_BYTES`], never echoing secrets).
//! - MCP Prompts (`prompts/list`, `prompts/get`) exposing every enabled global skill.
//! - MCP Resources (`resources/list`, `resources/read`) exposing
//!   `mixtape://instructions/global`, `mixtape://skills/<name>`, and `mixtape://memory/<name>`.
//!
//! Every `prompts/*` and `resources/*` request is audit-logged to the gateway use log with
//! method and static verdict reason only — never URI, prompt name, arguments, or content.

use std::collections::BTreeMap;

use mixtape_core::catalog::secret::secret_lines;
use mixtape_core::catalog::{Catalog, Skill, SkillHome};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_fs::library::Saved;
use mixtape_fs::skill_files::{self, SKILL_MD};
use mixtape_gateway::{Gateway, rpc};
use serde_json::{Value, json};

use crate::AppState;

use super::note;

/// Maximum UTF-8 byte length of the `initialize` `instructions` field (12 KiB).
pub(crate) const MAX_INSTRUCTIONS_BYTES: usize = 12 * 1024;

/// Maximum UTF-8 byte budget reserved for the owner's Global Instructions section inside
/// `initialize` `instructions` so the skill and memory indexes always have room.
const MAX_GLOBAL_INSTRUCTIONS_BYTES: usize = 7 * 1024;

/// MCP JSON-RPC error code for a missing resource (`resources/read`).
pub(crate) const RESOURCE_NOT_FOUND: i64 = -32002;

const BASE_GUIDANCE: &str = "Built-in Mixtape hub MCP server. Use `read_skill` (or MCP prompts / `mixtape://skills/<name>`) to load skills, `read_instruction` (or `mixtape://instructions/global`) for instructions, and `read_memory` / `upsert_memory` (or `mixtape://memory/<name>`) for persistent memory notes. Write tools commit to git on the hub with Mixtape-Change: mcp; while background sync is on, changes reach paired machines automatically.";

const READ_ONLY_GUIDANCE: &str = "Built-in Mixtape hub MCP server (read-only access via `mixtape:read`). Use `read_skill` (or MCP prompts / `mixtape://skills/<name>`) to load skills, `read_instruction` (or `mixtape://instructions/global`) for instructions, and `read_memory` (or `mixtape://memory/<name>`) for persistent memory notes. Write tools are disabled for this connection.";

/// Enabled global skills in deterministic slug order (Private takes precedence over Public
/// when both share a name). Excludes skipped skills, project-restricted skills
/// (`only_projects`), and skills disabled for every agent.
fn enabled_global_skills(catalog: &Catalog) -> Vec<&Skill> {
    let mut by_name: BTreeMap<&str, &Skill> = BTreeMap::new();
    for sk in &catalog.skills {
        if sk.home.scope() != Scope::Global || sk.skipped.is_some() {
            continue;
        }
        let placement = catalog.placements.of(&sk.home, &sk.name);
        if !placement.global() || !HarnessKind::agents().any(|a| placement.wants(a)) {
            continue;
        }
        let name = sk.name.as_str();
        match by_name.get(name) {
            // Private wins over Public if both exist.
            Some(existing) if existing.home == SkillHome::Private => {}
            _ => {
                by_name.insert(name, sk);
            }
        }
    }
    by_name.into_values().collect()
}

/// Validates a memory resource segment (`mixtape://memory/<name>`): single safe segment,
/// no path separators, traversal, query/fragment, percent-encoding, whitespace, or controls.
fn valid_memory_name(name: &str) -> bool {
    !name.is_empty()
        && name.len() <= 128
        && !name.starts_with('.')
        && !name.contains("..")
        && !name.bytes().any(|b| {
            matches!(b, b'/' | b'\\' | b'?' | b'#' | b'%')
                || b.is_ascii_control()
                || b.is_ascii_whitespace()
        })
}

/// Truncates `text` to at most `max_bytes` on a UTF-8 char boundary, appending `suffix`
/// when truncated so the result never exceeds `max_bytes`.
fn truncate_utf8(text: &str, max_bytes: usize, suffix: &str) -> String {
    if text.len() <= max_bytes {
        return text.to_owned();
    }
    let keep = max_bytes.saturating_sub(suffix.len());
    let mut end = keep.min(text.len());
    while end > 0 && !text.is_char_boundary(end) {
        end -= 1;
    }
    let mut out = String::with_capacity(end + suffix.len());
    out.push_str(&text[..end]);
    out.push_str(suffix);
    out
}

/// Cleans a single-line index description and suppresses it if it looks like a secret.
fn clean_index_desc(desc: &str) -> Option<String> {
    let single = desc.split_whitespace().collect::<Vec<_>>().join(" ");
    if single.is_empty() || !secret_lines(&single).is_empty() {
        return None;
    }
    Some(truncate_utf8(&single, 160, "…"))
}

/// Builds the bounded `initialize` `instructions` string from the current catalog,
/// tailored to whether this connection may call write tools (`can_write`).
pub(crate) async fn instructions(s: &AppState, can_write: bool) -> String {
    let base = if can_write {
        BASE_GUIDANCE
    } else {
        READ_ONLY_GUIDANCE
    };
    let Ok(catalog) = s.catalog().await else {
        return base.to_owned();
    };
    build_instructions(&catalog, base)
}

fn build_instructions(catalog: &Catalog, base: &str) -> String {
    let mut out = String::from(base);

    if let Some(global_inst) = catalog
        .instructions
        .iter()
        .find(|i| i.scope == Scope::Global && i.file_name == "AGENTS.md")
    {
        let raw = global_inst.body.raw().as_str().trim();
        if !raw.is_empty() {
            out.push_str("\n\n## Global Instructions\n\n");
            if secret_lines(raw).is_empty() {
                let capped = truncate_utf8(
                    raw,
                    MAX_GLOBAL_INSTRUCTIONS_BYTES,
                    "\n… (truncated; read `mixtape://instructions/global` for full text)",
                );
                out.push_str(&capped);
            } else {
                out.push_str(
                    "(Omitted from initialize instructions because a secret-shaped line was detected; inspect in the hub.)",
                );
            }
        }
    }

    let skills = enabled_global_skills(catalog);
    if !skills.is_empty() {
        out.push_str("\n\n## Available Global Skills\n");
        for sk in skills {
            out.push_str("\n- `");
            out.push_str(sk.name.as_str());
            out.push('`');
            if let Some(desc) = clean_index_desc(&sk.description) {
                out.push_str(": ");
                out.push_str(&desc);
            }
        }
    }

    let mut notes: Vec<_> = catalog
        .memory
        .iter()
        .filter(|m| {
            m.in_store()
                && valid_memory_name(&m.name)
                && crate::memory_ops::validate_memory_rel(&m.file)
                && secret_lines(&m.name).is_empty()
        })
        .collect();
    notes.sort_by(|a, b| a.name.cmp(&b.name));
    if !notes.is_empty() {
        out.push_str("\n\n## Memory Notes\n");
        for m in notes {
            out.push_str("\n- `");
            out.push_str(&m.name.replace('`', "'"));
            out.push('`');
            if let Some(desc) = clean_index_desc(&m.description) {
                out.push_str(": ");
                out.push_str(&desc);
            }
        }
    }

    truncate_utf8(
        &out,
        MAX_INSTRUCTIONS_BYTES,
        "\n… (truncated; use `list_skills` / `list_memory` for full index)",
    )
}

/// Handles `prompts/list`: exposes every enabled global Mixtape skill as an MCP Prompt.
pub(crate) async fn handle_prompts_list(
    s: &AppState,
    gw: &Gateway,
    machine: &str,
    id: Option<&Value>,
) -> Value {
    let Ok(catalog) = s.catalog().await else {
        note(gw, machine, "prompts/list", Some("snapshot failed"));
        return rpc::error(id, rpc::INTERNAL, "Couldn't read the Mixtape store.");
    };
    let prompts: Vec<Value> = enabled_global_skills(&catalog)
        .into_iter()
        .map(|sk| {
            json!({
                "name": sk.name.as_str(),
                "description": sk.description,
            })
        })
        .collect();
    note(gw, machine, "prompts/list", None);
    json!({
        "jsonrpc": "2.0",
        "id": id,
        "result": { "prompts": prompts }
    })
}

/// Handles `prompts/get`: returns the requested global skill's `SKILL.md` body as a `user`
/// text message, strictly validating the skill slug.
pub(crate) async fn handle_prompts_get(
    s: &AppState,
    gw: &Gateway,
    machine: &str,
    id: Option<&Value>,
    params: Option<&Value>,
) -> Value {
    let Some(raw_name) = params
        .and_then(|p| p.get("name"))
        .and_then(Value::as_str)
        .map(str::trim)
    else {
        note(gw, machine, "prompts/get", Some("invalid input"));
        return rpc::error(id, rpc::INVALID_PARAMS, "`params.name` must be a string.");
    };
    let Ok(slug) = Slug::new(raw_name) else {
        note(gw, machine, "prompts/get", Some("invalid input"));
        return rpc::error(
            id,
            rpc::INVALID_PARAMS,
            "Prompt name must be a valid skill slug.",
        );
    };
    let Ok(catalog) = s.catalog().await else {
        note(gw, machine, "prompts/get", Some("snapshot failed"));
        return rpc::error(id, rpc::INTERNAL, "Couldn't read the Mixtape store.");
    };
    let Some(skill) = enabled_global_skills(&catalog)
        .into_iter()
        .find(|sk| sk.name == slug)
    else {
        note(gw, machine, "prompts/get", Some("not found"));
        return rpc::error(
            id,
            rpc::INVALID_PARAMS,
            &format!("Unknown prompt {:?}.", slug.as_str()),
        );
    };
    let description = skill.description.clone();
    let Some((root, folder)) =
        mixtape_fs::skill_folder::locate(&s.sources, &skill.home, slug.as_str())
    else {
        note(gw, machine, "prompts/get", Some("not found"));
        return rpc::error(id, rpc::INVALID_PARAMS, "Skill folder is missing.");
    };
    let opened =
        tokio::task::spawn_blocking(move || skill_files::read_text(&root, &folder, SKILL_MD)).await;
    match opened {
        Ok(Ok(o)) => {
            note(gw, machine, "prompts/get", None);
            json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": {
                    "description": description,
                    "messages": [{
                        "role": "user",
                        "content": {
                            "type": "text",
                            "text": o.text,
                        }
                    }]
                }
            })
        }
        Ok(Err(_)) => {
            note(gw, machine, "prompts/get", Some("read error"));
            rpc::error(id, rpc::INTERNAL, "Couldn't read the skill prompt.")
        }
        Err(_) => {
            note(gw, machine, "prompts/get", Some("internal error"));
            rpc::error(id, rpc::INTERNAL, "Reading the skill stopped unexpectedly.")
        }
    }
}

/// Handles `resources/list`: lists `mixtape://instructions/global`,
/// `mixtape://skills/<name>`, and `mixtape://memory/<name>` as `text/markdown`.
pub(crate) async fn handle_resources_list(
    s: &AppState,
    gw: &Gateway,
    machine: &str,
    id: Option<&Value>,
) -> Value {
    let Ok(catalog) = s.catalog().await else {
        note(gw, machine, "resources/list", Some("snapshot failed"));
        return rpc::error(id, rpc::INTERNAL, "Couldn't read the Mixtape store.");
    };
    let mut resources = Vec::new();
    if catalog
        .instructions
        .iter()
        .any(|i| i.scope == Scope::Global && i.file_name == "AGENTS.md")
    {
        resources.push(json!({
            "uri": "mixtape://instructions/global",
            "name": "Global Instructions",
            "description": "Owner's global AGENTS.md instructions",
            "mimeType": "text/markdown",
        }));
    }
    for sk in enabled_global_skills(&catalog) {
        resources.push(json!({
            "uri": format!("mixtape://skills/{}", sk.name.as_str()),
            "name": sk.name.as_str(),
            "description": sk.description,
            "mimeType": "text/markdown",
        }));
    }
    let mut notes: Vec<_> = catalog
        .memory
        .iter()
        .filter(|m| {
            m.in_store()
                && valid_memory_name(&m.name)
                && crate::memory_ops::validate_memory_rel(&m.file)
        })
        .collect();
    notes.sort_by(|a, b| a.name.cmp(&b.name));
    for m in notes {
        resources.push(json!({
            "uri": format!("mixtape://memory/{}", m.name),
            "name": m.name,
            "description": m.description,
            "mimeType": "text/markdown",
        }));
    }
    note(gw, machine, "resources/list", None);
    json!({
        "jsonrpc": "2.0",
        "id": id,
        "result": { "resources": resources }
    })
}

#[derive(Debug)]
enum ResourceTarget {
    GlobalInstructions,
    Skill(Slug),
    Memory(String),
}

/// Strictly parses a `mixtape://` resource URI.
/// Returns `Err((code, message))`: `-32602` for malformed/traversal URIs, `-32002` for
/// well-formed unknown resource paths.
fn parse_resource_uri(uri: &str) -> Result<ResourceTarget, (i64, &'static str)> {
    let Some(rest) = uri.strip_prefix("mixtape://") else {
        return Err((
            rpc::INVALID_PARAMS,
            "Resource URI must start with mixtape://.",
        ));
    };
    if rest.is_empty()
        || rest.ends_with('/')
        || rest.split('/').count() != 2
        || rest.contains("..")
        || rest.bytes().any(|b| {
            matches!(b, b'\\' | b'?' | b'#' | b'%')
                || b.is_ascii_control()
                || b.is_ascii_whitespace()
        })
    {
        return Err((rpc::INVALID_PARAMS, "Invalid mixtape:// resource URI."));
    }
    if rest == "instructions/global" {
        return Ok(ResourceTarget::GlobalInstructions);
    }
    if let Some(skill_seg) = rest.strip_prefix("skills/") {
        let slug = Slug::new(skill_seg)
            .map_err(|_| (rpc::INVALID_PARAMS, "Invalid skill slug in resource URI."))?;
        return Ok(ResourceTarget::Skill(slug));
    }
    if let Some(mem_seg) = rest.strip_prefix("memory/") {
        if !valid_memory_name(mem_seg) {
            return Err((rpc::INVALID_PARAMS, "Invalid memory name in resource URI."));
        }
        return Ok(ResourceTarget::Memory(mem_seg.to_owned()));
    }
    Err((RESOURCE_NOT_FOUND, "Unknown Mixtape resource URI."))
}

async fn load_resource_content(
    s: &AppState,
    catalog: &Catalog,
    target: ResourceTarget,
) -> Result<String, (&'static str, i64, &'static str)> {
    match target {
        ResourceTarget::GlobalInstructions => catalog
            .instructions
            .iter()
            .find(|i| i.scope == Scope::Global && i.file_name == "AGENTS.md")
            .map(|inst| inst.body.raw().as_str().to_owned())
            .ok_or((
                "not found",
                RESOURCE_NOT_FOUND,
                "Global instructions not found.",
            )),
        ResourceTarget::Skill(slug) => {
            let skill = enabled_global_skills(catalog)
                .into_iter()
                .find(|sk| sk.name == slug)
                .ok_or(("not found", RESOURCE_NOT_FOUND, "Skill resource not found."))?;
            let (root, folder) =
                mixtape_fs::skill_folder::locate(&s.sources, &skill.home, slug.as_str())
                    .ok_or(("not found", RESOURCE_NOT_FOUND, "Skill folder is missing."))?;
            match tokio::task::spawn_blocking(move || {
                skill_files::read_text(&root, &folder, SKILL_MD)
            })
            .await
            {
                Ok(Ok(o)) => Ok(o.text),
                Ok(Err(_)) => Err((
                    "read error",
                    rpc::INTERNAL,
                    "Couldn't read the skill resource.",
                )),
                Err(_) => Err((
                    "internal error",
                    rpc::INTERNAL,
                    "Reading the skill stopped unexpectedly.",
                )),
            }
        }
        ResourceTarget::Memory(name) => {
            let page = catalog
                .memory
                .iter()
                .find(|m| m.in_store() && m.name == name)
                .ok_or((
                    "not found",
                    RESOURCE_NOT_FOUND,
                    "Memory resource not found.",
                ))?;
            if page.file.is_empty() || !crate::memory_ops::validate_memory_rel(&page.file) {
                return Err((
                    "invalid input",
                    rpc::INVALID_PARAMS,
                    "Memory resource path is not readable.",
                ));
            }
            let root = s.sources.knowledge.clone();
            let file = page.file.clone();
            match tokio::task::spawn_blocking(move || mixtape_fs::library::save_path(&root, &file))
                .await
            {
                Ok(Ok(Saved::File { bytes, .. })) => String::from_utf8(bytes).map_err(|_| {
                    (
                        "read error",
                        rpc::INTERNAL,
                        "Memory note is not valid UTF-8.",
                    )
                }),
                Ok(Ok(_)) => Err((
                    "not found",
                    RESOURCE_NOT_FOUND,
                    "Memory resource is missing on disk.",
                )),
                Ok(Err(_)) => Err((
                    "read error",
                    rpc::INTERNAL,
                    "Couldn't read memory resource.",
                )),
                Err(_) => Err((
                    "internal error",
                    rpc::INTERNAL,
                    "Reading the note stopped unexpectedly.",
                )),
            }
        }
    }
}

/// Handles `resources/read`: returns exact UTF-8 markdown content for valid `mixtape://`
/// URIs, strictly refusing traversal and unknown URIs.
pub(crate) async fn handle_resources_read(
    s: &AppState,
    gw: &Gateway,
    machine: &str,
    id: Option<&Value>,
    params: Option<&Value>,
) -> Value {
    let Some(uri) = params.and_then(|p| p.get("uri")).and_then(Value::as_str) else {
        note(gw, machine, "resources/read", Some("invalid input"));
        return rpc::error(id, rpc::INVALID_PARAMS, "`params.uri` must be a string.");
    };
    let target = match parse_resource_uri(uri) {
        Ok(t) => t,
        Err((code, msg)) => {
            let reason = if code == RESOURCE_NOT_FOUND {
                "not found"
            } else {
                "invalid input"
            };
            note(gw, machine, "resources/read", Some(reason));
            return rpc::error(id, code, msg);
        }
    };
    let Ok(catalog) = s.catalog().await else {
        note(gw, machine, "resources/read", Some("snapshot failed"));
        return rpc::error(id, rpc::INTERNAL, "Couldn't read the Mixtape store.");
    };
    match load_resource_content(s, &catalog, target).await {
        Ok(content) => {
            note(gw, machine, "resources/read", None);
            json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": {
                    "contents": [{
                        "uri": uri,
                        "mimeType": "text/markdown",
                        "text": content,
                    }]
                }
            })
        }
        Err((reason, code, msg)) => {
            note(gw, machine, "resources/read", Some(reason));
            rpc::error(id, code, msg)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn resource_uri_parser_strictly_rejects_traversal_and_bad_schemes() {
        assert!(matches!(
            parse_resource_uri("mixtape://instructions/global"),
            Ok(ResourceTarget::GlobalInstructions)
        ));
        assert!(matches!(
            parse_resource_uri("mixtape://skills/pdf-tools"),
            Ok(ResourceTarget::Skill(s)) if s.as_str() == "pdf-tools"
        ));
        assert!(matches!(
            parse_resource_uri("mixtape://memory/deploy-note"),
            Ok(ResourceTarget::Memory(m)) if m == "deploy-note"
        ));

        for invalid in [
            "",
            "file:///etc/passwd",
            "https://example.invalid/x",
            "mixtape://",
            "mixtape://instructions/global/",
            "mixtape://instructions/global/extra",
            "mixtape://unknown/a/b",
            "mixtape://skills/../secret",
            "mixtape://skills/a/b",
            "mixtape://skills/BadCase",
            "mixtape://memory/../../etc/passwd",
            "mixtape://memory/sub/note",
            "mixtape://memory/.hidden",
            "mixtape://memory/foo?bar=1",
            "mixtape://memory/foo%2fbar",
            "mixtape://memory/a\\b",
        ] {
            let (code, _) = parse_resource_uri(invalid).unwrap_err();
            assert_eq!(code, rpc::INVALID_PARAMS, "{invalid:?}");
        }

        let (code, _) = parse_resource_uri("mixtape://unknown/thing").unwrap_err();
        assert_eq!(code, RESOURCE_NOT_FOUND);
    }

    #[test]
    fn truncate_utf8_respects_byte_limit_and_char_boundaries() {
        let s = "héllo ".repeat(500);
        let out = truncate_utf8(&s, 64, "…");
        assert!(out.len() <= 64);
        assert!(out.ends_with('…'));
    }
}
