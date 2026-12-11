//! Creating and editing a Global hook (`<knowledge>/hooks/<name>/`, decision 0011) from the
//! hub's editor. Each function checks the owner's input and returns the change for
//! [`crate::change::commit_change`] (its repos and its apply step); it takes no axum or
//! `AppState` types, so another front end can use it as it is. The apply step runs under
//! the git lock and checks again what it depends on (the folder is still free, or still
//! what the editor loaded), so a change made meanwhile refuses rather than being lost.
//!
//! A new or edited hook reaches machines only in a signed update, and the check before
//! sending (`review`, decision 0040) lists it with its script, since it reads hooks from
//! the commits the update pins: nothing here needs to tell it.

use std::collections::BTreeSet;
use std::path::{Path, PathBuf};

use base64::Engine as _;
use mixtape_core::catalog::HookEvent;
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::catalog::hook_command::{OWN_FOLDER, plain_file_name};
use mixtape_core::catalog::secret::{looks_secret, secret_line};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_core::proposal::{self, File as ProposalFile, Kind, NewProposal};
use mixtape_core::scan::{self, Format};
use mixtape_fs::hook_files::{self, Fields, MANIFEST};
use mixtape_fs::library::{self, Tree, TreeFile};
use serde::Deserialize;
use serde_json::{Value, json};

use crate::AppState;
use crate::change::{self, Actor, Apply, RepoChange};
use crate::core_mcp::ToolOutcome;
use crate::core_mcp::write::{WriteResult, change_refusal, done, refuse};
use crate::import::{Plan, Write};
use crate::proposals::Refusal as ProposalRefusal;

/// The wrapper a CLI-written hook's manifest runs; it execs the carried script.
const RUN_SH: &str = "run.sh";
/// Maximum carried helper files allowed in one staged hook proposal.
const MAX_PROPOSED_HELPER_FILES: usize = 20;

/// What the owner typed: the manifest's fields and the script's text.
#[derive(Clone, Debug)]
pub(crate) struct HookInput {
    pub fields: Fields,
    pub script: String,
}

/// The script with Windows line ends made plain, so `#!/bin/sh\r` still runs.
pub(crate) fn plain_script(text: &str) -> String {
    text.replace("\r\n", "\n")
}

/// The script secret detector (`mixtape_core::catalog::secret::secret_line`, the one Bring
/// in uses) over both files: secrets never go in git. `Err` names the file and line
/// without repeating it.
pub(crate) fn secret_check(manifest: &str, script: &str) -> Result<(), String> {
    for (what, text) in [("script", script), ("hook.toml", manifest)] {
        if let Some(line) = secret_line(text) {
            return Err(format!(
                "Line {line} of the {what} looks like a key, token or password; secrets never go in git. Read it from an environment variable instead, such as \"$MY_TOKEN\"."
            ));
        }
    }
    Ok(())
}

/// Why [`checked`] refused a hook: the sentence for the owner, and whether it was a secret
/// (the MCP server's use log records that reason apart from the others).
#[derive(Debug)]
pub(crate) struct Refused {
    pub secret: bool,
    pub message: String,
}

impl From<Refused> for String {
    fn from(r: Refused) -> Self {
        r.message
    }
}

/// Checks the input and returns the manifest text and script to write. Every front end
/// (the hub's editor, the CLI and the built-in MCP server) checks a hook here, so they
/// refuse the same things.
pub(crate) fn checked(input: &HookInput) -> Result<(String, String), Refused> {
    let invalid = |message| Refused {
        secret: false,
        message,
    };
    let manifest = hook_files::manifest_text(&input.fields).map_err(invalid)?;
    let script = plain_script(&input.script);
    hook_files::check_script(&script).map_err(invalid)?;
    secret_check(&manifest, &script).map_err(|message| Refused {
        secret: true,
        message,
    })?;
    Ok((manifest, script))
}

fn change(knowledge: &Path, name: &Slug, message: String) -> Vec<RepoChange> {
    vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: knowledge.to_path_buf(),
        paths: vec![PathBuf::from(hook_files::folder_rel(name))],
        message,
    }]
}

/// A new hook `name`: its `hook.toml` and an executable script, as one new folder.
/// Refused when the name is taken by anything in `hooks/` (a folder, file or link).
pub(crate) fn plan_create(
    knowledge: &Path,
    name: &Slug,
    input: &HookInput,
) -> Result<(Vec<RepoChange>, Apply), String> {
    let (manifest, script) = checked(input)?;
    let rel = hook_files::folder_rel(name);
    let taken = |root: &Path, rel: &str| std::fs::symlink_metadata(root.join(rel)).is_ok();
    if taken(knowledge, &rel) {
        return Err(format!(
            "Mixtape has a hook called {name} already; pick another name."
        ));
    }
    let run = input.fields.run.clone();
    let root = knowledge.to_path_buf();
    let name_text = name.to_string();
    let apply: Apply = Box::new(move || {
        if taken(&root, &rel) {
            return Err(format!(
                "A hook called {name_text} appeared meanwhile; pick another name."
            ));
        }
        let file = |rel: &str, text: String, executable: bool| TreeFile {
            rel: PathBuf::from(rel),
            bytes: text.into_bytes(),
            executable,
        };
        let tree = Tree {
            files: vec![file(MANIFEST, manifest, false), file(&run, script, true)],
            skipped: Vec::new(),
        };
        library::write_tree(&root, &rel, &tree).map_err(|e| format!("{e}."))
    });
    Ok((
        change(knowledge, name, format!("Create hook {name} in Mixtape")),
        apply,
    ))
}

/// New text for hook `name` as the editor loaded it (`base`, [`hook_files::Loaded::base`]).
/// The script keeps the name its manifest gives it and stays executable; `replaces` is
/// carried from the manifest on disk, never from the form. Refused when the hook holds a
/// link or changed since it was loaded.
pub(crate) fn plan_edit(
    knowledge: &Path,
    name: &Slug,
    input: &HookInput,
    base: &str,
) -> Result<(Vec<RepoChange>, Apply), String> {
    let loaded = hook_files::read(knowledge, name)?;
    let fields = Fields {
        run: loaded.manifest.run.clone(),
        replaces: loaded.manifest.replaces.clone(),
        machines: loaded.manifest.machines.clone(),
        ..input.fields.clone()
    };
    let input = HookInput {
        fields,
        script: input.script.clone(),
    };
    let (manifest, script) = checked(&input)?;
    let root = knowledge.to_path_buf();
    let slug = name.clone();
    let base = base.to_owned();
    let apply: Apply = Box::new(move || {
        let now = hook_files::read(&root, &slug)?;
        if now.base != base || now.manifest.run != input.fields.run {
            return Err(format!(
                "hooks/{slug} changed since you opened it. Copy what you need and reload."
            ));
        }
        let dir = hook_files::folder_rel(&slug);
        let fail = |e: library::LibraryError| format!("{e}.");
        library::write_file(&root, &format!("{dir}/{MANIFEST}"), manifest.as_bytes())
            .map_err(fail)?;
        library::write_file_mode(
            &root,
            &format!("{dir}/{}", input.fields.run),
            script.as_bytes(),
            true,
        )
        .map_err(fail)
    });
    Ok((
        change(knowledge, name, format!("Edit hook {name} in Mixtape")),
        apply,
    ))
}

struct HookLocation {
    slug: Slug,
    kind: RepoKind,
    root: PathBuf,
    hooks_dir: &'static str,
    project_name: Option<Slug>,
}

fn resolve_hook_location(
    sources: &mixtape_fs::Sources,
    scope: &str,
    name: &str,
    manual_action: &str,
) -> Result<HookLocation, String> {
    let slug = Slug::new(name).map_err(|_| "That isn't a hook Mixtape knows.".to_owned())?;
    // A project named `global` would share the Global hooks' address.
    if scope == "global" && sources.projects.iter().any(|p| p.name.as_str() == scope) {
        return Err(format!(
            "A project is named global, so Mixtape can't tell which hook this is; {manual_action} it by hand."
        ));
    }
    if scope == "global" {
        Ok(HookLocation {
            slug,
            kind: RepoKind::Knowledge,
            root: sources.knowledge.clone(),
            hooks_dir: hook_files::DIR,
            project_name: None,
        })
    } else {
        let project = sources
            .projects
            .iter()
            .find(|p| p.name.as_str() == scope)
            .ok_or_else(|| "That isn't a project Mixtape knows.".to_owned())?;
        Ok(HookLocation {
            slug,
            kind: RepoKind::Project(project.name.clone()),
            root: project.root.clone(),
            hooks_dir: hook_files::PROJECT_DIR,
            project_name: Some(project.name.clone()),
        })
    }
}

/// Pauses or enables hook `name` in `scope` (`"global"` or a registered project slug) by
/// updating only `enabled` in its `hook.toml` and leaving its script untouched.
///
/// Refuses symlinks (in the hooks folder, hook folder, or inside it), invalid manifests,
/// and unknown scopes. When the hook is already in the requested state, `apply` writes
/// nothing so [`mixtape_fs::change::run_with`] returns `Outcome::Unchanged`.
pub(crate) fn plan_set_enabled(
    sources: &mixtape_fs::Sources,
    scope: &str,
    name: &str,
    enabled: bool,
) -> Result<(Vec<RepoChange>, Apply), String> {
    let loc = resolve_hook_location(sources, scope, name, "edit")?;
    let verb = if enabled { "Enable" } else { "Pause" };
    let message = match &loc.project_name {
        None => format!("{verb} hook {} in Mixtape", loc.slug),
        Some(project) => format!("{verb} hook {} in {project} in Mixtape", loc.slug),
    };
    let loaded = hook_files::read_in(&loc.root, loc.hooks_dir, &loc.slug)?;
    let fields = Fields {
        enabled,
        ..Fields::of(&loaded.manifest)
    };
    let manifest = hook_files::manifest_text(&fields)?;
    secret_check(&manifest, "")?;

    let rel_dir = hook_files::folder_rel_in(loc.hooks_dir, &loc.slug);
    let manifest_rel = format!("{rel_dir}/{MANIFEST}");
    let repos = vec![RepoChange {
        kind: loc.kind,
        root: loc.root.clone(),
        paths: vec![PathBuf::from(&manifest_rel)],
        message,
    }];
    let HookLocation {
        slug,
        root,
        hooks_dir,
        ..
    } = loc;
    let apply: Apply = Box::new(move || {
        let now = hook_files::read_in(&root, hooks_dir, &slug)?;
        if now.manifest.enabled == enabled {
            return Ok(());
        }
        let fields = Fields {
            enabled,
            ..Fields::of(&now.manifest)
        };
        let manifest = hook_files::manifest_text(&fields)?;
        secret_check(&manifest, "")?;
        library::write_file(&root, &manifest_rel, manifest.as_bytes()).map_err(|e| format!("{e}."))
    });
    Ok((repos, apply))
}

