//! `mixtaped daemon`: the same passes as `mixtaped run`, from one long-lived process, for
//! a login that opts into it (`deploy/mixtaped-daemon.service`, or
//! `deploy/mixtaped-daemon.plist` on macOS) instead of the minute timer.
//!
//! It runs a pass at once, then every [`TICK`], and whenever something pokes its socket.
//! Between passes it keeps, in memory only, what makes an idle pass cheap
//! ([`crate::warm::Warm`]: which copies stood still since git last checked them, which
//! outside folders it already read), its connections to the hub, the clock's answer and
//! the outbox's waits. Each pass is the ordinary one: it fetches, verifies and applies as
//! always, plans afresh, and writes nothing when there is nothing to do.
//!
//! The socket (`$XDG_RUNTIME_DIR/mixtape/apply.sock`, else
//! `~/.local/state/mixtape-client/run/apply.sock`; mode 0600 in a 0700 folder, so only this
//! login reaches it) carries nothing: a connection is a poke and is closed unread. A poke
//! starts a pass no sooner than [`COOLDOWN`] after the last, so a flood of pokes costs at
//! most a pass every few seconds. `mixtaped wake` pokes it when the hub has a newer update,
//! and starts a pass the old way when nothing listens there.

use std::io;
use std::os::unix::fs::{FileTypeExt as _, PermissionsExt as _};
use std::os::unix::net::{UnixListener, UnixStream};
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::sync::mpsc;
use std::time::{Duration, Instant};

use crate::config::Paths;

/// How often the daemon runs a pass when nothing pokes it.
pub const TICK: Duration = Duration::from_mins(1);
/// The least time between a pass and one a poke starts.
pub const COOLDOWN: Duration = crate::wake::COOLDOWN;
/// The socket's file name.
pub const SOCKET: &str = "apply.sock";

/// Where the daemon listens: in the login's runtime folder (`$XDG_RUNTIME_DIR`, which the
/// service manager makes and only this login can enter), else beside mixtaped's state.
#[must_use]
pub fn socket_path(paths: &Paths, runtime: Option<&Path>) -> PathBuf {
    runtime.filter(|r| r.is_absolute()).map_or_else(
        || {
            paths
                .state
                .parent()
                .unwrap_or(&paths.home)
                .join("run")
                .join(SOCKET)
        },
        |r| r.join("mixtape").join(SOCKET),
    )
}

/// The login's runtime folder, when the environment names an absolute one.
#[must_use]
pub fn runtime_dir() -> Option<PathBuf> {
    std::env::var_os("XDG_RUNTIME_DIR")
        .map(PathBuf::from)
        .filter(|p| p.is_absolute())
}

/// Starts listening at `path`: its folder is made (or kept) 0700 and the socket 0600. A
/// socket left by a daemon that is gone is replaced; one a running daemon answers on, or
/// anything else at that path, is left alone and refused.
///
/// # Errors
/// Another daemon listens there, the path holds something else, or the folder or socket
/// can't be made private.
pub fn listen(path: &Path) -> Result<UnixListener, String> {
    let shown = path.display();
    let dir = path
        .parent()
        .ok_or_else(|| format!("{shown} has no folder"))?;
    std::fs::create_dir_all(dir).map_err(|e| format!("couldn't make {}: {e}", dir.display()))?;
    let meta = std::fs::symlink_metadata(dir).map_err(|e| e.to_string())?;
    if !meta.is_dir() {
        return Err(format!("{} isn't a folder", dir.display()));
    }
    if meta.permissions().mode() & 0o077 != 0 {
        // Only its owner can do this, so a folder someone else made is refused here.
        std::fs::set_permissions(dir, std::fs::Permissions::from_mode(0o700))
            .map_err(|e| format!("couldn't close {} to others: {e}", dir.display()))?;
    }
    match std::fs::symlink_metadata(path) {
        Ok(m) if m.file_type().is_socket() => {
            if UnixStream::connect(path).is_ok() {
                return Err(format!("another mixtaped daemon is listening at {shown}"));
            }
            std::fs::remove_file(path).map_err(|e| format!("couldn't replace {shown}: {e}"))?;
        }
        Ok(_) => return Err(format!("{shown} is there and isn't a socket; remove it")),
        Err(e) if e.kind() == io::ErrorKind::NotFound => {}
        Err(e) => return Err(format!("couldn't look at {shown}: {e}")),
    }
    let listener =
        UnixListener::bind(path).map_err(|e| format!("couldn't listen at {shown}: {e}"))?;
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600))
        .map_err(|e| format!("couldn't make {shown} private: {e}"))?;
    Ok(listener)
}

