//! Dynamic discovery of T3 Code's live stock UI origin from `~/.t3/userdata/server-runtime.json`.
//!
//! Only the `origin` field is read; any tokens or other metadata in `server-runtime.json`
//! are ignored and never logged. Changes to the file's modification time (or an upstream
//! connect error after T3 restarts on a new port) trigger an automatic reload.

use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, UdpSocket};
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::SystemTime;

use serde::Deserialize;

/// Default relative path from `$HOME` to T3 Code's runtime state file.
pub const RUNTIME_REL_PATH: &str = ".t3/userdata/server-runtime.json";

#[derive(Deserialize)]
struct ServerRuntime {
    origin: String,
}

#[derive(Debug)]
struct CachedOrigin {
    mtime: Option<SystemTime>,
    origin: String,
}

/// Resolves T3 Code's live stock UI origin, either from a fixed test override or dynamically
/// from `server-runtime.json`.
#[derive(Debug)]
pub struct UpstreamOrigin {
    /// Fixed origin override (used in tests).
    fixed: Option<String>,
    /// Path to `server-runtime.json`.
    runtime_path: PathBuf,
    /// Our own overlay port, so we refuse to proxy back into ourselves.
    self_port: u16,
    cache: Mutex<Option<CachedOrigin>>,
}

impl UpstreamOrigin {
    /// Reads T3 Code's stock UI origin dynamically from `home/.t3/userdata/server-runtime.json`.
    #[must_use]
    pub fn from_home(home: &Path, self_port: u16) -> Self {
        Self::from_runtime_path(home.join(RUNTIME_REL_PATH), self_port)
    }

    /// Reads T3 Code's stock UI origin dynamically from an explicit `server-runtime.json` path.
    #[must_use]
    pub fn from_runtime_path(runtime_path: PathBuf, self_port: u16) -> Self {
        Self {
            fixed: None,
            runtime_path,
            self_port,
            cache: Mutex::new(None),
        }
    }

    /// Uses a fixed upstream origin (for tests).
    #[must_use]
    pub fn fixed(origin: &str, self_port: u16) -> Self {
        Self {
            fixed: Some(origin.trim_end_matches('/').to_owned()),
            runtime_path: PathBuf::new(),
            self_port,
            cache: Mutex::new(None),
        }
    }

    /// Returns the current validated loopback or local-interface origin (re-reading
    /// `server-runtime.json` automatically when its `mtime` changes).
    ///
    /// # Errors
    /// If `server-runtime.json` is missing, malformed, or doesn't hold a valid loopback or
    /// local-interface origin.
    pub fn get(&self) -> Result<String, String> {
        if let Some(fixed) = &self.fixed {
            return Ok(fixed.clone());
        }
        let mtime = std::fs::metadata(&self.runtime_path)
            .ok()
            .and_then(|m| m.modified().ok());
        if let Ok(guard) = self.cache.lock()
            && let Some(cached) = guard.as_ref()
            && cached.mtime == mtime
            && mtime.is_some()
        {
            return Ok(cached.origin.clone());
        }
        self.reload()
    }

    /// Forces a fresh read of `server-runtime.json` (called after an upstream connect error
    /// when T3 Code may have restarted on a new port).
    ///
    /// # Errors
    /// If `server-runtime.json` is missing, malformed, or doesn't hold a valid loopback or
    /// local-interface origin.
    pub fn reload(&self) -> Result<String, String> {
        if let Some(fixed) = &self.fixed {
            return Ok(fixed.clone());
        }
        let mtime = std::fs::metadata(&self.runtime_path)
            .ok()
            .and_then(|m| m.modified().ok());
        let bytes = std::fs::read(&self.runtime_path).map_err(|_| {
            format!(
                "T3 Code doesn't appear to be running (missing {}).",
                self.runtime_path.display()
            )
        })?;
        // Never include the raw JSON file in errors so no unrelated fields are ever leaked.
        let parsed: ServerRuntime = serde_json::from_slice(&bytes)
            .map_err(|_| "T3 Code server-runtime.json is missing a valid origin.".to_owned())?;
        let normalized = validate_origin(&parsed.origin, self.self_port)?;
        if let Ok(mut guard) = self.cache.lock() {
            *guard = Some(CachedOrigin {
                mtime,
                origin: normalized.clone(),
            });
        }
        Ok(normalized)
    }
}

