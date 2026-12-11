//! Gemini CLI: Claude Code's `hooks → event → [matcher group]` shape under `hooks` in
//! `~/.gemini/settings.json`, with its own event names, Gemini's tool names in a matcher
//! and `timeout` in milliseconds.
//!
//! The file allows comments, which Gemini keeps when it rewrites it, so Mixtape edits it in
//! place ([`crate::jsonc`]): each Mixtape hook is one matcher group of its own, found by the
//! `# mixtape:<name>` mark on its handler, and only those groups (or a Mixtape handler
//! inside an owner's group) are added or removed. Gemini reads the file with comments but
//! refuses a trailing comma, so Mixtape never leaves one. A hand-made handler matching a
//! desired hook's [`ManagedHook::replaces`] (same event, matcher, command, and millisecond
//! timeout) is also removed in place, keeping the owner's comments and other entries.

use std::collections::BTreeSet;

use mixtape_core::catalog::HookEvent;
use serde_json::{Map, Value};

use super::{
    ManagedHook, command_for, handler_name, handler_with_timeout, matcher_group,
    normalize_timeout_secs,
};
use crate::change::{Change, FormatError, shape};
use crate::jsonc::{
    self, Member, NewMember, Object, child_object, finish_blank_or_bare, indent_unit,
    load_or_empty, pretty, prune_empty_path, quoted, root_object,
};

/// Gemini CLI's name for a Mixtape event, as its `hooks migrate --from-claude` maps
/// Claude Code's.
#[must_use]
pub const fn gemini_event(event: HookEvent) -> Option<&'static str> {
    Some(match event {
        HookEvent::SessionStart => "SessionStart",
        HookEvent::UserPrompt => "BeforeAgent",
        HookEvent::PreToolUse => "BeforeTool",
        HookEvent::PostToolUse => "AfterTool",
        HookEvent::Stop => "AfterAgent",
    })
}

/// Claude Code's tool names and Gemini's. Gemini's own `TOOL_NAME_MAPPING` (0.71.1) has
/// `grep` and `ls` for the last two, which are no tool of Gemini's: its tools are named
/// `GREP_TOOL_NAME = "grep_search"` and `LS_TOOL_NAME = "list_directory"` in the same bundle.
const TOOL_NAMES: [(&str, &str); 7] = [
    ("Edit", "replace"),
    ("Bash", "run_shell_command"),
    ("Read", "read_file"),
    ("Write", "write_file"),
    ("Glob", "glob"),
    ("Grep", "grep_search"),
    ("LS", "list_directory"),
];

/// A matcher written with Claude Code's tool names, in Gemini's: each name replaced where
/// it stands as a whole word, as Gemini's own migration does.
#[must_use]
pub fn gemini_matcher(matcher: &str) -> String {
    let word = |c: char| c.is_ascii_alphanumeric() || c == '_';
    let mut out = matcher.to_owned();
    for (claude, gemini) in TOOL_NAMES {
        let mut next = String::with_capacity(out.len());
        let mut rest = out.as_str();
        while let Some(at) = rest.find(claude) {
            let before = rest[..at].chars().next_back();
            let after = rest[at + claude.len()..].chars().next();
            next.push_str(&rest[..at]);
            if before.is_some_and(word) || after.is_some_and(word) {
                next.push_str(claude);
            } else {
                next.push_str(gemini);
            }
            rest = &rest[at + claude.len()..];
        }
        next.push_str(rest);
        out = next;
    }
    out
}

fn group(hook: &ManagedHook) -> Value {
    let h = handler_with_timeout(command_for(hook), hook.timeout.map(|t| u64::from(t) * 1000));
    matcher_group(hook.matcher.as_deref().map(gemini_matcher), h)
}

struct Wanted<'a> {
    event: &'static str,
    name: &'a str,
    group: Value,
    hook: &'a ManagedHook,
    gemini_matcher: Option<String>,
}

impl Wanted<'_> {
    /// Whether a hand-made handler in a group with `matcher` under this event is the very
    /// entry this hook was brought in from: same command, matcher and timeout (in ms).
    fn replaces(&self, matcher: Option<&str>, handler: &Value) -> bool {
        let Some(command) = self.hook.replaces.as_deref() else {
            return false;
        };
        let kind_ok = handler
            .get("type")
            .is_none_or(|t| t.as_str() == Some("command"));
        let timeout_ok = match handler.get("timeout") {
            None => self.hook.timeout.is_none(),
            Some(v) => v
                .as_u64()
                .is_some_and(|ms| normalize_timeout_secs(ms.div_ceil(1000)) == self.hook.timeout),
        };
        let raw_matcher = self.hook.matcher.as_deref().filter(|m| !m.is_empty());
        let matcher_ok = matcher == self.gemini_matcher.as_deref() || matcher == raw_matcher;
        kind_ok
            && handler.get("command").and_then(Value::as_str) == Some(command)
            && timeout_ok
            && matcher_ok
    }
}

