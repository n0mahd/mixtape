use std::fs;
use std::path::{Path, PathBuf};

use mixtape_core::catalog::SkillHome;
use mixtape_core::distribution::{
    FoundHook, HarnessView, InstalledSkill, InstructionLink, InstructionView, ProjectHarness,
    ProjectView, SkillDir,
};
use mixtape_core::kernel::{HarnessKind, Slug};
use serde_json::Value;

use crate::paths::Sources;
use crate::safe_path::{check_no_symlinks_along, read_bounded_regular};

const MAX_CONFIG_BYTES: u64 = 1024 * 1024;

/// Looks at what every harness of this login currently sees. Reads link targets and the
/// harnesses' own config files; never follows a link to read what's behind it.
#[must_use]
pub fn scan_harnesses(sources: &Sources) -> Vec<HarnessView> {
    let homes = SkillHomes::new(sources);
    mixtape_harness::layouts()
        .iter()
        .map(|layout| {
            let home = &sources.home;
            HarnessView {
                kind: layout.kind,
                present: home.join(layout.marker).exists(),
                skill_dirs: layout
                    .skill_dirs
                    .iter()
                    .map(|d| scan_skill_dir(sources, &homes, d))
                    .collect(),
                instructions: layout
                    .instruction_files
                    .iter()
                    .map(|f| scan_instruction(sources, &home.join(f)))
                    .collect(),
                hook_config: layout.hook_config.map(|c| sources.display(&home.join(c))),
                hooks: layout
                    .hook_config
                    .map_or_else(Vec::new, |c| read_hooks(home, layout.kind, &home.join(c))),
            }
        })
        .collect()
}

/// The canonical skill folders of the store, to recognise links into them.
struct SkillHomes(Vec<(PathBuf, SkillHome)>);

impl SkillHomes {
    fn new(sources: &Sources) -> Self {
        let mut homes = Vec::new();
        let mut add = |path: PathBuf, home: SkillHome| {
            if let Ok(canonical) = fs::canonicalize(path) {
                homes.push((canonical, home));
            }
        };
        add(sources.knowledge.join("skills"), SkillHome::Private);
        if let Some(public) = &sources.public_skills {
            add(public.clone(), SkillHome::Public);
        }
        // On the hub machine itself, mxtp links agent folders into its own checked-out
        // copies under ~/.local/share/mixtape/sources/, not the hub's working repo.
        let mxtp_sources = sources.home.join(".local/share/mixtape/sources");
        add(mxtp_sources.join("knowledge/skills"), SkillHome::Private);
        add(mxtp_sources.join("public-skills"), SkillHome::Public);
        for p in &sources.projects {
            add(
                p.root.join(".agents/skills"),
                SkillHome::Project(p.name.clone()),
            );
        }
        Self(homes)
    }

    /// Which store home a resolved skill folder belongs to, if any.
    fn classify(&self, resolved: &Path) -> Option<(SkillHome, Slug)> {
        let parent = resolved.parent()?;
        let name = Slug::new(resolved.file_name()?.to_str()?).ok()?;
        self.0
            .iter()
            .find(|(root, _)| root == parent)
            .map(|(_, home)| (home.clone(), name))
    }
}

/// Where mxtp keeps the skills it carries itself (`mixtape-client`'s `builtin`), as
/// links resolve to it.
fn builtin_skills(home: &Path) -> std::path::PathBuf {
    let dir = home.join(".local/share/mixtape/builtin-skills");
    fs::canonicalize(&dir).unwrap_or(dir)
}

fn scan_skill_dir(sources: &Sources, homes: &SkillHomes, d: &str) -> SkillDir {
    let dir = sources.home.join(d);
    let mut entries = Vec::new();
    let read = fs::read_dir(&dir);
    let exists = read.is_ok();
    let builtin = builtin_skills(&sources.home);
    for entry in read.into_iter().flatten().flatten() {
        let Ok(name) = entry.file_name().into_string() else {
            continue;
        };
        if name.starts_with('.') {
            continue;
        }
        let path = entry.path();
        let Ok(meta) = fs::symlink_metadata(&path) else {
            continue;
        };
        let item = if meta.file_type().is_symlink() {
            let target =
                fs::read_link(&path).map_or_else(|_| "?".to_owned(), |t| sources.display(&t));
            match fs::canonicalize(&path) {
                Err(_) => InstalledSkill::Broken { name, target },
                // mxtp's built-in skills aren't owner skills, but recording them as BuiltIn
                // lets the Skills page show real live agent visibility without counting them
                // as owner or outside skills on Machines.
                Ok(resolved) if resolved.starts_with(&builtin) => {
                    let Ok(slug) = Slug::new(name) else {
                        continue;
                    };
                    InstalledSkill::BuiltIn { name: slug }
                }
                Ok(resolved) => match homes.classify(&resolved) {
                    Some((home, slug)) => InstalledSkill::FromMixtape { home, name: slug },
                    None => InstalledSkill::Outside {
                        name,
                        detail: format!("link to {target}"),
                    },
                },
            }
        } else if meta.is_dir()
            && d == ".claude/skills"
            && crate::outside::is_claude_non_skill_dir(&name, &path)
        {
            // Non-skill folders in `~/.claude/skills` (Mixtape's MCP plugin and Claude Code's
            // internal cloud-sync bucket) aren't skills.
            continue;
        } else if meta.is_dir() {
            InstalledSkill::Outside {
                name,
                detail: "its own folder".to_owned(),
            }
        } else {
            continue;
        };
        entries.push(item);
    }
    entries.sort_by(|a, b| a.name().cmp(b.name()));
    SkillDir {
        path: sources.display(&dir),
        exists,
        entries,
    }
}

