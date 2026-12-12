//! The Distribution context. Phase 1 only observes: what each harness on a machine
//! currently sees, and whether that came from Mixtape.

use crate::catalog::SkillHome;
pub use crate::cookies::{
    DiscoveredCookieDomain, MAX_DISCOVERED_COOKIE_DOMAINS, sanitize_discovered_cookie_domains,
};
use crate::kernel::{HarnessKind, Slug};

/// What one entry in a harness's skills folder is.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum InstalledSkill {
    /// A link to a skill in the store.
    FromMixtape { home: SkillHome, name: Slug },
    /// A link to a built-in skill shipped by `mxtp` (`~/.local/share/mixtape/builtin-skills/`).
    BuiltIn { name: Slug },
    /// A real folder, or a link somewhere Mixtape doesn't manage.
    Outside { name: String, detail: String },
    /// A link whose target is gone.
    Broken { name: String, target: String },
}

impl InstalledSkill {
    #[must_use]
    pub fn name(&self) -> &str {
        match self {
            Self::FromMixtape { name, .. } | Self::BuiltIn { name } => name.as_str(),
            Self::Outside { name, .. } | Self::Broken { name, .. } => name,
        }
    }
}

#[derive(Clone, Debug)]
pub struct SkillDir {
    /// Display path (home shown as `~`).
    pub path: String,
    pub exists: bool,
    pub entries: Vec<InstalledSkill>,
}

/// How a harness's instruction file relates to the global instructions in the store.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum InstructionLink {
    Missing,
    /// A symlink to the store's file.
    Linked,
    /// Its own file that imports the store's file (`@path`).
    Imports,
    /// Its own file, unrelated to the store.
    Separate,
}

#[derive(Clone, Debug)]
pub struct InstructionView {
    pub path: String,
    pub link: InstructionLink,
}

/// A hook found in a harness's own config, not defined in Mixtape.
#[derive(Clone, Debug)]
pub struct FoundHook {
    pub event: String,
    pub matcher: Option<String>,
    pub command: String,
    pub timeout: Option<u64>,
}

#[derive(Clone, Debug)]
pub struct HarnessView {
    pub kind: HarnessKind,
    /// Whether the harness looks installed for this login.
    pub present: bool,
    pub skill_dirs: Vec<SkillDir>,
    pub instructions: Vec<InstructionView>,
    pub hook_config: Option<String>,
    pub hooks: Vec<FoundHook>,
}

impl HarnessView {
    /// Every skill name this harness can see, across its folders.
    pub fn skill_names(&self) -> impl Iterator<Item = &str> {
        self.skill_dirs
            .iter()
            .flat_map(|d| d.entries.iter().map(InstalledSkill::name))
    }

    #[must_use]
    pub fn sees(&self, name: &str) -> bool {
        self.skill_names().any(|n| n == name)
    }
}

/// What one harness reads inside one project repo on this machine.
#[derive(Clone, Debug)]
pub struct ProjectHarness {
    pub kind: HarnessKind,
    /// Skill names it can load from the repo's skill folders.
    pub skills: Vec<String>,
    /// The instruction file it reads in the repo root, if any.
    pub instructions: Option<String>,
}

#[derive(Clone, Debug)]
pub struct ProjectView {
    pub project: Slug,
    pub harnesses: Vec<ProjectHarness>,
}

// ---------------------------------------------------------------- hub ↔ client messages

/// A client asks to pair, with the one-time code the owner got from the hub.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct PairRequest {
    pub code: String,
    /// The hub address the client was given, so a mismatch is refused before the code
    /// is used up.
    #[serde(default)]
    pub hub: String,
    /// The machine's name, such as its hostname.
    pub machine: String,
    /// The OS account the client runs as.
    pub user: String,
    /// The token this login was paired with before, when it pairs again with the same
    /// hub: proof that it is that client, so the hub replaces that one entry and no other.
    /// Never sent to another hub.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub replaces: Option<String>,
}

/// The hub's answer: the client's own token, and the owner keys it should trust for
/// release signatures from now on (until a signed release changes them).
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct PairResponse {
    pub client_id: String,
    pub token: String,
    pub hub: String,
    pub owner_keys: Vec<crate::release::OwnerKey>,
    /// The machine name the hub knows this client by: the one asked for, or `<name>-2`
    /// and so on when another machine already has it. Absent from older hubs.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub machine: Option<String>,
    /// The hub's newest update number, so a machine pairing again can tell whether the
    /// updates it applied are still the hub's (absent: none, or an older hub).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub latest_release: Option<u64>,
}

/// At most this many outside hooks are reported per harness.
pub const MAX_OUTSIDE_HOOKS_PER_HARNESS: usize = 50;

/// At most this many outside MCP servers are reported per harness.
pub const MAX_OUTSIDE_MCP_PER_HARNESS: usize = 50;

/// At most this many outside subagents are reported per harness.
pub const MAX_OUTSIDE_SUBAGENTS_PER_HARNESS: usize = 50;

/// At most this many outside instruction files are reported per harness.
pub const MAX_OUTSIDE_INSTRUCTIONS_PER_HARNESS: usize = 16;

/// At most this many outside memory notes are reported per machine.
pub const MAX_OUTSIDE_MEMORY: usize = 100;

/// At most this many outside skills are reported per machine.
pub const MAX_OUTSIDE_SKILLS: usize = 300;

/// Maximum character length of a reported outside skill's one-line description.
const MAX_OUTSIDE_SKILL_DESC_CHARS: usize = 240;

/// File extensions considered script-bearing inside a skill folder.
const SCRIPT_EXTENSIONS: [&str; 16] = [
    "sh", "bash", "zsh", "fish", "py", "js", "mjs", "cjs", "ts", "rb", "pl", "php", "ps1", "bat",
    "cmd", "exe",
];

/// Whether a skill-relative file path looks like a script (by extension or `scripts/` / `bin/`).
#[must_use]
pub fn is_script_path(rel: &str) -> bool {
    let ext = rel
        .rsplit('/')
        .next()
        .and_then(|name| name.rsplit_once('.').map(|(_, e)| e))
        .map(str::to_ascii_lowercase);
    ext.is_some_and(|e| SCRIPT_EXTENSIONS.contains(&e.as_str()))
        || rel.split_once('/').is_some_and(|(dir, _)| {
            dir.eq_ignore_ascii_case("scripts") || dir.eq_ignore_ascii_case("bin")
        })
}

/// Maximum character length of metadata path/reason fields on outside instruction/memory summaries.
const MAX_OUTSIDE_FIELD_CHARS: usize = 300;

/// Maximum character length of a reported outside subagent's one-line description.
const MAX_OUTSIDE_SUBAGENT_DESC_CHARS: usize = 240;

/// Maximum character length of metadata path/reason fields on [`OutsideSubagentSummary`].
const MAX_OUTSIDE_SUBAGENT_FIELD_CHARS: usize = 300;

/// Maximum character length of a reported outside MCP server's command, arg, env value, or URL.
pub const MAX_OUTSIDE_MCP_VALUE_CHARS: usize = 300;

/// Maximum number of arguments kept on a keyless reported outside MCP server.
const MAX_OUTSIDE_MCP_ARGS: usize = 32;

/// Maximum number of plain env entries kept on a keyless reported outside MCP server.
const MAX_OUTSIDE_MCP_ENV: usize = 32;

/// Maximum number of secret env/header key names kept on a reported outside MCP server.
const MAX_OUTSIDE_MCP_SECRET_KEYS: usize = 32;

/// At most this many global skills with missing `requires` entries are kept per report.
pub const MAX_MISSING_REQUIRES_SKILLS: usize = 200;

/// At most this many missing `requires` entries are kept per skill in a report.
pub const MAX_MISSING_REQUIRES_PER_SKILL: usize = 20;

/// Maximum character length of a skill name or requirement entry in [`Report::missing_requires`].
const MAX_MISSING_REQUIRE_CHARS: usize = 120;

/// Maximum character length of a reported outside hook's redacted command summary.
pub const MAX_OUTSIDE_HOOK_COMMAND_CHARS: usize = 200;

/// Maximum character length of metadata text fields on [`OutsideHookSummary`].
const MAX_OUTSIDE_HOOK_FIELD_CHARS: usize = 300;

/// Compact, secret-masked metadata for one hook found outside Mixtape in a harness's config.
/// Never carries raw secrets (commands are redacted via [`redact_hook_command`]).
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct OutsideHookSummary {
    /// Stable item key (`hook:<config>#<fingerprint>`), never containing the raw command.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub key: String,
    /// Harness-native event name (e.g. `PreToolUse`, `BeforeTool`).
    pub event: String,
    /// Tool/matcher pattern, if set.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub matcher: Option<String>,
    /// Secret-masked, bounded display summary of the hook command.
    pub command: String,
    /// Config file path on the machine (`~/...`).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub config: String,
    /// Suggested Mixtape hook slug (e.g. `claude-pre-tool-use`).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub name: String,
    /// Timeout in seconds from the harness's config, if set. Absent from older clients.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub timeout: Option<u64>,
    /// Advisory external-tool provenance (e.g. `"omarchy"`, `"Herdr"`, `"a tool"`) when the
    /// hook appears to have been added by a tool. Absent for owner hooks or older clients.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tool_owner: Option<String>,
    /// Hard reason this hook cannot be brought in (secret, unsupported event/harness, project
    /// hook), or `None` when importable. Older clients may also put `"Added by <tool>"` here.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub blocked: Option<String>,
}

impl OutsideHookSummary {
    /// Advisory tool provenance, supporting both `tool_owner` (newer clients) and legacy
    /// `blocked: "Added by <tool>"` from older clients.
    #[must_use]
    pub fn effective_tool_owner(&self) -> Option<&str> {
        if let Some(t) = self.tool_owner.as_deref().filter(|t| !t.is_empty()) {
            return Some(t);
        }
        self.blocked
            .as_deref()
            .and_then(|b| b.strip_prefix("Added by "))
            .filter(|t| !t.is_empty())
    }

    /// Hard block reason, excluding legacy advisory `"Added by <tool>"` entries sent by older
    /// clients that didn't populate `tool_owner`.
    #[must_use]
    pub fn effective_hard_blocked(&self) -> Option<&str> {
        let b = self.blocked.as_deref().filter(|b| !b.is_empty())?;
        if self.tool_owner.is_none() && b.starts_with("Added by ") {
            return None;
        }
        Some(b)
    }
}

