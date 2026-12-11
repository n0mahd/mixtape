//! Bringing something found on this machine into Mixtape, as a proposal (Local Mixtape).
//!
//! Each item is named by the key the page showed (`skill:~/.claude/skills/x`,
//! `hook:<config>#<fingerprint>`, `agent:~/.claude/agents/x.md`) and found again in a fresh
//! look at this machine, so no path from a request is ever opened. It is read with the
//! hub's own rules (`mixtape_fs::outside`, `mixtape_fs::library::read_tree`: bounded, plain
//! files only, links and `.git` left out) and checked with the proposal rules both ends
//! share. Nothing on the machine moves: once the owner approves it and the update arrives,
//! mxtp swaps the original for Mixtape's link only where it is an exact copy.

use base64::Engine as _;
use mixtape_core::catalog::DefKind;
use mixtape_core::catalog::secret::secret_line;
use mixtape_core::distribution::{HarnessView, command_holds_secret};
use mixtape_core::proposal::{self, File, Kind, NewProposal};
use mixtape_core::release::SourceId;
use mixtape_fs::Sources;
use mixtape_fs::outside::{self, HookOwner, Outside};

use crate::config::{Config, Paths};
use crate::sources::key;

/// The store as this machine holds it: Mixtape's local copies of the last update.
#[must_use]
pub fn local_sources(paths: &Paths) -> Sources {
    let public = paths.sources.join(key(&SourceId::PublicSkills));
    Sources {
        home: paths.home.clone(),
        knowledge: paths.sources.join(key(&SourceId::Knowledge)),
        public_skills: public.is_dir().then_some(public),
        projects: Vec::new(),
    }
}

/// One look at what sits outside Mixtape here, and the agents' folders it came from.
#[must_use]
pub fn look(sources: &Sources) -> (Outside, Vec<HarnessView>) {
    let views = mixtape_fs::scan_harnesses(sources);
    let catalog = mixtape_fs::load_catalog(sources);
    let out = outside::scan(sources, &catalog, &views, &outside::Rules::default());
    (out, views)
}

const GONE: &str = "That item changed or is already in Mixtape. Reload the page.";

type Parts = (Kind, String, Vec<File>, String);

fn file(path: &str, bytes: &[u8], executable: bool) -> File {
    File {
        path: path.to_owned(),
        content: base64::engine::general_purpose::STANDARD.encode(bytes),
        executable,
    }
}

/// A fresh key for a proposal: 32 lowercase hex digits.
fn fresh_key() -> String {
    uuid::Uuid::new_v4().simple().to_string()
}

fn skill_parts(paths: &Paths, out: &Outside, item_key: &str) -> Result<Parts, String> {
    let item = out.skills.iter().find(|s| s.key == item_key).ok_or(GONE)?;
    if let Some(why) = item.blocked() {
        return Err(format!("{why}, so it can't be brought in."));
    }
    if !item.actionable() {
        return Err("Mixtape has this skill already, or you chose to leave it outside.".to_owned());
    }
    let real = item.real.as_ref().ok_or(GONE)?;
    let home = std::fs::canonicalize(&paths.home).unwrap_or_else(|_| paths.home.clone());
    if !real.starts_with(&home) {
        return Err("Mixtape brings in skills only from your home folder.".to_owned());
    }
    let tree = mixtape_fs::library::read_tree(real)
        .map_err(|e| format!("{} can't be read: {e}.", item.shown_real))?;
    // Hidden files (an `.env`, a tool's settings) stay on this machine: they are where
    // secrets live, and the proposal rules refuse them.
    let files = tree
        .files
        .iter()
        .filter(|f| {
            !f.rel
                .components()
                .any(|c| c.as_os_str().to_string_lossy().starts_with('.'))
        })
        .map(|f| file(&f.rel.to_string_lossy(), &f.bytes, f.executable))
        .collect();
    Ok((
        Kind::Skill,
        item.name.clone(),
        files,
        item.shown_real.clone(),
    ))
}

fn clean_found(raw: &str) -> String {
    let cleaned: String = raw
        .chars()
        .map(|c| if c.is_control() { ' ' } else { c })
        .collect();
    if cleaned.chars().count() <= proposal::MAX_FOUND {
        return cleaned;
    }
    let mut out: String = cleaned
        .chars()
        .take(proposal::MAX_FOUND.saturating_sub(1))
        .collect();
    out.push('…');
    out
}

/// Packages one discovered [`outside::OutsideHook`] into `Kind::Hook` proposal parts
/// (`name`, `files`, `found`), reusing `hook_carry` and refusing any secret in the command,
/// generated manifest/script, or carried script without repeating the secret.
pub(crate) fn hook_proposal_parts(
    machine: Result<&str, &str>,
    hook: &outside::OutsideHook,
) -> Result<(String, Vec<File>, String), String> {
    hook_proposal_parts_with_override(machine, hook, false)
}

