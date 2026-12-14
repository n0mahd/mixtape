//! Single-instance Unix control socket for Mixtape Desktop.
//!
//! When `mixtape-desktop` starts, it first tries to connect to an already-running instance's
//! control socket and send `open <path>\n`. If a live instance responds `ok\n`, the second
//! process exits `0` cleanly instead of creating a duplicate tray icon and window.
//!
//! External callers (such as `mxtp t3-overlay`'s `Open Hub` button) use the exact same
//! socket path (`$XDG_RUNTIME_DIR/mixtape-desktop.sock`, falling back to
//! `$XDG_STATE_HOME/mixtape-desktop/control.sock` or
//! `~/.local/state/mixtape-desktop/control.sock`) to focus and navigate the running desktop
//! app without spawning duplicates.
//!
//! Security boundary (pure safe Rust, `#![forbid(unsafe_code)]`):
//! - Socket file is created with mode `0600` inside a user-owned, non-group/world-writable
//!   directory (`0700` when created by us), enforcing same-UID access at the kernel VFS layer.
//! - Stale socket recovery refuses to unlink symlinks, regular files, directories, or sockets
//!   owned by another UID.
//! - Wire commands are capped at 512 bytes with a 2-second read timeout and accept ONLY
//!   `open\n` or `open /<safe-rel-path>\n` (ASCII alphanumeric, `/`, `-`, `_`; no `..`, `//`,
//!   `\`, NUL, or control characters).

use std::ffi::OsStr;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
#[cfg(unix)]
use std::time::Duration;

use crate::pairing::{self, PairInput};

/// Validated command accepted on startup argv or the single-instance Unix control socket.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ControlCommand {
    /// Reveal the app and open a validated relative Hub path (or `"/"`).
    Open(String),
    /// Reveal the onboarding pairing screen prefilled with a validated `mixtape://pair` link.
    Pair(PairInput),
}

/// Maximum accepted wire command length in bytes (including trailing newline).
pub const MAX_COMMAND_BYTES: usize = 512;

/// Maximum accepted open path length in bytes.
const MAX_PATH_BYTES: usize = 256;

/// Read and write timeout for each control socket client connection.
#[cfg(unix)]
const SOCKET_IO_TIMEOUT: Duration = Duration::from_secs(2);

/// Resolves the control socket path from `$XDG_RUNTIME_DIR`, `$XDG_STATE_HOME`, and `$HOME`.
///
/// Order:
/// 1. `$XDG_RUNTIME_DIR/mixtape-desktop.sock` when `$XDG_RUNTIME_DIR` is set and absolute.
/// 2. `$XDG_STATE_HOME/mixtape-desktop/control.sock` when `$XDG_STATE_HOME` is set and absolute.
/// 3. `<home>/.local/state/mixtape-desktop/control.sock`.
#[must_use]
pub fn resolve_socket_path(
    home: &Path,
    xdg_runtime_dir: Option<&OsStr>,
    xdg_state_home: Option<&OsStr>,
) -> PathBuf {
    if let Some(dir) = xdg_runtime_dir.map(Path::new).filter(|p| p.is_absolute()) {
        return dir.join("mixtape-desktop.sock");
    }
    if let Some(dir) = xdg_state_home.map(Path::new).filter(|p| p.is_absolute()) {
        return dir.join("mixtape-desktop").join("control.sock");
    }
    home.join(".local/state/mixtape-desktop/control.sock")
}

/// Resolves the default control socket path using the process environment.
#[must_use]
pub fn default_socket_path(home: &Path) -> PathBuf {
    let runtime_dir = std::env::var_os("XDG_RUNTIME_DIR");
    let state_home = std::env::var_os("XDG_STATE_HOME");
    resolve_socket_path(home, runtime_dir.as_deref(), state_home.as_deref())
}

/// Validates a relative hub path (such as `/` or `/skills`).
///
/// Strictly rejects empty strings, non-`/` prefixes, `..`, `//`, `\`, query/fragment
/// delimiters, spaces, control characters, and anything outside `[A-Za-z0-9/_-]`.
///
/// # Errors
/// Returns a static error reason if the path is invalid.
pub fn validate_open_path(path: &str) -> Result<&str, &'static str> {
    if path.is_empty() || path.len() > MAX_PATH_BYTES {
        return Err("invalid path length");
    }
    if !path.starts_with('/') {
        return Err("path must start with /");
    }
    if path.contains("//") || path.contains("..") || path.contains('\\') {
        return Err("path contains disallowed sequence");
    }
    if !path
        .bytes()
        .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'/' | b'-' | b'_'))
    {
        return Err("path contains disallowed character");
    }
    Ok(path)
}