fn scan_instruction(sources: &Sources, file: &Path) -> InstructionView {
    let stores: Vec<PathBuf> = [
        sources.knowledge.join("AGENTS.md"),
        sources
            .home
            .join(".local/share/mixtape/sources/knowledge/AGENTS.md"),
    ]
    .into_iter()
    .filter_map(|p| fs::canonicalize(p).ok())
    .collect();
    let link = match fs::symlink_metadata(file) {
        Err(_) => InstructionLink::Missing,
        Ok(meta) if meta.file_type().is_symlink() => {
            if fs::canonicalize(file).is_ok_and(|c| stores.contains(&c)) {
                InstructionLink::Linked
            } else {
                InstructionLink::Separate
            }
        }
        // A pipe or device here would block the read forever.
        Ok(meta) if !meta.is_file() || meta.len() > MAX_CONFIG_BYTES => InstructionLink::Separate,
        Ok(_) => {
            let text = fs::read_to_string(file).unwrap_or_default();
            if imports(sources, &text, &stores) {
                InstructionLink::Imports
            } else {
                InstructionLink::Separate
            }
        }
    };
    InstructionView {
        path: sources.display(file),
        link,
    }
}

/// Whether a file has an `@path` import line that resolves to the store's instructions.
fn imports(sources: &Sources, text: &str, stores: &[PathBuf]) -> bool {
    if stores.is_empty() {
        return false;
    }
    text.lines()
        .filter_map(|l| l.trim().strip_prefix('@'))
        .any(|target| {
            let path = target
                .strip_prefix("~/")
                .map_or_else(|| PathBuf::from(target), |rest| sources.home.join(rest));
            fs::canonicalize(path).is_ok_and(|c| stores.contains(&c))
        })
}

/// Reads hooks from a harness's config file or folder.
///
/// - Claude Code, Codex, Muse, Gemini CLI, Grok Build, Copilot CLI:
///   `{"hooks": {Event: [{matcher, hooks: [..]}]}}` (or direct handlers under `Event` for
///   Copilot); comments allowed (Gemini CLI's `settings.json`). Folders (`~/.grok/hooks`,
///   `~/.copilot/hooks`) read every `*.json` file in name order.
/// - Antigravity (`~/.gemini/config/hooks.json`): top-level event arrays
///   (`{"pre_run_command": [...]}`, `{"PreToolUse": [...]}`) and/or top-level named hook
///   objects (`{"lint-checker": {"PostToolUse": [...]}}`); Mixtape's own `mixtape:*` entries
///   are skipped.
fn read_hooks(home: &Path, kind: HarnessKind, config: &Path) -> Vec<FoundHook> {
    if matches!(check_no_symlinks_along(home, config, true), Ok(true)) {
        let mut files: Vec<PathBuf> = fs::read_dir(config)
            .into_iter()
            .flatten()
            .flatten()
            .map(|e| e.path())
            .filter(|p| p.extension().is_some_and(|x| x == "json"))
            .collect();
        files.sort();
        return files
            .iter()
            .flat_map(|f| read_hook_file_bounded(home, kind, f))
            .collect();
    }
    read_hook_file_bounded(home, kind, config)
}

/// Read-only hook file scan bounded inside `anchor`: refuses any symlink along
/// `anchor..=config`, refuses path traversal outside `anchor`, enforces `MAX_CONFIG_BYTES`,
/// and returns an empty list on any violation or missing file.
pub(crate) fn read_hook_file_bounded(
    anchor: &Path,
    kind: HarnessKind,
    config: &Path,
) -> Vec<FoundHook> {
    if !matches!(check_no_symlinks_along(anchor, config, false), Ok(true)) {
        return Vec::new();
    }
    let Ok(bytes) = read_bounded_regular(config, MAX_CONFIG_BYTES) else {
        return Vec::new();
    };
    let Ok(text) = String::from_utf8(bytes) else {
        return Vec::new();
    };
    parse_hooks_json(kind, &text)
}