/// Pokes a daemon listening at `path`: connects and hangs up, sending nothing.
///
/// # Errors
/// Nothing listens there (no daemon runs), or the socket can't be reached.
pub fn poke(path: &Path) -> io::Result<()> {
    let stream = UnixStream::connect(path)?;
    match stream.shutdown(std::net::Shutdown::Both) {
        Ok(()) => Ok(()),
        // On macOS/BSD, calling shutdown() after the daemon already accepted and dropped
        // the connection returns ENOTCONN; the connect already delivered the poke.
        Err(e) if e.kind() == io::ErrorKind::NotConnected => Ok(()),
        Err(e) => Err(e),
    }
}

/// Why a pass runs.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Why {
    /// The first pass, or a minute passed.
    Tick,
    /// Something poked the socket.
    Poked,
}

/// What the daemon does after a pass.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum After {
    Continue,
    /// Stop with this code: a new mixtaped build is in place and the service manager starts
    /// it.
    Exit(u8),
}

/// How often passes run.
#[derive(Clone, Copy, Debug)]
pub struct Timing {
    pub tick: Duration,
    pub cooldown: Duration,
}

impl Default for Timing {
    fn default() -> Self {
        Self {
            tick: TICK,
            cooldown: COOLDOWN,
        }
    }
}

/// Takes connections on `listener`, closing each unread, and says so on `pokes`.
fn take_pokes(listener: &UnixListener, pokes: &mpsc::Sender<()>) {
    for conn in listener.incoming() {
        match conn {
            Ok(conn) => {
                drop(conn);
                if pokes.send(()).is_err() {
                    return;
                }
            }
            // Out of file handles, say: wait rather than spin.
            Err(_) => std::thread::sleep(Duration::from_millis(100)),
        }
    }
}

