//! The skill library's view of one read of the store: where skills were installed from
//! (the `skills` CLI's locks), which same-named copies differ, and what needs the owner's
//! attention. Worked out once per snapshot, so the list renders without touching disk.

use std::collections::{BTreeMap, HashMap};
use std::path::Path;

use mixtape_core::catalog::{Catalog, Skill, SkillHome};
use mixtape_core::distribution::HarnessView;
use mixtape_core::kernel::HarnessKind;
use mixtape_fs::Sources;
use mixtape_fs::lock::{self, LockKind};
use mixtape_fs::skill_folder::{self, Copy};

use crate::views::{Choice, SkillGroup, SkillRow, SkillSection, Snapshot};

#[derive(Debug, Clone)]
struct TrackedSource {
    /// Validated GitHub `owner/repo` slug when the record is a GitHub source.
    github_slug: Option<String>,
    /// Validated `https://github.com/...` URL when the record is a GitHub source.
    github_url: Option<String>,
    /// True when the GitHub record came from the writable primary lock (not display-only fallback).
    primary_github: bool,
    /// Display attribution for non-GitHub records (`local`, `node_modules`, `well-known`, etc.).
    display_source: Option<String>,
}

fn strip_http_scheme(s: &str) -> Option<&str> {
    if s.as_bytes()
        .get(..8)
        .is_some_and(|p| p.eq_ignore_ascii_case(b"https://"))
    {
        Some(&s[8..])
    } else if s
        .as_bytes()
        .get(..7)
        .is_some_and(|p| p.eq_ignore_ascii_case(b"http://"))
    {
        Some(&s[7..])
    } else {
        None
    }
}

/// Extracts a credential-free authority from a URL remainder (`host` or `host:port`),
/// rejecting `user:pass@` userinfo and non-port `:` segments.
fn clean_url_authority(rest: &str) -> Option<&str> {
    let authority = rest.split(['/', '?', '#']).next().unwrap_or("");
    if authority.is_empty() || authority.contains('@') {
        return None;
    }
    if !authority.starts_with('[')
        && let Some((host, port)) = authority.split_once(':')
        && (host.is_empty()
            || port.is_empty()
            || !port.bytes().all(|b| b.is_ascii_digit())
            || !port.parse::<u16>().is_ok_and(|p| p > 0))
    {
        return None;
    }
    Some(authority)
}

/// Formats a non-GitHub `.skill-lock.json` `Record.source` into a crisp, safe display label.
fn format_lock_source(source: &str, source_type: &str) -> Option<String> {
    let trimmed = source.trim();
    if trimmed.is_empty() || trimmed.chars().any(char::is_control) {
        return None;
    }
    let cleaned = match source_type {
        "well-known" => {
            let rest = strip_http_scheme(trimmed).unwrap_or(trimmed);
            clean_url_authority(rest)?
        }
        "node_modules" => {
            if trimmed.starts_with('@')
                && trimmed.matches('/').count() == 1
                && !trimmed.contains('\\')
            {
                trimmed
            } else {
                trimmed
                    .trim_end_matches('/')
                    .rsplit(['/', '\\'])
                    .next()
                    .unwrap_or("")
            }
        }
        "local" => trimmed
            .trim_end_matches('/')
            .rsplit(['/', '\\'])
            .next()
            .unwrap_or(""),
        _ => {
            if let Some(rest) = strip_http_scheme(trimmed) {
                clean_url_authority(rest)?
            } else if trimmed.contains('/') || trimmed.contains('\\') {
                trimmed
                    .trim_end_matches(['/', '\\'])
                    .rsplit(['/', '\\'])
                    .next()
                    .unwrap_or("")
            } else {
                trimmed
            }
        }
    };
    let cleaned = cleaned.trim();
    if cleaned.is_empty() || cleaned.len() > 80 || cleaned == "." || cleaned == ".." {
        return None;
    }
    Some(cleaned.to_owned())
}

#[derive(Debug, Default)]
pub struct Index {
    /// Lock attribution of Global skills, by name (primary lock + `~/.agents/.skill-lock.json` fallback).
    global_sources: HashMap<String, TrackedSource>,
    /// Lock attribution of project skills, by project then name (each `skills-lock.json`).
    project_sources: HashMap<String, HashMap<String, TrackedSource>>,
    /// Names held in more than one place, with each copy's fingerprint.
    copies: BTreeMap<String, Vec<Copy>>,
}

