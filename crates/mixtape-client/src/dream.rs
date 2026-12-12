//! Cross-harness session counter, strict allowlisted headless runner, non-overlapping lock,
//! failure backoff, CLI handlers (`mxtp dream status|run|maybe`), and detached background
//! scheduler for Memory Dreaming.
//!
//! Security invariants:
//! - Never executes arbitrary shell strings or invokes `/bin/sh -c`: every [`DreamAgent`]
//!   maps directly to a hardcoded executable name and fixed argument vector with option
//!   termination before the prompt.
//! - Never reads transcript contents during session counting: pure `symlink_metadata` mtime
//!   checks with bounded recursion depth (`<= 5`), bounded per-root visited entries
//!   (`<= 2_500`, `<= 12_500` across all 5 roots), and symlink refusal.
//! - Prevents recursive dreaming via `MIXTAPE_DREAM_ACTIVE=1` set in the spawned agent's
//!   environment and checked before spawning or running scheduled passes.
//! - Enforces a non-overlapping exclusive lock (`dream.lock`, mode `0600`, symlink-refused,
//!   explicitly unlocked on drop), a 60-minute failure backoff (`dream-last-attempt`,
//!   mode `0600`, atomic), and a 15-minute idle-check throttle (`dream-last-check`).
//! - Bounds captured stdout/stderr (rolling tail `<= 64 KiB` per stream) with bounded
//!   reader drain on all exit paths, strips ANSI/control sequences, redacts multi-line
//!   PEM/OpenSSH/PGP private key blocks and secret-shaped tokens via
//!   [`mixtape_core::dream::sanitize_summary`], and truncates summaries to `<= 4000` bytes
//!   on a UTF-8 char boundary before posting to `<hub>/api/dream/report`.

use std::collections::{HashSet, VecDeque};
use std::ffi::OsStr;
use std::fs::{self, File, OpenOptions};
use std::io::{self, Read as _};
use std::os::unix::fs::{MetadataExt as _, OpenOptionsExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
use std::process::{Command, ExitCode, Stdio};
use std::sync::{Arc, Mutex, mpsc};
use std::time::{Duration, Instant, SystemTime};

use mixtape_core::dream::{
    DreamAgent, DreamCadence, DreamConfig, DreamMode, DreamRunReport, DreamScopeMode, DreamScopes,
    DreamStatus,
};
use serde::Serialize;

use crate::cli::Io as _;
use crate::config::{CliConfig, Config, Paths};
use crate::{builtin_dream, fsx, http, release};

/// Environment variable set in spawned dreaming agents to prevent recursive re-entry.
pub const DREAM_ACTIVE_ENV: &str = "MIXTAPE_DREAM_ACTIVE";

/// Maximum directory recursion depth when scanning session folders.
pub const MAX_SCAN_DEPTH: usize = 5;

/// Maximum directory entries visited per harness root in one session count (5 roots = 12,500 max).
pub const MAX_SCAN_ENTRIES_PER_ROOT: usize = 2_500;

/// Default hard timeout for a headless dreaming pass (15 minutes).
pub const DEFAULT_TIMEOUT: Duration = Duration::from_mins(15);

/// Cooldown after a failed or incomplete scheduled dream attempt (60 minutes).
pub const FAILURE_BACKOFF_SECS: u64 = 60 * 60;

/// Minimum interval between detached `mxtp dream maybe` spawns on idle sync passes (15 minutes).
pub const CHECK_THROTTLE_SECS: u64 = 15 * 60;

/// Maximum rolling tail bytes captured from each of stdout and stderr (`64 KiB`).
pub const MAX_CAPTURE_BYTES: usize = 64 * 1024;

/// Maximum UTF-8 byte length sent in [`DreamRunReport::summary`].
pub const MAX_CLIENT_SUMMARY_BYTES: usize = 4000;

/// Maximum future clock skew (seconds) treated as active backoff or throttle.
const MAX_FUTURE_SKEW_SECS: u64 = 300;

/// Polling interval while waiting for the agent child process with a hard timeout.
const WAIT_POLL: Duration = Duration::from_millis(50);

/// Maximum grace period spent waiting for stdout/stderr reader threads to reach EOF after exit.
const READER_GRACE: Duration = Duration::from_secs(2);

/// Shorter reader grace after SIGKILL on timeout.
const TIMEOUT_READER_GRACE: Duration = Duration::from_millis(150);

const DREAM_USAGE: &str = "\
usage:
  mxtp dream status [--json]
  mxtp dream configure [--enable | --disable | --enabled true|false]
                       [--memory off|suggest|on] [--instructions off|suggest|on] [--skills off|suggest|on]
                       [--cadence both|daily|weekly|sessions|manual] [--sessions <1..500>] [--deep-days <1..365>]
                       [--machine <name|none>] [--agent <claude-code|codex|opencode|antigravity|gemini|pi|none>] [--json]
  mxtp dream run [--light | --deep] [--agent <claude-code|codex|opencode|antigravity|gemini|pi>] [--dry-run]
  mxtp dream maybe";

// ---------------------------------------------------------------- cross-harness session counter

/// Counts distinct recent agent session transcript files (both top-level and subagent sessions)
/// under `home` whose `mtime > since_unix`, without reading any file contents and without
/// following symlinks.
///
/// Each harness root gets its own [`MAX_SCAN_ENTRIES_PER_ROOT`] visit budget so a large
/// history in one harness cannot starve the others.
///
/// Scanned locations (missing directories contribute `0`):
/// - Claude Code: `~/.claude/projects/*/*.jsonl` and `~/.claude/projects/*/*/subagents/**/*.jsonl`
///   (skipping `~/.claude/projects/*/memory/` and workflow `journal.jsonl` logs, depth `<= 5`)
/// - Codex: `~/.codex/sessions/**/*.jsonl` (includes nested rollouts and subagents, depth `<= 5`)
/// - Pi: `~/.pi/agent/sessions/**/*.jsonl` (includes nested subagents, depth `<= 5`)
/// - Antigravity CLI: `~/.gemini/antigravity-cli/brain/*/.system_generated/logs/transcript.jsonl`
///   (native subagents each get their own top-level `brain/<conv-id>` transcript)
/// - Antigravity / T3: `~/.t3/userdata/providers/antigravity/*/antigravity-acp/brain/*/.system_generated/logs/transcript.jsonl`
///   (native subagents and T3 delegated tasks each get their own top-level `brain/<conv-id>` transcript)
#[must_use]
pub fn count_recent_sessions(home: &Path, since_unix: u64) -> u32 {
    let mut count = 0u32;

    let mut claude_visited = 0usize;
    count_claude(
        &home.join(".claude/projects"),
        since_unix,
        &mut claude_visited,
        &mut count,
    );

    let mut codex_visited = 0usize;
    count_recursive_jsonl(
        &home.join(".codex/sessions"),
        since_unix,
        0,
        &mut codex_visited,
        &mut count,
    );

    let mut pi_visited = 0usize;
    count_recursive_jsonl(
        &home.join(".pi/agent/sessions"),
        since_unix,
        0,
        &mut pi_visited,
        &mut count,
    );

    let mut agy_visited = 0usize;
    count_antigravity_brain(
        &home.join(".gemini/antigravity-cli/brain"),
        since_unix,
        &mut agy_visited,
        &mut count,
    );

    let mut t3_visited = 0usize;
    count_antigravity_t3(
        &home.join(".t3/userdata/providers/antigravity"),
        since_unix,
        &mut t3_visited,
        &mut count,
    );

    count
}

fn is_real_dir(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|meta| meta.is_dir() && !meta.file_type().is_symlink())
}

fn mtime_is_newer(meta: &fs::Metadata, since_unix: u64) -> bool {
    meta.modified()
        .ok()
        .and_then(|t| t.duration_since(SystemTime::UNIX_EPOCH).ok())
        .is_some_and(|d| d.as_secs() > since_unix)
}

fn is_newer_regular_file(path: &Path, since_unix: u64) -> bool {
    let Ok(meta) = fs::symlink_metadata(path) else {
        return false;
    };
    meta.is_file() && !meta.file_type().is_symlink() && mtime_is_newer(&meta, since_unix)
}

fn is_jsonl_name(path: &Path) -> bool {
    path.extension().and_then(OsStr::to_str) == Some("jsonl")
}

fn is_claude_subagent_jsonl(path: &Path) -> bool {
    is_jsonl_name(path) && path.file_name() != Some(OsStr::new("journal.jsonl"))
}

/// Scans `~/.claude/projects/*/*.jsonl` and `~/.claude/projects/*/*/subagents/**/*.jsonl`
/// (excluding `~/.claude/projects/*/memory/` and workflow `journal.jsonl` logs) without
/// following symlinks.
fn count_claude(root: &Path, since_unix: u64, visited: &mut usize, count: &mut u32) {
    if *visited >= MAX_SCAN_ENTRIES_PER_ROOT || !is_real_dir(root) {
        return;
    }
    let Ok(projects) = fs::read_dir(root) else {
        return;
    };
    for proj_entry in projects.flatten() {
        if *visited >= MAX_SCAN_ENTRIES_PER_ROOT {
            return;
        }
        *visited += 1;
        let proj_path = proj_entry.path();
        if !is_real_dir(&proj_path) {
            continue;
        }
        let Ok(entries) = fs::read_dir(&proj_path) else {
            continue;
        };
        for entry in entries.flatten() {
            if *visited >= MAX_SCAN_ENTRIES_PER_ROOT {
                return;
            }
            *visited += 1;
            let entry_path = entry.path();
            let Ok(meta) = fs::symlink_metadata(&entry_path) else {
                continue;
            };
            if meta.file_type().is_symlink() {
                continue;
            }
            if meta.is_file() {
                if is_jsonl_name(&entry_path) && mtime_is_newer(&meta, since_unix) {
                    *count = count.saturating_add(1);
                }
            } else if meta.is_dir() && entry.file_name() != OsStr::new("memory") {
                count_recursive_jsonl_matching(
                    &entry_path.join("subagents"),
                    since_unix,
                    3,
                    visited,
                    count,
                    is_claude_subagent_jsonl,
                );
            }
        }
    }
}

/// Recursively scans `**/*.jsonl` up to [`MAX_SCAN_DEPTH`] without following symlinks.
fn count_recursive_jsonl(
    dir: &Path,
    since_unix: u64,
    depth: usize,
    visited: &mut usize,
    count: &mut u32,
) {
    count_recursive_jsonl_matching(dir, since_unix, depth, visited, count, is_jsonl_name);
}

/// Recursively scans regular files matching `matches` up to [`MAX_SCAN_DEPTH`] without
/// following symlinks.
fn count_recursive_jsonl_matching(
    dir: &Path,
    since_unix: u64,
    depth: usize,
    visited: &mut usize,
    count: &mut u32,
    matches: fn(&Path) -> bool,
) {
    if depth > MAX_SCAN_DEPTH || *visited >= MAX_SCAN_ENTRIES_PER_ROOT || !is_real_dir(dir) {
        return;
    }
    let Ok(entries) = fs::read_dir(dir) else {
        return;
    };
    for entry in entries.flatten() {
        if *visited >= MAX_SCAN_ENTRIES_PER_ROOT {
            return;
        }
        *visited += 1;
        let path = entry.path();
        let Ok(meta) = fs::symlink_metadata(&path) else {
            continue;
        };
        if meta.file_type().is_symlink() {
            continue;
        }
        if meta.is_dir() {
            if depth < MAX_SCAN_DEPTH {
                count_recursive_jsonl_matching(
                    &path,
                    since_unix,
                    depth + 1,
                    visited,
                    count,
                    matches,
                );
            }
        } else if meta.is_file() && matches(&path) && mtime_is_newer(&meta, since_unix) {
            *count = count.saturating_add(1);
        }
    }
}

/// Scans `<brain>/*/.system_generated/logs/transcript.jsonl` without following symlinks.
fn count_antigravity_brain(
    brain_dir: &Path,
    since_unix: u64,
    visited: &mut usize,
    count: &mut u32,
) {
    if *visited >= MAX_SCAN_ENTRIES_PER_ROOT || !is_real_dir(brain_dir) {
        return;
    }
    let Ok(convs) = fs::read_dir(brain_dir) else {
        return;
    };
    for conv in convs.flatten() {
        if *visited >= MAX_SCAN_ENTRIES_PER_ROOT {
            return;
        }
        *visited += 1;
        let conv_dir = conv.path();
        if !is_real_dir(&conv_dir) {
            continue;
        }
        let sys_dir = conv_dir.join(".system_generated");
        if !is_real_dir(&sys_dir) {
            continue;
        }
        let logs_dir = sys_dir.join("logs");
        if !is_real_dir(&logs_dir) {
            continue;
        }
        let transcript = logs_dir.join("transcript.jsonl");
        if is_newer_regular_file(&transcript, since_unix) {
            *count = count.saturating_add(1);
        }
    }
}

/// Scans `~/.t3/userdata/providers/antigravity/*/antigravity-acp/brain/*/.system_generated/logs/transcript.jsonl`.
fn count_antigravity_t3(root: &Path, since_unix: u64, visited: &mut usize, count: &mut u32) {
    if *visited >= MAX_SCAN_ENTRIES_PER_ROOT || !is_real_dir(root) {
        return;
    }
    let Ok(providers) = fs::read_dir(root) else {
        return;
    };
    for provider in providers.flatten() {
        if *visited >= MAX_SCAN_ENTRIES_PER_ROOT {
            return;
        }
        *visited += 1;
        let provider_dir = provider.path();
        if !is_real_dir(&provider_dir) {
            continue;
        }
        let acp_dir = provider_dir.join("antigravity-acp");
        if !is_real_dir(&acp_dir) {
            continue;
        }
        count_antigravity_brain(&acp_dir.join("brain"), since_unix, visited, count);
    }
}

// ---------------------------------------------------------------- allowlisted agent command

/// Strict allowlisted executable + argument vector for a headless dreaming agent.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct AgentCommand {
    pub program: &'static str,
    pub args: Vec<String>,
}

/// Fixed executable name for `agent`.
#[must_use]
pub const fn executable_name(agent: DreamAgent) -> &'static str {
    match agent {
        DreamAgent::ClaudeCode => "claude",
        DreamAgent::Codex => "codex",
        DreamAgent::OpenCode => "opencode",
        DreamAgent::Antigravity => "agy",
        DreamAgent::Gemini => "gemini",
        DreamAgent::Pi => "pi",
    }
}

/// Maximum bytes read from `~/.gemini/antigravity-cli/settings.json` when preserving
/// existing Antigravity permission rules (`256 KiB`).
const MAX_AGY_SETTINGS_BYTES: u64 = 256 * 1024;

