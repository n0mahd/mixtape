//! End-to-end Hub Live Work Board integration tests:
//! - Paired-machine report ingest, preview upload, and strict identity binding
//! - REV-135b server-clock `finished_at` stamping and per-machine lease isolation
//! - Opt-in `remote_actions_enabled` gate (actions never handed out unless opted in)
//! - Sandboxed preview headers (zero `allow-same-origin`, `nosniff`, `no-referrer`)
//! - `/board` Tactile Studio UI, `/` Needs-you banner, nav badge, and `Merged != Done`
//! - `/api/admin/board` & `/api/admin/board/action` CLI parity
//! - Unpair purge removes ephemeral reports, previews, and actions

use std::fs;
use std::os::unix::fs::PermissionsExt as _;

use axum::body::Body;
use axum::http::{Request, StatusCode, header};
use mixtape_core::board::{
    BOARD_SCHEMA_VERSION, BlockerKind, BoardAction, BoardActionEnqueueRequest,
    BoardActionEnqueueResponse, BoardActionResult, BoardAdminSnapshot, BoardDoneItem,
    BoardNeedItem, BoardPreviewRef, BoardProject, BoardReportResponse, BoardThread,
    BoardWorkstream, MachineBoardReport, PreviewKind, ThreadStatus, WorkstreamPhase,
};
use sha2::{Digest as _, Sha256};

use crate::common::{LOGIN, TestHub, urlencode};

const ORIGIN: &str = "https://hub.example.ts.net";

struct BoardHub {
    inner: TestHub,
    laptop_id: String,
    laptop_token: String,
    desktop_token: String,
    cli_token: String,
}

fn hub() -> BoardHub {
    let mut laptop = (String::new(), String::new());
    let mut desktop_token = String::new();
    let mut cli_token = String::new();
    let inner = TestHub::builder().origin(ORIGIN).machine("hub").build_with(
        |writer, _cookie| {
            let l = writer.clients.pair("laptop", "me", None).unwrap();
            let d = writer.clients.pair("desktop", "me", None).unwrap();
            laptop = (l.id, l.token);
            desktop_token = d.token;
            cli_token = writer.tokens.create("workstation").unwrap().1;
        },
        |s| s,
    );
    BoardHub {
        inner,
        laptop_id: laptop.0,
        laptop_token: laptop.1,
        desktop_token,
        cli_token,
    }
}

fn sha256_hex(bytes: &[u8]) -> String {
    let digest = Sha256::digest(bytes);
    digest.iter().fold(String::with_capacity(64), |mut out, b| {
        use std::fmt::Write as _;
        let _ = write!(out, "{b:02x}");
        out
    })
}

