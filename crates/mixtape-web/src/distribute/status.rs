//! Update history, pending-change counts, build-readiness status, and post-send summary
//! lines shown on Home, Settings, and Machines.

use std::sync::Arc;

use mixtape_core::release::{Manifest, SourceId};

use super::decode_manifest;
use crate::edit::Writer;
use crate::{AppState, release};

/// One sent update, for the history in Settings.
pub(crate) struct UpdateRow {
    pub number: u64,
    pub date: String,
    pub passkey: String,
    pub auto_synced: bool,
    pub summary: String,
}

fn source_commit<'a>(manifest: &'a Manifest, id: &SourceId) -> Option<&'a str> {
    manifest
        .sources
        .iter()
        .find(|s| &s.id == id)
        .map(|s| s.commit.as_str())
}

pub(super) fn compact_summary(raw: &str) -> String {
    const MAX_CHARS: usize = 96;
    let masked = mixtape_core::catalog::secret::mask_secrets(raw);
    let clean: String = masked
        .chars()
        .map(|c| if c.is_control() { ' ' } else { c })
        .collect();
    let trimmed = clean.trim();
    if trimmed.chars().count() <= MAX_CHARS {
        return trimmed.to_owned();
    }
    let prefix: String = trimmed.chars().take(MAX_CHARS - 1).collect();
    format!("{}…", prefix.trim_end())
}

fn update_summary(
    manifest: &Manifest,
    prev: Option<&Manifest>,
    knowledge: Option<&mixtape_git::Repo>,
    public_skills: Option<&mixtape_git::Repo>,
) -> String {
    for (id, repo) in [
        (SourceId::Knowledge, knowledge),
        (SourceId::PublicSkills, public_skills),
    ] {
        let now = source_commit(manifest, &id);
        let before = prev.and_then(|p| source_commit(p, &id));
        if let Some(oid) = now
            && (prev.is_none() || before != Some(oid))
            && let Some(repo) = repo
            && let Ok(Some(subject)) = repo.commit_subject(oid)
        {
            return compact_summary(&subject);
        }
    }
    if let Some(p) = prev {
        if manifest.owner_keys != p.owner_keys {
            return "Updated trusted passkeys".to_owned();
        }
        if manifest.client_builds != p.client_builds {
            return "Updated mxtp builds".to_owned();
        }
        if manifest.projects != p.projects {
            return "Updated projects".to_owned();
        }
        if manifest.delegations_not_before != p.delegations_not_before {
            return "Updated sync policy".to_owned();
        }
    }
    String::new()
}

/// Sent updates, newest first, each paired with a short human-readable summary of what changed.
pub(crate) fn history(w: &Writer, sources: &mixtape_fs::Sources) -> Vec<UpdateRow> {
    let names: std::collections::HashMap<String, String> = w
        .signer
        .owner_keys()
        .into_iter()
        .map(|k| (k.credential_id, k.name))
        .collect();
    let knowledge = mixtape_git::Repo::open(&sources.knowledge)
        .ok()
        .map(|r| r.with_objects());
    let public_skills = sources
        .public_skills
        .as_deref()
        .and_then(|p| mixtape_git::Repo::open(p).ok())
        .map(|r| r.with_objects());
    let mut prev_manifest: Option<Manifest> = None;
    let mut rows: Vec<UpdateRow> = w
        .releases
        .numbers()
        .iter()
        .filter_map(|n| w.releases.get(*n))
        .map(|r| {
            let (passkey, auto_synced) = if let Some(sig) = &r.signature {
                (
                    names
                        .get(&sig.credential_id)
                        .cloned()
                        .unwrap_or_else(|| "a removed passkey".to_owned()),
                    false,
                )
            } else if let Some(del) = &r.delegated {
                let owner = names
                    .get(&del.delegation.signature.credential_id)
                    .cloned()
                    .unwrap_or_else(|| "a removed passkey".to_owned());
                (owner, true)
            } else {
                ("unknown".to_owned(), false)
            };
            let manifest = decode_manifest(&r);
            let date = manifest
                .as_ref()
                .map_or_else(String::new, |m| crate::edit::day_month(m.created));
            let summary = manifest.as_ref().map_or_else(String::new, |m| {
                update_summary(
                    m,
                    prev_manifest.as_ref(),
                    knowledge.as_ref(),
                    public_skills.as_ref(),
                )
            });
            if manifest.is_some() {
                prev_manifest = manifest;
            }
            UpdateRow {
                number: r.number,
                date,
                passkey,
                auto_synced,
                summary,
            }
        })
        .collect();
    rows.reverse();
    rows
}

