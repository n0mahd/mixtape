//! What each harness looks like after a pass, for the hub's Machines screen.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::Path;

use mixtape_core::distribution::{
    HarnessReport, InstalledSkill, InstructionLink, MAX_OUTSIDE_HOOKS_PER_HARNESS,
    OutsideHookSummary, OutsideKind, OutsideSkill, command_holds_secret, redact_hook_command,
    sanitize_outside_hook,
};
use mixtape_core::kernel::HarnessKind;
use mixtape_fs::Sources;
use mixtape_harness::hooks::managed_name;
use mixtape_harness::mcp::{
    CLAUDE_PLUGIN_DIR, Known, PLUGIN_FILES, is_mixtape_plugin, managed_servers_known, mcp_config,
};
use serde_json::Value;

use crate::plan::{McpNotes, hook_file, mcp_record_path};
use crate::sources::key;

const MAX_FILE: u64 = 1024 * 1024;

fn count(n: usize) -> u32 {
    u32::try_from(n).unwrap_or(u32::MAX)
}

/// Mixtape's hooks in a harness's hook config, as written there now.
fn managed_hooks(kind: HarnessKind, config: &Path) -> u32 {
    let small = fs::symlink_metadata(config).is_ok_and(|m| m.is_file() && m.len() <= MAX_FILE);
    let Some(json) = small
        .then(|| fs::read(config).ok())
        .flatten()
        .and_then(|b| String::from_utf8(b).ok())
        .and_then(|t| mixtape_harness::jsonc::to_value(&t).ok())
    else {
        return 0;
    };
    if kind == HarnessKind::Antigravity {
        return json.as_object().map_or(0, |o| {
            count(o.keys().filter(|k| k.starts_with("mixtape:")).count())
        });
    }
    let handlers = json
        .get("hooks")
        .and_then(Value::as_object)
        .into_iter()
        .flat_map(|events| events.values())
        .filter_map(Value::as_array)
        .flatten()
        // Copilot CLI lists handlers straight under the event; the others in groups.
        .flat_map(|group| match group.get("hooks").and_then(Value::as_array) {
            Some(handlers) => handlers.iter().collect::<Vec<_>>(),
            None => vec![group],
        })
        .filter_map(|h| h.get("command").and_then(Value::as_str))
        .filter(|c| managed_name(c).is_some())
        .count();
    count(handlers)
}

/// A small regular file's bytes; None for anything else.
fn small_file(path: &Path) -> Option<Vec<u8>> {
    let small = fs::symlink_metadata(path).is_ok_and(|m| m.is_file() && m.len() <= MAX_FILE);
    small.then(|| fs::read(path).ok()).flatten()
}

/// Mixtape's MCP servers in a harness's MCP file (Claude Code: in Mixtape's plugin), by name.
fn managed_mcp(kind: HarnessKind, home: &Path) -> Vec<String> {
    let Some(file) = mcp_config(kind) else {
        return Vec::new();
    };
    let path = if kind == HarnessKind::ClaudeCode {
        let dir = home.join(CLAUDE_PLUGIN_DIR);
        if !small_file(&dir.join(PLUGIN_FILES[0])).is_some_and(|b| is_mixtape_plugin(&b)) {
            return Vec::new();
        }
        dir.join(PLUGIN_FILES[1])
    } else {
        home.join(file)
    };
    let known: Known = mcp_record_path(kind)
        .and_then(|rel| small_file(&home.join(rel)))
        .and_then(|b| serde_json::from_slice(&b).ok())
        .unwrap_or_default();
    let mut names =
        small_file(&path).map_or_else(Vec::new, |b| managed_servers_known(kind, &b, &known));
    names.sort();
    names
}

/// Subagent links in `dir` that point into Mixtape's copies and resolve.
fn linked_agents(dir: &Path, sources_dir: &Path) -> u32 {
    let links = fs::read_dir(dir)
        .into_iter()
        .flatten()
        .flatten()
        .map(|e| e.path())
        .filter(|p| fs::metadata(p).is_ok())
        .filter_map(|p| fs::read_link(&p).ok().map(|t| dir.join(t)))
        .filter(|t| t.starts_with(sources_dir))
        .count();
    count(links)
}

