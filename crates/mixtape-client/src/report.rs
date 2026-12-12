//! What each harness looks like after a pass, for the hub's Machines screen.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::Path;

use mixtape_core::distribution::{
    HarnessReport, InstalledSkill, InstructionLink, MAX_OUTSIDE_HOOKS_PER_HARNESS,
    MAX_OUTSIDE_INSTRUCTIONS_PER_HARNESS, MAX_OUTSIDE_MCP_PER_HARNESS, MAX_OUTSIDE_MEMORY,
    MAX_OUTSIDE_SUBAGENTS_PER_HARNESS, OutsideHookSummary, OutsideInstructionSummary, OutsideKind,
    OutsideMcpReport, OutsideMemorySummary, OutsideSkill, OutsideSubagentSummary,
    command_holds_secret, redact_hook_command, sanitize_outside_hook, sanitize_outside_instruction,
    sanitize_outside_mcp, sanitize_outside_memory, sanitize_outside_skill,
    sanitize_outside_subagent,
};
use mixtape_core::kernel::HarnessKind;
use mixtape_fs::Sources;
use mixtape_harness::hooks::managed_name;
use mixtape_harness::mcp::{
    CLAUDE_PLUGIN_DIR, Known, PLUGIN_FILES, is_mixtape_plugin, managed_servers_known, mcp_config,
};
use serde_json::Value;

use crate::plan::{McpNotes, hook_file, mcp_record_path};
use crate::sources::key;

const MAX_FILE: u64 = 1024 * 1024;

fn count(n: usize) -> u32 {
    u32::try_from(n).unwrap_or(u32::MAX)
}

/// Mixtape's `mixtape:*` hook names in a single Antigravity `hooks.json` regular file.
fn antigravity_managed_hook_names(config: &Path) -> BTreeSet<String> {
    let small = fs::symlink_metadata(config).is_ok_and(|m| m.is_file() && m.len() <= MAX_FILE);
    let Some(json) = small
        .then(|| fs::read(config).ok())
        .flatten()
        .and_then(|b| String::from_utf8(b).ok())
        .and_then(|t| mixtape_harness::jsonc::to_value(&t).ok())
    else {
        return BTreeSet::new();
    };
    json.as_object().map_or_else(BTreeSet::new, |o| {
        o.keys()
            .filter(|k| k.starts_with(mixtape_harness::hooks::ANTIGRAVITY_PREFIX))
            .cloned()
            .collect()
    })
}

/// Mixtape's hooks in a harness's hook config, as written there now.
fn managed_hooks(home: &Path, kind: HarnessKind, config: &Path) -> u32 {
    if kind == HarnessKind::Antigravity {
        // Count unique `mixtape:*` hook names across `~/.gemini/config/hooks.json` and every
        // T3 Code isolated Antigravity profile so Hub `/machines` never double-counts.
        let mut names = antigravity_managed_hook_names(config);
        for config_dir in mixtape_fs::t3_antigravity_config_dirs(home) {
            names.extend(antigravity_managed_hook_names(
                &config_dir.join("hooks.json"),
            ));
        }
        return count(names.len());
    }
    let small = fs::symlink_metadata(config).is_ok_and(|m| m.is_file() && m.len() <= MAX_FILE);
    let Some(json) = small
        .then(|| fs::read(config).ok())
        .flatten()
        .and_then(|b| String::from_utf8(b).ok())
        .and_then(|t| mixtape_harness::jsonc::to_value(&t).ok())
    else {
        return 0;
    };
    let handlers = json
        .get("hooks")
        .and_then(Value::as_object)
        .into_iter()
        .flat_map(|events| events.values())
        .filter_map(Value::as_array)
        .flatten()
        // Copilot CLI lists handlers straight under the event; the others in groups.
        .flat_map(|group| match group.get("hooks").and_then(Value::as_array) {
            Some(handlers) => handlers.iter().collect::<Vec<_>>(),
            None => vec![group],
        })
        .filter_map(|h| h.get("command").and_then(Value::as_str))
        .filter(|c| managed_name(c).is_some())
        .count();
    count(handlers)
}

/// A small regular file's bytes; None for anything else.
fn small_file(path: &Path) -> Option<Vec<u8>> {
    let small = fs::symlink_metadata(path).is_ok_and(|m| m.is_file() && m.len() <= MAX_FILE);
    small.then(|| fs::read(path).ok()).flatten()
}

/// Mixtape's MCP servers in a harness's MCP file (Claude Code: in Mixtape's plugin), by name.
fn managed_mcp(kind: HarnessKind, home: &Path) -> Vec<String> {
    let Some(file) = mcp_config(kind) else {
        return Vec::new();
    };
    let path = if kind == HarnessKind::ClaudeCode {
        let dir = home.join(CLAUDE_PLUGIN_DIR);
        if !small_file(&dir.join(PLUGIN_FILES[0])).is_some_and(|b| is_mixtape_plugin(&b)) {
            return Vec::new();
        }
        dir.join(PLUGIN_FILES[1])
    } else {
        home.join(file)
    };
    let known: Known = mcp_record_path(kind)
        .and_then(|rel| small_file(&home.join(rel)))
        .and_then(|b| serde_json::from_slice(&b).ok())
        .unwrap_or_default();
    let mut names: BTreeSet<String> = small_file(&path)
        .map_or_else(Vec::new, |b| managed_servers_known(kind, &b, &known))
        .into_iter()
        .collect();
    if kind == HarnessKind::Antigravity {
        for config_dir in mixtape_fs::t3_antigravity_config_dirs(home) {
            let profile_mcp = config_dir.join("mcp_config.json");
            if let Some(bytes) = small_file(&profile_mcp) {
                names.extend(managed_servers_known(kind, &bytes, &known));
            }
        }
    }
    names.into_iter().collect()
}

/// Subagent links in `dir` that point into Mixtape's copies and resolve.
fn linked_agents(dir: &Path, sources_dir: &Path) -> u32 {
    let links = fs::read_dir(dir)
        .into_iter()
        .flatten()
        .flatten()
        .map(|e| e.path())
        .filter(|p| fs::metadata(p).is_ok())
        .filter_map(|p| fs::read_link(&p).ok().map(|t| dir.join(t)))
        .filter(|t| t.starts_with(sources_dir))
        .count();
    count(links)
}

