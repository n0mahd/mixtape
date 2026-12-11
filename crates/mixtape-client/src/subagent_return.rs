//! Outside subagents found on a paired machine go back to the hub as staged proposals,
//! mirroring [`crate::hook_return`] and [`crate::memory_return`].
//!
//! After a run that reached the hub, each newly discovered, importable, secret-clean
//! outside subagent on this machine (Claude Code `.md`, Codex `.toml`, `OpenCode` `.md`,
//! Grok Build `.md`) that isn't managed by Mixtape or left outside (`[keep]`) is converted
//! to Mixtape's canonical store format via `mixtape_fs::subagents::outside_text` (through
//! symlink-refusing bounded helpers) and queued in [`crate::outbox`] as a `Kind::Subagent`
//! proposal (`POST /api/proposals`). The hub keeps it out of git until the owner imports or
//! declines it on `/subagents#subagent-proposals` (or `/subagents#outside`).
//!
//! Each subagent's key is a deterministic 32-hex SHA-256 over its identity and canonical
//! store bytes, kept in `subagents-returned.json` (`0600`) beside `state.json`. Already-sent
//! or declined subagents are never re-submitted unless their bytes change, and an idle run
//! writes nothing (decision 0042).

use std::collections::BTreeSet;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use base64::Engine as _;
use mixtape_core::catalog::secret::secret_line;
use mixtape_core::proposal::{self, File, Kind, NewProposal, State as ProposalState, Status};
use mixtape_core::release::SourceId;
use mixtape_fs::subagents::{self, OutsideAgent, State as Standing};
use serde_json::json;
use sha2::{Digest, Sha256};

use crate::config::{Config, Paths, State};
use crate::{fsx, http, outbox, sources};

/// The file beside `state.json` that holds the keys of outside subagents already handled.
pub const LEDGER: &str = "subagents-returned.json";

/// At most this many newly discovered outside subagents are automatically staged in one pass.
pub const MAX_PER_PASS: usize = 10;

/// Maximum byte size accepted when reading `subagents-returned.json`.
const MAX_LEDGER_BYTES: u64 = 256 * 1024;

/// Maximum number of 32-char lowercase hex keys kept in `subagents-returned.json`.
const MAX_LEDGER_ENTRIES: usize = 2048;

/// What one automatic look at this machine's outside subagents did.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Returned {
    /// Subagents queued for the hub, by slug name.
    pub queued: Vec<String>,
    /// Subagents held back with a reason (e.g. secret detected); each is said once per content.
    pub held: Vec<String>,
}

/// Deterministic 32-hex proposal key from outside key, slug name, and canonical store bytes.
#[must_use]
pub fn key(subagent_key: &str, name: &str, store_text: &str) -> String {
    let mut h = Sha256::new();
    h.update(b"mixtape-subagent-proposal-v1\0");
    h.update((subagent_key.len() as u64).to_le_bytes());
    h.update(subagent_key.as_bytes());
    h.update(b"\0");
    h.update((name.len() as u64).to_le_bytes());
    h.update(name.as_bytes());
    h.update(b"\0");
    h.update((store_text.len() as u64).to_le_bytes());
    h.update(store_text.as_bytes());
    h.finalize()
        .iter()
        .take(16)
        .fold(String::new(), |mut out, b| {
            let _ = write!(out, "{b:02x}");
            out
        })
}

