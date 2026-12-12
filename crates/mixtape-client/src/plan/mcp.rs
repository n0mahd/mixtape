//! MCP servers: each present harness's own MCP file, and for Claude Code the plugin folder
//! Mixtape owns (decision 0055). Deciding is `mixtape_harness::mcp`'s; this reads the files.

use std::cell::RefCell;
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::rc::Rc;

use mixtape_core::catalog::mcp::{GatewayMode, LocalServer, expand_home, paths_named};
use mixtape_core::catalog::mcp_gateway::GatewayServer;
use mixtape_core::kernel::{HarnessKind, Slug};
use mixtape_harness::mcp::{
    CLAUDE_PLUGIN_DIR, ClaudePlugin, Known, McpEntry, PLUGIN_FILES, claude_plugin,
    claude_user_servers, fingerprint, is_mixtape_plugin, managed_servers, managed_servers_known,
    mcp_config, opencode_servers, reads_token_file, render_mcp_known,
};
use mixtape_harness::{Change, Layout};

use super::{Action, MAX_FILE, Plan, Said, Step};

/// Why a config file wasn't read.
enum ConfigError {
    Link,
    NotSmallFile,
    Io(io::Error),
}

/// A file's bytes, None when it is missing. Links, folders and files over 1 MiB aren't read.
fn read_config(path: &Path) -> Result<Option<Vec<u8>>, ConfigError> {
    match fs::symlink_metadata(path) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(e) => Err(ConfigError::Io(e)),
        Ok(m) if m.file_type().is_symlink() => Err(ConfigError::Link),
        Ok(m) if !m.is_file() || m.len() > MAX_FILE => Err(ConfigError::NotSmallFile),
        Ok(_) => fs::read(path).map(Some).map_err(ConfigError::Io),
    }
}

/// mxtp's record of the Codex servers it wrote, under the home: Codex drops Mixtape's
/// comment marks when it rewrites its config, so the record says which tables are Mixtape's.
pub const CODEX_RECORD: &str = ".local/state/mixtape-client/codex-mcp.json";

/// mxtp's record of the T3 Code servers it wrote, under the home: T3 Code validates and
/// rewrites `~/.t3/userdata/settings.json` with its own schema, so Mixtape adds no foreign
/// keys there and tracks ownership via fingerprints here.
pub const T3_RECORD: &str = ".local/state/mixtape-client/t3-mcp.json";

/// mxtp's record of the Claude Desktop servers it wrote, under the home: Claude Desktop
/// rewrites `claude_desktop_config.json` itself, so Mixtape adds no foreign keys there
/// and tracks ownership via fingerprints here.
pub const CLAUDE_DESKTOP_RECORD: &str = ".local/state/mixtape-client/claude-desktop-mcp.json";

/// The state file holding Mixtape's fingerprint record for `kind`, when it uses one.
#[must_use]
pub const fn record_path(kind: HarnessKind) -> Option<&'static str> {
    match kind {
        HarnessKind::Codex => Some(CODEX_RECORD),
        HarnessKind::T3 => Some(T3_RECORD),
        HarnessKind::ClaudeDesktop => Some(CLAUDE_DESKTOP_RECORD),
        _ => None,
    }
}

/// The record as read; a missing or unreadable one is empty.
fn read_known(home: &Path, rel: &str) -> (Option<Vec<u8>>, Known) {
    let bytes = read_config(&home.join(rel)).ok().flatten();
    let known = bytes
        .as_deref()
        .and_then(|b| serde_json::from_slice(b).ok())
        .unwrap_or_default();
    (bytes, known)
}

/// The record after this run: each server Mixtape now has in the file, with what it wrote
/// before (a few, in case a write failed) and what it writes now.
fn next_known(
    old: &Known,
    entries: &[McpEntry],
    hand_made: &[String],
    leave: &BTreeSet<String>,
) -> Known {
    let mut next = Known::new();
    for e in entries
        .iter()
        .filter(|e| !hand_made.iter().any(|h| h == e.name.as_str()))
    {
        let now = fingerprint(e);
        let mut fps = old.get(e.name.as_str()).cloned().unwrap_or_default();
        fps.remove(&now);
        let mut fps: BTreeSet<String> = fps.into_iter().take(3).collect();
        fps.insert(now);
        next.insert(e.name.to_string(), fps);
    }
    for name in leave {
        if let Some(fps) = old.get(name) {
            next.insert(name.clone(), fps.clone());
        }
    }
    next
}

/// "adds notes; removes cua", from the names Mixtape had in a file and will have after.
fn detail(before: &[String], after: &[String], edits_in_place: bool) -> String {
    let list = |names: Vec<&String>| {
        names
            .iter()
            .map(|n| n.as_str())
            .collect::<Vec<_>>()
            .join(", ")
    };
    let added: Vec<&String> = after.iter().filter(|n| !before.contains(n)).collect();
    let removed: Vec<&String> = before.iter().filter(|n| !after.contains(n)).collect();
    let mut parts = Vec::new();
    if edits_in_place {
        parts.push("edits the file in place".to_owned());
    }
    if !added.is_empty() {
        parts.push(format!("adds {}", list(added)));
    }
    if !removed.is_empty() {
        parts.push(format!("removes {}", list(removed)));
    }
    parts.join("; ")
}
use crate::desired::McpDesired;
use crate::display;

/// Claude Code's own config, read only for servers set up there by hand.
const CLAUDE_JSON: &str = ".claude.json";
/// `OpenCode`'s other global config, read only for the same reason.
const OPENCODE_JSON: &str = ".config/opencode/opencode.json";

