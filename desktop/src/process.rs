//! Running mxtp and the few system tools the desktop asks: no shell, fixed argument
//! lists, a time limit, and output made safe to show (the machine's token blanked out,
//! terminal colour codes dropped, length capped).

use std::ffi::OsStr;
use std::fmt::Write as _;
use std::io::{Read, Write as _};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, ExitStatus, Stdio};
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

use serde::Serialize;
use zeroize::Zeroizing;

/// The most of a command's output the window is given.
const MAX_OUTPUT: usize = 64 * 1024;

/// What a command did, ready for the window.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct RunOutput {
    pub ok: bool,
    /// The exit code, when it exited on its own.
    pub code: Option<i32>,
    /// stdout then stderr, cleaned by [`clean`].
    pub text: String,
}

impl RunOutput {
    #[must_use]
    pub fn failed(text: impl Into<String>) -> Self {
        Self {
            ok: false,
            code: None,
            text: text.into(),
        }
    }
}

/// Raw output collected from a bounded piped subprocess run.
pub(crate) struct PipedOutput {
    pub status: ExitStatus,
    pub stdout: Vec<u8>,
    pub stderr: Vec<u8>,
}

/// Failure modes of [`run_piped_with_reaper`].
pub(crate) enum PipedError {
    Spawn(std::io::Error),
    TimedOut { stdout: Vec<u8>, stderr: Vec<u8> },
    Wait { stdout: Vec<u8>, stderr: Vec<u8> },
}

/// Drains at most `max_bytes` from an optional pipe on a background thread.
pub(crate) fn spawn_bounded_reader<R: Read + Send + 'static>(
    pipe: Option<R>,
    max_bytes: u64,
) -> JoinHandle<Vec<u8>> {
    std::thread::spawn(move || {
        let mut buf = Vec::new();
        if let Some(p) = pipe {
            let _ = p.take(max_bytes).read_to_end(&mut buf);
        }
        buf
    })
}

/// Waits for `child` up to `limit`, killing and reaping it if the deadline expires.
pub(crate) fn wait_with_deadline(
    child: &mut Child,
    limit: Duration,
    poll: Duration,
) -> Option<ExitStatus> {
    let started = Instant::now();
    loop {
        match child.try_wait() {
            Ok(Some(status)) => return Some(status),
            Ok(None) if started.elapsed() > limit => {
                let _ = child.kill();
                let _ = child.wait();
                return None;
            }
            Ok(None) => std::thread::sleep(poll),
            Err(_) => return None,
        }
    }
}

/// Reaps a timed-out child process (such as setuid-root `pkexec`) without blocking the
/// caller thread if `child.kill()` fails with `EPERM`.
fn reap_timed_out_child<G: Send + 'static>(
    mut child: Child,
    in_handle: Option<JoinHandle<()>>,
    out_handle: JoinHandle<Vec<u8>>,
    err_handle: JoinHandle<Vec<u8>>,
    guard: Option<G>,
) -> (Vec<u8>, Vec<u8>) {
    if child.kill().is_ok() {
        let _ = child.wait();
        if let Some(h) = in_handle {
            let _ = h.join();
        }
        let stdout = out_handle.join().unwrap_or_default();
        let stderr = err_handle.join().unwrap_or_default();
        drop(guard);
        (stdout, stderr)
    } else {
        // Setuid-root `pkexec` cannot be signalled by an unprivileged caller (`EPERM`).
        // Detach a lightweight reaper so the caller gets an immediate timeout error
        // while keeping `guard` (when present) held until the lingering prompt exits.
        let _ = std::thread::Builder::new()
            .name("pkexec-reaper".to_owned())
            .spawn(move || {
                let _guard = guard;
                let _ = child.wait();
                if let Some(h) = in_handle {
                    let _ = h.join();
                }
                let _ = out_handle.join();
                let _ = err_handle.join();
            });
        (Vec::new(), Vec::new())
    }
}