impl Index {
    /// Reads the locks and fingerprints the copies of names that occur more than once.
    #[must_use]
    pub fn read(
        sources: &Sources,
        global_lock: &Path,
        catalog: &Catalog,
        harnesses: &[HarnessView],
        cache: Option<&mixtape_fs::read_cache::ReadCache>,
    ) -> Self {
        let collect_records = |lock_file: Option<lock::LockFile>, primary: bool| {
            lock_file.map_or_else(HashMap::new, |l| {
                l.records
                    .iter()
                    .filter_map(|(name, r)| {
                        if let Some(g) = r.github() {
                            let github_url = crate::updates::discover::github_url(
                                &g.owner,
                                &g.repo,
                                g.git_ref.as_deref(),
                                g.folder.as_deref(),
                            );
                            return Some((
                                name.clone(),
                                TrackedSource {
                                    github_slug: Some(g.slug()),
                                    github_url,
                                    primary_github: primary,
                                    display_source: None,
                                },
                            ));
                        }
                        let display_source = format_lock_source(&r.source, &r.source_type)?;
                        Some((
                            name.clone(),
                            TrackedSource {
                                github_slug: None,
                                github_url: None,
                                primary_github: false,
                                display_source: Some(display_source),
                            },
                        ))
                    })
                    .collect()
            })
        };
        let mut global_sources = collect_records(
            lock::read_lock(global_lock, LockKind::Global)
                .ok()
                .flatten(),
            true,
        );
        let fallback_lock = lock::global_lock_path(&sources.home, None);
        if global_lock != fallback_lock {
            let fallback = lock::read_lock_strict(&sources.home, &fallback_lock, LockKind::Global)
                .ok()
                .flatten();
            for (name, src) in collect_records(fallback, false) {
                global_sources.entry(name).or_insert(src);
            }
        }
        Self {
            global_sources,
            project_sources: sources
                .projects
                .iter()
                .map(|p| {
                    (
                        p.name.to_string(),
                        collect_records(
                            lock::read_lock(&lock::project_lock_path(&p.root), LockKind::Project)
                                .ok()
                                .flatten(),
                            true,
                        ),
                    )
                })
                .collect(),
            copies: skill_folder::same_named_with(sources, catalog, harnesses, cache),
        }
    }

    fn entry(&self, home: &SkillHome, name: &str) -> Option<&TrackedSource> {
        match home {
            SkillHome::Private | SkillHome::Public => self.global_sources.get(name),
            SkillHome::Project(p) => self.project_sources.get(p.as_str())?.get(name),
        }
    }

    /// Where the `skills` CLI installed this skill from, as `owner/repo` (updatable primary
    /// lock GitHub sources only; display-only fallback records are excluded).
    #[must_use]
    pub fn source(&self, home: &SkillHome, name: &str) -> Option<&str> {
        self.entry(home, name)
            .filter(|t| t.primary_github)
            .and_then(|t| t.github_slug.as_deref())
    }

    /// Display-only lock attribution for a skill: GitHub `owner/repo` (from either primary
    /// or `~/.agents/.skill-lock.json` fallback) or non-GitHub `.skill-lock.json` source
    /// (`local`, `node_modules`, `well-known`). Never implies update tracking.
    #[must_use]
    pub fn display_source(&self, home: &SkillHome, name: &str) -> Option<&str> {
        let entry = self.entry(home, name)?;
        entry
            .github_slug
            .as_deref()
            .or(entry.display_source.as_deref())
    }

    /// Validated `https://github.com/...` URL for a GitHub-tracked skill, if any.
    #[must_use]
    pub fn github_url(&self, home: &SkillHome, name: &str) -> Option<&str> {
        self.entry(home, name)?.github_url.as_deref()
    }

    /// For the copy at `shown`: the other copies whose `SKILL.md` differs, as words.
    #[must_use]
    pub fn conflict(&self, name: &str, shown: &str) -> Option<String> {
        let copies = self.copies.get(name)?;
        let mine = copies.iter().find(|c| c.shown == shown)?.digest.as_ref()?;
        let others: Vec<&str> = copies
            .iter()
            .filter(|c| c.digest.as_ref().is_some_and(|d| d != mine))
            .map(|c| c.shown.as_str())
            .collect();
        words(&others).map(|w| format!("Conflict with {w}"))
    }

    /// For a name found only outside the store: whether its copies differ.
    #[must_use]
    pub fn outside_conflict(&self, name: &str) -> Option<String> {
        let copies = self.copies.get(name)?;
        let mut digests: Vec<&String> = copies.iter().filter_map(|c| c.digest.as_ref()).collect();
        digests.sort();
        digests.dedup();
        if digests.len() < 2 {
            return None;
        }
        let places: Vec<&str> = copies.iter().map(|c| c.shown.as_str()).collect();
        words(&places).map(|w| format!("Conflict: different copies in {w}"))
    }
}

