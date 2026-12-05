//! Background sync's worker: the delegated update that follows a save, built, pushed and
//! stored off the request (decisions "Coalesced Live release worker" and 0108).
//!
//! A save commits under the git lock, asks the worker for a round ([`Worker::request`])
//! and answers the page as soon as that round's checks have a verdict: signed, or waiting
//! for the passkey. The push to Knowledge's remote, which can take seconds over ssh, runs
//! after the answer. Saves made while a push runs are covered together by the next round,
//! so five quick toggles make one or two updates, never five.
//!
//! Each round, in this order (the order is the security argument):
//!
//! 1. **Check and sign, under the git lock.** Take the time *after* the lock (an expired or
//!    revoked delegation can never sign), note which requests the round covers, pin the
//!    exact commit `C`, and check what the delegation's scope allows. Under the full scope
//!    of seamless background sync (decision 0108) that is everything but a change to the
//!    trusted passkeys (the builds machines run are carried forward unchanged, and a key
//!    in `mcp.toml` is never pushed). Under a routine-only delegation from before, every
//!    commit since the last update is checked for provenance and the whole range for
//!    routine scope (an agent's `mcp` commit, an outside commit, or a hook, MCP server,
//!    script or build anywhere in it stops the whole batch for the owner's tap). Then
//!    sign and verify the update in memory, as a machine will.
//! 2. **Push, outside the lock.** Only `C`, by id (`C:refs/heads/<branch>`, never `HEAD`).
//! 3. **Store, under the lock again.** With a fresh time: the delegation must still be
//!    active and still verify the signature, and no other update may have been stored
//!    since step 1. Only then is the update saved (which wakes machines). A failed push
//!    stores nothing, and the change stays waiting.
//!
//! If saves arrived meanwhile, the worker runs another round. Once an update is stored the
//! hub's MCP gateway reloads, so a new or edited MCP server goes live at once.
//!
//! Saves ask for a round themselves. Everything else that commits (an agent through
//! `/gateway/mixtape`, a `git commit` in a terminal) is noticed by [`watch`], which looks
//! at the repos' refs every 2 seconds, asks for a round when they moved, and retries a
//! push that failed with a growing pause, so an offline remote is never hammered.

use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant};

use mixtape_core::release::{DelegationScope, Manifest, SignedRelease, SourceId};
use sha2::{Digest as _, Sha256};
use tokio::sync::watch;

use super::{AutoReleaseOutcome, decode_manifest, has_owner_release};
use crate::edit::Writer;
use crate::{AppState, release};

/// What the checks of one round came to.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) enum Verdict {
    /// Signed as this update; being pushed and stored.
    Signed(u64),
    /// Settled without signing (waiting for the passkey, nothing new, no delegation).
    Settled(AutoReleaseOutcome),
}

/// The latest round: which requests it covered, its verdict, and its outcome once stored.
#[derive(Clone, Debug)]
struct Round {
    covered: u64,
    verdict: Verdict,
    outcome: Option<AutoReleaseOutcome>,
}

#[derive(Debug, Default)]
struct State {
    /// Requests made so far; each save adds one.
    requested: u64,
    /// A round loop is running.
    running: bool,
    /// The running round signed and is pushing.
    pushing: bool,
    last: Option<Round>,
}

/// One per hub ([`Writer::sync`]). Starts a round loop when asked while idle; the loop
/// ends when no request is left uncovered.
#[derive(Debug)]
pub(crate) struct Worker {
    state: Mutex<State>,
    changed: watch::Sender<()>,
}

impl Default for Worker {
    fn default() -> Self {
        Self {
            state: Mutex::default(),
            changed: watch::channel(()).0,
        }
    }
}

/// How a save answers the page.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) enum AfterSave {
    /// The checks signed it as this update (or found the machines have it already, as
    /// this latest update): it is on its way.
    Sending(u64),
    /// An earlier update is still pushing; the next round covers this save.
    Queued,
    /// It waits for the owner's passkey, or background sync is off.
    NeedsPasskey,
}

impl Worker {
    fn state(&self) -> std::sync::MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn update(&self, f: impl FnOnce(&mut State)) {
        f(&mut self.state());
        self.changed.send_replace(());
    }

