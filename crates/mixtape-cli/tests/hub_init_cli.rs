//! End-to-end CLI test running the real `mxtp` binary for `mxtp hub init --local`
//! followed by booting `mxtp hub` and verifying it serves `/signin` and prints the
//! one-time passkey setup link.

#![cfg(target_os = "linux")]

use std::io::{BufRead as _, BufReader};
use std::net::TcpListener;
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

#[test]
fn mxtp_hub_init_local_and_boot_serves_passkey_hub() {
    let bin = env!("CARGO_BIN_EXE_mxtp");
    let tmp = tempfile::tempdir().unwrap();

    // Reserve a free loopback port, then drop the listener so `mxtp hub` can bind it.
    let port = {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        listener.local_addr().unwrap().port()
    };
    let bind = format!("127.0.0.1:{port}");
    let config = tmp.path().join("hub.toml");
    let knowledge = tmp.path().join("Knowledge");
    let state = tmp.path().join("state");

    let init_out = Command::new(bin)
        .env("HOME", tmp.path())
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
        .expect("run mxtp hub init");
    assert!(
        init_out.status.success(),
        "mxtp hub init failed:\nstdout: {}\nstderr: {}",
        String::from_utf8_lossy(&init_out.stdout),
        String::from_utf8_lossy(&init_out.stderr),
    );
    assert!(config.is_file());
    assert!(knowledge.join(".git").is_dir());

    // Start the real `mxtp hub` using the generated config.
    let mut child = Command::new(bin)
        .env("HOME", tmp.path())
        .env("MIXTAPE_HUB_CONFIG", &config)
        .args(["hub"])
        .stdout(Stdio::null())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn mxtp hub");

    let stderr = child.stderr.take().unwrap();
    let (tx, rx) = std::sync::mpsc::channel::<String>();
    std::thread::spawn(move || {
        let reader = BufReader::new(stderr);
        for line in reader.lines().map_while(Result::ok) {
            let _ = tx.send(line);
        }
    });

    // Wait for the one-time setup link on stderr.
    let deadline = Instant::now() + Duration::from_secs(10);
    let mut setup_link = None;
    let mut logs = Vec::new();
    while Instant::now() < deadline {
        if let Ok(line) = rx.recv_timeout(Duration::from_millis(100)) {
            if line.contains(&format!("http://localhost:{port}/setup/")) {
                setup_link = Some(line.clone());
                break;
            }
            logs.push(line);
        }
        if let Ok(Some(status)) = child.try_wait() {
            panic!("mxtp hub exited early ({status}):\n{}", logs.join("\n"));
        }
    }
    assert!(
        setup_link.is_some(),
        "expected first-run setup link on stderr, got:\n{}",
        logs.join("\n")
    );

    // Probe the live TCP listener directly over HTTP/1.1.
    let mut booted = false;
    for _ in 0..30 {
        if let Ok(mut stream) = std::net::TcpStream::connect(&bind) {
            use std::io::{Read as _, Write as _};
            stream
                .set_read_timeout(Some(Duration::from_secs(2)))
                .unwrap();
            stream
                .write_all(
                    format!("GET /signin HTTP/1.1\r\nHost: localhost:{port}\r\nConnection: close\r\n\r\n")
                        .as_bytes(),
                )
                .unwrap();
            let mut resp = String::new();
            let _ = stream.read_to_string(&mut resp);
            if resp.starts_with("HTTP/1.1 200") {
                booted = true;
                break;
            }
        }
        std::thread::sleep(Duration::from_millis(100));
    }
    let _ = child.kill();
    let _ = child.wait();
    assert!(booted, "mxtp hub did not respond 200 OK on /signin");
}
