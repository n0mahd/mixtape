//! Outside skill folders (`~/.claude/skills/*`, `~/.codex/skills/*`, `~/.agents/skills/*`,
//! etc.) found on a paired machine go back to the hub as staged `Kind::Skill` proposals,
//! mirroring [`crate::subagent_return`], [`crate::instruction_return`], and
//! [`crate::memory_return`].
//!
//! After a run that reached the hub, each newly discovered, secret-clean, non-flagged,
//! owner-authored outside skill that the owner didn't leave outside
//! (`skill:<machine>:<shown>` in `[keep]`) is read via symlink-refusing bounded helpers and
//! queued in [`crate::outbox`] as a `Kind::Skill` proposal (`POST /api/proposals`).
//! Tool-managed skills (`Origin::Tool`) are NEVER auto-uploaded; owners can explicitly stage
//! them with `mxtp skills propose <name> --allow-tool`.
//!
//! Each skill's key is a deterministic 32-hex SHA-256 over its identity and file tree, kept
//! in `skills-returned.json` (`0600`) beside `state.json`. Already-sent or declined skills
//! stay silent unless their files change, and an idle run writes nothing (decision 0042).

use std::collections::BTreeSet;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use base64::Engine as _;
use mixtape_core::proposal::{self, File, Kind, NewProposal, State as ProposalState, Status};
use mixtape_core::release::SourceId;
use mixtape_fs::outside::{self, OutsideSkill};
use serde_json::json;
use sha2::{Digest, Sha256};

use crate::config::{Config, Paths, State};
use crate::{fsx, http, outbox, sources};

/// The file beside `state.json` that holds the keys of outside skills already handled.
pub const LEDGER: &str = "skills-returned.json";

/// At most this many newly discovered outside skills are automatically staged per pass.
pub const MAX_PER_PASS: usize = 10;

/// Maximum byte size accepted when reading `skills-returned.json`.
const MAX_LEDGER_BYTES: u64 = 256 * 1024;

/// Maximum number of 32-char lowercase hex keys kept in `skills-returned.json`.
const MAX_LEDGER_ENTRIES: usize = 2048;

/// What one automatic look at this machine's outside skills did.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Returned {
    /// Skills queued for the hub, by name.
    pub queued: Vec<String>,
    /// Skills held back with a reason (e.g. secret detected); each is said once per content.
    pub held: Vec<String>,
}

/// Deterministic 32-hex proposal key from outside key, skill name, and sorted file tree.
#[must_use]
pub fn key(skill_key: &str, name: &str, files: &[(String, bool, &[u8])]) -> String {
    let mut h = Sha256::new();
    h.update(b"mixtape-skill-proposal-v1\0");
    h.update((skill_key.len() as u64).to_le_bytes());
    h.update(skill_key.as_bytes());
    h.update(b"\0");
    h.update((name.len() as u64).to_le_bytes());
    h.update(name.as_bytes());
    h.update(b"\0");
    for (path, exec, bytes) in files {
        h.update((path.len() as u64).to_le_bytes());
        h.update(path.as_bytes());
        h.update([u8::from(*exec)]);
        h.update((bytes.len() as u64).to_le_bytes());
        h.update(bytes);
    }
    h.finalize()
        .iter()
        .take(16)
        .fold(String::new(), |mut out, b| {
            let _ = write!(out, "{b:02x}");
            out
        })
}