/// The server with `~/` and `$HOME/` expanded to this login's home.
fn resolve(s: &LocalServer, home: &str) -> McpEntry {
    McpEntry {
        name: s.name.clone(),
        command: expand_home(&s.command, home),
        args: s.args.iter().map(|a| expand_home(a, home)).collect(),
        env: s
            .env
            .iter()
            .map(|(k, v)| (k.clone(), expand_home(v, home)))
            .collect(),
        gateway: None,
    }
}

/// What a step found when `edit_config` ran it, read back by [`finish`].
#[derive(Default)]
struct Found {
    ran: bool,
    hand_made: Vec<String>,
}

/// One agent's MCP file, planned as a step; [`finish`] reports what it found.
pub(super) struct Pending {
    kind: HarnessKind,
    shown: String,
    entries: Vec<McpEntry>,
    leave: BTreeSet<String>,
    known: Known,
    record_bytes: Option<Vec<u8>>,
    found: Rc<RefCell<Found>>,
}

/// Plans Claude Code's plugin now, and returns a step for every other present agent's MCP
/// file, to run with whatever else Mixtape writes in that file (its skill switches).
pub(super) fn plan(
    plan: &mut Plan,
    home: &Path,
    harnesses: &[&Layout],
    desired: &McpDesired,
    unpinned: &mixtape_fs::mcp::Unpinned,
) -> (BTreeMap<PathBuf, Step>, Vec<Pending>) {
    let home_str = home.to_string_lossy();
    let usable: Vec<&LocalServer> = desired
        .servers
        .iter()
        .filter(|s| {
            // A local server scoped to other machines is skipped silently: not installed,
            // and never emits missing-requires conflicts for machines it doesn't target.
            if !s.allows_machine(&desired.machine) {
                return false;
            }
            // A server whose `requires` path is missing here isn't set up on this machine.
            let missing = s
                .requires
                .iter()
                .any(|r| {
                    crate::fsx::missing_here(
                        Path::new(&expand_home(r, &home_str)),
                        crate::fsx::Need::Exists,
                    )
                    .is_some()
                });
            if missing {
                // The path isn't repeated: a report is no place for what an entry holds.
                // When the owner explicitly pinned this server to this machine via
                // `machines = [...]`, a missing `requires` path is an actionable issue;
                // when unscoped (`machines = None`), it's an expected skip on machines
                // that don't have the tool installed.
                if s.machines.is_some() {
                    plan.conflicts.push(format!(
                        "MCP server {} is pinned to this machine, but a path it requires is missing",
                        s.name
                    ));
                } else {
                    plan.conflicts.push(format!(
                        "MCP server {} isn't set up on this machine: a path it requires is missing",
                        s.name
                    ));
                }
                plan.mcp.skipped.insert(s.name.to_string());
                return false;
            }
            // What runs must be what the owner checked, and files in a repo can change
            // without that showing: slice 1 runs nothing from Mixtape's copies or any
            // checkout of the knowledge or public skills repo.
            let from_repo = unpinned.holds(&paths_named(s, &home_str));
            if from_repo {
                plan.conflicts.push(format!(
                    "MCP server {} refused: machines can't run MCP servers from a repo yet; install its files on the machine and point to them there",
                    s.name
                ));
                plan.mcp.skipped.insert(s.name.to_string());
                return false;
            }
            true
        })
        .collect();
    let mut steps = BTreeMap::new();
    let mut pending = Vec::new();
    for layout in harnesses {
        let kind = layout.kind;
        let Some(file) = mcp_config(kind) else {
            continue;
        };
        let mut entries: Vec<McpEntry> = usable
            .iter()
            .filter(|s| s.wants(kind))
            .map(|s| resolve(s, &home_str))
            .collect();
        append_gateway_entries(home, kind, desired, &mut entries);
        if kind == HarnessKind::ClaudeCode {
            claude(plan, home, &entries);
        } else {
            let path = home.join(file);
            // Without a token, gateway entries written before stay as they are.
            let mut leave = desired.skipped.clone();
            if desired.access.is_none() {
                leave.insert(mixtape_core::catalog::mcp::BUILTIN_SERVER.to_owned());
                leave.insert(mixtape_core::catalog::mcp::UNIFIED_GATEWAY_ENTRY.to_owned());
                leave.extend(desired.gateway.iter().map(|s| s.name.to_string()));
            }
            let (step, p) = harness_step(plan, home, kind, &path, entries.clone(), &leave);
            steps.insert(path, step);
            pending.push(p);

            if kind == HarnessKind::Antigravity {
                for config_dir in mixtape_fs::t3_antigravity_config_dirs(home) {
                    if !mixtape_fs::verify_t3_antigravity_config_dir(home, &config_dir) {
                        continue;
                    }
                    let profile_mcp = config_dir.join("mcp_config.json");
                    if mixtape_fs::symlink_points_to_global(
                        home,
                        &profile_mcp,
                        ".gemini/config/mcp_config.json",
                    ) {
                        continue;
                    }
                    // Only reconcile `<hash>/config/mcp_config.json` when it already exists
                    // (regular file, or foreign symlink so `edit_config` emits the standard
                    // conflict). When absent, leave it absent so T3 Code's
                    // `linkAntigravityUserConfig` can symlink it to `~/.gemini/config/mcp_config.json`
                    // on next launch.
                    if fs::symlink_metadata(&profile_mcp).is_err() {
                        continue;
                    }
                    let (p_step, p_pending) =
                        harness_step(plan, home, kind, &profile_mcp, entries.clone(), &leave);
                    steps.insert(profile_mcp, p_step);
                    pending.push(p_pending);
                }
            }
        }
    }
    (steps, pending)
}