/// Computes the least-privilege Mixtape MCP tool names granted to a headless dreaming pass
/// dynamically from `scopes`:
/// - Returns an empty list when all three scopes are `Off`.
/// - Includes read-only tools for active scopes (`mixtape_status`, `list_*`, `read_*`).
/// - Includes direct write tools (`upsert_memory` + `bring_in`, `upsert_instruction`,
///   `upsert_skill`) ONLY when that exact surface is set to [`DreamScopeMode::On`].
/// - Includes `propose_edit` whenever any surface is [`DreamScopeMode::Suggest`] (or when
///   `Skills = On`, which may fall back to proposals).
/// - Excludes write and propose tools for any surface set to [`DreamScopeMode::Off`], and
///   never grants wildcard `mcp(mixtape/*)`, `delete_skill`, placement/agent/GitHub mutation
///   tools, `propose_hook`, `request_secret_link`, subagent mutations, or `run_command`.
#[must_use]
pub fn dream_allow_mcp_tools(scopes: DreamScopes) -> Vec<&'static str> {
    if !scopes.any_active() {
        return Vec::new();
    }
    let mut tools = vec![
        // Base read tools (shared across all active passes)
        "mixtape_status",
        "list_proposals",
        "list_review_items",
        "list_machines",
        "list_mcp_servers",
        "list_hooks",
        "read_hook",
        "list_subagents",
        "read_subagent",
    ];
    if scopes.memory.is_active() {
        tools.push("list_memory");
        tools.push("read_memory");
    }
    if scopes.instructions.is_active() {
        tools.push("list_instructions");
        tools.push("read_instruction");
    }
    if scopes.skills.is_active() {
        tools.push("list_skills");
        tools.push("read_skill");
    }
    // Direct write tools strictly gated on surface == On
    if scopes.memory == DreamScopeMode::On {
        tools.push("upsert_memory");
        tools.push("bring_in");
    }
    if scopes.instructions == DreamScopeMode::On {
        tools.push("upsert_instruction");
    }
    if scopes.skills == DreamScopeMode::On {
        tools.push("upsert_skill");
    }
    // Proposal tool when any surface is Suggest (or Skills = On fallback)
    if scopes.memory == DreamScopeMode::Suggest
        || scopes.instructions == DreamScopeMode::Suggest
        || scopes.skills.is_active()
    {
        tools.push("propose_edit");
    }
    tools
}

/// Every write, propose, or destructive tool exposed by the built-in Mixtape MCP server
/// (`crates/mixtape-web/src/core_mcp/{tools,artifact_tools,subagent_tools}.json`).
/// Any tool here not allowed by [`dream_allow_mcp_tools`] for the effective scopes is
/// explicitly session-denied so global user allowlists (such as `mcp(mixtape/*)`) cannot
/// bypass Dreaming scope limits.
const ALL_MIXTAPE_WRITE_TOOLS: [&str; 16] = [
    "upsert_memory",
    "bring_in",
    "upsert_instruction",
    "upsert_skill",
    "propose_edit",
    "delete_skill",
    "set_skill_placement",
    "set_skill_agents",
    "add_skill_from_github",
    "propose_hook",
    "request_secret_link",
    "publish_artifact",
    "promote_artifact",
    "reply_artifact_comment",
    "upsert_subagent",
    "delete_subagent",
];

/// Computes every Mixtape MCP write/propose/destructive tool NOT permitted by `scopes`.
#[must_use]
pub fn dream_deny_mcp_tools(scopes: DreamScopes) -> Vec<&'static str> {
    let allowed = dream_allow_mcp_tools(scopes);
    ALL_MIXTAPE_WRITE_TOOLS
        .iter()
        .copied()
        .filter(|tool| !allowed.contains(tool))
        .collect()
}

/// Computes Antigravity (`agy`) `permissions.allow` MCP tool entries dynamically from `scopes`.
#[must_use]
pub fn agy_dream_allow_tools(scopes: DreamScopes) -> Vec<String> {
    dream_allow_mcp_tools(scopes)
        .into_iter()
        .map(|tool| format!("mcp(mixtape/{tool})"))
        .collect()
}

/// Computes Antigravity (`agy`) `permissions.deny` MCP tool entries for every Mixtape
/// write/propose/destructive tool outside `scopes`.
#[must_use]
pub fn agy_dream_deny_tools(scopes: DreamScopes) -> Vec<String> {
    dream_deny_mcp_tools(scopes)
        .into_iter()
        .map(|tool| format!("mcp(mixtape/{tool})"))
        .collect()
}

/// Computes Claude Code (`claude -p --disallowedTools`) entries for every Mixtape
/// write/propose/destructive tool outside `scopes`, covering both direct
/// (`mcp__mixtape__<tool>`) and Mixtape plugin (`mcp__plugin_mixtape-mcp_mixtape__<tool>`)
/// tool names.
#[must_use]
pub fn claude_dream_disallowed_tools(scopes: DreamScopes) -> Vec<String> {
    let denied = dream_deny_mcp_tools(scopes);
    let mut out = Vec::with_capacity(denied.len() * 2);
    for tool in denied {
        out.push(format!("mcp__mixtape__{tool}"));
        out.push(format!("mcp__plugin_mixtape-mcp_mixtape__{tool}"));
    }
    out
}

#[derive(Default)]
struct UserAgyPermissions {
    allow: Vec<String>,
    deny: Vec<String>,
    ask: Vec<String>,
}

#[derive(Serialize)]
struct AgySessionSettings {
    permissions: AgySessionPermissions,
}

#[derive(Serialize)]
struct AgySessionPermissions {
    allow: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    deny: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    ask: Vec<String>,
}

fn push_unique_strings(
    dst: &mut Vec<String>,
    seen: &mut HashSet<String>,
    value: Option<&serde_json::Value>,
) {
    let Some(items) = value.and_then(serde_json::Value::as_array) else {
        return;
    };
    for item in items {
        if let Some(s) = item.as_str()
            && seen.insert(s.to_owned())
        {
            dst.push(s.to_owned());
        }
    }
}

/// Safely reads ONLY `permissions.{allow,deny,ask}` from `<home>/.gemini/antigravity-cli/settings.json`
/// if it exists as a regular non-symlink file within [`MAX_AGY_SETTINGS_BYTES`].
/// Never mutates disk and never reads or returns settings outside `permissions`.
fn read_user_agy_permissions(home: &Path) -> UserAgyPermissions {
    let gemini_dir = home.join(".gemini");
    if !is_real_dir(&gemini_dir) {
        return UserAgyPermissions::default();
    }
    let agy_dir = gemini_dir.join("antigravity-cli");
    if !is_real_dir(&agy_dir) {
        return UserAgyPermissions::default();
    }
    let settings_path = agy_dir.join("settings.json");
    let Ok(meta) = fs::symlink_metadata(&settings_path) else {
        return UserAgyPermissions::default();
    };
    if meta.file_type().is_symlink() || !meta.is_file() || meta.len() > MAX_AGY_SETTINGS_BYTES {
        return UserAgyPermissions::default();
    }
    let Ok(file) = File::open(&settings_path) else {
        return UserAgyPermissions::default();
    };
    let (Ok(opened), Ok(on_disk)) = (file.metadata(), fs::symlink_metadata(&settings_path)) else {
        return UserAgyPermissions::default();
    };
    if !opened.is_file()
        || on_disk.file_type().is_symlink()
        || opened.dev() != on_disk.dev()
        || opened.ino() != on_disk.ino()
        || opened.len() > MAX_AGY_SETTINGS_BYTES
    {
        return UserAgyPermissions::default();
    }
    let mut bytes = Vec::new();
    if file
        .take(MAX_AGY_SETTINGS_BYTES.saturating_add(1))
        .read_to_end(&mut bytes)
        .is_err()
        || (bytes.len() as u64) > MAX_AGY_SETTINGS_BYTES
    {
        return UserAgyPermissions::default();
    }
    let Ok(root) = serde_json::from_slice::<serde_json::Value>(&bytes) else {
        return UserAgyPermissions::default();
    };
    let Some(perms) = root
        .get("permissions")
        .and_then(serde_json::Value::as_object)
    else {
        return UserAgyPermissions::default();
    };

    let mut out = UserAgyPermissions::default();
    let mut allow_seen = HashSet::new();
    let mut deny_seen = HashSet::new();
    let mut ask_seen = HashSet::new();
    push_unique_strings(&mut out.allow, &mut allow_seen, perms.get("allow"));
    push_unique_strings(&mut out.deny, &mut deny_seen, perms.get("deny"));
    push_unique_strings(&mut out.ask, &mut ask_seen, perms.get("ask"));
    out
}

/// Builds the session-only `--settings` JSON payload for headless Antigravity (`agy`),
/// unioning [`agy_dream_allow_tools`] into `permissions.allow` and [`agy_dream_deny_tools`]
/// into `permissions.deny` while preserving any existing user `permissions.{allow,deny,ask}`
/// from `<home>/.gemini/antigravity-cli/settings.json` without weakening `deny` or `ask`,
/// strictly blocking out-of-scope Mixtape write/propose/destructive tools even when the user
/// has `mcp(mixtape/*)` allowed globally, and never leaking settings outside `permissions`.
#[must_use]
pub fn agy_dream_settings_json(home: Option<&Path>, scopes: DreamScopes) -> String {
    let user = home.map_or_default(read_user_agy_permissions);
    let session_deny = agy_dream_deny_tools(scopes);

    let mut deny = Vec::with_capacity(user.deny.len() + session_deny.len());
    let mut deny_seen = HashSet::with_capacity(user.deny.len() + session_deny.len());
    for entry in user.deny {
        if deny_seen.insert(entry.clone()) {
            deny.push(entry);
        }
    }
    for tool in session_deny {
        if deny_seen.insert(tool.clone()) {
            deny.push(tool);
        }
    }

    let blocked: HashSet<&str> = deny
        .iter()
        .chain(user.ask.iter())
        .map(String::as_str)
        .collect();
    let dynamic_tools = agy_dream_allow_tools(scopes);

    let mut allow = Vec::with_capacity(user.allow.len() + dynamic_tools.len());
    let mut seen = HashSet::with_capacity(user.allow.len() + dynamic_tools.len());
    for entry in user.allow {
        if !deny_seen.contains(&entry) && seen.insert(entry.clone()) {
            allow.push(entry);
        }
    }
    for tool in dynamic_tools {
        if !blocked.contains(tool.as_str()) && seen.insert(tool.clone()) {
            allow.push(tool);
        }
    }

    let settings = AgySessionSettings {
        permissions: AgySessionPermissions {
            allow,
            deny,
            ask: user.ask,
        },
    };
    serde_json::to_string(&settings)
        .unwrap_or_else(|_| r#"{"permissions":{"allow":[]}}"#.to_owned())
}

/// Maps `agent` to its hardcoded executable name and fixed argument vector, terminating
/// options (`--`, `--print=...`, or `--prompt=...`) so prompts can never be parsed as flags.
/// Never invokes a shell.
#[must_use]
pub fn build_command(agent: DreamAgent, prompt: &str) -> AgentCommand {
    build_command_for_scopes(agent, prompt, None, DreamScopes::default())
}

/// Maps `agent` to its allowlisted executable and argument vector using default scopes.
#[must_use]
pub fn build_command_for_home(
    agent: DreamAgent,
    prompt: &str,
    home: Option<&Path>,
) -> AgentCommand {
    build_command_for_scopes(agent, prompt, home, DreamScopes::default())
}

/// Maps `agent` to its allowlisted executable and argument vector for `scopes`, optionally
/// reading `<home>/.gemini/antigravity-cli/settings.json` (read-only) to preserve user
/// `permissions` when building Antigravity's session-only `--settings=<json>` flag.
#[must_use]
pub fn build_command_for_scopes(
    agent: DreamAgent,
    prompt: &str,
    home: Option<&Path>,
    scopes: DreamScopes,
) -> AgentCommand {
    match agent {
        DreamAgent::ClaudeCode => {
            let disallowed = claude_dream_disallowed_tools(scopes);
            let mut args = vec!["-p".to_owned()];
            if !disallowed.is_empty() {
                args.push("--disallowedTools".to_owned());
                args.push(disallowed.join(","));
            }
            args.push("--".to_owned());
            args.push(prompt.to_owned());
            AgentCommand {
                program: "claude",
                args,
            }
        }
        DreamAgent::Codex => AgentCommand {
            program: "codex",
            args: vec![
                "exec".to_owned(),
                "--skip-git-repo-check".to_owned(),
                "--color".to_owned(),
                "never".to_owned(),
                "--".to_owned(),
                prompt.to_owned(),
            ],
        },
        DreamAgent::OpenCode => AgentCommand {
            program: "opencode",
            args: vec!["run".to_owned(), "--".to_owned(), prompt.to_owned()],
        },
        DreamAgent::Antigravity => {
            let settings_json = agy_dream_settings_json(home, scopes);
            AgentCommand {
                program: "agy",
                args: vec![
                    format!("--settings={settings_json}"),
                    format!("--print={prompt}"),
                ],
            }
        }
        DreamAgent::Gemini => AgentCommand {
            program: "gemini",
            args: vec![format!("--prompt={prompt}")],
        },
        DreamAgent::Pi => AgentCommand {
            program: "pi",
            args: vec!["-p".to_owned(), "--".to_owned(), prompt.to_owned()],
        },
    }
}

/// Finds an executable named `bin` on `path_var`, skipping empty `PATH` segments.
pub use crate::fsx::find_in_path_env;

/// Whether `agent`'s allowlisted executable is installed on the current `PATH`.
#[must_use]
pub fn agent_in_path(agent: DreamAgent) -> bool {
    find_in_path_env(executable_name(agent), std::env::var_os("PATH").as_deref()).is_some()
}

/// Formats a Unix timestamp (seconds since `1970-01-01T00:00:00Z`) as `YYYY-MM-DD` (UTC).
#[must_use]
fn utc_date_ymd(unix_secs: u64) -> String {
    let z = i64::try_from(unix_secs / 86_400).unwrap_or(0) + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z - era * 146_097;
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let y = yoe + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = y + i64::from(m <= 2);
    format!("{year:04}-{m:02}-{d:02}")
}

/// Builds the prompt handed to the headless agent for one dreaming pass.
#[cfg(test)]
#[must_use]
pub fn build_prompt(mode: DreamMode, sessions_scanned: u32) -> String {
    build_prompt_with_context(mode, sessions_scanned, DreamScopes::default(), None, None)
}

fn scope_directive(surface: &str, mode: DreamScopeMode) -> &'static str {
    match (surface, mode) {
        ("memory", DreamScopeMode::Off) => {
            "Off — do NOT read, edit, or propose changes to memory notes."
        }
        ("memory", DreamScopeMode::Suggest) => {
            "Suggest — do NOT call `upsert_memory` directly; use `propose_edit` so the owner reviews changes on `/proposals`."
        }
        ("memory", DreamScopeMode::On) => {
            "On — consolidate memory notes directly via `upsert_memory` (and `bring_in` for clean outside notes)."
        }
        ("instructions", DreamScopeMode::Off) => {
            "Off — do NOT read, edit, or propose changes to `AGENTS.md` or `CLAUDE.md`."
        }
        ("instructions", DreamScopeMode::Suggest) => {
            "Suggest — do NOT call `upsert_instruction` directly; use `propose_edit` for high-signal updates or Instruction Pruning & lightening (trim obsolete model workarounds, remove redundant/contradictory rules, or move narrow rules out of global `AGENTS.md` into focused skills)."
        }
        ("instructions", DreamScopeMode::On) => {
            "On — update instructions directly via `upsert_instruction`, including Instruction Pruning & lightening (trim obsolete model workarounds, remove redundant/contradictory rules, and move narrow rules out of global `AGENTS.md` into focused skills)."
        }
        ("skills", DreamScopeMode::Off) => "Off — do NOT read, edit, or propose changes to skills.",
        ("skills", DreamScopeMode::Suggest) => {
            "Suggest — do NOT call `upsert_skill` directly; use `propose_edit` so the owner reviews skill diffs on `/proposals`."
        }
        ("skills", DreamScopeMode::On) => {
            "On — apply clean Markdown skill refinements via `upsert_skill(..., automated: true, summary: \"...\")` (any skill with scripts or scanner flags automatically routes to `/proposals` for owner review) or stage via `propose_edit`."
        }
        _ => "Off — skip.",
    }
}