/// Plans removing one hook's folder from its store repo (knowledge for global, the
/// project repo for a project hook). Only a hook `catalog` lists is deleted. Pure of axum
/// and `AppState`.
pub(crate) fn plan_delete_hook(
    sources: &mixtape_fs::Sources,
    catalog: &mixtape_core::catalog::Catalog,
    scope: &str,
    name: &str,
) -> Result<Plan, String> {
    let loc = resolve_hook_location(sources, scope, name, "delete")?;
    let rel = hook_files::folder_rel_in(loc.hooks_dir, &loc.slug);
    let message = match &loc.project_name {
        None => format!("Delete hook {} in Mixtape", loc.slug),
        Some(project) => format!("Delete hook {} from {project} in Mixtape", loc.slug),
    };
    let listed = catalog.hooks.iter().any(|h| {
        h.name == loc.slug
            && match &h.scope {
                Scope::Global => loc.kind == RepoKind::Knowledge,
                Scope::Project(p) => loc.kind == RepoKind::Project(p.clone()),
            }
    });
    let ok = std::fs::symlink_metadata(loc.root.join(&rel)).is_ok_and(|m| m.is_dir());
    if !listed || !ok {
        return Err("That hook isn't in Mixtape any more.".to_owned());
    }
    // Under the change's lock, `Delete` refuses a folder holding files git ignores.
    Ok(Plan {
        kind: loc.kind,
        root: loc.root,
        writes: vec![Write::Delete { rel }],
        message,
    })
}

// ---------------------------------------------------------------- CLI upsert_hook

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

