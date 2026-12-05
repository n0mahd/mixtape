//! The time a pass runs at, and whether this machine's clock can be trusted to judge a
//! delegation's expiry.
//!
//! A delegated update ([`mixtape_verify::TrustLevel::Delegated`]) is accepted only until its
//! delegation expires, judged by this machine's wall clock. A machine with no real-time
//! clock (a Raspberry Pi) can boot with a stale time and would take an expired delegation
//! as live. So when the clock says it isn't synchronized yet, a pass refuses delegated
//! updates and still takes owner-signed ones (whose signature doesn't expire).
//!
//! On Linux the kernel's own flag answers, through `timedatectl` (`NTPSynchronized`, the
//! kernel's `STA_UNSYNC` bit, the same whichever of systemd-timesyncd, chrony or ntpd keeps
//! time). Where nothing answers (macOS, a container without systemd), the clock is taken
//! as it is, as before: only a clock known to be unsynchronized refuses.
//!
//! Asking costs a program start and, the first time, a D-Bus activation of
//! `systemd-timedated` (tens of milliseconds). So the answer is kept in memory
//! ([`cached`]): `mixtaped daemon` refreshes it in the background ([`keep_fresh`]), so a pass
//! started for a new update finds it ready, and a one-shot `mixtaped run` starts asking as
//! soon as it hears of a new delegated update ([`start_asking`]), while it checks the
//! update and its build. Only a "yes" is ever taken from memory, and only for
//! [`FRESH`]; anything else is asked again when it matters.

use std::sync::Mutex;
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

/// When a pass runs, and how to ask whether the clock is synchronized. Asked only when a
/// new delegated update arrives, so an idle pass runs no program.
#[derive(Clone, Copy, Debug)]
pub struct Clock {
    /// Unix seconds.
    pub now: u64,
    /// `Some(false)`: known not to be synchronized. `None`: nothing could tell.
    pub synchronized: fn() -> Option<bool>,
}

impl Clock {
    /// A pass at `now` that never asks (tests, previews): the clock is taken as it is.
    #[must_use]
    pub fn at(now: u64) -> Self {
        Self {
            now,
            synchronized: unknown,
        }
    }

    /// The machine's wall clock, asking [`synchronized`].
    #[must_use]
    pub fn system() -> Self {
        Self {
            now: std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map_or(0, |d| d.as_secs()),
            synchronized,
        }
    }
}

/// Nothing tells whether the clock is synchronized.
#[must_use]
pub fn unknown() -> Option<bool> {
    None
}

/// Whether the kernel says the clock is synchronized (Linux, `timedatectl`). None where
/// nothing can tell.
#[must_use]
pub fn synchronized() -> Option<bool> {
    if !cfg!(target_os = "linux") {
        return None;
    }
    let out = std::process::Command::new("timedatectl")
        .args(["show", "--property=NTPSynchronized", "--value"])
        .stdin(std::process::Stdio::null())
        .stderr(std::process::Stdio::null())
        .output()
        .ok()
        .filter(|o| o.status.success())?;
    parse(&String::from_utf8_lossy(&out.stdout))
}

/// How long a remembered "synchronized" answer is taken without asking again.
pub const FRESH: Duration = Duration::from_mins(5);

/// What was last heard from [`synchronized`], and an asking in flight.
#[derive(Debug, Default)]
struct Cache {
    /// When it was heard, and the answer.
    heard: Option<(Instant, Option<bool>)>,
    pending: Option<JoinHandle<Option<bool>>>,
}

impl Cache {
    /// The answer at `now`: a "yes" heard within [`FRESH`], else what an asking in flight
    /// gives, else `ask`'s answer now. Only "yes" is kept for later.
    fn answer(&mut self, now: Instant, ask: fn() -> Option<bool>) -> Option<bool> {
        if let Some((at, Some(true))) = self.heard
            && now.saturating_duration_since(at) < FRESH
        {
            return Some(true);
        }
        let answer = match self.pending.take() {
            Some(asking) => asking.join().unwrap_or(None),
            None => ask(),
        };
        self.heard = Some((now, answer));
        answer
    }