/// Builds the dreaming prompt with explicit per-scope policy (`Off` / `Suggest` / `On`) and
/// optional deterministic host and UTC date context so headless passes do not need shell
/// commands to look up hostname or date.
#[must_use]
pub fn build_prompt_with_context(
    mode: DreamMode,
    sessions_scanned: u32,
    scopes: DreamScopes,
    machine: Option<&str>,
    now_unix: Option<u64>,
) -> String {
    let depth_hint = match mode {
        DreamMode::Light => {
            "Run a Light pass: focus on the last 7-14 days of recent agent sessions, pending proposals, and outside notes without re-auditing unchanged historical files."
        }
        DreamMode::Deep => {
            "Run a Deep pass: audit active surfaces across global, host, and project tiers, verify durable claims against live repositories/machine state where accessible, prune stale notes, lighten instructions if active, merge fragments, and refresh indexes."
        }
    };
    let mut context_parts = Vec::new();
    if let Some(m) = machine
        .map(str::trim)
        .filter(|m| !m.is_empty() && !m.chars().any(char::is_control))
    {
        context_parts.push(format!("machine `{m}`"));
    }
    if let Some(ts) = now_unix {
        context_parts.push(format!("UTC date `{}`", utc_date_ymd(ts)));
    }
    let context_line = if context_parts.is_empty() {
        String::new()
    } else {
        format!("Context: {}.\n", context_parts.join(", "))
    };
    format!(
        "Run a Mixtape Dreaming pass in {mode_name} mode following the `dream` skill.\n\
         {depth_hint}\n\
         {context_line}\
         Local recent sessions detected since the last pass: {sessions_scanned}.\n\
         Active scope policy (strictly enforced):\n\
         - Memory: {mem_rule}\n\
         - Instructions: {inst_rule}\n\
         - Skills: {skills_rule}\n\
         Invariants:\n\
         - Never touch or propose edits for any surface set to `Off`.\n\
         - Use the `mixtape` MCP server (or `mxtp` CLI) for all hub writes; never edit read-only synced copies.\n\
         - Use `read_file` and the `mixtape` MCP tools directly; avoid running shell commands (for example to check hostname, date, or files) because headless passes do not grant shell execution.\n\
         - Promote only owner- or agent-verified facts; never store secrets or fast-drifting code state.\n\
         - Hard per-run proposal cap: stage at most 3 to 5 focused, high-signal proposals per pass.\n\
         - Require evidence across 2 or more sessions before modifying or proposing global instruction or skill changes (except explicit user corrections).\n\
         End with a concise plain-text summary (mode, scopes, sessions scanned, memory/instruction/skill changes, and proposals staged).",
        mode_name = mode.display_name(),
        mem_rule = scope_directive("memory", scopes.memory),
        inst_rule = scope_directive("instructions", scopes.instructions),
        skills_rule = scope_directive("skills", scopes.skills),
    )
}

// ---------------------------------------------------------------- locking, backoff & throttle

/// RAII guard for `dream.lock`. Explicitly unlocks the `flock` on drop before closing the fd
/// so a concurrent `fork()` in another thread cannot keep the lock held past drop.
#[derive(Debug)]
pub struct DreamLock(File);

impl Drop for DreamLock {
    fn drop(&mut self) {
        let _ = self.0.unlock();
    }
}

/// Acquires an exclusive non-blocking lock on `lock_path` (mode `0600`, symlink-refused).
///
/// Returns `Ok(Some(lock))` when acquired, `Ok(None)` when another dream pass already holds
/// the lock, or `Err` if the path is unsafe (e.g. a symlink) or cannot be opened/locked.
///
/// # Errors
/// The parent directory cannot be secured, `lock_path` is a symlink or non-regular file,
/// or locking fails with an unexpected I/O error.
pub fn acquire_lock(lock_path: &Path) -> Result<Option<DreamLock>, String> {
    let parent = lock_path
        .parent()
        .ok_or_else(|| format!("{} has no parent directory", lock_path.display()))?;
    fsx::private_dir(parent).map_err(|e| format!("couldn't secure {}: {e}", parent.display()))?;

    if let Ok(meta) = fs::symlink_metadata(lock_path)
        && (meta.file_type().is_symlink() || !meta.is_file())
    {
        return Err(format!(
            "refusing unsafe dream lock path {} (symlink or non-regular file)",
            lock_path.display()
        ));
    }

    let file = OpenOptions::new()
        .create(true)
        .truncate(false)
        .read(true)
        .write(true)
        .mode(0o600)
        .open(lock_path)
        .map_err(|e| format!("couldn't open {}: {e}", lock_path.display()))?;

    let opened = file
        .metadata()
        .map_err(|e| format!("couldn't stat {}: {e}", lock_path.display()))?;
    let on_disk = fs::symlink_metadata(lock_path)
        .map_err(|e| format!("couldn't lstat {}: {e}", lock_path.display()))?;
    if !opened.is_file()
        || on_disk.file_type().is_symlink()
        || opened.dev() != on_disk.dev()
        || opened.ino() != on_disk.ino()
    {
        return Err(format!(
            "refusing dream lock {} after path changed unexpectedly",
            lock_path.display()
        ));
    }
    file.set_permissions(fs::Permissions::from_mode(0o600))
        .map_err(|e| format!("couldn't set permissions on {}: {e}", lock_path.display()))?;

    match file.try_lock() {
        Ok(()) => Ok(Some(DreamLock(file))),
        Err(fs::TryLockError::WouldBlock) => Ok(None),
        Err(fs::TryLockError::Error(e)) => {
            Err(format!("couldn't lock {}: {e}", lock_path.display()))
        }
    }
}

/// Non-creating probe for whether `lock_path` is currently held (or unsafe).
/// Never creates or modifies any file on disk.
#[must_use]
pub fn is_locked(lock_path: &Path) -> bool {
    let Ok(meta) = fs::symlink_metadata(lock_path) else {
        return false;
    };
    if meta.file_type().is_symlink() || !meta.is_file() {
        return true;
    }
    let Ok(file) = OpenOptions::new().read(true).write(true).open(lock_path) else {
        return false;
    };
    match file.try_lock() {
        Ok(()) => {
            let _ = file.unlock();
            false
        }
        Err(fs::TryLockError::WouldBlock) => true,
        Err(fs::TryLockError::Error(_)) => false,
    }
}

/// Reads a Unix timestamp from `path`, if present and valid.
#[must_use]
pub fn read_last_attempt(path: &Path) -> Option<u64> {
    fs::read_to_string(path).ok()?.trim().parse::<u64>().ok()
}

/// Atomically records a Unix timestamp at `path` (mode `0600`).
///
/// # Errors
/// The state file cannot be written atomically.
pub fn record_attempt(path: &Path, now: u64) -> Result<(), String> {
    fsx::write_private(path, format!("{now}\n").as_bytes())
        .map_err(|e| format!("couldn't write {}: {e}", path.display()))
}

/// Removes `path` if present (called after a pass succeeds and posts its report).
pub fn clear_attempt(path: &Path) {
    if fs::symlink_metadata(path).is_ok() {
        let _ = fs::remove_file(path);
    }
}

fn within_window(path: &Path, now: u64, window_secs: u64) -> bool {
    let Some(last) = read_last_attempt(path) else {
        return false;
    };
    if last > now.saturating_add(MAX_FUTURE_SKEW_SECS) {
        return false;
    }
    now.saturating_sub(last) < window_secs
}

/// Whether `now` is within the 60-minute failure backoff window of `dream-last-attempt`.
#[must_use]
pub fn in_backoff(path: &Path, now: u64) -> bool {
    within_window(path, now, FAILURE_BACKOFF_SECS)
}

/// Whether `now` is within the 15-minute idle check throttle of `dream-last-check`.
#[must_use]
pub fn in_check_throttle(path: &Path, now: u64) -> bool {
    within_window(path, now, CHECK_THROTTLE_SECS)
}

// ---------------------------------------------------------------- bounded execution & summary

/// Outcome of running the headless agent subprocess.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ExecResult {
    pub ok: bool,
    pub timed_out: bool,
    pub exit_code: Option<i32>,
    pub summary: String,
}

/// Reads a stream into a rolling tail buffer capped at `limit` bytes so verbose agents'
/// final summaries at the end are preserved rather than truncated away.
fn read_rolling_tail(mut reader: impl io::Read, limit: usize, out: &Mutex<VecDeque<u8>>) {
    let mut chunk = [0u8; 4096];
    loop {
        match reader.read(&mut chunk) {
            Ok(0) => break,
            Ok(n) => {
                if limit == 0 {
                    continue;
                }
                let slice = if n >= limit {
                    &chunk[n - limit..]
                } else {
                    &chunk[..n]
                };
                if let Ok(mut guard) = out.lock() {
                    let overflow = guard
                        .len()
                        .saturating_add(slice.len())
                        .saturating_sub(limit);
                    if overflow > 0 {
                        let drop_n = overflow.min(guard.len());
                        guard.drain(..drop_n);
                    }
                    guard.extend(slice.iter().copied());
                }
            }
            Err(e) if e.kind() == io::ErrorKind::Interrupted => {}
            Err(_) => break,
        }
    }
}

/// Strips ANSI/control sequences, redacts multi-line PEM/OpenSSH/PGP private key blocks and
/// secret-shaped tokens, and truncates to `<= 4000` bytes on a UTF-8 char boundary.
#[must_use]
pub fn sanitize_summary(raw: &str) -> String {
    mixtape_core::dream::sanitize_summary(raw, MAX_CLIENT_SUMMARY_BYTES)
}

fn spawn_bounded_reader<R: io::Read + Send + 'static>(
    pipe: Option<R>,
) -> (Arc<Mutex<VecDeque<u8>>>, mpsc::Receiver<()>) {
    let buf = Arc::new(Mutex::new(VecDeque::new()));
    let out = Arc::clone(&buf);
    let (tx, rx) = mpsc::channel();
    std::thread::spawn(move || {
        if let Some(r) = pipe {
            read_rolling_tail(r, MAX_CAPTURE_BYTES, &out);
        }
        let _ = tx.send(());
    });
    (buf, rx)
}

fn drain_bytes(buf: &Mutex<VecDeque<u8>>) -> Vec<u8> {
    let guard = buf
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    guard.iter().copied().collect()
}

/// Executes the allowlisted `agent` CLI directly (never via a shell) with default scopes.
///
/// # Errors
/// Returns an error if the executable cannot be spawned.
pub fn execute_agent(
    agent: DreamAgent,
    prompt: &str,
    cwd: &Path,
    timeout: Duration,
    path_override: Option<&OsStr>,
) -> Result<ExecResult, String> {
    execute_agent_with_scopes(
        agent,
        prompt,
        cwd,
        timeout,
        path_override,
        DreamScopes::default(),
    )
}

/// Executes the allowlisted `agent` CLI directly (never via a shell) with a hard timeout,
/// scope-derived least-privilege tool allowlist, recursion guard (`MIXTAPE_DREAM_ACTIVE=1`),
/// rolling-tail stdout/stderr capture (`<= 64 KiB` each), and bounded reader completion wait
/// on all exit paths.
///
/// # Errors
/// Returns an error if the executable cannot be spawned.
pub fn execute_agent_with_scopes(
    agent: DreamAgent,
    prompt: &str,
    cwd: &Path,
    timeout: Duration,
    path_override: Option<&OsStr>,
    scopes: DreamScopes,
) -> Result<ExecResult, String> {
    let spec = build_command_for_scopes(agent, prompt, Some(cwd), scopes);
    let mut cmd = if let Some(path_env) = path_override {
        let resolved = find_in_path_env(spec.program, Some(path_env)).ok_or_else(|| {
            format!(
                "{} (`{}`) is not installed on PATH",
                agent.display_name(),
                spec.program
            )
        })?;
        let mut c = Command::new(resolved);
        c.env("PATH", path_env);
        c
    } else {
        Command::new(spec.program)
    };

    let mut child = cmd
        .args(&spec.args)
        .env(DREAM_ACTIVE_ENV, "1")
        .current_dir(cwd)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| {
            format!(
                "couldn't start {} (`{}`): {e}",
                agent.display_name(),
                spec.program
            )
        })?;

    let (stdout_buf, out_done) = spawn_bounded_reader(child.stdout.take());
    let (stderr_buf, err_done) = spawn_bounded_reader(child.stderr.take());

    let deadline = Instant::now() + timeout;
    let mut timed_out = false;
    let status = loop {
        match child.try_wait() {
            Ok(Some(st)) => break Some(st),
            Ok(None) => {
                if Instant::now() >= deadline {
                    timed_out = true;
                    let _ = child.kill();
                    let _ = child.wait();
                    break None;
                }
                let remaining = deadline.saturating_duration_since(Instant::now());
                std::thread::sleep(remaining.min(WAIT_POLL));
            }
            Err(_) => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
        }
    };

    // Wait for both reader threads with a bounded grace deadline on ALL exit paths so a
    // detached grandchild keeping stdout/stderr open can never deadlock `dream.lock`.
    let grace_deadline = if timed_out {
        Instant::now() + TIMEOUT_READER_GRACE
    } else {
        (Instant::now() + READER_GRACE).min(deadline)
    };
    for rx in [&out_done, &err_done] {
        let rem = grace_deadline.saturating_duration_since(Instant::now());
        if !rem.is_zero() {
            let _ = rx.recv_timeout(rem);
        }
    }

    let stdout_bytes = drain_bytes(&stdout_buf);
    let stderr_bytes = drain_bytes(&stderr_buf);
    let stdout_text = String::from_utf8_lossy(&stdout_bytes);
    let stderr_text = String::from_utf8_lossy(&stderr_bytes);

    // Strip ANSI escape sequences and control characters across the full rolling-tail
    // capture (before the 4000-byte summary truncation) so ANSI/control-only stdout cannot
    // masquerade as output, colorized stderr cannot evade soft-denial checks, and
    // ANSI-only stderr cannot shadow stdout failure diagnostics.
    let stdout_clean = mixtape_core::dream::sanitize_summary(&stdout_text, MAX_CAPTURE_BYTES);
    let stderr_clean = mixtape_core::dream::sanitize_summary(&stderr_text, MAX_CAPTURE_BYTES);

    let exited_ok = !timed_out && status.is_some_and(|s| s.success());
    let empty_stdout = stdout_clean.is_empty();
    let agy_denied = agent == DreamAgent::Antigravity && agy_stderr_soft_denied(&stderr_clean);
    let ok = exited_ok && !empty_stdout && !agy_denied;
    let exit_code = status.and_then(|s| s.code());
    let raw_summary = format_exec_summary(
        ok,
        timed_out,
        agy_denied,
        exit_code,
        timeout,
        &stdout_clean,
        &stderr_clean,
    );

    Ok(ExecResult {
        ok,
        timed_out,
        exit_code,
        summary: sanitize_summary(&raw_summary),
    })
}

