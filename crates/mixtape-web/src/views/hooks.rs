//! Hooks page view models and machine-limit / script-masking helpers.

use std::collections::BTreeSet;

use mixtape_core::catalog::Catalog;
use mixtape_core::distribution::{OutsideHookSummary, command_holds_secret, redact_hook_command};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};

use super::risk::Risk;
use super::{Snapshot, join_names, mask_secrets, short};

#[derive(Debug)]
pub struct MixtapeHookRow {
    pub name: String,
    pub scope_key: String,
    pub scope_label: String,
    pub description: String,
    pub event: &'static str,
    pub matcher: String,
    pub run: String,
    pub timeout: String,
    pub harnesses: String,
    pub path: String,
    pub ok: bool,
    /// Whether this hook is active on machines (`enabled = true` in `hook.toml`).
    pub enabled: bool,
    /// "box only", when limited to machines.
    pub machines: String,
    /// Why that limit holds no machine it can run on, when it holds none.
    pub machines_problem: String,
    /// A script outside its folder that its `run.sh` calls, which other machines may lack.
    pub calls_outside: String,
    /// Other local paths its command names ("Also names").
    pub also: String,
    /// Bounded, secret-masked read-only preview of the hook's carried script.
    pub script_preview: String,
    /// What the content scanner found in `hook.toml` and the script.
    pub risk: Risk,
}

#[derive(Debug)]
pub struct FoundHookRow {
    pub icon: &'static str,
    pub harness: &'static str,
    pub event: String,
    pub matcher: String,
    pub command: String,
    pub timeout: String,
    pub config: String,
}

/// One outside hook reported by another paired machine, shown under Outside Mixtape on `/hooks`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RemoteOutsideHookRow {
    pub machine: String,
    pub key: String,
    pub harness_id: &'static str,
    pub icon: &'static str,
    pub harness: &'static str,
    pub event: String,
    pub raw_event: String,
    /// Always secret-masked.
    pub command: String,
    pub config: String,
    pub timeout: String,
    /// Valid, free slug pre-filled in the inline Name input.
    pub name: String,
    /// Calm provenance pill (e.g. `"Added by omarchy"` or `"Added by a tool"`), empty for owner hooks.
    pub tool_owner: String,
    /// Hard reason it cannot be brought in directly; empty when no hard block.
    pub flag: String,
    /// True when the command was truncated (`…`) or redacted (`[redacted]`), disabling direct Hub import.
    pub shortened_or_redacted: bool,
    pub importable: bool,
    /// Post-import manual cleanup note when `mxtp` won't auto-remove the original via `replaces`.
    pub cleanup_notice: String,
    /// True when a matching pending `Kind::Hook` proposal from this machine is waiting above.
    pub has_pending_proposal: bool,
}

fn remote_hook_already_in_mixtape(
    catalog: &Catalog,
    machine: &str,
    kind: HarnessKind,
    hook: &OutsideHookSummary,
    command: &str,
) -> bool {
    if mixtape_fs::outside::project_of_config(&hook.config).is_some()
        || mixtape_fs::outside::cleanup_notice_for(kind, &hook.config).is_some()
    {
        return false;
    }
    let event = mixtape_fs::outside::mixtape_event(&hook.event);
    let takes_matcher = event.is_some_and(mixtape_core::catalog::HookEvent::takes_matcher);
    let matcher = if takes_matcher {
        hook.matcher.as_deref().filter(|m| !m.is_empty())
    } else {
        None
    };
    let found_timeout = hook
        .timeout
        .and_then(mixtape_harness::hooks::normalize_timeout_secs);
    catalog.hooks.iter().any(|h| {
        let manifest_matcher = if takes_matcher {
            h.manifest.matcher.as_deref().filter(|m| !m.is_empty())
        } else {
            None
        };
        let matcher_ok = manifest_matcher == matcher
            || (kind == HarnessKind::Gemini
                && manifest_matcher
                    .map(mixtape_harness::hooks::gemini_matcher)
                    .as_deref()
                    == matcher);
        h.scope == Scope::Global
            && h.manifest.replaces.as_deref() == Some(command)
            && Some(h.manifest.event) == event
            && matcher_ok
            && h.manifest.timeout == found_timeout
            && h.manifest
                .harnesses
                .as_ref()
                .is_none_or(|hs| hs.contains(&kind))
            && h.manifest
                .machines
                .as_ref()
                .is_none_or(|ms| ms.iter().any(|m| m.trim().eq_ignore_ascii_case(machine)))
    })
}

