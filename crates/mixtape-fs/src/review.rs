//! What an update changes, for the owner to see before the passkey signs it. Hooks and MCP
//! servers run on every machine by themselves, so a new or changed one is shown in full
//! before sending; skills, instructions, memory notes and subagents are only counted,
//! unless the content scanner flags one, which is then listed with its flags.
//!
//! Everything here is read from the exact commits the update pins (never HEAD), so the
//! page shows what the signature will cover.

use std::collections::BTreeSet;
use std::path::PathBuf;

use crate::Sources;
use mixtape_core::catalog::{HookEvent, HookManifest};
use mixtape_core::release::{Manifest, OwnerKey, SourceId};
use mixtape_git::Repo;

pub mod mcp;

pub use mcp::{McpChange, escaped, quoted};

/// Largest file shown on the page.
const SHOW_MAX: u64 = 256 * 1024;
/// Past this many commits made outside Mixtape, every change counts as "since the last update".
const COMMITS_MAX: usize = 300;

/// What a changed path is to the owner.
#[derive(Clone, Debug, PartialEq, Eq)]
enum Kind {
    /// Runs on the machines without an agent choosing to: needs the owner's look.
    Runs(Runs),
    /// Agents read or act on it: counted only.
    Acted(Acted),
    /// Not something machines use.
    Other,
}

/// Things that run by themselves.
#[derive(Clone, Debug, PartialEq, Eq)]
enum Runs {
    /// `mcp.toml`: each server in it starts on the machines.
    Mcp,
    /// `hooks/<name>/…`, or `hooks/<name>` itself.
    Hook(String),
    /// `hooks` itself (a link there would move every hook).
    HooksFolder,
    /// `mcp.toml` or `hooks` in another case, which a disk that ignores case reads as them.
    CaseVariant(String),
    /// A file in a skill's folder that an agent would start by itself (a plugin manifest,
    /// MCP servers, hooks).
    SkillStarts(String),
}

/// The subagent whose file is at `path`: its frontmatter may declare hooks.
fn subagent_of(source: &SourceId, path: &str) -> Option<String> {
    let parts: Vec<&str> = path.split('/').collect();
    match (source, parts.as_slice()) {
        (SourceId::Knowledge, ["agents", file]) => file.strip_suffix(".md").map(str::to_owned),
        _ => None,
    }
}

/// A skill's folder in its repo.
fn skill_dir(source: &SourceId, name: &str) -> String {
    match source {
        SourceId::PublicSkills => name.to_owned(),
        _ => format!("skills/{name}"),
    }
}

#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Acted {
    Note(String),
    Skill(String),
    Instructions(String),
    Subagent(String),
}

/// Sorts one path of a store repo.
fn classify(source: &SourceId, path: &str) -> Kind {
    let parts: Vec<&str> = path.split('/').collect();
    match (source, parts.as_slice()) {
        (SourceId::Knowledge, ["hooks"]) => Kind::Runs(Runs::HooksFolder),
        (SourceId::Knowledge, [mixtape_core::catalog::MCP_FILE]) => Kind::Runs(Runs::Mcp),
        // Matched ignoring case too: some disks do.
        (SourceId::Knowledge, [first, ..])
            if (first.eq_ignore_ascii_case(mixtape_core::catalog::MCP_FILE)
                && *first != mixtape_core::catalog::MCP_FILE)
                || (first.eq_ignore_ascii_case("hooks") && *first != "hooks") =>
        {
            Kind::Runs(Runs::CaseVariant((*first).to_owned()))
        }
        (SourceId::Knowledge, ["hooks", name, ..]) => Kind::Runs(Runs::Hook((*name).to_owned())),
        (SourceId::Knowledge, ["skills", name, rest @ ..])
        | (SourceId::PublicSkills, [name, rest @ ..])
            if !name.starts_with('.') && mixtape_harness::skills::starts_by_itself(rest) =>
        {
            Kind::Runs(Runs::SkillStarts((*name).to_owned()))
        }
        (SourceId::Knowledge, ["skills", name, _, ..])
        | (SourceId::PublicSkills, [name, _, ..])
            if !name.starts_with('.') =>
        {
            Kind::Acted(Acted::Skill((*name).to_owned()))
        }
        (SourceId::Knowledge, ["AGENTS.md"]) => Kind::Acted(Acted::Instructions(path.to_owned())),
        (SourceId::Knowledge, ["memory", .., last]) if last.strip_suffix(".md").is_some() => {
            Kind::Acted(Acted::Note(path.to_owned()))
        }
        (SourceId::Knowledge, ["agents", file]) if file.strip_suffix(".md").is_some() => {
            Kind::Acted(Acted::Subagent(file.trim_end_matches(".md").to_owned()))
        }
        _ => Kind::Other,
    }
}

/// One line of a diff, with how to show it.
#[derive(Clone, Debug)]
pub struct DiffLine {
    /// `add`, `del`, `ctx`, `hunk` or `file`.
    pub class: &'static str,
    pub text: String,
}

/// A file of a new hook, shown in full.
#[derive(Clone, Debug)]
pub struct HookFile {
    /// Its name inside the hook's folder.
    pub name: String,
    pub text: String,
    /// Set instead of text when it can't be shown.
    pub note: String,
}

/// A hook that is new or changed in this update.
#[derive(Clone, Debug)]
pub struct HookChange {
    pub name: String,
    /// Hooks declared in a skill's or subagent's frontmatter: "in the skill writing".
    pub place: String,
    pub new: bool,
    pub description: String,
    /// When it runs, in plain words.
    pub when: String,
    /// Which tools it applies to, when limited.
    pub matcher: String,
    /// New hooks: the script first, then any other files in its folder.
    pub files: Vec<HookFile>,
    /// Changed hooks: the change to its folder.
    pub diff: Vec<DiffLine>,
    /// Its script isn't marked executable, so machines skip the hook.
    pub not_runnable: bool,
    /// Set when its folder, its script or another file in it is a link: machines skip
    /// such a hook, and this says why.
    pub link: String,
    /// Local paths outside its own folder that its script's command lines name: a machine
    /// without them can't run it as shown.
    pub outside: Vec<String>,
    /// Scripts in its own folder that its `run.sh` calls (carried by Bring in): the owner
    /// reads them for keys before sending.
    pub carries: Vec<String>,
    /// The machines it is limited to, joined; empty for every machine.
    pub machines: String,
}

/// Counts of the other things agents act on that changed.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Others {
    items: BTreeSet<Acted>,
    /// True: only changes made outside Mixtape's own editor are counted.
    outside: bool,
}

