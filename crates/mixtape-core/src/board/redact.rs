//! Secret redaction and strict bounds enforcement for Live Work Board payloads.
//!
//! Uses Mixtape's single secret detector (`crate::catalog::secret::{mask_secrets, secret_line}`)
//! so no token, API key, password, webhook URL, or private key ever enters the hub's board
//! store or UI snippets.

use crate::catalog::secret::{HIDDEN, looks_secret, mask_secrets, secret_line};

use super::model::{
    BoardActionResult, BoardBlocker, BoardDoneItem, BoardNeedItem, BoardPr, BoardPreviewRef,
    BoardProject, BoardThread, BoardWorkstream, MAX_ACTION_MESSAGE_BYTES, MAX_BLOCKERS_PER_THREAD,
    MAX_CHOICE_BYTES, MAX_CHOICES, MAX_HEADLINE_BYTES, MAX_NEEDS, MAX_PREVIEWS_PER_ITEM,
    MAX_PROJECTS, MAX_PRS_PER_THREAD, MAX_RECENT_DONE, MAX_REPORT_BYTES, MAX_SNIPPET_BYTES,
    MAX_THREADS, MAX_WORKSTREAMS, MachineBoardReport, is_safe_http_url, is_valid_attachment_id,
    is_valid_t3_id, truncate_string_utf8,
};

/// Redacts secrets from arbitrary free text while keeping safe surrounding prose intact.
///
/// Guarantees that `secret_line(&redact_text(input))` is `None` for any bounded input.
#[must_use]
pub fn redact_text(input: &str) -> String {
    if input.is_empty() {
        return String::new();
    }
    // Guard against pathological inputs before scanning line by line.
    let bounded = if input.len() > MAX_REPORT_BYTES {
        &input[..input.floor_char_boundary(MAX_REPORT_BYTES)]
    } else {
        input
    };

    let mut out_lines: Vec<String> = Vec::new();
    let mut in_private_key = false;

    for raw_line in bounded.lines() {
        if in_private_key {
            if raw_line.contains("-----END ") && raw_line.contains("PRIVATE KEY") {
                in_private_key = false;
            }
            continue;
        }
        if raw_line.contains("-----BEGIN ") && raw_line.contains("PRIVATE KEY") {
            in_private_key = true;
            out_lines.push(HIDDEN.to_owned());
            continue;
        }
        out_lines.push(redact_line(raw_line));
    }

    let mut joined = out_lines.join("\n");
    if secret_line(&joined).is_some() {
        // Defense in depth: if a multi-line pattern still triggers the detector, redact
        // any offending lines cleanly.
        joined = joined
            .lines()
            .map(|l| {
                if secret_line(l).is_some() {
                    HIDDEN.to_owned()
                } else {
                    l.to_owned()
                }
            })
            .collect::<Vec<_>>()
            .join("\n");
        if secret_line(&joined).is_some() {
            return HIDDEN.to_owned();
        }
    }
    joined
}

fn redact_line(raw_line: &str) -> String {
    // Normalize tabs to spaces so `mask_secrets` (which splits on `' '`) sees every token.
    let normalized = if raw_line.contains('\t') {
        raw_line.replace('\t', " ")
    } else {
        raw_line.to_owned()
    };

    let mut line = mask_secrets(&normalized);
    if secret_line(&line).is_none() {
        return line;
    }

    // Token-level pass for prefixes (`sk-...`, `ghp_...`, JWTs, URLs with userinfo,
    // webhooks, `NAME=value` pairs) that `mask_secrets` alone does not rewrite.
    let mut tokens: Vec<String> = Vec::new();
    let mut after_scheme = false;
    for tok in line.split(' ') {
        let lower = tok.to_ascii_lowercase();
        let trimmed = tok.trim_matches(|c: char| "\"'`()[]{}<>,;".contains(c));
        let is_secret_url = trimmed.contains("://")
            && (lower.contains("webhook") || lower.contains("://hooks.") || looks_secret(trimmed));
        let replaced = if (after_scheme && !trimmed.is_empty()) || is_secret_url {
            HIDDEN.to_owned()
        } else if let Some((name, val)) = trimmed.split_once('=')
            && !val.is_empty()
            && (looks_secret(trimmed) || secret_line(trimmed).is_some())
        {
            format!("{name}={HIDDEN}")
        } else if !trimmed.is_empty() && (looks_secret(trimmed) || secret_line(trimmed).is_some()) {
            HIDDEN.to_owned()
        } else {
            tok.to_owned()
        };
        let scheme_word = trimmed.trim_end_matches(':').to_ascii_lowercase();
        after_scheme = matches!(scheme_word.as_str(), "bearer" | "basic" | "token");
        tokens.push(replaced);
    }
    line = tokens.join(" ");

    if secret_line(&line).is_some() {
        // Fallback for `Header: value` or `name = "secret"` forms across multiple tokens.
        if let Some((left, _)) = line.split_once(':')
            && secret_line(left).is_none()
            && !left.trim().is_empty()
            && !left.contains('/')
        {
            let candidate = format!("{left}: {HIDDEN}");
            if secret_line(&candidate).is_none() {
                return candidate;
            }
        }
        return HIDDEN.to_owned();
    }
    line
}