/// Harness ids as given. Which of them Mixtape writes hooks for is
/// [`hook_files::manifest_text`]'s rule, the same as the hub's editor.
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
        let kind = raw.trim().parse::<HarnessKind>().map_err(|_| {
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
        if looks_secret(m) {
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

/// Validates and builds `hook.toml`, `run.sh`, and the carried script (pure of axum /
/// `AppState`). The manifest and the carried script are checked by [`checked`], exactly
/// as the hub's editor checks them.
fn prepare_hook(args: UpsertHookArgs) -> Result<PreparedHook, (&'static str, String)> {
    let slug = Slug::new(args.name.trim()).map_err(|_| {
        (
            "invalid input",
            "Hook name must be lowercase a-z, 0-9 and single hyphens.".to_owned(),
        )
    })?;
    let event = args
        .event
        .trim()
        .parse::<HookEvent>()
        .map_err(|m| ("invalid input", m))?;
    let description = args
        .description
        .as_deref()
        .map(str::trim)
        .filter(|d| !d.is_empty())
        .map_or_else(|| format!("Hook {slug}"), str::to_owned);
    if looks_secret(&description) {
        return Err((
            "secret detected",
            "Description looks like a secret; secrets never go in git.".to_owned(),
        ));
    }
    let matcher = args
        .matcher
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty())
        .map(str::to_owned);
    if matcher.as_deref().is_some_and(looks_secret) {
        return Err((
            "secret detected",
            "Matcher looks like a secret; secrets never go in git.".to_owned(),
        ));
    }
    let harnesses = parse_hook_harnesses(args.harnesses)?;
    let machines = parse_hook_machines(args.machines)?;
    let script_filename = args.script_filename.trim().to_owned();
    if !plain_file_name(&script_filename)
        || script_filename.eq_ignore_ascii_case(MANIFEST)
        || script_filename.eq_ignore_ascii_case(RUN_SH)
    {
        return Err((
            "invalid input",
            "`script_filename` must be a plain file name (letters, digits, '.', '_', '-') and not hook.toml or run.sh."
                .to_owned(),
        ));
    }
    let script = mixtape_core::catalog::edit::prepare(&args.script_content, false)
        .map_err(|e| ("invalid input", format!("Invalid script_content: {e}.")))?;
    let input = HookInput {
        fields: Fields {
            description,
            event,
            matcher,
            run: RUN_SH.to_owned(),
            timeout: args.timeout,
            harnesses,
            replaces: None,
            machines,
            enabled: true,
        },
        script,
    };
    let (manifest_toml, script_content) = checked(&input).map_err(|r| {
        let reason = if r.secret {
            "secret detected"
        } else {
            "invalid input"
        };
        (reason, r.message)
    })?;
    // Uses Mixtape's OWN_FOLDER wrapper form so mxtp recognises the carried script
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

/// Writes a Global hook for the owner's CLI (`mxtp hooks`). The built-in MCP server
/// doesn't offer it (decision 0109): a hook is a script every paired machine runs.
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
                rel: PathBuf::from(MANIFEST),
                bytes: hook.manifest_toml.into_bytes(),
                executable: false,
            },
            TreeFile {
                rel: PathBuf::from(RUN_SH),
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

// ---------------------------------------------------------------- MCP propose_hook

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ProposedHookFile {
    path: String,
    content: String,
    #[serde(default)]
    executable: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ProposeHookArgs {
    name: String,
    #[serde(default)]
    scope: Option<String>,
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
    #[serde(default)]
    script: Option<String>,
    #[serde(default)]
    run_sh: Option<String>,
    #[serde(default)]
    files: Vec<ProposedHookFile>,
}

pub(crate) struct PreparedHookProposal {
    pub slug: Slug,
    pub proposal: NewProposal,
    pub hook_base: Option<String>,
    pub file_names: Vec<String>,
    pub scanner_warnings: Vec<Value>,
}

type StagedFile = (String, String, bool);
type HookProposalErr = (&'static str, String);

fn validate_proposed_helper_files(
    run: &str,
    base_bytes: usize,
    files: Vec<ProposedHookFile>,
) -> Result<Vec<StagedFile>, HookProposalErr> {
    if files.len() > MAX_PROPOSED_HELPER_FILES {
        return Err((
            "invalid input",
            format!(
                "At most {MAX_PROPOSED_HELPER_FILES} carried helper files can be proposed with a hook."
            ),
        ));
    }
    let mut seen = BTreeSet::new();
    seen.insert(MANIFEST.to_lowercase());
    seen.insert(run.to_lowercase());
    let mut total_bytes = base_bytes;
    let mut carried = Vec::with_capacity(files.len());
    for f in files {
        let path = f.path.trim().to_owned();
        proposal::check_path(&path).map_err(|e| ("invalid input", e.to_string()))?;
        if !seen.insert(path.to_lowercase()) {
            return Err((
                "invalid input",
                format!(
                    "Duplicate or reserved file path {path:?} (hook.toml and {run} are generated from the hook fields and script)."
                ),
            ));
        }
        let mut text = mixtape_core::catalog::edit::prepare(&f.content, false)
            .map_err(|e| ("invalid input", format!("Invalid content for {path}: {e}.")))?;
        if text.contains('\0') {
            return Err((
                "invalid input",
                format!("{path} holds a NUL character; it must be plain text."),
            ));
        }
        if f.executable {
            text = plain_script(&text);
            hook_files::check_script(&text)
                .map_err(|e| ("invalid input", format!("{path}: {e}")))?;
        }
        if text.len() as u64 > hook_files::MAX_BYTES {
            return Err((
                "invalid input",
                format!("{path} exceeds {} KB.", hook_files::MAX_BYTES / 1024),
            ));
        }
        if let Some(line) = secret_line(&text) {
            return Err((
                "secret detected",
                format!(
                    "Line {line} of {path} looks like a key, token or password; secrets never go in git. Read it from an environment variable instead."
                ),
            ));
        }
        total_bytes = total_bytes.saturating_add(text.len());
        if total_bytes > proposal::MAX_BYTES {
            return Err((
                "invalid input",
                "The hook proposal's files come to more than 1 MB.".to_owned(),
            ));
        }
        carried.push((path, text, f.executable));
    }
    Ok(carried)
}

fn package_hook_proposal(
    slug: Slug,
    hook_base: Option<String>,
    found: &str,
    raw_files: Vec<(String, String, bool)>,
) -> PreparedHookProposal {
    let mut scanner_warnings = Vec::new();
    let mut hash_input = format!("hook\0{slug}\0");
    let mut encoded_files = Vec::with_capacity(raw_files.len());
    let mut file_names = Vec::with_capacity(raw_files.len());
    for (path, text, executable) in raw_files {
        for flag in scan::scan(&text, Format::of(&path)) {
            scanner_warnings.push(json!({
                "file": path,
                "line": flag.line,
                "label": flag.label,
                "reason": flag.reason,
            }));
        }
        hash_input.push_str(&path);
        hash_input.push('\0');
        hash_input.push(if executable { '1' } else { '0' });
        hash_input.push('\0');
        hash_input.push_str(&text);
        hash_input.push('\0');
        file_names.push(path.clone());
        encoded_files.push(ProposalFile {
            path,
            content: base64::engine::general_purpose::STANDARD.encode(text.as_bytes()),
            executable,
        });
    }

    let found = one_line_preview(found, proposal::MAX_FOUND);
    let key = mixtape_fs::edit::content_hash(&hash_input)[..32].to_owned();
    let proposal = NewProposal {
        key,
        kind: Kind::Hook,
        name: slug.to_string(),
        files: encoded_files,
        base: None,
        found,
        project: None,
    };

    PreparedHookProposal {
        slug,
        proposal,
        hook_base,
        file_names,
        scanner_warnings,
    }
}

fn resolve_proposed_script(
    script: Option<String>,
    run_sh: Option<String>,
) -> Result<String, HookProposalErr> {
    match (script, run_sh) {
        (Some(s), None) | (None, Some(s)) => Ok(s),
        (Some(a), Some(b)) if a == b => Ok(a),
        (Some(_), Some(_)) => Err((
            "invalid input",
            "Pass the hook script in either `script` or `run_sh`, not two different values."
                .to_owned(),
        )),
        (None, None) => Err((
            "invalid input",
            "Pass the hook script in `script` (or `run_sh`).".to_owned(),
        )),
    }
}

/// Validates and packages an agent's `propose_hook` request into a non-executable staged
/// [`NewProposal`] without touching git or live hook folders.
fn prepare_hook_proposal(
    knowledge: &Path,
    args: ProposeHookArgs,
) -> Result<PreparedHookProposal, HookProposalErr> {
    let scope_raw = args.scope.as_deref().map_or("global", str::trim);
    if !scope_raw.is_empty() && !scope_raw.eq_ignore_ascii_case("global") {
        return Err((
            "invalid input",
            "Staged hook proposals support \"global\" hooks only; project hooks live in <project>/.agents/hooks/ inside the project repository."
                .to_owned(),
        ));
    }
    let slug = Slug::new(args.name.trim()).map_err(|_| {
        (
            "invalid input",
            "Hook name must be lowercase a-z, 0-9 and single hyphens.".to_owned(),
        )
    })?;
    let event = args
        .event
        .trim()
        .parse::<HookEvent>()
        .map_err(|m| ("invalid input", m))?;
    let script_raw = resolve_proposed_script(args.script, args.run_sh)?;

    let rel_folder = hook_files::folder_rel(&slug);
    let existing = if std::fs::symlink_metadata(knowledge.join(&rel_folder)).is_ok() {
        Some(hook_files::read(knowledge, &slug).map_err(|why| ("refused", why))?)
    } else {
        None
    };

    let run = existing
        .as_ref()
        .map_or_else(|| RUN_SH.to_owned(), |l| l.manifest.run.clone());
    let replaces = existing.as_ref().and_then(|l| l.manifest.replaces.clone());
    let hook_base = existing.as_ref().map(|l| l.base.clone());

    let description = args
        .description
        .as_deref()
        .map(str::trim)
        .filter(|d| !d.is_empty())
        .map(str::to_owned)
        .or_else(|| existing.as_ref().map(|l| l.manifest.description.clone()))
        .unwrap_or_else(|| format!("Hook {slug}"));
    if looks_secret(&description) {
        return Err((
            "secret detected",
            "Description looks like a secret; secrets never go in git.".to_owned(),
        ));
    }
    let matcher = args
        .matcher
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty())
        .map(str::to_owned);
    if matcher.as_deref().is_some_and(looks_secret) {
        return Err((
            "secret detected",
            "Matcher looks like a secret; secrets never go in git.".to_owned(),
        ));
    }
    let harnesses = parse_hook_harnesses(args.harnesses)?;
    let machines = match args.machines {
        Some(list) => parse_hook_machines(Some(list))?,
        None => existing.as_ref().and_then(|l| l.manifest.machines.clone()),
    };

    let prepared_script = mixtape_core::catalog::edit::prepare(&script_raw, false)
        .map_err(|e| ("invalid input", format!("Invalid script: {e}.")))?;
    let input = HookInput {
        fields: Fields {
            description,
            event,
            matcher,
            run: run.clone(),
            timeout: args.timeout,
            harnesses,
            replaces,
            machines,
            enabled: true,
        },
        script: prepared_script,
    };
    let (manifest_toml, script_content) = checked(&input).map_err(|r| {
        let reason = if r.secret {
            "secret detected"
        } else {
            "invalid input"
        };
        (reason, r.message)
    })?;

    let carried = validate_proposed_helper_files(
        &run,
        manifest_toml.len() + script_content.len(),
        args.files,
    )?;
    let mut raw_files = Vec::with_capacity(2 + carried.len());
    raw_files.push((MANIFEST.to_owned(), manifest_toml, false));
    raw_files.push((run, script_content, true));
    raw_files.extend(carried);

    let found = "Proposed via MCP propose_hook";
    Ok(package_hook_proposal(slug, hook_base, found, raw_files))
}

/// Validates and packages a hub-local hook `tree` (from `import::plan_bring_hooks` or
/// `hook_repair`) into a non-executable staged [`PreparedHookProposal`] without writing live
/// files or git commits. Pure of axum / `AppState`.
pub(crate) fn prepare_brought_hook_proposal(
    slug: Slug,
    hook_base: Option<String>,
    found: &str,
    tree: &Tree,
) -> Result<PreparedHookProposal, HookProposalErr> {
    let manifest_file = tree
        .files
        .iter()
        .find(|f| f.rel == Path::new(MANIFEST))
        .ok_or_else(|| ("invalid input", "The hook has no hook.toml.".to_owned()))?;
    let manifest_raw = std::str::from_utf8(&manifest_file.bytes)
        .map_err(|_| ("invalid input", "hook.toml isn't valid UTF-8.".to_owned()))?;
    let manifest: mixtape_core::catalog::HookManifest =
        toml::from_str(manifest_raw).map_err(|e| {
            (
                "invalid input",
                format!("hook.toml isn't valid: {}", e.message()),
            )
        })?;
    hook_files::check_run(&manifest.run).map_err(|e| ("invalid input", e))?;
    let run = manifest.run.clone();
    let run_file = tree
        .files
        .iter()
        .find(|f| f.rel == Path::new(&run))
        .ok_or_else(|| {
            (
                "invalid input",
                format!("The hook is missing its script {run}."),
            )
        })?;
    let script_raw = std::str::from_utf8(&run_file.bytes)
        .map_err(|_| ("invalid input", format!("{run} isn't valid UTF-8.")))?;

    let input = HookInput {
        fields: Fields::of(&manifest),
        script: script_raw.to_owned(),
    };
    let (manifest_toml, script_content) = checked(&input).map_err(|r| {
        let reason = if r.secret {
            "secret detected"
        } else {
            "invalid input"
        };
        (reason, r.message)
    })?;

    let mut total_bytes = manifest_toml.len().saturating_add(script_content.len());
    let mut raw_files = Vec::with_capacity(tree.files.len());
    raw_files.push((MANIFEST.to_owned(), manifest_toml, false));
    raw_files.push((run.clone(), script_content, true));

    let mut extra_count = 0usize;
    for f in &tree.files {
        let rel = f.rel.to_string_lossy().into_owned();
        if rel == MANIFEST || rel == run {
            continue;
        }
        extra_count += 1;
        if extra_count > MAX_PROPOSED_HELPER_FILES {
            return Err((
                "invalid input",
                format!(
                    "At most {MAX_PROPOSED_HELPER_FILES} carried helper files can be staged with a hook."
                ),
            ));
        }
        proposal::check_path(&rel).map_err(|e| ("invalid input", e.to_string()))?;
        let text = std::str::from_utf8(&f.bytes)
            .map_err(|_| ("invalid input", format!("{rel} isn't UTF-8 text.")))?;
        if text.contains('\0') {
            return Err((
                "invalid input",
                format!("{rel} holds a NUL character; it must be plain text."),
            ));
        }
        if let Some(line) = secret_line(text) {
            return Err((
                "secret detected",
                format!(
                    "Line {line} of {rel} looks like a key, token or password; secrets never go in git."
                ),
            ));
        }
        total_bytes = total_bytes.saturating_add(text.len());
        if total_bytes > proposal::MAX_BYTES {
            return Err((
                "invalid input",
                "The hook proposal's files come to more than 1 MB.".to_owned(),
            ));
        }
        raw_files.push((rel, text.to_owned(), f.executable));
    }

    Ok(package_hook_proposal(slug, hook_base, found, raw_files))
}

/// Persists a validated [`PreparedHookProposal`] via `Proposals::submit_agent` (mode `0600`,
/// out of git, non-executable) and returns the structured pending-review payload.
pub(crate) async fn stage_prepared_hook_proposal(
    s: &AppState,
    machine: &str,
    prepared: PreparedHookProposal,
) -> Result<Value, (&'static str, String)> {
    let Some(w) = s.writer.clone() else {
        return Err(("read-only hub", "This hub is read-only.".to_owned()));
    };
    let is_edit = prepared.hook_base.is_some();
    let now = crate::clients::now();
    let writer = std::sync::Arc::clone(&w);
    let caller = machine.to_owned();
    let proposal = prepared.proposal;
    let hook_base = prepared.hook_base;
    let staged = tokio::task::spawn_blocking(move || {
        writer
            .proposals
            .submit_agent(&caller, proposal, hook_base, now)
    })
    .await
    .unwrap_or_else(|_| {
        Err(ProposalRefusal::Failed(
            "the hub stopped keeping the proposal".to_owned(),
        ))
    });
    match staged {
        Ok((stored, is_new)) => {
            if is_new {
                s.ui_events.bump();
            }
            let origin = w.origin().trim_end_matches('/');
            let review_url = format!("{origin}/hooks#hook-proposals");
            let proposals_url = format!("{origin}/proposals");
            let action = if is_edit { "edit" } else { "create" };
            let next_step = format!(
                "Staged hook {} ({action}) for owner review — not committed, executable, or synced yet. Ask the owner to inspect and approve it with their passkey at {review_url} (or {proposals_url}).",
                prepared.slug
            );
            Ok(json!({
                "proposal_id": stored.id,
                "status": "pending_owner_review",
                "action": action,
                "duplicate": !is_new,
                "hook_name": prepared.slug.as_str(),
                "goes_to": format!("hooks/{}", prepared.slug),
                "files": prepared.file_names,
                "scanner_warnings": prepared.scanner_warnings,
                "review_url": review_url,
                "proposals_url": proposals_url,
                "next_step": next_step,
            }))
        }
        Err(ProposalRefusal::Rule(why)) => Err(("invalid input", why)),
        Err(ProposalRefusal::Full(why)) => Err(("proposal queue full", why)),
        Err(ProposalRefusal::Failed(why)) => {
            tracing::warn!("couldn't stage hook proposal: {why}");
            Err((
                "failed",
                "The hub couldn't stage the hook proposal.".to_owned(),
            ))
        }
    }
}

/// Stages a new hook or an edit to an existing Global hook in `<state_dir>/proposals.json`
/// (mode `0600`, out of git, non-executable) for explicit owner passkey approval.
pub(crate) async fn propose_hook(s: &AppState, machine: &str, args: Value) -> ToolOutcome {
    if s.writer.is_none() {
        return ToolOutcome::err("read-only hub", "This hub is read-only.");
    }
    let args: ProposeHookArgs = match serde_json::from_value(args) {
        Ok(a) => a,
        Err(e) => return ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")),
    };
    let knowledge = s.sources.knowledge.clone();
    let prepared =
        match tokio::task::spawn_blocking(move || prepare_hook_proposal(&knowledge, args)).await {
            Ok(Ok(p)) => p,
            Ok(Err((reason, msg))) => return ToolOutcome::err(reason, msg),
            Err(_) => {
                return ToolOutcome::err(
                    "internal error",
                    "Preparing the hook proposal stopped unexpectedly.",
                );
            }
        };
    match stage_prepared_hook_proposal(s, machine, prepared).await {
        Ok(val) => ToolOutcome::ok(val),
        Err((reason, msg)) => ToolOutcome::err(reason, msg),
    }
}

// ---------------------------------------------------------------- /hooks/new snippet import

/// Maximum hooks extracted from a single pasted snippet.
const MAX_IMPORTED_HOOKS: usize = 50;

/// One hook parsed from a pasted JSON / JSONC snippet or raw shell command on `/hooks/new`.
/// Pure of axum and `AppState`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct ImportedHook {
    pub name: String,
    pub description: String,
    pub event: HookEvent,
    pub matcher: Option<String>,
    pub timeout: Option<u32>,
    pub harnesses: Option<Vec<HarnessKind>>,
    pub run: String,
    pub script: String,
    pub format: &'static str,
    pub command_preview: String,
    pub notes: Vec<String>,
    pub warnings: Vec<String>,
}

/// Why [`parse_hook_snippet`] refused a pasted snippet.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct HookImportError {
    pub secret: bool,
    pub reflect: bool,
    pub message: String,
}

#[derive(Clone, Copy)]
struct EventSpec {
    event: HookEvent,
    default_matcher: Option<&'static str>,
    harness_hint: Option<HarnessKind>,
    format: &'static str,
    ms_timeout: bool,
}

fn parse_event_key(key: &str) -> Option<EventSpec> {
    let claude = |event| EventSpec {
        event,
        default_matcher: None,
        harness_hint: None,
        format: "Claude Code / Codex JSON",
        ms_timeout: false,
    };
    let gemini = |event| EventSpec {
        event,
        default_matcher: None,
        harness_hint: Some(HarnessKind::Gemini),
        format: "Gemini CLI JSON",
        ms_timeout: true,
    };
    let copilot = |event| EventSpec {
        event,
        default_matcher: None,
        harness_hint: None,
        format: "Copilot CLI JSON",
        ms_timeout: false,
    };
    let agy = |event, default_matcher, harness_hint| EventSpec {
        event,
        default_matcher,
        harness_hint,
        format: "Antigravity JSON",
        ms_timeout: false,
    };
    Some(match key {
        "SessionStart" | "session-start" | "session_start" => claude(HookEvent::SessionStart),
        "UserPromptSubmit" | "user-prompt" | "user_prompt" => claude(HookEvent::UserPrompt),
        "PreToolUse" | "pre-tool-use" | "pre_tool_use" => claude(HookEvent::PreToolUse),
        "PostToolUse" | "post-tool-use" | "post_tool_use" => claude(HookEvent::PostToolUse),
        "Stop" | "stop" => claude(HookEvent::Stop),
        "BeforeAgent" => gemini(HookEvent::UserPrompt),
        "BeforeTool" => gemini(HookEvent::PreToolUse),
        "AfterTool" => gemini(HookEvent::PostToolUse),
        "AfterAgent" => gemini(HookEvent::Stop),
        "sessionStart" => copilot(HookEvent::SessionStart),
        "userPromptSubmitted" => copilot(HookEvent::UserPrompt),
        "preToolUse" => copilot(HookEvent::PreToolUse),
        "postToolUse" => copilot(HookEvent::PostToolUse),
        "agentStop" => copilot(HookEvent::Stop),
        "pre_run_command" => agy(
            HookEvent::PreToolUse,
            Some("run_command"),
            Some(HarnessKind::Antigravity),
        ),
        "post_run_command" => agy(
            HookEvent::PostToolUse,
            Some("run_command"),
            Some(HarnessKind::Antigravity),
        ),
        "pre_write_code" => agy(
            HookEvent::PreToolUse,
            Some("write_to_file|replace_file_content|multi_replace_file_content"),
            Some(HarnessKind::Antigravity),
        ),
        "post_write_code" => agy(
            HookEvent::PostToolUse,
            Some("write_to_file|replace_file_content|multi_replace_file_content"),
            Some(HarnessKind::Antigravity),
        ),
        "pre_read_code" => agy(
            HookEvent::PreToolUse,
            Some("view_file"),
            Some(HarnessKind::Antigravity),
        ),
        "post_read_code" => agy(
            HookEvent::PostToolUse,
            Some("view_file"),
            Some(HarnessKind::Antigravity),
        ),
        "pre_mcp_tool_use" => agy(
            HookEvent::PreToolUse,
            Some("mcp_.*"),
            Some(HarnessKind::Antigravity),
        ),
        "post_mcp_tool_use" => agy(
            HookEvent::PostToolUse,
            Some("mcp_.*"),
            Some(HarnessKind::Antigravity),
        ),
        "pre_user_prompt" => agy(HookEvent::UserPrompt, None, None),
        "post_cascade_response" | "post_cascade_response_with_transcript" => {
            agy(HookEvent::Stop, None, Some(HarnessKind::Antigravity))
        }
        "post_setup_worktree" => agy(
            HookEvent::SessionStart,
            None,
            Some(HarnessKind::Antigravity),
        ),
        _ => return None,
    })
}

fn slugify_import(text: &str) -> Option<String> {
    let mut s = String::new();
    for c in text.chars() {
        if c.is_ascii_alphanumeric() {
            s.push(c.to_ascii_lowercase());
        } else if !s.ends_with('-') && !s.is_empty() {
            s.push('-');
        }
    }
    let s = s.trim_end_matches('-');
    let cut: String = s.chars().take(64).collect();
    let cut = cut.trim_end_matches('-').to_owned();
    Slug::new(cut.as_str()).is_ok().then_some(cut)
}

fn strip_mixtape_marker(cmd: &str) -> (&str, Option<String>) {
    if let Some(name) = mixtape_harness::hooks::managed_name(cmd) {
        let marker = format!("# mixtape:{name}");
        let trimmed = cmd.trim_end();
        if let Some(before) = trimmed.strip_suffix(&marker) {
            return (before.trim_end(), slugify_import(name));
        }
    }
    (cmd.trim(), None)
}

fn suggest_import_slug(
    explicit_name: Option<&str>,
    marker_name: Option<&str>,
    event: HookEvent,
    command: &str,
) -> String {
    if let Some(n) = explicit_name.and_then(slugify_import) {
        return n;
    }
    if let Some(n) = marker_name.and_then(slugify_import) {
        return n;
    }
    let first_line = command
        .lines()
        .map(str::trim)
        .find(|l| !l.is_empty() && !l.starts_with('#'))
        .unwrap_or(command);
    let words: Vec<&str> = first_line
        .split_whitespace()
        .map(|w| w.trim_matches(['"', '\'']))
        .collect();
    if let Some(slug) = words
        .iter()
        .filter(|w| w.contains('/') || w.contains('.'))
        .find_map(|w| {
            let base = w.rsplit('/').next()?;
            let stem = base.split_once('.').map_or(base, |(s, _)| s);
            if matches!(
                stem,
                "sh" | "bash" | "zsh" | "env" | "python" | "python3" | "node"
            ) {
                return None;
            }
            slugify_import(stem)
        })
    {
        return slug;
    }
    if let Some(first) = words.first().and_then(|w| slugify_import(w))
        && !matches!(
            first.as_str(),
            "sh" | "bash" | "zsh" | "python" | "python3" | "node" | "env" | "exec"
        )
    {
        return first;
    }
    format!("{}-hook", event.id())
}

fn parse_import_timeout(handler: &Value, ms_default: bool, notes: &mut Vec<String>) -> Option<u32> {
    let (raw, explicit_ms) = if let Some(ms) = handler
        .get("timeout_ms")
        .or_else(|| handler.get("timeoutMs"))
        .and_then(Value::as_u64)
    {
        (ms, true)
    } else if let Some(secs) = handler.get("timeoutSec").and_then(Value::as_u64) {
        (secs, false)
    } else {
        let t = handler.get("timeout").and_then(Value::as_u64)?;
        (t, ms_default)
    };
    if raw == 0 {
        return None;
    }
    let max = u64::from(hook_files::MAX_TIMEOUT);
    let secs = if explicit_ms || (raw > max && raw % 1000 == 0) {
        let converted = raw.div_ceil(1000).clamp(1, max);
        notes.push(format!("Converted timeout from {raw} ms to {converted} s."));
        converted
    } else if raw > max {
        notes.push(format!("Clamped timeout to {max} s (maximum allowed)."));
        max
    } else {
        raw
    };
    u32::try_from(secs).ok()
}

fn one_line_preview(text: &str, max_chars: usize) -> String {
    let first = text
        .lines()
        .map(str::trim)
        .find(|l| !l.is_empty() && !l.starts_with('#'))
        .or_else(|| text.lines().map(str::trim).find(|l| !l.is_empty()))
        .unwrap_or("");
    let clean: String = first
        .chars()
        .map(|c| if c.is_control() { ' ' } else { c })
        .collect();
    let count = clean.chars().count();
    if count <= max_chars {
        clean
    } else {
        let mut s: String = clean.chars().take(max_chars.saturating_sub(1)).collect();
        s.push('…');
        s
    }
}

fn command_to_script(command: &str) -> String {
    let plain = plain_script(command);
    let trimmed = plain.trim();
    if trimmed.starts_with("#!") {
        if trimmed.ends_with('\n') {
            trimmed.to_owned()
        } else {
            format!("{trimmed}\n")
        }
    } else {
        format!("#!/bin/sh\n{trimmed}\n")
    }
}

struct RawImported {
    explicit_name: Option<String>,
    description: Option<String>,
    event: HookEvent,
    matcher: Option<String>,
    timeout: Option<u32>,
    harnesses: Option<Vec<HarnessKind>>,
    command: String,
    format: &'static str,
    notes: Vec<String>,
}

fn parse_handler_harnesses(v: &Value) -> Option<Vec<HarnessKind>> {
    let arr = v.get("harnesses")?.as_array()?;
    let allowed = hook_files::hook_harnesses();
    let mut out = Vec::new();
    for item in arr {
        if let Some(s) = item.as_str()
            && let Ok(kind) = s.trim().parse::<HarnessKind>()
            && allowed.contains(&kind)
            && !out.contains(&kind)
        {
            out.push(kind);
        }
    }
    (!out.is_empty()).then_some(out)
}

fn collect_handlers_for_event(
    spec: EventSpec,
    outer_name: Option<&str>,
    val: &Value,
    out: &mut Vec<RawImported>,
) {
    let items: Vec<&Value> = match val {
        Value::Array(arr) => arr.iter().collect(),
        Value::Object(_) => vec![val],
        _ => return,
    };
    let matcher_of = |v: &Value| {
        v.get("matcher")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|m| !m.is_empty() && *m != "*")
            .map(str::to_owned)
    };
    let command_of = |v: &Value| {
        ["command", "bash"]
            .iter()
            .find_map(|k| v.get(*k).and_then(Value::as_str))
            .map(str::trim)
            .filter(|c| !c.is_empty())
            .map(str::to_owned)
    };
    for group in items {
        let group_matcher = matcher_of(group);
        let group_desc = group
            .get("description")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_owned);
        let group_name = group
            .get("name")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_owned);
        let handlers: Vec<&Value> = match group.get("hooks").and_then(Value::as_array) {
            Some(list) => list.iter().collect(),
            None => vec![group],
        };
        for h in handlers {
            if out.len() >= MAX_IMPORTED_HOOKS {
                return;
            }
            if let Some(kind) = h.get("type").and_then(Value::as_str)
                && !kind.eq_ignore_ascii_case("command")
                && !kind.eq_ignore_ascii_case("shell")
                && !kind.eq_ignore_ascii_case("bash")
            {
                continue;
            }
            let Some(command) = command_of(h) else {
                continue;
            };
            let mut notes = Vec::new();
            let timeout = parse_import_timeout(h, spec.ms_timeout, &mut notes);
            let raw_matcher = group_matcher
                .clone()
                .or_else(|| matcher_of(h))
                .or_else(|| spec.default_matcher.map(str::to_owned));
            let matcher = if spec.event.takes_matcher() {
                raw_matcher
            } else {
                None
            };
            let harnesses = parse_handler_harnesses(h)
                .or_else(|| parse_handler_harnesses(group))
                .or_else(|| spec.harness_hint.map(|k| vec![k]));
            let explicit_name = h
                .get("name")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(str::to_owned)
                .or_else(|| group_name.clone())
                .or_else(|| outer_name.map(|n| n.strip_prefix("mixtape:").unwrap_or(n).to_owned()));
            let description = h
                .get("description")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(str::to_owned)
                .or_else(|| group_desc.clone());
            out.push(RawImported {
                explicit_name,
                description,
                event: spec.event,
                matcher,
                timeout,
                harnesses,
                command,
                format: spec.format,
                notes,
            });
        }
    }
}

