//! Antigravity's `hooks.json`: top-level named hooks (`{"<name>": {Event: [...]}}`) or
//! top-level event arrays (`{"pre_run_command": [...]}`, `{"PreToolUse": [...]}`).
//! Mixtape's hooks are the top-level keys `mixtape:<name>`.

use mixtape_core::catalog::HookEvent;
use serde_json::{Map, Value};

use super::{ManagedHook, handler, matcher_group, normalize_timeout_secs, shell_quote};
use crate::change::{Change, FormatError};
use crate::json::{finish, parse_object};

/// The prefix of every hook name Mixtape writes.
pub const PREFIX: &str = "mixtape:";

/// Antigravity's name for a Mixtape event. It has no event for a submitted prompt
/// (`PreInvocation` fires before every model call), so `user-prompt` hooks skip it.
#[must_use]
pub const fn antigravity_event(event: HookEvent) -> Option<&'static str> {
    match event {
        HookEvent::SessionStart => Some("SessionStart"),
        HookEvent::UserPrompt => None,
        HookEvent::PreToolUse => Some("PreToolUse"),
        HookEvent::PostToolUse => Some("PostToolUse"),
        HookEvent::Stop => Some("Stop"),
    }
}

/// Mixtape's event for an Antigravity event name — both `PascalCase` (`PreToolUse`,
/// `PostToolUse`, `SessionStart`, `Stop`) and `snake_case` top-level keys
/// (`pre_run_command`, `post_write_code`, etc.).
#[must_use]
pub fn antigravity_event_from_name(event: &str) -> Option<HookEvent> {
    Some(match event {
        "SessionStart" | "session_start" => HookEvent::SessionStart,
        "pre_user_prompt" => HookEvent::UserPrompt,
        "PreToolUse" | "pre_run_command" | "pre_write_code" | "pre_read_code"
        | "pre_mcp_tool_use" => HookEvent::PreToolUse,
        "PostToolUse" | "post_run_command" | "post_write_code" | "post_read_code"
        | "post_mcp_tool_use" => HookEvent::PostToolUse,
        "Stop" | "stop" | "post_cascade_response" => HookEvent::Stop,
        _ => return None,
    })
}

/// Tool events wrap handlers in matcher groups; the others list handlers directly.
fn is_tool_event(event: HookEvent) -> bool {
    matches!(event, HookEvent::PreToolUse | HookEvent::PostToolUse)
}

fn spec(hook: &ManagedHook, event: &str) -> Value {
    let h = handler(hook, shell_quote(&hook.script));
    let list = if is_tool_event(hook.event) {
        matcher_group(Some(hook.matcher.clone().unwrap_or_else(|| "*".into())), h)
    } else {
        h
    };
    let mut s = Map::new();
    s.insert(event.into(), Value::Array(vec![list]));
    Value::Object(s)
}

fn matcher_of(v: &Value) -> Option<&str> {
    v.get("matcher")
        .and_then(Value::as_str)
        .filter(|m| !m.is_empty())
}

/// Whether a hand-made handler under `event_key` with `matcher` is the very entry `hook`
/// was brought in from: same Mixtape event, command, matcher, and timeout.
fn hook_replaces(hook: &ManagedHook, event_key: &str, matcher: Option<&str>, h: &Value) -> bool {
    if antigravity_event(hook.event).is_none() {
        return false;
    }
    let Some(command) = hook.replaces.as_deref() else {
        return false;
    };
    if antigravity_event_from_name(event_key) != Some(hook.event) {
        return false;
    }
    let kind_ok = h.get("type").is_none_or(|t| t.as_str() == Some("command"));
    let cmd = ["command", "bash"]
        .iter()
        .find_map(|k| h.get(*k).and_then(Value::as_str));
    let timeout_ok = match h.get("timeout").or_else(|| h.get("timeoutSec")) {
        None => hook.timeout.is_none(),
        Some(v) => v
            .as_u64()
            .is_some_and(|secs| normalize_timeout_secs(secs) == hook.timeout),
    };
    let hook_matcher = hook.matcher.as_deref().filter(|m| !m.is_empty());
    kind_ok && cmd == Some(command) && timeout_ok && matcher == hook_matcher
}

fn matching_names(
    active: &[&ManagedHook],
    event_key: &str,
    matcher: Option<&str>,
    h: &Value,
    names: &mut Vec<String>,
) {
    for hook in active {
        if hook_replaces(hook, event_key, matcher, h)
            && !names.iter().any(|n| n == hook.name.as_str())
        {
            names.push(hook.name.to_string());
        }
    }
}

fn scan_event_array(
    active: &[&ManagedHook],
    event_key: &str,
    items: &[Value],
    names: &mut Vec<String>,
) {
    for item in items {
        let group_matcher = matcher_of(item);
        match item.get("hooks").and_then(Value::as_array) {
            Some(handlers) => {
                for h in handlers {
                    matching_names(
                        active,
                        event_key,
                        group_matcher.or_else(|| matcher_of(h)),
                        h,
                        names,
                    );
                }
            }
            None => matching_names(active, event_key, group_matcher, item, names),
        }
    }
}

