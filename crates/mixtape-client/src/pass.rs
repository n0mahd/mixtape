//! One pass of `mxtp run`: everything after the release has been fetched.
//!
//! Releases are "updates" in everything a person reads, and harnesses are "agents".

use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};

use mixtape_core::distribution::{
    ContactError, KeptCopy, MAX_KEPT_EDITS, PROTOCOL_VERSION, ProblemKind, Report, ReportedProblem,
};
use mixtape_core::release::{Manifest, ProjectRef, SignedRelease, SourceId};
use mixtape_verify::{ApplicableRelease, TrustLevel};

use crate::clock::Clock;
use crate::config::{Config, HOW_TO_PAIR, Paths, State};
use crate::keep::Keeper;
use crate::plan::Action;
use crate::sources::Copies;
use crate::warm::Warm;
use crate::{checkout, desired, display, plan, project, release, report, sources};

/// What asking the hub for its latest release gave.
#[derive(Clone, Debug)]
pub enum Fetched {
    Release(Box<SignedRelease>),
    /// The hub has no signed release yet.
    Nothing,
    /// The hub couldn't be reached; the local copies stay as they are.
    Unreachable(crate::http::Unreachable),
    /// The hub refused this login's token: it was unpaired there.
    Unpaired,
}

/// What a pass did.
#[derive(Clone, Debug)]
pub struct Pass {
    /// What was done (or, in a dry run, would be), in words.
    pub lines: Vec<String>,
    /// Refusals, failures and conflicts, in words. Also in `report.problems`.
    pub problems: Vec<String>,
    /// The problems that are only things Mixtape left alone because they aren't its own.
    pub left_alone: Vec<String>,
    /// Two or three lines for `mxtp run --summary`: what was linked for which agents,
    /// and whether anything of the person's was replaced. Empty when no update was
    /// applied (the problems say why).
    pub summary: Vec<String>,
    /// A release was refused or a change failed.
    pub failed: bool,
    /// The update this run changed something on the machine for (not a dry run, not an
    /// idle run), for Local Mixtape's "last update" ([`crate::last`]).
    pub changed: Option<u64>,
    /// The state to keep: changed when a release applied, and when the hub stops being
    /// reachable for a new reason ([`State::last_contact_error`]).
    pub state: State,
    pub report: Report,
    /// The network library's own words for why the hub couldn't be reached, which can
    /// differ from run to run: `mxtp run` logs them only when the problems change.
    pub detail: Option<String>,
    /// The project checkouts this pass planned with, and the projects it looked for: what
    /// sending Claude Code's notes back needs, found once ([`Pass::checkouts_for`]).
    pub checkouts: Option<(Vec<ProjectRef>, Vec<checkout::Checkout>)>,
}

impl Pass {
    /// The checkouts this pass found, when it looked for exactly `projects`.
    #[must_use]
    pub fn checkouts_for(&self, projects: &[ProjectRef]) -> Option<&[checkout::Checkout]> {
        self.checkouts
            .as_ref()
            .filter(|(looked_for, _)| looked_for.as_slice() == projects)
            .map(|(_, found)| found.as_slice())
    }

    /// Adds a problem found after the pass (by the binary) to what it says and reports.
    pub fn add_problem(&mut self, kind: ProblemKind, text: String) {
        self.problems.push(text.clone());
        self.report_problem(kind, text);
    }

    /// Adds a problem to the report only (said elsewhere, or once already).
    pub fn report_problem(&mut self, kind: ProblemKind, text: String) {
        self.report.problems.push(text.clone());
        self.report
            .problem_items
            .push(ReportedProblem { kind, text });
    }
}

/// This login's gateway token: fetched from the hub when it is missing and some hub or
/// remote server is meant for this machine, and always exposed as `mcp.access` when the
/// token files are present so agents automatically get the built-in `mixtape` MCP server.
/// Without a token, gateway entries Mixtape wrote before stay as they are.
fn gateway_access(
    paths: &Paths,
    config: &Config,
    dry_run: bool,
    mcp: &mut desired::McpDesired,
    out: &mut Outcome,
) {
    config.machine.clone_into(&mut mcp.machine);
    let needs_gateway = mcp
        .gateway
        .iter()
        .any(|s| s.allows_machine(&config.machine));
    if needs_gateway && !crate::gateway::present(&paths.home) && !dry_run {
        match crate::http::gateway_token(&config.hub, &config.token) {
            Ok(token) => {
                if let Err(e) = crate::gateway::store(&paths.home, &token) {
                    out.problems.push(e);
                }
            }
            Err(crate::http::GatewayTokenError::Revoked) => {
                out.problem(ProblemKind::AuthRevoked, crate::gateway::REVOKED.to_owned());
            }
            Err(crate::http::GatewayTokenError::Failed(e)) => out
                .problems
                .push(format!("couldn't get a gateway token from the hub ({e})")),
        }
    }
    if crate::gateway::present(&paths.home) {
        mcp.access = Some(crate::gateway::Access {
            base: crate::gateway::base(&config.hub),
            dir: paths.home.join(crate::gateway::DIR),
        });
    }
}

/// Runs one pass with `fetched` as the hub's answer, getting the pinned trees a
/// copy lacks from `hub` (else from their remotes).
///
/// A release is applied only if [`release::check`] accepts it and the knowledge and
/// public skills copies match their pinned trees. Its number and owner keys are kept
/// only once every change in the plan succeeded. Anything changed or added in a local
/// copy on this machine is kept before the copy is updated. A dry run changes nothing
/// outside Mixtape's own copies: it fetches only a copy that isn't here yet (no agent reads
/// it before a real run), and plans from the others as they stand.
#[must_use]
pub fn run(
    paths: &Paths,
    config: &Config,
    state: &State,
    fetched: Fetched,
    hub: &dyn sources::Hub,
    dry_run: bool,
    now: u64,
) -> Pass {
    run_with(paths, config, state, fetched, hub, dry_run, Clock::at(now))
}

/// [`run`] on `clock`: a new delegated update is refused while the clock is known not to
/// be synchronized yet ([`crate::clock`]); owner-signed updates are taken either way.
#[must_use]
pub fn run_with(
    paths: &Paths,
    config: &Config,
    state: &State,
    fetched: Fetched,
    hub: &dyn sources::Hub,
    dry_run: bool,
    clock: Clock,
) -> Pass {
    run_warm(
        paths,
        config,
        state,
        fetched,
        hub,
        (dry_run, clock),
        &mut Warm::cold(),
    )
}