    /// Whether a round is running, and the outcome of the last one that settled: what the
    /// transport bar's sync key, Home and Settings show.
    pub(crate) fn activity(&self) -> (bool, Option<AutoReleaseOutcome>) {
        let st = self.state();
        (st.running, st.last.as_ref().and_then(|r| r.outcome.clone()))
    }

    /// Asks for a round covering everything committed so far, starting the loop when it
    /// is idle. Returns the request's number.
    pub(crate) fn request(&self, s: &AppState, w: &Arc<Writer>) -> u64 {
        let (n, start) = {
            let mut st = self.state();
            st.requested += 1;
            let start = !st.running;
            st.running = true;
            (st.requested, start)
        };
        if start {
            tokio::spawn(run(s.clone(), Arc::clone(w)));
        }
        n
    }

    /// Waits until `ready` says something about the state, re-checking on each change.
    async fn wait<T>(&self, mut ready: impl FnMut(&State) -> Option<T>) -> T {
        let mut rx = self.changed.subscribe();
        loop {
            if let Some(v) = ready(&self.state()) {
                return v;
            }
            // The sender lives as long as the worker, which outlives this borrow.
            if rx.changed().await.is_err() {
                tokio::task::yield_now().await;
            }
        }
    }
}

/// The round loop: rounds until every request is covered, then stops.
async fn run(s: AppState, w: Arc<Writer>) {
    struct RunGuard(Arc<Writer>);
    impl Drop for RunGuard {
        fn drop(&mut self) {
            self.0.sync.update(|st| {
                st.running = false;
                st.pushing = false;
            });
        }
    }
    let _guard = RunGuard(Arc::clone(&w));
    loop {
        let (writer, sources) = (Arc::clone(&w), Arc::clone(&s.sources));
        let checked = tokio::task::spawn_blocking(move || check_and_sign(&writer, &sources))
            .await
            .unwrap_or_else(|_| {
                // The checks panicked: every request so far gets that answer (nothing was
                // signed), rather than a loop retrying the same panic.
                (
                    w.sync.state().requested,
                    Checked::Settled(AutoReleaseOutcome::Failed(
                        "background sync stopped unexpectedly".to_owned(),
                    )),
                )
            });
        let covered = match checked {
            (covered, Checked::Settled(outcome)) => {
                w.sync.update(|st| {
                    st.last = Some(Round {
                        covered,
                        verdict: Verdict::Settled(outcome.clone()),
                        outcome: Some(outcome),
                    });
                });
                covered
            }
            (covered, Checked::Signed(signed)) => {
                let number = signed.number;
                w.sync.update(|st| {
                    st.pushing = true;
                    st.last = Some(Round {
                        covered,
                        verdict: Verdict::Signed(number),
                        outcome: None,
                    });
                });
                let writer = Arc::clone(&w);
                let outcome = tokio::task::spawn_blocking(move || push_and_store(&writer, &signed))
                    .await
                    .unwrap_or_else(|_| {
                        AutoReleaseOutcome::Failed(
                            "background sync stopped unexpectedly".to_owned(),
                        )
                    });
                match &outcome {
                    AutoReleaseOutcome::Released(n) => {
                        tracing::warn!("update {n} sent by background sync");
                    }
                    other => tracing::warn!("update {number} not sent: {other:?}"),
                }
                s.invalidate().await;
                if matches!(outcome, AutoReleaseOutcome::Released(_)) {
                    // A new or edited MCP server goes live on the hub's gateway at once.
                    crate::gateway::reload(&s).await;
                }
                w.sync.update(|st| {
                    st.pushing = false;
                    if let Some(r) = st.last.as_mut().filter(|r| r.covered == covered) {
                        r.outcome = Some(outcome);
                    }
                });
                covered
            }
        };
        let mut done = false;
        w.sync.update(|st| {
            if st.requested <= covered {
                st.running = false;
                done = true;
            }
        });
        if done {
            return;
        }
    }
}

