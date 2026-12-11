//! Pure, deterministic assistant-turn question classifier and "Needs you" priority ordering.

use serde::{Deserialize, Serialize};

use super::board_md::{advance_fence, collapse_spaces, extract_inline_choices};
use super::model::{
    BlockerKind, MAX_CHOICE_BYTES, MAX_CHOICES, MAX_HEADLINE_BYTES, MAX_SNIPPET_BYTES,
    ThreadStatus, truncate_string_utf8,
};
use super::redact::redact_text;

/// Maximum tail bytes inspected by [`classify_assistant_turn`] to keep classification
/// strictly bounded on very long assistant messages.
const MAX_CLASSIFY_INPUT_BYTES: usize = 32 * 1024;

/// Explicit user-decision prompt phrases (matched case-insensitively on the trailing block).
const DECISION_PHRASES: &[&str] = &[
    "which option",
    "which approach",
    "which one",
    "should i",
    "shall i",
    "would you like",
    "do you want",
    "let me know if",
    "let me know which",
    "let me know how",
    "confirm if",
    "please confirm",
    "proceed?",
    "ready to proceed",
    "waiting on you",
    "your call",
    "option a / b",
    "option a/b",
    "option 1 / 2",
    "option 1/2",
];

/// Second-person or decision cues used to distinguish direct user questions from rhetorical
/// mid-paragraph remarks.
const QUESTION_CUES: &[&str] = &[
    "you", "your", "should i", "shall i", "which", "want me", "prefer", "proceed", "confirm",
    "pick", "choose", "option",
];

/// A classified assistant question / decision prompt extracted from a thread's latest turn.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct AssistantQuestion {
    pub headline: String,
    pub context_snippet: String,
    #[serde(default)]
    pub choices: Vec<String>,
}

/// Returns `true` when a thread is eligible for assistant-turn question classification:
/// latest run is [`ThreadStatus::Completed`], `unsettled == true`, and not snoozed.
#[must_use]
pub fn thread_is_question_candidate(
    status: ThreadStatus,
    unsettled: bool,
    snoozed_until: Option<&str>,
) -> bool {
    status == ThreadStatus::Completed
        && unsettled
        && snoozed_until.is_none_or(|s| s.trim().is_empty())
}

/// Priority rank for sorting "Needs you" items (higher value = higher urgency):
/// `ApprovalRequest` / `SecretRequest` / `UserInputRequest` > `WorkflowWait` >
/// `BoardMdWaiting` > `AssistantQuestion`.
#[must_use]
pub const fn needs_you_priority(kind: BlockerKind) -> u8 {
    match kind {
        BlockerKind::ApprovalRequest => 100,
        BlockerKind::SecretRequest => 95,
        BlockerKind::UserInputRequest => 90,
        BlockerKind::LinkRequest => 85,
        BlockerKind::WorkflowWait => 70,
        BlockerKind::BoardMdWaiting => 50,
        BlockerKind::AssistantQuestion => 30,
    }
}

