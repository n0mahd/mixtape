//! The owner's side of proposals (`proposals`): what paired machines sent, shown on Memory
//! (notes, `#from-machines`) and on the From your machines page (every kind), the lines
//! on Home's To review, and **Bring in** and **Decline**.
//!
//! Both need a passkey session, its CSRF token and this origin (`change::authorise`), and
//! a read-only hub has neither. Bring in is an ordinary change through the one commit
//! pipeline, then the usual save-and-send answer: background sync may send a clean note,
//! skill or subagent; a hook or an edit carries `Mixtape-Change: proposal`, so it always
//! waits for a passkey tap. Nothing here pushes or signs by itself.

use std::collections::{BTreeMap, HashSet};
use std::path::PathBuf;

use axum::Form;
use axum::extract::{Path, State};
use axum::http::HeaderMap;
use axum::response::{IntoResponse, Redirect, Response};
use mixtape_core::catalog::HookManifest;
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::kernel::{Scope, Slug};
use mixtape_core::proposal::{self, Kind, State as Stage};
use mixtape_core::scan::{self, Format};
use mixtape_core::untrusted::{Markdown, Untrusted};
use mixtape_fs::hook_files::{self, Fields, MANIFEST};
use mixtape_fs::library::{self, Tree, TreeFile};

use crate::AppState;
use crate::auth::safe_next;
use crate::change::{self, Apply, ChangeError, Owner, RepoChange};
use crate::hook_ops::{self, HookInput};
use crate::import::{Plan, Write};
use crate::proposals::{self, EditTarget, Stored};
use crate::views::{Notice, Risk};

/// One line of a unified diff for a staged hook edit proposal.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DiffLine {
    /// `add`, `del`, `hunk` or `ctx`.
    pub class: &'static str,
    pub text: String,
}

fn unified_diff(old: Option<&[u8]>, new: &[u8]) -> Option<Vec<DiffLine>> {
    const MAX_DIFF_BYTES: usize = 200 * 1024;
    let old = old.unwrap_or_default();
    if old.len() > MAX_DIFF_BYTES || new.len() > MAX_DIFF_BYTES {
        return None;
    }
    let old_text = std::str::from_utf8(old).ok()?;
    let new_text = std::str::from_utf8(new).ok()?;
    let patch = diffy::create_patch(old_text, new_text).to_string();
    Some(
        patch
            .lines()
            .skip_while(|l| l.starts_with("---") || l.starts_with("+++"))
            .map(|l| DiffLine {
                class: match l.as_bytes().first() {
                    Some(b'@') => "hunk",
                    Some(b'+') => "add",
                    Some(b'-') => "del",
                    _ => "ctx",
                },
                text: l.to_owned(),
            })
            .collect(),
    )
}

/// Prefix for single-use passkey confirmation grants approving a staged hook proposal.
pub(crate) const CONFIRM_APPROVE_PREFIX: &str = "approve_proposal:";

/// The confirmation action name bound to approving proposal `id`.
#[must_use]
pub(crate) fn confirm_approve_proposal(id: &str) -> String {
    format!("{CONFIRM_APPROVE_PREFIX}{id}")
}

/// How an approved hook proposal is committed.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum ApproveMode {
    /// Active immediately (`enabled` omitted / `true`).
    Active,
    /// Committed with `enabled = false`, paused until the owner enables it on `/hooks`.
    Paused,
}

/// Unified diff for one file of a hook edit proposal against the live hook on disk.
#[derive(Debug, Clone)]
pub struct HookFileDiff {
    pub path: String,
    pub lines: Vec<DiffLine>,
}

/// Unified diff for one file of a `Kind::Edit` proposal against what Mixtape currently holds.
#[derive(Debug, Clone)]
pub struct EditFileDiff {
    pub path: String,
    pub is_new: bool,
    pub added: usize,
    pub removed: usize,
    pub lines: Vec<DiffLine>,
}

/// Parsed hook metadata and diff details shown to the owner when reviewing a hook proposal.
#[derive(Debug, Clone)]
pub struct HookProposalView {
    pub event: String,
    pub event_id: String,
    pub matcher: String,
    pub timeout: String,
    pub harnesses: String,
    pub machines: String,
    pub run: String,
    pub is_edit: bool,
    pub replaces: Option<String>,
    pub diffs: Vec<HookFileDiff>,
    pub provenance: String,
}

/// Human-readable origin label for a proposal.
pub(crate) fn provenance_label(stored: &Stored) -> String {
    if stored.is_agent() {
        if let Some(app) = stored.machine.strip_prefix("oauth:") {
            format!("Agent via {app}")
        } else {
            format!("Agent on {}", stored.machine)
        }
    } else {
        stored.machine.clone()
    }
}

/// One waiting proposal, as the owner reviews it.
#[derive(Debug, Clone)]
#[allow(clippy::struct_excessive_bools)]
pub struct Row {
    pub id: String,
    /// "note", "skill", "subagent", "hook" or "edit".
    pub kind: &'static str,
    /// A note's or subagent's file, otherwise the item's name.
    pub title: String,
    /// The project a note belongs to; empty for Global.
    pub project: String,
    /// Human-readable project or scope badge shown on the summary row (e.g. `alpha` or `Global`
    /// for notes so multiple `MEMORY.md` rows are always clearly disambiguated).
    pub scope_label: String,
    pub machine: String,
    /// Where the machine found it (`~/...`).
    pub found: String,
    /// Where it goes in Knowledge.
    pub dest: String,
    /// From a markdown file's frontmatter, or `hook.toml`'s description for hooks.
    pub description: String,
    /// The main markdown file, rendered and sanitised.
    pub preview_html: String,
    /// Other text files, shown as text (askama escapes them).
    pub code: Vec<(String, String)>,
    /// Files that aren't text, by path.
    pub binary: Vec<String>,
    pub risk: Risk,
    /// Mixtape holds the same text already: Bring in only marks it done.
    pub same: bool,
    /// Mixtape holds other text at that path, which Bring in replaces.
    pub replaces: bool,
    /// Why it can't be brought in as it is; empty when it can.
    pub blocked: String,
    /// A hook, skill, or script-bearing edit: bringing it in requires owner passkey confirmation.
    pub needs_tap: bool,
    /// True when a skill or edit proposal carries executable or script files.
    pub has_scripts: bool,
    /// True when staged by an agent via MCP (`propose_hook` / `propose_edit`) rather than a machine.
    pub is_agent: bool,
    /// Unified diffs against live Mixtape files when `kind == "edit"`.
    pub diffs: Vec<EditFileDiff>,
    /// Parsed hook metadata and diffs when `kind == "hook"`.
    pub hook: Option<HookProposalView>,
}

/// The proposals one page shows.
#[derive(Debug, Default)]
pub struct FromMachines {
    pub rows: Vec<Row>,
    /// Where Bring in and Decline come back to.
    pub back: String,
    /// The page lists every kind (not only notes): the From your machines page.
    pub all: bool,
}

fn split_frontmatter(text: &str) -> (&str, &str) {
    let Some(rest) = text.strip_prefix("---\n") else {
        return ("", text);
    };
    match rest.find("\n---\n") {
        Some(end) => (&rest[..end], &rest[end + 5..]),
        None => ("", text),
    }
}

fn description(frontmatter: &str) -> String {
    frontmatter
        .lines()
        .find_map(|l| l.strip_prefix("description:"))
        .map_or_else(String::new, |d| d.trim().trim_matches('"').to_owned())
}

/// What `root` holds now at `rel`: None when nothing (refuses symlinks).
fn held_in(root: &std::path::Path, rel: &str) -> Option<Vec<u8>> {
    let at = root.join(rel);
    std::fs::symlink_metadata(&at)
        .ok()
        .filter(std::fs::Metadata::is_file)
        .and_then(|_| std::fs::read(&at).ok())
}

/// What Knowledge holds now at `rel`: None when nothing.
fn held(s: &AppState, rel: &str) -> Option<Vec<u8>> {
    held_in(&s.sources.knowledge, rel)
}

fn resolve_edit_target_root(
    s: &AppState,
    target: &EditTarget,
) -> Result<(RepoKind, PathBuf), String> {
    match target {
        EditTarget::Knowledge => Ok((RepoKind::Knowledge, s.sources.knowledge.clone())),
        EditTarget::PublicSkills => s
            .sources
            .public_skills
            .clone()
            .map(|p| (RepoKind::PublicSkills, p))
            .ok_or_else(|| "Public skills aren't configured on this hub.".to_owned()),
        EditTarget::Project(slug) => s
            .sources
            .projects
            .iter()
            .find(|p| &p.name == slug)
            .map(|p| (RepoKind::Project(slug.clone()), p.root.clone()))
            .ok_or_else(|| format!("Project {slug} is no longer registered on this hub.")),
    }
}

/// Extracts the skill-relative inner path for any skill file targeted by a [`Kind::Edit`]
/// proposal (logical `skills/<slug>/<inner>`, project `.agents/skills/<slug>/<inner>`, or
/// public-skills `<slug>/<inner>`).
fn edit_skill_inner_path<'a>(target: &EditTarget, path: &'a str) -> Option<&'a str> {
    if let Some(rest) = path
        .strip_prefix("skills/")
        .or_else(|| path.strip_prefix(".agents/skills/"))
    {
        return rest.split_once('/').map(|(_, inner)| inner);
    }
    if matches!(target, EditTarget::PublicSkills) {
        return path.split_once('/').map(|(_, inner)| inner);
    }
    None
}

/// Whether a [`Kind::Edit`] proposal carries any executable, script, auto-starting, or hook file.
pub(crate) fn edit_has_scripts(stored: &Stored) -> bool {
    if stored.proposal.kind != Kind::Edit {
        return false;
    }
    let target = stored.target_repo();
    stored.proposal.files.iter().any(|f| {
        if f.executable
            || f.path.starts_with("hooks/")
            || f.path.starts_with(".agents/hooks/")
            || mixtape_core::distribution::is_script_path(&f.path)
        {
            return true;
        }
        if let Some(inner) = edit_skill_inner_path(&target, &f.path) {
            let parts: Vec<&str> = inner.split('/').collect();
            if mixtape_core::distribution::is_script_path(inner)
                || mixtape_harness::skills::starts_by_itself(&parts)
            {
                return true;
            }
        }
        false
    })
}

