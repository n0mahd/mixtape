//! `mxtp wake`: starts a pass as soon as the hub stores a newer update, instead of
//! waiting for the next minute's timer (decision "Instant sync wake over server-sent
//! events").
//!
//! It holds `GET <hub>/api/events` open with this login's machine token and hears one
//! thing: the newest update's number (`event: release`, `data: {"latest":N}`). When that is
//! higher than the update this login last applied, it starts one ordinary pass through a
//! fixed command that takes nothing from the network: `systemctl --user start --no-block
//! mxtp.service`, `launchctl kickstart` of mxtp's launchd agent, or this program's
//! own `run`. When `mxtp daemon` runs for this login, it pokes the daemon's socket
//! instead (a connection that carries nothing, [`crate::daemon::poke`]), and falls back to
//! the command when nothing listens there. The pass fetches, verifies and applies as
//! always. The listener reads `client.toml` and `state.json` and writes nothing: no harness
//! file, no manifest, no state.
//!
//! A hub that floods numbers can start a pass at most once every [`COOLDOWN`]; the same
//! update starts at most [`TRIES_PER_UPDATE`] passes (one may land while a timer's pass
//! holds the lock), and after that the minute timer, which always stays on, takes over.
//! Lost connections are tried again after 1, 2, 4… up to 60 seconds; an unpaired login
//! (401) says so once and waits a minute between tries.

use std::path::PathBuf;
use std::process::{Command, ExitCode, Stdio};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

use mixtape_core::distribution::{PROTOCOL_HEADER, PROTOCOL_VERSION};
use serde::Deserialize;

use crate::config::{Config, Paths, State};

/// The least time between two passes this listener starts.
pub const COOLDOWN: Duration = Duration::from_secs(5);
/// The least time before the same update starts another pass.
pub const RETRY_SAME: Duration = Duration::from_secs(20);
/// Passes one update may start; the timer covers the rest.
pub const TRIES_PER_UPDATE: u32 = 3;
/// A stream silent this long is dead (the hub sends a comment every 25 seconds).
pub const IDLE: Duration = Duration::from_secs(90);
const CONNECT: Duration = Duration::from_secs(10);
/// Waiting between tries while this login isn't paired.
pub const UNPAIRED_WAIT: Duration = Duration::from_mins(1);
/// The longest a line (or one event's data) may be; a longer one ends the connection.
const MAX_LINE: usize = 4096;
/// launchd's name for mxtp's own agent (`deploy/mxtp.plist`).
const LAUNCHD_LABEL: &str = "dev.mxtp.mxtp";
/// Legacy launchd label on machines that self-updated `mxtp` before re-running `/install`.
const LEGACY_LAUNCHD_LABEL: &str = "dev.mixtapeai.mixtaped";

// ---------------------------------------------------------------- reading the stream

/// Reads server-sent events as they arrive and keeps only `release` events whose data is
/// `{"latest": N}`. Every other event, comment and field is passed over; extra JSON
/// fields are ignored.
#[derive(Debug, Default)]
pub struct Parser {
    line: Vec<u8>,
    event: String,
    data: String,
    /// The last chunk ended in `\r`: a `\n` starting the next one belongs to it.
    after_cr: bool,
}

#[derive(Deserialize)]
struct Latest {
    latest: u64,
}

/// A line or an event's data longer than the listener reads.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct TooLong;

impl Parser {
    /// Takes the next bytes of the stream; returns the numbers of the release events they
    /// complete, in order.
    ///
    /// # Errors
    /// A line or one event's data over 4 KiB: the hub never sends one.
    pub fn feed(&mut self, bytes: &[u8]) -> Result<Vec<u64>, TooLong> {
        let mut out = Vec::new();
        for &b in bytes {
            let after_cr = std::mem::take(&mut self.after_cr);
            match b {
                b'\n' if after_cr => {}
                b'\n' | b'\r' => {
                    self.after_cr = b == b'\r';
                    let line = std::mem::take(&mut self.line);
                    if let Some(n) = self.line_done(&line)? {
                        out.push(n);
                    }
                }
                _ => {
                    if self.line.len() >= MAX_LINE {
                        return Err(TooLong);
                    }
                    self.line.push(b);
                }
            }
        }
        Ok(out)
    }

