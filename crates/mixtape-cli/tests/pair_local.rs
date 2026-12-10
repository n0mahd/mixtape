//! End-to-end integration test for `mxtp hub pair-local` against a live `http://localhost:<port>`
//! Hub (`mxtp hub`): passkey-missing refusal, real HTTP self-pairing (`/api/pair` +
//! `/api/gateway/token`), idempotent re-run without touching `pairing-codes.json`, `--force`
//! re-pairing without duplicate clients, `mxtp run`, and `mxtp mcp-stdio`.

#![cfg(unix)]

use std::io::Write as _;
use std::net::{TcpListener, TcpStream};
use std::path::Path;
use std::process::{Child, Command, Stdio};
use std::time::{Duration, Instant};

struct ChildGuard(Child);

impl Drop for ChildGuard {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

fn write_test_passkey(state_dir: &Path) {
    // Valid NIST P-256 generator point G (secp256r1), base64url without padding.
    const CRED_ID: &str = "dGVzdC1jcmVkLXBhaXItbG9jYWw";
    const X: &str = "axfR8uEsQkf4vOblY6RA8ncDfYEt6zOg9KE5RdiYwpY";
    const Y: &str = "T-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU";
    let passkey = format!(
        r#"{{"cred":{{"cred_id":"{CRED_ID}","cred":{{"type_":"ES256","key":{{"EC_EC2":{{"curve":"SECP256R1","x":"{X}","y":"{Y}"}}}}}},"counter":0,"transports":null,"user_verified":true,"backup_eligible":false,"backup_state":false,"registration_policy":"required","extensions":{{"cred_protect":"NotRequested","hmac_create_secret":"NotRequested","appid":"NotRequested","cred_props":"NotRequested"}},"attestation":{{"data":"None","metadata":"None"}},"attestation_format":"none"}}}}"#,
    );
    let store = format!(
        r#"{{"user_id":"00000000-0000-4000-8000-000000000001","keys":[{{"name":"Laptop","added":0,"last_used":null,"passkey":{passkey}}}]}}"#
    );
    std::fs::create_dir_all(state_dir).unwrap();
    std::fs::write(state_dir.join("passkeys.json"), store).unwrap();
}

fn wait_for_hub(bind: &str, port: u16, child: &mut Child) {
    let deadline = Instant::now() + Duration::from_secs(10);
    while Instant::now() < deadline {
        if let Ok(Some(status)) = child.try_wait() {
            panic!("mxtp hub exited early with {status}");
        }
        if let Ok(mut stream) = TcpStream::connect(bind) {
            use std::io::Read as _;
            stream
                .set_read_timeout(Some(Duration::from_secs(2)))
                .unwrap();
            let req = format!(
                "GET /signin HTTP/1.1\r\nHost: localhost:{port}\r\nConnection: close\r\n\r\n"
            );
            if stream.write_all(req.as_bytes()).is_ok() {
                let mut resp = String::new();
                let _ = stream.read_to_string(&mut resp);
                if resp.starts_with("HTTP/1.1 200") {
                    return;
                }
            }
        }
        std::thread::sleep(Duration::from_millis(80));
    }
    panic!("mxtp hub on {bind} did not answer HTTP 200 on /signin within 10s");
}

#[test]
#[allow(clippy::too_many_lines)] // full end-to-end journey against one live local hub
fn hub_pair_local_end_to_end_against_live_localhost_hub() {
    let bin = env!("CARGO_BIN_EXE_mxtp");
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path();

    let port = {
        let l = TcpListener::bind("127.0.0.1:0").unwrap();
        l.local_addr().unwrap().port()
    };
    let bind = format!("127.0.0.1:{port}");
    let origin = format!("http://localhost:{port}");
    let config = home.join("hub.toml");
    let knowledge = home.join("Knowledge");
    let state = home.join("state");

    // 1. Initialize local hub (dist/ stays empty — pair-local must NOT require dist/).
    let init = Command::new(bin)
        .env("HOME", home)
        .args([
            "hub",
            "init",
            "--local",
            "--bind",
            &bind,
            "--knowledge",
            knowledge.to_str().unwrap(),
            "--config",
            config.to_str().unwrap(),
            "--state-dir",
            state.to_str().unwrap(),
        ])
        .output()
        .unwrap();
    assert!(
        init.status.success(),
        "hub init failed:\n{}\n{}",
        String::from_utf8_lossy(&init.stdout),
        String::from_utf8_lossy(&init.stderr),
    );
    assert!(!state.join("dist").exists());

    // 2. Refuses cleanly BEFORE a passkey is enrolled (never writes pairing-codes.json or client.toml).
    let refused = Command::new(bin)
        .env("HOME", home)
        .args(["hub", "pair-local", "--config", config.to_str().unwrap()])
        .output()
        .unwrap();
    assert!(!refused.status.success());
    let stderr = String::from_utf8_lossy(&refused.stderr);
    assert!(
        stderr.contains("Enroll your first passkey on the hub before pairing this machine."),
        "unexpected stderr: {stderr}"
    );
    assert!(!state.join("pairing-codes.json").exists());
    assert!(!home.join(".config/mixtape/client.toml").exists());

    // 3. Enroll a passkey and boot the live Hub on http://localhost:<port>.
    write_test_passkey(&state);
    let mut hub = ChildGuard(
        Command::new(bin)
            .env("HOME", home)
            .env("MIXTAPE_HUB_CONFIG", &config)
            .args(["hub"])
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .unwrap(),
    );
    wait_for_hub(&bind, port, &mut hub.0);

    // 4. First `mxtp hub pair-local` pairs via HTTP against the live Hub.
    let first = Command::new(bin)
        .env("HOME", home)
        .args(["hub", "pair-local", "--config", config.to_str().unwrap()])
        .output()
        .unwrap();
    assert!(
        first.status.success(),
        "pair-local failed:\nstdout: {}\nstderr: {}",
        String::from_utf8_lossy(&first.stdout),
        String::from_utf8_lossy(&first.stderr),
    );
    let client_toml_path = home.join(".config/mixtape/client.toml");
    let state_json_path = home.join(".local/state/mixtape-client/state.json");
    let gw_token_path = home.join(".local/state/mixtape-client/gateway/token");
    assert!(client_toml_path.is_file(), "client.toml missing");
    assert!(state_json_path.is_file(), "state.json missing");
    assert!(gw_token_path.is_file(), "gateway/token missing");

    let client_toml = std::fs::read_to_string(&client_toml_path).unwrap();
    assert!(
        client_toml.contains(&format!("hub = \"{origin}\"")),
        "{client_toml}"
    );

    let clients_json: serde_json::Value =
        serde_json::from_slice(&std::fs::read(state.join("clients.json")).unwrap()).unwrap();
    assert_eq!(clients_json.as_array().unwrap().len(), 1);
    let expected_machine = clients_json[0]["machine"].as_str().unwrap().to_owned();
    let first_client_id = clients_json[0]["id"].as_str().unwrap().to_owned();

    // 5. Idempotent second run: exits 0, prints "Already paired ...", does NOT touch pairing-codes.json.
    let pairing_path = state.join("pairing-codes.json");
    let pairing_before = std::fs::read(&pairing_path).ok();
    assert!(
        pairing_before.is_some(),
        "pairing-codes.json must exist after initial pair-local"
    );
    let second = Command::new(bin)
        .env("HOME", home)
        .args(["hub", "pair-local", "--config", config.to_str().unwrap()])
        .output()
        .unwrap();
    assert!(
        second.status.success(),
        "idempotent pair-local failed:\n{}\n{}",
        String::from_utf8_lossy(&second.stdout),
        String::from_utf8_lossy(&second.stderr),
    );
    let second_stdout = String::from_utf8_lossy(&second.stdout);
    assert!(
        second_stdout.contains(&format!(
            "Already paired to {origin} as {expected_machine}."
        )),
        "unexpected stdout: {second_stdout}"
    );
    assert_eq!(
        std::fs::read(&pairing_path).ok(),
        pairing_before,
        "idempotent run must not touch pairing-codes.json"
    );

    // 6. `mxtp run` succeeds cleanly against the live http://localhost:<port> Hub without 401.
    let run = Command::new(bin)
        .env("HOME", home)
        .args(["run"])
        .output()
        .unwrap();
    let run_stdout = String::from_utf8_lossy(&run.stdout);
    let run_stderr = String::from_utf8_lossy(&run.stderr);
    assert!(
        run.status.success(),
        "mxtp run failed:\nstdout: {run_stdout}\nstderr: {run_stderr}"
    );
    assert!(!run_stderr.contains("401"), "{run_stderr}");
    assert!(!run_stderr.contains("isn't paired"), "{run_stderr}");

    // 7. `mxtp mcp-stdio` works against the live http://localhost:<port> Hub's /gateway/mixtape.
    let mut mcp_child = Command::new(bin)
        .env("HOME", home)
        .args(["mcp-stdio"])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();
    let init_rpc = r#"{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}"#;
    writeln!(mcp_child.stdin.as_mut().unwrap(), "{init_rpc}").unwrap();
    drop(mcp_child.stdin.take());
    let mcp_out = mcp_child.wait_with_output().unwrap();
    let mcp_stdout = String::from_utf8_lossy(&mcp_out.stdout);
    let mcp_stderr = String::from_utf8_lossy(&mcp_out.stderr);
    assert!(
        mcp_out.status.success(),
        "mxtp mcp-stdio failed:\nstdout: {mcp_stdout}\nstderr: {mcp_stderr}"
    );
    let rpc_resp: serde_json::Value = serde_json::from_str(mcp_stdout.trim()).unwrap();
    assert_eq!(rpc_resp["id"], 1, "{rpc_resp}");
    assert!(
        rpc_resp.get("result").is_some(),
        "expected JSON-RPC result from /gateway/mixtape, got: {rpc_resp}"
    );

    // 8. `--force` re-pairs via HTTP and replaces the client entry (no duplicate row).
    let forced = Command::new(bin)
        .env("HOME", home)
        .args([
            "hub",
            "pair-local",
            "--config",
            config.to_str().unwrap(),
            "--force",
        ])
        .output()
        .unwrap();
    assert!(
        forced.status.success(),
        "pair-local --force failed:\n{}\n{}",
        String::from_utf8_lossy(&forced.stdout),
        String::from_utf8_lossy(&forced.stderr),
    );
    let clients_after: serde_json::Value =
        serde_json::from_slice(&std::fs::read(state.join("clients.json")).unwrap()).unwrap();
    assert_eq!(clients_after.as_array().unwrap().len(), 1);
    assert_ne!(
        clients_after[0]["id"].as_str().unwrap(),
        first_client_id,
        "--force should replace the client entry with a fresh token"
    );

    // `mxtp run` still succeeds with the newly replaced client token.
    let run_after = Command::new(bin)
        .env("HOME", home)
        .args(["run"])
        .output()
        .unwrap();
    assert!(
        run_after.status.success(),
        "mxtp run after --force failed:\n{}\n{}",
        String::from_utf8_lossy(&run_after.stdout),
        String::from_utf8_lossy(&run_after.stderr),
    );
}

#[test]
fn hub_pair_local_refuses_invalid_public_url_before_issuing_pairing_code() {
    let bin = env!("CARGO_BIN_EXE_mxtp");
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path();
    let state = home.join("state");
    let config = home.join("hub.toml");

    write_test_passkey(&state);
    std::fs::write(
        &config,
        format!(
            "auth = \"passkey\"\nknowledge = \"{}\"\npublic_url = \"http://example.com:7443\"\nstate_dir = \"{}\"\n",
            home.join("Knowledge").display(),
            state.display()
        ),
    )
    .unwrap();

    let out = Command::new(bin)
        .env("HOME", home)
        .args(["hub", "pair-local", "--config", config.to_str().unwrap()])
        .output()
        .unwrap();
    assert!(!out.status.success());
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(
        stderr.contains("plaintext http://"),
        "expected plaintext http error, got: {stderr}"
    );
    assert!(
        !state.join("pairing-codes.json").exists(),
        "must not issue a pairing code when public_url is rejected"
    );
}