/// Whether approving `stored` requires a passkey confirmation grant (`approve_proposal:<id>`).
pub(crate) fn needs_confirm_grant(stored: &Stored) -> bool {
    matches!(stored.proposal.kind, Kind::Hook | Kind::Skill) || edit_has_scripts(stored)
}

/// Verifies per-file base hashes for a [`Kind::Edit`] proposal against `root`.
///
/// When `stored.edit_base` is present, compares each target file's current SHA-256 hash on
/// disk against the recorded base hash (`None` for net-new files), so unrelated commits in
/// the same repository (e.g. `Memory = On` writing a memory note) never falsely stale an
/// instruction or skill suggestion. Falls back to per-file comparison against `p.base` in
/// git for legacy paired-machine edits.
fn check_edit_base(root: &std::path::Path, target: &EditTarget, stored: &Stored) -> Option<String> {
    let p = &stored.proposal;
    if let Some(base_map) = &stored.edit_base {
        for f in &p.files {
            let Some(expected) = base_map.get(&f.path) else {
                return Some(format!(
                    "{} is missing its base version check. Dismiss this suggestion and try again.",
                    f.path
                ));
            };
            let repo_rel = match proposals::resolve_edit_repo_path(target, &f.path) {
                Ok(r) => r,
                Err(why) => return Some(why),
            };
            match proposals::file_hash(root, &repo_rel) {
                Ok(current) if current == *expected => {}
                Ok(_) => {
                    return Some(if expected.is_none() {
                        format!(
                            "{} already appeared in Mixtape since this suggestion was made. Dismiss it if no longer needed.",
                            f.path
                        )
                    } else {
                        format!(
                            "{} changed in Mixtape since this suggestion was made. Dismiss it and suggest again if still needed.",
                            f.path
                        )
                    });
                }
                Err(why) => return Some(why),
            }
        }
        return None;
    }
    let base = p.base.as_ref()?;
    let Ok(repo) = mixtape_git::Repo::open(root) else {
        return Some(format!(
            "Mixtape couldn't check whether the edited files changed since {} sent this.",
            stored.machine
        ));
    };
    if !repo.has_commit(base.as_str()) {
        return Some(format!(
            "Mixtape changed since {} made this edit. Decline it and make it again there.",
            stored.machine
        ));
    }
    for f in &p.files {
        let base_bytes = repo
            .file_at(base.as_str(), &f.path, proposal::MAX_BYTES as u64)
            .ok()
            .flatten();
        let curr_bytes = held_in(root, &f.path);
        if base_bytes != curr_bytes {
            return Some(format!(
                "{} changed in Mixtape since {} made this edit. Decline it and make it again there.",
                f.path, stored.machine
            ));
        }
    }
    None
}

fn exists(s: &AppState, rel: &str) -> bool {
    std::fs::symlink_metadata(s.sources.knowledge.join(rel)).is_ok()
}

/// The Knowledge path of a one-file proposal's file.
fn file_rel(p: &proposal::NewProposal) -> String {
    let dest = proposal::destination(p);
    let file = p.files.first().map_or("", |f| f.path.as_str());
    if dest.is_empty() {
        file.to_owned()
    } else {
        format!("{dest}/{file}")
    }
}

/// Why `stored` can't be brought in as it is, if it can't.
fn blocked(s: &AppState, stored: &Stored) -> Option<String> {
    let p = &stored.proposal;
    match p.kind {
        Kind::Skill if exists(s, &proposal::destination(p)) => Some(format!(
            "Mixtape has a {} called {} already. Decline this, or rename it on {} and send it again.",
            p.kind.word(),
            p.name,
            stored.machine
        )),
        Kind::Hook => {
            if let Some(expected_base) = stored.hook_base.as_deref() {
                let Ok(slug) = Slug::new(&p.name) else {
                    return Some("That hook name isn't valid.".to_owned());
                };
                match hook_files::read(&s.sources.knowledge, &slug) {
                    Ok(loaded) if loaded.base == expected_base => None,
                    Ok(_) => Some(format!(
                        "hooks/{} changed since this proposal was staged. Reject it and ask again, or edit the hook directly.",
                        p.name
                    )),
                    Err(why) => Some(format!(
                        "hooks/{} can no longer be updated ({why}). Reject this proposal.",
                        p.name
                    )),
                }
            } else if exists(s, &proposal::destination(p)) {
                if stored.is_agent() {
                    Some(format!(
                        "Mixtape has a hook called {} already. Reject this proposal, or ask again to propose an edit to it.",
                        p.name
                    ))
                } else {
                    Some(format!(
                        "Mixtape has a {} called {} already. Decline this, or rename it on {} and send it again.",
                        p.kind.word(),
                        p.name,
                        stored.machine
                    ))
                }
            } else {
                None
            }
        }
        Kind::Edit => {
            let target = stored.target_repo();
            let (_, root) = match resolve_edit_target_root(s, &target) {
                Ok(v) => v,
                Err(why) => return Some(why),
            };
            check_edit_base(&root, &target, stored)
        }
        _ => None,
    }
}

fn parse_staged_hook_manifest(manifest_str: &str, slug: &str) -> Result<HookManifest, String> {
    if let Ok(m) = toml::from_str::<HookManifest>(manifest_str) {
        return Ok(m);
    }
    let mut table: toml::Table = toml::from_str(manifest_str)
        .map_err(|e| format!("hook.toml isn't valid: {}", e.message()))?;
    table
        .entry("description")
        .or_insert_with(|| toml::Value::String(format!("Hook {slug}")));
    let normalized = toml::to_string(&table).map_err(|e| e.to_string())?;
    toml::from_str::<HookManifest>(&normalized)
        .map_err(|e| format!("hook.toml isn't valid: {}", e.message()))
}

fn hook_view(
    s: &AppState,
    stored: &Stored,
    files: &[(String, Vec<u8>, bool)],
) -> Option<(String, HookProposalView)> {
    if stored.proposal.kind != Kind::Hook {
        return None;
    }
    let manifest_bytes = files
        .iter()
        .find(|(path, _, _)| path == MANIFEST)
        .map(|(_, b, _)| b.as_slice())?;
    let manifest_str = std::str::from_utf8(manifest_bytes).ok()?;
    let manifest = parse_staged_hook_manifest(manifest_str, &stored.proposal.name).ok()?;
    let is_edit = stored.hook_base.is_some();
    let dest = proposal::destination(&stored.proposal);
    let mut diffs = Vec::new();
    if is_edit {
        for (path, bytes, _) in files {
            let old = held(s, &format!("{dest}/{path}"));
            if old.as_deref() == Some(bytes.as_slice()) {
                continue;
            }
            if let Some(lines) = unified_diff(old.as_deref(), bytes)
                && !lines.is_empty()
            {
                diffs.push(HookFileDiff {
                    path: path.clone(),
                    lines,
                });
            }
        }
    }
    let harnesses = match &manifest.harnesses {
        Some(list) if !list.is_empty() => list
            .iter()
            .map(|k| k.display_name())
            .collect::<Vec<_>>()
            .join(", "),
        _ => "Every agent".to_owned(),
    };
    let matcher = match (&manifest.matcher, manifest.event.takes_matcher()) {
        (Some(m), _) if !m.is_empty() => m.clone(),
        (_, true) => "Any tool".to_owned(),
        _ => String::new(),
    };
    let timeout = manifest
        .timeout
        .map_or_else(|| "Default".to_owned(), |t| format!("{t} s"));
    let machines = manifest.machines.as_ref().map_or_default(|m| m.join(", "));
    let summary = manifest.description.clone();
    Some((
        summary,
        HookProposalView {
            event: manifest.event.label().to_owned(),
            event_id: manifest.event.id().to_owned(),
            matcher,
            timeout,
            harnesses,
            machines,
            run: manifest.run,
            is_edit,
            replaces: manifest.replaces,
            diffs,
            provenance: provenance_label(stored),
        },
    ))
}

