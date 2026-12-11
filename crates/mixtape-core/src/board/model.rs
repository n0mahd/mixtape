//! Pure, zero-I/O, strictly bounded DTOs and validators for the Mixtape Live Work Board.

use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Current wire schema version for [`MachineBoardReport`].
pub const BOARD_SCHEMA_VERSION: u32 = 1;

/// Maximum projects carried in one [`MachineBoardReport`].
pub const MAX_PROJECTS: usize = 64;
/// Maximum threads carried in one [`MachineBoardReport`].
pub const MAX_THREADS: usize = 256;
/// Maximum "Waiting on you" items carried in one [`MachineBoardReport`].
pub const MAX_NEEDS: usize = 128;
/// Maximum workstreams carried in one [`MachineBoardReport`].
pub const MAX_WORKSTREAMS: usize = 256;
/// Maximum recent completed items carried in one [`MachineBoardReport`].
pub const MAX_RECENT_DONE: usize = 64;
/// Maximum preview attachments attached to a single thread or need item.
pub const MAX_PREVIEWS_PER_ITEM: usize = 8;
/// Maximum quick-reply choices on a blocker, need item, or classified question.
pub const MAX_CHOICES: usize = 8;
/// Maximum pull requests carried on a single thread.
pub const MAX_PRS_PER_THREAD: usize = 16;
/// Maximum blockers carried on a single thread.
pub const MAX_BLOCKERS_PER_THREAD: usize = 16;
/// Maximum UTF-8 byte length of a single headline, title, or short label.
pub const MAX_HEADLINE_BYTES: usize = 240;
/// Maximum UTF-8 byte length of a single quick-reply choice label.
pub const MAX_CHOICE_BYTES: usize = 160;
/// Maximum UTF-8 byte length of a context snippet, detail, or assistant excerpt.
pub const MAX_SNIPPET_BYTES: usize = 800;
/// Maximum UTF-8 byte length of an action message or JSON payload.
pub const MAX_ACTION_MESSAGE_BYTES: usize = 16 * 1024;
/// Maximum serialized byte size accepted for a single [`MachineBoardReport`].
pub const MAX_REPORT_BYTES: usize = 512 * 1024;
/// Maximum UTF-8 byte length of a T3 thread, run, wait, or environment ID.
pub const MAX_T3_ID_BYTES: usize = 160;
/// Maximum UTF-8 byte length of a validated preview attachment stem.
pub const MAX_ATTACHMENT_ID_BYTES: usize = 128;
/// Maximum UTF-8 byte length of an HTTP(S) link stored on a PR or workstream.
pub const MAX_URL_BYTES: usize = 512;
/// Maximum pending actions queued simultaneously for a single machine.
pub const MAX_PENDING_ACTIONS_PER_MACHINE: usize = 64;
/// Maximum actively claimed action leases held simultaneously for a single machine.
pub const MAX_CLAIMED_ACTIONS_PER_MACHINE: usize = 64;
/// Maximum recent action results retained in memory by a [`super::port::BoardStore`].
pub const MAX_RECENT_RESULTS: usize = 128;
/// Maximum JSON container nesting depth accepted for `SignalWorkflow::value_json`.
pub const MAX_JSON_DEPTH: usize = 64;

/// Why a board report, preview reference, or action request failed validation.
#[derive(Clone, Debug, PartialEq, Eq, Error)]
pub enum BoardValidationError {
    #[error("unsupported board schema version: {0} (expected {BOARD_SCHEMA_VERSION})")]
    UnsupportedSchemaVersion(u32),
    #[error("invalid identifier in field `{field}`")]
    InvalidId { field: &'static str },
    #[error("invalid thread relationship `{0}` (expected `subagent` or `fork`)")]
    InvalidRelationship(String),
    #[error("required field `{field}` must not be empty")]
    EmptyField { field: &'static str },
    #[error("field `{field}` length {len} exceeds maximum {max}")]
    Oversized {
        field: &'static str,
        len: usize,
        max: usize,
    },
    #[error("action `expires_at` must be strictly greater than `created_at`")]
    InvalidExpiry,
    #[error("invalid URL in field `{field}` (only http:// and https:// URLs are allowed)")]
    InvalidUrl { field: &'static str },
    #[error("field `value_json` is not valid RFC 8259 JSON")]
    InvalidJson,
    #[error("field `{field}` contains disallowed control characters")]
    InvalidText { field: &'static str },
}

/// Strict ASCII allowlist validator for T3 identifiers (`thread_id`, `environment_id`,
/// `run_id`, `wait_name`, `request_id`, action IDs).
///
/// Allows only 1..=[`MAX_T3_ID_BYTES`] ASCII alphanumeric, `-`, `_`, `.`, or `:` bytes,
/// rejecting leading `-`, leading `.`, and `..` so values passed into CLI arguments or
/// lookups can never be interpreted as flags, path traversals, shell metacharacters, or
/// invisible/control Unicode sequences.
#[must_use]
pub fn is_valid_t3_id(id: &str) -> bool {
    !id.is_empty()
        && id.len() <= MAX_T3_ID_BYTES
        && !id.starts_with('-')
        && !id.starts_with('.')
        && !id.contains("..")
        && id
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b':'))
}

/// Strict validator for preview attachment stems (`BoardPreviewRef::attachment_id`).
///
/// Allows only 1..=[`MAX_ATTACHMENT_ID_BYTES`] ASCII alphanumeric, `-`, or `_` bytes and
/// rejects leading `-` — no dots, slashes, `..`, flags, whitespace, or control bytes.
#[must_use]
pub fn is_valid_attachment_id(id: &str) -> bool {
    !id.is_empty()
        && id.len() <= MAX_ATTACHMENT_ID_BYTES
        && !id.starts_with('-')
        && id
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
}

/// Strictly parses a preview attachment filename (`<attachment_id>.<ext>`) into `(stem, ext)`.
///
/// Enforces [`is_valid_attachment_id`] on the stem and the strict extension allowlist
/// (`html`, `png`, `jpg`, `jpeg`, `webp`). Rejects uppercase extensions, extra dots, paths,
/// and leading `-`.
#[must_use]
pub fn parse_preview_filename(file: &str) -> Option<(&str, &str)> {
    let (stem, ext) = file.rsplit_once('.')?;
    if !is_valid_attachment_id(stem) {
        return None;
    }
    if !matches!(ext, "html" | "png" | "jpg" | "jpeg" | "webp") {
        return None;
    }
    Some((stem, ext))
}

/// Validates a [`MachineBoardReport`] envelope, fields, bounds, and byte budget.
///
/// # Errors
/// Returns [`BoardValidationError`] on any invalid field or exceeded bound.
pub fn validate_board_report(report: &MachineBoardReport) -> Result<(), BoardValidationError> {
    report.validate()
}

/// Returns `true` when `s` is an exact 64-character ASCII hexadecimal SHA-256 digest.
#[must_use]
pub fn is_valid_sha256_hex(s: &str) -> bool {
    s.len() == 64 && s.bytes().all(|b| b.is_ascii_hexdigit())
}

/// Zero-dependency RFC 8259 JSON validator with a strict container nesting-depth cap
/// ([`MAX_JSON_DEPTH`]).
#[must_use]
pub fn is_valid_json(input: &str) -> bool {
    let mut validator = JsonValidator {
        bytes: input.as_bytes(),
        pos: 0,
    };
    if !validator.parse_value(0) {
        return false;
    }
    validator.skip_ws();
    validator.pos == validator.bytes.len()
}

struct JsonValidator<'a> {
    bytes: &'a [u8],
    pos: usize,
}

impl JsonValidator<'_> {
    fn peek(&self) -> Option<u8> {
        self.bytes.get(self.pos).copied()
    }

