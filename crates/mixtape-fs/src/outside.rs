//! What sits in this login's agent folders outside Mixtape, and whether Mixtape can bring it in
//! (decision 0027, `documents/skills.md` "Bringing things in").
//!
//! [`scan`] looks at every harness's skill, slash command and subagent folders, the skills
//! that come with an agent or one of its plugins, the hooks the harness scan found and
//! Claude Code's per-repo memory,
//! and says for each item what it is. The rules are pure functions of paths and text
//! ([`place_of`], [`hook_owner`]) so they are tested without a disk. [`hook_manifest`],
//! [`hook_script`] and [`notes_index`] give the files an import writes.
//!
//! Only the login's home is ever a source: a link into a tool's install (`/usr/...`, a
//! tool's own dot-folder, a package store) is listed as "installed by a tool" and never
//! copied, and agents' own built-in and plugin skills are only listed.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt::Write as _;
use std::fs;
use std::path::{Component, Path, PathBuf};

use mixtape_core::catalog::hook_command::PathAt;
use mixtape_core::catalog::{
    Catalog, DefKind, HookEvent, HookManifest, Keep, KeepKind, Placements, SkillHome,
};
use mixtape_core::distribution::{FoundHook, HarnessView};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_harness::commands::{Format, format_of, to_store};
use serde_json::Value;
use sha2::{Digest, Sha256};

use crate::library;
use crate::paths::Sources;
use crate::read_cache::ReadCache;

/// Folders outside the home that tools install into.
pub const TOOL_ROOTS: [&str; 8] = [
    "/usr",
    "/opt",
    "/nix",
    "/snap",
    "/var/lib/flatpak",
    "/Applications",
    "/Library",
    "/System",
];

/// The file in a project's store memory folder that records where its notes came from.
pub const NOTES_INDEX: &str = "index.md";

/// The biggest JSON file read to list Claude Code's plugins.
const MAX_JSON_BYTES: u64 = 1024 * 1024;
/// The biggest note compared with the store's copy.
const MAX_NOTE_BYTES: u64 = 1024 * 1024;
/// Entries listed from any one folder.
const MAX_ENTRIES: usize = 500;

/// Where tools live, for telling a tool's folder from the owner's.
#[derive(Clone, Debug)]
pub struct Rules {
    pub tool_roots: Vec<PathBuf>,
}

impl Default for Rules {
    fn default() -> Self {
        Self {
            tool_roots: TOOL_ROOTS.iter().map(PathBuf::from).collect(),
        }
    }
}

// ---------------------------------------------------------------- where a path is

/// Who a folder belongs to.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Place {
    /// The owner's own files in their home: Mixtape may copy from here.
    Owner,
    /// A folder a tool installed or keeps, named when that's recognisable.
    Tool(Option<String>),
    /// Inside a Claude Code plugin.
    ClaudePlugin,
    /// Codex's own system skills.
    CodexSystem,
}

/// Top-level folders in the home that belong to agents (from the layouts), and the
/// agents' folders under `.config`. Hosts (T3 Code, Herdr) are tools here.
fn agent_folders() -> (BTreeSet<&'static str>, BTreeSet<&'static str>) {
    let mut top = BTreeSet::new();
    let mut config = BTreeSet::new();
    for l in mixtape_harness::layouts() {
        if l.kind.is_host() {
            continue;
        }
        let paths = l
            .skill_dirs
            .iter()
            .chain(l.command_dirs)
            .chain(l.agent_dirs)
            .chain(l.instruction_files)
            .chain(l.hook_config.iter())
            .chain(std::iter::once(&l.marker));
        for p in paths {
            let mut parts = p.split('/');
            match (parts.next(), parts.next()) {
                (Some(".config"), Some(sub)) => {
                    config.insert(sub);
                }
                (Some(".config" | ".local") | None, _) => {}
                (Some(first), _) => {
                    top.insert(first);
                }
            }
        }
    }
    (top, config)
}

/// A tool's name from the folders after a tool root: the first that isn't a generic
/// one (`share`, `lib`, ...), without a Nix store hash.
fn tool_named(rest: &Path) -> Option<String> {
    const GENERIC: [&str; 9] = [
        "share", "lib", "lib64", "libexec", "local", "bin", "etc", "store", "opt",
    ];
    rest.components()
        .filter_map(|c| match c {
            Component::Normal(s) => s.to_str(),
            _ => None,
        })
        .find(|s| !GENERIC.contains(s))
        .map(|s| {
            // /nix/store/<32 chars>-name
            match s.split_once('-') {
                Some((hash, name)) if hash.len() == 32 && !name.is_empty() => name.to_owned(),
                _ => s.trim_start_matches('.').to_owned(),
            }
        })
}

/// Who `path` (absolute; resolve links first) belongs to.
#[must_use]
pub fn place_of(home: &Path, rules: &Rules, path: &Path) -> Place {
    let Ok(rel) = path.strip_prefix(home) else {
        let name = rules
            .tool_roots
            .iter()
            .find_map(|root| path.strip_prefix(root).ok())
            .and_then(tool_named);
        return Place::Tool(name);
    };
    let parts: Vec<&str> = rel
        .components()
        .filter_map(|c| match c {
            Component::Normal(s) => s.to_str(),
            _ => None,
        })
        .collect();
    let part = |i: usize| parts.get(i).copied();
    let named = |i: usize| part(i).map(|s| s.trim_start_matches('.').to_owned());
    if parts
        .iter()
        .any(|p| matches!(*p, "node_modules" | ".pnpm-store"))
    {
        return Place::Tool(None);
    }
    match (part(0), part(1), part(2)) {
        (Some(".claude"), Some("plugins"), _) => Place::ClaudePlugin,
        (Some(".codex"), Some("skills"), Some(".system")) => Place::CodexSystem,
        (Some(".local"), Some("bin"), ..) => Place::Owner,
        (Some(".local"), Some("share"), _) | (Some("Library"), Some("Application Support"), _) => {
            Place::Tool(named(2))
        }
        (Some(".local"), ..) => Place::Tool(None),
        (Some(".cache" | "Library"), ..) => Place::Tool(named(1)),
        (Some(".config"), sub, _) => {
            let (_, config) = agent_folders();
            if sub.is_some_and(|s| config.contains(s)) {
                Place::Owner
            } else {
                Place::Tool(named(1))
            }
        }
        (Some("go"), Some("pkg"), _) => Place::Tool(Some("go".to_owned())),
        (Some(first), ..) if first.starts_with('.') => {
            let (top, _) = agent_folders();
            if top.contains(first) {
                Place::Owner
            } else {
                Place::Tool(named(0))
            }
        }
        _ => Place::Owner,
    }
}

// ---------------------------------------------------------------- skills

/// What an outside skill entry is.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Origin {
    /// A real folder in an agent's skills folder.
    OwnFolder,
    /// A link to a folder elsewhere in the home, not in Mixtape.
    Linked { target: String },
    /// A link into a tool's install. Never imported.
    Tool {
        tool: Option<String>,
        target: String,
    },
    /// A link whose target is gone. mxtp offers to remove it; the hub only reports it.
    Broken { target: String },
}

impl Origin {
    /// Whether Mixtape may copy it into the store.
    #[must_use]
    pub const fn importable(&self) -> bool {
        matches!(self, Self::OwnFolder | Self::Linked { .. })
    }
}

/// A Mixtape skill with the same name.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Clash {
    pub home: SkillHome,
    /// The folders hold exactly the same files (`library::Tree::exact_digest`).
    pub same: bool,
}

/// One skill folder outside Mixtape, however many agent folders show it.
#[derive(Clone, Debug)]
pub struct OutsideSkill {
    /// `skill:<first entry>`, the id in requests and in `[keep]`.
    pub key: String,
    pub name: String,
    /// The agent-folder entries that show it, as `~/...` paths.
    pub entries: Vec<String>,
    /// Agents set up here that read one of those entries.
    pub kinds: Vec<HarnessKind>,
    pub origin: Origin,
    /// The real folder (links resolved), when there is one and it belongs to the owner.
    /// Always `None` for `Origin::Tool` and `Origin::Broken` so automatic imports never read
    /// tool installs.
    pub real: Option<PathBuf>,
    /// The resolved real folder for an `Origin::Tool` skill, populated only for explicit
    /// owner opt-in ("Copy into Mixtape" / `--allow-tool`).
    pub tool_real: Option<PathBuf>,
    /// The real folder as `~/...`.
    pub shown_real: String,
    /// A registered project the real folder sits in.
    pub project: Option<Slug>,
    pub has_skill_md: bool,
    /// What a copy would leave out (links, a `.git`, special files), relative to the
    /// folder. mxtp never replaces such an original, so the owner removes it by hand.
    pub left_out: Vec<String>,
    pub clash: Option<Clash>,
    /// The owner chose to leave it outside.
    pub kept: bool,
}

impl OutsideSkill {
    /// Whether the owner can act on it: bring it in, or compare it with Mixtape's other copy.
    /// The one definition behind every "outside Mixtape" count (decision 0046), on the hub
    /// and in Local Mixtape; the rest (tools' and broken links, exact copies Mixtape already
    /// has) is listed with the built-in skills.
    #[must_use]
    pub fn actionable(&self) -> bool {
        !self.kept && self.blocked().is_none() && self.clash.as_ref().is_none_or(|c| !c.same)
    }

    /// Whether this entry is installed by an external tool (never imported automatically,
    /// never an error).
    #[must_use]
    pub const fn is_tool(&self) -> bool {
        matches!(self.origin, Origin::Tool { .. })
    }

    /// Formatted external tool name (`"Omarchy"`, `"Homebrew"`, `"a tool"`, ...) when this
    /// skill came from a tool install, or `None` for owner/broken skills.
    #[must_use]
    pub fn tool_name(&self) -> Option<String> {
        match &self.origin {
            Origin::Tool { tool: Some(t), .. } => {
                let formatted = format_tool_name(t);
                if formatted.is_empty() {
                    Some("a tool".to_owned())
                } else {
                    Some(formatted)
                }
            }
            Origin::Tool { tool: None, .. } => Some("a tool".to_owned()),
            _ => None,
        }
    }

    /// Calm provenance label for a tool-installed skill (`"Installed by Omarchy"`,
    /// `"Installed by Homebrew"`, `"Installed by <tool>"`, or `"Installed by a tool"`).
    #[must_use]
    pub fn tool_label(&self) -> Option<String> {
        self.tool_name().map(|t| format!("Installed by {t}"))
    }

    /// Hard reason this skill cannot be brought in even with explicit owner opt-in (broken
    /// link, invalid slug, or missing `SKILL.md`). Tool ownership is advisory and excluded
    /// here so explicit owner opt-in ("Copy into Mixtape" / `--allow-tool`) can copy it.
    #[must_use]
    pub fn hard_blocked(&self) -> Option<String> {
        if matches!(self.origin, Origin::Broken { .. }) {
            return Some("Broken link".to_owned());
        }
        if Slug::new(self.name.as_str()).is_err() {
            return Some("Its name isn't lowercase-with-hyphens; rename it first".to_owned());
        }
        if !self.has_skill_md {
            return Some("No SKILL.md".to_owned());
        }
        None
    }

    /// Whether explicit owner opt-in ("Copy into Mixtape" / `--allow-tool`) can copy this
    /// tool-managed skill into Mixtape.
    #[must_use]
    pub fn can_copy_tool(&self) -> bool {
        self.is_tool()
            && !self.kept
            && self.tool_real.is_some()
            && self.hard_blocked().is_none()
            && self.clash.is_none()
    }

    /// Why it can't be brought in automatically, or None when it can. Conservative for
    /// automatic background return and bulk import: tool-owned skills wait for explicit opt-in.
    #[must_use]
    pub fn blocked(&self) -> Option<String> {
        if !self.origin.importable() {
            return Some(match &self.origin {
                Origin::Broken { .. } => "Broken link".to_owned(),
                Origin::Tool { tool: Some(t), .. } => format!("Installed by {t}"),
                _ => "Installed by a tool".to_owned(),
            });
        }
        self.hard_blocked()
    }
}