#[allow(clippy::too_many_lines)]
fn row(s: &AppState, stored: &Stored) -> Row {
    let p = &stored.proposal;
    let files = stored.files().unwrap_or_default();
    let main = match p.kind {
        Kind::Skill => Some("SKILL.md".to_owned()),
        Kind::Note | Kind::Subagent | Kind::Instruction => p.files.first().map(|f| f.path.clone()),
        Kind::Hook | Kind::Edit => None,
    };
    let mut flags = Vec::new();
    let mut code = Vec::new();
    let mut binary = Vec::new();
    let mut diffs = Vec::new();
    let mut preview_html = String::new();
    let mut desc = stored.summary.clone().unwrap_or_default();
    let several = files.len() > 1;
    let edit_target = (p.kind == Kind::Edit).then(|| stored.target_repo());
    let edit_root = edit_target
        .as_ref()
        .and_then(|t| resolve_edit_target_root(s, t).ok())
        .map(|(_, root)| root);
    let mut edit_all_same = p.kind == Kind::Edit && !files.is_empty();
    let mut edit_any_existing = false;
    for (path, bytes, _) in &files {
        let Ok(text) = std::str::from_utf8(bytes) else {
            binary.push(path.clone());
            edit_all_same = false;
            continue;
        };
        flags.extend(
            scan::scan(text, Format::of(path))
                .into_iter()
                .map(|f| if several { f.in_file(path) } else { f }),
        );
        if p.kind == Kind::Edit {
            let old = edit_target
                .as_ref()
                .zip(edit_root.as_deref())
                .and_then(|(target, root)| {
                    proposals::resolve_edit_repo_path(target, path)
                        .ok()
                        .and_then(|rel| held_in(root, &rel))
                });
            if old.is_some() {
                edit_any_existing = true;
            }
            if old.as_deref() != Some(bytes.as_slice()) {
                edit_all_same = false;
                if let Some(lines) = unified_diff(old.as_deref(), bytes)
                    && !lines.is_empty()
                {
                    let added = lines.iter().filter(|l| l.class == "add").count();
                    let removed = lines.iter().filter(|l| l.class == "del").count();
                    diffs.push(EditFileDiff {
                        path: path.clone(),
                        is_new: old.is_none(),
                        added,
                        removed,
                        lines,
                    });
                } else {
                    code.push((path.clone(), text.to_owned()));
                }
            }
        } else if main.as_deref() == Some(path.as_str()) {
            let (front, body) = split_frontmatter(text);
            if desc.is_empty() {
                desc = description(front);
            }
            preview_html = crate::markdown::render(
                &Untrusted::new(Markdown(body.to_owned())),
                &HashSet::new(),
            );
        } else {
            code.push((path.clone(), text.to_owned()));
        }
    }
    let hook_info = hook_view(s, stored, &files);
    if let Some((hook_desc, _)) = &hook_info
        && desc.is_empty()
    {
        desc.clone_from(hook_desc);
    }
    let hook = hook_info.map(|(_, view)| view);
    let is_hook_edit = hook.as_ref().is_some_and(|h| h.is_edit);
    let one_file = matches!(p.kind, Kind::Note | Kind::Subagent);
    let now = one_file.then(|| held(s, &file_rel(p))).flatten();
    let incoming = files.first().map(|(_, b, _)| b.as_slice());
    let same = if p.kind == Kind::Instruction {
        let global_now = held(s, "AGENTS.md")
            .and_then(|b| String::from_utf8(b).ok())
            .unwrap_or_default();
        incoming
            .and_then(|b| std::str::from_utf8(b).ok())
            .is_some_and(|own| {
                !global_now.is_empty()
                    && mixtape_harness::instructions::contained(own, &global_now, |_| false)
            })
    } else if p.kind == Kind::Edit {
        edit_all_same
    } else {
        one_file && now.is_some() && now.as_deref() == incoming
    };
    let goes_to = if p.kind == Kind::Instruction {
        "AGENTS.md (merged)".to_owned()
    } else if p.kind == Kind::Edit {
        match files.as_slice() {
            [(only, _, _)] => only.clone(),
            [] => "Knowledge".to_owned(),
            many => {
                let first_prefix = many[0].0.split('/').take(2).collect::<Vec<_>>().join("/");
                if many[0].0.starts_with("skills/")
                    && many
                        .iter()
                        .all(|(fp, _, _)| fp.starts_with(&format!("{first_prefix}/")))
                {
                    first_prefix
                } else {
                    many.iter()
                        .take(3)
                        .map(|(fp, _, _)| fp.as_str())
                        .collect::<Vec<_>>()
                        .join(", ")
                }
            }
        }
    } else if one_file {
        file_rel(p)
    } else {
        proposal::destination(p)
    };
    let project = match (&p.project, &edit_target) {
        (Some(slug), _) | (_, Some(EditTarget::Project(slug))) => slug.to_string(),
        _ => String::new(),
    };
    let scope_label = if p.kind == Kind::Note {
        if !project.is_empty() {
            project.clone()
        } else if p.found.contains(".claude/projects/") {
            crate::import::claude_project_label(&p.found, &s.sources.home)
        } else {
            "Global".to_owned()
        }
    } else if p.kind == Kind::Instruction {
        "Global".to_owned()
    } else if p.kind == Kind::Edit {
        match edit_target.as_ref().unwrap_or(&EditTarget::Knowledge) {
            EditTarget::Knowledge => "Global".to_owned(),
            EditTarget::PublicSkills => "Public".to_owned(),
            EditTarget::Project(slug) => slug.to_string(),
        }
    } else {
        project.clone()
    };
    let has_scripts = (p.kind == Kind::Skill
        && files.iter().any(|(path, _, executable)| {
            let parts: Vec<&str> = path.split('/').collect();
            *executable
                || mixtape_core::distribution::is_script_path(path)
                || mixtape_harness::skills::starts_by_itself(&parts)
        }))
        || edit_has_scripts(stored);
    Row {
        id: stored.id.clone(),
        kind: p.kind.word(),
        title: if p.kind == Kind::Instruction {
            p.name
                .parse::<mixtape_core::kernel::HarnessKind>()
                .map_or_else(
                    |_| {
                        p.files
                            .first()
                            .map_or_else(|| p.name.clone(), |f| f.path.clone())
                    },
                    |k| {
                        let file = p.files.first().map_or("AGENTS.md", |f| f.path.as_str());
                        format!("{} · {file}", crate::views::short(k))
                    },
                )
        } else if one_file {
            p.files
                .first()
                .map_or_else(|| p.name.clone(), |f| f.path.clone())
        } else {
            p.name.clone()
        },
        project,
        scope_label,
        machine: provenance_label(stored),
        found: p.found.clone(),
        dest: if goes_to.is_empty() {
            "Knowledge".to_owned()
        } else {
            goes_to
        },
        description: desc,
        preview_html,
        code,
        binary,
        risk: Risk::of(&flags),
        same,
        replaces: (one_file && now.is_some() && !same)
            || is_hook_edit
            || (p.kind == Kind::Edit && edit_any_existing && !same),
        blocked: blocked(s, stored).unwrap_or_default(),
        needs_tap: needs_confirm_grant(stored),
        has_scripts,
        is_agent: stored.is_agent(),
        diffs,
        hook,
    }
}

/// The paired clients, and the waiting proposals of those still paired (proposals of a
/// machine removed since are dropped here, files and all).
fn waiting(s: &AppState) -> Vec<Stored> {
    let Some(w) = &s.writer else {
        return Vec::new();
    };
    let clients = w.clients.list();
    w.proposals.forget_unpaired(&clients, crate::clients::now());
    w.proposals.waiting(&clients)
}

/// Raw waiting `Kind::Note` proposals from paired clients (excluding items left outside
/// via machine-qualified `[keep]` entries).
pub(crate) fn waiting_notes(s: &AppState) -> Vec<Stored> {
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    waiting(s)
        .into_iter()
        .filter(|p| {
            p.proposal.kind == Kind::Note
                && !keep.keeps_remote(
                    mixtape_core::catalog::KeepKind::Memory,
                    &p.machine,
                    &p.proposal.found,
                )
        })
        .collect()
}

/// Memory's From your machines: notes, those of `scope`'s project only on a project page.
pub(crate) fn for_memory(s: &AppState, scope: &Scope) -> FromMachines {
    let rows = waiting_notes(s)
        .iter()
        .filter(|p| {
            scope
                .project()
                .is_none_or(|slug| p.proposal.project.as_ref() == Some(slug))
        })
        .map(|p| row(s, p))
        .collect();
    let back = match scope.project() {
        Some(p) => format!("/memory?scope={p}#from-machines"),
        None => "/memory#from-machines".to_owned(),
    };
    FromMachines {
        rows,
        back,
        all: false,
    }
}

/// Raw waiting `Kind::Instruction` proposals from paired clients (excluding items left
/// outside via machine-qualified `[keep]` entries).
pub(crate) fn waiting_instructions(s: &AppState) -> Vec<Stored> {
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    waiting(s)
        .into_iter()
        .filter(|p| {
            p.proposal.kind == Kind::Instruction
                && !keep.keeps_remote(
                    mixtape_core::catalog::KeepKind::Instruction,
                    &p.machine,
                    &p.proposal.found,
                )
        })
        .collect()
}

/// Every waiting instruction proposal from paired machines, for `/instructions#instruction-proposals`.
pub(crate) fn for_instructions(s: &AppState) -> FromMachines {
    FromMachines {
        rows: waiting_instructions(s).iter().map(|p| row(s, p)).collect(),
        back: "/instructions#instruction-proposals".to_owned(),
        all: false,
    }
}

/// Every waiting hook proposal (agent-staged and machine-sent), for `/hooks#hook-proposals`.
pub(crate) fn for_hooks(s: &AppState) -> FromMachines {
    FromMachines {
        rows: waiting(s)
            .iter()
            .filter(|p| p.proposal.kind == Kind::Hook)
            .map(|p| row(s, p))
            .collect(),
        back: "/hooks#hook-proposals".to_owned(),
        all: false,
    }
}

/// Every waiting subagent proposal from paired machines, for `/subagents#subagent-proposals`.
pub(crate) fn for_subagents(s: &AppState) -> FromMachines {
    FromMachines {
        rows: waiting_subagents(s).iter().map(|p| row(s, p)).collect(),
        back: "/subagents#subagent-proposals".to_owned(),
        all: false,
    }
}

/// Raw waiting `Kind::Skill` proposals from paired clients (excluding items left outside
/// via machine-qualified `[keep]` entries), for `/skills#skill-proposals`, `/skills#outside`,
/// and `/api/admin/skills/*`.
pub(crate) fn waiting_skills(s: &AppState) -> Vec<Stored> {
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    waiting(s)
        .into_iter()
        .filter(|p| {
            p.proposal.kind == Kind::Skill
                && !keep.keeps_remote(
                    mixtape_core::catalog::KeepKind::Skill,
                    &p.machine,
                    &p.proposal.found,
                )
        })
        .collect()
}

/// Every waiting skill proposal from paired machines, for `/skills#skill-proposals`.
pub(crate) fn for_skills(s: &AppState) -> FromMachines {
    FromMachines {
        rows: waiting_skills(s).iter().map(|p| row(s, p)).collect(),
        back: "/skills#skill-proposals".to_owned(),
        all: false,
    }
}

/// Raw waiting `Kind::Subagent` proposals from paired clients (excluding items left outside
/// via machine-qualified `[keep]` entries), for matching against
/// `HarnessReport::subagents_outside` on `/subagents` and `/api/admin/subagents/*`.
pub(crate) fn waiting_subagents(s: &AppState) -> Vec<Stored> {
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    waiting(s)
        .into_iter()
        .filter(|p| {
            p.proposal.kind == Kind::Subagent
                && !keep.keeps_remote(
                    mixtape_core::catalog::KeepKind::Subagent,
                    &p.machine,
                    &p.proposal.found,
                )
        })
        .collect()
}