/// One report per harness layout, counted from the files as they are now.
#[must_use]
pub fn harnesses(home: &Path, sources_dir: &Path, mcp: &McpNotes) -> Vec<HarnessReport> {
    let public = sources_dir.join(key(&mixtape_core::release::SourceId::PublicSkills));
    let sources = Sources {
        home: home.to_path_buf(),
        knowledge: sources_dir.join(key(&mixtape_core::release::SourceId::Knowledge)),
        public_skills: public.is_dir().then_some(public),
        projects: Vec::new(),
    };
    let layouts = mixtape_harness::layouts();
    let views = mixtape_fs::scan_harnesses(&sources);
    let outside_hooks = outside_hooks_by_harness(&sources, &views);
    let outside_mcp = outside_mcp_by_harness(home);
    let outside_subagents = outside_subagents_by_harness(home, &sources.knowledge);
    let outside_instructions = outside_instructions_by_harness(home, &sources.knowledge);
    views
        .into_iter()
        .zip(layouts)
        .map(|(view, layout)| {
            // An agent that reads two folders (OpenCode reads Claude's and Codex's) sees a
            // skill linked in both once, so each name counts once, as on the hub's own row.
            let entries = view.skill_dirs.iter().flat_map(|d| d.entries.iter());
            let (mut mixtape, mut outside, mut broken) =
                (BTreeSet::new(), BTreeSet::new(), BTreeSet::new());
            for e in entries {
                match e {
                    InstalledSkill::FromMixtape { .. } => mixtape.insert(e.name()),
                    InstalledSkill::BuiltIn { .. } => false,
                    InstalledSkill::Outside { .. } => outside.insert(e.name()),
                    InstalledSkill::Broken { .. } => broken.insert(e.name()),
                };
            }
            let (mixtape, outside, broken) = (
                count(mixtape.len()),
                count(outside.len()),
                count(broken.len()),
            );
            let instructions = match view.instructions.first().map(|i| &i.link) {
                Some(InstructionLink::Linked) => "linked",
                Some(InstructionLink::Imports) => "imports",
                Some(InstructionLink::Separate) => "separate",
                Some(InstructionLink::Missing) => "missing",
                None => "none",
            };
            let mcp_names = managed_mcp(view.kind, home);
            let hooks_outside = outside_hooks.get(&view.kind).cloned().unwrap_or_default();
            let mcp_outside = outside_mcp.get(&view.kind).cloned().unwrap_or_default();
            let subagents_outside = outside_subagents
                .get(&view.kind)
                .cloned()
                .unwrap_or_default();
            let instructions_outside = outside_instructions
                .get(&view.kind)
                .cloned()
                .unwrap_or_default();
            HarnessReport {
                kind: view.kind,
                present: view.present,
                skills_from_mixtape: mixtape,
                skills_outside: outside,
                broken,
                instructions: instructions.to_owned(),
                instructions_outside,
                hooks_managed: layout.hook_config.map_or(0, |c| {
                    managed_hooks(home, view.kind, &hook_file(view.kind, &home.join(c)))
                }),
                hooks_outside,
                agents_from_mixtape: layout
                    .agent_dirs
                    .iter()
                    .map(|d| linked_agents(&home.join(d), sources_dir))
                    .sum(),
                subagents_outside,
                mcp_from_mixtape: count(mcp_names.len()),
                mcp_servers: mcp_names,
                mcp_by_hand: mcp
                    .by_hand
                    .get(&view.kind)
                    .map_or_else(Vec::new, |n| n.iter().cloned().collect()),
                mcp_outside,
            }
        })
        .collect()
}

/// Compact, secret-masked summaries of non-kept outside hooks discovered by
/// `mixtape_fs::outside::scan`, grouped by harness and bounded per harness.
fn outside_hooks_by_harness(
    sources: &Sources,
    views: &[mixtape_core::distribution::HarnessView],
) -> BTreeMap<HarnessKind, Vec<OutsideHookSummary>> {
    let catalog = mixtape_fs::load_catalog(sources);
    let outside = mixtape_fs::outside::scan(
        sources,
        &catalog,
        views,
        &mixtape_fs::outside::Rules::default(),
    );
    let mut by_kind: BTreeMap<HarnessKind, Vec<OutsideHookSummary>> = BTreeMap::new();
    for h in outside.hooks.into_iter().filter(|h| !h.kept) {
        let list = by_kind.entry(h.kind).or_default();
        if list.len() >= MAX_OUTSIDE_HOOKS_PER_HARNESS {
            continue;
        }
        let tool_owner = h.tool_owner().map(str::to_owned);
        let blocked = h.hard_blocked().or_else(|| {
            command_holds_secret(&h.command).then(|| {
                "Holds what looks like a secret; secrets never go in git. Move it to an environment variable first"
                    .to_owned()
            })
        });
        list.push(sanitize_outside_hook(OutsideHookSummary {
            key: h.key,
            event: h.event,
            matcher: h.matcher,
            command: redact_hook_command(&h.command),
            config: h.config,
            name: h.name,
            timeout: h.timeout,
            tool_owner,
            blocked,
        }));
    }
    by_kind
}

/// Compact, zero-secret metadata for outside subagents discovered on this machine across
/// all subagent-capable harnesses (Claude Code, Codex `.toml`, `OpenCode`, Grok Build),
/// grouped by harness and bounded per harness. Never carries prompt bodies or secrets.
///
/// Unqualified `[keep]` entries are intentionally not applied here (matching
/// [`outside_mcp_by_harness`]): the hub filters remote rows by machine-qualified
/// `Keep::remote_key` so hub-local "Leave it outside" never hides another machine's item.
#[must_use]
pub fn outside_subagents_by_harness(
    home: &Path,
    knowledge: &Path,
) -> BTreeMap<HarnessKind, Vec<OutsideSubagentSummary>> {
    let empty_keep = mixtape_core::catalog::Keep::default();
    let mut by_kind: BTreeMap<HarnessKind, Vec<OutsideSubagentSummary>> = BTreeMap::new();
    for o in mixtape_fs::subagents::outside(home, knowledge, &empty_keep) {
        if o.state == mixtape_fs::subagents::State::Same {
            continue;
        }
        let list = by_kind.entry(o.kind).or_default();
        if list.len() >= MAX_OUTSIDE_SUBAGENTS_PER_HARNESS {
            continue;
        }
        let blocked = match o.state {
            mixtape_fs::subagents::State::Blocked(why) => Some(why),
            _ => None,
        };
        if let Some(clean) = sanitize_outside_subagent(OutsideSubagentSummary {
            key: o.key,
            name: o.name,
            shown: o.shown,
            description: o.description,
            format: o.format.id().to_owned(),
            has_secret: o.has_secret,
            blocked,
        }) {
            list.push(clean);
        }
    }
    by_kind
}

/// Compact, zero-secret metadata for outside home instruction files discovered on this
/// machine, grouped by harness and bounded per harness. Never carries instruction bodies or
/// secrets. Unqualified `[keep]` entries are intentionally not applied here so the hub can
/// filter remote rows by machine-qualified `Keep::remote_key`.
#[must_use]
pub fn outside_instructions_by_harness(
    home: &Path,
    knowledge: &Path,
) -> BTreeMap<HarnessKind, Vec<OutsideInstructionSummary>> {
    let empty_keep = mixtape_core::catalog::Keep::default();
    let mut by_kind: BTreeMap<HarnessKind, Vec<OutsideInstructionSummary>> = BTreeMap::new();
    for o in mixtape_fs::outside_instructions::scan(home, knowledge, &empty_keep) {
        if o.already_in_global {
            continue;
        }
        let list = by_kind.entry(o.kind).or_default();
        if list.len() >= MAX_OUTSIDE_INSTRUCTIONS_PER_HARNESS {
            continue;
        }
        if let Some(clean) = sanitize_outside_instruction(OutsideInstructionSummary {
            key: o.key,
            shown: o.shown,
            imports_global: o.imports_global,
            lines: count(o.lines),
            bytes: count(o.bytes),
            has_secret: o.has_secret,
            blocked: o.blocked,
        }) {
            list.push(clean);
        }
    }
    by_kind
}