/// Spawns `cmd` with optional `Zeroizing` stdin, bounded stdout/stderr readers, a wall-clock
/// timeout, and an `EPERM`-safe reaper that holds `guard` until any unkillable child exits.
pub(crate) fn run_piped_with_reaper<G: Send + 'static>(
    cmd: &mut Command,
    stdin_bytes: Option<Zeroizing<Vec<u8>>>,
    max_out: u64,
    limit: Duration,
    guard: Option<G>,
) -> Result<PipedOutput, PipedError> {
    let mut child = cmd
        .stdin(if stdin_bytes.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        })
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(PipedError::Spawn)?;

    // Write stdin on a background thread and drop immediately so the timeout/wait loop runs
    // regardless of pipe buffer size or an interactive Polkit dialog pause.
    let in_handle = stdin_bytes.map(|payload| {
        let mut stdin_pipe = child.stdin.take();
        std::thread::spawn(move || {
            if let Some(ref mut pipe) = stdin_pipe {
                let _ = pipe.write_all(&payload);
                let _ = pipe.flush();
            }
            drop(stdin_pipe);
            drop(payload);
        })
    });

    let out_handle = spawn_bounded_reader(child.stdout.take(), max_out);
    let err_handle = spawn_bounded_reader(child.stderr.take(), max_out);

    let started = Instant::now();
    let status = loop {
        match child.try_wait() {
            Ok(Some(s)) => break s,
            Ok(None) if started.elapsed() > limit => {
                let (stdout, stderr) =
                    reap_timed_out_child(child, in_handle, out_handle, err_handle, guard);
                return Err(PipedError::TimedOut { stdout, stderr });
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(50)),
            Err(_) => {
                let (stdout, stderr) =
                    reap_timed_out_child(child, in_handle, out_handle, err_handle, guard);
                return Err(PipedError::Wait { stdout, stderr });
            }
        }
    };

    if let Some(h) = in_handle {
        let _ = h.join();
    }
    let stdout = out_handle.join().unwrap_or_default();
    let stderr = err_handle.join().unwrap_or_default();
    drop(guard);
    Ok(PipedOutput {
        status,
        stdout,
        stderr,
    })
}

/// Runs `program args` and waits at most `limit`, killing it after that.
#[must_use]
pub fn run(program: &Path, args: &[&str], limit: Duration, secrets: &[&str]) -> RunOutput {
    let mut cmd = Command::new(program);
    cmd.args(args);
    let (status, stdout, stderr) =
        match run_piped_with_reaper::<()>(&mut cmd, None, (4 * MAX_OUTPUT) as u64, limit, None) {
            Ok(out) => (Some(out.status), out.stdout, out.stderr),
            Err(PipedError::Spawn(e)) => {
                return RunOutput::failed(format!("Couldn't start {}: {e}", program.display()));
            }
            Err(PipedError::TimedOut { stdout, stderr } | PipedError::Wait { stdout, stderr }) => {
                (None, stdout, stderr)
            }
        };
    let mut text = String::from_utf8_lossy(&stdout).into_owned();
    let stderr = String::from_utf8_lossy(&stderr);
    if !stderr.is_empty() {
        if !text.is_empty() && !text.ends_with('\n') {
            text.push('\n');
        }
        text.push_str(&stderr);
    }
    if status.is_none() {
        let _ = write!(text, "\nStopped after {} seconds.", limit.as_secs());
    }
    RunOutput {
        ok: status.is_some_and(|s| s.success()),
        code: status.and_then(|s| s.code()),
        text: clean(&text, secrets),
    }
}

/// Runs `program args` and returns its UTF-8 stdout when it exits 0 within `limit`.
/// Keeps stdout separate from stderr so structured JSON output isn't polluted by warnings.
#[must_use]
pub fn run_stdout(program: &Path, args: &[&str], limit: Duration) -> Option<String> {
    let mut cmd = Command::new(program);
    cmd.args(args);
    let out =
        run_piped_with_reaper::<()>(&mut cmd, None, (4 * MAX_OUTPUT) as u64, limit, None).ok()?;
    out.status
        .success()
        .then(|| String::from_utf8(out.stdout).ok())
        .flatten()
}

/// A tool's trimmed stdout when it exits 0 within five seconds (`systemctl`, `id`, …).
#[must_use]
pub fn output(program: &str, args: &[&str]) -> Option<String> {
    let path = find_on_path(program)?;
    let out = run(&path, args, Duration::from_secs(5), &[]);
    // `systemctl is-active` exits non-zero for anything but active, and still says why.
    (out.ok || program == "systemctl").then(|| out.text.trim().to_owned())
}