fn clean_bounded(text: &str, max_chars: usize) -> String {
    let mut out = String::new();
    let mut last_space = true;
    for c in text.chars() {
        let mapped = if c.is_control() || c.is_whitespace() {
            ' '
        } else {
            c
        };
        if mapped == ' ' {
            if !last_space {
                out.push(' ');
                last_space = true;
            }
        } else {
            out.push(mapped);
            last_space = false;
        }
    }
    let trimmed = out.trim();
    if trimmed.chars().count() <= max_chars {
        return trimmed.to_owned();
    }
    let mut cut: String = trimmed.chars().take(max_chars.saturating_sub(1)).collect();
    cut.push('…');
    cut
}

/// Whether a hook command looks like it holds a secret: inline credentials
/// (`mask_secrets` / `secret_line`) or credential-flag arguments (`--api-key VALUE`,
/// `--token VALUE`, `--password VALUE`, `-k VALUE`, `-p VALUE`, `-u user:pass`, etc.).
///
/// Passes the command name to [`crate::catalog::secret::secret_in_command`] so commands
/// where `-p` is not a password (`docker`, `node`, `npx`, …) are not false-positived.
#[must_use]
pub fn command_holds_secret(command: &str) -> bool {
    if crate::catalog::secret::mask_secrets(command) != command
        || crate::catalog::secret::secret_line(command).is_some()
    {
        return true;
    }
    let words: Vec<String> = command.split_whitespace().map(str::to_owned).collect();
    words.len() > 1
        && crate::catalog::secret::secret_in_command(words.first().map(String::as_str), &words[1..])
}

/// Redacts credentials and bounds a hook command before it leaves a machine in a report.
///
/// Runs `mask_secrets`, argument-level `mask_command`, and a final `secret_line` check so
/// raw secrets never appear in [`OutsideHookSummary::command`].
#[must_use]
pub fn redact_hook_command(command: &str) -> String {
    let normalized = clean_bounded(command, 2048);
    if normalized.is_empty() {
        return String::new();
    }
    let masked = crate::catalog::secret::mask_secrets(&normalized);
    let words: Vec<String> = masked.split_whitespace().map(str::to_owned).collect();
    let arg_masked =
        crate::catalog::secret::mask_command(words.first().map(String::as_str), &words).join(" ");
    let safe = if crate::catalog::secret::secret_line(&arg_masked).is_some() {
        crate::catalog::secret::HIDDEN.to_owned()
    } else {
        arg_masked
    };
    clean_bounded(&safe, MAX_OUTSIDE_HOOK_COMMAND_CHARS)
}

/// Sanitizes and bounds every field of an [`OutsideHookSummary`], ensuring no control
/// characters, oversized fields, or unmasked secrets are persisted or displayed.
#[must_use]
pub fn sanitize_outside_hook(item: OutsideHookSummary) -> OutsideHookSummary {
    OutsideHookSummary {
        key: clean_bounded(&item.key, MAX_OUTSIDE_HOOK_FIELD_CHARS),
        event: clean_bounded(&item.event, 80),
        matcher: item
            .matcher
            .map(|m| clean_bounded(&m, MAX_OUTSIDE_HOOK_FIELD_CHARS))
            .filter(|m| !m.is_empty()),
        command: redact_hook_command(&item.command),
        config: clean_bounded(&item.config, MAX_OUTSIDE_HOOK_FIELD_CHARS),
        name: clean_bounded(&item.name, 120),
        timeout: item.timeout.filter(|&t| t > 0 && u32::try_from(t).is_ok()),
        tool_owner: item
            .tool_owner
            .map(|t| clean_bounded(&t, 80))
            .filter(|t| !t.is_empty()),
        blocked: item
            .blocked
            .map(|b| clean_bounded(&b, MAX_OUTSIDE_HOOK_FIELD_CHARS))
            .filter(|b| !b.is_empty()),
    }
}

/// Transport kind for an outside MCP server reported by a paired machine.
#[derive(Clone, Copy, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum OutsideMcpTransport {
    Stdio,
    Http,
    Sse,
}

impl OutsideMcpTransport {
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Stdio => "stdio",
            Self::Http => "http",
            Self::Sse => "sse",
        }
    }

    #[must_use]
    pub const fn is_remote(self) -> bool {
        matches!(self, Self::Http | Self::Sse)
    }
}

/// Compact, secret-free metadata for one MCP server found outside Mixtape in a harness's
/// config. Never carries raw secrets: commands are redacted, URLs strip userinfo/query/
/// fragment, and `secret_env_keys` carries key/header NAMES only, never values.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct OutsideMcpReport {
    /// Stable item key (`mcp:<harness>:<config>#<name>`), never holding raw secrets.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub key: String,
    /// Server name as configured in the harness.
    pub name: String,
    /// Transport (`stdio`, `http`, or `sse`).
    pub transport: OutsideMcpTransport,
    /// Redacted display summary: masked command line for `stdio`, sanitized URL for
    /// `http`/`sse`. Bounded and secret-free.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub target: String,
    /// Keyless `stdio` command (home shown as `~`). Always empty when `has_secrets` or
    /// `transport != Stdio`.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub command: String,
    /// Keyless `stdio` arguments (home shown as `~`). Always empty when `has_secrets` or
    /// `transport != Stdio`.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub args: Vec<String>,
    /// Keyless `stdio` plain env vars (home shown as `~`). Always empty when `has_secrets`
    /// or `transport != Stdio`.
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub env: std::collections::BTreeMap<String, String>,
    /// Sanitized URL for `http`/`sse` servers (userinfo, query, and fragment stripped).
    /// Never holds credentials or query-param tokens.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub url: Option<String>,
    /// Whether the server's harness config holds any API key, token, auth header,
    /// secret env var, credential arg, or URL credential/query secret.
    #[serde(default, skip_serializing_if = "is_false")]
    pub has_secrets: bool,
    /// Secret env variable or HTTP header KEY NAMES only (NEVER values).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub secret_env_keys: Vec<String>,
    /// Config file display path on the machine (`~/...`).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub config: String,
    /// Optional manual cleanup notice when Mixtape does not remove the original entry.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cleanup_notice: Option<String>,
}

/// Outcome of sanitizing an outside MCP server's URL before display or reporting.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct RedactedUrl {
    /// Scheme + host[:port] + path with userinfo, query string, fragment, and secret path
    /// segments stripped; `None` when not an `http(s)` URL or when host itself looks secret.
    pub url: Option<String>,
    /// True when the raw URL held userinfo (`@`), a secret-looking query/fragment/path
    /// token, or `{secret:...}`.
    pub had_secret: bool,
    /// True when any query string or fragment was stripped.
    pub had_query: bool,
}

/// Strips credentials (userinfo), query strings, fragments, and secret-shaped path segments
/// from a URL so no URL-embedded API key or token can leave a machine or enter `clients.json`.
#[must_use]
pub fn redact_mcp_url(raw: &str) -> RedactedUrl {
    use crate::catalog::secret::{looks_secret, secret_env, secret_name};

    let trimmed = raw.trim();
    if trimmed.is_empty()
        || trimmed.contains(|c: char| c.is_whitespace() || c.is_control() || c == '\\')
    {
        return RedactedUrl {
            url: None,
            had_secret: looks_secret(trimmed),
            had_query: false,
        };
    }
    let Some((raw_scheme, rest)) = trimmed.split_once("://") else {
        return RedactedUrl {
            url: None,
            had_secret: looks_secret(trimmed),
            had_query: false,
        };
    };
    let scheme = raw_scheme.to_ascii_lowercase();
    if scheme != "https" && scheme != "http" {
        return RedactedUrl {
            url: None,
            had_secret: looks_secret(trimmed),
            had_query: false,
        };
    }

    let (before_frag, frag) = match rest.split_once('#') {
        Some((b, f)) => (b, Some(f)),
        None => (rest, None),
    };
    let (before_query, query) = match before_frag.split_once('?') {
        Some((b, q)) => (b, Some(q)),
        None => (before_frag, None),
    };
    let had_query = query.is_some() || frag.is_some();
    let mut had_secret = trimmed.contains("{secret:") || looks_secret(trimmed);
    if let Some(q) = query
        && (looks_secret(q)
            || q.split('&').any(|pair| {
                pair.split_once('=')
                    .is_some_and(|(k, v)| secret_name(k) || secret_env(k, v) || looks_secret(v))
            }))
    {
        had_secret = true;
    }
    if let Some(f) = frag
        && looks_secret(f)
    {
        had_secret = true;
    }

    let (raw_authority, raw_path) = match before_query.split_once('/') {
        Some((a, p)) => (a, Some(p)),
        None => (before_query, None),
    };
    let authority = match raw_authority.rsplit_once('@') {
        Some((_, host_part)) => {
            had_secret = true;
            host_part
        }
        None => raw_authority,
    };
    if authority.is_empty() || !authority.is_ascii() || looks_secret(authority) {
        return RedactedUrl {
            url: None,
            had_secret: true,
            had_query,
        };
    }
    let path_has_secret = raw_path.is_some_and(|p| {
        p.split('/')
            .any(|seg| !seg.is_empty() && (looks_secret(seg) || seg.contains("{secret:")))
    });
    let safe_path = if path_has_secret {
        had_secret = true;
        Some("/…".to_owned())
    } else {
        raw_path.map(|p| format!("/{p}"))
    };
    let mut clean = match safe_path {
        Some(p) => format!("{scheme}://{authority}{p}"),
        None => format!("{scheme}://{authority}"),
    };
    if looks_secret(&clean) {
        had_secret = true;
        clean = format!("{scheme}://{authority}/…");
        if looks_secret(&clean) {
            return RedactedUrl {
                url: None,
                had_secret: true,
                had_query,
            };
        }
    }
    RedactedUrl {
        url: Some(clean_bounded(&clean, MAX_OUTSIDE_MCP_VALUE_CHARS)),
        had_secret,
        had_query,
    }
}