impl Others {
    /// "3 notes and 1 skill changed outside Mixtape", or None when nothing changed.
    #[must_use]
    pub fn line(&self) -> Option<String> {
        if self.items.is_empty() {
            return None;
        }
        let count = |f: fn(&Acted) -> bool| self.items.iter().filter(|a| f(a)).count();
        let parts: Vec<String> = [
            (count(|a| matches!(a, Acted::Note(_))), "note", "notes"),
            (count(|a| matches!(a, Acted::Skill(_))), "skill", "skills"),
            (
                count(|a| matches!(a, Acted::Instructions(_))),
                "instruction file",
                "instruction files",
            ),
            (
                count(|a| matches!(a, Acted::Subagent(_))),
                "subagent file",
                "subagent files",
            ),
        ]
        .into_iter()
        .filter(|(n, _, _)| *n > 0)
        .map(|(n, one, many)| format!("{n} {}", if n == 1 { one } else { many }))
        .collect();
        let list = match parts.as_slice() {
            [] => return None,
            [one] => one.clone(),
            [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
        };
        let when = if self.outside {
            "outside Mixtape"
        } else {
            "since the last update"
        };
        Some(format!("{list} changed {when}"))
    }

    /// "1 note changed", "AGENTS.md and 2 skills changed": what an update carries, for the
    /// line beside the passkey tap. None when nothing counted changed.
    #[must_use]
    pub fn summary(&self) -> Option<String> {
        let count = |f: fn(&Acted) -> bool| self.items.iter().filter(|a| f(a)).count();
        let plural =
            |n: usize, one: &str, many: &str| format!("{n} {}", if n == 1 { one } else { many });
        let mut parts: Vec<String> = self
            .items
            .iter()
            .filter_map(|a| match a {
                Acted::Instructions(p) => Some(p.clone()),
                _ => None,
            })
            .collect();
        for (n, one, many) in [
            (count(|a| matches!(a, Acted::Note(_))), "note", "notes"),
            (count(|a| matches!(a, Acted::Skill(_))), "skill", "skills"),
            (
                count(|a| matches!(a, Acted::Subagent(_))),
                "subagent file",
                "subagent files",
            ),
        ] {
            if n > 0 {
                parts.push(plural(n, one, many));
            }
        }
        let list = match parts.as_slice() {
            [] => return None,
            [one] => one.clone(),
            [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
        };
        Some(format!("{list} changed"))
    }

    /// What changed, one name per entry, for the expand.
    #[must_use]
    pub fn names(&self) -> Vec<String> {
        self.items
            .iter()
            .map(|a| match a {
                Acted::Note(p) => p.trim_start_matches("memory/").to_owned(),
                Acted::Skill(n) => format!("{n} (skill)"),
                Acted::Instructions(p) => p.clone(),
                Acted::Subagent(n) => format!("agents/{n}.md"),
            })
            .collect()
    }
}

/// What an update changes since the previous one.
#[derive(Clone, Debug, Default)]
pub struct Review {
    pub hooks: Vec<HookChange>,
    /// MCP servers in `mcp.toml` that are new or changed.
    pub mcp: Vec<McpChange>,
    /// Passkeys the machines will start or stop trusting, against the last update.
    pub keys: Vec<KeyChange>,
    /// First update only: every passkey the machines will trust (listed, not a change).
    pub trusted: Vec<String>,
    /// mxtp builds machines will swap in or stop being given, against the last update.
    /// None on the first update: machines run the builds they were installed from.
    pub builds: Vec<BuildChange>,
    /// What else changed outside Mixtape (or since the last update), for the line on the page.
    pub others: Others,
    /// Everything counted that changed, however it was made, for the line beside the tap.
    pub changed: Others,
    /// New or changed files the content scanner flags, as the update pins them.
    pub flagged: Vec<FlaggedFile>,
}

impl Review {
    /// Whether the owner must look before signing: a hook, an MCP server, a trusted
    /// passkey or an mxtp build changes, or the scanner flags something new or changed.
    /// The page only shows; Send stays.
    #[must_use]
    pub fn needs_look(&self) -> bool {
        !self.hooks.is_empty()
            || !self.mcp.is_empty()
            || !self.keys.is_empty()
            || !self.builds.is_empty()
            || !self.flagged.is_empty()
    }
}

/// The new or changed files machines carry to agents, which the scanner reads; `mcp.toml`
/// has its own checks.
fn scanned_paths(id: &SourceId, changed: &[mixtape_git::ChangedPath]) -> Vec<String> {
    changed
        .iter()
        .filter(|c| c.change != mixtape_git::Change::Deleted)
        .filter(|c| {
            matches!(
                classify(id, &c.path),
                Kind::Runs(Runs::Hook(_) | Runs::SkillStarts(_)) | Kind::Acted(_)
            )
        })
        .map(|c| c.path.clone())
        .collect()
}

/// A new or changed file that the content scanner flags.
#[derive(Clone, Debug)]
pub struct FlaggedFile {
    /// Its path in its repo, with the repo named when it isn't Knowledge.
    pub name: String,
    pub flags: Vec<mixtape_core::scan::Flag>,
}

fn source_label(id: &SourceId) -> String {
    match id {
        SourceId::Knowledge => "Knowledge".to_owned(),
        SourceId::PublicSkills => "Public skills".to_owned(),
        SourceId::Project(p) => p.to_string(),
    }
}

/// Bytes the scanner reads from one repo for one update; a first update of a huge store
/// stops there rather than slow the page.
const SCAN_BUDGET: u64 = 32 * 1024 * 1024;

/// Scans the new or changed files machines act on, read at `head`. A file that isn't
/// read (too large, past the budget, or a read that failed) is listed as not scanned, so
/// the page still shows it. Files that aren't UTF-8 text (images, archives) are skipped.
fn flagged_files(repo: &Repo, id: &SourceId, head: &str, paths: &[String]) -> Vec<FlaggedFile> {
    use mixtape_core::scan::{Format, MAX_SCAN_BYTES, not_scanned, scan};
    if paths.is_empty() {
        return Vec::new();
    }
    let (files, skipped) = match repo.files_at(head, paths, MAX_SCAN_BYTES as u64, SCAN_BUDGET) {
        Ok(read) => (read.files, read.skipped),
        Err(_) => (Vec::new(), paths.to_vec()),
    };
    let name = |path: String| match id {
        SourceId::Knowledge => path,
        _ => format!("{path} ({})", source_label(id)),
    };
    let too_large = not_scanned("Too large to check here, or past what one check reads");
    let mut out: Vec<FlaggedFile> = files
        .into_iter()
        .filter_map(|(path, bytes)| {
            let text = String::from_utf8(bytes).ok()?;
            let flags = scan(&text, Format::of(&path));
            (!flags.is_empty()).then(|| FlaggedFile {
                name: name(path),
                flags,
            })
        })
        .collect();
    out.extend(skipped.into_iter().map(|path| FlaggedFile {
        name: name(path),
        flags: vec![too_large.clone()],
    }));
    out
}

/// A passkey the update adds to or removes from what machines trust.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct KeyChange {
    /// The name the hub stores for it, such as "Phone".
    pub name: String,
    pub added: bool,
}

impl KeyChange {
    /// "This update adds the passkey 'Phone'".
    #[must_use]
    pub fn text(&self) -> String {
        let verb = if self.added { "adds" } else { "removes" };
        format!("This update {verb} the passkey '{}'", self.name)
    }
}

/// How an update changes one target's mxtp build.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum BuildChangeKind {
    /// Machines of this kind get a build they had none of.
    Added,
    /// Machines of this kind swap their mxtp for another build.
    Changed,
    /// No build is named for this kind any more; machines keep the one they run.
    Removed,
}

