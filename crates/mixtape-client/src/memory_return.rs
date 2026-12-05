//! Claude Code's notes written on this machine go back to the hub (decision "Hub
//! proposals storage and cross-machine memory return").
//!
//! After a run that reached the hub, each note Claude Code keeps beside a project checked
//! out here, in a folder that isn't Mixtape's link yet, that Mixtape doesn't hold byte for
//! byte and that the owner didn't leave outside, is queued in the outbox as a proposal
//! ([`Kind::Note`]) and sent with the others ([`crate::outbox`]). The hub keeps it aside,
//! out of git, until the owner brings it in or declines it; nothing on this machine
//! changes, and this machine never commits anything itself.
//!
//! Each note's key comes from its project, file name and bytes, so a note is proposed once
//! per content: the same text never again, an edited one afresh. The keys already handled
//! are kept in `memory-returned.json` (0600) beside `state.json`, written only when they
//! change, so a run with nothing new writes nothing and sends nothing (decision 0042).

use std::collections::BTreeSet;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};

use base64::Engine as _;
use mixtape_core::catalog::secret::secret_line;
use mixtape_core::proposal::{self, File, Kind, NewProposal};
use mixtape_core::release::SourceId;
use mixtape_fs::Sources;
use mixtape_fs::outside::NoteState;
use sha2::{Digest, Sha256};

use crate::config::{Config, Paths, State};
use crate::{checkout, fsx, outbox, sources};

/// The file beside `state.json` that holds the keys of the notes already handled.
pub const LEDGER: &str = "memory-returned.json";

/// What one look at this machine's notes did.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Returned {
    /// Notes queued for the hub, as `<project>/<file>`.
    pub queued: Vec<String>,
    /// Notes that stay here, in words; each is said once.
    pub held: Vec<String>,
}

/// A note that could go back: its project, file name, bytes and where it is (`~/...`).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Found {
    pub project: mixtape_core::kernel::Slug,
    pub file: String,
    pub bytes: Vec<u8>,
    pub shown: String,
}

/// A note's key: 32 lowercase hex digits from its project, file name and bytes.
#[must_use]
pub fn key(project: &str, file: &str, bytes: &[u8]) -> String {
    let mut h = Sha256::new();
    for part in [project.as_bytes(), b"\0", file.as_bytes(), b"\0", bytes] {
        h.update(part);
    }
    h.finalize()
        .iter()
        .take(16)
        .fold(String::new(), |mut out, b| {
            let _ = write!(out, "{b:02x}");
            out
        })
}

fn ledger_path(paths: &Paths) -> PathBuf {
    paths.state.with_file_name(LEDGER)
}

fn read_ledger(path: &Path) -> BTreeSet<String> {
    std::fs::read(path)
        .ok()
        .and_then(|b| serde_json::from_slice(&b).ok())
        .unwrap_or_default()
}

/// Every note on this machine Mixtape doesn't hold yet, as Mixtape's local copy of the
/// last update shows it. None before the first update, without projects checked out
/// here, or when `[keep]` can't be read (an unknown keep list would send what the owner
/// chose to leave outside).
#[must_use]
pub fn found(paths: &Paths, config: &Config, state: &State) -> Vec<Found> {
    found_with(paths, config, state, None)
}

/// [`found`], with the checkouts of `state.last_projects` when the pass already found them
/// (so `.git` folders aren't read twice in one run).
#[must_use]
pub fn found_with(
    paths: &Paths,
    config: &Config,
    state: &State,
    known: Option<&[checkout::Checkout]>,
) -> Vec<Found> {
    let knowledge = paths.sources.join(sources::key(&SourceId::Knowledge));
    if state.last_projects.is_empty() || !knowledge.is_dir() {
        return Vec::new();
    }
    let checkouts = match known {
        Some(known) => known.to_vec(),
        None => {
            checkout::find(
                &config.project_root_paths(&paths.home),
                &state.last_projects,
            )
            .0
        }
    };
    if checkouts.is_empty() {
        return Vec::new();
    }
    let Ok((placements, _)) = mixtape_fs::library::read_placements(&knowledge) else {
        return Vec::new();
    };
    let sources = Sources {
        home: paths.home.clone(),
        knowledge,
        public_skills: None,
        projects: checkouts
            .into_iter()
            .map(|c| mixtape_fs::Project {
                name: c.project,
                root: c.root,
            })
            .collect(),
    };
    let mut out = Vec::new();
    for group in mixtape_fs::outside::project_notes(&sources, &placements.keep) {
        let Ok(tree) = mixtape_fs::library::read_tree(&group.folder) else {
            continue;
        };
        for note in group
            .notes
            .iter()
            .filter(|n| !n.kept && n.state != NoteState::Same)
        {
            let Some(f) = tree
                .files
                .iter()
                .find(|f| f.rel.to_str() == Some(note.file.as_str()))
            else {
                continue;
            };
            out.push(Found {
                project: group.project.clone(),
                file: note.file.clone(),
                bytes: f.bytes.clone(),
                shown: format!("{}/{}", group.shown, note.file),
            });
        }
    }
    out
}