/// Compact, zero-secret metadata for outside memory notes (registered project notes and
/// unregistered stray notes under `~/.claude/projects/`) on this machine, bounded by
/// [`MAX_OUTSIDE_MEMORY`]. Never carries note bodies or secrets. Unqualified `[keep]`
/// entries are intentionally not applied here so the hub filters remote rows by
/// machine-qualified `Keep::remote_key`.
#[must_use]
#[allow(clippy::too_many_lines)]
pub fn outside_memory_summaries(
    paths: &crate::config::Paths,
    config: &crate::config::Config,
    state: &crate::config::State,
) -> Vec<OutsideMemorySummary> {
    let knowledge = paths
        .sources
        .join(key(&mixtape_core::release::SourceId::Knowledge));
    if !knowledge.is_dir() {
        return Vec::new();
    }
    let checkouts = if state.last_projects.is_empty() {
        Vec::new()
    } else {
        crate::checkout::find(
            &config.project_root_paths(&paths.home),
            &state.last_projects,
        )
        .0
    };
    let sources = Sources {
        home: paths.home.clone(),
        knowledge,
        public_skills: None,
        projects: checkouts
            .into_iter()
            .map(|c| mixtape_fs::Project {
                name: c.project,
                root: c.root,
            })
            .collect(),
    };
    let empty_keep = mixtape_core::catalog::Keep::default();
    let (project_groups, stray_groups) = mixtape_fs::outside::outside_memory_for_machine(
        &sources,
        &empty_keep,
        Some(&config.machine),
    );
    let mut out = Vec::new();
    for group in project_groups {
        let folder_key = group
            .folder
            .parent()
            .and_then(Path::file_name)
            .and_then(|n| n.to_str())
            .unwrap_or_default()
            .to_owned();
        for note in group
            .notes
            .into_iter()
            .filter(|n| n.state != mixtape_fs::outside::NoteState::Same)
        {
            if out.len() >= MAX_OUTSIDE_MEMORY {
                return out;
            }
            let shown = format!("{}/{}", group.shown, note.file);
            let file_path = group.folder.join(&note.file);
            let (has_secret, blocked) = if mixtape_fs::safe_path::check_no_symlinks_along(
                &paths.home,
                &file_path,
                false,
            )
            .is_ok_and(|ok| ok)
            {
                match mixtape_fs::safe_path::read_bounded_regular(&file_path, MAX_FILE) {
                    Ok(bytes) => match std::str::from_utf8(&bytes) {
                        Ok(text) => {
                            if mixtape_core::catalog::secret::secret_line(text).is_some() {
                                (
                                    true,
                                    Some(
                                        "Holds what looks like a secret; secrets never go in git. Remove the secret first"
                                            .to_owned(),
                                    ),
                                )
                            } else {
                                (false, None)
                            }
                        }
                        Err(_) => (false, Some("It isn't valid UTF-8 text".to_owned())),
                    },
                    Err(e) if e.kind() == std::io::ErrorKind::FileTooLarge => {
                        (false, Some("It is larger than 1 MB".to_owned()))
                    }
                    Err(_) => (false, Some("It couldn't be read safely".to_owned())),
                }
            } else {
                (
                    false,
                    Some("It sits behind a symlink; Mixtape only reads regular files".to_owned()),
                )
            };
            if let Some(clean) = sanitize_outside_memory(OutsideMemorySummary {
                key: note.key,
                file: note.file,
                shown,
                project: Some(group.project.clone()),
                folder_key: folder_key.clone(),
                has_secret,
                blocked,
            }) {
                out.push(clean);
            }
        }
    }
    for stray in stray_groups {
        for note in stray
            .items
            .into_iter()
            .filter(|n| n.state != mixtape_fs::outside::NoteState::Same)
        {
            if out.len() >= MAX_OUTSIDE_MEMORY {
                return out;
            }
            if let Some(clean) = sanitize_outside_memory(OutsideMemorySummary {
                key: note.key,
                file: note.file,
                shown: note.shown,
                project: None,
                folder_key: stray.key.clone(),
                has_secret: note.has_secret,
                blocked: note.blocked,
            }) {
                out.push(clean);
            }
        }
    }
    out
}

/// Rewrites `$HOME/...` paths (including `--flag=/home/u/...`) to `~/...` so personal
/// usernames never leave a machine in reports and imported configs stay portable.
fn home_relative(value: &str, home: &str) -> String {
    let home = home.trim_end_matches('/');
    if home.is_empty() {
        return value.to_owned();
    }
    let one = |v: &str| match v.strip_prefix(home) {
        Some(rest) if rest.starts_with('/') => format!("~{rest}"),
        Some("") => "~".to_owned(),
        _ => v.to_owned(),
    };
    value.split('=').map(one).collect::<Vec<_>>().join("=")
}

/// Compact, secret-free summaries of outside MCP servers discovered on this machine,
/// grouped by harness and bounded per harness.
#[must_use]
pub fn outside_mcp_by_harness(home: &Path) -> BTreeMap<HarnessKind, Vec<OutsideMcpReport>> {
    let home_str = home.to_string_lossy().into_owned();
    let mut by_kind: BTreeMap<HarnessKind, Vec<OutsideMcpReport>> = BTreeMap::new();
    for o in mixtape_fs::mcp::scan_outside(home) {
        let list = by_kind.entry(o.kind).or_default();
        if list.len() >= MAX_OUTSIDE_MCP_PER_HARNESS {
            continue;
        }
        let target = if o.found.remote {
            o.found.url.clone().unwrap_or_default()
        } else {
            o.found
                .shown
                .split(' ')
                .map(|w| home_relative(w, &home_str))
                .collect::<Vec<_>>()
                .join(" ")
        };
        let (command, args, env) = if !o.found.key_held && !o.found.remote {
            (
                home_relative(&o.found.command, &home_str),
                o.found
                    .args
                    .iter()
                    .map(|a| home_relative(a, &home_str))
                    .collect(),
                o.found
                    .env
                    .iter()
                    .map(|(k, v)| (k.clone(), home_relative(v, &home_str)))
                    .collect(),
            )
        } else {
            (String::new(), Vec::new(), BTreeMap::new())
        };
        let cleanup_notice = Some(mixtape_fs::mcp::outside_cleanup_notice(
            o.kind,
            &o.file,
            &o.found.name,
        ));
        let key = format!("mcp:{}:{}#{}", o.kind.id(), o.file, o.found.name);
        if let Some(clean) = sanitize_outside_mcp(OutsideMcpReport {
            key,
            name: o.found.name,
            transport: o.found.transport,
            target,
            command,
            args,
            env,
            url: o.found.url,
            has_secrets: o.found.key_held,
            secret_env_keys: o.found.secret_keys,
            config: o.file,
            cleanup_notice,
        }) {
            list.push(clean);
        }
    }
    by_kind
}