/// Zero-secret summary extracted from an already-read skill folder [`library::Tree`].
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct SkillInspection {
    /// One-line description from `SKILL.md` frontmatter (empty when missing or secret-bearing).
    pub description: String,
    /// True when any UTF-8 file in the tree holds a secret-shaped line.
    pub has_secret: bool,
    /// Human-readable secret refusal reason (naming path and line only, never the secret).
    pub secret_detail: Option<String>,
    /// True when any file in the tree is executable (`0755`) or matches a script path.
    pub has_scripts: bool,
    /// True when the content scanner flagged any UTF-8 file in the tree.
    pub has_flags: bool,
    /// First content-scanner finding summary, if any.
    pub flag_summary: Option<String>,
    /// First auto-starting file name (`hooks.json`, etc.) found in the tree, if any.
    pub starts_by_itself: Option<String>,
}

/// Extracts frontmatter `description:` from `SKILL.md` text without allocating a full YAML parser.
fn skill_frontmatter_description(text: &str) -> String {
    let Some(rest) = text
        .strip_prefix("---\n")
        .or_else(|| text.strip_prefix("---\r\n"))
    else {
        return String::new();
    };
    for line in rest.lines() {
        let trimmed = line.trim();
        if trimmed == "---" {
            break;
        }
        if let Some(val) = line.strip_prefix("description:") {
            return val
                .trim()
                .trim_matches('"')
                .trim_matches('\'')
                .trim()
                .to_owned();
        }
    }
    String::new()
}

/// Inspects an already-read skill [`library::Tree`] for secrets, content-scanner flags,
/// executable/script files, auto-starting files, and frontmatter description.
#[must_use]
pub fn inspect_skill_tree(tree: &library::Tree) -> SkillInspection {
    use mixtape_core::catalog::secret::secret_line;
    use mixtape_core::distribution::is_script_path;
    use mixtape_core::scan::{self, Format};

    let mut out = SkillInspection::default();
    for file in &tree.files {
        let rel = file.rel.to_string_lossy();
        if file.executable || is_script_path(&rel) {
            out.has_scripts = true;
        }
        let parts: Vec<&str> = rel.split('/').collect();
        if out.starts_by_itself.is_none() && mixtape_harness::skills::starts_by_itself(&parts) {
            out.starts_by_itself = Some(rel.clone().into_owned());
        }
        let Ok(text) = std::str::from_utf8(&file.bytes) else {
            continue;
        };
        if let Some(line) = secret_line(text) {
            out.has_secret = true;
            if out.secret_detail.is_none() {
                out.secret_detail = Some(format!(
                    "{rel} looks like it holds a secret (line {line}); secrets never go in git"
                ));
            }
        }
        if out.flag_summary.is_none()
            && let Some(flag) = scan::scan(text, Format::of(&rel)).first()
        {
            out.has_flags = true;
            out.flag_summary = Some(format!("{rel} line {}: {}", flag.line, flag.label));
        }
        if rel == "SKILL.md" && out.description.is_empty() {
            out.description = skill_frontmatter_description(text);
        }
    }
    if out.has_secret
        || (!out.description.is_empty()
            && (mixtape_core::catalog::secret::looks_secret(&out.description)
                || secret_line(&out.description).is_some()))
    {
        if !out.has_secret {
            out.has_secret = true;
            out.secret_detail = Some(
                "SKILL.md description looks like it holds a secret; secrets never go in git"
                    .to_owned(),
            );
        }
        out.description.clear();
    }
    out
}

/// Safely reads an [`OutsideSkill`]'s folder into a bounded [`library::Tree`].
///
/// For owner skills, verifies the folder sits inside `home` and (for `Origin::OwnFolder`)
/// enforces symlink-free ancestor components via [`crate::safe_path::check_no_symlinks_along`].
/// For `Origin::Tool`, refuses unless `allow_tool` is `true` and reads from `item.tool_real`.
/// Nested symlinks inside the folder are never followed (`library::read_tree`).
///
/// # Errors
/// Why the folder cannot be read safely.
pub fn read_skill_tree_safe(
    home: &Path,
    item: &OutsideSkill,
    allow_tool: bool,
) -> Result<library::Tree, String> {
    if item.is_tool() {
        if !allow_tool {
            let label = item
                .tool_label()
                .unwrap_or_else(|| "Installed by a tool".to_owned());
            return Err(format!(
                "{label}; pass --allow-tool or choose Copy into Mixtape to copy it"
            ));
        }
        let dir = item
            .tool_real
            .as_ref()
            .ok_or_else(|| "That skill folder is no longer available.".to_owned())?;
        if !library::is_real_dir(dir) {
            return Err(format!(
                "{} is no longer a regular skill folder.",
                item.name
            ));
        }
        return library::read_tree(dir).map_err(|e| format!("{} can't be copied: {e}.", item.name));
    }
    let real = item
        .real
        .as_ref()
        .ok_or_else(|| "That skill folder is no longer available.".to_owned())?;
    let canon_home = fs::canonicalize(home).unwrap_or_else(|_| home.to_path_buf());
    if !real.starts_with(&canon_home) {
        return Err("Mixtape copies skills only from your home folder.".to_owned());
    }
    if matches!(item.origin, Origin::OwnFolder) {
        if !crate::safe_path::check_no_symlinks_along(&canon_home, real, true)
            .map_err(|e| format!("{} can't be read safely: {e}.", item.shown_real))?
        {
            return Err(format!("{} is no longer available.", item.shown_real));
        }
        // Also verify the uncanonicalized discovery path(s) in `item.entries`, since
        // `item.real` was produced by `fs::canonicalize` and already resolved symlinks.
        for entry in &item.entries {
            let entry_abs = if let Some(rel) = entry.strip_prefix("~/") {
                canon_home.join(rel)
            } else {
                let raw = Path::new(entry);
                if raw.starts_with(&canon_home) {
                    raw.to_path_buf()
                } else if let Ok(rel) = raw.strip_prefix(home) {
                    canon_home.join(rel)
                } else {
                    continue;
                }
            };
            if !crate::safe_path::check_no_symlinks_along(&canon_home, &entry_abs, true)
                .map_err(|e| format!("{entry} can't be read safely: {e}."))?
            {
                return Err(format!("{entry} is no longer available."));
            }
        }
    }
    library::read_tree(real).map_err(|e| format!("{} can't be copied: {e}.", item.shown_real))
}

/// Deterministic display formatting for external tool names shown on provenance badges.
#[must_use]
pub fn format_tool_name(raw: &str) -> String {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    match trimmed.to_ascii_lowercase().as_str() {
        "omarchy" => "Omarchy".to_owned(),
        "homebrew" | "brew" => "Homebrew".to_owned(),
        "nix" => "Nix".to_owned(),
        "mixtape" => "Mixtape".to_owned(),
        "codex" => "Codex".to_owned(),
        "claude" => "Claude".to_owned(),
        "cua" => "Cua".to_owned(),
        _ => {
            if trimmed.bytes().all(|b| b.is_ascii_alphabetic()) {
                let mut chars = trimmed.chars();
                let Some(first) = chars.next() else {
                    return String::new();
                };
                let mut out = String::with_capacity(trimmed.len());
                out.push(first.to_ascii_uppercase());
                for ch in chars {
                    out.push(ch.to_ascii_lowercase());
                }
                out
            } else {
                trimmed.to_owned()
            }
        }
    }
}

/// A skill that came with an agent or a plugin. Listed, never moved or imported.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct BuiltIn {
    pub agent: HarnessKind,
    /// As the agent names it: `<plugin>:<folder>` for a Claude Code plugin.
    pub name: String,
    /// Plugin name when this skill came from an installed agent plugin.
    pub plugin: Option<String>,
    pub source: String,
    pub path: String,
}

impl BuiltIn {
    /// Calm provenance label for UI badges (`"Installed by Codex"`, `"Plugin: <name>"`, etc.).
    #[must_use]
    pub fn provenance_label(&self) -> String {
        if let Some(plugin) = &self.plugin {
            return format!("Plugin: {plugin}");
        }
        if self.agent == HarnessKind::ClaudeCode
            && self.source.to_ascii_lowercase().contains("plugin")
        {
            return "Claude Code plugin".to_owned();
        }
        format!("Installed by {}", self.agent.display_name())
    }
}

// ---------------------------------------------------------------- projects (Tidy up)

/// A real skill folder in a project's `.claude/skills`, which only Claude-style agents read.
#[derive(Clone, Debug)]
pub struct ClaudeOnly {
    pub project: Slug,
    pub name: String,
    /// `.agents/skills/<name>` exists already, so it can't simply move there.
    pub taken: bool,
}

/// A project skill whose name is also a Global skill.
#[derive(Clone, Debug)]
pub struct Duplicate {
    pub project: Slug,
    pub name: Slug,
    pub global: SkillHome,
    pub same: bool,
}

/// A project skill switched off for agents set up here.
#[derive(Clone, Debug)]
pub struct SwitchedOff {
    pub project: Slug,
    pub name: Slug,
    pub agents: Vec<HarnessKind>,
}

// ---------------------------------------------------------------- commands and subagents

/// A command or subagent with the same name in the store.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DefClash {
    /// What a bring-in would write is the store file byte for byte, or the file is what
    /// Mixtape renders from the store for its agent: nothing to copy, and mxtp makes it
    /// the link with the next update.
    pub same: bool,
}

/// One slash command or subagent file outside Mixtape, however many agent folders show it.
#[derive(Clone, Debug)]
pub struct OutsideDef {
    pub kind: DefKind,
    /// `command:<first entry>` or `agent:<first entry>`, the id in requests and `[keep]`.
    pub key: String,
    /// The file's stem, which Mixtape names it by.
    pub name: String,
    /// The agent-folder entries that show it, as `~/...` paths.
    pub entries: Vec<String>,
    /// Agents set up here that read one of those entries.
    pub kinds: Vec<HarnessKind>,
    /// `OwnFolder` here is a real file in the agent's folder.
    pub origin: Origin,
    /// The format of the folder it was found in.
    pub format: Format,
    /// The real file (links resolved), when there is one.
    pub real: Option<PathBuf>,
    pub shown_real: String,
    /// What Bring into Mixtape writes to `<knowledge>/<commands|agents>/<name>.md`, or why
    /// it can't be brought in.
    pub store_text: Result<String, String>,
    pub clash: Option<DefClash>,
    pub kept: bool,
}

impl OutsideDef {
    /// Why it can't be brought in as it is, or None when it can.
    #[must_use]
    pub fn blocked(&self) -> Option<String> {
        if !self.origin.importable() {
            return Some(match &self.origin {
                Origin::Broken { .. } => "Broken link".to_owned(),
                Origin::Tool { tool: Some(t), .. } => format!("Installed by {t}"),
                _ => "Installed by a tool".to_owned(),
            });
        }
        if Slug::new(self.name.as_str()).is_err() {
            return Some("Its name isn't lowercase-with-hyphens; rename it first".to_owned());
        }
        self.store_text.as_ref().err().map(|why| {
            let mut s = why.clone();
            if let Some(first) = s.get_mut(..1) {
                first.make_ascii_uppercase();
            }
            s
        })
    }
}

// ---------------------------------------------------------------- hooks

/// Who put a hook in a harness's config.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum HookOwner {
    /// Mixtape's own entry, `# mixtape:<name>`.
    Mixtape(String),
    /// A tool's integration, such as Herdr's.
    Tool(String),
    /// The owner, by hand.
    Owner,
}

/// One hook in a harness's config that isn't Mixtape's.
#[derive(Clone, Debug)]
pub struct OutsideHook {
    /// `hook:<config>#<fingerprint>`; the command never appears in it.
    pub key: String,
    pub kind: HarnessKind,
    pub config: String,
    /// The harness's own event name.
    pub event: String,
    pub matcher: Option<String>,
    /// The command as the harness has it. Mask before showing.
    pub command: String,
    pub timeout: Option<u64>,
    pub owner: HookOwner,
    pub mixtape_event: Option<HookEvent>,
    /// A free folder name for it under `hooks/`.
    pub name: String,
    pub kept: bool,
    /// What its folder in Mixtape gets: the script it runs, copied, and whether it can run
    /// on this machine only (decision "A hook brought into Mixtape carries its script").
    pub carry: crate::hook_carry::Carry,
}

impl OutsideHook {
    /// Advisory external-tool provenance (e.g. `"omarchy"`, `"Herdr"`, `"a tool"`) when this
    /// hook appears to have been installed by a tool rather than authored directly by the owner.
    #[must_use]
    pub fn tool_owner(&self) -> Option<&str> {
        match &self.owner {
            HookOwner::Tool(t) => Some(t.as_str()),
            _ => None,
        }
    }

