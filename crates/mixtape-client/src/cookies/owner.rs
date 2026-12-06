//! Who listens on the `DevTools` port: cookies go only to a browser this user runs. Any
//! local user can listen on a free loopback port, so a connection to
//! `127.0.0.1:<cdp_port>` is checked before a byte is sent on it.
//!
//! - Linux: `/proc/net/tcp` and `/proc/net/tcp6` name each socket's owner. The connection's
//!   own server end (accepted, or still in the handshake queue, both carry the listener's
//!   owner) must be this process's effective user (`/proc/self/status`), and so must every
//!   socket listening on the port where `127.0.0.1` reaches (loopback or wildcard).
//! - macOS: `lsof` lists the port's listeners; one must be this user's and none another's.
//!   An unprivileged `lsof` can't see other users' sockets, so a listener it can't see is
//!   taken for another user's.
//!
//! Plain std: files read and one command run, and nothing added to the build.

#[cfg(any(target_os = "linux", test))]
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};

/// `TCP_LISTEN` in `/proc/net/tcp`'s `st` column.
#[cfg(any(target_os = "linux", test))]
const LISTEN: u8 = 0x0A;

/// One row of `/proc/net/tcp` or `/proc/net/tcp6`.
#[cfg(any(target_os = "linux", test))]
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Socket {
    pub local: SocketAddr,
    pub remote: SocketAddr,
    pub state: u8,
    pub uid: u32,
}

/// An address as `/proc/net/tcp{,6}` prints it: `0100007F:2406`, or 32 hex digits and a
/// port for IPv6. Each 32-bit word is printed in this machine's byte order.
#[cfg(any(target_os = "linux", test))]
fn proc_addr(s: &str) -> Option<SocketAddr> {
    let (ip, port) = s.split_once(':')?;
    let port = u16::from_str_radix(port, 16).ok()?;
    let word = |w: &str| u32::from_str_radix(w, 16).ok().map(u32::to_ne_bytes);
    let ip = match ip.len() {
        8 => IpAddr::V4(Ipv4Addr::from(word(ip)?)),
        32 => {
            let mut b = [0u8; 16];
            for (i, chunk) in b.chunks_mut(4).enumerate() {
                chunk.copy_from_slice(&word(ip.get(i * 8..i * 8 + 8)?)?);
            }
            IpAddr::V6(Ipv6Addr::from(b))
        }
        _ => return None,
    };
    Some(SocketAddr::new(ip, port))
}

/// The sockets a `/proc/net/tcp` or `/proc/net/tcp6` lists; rows it can't read skipped.
#[cfg(any(target_os = "linux", test))]
#[must_use]
pub fn parse_proc_net(text: &str) -> Vec<Socket> {
    text.lines()
        .skip(1)
        .filter_map(|line| {
            let f: Vec<&str> = line.split_whitespace().collect();
            Some(Socket {
                local: proc_addr(f.get(1)?)?,
                remote: proc_addr(f.get(2)?)?,
                state: u8::from_str_radix(f.get(3)?, 16).ok()?,
                uid: f.get(7)?.parse().ok()?,
            })
        })
        .collect()
}

/// The effective user `/proc/self/status`'s `Uid:` line names (real, effective, saved, fs).
#[cfg(any(target_os = "linux", test))]
#[must_use]
pub fn effective_uid(status: &str) -> Option<u32> {
    status
        .lines()
        .find_map(|l| l.strip_prefix("Uid:"))
        .and_then(|ids| ids.split_whitespace().nth(1))
        .and_then(|id| id.parse().ok())
}

/// An address as IPv4 when it is one, or is IPv4 mapped into IPv6.
#[cfg(any(target_os = "linux", test))]
fn v4(ip: IpAddr) -> Option<Ipv4Addr> {
    match ip {
        IpAddr::V4(a) => Some(a),
        IpAddr::V6(a) => a.to_ipv4_mapped(),
    }
}

/// Whether a socket listening on `ip` takes connections made to `127.0.0.1`: loopback, or
/// a wildcard (IPv4's, or IPv6's, which is dual-stack unless set otherwise).
#[cfg(any(target_os = "linux", test))]
fn reaches_loopback(ip: IpAddr) -> bool {
    ip.is_unspecified() || v4(ip).is_some_and(|a| a.is_loopback() || a.is_unspecified())
}

