//! Cookie sync over HTTP against a real hub state folder (decision 0110): values reach
//! only a consenting sink and nothing else (pages, the CLI's JSON, `index.json`, vault
//! file names), every route checks its own credential, the policy refuses the hub's own
//! host and session, and the sync answer is never compressed or stored.

use std::fs;
use std::ops::Deref;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::time::Duration;

use axum::body::Body;
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_fs::Sources;
use mixtape_web::{AppState, Writer};
use serde_json::{Value, json};

use crate::common::{LOGIN, TestHub, init_repo, urlencode};

const ORIGIN: &str = "https://hub.example.ts.net";
const HUB_HOST: &str = "hub.example.ts.net";
/// The value that may reach a consenting sink, and nothing else.
const KEPT: &str = "canary-kept-value-not-real-5d1e";
/// Values that must never be taken at all.
const NOT_KEPT: &str = "canary-unkept-value-not-real-a9b3";
const HUB_SESSION: &str = "canary-hub-session-not-real-77c0";
const HUB_HOST_VALUE: &str = "canary-hub-host-not-real-0e42";

struct Hub {
    inner: TestHub,
    state: PathBuf,
    /// Client tokens: the source laptop and the sink agent box.
    laptop: (String, String),
    agent: (String, String),
    cli: String,
    /// Fresh taps' grants for this session: (`cookies_blocklist`, `cookies_on`).
    grants: (String, String),
}

impl Deref for Hub {
    type Target = TestHub;
    fn deref(&self) -> &TestHub {
        &self.inner
    }
}

fn hub(cookies_on: bool) -> Hub {
    let mut laptop = (String::new(), String::new());
    let mut agent = (String::new(), String::new());
    let mut cli = String::new();
    let mut grants = (String::new(), String::new());
    let inner = TestHub::builder()
        .origin(ORIGIN)
        .machine("hub")
        .settings(&json!({ "cookies": cookies_on }))
        .build_with(
            |writer, cookie| {
                grants = (
                    writer.test_grant(cookie, "cookies_blocklist"),
                    writer.test_grant(cookie, "cookies_on"),
                );
                let l = writer.clients.pair("laptop", "me", None).unwrap();
                let a = writer.clients.pair("agent-box", "me", None).unwrap();
                laptop = (l.id, l.token);
                agent = (a.id, a.token);
                cli = writer.tokens.create("workstation").unwrap().1;
            },
            |s| s,
        );
    let state = inner.state_dir.clone();
    Hub {
        inner,
        state,
        laptop,
        agent,
        cli,
        grants,
    }
}

async fn send(hub: &Hub, req: Request<Body>) -> (StatusCode, HeaderMap, String) {
    let r = hub.inner.send(req).await;
    let text = r.text();
    (r.status, r.headers, text)
}

async fn page(hub: &Hub, path: &str) -> (StatusCode, String) {
    let r = hub.inner.get(path).await;
    (r.status, r.text())
}

/// A form post as the signed-in owner, from the hub's own origin.
async fn owner_post(hub: &Hub, path: &str, fields: &[(&str, &str)]) -> (StatusCode, String) {
    let r = hub.inner.post(path, fields).await;
    (r.status, r.text())
}

fn machine_req(path: &str, token: &str, body: &Value) -> Request<Body> {
    Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .header(header::CONTENT_TYPE, "application/json")
        .header(header::ACCEPT_ENCODING, "gzip")
        .body(Body::from(body.to_string()))
        .unwrap()
}

async fn sync(hub: &Hub, token: &str, body: &Value) -> (StatusCode, HeaderMap, String) {
    send(hub, machine_req("/api/cookies/sync", token, body)).await
}

fn cookie(domain: &str, name: &str, value: &str) -> Value {
    json!({
        "domain": domain, "name": name, "path": "/", "host_only": false,
        "secure": true, "http_only": true, "same_site": "lax",
        "expires": 4_000_000_000_i64, "value": value,
    })
}

fn push_body() -> Value {
    json!({
        "protocol": 1,
        "consent": { "source": true, "sink": false },
        "browsers": ["chrome", "firefox", "netscape"],
        "since": 0,
        "seen": [
            { "domain": "github.com", "cookies": 2 },
            { "domain": "gitlab.com", "cookies": 1 },
            { "domain": HUB_HOST, "cookies": 1 },
        ],
        "cookies": [
            cookie("github.com", "user_session", KEPT),
            cookie("github.com", "__Host-mixtape", HUB_SESSION),
            cookie("gitlab.com", "_gitlab_session", NOT_KEPT),
            cookie(HUB_HOST, "anything", HUB_HOST_VALUE),
        ],
    })
}

fn pull_body(since: u64, consent_sink: bool) -> Value {
    json!({
        "protocol": 1,
        "consent": { "source": false, "sink": consent_sink },
        "since": since,
        "sink": { "browser": "chrome", "open": true, "injected_at": 1_765_000_000 },
    })
}

/// Roles set and github.com kept, through the owner's own forms.
async fn arrange(hub: &Hub) {
    for (id, role) in [(&hub.laptop.0, "source"), (&hub.agent.0, "sink")] {
        let (status, body) = owner_post(
            hub,
            &format!("/cookies/machines/{id}/role"),
            &[("role", role)],
        )
        .await;
        assert!(status.is_redirection(), "{status} {body}");
    }
    let (status, body) = owner_post(hub, "/cookies/keep", &[("domain", "github.com")]).await;
    assert!(status.is_redirection(), "{status} {body}");
}

/// Every file under `dir`, recursively: (path, bytes).
fn files(dir: &Path) -> Vec<(PathBuf, Vec<u8>)> {
    let mut out = Vec::new();
    for e in fs::read_dir(dir).unwrap().flatten() {
        let p = e.path();
        if p.is_dir() {
            out.extend(files(&p));
        } else {
            out.push((p.clone(), fs::read(&p).unwrap()));
        }
    }
    out
}

fn contains(hay: &[u8], needle: &str) -> bool {
    hay.windows(needle.len()).any(|w| w == needle.as_bytes())
}

fn mode(p: &Path) -> u32 {
    fs::metadata(p).unwrap().permissions().mode() & 0o777
}