/// Deterministically classifies whether an assistant turn is asking the owner a direct
/// question or requesting a decision.
///
/// Ignores fenced code blocks, blockquotes, inline code spans, and URL query strings to
/// avoid false positives on completed status summaries or quoted text.
#[must_use]
pub fn classify_assistant_turn(text: &str) -> Option<AssistantQuestion> {
    let (tail, initial_fence) = bound_tail_with_fence(text);
    let paragraphs = visible_paragraphs(tail, initial_fence);
    let last = paragraphs.last()?;

    // If the final block is an options list or `[choices: ...]` directive, inspect it
    // together with the immediately preceding prompt paragraph.
    let trailing_blocks: Vec<&Paragraph> = if paragraphs.len() >= 2
        && (is_option_list_paragraph(last) || has_choices_directive(last))
    {
        vec![&paragraphs[paragraphs.len() - 2], last]
    } else {
        vec![last]
    };

    let combined_raw = trailing_blocks
        .iter()
        .map(|p| p.text.as_str())
        .collect::<Vec<_>>()
        .join("\n\n");

    let (cleaned_combined, explicit_choices) = extract_inline_choices(&combined_raw);
    let prompt_text = trailing_blocks[0].text.as_str();
    let (cleaned_prompt, _) = extract_inline_choices(prompt_text);

    let has_explicit_choices = !explicit_choices.is_empty();
    let question_sentence = find_direct_question_sentence(&cleaned_combined)
        .or_else(|| find_direct_question_sentence(&cleaned_prompt));
    let has_decision_phrase =
        contains_decision_phrase(&cleaned_combined) || contains_decision_phrase(&cleaned_prompt);

    if !has_explicit_choices && question_sentence.is_none() && !has_decision_phrase {
        return None;
    }

    let mut choices = if explicit_choices.is_empty() {
        extract_structured_choices(&trailing_blocks)
    } else {
        explicit_choices
    };
    choices.truncate(MAX_CHOICES);
    for choice in &mut choices {
        *choice = redact_text(choice);
        truncate_string_utf8(choice, MAX_CHOICE_BYTES);
    }
    choices.retain(|c| !c.trim().is_empty());

    let raw_headline = question_sentence.unwrap_or_else(|| {
        pick_decision_sentence(&cleaned_prompt)
            .or_else(|| pick_decision_sentence(&cleaned_combined))
            .unwrap_or_else(|| cleaned_prompt.clone())
    });

    let mut headline = redact_text(&strip_markdown_noise(&raw_headline));
    truncate_string_utf8(&mut headline, MAX_HEADLINE_BYTES);
    let headline = headline.trim().to_owned();
    if headline.is_empty() {
        return None;
    }

    let mut context_snippet = redact_text(&cleaned_combined);
    truncate_string_utf8(&mut context_snippet, MAX_SNIPPET_BYTES);
    let context_snippet = context_snippet.trim().to_owned();

    Some(AssistantQuestion {
        headline,
        context_snippet,
        choices,
    })
}

fn bound_tail_with_fence(text: &str) -> (&str, Option<(char, usize)>) {
    if text.len() <= MAX_CLASSIFY_INPUT_BYTES {
        return (text, None);
    }
    let start = text.len() - MAX_CLASSIFY_INPUT_BYTES;
    let boundary = text.ceil_char_boundary(start);
    let slice = &text[boundary..];
    let tail_offset = slice.find('\n').map_or(boundary, |nl| boundary + nl + 1);
    let mut fence: Option<(char, usize)> = None;
    for line in text[..tail_offset].lines() {
        let _ = advance_fence(&mut fence, line);
    }
    (&text[tail_offset..], fence)
}

#[derive(Debug)]
struct Paragraph {
    lines: Vec<String>,
    text: String,
}

/// Extracts non-empty visible paragraphs outside fenced code blocks and blockquotes.
fn visible_paragraphs(text: &str, initial_fence: Option<(char, usize)>) -> Vec<Paragraph> {
    let mut paragraphs = Vec::new();
    let mut cur_lines: Vec<String> = Vec::new();
    let mut fence: Option<(char, usize)> = initial_fence;

    let flush = |cur_lines: &mut Vec<String>, paragraphs: &mut Vec<Paragraph>| {
        if !cur_lines.is_empty() {
            let text = cur_lines.join("\n");
            paragraphs.push(Paragraph {
                lines: std::mem::take(cur_lines),
                text,
            });
        }
    };

    for line in text.lines() {
        let was_open = fence.is_some();
        if advance_fence(&mut fence, line) {
            if !was_open {
                flush(&mut cur_lines, &mut paragraphs);
            }
            continue;
        }
        if fence.is_some() {
            continue;
        }
        let trimmed = line.trim();
        if trimmed.is_empty() || trimmed.starts_with('>') {
            flush(&mut cur_lines, &mut paragraphs);
            continue;
        }
        cur_lines.push(trimmed.to_owned());
    }
    flush(&mut cur_lines, &mut paragraphs);
    paragraphs
}

fn has_choices_directive(p: &Paragraph) -> bool {
    p.text.to_ascii_lowercase().contains("[choices:")
}

fn is_option_list_paragraph(p: &Paragraph) -> bool {
    p.lines.len() >= 2 && p.lines.iter().all(|l| parse_list_option_label(l).is_some())
}

fn contains_decision_phrase(text: &str) -> bool {
    let plain = strip_inline_code_and_urls(text).to_ascii_lowercase();
    DECISION_PHRASES.iter().any(|phrase| plain.contains(phrase))
}

