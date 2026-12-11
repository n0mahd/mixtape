//! Claude Code's notes written on this machine go back to the hub (decision "Hub
//! proposals storage and cross-machine memory return").
//!
//! After a run that reached the hub, each note Claude Code keeps beside a registered
//! project checked out here (or in an unregistered stray project folder under
//! `~/.claude/projects/*/memory/`), in a folder that isn't Mixtape's link yet, that
//! Mixtape doesn't hold byte for byte and that the owner didn't leave outside
//! (`memory:<machine>:<shown>` in `[keep]`), is queued in the outbox as a proposal
//! ([`Kind::Note`]) and sent with the others ([`crate::outbox`]). The hub keeps it aside,
//! out of git, until the owner brings it in or declines it; nothing on this machine
//! changes, and this machine never commits anything itself.
//!
//! Each note's key comes from its scope/project, file name and bytes, so a note is proposed
//! once per content: the same text never again, an edited one afresh. The keys already
//! handled are kept in `memory-returned.json` (0600) beside `state.json`, written only when
//! they change, so a run with nothing new writes nothing and sends nothing (decision 0042).

use std::collections::BTreeSet;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use base64::Engine as _;
use mixtape_core::catalog::secret::secret_line;
use mixtape_core::kernel::Slug;
use mixtape_core::proposal::{self, File, Kind, NewProposal, State as ProposalState, Status};
use mixtape_core::release::SourceId;
use mixtape_fs::Sources;
use mixtape_fs::outside::NoteState;
use serde_json::json;
use sha2::{Digest, Sha256};

use crate::config::{Config, Paths, State};
use crate::{checkout, fsx, http, outbox, sources};

/// The file beside `state.json` that holds the keys of the notes already handled.
pub const LEDGER: &str = "memory-returned.json";

/// Maximum byte size accepted when reading `memory-returned.json`.
const MAX_LEDGER_BYTES: u64 = 256 * 1024;

/// Maximum number of 32-char lowercase hex keys kept in `memory-returned.json`.
const MAX_LEDGER_ENTRIES: usize = 2048;

/// Maximum note size read from disk (1 MB).
const MAX_NOTE_BYTES: u64 = 1024 * 1024;

/// What one look at this machine's notes did.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Returned {
    /// Notes queued for the hub, as `<project>/<file>` or `global/<slug>.md`.
    pub queued: Vec<String>,
    /// Notes that stay here, in words; each is said once.
    pub held: Vec<String>,
}

/// A note that could go back: its project (or `None` for stray/unregistered repos imported
/// to Global), file name, target Global slug (for stray notes), bytes and where it is (`~/...`).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Found {
    pub project: Option<Slug>,
    /// Target Global memory slug when `project` is `None`.
    pub slug: Option<Slug>,
    /// Claude Code's folder key under `~/.claude/projects` (e.g. `-home-u-Projects-beta`).
    pub folder_key: String,
    pub file: String,
    pub bytes: Vec<u8>,
    pub shown: String,
}

impl Found {
    /// Short label used in logs and CLI summaries (`<project>/<file>` or `global/<slug>.md`).
    #[must_use]
    pub fn label(&self) -> String {
        match (&self.project, &self.slug) {
            (Some(p), _) => format!("{p}/{}", self.file),
            (None, Some(s)) => format!("global/{s}.md"),
            (None, None) => format!("global/{}", self.file),
        }
    }

    /// Key scope string hashed into [`key`].
    fn key_scope(&self) -> String {
        match &self.project {
            Some(p) => p.as_str().to_owned(),
            None => format!("stray:{}", self.folder_key),
        }
    }

    /// Canonical keep key (`memory:<shown>`).
    #[must_use]
    pub fn keep_key(&self) -> String {
        mixtape_core::catalog::Keep::key(mixtape_core::catalog::KeepKind::Memory, &self.shown)
    }
}

/// A note's key: 32 lowercase hex digits from its scope/project, file name and bytes.
#[must_use]
pub fn key(project: &str, file: &str, bytes: &[u8]) -> String {
    let mut h = Sha256::new();
    for part in [project.as_bytes(), b"\0", file.as_bytes(), b"\0", bytes] {
        h.update(part);
    }
    h.finalize()
        .iter()
        .take(16)
        .fold(String::new(), |mut out, b| {
            let _ = write!(out, "{b:02x}");
            out
        })
}

fn ledger_path(paths: &Paths) -> PathBuf {
    paths.state.with_file_name(LEDGER)
}