fn remote_hook_hard_block(
    kind: HarnessKind,
    hook: &OutsideHookSummary,
    command: &str,
) -> Option<String> {
    if let Some(reason) = hook.effective_hard_blocked() {
        return Some(reason.to_owned());
    }
    if let Some(project) = mixtape_fs::outside::project_of_config(&hook.config) {
        return Some(format!(
            "Belongs to project {project}; project hooks stay in their repo"
        ));
    }
    let Some(event) = mixtape_fs::outside::mixtape_event(&hook.event) else {
        return Some(format!("Mixtape has no {} event", hook.event));
    };
    if command_holds_secret(command)
        || mixtape_core::catalog::secret::secret_line(command).is_some()
    {
        return Some(
            "Holds what looks like a secret; secrets never go in git. Move it to an environment variable first"
                .to_owned(),
        );
    }
    match kind {
        HarnessKind::ClaudeCode
        | HarnessKind::Codex
        | HarnessKind::Gemini
        | HarnessKind::Grok
        | HarnessKind::Copilot => None,
        HarnessKind::Antigravity => {
            if mixtape_harness::hooks::antigravity_event(event).is_some() {
                None
            } else {
                Some(format!(
                    "Mixtape doesn't write {} hooks for Antigravity yet",
                    hook.event
                ))
            }
        }
        other => Some(format!(
            "Mixtape doesn't write {}'s hooks yet",
            other.display_name()
        )),
    }
}

fn build_remote_outside_row(
    machine: &str,
    kind: HarnessKind,
    hook: &OutsideHookSummary,
    command: String,
    taken: &mut BTreeSet<String>,
) -> RemoteOutsideHookRow {
    let event = format!(
        "{} · {}",
        hook.event,
        hook.matcher.as_deref().unwrap_or("every tool")
    );
    let tool_owner = hook
        .effective_tool_owner()
        .map_or_default(|t| format!("Added by {t}"));
    let shortened_or_redacted =
        command.ends_with('…') || command.contains(mixtape_core::catalog::secret::HIDDEN);
    let hard_flag = remote_hook_hard_block(kind, hook, &command);
    let importable = hard_flag.is_none() && !shortened_or_redacted && !command.trim().is_empty();
    let base_slug = if Slug::new(hook.name.as_str()).is_ok() {
        hook.name.clone()
    } else {
        mixtape_fs::outside::suggest_hook_name(kind, &hook.event, &command)
    };
    let mut name = base_slug.clone();
    let mut suffix = 2usize;
    while taken.contains(&name) {
        name = format!("{base_slug}-{suffix}");
        suffix += 1;
    }
    taken.insert(name.clone());
    let timeout = hook
        .timeout
        .and_then(mixtape_harness::hooks::normalize_timeout_secs)
        .map_or_else(String::new, |t| format!("{t}s"));
    let cleanup_notice =
        mixtape_fs::outside::cleanup_notice_for(kind, &hook.config).unwrap_or_default();
    RemoteOutsideHookRow {
        machine: machine.to_owned(),
        key: hook.key.clone(),
        harness_id: kind.id(),
        icon: crate::assets::agent_mark(kind),
        harness: short(kind),
        event,
        raw_event: hook.event.clone(),
        command,
        config: hook.config.clone(),
        timeout,
        name,
        tool_owner,
        flag: hard_flag.unwrap_or_default(),
        shortened_or_redacted,
        importable,
        cleanup_notice,
        has_pending_proposal: false,
    }
}