/// Strips inline backtick spans and `http(s)://...` URLs anywhere inside tokens so `?` in
/// Rust `Result?`, Markdown links `[label](https://...?a=b)`, or quoted URLs never triggers
/// question detection.
fn strip_inline_code_and_urls(text: &str) -> String {
    let mut no_code = String::with_capacity(text.len());
    let mut in_code = false;
    for ch in text.chars() {
        if ch == '`' {
            in_code = !in_code;
            no_code.push(' ');
        } else if !in_code {
            no_code.push(ch);
        }
    }

    let mut out = String::with_capacity(no_code.len());
    let mut rest = no_code.as_str();
    while let Some(pos) = find_next_http_url(rest) {
        out.push_str(&rest[..pos]);
        out.push_str("[url]");
        let after = &rest[pos..];
        let end = after
            .find(|c: char| c.is_whitespace() || matches!(c, ')' | ']' | '>' | '"' | '\'' | '`'))
            .unwrap_or(after.len());
        rest = &after[end..];
    }
    out.push_str(rest);
    out
}

fn find_next_http_url(s: &str) -> Option<usize> {
    match (s.find("https://"), s.find("http://")) {
        (Some(a), Some(b)) => Some(a.min(b)),
        (Some(a), None) => Some(a),
        (None, Some(b)) => Some(b),
        (None, None) => None,
    }
}

/// Finds a direct question sentence in `text` (outside inline code and URLs).
///
/// Accepts either:
/// - A trailing question sentence at the end of the text, or
/// - An interior question sentence in the final paragraph that contains an explicit
///   user/decision cue (`you`, `should i`, `which`, `proceed`, `confirm`, etc.).
fn find_direct_question_sentence(text: &str) -> Option<String> {
    let plain = strip_inline_code_and_urls(text);
    let sentences = split_sentences(&plain);
    let last_idx = sentences.len().checked_sub(1)?;

    for (idx, sent) in sentences.iter().enumerate().rev() {
        let trimmed = sent.trim_end_matches(['"', '\'', ')', ']', '*', '_', ' ']);
        if !trimmed.ends_with('?') {
            continue;
        }
        // Ignore bare `?` or tiny non-word fragments.
        if !trimmed.chars().any(char::is_alphabetic) {
            continue;
        }
        if idx == last_idx {
            return Some(trimmed.to_owned());
        }
        let lower = trimmed.to_ascii_lowercase();
        if QUESTION_CUES
            .iter()
            .any(|cue| contains_word_or_phrase(&lower, cue))
        {
            return Some(trimmed.to_owned());
        }
    }
    None
}

fn contains_word_or_phrase(haystack: &str, needle: &str) -> bool {
    let mut offset = 0;
    while let Some(rel) = haystack[offset..].find(needle) {
        let start = offset + rel;
        let end = start + needle.len();
        let left_ok = start == 0
            || !haystack[..start]
                .chars()
                .next_back()
                .is_some_and(char::is_alphanumeric);
        let right_ok = end == haystack.len()
            || !haystack[end..]
                .chars()
                .next()
                .is_some_and(char::is_alphanumeric);
        if left_ok && right_ok {
            return true;
        }
        offset = end;
    }
    false
}

fn pick_decision_sentence(text: &str) -> Option<String> {
    let plain = strip_inline_code_and_urls(text);
    for sent in split_sentences(&plain).into_iter().rev() {
        let lower = sent.to_ascii_lowercase();
        if DECISION_PHRASES.iter().any(|p| lower.contains(p)) {
            return Some(sent);
        }
    }
    None
}

fn split_sentences(text: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut cur = String::new();
    let chars: Vec<char> = text.chars().collect();
    for (idx, &ch) in chars.iter().enumerate() {
        cur.push(ch);
        let is_end = matches!(ch, '?' | '!')
            || (ch == '.' && chars.get(idx + 1).is_none_or(|next| next.is_whitespace()));
        if is_end {
            let trimmed = collapse_spaces(cur.trim());
            if !trimmed.is_empty() {
                out.push(trimmed);
            }
            cur.clear();
        }
    }
    let tail = collapse_spaces(cur.trim());
    if !tail.is_empty() {
        out.push(tail);
    }
    out
}

fn extract_structured_choices(blocks: &[&Paragraph]) -> Vec<String> {
    // 1. Check bullet/numbered option lists in the trailing block(s).
    let mut list_choices = Vec::new();
    for block in blocks {
        for line in &block.lines {
            if let Some(label) = parse_list_option_label(line)
                && !list_choices.contains(&label)
            {
                list_choices.push(label);
                if list_choices.len() >= MAX_CHOICES {
                    return list_choices;
                }
            }
        }
    }
    if list_choices.len() >= 2 {
        return list_choices;
    }

    // 2. Check inline `Option A / B / C` or `Option A / Option B`.
    let joined = blocks
        .iter()
        .map(|b| b.text.as_str())
        .collect::<Vec<_>>()
        .join(" ");
    extract_inline_option_letters(&joined)
}

