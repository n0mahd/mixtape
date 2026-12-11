//! Deterministic, zero-regex parser for `.t3-project/board.md` files.

use serde::{Deserialize, Serialize};

use super::model::{
    BoardDoneItem, BoardWorkstream, MAX_CHOICE_BYTES, MAX_CHOICES, MAX_HEADLINE_BYTES, MAX_NEEDS,
    MAX_RECENT_DONE, MAX_SNIPPET_BYTES, MAX_WORKSTREAMS, WorkstreamPhase, is_safe_http_url,
    truncate_string_utf8,
};
use super::redact::{redact_and_cap, redact_opt_and_cap, sanitize_done_item, sanitize_workstream};

/// One bullet item parsed from a `## Waiting on You` section of `.t3-project/board.md`.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct WaitingOnYouItem {
    pub headline: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
    #[serde(default)]
    pub choices: Vec<String>,
}

/// Structured sections parsed from a single `.t3-project/board.md` file.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ParsedBoardMd {
    #[serde(default)]
    pub waiting_on_you: Vec<WaitingOnYouItem>,
    #[serde(default)]
    pub workstreams: Vec<BoardWorkstream>,
    #[serde(default)]
    pub recent_done: Vec<BoardDoneItem>,
}

impl ParsedBoardMd {
    /// Redacts secrets from all parsed fields and enforces strict list and byte bounds.
    pub fn sanitize(&mut self) {
        self.waiting_on_you.truncate(MAX_NEEDS);
        for item in &mut self.waiting_on_you {
            redact_and_cap(&mut item.headline, MAX_HEADLINE_BYTES);
            redact_opt_and_cap(&mut item.detail, MAX_SNIPPET_BYTES);
            item.choices.truncate(MAX_CHOICES);
            for choice in &mut item.choices {
                redact_and_cap(choice, MAX_CHOICE_BYTES);
            }
            item.choices.retain(|c| !c.trim().is_empty());
        }
        self.waiting_on_you
            .retain(|w| !w.headline.trim().is_empty());

        self.workstreams.truncate(MAX_WORKSTREAMS);
        for ws in &mut self.workstreams {
            sanitize_workstream(ws);
        }

        self.recent_done.truncate(MAX_RECENT_DONE);
        for done in &mut self.recent_done {
            sanitize_done_item(done);
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Section {
    None,
    WaitingOnYou,
    Working,
    ReadyForReview,
    MergedAwaitingDeploy,
    Blocked,
    Done,
    Other,
}

/// Parses `.t3-project/board.md` deterministically without regex.
///
/// Honors `Merged != Done`: rows under `## Merged (Awaiting Live Deploy)` always map to
/// [`WorkstreamPhase::MergedAwaitingDeploy`] and never enter `recent_done` or
/// [`WorkstreamPhase::Done`]. Malformed or partial markdown is handled gracefully without
/// panicking.
#[must_use]
pub fn parse_board_md(markdown: &str) -> ParsedBoardMd {
    let mut out = ParsedBoardMd::default();
    let lines: Vec<&str> = markdown.lines().collect();

    let mut section = Section::None;
    let mut fence: Option<(char, usize)> = None;
    let mut i = 0;

    while i < lines.len() {
        let line = lines[i];
        if advance_fence(&mut fence, line) || fence.is_some() {
            i += 1;
            continue;
        }

        if let Some(heading) = parse_h2_heading(line) {
            section = classify_section(&heading);
            i += 1;
            continue;
        }

        match section {
            Section::WaitingOnYou => {
                if let Some((bullet, next_i)) = consume_bullet(&lines, i) {
                    if let Some(item) = parse_waiting_bullet(&bullet)
                        && out.waiting_on_you.len() < MAX_NEEDS
                    {
                        out.waiting_on_you.push(item);
                    }
                    i = next_i;
                    continue;
                }
            }
            Section::Working
            | Section::ReadyForReview
            | Section::MergedAwaitingDeploy
            | Section::Blocked
            | Section::Done => {
                if i + 1 < lines.len() && is_table_header(lines[i], lines[i + 1]) {
                    let headers = split_table_row(lines[i])
                        .into_iter()
                        .map(|h| normalize_header(&h))
                        .collect::<Vec<_>>();
                    i += 2;
                    while i < lines.len() {
                        let row_line = lines[i];
                        let trimmed = row_line.trim();
                        if trimmed.is_empty()
                            || parse_h2_heading(row_line).is_some()
                            || fence_marker(row_line).is_some()
                            || !trimmed.contains('|')
                        {
                            break;
                        }
                        let cells = split_table_row(row_line);
                        push_table_row(section, &headers, &cells, &mut out);
                        i += 1;
                    }
                    continue;
                }
            }
            Section::None | Section::Other => {}
        }

        i += 1;
    }

    out
}

/// Extracts optional inline `[choices: Option A | Option B | Option C]` directives from
/// `text`, returning the cleaned text and deduplicated choices capped at [`MAX_CHOICES`].
#[must_use]
pub(crate) fn extract_inline_choices(text: &str) -> (String, Vec<String>) {
    let mut cleaned = String::with_capacity(text.len());
    let mut choices: Vec<String> = Vec::new();
    let mut pos = 0;

    while pos < text.len() {
        let rest = &text[pos..];
        let Some(rel_start) = find_choices_tag(rest) else {
            cleaned.push_str(rest);
            break;
        };
        let tag_start = pos + rel_start;
        let after_prefix = &text[tag_start + "[choices:".len()..];
        let Some(rel_end) = after_prefix.find(']') else {
            cleaned.push_str(rest);
            break;
        };
        cleaned.push_str(&text[pos..tag_start]);

        let inside = &after_prefix[..rel_end];
        for raw in inside.split('|') {
            if choices.len() >= MAX_CHOICES {
                break;
            }
            let mut label = collapse_spaces(raw.trim());
            truncate_string_utf8(&mut label, MAX_CHOICE_BYTES);
            let label = label.trim().to_owned();
            if !label.is_empty() && !choices.contains(&label) {
                choices.push(label);
            }
        }

        pos = tag_start + "[choices:".len() + rel_end + 1;
    }

    let cleaned = collapse_spaces(cleaned.trim());
    (cleaned, choices)
}

fn find_choices_tag(haystack: &str) -> Option<usize> {
    const NEEDLE: &[u8] = b"[choices:";
    let bytes = haystack.as_bytes();
    if bytes.len() < NEEDLE.len() {
        return None;
    }
    for i in 0..=bytes.len() - NEEDLE.len() {
        if bytes[i..i + NEEDLE.len()].eq_ignore_ascii_case(NEEDLE) && haystack.is_char_boundary(i) {
            return Some(i);
        }
    }
    None
}

pub(crate) fn fence_marker(line: &str) -> Option<(char, usize)> {
    let trimmed = line.trim_start();
    let first = trimmed.chars().next()?;
    if first != '`' && first != '~' {
        return None;
    }
    let count = trimmed.chars().take_while(|&c| c == first).count();
    (count >= 3).then_some((first, count))
}

pub(crate) fn advance_fence(current: &mut Option<(char, usize)>, line: &str) -> bool {
    let Some((ch, count)) = fence_marker(line) else {
        return false;
    };
    match *current {
        None => {
            *current = Some((ch, count));
            true
        }
        Some((open_ch, open_count)) if ch == open_ch && count >= open_count => {
            if line.trim().chars().all(|c| c == ch) {
                *current = None;
                true
            } else {
                false
            }
        }
        Some(_) => false,
    }
}

fn parse_h2_heading(line: &str) -> Option<String> {
    let trimmed = line.trim();
    let rest = trimmed.strip_prefix("##")?;
    if !rest.starts_with(' ') && !rest.starts_with('\t') {
        return None;
    }
    let cleaned = rest.trim().trim_end_matches('#').trim();
    Some(cleaned.to_owned())
}

fn classify_section(heading: &str) -> Section {
    let norm = heading
        .trim_matches(|c: char| matches!(c, '*' | '_' | '`' | ' '))
        .to_ascii_lowercase();
    if norm.starts_with("waiting on you")
        || norm.starts_with("waiting on owner")
        || norm.starts_with("needs you")
    {
        Section::WaitingOnYou
    } else if norm.starts_with("working") {
        Section::Working
    } else if norm.starts_with("ready for review") {
        Section::ReadyForReview
    } else if norm.starts_with("merged") {
        Section::MergedAwaitingDeploy
    } else if norm.starts_with("blocked") {
        Section::Blocked
    } else if norm.starts_with("done") {
        Section::Done
    } else {
        Section::Other
    }
}

fn consume_bullet(lines: &[&str], start: usize) -> Option<(String, usize)> {
    let line = lines[start];
    let trimmed = line.trim_start();
    let leading = line.len() - trimmed.len();
    if leading > 2 {
        return None;
    }
    let body = trimmed
        .strip_prefix("- ")
        .or_else(|| trimmed.strip_prefix("* "))?;

    let mut combined = body.trim().to_owned();
    let mut i = start + 1;
    while i < lines.len() {
        let next = lines[i];
        let next_trimmed = next.trim();
        if next_trimmed.is_empty()
            || parse_h2_heading(next).is_some()
            || fence_marker(next).is_some()
        {
            break;
        }
        let next_leading = next.len() - next.trim_start().len();
        if next_leading >= 2 && !next_trimmed.starts_with("##") {
            if !combined.is_empty() {
                combined.push(' ');
            }
            combined.push_str(next_trimmed);
            i += 1;
        } else {
            break;
        }
    }
    Some((combined, i))
}

fn is_placeholder(s: &str) -> bool {
    let norm = s
        .trim()
        .trim_matches(|c: char| matches!(c, '*' | '_' | '`' | '(' | ')' | '.'))
        .trim()
        .to_ascii_lowercase();
    matches!(
        norm.as_str(),
        "" | "-" | "—" | "–" | "none" | "none currently" | "nothing waiting" | "n/a" | "tbd"
    )
}

fn parse_waiting_bullet(raw: &str) -> Option<WaitingOnYouItem> {
    let (cleaned, choices) = extract_inline_choices(raw);
    if is_placeholder(&cleaned) {
        return None;
    }

    let (mut headline, detail) = split_waiting_headline(&cleaned);
    headline = strip_outer_emphasis(&headline).trim().to_owned();
    if is_placeholder(&headline) {
        return None;
    }
    truncate_string_utf8(&mut headline, MAX_HEADLINE_BYTES);

    let detail = detail.and_then(|mut d| {
        d = collapse_spaces(d.trim());
        truncate_string_utf8(&mut d, MAX_SNIPPET_BYTES);
        (!d.is_empty()).then_some(d)
    });

    Some(WaitingOnYouItem {
        headline,
        detail,
        choices,
    })
}

fn split_waiting_headline(s: &str) -> (String, Option<String>) {
    // `- **Title:** body`
    if let Some(rest) = s.strip_prefix("**")
        && let Some(end) = rest.find("**")
    {
        let inside = &rest[..end];
        let after = &rest[end + 2..];
        let title = inside.trim().trim_end_matches(':').trim();
        let body = after
            .trim_start()
            .trim_start_matches([':', '—', '–', '-'])
            .trim();
        if !title.is_empty() {
            return (
                title.to_owned(),
                (!body.is_empty()).then(|| body.to_owned()),
            );
        }
    }

    // `- Title: body` (only split on `: ` when left side is reasonably headline-sized
    // and not a URL scheme like `https://`).
    if let Some(colon) = s.find(": ") {
        let left = s[..colon].trim();
        let right = s[colon + 2..].trim();
        if !left.is_empty()
            && !left.contains("://")
            && !right.starts_with("//")
            && left.len() <= 140
        {
            return (
                left.to_owned(),
                (!right.is_empty()).then(|| right.to_owned()),
            );
        }
    }

    (s.to_owned(), None)
}

fn is_table_header(header: &str, separator: &str) -> bool {
    if !header.contains('|') || !separator.contains('|') {
        return false;
    }
    let sep_cells = split_table_row(separator);
    !sep_cells.is_empty()
        && sep_cells.iter().all(|cell| {
            let t = cell.trim();
            !t.is_empty() && t.contains('-') && t.chars().all(|c| matches!(c, '-' | ':' | ' '))
        })
}

fn split_table_row(line: &str) -> Vec<String> {
    let mut s = line.trim();
    if let Some(rest) = s.strip_prefix('|') {
        s = rest;
    }
    if let Some(rest) = s.strip_suffix('|')
        && !rest.ends_with('\\')
    {
        s = rest;
    }

    let mut cells = Vec::new();
    let mut cur = String::new();
    let mut chars = s.chars().peekable();
    while let Some(c) = chars.next() {
        if c == '\\' && chars.peek() == Some(&'|') {
            let _ = chars.next();
            cur.push('|');
        } else if c == '|' {
            cells.push(cur.trim().to_owned());
            cur.clear();
        } else {
            cur.push(c);
        }
    }
    cells.push(cur.trim().to_owned());
    cells
}

fn normalize_header(h: &str) -> String {
    strip_outer_emphasis(h).trim().to_ascii_lowercase()
}

fn strip_outer_emphasis(s: &str) -> &str {
    let mut cur = s.trim();
    loop {
        if let Some(inner) = cur.strip_prefix("**").and_then(|v| v.strip_suffix("**")) {
            cur = inner.trim();
        } else if let Some(inner) = cur.strip_prefix('`').and_then(|v| v.strip_suffix('`')) {
            cur = inner.trim();
        } else {
            break;
        }
    }
    cur
}

fn cell_by_header<'a>(
    headers: &[String],
    cells: &'a [String],
    names: &[&str],
    fallback_idx: usize,
) -> Option<&'a str> {
    if let Some(pos) = headers
        .iter()
        .position(|h| names.iter().any(|n| h == n || h.contains(n)))
    {
        return cells.get(pos).map(String::as_str);
    }
    cells.get(fallback_idx).map(String::as_str)
}

fn clean_opt_cell(raw: Option<&str>, max_bytes: usize, strip_code: bool) -> Option<String> {
    let raw = raw?.trim();
    if is_placeholder(raw) {
        return None;
    }
    let val = if strip_code {
        strip_outer_emphasis(raw)
    } else {
        raw
    };
    let mut s = collapse_spaces(val);
    truncate_string_utf8(&mut s, max_bytes);
    (!s.is_empty()).then_some(s)
}

fn push_table_row(section: Section, headers: &[String], cells: &[String], out: &mut ParsedBoardMd) {
    let id = clean_opt_cell(
        cell_by_header(headers, cells, &["id"], 0),
        MAX_HEADLINE_BYTES,
        true,
    )
    .unwrap_or_default();
    let title = clean_opt_cell(
        cell_by_header(headers, cells, &["task", "title", "item", "workstream"], 1),
        MAX_HEADLINE_BYTES,
        false,
    )
    .unwrap_or_default();

    if id.is_empty() && title.is_empty() {
        return;
    }

    match section {
        Section::Working => {
            push_working_row(WorkstreamPhase::Working, id, title, headers, cells, out);
        }
        Section::Blocked => {
            push_working_row(WorkstreamPhase::Blocked, id, title, headers, cells, out);
        }
        Section::ReadyForReview => push_review_row(id, title, headers, cells, out),
        Section::MergedAwaitingDeploy => push_merged_row(id, title, headers, cells, out),
        Section::Done => push_done_row(id, title, headers, cells, out),
        Section::None | Section::WaitingOnYou | Section::Other => {}
    }
}

fn push_working_row(
    phase: WorkstreamPhase,
    id: String,
    title: String,
    headers: &[String],
    cells: &[String],
    out: &mut ParsedBoardMd,
) {
    if out.workstreams.len() >= MAX_WORKSTREAMS {
        return;
    }
    let owned_paths = clean_opt_cell(
        cell_by_header(headers, cells, &["owned paths", "paths", "files"], 2),
        MAX_HEADLINE_BYTES,
        false,
    );
    let branch = clean_opt_cell(
        cell_by_header(headers, cells, &["branch"], 3),
        MAX_HEADLINE_BYTES,
        true,
    );
    let thread_ref = clean_opt_cell(
        cell_by_header(headers, cells, &["delegate", "thread"], 4),
        MAX_HEADLINE_BYTES,
        true,
    );
    let notes = clean_opt_cell(
        cell_by_header(headers, cells, &["notes", "status"], 5),
        MAX_SNIPPET_BYTES,
        false,
    );
    let (pr_number, pr_url) = notes.as_deref().map_or((None, None), extract_pr_ref);
    out.workstreams.push(BoardWorkstream {
        id,
        project_id: String::new(),
        title,
        phase,
        owned_paths,
        branch,
        thread_ref,
        pr_number,
        pr_url,
        verification: None,
        review_status: None,
        notes,
    });
}

fn push_review_row(
    id: String,
    title: String,
    headers: &[String],
    cells: &[String],
    out: &mut ParsedBoardMd,
) {
    if out.workstreams.len() >= MAX_WORKSTREAMS {
        return;
    }
    let pr_cell = cell_by_header(headers, cells, &["pr", "pull request"], 2);
    let (pr_number, pr_url) = pr_cell.map_or((None, None), extract_pr_ref);
    let verification = clean_opt_cell(
        cell_by_header(headers, cells, &["verification", "verify"], 3),
        MAX_HEADLINE_BYTES,
        false,
    );
    let review_status = clean_opt_cell(
        cell_by_header(headers, cells, &["review status", "review", "status"], 4),
        MAX_HEADLINE_BYTES,
        false,
    );
    out.workstreams.push(BoardWorkstream {
        id,
        project_id: String::new(),
        title,
        phase: WorkstreamPhase::ReadyForReview,
        owned_paths: None,
        branch: None,
        thread_ref: None,
        pr_number,
        pr_url,
        verification,
        review_status,
        notes: None,
    });
}

fn push_merged_row(
    id: String,
    title: String,
    headers: &[String],
    cells: &[String],
    out: &mut ParsedBoardMd,
) {
    if out.workstreams.len() >= MAX_WORKSTREAMS {
        return;
    }
    let pr_cell = cell_by_header(headers, cells, &["pr / commit", "pr", "commit"], 2);
    let (pr_number, pr_url) = pr_cell.map_or((None, None), extract_pr_ref);
    let notes = clean_opt_cell(
        cell_by_header(headers, cells, &["notes", "deploy", "status"], 3),
        MAX_SNIPPET_BYTES,
        false,
    );
    out.workstreams.push(BoardWorkstream {
        id,
        project_id: String::new(),
        title,
        phase: WorkstreamPhase::MergedAwaitingDeploy,
        owned_paths: None,
        branch: None,
        thread_ref: None,
        pr_number,
        pr_url,
        verification: None,
        review_status: None,
        notes,
    });
}

fn push_done_row(
    id: String,
    title: String,
    headers: &[String],
    cells: &[String],
    out: &mut ParsedBoardMd,
) {
    if out.recent_done.len() >= MAX_RECENT_DONE {
        return;
    }
    let pr_cell = cell_by_header(headers, cells, &["pr / commit", "pr", "commit"], 2);
    let (pr_number, pr_url) = pr_cell.map_or((None, None), extract_pr_ref);
    let pr_or_commit = clean_opt_cell(pr_cell, MAX_HEADLINE_BYTES, false);
    let notes = clean_opt_cell(
        cell_by_header(headers, cells, &["notes", "summary", "verification"], 3),
        MAX_SNIPPET_BYTES,
        false,
    );
    let completed_at = clean_opt_cell(
        cell_by_header(headers, cells, &["completed", "date", "when"], 4),
        MAX_HEADLINE_BYTES,
        true,
    );
    out.recent_done.push(BoardDoneItem {
        id,
        project_id: String::new(),
        title,
        pr_or_commit,
        pr_number,
        pr_url,
        notes,
        completed_at,
    });
}

/// Extracts a pull request number (`#N`) and GitHub PR URL
/// (`https://github.com/<owner>/<repo>/pull/<N>`) from a markdown table cell.
#[must_use]
pub fn extract_pr_ref(cell: &str) -> (Option<u64>, Option<String>) {
    let mut pr_url = None;
    let mut pr_number = None;

    if let Some(start) = cell.find("https://github.com/") {
        let rest = &cell[start..];
        let end = rest
            .find(|c: char| {
                c.is_whitespace() || matches!(c, ')' | ']' | '>' | '"' | '\'' | ',' | ';' | '`')
            })
            .unwrap_or(rest.len());
        let candidate = &rest[..end];
        if let Some(after_host) = candidate.strip_prefix("https://github.com/") {
            let parts: Vec<&str> = after_host.split('/').collect();
            if parts.len() >= 4
                && !parts[0].is_empty()
                && !parts[1].is_empty()
                && parts[2] == "pull"
            {
                let digits: String = parts[3].chars().take_while(char::is_ascii_digit).collect();
                if let Ok(num) = digits.parse::<u64>()
                    && num > 0
                {
                    let canonical =
                        format!("https://github.com/{}/{}/pull/{num}", parts[0], parts[1]);
                    if is_safe_http_url(&canonical) {
                        pr_number = Some(num);
                        pr_url = Some(canonical);
                    }
                }
            }
        }
    }

    if pr_number.is_none() {
        let bytes = cell.as_bytes();
        for (idx, &b) in bytes.iter().enumerate() {
            if b != b'#' {
                continue;
            }
            if idx > 0 && bytes[idx - 1].is_ascii_alphanumeric() {
                continue;
            }
            let after = &cell[idx + 1..];
            let digit_len = after.bytes().take_while(u8::is_ascii_digit).count();
            if digit_len == 0 {
                continue;
            }
            let next_byte = after.as_bytes().get(digit_len).copied();
            if next_byte.is_some_and(|nb| nb.is_ascii_alphabetic()) {
                continue;
            }
            if let Ok(num) = after[..digit_len].parse::<u64>()
                && num > 0
            {
                pr_number = Some(num);
                break;
            }
        }
    }

    (pr_number, pr_url)
}

pub(crate) fn collapse_spaces(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut prev_space = false;
    for ch in s.chars() {
        if ch.is_whitespace() {
            if !prev_space && !out.is_empty() {
                out.push(' ');
                prev_space = true;
            }
        } else {
            out.push(ch);
            prev_space = false;
        }
    }
    if out.ends_with(' ') {
        out.pop();
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    const SAMPLE_BOARD: &str = r"# Project Board

## Waiting on You
- **Live deploy sign-off:** Confirm whether to push v0.12 now or hold until morning. [choices: Deploy now | Hold until morning | Skip]
- **Design check**: Pick the card density for mobile view.
  [choices: Compact | Comfortable]
- Plain decision without bold heading

## Working (Active Ownership)
| ID | Task | Owned Paths | Branch | Delegate / Thread | Notes |
|---|---|---|---|---|---|
| `T-109a` | Board core & fs reader | `crates/mixtape-core/src/board/` | `feat/work-board-core-and-fs` | `thread-109a` | Phase 1A in progress |

## Ready for Review
| ID | Task | PR | Verification | Review Status |
|---|---|---|---|---|
| T-108 | Hook remote import | [#134](https://github.com/n0mahd/mixtape/pull/134) | `cargo test` green | Ready |
| T-107 | Quick link test | PR #129 | clippy + e2e | Approved |

## Merged (Awaiting Live Deploy)
| ID | Task | PR / Commit | Notes |
|---|---|---|---|
| T-106 | Per-machine skill controls | [#133](https://github.com/n0mahd/mixtape/pull/133) | Merged to main; awaiting hub deploy |

## Done (Recent)
| ID | Task | PR / Commit | Notes |
|---|---|---|---|
| T-105 | Bulk conflict overwrite | [#131](https://github.com/n0mahd/mixtape/pull/131) | Live and verified on hub |
";

    #[test]
    fn parses_all_sections_choices_prs_and_honors_merged_not_done() {
        let parsed = parse_board_md(SAMPLE_BOARD);

        assert_eq!(parsed.waiting_on_you.len(), 3);
        assert_eq!(parsed.waiting_on_you[0].headline, "Live deploy sign-off");
        assert_eq!(
            parsed.waiting_on_you[0].detail.as_deref(),
            Some("Confirm whether to push v0.12 now or hold until morning.")
        );
        assert_eq!(
            parsed.waiting_on_you[0].choices,
            vec!["Deploy now", "Hold until morning", "Skip"]
        );
        assert_eq!(parsed.waiting_on_you[1].headline, "Design check");
        assert_eq!(
            parsed.waiting_on_you[1].choices,
            vec!["Compact", "Comfortable"]
        );
        assert_eq!(
            parsed.waiting_on_you[2].headline,
            "Plain decision without bold heading"
        );
        assert_eq!(parsed.waiting_on_you[2].detail, None);

        assert_eq!(parsed.workstreams.len(), 4);
        assert_eq!(parsed.workstreams[0].id, "T-109a");
        assert_eq!(parsed.workstreams[0].phase, WorkstreamPhase::Working);
        assert_eq!(
            parsed.workstreams[0].branch.as_deref(),
            Some("feat/work-board-core-and-fs")
        );
        assert_eq!(
            parsed.workstreams[0].thread_ref.as_deref(),
            Some("thread-109a")
        );

        assert_eq!(parsed.workstreams[1].id, "T-108");
        assert_eq!(parsed.workstreams[1].phase, WorkstreamPhase::ReadyForReview);
        assert_eq!(parsed.workstreams[1].pr_number, Some(134));
        assert_eq!(
            parsed.workstreams[1].pr_url.as_deref(),
            Some("https://github.com/n0mahd/mixtape/pull/134")
        );

        assert_eq!(parsed.workstreams[2].id, "T-107");
        assert_eq!(parsed.workstreams[2].pr_number, Some(129));
        assert_eq!(parsed.workstreams[2].pr_url, None);

        // Merged (Awaiting Live Deploy) MUST map to MergedAwaitingDeploy, NOT Done.
        assert_eq!(parsed.workstreams[3].id, "T-106");
        assert_eq!(
            parsed.workstreams[3].phase,
            WorkstreamPhase::MergedAwaitingDeploy
        );
        assert!(!parsed.workstreams[3].phase.is_done());
        assert_eq!(parsed.workstreams[3].pr_number, Some(133));

        // Done (Recent) only contains genuinely completed items.
        assert_eq!(parsed.recent_done.len(), 1);
        assert_eq!(parsed.recent_done[0].id, "T-105");
        assert_eq!(parsed.recent_done[0].pr_number, Some(131));
        assert_eq!(
            parsed.recent_done[0].pr_url.as_deref(),
            Some("https://github.com/n0mahd/mixtape/pull/131")
        );
    }

    #[test]
    fn handles_malformed_markdown_code_fences_and_caps_gracefully() {
        let weird = r"
## Waiting on You
- None
- (none)
- **Bad choices:** unclosed [choices: A | B
- **Too many:** pick one [choices: 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | 10]

```markdown
## Waiting on You
- **Fake inside fence:** must be ignored
```

## Working
| ID | Task |
|---|---|
| — | — |
| T-1 | Only two columns
";
        let parsed = parse_board_md(weird);
        assert_eq!(parsed.waiting_on_you.len(), 2);
        assert_eq!(parsed.waiting_on_you[0].headline, "Bad choices");
        assert_eq!(parsed.waiting_on_you[1].choices.len(), MAX_CHOICES);
        assert_eq!(parsed.workstreams.len(), 1);
        assert_eq!(parsed.workstreams[0].id, "T-1");
        assert_eq!(parsed.workstreams[0].title, "Only two columns");
    }

    #[test]
    fn sanitize_redacts_secrets_in_parsed_board() {
        let md = "## Waiting on You\n- **Rotate key:** token ghp_1234567890abcdef1234567890abcdef leaked [choices: Rotate ghp_1234567890abcdef1234567890abcdef | Ignore]\n";
        let mut parsed = parse_board_md(md);
        parsed.sanitize();
        assert!(
            !parsed.waiting_on_you[0]
                .detail
                .as_deref()
                .unwrap()
                .contains("ghp_")
        );
        assert!(!parsed.waiting_on_you[0].choices[0].contains("ghp_"));
    }
}