fn is_valid_ledger_key(key: &str) -> bool {
    key.len() == 32
        && key
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

fn read_ledger(path: &Path) -> BTreeSet<String> {
    let Ok(bytes) = mixtape_fs::safe_path::read_bounded_regular(path, MAX_LEDGER_BYTES) else {
        return BTreeSet::new();
    };
    let mut out = BTreeSet::new();
    if let Ok(raw) = serde_json::from_slice::<Vec<String>>(&bytes) {
        for k in raw {
            if is_valid_ledger_key(&k) {
                out.insert(k);
                if out.len() >= MAX_LEDGER_ENTRIES {
                    break;
                }
            }
        }
    }
    out
}

fn write_ledger(paths: &Paths, path: &Path, keys: &BTreeSet<String>) -> Result<(), String> {
    let parent = path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .ok_or_else(|| {
            format!(
                "couldn't keep {}: path has no folder",
                crate::display(&paths.home, path)
            )
        })?;
    mixtape_fs::safe_path::check_no_symlinks_along(parent, path, false)
        .map_err(|e| format!("couldn't keep {}: {e}", crate::display(&paths.home, path)))?;
    let capped: Vec<&str> = keys
        .iter()
        .map(String::as_str)
        .filter(|k| is_valid_ledger_key(k))
        .take(MAX_LEDGER_ENTRIES)
        .collect();
    let bytes = serde_json::to_vec(&capped).unwrap_or_default();
    fsx::write_private(path, &bytes)
        .map_err(|e| format!("couldn't keep {}: {e}", crate::display(&paths.home, path)))
}

/// Every note on this machine Mixtape doesn't hold yet (both registered project notes and
/// unregistered stray notes), as Mixtape's local copy of the last update shows it. None
/// before the first update or when `[keep]` can't be read.
#[must_use]
pub fn found(paths: &Paths, config: &Config, state: &State) -> Vec<Found> {
    found_with(paths, config, state, None)
}

/// [`found`], with the checkouts of `state.last_projects` when the pass already found them
/// (so `.git` folders aren't read twice in one run).
#[must_use]
pub fn found_with(
    paths: &Paths,
    config: &Config,
    state: &State,
    known: Option<&[checkout::Checkout]>,
) -> Vec<Found> {
    let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
    if state.last_applied.is_none() || !knowledge.is_dir() {
        return Vec::new();
    }
    let checkouts = match known {
        Some(known) => known.to_vec(),
        None if !state.last_projects.is_empty() => {
            checkout::find(
                &config.project_root_paths(&paths.home),
                &state.last_projects,
            )
            .0
        }
        None => Vec::new(),
    };
    let Ok((placements, _)) = mixtape_fs::library::read_placements(&knowledge) else {
        return Vec::new();
    };
    let sources = Sources {
        home: paths.home.clone(),
        knowledge,
        public_skills: None,
        projects: checkouts
            .into_iter()
            .map(|c| mixtape_fs::Project {
                name: c.project,
                root: c.root,
            })
            .collect(),
    };
    let (project_groups, stray_groups) = mixtape_fs::outside::outside_memory_for_machine(
        &sources,
        &placements.keep,
        Some(&config.machine),
    );
    let mut out = Vec::new();
    for group in project_groups {
        let folder_key = group
            .folder
            .parent()
            .and_then(Path::file_name)
            .and_then(|n| n.to_str())
            .unwrap_or_default()
            .to_owned();
        for note in group
            .notes
            .iter()
            .filter(|n| !n.kept && n.state != NoteState::Same)
        {
            let file_path = group.folder.join(&note.file);
            if !mixtape_fs::safe_path::check_no_symlinks_along(&paths.home, &file_path, false)
                .is_ok_and(|ok| ok)
            {
                continue;
            }
            let Ok(bytes) = mixtape_fs::safe_path::read_bounded_regular(&file_path, MAX_NOTE_BYTES)
            else {
                continue;
            };
            out.push(Found {
                project: Some(group.project.clone()),
                slug: None,
                folder_key: folder_key.clone(),
                file: note.file.clone(),
                bytes,
                shown: format!("{}/{}", group.shown, note.file),
            });
        }
    }
    for stray in stray_groups {
        for note in stray
            .items
            .iter()
            .filter(|n| !n.kept && n.state != NoteState::Same)
        {
            let file_path = stray.folder.join(&note.file);
            if !mixtape_fs::safe_path::check_no_symlinks_along(&paths.home, &file_path, false)
                .is_ok_and(|ok| ok)
            {
                continue;
            }
            let Ok(bytes) = mixtape_fs::safe_path::read_bounded_regular(&file_path, MAX_NOTE_BYTES)
            else {
                continue;
            };
            out.push(Found {
                project: None,
                slug: Some(note.slug.clone()),
                folder_key: stray.key.clone(),
                file: note.file.clone(),
                bytes,
                shown: note.shown.clone(),
            });
        }
    }
    out
}

/// The proposal that returns `note`, or why it stays on this machine.
///
/// # Errors
/// Why it stays, in words.
pub fn proposal_for(note: &Found) -> Result<NewProposal, String> {
    let at = match &note.project {
        Some(project) => format!("Claude Code's note {} on {project}", note.file),
        None => format!("Claude Code's note {}", note.file),
    };
    let Some(stem) = note.file.strip_suffix(".md") else {
        return Err(format!(
            "{at} isn't named like a note (.md), so it stays on this machine"
        ));
    };
    if note.bytes.len() > proposal::MAX_BYTES {
        return Err(format!(
            "{at} is over 1 MB, so it stays on this machine; bring it in by hand"
        ));
    }
    let Ok(text) = std::str::from_utf8(&note.bytes) else {
        return Err(format!("{at} isn't text, so it stays on this machine"));
    };
    if let Some(line) = secret_line(text) {
        return Err(format!(
            "{at} looks like it holds a key (line {line}), so it stays on this machine; \
             take the key out and it goes to the hub"
        ));
    }
    // Long paths are cut to the folder Claude Code keeps notes in.
    let found = if note.shown.chars().count() <= proposal::MAX_FOUND {
        note.shown.clone()
    } else {
        format!("~/.claude/projects/…/memory/{}", note.file)
    };
    let (name, file_path) = match (&note.project, &note.slug) {
        (None, Some(slug)) => (slug.as_str().to_owned(), format!("{slug}.md")),
        (Some(_), _) | (None, None) => (stem.to_owned(), note.file.clone()),
    };
    let p = NewProposal {
        key: key(&note.key_scope(), &note.file, &note.bytes),
        kind: Kind::Note,
        name,
        files: vec![File {
            path: file_path,
            content: base64::engine::general_purpose::STANDARD.encode(&note.bytes),
            executable: false,
        }],
        base: None,
        found,
        project: note.project.clone(),
    };
    proposal::check(&p, &[note.bytes.len()])
        .map_err(|e| format!("{at} can't go to the hub ({e}), so it stays on this machine"))?;
    Ok(p)
}

/// Queues every note not handled before for the hub, in [`Paths::outbox`]; the caller then
/// flushes the outbox. Writes the ledger only when the notes handled changed.
#[must_use]
pub fn queue_new(paths: &Paths, config: &Config, state: &State, now: u64) -> Returned {
    queue_new_with(paths, config, state, now, None)
}

/// [`queue_new`], with the checkouts of `state.last_projects` when the pass already found
/// them ([`crate::pass::Pass::checkouts_for`]).
#[must_use]
pub fn queue_new_with(
    paths: &Paths,
    config: &Config,
    state: &State,
    now: u64,
    known: Option<&[checkout::Checkout]>,
) -> Returned {
    let ledger_file = ledger_path(paths);
    let before = read_ledger(&ledger_file);
    let mut out = Returned::default();
    let mut present = BTreeSet::new();
    for note in found_with(paths, config, state, known) {
        let k = key(&note.key_scope(), &note.file, &note.bytes);
        present.insert(k.clone());
        if before.contains(&k) {
            continue;
        }
        match proposal_for(&note) {
            Ok(p) => {
                if let Err(e) = outbox::queue(&paths.outbox, p, now) {
                    out.held.push(format!(
                        "Claude Code's note {} wasn't queued for the hub: {e}",
                        note.label()
                    ));
                    // Tried again next run.
                    present.remove(&k);
                    continue;
                }
                out.queued.push(note.label());
            }
            Err(why) => out.held.push(why),
        }
    }
    // Keys of notes still here: one handled stays handled; a gone one is forgotten.
    if present != before
        && let Err(e) = write_ledger(paths, &ledger_file, &present)
    {
        out.held.push(e);
    }
    out
}

// ---------------------------------------------------------------- `mxtp memory propose` CLI

const PROPOSE_USAGE: &str = "\
usage:
  mxtp memory propose [--json]                     list local outside memory notes on this machine
  mxtp memory propose <name|key> [--dry-run] [--json]
                                                   stage one local outside memory note as a proposal on the hub
  mxtp memory propose --all [--dry-run] [--json]   stage every importable local outside memory note on the hub";

#[derive(Debug, Default)]
struct ProposeArgs {
    target: Option<String>,
    all: bool,
    dry_run: bool,
    json: bool,
}

#[derive(Debug)]
enum ProposeAction {
    Help,
    Run(ProposeArgs),
}

impl ProposeAction {
    fn parse(raw: &[&str]) -> Result<Self, String> {
        let mut out = ProposeArgs::default();
        for &arg in raw {
            match arg {
                "--all" => out.all = true,
                "--dry-run" => out.dry_run = true,
                "--json" => out.json = true,
                "-h" | "--help" => return Ok(Self::Help),
                flag if flag.starts_with('-') => {
                    return Err(format!("{flag} isn't an option here\n{PROPOSE_USAGE}"));
                }
                pos => {
                    if out.target.is_some() {
                        return Err(format!(
                            "give at most one note name or key\n{PROPOSE_USAGE}"
                        ));
                    }
                    out.target = Some(pos.to_owned());
                }
            }
        }
        if out.all && out.target.is_some() {
            return Err(format!(
                "say either a note name/key or --all, not both\n{PROPOSE_USAGE}"
            ));
        }
        Ok(Self::Run(out))
    }
}

/// Hub review URL for staged memory note proposals.
#[must_use]
pub fn review_url(hub: &str) -> String {
    format!("{}/memory#from-machines", hub.trim_end_matches('/'))
}

fn state_label(state: ProposalState) -> &'static str {
    match state {
        ProposalState::Waiting => "waiting",
        ProposalState::Approved => "approved",
        ProposalState::Declined => "declined",
    }
}