#[tokio::test]
#[allow(
    clippy::too_many_lines,
    reason = "full canary, consent, and allowlist invariant sweep"
)]
async fn values_reach_only_a_consenting_sink() {
    let hub = hub(true);
    arrange(&hub).await;

    // Source strictly requires two-key consent: hub role alone (consent.source = false)
    // must refuse every cookie and record nothing.
    let mut unconsented_push = push_body();
    unconsented_push["consent"]["source"] = json!(false);
    let (status, _, body) = sync(&hub, &hub.laptop.1, &unconsented_push).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let a: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(
        (a["accepted"].as_u64(), a["dropped"].as_u64()),
        (Some(0), Some(4)),
        "source without local consent must never upload cookies"
    );

    let (status, headers, body) = sync(&hub, &hub.laptop.1, &push_body()).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let a: Value = serde_json::from_str(&body).unwrap();
    // Kept: one. Refused: the hub's session name, an unkept domain, the hub's own host.
    assert_eq!(
        (a["accepted"].as_u64(), a["dropped"].as_u64()),
        (Some(1), Some(3))
    );
    assert_eq!(a["role"], "source");
    assert_eq!(
        a["delete"],
        json!(["all"]),
        "a source that isn't a sink holds nothing"
    );
    assert_eq!(a["policy"]["hard_block_hosts"], json!([HUB_HOST]));
    assert_eq!(a["policy"]["hard_block_names"], json!(["__Host-mixtape"]));
    assert!(!body.contains(KEPT), "a source never gets cookies back");
    assert_eq!(headers[header::CACHE_CONTROL], "no-store");

    // The hub-assigned sink gets the kept value even WITHOUT local consent.sink = true.
    let (status, _, body) = sync(&hub, &hub.agent.1, &pull_body(0, false)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let a: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(a["full"], true);
    assert_eq!(a["domains"], json!(["github.com"]));
    assert_eq!(a["cookies"][0]["value"], KEPT);
    assert_eq!(a["cookies"][0]["name"], "user_session");
    for never in [NOT_KEPT, HUB_SESSION, HUB_HOST_VALUE] {
        assert!(!body.contains(never), "{never} reached the sink");
    }
    // With consent.sink = true it continues working identically (backwards compatibility).
    let (status, _, body) = sync(&hub, &hub.agent.1, &pull_body(0, true)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(body.contains(KEPT));
    // Once the owner sets its hub role to Off, it gets nothing and is told to remove all.
    let (status, _) = owner_post(
        &hub,
        &format!("/cookies/machines/{}/role", hub.agent.0),
        &[("role", "off")],
    )
    .await;
    assert!(status.is_redirection());
    let (_, _, body) = sync(&hub, &hub.agent.1, &pull_body(0, true)).await;
    assert!(!body.contains(KEPT));
    assert_eq!(
        serde_json::from_str::<Value>(&body).unwrap()["delete"],
        json!(["all"])
    );
    let (status, _) = owner_post(
        &hub,
        &format!("/cookies/machines/{}/role", hub.agent.0),
        &[("role", "sink")],
    )
    .await;
    assert!(status.is_redirection());

    // Nothing in the state folder holds a value, and no file name says which site.
    let cookies_dir = hub.state.join("cookies");
    assert_eq!(mode(&cookies_dir), 0o700);
    assert_eq!(mode(&cookies_dir.join("vault")), 0o700);
    assert_eq!(mode(&cookies_dir.join("index.json")), 0o600);
    for (path, bytes) in files(&hub.state) {
        for v in [KEPT, NOT_KEPT, HUB_SESSION, HUB_HOST_VALUE] {
            assert!(
                !contains(&bytes, v),
                "{} holds a cookie value",
                path.display()
            );
        }
        let name = path.file_name().unwrap().to_string_lossy().into_owned();
        assert!(!name.contains("github"), "{name}");
    }
    let vault: Vec<_> = fs::read_dir(cookies_dir.join("vault"))
        .unwrap()
        .flatten()
        .collect();
    assert_eq!(vault.len(), 1);
    assert_eq!(mode(&vault[0].path()), 0o600);

    // Pages, the drawer, Home and the CLI's JSON show metadata, never a value,
    // and in Allowlist mode never record or show non-allowlisted domains (like gitlab.com).
    let index_text = fs::read_to_string(cookies_dir.join("index.json")).unwrap();
    assert!(
        index_text.contains("github.com") && !index_text.contains("gitlab.com"),
        "non-allowlisted domain must never be persisted in index.json: {index_text}"
    );
    let (status, list) = page(&hub, "/cookies").await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        list.contains("github.com") && !list.contains("gitlab.com"),
        "{list}"
    );
    let (status, all_list) = page(&hub, "/cookies?show=all").await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        all_list.contains("github.com") && !all_list.contains("gitlab.com"),
        "{all_list}"
    );
    assert!(
        list.contains("Removes it from Mixtape and your agent machines&#39; browsers")
            || list.contains("Removes it from Mixtape and your agent machines' browsers")
    );
    assert!(list.contains("The session stays valid at"));
    let (status, drawer) = page(&hub, "/cookies/d/github.com/drawer").await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        drawer.contains("user_session") && drawer.contains("HttpOnly"),
        "{drawer}"
    );
    let (_, home) = page(&hub, "/").await;
    assert!(
        !home.contains("new domain seen on laptop"),
        "allowlist mode must not leak non-allowlisted domains onto Home: {home}"
    );
    let req = Request::get("/api/admin/cookies")
        .header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {}", hub.cli))
        .body(Body::empty())
        .unwrap();
    let (status, _, admin) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{admin}");
    assert!(admin.contains("user_session") && !admin.contains("gitlab.com"));
    for text in [&list, &drawer, &home, &admin] {
        for v in [KEPT, NOT_KEPT, HUB_SESSION, HUB_HOST_VALUE] {
            assert!(!text.contains(v));
        }
    }
}

#[tokio::test]
async fn each_route_checks_its_own_credential() {
    let hub = hub(true);
    arrange(&hub).await;
    // Machines' routes: a client token, not a CLI token, not nothing.
    for token in ["", hub.cli.as_str(), "0".repeat(64).as_str()] {
        let (status, ..) = sync(&hub, token, &push_body()).await;
        assert_eq!(status, StatusCode::UNAUTHORIZED, "{token}");
    }
    let req = Request::get("/api/cookies/policy")
        .header("tailscale-user-login", LOGIN)
        .body(Body::empty())
        .unwrap();
    assert_eq!(send(&hub, req).await.0, StatusCode::UNAUTHORIZED);
    // The CLI's routes: a CLI token, not a client token.
    let req = Request::get("/api/admin/cookies")
        .header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {}", hub.laptop.1))
        .body(Body::empty())
        .unwrap();
    assert_eq!(send(&hub, req).await.0, StatusCode::UNAUTHORIZED);
    // A CLI token can't keep, turn on or revoke everything: there are no such routes.
    for path in [
        "/api/admin/cookies/keep",
        "/api/admin/cookies/on",
        "/api/admin/cookies/revoke-all",
    ] {
        let req = machine_req(path, &hub.cli, &json!({ "domain": "gitlab.com" }));
        let (status, ..) = send(&hub, req).await;
        assert!(
            status == StatusCode::NOT_FOUND || status == StatusCode::METHOD_NOT_ALLOWED,
            "{path}: {status}"
        );
    }
    // The owner's forms: a session from this origin, with its CSRF token.
    let body = format!("csrf={}&domain=gitlab.com", urlencode(&hub.csrf));
    for (cookie, origin) in [
        (None, ORIGIN),
        (Some(hub.cookie.as_str()), "https://evil.example"),
    ] {
        let mut req = Request::post("/cookies/keep")
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
        if let Some(c) = cookie {
            req = req.header(header::COOKIE, c);
        }
        let (status, ..) = send(&hub, req.body(Body::from(body.clone())).unwrap()).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{origin}");
    }
    // Revoke all and turning on need a fresh tap's grant; a made-up one is refused.
    sync(&hub, &hub.laptop.1, &push_body()).await;
    let (status, _) = owner_post(&hub, "/cookies/revoke-all", &[("grant", "nope")]).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert_eq!(
        fs::read_dir(hub.state.join("cookies/vault"))
            .unwrap()
            .count(),
        1,
        "nothing was revoked"
    );
    // The hub's own host can't be kept.
    let (status, body) = owner_post(&hub, "/cookies/keep", &[("domain", HUB_HOST)]).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
}