    /// Hard reason this hook cannot be imported even with explicit owner opt-in (project-scoped
    /// hook, unsupported event or harness, or a secret in its command). Tool ownership is
    /// advisory and is excluded here so explicit owner actions can override it.
    #[must_use]
    pub fn hard_blocked(&self) -> Option<String> {
        if let Some(project) = self.project() {
            return Some(format!(
                "Belongs to project {project}; project hooks stay in their repo"
            ));
        }
        let Some(event) = self.mixtape_event else {
            return Some(format!("Mixtape has no {} event", self.event));
        };
        if mixtape_core::catalog::secret::mask_secrets(&self.command) != self.command
            || mixtape_core::distribution::command_holds_secret(&self.command)
        {
            return Some(
                "Holds what looks like a secret; secrets never go in git. Move it to an environment variable first"
                    .to_owned(),
            );
        }
        match self.kind {
            HarnessKind::ClaudeCode
            | HarnessKind::Codex
            | HarnessKind::Gemini
            | HarnessKind::Grok
            | HarnessKind::Copilot => None,
            HarnessKind::Antigravity => {
                if mixtape_harness::hooks::antigravity_event(event).is_some() {
                    None
                } else {
                    Some(format!(
                        "Mixtape doesn't write {} hooks for Antigravity yet",
                        self.event
                    ))
                }
            }
            other => Some(format!(
                "Mixtape doesn't write {}'s hooks yet",
                other.display_name()
            )),
        }
    }

    /// Whether explicit owner actions (Hub UI **Import**, `mxtp hooks import --allow-tool`,
    /// `mxtp hooks propose --allow-tool`) may import this hook, including tool-owned hooks.
    #[must_use]
    pub fn can_import_with_override(&self) -> bool {
        !self.kept && !matches!(self.owner, HookOwner::Mixtape(_)) && self.hard_blocked().is_none()
    }

    /// Why it can't be brought in automatically, or None when it can. Conservative for
    /// automatic background return and bulk import: tool-owned hooks wait for explicit opt-in.
    #[must_use]
    pub fn blocked(&self) -> Option<String> {
        if let HookOwner::Tool(t) = &self.owner {
            return Some(format!("Added by {t}"));
        }
        self.hard_blocked()
    }

    /// The registered project slug this hook came from when discovered in a project repo's
    /// config (`"<project>:<rel>"`), or `None` for global home configs.
    #[must_use]
    pub fn project(&self) -> Option<&str> {
        project_of_config(&self.config)
    }

    /// Post-import manual cleanup hint when Mixtape doesn't remove the original entry
    /// automatically on sync (non-destructive, like `mcp-duplicate`): Grok Build and
    /// Copilot CLI keep Mixtape's hooks in `mixtape.json` beside the owner's files, and
    /// `~/.claude/settings.local.json` or project hook files are never rewritten for global
    /// hooks. Returns `None` when `mxtp run` removes the original automatically via
    /// `replaces`.
    #[must_use]
    pub fn cleanup_notice(&self) -> Option<String> {
        cleanup_notice_for(self.kind, &self.config)
    }
}

/// The registered project slug encoded in a project-scoped hook config path (`"<project>:<rel>"`),
/// or `None` for global home configs.
#[must_use]
pub fn project_of_config(config: &str) -> Option<&str> {
    let (project, rel) = config.split_once(':')?;
    (rel.starts_with('.') && Slug::new(project).is_ok()).then_some(project)
}

/// Post-import manual cleanup guidance for a hook config when `mxtp` won't remove the original
/// entry automatically via `replaces`.
#[must_use]
pub fn cleanup_notice_for(kind: HarnessKind, config: &str) -> Option<String> {
    let is_json_file = Path::new(config)
        .extension()
        .is_some_and(|ext| ext.eq_ignore_ascii_case("json"));
    match kind {
        HarnessKind::Grok => Some(if is_json_file {
            format!("Remove {config} after syncing so it doesn't run twice")
        } else {
            "Remove the original file in ~/.grok/hooks/ after syncing so it doesn't run twice"
                .to_owned()
        }),
        HarnessKind::Copilot => Some(if is_json_file {
            format!("Remove {config} after syncing so it doesn't run twice")
        } else {
            "Remove the original file in ~/.copilot/hooks/ after syncing so it doesn't run twice"
                .to_owned()
        }),
        HarnessKind::ClaudeCode if config != "~/.claude/settings.json" => Some(format!(
            "Remove the original entry in {config} after syncing so it doesn't run twice"
        )),
        HarnessKind::Codex if config != "~/.codex/hooks.json" => Some(format!(
            "Remove the original entry in {config} after syncing so it doesn't run twice"
        )),
        _ if project_of_config(config).is_some() => Some(format!(
            "Remove the original entry in {config} after syncing so it doesn't run twice"
        )),
        _ => None,
    }
}

// ---------------------------------------------------------------- memory

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum NoteState {
    /// Not in the store yet.
    New,
    /// The store has it byte for byte.
    Same,
    /// The store has a note of that name with other text.
    Differs,
}

#[derive(Clone, Debug)]
pub struct Note {
    /// `memory:<folder>/<file>`.
    pub key: String,
    pub file: String,
    pub state: NoteState,
    pub kept: bool,
}

/// Claude Code's own notes on one registered project.
#[derive(Clone, Debug)]
pub struct ProjectNotes {
    pub project: Slug,
    /// Its folder, absolute, and as `~/...`.
    pub folder: PathBuf,
    pub shown: String,
    pub notes: Vec<Note>,
    pub problem: Option<String>,
}

/// One note inside a Claude Code memory folder for a repo Mixtape doesn't know as a project.
#[derive(Clone, Debug)]
pub struct StrayNote {
    /// Canonical keep key (`memory:<shown>`).
    pub key: String,
    /// Original file name (`MEMORY.md`, `deploy_tips.md`, ...).
    pub file: String,
    /// Home-relative display path (`~/.claude/projects/<key>/memory/<file>`).
    pub shown: String,
    /// Deterministic Global memory slug (`memory/<slug>.md`).
    pub slug: Slug,
    pub state: NoteState,
    pub kept: bool,
    pub has_secret: bool,
    pub blocked: Option<String>,
}

/// A Claude Code memory folder for a repo Mixtape doesn't know as a project.
#[derive(Clone, Debug)]
pub struct StrayNotes {
    /// The folder's own name under `~/.claude/projects`.
    pub key: String,
    /// Absolute path to `~/.claude/projects/<key>/memory`.
    pub folder: PathBuf,
    /// Home-relative path (`~/.claude/projects/<key>/memory`).
    pub shown: String,
    /// Individual notes inside this folder.
    pub items: Vec<StrayNote>,
    /// Count of non-kept notes (kept for callers displaying a quick total).
    pub notes: usize,
}

/// A Global hook in Mixtape whose one-line `run.sh` names something outside its folder: a
/// script (brought in before hooks carried their scripts) or other local paths, which other
/// machines may lack.
#[derive(Clone, Debug)]
pub struct WrappedHook {
    pub name: Slug,
    /// The first thing outside its folder it names, as shown (`~/.claude/hooks/x.py`):
    /// its script when it runs one.
    pub script: String,
    /// What bringing the script in would write; `carry.file` is None when it can't be
    /// brought in from this machine, and `carry.machine_only` says why.
    pub carry: crate::hook_carry::Carry,
    /// Its `machines` limit, if it has one.
    pub machines: Option<Vec<String>>,
}

/// Everything outside Mixtape on this machine, as of one look.
#[derive(Clone, Debug, Default)]
pub struct Outside {
    pub skills: Vec<OutsideSkill>,
    /// Slash commands and subagents.
    pub defs: Vec<OutsideDef>,
    pub built_in: Vec<BuiltIn>,
    pub hooks: Vec<OutsideHook>,
    /// Hooks in Mixtape that still call a script outside it.
    pub wrapped: Vec<WrappedHook>,
    pub memory: Vec<ProjectNotes>,
    pub stray_memory: Vec<StrayNotes>,
    pub claude_only: Vec<ClaudeOnly>,
    pub duplicates: Vec<Duplicate>,
    pub switched_off: Vec<SwitchedOff>,
}

impl Outside {
    /// Items the owner chose to leave outside.
    #[must_use]
    pub fn kept(&self) -> usize {
        self.skills.iter().filter(|s| s.kept).count()
            + self.defs.iter().filter(|d| d.kept).count()
            + self.hooks.iter().filter(|h| h.kept).count()
            + self
                .memory
                .iter()
                .flat_map(|p| &p.notes)
                .filter(|n| n.kept)
                .count()
            + self
                .stray_memory
                .iter()
                .flat_map(|s| &s.items)
                .filter(|n| n.kept)
                .count()
    }
}

// ---------------------------------------------------------------- the scan

struct Ctx<'a> {
    sources: &'a Sources,
    rules: &'a Rules,
    /// The hub's page memo of folder fingerprints, when this scan is for its pages.
    cache: Option<&'a ReadCache>,
    /// The home with links resolved, which resolved targets are compared with.
    home: PathBuf,
    keep: Keep,
}

impl Ctx<'_> {
    fn shown(&self, path: &Path) -> String {
        match path.strip_prefix(&self.home) {
            Ok(rest) if rest.as_os_str().is_empty() => "~".to_owned(),
            Ok(rest) => format!("~/{}", rest.display()),
            Err(_) => self.sources.display(path),
        }
    }

    fn kept(&self, kind: KeepKind, shown: &str) -> bool {
        self.keep.keeps(kind, shown)
    }
}

/// Where a store skill lives on the hub.
#[must_use]
pub fn skill_folder(sources: &Sources, home: &SkillHome, name: &str) -> Option<PathBuf> {
    match home {
        SkillHome::Private => Some(sources.knowledge.join("skills").join(name)),
        SkillHome::Public => sources.public_skills.as_ref().map(|p| p.join(name)),
        SkillHome::Project(p) => sources
            .projects
            .iter()
            .find(|x| &x.name == p)
            .map(|x| x.root.join(".agents/skills").join(name)),
    }
}

/// Whether two folders hold exactly the same files. Unreadable, or holding anything a
/// copy leaves out, counts as different.
fn same_tree(ctx: &Ctx, a: &Path, b: &Path) -> bool {
    let digest = |f: &Path| match ctx.cache {
        Some(c) => c.exact_digest(f),
        None => library::read_tree(f).ok()?.exact_digest(),
    };
    digest(a).is_some_and(|d| Some(d) == digest(b))
}

/// What a copy of `folder` would leave out: links, `.git` and anything that isn't a plain
/// file or folder. Only names are read, never contents; bounded like a copy.
fn left_out(folder: &Path) -> Vec<String> {
    fn walk(dir: &Path, rel: &Path, depth: usize, seen: &mut usize, out: &mut Vec<String>) {
        if depth > library::MAX_DEPTH {
            return;
        }
        for (name, path) in list_dir(dir) {
            *seen += 1;
            if *seen > library::MAX_FILES {
                return;
            }
            let here = rel.join(&name);
            match fs::symlink_metadata(&path) {
                Ok(m) if m.is_dir() && name != ".git" => walk(&path, &here, depth + 1, seen, out),
                Ok(m) if m.is_file() => {}
                _ => out.push(here.display().to_string()),
            }
        }
    }
    let mut out = Vec::new();
    walk(folder, Path::new(""), 0, &mut 0, &mut out);
    out
}

/// Looks at everything outside Mixtape. `harnesses` is the harness scan of the same moment
/// (its hooks are classified here, not read again).
#[must_use]
pub fn scan(
    sources: &Sources,
    catalog: &Catalog,
    harnesses: &[HarnessView],
    rules: &Rules,
) -> Outside {
    scan_with(sources, catalog, harnesses, rules, None)
}

/// [`scan`], comparing folders through the hub's page memo ([`ReadCache::exact_digest`]):
/// a folder whose entries' stats are unchanged and settled isn't read and hashed again.
/// The answer is the same; only the hub's page snapshot passes a cache.
#[must_use]
pub fn scan_with(
    sources: &Sources,
    catalog: &Catalog,
    harnesses: &[HarnessView],
    rules: &Rules,
    cache: Option<&ReadCache>,
) -> Outside {
    let placements = &catalog.placements;
    let ctx = Ctx {
        sources,
        rules,
        cache,
        home: fs::canonicalize(&sources.home).unwrap_or_else(|_| sources.home.clone()),
        keep: placements.keep.clone(),
    };
    let mut out = Outside::default();
    skills(&ctx, Some(catalog), &mut out);
    defs(&ctx, &mut out);
    built_in(&ctx, &mut out);
    hooks(&ctx, catalog, harnesses, &mut out);
    wrapped(&ctx, catalog, &mut out);
    memory(&ctx, &mut out);
    projects(&ctx, catalog, harnesses, placements, &mut out);
    out
}