/// The names of the Mixtape hooks in `desired` whose hand-made original
/// ([`ManagedHook::replaces`]) is in `current` and goes when [`antigravity_hooks`] renders
/// it, so a plan can say so before anything is written. Empty when the file can't be read.
#[must_use]
pub fn replaced_antigravity_handlers(
    current: Option<&[u8]>,
    desired: &[ManagedHook],
) -> Vec<String> {
    let Ok(original) = parse_object(current) else {
        return Vec::new();
    };
    let active: Vec<&ManagedHook> = desired
        .iter()
        .filter(|h| antigravity_event(h.event).is_some() && h.replaces.is_some())
        .collect();
    if active.is_empty() {
        return Vec::new();
    }
    let mut names = Vec::new();
    for (top_key, top_val) in &original {
        if top_key.starts_with(PREFIX) {
            continue;
        }
        if let Some(items) = top_val.as_array() {
            scan_event_array(&active, top_key, items, &mut names);
        } else if let Some(spec) = top_val.as_object() {
            for (event_key, val) in spec {
                if let Some(items) = val.as_array() {
                    scan_event_array(&active, event_key, items, &mut names);
                }
            }
        }
    }
    names
}

/// Removes replaced handlers from one event array; returns true if anything was removed.
fn strip_replaced_from_array(
    active: &[&ManagedHook],
    event_key: &str,
    items: &mut Vec<Value>,
) -> bool {
    let mut removed_any = false;
    let mut kept = Vec::with_capacity(items.len());
    for mut item in items.drain(..) {
        let group_matcher = matcher_of(&item).map(str::to_owned);
        if let Some(handlers) = item.get_mut("hooks").and_then(Value::as_array_mut) {
            let before = handlers.len();
            handlers.retain(|h| {
                let m = group_matcher.as_deref().or_else(|| matcher_of(h));
                !active.iter().any(|w| hook_replaces(w, event_key, m, h))
            });
            if handlers.len() < before {
                removed_any = true;
                if handlers.is_empty() {
                    continue;
                }
            }
            kept.push(item);
        } else {
            let is_replaced = active
                .iter()
                .any(|w| hook_replaces(w, event_key, group_matcher.as_deref(), &item));
            if is_replaced {
                removed_any = true;
            } else {
                kept.push(item);
            }
        }
    }
    *items = kept;
    removed_any
}

/// `~/.gemini/config/hooks.json` with the given Mixtape hooks and nothing else of
/// Mixtape's. Hooks whose event Antigravity lacks are left out. Any hand-made entry matching
/// a desired hook's [`ManagedHook::replaces`] (same event, matcher, command and timeout) is
/// removed so it doesn't run twice.
///
/// # Errors
/// [`FormatError`] when the file isn't a JSON object; it is then left alone.
pub fn antigravity_hooks(
    current: Option<&[u8]>,
    desired: &[ManagedHook],
) -> Result<Change, FormatError> {
    let original = parse_object(current)?;
    let wanted: Vec<(String, Value)> = desired
        .iter()
        .filter_map(|h| {
            Some((
                format!("{PREFIX}{}", h.name),
                spec(h, antigravity_event(h.event)?),
            ))
        })
        .collect();
    let active_replaces: Vec<&ManagedHook> = desired
        .iter()
        .filter(|h| antigravity_event(h.event).is_some() && h.replaces.is_some())
        .collect();

    let mut obj = original.clone();
    obj.retain(|key, _| !key.starts_with(PREFIX) || wanted.iter().any(|(k, _)| k == key));

    if !active_replaces.is_empty() {
        let mut emptied_top = Vec::new();
        for (top_key, top_val) in &mut obj {
            if top_key.starts_with(PREFIX) {
                continue;
            }
            if let Some(items) = top_val.as_array_mut() {
                if strip_replaced_from_array(&active_replaces, top_key, items) && items.is_empty() {
                    emptied_top.push(top_key.clone());
                }
            } else if let Some(spec_obj) = top_val.as_object_mut() {
                let mut emptied_events = Vec::new();
                for (event_key, val) in spec_obj.iter_mut() {
                    if let Some(items) = val.as_array_mut()
                        && strip_replaced_from_array(&active_replaces, event_key, items)
                        && items.is_empty()
                    {
                        emptied_events.push(event_key.clone());
                    }
                }
                for ev in &emptied_events {
                    spec_obj.shift_remove(ev);
                }
                // Drop a named hook object once Mixtape removed its last event array.
                if !emptied_events.is_empty() && !spec_obj.values().any(Value::is_array) {
                    emptied_top.push(top_key.clone());
                }
            }
        }
        for key in emptied_top {
            obj.shift_remove(&key);
        }
    }

    for (key, value) in wanted {
        // Replacing an existing key keeps its position.
        obj.insert(key, value);
    }
    finish(&original, &obj)
}