fn parse_hooks_json(kind: HarnessKind, text: &str) -> Vec<FoundHook> {
    let Ok(json) = mixtape_harness::jsonc::to_value(text) else {
        return Vec::new();
    };
    let mut found = Vec::new();
    if kind == HarnessKind::Antigravity {
        let Some(root) = json.as_object() else {
            return found;
        };
        for (top_key, top_val) in root {
            if top_key.starts_with(mixtape_harness::hooks::ANTIGRAVITY_PREFIX) {
                continue;
            }
            if let Some(groups) = top_val.as_array() {
                collect_event_hooks(kind, top_key, groups, &mut found);
            } else if let Some(spec) = top_val.as_object() {
                for (event, val) in spec {
                    if let Some(groups) = val.as_array() {
                        collect_event_hooks(kind, event, groups, &mut found);
                    }
                }
            }
        }
        return found;
    }
    let Some(events) = json.get("hooks").and_then(Value::as_object) else {
        return found;
    };
    for (event, groups) in events {
        if let Some(list) = groups.as_array() {
            collect_event_hooks(kind, event, list, &mut found);
        }
    }
    found
}

fn collect_event_hooks(
    kind: HarnessKind,
    event: &str,
    groups: &[Value],
    found: &mut Vec<FoundHook>,
) {
    let matcher_of = |v: &Value| {
        v.get("matcher")
            .and_then(Value::as_str)
            .filter(|m| !m.is_empty())
            .map(str::to_owned)
    };
    let command_of = |h: &Value| {
        if h.get("type").is_some_and(|t| t.as_str() != Some("command")) {
            return None;
        }
        ["command", "bash"]
            .iter()
            .find_map(|k| h.get(*k).and_then(Value::as_str))
            .map(str::to_owned)
    };
    for group in groups {
        let matcher = matcher_of(group);
        let handlers: Vec<&Value> = match group.get("hooks").and_then(Value::as_array) {
            Some(list) => list.iter().collect(),
            None => vec![group],
        };
        for hook in handlers {
            let Some(command) = command_of(hook) else {
                continue;
            };
            let raw_timeout = hook
                .get("timeout")
                .or_else(|| hook.get("timeoutSec"))
                .and_then(Value::as_u64);
            // Gemini CLI stores hook timeouts in milliseconds; normalize to seconds and drop
            // zero or out-of-range (> u32::MAX) values so display, hook.toml manifests,
            // `already_in_mixtape`, and `replaces` matching all agree.
            let timeout = raw_timeout
                .map(|raw| match kind {
                    HarnessKind::Gemini => raw.div_ceil(1000),
                    _ => raw,
                })
                .and_then(mixtape_harness::hooks::normalize_timeout_secs)
                .map(u64::from);
            found.push(FoundHook {
                event: event.to_owned(),
                matcher: matcher.clone().or_else(|| matcher_of(hook)),
                command,
                timeout,
            });
        }
    }
}

/// For each project, what each harness loads from inside the repo: skill names from its
/// project skill folders and the instruction file it reads.
#[must_use]
pub fn scan_projects(sources: &Sources) -> Vec<ProjectView> {
    sources
        .projects
        .iter()
        .map(|project| ProjectView {
            project: project.name.clone(),
            harnesses: mixtape_harness::layouts()
                .iter()
                .filter(|l| !l.project_skill_dirs.is_empty())
                .map(|layout| {
                    let mut skills: Vec<String> = layout
                        .project_skill_dirs
                        .iter()
                        .flat_map(|d| skill_names(&project.root.join(d)))
                        .collect();
                    skills.sort();
                    skills.dedup();
                    ProjectHarness {
                        kind: layout.kind,
                        skills,
                        instructions: layout
                            .project_instructions
                            .iter()
                            .find(|f| project.root.join(f).is_file())
                            .map(|f| (*f).to_owned()),
                    }
                })
                .collect(),
        })
        .collect()
}

/// Names of skill folders (or links to them) in a folder; nothing is read inside them.
fn skill_names(dir: &Path) -> Vec<String> {
    fs::read_dir(dir)
        .into_iter()
        .flatten()
        .flatten()
        .filter_map(|e| e.file_name().into_string().ok())
        .filter(|n| !n.starts_with('.'))
        .filter(|n| dir.join(n).join("SKILL.md").exists())
        .collect()
}