/// The step that renders one agent's MCP file.
fn harness_step(
    plan: &mut Plan,
    home: &Path,
    kind: HarnessKind,
    config: &Path,
    mut entries: Vec<McpEntry>,
    leave: &BTreeSet<String>,
) -> (Step, Pending) {
    let shown = display(home, config);
    if kind == HarnessKind::OpenCode {
        // OpenCode merges its `.json` with the `.jsonc` Mixtape writes; a server the owner
        // set up there stays theirs.
        let other = home.join(OPENCODE_JSON);
        if let Ok(Some(bytes)) = read_config(&other) {
            let theirs = opencode_servers(&bytes);
            entries.retain(|e| {
                let by_hand = theirs.iter().any(|n| n == e.name.as_str());
                if by_hand {
                    plan.conflicts
                        .push(by_hand_message(e.name.as_str(), &display(home, &other)));
                    plan.mcp
                        .by_hand
                        .entry(kind)
                        .or_default()
                        .insert(e.name.to_string());
                }
                !by_hand
            });
        }
    }
    let (record_bytes, known) =
        record_path(kind).map_or_else(|| (None, Known::new()), |rel| read_known(home, rel));
    let found = Rc::new(RefCell::new(Found::default()));
    let said = Rc::new(RefCell::new(Said::default()));
    let render = {
        let (entries, leave, known) = (entries.clone(), leave.clone(), known.clone());
        let (found, said) = (Rc::clone(&found), Rc::clone(&said));
        Box::new(move |current: Option<&[u8]>| {
            let out = render_mcp_known(kind, current, &entries, &leave, &known)?;
            let next = next_known(&known, &entries, &out.hand_made, &leave);
            let had = current.map_or_else(Vec::new, |b| managed_servers_known(kind, b, &known));
            let now = match &out.change {
                Change::Write(b) => managed_servers_known(kind, b, &next),
                Change::Remove => Vec::new(),
                Change::Unchanged => had.clone(),
            };
            *said.borrow_mut() = Said {
                detail: detail(&had, &now, current.is_some()),
                // Mixtape's first edit of a file of the agent's own: keep a copy first.
                keep: current.is_some() && had.is_empty(),
            };
            *found.borrow_mut() = Found {
                ran: true,
                hand_made: out.hand_made,
            };
            Ok(out.change)
        })
    };
    let step = Step {
        what: "MCP servers",
        wanted: !entries.is_empty(),
        rerenders: matches!(
            kind,
            HarnessKind::Pi
                | HarnessKind::Antigravity
                | HarnessKind::T3
                | HarnessKind::ClaudeDesktop
        ),
        render,
        replaces: None,
        said: Some(said),
    };
    let pending = Pending {
        kind,
        shown,
        entries,
        leave: leave.clone(),
        known,
        record_bytes,
        found,
    };
    (step, pending)
}

/// After the steps ran: servers set up by hand, and mxtp's record of Codex's.
pub(super) fn finish(plan: &mut Plan, home: &Path, pending: Vec<Pending>) {
    for p in pending {
        let found = p.found.borrow();
        if !found.ran {
            continue;
        }
        for name in &found.hand_made {
            plan.conflicts.push(by_hand_message(name, &p.shown));
            plan.mcp
                .by_hand
                .entry(p.kind)
                .or_default()
                .insert(name.clone());
        }
        let Some(record_rel) = record_path(p.kind) else {
            continue;
        };
        let next = next_known(&p.known, &p.entries, &found.hand_made, &p.leave);
        if next != p.known {
            let path = home.join(record_rel);
            plan.ensure_dir(path.parent().unwrap_or(home));
            let mut bytes = serde_json::to_vec_pretty(&next).unwrap_or_default();
            bytes.push(b'\n');
            let why = match p.kind {
                HarnessKind::T3 => "remember which T3 Code MCP servers are Mixtape's",
                HarnessKind::ClaudeDesktop => {
                    "remember which Claude Desktop MCP servers are Mixtape's"
                }
                _ => "remember which Codex MCP servers are Mixtape's",
            };
            plan.actions.push(Action::WriteFile {
                path,
                was: p.record_bytes.clone(),
                bytes,
                why,
                keep: false,
                reformats: false,
                replaces: Vec::new(),
                detail: String::new(),
                mode: None,
            });
        }
    }
}

fn by_hand_message(name: &str, shown: &str) -> String {
    format!(
        "MCP server {name} is set up by hand in {shown}, so Mixtape left it alone; remove it there to let Mixtape manage it"
    )
}

/// What the plugin folder holds now, if it is Mixtape's: (manifest, `.mcp.json`, only
/// Mixtape's files in it). Err: it isn't Mixtape's, in words.
type PluginNow = (Option<Vec<u8>>, Option<Vec<u8>>, bool);

fn names_in(dir: &Path) -> io::Result<BTreeSet<String>> {
    fs::read_dir(dir)?
        .map(|e| e.map(|e| e.file_name().to_string_lossy().into_owned()))
        .collect()
}