    /// Starts asking in the background unless an answer is fresh or one is on its way.
    fn start(&mut self, now: Instant, ask: fn() -> Option<bool>) {
        let fresh = matches!(self.heard, Some((at, Some(true))) if now.saturating_duration_since(at) < FRESH);
        if !fresh && self.pending.is_none() {
            self.pending = Some(std::thread::spawn(ask));
        }
    }

    fn heard(&mut self, now: Instant, answer: Option<bool>) {
        self.heard = Some((now, answer));
    }
}

static CACHE: Mutex<Cache> = Mutex::new(Cache {
    heard: None,
    pending: None,
});

fn cache() -> std::sync::MutexGuard<'static, Cache> {
    CACHE
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
}

/// [`synchronized`], from memory when a "yes" was heard within [`FRESH`] (a pass's
/// `Clock::synchronized` in `mixtaped run` and `mixtaped daemon`).
#[must_use]
pub fn cached() -> Option<bool> {
    cache().answer(Instant::now(), synchronized)
}

/// Starts asking [`synchronized`] in the background, so [`cached`] has the answer ready
/// (a one-shot run that heard of a new delegated update).
pub fn start_asking() {
    cache().start(Instant::now(), synchronized);
}

/// Asks [`synchronized`] now and then in the background, for as long as this process runs
/// (`mixtaped daemon`), so a pass never waits for it.
pub fn keep_fresh(every: Duration) {
    std::thread::spawn(move || {
        loop {
            let answer = synchronized();
            cache().heard(Instant::now(), answer);
            std::thread::sleep(every);
        }
    });
}

/// `timedatectl show --property=NTPSynchronized --value`'s answer.
fn parse(text: &str) -> Option<bool> {
    match text.trim() {
        "yes" => Some(true),
        "no" => Some(false),
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_timedatectls_answer() {
        assert_eq!(parse("yes\n"), Some(true));
        assert_eq!(parse("no\n"), Some(false));
        assert_eq!(parse(""), None);
        assert_eq!(parse("NTPSynchronized=yes"), None);
    }

    #[allow(clippy::unnecessary_wraps)]
    fn yes() -> Option<bool> {
        Some(true)
    }
    #[allow(clippy::unnecessary_wraps)]
    fn no() -> Option<bool> {
        Some(false)
    }
    fn never() -> Option<bool> {
        panic!("asked when a fresh answer was there")
    }

    #[test]
    fn a_yes_is_remembered_for_a_while_and_anything_else_is_asked_again() {
        let t0 = Instant::now();
        let mut c = Cache::default();
        assert_eq!(c.answer(t0, yes), Some(true));
        assert_eq!(c.answer(t0 + Duration::from_secs(60), never), Some(true));
        // Stale: asked again, and a "no" is never taken from memory.
        assert_eq!(c.answer(t0 + FRESH, no), Some(false));
        assert_eq!(c.answer(t0 + FRESH, yes), Some(true));
        let mut c = Cache::default();
        c.heard(t0, None);
        assert_eq!(c.answer(t0, no), Some(false), "unknown is asked again");
    }

    #[test]
    fn an_answer_asked_for_early_is_the_one_used() {
        let t0 = Instant::now();
        let mut c = Cache::default();
        c.start(t0, no);
        assert!(c.pending.is_some());
        assert_eq!(c.answer(t0, never), Some(false));
        assert!(c.pending.is_none());
        // A fresh yes needs no asking at all.
        c.heard(t0, Some(true));
        c.start(t0, never);
        assert!(c.pending.is_none());
    }

    #[test]
    fn a_test_clock_never_asks() {
        assert_eq!((Clock::at(5).synchronized)(), None);
    }
}
