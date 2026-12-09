//! OS biometric / local user-verification gate for native desktop passkeys.
//!
//! Always fails closed: if the user cancels, denies, times out, or no OS verification
//! mechanism is available, [`UserVerifier::verify_user`] returns an `Err` and the caller
//! must refuse to create or sign with any passkey.

use std::fmt;
#[cfg(any(target_os = "linux", target_os = "macos", target_os = "windows"))]
use std::time::Duration;

#[cfg(any(target_os = "linux", target_os = "macos", target_os = "windows"))]
const VERIFY_TIMEOUT: Duration = Duration::from_secs(60);

/// Why OS user verification did not succeed.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum VerifyError {
    /// The user dismissed, cancelled, or let the OS prompt time out.
    Cancelled,
    /// Verification failed or was denied by the OS.
    Denied(String),
    /// No supported OS user-verification mechanism is available.
    Unavailable(String),
}

impl fmt::Display for VerifyError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Cancelled => f.write_str("User verification was cancelled."),
            Self::Denied(msg) => write!(f, "User verification failed: {msg}"),
            Self::Unavailable(msg) => write!(f, "OS user verification is unavailable: {msg}"),
        }
    }
}

impl std::error::Error for VerifyError {}

/// Abstraction over the OS biometric / local user-verification prompt so tests can inject
/// deterministic fakes without popping real system dialogs.
pub trait UserVerifier: fmt::Debug + Send + Sync {
    /// Prompts the local user to verify their presence and identity before a passkey
    /// operation proceeds.
    ///
    /// # Errors
    /// Returns [`VerifyError::Cancelled`], [`VerifyError::Denied`], or
    /// [`VerifyError::Unavailable`]. Implementations must fail closed.
    fn verify_user(&self, reason: &str) -> Result<(), VerifyError>;
}

/// Prompts the current OS user using the platform's native verification gate.
///
/// # Errors
/// See [`UserVerifier::verify_user`].
pub fn verify_user(reason: &str) -> Result<(), VerifyError> {
    OsUserVerifier.verify_user(reason)
}

/// Default production [`UserVerifier`] backed by the host OS.
#[derive(Clone, Copy, Debug, Default)]
pub struct OsUserVerifier;

impl UserVerifier for OsUserVerifier {
    fn verify_user(&self, reason: &str) -> Result<(), VerifyError> {
        let clean = sanitize_reason(reason);
        platform_verify(&clean)
    }
}

/// Sanitizes a human-readable verification prompt (no control chars, bounded length).
#[must_use]
pub fn sanitize_reason(reason: &str) -> String {
    let cleaned: String = reason
        .trim()
        .chars()
        .filter(|c| !c.is_control())
        .take(160)
        .collect();
    if cleaned.is_empty() {
        "Verify your identity for Mixtape".to_owned()
    } else {
        cleaned
    }
}

#[cfg(target_os = "linux")]
fn platform_verify(_reason: &str) -> Result<(), VerifyError> {
    use crate::process;

    // 1. If fprintd is installed and the current user has enrolled fingerprints, try
    //    fingerprint verification first; fall back to the desktop Polkit GUI agent if
    //    fingerprint verification fails (for example, closed laptop lid) unless it timed out.
    if let Some(verify_bin) = find_linux_tool("fprintd-verify")
        && linux_has_enrolled_fingerprint()
    {
        let out = process::run(&verify_bin, &[], VERIFY_TIMEOUT, &[]);
        if out.ok && out.text.contains("verify-match") {
            return Ok(());
        }
        if out.text.contains("Stopped after") {
            return Err(VerifyError::Cancelled);
        }
    }

    // 2. Desktop Polkit authentication agent (`org.freedesktop.policykit.exec` uses
    //    `auth_admin` without caching, so each passkey operation triggers a fresh OS
    //    biometric/password prompt via the desktop agent).
    let Some(pkcheck) = find_linux_tool("pkcheck") else {
        return Err(VerifyError::Unavailable(
            "pkcheck is not installed; install polkit to use desktop passkeys.".to_owned(),
        ));
    };
    let pid = std::process::id().to_string();
    let out = process::run(
        &pkcheck,
        &[
            "--action-id",
            "org.freedesktop.policykit.exec",
            "--process",
            &pid,
            "--allow-user-interaction",
        ],
        VERIFY_TIMEOUT,
        &[],
    );
    interpret_pkcheck_output(&out)
}