/// Deterministic ledger key for a held subagent (e.g. blocked by a secret) so its warning is
/// emitted once per content rather than on every 1-minute pass.
fn held_key(item: &OutsideAgent, raw_bytes: &[u8]) -> String {
    let mut h = Sha256::new();
    h.update(b"mixtape-subagent-held-v1\0");
    h.update((item.key.len() as u64).to_le_bytes());
    h.update(item.key.as_bytes());
    h.update(b"\0");
    h.update((raw_bytes.len() as u64).to_le_bytes());
    h.update(raw_bytes);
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

fn read_ledger(paths: &Paths, path: &Path) -> Result<BTreeSet<String>, String> {
    let bytes = match mixtape_fs::safe_path::read_bounded_regular(path, MAX_LEDGER_BYTES) {
        Ok(b) => b,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(BTreeSet::new()),
        Err(e) => {
            return Err(format!(
                "couldn't read {}: {e}",
                crate::display(&paths.home, path)
            ));
        }
    };
    let mut keys = BTreeSet::new();
    if let Ok(raw) = serde_json::from_slice::<Vec<String>>(&bytes) {
        for k in raw {
            if is_valid_ledger_key(&k) {
                keys.insert(k);
                if keys.len() >= MAX_LEDGER_ENTRIES {
                    break;
                }
            }
        }
    }
    Ok(keys)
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

/// Every non-kept outside subagent on this machine that isn't an exact copy of Mixtape's.
/// Empty before the first update applies (so we know Mixtape's existing subagents and
/// `[keep]` entries first).
#[must_use]
pub fn found(paths: &Paths, config: &Config, state: &State) -> Vec<OutsideAgent> {
    let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
    if state.last_applied.is_none() || !knowledge.is_dir() {
        return Vec::new();
    }
    let keep = mixtape_fs::library::read_placements(&knowledge).map_or_default(|(p, _)| p.keep);
    subagents::outside_for_machine(&paths.home, &knowledge, &keep, Some(&config.machine))
        .into_iter()
        .filter(|o| !o.kept && o.state != Standing::Same)
        .collect()
}

/// Builds the deterministic `Kind::Subagent` proposal for `item`, or returns why it stays
/// on this machine.
///
/// # Errors
/// Why the subagent cannot be proposed (kept, identical to store, blocked, contains a
/// secret, or breaks a proposal rule).
pub fn proposal_for(item: &OutsideAgent) -> Result<NewProposal, String> {
    if item.kept {
        return Err(format!(
            "subagent {} is left outside Mixtape by choice",
            item.name
        ));
    }
    match &item.state {
        Standing::Same => {
            return Err(format!("subagent {} is already in Mixtape", item.name));
        }
        Standing::Blocked(why) => {
            return Err(format!(
                "subagent {} stays on this machine: {why}",
                item.name
            ));
        }
        Standing::New | Standing::Differs => {}
    }
    let store_text = subagents::outside_text(item)?;
    if secret_line(&store_text).is_some() {
        return Err(format!(
            "subagent {} looks like it holds a secret, so it stays on this machine; remove the secret first",
            item.name
        ));
    }
    let k = key(&item.key, &item.name, &store_text);
    let encoded = base64::engine::general_purpose::STANDARD.encode(store_text.as_bytes());
    let file = File {
        path: format!("{}.md", item.name),
        content: encoded,
        executable: false,
    };
    let p = NewProposal {
        key: k,
        kind: Kind::Subagent,
        name: item.name.clone(),
        files: vec![file],
        base: None,
        found: clean_found(&item.shown),
        project: None,
    };
    proposal::check(&p, &[store_text.len()]).map_err(|e| {
        format!(
            "subagent {} can't go to the hub ({e}), so it stays on this machine",
            item.name
        )
    })?;
    Ok(p)
}

/// Queues up to [`MAX_PER_PASS`] newly discovered, importable, secret-clean outside
/// subagents in [`Paths::outbox`]. Already-handled subagents stay silent unless their bytes
/// change, and `subagents-returned.json` is written only when the ledger changes (decision
/// 0042).
#[must_use]
pub fn queue_new(paths: &Paths, config: &Config, state: &State, now: u64) -> Returned {
    let ledger_file = ledger_path(paths);
    let before = match read_ledger(paths, &ledger_file) {
        Ok(keys) => keys,
        Err(e) => {
            return Returned {
                queued: Vec::new(),
                held: vec![e],
            };
        }
    };
    let mut out = Returned::default();
    let mut present = BTreeSet::new();
    let mut skipped_by_cap = false;

    for item in found(paths, config, state) {
        match proposal_for(&item) {
            Ok(p) => {
                let k = p.key.clone();
                if before.contains(&k) {
                    present.insert(k);
                    continue;
                }
                if out.queued.len() >= MAX_PER_PASS {
                    skipped_by_cap = true;
                    continue;
                }
                if let Err(e) = outbox::queue(&paths.outbox, p, now) {
                    out.held.push(format!(
                        "subagent {} wasn't queued for the hub: {e}",
                        item.name
                    ));
                    continue;
                }
                present.insert(k);
                out.queued.push(item.name);
            }
            Err(why) => {
                if item.has_secret {
                    if !mixtape_fs::safe_path::check_no_symlinks_along(
                        &paths.home,
                        &item.path,
                        false,
                    )
                    .is_ok_and(|ok| ok)
                    {
                        continue;
                    }
                    let raw = mixtape_fs::safe_path::read_bounded_regular(
                        &item.path,
                        subagents::MAX_BYTES,
                    )
                    .unwrap_or_default();
                    let hk = held_key(&item, &raw);
                    present.insert(hk.clone());
                    if !before.contains(&hk) {
                        out.held.push(why);
                    }
                }
            }
        }
    }

    if skipped_by_cap {
        for k in &before {
            present.insert(k.clone());
        }
    }

    let present: BTreeSet<String> = present.into_iter().take(MAX_LEDGER_ENTRIES).collect();
    if present != before
        && let Err(e) = write_ledger(paths, &ledger_file, &present)
    {
        out.held.push(e);
    }
    out
}

// ---------------------------------------------------------------- `mxtp subagents propose` CLI

const PROPOSE_USAGE: &str = "\
usage:
  mxtp subagents propose [--json]                  list local outside subagents on this machine
  mxtp subagents propose <key|name> [--dry-run] [--json]
                                                   stage one local outside subagent as a proposal on the hub
  mxtp subagents propose --all [--dry-run] [--json]
                                                   stage every importable local outside subagent on the hub";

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
                            "give at most one subagent key or name\n{PROPOSE_USAGE}"
                        ));
                    }
                    out.target = Some(pos.to_owned());
                }
            }
        }
        if out.all && out.target.is_some() {
            return Err(format!(
                "say either a subagent key/name or --all, not both\n{PROPOSE_USAGE}"
            ));
        }
        Ok(Self::Run(out))
    }
}

