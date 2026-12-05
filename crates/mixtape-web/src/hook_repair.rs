//! The one-time repair for hooks brought in before hooks carried their scripts (decision
//! "A hook brought into Mixtape carries its script"): their `run.sh` only calls a script
//! outside Mixtape, which other machines don't have. Home's To Review offers **Bring its
//! script in** (the script is copied into the hook's folder and `run.sh` calls the copy)
//! or, when the script can't be brought in from this machine, **This machine only**.
//!
//! Each is one change through [`crate::change::commit_change`]. The planners take no axum
//! or `AppState` types; the handlers check the session and CSRF token, re-scan, plan and
//! commit.

use std::path::Path;

use axum::Form;
use axum::extract::{Path as UrlPath, State};
use axum::http::HeaderMap;
use axum::response::{IntoResponse, Response};
use mixtape_core::catalog::Catalog;
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::kernel::{Scope, Slug};
use mixtape_fs::library::{self, TreeFile};
use mixtape_fs::outside::{self, Outside, WrappedHook};

use crate::AppState;
use crate::change::Owner;
use crate::import::{self, ItemForm, Plan, Write};

const GONE: &str =
    "That hook changed or isn't in Mixtape any more. Reload the page; nothing changed.";

/// One repair row on Home's To Review.
#[derive(Clone, Debug)]
pub struct RepairRow {
    pub name: String,
    /// The script it calls from outside Mixtape.
    pub script: String,
    /// `script` (Bring its script in), `machine` (This machine only), or `pair` (no button:
    /// this machine must be paired under the hub's name first).
    pub action: &'static str,
    /// Why it can't be brought in, for `machine`; empty otherwise.
    pub why: String,
}

/// What To Review offers for each wrapped hook. A hook whose script can't be brought in
/// and that is limited to machines already needs nothing. When the fix needs a machine
/// limit and no paired machine has the hub's name (`machine` is Err), the row says to pair
/// first (`pair`) instead of offering a button that would be refused.
#[must_use]
pub fn rows(outside: &Outside, machine: &Result<String, String>) -> Vec<RepairRow> {
    outside
        .wrapped
        .iter()
        .filter_map(|w| {
            let needs_limit =
                w.machines.is_none() && (w.carry.file.is_none() || w.carry.machine_only.is_some());
            if let (true, Err(why)) = (needs_limit, machine) {
                return Some(RepairRow {
                    name: w.name.to_string(),
                    script: w.script.clone(),
                    action: "pair",
                    why: why.clone(),
                });
            }
            if w.carry.file.is_some() {
                Some(RepairRow {
                    name: w.name.to_string(),
                    script: w.script.clone(),
                    action: "script",
                    why: String::new(),
                })
            } else if w.machines.is_none() {
                Some(RepairRow {
                    name: w.name.to_string(),
                    script: w.script.clone(),
                    action: "machine",
                    why: w.carry.machine_only.clone().unwrap_or_default(),
                })
            } else {
                None
            }
        })
        .collect()
}

/// The wrapped hook a request names, found again in a fresh scan.
fn find<'a>(
    outside: &'a Outside,
    catalog: &Catalog,
    name: &str,
) -> Result<&'a WrappedHook, String> {
    let slug = Slug::new(name).map_err(|_| GONE.to_owned())?;
    let listed = catalog
        .hooks
        .iter()
        .any(|h| h.scope == Scope::Global && h.name == slug);
    outside
        .wrapped
        .iter()
        .find(|w| w.name == slug)
        .filter(|_| listed)
        .ok_or_else(|| GONE.to_owned())
}

/// The hook's folder in the knowledge repo, read whole; a folder holding a link, `.git` or
/// anything that isn't a plain file is refused.
fn read_folder(knowledge: &Path, name: &str) -> Result<library::Tree, String> {
    let dir = knowledge.join("hooks").join(name);
    if !std::fs::symlink_metadata(&dir).is_ok_and(|m| m.is_dir()) {
        return Err(GONE.to_owned());
    }
    let tree = library::read_tree(&dir).map_err(|e| format!("hooks/{name} can't be read: {e}."))?;
    if let Some(first) = tree.skipped.first() {
        return Err(format!(
            "hooks/{name} holds {}, which Mixtape doesn't copy; fix it by hand.",
            first.display()
        ));
    }
    Ok(tree)
}

