//! Write / propose tools for the built-in Mixtape MCP server.
//!
//! Every write validates input strictly, commits atomically via [`crate::change::commit_as`] (as an agent, `Actor::Agent`)
//! with the `Mixtape-Change: mcp` trailer, invalidates the hub's snapshot cache, and returns
//! a clear next-step URL for the owner to tap their passkey once to review and send the
//! update to all machines. No release is ever signed or stored here.

use std::collections::BTreeSet;
use std::fmt::Write as _;
use std::path::{Component, Path, PathBuf};

use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::catalog::hook_command::{OWN_FOLDER, plain_file_name};
use mixtape_core::catalog::{HookEvent, HookManifest, PLACEMENTS_FILE, SkillHome};
use mixtape_core::kernel::{HarnessKind, Slug};
use mixtape_fs::hook_carry::SCRIPT_MAX;
use mixtape_fs::library::{self, Tree, TreeFile};
use mixtape_fs::skill_files::{self, MAX_FILE_BYTES, SKILL_MD};
use serde::Deserialize;
use serde_json::{Value, json};

use crate::AppState;
use crate::change::{self, Actor, Apply, ChangeError, Outcome, RepoChange};

use super::ToolOutcome;
use super::read::{event_str, parse_skill_home};

const MAX_SKILL_FILES: usize = 50;

fn parse_event(raw: &str) -> Result<HookEvent, String> {
    match raw.trim() {
        "session-start" => Ok(HookEvent::SessionStart),
        "user-prompt" => Ok(HookEvent::UserPrompt),
        "pre-tool-use" => Ok(HookEvent::PreToolUse),
        "post-tool-use" => Ok(HookEvent::PostToolUse),
        "stop" => Ok(HookEvent::Stop),
        other => Err(format!(
            "Unknown hook event {other:?}. Use one of: session-start, user-prompt, pre-tool-use, post-tool-use, stop."
        )),
    }
}

fn repo_label(kind: &RepoKind) -> String {
    match kind {
        RepoKind::Knowledge => "knowledge".to_owned(),
        RepoKind::PublicSkills => "public-skills".to_owned(),
        RepoKind::Project(p) => format!("project:{p}"),
    }
}

/// What a write did: its outcome, the repo it went to and the files it wrote.
pub(crate) struct Written {
    pub(crate) outcome: Outcome,
    pub(crate) repo: String,
    pub(crate) files: Vec<String>,
}

/// Why a write was refused: a short reason for the gateway's use log (never an argument)
/// and the sentence for whoever asked.
pub(crate) struct Refusal {
    pub(crate) reason: &'static str,
    pub(crate) message: String,
}

/// The result of one write, shared by the MCP tools and the CLI's admin API.
pub(crate) type WriteResult = Result<Written, Refusal>;

fn refuse(reason: &'static str, message: impl Into<String>) -> WriteResult {
    Err(Refusal {
        reason,
        message: message.into(),
    })
}

#[allow(clippy::unnecessary_wraps)]
fn done(outcome: Outcome, repo: &str, files: &[String]) -> WriteResult {
    Ok(Written {
        outcome,
        repo: repo.to_owned(),
        files: files.to_vec(),
    })
}

pub(crate) fn change_refusal(e: ChangeError) -> Refusal {
    match e {
        ChangeError::ReadOnly => Refusal {
            reason: "read-only hub",
            message: "This hub is read-only.".to_owned(),
        },
        ChangeError::Forbidden => Refusal {
            reason: "forbidden",
            message: "Not authorised.".to_owned(),
        },
        ChangeError::Refused(message) => Refusal {
            reason: "refused",
            message,
        },
    }
}

/// An agent's answer: committed on the hub, waiting for the owner's passkey tap.
pub(super) fn into_tool(s: &AppState, result: WriteResult) -> ToolOutcome {
    let w = match result {
        Ok(w) => w,
        Err(r) => return ToolOutcome::err(r.reason, r.message),
    };
    let origin = s
        .writer
        .as_ref()
        .map_or_else(String::new, |w| w.origin().to_owned());
    let hub_url = if origin.is_empty() {
        "/".to_owned()
    } else {
        format!("{origin}/")
    };
    let review_url = if origin.is_empty() {
        "/send/review".to_owned()
    } else {
        format!("{origin}/send/review")
    };
    match w.outcome {
        Outcome::Committed { kinds, sha, .. } => {
            let repos: Vec<String> = if kinds.is_empty() {
                vec![w.repo.clone()]
            } else {
                kinds.iter().map(repo_label).collect()
            };
            let next_step = format!(
                "Committed to git on the hub (not yet sent to machines). Open {hub_url} (review endpoint: {review_url}) and tap your passkey once to review and send this update to all machines."
            );
            ToolOutcome::ok(json!({
                "committed": true,
                "repo": w.repo,
                "repos": repos,
                "files": w.files,
                "commit_sha": sha,
                "sent_to_machines": false,
                "hub_url": hub_url,
                "review_url": review_url,
                "next_step": next_step,
            }))
        }
        Outcome::Unchanged => ToolOutcome::ok(json!({
            "committed": false,
            "repo": w.repo,
            "files": w.files,
            "commit_sha": Value::Null,
            "sent_to_machines": false,
            "hub_url": hub_url,
            "review_url": review_url,
            "next_step": "No files changed, so nothing new was committed.",
        })),
    }
}