/// Runs `mxtp mcp propose [name|--all] [--dry-run] [--json]` against this machine's local
/// harness configs, syncing secret-free outside MCP metadata to the paired hub immediately
/// so it appears under `/mcp#outside-mixtape`.
///
/// # Errors
/// Invalid arguments, missing pairing config (when reporting), or hub communication failure.
#[allow(clippy::too_many_lines)]
pub fn run_mcp_propose_cli(
    paths: &crate::config::Paths,
    args: &[&str],
) -> Result<std::process::ExitCode, String> {
    let mut target: Option<String> = None;
    let mut all = false;
    let mut dry_run = false;
    let mut as_json = false;
    for &arg in args {
        match arg {
            "--all" => all = true,
            "--dry-run" => dry_run = true,
            "--json" => as_json = true,
            "-h" | "--help" => {
                println!(
                    "usage:\n  mxtp mcp propose [--json]                      list local outside MCP servers\n  mxtp mcp propose <name|--all> [--dry-run] [--json]\n                                                 publish secret-free outside MCP metadata to your hub"
                );
                return Ok(std::process::ExitCode::SUCCESS);
            }
            a if a.starts_with('-') => return Err(format!("unknown flag {a}")),
            word => {
                if target.is_some() {
                    return Err(format!("unexpected argument {word:?}"));
                }
                target = Some(word.to_owned());
            }
        }
    }
    if target.is_some() && all {
        return Err("pass either a server name or --all, not both".to_owned());
    }

    let by_kind = outside_mcp_by_harness(&paths.home);
    let mut items: Vec<(HarnessKind, OutsideMcpReport)> = by_kind
        .into_iter()
        .flat_map(|(k, v)| v.into_iter().map(move |m| (k, m)))
        .collect();
    items.sort_by(|a, b| (a.1.name.as_str(), a.0.id()).cmp(&(b.1.name.as_str(), b.0.id())));

    let hub_url = crate::config::Config::load(&paths.config)
        .ok()
        .map(|c| c.hub.trim_end_matches('/').to_owned());
    let review_url = hub_url
        .as_deref()
        .map(|u| format!("{u}/mcp#outside-mixtape"));

    let selected: Vec<(HarnessKind, OutsideMcpReport)> = if let Some(ref name) = target {
        let matched: Vec<_> = items
            .into_iter()
            .filter(|(_, m)| m.name == *name || m.key == *name)
            .collect();
        if matched.is_empty() {
            return Err(format!(
                "no outside MCP server matching {name:?} on this machine; run `mxtp mcp propose` to list them"
            ));
        }
        matched
    } else {
        items
    };

    let render_item = |(kind, m): &(HarnessKind, OutsideMcpReport)| {
        serde_json::json!({
            "key": m.key,
            "name": m.name,
            "agent": kind.id(),
            "transport": m.transport.label(),
            "target": m.target,
            "config": m.config,
            "has_secrets": m.has_secrets,
            "secret_env_keys": m.secret_env_keys,
        })
    };

    if target.is_none() && !all {
        if as_json {
            let payload = serde_json::json!({
                "servers": selected.iter().map(render_item).collect::<Vec<_>>(),
                "hub_url": review_url,
            });
            println!(
                "{}",
                serde_json::to_string_pretty(&payload).unwrap_or_default()
            );
        } else if selected.is_empty() {
            println!("No outside MCP servers found on this machine.");
        } else {
            for (kind, m) in &selected {
                let sec = if m.has_secrets {
                    if m.secret_env_keys.is_empty() {
                        "  (holds secret)"
                    } else {
                        "  (holds secret; never sent)"
                    }
                } else {
                    ""
                };
                println!(
                    "{}  ({})  {}  {}  {}{sec}",
                    m.name,
                    kind.display_name(),
                    m.transport.label(),
                    m.target,
                    m.config
                );
            }
            if let Some(url) = &review_url {
                println!(
                    "Run `mxtp mcp propose <name>` or `mxtp mcp propose --all` to sync metadata to {url}"
                );
            }
        }
        return Ok(std::process::ExitCode::SUCCESS);
    }

    if !dry_run {
        let cfg = crate::config::Config::load(&paths.config)?;
        let state = crate::config::State::load(&paths.state)?;
        let now = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map_or(0, |d| d.as_secs());
        let report = crate::pass::snapshot_report(paths, &cfg, &state, now);
        crate::http::report(&cfg.hub, &cfg.token, &report)?;
    }

    if as_json {
        let payload = serde_json::json!({
            "dry_run": dry_run,
            "proposed": selected.iter().map(render_item).collect::<Vec<_>>(),
            "hub_url": review_url,
        });
        println!(
            "{}",
            serde_json::to_string_pretty(&payload).unwrap_or_default()
        );
    } else if selected.is_empty() {
        println!("No outside MCP servers to propose.");
    } else {
        let verb = if dry_run {
            "Would publish"
        } else {
            "Published"
        };
        for (kind, m) in &selected {
            let note = if m.has_secrets {
                " (secret-free metadata only; add secret on the hub)"
            } else {
                ""
            };
            println!(
                "{verb} {} ({}, {}){note}",
                m.name,
                kind.display_name(),
                m.transport.label()
            );
        }
        if let Some(url) = &review_url {
            println!("Review and import on your hub: {url}");
        }
    }
    Ok(std::process::ExitCode::SUCCESS)
}

/// At most this many outside skills are reported (and fingerprinted) per pass.
pub const MAX_OUTSIDE: usize = 300;

/// The skills in every agent's home skill folders that aren't links into `managed` (Mixtape's
/// copies and adopted folders): own folders with their digest, links elsewhere, broken
/// links. Hidden entries are skipped; links are read, never followed to write anything.
#[must_use]
pub fn outside(home: &Path, managed: &[std::path::PathBuf]) -> Vec<OutsideSkill> {
    outside_with(home, managed, &mut crate::warm::Warm::cold())
}

/// Inspects an outside skill folder bounded and symlink-free (via `library::read_tree`),
/// returning zero-secret metadata and digest for [`crate::warm::Warm`].
fn inspect_outside_folder(name: &str, dir: &Path) -> crate::warm::OutsideSkillCache {
    use mixtape_core::kernel::Slug;
    use mixtape_fs::library::{LibraryError, has_skill_md, read_tree};

    let mut blocked = if Slug::new(name).is_err() {
        Some("Its name isn't lowercase-with-hyphens; rename it first".to_owned())
    } else if !has_skill_md(dir) {
        Some("No SKILL.md".to_owned())
    } else {
        None
    };

    match read_tree(dir) {
        Ok(tree) => {
            let digest = tree.exact_digest();
            let insp = mixtape_fs::outside::inspect_skill_tree(&tree);
            if insp.has_secret {
                blocked = insp.secret_detail.or_else(|| {
                    Some(
                        "Holds what looks like a secret; secrets never go in git. Remove the secret first"
                            .to_owned(),
                    )
                });
            } else if blocked.is_none()
                && let Some(auto_start) = insp.starts_by_itself
            {
                blocked = Some(format!(
                    "Holds {auto_start}, which an agent would start by itself"
                ));
            }
            crate::warm::OutsideSkillCache {
                digest,
                description: insp.description,
                has_secret: insp.has_secret,
                has_scripts: insp.has_scripts,
                has_flags: insp.has_flags,
                blocked,
            }
        }
        Err(LibraryError::TooBig) => crate::warm::OutsideSkillCache {
            blocked: Some("Skill folder is larger than 1 MB or has too many files".to_owned()),
            ..crate::warm::OutsideSkillCache::default()
        },
        Err(_) => crate::warm::OutsideSkillCache {
            blocked: blocked.or_else(|| Some("Skill folder couldn't be read safely".to_owned())),
            ..crate::warm::OutsideSkillCache::default()
        },
    }
}