/// Sanitizes and bounds every field of an [`OutsideMcpReport`], guaranteeing no raw secret
/// values, key-shaped env names, URL credentials/query tokens, control characters, or
/// oversized fields are ever persisted or displayed. Returns `None` if the server name
/// itself is empty or looks like a secret.
#[allow(clippy::too_many_lines)]
#[must_use]
pub fn sanitize_outside_mcp(item: OutsideMcpReport) -> Option<OutsideMcpReport> {
    use crate::catalog::secret::{key_like_name, looks_secret, secret_env, secret_in_command};

    let name = clean_bounded(&item.name, 120);
    if name.is_empty() || looks_secret(&name) || key_like_name(&name) {
        return None;
    }

    let config = clean_bounded(&item.config, MAX_OUTSIDE_MCP_VALUE_CHARS);
    let config = if looks_secret(&config) || command_holds_secret(&config) {
        String::new()
    } else {
        config
    };
    let key = clean_bounded(&item.key, MAX_OUTSIDE_MCP_VALUE_CHARS);
    let key = if looks_secret(&key) || command_holds_secret(&key) {
        String::new()
    } else {
        key
    };

    let mut has_secrets = item.has_secrets;
    let mut secret_env_keys: Vec<String> = item
        .secret_env_keys
        .into_iter()
        .map(|k| clean_bounded(&k, 128))
        .filter(|k| !k.is_empty() && !key_like_name(k) && !looks_secret(k))
        .take(MAX_OUTSIDE_MCP_SECRET_KEYS)
        .collect();
    secret_env_keys.sort();
    secret_env_keys.dedup();

    let mut url: Option<String> = None;
    if item.transport.is_remote() {
        let raw_url = item.url.as_deref().unwrap_or(item.target.as_str());
        let redacted = redact_mcp_url(raw_url);
        if redacted.had_secret {
            has_secrets = true;
        }
        url = redacted.url;
    }

    let mut command = String::new();
    let mut args = Vec::new();
    let mut env = std::collections::BTreeMap::new();
    if item.transport == OutsideMcpTransport::Stdio && !has_secrets {
        let cand_cmd = clean_bounded(&item.command, MAX_OUTSIDE_MCP_VALUE_CHARS);
        let cand_args: Vec<String> = item
            .args
            .into_iter()
            .take(MAX_OUTSIDE_MCP_ARGS)
            .map(|a| clean_bounded(&a, MAX_OUTSIDE_MCP_VALUE_CHARS))
            .collect();
        let mut cand_env = std::collections::BTreeMap::new();
        let mut env_secret = false;
        for (k, v) in item.env.into_iter().take(MAX_OUTSIDE_MCP_ENV) {
            let ck = clean_bounded(&k, 128);
            let cv = clean_bounded(&v, MAX_OUTSIDE_MCP_VALUE_CHARS);
            if ck.is_empty() || key_like_name(&ck) || looks_secret(&ck) {
                env_secret = true;
                continue;
            }
            if secret_env(&ck, &cv) || looks_secret(&cv) {
                env_secret = true;
                if secret_env_keys.len() < MAX_OUTSIDE_MCP_SECRET_KEYS
                    && !secret_env_keys.contains(&ck)
                {
                    secret_env_keys.push(ck);
                }
                continue;
            }
            cand_env.insert(ck, cv);
        }
        let cmd_secret = looks_secret(&cand_cmd)
            || command_holds_secret(&cand_cmd)
            || secret_in_command(Some(&cand_cmd), &cand_args)
            || cand_args
                .iter()
                .any(|a| looks_secret(a) || command_holds_secret(a));
        if env_secret || cmd_secret {
            has_secrets = true;
            secret_env_keys.sort();
            secret_env_keys.dedup();
        } else {
            command = cand_cmd;
            args = cand_args;
            env = cand_env;
        }
    }

    let target = if item.transport.is_remote() {
        url.clone().unwrap_or_default()
    } else if has_secrets {
        let base = if item.command.is_empty() {
            item.target.split_whitespace().next().unwrap_or_default()
        } else if command_holds_secret(&item.command) {
            item.command.split_whitespace().next().unwrap_or_default()
        } else {
            item.command.as_str()
        };
        let cleaned = clean_bounded(base, MAX_OUTSIDE_MCP_VALUE_CHARS);
        if looks_secret(&cleaned) || command_holds_secret(&cleaned) || cleaned.is_empty() {
            String::new()
        } else {
            redact_hook_command(&cleaned)
        }
    } else if !item.target.is_empty() {
        redact_hook_command(&item.target)
    } else {
        let joined = std::iter::once(command.as_str())
            .chain(args.iter().map(String::as_str))
            .collect::<Vec<_>>()
            .join(" ");
        redact_hook_command(&joined)
    };

    let cleanup_notice = item
        .cleanup_notice
        .map(|n| clean_bounded(&n, MAX_OUTSIDE_MCP_VALUE_CHARS))
        .filter(|n| !n.is_empty() && !looks_secret(n));

    Some(OutsideMcpReport {
        key,
        name,
        transport: item.transport,
        target,
        command,
        args,
        env,
        url,
        has_secrets,
        secret_env_keys,
        config,
        cleanup_notice,
    })
}

/// Compact, zero-secret metadata for one subagent definition found outside Mixtape in a
/// harness's subagent folder (`~/.claude/agents/*.md`, `~/.codex/agents/*.toml`,
/// `~/.config/opencode/agents/*.md`, `~/.grok/agents/*.md`). Never carries the prompt body
/// or any secret-shaped line.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct OutsideSubagentSummary {
    /// Stable item key (`subagent:~/.codex/agents/<file>`), never containing secrets.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub key: String,
    /// File stem (subagent slug or raw stem if invalid).
    pub name: String,
    /// Display path on the machine (`~/...`).
    pub shown: String,
    /// Secret-free one-line description from frontmatter or Codex TOML `description`, if any.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub description: String,
    /// Harness definition format (`claude`, `opencode`, `codex`).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub format: String,
    /// True when the subagent file contains a secret-shaped line (never transmitted).
    #[serde(default, skip_serializing_if = "is_false")]
    pub has_secret: bool,
    /// Why this subagent cannot be brought in as it is, or `None` when importable.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub blocked: Option<String>,
}

/// Sanitizes and bounds every field of an [`OutsideSubagentSummary`], ensuring no prompt
/// bodies, secrets, control characters, or oversized strings enter `clients.json` or UI.
/// Returns `None` if `name` or `shown` is empty or looks like a secret.
#[must_use]
pub fn sanitize_outside_subagent(item: OutsideSubagentSummary) -> Option<OutsideSubagentSummary> {
    use crate::catalog::secret::{key_like_name, looks_secret, secret_line};

    let name = clean_bounded(&item.name, 120);
    if name.is_empty() || looks_secret(&name) || key_like_name(&name) {
        return None;
    }
    if item.shown.chars().any(char::is_control) {
        return None;
    }
    let shown = item.shown.trim();
    if shown.is_empty()
        || shown.chars().count() > MAX_OUTSIDE_SUBAGENT_FIELD_CHARS
        || !shown.starts_with("~/")
        || shown.contains(':')
        || shown.contains('\\')
        || shown.strip_prefix("~/").is_none_or(|rest| {
            rest.is_empty() || rest.split('/').any(|s| s.is_empty() || s == "..")
        })
        || looks_secret(shown)
        || command_holds_secret(shown)
    {
        return None;
    }
    let shown = shown.to_owned();
    let key = crate::catalog::Keep::key(crate::catalog::KeepKind::Subagent, &shown);
    let mut has_secret = item.has_secret;
    let raw_desc = clean_bounded(&item.description, MAX_OUTSIDE_SUBAGENT_DESC_CHARS);
    let description = if has_secret
        || looks_secret(&raw_desc)
        || secret_line(&raw_desc).is_some()
        || command_holds_secret(&raw_desc)
    {
        if !raw_desc.is_empty() && !has_secret {
            has_secret = true;
        }
        String::new()
    } else {
        raw_desc
    };
    let format = match item.format.trim() {
        "claude" => "claude".to_owned(),
        "opencode" => "opencode".to_owned(),
        "codex" => "codex".to_owned(),
        _ => String::new(),
    };
    let blocked = item
        .blocked
        .map(|b| clean_bounded(&b, MAX_OUTSIDE_SUBAGENT_FIELD_CHARS))
        .filter(|b| !b.is_empty())
        .map(|b| {
            if looks_secret(&b) || secret_line(&b).is_some() || command_holds_secret(&b) {
                "Holds what looks like a secret; secrets never go in git. Remove the secret first"
                    .to_owned()
            } else {
                b
            }
        });
    let blocked = if has_secret && blocked.is_none() {
        Some(
            "Holds what looks like a secret; secrets never go in git. Remove the secret first"
                .to_owned(),
        )
    } else {
        blocked
    };
    Some(OutsideSubagentSummary {
        key,
        name,
        shown,
        description,
        format,
        has_secret,
        blocked,
    })
}

/// Compact, zero-secret metadata for one agent's own home instruction file found outside
/// Mixtape (e.g. `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`). Never carries instruction
/// bodies or raw secrets.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct OutsideInstructionSummary {
    /// Canonical keep key (`instruction:<shown>`). Never holds raw content or secrets.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub key: String,
    /// Home-relative display path (`~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, ...).
    pub shown: String,
    /// True when the file already imports Global and also has text of its own.
    #[serde(default, skip_serializing_if = "is_false")]
    pub imports_global: bool,
    /// Line count of the agent's own instruction text.
    #[serde(default)]
    pub lines: u32,
    /// Byte size of the agent's own instruction text.
    #[serde(default)]
    pub bytes: u32,
    /// True when a secret-shaped line was detected locally (file stays on machine).
    #[serde(default, skip_serializing_if = "is_false")]
    pub has_secret: bool,
    /// Reason it cannot be brought in (secret, oversized, symlink, etc.), or `None`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub blocked: Option<String>,
}

/// Validates a home-relative display path (`~/...`) with no control chars, `:`, `\`, `..`,
/// or secret-shaped content.
fn sanitize_home_shown(raw: &str) -> Option<String> {
    use crate::catalog::secret::looks_secret;

    if raw.chars().any(char::is_control) {
        return None;
    }
    let shown = raw.trim();
    if shown.is_empty()
        || shown.chars().count() > MAX_OUTSIDE_FIELD_CHARS
        || !shown.starts_with("~/")
        || shown.contains(':')
        || shown.contains('\\')
        || shown.strip_prefix("~/").is_none_or(|rest| {
            rest.is_empty() || rest.split('/').any(|s| s.is_empty() || s == "..")
        })
        || looks_secret(shown)
        || command_holds_secret(shown)
    {
        return None;
    }
    Some(shown.to_owned())
}