pub(crate) fn redact_and_cap(s: &mut String, max_bytes: usize) {
    if s.is_empty() {
        return;
    }
    *s = redact_text(s);
    truncate_string_utf8(s, max_bytes);
    if secret_line(s).is_some() {
        HIDDEN.clone_into(s);
        truncate_string_utf8(s, max_bytes);
    }
}

pub(crate) fn redact_opt_and_cap(opt: &mut Option<String>, max_bytes: usize) {
    if let Some(s) = opt.as_mut() {
        redact_and_cap(s, max_bytes);
    }
}

fn sanitize_url(url: &mut String) {
    if !url.is_empty() {
        let redacted = redact_text(url);
        if redacted != *url || !is_safe_http_url(&redacted) {
            url.clear();
        }
    }
}

fn sanitize_opt_url(opt: &mut Option<String>) {
    if let Some(url) = opt.as_mut() {
        sanitize_url(url);
        if url.is_empty() {
            *opt = None;
        }
    }
}

fn sanitize_choices(choices: &mut Vec<String>) {
    choices.truncate(MAX_CHOICES);
    for choice in choices.iter_mut() {
        redact_and_cap(choice, MAX_CHOICE_BYTES);
    }
    choices.retain(|c| !c.trim().is_empty());
}

fn sanitize_previews(previews: &mut Vec<BoardPreviewRef>) {
    previews.retain(|p| is_valid_attachment_id(&p.attachment_id));
    previews.truncate(MAX_PREVIEWS_PER_ITEM);
    for p in previews {
        redact_and_cap(&mut p.title, MAX_HEADLINE_BYTES);
        redact_opt_and_cap(&mut p.mime_type, MAX_HEADLINE_BYTES);
        redact_opt_and_cap(&mut p.sha256, MAX_HEADLINE_BYTES);
    }
}

fn sanitize_project(project: &mut BoardProject) {
    redact_and_cap(&mut project.project_id, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut project.title, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut project.repo_name, MAX_HEADLINE_BYTES);
}

fn sanitize_pr(pr: &mut BoardPr) {
    redact_and_cap(&mut pr.repository, MAX_HEADLINE_BYTES);
    sanitize_url(&mut pr.url);
    redact_and_cap(&mut pr.title, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut pr.review_decision, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut pr.head_branch, MAX_HEADLINE_BYTES);
}

fn sanitize_blocker(blocker: &mut BoardBlocker) {
    if blocker
        .request_id
        .as_deref()
        .is_some_and(|id| !is_valid_t3_id(id))
    {
        blocker.request_id = None;
    }
    if blocker
        .workflow_run_id
        .as_deref()
        .is_some_and(|id| !is_valid_t3_id(id))
    {
        blocker.workflow_run_id = None;
    }
    if blocker
        .workflow_wait_name
        .as_deref()
        .is_some_and(|id| !is_valid_t3_id(id))
    {
        blocker.workflow_wait_name = None;
    }
    redact_and_cap(&mut blocker.headline, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut blocker.detail, MAX_SNIPPET_BYTES);
    sanitize_choices(&mut blocker.choices);
}

