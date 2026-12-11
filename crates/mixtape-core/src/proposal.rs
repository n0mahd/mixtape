//! The Proposal context: something a machine asks the owner to bring into Mixtape, or a
//! change made on a machine to something global (Local Mixtape, `documents/local-mixtape.md`).
//!
//! A proposal changes nothing by itself. The hub keeps it aside, out of git, until the
//! owner approves it with a passkey session; then it is an ordinary change in Knowledge,
//! and reaching the machines still needs the passkey tap. Both ends check every proposal
//! with the rules here before keeping it: the machine before it queues one, the hub before
//! it stores one. Contents travel as base64; adapters decode them, then call [`check`].

use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};

use crate::kernel::Slug;
use crate::release::CommitId;

/// Files in one proposal.
pub const MAX_FILES: usize = 200;
/// Bytes in one proposal's files, decoded.
pub const MAX_BYTES: usize = 1024 * 1024;
/// Folders deep a file may sit inside the item.
pub const MAX_DEPTH: usize = 8;
/// Bytes in one path.
pub const MAX_PATH: usize = 255;
/// Bytes in a request that sends one proposal, refused before it is parsed (base64 makes
/// the contents about a third bigger, and JSON adds the rest).
pub const MAX_BODY: usize = 2 * 1024 * 1024;
/// Proposals one paired login may have waiting.
pub const MAX_OPEN_PER_LOGIN: usize = 20;
/// Agent-staged proposals (across MCP / OAuth callers) that may wait at once.
pub const MAX_OPEN_AGENT: usize = 20;
/// Proposals the hub keeps waiting across every login.
pub const MAX_OPEN: usize = 200;
/// Characters in the "where it was found" line.
pub const MAX_FOUND: usize = 300;

/// What a proposal brings in or changes.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Kind {
    /// A skill folder: files are relative to the folder, one of them `SKILL.md`.
    Skill,
    /// A subagent definition: one file, `<name>.md`.
    Subagent,
    /// A hook folder: `hook.toml` and its script, relative to the folder.
    Hook,
    /// A memory note: one file, `<name>.md`.
    Note,
    /// An agent's own home instruction file to merge into Global `AGENTS.md`: one `.md` file.
    Instruction,
    /// Changed files of things already in Knowledge, by their path there.
    Edit,
}

impl Kind {
    /// The word for it on a page.
    #[must_use]
    pub const fn word(self) -> &'static str {
        match self {
            Self::Skill => "skill",
            Self::Subagent => "subagent",
            Self::Hook => "hook",
            Self::Note => "note",
            Self::Instruction => "instruction",
            Self::Edit => "edit",
        }
    }
}

/// One file of a proposal, as sent.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct File {
    /// Relative to the item's folder ([`Kind::Skill`], [`Kind::Hook`]), the file's own name
    /// ([`Kind::Subagent`], [`Kind::Note`]) or to Knowledge's top ([`Kind::Edit`]).
    pub path: String,
    /// The bytes, standard base64 with padding.
    pub content: String,
    /// Whether it is a program (mode 0755); otherwise 0644.
    #[serde(default)]
    pub executable: bool,
}

/// What a machine sends.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct NewProposal {
    /// The machine's own key for it (32 lowercase hex digits), so a retry from its queue
    /// never makes two.
    pub key: String,
    pub kind: Kind,
    /// The item's name, a slug. For [`Kind::Edit`], a short label such as the item edited.
    pub name: String,
    pub files: Vec<File>,
    /// For [`Kind::Edit`]: the Knowledge commit the files were edited from, when known.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub base: Option<CommitId>,
    /// Where it was found on the machine, `~/...`, shown to the owner.
    pub found: String,
    /// For a [`Kind::Note`] that Claude Code keeps beside one project: that project. Its
    /// file keeps the name it has on the machine (Claude Code's own names, such as
    /// `feedback_testing.md`), so the folder there can later become Mixtape's link.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project: Option<Slug>,
}

/// Where a proposal stands.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum State {
    Waiting,
    Approved,
    Declined,
}

/// What the hub tells a machine about one of its proposals.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Status {
    /// The machine's key for it.
    pub key: String,
    pub kind: Kind,
    pub name: String,
    pub state: State,
    /// When it was sent, or decided, in seconds since the Unix epoch.
    pub at: u64,
    /// A word from the hub, such as why it couldn't be applied.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub note: String,
}