fn held_key(item: &OutsideSkill, detail: &str, digest: Option<&str>) -> String {
    let mut h = Sha256::new();
    h.update(b"mixtape-skill-held-v1\0");
    h.update((item.key.len() as u64).to_le_bytes());
    h.update(item.key.as_bytes());
    h.update(b"\0");
    h.update((detail.len() as u64).to_le_bytes());
    h.update(detail.as_bytes());
    h.update(b"\0");
    if let Some(d) = digest {
        h.update(d.as_bytes());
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

/// Reads `skills-returned.json` via symlink-refusing bounded read. Fails closed (`Err`) on
/// symlinked, oversized, unreadable, or corrupted JSON files.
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
    let raw: Vec<String> = serde_json::from_slice(&bytes).map_err(|e| {
        format!(
            "{} is corrupted ({e}); refusing to continue until fixed",
            crate::display(&paths.home, path)
        )
    })?;
    let mut keys = BTreeSet::new();
    for k in raw {
        if is_valid_ledger_key(&k) {
            keys.insert(k);
            if keys.len() >= MAX_LEDGER_ENTRIES {
                break;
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

fn build_sources(paths: &Paths) -> Option<mixtape_fs::Sources> {
    let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
    if !knowledge.is_dir() {
        return None;
    }
    let public = paths.sources.join(sources::key(&SourceId::PublicSkills));
    Some(mixtape_fs::Sources {
        home: paths.home.clone(),
        knowledge,
        public_skills: public.is_dir().then_some(public),
        projects: Vec::new(),
    })
}

/// Every non-kept outside skill on this machine that differs from Mixtape's store.
/// Honors machine-qualified `[keep]` entries (`skill:<machine_lower>:<shown>`) and never
/// lets hub-local unqualified `[keep]` entries hide this machine's skills.
/// Empty before the first update applies.
#[must_use]
pub fn found(paths: &Paths, config: &Config, state: &State, allow_tool: bool) -> Vec<OutsideSkill> {
    if state.last_applied.is_none() {
        return Vec::new();
    }
    scan_all(paths, config)
        .into_iter()
        .filter(|s| !s.kept && s.clash.as_ref().is_none_or(|c| !c.same))
        .filter(|s| allow_tool || !s.is_tool())
        .collect()
}

fn scan_all(paths: &Paths, config: &Config) -> Vec<OutsideSkill> {
    let Some(srcs) = build_sources(paths) else {
        return Vec::new();
    };
    let catalog = mixtape_fs::load_catalog(&srcs);
    let keep = catalog.placements.keep.clone();
    outside::scan_skills_for_machine(
        &srcs,
        Some(&catalog),
        &outside::Rules::default(),
        &keep,
        Some(&config.machine),
    )
}

/// Why a skill proposal was held back rather than queued.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Hold {
    /// Secret detected; held silently after first notice.
    Secret { message: String, digest: String },
    /// Content scanner flagged text during automatic return.
    Flagged { message: String, digest: String },
    /// Any other refusal (kept, tool skill without `--allow-tool`, broken, too big, etc.).
    Other(String),
}

impl Hold {
    #[must_use]
    pub fn message(&self) -> &str {
        match self {
            Self::Secret { message, .. } | Self::Flagged { message, .. } | Self::Other(message) => {
                message
            }
        }
    }
}

/// Builds the deterministic `Kind::Skill` proposal for `item`, or returns why it stays on
/// this machine.
///
/// Always refuses secrets, broken links, missing `SKILL.md`, invalid slugs, auto-starting
/// files, and symlinked ancestors (for own folders). Refuses tool-managed skills unless
/// `allow_tool` is `true`, and refuses content-scanner-flagged skills when `reject_flagged`
/// is `true` (automatic background return).
///
/// # Errors
/// Why the skill cannot be proposed.
pub fn proposal_for(
    home: &Path,
    item: &OutsideSkill,
    allow_tool: bool,
    reject_flagged: bool,
) -> Result<NewProposal, Hold> {
    if item.kept {
        return Err(Hold::Other(format!(
            "{} is left outside Mixtape by choice",
            item.name
        )));
    }
    if item.is_tool() && !allow_tool {
        let label = item
            .tool_label()
            .unwrap_or_else(|| "Installed by a tool".to_owned());
        return Err(Hold::Other(format!(
            "{} stays on this machine ({label}); pass --allow-tool to stage a copy",
            item.name
        )));
    }
    if let Some(why) = item.hard_blocked() {
        return Err(Hold::Other(format!(
            "{} stays on this machine: {why}",
            item.name
        )));
    }
    if item.clash.as_ref().is_some_and(|c| c.same) {
        return Err(Hold::Other(format!("{} is already in Mixtape", item.name)));
    }
    let tree = outside::read_skill_tree_safe(home, item, allow_tool).map_err(Hold::Other)?;
    let insp = outside::inspect_skill_tree(&tree);
    if insp.has_secret {
        return Err(Hold::Secret {
            message: format!(
                "{} stays on this machine: {}",
                item.name,
                insp.secret_detail.unwrap_or_else(|| {
                    "holds what looks like a secret; remove the secret first".to_owned()
                })
            ),
            digest: tree.digest(),
        });
    }
    if let Some(auto_start) = insp.starts_by_itself {
        return Err(Hold::Other(format!(
            "{} stays on this machine: holds {auto_start}, which an agent would start by itself",
            item.name
        )));
    }
    if reject_flagged && insp.has_flags {
        return Err(Hold::Flagged {
            message: format!(
                "{} wasn't uploaded automatically because the content scanner flagged it ({})",
                item.name,
                insp.flag_summary
                    .unwrap_or_else(|| "flagged text".to_owned())
            ),
            digest: tree.digest(),
        });
    }

    let mut sorted_files: Vec<(String, bool, &[u8])> = tree
        .files
        .iter()
        .map(|f| {
            (
                f.rel.to_string_lossy().replace('\\', "/"),
                f.executable,
                f.bytes.as_slice(),
            )
        })
        .collect();
    sorted_files.sort_by(|a, b| a.0.cmp(&b.0));

    let k = key(&item.key, &item.name, &sorted_files);
    let mut files = Vec::with_capacity(sorted_files.len());
    let mut sizes = Vec::with_capacity(sorted_files.len());
    for (path, executable, bytes) in sorted_files {
        sizes.push(bytes.len());
        files.push(File {
            path,
            content: base64::engine::general_purpose::STANDARD.encode(bytes),
            executable,
        });
    }
    let found_path = item
        .entries
        .first()
        .map_or(item.shown_real.as_str(), String::as_str);
    let p = NewProposal {
        key: k,
        kind: Kind::Skill,
        name: item.name.clone(),
        files,
        base: None,
        found: clean_found(found_path),
        project: None,
    };
    proposal::check(&p, &sizes).map_err(|e| {
        Hold::Other(format!(
            "{} can't go to the hub ({e}), so it stays on this machine",
            item.name
        ))
    })?;
    Ok(p)
}

/// Queues up to [`MAX_PER_PASS`] newly discovered, secret-clean, non-flagged, owner-authored
/// outside skills in [`Paths::outbox`]. Tool-managed skills are excluded. Already-handled
/// skills stay silent unless their files change, and `skills-returned.json` is written only
/// when the ledger changes (decision 0042).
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

    for item in found(paths, config, state, false) {
        match proposal_for(&paths.home, &item, false, true) {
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
                        .push(format!("{} wasn't queued for the hub: {e}", item.name));
                    continue;
                }
                present.insert(k);
                out.queued.push(item.name);
            }
            Err(Hold::Secret { message, digest } | Hold::Flagged { message, digest }) => {
                let hk = held_key(&item, &message, Some(&digest));
                present.insert(hk.clone());
                if !before.contains(&hk) {
                    out.held.push(message);
                }
            }
            Err(Hold::Other(_)) => {}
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

// ---------------------------------------------------------------- `mxtp skills propose` CLI

const PROPOSE_USAGE: &str = "\
usage:
  mxtp skills propose [--allow-tool] [--json]      list local outside skills on this machine
  mxtp skills propose <name|key> [--allow-tool] [--dry-run] [--json]
                                                   stage one local outside skill for review on the hub
  mxtp skills propose --all [--allow-tool] [--dry-run] [--json]
                                                   stage every importable local outside skill on the hub";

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
                            "give at most one skill name or key\n{PROPOSE_USAGE}"
                        ));
                    }
                    out.target = Some(pos.to_owned());
                }
            }
        }
        if out.all && out.target.is_some() {
            return Err(format!(
                "say either a skill name/key or --all, not both\n{PROPOSE_USAGE}"
            ));
        }
        Ok(Self::Run(out))
    }
}