#[tokio::test]
async fn turning_on_needs_a_tap_and_off_wipes_everything() {
    let off = hub(false);
    let (status, body) = page(&off, "/cookies").await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.contains("Cookies are off") && body.contains("data-confirm=\"cookies_on\""));
    assert!(
        body.contains("title-stripe stripe-cookies"),
        "off-state still wears the cyan title stripe"
    );
    assert!(
        !body.contains("href=\"/cookies\" title=\"Cookies\""),
        "no nav item while off"
    );
    let (status, _) = owner_post(&off, "/settings/cookies", &[("on", "1")]).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "no grant, no turning on");
    let (status, _) = owner_post(&off, "/settings/cookies", &[("on", "1"), ("grant", "x")]).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    // Off, a sink is still answered: remove everything.
    let (status, _, body) = sync(&off, &off.agent.1, &pull_body(5, true)).await;
    assert_eq!(status, StatusCode::OK);
    let a: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(
        (a["enabled"].clone(), a["delete"].clone()),
        (json!(false), json!(["all"]))
    );

    let hub = hub(true);
    arrange(&hub).await;
    sync(&hub, &hub.laptop.1, &push_body()).await;
    let (_, nav) = page(&hub, "/cookies").await;
    // Cookies sits in the primary striped section right after MCP, before the Machines divider,
    // wearing the 5th stripe (cyan).
    let mcp_at = nav.find("<li><a href=\"/mcp\"").unwrap();
    let cookies_at = nav.find("<li><a href=\"/cookies\"").unwrap();
    let machines_at = nav
        .find("<li class=\"nav-sep\"><a href=\"/machines\"")
        .unwrap();
    assert!(mcp_at < cookies_at && cookies_at < machines_at);
    assert!(
        nav[cookies_at..machines_at]
            .contains("<span class=\"stripe stripe-cookies\" aria-hidden=\"true\">")
    );
    let (_, home) = page(&hub, "/").await;
    assert!(
        home.contains("stripe-bar stripe-cookies") && home.contains("1 domain synced"),
        "{home}"
    );
    // Off: no tap, the vault emptied, every role off, every sink told.
    let (status, _) = owner_post(&hub, "/settings/cookies", &[("on", "0")]).await;
    assert!(status.is_redirection());
    assert_eq!(
        fs::read_dir(hub.state.join("cookies/vault"))
            .unwrap()
            .count(),
        0
    );
    let (_, _, body) = sync(&hub, &hub.agent.1, &pull_body(1, true)).await;
    let a: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(a["enabled"], false);
    assert_eq!(a["delete"], json!(["all"]));
    assert!(!body.contains(KEPT));
    let (_, body) = page(&hub, "/cookies").await;
    assert!(body.contains("Cookies are off"));
}

#[tokio::test]
async fn revoking_reaches_sinks_and_the_cli_can_only_take_away() {
    let hub = hub(true);
    arrange(&hub).await;
    sync(&hub, &hub.laptop.1, &push_body()).await;
    let (_, _, body) = sync(&hub, &hub.agent.1, &pull_body(0, true)).await;
    let since = serde_json::from_str::<Value>(&body).unwrap()["generation"]
        .as_u64()
        .unwrap();
    // Nothing new: nothing sent.
    let (_, _, body) = sync(&hub, &hub.agent.1, &pull_body(since, true)).await;
    let a: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(
        (a["full"].clone(), a["cookies"].clone()),
        (json!(false), json!([]))
    );
    // The CLI revokes one cookie: the sink hears of it.
    let req = machine_req(
        "/api/admin/cookies/revoke",
        &hub.cli,
        &json!({ "domain": "github.com", "name": "user_session" }),
    );
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let (_, _, body) = sync(&hub, &hub.agent.1, &pull_body(since, true)).await;
    let a: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(
        a["delete"],
        json!([{ "domain": "github.com" }, { "cookie": { "domain": "github.com", "name": "user_session", "path": "/" } }])
    );
    assert!(!body.contains(KEPT));
    assert_eq!(
        fs::read_dir(hub.state.join("cookies/vault"))
            .unwrap()
            .count(),
        0
    );
    // The CLI turns cookie sync off.
    let req = machine_req("/api/admin/cookies/off", &hub.cli, &json!({}));
    assert_eq!(send(&hub, req).await.0, StatusCode::OK);
    let (_, body) = page(&hub, "/cookies").await;
    assert!(body.contains("Cookies are off"));
}

#[tokio::test]
async fn the_sync_answer_is_never_compressed_and_the_policy_is_cached_by_version() {
    let hub = hub(true);
    arrange(&hub).await;
    // Enough cookies that compression would kick in.
    let mut body = push_body();
    let many: Vec<Value> = (0..40)
        .map(|i| cookie("github.com", &format!("c{i}"), KEPT))
        .collect();
    body["cookies"] = json!(many);
    sync(&hub, &hub.laptop.1, &body).await;
    let (status, headers, text) = sync(&hub, &hub.agent.1, &pull_body(0, true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(text.len() > 2048);
    assert!(
        headers.get(header::CONTENT_ENCODING).is_none(),
        "{headers:?}"
    );
    assert_eq!(headers[header::CACHE_CONTROL], "no-store");
    assert!(text.contains(KEPT));

    let ask = |v: Option<u64>| {
        let path = v.map_or_else(
            || "/api/cookies/policy".to_owned(),
            |v| format!("/api/cookies/policy?v={v}"),
        );
        Request::get(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::AUTHORIZATION, format!("Bearer {}", hub.laptop.1))
            .body(Body::empty())
            .unwrap()
    };
    let (status, _, text) = send(&hub, ask(None)).await;
    assert_eq!(status, StatusCode::OK);
    let p: Value = serde_json::from_str(&text).unwrap();
    assert_eq!(p["role"], "source");
    assert_eq!(p["enabled"], true);
    assert_eq!(p["policy"]["rules"][0]["pattern"], "github.com");
    let v = p["policy"]["version"].as_u64().unwrap();
    assert_eq!(send(&hub, ask(Some(v))).await.0, StatusCode::NOT_MODIFIED);
    let (status, _) = owner_post(
        &hub,
        "/cookies/policy",
        &[("mode", "blocklist"), ("grant", &hub.grants.0)],
    )
    .await;
    assert!(status.is_redirection());
    assert_eq!(send(&hub, ask(Some(v))).await.0, StatusCode::OK);
}

/// Widening the policy to a blocklist (every site in the browser) takes a fresh tap's
/// grant for exactly that, once; narrowing back to an allowlist takes none.
#[tokio::test]
async fn widening_to_a_blocklist_needs_a_tap_and_narrowing_doesnt() {
    let hub = hub(true);
    let mode = |hub: &Hub| {
        let idx: Value = serde_json::from_slice(
            &fs::read(hub.state.join("cookies/index.json")).unwrap_or_default(),
        )
        .unwrap_or_default();
        idx["policy"]["mode"]
            .as_str()
            .unwrap_or("allowlist")
            .to_owned()
    };
    let (status, body) = owner_post(&hub, "/cookies/policy", &[("mode", "blocklist")]).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "no grant: {body}");
    let (status, _) = owner_post(
        &hub,
        "/cookies/policy",
        &[("mode", "blocklist"), ("grant", "made-up")],
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN, "a made-up grant");
    let (status, _) = owner_post(
        &hub,
        "/cookies/policy",
        &[("mode", "blocklist"), ("grant", &hub.grants.1)],
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN, "another action's grant");
    assert_eq!(mode(&hub), "allowlist");

    let (status, body) = owner_post(
        &hub,
        "/cookies/policy",
        &[("mode", "blocklist"), ("grant", &hub.grants.0)],
    )
    .await;
    assert!(status.is_redirection(), "{status} {body}");
    assert_eq!(mode(&hub), "blocklist");

    // Narrowing needs no tap; widening again can't reuse the spent grant.
    let (status, _) = owner_post(&hub, "/cookies/policy", &[("mode", "allowlist")]).await;
    assert!(status.is_redirection());
    assert_eq!(mode(&hub), "allowlist");
    let (status, _) = owner_post(
        &hub,
        "/cookies/policy",
        &[("mode", "blocklist"), ("grant", &hub.grants.0)],
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN, "a grant is used once");
    assert_eq!(mode(&hub), "allowlist");

    // The page asks for the tap on Blocklist only.
    let (_, page) = page(&hub, "/cookies").await;
    assert!(
        page.contains("data-confirm=\"cookies_blocklist\""),
        "{page}"
    );
}

#[tokio::test]
async fn oversized_and_malformed_pushes_are_refused_without_echo() {
    let hub = hub(true);
    arrange(&hub).await;
    let big = "x".repeat(mixtape_core::cookies::MAX_BODY + 1);
    let req = Request::post("/api/cookies/sync")
        .header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {}", hub.laptop.1))
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from(big))
        .unwrap();
    assert_eq!(send(&hub, req).await.0, StatusCode::PAYLOAD_TOO_LARGE);
    let bad = json!({ "protocol": 1, "cookies": [{ "value": KEPT }] });
    let (status, _, text) = sync(&hub, &hub.laptop.1, &bad).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert!(!text.contains(KEPT));
    let mut too_many = push_body();
    too_many["cookies"] = json!(
        (0..=mixtape_core::cookies::MAX_COOKIES_PER_PUSH)
            .map(|i| cookie("github.com", &format!("c{i}"), "v"))
            .collect::<Vec<_>>()
    );
    let (status, _, text) = sync(&hub, &hub.laptop.1, &too_many).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{text}");
    let wrong = json!({ "protocol": 9 });
    assert_eq!(
        sync(&hub, &hub.laptop.1, &wrong).await.0,
        StatusCode::BAD_REQUEST
    );
}