/// Asks for a round after a save and waits only for its checks: the push runs after the
/// answer.
pub(crate) async fn after_save(s: &AppState) -> AfterSave {
    let Some(writer) = s.writer.as_ref().map(Arc::clone) else {
        return AfterSave::NeedsPasskey;
    };
    // Only a shortcut: the round takes its own time under the lock before signing.
    if !writer.delegation.is_active(crate::clients::now()) {
        return AfterSave::NeedsPasskey;
    }
    let request = writer.sync.request(s, &writer);
    let latest = || writer.releases.numbers().last().copied();
    writer
        .sync
        .wait(|st| match &st.last {
            Some(round) if round.covered >= request => Some(match &round.verdict {
                Verdict::Signed(number)
                | Verdict::Settled(AutoReleaseOutcome::Released(number)) => {
                    AfterSave::Sending(*number)
                }
                Verdict::Settled(AutoReleaseOutcome::UpToDate) => {
                    latest().map_or(AfterSave::NeedsPasskey, AfterSave::Sending)
                }
                Verdict::Settled(_) => AfterSave::NeedsPasskey,
            }),
            _ if st.pushing => Some(AfterSave::Queued),
            _ => None,
        })
        .await
}

/// Asks for a round and waits until it has stored its update (or settled without one):
/// what the CLI, the auto-update loop and turning background sync on report.
pub(crate) async fn flush(s: &AppState) -> AutoReleaseOutcome {
    let Some(w) = s.writer.as_ref().map(Arc::clone) else {
        return AutoReleaseOutcome::NotDelegated;
    };
    if !w.delegation.is_active(crate::clients::now()) {
        return AutoReleaseOutcome::NotDelegated;
    }
    let n = w.sync.request(s, &w);
    w.sync
        .wait(|st| {
            st.last
                .as_ref()
                .filter(|r| r.covered >= n)
                .and_then(|r| r.outcome.clone())
        })
        .await
}

/// Asks for a round without waiting for it, when background sync is on: after a commit
/// that didn't come through a page's save (an agent's write, an outside commit).
pub(crate) fn nudge(s: &AppState) {
    let Some(w) = s.writer.as_ref() else {
        return;
    };
    if w.delegation.is_active(crate::clients::now())
        && tokio::runtime::Handle::try_current().is_ok()
    {
        w.sync.request(s, w);
    }
}

/// How often [`watch`] looks at the repos' refs.
const WATCH_EVERY: Duration = Duration::from_secs(2);
/// The first pause before a failed push is tried again; it doubles up to [`RETRY_MAX`].
const RETRY_FIRST: Duration = Duration::from_secs(30);
const RETRY_MAX: Duration = Duration::from_mins(15);

/// When the watcher asks for the next round: the refs it last saw, and the retry pause
/// after a round that couldn't send.
#[derive(Debug, Default)]
pub(crate) struct Watch {
    seen: Option<u64>,
    retry: Option<(Instant, Duration)>,
}

impl Watch {
    /// Whether to ask for a round now, given the refs' fingerprint `print` (None when it
    /// couldn't be read), the last settled outcome and whether a round is running. The
    /// first look only notes the refs: the hub sends what waits at start on its own.
    pub(crate) fn due(
        &mut self,
        print: Option<u64>,
        last: Option<&AutoReleaseOutcome>,
        running: bool,
        now: Instant,
    ) -> bool {
        if running {
            return false;
        }
        let moved = match (self.seen, print) {
            (Some(seen), Some(p)) => seen != p,
            _ => false,
        };
        if print.is_some() {
            self.seen = print;
        }
        let failed = matches!(last, Some(AutoReleaseOutcome::Failed(_)));
        if !failed {
            self.retry = None;
            return moved;
        }
        // A failed round: a new commit tries at once; otherwise wait the pause out.
        let (at, pause) = *self.retry.get_or_insert((now, RETRY_FIRST));
        if moved {
            return true;
        }
        if now.duration_since(at) >= pause {
            self.retry = Some((now, (pause * 2).min(RETRY_MAX)));
            return true;
        }
        false
    }
}

/// Background sync for commits made outside the hub's pages: every [`WATCH_EVERY`] it
/// reads the fingerprint of the store repos' refs and asks for a round when they moved,
/// or when a failed push's pause is over. Asks nothing while sync is paused or off. Also
/// sends, once, whatever waits when the hub starts.
pub(crate) fn watch(s: &AppState) -> Option<tokio::task::JoinHandle<()>> {
    let w = Arc::clone(s.writer.as_ref()?);
    let s = s.clone();
    Some(tokio::spawn(async move {
        let print = || {
            let sources = Arc::clone(&s.sources);
            tokio::task::spawn_blocking(move || {
                let mut roots = vec![sources.knowledge.as_path()];
                roots.extend(sources.public_skills.as_deref());
                roots.extend(sources.projects.iter().map(|p| p.root.as_path()));
                mixtape_fs::read_cache::commit_fingerprint(&roots)
            })
        };
        // The refs are noted before the start's round is asked for, so a commit that lands
        // between the two is seen as a move.
        let mut watch = Watch {
            seen: print().await.ok(),
            retry: None,
        };
        nudge(&s);
        loop {
            tokio::time::sleep(WATCH_EVERY).await;
            let print = print().await.ok();
            if !w.delegation.is_active(crate::clients::now()) {
                continue;
            }
            let (running, last) = w.sync.activity();
            if watch.due(print, last.as_ref(), running, Instant::now()) {
                w.sync.request(&s, &w);
            }
        }
    }))
}