/// One report per harness layout, counted from the files as they are now.
#[must_use]
pub fn harnesses(home: &Path, sources_dir: &Path, mcp: &McpNotes) -> Vec<HarnessReport> {
    let public = sources_dir.join(key(&mixtape_core::release::SourceId::PublicSkills));
    let sources = Sources {
        home: home.to_path_buf(),
        knowledge: sources_dir.join(key(&mixtape_core::release::SourceId::Knowledge)),
        public_skills: public.is_dir().then_some(public),
        projects: Vec::new(),
    };
    let layouts = mixtape_harness::layouts();
    let views = mixtape_fs::scan_harnesses(&sources);
    let outside_hooks = outside_hooks_by_harness(&sources, &views);
    views
        .into_iter()
        .zip(layouts)
        .map(|(view, layout)| {
            // An agent that reads two folders (OpenCode reads Claude's and Codex's) sees a
            // skill linked in both once, so each name counts once, as on the hub's own row.
            let entries = view.skill_dirs.iter().flat_map(|d| d.entries.iter());
            let (mut mixtape, mut outside, mut broken) =
                (BTreeSet::new(), BTreeSet::new(), BTreeSet::new());
            for e in entries {
                match e {
                    InstalledSkill::FromMixtape { .. } => mixtape.insert(e.name()),
                    InstalledSkill::BuiltIn { .. } => false,
                    InstalledSkill::Outside { .. } => outside.insert(e.name()),
                    InstalledSkill::Broken { .. } => broken.insert(e.name()),
                };
            }
            let (mixtape, outside, broken) = (
                count(mixtape.len()),
                count(outside.len()),
                count(broken.len()),
            );
            let instructions = match view.instructions.first().map(|i| &i.link) {
                Some(InstructionLink::Linked) => "linked",
                Some(InstructionLink::Imports) => "imports",
                Some(InstructionLink::Separate) => "separate",
                Some(InstructionLink::Missing) => "missing",
                None => "none",
            };
            let mcp_names = managed_mcp(view.kind, home);
            let hooks_outside = outside_hooks.get(&view.kind).cloned().unwrap_or_default();
            HarnessReport {
                kind: view.kind,
                present: view.present,
                skills_from_mixtape: mixtape,
                skills_outside: outside,
                broken,
                instructions: instructions.to_owned(),
                hooks_managed: layout.hook_config.map_or(0, |c| {
                    managed_hooks(view.kind, &hook_file(view.kind, &home.join(c)))
                }),
                hooks_outside,
                agents_from_mixtape: layout
                    .agent_dirs
                    .iter()
                    .map(|d| linked_agents(&home.join(d), sources_dir))
                    .sum(),
                mcp_from_mixtape: count(mcp_names.len()),
                mcp_servers: mcp_names,
                mcp_by_hand: mcp
                    .by_hand
                    .get(&view.kind)
                    .map_or_else(Vec::new, |n| n.iter().cloned().collect()),
            }
        })
        .collect()
}

/// Compact, secret-masked summaries of non-kept outside hooks discovered by
/// `mixtape_fs::outside::scan`, grouped by harness and bounded per harness.
fn outside_hooks_by_harness(
    sources: &Sources,
    views: &[mixtape_core::distribution::HarnessView],
) -> BTreeMap<HarnessKind, Vec<OutsideHookSummary>> {
    let catalog = mixtape_fs::load_catalog(sources);
    let outside = mixtape_fs::outside::scan(
        sources,
        &catalog,
        views,
        &mixtape_fs::outside::Rules::default(),
    );
    let mut by_kind: BTreeMap<HarnessKind, Vec<OutsideHookSummary>> = BTreeMap::new();
    for h in outside.hooks.into_iter().filter(|h| !h.kept) {
        let list = by_kind.entry(h.kind).or_default();
        if list.len() >= MAX_OUTSIDE_HOOKS_PER_HARNESS {
            continue;
        }
        let tool_owner = h.tool_owner().map(str::to_owned);
        let blocked = h.hard_blocked().or_else(|| {
            command_holds_secret(&h.command).then(|| {
                "Holds what looks like a secret; secrets never go in git. Move it to an environment variable first"
                    .to_owned()
            })
        });
        list.push(sanitize_outside_hook(OutsideHookSummary {
            key: h.key,
            event: h.event,
            matcher: h.matcher,
            command: redact_hook_command(&h.command),
            config: h.config,
            name: h.name,
            timeout: h.timeout,
            tool_owner,
            blocked,
        }));
    }
    by_kind
}

/// At most this many outside skills are reported (and fingerprinted) per pass.
pub const MAX_OUTSIDE: usize = 300;

/// The skills in every agent's home skill folders that aren't links into `managed` (Mixtape's
/// copies and adopted folders): own folders with their digest, links elsewhere, broken
/// links. Hidden entries are skipped; links are read, never followed to write anything.
#[must_use]
pub fn outside(home: &Path, managed: &[std::path::PathBuf]) -> Vec<OutsideSkill> {
    outside_with(home, managed, &mut crate::warm::Warm::cold())
}