/// A real mxtp cookie tick against this hub served over TCP: a source machine reads a
/// Firefox store (made with the `sqlite3` CLI), filters it with the hub's policy before
/// anything leaves it and pushes; a sink machine pulls and injects into a stand-in browser
/// over CDP, keeps only keys on disk, and takes a cookie back out once it is revoked.
mod client_end_to_end {
    use std::io::{BufRead as _, BufReader, Read as _, Write as _};
    use std::net::{TcpListener, TcpStream};
    use std::path::{Path, PathBuf};
    use std::sync::{Arc, Mutex};

    use axum::body::Body;
    use axum::http::{HeaderValue, Request, header};
    use mixtape_client::config::{Config, CookiesConfig, Paths};
    use mixtape_client::cookies::{Engine, Ticked, tick};
    use serde_json::{Value, json};

    use super::{
        HUB_HOST, HUB_HOST_VALUE, HUB_SESSION, KEPT, LOGIN, NOT_KEPT, arrange, files, hub, send,
    };

    fn sqlite3(db: &Path, sql: &str) -> bool {
        let Ok(o) = std::process::Command::new("sqlite3")
            .arg(db)
            .arg(sql)
            .output()
        else {
            eprintln!("note: sqlite3 isn't installed; this test is skipped");
            return false;
        };
        assert!(o.status.success(), "{}", String::from_utf8_lossy(&o.stderr));
        true
    }

    /// A home with a Firefox profile holding the canary cookies.
    fn firefox_home(home: &Path) -> bool {
        let root = home.join(".mozilla/firefox");
        std::fs::create_dir_all(root.join("abc.default-release")).unwrap();
        std::fs::write(
            root.join("profiles.ini"),
            "[Profile0]\nName=default-release\nIsRelative=1\nPath=abc.default-release\nDefault=1\n",
        )
        .unwrap();
        let row = |name: &str, value: &str, host: &str| {
            format!(
                "INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('{name}', '{value}', '{host}', '/', 4000000000, 1, 1, 1, 1);"
            )
        };
        let sql = [
            "PRAGMA journal_mode=WAL;".to_owned(),
            "CREATE TABLE moz_cookies (id INTEGER PRIMARY KEY, originAttributes TEXT NOT NULL DEFAULT '', name TEXT, value TEXT, host TEXT, path TEXT, expiry INTEGER, lastAccessed INTEGER, creationTime INTEGER, isSecure INTEGER, isHttpOnly INTEGER, inBrowserElement INTEGER DEFAULT 0, sameSite INTEGER DEFAULT 0, rawSameSite INTEGER DEFAULT 0, schemeMap INTEGER DEFAULT 0);".to_owned(),
            row("user_session", KEPT, ".github.com"),
            row("__Host-mixtape", HUB_SESSION, "github.com"),
            row("_gitlab_session", NOT_KEPT, ".gitlab.com"),
            row("anything", HUB_HOST_VALUE, HUB_HOST),
        ]
        .join("\n");
        sqlite3(&root.join("abc.default-release/cookies.sqlite"), &sql)
    }

    fn machine(home: &Path, hub: &str, token: &str, cookies: CookiesConfig) -> (Paths, Config) {
        let paths = Paths::new(home);
        let config = Config {
            hub: hub.to_owned(),
            client_id: "c".into(),
            token: token.to_owned(),
            machine: "m".into(),
            adopt: Vec::new(),
            project_roots: Vec::new(),
            memory_store: None,
            cookies,
            artifacts: mixtape_client::config::ArtifactsConfig::default(),
            board_remote_actions: false,
        };
        config.save(&paths.config).unwrap();
        (paths, config)
    }

    async fn run(paths: &Paths, config: &Config, engine: Engine) -> (Ticked, Engine) {
        let (paths, config) = (paths.clone(), config.clone());
        tokio::task::spawn_blocking(move || {
            let mut engine = engine;
            let t = tick(&paths, &config, &mut engine);
            (t, engine)
        })
        .await
        .unwrap()
    }

    fn frame_in(s: &mut TcpStream) -> Option<(u8, Vec<u8>)> {
        let mut h = [0u8; 2];
        s.read_exact(&mut h).ok()?;
        let len = match h[1] & 0x7f {
            126 => {
                let mut b = [0u8; 2];
                s.read_exact(&mut b).ok()?;
                usize::from(u16::from_be_bytes(b))
            }
            127 => {
                let mut b = [0u8; 8];
                s.read_exact(&mut b).ok()?;
                usize::try_from(u64::from_be_bytes(b)).ok()?
            }
            n => usize::from(n),
        };
        let mut m = [0u8; 4];
        s.read_exact(&mut m).ok()?;
        let mut p = vec![0u8; len];
        s.read_exact(&mut p).ok()?;
        for (i, b) in p.iter_mut().enumerate() {
            *b ^= m[i % 4];
        }
        Some((h[0] & 0x0f, p))
    }

    fn frame_out(s: &mut TcpStream, p: &[u8]) {
        let mut f = vec![0x81];
        if p.len() < 126 {
            f.push(u8::try_from(p.len()).unwrap());
        } else {
            f.push(126);
            f.extend_from_slice(&u16::try_from(p.len()).unwrap().to_be_bytes());
        }
        f.extend_from_slice(p);
        s.write_all(&f).unwrap();
    }