/// Percent-encodes `s` for one URL query value or path segment.
#[must_use]
pub fn pct(s: &str) -> String {
    s.bytes()
        .map(|b| match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                (b as char).to_string()
            }
            _ => format!("%{b:02X}"),
        })
        .collect()
}

fn words(places: &[&str]) -> Option<String> {
    match places {
        [] => None,
        [one] => Some((*one).to_owned()),
        [one, two] => Some(format!("{one} and {two}")),
        [one, rest @ ..] => Some(format!("{one} and {} more", rest.len())),
    }
}

/// The folder a catalog skill's display path names (without `/SKILL.md`).
fn folder_shown(skill: &Skill) -> &str {
    skill.path.trim_end_matches("/SKILL.md")
}

/// Fills in each row's source, conflict and reasons; keeps only rows that need attention
/// when asked; and moves rows installed from one source into a group per source.
/// Returns how many rows need attention.
pub fn decorate(snap: &Snapshot, sections: &mut [SkillSection], attention: bool) -> usize {
    let by_key: HashMap<(&str, &str), &Skill> = snap
        .catalog
        .skills
        .iter()
        .map(|s| ((s.home.key(), s.name.as_str()), s))
        .collect();
    let mut needing = 0;
    for section in sections.iter_mut() {
        for row in &mut section.rows {
            match by_key.get(&(row.home.as_str(), row.name.as_str())) {
                Some(skill) if !row.home.is_empty() => {
                    reasons_for(snap, skill, row);
                }
                _ => {
                    if row.flag == "Broken link" {
                        row.reasons.push("Broken link".to_owned());
                    }
                    if let Some(c) = snap.library.outside_conflict(&row.name) {
                        row.conflict = true;
                        row.reasons.push(c);
                    }
                }
            }
            if !row.reasons.is_empty() {
                needing += 1;
            }
        }
        if attention {
            section.rows.retain(|r| !r.reasons.is_empty());
        }
        let mut groups: BTreeMap<String, Vec<SkillRow>> = BTreeMap::new();
        let mut plain = Vec::new();
        for row in std::mem::take(&mut section.rows) {
            match row.source.clone() {
                Some(src) => groups.entry(src).or_default().push(row),
                None => plain.push(row),
            }
        }
        section.rows = plain;
        section.groups = groups
            .into_iter()
            .map(|(source, rows)| SkillGroup {
                id: format!(
                    "{}-from-{}",
                    section.id,
                    source
                        .chars()
                        .map(|c| if c.is_ascii_alphanumeric() {
                            c.to_ascii_lowercase()
                        } else {
                            '-'
                        })
                        .collect::<String>()
                ),
                source,
                rows,
            })
            .collect();
    }
    needing
}

fn reasons_for(snap: &Snapshot, skill: &Skill, row: &mut SkillRow) {
    row.source = snap
        .library
        .source(&skill.home, skill.name.as_str())
        .map(str::to_owned);
    row.github_url = snap
        .library
        .github_url(&skill.home, skill.name.as_str())
        .map(str::to_owned);
    let shown = folder_shown(skill);
    if let SkillHome::Project(_) = skill.home {
        if row.missing.contains(&HarnessKind::ClaudeCode) {
            row.reasons
                .push("Not linked for Claude yet — turn Claude on below to link it".to_owned());
        }
        let others: Vec<&str> = row
            .missing
            .iter()
            .filter(|&&k| k != HarnessKind::ClaudeCode)
            .map(|&k| crate::views::short(k))
            .collect();
        if !others.is_empty() {
            row.reasons.push(format!("Not in {}", others.join(", ")));
        }
    } else if !row.flag.is_empty() {
        row.reasons.push(row.flag.clone());
    }
    if let Some(c) = snap.library.conflict(skill.name.as_str(), shown) {
        row.conflict = true;
        row.reasons.push(c);
    }
    if let Some(d) = &skill.declared_name {
        row.reasons
            .push(format!("Its SKILL.md names it “{d}”, not {}", skill.name));
    }
    if skill.description.is_empty() {
        row.reasons
            .push("No description, so agents can't tell when to use it".to_owned());
    }
    let prefix = format!("{shown}/");
    for p in &snap.catalog.problems {
        if p.path == shown || p.path.starts_with(&prefix) {
            row.reasons.push(p.message.clone());
        }
    }
}