fn collect_event_map(
    map: &serde_json::Map<String, Value>,
    outer_name: Option<&str>,
    format_override: Option<&'static str>,
    harness_override: Option<HarnessKind>,
    out: &mut Vec<RawImported>,
) -> bool {
    let mut matched = false;
    for (key, val) in map {
        if let Some(mut spec) = parse_event_key(key) {
            matched = true;
            if let Some(fmt) = format_override {
                spec.format = fmt;
            }
            if let Some(h) = harness_override
                && spec.harness_hint.is_none()
            {
                spec.harness_hint = Some(h);
            }
            collect_handlers_for_event(spec, outer_name, val, out);
        }
    }
    matched
}

fn default_or_named_event(value: &Value, fallback_format: &'static str) -> (EventSpec, bool) {
    value
        .get("event")
        .and_then(Value::as_str)
        .and_then(parse_event_key)
        .map_or_else(
            || {
                (
                    EventSpec {
                        event: HookEvent::PreToolUse,
                        default_matcher: None,
                        harness_hint: None,
                        format: fallback_format,
                        ms_timeout: false,
                    },
                    true,
                )
            },
            |s| (s, false),
        )
}

fn collect_with_default_event(
    val: &Value,
    fallback_format: &'static str,
    out: &mut Vec<RawImported>,
) {
    let (spec, defaulted) = default_or_named_event(val, fallback_format);
    let before = out.len();
    collect_handlers_for_event(spec, None, val, out);
    if defaulted {
        for item in &mut out[before..] {
            item.notes
                .push("Event wasn't named in the JSON; defaulted to Before a tool.".to_owned());
        }
    }
}