fn parse_list_option_label(line: &str) -> Option<String> {
    let trimmed = line.trim();
    let rest = if let Some(r) = trimmed
        .strip_prefix("- ")
        .or_else(|| trimmed.strip_prefix("* "))
    {
        r.trim()
    } else {
        // Numbered item: `1. ...` or `1) ...`
        let digits = trimmed.bytes().take_while(u8::is_ascii_digit).count();
        if digits == 0 || digits > 2 {
            return None;
        }
        let after = &trimmed[digits..];
        after
            .strip_prefix(". ")
            .or_else(|| after.strip_prefix(") "))?
            .trim()
    };

    // Prefer bolded prefix (`**Option A:** desc` -> `Option A`) or `Option A: desc`.
    if let Some(after_bold) = rest.strip_prefix("**")
        && let Some(end) = after_bold.find("**")
    {
        let label = after_bold[..end].trim().trim_end_matches(':').trim();
        if !label.is_empty() && label.len() <= 80 {
            return Some(label.to_owned());
        }
    }

    let lower = rest.to_ascii_lowercase();
    if lower.starts_with("option ") {
        let label = rest.split([':', '—', '–']).next().unwrap_or(rest).trim();
        if !label.is_empty() && label.len() <= 80 {
            return Some(label.to_owned());
        }
    }

    None
}

fn extract_inline_option_letters(text: &str) -> Vec<String> {
    let lower = text.to_ascii_lowercase();
    let Some(start) = lower.find("option ") else {
        return Vec::new();
    };
    let slice = &text[start..];
    let segment = slice
        .split(['?', '.', '!', '\n', '—'])
        .next()
        .unwrap_or(slice);
    if !segment.contains('/') {
        return Vec::new();
    }
    let mut out = Vec::new();
    for part in segment.split('/') {
        if out.len() >= MAX_CHOICES {
            break;
        }
        let clean = part
            .trim()
            .trim_matches(|c: char| matches!(c, '*' | '_' | '`' | '(' | ')' | ',' | ':'));
        let lower_part = clean.to_ascii_lowercase();
        let label = if let Some(rest) = lower_part.strip_prefix("option ") {
            let token = rest.split_whitespace().next().unwrap_or("");
            if token.len() == 1 && token.bytes().all(|b| b.is_ascii_alphanumeric()) {
                format!("Option {}", token.to_ascii_uppercase())
            } else {
                continue;
            }
        } else {
            let token = clean.split_whitespace().next().unwrap_or("");
            if token.len() == 1 && token.bytes().all(|b| b.is_ascii_alphanumeric()) {
                format!("Option {}", token.to_ascii_uppercase())
            } else {
                continue;
            }
        };
        if !out.contains(&label) {
            out.push(label);
        }
    }
    if out.len() >= 2 { out } else { Vec::new() }
}