/// [`outside`], taking each folder's digest and zero-secret metadata from `warm` while
/// nothing in the folder has changed since it was read ([`crate::warm::Warm`]), so
/// `mxtp daemon` reads a big folder of the owner's own skills once rather than every minute.
#[must_use]
#[allow(clippy::too_many_lines)]
pub fn outside_with(
    home: &Path,
    managed: &[std::path::PathBuf],
    warm: &mut crate::warm::Warm,
) -> Vec<OutsideSkill> {
    let mut seen = Vec::new();
    let canon_home = fs::canonicalize(home).unwrap_or_else(|_| home.to_path_buf());
    let rules = mixtape_fs::outside::Rules::default();
    let managed: Vec<std::path::PathBuf> = managed
        .iter()
        .filter_map(|r| fs::canonicalize(r).ok())
        .collect();
    let layouts = mixtape_harness::layouts();
    let mut dirs: Vec<&str> = layouts
        .iter()
        .flat_map(|l| l.skill_dirs.iter().copied())
        .collect();
    dirs.sort_unstable();
    dirs.dedup();
    let mut out = Vec::new();
    'dirs: for rel in dirs {
        let dir = home.join(rel);
        if !fs::symlink_metadata(&dir).is_ok_and(|m| m.is_dir()) {
            continue;
        }
        let Ok(entries) = fs::read_dir(&dir) else {
            continue;
        };
        let mut agents: Vec<HarnessKind> = layouts
            .iter()
            .filter(|l| l.skill_dirs.contains(&rel) && mixtape_fs::is_present(home, l))
            .map(|l| l.kind)
            .collect();
        if agents.is_empty() {
            agents = layouts
                .iter()
                .filter(|l| l.skill_dirs.contains(&rel))
                .map(|l| l.kind)
                .collect();
        }
        let mut names: Vec<String> = entries
            .flatten()
            .filter_map(|e| e.file_name().into_string().ok())
            .filter(|n| !n.starts_with('.'))
            .take(MAX_OUTSIDE * 4)
            .collect();
        names.sort();
        for name in names {
            if out.len() >= MAX_OUTSIDE {
                break 'dirs;
            }
            let path = dir.join(&name);
            let Ok(meta) = fs::symlink_metadata(&path) else {
                continue;
            };
            if meta.is_dir()
                && rel == ".claude/skills"
                && mixtape_fs::outside::is_claude_non_skill_dir(&name, &path)
            {
                continue;
            }
            let shown = crate::display(home, &path);
            let key =
                mixtape_core::catalog::Keep::key(mixtape_core::catalog::KeepKind::Skill, &shown);
            let raw_item = if meta.file_type().is_symlink() {
                let target = fs::read_link(&path).ok().map(|t| crate::display(home, &t));
                match fs::canonicalize(&path) {
                    Err(_) => OutsideSkill {
                        name,
                        path: shown,
                        kind: OutsideKind::Broken,
                        target,
                        digest: None,
                        key,
                        description: String::new(),
                        agents: agents.clone(),
                        tool_owner: None,
                        has_secret: false,
                        has_scripts: false,
                        has_flags: false,
                        blocked: Some("Broken link".to_owned()),
                    },
                    Ok(resolved) if managed.iter().any(|r| resolved.starts_with(r)) => continue,
                    Ok(resolved) if !resolved.is_dir() => continue,
                    Ok(resolved) => {
                        let tool_owner =
                            match mixtape_fs::outside::place_of(&canon_home, &rules, &resolved) {
                                mixtape_fs::outside::Place::ClaudePlugin
                                | mixtape_fs::outside::Place::CodexSystem => continue,
                                mixtape_fs::outside::Place::Tool(t) => Some(
                                    t.as_deref()
                                        .map(mixtape_fs::outside::format_tool_name)
                                        .filter(|s| !s.is_empty())
                                        .unwrap_or_else(|| "a tool".to_owned()),
                                ),
                                mixtape_fs::outside::Place::Owner => None,
                            };
                        seen.push(resolved.clone());
                        let cached = warm
                            .outside_skill(&resolved, || inspect_outside_folder(&name, &resolved));
                        OutsideSkill {
                            name,
                            path: shown,
                            kind: OutsideKind::Link,
                            target,
                            digest: cached.digest,
                            key,
                            description: cached.description,
                            agents: agents.clone(),
                            tool_owner,
                            has_secret: cached.has_secret,
                            has_scripts: cached.has_scripts,
                            has_flags: cached.has_flags,
                            blocked: cached.blocked,
                        }
                    }
                }
            } else if meta.is_dir() {
                let check_path = canon_home.join(rel).join(&name);
                let ancestor_safe =
                    mixtape_fs::safe_path::check_no_symlinks_along(&canon_home, &check_path, true)
                        .is_ok_and(|ok| ok);
                let cached = if ancestor_safe {
                    seen.push(path.clone());
                    warm.outside_skill(&path, || inspect_outside_folder(&name, &path))
                } else {
                    crate::warm::OutsideSkillCache {
                        blocked: Some(
                            "It sits behind a symlink; Mixtape only reads regular folders"
                                .to_owned(),
                        ),
                        ..crate::warm::OutsideSkillCache::default()
                    }
                };
                OutsideSkill {
                    name,
                    path: shown,
                    kind: OutsideKind::Folder,
                    target: None,
                    digest: cached.digest,
                    key,
                    description: cached.description,
                    agents: agents.clone(),
                    tool_owner: None,
                    has_secret: cached.has_secret,
                    has_scripts: cached.has_scripts,
                    has_flags: cached.has_flags,
                    blocked: cached.blocked,
                }
            } else {
                continue;
            };
            if let Some(clean) = sanitize_outside_skill(raw_item) {
                out.push(clean);
            }
        }
    }
    warm.keep_outside(&seen);
    out
}

/// Whether the Mixtape T3 Code overlay is enabled on this machine, checked cheaply with
/// read-only file lookups (no subprocesses, no sockets, zero side effects): `[t3] overlay`
/// in `client.toml`, a Mixtape loopback `customFrontend` in `~/.t3/userdata/desktop-settings.json`,
/// or the installed overlay user service file.
#[must_use]
pub fn t3_overlay_enabled(home: &Path, t3: &crate::config::T3Config) -> bool {
    if t3.overlay {
        return true;
    }
    let expected_url = format!("http://127.0.0.1:{}", t3.overlay_port);
    let desktop_configured = small_file(&home.join(".t3/userdata/desktop-settings.json"))
        .and_then(|b| serde_json::from_slice::<Value>(&b).ok())
        .and_then(|v| {
            v.get("customFrontend")?
                .get("server")?
                .as_str()
                .map(|s| s.trim_end_matches('/') == expected_url)
        })
        .unwrap_or(false);
    if desktop_configured {
        return true;
    }
    #[cfg(target_os = "macos")]
    let unit = home.join("Library/LaunchAgents/dev.mxtp.t3-overlay.plist");
    #[cfg(not(target_os = "macos"))]
    let unit = home.join(".config/systemd/user/mxtp-t3-overlay.service");
    fs::symlink_metadata(&unit).is_ok_and(|m| m.is_file())
}

