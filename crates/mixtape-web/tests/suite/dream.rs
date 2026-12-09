//! End-to-end HTTP tests for Dreaming policy (`mixtape/dream.toml`), `/memory` UI card,
//! `POST /memory/dream`, `POST /api/dream/report`, and `GET /api/dream/status`.

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::PathBuf;
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::distribution::{HarnessReport, Report};
use mixtape_core::dream::{DREAM_FILE, DreamAgent, DreamCadence, DreamConfig, DreamMode};
use mixtape_core::kernel::HarnessKind;
use mixtape_fs::Sources;
use mixtape_web::clients::Build;
use mixtape_web::{Access, AppState, Writer, router};
use serde_json::{Value, json};
use tower::ServiceExt;

use crate::common::git;
use crate::serve;

fn recent_ts() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap()
        .as_secs()
        .saturating_sub(60)
}

const ORIGIN: &str = "https://hub.example.ts.net";
const LOGIN: &str = "owner@github";

struct Hub {
    _tmp: tempfile::TempDir,
    knowledge: PathBuf,
    state: PathBuf,
    app: axum::Router,
    writer_cookie: String,
    writer_csrf: String,
    laptop: (String, String),
    workstation: (String, String),
}

fn init_knowledge_and_state() -> (tempfile::TempDir, PathBuf, PathBuf, PathBuf) {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    fs::create_dir_all(&knowledge).unwrap();
    git(&knowledge, &["init", "-q", "-b", "main"]);
    git(&knowledge, &["config", "user.name", "Test"]);
    git(&knowledge, &["config", "user.email", "test@example.com"]);
    fs::write(knowledge.join("AGENTS.md"), "# Rules\n").unwrap();
    git(&knowledge, &["add", "-A"]);
    git(&knowledge, &["commit", "-q", "-m", "start"]);
    let state = home.join("state");
    fs::create_dir_all(&state).unwrap();
    fs::set_permissions(&state, fs::Permissions::from_mode(0o700)).unwrap();
    (tmp, home, knowledge, state)
}

fn harness_report(kind: HarnessKind, present: bool) -> HarnessReport {
    HarnessReport {
        kind,
        present,
        skills_from_mixtape: 0,
        skills_outside: 0,
        broken: 0,
        instructions: if present { "linked" } else { "missing" }.to_owned(),
        hooks_managed: 0,
        agents_from_mixtape: 0,
        mcp_from_mixtape: 0,
        mcp_servers: Vec::new(),
        mcp_by_hand: Vec::new(),
    }
}

fn setup_hub() -> (Hub, String) {
    let (tmp, home, knowledge, state) = init_knowledge_and_state();
    let sources = Sources {
        home,
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &state, Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    let grant = writer.test_grant(&cookie, "dream_config");
    let laptop = writer.clients.pair("laptop", "me", None).unwrap();
    let workstation = writer.clients.pair("workstation", "me", None).unwrap();
    writer
        .clients
        .record(
            &laptop.id,
            Some(Report {
                release: Some(1),
                at: 1_700_000_000,
                harnesses: vec![
                    harness_report(HarnessKind::ClaudeCode, true),
                    harness_report(HarnessKind::Codex, false),
                ],
                ..Default::default()
            }),
            &Build::default(),
        )
        .unwrap();

    let app = serve::hub(
        AppState::new(sources, "hub", Vec::new(), Some(writer)),
        LOGIN,
    );
    (
        Hub {
            _tmp: tmp,
            knowledge,
            state,
            app,
            writer_cookie: cookie,
            writer_csrf: csrf,
            laptop: (laptop.id, laptop.token),
            workstation: (workstation.id, workstation.token),
        },
        grant,
    )
}

async fn send(app: &axum::Router, req: Request<Body>) -> (StatusCode, HeaderMap, String) {
    let res = app.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let headers = res.headers().clone();
    let body = to_bytes(res.into_body(), 1 << 22).await.unwrap();
    (status, headers, String::from_utf8_lossy(&body).into_owned())
}

fn owner_get(uri: &str, cookie: &str) -> Request<Body> {
    Request::get(uri)
        .header("tailscale-user-login", LOGIN)
        .header(header::COOKIE, cookie)
        .body(Body::empty())
        .unwrap()
}

fn owner_post(uri: &str, cookie: &str, form: &str) -> Request<Body> {
    Request::post(uri)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, cookie)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from(form.to_owned()))
        .unwrap()
}

