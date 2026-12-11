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
    /// Optional author from `author` or `metadata.author`.
    pub author: Option<String>,
    /// Optional validated `https://` homepage URL from `homepage`, `metadata.homepage`, or
    /// `metadata.openclaw.homepage`.
    pub homepage: Option<String>,
    /// Optional source label from `source` or `metadata.source`.
    pub source: Option<String>,
    /// Where `SKILL.md` lives, for display (home shown as `~`).
    pub path: String,
    /// Other files in the skill folder, relative to it.
    pub files: Vec<String>,
    /// Those of `files` with an execute bit set (a skill's helper scripts).
    pub executables: Vec<String>,
    /// Required commands or paths from top-level `requires`, with
    /// `metadata.openclaw.requires.bins` merged for hub display and tool-tagging (`mxtp`
    /// install-gating currently enforces top-level `requires`).
    pub requires: Vec<String>,
    /// Why machines won't install it, in mxtp's words, when the folder breaks the rule
    /// for what Mixtape installs (a link leading out of the skill's own folder).
    pub skipped: Option<String>,
    pub body: Untrusted<Markdown>,
    /// What the content scanner found in `SKILL.md` and the skill's other text files.
    pub flags: Vec<crate::scan::Flag>,
}

/// Optional nested `metadata.openclaw.requires` block in `SKILL.md` frontmatter.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct OpenClawRequires {
    #[serde(default, deserialize_with = "deserialize_requires")]
    pub bins: Vec<String>,
}

/// Optional nested `metadata.openclaw` block in `SKILL.md` frontmatter.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct OpenClawMetadata {
    #[serde(default, deserialize_with = "deserialize_opt_string")]
    pub homepage: Option<String>,
    #[serde(default, deserialize_with = "deserialize_lenient")]
    pub requires: OpenClawRequires,
}

/// Optional nested `metadata` block in `SKILL.md` frontmatter.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct SkillMetadata {
    #[serde(default, deserialize_with = "deserialize_opt_string")]
    pub author: Option<String>,
    #[serde(default, deserialize_with = "deserialize_opt_string")]
    pub homepage: Option<String>,
    #[serde(default, deserialize_with = "deserialize_opt_string")]
    pub source: Option<String>,
    #[serde(default, deserialize_with = "deserialize_lenient")]
    pub openclaw: OpenClawMetadata,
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
    #[serde(default, deserialize_with = "deserialize_opt_string")]
    pub author: Option<String>,
    #[serde(default, deserialize_with = "deserialize_opt_string")]
    pub homepage: Option<String>,
    #[serde(default, deserialize_with = "deserialize_opt_string")]
    pub source: Option<String>,
    #[serde(default, deserialize_with = "deserialize_lenient")]
    pub metadata: SkillMetadata,
}

impl SkillFrontmatter {
    /// Deterministic author from `author` or `metadata.author` (single-line, trimmed).
    #[must_use]
    pub fn resolved_author(&self) -> Option<String> {
        [self.author.as_deref(), self.metadata.author.as_deref()]
            .into_iter()
            .flatten()
            .find_map(clean_inline)
    }

    /// Deterministic validated `https://` homepage URL from `homepage`, `metadata.homepage`,
    /// or `metadata.openclaw.homepage`.
    #[must_use]
    pub fn resolved_homepage(&self) -> Option<String> {
        [
            self.homepage.as_deref(),
            self.metadata.homepage.as_deref(),
            self.metadata.openclaw.homepage.as_deref(),
        ]
        .into_iter()
        .flatten()
        .find_map(valid_https_url)
    }

    /// Deterministic source attribution from `source` or `metadata.source` (single-line, trimmed).
    #[must_use]
    pub fn resolved_source(&self) -> Option<String> {
        [self.source.as_deref(), self.metadata.source.as_deref()]
            .into_iter()
            .flatten()
            .find_map(clean_inline)
    }

    /// Required commands/paths with `metadata.openclaw.requires.bins` merged in order,
    /// deduplicated.
    #[must_use]
    pub fn resolved_requires(&self) -> Vec<String> {
        let mut out = self.requires.clone();
        for bin in &self.metadata.openclaw.requires.bins {
            let trimmed = bin.trim();
            if !trimmed.is_empty() && !out.iter().any(|existing| existing == trimmed) {
                out.push(trimmed.to_owned());
            }
        }
        out
    }
}