/// Waits until the worker has nothing left to do.
#[cfg(test)]
pub(crate) async fn settle(s: &AppState) {
    if let Some(w) = &s.writer {
        w.sync.wait(|st| (!st.running).then_some(())).await;
    }
}

/// What step 1 came to.
enum Checked {
    Settled(AutoReleaseOutcome),
    Signed(Box<Signed>),
}

/// An update signed in step 1, with what step 2 pushes.
struct Signed {
    number: u64,
    release: SignedRelease,
    /// Knowledge's repo, what was read of it, and the exact commit to push, when the
    /// update pins a commit its remote doesn't hold yet.
    push: Option<(mixtape_git::Repo, mixtape_git::RemoteInfo, String)>,
}

/// Step 1, under the git lock: the time, the requests covered, the checks, the signature.
fn check_and_sign(writer: &Writer, sources: &mixtape_fs::Sources) -> (u64, Checked) {
    let _guard = writer.git.lock().unwrap_or_else(PoisonError::into_inner);
    // Taken under the lock: a delegation that expired or was revoked while this round
    // waited for it can't sign.
    let now = crate::clients::now();
    // Every request counted so far was made after its commit finished, and that commit
    // is in the repo this lock now guards: the round covers them all.
    let covered = writer.sync.state().requested;
    (covered, check(writer, sources, now))
}

fn check(writer: &Writer, sources: &mixtape_fs::Sources, now: u64) -> Checked {
    let settled = Checked::Settled;
    let Some(scope) = writer.delegation.scope(now) else {
        return settled(AutoReleaseOutcome::NotDelegated);
    };
    let latest_signed = writer.releases.latest();
    // Under a full delegation the hub signs Update 1 too (decision 0108); a routine-only
    // one needs an update the owner's passkey signed first.
    let previous = match latest_signed.as_ref().map(decode_manifest) {
        Some(Some(previous)) => Some(previous),
        Some(None) => {
            return settled(AutoReleaseOutcome::Failed(
                "Latest release manifest could not be read.".to_owned(),
            ));
        }
        None if scope == DelegationScope::Full => None,
        None => return settled(AutoReleaseOutcome::NotDelegated),
    };
    if scope == DelegationScope::RoutineOnly && !has_owner_release(writer) {
        return settled(AutoReleaseOutcome::NotDelegated);
    }
    let current_keys = writer.signer.owner_keys();
    if current_keys.is_empty() {
        return settled(AutoReleaseOutcome::NotDelegated);
    }
    // Every scope: machines take a new passkey list only from the owner's own signature.
    if previous
        .as_ref()
        .is_some_and(|p| p.owner_keys != current_keys)
    {
        return settled(AutoReleaseOutcome::NeedsPasskey(vec![
            "trusted owner passkeys changed (requires a passkey tap)".to_owned(),
        ]));
    }
    let open = |root: &std::path::Path| writer.repo(root);
    let read = release::read_sources(sources, &open);
    // Nothing with a key in mcp.toml leaves the hub, whoever signs.
    if let Err(e) = super::check_knowledge_keys(&read) {
        return settled(match scope {
            DelegationScope::Full => AutoReleaseOutcome::Failed(e),
            DelegationScope::RoutineOnly => AutoReleaseOutcome::NeedsPasskey(vec![e]),
        });
    }
    let previous_number = latest_signed.as_ref().map(|r| r.number);
    let number = previous_number.map_or(1, |n| n + 1);
    let (mut candidate, _skipped) = match release::build_from(
        &read,
        sources,
        &open,
        number,
        writer.origin(),
        current_keys,
        now,
    ) {
        Ok(built) => built,
        Err(e) => {
            return settled(match scope {
                DelegationScope::Full => AutoReleaseOutcome::Failed(e),
                DelegationScope::RoutineOnly => AutoReleaseOutcome::NeedsPasskey(vec![e]),
            });
        }
    };
    // The revocation epoch only moves forward: after Pause and Resume, the first update
    // the new delegation signs ends the old one on every machine.
    candidate.delegations_not_before = [
        writer.delegation.revoked_before(),
        previous.as_ref().and_then(|p| p.delegations_not_before),
    ]
    .into_iter()
    .flatten()
    .max();
    // A new mixtaped build runs new code on every machine: never background sync's to
    // send. It carries the builds the last update named forward (none for Update 1) and
    // never takes them from `dist`; machines refuse a delegated update that changes them
    // (`mixtape_client::scope`).
    candidate.client_builds = previous
        .as_ref()
        .map_or_else(Default::default, |p| p.client_builds.clone());
    if candidate.sources.is_empty() {
        return settled(AutoReleaseOutcome::UpToDate);
    }
    if let Some(previous) = &previous {
        if candidate.sources == previous.sources
            && candidate.owner_keys == previous.owner_keys
            && candidate.projects == previous.projects
        {
            return settled(AutoReleaseOutcome::UpToDate);
        }
        if scope == DelegationScope::RoutineOnly {
            if candidate.projects != previous.projects {
                return settled(AutoReleaseOutcome::NeedsPasskey(vec![
                    "registered projects or their remotes changed (requires a passkey tap)"
                        .to_owned(),
                ]));
            }
            match super::auto_release_reasons(sources, &read, previous, &candidate) {
                Ok(reasons) if reasons.is_empty() => {}
                Ok(reasons) => return settled(AutoReleaseOutcome::NeedsPasskey(reasons)),
                Err(e) => return settled(AutoReleaseOutcome::Failed(e)),
            }
        }
    }
    match sign(writer, &candidate, previous_number, now) {
        Ok(release) => Checked::Signed(Box::new(Signed {
            number,
            release,
            push: knowledge_push(&read, &candidate),
        })),
        Err(outcome) => settled(outcome),
    }
}