/// Why a proposal is refused, in words for the person who sent it.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum Refused {
    #[error("its key isn't 32 lowercase hex digits")]
    Key,
    #[error("{0:?} isn't a name Mixtape can use (lowercase a-z, 0-9 and hyphens)")]
    Name(String),
    #[error("it has no files")]
    Empty,
    #[error("it has more than {MAX_FILES} files")]
    TooManyFiles,
    #[error("its files come to more than 1 MB")]
    TooBig,
    #[error("the path {0:?} isn't a plain path inside the item")]
    Path(String),
    #[error("{0:?} and another file differ only by upper and lower case")]
    Case(String),
    #[error("a {kind} must be exactly one file, {expected}")]
    OneFile {
        kind: &'static str,
        expected: String,
    },
    #[error("a skill needs a SKILL.md at its top")]
    NoSkillMd,
    #[error("a hook needs a hook.toml at its top")]
    NoHookToml,
    #[error(
        "an edit may change only skills, commands, subagents, hooks, memory notes and AGENTS.md, not {0:?}"
    )]
    EditOutside(String),
    #[error("only an edit names the commit it started from")]
    Base,
    #[error("the line saying where it was found is too long")]
    Found,
    #[error("only a memory note belongs to a project")]
    Project,
}

/// A path inside an item: plain parts only, none hidden, at most [`MAX_DEPTH`] deep and
/// [`MAX_PATH`] bytes, and no character a shell, a terminal or another system reads
/// differently (control characters, `\`, `:`).
///
/// # Errors
/// [`Refused::Path`] naming it.
pub fn check_path(path: &str) -> Result<(), Refused> {
    let bad = || Refused::Path(path.to_owned());
    if path.is_empty() || path.len() > MAX_PATH {
        return Err(bad());
    }
    let parts: Vec<&str> = path.split('/').collect();
    if parts.len() > MAX_DEPTH + 1 {
        return Err(bad());
    }
    for part in parts {
        let plain = !part.is_empty()
            && !part.starts_with('.')
            && !part
                .chars()
                .any(|c| c.is_control() || matches!(c, '\\' | ':'));
        if !plain {
            return Err(bad());
        }
    }
    Ok(())
}

/// A `.md` file, as mxtp reads subagents, commands and notes (lowercase only).
fn markdown(path: &str) -> bool {
    path.rsplit_once('.')
        .is_some_and(|(stem, ext)| !stem.is_empty() && ext == "md")
}

/// Whether an edit may touch this path of Knowledge: a file inside a skill's or a hook's
/// folder, a command, a subagent, a memory note, or the global `AGENTS.md`.
fn editable(path: &str) -> bool {
    if path == "AGENTS.md" {
        return true;
    }
    match path.split_once('/') {
        Some(("skills" | "hooks", rest)) => rest.contains('/'),
        Some(("agents" | "commands", rest)) => !rest.contains('/') && markdown(rest),
        Some(("memory", rest)) => markdown(rest),
        _ => false,
    }
}