/// Where a bulk move can send skills: Global and each project.
#[must_use]
pub fn destinations(snap: &Snapshot) -> Vec<Choice> {
    let mut out = vec![Choice {
        value: "private".to_owned(),
        label: "Global".to_owned(),
        checked: false,
        disabled: false,
    }];
    out.extend(snap.projects.iter().map(|p| Choice {
        value: p.project.to_string(),
        label: p.project.to_string(),
        checked: false,
        disabled: false,
    }));
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn format_lock_source_rejects_url_credentials_and_keeps_clean_hosts() {
        assert_eq!(
            format_lock_source("https://skills.example.com/v1/tool", "well-known").as_deref(),
            Some("skills.example.com")
        );
        assert_eq!(
            format_lock_source("https://skills.example.com:8443/v1", "well-known").as_deref(),
            Some("skills.example.com:8443")
        );
        assert_eq!(
            format_lock_source("@acme/skills", "node_modules").as_deref(),
            Some("@acme/skills")
        );
        assert_eq!(
            format_lock_source("/opt/tools/my-local-tool/", "local").as_deref(),
            Some("my-local-tool")
        );
        // Multi-byte UTF-8 straddling byte indices 7 and 8 must never panic.
        assert_eq!(strip_http_scheme("tools/ü"), None);
        assert_eq!(strip_http_scheme("/Users/é/skill"), None);
        assert_eq!(
            strip_http_scheme("HTTPS://example.com/x"),
            Some("example.com/x")
        );
        assert_eq!(
            format_lock_source("my-dir/é/skill", "custom").as_deref(),
            Some("skill")
        );
        assert_eq!(
            format_lock_source("tools/ü", "well-known").as_deref(),
            Some("tools")
        );
        assert_eq!(
            format_lock_source("/Users/é/skill", "custom").as_deref(),
            Some("skill")
        );
        for (source, source_type) in [
            ("https://user:pass@skills.example.com/v1", "well-known"),
            ("https://token@skills.example.com/v1", "well-known"),
            ("user:pass@skills.example.com/v1", "well-known"),
            ("HTTPS://user:secret@gitlab.example.com/org/repo", "gitlab"),
            ("http://user:pass@internal.example.com/pkg", "custom"),
            ("https://user:secret/path", "well-known"),
            ("https://skills.example.com:0/v1", "well-known"),
            ("https://skills.example.com:99999/v1", "well-known"),
        ] {
            assert_eq!(
                format_lock_source(source, source_type),
                None,
                "should reject credentialed/invalid authority {source:?} ({source_type})"
            );
        }
    }

    #[test]
    fn fallback_lock_ignores_symlinked_file_and_symlinked_agents_dir() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let knowledge = tmp.path().join("knowledge");
        std::fs::create_dir_all(&home).unwrap();
        std::fs::create_dir_all(&knowledge).unwrap();
        let primary_lock = tmp.path().join("state/skills/.skill-lock.json");
        let outside_lock = tmp.path().join("outside-lock.json");
        let lock_json = r#"{
            "version": 3,
            "skills": {
                "leaked": {
                    "source": "acme/leaked-repo",
                    "sourceType": "github"
                }
            }
        }"#;
        std::fs::write(&outside_lock, lock_json).unwrap();

        let sources = Sources {
            home: home.clone(),
            knowledge,
            public_skills: None,
            projects: Vec::new(),
        };
        let catalog = Catalog::default();

        // Case 1: symlinked `~/.agents/.skill-lock.json` is ignored.
        let agents_dir = home.join(".agents");
        std::fs::create_dir_all(&agents_dir).unwrap();
        std::os::unix::fs::symlink(&outside_lock, agents_dir.join(".skill-lock.json")).unwrap();
        let idx = Index::read(&sources, &primary_lock, &catalog, &[], None);
        assert_eq!(idx.source(&SkillHome::Private, "leaked"), None);
        assert_eq!(idx.display_source(&SkillHome::Private, "leaked"), None);

        // Case 2: symlinked `~/.agents/` directory is ignored.
        let outside_agents = tmp.path().join("outside-agents");
        std::fs::create_dir_all(&outside_agents).unwrap();
        std::fs::write(outside_agents.join(".skill-lock.json"), lock_json).unwrap();
        std::fs::remove_dir_all(&agents_dir).unwrap();
        std::os::unix::fs::symlink(&outside_agents, &agents_dir).unwrap();
        let idx = Index::read(&sources, &primary_lock, &catalog, &[], None);
        assert_eq!(idx.source(&SkillHome::Private, "leaked"), None);
        assert_eq!(idx.display_source(&SkillHome::Private, "leaked"), None);
    }
}
