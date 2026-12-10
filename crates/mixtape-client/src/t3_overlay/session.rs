//! Private (`0600`) local overlay session discovery file (`<state_dir>/run/overlay-session.json`).
//!
//! Enables non-browser loopback clients (such as Herdr Desktop's GPUI `mods/mixtape-overlay/`
//! running in `QuickJS`) to discover the running local overlay server's bound port, API base URL,
//! and ephemeral per-process Bearer token without duplicating any Rust API or relying on T3 Code.
//!
//! Security invariants:
//! - Parent directories along the home/state anchor and the target path must never be symlinks.
//! - The `run/` directory is enforced to mode `0700`; `overlay-session.json` is written atomically
//!   via `mixtape_fs::atomic::write_private` (`0600`, `create_new` temp file + `sync_all` + rename).
//! - Graceful shutdown removes `overlay-session.json` only when the file on disk still matches
//!   this process's `pid` and constant-time `token`, so a restarting replacement is never clobbered.

use std::fmt;
use std::path::{Path, PathBuf};

use mixtape_fs::atomic::{private_dir, remove_synced, write_private};
use mixtape_fs::safe_path::{check_no_symlinks_along, read_bounded_regular};
use serde::{Deserialize, Serialize};
use zeroize::{Zeroize as _, Zeroizing};

use crate::config::Paths;

use super::crypto;

/// Current schema version of `overlay-session.json`.
pub const SESSION_VERSION: u32 = 1;
/// Filename inside `<state_dir>/run/`.
pub const SESSION_FILE_NAME: &str = "overlay-session.json";
/// Upper bound when reading `overlay-session.json` for ownership verification or discovery.
const MAX_SESSION_BYTES: u64 = 16 * 1024;

/// On-disk JSON payload written to `<state_dir>/run/overlay-session.json` (mode `0600`).
#[derive(Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct OverlaySession {
    pub version: u32,
    pub port: u16,
    pub base_url: String,
    pub token: String,
    pub pid: u32,
}

impl OverlaySession {
    /// Builds a v1 session record for `127.0.0.1:<port>`, `token`, and `pid`.
    #[must_use]
    pub fn new(port: u16, token: &str, pid: u32) -> Self {
        Self {
            version: SESSION_VERSION,
            port,
            base_url: format!("http://127.0.0.1:{port}/__mixtape__/api"),
            token: token.to_owned(),
            pid,
        }
    }
}

impl fmt::Debug for OverlaySession {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("OverlaySession")
            .field("version", &self.version)
            .field("port", &self.port)
            .field("base_url", &self.base_url)
            .field("token", &"<redacted>")
            .field("pid", &self.pid)
            .finish()
    }
}

impl Drop for OverlaySession {
    fn drop(&mut self) {
        self.token.zeroize();
    }
}

/// Returns `<state_dir>/run/overlay-session.json` for `paths`.
#[must_use]
pub fn session_path(paths: &Paths) -> PathBuf {
    state_dir(paths).join("run").join(SESSION_FILE_NAME)
}

fn state_dir(paths: &Paths) -> &Path {
    paths.state.parent().unwrap_or(&paths.home)
}

fn symlink_anchor(paths: &Paths, target: &Path) -> PathBuf {
    if target.starts_with(&paths.home) {
        paths.home.clone()
    } else {
        state_dir(paths).to_path_buf()
    }
}

/// Reads and validates `<state_dir>/run/overlay-session.json` without following symlinks.
///
/// # Errors
/// If any path component along the anchor is a symlink, the file is missing/unreadable/oversized,
/// or the JSON is invalid.
pub fn read_session(paths: &Paths) -> Result<OverlaySession, String> {
    let path = session_path(paths);
    let anchor = symlink_anchor(paths, &path);
    read_session_anchored(&anchor, &path)
}

fn read_session_anchored(anchor: &Path, path: &Path) -> Result<OverlaySession, String> {
    let exists = check_no_symlinks_along(anchor, path, false)
        .map_err(|e| format!("refusing to read {}: {e}", path.display()))?;
    if !exists {
        return Err(format!("{} does not exist", path.display()));
    }
    let bytes = Zeroizing::new(
        read_bounded_regular(path, MAX_SESSION_BYTES)
            .map_err(|e| format!("couldn't read {}: {e}", path.display()))?,
    );
    serde_json::from_slice(&bytes)
        .map_err(|e| format!("{} isn't valid overlay session JSON: {e}", path.display()))
}

/// RAII handle that publishes `overlay-session.json` on creation and removes it on drop
/// only if the file still belongs to this process (`pid` + constant-time `token`).
pub struct OverlaySessionGuard {
    anchor: PathBuf,
    path: PathBuf,
    token: Zeroizing<String>,
    pid: u32,
    active: bool,
}