/// Runs `mxtp memory propose [name|key|--all] [--dry-run] [--json]` against the local
/// machine's paired hub (`client.toml`), staging `Kind::Note` proposals and syncing a full
/// `Report` via [`crate::pass::snapshot_report`].
///
/// # Errors
/// If this machine isn't paired, arguments are invalid, the target note is missing or
/// blocked, or the hub rejects/cannot be reached.
pub fn run_cli(paths: &Paths, raw: &[&str]) -> Result<ExitCode, String> {
    if matches!(ProposeAction::parse(raw)?, ProposeAction::Help) {
        println!("{PROPOSE_USAGE}");
        return Ok(ExitCode::SUCCESS);
    }
    let config = Config::load(&paths.config)?;
    let state = State::load(&paths.state)?;
    let mut output = Vec::new();
    let code = run_cli_with(
        paths,
        &config,
        &state,
        raw,
        |proposal| {
            http::send_proposal(&config.hub, &config.token, proposal).map_err(|e| match e {
                http::ProposalError::Refused(why)
                | http::ProposalError::Busy(why)
                | http::ProposalError::Later(why) => why,
            })
        },
        || {
            let now = std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map_or(0, |d| d.as_secs());
            let report = crate::pass::snapshot_report(paths, &config, &state, now);
            http::report(&config.hub, &config.token, &report)
        },
        &mut output,
    )?;
    for line in output {
        println!("{line}");
    }
    Ok(code)
}