// ---------------------------------------------------------------- upsert_skill

#[derive(Deserialize)]
struct SkillFileInput {
    path: String,
    content: String,
}

#[derive(Deserialize)]
struct UpsertSkillArgs {
    name: String,
    #[serde(default)]
    scope: Option<String>,
    content: String,
    #[serde(default)]
    files: Vec<SkillFileInput>,
}

type PreparedSkill = (String, Vec<(String, String)>);

fn check_no_secrets(label: &str, text: &str) -> Result<(), (&'static str, String)> {
    if let Some(line) = mixtape_core::catalog::secret::secret_line(text) {
        return Err((
            "secret detected",
            format!("{label} line {line} looks like a secret; secrets never go in git."),
        ));
    }
    Ok(())
}

/// Validates the skill files before touching disk (pure of axum / `AppState`).
fn validate_skill_files(
    content: &str,
    files: &[SkillFileInput],
) -> Result<PreparedSkill, (&'static str, String)> {
    let skill_md = mixtape_core::catalog::edit::prepare(content, true)
        .map_err(|e| ("invalid input", format!("Invalid SKILL.md: {e}.")))?;
    skill_files::check_text(SKILL_MD, &skill_md).map_err(|e| ("invalid input", format!("{e}.")))?;
    check_no_secrets(SKILL_MD, &skill_md)?;
    if files.len() > MAX_SKILL_FILES {
        return Err((
            "invalid input",
            format!("At most {MAX_SKILL_FILES} supporting files can be written at once."),
        ));
    }
    let mut seen = BTreeSet::new();
    let mut prepared = Vec::with_capacity(files.len());
    for f in files {
        let rel = f.path.trim();
        if rel == SKILL_MD {
            return Err((
                "invalid input",
                "Pass SKILL.md in `content`, not in `files`.".to_owned(),
            ));
        }
        skill_files::check_path(rel).map_err(|e| ("invalid input", format!("{e}.")))?;
        let parts: Vec<&str> = rel.split('/').collect();
        if mixtape_harness::skills::starts_by_itself(&parts) {
            return Err((
                "refused",
                format!(
                    "{rel} is a file an agent would start by itself, so Mixtape refuses to write it inside a skill."
                ),
            ));
        }
        if !seen.insert(rel.to_owned()) {
            return Err(("invalid input", format!("Duplicate file path {rel:?}.")));
        }
        let text = mixtape_core::catalog::edit::prepare(&f.content, false)
            .map_err(|e| ("invalid input", format!("Invalid content for {rel}: {e}.")))?;
        skill_files::check_text(rel, &text).map_err(|e| ("invalid input", format!("{e}.")))?;
        check_no_secrets(rel, &text)?;
        prepared.push((rel.to_owned(), text));
    }
    Ok((skill_md, prepared))
}