fn client_post_json(uri: &str, token: Option<&str>, body: &Value) -> Request<Body> {
    let mut b = Request::post(uri)
        .header("tailscale-user-login", LOGIN)
        .header(header::CONTENT_TYPE, "application/json");
    if let Some(t) = token {
        b = b.header(header::AUTHORIZATION, format!("Bearer {t}"));
    }
    b.body(Body::from(body.to_string())).unwrap()
}

fn client_get(uri: &str, token: Option<&str>) -> Request<Body> {
    let mut b = Request::get(uri).header("tailscale-user-login", LOGIN);
    if let Some(t) = token {
        b = b.header(header::AUTHORIZATION, format!("Bearer {t}"));
    }
    b.body(Body::empty()).unwrap()
}

#[tokio::test]
async fn memory_page_renders_dreaming_card_off_by_default_with_zero_plumbing_prose() {
    let (hub, _grant) = setup_hub();
    let (status, _, body) = send(&hub.app, owner_get("/memory", &hub.writer_cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.contains("id=\"dreaming\""), "Dreaming card missing");
    assert!(body.contains("Dreaming"), "Dreaming title missing");
    assert!(
        body.contains("Reviews recent sessions in the background to merge notes"),
        "Dreaming 1-liner missing"
    );
    assert!(
        body.contains(r#"aria-checked="false""#),
        "Dreaming should be Off by default"
    );
    assert!(
        !body.contains("mixtape/dream.toml") && !body.contains("dream-runs.json"),
        "UI must never mention internal storage plumbing"
    );
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn enabling_dreaming_requires_passkey_verification_and_disabling_is_one_click() {
    let (_tmp, home, knowledge, state) = init_knowledge_and_state();
    let sources = Sources {
        home,
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &state, Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    let _laptop = writer.clients.pair("laptop", "me", None).unwrap();

    let app = serve::hub(
        AppState::new(sources, "hub", Vec::new(), Some(writer)),
        LOGIN,
    );

    // 1. Fresh passkey sign-in IS within the 24h verification window and can enable Dreaming.
    let (status, headers, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&update=1&cadence=both&session_threshold=20&machine=laptop&agent=claude-code"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let loc = headers.get(header::LOCATION).unwrap().to_str().unwrap();
    assert!(loc.starts_with("/memory?saved=") && loc.ends_with("#dreaming"));

    let saved: DreamConfig =
        toml::from_str(&fs::read_to_string(knowledge.join(DREAM_FILE)).unwrap()).unwrap();
    assert_eq!(
        saved,
        DreamConfig {
            enabled: true,
            cadence: DreamCadence::Both,
            session_threshold: 20,
            deep_interval_days: 30,
            machine: Some("laptop".to_owned()),
            agent: Some(DreamAgent::ClaudeCode),
        }
    );

    // 2. Invalid inputs (out-of-range threshold or unknown agent) are rejected cleanly.
    let (status, _, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!("csrf={csrf}&enabled=1&session_threshold=0"),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    let (status, _, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!("csrf={csrf}&enabled=1&agent=bash"),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    // 3. Lock sensitive-action verification; disabling Dreaming is STILL 1-click without passkey.
    let (status, _, _) = send(
        &app,
        owner_post("/settings/passkey-lock", &cookie, &format!("csrf={csrf}")),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let (status, headers, _) = send(
        &app,
        owner_post("/memory/dream", &cookie, &format!("csrf={csrf}&enabled=0")),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(
        headers
            .get(header::LOCATION)
            .unwrap()
            .to_str()
            .unwrap()
            .starts_with("/memory?saved=")
    );

    let after_off: DreamConfig =
        toml::from_str(&fs::read_to_string(knowledge.join(DREAM_FILE)).unwrap()).unwrap();
    assert!(!after_off.enabled);

    // 4. Locked session CANNOT re-enable Dreaming without passkey verification.
    let (status, _, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&cadence=both&session_threshold=20&machine=laptop&agent=claude-code"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let still_off: DreamConfig =
        toml::from_str(&fs::read_to_string(knowledge.join(DREAM_FILE)).unwrap()).unwrap();
    assert!(!still_off.enabled);
    assert_eq!(after_off.machine.as_deref(), Some("laptop"));
    assert_eq!(after_off.agent, Some(DreamAgent::ClaudeCode));
}

#[tokio::test]
async fn report_and_status_enforce_client_auth_and_validation() {
    let (hub, _grant) = setup_hub();

    let (status, _, _) = send(&hub.app, client_get("/api/dream/status", None)).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);

    let now = recent_ts();
    let payload = json!({
        "at": now,
        "machine": "laptop",
        "agent": "claude-code",
        "mode": "deep",
        "ok": true,
        "summary": "Merged 2 notes.",
        "sessions_scanned": 16
    });
    let (status, _, _) = send(
        &hub.app,
        client_post_json("/api/dream/report", None, &payload),
    )
    .await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);

    // Unauthenticated callers with missing Content-Type or malformed JSON must still get 401
    // (never 415/400/422 with schema details).
    let raw_malformed = Request::post("/api/dream/report")
        .header("tailscale-user-login", LOGIN)
        .body(Body::from("{not valid json"))
        .unwrap();
    let (status, _, _) = send(&hub.app, raw_malformed).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);

    let (status, _, _) = send(
        &hub.app,
        client_post_json("/api/dream/report", Some("0".repeat(64).as_str()), &payload),
    )
    .await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);

    // Authenticated caller with malformed JSON gets plain 400.
    let bad_json = Request::post("/api/dream/report")
        .header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {}", hub.laptop.1))
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from("{not json"))
        .unwrap();
    let (status, _, _) = send(&hub.app, bad_json).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    // Mismatched machine (workstation token reporting as laptop) -> 403.
    let (status, _, _) = send(
        &hub.app,
        client_post_json("/api/dream/report", Some(&hub.workstation.1), &payload),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);

    // Zero or far-future timestamps -> 400.
    let future = json!({
        "at": u64::MAX,
        "machine": "laptop",
        "agent": "claude-code",
        "mode": "deep",
        "ok": true,
        "summary": "Pin attempt",
        "sessions_scanned": 1
    });
    let (status, _, _) = send(
        &hub.app,
        client_post_json("/api/dream/report", Some(&hub.laptop.1), &future),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    // Oversized summary -> 400.
    let big = json!({
        "at": now,
        "machine": "laptop",
        "agent": "claude-code",
        "mode": "light",
        "ok": true,
        "summary": "x".repeat(5000),
        "sessions_scanned": 1
    });
    let (status, _, _) = send(
        &hub.app,
        client_post_json("/api/dream/report", Some(&hub.laptop.1), &big),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn report_masks_secrets_persists_across_reloads_and_renders_on_memory() {
    let (hub, grant) = setup_hub();
    let ts = recent_ts();

    let (status, _, _) = send(
        &hub.app,
        owner_post(
            "/memory/dream",
            &hub.writer_cookie,
            &format!(
                "csrf={}&grant={grant}&enabled=1&update=1&cadence=both&session_threshold=15&machine=laptop&agent=claude-code",
                hub.writer_csrf
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let payload = json!({
        "at": ts,
        "machine": "laptop",
        "agent": "claude-code",
        "mode": "deep",
        "ok": true,
        "summary": "Merged 2 notes. Saw API_KEY=sk_live_secret_value_12345 and Bearer tok_very_secret_token_987654321",
        "sessions_scanned": 16,
        "notes_before": 14,
        "notes_after": 12
    });
    let (status, _, _) = send(
        &hub.app,
        client_post_json("/api/dream/report", Some(&hub.laptop.1), &payload),
    )
    .await;
    assert_eq!(status, StatusCode::NO_CONTENT);

    // Stored file is mode 0600 and holds no raw secrets.
    let runs_path = hub.state.join("dream-runs.json");
    assert_eq!(
        fs::metadata(&runs_path).unwrap().permissions().mode() & 0o777,
        0o600
    );
    let raw_file = fs::read_to_string(&runs_path).unwrap();
    assert!(!raw_file.contains("sk_live_secret_value_12345"));
    assert!(!raw_file.contains("tok_very_secret_token_987654321"));
    assert!(raw_file.contains("Merged 2 notes."));

    // GET /api/dream/status works with client bearer token and passkey session.
    let (status, _, body) = send(
        &hub.app,
        client_get("/api/dream/status", Some(&hub.laptop.1)),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    let parsed: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(parsed["enabled"], true);
    assert_eq!(parsed["cadence"], "both");
    assert_eq!(parsed["session_threshold"], 15);
    assert_eq!(parsed["deep_interval_days"], 30);
    assert_eq!(parsed["machine"], "laptop");
    assert_eq!(parsed["agent"], "claude-code");
    assert_eq!(parsed["last_deep_at"], ts);
    assert_eq!(parsed["last_run"]["mode"], "deep");
    assert!(
        !parsed["last_run"]["summary"]
            .as_str()
            .unwrap()
            .contains("sk_live_secret_value_12345")
    );

    let (status, _, _) = send(&hub.app, owner_get("/api/dream/status", &hub.writer_cookie)).await;
    assert_eq!(status, StatusCode::OK);

    // /memory renders On state, non-redundant cadence labels, per-machine availability data,
    // installed agent status, helper note, and latest run strip.
    let (status, _, html) = send(&hub.app, owner_get("/memory", &hub.writer_cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains("Weekly or by session count"));
    assert!(html.contains("By session count"));
    assert!(!html.contains("Weekly or every 15 sessions"));
    assert!(html.contains(
        r#"value="laptop" data-installed-agents="claude-code" data-missing-agents="codex""#
    ));
    assert!(html.contains(r#"data-agent-name="Claude Code""#));
    assert!(html.contains("Claude Code (installed)"));
    assert!(html.contains("Codex (not installed)"));
    assert!(html.contains("data-dream-agent-warn hidden"));
    assert!(
        html.contains("Automatic passes run Light consolidation and a Deep audit every 30 days.")
    );
    assert!(html.contains("Last dreamed: "));
    assert!(html.contains("(Deep, laptop)"));
    assert!(html.contains("Merged 2 notes."));
    assert!(!html.contains("sk_live_secret_value_12345"));
    assert!(!html.contains("mixtape/dream.toml") && !html.contains("dream-runs.json"));

    // Persists across a full hub restart.
    let sources2 = Sources {
        home: hub.knowledge.parent().unwrap().to_path_buf(),
        knowledge: hub.knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer2 = Writer::open(ORIGIN, &hub.state, Duration::from_mins(30)).unwrap();
    let app2 = serve::hub(
        AppState::new(sources2, "hub", Vec::new(), Some(writer2)),
        LOGIN,
    );
    let (status, _, body2) =
        send(&app2, client_get("/api/dream/status", Some(&hub.laptop.1))).await;
    assert_eq!(status, StatusCode::OK);
    let parsed2: Value = serde_json::from_str(&body2).unwrap();
    assert_eq!(parsed2["last_deep_at"], ts);
    assert_eq!(parsed2["last_run"]["mode"], DreamMode::Deep.id());
}

#[tokio::test]
async fn dream_rejects_unpaired_machines_canonicalizes_paired_and_hides_non_session_input() {
    let (_tmp, home, knowledge, state) = init_knowledge_and_state();
    let sources = Sources {
        home,
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &state, Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    writer.test_verify_session(&cookie);
    let _laptop = writer.clients.pair("laptop", "me", None).unwrap();
    let app = serve::hub(
        AppState::new(sources, "hub", Vec::new(), Some(writer)),
        LOGIN,
    );

    // Unknown/unpaired machine is refused with 400 Bad Request.
    let (status, _, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!("csrf={csrf}&enabled=1&update=1&cadence=weekly&machine=ghost-box"),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert!(!knowledge.join(DREAM_FILE).exists());

    // Case-insensitive paired machine is canonicalized to client.machine (`laptop`).
    let (status, _, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!("csrf={csrf}&enabled=1&update=1&cadence=weekly&machine=LAPTOP"),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let saved: DreamConfig =
        toml::from_str(&fs::read_to_string(knowledge.join(DREAM_FILE)).unwrap()).unwrap();
    assert_eq!(saved.machine.as_deref(), Some("laptop"));
    assert_eq!(saved.cadence, DreamCadence::Weekly);

    // Non-session cadence renders the session threshold label hidden and input disabled.
    let (status, _, html) = send(&app, owner_get("/memory", &cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains("data-dream-sessions hidden"));
    assert!(html.contains(r#"name="session_threshold""#));
    assert!(html.contains(" disabled>"));

    // If a previously saved machine was later unpaired, quick toggle-on clears it to None.
    fs::write(
        knowledge.join(DREAM_FILE),
        "enabled = false\ncadence = \"weekly\"\nmachine = \"retired-box\"\n",
    )
    .unwrap();
    git(&knowledge, &["add", DREAM_FILE]);
    git(&knowledge, &["commit", "-q", "-m", "retired machine"]);
    let (status, _, _) = send(
        &app,
        owner_post("/memory/dream", &cookie, &format!("csrf={csrf}&enabled=1")),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let reenabled: DreamConfig =
        toml::from_str(&fs::read_to_string(knowledge.join(DREAM_FILE)).unwrap()).unwrap();
    assert!(reenabled.enabled);
    assert_eq!(reenabled.machine, None);
}

#[tokio::test]
async fn passkey_only_mode_rejects_unauthenticated_dream_routes_with_401() {
    let (_tmp, home, knowledge, state) = init_knowledge_and_state();
    let sources = Sources {
        home,
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &state, Duration::from_mins(30)).unwrap();
    let app = router(
        AppState::new(sources, "hub", Vec::new(), Some(writer)),
        Access::PasskeyOnly,
    );

    // Unauthenticated POST /memory/dream -> 401.
    let req = Request::post("/memory/dream")
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from("csrf=bad&enabled=1"))
        .unwrap();
    let (status, _, _) = send(&app, req).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);

    // Unauthenticated GET /api/dream/status -> 401.
    let req = Request::get("/api/dream/status")
        .body(Body::empty())
        .unwrap();
    let (status, _, _) = send(&app, req).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);

    // Unauthenticated POST /api/dream/report with empty or malformed JSON -> 401.
    for body in ["", "{not json"] {
        let req = Request::post("/api/dream/report")
            .body(Body::from(body))
            .unwrap();
        let (status, _, _) = send(&app, req).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED);
    }
}

fn record_harnesses(writer: &Writer, client_id: &str, entries: &[(HarnessKind, bool)]) {
    writer
        .clients
        .record(
            client_id,
            Some(Report {
                release: Some(1),
                at: 1_700_000_000,
                harnesses: entries.iter().map(|&(k, p)| harness_report(k, p)).collect(),
                ..Default::default()
            }),
            &Build::default(),
        )
        .unwrap();
}

#[tokio::test]
async fn dream_renders_machine_availability_and_uninstalled_agent_warning() {
    let (_tmp, home, knowledge, state) = init_knowledge_and_state();
    let sources = Sources {
        home,
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &state, Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    writer.test_verify_session(&cookie);

    let laptop = writer.clients.pair("laptop", "me", None).unwrap();
    let workstation = writer.clients.pair("workstation", "me", None).unwrap();
    let _freshbox = writer.clients.pair("freshbox", "me", None).unwrap();
    record_harnesses(
        &writer,
        &laptop.id,
        &[
            (HarnessKind::ClaudeCode, true),
            (HarnessKind::Codex, false),
            (HarnessKind::Gemini, false),
        ],
    );
    record_harnesses(
        &writer,
        &workstation.id,
        &[
            (HarnessKind::ClaudeCode, false),
            (HarnessKind::Codex, true),
            (HarnessKind::OpenCode, true),
        ],
    );

    let app = serve::hub(
        AppState::new(sources, "hub", Vec::new(), Some(writer)),
        LOGIN,
    );

    // 1. Turning Dreaming on from scratch keeps "Choose agent…" unselected (never auto-picks
    //    an uninstalled agent) and embeds per-machine agent availability on every machine option.
    let (status, _, _) = send(
        &app,
        owner_post("/memory/dream", &cookie, &format!("csrf={csrf}&enabled=1")),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let (status, _, html) = send(&app, owner_get("/memory", &cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains(r#"<option value="">Choose agent…</option>"#));
    assert!(!html.contains(r#"data-agent-name="Gemini CLI" selected"#));
    assert!(html.contains("data-dream-agent-warn hidden"));
    assert!(html.contains(
        r#"value="laptop" data-installed-agents="claude-code" data-missing-agents="codex,gemini""#
    ));
    assert!(html.contains(
        r#"value="workstation" data-installed-agents="codex,opencode" data-missing-agents="claude-code""#
    ));
    assert!(html.contains(r#"<option value="freshbox">freshbox</option>"#));

    // 2. Saving an uninstalled agent on the chosen machine renders the inline warning visibly.
    let (status, _, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&update=1&cadence=both&session_threshold=13&machine=laptop&agent=gemini"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let (status, _, html) = send(&app, owner_get("/memory", &cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains("Weekly or by session count"));
    assert!(!html.contains("Weekly or every 13 sessions"));
    assert!(html.contains("Gemini CLI (not installed)"));
    assert!(!html.contains("data-dream-agent-warn hidden"));
    assert!(
        html.contains(r#"data-dream-agent-warn role="status">Gemini CLI isn&#39;t installed on laptop — pick an installed agent or install it there.</p>"#),
        "expected visible uninstalled-agent warning in HTML"
    );

    // 3. Switching to a machine where the chosen agent IS installed clears the warning and
    //    updates server-rendered agent labels for that machine.
    let (status, _, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&update=1&cadence=sessions&session_threshold=13&machine=workstation&agent=codex"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let (status, _, html) = send(&app, owner_get("/memory", &cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains("Codex (installed)"));
    assert!(html.contains("OpenCode (installed)"));
    assert!(html.contains("Claude Code (not installed)"));
    assert!(html.contains("data-dream-agent-warn hidden"));
}

#[tokio::test]
async fn dream_supports_antigravity_agent_availability_and_saving() {
    let (_tmp, home, knowledge, state) = init_knowledge_and_state();
    let sources = Sources {
        home,
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &state, Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    writer.test_verify_session(&cookie);

    let workstation = writer.clients.pair("workstation", "me", None).unwrap();
    let laptop = writer.clients.pair("laptop", "me", None).unwrap();
    record_harnesses(
        &writer,
        &workstation.id,
        &[
            (HarnessKind::Antigravity, true),
            (HarnessKind::Gemini, false),
        ],
    );
    record_harnesses(&writer, &laptop.id, &[(HarnessKind::Antigravity, false)]);

    let app = serve::hub(
        AppState::new(sources, "hub", Vec::new(), Some(writer)),
        LOGIN,
    );

    // Saving Antigravity on a machine where it is installed writes `agent = "antigravity"`.
    let (status, _, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&update=1&cadence=both&session_threshold=15&machine=workstation&agent=antigravity"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let saved: DreamConfig =
        toml::from_str(&fs::read_to_string(knowledge.join(DREAM_FILE)).unwrap()).unwrap();
    assert_eq!(saved.agent, Some(DreamAgent::Antigravity));

    let (status, _, html) = send(&app, owner_get("/memory", &cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains(
        r#"value="workstation" data-installed-agents="antigravity" data-missing-agents="gemini""#
    ));
    assert!(html.contains(r#"value="laptop" data-missing-agents="antigravity""#));
    assert!(html.contains(r#"value="antigravity" data-agent-name="Antigravity" selected>Antigravity (installed)</option>"#));
    assert!(html.contains("data-dream-agent-warn hidden"));

    // Selecting Antigravity on a machine without it shows the inline uninstalled warning.
    let (status, _, _) = send(
        &app,
        owner_post(
            "/memory/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&update=1&cadence=both&session_threshold=15&machine=laptop&agent=antigravity"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let (status, _, html) = send(&app, owner_get("/memory", &cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains("Antigravity (not installed)"));
    assert!(!html.contains("data-dream-agent-warn hidden"));
    assert!(html.contains(
        r#"data-dream-agent-warn role="status">Antigravity isn&#39;t installed on laptop — pick an installed agent or install it there.</p>"#
    ));
}
