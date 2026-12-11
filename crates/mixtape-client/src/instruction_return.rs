//! Outside home instruction files (`~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`,
//! `~/.gemini/GEMINI.md`, etc.) found on a paired machine go back to the hub as staged
//! `Kind::Instruction` proposals, mirroring [`crate::subagent_return`] and
//! [`crate::memory_return`].
//!
//! After a run that reached the hub, each newly discovered, secret-clean outside home
//! instruction file whose text isn't already contained in Global `AGENTS.md` and that the
//! owner didn't leave outside (`instruction:<machine>:<shown>` in `[keep]`) is read via
//! symlink-refusing bounded helpers and queued in [`crate::outbox`] as a
//! `Kind::Instruction` proposal (`POST /api/proposals`). The hub keeps it out of git until
//! the owner merges or declines it on `/instructions#instruction-proposals`.
//!
//! Each instruction's key is a deterministic 32-hex SHA-256 over its identity and own text,
//! kept in `instructions-returned.json` (`0600`) beside `state.json`. Already-sent or
//! declined instructions stay silent unless their bytes change, and an idle run writes
//! nothing (decision 0042).

use std::collections::BTreeSet;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use base64::Engine as _;
use mixtape_core::catalog::secret::secret_line;
use mixtape_core::proposal::{self, File, Kind, NewProposal, State as ProposalState, Status};
use mixtape_core::release::SourceId;
use mixtape_fs::outside_instructions::{self, OutsideInstruction};
use serde_json::json;
use sha2::{Digest, Sha256};

use crate::config::{Config, Paths, State};
use crate::{fsx, http, outbox, sources};

/// The file beside `state.json` that holds the keys of outside instructions already handled.
pub const LEDGER: &str = "instructions-returned.json";

/// At most this many newly discovered outside instructions are automatically staged per pass.
pub const MAX_PER_PASS: usize = 10;

/// Maximum byte size accepted when reading `instructions-returned.json`.
const MAX_LEDGER_BYTES: u64 = 256 * 1024;

/// Maximum number of 32-char lowercase hex keys kept in `instructions-returned.json`.
const MAX_LEDGER_ENTRIES: usize = 2048;

/// What one automatic look at this machine's outside instructions did.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Returned {
    /// Instructions queued for the hub, by harness id (`codex`, `claude-code`, ...).
    pub queued: Vec<String>,
    /// Instructions held back with a reason (e.g. secret detected); each is said once per content.
    pub held: Vec<String>,
}

/// Deterministic 32-hex proposal key from outside key, harness id, and own text.
#[must_use]
pub fn key(instruction_key: &str, harness_id: &str, own_text: &str) -> String {
    let mut h = Sha256::new();
    h.update(b"mixtape-instruction-proposal-v1\0");
    h.update((instruction_key.len() as u64).to_le_bytes());
    h.update(instruction_key.as_bytes());
    h.update(b"\0");
    h.update((harness_id.len() as u64).to_le_bytes());
    h.update(harness_id.as_bytes());
    h.update(b"\0");
    h.update((own_text.len() as u64).to_le_bytes());
    h.update(own_text.as_bytes());
    h.finalize()
        .iter()
        .take(16)
        .fold(String::new(), |mut out, b| {
            let _ = write!(out, "{b:02x}");
            out
        })
}