pub(crate) async fn upsert_skill(s: &AppState, actor: Actor<'_>, args: Value) -> WriteResult {
    let args: UpsertSkillArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return refuse("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(slug) = Slug::new(args.name.trim()) else {
        return refuse(
            "invalid input",
            "Skill name must be lowercase a-z, 0-9 and single hyphens.",
        );
    };
    if slug.as_str() == mixtape_harness::mcp::CLAUDE_PLUGIN {
        return refuse(
            "invalid input",
            format!(
                "The skill name {:?} is reserved for Mixtape's MCP plugin in Claude Code.",
                mixtape_harness::mcp::CLAUDE_PLUGIN
            ),
        );
    }
    let home = match parse_skill_home(s, args.scope.as_deref().unwrap_or("private")) {
        Ok(h) => h,
        Err(msg) => return refuse("invalid input", msg),
    };
    if matches!(home, SkillHome::Public) {
        return refuse(
            "refused",
            "Public skills are managed by hand after a privacy check; upsert into \"private\" or a project scope instead.",
        );
    }
    let (skill_md, extra_files) = match validate_skill_files(&args.content, &args.files) {
        Ok(v) => v,
        Err((reason, msg)) => return refuse(reason, msg),
    };

    let (kind, root, folder, repo_name) = match &home {
        SkillHome::Private => (
            RepoKind::Knowledge,
            s.sources.knowledge.clone(),
            format!("skills/{slug}"),
            "knowledge".to_owned(),
        ),
        SkillHome::Project(p) => {
            let Some(proj) = s.sources.projects.iter().find(|x| &x.name == p) else {
                return refuse("not found", "That project isn't registered.");
            };
            (
                RepoKind::Project(p.clone()),
                proj.root.clone(),
                format!(".agents/skills/{slug}"),
                format!("project:{p}"),
            )
        }
        SkillHome::Public => unreachable!(),
    };

    let mut written_paths = vec![format!("{folder}/{SKILL_MD}")];
    for (rel, _) in &extra_files {
        written_paths.push(format!("{folder}/{rel}"));
    }
    let existed = root.join(&folder).exists();
    let message = if existed {
        format!("Update skill {slug} via MCP")
    } else {
        format!("Create skill {slug} via MCP")
    };
    let repos = vec![RepoChange {
        kind,
        root: root.clone(),
        paths: vec![PathBuf::from(&folder)],
        message,
    }];

    let apply: Apply = Box::new(move || {
        let skill_md_rel = format!("{folder}/{SKILL_MD}");
        library::write_file_mode(&root, &skill_md_rel, skill_md.as_bytes(), false)
            .map_err(|e| format!("{e}."))?;
        for (rel, text) in extra_files {
            let full_rel = format!("{folder}/{rel}");
            let keep_exec = std::fs::symlink_metadata(root.join(&full_rel))
                .ok()
                .filter(std::fs::Metadata::is_file)
                .is_some_and(|m| {
                    use std::os::unix::fs::PermissionsExt as _;
                    m.permissions().mode() & 0o111 != 0
                });
            library::write_file_mode(&root, &full_rel, text.as_bytes(), keep_exec)
                .map_err(|e| format!("{e}."))?;
        }
        library::installable_folder(&root.join(&folder), SKILL_MD, Some(&root))
            .map_err(|why| format!("Machines wouldn't install this skill: {why}."))?;
        Ok(())
    });

    match change::commit_as(s, actor, repos, apply).await {
        Ok(outcome) => done(outcome, &repo_name, &written_paths),
        Err(e) => Err(change_refusal(e)),
    }
}

// ---------------------------------------------------------------- delete_skill

#[derive(Deserialize)]
struct DeleteSkillArgs {
    name: String,
    #[serde(default)]
    scope: Option<String>,
}

pub(crate) async fn delete_skill(s: &AppState, actor: Actor<'_>, args: Value) -> WriteResult {
    let args: DeleteSkillArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return refuse("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(slug) = Slug::new(args.name.trim()) else {
        return refuse("invalid input", "Skill name must be a valid slug.");
    };
    let home = match parse_skill_home(s, args.scope.as_deref().unwrap_or("private")) {
        Ok(h) => h,
        Err(msg) => return refuse("invalid input", msg),
    };
    if matches!(home, SkillHome::Public) {
        return refuse(
            "refused",
            "Public skills are managed by hand after a privacy check; delete private or project skills instead.",
        );
    }
    let (repo_name, rel) = match &home {
        SkillHome::Private => ("knowledge".to_owned(), format!("skills/{slug}")),
        SkillHome::Project(p) => (format!("project:{p}"), format!(".agents/skills/{slug}")),
        SkillHome::Public => unreachable!(),
    };
    match crate::skill_ops::delete_skills(s, actor, vec![(home, slug)]).await {
        Ok(outcome) => done(outcome, &repo_name, &[rel]),
        Err(e) => Err(change_refusal(e)),
    }
}

// ---------------------------------------------------------------- set_skill_placement

#[derive(Default)]
enum OnlyProjectsUpdate {
    #[default]
    Unchanged,
    Clear,
    Set(Vec<String>),
}

impl<'de> Deserialize<'de> for OnlyProjectsUpdate {
    fn deserialize<D>(d: D) -> Result<Self, D::Error>
    where
        D: serde::Deserializer<'de>,
    {
        Ok(match Option::<Vec<String>>::deserialize(d)? {
            None => Self::Clear,
            Some(list) => Self::Set(list),
        })
    }
}