/// Signs `candidate` with the delegation and checks it exactly as a machine will.
fn sign(
    writer: &Writer,
    candidate: &Manifest,
    previous: Option<u64>,
    now: u64,
) -> Result<SignedRelease, AutoReleaseOutcome> {
    let bytes = serde_json::to_vec(candidate).map_err(|_| {
        AutoReleaseOutcome::Failed("couldn't serialise candidate manifest".to_owned())
    })?;
    let digest: [u8; 32] = Sha256::digest(&bytes).into();
    let sig = writer
        .delegation
        .sign_manifest(&digest, now)
        .ok_or(AutoReleaseOutcome::NotDelegated)?;
    let signed = SignedRelease::delegated(candidate.number, mixtape_verify::encode(&bytes), sig);
    verify(writer, &signed, previous, now)?;
    Ok(signed)
}

fn verify(
    writer: &Writer,
    signed: &SignedRelease,
    previous: Option<u64>,
    now: u64,
) -> Result<mixtape_verify::VerifiedRelease, AutoReleaseOutcome> {
    mixtape_verify::verify_release_at(
        signed,
        writer.origin(),
        &writer.signer.owner_keys(),
        previous,
        now,
        writer.delegation.revoked_before(),
    )
    .map_err(|e| AutoReleaseOutcome::Failed(format!("delegated release failed verification: {e}")))
}

/// Knowledge's repo and the commit the update pins, when its remote doesn't hold it yet.
fn knowledge_push(
    read: &[release::SourceRepo],
    candidate: &Manifest,
) -> Option<(mixtape_git::Repo, mixtape_git::RemoteInfo, String)> {
    let source = candidate.source(&SourceId::Knowledge)?;
    source.remote.as_ref()?;
    let (repo, info) = read
        .iter()
        .find(|r| r.id == SourceId::Knowledge)
        .and_then(release::SourceRepo::read)?;
    let commit = source.commit.as_str();
    let pushed = info.upstream.as_ref().is_some_and(|(u, _)| u == commit);
    (!pushed).then(|| (repo.clone(), info.clone(), commit.to_owned()))
}