/// How many skills outside Mixtape the owner hasn't chosen to keep:
/// `scan(…).skills` without the kept ones, counted without reading or comparing any
/// folder's files, so the Machines page can say it without a full scan.
#[must_use]
pub fn skills_outside_count(sources: &Sources, rules: &Rules) -> usize {
    let keep = library::read_placements(&sources.knowledge)
        .map_or_else(|_| Keep::default(), |(p, _)| p.keep);
    let ctx = Ctx {
        sources,
        rules,
        cache: None,
        home: fs::canonicalize(&sources.home).unwrap_or_else(|_| sources.home.clone()),
        keep,
    };
    let mut out = Outside::default();
    skills(&ctx, None, &mut out);
    out.skills.iter().filter(|s| !s.kept).count()
}

fn list_dir(dir: &Path) -> Vec<(String, PathBuf)> {
    let mut out: Vec<(String, PathBuf)> = fs::read_dir(dir)
        .into_iter()
        .flatten()
        .flatten()
        .take(MAX_ENTRIES)
        .filter_map(|e| Some((e.file_name().into_string().ok()?, e.path())))
        .collect();
    out.sort();
    out
}

fn is_md(name: &str) -> bool {
    Path::new(name)
        .extension()
        .is_some_and(|e| e.eq_ignore_ascii_case("md"))
}

use crate::library::{has_skill_md, is_real_dir};

/// Whether a real folder in `~/.claude/skills` is a non-skill directory owned by Mixtape's
/// Claude Code MCP plugin (`mixtape-mcp/.claude-plugin/`) or Claude Code's internal cloud-sync
/// bucket (`synced/.bucket-*` with no `SKILL.md`).
#[must_use]
pub fn is_claude_non_skill_dir(name: &str, path: &Path) -> bool {
    if !is_real_dir(path) {
        return false;
    }
    if name == mixtape_harness::mcp::CLAUDE_PLUGIN && is_real_dir(&path.join(".claude-plugin")) {
        return true;
    }
    if name == "synced" && !has_skill_md(path) {
        return fs::read_dir(path)
            .into_iter()
            .flatten()
            .flatten()
            .take(MAX_ENTRIES)
            .any(|e| {
                e.file_name()
                    .to_str()
                    .is_some_and(|n| n.starts_with(".bucket-"))
                    && fs::symlink_metadata(e.path()).is_ok_and(|m| m.is_file())
            });
    }
    false
}

fn store_homes(sources: &Sources) -> Vec<PathBuf> {
    let mut homes = vec![sources.knowledge.join("skills")];
    homes.extend(sources.public_skills.clone());
    homes.extend(
        sources
            .projects
            .iter()
            .map(|p| p.root.join(".agents/skills")),
    );
    homes
        .into_iter()
        .filter_map(|p| fs::canonicalize(p).ok())
        .collect()
}

/// Scans outside skills on this machine, applying machine-qualified `[keep]` entries
/// (`skill:<machine_lower>:<shown>`) when `machine` is `Some` and hub-local unqualified
/// `[keep]` entries (`skill:<shown>`) when `machine` is `None`.
#[must_use]
pub fn scan_skills_for_machine(
    sources: &Sources,
    catalog: Option<&Catalog>,
    rules: &Rules,
    keep: &Keep,
    machine: Option<&str>,
) -> Vec<OutsideSkill> {
    let ctx = Ctx {
        sources,
        rules,
        cache: None,
        home: fs::canonicalize(&sources.home).unwrap_or_else(|_| sources.home.clone()),
        keep: keep.clone(),
    };
    let mut out = Outside::default();
    skills_with_machine(&ctx, catalog, machine, &mut out);
    out.skills
}

/// The skills in agents' folders that aren't Mixtape's. Without `catalog` (a count only),
/// no folder's files are read: `left_out` and `clash` stay empty.
fn skills(ctx: &Ctx, catalog: Option<&Catalog>, out: &mut Outside) {
    skills_with_machine(ctx, catalog, None, out);
}

fn skills_with_machine(
    ctx: &Ctx,
    catalog: Option<&Catalog>,
    machine: Option<&str>,
    out: &mut Outside,
) {
    let store = store_homes(ctx.sources);
    let projects: Vec<(Slug, PathBuf)> = ctx
        .sources
        .projects
        .iter()
        .filter_map(|p| Some((p.name.clone(), fs::canonicalize(&p.root).ok()?)))
        .collect();
    // Real folder (or the entry, for a broken link) → the skill.
    let mut found: BTreeMap<PathBuf, OutsideSkill> = BTreeMap::new();
    let mut seen: BTreeSet<PathBuf> = BTreeSet::new();
    for layout in mixtape_harness::layouts() {
        let present = crate::harness::is_present(&ctx.sources.home, layout);
        for d in layout.skill_dirs {
            let dir = ctx.sources.home.join(d);
            for (name, path) in list_dir(&dir) {
                if name.starts_with('.') {
                    continue;
                }
                if *d == ".claude/skills" && is_claude_non_skill_dir(&name, &path) {
                    continue;
                }
                let Some((key, origin, real)) = classify_entry(ctx, &store, &name, &path, out)
                else {
                    continue;
                };
                let shown = ctx.shown(&path);
                let first = seen.insert(path.clone());
                let skill = found.entry(key.clone()).or_insert_with(|| {
                    let tool_real = matches!(origin, Origin::Tool { .. }).then(|| key.clone());
                    let inspect_dir = real.as_deref().or(tool_real.as_deref());
                    let project = real.as_ref().and_then(|r| {
                        projects
                            .iter()
                            .find(|(_, root)| r.starts_with(root))
                            .map(|(n, _)| n.clone())
                    });
                    OutsideSkill {
                        key: Keep::key(KeepKind::Skill, &shown),
                        left_out: match (catalog, real.as_deref()) {
                            (Some(_), Some(r)) => left_out(r),
                            _ => Vec::new(),
                        },
                        has_skill_md: inspect_dir.is_some_and(has_skill_md),
                        shown_real: real.as_deref().map_or_else(String::new, |r| ctx.shown(r)),
                        name: name.clone(),
                        entries: Vec::new(),
                        kinds: Vec::new(),
                        origin,
                        real,
                        tool_real,
                        project,
                        clash: None,
                        kept: false,
                    }
                });
                if first && !skill.entries.contains(&shown) {
                    skill.entries.push(shown);
                }
                if present && !skill.kinds.contains(&layout.kind) {
                    skill.kinds.push(layout.kind);
                }
            }
        }
    }
    for mut skill in found.into_values() {
        skill.kept = skill.entries.iter().any(|e| match machine {
            Some(m) => ctx.keep.keeps_remote(KeepKind::Skill, m, e),
            None => ctx.kept(KeepKind::Skill, e),
        });
        skill.clash = catalog.and_then(|c| clash(ctx, c, &skill));
        out.skills.push(skill);
    }
    out.skills
        .sort_by(|a, b| (&a.name, &a.key).cmp(&(&b.name, &b.key)));
}

/// The files in every agent's command and subagent folders that aren't Mixtape's links.
fn defs(ctx: &Ctx, out: &mut Outside) {
    let mixtape_copies = ctx.home.join(".local/share/mixtape");
    let store: Vec<(DefKind, PathBuf)> = DefKind::ALL
        .into_iter()
        .filter_map(|k| {
            fs::canonicalize(ctx.sources.knowledge.join(k.store_dir()))
                .ok()
                .map(|p| (k, p))
        })
        .collect();
    let mut found: BTreeMap<(DefKind, PathBuf), OutsideDef> = BTreeMap::new();
    for layout in mixtape_harness::layouts() {
        let present = crate::harness::is_present(&ctx.sources.home, layout);
        for kind in DefKind::ALL {
            let dirs = match kind {
                DefKind::Command => layout.command_dirs,
                DefKind::Agent => layout.agent_dirs,
            };
            for d in dirs {
                let Some(format) = format_of(kind, d) else {
                    continue;
                };
                let ext = if format == Format::Codex {
                    "toml"
                } else {
                    "md"
                };
                for (file, path) in list_dir(&ctx.sources.home.join(d)) {
                    let Some(name) = file
                        .strip_suffix(ext)
                        .and_then(|n| n.strip_suffix('.'))
                        .filter(|n| !n.is_empty() && !file.starts_with('.'))
                    else {
                        continue;
                    };
                    let Some((key, origin, real)) =
                        classify_def(ctx, (&store, &mixtape_copies), kind, &path)
                    else {
                        continue;
                    };
                    let shown = ctx.shown(&path);
                    let item = found.entry((kind, key)).or_insert_with(|| {
                        let store_text = real.as_deref().map_or_else(
                            || Err("there is no file to bring in".to_owned()),
                            |r| read_def(r).and_then(|t| to_store(kind, format, name, &t)),
                        );
                        OutsideDef {
                            kind,
                            key: Keep::key(keep_kind(kind), &shown),
                            name: name.to_owned(),
                            entries: Vec::new(),
                            kinds: Vec::new(),
                            origin,
                            format,
                            shown_real: real.as_deref().map_or_else(String::new, |r| ctx.shown(r)),
                            real,
                            clash: None,
                            store_text,
                            kept: false,
                        }
                    });
                    if !item.entries.contains(&shown) {
                        item.entries.push(shown);
                    }
                    if present && !item.kinds.contains(&layout.kind) {
                        item.kinds.push(layout.kind);
                    }
                }
            }
        }
    }
    for mut item in found.into_values() {
        item.kept = item
            .entries
            .iter()
            .any(|e| ctx.kept(keep_kind(item.kind), e));
        item.clash = def_clash(ctx, &item);
        out.defs.push(item);
    }
    out.defs
        .sort_by(|a, b| (a.kind, &a.name, &a.key).cmp(&(b.kind, &b.name, &b.key)));
}

const fn keep_kind(kind: DefKind) -> KeepKind {
    match kind {
        DefKind::Command => KeepKind::Command,
        DefKind::Agent => KeepKind::Agent,
    }
}

/// A command or subagent file's text, bounded like what mxtp installs.
fn read_def(path: &Path) -> Result<String, String> {
    let meta = fs::metadata(path).map_err(|e| e.to_string())?;
    if !meta.is_file() {
        return Err("it isn't a file".to_owned());
    }
    if meta.len() > library::MAX_DEFINITION {
        return Err("it is larger than 256 KiB".to_owned());
    }
    String::from_utf8(fs::read(path).map_err(|e| e.to_string())?)
        .map_err(|_| "it isn't text (UTF-8)".to_owned())
}

/// What one entry of an agent's command or subagent folder is, as [`classify_entry`] does
/// for skills. None for Mixtape's own links (into the store or mxtp's copies) and for
/// things that aren't files.
fn classify_def(
    ctx: &Ctx,
    (store, mixtape_copies): (&[(DefKind, PathBuf)], &Path),
    kind: DefKind,
    path: &Path,
) -> Option<(PathBuf, Origin, Option<PathBuf>)> {
    let meta = fs::symlink_metadata(path).ok()?;
    let link = meta.file_type().is_symlink();
    if !link && !meta.is_file() {
        return None;
    }
    let target = if link {
        fs::read_link(path).map_or_else(|_| "?".to_owned(), |t| ctx.sources.display(&t))
    } else {
        String::new()
    };
    let Ok(real) = fs::canonicalize(path) else {
        return link.then(|| (path.to_path_buf(), Origin::Broken { target }, None));
    };
    let in_store = store
        .iter()
        .any(|(k, dir)| *k == kind && real.parent() == Some(dir.as_path()));
    if !real.is_file() || in_store || real.starts_with(mixtape_copies) {
        return None;
    }
    Some(match place_of(&ctx.home, ctx.rules, &real) {
        Place::Owner if link => (real.clone(), Origin::Linked { target }, Some(real)),
        Place::Owner => (real.clone(), Origin::OwnFolder, Some(real)),
        Place::Tool(tool) => {
            let target = if link { target } else { ctx.shown(&real) };
            (real, Origin::Tool { tool, target }, None)
        }
        Place::ClaudePlugin | Place::CodexSystem => (
            real,
            Origin::Tool {
                tool: Some("a Claude Code plugin".to_owned()),
                target,
            },
            None,
        ),
    })
}

