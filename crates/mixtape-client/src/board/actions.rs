//! Strictly allowlisted local `t3` CLI action runner for the Live Work Board.
//!
//! Security invariants:
//! - Every [`BoardAction`] is validated via [`BoardAction::validate`] BEFORE spawning anything.
//! - Zero shell (`sh -c` is never used): `Command::new(t3_bin)` receives an explicit argv.
//! - `ReplyThread::message` is ALWAYS piped over `stdin` (`t3 thread send --json <thread_id> -`),
//!   never interpolated into argv.
//! - Fixed wall-clock timeout ([`DEFAULT_ACTION_TIMEOUT`]) and bounded stdout/stderr caps.
//! - Every returned [`BoardActionResult`] is secret-redacted and length-capped via
//!   [`BoardActionResult::sanitize`].

use std::fmt;
use std::io::{Read, Write as _};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use mixtape_core::board::{BoardAction, BoardActionResult, BoardValidationError};
use serde_json::Value;

use crate::fsx;

/// Default wall-clock timeout for a local `t3` CLI action invocation.
pub const DEFAULT_ACTION_TIMEOUT: Duration = Duration::from_secs(15);
/// Maximum stdout bytes captured from `t3`.
const MAX_ACTION_STDOUT_BYTES: usize = 64 * 1024;
/// Maximum stderr bytes captured from `t3`.
const MAX_ACTION_STDERR_BYTES: usize = 32 * 1024;

/// Configuration for executing an allowlisted local `t3` CLI board action.
#[derive(Clone, Debug)]
pub struct ActionRunnerConfig {
    /// Login home directory (used to locate `~/.local/bin/t3`).
    pub home: PathBuf,
    /// Optional explicit override for the `t3` binary path (primarily for tests).
    pub t3_bin: Option<PathBuf>,
    /// Optional explicit `--base-dir` passed to `t3`.
    pub base_dir: Option<PathBuf>,
    /// Wall-clock timeout before killing the `t3` child process.
    pub timeout: Duration,
}

impl ActionRunnerConfig {
    /// Builds default runner configuration for `home`.
    #[must_use]
    pub fn for_home(home: &Path) -> Self {
        Self {
            home: home.to_path_buf(),
            t3_bin: None,
            base_dir: None,
            timeout: DEFAULT_ACTION_TIMEOUT,
        }
    }
}

/// Errors that prevent executing a [`BoardAction`] before receiving an exit result.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ActionError {
    /// Action payload failed strict [`BoardAction::validate`] checks.
    Validation(BoardValidationError),
    /// `t3` CLI binary is not installed or not executable on this machine.
    Unavailable(String),
    /// Failed to spawn or communicate with `t3`.
    Execution(String),
}

impl fmt::Display for ActionError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Validation(e) => write!(f, "{e}"),
            Self::Unavailable(msg) | Self::Execution(msg) => f.write_str(msg),
        }
    }
}

impl std::error::Error for ActionError {}

/// Safely locates the `t3` CLI binary: checks `~/.local/bin/t3` first, then `$PATH`.
#[must_use]
pub fn find_t3_binary(home: &Path) -> Option<PathBuf> {
    let local_bin = home.join(".local").join("bin").join("t3");
    if fsx::is_executable(&local_bin) {
        return Some(local_bin);
    }
    fsx::find_in_path_env("t3", std::env::var_os("PATH").as_deref())
}

