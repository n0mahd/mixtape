//! Mixtape Live Work Board pure domain model, `.t3-project/board.md` parser,
//! assistant-question classifier, secret redaction, and hexagonal [`BoardStore`] port.
//!
//! Everything in this module is pure and zero-I/O so `mixtape-core` stays free of
//! filesystem, network, and runtime dependencies.

pub mod board_md;
pub mod classify;
pub mod model;
pub mod port;
pub mod redact;
pub mod wire;

pub use board_md::{ParsedBoardMd, WaitingOnYouItem, parse_board_md};
pub use classify::{
    AssistantQuestion, classify_assistant_turn, is_actively_snoozed, is_thread_settled,
    is_thread_unsettled, needs_you_priority, thread_is_question_candidate, unix_secs_to_iso8601,
};
pub use model::{
    BOARD_SCHEMA_VERSION, BlockerKind, BoardAction, BoardActionRequest, BoardActionResult,
    BoardBlocker, BoardDoneItem, BoardNeedItem, BoardPr, BoardPreviewRef, BoardProject,
    BoardThread, BoardValidationError, BoardWorkstream, ChecksState, MAX_ACTION_MESSAGE_BYTES,
    MAX_ATTACHMENT_ID_BYTES, MAX_BLOCKERS_PER_THREAD, MAX_CHOICE_BYTES, MAX_CHOICES,
    MAX_CLAIMED_ACTIONS_PER_MACHINE, MAX_HEADLINE_BYTES, MAX_JSON_DEPTH, MAX_NEEDS,
    MAX_PENDING_ACTIONS_PER_MACHINE, MAX_PREVIEWS_PER_ITEM, MAX_PROJECTS, MAX_PRS_PER_THREAD,
    MAX_RECENT_DONE, MAX_RECENT_RESULTS, MAX_REPORT_BYTES, MAX_SNIPPET_BYTES, MAX_T3_ID_BYTES,
    MAX_THREADS, MAX_WORKSTREAMS, MachineBoardReport, PrState, PreviewKind, SubagentCounts,
    ThreadStatus, WorkstreamPhase, is_safe_http_url, is_valid_attachment_id, is_valid_json,
    is_valid_machine_id, is_valid_sha256_hex, is_valid_t3_id, parse_preview_filename,
    sanitize_machine_slug, truncate_string_utf8, truncate_utf8, validate_board_report,
};
pub use port::{BoardStore, BoardStoreError, MemoryBoardStore};
pub use redact::redact_text;
pub use wire::{
    BoardActionEnqueueRequest, BoardActionEnqueueResponse, BoardAdminSnapshot, BoardMachineSummary,
    BoardReportResponse,
};
