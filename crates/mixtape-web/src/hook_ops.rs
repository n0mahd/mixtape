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

struct PreparedHookProposal {
    slug: Slug,
    proposal: NewProposal,
    hook_base: Option<String>,
    file_names: Vec<String>,
    scanner_warnings: Vec<Value>,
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

    let key = mixtape_fs::edit::content_hash(&hash_input)[..32].to_owned();
    let proposal = NewProposal {
        key,
        kind: Kind::Hook,
        name: slug.to_string(),
        files: encoded_files,
        base: None,
        found: "Proposed via MCP propose_hook".to_owned(),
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

    Ok(package_hook_proposal(slug, hook_base, raw_files))
}

/// Stages a new hook or an edit to an existing Global hook in `<state_dir>/proposals.json`
/// (mode `0600`, out of git, non-executable) for explicit owner passkey approval.
pub(crate) async fn propose_hook(s: &AppState, machine: &str, args: Value) -> ToolOutcome {
    let Some(w) = s.writer.clone() else {
        return ToolOutcome::err("read-only hub", "This hub is read-only.");
    };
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
            ToolOutcome::ok(json!({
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
        Err(ProposalRefusal::Rule(why)) => ToolOutcome::err("invalid input", why),
        Err(ProposalRefusal::Full(why)) => ToolOutcome::err("proposal queue full", why),
        Err(ProposalRefusal::Failed(why)) => {
            tracing::warn!("couldn't stage hook proposal: {why}");
            ToolOutcome::err("failed", "The hub couldn't stage the hook proposal.")
        }
    }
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
}
