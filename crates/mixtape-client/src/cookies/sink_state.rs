//! What a sink injected, kept in `~/.local/state/mixtape-client/cookies.json` (0600):
//! the hub's generation it last applied and which cookies it put in the browser, by key.
//! Metadata only: never a value. It is what lets a sink take back exactly what it put in
//! (a domain revoked, its consent withdrawn) and nothing the browser had of its own.

use std::path::{Path, PathBuf};

use mixtape_core::cookies::CookieKey;
use serde::{Deserialize, Serialize};

use crate::config::Paths;

/// One cookie this machine injected.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
pub struct InjectedCookie {
    pub key: CookieKey,
    /// Set without a domain: it lives in the browser under the bare host.
    #[serde(default)]
    pub host_only: bool,
    /// Unix seconds when this cookie expires; `None` for a session cookie.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expires: Option<i64>,
    /// True when the site may bind this cookie to its source device (DBSC).
    #[serde(default)]
    pub bound_hint: bool,
}

/// `cookies.json`.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct SinkState {
    /// The hub's generation this sink last applied (0: never, so the next answer is full).
    #[serde(default)]
    pub applied_gen: u64,
    #[serde(default)]
    pub injected: Vec<InjectedCookie>,
    /// Unix seconds of the last injection.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub injected_at: Option<i64>,
}

/// Where it lives: beside `state.json`.
#[must_use]
pub fn path(paths: &Paths) -> PathBuf {
    paths.state.with_file_name("cookies.json")
}

impl SinkState {
    /// The kept state, or a fresh one when there is none (or it can't be read).
    #[must_use]
    pub fn load(path: &Path) -> Self {
        std::fs::read(path)
            .ok()
            .and_then(|b| serde_json::from_slice(&b).ok())
            .unwrap_or_default()
    }

    /// Writes it (0600, atomically).
    ///
    /// # Errors
    /// It couldn't be written.
    pub fn save(&self, path: &Path) -> Result<(), String> {
        let mut bytes = serde_json::to_vec_pretty(self).map_err(|e| e.to_string())?;
        bytes.push(b'\n');
        crate::fsx::write_private(path, &bytes)
            .map_err(|e| format!("can't write {}: {e}", path.display()))
    }
}