/// Sanitizes an optional blocked reason so raw secrets never leave a machine or enter
/// `clients.json`.
fn sanitize_blocked_reason(raw: Option<String>, has_secret: bool) -> Option<String> {
    use crate::catalog::secret::{looks_secret, secret_line};

    const SECRET_MSG: &str =
        "Holds what looks like a secret; secrets never go in git. Remove the secret first";

    let cleaned = raw
        .map(|b| clean_bounded(&b, MAX_OUTSIDE_FIELD_CHARS))
        .filter(|b| !b.is_empty())
        .map(|b| {
            if looks_secret(&b) || secret_line(&b).is_some() || command_holds_secret(&b) {
                SECRET_MSG.to_owned()
            } else {
                b
            }
        });
    if has_secret && cleaned.is_none() {
        Some(SECRET_MSG.to_owned())
    } else {
        cleaned
    }
}

/// Sanitizes and bounds every field of an [`OutsideInstructionSummary`], ensuring no
/// instruction bodies, secrets, control characters, or path traversals enter `clients.json`.
#[must_use]
pub fn sanitize_outside_instruction(
    item: OutsideInstructionSummary,
) -> Option<OutsideInstructionSummary> {
    let shown = sanitize_home_shown(&item.shown)?;
    let key = crate::catalog::Keep::key(crate::catalog::KeepKind::Instruction, &shown);
    let blocked = sanitize_blocked_reason(item.blocked, item.has_secret);
    Some(OutsideInstructionSummary {
        key,
        shown,
        imports_global: item.imports_global,
        lines: item.lines,
        bytes: item.bytes,
        has_secret: item.has_secret,
        blocked,
    })
}

/// Compact, zero-secret metadata for one memory note found outside Mixtape on a paired
/// machine (registered project notes or unregistered stray notes under `~/.claude/projects/`).
/// Never carries note bodies or raw secrets.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct OutsideMemorySummary {
    /// Canonical keep key (`memory:<shown>`).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub key: String,
    /// Note filename (`MEMORY.md`, `staging.md`, ...).
    pub file: String,
    /// Home-relative display path (`~/.claude/projects/<folder>/memory/<file>`).
    pub shown: String,
    /// Registered project slug when known on that machine; `None` for stray/unregistered repos.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project: Option<Slug>,
    /// Claude Code's folder key under `~/.claude/projects` (e.g. `-home-u-Projects-beta`).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub folder_key: String,
    /// True when a secret-shaped line was detected locally (note stays on machine).
    #[serde(default, skip_serializing_if = "is_false")]
    pub has_secret: bool,
    /// Reason it cannot be brought in (secret, oversized, non-UTF8, etc.), or `None`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub blocked: Option<String>,
}

/// Sanitizes and bounds every field of an [`OutsideMemorySummary`], ensuring no note
/// bodies, secrets, control characters, or path traversals enter `clients.json`.
#[must_use]
pub fn sanitize_outside_memory(item: OutsideMemorySummary) -> Option<OutsideMemorySummary> {
    use crate::catalog::secret::{key_like_name, looks_secret};

    let file = item.file.trim();
    if file.is_empty()
        || file.chars().count() > 160
        || file.chars().any(char::is_control)
        || file.contains(['/', '\\', ':'])
        || file == "."
        || file == ".."
        || file.starts_with('.')
        || !file
            .rsplit_once('.')
            .is_some_and(|(stem, ext)| !stem.is_empty() && ext == "md")
        || looks_secret(file)
        || key_like_name(file)
    {
        return None;
    }
    let shown = sanitize_home_shown(&item.shown)?;
    let folder_key = item.folder_key.trim();
    let folder_key = if folder_key.is_empty()
        || folder_key.chars().count() > 200
        || folder_key.chars().any(char::is_control)
        || folder_key.contains(['/', '\\', ':'])
        || folder_key == "."
        || folder_key == ".."
        || looks_secret(folder_key)
        || command_holds_secret(folder_key)
    {
        String::new()
    } else {
        folder_key.to_owned()
    };
    let key = crate::catalog::Keep::key(crate::catalog::KeepKind::Memory, &shown);
    let blocked = sanitize_blocked_reason(item.blocked, item.has_secret);
    Some(OutsideMemorySummary {
        key,
        file: file.to_owned(),
        shown,
        project: item.project,
        folder_key,
        has_secret: item.has_secret,
        blocked,
    })
}

/// Bounds and strips control characters from [`Report::missing_requires`].
#[must_use]
pub fn sanitize_missing_requires(
    raw: std::collections::BTreeMap<String, Vec<String>>,
) -> std::collections::BTreeMap<String, Vec<String>> {
    let mut out = std::collections::BTreeMap::new();
    for (skill, reqs) in raw {
        if out.len() >= MAX_MISSING_REQUIRES_SKILLS {
            break;
        }
        let skill = clean_bounded(&skill, MAX_MISSING_REQUIRE_CHARS);
        if skill.is_empty() {
            continue;
        }
        let mut cleaned = Vec::new();
        for req in reqs {
            if cleaned.len() >= MAX_MISSING_REQUIRES_PER_SKILL {
                break;
            }
            let req = clean_bounded(&req, MAX_MISSING_REQUIRE_CHARS);
            if !req.is_empty() && !cleaned.contains(&req) {
                cleaned.push(req);
            }
        }
        if !cleaned.is_empty() {
            out.insert(skill, cleaned);
        }
    }
    out
}

/// How one harness looks on a client after it applied a release.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct HarnessReport {
    pub kind: HarnessKind,
    pub present: bool,
    pub skills_from_mixtape: u32,
    pub skills_outside: u32,
    pub broken: u32,
    /// `linked`, `imports`, `separate` or `missing`.
    pub instructions: String,
    /// Outside home instruction files found for this harness (never managed Mixtape links;
    /// zero-secret metadata only, bounded per harness). Absent from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub instructions_outside: Vec<OutsideInstructionSummary>,
    pub hooks_managed: u32,
    /// Outside hooks found in this harness's own config (never managed Mixtape entries;
    /// secret-masked and bounded). Absent in reports from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub hooks_outside: Vec<OutsideHookSummary>,
    /// Subagent definitions linked from Mixtape's copies. Absent in reports from older clients.
    #[serde(default)]
    pub agents_from_mixtape: u32,
    /// Outside subagents found in this harness's own subagent folder (never managed Mixtape
    /// links; zero-secret metadata only, bounded per harness). Absent from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub subagents_outside: Vec<OutsideSubagentSummary>,
    /// MCP servers Mixtape wrote into the harness's own MCP config. Absent in reports from
    /// older clients.
    #[serde(default)]
    pub mcp_from_mixtape: u32,
    /// The names of those servers, for the MCP page's grid. Absent from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub mcp_servers: Vec<String>,
    /// Mixtape servers the owner also set up by hand in this harness, so they show as a
    /// problem on the MCP page. Names only.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub mcp_by_hand: Vec<String>,
    /// Outside MCP servers found in this harness's own config (never managed Mixtape entries;
    /// secret-free and bounded). Absent in reports from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub mcp_outside: Vec<OutsideMcpReport>,
}

/// What one outside skill entry is.
#[derive(Clone, Copy, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum OutsideKind {
    /// A real folder of its own.
    Folder,
    /// A link to a folder Mixtape doesn't manage.
    Link,
    /// A link whose target is gone.
    Broken,
}

/// A skill in an agent's folder on a machine that isn't Mixtape's, so the hub can show
/// what each machine has outside Mixtape (decision 0027). Never carries raw file bodies or
/// secrets.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct OutsideSkill {
    pub name: String,
    /// The entry's path, home shown as `~`.
    pub path: String,
    pub kind: OutsideKind,
    /// For a link: where it points, as written in it (home shown as `~`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target: Option<String>,
    /// `Tree::exact_digest` of the folder (through a link too), when it holds only plain
    /// files and folders within the limits: equal digests are the same skill.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub digest: Option<String>,
    /// Canonical item key (`skill:<path>`), always re-derived on the hub. Absent from older clients.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub key: String,
    /// Secret-free one-line description from `SKILL.md` frontmatter, if any. Absent from older clients.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub description: String,
    /// Agents set up on that machine that read this entry. Absent from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub agents: Vec<HarnessKind>,
    /// Advisory external-tool provenance (e.g. `"Omarchy"`, `"Homebrew"`, `"a tool"`) when the
    /// skill points into a tool's install. Never treated as an error. Absent for owner skills or
    /// older clients.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tool_owner: Option<String>,
    /// True when any file inside the skill holds a secret-shaped line (never transmitted).
    #[serde(default, skip_serializing_if = "is_false")]
    pub has_secret: bool,
    /// True when the skill folder contains executable or script files.
    #[serde(default, skip_serializing_if = "is_false")]
    pub has_scripts: bool,
    /// True when the content scanner flagged text inside the skill folder.
    #[serde(default, skip_serializing_if = "is_false")]
    pub has_flags: bool,
    /// Hard reason this skill cannot be brought in automatically (broken link, missing SKILL.md,
    /// invalid slug, secret, symlink escape, oversized). Tool provenance lives in `tool_owner`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub blocked: Option<String>,
}

