//! Home's Get started: the three things a new hub needs (a passkey checked once, which
//! turns on background sync; something in Mixtape; a paired machine), shown as one short
//! checklist until all three are done. Then it is gone, and Home is the tiles and To
//! review. There is no "send" step: once the passkey is checked, every change reaches the
//! machines on its own (decision 0108). [`sync_notice`] is To review's one line about
//! background sync, shown only when it needs the owner.
//!
//! Nothing is recorded: every step is read from what the hub holds, so the checklist can't
//! drift from it. Passkeys and sent updates stay, so in practice it comes back only if
//! every machine is removed, with the one step that needs doing again.
//!
//! [`get_started`] is a pure function of [`Facts`], which [`facts`] gathers.

use std::collections::BTreeSet;

use mixtape_core::kernel::Scope;
use mixtape_fs::outside::{HookOwner, NoteState};

use crate::AppState;
use crate::delegation::{SyncState, SyncView};
use crate::import::plural;
use crate::views::Snapshot;

/// What Get started is worked out from.
#[derive(Debug, Default)]
pub(crate) struct Facts {
    /// The hub holds a passkey, so updates can be signed.
    pub has_passkey: bool,
    pub signed_in: bool,
    /// What Mixtape holds, in words ("5 skills, 3 notes and 1 hook"); empty when nothing.
    pub held: String,
    /// What this machine has outside Mixtape that can be brought in.
    pub found: Found,
    /// Paired machines, one per name.
    pub machines: Vec<String>,
    /// Background sync is on, or the owner paused it on purpose: the passkey has been
    /// checked, and nothing is left for Get started to ask.
    pub sync_settled: bool,
}

/// Outside items on this machine that Get started's second step brings in.
#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub(crate) struct Found {
    pub skills: usize,
    pub notes: usize,
    pub hooks: usize,
}

impl Found {
    /// Outside skills, notes and hooks not already waiting in `From your machines`.
    #[must_use]
    pub fn of(snap: &Snapshot, pending: &crate::proposal_review::PendingNotes) -> Self {
        let o = &snap.outside;
        Self {
            skills: crate::import::outside_count(snap),
            notes: o
                .memory
                .iter()
                .flat_map(|p| {
                    p.notes.iter().filter(|n| {
                        !n.kept
                            && n.state == NoteState::New
                            && !pending.contains(p.project.as_str(), &n.file, &p.shown)
                    })
                })
                .count(),
            hooks: o
                .hooks
                .iter()
                .filter(|h| {
                    crate::import::is_visible_outside_hook(h) && h.owner == HookOwner::Owner
                })
                .count(),
        }
    }

    const fn total(self) -> usize {
        self.skills + self.notes + self.hooks
    }

    /// Where to bring them in: the first page that has some.
    const fn href(self) -> &'static str {
        if self.skills > 0 {
            "/skills/tidy"
        } else if self.notes > 0 {
            "/memory#outside"
        } else {
            "/hooks#outside"
        }
    }
}