impl fmt::Debug for OverlaySessionGuard {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("OverlaySessionGuard")
            .field("anchor", &self.anchor)
            .field("path", &self.path)
            .field("token", &"<redacted>")
            .field("pid", &self.pid)
            .field("active", &self.active)
            .finish()
    }
}

impl OverlaySessionGuard {
    /// Atomically publishes `<state_dir>/run/overlay-session.json` (`0600` in a `0700`
    /// symlink-refused `run/` directory) for the current process.
    ///
    /// # Errors
    /// If any parent directory or target path is a symlink / wrong file type, or if writing fails.
    pub fn publish(paths: &Paths, port: u16, token: &str) -> Result<Self, String> {
        Self::publish_with_pid(paths, port, token, std::process::id())
    }

    /// Publishes `overlay-session.json` with an explicit `pid` (used by tests to simulate a
    /// restarting replacement process).
    ///
    /// # Errors
    /// If any parent directory or target path is a symlink / wrong file type, or if writing fails.
    pub fn publish_with_pid(
        paths: &Paths,
        port: u16,
        token: &str,
        pid: u32,
    ) -> Result<Self, String> {
        let path = session_path(paths);
        let anchor = symlink_anchor(paths, &path);
        let run_dir = path
            .parent()
            .ok_or_else(|| format!("{} has no parent directory", path.display()))?;

        // 1. Refuse any symlink or wrong file type along the existing prefix before touching disk.
        let _ = check_no_symlinks_along(&anchor, &path, false)
            .map_err(|e| format!("refusing to write {}: {e}", path.display()))?;

        // 2. Ensure `<state_dir>/run` exists and is narrowed to mode `0700`.
        private_dir(run_dir).map_err(|e| format!("couldn't secure {}: {e}", run_dir.display()))?;

        // 3. Re-check after creating `run/` so a concurrently planted symlink is refused before
        //    atomic replacement.
        let _ = check_no_symlinks_along(&anchor, &path, false)
            .map_err(|e| format!("refusing to write {}: {e}", path.display()))?;

        let session = OverlaySession::new(port, token, pid);
        let mut bytes = Zeroizing::new(
            serde_json::to_vec_pretty(&session)
                .map_err(|e| format!("couldn't encode overlay session JSON: {e}"))?,
        );
        bytes.push(b'\n');

        write_private(&path, &bytes)
            .map_err(|e| format!("couldn't write {}: {e}", path.display()))?;

        Ok(Self {
            anchor,
            path,
            token: Zeroizing::new(token.to_owned()),
            pid,
            active: true,
        })
    }

    /// Path to the published `overlay-session.json`.
    #[must_use]
    pub fn path(&self) -> &Path {
        &self.path
    }

    /// Removes `overlay-session.json` only if it is still a non-symlink regular file holding
    /// this guard's exact `pid` and `token`. Returns `true` if removed.
    pub fn cleanup(&mut self) -> bool {
        if !self.active {
            return false;
        }
        self.active = false;
        remove_if_owned(&self.anchor, &self.path, self.pid, &self.token)
    }
}

impl Drop for OverlaySessionGuard {
    fn drop(&mut self) {
        let _ = self.cleanup();
    }
}