/// Parses a single wire command received on the control socket.
///
/// Accepts ONLY `open\n` (normalized to `"/"`) or `open /<safe-rel-path>\n` (optional `\r\n`).
///
/// # Errors
/// Returns a static error reason if the command is malformed or unsafe.
pub fn parse_command(raw: &str) -> Result<String, &'static str> {
    if raw.len() > MAX_COMMAND_BYTES {
        return Err("command too long");
    }
    let line = raw
        .strip_suffix('\n')
        .map_or(raw, |s| s.strip_suffix('\r').unwrap_or(s));
    if line.bytes().any(|b| b < 0x20 || b == 0x7f) {
        return Err("command contains control characters");
    }
    if line == "open" {
        return Ok("/".to_owned());
    }
    let Some(rest) = line.strip_prefix("open ") else {
        return Err("unsupported command");
    };
    let valid = validate_open_path(rest)?;
    Ok(valid.to_owned())
}

/// Parses a single wire command received on the control socket: either `open [/<path>]`
/// or `pair mixtape://pair?hub=...&code=...`.
///
/// # Errors
/// Returns a static error reason if the command is malformed or unsafe.
pub fn parse_control_command(raw: &str) -> Result<ControlCommand, &'static str> {
    if raw.len() > MAX_COMMAND_BYTES {
        return Err("command too long");
    }
    let line = raw
        .strip_suffix('\n')
        .map_or(raw, |s| s.strip_suffix('\r').unwrap_or(s));
    if line.bytes().any(|b| b < 0x20 || b == 0x7f) {
        return Err("command contains control characters");
    }
    if let Some(uri) = line.strip_prefix("pair ") {
        let parsed = pairing::parse_pair_uri(uri).map_err(|_| "invalid pair URI")?;
        return Ok(ControlCommand::Pair(parsed));
    }
    parse_command(raw).map(ControlCommand::Open)
}

/// Parses an optional `--open-path <path>`, `--open-path=<path>`, or positional
/// `mixtape://pair?...` CLI argument.
///
/// # Errors
/// Returns an error string when `--open-path` or a `mixtape://` URI is malformed.
pub fn parse_startup_arg<S: AsRef<str>>(args: &[S]) -> Result<Option<ControlCommand>, String> {
    if let Some(path) = parse_open_path_arg(args)? {
        return Ok(Some(ControlCommand::Open(path)));
    }
    for arg in args.iter().skip(1).map(AsRef::as_ref) {
        if arg.len() >= 10 && arg[..10].eq_ignore_ascii_case("mixtape://") {
            return pairing::parse_pair_uri(arg).map(|p| Some(ControlCommand::Pair(p)));
        }
    }
    Ok(None)
}

/// Encodes a [`ControlCommand`] as a wire line for the control socket.
#[must_use]
pub fn format_wire_command(cmd: &ControlCommand) -> Option<String> {
    match cmd {
        ControlCommand::Open(path) => {
            let valid = validate_open_path(path).ok()?;
            Some(format!("open {valid}\n"))
        }
        ControlCommand::Pair(input) => {
            let mut url = tauri::Url::parse("mixtape://pair").ok()?;
            url.query_pairs_mut()
                .append_pair("hub", &input.hub)
                .append_pair("code", &input.code);
            let line = format!("pair {}\n", url.as_str());
            (line.len() <= MAX_COMMAND_BYTES).then_some(line)
        }
    }
}

/// Parses an optional `--open-path <path>` or `--open-path=<path>` CLI flag.
///
/// # Errors
/// Returns an error string when `--open-path` is provided without a valid relative hub path.
pub fn parse_open_path_arg<S: AsRef<str>>(args: &[S]) -> Result<Option<String>, String> {
    let mut iter = args.iter().map(AsRef::as_ref);
    while let Some(arg) = iter.next() {
        if arg == "--open-path" {
            let value = iter
                .next()
                .ok_or_else(|| "Missing value for --open-path.".to_owned())?;
            let valid = validate_open_path(value)
                .map_err(|_| format!("Invalid --open-path value: {value:?}"))?;
            return Ok(Some(valid.to_owned()));
        }
        if let Some(value) = arg.strip_prefix("--open-path=") {
            let valid = validate_open_path(value)
                .map_err(|_| format!("Invalid --open-path value: {value:?}"))?;
            return Ok(Some(valid.to_owned()));
        }
    }
    Ok(None)
}

#[derive(Debug)]
struct BoundSocket {
    path: PathBuf,
    shutting_down: Arc<AtomicBool>,
}

/// Guard that stops the Unix control socket listener and removes the socket file on
/// clean exit or right before an in-app update relaunch.
#[derive(Debug)]
pub struct ControlSocketGuard {
    active: Mutex<Option<BoundSocket>>,
    #[cfg(unix)]
    configured_path: Option<PathBuf>,
    shutting_down: AtomicBool,
}

impl Default for ControlSocketGuard {
    fn default() -> Self {
        Self::empty()
    }
}

