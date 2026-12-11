//! Hooks page view models and machine-limit / script-masking helpers.

use std::collections::BTreeSet;

use mixtape_core::distribution::redact_hook_command;
use mixtape_core::kernel::Scope;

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
    pub icon: &'static str,
    pub harness: &'static str,
    pub event: String,
    /// Always secret-masked.
    pub command: String,
    pub config: String,
    pub name: String,
    /// Why it cannot be brought in automatically; empty when importable.
    pub flag: String,
    pub importable: bool,
}

/// Collects secret-masked outside hooks reported by paired machines other than `hub`,
/// deduplicated per machine and sorted for display on `/hooks#outside`.
#[must_use]
pub fn remote_outside_hooks(
    hub: &str,
    clients: &[crate::clients::Client],
) -> Vec<RemoteOutsideHookRow> {
    let mut rows = Vec::new();
    let mut seen: BTreeSet<(String, &'static str, String)> = BTreeSet::new();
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
            let icon = crate::assets::agent_mark(harness.kind);
            for hook in &harness.hooks_outside {
                let command = redact_hook_command(&hook.command);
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
                let event = format!(
                    "{} · {}",
                    hook.event,
                    hook.matcher.as_deref().unwrap_or("every tool")
                );
                let flag = hook.blocked.clone().unwrap_or_default();
                let importable = flag.is_empty();
                rows.push(RemoteOutsideHookRow {
                    machine: client.machine.clone(),
                    icon,
                    harness: harness_name,
                    event,
                    command,
                    config: hook.config.clone(),
                    name: hook.name.clone(),
                    flag,
                    importable,
                });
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