/// Detects Antigravity (`agy`) headless permission soft-denial markers on `stderr`
/// after stripping ANSI escape sequences and control characters across the full input.
fn agy_stderr_soft_denied(stderr_text: &str) -> bool {
    let clean = mixtape_core::dream::sanitize_summary(stderr_text, stderr_text.len());
    let lower = clean.to_ascii_lowercase();
    lower.contains("jetski: no output produced")
        || lower.contains("headless mode cannot prompt for")
}

fn format_exec_summary(
    ok: bool,
    timed_out: bool,
    agy_denied: bool,
    exit_code: Option<i32>,
    timeout: Duration,
    stdout_text: &str,
    stderr_text: &str,
) -> String {
    let out_trim = stdout_text.trim();
    let err_trim = stderr_text.trim();
    let detail = if err_trim.is_empty() {
        out_trim
    } else {
        err_trim
    };
    if timed_out {
        if detail.is_empty() {
            format!("Dream pass timed out after {}s.", timeout.as_secs())
        } else {
            format!(
                "Dream pass timed out after {}s.\n{detail}",
                timeout.as_secs()
            )
        }
    } else if ok {
        out_trim.to_owned()
    } else {
        let head = if agy_denied {
            "Dream agent was denied a required headless permission.".to_owned()
        } else {
            match exit_code {
                Some(0) => "Dream agent exited 0 without producing output.".to_owned(),
                Some(code) => format!("Dream agent exited with status {code}."),
                None => "Dream agent terminated by signal.".to_owned(),
            }
        };
        if detail.is_empty() {
            head
        } else {
            format!("{head}\n{detail}")
        }
    }
}

// ---------------------------------------------------------------- status, run, maybe

fn signed_knowledge_dir(paths: &Paths) -> PathBuf {
    paths.sources.join("knowledge")
}

fn effective_last_dream_at(status: &DreamStatus) -> Option<u64> {
    status
        .last_run
        .as_ref()
        .filter(|r| r.ok)
        .map(|r| r.at)
        .or(status.last_deep_at)
}

fn config_from_status(status: &DreamStatus) -> DreamConfig {
    DreamConfig {
        enabled: status.enabled,
        cadence: status.cadence,
        session_threshold: status.session_threshold,
        deep_interval_days: status.deep_interval_days,
        machine: status.machine.clone(),
        agent: status.agent,
        scopes: status.scopes,
    }
}

/// Options parsed for `mxtp dream run`.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct RunOptions {
    pub mode: Option<DreamMode>,
    pub agent: Option<DreamAgent>,
    pub dry_run: bool,
}

/// Parses CLI arguments for `mxtp dream run ...`.
///
/// # Errors
/// Returns a plain-English error for conflicting or unknown flags.
pub fn parse_run_options(args: &[&str]) -> Result<RunOptions, String> {
    let mut opts = RunOptions::default();
    let mut i = 0;
    while i < args.len() {
        match args[i] {
            "--light" => {
                if opts.mode == Some(DreamMode::Deep) {
                    return Err("cannot pass both --light and --deep".to_owned());
                }
                opts.mode = Some(DreamMode::Light);
            }
            "--deep" => {
                if opts.mode == Some(DreamMode::Light) {
                    return Err("cannot pass both --light and --deep".to_owned());
                }
                opts.mode = Some(DreamMode::Deep);
            }
            "--dry-run" => opts.dry_run = true,
            "--agent" => {
                let Some(slug) = args.get(i + 1) else {
                    return Err(
                        "--agent requires an agent name (claude-code, codex, opencode, antigravity, gemini, pi)"
                            .to_owned(),
                    );
                };
                opts.agent = Some(parse_agent_or_err(slug)?);
                i += 1;
            }
            arg if arg.starts_with("--agent=") => {
                let slug = arg.trim_start_matches("--agent=");
                opts.agent = Some(parse_agent_or_err(slug)?);
            }
            other => {
                return Err(format!("unknown option `{other}`.\n{DREAM_USAGE}"));
            }
        }
        i += 1;
    }
    Ok(opts)
}

fn parse_agent_or_err(slug: &str) -> Result<DreamAgent, String> {
    DreamAgent::parse(slug).ok_or_else(|| {
        format!(
            "unknown dreaming agent `{slug}` (supported: claude-code, codex, opencode, antigravity, gemini, pi)"
        )
    })
}

/// Clearable CLI configuration field (distinguishing unset, explicit clear, and explicit value).
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Clearable<T> {
    Clear,
    Set(T),
}

/// Options parsed for `mxtp dream configure ...`.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ConfigureOptions {
    pub enabled: Option<bool>,
    pub memory: Option<DreamScopeMode>,
    pub instructions: Option<DreamScopeMode>,
    pub skills: Option<DreamScopeMode>,
    pub cadence: Option<DreamCadence>,
    pub session_threshold: Option<u32>,
    pub deep_interval_days: Option<u32>,
    pub machine: Option<Clearable<String>>,
    pub agent: Option<Clearable<DreamAgent>>,
    pub json: bool,
}

impl ConfigureOptions {
    /// Whether any configuration field was specified on the command line.
    #[must_use]
    pub const fn has_changes(&self) -> bool {
        self.enabled.is_some()
            || self.memory.is_some()
            || self.instructions.is_some()
            || self.skills.is_some()
            || self.cadence.is_some()
            || self.session_threshold.is_some()
            || self.deep_interval_days.is_some()
            || self.machine.is_some()
            || self.agent.is_some()
    }
}

fn parse_scope_or_err(flag: &str, raw: &str) -> Result<DreamScopeMode, String> {
    DreamScopeMode::parse(raw)
        .ok_or_else(|| format!("{flag} takes off, suggest, or on (got `{raw}`)"))
}

fn parse_bool_flag(flag: &str, raw: &str) -> Result<bool, String> {
    match raw.trim().to_ascii_lowercase().as_str() {
        "true" | "on" | "yes" | "1" => Ok(true),
        "false" | "off" | "no" | "0" => Ok(false),
        _ => Err(format!("{flag} takes true or false (got `{raw}`)")),
    }
}

/// Parses CLI arguments for `mxtp dream configure ...`.
///
/// # Errors
/// Returns a plain-English error for invalid, conflicting, or unknown flags.
#[allow(clippy::too_many_lines)]
pub fn parse_configure_options(args: &[&str]) -> Result<ConfigureOptions, String> {
    let mut opts = ConfigureOptions::default();
    let mut i = 0;
    while i < args.len() {
        let arg = args[i];
        let take_val = |idx: &mut usize, flag: &str| -> Result<&str, String> {
            let Some(v) = args.get(*idx + 1) else {
                return Err(format!("{flag} requires a value"));
            };
            *idx += 1;
            Ok(v)
        };
        if arg == "--json" {
            opts.json = true;
        } else if arg == "--enable" {
            if opts.enabled == Some(false) {
                return Err("cannot pass both --enable and --disable".to_owned());
            }
            opts.enabled = Some(true);
        } else if arg == "--disable" {
            if opts.enabled == Some(true) {
                return Err("cannot pass both --enable and --disable".to_owned());
            }
            opts.enabled = Some(false);
        } else if arg == "--enabled" {
            let v = take_val(&mut i, "--enabled")?;
            opts.enabled = Some(parse_bool_flag("--enabled", v)?);
        } else if let Some(v) = arg.strip_prefix("--enabled=") {
            opts.enabled = Some(parse_bool_flag("--enabled", v)?);
        } else if arg == "--memory" {
            let v = take_val(&mut i, "--memory")?;
            opts.memory = Some(parse_scope_or_err("--memory", v)?);
        } else if let Some(v) = arg.strip_prefix("--memory=") {
            opts.memory = Some(parse_scope_or_err("--memory", v)?);
        } else if arg == "--instructions" {
            let v = take_val(&mut i, "--instructions")?;
            opts.instructions = Some(parse_scope_or_err("--instructions", v)?);
        } else if let Some(v) = arg.strip_prefix("--instructions=") {
            opts.instructions = Some(parse_scope_or_err("--instructions", v)?);
        } else if arg == "--skills" {
            let v = take_val(&mut i, "--skills")?;
            opts.skills = Some(parse_scope_or_err("--skills", v)?);
        } else if let Some(v) = arg.strip_prefix("--skills=") {
            opts.skills = Some(parse_scope_or_err("--skills", v)?);
        } else if arg == "--cadence" {
            let v = take_val(&mut i, "--cadence")?;
            opts.cadence = Some(DreamCadence::parse(v).ok_or_else(|| {
                format!("unknown cadence `{v}` (supported: both, daily, weekly, sessions, manual)")
            })?);
        } else if let Some(v) = arg.strip_prefix("--cadence=") {
            opts.cadence = Some(DreamCadence::parse(v).ok_or_else(|| {
                format!("unknown cadence `{v}` (supported: both, daily, weekly, sessions, manual)")
            })?);
        } else if arg == "--sessions" {
            let v = take_val(&mut i, "--sessions")?;
            opts.session_threshold = Some(
                v.parse::<u32>()
                    .map_err(|_| format!("--sessions must be a whole number (got `{v}`)"))?,
            );
        } else if let Some(v) = arg.strip_prefix("--sessions=") {
            opts.session_threshold = Some(
                v.parse::<u32>()
                    .map_err(|_| format!("--sessions must be a whole number (got `{v}`)"))?,
            );
        } else if arg == "--deep-days" {
            let v = take_val(&mut i, "--deep-days")?;
            opts.deep_interval_days = Some(
                v.parse::<u32>()
                    .map_err(|_| format!("--deep-days must be a whole number (got `{v}`)"))?,
            );
        } else if let Some(v) = arg.strip_prefix("--deep-days=") {
            opts.deep_interval_days = Some(
                v.parse::<u32>()
                    .map_err(|_| format!("--deep-days must be a whole number (got `{v}`)"))?,
            );
        } else if arg == "--machine" {
            let v = take_val(&mut i, "--machine")?;
            opts.machine = Some(if v.eq_ignore_ascii_case("none") || v.trim().is_empty() {
                Clearable::Clear
            } else {
                Clearable::Set(v.trim().to_owned())
            });
        } else if let Some(v) = arg.strip_prefix("--machine=") {
            opts.machine = Some(if v.eq_ignore_ascii_case("none") || v.trim().is_empty() {
                Clearable::Clear
            } else {
                Clearable::Set(v.trim().to_owned())
            });
        } else if arg == "--agent" {
            let v = take_val(&mut i, "--agent")?;
            opts.agent = Some(if v.eq_ignore_ascii_case("none") || v.trim().is_empty() {
                Clearable::Clear
            } else {
                Clearable::Set(parse_agent_or_err(v)?)
            });
        } else if let Some(v) = arg.strip_prefix("--agent=") {
            opts.agent = Some(if v.eq_ignore_ascii_case("none") || v.trim().is_empty() {
                Clearable::Clear
            } else {
                Clearable::Set(parse_agent_or_err(v)?)
            });
        } else {
            return Err(format!("unknown option `{arg}`.\n{DREAM_USAGE}"));
        }
        i += 1;
    }
    Ok(opts)
}

/// Entrypoint for `mxtp dream <subcommand> ...`.
///
/// # Errors
/// Returns an error string on invalid arguments or command failure.
pub fn run_cli(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    match args {
        ["status"] => cli_status(paths, false),
        ["status", "--json"] => cli_status(paths, true),
        ["configure", rest @ ..] => {
            let opts = parse_configure_options(rest)?;
            cli_configure(paths, &opts)
        }
        ["run", rest @ ..] => {
            let opts = parse_run_options(rest)?;
            cli_run(paths, opts)
        }
        ["maybe"] => cli_maybe(paths),
        ["-h" | "--help" | "help"] => {
            println!("{DREAM_USAGE}");
            Ok(ExitCode::SUCCESS)
        }
        _ => Err(DREAM_USAGE.to_owned()),
    }
}

fn build_configure_payload(opts: &ConfigureOptions) -> serde_json::Value {
    let mut body = serde_json::Map::new();
    if let Some(en) = opts.enabled {
        body.insert("enabled".to_owned(), serde_json::Value::Bool(en));
    }
    if let Some(m) = opts.memory {
        body.insert(
            "memory".to_owned(),
            serde_json::Value::String(m.id().to_owned()),
        );
    }
    if let Some(i) = opts.instructions {
        body.insert(
            "instructions".to_owned(),
            serde_json::Value::String(i.id().to_owned()),
        );
    }
    if let Some(s) = opts.skills {
        body.insert(
            "skills".to_owned(),
            serde_json::Value::String(s.id().to_owned()),
        );
    }
    if let Some(c) = opts.cadence {
        body.insert(
            "cadence".to_owned(),
            serde_json::Value::String(c.id().to_owned()),
        );
    }
    if let Some(n) = opts.session_threshold {
        body.insert(
            "session_threshold".to_owned(),
            serde_json::Value::Number(serde_json::Number::from(n)),
        );
    }
    if let Some(d) = opts.deep_interval_days {
        body.insert(
            "deep_interval_days".to_owned(),
            serde_json::Value::Number(serde_json::Number::from(d)),
        );
    }
    if let Some(m) = &opts.machine {
        body.insert(
            "machine".to_owned(),
            match m {
                Clearable::Set(name) => serde_json::Value::String(name.clone()),
                Clearable::Clear => serde_json::Value::Null,
            },
        );
    }
    if let Some(a) = &opts.agent {
        body.insert(
            "agent".to_owned(),
            match a {
                Clearable::Set(ag) => serde_json::Value::String(ag.id().to_owned()),
                Clearable::Clear => serde_json::Value::Null,
            },
        );
    }
    serde_json::Value::Object(body)
}

fn print_scopes_from_json(scopes: &serde_json::Value) {
    let mem = scopes
        .get("memory")
        .and_then(serde_json::Value::as_str)
        .unwrap_or("on");
    let inst = scopes
        .get("instructions")
        .and_then(serde_json::Value::as_str)
        .unwrap_or("suggest");
    let skills = scopes
        .get("skills")
        .and_then(serde_json::Value::as_str)
        .unwrap_or("suggest");
    println!("Scopes: Memory={mem}, Instructions={inst}, Skills={skills}");
}

fn cli_configure(paths: &Paths, opts: &ConfigureOptions) -> Result<ExitCode, String> {
    let cli = CliConfig::load(&paths.cli)?;
    let mut io = crate::cli::Live {
        hub: cli.hub,
        token: cli.token,
    };
    if !opts.has_changes() {
        let v = io.call("GET", "/api/admin/dream", None)?;
        if opts.json {
            println!(
                "{}",
                serde_json::to_string_pretty(&v).unwrap_or_else(|_| v.to_string())
            );
            return Ok(ExitCode::SUCCESS);
        }
        let enabled = v
            .get("enabled")
            .and_then(serde_json::Value::as_bool)
            .unwrap_or(false);
        println!("Enabled: {}", if enabled { "yes" } else { "no" });
        if let Some(scopes) = v.get("scopes") {
            print_scopes_from_json(scopes);
        }
        if let Some(cadence) = v.get("cadence").and_then(serde_json::Value::as_str) {
            println!("Cadence: {cadence}");
        }
        if let Some(m) = v.get("machine").and_then(serde_json::Value::as_str) {
            println!("Machine: {m}");
        }
        if let Some(a) = v.get("agent").and_then(serde_json::Value::as_str) {
            println!("Agent: {a}");
        }
        return Ok(ExitCode::SUCCESS);
    }

    let payload = build_configure_payload(opts);
    let resp = io.call("PATCH", "/api/admin/dream", Some(&payload))?;
    if opts.json {
        println!(
            "{}",
            serde_json::to_string_pretty(&resp).unwrap_or_else(|_| resp.to_string())
        );
        return Ok(ExitCode::SUCCESS);
    }
    if let Some(msg) = resp.get("message").and_then(serde_json::Value::as_str) {
        println!("{msg}");
    }
    if let Some(scopes) = resp.pointer("/dream/scopes") {
        print_scopes_from_json(scopes);
    }
    Ok(ExitCode::SUCCESS)
}