/// "3 skills, 2 notes and 1 hook"; empty when all are zero.
#[must_use]
pub(crate) fn counted(skills: usize, notes: usize, hooks: usize) -> String {
    let parts: Vec<String> = [
        (skills, "skill", "skills"),
        (notes, "note", "notes"),
        (hooks, "hook", "hooks"),
    ]
    .into_iter()
    .filter(|(n, ..)| *n > 0)
    .map(|(n, one, many)| plural(n, one, many))
    .collect();
    match parts.as_slice() {
        [] => String::new(),
        [one] => one.clone(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
    }
}

/// What a step offers.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Offer {
    None,
    Link(&'static str, String),
    /// One passkey check that turns on background sync for good.
    Verify,
}

#[derive(Debug, Clone)]
pub struct Step {
    pub num: usize,
    pub title: &'static str,
    pub detail: String,
    pub done: bool,
    /// Something is in the way (no remote yet): the detail reads as a problem.
    pub warn: bool,
    pub offer: Offer,
    /// The first step left with an action has the one solid button.
    pub primary: bool,
}

#[derive(Debug, Clone)]
pub struct GetStarted {
    pub steps: Vec<Step>,
    pub done: usize,
    /// Step 2 is open, so To review leaves outside items to it.
    pub bringing_in: bool,
}

impl GetStarted {
    /// A step offers the passkey check, so the sheet needs the passkey script's hooks.
    #[must_use]
    pub fn verifies(&self) -> bool {
        self.steps.iter().any(|s| s.offer == Offer::Verify)
    }
}

fn step(num: usize, title: &'static str, detail: impl Into<String>, done: bool) -> Step {
    Step {
        num,
        title,
        detail: detail.into(),
        done,
        warn: false,
        offer: Offer::None,
        primary: false,
    }
}

fn passkey(f: &Facts) -> Step {
    const TITLE: &str = "Add your passkey";
    if !f.has_passkey {
        return Step {
            offer: Offer::Link("Create passkey", "/signin?next=/".to_owned()),
            ..step(
                1,
                TITLE,
                "Check it once and everything syncs on its own",
                false,
            )
        };
    }
    if f.sync_settled {
        return step(1, TITLE, "Added · syncing in the background", true);
    }
    if !f.signed_in {
        return Step {
            offer: Offer::Link("Sign in", "/signin?next=/".to_owned()),
            ..step(1, TITLE, "Sign in once to turn on background sync", false)
        };
    }
    Step {
        offer: Offer::Verify,
        ..step(
            1,
            TITLE,
            "Added · one passkey check turns on background sync",
            false,
        )
    }
}

fn bring_in(f: &Facts) -> Step {
    const TITLE: &str = "Import what's here";
    if !f.held.is_empty() {
        return step(2, TITLE, format!("{} in Mixtape", f.held), true);
    }
    let found = f.found;
    if found.total() > 0 {
        let words = counted(found.skills, found.notes, found.hooks);
        return Step {
            offer: Offer::Link("Import", found.href().to_owned()),
            ..step(2, TITLE, format!("{words} on this machine"), false)
        };
    }
    let href = if f.signed_in {
        "/skills/new"
    } else {
        "/signin?next=/skills/new"
    };
    Step {
        offer: Offer::Link("New skill", href.to_owned()),
        ..step(2, TITLE, "Nothing found on this machine", false)
    }
}

fn add_machine(f: &Facts) -> Step {
    const TITLE: &str = "Add a machine";
    match f.machines.as_slice() {
        [] => Step {
            offer: Offer::Link("Add", "/machines".to_owned()),
            ..step(3, TITLE, "Each one takes every update you send", false)
        },
        [one] => step(3, TITLE, format!("{one} paired"), true),
        many => step(3, TITLE, format!("{} machines paired", many.len()), true),
    }
}

/// Get started, or None once every step is done.
#[must_use]
pub(crate) fn get_started(f: &Facts) -> Option<GetStarted> {
    let mut steps = vec![passkey(f), bring_in(f), add_machine(f)];
    if steps.iter().all(|s| s.done) {
        return None;
    }
    if let Some(first) = steps
        .iter_mut()
        .find(|s| !s.done && matches!(s.offer, Offer::Link(..) | Offer::Verify))
    {
        first.primary = true;
    }
    Some(GetStarted {
        done: steps.iter().filter(|s| s.done).count(),
        bringing_in: !steps[1].done,
        steps,
    })
}

/// To review's one line about background sync: only when it needs the owner.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum SyncNotice {
    /// The owner paused it; Resume is one passkey tap.
    Paused(String),
    /// Never turned on, and Get started isn't asking for it: Turn on is one passkey tap.
    Off(String),
    /// An update needs the owner's own passkey (the passkeys changed): Send.
    NeedsTap(String),
    /// The last background round couldn't send (a remote out of reach): just words.
    Failed(String),
}

impl SyncNotice {
    /// Its `data-sync-notice` value.
    #[must_use]
    pub const fn kind(&self) -> &'static str {
        match self {
            Self::Paused(_) => "paused",
            Self::Off(_) => "off",
            Self::NeedsTap(_) => "needs-tap",
            Self::Failed(_) => "failed",
        }
    }

    /// It offers Send, so its section needs the passkey script's hooks.
    #[must_use]
    pub const fn sends(&self) -> bool {
        matches!(self, Self::NeedsTap(_))
    }
}