/// `hook.toml` with `machines = ["<machine>"]` added, checked to read back as the same
/// manifest with only that limit added.
fn limited(text: &str, machine: &str) -> Result<String, String> {
    let before: mixtape_core::catalog::HookManifest =
        toml::from_str(text).map_err(|e| format!("Its hook.toml isn't valid: {}", e.message()))?;
    if before.machines.is_some() {
        return Ok(text.to_owned());
    }
    let mut out = text.to_owned();
    if !out.is_empty() && !out.ends_with('\n') {
        out.push('\n');
    }
    out.push_str(&outside::machines_line(machine));
    let after: mixtape_core::catalog::HookManifest = toml::from_str(&out)
        .map_err(|_| "Its hook.toml can't take a machine limit; add it by hand.".to_owned())?;
    let expected = mixtape_core::catalog::HookManifest {
        machines: Some(vec![machine.to_owned()]),
        ..before
    };
    if after != expected {
        return Err("Its hook.toml can't take a machine limit; add it by hand.".to_owned());
    }
    Ok(out)
}

/// `script` with its command line `line` (not a comment) replaced by `with`.
fn replace_line(script: &str, line: &str, with: &str) -> Option<String> {
    let mut done = false;
    let mut out = String::with_capacity(script.len() + with.len());
    for l in script.split_inclusive('\n') {
        let t = l.trim();
        if !done && t == line && !t.starts_with('#') {
            out.push_str(with);
            out.push('\n');
            done = true;
        } else {
            out.push_str(l);
        }
    }
    (done && out != script).then_some(out)
}

fn text_of(tree: &library::Tree, rel: &str) -> Option<String> {
    tree.files
        .iter()
        .find(|f| f.rel == Path::new(rel))
        .and_then(|f| String::from_utf8(f.bytes.clone()).ok())
}

fn set(tree: &mut library::Tree, rel: &str, bytes: Vec<u8>, executable: bool) {
    if let Some(f) = tree.files.iter_mut().find(|f| f.rel == Path::new(rel)) {
        f.bytes = bytes;
    } else {
        tree.files.push(TreeFile {
            rel: rel.into(),
            bytes,
            executable,
        });
    }
}

/// Plans **Bring its script in**: the script copied into `hooks/<name>/`, `run.sh` calling
/// the copy, and the hook limited to `machine` when its command names other local paths.
///
/// # Errors
/// The hook isn't a wrapped one any more, its script can't be brought in from here, or its
/// folder already holds another file of the copy's name.
pub(crate) fn plan_bring_script(
    knowledge: &Path,
    outside: &Outside,
    catalog: &Catalog,
    name: &str,
    machine: &Result<String, String>,
) -> Result<Plan, String> {
    let w = find(outside, catalog, name)?;
    let Some(copy) = w.carry.file.clone() else {
        return Err(format!(
            "{} can't be brought in: {}.",
            w.script,
            w.carry
                .machine_only
                .as_deref()
                .unwrap_or("it isn't on this machine")
        ));
    };
    let mut tree = read_folder(knowledge, name)?;
    let manifest_text = text_of(&tree, "hook.toml").ok_or_else(|| GONE.to_owned())?;
    let manifest: mixtape_core::catalog::HookManifest =
        toml::from_str(&manifest_text).map_err(|_| GONE.to_owned())?;
    let run = manifest.run.clone();
    let script = text_of(&tree, &run).ok_or_else(|| GONE.to_owned())?;
    let line = mixtape_core::catalog::hook_command::wrapper_line(&script)
        .ok_or_else(|| GONE.to_owned())?;
    let rewritten =
        replace_line(&script, line, w.carry.command.trim()).ok_or_else(|| GONE.to_owned())?;
    let copy_rel = copy.rel.to_string_lossy().into_owned();
    if let Some(there) = tree.files.iter().find(|f| f.rel == copy.rel)
        && there.bytes != copy.bytes
    {
        return Err(format!(
            "hooks/{name} already holds a different {copy_rel}; bring the script in by hand."
        ));
    }
    let run_exec = tree
        .files
        .iter()
        .find(|f| f.rel == Path::new(&run))
        .is_some_and(|f| f.executable);
    set(&mut tree, &run, rewritten.into_bytes(), run_exec);
    set(&mut tree, &copy_rel, copy.bytes, copy.executable);
    if w.carry.machine_only.is_some() {
        let limited = limited(&manifest_text, machine.as_ref().map_err(Clone::clone)?)?;
        set(&mut tree, "hook.toml", limited.into_bytes(), false);
    }
    Ok(Plan {
        kind: RepoKind::Knowledge,
        root: knowledge.to_path_buf(),
        writes: vec![Write::Tree {
            rel: format!("hooks/{name}"),
            tree,
            replace: true,
        }],
        message: format!("Bring {}'s script {} into Mixtape", name, w.script),
    })
}