    fn line_done(&mut self, line: &[u8]) -> Result<Option<u64>, TooLong> {
        if line.is_empty() {
            let event = std::mem::take(&mut self.event);
            let data = std::mem::take(&mut self.data);
            return Ok((event == "release")
                .then(|| serde_json::from_str::<Latest>(&data).ok())
                .flatten()
                .map(|l| l.latest));
        }
        let line = String::from_utf8_lossy(line);
        if line.starts_with(':') {
            return Ok(None);
        }
        let (field, value) = line.split_once(':').unwrap_or((&line, ""));
        let value = value.strip_prefix(' ').unwrap_or(value);
        match field {
            "event" => value.clone_into(&mut self.event),
            "data" => {
                if self.data.len() + value.len() + 1 > MAX_LINE {
                    return Err(TooLong);
                }
                if !self.data.is_empty() {
                    self.data.push('\n');
                }
                self.data.push_str(value);
            }
            _ => {}
        }
        Ok(None)
    }
}

// ---------------------------------------------------------------- when to start a pass

/// What the listener does next.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Next {
    /// Start a pass now.
    Start,
    /// Nothing until then (or until the stream says something).
    At(Instant),
    /// Nothing until the stream says something.
    Idle,
}

/// Decides when a heard number starts a pass: only when it is higher than the update last
/// applied here, never twice within [`COOLDOWN`], the same update again only after
/// [`RETRY_SAME`] and at most [`TRIES_PER_UPDATE`] times.
#[derive(Debug, Default)]
pub struct Waker {
    newest: u64,
    last_start: Option<Instant>,
    /// The update the last pass was started for, and how many it started.
    tried: Option<(u64, u32)>,
}

impl Waker {
    /// The stream said the hub's newest update is `latest`.
    pub fn heard(&mut self, latest: u64) {
        self.newest = self.newest.max(latest);
    }

    /// What to do at `now`, given what this login last applied (read only when a number
    /// was heard).
    pub fn next(&mut self, applied: impl FnOnce() -> u64, now: Instant) -> Next {
        if self.newest == 0 || self.newest <= applied() {
            return Next::Idle;
        }
        let n = self.newest;
        let (tries, gap) = match self.tried {
            Some((m, t)) if m == n => (t, RETRY_SAME),
            _ => (0, COOLDOWN),
        };
        if tries >= TRIES_PER_UPDATE {
            return Next::Idle;
        }
        if let Some(at) = self.last_start.map(|l| l + gap)
            && at > now
        {
            return Next::At(at);
        }
        self.last_start = Some(now);
        self.tried = Some((n, tries + 1));
        Next::Start
    }
}

/// Waits between connection tries: 1, 2, 4… seconds, at most a minute; back to one once
/// a connection said something.
#[derive(Debug, Default)]
pub struct Backoff {
    failures: u32,
}

impl Backoff {
    /// The wait before the next try.
    pub fn wait(&mut self) -> Duration {
        let wait = Duration::from_secs(1u64 << self.failures.min(6)).min(Duration::from_mins(1));
        self.failures = self.failures.saturating_add(1);
        wait
    }

    pub fn reset(&mut self) {
        self.failures = 0;
    }
}

// ---------------------------------------------------------------- starting a pass

/// How a pass is started: a fixed command, never anything the hub sent.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Trigger {
    /// `systemctl --user start --no-block mxtp.service` (falling back to legacy `mixtaped.service`)
    Systemd,
    /// `launchctl kickstart gui/<uid>/dev.mxtp.mxtp` (or `user/<uid>`, falling back to legacy)
    Launchd,
    /// This program's own `run`, as a child.
    Exec,
}

impl Trigger {
    /// `--trigger=` values: `systemd`, `launchd`, `exec`.
    #[must_use]
    pub fn parse(text: &str) -> Option<Self> {
        match text {
            "systemd" => Some(Self::Systemd),
            "launchd" => Some(Self::Launchd),
            "exec" => Some(Self::Exec),
            _ => None,
        }
    }

    /// launchd on macOS; systemd when this runs under it or the login has a user bus;
    /// otherwise a child `run`.
    #[must_use]
    pub fn detect() -> Self {
        if cfg!(target_os = "macos") {
            return Self::Launchd;
        }
        let bus = std::env::var_os("XDG_RUNTIME_DIR")
            .map(PathBuf::from)
            .is_some_and(|d| d.join("bus").exists());
        if std::env::var_os("INVOCATION_ID").is_some() || bus {
            Self::Systemd
        } else {
            Self::Exec
        }
    }
}