    fn skip_ws(&mut self) {
        while matches!(self.peek(), Some(b' ' | b'\t' | b'\n' | b'\r')) {
            self.pos += 1;
        }
    }

    fn parse_value(&mut self, depth: usize) -> bool {
        self.skip_ws();
        match self.peek() {
            Some(b'{') => self.parse_object(depth),
            Some(b'[') => self.parse_array(depth),
            Some(b'"') => self.parse_string(),
            Some(b't') => self.expect_bytes(b"true"),
            Some(b'f') => self.expect_bytes(b"false"),
            Some(b'n') => self.expect_bytes(b"null"),
            Some(b'-' | b'0'..=b'9') => self.parse_number(),
            _ => false,
        }
    }

    fn expect_bytes(&mut self, expected: &[u8]) -> bool {
        let Some(slice) = self.bytes.get(self.pos..self.pos + expected.len()) else {
            return false;
        };
        if slice == expected {
            self.pos += expected.len();
            true
        } else {
            false
        }
    }

    fn parse_object(&mut self, depth: usize) -> bool {
        if depth >= MAX_JSON_DEPTH {
            return false;
        }
        self.pos += 1; // '{'
        self.skip_ws();
        if self.peek() == Some(b'}') {
            self.pos += 1;
            return true;
        }
        loop {
            self.skip_ws();
            if !self.parse_string() {
                return false;
            }
            self.skip_ws();
            if self.peek() != Some(b':') {
                return false;
            }
            self.pos += 1;
            if !self.parse_value(depth + 1) {
                return false;
            }
            self.skip_ws();
            match self.peek() {
                Some(b',') => self.pos += 1,
                Some(b'}') => {
                    self.pos += 1;
                    return true;
                }
                _ => return false,
            }
        }
    }

    fn parse_array(&mut self, depth: usize) -> bool {
        if depth >= MAX_JSON_DEPTH {
            return false;
        }
        self.pos += 1; // '['
        self.skip_ws();
        if self.peek() == Some(b']') {
            self.pos += 1;
            return true;
        }
        loop {
            if !self.parse_value(depth + 1) {
                return false;
            }
            self.skip_ws();
            match self.peek() {
                Some(b',') => self.pos += 1,
                Some(b']') => {
                    self.pos += 1;
                    return true;
                }
                _ => return false,
            }
        }
    }

    fn parse_string(&mut self) -> bool {
        if self.peek() != Some(b'"') {
            return false;
        }
        self.pos += 1;
        while let Some(b) = self.peek() {
            match b {
                b'"' => {
                    self.pos += 1;
                    return true;
                }
                b'\\' => {
                    self.pos += 1;
                    let Some(esc) = self.peek() else {
                        return false;
                    };
                    self.pos += 1;
                    match esc {
                        b'"' | b'\\' | b'/' | b'b' | b'f' | b'n' | b'r' | b't' => {}
                        b'u' => {
                            let Some(hex) = self.bytes.get(self.pos..self.pos + 4) else {
                                return false;
                            };
                            if !hex.iter().all(u8::is_ascii_hexdigit) {
                                return false;
                            }
                            self.pos += 4;
                        }
                        _ => return false,
                    }
                }
                0x00..=0x1F => return false,
                _ => self.pos += 1,
            }
        }
        false
    }

    fn parse_number(&mut self) -> bool {
        if self.peek() == Some(b'-') {
            self.pos += 1;
        }
        match self.peek() {
            Some(b'0') => self.pos += 1,
            Some(b'1'..=b'9') => {
                self.pos += 1;
                while matches!(self.peek(), Some(b'0'..=b'9')) {
                    self.pos += 1;
                }
            }
            _ => return false,
        }
        if self.peek() == Some(b'.') {
            self.pos += 1;
            if !matches!(self.peek(), Some(b'0'..=b'9')) {
                return false;
            }
            while matches!(self.peek(), Some(b'0'..=b'9')) {
                self.pos += 1;
            }
        }
        if matches!(self.peek(), Some(b'e' | b'E')) {
            self.pos += 1;
            if matches!(self.peek(), Some(b'+' | b'-')) {
                self.pos += 1;
            }
            if !matches!(self.peek(), Some(b'0'..=b'9')) {
                return false;
            }
            while matches!(self.peek(), Some(b'0'..=b'9')) {
                self.pos += 1;
            }
        }
        true
    }
}

/// Strict validator for machine identifiers stored in [`MachineBoardReport`] and
/// [`BoardActionRequest`].
#[must_use]
pub fn is_valid_machine_id(id: &str) -> bool {
    id.len() <= 128 && is_valid_t3_id(id)
}

/// Normalizes an arbitrary machine label into a safe lowercase machine slug suitable for
/// `MachineBoardReport::machine_id`. Falls back to `"machine"` if no valid characters exist.
#[must_use]
pub fn sanitize_machine_slug(raw: &str) -> String {
    let mut slug = String::with_capacity(raw.len().min(64));
    let mut prev_dash = false;
    for ch in raw.trim().chars() {
        if slug.len() >= 64 {
            break;
        }
        if ch.is_ascii_alphanumeric() || ch == '_' {
            slug.push(ch.to_ascii_lowercase());
            prev_dash = false;
        } else if (ch == '-' || ch == '.' || ch.is_whitespace()) && !slug.is_empty() && !prev_dash {
            slug.push('-');
            prev_dash = true;
        }
    }
    while slug.ends_with('-') {
        slug.pop();
    }
    if slug.is_empty() || !is_valid_machine_id(&slug) {
        "machine".to_owned()
    } else {
        slug
    }
}

/// Returns `true` when `url` is a bounded `http://` or `https://` URL free of whitespace
/// and control characters.
#[must_use]
pub fn is_safe_http_url(url: &str) -> bool {
    if url.is_empty() || url.len() > MAX_URL_BYTES {
        return false;
    }
    let Some(rest) = url
        .strip_prefix("https://")
        .or_else(|| url.strip_prefix("http://"))
    else {
        return false;
    };
    !rest.is_empty() && !url.chars().any(|c| c.is_whitespace() || c.is_control())
}

/// Truncates `s` to at most `max_bytes` UTF-8 bytes without splitting a character.
#[must_use]
pub fn truncate_utf8(s: &str, max_bytes: usize) -> &str {
    if s.len() <= max_bytes {
        return s;
    }
    &s[..s.floor_char_boundary(max_bytes)]
}

/// Truncates `s` in place to at most `max_bytes` UTF-8 bytes without splitting a character.
pub fn truncate_string_utf8(s: &mut String, max_bytes: usize) {
    if s.len() > max_bytes {
        let cut = s.floor_char_boundary(max_bytes);
        s.truncate(cut);
    }
}