fn sanitize_thread(thread: &mut BoardThread) {
    redact_and_cap(&mut thread.project_id, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut thread.title, MAX_HEADLINE_BYTES);
    if thread
        .parent_thread_id
        .as_deref()
        .is_some_and(|id| !is_valid_t3_id(id))
    {
        thread.parent_thread_id = None;
    }
    if thread
        .root_thread_id
        .as_deref()
        .is_some_and(|id| !is_valid_t3_id(id))
    {
        thread.root_thread_id = None;
    }
    if thread
        .relationship
        .as_deref()
        .is_some_and(|r| r != "subagent" && r != "fork")
    {
        thread.relationship = None;
    }
    redact_opt_and_cap(&mut thread.branch, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut thread.updated_at, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut thread.snoozed_until, MAX_HEADLINE_BYTES);
    thread.pull_requests.truncate(MAX_PRS_PER_THREAD);
    for pr in &mut thread.pull_requests {
        sanitize_pr(pr);
    }
    thread.blockers.truncate(MAX_BLOCKERS_PER_THREAD);
    for blocker in &mut thread.blockers {
        sanitize_blocker(blocker);
    }
    sanitize_previews(&mut thread.previews);
    redact_opt_and_cap(&mut thread.last_assistant_snippet, MAX_SNIPPET_BYTES);
}

fn sanitize_need(need: &mut BoardNeedItem) {
    redact_and_cap(&mut need.id, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut need.machine_name, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut need.project_title, MAX_HEADLINE_BYTES);
    if need
        .environment_id
        .as_deref()
        .is_some_and(|id| !is_valid_t3_id(id))
    {
        need.environment_id = None;
    }
    redact_and_cap(&mut need.headline, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut need.context_snippet, MAX_SNIPPET_BYTES);
    sanitize_choices(&mut need.choices);
    if need.can_reply_via_cli && !is_valid_t3_id(&need.thread_id) {
        need.can_reply_via_cli = false;
    }
    if need
        .workflow_run_id
        .as_deref()
        .is_some_and(|id| !is_valid_t3_id(id))
    {
        need.workflow_run_id = None;
    }
    if need
        .workflow_wait_name
        .as_deref()
        .is_some_and(|id| !is_valid_t3_id(id))
    {
        need.workflow_wait_name = None;
    }
    sanitize_previews(&mut need.previews);
    redact_and_cap(&mut need.updated_at, MAX_HEADLINE_BYTES);
}

pub(crate) fn sanitize_workstream(ws: &mut BoardWorkstream) {
    redact_and_cap(&mut ws.id, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut ws.project_id, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut ws.title, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut ws.owned_paths, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut ws.branch, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut ws.thread_ref, MAX_HEADLINE_BYTES);
    sanitize_opt_url(&mut ws.pr_url);
    redact_opt_and_cap(&mut ws.verification, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut ws.review_status, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut ws.notes, MAX_SNIPPET_BYTES);
}

pub(crate) fn sanitize_done_item(done: &mut BoardDoneItem) {
    redact_and_cap(&mut done.id, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut done.project_id, MAX_HEADLINE_BYTES);
    redact_and_cap(&mut done.title, MAX_HEADLINE_BYTES);
    redact_opt_and_cap(&mut done.pr_or_commit, MAX_HEADLINE_BYTES);
    sanitize_opt_url(&mut done.pr_url);
    redact_opt_and_cap(&mut done.notes, MAX_SNIPPET_BYTES);
    redact_opt_and_cap(&mut done.completed_at, MAX_HEADLINE_BYTES);
}

