//! End-to-end integration tests for `mxtp hub init`, stable-hostname outbound tunnels
//! (`provider = "cloudflare"` and `provider = "relay"`), and `mxtp relay`.

use std::os::unix::fs::PermissionsExt as _;
use std::time::Duration;

use futures_util::StreamExt as _;
use mixtape_fs::Sources;
use mixtape_git::Repo;
use mixtape_hub::init::run_init;
use mixtape_hub::relay::{RelayConfig, TokenStore, hash_token_hex, serve as serve_relay};
use mixtape_hub::tunnel::{PreparedTunnel, TunnelConfig, run_relay_once};
use mixtape_hub::tunnel_ws::ConnectError;
use mixtape_web::{Access, AppState, Writer, router};
use tokio::net::TcpListener;
use tokio::sync::watch;

fn vec_args(items: &[&str]) -> Vec<String> {
    items.iter().map(|s| (*s).to_owned()).collect()
}

fn write_mode(path: &std::path::Path, content: &str, mode: u32) {
    std::fs::write(path, content).unwrap();
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(mode)).unwrap();
}

#[test]
fn hub_init_creates_starter_repo_and_0600_config_and_refuses_overwrite() {
    let tmp = tempfile::tempdir().unwrap();
    let knowledge = tmp.path().join("Knowledge");
    let config = tmp.path().join("cfg/hub.toml");

    let report = run_init(
        tmp.path(),
        &vec_args(&[
            "--local",
            "--bind",
            "127.0.0.1:7449",
            "--knowledge",
            knowledge.to_str().unwrap(),
            "--config",
            config.to_str().unwrap(),
        ]),
    )
    .unwrap();

    assert!(report.knowledge_created);
    assert_eq!(report.public_url, "http://localhost:7449");
    assert!(knowledge.join(".git").is_dir());
    assert!(knowledge.join("AGENTS.md").is_file());
    assert!(knowledge.join("skills").is_dir());
    assert!(knowledge.join("memory").is_dir());

    let repo = Repo::open(&knowledge).unwrap();
    assert_eq!(repo.current_branch().unwrap().as_deref(), Some("main"));

    let mode = std::fs::metadata(&config).unwrap().permissions().mode() & 0o777;
    assert_eq!(mode, 0o600, "hub.toml must be written mode 0600");

    // Refuses to overwrite without --force.
    let err = run_init(
        tmp.path(),
        &vec_args(&[
            "--local",
            "--knowledge",
            knowledge.to_str().unwrap(),
            "--config",
            config.to_str().unwrap(),
        ]),
    )
    .unwrap_err();
    assert!(err.contains("--force"), "{err}");

    // Overwrites cleanly with --force and reuses the existing git repo.
    let report2 = run_init(
        tmp.path(),
        &vec_args(&[
            "--public-url",
            "https://hub.example.com",
            "--knowledge",
            knowledge.to_str().unwrap(),
            "--config",
            config.to_str().unwrap(),
            "--force",
        ]),
    )
    .unwrap();
    assert!(!report2.knowledge_created);
    assert_eq!(report2.public_url, "https://hub.example.com");
}

#[test]
fn hub_init_rejects_ephemeral_tunnel_hostnames_and_loose_token_files() {
    let tmp = tempfile::tempdir().unwrap();
    let cfg = tmp.path().join("hub.toml");

    // Ephemeral quick-tunnel domains break WebAuthn passkeys on restart.
    let err = run_init(
        tmp.path(),
        &vec_args(&[
            "--public-url",
            "https://random-words-123.trycloudflare.com",
            "--config",
            cfg.to_str().unwrap(),
        ]),
    )
    .unwrap_err();
    assert!(
        err.contains("ephemeral") && err.contains("passkeys"),
        "{err}"
    );
    assert!(!cfg.exists(), "invalid init must not write hub.toml");

    // World-readable token file (0644) is rejected.
    let tok = tmp.path().join("cf.token");
    write_mode(&tok, "cf-token-value\n", 0o644);
    let err = run_init(
        tmp.path(),
        &vec_args(&[
            "--public-url",
            "https://hub.example.com",
            "--tunnel-cloudflare-token-file",
            tok.to_str().unwrap(),
            "--config",
            cfg.to_str().unwrap(),
        ]),
    )
    .unwrap_err();
    assert!(err.contains("0644"), "{err}");
    assert!(!cfg.exists());

    // 0600 token file is accepted.
    std::fs::set_permissions(&tok, std::fs::Permissions::from_mode(0o600)).unwrap();
    let report = run_init(
        tmp.path(),
        &vec_args(&[
            "--public-url",
            "https://hub.example.com",
            "--tunnel-cloudflare-token-file",
            tok.to_str().unwrap(),
            "--config",
            cfg.to_str().unwrap(),
        ]),
    )
    .unwrap();
    assert!(report.token_file_reminder.is_none());
    let written = std::fs::read_to_string(&cfg).unwrap();
    assert!(written.contains("provider = \"cloudflare\""), "{written}");
    assert!(
        !written.contains("cf-token-value"),
        "token must never enter hub.toml"
    );
}