/// Every waiting proposal, notes included.
pub(crate) fn for_page(s: &AppState) -> FromMachines {
    FromMachines {
        rows: waiting(s).iter().map(|p| row(s, p)).collect(),
        back: "/proposals".to_owned(),
        all: true,
    }
}

/// Home's To review lines: staged agent hook proposals (to `/hooks#hook-proposals`), plus per
/// machine its notes (to Memory) and everything else (to `/proposals`).
pub(crate) fn home_notices(s: &AppState) -> Vec<Notice> {
    let mut agent_hooks: Vec<Stored> = Vec::new();
    let mut by_machine: BTreeMap<String, (usize, BTreeMap<&'static str, usize>)> = BTreeMap::new();
    for p in waiting(s) {
        if p.is_agent() && p.proposal.kind == Kind::Hook {
            agent_hooks.push(p);
            continue;
        }
        let entry = by_machine.entry(provenance_label(&p)).or_default();
        if p.proposal.kind == Kind::Note {
            entry.0 += 1;
        } else {
            *entry.1.entry(p.proposal.kind.word()).or_default() += 1;
        }
    }
    let mut out = Vec::new();
    if let [only] = agent_hooks.as_slice() {
        let text = if only.hook_base.is_some() {
            format!(
                "Hook edit proposal {} waits for approval",
                only.proposal.name
            )
        } else {
            format!("Hook proposal {} waits for approval", only.proposal.name)
        };
        out.push(Notice {
            text,
            href: "/hooks#hook-proposals".to_owned(),
            action: "Review",
            category: crate::views::NoticeCategory::Incoming,
        });
    } else if !agent_hooks.is_empty() {
        out.push(Notice {
            text: format!("{} hook proposals wait for approval", agent_hooks.len()),
            href: "/hooks#hook-proposals".to_owned(),
            action: "Review",
            category: crate::views::NoticeCategory::Incoming,
        });
    }
    for (machine, (notes, others)) in by_machine {
        if notes > 0 {
            out.push(Notice {
                text: if notes == 1 {
                    format!("1 note from {machine} waits to come in")
                } else {
                    format!("{notes} notes from {machine} wait to come in")
                },
                href: "/memory#from-machines".to_owned(),
                action: "Review",
                category: crate::views::NoticeCategory::Incoming,
            });
        }
        let total: usize = others.values().sum();
        if total > 0 {
            let what = match (others.len(), total) {
                (1, 1) => format!("1 {}", others.keys().next().copied().unwrap_or("item")),
                (1, n) => format!("{n} {}s", others.keys().next().copied().unwrap_or("item")),
                (_, n) => format!("{n} items"),
            };
            let verb = if total == 1 { "waits" } else { "wait" };
            let href = if others.len() == 1 && others.contains_key("hook") {
                "/hooks#hook-proposals"
            } else if others.len() == 1 && others.contains_key("skill") {
                "/skills#skill-proposals"
            } else if others.len() == 1 && others.contains_key("subagent") {
                "/subagents#subagent-proposals"
            } else if others.len() == 1 && others.contains_key("instruction") {
                "/instructions#instruction-proposals"
            } else {
                "/proposals"
            };
            out.push(Notice {
                text: format!("{what} from {machine} {verb} for you"),
                href: href.to_owned(),
                action: "Review",
                category: crate::views::NoticeCategory::Incoming,
            });
        }
    }
    out
}

/// Notes currently waiting in `From your machines`, used to suppress duplicate rows in
/// `Outside Mixtape` and keep counts consistent with Home's To review.
#[derive(Debug, Default, Clone)]
pub struct PendingNotes {
    project_files: HashSet<(String, String)>,
    found_paths: HashSet<String>,
    stray_files: BTreeMap<String, HashSet<String>>,
}

impl PendingNotes {
    /// Whether an outside note for `project` (`shown_folder`/`file`) already has a waiting
    /// proposal in `From your machines`.
    #[must_use]
    pub fn contains(&self, project: &str, file: &str, shown_folder: &str) -> bool {
        self.project_files
            .contains(&(project.to_owned(), file.to_owned()))
            || self.found_paths.contains(&format!("{shown_folder}/{file}"))
    }

    /// How many distinct note files inside an unregistered `.claude/projects/<key>/memory`
    /// folder already have waiting proposals.
    #[must_use]
    pub fn stray_count(&self, key: &str) -> usize {
        self.stray_files.get(key).map_or(0, HashSet::len)
    }

    /// Records one pending note proposal (project slug if any, filename, and `found` path).
    pub fn insert(&mut self, project: Option<&str>, file: &str, found: &str) {
        if let Some(proj) = project {
            self.project_files
                .insert((proj.to_owned(), file.to_owned()));
        }
        if !found.is_empty() {
            self.found_paths.insert(found.to_owned());
            if let Some(rest) = found.split_once(".claude/projects/").map(|(_, r)| r)
                && let Some((key, tail)) = rest.split_once('/')
                && !key.is_empty()
            {
                let name = tail.rsplit('/').next().unwrap_or(file);
                if !name.is_empty() {
                    self.stray_files
                        .entry(key.to_owned())
                        .or_default()
                        .insert(name.to_owned());
                }
            }
        }
    }
}

/// Every waiting note proposal currently in `From your machines`.
pub(crate) fn pending_notes(s: &AppState) -> PendingNotes {
    let mut out = PendingNotes::default();
    for stored in waiting(s) {
        if stored.proposal.kind != Kind::Note {
            continue;
        }
        let file = stored
            .proposal
            .files
            .first()
            .map_or(stored.proposal.name.as_str(), |f| f.path.as_str());
        out.insert(
            stored
                .proposal
                .project
                .as_ref()
                .map(ToString::to_string)
                .as_deref(),
            file,
            &stored.proposal.found,
        );
    }
    out
}

/// Clients whose machines return their notes, so Home's "aren't in Mixtape yet" line
/// about them would only repeat what their proposals say.
pub(crate) fn returning(s: &AppState) -> Vec<String> {
    s.writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.proposals.returning())
}

// ---------------------------------------------------------------- Bring in, Decline

change::csrf_form! {
    #[derive(Debug, Default)]
    pub(crate) struct DecideForm {
        #[serde(default)]
        back: String,
        #[serde(default)]
        grant: String,
        /// For hook proposals: `"paused"` commits with `enabled = false`; `"enable"` or empty enables it.
        #[serde(default)]
        mode: String,
    }
}

const GONE: &str = "That proposal isn't waiting any more. Reload the page.";

fn back_to(back: &str) -> String {
    let next = safe_next(back);
    if next.starts_with("/memory")
        || next.starts_with("/proposals")
        || next.starts_with("/hooks")
        || next.starts_with("/skills")
        || next.starts_with("/subagents")
        || next.starts_with("/instructions")
    {
        next
    } else {
        "/memory#from-machines".to_owned()
    }
}

fn with_done(next: &str, done: &str) -> String {
    let (path, fragment) = next
        .split_once('#')
        .map_or((next, String::new()), |(p, f)| (p, format!("#{f}")));
    let sep = if path.contains('?') { '&' } else { '?' };
    format!("{path}{sep}done={done}{fragment}")
}

/// The change that brings `stored` into Knowledge.
fn plan(s: &AppState, stored: &Stored) -> Result<Plan, String> {
    crate::proposals::validate(&stored.proposal)?;
    if let Some(why) = blocked(s, stored) {
        return Err(why);
    }
    let p = &stored.proposal;
    let files = stored.files()?;
    let dest = proposal::destination(p);
    let from = &stored.machine;
    let (writes, message) = match p.kind {
        Kind::Note | Kind::Subagent => {
            let (_, bytes, _) = files.into_iter().next().ok_or_else(|| GONE.to_owned())?;
            let rel = file_rel(p);
            let message = match &p.project {
                Some(project) => format!(
                    "Bring Claude Code's note {} on {project} in from {from}",
                    p.files[0].path
                ),
                None => format!("Bring {} {} in from {from}", p.kind.word(), p.name),
            };
            (vec![Write::File { rel, bytes }], message)
        }
        Kind::Skill | Kind::Hook => {
            let tree = Tree {
                files: files
                    .into_iter()
                    .map(|(path, bytes, executable)| TreeFile {
                        rel: path.into(),
                        bytes,
                        executable,
                    })
                    .collect(),
                skipped: Vec::new(),
            };
            let message = format!("Bring {} {} in from {from}", p.kind.word(), p.name);
            (
                vec![Write::Tree {
                    rel: dest,
                    tree,
                    replace: false,
                }],
                message,
            )
        }
        Kind::Instruction => {
            let (_, bytes, _) = files.into_iter().next().ok_or_else(|| GONE.to_owned())?;
            let own = String::from_utf8(bytes)
                .map_err(|_| "That instruction file isn't valid UTF-8 text.".to_owned())?;
            let source_label = if p.found.is_empty() {
                format!("{} on {from}", p.name)
            } else {
                format!("{} on {from}", p.found)
            };
            let message = format!("Merge {} from {from} into Global AGENTS.md", p.found);
            (
                vec![Write::AppendInstruction {
                    source_label,
                    text: own,
                }],
                message,
            )
        }
        Kind::Edit => {
            let writes = files
                .into_iter()
                .map(|(rel, bytes, executable)| Write::FileMode {
                    rel,
                    bytes,
                    executable,
                })
                .collect();
            (writes, format!("Bring the edit {} in from {from}", p.name))
        }
    };
    // Background sync never sends a hook or an edit a machine proposed: a tap does.
    let message = if matches!(p.kind, Kind::Hook | Kind::Edit) {
        mixtape_git::with_proposal_trailer(&message)
    } else {
        message
    };
    Ok(Plan {
        kind: RepoKind::Knowledge,
        root: s.sources.knowledge.clone(),
        writes,
        message,
    })
}

