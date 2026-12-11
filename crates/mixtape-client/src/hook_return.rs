//! Outside hooks found on a paired machine go back to the hub as staged proposals,
//! mirroring [`crate::memory_return`].
//!
//! After a run that reached the hub, each newly discovered, importable, secret-clean
//! outside hook on this machine that isn't managed by Mixtape or left outside (`[keep]`)
//! is packaged via [`crate::bring::hook_proposal_parts`] (carrying its local script via
//! `hook_carry`) and queued in [`crate::outbox`] as a non-executable `Kind::Hook` proposal
//! (`POST /api/proposals`). The hub keeps it out of git until the owner approves or rejects
//! it with their passkey on `/hooks#hook-proposals`.
//!
//! Each hook's key is a deterministic 32-hex SHA-256 over its identity and packaged file
//! bytes, kept in `hooks-returned.json` (`0600`) beside `state.json`. Already-sent or
//! declined hooks are never re-submitted unless their command or carried script changes,
//! and an idle run writes nothing (decision 0042).

use std::collections::BTreeSet;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use base64::Engine as _;
use mixtape_core::distribution::{command_holds_secret, redact_hook_command};
use mixtape_core::proposal::{self, File, Kind, NewProposal, State as ProposalState, Status};
use mixtape_core::release::SourceId;
use mixtape_fs::outside::{HookOwner, OutsideHook};
use serde_json::json;
use sha2::{Digest, Sha256};

use crate::config::{Config, Paths, State};
use crate::{bring, fsx, http, outbox, sources};

/// The file beside `state.json` that holds the keys of outside hooks already handled.
pub const LEDGER: &str = "hooks-returned.json";

/// At most this many newly discovered outside hooks are automatically staged in one pass.
pub const MAX_PER_PASS: usize = 10;

/// Maximum byte size accepted when reading `hooks-returned.json`.
const MAX_LEDGER_BYTES: u64 = 256 * 1024;

/// Maximum number of 32-char lowercase hex keys kept in `hooks-returned.json`.
const MAX_LEDGER_ENTRIES: usize = 2048;

/// What one automatic look at this machine's outside hooks did.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Returned {
    /// Hooks queued for the hub, by suggested slug name.
    pub queued: Vec<String>,
    /// Hooks held back with a reason (e.g. secret detected); each is said once per content.
    pub held: Vec<String>,
}

/// A hook proposal's deterministic key: 32 lowercase hex digits from its outside key,
/// suggested name, and exact packaged files (path, execute bit, base64 content).
#[must_use]
pub fn key(hook_key: &str, name: &str, files: &[File]) -> String {
    let mut h = Sha256::new();
    h.update(b"mixtape-hook-proposal-v1\0");
    h.update((hook_key.len() as u64).to_le_bytes());
    h.update(hook_key.as_bytes());
    h.update(b"\0");
    h.update((name.len() as u64).to_le_bytes());
    h.update(name.as_bytes());
    for f in files {
        h.update(b"\0");
        h.update((f.path.len() as u64).to_le_bytes());
        h.update(f.path.as_bytes());
        h.update([u8::from(f.executable)]);
        h.update((f.content.len() as u64).to_le_bytes());
        h.update(f.content.as_bytes());
    }
    h.finalize()
        .iter()
        .take(16)
        .fold(String::new(), |mut out, b| {
            let _ = write!(out, "{b:02x}");
            out
        })
}

