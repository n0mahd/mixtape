use serde::Deserialize;

use crate::kernel::{HarnessKind, Scope, Slug};

/// The moment a hook runs, in Mixtape's own words. Each harness adapter maps these to the
/// harness's event names; a harness without the event doesn't get the hook.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum HookEvent {
    SessionStart,
    UserPrompt,
    PreToolUse,
    PostToolUse,
    Stop,
}

impl HookEvent {
    /// Every event, in the order the editor offers them.
    pub const ALL: [Self; 5] = [
        Self::SessionStart,
        Self::UserPrompt,
        Self::PreToolUse,
        Self::PostToolUse,
        Self::Stop,
    ];

    /// `hook.toml`'s name for the event (`pre-tool-use`); [`str::parse`] reads it back.
    #[must_use]
    pub const fn id(self) -> &'static str {
        match self {
            Self::SessionStart => "session-start",
            Self::UserPrompt => "user-prompt",
            Self::PreToolUse => "pre-tool-use",
            Self::PostToolUse => "post-tool-use",
            Self::Stop => "stop",
        }
    }

    /// Whether the event is about a tool, so a matcher means something.
    #[must_use]
    pub const fn takes_matcher(self) -> bool {
        matches!(self, Self::PreToolUse | Self::PostToolUse)
    }

    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::SessionStart => "session start",
            Self::UserPrompt => "user prompt",
            Self::PreToolUse => "before a tool runs",
            Self::PostToolUse => "after a tool runs",
            Self::Stop => "agent stops",
        }
    }
}

impl std::str::FromStr for HookEvent {
    type Err = String;

    /// An event from its id in `hook.toml`, exactly as [`HookEvent::id`] writes it.
    fn from_str(id: &str) -> Result<Self, String> {
        Self::ALL.into_iter().find(|e| e.id() == id).ok_or_else(|| {
            let ids: Vec<&str> = Self::ALL.iter().map(|e| e.id()).collect();
            format!("Unknown hook event {id:?}. Use one of: {}.", ids.join(", "))
        })
    }
}

const fn default_enabled() -> bool {
    true
}

/// `hook.toml`: one hook, defined once for every harness (decision 0011).
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct HookManifest {
    pub description: String,
    pub event: HookEvent,
    /// Which tools it applies to, for tool events (`Bash`, `Edit|Write`). None: all.
    pub matcher: Option<String>,
    /// The script to run, a file in the hook's folder.
    pub run: String,
    /// Seconds before the harness gives up on it.
    pub timeout: Option<u32>,
    /// Limit it to these harnesses. None: every harness that has the event.
    pub harnesses: Option<Vec<HarnessKind>>,
    /// For a hook brought into Mixtape from a harness's config: the hand-made command it
    /// came from. Where Mixtape writes this hook, it removes a hand-made entry with exactly
    /// this command, event, matcher and timeout, so the hook doesn't run twice.
    pub replaces: Option<String>,
    /// Limit it to these machines, by the name each was paired under. None: every machine.
    /// Bring in sets it to the hub's machine when the command names something that can't
    /// be carried to other machines.
    pub machines: Option<Vec<String>>,
    /// Whether machines install and run this hook. Defaults to `true` when omitted.
    #[serde(default = "default_enabled")]
    pub enabled: bool,
}

/// A hook folder with its manifest.
#[derive(Clone, Debug)]
pub struct HookDef {
    pub name: Slug,
    pub scope: Scope,
    pub manifest: HookManifest,
    /// Where `hook.toml` lives, for display.
    pub path: String,
    /// Whether the script named in `run` exists in the folder.
    pub script_present: bool,
    /// The one command its script runs, when the script only wraps a command (what Bring
    /// in writes; [`super::hook_command::wrapper_line`]).
    pub script_line: Option<String>,
    /// Bounded read-only text preview of the script named in `run`, when present and UTF-8.
    pub script_preview: Option<String>,
    /// What the content scanner found in `hook.toml` and the script.
    pub flags: Vec<crate::scan::Flag>,
}

impl HookDef {
    /// What its script's one command runs and names, when the script only wraps one.
    #[must_use]
    pub fn command(&self) -> Option<super::hook_command::CommandLine> {
        self.script_line.as_deref().map(super::hook_command::read)
    }
}