#[derive(Deserialize)]
struct SetPlacementArgs {
    name: String,
    #[serde(default)]
    scope: Option<String>,
    #[serde(default)]
    agents_off: Option<Vec<String>>,
    #[serde(default)]
    only_projects: OnlyProjectsUpdate,
}

fn parse_agents_off(list: Vec<String>) -> Result<BTreeSet<HarnessKind>, String> {
    let mut set = BTreeSet::new();
    for raw in list {
        let kind = raw
            .trim()
            .parse::<HarnessKind>()
            .ok()
            .filter(|k| !k.is_host());
        let Some(k) = kind else {
            return Err(format!("Unknown agent {raw:?} in agents_off."));
        };
        set.insert(k);
    }
    Ok(set)
}

enum ResolvedOnlyProjects {
    Unchanged,
    Set(Option<BTreeSet<Slug>>),
}

fn parse_only_projects(
    s: &AppState,
    home: &SkillHome,
    update: OnlyProjectsUpdate,
) -> Result<ResolvedOnlyProjects, String> {
    match update {
        OnlyProjectsUpdate::Unchanged => Ok(ResolvedOnlyProjects::Unchanged),
        OnlyProjectsUpdate::Clear => Ok(ResolvedOnlyProjects::Set(None)),
        OnlyProjectsUpdate::Set(list) => {
            if matches!(home, SkillHome::Project(_)) {
                return Err("`only_projects` applies only to Global skills.".to_owned());
            }
            let mut set = BTreeSet::new();
            for raw in list {
                let Ok(p) = Slug::new(raw.trim()) else {
                    return Err(format!("Invalid project slug {raw:?} in only_projects."));
                };
                if !s.sources.projects.iter().any(|x| x.name == p) {
                    return Err(format!("Project {p} is not registered on this hub."));
                }
                set.insert(p);
            }
            Ok(ResolvedOnlyProjects::Set(Some(set)))
        }
    }
}

pub(crate) async fn set_skill_placement(
    s: &AppState,
    actor: Actor<'_>,
    args: Value,
) -> WriteResult {
    let args: SetPlacementArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return refuse("invalid arguments", format!("Invalid arguments: {e}")),
    };
    if args.agents_off.is_none() && matches!(args.only_projects, OnlyProjectsUpdate::Unchanged) {
        return refuse(
            "invalid input",
            "Specify `agents_off`, `only_projects`, or both.",
        );
    }
    let Ok(slug) = Slug::new(args.name.trim()) else {
        return refuse("invalid input", "Skill name must be a valid slug.");
    };
    let home = match parse_skill_home(s, args.scope.as_deref().unwrap_or("private")) {
        Ok(h) => h,
        Err(msg) => return refuse("invalid input", msg),
    };
    let Ok(catalog) = s.catalog().await else {
        return refuse("snapshot failed", "Couldn't read the Mixtape store.");
    };
    if !catalog
        .skills
        .iter()
        .any(|sk| sk.home == home && sk.name == slug)
    {
        return refuse(
            "not found",
            format!("Skill {slug} was not found in scope {}.", home.key()),
        );
    }
    let agents_off = match args.agents_off.map(parse_agents_off).transpose() {
        Ok(v) => v,
        Err(msg) => return refuse("invalid input", msg),
    };
    let only_projects = match parse_only_projects(s, &home, args.only_projects) {
        Ok(v) => v,
        Err(msg) => return refuse("invalid input", msg),
    };

    let root = s.sources.knowledge.clone();
    let repos = vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: root.clone(),
        paths: vec![PathBuf::from(PLACEMENTS_FILE)],
        message: format!("Update placement for {slug} via MCP"),
    }];
    let apply: Apply = Box::new(move || {
        change::rewrite_placements(&root, |placements| {
            let mut p = placements.of(&home, &slug).clone();
            if let Some(off) = agents_off {
                p.off = off;
            }
            if let ResolvedOnlyProjects::Set(only) = only_projects {
                p.only_projects = only;
            }
            placements.set(&home, &slug, p);
            Ok(())
        })
    });
    match change::commit_as(s, actor, repos, apply).await {
        Ok(outcome) => done(outcome, "knowledge", &[PLACEMENTS_FILE.to_owned()]),
        Err(e) => Err(change_refusal(e)),
    }
}

// ---------------------------------------------------------------- upsert_hook