/// Builds the exact allowlisted argv and optional `stdin` payload for a validated [`BoardAction`].
///
/// Caller MUST have validated `action` via [`BoardAction::validate`] first.
#[must_use]
pub(crate) fn build_t3_command_spec(
    action: &BoardAction,
    base_dir: Option<&Path>,
) -> (Vec<String>, Option<String>) {
    let mut args: Vec<String> = Vec::with_capacity(12);
    let mut stdin_body: Option<String> = None;

    match action {
        BoardAction::ReplyThread { thread_id, message } => {
            args.push("thread".to_owned());
            args.push("send".to_owned());
            push_base_dir(&mut args, base_dir);
            args.push("--json".to_owned());
            args.push(thread_id.clone());
            args.push("-".to_owned());
            stdin_body = Some(message.clone());
        }
        BoardAction::SignalWorkflow {
            run_id,
            wait_name,
            value_json,
            idempotency_key,
        } => {
            args.push("workflow".to_owned());
            args.push("signal".to_owned());
            push_base_dir(&mut args, base_dir);
            args.push("--run".to_owned());
            args.push(run_id.clone());
            args.push("--wait".to_owned());
            args.push(wait_name.clone());
            if let Some(key) = idempotency_key.as_deref() {
                args.push("--id".to_owned());
                args.push(key.to_owned());
            }
            // Terminate option parsing so negative JSON numbers (e.g. `-1`) are never misparsed as flags.
            args.push("--".to_owned());
            args.push(value_json.clone());
        }
        BoardAction::WithdrawWorkflow {
            run_id,
            wait_name,
            reason,
        } => {
            args.push("workflow".to_owned());
            args.push("withdraw".to_owned());
            push_base_dir(&mut args, base_dir);
            args.push("--run".to_owned());
            args.push(run_id.clone());
            args.push("--wait".to_owned());
            args.push(wait_name.clone());
            if let Some(r) = reason.as_deref() {
                push_reason_flag(&mut args, r);
            }
            args.push("--json".to_owned());
        }
        BoardAction::ResumeWorkflow { run_id } => {
            args.push("workflow".to_owned());
            args.push("resume".to_owned());
            push_base_dir(&mut args, base_dir);
            args.push(run_id.clone());
            args.push("--json".to_owned());
        }
        BoardAction::CancelWorkflow { run_id, reason } => {
            args.push("workflow".to_owned());
            args.push("cancel".to_owned());
            push_base_dir(&mut args, base_dir);
            args.push(run_id.clone());
            if let Some(r) = reason.as_deref() {
                push_reason_flag(&mut args, r);
            }
            args.push("--json".to_owned());
        }
    }

    (args, stdin_body)
}

fn push_base_dir(args: &mut Vec<String>, base_dir: Option<&Path>) {
    if let Some(dir) = base_dir
        && let Some(s) = dir.to_str()
        && !s.is_empty()
    {
        args.push(format!("--base-dir={s}"));
    }
}

/// Prevents a leading `-` in free-text `reason` from being parsed as a CLI option flag.
fn push_reason_flag(args: &mut Vec<String>, reason: &str) {
    if reason.starts_with('-') {
        args.push(format!("--reason={reason}"));
    } else {
        args.push("--reason".to_owned());
        args.push(reason.to_owned());
    }
}

fn resolve_t3_binary(cfg: &ActionRunnerConfig) -> Result<PathBuf, ActionError> {
    match cfg.t3_bin.as_deref() {
        Some(explicit) => {
            if !fsx::is_executable(explicit) {
                return Err(ActionError::Unavailable(
                    "Configured t3 CLI binary is not executable.".to_owned(),
                ));
            }
            Ok(explicit.to_path_buf())
        }
        None => find_t3_binary(&cfg.home).ok_or_else(|| {
            ActionError::Unavailable(
                "The `t3` CLI is not installed on this machine (~/.local/bin/t3 or PATH)."
                    .to_owned(),
            )
        }),
    }
}

fn wait_with_timeout(
    child: &mut std::process::Child,
    timeout: Duration,
) -> Result<Option<std::process::ExitStatus>, ActionError> {
    let deadline = Instant::now() + timeout;
    loop {
        match child.try_wait() {
            Ok(Some(s)) => return Ok(Some(s)),
            Ok(None) => {
                if Instant::now() >= deadline {
                    let _ = child.kill();
                    let _ = child.wait();
                    return Ok(None);
                }
                std::thread::sleep(Duration::from_millis(10));
            }
            Err(e) => {
                let _ = child.kill();
                let _ = child.wait();
                return Err(ActionError::Execution(format!("t3 wait failed: {e}")));
            }
        }
    }
}