/// `mxtp dream status [--json]`: prints policy, scopes, assignment, local sessions, due state, and last run.
#[allow(clippy::too_many_lines)]
fn cli_status(paths: &Paths, json_out: bool) -> Result<ExitCode, String> {
    let config = Config::load(&paths.config)?;
    let local_cfg = builtin_dream::config(Some(&signed_knowledge_dir(paths)));
    let hub_status = http::dream_status(&config.hub, &config.token);

    let (policy, status_opt) = match &hub_status {
        Ok(s) => (
            local_cfg.clone().unwrap_or_else(|| config_from_status(s)),
            Some(s),
        ),
        Err(e) => {
            if !json_out {
                eprintln!(
                    "note: couldn't fetch dream status from hub ({e}); using local signed policy"
                );
            }
            (local_cfg.unwrap_or_default(), None)
        }
    };

    let now = release::now_secs();
    let last_dream_at = status_opt.and_then(effective_last_dream_at);
    let last_deep_at = status_opt.and_then(|s| s.last_deep_at);
    let sessions = count_recent_sessions(&paths.home, last_dream_at.unwrap_or(0));
    let assigned_here = policy
        .machine
        .as_deref()
        .is_some_and(|m| m.eq_ignore_ascii_case(&config.machine));
    let due = policy.is_due(now, last_dream_at, sessions);
    let next_mode = policy.recommended_mode(now, last_deep_at);

    if json_out {
        let out = serde_json::json!({
            "enabled": policy.enabled,
            "any_scope_active": policy.scopes.any_active(),
            "scopes": policy.scopes,
            "cadence": policy.cadence,
            "session_threshold": policy.session_threshold,
            "deep_interval_days": policy.deep_interval_days,
            "machine": policy.machine,
            "this_machine": config.machine,
            "assigned_here": assigned_here,
            "agent": policy.agent,
            "sessions_since_last": sessions,
            "due": due,
            "next_mode": next_mode,
            "active_pass": is_locked(&paths.dream_lock),
            "last_run": status_opt.and_then(|s| s.last_run.as_ref()),
            "last_deep_at": last_deep_at,
        });
        println!(
            "{}",
            serde_json::to_string_pretty(&out).unwrap_or_else(|_| out.to_string())
        );
        return Ok(ExitCode::SUCCESS);
    }

    println!("Enabled: {}", if policy.enabled { "yes" } else { "no" });
    println!(
        "Scopes: Memory={}, Instructions={}, Skills={}{}",
        policy.scopes.memory.label(),
        policy.scopes.instructions.label(),
        policy.scopes.skills.label(),
        if policy.enabled && !policy.scopes.any_active() {
            " (all scopes Off — scheduled passes paused)"
        } else {
            ""
        }
    );
    println!(
        "Schedule: {} (deep audit every {} days)",
        policy.cadence.label(policy.session_threshold),
        policy.deep_interval_days
    );
    match &policy.machine {
        Some(m) => println!(
            "Machine: {m} (this machine: {}{})",
            config.machine,
            if assigned_here { " — assigned" } else { "" }
        ),
        None => println!("Machine: unassigned (this machine: {})", config.machine),
    }
    match policy.agent {
        Some(a) => {
            let installed = if agent_in_path(a) {
                "installed"
            } else {
                "not found on PATH"
            };
            println!("Agent: {} (`{}`, {installed})", a.display_name(), a.id());
        }
        None => println!("Agent: not configured"),
    }
    println!("Sessions since last dream: {sessions}");
    if due {
        println!(
            "Due now: yes (recommended mode: {})",
            next_mode.display_name()
        );
    } else {
        println!("Due now: no (next mode: {})", next_mode.display_name());
    }
    if is_locked(&paths.dream_lock) {
        println!("Active pass: running now (dream.lock held)");
    }
    if in_backoff(&paths.dream_last_attempt, now)
        && let Some(last) = read_last_attempt(&paths.dream_last_attempt)
    {
        let remaining_mins = FAILURE_BACKOFF_SECS
            .saturating_sub(now.saturating_sub(last))
            .div_ceil(60);
        println!("Failure backoff: active (~{remaining_mins}m remaining)");
    }
    if let Some(last) = status_opt.and_then(|s| s.last_run.as_ref()) {
        println!(
            "Last run: {} · {} · {} on {} · {} ({} sessions)",
            last.at,
            if last.ok { "ok" } else { "failed" },
            last.mode.display_name(),
            last.machine,
            last.agent.display_name(),
            last.sessions_scanned
        );
        if !last.summary.is_empty() {
            let first_line = last.summary.lines().next().unwrap_or("");
            println!("Last summary: {first_line}");
        }
    } else {
        println!("Last run: none");
    }

    Ok(ExitCode::SUCCESS)
}

/// Result of running one dreaming pass (`run_pass_with`).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RunOutcome {
    pub report: DreamRunReport,
    pub report_posted: bool,
}

/// Runs one dreaming pass with default scopes, explicit timeout, and optional `PATH` override.
///
/// # Errors
/// Returns an error if the lock is already held, the lock path is unsafe, or the agent
/// binary cannot be spawned.
#[allow(clippy::too_many_arguments)]
pub fn run_pass_with(
    paths: &Paths,
    config: &Config,
    agent: DreamAgent,
    mode: DreamMode,
    sessions_scanned: u32,
    timeout: Duration,
    path_override: Option<&OsStr>,
    now_fn: impl Fn() -> u64,
) -> Result<RunOutcome, String> {
    run_pass_with_scopes(
        paths,
        config,
        agent,
        mode,
        DreamScopes::default(),
        sessions_scanned,
        timeout,
        path_override,
        now_fn,
    )
}

/// Runs one dreaming pass with explicit `scopes`, timeout, and optional `PATH` override.
///
/// # Errors
/// Returns an error if all scopes are `Off`, the lock is already held, the lock path is
/// unsafe, or the agent binary cannot be spawned.
#[allow(clippy::too_many_arguments)]
pub fn run_pass_with_scopes(
    paths: &Paths,
    config: &Config,
    agent: DreamAgent,
    mode: DreamMode,
    scopes: DreamScopes,
    sessions_scanned: u32,
    timeout: Duration,
    path_override: Option<&OsStr>,
    now_fn: impl Fn() -> u64,
) -> Result<RunOutcome, String> {
    if !scopes.any_active() {
        return Err("all Dreaming scopes (Memory, Instructions, Skills) are set to Off".to_owned());
    }
    let Some(_lock) = acquire_lock(&paths.dream_lock)? else {
        return Err("another dream pass is already running on this machine".to_owned());
    };
    let prompt = build_prompt_with_context(
        mode,
        sessions_scanned,
        scopes,
        Some(&config.machine),
        Some(now_fn()),
    );
    let exec =
        execute_agent_with_scopes(agent, &prompt, &paths.home, timeout, path_override, scopes)?;
    let report = DreamRunReport {
        at: now_fn(),
        machine: config.machine.clone(),
        agent,
        mode,
        ok: exec.ok,
        summary: exec.summary,
        sessions_scanned,
        notes_before: None,
        notes_after: None,
    };
    let report_posted = match http::dream_report(&config.hub, &config.token, &report) {
        Ok(()) => true,
        Err(e) => {
            eprintln!("note: couldn't post dream report to hub: {e}");
            false
        }
    };
    if report.ok && report_posted {
        clear_attempt(&paths.dream_last_attempt);
    }
    Ok(RunOutcome {
        report,
        report_posted,
    })
}

/// Resolves effective scopes from optional local signed policy and optional Hub status:
/// when both are present, intersects them per surface (`Off < Suggest < On`) so Hub
/// downgrades take effect immediately while an unsigned Hub response can never escalate
/// past the local signed policy.
#[must_use]
pub fn effective_scopes_for(local: Option<DreamScopes>, hub: Option<DreamScopes>) -> DreamScopes {
    match (local, hub) {
        (Some(l), Some(h)) => l.intersect_stricter(h),
        (Some(l), None) => l,
        (None, Some(h)) => h,
        (None, None) => DreamScopes::default(),
    }
}

/// `mxtp dream run [--light | --deep] [--agent <slug>] [--dry-run]`.
fn cli_run(paths: &Paths, opts: RunOptions) -> Result<ExitCode, String> {
    let config = Config::load(&paths.config)?;
    let local_cfg = builtin_dream::config(Some(&signed_knowledge_dir(paths)));
    let hub_status = match http::dream_status(&config.hub, &config.token) {
        Ok(s) => Some(s),
        Err(e) => {
            eprintln!(
                "note: couldn't fetch dream status from hub ({e}); using local signed policy"
            );
            None
        }
    };
    let effective_scopes = effective_scopes_for(
        local_cfg.as_ref().map(|c| c.scopes),
        hub_status.as_ref().map(|s| s.scopes),
    );
    let policy = local_cfg
        .or_else(|| hub_status.as_ref().map(config_from_status))
        .unwrap_or_default();

    if !effective_scopes.any_active() {
        println!(
            "Skipping Dreaming pass: all scopes (Memory, Instructions, Skills) are set to Off. \
             Enable at least one in Settings → Dreaming or via `mxtp dream configure`."
        );
        return Ok(ExitCode::SUCCESS);
    }

    let agent = opts.agent.or(policy.agent).ok_or_else(|| {
        "no dreaming agent configured; pass --agent <claude-code|codex|opencode|antigravity|gemini|pi> or choose one in Settings → Dreaming".to_owned()
    })?;

    let now = release::now_secs();
    let last_dream_at = hub_status.as_ref().and_then(effective_last_dream_at);
    let last_deep_at = hub_status.as_ref().and_then(|s| s.last_deep_at);
    let mode = opts
        .mode
        .unwrap_or_else(|| policy.recommended_mode(now, last_deep_at));
    let sessions_scanned = count_recent_sessions(&paths.home, last_dream_at.unwrap_or(0));
    let prompt = build_prompt_with_context(
        mode,
        sessions_scanned,
        effective_scopes,
        Some(&config.machine),
        Some(now),
    );
    let cmd = build_command_for_scopes(agent, &prompt, Some(&paths.home), effective_scopes);

    if opts.dry_run {
        println!("Dry run (no agent invoked, no report posted):");
        println!("Agent: {} (`{}`)", agent.display_name(), agent.id());
        println!("Mode: {}", mode.display_name());
        println!(
            "Scopes: Memory={}, Instructions={}, Skills={}",
            effective_scopes.memory.label(),
            effective_scopes.instructions.label(),
            effective_scopes.skills.label()
        );
        println!("Sessions since last dream: {sessions_scanned}");
        println!("Command: {} {:?}", cmd.program, cmd.args);
        println!("Prompt:\n{prompt}");
        return Ok(ExitCode::SUCCESS);
    }

    if !agent_in_path(agent) {
        return Err(format!(
            "{} (`{}`) was not found on PATH",
            agent.display_name(),
            cmd.program
        ));
    }

    let outcome = run_pass_with_scopes(
        paths,
        &config,
        agent,
        mode,
        effective_scopes,
        sessions_scanned,
        DEFAULT_TIMEOUT,
        None,
        release::now_secs,
    )?;

    println!(
        "Dream pass ({}, {}) {}",
        outcome.report.mode.display_name(),
        outcome.report.agent.display_name(),
        if outcome.report.ok {
            "succeeded"
        } else {
            "failed"
        }
    );
    if !outcome.report.summary.is_empty() {
        println!("{}", outcome.report.summary);
    }
    if outcome.report.ok {
        Ok(ExitCode::SUCCESS)
    } else {
        Ok(ExitCode::FAILURE)
    }
}

/// Outcome of `mxtp dream maybe` for tests and diagnostics.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum MaybeOutcome {
    SkippedRecursive,
    SkippedUnpaired,
    SkippedDisabled,
    SkippedNoActiveScopes,
    SkippedManual,
    SkippedWrongMachine,
    SkippedNoAgent,
    SkippedAgentNotInstalled,
    SkippedBackoff,
    SkippedLocked,
    SkippedHubUnavailable,
    SkippedNotDue,
    Ran(RunOutcome),
}

/// Evaluates whether a scheduled background dream pass is due on this machine, and runs
/// it if and only if all recursion, policy, machine, agent, lock, and backoff guards pass.
///
/// # Errors
/// Returns an error only if the local lock path is unsafe or an I/O failure prevents
/// recording the attempt when a pass is actually due.
#[allow(clippy::too_many_lines)]
pub fn maybe_with(
    paths: &Paths,
    timeout: Duration,
    path_override: Option<&OsStr>,
    now_fn: impl Fn() -> u64,
) -> Result<MaybeOutcome, String> {
    if std::env::var_os(DREAM_ACTIVE_ENV).is_some() {
        return Ok(MaybeOutcome::SkippedRecursive);
    }
    let Ok(config) = Config::load(&paths.config) else {
        return Ok(MaybeOutcome::SkippedUnpaired);
    };
    let Some(policy) = builtin_dream::config(Some(&signed_knowledge_dir(paths))) else {
        return Ok(MaybeOutcome::SkippedDisabled);
    };
    if !policy.enabled {
        return Ok(MaybeOutcome::SkippedDisabled);
    }
    if !policy.scopes.any_active() {
        return Ok(MaybeOutcome::SkippedNoActiveScopes);
    }
    if policy.cadence == DreamCadence::Manual {
        return Ok(MaybeOutcome::SkippedManual);
    }
    if !policy
        .machine
        .as_deref()
        .is_some_and(|m| m.eq_ignore_ascii_case(&config.machine))
    {
        return Ok(MaybeOutcome::SkippedWrongMachine);
    }
    let Some(agent) = policy.agent else {
        return Ok(MaybeOutcome::SkippedNoAgent);
    };
    let search_path =
        path_override.map_or_else(|| std::env::var_os("PATH"), |p| Some(p.to_os_string()));
    if find_in_path_env(executable_name(agent), search_path.as_deref()).is_none() {
        return Ok(MaybeOutcome::SkippedAgentNotInstalled);
    }
    let now = now_fn();
    if in_backoff(&paths.dream_last_attempt, now) {
        return Ok(MaybeOutcome::SkippedBackoff);
    }
    if is_locked(&paths.dream_lock) {
        return Ok(MaybeOutcome::SkippedLocked);
    }

    let Ok(status) = http::dream_status(&config.hub, &config.token) else {
        return Ok(MaybeOutcome::SkippedHubUnavailable);
    };
    if !status.enabled {
        return Ok(MaybeOutcome::SkippedDisabled);
    }
    let effective_scopes = policy.scopes.intersect_stricter(status.scopes);
    if !effective_scopes.any_active() {
        return Ok(MaybeOutcome::SkippedNoActiveScopes);
    }
    if !status
        .machine
        .as_deref()
        .is_some_and(|m| m.eq_ignore_ascii_case(&config.machine))
    {
        return Ok(MaybeOutcome::SkippedWrongMachine);
    }

    let last_dream_at = effective_last_dream_at(&status);
    let sessions = count_recent_sessions(&paths.home, last_dream_at.unwrap_or(0));
    if !policy.is_due(now, last_dream_at, sessions) {
        return Ok(MaybeOutcome::SkippedNotDue);
    }

    let Some(_lock) = acquire_lock(&paths.dream_lock)? else {
        return Ok(MaybeOutcome::SkippedLocked);
    };

    // Record attempt before spawning so crashes, timeouts, or failures back off for 60m.
    record_attempt(&paths.dream_last_attempt, now)?;

    let mode = policy.recommended_mode(now, status.last_deep_at);
    let prompt = build_prompt_with_context(
        mode,
        sessions,
        effective_scopes,
        Some(&config.machine),
        Some(now),
    );
    let exec = match execute_agent_with_scopes(
        agent,
        &prompt,
        &paths.home,
        timeout,
        path_override,
        effective_scopes,
    ) {
        Ok(res) => res,
        Err(e) => ExecResult {
            ok: false,
            timed_out: false,
            exit_code: None,
            summary: sanitize_summary(&e),
        },
    };
    let report = DreamRunReport {
        at: now_fn(),
        machine: config.machine.clone(),
        agent,
        mode,
        ok: exec.ok,
        summary: exec.summary,
        sessions_scanned: sessions,
        notes_before: None,
        notes_after: None,
    };
    let report_posted = http::dream_report(&config.hub, &config.token, &report).is_ok();
    if report.ok && report_posted {
        clear_attempt(&paths.dream_last_attempt);
    }

    Ok(MaybeOutcome::Ran(RunOutcome {
        report,
        report_posted,
    }))
}