/// Blanks every secret, drops terminal escape sequences and other control characters, and
/// caps the length.
#[must_use]
pub fn clean(text: &str, secrets: &[&str]) -> String {
    let mut out = String::with_capacity(text.len().min(MAX_OUTPUT));
    let mut chars = text.chars().peekable();
    while let Some(c) = chars.next() {
        if c == '\u{1b}' {
            // CSI: ESC [ params final; anything else: drop ESC and the next char.
            if chars.next_if_eq(&'[').is_some() {
                for n in chars.by_ref() {
                    if ('@'..='~').contains(&n) {
                        break;
                    }
                }
            } else {
                chars.next();
            }
        } else if c == '\n' || c == '\t' || !c.is_control() {
            out.push(c);
        }
    }
    for s in secrets.iter().filter(|s| s.len() >= 8) {
        out = out.replace(s, "<hidden>");
    }
    if out.len() > MAX_OUTPUT {
        let mut cut = MAX_OUTPUT;
        while !out.is_char_boundary(cut) {
            cut -= 1;
        }
        out.truncate(cut);
        out.push_str("\n… (cut short)");
    }
    out
}

/// The first safe executable file named `name` in `$PATH`.
///
/// Skips non-absolute `$PATH` entries, and on Unix rejects world-writable directories and
/// world-writable or non-executable binaries.
#[must_use]
pub fn find_on_path(name: &str) -> Option<PathBuf> {
    let path = std::env::var_os("PATH")?;
    find_in_path_var(&path, name)
}

/// Resolves `name` across a `PATH`-formatted `OsStr`, skipping non-absolute directories,
/// world-writable directories, and world-writable or non-executable targets.
#[must_use]
pub(crate) fn find_in_path_var(path: &OsStr, name: &str) -> Option<PathBuf> {
    if name.is_empty() || name.contains('/') || name.contains('\\') {
        return None;
    }
    std::env::split_paths(path)
        .filter(|d| is_safe_dir(d))
        .map(|d| d.join(name))
        .find(|p| is_safe_executable(p))
}

/// mxtp where the install script puts it, else on `$PATH`.
#[must_use]
pub fn find_tool(home: &Path, name: &str) -> Option<PathBuf> {
    let local = home.join(".local/bin").join(name);
    if is_safe_executable(&local) {
        Some(local)
    } else {
        find_on_path(name)
    }
}

fn is_safe_dir(dir: &Path) -> bool {
    if !dir.is_absolute() {
        return false;
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::metadata(dir).is_ok_and(|m| m.is_dir() && m.permissions().mode() & 0o002 == 0)
    }
    #[cfg(not(unix))]
    {
        dir.is_dir()
    }
}