#[derive(Deserialize)]
struct UpsertHookArgs {
    name: String,
    event: String,
    #[serde(default)]
    description: Option<String>,
    #[serde(default)]
    matcher: Option<String>,
    #[serde(default)]
    timeout: Option<u32>,
    #[serde(default)]
    harnesses: Option<Vec<String>>,
    #[serde(default)]
    machines: Option<Vec<String>>,
    script_filename: String,
    script_content: String,
}

struct PreparedHook {
    slug: Slug,
    manifest_toml: String,
    run_sh: String,
    script_filename: String,
    script_content: String,
}

fn parse_hook_harnesses(
    harnesses: Option<Vec<String>>,
) -> Result<Option<Vec<HarnessKind>>, (&'static str, String)> {
    let Some(list) = harnesses else {
        return Ok(None);
    };
    if list.is_empty() {
        return Err((
            "invalid input",
            "`harnesses` must not be empty; omit it to apply to all harnesses.".to_owned(),
        ));
    }
    let mut out = Vec::with_capacity(list.len());
    for raw in list {
        let kind = raw
            .trim()
            .parse::<HarnessKind>()
            .ok()
            .filter(|k| !k.is_host())
            .ok_or_else(|| {
                (
                    "invalid input",
                    format!("Unknown harness {raw:?} in harnesses."),
                )
            })?;
        if !out.contains(&kind) {
            out.push(kind);
        }
    }
    Ok(Some(out))
}

fn parse_hook_machines(
    machines: Option<Vec<String>>,
) -> Result<Option<Vec<String>>, (&'static str, String)> {
    let Some(list) = machines else {
        return Ok(None);
    };
    if list.is_empty() {
        return Err((
            "invalid input",
            "`machines` must not be empty; omit it to run on every machine.".to_owned(),
        ));
    }
    let mut out = Vec::with_capacity(list.len());
    for raw in list {
        let m = raw.trim();
        if m.is_empty() || m.len() > 128 || m.chars().any(char::is_control) {
            return Err((
                "invalid input",
                format!("Invalid machine name {raw:?} in machines."),
            ));
        }
        if mixtape_core::catalog::secret::looks_secret(m) {
            return Err((
                "secret detected",
                "machines contains a value that looks like a secret; secrets never go in git."
                    .to_owned(),
            ));
        }
        if !out.iter().any(|x: &String| x.eq_ignore_ascii_case(m)) {
            out.push(m.to_owned());
        }
    }
    Ok(Some(out))
}

fn check_single_line_field(value: &str, label: &str) -> Result<(), (&'static str, String)> {
    if value.len() > 256 || value.contains(['\n', '\r']) || value.chars().any(char::is_control) {
        return Err((
            "invalid input",
            format!("{label} must be a single line of at most 256 characters."),
        ));
    }
    if mixtape_core::catalog::secret::looks_secret(value) {
        return Err((
            "secret detected",
            format!("{label} looks like a secret; secrets never go in git."),
        ));
    }
    Ok(())
}

fn render_hook_toml(
    description: &str,
    event: HookEvent,
    matcher: Option<&str>,
    timeout: Option<u32>,
    harnesses: Option<&[HarnessKind]>,
    machines: Option<&[String]>,
) -> Result<String, (&'static str, String)> {
    let q = |v: &str| toml::Value::String(v.to_owned()).to_string();
    let mut manifest_toml = format!(
        "description = {}\nevent = \"{}\"\n",
        q(description),
        event_str(event)
    );
    if let Some(m) = matcher {
        let _ = writeln!(manifest_toml, "matcher = {}", q(m));
    }
    let _ = writeln!(manifest_toml, "run = \"run.sh\"");
    if let Some(t) = timeout {
        if t == 0 || t > 3600 {
            return Err((
                "invalid input",
                "`timeout` must be between 1 and 3600 seconds.".to_owned(),
            ));
        }
        let _ = writeln!(manifest_toml, "timeout = {t}");
    }
    if let Some(list) = harnesses {
        let items: Vec<String> = list.iter().map(|k| q(k.id())).collect();
        let _ = writeln!(manifest_toml, "harnesses = [{}]", items.join(", "));
    }
    if let Some(list) = machines {
        let items: Vec<String> = list.iter().map(|m| q(m)).collect();
        let _ = writeln!(manifest_toml, "machines = [{}]", items.join(", "));
    }
    toml::from_str::<HookManifest>(&manifest_toml).map_err(|e| {
        (
            "invalid input",
            format!("Invalid hook.toml: {}", e.message()),
        )
    })?;
    Ok(manifest_toml)
}