/// Steps 2 and 3: pushes exactly the pinned commit outside the lock, then stores the
/// update under it if the delegation still holds and nothing overtook it.
fn push_and_store(writer: &Writer, signed: &Signed) -> AutoReleaseOutcome {
    if let Some((repo, info, commit)) = &signed.push
        && let Err(e) = repo.push_commit_with(info, commit)
    {
        return AutoReleaseOutcome::Failed(format!(
            "Knowledge couldn't be pushed, so nothing was sent: {e}"
        ));
    }
    let _guard = writer.git.lock().unwrap_or_else(PoisonError::into_inner);
    let now = crate::clients::now();
    if !writer.delegation.is_active(now) {
        return AutoReleaseOutcome::NotDelegated;
    }
    let previous = signed.number.checked_sub(1).filter(|n| *n > 0);
    if writer.releases.numbers().last().copied() != previous {
        return AutoReleaseOutcome::Failed(
            "Another update was stored while this one was pushed; it goes with the next."
                .to_owned(),
        );
    }
    // Checked again now: the delegation that signed must still be the one machines trust.
    let verified = match verify(writer, &signed.release, previous, now) {
        Ok(v) => v,
        Err(outcome) => return outcome,
    };
    match writer.releases.save(&verified) {
        Ok(()) => AutoReleaseOutcome::Released(signed.number),
        Err(e) => AutoReleaseOutcome::Failed(e),
    }
}

#[cfg(test)]
pub(crate) mod tests {
    use std::os::unix::fs::PermissionsExt as _;
    use std::time::{Duration, Instant};

    use axum::http::{StatusCode, header};
    use serde_json::Value;

    use super::{RETRY_FIRST, RETRY_MAX, Watch};
    use crate::distribute::tests::{SendHub, assertion, call, git};
    use crate::distribute::{AutoReleaseOutcome, Waiting, decode_b64, settle, waiting};

    /// A hub whose first update the owner signed, with a clean skill and background sync
    /// unlocked.
    async fn unlocked_hub() -> SendHub {
        let hub = SendHub::new();
        std::fs::create_dir_all(hub.knowledge.join("skills/notes")).unwrap();
        std::fs::write(
            hub.knowledge.join("skills/notes/SKILL.md"),
            "---\nname: notes\ndescription: Takes notes\n---\n# Notes\n",
        )
        .unwrap();
        git(&hub.knowledge, &["add", "-A"]);
        git(&hub.knowledge, &["commit", "-q", "-m", "seed"]);
        hub.send_all().await;
        let (status, body) = call(&hub.app, hub.post("/delegation/start", "{}", true)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let start: Value = serde_json::from_str(&body).unwrap();
        let challenge = decode_b64(start["challenge"].as_str().unwrap()).unwrap();
        let pending = start["pending"].as_str().unwrap();
        let (status, body) = call(
            &hub.app,
            hub.post("/delegation/finish", &assertion(&challenge, pending), true),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert_eq!(hub.writer().releases.numbers(), vec![1]);
        hub
    }

    /// Holds the hub's git lock on another thread for `how_long`, from when this returns.
    pub(crate) fn hold_git_lock(hub: &SendHub, how_long: Duration) -> std::thread::JoinHandle<()> {
        let writer = std::sync::Arc::clone(hub.state.writer.as_ref().unwrap());
        let (locked, held) = std::sync::mpsc::channel();
        let holder = std::thread::spawn(move || {
            let _guard = writer.git.lock().unwrap();
            locked.send(()).unwrap();
            std::thread::sleep(how_long);
        });
        held.recv().unwrap();
        holder
    }

    /// The bare repo Knowledge pushes to.
    fn remote(hub: &SendHub) -> std::path::PathBuf {
        hub.knowledge.with_file_name("Knowledge.git")
    }

    /// Makes Knowledge's remote run `script` before taking a push.
    fn pre_receive(hub: &SendHub, script: &str) {
        let hook = remote(hub).join("hooks/pre-receive");
        std::fs::write(&hook, format!("#!/bin/sh\n{script}\n")).unwrap();
        std::fs::set_permissions(&hook, std::fs::Permissions::from_mode(0o755)).unwrap();
    }

    /// One agent switch, as the page script posts it.
    async fn toggle(hub: &SendHub, on: bool) -> Value {
        let body = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &hub.csrf)
            .append_pair("agent", "claude-code")
            .append_pair("on", if on { "1" } else { "0" })
            .finish();
        let mut req = hub.post("/skills/private/notes/agents", &body, true);
        req.headers_mut().insert(
            header::CONTENT_TYPE,
            "application/x-www-form-urlencoded".parse().unwrap(),
        );
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        let (st, body) = call(&hub.app, req).await;
        assert_eq!(st, StatusCode::OK, "{body}");
        serde_json::from_str(&body).unwrap()
    }

    fn head(hub: &SendHub) -> String {
        git(&hub.knowledge, &["rev-parse", "HEAD"])
    }

    fn remote_main(hub: &SendHub) -> String {
        git(&remote(hub), &["rev-parse", "refs/heads/main"])
    }

    /// The Knowledge commit the newest stored update pins.
    fn pinned(hub: &SendHub) -> String {
        let latest = hub.writer().releases.latest().unwrap();
        let manifest = crate::distribute::decode_manifest(&latest).unwrap();
        manifest
            .source(&mixtape_core::release::SourceId::Knowledge)
            .unwrap()
            .commit
            .as_str()
            .to_owned()
    }

    #[tokio::test]
    async fn a_save_answers_before_a_slow_push_and_the_update_lands_after_it() {
        let hub = unlocked_hub().await;
        pre_receive(&hub, "sleep 1.5");
        let started = Instant::now();
        let done = toggle(&hub, false).await;
        let took = started.elapsed();
        assert!(took < Duration::from_millis(250), "answered in {took:?}");
        assert_eq!(done["sent"], true, "{done}");
        assert_eq!(done["needs_passkey"], false, "{done}");
        assert_eq!(done["update"], 2, "{done}");
        // Signed, not stored: machines see nothing until the push has landed.
        assert_eq!(hub.writer().releases.numbers(), vec![1]);
        settle(&hub.state).await;
        assert!(started.elapsed() >= Duration::from_millis(1500));
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);
        assert_eq!(remote_main(&hub), head(&hub), "exactly the commit pushed");
        assert_eq!(pinned(&hub), head(&hub));
        assert!(hub.writer().releases.get(2).unwrap().delegated.is_some());
    }