/// Testable core of `mxtp memory propose`.
///
/// # Errors
/// If arguments are invalid, the named note is missing or blocked, submission fails, or the
/// local return ledger cannot be written.
#[allow(clippy::too_many_lines)]
pub fn run_cli_with<F, R>(
    paths: &Paths,
    config: &Config,
    state: &State,
    raw: &[&str],
    mut submit: F,
    mut sync_report: R,
    out: &mut Vec<String>,
) -> Result<ExitCode, String>
where
    F: FnMut(&NewProposal) -> Result<Status, String>,
    R: FnMut() -> Result<(), String>,
{
    let args = match ProposeAction::parse(raw)? {
        ProposeAction::Help => {
            out.push(PROPOSE_USAGE.to_owned());
            return Ok(ExitCode::SUCCESS);
        }
        ProposeAction::Run(args) => args,
    };
    let items = found(paths, config, state);
    let ledger_file = ledger_path(paths);
    let mut ledger = read_ledger(&ledger_file);
    let url = review_url(&config.hub);

    if args.target.is_none() && !args.all {
        let mut rendered = Vec::with_capacity(items.len());
        for item in &items {
            let prep = proposal_for(item);
            let (importable, blocked, already_proposed, proposal_key) = match prep {
                Ok(p) => {
                    let sent = ledger.contains(&p.key);
                    (true, None, sent, Some(p.key))
                }
                Err(why) => (false, Some(why), false, None),
            };
            rendered.push(json!({
                "key": item.keep_key(),
                "file": item.file,
                "project": item.project.as_ref().map(Slug::as_str),
                "slug": item.slug.as_ref().map(Slug::as_str),
                "scope": item.project.as_ref().map_or("global", Slug::as_str),
                "shown": item.shown,
                "importable": importable,
                "blocked": blocked,
                "already_proposed": already_proposed,
                "proposal_key": proposal_key,
            }));
        }
        if args.json {
            let payload = json!({
                "hub": config.hub,
                "review_url": url,
                "notes": rendered,
            });
            out.push(serde_json::to_string_pretty(&payload).map_err(|e| e.to_string())?);
            return Ok(ExitCode::SUCCESS);
        }
        if items.is_empty() {
            out.push("No outside memory notes found on this machine.".to_owned());
            return Ok(ExitCode::SUCCESS);
        }
        for (item, row) in items.iter().zip(&rendered) {
            let status = if row["already_proposed"].as_bool() == Some(true) {
                "already proposed".to_owned()
            } else if row["importable"].as_bool() == Some(true) {
                "ready".to_owned()
            } else {
                format!(
                    "blocked: {}",
                    row["blocked"].as_str().unwrap_or("cannot import")
                )
            };
            out.push(format!("{}  [{}]  {}", item.label(), status, item.shown));
        }
        out.push(format!(
            "Run `mxtp memory propose <name>` or `mxtp memory propose --all` to stage proposals for review at {url}"
        ));
        return Ok(ExitCode::SUCCESS);
    }

    let selected: Vec<&Found> = if let Some(target) = args.target.as_deref() {
        let matched: Vec<&Found> = items
            .iter()
            .filter(|n| {
                n.keep_key() == target
                    || n.shown == target
                    || n.label() == target
                    || n.file == target
                    || n.file.strip_suffix(".md") == Some(target)
                    || n.slug.as_ref().is_some_and(|s| s.as_str() == target)
            })
            .collect();
        match matched.len() {
            0 => {
                return Err(format!(
                    "no outside memory note matching {target:?} on this machine; run `mxtp memory propose` to list them"
                ));
            }
            1 => matched,
            _ => {
                return Err(format!(
                    "more than one outside memory note matches {target:?}; pass its full key from `mxtp memory propose`"
                ));
            }
        }
    } else {
        items.iter().collect()
    };

    let mut proposed_json = Vec::new();
    let mut skipped_json = Vec::new();
    let mut ledger_changed = false;

    for item in selected {
        let proposal = match proposal_for(item) {
            Ok(p) => p,
            Err(why) => {
                if args.target.is_some() {
                    return Err(why);
                }
                skipped_json.push(json!({
                    "key": item.keep_key(),
                    "label": item.label(),
                    "reason": why,
                }));
                continue;
            }
        };
        if args.dry_run {
            proposed_json.push(json!({
                "key": item.keep_key(),
                "proposal_key": proposal.key,
                "name": proposal.name,
                "project": item.project.as_ref().map(Slug::as_str),
                "found": proposal.found,
                "state": "dry-run",
            }));
            continue;
        }
        let status = submit(&proposal)?;
        if ledger.insert(proposal.key.clone()) {
            ledger_changed = true;
        }
        proposed_json.push(json!({
            "key": item.keep_key(),
            "proposal_key": proposal.key,
            "name": status.name,
            "project": item.project.as_ref().map(Slug::as_str),
            "found": proposal.found,
            "state": state_label(status.state),
        }));
    }

    if ledger_changed && !args.dry_run {
        write_ledger(paths, &ledger_file, &ledger)?;
    }
    if !args.dry_run && !proposed_json.is_empty() {
        sync_report()?;
    }

    if args.json {
        let payload = json!({
            "hub": config.hub,
            "review_url": url,
            "dry_run": args.dry_run,
            "proposed": proposed_json,
            "skipped": skipped_json,
        });
        out.push(serde_json::to_string_pretty(&payload).map_err(|e| e.to_string())?);
        return Ok(ExitCode::SUCCESS);
    }

    if proposed_json.is_empty() {
        out.push("No importable outside memory notes to propose.".to_owned());
        for s in &skipped_json {
            out.push(format!(
                "  skipped {}: {}",
                s["label"].as_str().unwrap_or(""),
                s["reason"].as_str().unwrap_or("")
            ));
        }
        return Ok(ExitCode::SUCCESS);
    }

    for p in &proposed_json {
        let name = p["name"].as_str().unwrap_or("");
        let state = p["state"].as_str().unwrap_or("");
        if args.dry_run {
            out.push(format!(
                "Would propose memory note {name} ({}).",
                p["found"].as_str().unwrap_or("")
            ));
        } else {
            out.push(format!("Proposed memory note {name} ({state})."));
        }
    }
    for s in &skipped_json {
        out.push(format!(
            "  skipped {}: {}",
            s["label"].as_str().unwrap_or(""),
            s["reason"].as_str().unwrap_or("")
        ));
    }
    if args.dry_run {
        out.push(format!("Dry run — nothing was sent. Review URL: {url}"));
    } else {
        out.push(format!("Review and import on your hub: {url}"));
    }
    Ok(ExitCode::SUCCESS)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_key_follows_the_note_and_its_text() {
        let a = key("shop", "staging.md", b"one");
        assert_eq!(a.len(), 32);
        assert!(
            a.bytes()
                .all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())
        );
        assert_eq!(a, key("shop", "staging.md", b"one"));
        assert_ne!(a, key("shop", "staging.md", b"two"), "edited: a new key");
        assert_ne!(a, key("blog", "staging.md", b"one"));
        assert_ne!(a, key("shop", "other.md", b"one"));
        assert_ne!(
            key("ab", "c.md", b""),
            key("a", "bc.md", b""),
            "parts can't run together"
        );
    }

    fn note(file: &str, text: &str) -> Found {
        Found {
            project: Some(Slug::new("shop").unwrap()),
            slug: None,
            folder_key: "-home-u-Projects-shop".to_owned(),
            file: file.to_owned(),
            bytes: text.as_bytes().to_vec(),
            shown: format!("~/.claude/projects/-home-u-Projects-shop/memory/{file}"),
        }
    }

    #[test]
    fn a_note_goes_as_a_project_note_unless_it_holds_a_key() {
        let p = proposal_for(&note("feedback_testing.md", "Run the slow tests.\n")).unwrap();
        assert_eq!(p.kind, Kind::Note);
        assert_eq!(p.name, "feedback_testing");
        assert_eq!(p.project.as_ref().map(Slug::as_str), Some("shop"));
        assert_eq!(p.files.len(), 1);
        assert_eq!(p.files[0].path, "feedback_testing.md");
        assert!(p.found.starts_with("~/.claude/projects/"));

        let key_note = note(
            "deploy.md",
            "Deploy with\nOPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD\n",
        );
        let why = proposal_for(&key_note).unwrap_err();
        assert!(why.contains("looks like it holds a key (line 2)"), "{why}");
        assert!(!why.contains("sk-proj"), "never repeats the key: {why}");

        assert!(proposal_for(&note("x.MD", "a")).is_err());
        let mut binary = note("bin.md", "");
        binary.bytes = vec![0xff, 0xfe];
        assert!(proposal_for(&binary).unwrap_err().contains("isn't text"));
        let mut big = note("big.md", "");
        big.bytes = vec![b'a'; proposal::MAX_BYTES + 1];
        assert!(proposal_for(&big).unwrap_err().contains("over 1 MB"));
        let mut long = note("long.md", "a");
        long.shown = format!("~/{}/long.md", "x".repeat(400));
        assert_eq!(
            proposal_for(&long).unwrap().found,
            "~/.claude/projects/…/memory/long.md"
        );
    }

    #[test]
    fn a_stray_note_goes_as_a_global_note_with_deterministic_slug() {
        let stray = Found {
            project: None,
            slug: Some(Slug::new("beta-memory").unwrap()),
            folder_key: "-home-u-Projects-beta".to_owned(),
            file: "MEMORY.md".to_owned(),
            bytes: b"# Beta notes\n".to_vec(),
            shown: "~/.claude/projects/-home-u-Projects-beta/memory/MEMORY.md".to_owned(),
        };
        let p = proposal_for(&stray).unwrap();
        assert_eq!(p.kind, Kind::Note);
        assert_eq!(p.project, None);
        assert_eq!(p.name, "beta-memory");
        assert_eq!(p.files[0].path, "beta-memory.md");
    }
}