/// [`run_with`], remembering between passes in `warm` (`mxtp daemon`): a copy that
/// hasn't changed in any way since it was last checked in full, for the update already
/// applied, is used without running git, and outside skill folders that haven't changed
/// aren't read again ([`Warm`]). Everything else is as [`run_with`]: the plan is made
/// afresh every pass.
#[must_use]
pub fn run_warm(
    paths: &Paths,
    config: &Config,
    state: &State,
    fetched: Fetched,
    hub: &dyn sources::Hub,
    (dry_run, clock): (bool, Clock),
    warm: &mut Warm,
) -> Pass {
    let now = clock.now;
    let mut out = Outcome::default();
    let mut failed = false;
    let mut changed_for = None;
    let mut next = state.clone();
    let keeper = Keeper::new(&paths.replaced, &paths.home, now);

    let Ok(mut lock) = begin(paths, &keeper, &mut out) else {
        return busy(paths, config, state, (now, &keeper, warm), out);
    };

    match fetched {
        Fetched::Unreachable(e) => unreachable(e, state, &mut next, now, &mut out),
        Fetched::Unpaired => {
            failed = true;
            out.problem(
                ProblemKind::AuthRevoked,
                format!(
                    "this login isn't paired with {} any more, so agents keep using the local copies. {HOW_TO_PAIR}",
                    config.hub
                ),
            );
        }
        Fetched::Nothing => {
            let line = "The hub has no signed update yet, so there is nothing to link.";
            out.lines.push(line.to_owned());
            out.summary.push(line.to_owned());
        }
        Fetched::Release(signed) => match release::check_at(&signed, state, &config.hub, now) {
            Err(e) => {
                failed = true;
                // A delegated update refused (expired, revoked, a first update) waits for
                // one the passkey signs; an owner-signed one refused is a fault of its own.
                let kind = if signed.delegated.is_some() {
                    ProblemKind::DelegationRefused
                } else {
                    ProblemKind::Other
                };
                out.problem(kind, format!("refused update {}: {e}", signed.number));
            }
            Ok(checked) if waits_for_the_clock(&checked, clock) => {
                failed = true;
                out.problem(
                    ProblemKind::ClockUntrusted,
                    format!(
                        "refused update {}: this machine's clock isn't synced yet, so it can't check the delegation; waiting for NTP or an owner-signed update",
                        checked.release.number()
                    ),
                );
            }
            Ok(checked) => {
                let n = checked.release.number();
                // One pass at a time changes the copies and the agents' files.
                if lock.is_none() {
                    match one_at_a_time(&paths.sources) {
                        Ok(Some(l)) => {
                            lock = Some(l);
                            not_busy(paths);
                        }
                        Ok(None) => return busy(paths, config, state, (now, &keeper, warm), out),
                        Err(e) => {
                            out.problems.push(format!("refused update {n}: {e}"));
                            return finish(
                                paths,
                                config,
                                state.clone(),
                                (true, None, now),
                                (&keeper, warm),
                                out,
                            );
                        }
                    }
                }
                let (ok, changed) = run_checked(
                    paths,
                    config,
                    state,
                    &mut next,
                    checked,
                    hub,
                    (dry_run, &keeper, &mut *warm),
                    &mut out,
                );
                if !ok {
                    failed = true;
                }
                changed_for = changed;
            }
        },
    }

    let pass = finish(
        paths,
        config,
        next,
        (failed, changed_for, now),
        (&keeper, warm),
        out,
    );
    // Held to the end of the pass.
    drop(lock);
    pass
}

/// The hub couldn't be had: said in words that stay the same while the cause does, and the
/// start of the run of failures kept for the next report.
fn unreachable(
    e: crate::http::Unreachable,
    state: &State,
    next: &mut State,
    now: u64,
    out: &mut Outcome,
) {
    let at = state.last_applied.map_or_else(
        || "nothing applied yet".to_owned(),
        |n| format!("update {n}"),
    );
    out.problem(
        ProblemKind::HubUnreachable { cause: e.cause },
        format!(
            "couldn't reach the hub ({}); agents keep using the local copies ({at})",
            e.said
        ),
    );
    out.detail = e.detail;
    // When the run of failures began, kept until a report tells the hub: written once per
    // outage (and again only if its cause changes), never every run.
    if state.last_contact_error.is_none_or(|c| c.kind != e.cause) {
        next.last_contact_error = Some(ContactError {
            at: now,
            kind: e.cause,
        });
    }
}

/// A new delegated update with an expiry waits while the clock is known not to be
/// synchronized: its delegation's expiry is judged by that clock. Asks the clock only
/// then. Never-expiring delegations have no expiry to judge (and revocation uses the
/// delegation's issuance timestamp, not the wall clock).
fn waits_for_the_clock(checked: &release::Checked, clock: Clock) -> bool {
    checked.newer
        && matches!(
            checked.release.trust_level(),
            TrustLevel::Delegated {
                expires_at: Some(_),
                ..
            }
        )
        && (clock.synchronized)() == Some(false)
}