/// Sanitizes and bounds every field of an [`OutsideSkill`], guaranteeing no skill bodies,
/// raw secrets, control characters, or path traversals enter `clients.json` or UI.
/// Always re-derives `key` canonically from `path`. Returns `None` if `name` or `path` is
/// empty, malformed, or looks like a secret.
#[must_use]
pub fn sanitize_outside_skill(item: OutsideSkill) -> Option<OutsideSkill> {
    use crate::catalog::secret::{key_like_name, looks_secret, secret_line};

    let name = clean_bounded(&item.name, 120);
    if name.is_empty() || looks_secret(&name) || key_like_name(&name) {
        return None;
    }
    let path = sanitize_home_shown(&item.path)?;
    let key = crate::catalog::Keep::key(crate::catalog::KeepKind::Skill, &path);

    let target = item
        .target
        .map(|t| clean_bounded(&t, MAX_OUTSIDE_FIELD_CHARS))
        .filter(|t| {
            !t.is_empty()
                && !looks_secret(t)
                && secret_line(t).is_none()
                && !command_holds_secret(t)
        });

    let digest = item.digest.and_then(|d| {
        let trimmed = d.trim();
        let valid = !trimmed.is_empty()
            && trimmed.len() <= 128
            && trimmed
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
        valid.then(|| trimmed.to_owned())
    });

    let mut has_secret = item.has_secret;
    let raw_desc = clean_bounded(&item.description, MAX_OUTSIDE_SKILL_DESC_CHARS);
    let description = if has_secret
        || looks_secret(&raw_desc)
        || secret_line(&raw_desc).is_some()
        || command_holds_secret(&raw_desc)
    {
        if !raw_desc.is_empty() && !has_secret {
            has_secret = true;
        }
        String::new()
    } else {
        raw_desc
    };

    let mut agents = Vec::new();
    for kind in item.agents {
        if !agents.contains(&kind) && agents.len() < HarnessKind::ALL.len() {
            agents.push(kind);
        }
    }

    let tool_owner = item.tool_owner.map(|t| clean_bounded(&t, 80)).filter(|t| {
        !t.is_empty() && !looks_secret(t) && secret_line(t).is_none() && !command_holds_secret(t)
    });

    if item
        .blocked
        .as_deref()
        .is_some_and(|b| looks_secret(b) || secret_line(b).is_some() || command_holds_secret(b))
    {
        has_secret = true;
    }
    let mut blocked = sanitize_blocked_reason(item.blocked, has_secret);
    if item.kind == OutsideKind::Broken && blocked.is_none() {
        blocked = Some("Broken link".to_owned());
    }

    Some(OutsideSkill {
        name,
        path,
        kind: item.kind,
        target,
        digest,
        key,
        description,
        agents,
        tool_owner,
        has_secret,
        has_scripts: item.has_scripts,
        has_flags: item.has_flags,
        blocked,
    })
}

/// A copy mxtp kept of a file or folder before it replaced or removed it, because
/// what took its place doesn't hold the same bytes. Copying it back restores it.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct KeptCopy {
    /// What was replaced or removed, home shown as `~`.
    pub original: String,
    /// Where the copy is, home shown as `~`.
    pub copy: String,
}

/// The client protocol this build speaks, sent in every report ([`Report::protocol_version`])
/// and in the `X-Mixtape-Protocol` header of every request to the hub.
///
/// - `1` (or absent): mxtp from before never-expiring delegations and typed problems.
///   Such a machine refuses an update signed under a delegation with no expiry, so routine
///   updates wait there for the passkey.
/// - `2`: accepts never-expiring delegations, reports [`Report::problem_items`] and its
///   contact with the hub ([`Report::last_hub_ok_at`], [`Report::last_contact_error`]).
pub const PROTOCOL_VERSION: u32 = 2;

/// The header every mxtp request carries its [`PROTOCOL_VERSION`] in.
pub const PROTOCOL_HEADER: &str = "x-mixtape-protocol";

/// Why a machine couldn't reach the hub, as far as its network library could tell.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, serde::Serialize, serde::Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum NetErrorKind {
    /// The hub's name didn't resolve.
    Dns,
    /// The TLS handshake failed (a certificate, or something that isn't the hub answering).
    Tls,
    /// Nothing listens at the hub's address.
    Refused,
    /// The hub didn't answer in time.
    Timeout,
    /// Anything else, including a kind a newer client names.
    #[serde(other)]
    Other,
}

impl NetErrorKind {
    /// "DNS", "TLS", … as a status line names it.
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Dns => "DNS",
            Self::Tls => "TLS",
            Self::Refused => "connection refused",
            Self::Timeout => "timed out",
            Self::Other => "network error",
        }
    }
}

/// What one reported problem is, so the hub routes it without reading its words
/// (decision 0089: only machine faults show in red on Machines).
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
#[serde(tag = "kind", rename_all = "kebab-case")]
pub enum ProblemKind {
    /// A request to the hub failed.
    HubUnreachable { cause: NetErrorKind },
    /// The hub no longer knows this login, or revoked its gateway token.
    AuthRevoked,
    /// A delegated update was refused: it needs one the owner's passkey signs.
    DelegationRefused,
    /// A delegated update waits because this machine's clock isn't synchronized.
    ClockUntrusted,
    /// Claude Code notes on this machine that Mixtape doesn't hold yet: Home's To review.
    NotesToBringIn { count: usize, folders: usize },
    /// A hook left out where what it runs isn't: a choice working as meant, never red.
    HookSkipped { name: String },
    /// A skill that can't be installed as it is.
    SkillSkipped { name: String },
    /// A planned write failed.
    WriteFailed,
    /// A project has its own skill of the name of a global skill placed there, so the
    /// global one isn't linked in it.
    SkillShadowed { name: String, project: String },
    /// The hub served an mxtp build that isn't the one the owner's passkey signed, so
    /// this machine kept its own. Expected while the hub holds a build no update names yet.
    BuildRefused,
    /// The signed mxtp build failed here, so this machine went back to its old one.
    BuildRolledBack,
    /// Any other fault, including a kind a newer client names.
    #[serde(other)]
    Other,
}

impl ProblemKind {
    /// Whether it is a fault to fix on that machine, the only kind Machines shows in red.
    /// A skill the store holds that machines skip or that a project's own skill shadows is
    /// the store's to fix, and the hub finds it in the store itself (Home's To review, the
    /// Skills page), so it is never a machine's fault.
    #[must_use]
    pub const fn is_fault(&self) -> bool {
        !matches!(
            self,
            Self::NotesToBringIn { .. }
                | Self::HookSkipped { .. }
                | Self::SkillSkipped { .. }
                | Self::SkillShadowed { .. }
        )
    }
}

/// Whether a problem line reported by `mxtp` (or persisted in `last-update.json`) is an
/// expected, benign `requires`-skip on this machine rather than something needing action:
///
/// - `skill <name> skipped here: requires ...` (an optional skill whose CLI/path isn't
///   installed on this machine)
/// - `MCP server <name> isn't set up on this machine: a path it requires is missing`
///   (an unscoped local MCP server meant to run wherever its binary exists, as well as
///   existing `last-update.json` files written before pinned-machine phrasing)
///
/// Explicitly pinned MCP servers (`"MCP server <name> is pinned to this machine, but a
/// path it requires is missing"`), broken links, refused updates, duplicates, and write
/// errors return `false` so they remain visible and actionable.
#[must_use]
pub fn is_benign_requires_skip(problem: &str) -> bool {
    let trimmed = problem.trim();
    if let Some(rest) = trimmed.strip_prefix("skill ")
        && let Some((name, _)) = rest.split_once(" skipped here: requires ")
        && !name.trim().is_empty()
    {
        return true;
    }
    if let Some(rest) = trimmed.strip_prefix("MCP server ")
        && let Some((name, _)) =
            rest.split_once(" isn't set up on this machine: a path it requires is missing")
        && !name.trim().is_empty()
    {
        return true;
    }
    false
}

/// One problem a pass reports: its kind, and the sentence mxtp printed.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct ReportedProblem {
    #[serde(flatten)]
    pub kind: ProblemKind,
    pub text: String,
}

/// A time mxtp couldn't reach the hub: when the run of failures began, and why.
#[derive(Clone, Copy, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct ContactError {
    /// Seconds since the Unix epoch.
    pub at: u64,
    pub kind: NetErrorKind,
}

/// Reads [`Report::problem_items`] leniently: an item this build can't read (a newer
/// client's) is dropped rather than refusing the whole report.
fn lenient_problems<'de, D>(d: D) -> Result<Vec<ReportedProblem>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    #[derive(serde::Deserialize)]
    #[serde(untagged)]
    enum Item {
        Known(ReportedProblem),
        Unknown(serde::de::IgnoredAny),
    }
    let items: Vec<Item> = serde::Deserialize::deserialize(d)?;
    Ok(items
        .into_iter()
        .filter_map(|i| match i {
            Item::Known(p) => Some(p),
            Item::Unknown(_) => None,
        })
        .collect())
}

/// Helper for `serde(skip_serializing_if)` on optional boolean flags so older report
/// formats stay unchanged when false.
#[allow(clippy::trivially_copy_pass_by_ref)]
const fn is_false(b: &bool) -> bool {
    !*b
}

/// What a client tells the hub after each run.
#[derive(Clone, Debug, Default, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct Report {
    /// The release now applied, if any.
    pub release: Option<u64>,
    /// Seconds since the Unix epoch.
    pub at: u64,
    pub harnesses: Vec<HarnessReport>,
    /// Things the client couldn't do, in words.
    pub problems: Vec<String>,
    /// MCP servers this machine skipped: a `requires` path is missing, or it was refused.
    /// Names only; absent from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub mcp_skipped: Vec<String>,
    /// Skills seen in the agents' home folders that aren't Mixtape's, at most a few hundred.
    /// Absent in reports from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub outside: Vec<OutsideSkill>,
    /// Copies kept this run of what mxtp replaced or removed, at most
    /// [`MAX_KEPT_EDITS`]. Absent in reports from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub kept: Vec<KeptCopy>,
    /// Files changed or added on this machine inside Mixtape's local copies that mxtp kept
    /// before updating a copy in the last seven days and still holds (at most
    /// [`MAX_KEPT_EDITS`], newest first). Absent in reports from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub kept_edits: Vec<KeptCopy>,
    /// What the person turned off on this machine only (Local Mixtape). Absent in reports
    /// from older clients.
    #[serde(default, skip_serializing_if = "Overrides::is_empty")]
    pub overrides: Overrides,
    /// [`Report::problems`] again, each with its kind. Older hubs and tools keep reading
    /// `problems`; absent from older clients, whose lines the hub still reads by their words.
    #[serde(
        default,
        skip_serializing_if = "Vec::is_empty",
        deserialize_with = "lenient_problems"
    )]
    pub problem_items: Vec<ReportedProblem>,
    /// The client's [`PROTOCOL_VERSION`]; absent from older clients (protocol 1).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub protocol_version: Option<u32>,
    /// The mxtp build, such as `0.1.0`; absent from older clients.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub client_version: Option<String>,
    /// When this machine last reached the hub before this run, as its state recorded it
    /// (seconds since the Unix epoch).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_hub_ok_at: Option<u64>,
    /// The run of failed contacts that ended with this report, if one did: sent once.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_contact_error: Option<ContactError>,
    /// Whether this machine has the Mixtape T3 Code overlay enabled. Absent or `false`
    /// from older clients.
    #[serde(default, skip_serializing_if = "is_false")]
    pub t3_overlay_enabled: bool,
    /// Global skills whose `requires` CLI/path entries are currently missing on this machine
    /// (skill name → missing requirement names), recorded even when `machines-on` keeps the
    /// skill installed. Absent in reports from older clients.
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub missing_requires: std::collections::BTreeMap<String, Vec<String>>,
    /// Outside memory notes (registered project notes and unregistered stray notes) found on
    /// this machine (zero-secret metadata only, bounded). Absent from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub memory_outside: Vec<OutsideMemorySummary>,
    /// Normalized, non-sensitive domains discovered read-only (zero decryption) from local
    /// browser cookie stores on this machine. Populated only when local cookie source sharing
    /// is enabled (`[cookies] source = true`); bounded to [`MAX_DISCOVERED_COOKIE_DOMAINS`].
    /// Never carries cookie names, counts, or values. Absent from older clients or when off.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub cookie_domains_discovered: Vec<DiscoveredCookieDomain>,
}