    fn cdp_reply(msg: &Value, jar: &mut Vec<Value>) -> Value {
        match msg["method"].as_str() {
            Some("Target.getTargets") => {
                json!({ "targetInfos": [{ "targetId": "P", "type": "page" }] })
            }
            Some("Target.attachToTarget") => json!({ "sessionId": "S" }),
            Some("Storage.getCookies") => json!({ "cookies": jar }),
            Some("Storage.setCookies") => {
                if let Some(cookies) = msg["params"]["cookies"].as_array() {
                    for c in cookies {
                        let name = c["name"].as_str().unwrap_or_default();
                        let domain = c
                            .get("domain")
                            .and_then(Value::as_str)
                            .or_else(|| {
                                c.get("url")
                                    .and_then(Value::as_str)
                                    .and_then(|u| u.split("://").nth(1))
                                    .and_then(|rest| rest.split('/').next())
                            })
                            .unwrap_or_default();
                        let path = c["path"].as_str().unwrap_or("/");
                        jar.retain(|e| {
                            !(e["domain"] == domain && e["name"] == name && e["path"] == path)
                        });
                        jar.push(json!({
                            "domain": domain,
                            "name": name,
                            "path": path,
                        }));
                    }
                }
                json!({})
            }
            Some("Network.deleteCookies") => {
                let params = &msg["params"];
                let name = params["name"].as_str().unwrap_or_default();
                let domain = params.get("domain").and_then(Value::as_str);
                let path = params.get("path").and_then(Value::as_str);
                jar.retain(|e| {
                    !(e["name"] == name
                        && domain.is_none_or(|d| e["domain"] == d)
                        && path.is_none_or(|p| e["path"] == p))
                });
                json!({})
            }
            _ => json!({}),
        }
    }

    /// A stand-in Chromium on a loopback port: every CDP call it gets is recorded, and an
    /// in-memory cookie jar backs `Storage.setCookies`, `Storage.getCookies`, and
    /// `Network.deleteCookies` across connections.
    fn browser() -> (u16, Arc<Mutex<Vec<Value>>>) {
        let l = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = l.local_addr().unwrap().port();
        let calls = Arc::new(Mutex::new(Vec::new()));
        let seen = Arc::clone(&calls);
        std::thread::spawn(move || {
            let mut jar: Vec<Value> = Vec::new();
            for conn in l.incoming() {
                let Ok(mut s) = conn else { return };
                let mut r = BufReader::new(s.try_clone().unwrap());
                let mut first = String::new();
                r.read_line(&mut first).unwrap();
                let mut key = String::new();
                loop {
                    let mut l = String::new();
                    r.read_line(&mut l).unwrap();
                    if l.trim().is_empty() {
                        break;
                    }
                    if let Some(v) = l.strip_prefix("Sec-WebSocket-Key:") {
                        v.trim().clone_into(&mut key);
                    }
                }
                if first.starts_with("GET /json/version") {
                    let body = json!({ "Browser": "Chrome/131.0.0.0",
                        "webSocketDebuggerUrl": format!("ws://127.0.0.1:{port}/devtools/browser/e2e") })
                    .to_string();
                    write!(
                        s,
                        "HTTP/1.1 200 OK\r\nContent-Length: {}\r\n\r\n{body}",
                        body.len()
                    )
                    .unwrap();
                    continue;
                }
                let accept = mixtape_client::cookies::ws::accept_key(&key);
                write!(s, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: {accept}\r\n\r\n").unwrap();
                while let Some((op, p)) = frame_in(&mut s) {
                    if op == 8 {
                        break;
                    }
                    let msg: Value = serde_json::from_slice(&p).unwrap();
                    seen.lock().unwrap().push(msg.clone());
                    let result = cdp_reply(&msg, &mut jar);
                    frame_out(
                        &mut s,
                        json!({ "id": msg["id"], "result": result })
                            .to_string()
                            .as_bytes(),
                    );
                }
            }
        });
        (port, calls)
    }

    fn closed_port() -> u16 {
        let l = TcpListener::bind("127.0.0.1:0").unwrap();
        l.local_addr().unwrap().port()
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    #[allow(clippy::too_many_lines, reason = "one story, source to sink and back")]
    async fn a_real_client_pushes_and_a_real_sink_injects() {
        let tmp = tempfile::tempdir().unwrap();
        let laptop_home: PathBuf = tmp.path().join("laptop");
        if !firefox_home(&laptop_home) {
            return;
        }
        let hub = hub(true);
        arrange(&hub).await;
        let app = hub.app.clone().layer(axum::middleware::map_request(
            |mut req: Request<Body>| async move {
                // As tailscale serve says who a request is from.
                req.headers_mut()
                    .insert("tailscale-user-login", HeaderValue::from_static(LOGIN));
                req
            },
        ));
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let origin = format!("http://{}", listener.local_addr().unwrap());
        tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });

        // Source WITHOUT local consent.source = true must NOT push anything even though
        // the hub role is Source.
        let (unconsented_p, unconsented_c) = machine(
            &laptop_home,
            &origin,
            &hub.laptop.1,
            CookiesConfig {
                source: false,
                sink: false,
                browsers: vec!["firefox".into()],
                ..CookiesConfig::default()
            },
        );
        let (t, _) = run(&unconsented_p, &unconsented_c, Engine::default()).await;
        assert_eq!(t, Ticked::default());
        assert_eq!(
            std::fs::read_dir(hub.state.join("cookies/vault"))
                .unwrap()
                .count(),
            0,
            "unconsented source must never push cookies"
        );

        // The consented source: only the allowlisted cookie & domain leave the machine.
        let (lp, lc) = machine(
            &laptop_home,
            &origin,
            &hub.laptop.1,
            CookiesConfig {
                source: true,
                browsers: vec!["firefox".into()],
                ..CookiesConfig::default()
            },
        );
        let (t, engine) = run(&lp, &lc, Engine::default()).await;
        assert_eq!(t.problems, Vec::<String>::new());
        assert_eq!(
            t.lines,
            ["Cookies: sent 1 for 1 site (the hub kept 1, dropped 0)."],
            "the client refused the rest itself"
        );
        // Non-allowlisted domain (gitlab.com) never reached the hub in Allowlist mode.
        let index_text = std::fs::read_to_string(hub.state.join("cookies/index.json")).unwrap();
        assert!(
            index_text.contains("github.com") && !index_text.contains("gitlab.com"),
            "non-allowlisted domain leaked into hub index: {index_text}"
        );
        // Nothing changed: nothing is read or sent again.
        let (t, _) = run(&lp, &lc, engine).await;
        assert_eq!(t, Ticked::default());

        // The hub-assigned sink (WITHOUT local sink = true!), with no browser open yet:
        // nothing applied, its place kept.
        let agent_home = tmp.path().join("agent");
        let (ap, mut ac) = machine(
            &agent_home,
            &origin,
            &hub.agent.1,
            CookiesConfig {
                source: false,
                sink: false,
                cdp_port: closed_port(),
                ..CookiesConfig::default()
            },
        );
        let (t, _) = run(&ap, &ac, Engine::default()).await;
        assert_eq!(t.problems.len(), 1, "{t:?}");
        assert!(t.problems[0].contains("weren't injected"), "{t:?}");
        let state = ap.state.with_file_name("cookies.json");
        assert!(!state.exists(), "nothing applied, nothing recorded");

        // The browser open: the kept cookie is injected; only its key is kept on disk.
        let (port, calls) = browser();
        ac.cookies.cdp_port = port;
        let (t, _) = run(&ap, &ac, Engine::default()).await;
        assert_eq!(t.problems, Vec::<String>::new());
        assert_eq!(
            t.lines,
            ["Cookies: injected 1 into Chrome/131.0.0.0, removed 0."]
        );
        let set: Vec<Value> = calls
            .lock()
            .unwrap()
            .iter()
            .filter(|c| c["method"] == "Storage.setCookies")
            .cloned()
            .collect();
        assert_eq!(set.len(), 1);
        let c = &set[0]["params"]["cookies"][0];
        assert_eq!(
            (
                c["name"].as_str(),
                c["value"].as_str(),
                c["domain"].as_str()
            ),
            (Some("user_session"), Some(KEPT), Some(".github.com"))
        );
        let text = std::fs::read_to_string(&state).unwrap();
        assert!(
            text.contains("user_session") && !text.contains(KEPT),
            "{text}"
        );
        let mode = std::os::unix::fs::PermissionsExt::mode(
            &std::fs::metadata(&state).unwrap().permissions(),
        );
        assert_eq!(mode & 0o777, 0o600);
        let applied = serde_json::from_str::<Value>(&text).unwrap()["applied_gen"]
            .as_u64()
            .unwrap();
        assert!(applied > 0);

        // Revoked on the hub (the CLI's route): the sink takes it back out.
        let req = Request::post("/api/admin/cookies/revoke")
            .header("tailscale-user-login", LOGIN)
            .header(header::AUTHORIZATION, format!("Bearer {}", hub.cli))
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(json!({ "domain": "github.com" }).to_string()))
            .unwrap();
        assert!(send(&hub, req).await.0.is_success());
        calls.lock().unwrap().clear();
        let (t, _) = run(&ap, &ac, Engine::default()).await;
        assert_eq!(t.problems, Vec::<String>::new());
        let deleted: Vec<Value> = calls
            .lock()
            .unwrap()
            .iter()
            .filter(|c| c["method"] == "Network.deleteCookies")
            .map(|c| c["params"].clone())
            .collect();
        assert_eq!(
            deleted,
            [json!({ "name": "user_session", "domain": ".github.com", "path": "/" })]
        );
        let after: Value = serde_json::from_str(&std::fs::read_to_string(&state).unwrap()).unwrap();
        assert_eq!(after["injected"], json!([]));