    #[tokio::test]
    async fn a_refused_push_stores_nothing_and_the_change_keeps_waiting() {
        let hub = unlocked_hub().await;
        pre_receive(&hub, "exit 1");
        let before = remote_main(&hub);
        toggle(&hub, false).await;
        settle(&hub.state).await;
        assert_eq!(hub.writer().releases.numbers(), vec![1], "nothing stored");
        assert_eq!(remote_main(&hub), before);
        assert!(matches!(
            waiting(&hub.state).await,
            Some(Waiting::Changes(1))
        ));
        // Asked again, it reports the push it couldn't make.
        let again = crate::distribute::try_auto_release(&hub.state).await;
        assert!(
            matches!(&again, AutoReleaseOutcome::Failed(e) if e.contains("couldn't be pushed")),
            "{again:?}"
        );
        assert_eq!(hub.writer().releases.numbers(), vec![1]);
    }

    #[tokio::test]
    async fn quick_saves_while_a_push_runs_go_out_together() {
        let hub = unlocked_hub().await;
        pre_receive(&hub, "sleep 0.6");
        let mut answers = Vec::new();
        for on in [false, true, false, true, false] {
            answers.push(toggle(&hub, on).await);
        }
        // The first is signed at once; the rest wait for the push and go together.
        assert_eq!(answers[0]["sent"], true, "{answers:?}");
        for a in &answers {
            assert_eq!(a["needs_passkey"], false, "{a}");
        }
        settle(&hub.state).await;
        let numbers = hub.writer().releases.numbers();
        assert!(
            numbers == vec![1, 2] || numbers == vec![1, 2, 3],
            "five saves, {numbers:?}"
        );
        let commits = git(&hub.knowledge, &["rev-list", "--count", "HEAD"]);
        assert_eq!(commits.trim(), "7", "every save is its own commit");
        assert_eq!(pinned(&hub), head(&hub), "the newest update holds all five");
        assert_eq!(remote_main(&hub), head(&hub));
        let placements =
            std::fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
        assert!(placements.contains("claude-code"), "{placements}");
    }

