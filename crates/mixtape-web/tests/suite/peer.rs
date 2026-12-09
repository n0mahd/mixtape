//! The hub believes `Tailscale-User-Login` only on connections from tailscaled's user.
//! These tests serve the real router on a real Unix socket, as `mixtape-hub` does, and
//! connect to it the way any local process can: the kernel reports this test's user id.

use std::os::unix::fs::MetadataExt;
use std::path::Path;

use mixtape_fs::Sources;
use mixtape_tailscale::{Peer, Serve};
use mixtape_web::{Access, AppState, router};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{UnixListener, UnixStream};

const OWNER: &str = "owner@github";

/// Serves the hub on a socket in `dir`, believing logins from `tailscaled`'s user id.
fn serve(dir: &Path, tailscaled: Serve) -> std::path::PathBuf {
    let knowledge = dir.join("Knowledge");
    std::fs::create_dir_all(&knowledge).unwrap();
    std::fs::write(knowledge.join("AGENTS.md"), "# Rules\n").unwrap();
    let sources = Sources {
        home: dir.to_path_buf(),
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let app = router(
        AppState::new(sources, "test-hub", Vec::new(), None),
        Access::new(vec![OWNER.to_owned()], tailscaled),
    );
    let socket = dir.join("hub.sock");
    let listener = UnixListener::bind(&socket).unwrap();
    tokio::spawn(async move {
        axum::serve(listener, app.into_make_service_with_connect_info::<Peer>())
            .await
            .unwrap();
    });
    socket
}

/// Sends one request straight to the socket and returns the status and body.
async fn send(socket: &Path, login: Option<&str>) -> (u16, String) {
    let login = login.map_or_else(String::new, |l| format!("Tailscale-User-Login: {l}\r\n"));
    send_headers(socket, &login).await
}

/// Sends one request with these header lines (each ending in CRLF).
async fn send_headers(socket: &Path, headers: &str) -> (u16, String) {
    let mut stream = UnixStream::connect(socket).await.unwrap();
    let req = format!("GET / HTTP/1.1\r\nHost: localhost\r\n{headers}Connection: close\r\n\r\n");
    stream.write_all(req.as_bytes()).await.unwrap();
    let mut res = String::new();
    stream.read_to_string(&mut res).await.unwrap();
    let status = res[9..12].parse().unwrap();
    (status, res)
}

/// This process's user id: the owner of a socket it just made.
fn my_uid(socket: &Path) -> u32 {
    std::fs::metadata(socket).unwrap().uid()
}

#[tokio::test]
async fn a_login_from_tailscaleds_user_gets_in() {
    let tmp = tempfile::tempdir().unwrap();
    // Find this test's user id, then serve with it standing in for tailscaled's.
    let probe = tmp.path().join("probe.sock");
    let _l = UnixListener::bind(&probe).unwrap();
    let me = my_uid(&probe);
    let socket = serve(tmp.path(), Serve::new(me));

    let (status, body) = send(&socket, Some(OWNER)).await;
    assert_eq!(status, 200, "{body}");
    let (status, body) = send(&socket, Some("stranger@github")).await;
    assert_eq!(status, 403);
    assert!(
        body.contains("open only to its owner's Tailscale login"),
        "{body}"
    );
    let (status, _) = send(&socket, None).await;
    assert_eq!(status, 403);
}

#[tokio::test]
async fn another_local_process_cannot_claim_the_owners_login() {
    let tmp = tempfile::tempdir().unwrap();
    // The hub as installed: tailscaled is root, and this test is a process of the
    // hub's own user sending the header `tailscale serve` would send.
    let socket = serve(tmp.path(), Serve::default());
    assert_ne!(
        my_uid(&socket),
        Serve::DEFAULT_UID,
        "run the tests as a normal user"
    );

    let (status, body) = send(&socket, Some(OWNER)).await;
    assert_eq!(status, 403, "{body}");
    assert!(
        body.contains("only requests that come through tailscale serve"),
        "{body}"
    );

    // Any other user id is refused the same way.
    let socket = serve(
        &tempfile::tempdir_in(tmp.path()).unwrap().keep(),
        Serve::new(my_uid(&socket) + 1),
    );
    assert_eq!(send(&socket, Some(OWNER)).await.0, 403);
}

/// Even on tailscaled's connection, a request with two logins, or one that came in
/// through Funnel, has no login to go by.
#[tokio::test]
async fn two_logins_or_a_funnel_request_get_no_login() {
    let tmp = tempfile::tempdir().unwrap();
    let probe = tmp.path().join("probe.sock");
    let _l = UnixListener::bind(&probe).unwrap();
    let socket = serve(tmp.path(), Serve::new(my_uid(&probe)));
    let owner = format!("Tailscale-User-Login: {OWNER}\r\n");

    for headers in [
        format!("{owner}Tailscale-User-Login: stranger@github\r\n"),
        format!("Tailscale-User-Login: stranger@github\r\n{owner}"),
        format!("{owner}{owner}"),
        format!("{owner}Tailscale-Funnel-Request: ?1\r\n"),
    ] {
        let (status, body) = send_headers(&socket, &headers).await;
        assert_eq!(status, 403, "{headers}");
        assert!(
            body.contains("open only to its owner's Tailscale login"),
            "{body}"
        );
    }
    assert_eq!(send_headers(&socket, &owner).await.0, 200);
}