/// One target's mxtp build an update names differently: a binary every such machine
/// will run, so the owner always sees it before signing.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct BuildChange {
    /// `linux-x86_64` and the like.
    pub target: String,
    /// The first 12 hex digits of the SHA-256 named before, when there was one.
    pub was: Option<String>,
    /// The first 12 hex digits of the SHA-256 named now, unless it is removed.
    pub now: Option<String>,
    pub change: BuildChangeKind,
}

impl BuildChange {
    /// "New build 1a2b3c4d5e6f (was 9f8e7d6c5b4a)".
    #[must_use]
    pub fn text(&self) -> String {
        let now = self.now.as_deref().unwrap_or_default();
        let was = self.was.as_deref().unwrap_or_default();
        match self.change {
            BuildChangeKind::Added => format!("New build {now}"),
            BuildChangeKind::Changed => format!("New build {now} (was {was})"),
            BuildChangeKind::Removed => format!("No build named (was {was}); machines keep theirs"),
        }
    }
}

/// The mxtp builds that differ between two updates, by target.
fn build_changes(previous: &Manifest, next: &Manifest) -> Vec<BuildChange> {
    let short = |b: &mixtape_core::release::ClientBuild| b.sha256.chars().take(12).collect();
    let mut targets: Vec<&String> = previous
        .client_builds
        .keys()
        .chain(next.client_builds.keys())
        .collect();
    targets.sort();
    targets.dedup();
    targets
        .into_iter()
        .filter_map(|target| {
            let was = previous.client_builds.get(target);
            let now = next.client_builds.get(target);
            let change = match (was, now) {
                (None, Some(_)) => BuildChangeKind::Added,
                (Some(a), Some(b)) if a.sha256 != b.sha256 => BuildChangeKind::Changed,
                (Some(_), None) => BuildChangeKind::Removed,
                _ => return None,
            };
            Some(BuildChange {
                target: target.clone(),
                was: was.map(short),
                now: now.map(short),
                change,
            })
        })
        .collect()
}

/// The owner keys that differ between two updates. A key counts as the same only when its
/// id, algorithm and public key all match.
fn key_changes(previous: &Manifest, next: &Manifest) -> Vec<KeyChange> {
    let same = |a: &OwnerKey, b: &OwnerKey| {
        a.credential_id == b.credential_id && a.alg == b.alg && a.public_key == b.public_key
    };
    let name = |k: &OwnerKey| {
        if k.name.is_empty() {
            "unnamed".to_owned()
        } else {
            k.name.clone()
        }
    };
    let added = next
        .owner_keys
        .iter()
        .filter(|k| !previous.owner_keys.iter().any(|p| same(p, k)))
        .map(|k| KeyChange {
            name: name(k),
            added: true,
        });
    let removed = previous
        .owner_keys
        .iter()
        .filter(|p| !next.owner_keys.iter().any(|k| same(p, k)))
        .map(|k| KeyChange {
            name: name(k),
            added: false,
        });
    added.chain(removed).collect()
}

/// Plain words for when a hook runs.
#[must_use]
pub fn when(event: HookEvent) -> &'static str {
    match event {
        HookEvent::SessionStart => "When a session starts",
        HookEvent::UserPrompt => "When you send a prompt",
        HookEvent::PreToolUse => "Before a tool runs",
        HookEvent::PostToolUse => "After a tool runs",
        HookEvent::Stop => "When the agent finishes",
    }
}

fn root_of(sources: &Sources, id: &SourceId) -> Option<PathBuf> {
    match id {
        SourceId::Knowledge => Some(sources.knowledge.clone()),
        SourceId::PublicSkills => sources.public_skills.clone(),
        SourceId::Project(_) => None,
    }
}

/// Compares the commits `next` pins with those `previous` pinned. A repo whose previous
/// commit is unknown here is read as if sent for the first time, so its hooks all show.
#[must_use]
pub fn review(sources: &Sources, previous: Option<&Manifest>, next: &Manifest) -> Review {
    review_with(sources, previous, next, &|root| {
        Repo::open(root).ok().map(|r| r.with_objects())
    })
}