fn held_key(item: &OutsideInstruction, raw_bytes: &[u8]) -> String {
    let mut h = Sha256::new();
    h.update(b"mixtape-instruction-held-v1\0");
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

/// Every non-kept outside home instruction file on this machine whose text isn't already
/// contained in Global `AGENTS.md`. Empty before the first update applies.
#[must_use]
pub fn found(paths: &Paths, config: &Config, state: &State) -> Vec<OutsideInstruction> {
    let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
    if state.last_applied.is_none() || !knowledge.is_dir() {
        return Vec::new();
    }
    let keep = mixtape_fs::library::read_placements(&knowledge).map_or_default(|(p, _)| p.keep);
    outside_instructions::scan_for_machine(&paths.home, &knowledge, &keep, Some(&config.machine))
        .into_iter()
        .filter(|o| !o.kept && !o.already_in_global)
        .collect()
}

/// Builds the deterministic `Kind::Instruction` proposal for `item`, or returns why it
/// stays on this machine.
///
/// # Errors
/// Why the instruction file cannot be proposed (kept, already in Global, blocked, contains
/// a secret, or breaks a proposal rule).
pub fn proposal_for(item: &OutsideInstruction, knowledge: &Path) -> Result<NewProposal, String> {
    if item.kept {
        return Err(format!("{} is left outside Mixtape by choice", item.shown));
    }
    if item.already_in_global {
        return Err(format!("{} is already in Global AGENTS.md", item.shown));
    }
    if let Some(why) = &item.blocked {
        return Err(format!("{} stays on this machine: {why}", item.shown));
    }
    let own = outside_instructions::read_own_text(item, knowledge)?;
    if secret_line(&own).is_some() {
        return Err(format!(
            "{} looks like it holds a secret, so it stays on this machine; remove the secret first",
            item.shown
        ));
    }
    let harness_id = item.kind.id();
    let k = key(&item.key, harness_id, &own);
    let encoded = base64::engine::general_purpose::STANDARD.encode(own.as_bytes());
    let file = File {
        path: item.file_name.clone(),
        content: encoded,
        executable: false,
    };
    let p = NewProposal {
        key: k,
        kind: Kind::Instruction,
        name: harness_id.to_owned(),
        files: vec![file],
        base: None,
        found: clean_found(&item.shown),
        project: None,
    };
    proposal::check(&p, &[own.len()]).map_err(|e| {
        format!(
            "{} can't go to the hub ({e}), so it stays on this machine",
            item.shown
        )
    })?;
    Ok(p)
}

/// Queues up to [`MAX_PER_PASS`] newly discovered, secret-clean outside home instruction
/// files in [`Paths::outbox`]. Already-handled files stay silent unless their bytes change,
/// and `instructions-returned.json` is written only when the ledger changes (decision 0042).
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
    let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
    let mut out = Returned::default();
    let mut present = BTreeSet::new();
    let mut skipped_by_cap = false;

    for item in found(paths, config, state) {
        match proposal_for(&item, &knowledge) {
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
                    out.held
                        .push(format!("{} wasn't queued for the hub: {e}", item.shown));
                    continue;
                }
                present.insert(k);
                out.queued.push(item.kind.id().to_owned());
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
                        outside_instructions::MAX_BYTES,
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

// ---------------------------------------------------------------- `mxtp instructions propose` CLI

const PROPOSE_USAGE: &str = "\
usage:
  mxtp instructions propose [--json]               list local outside instruction files on this machine
  mxtp instructions propose <agent|key> [--dry-run] [--json]
                                                   stage one local outside instruction file for Global merge on the hub
  mxtp instructions propose --all [--dry-run] [--json]
                                                   stage every importable local outside instruction file on the hub";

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
                            "give at most one agent or instruction key\n{PROPOSE_USAGE}"
                        ));
                    }
                    out.target = Some(pos.to_owned());
                }
            }
        }
        if out.all && out.target.is_some() {
            return Err(format!(
                "say either an agent/key or --all, not both\n{PROPOSE_USAGE}"
            ));
        }
        Ok(Self::Run(out))
    }
}

/// Hub review URL for staged instruction proposals.
#[must_use]
pub fn review_url(hub: &str) -> String {
    format!(
        "{}/instructions#instruction-proposals",
        hub.trim_end_matches('/')
    )
}

fn state_label(state: ProposalState) -> &'static str {
    match state {
        ProposalState::Waiting => "waiting",
        ProposalState::Approved => "approved",
        ProposalState::Declined => "declined",
    }
}