/// Deterministic ledger key for a held hook (e.g. blocked by a secret) so its warning is
/// emitted once per content rather than on every 1-minute pass.
fn held_key(hook: &OutsideHook) -> String {
    let mut h = Sha256::new();
    h.update(b"mixtape-hook-held-v1\0");
    h.update((hook.key.len() as u64).to_le_bytes());
    h.update(hook.key.as_bytes());
    h.update(b"\0");
    h.update((hook.command.len() as u64).to_le_bytes());
    h.update(hook.command.as_bytes());
    if let Some(carried) = &hook.carry.file {
        h.update(b"\0");
        h.update(&carried.bytes);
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

/// Every owner-authored outside hook on this machine that isn't left outside (`[keep]`)
/// and isn't already managed by Mixtape. Empty before the first update applies (so we
/// know Mixtape's existing hooks and `[keep]` entries first).
#[must_use]
pub fn found(paths: &Paths, state: &State) -> Vec<OutsideHook> {
    let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
    if state.last_applied.is_none() || !knowledge.is_dir() {
        return Vec::new();
    }
    let sources = bring::local_sources(paths);
    let (out, _) = bring::look(&sources);
    out.hooks
        .into_iter()
        .filter(|h| h.owner == HookOwner::Owner && !h.kept)
        .collect()
}

/// Builds the deterministic `Kind::Hook` proposal for `hook`, or returns why it stays on
/// this machine.
///
/// # Errors
/// Why the hook cannot be proposed (blocked, contains a secret, or breaks a proposal rule).
pub fn proposal_for(machine: &str, hook: &OutsideHook) -> Result<NewProposal, String> {
    proposal_for_with_override(machine, hook, false)
}

/// Like [`proposal_for`], with explicit `allow_tool` opt-in for `HookOwner::Tool` hooks.
///
/// # Errors
/// Why the hook cannot be proposed (hard-blocked, tool-owned without `allow_tool`, contains
/// a secret, or breaks a proposal rule).
pub fn proposal_for_with_override(
    machine: &str,
    hook: &OutsideHook,
    allow_tool: bool,
) -> Result<NewProposal, String> {
    let (name, files, found) =
        bring::hook_proposal_parts_with_override(Ok(machine), hook, allow_tool)?;
    let k = key(&hook.key, &name, &files);
    let sizes: Vec<usize> = files
        .iter()
        .map(|f| {
            base64::engine::general_purpose::STANDARD
                .decode(&f.content)
                .map_or(0, |b| b.len())
        })
        .collect();
    let p = NewProposal {
        key: k,
        kind: Kind::Hook,
        name,
        files,
        base: None,
        found,
        project: None,
    };
    proposal::check(&p, &sizes).map_err(|e| {
        format!(
            "hook {} can't go to the hub ({e}), so it stays on this machine",
            hook.name
        )
    })?;
    Ok(p)
}

/// Whether `hook` looks like it holds a secret (either in its command or in its carried script).
fn holds_secret(hook: &OutsideHook) -> bool {
    command_holds_secret(&hook.command)
        || hook
            .carry
            .machine_only
            .as_deref()
            .is_some_and(|m| m.contains("secret"))
}

/// Queues up to [`MAX_PER_PASS`] newly discovered, importable, secret-clean outside hooks
/// in [`Paths::outbox`]. Already-handled hooks stay silent unless their bytes change, and
/// `hooks-returned.json` is written only when the ledger changes (decision 0042).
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

    for hook in found(paths, state) {
        match proposal_for(&config.machine, &hook) {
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
                        .push(format!("hook {} wasn't queued for the hub: {e}", hook.name));
                    continue;
                }
                present.insert(k);
                out.queued.push(hook.name);
            }
            Err(why) => {
                if holds_secret(&hook) {
                    let hk = held_key(&hook);
                    present.insert(hk.clone());
                    if !before.contains(&hk) {
                        out.held.push(why);
                    }
                }
            }
        }
    }

    // Preserve keys of previously handled hooks if we stopped early due to MAX_PER_PASS
    // so we don't drop still-present hooks that came after the cap.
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

// ---------------------------------------------------------------- `mxtp hooks propose` CLI

const PROPOSE_USAGE: &str = "\
usage:
  mxtp hooks propose [--allow-tool] [--json]       list local outside hooks on this machine
  mxtp hooks propose <key|name> [--allow-tool] [--dry-run] [--json]
                                                   stage one local outside hook as a proposal on the hub
  mxtp hooks propose --all [--allow-tool] [--dry-run] [--json]
                                                   stage every importable local outside hook on the hub";

#[derive(Debug, Default)]
#[allow(clippy::struct_excessive_bools)]
struct ProposeArgs {
    target: Option<String>,
    all: bool,
    allow_tool: bool,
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
                "--allow-tool" => out.allow_tool = true,
                "--dry-run" => out.dry_run = true,
                "--json" => out.json = true,
                "-h" | "--help" => return Ok(Self::Help),
                flag if flag.starts_with('-') => {
                    return Err(format!("{flag} isn't an option here\n{PROPOSE_USAGE}"));
                }
                pos => {
                    if out.target.is_some() {
                        return Err(format!(
                            "give at most one hook key or name\n{PROPOSE_USAGE}"
                        ));
                    }
                    out.target = Some(pos.to_owned());
                }
            }
        }
        if out.all && out.target.is_some() {
            return Err(format!(
                "say either a hook key/name or --all, not both\n{PROPOSE_USAGE}"
            ));
        }
        Ok(Self::Run(out))
    }
}