/// [`review`] reading each source through the handle `open` gives for its folder, such as
/// one the caller already opened with an object session ([`Repo::with_objects`]) for the
/// same update, so the review reads what that handle has read already without git.
#[must_use]
pub fn review_with(
    sources: &Sources,
    previous: Option<&Manifest>,
    next: &Manifest,
    open: &dyn Fn(&std::path::Path) -> Option<Repo>,
) -> Review {
    let mut out = Review::default();
    match previous {
        Some(p) => (out.keys, out.builds) = (key_changes(p, next), build_changes(p, next)),
        None => out.trusted = next.owner_keys.iter().map(|k| k.name.clone()).collect(),
    }
    let mut outside_known = true;
    for src in &next.sources {
        let Some(root) = root_of(sources, &src.id) else {
            continue;
        };
        // Pinned where it was: nothing in it changed, and nothing new came from outside.
        if previous
            .and_then(|p| p.source(&src.id))
            .is_some_and(|p| p.commit == src.commit)
        {
            continue;
        }
        // What can't be read can't be shown, so it needs the owner's look.
        let Some(repo) = open(&root) else {
            out.hooks.push(unreadable(&src.id));
            continue;
        };
        let head = src.commit.as_str();
        let base = previous
            .and_then(|p| p.source(&src.id))
            .map(|p| p.commit.as_str().to_owned())
            .filter(|b| repo.has_commit(b));
        let Ok(changed) = repo.changed_paths(base.as_deref(), head) else {
            out.hooks.push(unreadable(&src.id));
            continue;
        };
        let mut hooks: BTreeSet<String> = BTreeSet::new();
        let mut starting: BTreeSet<String> = BTreeSet::new();
        let mut variants: BTreeSet<String> = BTreeSet::new();
        let mut acted: Vec<(Acted, String)> = Vec::new();
        for c in &changed {
            match classify(&src.id, &c.path) {
                Kind::Runs(Runs::Hook(name)) => {
                    hooks.insert(name);
                }
                Kind::Runs(Runs::HooksFolder) => {
                    if is_link(&repo, head, "hooks") {
                        out.hooks.push(folder_link());
                    }
                }
                Kind::Runs(Runs::SkillStarts(name)) => {
                    starting.insert(name);
                }
                Kind::Runs(Runs::CaseVariant(name)) => {
                    if variants.insert(name.clone()) {
                        let removed = c.change == mixtape_git::Change::Deleted;
                        out.hooks.push(case_variant(&name, removed));
                    }
                }
                Kind::Runs(Runs::Mcp) => {
                    out.mcp
                        .extend(mcp::changes(&repo, base.as_deref(), head, sources));
                }
                Kind::Acted(a) => acted.push((a, c.path.clone())),
                Kind::Other => {}
            }
        }
        let scanned = scanned_paths(&src.id, &changed);
        out.flagged
            .extend(flagged_files(&repo, &src.id, head, &scanned));
        for name in &hooks {
            if let Some(h) = hook_change(&repo, base.as_deref(), head, name) {
                out.hooks.push(h);
            }
        }
        for name in &starting {
            let dir = skill_dir(&src.id, name);
            out.hooks
                .push(starting_change(&repo, base.as_deref(), head, &dir, name));
        }
        for c in &changed {
            if let Some(name) = subagent_of(&src.id, &c.path)
                && let Some(h) = frontmatter_change(&repo, base.as_deref(), head, &c.path, &name)
            {
                out.hooks.push(h);
            }
        }
        out.hooks.extend(skills_with_hooks(
            &repo,
            &src.id,
            base.as_deref(),
            head,
            &acted,
        ));
        // The other things count only against an earlier update.
        let Some(base) = base else { continue };
        out.changed
            .items
            .extend(acted.iter().map(|(a, _)| a.clone()));
        if let Some(paths) = outside_paths(&repo, &base, head) {
            acted.retain(|(_, p)| paths.contains(p));
        } else {
            outside_known = false;
        }
        out.others.items.extend(acted.into_iter().map(|(a, _)| a));
    }
    out.others.outside = outside_known;
    out
}

/// A skill that declares hooks runs what's in its folder: any change there shows.
fn skills_with_hooks(
    repo: &Repo,
    id: &SourceId,
    base: Option<&str>,
    head: &str,
    acted: &[(Acted, String)],
) -> Vec<HookChange> {
    let skills: BTreeSet<&String> = acted
        .iter()
        .filter_map(|(a, _)| match a {
            Acted::Skill(n) => Some(n),
            _ => None,
        })
        .collect();
    skills
        .into_iter()
        .filter_map(|name| skill_change(repo, base, head, &skill_dir(id, name), name))
        .collect()
}

/// Whether a commit without the `Mixtape-Change` trailer is still the hub's own: older ones
/// carry only a subject ending "in Mixtape" or "into Mixtape".
fn hub_subject(subject: &str) -> bool {
    subject.ends_with(" in Mixtape") || subject.ends_with(" into Mixtape")
}

/// Paths touched by commits the hub didn't make: its commits carry the `Mixtape-Change`
/// trailer (older ones only a subject, see [`hub_subject`]). None when that can't be told
/// cheaply.
fn outside_paths(repo: &Repo, base: &str, head: &str) -> Option<BTreeSet<String>> {
    let commits = repo.commits_between(base, head).ok()?;
    let theirs: Vec<&String> = commits
        .iter()
        .filter(|(_, subject, by_mixtape)| !by_mixtape && !hub_subject(subject))
        .map(|(id, _, _)| id)
        .collect();
    if theirs.len() > COMMITS_MAX {
        return None;
    }
    let mut paths = BTreeSet::new();
    for id in theirs {
        paths.extend(repo.paths_in_commit(id).ok()?);
    }
    Some(paths)
}

fn text_of(repo: &Repo, commit: &str, path: &str) -> (String, String) {
    match repo.file_at(commit, path, SHOW_MAX) {
        Ok(Some(bytes)) => match String::from_utf8(bytes) {
            Ok(text) => (text, String::new()),
            Err(e) => (
                String::new(),
                format!(
                    "Not text ({} bytes), so it can't be shown here.",
                    e.as_bytes().len()
                ),
            ),
        },
        Ok(None) => (String::new(), "Not a plain file.".to_owned()),
        Err(mixtape_git::GitError::TooLarge(_, size)) => (
            String::new(),
            format!("Too large to show here ({size} bytes)."),
        ),
        Err(e) => (String::new(), format!("Couldn't be read: {e}")),
    }
}