/// Validates and builds `hook.toml`, `run.sh`, and the carried script (pure of axum / `AppState`).
fn prepare_hook(args: UpsertHookArgs) -> Result<PreparedHook, (&'static str, String)> {
    let slug = Slug::new(args.name.trim()).map_err(|_| {
        (
            "invalid input",
            "Hook name must be lowercase a-z, 0-9 and single hyphens.".to_owned(),
        )
    })?;
    let event = parse_event(&args.event).map_err(|m| ("invalid input", m))?;
    let description = args
        .description
        .as_deref()
        .map(str::trim)
        .filter(|d| !d.is_empty())
        .map_or_else(|| format!("Hook {slug}"), str::to_owned);
    check_single_line_field(&description, "Description")?;
    let matcher = args
        .matcher
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty())
        .map(str::to_owned);
    if let Some(m) = &matcher {
        check_single_line_field(m, "Matcher")?;
    }
    let harnesses = parse_hook_harnesses(args.harnesses)?;
    let machines = parse_hook_machines(args.machines)?;
    let script_filename = args.script_filename.trim().to_owned();
    if !plain_file_name(&script_filename)
        || script_filename.eq_ignore_ascii_case("hook.toml")
        || script_filename.eq_ignore_ascii_case("run.sh")
    {
        return Err((
            "invalid input",
            "`script_filename` must be a plain file name (letters, digits, '.', '_', '-') and not hook.toml or run.sh."
                .to_owned(),
        ));
    }
    let script_content = mixtape_core::catalog::edit::prepare(&args.script_content, false)
        .map_err(|e| ("invalid input", format!("Invalid script_content: {e}.")))?;
    if script_content.is_empty() {
        return Err((
            "invalid input",
            "`script_content` must not be empty.".to_owned(),
        ));
    }
    if script_content.len() as u64 > SCRIPT_MAX {
        return Err((
            "invalid input",
            "`script_content` exceeds the 256 KiB limit.".to_owned(),
        ));
    }
    // Never let secrets enter git: report only the line number, never the line's text.
    if let Some(line) = mixtape_core::catalog::secret::secret_line(&script_content) {
        return Err((
            "secret detected",
            format!("script_content line {line} looks like a secret; secrets never go in git."),
        ));
    }

    let manifest_toml = render_hook_toml(
        &description,
        event,
        matcher.as_deref(),
        args.timeout,
        harnesses.as_deref(),
        machines.as_deref(),
    )?;
    // Uses Mixtape's OWN_FOLDER wrapper form so mixtaped recognises the carried script
    // inside the hook's folder on every machine without flagging a relative path.
    let run_sh = format!("#!/bin/sh\nexec {OWN_FOLDER}{script_filename}\"\n");

    Ok(PreparedHook {
        slug,
        manifest_toml,
        run_sh,
        script_filename,
        script_content,
    })
}

pub(crate) async fn upsert_hook(s: &AppState, actor: Actor<'_>, args: Value) -> WriteResult {
    let args: UpsertHookArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return refuse("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let hook = match prepare_hook(args) {
        Ok(h) => h,
        Err((reason, msg)) => return refuse(reason, msg),
    };

    let root = s.sources.knowledge.clone();
    let rel = format!("hooks/{}", hook.slug);
    let existed = root.join(&rel).exists();
    let files = vec![
        format!("{rel}/hook.toml"),
        format!("{rel}/run.sh"),
        format!("{rel}/{}", hook.script_filename),
    ];
    let message = if existed {
        format!("Update hook {} via MCP", hook.slug)
    } else {
        format!("Add hook {} via MCP", hook.slug)
    };
    let repos = vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: root.clone(),
        paths: vec![PathBuf::from(&rel)],
        message,
    }];
    let tree = Tree {
        files: vec![
            TreeFile {
                rel: PathBuf::from("hook.toml"),
                bytes: hook.manifest_toml.into_bytes(),
                executable: false,
            },
            TreeFile {
                rel: PathBuf::from("run.sh"),
                bytes: hook.run_sh.into_bytes(),
                executable: true,
            },
            TreeFile {
                rel: PathBuf::from(&hook.script_filename),
                bytes: hook.script_content.into_bytes(),
                executable: true,
            },
        ],
        skipped: Vec::new(),
    };
    let apply: Apply = Box::new(move || {
        if std::fs::symlink_metadata(root.join(&rel)).is_ok() {
            library::remove_tree(&root, &rel).map_err(|e| format!("{e}."))?;
        }
        library::write_tree(&root, &rel, &tree).map_err(|e| format!("{e}."))?;
        Ok(())
    });
    match change::commit_as(s, actor, repos, apply).await {
        Ok(outcome) => done(outcome, "knowledge", &files),
        Err(e) => Err(change_refusal(e)),
    }
}