/// Collects secret-masked outside hooks reported by paired machines other than `hub`,
/// excluding hooks already left outside (`[keep]`) or replaced in `catalog`, deduplicated
/// per machine and sorted for display on `/hooks#outside`.
#[must_use]
pub fn remote_outside_hooks(
    hub: &str,
    clients: &[crate::clients::Client],
    catalog: &Catalog,
) -> Vec<RemoteOutsideHookRow> {
    let mut rows = Vec::new();
    let mut seen: BTreeSet<(String, &'static str, String)> = BTreeSet::new();
    let mut taken: BTreeSet<String> = catalog
        .hooks
        .iter()
        .filter(|h| h.scope == Scope::Global)
        .map(|h| h.name.to_string())
        .collect();
    for client in clients {
        if client.machine.eq_ignore_ascii_case(hub) {
            continue;
        }
        let Some(report) = client.report.as_ref() else {
            continue;
        };
        let machine_key = client.machine.to_ascii_lowercase();
        for harness in &report.harnesses {
            let harness_name = short(harness.kind);
            for hook in &harness.hooks_outside {
                if !hook.key.is_empty() && catalog.placements.keep.items.contains(&hook.key) {
                    continue;
                }
                let command = redact_hook_command(&hook.command);
                if remote_hook_already_in_mixtape(
                    catalog,
                    &client.machine,
                    harness.kind,
                    hook,
                    &command,
                ) {
                    continue;
                }
                let dedup_id = if hook.key.is_empty() {
                    format!(
                        "{}|{}|{}",
                        hook.event,
                        hook.matcher.as_deref().unwrap_or(""),
                        command
                    )
                } else {
                    hook.key.clone()
                };
                if !seen.insert((machine_key.clone(), harness_name, dedup_id)) {
                    continue;
                }
                rows.push(build_remote_outside_row(
                    &client.machine,
                    harness.kind,
                    hook,
                    command,
                    &mut taken,
                ));
            }
        }
    }
    rows.sort_by(|a, b| {
        (
            a.machine.to_ascii_lowercase(),
            a.harness,
            &a.event,
            &a.command,
        )
            .cmp(&(
                b.machine.to_ascii_lowercase(),
                b.harness,
                &b.event,
                &b.command,
            ))
    });
    rows
}

#[derive(Debug)]
pub struct Hooks {
    pub mixtape: Vec<MixtapeHookRow>,
    pub found: Vec<FoundHookRow>,
    /// Hook `<scope>/<name>` whose drawer should open on page load (after dismiss/restore).
    pub open: String,
}

impl Hooks {
    #[must_use]
    pub fn is_open(&self, scope_key: &str, name: &str) -> bool {
        self.open == format!("{scope_key}/{name}")
    }
}

#[must_use]
pub fn hooks(snap: &Snapshot, paired: &[String]) -> Hooks {
    let mixtape = snap
        .catalog
        .hooks
        .iter()
        .map(|h| {
            let scope_key = match &h.scope {
                Scope::Global => "global".to_owned(),
                Scope::Project(p) => p.to_string(),
            };
            let ack_back = format!(
                "/hooks?open={scope_key}/{}#hook-{scope_key}-{}",
                h.name, h.name
            );
            let risk = Risk::for_item(
                &h.flags,
                crate::flag_acks::hook_key(&h.scope, &h.name),
                ack_back,
                &snap.dismissed_flags,
            );
            MixtapeHookRow {
                name: h.name.to_string(),
                scope_key,
                scope_label: match &h.scope {
                    Scope::Global => "Global".to_owned(),
                    Scope::Project(p) => p.to_string(),
                },
                description: h.manifest.description.clone(),
                event: h.manifest.event.label(),
                matcher: h
                    .manifest
                    .matcher
                    .clone()
                    .unwrap_or_else(|| "every tool".to_owned()),
                run: h.manifest.run.clone(),
                timeout: h
                    .manifest
                    .timeout
                    .map_or_else(|| "default".to_owned(), |t| format!("{t}s")),
                harnesses: h.manifest.harnesses.as_ref().map_or_else(
                    || "every agent with this event".to_owned(),
                    |hs| join_names(hs),
                ),
                path: h.path.clone(),
                ok: h.script_present,
                enabled: h.manifest.enabled,
                machines: h
                    .manifest
                    .machines
                    .as_ref()
                    .map_or_else(String::new, |m| format!("{} only", m.join(", "))),
                machines_problem: h
                    .manifest
                    .machines
                    .as_ref()
                    .and_then(|m| machines_problem(m, paired))
                    .unwrap_or_default(),
                calls_outside: h.command().map_or_default(|c| {
                    c.scripts_outside()
                        .map(|s| s.path.shown())
                        .collect::<Vec<_>>()
                        .join(", ")
                }),
                also: h.command().map_or_default(|c| c.also.join(", ")),
                script_preview: h
                    .script_preview
                    .as_deref()
                    .map_or_default(mask_script_lines),
                risk,
            }
        })
        .collect();
    let found = snap
        .harnesses
        .iter()
        .flat_map(|h| {
            h.hooks.iter().map(move |f| FoundHookRow {
                icon: crate::assets::agent_mark(h.kind),
                harness: short(h.kind),
                event: f.event.clone(),
                matcher: f.matcher.clone().unwrap_or_else(|| "every tool".to_owned()),
                command: mask_secrets(&f.command),
                timeout: f.timeout.map_or_else(String::new, |t| format!("{t}s")),
                config: h.hook_config.clone().unwrap_or_default(),
            })
        })
        .collect();
    Hooks {
        mixtape,
        found,
        open: String::new(),
    }
}

/// Why a hook's `machines` limit holds no machine it can run on: an empty list, or names
/// no paired machine has. None when one of them is paired.
pub(super) fn machines_problem(machines: &[String], paired: &[String]) -> Option<String> {
    if machines.is_empty() {
        return Some("runs on no machine: its machines list is empty".to_owned());
    }
    let known = machines.iter().any(|m| {
        paired
            .iter()
            .any(|p| p.trim().eq_ignore_ascii_case(m.trim()))
    });
    (!known).then(|| {
        format!(
            "runs only on {}, but no machine is paired as {}",
            machines.join(", "),
            machines.join(" or ")
        )
    })
}

fn mask_script_lines(script: &str) -> String {
    script
        .lines()
        .map(mask_secrets)
        .collect::<Vec<_>>()
        .join("\n")
}