/// Starts passes. Tests stand in for it, so nothing is run.
pub trait Start {
    /// Whether a pass this listener started is still running (only `exec` knows).
    fn busy(&self) -> bool;
    /// Starts one pass.
    ///
    /// # Errors
    /// The command couldn't be run or said no.
    fn start(&mut self) -> Result<(), String>;
}

/// Starts passes with a [`Trigger`], or by poking `mxtp daemon` when one listens.
#[derive(Debug)]
pub struct Runner {
    trigger: Trigger,
    running: Arc<AtomicBool>,
    daemon: Option<PathBuf>,
}

impl Runner {
    #[must_use]
    pub fn new(trigger: Trigger) -> Self {
        Self {
            trigger,
            running: Arc::new(AtomicBool::new(false)),
            daemon: None,
        }
    }

    /// Pokes the daemon's socket at `socket` first, when one listens there.
    #[must_use]
    pub fn poking(mut self, socket: PathBuf) -> Self {
        self.daemon = Some(socket);
        self
    }
}

/// How a pass was started.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Started {
    /// `mxtp daemon` was poked; it runs the pass.
    Poked,
    /// The fixed command ran.
    Command,
}

/// Pokes the daemon at `socket` when one listens there, else runs `command`.
///
/// # Errors
/// Nothing listens and `command` failed.
pub fn poke_or(
    socket: Option<&std::path::Path>,
    command: impl FnOnce() -> Result<(), String>,
) -> Result<Started, String> {
    if socket.is_some_and(|s| crate::daemon::poke(s).is_ok()) {
        return Ok(Started::Poked);
    }
    command().map(|()| Started::Command)
}

fn ran(cmd: &mut Command) -> Result<(), String> {
    let status = cmd
        .stdin(Stdio::null())
        .status()
        .map_err(|e| e.to_string())?;
    if status.success() {
        Ok(())
    } else {
        Err(format!("it exited with {status}"))
    }
}

fn uid() -> Result<String, String> {
    let out = Command::new("id")
        .arg("-u")
        .output()
        .map_err(|e| e.to_string())?;
    let uid = String::from_utf8_lossy(&out.stdout).trim().to_owned();
    if out.status.success() && !uid.is_empty() && uid.bytes().all(|b| b.is_ascii_digit()) {
        Ok(uid)
    } else {
        Err("id -u gave no user id".to_owned())
    }
}

impl Start for Runner {
    fn busy(&self) -> bool {
        self.running.load(Ordering::SeqCst)
    }

    fn start(&mut self) -> Result<(), String> {
        let socket = self.daemon.clone();
        poke_or(socket.as_deref(), || self.command()).map(|_| ())
    }
}

impl Runner {
    fn command(&mut self) -> Result<(), String> {
        match self.trigger {
            Trigger::Systemd => ran(Command::new("systemctl").args([
                "--user",
                "start",
                "--no-block",
                "mxtp.service",
            ]))
            .or_else(|_| {
                // Fallback for machines that self-updated mxtp before migrating units.
                ran(Command::new("systemctl").args([
                    "--user",
                    "start",
                    "--no-block",
                    "mixtaped.service",
                ]))
            }),
            Trigger::Launchd => {
                let uid = uid()?;
                // gui/ is the logged-in desktop session; over SSH only user/ exists.
                // Fall back to legacy dev.mixtapeai.mixtaped for self-updated Macs before re-install.
                let mut last_err = None;
                for label in [LAUNCHD_LABEL, LEGACY_LAUNCHD_LABEL] {
                    for domain in ["gui", "user"] {
                        match ran(Command::new("launchctl")
                            .arg("kickstart")
                            .arg(format!("{domain}/{uid}/{label}")))
                        {
                            Ok(()) => return Ok(()),
                            Err(e) => last_err = Some(e),
                        }
                    }
                }
                Err(last_err.unwrap_or_else(|| "launchctl kickstart failed".to_owned()))
            }
            Trigger::Exec => {
                let exe = std::env::current_exe().map_err(|e| e.to_string())?;
                let mut child = Command::new(exe)
                    .arg("run")
                    .stdin(Stdio::null())
                    .spawn()
                    .map_err(|e| e.to_string())?;
                self.running.store(true, Ordering::SeqCst);
                let running = Arc::clone(&self.running);
                std::thread::spawn(move || {
                    let _ = child.wait();
                    running.store(false, Ordering::SeqCst);
                });
                Ok(())
            }
        }
    }
}