        // No value ever reached a file on either machine or the hub in the clear.
        // (The laptop's own browser store holds them, as it did before; mxtp's files
        // there are client.toml and nothing else.)
        for dir in [
            &hub.state,
            &laptop_home.join(".config"),
            &laptop_home.join(".local"),
            &agent_home,
        ] {
            if !dir.exists() {
                continue;
            }
            for (p, bytes) in files(dir) {
                for canary in [KEPT, NOT_KEPT, HUB_SESSION, HUB_HOST_VALUE] {
                    assert!(
                        !super::contains(&bytes, canary),
                        "{} holds a value",
                        p.display()
                    );
                }
            }
        }
    }
}

#[tokio::test]
async fn hub_open_prunes_legacy_non_allowlisted_seen_entries() {
    let tmp = tempfile::tempdir().unwrap();
    let state = tmp.path().join("state");
    fs::create_dir_all(state.join("cookies")).unwrap();
    fs::set_permissions(&state, fs::Permissions::from_mode(0o700)).unwrap();
    fs::set_permissions(state.join("cookies"), fs::Permissions::from_mode(0o700)).unwrap();
    fs::write(
        state.join("settings.json"),
        json!({ "cookies": true }).to_string(),
    )
    .unwrap();
    // Seed a legacy index.json containing a non-allowlisted domain in `seen` alongside
    // an allowlisted domain.
    let legacy = json!({
        "generation": 2,
        "policy": {
            "mode": "allowlist",
            "rules": [{ "pattern": "github.com", "verdict": "keep" }],
            "revoked": [],
            "version": 2
        },
        "machines": {},
        "domains": {},
        "seen": {
            "github.com": { "by": { "m1": 3 }, "first": 10, "last": 20, "reviewed": true },
            "legacy-bank.example": { "by": { "m1": 5 }, "first": 10, "last": 20, "reviewed": false }
        },
        "tombstones": [],
        "floor": 0
    });
    fs::write(state.join("cookies/index.json"), legacy.to_string()).unwrap();

    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    init_repo(&knowledge, &[("AGENTS.md", "# Rules\n")]);
    let sources = Sources {
        home,
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &state, Duration::from_mins(30)).unwrap();
    let _app_state = AppState::new(sources, "hub", Vec::new(), Some(writer));
    let cleaned = fs::read_to_string(state.join("cookies/index.json")).unwrap();
    assert!(cleaned.contains("github.com"), "{cleaned}");
    assert!(
        !cleaned.contains("legacy-bank.example"),
        "opening hub in allowlist mode must prune pre-existing non-allowlisted seen domains: {cleaned}"
    );
}

#[tokio::test]
async fn enable_on_this_machine_is_gated_to_matching_desktop_source_only() {
    let hub = hub(true);
    // Make laptop a Source (needs local consent) and agent a Sink (hub-controlled).
    for (id, role) in [(&hub.laptop.0, "source"), (&hub.agent.0, "sink")] {
        let (status, _) = owner_post(
            &hub,
            &format!("/cookies/machines/{id}/role"),
            &[("role", role)],
        )
        .await;
        assert!(status.is_redirection());
    }

    let get_with_ua = |ua: &str| {
        let req = Request::get("/cookies")
            .header("tailscale-user-login", LOGIN)
            .header(header::COOKIE, &hub.cookie)
            .header(header::USER_AGENT, ua)
            .body(Body::empty())
            .unwrap();
        send(&hub, req)
    };

    // Regular browser: no desktop quick-action buttons; plain-English Mixtape Desktop guidance
    // with CLI commands tucked inside collapsible disclosures.
    let (status, _, body) = get_with_ua("Mozilla/5.0 Chrome/130.0").await;
    assert_eq!(status, StatusCode::OK);
    assert!(!body.contains("Share sign-ins from this machine"), "{body}");
    assert!(!body.contains("Open synced browser</a>"), "{body}");
    assert!(
        body.contains("Open Mixtape Desktop on laptop → This machine → Share this browser"),
        "{body}"
    );
    assert!(body.contains("mxtp cookies enable --source"), "{body}");
    assert!(body.contains("mxtp cookies launch"), "{body}");
    assert!(
        body.contains("<details class=\"cli-disclosure\">"),
        "{body}"
    );
    assert!(
        !body.contains("Sink ✓") && !body.contains("Sink —"),
        "{body}"
    );
    assert!(body.contains("Receiving sign-ins"), "{body}");

    // Matching desktop UA for laptop (Source needing consent): renders "Share sign-ins from this machine"
    // once (on laptop's row only), and no desktop button on remote sink row.
    let laptop_ua = format!(
        "Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/{}",
        hub.laptop.0
    );
    let (status, _, body) = get_with_ua(&laptop_ua).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(
        body.matches("Share sign-ins from this machine").count(),
        1,
        "{body}"
    );
    assert!(!body.contains("Open synced browser</a>"), "{body}");

    // Matching desktop UA for agent (Sink): renders "Open synced browser" button once on agent's row,
    // and never renders "Share sign-ins from this machine" on remote laptop.
    let agent_ua = format!("Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/{}", hub.agent.0);
    let (status, _, body) = get_with_ua(&agent_ua).await;
    assert_eq!(status, StatusCode::OK);
    assert!(!body.contains("Share sign-ins from this machine"), "{body}");
    assert_eq!(body.matches("Open synced browser</a>").count(), 1, "{body}");
    assert!(
        body.contains("Open Mixtape Desktop on laptop → This machine → Share this browser"),
        "{body}"
    );

    // Desktop UA without MixtapeClient/<id>: never shows local desktop action buttons.
    let (status, _, body) = get_with_ua("Mozilla/5.0 MixtapeDesktop/2").await;
    assert_eq!(status, StatusCode::OK);
    assert!(!body.contains("Share sign-ins from this machine"), "{body}");
    assert!(!body.contains("Open synced browser</a>"), "{body}");
}