/// Syncs (or inspects for dry-run) a checked release, applies it, and updates `next`.
#[allow(clippy::too_many_arguments)]
fn run_checked(
    paths: &Paths,
    config: &Config,
    state: &State,
    next: &mut State,
    checked: release::Checked,
    hub: &dyn sources::Hub,
    (dry_run, keeper, warm): (bool, &Keeper, &mut Warm),
    out: &mut Outcome,
) -> (bool, Option<u64>) {
    let n = checked.release.number();
    // This very update was applied here before: checked, scope and all, when it was.
    let applied_before = !checked.newer
        && state.last_digest.as_deref() == Some(checked.release.digest_hex().as_str());
    if checked.newer
        && matches!(checked.release.trust_level(), TrustLevel::Delegated { .. })
        && let Err(reason) = crate::scope::check_manifest(checked.release.manifest(), state)
    {
        out.problem(
            ProblemKind::DelegationRefused,
            format!("refused update {n}: {reason}"),
        );
        return (false, None);
    }
    let copies = if dry_run {
        let (copies, notes) = sources::existing(&checked.release, &paths.sources, hub, keeper);
        out.lines.extend(notes);
        copies
    } else {
        sources::sync_with(
            &checked.release,
            &paths.sources,
            hub,
            keeper,
            warm,
            applied_before,
        )
    };
    out.lines.extend(copies.notes.iter().cloned());
    let edits = kept_edits(paths, &copies.kept, out);
    if let Some(e) = &copies.refused {
        out.problems.push(format!("refused update {n}: {e}"));
        out.summary.extend(edits);
        return (false, None);
    }
    let before = out.lines.len();
    let ok = apply_release(
        paths,
        config,
        &copies,
        &checked.release,
        (dry_run, keeper),
        out,
    );
    out.summary.extend(edits);
    // An idle run (the same update, nothing to change) prints nothing, so a
    // run every minute doesn't fill the log.
    let changed = out.lines.len() > before || state.last_applied != Some(n);
    let changed_for = (changed && !dry_run).then_some(n);
    if !dry_run && out.artifacts_on && config.artifacts.mirror {
        mirror_artifacts(paths, config, hub, keeper, out);
    }
    if ok && !dry_run {
        next.last_applied = Some(n);
        next.last_digest = Some(checked.release.digest_hex());
        if checked.newer {
            let owner = checked.release.trust_level() == TrustLevel::Owner;
            let manifest = checked.release.into_manifest();
            // A delegated update can't change the keys or the builds (`crate::scope`
            // refused it otherwise), so only the owner's signature moves them. Projects and
            // sources follow every applied update: a full-scope delegation may change them.
            if owner {
                next.owner_keys = manifest.owner_keys;
                next.last_client_builds = manifest.client_builds;
            }
            next.last_projects = manifest.projects;
            next.last_sources = manifest.sources;
            // The revocation epoch only ever moves forward, whoever signed the update that
            // carries it: after Pause and Resume, the first update the new delegation signs
            // ends the old one on this machine.
            if let Some(cutoff) = manifest.delegations_not_before {
                next.delegations_not_before = Some(
                    next.delegations_not_before
                        .map_or(cutoff, |prev| prev.max(cutoff)),
                );
            }
        }
        if changed {
            out.lines.push(format!("Update {n} is applied."));
        }
    }
    (ok, changed_for)
}

/// One pass at a time; and before anything else, whatever the hub says, a copy an
/// interrupted update left aside goes back, so agents' links work again offline too. The
/// lock, when Mixtape's copies are there to lock; Err: another pass holds it.
fn begin(paths: &Paths, keeper: &Keeper, out: &mut Outcome) -> Result<Option<std::fs::File>, ()> {
    if !paths.sources.is_dir() {
        return Ok(None);
    }
    let lock = match one_at_a_time(&paths.sources) {
        Ok(Some(l)) => {
            not_busy(paths);
            Some(l)
        }
        Ok(None) => return Err(()),
        Err(e) => {
            out.problems.push(e);
            None
        }
    };
    let recovery = sources::recover_all(&paths.sources, keeper);
    out.lines.extend(recovery.lines);
    out.standing.extend(recovery.standing);
    if let Some(line) = kept_edits(paths, &recovery.kept, out) {
        out.summary.push(line);
    }
    Ok(lock)
}

/// A pass that changed nothing because another holds mxtp's lock.
fn busy(
    paths: &Paths,
    config: &Config,
    state: &State,
    (now, keeper, warm): (u64, &Keeper, &mut Warm),
    mut out: Outcome,
) -> Pass {
    out.lines.push(
        "another mxtp run is busy with this login's files, so this one changed nothing".to_owned(),
    );
    // Said to the hub once it has gone on for a few runs: a run paused in a terminal holds
    // the lock until it is finished or stopped.
    let counter = busy_counter(paths);
    let n = std::fs::read_to_string(&counter)
        .ok()
        .and_then(|t| t.trim().parse::<u32>().ok())
        .unwrap_or(0)
        .saturating_add(1);
    if let Some(dir) = counter.parent() {
        let _ = std::fs::create_dir_all(dir);
    }
    let _ = crate::fsx::write_atomic(&counter, n.to_string().as_bytes(), None);
    if n >= BUSY_RUNS {
        out.problems.push(format!(
            "mxtp couldn't take its lock for {n} runs in a row: another mxtp run holds it \
             (a `mxtp run` or `mxtp status` paused in a terminal?). Finish or stop it, and \
             the next run carries on"
        ));
    }
    finish(
        paths,
        config,
        state.clone(),
        (false, None, now),
        (keeper, warm),
        out,
    )
}

/// After this many runs in a row that found mxtp's lock held, each says so to the hub.
const BUSY_RUNS: u32 = 3;

/// Counts the runs in a row that found mxtp's lock held, beside its state file.
fn busy_counter(paths: &Paths) -> PathBuf {
    paths.state.with_file_name("busy-runs")
}

/// A run that took the lock ends any run of busy ones (a write only when there was one).
fn not_busy(paths: &Paths) {
    let counter = busy_counter(paths);
    if std::fs::symlink_metadata(&counter).is_ok() {
        let _ = std::fs::remove_file(counter);
    }
}

/// The pass, with its report.
fn finish(
    paths: &Paths,
    config: &Config,
    next: State,
    (failed, changed, now): (bool, Option<u64>, u64),
    (keeper, warm): (&Keeper, &mut Warm),
    mut out: Outcome,
) -> Pass {
    let report = make_report(paths, config, (&next, now), (keeper, warm), &mut out);
    Pass {
        lines: out.lines,
        problems: out.problems,
        left_alone: out.left_alone,
        summary: out.summary,
        failed,
        changed,
        state: next,
        report,
        detail: out.detail,
        checkouts: out.checkouts,
    }
}

/// How long a pass waits for another to let go of mxtp's lock.
const LOCK_WAIT: std::time::Duration = std::time::Duration::from_secs(2);

/// The lock one pass holds while it changes Mixtape's copies and the agents' files
/// (`<sources>/.lock`), so a manual `mxtp run` or `status` and the timer never take each
/// other's half-finished work for edits. None: another pass holds it.
fn one_at_a_time(sources: &Path) -> Result<Option<std::fs::File>, String> {
    let fail =
        |e: std::io::Error| format!("couldn't take mxtp's lock in {}: {e}", sources.display());
    std::fs::create_dir_all(sources).map_err(fail)?;
    let file = std::fs::OpenOptions::new()
        .create(true)
        .truncate(false)
        .write(true)
        .open(sources.join(".lock"))
        .map_err(fail)?;
    // A lock released a moment ago can still read as held (a pass just finishing, or a
    // child process of this one that hasn't started its program yet), so wait briefly.
    let until = std::time::Instant::now() + LOCK_WAIT;
    loop {
        match file.try_lock() {
            Ok(()) => return Ok(Some(file)),
            Err(std::fs::TryLockError::WouldBlock) if std::time::Instant::now() < until => {
                std::thread::sleep(std::time::Duration::from_millis(20));
            }
            Err(std::fs::TryLockError::WouldBlock) => return Ok(None),
            Err(std::fs::TryLockError::Error(e)) => return Err(fail(e)),
        }
    }
}