#[cfg(target_os = "linux")]
fn find_linux_tool(name: &str) -> Option<std::path::PathBuf> {
    let usr = std::path::PathBuf::from("/usr/bin").join(name);
    if usr.is_file() {
        return Some(usr);
    }
    crate::process::find_on_path(name)
}

#[cfg(target_os = "linux")]
fn linux_has_enrolled_fingerprint() -> bool {
    let Some(list_bin) = find_linux_tool("fprintd-list") else {
        return false;
    };
    let Some(user) = current_linux_user() else {
        return false;
    };
    let out = crate::process::run(&list_bin, &[&user], Duration::from_secs(3), &[]);
    out.ok && parse_fprintd_list_has_fingers(&out.text)
}

#[cfg(target_os = "linux")]
fn current_linux_user() -> Option<String> {
    let raw = std::env::var("USER")
        .ok()
        .or_else(|| std::env::var("LOGNAME").ok())?;
    let trimmed = raw.trim();
    let valid = !trimmed.is_empty()
        && trimmed.len() <= 64
        && trimmed
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-' | b'.'));
    valid.then(|| trimmed.to_owned())
}

#[cfg(any(target_os = "linux", test))]
fn parse_fprintd_list_has_fingers(output: &str) -> bool {
    if output.contains("has no fingers enrolled") || output.contains("No devices available") {
        return false;
    }
    output
        .lines()
        .any(|line| line.trim_start().starts_with("- "))
}

#[cfg(any(target_os = "linux", test))]
fn interpret_pkcheck_output(out: &crate::process::RunOutput) -> Result<(), VerifyError> {
    if out.ok {
        return Ok(());
    }
    let lower = out.text.to_ascii_lowercase();
    if lower.contains("dismissed") || lower.contains("cancelled") || lower.contains("stopped after")
    {
        return Err(VerifyError::Cancelled);
    }
    if lower.contains("no authentication agent") || lower.contains("couldn't start") {
        return Err(VerifyError::Unavailable(
            "No desktop authentication agent is running.".to_owned(),
        ));
    }
    Err(VerifyError::Denied(
        "Desktop authentication was not authorized.".to_owned(),
    ))
}

#[cfg(target_os = "macos")]
fn platform_verify(reason: &str) -> Result<(), VerifyError> {
    use std::io::Read as _;
    use std::process::{Command, Stdio};
    use std::time::Instant;

    // Pass reason via environment variable rather than interpolating into JS source.
    const JXA: &str = r"
ObjC.import('Foundation');
ObjC.import('LocalAuthentication');
var env = $.NSProcessInfo.processInfo.environment;
var rawReason = env.objectForKey('MIXTAPE_UV_REASON');
var reason = rawReason ? ObjC.unwrap(rawReason) : 'Verify your identity for Mixtape';
var ctx = $.LAContext.alloc.init;
var policy = 2; // LAPolicyDeviceOwnerAuthentication (Touch ID / Watch / passcode)
var errPtr = Ref();
if (!ctx.canEvaluatePolicyError(policy, errPtr)) {
  'unavailable';
} else {
  var done = false;
  var ok = false;
  var errCode = 0;
  ctx.evaluatePolicyLocalizedReasonReply(policy, reason, function(success, err) {
    ok = !!success;
    if (!ok && err) {
      try { errCode = Number(err.code); } catch (e) {}
    }
    done = true;
  });
  var runLoop = $.NSRunLoop.currentRunLoop;
  var deadline = Date.now() + 55000;
  while (!done && Date.now() < deadline) {
    runLoop.runUntilDate($.NSDate.dateWithTimeIntervalSinceNow(0.05));
  }
  if (!done) {
    'timeout';
  } else if (ok) {
    'ok';
  } else if (errCode === -2 || errCode === -4 || errCode === -9) {
    'cancelled';
  } else {
    'denied:' + errCode;
  }
}
";

    let mut child = Command::new("/usr/bin/osascript")
        .args(["-l", "JavaScript", "-e", JXA])
        .env("MIXTAPE_UV_REASON", reason)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| VerifyError::Unavailable(format!("Couldn't start osascript: {e}")))?;

    let mut stdout = child.stdout.take();
    let reader = std::thread::spawn(move || {
        let mut buf = Vec::new();
        if let Some(ref mut pipe) = stdout {
            let _ = pipe.take(4096).read_to_end(&mut buf);
        }
        String::from_utf8_lossy(&buf).into_owned()
    });

    let started = Instant::now();
    let status = loop {
        match child.try_wait() {
            Ok(Some(s)) => break Some(s),
            Ok(None) if started.elapsed() > VERIFY_TIMEOUT => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(50)),
            Err(_) => break None,
        }
    };
    let output = reader.join().unwrap_or_default();
    if status.is_none() {
        return Err(VerifyError::Cancelled);
    }
    if !status.is_some_and(|s| s.success()) {
        return Err(VerifyError::Denied(
            "macOS LocalAuthentication did not succeed.".to_owned(),
        ));
    }
    interpret_macos_jxa_output(output.trim())
}

