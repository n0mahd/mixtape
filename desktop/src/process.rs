//! Running mxtp and the few system tools the desktop asks: no shell, fixed argument
//! lists, a time limit, and output made safe to show (the machine's token blanked out,
//! terminal colour codes dropped, length capped).

use std::ffi::OsStr;
use std::fmt::Write as _;
use std::io::Read;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use serde::Serialize;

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

/// Runs `program args` and waits at most `limit`, killing it after that.
#[must_use]
pub fn run(program: &Path, args: &[&str], limit: Duration, secrets: &[&str]) -> RunOutput {
    let child = Command::new(program)
        .args(args)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn();
    let mut child = match child {
        Ok(c) => c,
        Err(e) => return RunOutput::failed(format!("Couldn't start {}: {e}", program.display())),
    };
    let mut stdout = child.stdout.take();
    let mut stderr = child.stderr.take();
    let out = std::thread::spawn(move || drain(stdout.as_mut()));
    let err = std::thread::spawn(move || drain(stderr.as_mut()));
    let started = Instant::now();
    let status = loop {
        match child.try_wait() {
            Ok(Some(s)) => break Some(s),
            Ok(None) if started.elapsed() > limit => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(50)),
            Err(_) => break None,
        }
    };
    let mut text = out.join().unwrap_or_default();
    let stderr = err.join().unwrap_or_default();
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

fn drain(pipe: Option<&mut impl Read>) -> String {
    let mut bytes = Vec::new();
    if let Some(p) = pipe {
        let _ = p.take(4 * MAX_OUTPUT as u64).read_to_end(&mut bytes);
    }
    String::from_utf8_lossy(&bytes).into_owned()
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