// ---------------------------------------------------------------- upsert_instruction

#[derive(Deserialize)]
struct UpsertInstructionArgs {
    #[serde(default)]
    scope: Option<String>,
    #[serde(default)]
    file: Option<String>,
    content: String,
}

pub(crate) async fn upsert_instruction(s: &AppState, actor: Actor<'_>, args: Value) -> WriteResult {
    let args: UpsertInstructionArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return refuse("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let scope_raw = args.scope.as_deref().map_or("global", str::trim);
    let file = args
        .file
        .as_deref()
        .map(str::trim)
        .filter(|f| !f.is_empty())
        .unwrap_or("AGENTS.md");
    let content = match mixtape_core::catalog::edit::prepare(&args.content, false) {
        Ok(c) => c,
        Err(e) => return refuse("invalid input", format!("Invalid content: {e}.")),
    };
    if let Err((reason, msg)) = check_no_secrets(file, &content) {
        return refuse(reason, msg);
    }
    let (kind, root, file_name, repo_name, message) =
        if scope_raw.is_empty() || scope_raw.eq_ignore_ascii_case("global") {
            if file != "AGENTS.md" {
                return refuse(
                    "invalid input",
                    "Global instructions only support AGENTS.md.",
                );
            }
            (
                RepoKind::Knowledge,
                s.sources.knowledge.clone(),
                "AGENTS.md".to_owned(),
                "knowledge".to_owned(),
                "Update Global AGENTS.md via MCP".to_owned(),
            )
        } else {
            let Ok(slug) = Slug::new(scope_raw) else {
                return refuse(
                    "invalid input",
                    "Scope must be \"global\" or a registered project slug.",
                );
            };
            if !matches!(file, "AGENTS.md" | "CLAUDE.md") {
                return refuse(
                    "invalid input",
                    "Project instruction file must be AGENTS.md or CLAUDE.md.",
                );
            }
            let Some(proj) = s.sources.projects.iter().find(|p| p.name == slug) else {
                return refuse(
                    "not found",
                    format!("Project {slug} is not registered on this hub."),
                );
            };
            (
                RepoKind::Project(slug.clone()),
                proj.root.clone(),
                file.to_owned(),
                format!("project:{slug}"),
                format!("Update {slug}/{file} via MCP"),
            )
        };

    let rel = file_name.clone();
    let repos = vec![RepoChange {
        kind,
        root: root.clone(),
        paths: vec![PathBuf::from(&rel)],
        message,
    }];
    let apply: Apply = Box::new(move || {
        library::write_file(&root, &rel, content.as_bytes()).map_err(|e| format!("{e}."))
    });
    match change::commit_as(s, actor, repos, apply).await {
        Ok(outcome) => done(outcome, &repo_name, &[file_name]),
        Err(e) => Err(change_refusal(e)),
    }
}

// ---------------------------------------------------------------- upsert_memory

#[derive(Deserialize)]
struct UpsertMemoryArgs {
    name: String,
    content: String,
}

/// Resolves a memory note `name` into a validated repo-relative path under `memory/`.
fn resolve_memory_path(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() || trimmed.len() > 256 || trimmed.contains(['\0', '\\', '\r', '\n']) {
        return Err("Invalid memory note name.".to_owned());
    }
    let rel = if trimmed.starts_with("memory/") {
        if Path::new(trimmed)
            .extension()
            .is_some_and(|e| e.eq_ignore_ascii_case("md"))
        {
            trimmed.to_owned()
        } else {
            format!("{trimmed}.md")
        }
    } else if !trimmed.contains('/') {
        let stem = trimmed.strip_suffix(".md").unwrap_or(trimmed);
        let slug = Slug::new(stem).map_err(|_| {
            "Memory note name must be a slug (lowercase a-z, 0-9, hyphens) or a path under memory/."
                .to_owned()
        })?;
        format!("memory/{slug}.md")
    } else {
        return Err(
            "Memory note name must be a slug (e.g. \"deploy-notes\") or start with \"memory/\"."
                .to_owned(),
        );
    };
    if !crate::memory_ops::validate_memory_rel(&rel) {
        return Err(format!(
            "{rel:?} is not an allowed memory note path (must be a plain .md file under memory/, not index.md or MEMORY.md)."
        ));
    }
    let no_hidden = Path::new(&rel).components().all(|c| match c {
        Component::Normal(n) => !n.to_string_lossy().starts_with('.'),
        _ => false,
    });
    if !no_hidden || rel.contains("//") {
        return Err(format!(
            "{rel:?} contains hidden or non-canonical segments."
        ));
    }
    Ok(rel)
}

pub(crate) async fn upsert_memory(s: &AppState, actor: Actor<'_>, args: Value) -> WriteResult {
    let args: UpsertMemoryArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return refuse("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let rel = match resolve_memory_path(&args.name) {
        Ok(r) => r,
        Err(msg) => return refuse("invalid input", msg),
    };
    let content = match mixtape_core::catalog::edit::prepare(&args.content, true) {
        Ok(c) => c,
        Err(e) => {
            return refuse("invalid input", format!("Invalid memory content: {e}."));
        }
    };
    if content.len() as u64 > MAX_FILE_BYTES {
        return refuse("invalid input", "Memory note exceeds 256 KiB.");
    }
    if let Err((reason, msg)) = check_no_secrets(&rel, &content) {
        return refuse(reason, msg);
    }
    let root = s.sources.knowledge.clone();
    let existed = root.join(&rel).exists();
    let stem = Path::new(&rel)
        .file_stem()
        .and_then(|n| n.to_str())
        .unwrap_or("note");
    let message = if existed {
        format!("Update memory {stem} via MCP")
    } else {
        format!("Create memory {stem} via MCP")
    };
    let rel_for_apply = rel.clone();
    let repos = vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: root.clone(),
        paths: vec![PathBuf::from(&rel)],
        message,
    }];
    let apply: Apply = Box::new(move || {
        library::write_file(&root, &rel_for_apply, content.as_bytes()).map_err(|e| format!("{e}."))
    });
    match change::commit_as(s, actor, repos, apply).await {
        Ok(outcome) => done(outcome, "knowledge", &[rel]),
        Err(e) => Err(change_refusal(e)),
    }
}

