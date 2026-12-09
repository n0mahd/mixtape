//! Opening an address in the system browser, where passkeys work; never in this window.
//! Only a checked `https://` address, or one on this machine's loopback
//! (`http://127.0.0.1`), is handed to the system's own opener (`xdg-open` on Linux, `open`
//! on macOS) as one argument, with no shell; the child is waited for on its own thread so
//! it never lingers as a zombie.

use std::process::{Command, Stdio};

/// The address, if it may be opened: `https://` or `http://127.0.0.1` (with an optional
/// port and path), with a host, and no whitespace, control characters or quotes.
///
/// # Errors
/// Says why the address isn't opened.
pub fn checked(url: &str) -> Result<&str, String> {
    let refused = || "Only https or local addresses can be opened.".to_owned();
    let (loopback, after) = if let Some(after) = url.strip_prefix("https://") {
        (false, after)
    } else if let Some(after) = url.strip_prefix("http://") {
        (true, after)
    } else {
        return Err(refused());
    };
    let authority = after.split(['/', '?', '#']).next().unwrap_or("");
    let (host, port) = authority.split_once(':').unwrap_or((authority, ""));
    if host.is_empty() || authority.contains('@') || !port.bytes().all(|b| b.is_ascii_digit()) {
        return Err("That address has no valid host.".to_owned());
    }
    if loopback && host != "127.0.0.1" && !host.eq_ignore_ascii_case("localhost") {
        return Err(refused());
    }
    if url
        .chars()
        .any(|c| c.is_whitespace() || c.is_control() || matches!(c, '"' | '\'' | '`' | '\\'))
    {
        return Err("That address has invalid characters.".to_owned());
    }
    Ok(url)
}

#[cfg(target_os = "macos")]
const OPENER: (&str, &[&str]) = ("open", &[]);
#[cfg(windows)]
const OPENER: (&str, &[&str]) = ("rundll32", &["url.dll,FileProtocolHandler"]);
#[cfg(not(any(target_os = "macos", windows)))]
const OPENER: (&str, &[&str]) = ("xdg-open", &[]);

/// Opens a checked address in the system browser.
///
/// # Errors
/// When the address isn't one that opens from here, or the opener can't start.
pub fn open(url: &str) -> Result<(), String> {
    let url = checked(url)?;
    let (program, args) = OPENER;
    let mut child = Command::new(program)
        .args(args)
        .arg(url)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
        .map_err(|e| format!("Couldn't open the browser: {e}"))?;
    std::thread::spawn(move || {
        let _ = child.wait();
    });
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::checked;

    #[test]
    fn only_https_and_loopback_addresses_open() {
        for ok in [
            "https://hub.example.ts.net:7443",
            "https://hub.example.ts.net:7443/setup/0a1b2c",
            "http://127.0.0.1:4242/secret/",
            "http://127.0.0.1",
        ] {
            assert_eq!(checked(ok), Ok(ok), "{ok}");
        }
        for bad in [
            "http://hub.example.ts.net",
            "http://127.0.0.1.evil.example/",
            "http://127.0.0.1@evil.example/",
            "http://127.0.0.1:80@evil.example/",
            "https://hub.example:x/",
            "file:///etc/passwd",
            "javascript:alert(1)",
            "https://",
            "https://:443/",
            "https://user@evil.example/",
            "https://hub.example/ --new-window",
            "https://hub.example/\nx",
            "https://hub.example/\"x",
            "-https://hub.example/",
            "",
        ] {
            assert!(checked(bad).is_err(), "{bad}");
        }
    }
}