/// [`outside`], taking each folder's digest from `warm` while nothing in the folder has
/// changed since it was read ([`crate::warm::Warm`]), so `mxtp daemon` reads a big
/// folder of the owner's own skills once rather than every minute.
#[must_use]
pub fn outside_with(
    home: &Path,
    managed: &[std::path::PathBuf],
    warm: &mut crate::warm::Warm,
) -> Vec<OutsideSkill> {
    let mut seen = Vec::new();
    let managed: Vec<std::path::PathBuf> = managed
        .iter()
        .filter_map(|r| fs::canonicalize(r).ok())
        .collect();
    let mut dirs: Vec<&str> = mixtape_harness::layouts()
        .iter()
        .flat_map(|l| l.skill_dirs.iter().copied())
        .collect();
    dirs.sort_unstable();
    dirs.dedup();
    let mut out = Vec::new();
    'dirs: for rel in dirs {
        let dir = home.join(rel);
        if !fs::symlink_metadata(&dir).is_ok_and(|m| m.is_dir()) {
            continue;
        }
        let Ok(entries) = fs::read_dir(&dir) else {
            continue;
        };
        let mut names: Vec<String> = entries
            .flatten()
            .filter_map(|e| e.file_name().into_string().ok())
            .filter(|n| !n.starts_with('.'))
            .take(MAX_OUTSIDE * 4)
            .collect();
        names.sort();
        for name in names {
            if out.len() >= MAX_OUTSIDE {
                break 'dirs;
            }
            let path = dir.join(&name);
            let Ok(meta) = fs::symlink_metadata(&path) else {
                continue;
            };
            if meta.is_dir()
                && rel == ".claude/skills"
                && mixtape_fs::outside::is_claude_non_skill_dir(&name, &path)
            {
                continue;
            }
            let shown = crate::display(home, &path);
            let item = if meta.file_type().is_symlink() {
                let target = fs::read_link(&path).ok().map(|t| crate::display(home, &t));
                match fs::canonicalize(&path) {
                    Err(_) => OutsideSkill {
                        name,
                        path: shown,
                        kind: OutsideKind::Broken,
                        target,
                        digest: None,
                    },
                    Ok(resolved) if managed.iter().any(|r| resolved.starts_with(r)) => continue,
                    Ok(resolved) => {
                        seen.push(resolved.clone());
                        OutsideSkill {
                            name,
                            path: shown,
                            kind: OutsideKind::Link,
                            target,
                            digest: warm.outside_digest(&resolved, || {
                                mixtape_fs::library::read_tree(&resolved)
                                    .ok()
                                    .and_then(|t| t.exact_digest())
                            }),
                        }
                    }
                }
            } else if meta.is_dir() {
                seen.push(path.clone());
                OutsideSkill {
                    name,
                    path: shown,
                    kind: OutsideKind::Folder,
                    target: None,
                    digest: warm
                        .outside_digest(&path, || crate::tree::exact(&path).map(|(_, d)| d)),
                }
            } else {
                continue;
            };
            out.push(item);
        }
    }
    warm.keep_outside(&seen);
    out
}