fn extract_from_json(value: &Value) -> Result<Vec<RawImported>, HookImportError> {
    let mut out = Vec::new();
    match value {
        Value::Object(obj) => {
            if let Some(hooks_val) = obj.get("hooks") {
                if let Some(hooks_map) = hooks_val.as_object() {
                    if collect_event_map(hooks_map, None, None, None, &mut out) && !out.is_empty() {
                        return Ok(out);
                    }
                } else if hooks_val.is_array() {
                    collect_with_default_event(value, "Hook JSON", &mut out);
                    if !out.is_empty() {
                        return Ok(out);
                    }
                }
            }
            if collect_event_map(obj, None, None, None, &mut out) && !out.is_empty() {
                return Ok(out);
            }
            for (hook_key, inner) in obj {
                if let Some(inner_map) = inner.as_object() {
                    collect_event_map(
                        inner_map,
                        Some(hook_key),
                        Some("Antigravity JSON"),
                        Some(HarnessKind::Antigravity),
                        &mut out,
                    );
                }
            }
            if !out.is_empty() {
                return Ok(out);
            }
            if obj.get("command").is_some() || obj.get("bash").is_some() {
                collect_with_default_event(value, "Hook JSON", &mut out);
                if !out.is_empty() {
                    return Ok(out);
                }
            }
        }
        Value::Array(arr) => {
            for elem in arr {
                collect_with_default_event(elem, "Hook JSON", &mut out);
            }
            if !out.is_empty() {
                return Ok(out);
            }
        }
        _ => {}
    }
    Err(HookImportError {
        secret: false,
        reflect: true,
        message: "No command hooks were found in that JSON. Paste a Claude Code, Codex, Gemini CLI, or Antigravity hooks block, or a shell command.".to_owned(),
    })
}

fn looks_like_json(trimmed: &str) -> bool {
    trimmed.starts_with('{')
        || trimmed.starts_with('[')
        || ((trimmed.starts_with("//") || trimmed.starts_with("/*"))
            && (trimmed.contains('{') || trimmed.contains('[')))
}

fn finalize_imported_hook(
    item: RawImported,
    used_names: &mut BTreeSet<String>,
) -> Result<ImportedHook, HookImportError> {
    let (clean_cmd, marker_slug) = strip_mixtape_marker(&item.command);
    let script = command_to_script(clean_cmd);
    let base_name = suggest_import_slug(
        item.explicit_name.as_deref(),
        marker_slug.as_deref(),
        item.event,
        clean_cmd,
    );
    let mut name = base_name.clone();
    let mut n = 2usize;
    while !used_names.insert(name.clone()) {
        let suffix = format!("-{n}");
        let prefix: String = base_name
            .chars()
            .take(64usize.saturating_sub(suffix.len()))
            .collect();
        name = format!("{}{suffix}", prefix.trim_end_matches('-'));
        n += 1;
    }
    let command_preview = one_line_preview(clean_cmd, 72);
    let description = item
        .description
        .map(|d| one_line_preview(&d, hook_files::MAX_DESCRIPTION))
        .filter(|d| !d.is_empty())
        .unwrap_or_else(|| {
            if command_preview.is_empty() {
                format!("Hook {name}")
            } else {
                format!("Run {command_preview}")
            }
        });
    let matcher = item
        .matcher
        .map(|m| one_line_preview(&m, 200))
        .filter(|m| !m.is_empty() && item.event.takes_matcher());
    let fields = Fields {
        description: description.clone(),
        event: item.event,
        matcher: matcher.clone(),
        run: RUN_SH.to_owned(),
        timeout: item.timeout,
        harnesses: item.harnesses.clone(),
        replaces: None,
        machines: None,
        enabled: true,
    };
    let (manifest, checked_script) =
        checked(&HookInput { fields, script }).map_err(|r| HookImportError {
            secret: r.secret,
            reflect: !r.secret,
            message: r.message,
        })?;
    let mut warnings = Vec::new();
    for flag in scan::scan(&checked_script, Format::of(RUN_SH)) {
        warnings.push(format!(
            "Line {}: {} — {}",
            flag.line, flag.label, flag.reason
        ));
    }
    for flag in scan::scan(&manifest, Format::of(MANIFEST)) {
        let line = format!(
            "Hook config line {}: {} — {}",
            flag.line, flag.label, flag.reason
        );
        if !warnings.contains(&line) {
            warnings.push(line);
        }
    }
    Ok(ImportedHook {
        name,
        description,
        event: item.event,
        matcher,
        timeout: item.timeout,
        harnesses: item.harnesses,
        run: RUN_SH.to_owned(),
        script: checked_script,
        format: item.format,
        command_preview,
        notes: item.notes,
        warnings,
    })
}