/// Builds a complete, read-only [`Report`] from this machine's local copies and harness
/// state without writing any files. Used by `mxtp mcp propose` so publishing fresh outside
/// MCP metadata preserves `outside` skills, `missing_requires`, `mcp_skipped`,
/// `mcp_by_hand`, `overrides`, `kept_edits`, and `t3_overlay_enabled` on the hub.
#[must_use]
pub fn snapshot_report(paths: &Paths, config: &Config, state: &State, now: u64) -> Report {
    let keeper = Keeper::new(&paths.replaced, &paths.home, now);
    let mut warm = Warm::cold();
    let mut out = Outcome::default();

    let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
    let public = paths.sources.join(sources::key(&SourceId::PublicSkills));
    if knowledge.is_dir() {
        let mut desired = desired::read(
            Some(knowledge.as_path()),
            public.is_dir().then_some(public.as_path()),
        );
        out.problems.extend(desired.problems.iter().cloned());
        out.typed(desired.typed.iter().cloned());
        add_builtins(
            paths,
            Some(knowledge.as_path()),
            &mut desired,
            false,
            &mut out,
        );
        match crate::overrides::load(&paths.overrides) {
            Ok(off) => crate::overrides::apply(&off, &mut desired),
            Err(e) => out
                .problems
                .push(format!("{e}; nothing is turned off on this machine")),
        }
        let skipped = desired.keep_what_runs_here(&paths.home, &config.machine);
        out.missing_requires = desired.missing_requires.clone();
        said_once(paths, skipped, true, &mut out);
        if let Some(mcp) = desired.mcp.as_mut() {
            gateway_access(paths, config, true, mcp, &mut out);
        }
        let mut roots = vec![
            paths.sources.clone(),
            paths.builtin_skills.clone(),
            paths.builtin_t3_themes.clone(),
        ];
        roots.extend(config.adopt_roots(&paths.home));
        let machine = machine_from_refs(
            paths,
            config,
            &state.last_projects,
            &state.last_sources,
            &mut out.lines,
        );
        let plan = plan::plan_machine(&paths.home, &desired, &roots, &machine);
        out.problems.extend(plan.conflicts.iter().cloned());
        out.typed(plan.typed.iter().cloned());
        out.mcp = plan.mcp;
    }

    make_report(paths, config, (state, now), (&keeper, &mut warm), &mut out)
}

/// What this pass tells the hub.
fn make_report(
    paths: &Paths,
    config: &Config,
    (state, now): (&State, u64),
    (keeper, warm): (&Keeper, &mut Warm),
    out: &mut Outcome,
) -> Report {
    let problems: Vec<String> = out.problems.iter().chain(&out.standing).cloned().collect();
    let problem_items = problems
        .iter()
        .map(|text| ReportedProblem {
            kind: out.kind_of(text),
            text: text.clone(),
        })
        .collect();
    let mut managed = vec![
        paths.sources.clone(),
        paths.builtin_skills.clone(),
        paths.builtin_t3_themes.clone(),
    ];
    managed.extend(config.adopt_roots(&paths.home));
    let shown = |(original, copy): &(PathBuf, PathBuf)| KeptCopy {
        original: display(&paths.home, original),
        copy: display(&paths.home, copy),
    };
    Report {
        release: state.last_applied,
        at: now,
        harnesses: report::harnesses(&paths.home, &paths.sources, &out.mcp),
        problems,
        problem_items,
        protocol_version: Some(PROTOCOL_VERSION),
        client_version: Some(mixtape_core::version::current_version().to_owned()),
        last_hub_ok_at: state.last_hub_ok_at,
        last_contact_error: state.last_contact_error,
        outside: report::outside_with(&paths.home, &managed, warm),
        kept: std::mem::take(&mut out.kept)
            .into_iter()
            .take(MAX_KEPT_EDITS)
            .collect(),
        mcp_skipped: out.mcp.skipped.iter().cloned().collect(),
        kept_edits: keeper
            .recent_under(&paths.sources, MAX_KEPT_EDITS)
            .iter()
            .map(shown)
            .collect(),
        overrides: crate::overrides::load(&paths.overrides).unwrap_or_default(),
        t3_overlay_enabled: report::t3_overlay_enabled(
            &paths.home,
            &crate::config::T3Config::load(&paths.config).unwrap_or_default(),
        ),
        missing_requires: mixtape_core::distribution::sanitize_missing_requires(std::mem::take(
            &mut out.missing_requires,
        )),
        memory_outside: report::outside_memory_summaries(paths, config, state),
        cookie_domains_discovered: report::discovered_cookie_domains(paths, config),
    }
}

#[derive(Default)]
struct Outcome {
    lines: Vec<String>,
    problems: Vec<String>,
    left_alone: Vec<String>,
    summary: Vec<String>,
    /// Originals mxtp copied before replacing them, for the report.
    kept: Vec<KeptCopy>,
    /// Problems the report carries every pass that are said only the first time.
    standing: Vec<String>,
    /// What the MCP part found, for the report.
    mcp: plan::McpNotes,
    /// The kind of each problem whose kind is known where it was found, by its words; any
    /// other is [`ProblemKind::Other`], a fault.
    kinds: Vec<(String, ProblemKind)>,
    /// See [`Pass::detail`].
    detail: Option<String>,
    /// See [`Pass::checkouts`].
    checkouts: Option<(Vec<ProjectRef>, Vec<checkout::Checkout>)>,
    /// Artifacts is on in the update this pass planned from.
    artifacts_on: bool,
    /// Global skills with missing `requires` entries on this machine, even under `machines-on`.
    missing_requires: std::collections::BTreeMap<String, Vec<String>>,
}

impl Outcome {
    /// A problem, with its kind.
    fn problem(&mut self, kind: ProblemKind, text: String) {
        self.kinds.push((text.clone(), kind));
        self.problems.push(text);
    }

    /// Kinds known for problems already in the list, or about to be.
    fn typed(&mut self, typed: impl IntoIterator<Item = ReportedProblem>) {
        self.kinds
            .extend(typed.into_iter().map(|p| (p.text, p.kind)));
    }

    fn kind_of(&self, text: &str) -> ProblemKind {
        self.kinds
            .iter()
            .find(|(t, _)| t == text)
            .map_or(ProblemKind::Other, |(_, k)| k.clone())
    }
}