/// Whether the Mixtape T3 Code overlay is enabled on this machine, checked cheaply with
/// read-only file lookups (no subprocesses, no sockets, zero side effects): `[t3] overlay`
/// in `client.toml`, a Mixtape loopback `customFrontend` in `~/.t3/userdata/desktop-settings.json`,
/// or the installed overlay user service file.
#[must_use]
pub fn t3_overlay_enabled(home: &Path, t3: &crate::config::T3Config) -> bool {
    if t3.overlay {
        return true;
    }
    let expected_url = format!("http://127.0.0.1:{}", t3.overlay_port);
    let desktop_configured = small_file(&home.join(".t3/userdata/desktop-settings.json"))
        .and_then(|b| serde_json::from_slice::<Value>(&b).ok())
        .and_then(|v| {
            v.get("customFrontend")?
                .get("server")?
                .as_str()
                .map(|s| s.trim_end_matches('/') == expected_url)
        })
        .unwrap_or(false);
    if desktop_configured {
        return true;
    }
    #[cfg(target_os = "macos")]
    let unit = home.join("Library/LaunchAgents/dev.mxtp.t3-overlay.plist");
    #[cfg(not(target_os = "macos"))]
    let unit = home.join(".config/systemd/user/mxtp-t3-overlay.service");
    fs::symlink_metadata(&unit).is_ok_and(|m| m.is_file())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::T3Config;

    #[test]
    fn t3_overlay_enabled_checks_config_desktop_settings_and_service_unit() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let off = T3Config::default();
        assert!(!t3_overlay_enabled(home, &off));

        // 1. Enabled in client.toml ([t3] overlay = true).
        let on = T3Config {
            overlay: true,
            ..T3Config::default()
        };
        assert!(t3_overlay_enabled(home, &on));

        // 2. Configured in ~/.t3/userdata/desktop-settings.json pointing at Mixtape's port.
        let userdata = home.join(".t3/userdata");
        fs::create_dir_all(&userdata).unwrap();
        let settings = userdata.join("desktop-settings.json");
        fs::write(
            &settings,
            r#"{"customFrontend":{"server":"https://other.example"}}"#,
        )
        .unwrap();
        assert!(
            !t3_overlay_enabled(home, &off),
            "unrelated customFrontend does not count as Mixtape overlay"
        );
        fs::write(
            &settings,
            format!(
                r#"{{"customFrontend":{{"server":"http://127.0.0.1:{}/"}}}}"#,
                off.overlay_port
            ),
        )
        .unwrap();
        assert!(t3_overlay_enabled(home, &off));
        fs::remove_file(&settings).unwrap();
        assert!(!t3_overlay_enabled(home, &off));

        // 3. Installed user service file.
        #[cfg(target_os = "macos")]
        let unit = home.join("Library/LaunchAgents/dev.mxtp.t3-overlay.plist");
        #[cfg(not(target_os = "macos"))]
        let unit = home.join(".config/systemd/user/mxtp-t3-overlay.service");
        fs::create_dir_all(unit.parent().unwrap()).unwrap();
        fs::write(&unit, "[Unit]\n").unwrap();
        assert!(t3_overlay_enabled(home, &off));
    }

    #[test]
    fn outside_and_harnesses_skip_claude_non_skill_dirs() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let sources_dir = home.join(".local/share/mixtape/sources");
        fs::create_dir_all(sources_dir.join("knowledge")).unwrap();
        fs::create_dir_all(home.join(".claude/skills/mixtape-mcp/.claude-plugin")).unwrap();
        fs::write(
            home.join(".claude/skills/mixtape-mcp/.claude-plugin/plugin.json"),
            r#"{"name":"mixtape-mcp"}"#,
        )
        .unwrap();
        fs::create_dir_all(home.join(".claude/skills/synced")).unwrap();
        fs::write(home.join(".claude/skills/synced/.bucket-test"), "").unwrap();
        fs::create_dir_all(home.join(".claude/skills/real-skill")).unwrap();
        fs::write(
            home.join(".claude/skills/real-skill/SKILL.md"),
            "---\ndescription: real\n---\n",
        )
        .unwrap();

        let out = outside(&home, &[]);
        let names: Vec<&str> = out.iter().map(|s| s.name.as_str()).collect();
        assert_eq!(names, ["real-skill"]);

        let reports = harnesses(&home, &sources_dir, &McpNotes::default());
        let claude = reports
            .iter()
            .find(|r| r.kind == HarnessKind::ClaudeCode)
            .unwrap();
        assert_eq!(claude.skills_outside, 1);
    }

    #[test]
    fn harnesses_reports_timeout_and_advisory_tool_owner_separately_from_hard_blocks() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let sources_dir = home.join(".local/share/mixtape/sources");
        fs::create_dir_all(sources_dir.join("knowledge")).unwrap();
        fs::create_dir_all(home.join(".claude")).unwrap();
        let owner_bin = home.join(".local/bin/agent-signal-guard");
        let tool_script = home.join(".local/share/omarchy/hook.sh");
        fs::write(
            home.join(".claude/settings.json"),
            serde_json::json!({
                "hooks": {
                    "PreToolUse": [
                        {
                            "matcher": "Bash",
                            "hooks": [
                                {
                                    "type": "command",
                                    "command": owner_bin.display().to_string(),
                                    "timeout": 15
                                },
                                {
                                    "type": "command",
                                    "command": tool_script.display().to_string(),
                                    "timeout": 20
                                }
                            ]
                        }
                    ]
                }
            })
            .to_string(),
        )
        .unwrap();

        let reports = harnesses(&home, &sources_dir, &McpNotes::default());
        let claude = reports
            .iter()
            .find(|r| r.kind == HarnessKind::ClaudeCode)
            .unwrap();
        assert_eq!(claude.hooks_outside.len(), 2);
        let guard = claude
            .hooks_outside
            .iter()
            .find(|h| h.command.contains("agent-signal-guard"))
            .unwrap();
        assert_eq!(guard.timeout, Some(15));
        assert_eq!(guard.tool_owner, None);
        assert_eq!(guard.blocked, None);

        let tool = claude
            .hooks_outside
            .iter()
            .find(|h| h.command.contains("omarchy/hook.sh"))
            .unwrap();
        assert_eq!(tool.timeout, Some(20));
        assert_eq!(tool.tool_owner.as_deref(), Some("omarchy"));
        assert_eq!(tool.blocked, None);
    }
}