    /// Under background sync's full scope an agent's commit is just another change: it
    /// goes out with the owner's save that follows it (decision 0108).
    #[tokio::test]
    async fn an_agents_commit_in_a_batch_goes_out_with_it() {
        let hub = unlocked_hub().await;
        pre_receive(&hub, "sleep 0.6");
        let first = toggle(&hub, false).await;
        assert_eq!(first["sent"], true, "{first}");
        // While that push runs, an agent writes through MCP, then the owner toggles again.
        std::fs::write(hub.knowledge.join("memory.md"), "from an agent\n").unwrap();
        git(&hub.knowledge, &["add", "memory.md"]);
        git(
            &hub.knowledge,
            &[
                "commit",
                "-q",
                "-m",
                "Note from an agent\n\nMixtape-Change: mcp",
            ],
        );
        let second = toggle(&hub, true).await;
        assert_eq!(second["needs_passkey"], false, "{second}");
        settle(&hub.state).await;
        assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3]);
        assert_eq!(pinned(&hub), head(&hub), "the agent's commit went too");
        assert_eq!(remote_main(&hub), head(&hub));
    }

    /// The watcher asks for a round when the refs move, not on its first look or while a
    /// round runs, and after a failed push retries on a doubling pause (or at once on a new
    /// commit).
    #[test]
    fn the_watcher_asks_on_new_commits_and_backs_off_after_a_failed_push() {
        let t0 = Instant::now();
        let mut w = Watch::default();
        assert!(
            !w.due(Some(1), None, false, t0),
            "the first look only notes"
        );
        assert!(!w.due(Some(1), None, false, t0), "nothing moved");
        assert!(!w.due(None, None, false, t0), "refs settling");
        assert!(w.due(Some(2), None, false, t0), "a new commit");
        assert!(!w.due(Some(3), None, true, t0), "a round is running");
        assert!(w.due(Some(3), None, false, t0), "seen once the round ends");
        let released = AutoReleaseOutcome::Released(4);
        assert!(!w.due(Some(3), Some(&released), false, t0));

        let failed = AutoReleaseOutcome::Failed("Update 5 couldn't be pushed: down".into());
        assert!(
            !w.due(Some(3), Some(&failed), false, t0),
            "the pause starts"
        );
        assert!(!w.due(Some(3), Some(&failed), false, t0 + RETRY_FIRST / 2));
        assert!(
            w.due(Some(3), Some(&failed), false, t0 + RETRY_FIRST),
            "retry"
        );
        let t1 = t0 + RETRY_FIRST;
        assert!(
            !w.due(Some(3), Some(&failed), false, t1 + RETRY_FIRST),
            "doubled"
        );
        assert!(w.due(Some(3), Some(&failed), false, t1 + RETRY_FIRST * 2));
        assert!(
            w.due(Some(4), Some(&failed), false, t1 + RETRY_FIRST * 2),
            "a new commit"
        );
        // Never longer than the cap.
        let mut far = t1 + RETRY_FIRST * 2;
        for _ in 0..12 {
            far += RETRY_MAX;
            assert!(w.due(Some(4), Some(&failed), false, far));
        }
        // Sent: the pause is forgotten.
        assert!(!w.due(Some(4), Some(&released), false, far));
        assert!(!w.due(Some(4), Some(&failed), false, far), "a fresh pause");
    }

    /// The round takes its time under the git lock: revoked while it waited, it can't sign.
    #[tokio::test]
    async fn a_delegation_revoked_while_the_round_waits_for_the_lock_cannot_sign() {
        let hub = unlocked_hub().await;
        std::fs::write(hub.knowledge.join("AGENTS.md"), "# Routine\n").unwrap();
        git(&hub.knowledge, &["add", "AGENTS.md"]);
        git(
            &hub.knowledge,
            &["commit", "-q", "-m", "Edit\n\nMixtape-Change: hub"],
        );
        let held = hold_git_lock(&hub, Duration::from_millis(400));
        let state = hub.state.clone();
        let round = tokio::spawn(async move { crate::distribute::try_auto_release(&state).await });
        tokio::time::sleep(Duration::from_millis(100)).await;
        hub.writer().delegation.revoke().unwrap();
        assert_eq!(round.await.unwrap(), AutoReleaseOutcome::NotDelegated);
        held.join().unwrap();
        assert_eq!(hub.writer().releases.numbers(), vec![1]);
    }
}