impl ControlSocketGuard {
    /// Creates an empty no-op guard (used when socket binding was skipped or failed).
    #[must_use]
    pub fn empty() -> Self {
        Self {
            active: Mutex::new(None),
            #[cfg(unix)]
            configured_path: None,
            shutting_down: AtomicBool::new(false),
        }
    }

    #[cfg(unix)]
    fn new(path: PathBuf) -> Self {
        let flag = Arc::new(AtomicBool::new(false));
        Self {
            active: Mutex::new(Some(BoundSocket {
                path: path.clone(),
                shutting_down: flag,
            })),
            configured_path: Some(path),
            shutting_down: AtomicBool::new(false),
        }
    }

    /// Returns the shared shutdown flag checked by the active control-socket accept loop.
    #[must_use]
    pub fn shutdown_flag(&self) -> Arc<AtomicBool> {
        self.active
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .as_ref()
            .map_or_else(
                || Arc::new(AtomicBool::new(self.is_shutting_down())),
                |bound| Arc::clone(&bound.shutting_down),
            )
    }

    /// Whether [`release`](Self::release) has been called without a subsequent successful re-bind.
    #[must_use]
    pub fn is_shutting_down(&self) -> bool {
        self.shutting_down.load(Ordering::SeqCst)
    }

    /// Explicitly shuts down the control-socket listener, wakes any blocked `accept()` so
    /// the listener thread exits promptly, and unlinks the socket path so a newly spawned
    /// updated instance can bind the exact same socket path immediately.
    ///
    /// Idempotent: calling `release` or [`cleanup`](Self::cleanup) more than once is a no-op.
    pub fn release(&self) {
        self.shutting_down.store(true, Ordering::SeqCst);
        let bound = self
            .active
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .take();
        if let Some(bound) = bound {
            bound.shutting_down.store(true, Ordering::SeqCst);
            #[cfg(unix)]
            {
                use std::os::unix::fs::FileTypeExt as _;
                use std::os::unix::net::UnixStream;
                let path = bound.path;
                let is_socket = std::fs::symlink_metadata(&path).is_ok_and(|meta| {
                    !meta.file_type().is_symlink() && meta.file_type().is_socket()
                });
                if is_socket {
                    // Wake the blocking accept() loop so it observes `shutting_down == true`
                    // and drops its UnixListener without replying `ok\n`.
                    let _ = UnixStream::connect(&path);
                    if std::fs::symlink_metadata(&path).is_ok_and(|meta| {
                        !meta.file_type().is_symlink() && meta.file_type().is_socket()
                    }) {
                        let _ = std::fs::remove_file(&path);
                    }
                }
            }
            #[cfg(not(unix))]
            let _ = bound.path;
        }
    }

    /// Re-binds the control socket and restarts its listener thread after a failed relaunch
    /// so the still-running instance keeps its single-instance socket.
    ///
    /// Returns `Ok(None)` when this guard had no socket configured or is already bound.
    ///
    /// # Errors
    /// Returns an error if the socket cannot be re-bound safely (for example, if another
    /// instance already bound it).
    #[cfg(unix)]
    pub fn rebind<F>(&self, on_cmd: F) -> Result<Option<std::thread::JoinHandle<()>>, String>
    where
        F: Fn(ControlCommand) + Send + Sync + 'static,
    {
        let Some(path) = self.configured_path.as_deref() else {
            return Ok(None);
        };
        let (listener, flag) = {
            let mut active = self
                .active
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if active.is_some() {
                return Ok(None);
            }
            let listener = unix_impl::bind_unix_listener(path)?;
            let flag = Arc::new(AtomicBool::new(false));
            *active = Some(BoundSocket {
                path: path.to_path_buf(),
                shutting_down: Arc::clone(&flag),
            });
            self.shutting_down.store(false, Ordering::SeqCst);
            (listener, flag)
        };
        let handle = unix_impl::spawn_command_listener_with_shutdown(listener, flag, on_cmd);
        Ok(Some(handle))
    }

    /// Removes the bound socket file if still present and owned as a socket.
    pub fn cleanup(&self) {
        self.release();
    }
}

impl Drop for ControlSocketGuard {
    fn drop(&mut self) {
        self.cleanup();
    }
}

#[cfg(unix)]
mod unix_impl {
    use std::fs::{self, DirBuilder, OpenOptions};
    use std::io::{ErrorKind, Read as _, Write as _};
    use std::os::unix::fs::{
        DirBuilderExt as _, FileTypeExt as _, MetadataExt as _, OpenOptionsExt as _,
        PermissionsExt as _,
    };
    use std::os::unix::net::{UnixListener, UnixStream};
    use std::path::Path;

    use super::{
        ControlCommand, ControlSocketGuard, MAX_COMMAND_BYTES, SOCKET_IO_TIMEOUT,
        format_wire_command, parse_control_command, validate_open_path,
    };