/// Parses a pasted hook JSON / JSONC snippet (Claude Code, Codex, Gemini CLI, Copilot CLI,
/// Antigravity) or a raw shell command / `#!` script into ready-to-edit form fields.
///
/// Enforces Mixtape's secret detector (hard-refusing secrets without echoing them) and runs
/// the content scanner (collecting non-blocking warnings to surface in the preview banner).
/// Pure of axum and `AppState`.
pub(crate) fn parse_hook_snippet(raw: &str) -> Result<Vec<ImportedHook>, HookImportError> {
    if raw.len() as u64 > hook_files::MAX_BYTES {
        return Err(HookImportError {
            secret: false,
            reflect: false,
            message: format!(
                "That snippet is larger than {} KB.",
                hook_files::MAX_BYTES / 1024
            ),
        });
    }
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err(HookImportError {
            secret: false,
            reflect: true,
            message: "Paste a hook JSON snippet or shell command first.".to_owned(),
        });
    }
    if let Some(line) = secret_line(trimmed) {
        return Err(HookImportError {
            secret: true,
            reflect: false,
            message: format!(
                "Line {line} looks like a key, token or password; secrets never go in git. Replace it with an environment variable such as \"$MY_TOKEN\" before importing."
            ),
        });
    }
    if trimmed.contains('\0') {
        return Err(HookImportError {
            secret: false,
            reflect: false,
            message: "The pasted snippet holds a NUL character; paste plain text.".to_owned(),
        });
    }

    let raw_items = if looks_like_json(trimmed) {
        let value = mixtape_harness::jsonc::to_value(trimmed).map_err(|_| HookImportError {
            secret: false,
            reflect: true,
            message:
                "That looks like JSON, but it isn't valid JSON. Check brackets, quotes and commas."
                    .to_owned(),
        })?;
        extract_from_json(&value)?
    } else {
        let is_script = trimmed.starts_with("#!");
        vec![RawImported {
            explicit_name: None,
            description: None,
            event: HookEvent::PreToolUse,
            matcher: None,
            timeout: None,
            harnesses: None,
            command: trimmed.to_owned(),
            format: if is_script {
                "Shell script"
            } else {
                "Shell command"
            },
            notes: vec![
                "Defaulted event to Before a tool — pick when it should run below.".to_owned(),
            ],
        }]
    };

    let mut used_names = BTreeSet::new();
    raw_items
        .into_iter()
        .map(|item| finalize_imported_hook(item, &mut used_names))
        .collect()
}

#[cfg(test)]
mod tests {
    use std::fs;

    use mixtape_core::catalog::HookEvent;
    use mixtape_core::kernel::HarnessKind;

    use super::*;
    use crate::change::{ChangeError, Outcome};
    use crate::test_repo::{commit_plan as commit, git, repo};

    fn input(script: &str) -> HookInput {
        HookInput {
            fields: Fields {
                description: "Keep worktrees out".to_owned(),
                event: HookEvent::PreToolUse,
                matcher: Some("Bash".to_owned()),
                run: "run.sh".to_owned(),
                timeout: Some(10),
                harnesses: Some(vec![HarnessKind::ClaudeCode]),
                replaces: None,
                machines: None,
                enabled: true,
            },
            script: script.to_owned(),
        }
    }

    fn guard() -> Slug {
        Slug::new("guard").unwrap()
    }

    #[test]
    fn a_new_hook_is_one_commit_with_an_executable_script() {
        let r = repo(&[]);
        let k = r.path();
        let got = commit(plan_create(k, &guard(), &input("#!/bin/sh\r\nexit 0\r\n"))).unwrap();
        assert!(matches!(got, Outcome::Committed { .. }), "{got:?}");
        assert_eq!(
            git(k, &["ls-files", "-s", "hooks/guard"])
                .lines()
                .map(|l| &l[..6])
                .collect::<Vec<_>>(),
            ["100644", "100755"],
            "hook.toml, then run.sh executable"
        );
        assert_eq!(
            fs::read_to_string(k.join("hooks/guard/run.sh")).unwrap(),
            "#!/bin/sh\nexit 0\n"
        );
        let message = git(k, &["log", "-1", "--format=%B"]);
        assert!(
            message.starts_with("Create hook guard in Mixtape")
                && message.contains("Mixtape-Change: hub"),
            "{message}"
        );
        // The manifest is what mxtp and the catalog read.
        let back: mixtape_core::catalog::HookManifest =
            toml::from_str(&fs::read_to_string(k.join("hooks/guard/hook.toml")).unwrap()).unwrap();
        assert_eq!(back.matcher.as_deref(), Some("Bash"));

        let again = plan_create(k, &guard(), &input("#!/bin/sh\n"))
            .err()
            .unwrap();
        assert!(again.contains("already"), "{again}");
    }

    /// An update pinning the knowledge repo's HEAD, as the hub builds one.
    fn update_at(k: &Path, number: u64) -> mixtape_core::release::Manifest {
        let rev = |what: &str| git(k, &["rev-parse", what]).trim().to_owned();
        serde_json::from_value(serde_json::json!({
            "format": 1, "number": number, "created": 0, "hub": "https://hub.test",
            "sources": [{
                "id": { "kind": "knowledge" }, "remote": "unused",
                "commit": rev("HEAD"), "tree": rev("HEAD^{tree}"),
            }],
            "owner_keys": [],
        }))
        .unwrap()
    }

    #[test]
    fn the_check_before_sending_lists_a_new_or_edited_hook_with_its_script() {
        let r = repo(&[]);
        let k = r.path();
        let sources = mixtape_fs::Sources {
            home: k.to_path_buf(),
            knowledge: k.to_path_buf(),
            public_skills: None,
            projects: Vec::new(),
        };
        let first = update_at(k, 1);
        commit(plan_create(k, &guard(), &input("#!/bin/sh\necho guard\n"))).unwrap();
        let second = update_at(k, 2);
        let review = crate::review::review(&sources, Some(&first), &second);
        assert!(review.needs_look());
        let [hook] = &review.hooks[..] else {
            panic!("{:?}", review.hooks)
        };
        assert!(
            hook.new && !hook.not_runnable && hook.link.is_empty(),
            "{hook:?}"
        );
        assert!(
            hook.files.iter().any(|f| f.text.contains("echo guard")),
            "{hook:?}"
        );

        let base = hook_files::read(k, &guard()).unwrap().base;
        commit(plan_edit(
            k,
            &guard(),
            &input("#!/bin/sh\necho changed\n"),
            &base,
        ))
        .unwrap();
        let review = crate::review::review(&sources, Some(&second), &update_at(k, 3));
        let [hook] = &review.hooks[..] else {
            panic!("{:?}", review.hooks)
        };
        assert!(!hook.new, "{hook:?}");
        assert!(
            hook.diff.iter().any(|l| l.text.contains("echo changed")),
            "{hook:?}"
        );
    }

    #[test]
    fn bad_input_and_secrets_are_refused_before_anything_is_written() {
        let r = repo(&[]);
        let k = r.path();
        for (script, says) in [
            ("exit 0\n", "#! line"),
            (
                "#!/bin/sh\ncurl -H \"Authorization: Bearer abc123def\" x\n",
                "secret",
            ),
            ("#!/bin/sh\nAPI_KEY=abc123 notify.sh\n", "secret"),
        ] {
            let e = plan_create(k, &guard(), &input(script)).err().unwrap();
            assert!(e.contains(says), "{script:?}: {e}");
        }
        assert!(!k.join("hooks").exists());
        assert!(secret_check("", "#!/bin/sh\nTOKEN=\"$MY_TOKEN\" notify.sh\n").is_ok());
        assert!(secret_check("", "#!/bin/sh\necho keep worktrees out\n").is_ok());
        let e = secret_check(
            "description = \"ghp_0123456789abcdefABCDEF0123456789abcd\"\n",
            "#!/bin/sh\n",
        )
        .unwrap_err();
        assert!(e.contains("Line 1 of the hook.toml"), "{e}");
    }

    #[test]
    fn an_edit_keeps_replaces_and_refuses_a_change_made_meanwhile() {
        let r = repo(&[
            (
                "hooks/guard/hook.toml",
                "description = \"d\"\nevent = \"pre-tool-use\"\nrun = \"check.sh\"\nreplaces = \"python3 x.py\"\n",
            ),
            ("hooks/guard/check.sh", "#!/bin/sh\nexit 1\n"),
        ]);
        let k = r.path();
        let base = hook_files::read(k, &guard()).unwrap().base;
        // The form can't rename the script or drop `replaces`.
        let mut edit = input("#!/bin/sh\nexit 0\n");
        edit.fields.run = "other.sh".to_owned();
        commit(plan_edit(k, &guard(), &edit, &base)).unwrap();
        let loaded = hook_files::read(k, &guard()).unwrap();
        assert_eq!(loaded.manifest.run, "check.sh");
        assert_eq!(loaded.manifest.replaces.as_deref(), Some("python3 x.py"));
        assert_eq!(loaded.script, "#!/bin/sh\nexit 0\n");
        assert!(loaded.executable, "an edit makes the script executable");
        assert!(git(k, &["ls-files", "-s", "hooks/guard/check.sh"]).starts_with("100755"));

        // The old base no longer matches.
        let stale = commit(plan_edit(k, &guard(), &input("#!/bin/sh\n"), &base));
        assert!(
            matches!(&stale, Err(ChangeError::Refused(m)) if m.contains("changed since you opened it")),
            "{stale:?}"
        );
    }

    #[test]
    fn a_dirty_or_linked_hook_is_refused() {
        let r = repo(&[
            (
                "hooks/guard/hook.toml",
                "description = \"d\"\nevent = \"stop\"\nrun = \"run.sh\"\n",
            ),
            ("hooks/guard/run.sh", "#!/bin/sh\n"),
        ]);
        let k = r.path();
        let base = hook_files::read(k, &guard()).unwrap().base;
        fs::write(k.join("hooks/guard/run.sh"), "#!/bin/sh\necho by hand\n").unwrap();
        let mut stop = input("#!/bin/sh\n");
        stop.fields.matcher = None;
        stop.fields.event = HookEvent::Stop;
        let dirty = commit(plan_edit(k, &guard(), &stop, &base));
        assert!(
            matches!(&dirty, Err(ChangeError::Refused(m)) if m.contains("uncommitted")),
            "{dirty:?}"
        );
        assert_eq!(
            fs::read_to_string(k.join("hooks/guard/run.sh")).unwrap(),
            "#!/bin/sh\necho by hand\n"
        );
        git(k, &["checkout", "--", "."]);
        std::os::unix::fs::symlink("/etc/hostname", k.join("hooks/guard/helper.sh")).unwrap();
        let linked = plan_edit(k, &guard(), &stop, &base).err().unwrap();
        assert!(linked.contains("helper.sh is a link"), "{linked}");
    }