/// Lifecycle state of a tracked agent thread.
#[derive(
    Clone, Copy, Debug, Default, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize,
)]
#[serde(rename_all = "snake_case")]
pub enum ThreadStatus {
    Active,
    WaitingOnYou,
    #[default]
    Idle,
    Completed,
    Failed,
    Archived,
}

/// Pull request lifecycle state.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum PrState {
    #[default]
    Open,
    Merged,
    Closed,
}

/// Aggregate CI check state for a pull request.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ChecksState {
    Passing,
    Failing,
    Pending,
    #[default]
    Unknown,
}

/// What is waiting for the owner's input or decision.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum BlockerKind {
    ApprovalRequest,
    UserInputRequest,
    SecretRequest,
    LinkRequest,
    WorkflowWait,
    AssistantQuestion,
    BoardMdWaiting,
}

/// Kind of visual preview attached to a thread or "Waiting on you" item.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum PreviewKind {
    HtmlRender,
    Image,
}

/// Phase of a tracked workstream.
///
/// **Invariant:** `Merged != Done`. [`WorkstreamPhase::MergedAwaitingDeploy`] is
/// explicitly distinct from [`WorkstreamPhase::Done`] until live deployment and
/// post-deploy verification are complete.
#[derive(
    Clone, Copy, Debug, Default, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize,
)]
#[serde(rename_all = "snake_case")]
pub enum WorkstreamPhase {
    #[default]
    Working,
    ReadyForReview,
    MergedAwaitingDeploy,
    Blocked,
    Done,
}

impl WorkstreamPhase {
    /// Returns `true` only for [`WorkstreamPhase::Done`], never for
    /// [`WorkstreamPhase::MergedAwaitingDeploy`].
    #[must_use]
    pub const fn is_done(self) -> bool {
        matches!(self, Self::Done)
    }
}

/// Live counts of direct/nested subagents spawned under a thread.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct SubagentCounts {
    #[serde(default)]
    pub running: u32,
    #[serde(default)]
    pub completed: u32,
    #[serde(default)]
    pub failed: u32,
    #[serde(default)]
    pub total: u32,
}

/// One repository/workspace represented on a machine's Live Work Board.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardProject {
    pub project_id: String,
    pub title: String,
    pub repo_name: String,
    #[serde(default)]
    pub has_board_md: bool,
}

/// One pull request linked to a thread.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardPr {
    pub repository: String,
    pub number: u64,
    pub url: String,
    pub title: String,
    #[serde(default)]
    pub state: PrState,
    #[serde(default)]
    pub is_draft: bool,
    #[serde(default)]
    pub checks_state: ChecksState,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub review_decision: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub head_branch: Option<String>,
}

/// One structured blocker or question attached to a thread.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardBlocker {
    pub kind: BlockerKind,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub request_id: Option<String>,
    pub headline: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
    #[serde(default)]
    pub choices: Vec<String>,
    #[serde(default)]
    pub can_reply_via_cli: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workflow_run_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workflow_wait_name: Option<String>,
}

/// Reference to a local preview attachment (validated safe stem, never a raw path).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardPreviewRef {
    pub attachment_id: String,
    pub kind: PreviewKind,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mime_type: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub height: Option<u32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub sha256: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub size_bytes: Option<u64>,
}

impl BoardPreviewRef {
    /// Returns the canonical safe filename `<attachment_id>.<ext>` for this preview reference,
    /// or `None` if `attachment_id` fails [`is_valid_attachment_id`].
    #[must_use]
    pub fn filename(&self) -> Option<String> {
        if !is_valid_attachment_id(&self.attachment_id) {
            return None;
        }
        let ext = match self.kind {
            PreviewKind::HtmlRender => "html",
            PreviewKind::Image => match self
                .mime_type
                .as_deref()
                .map(str::trim)
                .map(str::to_ascii_lowercase)
                .as_deref()
            {
                Some("image/jpeg" | "image/jpg") => "jpg",
                Some("image/webp") => "webp",
                _ => "png",
            },
        };
        Some(format!("{}.{ext}", self.attachment_id))
    }

    /// Validates `attachment_id`, optional `sha256` digest format, and string bounds.
    ///
    /// # Errors
    /// [`BoardValidationError::InvalidId`] if `attachment_id` fails [`is_valid_attachment_id`]
    /// or `sha256` is not 64 ASCII hex characters, or [`BoardValidationError::Oversized`] on
    /// oversized fields.
    pub fn validate(&self) -> Result<(), BoardValidationError> {
        if !is_valid_attachment_id(&self.attachment_id) {
            return Err(BoardValidationError::InvalidId {
                field: "attachment_id",
            });
        }
        check_len("preview.title", self.title.len(), MAX_HEADLINE_BYTES)?;
        if let Some(mime) = self.mime_type.as_deref() {
            check_len("preview.mime_type", mime.len(), MAX_HEADLINE_BYTES)?;
        }
        if let Some(sha) = self.sha256.as_deref()
            && !is_valid_sha256_hex(sha)
        {
            return Err(BoardValidationError::InvalidId {
                field: "preview.sha256",
            });
        }
        Ok(())
    }

    fn estimated_bytes(&self) -> usize {
        120_usize
            .saturating_add(self.attachment_id.len())
            .saturating_add(self.title.len())
            .saturating_add(opt_str_len(self.mime_type.as_deref()))
            .saturating_add(opt_str_len(self.sha256.as_deref()))
    }
}

/// One agent thread observed on a machine.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardThread {
    pub thread_id: String,
    pub project_id: String,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_thread_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub root_thread_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub relationship: Option<String>,
    #[serde(default)]
    pub status: ThreadStatus,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub branch: Option<String>,
    #[serde(default)]
    pub updated_at: String,
    #[serde(default)]
    pub unsettled: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub snoozed_until: Option<String>,
    #[serde(default)]
    pub subagent_counts: SubagentCounts,
    #[serde(default)]
    pub pull_requests: Vec<BoardPr>,
    #[serde(default)]
    pub blockers: Vec<BoardBlocker>,
    #[serde(default)]
    pub previews: Vec<BoardPreviewRef>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_assistant_snippet: Option<String>,
    #[serde(default)]
    pub is_coordinator: bool,
}

/// Unified "Needs you" card aggregating T3 blockers, workflow waits, classified
/// assistant questions, and `.t3-project/board.md` waiting items.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardNeedItem {
    pub id: String,
    pub machine_id: String,
    pub machine_name: String,
    pub project_title: String,
    pub thread_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub environment_id: Option<String>,
    pub headline: String,
    #[serde(default)]
    pub context_snippet: String,
    pub kind: BlockerKind,
    #[serde(default)]
    pub choices: Vec<String>,
    #[serde(default)]
    pub can_reply_via_cli: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workflow_run_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workflow_wait_name: Option<String>,
    #[serde(default)]
    pub previews: Vec<BoardPreviewRef>,
    #[serde(default)]
    pub updated_at: String,
    #[serde(default)]
    pub source_priority: u8,
}

/// One tracked workstream row (from `.t3-project/board.md` or synthesized thread state).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardWorkstream {
    pub id: String,
    #[serde(default)]
    pub project_id: String,
    pub title: String,
    pub phase: WorkstreamPhase,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub owned_paths: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub branch: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub thread_ref: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pr_number: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pr_url: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub verification: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub review_status: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub notes: Option<String>,
}