// ---------------------------------------------------------------- set_skill_agents

#[derive(Deserialize)]
struct SetAgentsArgs {
    name: String,
    #[serde(default)]
    scope: Option<String>,
    #[serde(default)]
    agent: Option<String>,
    on: bool,
}

pub(crate) async fn set_skill_agents(s: &AppState, actor: Actor<'_>, args: Value) -> WriteResult {
    let args: SetAgentsArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return refuse("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let Ok(slug) = Slug::new(args.name.trim()) else {
        return refuse("invalid input", "Skill name must be a valid slug.");
    };
    let home = match parse_skill_home(s, args.scope.as_deref().unwrap_or("private")) {
        Ok(h) => h,
        Err(msg) => return refuse("invalid input", msg),
    };
    let agent = match args.agent.as_deref().map(str::trim) {
        None | Some("" | "all") => None,
        Some(id) => match id.parse::<HarnessKind>().ok().filter(|k| !k.is_host()) {
            Some(k) => Some(k),
            None => return refuse("invalid input", format!("Unknown agent {id:?}.")),
        },
    };
    let Ok(catalog) = s.catalog().await else {
        return refuse("snapshot failed", "Couldn't read the Mixtape store.");
    };
    if !catalog
        .skills
        .iter()
        .any(|k| k.home == home && k.name == slug)
    {
        return refuse(
            "not found",
            format!("Skill {slug} was not found in scope {}.", home.key()),
        );
    }
    match crate::skills_place::set_agents(s, actor, vec![(home, slug)], agent, args.on).await {
        Ok(outcome) => done(outcome, "knowledge", &[PLACEMENTS_FILE.to_owned()]),
        Err(e) => Err(change_refusal(e)),
    }
}

// ---------------------------------------------------------------- add_skill_from_github

#[derive(Deserialize)]
struct FromGithubArgs {
    repo: String,
    #[serde(default)]
    git_ref: Option<String>,
    #[serde(default)]
    target: Option<String>,
    #[serde(default)]
    names: Vec<String>,
}

pub(crate) async fn add_skill_from_github(
    s: &AppState,
    actor: Actor<'_>,
    args: Value,
) -> WriteResult {
    let args: FromGithubArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return refuse("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let target = args
        .target
        .as_deref()
        .unwrap_or("private")
        .trim()
        .to_owned();
    let result = crate::updates::discover::install_named(
        s,
        actor,
        &args.repo,
        args.git_ref.as_deref(),
        &target,
        &args.names,
    )
    .await;
    let repo = if target.is_empty() || target == "private" || target == "global" {
        "knowledge".to_owned()
    } else {
        format!("project:{target}")
    };
    match result {
        Ok((outcome, names)) => done(outcome, &repo, &names),
        Err(e) => Err(change_refusal(e)),
    }
}