/// Names the files kept from Mixtape's copies before they were reset, in the output and the
/// report, and gives the summary's line about them.
fn kept_edits(paths: &Paths, kept: &[(PathBuf, PathBuf)], out: &mut Outcome) -> Option<String> {
    if kept.is_empty() {
        return None;
    }
    let names: Vec<String> = kept
        .iter()
        .map(|(original, _)| {
            original.strip_prefix(&paths.sources).map_or_else(
                |_| display(&paths.home, original),
                |r| r.display().to_string(),
            )
        })
        .collect();
    let shown: Vec<String> = names.iter().take(5).cloned().collect();
    let more = names.len().saturating_sub(shown.len());
    let list = if more > 0 {
        format!("{} and {more} more", shown.join(", "))
    } else {
        and_list(&shown)
    };
    let line = format!(
        "Kept {} edited in Mixtape's read-only copies before updating them: {list}. \
         They're in {}; make the change in Mixtape to keep it.",
        plural(kept.len(), "file", "files"),
        display(&paths.home, &paths.replaced)
    );
    out.lines.push(line.clone());
    for (original, copy) in kept {
        out.kept.push(KeptCopy {
            original: display(&paths.home, original),
            copy: display(&paths.home, copy),
        });
    }
    Some(line)
}

/// Syncs this machine's copy of the hub's Artifacts ([`crate::artifacts::mirror`]), after
/// the update is applied. A failure is said on stderr and never fails the pass: the copy
/// stays as it was and the next pass tries again.
fn mirror_artifacts(
    paths: &Paths,
    config: &Config,
    hub: &dyn sources::Hub,
    keeper: &Keeper,
    out: &mut Outcome,
) {
    let Some(src) = hub.artifacts() else {
        return;
    };
    let keep = keeper.folder_for(&paths.artifacts);
    match crate::artifacts::mirror::sync(&paths.artifacts, src, config.artifacts.max_bytes(), &keep)
    {
        Ok(Some(done)) => out.lines.extend(crate::artifacts::mirror::said(
            &done,
            &paths.home,
            &paths.artifacts,
        )),
        Ok(None) => {}
        Err(e) => eprintln!("the Artifacts copy wasn't updated: {e}"),
    }
}

/// Adds mxtp's built-in skills, T3 Code themes, and optional Artifacts/Dreaming helpers to `desired`.
fn add_builtins(
    paths: &Paths,
    knowledge: Option<&Path>,
    desired: &mut desired::Desired,
    write: bool,
    out: &mut Outcome,
) {
    crate::builtin::add(&paths.builtin_skills, desired, write, &mut out.problems);
    crate::builtin_t3::add(&paths.home, desired);
    out.artifacts_on = crate::builtin_artifacts::enabled(knowledge);
    crate::builtin_artifacts::add(paths, knowledge, desired, write, &mut out.problems);
    crate::builtin_dream::add(paths, knowledge, desired, write, &mut out.problems);
}

/// Plans from the copies and, unless a dry run, applies. False when a change failed.
fn apply_release(
    paths: &Paths,
    config: &Config,
    copies: &Copies,
    release: &ApplicableRelease,
    (dry_run, keeper): (bool, &Keeper),
    out: &mut Outcome,
) -> bool {
    let manifest = release.manifest();
    let number = manifest.number;
    out.problems.extend(copies.problems.iter().cloned());
    let knowledge = copies.dirs.get(&SourceId::Knowledge);
    if dry_run && knowledge.is_none() {
        out.lines.push(
            "Nothing to plan without a local copy of the knowledge repo; run `mxtp run` once."
                .to_owned(),
        );
        return true;
    }
    let mut desired = desired::read(
        knowledge.map(PathBuf::as_path),
        copies
            .dirs
            .get(&SourceId::PublicSkills)
            .map(PathBuf::as_path),
    );
    out.problems.extend(desired.problems.iter().cloned());
    out.typed(desired.typed.iter().cloned());
    add_builtins(
        paths,
        knowledge.map(PathBuf::as_path),
        &mut desired,
        !dry_run,
        out,
    );
    match crate::overrides::load(&paths.overrides) {
        Ok(off) => crate::overrides::apply(&off, &mut desired),
        Err(e) => out
            .problems
            .push(format!("{e}; nothing is turned off on this machine")),
    }
    let skipped = desired.keep_what_runs_here(&paths.home, &config.machine);
    out.missing_requires = desired.missing_requires.clone();
    said_once(paths, skipped, dry_run, out);
    if let Some(mcp) = desired.mcp.as_mut() {
        gateway_access(paths, config, dry_run, mcp, out);
    }

    let mut roots = vec![
        paths.sources.clone(),
        paths.builtin_skills.clone(),
        paths.builtin_t3_themes.clone(),
    ];
    roots.extend(config.adopt_roots(&paths.home));
    let machine = machine(paths, config, manifest, &mut out.lines);
    out.checkouts = Some((manifest.projects.clone(), machine.checkouts.clone()));
    let plan = plan::plan_machine(&paths.home, &desired, &roots, &machine);
    out.lines.extend(plan.notes.iter().cloned());
    said_notes_once(paths, &plan.standing_notes, dry_run, out);
    out.problems.extend(plan.conflicts.iter().cloned());
    out.typed(plan.typed.iter().cloned());
    out.left_alone.extend(plan.conflicts.iter().cloned());
    out.mcp = plan.mcp.clone();

    if dry_run {
        if plan.actions.is_empty() {
            out.lines.push("Nothing to change.".to_owned());
        }
        out.lines.extend(
            plan.actions
                .iter()
                .map(|a| format!("would {}", a.describe(&paths.home, &paths.replaced))),
        );
        return true;
    }
    let applied = crate::apply::apply(&plan, &paths.home, keeper);
    out.lines.extend(
        applied
            .done
            .iter()
            .map(|a| a.describe(&paths.home, &paths.replaced)),
    );
    let mut kept_shown = Vec::new();
    for (original, copy) in &applied.kept {
        let copy = KeptCopy {
            original: display(&paths.home, original),
            copy: display(&paths.home, copy),
        };
        out.lines.push(format!(
            "Kept a copy of {} as {}; copy it back to restore it.",
            copy.original, copy.copy
        ));
        kept_shown.push(copy.original.clone());
        out.kept.push(copy);
    }
    out.summary = summarise(
        &paths.home,
        &paths.sources,
        number,
        &applied.done,
        (plan.conflicts.len(), &kept_shown),
        !applied.failed.is_empty(),
    );
    let ok = applied.failed.is_empty();
    for failed in applied.failed {
        out.problem(ProblemKind::WriteFailed, failed);
    }
    ok
}