/// One recently completed workstream item (strictly verified Done, not merely merged).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardDoneItem {
    pub id: String,
    #[serde(default)]
    pub project_id: String,
    pub title: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pr_or_commit: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pr_number: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pr_url: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub notes: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<String>,
}

/// Snapshot reported by one paired machine to the hub's Live Work Board store.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct MachineBoardReport {
    pub schema_version: u32,
    pub machine_id: String,
    pub machine_name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub environment_id: Option<String>,
    pub collected_at: u64,
    #[serde(default)]
    pub remote_actions_enabled: bool,
    #[serde(default)]
    pub projects: Vec<BoardProject>,
    #[serde(default)]
    pub threads: Vec<BoardThread>,
    #[serde(default)]
    pub waiting_on_you: Vec<BoardNeedItem>,
    #[serde(default)]
    pub workstreams: Vec<BoardWorkstream>,
    #[serde(default)]
    pub recent_done: Vec<BoardDoneItem>,
}

impl MachineBoardReport {
    /// Returns `true` when every semantic field matches `other`, ignoring `collected_at`.
    #[must_use]
    pub fn content_eq(&self, other: &Self) -> bool {
        self.schema_version == other.schema_version
            && self.machine_id == other.machine_id
            && self.machine_name == other.machine_name
            && self.environment_id == other.environment_id
            && self.remote_actions_enabled == other.remote_actions_enabled
            && self.projects == other.projects
            && self.threads == other.threads
            && self.waiting_on_you == other.waiting_on_you
            && self.workstreams == other.workstreams
            && self.recent_done == other.recent_done
    }

    /// Pure, deterministic byte-budget estimate of this report's serialized JSON footprint.
    ///
    /// Keeps `mixtape-core` free of `serde_json` while ensuring reports stay strictly within
    /// [`MAX_REPORT_BYTES`].
    #[must_use]
    pub fn estimated_bytes(&self) -> usize {
        let mut total = 128_usize
            .saturating_add(self.machine_id.len())
            .saturating_add(self.machine_name.len())
            .saturating_add(opt_str_len(self.environment_id.as_deref()));

        for project in &self.projects {
            total = total.saturating_add(
                64_usize
                    .saturating_add(project.project_id.len())
                    .saturating_add(project.title.len())
                    .saturating_add(project.repo_name.len()),
            );
        }
        for thread in &self.threads {
            total = total.saturating_add(estimate_thread_bytes(thread));
        }
        for need in &self.waiting_on_you {
            total = total.saturating_add(estimate_need_bytes(need));
        }
        for ws in &self.workstreams {
            total = total.saturating_add(estimate_workstream_bytes(ws));
        }
        for done in &self.recent_done {
            total = total.saturating_add(estimate_done_bytes(done));
        }
        total
    }

    /// Validates the report's schema version, identifiers, relationships, URLs, string
    /// lengths, list cardinalities, and aggregate [`MAX_REPORT_BYTES`] budget.
    ///
    /// # Errors
    /// Returns [`BoardValidationError`] on any unsupported schema version, malformed ID,
    /// unsafe URL, invalid relationship, or exceeded cardinality/byte bound.
    pub fn validate(&self) -> Result<(), BoardValidationError> {
        self.validate_envelope()?;
        check_len("machine_name", self.machine_name.len(), MAX_HEADLINE_BYTES)?;
        check_len("projects", self.projects.len(), MAX_PROJECTS)?;
        check_len("threads", self.threads.len(), MAX_THREADS)?;
        check_len("waiting_on_you", self.waiting_on_you.len(), MAX_NEEDS)?;
        check_len("workstreams", self.workstreams.len(), MAX_WORKSTREAMS)?;
        check_len("recent_done", self.recent_done.len(), MAX_RECENT_DONE)?;

        for project in &self.projects {
            validate_project(project)?;
        }
        for thread in &self.threads {
            validate_thread(thread)?;
        }
        for need in &self.waiting_on_you {
            validate_need(need, &self.machine_id)?;
        }
        for ws in &self.workstreams {
            validate_workstream(ws)?;
        }
        for done in &self.recent_done {
            validate_done_item(done)?;
        }
        check_len("report", self.estimated_bytes(), MAX_REPORT_BYTES)?;
        Ok(())
    }

    /// Validates the outer report envelope (`schema_version`, `machine_id`,
    /// `environment_id`).
    ///
    /// # Errors
    /// Returns [`BoardValidationError`] if the envelope fields are invalid.
    pub fn validate_envelope(&self) -> Result<(), BoardValidationError> {
        if self.schema_version != BOARD_SCHEMA_VERSION {
            return Err(BoardValidationError::UnsupportedSchemaVersion(
                self.schema_version,
            ));
        }
        if !is_valid_machine_id(&self.machine_id) {
            return Err(BoardValidationError::InvalidId {
                field: "machine_id",
            });
        }
        if let Some(env_id) = self.environment_id.as_deref()
            && !is_valid_t3_id(env_id)
        {
            return Err(BoardValidationError::InvalidId {
                field: "environment_id",
            });
        }
        Ok(())
    }
}

fn opt_str_len(val: Option<&str>) -> usize {
    val.map_or(0, str::len)
}

fn estimate_pr_bytes(pr: &BoardPr) -> usize {
    160_usize
        .saturating_add(pr.repository.len())
        .saturating_add(pr.url.len())
        .saturating_add(pr.title.len())
        .saturating_add(opt_str_len(pr.review_decision.as_deref()))
        .saturating_add(opt_str_len(pr.head_branch.as_deref()))
}

fn estimate_blocker_bytes(blocker: &BoardBlocker) -> usize {
    let mut total = 140_usize
        .saturating_add(opt_str_len(blocker.request_id.as_deref()))
        .saturating_add(blocker.headline.len())
        .saturating_add(opt_str_len(blocker.detail.as_deref()))
        .saturating_add(opt_str_len(blocker.workflow_run_id.as_deref()))
        .saturating_add(opt_str_len(blocker.workflow_wait_name.as_deref()));
    for choice in &blocker.choices {
        total = total.saturating_add(choice.len().saturating_add(4));
    }
    total
}

fn estimate_thread_bytes(thread: &BoardThread) -> usize {
    let mut total = 220_usize
        .saturating_add(thread.thread_id.len())
        .saturating_add(thread.project_id.len())
        .saturating_add(thread.title.len())
        .saturating_add(opt_str_len(thread.parent_thread_id.as_deref()))
        .saturating_add(opt_str_len(thread.root_thread_id.as_deref()))
        .saturating_add(opt_str_len(thread.relationship.as_deref()))
        .saturating_add(opt_str_len(thread.branch.as_deref()))
        .saturating_add(thread.updated_at.len())
        .saturating_add(opt_str_len(thread.snoozed_until.as_deref()))
        .saturating_add(opt_str_len(thread.last_assistant_snippet.as_deref()));
    for pr in &thread.pull_requests {
        total = total.saturating_add(estimate_pr_bytes(pr));
    }
    for blocker in &thread.blockers {
        total = total.saturating_add(estimate_blocker_bytes(blocker));
    }
    for preview in &thread.previews {
        total = total.saturating_add(preview.estimated_bytes());
    }
    total
}

