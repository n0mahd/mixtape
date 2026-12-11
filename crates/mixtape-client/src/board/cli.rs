//! `mxtp board` CLI commands:
//! - `mxtp board status [--local] [--json]`
//! - `mxtp board reply <thread_id> <message> [--machine <name>] [--json]`
//! - `mxtp board remote-actions enable|disable|status [--json]`
//! - `mxtp board sync`

use std::process::ExitCode;

use mixtape_core::board::{
    BoardAction, BoardActionEnqueueRequest, BoardActionEnqueueResponse, BoardAdminSnapshot,
    is_valid_t3_id, sanitize_machine_slug,
};
use serde_json::{Value, json};

use crate::cli::Io;
use crate::config::{CliConfig, Config, Paths};

const BOARD_USAGE: &str = "\
usage:
  mxtp board status [--local] [--json]
  mxtp board reply <thread_id> <message> [--machine <name>] [--json]
  mxtp board remote-actions enable|disable|status [--json]
  mxtp board sync";

/// Runs `mxtp board <args>` from `entry.rs` (handling both local commands that need no CLI
/// token and Hub admin commands that use `cli.toml`).
///
/// # Errors
/// Returns a plain-English error if arguments are invalid, config is missing, or the hub
/// refuses the request.
pub fn run_cli(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    match args {
        ["remote-actions", rest @ ..] => remote_actions(paths, rest),
        ["sync"] => sync_now(paths),
        ["status", rest @ ..] if rest.contains(&"--local") => status_local(paths, rest),
        [] | ["status" | "reply", ..] => {
            let cli = CliConfig::load(&paths.cli)?;
            let mut io = crate::cli::Live {
                hub: cli.hub,
                token: cli.token,
            };
            run_hub(&mut io, args)
        }
        ["-h" | "--help" | "help"] => {
            println!("{BOARD_USAGE}");
            Ok(ExitCode::SUCCESS)
        }
        _ => Err(BOARD_USAGE.to_owned()),
    }
}

/// Runs Hub-backed `mxtp board status|reply` through [`Io`] (so it is unit-testable with a
/// fake [`Io`]).
///
/// # Errors
/// Returns a plain-English error on bad arguments or hub refusal.
pub fn run_hub(io: &mut dyn Io, args: &[&str]) -> Result<ExitCode, String> {
    let verb = args.first().copied().unwrap_or("status");
    let rest = args.get(1..).unwrap_or_default();
    match verb {
        "status" => status_hub(io, rest),
        "reply" => reply_hub(io, rest),
        _ => Err(BOARD_USAGE.to_owned()),
    }
}

fn remote_actions(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    let json_out = args.contains(&"--json");
    let positional: Vec<&str> = args
        .iter()
        .copied()
        .filter(|a| !a.starts_with("--"))
        .collect();
    for flag in args.iter().filter(|a| a.starts_with("--")) {
        if *flag != "--json" {
            return Err(format!("{flag} isn't an option here"));
        }
    }
    let verb = positional.first().copied().unwrap_or("status");
    match verb {
        "enable" => {
            let enabled = Config::update_board_remote_actions(&paths.config, true)?;
            if json_out {
                println!(
                    "{}",
                    serde_json::to_string_pretty(&json!({ "board_remote_actions": enabled }))
                        .unwrap_or_default()
                );
            } else {
                println!(
                    "Remote Work Board replies enabled on this machine (`board_remote_actions = true`)."
                );
                println!(
                    "You can now reply to threads on this machine from Mixtape Hub (/board) or `mxtp board reply`."
                );
            }
            Ok(ExitCode::SUCCESS)
        }
        "disable" => {
            let enabled = Config::update_board_remote_actions(&paths.config, false)?;
            if json_out {
                println!(
                    "{}",
                    serde_json::to_string_pretty(&json!({ "board_remote_actions": enabled }))
                        .unwrap_or_default()
                );
            } else {
                println!(
                    "Remote Work Board replies disabled on this machine (`board_remote_actions = false`)."
                );
            }
            Ok(ExitCode::SUCCESS)
        }
        "status" => {
            let config = Config::load(&paths.config)?;
            if json_out {
                println!(
                    "{}",
                    serde_json::to_string_pretty(&json!({
                        "machine": config.machine,
                        "board_remote_actions": config.board_remote_actions,
                    }))
                    .unwrap_or_default()
                );
            } else if config.board_remote_actions {
                println!(
                    "Remote Work Board replies on {}: enabled (board_remote_actions = true).",
                    config.machine
                );
            } else {
                println!(
                    "Remote Work Board replies on {}: disabled (read-only; run `mxtp board remote-actions enable` to opt in).",
                    config.machine
                );
            }
            Ok(ExitCode::SUCCESS)
        }
        _ => Err("usage: mxtp board remote-actions enable|disable|status [--json]".to_owned()),
    }
}