/// The notice for `view` (a signed-in owner's), with `waiting` the line about saved
/// changes not on the machines yet. None while sync just works, and while Get started
/// (`asks`) already offers the passkey check.
#[must_use]
pub(crate) fn sync_notice(
    view: Option<&SyncView>,
    waiting: Option<&str>,
    asks: bool,
) -> Option<SyncNotice> {
    let view = view?;
    let held = |lead: &str| match waiting {
        Some(w) => format!("{w}. {lead}"),
        None => lead.to_owned(),
    };
    match view.state {
        SyncState::Paused => Some(SyncNotice::Paused(held(
            "Changes you save stay on the hub until you resume.",
        ))),
        SyncState::Off if asks => None,
        SyncState::Off => Some(SyncNotice::Off(held(
            "Check your passkey once and every change syncs on its own.",
        ))),
        _ => view
            .needs_tap
            .clone()
            .map(SyncNotice::NeedsTap)
            .or_else(|| view.problem.clone().map(SyncNotice::Failed)),
    }
}

/// Paired machines, one per name (a machine can pair more than one login).
#[must_use]
pub(crate) fn machines(paired: &[String]) -> Vec<String> {
    let mut seen = BTreeSet::new();
    paired
        .iter()
        .filter(|m| seen.insert(m.to_ascii_lowercase()))
        .cloned()
        .collect()
}

/// What Mixtape holds, in words; empty when it holds nothing.
#[must_use]
pub(crate) fn held(snap: &Snapshot) -> String {
    let c = &snap.catalog;
    let notes = c.memory.iter().filter(|m| m.scope == Scope::Global).count();
    let words = counted(c.skills.len(), notes, c.hooks.len());
    let servers = c.mcp_servers.len() + c.mcp_gateway.len();
    if !words.is_empty() {
        words
    } else if servers > 0 {
        plural(servers, "MCP server", "MCP servers")
    } else if c.instructions.is_empty() {
        String::new()
    } else {
        "Instructions".to_owned()
    }
}