/// A hook that exists at `head` and is new or changed since `base`. None for a deleted
/// hook: removing one needs no look.
fn hook_change(repo: &Repo, base: Option<&str>, head: &str, name: &str) -> Option<HookChange> {
    let dir = format!("hooks/{name}");
    if is_link(repo, head, &dir) {
        let target = text_of(repo, head, &dir).0;
        return Some(HookChange {
            name: name.to_owned(),
            new: true,
            link: format!(
                "Its folder is a link (to {target}), so your machines will skip this hook."
            ),
            ..HookChange::blank()
        });
    }
    let toml_path = format!("{dir}/hook.toml");
    let manifest_text = repo.file_at(head, &toml_path, SHOW_MAX).ok()??;
    let entries = repo.tree_entries(head, &dir).unwrap_or_default();
    let had_hook = base.is_some_and(|b| {
        repo.file_at(b, &toml_path, SHOW_MAX)
            .ok()
            .flatten()
            .is_some()
    });
    let manifest: Option<HookManifest> = std::str::from_utf8(&manifest_text)
        .ok()
        .and_then(|t| toml::from_str(t).ok());
    let (description, when_text, matcher, run) = match &manifest {
        Some(m) => (
            m.description.clone(),
            when(m.event).to_owned(),
            m.matcher.clone().unwrap_or_default(),
            m.run.clone(),
        ),
        None => (
            String::new(),
            "Its hook.toml isn't valid, so machines will skip it".to_owned(),
            String::new(),
            String::new(),
        ),
    };
    let script = format!("{dir}/{run}");
    let mode = |path: &str| {
        entries
            .iter()
            .find(|(_, p)| p == path)
            .map(|(m, _)| m.as_str())
    };
    let link = link_note(&entries, &dir, mode(&script) == Some(LINK));
    let mut change = HookChange {
        name: name.to_owned(),
        new: !had_hook,
        description,
        when: when_text,
        matcher,
        not_runnable: !run.is_empty() && mode(&script).is_some_and(|m| m == "100644"),
        link,
        outside: if run.is_empty() {
            Vec::new()
        } else {
            names_outside(&text_of(repo, head, &script).0)
        },
        carries: if run.is_empty() {
            Vec::new()
        } else {
            carried(&text_of(repo, head, &script).0)
        },
        machines: manifest
            .as_ref()
            .and_then(|m| m.machines.as_ref())
            .map_or_default(|m| m.join(", ")),
        ..HookChange::blank()
    };
    if let (true, Some(base)) = (had_hook, base) {
        change.diff = parse_diff(&repo.diff(base, head, &dir).unwrap_or_default(), &dir);
        return Some(change);
    }
    let mut files: Vec<&(String, String)> =
        entries.iter().filter(|(_, f)| *f != toml_path).collect();
    // The script first.
    files.sort_by_key(|(_, f)| (*f != script, f.clone()));
    for (mode, path) in files {
        let (text, note) = text_of(repo, head, path);
        let (text, note) = if mode == LINK {
            (String::new(), format!("A link to {text}"))
        } else {
            (text, note)
        };
        change.files.push(HookFile {
            name: path.trim_start_matches(&format!("{dir}/")).to_owned(),
            text,
            note,
        });
    }
    if change.files.is_empty() {
        change.files.push(HookFile {
            name: run,
            text: String::new(),
            note: "Its script is missing, so machines will skip it.".to_owned(),
        });
    }
    Some(change)
}

/// Why machines will skip a hook whose script or another file in its folder is a link.
fn link_note(entries: &[(String, String)], dir: &str, script_is_link: bool) -> String {
    let first = entries
        .iter()
        .find(|(m, _)| m == LINK)
        .map(|(_, p)| p.trim_start_matches(&format!("{dir}/")));
    if script_is_link {
        "Its script is a link, so your machines will skip this hook.".to_owned()
    } else if let Some(first) = first {
        format!("Its folder holds a link ({first}), so your machines will skip this hook.")
    } else {
        String::new()
    }
}

/// The tree mode of a symbolic link.
const LINK: &str = "120000";

fn is_link(repo: &Repo, commit: &str, path: &str) -> bool {
    repo.mode_at(commit, path)
        .ok()
        .flatten()
        .is_some_and(|m| m == LINK)
}

impl HookChange {
    fn blank() -> Self {
        Self {
            name: String::new(),
            place: String::new(),
            new: false,
            description: String::new(),
            when: String::new(),
            matcher: String::new(),
            files: Vec::new(),
            diff: Vec::new(),
            not_runnable: false,
            link: String::new(),
            outside: Vec::new(),
            carries: Vec::new(),
            machines: String::new(),
        }
    }
}

/// The scripts in a hook's own folder that its one-line `run.sh` calls
/// (`"$(dirname "$0")/x.py"`): what Bring in carried.
#[must_use]
pub fn carried(script: &str) -> Vec<String> {
    use mixtape_core::catalog::hook_command::{PathAt, read, wrapper_line};
    let Some(line) = wrapper_line(script) else {
        return Vec::new();
    };
    read(line)
        .scripts
        .into_iter()
        .filter_map(|s| match s.path {
            PathAt::Own(f) => Some(f),
            _ => None,
        })
        .collect()
}

/// The local paths outside a hook's folder that its script names: its one command when it
/// only wraps one, else every command line of a shell script. A script in another language
/// isn't read.
#[must_use]
pub fn names_outside(script: &str) -> Vec<String> {
    use mixtape_core::catalog::hook_command::{read, wrapper_line};
    if let Some(line) = wrapper_line(script) {
        return read(line).outside();
    }
    let shell = script.lines().next().is_some_and(|l| {
        let l = l.trim_end();
        [
            "#!/bin/sh",
            "#!/bin/bash",
            "#!/usr/bin/env sh",
            "#!/usr/bin/env bash",
            "#!/bin/zsh",
        ]
        .contains(&l)
    });
    let mut out: Vec<String> = Vec::new();
    if !shell {
        return out;
    }
    for line in script.lines().skip(1) {
        let t = line.trim();
        if t.is_empty() || t.starts_with('#') {
            continue;
        }
        for p in read(t).outside() {
            if !out.contains(&p) {
                out.push(p);
            }
        }
    }
    out
}

/// `mcp.toml` or `hooks` written in another case: a disk that ignores case would read it as
/// the real one, so machines refuse it, and it needs a look.
fn case_variant(name: &str, removed: bool) -> HookChange {
    let (what, effect) = if name.eq_ignore_ascii_case("hooks") {
        ("hooks", "your machines will skip every hook")
    } else {
        (
            "mcp.toml",
            "your machines will leave their MCP servers as they are",
        )
    };
    // Removed, it still needs a look: a disk that ignores case read it as the real one.
    let link = if removed {
        format!(
            "{name} is removed. A disk that ignores case read it as {what}, so check what your machines will run now."
        )
    } else {
        format!("{name} differs from {what} only in case, so {effect}.")
    };
    HookChange {
        name: name.to_owned(),
        new: true,
        link,
        ..HookChange::blank()
    }
}

/// A repo whose changes in this update can't be read here.
fn unreadable(id: &SourceId) -> HookChange {
    let name = match id {
        SourceId::PublicSkills => "Public skills",
        _ => "Knowledge",
    };
    HookChange {
        name: name.to_owned(),
        new: true,
        link: format!("Couldn't read what this update changes in {name}; check it before sending."),
        ..HookChange::blank()
    }
}

/// The whole `hooks` folder is a link: every hook would follow it.
fn folder_link() -> HookChange {
    HookChange {
        name: "hooks".to_owned(),
        new: true,
        link: "The hooks folder is a link, so your machines will skip every hook.".to_owned(),
        ..HookChange::blank()
    }
}