fn sync_now(paths: &Paths) -> Result<ExitCode, String> {
    let config = Config::load(&paths.config)?;
    let mut state = super::sync::BoardSyncState::default();
    match super::sync::sync_once(paths, &config, &mut state, true)? {
        super::sync::BoardSyncOutcome::Skipped => {
            println!("Work Board: T3 Code is not installed on this machine (nothing to sync).");
        }
        super::sync::BoardSyncOutcome::Unchanged => {
            println!("Work Board: up to date.");
        }
        super::sync::BoardSyncOutcome::Synced {
            changed,
            previews_uploaded,
            actions_executed,
        } => {
            println!(
                "Work Board synced ({}, {previews_uploaded} previews uploaded, {actions_executed} remote actions executed).",
                if changed { "updated" } else { "unchanged" }
            );
        }
    }
    Ok(ExitCode::SUCCESS)
}

fn status_local(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    let json_out = args.contains(&"--json");
    for flag in args.iter().filter(|a| a.starts_with("--")) {
        if *flag != "--local" && *flag != "--json" {
            return Err(format!("{flag} isn't an option here"));
        }
    }
    let config = Config::load(&paths.config).ok();
    let machine_name = config
        .as_ref()
        .map_or_else(mixtape_fs::machine_hostname, |c| c.machine.clone());
    let remote_enabled = config.as_ref().is_some_and(|c| c.board_remote_actions);
    let collector_cfg =
        super::collector::BoardCollectorConfig::for_home(&paths.home, &machine_name);
    let mut report = super::collector::collect_machine_board(&collector_cfg)?;
    report.remote_actions_enabled = remote_enabled;
    if json_out {
        println!(
            "{}",
            serde_json::to_string_pretty(&report).unwrap_or_default()
        );
        return Ok(ExitCode::SUCCESS);
    }
    println!(
        "Local Work Board ({} · remote replies: {})",
        report.machine_name,
        if remote_enabled {
            "enabled"
        } else {
            "disabled"
        }
    );
    println!(
        "  Projects: {} · Threads: {} · Needs you: {} · Workstreams: {}",
        report.projects.len(),
        report.threads.len(),
        report.waiting_on_you.len(),
        report.workstreams.len()
    );
    for need in &report.waiting_on_you {
        println!(
            "  [needs you] {} · {} (thread {})",
            need.project_title, need.headline, need.thread_id
        );
    }
    Ok(ExitCode::SUCCESS)
}

fn status_hub(io: &mut dyn Io, args: &[&str]) -> Result<ExitCode, String> {
    let json_out = args.contains(&"--json");
    for flag in args.iter().filter(|a| a.starts_with("--")) {
        if *flag != "--json" {
            return Err(format!("{flag} isn't an option here"));
        }
    }
    let raw = io.call("GET", "/api/admin/board", None)?;
    if json_out {
        println!(
            "{}",
            serde_json::to_string_pretty(&raw).unwrap_or_else(|_| raw.to_string())
        );
        return Ok(ExitCode::SUCCESS);
    }
    let snapshot: BoardAdminSnapshot =
        serde_json::from_value(raw).map_err(|e| format!("invalid board snapshot: {e}"))?;
    if snapshot.machines.is_empty() {
        println!("Live Work Board: no machines reporting yet.");
        return Ok(ExitCode::SUCCESS);
    }
    let total_needs: usize = snapshot.machines.iter().map(|m| m.waiting_on_you).sum();
    println!(
        "Live Work Board: {} machine(s) · {} item(s) waiting on you",
        snapshot.machines.len(),
        total_needs
    );
    for m in &snapshot.machines {
        println!(
            "  {} ({}) · {} projects · {} threads · {} waiting · {}",
            m.machine_name,
            m.machine_id,
            m.projects,
            m.threads,
            m.waiting_on_you,
            if m.remote_actions_enabled {
                "remote replies on"
            } else {
                "read-only"
            }
        );
    }
    for report in &snapshot.reports {
        for need in &report.waiting_on_you {
            println!(
                "  [needs you · {}] {} · {} (thread {})",
                report.machine_name, need.project_title, need.headline, need.thread_id
            );
        }
    }
    Ok(ExitCode::SUCCESS)
}

