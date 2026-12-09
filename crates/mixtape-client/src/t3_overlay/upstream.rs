//! Dynamic discovery of T3 Code's live stock UI origin from `~/.t3/userdata/server-runtime.json`.
//!
//! Only the `origin` field is read; any tokens or other metadata in `server-runtime.json`
//! are ignored and never logged. Changes to the file's modification time (or an upstream
//! connect error after T3 restarts on a new port) trigger an automatic reload.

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

    /// Returns the current validated loopback origin (re-reading `server-runtime.json`
    /// automatically when its `mtime` changes).
    ///
    /// # Errors
    /// If `server-runtime.json` is missing, malformed, or doesn't hold a valid loopback origin.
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
    /// If `server-runtime.json` is missing, malformed, or doesn't hold a valid loopback origin.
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
        let normalized = validate_loopback_origin(&parsed.origin, self.self_port)?;
        if let Ok(mut guard) = self.cache.lock() {
            *guard = Some(CachedOrigin {
                mtime,
                origin: normalized.clone(),
            });
        }
        Ok(normalized)
    }
}

/// Validates that `raw` is a clean `http://` loopback origin (`127.0.0.1`, `localhost`, or `[::1]`)
/// with an explicit non-zero port that isn't `self_port` (preventing SSRF and proxy loops).
///
/// # Errors
/// If the origin is not a valid loopback URL or points back at the overlay itself.
pub fn validate_loopback_origin(raw: &str, self_port: u16) -> Result<String, String> {
    let trimmed = raw.trim().trim_end_matches('/');
    let Some(rest) = trimmed.strip_prefix("http://") else {
        return Err("T3 Code upstream origin must use http:// on loopback.".to_owned());
    };
    if rest.contains(['/', '?', '#', '@', '\\']) || rest.chars().any(char::is_whitespace) {
        return Err("T3 Code upstream origin must be a bare host:port.".to_owned());
    }
    let (host, port_str) = if let Some(v6) = rest.strip_prefix('[') {
        let Some((h, tail)) = v6.split_once("]:") else {
            return Err("T3 Code upstream IPv6 origin must include a port.".to_owned());
        };
        (format!("[{h}]"), tail)
    } else {
        let Some((h, p)) = rest.rsplit_once(':') else {
            return Err("T3 Code upstream origin must include a port.".to_owned());
        };
        (h.to_ascii_lowercase(), p)
    };
    let is_loopback = matches!(host.as_str(), "127.0.0.1" | "localhost" | "[::1]");
    if !is_loopback {
        return Err("T3 Code upstream origin must be a loopback address.".to_owned());
    }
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
    // Normalize `localhost` to `127.0.0.1` so we always connect on IPv4 loopback cleanly.
    let canonical_host = if host == "localhost" {
        "127.0.0.1"
    } else {
        host.as_str()
    };
    Ok(format!("http://{canonical_host}:{port}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_loopback_and_rejects_ssrf_and_self_loop() {
        assert_eq!(
            validate_loopback_origin("http://127.0.0.1:3773/", 47391).unwrap(),
            "http://127.0.0.1:3773"
        );
        assert_eq!(
            validate_loopback_origin("http://localhost:3773", 47391).unwrap(),
            "http://127.0.0.1:3773"
        );
        assert_eq!(
            validate_loopback_origin("http://[::1]:3773", 47391).unwrap(),
            "http://[::1]:3773"
        );
        for bad in [
            "http://127.0.0.1:47391",
            "http://example.com:3773",
            "https://127.0.0.1:3773",
            "http://127.0.0.1:0",
            "http://127.0.0.1:3773/extra",
            "http://user@127.0.0.1:3773",
        ] {
            assert!(validate_loopback_origin(bad, 47391).is_err(), "{bad}");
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