fn read_plugin(dir: &Path) -> Result<PluginNow, String> {
    match fs::symlink_metadata(dir) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok((None, None, true)),
        Err(e) => return Err(format!("can't be read: {e}")),
        Ok(m) if !m.is_dir() => return Err("isn't a folder Mixtape made".to_owned()),
        Ok(_) => {}
    }
    let not_ours = || "isn't Mixtape's (no Mixtape plugin.json in it)".to_owned();
    let manifest_dir = dir.join(".claude-plugin");
    if !fs::symlink_metadata(&manifest_dir).is_ok_and(|m| m.is_dir()) {
        return Err(not_ours());
    }
    let manifest = match read_config(&dir.join(PLUGIN_FILES[0])) {
        Ok(Some(b)) if is_mixtape_plugin(&b) => b,
        Ok(_) | Err(_) => return Err(not_ours()),
    };
    let servers = read_config(&dir.join(PLUGIN_FILES[1])).map_err(|e| match e {
        ConfigError::Io(e) => format!("can't be read: {e}"),
        _ => ".mcp.json in it isn't a small regular file".to_owned(),
    })?;
    let top = names_in(dir).map_err(|e| format!("can't be read: {e}"))?;
    let inner = names_in(&manifest_dir).map_err(|e| format!("can't be read: {e}"))?;
    let only_ours = top
        .iter()
        .all(|n| n == ".claude-plugin" || n == ".mcp.json")
        && inner.iter().all(|n| n == "plugin.json");
    Ok((Some(manifest), servers, only_ours))
}

/// Claude Code: the plugin folder, plus a check of `~/.claude.json` (never written).
fn claude(plan: &mut Plan, home: &Path, entries: &[McpEntry]) {
    let dir = home.join(CLAUDE_PLUGIN_DIR);
    let shown = display(home, &dir);
    if let Some(skills) = dir.parent()
        && fs::symlink_metadata(skills).is_ok_and(|m| m.file_type().is_symlink())
    {
        if !entries.is_empty() {
            plan.conflicts.push(format!(
                "{} is a link to another folder, so Mixtape didn't add its MCP plugin there",
                display(home, skills)
            ));
        }
        return;
    }
    let (manifest, servers, only_ours) = match read_plugin(&dir) {
        Ok(now) => now,
        Err(why) => {
            if !entries.is_empty() {
                plan.conflicts.push(format!(
                    "{shown} {why}, so Mixtape didn't write Claude Code's MCP servers there"
                ));
            }
            return;
        }
    };
    if let Ok(Some(bytes)) = read_config(&home.join(CLAUDE_JSON)) {
        let theirs = claude_user_servers(&bytes);
        for e in entries.iter().filter(|e| theirs.contains(e.name.as_str())) {
            plan.conflicts.push(format!(
                "{} is also set up by hand in Claude Code; remove it there to avoid duplicates",
                e.name
            ));
            plan.mcp
                .by_hand
                .entry(HarnessKind::ClaudeCode)
                .or_default()
                .insert(e.name.to_string());
        }
    }
    let why = "Mixtape's MCP plugin for Claude Code";
    match claude_plugin(manifest.as_deref(), servers.as_deref(), entries) {
        Ok(ClaudePlugin::Unchanged) => {}
        Ok(ClaudePlugin::Write {
            manifest: new_manifest,
            servers: new_servers,
        }) => {
            plan.ensure_dir(&dir.join(".claude-plugin"));
            let had = servers
                .as_deref()
                .map_or_else(Vec::new, |b| managed_servers(HarnessKind::ClaudeCode, b));
            let now = new_servers.as_deref().map_or_else(
                || had.clone(),
                |b| managed_servers(HarnessKind::ClaudeCode, b),
            );
            let olds = [manifest.clone(), servers.clone()];
            for ((rel, bytes), old) in PLUGIN_FILES
                .iter()
                .zip([new_manifest, new_servers])
                .zip(olds)
            {
                if let Some(bytes) = bytes {
                    let detail = if *rel == PLUGIN_FILES[1] {
                        detail(&had, &now, false)
                    } else {
                        String::new()
                    };
                    plan.actions.push(Action::WriteFile {
                        path: dir.join(rel),
                        was: old,
                        bytes,
                        why,
                        keep: false,
                        reformats: false,
                        replaces: Vec::new(),
                        detail,
                        mode: None,
                    });
                }
            }
        }
        Ok(ClaudePlugin::Remove) if !only_ours => plan.conflicts.push(format!(
            "{shown} holds files Mixtape didn't write, so it was left in place"
        )),
        Ok(ClaudePlugin::Remove) => {
            remove_plugin(plan, dir, manifest.as_deref(), servers.as_deref());
        }
        Err(e) => plan.conflicts.push(format!("{shown} was left alone: {e}")),
    }
}

/// Removes Mixtape's plugin folder: its two files, then the folders, each step re-checked.
fn remove_plugin(plan: &mut Plan, dir: PathBuf, manifest: Option<&[u8]>, servers: Option<&[u8]>) {
    let why = "no MCP server is meant for Claude Code";
    if let Some(servers) = servers {
        plan.actions.push(Action::RemoveFile {
            path: dir.join(PLUGIN_FILES[1]),
            was: servers.to_vec(),
            keep: false,
        });
    }
    if let Some(manifest) = manifest {
        plan.actions.push(Action::RemoveFile {
            path: dir.join(PLUGIN_FILES[0]),
            was: manifest.to_vec(),
            keep: false,
        });
    }
    plan.actions.push(Action::RemoveDir {
        path: dir.join(".claude-plugin"),
        why,
    });
    plan.actions.push(Action::RemoveDir { path: dir, why });
}