/// The store's command or subagent of the same name, if there is one, and whether the
/// outside file is already what Mixtape holds.
fn def_clash(ctx: &Ctx, item: &OutsideDef) -> Option<DefClash> {
    let store = ctx
        .sources
        .knowledge
        .join(item.kind.store_dir())
        .join(format!("{}.md", item.name));
    let held = read_def(&store).ok()?;
    let same_text = item.store_text.as_ref().is_ok_and(|t| *t == held);
    let rendered = || {
        let real = item.real.as_deref()?;
        let def = mixtape_harness::commands::parse(&held).ok()?;
        match mixtape_harness::commands::render(item.kind, item.format, &item.name, &def) {
            mixtape_harness::commands::Rendered::File(bytes) => Some(fs::read(real).ok()? == bytes),
            _ => None,
        }
    };
    Some(DefClash {
        same: same_text || rendered().unwrap_or(false),
    })
}

/// What one entry of an agent's skills folder is: the grouping key (its real folder, or
/// the entry itself for a broken link), its origin and its real folder when Mixtape may copy
/// it. None for Mixtape's own links (into the store or Mixtape's copies) and for things that
/// aren't skill folders; built-in and
/// plugin skills go to `out.built_in` instead.
fn classify_entry(
    ctx: &Ctx,
    store: &[PathBuf],
    name: &str,
    path: &Path,
    out: &mut Outside,
) -> Option<(PathBuf, Origin, Option<PathBuf>)> {
    let meta = fs::symlink_metadata(path).ok()?;
    let link = meta.file_type().is_symlink();
    if !link && !meta.is_dir() {
        return None;
    }
    let target = if link {
        fs::read_link(path).map_or_else(|_| "?".to_owned(), |t| ctx.sources.display(&t))
    } else {
        String::new()
    };
    let Ok(real) = fs::canonicalize(path) else {
        return link.then(|| (path.to_path_buf(), Origin::Broken { target }, None));
    };
    // Mixtape's own copies (`~/.local/share/mixtape`: the sources and its built-in
    // `mixtape` skill) are never something to bring in.
    let mixtape_copies = ctx.home.join(".local/share/mixtape");
    if !real.is_dir()
        || real.parent().is_some_and(|p| store.iter().any(|s| s == p))
        || real.starts_with(&mixtape_copies)
    {
        return None;
    }
    Some(match place_of(&ctx.home, ctx.rules, &real) {
        Place::Owner if link => (real.clone(), Origin::Linked { target }, Some(real)),
        Place::Owner => (real.clone(), Origin::OwnFolder, Some(real)),
        Place::Tool(tool) => {
            let target = if link { target } else { ctx.shown(&real) };
            (real, Origin::Tool { tool, target }, None)
        }
        Place::ClaudePlugin | Place::CodexSystem => {
            built_in_entry(ctx, name, &real, out);
            return None;
        }
    })
}

/// The Mixtape skill an outside one would land on: a Global one first, else one in the
/// project it was found in. Folders are compared only here, for clashes.
fn clash(ctx: &Ctx, catalog: &Catalog, skill: &OutsideSkill) -> Option<Clash> {
    let real = skill.real.as_ref().or(skill.tool_real.as_ref())?;
    let hit = catalog
        .skills
        .iter()
        .filter(|s| s.name.as_str() == skill.name)
        .find(|s| {
            s.home.scope() == Scope::Global
                || skill
                    .project
                    .as_ref()
                    .is_some_and(|p| s.home == SkillHome::Project(p.clone()))
        })?;
    let folder = skill_folder(ctx.sources, &hit.home, &skill.name)?;
    Some(Clash {
        home: hit.home.clone(),
        same: same_tree(ctx, real, &folder),
    })
}

fn built_in_entry(ctx: &Ctx, name: &str, real: &Path, out: &mut Outside) {
    let (agent, source) = match place_of(&ctx.home, ctx.rules, real) {
        Place::CodexSystem => (HarnessKind::Codex, "Codex's own".to_owned()),
        _ => (
            HarnessKind::ClaudeCode,
            "From a Claude Code plugin".to_owned(),
        ),
    };
    let item = BuiltIn {
        agent,
        name: name.to_owned(),
        plugin: None,
        source,
        path: ctx.shown(real),
    };
    if !out.built_in.contains(&item) {
        out.built_in.push(item);
    }
}

/// Codex's system skills and the skills of installed Claude Code plugins, as T3 Code's
/// Skills page lists them (`ProvidedSkills`): `~/.codex/skills/.system/<name>`, and each
/// plugin install's `skills/<name>` from `~/.claude/plugins/installed_plugins.json`.
fn built_in(ctx: &Ctx, out: &mut Outside) {
    let home = &ctx.sources.home;
    for (name, path) in list_dir(&home.join(".codex/skills/.system")) {
        if !name.starts_with('.') && is_real_dir(&path) && has_skill_md(&path) {
            out.built_in.push(BuiltIn {
                agent: HarnessKind::Codex,
                name,
                plugin: None,
                source: "Codex's own".to_owned(),
                path: ctx.shown(&path),
            });
        }
    }
    let file = home.join(".claude/plugins/installed_plugins.json");
    let small = fs::symlink_metadata(&file).is_ok_and(|m| m.is_file() && m.len() <= MAX_JSON_BYTES);
    let json: Option<Value> = small
        .then(|| fs::read(&file).ok())
        .flatten()
        .and_then(|b| serde_json::from_slice(&b).ok());
    let plugins = json
        .as_ref()
        .and_then(|j| j.get("plugins"))
        .and_then(Value::as_object);
    let projects: Vec<(Slug, PathBuf)> = ctx
        .sources
        .projects
        .iter()
        .filter_map(|p| Some((p.name.clone(), fs::canonicalize(&p.root).ok()?)))
        .collect();
    let mut dirs = BTreeSet::new();
    for (id, entry) in plugins.into_iter().flatten() {
        let plugin = id.rsplit_once('@').map_or(id.as_str(), |(n, _)| n);
        let installs = entry
            .as_array()
            .map_or_else(|| vec![entry], |a| a.iter().collect());
        for install in installs {
            let Some(path) = install
                .get("installPath")
                .and_then(Value::as_str)
                .map(PathBuf::from)
                .filter(|p| p.is_absolute())
            else {
                continue;
            };
            let scope = install.get("scope").and_then(Value::as_str);
            let project = if matches!(scope, Some("project" | "local")) {
                let at = install
                    .get("projectPath")
                    .and_then(Value::as_str)
                    .and_then(|p| fs::canonicalize(p).ok());
                let Some(found) = projects.iter().find(|(_, r)| Some(r) == at.as_ref()) else {
                    continue;
                };
                Some(found.0.clone())
            } else {
                None
            };
            let skills = path.join("skills");
            if !dirs.insert(skills.clone()) {
                continue;
            }
            for (name, folder) in list_dir(&skills) {
                if name.starts_with('.') || !is_real_dir(&folder) || !has_skill_md(&folder) {
                    continue;
                }
                let item = BuiltIn {
                    agent: HarnessKind::ClaudeCode,
                    name: format!("{plugin}:{name}"),
                    plugin: Some(plugin.to_owned()),
                    source: match &project {
                        Some(p) => format!("Claude Code plugin {plugin}, in {p}"),
                        None => format!("Claude Code plugin {plugin}"),
                    },
                    path: ctx.shown(&folder),
                };
                if !out.built_in.contains(&item) {
                    out.built_in.push(item);
                }
            }
        }
    }
    out.built_in
        .sort_by(|a, b| (a.agent, &a.name).cmp(&(b.agent, &b.name)));
}

// ---------------------------------------------------------------- hooks

/// Mixtape's event for a harness event name across Claude Code, Codex, Antigravity,
/// Gemini CLI, Muse, Grok Build and Copilot CLI.
#[must_use]
pub fn mixtape_event(harness_event: &str) -> Option<HookEvent> {
    if let Some(ev) = mixtape_harness::hooks::antigravity_event_from_name(harness_event) {
        return Some(ev);
    }
    Some(match harness_event {
        // Claude Code's names, which Codex, Muse, Grok Build and Copilot CLI use too;
        // then Gemini CLI's and Copilot CLI's own.
        "SessionStart" | "sessionStart" => HookEvent::SessionStart,
        "UserPromptSubmit" | "BeforeAgent" | "userPromptSubmitted" => HookEvent::UserPrompt,
        "PreToolUse" | "BeforeTool" | "preToolUse" => HookEvent::PreToolUse,
        "PostToolUse" | "AfterTool" | "postToolUse" => HookEvent::PostToolUse,
        "Stop" | "AfterAgent" | "agentStop" => HookEvent::Stop,
        _ => return None,
    })
}

/// The words of a command, quotes removed.
fn words(command: &str) -> impl Iterator<Item = &str> {
    command
        .split_whitespace()
        .map(|w| w.trim_matches(['"', '\'']))
}

/// A path a command word names: absolute, `~/...` or `$HOME/...`.
fn word_path(home: &Path, word: &str) -> Option<PathBuf> {
    if word.starts_with('/') {
        return Some(PathBuf::from(word));
    }
    ["~/", "$HOME/", "${HOME}/"]
        .iter()
        .find_map(|p| word.strip_prefix(p))
        .map(|rest| home.join(rest))
}

/// Who put a hook command in a harness's config: Mixtape (its `# mixtape:` marker), a tool
/// (Herdr's `herdr-agent-*` scripts, or a script in a tool's folder), or the owner.
#[must_use]
pub fn hook_owner(home: &Path, rules: &Rules, command: &str) -> HookOwner {
    if let Some(name) = mixtape_harness::hooks::managed_name(command) {
        return HookOwner::Mixtape(name.to_owned());
    }
    for word in words(command) {
        let base = word.rsplit('/').next().unwrap_or(word);
        if base == "herdr" || base.starts_with("herdr-") {
            return HookOwner::Tool("Herdr".to_owned());
        }
        let Some(path) = word_path(home, word) else {
            continue;
        };
        // Outside the home, a path marks a tool's hook only under a known tool root:
        // `/`, `/dev/null`, `/bin/sh` or `/tmp/x` in a command are just arguments.
        let in_home = path.starts_with(home);
        if !in_home && !rules.tool_roots.iter().any(|r| path.starts_with(r)) {
            continue;
        }
        match place_of(home, rules, &path) {
            Place::Owner => {}
            Place::Tool(Some(t)) => return HookOwner::Tool(t),
            Place::Tool(None) => return HookOwner::Tool("a tool".to_owned()),
            Place::ClaudePlugin => return HookOwner::Tool("a Claude Code plugin".to_owned()),
            Place::CodexSystem => return HookOwner::Tool("Codex".to_owned()),
        }
    }
    HookOwner::Owner
}

/// Lowercase-with-hyphens from any text, or None if nothing is left.
fn slugify(text: &str) -> Option<String> {
    let mut s = String::new();
    for c in text.chars() {
        if c.is_ascii_alphanumeric() {
            s.push(c.to_ascii_lowercase());
        } else if !s.ends_with('-') && !s.is_empty() {
            s.push('-');
        }
    }
    let s = s.trim_end_matches('-').to_owned();
    Slug::new(s.as_str()).is_ok().then_some(s)
}

/// A name for an imported hook: its script's file name, else agent and event.
#[must_use]
pub fn suggest_hook_name(kind: HarnessKind, event: &str, command: &str) -> String {
    words(command)
        .filter(|w| w.contains('/') || w.contains('.'))
        .find_map(|w| {
            let base = w.rsplit('/').next()?;
            let stem = base.split_once('.').map_or(base, |(s, _)| s);
            slugify(stem)
        })
        .or_else(|| slugify(&format!("{}-{event}", kind.id())))
        .unwrap_or_else(|| "hook".to_owned())
}

fn fingerprint(parts: &[&str]) -> String {
    let mut h = Sha256::new();
    for p in parts {
        h.update((p.len() as u64).to_le_bytes());
        h.update(p.as_bytes());
    }
    mixtape_core::hex::hex_encode(&h.finalize()[..6])
}