/// Hub review URL for staged hook proposals.
#[must_use]
pub fn review_url(hub: &str) -> String {
    format!("{}/hooks#hook-proposals", hub.trim_end_matches('/'))
}

fn state_label(state: ProposalState) -> &'static str {
    match state {
        ProposalState::Waiting => "waiting",
        ProposalState::Approved => "approved",
        ProposalState::Declined => "declined",
    }
}

/// Runs `mxtp hooks propose [key|--all] [--dry-run] [--json]` against the local machine's
/// paired hub (`client.toml`).
///
/// # Errors
/// If this machine isn't paired, arguments are invalid, the target hook is missing/blocked,
/// or the hub rejects/cannot be reached.
pub fn run_cli(paths: &Paths, raw: &[&str]) -> Result<ExitCode, String> {
    if matches!(ProposeAction::parse(raw)?, ProposeAction::Help) {
        println!("{PROPOSE_USAGE}");
        return Ok(ExitCode::SUCCESS);
    }
    let config = Config::load(&paths.config)?;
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
        &mut output,
    )?;
    for line in output {
        println!("{line}");
    }
    Ok(code)
}

/// Testable core of `mxtp hooks propose`.
///
/// # Errors
/// If arguments are invalid, the named hook is missing or blocked, submission fails, or the
/// local return ledger cannot be written.
#[allow(clippy::too_many_lines)]
pub fn run_cli_with<F>(
    paths: &Paths,
    config: &Config,
    raw: &[&str],
    mut submit: F,
    out: &mut Vec<String>,
) -> Result<ExitCode, String>
where
    F: FnMut(&NewProposal) -> Result<Status, String>,
{
    let args = match ProposeAction::parse(raw)? {
        ProposeAction::Help => {
            out.push(PROPOSE_USAGE.to_owned());
            return Ok(ExitCode::SUCCESS);
        }
        ProposeAction::Run(args) => args,
    };
    let sources = bring::local_sources(paths);
    let (scanned, _) = bring::look(&sources);
    let hooks: Vec<OutsideHook> = scanned.hooks.into_iter().filter(|h| !h.kept).collect();
    let ledger_file = ledger_path(paths);
    let mut ledger = read_ledger(paths, &ledger_file)?;
    let url = review_url(&config.hub);

    // Listing mode: no target key and no --all.
    if args.target.is_none() && !args.all {
        let mut items = Vec::with_capacity(hooks.len());
        for h in &hooks {
            let masked = redact_hook_command(&h.command);
            let prep = proposal_for_with_override(&config.machine, h, args.allow_tool);
            let (importable, blocked, already_proposed, proposal_key) = match prep {
                Ok(p) => {
                    let sent = ledger.contains(&p.key);
                    (true, None, sent, Some(p.key))
                }
                Err(why) => (false, Some(why), false, None),
            };
            items.push(json!({
                "key": h.key,
                "name": h.name,
                "harness": h.kind.id(),
                "event": h.event,
                "matcher": h.matcher,
                "config": h.config,
                "command": masked,
                "tool_owner": h.tool_owner(),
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
                "hooks": items,
            });
            out.push(serde_json::to_string_pretty(&payload).map_err(|e| e.to_string())?);
            return Ok(ExitCode::SUCCESS);
        }
        if hooks.is_empty() {
            out.push("No outside hooks found on this machine.".to_owned());
            return Ok(ExitCode::SUCCESS);
        }
        for (h, item) in hooks.iter().zip(&items) {
            let status = if item["already_proposed"].as_bool() == Some(true) {
                "already proposed".to_owned()
            } else if item["importable"].as_bool() == Some(true) {
                "ready".to_owned()
            } else {
                format!(
                    "blocked: {}",
                    item["blocked"].as_str().unwrap_or("cannot import")
                )
            };
            out.push(format!(
                "{}  {}  {}  {}  [{}]  {}",
                h.key,
                h.name,
                h.kind.display_name(),
                h.event,
                status,
                item["command"].as_str().unwrap_or("")
            ));
        }
        out.push(format!(
            "Run `mxtp hooks propose <key>` or `mxtp hooks propose --all` to stage proposals for review at {url}"
        ));
        return Ok(ExitCode::SUCCESS);
    }

    // Select target hook(s).
    let selected: Vec<&OutsideHook> = if let Some(target) = args.target.as_deref() {
        let exact: Vec<&OutsideHook> = hooks.iter().filter(|h| h.key == target).collect();
        if exact.is_empty() {
            let by_name: Vec<&OutsideHook> = hooks.iter().filter(|h| h.name == target).collect();
            match by_name.len() {
                0 => {
                    return Err(format!(
                        "no outside hook matching {target:?} on this machine; run `mxtp hooks propose` to list keys"
                    ));
                }
                1 => by_name,
                _ => {
                    return Err(format!(
                        "more than one outside hook is named {target:?}; pass its full key from `mxtp hooks propose`"
                    ));
                }
            }
        } else {
            exact
        }
    } else {
        hooks.iter().collect()
    };

    let mut proposed_json = Vec::new();
    let mut skipped_json = Vec::new();
    let mut ledger_changed = false;

    for hook in selected {
        let proposal = match proposal_for_with_override(&config.machine, hook, args.allow_tool) {
            Ok(p) => p,
            Err(why) => {
                if args.target.is_some() {
                    return Err(why);
                }
                skipped_json.push(json!({
                    "key": hook.key,
                    "name": hook.name,
                    "reason": why,
                }));
                continue;
            }
        };
        let files: Vec<&str> = proposal.files.iter().map(|f| f.path.as_str()).collect();
        if args.dry_run {
            proposed_json.push(json!({
                "key": hook.key,
                "proposal_key": proposal.key,
                "name": proposal.name,
                "files": files,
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
            "key": hook.key,
            "proposal_key": proposal.key,
            "name": status.name,
            "files": files,
            "found": proposal.found,
            "state": state_label(status.state),
        }));
    }

    if ledger_changed && !args.dry_run {
        write_ledger(paths, &ledger_file, &ledger)?;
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
        out.push("No importable outside hooks to propose.".to_owned());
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
                "Would propose hook {name} ({}).",
                p["found"].as_str().unwrap_or("")
            ));
        } else {
            out.push(format!("Proposed hook {name} ({state})."));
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
        out.push(format!("Review and approve with your passkey at: {url}"));
    }
    Ok(ExitCode::SUCCESS)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn deterministic_key_changes_when_files_or_identity_change() {
        let f = |path: &str, text: &str, exec: bool| File {
            path: path.to_owned(),
            content: base64::engine::general_purpose::STANDARD.encode(text),
            executable: exec,
        };
        let a = key(
            "hook:~/.claude/settings.json#111111111111",
            "guard",
            &[f("hook.toml", "a", false), f("run.sh", "echo 1", true)],
        );
        assert_eq!(a.len(), 32);
        assert!(
            a.bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        );
        let same = key(
            "hook:~/.claude/settings.json#111111111111",
            "guard",
            &[f("hook.toml", "a", false), f("run.sh", "echo 1", true)],
        );
        assert_eq!(a, same);
        let edited = key(
            "hook:~/.claude/settings.json#111111111111",
            "guard",
            &[f("hook.toml", "a", false), f("run.sh", "echo 2", true)],
        );
        assert_ne!(a, edited);
    }

    #[test]
    fn propose_args_validates_flags_and_mutual_exclusion() {
        let ProposeAction::Run(list) = ProposeAction::parse(&[]).unwrap() else {
            panic!("expected Run");
        };
        assert!(!list.all && list.target.is_none() && !list.dry_run && !list.json);

        let ProposeAction::Run(one) =
            ProposeAction::parse(&["guard", "--dry-run", "--json"]).unwrap()
        else {
            panic!("expected Run");
        };
        assert_eq!(one.target.as_deref(), Some("guard"));
        assert!(one.dry_run && one.json && !one.all);

        let ProposeAction::Run(all) = ProposeAction::parse(&["--all", "--allow-tool"]).unwrap()
        else {
            panic!("expected Run");
        };
        assert!(all.all && all.allow_tool && all.target.is_none());

        assert!(matches!(
            ProposeAction::parse(&["--help"]).unwrap(),
            ProposeAction::Help
        ));
        assert!(matches!(
            ProposeAction::parse(&["-h"]).unwrap(),
            ProposeAction::Help
        ));

        assert!(ProposeAction::parse(&["guard", "--all"]).is_err());
        assert!(ProposeAction::parse(&["a", "b"]).is_err());
        assert!(ProposeAction::parse(&["--unknown"]).is_err());
    }

    #[test]
    fn ledger_refuses_symlinks_and_bounds_size_and_entries() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let ledger_file = ledger_path(&paths);
        std::fs::create_dir_all(ledger_file.parent().unwrap()).unwrap();

        // Missing file returns empty set.
        assert!(read_ledger(&paths, &ledger_file).unwrap().is_empty());

        // Symlinked ledger file is refused on both read and write, leaving target untouched.
        let target = tmp.path().join("victim.txt");
        std::fs::write(&target, b"untouched").unwrap();
        std::os::unix::fs::symlink(&target, &ledger_file).unwrap();
        let read_err = read_ledger(&paths, &ledger_file).unwrap_err();
        assert!(read_err.contains("symlink"), "{read_err}");
        let mut keys = BTreeSet::new();
        keys.insert("0123456789abcdef0123456789abcdef".to_owned());
        let write_err = write_ledger(&paths, &ledger_file, &keys).unwrap_err();
        assert!(write_err.contains("symlink"), "{write_err}");
        assert_eq!(std::fs::read(&target).unwrap(), b"untouched");
        std::fs::remove_file(&ledger_file).unwrap();

        // Oversized ledger file (> MAX_LEDGER_BYTES) is refused on read.
        let oversized = vec![b' '; usize::try_from(MAX_LEDGER_BYTES + 1).unwrap()];
        std::fs::write(&ledger_file, oversized).unwrap();
        assert!(read_ledger(&paths, &ledger_file).is_err());
        std::fs::remove_file(&ledger_file).unwrap();

        // Unbounded entry count and non-hex entries are filtered and capped at MAX_LEDGER_ENTRIES.
        let mut raw_entries: Vec<String> = (0..(MAX_LEDGER_ENTRIES + 50))
            .map(|i| format!("{i:032x}"))
            .collect();
        raw_entries.push("not-a-valid-hex-key".to_owned());
        raw_entries.push("0123456789ABCDEF0123456789ABCDEF".to_owned()); // uppercase rejected
        std::fs::write(&ledger_file, serde_json::to_vec(&raw_entries).unwrap()).unwrap();
        let loaded = read_ledger(&paths, &ledger_file).unwrap();
        assert_eq!(loaded.len(), MAX_LEDGER_ENTRIES);
        assert!(loaded.iter().all(|k| is_valid_ledger_key(k)));

        // Writing an oversized set caps the persisted file to MAX_LEDGER_ENTRIES.
        let big_set: BTreeSet<String> = (0..(MAX_LEDGER_ENTRIES + 100))
            .map(|i| format!("{i:032x}"))
            .collect();
        write_ledger(&paths, &ledger_file, &big_set).unwrap();
        let persisted: Vec<String> =
            serde_json::from_slice(&std::fs::read(&ledger_file).unwrap()).unwrap();
        assert_eq!(persisted.len(), MAX_LEDGER_ENTRIES);
    }

    #[test]
    fn cli_help_exits_zero_even_when_unpaired() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        assert_eq!(run_cli(&paths, &["--help"]).unwrap(), ExitCode::SUCCESS);
        assert_eq!(run_cli(&paths, &["-h"]).unwrap(), ExitCode::SUCCESS);

        let config = Config {
            hub: "https://hub.example".to_owned(),
            client_id: "c1".to_owned(),
            machine: "box".to_owned(),
            token: "0".repeat(64),
            adopt: Vec::new(),
            project_roots: Vec::new(),
            memory_store: None,
            cookies: crate::config::CookiesConfig::default(),
            artifacts: crate::config::ArtifactsConfig::default(),
            board_remote_actions: false,
        };
        let mut out = Vec::new();
        let code = run_cli_with(
            &paths,
            &config,
            &["--help"],
            |_| panic!("help must not submit"),
            &mut out,
        )
        .unwrap();
        assert_eq!(code, ExitCode::SUCCESS);
        assert!(out.join("\n").contains("mxtp hooks propose"));
    }
}