/// Hooks skipped on this machine: in the report every pass, said in the output the first
/// time (mxtp runs every minute) and by every dry run. The lines already said are kept beside
/// `state.json`, written only when they change and never by a dry run.
fn said_once(paths: &Paths, skipped: Vec<ReportedProblem>, dry_run: bool, out: &mut Outcome) {
    let lines: Vec<String> = skipped.iter().map(|p| p.text.clone()).collect();
    out.typed(skipped);
    let file = paths.state.with_file_name("hooks-skipped");
    let before: std::collections::BTreeSet<String> = std::fs::read_to_string(&file)
        .unwrap_or_default()
        .lines()
        .map(str::to_owned)
        .collect();
    // A dry run (`mxtp run --dry-run`, `mxtp status`) shows every one: it is a look.
    out.lines.extend(
        lines
            .iter()
            .filter(|l| dry_run || !before.contains(*l))
            .cloned(),
    );
    let now: std::collections::BTreeSet<String> = lines.iter().cloned().collect();
    out.standing.extend(lines);
    if dry_run || now == before {
        return;
    }
    let _ = if now.is_empty() {
        std::fs::remove_file(file)
    } else {
        std::fs::create_dir_all(paths.state.parent().unwrap_or(Path::new("."))).and_then(|()| {
            crate::fsx::write_atomic(
                &file,
                (now.into_iter().collect::<Vec<_>>().join("\n") + "\n").as_bytes(),
                Some(0o600),
            )
        })
    };
}

/// Standing non-fault notices (such as skipped local instruction bridges): shown in every
/// dry run and once on real passes (so 1-minute idle passes stay completely silent and
/// write nothing), never added to `report.problems`.
fn said_notes_once(paths: &Paths, notes: &[String], dry_run: bool, out: &mut Outcome) {
    let file = paths.state.with_file_name("notes-said.json");
    let before: BTreeSet<String> = std::fs::read(&file)
        .ok()
        .and_then(|b| serde_json::from_slice(&b).ok())
        .unwrap_or_default();
    out.lines.extend(
        notes
            .iter()
            .filter(|l| dry_run || !before.contains(*l))
            .cloned(),
    );
    let now: BTreeSet<String> = notes.iter().cloned().collect();
    if dry_run || now == before {
        return;
    }
    let _ = if now.is_empty() {
        std::fs::remove_file(&file)
    } else {
        serde_json::to_vec(&now)
            .map_err(std::io::Error::other)
            .and_then(|bytes| {
                std::fs::create_dir_all(paths.state.parent().unwrap_or(Path::new(".")))?;
                crate::fsx::write_atomic(&file, &bytes, Some(0o600))
            })
    };
}

/// Whether `mxtp run` prints a pass's problems. They go to the hub in every report;
/// printing them every minute too would fill the journal (or `~/Library/Logs/mxtp.log`,
/// which nothing rotates) with the same lines.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Said {
    /// Print them all: a dry run (a look), or not the ones the last run printed.
    Changed,
    /// The same problems the last run printed: print nothing.
    Unchanged,
    /// The last run printed problems and this one has none: say they cleared.
    Cleared,
}

/// Whether `mxtp run` prints a pass's `problems`: compares them with those the last
/// real run printed, kept beside `state.json` in `problems-said.json` (0600), written only
/// when they change and never by a dry run. Called by the binary after a pass, so a pass
/// itself (an unreachable hub, a refused update) still leaves the home as it was.
#[must_use]
pub fn said(paths: &Paths, problems: &[String], dry_run: bool) -> Said {
    said_in(
        paths,
        &paths.state.with_file_name("problems-said.json"),
        problems,
        dry_run,
    )
}

/// [`said`] with its own record in `file` (beside `state.json`), for problems said apart
/// from the pass's: cookie sync's (`cookies-said.json`).
#[must_use]
pub fn said_in(paths: &Paths, file: &Path, problems: &[String], dry_run: bool) -> Said {
    if dry_run {
        return Said::Changed;
    }
    let before: Option<BTreeSet<String>> = std::fs::read(file)
        .ok()
        .and_then(|b| serde_json::from_slice(&b).ok());
    let now: BTreeSet<String> = problems.iter().cloned().collect();
    if before.as_ref().map_or(now.is_empty(), |b| *b == now) {
        return Said::Unchanged;
    }
    let _ = if now.is_empty() {
        std::fs::remove_file(file)
    } else {
        serde_json::to_vec(&now)
            .map_err(std::io::Error::other)
            .and_then(|bytes| {
                std::fs::create_dir_all(paths.state.parent().unwrap_or(Path::new(".")))?;
                crate::fsx::write_atomic(file, &bytes, Some(0o600))
            })
    };
    if now.is_empty() {
        Said::Cleared
    } else {
        Said::Changed
    }
}

/// The project checkouts and memory store this machine plans with.
pub(crate) fn machine(
    paths: &Paths,
    config: &Config,
    manifest: &Manifest,
    lines: &mut Vec<String>,
) -> plan::Machine {
    machine_from_refs(paths, config, &manifest.projects, &manifest.sources, lines)
}

fn machine_from_refs(
    paths: &Paths,
    config: &Config,
    projects: &[ProjectRef],
    sources: &[mixtape_core::release::Source],
    lines: &mut Vec<String>,
) -> plan::Machine {
    let (checkouts, notes) = checkout::find(&config.project_root_paths(&paths.home), projects);
    lines.extend(notes);
    let knowledge_remote = sources
        .iter()
        .find(|s| s.id == SourceId::Knowledge)
        .and_then(|s| s.remote.as_deref());
    let memory = if checkouts.is_empty() {
        plan::MemoryStore::None
    } else {
        project::memory_store(
            config.memory_store_path(&paths.home),
            &config.adopt_roots(&paths.home),
            (&paths.home, &paths.sources),
            knowledge_remote,
        )
    };
    let store_remotes = sources
        .iter()
        .filter(|s| matches!(s.id, SourceId::Knowledge | SourceId::PublicSkills))
        .filter_map(|s| s.remote.clone())
        .collect();
    plan::Machine {
        checkouts,
        memory,
        store_remotes,
    }
}

/// "a, b and c".
fn and_list(items: &[String]) -> String {
    match items {
        [] => String::new(),
        [one] => one.clone(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
    }
}

pub(crate) fn plural(n: usize, one: &str, many: &str) -> String {
    format!("{n} {}", if n == 1 { one } else { many })
}

/// What an agent or T3 Code folder an action touched holds.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Linked {
    Instruction,
    Skill,
    Command,
    Agent,
    T3Theme,
    T3Keybindings,
}