// ---------------------------------------------------------------- the connection

/// How one connection ended.
#[derive(Debug, PartialEq, Eq)]
pub enum Ended {
    /// The hub said 401: this login isn't paired (any more).
    Unpaired,
    /// The connection failed or closed; `heard` when it said something first.
    Lost { heard: bool, why: String },
}

fn http_client() -> Result<reqwest::Client, String> {
    let mut headers = reqwest::header::HeaderMap::new();
    headers.insert(PROTOCOL_HEADER, PROTOCOL_VERSION.into());
    // No total timeout: the stream stays open. A connect timeout, and a read timeout the
    // hub's 25-second comments keep from firing while the connection lives.
    reqwest::Client::builder()
        .user_agent(format!("mxtp/{}", mixtape_core::version::current_version()))
        .default_headers(headers)
        .connect_timeout(CONNECT)
        .read_timeout(IDLE)
        .build()
        .map_err(|e| e.to_string())
}

/// The update this login last applied, from `state.json` (0 when none or unreadable).
fn applied(paths: &Paths) -> u64 {
    State::load(&paths.state)
        .ok()
        .and_then(|s| s.last_applied)
        .unwrap_or(0)
}

/// Holds one stream open, starting passes as numbers arrive, until it ends.
pub async fn listen(
    http: &reqwest::Client,
    hub: &str,
    token: &str,
    applied: &dyn Fn() -> u64,
    waker: &mut Waker,
    starter: &mut dyn Start,
    opened: &mut dyn FnMut(),
) -> Ended {
    let lost = |heard, why: String| Ended::Lost { heard, why };
    let url = format!("{}/api/events", hub.trim_end_matches('/'));
    let resp = match http
        .get(&url)
        .bearer_auth(token)
        .header(reqwest::header::ACCEPT, "text/event-stream")
        .send()
        .await
    {
        Ok(r) => r,
        Err(e) => return lost(false, crate::http::Unreachable::from_error(&e).said),
    };
    match resp.status() {
        reqwest::StatusCode::UNAUTHORIZED => return Ended::Unpaired,
        s if !s.is_success() => return lost(false, format!("the hub answered {s}")),
        _ => opened(),
    }
    let mut resp = resp;
    let mut parser = Parser::default();
    let mut heard = false;
    loop {
        let wait = if starter.busy() {
            Next::At(Instant::now() + Duration::from_secs(1))
        } else {
            waker.next(applied, Instant::now())
        };
        let deadline = match wait {
            Next::Start => {
                match starter.start() {
                    Ok(()) => println!("The hub has a newer update; started a pass."),
                    Err(e) => eprintln!("problem: couldn't start a pass: {e}"),
                }
                continue;
            }
            Next::At(at) => Some(tokio::time::Instant::from_std(at)),
            Next::Idle => None,
        };
        let sleep = async {
            match deadline {
                Some(at) => tokio::time::sleep_until(at).await,
                None => std::future::pending().await,
            }
        };
        tokio::select! {
            chunk = resp.chunk() => match chunk {
                Ok(Some(bytes)) => {
                    heard = true;
                    match parser.feed(&bytes) {
                        Ok(numbers) => numbers.into_iter().for_each(|n| waker.heard(n)),
                        Err(TooLong) => return lost(heard, "the hub sent a line too long to be an event".to_owned()),
                    }
                }
                Ok(None) => return lost(heard, "the hub closed the stream".to_owned()),
                Err(e) => return lost(heard, crate::http::Unreachable::from_error(&e).said),
            },
            () = sleep => {}
        }
    }
}