/// Runs `mxtp instructions propose [agent|key|--all] [--dry-run] [--json]` against the
/// local machine's paired hub (`client.toml`), staging `Kind::Instruction` proposals and
/// syncing a full `Report` via [`crate::pass::snapshot_report`].
///
/// # Errors
/// If this machine isn't paired, arguments are invalid, the target instruction file is
/// missing or blocked, or the hub rejects/cannot be reached.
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

/// Testable core of `mxtp instructions propose`.
///
/// # Errors
/// If arguments are invalid, the named instruction file is missing or blocked, submission
/// fails, or the local return ledger cannot be written.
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
    let items: Vec<OutsideInstruction> = outside_instructions::scan_for_machine(
        &paths.home,
        &knowledge,
        &keep,
        Some(&config.machine),
    )
    .into_iter()
    .filter(|o| !o.kept)
    .collect();
    let ledger_file = ledger_path(paths);
    let mut ledger = read_ledger(paths, &ledger_file)?;
    let url = review_url(&config.hub);

    if args.target.is_none() && !args.all {
        let mut rendered = Vec::with_capacity(items.len());
        for item in &items {
            let prep = proposal_for(item, &knowledge);
            let (importable, blocked, already_proposed, proposal_key) = match prep {
                Ok(p) => {
                    let sent = ledger.contains(&p.key);
                    (true, None, sent, Some(p.key))
                }
                Err(why) => (false, Some(why), false, None),
            };
            let state_str = if item.has_secret || item.blocked.is_some() {
                "blocked"
            } else if item.already_in_global {
                "same"
            } else {
                "new"
            };
            rendered.push(json!({
                "key": item.key,
                "agent": item.kind.id(),
                "shown": item.shown,
                "imports_global": item.imports_global,
                "lines": item.lines,
                "bytes": item.bytes,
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
                "instructions": rendered,
            });
            out.push(serde_json::to_string_pretty(&payload).map_err(|e| e.to_string())?);
            return Ok(ExitCode::SUCCESS);
        }
        if items.is_empty() {
            out.push("No outside instruction files found on this machine.".to_owned());
            return Ok(ExitCode::SUCCESS);
        }
        for (item, row) in items.iter().zip(&rendered) {
            let status = if row["already_proposed"].as_bool() == Some(true) {
                "already proposed".to_owned()
            } else if row["importable"].as_bool() == Some(true) {
                "ready".to_owned()
            } else if item.already_in_global {
                "already in global".to_owned()
            } else {
                format!(
                    "blocked: {}",
                    row["blocked"].as_str().unwrap_or("cannot import")
                )
            };
            out.push(format!(
                "{}  {}  [{}]  {}",
                item.kind.id(),
                item.kind.display_name(),
                status,
                item.shown
            ));
        }
        out.push(format!(
            "Run `mxtp instructions propose <agent>` or `mxtp instructions propose --all` to stage proposals for review at {url}"
        ));
        return Ok(ExitCode::SUCCESS);
    }

    let selected: Vec<&OutsideInstruction> = if let Some(target) = args.target.as_deref() {
        let matched: Vec<&OutsideInstruction> = items
            .iter()
            .filter(|o| {
                o.kind.id().eq_ignore_ascii_case(target)
                    || o.key == target
                    || o.shown == target
                    || o.file_name.eq_ignore_ascii_case(target)
            })
            .collect();
        match matched.len() {
            0 => {
                return Err(format!(
                    "no outside instruction file matching {target:?} on this machine; run `mxtp instructions propose` to list them"
                ));
            }
            1 => matched,
            _ => {
                return Err(format!(
                    "more than one outside instruction file matches {target:?}; pass the agent id or full key from `mxtp instructions propose`"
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
        let proposal = match proposal_for(item, &knowledge) {
            Ok(p) => p,
            Err(why) => {
                if args.target.is_some() {
                    return Err(why);
                }
                skipped_json.push(json!({
                    "key": item.key,
                    "agent": item.kind.id(),
                    "shown": item.shown,
                    "reason": why,
                }));
                continue;
            }
        };
        if args.dry_run {
            proposed_json.push(json!({
                "key": item.key,
                "proposal_key": proposal.key,
                "agent": item.kind.id(),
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
            "agent": item.kind.id(),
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
        out.push("No importable outside instruction files to propose.".to_owned());
        for s in &skipped_json {
            out.push(format!(
                "  skipped {}: {}",
                s["shown"].as_str().unwrap_or(""),
                s["reason"].as_str().unwrap_or("")
            ));
        }
        return Ok(ExitCode::SUCCESS);
    }

    for p in &proposed_json {
        let agent = p["agent"].as_str().unwrap_or("");
        let state = p["state"].as_str().unwrap_or("");
        if args.dry_run {
            out.push(format!(
                "Would propose instruction {agent} ({}).",
                p["found"].as_str().unwrap_or("")
            ));
        } else {
            out.push(format!("Proposed instruction {agent} ({state})."));
        }
    }
    for s in &skipped_json {
        out.push(format!(
            "  skipped {}: {}",
            s["shown"].as_str().unwrap_or(""),
            s["reason"].as_str().unwrap_or("")
        ));
    }
    if args.dry_run {
        out.push(format!("Dry run — nothing was sent. Review URL: {url}"));
    } else {
        out.push(format!("Review and merge on your hub: {url}"));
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
    fn propose_cli_supports_list_dry_run_and_sync_report_without_secret_leaks() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let paths = Paths::new(&home);
        let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
        std::fs::create_dir_all(&knowledge).unwrap();
        std::fs::write(knowledge.join("AGENTS.md"), "# Global\n").unwrap();

        std::fs::create_dir_all(home.join(".codex")).unwrap();
        std::fs::write(home.join(".codex/AGENTS.md"), "# Codex\n\nUse rg.\n").unwrap();

        std::fs::create_dir_all(home.join(".gemini/tmp")).unwrap();
        let fake_key = ["sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h"].join("");
        std::fs::write(
            home.join(".gemini/GEMINI.md"),
            format!("OPENAI_API_KEY={fake_key}\n"),
        )
        .unwrap();

        let cfg = test_config();

        // Dry run stages nothing and calls neither submit nor sync_report.
        let mut out = Vec::new();
        let mut submitted = 0usize;
        let mut synced = 0usize;
        let code = run_cli_with(
            &paths,
            &cfg,
            &["--all", "--dry-run", "--json"],
            |_| {
                submitted += 1;
                unreachable!()
            },
            || {
                synced += 1;
                Ok(())
            },
            &mut out,
        )
        .unwrap();
        assert_eq!(code, ExitCode::SUCCESS);
        assert_eq!(submitted, 0);
        assert_eq!(synced, 0);
        let parsed: serde_json::Value = serde_json::from_str(&out[0]).unwrap();
        assert_eq!(parsed["dry_run"], true);
        assert_eq!(parsed["proposed"].as_array().unwrap().len(), 1);
        assert_eq!(parsed["proposed"][0]["agent"], "codex");
        assert_eq!(parsed["skipped"].as_array().unwrap().len(), 1);
        assert!(!out[0].contains(&fake_key));

        // Real run submits codex and calls sync_report once.
        let mut out = Vec::new();
        let code = run_cli_with(
            &paths,
            &cfg,
            &["codex", "--json"],
            |p| {
                submitted += 1;
                assert_eq!(p.kind, Kind::Instruction);
                assert_eq!(p.name, "codex");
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
                synced += 1;
                Ok(())
            },
            &mut out,
        )
        .unwrap();
        assert_eq!(code, ExitCode::SUCCESS);
        assert_eq!(submitted, 1);
        assert_eq!(synced, 1);
    }
}