/// Whether the connection from this end (`client`, on loopback) to `port` may carry
/// cookies, given every TCP socket on the machine and this process's user: its server end
/// and every listener reaching it on the port must be `me`'s. `client` None checks the
/// listeners only.
///
/// # Errors
/// What was refused, in words.
#[cfg(any(target_os = "linux", test))]
pub fn check_sockets(
    sockets: &[Socket],
    port: u16,
    client: Option<u16>,
    me: u32,
) -> Result<(), String> {
    let other = || format!("refusing CDP port {port}: owned by another user");
    let listeners = sockets
        .iter()
        .filter(|s| s.state == LISTEN && s.local.port() == port && reaches_loopback(s.local.ip()));
    if listeners.clone().any(|s| s.uid != me) {
        return Err(other());
    }
    let Some(client) = client else {
        return Ok(());
    };
    let server_end = sockets.iter().find(|s| {
        s.state != LISTEN
            && s.local.port() == port
            && s.remote.port() == client
            && v4(s.remote.ip()).is_some_and(|a| a.is_loopback())
    });
    match server_end {
        Some(s) if s.uid == me => Ok(()),
        Some(_) => Err(other()),
        None => Err(format!(
            "refusing CDP port {port}: couldn't tell which user listens on it"
        )),
    }
}

/// Checks the connection from local port `client` to `127.0.0.1:<port>` reached a socket
/// this user owns.
///
/// # Errors
/// Another user listens there, or it couldn't be told.
#[cfg(target_os = "linux")]
pub fn check(port: u16, client: u16) -> Result<(), String> {
    let status = std::fs::read_to_string("/proc/self/status")
        .map_err(|e| format!("refusing CDP port {port}: {e}"))?;
    let me = effective_uid(&status)
        .ok_or_else(|| format!("refusing CDP port {port}: no user in /proc/self/status"))?;
    let mut last = Err(String::new());
    // The server end moves from the handshake queue to accepted as this looks: a few tries.
    for attempt in 0..3 {
        if attempt > 0 {
            std::thread::sleep(std::time::Duration::from_millis(20));
        }
        let mut sockets = Vec::new();
        for file in ["/proc/net/tcp", "/proc/net/tcp6"] {
            match std::fs::read_to_string(file) {
                Ok(text) => sockets.extend(parse_proc_net(&text)),
                Err(e) if file.ends_with('6') && e.kind() == std::io::ErrorKind::NotFound => {}
                Err(e) => return Err(format!("refusing CDP port {port}: {e}")),
            }
        }
        last = check_sockets(&sockets, port, Some(client), me);
        if last.as_ref().is_ok() || last.as_ref().is_err_and(|e| e.contains("another user")) {
            return last;
        }
    }
    last
}

/// The users `lsof -F u` names, one `u<uid>` line each.
#[cfg(any(target_os = "macos", test))]
#[must_use]
pub fn lsof_uids(out: &str) -> Vec<u32> {
    out.lines()
        .filter_map(|l| l.strip_prefix('u')?.trim().parse().ok())
        .collect()
}

/// Whether `lsof`'s listeners on a port allow it: at least one, all `me`'s.
///
/// # Errors
/// What was refused, in words.
#[cfg(any(target_os = "macos", test))]
pub fn check_lsof(uids: &[u32], port: u16, me: u32) -> Result<(), String> {
    if uids.is_empty() || uids.iter().any(|u| *u != me) {
        return Err(format!("refusing CDP port {port}: owned by another user"));
    }
    Ok(())
}