/// Plans **This machine only**: `machines = ["<machine>"]` added to the hook's `hook.toml`.
///
/// # Errors
/// The hook isn't a wrapped one any more, or is limited already.
pub(crate) fn plan_this_machine(
    knowledge: &Path,
    outside: &Outside,
    catalog: &Catalog,
    name: &str,
    machine: &Result<String, String>,
) -> Result<Plan, String> {
    let machine = machine.as_ref().map_err(Clone::clone)?;
    let w = find(outside, catalog, name)?;
    if w.machines.is_some() {
        return Err(format!("{name} is limited to machines already."));
    }
    let mut tree = read_folder(knowledge, name)?;
    let text = text_of(&tree, "hook.toml").ok_or_else(|| GONE.to_owned())?;
    let limited = limited(&text, machine)?;
    set(&mut tree, "hook.toml", limited.into_bytes(), false);
    Ok(Plan {
        kind: RepoKind::Knowledge,
        root: knowledge.to_path_buf(),
        writes: vec![Write::Tree {
            rel: format!("hooks/{name}"),
            tree,
            replace: true,
        }],
        message: format!("Run the hook {name} on {machine} only"),
    })
}

/// `POST /hooks/{scope}/{name}/script`: Bring its script in.
pub(crate) async fn bring_script(
    State(s): State<AppState>,
    headers: HeaderMap,
    UrlPath((scope, name)): UrlPath<(String, String)>,
    Owner { body: Form(f), .. }: Owner<Form<ItemForm>>,
) -> Response {
    act(&s, &headers, &scope, &name, &f, plan_bring_script, "script").await
}

/// `POST /hooks/{scope}/{name}/machine`: This machine only.
pub(crate) async fn this_machine(
    State(s): State<AppState>,
    headers: HeaderMap,
    UrlPath((scope, name)): UrlPath<(String, String)>,
    Owner { body: Form(f), .. }: Owner<Form<ItemForm>>,
) -> Response {
    act(
        &s,
        &headers,
        &scope,
        &name,
        &f,
        plan_this_machine,
        "machine",
    )
    .await
}

type Planner = fn(&Path, &Outside, &Catalog, &str, &Result<String, String>) -> Result<Plan, String>;

/// The name a "this machine only" limit holds: the paired machine named like the hub
/// (`hub_name`), compared trimmed and ignoring case, as that machine paired. Err when no
/// paired machine is, so a limit would hold no machine at all.
///
/// # Errors
/// No paired machine is called `hub`.
pub fn paired_as(hub: &str, paired: &[String]) -> Result<String, String> {
    paired
        .iter()
        .find(|m| m.trim().eq_ignore_ascii_case(hub.trim()))
        .map(|m| m.trim().to_owned())
        .ok_or_else(|| {
            format!(
                "No paired machine is called {hub}, so Mixtape can't keep this hook on this machine. Pair this machine's mixtaped as {hub} first"
            )
        })
}

async fn act(
    s: &AppState,
    headers: &HeaderMap,
    scope: &str,
    name: &str,
    f: &ItemForm,
    plan: Planner,
    done: &str,
) -> Response {
    if scope != "global"
        || s.sources
            .projects
            .iter()
            .any(|p| p.name.as_str() == "global")
    {
        return import::refuse(headers, "Only Global hooks are repaired here.");
    }
    let snap = match import::fresh(s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    match plan(
        &s.sources.knowledge,
        &snap.outside,
        &snap.catalog,
        name,
        &s.this_machine(),
    ) {
        Ok(p) => import::commit(s, headers, &f.csrf, vec![p], &format!("/?done={done}")).await,
        Err(m) => import::refuse(headers, m),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn this_machine_is_the_paired_one_named_like_the_hub() {
        let paired = ["laptop".to_owned(), " Omni-Hub ".to_owned()];
        assert_eq!(paired_as("omni-hub", &paired).unwrap(), "Omni-Hub");
        assert!(
            paired_as("other", &paired)
                .unwrap_err()
                .contains("No paired machine is called other")
        );
        assert!(paired_as("x", &[]).is_err());
    }

    #[test]
    fn a_limit_is_added_once_and_reads_back() {
        let text = "description = \"x\"\nevent = \"stop\"\nrun = \"run.sh\"";
        let out = limited(text, "box").unwrap();
        assert!(out.ends_with("\nmachines = [\"box\"]\n"), "{out}");
        assert_eq!(limited(&out, "other").unwrap(), out);
        assert!(limited("not toml = = =", "box").is_err());
    }
}