/// Whether a hand-made hook in a harness's config has already been brought into Mixtape
/// (a Mixtape hook's `replaces` matches it, waiting for mxtp to swap the entry).
///
/// Project-scoped configs and files that mxtp doesn't auto-rewrite (`settings.local.json`,
/// Grok, Copilot) are never suppressed by a Global `replaces` entry.
fn already_in_mixtape(catalog: &Catalog, kind: HarnessKind, config: &str, f: &FoundHook) -> bool {
    if project_of_config(config).is_some() || cleanup_notice_for(kind, config).is_some() {
        return false;
    }
    let event = mixtape_event(&f.event);
    let matcher = f.matcher.as_deref().filter(|m| !m.is_empty());
    let found_timeout = f
        .timeout
        .and_then(mixtape_harness::hooks::normalize_timeout_secs);
    catalog.hooks.iter().any(|h| {
        let manifest_matcher = h.manifest.matcher.as_deref().filter(|m| !m.is_empty());
        let matcher_ok = manifest_matcher == matcher
            || (kind == HarnessKind::Gemini
                && manifest_matcher
                    .map(mixtape_harness::hooks::gemini_matcher)
                    .as_deref()
                    == matcher);
        h.scope == Scope::Global
            && h.manifest.replaces.as_deref() == Some(f.command.as_str())
            && Some(h.manifest.event) == event
            && matcher_ok
            && h.manifest.timeout == found_timeout
            && h.manifest
                .harnesses
                .as_ref()
                .is_none_or(|hs| hs.contains(&kind))
    })
}

fn push_outside_hooks(
    ctx: &Ctx,
    catalog: &Catalog,
    kind: HarnessKind,
    config: &str,
    found: &[FoundHook],
    taken: &mut BTreeSet<String>,
    out: &mut Outside,
) {
    for f in found {
        let owner = hook_owner(&ctx.sources.home, ctx.rules, &f.command);
        if matches!(owner, HookOwner::Mixtape(_))
            || f.command.trim().is_empty()
            || already_in_mixtape(catalog, kind, config, f)
        {
            continue;
        }
        let timeout = f.timeout.map_or_else(String::new, |t| t.to_string());
        let shown = format!(
            "{config}#{}",
            fingerprint(&[
                kind.id(),
                &f.event,
                f.matcher.as_deref().unwrap_or(""),
                &f.command,
                &timeout,
            ])
        );
        let base = suggest_hook_name(kind, &f.event, &f.command);
        let mut name = base.clone();
        let mut n = 2;
        while taken.contains(&name) {
            name = format!("{base}-{n}");
            n += 1;
        }
        taken.insert(name.clone());
        out.hooks.push(OutsideHook {
            kept: ctx.kept(KeepKind::Hook, &shown),
            key: Keep::key(KeepKind::Hook, &shown),
            kind,
            config: config.to_owned(),
            event: f.event.clone(),
            matcher: f.matcher.clone(),
            command: f.command.clone(),
            timeout: f.timeout,
            owner,
            mixtape_event: mixtape_event(&f.event),
            name,
            carry: crate::hook_carry::carry(&ctx.sources.home, &f.command),
        });
    }
}

fn hooks(ctx: &Ctx, catalog: &Catalog, harnesses: &[HarnessView], out: &mut Outside) {
    const PROJECT_HOOK_FILES: [(&str, HarnessKind); 3] = [
        (".claude/settings.json", HarnessKind::ClaudeCode),
        (".claude/settings.local.json", HarnessKind::ClaudeCode),
        (".codex/hooks.json", HarnessKind::Codex),
    ];
    let mut taken: BTreeSet<String> = catalog
        .hooks
        .iter()
        .filter(|h| h.scope == Scope::Global)
        .map(|h| h.name.to_string())
        .collect();
    for h in harnesses {
        let config = h.hook_config.clone().unwrap_or_default();
        push_outside_hooks(ctx, catalog, h.kind, &config, &h.hooks, &mut taken, out);
    }

    // Global local overrides in `~/.claude/settings.local.json` (read-only, symlink-refusing).
    let claude_local = ctx.sources.home.join(".claude/settings.local.json");
    let local_hooks = crate::harness::read_hook_file_bounded(
        &ctx.sources.home,
        HarnessKind::ClaudeCode,
        &claude_local,
    );
    if !local_hooks.is_empty() {
        let config = ctx.shown(&claude_local);
        push_outside_hooks(
            ctx,
            catalog,
            HarnessKind::ClaudeCode,
            &config,
            &local_hooks,
            &mut taken,
            out,
        );
    }

    // T3 Code isolated Antigravity profiles (`<hash>/config/hooks.json`, read-only,
    // symlink-refusing so symlinks to `~/.gemini/config/hooks.json` or elsewhere are skipped).
    for config_dir in crate::harness::t3_antigravity_config_dirs(&ctx.sources.home) {
        let profile_hooks = config_dir.join("hooks.json");
        if crate::harness::symlink_points_to_global(
            &ctx.sources.home,
            &profile_hooks,
            ".gemini/config/hooks.json",
        ) {
            continue;
        }
        let canon_hooks = profile_hooks
            .strip_prefix(&ctx.sources.home)
            .map_or_else(|_| profile_hooks.clone(), |rel| ctx.home.join(rel));
        let found = crate::harness::read_hook_file_bounded(
            &ctx.home,
            HarnessKind::Antigravity,
            &canon_hooks,
        );
        if !found.is_empty() {
            let config = ctx.shown(&profile_hooks);
            push_outside_hooks(
                ctx,
                catalog,
                HarnessKind::Antigravity,
                &config,
                &found,
                &mut taken,
                out,
            );
        }
    }

    // Registered project repos' Claude Code and Codex hook configs (read-only, symlink-refusing).
    for project in &ctx.sources.projects {
        for (rel, kind) in PROJECT_HOOK_FILES {
            let path = project.root.join(rel);
            let found = crate::harness::read_hook_file_bounded(&project.root, kind, &path);
            if !found.is_empty() {
                let config = format!("{}:{rel}", project.name);
                push_outside_hooks(ctx, catalog, kind, &config, &found, &mut taken, out);
            }
        }
    }
}

/// Global hooks whose one-line `run.sh` names anything outside their folder: a script it
/// runs, or other local paths (which other machines may lack).
fn wrapped(ctx: &Ctx, catalog: &Catalog, out: &mut Outside) {
    for h in catalog.hooks.iter().filter(|h| h.scope == Scope::Global) {
        let (Some(line), Some(read)) = (h.script_line.as_deref(), h.command()) else {
            continue;
        };
        // System files (`/usr/share/sounds/...`, `/etc/hostname`) are on every machine
        // alike; only what sits in the home, or relative to wherever the agent runs, is a
        // matter for To Review.
        let home = &ctx.sources.home;
        let in_home = |p: &PathAt| match p {
            PathAt::Home(_) => true,
            PathAt::Absolute(a) => {
                Path::new(a).starts_with(home) || Path::new(a).starts_with(&ctx.home)
            }
            PathAt::Own(_) => false,
        };
        let local = read.scripts_outside().any(|s| in_home(&s.path))
            || read.also_at.iter().any(in_home)
            || read
                .also
                .iter()
                .any(|a| a.starts_with(['~', '.', '$']) || a.contains(' '));
        let Some(first) = read.outside().into_iter().next().filter(|_| local) else {
            continue;
        };
        out.wrapped.push(WrappedHook {
            name: h.name.clone(),
            script: first,
            carry: crate::hook_carry::carry(&ctx.sources.home, line),
            machines: h.manifest.machines.clone(),
        });
    }
}

// ---------------------------------------------------------------- memory

/// Extracts a clean, human-readable project label from a mangled Claude Code project folder
/// name (such as `-home-owner-Projects-alpha`) or a full path containing `.claude/projects/`.
/// Hyphens can't be told from slashes, so this is a display label, never a filesystem path.
#[must_use]
pub fn claude_project_label(raw: &str, home: &Path) -> String {
    let key = raw
        .split_once(".claude/projects/")
        .map_or(raw, |(_, rest)| {
            rest.split('/')
                .next()
                .filter(|s| !s.is_empty())
                .unwrap_or(raw)
        });
    for marker in [
        "-Projects-",
        "-projects-",
        "-Code-",
        "-code-",
        "-Repos-",
        "-repos-",
        "-Workspaces-",
        "-workspaces-",
        "-workspace-",
        "-src-",
        "-dev-",
    ] {
        if let Some((_, rest)) = key.rsplit_once(marker)
            && !rest.is_empty()
        {
            return rest.to_owned();
        }
    }
    let prefix: String = home
        .to_string_lossy()
        .chars()
        .map(|c| if c == '/' || c == '.' { '-' } else { c })
        .collect();
    if let Some(rest) = key.strip_prefix(&format!("{prefix}-"))
        && !rest.is_empty()
    {
        return rest.to_owned();
    }
    for root in ["-home-", "-Users-"] {
        if let Some(after_root) = key.strip_prefix(root)
            && let Some((_, rest)) = after_root.split_once('-')
            && !rest.is_empty()
        {
            return rest.to_owned();
        }
    }
    key.to_owned()
}

/// Deterministic Global memory slug for a stray note (`<project-label>-<file-stem>`),
/// bounded to 64 characters and guaranteed to be a valid [`Slug`].
#[must_use]
#[allow(clippy::missing_panics_doc)]
pub fn stray_note_slug(folder_key: &str, file: &str, home: &Path) -> Slug {
    let label = claude_project_label(folder_key, home);
    let label_slug = slugify(&label);
    let stem = file.strip_suffix(".md").unwrap_or(file);
    let stem_slug = slugify(stem);
    let combined = match (label_slug, stem_slug) {
        (Some(l), Some(s)) if s == l || s.starts_with(&format!("{l}-")) => s,
        (Some(l), Some(s)) => format!("{l}-{s}"),
        (Some(l), None) => l,
        (None, Some(s)) => s,
        (None, None) => "stray-note".to_owned(),
    };
    let bounded: String = combined.chars().take(64).collect();
    let trimmed = bounded.trim_end_matches('-');
    Slug::new(trimmed)
        .or_else(|_| Slug::new("stray-note"))
        .expect("static slug is valid")
}

/// Reads a single stray Claude Code note from `~/.claude/projects/<folder_key>/memory/<file>`
/// safely, unconditionally verifying no symlinks exist along `home..=path` and enforcing the
/// 1 MB regular-file read cap.
///
/// # Errors
/// Returns a plain-English reason if `folder_key` or `file` is invalid, missing, behind a
/// symlink, or over 1 MB.
pub fn read_stray_note(home: &Path, folder_key: &str, file: &str) -> Result<Vec<u8>, String> {
    let valid_seg = |s: &str| {
        !s.is_empty()
            && s != "."
            && s != ".."
            && !s.contains(['/', '\\', ':', '\0'])
            && !s.chars().any(char::is_control)
    };
    if !valid_seg(folder_key) || !valid_seg(file) || !is_md(file) {
        return Err("That note path isn't valid.".to_owned());
    }
    let path = home
        .join(".claude/projects")
        .join(folder_key)
        .join("memory")
        .join(file);
    match crate::safe_path::check_no_symlinks_along(home, &path, false) {
        Ok(true) => {}
        Ok(false) => return Err("That note is gone.".to_owned()),
        Err(e) => {
            if e.to_string().contains("symlink") {
                return Err(
                    "That note sits behind a symlink; Mixtape only reads regular files.".to_owned(),
                );
            }
            return Err("That note isn't a regular file.".to_owned());
        }
    }
    crate::safe_path::read_bounded_regular(&path, MAX_NOTE_BYTES).map_err(|e| {
        if e.kind() == std::io::ErrorKind::FileTooLarge {
            "That note is larger than 1 MB.".to_owned()
        } else if e.kind() == std::io::ErrorKind::NotFound {
            "That note is gone.".to_owned()
        } else {
            "That note couldn't be read safely.".to_owned()
        }
    })
}

/// Claude Code's own notes on each of `sources.projects`, in folders that are still real
/// folders (not Mixtape's link), compared with `sources.knowledge`, as [`scan`] finds
/// them; `keep` is `[keep]` from `mixtape/placements.toml`. mxtp uses it to return a
/// machine's notes to the hub (`mixtape-client::memory_return`) without the rest of the scan.
#[must_use]
pub fn project_notes(sources: &Sources, keep: &Keep) -> Vec<ProjectNotes> {
    outside_memory_for_machine(sources, keep, None).0
}