#[tokio::test]
async fn cookies_hides_browser_select_on_sink_and_off_and_refreshes_page_totals() {
    let hub = hub(true);
    // Start with both machines Off: neither renders a browser <select>.
    let (_, body) = page(&hub, "/cookies").await;
    assert!(!body.contains("Browser to read on"), "{body}");
    assert!(!body.contains("Any browser"), "{body}");

    // Assign laptop=source, agent=sink. Neither has reported browsers yet:
    // agent (Sink) gets no browser select or text; laptop (Source) gets muted "Any browser"
    // rather than a 1-option <select>.
    for (id, role) in [(&hub.laptop.0, "source"), (&hub.agent.0, "sink")] {
        let (status, _) = owner_post(
            &hub,
            &format!("/cookies/machines/{id}/role"),
            &[("role", role)],
        )
        .await;
        assert!(status.is_redirection());
    }
    let (_, body) = page(&hub, "/cookies").await;
    assert!(!body.contains("Browser to read on agent"), "{body}");
    assert!(!body.contains("signin-browser-"), "{body}");
    assert_eq!(body.matches("Any browser").count(), 1, "{body}");

    // Once laptop reports a browser via sync, laptop gets the browser <select>, while agent (Sink) still does not.
    sync(&hub, &hub.laptop.1, &push_body()).await;
    let (_, body) = page(&hub, "/cookies").await;
    assert!(
        body.contains(&format!("id=\"signin-browser-{}\"", hub.laptop.0)),
        "{body}"
    );
    assert!(
        !body.contains(&format!("id=\"signin-browser-{}\"", hub.agent.0)),
        "{body}"
    );

    // AJAX keep returns updated page-totals fragment in the JSON response.
    let form = format!("csrf={}&domain=linear.app", hub.csrf);
    let req = Request::post("/browser-signins/keep")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, &hub.cookie)
        .header(header::ACCEPT, "application/json")
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .header("x-mixtape-page", "/cookies")
        .header(
            "x-mixtape-fragments",
            "page-totals signin-tabs signin-domains",
        )
        .body(Body::from(form))
        .unwrap();
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let j: Value = serde_json::from_str(&body).unwrap();
    let totals = j["fragments"]["page-totals"].as_str().unwrap_or("");
    assert!(
        totals.contains("1 domain · 0 cookies"),
        "expected updated masthead count in fragment, got: {body}"
    );
}

fn signin_add_form(html: &str) -> &str {
    let start = html
        .find("<form class=\"setting-row signin-add\"")
        .expect("signin-add form missing");
    let end = start + html[start..].find("</form>").expect("form end") + "</form>".len();
    &html[start..end]
}

#[tokio::test]
async fn domain_form_defaults_to_block_in_blocklist_mode_and_on_blocked_tab() {
    let hub = hub(true);

    // Only allowed sites mode, default tab: posts to /browser-signins/keep ("Allow website")
    // with a quiet secondary "Block" button targeting /browser-signins/revoke via formaction.
    let (status, body) = page(&hub, "/cookies").await;
    assert_eq!(status, StatusCode::OK);
    let form = signin_add_form(&body);
    assert!(form.contains("action=\"/browser-signins/keep\""), "{form}");
    assert!(form.contains(">Allow website</button>"), "{form}");
    assert!(
        form.contains("formaction=\"/browser-signins/revoke\">Block</button>"),
        "{form}"
    );
    assert!(!form.contains(">Block website</button>"), "{form}");

    // Only allowed sites mode, Blocked tab (?show=revoked): defaults to blocking.
    let (status, body) = page(&hub, "/cookies?show=revoked").await;
    assert_eq!(status, StatusCode::OK);
    let form = signin_add_form(&body);
    assert!(
        form.contains("action=\"/browser-signins/revoke\""),
        "{form}"
    );
    assert!(form.contains(">Block website</button>"), "{form}");
    assert!(
        form.contains("name=\"next\" value=\"/cookies?show=revoked\""),
        "{form}"
    );
    assert!(!form.contains("Allow website"), "{form}");

    // Switch to All except blocked (blocklist) mode: every tab defaults to blocking.
    let (status, body) = owner_post(
        &hub,
        "/cookies/policy",
        &[("mode", "blocklist"), ("grant", &hub.grants.0)],
    )
    .await;
    assert!(status.is_redirection(), "{status} {body}");

    for path in ["/cookies", "/cookies?show=all", "/cookies?show=revoked"] {
        let (status, body) = page(&hub, path).await;
        assert_eq!(status, StatusCode::OK);
        let form = signin_add_form(&body);
        assert!(
            form.contains("action=\"/browser-signins/revoke\""),
            "{path}: {form}"
        );
        assert!(form.contains(">Block website</button>"), "{path}: {form}");
        assert!(!form.contains("Allow website"), "{path}: {form}");
    }

    // Switching back to Only allowed sites via AJAX refreshes #signin-domains to Allow website + Block.
    let form = format!("csrf={}&mode=allowlist", urlencode(&hub.csrf));
    let req = Request::post("/browser-signins/policy")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, &hub.cookie)
        .header(header::ACCEPT, "application/json")
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .header("x-mixtape-page", "/cookies")
        .header(
            "x-mixtape-fragments",
            "page-totals policy signin-tabs signin-domains",
        )
        .body(Body::from(form))
        .unwrap();
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let j: Value = serde_json::from_str(&body).unwrap();
    let refreshed = j["fragments"]["signin-domains"].as_str().unwrap_or("");
    let form = signin_add_form(refreshed);
    assert!(form.contains("action=\"/browser-signins/keep\""), "{form}");
    assert!(form.contains(">Allow website</button>"), "{form}");
    assert!(
        form.contains("formaction=\"/browser-signins/revoke\">Block</button>"),
        "{form}"
    );
}