/// Zero-decryption, domain-names-only browser discovery for [`mixtape_core::distribution::Report`].
///
/// Strictly respects opt-in privacy gating on both sides: returns an empty list without
/// opening any browser database whenever local cookie source sharing (`[cookies] source = true`)
/// is off OR the hub's cookie policy is disabled / cannot be confirmed enabled. Always excludes
/// the hub's own host, `policy.hard_block_hosts`, custom `Verdict::Revoke` blocklist rules,
/// and the default sensitive-domain blocklist.
#[must_use]
pub fn discovered_cookie_domains(
    paths: &crate::config::Paths,
    config: &crate::config::Config,
) -> Vec<mixtape_core::distribution::DiscoveredCookieDomain> {
    if !config.cookies.source {
        return Vec::new();
    }
    let policy = crate::http::cookie_policy(&config.hub, &config.token, None)
        .ok()
        .flatten();
    discovered_cookie_domains_with_policy(paths, config, policy.as_ref())
}

/// Pure policy-checked helper behind [`discovered_cookie_domains`].
#[must_use]
pub(crate) fn discovered_cookie_domains_with_policy(
    paths: &crate::config::Paths,
    config: &crate::config::Config,
    policy: Option<&mixtape_core::cookies::PolicyAnswer>,
) -> Vec<mixtape_core::distribution::DiscoveredCookieDomain> {
    if !config.cookies.source {
        return Vec::new();
    }
    let Some(policy) = policy.filter(|p| p.enabled) else {
        return Vec::new();
    };
    let mut blocked: Vec<String> = Vec::new();
    if let Some(hub) = crate::cookies::hub_host(&config.hub) {
        blocked.push(hub);
    }
    for host in &policy.hard_block_hosts {
        blocked.push(host.clone());
    }
    for rule in &policy.policy.rules {
        if rule.verdict == mixtape_core::cookies::Verdict::Revoke {
            blocked.push(rule.pattern.clone());
        }
    }
    blocked.sort();
    blocked.dedup();
    let blocked_refs: Vec<&str> = blocked.iter().map(String::as_str).collect();
    crate::cookies::discover::discover_domains(
        &paths.home,
        crate::cookies::discover::Os::here(),
        &blocked_refs,
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::T3Config;

    #[test]
    fn t3_overlay_enabled_checks_config_desktop_settings_and_service_unit() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let off = T3Config::default();
        assert!(!t3_overlay_enabled(home, &off));

        // 1. Enabled in client.toml ([t3] overlay = true).
        let on = T3Config {
            overlay: true,
            ..T3Config::default()
        };
        assert!(t3_overlay_enabled(home, &on));

        // 2. Configured in ~/.t3/userdata/desktop-settings.json pointing at Mixtape's port.
        let userdata = home.join(".t3/userdata");
        fs::create_dir_all(&userdata).unwrap();
        let settings = userdata.join("desktop-settings.json");
        fs::write(
            &settings,
            r#"{"customFrontend":{"server":"https://other.example"}}"#,
        )
        .unwrap();
        assert!(
            !t3_overlay_enabled(home, &off),
            "unrelated customFrontend does not count as Mixtape overlay"
        );
        fs::write(
            &settings,
            format!(
                r#"{{"customFrontend":{{"server":"http://127.0.0.1:{}/"}}}}"#,
                off.overlay_port
            ),
        )
        .unwrap();
        assert!(t3_overlay_enabled(home, &off));
        fs::remove_file(&settings).unwrap();
        assert!(!t3_overlay_enabled(home, &off));

        // 3. Installed user service file.
        #[cfg(target_os = "macos")]
        let unit = home.join("Library/LaunchAgents/dev.mxtp.t3-overlay.plist");
        #[cfg(not(target_os = "macos"))]
        let unit = home.join(".config/systemd/user/mxtp-t3-overlay.service");
        fs::create_dir_all(unit.parent().unwrap()).unwrap();
        fs::write(&unit, "[Unit]\n").unwrap();
        assert!(t3_overlay_enabled(home, &off));
    }

    #[test]
    fn outside_and_harnesses_skip_claude_non_skill_dirs() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let sources_dir = home.join(".local/share/mixtape/sources");
        fs::create_dir_all(sources_dir.join("knowledge")).unwrap();
        fs::create_dir_all(home.join(".claude/skills/mixtape-mcp/.claude-plugin")).unwrap();
        fs::write(
            home.join(".claude/skills/mixtape-mcp/.claude-plugin/plugin.json"),
            r#"{"name":"mixtape-mcp"}"#,
        )
        .unwrap();
        fs::create_dir_all(home.join(".claude/skills/synced")).unwrap();
        fs::write(home.join(".claude/skills/synced/.bucket-test"), "").unwrap();
        fs::create_dir_all(home.join(".claude/skills/real-skill")).unwrap();
        fs::write(
            home.join(".claude/skills/real-skill/SKILL.md"),
            "---\ndescription: real\n---\n",
        )
        .unwrap();

        let out = outside(&home, &[]);
        let names: Vec<&str> = out.iter().map(|s| s.name.as_str()).collect();
        assert_eq!(names, ["real-skill"]);

        let reports = harnesses(&home, &sources_dir, &McpNotes::default());
        let claude = reports
            .iter()
            .find(|r| r.kind == HarnessKind::ClaudeCode)
            .unwrap();
        assert_eq!(claude.skills_outside, 1);
    }

    #[test]
    fn harnesses_reports_timeout_and_advisory_tool_owner_separately_from_hard_blocks() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let sources_dir = home.join(".local/share/mixtape/sources");
        fs::create_dir_all(sources_dir.join("knowledge")).unwrap();
        fs::create_dir_all(home.join(".claude")).unwrap();
        let owner_bin = home.join(".local/bin/agent-signal-guard");
        let tool_script = home.join(".local/share/omarchy/hook.sh");
        fs::write(
            home.join(".claude/settings.json"),
            serde_json::json!({
                "hooks": {
                    "PreToolUse": [
                        {
                            "matcher": "Bash",
                            "hooks": [
                                {
                                    "type": "command",
                                    "command": owner_bin.display().to_string(),
                                    "timeout": 15
                                },
                                {
                                    "type": "command",
                                    "command": tool_script.display().to_string(),
                                    "timeout": 20
                                }
                            ]
                        }
                    ]
                }
            })
            .to_string(),
        )
        .unwrap();

        let reports = harnesses(&home, &sources_dir, &McpNotes::default());
        let claude = reports
            .iter()
            .find(|r| r.kind == HarnessKind::ClaudeCode)
            .unwrap();
        assert_eq!(claude.hooks_outside.len(), 2);
        let guard = claude
            .hooks_outside
            .iter()
            .find(|h| h.command.contains("agent-signal-guard"))
            .unwrap();
        assert_eq!(guard.timeout, Some(15));
        assert_eq!(guard.tool_owner, None);
        assert_eq!(guard.blocked, None);

        let tool = claude
            .hooks_outside
            .iter()
            .find(|h| h.command.contains("omarchy/hook.sh"))
            .unwrap();
        assert_eq!(tool.timeout, Some(20));
        assert_eq!(tool.tool_owner.as_deref(), Some("omarchy"));
        assert_eq!(tool.blocked, None);
    }

    #[test]
    fn harnesses_reports_secret_free_outside_mcp_servers_with_tilde_paths() {
        let fake = "ghp_000000000000000000000000000000000000";
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let sources_dir = home.join(".local/share/mixtape/sources");
        fs::create_dir_all(sources_dir.join("knowledge")).unwrap();
        fs::write(
            home.join(".claude.json"),
            serde_json::json!({
                "mcpServers": {
                    "docs": {
                        "command": format!("{}/bin/docs-mcp", home.display()),
                        "args": ["--root", format!("{}/notes", home.display())],
                        "env": { "MODE": "read" }
                    },
                    "linear": {
                        "type": "http",
                        "url": "https://mcp.linear.app/mcp"
                    },
                    "github": {
                        "command": "gh-mcp",
                        "args": ["--token", fake],
                        "env": { "GITHUB_TOKEN": fake }
                    },
                    "secret-url": {
                        "type": "sse",
                        "url": format!("https://api.example.com/sse?api_key={fake}"),
                        "headers": { "Authorization": format!("Bearer {fake}") }
                    }
                }
            })
            .to_string(),
        )
        .unwrap();

        let reports = harnesses(&home, &sources_dir, &McpNotes::default());
        let claude = reports
            .iter()
            .find(|r| r.kind == HarnessKind::ClaudeCode)
            .unwrap();
        assert_eq!(claude.mcp_outside.len(), 4);
        let serialized = serde_json::to_string(&claude.mcp_outside).unwrap();
        assert!(!serialized.contains(fake), "secret leaked: {serialized}");
        assert!(
            !serialized.contains(&home.display().to_string()),
            "home path leaked: {serialized}"
        );

        let by_name = |n: &str| claude.mcp_outside.iter().find(|m| m.name == n).unwrap();
        let docs = by_name("docs");
        assert!(!docs.has_secrets);
        assert_eq!(docs.command, "~/bin/docs-mcp");
        assert_eq!(docs.args, ["--root", "~/notes"]);
        assert_eq!(docs.env["MODE"], "read");

        let linear = by_name("linear");
        assert!(!linear.has_secrets);
        assert_eq!(linear.url.as_deref(), Some("https://mcp.linear.app/mcp"));

        let github = by_name("github");
        assert!(github.has_secrets);
        assert!(github.command.is_empty() && github.args.is_empty() && github.env.is_empty());
        assert_eq!(github.secret_env_keys, ["GITHUB_TOKEN"]);

        let surl = by_name("secret-url");
        assert!(surl.has_secrets);
        assert_eq!(surl.url.as_deref(), Some("https://api.example.com/sse"));
        assert_eq!(surl.secret_env_keys, ["Authorization"]);
    }

    #[test]
    fn snapshot_report_preserves_outside_skills_missing_requires_and_mcp_notes() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let paths = crate::config::Paths::new(&home);
        let knowledge = paths
            .sources
            .join(key(&mixtape_core::release::SourceId::Knowledge));
        fs::create_dir_all(knowledge.join("skills/ios-tool")).unwrap();
        fs::write(
            knowledge.join("skills/ios-tool/SKILL.md"),
            "---\nname: ios-tool\ndescription: needs missing bin\nrequires:\n  - definitely-missing-cli-xyz\n---\n",
        )
        .unwrap();
        fs::write(
            knowledge.join("mcp.toml"),
            "version = 1\n\n[servers.byhand]\nkind = \"local\"\ncommand = \"byhand-mcp\"\n\n[servers.skipped-srv]\nkind = \"local\"\ncommand = \"skipped-mcp\"\nrequires = [\"/definitely/missing/bin-xyz\"]\n",
        )
        .unwrap();
        let git = |args: &[&str]| {
            let status = std::process::Command::new("git")
                .args(args)
                .current_dir(&knowledge)
                .env("GIT_AUTHOR_NAME", "t")
                .env("GIT_AUTHOR_EMAIL", "t@example.invalid")
                .env("GIT_COMMITTER_NAME", "t")
                .env("GIT_COMMITTER_EMAIL", "t@example.invalid")
                .status()
                .unwrap();
            assert!(status.success(), "git {args:?}");
        };
        git(&["init", "-q"]);
        git(&["add", "."]);
        git(&["commit", "-q", "-m", "seed"]);

        // Outside skill in Claude's skills folder.
        fs::create_dir_all(home.join(".claude/skills/my-outside-skill")).unwrap();
        fs::write(
            home.join(".claude/skills/my-outside-skill/SKILL.md"),
            "---\ndescription: local\n---\n",
        )
        .unwrap();

        // Hand-configured copy of `byhand` plus an outside server `docs` in `~/.claude.json`.
        fs::write(
            home.join(".claude.json"),
            serde_json::json!({
                "mcpServers": {
                    "byhand": { "command": "byhand-mcp" },
                    "docs": { "type": "http", "url": "https://docs.example.com/mcp" }
                }
            })
            .to_string(),
        )
        .unwrap();

        let config = crate::config::Config {
            hub: "https://hub.example.invalid".to_owned(),
            client_id: "c1".to_owned(),
            token: "t1".to_owned(),
            machine: "laptop".to_owned(),
            project_roots: Vec::new(),
            adopt: Vec::new(),
            memory_store: None,
            cookies: crate::config::CookiesConfig::default(),
            artifacts: crate::config::ArtifactsConfig::default(),
            board_remote_actions: false,
        };
        let state = crate::config::State {
            last_applied: Some(7),
            ..crate::config::State::default()
        };

        let report = crate::pass::snapshot_report(&paths, &config, &state, 1234);
        assert_eq!(report.release, Some(7));
        assert!(
            report.outside.iter().any(|s| s.name == "my-outside-skill"),
            "expected outside skill preserved: {:?}",
            report.outside
        );
        assert_eq!(
            report.missing_requires.get("ios-tool"),
            Some(&vec!["definitely-missing-cli-xyz".to_owned()]),
            "expected missing_requires preserved: {:?}",
            report.missing_requires
        );
        assert!(
            report.mcp_skipped.contains(&"skipped-srv".to_owned()),
            "expected mcp_skipped preserved: {:?}",
            report.mcp_skipped
        );
        let claude = report
            .harnesses
            .iter()
            .find(|h| h.kind == HarnessKind::ClaudeCode)
            .unwrap();
        assert!(
            claude.mcp_by_hand.contains(&"byhand".to_owned()),
            "expected mcp_by_hand preserved: {:?}",
            claude.mcp_by_hand
        );
        assert!(
            claude.mcp_outside.iter().any(|m| m.name == "docs"),
            "expected mcp_outside present: {:?}",
            claude.mcp_outside
        );
    }

    #[test]
    fn harnesses_reports_zero_secret_outside_subagents_including_codex_toml() {
        let fake = format!("{}{}", "sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h");
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let sources_dir = home.join(".local/share/mixtape/sources");
        fs::create_dir_all(sources_dir.join("knowledge")).unwrap();
        fs::create_dir_all(home.join(".codex/agents")).unwrap();
        fs::create_dir_all(home.join(".claude/agents")).unwrap();
        fs::write(
            home.join(".codex/agents/rust-reviewer.toml"),
            "name = \"rust-reviewer\"\ndescription = \"Reviews Rust\"\ndeveloper_instructions = \"SECRET_BODY_CANARY_NEVER_REPORTED\"\n",
        )
        .unwrap();
        fs::write(
            home.join(".claude/agents/leaky.md"),
            format!("---\nname: leaky\ndescription: Uses {fake}\n---\nPrompt with {fake}\n"),
        )
        .unwrap();

        let reports = harnesses(&home, &sources_dir, &McpNotes::default());
        let serialized = serde_json::to_string(&reports).unwrap();
        assert!(
            !serialized.contains("SECRET_BODY_CANARY_NEVER_REPORTED"),
            "prompt body leaked in report: {serialized}"
        );
        assert!(
            !serialized.contains(&fake),
            "secret leaked in report: {serialized}"
        );

        let codex = reports
            .iter()
            .find(|r| r.kind == HarnessKind::Codex)
            .unwrap();
        assert_eq!(codex.subagents_outside.len(), 1);
        assert_eq!(codex.subagents_outside[0].name, "rust-reviewer");
        assert_eq!(codex.subagents_outside[0].format, "codex");
        assert_eq!(codex.subagents_outside[0].description, "Reviews Rust");
        assert!(!codex.subagents_outside[0].has_secret);

        let claude = reports
            .iter()
            .find(|r| r.kind == HarnessKind::ClaudeCode)
            .unwrap();
        assert_eq!(claude.subagents_outside.len(), 1);
        assert!(claude.subagents_outside[0].has_secret);
        assert_eq!(claude.subagents_outside[0].description, "");
    }

    #[test]
    fn outside_subagents_by_harness_ignores_unqualified_hub_local_keep() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let knowledge = home.join(".local/share/mixtape/sources/knowledge");
        fs::create_dir_all(knowledge.join("mixtape")).unwrap();
        fs::write(
            knowledge.join("mixtape/placements.toml"),
            "[keep]\nitems = [\"subagent:~/.claude/agents/shared.md\"]\n",
        )
        .unwrap();
        fs::create_dir_all(home.join(".claude/agents")).unwrap();
        fs::write(
            home.join(".claude/agents/shared.md"),
            "---\nname: shared\ndescription: Shared helper\n---\nHelp.\n",
        )
        .unwrap();

        let reported = outside_subagents_by_harness(&home, &knowledge);
        let claude = reported
            .get(&HarnessKind::ClaudeCode)
            .expect("unqualified hub-local keep must not hide remote subagent from reports");
        assert_eq!(claude.len(), 1);
        assert_eq!(claude[0].name, "shared");
        assert_eq!(claude[0].key, "subagent:~/.claude/agents/shared.md");
    }

    #[test]
    fn discovered_cookie_domains_is_empty_when_source_consent_is_off() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let paths = crate::config::Paths::new(&home);
        let chrome_root = crate::cookies::discover::roots(
            mixtape_core::cookies::Browser::Chrome,
            crate::cookies::discover::Os::here(),
        )[0];
        let chrome_dir = home.join(chrome_root).join("Default/Network");
        fs::create_dir_all(&chrome_dir).unwrap();
        let chrome_db = chrome_dir.join("Cookies");
        let sql = "\
CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB);\n\
INSERT INTO cookies VALUES ('.linear.app', '', 'sid', '', X'763131deadbeef');\n\
INSERT INTO cookies VALUES ('.hub.example.org', '', 's', '', X'763131deadbeef');\n\
INSERT INTO cookies VALUES ('.chase.com', '', 'b', '', X'763131deadbeef');\n\
INSERT INTO cookies VALUES ('private.company.com', '', 'c', '', X'763131deadbeef');\n\
INSERT INTO cookies VALUES ('mycreditunion.example', '', 'm', '', X'763131deadbeef');";
        let Ok(out) = std::process::Command::new("sqlite3")
            .arg(&chrome_db)
            .arg(sql)
            .output()
        else {
            return;
        };
        assert!(out.status.success());

        let mut cfg = crate::config::Config {
            hub: "https://hub.example.org".into(),
            client_id: "c1".into(),
            token: "t1".into(),
            machine: "laptop".into(),
            adopt: Vec::new(),
            project_roots: Vec::new(),
            memory_store: None,
            cookies: crate::config::CookiesConfig::default(),
            artifacts: crate::config::ArtifactsConfig::default(),
            board_remote_actions: false,
        };
        let mut policy = mixtape_core::cookies::PolicyAnswer {
            protocol: 1,
            enabled: true,
            role: mixtape_core::cookies::Role::Source,
            browser: None,
            policy: mixtape_core::cookies::Policy {
                version: 1,
                mode: mixtape_core::cookies::Mode::Allowlist,
                rules: vec![
                    mixtape_core::cookies::Rule {
                        pattern: "private.company.com".into(),
                        verdict: mixtape_core::cookies::Verdict::Revoke,
                    },
                    mixtape_core::cookies::Rule {
                        pattern: "mycreditunion.example".into(),
                        verdict: mixtape_core::cookies::Verdict::Revoke,
                    },
                ],
                revoked: Vec::new(),
            },
            hard_block_hosts: vec!["hub.example.org".into()],
            hard_block_names: Vec::new(),
        };
        // Off locally -> zero data reported.
        assert_eq!(
            discovered_cookie_domains_with_policy(&paths, &cfg, Some(&policy)),
            []
        );

        // Enabled locally, but policy missing/unconfirmed or disabled on hub -> zero data reported.
        cfg.cookies.source = true;
        assert_eq!(
            discovered_cookie_domains_with_policy(&paths, &cfg, None),
            []
        );
        policy.enabled = false;
        assert_eq!(
            discovered_cookie_domains_with_policy(&paths, &cfg, Some(&policy)),
            []
        );

        // Both local source consent AND hub Cookie Sync enabled -> only clean non-hub,
        // non-sensitive, non-custom-blocklisted domains (blocked subdomains never collapse).
        policy.enabled = true;
        let found = discovered_cookie_domains_with_policy(&paths, &cfg, Some(&policy));
        assert_eq!(found.len(), 1);
        assert_eq!(found[0].domain, "linear.app");
        assert_eq!(
            found[0].browsers,
            vec![mixtape_core::cookies::Browser::Chrome]
        );
    }
}