fn cli_maybe(paths: &Paths) -> Result<ExitCode, String> {
    match maybe_with(paths, DEFAULT_TIMEOUT, None, release::now_secs)? {
        MaybeOutcome::Ran(out) if !out.report.ok => Ok(ExitCode::FAILURE),
        _ => Ok(ExitCode::SUCCESS),
    }
}

// ---------------------------------------------------------------- background scheduler hook

/// Builds the `systemd-run` argument list for launching `mxtp dream maybe` as an
/// independent transient user service unit (`--no-block --collect --quiet`) outside
/// `mxtp.service`'s cgroup and `ProtectSystem=strict` mount namespace.
#[must_use]
pub fn systemd_run_maybe_args(exe: &Path, path_env: Option<&str>) -> Vec<String> {
    let mut args = vec![
        "--user".to_owned(),
        "--no-block".to_owned(),
        "--collect".to_owned(),
        "--quiet".to_owned(),
    ];
    if let Some(p) = path_env.filter(|p| !p.is_empty()) {
        args.push(format!("--setenv=PATH={p}"));
    }
    args.push("--".to_owned());
    args.push(exe.to_string_lossy().into_owned());
    args.push("dream".to_owned());
    args.push("maybe".to_owned());
    args
}

/// Checks whether `spawn_maybe_if_due` should spawn a detached `mxtp dream maybe` at `now`,
/// recording `dream-last-check` to throttle idle sync passes to at most once every 15 minutes.
/// Writes nothing when Dreaming is off, manual, assigned elsewhere, or throttled.
#[must_use]
pub fn claim_spawn_slot(
    paths: &Paths,
    config: &Config,
    now: u64,
    path_override: Option<&OsStr>,
) -> bool {
    if std::env::var_os(DREAM_ACTIVE_ENV).is_some() {
        return false;
    }
    let Some(policy) = builtin_dream::config(Some(&signed_knowledge_dir(paths))) else {
        return false;
    };
    if !policy.any_active() || policy.cadence == DreamCadence::Manual {
        return false;
    }
    if !policy
        .machine
        .as_deref()
        .is_some_and(|m| m.eq_ignore_ascii_case(&config.machine))
    {
        return false;
    }
    let Some(agent) = policy.agent else {
        return false;
    };
    let search_path =
        path_override.map_or_else(|| std::env::var_os("PATH"), |p| Some(p.to_os_string()));
    if find_in_path_env(executable_name(agent), search_path.as_deref()).is_none() {
        return false;
    }
    if in_backoff(&paths.dream_last_attempt, now)
        || in_check_throttle(&paths.dream_last_check, now)
        || is_locked(&paths.dream_lock)
    {
        return false;
    }
    let _ = record_attempt(&paths.dream_last_check, now);
    true
}