fn estimate_need_bytes(need: &BoardNeedItem) -> usize {
    let mut total = 240_usize
        .saturating_add(need.id.len())
        .saturating_add(need.machine_id.len())
        .saturating_add(need.machine_name.len())
        .saturating_add(need.project_title.len())
        .saturating_add(need.thread_id.len())
        .saturating_add(opt_str_len(need.environment_id.as_deref()))
        .saturating_add(need.headline.len())
        .saturating_add(need.context_snippet.len())
        .saturating_add(opt_str_len(need.workflow_run_id.as_deref()))
        .saturating_add(opt_str_len(need.workflow_wait_name.as_deref()))
        .saturating_add(need.updated_at.len());
    for choice in &need.choices {
        total = total.saturating_add(choice.len().saturating_add(4));
    }
    for preview in &need.previews {
        total = total.saturating_add(preview.estimated_bytes());
    }
    total
}

fn estimate_workstream_bytes(ws: &BoardWorkstream) -> usize {
    180_usize
        .saturating_add(ws.id.len())
        .saturating_add(ws.project_id.len())
        .saturating_add(ws.title.len())
        .saturating_add(opt_str_len(ws.owned_paths.as_deref()))
        .saturating_add(opt_str_len(ws.branch.as_deref()))
        .saturating_add(opt_str_len(ws.thread_ref.as_deref()))
        .saturating_add(opt_str_len(ws.pr_url.as_deref()))
        .saturating_add(opt_str_len(ws.verification.as_deref()))
        .saturating_add(opt_str_len(ws.review_status.as_deref()))
        .saturating_add(opt_str_len(ws.notes.as_deref()))
}

fn estimate_done_bytes(done: &BoardDoneItem) -> usize {
    140_usize
        .saturating_add(done.id.len())
        .saturating_add(done.project_id.len())
        .saturating_add(done.title.len())
        .saturating_add(opt_str_len(done.pr_or_commit.as_deref()))
        .saturating_add(opt_str_len(done.pr_url.as_deref()))
        .saturating_add(opt_str_len(done.notes.as_deref()))
        .saturating_add(opt_str_len(done.completed_at.as_deref()))
}

fn check_len(field: &'static str, len: usize, max: usize) -> Result<(), BoardValidationError> {
    if len > max {
        return Err(BoardValidationError::Oversized { field, len, max });
    }
    Ok(())
}

fn check_opt_len(
    field: &'static str,
    val: Option<&str>,
    max: usize,
) -> Result<(), BoardValidationError> {
    if let Some(s) = val {
        check_len(field, s.len(), max)?;
    }
    Ok(())
}

fn validate_opt_t3_id(field: &'static str, val: Option<&str>) -> Result<(), BoardValidationError> {
    if let Some(id) = val
        && !is_valid_t3_id(id)
    {
        return Err(BoardValidationError::InvalidId { field });
    }
    Ok(())
}

fn validate_project(project: &BoardProject) -> Result<(), BoardValidationError> {
    check_len(
        "project.project_id",
        project.project_id.len(),
        MAX_HEADLINE_BYTES,
    )?;
    check_len("project.title", project.title.len(), MAX_HEADLINE_BYTES)?;
    check_len(
        "project.repo_name",
        project.repo_name.len(),
        MAX_HEADLINE_BYTES,
    )?;
    Ok(())
}