/// Hub review URL for staged subagent proposals.
#[must_use]
pub fn review_url(hub: &str) -> String {
    format!("{}/subagents#subagent-proposals", hub.trim_end_matches('/'))
}

fn state_label(state: ProposalState) -> &'static str {
    match state {
        ProposalState::Waiting => "waiting",
        ProposalState::Approved => "approved",
        ProposalState::Declined => "declined",
    }
}

/// Runs `mxtp subagents propose [key|name|--all] [--dry-run] [--json]` against the local
/// machine's paired hub (`client.toml`), staging `Kind::Subagent` proposals and syncing a
/// full `Report` via [`crate::pass::snapshot_report`] so the hub immediately sees updated
/// `subagents_outside` metadata without losing other report fields.
///
/// # Errors
/// If this machine isn't paired, arguments are invalid, the target subagent is missing or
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

/// Testable core of `mxtp subagents propose`.
///
/// # Errors
/// If arguments are invalid, the named subagent is missing or blocked, submission fails, or
/// the local return ledger cannot be written.
#[allow(clippy::too_many_lines)]
pub fn run_cli_with<F, R>(
    paths: &Paths,
    config: &Config,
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
    let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
    let keep = mixtape_fs::library::read_placements(&knowledge).map_or_default(|(p, _)| p.keep);
    let items: Vec<OutsideAgent> =
        subagents::outside_for_machine(&paths.home, &knowledge, &keep, Some(&config.machine))
            .into_iter()
            .filter(|o| !o.kept)
            .collect();
    let ledger_file = ledger_path(paths);
    let mut ledger = read_ledger(paths, &ledger_file)?;
    let url = review_url(&config.hub);

    // Listing mode: no target and no --all.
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
            let state_str = match &item.state {
                Standing::New => "new",
                Standing::Same => "same",
                Standing::Differs => "differs",
                Standing::Blocked(_) => "blocked",
            };
            rendered.push(json!({
                "key": item.key,
                "name": item.name,
                "harness": item.kind.id(),
                "format": item.format.id(),
                "shown": item.shown,
                "description": item.description,
                "state": state_str,
                "has_secret": item.has_secret,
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
                "subagents": rendered,
            });
            out.push(serde_json::to_string_pretty(&payload).map_err(|e| e.to_string())?);
            return Ok(ExitCode::SUCCESS);
        }
        if items.is_empty() {
            out.push("No outside subagents found on this machine.".to_owned());
            return Ok(ExitCode::SUCCESS);
        }
        for (item, row) in items.iter().zip(&rendered) {
            let status = if row["already_proposed"].as_bool() == Some(true) {
                "already proposed".to_owned()
            } else if row["importable"].as_bool() == Some(true) {
                if item.state == Standing::Differs {
                    "differs".to_owned()
                } else {
                    "ready".to_owned()
                }
            } else if item.state == Standing::Same {
                "same".to_owned()
            } else {
                format!(
                    "blocked: {}",
                    row["blocked"].as_str().unwrap_or("cannot import")
                )
            };
            out.push(format!(
                "{}  {}  {}  [{}]  {}",
                item.key,
                item.name,
                item.kind.display_name(),
                status,
                item.shown
            ));
        }
        out.push(format!(
            "Run `mxtp subagents propose <name>` or `mxtp subagents propose --all` to stage proposals for review at {url}"
        ));
        return Ok(ExitCode::SUCCESS);
    }

    // Select target subagent(s).
    let selected: Vec<&OutsideAgent> = if let Some(target) = args.target.as_deref() {
        let exact: Vec<&OutsideAgent> = items
            .iter()
            .filter(|o| o.key == target || o.shown == target)
            .collect();
        if exact.is_empty() {
            let by_name: Vec<&OutsideAgent> = items.iter().filter(|o| o.name == target).collect();
            match by_name.len() {
                0 => {
                    return Err(format!(
                        "no outside subagent matching {target:?} on this machine; run `mxtp subagents propose` to list them"
                    ));
                }
                1 => by_name,
                _ => {
                    return Err(format!(
                        "more than one outside subagent is named {target:?}; pass its full key from `mxtp subagents propose`"
                    ));
                }
            }
        } else {
            exact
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
                    "key": item.key,
                    "name": item.name,
                    "reason": why,
                }));
                continue;
            }
        };
        if args.dry_run {
            proposed_json.push(json!({
                "key": item.key,
                "proposal_key": proposal.key,
                "name": proposal.name,
                "harness": item.kind.id(),
                "format": item.format.id(),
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
            "key": item.key,
            "proposal_key": proposal.key,
            "name": status.name,
            "harness": item.kind.id(),
            "format": item.format.id(),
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
        out.push("No importable outside subagents to propose.".to_owned());
        for s in &skipped_json {
            out.push(format!(
                "  skipped {}: {}",
                s["name"].as_str().unwrap_or(""),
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
                "Would propose subagent {name} ({}).",
                p["found"].as_str().unwrap_or("")
            ));
        } else {
            out.push(format!("Proposed subagent {name} ({state})."));
        }
    }
    for s in &skipped_json {
        out.push(format!(
            "  skipped {}: {}",
            s["name"].as_str().unwrap_or(""),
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

    fn test_config() -> Config {
        Config {
            hub: "https://hub.example".to_owned(),
            client_id: "c1".to_owned(),
            machine: "laptop".to_owned(),
            token: "0".repeat(64),
            adopt: Vec::new(),
            project_roots: Vec::new(),
            memory_store: None,
            cookies: crate::config::CookiesConfig::default(),
            artifacts: crate::config::ArtifactsConfig::default(),
            board_remote_actions: false,
        }
    }

    #[test]
    fn queue_new_stages_codex_and_claude_subagents_once_and_holds_secrets() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let paths = Paths::new(home);
        let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
        std::fs::create_dir_all(&knowledge).unwrap();
        std::fs::create_dir_all(home.join(".codex/agents")).unwrap();
        std::fs::create_dir_all(home.join(".claude/agents")).unwrap();

        std::fs::write(
            home.join(".codex/agents/codex-rev.toml"),
            "name = \"codex-rev\"\ndescription = \"Reviews Rust\"\ndeveloper_instructions = \"Be thorough.\"\n",
        )
        .unwrap();
        std::fs::write(
            home.join(".claude/agents/planner.md"),
            "---\nname: planner\ndescription: Plans work\n---\nPlan first.\n",
        )
        .unwrap();
        let fake = format!("{}{}", "sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h");
        std::fs::write(
            home.join(".claude/agents/leaky.md"),
            format!("---\nname: leaky\ndescription: API\n---\nUse {fake}\n"),
        )
        .unwrap();

        let cfg = test_config();
        let state = State {
            last_applied: Some(1),
            ..State::default()
        };

        let first = queue_new(&paths, &cfg, &state, 100);
        assert_eq!(first.queued.len(), 2, "{first:?}");
        assert!(first.queued.contains(&"codex-rev".to_owned()));
        assert!(first.queued.contains(&"planner".to_owned()));
        assert_eq!(first.held.len(), 1);
        assert!(!first.held[0].contains(&fake));

        // Second idle pass queues nothing and emits no duplicate warning.
        let second = queue_new(&paths, &cfg, &state, 101);
        assert_eq!(second.queued, Vec::<String>::new());
        assert_eq!(second.held, Vec::<String>::new());

        // Ledger file is 0600.
        let mode = std::os::unix::fs::PermissionsExt::mode(
            &std::fs::metadata(ledger_path(&paths))
                .unwrap()
                .permissions(),
        );
        assert_eq!(mode & 0o777, 0o600);
    }

    #[test]
    fn propose_cli_supports_list_dry_run_submit_and_help_when_unpaired() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let paths = Paths::new(home);
        assert_eq!(run_cli(&paths, &["--help"]).unwrap(), ExitCode::SUCCESS);

        let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
        std::fs::create_dir_all(&knowledge).unwrap();
        std::fs::create_dir_all(home.join(".codex/agents")).unwrap();
        std::fs::write(
            home.join(".codex/agents/rust-audit.toml"),
            "name = \"rust-audit\"\ndescription = \"Audits unsafe\"\ndeveloper_instructions = \"Audit.\"\n",
        )
        .unwrap();

        let cfg = test_config();
        let mut out = Vec::new();
        let mut reports_synced = 0usize;
        assert_eq!(
            run_cli_with(
                &paths,
                &cfg,
                &["--json"],
                |_| panic!("list must not submit"),
                || {
                    reports_synced += 1;
                    Ok(())
                },
                &mut out,
            )
            .unwrap(),
            ExitCode::SUCCESS
        );
        assert_eq!(reports_synced, 0);
        let listed: serde_json::Value = serde_json::from_str(&out.join("\n")).unwrap();
        assert_eq!(listed["subagents"][0]["name"], "rust-audit");
        assert_eq!(listed["subagents"][0]["format"], "codex");

        // Dry run does not submit or sync report.
        out.clear();
        assert_eq!(
            run_cli_with(
                &paths,
                &cfg,
                &["rust-audit", "--dry-run", "--json"],
                |_| panic!("dry run must not submit"),
                || panic!("dry run must not sync report"),
                &mut out,
            )
            .unwrap(),
            ExitCode::SUCCESS
        );
        let dry: serde_json::Value = serde_json::from_str(&out.join("\n")).unwrap();
        assert_eq!(dry["dry_run"], true);
        assert_eq!(dry["proposed"][0]["name"], "rust-audit");

        // Live propose submits proposal AND triggers snapshot_report sync.
        out.clear();
        let mut submitted = Vec::new();
        assert_eq!(
            run_cli_with(
                &paths,
                &cfg,
                &["rust-audit", "--json"],
                |p| {
                    submitted.push(p.clone());
                    Ok(Status {
                        key: p.key.clone(),
                        kind: p.kind,
                        name: p.name.clone(),
                        state: ProposalState::Waiting,
                        at: 1,
                        note: String::new(),
                    })
                },
                || {
                    reports_synced += 1;
                    Ok(())
                },
                &mut out,
            )
            .unwrap(),
            ExitCode::SUCCESS
        );
        assert_eq!(submitted.len(), 1);
        assert_eq!(submitted[0].kind, Kind::Subagent);
        assert_eq!(submitted[0].files[0].path, "rust-audit.md");
        assert_eq!(reports_synced, 1);
    }

    #[test]
    fn ledger_refuses_symlinks_on_read_and_write() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let ledger_file = ledger_path(&paths);
        std::fs::create_dir_all(ledger_file.parent().unwrap()).unwrap();
        let target = tmp.path().join("victim.txt");
        std::fs::write(&target, b"untouched").unwrap();
        std::os::unix::fs::symlink(&target, &ledger_file).unwrap();
        assert!(
            read_ledger(&paths, &ledger_file)
                .unwrap_err()
                .contains("symlink")
        );
        let mut keys = BTreeSet::new();
        keys.insert("0123456789abcdef0123456789abcdef".to_owned());
        assert!(
            write_ledger(&paths, &ledger_file, &keys)
                .unwrap_err()
                .contains("symlink")
        );
        assert_eq!(std::fs::read(&target).unwrap(), b"untouched");
    }

    #[test]
    fn found_ignores_unqualified_hub_local_keep_and_honors_machine_qualified_keep() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let paths = Paths::new(home);
        let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
        std::fs::create_dir_all(knowledge.join("mixtape")).unwrap();
        std::fs::write(
            knowledge.join("mixtape/placements.toml"),
            "[keep]\nitems = [\n  \"subagent:~/.claude/agents/hub-kept.md\",\n  \"subagent:laptop:~/.claude/agents/laptop-kept.md\",\n]\n",
        )
        .unwrap();
        std::fs::create_dir_all(home.join(".claude/agents")).unwrap();
        std::fs::write(
            home.join(".claude/agents/hub-kept.md"),
            "---\nname: hub-kept\ndescription: Kept on hub only\n---\nBody.\n",
        )
        .unwrap();
        std::fs::write(
            home.join(".claude/agents/laptop-kept.md"),
            "---\nname: laptop-kept\ndescription: Kept on laptop\n---\nBody.\n",
        )
        .unwrap();

        let state = State {
            last_applied: Some(1),
            ..State::default()
        };

        let laptop_cfg = test_config();
        let laptop_names: Vec<String> = found(&paths, &laptop_cfg, &state)
            .into_iter()
            .map(|o| o.name)
            .collect();
        assert_eq!(
            laptop_names,
            vec!["hub-kept".to_owned()],
            "hub-local keep must not hide remote subagent, while laptop keep must hide laptop-kept"
        );

        let mut ws_cfg = test_config();
        ws_cfg.machine = "workstation".to_owned();
        let ws_names: Vec<String> = found(&paths, &ws_cfg, &state)
            .into_iter()
            .map(|o| o.name)
            .collect();
        assert_eq!(
            ws_names,
            vec!["hub-kept".to_owned(), "laptop-kept".to_owned()],
            "laptop keep must not hide workstation subagent"
        );
    }

    #[test]
    fn queue_new_refuses_symlinked_ancestor_directories() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let paths = Paths::new(home);
        let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
        std::fs::create_dir_all(&knowledge).unwrap();

        // Symlinked `.claude` ancestor pointing to an outside folder with clean + secret subagents.
        let outside = home.join("external-claude");
        std::fs::create_dir_all(outside.join("agents")).unwrap();
        std::fs::write(
            outside.join("agents/clean.md"),
            "---\nname: clean\ndescription: Clean\n---\nBody.\n",
        )
        .unwrap();
        let fake = format!("{}{}", "sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h");
        std::fs::write(
            outside.join("agents/leaky.md"),
            format!("---\nname: leaky\ndescription: API\n---\nUse {fake}\n"),
        )
        .unwrap();
        std::os::unix::fs::symlink(&outside, home.join(".claude")).unwrap();

        let cfg = test_config();
        let state = State {
            last_applied: Some(1),
            ..State::default()
        };
        let returned = queue_new(&paths, &cfg, &state, 200);
        assert!(returned.queued.is_empty(), "{returned:?}");
        assert!(returned.held.is_empty(), "{returned:?}");
    }
}
