//! The Distribution context. Phase 1 only observes: what each harness on a machine
//! currently sees, and whether that came from Mixtape.

use crate::catalog::SkillHome;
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
    pub hooks_managed: u32,
    /// Outside hooks found in this harness's own config (never managed Mixtape entries;
    /// secret-masked and bounded). Absent in reports from older clients.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub hooks_outside: Vec<OutsideHookSummary>,
    /// Subagent definitions linked from Mixtape's copies (Claude Code only so far). Absent
    /// in reports from older clients.
    #[serde(default)]
    pub agents_from_mixtape: u32,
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
/// what each machine has outside Mixtape (decision 0027).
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
}