    /// Discovers our effective UID without `unsafe` FFI calls.
    fn current_uid(probe_dir: &Path) -> std::io::Result<u32> {
        #[cfg(target_os = "linux")]
        if let Ok(meta) = fs::metadata("/proc/self") {
            return Ok(meta.uid());
        }
        let mut rnd = [0_u8; 8];
        let _ = getrandom::fill(&mut rnd);
        let suffix = u64::from_ne_bytes(rnd);
        let probe = probe_dir.join(format!(
            ".mixtape-uid-probe-{}-{suffix:016x}",
            std::process::id()
        ));
        let file = OpenOptions::new()
            .create_new(true)
            .write(true)
            .mode(0o600)
            .open(&probe)?;
        let uid = file.metadata().map(|m| m.uid());
        drop(file);
        let _ = fs::remove_file(&probe);
        uid
    }

    /// Ensures the socket's parent directory exists, is a real directory owned by the current
    /// user, and is not group- or world-writable.
    fn prepare_parent_dir(socket_path: &Path) -> Result<(u32, ()), String> {
        let parent = socket_path
            .parent()
            .ok_or_else(|| "Control socket path has no parent directory.".to_owned())?;
        let created = if parent.exists() {
            false
        } else {
            DirBuilder::new()
                .recursive(true)
                .mode(0o700)
                .create(parent)
                .map_err(|e| format!("Couldn't create {}: {e}", parent.display()))?;
            true
        };
        let meta = fs::symlink_metadata(parent)
            .map_err(|e| format!("Couldn't inspect {}: {e}", parent.display()))?;
        if meta.file_type().is_symlink() || !meta.is_dir() {
            return Err(format!(
                "Refusing control socket in non-directory {}",
                parent.display()
            ));
        }
        let my_uid = current_uid(parent)
            .map_err(|e| format!("Couldn't verify current UID in {}: {e}", parent.display()))?;
        if meta.uid() != my_uid {
            return Err(format!(
                "Refusing control socket in directory {} owned by UID {} (expected {my_uid})",
                parent.display(),
                meta.uid()
            ));
        }
        if created || parent.file_name().is_some_and(|n| n == "mixtape-desktop") {
            let _ = fs::set_permissions(parent, fs::Permissions::from_mode(0o700));
        }
        let refreshed = fs::symlink_metadata(parent)
            .map_err(|e| format!("Couldn't re-check {}: {e}", parent.display()))?;
        if refreshed.permissions().mode() & 0o022 != 0 {
            return Err(format!(
                "Refusing control socket in group/world-writable directory {}",
                parent.display()
            ));
        }
        Ok((my_uid, ()))
    }

    /// Attempts to notify an already-running instance on `socket_path` with a validated command.
    ///
    /// Returns `true` when an existing instance accepted the command and replied `ok\n`.
    #[must_use]
    pub fn try_activate_existing_command(socket_path: &Path, cmd: &ControlCommand) -> bool {
        let Some(wire) = format_wire_command(cmd) else {
            return false;
        };
        let Ok(mut stream) = UnixStream::connect(socket_path) else {
            return false;
        };
        let _ = stream.set_read_timeout(Some(SOCKET_IO_TIMEOUT));
        let _ = stream.set_write_timeout(Some(SOCKET_IO_TIMEOUT));
        if stream.write_all(wire.as_bytes()).is_err() || stream.flush().is_err() {
            return false;
        }
        let mut resp = [0_u8; 32];
        match stream.read(&mut resp) {
            Ok(n) if n > 0 => resp[..n].starts_with(b"ok\n") || resp[..n] == *b"ok",
            _ => false,
        }
    }

    /// Attempts to notify an already-running instance on `socket_path` to open `open_path`.
    ///
    /// Returns `true` when an existing instance accepted the command and replied `ok\n`.
    #[must_use]
    pub fn try_activate_existing(socket_path: &Path, open_path: &str) -> bool {
        let Ok(valid_path) = validate_open_path(open_path) else {
            return false;
        };
        try_activate_existing_command(socket_path, &ControlCommand::Open(valid_path.to_owned()))
    }