/// Runs `pass` at once, then every `timing.tick`, and after each poke on `listener` (no
/// sooner than `timing.cooldown` after the last pass), until a pass says to stop. Pokes
/// that arrive while a pass runs start one more pass after it. Without a listener, only
/// the ticks.
pub fn serve(
    listener: Option<UnixListener>,
    timing: Timing,
    mut pass: impl FnMut(Why) -> After,
) -> ExitCode {
    let (tx, rx) = mpsc::channel();
    match listener {
        Some(listener) => {
            std::thread::spawn(move || take_pokes(&listener, &tx));
        }
        None => drop(tx),
    }
    let mut next = Instant::now();
    let mut last: Option<Instant> = None;
    let mut poked = false;
    loop {
        let now = Instant::now();
        let due = if poked {
            last.map_or(now, |l| l + timing.cooldown).min(next)
        } else {
            next
        };
        if due > now {
            match rx.recv_timeout(due - now) {
                Ok(()) => {
                    poked = true;
                    continue;
                }
                Err(mpsc::RecvTimeoutError::Timeout) => {}
                Err(mpsc::RecvTimeoutError::Disconnected) => std::thread::sleep(due - now),
            }
        }
        let why = if poked { Why::Poked } else { Why::Tick };
        poked = false;
        last = Some(Instant::now());
        if let After::Exit(code) = pass(why) {
            return ExitCode::from(code);
        }
        next = Instant::now() + timing.tick;
        if rx.try_iter().count() > 0 {
            poked = true;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::MetadataExt as _;

    fn paths(home: &Path) -> Paths {
        Paths::new(home)
    }

    #[test]
    fn the_socket_lives_in_the_runtime_folder_else_beside_the_state() {
        let p = paths(Path::new("/home/u"));
        assert_eq!(
            socket_path(&p, Some(Path::new("/run/user/1000"))),
            Path::new("/run/user/1000/mixtape/apply.sock")
        );
        let fallback = socket_path(&p, None);
        assert!(
            fallback.ends_with("run/apply.sock"),
            "{}",
            fallback.display()
        );
        assert!(fallback.starts_with("/home/u/"), "{}", fallback.display());
        assert_eq!(socket_path(&p, Some(Path::new("relative"))), fallback);
    }

    #[test]
    fn only_this_login_can_reach_the_socket_and_a_poke_carries_nothing() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("mixtape");
        std::fs::create_dir(&dir).unwrap();
        std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o755)).unwrap();
        let path = dir.join(SOCKET);
        let listener = listen(&path).unwrap();
        let mode = |p: &Path| std::fs::symlink_metadata(p).unwrap().mode() & 0o777;
        assert_eq!(mode(&path), 0o600);
        assert_eq!(mode(&dir), 0o700, "the folder is closed to others");
        // A second daemon is refused while the first listens.
        let again = listen(&path).unwrap_err();
        assert!(again.contains("another mixtaped daemon"), "{again}");
        poke(&path).unwrap();
        let (mut conn, _) = listener.accept().unwrap();
        let mut got = Vec::new();
        std::io::Read::read_to_end(&mut conn, &mut got).unwrap();
        assert!(got.is_empty(), "nothing crosses the socket: {got:?}");
        // Once that daemon is gone its socket is replaced. A parallel test's child between
        // fork() and execve() can hold the O_CLOEXEC listener fd for a few milliseconds.
        drop(listener);
        let deadline = Instant::now() + Duration::from_secs(1);
        while poke(&path).is_ok() {
            assert!(Instant::now() < deadline, "nothing listens");
            std::thread::sleep(Duration::from_millis(5));
        }
        let _listener = listen(&path).unwrap();
        poke(&path).unwrap();
        // Anything else at the path is left alone.
        let other = dir.join("other.sock");
        std::fs::write(&other, "x").unwrap();
        assert!(listen(&other).unwrap_err().contains("isn't a socket"));
        assert_eq!(std::fs::read_to_string(&other).unwrap(), "x");
    }

    #[test]
    fn a_poke_starts_a_pass_and_a_flood_of_them_only_one_more() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("run").join(SOCKET);
        let listener = listen(&path).unwrap();
        let timing = Timing {
            tick: Duration::from_secs(1),
            cooldown: Duration::from_millis(200),
        };
        let poker = {
            let path = path.clone();
            std::thread::spawn(move || {
                std::thread::sleep(Duration::from_millis(50));
                poke(&path).unwrap();
            })
        };
        let started = Instant::now();
        let mut passes = Vec::new();
        let code = serve(Some(listener), timing, |why| {
            passes.push((why, started.elapsed()));
            if passes.len() == 2 {
                // A flood while a pass runs.
                for _ in 0..50 {
                    poke(&path).unwrap();
                }
                std::thread::sleep(Duration::from_millis(50));
            }
            if passes.len() == 4 {
                After::Exit(7)
            } else {
                After::Continue
            }
        });
        poker.join().unwrap();
        assert_eq!(code, ExitCode::from(7));
        let whys: Vec<Why> = passes.iter().map(|(w, _)| *w).collect();
        assert_eq!(
            whys,
            [Why::Tick, Why::Poked, Why::Poked, Why::Tick],
            "the first pass at once, one per poke, fifty pokes in one, then the minute: {passes:?}"
        );
        assert!(passes[1].1 >= timing.cooldown, "{passes:?}");
        assert!(
            passes[1].1 < timing.tick,
            "a poke doesn't wait for the tick"
        );
        let gap = |a: usize, b: usize| passes[b].1.saturating_sub(passes[a].1);
        assert!(gap(1, 2) >= timing.cooldown, "{passes:?}");
        assert!(gap(2, 3) >= timing.tick, "{passes:?}");
    }

    #[test]
    fn rapid_pokes_succeed_even_when_the_listener_closes_immediately() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("run").join(SOCKET);
        let listener = listen(&path).unwrap();
        let accept = std::thread::spawn(move || {
            for _ in 0..100 {
                if let Ok((conn, _)) = listener.accept() {
                    drop(conn);
                }
            }
        });
        for _ in 0..100 {
            poke(&path).unwrap();
        }
        accept.join().unwrap();
    }

    #[test]
    fn without_a_socket_the_ticks_still_run() {
        let timing = Timing {
            tick: Duration::from_millis(20),
            cooldown: Duration::from_millis(5),
        };
        let mut n = 0;
        let code = serve(None, timing, |why| {
            assert_eq!(why, Why::Tick);
            n += 1;
            if n == 3 {
                After::Exit(0)
            } else {
                After::Continue
            }
        });
        assert_eq!(code, ExitCode::SUCCESS);
        assert_eq!(n, 3);
    }
}