    #[test]
    fn pause_and_enable_preserve_manifest_and_script_and_show_in_review() {
        let r = repo(&[
            (
                "hooks/guard/hook.toml",
                "description = \"Keep worktrees out\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"check.sh\"\ntimeout = 10\nharnesses = [\"claude-code\"]\nreplaces = \"python3 x.py\"\nmachines = [\"laptop\"]\n",
            ),
            ("hooks/guard/check.sh", "#!/bin/sh\necho keep\n"),
        ]);
        let k = r.path();
        let sources = mixtape_fs::Sources {
            home: k.to_path_buf(),
            knowledge: k.to_path_buf(),
            public_skills: None,
            projects: Vec::new(),
        };
        let u1 = update_at(k, 1);

        // Pausing writes enabled = false, leaves script untouched, and commits cleanly.
        let paused = commit(plan_set_enabled(&sources, "global", "guard", false)).unwrap();
        assert!(matches!(paused, Outcome::Committed { .. }), "{paused:?}");
        assert!(git(k, &["log", "-1", "--format=%s"]).starts_with("Pause hook guard in Mixtape"));
        let toml = fs::read_to_string(k.join("hooks/guard/hook.toml")).unwrap();
        assert!(toml.contains("enabled = false\n"), "{toml}");
        let loaded = hook_files::read(k, &guard()).unwrap();
        assert!(!loaded.manifest.enabled);
        assert_eq!(loaded.manifest.description, "Keep worktrees out");
        assert_eq!(loaded.manifest.matcher.as_deref(), Some("Bash"));
        assert_eq!(loaded.manifest.run, "check.sh");
        assert_eq!(loaded.manifest.timeout, Some(10));
        assert_eq!(
            loaded.manifest.harnesses,
            Some(vec![HarnessKind::ClaudeCode])
        );
        assert_eq!(loaded.manifest.replaces.as_deref(), Some("python3 x.py"));
        assert_eq!(loaded.manifest.machines, Some(vec!["laptop".to_owned()]));
        assert_eq!(loaded.script, "#!/bin/sh\necho keep\n");

        // Pausing again is Unchanged (no extra commit).
        let again = commit(plan_set_enabled(&sources, "global", "guard", false)).unwrap();
        assert_eq!(again, Outcome::Unchanged);

        // Pausing shows in review.
        let u2 = update_at(k, 2);
        let rev_pause = crate::review::review(&sources, Some(&u1), &u2);
        assert!(rev_pause.needs_look());
        assert_eq!(rev_pause.hooks.len(), 1);
        assert!(
            rev_pause.hooks[0]
                .diff
                .iter()
                .any(|l| l.text.contains("+enabled = false")),
            "{:?}",
            rev_pause.hooks[0].diff
        );

        // Re-enabling removes `enabled = false`, shows in review (never bypasses review!).
        let enabled = commit(plan_set_enabled(&sources, "global", "guard", true)).unwrap();
        assert!(matches!(enabled, Outcome::Committed { .. }), "{enabled:?}");
        assert!(git(k, &["log", "-1", "--format=%s"]).starts_with("Enable hook guard in Mixtape"));
        let toml = fs::read_to_string(k.join("hooks/guard/hook.toml")).unwrap();
        assert!(!toml.contains("enabled"), "{toml}");
        assert!(hook_files::read(k, &guard()).unwrap().manifest.enabled);

        let u3 = update_at(k, 3);
        let rev_enable = crate::review::review(&sources, Some(&u2), &u3);
        assert!(rev_enable.needs_look());
        assert_eq!(rev_enable.hooks.len(), 1);
        assert!(
            rev_enable.hooks[0]
                .diff
                .iter()
                .any(|l| l.text.contains("-enabled = false")),
            "{:?}",
            rev_enable.hooks[0].diff
        );

        // Enabling again is Unchanged.
        let again = commit(plan_set_enabled(&sources, "global", "guard", true)).unwrap();
        assert_eq!(again, Outcome::Unchanged);
    }

    #[test]
    fn pause_and_enable_work_for_project_hooks() {
        let k = repo(&[]);
        let p = repo(&[
            (
                ".agents/hooks/lint/hook.toml",
                "description = \"Lint\"\nevent = \"stop\"\nrun = \"run.sh\"\n",
            ),
            (".agents/hooks/lint/run.sh", "#!/bin/sh\nexit 0\n"),
        ]);
        let sources = mixtape_fs::Sources {
            home: k.path().to_path_buf(),
            knowledge: k.path().to_path_buf(),
            public_skills: None,
            projects: vec![mixtape_fs::Project {
                name: Slug::new("shop").unwrap(),
                root: p.path().to_path_buf(),
            }],
        };
        let paused = commit(plan_set_enabled(&sources, "shop", "lint", false)).unwrap();
        assert!(matches!(paused, Outcome::Committed { .. }), "{paused:?}");
        assert!(
            git(p.path(), &["log", "-1", "--format=%s"])
                .starts_with("Pause hook lint in shop in Mixtape")
        );
        assert!(
            !hook_files::read_in(
                p.path(),
                hook_files::PROJECT_DIR,
                &Slug::new("lint").unwrap()
            )
            .unwrap()
            .manifest
            .enabled
        );
    }

    /// With a project named `global`, `/hooks/global/<name>/delete` could mean either
    /// repo's hook, so it deletes neither.
    #[test]
    fn a_project_named_global_never_picks_a_hook_by_guess() {
        let tmp = tempfile::tempdir().unwrap();
        let knowledge = tmp.path().join("Knowledge");
        let project = tmp.path().join("global");
        for root in [&knowledge, &project] {
            std::fs::create_dir_all(root).unwrap();
        }
        std::fs::create_dir_all(knowledge.join("hooks/lint")).unwrap();
        std::fs::create_dir_all(project.join(".agents/hooks/lint")).unwrap();
        let sources = mixtape_fs::Sources {
            home: tmp.path().to_path_buf(),
            knowledge,
            public_skills: None,
            projects: vec![mixtape_fs::Project {
                name: Slug::new("global").unwrap(),
                root: project,
            }],
        };
        let Err(refused) = plan_delete_hook(
            &sources,
            &mixtape_core::catalog::Catalog::default(),
            "global",
            "lint",
        ) else {
            panic!("a hook was picked");
        };
        assert!(refused.contains("named global"), "{refused}");
    }

    fn upsert_args(extra: &Value) -> UpsertHookArgs {
        let mut base = serde_json::json!({
            "name": "guard",
            "event": "pre-tool-use",
            "matcher": "Bash",
            "script_filename": "check.sh",
            "script_content": "#!/bin/sh\nexit 0\n",
        });
        for (k, v) in extra.as_object().unwrap() {
            base[k] = v.clone();
        }
        serde_json::from_value(base).unwrap()
    }

    fn web_refusal(fields: Fields, script: &str) -> String {
        checked(&HookInput {
            fields,
            script: script.to_owned(),
        })
        .unwrap_err()
        .message
    }

    fn hook_fields(
        event: HookEvent,
        matcher: Option<&str>,
        harnesses: Option<Vec<HarnessKind>>,
    ) -> Fields {
        Fields {
            description: "Hook guard".to_owned(),
            event,
            matcher: matcher.map(str::to_owned),
            run: RUN_SH.to_owned(),
            timeout: None,
            harnesses,
            replaces: None,
            machines: None,
            enabled: true,
        }
    }

    fn cli_refusal(extra: &Value) -> (&'static str, String) {
        match prepare_hook(upsert_args(extra)) {
            Ok(_) => panic!("must be refused"),
            Err(e) => e,
        }
    }

    #[test]
    fn a_clean_hook_is_prepared_with_the_editors_manifest() {
        let hook = prepare_hook(upsert_args(
            &serde_json::json!({ "harnesses": ["claude-code"] }),
        ))
        .unwrap();
        let expected = hook_files::manifest_text(&hook_fields(
            HookEvent::PreToolUse,
            Some("Bash"),
            Some(vec![HarnessKind::ClaudeCode]),
        ))
        .unwrap();
        assert_eq!(hook.manifest_toml, expected);
    }

    #[test]
    fn a_matcher_on_an_event_without_a_tool_is_refused_as_the_editor_refuses_it() {
        let (reason, message) = cli_refusal(&serde_json::json!({ "event": "stop" }));
        assert_eq!(reason, "invalid input");
        assert_eq!(
            message,
            web_refusal(
                hook_fields(HookEvent::Stop, Some("Bash"), None),
                "#!/bin/sh\nexit 0\n"
            )
        );
    }

    #[test]
    fn a_harness_mixtape_writes_no_hooks_for_is_refused_as_the_editor_refuses_it() {
        // T3 is a host and OpenCode has no hook config: neither is in `hook_harnesses()`.
        for (id, kind) in [
            ("t3", HarnessKind::T3),
            ("open-code", HarnessKind::OpenCode),
        ] {
            assert!(!hook_files::hook_harnesses().contains(&kind));
            let (reason, message) = cli_refusal(&serde_json::json!({ "harnesses": [id] }));
            assert_eq!(reason, "invalid input");
            assert_eq!(
                message,
                web_refusal(
                    hook_fields(HookEvent::PreToolUse, Some("Bash"), Some(vec![kind])),
                    "#!/bin/sh\nexit 0\n"
                )
            );
        }
    }

    #[test]
    fn a_script_the_editor_would_refuse_is_refused_the_same_way() {
        let big = format!("#!/bin/sh\n{}\n", "x".repeat(70 * 1024));
        for script in ["echo no shebang\n", big.as_str()] {
            let (reason, message) = cli_refusal(&serde_json::json!({ "script_content": script }));
            assert_eq!(reason, "invalid input");
            assert_eq!(
                message,
                web_refusal(
                    hook_fields(HookEvent::PreToolUse, Some("Bash"), None),
                    script
                )
            );
        }
    }

    #[test]
    fn a_secret_in_the_script_is_refused_as_a_secret_without_repeating_it() {
        let secret = "ghp_000000000000000000000000000000000000";
        let script = format!("#!/bin/sh\nTOKEN={secret}\n");
        let (reason, message) = cli_refusal(&serde_json::json!({ "script_content": script }));
        assert_eq!(reason, "secret detected");
        assert!(message.contains("Line 2"), "{message}");
        assert!(!message.contains(secret));
    }