/// Like [`hook_proposal_parts`], with explicit opt-in (`allow_tool = true`) to stage
/// `HookOwner::Tool` hooks while still enforcing every hard block and secret check.
pub(crate) fn hook_proposal_parts_with_override(
    machine: Result<&str, &str>,
    hook: &outside::OutsideHook,
    allow_tool: bool,
) -> Result<(String, Vec<File>, String), String> {
    if hook.kept || matches!(hook.owner, HookOwner::Mixtape(_)) {
        return Err(GONE.to_owned());
    }
    let blocked = if allow_tool {
        hook.hard_blocked()
    } else {
        hook.blocked()
    };
    if let Some(why) = blocked {
        return Err(format!("{why}, so it can't be brought in."));
    }
    if !allow_tool && hook.owner != HookOwner::Owner {
        return Err(GONE.to_owned());
    }
    if command_holds_secret(&hook.command) {
        return Err(format!(
            "hook {} looks like it holds a secret, so it stays on this machine; move it to an environment variable first.",
            hook.name
        ));
    }
    if hook.carry.machine_only.is_some()
        && let Err(why) = machine
    {
        return Err(format!("{why}, so it can't be brought in."));
    }
    let manifest = outside::hook_manifest(hook, machine.unwrap_or_default())?;
    let script = outside::hook_script(hook);
    for (path, text) in [
        ("hook.toml", manifest.as_str()),
        (outside::HOOK_SCRIPT, script.as_str()),
    ] {
        if let Some(line) = secret_line(text) {
            return Err(format!(
                "{path} for hook {} looks like it holds a key (line {line}), so it stays on this machine; take the key out first.",
                hook.name
            ));
        }
    }
    let mut files = vec![
        file("hook.toml", manifest.as_bytes(), false),
        file(outside::HOOK_SCRIPT, script.as_bytes(), true),
    ];
    if let Some(carried) = &hook.carry.file {
        let path = carried.rel.to_string_lossy().into_owned();
        if let Ok(text) = std::str::from_utf8(&carried.bytes)
            && let Some(line) = secret_line(text)
        {
            return Err(format!(
                "{path} for hook {} looks like it holds a key (line {line}), so it stays on this machine; take the key out first.",
                hook.name
            ));
        }
        files.push(file(&path, &carried.bytes, carried.executable));
    }
    let found = clean_found(&format!(
        "{} · {} in {}",
        hook.kind.display_name(),
        hook.event,
        hook.config
    ));
    Ok((hook.name.clone(), files, found))
}

fn hook_parts(paths: &Paths, out: &Outside, item_key: &str) -> Result<Parts, String> {
    let hook = out
        .hooks
        .iter()
        .find(|h| h.key == item_key && h.owner == HookOwner::Owner && !h.kept)
        .ok_or(GONE)?;
    let machine = Config::load(&paths.config).map(|c| c.machine);
    let (name, files, found) =
        hook_proposal_parts(machine.as_deref().map_err(String::as_str), hook)?;
    Ok((Kind::Hook, name, files, found))
}

fn subagent_parts(out: &Outside, item_key: &str) -> Result<Parts, String> {
    let def = out
        .defs
        .iter()
        .find(|d| d.kind == DefKind::Agent && d.key == item_key && !d.kept)
        .ok_or(GONE)?;
    if let Some(why) = def.blocked() {
        return Err(format!("{why}, so it can't be brought in."));
    }
    if def.clash.as_ref().is_some_and(|c| c.same) {
        return Err("Mixtape has this subagent already.".to_owned());
    }
    let text = def
        .store_text
        .as_ref()
        .map_err(|e| format!("{e}, so it can't be brought in."))?;
    let files = vec![file(&format!("{}.md", def.name), text.as_bytes(), false)];
    Ok((
        Kind::Subagent,
        def.name.clone(),
        files,
        def.shown_real.clone(),
    ))
}

/// The proposal that brings the item `item_key` into Mixtape.
///
/// # Errors
/// It isn't there any more, can't be brought in, or breaks a proposal rule; in words.
pub fn proposal_for(paths: &Paths, item_key: &str) -> Result<NewProposal, String> {
    let sources = local_sources(paths);
    let (out, _) = look(&sources);
    let (kind, name, files, found) = if item_key.starts_with("skill:") {
        skill_parts(paths, &out, item_key)?
    } else if item_key.starts_with("hook:") {
        hook_parts(paths, &out, item_key)?
    } else if item_key.starts_with("agent:") {
        subagent_parts(&out, item_key)?
    } else {
        return Err(GONE.to_owned());
    };
    let p = NewProposal {
        key: fresh_key(),
        kind,
        name,
        files,
        base: None,
        found,
        project: None,
    };
    let sizes: Vec<usize> = p
        .files
        .iter()
        .map(|f| {
            base64::engine::general_purpose::STANDARD
                .decode(&f.content)
                .map_or(0, |b| b.len())
        })
        .collect();
    proposal::check(&p, &sizes).map_err(|e| format!("It can't go to the hub: {e}."))?;
    Ok(p)
}