/// Checks a proposal whose contents were decoded: `sizes` gives each file's decoded
/// length, in the order of `p.files`.
///
/// # Errors
/// The first rule it breaks.
pub fn check(p: &NewProposal, sizes: &[usize]) -> Result<(), Refused> {
    let key_ok = p.key.len() == 32
        && p.key
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
    if !key_ok {
        return Err(Refused::Key);
    }
    if p.found.chars().count() > MAX_FOUND || p.found.chars().any(char::is_control) {
        return Err(Refused::Found);
    }
    if p.project.is_some() && p.kind != Kind::Note {
        return Err(Refused::Project);
    }
    if p.kind != Kind::Edit {
        if p.base.is_some() {
            return Err(Refused::Base);
        }
        if p.project.is_some() {
            // A project note keeps its file's own name: a plain `.md` file name.
            let plain = !p.name.is_empty()
                && p.name.chars().count() <= 120
                && !p.name.contains('/')
                && check_path(&format!("{}.md", p.name)).is_ok();
            if !plain {
                return Err(Refused::Name(p.name.clone()));
            }
        } else {
            Slug::new(p.name.as_str()).map_err(|_| Refused::Name(p.name.clone()))?;
        }
    } else if p.name.is_empty()
        || p.name.chars().count() > 120
        || p.name.chars().any(char::is_control)
    {
        return Err(Refused::Name(p.name.clone()));
    }
    if p.files.is_empty() {
        return Err(Refused::Empty);
    }
    if p.files.len() > MAX_FILES {
        return Err(Refused::TooManyFiles);
    }
    if sizes.iter().sum::<usize>() > MAX_BYTES {
        return Err(Refused::TooBig);
    }
    let mut seen = BTreeSet::new();
    for f in &p.files {
        check_path(&f.path)?;
        if !seen.insert(f.path.to_lowercase()) {
            return Err(Refused::Case(f.path.clone()));
        }
    }
    let has = |name: &str| p.files.iter().any(|f| f.path == name);
    match p.kind {
        Kind::Skill if !has("SKILL.md") => Err(Refused::NoSkillMd),
        Kind::Hook if !has("hook.toml") => Err(Refused::NoHookToml),
        Kind::Subagent | Kind::Note => {
            let expected = format!("{}.md", p.name);
            if p.files.len() == 1 && p.files[0].path == expected {
                Ok(())
            } else {
                Err(Refused::OneFile {
                    kind: p.kind.word(),
                    expected,
                })
            }
        }
        Kind::Instruction => {
            if p.files.len() == 1
                && !p.files[0].path.contains('/')
                && markdown(&p.files[0].path)
                && !p.files[0].executable
            {
                Ok(())
            } else {
                Err(Refused::OneFile {
                    kind: p.kind.word(),
                    expected: "a single non-executable .md file".to_owned(),
                })
            }
        }
        Kind::Edit => match p.files.iter().find(|f| !editable(&f.path)) {
            Some(f) => Err(Refused::EditOutside(f.path.clone())),
            None => Ok(()),
        },
        Kind::Skill | Kind::Hook => Ok(()),
    }
}

