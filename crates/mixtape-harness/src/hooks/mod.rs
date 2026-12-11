//! Hook configs: Mixtape's managed hooks rendered into each harness's own hook file.
//!
//! Every function here is pure: current bytes plus the desired hooks give a
//! [`Change`](crate::Change). Only entries Mixtape wrote are touched; everything else in
//! the file keeps its place and value. Running a function on its own output gives
//! [`Change::Unchanged`](crate::Change::Unchanged).
//!
//! - Claude Code (`~/.claude/settings.json`) and Codex (`~/.codex/hooks.json`) share
//!   one shape: `hooks → event → [matcher group] → hooks → [handler]`. Mixtape's
//!   handlers are recognised by a trailing shell comment on the command,
//!   `# mixtape:<name>` (see [`command_for`]). Each Mixtape hook gets a matcher group of
//!   its own, so a user's groups are never edited, only stripped of Mixtape handlers.
//! - Antigravity (`~/.gemini/config/hooks.json`) names each hook at the top level,
//!   so Mixtape's are the keys starting with `mixtape:`.
//! - Gemini CLI (`~/.gemini/settings.json`) has Claude Code's shape with its own event and
//!   tool names; the file allows comments, so it is edited in place.
//! - Copilot CLI reads a folder of hook files; Mixtape's is `~/.copilot/hooks/mixtape.json`,
//!   in Copilot's flat shape under Claude Code's event names.
//! - A hook brought into Mixtape from a hand-made entry names that entry's command in
//!   [`ManagedHook::replaces`]. Claude Code, Codex, Antigravity and Gemini CLI then drop the
//!   hand-made handler when it is identical (same event, matcher, command and timeout); a
//!   group or named hook left empty goes too. Grok Build and Copilot CLI keep Mixtape's hooks
//!   in `mixtape.json` beside the owner's own files, so those are removed by hand.

mod antigravity;
mod copilot;
mod gemini;
mod grouped;

use mixtape_core::catalog::HookEvent;
use mixtape_core::kernel::Slug;
use serde_json::{Map, Value};

pub use antigravity::{
    PREFIX as ANTIGRAVITY_PREFIX, antigravity_event, antigravity_event_from_name,
    antigravity_hooks, replaced_antigravity_handlers,
};
pub use copilot::{copilot_event, copilot_hooks};
pub use gemini::{gemini_event, gemini_matcher, gemini_settings, replaced_gemini_handlers};
pub use grouped::{claude_event, claude_settings, codex_event, codex_hooks, replaced_handlers};

/// One Mixtape hook, resolved for a machine: the script's absolute path is known.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ManagedHook {
    pub name: Slug,
    pub event: HookEvent,
    /// Which tools it applies to, for tool events. None: all.
    pub matcher: Option<String>,
    /// Absolute path of the hook's script on this machine.
    pub script: String,
    /// Seconds before the harness gives up on it.
    pub timeout: Option<u32>,
    /// The hand-made command this hook was brought into Mixtape from. A hand-made handler
    /// with exactly this command, under the same event and matcher and with the same
    /// timeout, is removed where the hook is written, so it doesn't run twice. Nothing
    /// else of the owner's is touched.
    pub replaces: Option<String>,
}

/// Normalizes a hook timeout in seconds to the positive `u32` range Mixtape stores in
/// `hook.toml` (`1..=u32::MAX`). Zero and values above `u32::MAX` normalize to `None` so
/// discovery, manifests, `already_in_mixtape`, and `replaces` matching stay consistent.
#[must_use]
pub fn normalize_timeout_secs(secs: u64) -> Option<u32> {
    if secs == 0 {
        None
    } else {
        u32::try_from(secs).ok()
    }
}

/// What follows the command in a handler Mixtape wrote: a shell comment, so the harness
/// runs the command unchanged.
pub const MARKER: &str = " # mixtape:";

/// The command Mixtape writes for a hook: the quoted script, then `# mixtape:<name>`.
///
/// Claude Code and Codex run a handler's `command` through `sh -c` when it has no
/// `args`, so everything from ` #` on is a comment the shell ignores.
#[must_use]
pub fn command_for(hook: &ManagedHook) -> String {
    format!("{}{MARKER}{}", shell_quote(&hook.script), hook.name)
}

/// The Mixtape hook name in a command Mixtape wrote, if it is one.
#[must_use]
pub fn managed_name(command: &str) -> Option<&str> {
    let (_, name) = command.rsplit_once(MARKER)?;
    Slug::new(name).is_ok().then_some(name)
}

fn shell_quote(s: &str) -> String {
    let plain = !s.is_empty()
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || b"/._-+=:,@".contains(&b));
    if plain {
        s.to_owned()
    } else {
        format!("'{}'", s.replace('\'', r"'\''"))
    }
}

fn handler_with_timeout(command: String, timeout: Option<u64>) -> Value {
    let mut h = Map::new();
    h.insert("type".into(), "command".into());
    h.insert("command".into(), command.into());
    if let Some(t) = timeout {
        h.insert("timeout".into(), t.into());
    }
    Value::Object(h)
}

fn handler(hook: &ManagedHook, command: String) -> Value {
    handler_with_timeout(command, hook.timeout.map(u64::from))
}

fn matcher_group(matcher: Option<String>, handler_val: Value) -> Value {
    let mut g = Map::new();
    if let Some(m) = matcher {
        g.insert("matcher".into(), m.into());
    }
    g.insert("hooks".into(), Value::Array(vec![handler_val]));
    Value::Object(g)
}

fn handler_name(h: &Value) -> Option<&str> {
    h.get("command")
        .and_then(Value::as_str)
        .and_then(managed_name)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn hook(script: &str) -> ManagedHook {
        ManagedHook {
            name: Slug::new("guard").unwrap(),
            event: HookEvent::PreToolUse,
            matcher: None,
            script: script.into(),
            timeout: None,
            replaces: None,
        }
    }

    #[test]
    fn marker_round_trips() {
        let cmd = command_for(&hook("/opt/mixtape/hooks/guard/run.sh"));
        assert_eq!(cmd, "/opt/mixtape/hooks/guard/run.sh # mixtape:guard");
        assert_eq!(managed_name(&cmd), Some("guard"));
    }

    #[test]
    fn odd_paths_are_quoted() {
        let cmd = command_for(&hook("/opt/my hooks/it's.sh"));
        assert_eq!(cmd, r"'/opt/my hooks/it'\''s.sh' # mixtape:guard");
        assert_eq!(managed_name(&cmd), Some("guard"));
    }

    #[test]
    fn user_commands_are_not_managed() {
        for cmd in [
            "bash ~/.claude/hooks/guard.sh",
            "echo hi # mixtape:",
            "echo hi # mixtape:Not A Slug",
            "echo hi #mixtape:guard",
        ] {
            assert_eq!(managed_name(cmd), None, "{cmd}");
        }
    }
}