/// Validates a strict `https://` URL with a well-formed host and no whitespace, credentials,
/// or HTML-special characters.
#[must_use]
pub fn valid_https_url(raw: &str) -> Option<String> {
    let s = raw.trim();
    let rest = s.strip_prefix("https://")?;
    if s.len() > 512
        || s.chars()
            .any(|c| c.is_control() || c.is_whitespace() || matches!(c, '<' | '>' | '"' | '\''))
    {
        return None;
    }
    let authority = rest.split(['/', '?', '#']).next().unwrap_or("");
    if authority.is_empty() || authority.contains('@') {
        return None;
    }
    let host = match authority.split_once(':') {
        Some((h, port)) => {
            if port.is_empty()
                || !port.bytes().all(|b| b.is_ascii_digit())
                || !port.parse::<u16>().is_ok_and(|p| p > 0)
            {
                return None;
            }
            h
        }
        None => authority,
    };
    if host.is_empty()
        || !host.contains('.')
        || host.starts_with('.')
        || host.ends_with('.')
        || host.contains("..")
        || !host
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'-'))
    {
        return None;
    }
    Some(s.to_owned())
}

fn clean_inline(raw: &str) -> Option<String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() || trimmed.len() > 160 || trimmed.chars().any(char::is_control) {
        return None;
    }
    Some(trimmed.to_owned())
}

fn deserialize_opt_string<'de, D>(deserializer: D) -> Result<Option<String>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    #[derive(Deserialize)]
    #[serde(untagged)]
    enum MaybeString {
        Text(String),
        Other(serde::de::IgnoredAny),
    }
    Ok(match Option::<MaybeString>::deserialize(deserializer)? {
        Some(MaybeString::Text(s)) => {
            let trimmed = s.trim();
            (!trimmed.is_empty()).then(|| trimmed.to_owned())
        }
        _ => None,
    })
}

fn deserialize_lenient<'de, D, T>(deserializer: D) -> Result<T, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Deserialize<'de> + Default,
{
    #[derive(Deserialize)]
    #[serde(untagged)]
    enum Maybe<T> {
        Val(T),
        Other(serde::de::IgnoredAny),
    }
    Ok(match Option::<Maybe<T>>::deserialize(deserializer)? {
        Some(Maybe::Val(v)) => v,
        _ => T::default(),
    })
}

/// Accepts either a single string or a list of strings in YAML frontmatter, trimming and
/// deduplicating while preserving order. Unexpected non-string shapes are ignored cleanly.
fn deserialize_requires<'de, D>(deserializer: D) -> Result<Vec<String>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    #[derive(Deserialize)]
    #[serde(untagged)]
    enum OneOrMany {
        One(String),
        Many(Vec<String>),
        Other(serde::de::IgnoredAny),
    }
    let raw = match Option::<OneOrMany>::deserialize(deserializer)? {
        Some(OneOrMany::One(s)) => vec![s],
        Some(OneOrMany::Many(v)) => v,
        None | Some(OneOrMany::Other(_)) => Vec::new(),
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

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn valid_https_url_accepts_https_and_rejects_unsafe_schemes() {
        assert_eq!(
            valid_https_url("https://mxtp.dev/skills"),
            Some("https://mxtp.dev/skills".to_owned())
        );
        assert_eq!(
            valid_https_url("  https://docs.example.com:8443/path?a=1#top  "),
            Some("https://docs.example.com:8443/path?a=1#top".to_owned())
        );
        for bad in [
            "",
            "http://example.com",
            "javascript:alert(1)",
            "data:text/html,hi",
            "https://localhost/foo",
            "https://user:pass@example.com",
            "https://example.com/a b",
            "https://example.com/<script>",
            "https://example.com:notaport",
            "https://example.com:0",
            "https://example.com:65536",
            "https://.example.com",
            "https://a..example.com",
            "https://example.com/a\u{00A0}b",
            "https://example.com/a\u{0085}b",
        ] {
            assert_eq!(valid_https_url(bad), None, "should reject {bad:?}");
        }
    }

    #[test]
    fn frontmatter_resolves_nested_metadata_and_merges_openclaw_bins() {
        let fm = SkillFrontmatter {
            name: Some("browser".to_owned()),
            description: "Drive browser".to_owned(),
            requires: vec!["ardia".to_owned()],
            author: Some("invalid\nauthor".to_owned()),
            homepage: Some("http://insecure.example.com".to_owned()),
            source: Some("invalid\tsource".to_owned()),
            metadata: SkillMetadata {
                author: Some("n0mahd".to_owned()),
                homepage: None,
                source: Some("ardia-cli".to_owned()),
                openclaw: OpenClawMetadata {
                    homepage: Some("https://ardia.example.com".to_owned()),
                    requires: OpenClawRequires {
                        bins: vec!["ardia".to_owned(), "xcodebuild".to_owned()],
                    },
                },
            },
        };
        assert_eq!(fm.resolved_author().as_deref(), Some("n0mahd"));
        assert_eq!(
            fm.resolved_homepage().as_deref(),
            Some("https://ardia.example.com")
        );
        assert_eq!(fm.resolved_source().as_deref(), Some("ardia-cli"));
        assert_eq!(fm.resolved_requires(), vec!["ardia", "xcodebuild"]);
    }
}