/// Scans both registered project notes and unregistered stray Claude Code notes on this
/// machine.
///
/// When `machine` is `None` (hub-local scan), checks unqualified `[keep]` entries
/// (`memory:<shown>`). When `machine` is `Some(m)` (remote client scan), checks ONLY
/// machine-qualified `[keep]` entries (`memory:<m_lower>:<shown>`) so hub-local keeps never
/// cross-hide remote machines' files.
#[must_use]
pub fn outside_memory_for_machine(
    sources: &Sources,
    keep: &Keep,
    machine: Option<&str>,
) -> (Vec<ProjectNotes>, Vec<StrayNotes>) {
    let rules = Rules::default();
    let ctx = Ctx {
        sources,
        rules: &rules,
        cache: None,
        home: fs::canonicalize(&sources.home).unwrap_or_else(|_| sources.home.clone()),
        keep: keep.clone(),
    };
    let mut out = Outside::default();
    memory_for_machine(&ctx, &mut out, machine);
    (out.memory, out.stray_memory)
}

fn memory(ctx: &Ctx, out: &mut Outside) {
    memory_for_machine(ctx, out, None);
}

#[allow(clippy::too_many_lines)]
fn memory_for_machine(ctx: &Ctx, out: &mut Outside, machine: Option<&str>) {
    const SECRET_BLOCKED: &str =
        "Holds what looks like a secret; secrets never go in git. Remove the secret first";

    let home = &ctx.sources.home;
    let is_kept = |shown: &str| match machine {
        Some(m) => ctx.keep.keeps_remote(KeepKind::Memory, m, shown),
        None => ctx.kept(KeepKind::Memory, shown),
    };
    let mut registered = BTreeSet::new();
    for p in &ctx.sources.projects {
        let folder = mixtape_harness::claude_project_memory(home, &p.root);
        if let Some(key) = folder
            .parent()
            .and_then(Path::file_name)
            .and_then(|n| n.to_str())
        {
            registered.insert(key.to_owned());
        }
        let Ok(meta) = fs::symlink_metadata(&folder) else {
            continue;
        };
        // A link is mxtp's work: the folder already is the store's.
        if meta.file_type().is_symlink() || !meta.is_dir() {
            continue;
        }
        // Refuse ancestor symlinks along home..=folder before reading.
        if !crate::safe_path::check_no_symlinks_along(home, &folder, true).is_ok_and(|ok| ok) {
            continue;
        }
        let shown = ctx.shown(&folder);
        let store = ctx
            .sources
            .knowledge
            .join("memory/projects")
            .join(p.name.as_str());
        let mut notes = Vec::new();
        let mut problem = None;
        match library::read_tree(&folder) {
            Err(e) => problem = Some(e.to_string()),
            Ok(tree) => {
                for f in &tree.files {
                    let Some(file) = f.rel.to_str().filter(|r| !r.contains('/')) else {
                        continue;
                    };
                    if !is_md(file) {
                        continue;
                    }
                    let at = store.join(file);
                    let state = match crate::safe_path::read_bounded_regular(&at, MAX_NOTE_BYTES) {
                        Ok(b) if b == f.bytes => NoteState::Same,
                        Err(e) if e.kind() == std::io::ErrorKind::NotFound => NoteState::New,
                        Ok(_) | Err(_) => NoteState::Differs,
                    };
                    let item = format!("{shown}/{file}");
                    notes.push(Note {
                        kept: is_kept(&item),
                        key: Keep::key(KeepKind::Memory, &item),
                        file: file.to_owned(),
                        state,
                    });
                }
            }
        }
        if notes.is_empty() && problem.is_none() {
            continue;
        }
        out.memory.push(ProjectNotes {
            project: p.name.clone(),
            folder,
            shown,
            notes,
            problem,
        });
    }
    let projects_root = home.join(".claude/projects");
    if !crate::safe_path::check_no_symlinks_along(home, &projects_root, true).is_ok_and(|ok| ok) {
        return;
    }
    let global_store = ctx.sources.knowledge.join("memory");
    for (key, path) in list_dir(&projects_root) {
        let folder = path.join("memory");
        if registered.contains(&key)
            || !crate::safe_path::check_no_symlinks_along(home, &folder, true).is_ok_and(|ok| ok)
        {
            continue;
        }
        let shown_folder = ctx.shown(&folder);
        let mut items = Vec::new();
        for (file, file_path) in list_dir(&folder) {
            if file.starts_with('.') || !is_md(&file) {
                continue;
            }
            if !crate::safe_path::check_no_symlinks_along(home, &file_path, false)
                .is_ok_and(|ok| ok)
            {
                continue;
            }
            let shown = format!("{shown_folder}/{file}");
            let kept = is_kept(&shown);
            let slug = stray_note_slug(&key, &file, home);
            let (state, has_secret, blocked) =
                match crate::safe_path::read_bounded_regular(&file_path, MAX_NOTE_BYTES) {
                    Ok(bytes) => {
                        let store_at = global_store.join(format!("{slug}.md"));
                        let state =
                            match crate::safe_path::read_bounded_regular(&store_at, MAX_NOTE_BYTES)
                            {
                                Ok(existing) if existing == bytes => NoteState::Same,
                                Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                                    NoteState::New
                                }
                                Ok(_) | Err(_) => NoteState::Differs,
                            };
                        match std::str::from_utf8(&bytes) {
                            Ok(text) => {
                                if mixtape_core::catalog::secret::secret_line(text).is_some() {
                                    (state, true, Some(SECRET_BLOCKED.to_owned()))
                                } else {
                                    (state, false, None)
                                }
                            }
                            Err(_) => (state, false, Some("It isn't valid UTF-8 text".to_owned())),
                        }
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::FileTooLarge => (
                        NoteState::New,
                        false,
                        Some("It is larger than 1 MB".to_owned()),
                    ),
                    Err(_) => continue,
                };
            items.push(StrayNote {
                key: Keep::key(KeepKind::Memory, &shown),
                file,
                shown,
                slug,
                state,
                kept,
                has_secret,
                blocked,
            });
        }
        let notes = items.iter().filter(|n| !n.kept).count();
        if !items.is_empty() {
            out.stray_memory.push(StrayNotes {
                key,
                folder,
                shown: shown_folder,
                items,
                notes,
            });
        }
    }
}

// ---------------------------------------------------------------- projects

fn projects(
    ctx: &Ctx,
    catalog: &Catalog,
    harnesses: &[HarnessView],
    placements: &Placements,
    out: &mut Outside,
) {
    for p in &ctx.sources.projects {
        for (name, path) in list_dir(&p.root.join(".claude/skills")) {
            if name.starts_with('.') || !is_real_dir(&path) || !has_skill_md(&path) {
                continue;
            }
            let taken = fs::symlink_metadata(p.root.join(".agents/skills").join(&name)).is_ok();
            out.claude_only.push(ClaudeOnly {
                project: p.name.clone(),
                name,
                taken,
            });
        }
    }
    for s in &catalog.skills {
        let SkillHome::Project(project) = &s.home else {
            continue;
        };
        let Some(global) = catalog
            .skills
            .iter()
            .find(|g| g.home.scope() == Scope::Global && g.name == s.name)
        else {
            continue;
        };
        let same = match (
            skill_folder(ctx.sources, &s.home, s.name.as_str()),
            skill_folder(ctx.sources, &global.home, s.name.as_str()),
        ) {
            (Some(a), Some(b)) => same_tree(ctx, &a, &b),
            _ => false,
        };
        out.duplicates.push(Duplicate {
            project: project.clone(),
            name: s.name.clone(),
            global: global.home.clone(),
            same,
        });
    }
    let present: Vec<HarnessKind> = harnesses
        .iter()
        .filter(|h| h.present)
        .map(|h| h.kind)
        .collect();
    for (project, skills) in &placements.project {
        for (name, placement) in skills {
            let exists = catalog
                .skills
                .iter()
                .any(|s| &s.name == name && s.home == SkillHome::Project(project.clone()));
            let agents: Vec<HarnessKind> = placement
                .off
                .iter()
                .copied()
                .filter(|k| present.contains(k))
                .collect();
            if exists && !agents.is_empty() {
                out.switched_off.push(SwitchedOff {
                    project: project.clone(),
                    name: name.clone(),
                    agents,
                });
            }
        }
    }
}

// ---------------------------------------------------------------- what an import writes

/// The script of an imported hook: the hand-made command, run by `sh` as the harness ran
/// it (`sh -c`), with the same input and working folder. When the command's script was
/// carried into the folder, the command calls that copy, by a path relative to `run.sh`.
#[must_use]
pub fn hook_script(hook: &OutsideHook) -> String {
    let mut out = format!(
        "#!/bin/sh\n# Brought into Mixtape from {} ({}).\n",
        hook.config, hook.event,
    );
    if let Some(notice) = hook.cleanup_notice() {
        let _ = writeln!(out, "# Note: {notice}.");
    }
    let _ = writeln!(out, "{}", hook.carry.command.trim());
    out
}

/// The script's file name inside the hook's folder.
pub const HOOK_SCRIPT: &str = "run.sh";

/// `hook.toml` for an imported hook (decision 0011): its event in Mixtape's words, matcher
/// and timeout carried, limited to the agent it came from, `replaces` naming the
/// hand-made entry when mxtp auto-removes it (omitted whenever [`OutsideHook::cleanup_notice`]
/// is `Some`, so mxtp never deletes an unrelated hand-made global entry), and limited to
/// `machine` (the hub's) when its command names something that can't be carried.
///
/// # Errors
/// The hook's event has no Mixtape name, or the file wouldn't read back as a manifest.
pub fn hook_manifest(hook: &OutsideHook, machine: &str) -> Result<String, String> {
    let event = hook
        .mixtape_event
        .ok_or_else(|| format!("Mixtape has no {} event", hook.event))?;
    let q = |s: &str| toml::Value::String(s.to_owned()).to_string();
    let mut text = format!(
        "description = {}\nevent = \"{}\"\n",
        q(&format!(
            "Brought in from {}'s {}",
            hook.kind.display_name(),
            hook.config
        )),
        event.id()
    );
    if let Some(m) = &hook.matcher {
        let _ = writeln!(text, "matcher = {}", q(m));
    }
    let _ = writeln!(text, "run = \"{HOOK_SCRIPT}\"");
    if let Some(t) = hook
        .timeout
        .and_then(mixtape_harness::hooks::normalize_timeout_secs)
    {
        let _ = writeln!(text, "timeout = {t}");
    }
    let _ = writeln!(text, "harnesses = [\"{}\"]", hook.kind.id());
    if hook.cleanup_notice().is_none() {
        let _ = writeln!(text, "replaces = {}", q(&hook.command));
    }
    if hook.carry.machine_only.is_some() {
        text.push_str(&machines_line(machine));
    }
    toml::from_str::<HookManifest>(&text).map_err(|e| e.message().to_owned())?;
    Ok(text)
}

/// `machines = ["<name>"]`, the line that limits a hook to one machine.
#[must_use]
pub fn machines_line(machine: &str) -> String {
    format!("machines = [{}]\n", toml::Value::String(machine.to_owned()))
}

/// The store's `memory/projects/<project>/index.md` after bringing in `files` from
/// `host`: the notes are copied byte for byte (so mxtp can link Claude Code's folder
/// to the store's), and this map records where each came from. Lines already there stay.
#[must_use]
pub fn notes_index(existing: Option<&str>, project: &str, host: &str, files: &[String]) -> String {
    let mut text = existing.map_or_else(
        || {
            format!(
                "# {project}: Claude Code's notes\n\nClaude Code's own notes on {project}, brought into Mixtape. Each line says which\nmachine a note came from.\n\n"
            )
        },
        str::to_owned,
    );
    if !text.ends_with('\n') {
        text.push('\n');
    }
    for f in files {
        if !text.contains(&format!("]({f})")) {
            let _ = writeln!(text, "- [{f}]({f}) · from {host}");
        }
    }
    text
}

#[cfg(test)]
mod tests {
    use super::*;

    fn rules() -> Rules {
        Rules::default()
    }