    pub(super) fn bind_unix_listener(socket_path: &Path) -> Result<UnixListener, String> {
        let (my_uid, ()) = prepare_parent_dir(socket_path)?;

        match fs::symlink_metadata(socket_path) {
            Ok(meta) => {
                if meta.file_type().is_symlink() || !meta.file_type().is_socket() {
                    return Err(format!(
                        "Refusing to replace non-socket at {}",
                        socket_path.display()
                    ));
                }
                if meta.uid() != my_uid {
                    return Err(format!(
                        "Refusing to replace socket owned by UID {} at {}",
                        meta.uid(),
                        socket_path.display()
                    ));
                }
                match UnixStream::connect(socket_path) {
                    Ok(_) => {
                        return Err(format!(
                            "Another Mixtape Desktop instance is already listening on {}",
                            socket_path.display()
                        ));
                    }
                    Err(e) if e.kind() == ErrorKind::ConnectionRefused => {
                        fs::remove_file(socket_path).map_err(|rem| {
                            format!(
                                "Couldn't remove stale socket {}: {rem}",
                                socket_path.display()
                            )
                        })?;
                    }
                    Err(e) if e.kind() == ErrorKind::NotFound => {}
                    Err(e) => {
                        return Err(format!(
                            "Couldn't probe existing socket {}: {e}",
                            socket_path.display()
                        ));
                    }
                }
            }
            Err(e) if e.kind() == ErrorKind::NotFound => {}
            Err(e) => {
                return Err(format!(
                    "Couldn't inspect socket path {}: {e}",
                    socket_path.display()
                ));
            }
        }

        let listener = UnixListener::bind(socket_path)
            .map_err(|e| format!("Couldn't bind {}: {e}", socket_path.display()))?;
        fs::set_permissions(socket_path, fs::Permissions::from_mode(0o600)).map_err(|e| {
            let _ = fs::remove_file(socket_path);
            format!("Couldn't chmod 0600 {}: {e}", socket_path.display())
        })?;
        Ok(listener)
    }

    /// Binds a `0600` Unix control socket at `socket_path`, safely recovering a stale socket
    /// owned by the current UID if `connect` returns `ConnectionRefused`.
    ///
    /// # Errors
    /// Returns an error if another live instance is listening, the path is occupied by a
    /// non-socket/symlink/other-user file, or the listener cannot be bound.
    pub fn bind_listener(socket_path: &Path) -> Result<(UnixListener, ControlSocketGuard), String> {
        let listener = bind_unix_listener(socket_path)?;
        Ok((listener, ControlSocketGuard::new(socket_path.to_path_buf())))
    }

    /// Handles a single accepted client connection: enforces the 2s timeout and 512-byte cap,
    /// validates the command, invokes `on_cmd`, and replies `ok\n` or `err\n`.
    pub fn handle_connection_command<F>(mut stream: UnixStream, on_cmd: &F)
    where
        F: Fn(ControlCommand),
    {
        let _ = stream.set_read_timeout(Some(SOCKET_IO_TIMEOUT));
        let _ = stream.set_write_timeout(Some(SOCKET_IO_TIMEOUT));

        let mut buf = Vec::with_capacity(64);
        let mut byte = [0_u8; 1];
        let mut overflow = false;
        loop {
            match stream.read(&mut byte) {
                Ok(0) => break,
                Ok(_) => {
                    if buf.len() >= MAX_COMMAND_BYTES {
                        overflow = true;
                        break;
                    }
                    buf.push(byte[0]);
                    if byte[0] == b'\n' {
                        break;
                    }
                }
                Err(_) => return,
            }
        }
        if overflow {
            let _ = stream.write_all(b"err\n");
            let _ = stream.flush();
            return;
        }
        let Ok(text) = std::str::from_utf8(&buf) else {
            let _ = stream.write_all(b"err\n");
            let _ = stream.flush();
            return;
        };
        if let Ok(cmd) = parse_control_command(text) {
            on_cmd(cmd);
            let _ = stream.write_all(b"ok\n");
            let _ = stream.flush();
        } else {
            let _ = stream.write_all(b"err\n");
            let _ = stream.flush();
        }
    }

    /// Handles a single accepted client connection for `open` commands.
    pub fn handle_connection<F>(stream: UnixStream, on_open: &F)
    where
        F: Fn(String),
    {
        handle_connection_command(stream, &|cmd| {
            if let ControlCommand::Open(path) = cmd {
                on_open(path);
            }
        });
    }

    /// Spawns a background listener thread that serves validated control commands until
    /// `shutting_down` is set or the process exits.
    pub fn spawn_command_listener_with_shutdown<F>(
        listener: UnixListener,
        shutting_down: std::sync::Arc<std::sync::atomic::AtomicBool>,
        on_cmd: F,
    ) -> std::thread::JoinHandle<()>
    where
        F: Fn(ControlCommand) + Send + Sync + 'static,
    {
        use std::sync::atomic::Ordering;
        std::thread::spawn(move || {
            for incoming in listener.incoming() {
                if shutting_down.load(Ordering::SeqCst) {
                    break;
                }
                let Ok(stream) = incoming else {
                    if shutting_down.load(Ordering::SeqCst) {
                        break;
                    }
                    continue;
                };
                if shutting_down.load(Ordering::SeqCst) {
                    break;
                }
                handle_connection_command(stream, &on_cmd);
            }
        })
    }

    /// Spawns a background listener thread that serves validated control commands until exit.
    pub fn spawn_command_listener<F>(listener: UnixListener, on_cmd: F)
    where
        F: Fn(ControlCommand) + Send + Sync + 'static,
    {
        let _ = spawn_command_listener_with_shutdown(
            listener,
            std::sync::Arc::new(std::sync::atomic::AtomicBool::new(false)),
            on_cmd,
        );
    }