fn strip_markdown_noise(s: &str) -> String {
    let cleaned = s.replace("**", "").replace("__", "");
    collapse_spaces(cleaned.trim())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn priority_ordering_matches_spec() {
        assert!(
            needs_you_priority(BlockerKind::ApprovalRequest)
                > needs_you_priority(BlockerKind::WorkflowWait)
        );
        assert!(
            needs_you_priority(BlockerKind::SecretRequest)
                > needs_you_priority(BlockerKind::WorkflowWait)
        );
        assert!(
            needs_you_priority(BlockerKind::UserInputRequest)
                > needs_you_priority(BlockerKind::WorkflowWait)
        );
        assert!(
            needs_you_priority(BlockerKind::WorkflowWait)
                > needs_you_priority(BlockerKind::BoardMdWaiting)
        );
        assert!(
            needs_you_priority(BlockerKind::BoardMdWaiting)
                > needs_you_priority(BlockerKind::AssistantQuestion)
        );
    }

    #[test]
    fn question_candidate_checks_status_unsettled_and_snooze() {
        assert!(thread_is_question_candidate(
            ThreadStatus::Completed,
            true,
            None
        ));
        assert!(thread_is_question_candidate(
            ThreadStatus::Completed,
            true,
            Some("   ")
        ));
        assert!(!thread_is_question_candidate(
            ThreadStatus::Active,
            true,
            None
        ));
        assert!(!thread_is_question_candidate(
            ThreadStatus::Completed,
            false,
            None
        ));
        assert!(!thread_is_question_candidate(
            ThreadStatus::Completed,
            true,
            Some("2026-12-12T00:00:00Z")
        ));
    }

    #[test]
    fn detects_direct_trailing_question_and_explicit_choices() {
        let turn = "Tests are green across both crates.\n\nShould I open the Draft PR now?\n[choices: Open Draft PR | Wait for more edits]";
        let q = classify_assistant_turn(turn).expect("should classify question");
        assert_eq!(q.headline, "Should I open the Draft PR now?");
        assert_eq!(q.choices, vec!["Open Draft PR", "Wait for more edits"]);
    }

    #[test]
    fn detects_structured_option_list_and_inline_options() {
        let list_turn = "Which approach do you prefer?\n\n- **Option A:** Keep in-memory store\n- **Option B:** Persist snapshots to JSON";
        let q = classify_assistant_turn(list_turn).expect("should detect option list");
        assert_eq!(q.headline, "Which approach do you prefer?");
        assert_eq!(q.choices, vec!["Option A", "Option B"]);

        let inline_turn = "Ready for your call: Option A / B / C.";
        let q2 = classify_assistant_turn(inline_turn).expect("should detect inline options");
        assert_eq!(q2.choices, vec!["Option A", "Option B", "Option C"]);

        let confirm_turn =
            "Migration dry-run succeeded. Please confirm if we should apply it to staging.";
        let q3 = classify_assistant_turn(confirm_turn).expect("should detect confirm prompt");
        assert!(q3.headline.contains("Please confirm"));
    }

    #[test]
    fn ignores_code_blocks_quotes_urls_and_completed_summaries() {
        let cases = [
            "All 48 unit tests pass and clippy is clean. Pushed commit abc1234.",
            "Updated the parser:\n```rust\n// Should I retry?\nfn run() -> Result<(), E> { step()? }\n```\nBuild is green.",
            "> Should I enable this setting?\n\nEnabled the setting and verified the output.",
            "Why did CI fail? The lockfile was stale.\n\nRefreshed Cargo.lock and all checks are now passing.",
            "Docs published at https://docs.mxtp.dev/search?q=board and verified `Option<T>?` handling.",
            "Finished run — [view results](https://example.com/view?tab=all)",
            "Deployed to \"https://example.com/view?tab=all\"",
            "Endpoint is 'http://example.com/view?tab=all&sort=desc'",
        ];
        for sample in cases {
            assert_eq!(
                classify_assistant_turn(sample),
                None,
                "false positive on {sample:?}"
            );
        }

        // Direct question containing a Markdown URL with query string still classifies cleanly.
        let real_q = "Should I inspect [view results](https://example.com/view?tab=all)?";
        assert!(classify_assistant_turn(real_q).is_some());
    }

    #[test]
    fn tracks_code_fence_opened_before_32kib_tail() {
        let padding = "let x = 1;\n".repeat(4_000); // > 40 KiB, exceeds MAX_CLASSIFY_INPUT_BYTES
        assert!(padding.len() > MAX_CLASSIFY_INPUT_BYTES);

        // Unclosed fence opened before the 32 KiB tail hides question-shaped code lines.
        let inside_unclosed = format!("```rust\n{padding}\n// Should I retry?\n");
        assert_eq!(classify_assistant_turn(&inside_unclosed), None);

        // Fence opened before tail, closed in tail, followed by non-question summary.
        let closed_summary =
            format!("```rust\n{padding}\n// Should I retry?\n```\n\nAll checks are green.");
        assert_eq!(classify_assistant_turn(&closed_summary), None);

        // Fence opened before tail, closed in tail, followed by a real question.
        let closed_question =
            format!("```rust\n{padding}\n```\n\nShould I push these changes now?");
        let q = classify_assistant_turn(&closed_question).expect("should detect trailing question");
        assert_eq!(q.headline, "Should I push these changes now?");
    }

    #[test]
    fn redacts_secrets_in_classified_questions() {
        let turn = "Should I rotate token ghp_1234567890abcdef1234567890abcdef now?";
        let q = classify_assistant_turn(turn).expect("question");
        assert!(!q.headline.contains("ghp_"));
        assert!(!q.context_snippet.contains("ghp_"));
    }
}