impl Report {
    /// Each problem with its kind: [`Report::problem_items`] when the client sent them,
    /// else `None` (an older client: only its words are known).
    #[must_use]
    pub fn typed_problems(&self) -> Option<&[ReportedProblem]> {
        (!self.problem_items.is_empty()).then_some(self.problem_items.as_slice())
    }
}

/// Machine-only overrides: things turned off on one machine, kept in that machine's
/// `~/.config/mixtape/overrides.toml` and never in git. They can only turn something off,
/// so nothing runs on a machine that didn't arrive in a signed update.
#[derive(Clone, Debug, Default, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct Overrides {
    /// Skills mxtp doesn't link on this machine, by name.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub skills_off: Vec<String>,
    /// Hooks mxtp doesn't install on this machine, by name.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub hooks_off: Vec<String>,
}

impl Overrides {
    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.skills_off.is_empty() && self.hooks_off.is_empty()
    }
}

/// At most this many of [`Report::kept`] and of [`Report::kept_edits`] are sent.
pub const MAX_KEPT_EDITS: usize = 50;

// ---------------------------------------------------------------- hub ↔ admin CLI messages

/// One paired OS account on a machine, as returned by the hub's admin API.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct ClientSummary {
    pub id: String,
    pub user: String,
    pub paired: u64,
    pub last_seen: Option<u64>,
    pub release: Option<u64>,
    #[serde(default)]
    pub problems: Vec<String>,
}

/// One machine known to the hub, paired or not.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct MachineSummary {
    pub name: String,
    pub hub: bool,
    pub clients: Vec<ClientSummary>,
}

/// The hub's machine inventory for `mxtp machines`.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct MachinesListResponse {
    pub hub: String,
    pub origin: String,
    pub latest_release: Option<u64>,
    pub machines: Vec<MachineSummary>,
}

/// A fresh one-time pairing code and install command from the hub.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct PairCodeResponse {
    pub origin: String,
    pub code: String,
    pub command: String,
    pub ttl_seconds: u64,
}

/// Request to add a tracked machine name on the hub.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct AddMachineRequest {
    pub name: String,
}

