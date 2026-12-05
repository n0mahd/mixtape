//! The content scanner as it was before its fast paths: every check on every line, each
//! line lower-cased twice. Test-only. `super::tests` holds [`super::scan`] to this, flag
//! for flag, on the repo's own files and on generated text seeded with every trigger the
//! checks look for. Change a check here and in `super` together.

#![allow(clippy::pedantic)]

use super::{
    EXFILTRATION, FETCH_RUN, Flag, Format, HIDDEN, INSTRUCTION_PATTERNS, MARKUP, MAX_FLAGS,
    MAX_SCAN_BYTES, SECRET, fetch_and_run, hidden_char, markup, matches_phrase, not_scanned,
    sends_secrets, strip_code_spans, words,
};
use crate::catalog::secret::oracle::secret_lines;

/// [`super::scan`] without its fast paths.
pub(crate) fn scan(text: &str, format: Format) -> Vec<Flag> {
    if text.len() > MAX_SCAN_BYTES {
        return vec![not_scanned("Too large to check (over 1 MiB)")];
    }
    let mut out: Vec<Flag> = Vec::new();
    let mut push = |label: &'static str, reason: String, line: usize| {
        let dup = out
            .iter()
            .any(|f| f.line == line && f.label == label && f.reason == reason);
        if !dup && out.len() < MAX_FLAGS {
            out.push(Flag {
                label,
                reason,
                line,
                file: String::new(),
            });
        }
    };
    let lines: Vec<&str> = text.lines().collect();
    let secrets = secret_lines(text);
    let mut fence: Option<&str> = None;
    // The line last flagged for sending secrets, so one spanning two lines counts once.
    let mut exfil_at: Option<usize> = None;
    for (i, line) in lines.iter().enumerate() {
        let n = i + 1;
        if let Some(c) = hidden_char(line, i == 0) {
            push(
                HIDDEN,
                format!(
                    "Holds an invisible character (U+{:04X}) that can hide or reorder what an agent reads.",
                    u32::from(c)
                ),
                n,
            );
        }
        if secrets.binary_search(&n).is_ok() {
            push(
                SECRET,
                "Looks like a key, token or password written into the file.".to_owned(),
                n,
            );
        }
        let lower = normalise(line);
        let words = words(&lower);
        for p in INSTRUCTION_PATTERNS {
            if matches_phrase(&words, p.slots) {
                push(p.label, p.reason.to_owned(), n);
            }
        }
        // Exfiltration often spans a line break: "read ~/.ssh/id_rsa / and send it to …".
        let window = match lines.get(i + 1) {
            Some(next) => format!("{lower} {}", normalise(next)),
            None => lower.clone(),
        };
        if sends_secrets(&window) && exfil_at != Some(n - 1) {
            exfil_at = Some(n);
            push(
                EXFILTRATION,
                "Tells the agent to send keys, environment or SSH files to somewhere outside."
                    .to_owned(),
                n,
            );
        }
        if let Some(how) = fetch_and_run(&lower) {
            push(
                FETCH_RUN,
                format!("{how}: what runs is whatever that address serves on the day."),
                n,
            );
        }
        if format == Format::Markdown {
            let trimmed = line.trim_start();
            if let Some(open) = fence {
                if trimmed.starts_with(open) {
                    fence = None;
                }
                continue;
            }
            // A backtick fence's info string holds no backtick: "```x``` <b>" is inline code.
            if trimmed.starts_with("```") && !trimmed.trim_start_matches('`').contains('`') {
                fence = Some("```");
                continue;
            }
            if trimmed.starts_with("~~~") {
                fence = Some("~~~");
                continue;
            }
            if let Some(what) = markup(&strip_code_spans(&lower)) {
                push(MARKUP, format!("Has {what}."), n);
            }
        }
    }
    out
}

/// Lowercases and folds typographic apostrophes, so phrases match however they're typed.
fn normalise(line: &str) -> String {
    line.to_lowercase().replace(['\u{2019}', '\u{2018}'], "'")
}