fn is_disallowed_ip(ip: IpAddr) -> bool {
    if ip.is_unspecified() || ip.is_multicast() {
        return true;
    }
    match ip {
        IpAddr::V4(v4) => v4.is_broadcast(),
        IpAddr::V6(v6) => v6
            .to_ipv4_mapped()
            .is_some_and(|v4| v4.is_unspecified() || v4.is_multicast() || v4.is_broadcast()),
    }
}

/// Returns `true` if `ip` is a concrete unicast address assigned to a local network interface
/// on this host, checked via an ephemeral `UdpSocket::bind((ip, 0))` with zero `unsafe`.
///
/// Unspecified (`0.0.0.0`, `::`), multicast, and broadcast addresses are rejected before
/// attempting to bind because the OS permits binding wildcard/broadcast sockets.
#[must_use]
pub fn is_local_interface_ip(ip: IpAddr) -> bool {
    if is_disallowed_ip(ip) {
        return false;
    }
    UdpSocket::bind((ip, 0)).is_ok()
}

/// Validates that `raw` is a clean `http://` origin pointing to loopback (`localhost`,
/// `127.0.0.0/8`, `[::1]`) or an explicit IP literal assigned to a local network interface on
/// this host (e.g., Tailscale or LAN exposure mode), with an explicit non-zero port that isn't
/// `self_port` (preventing SSRF, DNS rebinding, and proxy loops).
///
/// # Errors
/// If the origin is not a valid loopback or local-interface URL, or points back at the overlay
/// itself.
pub fn validate_origin(raw: &str, self_port: u16) -> Result<String, String> {
    validate_origin_with(raw, self_port, is_local_interface_ip)
}