fn sample_report(
    machine: &str,
    remote_actions_enabled: bool,
    html_bytes: &[u8],
) -> MachineBoardReport {
    MachineBoardReport {
        schema_version: BOARD_SCHEMA_VERSION,
        machine_id: machine.to_owned(),
        machine_name: machine.to_owned(),
        collected_at: 1_700_000_100,
        remote_actions_enabled,
        projects: vec![BoardProject {
            project_id: "p1".into(),
            title: "mixtape".into(),
            repo_name: "mixtape".into(),
            has_board_md: true,
        }],
        waiting_on_you: vec![BoardNeedItem {
            id: "n-1".into(),
            machine_id: machine.to_owned(),
            machine_name: machine.to_owned(),
            project_title: "mixtape".into(),
            thread_id: "thread-42".into(),
            environment_id: None,
            headline: "Approve Hub Live Work Board rollout?".into(),
            context_snippet: "Verified desktop & mobile layouts.".into(),
            kind: BlockerKind::AssistantQuestion,
            choices: vec!["Ship it".into(), "Hold".into()],
            can_reply_via_cli: true,
            workflow_run_id: None,
            workflow_wait_name: None,
            previews: vec![BoardPreviewRef {
                attachment_id: "att_chart_01".into(),
                kind: PreviewKind::HtmlRender,
                title: "Latency chart".into(),
                mime_type: Some("text/html".into()),
                height: Some(220),
                sha256: Some(sha256_hex(html_bytes)),
                size_bytes: Some(html_bytes.len() as u64),
            }],
            updated_at: "2026-12-11T12:00:00Z".into(),
            source_priority: 30,
        }],
        workstreams: vec![
            BoardWorkstream {
                id: "T-109d".into(),
                project_id: "p1".into(),
                title: "Multi-machine Hub /board".into(),
                phase: WorkstreamPhase::Working,
                branch: Some("feat/work-board-hub-and-sync".into()),
                pr_number: Some(143),
                pr_url: Some("https://github.com/n0mahd/mixtape/pull/143".into()),
                ..BoardWorkstream::default()
            },
            BoardWorkstream {
                id: "T-109c".into(),
                project_id: "p1".into(),
                title: "T3 Code Home Tab UI".into(),
                phase: WorkstreamPhase::MergedAwaitingDeploy,
                pr_number: Some(141),
                notes: Some("Awaiting fleet deploy".into()),
                ..BoardWorkstream::default()
            },
        ],
        recent_done: vec![BoardDoneItem {
            id: "T-109a".into(),
            project_id: "p1".into(),
            title: "Core BoardStore port".into(),
            pr_or_commit: Some("#135".into()),
            completed_at: Some("1h ago".into()),
            ..BoardDoneItem::default()
        }],
        ..MachineBoardReport::default()
    }
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn board_sync_preview_sandbox_actions_banner_and_unpair_purge() {
    let h = hub();
    let html_preview = b"<!doctype html><h1>Sandboxed Latency Chart</h1>";

    // Calm state initially: /board shows calm banner, / hides Needs-you banner.
    let home_empty = h.inner.get("/").await;
    assert_eq!(home_empty.status, StatusCode::OK);
    assert!(!home_empty.text().contains("data-board-overview-banner"));

    let board_empty = h.inner.get("/board").await;
    assert_eq!(board_empty.status, StatusCode::OK);
    assert!(board_empty.text().contains("All clear"));
    // /board carries frame-src 'self' for sandboxed previews.
    let board_csp = board_empty.headers[header::CONTENT_SECURITY_POLICY]
        .to_str()
        .unwrap();
    assert!(board_csp.contains("frame-src 'self'"), "{board_csp}");

    // Unauthenticated machine report is refused with 401.
    let unauth = h
        .inner
        .send(
            Request::post("/api/board/report")
                .header("tailscale-user-login", LOGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from("{}"))
                .unwrap(),
        )
        .await;
    assert_eq!(unauth.status, StatusCode::UNAUTHORIZED);

    // Paired machine reports with remote_actions_enabled = false first.
    let mut report = sample_report("spoofed-other", false, html_preview);
    let r = h
        .inner
        .send(
            Request::post("/api/board/report")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", h.laptop_token))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(serde_json::to_vec(&report).unwrap()))
                .unwrap(),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK);
    let ans: BoardReportResponse = serde_json::from_str(&r.text()).unwrap();
    assert!(ans.changed);
    assert_eq!(ans.missing_previews, vec!["att_chart_01.html"]);
    assert_eq!(ans.actions.len(), 0);

    // Ephemeral state lives strictly under <state_dir>/board/ with 0700/0600 permissions (never git).
    let board_dir = h.inner.state_dir.join("board");
    assert_eq!(
        fs::symlink_metadata(&board_dir)
            .unwrap()
            .permissions()
            .mode()
            & 0o777,
        0o700
    );
    assert!(!h.inner.knowledge.join("board").exists());

    // Upload the missing preview attachment.
    let put = h
        .inner
        .send(
            Request::put("/api/board/previews/att_chart_01.html")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", h.laptop_token))
                .body(Body::from(html_preview.as_slice()))
                .unwrap(),
        )
        .await;
    assert_eq!(put.status, StatusCode::OK);

    // Preview route enforces strict sandbox headers (ZERO allow-same-origin!).
    let preview = h.inner.get("/board/preview/laptop/att_chart_01.html").await;
    assert_eq!(preview.status, StatusCode::OK);
    let csp = preview.headers[header::CONTENT_SECURITY_POLICY]
        .to_str()
        .unwrap();
    assert!(
        csp.starts_with("sandbox allow-scripts allow-forms; default-src 'none';"),
        "{csp}"
    );
    assert!(!csp.contains("allow-same-origin"), "{csp}");
    assert_eq!(preview.headers[header::X_CONTENT_TYPE_OPTIONS], "nosniff");
    assert_eq!(preview.headers[header::REFERRER_POLICY], "no-referrer");
    assert_eq!(preview.text(), String::from_utf8_lossy(html_preview));

    // Overview (/) now shows the compact Needs-you banner & nav badge.
    let home_live = h.inner.get("/").await;
    assert_eq!(home_live.status, StatusCode::OK);
    let home_html = home_live.text();
    assert!(
        home_html.contains("data-board-overview-banner"),
        "{home_html}"
    );
    assert!(home_html.contains("Approve Hub Live Work Board rollout?"));
    assert!(home_html.contains("nav-badge"));

    // /board shows read-only remote-actions hint while laptop has remote_actions_enabled = false,
    // and separates Merged — awaiting deploy from Done (recent).
    let board_ro = h.inner.get("/board").await;
    let ro_html = board_ro.text();
    assert!(ro_html.contains("Enable remote replies on"));
    assert!(ro_html.contains("mxtp board remote-actions enable"));
    assert!(ro_html.contains("Merged — awaiting deploy"));
    assert!(ro_html.contains("Done (recent)"));
    assert!(ro_html.contains("/board/preview/laptop/att_chart_01.html"));

    // Enqueueing an action while laptop has remote_actions_enabled = false is refused cleanly.
    let refused_enqueue = h
        .inner
        .send(
            Request::post("/api/admin/board/action")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", h.cli_token))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    serde_json::to_vec(&BoardActionEnqueueRequest {
                        target_machine_id: "laptop".into(),
                        action: BoardAction::ReplyThread {
                            thread_id: "thread-42".into(),
                            message: "Ship it".into(),
                        },
                    })
                    .unwrap(),
                ))
                .unwrap(),
        )
        .await;
    assert_eq!(refused_enqueue.status, StatusCode::BAD_REQUEST);

    // Now laptop opts in (`remote_actions_enabled = true`) and reports again.
    report.collected_at += 10;
    report.remote_actions_enabled = true;
    let r2 = h
        .inner
        .send(
            Request::post("/api/board/report")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", h.laptop_token))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(serde_json::to_vec(&report).unwrap()))
                .unwrap(),
        )
        .await;
    assert_eq!(r2.status, StatusCode::OK);
    let ans2: BoardReportResponse = serde_json::from_str(&r2.text()).unwrap();
    assert!(ans2.changed);
    assert_eq!(ans2.missing_previews, Vec::<String>::new());

    // Owner queues a reply via POST /board/action (passkey session + CSRF + Origin).
    let form_body = format!(
        "csrf={}&machine=laptop&action_type=reply_thread&thread_id=thread-42&message={}",
        urlencode(&h.inner.csrf),
        urlencode("Ship it now")
    );
    let queued = h
        .inner
        .send(
            Request::post("/board/action")
                .header("tailscale-user-login", LOGIN)
                .header(header::COOKIE, &h.inner.cookie)
                .header(header::ORIGIN, ORIGIN)
                .header(header::ACCEPT, "application/json")
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(form_body))
                .unwrap(),
        )
        .await;
    assert_eq!(queued.status, StatusCode::OK, "{}", queued.text());
    let queued_resp: BoardActionEnqueueResponse = serde_json::from_str(&queued.text()).unwrap();
    assert!(queued_resp.ok);
    assert_eq!(queued_resp.target_machine_id, "laptop");

    // Laptop claims the action on its next report.
    report.collected_at += 10;
    let r3 = h
        .inner
        .send(
            Request::post("/api/board/report")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", h.laptop_token))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(serde_json::to_vec(&report).unwrap()))
                .unwrap(),
        )
        .await;
    assert_eq!(r3.status, StatusCode::OK);
    let ans3: BoardReportResponse = serde_json::from_str(&r3.text()).unwrap();
    assert_eq!(ans3.actions.len(), 1);
    assert_eq!(ans3.actions[0].id, queued_resp.id);

    // Cross-machine isolation: desktop cannot submit a result for laptop's claimed action!
    let hijack = h
        .inner
        .send(
            Request::post(format!("/api/board/actions/{}/result", queued_resp.id))
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", h.desktop_token))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    serde_json::to_vec(&BoardActionResult {
                        id: queued_resp.id.clone(),
                        ok: true,
                        message: "hijack".into(),
                        finished_at: u64::MAX,
                    })
                    .unwrap(),
                ))
                .unwrap(),
        )
        .await;
    assert_eq!(hijack.status, StatusCode::CONFLICT);

    // REV-135b: Laptop sends a bogus far-future `finished_at = u64::MAX`; Hub MUST overwrite
    // `finished_at` with Hub's server clock so the valid lease succeeds and records real time!
    let res_post = h
        .inner
        .send(
            Request::post(format!("/api/board/actions/{}/result", queued_resp.id))
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", h.laptop_token))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    serde_json::to_vec(&BoardActionResult {
                        id: queued_resp.id.clone(),
                        ok: true,
                        message: "Replied cleanly".into(),
                        finished_at: u64::MAX,
                    })
                    .unwrap(),
                ))
                .unwrap(),
        )
        .await;
    assert_eq!(res_post.status, StatusCode::OK, "{}", res_post.text());

    // Admin API reflects the machine, report, and server-clock-stamped action result.
    let admin = h
        .inner
        .send(
            Request::get("/api/admin/board")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", h.cli_token))
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(admin.status, StatusCode::OK);
    let snap: BoardAdminSnapshot = serde_json::from_str(&admin.text()).unwrap();
    assert_eq!(snap.machines.len(), 1);
    assert_eq!(snap.machines[0].machine_id, "laptop");
    assert_eq!(snap.recent_results.len(), 1);
    assert_eq!(snap.recent_results[0].id, queued_resp.id);
    assert!(
        snap.recent_results[0].finished_at < u64::MAX / 2,
        "finished_at must be stamped from Hub server clock"
    );

    // Unpairing laptop purges its ephemeral board report and preview files immediately.
    let unpair = h
        .inner
        .send(
            Request::post(format!("/machines/{}/remove", h.laptop_id))
                .header("tailscale-user-login", LOGIN)
                .header(header::COOKIE, &h.inner.cookie)
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!("csrf={}", urlencode(&h.inner.csrf))))
                .unwrap(),
        )
        .await;
    assert!(unpair.status.is_redirection());
    let preview_gone = h.inner.get("/board/preview/laptop/att_chart_01.html").await;
    assert_eq!(preview_gone.status, StatusCode::NOT_FOUND);
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn board_err_query_uses_fixed_allowlist_ignores_remote_actions_query_and_avoids_slug_collisions()
 {
    let mut mac_hyphen = (String::new(), String::new());
    let mut mac_space = (String::new(), String::new());
    let mut cli_token = String::new();
    let inner = TestHub::builder().origin(ORIGIN).machine("hub").build_with(
        |writer, _cookie| {
            let a = writer.clients.pair("my-mac", "me", None).unwrap();
            let b = writer.clients.pair("my mac", "me", None).unwrap();
            mac_hyphen = (a.id, a.token);
            mac_space = (b.id, b.token);
            cli_token = writer.tokens.create("workstation").unwrap().1;
        },
        |s| s,
    );

    // 1. Arbitrary `?err=` values MUST NOT be reflected inside `<p role="alert">`.
    let injected = inner.get("/board?err=arbitrary-spoofed-alert-999").await;
    assert_eq!(injected.status, StatusCode::OK);
    let injected_html = injected.text();
    assert!(!injected_html.contains("arbitrary-spoofed-alert-999"));
    assert!(!injected_html.contains("role=\"alert\""));

    // Allowlisted `?err=` code renders a static plain-English alert with zero backticks.
    let known_err = inner.get("/board?err=remote-disabled").await;
    assert_eq!(known_err.status, StatusCode::OK);
    let known_html = known_err.text();
    assert!(known_html.contains("role=\"alert\""));
    assert!(known_html.contains("Remote replies are disabled on that machine."));
    assert!(!known_html.contains('`'));

    // 2. `?remote_actions=true` query param MUST NOT override `remote_actions_enabled: false`.
    let html_a = b"<!doctype html><h1>Hyphen Mac</h1>";
    let html_b = b"<!doctype html><h1>Space Mac</h1>";
    let report_a = sample_report("my-mac", false, html_a);
    let report_b = sample_report("my mac", false, html_b);

    let ra = inner
        .send(
            Request::post("/api/board/report?remote_actions=true")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", mac_hyphen.1))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(serde_json::to_vec(&report_a).unwrap()))
                .unwrap(),
        )
        .await;
    assert_eq!(ra.status, StatusCode::OK);

    let rb = inner
        .send(
            Request::post("/api/board/report")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", mac_space.1))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(serde_json::to_vec(&report_b).unwrap()))
                .unwrap(),
        )
        .await;
    assert_eq!(rb.status, StatusCode::OK);

    // Both colliding machines must keep distinct machine_ids and remote_actions_enabled == false.
    let snap_resp = inner
        .send(
            Request::get("/api/admin/board")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {cli_token}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(snap_resp.status, StatusCode::OK);
    let snap: BoardAdminSnapshot = serde_json::from_str(&snap_resp.text()).unwrap();
    assert_eq!(snap.machines.len(), 2, "{:?}", snap.machines);
    let id_hyphen = snap
        .machines
        .iter()
        .find(|m| m.machine_name == "my-mac")
        .expect("my-mac")
        .machine_id
        .clone();
    let id_space = snap
        .machines
        .iter()
        .find(|m| m.machine_name == "my mac")
        .expect("my mac")
        .machine_id
        .clone();
    assert_eq!(id_hyphen, "my-mac");
    assert_ne!(id_hyphen, id_space);
    assert!(id_space.starts_with("my-mac-"), "{id_space}");
    assert!(
        !snap
            .machines
            .iter()
            .find(|m| m.machine_name == "my-mac")
            .unwrap()
            .remote_actions_enabled,
        "?remote_actions=true query override must be ignored"
    );

    // Enqueue error JSON and HTML redirect contain zero backticks and use static error code.
    let err_json = inner
        .send(
            Request::post("/api/admin/board/action")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {cli_token}"))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    serde_json::to_vec(&BoardActionEnqueueRequest {
                        target_machine_id: id_hyphen.clone(),
                        action: BoardAction::ReplyThread {
                            thread_id: "thread-42".into(),
                            message: "Ship it".into(),
                        },
                    })
                    .unwrap(),
                ))
                .unwrap(),
        )
        .await;
    assert_eq!(err_json.status, StatusCode::BAD_REQUEST);
    assert!(!err_json.text().contains('`'), "{}", err_json.text());

    let err_redir = inner
        .send(
            Request::post("/board/action")
                .header("tailscale-user-login", LOGIN)
                .header(header::COOKIE, &inner.cookie)
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!(
                    "csrf={}&machine={}&action_type=reply_thread&thread_id=thread-42&message=Hi",
                    urlencode(&inner.csrf),
                    urlencode(&id_hyphen),
                )))
                .unwrap(),
        )
        .await;
    assert_eq!(err_redir.status, StatusCode::SEE_OTHER);
    assert_eq!(
        err_redir.headers[header::LOCATION],
        "/board?err=remote-disabled"
    );

    // Both colliding machines can upload and serve distinct previews without overwriting each other.
    for (token, bytes) in [
        (&mac_hyphen.1, html_a.as_slice()),
        (&mac_space.1, html_b.as_slice()),
    ] {
        let put = inner
            .send(
                Request::put("/api/board/previews/att_chart_01.html")
                    .header("tailscale-user-login", LOGIN)
                    .header(header::AUTHORIZATION, format!("Bearer {token}"))
                    .body(Body::from(bytes))
                    .unwrap(),
            )
            .await;
        assert_eq!(put.status, StatusCode::OK);
    }
    let pa = inner
        .get(&format!("/board/preview/{id_hyphen}/att_chart_01.html"))
        .await;
    let pb = inner
        .get(&format!("/board/preview/{id_space}/att_chart_01.html"))
        .await;
    assert_eq!(pa.text(), String::from_utf8_lossy(html_a));
    assert_eq!(pb.text(), String::from_utf8_lossy(html_b));

    // Collision-safe `is_this_machine` matching: MixtapeClient/<mac_space.0> matches ONLY `my mac`.
    let space_ua = format!("Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/{}", mac_space.0);
    let board_space = inner
        .send(
            Request::get("/board")
                .header("tailscale-user-login", LOGIN)
                .header(header::USER_AGENT, &space_ua)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(board_space.status, StatusCode::OK);
    let space_html = board_space.text();
    assert!(space_html.contains("Enable on this machine"));
    assert!(space_html.contains(
        "Enable remote replies on <strong>my-mac</strong> in Mixtape Desktop → This machine"
    ));
    assert!(
        !space_html.contains("Enable remote replies on <strong>my mac</strong> in Mixtape Desktop")
    );
}