fn reply_hub(io: &mut dyn Io, args: &[&str]) -> Result<ExitCode, String> {
    let mut machine: Option<String> = None;
    let mut json_out = false;
    let mut words: Vec<&str> = Vec::new();
    let mut i = 0;
    while i < args.len() {
        let a = args[i];
        if a == "--json" {
            json_out = true;
            i += 1;
        } else if let Some(val) = a.strip_prefix("--machine=") {
            machine = Some(val.to_owned());
            i += 1;
        } else if a == "--machine" {
            let Some(val) = args.get(i + 1) else {
                return Err("--machine needs a machine name".to_owned());
            };
            machine = Some((*val).to_owned());
            i += 2;
        } else if a.starts_with("--") {
            return Err(format!("{a} isn't an option here"));
        } else {
            words.push(a);
            i += 1;
        }
    }
    let Some(thread_id) = words.first().copied() else {
        return Err(
            "usage: mxtp board reply <thread_id> <message> [--machine <name>] [--json]".to_owned(),
        );
    };
    if !is_valid_t3_id(thread_id) {
        return Err(format!("invalid thread id `{thread_id}`"));
    }
    if words.len() < 2 {
        return Err("give a reply message after <thread_id>".to_owned());
    }
    let message = words[1..].join(" ");
    let action = BoardAction::ReplyThread {
        thread_id: thread_id.to_owned(),
        message,
    };
    action.validate().map_err(|e| e.to_string())?;

    let target_machine_id = match machine {
        Some(m) => sanitize_machine_slug(&m),
        None => resolve_machine_for_thread(io, thread_id)?,
    };

    let req_body: Value = serde_json::to_value(BoardActionEnqueueRequest {
        target_machine_id: target_machine_id.clone(),
        action,
    })
    .map_err(|e| e.to_string())?;
    let raw = io.call("POST", "/api/admin/board/action", Some(&req_body))?;
    if json_out {
        println!(
            "{}",
            serde_json::to_string_pretty(&raw).unwrap_or_else(|_| raw.to_string())
        );
        return Ok(ExitCode::SUCCESS);
    }
    let resp: BoardActionEnqueueResponse =
        serde_json::from_value(raw).map_err(|e| format!("invalid response: {e}"))?;
    println!(
        "Queued reply {} for thread `{thread_id}` on machine `{}`.",
        resp.id, resp.target_machine_id
    );
    Ok(ExitCode::SUCCESS)
}

fn resolve_machine_for_thread(io: &mut dyn Io, thread_id: &str) -> Result<String, String> {
    let raw = io.call("GET", "/api/admin/board", None)?;
    let snapshot: BoardAdminSnapshot =
        serde_json::from_value(raw).map_err(|e| format!("invalid board snapshot: {e}"))?;
    let matches: Vec<&str> = snapshot
        .reports
        .iter()
        .filter(|r| {
            r.threads.iter().any(|t| t.thread_id == thread_id)
                || r.waiting_on_you.iter().any(|n| n.thread_id == thread_id)
        })
        .map(|r| r.machine_id.as_str())
        .collect();
    match matches.as_slice() {
        [only] => Ok((*only).to_owned()),
        [] if snapshot.machines.len() == 1 => Ok(snapshot.machines[0].machine_id.clone()),
        [] => Err(format!(
            "couldn't determine which machine owns thread `{thread_id}`; pass --machine <name>"
        )),
        many => Err(format!(
            "thread `{thread_id}` appears on multiple machines ({}); pass --machine <name>",
            many.join(", ")
        )),
    }
}
