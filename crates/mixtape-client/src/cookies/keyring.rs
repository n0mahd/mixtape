//! A Chromium browser's Safe Storage password, from the OS keyring: the macOS Keychain
//! (`/usr/bin/security`) or, on Linux, the Secret Service (`secret-tool`, when installed).
//! The password is read from the tool's output straight into zeroed memory and handed on
//! as a [`Secret`]; only the AES key derived from it is kept, in the daemon's memory.

use std::io::Read as _;
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use mixtape_keystore::Secret;
use zeroize::Zeroizing;

use super::discover::{Keyring, Os};

/// How long a keyring tool may take (an unlock prompt left open, say).
const TIMEOUT: Duration = Duration::from_secs(10);

/// Runs `cmd` and answers its trimmed standard output as a secret, or None when it
/// failed, printed nothing or took too long. Its standard error is dropped.
fn secret_from(mut cmd: Command) -> Option<Secret<String>> {
    let mut child = cmd
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .ok()?;
    let mut out = Zeroizing::new(Vec::with_capacity(256));
    let mut stdout = child.stdout.take()?;
    let reader = std::thread::spawn(move || {
        let mut buf = Zeroizing::new(Vec::with_capacity(256));
        let _ = (&mut stdout).take(4096).read_to_end(&mut buf);
        buf
    });
    let started = Instant::now();
    let status = loop {
        match child.try_wait() {
            Ok(Some(s)) => break Some(s),
            Ok(None) if started.elapsed() < TIMEOUT => {
                std::thread::sleep(Duration::from_millis(20));
            }
            _ => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
        }
    };
    let read = reader.join().ok()?;
    out.extend_from_slice(&read);
    drop(read);
    if !status.is_some_and(|s| s.success()) {
        return None;
    }
    let text = std::str::from_utf8(&out).ok()?;
    let trimmed = text.trim_end_matches(['\n', '\r']);
    if trimmed.is_empty() {
        return None;
    }
    Some(Secret::new(trimmed.to_owned()))
}

/// The Safe Storage password for `keyring` on `os`, or None when the keyring has none
/// for it, its tool isn't there, or the keyring stayed locked.
#[must_use]
pub fn password(keyring: &Keyring, os: Os) -> Option<Secret<String>> {
    match os {
        Os::MacOs => {
            let mut cmd = Command::new("/usr/bin/security");
            cmd.args([
                "find-generic-password",
                "-w",
                "-s",
                keyring.service,
                "-a",
                keyring.account,
            ]);
            secret_from(cmd)
        }
        Os::Linux => {
            for &app in keyring.linux_apps {
                let mut cmd = Command::new("secret-tool");
                cmd.args(["lookup", "application", app]);
                if let Some(secret) = secret_from(cmd) {
                    return Some(secret);
                }
            }
            None
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_tool_that_fails_or_says_nothing_gives_no_password() {
        assert!(secret_from(Command::new("false")).is_none());
        assert!(secret_from(Command::new("true")).is_none());
        let mut c = Command::new("printf");
        c.arg("not-a-real-password\n");
        let s = secret_from(c).unwrap();
        assert_eq!(s.expose(), "not-a-real-password");
        assert!(secret_from(Command::new("/nonexistent/tool")).is_none());
    }

    #[test]
    fn ardia_linux_keyring_falls_back_to_chromium() {
        let kr = super::super::discover::keyring(mixtape_core::cookies::Browser::Ardia)
            .expect("Ardia uses Chromium Safe Storage");
        assert_eq!(kr.linux_apps, &["ardia", "chromium"]);
    }
}
