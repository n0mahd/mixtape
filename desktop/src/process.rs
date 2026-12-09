//! Running mxtp and the few system tools the desktop asks: no shell, fixed argument
//! lists, a time limit, and output made safe to show (the machine's token blanked out,
//! terminal colour codes dropped, length capped).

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

/// The first executable file named `name` in `$PATH`.
#[must_use]
pub fn find_on_path(name: &str) -> Option<PathBuf> {
    let path = std::env::var_os("PATH")?;
    std::env::split_paths(&path)
        .map(|d| d.join(name))
        .find(|p| is_executable(p))
}

/// mxtp where the install script puts it, else on `$PATH`.
#[must_use]
pub fn find_tool(home: &Path, name: &str) -> Option<PathBuf> {
    let local = home.join(".local/bin").join(name);
    if is_executable(&local) {
        Some(local)
    } else {
        find_on_path(name)
    }
}

fn is_executable(path: &Path) -> bool {
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::metadata(path).is_ok_and(|m| m.is_file() && m.permissions().mode() & 0o111 != 0)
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
}