/// Saved changes that aren't on the machines yet.
#[derive(Clone, Debug)]
pub(crate) enum Waiting {
    /// Knowledge has no commits yet: nothing to send, and nothing to say.
    Empty,
    /// Knowledge has a remote, but its branch doesn't track an upstream yet.
    NoUpstream,
    /// Nothing has ever been sent.
    NeverSent,
    /// Commits in Knowledge and public skills since the latest update's pins.
    Changes(u32),
}

impl Waiting {
    /// The line the UI shows, or None when the machines have everything.
    pub(crate) fn text(&self) -> Option<String> {
        match self {
            Self::Empty | Self::Changes(0) => None,
            Self::NoUpstream => {
                Some("Knowledge has a remote, but its branch isn't pushed to it yet".to_owned())
            }
            Self::NeverSent => Some("Nothing has been sent to your machines yet".to_owned()),
            Self::Changes(1) => Some("1 change isn't on your machines yet".to_owned()),
            Self::Changes(n) => Some(format!("{n} changes aren't on your machines yet")),
        }
    }

    /// Whether Send can deliver something now.
    pub(crate) const fn sendable(&self) -> bool {
        matches!(self, Self::NeverSent | Self::Changes(1..))
    }
}

/// Why Knowledge can't be sent at all (no commits, or a remote whose branch isn't pushed yet).
fn unsendable(knowledge: &std::path::Path) -> Option<Waiting> {
    let Ok(repo) = mixtape_git::Repo::open(knowledge) else {
        return Some(Waiting::Empty);
    };
    if repo.head().is_err() {
        return Some(Waiting::Empty);
    }
    if repo.remote_url().ok().flatten().is_some() && repo.upstream_head().ok().flatten().is_none() {
        return Some(Waiting::NoUpstream);
    }
    None
}

/// What a page's memo of [`waiting`] or [`changes_since_sent`] is keyed by: the store's
/// generation (bumped by every save and by the watcher), the releases folder's stat and
/// the repos' refs. None, so the answer is worked out afresh, while the folder is missing
/// or any of them changed within the racy window.
fn page_memo_key(s: &AppState) -> Option<crate::snapshot::MemoKey> {
    let releases = s.writer.as_ref()?.releases.stat_key()?;
    let mut repos = vec![s.sources.knowledge.as_path()];
    repos.extend(s.sources.public_skills.as_deref());
    Some(crate::snapshot::MemoKey {
        generation: s.slices.generation(),
        releases: Some(releases),
        repos: mixtape_fs::read_cache::git_fingerprint(&repos)?,
    })
}

/// Counts what's waiting, for a page: never what Send itself checks. None on a
/// read-only hub.
pub(crate) async fn waiting(s: &AppState) -> Option<Waiting> {
    s.writer.as_ref()?;
    let key = page_memo_key(s);
    if let Some(kept) = key.as_ref().and_then(|k| s.slices.waiting.get(k)) {
        return kept;
    }
    let answer = count_waiting(s).await;
    if let Some(k) = key {
        s.slices.waiting.keep(k, answer.clone());
    }
    answer
}

async fn count_waiting(s: &AppState) -> Option<Waiting> {
    let knowledge = s.sources.knowledge.clone();
    if let Some(stuck) = tokio::task::spawn_blocking(move || unsendable(&knowledge))
        .await
        .ok()?
    {
        return Some(stuck);
    }
    changes_since_sent(s).await
}