/// Hub review URL for staged skill proposals.
#[must_use]
pub fn review_url(hub: &str) -> String {
    format!("{}/skills#skill-proposals", hub.trim_end_matches('/'))
}

fn state_label(state: ProposalState) -> &'static str {
    match state {
        ProposalState::Waiting => "waiting",
        ProposalState::Approved => "approved",
        ProposalState::Declined => "declined",
    }
}

/// Runs `mxtp skills propose [name|--all] [--allow-tool] [--dry-run] [--json]` against the
/// local machine's paired hub (`client.toml`), staging `Kind::Skill` proposals and syncing a
/// full `Report` via [`crate::pass::snapshot_report`] (preserving all sibling outside fields).
///
/// # Errors
/// If this machine isn't paired, arguments are invalid, the target skill is missing or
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

/// Testable core of `mxtp skills propose`.
///
/// # Errors
/// If arguments are invalid, the named skill is missing or blocked, submission fails, or the
/// local return ledger cannot be written.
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
    let items: Vec<OutsideSkill> = scan_all(paths, config)
        .into_iter()
        .filter(|s| !s.kept)
        .collect();
    let ledger_file = ledger_path(paths);
    let mut ledger = read_ledger(paths, &ledger_file)?;
    let url = review_url(&config.hub);

    if args.target.is_none() && !args.all {
        let mut rendered = Vec::with_capacity(items.len());
        for item in &items {
            let prep = proposal_for(&paths.home, item, args.allow_tool, false);
            let (importable, blocked, already_proposed, proposal_key) = match prep {
                Ok(p) => {
                    let sent = ledger.contains(&p.key);
                    (true, None, sent, Some(p.key))
                }
                Err(why) => (false, Some(why.message().to_owned()), false, None),
            };
            let tool_owner = item.tool_name();
            let shown = item
                .entries
                .first()
                .cloned()
                .unwrap_or_else(|| item.shown_real.clone());
            rendered.push(json!({
                "key": item.key,
                "name": item.name,
                "shown": shown,
                "tool_owner": tool_owner,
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
                "skills": rendered,
            });
            out.push(serde_json::to_string_pretty(&payload).map_err(|e| e.to_string())?);
            return Ok(ExitCode::SUCCESS);
        }
        if items.is_empty() {
            out.push("No outside skills found on this machine.".to_owned());
            return Ok(ExitCode::SUCCESS);
        }
        for (item, row) in items.iter().zip(&rendered) {
            let status = if row["already_proposed"].as_bool() == Some(true) {
                "already proposed".to_owned()
            } else if row["importable"].as_bool() == Some(true) {
                if let Some(t) = item.tool_label() {
                    format!("{t}; ready with --allow-tool")
                } else {
                    "ready".to_owned()
                }
            } else if let Some(t) = item.tool_label() {
                format!("{t}; pass --allow-tool to stage")
            } else {
                format!(
                    "blocked: {}",
                    row["blocked"].as_str().unwrap_or("cannot import")
                )
            };
            out.push(format!(
                "{}  [{}]  {}",
                item.name,
                status,
                row["shown"].as_str().unwrap_or("")
            ));
        }
        out.push(format!(
            "Run `mxtp skills propose <name>` or `mxtp skills propose --all` to stage proposals for review at {url}"
        ));
        return Ok(ExitCode::SUCCESS);
    }

    let selected: Vec<&OutsideSkill> = if let Some(target) = args.target.as_deref() {
        let matched: Vec<&OutsideSkill> = items
            .iter()
            .filter(|s| {
                s.name == target || s.key == target || s.entries.iter().any(|e| e == target)
            })
            .collect();
        match matched.len() {
            0 => {
                return Err(format!(
                    "no outside skill matching {target:?} on this machine; run `mxtp skills propose` to list them"
                ));
            }
            1 => matched,
            _ => {
                let keys: Vec<&str> = matched.iter().map(|s| s.key.as_str()).collect();
                return Err(format!(
                    "more than one outside skill matches {target:?}; pass its full key instead ({})",
                    keys.join(", ")
                ));
            }
        }
    } else {
        items
            .iter()
            .filter(|s| args.allow_tool || !s.is_tool())
            .collect()
    };

    let mut proposed = Vec::new();
    let mut skipped = Vec::new();
    let mut ledger_changed = false;

    for item in selected {
        match proposal_for(&paths.home, item, args.allow_tool, false) {
            Err(why) => {
                if args.target.is_some() {
                    return Err(why.message().to_owned());
                }
                skipped.push(json!({
                    "name": item.name,
                    "key": item.key,
                    "reason": why.message(),
                }));
            }
            Ok(p) => {
                if args.dry_run {
                    proposed.push(json!({
                        "name": item.name,
                        "key": item.key,
                        "proposal_key": p.key,
                        "files": p.files.len(),
                        "tool_owner": item.tool_name(),
                        "status": "dry-run",
                    }));
                } else {
                    let st = submit(&p)?;
                    if ledger.insert(p.key.clone()) {
                        ledger_changed = true;
                    }
                    proposed.push(json!({
                        "name": item.name,
                        "key": item.key,
                        "proposal_key": p.key,
                        "files": p.files.len(),
                        "tool_owner": item.tool_name(),
                        "status": state_label(st.state),
                    }));
                }
            }
        }
    }

    if !args.dry_run {
        if ledger_changed {
            write_ledger(paths, &ledger_file, &ledger)?;
        }
        sync_report()?;
    }

    if args.json {
        let payload = json!({
            "dry_run": args.dry_run,
            "hub": config.hub,
            "review_url": url,
            "proposed": proposed,
            "skipped": skipped,
        });
        out.push(serde_json::to_string_pretty(&payload).map_err(|e| e.to_string())?);
        return Ok(ExitCode::SUCCESS);
    }

    if proposed.is_empty() {
        out.push("No outside skills to propose.".to_owned());
    } else {
        let verb = if args.dry_run {
            "Would stage"
        } else {
            "Staged"
        };
        for p in &proposed {
            out.push(format!(
                "{verb} skill {} ({} files) — {}",
                p["name"].as_str().unwrap_or(""),
                p["files"].as_u64().unwrap_or(0),
                p["status"].as_str().unwrap_or(""),
            ));
        }
        out.push(format!("Review and import on your hub: {url}"));
    }
    for s in &skipped {
        out.push(format!(
            "Skipped {}: {}",
            s["name"].as_str().unwrap_or(""),
            s["reason"].as_str().unwrap_or("")
        ));
    }
    Ok(ExitCode::SUCCESS)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;
    use std::os::unix::fs::{PermissionsExt, symlink};

    fn setup() -> (tempfile::TempDir, Paths, Config, State) {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let paths = Paths::new(&home);
        let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
        fs::create_dir_all(knowledge.join("skills")).unwrap();
        fs::create_dir_all(knowledge.join("mixtape")).unwrap();
        fs::create_dir_all(home.join(".claude/skills")).unwrap();
        let cfg = Config {
            hub: "https://hub.example.test".to_owned(),
            client_id: "c1".to_owned(),
            machine: "laptop".to_owned(),
            token: "0".repeat(64),
            project_roots: Vec::new(),
            adopt: Vec::new(),
            memory_store: None,
            cookies: crate::config::CookiesConfig::default(),
            artifacts: crate::config::ArtifactsConfig::default(),
            board_remote_actions: false,
        };
        let state = State {
            last_applied: Some(1),
            ..State::default()
        };
        (tmp, paths, cfg, state)
    }

    #[test]
    fn queue_new_stages_clean_skills_once_excludes_tools_secrets_and_flags() {
        let (_tmp, paths, cfg, state) = setup();
        let fake = format!("{}{}", "sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h");

        // 1. Clean owner skill.
        let clean = paths.home.join(".claude/skills/alpha");
        fs::create_dir_all(&clean).unwrap();
        fs::write(
            clean.join("SKILL.md"),
            "---\nname: alpha\ndescription: Clean skill\n---\nHelp nicely.\n",
        )
        .unwrap();

        // 2. Secret-bearing skill (refused).
        let leaky = paths.home.join(".claude/skills/leaky");
        fs::create_dir_all(&leaky).unwrap();
        fs::write(
            leaky.join("SKILL.md"),
            format!("---\nname: leaky\n---\nAPI_KEY={fake}\n"),
        )
        .unwrap();

        // 3. Tool-managed skill (excluded from automatic return).
        let tool_src = paths.home.join(".local/share/omarchy/skills/omarchy-theme");
        fs::create_dir_all(&tool_src).unwrap();
        fs::write(
            tool_src.join("SKILL.md"),
            "---\nname: omarchy-theme\ndescription: Tool skill\n---\n",
        )
        .unwrap();
        symlink(&tool_src, paths.home.join(".claude/skills/omarchy-theme")).unwrap();

        let first = queue_new(&paths, &cfg, &state, 100);
        assert_eq!(first.queued, vec!["alpha"]);
        assert_eq!(first.held.len(), 1, "{:?}", first.held);
        assert!(first.held[0].contains("secret"));
        assert!(!first.held[0].contains(&fake));

        let ledger = ledger_path(&paths);
        let mode = fs::symlink_metadata(&ledger).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);

        // Second pass with unchanged files queues and holds nothing (Decision 0042).
        let second = queue_new(&paths, &cfg, &state, 200);
        assert_eq!(second.queued, Vec::<String>::new());
        assert_eq!(second.held, Vec::<String>::new());

        // Explicit `mxtp skills propose omarchy-theme --allow-tool` stages the tool skill
        // and triggers full report sync.
        let mut sent = Vec::new();
        let mut synced = false;
        let mut output = Vec::new();
        let code = run_cli_with(
            &paths,
            &cfg,
            &["omarchy-theme", "--allow-tool", "--json"],
            |p| {
                sent.push(p.clone());
                Ok(Status {
                    key: p.key.clone(),
                    kind: Kind::Skill,
                    name: p.name.clone(),
                    state: ProposalState::Waiting,
                    at: 300,
                    note: String::new(),
                })
            },
            || {
                synced = true;
                Ok(())
            },
            &mut output,
        )
        .unwrap();
        assert_eq!(code, ExitCode::SUCCESS);
        assert_eq!(sent.len(), 1);
        assert_eq!(sent[0].name, "omarchy-theme");
        assert!(synced, "must publish full snapshot_report");
    }

    #[test]
    fn machine_qualified_keep_isolates_hub_local_from_remote_machine() {
        let (_tmp, paths, cfg, state) = setup();
        let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
        let skill = paths.home.join(".claude/skills/shared");
        fs::create_dir_all(&skill).unwrap();
        fs::write(skill.join("SKILL.md"), "---\ndescription: Shared\n---\n").unwrap();

        // Hub-local unqualified keep must NOT hide `laptop`'s skill.
        fs::write(
            knowledge.join("mixtape/placements.toml"),
            "[keep]\nitems = [\"skill:~/.claude/skills/shared\"]\n",
        )
        .unwrap();
        assert_eq!(found(&paths, &cfg, &state, false).len(), 1);

        // Another machine's keep must NOT hide `laptop`'s skill.
        fs::write(
            knowledge.join("mixtape/placements.toml"),
            "[keep]\nitems = [\"skill:workstation:~/.claude/skills/shared\"]\n",
        )
        .unwrap();
        assert_eq!(found(&paths, &cfg, &state, false).len(), 1);

        // `laptop`'s own qualified keep DOES hide it.
        fs::write(
            knowledge.join("mixtape/placements.toml"),
            "[keep]\nitems = [\"skill:laptop:~/.claude/skills/shared\"]\n",
        )
        .unwrap();
        assert!(found(&paths, &cfg, &state, false).is_empty());
    }

    #[test]
    fn corrupted_or_symlinked_ledger_fails_closed() {
        let (_tmp, paths, cfg, state) = setup();
        let skill = paths.home.join(".claude/skills/alpha");
        fs::create_dir_all(&skill).unwrap();
        fs::write(skill.join("SKILL.md"), "---\ndescription: Ok\n---\n").unwrap();

        let ledger = ledger_path(&paths);
        fs::create_dir_all(ledger.parent().unwrap()).unwrap();
        fs::write(&ledger, "{not-valid-json").unwrap();
        let r = queue_new(&paths, &cfg, &state, 100);
        assert_eq!(r.queued, Vec::<String>::new());
        assert_eq!(r.held.len(), 1);
        assert!(r.held[0].contains("corrupted"), "{:?}", r.held);

        // Symlinked ledger fails closed too.
        let target = paths.home.join("target.json");
        fs::write(&target, "[]").unwrap();
        fs::remove_file(&ledger).unwrap();
        symlink(&target, &ledger).unwrap();
        let r2 = queue_new(&paths, &cfg, &state, 100);
        assert_eq!(r2.queued, Vec::<String>::new());
        assert_eq!(r2.held.len(), 1);
    }
}