/// Spawns `mxtp dream maybe` detached after a successful real sync pass when the signed
/// `mixtape/dream.toml` enables automatic dreaming on this machine, the configured agent is
/// installed, and recursion, throttle, backoff, and `dream.lock` guards all allow it.
///
/// Never blocks, never writes any file when Dreaming is off or throttled, and never fails
/// a sync pass.
pub fn spawn_maybe_if_due(paths: &Paths, config: &Config) {
    let now = release::now_secs();
    if !claim_spawn_slot(paths, config, now, None) {
        return;
    }
    let Ok(exe) = std::env::current_exe() else {
        return;
    };
    let exe = exe.to_str().map_or_else(
        || exe.clone(),
        |s| PathBuf::from(s.strip_suffix(" (deleted)").unwrap_or(s)),
    );

    let in_systemd = cfg!(target_os = "linux") && std::env::var_os("INVOCATION_ID").is_some();
    if in_systemd
        && let Some(sr) = find_in_path_env("systemd-run", std::env::var_os("PATH").as_deref())
    {
        let path_str = std::env::var("PATH").ok();
        let args = systemd_run_maybe_args(&exe, path_str.as_deref());
        // Fast D-Bus enqueue of an independent transient user service unit; falls back to
        // direct detached spawn below if `systemd-run` fails or exits non-zero.
        let enqueued = Command::new(sr)
            .args(&args)
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .status()
            .is_ok_and(|s| s.success());
        if enqueued {
            return;
        }
    }

    if let Ok(mut child) = Command::new(&exe)
        .args(["dream", "maybe"])
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
    {
        // Reap in a tiny background thread so long-lived `mxtp daemon` never accumulates zombies,
        // while one-shot `mxtp run` returns immediately without waiting.
        let _ = std::thread::spawn(move || {
            let _ = child.wait();
        });
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn build_command_maps_all_six_agents_with_option_termination_and_no_shell() {
        let prompt = "-p --dangerous; $(rm -rf /)";
        assert_eq!(
            build_command(DreamAgent::ClaudeCode, prompt),
            AgentCommand {
                program: "claude",
                args: vec![
                    "-p".into(),
                    "--disallowedTools".into(),
                    claude_dream_disallowed_tools(DreamScopes::default()).join(","),
                    "--".into(),
                    prompt.into(),
                ],
            }
        );
        assert_eq!(
            build_command(DreamAgent::Codex, prompt),
            AgentCommand {
                program: "codex",
                args: vec![
                    "exec".into(),
                    "--skip-git-repo-check".into(),
                    "--color".into(),
                    "never".into(),
                    "--".into(),
                    prompt.into(),
                ],
            }
        );
        assert_eq!(
            build_command(DreamAgent::OpenCode, prompt),
            AgentCommand {
                program: "opencode",
                args: vec!["run".into(), "--".into(), prompt.into()],
            }
        );
        assert_eq!(
            build_command(DreamAgent::Antigravity, prompt),
            AgentCommand {
                program: "agy",
                args: vec![
                    format!(
                        "--settings={}",
                        agy_dream_settings_json(None, DreamScopes::default())
                    ),
                    format!("--print={prompt}"),
                ],
            }
        );
        assert_eq!(
            build_command(DreamAgent::Pi, prompt),
            AgentCommand {
                program: "pi",
                args: vec!["-p".into(), "--".into(), prompt.into()],
            }
        );
        assert_eq!(
            build_command(DreamAgent::Gemini, prompt),
            AgentCommand {
                program: "gemini",
                args: vec![format!("--prompt={prompt}")],
            }
        );
    }

    #[test]
    fn systemd_run_maybe_args_builds_transient_service_with_optional_path() {
        let exe = Path::new("/home/u/.local/bin/mxtp");
        assert_eq!(
            systemd_run_maybe_args(exe, Some("/usr/local/bin:/usr/bin")),
            [
                "--user",
                "--no-block",
                "--collect",
                "--quiet",
                "--setenv=PATH=/usr/local/bin:/usr/bin",
                "--",
                "/home/u/.local/bin/mxtp",
                "dream",
                "maybe",
            ]
        );
        assert_eq!(
            systemd_run_maybe_args(exe, None),
            [
                "--user",
                "--no-block",
                "--collect",
                "--quiet",
                "--",
                "/home/u/.local/bin/mxtp",
                "dream",
                "maybe",
            ]
        );
        assert_eq!(
            systemd_run_maybe_args(exe, Some("")),
            [
                "--user",
                "--no-block",
                "--collect",
                "--quiet",
                "--",
                "/home/u/.local/bin/mxtp",
                "dream",
                "maybe",
            ]
        );
    }

    #[test]
    fn find_in_path_env_skips_empty_segments() {
        let tmp = tempfile::tempdir().unwrap();
        let bin = tmp.path().join("mytool");
        fs::write(&bin, "#!/bin/sh\n").unwrap();
        fs::set_permissions(&bin, fs::Permissions::from_mode(0o755)).unwrap();

        // Empty PATH segment must not match anything in cwd or fail.
        assert_eq!(find_in_path_env("mytool", Some(OsStr::new("::"))), None);
        let path = format!("::{}::", tmp.path().display());
        assert_eq!(
            find_in_path_env("mytool", Some(OsStr::new(&path))),
            Some(bin)
        );
    }

    #[test]
    fn parse_run_options_handles_flags_and_rejects_conflicts() {
        assert_eq!(parse_run_options(&[]).unwrap(), RunOptions::default());
        assert_eq!(
            parse_run_options(&["--light", "--agent", "codex", "--dry-run"]).unwrap(),
            RunOptions {
                mode: Some(DreamMode::Light),
                agent: Some(DreamAgent::Codex),
                dry_run: true,
            }
        );
        assert_eq!(
            parse_run_options(&["--deep", "--agent=opencode"]).unwrap(),
            RunOptions {
                mode: Some(DreamMode::Deep),
                agent: Some(DreamAgent::OpenCode),
                dry_run: false,
            }
        );
        assert_eq!(
            parse_run_options(&["--light", "--agent=antigravity"]).unwrap(),
            RunOptions {
                mode: Some(DreamMode::Light),
                agent: Some(DreamAgent::Antigravity),
                dry_run: false,
            }
        );
        assert!(parse_run_options(&["--light", "--deep"]).is_err());
        assert!(parse_run_options(&["--agent", "bash"]).is_err());
        assert!(parse_run_options(&["--agent"]).is_err());
        assert!(parse_run_options(&["--bogus"]).is_err());
    }

    #[test]
    fn sanitize_summary_masks_secrets_pem_ansi_and_truncates_utf8() {
        let raw = "\x1b[31mSummary ok\x1b[0m\x07\n\
            API_KEY=supersecretvalue123456\n\
            -----BEGIN RSA PRIVATE KEY-----\n\
            MIIEowIBAAKCAQEA/abc+def==\n\
            -----END RSA PRIVATE KEY-----\n\
            Clean tail";
        let out = sanitize_summary(raw);
        assert!(out.contains("Summary ok"), "{out}");
        assert!(out.contains("Clean tail"), "{out}");
        assert!(!out.contains('\x07'));
        assert!(!out.contains("[31m"), "{out}");
        assert!(!out.contains("supersecretvalue123456"), "{out}");
        assert!(!out.contains("MIIEowIBAAKCAQEA"), "{out}");

        let long = "é".repeat(3000);
        let truncated = sanitize_summary(&long);
        assert!(truncated.len() <= MAX_CLIENT_SUMMARY_BYTES);
        assert!(truncated.len() >= MAX_CLIENT_SUMMARY_BYTES - 4);
    }

    #[test]
    fn rolling_tail_keeps_last_64kib_of_verbose_output() {
        let mut big = "A".repeat(MAX_CAPTURE_BYTES + 8192);
        big.push_str("FINAL_DREAM_SUMMARY_TAIL");
        let buf = Mutex::new(VecDeque::new());
        read_rolling_tail(big.as_bytes(), MAX_CAPTURE_BYTES, &buf);
        let kept: Vec<u8> = buf.lock().unwrap().iter().copied().collect();
        assert_eq!(kept.len(), MAX_CAPTURE_BYTES);
        let text = String::from_utf8(kept).unwrap();
        assert!(text.ends_with("FINAL_DREAM_SUMMARY_TAIL"), "tail dropped");
    }

    #[test]
    fn lock_unlocks_on_drop_and_rejects_symlinks_and_overlapping_holders() {
        let tmp = tempfile::tempdir().unwrap();
        let lock_path = tmp.path().join("state/dream.lock");

        let guard = acquire_lock(&lock_path)
            .unwrap()
            .expect("first lock acquired");
        assert_eq!(
            fs::metadata(&lock_path).unwrap().permissions().mode() & 0o777,
            0o600
        );
        assert!(is_locked(&lock_path));
        assert!(
            acquire_lock(&lock_path).unwrap().is_none(),
            "second non-blocking lock must be rejected cleanly"
        );
        drop(guard);
        assert!(!is_locked(&lock_path));
        assert!(acquire_lock(&lock_path).unwrap().is_some());

        // Symlink lock path must be refused.
        let target = tmp.path().join("target.txt");
        fs::write(&target, b"keep").unwrap();
        let link = tmp.path().join("state/link.lock");
        std::os::unix::fs::symlink(&target, &link).unwrap();
        assert!(acquire_lock(&link).is_err());
        assert!(is_locked(&link));
    }

    #[test]
    fn backoff_and_check_throttle_enforce_windows() {
        let tmp = tempfile::tempdir().unwrap();
        let attempt = tmp.path().join("state/dream-last-attempt");
        let check = tmp.path().join("state/dream-last-check");
        let t0 = 1_700_000_000u64;

        assert!(!in_backoff(&attempt, t0));
        record_attempt(&attempt, t0).unwrap();
        assert_eq!(
            fs::metadata(&attempt).unwrap().permissions().mode() & 0o777,
            0o600
        );
        assert!(in_backoff(&attempt, t0));
        assert!(in_backoff(&attempt, t0 + FAILURE_BACKOFF_SECS - 1));
        assert!(!in_backoff(&attempt, t0 + FAILURE_BACKOFF_SECS));

        clear_attempt(&attempt);
        assert!(!in_backoff(&attempt, t0 + 10));

        assert!(!in_check_throttle(&check, t0));
        record_attempt(&check, t0).unwrap();
        assert!(in_check_throttle(&check, t0 + 60));
        assert!(in_check_throttle(&check, t0 + CHECK_THROTTLE_SECS - 1));
        assert!(!in_check_throttle(&check, t0 + CHECK_THROTTLE_SECS));
    }

    #[test]
    fn count_recent_sessions_counts_only_newer_regular_transcripts() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();

        let claude_proj = home.join(".claude/projects/repo-a");
        fs::create_dir_all(&claude_proj).unwrap();
        fs::write(claude_proj.join("s1.jsonl"), "{}\n").unwrap();
        fs::write(claude_proj.join("ignore.txt"), "x").unwrap();

        let codex_dir = home.join(".codex/sessions/2026/12/08");
        fs::create_dir_all(&codex_dir).unwrap();
        fs::write(codex_dir.join("rollout.jsonl"), "{}\n").unwrap();

        let pi_dir = home.join(".pi/agent/sessions/proj");
        fs::create_dir_all(&pi_dir).unwrap();
        fs::write(pi_dir.join("chat.jsonl"), "{}\n").unwrap();

        let agy_logs = home.join(".gemini/antigravity-cli/brain/conv0/.system_generated/logs");
        fs::create_dir_all(&agy_logs).unwrap();
        fs::write(agy_logs.join("transcript.jsonl"), "{}\n").unwrap();
        fs::write(agy_logs.join("other.jsonl"), "{}\n").unwrap();

        let t3_logs = home.join(
            ".t3/userdata/providers/antigravity/acct1/antigravity-acp/brain/conv1/.system_generated/logs",
        );
        fs::create_dir_all(&t3_logs).unwrap();
        fs::write(t3_logs.join("transcript.jsonl"), "{}\n").unwrap();
        fs::write(t3_logs.join("other.jsonl"), "{}\n").unwrap();

        let outside = home.join("outside.jsonl");
        fs::write(&outside, "{}\n").unwrap();
        std::os::unix::fs::symlink(&outside, claude_proj.join("linked.jsonl")).unwrap();
        let outside_dir = home.join("outside-dir");
        fs::create_dir_all(&outside_dir).unwrap();
        fs::write(outside_dir.join("s2.jsonl"), "{}\n").unwrap();
        std::os::unix::fs::symlink(&outside_dir, home.join(".codex/sessions/linked-dir")).unwrap();

        let deep = home.join(".codex/sessions/a/b/c/d/e/f");
        fs::create_dir_all(&deep).unwrap();
        fs::write(deep.join("too-deep.jsonl"), "{}\n").unwrap();

        assert_eq!(count_recent_sessions(home, 0), 5);

        let future = release::now_secs() + 3600;
        assert_eq!(count_recent_sessions(home, future), 0);
    }

    fn write_with_mtime(path: &Path, content: &[u8], unix_secs: u64) {
        use std::io::Write as _;
        if let Some(parent) = path.parent() {
            fs::create_dir_all(parent).unwrap();
        }
        let mut file = File::create(path).unwrap();
        file.write_all(content).unwrap();
        file.set_modified(SystemTime::UNIX_EPOCH + Duration::from_secs(unix_secs))
            .unwrap();
    }

    #[test]
    fn count_recent_sessions_counts_claude_subagents_and_skips_non_session_files() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let cutoff = 1_700_000_000u64;

        let proj = home.join(".claude/projects/repo-a");
        // Counted: top-level session, direct subagent, and workflow subagent (depth 5).
        write_with_mtime(&proj.join("sess-1.jsonl"), b"{}\n", cutoff + 10);
        write_with_mtime(
            &proj.join("sess-1/subagents/agent-1.jsonl"),
            b"{}\n",
            cutoff + 20,
        );
        write_with_mtime(
            &proj.join("sess-1/subagents/workflows/wf_1/agent-2.jsonl"),
            b"{}\n",
            cutoff + 30,
        );

        // Ignored: stale subagent (mtime <= cutoff).
        write_with_mtime(
            &proj.join("sess-1/subagents/agent-old.jsonl"),
            b"{}\n",
            cutoff,
        );
        // Ignored: non-jsonl metadata, workflow journal, memory/, tool-results/, depth > 5.
        write_with_mtime(
            &proj.join("sess-1/subagents/agent-1.meta.json"),
            b"{}\n",
            cutoff + 20,
        );
        write_with_mtime(
            &proj.join("sess-1/subagents/workflows/wf_1/journal.jsonl"),
            b"{}\n",
            cutoff + 30,
        );
        write_with_mtime(&proj.join("memory/note.jsonl"), b"{}\n", cutoff + 40);
        write_with_mtime(
            &proj.join("memory/subagents/agent-mem.jsonl"),
            b"{}\n",
            cutoff + 40,
        );
        write_with_mtime(
            &proj.join("sess-1/tool-results/out.jsonl"),
            b"{}\n",
            cutoff + 40,
        );
        write_with_mtime(
            &proj.join("sess-1/subagents/a/b/c/too-deep.jsonl"),
            b"{}\n",
            cutoff + 40,
        );

        // Also verify Codex, Pi, Antigravity CLI, and T3 Antigravity subagent layouts.
        write_with_mtime(
            &home.join(".codex/sessions/2026/12/08/subagents/rollout-sub.jsonl"),
            b"{}\n",
            cutoff + 50,
        );
        write_with_mtime(
            &home.join(".pi/agent/sessions/proj/subagents/agent-sub.jsonl"),
            b"{}\n",
            cutoff + 50,
        );
        // Native Antigravity subagents get their own top-level brain/<id> transcript,
        // while parent `.system_generated/subagents/<id>.json` and `logs/chunks/` are ignored.
        let t3_brain = home.join(".t3/userdata/providers/antigravity/acct1/antigravity-acp/brain");
        write_with_mtime(
            &t3_brain.join("parent/.system_generated/logs/transcript.jsonl"),
            b"{}\n",
            cutoff + 50,
        );
        write_with_mtime(
            &t3_brain.join("parent/.system_generated/logs/transcript_full.jsonl"),
            b"{}\n",
            cutoff + 50,
        );
        write_with_mtime(
            &t3_brain.join("parent/.system_generated/logs/chunks/0/00000000.jsonl"),
            b"{}\n",
            cutoff + 50,
        );
        write_with_mtime(
            &t3_brain.join("parent/.system_generated/subagents/child.json"),
            b"{}\n",
            cutoff + 50,
        );
        write_with_mtime(
            &t3_brain.join("child/.system_generated/logs/transcript.jsonl"),
            b"{}\n",
            cutoff + 60,
        );

        // 3 Claude + 1 Codex + 1 Pi + 2 T3 Antigravity (parent + child) = 7.
        assert_eq!(count_recent_sessions(home, cutoff), 7);
    }

    #[test]
    fn count_recent_sessions_refuses_symlinks_in_claude_subagent_paths() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();

        let outside_file = home.join("outside.jsonl");
        fs::write(&outside_file, "{}\n").unwrap();

        let outside_subagents = home.join("outside-subagents");
        fs::create_dir_all(outside_subagents.join("wf_1")).unwrap();
        fs::write(outside_subagents.join("agent-1.jsonl"), "{}\n").unwrap();
        fs::write(outside_subagents.join("wf_1/agent-2.jsonl"), "{}\n").unwrap();

        let outside_session = home.join("outside-session");
        fs::create_dir_all(outside_session.join("subagents")).unwrap();
        fs::write(outside_session.join("subagents/agent-3.jsonl"), "{}\n").unwrap();

        let proj = home.join(".claude/projects/repo-a");
        fs::create_dir_all(&proj).unwrap();

        // 1. Symlinked session directory containing subagents/.
        std::os::unix::fs::symlink(&outside_session, proj.join("sess-link")).unwrap();

        // 2. Symlinked subagents/ directory.
        let s1 = proj.join("sess-1");
        fs::create_dir_all(&s1).unwrap();
        std::os::unix::fs::symlink(&outside_subagents, s1.join("subagents")).unwrap();

        // 3. Symlinked subagent .jsonl file inside a real subagents/ directory.
        let s2_sub = proj.join("sess-2/subagents");
        fs::create_dir_all(&s2_sub).unwrap();
        std::os::unix::fs::symlink(&outside_file, s2_sub.join("agent-link.jsonl")).unwrap();

        // 4. Symlinked nested directory inside a real subagents/ directory.
        let s3_sub = proj.join("sess-3/subagents");
        fs::create_dir_all(&s3_sub).unwrap();
        std::os::unix::fs::symlink(&outside_subagents, s3_sub.join("workflows")).unwrap();

        assert_eq!(count_recent_sessions(home, 0), 0);
    }

    #[test]
    fn agy_dream_settings_grants_least_privilege_allowlist_dynamically_by_scope() {
        let defaults = DreamScopes::default();
        let json = agy_dream_settings_json(None, defaults);
        let parsed: serde_json::Value = serde_json::from_str(&json).unwrap();
        let top = parsed.as_object().unwrap();
        assert_eq!(top.len(), 1, "must contain only `permissions`: {json}");

        let perms = top["permissions"].as_object().unwrap();
        let deny: Vec<String> = perms["deny"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap().to_owned())
            .collect();
        assert_eq!(deny, agy_dream_deny_tools(defaults));
        assert!(!perms.contains_key("ask"));

        let allow: Vec<String> = perms["allow"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap().to_owned())
            .collect();
        assert_eq!(allow, agy_dream_allow_tools(defaults));
        assert!(allow.iter().any(|t| t == "mcp(mixtape/upsert_memory)"));
        assert!(allow.iter().any(|t| t == "mcp(mixtape/bring_in)"));
        assert!(allow.iter().any(|t| t == "mcp(mixtape/propose_edit)"));

        for forbidden in [
            "mcp(mixtape/*)",
            "mcp(mixtape/upsert_skill)",
            "mcp(mixtape/delete_skill)",
            "mcp(mixtape/set_skill_placement)",
            "mcp(mixtape/set_skill_agents)",
            "mcp(mixtape/add_skill_from_github)",
            "mcp(mixtape/upsert_instruction)",
            "mcp(mixtape/request_secret_link)",
            "mcp(mixtape/upsert_subagent)",
            "mcp(mixtape/delete_subagent)",
            "run_command",
        ] {
            assert!(
                !allow.iter().any(|t| t == forbidden),
                "forbidden tool {forbidden} must not be allowed for defaults"
            );
        }
        assert!(!json.contains("--dangerously-skip-permissions"));

        // All Off -> empty allowlist.
        let all_off = DreamScopes {
            memory: DreamScopeMode::Off,
            instructions: DreamScopeMode::Off,
            skills: DreamScopeMode::Off,
        };
        assert_eq!(agy_dream_allow_tools(all_off), Vec::<String>::new());

        // Memory = On only -> excludes instruction/skill read & write and propose_edit.
        let mem_only = DreamScopes {
            memory: DreamScopeMode::On,
            instructions: DreamScopeMode::Off,
            skills: DreamScopeMode::Off,
        };
        let mem_tools = dream_allow_mcp_tools(mem_only);
        assert!(mem_tools.contains(&"list_memory"));
        assert!(mem_tools.contains(&"upsert_memory"));
        assert!(mem_tools.contains(&"bring_in"));
        assert!(!mem_tools.contains(&"list_instructions"));
        assert!(!mem_tools.contains(&"list_skills"));
        assert!(!mem_tools.contains(&"propose_edit"));
        assert!(!mem_tools.contains(&"upsert_instruction"));
        assert!(!mem_tools.contains(&"upsert_skill"));

        // Memory = Suggest only -> propose_edit only, no direct writes.
        let mem_suggest = DreamScopes {
            memory: DreamScopeMode::Suggest,
            instructions: DreamScopeMode::Off,
            skills: DreamScopeMode::Off,
        };
        let sug_tools = dream_allow_mcp_tools(mem_suggest);
        assert!(sug_tools.contains(&"propose_edit"));
        assert!(!sug_tools.contains(&"upsert_memory"));
        assert!(!sug_tools.contains(&"bring_in"));

        // Instructions = On, Skills = On -> includes upsert_instruction, upsert_skill, propose_edit (fallback),
        // never delete_skill or placement/secret tools.
        let all_on = DreamScopes {
            memory: DreamScopeMode::On,
            instructions: DreamScopeMode::On,
            skills: DreamScopeMode::On,
        };
        let on_tools = dream_allow_mcp_tools(all_on);
        assert!(on_tools.contains(&"upsert_memory"));
        assert!(on_tools.contains(&"upsert_instruction"));
        assert!(on_tools.contains(&"upsert_skill"));
        assert!(on_tools.contains(&"propose_edit"));
        assert!(!on_tools.contains(&"delete_skill"));
        assert!(!on_tools.contains(&"propose_hook"));
        assert!(!on_tools.contains(&"request_secret_link"));
    }

    #[test]
    #[allow(clippy::too_many_lines)]
    fn agy_dream_settings_preserves_user_permissions_and_refuses_symlinks_or_oversized() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let settings_dir = home.join(".gemini/antigravity-cli");
        fs::create_dir_all(&settings_dir).unwrap();
        let settings_path = settings_dir.join("settings.json");

        let original = r#"{
  "model": "private-model-pref",
  "telemetry": false,
  "permissions": {
    "allow": ["mcp(other/read)", "mcp(mixtape/mixtape_status)"],
    "deny": ["mcp(mixtape/delete_skill)", "mcp(mixtape/bring_in)"],
    "ask": ["run_command", "mcp(mixtape/upsert_memory)"]
  }
}"#;
        fs::write(&settings_path, original).unwrap();

        let defaults = DreamScopes::default();
        let json = agy_dream_settings_json(Some(home), defaults);
        assert!(
            !json.contains("private-model-pref") && !json.contains("telemetry"),
            "must never leak keys outside `permissions`: {json}"
        );
        assert_eq!(
            fs::read_to_string(&settings_path).unwrap(),
            original,
            "must never mutate settings.json on disk"
        );

        let parsed: serde_json::Value = serde_json::from_str(&json).unwrap();
        let perms = parsed["permissions"].as_object().unwrap();
        let allow: Vec<&str> = perms["allow"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap())
            .collect();
        let deny: Vec<&str> = perms["deny"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap())
            .collect();
        let ask: Vec<&str> = perms["ask"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap())
            .collect();

        let expected_deny = agy_dream_deny_tools(defaults);
        assert!(deny.contains(&"mcp(mixtape/delete_skill)"));
        assert!(deny.contains(&"mcp(mixtape/bring_in)"));
        for tool in &expected_deny {
            assert!(
                deny.contains(&tool.as_str()),
                "session deny missing out-of-scope tool {tool}"
            );
        }
        assert_eq!(
            deny.iter()
                .filter(|&&r| r == "mcp(mixtape/delete_skill)")
                .count(),
            1,
            "duplicate deny entries must be deduplicated"
        );
        assert_eq!(ask, ["run_command", "mcp(mixtape/upsert_memory)"]);
        assert!(allow.contains(&"mcp(other/read)"));
        assert!(allow.contains(&"mcp(mixtape/list_memory)"));
        assert!(allow.contains(&"mcp(mixtape/propose_edit)"));
        assert_eq!(
            allow
                .iter()
                .filter(|&&r| r == "mcp(mixtape/mixtape_status)")
                .count(),
            1,
            "duplicate allow entries must be deduplicated"
        );
        assert!(
            !allow.contains(&"mcp(mixtape/bring_in)"),
            "user deny rule must not be weakened by adding to allow"
        );
        assert!(
            !allow.contains(&"mcp(mixtape/upsert_memory)"),
            "user ask rule must not be weakened by adding to allow"
        );

        // Symlinked settings.json must be ignored (fail safe to base allowlist).
        let outside = home.join("outside-settings.json");
        fs::write(&outside, original).unwrap();
        fs::remove_file(&settings_path).unwrap();
        std::os::unix::fs::symlink(&outside, &settings_path).unwrap();
        assert_eq!(
            agy_dream_settings_json(Some(home), defaults),
            agy_dream_settings_json(None, defaults)
        );

        // Oversized settings.json must be ignored.
        fs::remove_file(&settings_path).unwrap();
        let huge = format!(
            "{{\"permissions\":{{\"deny\":[\"{}\"]}}}}",
            "x".repeat(usize::try_from(MAX_AGY_SETTINGS_BYTES).unwrap() + 1024)
        );
        fs::write(&settings_path, huge).unwrap();
        assert_eq!(
            agy_dream_settings_json(Some(home), defaults),
            agy_dream_settings_json(None, defaults)
        );

        // Malformed JSON must fail safe.
        fs::write(&settings_path, "{not valid json").unwrap();
        assert_eq!(
            agy_dream_settings_json(Some(home), defaults),
            agy_dream_settings_json(None, defaults)
        );
    }

    #[test]
    fn agy_dream_settings_ignores_symlinked_parent_dirs() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let original = r#"{"permissions":{"allow":["mcp(other/read)"]}}"#;
        let defaults = DreamScopes::default();

        // Symlinked `.gemini/antigravity-cli` parent dir must be ignored.
        let real_parent = home.join("real-agy-dir");
        fs::create_dir_all(&real_parent).unwrap();
        fs::write(real_parent.join("settings.json"), original).unwrap();
        fs::create_dir_all(home.join(".gemini")).unwrap();
        std::os::unix::fs::symlink(&real_parent, home.join(".gemini/antigravity-cli")).unwrap();
        assert_eq!(
            agy_dream_settings_json(Some(home), defaults),
            agy_dream_settings_json(None, defaults)
        );

        // Symlinked `.gemini` parent dir must be ignored.
        let real_gemini = home.join("real-gemini");
        fs::create_dir_all(real_gemini.join("antigravity-cli")).unwrap();
        fs::write(real_gemini.join("antigravity-cli/settings.json"), original).unwrap();
        fs::remove_dir_all(home.join(".gemini")).unwrap();
        std::os::unix::fs::symlink(&real_gemini, home.join(".gemini")).unwrap();
        assert_eq!(
            agy_dream_settings_json(Some(home), defaults),
            agy_dream_settings_json(None, defaults)
        );
    }

    #[test]
    fn build_prompt_instructs_direct_tools_scopes_and_formats_utc_date() {
        assert_eq!(utc_date_ymd(0), "1970-01-01");
        assert_eq!(utc_date_ymd(1_700_000_000), "2023-11-14");
        assert_eq!(utc_date_ymd(1_709_164_800), "2024-02-29");
        assert_eq!(utc_date_ymd(1_796_774_400), "2026-12-09");

        let p = build_prompt(DreamMode::Light, 4);
        assert!(p.contains("read_file"), "{p}");
        assert!(p.contains("avoid running shell commands"), "{p}");
        assert!(p.contains("Memory: On"), "{p}");
        assert!(p.contains("Instructions: Suggest"), "{p}");
        assert!(p.contains("Skills: Suggest"), "{p}");
        assert!(p.contains("Instruction Pruning"), "{p}");
        assert!(p.contains("3 to 5"), "{p}");
        assert!(p.contains("2 or more sessions"), "{p}");
        assert!(!p.contains("Context:"), "{p}");

        let custom = DreamScopes {
            memory: DreamScopeMode::Off,
            instructions: DreamScopeMode::On,
            skills: DreamScopeMode::On,
        };
        let ctx = build_prompt_with_context(
            DreamMode::Deep,
            7,
            custom,
            Some("workstation"),
            Some(1_796_774_400),
        );
        assert!(
            ctx.contains("Context: machine `workstation`, UTC date `2026-12-09`."),
            "{ctx}"
        );
        assert!(ctx.contains("Memory: Off"), "{ctx}");
        assert!(ctx.contains("Instructions: On"), "{ctx}");
        assert!(ctx.contains("automated: true"), "{ctx}");
    }

    #[test]
    fn parse_configure_options_parses_scopes_schedule_and_rejects_invalid() {
        let parsed = parse_configure_options(&[
            "--enable",
            "--memory",
            "on",
            "--instructions=suggest",
            "--skills",
            "off",
            "--cadence",
            "weekly",
            "--sessions",
            "25",
            "--deep-days=45",
            "--machine",
            "laptop",
            "--agent",
            "codex",
            "--json",
        ])
        .unwrap();
        assert_eq!(parsed.enabled, Some(true));
        assert_eq!(parsed.memory, Some(DreamScopeMode::On));
        assert_eq!(parsed.instructions, Some(DreamScopeMode::Suggest));
        assert_eq!(parsed.skills, Some(DreamScopeMode::Off));
        assert_eq!(parsed.cadence, Some(DreamCadence::Weekly));
        assert_eq!(parsed.session_threshold, Some(25));
        assert_eq!(parsed.deep_interval_days, Some(45));
        assert_eq!(parsed.machine, Some(Clearable::Set("laptop".to_owned())));
        assert_eq!(parsed.agent, Some(Clearable::Set(DreamAgent::Codex)));
        assert!(parsed.json);
        assert!(parsed.has_changes());

        let cleared = parse_configure_options(&["--machine=none", "--agent", "none"]).unwrap();
        assert_eq!(cleared.machine, Some(Clearable::Clear));
        assert_eq!(cleared.agent, Some(Clearable::Clear));

        assert!(parse_configure_options(&["--enable", "--disable"]).is_err());
        assert!(parse_configure_options(&["--memory", "yolo"]).is_err());
        assert!(parse_configure_options(&["--cadence", "hourly"]).is_err());
        assert!(parse_configure_options(&["--unknown"]).is_err());
    }

    #[test]
    fn format_exec_summary_never_promotes_stderr_on_ok_and_labels_exit0_failures() {
        // Success uses stdout only.
        assert_eq!(
            format_exec_summary(
                true,
                false,
                false,
                Some(0),
                Duration::from_secs(60),
                "  Summary ok  ",
                "noisy stderr warning"
            ),
            "Summary ok"
        );
        // Exit 0 + empty stdout fails closed with explicit header + stderr detail.
        assert_eq!(
            format_exec_summary(
                false,
                false,
                false,
                Some(0),
                Duration::from_secs(60),
                "   ",
                "some stderr error"
            ),
            "Dream agent exited 0 without producing output.\nsome stderr error"
        );
        assert_eq!(
            format_exec_summary(
                false,
                false,
                false,
                Some(0),
                Duration::from_secs(60),
                "",
                ""
            ),
            "Dream agent exited 0 without producing output."
        );
        // Antigravity soft-denial emits permission header + stderr detail (even with ANSI).
        assert!(agy_stderr_soft_denied(
            "jetski: no output produced — a tool required the \"mcp\" permission"
        ));
        assert!(agy_stderr_soft_denied(
            "\x1b[31mjetski:\x1b[0m no output produced — a tool required the \"mcp\" permission"
        ));
        assert!(agy_stderr_soft_denied(
            "headless mode cannot prompt for mcp permission"
        ));
        assert!(agy_stderr_soft_denied(
            "\x1b[1;33mheadless mode\x1b[0m cannot prompt for mcp permission"
        ));
        assert!(!agy_stderr_soft_denied("normal diagnostic log"));
        assert_eq!(
            format_exec_summary(
                false,
                false,
                true,
                Some(0),
                Duration::from_secs(60),
                "partial stdout",
                "jetski: no output produced — headless mode cannot prompt for mcp"
            ),
            "Dream agent was denied a required headless permission.\njetski: no output produced — headless mode cannot prompt for mcp"
        );
    }

    #[test]
    fn effective_last_dream_at_does_not_advance_on_failed_run() {
        let status = DreamStatus {
            enabled: true,
            cadence: DreamCadence::Both,
            session_threshold: 15,
            deep_interval_days: 30,
            machine: Some("box".to_owned()),
            agent: Some(DreamAgent::Antigravity),
            scopes: mixtape_core::dream::DreamScopes::default(),
            last_run: Some(DreamRunReport {
                at: 2_000,
                machine: "box".to_owned(),
                agent: DreamAgent::Antigravity,
                mode: DreamMode::Light,
                ok: false,
                summary: "Dream agent was denied a required headless permission.".to_owned(),
                sessions_scanned: 5,
                notes_before: None,
                notes_after: None,
            }),
            last_deep_at: Some(1_000),
        };
        assert_eq!(effective_last_dream_at(&status), Some(1_000));
    }

    #[test]
    fn agy_dream_settings_denies_out_of_scope_tools_even_with_global_wildcard_allow() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let settings_dir = home.join(".gemini/antigravity-cli");
        fs::create_dir_all(&settings_dir).unwrap();
        let settings_path = settings_dir.join("settings.json");

        // User globally allows mcp(mixtape/*) and explicit write tools in their personal settings.
        let user_settings = r#"{
  "permissions": {
    "allow": [
      "mcp(mixtape/*)",
      "mcp(mixtape/upsert_instruction)",
      "mcp(mixtape/upsert_skill)",
      "mcp(mixtape/propose_edit)",
      "mcp(mixtape/bring_in)"
    ],
    "deny": ["mcp(other/dangerous)"]
  }
}"#;
        fs::write(&settings_path, user_settings).unwrap();

        // Memory = On only -> upsert_instruction, upsert_skill, propose_edit, delete_skill, etc. must be denied.
        let mem_only = DreamScopes {
            memory: DreamScopeMode::On,
            instructions: DreamScopeMode::Off,
            skills: DreamScopeMode::Off,
        };
        let parsed: serde_json::Value =
            serde_json::from_str(&agy_dream_settings_json(Some(home), mem_only)).unwrap();
        let allow: Vec<&str> = parsed["permissions"]["allow"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap())
            .collect();
        let deny: Vec<&str> = parsed["permissions"]["deny"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap())
            .collect();

        assert!(deny.contains(&"mcp(other/dangerous)"));
        for must_deny in [
            "mcp(mixtape/upsert_instruction)",
            "mcp(mixtape/upsert_skill)",
            "mcp(mixtape/propose_edit)",
            "mcp(mixtape/delete_skill)",
            "mcp(mixtape/set_skill_placement)",
            "mcp(mixtape/set_skill_agents)",
            "mcp(mixtape/add_skill_from_github)",
            "mcp(mixtape/propose_hook)",
            "mcp(mixtape/request_secret_link)",
            "mcp(mixtape/publish_artifact)",
            "mcp(mixtape/promote_artifact)",
            "mcp(mixtape/reply_artifact_comment)",
            "mcp(mixtape/upsert_subagent)",
            "mcp(mixtape/delete_subagent)",
        ] {
            assert!(
                deny.contains(&must_deny),
                "out-of-scope {must_deny} must be denied for memory-only"
            );
            assert!(
                !allow.contains(&must_deny),
                "denied {must_deny} must not also remain in allow"
            );
        }
        assert!(!deny.contains(&"mcp(mixtape/upsert_memory)"));
        assert!(!deny.contains(&"mcp(mixtape/bring_in)"));

        // Memory = Suggest only -> upsert_memory and bring_in are also denied; propose_edit is allowed.
        let mem_suggest = DreamScopes {
            memory: DreamScopeMode::Suggest,
            instructions: DreamScopeMode::Off,
            skills: DreamScopeMode::Off,
        };
        let parsed_sug: serde_json::Value =
            serde_json::from_str(&agy_dream_settings_json(Some(home), mem_suggest)).unwrap();
        let deny_sug: Vec<&str> = parsed_sug["permissions"]["deny"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap())
            .collect();
        for must_deny in [
            "mcp(mixtape/upsert_memory)",
            "mcp(mixtape/bring_in)",
            "mcp(mixtape/upsert_instruction)",
            "mcp(mixtape/upsert_skill)",
        ] {
            assert!(
                deny_sug.contains(&must_deny),
                "out-of-scope {must_deny} must be denied for memory=Suggest"
            );
        }
        assert!(!deny_sug.contains(&"mcp(mixtape/propose_edit)"));
    }

    #[test]
    fn claude_code_command_passes_disallowed_tools_matching_scope_deny_set() {
        let prompt = "-p --flag";
        let mem_only = DreamScopes {
            memory: DreamScopeMode::On,
            instructions: DreamScopeMode::Off,
            skills: DreamScopeMode::Off,
        };
        let cmd = build_command_for_scopes(DreamAgent::ClaudeCode, prompt, None, mem_only);
        assert_eq!(cmd.program, "claude");
        assert_eq!(cmd.args.len(), 5);
        assert_eq!(cmd.args[0], "-p");
        assert_eq!(cmd.args[1], "--disallowedTools");
        assert_eq!(cmd.args[3], "--");
        assert_eq!(cmd.args[4], prompt);

        let disallowed: Vec<&str> = cmd.args[2].split(',').collect();
        for tool in dream_deny_mcp_tools(mem_only) {
            let direct = format!("mcp__mixtape__{tool}");
            let plugin = format!("mcp__plugin_mixtape-mcp_mixtape__{tool}");
            assert!(disallowed.contains(&direct.as_str()), "missing {direct}");
            assert!(disallowed.contains(&plugin.as_str()), "missing {plugin}");
        }
        assert!(disallowed.contains(&"mcp__mixtape__upsert_instruction"));
        assert!(disallowed.contains(&"mcp__mixtape__upsert_skill"));
        assert!(disallowed.contains(&"mcp__mixtape__propose_edit"));
        assert!(disallowed.contains(&"mcp__mixtape__delete_skill"));
        assert!(!disallowed.contains(&"mcp__mixtape__upsert_memory"));
        assert!(!disallowed.contains(&"mcp__mixtape__bring_in"));

        // Memory = Suggest denies upsert_memory & bring_in too, while permitting propose_edit.
        let mem_suggest = DreamScopes {
            memory: DreamScopeMode::Suggest,
            instructions: DreamScopeMode::Off,
            skills: DreamScopeMode::Off,
        };
        let sug_cmd = build_command_for_scopes(DreamAgent::ClaudeCode, prompt, None, mem_suggest);
        let sug_disallowed: Vec<&str> = sug_cmd.args[2].split(',').collect();
        assert!(sug_disallowed.contains(&"mcp__mixtape__upsert_memory"));
        assert!(sug_disallowed.contains(&"mcp__mixtape__bring_in"));
        assert!(!sug_disallowed.contains(&"mcp__mixtape__propose_edit"));
    }

    #[test]
    fn effective_scopes_for_intersects_local_and_hub_without_escalation() {
        use DreamScopeMode::{Off, On, Suggest};

        let local = DreamScopes {
            memory: On,
            instructions: On,
            skills: Suggest,
        };
        let hub = DreamScopes {
            memory: Off,
            instructions: Suggest,
            skills: On,
        };
        assert_eq!(
            effective_scopes_for(Some(local), Some(hub)),
            DreamScopes {
                memory: Off,
                instructions: Suggest,
                skills: Suggest,
            }
        );
        // Falls back cleanly when only one source is available.
        assert_eq!(effective_scopes_for(Some(local), None), local);
        assert_eq!(effective_scopes_for(None, Some(hub)), hub);
        assert_eq!(effective_scopes_for(None, None), DreamScopes::default());
    }
}
