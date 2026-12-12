//! End-to-end HTTP tests for Dreaming policy (`mixtape/dream.toml`), `/memory` UI card,
//! `POST /memory/dream`, `POST /api/dream/report`, and `GET /api/dream/status`.

use std::fs;
use std::ops::Deref;
use std::os::unix::fs::PermissionsExt as _;
use std::path::PathBuf;
use std::time::Duration;

use axum::body::Body;
use axum::http::{HeaderMap, Method, Request, StatusCode, header};
use mixtape_core::distribution::{HarnessReport, Report};
use mixtape_core::dream::{DREAM_FILE, DreamAgent, DreamCadence, DreamConfig, DreamMode};
use mixtape_core::kernel::HarnessKind;
use mixtape_fs::Sources;
use mixtape_web::clients::Build;
use mixtape_web::{Access, AppState, Writer, router};
use serde_json::{Value, json};

use crate::common::{LOGIN, TestHub, bearer_req, git, send as raw_send};
use crate::serve;

fn recent_ts() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap()
        .as_secs()
        .saturating_sub(60)
}

const ORIGIN: &str = "https://hub.example.ts.net";

struct Hub {
    inner: TestHub,
    state: PathBuf,
    writer_cookie: String,
    writer_csrf: String,
    laptop: (String, String),
    workstation: (String, String),
}

impl Deref for Hub {
    type Target = TestHub;
    fn deref(&self) -> &TestHub {
        &self.inner
    }
}

fn dream_hub(configure: impl FnOnce(&Writer, &str)) -> TestHub {
    TestHub::builder()
        .origin(ORIGIN)
        .machine("hub")
        .build_with(configure, |s| s)
}

fn harness_report(kind: HarnessKind, present: bool) -> HarnessReport {
    HarnessReport {
        kind,
        present,
        skills_from_mixtape: 0,
        skills_outside: 0,
        broken: 0,
        instructions: if present { "linked" } else { "missing" }.to_owned(),
        instructions_outside: Vec::new(),
        hooks_managed: 0,
        hooks_outside: Vec::new(),
        agents_from_mixtape: 0,
        subagents_outside: Vec::new(),
        mcp_from_mixtape: 0,
        mcp_servers: Vec::new(),
        mcp_by_hand: Vec::new(),
        mcp_outside: Vec::new(),
    }
}