/// The present agents' home folders, to tell what an action's path is.
struct Folders<'a> {
    home: &'a Path,
    agents: &'a [&'static mixtape_harness::Layout],
}

impl Folders<'_> {
    fn of(&self, path: &Path) -> Option<Linked> {
        let home = self.home;
        if path == home.join(mixtape_harness::t3::KEYBINDINGS_FILE) {
            return Some(Linked::T3Keybindings);
        }
        if self
            .agents
            .iter()
            .any(|l| l.instruction_files.iter().any(|f| path == home.join(f)))
        {
            return Some(Linked::Instruction);
        }
        if path.file_name().and_then(|n| n.to_str()) == Some("AGENTS.md")
            && path
                .parent()
                .is_some_and(|p| mixtape_fs::verify_t3_antigravity_config_dir(home, p))
        {
            return Some(Linked::Instruction);
        }
        let parent = path.parent()?;
        if parent == home.join(mixtape_harness::t3::THEMES_DIR) {
            return Some(Linked::T3Theme);
        }
        let within = |dirs: &[&str]| dirs.iter().any(|d| parent == home.join(d));
        self.agents.iter().find_map(|l| {
            if within(l.agent_dirs) {
                Some(Linked::Agent)
            } else if within(l.command_dirs) {
                Some(Linked::Command)
            } else if within(l.skill_dirs) {
                Some(Linked::Skill)
            } else {
                None
            }
        })
    }
}

/// A link's name without `.md`, `.toml` or `.json`, so a subagent linked for two agents counts
/// once.
fn stem(path: &Path) -> String {
    let name = path
        .file_name()
        .map_or_else(String::new, |n| n.to_string_lossy().into_owned());
    name.strip_suffix(".md")
        .or_else(|| name.strip_suffix(".toml"))
        .or_else(|| name.strip_suffix(".json"))
        .map_or_else(|| name.clone(), str::to_owned)
}

/// The summary's "what" clause: what was linked, and whether hooks or MCP servers were
/// updated.
fn what_was_done(
    [skills, commands, subagents, t3_themes]: [usize; 4],
    (instructions, t3_keybindings): (bool, bool),
    (hooks, mcp): (bool, bool),
) -> String {
    let mut linked = Vec::new();
    if skills > 0 {
        linked.push(plural(skills, "skill", "skills"));
    }
    if commands > 0 {
        linked.push(plural(commands, "command", "commands"));
    }
    if subagents > 0 {
        linked.push(plural(subagents, "subagent", "subagents"));
    }
    if instructions {
        linked.push("the global instructions".to_owned());
    }
    if t3_themes > 0 {
        linked.push(plural(t3_themes, "T3 Code theme", "T3 Code themes"));
    }
    if t3_keybindings {
        linked.push("T3 Code keybindings".to_owned());
    }
    let mut updated = Vec::new();
    if hooks {
        updated.push("Mixtape's hooks".to_owned());
    }
    if mcp {
        updated.push("Mixtape's MCP servers".to_owned());
    }
    match (linked.is_empty(), updated.is_empty()) {
        (true, true) => "everything was already in place".to_owned(),
        (true, false) => format!("updated {}", and_list(&updated)),
        (false, true) => format!("linked {}", and_list(&linked)),
        (false, false) => format!(
            "linked {}, and updated {}",
            and_list(&linked),
            and_list(&updated)
        ),
    }
}

/// What a write changed of the person's own text beyond Mixtape's entries, for the summary:
/// lines an instruction file lost, a re-formatted file, hand-made hooks Mixtape replaced.
fn own_changes(home: &Path, action: &Action) -> Vec<String> {
    let mut out = Vec::new();
    match action {
        Action::WriteFile {
            path,
            reformats,
            replaces,
            ..
        } => {
            if *reformats {
                out.push(format!("{} was re-formatted", display(home, path)));
            }
            if !replaces.is_empty() {
                let one = replaces.len() == 1;
                out.push(format!(
                    "your own copy of {} {} in {} was removed, since Mixtape runs {} now",
                    if one { "hook" } else { "hooks" },
                    and_list(replaces),
                    display(home, path),
                    if one { "it" } else { "them" },
                ));
            }
        }
        Action::WriteInstruction { path, dropped, .. } if !dropped.is_empty() => {
            let shown: Vec<String> = dropped
                .iter()
                .take(3)
                .map(|l| l.trim_end().to_owned())
                .collect();
            out.push(format!(
                "{} lost {} ({}) for the import",
                display(home, path),
                plural(dropped.len(), "line", "lines"),
                and_list(&shown)
            ));
        }
        _ => {}
    }
    out
}

/// The `--summary` lines, from the actions that were carried out.
fn summarise(
    home: &Path,
    sources: &Path,
    number: u64,
    done: &[&Action],
    (left_alone, kept): (usize, &[String]),
    partly: bool,
) -> Vec<String> {
    let agents: Vec<_> = plan::present(home)
        .into_iter()
        .filter(|l| !l.kind.is_host())
        .collect();
    let touched_under = |dir: &str| {
        home.join(dir).exists()
            && done.iter().any(|a| match a {
                Action::CreateLink { path, .. }
                | Action::ReplaceLink { path, .. }
                | Action::RemoveLink { path, .. }
                | Action::WriteFile { path, .. }
                | Action::RemoveFile { path, .. }
                | Action::FileToLink { path, .. }
                | Action::LinkToFile { path, .. } => path.starts_with(home.join(dir)),
                _ => false,
            })
    };
    let t3_touched = touched_under(".t3");
    let claude_desktop_touched = touched_under(mixtape_harness::CLAUDE_DESKTOP_DIR);
    if agents.is_empty() && !t3_touched && !claude_desktop_touched {
        return vec![format!(
            "Update {number} has nothing to link here: no agents are set up for this login yet. mxtp links them on its next run after you install one."
        )];
    }
    let folders = Folders {
        home,
        agents: &agents,
    };
    let mut t = Tally::default();
    for action in done {
        t.note(&folders, sources, action);
    }

    let mut names: Vec<String> = agents.iter().map(|l| l.kind.to_string()).collect();
    if claude_desktop_touched {
        names.push(mixtape_core::kernel::HarnessKind::ClaudeDesktop.to_string());
    }
    if t3_touched {
        names.push(mixtape_core::kernel::HarnessKind::T3.to_string());
    }
    let count = |k| t.linked.get(&k).map_or(0, BTreeSet::len);
    let what = what_was_done(
        [
            count(Linked::Skill),
            count(Linked::Command),
            count(Linked::Agent),
            count(Linked::T3Theme),
        ],
        (t.instructions, count(Linked::T3Keybindings) > 0),
        (t.hooks, t.mcp),
    );
    let applied = if partly { "Partly applied" } else { "Applied" };
    let mut lines = vec![format!(
        "{applied} update {number} for {}: {what}.",
        and_list(&names)
    )];

    lines.extend(yours_lines(
        (&t.replaced, &t.removed, &t.changed),
        &t.imports,
        (left_alone, kept),
    ));
    lines
}