/// Appends built-in `mixtape` and hub/remote gateway entries for `kind`.
fn append_gateway_entries(
    home: &Path,
    kind: HarnessKind,
    desired: &McpDesired,
    entries: &mut Vec<McpEntry>,
) {
    let Some(access) = &desired.access else {
        return;
    };
    let allowed_gateway: Vec<&GatewayServer> = desired
        .gateway
        .iter()
        .filter(|s| s.wants(kind) && s.allows_machine(&desired.machine))
        .collect();
    let builtin = mixtape_core::catalog::mcp::BUILTIN_SERVER;
    let unified = mixtape_core::catalog::mcp::UNIFIED_GATEWAY_ENTRY;
    let meta = mixtape_core::catalog::mcp::META_SERVER;
    if reads_token_file(kind) {
        if !entries.iter().any(|e| e.name.as_str() == builtin) {
            entries.push(McpEntry::builtin_mixtape(access.reference(builtin)));
        }
        match desired.gateway_mode {
            GatewayMode::PerServer => {
                entries.extend(
                    allowed_gateway.iter().map(|s| {
                        McpEntry::gateway(s.name.clone(), access.reference(s.name.as_str()))
                    }),
                );
            }
            GatewayMode::Unified => {
                if !allowed_gateway.is_empty()
                    && !entries.iter().any(|e| e.name.as_str() == unified)
                {
                    let slug =
                        Slug::new(unified).expect("unified gateway entry name is a valid slug");
                    entries.push(McpEntry::gateway(slug, access.reference(meta)));
                }
            }
        }
    } else if kind == HarnessKind::ClaudeDesktop
        && let Some(proxy_bin) = proxy_command(home)
    {
        if !entries.iter().any(|e| e.name.as_str() == builtin) {
            entries.push(stdio_bridge_entry(builtin, None, &proxy_bin));
        }
        match desired.gateway_mode {
            GatewayMode::PerServer => {
                for s in &allowed_gateway {
                    if !entries.iter().any(|e| e.name == s.name) {
                        entries.push(stdio_bridge_entry(
                            s.name.as_str(),
                            Some(s.name.as_str()),
                            &proxy_bin,
                        ));
                    }
                }
            }
            GatewayMode::Unified => {
                if !allowed_gateway.is_empty()
                    && !entries.iter().any(|e| e.name.as_str() == unified)
                {
                    entries.push(stdio_bridge_entry(unified, Some(meta), &proxy_bin));
                }
            }
        }
    } else if desired.gateway_mode == GatewayMode::Unified
        && let Some(proxy_bin) = proxy_command(home)
    {
        if !entries.iter().any(|e| e.name.as_str() == builtin) {
            entries.push(proxy_entry(builtin, builtin, &proxy_bin));
        }
        if !allowed_gateway.is_empty() && !entries.iter().any(|e| e.name.as_str() == unified) {
            entries.push(proxy_entry(unified, meta, &proxy_bin));
        }
    }
}

/// Path to this login's installed `mxtp` binary for `mcp-stdio` / `mcp-proxy`, when present.
/// Prefers `~/.local/bin/mxtp` (repointed by signed self-update), then falls back to the
/// running executable when it is an installed `mxtp` binary (e.g. Homebrew on macOS).
fn proxy_command(home: &Path) -> Option<String> {
    let bin = home.join(".local/bin/mxtp");
    if bin.is_file() {
        return Some(bin.to_string_lossy().into_owned());
    }
    let exe = std::env::current_exe().ok()?;
    let is_mxtp = exe.file_name().and_then(|n| n.to_str()) == Some("mxtp");
    (is_mxtp && exe.is_file()).then(|| exe.to_string_lossy().into_owned())
}

/// A stdio MCP entry bridging Claude Desktop to `<hub>/gateway/<target>` via `mxtp mcp-stdio`.
fn stdio_bridge_entry(name: &str, server: Option<&str>, bin: &str) -> McpEntry {
    let args = match server {
        None => vec!["mcp-stdio".to_owned()],
        Some(target) => vec![
            "mcp-stdio".to_owned(),
            "--server".to_owned(),
            target.to_owned(),
        ],
    };
    McpEntry {
        name: Slug::new(name).expect("stdio bridge entry name is a valid slug"),
        command: bin.to_owned(),
        args,
        env: BTreeMap::new(),
        gateway: None,
    }
}

/// A stdio MCP entry bridging a harness without token-file support to `<hub>/gateway/<target>`.
fn proxy_entry(name: &str, target: &str, proxy_bin: &str) -> McpEntry {
    McpEntry {
        name: Slug::new(name).expect("proxy entry name is a valid slug"),
        command: proxy_bin.to_owned(),
        args: vec!["mcp-proxy".to_owned(), target.to_owned()],
        env: BTreeMap::new(),
        gateway: None,
    }
}

#[cfg(test)]
mod unified_tests {
    use super::*;
    use crate::desired::McpDesired;
    use crate::gateway::Access;
    use mixtape_core::catalog::mcp_gateway::GatewayServer;
    use mixtape_harness::Layout;

    fn remote(name: &str) -> GatewayServer {
        let toml = format!(
            "version = 1\n[servers.{name}]\nkind = \"remote\"\nurl = \"https://example.invalid/mcp\"\nkey = \"{name}\"\n"
        );
        mixtape_fs::mcp::parse_mcp(&toml)
            .unwrap()
            .gateway
            .pop()
            .unwrap()
    }

    fn render_text(steps: &BTreeMap<PathBuf, Step>, path: &Path) -> String {
        let step = steps.get(path).expect("step for harness");
        match (step.render)(None).expect("render") {
            Change::Write(bytes) => String::from_utf8_lossy(&bytes).into_owned(),
            other => panic!("expected Change::Write, got {other:?}"),
        }
    }