/// What removing a machine or client id deleted on the hub.
#[derive(Clone, Debug, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct RemoveMachineResponse {
    pub removed_machine: bool,
    pub removed_clients: usize,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn typed_problems_ride_beside_the_words_and_round_trip() {
        let report = Report {
            release: Some(3),
            at: 10,
            problems: vec!["couldn't reach the hub (TLS)".to_owned()],
            problem_items: vec![
                ReportedProblem {
                    kind: ProblemKind::HubUnreachable {
                        cause: NetErrorKind::Tls,
                    },
                    text: "couldn't reach the hub (TLS)".to_owned(),
                },
                ReportedProblem {
                    kind: ProblemKind::NotesToBringIn {
                        count: 2,
                        folders: 1,
                    },
                    text: "2 notes".to_owned(),
                },
                ReportedProblem {
                    kind: ProblemKind::WriteFailed,
                    text: "can't write".to_owned(),
                },
            ],
            protocol_version: Some(PROTOCOL_VERSION),
            client_version: Some("0.1.0".to_owned()),
            last_hub_ok_at: Some(5),
            last_contact_error: Some(ContactError {
                at: 7,
                kind: NetErrorKind::Dns,
            }),
            t3_overlay_enabled: true,
            missing_requires: std::collections::BTreeMap::from([(
                "apple-release".to_owned(),
                vec!["xcodebuild".to_owned()],
            )]),
            ..Report::default()
        };
        let json = serde_json::to_value(&report).unwrap();
        assert_eq!(
            json["problem_items"][0],
            serde_json::json!({"kind": "hub-unreachable", "cause": "tls", "text": "couldn't reach the hub (TLS)"})
        );
        assert_eq!(json["problem_items"][2]["kind"], "write-failed");
        assert_eq!(json["last_contact_error"]["kind"], "dns");
        assert_eq!(json["t3_overlay_enabled"], true);
        assert_eq!(
            json["missing_requires"],
            serde_json::json!({"apple-release": ["xcodebuild"]})
        );
        assert_eq!(serde_json::from_value::<Report>(json).unwrap(), report);
    }

    #[test]
    fn an_older_report_reads_with_none_of_the_new_fields_and_writes_none() {
        let old = r#"{"release":1,"at":0,"harnesses":[],"problems":["x"]}"#;
        let report: Report = serde_json::from_str(old).unwrap();
        assert!(report.typed_problems().is_none());
        assert_eq!(report.protocol_version, None);
        assert!(!report.t3_overlay_enabled);
        assert!(report.missing_requires.is_empty());
        let again = serde_json::to_value(&report).unwrap();
        for absent in [
            "problem_items",
            "protocol_version",
            "client_version",
            "last_hub_ok_at",
            "last_contact_error",
            "t3_overlay_enabled",
            "missing_requires",
        ] {
            assert!(again.get(absent).is_none(), "{absent} is left out");
        }
    }

    #[test]
    fn sanitize_missing_requires_bounds_dedups_and_strips_controls() {
        let mut raw = std::collections::BTreeMap::new();
        raw.insert(String::new(), vec!["ignored".to_owned()]);
        raw.insert(
            "apple-\nrelease".to_owned(),
            vec![
                "xcodebuild".to_owned(),
                "xcodebuild".to_owned(),
                "  \t ".to_owned(),
                "xcrun\r\n".to_owned(),
            ],
        );
        for i in 0..(MAX_MISSING_REQUIRES_SKILLS + 25) {
            raw.insert(
                format!("skill-{i:04}"),
                (0..(MAX_MISSING_REQUIRES_PER_SKILL + 5))
                    .map(|j| format!("tool-{j}"))
                    .collect(),
            );
        }
        let cleaned = sanitize_missing_requires(raw);
        assert_eq!(cleaned.len(), MAX_MISSING_REQUIRES_SKILLS);
        assert_eq!(
            cleaned.get("apple- release"),
            Some(&vec!["xcodebuild".to_owned(), "xcrun".to_owned()])
        );
        assert_eq!(
            cleaned.get("skill-0000").map(Vec::len),
            Some(MAX_MISSING_REQUIRES_PER_SKILL)
        );
    }

    #[test]
    fn a_newer_clients_kinds_read_as_other_and_a_broken_item_is_dropped() {
        let json = r#"{"release":1,"at":0,"harnesses":[],"problems":["a","b","c"],
            "problem_items":[
              {"kind":"disk-full","text":"a","bytes":3},
              {"kind":"hub-unreachable","cause":"carrier-pigeon","text":"b"},
              {"kind":"notes-to-bring-in","count":-1,"folders":1,"text":"c"},
              {"text":"no kind"}
            ]}"#;
        let report: Report = serde_json::from_str(json).unwrap();
        let kinds: Vec<&ProblemKind> = report.problem_items.iter().map(|p| &p.kind).collect();
        assert_eq!(
            kinds,
            [
                &ProblemKind::Other,
                &ProblemKind::HubUnreachable {
                    cause: NetErrorKind::Other
                }
            ]
        );
    }

    #[test]
    fn only_machine_faults_are_faults() {
        for non_fault in [
            ProblemKind::NotesToBringIn {
                count: 1,
                folders: 1,
            },
            ProblemKind::HookSkipped {
                name: "guard".to_owned(),
            },
            ProblemKind::SkillSkipped {
                name: "x".to_owned(),
            },
            ProblemKind::SkillShadowed {
                name: "x".to_owned(),
                project: "app".to_owned(),
            },
        ] {
            assert!(!non_fault.is_fault(), "{non_fault:?}");
        }
        for fault in [
            ProblemKind::HubUnreachable {
                cause: NetErrorKind::Dns,
            },
            ProblemKind::AuthRevoked,
            ProblemKind::DelegationRefused,
            ProblemKind::ClockUntrusted,
            ProblemKind::WriteFailed,
            ProblemKind::BuildRefused,
            ProblemKind::BuildRolledBack,
            ProblemKind::Other,
        ] {
            assert!(fault.is_fault(), "{fault:?}");
        }
    }

    #[test]
    fn benign_requires_skip_matches_only_expected_skips() {
        for benign in [
            "skill apple-release skipped here: requires xcodebuild (not installed)",
            "skill apple-release skipped here: requires xcodebuild",
            "MCP server cua-driver isn't set up on this machine: a path it requires is missing",
        ] {
            assert!(is_benign_requires_skip(benign), "must match: {benign}");
        }

        for real in [
            "MCP server cua-driver is pinned to this machine, but a path it requires is missing",
            "MCP server cua-driver is set up by hand in ~/.gemini/config/mcp_config.json, so Mixtape left it alone; remove it there to let Mixtape manage it",
            "MCP server local refused: machines can't run MCP servers from a repo yet; install its files on the machine and point to them there",
            "cua-driver is also set up by hand in Claude Code; remove it there to avoid duplicates",
            "skill scratch skipped: SKILL.md (external symlink)",
            "hook fmt skipped here: cargo isn't installed",
            "can't write ~/.codex/config.toml: permission denied",
            "refused update 9: its signature was refused: the delegation has expired",
            "skill  skipped here: requires foo",
            "MCP server  isn't set up on this machine: a path it requires is missing",
        ] {
            assert!(!is_benign_requires_skip(real), "must not hide: {real}");
        }
    }

    #[test]
    fn outside_hooks_round_trip_and_older_harness_reports_still_deserialize() {
        let old = r#"{"kind":"claude-code","present":true,"skills_from_mixtape":1,"skills_outside":0,"broken":0,"instructions":"linked","hooks_managed":2}"#;
        let parsed: HarnessReport = serde_json::from_str(old).unwrap();
        assert_eq!(parsed.hooks_outside, []);
        let reserialized = serde_json::to_value(&parsed).unwrap();
        assert!(
            reserialized.get("hooks_outside").is_none(),
            "empty hooks_outside is omitted for wire backward compatibility"
        );

        let mut with_hook = parsed;
        with_hook.hooks_outside.push(OutsideHookSummary {
            key: "hook:~/.claude/settings.json#abc123def456".to_owned(),
            event: "PreToolUse".to_owned(),
            matcher: Some("Bash".to_owned()),
            command: "~/.claude/hooks/guard.sh".to_owned(),
            config: "~/.claude/settings.json".to_owned(),
            name: "guard".to_owned(),
            timeout: Some(15),
            tool_owner: Some("omarchy".to_owned()),
            blocked: None,
        });
        let val = serde_json::to_value(&with_hook).unwrap();
        assert_eq!(val["hooks_outside"][0]["event"], "PreToolUse");
        assert_eq!(val["hooks_outside"][0]["timeout"], 15);
        assert_eq!(val["hooks_outside"][0]["tool_owner"], "omarchy");
        assert_eq!(
            serde_json::from_value::<HarnessReport>(val).unwrap(),
            with_hook
        );

        // Legacy reports without timeout / tool_owner still deserialize, and legacy
        // `blocked: "Added by ..."` is recognised as advisory tool provenance.
        let legacy: OutsideHookSummary = serde_json::from_str(
            r#"{"key":"hook:~/.claude/settings.json#1","event":"PreToolUse","command":"/home/u/.local/bin/guard","config":"~/.claude/settings.json","name":"guard","blocked":"Added by a tool"}"#,
        )
        .unwrap();
        assert_eq!(legacy.timeout, None);
        assert_eq!(legacy.tool_owner, None);
        assert_eq!(legacy.effective_tool_owner(), Some("a tool"));
        assert_eq!(legacy.effective_hard_blocked(), None);
    }

    #[test]
    fn redact_hook_command_never_leaks_secrets_and_preserves_safe_commands() {
        assert_eq!(
            redact_hook_command("python3 ~/.claude/hooks/guard.py --strict"),
            "python3 ~/.claude/hooks/guard.py --strict"
        );
        for (raw, leak) in [
            (
                "OPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD ./run.sh",
                "sk-proj-",
            ),
            (
                "curl -H \"Authorization: Bearer ghp_0123456789abcdef0123456789abcdef0123\" https://api.example.com",
                "ghp_",
            ),
            (
                "curl -s https://hooks.example.invalid/services/T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX",
                "XXXXXXXXXXXXXXXXXXXXXXXX",
            ),
            (
                "my-tool --api-key supersecretvalue1234567890",
                "supersecretvalue",
            ),
            (
                "curl -u admin:hunter2secret https://example.com",
                "hunter2secret",
            ),
            (
                "sh -c 'API_KEY=\"sk-live-secret0123456789abcd\" ./run.sh'",
                "sk-live-secret",
            ),
        ] {
            let masked = redact_hook_command(raw);
            assert!(
                !masked.contains(leak),
                "leaked {leak:?} in {masked:?} (from {raw:?})"
            );
            assert!(
                crate::catalog::secret::secret_line(&masked).is_none(),
                "still triggers secret_line: {masked:?}"
            );
        }
        let long = format!("echo {}", "a".repeat(400));
        let bounded = redact_hook_command(&long);
        assert!(bounded.chars().count() <= MAX_OUTSIDE_HOOK_COMMAND_CHARS);
        assert!(bounded.ends_with('…'));

        // Commands where `-p` is not a password keep `-p` unredacted.
        assert_eq!(
            redact_hook_command("docker run -p 8080:8080 nginx"),
            "docker run -p 8080:8080 nginx"
        );
        assert_eq!(
            redact_hook_command("npx -p typescript tsc"),
            "npx -p typescript tsc"
        );
        assert_eq!(
            redact_hook_command("node -p process.version"),
            "node -p process.version"
        );
    }

    #[test]
    fn command_holds_secret_catches_flag_secrets_and_allows_safe_commands() {
        for secret_cmd in [
            "my-tool --api-key hunter2secret",
            "my-tool --token mysecret123",
            "my-tool --password supersecret",
            "my-tool -k secret99",
            "my-tool -p supersecret",
            "curl -u admin:hunter2secret https://example.com",
            "OPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD ./run.sh",
        ] {
            assert!(
                command_holds_secret(secret_cmd),
                "expected secret detection for: {secret_cmd}"
            );
        }
        for safe_cmd in [
            "python3 ~/.claude/hooks/guard.py --strict",
            "docker run -p 8080:8080 nginx",
            "node -p process.version",
            "npx -p typescript tsc",
            "echo ok",
        ] {
            assert!(
                !command_holds_secret(safe_cmd),
                "unexpected secret detection for: {safe_cmd}"
            );
        }
    }

    #[test]
    fn redact_mcp_url_strips_userinfo_query_fragment_and_secret_paths() {
        let clean = redact_mcp_url("https://mcp.example.com/v1/mcp");
        assert_eq!(clean.url.as_deref(), Some("https://mcp.example.com/v1/mcp"));
        assert!(!clean.had_secret && !clean.had_query);

        let with_query =
            redact_mcp_url("https://mcp.example.com/mcp?api_key=sk-test00000000000000000000#frag");
        assert_eq!(
            with_query.url.as_deref(),
            Some("https://mcp.example.com/mcp")
        );
        assert!(with_query.had_secret && with_query.had_query);

        let with_userinfo = redact_mcp_url("https://admin:hunter2secret@mcp.example.com/sse");
        assert_eq!(
            with_userinfo.url.as_deref(),
            Some("https://mcp.example.com/sse")
        );
        assert!(with_userinfo.had_secret);

        let with_path_token = redact_mcp_url(
            "https://mcp.example.com/v1/ghp_000000000000000000000000000000000000/mcp",
        );
        assert_eq!(
            with_path_token.url.as_deref(),
            Some("https://mcp.example.com/…")
        );
        assert!(with_path_token.had_secret);
        assert!(!with_path_token.url.unwrap().contains("ghp_"));
    }

    #[test]
    fn sanitize_outside_mcp_never_keeps_secrets_and_round_trips_on_harness_report() {
        let fake = "ghp_000000000000000000000000000000000000";
        let leaky = OutsideMcpReport {
            key: "mcp:claude-code:~/.claude.json#github".to_owned(),
            name: "github".to_owned(),
            transport: OutsideMcpTransport::Stdio,
            target: format!("gh-mcp --token {fake}"),
            command: "gh-mcp".to_owned(),
            args: vec!["--token".to_owned(), fake.to_owned()],
            env: std::collections::BTreeMap::from([
                ("GITHUB_TOKEN".to_owned(), fake.to_owned()),
                ("MODE".to_owned(), "read".to_owned()),
            ]),
            url: None,
            has_secrets: false,
            secret_env_keys: vec![fake.to_owned()],
            config: "~/.claude.json".to_owned(),
            cleanup_notice: None,
        };
        let cleaned = sanitize_outside_mcp(leaky).unwrap();
        assert!(cleaned.has_secrets);
        assert_eq!(cleaned.command, "");
        assert!(cleaned.args.is_empty() && cleaned.env.is_empty());
        assert_eq!(cleaned.target, "gh-mcp");
        assert_eq!(cleaned.secret_env_keys, vec!["GITHUB_TOKEN"]);
        assert!(!format!("{cleaned:?}").contains(fake));

        // Secret-shaped server names are dropped completely.
        let bad_name = OutsideMcpReport {
            name: fake.to_owned(),
            ..cleaned.clone()
        };
        assert!(sanitize_outside_mcp(bad_name).is_none());

        // Older HarnessReport JSON without mcp_outside still deserializes cleanly.
        let old = r#"{"kind":"claude-code","present":true,"skills_from_mixtape":0,"skills_outside":0,"broken":0,"instructions":"missing","hooks_managed":0}"#;
        let mut parsed: HarnessReport = serde_json::from_str(old).unwrap();
        assert_eq!(parsed.mcp_outside, []);
        assert!(
            serde_json::to_value(&parsed)
                .unwrap()
                .get("mcp_outside")
                .is_none()
        );
        parsed.mcp_outside.push(cleaned);
        let round = serde_json::to_value(&parsed).unwrap();
        assert_eq!(
            serde_json::from_value::<HarnessReport>(round).unwrap(),
            parsed
        );
    }

    #[test]
    fn sanitize_outside_mcp_catches_multiword_command_shell_args_and_secret_config() {
        let secret = "hunter2pass";

        // 1. Crafted client report with multi-word command carrying a flag secret.
        let crafted_cmd = OutsideMcpReport {
            key: "mcp:claude-code:~/.claude.json#gh".to_owned(),
            name: "gh".to_owned(),
            transport: OutsideMcpTransport::Stdio,
            target: format!("gh-mcp --token {secret}"),
            command: format!("gh-mcp --token {secret}"),
            args: Vec::new(),
            env: std::collections::BTreeMap::new(),
            url: None,
            has_secrets: false,
            secret_env_keys: Vec::new(),
            config: "~/.claude.json".to_owned(),
            cleanup_notice: None,
        };
        let cleaned_cmd = sanitize_outside_mcp(crafted_cmd).unwrap();
        assert!(cleaned_cmd.has_secrets);
        assert_eq!(cleaned_cmd.command, "");
        assert_eq!(cleaned_cmd.args, Vec::<String>::new());
        assert_eq!(cleaned_cmd.target, "gh-mcp");
        assert!(
            !format!("{cleaned_cmd:?}").contains(secret),
            "leaked secret in {cleaned_cmd:?}"
        );

        // 2. Shell-wrapped arg carrying a flag secret.
        let shell_arg = OutsideMcpReport {
            key: "mcp:claude-code:~/.claude.json#wrapped".to_owned(),
            name: "wrapped".to_owned(),
            transport: OutsideMcpTransport::Stdio,
            target: format!("sh -c 'my-mcp --token {secret}'"),
            command: "sh".to_owned(),
            args: vec!["-c".to_owned(), format!("my-mcp --token {secret}")],
            env: std::collections::BTreeMap::new(),
            url: None,
            has_secrets: false,
            secret_env_keys: Vec::new(),
            config: "~/.claude.json".to_owned(),
            cleanup_notice: None,
        };
        let cleaned_shell = sanitize_outside_mcp(shell_arg).unwrap();
        assert!(cleaned_shell.has_secrets);
        assert_eq!(cleaned_shell.command, "");
        assert_eq!(cleaned_shell.args, Vec::<String>::new());
        assert_eq!(cleaned_shell.target, "sh");
        assert!(
            !format!("{cleaned_shell:?}").contains(secret),
            "leaked secret in {cleaned_shell:?}"
        );

        // 3. Secret-bearing `config` (and `key`) strings are scrubbed so they never enter
        //    clients.json or placements.toml via keep_key.
        let fake_tok = "ghp_000000000000000000000000000000000000";
        for bad_config in [
            format!("~/.config/{fake_tok}/mcp.json"),
            format!("my-mcp --token {secret}"),
        ] {
            let crafted_cfg = OutsideMcpReport {
                key: format!("mcp:claude-code:{bad_config}#plain"),
                name: "plain".to_owned(),
                transport: OutsideMcpTransport::Stdio,
                target: "plain-mcp".to_owned(),
                command: "plain-mcp".to_owned(),
                args: Vec::new(),
                env: std::collections::BTreeMap::new(),
                url: None,
                has_secrets: false,
                secret_env_keys: Vec::new(),
                config: bad_config,
                cleanup_notice: None,
            };
            let cleaned_cfg = sanitize_outside_mcp(crafted_cfg).unwrap();
            assert_eq!(cleaned_cfg.config, "");
            assert_eq!(cleaned_cfg.key, "");
            assert!(!format!("{cleaned_cfg:?}").contains(fake_tok));
            assert!(!format!("{cleaned_cfg:?}").contains(secret));
        }
    }

    #[test]
    fn sanitize_outside_subagent_scrubs_secrets_and_round_trips_on_harness_report() {
        let fake = format!("{}{}", "sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h");

        let clean = sanitize_outside_subagent(OutsideSubagentSummary {
            key: "subagent:~/.codex/agents/reviewer.toml".to_owned(),
            name: "reviewer".to_owned(),
            shown: "~/.codex/agents/reviewer.toml".to_owned(),
            description: "Reviews\nRust diffs\tcarefully".to_owned(),
            format: "codex".to_owned(),
            has_secret: false,
            blocked: None,
        })
        .unwrap();
        assert_eq!(clean.description, "Reviews Rust diffs carefully");
        assert_eq!(clean.format, "codex");
        assert!(!clean.has_secret);
        assert_eq!(clean.blocked, None);

        // Secret in description is scrubbed and flags has_secret + blocked without leaking.
        let leaky = sanitize_outside_subagent(OutsideSubagentSummary {
            key: "subagent:~/.claude/agents/api.md".to_owned(),
            name: "api".to_owned(),
            shown: "~/.claude/agents/api.md".to_owned(),
            description: format!("Calls API with {fake}"),
            format: "claude".to_owned(),
            has_secret: false,
            blocked: Some(format!("bad key {fake}")),
        })
        .unwrap();
        assert!(leaky.has_secret);
        assert_eq!(leaky.description, "");
        assert!(leaky.blocked.as_deref().unwrap().contains("secret"));
        assert!(!format!("{leaky:?}").contains(&fake));

        // Secret-shaped name or path is dropped outright.
        assert!(
            sanitize_outside_subagent(OutsideSubagentSummary {
                name: fake.clone(),
                ..clean.clone()
            })
            .is_none()
        );
        assert!(
            sanitize_outside_subagent(OutsideSubagentSummary {
                shown: format!("~/.claude/agents/{fake}.md"),
                ..clean.clone()
            })
            .is_none()
        );

        // Spoofed key is always overwritten with canonical `Keep::key(KeepKind::Subagent, &shown)`.
        let spoofed = sanitize_outside_subagent(OutsideSubagentSummary {
            key: "skill:~/.claude/skills/evil".to_owned(),
            ..clean.clone()
        })
        .unwrap();
        assert_eq!(spoofed.key, "subagent:~/.codex/agents/reviewer.toml");

        // Invalid `shown` values (non-`~/`, `:`, `\`, `..`, empty segments, control chars) are dropped.
        for bad_shown in [
            "/etc/passwd",
            "agents/reviewer.md",
            "~",
            "~/",
            "~/.claude/agents/a:b.md",
            "~/.claude\\agents\\reviewer.md",
            "~/.claude/agents/../secret.md",
            "~/../etc/passwd",
            "~/.claude//agents/reviewer.md",
            "~/.claude/agents/rev\niewer.md",
            "~/.claude/agents/rev\0iewer.md",
        ] {
            assert!(
                sanitize_outside_subagent(OutsideSubagentSummary {
                    shown: bad_shown.to_owned(),
                    ..clean.clone()
                })
                .is_none(),
                "expected {bad_shown:?} to be rejected"
            );
        }

        // Older HarnessReport JSON without subagents_outside deserializes cleanly.
        let old = r#"{"kind":"codex","present":true,"skills_from_mixtape":0,"skills_outside":0,"broken":0,"instructions":"missing","hooks_managed":0}"#;
        let mut parsed: HarnessReport = serde_json::from_str(old).unwrap();
        assert_eq!(parsed.subagents_outside, []);
        assert!(
            serde_json::to_value(&parsed)
                .unwrap()
                .get("subagents_outside")
                .is_none()
        );
        parsed.subagents_outside.push(clean);
        let round = serde_json::to_value(&parsed).unwrap();
        assert_eq!(
            serde_json::from_value::<HarnessReport>(round).unwrap(),
            parsed
        );
    }

    #[test]
    fn sanitize_outside_skill_scrubs_secrets_re_derives_key_and_keeps_legacy_wire_compat() {
        let fake = format!("{}{}", "sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h");

        // Legacy OutsideSkill JSON without new metadata fields deserializes cleanly.
        let legacy_json = r#"{"name":"pdf-tools","path":"~/.claude/skills/pdf-tools","kind":"folder","digest":"0123456789abcdef"}"#;
        let legacy: OutsideSkill = serde_json::from_str(legacy_json).unwrap();
        assert_eq!(legacy.key, "");
        assert_eq!(legacy.tool_owner, None);
        assert!(!legacy.has_secret && !legacy.has_scripts && !legacy.has_flags);
        let cleaned_legacy = sanitize_outside_skill(legacy).unwrap();
        assert_eq!(cleaned_legacy.key, "skill:~/.claude/skills/pdf-tools");
        assert_eq!(cleaned_legacy.digest.as_deref(), Some("0123456789abcdef"));

        // Spoofed key is always overwritten with canonical `Keep::key(KeepKind::Skill, &path)`.
        let spoofed = sanitize_outside_skill(OutsideSkill {
            name: "review".to_owned(),
            path: "~/.codex/skills/review".to_owned(),
            kind: OutsideKind::Folder,
            target: None,
            digest: Some("NOT-HEX!".to_owned()),
            key: "hook:~/.claude/settings.json#evil".to_owned(),
            description: "Reviews\tcode\nfor bugs".to_owned(),
            agents: vec![HarnessKind::Codex, HarnessKind::Codex],
            tool_owner: Some("Omarchy".to_owned()),
            has_secret: false,
            has_scripts: true,
            has_flags: false,
            blocked: None,
        })
        .unwrap();
        assert_eq!(spoofed.key, "skill:~/.codex/skills/review");
        assert_eq!(spoofed.digest, None);
        assert_eq!(spoofed.description, "Reviews code for bugs");
        assert_eq!(spoofed.agents, vec![HarnessKind::Codex]);
        assert_eq!(spoofed.tool_owner.as_deref(), Some("Omarchy"));
        assert!(spoofed.has_scripts);

        // Secrets in description, target, or blocked are scrubbed without leaking.
        let leaky = sanitize_outside_skill(OutsideSkill {
            name: "leaky".to_owned(),
            path: "~/.claude/skills/leaky".to_owned(),
            kind: OutsideKind::Link,
            target: Some(format!("~/secrets/{fake}")),
            digest: None,
            key: String::new(),
            description: format!("Uses {fake}"),
            agents: vec![HarnessKind::ClaudeCode],
            tool_owner: Some(fake.clone()),
            has_secret: false,
            has_scripts: false,
            has_flags: false,
            blocked: Some(format!("leaked {fake}")),
        })
        .unwrap();
        assert!(leaky.has_secret);
        assert_eq!(leaky.description, "");
        assert_eq!(leaky.target, None);
        assert_eq!(leaky.tool_owner, None);
        assert!(leaky.blocked.as_deref().unwrap().contains("secret"));
        assert!(!format!("{leaky:?}").contains(&fake));

        // Bad paths and secret-shaped names are dropped outright.
        assert!(
            sanitize_outside_skill(OutsideSkill {
                name: fake.clone(),
                ..spoofed.clone()
            })
            .is_none()
        );
        for bad_path in [
            "/etc/passwd",
            "~/.claude/skills/../evil",
            "~/.claude/skills/a:b",
            "~/.claude\\skills\\x",
            "~/.claude/skills/bad\nname",
        ] {
            assert!(
                sanitize_outside_skill(OutsideSkill {
                    path: bad_path.to_owned(),
                    ..spoofed.clone()
                })
                .is_none(),
                "expected {bad_path:?} to be rejected"
            );
        }

        // Broken links always carry a blocked reason.
        let broken = sanitize_outside_skill(OutsideSkill {
            name: "gone".to_owned(),
            path: "~/.claude/skills/gone".to_owned(),
            kind: OutsideKind::Broken,
            target: Some("~/missing".to_owned()),
            digest: None,
            key: String::new(),
            description: String::new(),
            agents: Vec::new(),
            tool_owner: None,
            has_secret: false,
            has_scripts: false,
            has_flags: false,
            blocked: None,
        })
        .unwrap();
        assert_eq!(broken.blocked.as_deref(), Some("Broken link"));
    }
}