fn wanted_hooks(desired: &[ManagedHook]) -> Vec<Wanted<'_>> {
    desired
        .iter()
        .filter_map(|h| {
            Some(Wanted {
                event: gemini_event(h.event)?,
                name: h.name.as_str(),
                group: group(h),
                hook: h,
                gemini_matcher: h
                    .matcher
                    .as_deref()
                    .filter(|m| !m.is_empty())
                    .map(gemini_matcher),
            })
        })
        .collect()
}

/// The names of the Mixtape hooks in `desired` whose hand-made original
/// ([`ManagedHook::replaces`]) is in `current` and goes when [`gemini_settings`] renders
/// it, so a plan can say so before anything is written. Empty when the file can't be read.
#[must_use]
pub fn replaced_gemini_handlers(current: Option<&[u8]>, desired: &[ManagedHook]) -> Vec<String> {
    let Some(bytes) = current else {
        return Vec::new();
    };
    let Ok(text) = std::str::from_utf8(bytes) else {
        return Vec::new();
    };
    let Ok(json) = jsonc::to_value(text) else {
        return Vec::new();
    };
    let wanted = wanted_hooks(desired);
    let mut names = Vec::new();
    let events = json.get("hooks").and_then(Value::as_object);
    for (event, groups) in events.into_iter().flatten() {
        for g in groups.as_array().into_iter().flatten() {
            let matcher = g
                .get("matcher")
                .and_then(Value::as_str)
                .filter(|m| !m.is_empty());
            for h in g
                .get("hooks")
                .and_then(Value::as_array)
                .into_iter()
                .flatten()
            {
                if handler_name(h).is_some() {
                    continue;
                }
                for w in &wanted {
                    if w.event == event.as_str()
                        && w.replaces(matcher, h)
                        && !names.iter().any(|n| n == w.name)
                    {
                        names.push(w.name.to_owned());
                    }
                }
            }
        }
    }
    names
}

/// `hooks`, checked for shape: its index in the root and the object.
fn hooks_of(root: &Object) -> Result<Option<(usize, &Object)>, FormatError> {
    child_object(root, "hooks", "hooks")
}

fn event_list(m: &Member) -> Result<&Object, FormatError> {
    m.value
        .as_array()
        .ok_or_else(|| shape(&format!("hooks.{}", m.key), "a list"))
}

/// One edit to make before looking again.
enum Edit {
    /// Remove group `item` of event `event` (indexes into `hooks`).
    Group { event: usize, item: usize },
    /// Remove handler `handler` from the group's own `hooks` list.
    Handler {
        event: usize,
        item: usize,
        handler: usize,
    },
}

