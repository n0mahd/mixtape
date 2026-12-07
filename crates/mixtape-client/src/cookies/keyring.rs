//! A Chromium browser's Safe Storage password, from the OS keyring: the macOS Keychain
//! (`/usr/bin/security`) or, on Linux, the Secret Service (`secret-tool`) with a KDE
//! `KWallet` fallback (`kwallet-query`). The password is read from the tool's output
//! straight into zeroed memory and handed on as a [`Secret`]; only the AES key derived
//! from it is kept, in the daemon's memory.

use std::io::Read as _;
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use mixtape_core::cookies::KeyringIssue;
use mixtape_keystore::Secret;
use zeroize::Zeroizing;

use super::discover::{Keyring, Os};

/// How long a keyring tool may take (an unlock prompt left open, say).
const TIMEOUT: Duration = Duration::from_secs(10);

/// Result of invoking one external keyring CLI tool.
enum ToolResult {
    Found(Secret<String>),
    NotInstalled,
    EmptyOrFailed,
}

/// What looking up a browser's Safe Storage password produced.
#[allow(missing_debug_implementations, reason = "holds a keyring password")]
pub enum Lookup {
    Found(Secret<String>),
    Issue(KeyringIssue),
}

/// Runs `cmd` and returns its trimmed stdout as a secret, distinguishing a missing
/// binary (`NotInstalled`) from a failed, empty, or timed-out lookup. Stderr is dropped.
fn secret_from(mut cmd: Command) -> ToolResult {
    let mut child = match cmd
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
    {
        Ok(c) => c,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return ToolResult::NotInstalled,
        Err(_) => return ToolResult::EmptyOrFailed,
    };
    let mut out = Zeroizing::new(Vec::with_capacity(256));
    let Some(mut stdout) = child.stdout.take() else {
        return ToolResult::EmptyOrFailed;
    };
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
    let Ok(read) = reader.join() else {
        return ToolResult::EmptyOrFailed;
    };
    out.extend_from_slice(&read);
    drop(read);
    if !status.is_some_and(|s| s.success()) {
        return ToolResult::EmptyOrFailed;
    }
    let Ok(text) = std::str::from_utf8(&out) else {
        return ToolResult::EmptyOrFailed;
    };
    let trimmed = text.trim_end_matches(['\n', '\r']);
    if trimmed.is_empty() {
        return ToolResult::EmptyOrFailed;
    }
    ToolResult::Found(Secret::new(trimmed.to_owned()))
}

/// Looks up the Safe Storage password for `keyring` on `os`, returning either the secret
/// or a typed reason why it wasn't available.
#[must_use]
pub fn lookup(keyring: &Keyring, os: Os) -> Lookup {
    match os {
        Os::MacOs => {
            for &(service, account) in keyring.macos {
                let mut cmd = Command::new("/usr/bin/security");
                cmd.args(["find-generic-password", "-w", "-s", service, "-a", account]);
                if let ToolResult::Found(secret) = secret_from(cmd) {
                    return Lookup::Found(secret);
                }
            }
            Lookup::Issue(KeyringIssue::KeychainDenied)
        }
        Os::Linux => {
            let mut any_tool = false;
            for &app in keyring.linux_apps {
                let mut cmd = Command::new("secret-tool");
                cmd.args(["lookup", "application", app]);
                match secret_from(cmd) {
                    ToolResult::Found(secret) => return Lookup::Found(secret),
                    ToolResult::EmptyOrFailed => any_tool = true,
                    ToolResult::NotInstalled => break,
                }
            }
            for &(folder, entry) in keyring.kwallet {
                let mut cmd = Command::new("kwallet-query");
                cmd.args(["-r", entry, "-f", folder, "kdewallet"]);
                match secret_from(cmd) {
                    ToolResult::Found(secret) => return Lookup::Found(secret),
                    ToolResult::EmptyOrFailed => any_tool = true,
                    ToolResult::NotInstalled => break,
                }
            }
            if any_tool || (keyring.linux_apps.is_empty() && keyring.kwallet.is_empty()) {
                Lookup::Issue(KeyringIssue::Unavailable)
            } else {
                Lookup::Issue(KeyringIssue::ToolMissing)
            }
        }
    }
}

/// Short human guidance for a [`KeyringIssue`].
#[must_use]
pub const fn hint(issue: KeyringIssue) -> &'static str {
    match issue {
        KeyringIssue::ToolMissing => {
            "install libsecret (secret-tool) or kwallet-query so mixtaped can read Chromium's Safe Storage key"
        }
        KeyringIssue::Unavailable => {
            "unlock your login keyring and open the browser once so its Safe Storage key is available"
        }
        KeyringIssue::KeychainDenied => {
            "run `mixtaped cookies doctor` while unlocked and choose Allow (not Always Allow) on the macOS Keychain prompt"
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_tool_that_fails_or_says_nothing_gives_no_password() {
        assert!(matches!(
            secret_from(Command::new("false")),
            ToolResult::EmptyOrFailed
        ));
        assert!(matches!(
            secret_from(Command::new("true")),
            ToolResult::EmptyOrFailed
        ));
        let mut c = Command::new("printf");
        c.arg("not-a-real-password\n");
        let ToolResult::Found(s) = secret_from(c) else {
            panic!("expected secret from printf");
        };
        assert_eq!(s.expose(), "not-a-real-password");
        assert!(matches!(
            secret_from(Command::new("/nonexistent/tool")),
            ToolResult::NotInstalled
        ));
    }

    #[test]
    fn ardia_keyring_falls_back_to_chromium_on_linux_and_macos() {
        let kr = super::super::discover::keyring(mixtape_core::cookies::Browser::Ardia)
            .expect("Ardia uses Chromium Safe Storage");
        assert_eq!(kr.linux_apps, &["ardia", "chromium"]);
        assert_eq!(kr.macos[0], ("Ardia Safe Storage", "Ardia"));
        assert_eq!(kr.macos[1], ("Chromium Safe Storage", "Chromium"));
        assert_eq!(kr.kwallet[0], ("Ardia Keys", "Ardia Safe Storage"));
        assert_eq!(kr.kwallet[1], ("Chromium Keys", "Chromium Safe Storage"));
    }
}