impl MachineBoardReport {
    /// Redacts secrets from every free-text field and enforces strict list cardinality and
    /// UTF-8 byte-length bounds across the entire report.
    pub fn sanitize(&mut self) {
        redact_and_cap(&mut self.machine_name, MAX_HEADLINE_BYTES);

        self.projects.truncate(MAX_PROJECTS);
        for project in &mut self.projects {
            sanitize_project(project);
        }

        self.threads.truncate(MAX_THREADS);
        for thread in &mut self.threads {
            sanitize_thread(thread);
        }

        self.waiting_on_you.truncate(MAX_NEEDS);
        for need in &mut self.waiting_on_you {
            sanitize_need(need);
        }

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

impl BoardActionResult {
    /// Redacts secrets from `message` and caps it at [`MAX_ACTION_MESSAGE_BYTES`].
    pub fn sanitize(&mut self) {
        redact_and_cap(&mut self.message, MAX_ACTION_MESSAGE_BYTES);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::board::model::{BOARD_SCHEMA_VERSION, BlockerKind, PreviewKind};

    #[test]
    fn redact_text_strips_every_secret_class_and_keeps_safe_prose() {
        let slack_webhook = format!(
            "slack https://{}/services/T00000000/B00000000/{}",
            "hooks.slack.com",
            "X".repeat(24)
        );
        let gh_token = format!(
            "Using token {}{}",
            "ghp_", "1234567890abcdef1234567890abcdef for deploy"
        );
        let openai_key = format!(
            "API_KEY={}{}",
            "sk-proj-", "abcdefghijklmnopqrstuvwxyz123456"
        );
        let cases = [
            gh_token.as_str(),
            "Authorization: Bearer supersecretvalue123456",
            openai_key.as_str(),
            "https://alice:hunter2secret@example.com/repo.git",
            "-----BEGIN PRIVATE KEY-----\nMIIEvgIBADANBgkqhkiG9w0BAQEFAASCBK\n-----END PRIVATE KEY-----",
            slack_webhook.as_str(),
        ];
        for sample in cases {
            let clean = redact_text(sample);
            assert_eq!(
                secret_line(&clean),
                None,
                "secret remained after redaction: {clean:?}"
            );
            assert!(!clean.contains("ghp_1234567890"));
            assert!(!clean.contains("supersecretvalue123456"));
            assert!(!clean.contains("sk-proj-abcdef"));
            assert!(!clean.contains("hunter2secret"));
            assert!(!clean.contains("MIIEvgIBADAN"));
            assert!(!clean.contains("XXXXXXXXXXXXXXXXXXXXXXXX"));
        }

        let safe = "PR #135 ready for review on branch feat/work-board-core-and-fs";
        assert_eq!(redact_text(safe), safe);
    }

    #[test]
    fn report_sanitize_enforces_redaction_bounds_and_drops_bad_previews() {
        let mut report = MachineBoardReport {
            schema_version: BOARD_SCHEMA_VERSION,
            machine_id: "laptop".into(),
            machine_name: "Laptop with ghp_1234567890abcdef1234567890abcdef".into(),
            collected_at: 100,
            threads: vec![BoardThread {
                thread_id: "t-1".into(),
                project_id: "p-1".into(),
                title: "🚀".repeat(100),
                relationship: Some("bogus".into()),
                last_assistant_snippet: Some(
                    "Set OPENAI_API_KEY=sk-test-1234567890abcdef1234567890 before running".into(),
                ),
                blockers: vec![BoardBlocker {
                    kind: BlockerKind::AssistantQuestion,
                    request_id: None,
                    headline: "Use Bearer mysecretbearer999?".into(),
                    detail: Some("x".repeat(MAX_SNIPPET_BYTES + 50)),
                    choices: (0..12)
                        .map(|i| format!("Option {i} ghp_1234567890abcdef1234567890abcdef"))
                        .collect(),
                    can_reply_via_cli: true,
                    workflow_run_id: None,
                    workflow_wait_name: None,
                }],
                previews: vec![
                    BoardPreviewRef {
                        attachment_id: "../etc/passwd".into(),
                        kind: PreviewKind::Image,
                        title: "escape".into(),
                        mime_type: None,
                        height: None,
                        sha256: None,
                        size_bytes: None,
                    },
                    BoardPreviewRef {
                        attachment_id: "safe_preview_1".into(),
                        kind: PreviewKind::HtmlRender,
                        title: "ok".into(),
                        mime_type: None,
                        height: None,
                        sha256: None,
                        size_bytes: None,
                    },
                ],
                ..BoardThread::default()
            }],
            ..MachineBoardReport::default()
        };

        report.sanitize();

        assert!(!report.machine_name.contains("ghp_"));
        let thread = &report.threads[0];
        assert!(thread.title.len() <= MAX_HEADLINE_BYTES);
        assert_eq!(thread.relationship, None);
        assert!(
            !thread
                .last_assistant_snippet
                .as_deref()
                .unwrap()
                .contains("sk-test-")
        );
        assert_eq!(thread.previews.len(), 1);
        assert_eq!(thread.previews[0].attachment_id, "safe_preview_1");
        let blocker = &thread.blockers[0];
        assert!(!blocker.headline.contains("mysecretbearer999"));
        assert_eq!(blocker.detail.as_deref().unwrap().len(), MAX_SNIPPET_BYTES);
        assert_eq!(blocker.choices.len(), MAX_CHOICES);
        assert!(blocker.choices.iter().all(|c| !c.contains("ghp_")));
        report.validate().unwrap();
    }
}