/// Gathers [`Facts`] for Home. None on a read-only hub, which can't sign or send.
pub(crate) fn facts(
    s: &AppState,
    snap: &Snapshot,
    signed_in: bool,
    pending: &crate::proposal_review::PendingNotes,
) -> Option<Facts> {
    let w = s.writer.as_ref()?;
    let now = crate::clients::now();
    Some(Facts {
        has_passkey: w.signer.has_keys(),
        signed_in,
        held: held(snap),
        found: Found::of(snap, pending),
        machines: machines(&s.paired_machines()),
        sync_settled: w.delegation.is_active(now) || w.delegation.is_paused(),
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn details(g: &GetStarted) -> Vec<&str> {
        g.steps.iter().map(|s| s.detail.as_str()).collect()
    }

    #[test]
    fn a_new_hub_starts_with_its_passkey_and_has_three_steps() {
        let g = get_started(&Facts::default()).unwrap();
        assert_eq!(g.done, 0);
        assert_eq!(g.steps.len(), 3, "no Send your first update step");
        assert!(g.steps[0].primary);
        assert_eq!(g.steps.iter().filter(|s| s.primary).count(), 1);
        assert!(g.bringing_in && !g.verifies());
        assert_eq!(
            details(&g),
            [
                "Check it once and everything syncs on its own",
                "Nothing found on this machine",
                "Each one takes every update you send",
            ]
        );
    }

    #[test]
    fn a_passkey_not_yet_checked_offers_the_one_check_that_turns_on_sync() {
        let mut f = Facts {
            has_passkey: true,
            ..Facts::default()
        };
        let g = get_started(&f).unwrap();
        assert_eq!(
            g.steps[0].offer,
            Offer::Link("Sign in", "/signin?next=/".to_owned())
        );
        f.signed_in = true;
        let g = get_started(&f).unwrap();
        assert_eq!(g.steps[0].offer, Offer::Verify);
        assert!(g.verifies() && g.steps[0].primary);
        f.sync_settled = true;
        let g = get_started(&f).unwrap();
        assert!(g.steps[0].done && !g.verifies());
        assert_eq!(g.steps[0].detail, "Added · syncing in the background");
    }

    #[test]
    fn bring_in_counts_what_is_found_and_leads_to_its_page() {
        let mut f = Facts {
            has_passkey: true,
            signed_in: true,
            sync_settled: true,
            found: Found {
                skills: 0,
                notes: 2,
                hooks: 1,
            },
            ..Facts::default()
        };
        let g = get_started(&f).unwrap();
        assert_eq!(g.steps[1].detail, "2 notes and 1 hook on this machine");
        assert_eq!(
            g.steps[1].offer,
            Offer::Link("Import", "/memory#outside".to_owned())
        );
        assert!(g.steps[1].primary);
        f.found.skills = 3;
        let g = get_started(&f).unwrap();
        assert_eq!(
            g.steps[1].detail,
            "3 skills, 2 notes and 1 hook on this machine"
        );
        assert_eq!(
            g.steps[1].offer,
            Offer::Link("Import", "/skills/tidy".to_owned())
        );
        f.held = "3 skills".to_owned();
        let g = get_started(&f).unwrap();
        assert!(g.steps[1].done && !g.bringing_in);
        assert_eq!(g.steps[1].detail, "3 skills in Mixtape");
    }

    #[test]
    fn it_is_gone_once_every_step_is_done() {
        let f = Facts {
            has_passkey: true,
            signed_in: true,
            held: "1 skill".to_owned(),
            machines: machines(&["box".to_owned(), "BOX".to_owned()]),
            sync_settled: true,
            ..Facts::default()
        };
        assert!(get_started(&f).is_none());
        // Every machine removed: back, with only that step to do.
        let g = get_started(&Facts {
            machines: Vec::new(),
            ..f
        })
        .unwrap();
        assert_eq!(g.done, 2);
        assert!(g.steps[2].primary);
    }

    #[test]
    fn to_review_speaks_of_sync_only_when_it_needs_the_owner() {
        let view = |state, problem: Option<&str>, needs_tap: Option<&str>| SyncView {
            state,
            problem: problem.map(str::to_owned),
            needs_tap: needs_tap.map(str::to_owned),
            routine_only: false,
        };
        let on = view(SyncState::Synced, None, None);
        assert_eq!(
            sync_notice(
                Some(&on),
                Some("1 change isn't on your machines yet"),
                false
            ),
            None
        );
        assert_eq!(
            sync_notice(None, Some("x"), false),
            None,
            "visitors see nothing"
        );
        let paused = view(SyncState::Paused, None, None);
        assert!(matches!(
            sync_notice(Some(&paused), Some("2 changes aren't on your machines yet"), false),
            Some(SyncNotice::Paused(t)) if t.starts_with("2 changes")
        ));
        let off = view(SyncState::Off, None, None);
        assert_eq!(
            sync_notice(Some(&off), None, true),
            None,
            "Get started asks"
        );
        assert!(matches!(
            sync_notice(Some(&off), None, false),
            Some(SyncNotice::Off(_))
        ));
        let keys = view(SyncState::Held, Some("a"), Some("Your passkeys changed."));
        let n = sync_notice(Some(&keys), None, false).unwrap();
        assert!(n.sends() && n.kind() == "needs-tap");
        let offline = view(SyncState::Held, Some("couldn't reach"), None);
        assert!(matches!(
            sync_notice(Some(&offline), None, false),
            Some(SyncNotice::Failed(t)) if !t.contains("passkey")
        ));
    }

    #[test]
    fn counts_read_as_a_list() {
        assert_eq!(counted(0, 0, 0), "");
        assert_eq!(counted(1, 0, 0), "1 skill");
        assert_eq!(counted(2, 0, 3), "2 skills and 3 hooks");
        assert_eq!(counted(1, 1, 1), "1 skill, 1 note and 1 hook");
    }
}