/// The proposal that returns `note`, or why it stays on this machine.
///
/// # Errors
/// Why it stays, in words.
pub fn proposal_for(note: &Found) -> Result<NewProposal, String> {
    let at = format!("Claude Code's note {} on {}", note.file, note.project);
    let Some(name) = note.file.strip_suffix(".md") else {
        return Err(format!(
            "{at} isn't named like a note (.md), so it stays on this machine"
        ));
    };
    if note.bytes.len() > proposal::MAX_BYTES {
        return Err(format!(
            "{at} is over 1 MB, so it stays on this machine; bring it in by hand"
        ));
    }
    let Ok(text) = std::str::from_utf8(&note.bytes) else {
        return Err(format!("{at} isn't text, so it stays on this machine"));
    };
    if let Some(line) = secret_line(text) {
        return Err(format!(
            "{at} looks like it holds a key (line {line}), so it stays on this machine; \
             take the key out and it goes to the hub"
        ));
    }
    // Long paths are cut to the folder Claude Code keeps notes in.
    let found = if note.shown.chars().count() <= proposal::MAX_FOUND {
        note.shown.clone()
    } else {
        format!("~/.claude/projects/…/memory/{}", note.file)
    };
    let p = NewProposal {
        key: key(note.project.as_str(), &note.file, &note.bytes),
        kind: Kind::Note,
        name: name.to_owned(),
        files: vec![File {
            path: note.file.clone(),
            content: base64::engine::general_purpose::STANDARD.encode(&note.bytes),
            executable: false,
        }],
        base: None,
        found,
        project: Some(note.project.clone()),
    };
    proposal::check(&p, &[note.bytes.len()])
        .map_err(|e| format!("{at} can't go to the hub ({e}), so it stays on this machine"))?;
    Ok(p)
}

/// Queues every note not handled before for the hub, in [`Paths::outbox`]; the caller then
/// flushes the outbox. Writes the ledger only when the notes handled changed.
#[must_use]
pub fn queue_new(paths: &Paths, config: &Config, state: &State, now: u64) -> Returned {
    queue_new_with(paths, config, state, now, None)
}

/// [`queue_new`], with the checkouts of `state.last_projects` when the pass already found
/// them ([`crate::pass::Pass::checkouts_for`]).
#[must_use]
pub fn queue_new_with(
    paths: &Paths,
    config: &Config,
    state: &State,
    now: u64,
    known: Option<&[checkout::Checkout]>,
) -> Returned {
    let ledger_file = ledger_path(paths);
    let before = read_ledger(&ledger_file);
    let mut out = Returned::default();
    let mut present = BTreeSet::new();
    for note in found_with(paths, config, state, known) {
        let k = key(note.project.as_str(), &note.file, &note.bytes);
        present.insert(k.clone());
        if before.contains(&k) {
            continue;
        }
        match proposal_for(&note) {
            Ok(p) => {
                if let Err(e) = outbox::queue(&paths.outbox, p, now) {
                    out.held.push(format!(
                        "Claude Code's note {} on {} wasn't queued for the hub: {e}",
                        note.file, note.project
                    ));
                    // Tried again next run.
                    present.remove(&k);
                    continue;
                }
                out.queued.push(format!("{}/{}", note.project, note.file));
            }
            Err(why) => out.held.push(why),
        }
    }
    // Keys of notes still here: one handled stays handled; a gone one is forgotten.
    if present != before {
        let bytes = serde_json::to_vec(&present).unwrap_or_default();
        if let Err(e) = fsx::write_private(&ledger_file, &bytes) {
            out.held.push(format!(
                "couldn't keep {}: {e}",
                crate::display(&paths.home, &ledger_file)
            ));
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_key_follows_the_note_and_its_text() {
        let a = key("shop", "staging.md", b"one");
        assert_eq!(a.len(), 32);
        assert!(
            a.bytes()
                .all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())
        );
        assert_eq!(a, key("shop", "staging.md", b"one"));
        assert_ne!(a, key("shop", "staging.md", b"two"), "edited: a new key");
        assert_ne!(a, key("blog", "staging.md", b"one"));
        assert_ne!(a, key("shop", "other.md", b"one"));
        assert_ne!(
            key("ab", "c.md", b""),
            key("a", "bc.md", b""),
            "parts can't run together"
        );
    }

    fn note(file: &str, text: &str) -> Found {
        Found {
            project: mixtape_core::kernel::Slug::new("shop").unwrap(),
            file: file.to_owned(),
            bytes: text.as_bytes().to_vec(),
            shown: format!("~/.claude/projects/-home-u-Projects-shop/memory/{file}"),
        }
    }

    #[test]
    fn a_note_goes_as_a_project_note_unless_it_holds_a_key() {
        let p = proposal_for(&note("feedback_testing.md", "Run the slow tests.\n")).unwrap();
        assert_eq!(p.kind, Kind::Note);
        assert_eq!(p.name, "feedback_testing");
        assert_eq!(
            p.project.as_ref().map(mixtape_core::kernel::Slug::as_str),
            Some("shop")
        );
        assert_eq!(p.files.len(), 1);
        assert_eq!(p.files[0].path, "feedback_testing.md");
        assert!(p.found.starts_with("~/.claude/projects/"));

        let key_note = note(
            "deploy.md",
            "Deploy with\nOPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD\n",
        );
        let why = proposal_for(&key_note).unwrap_err();
        assert!(why.contains("looks like it holds a key (line 2)"), "{why}");
        assert!(!why.contains("sk-proj"), "never repeats the key: {why}");

        assert!(proposal_for(&note("x.MD", "a")).is_err());
        let mut binary = note("bin.md", "");
        binary.bytes = vec![0xff, 0xfe];
        assert!(proposal_for(&binary).unwrap_err().contains("isn't text"));
        let mut big = note("big.md", "");
        big.bytes = vec![b'a'; proposal::MAX_BYTES + 1];
        assert!(proposal_for(&big).unwrap_err().contains("over 1 MB"));
        let mut long = note("long.md", "a");
        long.shown = format!("~/{}/long.md", "x".repeat(400));
        assert_eq!(
            proposal_for(&long).unwrap().found,
            "~/.claude/projects/…/memory/long.md"
        );
    }
}