fn validate_origin_with<F>(raw: &str, self_port: u16, is_local: F) -> Result<String, String>
where
    F: FnOnce(IpAddr) -> bool,
{
    const ADDR_ERR: &str = "T3 Code upstream origin must be a loopback or local interface address.";

    let trimmed = raw.trim().trim_end_matches('/');
    let Some(rest) = trimmed.strip_prefix("http://") else {
        return Err(
            "T3 Code upstream origin must use http:// on loopback or a local interface.".to_owned(),
        );
    };
    if rest.contains(['/', '?', '#', '@', '\\']) || rest.chars().any(char::is_whitespace) {
        return Err("T3 Code upstream origin must be a bare host:port.".to_owned());
    }

    let (parsed_ip, canonical_host, port_str) = if let Some(v6) = rest.strip_prefix('[') {
        let Some((h, tail)) = v6.split_once("]:") else {
            return Err("T3 Code upstream IPv6 origin must include a port.".to_owned());
        };
        let ip: Ipv6Addr = h.parse().map_err(|_| ADDR_ERR.to_owned())?;
        let ip = IpAddr::V6(ip);
        if is_disallowed_ip(ip) {
            return Err(ADDR_ERR.to_owned());
        }
        (Some(ip), format!("[{ip}]"), tail)
    } else {
        let Some((h, p)) = rest.rsplit_once(':') else {
            return Err("T3 Code upstream origin must include a port.".to_owned());
        };
        let host_lower = h.to_ascii_lowercase();
        if host_lower == "localhost" {
            // Normalize `localhost` to `127.0.0.1` so we always connect on IPv4 loopback cleanly.
            (None, "127.0.0.1".to_owned(), p)
        } else {
            let ip: Ipv4Addr = host_lower.parse().map_err(|_| ADDR_ERR.to_owned())?;
            let ip = IpAddr::V4(ip);
            if is_disallowed_ip(ip) {
                return Err(ADDR_ERR.to_owned());
            }
            (Some(ip), ip.to_string(), p)
        }
    };

    let port: u16 = port_str
        .parse()
        .ok()
        .filter(|&p| p > 0)
        .ok_or_else(|| "T3 Code upstream origin has an invalid port.".to_owned())?;
    if self_port != 0 && port == self_port {
        return Err(
            "T3 Code upstream origin points to the Mixtape overlay port itself.".to_owned(),
        );
    }

    if let Some(ip) = parsed_ip
        && !ip.is_loopback()
        && !is_local(ip)
    {
        return Err(ADDR_ERR.to_owned());
    }

    Ok(format!("http://{canonical_host}:{port}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_loopback_and_rejects_ssrf_and_self_loop() {
        assert_eq!(
            validate_origin("http://127.0.0.1:3773/", 47391).unwrap(),
            "http://127.0.0.1:3773"
        );
        assert_eq!(
            validate_origin("http://127.0.0.2:3773", 47391).unwrap(),
            "http://127.0.0.2:3773"
        );
        assert_eq!(
            validate_origin("http://localhost:3773", 47391).unwrap(),
            "http://127.0.0.1:3773"
        );
        assert_eq!(
            validate_origin("http://LOCALHOST:3773", 47391).unwrap(),
            "http://127.0.0.1:3773"
        );
        assert_eq!(
            validate_origin("http://[::1]:3773", 47391).unwrap(),
            "http://[::1]:3773"
        );
        for bad in [
            "http://127.0.0.1:47391",
            "http://example.com:3773",
            "http://localhost.localdomain:3773",
            "https://127.0.0.1:3773",
            "http://127.0.0.1:0",
            "http://127.0.0.1:3773/extra",
            "http://user@127.0.0.1:3773",
            "http://127.0.0.1:3773?q=1",
            "http://127.0.0.1:3773#frag",
            "http://198.51.100.1:3773",
            "http://203.0.113.5:3773",
            "http://0.0.0.0:3773",
            "http://[::]:3773",
            "http://[::ffff:0.0.0.0]:3773",
            "http://224.0.0.1:3773",
            "http://[ff02::1]:3773",
            "http://255.255.255.255:3773",
            "http://[127.0.0.1]:3773",
            "http://[fe80::1%eth0]:3773",
        ] {
            assert!(validate_origin(bad, 47391).is_err(), "{bad}");
        }
    }

    #[test]
    fn is_local_interface_ip_accepts_loopback_and_rejects_remote_and_wildcard() {
        assert!(is_local_interface_ip(IpAddr::V4(Ipv4Addr::LOCALHOST)));
        for ip in [
            "198.51.100.1",
            "203.0.113.5",
            "0.0.0.0",
            "::",
            "::ffff:0.0.0.0",
            "224.0.0.1",
            "ff02::1",
            "255.255.255.255",
        ] {
            let parsed: IpAddr = ip.parse().unwrap();
            assert!(!is_local_interface_ip(parsed), "{ip} must not be local");
        }
    }

    #[test]
    fn allows_local_interface_ip_only_when_assigned_to_this_host() {
        let local_v4 = IpAddr::V4(Ipv4Addr::new(100, 64, 1, 2));
        let local_v6: IpAddr = "fd7a:115c:a1e0::1".parse().unwrap();

        assert_eq!(
            validate_origin_with("http://100.64.1.2:3773/", 47391, |ip| ip == local_v4).unwrap(),
            "http://100.64.1.2:3773"
        );
        let err = validate_origin_with("http://100.64.1.2:3773", 47391, |_| false).unwrap_err();
        assert!(err.contains("loopback or local interface"), "{err}");

        assert_eq!(
            validate_origin_with("http://[fd7a:115c:a1e0::1]:3773", 47391, |ip| ip
                == local_v6)
            .unwrap(),
            "http://[fd7a:115c:a1e0::1]:3773"
        );
        assert!(validate_origin_with("http://[fd7a:115c:a1e0::1]:3773", 47391, |_| false).is_err());

        // Even if the predicate always returned true, wildcard/multicast/broadcast, DNS
        // hostnames, and our own overlay port remain strictly rejected.
        for bad in [
            "http://0.0.0.0:3773",
            "http://[::]:3773",
            "http://[::ffff:0.0.0.0]:3773",
            "http://224.0.0.1:3773",
            "http://[ff02::1]:3773",
            "http://255.255.255.255:3773",
            "http://example.com:3773",
            "http://100.64.1.2:47391",
        ] {
            assert!(
                validate_origin_with(bad, 47391, |_| true).is_err(),
                "{bad} must stay rejected"
            );
        }
    }

    #[test]
    fn reloads_runtime_json_without_leaking_other_fields() {
        let tmp = tempfile::tempdir().unwrap();
        let file = tmp.path().join("server-runtime.json");
        std::fs::write(
            &file,
            r#"{"origin":"http://127.0.0.1:3773","secretToken":"super-secret-value"}"#,
        )
        .unwrap();
        let upstream = UpstreamOrigin::from_runtime_path(file.clone(), 47391);
        assert_eq!(upstream.get().unwrap(), "http://127.0.0.1:3773");

        // Update file to a new port and reload.
        std::fs::write(&file, r#"{"origin":"http://127.0.0.1:4999"}"#).unwrap();
        assert_eq!(upstream.reload().unwrap(), "http://127.0.0.1:4999");

        // Corrupt JSON never leaks raw contents in the error.
        std::fs::write(&file, r#"{"secret":"do-not-leak""#).unwrap();
        let err = upstream.reload().unwrap_err();
        assert!(!err.contains("do-not-leak"), "{err}");
    }
}