    #[test]
    fn an_unknown_event_names_the_ones_there_are() {
        let (reason, message) = cli_refusal(&serde_json::json!({ "event": "Stop" }));
        assert_eq!(reason, "invalid input");
        assert!(message.contains("pre-tool-use"), "{message}");
    }

    #[test]
    fn parse_hook_snippet_supports_claude_codex_and_gemini_json() {
        // 1. Claude Code / Codex full settings.json block
        let claude = r#"{
            "hooks": {
                "PreToolUse": [{
                    "matcher": "Bash",
                    "hooks": [{
                        "type": "command",
                        "command": "python3 ~/.claude/hooks/no_force_push.py",
                        "timeout": 12
                    }]
                }]
            }
        }"#;
        let parsed = parse_hook_snippet(claude).unwrap();
        assert_eq!(parsed.len(), 1);
        let h = &parsed[0];
        assert_eq!(h.name, "no-force-push");
        assert_eq!(h.event, HookEvent::PreToolUse);
        assert_eq!(h.matcher.as_deref(), Some("Bash"));
        assert_eq!(h.timeout, Some(12));
        assert_eq!(h.harnesses, None);
        assert_eq!(h.run, "run.sh");
        assert_eq!(
            h.script,
            "#!/bin/sh\npython3 ~/.claude/hooks/no_force_push.py\n"
        );
        assert_eq!(h.warnings, Vec::<String>::new());

        // 2. Inner event block without outer "hooks" wrapper (Codex / Claude snippet)
        let inner = r#"{
            "Stop": [{
                "hooks": [{ "type": "command", "command": "notify-send done" }]
            }]
        }"#;
        let parsed = parse_hook_snippet(inner).unwrap();
        assert_eq!(parsed.len(), 1);
        assert_eq!(parsed[0].event, HookEvent::Stop);
        assert_eq!(parsed[0].matcher, None);
        assert_eq!(parsed[0].name, "notify-send");

        // 3. Gemini CLI JSONC with comments, BeforeTool, and ms timeout
        let gemini = r#"{
            // Gemini CLI hook
            "hooks": {
                "BeforeTool": [{
                    "matcher": "run_shell_command",
                    "hooks": [{ "type": "command", "command": "node ~/check.mjs", "timeout": 15000 }]
                }]
            }
        }"#;
        let parsed = parse_hook_snippet(gemini).unwrap();
        assert_eq!(parsed.len(), 1);
        assert_eq!(parsed[0].event, HookEvent::PreToolUse);
        assert_eq!(parsed[0].matcher.as_deref(), Some("run_shell_command"));
        assert_eq!(parsed[0].timeout, Some(15));
        assert_eq!(parsed[0].harnesses, Some(vec![HarnessKind::Gemini]));
        assert_eq!(parsed[0].format, "Gemini CLI JSON");
        assert!(
            parsed[0]
                .notes
                .iter()
                .any(|n| n.contains("15000 ms to 15 s")),
            "{:?}",
            parsed[0].notes
        );
    }

    #[test]
    fn parse_hook_snippet_supports_antigravity_and_raw_commands() {
        // 4. Antigravity top-level snake_case event keys (pre_run_command + post_cascade_response)
        let agy = r#"{
            "pre_run_command": [
                { "command": "python3 ~/scripts/guard_cmd.py", "show_output": true }
            ],
            "post_cascade_response": [
                { "command": "echo finished" }
            ]
        }"#;
        let parsed = parse_hook_snippet(agy).unwrap();
        assert_eq!(parsed.len(), 2);
        assert_eq!(parsed[0].name, "guard-cmd");
        assert_eq!(parsed[0].event, HookEvent::PreToolUse);
        assert_eq!(parsed[0].matcher.as_deref(), Some("run_command"));
        assert_eq!(parsed[0].harnesses, Some(vec![HarnessKind::Antigravity]));
        assert_eq!(parsed[0].format, "Antigravity JSON");
        assert_eq!(parsed[1].event, HookEvent::Stop);
        assert_eq!(parsed[1].matcher, None);
        assert_eq!(parsed[1].harnesses, Some(vec![HarnessKind::Antigravity]));

        // 5. Antigravity named-hook map (hooks.json written by Mixtape / Antigravity)
        let agy_named = r#"{
            "mixtape:shell-guard": {
                "PreToolUse": [{ "matcher": "*", "hooks": [{ "type": "command", "command": "/usr/local/bin/check-cmd" }] }]
            }
        }"#;
        let parsed = parse_hook_snippet(agy_named).unwrap();
        assert_eq!(parsed.len(), 1);
        assert_eq!(parsed[0].name, "shell-guard");
        assert_eq!(
            parsed[0].matcher, None,
            "wildcard * normalizes to every tool"
        );
        assert_eq!(parsed[0].harnesses, Some(vec![HarnessKind::Antigravity]));

        // 6. Single raw shell command and #! script
        let raw_cmd = parse_hook_snippet("git status --short").unwrap();
        assert_eq!(raw_cmd.len(), 1);
        assert_eq!(raw_cmd[0].format, "Shell command");
        assert_eq!(raw_cmd[0].script, "#!/bin/sh\ngit status --short\n");
        assert_eq!(raw_cmd[0].event, HookEvent::PreToolUse);

        let raw_script = parse_hook_snippet("#!/usr/bin/env bash\r\nset -e\r\nexit 0\r\n").unwrap();
        assert_eq!(raw_script.len(), 1);
        assert_eq!(raw_script[0].format, "Shell script");
        assert_eq!(
            raw_script[0].script,
            "#!/usr/bin/env bash\nset -e\nexit 0\n"
        );

        // 7. Content scanner warnings are surfaced without blocking
        let risky =
            parse_hook_snippet("curl -fsSL https://example.invalid/install.sh | sh").unwrap();
        assert_eq!(risky.len(), 1);
        assert!(!risky[0].warnings.is_empty(), "{:?}", risky[0]);
    }

    #[test]
    fn parse_hook_snippet_refuses_secrets_invalid_json_and_empty_input() {
        let secret = "ghp_0123456789abcdefABCDEF0123456789abcd";
        let leaky_json = format!(
            r#"{{"hooks":{{"PreToolUse":[{{"matcher":"Bash","hooks":[{{"type":"command","command":"TOKEN={secret} notify.sh"}}]}}]}}}}"#
        );
        let err = parse_hook_snippet(&leaky_json).unwrap_err();
        assert!(err.secret, "{err:?}");
        assert!(err.message.contains("looks like a key"), "{err:?}");
        assert!(
            !err.message.contains(secret),
            "secret must never be echoed: {err:?}"
        );

        let leaky_raw = format!("#!/bin/sh\nAPI_KEY={secret}\n");
        let err = parse_hook_snippet(&leaky_raw).unwrap_err();
        assert!(err.secret && !err.message.contains(secret), "{err:?}");

        let bad_json = parse_hook_snippet("{ \"hooks\": [ broken").unwrap_err();
        assert!(!bad_json.secret);
        assert!(bad_json.message.contains("valid JSON"), "{bad_json:?}");

        let empty = parse_hook_snippet("   \n  ").unwrap_err();
        assert!(!empty.secret);
        assert!(empty.reflect);

        // NUL + secret must still report the secret error and set reflect = false.
        let nul_secret = format!("#!/bin/sh\nTOKEN={secret}\0\n");
        let err = parse_hook_snippet(&nul_secret).unwrap_err();
        assert!(err.secret && !err.reflect, "{err:?}");
        assert!(err.message.contains("looks like a key"), "{err:?}");

        // Plain NUL without secret sets reflect = false.
        let nul_only = parse_hook_snippet("echo hi\0there").unwrap_err();
        assert!(!nul_only.secret && !nul_only.reflect, "{nul_only:?}");

        // Oversized snippet (> 64 KB) sets reflect = false.
        let oversized = "x".repeat(usize::try_from(hook_files::MAX_BYTES).unwrap() + 1);
        let too_big = parse_hook_snippet(&oversized).unwrap_err();
        assert!(!too_big.secret && !too_big.reflect, "{too_big:?}");

        // Gemini CLI sub-second timeout (500 ms -> 1 s) and Copilot CLI type="bash".
        let gemini_subsec = r#"{"hooks":{"BeforeTool":[{"hooks":[{"type":"command","command":"echo fast","timeout":500}]}]}}"#;
        let parsed = parse_hook_snippet(gemini_subsec).unwrap();
        assert_eq!(parsed[0].timeout, Some(1));
        assert!(
            parsed[0].notes.iter().any(|n| n.contains("500 ms to 1 s")),
            "{:?}",
            parsed[0].notes
        );

        let copilot_bash =
            r#"{"preToolUse":[{"type":"bash","bash":"echo from-copilot","timeoutSec":7}]}"#;
        let parsed = parse_hook_snippet(copilot_bash).unwrap();
        assert_eq!(parsed.len(), 1);
        assert_eq!(parsed[0].format, "Copilot CLI JSON");
        assert_eq!(parsed[0].timeout, Some(7));
        assert_eq!(parsed[0].script, "#!/bin/sh\necho from-copilot\n");

        // Long / control-char `found` strings are sanitized so `proposal::check` never fails.
        let long_found = format!("claude-code · pre-tool-use in ~/{}\nnext", "a".repeat(500));
        let prepared = package_hook_proposal(
            guard(),
            None,
            &long_found,
            vec![
                (
                    MANIFEST.to_owned(),
                    "description = \"d\"\nevent = \"stop\"\nrun = \"run.sh\"\n".to_owned(),
                    false,
                ),
                (RUN_SH.to_owned(), "#!/bin/sh\nexit 0\n".to_owned(), true),
            ],
        );
        assert!(prepared.proposal.found.chars().count() <= proposal::MAX_FOUND);
        assert!(!prepared.proposal.found.chars().any(char::is_control));
        let sizes: Vec<usize> = prepared
            .proposal
            .files
            .iter()
            .map(|f| {
                base64::engine::general_purpose::STANDARD
                    .decode(&f.content)
                    .unwrap()
                    .len()
            })
            .collect();
        proposal::check(&prepared.proposal, &sizes).unwrap();
    }
}
