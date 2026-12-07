use serde::Deserialize;

use crate::kernel::{Scope, Slug};
use crate::untrusted::{Markdown, Untrusted};

/// Where a skill's source lives.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub enum SkillHome {
    /// The private knowledge repo.
    Private,
    /// The public skills repo.
    Public,
    /// A registered project's `.agents/skills`.
    Project(Slug),
}

impl SkillHome {
    #[must_use]
    pub fn scope(&self) -> Scope {
        match self {
            Self::Private | Self::Public => Scope::Global,
            Self::Project(p) => Scope::Project(p.clone()),
        }
    }

    /// The URL segment for this home: `private`, `public` or the project name.
    #[must_use]
    pub fn key(&self) -> &str {
        match self {
            Self::Private => "private",
            Self::Public => "public",
            Self::Project(p) => p.as_str(),
        }
    }

    pub(crate) const fn rank(&self) -> u8 {
        match self {
            Self::Public => 0,
            Self::Private => 1,
            Self::Project(_) => 2,
        }
    }
}

/// A skill folder with a `SKILL.md`.
#[derive(Clone, Debug)]
pub struct Skill {
    /// The folder name. Harnesses link skills by folder name, so this is the identity.
    pub name: Slug,
    pub home: SkillHome,
    pub description: String,
    /// The `name` field in the frontmatter when it differs from the folder name.
    pub declared_name: Option<String>,
    /// Where `SKILL.md` lives, for display (home shown as `~`).
    pub path: String,
    /// Other files in the skill folder, relative to it.
    pub files: Vec<String>,
    /// Those of `files` with an execute bit set (a skill's helper scripts).
    pub executables: Vec<String>,
    /// Commands or paths that must exist on a machine for this skill to install there.
    pub requires: Vec<String>,
    /// Why machines won't install it, in mixtaped's words, when the folder breaks the rule
    /// for what Mixtape installs (a link leading out of the skill's own folder).
    pub skipped: Option<String>,
    pub body: Untrusted<Markdown>,
    /// What the content scanner found in `SKILL.md` and the skill's other text files.
    pub flags: Vec<crate::scan::Flag>,
}

/// The frontmatter fields Mixtape reads from `SKILL.md`. Others are kept in the file but
/// ignored here.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct SkillFrontmatter {
    pub name: Option<String>,
    #[serde(default)]
    pub description: String,
    /// Optional commands or paths required on a machine (`requires: [ardia]` or `requires: ardia`).
    #[serde(default, deserialize_with = "deserialize_requires")]
    pub requires: Vec<String>,
}

/// Accepts either a single string or a list of strings in YAML frontmatter, trimming and
/// deduplicating while preserving order.
fn deserialize_requires<'de, D>(deserializer: D) -> Result<Vec<String>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    #[derive(Deserialize)]
    #[serde(untagged)]
    enum OneOrMany {
        One(String),
        Many(Vec<String>),
    }
    let raw = match Option::<OneOrMany>::deserialize(deserializer)? {
        None => Vec::new(),
        Some(OneOrMany::One(s)) => vec![s],
        Some(OneOrMany::Many(v)) => v,
    };
    let mut out = Vec::new();
    for item in raw {
        let trimmed = item.trim();
        if !trimmed.is_empty() && !out.iter().any(|existing| existing == trimmed) {
            out.push(trimmed.to_owned());
        }
    }
    Ok(out)
}