#[tokio::test]
async fn cloudflared_supervisor_passes_token_only_via_env_and_shuts_down_cleanly() {
    let tmp = tempfile::tempdir().unwrap();
    let token_path = tmp.path().join("cf.token");
    let secret = "cf-secret-xyz-987654321";
    write_mode(&token_path, &format!("{secret}\n"), 0o600);

    let capture_argv = tmp.path().join("argv.txt");
    let capture_env = tmp.path().join("env.txt");
    let fake_bin = tmp.path().join("fake-cloudflared");
    let script = format!(
        "#!/bin/sh\nprintf '%s\\n' \"$*\" > {}\nprintf '%s' \"$TUNNEL_TOKEN\" > {}\nexec sleep 30\n",
        capture_argv.display(),
        capture_env.display()
    );
    write_mode(&fake_bin, &script, 0o700);

    // Confirm 0644 is rejected by PreparedTunnel::prepare.
    std::fs::set_permissions(&token_path, std::fs::Permissions::from_mode(0o644)).unwrap();
    let cf_cfg = TunnelConfig::Cloudflare {
        token_file: Some(token_path.to_str().unwrap().to_owned()),
        token_env: None,
    };
    assert!(PreparedTunnel::prepare(tmp.path(), &cf_cfg).is_err());

    // 0600 succeeds.
    std::fs::set_permissions(&token_path, std::fs::Permissions::from_mode(0o600)).unwrap();
    let prepared = PreparedTunnel::Cloudflare {
        binary: fake_bin,
        token: mixtape_hub::tunnel::read_token_file(&token_path).unwrap(),
    };

    let (stop_tx, stop_rx) = watch::channel(false);
    let handle = prepared.spawn("127.0.0.1:7443".parse().unwrap(), stop_rx);

    // Wait for fake cloudflared to write its captured argv and env.
    for _ in 0..50 {
        if capture_env.exists()
            && std::fs::read_to_string(&capture_env).is_ok_and(|s| !s.is_empty())
        {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }

    let argv = std::fs::read_to_string(&capture_argv).unwrap();
    let env = std::fs::read_to_string(&capture_env).unwrap();
    assert_eq!(argv.trim(), "tunnel --no-autoupdate run");
    assert!(!argv.contains(secret), "token must never appear on argv");
    assert_eq!(env, secret, "token must be passed via TUNNEL_TOKEN env");

    // Clean shutdown kills child and ends task promptly.
    let _ = stop_tx.send(true);
    tokio::time::timeout(Duration::from_secs(3), handle)
        .await
        .expect("cloudflared supervisor should stop cleanly")
        .unwrap();
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn relay_end_to_end_proxies_passkey_hub_api_sse_and_blocks_hijack() {
    let tmp = tempfile::tempdir().unwrap();
    let knowledge = tmp.path().join("Knowledge");
    let knowledge_init = knowledge.clone();
    tokio::task::spawn_blocking(move || {
        Repo::init_starter(&knowledge_init).unwrap();
        for (k, v) in [("user.name", "n0mahd"), ("user.email", "test@example.com")] {
            let status = std::process::Command::new("git")
                .args(["config", k, v])
                .current_dir(&knowledge_init)
                .status()
                .unwrap();
            assert!(status.success(), "git config {k} failed");
        }
        // Add a canary skill so we can verify both fail-closed concealment and authenticated reads.
        let skill_dir = knowledge_init.join("skills/relay-canary");
        std::fs::create_dir_all(&skill_dir).unwrap();
        std::fs::write(
            skill_dir.join("SKILL.md"),
            "---\nname: relay-canary\ndescription: top secret relay skill\n---\nSecret body\n",
        )
        .unwrap();
        let repo = Repo::open(&knowledge_init).unwrap();
        repo.commit_paths(
            &[std::path::Path::new("skills/relay-canary")],
            "Add canary skill",
            Some("main"),
        )
        .unwrap();
    })
    .await
    .unwrap();

    // 1. Start the real `mxtp relay` server on an ephemeral loopback port.
    let alice_token = "alice-tunnel-token-secret-0123456789";
    let bob_token = "bob-tunnel-token-secret-9876543210";
    let tokens = TokenStore::from_digests([
        ("alice", hash_token_hex(alice_token)),
        ("bob", hash_token_hex(bob_token)),
    ])
    .unwrap();
    let relay_cfg = RelayConfig::new("hub.example.test", tokens).unwrap();
    let relay_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let relay_addr = relay_listener.local_addr().unwrap();
    let (relay_stop_tx, relay_stop_rx) = watch::channel(false);
    let relay_task = tokio::spawn(async move {
        serve_relay(relay_listener, relay_cfg, relay_stop_rx)
            .await
            .unwrap();
    });

    let http = reqwest::Client::builder()
        .redirect(reqwest::redirect::Policy::none())
        .no_proxy()
        .build()
        .unwrap();
    let relay_base = format!("http://{relay_addr}");
    let relay_url = url::Url::parse(&relay_base).unwrap();

    // Health check works.
    let health = http
        .get(format!("{relay_base}/_mixtape/health"))
        .send()
        .await
        .unwrap();
    assert_eq!(health.status(), reqwest::StatusCode::OK);

    // Offline hub returns 503 cleanly.
    let offline = http
        .get(format!("{relay_base}/signin"))
        .header("host", "alice.hub.example.test")
        .send()
        .await
        .unwrap();
    assert_eq!(offline.status(), reqwest::StatusCode::SERVICE_UNAVAILABLE);

    // Unknown domain returns 404.
    let unknown = http
        .get(format!("{relay_base}/signin"))
        .header("host", "evil.other.test")
        .send()
        .await
        .unwrap();
    assert_eq!(unknown.status(), reqwest::StatusCode::NOT_FOUND);

    // Invalid tunnel token is rejected with 401.
    let (_, mut dummy_stop_rx) = watch::channel(false);
    let bad_auth = run_relay_once(
        &relay_url,
        "alice",
        "not-a-valid-token",
        "127.0.0.1:1".parse().unwrap(),
        &mut dummy_stop_rx,
    )
    .await
    .unwrap_err();
    assert!(
        matches!(bad_auth, ConnectError::Rejected { status: 401, .. }),
        "expected 401, got {bad_auth:?}"
    );

    // Subdomain hijack (Alice's valid token trying to claim Bob's subdomain) is rejected with 403.
    let hijack = run_relay_once(
        &relay_url,
        "bob",
        alice_token,
        "127.0.0.1:1".parse().unwrap(),
        &mut dummy_stop_rx,
    )
    .await
    .unwrap_err();
    assert!(
        matches!(hijack, ConnectError::Rejected { status: 403, .. }),
        "expected 403, got {hijack:?}"
    );

    // 2. Start a real `auth = "passkey"` Mixtape hub on loopback.
    let state_dir = tmp.path().join("state");
    let origin = "https://alice.hub.example.test";
    let writer = Writer::open(origin, &state_dir, Duration::ZERO).unwrap();
    // Mint a real CLI token for `/api/admin/*`.
    let (_, cli_token) = writer.tokens.create("test-workstation").unwrap();
    // Register a real paired machine token for SSE `/api/events`.
    let paired_machine = writer.clients.pair("test-laptop", "tester", None).unwrap();
    let machine_id = paired_machine.id.clone();
    let machine_token = paired_machine.token;

    let sources = Sources {
        home: tmp.path().to_path_buf(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let state = AppState::new(sources, "alice-hub", Vec::new(), Some(writer));
    let events_state = state.clone();
    let app = router(state, Access::passkey_only());
    let hub_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let hub_addr = hub_listener.local_addr().unwrap();
    let (hub_stop_tx, mut hub_stop_rx) = watch::channel(false);
    let hub_task = tokio::spawn(async move {
        axum::serve(hub_listener, app)
            .with_graceful_shutdown(async move {
                let _ = hub_stop_rx.wait_for(|v| *v).await;
            })
            .await
            .unwrap();
    });

    // 3. Connect the hub to the relay using `PreparedTunnel` with a `0600` token file.
    let alice_token_file = tmp.path().join("alice-relay.token");
    write_mode(&alice_token_file, &format!("{alice_token}\n"), 0o600);
    let tunnel_cfg = TunnelConfig::Relay {
        relay_url: relay_base.clone(),
        subdomain: "alice".to_owned(),
        token_file: alice_token_file.to_str().unwrap().to_owned(),
    };
    let prepared = PreparedTunnel::prepare(tmp.path(), &tunnel_cfg).unwrap();
    let (tunnel_stop_tx, tunnel_stop_rx) = watch::channel(false);
    let tunnel_task = prepared.spawn(hub_addr, tunnel_stop_rx);

    // Wait for tunnel to register on the relay (`GET /signin` returns 200 instead of 503).
    let mut connected = false;
    for _ in 0..50 {
        let resp = http
            .get(format!("{relay_base}/signin"))
            .header("host", "alice.hub.example.test")
            .send()
            .await
            .unwrap();
        if resp.status() == reqwest::StatusCode::OK {
            let body = resp.text().await.unwrap();
            assert!(
                !body.contains("relay-canary"),
                "signin must not leak skills"
            );
            connected = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert!(connected, "hub tunnel failed to come online");

    // 4. Spoofed Tailscale/proxy headers are completely ignored in passkey-only mode.
    let spoofed = http
        .get(format!("{relay_base}/skills"))
        .header("host", "alice.hub.example.test")
        .header("tailscale-user-login", "owner@github")
        .header("x-forwarded-user", "owner@github")
        .send()
        .await
        .unwrap();
    assert_eq!(spoofed.status(), reqwest::StatusCode::SEE_OTHER);
    assert_eq!(
        spoofed
            .headers()
            .get("location")
            .and_then(|v| v.to_str().ok()),
        Some("/signin?next=/skills")
    );
    let spoofed_body = spoofed.text().await.unwrap();
    assert!(!spoofed_body.contains("relay-canary"));

    // 5. Unauthenticated `/api/admin/skills` returns 401; authenticated returns real JSON.
    let unauth_api = http
        .get(format!("{relay_base}/api/admin/skills"))
        .header("host", "alice.hub.example.test")
        .send()
        .await
        .unwrap();
    assert_eq!(unauth_api.status(), reqwest::StatusCode::UNAUTHORIZED);

    let auth_api = http
        .get(format!("{relay_base}/api/admin/skills"))
        .header("host", "alice.hub.example.test")
        .header("authorization", format!("Bearer {cli_token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(auth_api.status(), reqwest::StatusCode::OK);
    let skills_json = auth_api.text().await.unwrap();
    assert!(
        skills_json.contains("relay-canary"),
        "authenticated CLI API through relay should return hub skills: {skills_json}"
    );

    // 6. PUT body proxying through the relay commits a new memory note to the hub's repo.
    let put_resp = http
        .put(format!("{relay_base}/api/admin/memory/relay-note"))
        .header("host", "alice.hub.example.test")
        .header("authorization", format!("Bearer {cli_token}"))
        .header("content-type", "application/json")
        .body(
            r#"{"content":"---\nname: relay-note\ndescription: proxied\n---\nHello via relay\n"}"#,
        )
        .send()
        .await
        .unwrap();
    assert_eq!(put_resp.status(), reqwest::StatusCode::OK);
    assert!(
        knowledge.join("memory/relay-note.md").is_file(),
        "PUT through relay must commit memory note to hub repo"
    );

    // 7. Streaming SSE (`/api/events`) opens live through the relay and closes cleanly
    // when the machine is unpaired.
    let sse_resp = http
        .get(format!("{relay_base}/api/events"))
        .header("host", "alice.hub.example.test")
        .header("authorization", format!("Bearer {machine_token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(sse_resp.status(), reqwest::StatusCode::OK);
    let content_type = sse_resp
        .headers()
        .get("content-type")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("");
    assert!(
        content_type.contains("text/event-stream"),
        "expected SSE content-type, got {content_type:?}"
    );
    assert_eq!(
        sse_resp
            .headers()
            .get("x-accel-buffering")
            .and_then(|v| v.to_str().ok()),
        Some("no")
    );
    let mut sse_stream = sse_resp.bytes_stream();
    // Unpairing the machine via the CLI API through the relay ends the live SSE stream immediately.
    let unpair_resp = http
        .delete(format!("{relay_base}/api/admin/machines/{machine_id}"))
        .header("host", "alice.hub.example.test")
        .header("authorization", format!("Bearer {cli_token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(unpair_resp.status(), reqwest::StatusCode::OK);
    let ended = tokio::time::timeout(Duration::from_secs(3), sse_stream.next())
        .await
        .expect("unpairing should close SSE stream promptly through relay");
    assert!(ended.is_none(), "expected clean EOF after unpair");
    drop(sse_stream);

    // 8. Disconnect the hub tunnel and confirm the relay returns 503 cleanly.
    let _ = tunnel_stop_tx.send(true);
    tokio::time::timeout(Duration::from_secs(3), tunnel_task)
        .await
        .unwrap()
        .unwrap();

    let mut went_offline = false;
    for _ in 0..40 {
        let resp = http
            .get(format!("{relay_base}/signin"))
            .header("host", "alice.hub.example.test")
            .send()
            .await
            .unwrap();
        if resp.status() == reqwest::StatusCode::SERVICE_UNAVAILABLE {
            went_offline = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert!(went_offline, "relay should return 503 once hub disconnects");

    // Clean shutdown of hub and relay.
    events_state.stop_events();
    let _ = hub_stop_tx.send(true);
    let _ = relay_stop_tx.send(true);
    let _ = tokio::time::timeout(Duration::from_secs(3), hub_task).await;
    let _ = tokio::time::timeout(Duration::from_secs(3), relay_task).await;
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn relay_streams_sse_chunks_without_buffering() {
    use axum::body::Body;
    use axum::http::header;
    use axum::response::Response;

    let tmp = tempfile::tempdir().unwrap();
    let token = "stream-test-token-abcdef";
    let tokens = TokenStore::from_digests([("stream", hash_token_hex(token))]).unwrap();
    let relay_cfg = RelayConfig::new("hub.example.test", tokens).unwrap();
    let relay_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let relay_addr = relay_listener.local_addr().unwrap();
    let (relay_stop_tx, relay_stop_rx) = watch::channel(false);
    let relay_task = tokio::spawn(async move {
        serve_relay(relay_listener, relay_cfg, relay_stop_rx)
            .await
            .unwrap();
    });

    // Upstream emits chunk 1 immediately, then waits for a gate before emitting chunk 2.
    let (gate_tx, gate_rx) = tokio::sync::oneshot::channel::<()>();
    let gate_rx = std::sync::Arc::new(tokio::sync::Mutex::new(Some(gate_rx)));
    let upstream_app = axum::Router::new().route(
        "/sse",
        axum::routing::get(move || {
            let gate_rx = std::sync::Arc::clone(&gate_rx);
            async move {
                let rx = gate_rx.lock().await.take();
                let (tx, body_rx) =
                    tokio::sync::mpsc::channel::<Result<bytes::Bytes, std::io::Error>>(4);
                tokio::spawn(async move {
                    let _ = tx
                        .send(Ok(bytes::Bytes::from_static(b"data: first\n\n")))
                        .await;
                    if let Some(rx) = rx {
                        let _ = rx.await;
                    }
                    let _ = tx
                        .send(Ok(bytes::Bytes::from_static(b"data: second\n\n")))
                        .await;
                });
                let stream = futures_util::stream::unfold(body_rx, |mut r| async move {
                    r.recv().await.map(|item| (item, r))
                });
                Response::builder()
                    .header(header::CONTENT_TYPE, "text/event-stream")
                    .body(Body::from_stream(stream))
                    .unwrap()
            }
        }),
    );
    let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up_listener.local_addr().unwrap();
    let (up_stop_tx, mut up_stop_rx) = watch::channel(false);
    let up_task = tokio::spawn(async move {
        axum::serve(up_listener, upstream_app)
            .with_graceful_shutdown(async move {
                let _ = up_stop_rx.wait_for(|v| *v).await;
            })
            .await
            .unwrap();
    });

    let tok_file = tmp.path().join("stream.token");
    write_mode(&tok_file, token, 0o600);
    let relay_base = format!("http://{relay_addr}");
    let prepared = PreparedTunnel::prepare(
        tmp.path(),
        &TunnelConfig::Relay {
            relay_url: relay_base.clone(),
            subdomain: "stream".to_owned(),
            token_file: tok_file.to_str().unwrap().to_owned(),
        },
    )
    .unwrap();
    let (tun_stop_tx, tun_stop_rx) = watch::channel(false);
    let tun_task = prepared.spawn(up_addr, tun_stop_rx);

    let http = reqwest::Client::builder().no_proxy().build().unwrap();
    let mut resp = None;
    for _ in 0..40 {
        let r = http
            .get(format!("{relay_base}/sse"))
            .header("host", "stream.hub.example.test")
            .send()
            .await
            .unwrap();
        if r.status() == reqwest::StatusCode::OK {
            resp = Some(r);
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    let mut stream = resp.expect("tunnel came online").bytes_stream();

    // Chunk 1 must arrive BEFORE we release the gate for chunk 2 (proving live streaming!).
    let c1 = tokio::time::timeout(Duration::from_secs(3), stream.next())
        .await
        .expect("chunk 1 should arrive without waiting for response end")
        .unwrap()
        .unwrap();
    assert_eq!(&c1[..], b"data: first\n\n");

    let _ = gate_tx.send(());
    let c2 = tokio::time::timeout(Duration::from_secs(3), stream.next())
        .await
        .expect("chunk 2 should arrive after gate opens")
        .unwrap()
        .unwrap();
    assert_eq!(&c2[..], b"data: second\n\n");
    assert!(stream.next().await.is_none());

    let _ = tun_stop_tx.send(true);
    let _ = up_stop_tx.send(true);
    let _ = relay_stop_tx.send(true);
    let _ = tokio::time::timeout(Duration::from_secs(3), tun_task).await;
    let _ = tokio::time::timeout(Duration::from_secs(3), up_task).await;
    let _ = tokio::time::timeout(Duration::from_secs(3), relay_task).await;
}

/// Regression tests for Findings #2, #4, #5, #6:
/// - Slow client isolation (no head-of-line tunnel deadlock)
/// - Pre-header client disconnect frees stream permit and cancels hub task
/// - Slowloris request body hits idle timeout (`408`) and frees stream permit
/// - Identity, `Proxy-*`, and `Connection`-nominated headers are stripped end-to-end
/// - Duplicate `Host` headers return `400`, uppercase `Host` normalizes cleanly
#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn relay_hardening_regressions_hol_disconnect_timeout_headers_and_host() {
    use axum::body::Body;
    use axum::http::HeaderMap;
    use axum::response::Response;
    use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
    use tokio::net::TcpStream;

    let tmp = tempfile::tempdir().unwrap();
    let token = "harden-token-0123456789";
    let tokens = TokenStore::from_digests([("alice", hash_token_hex(token))]).unwrap();
    let mut relay_cfg = RelayConfig::new("hub.example.test", tokens).unwrap();
    relay_cfg.max_streams_per_hub = 2;
    relay_cfg.request_body_idle_timeout = Duration::from_millis(250);
    relay_cfg.request_body_total_timeout = Duration::from_secs(2);

    let relay_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let relay_addr = relay_listener.local_addr().unwrap();
    let (relay_stop_tx, relay_stop_rx) = watch::channel(false);
    let relay_task = tokio::spawn(async move {
        serve_relay(relay_listener, relay_cfg, relay_stop_rx)
            .await
            .unwrap();
    });

    let slow_started = std::sync::Arc::new(tokio::sync::Notify::new());
    let slow_started_clone = std::sync::Arc::clone(&slow_started);

    let upstream_app = axum::Router::new()
        .route("/fast", axum::routing::get(|| async { "fast-ok" }))
        .route(
            "/echo-headers",
            axum::routing::get(|headers: HeaderMap| async move {
                let mut names: Vec<String> = headers
                    .keys()
                    .map(|k| k.as_str().to_ascii_lowercase())
                    .collect();
                names.sort();
                names.join(",")
            }),
        )
        .route(
            "/slow-header",
            axum::routing::get(move || {
                let notify = std::sync::Arc::clone(&slow_started_clone);
                async move {
                    notify.notify_one();
                    tokio::time::sleep(Duration::from_secs(10)).await;
                    "late"
                }
            }),
        )
        .route(
            "/flood",
            axum::routing::get(|| async {
                // Streams 64 chunks of 16 KiB (> RES_BODY_CAP=32) without pausing.
                let (tx, rx) =
                    tokio::sync::mpsc::channel::<Result<bytes::Bytes, std::io::Error>>(4);
                tokio::spawn(async move {
                    for _ in 0..64 {
                        if tx
                            .send(Ok(bytes::Bytes::from(vec![b'A'; 16 * 1024])))
                            .await
                            .is_err()
                        {
                            break;
                        }
                    }
                });
                let stream = futures_util::stream::unfold(rx, |mut r| async move {
                    r.recv().await.map(|item| (item, r))
                });
                Response::builder().body(Body::from_stream(stream)).unwrap()
            }),
        )
        .route(
            "/echo",
            axum::routing::post(|body: String| async move { body }),
        );

    let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up_listener.local_addr().unwrap();
    let (up_stop_tx, mut up_stop_rx) = watch::channel(false);
    let up_task = tokio::spawn(async move {
        axum::serve(up_listener, upstream_app)
            .with_graceful_shutdown(async move {
                let _ = up_stop_rx.wait_for(|v| *v).await;
            })
            .await
            .unwrap();
    });

    let tok_file = tmp.path().join("alice.token");
    write_mode(&tok_file, token, 0o600);
    let relay_base = format!("http://{relay_addr}");
    let prepared = PreparedTunnel::prepare(
        tmp.path(),
        &TunnelConfig::Relay {
            relay_url: relay_base.clone(),
            subdomain: "alice".to_owned(),
            token_file: tok_file.to_str().unwrap().to_owned(),
        },
    )
    .unwrap();
    let (tun_stop_tx, tun_stop_rx) = watch::channel(false);
    let tun_task = prepared.spawn(up_addr, tun_stop_rx);

    let http = reqwest::Client::builder().no_proxy().build().unwrap();
    let mut online = false;
    for _ in 0..40 {
        let r = http
            .get(format!("{relay_base}/fast"))
            .header("host", "alice.hub.example.test")
            .send()
            .await
            .unwrap();
        if r.status() == reqwest::StatusCode::OK {
            online = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert!(online, "tunnel failed to connect");

    // 1. Finding #2: Stalled HTTP reader on `/flood` must NOT block `/fast`.
    let mut stalled = TcpStream::connect(relay_addr).await.unwrap();
    stalled
        .write_all(
            b"GET /flood HTTP/1.1\r\nHost: alice.hub.example.test\r\nConnection: close\r\n\r\n",
        )
        .await
        .unwrap();
    // Give `/flood` time to fill RES_BODY_CAP and trigger slow-client stream reset.
    tokio::time::sleep(Duration::from_millis(200)).await;
    let fast_resp = tokio::time::timeout(
        Duration::from_secs(2),
        http.get(format!("{relay_base}/fast"))
            .header("host", "alice.hub.example.test")
            .send(),
    )
    .await
    .expect("stalled client must not deadlock tunnel")
    .unwrap();
    assert_eq!(fast_resp.status(), reqwest::StatusCode::OK);
    assert_eq!(fast_resp.text().await.unwrap(), "fast-ok");
    drop(stalled);

    // 2. Finding #4a: Pre-header disconnect frees stream slots (`max_streams_per_hub = 2`).
    for _ in 0..3 {
        let mut s = TcpStream::connect(relay_addr).await.unwrap();
        s.write_all(
            b"GET /slow-header HTTP/1.1\r\nHost: alice.hub.example.test\r\nConnection: close\r\n\r\n",
        )
        .await
        .unwrap();
        tokio::time::timeout(Duration::from_secs(2), slow_started.notified())
            .await
            .expect("upstream should start handling /slow-header");
        drop(s);
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    let after_drop = http
        .get(format!("{relay_base}/fast"))
        .header("host", "alice.hub.example.test")
        .send()
        .await
        .unwrap();
    assert_eq!(after_drop.status(), reqwest::StatusCode::OK);

    // 3. Finding #4b: Slowloris request body hits `408 Request Timeout` and frees slot.
    let mut slow_post = TcpStream::connect(relay_addr).await.unwrap();
    slow_post
        .write_all(
            b"POST /echo HTTP/1.1\r\nHost: alice.hub.example.test\r\nContent-Length: 100\r\nConnection: close\r\n\r\nhello",
        )
        .await
        .unwrap();
    let mut resp_buf = vec![0u8; 512];
    let n = tokio::time::timeout(Duration::from_secs(2), slow_post.read(&mut resp_buf))
        .await
        .expect("slowloris POST must time out")
        .unwrap();
    let resp_head = String::from_utf8_lossy(&resp_buf[..n]);
    assert!(
        resp_head.starts_with("HTTP/1.1 408"),
        "expected 408 Request Timeout, got {resp_head:?}"
    );
    drop(slow_post);

    // 4. Finding #5: Identity, `Proxy-*`, and `Connection`-nominated headers are stripped.
    let mut raw_hdr = TcpStream::connect(relay_addr).await.unwrap();
    raw_hdr
        .write_all(
            b"GET /echo-headers HTTP/1.1\r\n\
              Host: ALICE.hub.example.test\r\n\
              Connection: close, X-Custom-Hop\r\n\
              X-Custom-Hop: secret-hop\r\n\
              Proxy-Connection: keep-alive\r\n\
              Tailscale-User-Login: owner@github\r\n\
              X-Forwarded-User: owner\r\n\
              X-Keep-Me: yes\r\n\
              \r\n",
        )
        .await
        .unwrap();
    let mut hdr_resp = String::new();
    raw_hdr.read_to_string(&mut hdr_resp).await.unwrap();
    // Finding #6: Uppercase `ALICE.hub.example.test` routed cleanly to `alice`!
    assert!(
        hdr_resp.starts_with("HTTP/1.1 200"),
        "uppercase Host should route to alice, got {hdr_resp:?}"
    );
    let body = hdr_resp.split("\r\n\r\n").nth(1).unwrap_or("");
    assert!(body.contains("x-keep-me"), "normal header lost: {body}");
    for forbidden in [
        "tailscale-user-login",
        "x-forwarded-user",
        "proxy-connection",
        "x-custom-hop",
    ] {
        assert!(
            !body.contains(forbidden),
            "header {forbidden:?} leaked across tunnel: {body}"
        );
    }

    // 5. Finding #6: Duplicate `Host` headers return `400 Bad Request`.
    let mut dup_host = TcpStream::connect(relay_addr).await.unwrap();
    dup_host
        .write_all(
            b"GET /fast HTTP/1.1\r\n\
              Host: alice.hub.example.test\r\n\
              Host: bob.hub.example.test\r\n\
              Connection: close\r\n\
              \r\n",
        )
        .await
        .unwrap();
    let mut dup_resp = String::new();
    dup_host.read_to_string(&mut dup_resp).await.unwrap();
    assert!(
        dup_resp.starts_with("HTTP/1.1 400"),
        "duplicate Host must return 400, got {dup_resp:?}"
    );

    let _ = tun_stop_tx.send(true);
    let _ = up_stop_tx.send(true);
    let _ = relay_stop_tx.send(true);
    let _ = tokio::time::timeout(Duration::from_secs(3), tun_task).await;
    let _ = tokio::time::timeout(Duration::from_secs(3), up_task).await;
    let _ = tokio::time::timeout(Duration::from_secs(3), relay_task).await;
}

/// Regression test (Finding #8): bracketed IPv6 loopback relay URL `http://[::1]:<port>`
/// dials cleanly and upgrades to WebSocket.
#[tokio::test]
async fn relay_connects_over_bracketed_ipv6_loopback() {
    let Ok(relay_listener) = TcpListener::bind("[::1]:0").await else {
        // Skip only if the test host kernel has IPv6 loopback disabled.
        return;
    };
    let relay_addr = relay_listener.local_addr().unwrap();
    let token = "ipv6-token-12345";
    let tokens = TokenStore::from_digests([("v6", hash_token_hex(token))]).unwrap();
    let relay_cfg = RelayConfig::new("hub.example.test", tokens).unwrap();
    let (relay_stop_tx, relay_stop_rx) = watch::channel(false);
    let relay_task = tokio::spawn(async move {
        serve_relay(relay_listener, relay_cfg, relay_stop_rx)
            .await
            .unwrap();
    });

    let relay_url = url::Url::parse(&format!("http://[::1]:{}", relay_addr.port())).unwrap();
    let (mut ws_rx, mut ws_tx) = mixtape_hub::tunnel_ws::connect_websocket(&relay_url, "v6", token)
        .await
        .expect("bracketed IPv6 relay_url must connect and upgrade");
    ws_tx.write_close().await.unwrap();
    let _ = tokio::time::timeout(Duration::from_secs(1), ws_rx.next_event()).await;

    let _ = relay_stop_tx.send(true);
    let _ = tokio::time::timeout(Duration::from_secs(3), relay_task).await;
}

#[test]
fn hub_init_rejects_dangling_symlink_token_file() {
    let tmp = tempfile::tempdir().unwrap();
    let cfg = tmp.path().join("hub.toml");
    let dangling = tmp.path().join("dangling.token");
    std::os::unix::fs::symlink(tmp.path().join("does-not-exist.token"), &dangling).unwrap();
    assert!(!dangling.exists());
    assert!(dangling.symlink_metadata().is_ok());

    // Dangling symlink at Cloudflare token_file is caught cleanly.
    let cf_err = run_init(
        tmp.path(),
        &vec_args(&[
            "--public-url",
            "https://hub.example.com",
            "--tunnel-cloudflare-token-file",
            dangling.to_str().unwrap(),
            "--config",
            cfg.to_str().unwrap(),
        ]),
    )
    .unwrap_err();
    assert!(cf_err.contains("symlink"), "{cf_err}");
    assert!(!cfg.exists(), "dangling symlink must not write hub.toml");

    // Dangling symlink at Relay token_file is also caught cleanly.
    let relay_err = run_init(
        tmp.path(),
        &vec_args(&[
            "--public-url",
            "https://alice.hub.example.com",
            "--relay-url",
            "https://relay.example.com",
            "--relay-subdomain",
            "alice",
            "--relay-token-file",
            dangling.to_str().unwrap(),
            "--config",
            cfg.to_str().unwrap(),
        ]),
    )
    .unwrap_err();
    assert!(relay_err.contains("symlink"), "{relay_err}");
    assert!(!cfg.exists(), "dangling symlink must not write hub.toml");

    // A genuinely missing token_file still succeeds and emits a reminder.
    let missing = tmp.path().join("future.token");
    let report = run_init(
        tmp.path(),
        &vec_args(&[
            "--public-url",
            "https://alice.hub.example.com",
            "--relay-url",
            "https://relay.example.com",
            "--relay-subdomain",
            "alice",
            "--relay-token-file",
            missing.to_str().unwrap(),
            "--config",
            cfg.to_str().unwrap(),
        ]),
    )
    .unwrap();
    assert_eq!(
        report.token_file_reminder.as_deref(),
        Some(missing.as_path())
    );
}

#[tokio::test]
async fn relay_tunnel_shuts_down_promptly_under_active_flood_and_short_pings() {
    use axum::body::Body;
    use axum::response::Response;

    let tmp = tempfile::tempdir().unwrap();
    let token = "shutdown-ping-token-012345";
    let tokens = TokenStore::from_digests([("alice", hash_token_hex(token))]).unwrap();
    let mut relay_cfg = RelayConfig::new("hub.example.test", tokens).unwrap();
    relay_cfg.ping_interval = Duration::from_millis(60);
    relay_cfg.pong_timeout = Duration::from_secs(2);

    let relay_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let relay_addr = relay_listener.local_addr().unwrap();
    let (relay_stop_tx, relay_stop_rx) = watch::channel(false);
    let relay_task = tokio::spawn(async move {
        serve_relay(relay_listener, relay_cfg, relay_stop_rx)
            .await
            .unwrap();
    });

    // Upstream continuously emits chunks so the hub tunnel outbox stays busy during shutdown.
    let upstream_app = axum::Router::new()
        .route("/ok", axum::routing::get(|| async { "ok" }))
        .route(
            "/stream",
            axum::routing::get(|| async {
                let (tx, rx) =
                    tokio::sync::mpsc::channel::<Result<bytes::Bytes, std::io::Error>>(8);
                tokio::spawn(async move {
                    let chunk = bytes::Bytes::from(vec![b'X'; 16 * 1024]);
                    while tx.send(Ok(chunk.clone())).await.is_ok() {}
                });
                let stream = futures_util::stream::unfold(rx, |mut r| async move {
                    r.recv().await.map(|item| (item, r))
                });
                Response::builder().body(Body::from_stream(stream)).unwrap()
            }),
        );
    let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up_listener.local_addr().unwrap();
    let (up_stop_tx, mut up_stop_rx) = watch::channel(false);
    let up_task = tokio::spawn(async move {
        axum::serve(up_listener, upstream_app)
            .with_graceful_shutdown(async move {
                let _ = up_stop_rx.wait_for(|v| *v).await;
            })
            .await
            .unwrap();
    });

    let tok_file = tmp.path().join("alice.token");
    write_mode(&tok_file, token, 0o600);
    let relay_base = format!("http://{relay_addr}");
    let prepared = PreparedTunnel::prepare(
        tmp.path(),
        &TunnelConfig::Relay {
            relay_url: relay_base.clone(),
            subdomain: "alice".to_owned(),
            token_file: tok_file.to_str().unwrap().to_owned(),
        },
    )
    .unwrap();
    let (tun_stop_tx, tun_stop_rx) = watch::channel(false);
    let tun_task = prepared.spawn(up_addr, tun_stop_rx);

    let http = reqwest::Client::builder().no_proxy().build().unwrap();
    let mut online = false;
    for _ in 0..40 {
        let r = http
            .get(format!("{relay_base}/ok"))
            .header("host", "alice.hub.example.test")
            .send()
            .await
            .unwrap();
        if r.status() == reqwest::StatusCode::OK {
            online = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert!(online, "tunnel failed to connect");

    // Let several ping/pong heartbeats elapse and confirm tunnel stays healthy.
    tokio::time::sleep(Duration::from_millis(200)).await;
    let alive = http
        .get(format!("{relay_base}/ok"))
        .header("host", "alice.hub.example.test")
        .send()
        .await
        .unwrap();
    assert_eq!(alive.status(), reqwest::StatusCode::OK);

    // Start a streaming download without draining its body to saturate the tunnel outbox,
    // then trigger shutdown and confirm `tun_task` exits promptly without hanging.
    let _stalled_resp = http
        .get(format!("{relay_base}/stream"))
        .header("host", "alice.hub.example.test")
        .send()
        .await
        .unwrap();
    tokio::time::sleep(Duration::from_millis(100)).await;

    let _ = tun_stop_tx.send(true);
    tokio::time::timeout(Duration::from_secs(3), tun_task)
        .await
        .expect("tunnel shutdown must not hang under full outbox")
        .unwrap();

    let _ = up_stop_tx.send(true);
    let _ = relay_stop_tx.send(true);
    let _ = tokio::time::timeout(Duration::from_secs(3), up_task).await;
    let _ = tokio::time::timeout(Duration::from_secs(3), relay_task).await;
}