    /// Spawns a background listener thread that serves `open` commands until the process exits.
    pub fn spawn_listener<F>(listener: UnixListener, on_open: F)
    where
        F: Fn(String) + Send + Sync + 'static,
    {
        spawn_command_listener(listener, move |cmd| {
            if let ControlCommand::Open(path) = cmd {
                on_open(path);
            }
        });
    }
}

#[cfg(unix)]
pub use unix_impl::{
    bind_listener, handle_connection, handle_connection_command, spawn_command_listener,
    spawn_command_listener_with_shutdown, spawn_listener, try_activate_existing,
    try_activate_existing_command,
};

#[cfg(not(unix))]
#[must_use]
pub fn try_activate_existing(_socket_path: &Path, _open_path: &str) -> bool {
    false
}

#[cfg(not(unix))]
#[must_use]
pub fn try_activate_existing_command(_socket_path: &Path, _cmd: &ControlCommand) -> bool {
    false
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn socket_path_resolution_prefers_runtime_dir_then_state_home_then_home() {
        let home = Path::new("/home/alice");

        assert_eq!(
            resolve_socket_path(
                home,
                Some(OsStr::new("/run/user/1000")),
                Some(OsStr::new("/home/alice/.state")),
            ),
            PathBuf::from("/run/user/1000/mixtape-desktop.sock")
        );
        assert_eq!(
            resolve_socket_path(home, None, Some(OsStr::new("/var/tmp/alice-state"))),
            PathBuf::from("/var/tmp/alice-state/mixtape-desktop/control.sock")
        );
        assert_eq!(
            resolve_socket_path(home, None, None),
            PathBuf::from("/home/alice/.local/state/mixtape-desktop/control.sock")
        );
        // Empty or relative XDG vars are ignored cleanly.
        assert_eq!(
            resolve_socket_path(home, Some(OsStr::new("relative/run")), Some(OsStr::new(""))),
            PathBuf::from("/home/alice/.local/state/mixtape-desktop/control.sock")
        );
    }

    #[test]
    fn parse_open_path_arg_supports_separate_and_equals_forms() {
        assert_eq!(parse_open_path_arg(&["mixtape-desktop"]).unwrap(), None);
        assert_eq!(
            parse_open_path_arg(&["mixtape-desktop", "--open-path", "/skills"]).unwrap(),
            Some("/skills".to_owned())
        );
        assert_eq!(
            parse_open_path_arg(&["mixtape-desktop", "--open-path=/settings"]).unwrap(),
            Some("/settings".to_owned())
        );
        assert!(parse_open_path_arg(&["mixtape-desktop", "--open-path"]).is_err());
        assert!(parse_open_path_arg(&["mixtape-desktop", "--open-path", "/../etc"]).is_err());
        assert!(parse_open_path_arg(&["mixtape-desktop", "--open-path=//evil.test"]).is_err());
    }

    #[test]
    fn parse_command_accepts_only_safe_open_commands() {
        assert_eq!(parse_command("open\n"), Ok("/".to_owned()));
        assert_eq!(parse_command("open\r\n"), Ok("/".to_owned()));
        assert_eq!(parse_command("open /\n"), Ok("/".to_owned()));
        assert_eq!(parse_command("open /skills\n"), Ok("/skills".to_owned()));
        assert_eq!(
            parse_command("open /browser-signins\n"),
            Ok("/browser-signins".to_owned())
        );
        assert_eq!(
            parse_command("open /mcp/server_1\n"),
            Ok("/mcp/server_1".to_owned())
        );
        assert_eq!(
            parse_command("open /_desktop/this-machine\n"),
            Ok("/_desktop/this-machine".to_owned())
        );

        for bad in [
            "",
            "\n",
            "quit\n",
            "open \n",
            "open skills\n",
            "open //evil.example/skills\n",
            "open /skills//extra\n",
            "open /../etc/passwd\n",
            "open /skills/..\n",
            "open /skills\\bad\n",
            "open /skills?x=1\n",
            "open /skills#frag\n",
            "open /skills extra\n",
            " open /\n",
            "open /skills\0\n",
            "open /skills\x1b\n",
            "open /\t\n",
        ] {
            assert!(parse_command(bad).is_err(), "accepted {bad:?}");
        }
        let too_long = format!("open /{}\n", "a".repeat(MAX_COMMAND_BYTES));
        assert!(parse_command(&too_long).is_err());
    }

    #[cfg(unix)]
    #[test]
    fn single_instance_round_trip_and_rejected_commands() {
        use std::io::{Read as _, Write as _};
        use std::os::unix::fs::PermissionsExt as _;
        use std::os::unix::net::UnixStream;
        use std::sync::{Arc, mpsc};

        let tmp = tempfile::tempdir().unwrap();
        let sock = tmp.path().join("mixtape-desktop").join("control.sock");
        let (listener, guard) = bind_listener(&sock).unwrap();

        // Permissions enforced: 0700 parent dir and 0600 socket file.
        assert_eq!(
            std::fs::metadata(sock.parent().unwrap())
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o700
        );
        assert_eq!(
            std::fs::metadata(&sock).unwrap().permissions().mode() & 0o777,
            0o600
        );

        let (tx, rx) = mpsc::channel();
        let tx = Arc::new(Mutex::new(tx));
        spawn_listener(listener, move |path| {
            let _ = tx.lock().unwrap().send(path);
        });

        // 1. Valid activation via try_activate_existing returns true and delivers path.
        assert!(try_activate_existing(&sock, "/skills"));
        assert_eq!(
            rx.recv_timeout(Duration::from_secs(2)).unwrap(),
            "/skills".to_owned()
        );

        // 2. Plain `open\n` normalizes to "/".
        let mut s = UnixStream::connect(&sock).unwrap();
        s.write_all(b"open\n").unwrap();
        let mut out = [0_u8; 16];
        let n = s.read(&mut out).unwrap();
        assert_eq!(&out[..n], b"ok\n");
        assert_eq!(
            rx.recv_timeout(Duration::from_secs(2)).unwrap(),
            "/".to_owned()
        );

        // 3. Invalid / oversized commands reply `err\n` and never invoke the callback.
        for bad in [
            b"open /../secret\n".as_slice(),
            b"open //evil.test\n".as_slice(),
            b"quit\n".as_slice(),
        ] {
            let mut s = UnixStream::connect(&sock).unwrap();
            s.write_all(bad).unwrap();
            let n = s.read(&mut out).unwrap();
            assert_eq!(&out[..n], b"err\n");
        }
        let oversized = format!("open /{}\n", "a".repeat(MAX_COMMAND_BYTES + 32));
        let mut s = UnixStream::connect(&sock).unwrap();
        s.write_all(oversized.as_bytes()).unwrap();
        let n = s.read(&mut out).unwrap();
        assert_eq!(&out[..n], b"err\n");
        assert!(rx.recv_timeout(Duration::from_millis(100)).is_err());

        // 4. Binding a second listener while one is live fails cleanly.
        assert!(bind_listener(&sock).is_err());

        // 5. Cleanup removes the socket file.
        guard.cleanup();
        assert!(!sock.exists());
    }

    #[cfg(unix)]
    #[test]
    fn stale_socket_is_recovered_but_regular_file_and_symlink_are_refused() {
        use std::os::unix::fs::symlink;
        use std::os::unix::net::UnixListener;

        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("mixtape-desktop");
        std::fs::create_dir_all(&dir).unwrap();

        // 1. Stale Unix socket (bound then dropped without unlink) is safely recovered.
        let stale = dir.join("stale.sock");
        {
            let _dead = UnixListener::bind(&stale).unwrap();
        }
        assert!(stale.exists());
        assert!(!try_activate_existing(&stale, "/"));
        let (_listener, guard) = bind_listener(&stale).unwrap();
        assert!(stale.exists());
        drop(guard);
        assert!(!stale.exists());

        // 2. Regular file at socket path is refused and NEVER deleted.
        let regular = dir.join("regular.sock");
        std::fs::write(&regular, "keep-me").unwrap();
        assert!(bind_listener(&regular).is_err());
        assert_eq!(std::fs::read_to_string(&regular).unwrap(), "keep-me");

        // 3. Symlink at socket path is refused and NEVER deleted.
        let link = dir.join("link.sock");
        symlink(&regular, &link).unwrap();
        assert!(bind_listener(&link).is_err());
        assert!(std::fs::symlink_metadata(&link).is_ok());
        assert_eq!(std::fs::read_to_string(&regular).unwrap(), "keep-me");
    }

    #[test]
    fn parses_mixtape_pair_deep_link_from_argv_and_control_socket() {
        let uri = "mixtape://pair?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=k7qf-9xmr2d";
        let startup = parse_startup_arg(&["mixtape-desktop", uri]).unwrap();
        assert_eq!(
            startup,
            Some(ControlCommand::Pair(PairInput {
                hub: "https://hub.example.ts.net:7443".to_owned(),
                code: "K7QF-9XMR2D".to_owned(),
            }))
        );
        let wire = format_wire_command(startup.as_ref().unwrap()).unwrap();
        assert!(wire.starts_with("pair mixtape://pair?"));
        assert_eq!(parse_control_command(&wire), Ok(startup.unwrap()));

        assert!(
            parse_control_command("pair mixtape://pair?hub=http://evil.com&code=AB12CD\n").is_err()
        );
        assert!(parse_startup_arg(&["mixtape-desktop", "mixtape://evil?hub=x"]).is_err());
    }

    #[cfg(unix)]
    #[test]
    fn release_stops_listener_unlinks_socket_and_allows_immediate_rebind() {
        use std::sync::{Arc, mpsc};

        let tmp = tempfile::tempdir().unwrap();
        let sock = tmp.path().join("mixtape-desktop").join("control.sock");

        // 1. Start first instance listening on `sock`.
        let (listener1, guard1) = bind_listener(&sock).unwrap();
        let (tx1, rx1) = mpsc::channel();
        let tx1 = Arc::new(Mutex::new(tx1));
        let handle1 =
            spawn_command_listener_with_shutdown(listener1, guard1.shutdown_flag(), move |cmd| {
                let _ = tx1.lock().unwrap().send(cmd);
            });
        assert!(try_activate_existing(&sock, "/skills"));
        assert_eq!(
            rx1.recv_timeout(Duration::from_secs(2)).unwrap(),
            ControlCommand::Open("/skills".to_owned())
        );
        assert!(
            bind_listener(&sock).is_err(),
            "second instance must not bind while first holds socket"
        );

        // 2. Explicitly release before relaunch: socket unlinks and listener thread exits.
        guard1.release();
        assert!(guard1.is_shutting_down());
        assert!(!sock.exists());
        assert!(!try_activate_existing(&sock, "/"));
        handle1
            .join()
            .expect("old listener thread exits cleanly after release");

        // 3. Releasing a second time is a safe idempotent no-op.
        guard1.release();

        // 4. A new instance can immediately bind the exact same socket path and receive commands.
        let (listener2, guard2) = bind_listener(&sock).expect("immediate re-bind after release");
        let (tx2, rx2) = mpsc::channel();
        let tx2 = Arc::new(Mutex::new(tx2));
        let handle2 =
            spawn_command_listener_with_shutdown(listener2, guard2.shutdown_flag(), move |cmd| {
                let _ = tx2.lock().unwrap().send(cmd);
            });
        assert!(try_activate_existing(&sock, "/_desktop/this-machine"));
        assert_eq!(
            rx2.recv_timeout(Duration::from_secs(2)).unwrap(),
            ControlCommand::Open("/_desktop/this-machine".to_owned())
        );
        assert!(
            rx1.try_recv().is_err(),
            "old listener must not receive commands"
        );

        guard2.release();
        handle2.join().expect("second listener exits cleanly");
        assert!(!sock.exists());
    }

    #[cfg(unix)]
    #[test]
    fn guard_rebind_restores_socket_and_listener_after_failed_relaunch() {
        use std::os::unix::fs::PermissionsExt as _;
        use std::sync::{Arc, mpsc};

        let tmp = tempfile::tempdir().unwrap();
        let sock = tmp.path().join("mixtape-desktop").join("control.sock");

        let (listener1, guard) = bind_listener(&sock).unwrap();
        let (tx1, rx1) = mpsc::channel();
        let tx1 = Arc::new(Mutex::new(tx1));
        let handle1 =
            spawn_command_listener_with_shutdown(listener1, guard.shutdown_flag(), move |cmd| {
                let _ = tx1.lock().unwrap().send(cmd);
            });
        assert!(try_activate_existing(&sock, "/skills"));
        assert_eq!(
            rx1.recv_timeout(Duration::from_secs(2)).unwrap(),
            ControlCommand::Open("/skills".to_owned())
        );

        // Release as restart_to_update does before spawn_relaunch.
        guard.release();
        assert!(guard.is_shutting_down());
        assert!(!sock.exists());
        handle1.join().expect("initial listener exits on release");

        // Simulated relaunch failure -> guard.rebind() restores 0600 socket and fresh listener.
        let (tx2, rx2) = mpsc::channel();
        let tx2 = Arc::new(Mutex::new(tx2));
        let handle2 = guard
            .rebind(move |cmd| {
                let _ = tx2.lock().unwrap().send(cmd);
            })
            .unwrap()
            .expect("rebind spawns new listener");
        assert!(!guard.is_shutting_down());
        assert_eq!(
            std::fs::metadata(&sock).unwrap().permissions().mode() & 0o777,
            0o600
        );
        assert!(try_activate_existing(&sock, "/settings"));
        assert_eq!(
            rx2.recv_timeout(Duration::from_secs(2)).unwrap(),
            ControlCommand::Open("/settings".to_owned())
        );
        assert!(rx1.try_recv().is_err());

        // Subsequent cleanup/release stops the rebound listener and unlinks the socket.
        guard.cleanup();
        assert!(guard.is_shutting_down());
        handle2.join().expect("rebound listener exits on cleanup");
        assert!(!sock.exists());

        // Empty guard rebind is a clean no-op.
        let empty = ControlSocketGuard::empty();
        assert!(empty.rebind(|_| {}).unwrap().is_none());
    }
}