struct HookApprovalPlan {
    root: PathBuf,
    slug: Slug,
    rel: String,
    expected_base: Option<String>,
    fields: Fields,
    manifest_toml: String,
    script_text: String,
    extras: Vec<(String, Vec<u8>, bool)>,
    mode: ApproveMode,
}

fn hook_approval_apply(plan: HookApprovalPlan) -> Apply {
    let HookApprovalPlan {
        root,
        slug,
        rel,
        expected_base,
        fields,
        manifest_toml,
        script_text,
        extras,
        mode,
    } = plan;
    if let Some(expected_base) = expected_base {
        let enabled = mode == ApproveMode::Active;
        Box::new(move || {
            let now = hook_files::read(&root, &slug)?;
            if now.base != expected_base {
                return Err(format!(
                    "hooks/{slug} changed since this proposal was staged. Reject it and ask again, or edit the hook directly."
                ));
            }
            let updated_fields = Fields {
                run: now.manifest.run.clone(),
                replaces: now.manifest.replaces.clone(),
                enabled,
                ..fields
            };
            let (final_manifest, final_script) = hook_ops::checked(&HookInput {
                fields: updated_fields.clone(),
                script: script_text,
            })
            .map_err(String::from)?;
            let dir = hook_files::folder_rel(&slug);
            let fail = |e: library::LibraryError| format!("{e}.");
            library::write_file(
                &root,
                &format!("{dir}/{MANIFEST}"),
                final_manifest.as_bytes(),
            )
            .map_err(fail)?;
            library::write_file_mode(
                &root,
                &format!("{dir}/{}", updated_fields.run),
                final_script.as_bytes(),
                true,
            )
            .map_err(fail)?;
            for (path, bytes, executable) in extras {
                library::write_file_mode(&root, &format!("{dir}/{path}"), &bytes, executable)
                    .map_err(fail)?;
            }
            Ok(())
        })
    } else {
        let mut tree_files = vec![
            TreeFile {
                rel: PathBuf::from(MANIFEST),
                bytes: manifest_toml.into_bytes(),
                executable: false,
            },
            TreeFile {
                rel: PathBuf::from(fields.run),
                bytes: script_text.into_bytes(),
                executable: true,
            },
        ];
        for (path, bytes, executable) in extras {
            tree_files.push(TreeFile {
                rel: PathBuf::from(path),
                bytes,
                executable,
            });
        }
        let tree = Tree {
            files: tree_files,
            skipped: Vec::new(),
        };
        Box::new(move || {
            if std::fs::symlink_metadata(root.join(&rel)).is_ok() {
                return Err(format!(
                    "A hook called {slug} appeared meanwhile; reject this proposal or edit the existing hook."
                ));
            }
            library::write_tree(&root, &rel, &tree).map_err(|e| format!("{e}."))
        })
    }
}

/// Plans committing a staged hook proposal (create or update) with `mode` (`Active` or `Paused`),
/// preserving existing manifest metadata and conflict safety under the git lock.
fn plan_hook_approval(
    s: &AppState,
    stored: &Stored,
    mode: ApproveMode,
) -> Result<(Vec<RepoChange>, Apply), String> {
    crate::proposals::validate(&stored.proposal)?;
    if let Some(why) = blocked(s, stored) {
        return Err(why);
    }
    let p = &stored.proposal;
    let slug = Slug::new(&p.name).map_err(|_| "That hook name isn't valid.".to_owned())?;
    let files = stored.files()?;
    let manifest_bytes = files
        .iter()
        .find(|(path, _, _)| path == MANIFEST)
        .map(|(_, b, _)| b.as_slice())
        .ok_or_else(|| "The hook proposal has no hook.toml.".to_owned())?;
    let manifest_str = std::str::from_utf8(manifest_bytes)
        .map_err(|_| "hook.toml isn't valid UTF-8.".to_owned())?;
    let manifest = parse_staged_hook_manifest(manifest_str, slug.as_str())?;
    hook_files::check_run(&manifest.run)?;
    let run_name = manifest.run.clone();
    let script_bytes = files
        .iter()
        .find(|(path, _, _)| path == &run_name)
        .map(|(_, b, _)| b.as_slice())
        .ok_or_else(|| format!("The hook proposal is missing its script {run_name}."))?;
    let script_str =
        std::str::from_utf8(script_bytes).map_err(|_| format!("{run_name} isn't valid UTF-8."))?;
    let mut fields = Fields::of(&manifest);
    fields.enabled = mode == ApproveMode::Active;
    if fields.description.trim().is_empty() {
        fields.description = format!("Hook {slug}");
    }
    let (manifest_toml, script_text) = hook_ops::checked(&HookInput {
        fields: fields.clone(),
        script: script_str.to_owned(),
    })
    .map_err(String::from)?;

    let extras: Vec<(String, Vec<u8>, bool)> = files
        .into_iter()
        .filter(|(path, _, _)| path != MANIFEST && path != &run_name)
        .collect();
    let rel = hook_files::folder_rel(&slug);
    let root = s.sources.knowledge.clone();
    let suffix = if mode == ApproveMode::Paused {
        " (paused)"
    } else {
        ""
    };
    let raw_message = if stored.hook_base.is_some() {
        format!(
            "Approve edit to hook {slug} from {}{suffix}",
            provenance_label(stored)
        )
    } else if stored.is_agent() {
        format!(
            "Approve hook {slug} from {}{suffix}",
            provenance_label(stored)
        )
    } else {
        format!("Bring hook {slug} in from {}{suffix}", stored.machine)
    };
    let message = mixtape_git::with_proposal_trailer(&raw_message);
    let repos = vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: root.clone(),
        paths: vec![PathBuf::from(&rel)],
        message,
    }];
    let apply = hook_approval_apply(HookApprovalPlan {
        root,
        slug,
        rel,
        expected_base: stored.hook_base.clone(),
        fields,
        manifest_toml,
        script_text,
        extras,
        mode,
    });
    Ok((repos, apply))
}

/// Plans committing a [`Kind::Edit`] proposal (Knowledge, Public skills, or registered
/// project repo) with per-file base hash re-verification under the git lock.
fn plan_edit_approval(s: &AppState, stored: &Stored) -> Result<(Vec<RepoChange>, Apply), String> {
    proposals::validate_stored(stored)?;
    if let Some(why) = blocked(s, stored) {
        return Err(why);
    }
    let target = stored.target_repo();
    let (kind, root) = resolve_edit_target_root(s, &target)?;
    let files = stored.files()?;
    let is_agent = stored.is_agent();
    let mut resolved = Vec::with_capacity(files.len());
    let mut commit_paths = Vec::with_capacity(files.len());
    let mut skill_folders = std::collections::BTreeSet::new();
    for (logical_path, bytes, executable) in files {
        let repo_rel = proposals::resolve_edit_repo_path(&target, &logical_path)?;
        if let Some(rest) = logical_path.strip_prefix("skills/")
            && let Some((slug, _)) = rest.split_once('/')
        {
            let folder = match &target {
                EditTarget::Knowledge => format!("skills/{slug}"),
                EditTarget::PublicSkills => slug.to_owned(),
                EditTarget::Project(_) => format!(".agents/skills/{slug}"),
            };
            skill_folders.insert(folder);
        }
        commit_paths.push(PathBuf::from(&repo_rel));
        // Decision 0109 defense-in-depth: an agent-staged edit never sets an execute bit.
        let exec = if is_agent { false } else { executable };
        resolved.push((repo_rel, bytes, exec));
    }
    let raw_message = if is_agent {
        format!(
            "Approve suggested edit {} from {}",
            stored.proposal.name,
            provenance_label(stored)
        )
    } else {
        format!(
            "Bring the edit {} in from {}",
            stored.proposal.name, stored.machine
        )
    };
    let message = mixtape_git::with_proposal_trailer(&raw_message);
    let repos = vec![RepoChange {
        kind,
        root: root.clone(),
        paths: commit_paths,
        message,
    }];
    let stored_check = stored.clone();
    let apply: Apply = Box::new(move || {
        if let Some(why) = check_edit_base(&root, &target, &stored_check) {
            return Err(why);
        }
        for (repo_rel, bytes, exec) in &resolved {
            library::write_file_mode(&root, repo_rel, bytes, *exec).map_err(|e| format!("{e}."))?;
        }
        for folder in &skill_folders {
            let dir = root.join(folder);
            if dir.join(mixtape_fs::skill_files::SKILL_MD).is_file() {
                library::installable_folder(&dir, mixtape_fs::skill_files::SKILL_MD, Some(&root))
                    .map_err(|why| format!("Machines wouldn't install this skill: {why}."))?;
            }
        }
        Ok(())
    });
    Ok((repos, apply))
}

fn agent_proposal_review_url(w: &crate::Writer, kind: Kind) -> String {
    let origin = w.origin().trim_end_matches('/');
    match kind {
        Kind::Hook => format!("{origin}/hooks#hook-proposals"),
        Kind::Skill => format!("{origin}/skills#skill-proposals"),
        Kind::Subagent => format!("{origin}/subagents#subagent-proposals"),
        Kind::Instruction => format!("{origin}/instructions#instruction-proposals"),
        Kind::Note | Kind::Edit => format!("{origin}/proposals"),
    }
}

/// The waiting proposals as plain records for the CLI and the MCP server: what, from
/// where, where it goes and whether it can come in. Never a file's content.
pub(crate) fn listed(s: &AppState) -> Vec<serde_json::Value> {
    waiting(s)
        .iter()
        .map(|stored| {
            let r = row(s, stored);
            serde_json::json!({
                "id": r.id,
                "kind": r.kind,
                "title": r.title,
                "project": r.project,
                "machine": r.machine,
                "provenance": provenance_label(stored),
                "agent_proposed": stored.is_agent(),
                "is_edit": stored.hook_base.is_some() || stored.proposal.kind == Kind::Edit,
                "summary": stored.summary,
                "goes_to": r.dest,
                "description": r.description,
                "flags": r.risk.lines(),
                "replaces": r.replaces,
                "same": r.same,
                "blocked": r.blocked,
                "has_scripts": r.has_scripts,
                "needs_passkey": r.needs_tap,
            })
        })
        .collect()
}