/// Checks this user listens on `port`, and no one else does.
///
/// # Errors
/// Another user listens there, or it couldn't be told.
#[cfg(target_os = "macos")]
pub fn check(port: u16, _client: u16) -> Result<(), String> {
    let run = |cmd: &str, args: &[&str]| {
        std::process::Command::new(cmd)
            .args(args)
            .stdin(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .output()
            .map(|o| String::from_utf8_lossy(&o.stdout).into_owned())
            .map_err(|e| format!("refusing CDP port {port}: {cmd}: {e}"))
    };
    let me: u32 = run("/usr/bin/id", &["-u"])?
        .trim()
        .parse()
        .map_err(|_| format!("refusing CDP port {port}: no user id"))?;
    let out = run(
        "/usr/sbin/lsof",
        &["-nP", &format!("-iTCP:{port}"), "-sTCP:LISTEN", "-F", "u"],
    )?;
    check_lsof(&lsof_uids(&out), port, me)
}

/// Elsewhere there is no check to make.
///
/// # Errors
/// Never.
#[cfg(not(any(target_os = "linux", target_os = "macos")))]
pub fn check(_port: u16, _client: u16) -> Result<(), String> {
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Rows as the kernel prints them, for a little-endian machine.
    const TCP: &str = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:2406 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 11 1 0 100 0 0 10 0
   1: 0100007F:2406 0100007F:D431 01 00000000:00000000 00:00000000 00000000  1000        0 12 1 0 20 4 30 10 -1
   2: 0100007F:D431 0100007F:2406 01 00000000:00000000 00:00000000 00000000  1000        0 13 1 0 20 4 30 10 -1
   3: 00000000:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 14 1 0 100 0 0 10 0
   4: 0100007F:1F90 0100007F:D432 03 00000000:00000000 00:00000000 00000000  1001        0 0 1 0 20 4 30 10 -1
   5: 0500A8C0:2382 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 15 1 0 100 0 0 10 0
";

    const TCP6: &str = "  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1002        0 16 1 0 100 0 0 10 0
   1: 0000000000000000FFFF00000100007F:0FA0 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 17 1 0 100 0 0 10 0
";

    fn all() -> Vec<Socket> {
        let mut s = parse_proc_net(TCP);
        s.extend(parse_proc_net(TCP6));
        s
    }

    #[test]
    #[cfg(target_endian = "little")]
    fn proc_net_rows_are_read_in_this_machines_byte_order() {
        let s = all();
        assert_eq!(s.len(), 8, "the header lines are skipped");
        assert_eq!(s[0].local, "127.0.0.1:9222".parse().unwrap());
        assert_eq!(s[0].state, LISTEN);
        assert_eq!(s[0].uid, 1000);
        assert_eq!(s[1].remote, "127.0.0.1:54321".parse().unwrap());
        assert_eq!(s[3].local, "0.0.0.0:8080".parse().unwrap());
        assert_eq!(s[5].local, "192.168.0.5:9090".parse().unwrap());
        assert_eq!(s[6].local, "[::]:3000".parse().unwrap());
        assert_eq!(s[7].local, "[::ffff:127.0.0.1]:4000".parse().unwrap());
        assert_eq!(parse_proc_net("header\n 0: nonsense\n"), []);
    }

    #[test]
    fn the_effective_user_is_the_uid_lines_second() {
        let status = "Name:\tmixtaped\nUid:\t1000\t1001\t1000\t1000\nGid:\t100\t100\t100\t100\n";
        assert_eq!(effective_uid(status), Some(1001));
        assert_eq!(effective_uid("Name:\tx\n"), None);
    }

    #[test]
    #[cfg(target_endian = "little")]
    fn a_port_this_user_listens_on_is_allowed() {
        // The browser on 127.0.0.1:9222, and this connection's server end.
        assert_eq!(check_sockets(&all(), 9222, Some(54321), 1000), Ok(()));
        // Listeners only.
        assert_eq!(check_sockets(&all(), 9222, None, 1000), Ok(()));
        // IPv4 mapped loopback, this user's.
        assert_eq!(check_sockets(&all(), 4000, None, 1000), Ok(()));
    }

    #[test]
    #[cfg(target_endian = "little")]
    fn another_users_listener_is_refused() {
        // A wildcard IPv4 listener of user 1001, and its handshake-queue server end.
        let err = check_sockets(&all(), 8080, Some(54322), 1000).unwrap_err();
        assert_eq!(err, "refusing CDP port 8080: owned by another user");
        assert!(check_sockets(&all(), 8080, None, 1000).is_err());
        // An IPv6 wildcard of user 1002 reaches 127.0.0.1 too.
        assert!(check_sockets(&all(), 3000, None, 1000).is_err());
        // The same rows are fine for their own user.
        assert_eq!(check_sockets(&all(), 8080, Some(54322), 1001), Ok(()));
        // A listener on another address doesn't take 127.0.0.1's connections.
        assert_eq!(check_sockets(&all(), 9090, None, 1000), Ok(()));
        // The server end being another user's is refused even with no listener left.
        let end_only: Vec<Socket> = all().into_iter().filter(|s| s.state != LISTEN).collect();
        assert!(check_sockets(&end_only, 8080, Some(54322), 1000).is_err());
    }

    #[test]
    #[cfg(target_endian = "little")]
    fn a_connection_whose_server_end_isnt_listed_is_refused() {
        let err = check_sockets(&all(), 9222, Some(1), 1000).unwrap_err();
        assert!(err.contains("couldn't tell"), "{err}");
    }

    #[test]
    fn lsof_must_show_this_users_listener_and_no_one_elses() {
        let out = "p123\nu501\np456\nu501\n";
        assert_eq!(lsof_uids(out), [501, 501]);
        assert_eq!(check_lsof(&lsof_uids(out), 9222, 501), Ok(()));
        assert!(check_lsof(&lsof_uids("p9\nu502\np123\nu501\n"), 9222, 501).is_err());
        assert!(
            check_lsof(&[], 9222, 501).is_err(),
            "a listener lsof can't see isn't this user's"
        );
    }

    #[test]
    #[cfg(target_os = "linux")]
    fn a_real_listener_of_this_process_is_allowed() {
        let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let port = l.local_addr().unwrap().port();
        let c = std::net::TcpStream::connect(("127.0.0.1", port)).unwrap();
        let client = c.local_addr().unwrap().port();
        assert_eq!(check(port, client), Ok(()));
        let (_accepted, _) = l.accept().unwrap();
        assert_eq!(check(port, client), Ok(()));
    }
}