/// Validates and executes a single allowlisted [`BoardAction`] via the local `t3` CLI.
///
/// # Errors
/// Returns [`ActionError::Validation`] if [`BoardAction::validate`] fails (without spawning
/// any process), [`ActionError::Unavailable`] if `t3` cannot be found, or
/// [`ActionError::Execution`] if spawning the child fails.
pub fn execute_board_action(
    cfg: &ActionRunnerConfig,
    action_id: &str,
    action: &BoardAction,
) -> Result<BoardActionResult, ActionError> {
    action.validate().map_err(ActionError::Validation)?;
    let t3_bin = resolve_t3_binary(cfg)?;

    let (args, stdin_payload) = build_t3_command_spec(action, cfg.base_dir.as_deref());
    let mut cmd = Command::new(&t3_bin);
    cmd.args(&args)
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .stdin(if stdin_payload.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        });

    let mut child = spawn_retry_busy(&mut cmd)
        .map_err(|e| ActionError::Execution(format!("failed to start t3 CLI: {e}")))?;

    let writer = if let Some(payload) = stdin_payload {
        let mut stdin = child
            .stdin
            .take()
            .ok_or_else(|| ActionError::Execution("t3 stdin pipe unavailable".to_owned()))?;
        Some(std::thread::spawn(move || {
            let _ = stdin.write_all(payload.as_bytes());
            let _ = stdin.flush();
        }))
    } else {
        None
    };

    let stdout = child
        .stdout
        .take()
        .ok_or_else(|| ActionError::Execution("t3 stdout pipe unavailable".to_owned()))?;
    let stderr = child
        .stderr
        .take()
        .ok_or_else(|| ActionError::Execution("t3 stderr pipe unavailable".to_owned()))?;

    let out_reader = std::thread::spawn(move || read_bounded(stdout, MAX_ACTION_STDOUT_BYTES));
    let err_reader = std::thread::spawn(move || read_bounded(stderr, MAX_ACTION_STDERR_BYTES));

    let wait_outcome = wait_with_timeout(&mut child, cfg.timeout);
    if let Some(w) = writer {
        let _ = w.join();
    }
    let stdout_bytes = out_reader.join().unwrap_or_default();
    let stderr_bytes = err_reader.join().unwrap_or_default();

    let Some(exit) = wait_outcome? else {
        let mut result = BoardActionResult {
            id: action_id.to_owned(),
            ok: false,
            message: format!("t3 CLI timed out after {}.", format_timeout(cfg.timeout)),
            finished_at: now_unix_secs(),
        };
        result.sanitize();
        return Ok(result);
    };

    let mut result = BoardActionResult {
        id: action_id.to_owned(),
        ok: exit.success(),
        message: if exit.success() {
            summarize_success(&stdout_bytes)
        } else {
            summarize_failure(exit.code(), &stderr_bytes, &stdout_bytes)
        },
        finished_at: now_unix_secs(),
    };
    result.sanitize();
    Ok(result)
}

fn summarize_success(stdout: &[u8]) -> String {
    let text = String::from_utf8_lossy(stdout);
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return "Action completed.".to_owned();
    }
    if let Ok(val) = serde_json::from_str::<Value>(trimmed)
        && let Some(msg) = val
            .get("message")
            .or_else(|| val.get("status"))
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
    {
        return msg.to_owned();
    }
    trimmed.to_owned()
}

fn summarize_failure(code: Option<i32>, stderr: &[u8], stdout: &[u8]) -> String {
    let err_text = String::from_utf8_lossy(stderr);
    let err_trimmed = err_text.trim();
    if !err_trimmed.is_empty() {
        return extract_json_error(err_trimmed).unwrap_or_else(|| err_trimmed.to_owned());
    }
    let out_text = String::from_utf8_lossy(stdout);
    let out_trimmed = out_text.trim();
    if !out_trimmed.is_empty() {
        return extract_json_error(out_trimmed).unwrap_or_else(|| out_trimmed.to_owned());
    }
    match code {
        Some(c) => format!("t3 CLI exited with status {c}."),
        None => "t3 CLI terminated by signal.".to_owned(),
    }
}

fn extract_json_error(raw: &str) -> Option<String> {
    let val: Value = serde_json::from_str(raw).ok()?;
    val.get("error")
        .and_then(|e| {
            e.as_str()
                .or_else(|| e.get("message").and_then(Value::as_str))
        })
        .or_else(|| val.get("message").and_then(Value::as_str))
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_owned)
}

fn read_bounded(mut reader: impl Read, max_bytes: usize) -> Vec<u8> {
    let mut buf = Vec::new();
    let mut chunk = [0u8; 4096];
    let mut capped = false;
    loop {
        match reader.read(&mut chunk) {
            Ok(0) | Err(_) => break,
            Ok(n) => {
                if !capped {
                    let remaining = max_bytes.saturating_sub(buf.len());
                    if n <= remaining {
                        buf.extend_from_slice(&chunk[..n]);
                    } else {
                        buf.extend_from_slice(&chunk[..remaining]);
                        capped = true;
                    }
                }
            }
        }
    }
    buf
}

fn spawn_retry_busy(cmd: &mut Command) -> std::io::Result<std::process::Child> {
    let mut attempt = 0u8;
    loop {
        match cmd.spawn() {
            Ok(child) => return Ok(child),
            Err(e) if e.kind() == std::io::ErrorKind::ExecutableFileBusy && attempt < 8 => {
                attempt += 1;
                std::thread::sleep(Duration::from_millis(5 * u64::from(attempt)));
            }
            Err(e) => return Err(e),
        }
    }
}

fn format_timeout(timeout: Duration) -> String {
    if timeout < Duration::from_secs(1) {
        format!("{}ms", timeout.as_millis())
    } else if timeout.subsec_millis() == 0 {
        format!("{}s", timeout.as_secs())
    } else {
        format!("{:.1}s", timeout.as_secs_f64())
    }
}

fn now_unix_secs() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}
