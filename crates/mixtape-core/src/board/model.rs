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
/// Maximum recent action results retained in memory by a [`super::port::BoardStore`].
pub const MAX_RECENT_RESULTS: usize = 128;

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
}

/// Strict validator for T3 identifiers (`thread_id`, `environment_id`, `run_id`,
/// `wait_name`, `request_id`, action IDs).
///
/// Fails closed so values passed into CLI arguments or lookups can never be interpreted
/// as flags (`-...`), path traversals (`..`, `/`, `\`), or control/whitespace sequences.
#[must_use]
pub fn is_valid_t3_id(id: &str) -> bool {
    !id.is_empty()
        && id.len() <= MAX_T3_ID_BYTES
        && id != "."
        && !id.starts_with('-')
        && !id.contains('/')
        && !id.contains('\\')
        && !id.contains("..")
        && !id.chars().any(|c| c.is_whitespace() || c.is_control())
}

/// Strict validator for preview attachment stems (`BoardPreviewRef::attachment_id`).
///
/// Allows only 1..=128 ASCII alphanumeric, `-`, or `_` characters — no dots, slashes,
/// `..`, whitespace, or control bytes.
#[must_use]
pub fn is_valid_attachment_id(id: &str) -> bool {
    !id.is_empty()
        && id.len() <= MAX_ATTACHMENT_ID_BYTES
        && id
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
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
    /// Validates that `attachment_id` is a safe stem.
    ///
    /// # Errors
    /// [`BoardValidationError::InvalidId`] if `attachment_id` fails [`is_valid_attachment_id`].
    pub fn validate(&self) -> Result<(), BoardValidationError> {
        if !is_valid_attachment_id(&self.attachment_id) {
            return Err(BoardValidationError::InvalidId {
                field: "attachment_id",
            });
        }
        Ok(())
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
            && self.projects == other.projects
            && self.threads == other.threads
            && self.waiting_on_you == other.waiting_on_you
            && self.workstreams == other.workstreams
            && self.recent_done == other.recent_done
    }

    /// Validates the report's schema version, identifiers, relationships, URLs, and bounds.
    ///
    /// # Errors
    /// Returns [`BoardValidationError`] on any unsupported schema version, malformed ID,
    /// unsafe URL, invalid relationship, or exceeded cardinality/byte bound.
    pub fn validate(&self) -> Result<(), BoardValidationError> {
        self.validate_envelope()?;
        check_len("projects", self.projects.len(), MAX_PROJECTS)?;
        check_len("threads", self.threads.len(), MAX_THREADS)?;
        check_len("waiting_on_you", self.waiting_on_you.len(), MAX_NEEDS)?;
        check_len("workstreams", self.workstreams.len(), MAX_WORKSTREAMS)?;
        check_len("recent_done", self.recent_done.len(), MAX_RECENT_DONE)?;

        for thread in &self.threads {
            validate_thread(thread)?;
        }
        for need in &self.waiting_on_you {
            validate_need(need)?;
        }
        for ws in &self.workstreams {
            if let Some(url) = ws.pr_url.as_deref()
                && !is_safe_http_url(url)
            {
                return Err(BoardValidationError::InvalidUrl {
                    field: "workstreams.pr_url",
                });
            }
        }
        for done in &self.recent_done {
            if let Some(url) = done.pr_url.as_deref()
                && !is_safe_http_url(url)
            {
                return Err(BoardValidationError::InvalidUrl {
                    field: "recent_done.pr_url",
                });
            }
        }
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

fn check_len(field: &'static str, len: usize, max: usize) -> Result<(), BoardValidationError> {
    if len > max {
        return Err(BoardValidationError::Oversized { field, len, max });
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
    check_len(
        "blocker.headline",
        blocker.headline.len(),
        MAX_HEADLINE_BYTES,
    )?;
    if let Some(detail) = blocker.detail.as_deref() {
        check_len("blocker.detail", detail.len(), MAX_SNIPPET_BYTES)?;
    }
    Ok(())
}

fn validate_thread(thread: &BoardThread) -> Result<(), BoardValidationError> {
    if !is_valid_t3_id(&thread.thread_id) {
        return Err(BoardValidationError::InvalidId { field: "thread_id" });
    }
    validate_opt_t3_id("parent_thread_id", thread.parent_thread_id.as_deref())?;
    validate_opt_t3_id("root_thread_id", thread.root_thread_id.as_deref())?;
    if let Some(rel) = thread.relationship.as_deref()
        && rel != "subagent"
        && rel != "fork"
    {
        return Err(BoardValidationError::InvalidRelationship(rel.to_owned()));
    }
    check_len(
        "thread.pull_requests",
        thread.pull_requests.len(),
        MAX_PRS_PER_THREAD,
    )?;
    for pr in &thread.pull_requests {
        if !pr.url.is_empty() && !is_safe_http_url(&pr.url) {
            return Err(BoardValidationError::InvalidUrl {
                field: "pull_requests.url",
            });
        }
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
    if let Some(snippet) = thread.last_assistant_snippet.as_deref() {
        check_len(
            "thread.last_assistant_snippet",
            snippet.len(),
            MAX_SNIPPET_BYTES,
        )?;
    }
    Ok(())
}

fn validate_need(need: &BoardNeedItem) -> Result<(), BoardValidationError> {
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
    /// Validates all identifiers and payload bounds for this action.
    ///
    /// # Errors
    /// Returns [`BoardValidationError`] on any malformed ID, empty required text, or
    /// oversized payload.
    pub fn validate(&self) -> Result<(), BoardValidationError> {
        match self {
            Self::ReplyThread { thread_id, message } => {
                if !is_valid_t3_id(thread_id) {
                    return Err(BoardValidationError::InvalidId { field: "thread_id" });
                }
                if message.trim().is_empty() {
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
                    check_len("reason", r.len(), MAX_SNIPPET_BYTES)?;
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
                    check_len("reason", r.len(), MAX_SNIPPET_BYTES)?;
                }
            }
        }
        Ok(())
    }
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
            "-flag",
            "--exec",
            "a/b",
            "a\\b",
            "a..b",
            "has space",
            "has\ttab",
            "has\nnewline",
            "has\0nul",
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