/// Where a proposal's files go in Knowledge: the folder its paths are relative to (for
/// one-file kinds, the folder the file goes in). An edit's paths are already Knowledge
/// paths, so its folder is the top (`""`).
#[must_use]
pub fn destination(p: &NewProposal) -> String {
    match (p.kind, &p.project) {
        (Kind::Skill, _) => format!("skills/{}", p.name),
        (Kind::Hook, _) => format!("hooks/{}", p.name),
        (Kind::Subagent, _) => "agents".to_owned(),
        (Kind::Note, Some(project)) => format!("memory/projects/{project}"),
        (Kind::Note, None) => "memory".to_owned(),
        (Kind::Instruction, _) => "AGENTS.md".to_owned(),
        (Kind::Edit, _) => String::new(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn proposal(kind: Kind, name: &str, paths: &[&str]) -> NewProposal {
        NewProposal {
            key: "0123456789abcdef0123456789abcdef".to_owned(),
            kind,
            name: name.to_owned(),
            files: paths
                .iter()
                .map(|p| File {
                    path: (*p).to_owned(),
                    content: String::new(),
                    executable: false,
                })
                .collect(),
            base: None,
            found: "~/.claude/skills/x".to_owned(),
            project: None,
        }
    }

    #[test]
    fn plain_paths_only() {
        for ok in [
            "SKILL.md",
            "scripts/run.sh",
            "a/b/c/d/e/f/g/h/i.md",
            "notes – é.md",
        ] {
            assert_eq!(check_path(ok), Ok(()), "{ok}");
        }
        for bad in [
            "",
            "/etc/passwd",
            "../x",
            "a/../b",
            "a//b",
            "./a",
            ".env",
            "a/.git/config",
            "a\\b",
            "c:x",
            "a\u{0}b",
            "a\nb",
            "a\u{1b}b",
            "a/b/c/d/e/f/g/h/i/j.md",
        ] {
            assert!(check_path(bad).is_err(), "{bad:?}");
        }
        assert!(check_path(&"a".repeat(256)).is_err());
    }

    #[test]
    fn each_kind_has_its_shape() {
        let p = proposal(Kind::Skill, "pdf-tools", &["SKILL.md", "run.sh"]);
        assert_eq!(check(&p, &[10, 10]), Ok(()));
        assert_eq!(
            check(&proposal(Kind::Skill, "x", &["README.md"]), &[1]),
            Err(Refused::NoSkillMd)
        );
        assert_eq!(
            check(&proposal(Kind::Hook, "guard", &["run.sh"]), &[1]),
            Err(Refused::NoHookToml)
        );
        assert_eq!(
            check(&proposal(Kind::Note, "idea", &["idea.md"]), &[1]),
            Ok(())
        );
        assert!(check(&proposal(Kind::Note, "idea", &["other.md"]), &[1]).is_err());
        assert!(
            check(
                &proposal(Kind::Subagent, "rev", &["rev.md", "x.md"]),
                &[1, 1]
            )
            .is_err()
        );
        assert_eq!(
            check(&proposal(Kind::Skill, "Not A Slug", &["SKILL.md"]), &[1]),
            Err(Refused::Name("Not A Slug".into()))
        );
    }

    #[test]
    fn a_project_note_keeps_its_own_file_name() {
        let shop = Slug::new("shop").unwrap();
        let mut p = proposal(Kind::Note, "feedback_testing", &["feedback_testing.md"]);
        assert_eq!(
            check(&p, &[1]),
            Err(Refused::Name("feedback_testing".into())),
            "a Global note's name is a slug"
        );
        p.project = Some(shop.clone());
        assert_eq!(check(&p, &[1]), Ok(()));
        assert_eq!(destination(&p), "memory/projects/shop");
        let mut index = proposal(Kind::Note, "MEMORY", &["MEMORY.md"]);
        index.project = Some(shop.clone());
        assert_eq!(check(&index, &[1]), Ok(()));
        for bad in [".env", "a/b", "", "x:y"] {
            let mut q = proposal(Kind::Note, bad, &[&format!("{bad}.md")]);
            q.project = Some(shop.clone());
            assert_eq!(check(&q, &[1]), Err(Refused::Name(bad.into())), "{bad:?}");
        }
        let mut skill = proposal(Kind::Skill, "pdf", &["SKILL.md"]);
        skill.project = Some(shop);
        assert_eq!(check(&skill, &[1]), Err(Refused::Project));
        assert_eq!(
            destination(&proposal(Kind::Note, "idea", &["idea.md"])),
            "memory"
        );
    }

    #[test]
    fn edits_stay_on_things_mixtape_holds() {
        let ok = proposal(
            Kind::Edit,
            "pdf-tools",
            &[
                "skills/pdf-tools/SKILL.md",
                "AGENTS.md",
                "memory/a.md",
                "agents/r.md",
                "commands/c.md",
                "hooks/g/run.sh",
            ],
        );
        assert_eq!(check(&ok, &[1, 1, 1, 1, 1, 1]), Ok(()));
        for bad in ["mixtape/placements.toml", "skills", "hooks/x", "README.md"] {
            assert_eq!(
                check(&proposal(Kind::Edit, "x", &[bad]), &[1]),
                Err(Refused::EditOutside(bad.into())),
                "{bad}"
            );
        }
    }

    #[test]
    fn limits() {
        let p = proposal(Kind::Skill, "big", &["SKILL.md", "b.bin"]);
        assert_eq!(check(&p, &[MAX_BYTES, 1]), Err(Refused::TooBig));
        let mut p = proposal(Kind::Skill, "case", &["SKILL.md", "a.md", "A.md"]);
        assert_eq!(check(&p, &[1, 1, 1]), Err(Refused::Case("A.md".into())));
        p.key = "nope".into();
        assert_eq!(check(&p, &[1, 1, 1]), Err(Refused::Key));
        let many: Vec<String> = (0..=MAX_FILES).map(|i| format!("f{i}.md")).collect();
        let refs: Vec<&str> = std::iter::once("SKILL.md")
            .chain(many.iter().map(String::as_str))
            .collect();
        assert_eq!(
            check(&proposal(Kind::Skill, "many", &refs), &vec![1; refs.len()]),
            Err(Refused::TooManyFiles)
        );
        let mut p = proposal(Kind::Skill, "x", &["SKILL.md"]);
        p.base = Some(CommitId::new("a".repeat(40)).unwrap());
        assert_eq!(check(&p, &[1]), Err(Refused::Base));
    }
}