#[tokio::test]
async fn board_page_hides_actively_snoozed_threads_and_shows_expired_snoozes() {
    let h = hub();
    let report = MachineBoardReport {
        schema_version: BOARD_SCHEMA_VERSION,
        machine_id: "laptop".into(),
        machine_name: "laptop".into(),
        collected_at: 1_700_000_200,
        remote_actions_enabled: false,
        projects: vec![BoardProject {
            project_id: "p-snooze".into(),
            title: "demo-app".into(),
            repo_name: "demo-app".into(),
            has_board_md: false,
        }],
        threads: vec![
            BoardThread {
                thread_id: "t-snoozed-forever".into(),
                project_id: "p-snooze".into(),
                title: "Indefinitely Snoozed Coordinator".into(),
                status: ThreadStatus::Active,
                unsettled: true,
                snoozed_until: Some("9999-12-31T23:59:59.000Z".into()),
                updated_at: "2026-12-11T12:00:00Z".into(),
                ..BoardThread::default()
            },
            BoardThread {
                thread_id: "t-snoozed-expired".into(),
                project_id: "p-snooze".into(),
                title: "Expired Snooze Thread".into(),
                status: ThreadStatus::Active,
                unsettled: true,
                snoozed_until: Some("2020-01-01T00:00:00.000Z".into()),
                updated_at: "2026-12-11T12:05:00Z".into(),
                ..BoardThread::default()
            },
        ],
        waiting_on_you: vec![
            BoardNeedItem {
                id: "need-snoozed-hub".into(),
                machine_id: "laptop".into(),
                machine_name: "laptop".into(),
                project_title: "demo-app".into(),
                thread_id: "t-snoozed-forever".into(),
                environment_id: None,
                headline: "Hidden Snoozed Need".into(),
                context_snippet: String::new(),
                kind: BlockerKind::AssistantQuestion,
                choices: Vec::new(),
                can_reply_via_cli: true,
                workflow_run_id: None,
                workflow_wait_name: None,
                previews: Vec::new(),
                updated_at: "2026-12-11T12:00:00Z".into(),
                source_priority: 30,
            },
            BoardNeedItem {
                id: "need-expired-hub".into(),
                machine_id: "laptop".into(),
                machine_name: "laptop".into(),
                project_title: "demo-app".into(),
                thread_id: "t-snoozed-expired".into(),
                environment_id: None,
                headline: "Visible Expired Snooze Need".into(),
                context_snippet: String::new(),
                kind: BlockerKind::AssistantQuestion,
                choices: Vec::new(),
                can_reply_via_cli: true,
                workflow_run_id: None,
                workflow_wait_name: None,
                previews: Vec::new(),
                updated_at: "2026-12-11T12:05:00Z".into(),
                source_priority: 30,
            },
        ],
        ..MachineBoardReport::default()
    };

    let post = h
        .inner
        .send(
            Request::post("/api/board/report")
                .header("tailscale-user-login", LOGIN)
                .header(header::AUTHORIZATION, format!("Bearer {}", h.laptop_token))
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(serde_json::to_vec(&report).unwrap()))
                .unwrap(),
        )
        .await;
    assert_eq!(post.status, StatusCode::OK);

    let page = h.inner.get("/board").await;
    assert_eq!(page.status, StatusCode::OK);
    let html = page.text();
    assert!(!html.contains("Indefinitely Snoozed Coordinator"), "{html}");
    assert!(!html.contains("Hidden Snoozed Need"), "{html}");
    assert!(html.contains("Expired Snooze Thread"), "{html}");
    assert!(html.contains("Visible Expired Snooze Need"), "{html}");
}