/// Whether `path` is an absolute path to a regular, executable, non-world-writable file
/// inside a non-world-writable directory.
///
/// Uses `fs::metadata` so legitimate symlinks (such as Homebrew shims) resolve, while
/// rejecting world-writable directories (including the resolved target's parent) and
/// world-writable or non-executable files.
#[must_use]
pub(crate) fn is_safe_executable(path: &Path) -> bool {
    if !path.is_absolute() {
        return false;
    }
    let Some(parent) = path.parent() else {
        return false;
    };
    if !is_safe_dir(parent) {
        return false;
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let Ok(meta) = std::fs::metadata(path) else {
            return false;
        };
        let mode = meta.permissions().mode();
        if !meta.is_file() || mode & 0o111 == 0 || mode & 0o002 != 0 {
            return false;
        }
        std::fs::canonicalize(path)
            .ok()
            .and_then(|resolved| resolved.parent().map(is_safe_dir))
            .unwrap_or(false)
    }
    #[cfg(not(unix))]
    {
        path.is_file()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hides_the_token_and_terminal_codes() {
        let text = "\u{1b}[1;32mok\u{1b}[0m token=SECRET-MACHINE-TOKEN-1234\r\nbell\u{7}\n";
        assert_eq!(
            clean(text, &["SECRET-MACHINE-TOKEN-1234"]),
            "ok token=<hidden>\nbell\n"
        );
    }

    #[test]
    fn short_secrets_are_not_matched_everywhere() {
        assert_eq!(clean("a b c", &["", "a"]), "a b c");
    }

    #[test]
    fn caps_long_output() {
        let long = "é".repeat(MAX_OUTPUT);
        let out = clean(&long, &[]);
        assert!(out.len() <= MAX_OUTPUT + 20);
        assert!(out.ends_with("(cut short)"));
    }

    #[cfg(unix)]
    #[test]
    fn runs_without_a_shell_and_stops_at_the_limit() {
        let sh = find_on_path("sh").unwrap();
        let out = run(
            &sh,
            &["-c", "echo out; echo err >&2; exit 3"],
            Duration::from_secs(5),
            &[],
        );
        assert!(!out.ok);
        assert_eq!(out.code, Some(3));
        assert_eq!(out.text, "out\nerr\n");
        let slow = run(&sh, &["-c", "sleep 5"], Duration::from_millis(200), &[]);
        assert!(!slow.ok);
        assert!(slow.text.contains("Stopped after"));
        let echo = find_on_path("echo").unwrap();
        let literal = run(&echo, &["$(id)", ";", "|"], Duration::from_secs(5), &[]);
        assert_eq!(literal.text, "$(id) ; |\n");
    }

    #[cfg(unix)]
    #[test]
    fn find_on_path_refuses_relative_and_world_writable_entries() {
        use std::fs;
        use std::os::unix::fs::{PermissionsExt, symlink};

        let root = tempfile::tempdir().unwrap();
        let world_dir = root.path().join("world-dir");
        let bad_file_dir = root.path().join("bad-file-dir");
        let noexec_dir = root.path().join("noexec-dir");
        let symlink_bad_dir = root.path().join("symlink-bad-dir");
        let safe_dir = root.path().join("safe-dir");
        let cellar_dir = root.path().join("cellar");
        let brew_bin = root.path().join("brew-bin");

        for d in [
            &world_dir,
            &bad_file_dir,
            &noexec_dir,
            &symlink_bad_dir,
            &safe_dir,
            &cellar_dir,
            &brew_bin,
        ] {
            fs::create_dir(d).unwrap();
            fs::set_permissions(d, fs::Permissions::from_mode(0o755)).unwrap();
        }
        fs::set_permissions(&world_dir, fs::Permissions::from_mode(0o777)).unwrap();

        let make_bin = |path: &Path, mode: u32| {
            fs::write(path, b"#!/bin/sh\nexit 0\n").unwrap();
            fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
        };

        // 1. Executable inside a world-writable directory must be refused.
        make_bin(&world_dir.join("tool"), 0o755);
        // 2. World-writable executable inside a safe directory must be refused.
        make_bin(&bad_file_dir.join("tool"), 0o777);
        // 3. Non-executable file inside a safe directory must be refused.
        make_bin(&noexec_dir.join("tool"), 0o644);
        // 4. Symlink inside a safe directory pointing into a world-writable directory must be refused.
        symlink(world_dir.join("tool"), symlink_bad_dir.join("tool")).unwrap();
        // 5. Legitimate executable inside a safe directory must resolve.
        let good_bin = safe_dir.join("tool");
        make_bin(&good_bin, 0o755);

        let joined = std::env::join_paths([
            Path::new(""),
            Path::new("."),
            Path::new("relative/bin"),
            &world_dir,
            &bad_file_dir,
            &noexec_dir,
            &symlink_bad_dir,
            &safe_dir,
        ])
        .unwrap();
        assert_eq!(find_in_path_var(&joined, "tool"), Some(good_bin));

        // Only untrusted entries yields None.
        let untrusted_only = std::env::join_paths([
            Path::new(""),
            Path::new("."),
            Path::new("relative/bin"),
            &world_dir,
            &bad_file_dir,
            &noexec_dir,
            &symlink_bad_dir,
        ])
        .unwrap();
        assert_eq!(find_in_path_var(&untrusted_only, "tool"), None);

        // Legitimate symlink (like Homebrew's Cellar symlink) in a safe dir resolves cleanly.
        let cellar_bin = cellar_dir.join("tool");
        make_bin(&cellar_bin, 0o755);
        let brew_link = brew_bin.join("tool");
        symlink(&cellar_bin, &brew_link).unwrap();
        let brew_path = std::env::join_paths([&brew_bin]).unwrap();
        assert_eq!(find_in_path_var(&brew_path, "tool"), Some(brew_link));
    }
}