/// Brings waiting proposal `id` into Knowledge as one commit by `actor`, then marks it
/// brought in (its files dropped).
///
/// Unconditionally refuses `Actor::Agent` and `Actor::Cli` for [`Kind::Hook`] proposals
/// (hooks require owner passkey confirmation in the hub browser), and refuses
/// `Actor::Agent` for [`Kind::Subagent`] proposals (subagent proposals require owner review).
pub(crate) async fn approve_as(
    s: &AppState,
    actor: change::Actor<'_>,
    id: &str,
) -> Result<change::Outcome, ChangeError> {
    approve_with_mode(s, actor, id, ApproveMode::Active).await
}

/// Brings waiting proposal `id` into Knowledge as one commit by `actor` with `mode`
/// (`Active` or `Paused` for hooks), then marks it approved and drops its staged files.
#[allow(clippy::too_many_lines)]
pub(crate) async fn approve_with_mode(
    s: &AppState,
    actor: change::Actor<'_>,
    id: &str,
    mode: ApproveMode,
) -> Result<change::Outcome, ChangeError> {
    actor.authorise(s)?;
    let w = s.writer.clone().ok_or(ChangeError::ReadOnly)?;
    let stored = w
        .proposals
        .get_waiting(id)
        .ok_or_else(|| ChangeError::Refused(GONE.to_owned()))?;
    if stored.proposal.kind == Kind::Hook {
        let review_url = format!("{}/hooks#hook-proposals", w.origin().trim_end_matches('/'));
        match actor {
            change::Actor::Agent { .. } => {
                return Err(ChangeError::Refused(format!(
                    "Agents cannot approve hook proposals. Ask the owner to review and approve it with their passkey at {review_url}."
                )));
            }
            change::Actor::Cli(_) => {
                return Err(ChangeError::Refused(format!(
                    "Hook proposals require owner passkey confirmation in the hub browser and cannot be approved via the CLI. Review it at {review_url}."
                )));
            }
            change::Actor::Owner { .. } => {}
        }
    }
    if stored.is_agent() && matches!(actor, change::Actor::Agent { .. }) {
        let review_url = agent_proposal_review_url(&w, stored.proposal.kind);
        return Err(ChangeError::Refused(format!(
            "Agents cannot approve agent-staged proposals. Ask the owner to review and approve it at {review_url}."
        )));
    }
    if stored.proposal.kind == Kind::Subagent && matches!(actor, change::Actor::Agent { .. }) {
        let review_url = format!(
            "{}/subagents#subagent-proposals",
            w.origin().trim_end_matches('/')
        );
        return Err(ChangeError::Refused(format!(
            "Agents cannot approve subagent proposals. Ask the owner to review and import it at {review_url}."
        )));
    }
    if matches!(actor, change::Actor::Agent { .. }) {
        if stored.proposal.kind == Kind::Edit {
            let review_url = format!("{}/proposals", w.origin().trim_end_matches('/'));
            return Err(ChangeError::Refused(format!(
                "Agents cannot approve edit proposals. Ask the owner to review it at {review_url}."
            )));
        }
        let r = row(s, &stored);
        let review_url = if stored.proposal.kind == Kind::Skill {
            format!(
                "{}/skills#skill-proposals",
                w.origin().trim_end_matches('/')
            )
        } else {
            format!("{}/proposals", w.origin().trim_end_matches('/'))
        };
        if r.replaces
            || (stored.proposal.kind == Kind::Skill
                && exists(s, &proposal::destination(&stored.proposal)))
        {
            return Err(ChangeError::Refused(format!(
                "Agents cannot overwrite an existing file in Mixtape via a proposal. Ask the owner to review it at {review_url}."
            )));
        }
        if stored.proposal.kind == Kind::Skill && r.has_scripts {
            return Err(ChangeError::Refused(format!(
                "Agents cannot approve skill proposals that contain scripts or executable files. Ask the owner to review and approve it with their passkey at {review_url}."
            )));
        }
        if !r.risk.is_empty() {
            return Err(ChangeError::Refused(format!(
                "The content scanner flagged this proposal ({}), so an agent cannot approve it. Ask the owner to review it at {review_url}.",
                r.risk.summary
            )));
        }
        if let Ok(files) = stored.files() {
            for (path, bytes, executable) in files {
                if stored.proposal.kind == Kind::Skill && executable {
                    return Err(ChangeError::Refused(format!(
                        "Agents cannot approve skill proposals with executable files ({path}). Ask the owner to review it at {review_url}."
                    )));
                }
                if let Ok(text) = std::str::from_utf8(&bytes)
                    && let Some(line) = mixtape_core::catalog::secret::secret_line(text)
                {
                    return Err(ChangeError::Refused(format!(
                        "{path} line {line} looks like a secret, so an agent cannot approve it."
                    )));
                }
            }
        }
    }
    let (repos, apply) = if stored.proposal.kind == Kind::Hook {
        plan_hook_approval(s, &stored, mode).map_err(ChangeError::Refused)?
    } else if stored.proposal.kind == Kind::Edit {
        plan_edit_approval(s, &stored).map_err(ChangeError::Refused)?
    } else {
        let plan = plan(s, &stored).map_err(ChangeError::Refused)?;
        crate::import::to_change(vec![plan])
    };
    let outcome = change::commit_as(s, actor, repos, apply).await?;
    let note = if stored.proposal.kind == Kind::Hook && mode == ApproveMode::Paused {
        "Approved paused into Mixtape."
    } else {
        "Brought into Mixtape."
    };
    if let Err(e) = w
        .proposals
        .decide(id, Stage::Approved, note, crate::clients::now())
    {
        tracing::warn!("brought proposal {id} in but couldn't mark it: {e}");
    }
    s.ui_events.bump();
    tracing::info!(
        "brought a {} from {} into Mixtape",
        stored.proposal.kind.word(),
        stored.machine
    );
    Ok(outcome)
}

/// Marks waiting proposal `id` declined and drops its files; the machine doesn't offer that
/// content again. The caller has checked who asks.
pub(crate) fn decline_checked(s: &AppState, id: &str) -> Result<(), ChangeError> {
    let w = s.writer.clone().ok_or(ChangeError::ReadOnly)?;
    match w.proposals.decide(
        id,
        Stage::Declined,
        "Declined on the hub.",
        crate::clients::now(),
    ) {
        Ok(true) => {
            s.ui_events.bump();
            Ok(())
        }
        Ok(false) => Err(ChangeError::Refused(GONE.to_owned())),
        Err(e) => {
            tracing::warn!("couldn't decline proposal {id}: {e}");
            Err(ChangeError::Refused(
                "The hub couldn't record that. Nothing changed.".to_owned(),
            ))
        }
    }
}

/// `POST /proposals/{id}/approve`: brings it into Knowledge as one commit, marks it
/// brought in (its files dropped), then answers like any save. Approving a [`Kind::Hook`]
/// proposal additionally requires a single-use passkey confirmation grant bound to
/// `approve_proposal:<id>` and supports `mode = "enable"` (default) or `mode = "paused"`.
pub(crate) async fn approve(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    owner: Owner<Form<DecideForm>>,
) -> Response {
    let f = &owner.body.0;
    let Some(stored) = owner.w.proposals.get_waiting(&id) else {
        return ChangeError::Refused(GONE.to_owned()).into_response(&headers);
    };
    let mode = match f.mode.trim() {
        "" | "enable" => ApproveMode::Active,
        "paused" => ApproveMode::Paused,
        _ => {
            return ChangeError::Refused("Choose Approve & Enable or Approve Paused.".to_owned())
                .into_response(&headers);
        }
    };
    if needs_confirm_grant(&stored)
        && let Err(e) = owner.require_grant(&headers, &f.grant, &confirm_approve_proposal(&id))
    {
        return change::form_error(&headers, e);
    }
    let actor = change::Actor::Owner {
        headers: &headers,
        csrf: &f.csrf,
    };
    match approve_with_mode(&s, actor, &id, mode).await {
        Ok(outcome) => {
            let done_code = if stored.proposal.kind == Kind::Hook && mode == ApproveMode::Paused {
                "proposal-paused"
            } else {
                "proposal"
            };
            let next = with_done(&back_to(&f.back), done_code);
            change::respond(&s, &headers, &outcome, &next).await
        }
        Err(e) => e.into_response(&headers),
    }
}