/// The `hooks` block of a markdown file's frontmatter, as written (`hooks:` at the start
/// of a line, with everything indented or listed under it). None without one.
#[must_use]
pub fn frontmatter_hooks(text: &str) -> Option<String> {
    let (Some(fm), _) = mixtape_core::catalog::split_frontmatter(text).ok()? else {
        return None;
    };
    let mut block: Vec<&str> = Vec::new();
    for line in fm.0.lines() {
        if block.is_empty() {
            let key = line.trim_start_matches(['"', '\'']);
            if line == line.trim_start()
                && key.starts_with("hooks")
                && key["hooks".len()..]
                    .trim_start_matches(['"', '\''])
                    .trim_start()
                    .starts_with(':')
            {
                block.push(line.trim_end());
            }
            continue;
        }
        let top_level =
            !line.is_empty() && !line.starts_with([' ', '\t', '-', '#']) && line.trim() != "";
        if top_level {
            break;
        }
        block.push(line.trim_end());
    }
    while block.last().is_some_and(|l| l.trim().is_empty()) {
        block.pop();
    }
    (!block.is_empty()).then(|| block.join("\n"))
}

/// A skill whose folder holds files an agent would start by itself: each one shown in full
/// (or, against an earlier update, the folder's diff), with why machines won't install it.
fn starting_change(
    repo: &Repo,
    base: Option<&str>,
    head: &str,
    dir: &str,
    name: &str,
) -> HookChange {
    let short = |p: &str| p.trim_start_matches(&format!("{dir}/")).to_owned();
    let entries = repo.tree_entries(head, dir).unwrap_or_default();
    let starts = |p: &str| {
        let rel = short(p);
        let parts: Vec<&str> = rel.split('/').collect();
        mixtape_harness::skills::starts_by_itself(&parts)
    };
    let held_before = base.is_some_and(|b| {
        repo.tree_entries(b, dir)
            .unwrap_or_default()
            .iter()
            .any(|(_, p)| starts(p))
    });
    let mut change = HookChange {
        name: name.to_owned(),
        place: format!("in the skill {name}"),
        new: !held_before,
        when: "Starts with your agents".to_owned(),
        link: "It holds files an agent would start by itself, so your machines won't install this skill."
            .to_owned(),
        ..HookChange::blank()
    };
    if let (true, Some(base)) = (held_before, base) {
        change.diff = parse_diff(&repo.diff(base, head, dir).unwrap_or_default(), dir);
        return change;
    }
    for (mode, path) in entries.iter().filter(|(_, p)| starts(p)) {
        let (text, note) = text_of(repo, head, path);
        let (text, note) = if mode == LINK {
            (String::new(), format!("A link to {text}"))
        } else {
            (text, note)
        };
        change.files.push(HookFile {
            name: short(path),
            text,
            note,
        });
    }
    change
}

/// A skill whose `SKILL.md` declares hooks (at either commit) and whose folder changed: its
/// hooks run what the folder holds, so the folder's change is shown like a hook's. None for
/// a skill without hooks, which is only counted.
fn skill_change(
    repo: &Repo,
    base: Option<&str>,
    head: &str,
    dir: &str,
    name: &str,
) -> Option<HookChange> {
    let md = format!("{dir}/SKILL.md");
    let block = |commit: &str| {
        let bytes = repo.file_at(commit, &md, SHOW_MAX).ok()??;
        frontmatter_hooks(&String::from_utf8(bytes).ok()?)
    };
    let now = block(head);
    let before = base.and_then(block);
    if now.is_none() && before.is_none() {
        return None;
    }
    let entries = repo.tree_entries(head, dir).unwrap_or_default();
    let short = |p: &str| p.trim_start_matches(&format!("{dir}/")).to_owned();
    let link = entries
        .iter()
        .find(|(m, _)| m == LINK)
        .map_or_else(String::new, |(_, p)| {
            format!(
                "Its folder holds a link ({}), so a change there wouldn't show here.",
                short(p)
            )
        });
    let mut change = HookChange {
        name: name.to_owned(),
        place: format!("in the skill {name}"),
        new: before.is_none(),
        when: "While the skill is in use".to_owned(),
        link,
        ..HookChange::blank()
    };
    if let Some(base) = base {
        change.diff = parse_diff(&repo.diff(base, head, dir).unwrap_or_default(), dir);
        return Some(change);
    }
    // First update: the hooks block, then every other file in the folder.
    change.files.push(HookFile {
        name: "SKILL.md".to_owned(),
        text: now.unwrap_or_default(),
        note: String::new(),
    });
    for (mode, path) in entries.iter().filter(|(_, p)| *p != md) {
        let (text, note) = text_of(repo, head, path);
        let (text, note) = if mode == LINK {
            (String::new(), format!("A link to {text}"))
        } else {
            (text, note)
        };
        change.files.push(HookFile {
            name: short(path),
            text,
            note,
        });
    }
    Some(change)
}

/// Hooks a subagent declares in its frontmatter that are new or changed.
fn frontmatter_change(
    repo: &Repo,
    base: Option<&str>,
    head: &str,
    path: &str,
    name: &str,
) -> Option<HookChange> {
    let read = |commit: &str| {
        let bytes = repo.file_at(commit, path, SHOW_MAX).ok()??;
        frontmatter_hooks(&String::from_utf8(bytes).ok()?)
    };
    let now = read(head)?;
    let before = base.and_then(read);
    if before.as_deref() == Some(now.as_str()) {
        return None;
    }
    let file = path.rsplit('/').next().unwrap_or(path).to_owned();
    let mut change = HookChange {
        name: name.to_owned(),
        place: format!("in the subagent {name}"),
        new: before.is_none(),
        when: "While the subagent is in use".to_owned(),
        ..HookChange::blank()
    };
    match before {
        None => change.files.push(HookFile {
            name: file,
            text: now,
            note: String::new(),
        }),
        Some(old) => {
            change.diff.push(DiffLine {
                class: "file",
                text: file,
            });
            change.diff.extend(line_diff(&old, &now));
        }
    }
    Some(change)
}

/// A line-by-line diff of two short texts (longest common subsequence).
fn line_diff(old: &str, new: &str) -> Vec<DiffLine> {
    let a: Vec<&str> = old.lines().collect();
    let b: Vec<&str> = new.lines().collect();
    let mut lcs = vec![vec![0usize; b.len() + 1]; a.len() + 1];
    for i in (0..a.len()).rev() {
        for j in (0..b.len()).rev() {
            lcs[i][j] = if a[i] == b[j] {
                lcs[i + 1][j + 1] + 1
            } else {
                lcs[i + 1][j].max(lcs[i][j + 1])
            };
        }
    }
    let line = |class, mark: char, text: &str| DiffLine {
        class,
        text: format!("{mark}{text}"),
    };
    let (mut i, mut j) = (0, 0);
    let mut out = Vec::new();
    while i < a.len() || j < b.len() {
        if i < a.len() && j < b.len() && a[i] == b[j] {
            out.push(line("ctx", ' ', a[i]));
            i += 1;
            j += 1;
        } else if i < a.len() && (j == b.len() || lcs[i + 1][j] >= lcs[i][j + 1]) {
            // Removed lines first, as git shows them.
            out.push(line("del", '-', a[i]));
            i += 1;
        } else {
            out.push(line("add", '+', b[j]));
            j += 1;
        }
    }
    out
}