#[tokio::test]
async fn blocking_www_url_in_blocklist_mode_purges_apex_and_subdomains() {
    let hub = hub(true);
    let (status, _) = owner_post(
        &hub,
        &format!("/cookies/machines/{}/role", hub.laptop.0),
        &[("role", "source")],
    )
    .await;
    assert!(status.is_redirection());
    let (status, body) = owner_post(
        &hub,
        "/cookies/policy",
        &[("mode", "blocklist"), ("grant", &hub.grants.0)],
    )
    .await;
    assert!(status.is_redirection(), "{status} {body}");

    // Seed cookies for bank.com, www.bank.com, and secure.bank.com in blocklist mode.
    let bank_push = json!({
        "protocol": 1,
        "consent": { "source": true, "sink": false },
        "browsers": ["chrome"],
        "since": 0,
        "seen": [
            { "domain": "bank.com", "cookies": 1 },
            { "domain": "www.bank.com", "cookies": 1 },
            { "domain": "secure.bank.com", "cookies": 1 },
            { "domain": "github.com", "cookies": 1 },
        ],
        "cookies": [
            cookie("bank.com", "apex_sid", KEPT),
            cookie("www.bank.com", "www_sid", KEPT),
            cookie("secure.bank.com", "sec_sid", KEPT),
            cookie("github.com", "gh_sid", KEPT),
        ],
    });
    let (status, _, body) = sync(&hub, &hub.laptop.1, &bank_push).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let a: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(a["accepted"].as_u64(), Some(4));

    // Blocking https://www.bank.com/login blocks bank.com (NOT allows it) and purges
    // bank.com, www.bank.com, and secure.bank.com while keeping github.com.
    let (status, body) = owner_post(
        &hub,
        "/browser-signins/revoke",
        &[
            ("domain", "https://www.bank.com/login"),
            ("next", "/cookies?show=revoked"),
        ],
    )
    .await;
    assert!(status.is_redirection(), "{status} {body}");
    let idx: Value =
        serde_json::from_slice(&fs::read(hub.state.join("cookies/index.json")).unwrap()).unwrap();
    let rules = idx["policy"]["rules"].as_array().unwrap();
    assert!(
        rules
            .iter()
            .any(|r| r["pattern"] == "bank.com" && r["verdict"] == "revoke"),
        "expected revoke rule for bank.com: {idx}"
    );
    assert!(
        !rules
            .iter()
            .any(|r| r["pattern"] == "bank.com" && r["verdict"] == "keep"),
        "bank.com must not be kept: {idx}"
    );
    let domains = idx["domains"].as_object().unwrap();
    assert!(!domains.contains_key("bank.com"));
    assert!(!domains.contains_key("www.bank.com"));
    assert!(!domains.contains_key("secure.bank.com"));
    assert!(domains.contains_key("github.com"));

    let (status, revoked_page) = page(&hub, "/cookies?show=revoked").await;
    assert_eq!(status, StatusCode::OK);
    assert!(revoked_page.contains("bank.com"), "{revoked_page}");
    assert!(revoked_page.contains("status-revoked"), "{revoked_page}");
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn discovered_browser_domains_respect_feature_off_blocklist_and_allowlist_picker() {
    // 1. When Cookies is OFF, /api/report drops cookie_domains_discovered and admin API returns empty.
    let off_hub = hub(false);
    let report_body = json!({
        "release": null,
        "at": 1_765_000_000_u64,
        "harnesses": [],
        "problems": [],
        "cookie_domains_discovered": [
            { "domain": "linear.app", "browsers": ["chrome"] },
            { "domain": "chase.com", "browsers": ["chrome"] },
        ],
    });
    let (status, _, body) = send(
        &off_hub,
        machine_req("/api/report", &off_hub.laptop.1, &report_body),
    )
    .await;
    assert_eq!(status, StatusCode::NO_CONTENT, "{body}");
    let clients_text = fs::read_to_string(off_hub.state.join("clients.json")).unwrap();
    assert!(
        !clients_text.contains("linear.app"),
        "feature-off hub must never persist discovered cookie domains: {clients_text}"
    );
    let req = Request::get("/api/admin/cookies/discovered")
        .header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {}", off_hub.cli))
        .body(Body::empty())
        .unwrap();
    let (status, _, body) = send(&off_hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(v["enabled"], false);
    assert_eq!(v["domains"], json!([]));

    // 2. When Cookies is ON, /api/report sanitizes & stores non-sensitive discovered domains,
    // excluding hub_host, sensitive/banking domains, and already-allowlisted/blocklisted domains.
    let hub = hub(true);
    let (status, _) = owner_post(&hub, "/browser-signins/keep", &[("domain", "github.com")]).await;
    assert!(status.is_redirection());
    let (status, _) = owner_post(
        &hub,
        "/browser-signins/revoke",
        &[("domain", "blocked.example")],
    )
    .await;
    assert!(status.is_redirection());

    let report_body = json!({
        "release": null,
        "at": 1_765_000_001_u64,
        "harnesses": [],
        "problems": [],
        "cookie_domains_discovered": [
            { "domain": ".www.linear.app", "browsers": ["chrome", "firefox"] },
            { "domain": "notion.so", "browsers": ["brave"] },
            { "domain": "github.com", "browsers": ["chrome"] },
            { "domain": "blocked.example", "browsers": ["chrome"] },
            { "domain": " blocked.example ", "browsers": ["firefox"] },
            { "domain": "chase.com", "browsers": ["chrome"] },
            { "domain": "1password.com", "browsers": ["chrome"] },
            { "domain": HUB_HOST, "browsers": ["chrome"] },
            { "domain": format!(" {HUB_HOST} "), "browsers": ["firefox"] },
        ],
    });
    let (status, _, body) = send(
        &hub,
        machine_req("/api/report", &hub.laptop.1, &report_body),
    )
    .await;
    assert_eq!(status, StatusCode::NO_CONTENT, "{body}");

    // Verify neither custom-blocked domains nor whitespace-padded hub_host nor sensitive
    // domains were persisted to clients.json on ingress.
    let clients_after_report = fs::read_to_string(hub.state.join("clients.json")).unwrap();
    for forbidden in ["blocked.example", HUB_HOST, "chase.com", "1password.com"] {
        assert!(
            !clients_after_report.contains(forbidden),
            "POST /api/report must drop {forbidden} before persisting clients.json: {clients_after_report}"
        );
    }

    // Signed-in owner sees "From your browsers" with linear.app & notion.so, 1-click Add button,
    // calm machine pill ("laptop") and browser badges, and NEVER blocked/sensitive/allowlisted domains.
    let (status, html) = page(&hub, "/cookies").await;
    assert_eq!(status, StatusCode::OK);
    assert!(html.contains("From your browsers"), "{html}");
    assert!(
        html.contains("data-discovered-row=\"linear.app\""),
        "{html}"
    );
    assert!(html.contains("data-discovered-row=\"notion.so\""), "{html}");
    assert!(html.contains("aria-label=\"Add linear.app\""), "{html}");
    assert!(html.contains("laptop"), "{html}");
    assert!(html.contains("Chrome"), "{html}");
    assert!(html.contains("Firefox"), "{html}");
    for excluded in ["chase.com", "1password.com"] {
        assert!(!html.contains(excluded), "{excluded} leaked into /cookies");
    }
    assert!(!html.contains("data-discovered-row=\"github.com\""));
    assert!(!html.contains("data-discovered-row=\"blocked.example\""));
    assert!(!html.contains(&format!("data-discovered-row=\"{HUB_HOST}\"")));

    // Signed-out visitor sees "Sign in to add" CTA pointing to /signin?next=/cookies%23signin-discovered.
    let signed_out_req = Request::get("/cookies")
        .header("tailscale-user-login", LOGIN)
        .body(Body::empty())
        .unwrap();
    let (status, _, signed_out_html) = send(&hub, signed_out_req).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        signed_out_html.contains("Sign in to add")
            && signed_out_html.contains("/signin?next=/cookies%23signin-discovered"),
        "signed-out /cookies must render Sign in to add CTA: {signed_out_html}"
    );
    assert!(
        !signed_out_html.contains("aria-label=\"Add linear.app\""),
        "signed-out view must not render Add submit button"
    );

    // Admin API GET /api/admin/cookies/discovered returns the filtered list (domain, machines, browsers).
    let req = Request::get("/api/admin/cookies/discovered")
        .header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {}", hub.cli))
        .body(Body::empty())
        .unwrap();
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: Value = serde_json::from_str(&body).unwrap();
    assert_eq!(v["enabled"], true);
    let domains: Vec<&str> = v["domains"]
        .as_array()
        .unwrap()
        .iter()
        .filter_map(|d| d["domain"].as_str())
        .collect();
    assert_eq!(domains, vec!["linear.app", "notion.so"]);

    // 1-click Add moves linear.app into the allowlist and out of "From your browsers".
    let (status, body) =
        owner_post(&hub, "/browser-signins/keep", &[("domain", "linear.app")]).await;
    assert!(status.is_redirection(), "{status} {body}");
    let (_, after_add) = page(&hub, "/cookies").await;
    assert!(!after_add.contains("data-discovered-row=\"linear.app\""));
    assert!(after_add.contains("data-discovered-row=\"notion.so\""));
    assert!(after_add.contains("linear.app"));

    // Turning cookies off purges discovered cookie domains from clients.json immediately.
    let (status, body) = owner_post(&hub, "/settings/browser-signins", &[("on", "0")]).await;
    assert!(status.is_redirection(), "{status} {body}");
    let clients_after_off = fs::read_to_string(hub.state.join("clients.json")).unwrap();
    assert!(
        !clients_after_off.contains("notion.so"),
        "turning cookies off must purge discovered cookie domains: {clients_after_off}"
    );
}