/// `POST /proposals/{id}/decline`: marks it declined and drops its files. The machine
/// doesn't offer that content again.
pub(crate) async fn decline(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    Owner { body: Form(f), .. }: Owner<Form<DecideForm>>,
) -> Response {
    match decline_checked(&s, &id) {
        Ok(()) => Redirect::to(&with_done(&back_to(&f.back), "declined")).into_response(),
        Err(e) => e.into_response(&headers),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::distribute::tests::{LOGIN, ORIGIN, SendHub, call, git};
    use crate::test_repo::{bearer_json, form_req};
    use axum::body::Body;
    use axum::http::{Request, StatusCode, header};
    use base64::Engine as _;

    const B64: base64::engine::GeneralPurpose = base64::engine::general_purpose::STANDARD;

    fn note_json(key: &str, file: &str, text: &str) -> String {
        serde_json::json!({
            "key": key,
            "kind": "note",
            "name": file.trim_end_matches(".md"),
            "files": [{"path": file, "content": B64.encode(text)}],
            "found": format!("~/.claude/projects/-home-u-Projects-shop/memory/{file}"),
            "project": "shop",
        })
        .to_string()
    }

    fn api(method: &str, token: Option<&str>, body: String) -> Request<Body> {
        bearer_json(method, "/api/proposals", token, Some(body))
    }

    fn form(hub: &SendHub, path: &str, signed_in: bool, csrf: &str) -> Request<Body> {
        form_req(
            path,
            signed_in.then_some(hub.cookie.as_str()),
            &format!("csrf={csrf}&back=/memory%23from-machines"),
            true,
        )
    }

    fn hex(n: usize) -> String {
        format!("{n:032x}")
    }

    /// A hub with laptop paired; its token.
    fn hub() -> (SendHub, String) {
        let hub = SendHub::new();
        let token = hub
            .writer()
            .clients
            .pair("laptop", "me", None)
            .unwrap()
            .token;
        (hub, token)
    }

    #[tokio::test]
    async fn only_a_paired_machine_sends_and_reads_its_own_proposals() {
        let (hub, token) = hub();
        let body = note_json(&hex(1), "staging.md", "Staging resets nightly.\n");
        let (status, _) = call(&hub.app, api("POST", None, body.clone())).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);
        let (status, _) = call(&hub.app, api("POST", Some(&"f".repeat(64)), body.clone())).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);
        let (status, _) = call(&hub.app, api("GET", None, String::new())).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);
        // The owner's session is not a machine.
        let (status, _) = call(&hub.app, hub.get("/api/proposals")).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);

        let (status, kept) = call(&hub.app, api("POST", Some(&token), body.clone())).await;
        assert_eq!(status, StatusCode::CREATED, "{kept}");
        let kept: proposal::Status = serde_json::from_str(&kept).unwrap();
        assert_eq!((kept.kind, kept.state), (Kind::Note, Stage::Waiting));
        let (status, again) = call(&hub.app, api("POST", Some(&token), body)).await;
        assert_eq!(
            status,
            StatusCode::OK,
            "the same key again is the same proposal"
        );
        assert_eq!(
            serde_json::from_str::<proposal::Status>(&again).unwrap(),
            kept
        );

        let other = hub.writer().clients.pair("box", "me", None).unwrap().token;
        let (_, list) = call(&hub.app, api("GET", Some(&other), String::new())).await;
        assert_eq!(list, "[]", "another machine sees none of laptop's");
        let (status, list) = call(&hub.app, api("GET", Some(&token), String::new())).await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(
            serde_json::from_str::<Vec<proposal::Status>>(&list).unwrap(),
            vec![kept]
        );
    }

    #[tokio::test]
    async fn a_key_an_oversized_body_and_a_full_queue_are_refused() {
        let (hub, token) = hub();
        let secret = note_json(
            &hex(1),
            "deploy.md",
            "Deploy\nOPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD\n",
        );
        let (status, why) = call(&hub.app, api("POST", Some(&token), secret)).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);
        assert!(
            why.contains("deploy.md looks like it holds a key (line 2)"),
            "{why}"
        );
        assert!(!why.contains("sk-proj"), "never repeated: {why}");
        assert!(!hub.home.join("state").join(crate::proposals::FILE).exists());

        let big = "x".repeat(proposal::MAX_BODY + 1);
        let (status, _) = call(&hub.app, api("POST", Some(&token), big)).await;
        assert_eq!(status, StatusCode::PAYLOAD_TOO_LARGE);
        let (status, _) = call(&hub.app, api("POST", Some(&token), "{".into())).await;
        assert_eq!(status, StatusCode::BAD_REQUEST);

        for i in 0..proposal::MAX_OPEN_PER_LOGIN {
            let body = note_json(&hex(100 + i), &format!("n{i}.md"), "N\n");
            let (status, _) = call(&hub.app, api("POST", Some(&token), body)).await;
            assert_eq!(status, StatusCode::CREATED);
        }
        let body = note_json(&hex(999), "late.md", "Late\n");
        let (status, why) = call(&hub.app, api("POST", Some(&token), body)).await;
        assert_eq!(status, StatusCode::TOO_MANY_REQUESTS, "{why}");
    }

    #[tokio::test]
    async fn bring_in_commits_the_note_and_drops_what_the_hub_kept() {
        let (hub, token) = hub();
        let text = "---\nname: staging\ndescription: Staging resets nightly\n---\nDon't keep data there.\n";
        let (status, _) = call(
            &hub.app,
            api("POST", Some(&token), note_json(&hex(1), "staging.md", text)),
        )
        .await;
        assert_eq!(status, StatusCode::CREATED);
        let id = hub.writer().proposals.waiting(&hub.writer().clients.list())[0]
            .id
            .clone();

        // Memory and Home show it, with its preview.
        let (status, page) = call(&hub.app, hub.get("/memory")).await;
        assert_eq!(status, StatusCode::OK);
        assert!(page.contains("id=\"from-machines\""), "{page}");
        assert!(page.contains("Staging resets nightly"));
        assert!(page.contains(&format!("/proposals/{id}/approve")));
        let (_, home) = call(&hub.app, hub.get("/")).await;
        assert!(
            home.contains("1 note from laptop waits to come in"),
            "{home}"
        );
        let (_, all) = call(&hub.app, hub.get("/proposals")).await;
        assert!(all.contains("staging.md"));

        // Signed out, or without the session's token: refused, nothing changes.
        let path = format!("/proposals/{id}/approve");
        let before = git(&hub.knowledge, &["rev-parse", "HEAD"]);
        let (status, _) = call(&hub.app, form(&hub, &path, false, &hub.csrf)).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        let (status, _) = call(&hub.app, form(&hub, &path, true, "wrong")).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        let (status, _) = call(
            &hub.app,
            form(&hub, &format!("/proposals/{id}/decline"), false, &hub.csrf),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_eq!(git(&hub.knowledge, &["rev-parse", "HEAD"]), before);

        let (status, body) = call(&hub.app, form(&hub, &path, true, &hub.csrf)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let done: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert_eq!(
            done["send"], false,
            "background sync sends it, never a tap per save: {done}"
        );
        assert!(done["next"].as_str().unwrap().contains("done=proposal"));
        assert_eq!(
            git(&hub.knowledge, &["log", "-1", "--format=%s"]),
            "Bring Claude Code's note staging.md on shop in from laptop"
        );
        assert_eq!(
            git(
                &hub.knowledge,
                &["show", "HEAD:memory/projects/shop/staging.md"]
            ),
            text.trim_end()
        );
        assert!(git(&hub.knowledge, &["log", "-1", "--format=%B"]).contains("Mixtape-Change: hub"));
        let kept =
            std::fs::read_to_string(hub.home.join("state").join(crate::proposals::FILE)).unwrap();
        assert!(
            !kept.contains(&B64.encode(text)),
            "its text is gone from the hub's state"
        );
        let (_, list) = call(&hub.app, api("GET", Some(&token), String::new())).await;
        assert!(list.contains("\"approved\""), "{list}");
        let (_, page) = call(&hub.app, hub.get("/memory")).await;
        assert!(!page.contains("id=\"from-machines\""));
        let (status, _) = call(&hub.app, form(&hub, &path, true, &hub.csrf)).await;
        assert_eq!(status, StatusCode::CONFLICT, "decided once");
    }

    #[tokio::test]
    async fn decline_drops_it_and_a_hook_always_waits_for_a_tap() {
        let (hub, token) = hub();
        let text = "A note to decline.\n";
        call(
            &hub.app,
            api("POST", Some(&token), note_json(&hex(1), "no.md", text)),
        )
        .await;
        let id = hub.writer().proposals.waiting(&hub.writer().clients.list())[0]
            .id
            .clone();
        let before = git(&hub.knowledge, &["rev-parse", "HEAD"]);
        let (status, _) = call(
            &hub.app,
            form(&hub, &format!("/proposals/{id}/decline"), true, &hub.csrf),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert_eq!(
            git(&hub.knowledge, &["rev-parse", "HEAD"]),
            before,
            "nothing committed"
        );
        let kept =
            std::fs::read_to_string(hub.home.join("state").join(crate::proposals::FILE)).unwrap();
        assert!(!kept.contains(&B64.encode(text)));
        let (_, list) = call(&hub.app, api("GET", Some(&token), String::new())).await;
        assert!(list.contains("\"declined\""), "{list}");
        // Sent again, it stays declined.
        let (status, again) = call(
            &hub.app,
            api("POST", Some(&token), note_json(&hex(1), "no.md", text)),
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert!(again.contains("\"declined\""));

        let hook = serde_json::json!({
            "key": hex(2), "kind": "hook", "name": "guard",
            "files": [
                {"path": "hook.toml", "content": B64.encode("event = \"pre-tool-use\"\nrun = \"run.sh\"\n")},
                {"path": "run.sh", "content": B64.encode("#!/bin/sh\nexit 0\n"), "executable": true},
            ],
            "found": "Claude Code · PreToolUse in ~/.claude/settings.json",
        })
        .to_string();
        let (status, _) = call(&hub.app, api("POST", Some(&token), hook)).await;
        assert_eq!(status, StatusCode::CREATED);
        let id = hub.writer().proposals.waiting(&hub.writer().clients.list())[0]
            .id
            .clone();
        let (_, home) = call(&hub.app, hub.get("/")).await;
        assert!(home.contains("1 hook from laptop waits for you"), "{home}");
        // Without a passkey confirmation grant, approving a hook proposal is refused.
        let (status, why) = call(
            &hub.app,
            form(&hub, &format!("/proposals/{id}/approve"), true, &hub.csrf),
        )
        .await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{why}");
        assert!(why.contains("passkey"), "{why}");
        // With a passkey confirmation grant for approve_proposal:<id>, approval succeeds.
        let cookie_hdr = format!("{}={}", crate::auth::COOKIE, hub.cookie);
        let grant = hub
            .writer()
            .test_grant(&cookie_hdr, &confirm_approve_proposal(&id));
        let (status, body) = call(
            &hub.app,
            form_req(
                &format!("/proposals/{id}/approve"),
                Some(hub.cookie.as_str()),
                &format!(
                    "csrf={}&back=/proposals&grant={grant}&mode=enable",
                    hub.csrf
                ),
                true,
            ),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let message = git(&hub.knowledge, &["log", "-1", "--format=%B"]);
        assert!(message.contains("Mixtape-Change: proposal"), "{message}");
        assert!(!message.contains("Mixtape-Change: hub"));
        let mode = git(&hub.knowledge, &["ls-files", "-s", "hooks/guard/run.sh"]);
        assert!(mode.starts_with("100755"), "{mode}");
    }

    #[tokio::test]
    async fn a_read_only_hub_takes_no_proposals() {
        let tmp = tempfile::tempdir().unwrap();
        let sources = mixtape_fs::Sources {
            home: tmp.path().to_path_buf(),
            knowledge: tmp.path().to_path_buf(),
            public_skills: None,
            projects: Vec::new(),
        };
        let app = crate::test_router(
            crate::AppState::new(sources, "hub", Vec::new(), None),
            &[LOGIN],
        );
        let (status, _) = call(
            &app,
            api(
                "POST",
                Some(&"a".repeat(64)),
                note_json(&hex(1), "a.md", "A"),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::NOT_FOUND);
        let r = Request::post(format!("/proposals/{}/approve", hex(1)))
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .body(Body::from("csrf=x"))
            .unwrap();
        let (status, _) = call(&app, r).await;
        assert_eq!(status, StatusCode::NOT_FOUND);
        let (status, page) = call(
            &app,
            Request::get("/memory")
                .header("tailscale-user-login", LOGIN)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert!(!page.contains("from-machines"));
    }

    #[test]
    fn frontmatter_gives_the_description_and_leaves_the_body() {
        let (front, body) = split_frontmatter(
            "---\nname: staging\ndescription: Staging resets nightly\n---\nDon't.\n",
        );
        assert_eq!(description(front), "Staging resets nightly");
        assert_eq!(body, "Don't.\n");
        assert_eq!(split_frontmatter("No front.\n"), ("", "No front.\n"));
    }

    #[test]
    fn back_stays_on_the_review_pages() {
        assert_eq!(
            back_to("/memory?scope=shop#from-machines"),
            "/memory?scope=shop#from-machines"
        );
        assert_eq!(back_to("/proposals"), "/proposals");
        assert_eq!(back_to("//evil.test"), "/memory#from-machines");
        assert_eq!(back_to("/settings"), "/memory#from-machines");
        assert_eq!(
            with_done("/memory?scope=shop#from-machines", "proposal"),
            "/memory?scope=shop&done=proposal#from-machines"
        );
    }

    #[tokio::test]
    #[allow(clippy::too_many_lines)]
    async fn agent_cannot_self_approve_any_agent_staged_proposal_kind() {
        let (hub, _token) = hub();
        let before = git(&hub.knowledge, &["rev-parse", "HEAD"]);
        let w = hub.writer();

        let cases = [
            (
                "note",
                proposal::NewProposal {
                    key: hex(901),
                    kind: Kind::Note,
                    name: "agent-note".to_owned(),
                    files: vec![proposal::File {
                        path: "agent-note.md".to_owned(),
                        content: B64.encode("# Note\nClean text.\n"),
                        executable: false,
                    }],
                    base: None,
                    found: "Proposed by agent".to_owned(),
                    project: None,
                },
            ),
            (
                "instruction",
                proposal::NewProposal {
                    key: hex(902),
                    kind: Kind::Instruction,
                    name: "claude-code".to_owned(),
                    files: vec![proposal::File {
                        path: "CLAUDE.md".to_owned(),
                        content: B64.encode("# Agent rule\nKeep commits focused.\n"),
                        executable: false,
                    }],
                    base: None,
                    found: "Proposed by agent".to_owned(),
                    project: None,
                },
            ),
            (
                "skill",
                proposal::NewProposal {
                    key: hex(903),
                    kind: Kind::Skill,
                    name: "agent-skill".to_owned(),
                    files: vec![proposal::File {
                        path: "SKILL.md".to_owned(),
                        content: B64.encode(
                            "---\nname: agent-skill\ndescription: Clean skill\n---\n# Body\n",
                        ),
                        executable: false,
                    }],
                    base: None,
                    found: "Proposed by agent".to_owned(),
                    project: None,
                },
            ),
            (
                "edit",
                proposal::NewProposal {
                    key: hex(904),
                    kind: Kind::Edit,
                    name: "Global AGENTS.md".to_owned(),
                    files: vec![proposal::File {
                        path: "AGENTS.md".to_owned(),
                        content: B64.encode("# Updated Global\nShorter rules.\n"),
                        executable: false,
                    }],
                    base: None,
                    found: "Proposed via MCP propose_edit".to_owned(),
                    project: None,
                },
            ),
        ];

        let mut ids = Vec::new();
        for (label, prop) in cases {
            let (stored, is_new) = w.proposals.submit_agent("laptop", prop, None, 100).unwrap();
            assert!(is_new, "{label}");
            assert!(stored.is_agent(), "{label}");
            ids.push((label, stored.id));
        }

        // Every agent-staged proposal must be refused for Actor::Agent without mutating Knowledge.
        for (label, id) in &ids {
            let err = approve_with_mode(
                &hub.state,
                change::Actor::Agent { machine: "laptop" },
                id,
                ApproveMode::Active,
            )
            .await
            .unwrap_err();
            match err {
                ChangeError::Refused(msg) => {
                    assert!(
                        msg.contains("agent-staged proposals"),
                        "unexpected refusal for {label}: {msg}"
                    );
                }
                other => panic!("expected Refused for {label}, got {other:?}"),
            }
            assert!(
                w.proposals.get_waiting(id).is_some(),
                "{label} must remain waiting"
            );
        }
        assert_eq!(
            git(&hub.knowledge, &["rev-parse", "HEAD"]),
            before,
            "Knowledge must not be mutated"
        );

        // `list_review_items` must mark every agent-staged proposal `fix = "owner"` with `id = null`.
        let list_out = crate::core_mcp::review::list_review_items(&hub.state).await;
        let crate::core_mcp::ToolOutcome::Ok(val) = list_out else {
            panic!("expected Ok from list_review_items");
        };
        let prop_items: Vec<&serde_json::Value> = val["items"]
            .as_array()
            .unwrap()
            .iter()
            .filter(|i| i["kind"] == "proposal")
            .collect();
        assert_eq!(prop_items.len(), ids.len(), "{val}");
        for item in prop_items {
            assert_eq!(item["fix"], "owner", "{item}");
            assert!(item["id"].is_null(), "{item}");
        }
    }

    #[test]
    #[allow(clippy::too_many_lines)]
    fn edit_has_scripts_detects_extensionless_scripts_and_bin_across_all_skill_prefixes() {
        let make_stored = |target: Option<EditTarget>, paths: &[&str]| Stored {
            id: hex(77),
            client_id: "agent:laptop".to_owned(),
            machine: "laptop".to_owned(),
            user: "agent".to_owned(),
            received_at: 100,
            state: Stage::Waiting,
            decided_at: None,
            note: String::new(),
            agent_proposed: true,
            hook_base: None,
            summary: Some("Add helper".to_owned()),
            edit_target: target,
            edit_base: None,
            proposal: proposal::NewProposal {
                key: hex(78),
                kind: Kind::Edit,
                name: "helper".to_owned(),
                files: paths
                    .iter()
                    .map(|p| proposal::File {
                        path: (*p).to_owned(),
                        content: B64.encode("#!/bin/sh\necho ok\n"),
                        executable: false,
                    })
                    .collect(),
                base: None,
                found: "Proposed via MCP propose_edit".to_owned(),
                project: None,
            },
        };

        let shop = Slug::new("shop").unwrap();
        let script_cases: &[(&str, Option<EditTarget>, &str)] = &[
            (
                "private scripts/run",
                Some(EditTarget::Knowledge),
                "skills/pdf/scripts/run",
            ),
            (
                "private bin/helper",
                Some(EditTarget::Knowledge),
                "skills/pdf/bin/helper",
            ),
            (
                "private Scripts/run uppercase",
                Some(EditTarget::Knowledge),
                "skills/pdf/Scripts/run",
            ),
            (
                "public logical skills/<slug>/scripts/run",
                Some(EditTarget::PublicSkills),
                "skills/pub/scripts/run",
            ),
            (
                "public logical skills/<slug>/bin/helper",
                Some(EditTarget::PublicSkills),
                "skills/pub/bin/helper",
            ),
            (
                "public bare <slug>/scripts/run",
                Some(EditTarget::PublicSkills),
                "pub/scripts/run",
            ),
            (
                "public bare <slug>/bin/helper",
                Some(EditTarget::PublicSkills),
                "pub/bin/helper",
            ),
            (
                "project logical skills/<slug>/scripts/run",
                Some(EditTarget::Project(shop.clone())),
                "skills/checkout/scripts/run",
            ),
            (
                "project logical skills/<slug>/bin/helper",
                Some(EditTarget::Project(shop.clone())),
                "skills/checkout/bin/helper",
            ),
            (
                "project .agents/skills/<slug>/scripts/run",
                Some(EditTarget::Project(shop.clone())),
                ".agents/skills/checkout/scripts/run",
            ),
            (
                "project .agents/skills/<slug>/bin/helper",
                Some(EditTarget::Project(shop.clone())),
                ".agents/skills/checkout/bin/helper",
            ),
        ];

        for (label, target, path) in script_cases {
            let s = make_stored(target.clone(), &[path]);
            assert!(
                edit_has_scripts(&s),
                "expected edit_has_scripts=true for {label} ({path})"
            );
            assert!(
                needs_confirm_grant(&s),
                "expected needs_confirm_grant=true for {label} ({path})"
            );
        }

        // Plain Markdown edits in private, public, and project skills must NOT trigger script tap.
        for (label, target, path) in [
            (
                "private guide",
                Some(EditTarget::Knowledge),
                "skills/pdf/guides/usage.md",
            ),
            (
                "public guide",
                Some(EditTarget::PublicSkills),
                "skills/pub/guides/usage.md",
            ),
            (
                "project guide",
                Some(EditTarget::Project(shop)),
                "skills/checkout/guides/usage.md",
            ),
        ] {
            let s = make_stored(target, &[path]);
            assert!(
                !edit_has_scripts(&s),
                "expected edit_has_scripts=false for {label} ({path})"
            );
            assert!(
                !needs_confirm_grant(&s),
                "expected needs_confirm_grant=false for {label} ({path})"
            );
        }
    }
}