fn remove_if_owned(anchor: &Path, path: &Path, expected_pid: u32, expected_token: &str) -> bool {
    let Ok(current) = read_session_anchored(anchor, path) else {
        return false;
    };
    if current.pid != expected_pid
        || !crypto::same_secret(current.token.as_bytes(), expected_token.as_bytes())
    {
        return false;
    }
    // Re-check right before unlink so we never unlink a newly swapped symlink.
    if !matches!(check_no_symlinks_along(anchor, path, false), Ok(true)) {
        return false;
    }
    remove_synced(path);
    true
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::{PermissionsExt as _, symlink};

    use super::*;

    #[test]
    fn publishes_0600_session_in_0700_run_dir_and_cleans_up_on_drop() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let expected_path = session_path(&paths);
        assert!(expected_path.ends_with(".local/state/mixtape-client/run/overlay-session.json"));

        {
            let guard = OverlaySessionGuard::publish_with_pid(&paths, 47391, "tok_abc", 12345)
                .expect("publish session");
            assert_eq!(guard.path(), expected_path.as_path());

            let run_mode = std::fs::symlink_metadata(expected_path.parent().unwrap())
                .unwrap()
                .permissions()
                .mode()
                & 0o777;
            assert_eq!(run_mode, 0o700);

            let file_mode = std::fs::symlink_metadata(&expected_path)
                .unwrap()
                .permissions()
                .mode()
                & 0o777;
            assert_eq!(file_mode, 0o600);

            let parsed = read_session(&paths).unwrap();
            assert_eq!(parsed.version, 1);
            assert_eq!(parsed.port, 47391);
            assert_eq!(parsed.base_url, "http://127.0.0.1:47391/__mixtape__/api");
            assert_eq!(parsed.token, "tok_abc");
            assert_eq!(parsed.pid, 12345);

            // Debug redacts the token.
            let dbg = format!("{parsed:?}");
            assert!(!dbg.contains("tok_abc"), "{dbg}");
            assert!(dbg.contains("<redacted>"), "{dbg}");
        }

        // Removed cleanly after guard drops.
        assert!(!expected_path.exists());
    }

    #[test]
    fn guard_debug_redacts_token() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let token = "tok_guard_secret_9f3c2a";
        let guard = OverlaySessionGuard::publish_with_pid(&paths, 47391, token, 4242)
            .expect("publish session");
        let dbg = format!("{guard:?}");
        assert!(!dbg.contains(token), "guard Debug leaked token: {dbg}");
        assert!(
            dbg.contains("<redacted>"),
            "guard Debug missing redaction: {dbg}"
        );
    }

    #[test]
    fn cleanup_does_not_clobber_restarting_replacement_session() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());

        let mut old_guard =
            OverlaySessionGuard::publish_with_pid(&paths, 47391, "old_token", 1001).unwrap();
        // Simulate a restarting replacement taking over with a new pid/token.
        let mut new_guard =
            OverlaySessionGuard::publish_with_pid(&paths, 47392, "new_token", 1002).unwrap();

        assert!(
            !old_guard.cleanup(),
            "old process must not remove replacement's session file"
        );
        let active = read_session(&paths).unwrap();
        assert_eq!(active.pid, 1002);
        assert_eq!(active.port, 47392);
        assert_eq!(active.token, "new_token");

        // Same pid with rotated token must also not be clobbered.
        let mut same_pid_old =
            OverlaySessionGuard::publish_with_pid(&paths, 47392, "tok_v1", 2000).unwrap();
        let mut same_pid_new =
            OverlaySessionGuard::publish_with_pid(&paths, 47392, "tok_v2", 2000).unwrap();
        assert!(!same_pid_old.cleanup());
        assert_eq!(read_session(&paths).unwrap().token, "tok_v2");

        // Cleaning up the active owner removes the file.
        assert!(same_pid_new.cleanup());
        assert!(!session_path(&paths).exists());
        // Already removed; dropping old replacement guard is a safe no-op.
        assert!(!new_guard.cleanup());
    }

    #[test]
    fn refuses_symlink_on_run_dir_parent_or_target_file() {
        // 1. Symlink at `<state_dir>/run`
        let tmp1 = tempfile::tempdir().unwrap();
        let paths1 = Paths::new(tmp1.path());
        let state_dir1 = paths1.state.parent().unwrap();
        let outside = tmp1.path().join("outside");
        std::fs::create_dir_all(&outside).unwrap();
        std::fs::create_dir_all(state_dir1).unwrap();
        symlink(&outside, state_dir1.join("run")).unwrap();

        let err = OverlaySessionGuard::publish(&paths1, 47391, "tok").unwrap_err();
        assert!(err.contains("symlink"), "{err}");
        assert!(!outside.join(SESSION_FILE_NAME).exists());

        // 2. Symlink at `<state_dir>/run/overlay-session.json`
        let tmp2 = tempfile::tempdir().unwrap();
        let paths2 = Paths::new(tmp2.path());
        let target_file = tmp2.path().join("victim.json");
        std::fs::write(&target_file, b"keep-me").unwrap();
        let run_dir2 = session_path(&paths2).parent().unwrap().to_path_buf();
        std::fs::create_dir_all(&run_dir2).unwrap();
        symlink(&target_file, session_path(&paths2)).unwrap();

        let err = OverlaySessionGuard::publish(&paths2, 47391, "tok").unwrap_err();
        assert!(err.contains("symlink"), "{err}");
        assert_eq!(std::fs::read(&target_file).unwrap(), b"keep-me");

        // 3. Symlink at `<home>/.local/state/mixtape-client`
        let tmp3 = tempfile::tempdir().unwrap();
        let paths3 = Paths::new(tmp3.path());
        let state_parent = paths3.state.parent().unwrap().parent().unwrap();
        let outside3 = tmp3.path().join("outside3");
        std::fs::create_dir_all(&outside3).unwrap();
        std::fs::create_dir_all(state_parent).unwrap();
        symlink(&outside3, paths3.state.parent().unwrap()).unwrap();

        let err = OverlaySessionGuard::publish(&paths3, 47391, "tok").unwrap_err();
        assert!(err.contains("symlink"), "{err}");
        assert!(!outside3.join("run").exists());
    }
}