    #[test]
    fn places_tell_the_owners_files_from_tools() {
        let home = Path::new("/home/u");
        let rules = rules();
        let tool = |s: &str| Place::Tool(Some(s.into()));
        for (path, want) in [
            ("/home/u/Projects/app/skills/x", Place::Owner),
            ("/home/u/.claude/skills/x", Place::Owner),
            ("/home/u/.config/opencode/skills/x", Place::Owner),
            ("/home/u/.agents/skills/x", Place::Owner),
            ("/home/u/.local/bin/agent-signal-guard", Place::Owner),
            ("/home/u/.local/lib/tool/helper.sh", Place::Tool(None)),
            ("/home/u/.local/state/tool/state.sh", Place::Tool(None)),
            ("/home/u/.cua-driver/skills/cua", tool("cua-driver")),
            ("/home/u/.local/share/omarchy/skills/x", tool("omarchy")),
            ("/home/u/.config/herdr/skills/x", tool("herdr")),
            ("/home/u/.t3/skills/x", tool("t3")),
            ("/home/u/code/node_modules/pkg/skills/x", Place::Tool(None)),
            ("/usr/share/omarchy/skills/x", tool("omarchy")),
            (
                "/nix/store/0123456789abcdef0123456789abcdef-tool-1.0/skills/x",
                tool("tool-1.0"),
            ),
            ("/srv/elsewhere/x", Place::Tool(None)),
            (
                "/home/u/.claude/plugins/cache/m/p/1/skills/x",
                Place::ClaudePlugin,
            ),
            ("/home/u/.codex/skills/.system/x", Place::CodexSystem),
        ] {
            assert_eq!(place_of(home, &rules, Path::new(path)), want, "case {path}");
        }
    }

    #[test]
    fn hook_owners() {
        let home = Path::new("/home/u");
        let rules = rules();
        for (cmd, want) in [
            ("python3 ~/.claude/hooks/no-worktrees.py", HookOwner::Owner),
            ("/home/u/.local/bin/agent-signal-guard", HookOwner::Owner),
            ("~/.local/bin/agent-signal-guard --strict", HookOwner::Owner),
            ("echo done", HookOwner::Owner),
            // System paths in a hand-made command are arguments, not a tool's install.
            ("grep -q 'rm -rf /' && exit 2 || exit 0", HookOwner::Owner),
            (
                "/bin/sh -c 'cargo fmt >/dev/null 2>&1; cp x /tmp/y'",
                HookOwner::Owner,
            ),
            (
                "/home/u/.local/share/omarchy/hook.sh",
                HookOwner::Tool("omarchy".into()),
            ),
            (
                "/home/u/.claude/hooks/herdr-agent-state.sh",
                HookOwner::Tool("Herdr".into()),
            ),
            (
                "bash $HOME/.cua-driver/hook.sh",
                HookOwner::Tool("cua-driver".into()),
            ),
            (
                "/opt/mixtape/hooks/guard/run.sh # mixtape:guard",
                HookOwner::Mixtape("guard".into()),
            ),
        ] {
            assert_eq!(hook_owner(home, &rules, cmd), want, "case {cmd}");
        }
    }

    #[test]
    fn hook_names_come_from_the_script() {
        assert_eq!(
            suggest_hook_name(
                HarnessKind::ClaudeCode,
                "PreToolUse",
                "python3 ~/.claude/hooks/No_Worktrees.py"
            ),
            "no-worktrees"
        );
        assert_eq!(
            suggest_hook_name(HarnessKind::Codex, "Stop", "echo done"),
            "codex-stop"
        );
    }

    fn found(command: &str, event: &str) -> OutsideHook {
        OutsideHook {
            key: String::new(),
            kind: HarnessKind::ClaudeCode,
            config: "~/.claude/settings.json".into(),
            event: event.into(),
            matcher: Some("Bash".into()),
            command: command.into(),
            timeout: Some(10),
            owner: HookOwner::Owner,
            mixtape_event: mixtape_event(event),
            name: "x".into(),
            kept: false,
            carry: crate::hook_carry::carry(Path::new("/nonexistent-home"), command),
        }
    }

    #[test]
    fn an_imported_hook_toml_is_a_valid_manifest() {
        let hook = found(
            "python3 \"~/.claude/hooks/a b.py\" --flag='x'",
            "PreToolUse",
        );
        let text = hook_manifest(&hook, "box").unwrap();
        let m: HookManifest = toml::from_str(&text).unwrap();
        assert_eq!(m.event, HookEvent::PreToolUse);
        assert_eq!(m.matcher.as_deref(), Some("Bash"));
        assert_eq!(m.run, HOOK_SCRIPT);
        assert_eq!(m.timeout, Some(10));
        assert_eq!(m.harnesses, Some(vec![HarnessKind::ClaudeCode]));
        assert_eq!(m.replaces.as_deref(), Some(hook.command.as_str()));
        // A quoted `~` isn't expanded by sh, so the command can't be carried anywhere else.
        assert_eq!(m.machines, Some(vec!["box".to_owned()]));
        assert!(hook_script(&hook).starts_with("#!/bin/sh\n"));
        assert!(hook_script(&hook).ends_with("--flag='x'\n"));
        assert!(hook_manifest(&found("x", "Notification"), "box").is_err());
        let plain = hook_manifest(&found("echo done", "Stop"), "box").unwrap();
        assert!(!plain.contains("machines"), "{plain}");
        assert!(found("x", "Notification").blocked().is_some());
        assert!(found("x", "Stop").blocked().is_none());
        assert_eq!(found("x", "Stop").cleanup_notice(), None);
        assert_eq!(found("x", "Stop").project(), None);

        // Tool-owned hook: conservative blocked() keeps auto-return off, while hard_blocked()
        // is None and can_import_with_override() unlocks explicit owner import.
        let mut tool_hook = found("/home/u/.local/share/omarchy/hook.sh", "PreToolUse");
        tool_hook.owner = HookOwner::Tool("omarchy".into());
        assert_eq!(tool_hook.tool_owner(), Some("omarchy"));
        assert_eq!(tool_hook.blocked().as_deref(), Some("Added by omarchy"));
        assert_eq!(tool_hook.hard_blocked(), None);
        assert!(tool_hook.can_import_with_override());

        // Tool-owned hook with a hard block (secret or unsupported event) stays blocked even
        // with explicit override.
        let mut tool_secret = found("my-tool --api-key supersecretvalue12345", "PreToolUse");
        tool_secret.owner = HookOwner::Tool("omarchy".into());
        assert!(tool_secret.hard_blocked().is_some());
        assert!(!tool_secret.can_import_with_override());

        let mut tool_bad_event = found("/home/u/.local/share/omarchy/hook.sh", "Notification");
        tool_bad_event.owner = HookOwner::Tool("omarchy".into());
        assert!(tool_bad_event.hard_blocked().is_some());
        assert!(!tool_bad_event.can_import_with_override());
    }

    #[test]
    fn outside_hook_harness_parity_and_cleanup_notices() {
        let mut ag = found("python3 ~/.gemini/hooks/guard.py", "pre_run_command");
        ag.kind = HarnessKind::Antigravity;
        ag.config = "~/.gemini/config/hooks.json".into();
        ag.matcher = None;
        assert_eq!(ag.mixtape_event, Some(HookEvent::PreToolUse));
        assert_eq!(ag.blocked(), None);
        assert_eq!(ag.cleanup_notice(), None);

        let mut ag_prompt = found("echo hi", "pre_user_prompt");
        ag_prompt.kind = HarnessKind::Antigravity;
        ag_prompt.config = "~/.gemini/config/hooks.json".into();
        assert_eq!(ag_prompt.mixtape_event, Some(HookEvent::UserPrompt));
        assert!(ag_prompt.blocked().is_some());

        let mut gem = found("echo hi", "BeforeTool");
        gem.kind = HarnessKind::Gemini;
        gem.config = "~/.gemini/settings.json".into();
        assert_eq!(gem.mixtape_event, Some(HookEvent::PreToolUse));
        assert_eq!(gem.blocked(), None);
        assert_eq!(gem.cleanup_notice(), None);

        let mut grok = found("echo hi", "PreToolUse");
        grok.kind = HarnessKind::Grok;
        grok.config = "~/.grok/hooks".into();
        assert_eq!(grok.blocked(), None);
        assert!(
            grok.cleanup_notice()
                .as_deref()
                .is_some_and(|n| n.contains("~/.grok/hooks/"))
        );

        let mut copilot = found("echo hi", "preToolUse");
        copilot.kind = HarnessKind::Copilot;
        copilot.config = "~/.copilot/hooks".into();
        assert_eq!(copilot.blocked(), None);
        assert!(
            copilot
                .cleanup_notice()
                .as_deref()
                .is_some_and(|n| n.contains("~/.copilot/hooks/"))
        );

        let mut proj = found("echo hi", "PostToolUse");
        proj.kind = HarnessKind::ClaudeCode;
        proj.config = "shop:.claude/settings.json".into();
        assert_eq!(proj.project(), Some("shop"));
        assert_eq!(
            proj.blocked().as_deref(),
            Some("Belongs to project shop; project hooks stay in their repo")
        );
        assert!(
            proj.cleanup_notice()
                .as_deref()
                .is_some_and(|n| n.contains("shop:.claude/settings.json"))
        );

        // cleanup_notice().is_some() omits `replaces` in hook_manifest so mxtp never deletes
        // an unrelated hand-made global entry.
        for non_replaced in [&grok, &copilot, &proj] {
            let m: HookManifest =
                toml::from_str(&hook_manifest(non_replaced, "box").unwrap()).unwrap();
            assert_eq!(m.replaces, None, "{}", non_replaced.config);
        }
        let mut local = found("echo local", "PreToolUse");
        local.config = "~/.claude/settings.local.json".into();
        let local_m: HookManifest = toml::from_str(&hook_manifest(&local, "box").unwrap()).unwrap();
        assert_eq!(local_m.replaces, None);

        // Zero and > u32::MAX timeouts normalize to None and never emit invalid `timeout = 0`.
        for bad_timeout in [Some(0), Some(u64::from(u32::MAX) + 1), Some(u64::MAX)] {
            let mut h = found("echo hi", "Stop");
            h.matcher = None;
            h.timeout = bad_timeout;
            let text = hook_manifest(&h, "box").unwrap();
            let m: HookManifest = toml::from_str(&text).unwrap();
            assert_eq!(m.timeout, None, "timeout {bad_timeout:?}");
            assert!(
                crate::hook_files::manifest_text(&crate::hook_files::Fields::of(&m)).is_ok(),
                "manifest_text must accept normalized timeout {bad_timeout:?}: {text}"
            );
        }
    }

    #[test]
    fn the_notes_index_keeps_what_is_there() {
        let first = notes_index(None, "shop", "box", &["a.md".into()]);
        assert!(first.contains("- [a.md](a.md) · from box\n"));
        let again = notes_index(
            Some(&first),
            "shop",
            "other",
            &["a.md".into(), "b.md".into()],
        );
        assert!(again.starts_with(&first));
        assert!(again.ends_with("- [b.md](b.md) · from other\n"));
        assert_eq!(again.matches("](a.md)").count(), 1);
    }

    #[cfg(unix)]
    #[test]
    fn read_skill_tree_safe_rejects_symlinked_ancestor_dir() {
        use std::os::unix::fs::symlink;

        let dir = tempfile::tempdir().unwrap();
        let home = dir.path();
        let real_skills = home.join("real-skills/demo");
        fs::create_dir_all(&real_skills).unwrap();
        fs::write(
            real_skills.join("SKILL.md"),
            "---\ndescription: Demo\n---\n",
        )
        .unwrap();
        fs::create_dir_all(home.join(".claude")).unwrap();
        symlink(home.join("real-skills"), home.join(".claude/skills")).unwrap();

        let srcs = Sources {
            home: home.to_path_buf(),
            knowledge: home.join("knowledge"),
            public_skills: None,
            projects: Vec::new(),
        };
        let found = scan_skills_for_machine(&srcs, None, &Rules::default(), &Keep::default(), None);
        let item = found
            .iter()
            .find(|s| s.name == "demo")
            .expect("demo skill found via symlinked ~/.claude/skills");
        assert!(matches!(item.origin, Origin::OwnFolder));
        let err = read_skill_tree_safe(home, item, false).expect_err(
            "read_skill_tree_safe must reject OwnFolder behind symlinked ~/.claude/skills",
        );
        assert!(err.contains("symlink"), "unexpected error: {err}");
    }
}