fn setup_hub() -> (Hub, String) {
    let mut grant = String::new();
    let mut laptop = (String::new(), String::new());
    let mut workstation = (String::new(), String::new());
    let inner = TestHub::builder().origin(ORIGIN).machine("hub").build_with(
        |writer, cookie| {
            grant = writer.test_grant(cookie, "dream_config");
            let l = writer.clients.pair("laptop", "me", None).unwrap();
            let w = writer.clients.pair("workstation", "me", None).unwrap();
            writer
                .clients
                .record(
                    &l.id,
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
            laptop = (l.id, l.token);
            workstation = (w.id, w.token);
        },
        |s| s,
    );
    let state = inner.state_dir.clone();
    let writer_cookie = inner.cookie.clone();
    let writer_csrf = inner.csrf.clone();
    (
        Hub {
            inner,
            state,
            writer_cookie,
            writer_csrf,
            laptop,
            workstation,
        },
        grant,
    )
}

async fn send(app: &axum::Router, req: Request<Body>) -> (StatusCode, HeaderMap, String) {
    let r = raw_send(app, req).await;
    let text = r.text();
    (r.status, r.headers, text)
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
    bearer_req(
        Method::POST,
        uri,
        token,
        Some("application/json"),
        body.to_string().into_bytes(),
    )
}

fn client_get(uri: &str, token: Option<&str>) -> Request<Body> {
    bearer_req(Method::GET, uri, token, None, Vec::new())
}

#[tokio::test]
async fn settings_renders_dreaming_off_by_default_and_memory_shows_summary_link() {
    let (hub, _grant) = setup_hub();
    // /settings hosts the primary Dreaming panel (off by default, zero plumbing prose).
    let (status, _, settings_html) =
        send(&hub.app, owner_get("/settings", &hub.writer_cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        settings_html.contains("id=\"dreaming\""),
        "Settings Dreaming section missing"
    );
    assert!(
        settings_html.contains(r#"action="/settings/dream""#),
        "Settings Dreaming form action missing"
    );
    assert!(
        settings_html.contains(r#"aria-checked="false""#),
        "Dreaming should be Off by default"
    );
    assert!(
        !settings_html.contains("mixtape/dream.toml") && !settings_html.contains("dream-runs.json"),
        "Settings UI must never mention internal storage plumbing"
    );

    // /memory keeps a compact summary/link bar pointing straight to /settings#dreaming.
    let (status, _, memory_html) = send(&hub.app, owner_get("/memory", &hub.writer_cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        memory_html.contains("id=\"dreaming\""),
        "Dreaming bar missing"
    );
    assert!(
        memory_html.contains(r#"href="/settings#dreaming""#),
        "Memory Dreaming summary bar must link to /settings#dreaming"
    );
    assert!(
        !memory_html.contains("mixtape/dream.toml") && !memory_html.contains("dream-runs.json"),
        "Memory UI must never mention internal storage plumbing"
    );
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn enabling_dreaming_requires_passkey_verification_and_disabling_is_one_click() {
    let TestHub {
        tmp: _tmp,
        app,
        cookie,
        csrf,
        knowledge,
        ..
    } = dream_hub(|writer, _| {
        let _laptop = writer.clients.pair("laptop", "me", None).unwrap();
    });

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
            scopes: mixtape_core::dream::DreamScopes::default(),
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

    // /settings renders On state, three 3-way scope controls, non-redundant cadence labels,
    // per-machine availability data, installed agent status, helper note, and latest run strip.
    let (status, _, html) = send(&hub.app, owner_get("/settings", &hub.writer_cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains(r#"name="scope_memory""#));
    assert!(html.contains(r#"name="scope_instructions""#));
    assert!(html.contains(r#"name="scope_skills""#));
    assert!(html.contains("Skills with scripts always go to Proposals."));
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

    // /memory summary bar reflects active scopes, last run, and links to /settings#dreaming.
    let (status, _, mem_html) = send(&hub.app, owner_get("/memory", &hub.writer_cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(mem_html.contains("Memory: On · Instructions: Suggest · Skills: Suggest"));
    assert!(mem_html.contains("(Deep, laptop)"));
    assert!(mem_html.contains(r#"href="/settings#dreaming""#));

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
    let TestHub {
        tmp: _tmp,
        app,
        cookie,
        csrf,
        knowledge,
        ..
    } = dream_hub(|writer, cookie| {
        writer.test_verify_session(cookie);
        let _laptop = writer.clients.pair("laptop", "me", None).unwrap();
    });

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

    // Non-session cadence renders the session threshold label hidden and input disabled on /settings.
    let (status, _, html) = send(&app, owner_get("/settings", &cookie)).await;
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
    let hub = dream_hub(|_, _| {});
    let app = router(hub.state.clone(), Access::PasskeyOnly);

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
    let TestHub {
        tmp: _tmp,
        app,
        cookie,
        csrf,
        ..
    } = dream_hub(|writer, cookie| {
        writer.test_verify_session(cookie);
        let laptop = writer.clients.pair("laptop", "me", None).unwrap();
        let workstation = writer.clients.pair("workstation", "me", None).unwrap();
        let _freshbox = writer.clients.pair("freshbox", "me", None).unwrap();
        record_harnesses(
            writer,
            &laptop.id,
            &[
                (HarnessKind::ClaudeCode, true),
                (HarnessKind::Codex, false),
                (HarnessKind::Gemini, false),
            ],
        );
        record_harnesses(
            writer,
            &workstation.id,
            &[
                (HarnessKind::ClaudeCode, false),
                (HarnessKind::Codex, true),
                (HarnessKind::OpenCode, true),
            ],
        );
    });

    // 1. Turning Dreaming on from scratch keeps "Choose agent…" unselected (never auto-picks
    //    an uninstalled agent) and embeds per-machine agent availability on every machine option.
    let (status, _, _) = send(
        &app,
        owner_post(
            "/settings/dream",
            &cookie,
            &format!("csrf={csrf}&enabled=1"),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let (status, _, html) = send(&app, owner_get("/settings", &cookie)).await;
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
            "/settings/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&update=1&cadence=both&session_threshold=13&machine=laptop&agent=gemini"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let (status, _, html) = send(&app, owner_get("/settings", &cookie)).await;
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
            "/settings/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&update=1&cadence=sessions&session_threshold=13&machine=workstation&agent=codex"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let (status, _, html) = send(&app, owner_get("/settings", &cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains("Codex (installed)"));
    assert!(html.contains("OpenCode (installed)"));
    assert!(html.contains("Claude Code (not installed)"));
    assert!(html.contains("data-dream-agent-warn hidden"));
}

#[tokio::test]
async fn dream_supports_antigravity_agent_availability_and_saving() {
    let TestHub {
        tmp: _tmp,
        app,
        cookie,
        csrf,
        knowledge,
        ..
    } = dream_hub(|writer, cookie| {
        writer.test_verify_session(cookie);
        let workstation = writer.clients.pair("workstation", "me", None).unwrap();
        let laptop = writer.clients.pair("laptop", "me", None).unwrap();
        record_harnesses(
            writer,
            &workstation.id,
            &[
                (HarnessKind::Antigravity, true),
                (HarnessKind::Gemini, false),
            ],
        );
        record_harnesses(writer, &laptop.id, &[(HarnessKind::Antigravity, false)]);
    });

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

    let (status, _, html) = send(&app, owner_get("/settings", &cookie)).await;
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
            "/settings/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&update=1&cadence=both&session_threshold=15&machine=laptop&agent=antigravity"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    let (status, _, html) = send(&app, owner_get("/settings", &cookie)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains("Antigravity (not installed)"));
    assert!(!html.contains("data-dream-agent-warn hidden"));
    assert!(html.contains(
        r#"data-dream-agent-warn role="status">Antigravity isn&#39;t installed on laptop — pick an installed agent or install it there.</p>"#
    ));
}

#[tokio::test]
async fn settings_dream_and_admin_api_persist_three_way_scopes() {
    use mixtape_core::dream::{DreamScopeMode, DreamScopes};

    let mut cli_token = String::new();
    let TestHub {
        tmp: _tmp,
        app,
        cookie,
        csrf,
        knowledge,
        ..
    } = dream_hub(|writer, cookie| {
        writer.test_verify_session(cookie);
        let _laptop = writer.clients.pair("laptop", "me", None).unwrap();
        let (_, raw) = writer.tokens.create("workstation-cli").unwrap();
        cli_token = raw;
    });

    // POST /settings/dream updates all three 3-way scopes and redirects to /settings#dreaming.
    let (status, headers, _) = send(
        &app,
        owner_post(
            "/settings/dream",
            &cookie,
            &format!(
                "csrf={csrf}&enabled=1&update=1&scope_memory=suggest&scope_instructions=on&scope_skills=off&cadence=weekly&machine=laptop&agent=codex"
            ),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let loc = headers.get(header::LOCATION).unwrap().to_str().unwrap();
    assert!(
        loc.starts_with("/settings?saved=") && loc.ends_with("#dreaming"),
        "{loc}"
    );

    let saved: DreamConfig =
        toml::from_str(&fs::read_to_string(knowledge.join(DREAM_FILE)).unwrap()).unwrap();
    assert_eq!(
        saved.scopes,
        DreamScopes {
            memory: DreamScopeMode::Suggest,
            instructions: DreamScopeMode::On,
            skills: DreamScopeMode::Off,
        }
    );

    // Invalid scope mode is refused with 400.
    let (status, _, _) = send(
        &app,
        owner_post(
            "/settings/dream",
            &cookie,
            &format!("csrf={csrf}&enabled=1&scope_skills=invalid"),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    // GET /api/admin/dream requires a valid CLI token and returns scopes.
    let (status, _, _) = send(&app, client_get("/api/admin/dream", None)).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);

    let (status, _, body) = send(&app, client_get("/api/admin/dream", Some(&cli_token))).await;
    assert_eq!(status, StatusCode::OK);
    let parsed: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(parsed["enabled"], true);
    assert_eq!(parsed["scopes"]["memory"], "suggest");
    assert_eq!(parsed["scopes"]["instructions"], "on");
    assert_eq!(parsed["scopes"]["skills"], "off");

    // PATCH /api/admin/dream updates scopes and persists to mixtape/dream.toml.
    let patch_req = bearer_req(
        Method::PATCH,
        "/api/admin/dream",
        Some(&cli_token),
        Some("application/json"),
        json!({
            "memory": "on",
            "instructions": "off",
            "skills": "on",
            "session_threshold": 25
        })
        .to_string()
        .into_bytes(),
    );
    let (status, _, body) = send(&app, patch_req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let patched: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(patched["committed"], true);
    assert_eq!(patched["dream"]["scopes"]["memory"], "on");
    assert_eq!(patched["dream"]["scopes"]["instructions"], "off");
    assert_eq!(patched["dream"]["scopes"]["skills"], "on");
    assert_eq!(patched["dream"]["session_threshold"], 25);

    let on_disk: DreamConfig =
        toml::from_str(&fs::read_to_string(knowledge.join(DREAM_FILE)).unwrap()).unwrap();
    assert_eq!(on_disk.scopes.memory, DreamScopeMode::On);
    assert_eq!(on_disk.scopes.instructions, DreamScopeMode::Off);
    assert_eq!(on_disk.scopes.skills, DreamScopeMode::On);
    assert_eq!(on_disk.session_threshold, 25);
}