/// What the carried-out actions did, sorted for the summary.
#[derive(Default)]
struct Tally {
    linked: BTreeMap<Linked, BTreeSet<String>>,
    instructions: bool,
    hooks: bool,
    mcp: bool,
    imports: Vec<String>,
    replaced: Vec<String>,
    removed: Vec<String>,
    /// The person's own files that changed in more than one added line.
    changed: Vec<String>,
}

impl Tally {
    fn link(&mut self, kind: Linked, path: &Path) {
        self.linked.entry(kind).or_default().insert(stem(path));
    }

    fn note(&mut self, folders: &Folders<'_>, sources: &Path, action: &Action) {
        let home = folders.home;
        match action {
            Action::CreateLink { path, .. } | Action::ReplaceLink { path, .. } => {
                match folders.of(path) {
                    Some(Linked::Instruction) => self.instructions = true,
                    Some(kind) => self.link(kind, path),
                    None => {}
                }
                if let Action::ReplaceLink { from, .. } = action
                    && !from.starts_with(sources)
                {
                    self.replaced.push(format!(
                        "{} (was a link to {})",
                        display(home, path),
                        display(home, from)
                    ));
                }
            }
            Action::RemoveLink { path, target } => {
                if folders.of(path) == Some(Linked::Instruction) {
                    self.instructions = true;
                }
                if !target.starts_with(sources) {
                    self.removed.push(display(home, path));
                }
            }
            Action::WriteFile { path, .. } if folders.of(path) == Some(Linked::Instruction) => {
                self.instructions = true;
                self.imports.push(display(home, path));
            }
            Action::RemoveFile { path, .. } if folders.of(path) == Some(Linked::Instruction) => {
                self.instructions = true;
            }
            Action::WriteFile { path, .. } | Action::LinkToFile { path, .. }
                if folders.of(path) == Some(Linked::T3Theme) =>
            {
                self.link(Linked::T3Theme, path);
            }
            Action::WriteFile { path, .. } | Action::RemoveFile { path, .. }
                if *path == home.join(plan::T3_THEMES_RECORD) => {}
            Action::RemoveFile { path, .. }
                if folders.of(path) == Some(Linked::T3Theme)
                    || path.starts_with(home.join(".local/share/mixtape/builtin-t3-themes")) => {}
            Action::WriteFile { why, .. } if why.contains("MCP") => self.mcp = true,
            Action::WriteFile { .. } | Action::RemoveFile { .. } => {
                self.hooks = true;
                self.changed.extend(own_changes(home, action));
            }
            // A folder that was an exact copy of what Mixtape holds, now its link.
            Action::AdoptDir { path, .. } => {
                if folders.of(path) == Some(Linked::Skill) {
                    self.link(Linked::Skill, path);
                }
                self.replaced
                    .push(format!("{} (a copy of Mixtape's)", display(home, path)));
            }
            // A command, subagent, or T3 Code file that was the same bytes as Mixtape's, or
            // an agent's own instruction file, all of it in Global, now its link.
            Action::FileToLink { path, .. } => {
                if let Some(
                    kind @ (Linked::Command
                    | Linked::Agent
                    | Linked::T3Theme
                    | Linked::T3Keybindings),
                ) = folders.of(path)
                {
                    self.link(kind, path);
                    self.replaced
                        .push(format!("{} (a copy of Mixtape's)", display(home, path)));
                } else {
                    self.instructions = true;
                    self.replaced
                        .push(format!("{} (all of it is in Global)", display(home, path)));
                }
            }
            Action::WriteInstruction { path, dropped, .. } => {
                self.instructions = true;
                if dropped.is_empty() {
                    self.imports.push(display(home, path));
                }
                self.changed.extend(own_changes(home, action));
            }
            Action::RemoveDir { .. } => self.mcp = true,
            Action::SyncInstructionBridges { .. } => self.instructions = true,
            Action::LinkToFile { .. }
            | Action::CreateDir(_)
            | Action::Render { .. }
            | Action::RemoveRendered { .. } => {}
        }
    }
}

/// The summary's lines about the person's own things: what was replaced, removed or
/// changed, and what was left alone.
fn yours_lines(
    (replaced, removed, changed): (&[String], &[String], &[String]),
    imports: &[String],
    (left_alone, kept): (usize, &[String]),
) -> Vec<String> {
    let first = |items: &[String]| {
        let shown: Vec<String> = items.iter().take(3).cloned().collect();
        match items.len() {
            n if n > 3 => format!("{} and {} more", shown.join(", "), n - 3),
            _ => and_list(&shown),
        }
    };
    let mut lines = Vec::new();
    let mut yours = Vec::new();
    if !replaced.is_empty() {
        yours.push(format!(
            "Replaced by links to Mixtape's copies: {}.",
            first(replaced)
        ));
    }
    if !removed.is_empty() {
        yours.push(format!(
            "Removed older links no longer wanted: {}.",
            first(removed)
        ));
    }
    if !changed.is_empty() {
        let mut said = changed.join("; ");
        if let Some(c) = said.get(..1) {
            said = format!("{}{}", c.to_uppercase(), &said[1..]);
        }
        yours.push(format!("{said}."));
    }
    let import = if imports.is_empty() {
        String::new()
    } else {
        format!("; {} gained one import line", and_list(imports))
    };
    if yours.is_empty() {
        lines.push(format!("Nothing of yours was deleted or replaced{import}."));
    } else {
        lines.push(format!(
            "{} Nothing else of yours was deleted{import}.",
            yours.join(" ")
        ));
    }
    if left_alone > 0 {
        lines.push(format!(
            "Left {} alone because Mixtape doesn't manage {}; `mxtp status` lists {}.",
            plural(left_alone, "thing", "things"),
            if left_alone == 1 { "it" } else { "them" },
            if left_alone == 1 { "it" } else { "them" },
        ));
    }
    if !kept.is_empty() {
        lines.push(format!(
            "Copies of {} are kept in ~/.local/state/mixtape-client/replaced; copy one back to restore it.",
            first(kept)
        ));
    }
    lines
}