    #[test]
    fn unified_mode_wires_single_gateway_all_and_proxy_for_codex_and_antigravity() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        fs::create_dir_all(home.join(".local/bin")).unwrap();
        let bin = home.join(".local/bin/mxtp");
        fs::write(&bin, b"#!/bin/sh\n").unwrap();
        let refs: Vec<&Layout> = mixtape_harness::layouts()
            .iter()
            .filter(|l| {
                matches!(
                    l.kind,
                    HarnessKind::ClaudeCode
                        | HarnessKind::Pi
                        | HarnessKind::Codex
                        | HarnessKind::Antigravity
                        | HarnessKind::T3
                )
            })
            .collect();
        let desired = McpDesired {
            gateway_mode: GatewayMode::Unified,
            servers: Vec::new(),
            gateway: vec![remote("email"), remote("fantasy")],
            skipped: BTreeSet::new(),
            access: Some(Access {
                base: "https://hub.example/gateway/".to_owned(),
                dir: home.join(".local/state/mixtape-client/gateway"),
            }),
            machine: "laptop".to_owned(),
        };
        let mut p = Plan::default();
        let (steps, _) = super::plan(
            &mut p,
            home,
            &refs,
            &desired,
            &mixtape_fs::mcp::Unpinned::default(),
        );
        // Claude plugin writes mixtape + mixtape-gateway (/gateway/all), NOT individual servers.
        let claude_bytes = p
            .actions
            .iter()
            .find_map(|a| match a {
                Action::WriteFile { path, bytes, .. } if path.ends_with(".mcp.json") => {
                    Some(String::from_utf8_lossy(bytes).into_owned())
                }
                _ => None,
            })
            .expect("claude .mcp.json");
        assert!(claude_bytes.contains("/gateway/mixtape"), "{claude_bytes}");
        assert!(claude_bytes.contains("/gateway/all"), "{claude_bytes}");
        assert!(!claude_bytes.contains("/gateway/email"), "{claude_bytes}");
        assert!(!claude_bytes.contains("/gateway/fantasy"), "{claude_bytes}");

        // Pi gets mixtape + mixtape-gateway (/gateway/all).
        let pi_bytes = render_text(&steps, &home.join(".pi/agent/mcp.json"));
        assert!(pi_bytes.contains("/gateway/all"), "{pi_bytes}");
        assert!(!pi_bytes.contains("/gateway/email"), "{pi_bytes}");

        // Codex gets stdio mxtp mcp-proxy mixtape + mxtp mcp-proxy all.
        let codex_bytes = render_text(&steps, &home.join(".codex/config.toml"));
        assert!(
            codex_bytes.contains("[mcp_servers.mixtape]"),
            "{codex_bytes}"
        );
        assert!(
            codex_bytes.contains("[mcp_servers.mixtape-gateway]"),
            "{codex_bytes}"
        );
        assert!(
            codex_bytes.contains("\"mcp-proxy\", \"all\""),
            "{codex_bytes}"
        );

        // Antigravity gets stdio mxtp mcp-proxy mixtape + mxtp mcp-proxy all.
        let ag_bytes = render_text(&steps, &home.join(".gemini/config/mcp_config.json"));
        assert!(ag_bytes.contains("\"mixtape-gateway\""), "{ag_bytes}");
        assert!(ag_bytes.contains("\"mcp-proxy\""), "{ag_bytes}");
        assert!(ag_bytes.contains("\"all\""), "{ag_bytes}");