/// Commits in Knowledge and public skills since the latest update's pins (`NeverSent`
/// when there is none), whether or not Send could deliver them now.
async fn changes_since_sent(s: &AppState) -> Option<Waiting> {
    let key = page_memo_key(s);
    if let Some(kept) = key.as_ref().and_then(|k| s.slices.unsent.get(k)) {
        return kept;
    }
    let answer = count_changes_since_sent(s).await;
    if let Some(k) = key {
        s.slices.unsent.keep(k, answer.clone());
    }
    answer
}

async fn count_changes_since_sent(s: &AppState) -> Option<Waiting> {
    let w = s.writer.as_ref()?;
    let Some(latest) = w.releases.latest().and_then(|r| decode_manifest(&r)) else {
        return Some(Waiting::NeverSent);
    };
    let sources = Arc::clone(&s.sources);
    tokio::task::spawn_blocking(move || {
        let mut repos = vec![(SourceId::Knowledge, sources.knowledge.clone())];
        if let Some(p) = &sources.public_skills {
            repos.push((SourceId::PublicSkills, p.clone()));
        }
        let count = repos
            .iter()
            .filter_map(|(id, root)| {
                let pin = latest.source(id)?;
                let repo = mixtape_git::Repo::open(root).ok()?;
                let since = repo.commits_since(pin.commit.as_str()).ok().flatten()?;
                // Count only what Send can deliver: Send pushes Knowledge (or serves it from
                // the hub when it has no remote); public skills with a remote reach machines
                // only once the owner has pushed them.
                let held_back = match id {
                    SourceId::PublicSkills if repo.remote_url().ok().flatten().is_some() => {
                        repo.unpushed().ok().flatten().unwrap_or(0)
                    }
                    _ => 0,
                };
                Some(since.saturating_sub(held_back))
            })
            .sum();
        Waiting::Changes(count)
    })
    .await
    .ok()
}

/// New mxtp builds in the hub's `dist` folder that the latest update doesn't name yet,
/// in a calm line: they reach machines only with the next update the owner's passkey signs,
/// never through background sync (decision "Signed self-updating mxtp"). None before
/// the first update, which names whatever is there.
pub(crate) async fn builds_waiting(s: &AppState) -> Option<String> {
    let w = s.writer.as_ref()?;
    let latest = w.releases.latest().and_then(|r| decode_manifest(&r))?;
    let dist = w.state_dir.join("dist");
    let targets = tokio::task::spawn_blocking(move || {
        release::builds_to_send(&release::client_builds_shown(&dist), &latest.client_builds)
    })
    .await
    .ok()?;
    match targets.as_slice() {
        [] => None,
        [one] => Some(format!(
            "A new mxtp build for {one} is ready. It goes out with your next passkey-signed update."
        )),
        many => Some(format!(
            "New mxtp builds for {} are ready. They go out with your next passkey-signed update.",
            many.join(", ")
        )),
    }
}

/// Whether this machine's agents show what the owner asked for, so a difference there is
/// worth flagging: an update has been sent, mxtp on the hub's own machine reported
/// applying the latest one, and no saved change waits to be sent. Until then every
/// difference is just "not sent yet", and Home's Send line is the one signal.
pub(crate) async fn delivered(s: &AppState) -> bool {
    let Some(w) = s.writer.as_ref() else {
        return false;
    };
    let Some(latest) = w.releases.numbers().last().copied() else {
        return false;
    };
    let applied = w
        .clients
        .list()
        .iter()
        .filter(|c| c.machine.eq_ignore_ascii_case(&s.hub))
        .any(|c| c.report.as_ref().and_then(|r| r.release) == Some(latest));
    applied && matches!(changes_since_sent(s).await, Some(Waiting::Changes(0)))
}

/// The "other things" line for the update just sent, for the notice after sending.
pub(crate) fn sent_others(s: &AppState) -> Option<crate::views::OthersView> {
    let w = s.writer.as_ref()?;
    let latest = w.releases.numbers().last().copied()?;
    let last = w.last_sent.lock().ok()?;
    let (number, others) = last.as_ref()?;
    if *number != latest {
        return None;
    }
    crate::views::OthersView::of(others)
}