/// The first Mixtape entry (or replaced hand-made entry) that shouldn't stay, given the
/// groups wanted per event. `kept` collects the wanted groups found in place.
fn next_edit(
    text: &str,
    hooks: &Object,
    wanted: &[Wanted<'_>],
    kept: &mut BTreeSet<usize>,
) -> Result<Option<Edit>, FormatError> {
    kept.clear();
    for (e, member) in hooks.members.iter().enumerate() {
        let list = event_list(member)?;
        for (i, item) in list.members.iter().enumerate() {
            let Some(value) = jsonc::value_of(text, item.start, &item.value) else {
                continue;
            };
            let Some(handlers) = value.get("hooks").and_then(Value::as_array) else {
                continue;
            };
            let matcher = value
                .get("matcher")
                .and_then(Value::as_str)
                .filter(|m| !m.is_empty());
            let managed: Vec<usize> = handlers
                .iter()
                .enumerate()
                .filter(|(_, h)| handler_name(h).is_some())
                .map(|(k, _)| k)
                .collect();
            if !managed.is_empty() {
                if handlers.len() == 1 {
                    let at = wanted.iter().enumerate().position(|(w, want)| {
                        want.event == member.key && want.group == value && !kept.contains(&w)
                    });
                    match at {
                        Some(w) => {
                            kept.insert(w);
                        }
                        None => return Ok(Some(Edit::Group { event: e, item: i })),
                    }
                } else {
                    return Ok(Some(Edit::Handler {
                        event: e,
                        item: i,
                        handler: managed[0],
                    }));
                }
                continue;
            }
            let replaced = handlers.iter().enumerate().find(|(_, h)| {
                wanted
                    .iter()
                    .any(|w| w.event == member.key && w.replaces(matcher, h))
            });
            if let Some((k, _)) = replaced {
                if handlers.len() == 1 {
                    return Ok(Some(Edit::Group { event: e, item: i }));
                }
                return Ok(Some(Edit::Handler {
                    event: e,
                    item: i,
                    handler: k,
                }));
            }
        }
    }
    Ok(None)
}

fn apply(text: &str, edit: &Edit) -> Result<String, FormatError> {
    let parsed = jsonc::parse(text)?;
    let root = root_object(&parsed)?;
    let (_, hooks) = hooks_of(root)?.expect("an edit implies hooks");
    let event_key = match *edit {
        Edit::Group { event, .. } => Some(hooks.members[event].key.clone()),
        Edit::Handler { .. } => None,
    };
    let mut out = match *edit {
        Edit::Group { event, item } => {
            let list = event_list(&hooks.members[event])?;
            jsonc::remove_member(text, list, item)
        }
        Edit::Handler {
            event,
            item,
            handler,
        } => {
            let list = event_list(&hooks.members[event])?;
            let group = list.members[item]
                .value
                .as_object()
                .ok_or_else(|| shape("a hook group", "an object"))?;
            let inner = group
                .get("hooks")
                .and_then(|m| m.value.as_array())
                .ok_or_else(|| shape("a hook group's hooks", "a list"))?;
            jsonc::remove_member(text, inner, handler)
        }
    };
    // An event list, then `hooks`, that Mixtape's removal left empty goes.
    if let Some(ev) = event_key {
        prune_empty_path(&mut out, &["hooks", &ev])?;
    }
    Ok(out)
}

fn add(text: &str, event: &str, group: &Value) -> Result<String, FormatError> {
    let parsed = jsonc::parse(text)?;
    let root = root_object(&parsed)?;
    let unit = indent_unit(text);
    let Some((_, hooks)) = hooks_of(root)? else {
        let mut events = Map::new();
        events.insert(event.to_owned(), Value::Array(vec![group.clone()]));
        let body = format!(
            "{}: {}",
            quoted("hooks"),
            pretty(&Value::Object(events), &unit)
        );
        return Ok(jsonc::append_members(
            text,
            root,
            &[NewMember { body, note: None }],
        ));
    };
    match hooks.get(event) {
        Some(m) => Ok(jsonc::append_members(
            text,
            event_list(m)?,
            &[NewMember {
                body: pretty(group, &unit),
                note: None,
            }],
        )),
        None => Ok(jsonc::append_members(
            text,
            hooks,
            &[NewMember {
                body: format!(
                    "{}: {}",
                    quoted(event),
                    pretty(&Value::Array(vec![group.clone()]), &unit)
                ),
                note: None,
            }],
        )),
    }
}

/// `~/.gemini/settings.json` with the given Mixtape hooks and nothing else of Mixtape's.
///
/// # Errors
/// [`FormatError`] when the file isn't JSON with comments or `hooks` isn't shaped as
/// Gemini expects; the file is then left alone.
pub fn gemini_settings(
    current: Option<&[u8]>,
    desired: &[ManagedHook],
) -> Result<Change, FormatError> {
    let (original, mut text, blank) = load_or_empty(current)?;
    let wanted = wanted_hooks(desired);

    let mut kept = BTreeSet::new();
    loop {
        let parsed = jsonc::parse(&text)?;
        let root = root_object(&parsed)?;
        let Some((_, hooks)) = hooks_of(root)? else {
            kept.clear();
            break;
        };
        match next_edit(&text, hooks, &wanted, &mut kept)? {
            Some(edit) => text = apply(&text, &edit)?,
            None => break,
        }
    }
    for (w, want) in wanted.iter().enumerate() {
        if !kept.contains(&w) {
            text = add(&text, want.event, &want.group)?;
        }
    }

    finish_blank_or_bare(&original, text, blank)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn matchers_take_geminis_tool_names_word_by_word() {
        assert_eq!(gemini_matcher("Bash"), "run_shell_command");
        assert_eq!(gemini_matcher("Edit|Write"), "replace|write_file");
        assert_eq!(gemini_matcher("mcp__.*"), "mcp__.*");
        assert_eq!(gemini_matcher("Bashful|LSP"), "Bashful|LSP");
        assert_eq!(gemini_matcher("Grep|LS"), "grep_search|list_directory");
        assert_eq!(gemini_matcher("Read.*"), "read_file.*");
    }
}