/// `mxtp wake`: listens until stopped. Prints when it starts listening, when it loses
/// the hub or finds this login unpaired (once each until that changes), and each pass it
/// starts.
///
/// # Errors
/// If the async runtime or HTTP client can't be made.
pub fn run(paths: &Paths, trigger: Trigger) -> Result<ExitCode, String> {
    let http = http_client()?;
    let runtime = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .map_err(|e| e.to_string())?;
    let mut starter = Runner::new(trigger).poking(crate::daemon::socket_path(
        paths,
        crate::daemon::runtime_dir().as_deref(),
    ));
    let mut waker = Waker::default();
    let mut backoff = Backoff::default();
    // The last problem said, so an outage is said once; and whether "Listening" was.
    let mut said: Option<String> = None;
    let mut listening = false;
    runtime.block_on(async {
        loop {
            // Read each time, so pairing again needs no restart.
            let (line, wait) = match Config::load(&paths.config) {
                Err(e) => (
                    format!("not paired ({e}); waiting to be paired"),
                    UNPAIRED_WAIT,
                ),
                Ok(config) => {
                    let hub = config.hub.as_str();
                    let mut opened = || {
                        if !listening {
                            println!("Listening to {hub} for new updates.");
                            listening = true;
                        }
                        said = None;
                    };
                    let ended = listen(
                        &http,
                        hub,
                        &config.token,
                        &|| applied(paths),
                        &mut waker,
                        &mut starter,
                        &mut opened,
                    )
                    .await;
                    match ended {
                        Ended::Unpaired => (
                            format!(
                                "{hub} says this login isn't paired; waiting to be paired again"
                            ),
                            UNPAIRED_WAIT,
                        ),
                        Ended::Lost { heard, why } => {
                            if heard {
                                backoff.reset();
                            }
                            (format!("lost {hub} ({why}); trying again"), backoff.wait())
                        }
                    }
                }
            };
            if said.as_deref() != Some(line.as_str()) {
                eprintln!("{line}");
                said = Some(line);
                listening = false;
            }
            tokio::time::sleep(wait).await;
        }
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn numbers(chunks: &[&str]) -> Vec<u64> {
        let mut p = Parser::default();
        chunks
            .iter()
            .flat_map(|c| p.feed(c.as_bytes()).unwrap())
            .collect()
    }

    #[test]
    fn reads_release_numbers_and_nothing_else() {
        assert_eq!(numbers(&["event: release\ndata: {\"latest\":7}\n\n"]), [7]);
        // Split anywhere, with CRLF or CR line ends.
        assert_eq!(
            numbers(&[
                "eve",
                "nt: release\r",
                "\ndata: {\"lat",
                "est\": 8}\r\n\r",
                "\n"
            ]),
            [8]
        );
        assert_eq!(numbers(&["event:release\rdata:{\"latest\":9}\r\r"]), [9]);
        // Comments, other events, data without an event, bad JSON: passed over.
        assert_eq!(
            numbers(&[
                ": keepalive\n\n",
                "event: command\ndata: {\"latest\":1,\"run\":\"rm -rf ~\"}\n\n",
                "data: {\"latest\":2}\n\n",
                "event: release\ndata: {\"latest\":\"3\"}\n\n",
                "event: release\ndata: {\"latest\":-4}\n\n",
                "event: release\ndata: not json\n\n",
                "event: release\n\n",
                "id: 5\nretry: 1\n\n",
            ]),
            Vec::<u64>::new()
        );
        // Extra fields are ignored; the number is all that is read.
        assert_eq!(
            numbers(&[
                "event: release\nid: 1\ndata: {\"latest\":10,\"url\":\"https://elsewhere\"}\n\n"
            ]),
            [10]
        );
        // An event without its blank line yet isn't one.
        assert_eq!(
            numbers(&["event: release\ndata: {\"latest\":11}\n"]),
            Vec::<u64>::new()
        );
        // The event name doesn't carry over to the next event.
        assert_eq!(
            numbers(&["event: release\n\ndata: {\"latest\":12}\n\n"]),
            Vec::<u64>::new()
        );
    }

    #[test]
    fn a_line_too_long_ends_the_connection() {
        let mut p = Parser::default();
        assert_eq!(p.feed(&[b'x'; MAX_LINE + 1]), Err(TooLong));
        let mut p = Parser::default();
        let half = format!("data: {}\n", "x".repeat(MAX_LINE / 2));
        p.feed(half.as_bytes()).unwrap();
        assert_eq!(p.feed(half.as_bytes()), Err(TooLong), "one event's data");
    }

    #[test]
    fn starts_a_pass_only_for_a_newer_update() {
        let t0 = Instant::now();
        let mut w = Waker::default();
        assert_eq!(w.next(|| panic!("nothing heard: no read"), t0), Next::Idle);
        w.heard(4);
        assert_eq!(w.next(|| 4, t0), Next::Idle, "already applied");
        assert_eq!(w.next(|| 9, t0), Next::Idle, "applied a newer one");
        w.heard(5);
        assert_eq!(w.next(|| 4, t0), Next::Start);
        // A lower number heard later changes nothing.
        w.heard(2);
        assert_eq!(w.newest, 5);
    }

    #[test]
    fn a_flood_of_numbers_starts_a_pass_at_most_every_five_seconds() {
        let t0 = Instant::now();
        let mut w = Waker::default();
        let mut starts = Vec::new();
        // A hostile hub says a new number every 10 ms for a minute.
        for i in 0..6000u64 {
            let now = t0 + Duration::from_millis(i * 10);
            w.heard(i + 1);
            if w.next(|| 0, now) == Next::Start {
                starts.push(now);
            }
        }
        assert!(starts.len() <= 13, "{} starts", starts.len());
        assert!(
            starts.len() >= 11,
            "still keeps up: {} starts",
            starts.len()
        );
        for pair in starts.windows(2) {
            assert!(pair[1] - pair[0] >= COOLDOWN, "{pair:?}");
        }
    }

    #[test]
    fn a_number_heard_during_the_cooldown_starts_a_pass_when_it_ends() {
        let t0 = Instant::now();
        let mut w = Waker::default();
        w.heard(1);
        assert_eq!(w.next(|| 0, t0), Next::Start);
        w.heard(2);
        let soon = t0 + Duration::from_secs(1);
        assert_eq!(w.next(|| 0, soon), Next::At(t0 + COOLDOWN));
        assert_eq!(w.next(|| 0, t0 + COOLDOWN), Next::Start);
    }

    #[test]
    fn the_same_update_starts_a_few_passes_then_leaves_it_to_the_timer() {
        let t0 = Instant::now();
        let mut w = Waker::default();
        w.heard(3);
        let mut now = t0;
        let mut starts = 0;
        for _ in 0..100 {
            match w.next(|| 2, now) {
                Next::Start => starts += 1,
                Next::At(at) => {
                    assert!(at - now <= RETRY_SAME);
                    now = at;
                }
                Next::Idle => break,
            }
        }
        assert_eq!(starts, TRIES_PER_UPDATE);
        assert_eq!(now - t0, RETRY_SAME * (TRIES_PER_UPDATE - 1));
        assert_eq!(w.next(|| 2, now + Duration::from_hours(1)), Next::Idle);
        // A newer update starts again.
        w.heard(4);
        assert_eq!(w.next(|| 2, now + Duration::from_hours(1)), Next::Start);
    }

    #[test]
    fn backs_off_to_a_minute_and_starts_over_after_a_good_connection() {
        let mut b = Backoff::default();
        let waits: Vec<u64> = (0..9).map(|_| b.wait().as_secs()).collect();
        assert_eq!(waits, [1, 2, 4, 8, 16, 32, 60, 60, 60]);
        b.reset();
        assert_eq!(b.wait().as_secs(), 1);
    }

    #[test]
    fn a_listening_daemon_is_poked_and_without_one_the_command_runs() {
        let tmp = tempfile::tempdir().unwrap();
        let socket = tmp.path().join("run").join(crate::daemon::SOCKET);
        let mut ran = 0;
        // No daemon: the command, as before.
        assert_eq!(
            poke_or(Some(&socket), || {
                ran += 1;
                Ok(())
            }),
            Ok(Started::Command)
        );
        assert_eq!(poke_or(None, || Err("no".into())), Err("no".to_owned()));
        // A daemon listening: poked, and nothing else runs.
        let listener = crate::daemon::listen(&socket).unwrap();
        assert_eq!(
            poke_or(Some(&socket), || {
                ran += 1;
                Ok(())
            }),
            Ok(Started::Poked)
        );
        assert_eq!(ran, 1);
        listener.accept().unwrap();
        // It stopped: back to the command.
        drop(listener);
        assert_eq!(poke_or(Some(&socket), || Ok(())), Ok(Started::Command));
    }

    #[test]
    fn triggers_are_named_on_the_command_line() {
        assert_eq!(Trigger::parse("systemd"), Some(Trigger::Systemd));
        assert_eq!(Trigger::parse("launchd"), Some(Trigger::Launchd));
        assert_eq!(Trigger::parse("exec"), Some(Trigger::Exec));
        assert_eq!(Trigger::parse("sh -c x"), None);
    }

    // ------------------------------------------------ against a stand-in hub

    /// Counts passes instead of starting them.
    #[derive(Default)]
    struct Counted(u32);

    impl Start for Counted {
        fn busy(&self) -> bool {
            false
        }
        fn start(&mut self) -> Result<(), String> {
            self.0 += 1;
            Ok(())
        }
    }

    /// A hub on 127.0.0.1 that answers one request with `answer`, then closes, and hands
    /// back the request it read.
    fn stand_in(answer: &'static str) -> (String, std::thread::JoinHandle<String>) {
        use std::io::{Read as _, Write as _};
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let hub = format!("http://{}", listener.local_addr().unwrap());
        let served = std::thread::spawn(move || {
            let (mut conn, _) = listener.accept().unwrap();
            let mut request = Vec::new();
            let mut buf = [0; 1024];
            while !request.windows(4).any(|w| w == b"\r\n\r\n") {
                let n = conn.read(&mut buf).unwrap();
                request.extend_from_slice(&buf[..n]);
            }
            conn.write_all(answer.as_bytes()).unwrap();
            String::from_utf8(request).unwrap()
        });
        (hub, served)
    }

    fn listen_once(hub: &str, applied: u64, waker: &mut Waker, starter: &mut Counted) -> Ended {
        let runtime = tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
            .unwrap();
        let http = http_client().unwrap();
        runtime.block_on(listen(
            &http,
            hub,
            "tok",
            &|| applied,
            waker,
            starter,
            &mut || {},
        ))
    }

    #[test]
    fn an_unpaired_login_is_told_apart_and_starts_nothing() {
        let (hub, served) =
            stand_in("HTTP/1.1 401 Unauthorized\r\ncontent-length: 0\r\nconnection: close\r\n\r\n");
        let mut starter = Counted::default();
        let ended = listen_once(&hub, 0, &mut Waker::default(), &mut starter);
        assert_eq!(ended, Ended::Unpaired);
        assert_eq!(starter.0, 0);
        let request = served.join().unwrap().to_lowercase();
        assert!(request.starts_with("get /api/events "), "{request}");
        assert!(request.contains("authorization: bearer tok"), "{request}");
        assert!(
            request.contains(&format!(
                "user-agent: mxtp/{}",
                mixtape_core::version::current_version()
            )),
            "{request}"
        );
    }

    #[test]
    fn a_newer_number_starts_one_pass_and_a_closed_stream_is_a_lost_connection() {
        let (hub, served) = stand_in(
            "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\nconnection: close\r\n\r\n\
             : keepalive\n\nevent: release\ndata: {\"latest\":6}\n\nevent: release\ndata: {\"latest\":6}\n\n",
        );
        let mut starter = Counted::default();
        let mut waker = Waker::default();
        let ended = listen_once(&hub, 5, &mut waker, &mut starter);
        served.join().unwrap();
        assert!(
            matches!(ended, Ended::Lost { heard: true, .. }),
            "{ended:?}"
        );
        assert_eq!(starter.0, 1, "one pass for update 6");

        // Already applied: no pass.
        let (hub, served) = stand_in(
            "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\nconnection: close\r\n\r\n\
             event: release\ndata: {\"latest\":6}\n\n",
        );
        let mut starter = Counted::default();
        listen_once(&hub, 6, &mut Waker::default(), &mut starter);
        served.join().unwrap();
        assert_eq!(starter.0, 0);
    }

    #[test]
    fn a_hub_that_refuses_or_isnt_there_is_a_lost_connection() {
        let (hub, served) = stand_in(
            "HTTP/1.1 429 Too Many Requests\r\ncontent-length: 0\r\nconnection: close\r\n\r\n",
        );
        let ended = listen_once(&hub, 0, &mut Waker::default(), &mut Counted::default());
        served.join().unwrap();
        assert!(
            matches!(ended, Ended::Lost { heard: false, ref why } if why.contains("429")),
            "{ended:?}"
        );
        // Nothing listening there.
        let port = std::net::TcpListener::bind("127.0.0.1:0")
            .unwrap()
            .local_addr()
            .unwrap()
            .port();
        let ended = listen_once(
            &format!("http://127.0.0.1:{port}"),
            0,
            &mut Waker::default(),
            &mut Counted::default(),
        );
        assert!(
            matches!(ended, Ended::Lost { heard: false, .. }),
            "{ended:?}"
        );
    }
}