fn validate_pr(pr: &BoardPr) -> Result<(), BoardValidationError> {
    check_len(
        "pull_requests.repository",
        pr.repository.len(),
        MAX_HEADLINE_BYTES,
    )?;
    if !pr.url.is_empty() && !is_safe_http_url(&pr.url) {
        return Err(BoardValidationError::InvalidUrl {
            field: "pull_requests.url",
        });
    }
    check_len("pull_requests.title", pr.title.len(), MAX_HEADLINE_BYTES)?;
    check_opt_len(
        "pull_requests.review_decision",
        pr.review_decision.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    check_opt_len(
        "pull_requests.head_branch",
        pr.head_branch.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    Ok(())
}

fn validate_blocker(blocker: &BoardBlocker) -> Result<(), BoardValidationError> {
    validate_opt_t3_id("blocker.request_id", blocker.request_id.as_deref())?;
    validate_opt_t3_id(
        "blocker.workflow_run_id",
        blocker.workflow_run_id.as_deref(),
    )?;
    validate_opt_t3_id(
        "blocker.workflow_wait_name",
        blocker.workflow_wait_name.as_deref(),
    )?;
    check_len("blocker.choices", blocker.choices.len(), MAX_CHOICES)?;
    for choice in &blocker.choices {
        check_len("blocker.choices.item", choice.len(), MAX_CHOICE_BYTES)?;
    }
    check_len(
        "blocker.headline",
        blocker.headline.len(),
        MAX_HEADLINE_BYTES,
    )?;
    check_opt_len(
        "blocker.detail",
        blocker.detail.as_deref(),
        MAX_SNIPPET_BYTES,
    )?;
    Ok(())
}

fn validate_thread(thread: &BoardThread) -> Result<(), BoardValidationError> {
    if !is_valid_t3_id(&thread.thread_id) {
        return Err(BoardValidationError::InvalidId { field: "thread_id" });
    }
    check_len(
        "thread.project_id",
        thread.project_id.len(),
        MAX_HEADLINE_BYTES,
    )?;
    check_len("thread.title", thread.title.len(), MAX_HEADLINE_BYTES)?;
    validate_opt_t3_id("parent_thread_id", thread.parent_thread_id.as_deref())?;
    validate_opt_t3_id("root_thread_id", thread.root_thread_id.as_deref())?;
    if let Some(rel) = thread.relationship.as_deref()
        && rel != "subagent"
        && rel != "fork"
    {
        return Err(BoardValidationError::InvalidRelationship(rel.to_owned()));
    }
    check_opt_len(
        "thread.branch",
        thread.branch.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    check_len(
        "thread.updated_at",
        thread.updated_at.len(),
        MAX_HEADLINE_BYTES,
    )?;
    check_opt_len(
        "thread.snoozed_until",
        thread.snoozed_until.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    check_len(
        "thread.pull_requests",
        thread.pull_requests.len(),
        MAX_PRS_PER_THREAD,
    )?;
    for pr in &thread.pull_requests {
        validate_pr(pr)?;
    }
    check_len(
        "thread.blockers",
        thread.blockers.len(),
        MAX_BLOCKERS_PER_THREAD,
    )?;
    for blocker in &thread.blockers {
        validate_blocker(blocker)?;
    }
    check_len(
        "thread.previews",
        thread.previews.len(),
        MAX_PREVIEWS_PER_ITEM,
    )?;
    for preview in &thread.previews {
        preview.validate()?;
    }
    check_opt_len(
        "thread.last_assistant_snippet",
        thread.last_assistant_snippet.as_deref(),
        MAX_SNIPPET_BYTES,
    )?;
    Ok(())
}

fn validate_need(
    need: &BoardNeedItem,
    report_machine_id: &str,
) -> Result<(), BoardValidationError> {
    check_len("waiting_on_you.id", need.id.len(), MAX_HEADLINE_BYTES)?;
    if !is_valid_machine_id(&need.machine_id) || need.machine_id != report_machine_id {
        return Err(BoardValidationError::InvalidId {
            field: "waiting_on_you.machine_id",
        });
    }
    check_len(
        "waiting_on_you.machine_name",
        need.machine_name.len(),
        MAX_HEADLINE_BYTES,
    )?;
    check_len(
        "waiting_on_you.project_title",
        need.project_title.len(),
        MAX_HEADLINE_BYTES,
    )?;
    if need.kind == BlockerKind::BoardMdWaiting {
        if !need.thread_id.is_empty() && !is_valid_t3_id(&need.thread_id) {
            return Err(BoardValidationError::InvalidId {
                field: "waiting_on_you.thread_id",
            });
        }
        if need.can_reply_via_cli && !is_valid_t3_id(&need.thread_id) {
            return Err(BoardValidationError::InvalidId {
                field: "waiting_on_you.thread_id",
            });
        }
    } else if !is_valid_t3_id(&need.thread_id) {
        return Err(BoardValidationError::InvalidId {
            field: "waiting_on_you.thread_id",
        });
    }
    validate_opt_t3_id(
        "waiting_on_you.environment_id",
        need.environment_id.as_deref(),
    )?;
    validate_opt_t3_id(
        "waiting_on_you.workflow_run_id",
        need.workflow_run_id.as_deref(),
    )?;
    validate_opt_t3_id(
        "waiting_on_you.workflow_wait_name",
        need.workflow_wait_name.as_deref(),
    )?;
    check_len("waiting_on_you.choices", need.choices.len(), MAX_CHOICES)?;
    for choice in &need.choices {
        check_len(
            "waiting_on_you.choices.item",
            choice.len(),
            MAX_CHOICE_BYTES,
        )?;
    }
    check_len(
        "waiting_on_you.previews",
        need.previews.len(),
        MAX_PREVIEWS_PER_ITEM,
    )?;
    for preview in &need.previews {
        preview.validate()?;
    }
    check_len(
        "waiting_on_you.headline",
        need.headline.len(),
        MAX_HEADLINE_BYTES,
    )?;
    check_len(
        "waiting_on_you.context_snippet",
        need.context_snippet.len(),
        MAX_SNIPPET_BYTES,
    )?;
    check_len(
        "waiting_on_you.updated_at",
        need.updated_at.len(),
        MAX_HEADLINE_BYTES,
    )?;
    Ok(())
}

fn validate_workstream(ws: &BoardWorkstream) -> Result<(), BoardValidationError> {
    check_len("workstreams.id", ws.id.len(), MAX_HEADLINE_BYTES)?;
    check_len(
        "workstreams.project_id",
        ws.project_id.len(),
        MAX_HEADLINE_BYTES,
    )?;
    check_len("workstreams.title", ws.title.len(), MAX_HEADLINE_BYTES)?;
    check_opt_len(
        "workstreams.owned_paths",
        ws.owned_paths.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    check_opt_len(
        "workstreams.branch",
        ws.branch.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    check_opt_len(
        "workstreams.thread_ref",
        ws.thread_ref.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    if let Some(url) = ws.pr_url.as_deref()
        && !is_safe_http_url(url)
    {
        return Err(BoardValidationError::InvalidUrl {
            field: "workstreams.pr_url",
        });
    }
    check_opt_len(
        "workstreams.verification",
        ws.verification.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    check_opt_len(
        "workstreams.review_status",
        ws.review_status.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    check_opt_len("workstreams.notes", ws.notes.as_deref(), MAX_SNIPPET_BYTES)?;
    Ok(())
}

fn validate_done_item(done: &BoardDoneItem) -> Result<(), BoardValidationError> {
    check_len("recent_done.id", done.id.len(), MAX_HEADLINE_BYTES)?;
    check_len(
        "recent_done.project_id",
        done.project_id.len(),
        MAX_HEADLINE_BYTES,
    )?;
    check_len("recent_done.title", done.title.len(), MAX_HEADLINE_BYTES)?;
    check_opt_len(
        "recent_done.pr_or_commit",
        done.pr_or_commit.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    if let Some(url) = done.pr_url.as_deref()
        && !is_safe_http_url(url)
    {
        return Err(BoardValidationError::InvalidUrl {
            field: "recent_done.pr_url",
        });
    }
    check_opt_len(
        "recent_done.notes",
        done.notes.as_deref(),
        MAX_SNIPPET_BYTES,
    )?;
    check_opt_len(
        "recent_done.completed_at",
        done.completed_at.as_deref(),
        MAX_HEADLINE_BYTES,
    )?;
    Ok(())
}

/// Allowlisted typed remote actions the hub may queue for a paired machine.
///
/// **Security invariant:** Never carries an arbitrary shell command or argv. Every variant
/// maps to a fixed, strictly validated T3 CLI subcommand on the target machine.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum BoardAction {
    ReplyThread {
        thread_id: String,
        message: String,
    },
    SignalWorkflow {
        run_id: String,
        wait_name: String,
        value_json: String,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        idempotency_key: Option<String>,
    },
    WithdrawWorkflow {
        run_id: String,
        wait_name: String,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        reason: Option<String>,
    },
    ResumeWorkflow {
        run_id: String,
    },
    CancelWorkflow {
        run_id: String,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        reason: Option<String>,
    },
}

impl BoardAction {
    /// Validates all identifiers, RFC 8259 JSON payloads, NUL-free text, and payload bounds
    /// for this action.
    ///
    /// # Errors
    /// Returns [`BoardValidationError`] on any malformed ID, invalid JSON, NUL byte, empty
    /// required text, or oversized payload.
    pub fn validate(&self) -> Result<(), BoardValidationError> {
        match self {
            Self::ReplyThread { thread_id, message } => {
                if !is_valid_t3_id(thread_id) {
                    return Err(BoardValidationError::InvalidId { field: "thread_id" });
                }
                if message.contains('\0') {
                    return Err(BoardValidationError::InvalidText { field: "message" });
                }
                if message.chars().all(|c| c.is_whitespace() || c.is_control()) {
                    return Err(BoardValidationError::EmptyField { field: "message" });
                }
                check_len("message", message.len(), MAX_ACTION_MESSAGE_BYTES)?;
            }
            Self::SignalWorkflow {
                run_id,
                wait_name,
                value_json,
                idempotency_key,
            } => {
                if !is_valid_t3_id(run_id) {
                    return Err(BoardValidationError::InvalidId { field: "run_id" });
                }
                if !is_valid_t3_id(wait_name) {
                    return Err(BoardValidationError::InvalidId { field: "wait_name" });
                }
                if value_json.trim().is_empty() {
                    return Err(BoardValidationError::EmptyField {
                        field: "value_json",
                    });
                }
                check_len("value_json", value_json.len(), MAX_ACTION_MESSAGE_BYTES)?;
                if !is_valid_json(value_json) {
                    return Err(BoardValidationError::InvalidJson);
                }
                validate_opt_t3_id("idempotency_key", idempotency_key.as_deref())?;
            }
            Self::WithdrawWorkflow {
                run_id,
                wait_name,
                reason,
            } => {
                if !is_valid_t3_id(run_id) {
                    return Err(BoardValidationError::InvalidId { field: "run_id" });
                }
                if !is_valid_t3_id(wait_name) {
                    return Err(BoardValidationError::InvalidId { field: "wait_name" });
                }
                if let Some(r) = reason.as_deref() {
                    validate_optional_reason(r)?;
                }
            }
            Self::ResumeWorkflow { run_id } => {
                if !is_valid_t3_id(run_id) {
                    return Err(BoardValidationError::InvalidId { field: "run_id" });
                }
            }
            Self::CancelWorkflow { run_id, reason } => {
                if !is_valid_t3_id(run_id) {
                    return Err(BoardValidationError::InvalidId { field: "run_id" });
                }
                if let Some(r) = reason.as_deref() {
                    validate_optional_reason(r)?;
                }
            }
        }
        Ok(())
    }
}

fn validate_optional_reason(reason: &str) -> Result<(), BoardValidationError> {
    if reason.contains('\0') {
        return Err(BoardValidationError::InvalidText { field: "reason" });
    }
    if reason.chars().all(|c| c.is_whitespace() || c.is_control()) {
        return Err(BoardValidationError::EmptyField { field: "reason" });
    }
    check_len("reason", reason.len(), MAX_SNIPPET_BYTES)
}

/// A hub-queued, bounded-TTL action targeted at one specific machine.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardActionRequest {
    pub id: String,
    pub target_machine_id: String,
    pub action: BoardAction,
    pub created_at: u64,
    pub expires_at: u64,
}

impl BoardActionRequest {
    /// Validates the request envelope, TTL, and inner [`BoardAction`].
    ///
    /// # Errors
    /// Returns [`BoardValidationError`] on any invalid field or non-positive TTL.
    pub fn validate(&self) -> Result<(), BoardValidationError> {
        if !is_valid_t3_id(&self.id) {
            return Err(BoardValidationError::InvalidId { field: "id" });
        }
        if !is_valid_machine_id(&self.target_machine_id) {
            return Err(BoardValidationError::InvalidId {
                field: "target_machine_id",
            });
        }
        if self.expires_at <= self.created_at {
            return Err(BoardValidationError::InvalidExpiry);
        }
        self.action.validate()
    }
}

/// Execution outcome reported back by the target machine after claiming a
/// [`BoardActionRequest`].
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoardActionResult {
    pub id: String,
    pub ok: bool,
    pub message: String,
    pub finished_at: u64,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn t3_id_validator_rejects_traversal_flags_and_control_chars() {
        for good in [
            "4237daf0-6ee9-41c7-ae22-0f9c82f8d2c9",
            "proj_alpha.1",
            "wait:approval-1",
            "T-109a",
        ] {
            assert!(is_valid_t3_id(good), "should accept {good:?}");
        }
        let too_long = "a".repeat(MAX_T3_ID_BYTES + 1);
        for bad in [
            "",
            ".",
            "..",
            ".hidden",
            "-flag",
            "--help",
            "--exec",
            "a/b",
            "a\\b",
            "a..b",
            "has space",
            "has\ttab",
            "has\nnewline",
            "has\0nul",
            "$(id)",
            "`whoami`",
            "a;b",
            "a|b",
            "a&b",
            "a$HOME",
            "a?b#c",
            "a%2fb",
            "a\u{200B}b",
            "a\u{202E}b",
            "\u{200B}",
            "\u{202E}",
            too_long.as_str(),
        ] {
            assert!(!is_valid_t3_id(bad), "should reject {bad:?}");
        }
    }

    #[test]
    fn attachment_id_validator_accepts_safe_stems_only() {
        for good in ["att_01", "preview-abc-123", "A1_b2"] {
            assert!(is_valid_attachment_id(good), "should accept {good:?}");
        }
        let too_long = "x".repeat(MAX_ATTACHMENT_ID_BYTES + 1);
        for bad in [
            "",
            "-flag",
            "--help",
            "file.png",
            "../secret",
            "a/b",
            "a\\b",
            "with space",
            "nul\0byte",
            too_long.as_str(),
        ] {
            assert!(!is_valid_attachment_id(bad), "should reject {bad:?}");
        }
    }

    #[test]
    fn json_validator_enforces_rfc_8259_and_depth_cap() {
        for valid in [
            "{}",
            "[]",
            "null",
            "true",
            "false",
            "0",
            "-0",
            "42",
            "-12.34e+5",
            "\"hello\\n\\t\\\"\\\\\\/\\b\\f\\r\\u1234\"",
            " {\"approved\": true, \"items\": [1, 2.5, null, {\"k\": \"v\"}]} ",
        ] {
            assert!(is_valid_json(valid), "should accept valid JSON: {valid:?}");
        }

        let depth_ok = format!(
            "{}{}",
            "[".repeat(MAX_JSON_DEPTH),
            "]".repeat(MAX_JSON_DEPTH)
        );
        assert!(is_valid_json(&depth_ok));

        let depth_too_deep = format!(
            "{}{}",
            "[".repeat(MAX_JSON_DEPTH + 1),
            "]".repeat(MAX_JSON_DEPTH + 1)
        );
        let obj_too_deep = format!(
            "{}1{}",
            "{\"a\":".repeat(MAX_JSON_DEPTH + 1),
            "}".repeat(MAX_JSON_DEPTH + 1)
        );
        for invalid in [
            "",
            "   ",
            "not json",
            "{{{",
            "--flag",
            "{\"a\":1} trailing",
            "[1, 2,]",
            "{\"a\": 1,}",
            "01",
            "-01",
            ".5",
            "1.",
            "1e",
            "\"unescaped\nnewline\"",
            "\"unescaped\0nul\"",
            "\"bad\\x41escape\"",
            "\"short\\u123\"",
            "\"unterminated",
            "tru",
            depth_too_deep.as_str(),
            obj_too_deep.as_str(),
        ] {
            assert!(
                !is_valid_json(invalid),
                "should reject invalid JSON: {invalid:?}"
            );
        }
    }

    #[test]
    fn action_validation_enforces_json_and_rejects_nul_and_empty_reasons() {
        for bad_json in [
            "not json",
            "{{{",
            "--flag",
            "{\"ok\":true} garbage",
            "\"bad\nctrl\"",
            "\"bad\0nul\"",
        ] {
            let act = BoardAction::SignalWorkflow {
                run_id: "run-1".into(),
                wait_name: "approval".into(),
                value_json: bad_json.into(),
                idempotency_key: None,
            };
            assert_eq!(
                act.validate(),
                Err(BoardValidationError::InvalidJson),
                "case {bad_json:?}"
            );
        }

        let valid_signal = BoardAction::SignalWorkflow {
            run_id: "run-1".into(),
            wait_name: "approval".into(),
            value_json: "{\"approved\":true}".into(),
            idempotency_key: Some("idem-1".into()),
        };
        assert_eq!(valid_signal.validate(), Ok(()));

        assert_eq!(
            BoardAction::ReplyThread {
                thread_id: "t-1".into(),
                message: "hello\0world".into(),
            }
            .validate(),
            Err(BoardValidationError::InvalidText { field: "message" })
        );
        assert_eq!(
            BoardAction::ReplyThread {
                thread_id: "t-1".into(),
                message: "\x07\x1b".into(),
            }
            .validate(),
            Err(BoardValidationError::EmptyField { field: "message" })
        );

        for make in [
            |r: String| BoardAction::WithdrawWorkflow {
                run_id: "run-1".into(),
                wait_name: "w1".into(),
                reason: Some(r),
            },
            |r: String| BoardAction::CancelWorkflow {
                run_id: "run-1".into(),
                reason: Some(r),
            },
        ] {
            assert_eq!(
                make("bad\0reason".into()).validate(),
                Err(BoardValidationError::InvalidText { field: "reason" })
            );
            assert_eq!(
                make("   ".into()).validate(),
                Err(BoardValidationError::EmptyField { field: "reason" })
            );
            assert_eq!(
                make("\x07\x1b".into()).validate(),
                Err(BoardValidationError::EmptyField { field: "reason" })
            );
            assert_eq!(make("User requested stop".into()).validate(), Ok(()));
        }
    }

    #[test]
    fn report_validate_checks_need_machine_id_string_bounds_and_byte_budget() {
        let mut report = MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id: "laptop".into(),
            machine_name: "Laptop".into(),
            collected_at: 100,
            waiting_on_you: vec![BoardNeedItem {
                id: "n-1".into(),
                machine_id: "other-machine".into(),
                machine_name: "Other".into(),
                project_title: "Mixtape".into(),
                thread_id: "t-1".into(),
                environment_id: None,
                headline: "Confirm?".into(),
                context_snippet: String::new(),
                kind: BlockerKind::AssistantQuestion,
                choices: vec![],
                can_reply_via_cli: true,
                workflow_run_id: None,
                workflow_wait_name: None,
                previews: vec![],
                updated_at: String::new(),
                source_priority: 30,
            }],
            ..MachineBoardReport::default()
        };
        assert_eq!(
            report.validate(),
            Err(BoardValidationError::InvalidId {
                field: "waiting_on_you.machine_id"
            })
        );

        report.waiting_on_you[0].machine_id = "laptop".into();
        report.validate().unwrap();

        // Standalone string-length bound check on project title.
        report.projects.push(BoardProject {
            project_id: "p1".into(),
            title: "x".repeat(MAX_HEADLINE_BYTES + 1),
            repo_name: "repo".into(),
            has_board_md: false,
        });
        assert!(matches!(
            report.validate(),
            Err(BoardValidationError::Oversized {
                field: "project.title",
                ..
            })
        ));
        report.projects.clear();

        // Aggregate report byte budget enforcement (> MAX_REPORT_BYTES).
        let big_blocker = BoardBlocker {
            kind: BlockerKind::AssistantQuestion,
            request_id: None,
            headline: "h".repeat(MAX_HEADLINE_BYTES),
            detail: Some("d".repeat(MAX_SNIPPET_BYTES)),
            choices: (0..MAX_CHOICES)
                .map(|_| "c".repeat(MAX_CHOICE_BYTES))
                .collect(),
            can_reply_via_cli: true,
            workflow_run_id: None,
            workflow_wait_name: None,
        };
        let oversized_report = MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id: "laptop".into(),
            machine_name: "Laptop".into(),
            collected_at: 100,
            threads: (0..32)
                .map(|i| BoardThread {
                    thread_id: format!("t-{i}"),
                    project_id: "p1".into(),
                    title: "Thread".into(),
                    blockers: vec![big_blocker.clone(); MAX_BLOCKERS_PER_THREAD],
                    ..BoardThread::default()
                })
                .collect(),
            ..MachineBoardReport::default()
        };
        assert!(oversized_report.estimated_bytes() > MAX_REPORT_BYTES);
        assert!(matches!(
            oversized_report.validate(),
            Err(BoardValidationError::Oversized {
                field: "report",
                ..
            })
        ));
    }

    #[test]
    fn merged_is_never_done() {
        assert!(!WorkstreamPhase::MergedAwaitingDeploy.is_done());
        assert!(!WorkstreamPhase::ReadyForReview.is_done());
        assert!(!WorkstreamPhase::Working.is_done());
        assert!(!WorkstreamPhase::Blocked.is_done());
        assert!(WorkstreamPhase::Done.is_done());
    }

    #[test]
    fn action_validation_rejects_bad_ids_and_oversized_messages() {
        let bad_flag = BoardActionRequest {
            id: "act-1".into(),
            target_machine_id: "laptop".into(),
            action: BoardAction::ReplyThread {
                thread_id: "--dangerous".into(),
                message: "ok".into(),
            },
            created_at: 100,
            expires_at: 200,
        };
        assert_eq!(
            bad_flag.validate(),
            Err(BoardValidationError::InvalidId { field: "thread_id" })
        );

        let bad_ttl = BoardActionRequest {
            id: "act-2".into(),
            target_machine_id: "laptop".into(),
            action: BoardAction::ResumeWorkflow {
                run_id: "run-1".into(),
            },
            created_at: 200,
            expires_at: 200,
        };
        assert_eq!(bad_ttl.validate(), Err(BoardValidationError::InvalidExpiry));

        let oversized = BoardAction::ReplyThread {
            thread_id: "t-1".into(),
            message: "x".repeat(MAX_ACTION_MESSAGE_BYTES + 1),
        };
        assert!(matches!(
            oversized.validate(),
            Err(BoardValidationError::Oversized {
                field: "message",
                ..
            })
        ));
    }

    #[test]
    fn truncate_utf8_respects_multibyte_boundaries() {
        let s = "hello 🚀 world";
        let cut = truncate_utf8(s, 8);
        assert_eq!(cut, "hello ");
        assert!(cut.len() <= 8);
    }

    #[test]
    fn roundtrip_json_preserves_report_and_actions() {
        let report = MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id: "studio".into(),
            machine_name: "Studio".into(),
            environment_id: Some("env-123".into()),
            collected_at: 1_700_000_000,
            projects: vec![BoardProject {
                project_id: "p1".into(),
                title: "Mixtape".into(),
                repo_name: "mixtape".into(),
                has_board_md: true,
            }],
            threads: vec![BoardThread {
                thread_id: "t-1".into(),
                project_id: "p1".into(),
                title: "Work Board".into(),
                relationship: Some("subagent".into()),
                status: ThreadStatus::WaitingOnYou,
                pull_requests: vec![BoardPr {
                    repository: "n0mahd/mixtape".into(),
                    number: 135,
                    url: "https://github.com/n0mahd/mixtape/pull/135".into(),
                    title: "feat: board core".into(),
                    state: PrState::Open,
                    is_draft: true,
                    checks_state: ChecksState::Passing,
                    review_decision: None,
                    head_branch: Some("feat/work-board-core-and-fs".into()),
                }],
                previews: vec![BoardPreviewRef {
                    attachment_id: "att_01".into(),
                    kind: PreviewKind::HtmlRender,
                    title: "Preview".into(),
                    mime_type: Some("text/html".into()),
                    height: Some(320),
                    sha256: None,
                    size_bytes: Some(1024),
                }],
                ..BoardThread::default()
            }],
            ..MachineBoardReport::default()
        };
        report.validate().unwrap();
        let json = serde_json::to_string(&report).unwrap();
        let back: MachineBoardReport = serde_json::from_str(&json).unwrap();
        assert_eq!(back, report);
    }
}