#[tokio::test]
async fn board_page_shows_this_machine_cta_only_for_matching_desktop_client() {
    let h = hub();
    let html_preview = b"<!doctype html><h1>Preview</h1>";

    let laptop_report = sample_report("laptop", false, html_preview);
    let mut desktop_report = sample_report("desktop", false, html_preview);
    desktop_report.waiting_on_you[0].id = "n-desktop".into();
    desktop_report.waiting_on_you[0].headline = "Desktop decision waiting".into();

    for (token, report) in [
        (&h.laptop_token, &laptop_report),
        (&h.desktop_token, &desktop_report),
    ] {
        let post = h
            .inner
            .send(
                Request::post("/api/board/report")
                    .header("tailscale-user-login", LOGIN)
                    .header(header::AUTHORIZATION, format!("Bearer {token}"))
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(serde_json::to_vec(report).unwrap()))
                    .unwrap(),
            )
            .await;
        assert_eq!(post.status, StatusCode::OK);
    }

    // Regular browser: neither machine gets the local Desktop CTA; both point to Mixtape Desktop -> This machine.
    let browser = h.inner.get("/board").await;
    assert_eq!(browser.status, StatusCode::OK);
    let browser_html = browser.text();
    assert!(!browser_html.contains("/_desktop/this-machine#work-board"));
    assert!(browser_html.contains(
        "Enable remote replies on <strong>laptop</strong> in Mixtape Desktop → This machine"
    ));
    assert!(browser_html.contains(
        "Enable remote replies on <strong>desktop</strong> in Mixtape Desktop → This machine"
    ));

    // Viewing from Mixtape Desktop on `laptop`: laptop gets the 1-click CTA, desktop stays remote guidance.
    let desktop_ua = format!("Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/{}", h.laptop_id);
    let in_app = h
        .inner
        .send(
            Request::get("/board")
                .header("tailscale-user-login", LOGIN)
                .header(header::USER_AGENT, &desktop_ua)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(in_app.status, StatusCode::OK);
    let app_html = in_app.text();
    assert!(app_html.contains("href=\"/_desktop/this-machine#work-board\""));
    assert!(app_html.contains("Enable on this machine"));
    assert!(
        !app_html.contains("Enable remote replies on <strong>laptop</strong> in Mixtape Desktop")
    );
    assert!(app_html.contains(
        "Enable remote replies on <strong>desktop</strong> in Mixtape Desktop → This machine"
    ));

    // /_desktop/this-machine renders the Work Board remote replies card in Desktop v2 and CLI fallback in browsers.
    let tm_app = h
        .inner
        .send(
            Request::get("/_desktop/this-machine")
                .header("tailscale-user-login", LOGIN)
                .header(header::USER_AGENT, &desktop_ua)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(tm_app.status, StatusCode::OK);
    let tm_html = tm_app.text();
    assert!(tm_html.contains("id=\"work-board\""));
    assert!(tm_html.contains("id=\"tm-board-toggle\""));
    assert!(tm_html.contains("id=\"tm-focus-bar-board\""));
    assert!(tm_html.contains("Back to Board"));
    assert!(tm_html.contains("mxtp board remote-actions enable"));

    let tm_browser = h.inner.get("/_desktop/this-machine").await;
    assert_eq!(tm_browser.status, StatusCode::OK);
    assert!(
        tm_browser
            .text()
            .contains("mxtp board remote-actions enable")
    );
}