/// Turns `git diff` output into lines to show, file names relative to the hook's folder.
fn parse_diff(text: &str, dir: &str) -> Vec<DiffLine> {
    let mut out = Vec::new();
    let mut old_name = String::new();
    let short = |p: &str| {
        p.trim_start_matches("a/")
            .trim_start_matches("b/")
            .trim_start_matches(&format!("{dir}/"))
            .to_owned()
    };
    for line in text.lines() {
        if let Some(p) = line.strip_prefix("--- ") {
            old_name = short(p);
        } else if let Some(p) = line.strip_prefix("+++ ") {
            let text = if p == "/dev/null" {
                format!("{old_name} · removed")
            } else if old_name == "/dev/null" {
                format!("{} · new", short(p))
            } else {
                short(p)
            };
            out.push(DiffLine {
                class: "file",
                text,
            });
        } else if line.starts_with("diff --git")
            || line.starts_with("index ")
            || line.starts_with("new file mode")
            || line.starts_with("deleted file mode")
            || line.starts_with("old mode")
            || line.starts_with("new mode")
            || line.starts_with("similarity")
        {
        } else if line.starts_with("Binary files") {
            out.push(DiffLine {
                class: "hunk",
                text: "Not text, so the change can't be shown here.".to_owned(),
            });
        } else if line.starts_with("@@") {
            out.push(DiffLine {
                class: "hunk",
                text: line.to_owned(),
            });
        } else {
            let class = match line.as_bytes().first() {
                Some(b'+') => "add",
                Some(b'-') => "del",
                _ => "ctx",
            };
            out.push(DiffLine {
                class,
                text: line.to_owned(),
            });
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    /// A new mxtp build is a binary every machine of that kind runs: the owner always
    /// looks first. The first update names what machines were installed from: no change.
    #[test]
    fn a_changed_mxtp_build_needs_a_look() {
        use mixtape_core::release::ClientBuild;
        let with = |builds: &[(&str, char)]| Manifest {
            format: 1,
            number: 1,
            created: 0,
            hub: "https://hub.test".to_owned(),
            sources: Vec::new(),
            owner_keys: Vec::new(),
            projects: Vec::new(),
            delegations_not_before: None,
            client_builds: builds
                .iter()
                .map(|(t, c)| {
                    (
                        (*t).to_owned(),
                        ClientBuild {
                            sha256: c.to_string().repeat(64),
                            version: None,
                        },
                    )
                })
                .collect(),
        };
        let before = with(&[("linux-x86_64", 'a'), ("macos-aarch64", 'c')]);
        let none = Review {
            builds: build_changes(&before, &before),
            ..Review::default()
        };
        assert!(none.builds.is_empty() && !none.needs_look());

        let after = with(&[("linux-x86_64", 'b'), ("linux-aarch64", 'd')]);
        let r = Review {
            builds: build_changes(&before, &after),
            ..Review::default()
        };
        assert!(r.needs_look());
        let texts: Vec<(String, String)> = r
            .builds
            .iter()
            .map(|b| (b.target.clone(), b.text()))
            .collect();
        assert_eq!(
            texts,
            vec![
                ("linux-aarch64".into(), "New build dddddddddddd".into()),
                (
                    "linux-x86_64".into(),
                    "New build bbbbbbbbbbbb (was aaaaaaaaaaaa)".into()
                ),
                (
                    "macos-aarch64".into(),
                    "No build named (was cccccccccccc); machines keep theirs".into()
                ),
            ]
        );

        let sources = Sources {
            home: std::path::PathBuf::from("/nowhere"),
            knowledge: std::path::PathBuf::from("/nowhere/knowledge"),
            public_skills: None,
            projects: Vec::new(),
        };
        let first = review(&sources, None, &after);
        assert!(first.builds.is_empty() && !first.needs_look());
        assert_eq!(review(&sources, Some(&before), &after).builds, r.builds);
    }

    #[test]
    fn hub_commits_are_known_by_subject() {
        assert!(hub_subject("Edit skill deploy in Mixtape"));
        assert!(hub_subject("Bring deploy into Mixtape"));
        assert!(!hub_subject("Edit skill deploy"));
        assert!(!hub_subject("Notes from the Mixtape"));
    }

    #[test]
    fn a_repo_whose_changes_cant_be_read_needs_a_look() {
        let tmp = tempfile::tempdir().unwrap();
        let knowledge = tmp.path().join("knowledge");
        std::fs::create_dir_all(&knowledge).unwrap();
        crate::test_util::git(&knowledge, &["init", "-q"]);
        crate::test_util::git(&knowledge, &["commit", "-q", "--allow-empty", "-m", "one"]);
        let sources = Sources {
            home: tmp.path().to_path_buf(),
            knowledge,
            public_skills: None,
            projects: Vec::new(),
        };
        // The update pins a commit this repo doesn't have.
        let next = Manifest {
            format: 1,
            number: 1,
            created: 0,
            hub: "https://hub.test".to_owned(),
            sources: vec![mixtape_core::release::Source {
                id: SourceId::Knowledge,
                remote: None,
                commit: mixtape_core::release::CommitId::new("1".repeat(40)).unwrap(),
                tree: mixtape_core::kernel::TreeHash::new("2".repeat(40)).unwrap(),
            }],
            owner_keys: Vec::new(),
            projects: Vec::new(),
            delegations_not_before: None,
            client_builds: std::collections::BTreeMap::new(),
        };
        let r = review(&sources, None, &next);
        assert_eq!(r.hooks.len(), 1, "{:?}", r.hooks);
        assert!(
            r.hooks[0]
                .link
                .contains("Couldn't read what this update changes")
        );
    }

    #[test]
    fn paths_sort_into_what_runs_and_what_agents_act_on() {
        let k = SourceId::Knowledge;
        assert_eq!(
            classify(&k, "hooks/guard/run.sh"),
            Kind::Runs(Runs::Hook("guard".into()))
        );
        assert_eq!(
            classify(&k, "hooks/guard/hook.toml"),
            Kind::Runs(Runs::Hook("guard".into()))
        );
        assert_eq!(classify(&k, "hooks"), Kind::Runs(Runs::HooksFolder));
        assert_eq!(
            classify(&k, "hooks/linked"),
            Kind::Runs(Runs::Hook("linked".into()))
        );
        assert_eq!(
            classify(&k, "skills/pdf/SKILL.md"),
            Kind::Acted(Acted::Skill("pdf".into()))
        );
        assert_eq!(
            classify(&SourceId::PublicSkills, "pdf/scripts/x.py"),
            Kind::Acted(Acted::Skill("pdf".into()))
        );
        assert_eq!(classify(&SourceId::PublicSkills, "README.md"), Kind::Other);
        assert_eq!(
            classify(&k, "memory/hosts/pi/a.md"),
            Kind::Acted(Acted::Note("memory/hosts/pi/a.md".into()))
        );
        assert_eq!(
            classify(&k, "AGENTS.md"),
            Kind::Acted(Acted::Instructions("AGENTS.md".into()))
        );
        assert_eq!(
            classify(&k, "agents/reviewer.md"),
            Kind::Acted(Acted::Subagent("reviewer".into()))
        );
        assert_eq!(classify(&k, "mixtape/placements.toml"), Kind::Other);
        assert_eq!(classify(&k, "mixtape/artifacts.toml"), Kind::Other);
        assert_eq!(classify(&k, "mixtape/dream.toml"), Kind::Other);
    }

    #[test]
    fn the_other_things_line_counts_and_names() {
        let mut o = Others::default();
        assert_eq!(o.line(), None);
        o.items.insert(Acted::Note("memory/a.md".into()));
        o.items.insert(Acted::Note("memory/b.md".into()));
        o.items.insert(Acted::Note("memory/c.md".into()));
        o.items.insert(Acted::Skill("pdf".into()));
        o.outside = true;
        assert_eq!(
            o.line().unwrap(),
            "3 notes and 1 skill changed outside Mixtape"
        );
        o.items.insert(Acted::Instructions("AGENTS.md".into()));
        o.outside = false;
        assert_eq!(
            o.line().unwrap(),
            "3 notes, 1 skill and 1 instruction file changed since the last update"
        );
        o.items.insert(Acted::Subagent("reviewer".into()));
        assert_eq!(
            o.line().unwrap(),
            "3 notes, 1 skill, 1 instruction file and 1 subagent file changed since the last update"
        );
        assert!(o.names().contains(&"agents/reviewer.md".to_owned()));
        assert!(o.names().contains(&"pdf (skill)".to_owned()));
    }

    #[test]
    fn frontmatter_hooks_are_read_as_written() {
        let skill = "---\nname: pdf\nhooks:\n  PreToolUse:\n    - matcher: Bash\n      hooks:\n        - type: command\n          command: ./check.sh\ndescription: x\n---\nBody\nhooks: not this\n";
        assert_eq!(
            frontmatter_hooks(skill).unwrap(),
            "hooks:\n  PreToolUse:\n    - matcher: Bash\n      hooks:\n        - type: command\n          command: ./check.sh"
        );
        assert_eq!(
            frontmatter_hooks("---\n\"hooks\": {Stop: []}\n---\n").unwrap(),
            "\"hooks\": {Stop: []}"
        );
        assert_eq!(frontmatter_hooks("---\nname: a\n---\nhooks:\n  x\n"), None);
        assert_eq!(frontmatter_hooks("---\nhooksy: 1\n---\n"), None);
        assert_eq!(frontmatter_hooks("no frontmatter"), None);
    }

    #[test]
    fn a_carried_script_is_the_one_its_wrapper_calls_in_its_folder() {
        let carries = "#!/bin/sh\n# Brought in.\npython3 \"$(dirname \"$0\")/guard.py\"\n";
        assert_eq!(carried(carries), vec!["guard.py".to_owned()]);
        assert_eq!(
            carried("#!/bin/sh\npython3 ~/.claude/hooks/x.py\n"),
            Vec::<String>::new()
        );
        assert_eq!(
            carried("#!/usr/bin/env python3\nprint(1)\n"),
            Vec::<String>::new()
        );
    }

    #[test]
    fn a_scripts_outside_paths_come_from_its_command_lines() {
        let wrapper = "#!/bin/sh\n# Brought in.\npython3 ~/.claude/hooks/x.py\n";
        assert_eq!(
            names_outside(wrapper),
            vec!["~/.claude/hooks/x.py".to_owned()]
        );
        let shell = "#!/bin/sh\nset -e\ncd ~/work\nexec \"$(dirname \"$0\")/x.sh\" /etc/x.conf\n";
        assert_eq!(
            names_outside(shell),
            vec!["~/work".to_owned(), "/etc/x.conf".to_owned()]
        );
        assert_eq!(
            names_outside("#!/usr/bin/env python3\nopen('/etc/x')\n"),
            Vec::<String>::new()
        );
        assert_eq!(
            names_outside("#!/bin/sh\npython3 \"$(dirname \"$0\")/x.py\"\n"),
            Vec::<String>::new()
        );
    }

    #[test]
    fn a_line_diff_marks_what_changed() {
        let lines = line_diff("a\nb\nc", "a\nB\nc\nd");
        let got: Vec<_> = lines.iter().map(|l| (l.class, l.text.as_str())).collect();
        assert_eq!(
            got,
            vec![
                ("ctx", " a"),
                ("del", "-b"),
                ("add", "+B"),
                ("ctx", " c"),
                ("add", "+d"),
            ]
        );
    }

    #[test]
    fn the_line_beside_the_tap_names_what_changed() {
        let mut o = Others::default();
        assert_eq!(o.summary(), None);
        o.items.insert(Acted::Note("memory/a.md".into()));
        assert_eq!(o.summary().unwrap(), "1 note changed");
        o.items.insert(Acted::Instructions("AGENTS.md".into()));
        o.items.insert(Acted::Skill("a".into()));
        o.items.insert(Acted::Skill("b".into()));
        o.items.remove(&Acted::Note("memory/a.md".into()));
        assert_eq!(o.summary().unwrap(), "AGENTS.md and 2 skills changed");
    }

    #[test]
    fn a_diff_reads_as_lines_with_file_names() {
        let text = "diff --git a/hooks/g/run.sh b/hooks/g/run.sh\nindex 1..2 100644\n--- a/hooks/g/run.sh\n+++ b/hooks/g/run.sh\n@@ -1 +1 @@\n-echo old\n+echo new\n same\n";
        let lines = parse_diff(text, "hooks/g");
        let got: Vec<_> = lines.iter().map(|l| (l.class, l.text.as_str())).collect();
        assert_eq!(
            got,
            vec![
                ("file", "run.sh"),
                ("hunk", "@@ -1 +1 @@"),
                ("del", "-echo old"),
                ("add", "+echo new"),
                ("ctx", " same"),
            ]
        );
    }
}