        // T3 Code gets stdio mxtp mcp-proxy mixtape + mxtp mcp-proxy all in T3's transport shape.
        let t3_bytes = render_text(&steps, &home.join(".t3/userdata/settings.json"));
        let t3_json: serde_json::Value = serde_json::from_str(&t3_bytes).unwrap();
        assert!(t3_json.get("mixtape:mcpServers").is_none(), "{t3_bytes}");
        assert_eq!(
            t3_json["mcpServers"]["mixtape"]["transport"]["args"],
            serde_json::json!(["mcp-proxy", "mixtape"])
        );
        assert_eq!(
            t3_json["mcpServers"]["mixtape-gateway"]["transport"]["args"],
            serde_json::json!(["mcp-proxy", "all"])
        );
    }

    #[test]
    fn local_server_scoped_to_another_machine_is_skipped_without_requires_conflict() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let refs: Vec<&Layout> = mixtape_harness::layouts()
            .iter()
            .filter(|l| matches!(l.kind, HarnessKind::Codex | HarnessKind::ClaudeCode))
            .collect();
        let toml = concat!(
            "version = 1\n",
            "[servers.cua-driver]\n",
            "kind = \"local\"\n",
            "command = \"~/.local/bin/cua-driver\"\n",
            "requires = [\"~/.local/bin/cua-driver\"]\n",
            "machines = [\"macbook\"]\n",
        );
        let parsed = mixtape_fs::mcp::parse_mcp(toml).unwrap();
        assert_eq!(parsed.servers.len(), 1);

        // On another machine where ~/.local/bin/cua-driver does NOT exist:
        // silently skipped (not installed, zero conflicts, not in mcp.skipped).
        let other_desired = McpDesired {
            gateway_mode: GatewayMode::PerServer,
            servers: parsed.servers.clone(),
            gateway: Vec::new(),
            skipped: BTreeSet::new(),
            access: None,
            machine: "linux-box".to_owned(),
        };
        let mut p_other = Plan::default();
        let (steps_other, _) = super::plan(
            &mut p_other,
            home,
            &refs,
            &other_desired,
            &mixtape_fs::mcp::Unpinned::default(),
        );
        assert!(p_other.conflicts.is_empty(), "{:?}", p_other.conflicts);
        assert!(p_other.mcp.skipped.is_empty(), "{:?}", p_other.mcp.skipped);
        assert!(p_other.actions.is_empty(), "{:?}", p_other.actions);
        let codex_step = steps_other.get(&home.join(".codex/config.toml")).unwrap();
        assert!(!codex_step.wanted);

        // On the matching machine (case-insensitive) when the required binary IS missing:
        // emits the pinned-machine missing-requires conflict.
        let matching_missing = McpDesired {
            machine: "MacBook".to_owned(),
            ..other_desired.clone()
        };
        let mut p_missing = Plan::default();
        let _ = super::plan(
            &mut p_missing,
            home,
            &refs,
            &matching_missing,
            &mixtape_fs::mcp::Unpinned::default(),
        );
        assert_eq!(
            p_missing.conflicts,
            vec![
                "MCP server cua-driver is pinned to this machine, but a path it requires is missing"
            ]
        );
        assert!(p_missing.mcp.skipped.contains("cua-driver"));

        // On the matching machine once the required binary exists: installed cleanly.
        fs::create_dir_all(home.join(".local/bin")).unwrap();
        fs::write(home.join(".local/bin/cua-driver"), b"#!/bin/sh\n").unwrap();
        let mut p_ok = Plan::default();
        let (steps_ok, _) = super::plan(
            &mut p_ok,
            home,
            &refs,
            &matching_missing,
            &mixtape_fs::mcp::Unpinned::default(),
        );
        assert!(p_ok.conflicts.is_empty(), "{:?}", p_ok.conflicts);
        let codex_bytes = render_text(&steps_ok, &home.join(".codex/config.toml"));
        assert!(
            codex_bytes.contains("[mcp_servers.cua-driver]"),
            "{codex_bytes}"
        );
    }

    #[test]
    fn unscoped_local_server_missing_requires_keeps_expected_skip_wording_and_records_skip() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let refs: Vec<&Layout> = mixtape_harness::layouts()
            .iter()
            .filter(|l| matches!(l.kind, HarnessKind::Codex | HarnessKind::ClaudeCode))
            .collect();
        let toml = concat!(
            "version = 1\n",
            "[servers.cua-driver]\n",
            "kind = \"local\"\n",
            "command = \"~/.local/bin/cua-driver\"\n",
            "requires = [\"~/.local/bin/cua-driver\"]\n",
        );
        let parsed = mixtape_fs::mcp::parse_mcp(toml).unwrap();
        assert_eq!(parsed.servers.len(), 1);
        assert!(parsed.servers[0].machines.is_none());

        let desired = McpDesired {
            gateway_mode: GatewayMode::PerServer,
            servers: parsed.servers,
            gateway: Vec::new(),
            skipped: BTreeSet::new(),
            access: None,
            machine: "linux-box".to_owned(),
        };
        let mut p = Plan::default();
        let _ = super::plan(
            &mut p,
            home,
            &refs,
            &desired,
            &mixtape_fs::mcp::Unpinned::default(),
        );
        assert_eq!(
            p.conflicts,
            vec![
                "MCP server cua-driver isn't set up on this machine: a path it requires is missing"
            ]
        );
        assert!(p.mcp.skipped.contains("cua-driver"));
    }

    #[test]
    fn removing_a_machine_from_local_server_machines_removes_its_installed_entry() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let refs: Vec<&Layout> = mixtape_harness::layouts()
            .iter()
            .filter(|l| matches!(l.kind, HarnessKind::Codex | HarnessKind::ClaudeCode))
            .collect();
        // Existing Codex config has Mixtape-managed `cua-driver` plus a hand-made `mine`.
        let existing_codex = concat!(
            "[mcp_servers.mine]\ncommand = \"my-tool\"\n\n",
            "[mcp_servers.cua-driver] # mixtape:cua-driver\n",
            "command = \"cua-driver\"\nargs = []\n",
        );
        // Existing Claude Code Mixtape plugin holds `cua-driver`, written by Mixtape itself.
        let plugin_dir = home.join(CLAUDE_PLUGIN_DIR);
        fs::create_dir_all(plugin_dir.join(".claude-plugin")).unwrap();
        let initial_entry = McpEntry {
            name: Slug::new("cua-driver").unwrap(),
            command: "cua-driver".to_owned(),
            args: Vec::new(),
            env: BTreeMap::new(),
            gateway: None,
        };
        let ClaudePlugin::Write {
            manifest: Some(manifest),
            servers: Some(servers),
        } = claude_plugin(None, None, &[initial_entry]).unwrap()
        else {
            panic!("expected initial Claude Code plugin write");
        };
        fs::write(plugin_dir.join(PLUGIN_FILES[0]), manifest).unwrap();
        fs::write(plugin_dir.join(PLUGIN_FILES[1]), servers).unwrap();

        // Now `cua-driver` is scoped exclusively to `macbook`, removing `linux-box`.
        let toml = concat!(
            "version = 1\n",
            "[servers.cua-driver]\n",
            "kind = \"local\"\n",
            "command = \"cua-driver\"\n",
            "machines = [\"macbook\"]\n",
        );
        let parsed = mixtape_fs::mcp::parse_mcp(toml).unwrap();
        let desired = McpDesired {
            gateway_mode: GatewayMode::PerServer,
            servers: parsed.servers,
            gateway: Vec::new(),
            skipped: BTreeSet::new(),
            access: None,
            machine: "linux-box".to_owned(),
        };
        let mut p = Plan::default();
        let (steps, _) = super::plan(
            &mut p,
            home,
            &refs,
            &desired,
            &mixtape_fs::mcp::Unpinned::default(),
        );
        assert!(p.conflicts.is_empty(), "{:?}", p.conflicts);
        assert!(p.mcp.skipped.is_empty(), "{:?}", p.mcp.skipped);

        // Codex step removes Mixtape's `cua-driver` while preserving hand-made `mine`.
        let codex_step = steps.get(&home.join(".codex/config.toml")).unwrap();
        match (codex_step.render)(Some(existing_codex.as_bytes())).unwrap() {
            Change::Write(bytes) => {
                let text = String::from_utf8_lossy(&bytes);
                assert!(!text.contains("cua-driver"), "{text}");
                assert!(text.contains("[mcp_servers.mine]"), "{text}");
            }
            other => panic!("expected Change::Write removing cua-driver, got {other:?}"),
        }

        // Claude Code plugin is removed cleanly when no managed servers remain for this machine.
        assert!(
            p.actions.iter().any(
                |a| matches!(a, Action::RemoveFile { path, .. } if path.ends_with(".mcp.json"))
            ),
            "expected Claude Code .mcp.json removal: {:?}",
            p.actions
        );
    }

    #[test]
    fn claude_desktop_wires_mcp_stdio_and_local_servers_with_zero_secrets() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        fs::create_dir_all(home.join(".local/bin")).unwrap();
        let bin = home.join(".local/bin/mxtp");
        fs::write(&bin, b"#!/bin/sh\n").unwrap();
        let refs: Vec<&Layout> = mixtape_harness::layouts()
            .iter()
            .filter(|l| l.kind == HarnessKind::ClaudeDesktop)
            .collect();
        let local_toml = concat!(
            "version = 1\n",
            "[servers.notes]\n",
            "kind = \"local\"\n",
            "command = \"/usr/bin/notes-mcp\"\n",
            "args = [\"--stdio\"]\n",
        );
        let parsed = mixtape_fs::mcp::parse_mcp(local_toml).unwrap();
        let access = Access {
            base: "https://hub.example/gateway/".to_owned(),
            dir: home.join(".local/state/mixtape-client/gateway"),
        };

        // Per-server mode: mixtape (`["mcp-stdio"]`), each gateway server
        // (`["mcp-stdio", "--server", "<name>"]`), and local stdio servers.
        let desired_per_server = McpDesired {
            gateway_mode: GatewayMode::PerServer,
            servers: parsed.servers.clone(),
            gateway: vec![remote("email")],
            skipped: BTreeSet::new(),
            access: Some(access.clone()),
            machine: "macbook".to_owned(),
        };
        let mut p = Plan::default();
        let (steps, _) = super::plan(
            &mut p,
            home,
            &refs,
            &desired_per_server,
            &mixtape_fs::mcp::Unpinned::default(),
        );
        let cfg_path = home.join(mixtape_harness::CLAUDE_DESKTOP_MCP_CONFIG);
        let existing = br#"{"preferences":{"theme":"dark"},"mcpServers":{"mine":{"command":"my-mcp","args":[]}}}"#;
        let step = steps.get(&cfg_path).expect("claude desktop step");
        let Change::Write(bytes) = (step.render)(Some(existing)).unwrap() else {
            panic!("expected Write");
        };
        let text = String::from_utf8(bytes).unwrap();
        assert!(!text.contains("atg_"), "zero secrets in config: {text}");
        assert!(!text.contains("Bearer"), "zero tokens in config: {text}");
        let doc: serde_json::Value = serde_json::from_str(&text).unwrap();
        assert!(doc.get("mixtape:mcpServers").is_none());
        assert_eq!(doc["preferences"]["theme"], "dark");
        assert_eq!(doc["mcpServers"]["mine"]["command"], "my-mcp");
        assert_eq!(
            doc["mcpServers"]["mixtape"],
            serde_json::json!({
                "command": bin.to_string_lossy(),
                "args": ["mcp-stdio"]
            })
        );
        assert_eq!(
            doc["mcpServers"]["email"],
            serde_json::json!({
                "command": bin.to_string_lossy(),
                "args": ["mcp-stdio", "--server", "email"]
            })
        );
        assert_eq!(
            doc["mcpServers"]["notes"],
            serde_json::json!({
                "command": "/usr/bin/notes-mcp",
                "args": ["--stdio"]
            })
        );

        // Unified mode: mixtape (`["mcp-stdio"]`) + mixtape-gateway (`["mcp-stdio", "--server", "all"]`).
        let desired_unified = McpDesired {
            gateway_mode: GatewayMode::Unified,
            servers: Vec::new(),
            gateway: vec![remote("email"), remote("fantasy")],
            skipped: BTreeSet::new(),
            access: Some(access),
            machine: "macbook".to_owned(),
        };
        let mut p2 = Plan::default();
        let (steps2, _) = super::plan(
            &mut p2,
            home,
            &refs,
            &desired_unified,
            &mixtape_fs::mcp::Unpinned::default(),
        );
        let unified_text = render_text(&steps2, &cfg_path);
        let udoc: serde_json::Value = serde_json::from_str(&unified_text).unwrap();
        assert_eq!(
            udoc["mcpServers"]["mixtape"]["args"],
            serde_json::json!(["mcp-stdio"])
        );
        assert_eq!(
            udoc["mcpServers"]["mixtape-gateway"]["args"],
            serde_json::json!(["mcp-stdio", "--server", "all"])
        );
        assert!(udoc["mcpServers"].get("email").is_none());
    }
}