#[cfg(any(target_os = "macos", test))]
fn interpret_macos_jxa_output(trimmed: &str) -> Result<(), VerifyError> {
    match trimmed {
        "ok" => Ok(()),
        "cancelled" | "timeout" => Err(VerifyError::Cancelled),
        "unavailable" => Err(VerifyError::Unavailable(
            "Touch ID and device passcode authentication are unavailable.".to_owned(),
        )),
        other => Err(VerifyError::Denied(format!(
            "LocalAuthentication rejected ({other})."
        ))),
    }
}

#[cfg(target_os = "windows")]
fn platform_verify(reason: &str) -> Result<(), VerifyError> {
    use std::io::Read as _;
    use std::process::{Command, Stdio};
    use std::time::Instant;

    const PS: &str = r"
Add-Type -AssemblyName System.Runtime.WindowsRuntime
$null = [Windows.Security.Credentials.UI.UserConsentVerifier,Windows.Security.Credentials.UI,ContentType=WindowsRuntime]
$asTaskGeneric = ([System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object { $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation`1' })[0]
$reason = if ($env:MIXTAPE_UV_REASON) { $env:MIXTAPE_UV_REASON } else { 'Verify your identity for Mixtape' }
$op = [Windows.Security.Credentials.UI.UserConsentVerifier]::RequestVerificationAsync($reason)
$task = $asTaskGeneric.MakeGenericMethod([Windows.Security.Credentials.UI.UserConsentVerificationResult]).Invoke($null, @($op))
$task.Wait()
Write-Output $task.Result.ToString()
";

    let mut child = Command::new("powershell.exe")
        .args(["-NoProfile", "-NonInteractive", "-Command", PS])
        .env("MIXTAPE_UV_REASON", reason)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| VerifyError::Unavailable(format!("Couldn't start Windows Hello: {e}")))?;

    let mut stdout = child.stdout.take();
    let reader = std::thread::spawn(move || {
        let mut buf = Vec::new();
        if let Some(ref mut pipe) = stdout {
            let _ = pipe.take(4096).read_to_end(&mut buf);
        }
        String::from_utf8_lossy(&buf).into_owned()
    });

    let started = Instant::now();
    let status = loop {
        match child.try_wait() {
            Ok(Some(s)) => break Some(s),
            Ok(None) if started.elapsed() > VERIFY_TIMEOUT => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(50)),
            Err(_) => break None,
        }
    };
    let output = reader.join().unwrap_or_default();
    if status.is_none() {
        return Err(VerifyError::Cancelled);
    }
    if !status.is_some_and(|s| s.success()) {
        return Err(VerifyError::Denied(
            "Windows Hello verification failed.".to_owned(),
        ));
    }
    interpret_windows_hello_output(output.trim())
}

#[cfg(any(target_os = "windows", test))]
fn interpret_windows_hello_output(trimmed: &str) -> Result<(), VerifyError> {
    match trimmed {
        "Verified" => Ok(()),
        "Canceled" => Err(VerifyError::Cancelled),
        "DeviceNotPresent" | "NotConfiguredForUser" | "DisabledByPolicy" => Err(
            VerifyError::Unavailable(format!("Windows Hello unavailable ({trimmed}).")),
        ),
        other => Err(VerifyError::Denied(format!(
            "Windows Hello did not verify ({other})."
        ))),
    }
}

#[cfg(not(any(target_os = "linux", target_os = "macos", target_os = "windows")))]
fn platform_verify(_reason: &str) -> Result<(), VerifyError> {
    Err(VerifyError::Unavailable(
        "OS user verification is not supported on this platform.".to_owned(),
    ))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::process::RunOutput;

    #[test]
    fn sanitize_reason_strips_controls_and_caps_length() {
        assert_eq!(sanitize_reason("   "), "Verify your identity for Mixtape");
        assert_eq!(
            sanitize_reason("Sign in\n\r\t to hub.example.ts.net"),
            "Sign in to hub.example.ts.net"
        );
        let long = "a".repeat(300);
        assert_eq!(sanitize_reason(&long).len(), 160);
    }

    #[test]
    fn fprintd_list_parser_detects_enrolled_fingers() {
        assert!(parse_fprintd_list_has_fingers(
            "found 1 devices\nDevice at /net/reactivated/Fprint/Device/0\nUsing device\nFingerprints for user alice:\n - right-index-finger\n"
        ));
        assert!(!parse_fprintd_list_has_fingers(
            "User alice has no fingers enrolled for Goodix."
        ));
        assert!(!parse_fprintd_list_has_fingers("No devices available"));
    }

    #[test]
    fn pkcheck_output_fails_closed_on_cancel_deny_or_missing_agent() {
        assert_eq!(
            interpret_pkcheck_output(&RunOutput {
                ok: true,
                code: Some(0),
                text: String::new(),
            }),
            Ok(())
        );
        assert_eq!(
            interpret_pkcheck_output(&RunOutput {
                ok: false,
                code: Some(1),
                text: "polkit.dismissed=true\nNot authorized.".to_owned(),
            }),
            Err(VerifyError::Cancelled)
        );
        assert_eq!(
            interpret_pkcheck_output(&RunOutput {
                ok: false,
                code: None,
                text: "Stopped after 60 seconds.".to_owned(),
            }),
            Err(VerifyError::Cancelled)
        );
        assert!(matches!(
            interpret_pkcheck_output(&RunOutput {
                ok: false,
                code: Some(127),
                text: "No authentication agent found".to_owned(),
            }),
            Err(VerifyError::Unavailable(_))
        ));
        assert!(matches!(
            interpret_pkcheck_output(&RunOutput {
                ok: false,
                code: Some(1),
                text: "Not authorized.".to_owned(),
            }),
            Err(VerifyError::Denied(_))
        ));
    }

    #[test]
    fn macos_and_windows_parsers_fail_closed() {
        assert_eq!(interpret_macos_jxa_output("ok"), Ok(()));
        assert_eq!(
            interpret_macos_jxa_output("cancelled"),
            Err(VerifyError::Cancelled)
        );
        assert_eq!(
            interpret_macos_jxa_output("timeout"),
            Err(VerifyError::Cancelled)
        );
        assert!(matches!(
            interpret_macos_jxa_output("unavailable"),
            Err(VerifyError::Unavailable(_))
        ));
        assert!(matches!(
            interpret_macos_jxa_output("denied:-1"),
            Err(VerifyError::Denied(_))
        ));
        assert!(matches!(
            interpret_macos_jxa_output(""),
            Err(VerifyError::Denied(_))
        ));

        assert_eq!(interpret_windows_hello_output("Verified"), Ok(()));
        assert_eq!(
            interpret_windows_hello_output("Canceled"),
            Err(VerifyError::Cancelled)
        );
        assert!(matches!(
            interpret_windows_hello_output("NotConfiguredForUser"),
            Err(VerifyError::Unavailable(_))
        ));
        assert!(matches!(
            interpret_windows_hello_output("RetriesExhausted"),
            Err(VerifyError::Denied(_))
        ));
    }
}
