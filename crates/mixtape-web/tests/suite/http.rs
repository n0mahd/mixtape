use std::fs;

use axum::body::{Body, to_bytes};
use axum::http::{Request, StatusCode};
use tower::ServiceExt as _;

use crate::common::{LOGIN as OWNER, TestHub, send, write};

fn app() -> (tempfile::TempDir, axum::Router) {
    let builder = TestHub::builder().read_only().peers(&["other-box"]);
    let k = builder.knowledge();
    write(&k.join("AGENTS.md"), "# Global rules\n");
    write(
        &k.join("skills/evil/SKILL.md"),
        "---\ndescription: \"<img src=x onerror=alert(1)>\"\n---\n# Evil\n<script>alert('x')</script>\n[click](javascript:alert(1))\n",
    );
    write(
        &k.join("memory/fact.md"),
        "---\nname: fact\ndescription: A fact\nmetadata:\n  type: user\n  host: all\n---\nSee [[fact]].\n",
    );
    let hub = builder.build();
    (hub.tmp, hub.app)
}

async fn get(
    app: &axum::Router,
    path: &str,
    login: Option<&str>,
) -> (StatusCode, axum::http::HeaderMap, String) {
    let mut req = Request::get(path);
    if let Some(login) = login {
        req = req.header("Tailscale-User-Login", login);
    }
    let r = send(app, req.body(Body::empty()).unwrap()).await;
    let text = r.text();
    (r.status, r.headers, text)
}

#[tokio::test]
async fn only_the_owner_gets_in() {
    let (_tmp, app) = app();
    assert_eq!(get(&app, "/", None).await.0, StatusCode::FORBIDDEN);
    assert_eq!(
        get(&app, "/", Some("stranger@github")).await.0,
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        get(&app, "/static/mixtape.css", None).await.0,
        StatusCode::FORBIDDEN
    );
    assert_eq!(get(&app, "/", Some(OWNER)).await.0, StatusCode::OK);
}

#[tokio::test]
async fn every_page_renders_with_strict_headers() {
    let (_tmp, app) = app();
    for path in [
        "/",
        "/skills",
        "/skills?f=outside&q=ev",
        "/skills/private/evil",
        "/instructions",
        "/instructions/global/AGENTS.md",
        "/memory",
        "/memory?kind=user&host=shared",
        "/memory/fact",
        "/hooks",
        "/mcp",
        "/machines",
    ] {
        let (status, headers, body) = get(&app, path, Some(OWNER)).await;
        assert_eq!(status, StatusCode::OK, "{path}");
        let csp = headers["content-security-policy"].to_str().unwrap();
        assert!(
            csp.contains("script-src 'self'") && !csp.contains("unsafe"),
            "{path}"
        );
        assert_eq!(headers["cache-control"], "no-store", "{path}");
        // Not no-referrer: Chrome then sends `Origin: null` on form posts, which the
        // same-origin check on saves must refuse.
        assert_eq!(headers["referrer-policy"], "same-origin", "{path}");
        assert_eq!(
            headers["cross-origin-resource-policy"], "same-origin",
            "{path}"
        );
        assert_eq!(
            headers["strict-transport-security"], "max-age=31536000",
            "{path}"
        );
        assert!(!body.contains(" style=\""), "inline style on {path}");
    }
}

#[tokio::test]
async fn hostile_content_cannot_script_the_page() {
    let (_tmp, app) = app();
    let (_, _, body) = get(&app, "/skills/private/evil", Some(OWNER)).await;
    assert!(body.contains("<h1>Evil</h1>"));
    // The only script tag is our own file (signed out of a passkey session: mixtape.js).
    let scripts: Vec<&str> = body
        .match_indices("<script")
        .map(|(i, _)| &body[i..i + 40])
        .collect();
    assert_eq!(scripts.len(), 1, "{scripts:?}");
    assert!(
        scripts
            .iter()
            .all(|t| t.starts_with("<script src=\"/static/")),
        "{scripts:?}"
    );
    // Escaped text may mention them; no tag or attribute may carry them.
    for bad in ["onerror=alert(1)>", "href=\"javascript", "<img src=x"] {
        assert!(!body.contains(bad), "{bad} reached the page");
    }
    let (_, _, list) = get(&app, "/skills", Some(OWNER)).await;
    assert!(
        !list.contains("row-desc"),
        "collapsed skill rows must not show descriptions"
    );
    let summary_start = list.find("<summary>").unwrap();
    let summary_end = list[summary_start..].find("</summary>").unwrap() + summary_start;
    assert!(
        !list[summary_start..summary_end].contains("onerror=alert(1)"),
        "description belongs in the drawer, not the collapsed row"
    );
    // The drawer, drawn eagerly when its row is open, shows the description escaped.
    let (_, _, open) = get(&app, "/skills?open=private/evil", Some(OWNER)).await;
    assert!(
        open.contains("&#60;img src=x onerror=alert(1)&#62;"),
        "description must be escaped: {}",
        &open[open.find("drawer-desc").unwrap_or(0)..][..200]
    );
    let (_, _, drawer) = get(&app, "/skills/private/evil/drawer", Some(OWNER)).await;
    assert!(drawer.contains("&#60;img src=x onerror=alert(1)&#62;"));
    assert!(!drawer.contains("<img src=x"));
}

#[tokio::test]
async fn unknown_paths_are_404() {
    let (_tmp, app) = app();
    for path in [
        "/skills/private/nope",
        "/memory/nope",
        "/static/../Cargo.toml",
        "/static/fonts/x.woff2",
        "/wat",
    ] {
        assert_eq!(
            get(&app, path, Some(OWNER)).await.0,
            StatusCode::NOT_FOUND,
            "{path}"
        );
    }
}

#[tokio::test]
async fn wiki_links_and_search_work() {
    let (_tmp, app) = app();
    let (_, _, page) = get(&app, "/memory/fact", Some(OWNER)).await;
    assert!(page.contains(r#"<a href="/memory/fact""#));
    let (_, _, none) = get(&app, "/memory?q=zzz", Some(OWNER)).await;
    assert!(none.contains("No note matches."));
}

#[tokio::test]
async fn logo_and_favicon_are_served_with_their_types() {
    let (_tmp, app) = app();
    for path in ["/static/logo.png", "/static/favicon.png"] {
        let (status, headers, _) = get(&app, path, Some(OWNER)).await;
        assert_eq!(status, StatusCode::OK, "{path}");
        assert_eq!(headers["content-type"], "image/png", "{path}");
    }
    // The rail's mark and Home's emblem are SVG; a wrong type would show a broken image.
    for path in ["/static/mark.svg", "/static/emblem.svg"] {
        let (status, headers, body) = get(&app, path, Some(OWNER)).await;
        assert_eq!(status, StatusCode::OK, "{path}");
        assert_eq!(headers["content-type"], "image/svg+xml", "{path}");
        assert!(body.contains("<svg"), "{path}");
    }
}

/// Installing the hub as an app (a browser's "Install Mixtape", or an app launcher entry)
/// takes its name and icon from the web app manifest, so the page must link one, the CSP
/// must let the browser load it, and every icon it lists must be a PNG of the stated size.
#[tokio::test]
async fn hub_is_installable_with_its_own_icon() {
    let (_tmp, app) = app();
    let (_, headers, page) = get(&app, "/", Some(OWNER)).await;
    assert!(page.contains(r#"<link rel="manifest" href="/static/manifest.webmanifest">"#));
    let csp = headers["content-security-policy"].to_str().unwrap();
    assert!(csp.contains("manifest-src 'self'"), "{csp}");

    let (status, headers, body) = get(&app, "/static/manifest.webmanifest", Some(OWNER)).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(headers["content-type"], "application/manifest+json");
    let manifest: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(manifest["name"], "Mixtape");
    assert_eq!(manifest["start_url"], "/");
    let icons = manifest["icons"].as_array().unwrap();
    let sizes: Vec<&str> = icons.iter().map(|i| i["sizes"].as_str().unwrap()).collect();
    assert!(
        sizes.contains(&"192x192") && sizes.contains(&"512x512"),
        "{sizes:?}"
    );

    for icon in icons {
        let src = icon["src"].as_str().unwrap();
        let res = app
            .clone()
            .oneshot(
                Request::get(src)
                    .header("Tailscale-User-Login", OWNER)
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(res.status(), StatusCode::OK, "{src}");
        assert_eq!(res.headers()["content-type"], "image/png", "{src}");
        let png = to_bytes(res.into_body(), 4 << 20).await.unwrap();
        // PNG IHDR: width and height are big-endian u32s at bytes 16..24.
        let width = u32::from_be_bytes(png[16..20].try_into().unwrap());
        let height = u32::from_be_bytes(png[20..24].try_into().unwrap());
        assert_eq!(
            format!("{width}x{height}"),
            icon["sizes"].as_str().unwrap(),
            "{src}"
        );
    }
}

#[tokio::test]
async fn machines_lists_amp_and_muse_but_not_herdr() {
    let (tmp, app) = app();
    let home = tmp.path();
    write(&home.join(".config/amp/settings.json"), "{}\n");
    write(
        &home.join(".config/muse/settings.json"),
        r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"done.sh"}]}]},"schema_version":1}"#,
    );
    write(&home.join(".config/herdr/config.toml"), "[ui]\n");
    let (status, _, body) = get(&app, "/machines", Some(OWNER)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.contains("agent-name\">Amp<"), "Amp row missing");
    assert!(body.contains("agent-name\">Muse<"), "Muse row missing");
    assert!(body.contains("1 hook"), "Muse's hook not read");
    assert!(body.contains(
        "Not set up here: Claude, Codex, OpenCode, Pi, Antigravity, Grok, Cursor, Gemini, Copilot, Kiro."
    ));
    assert!(!body.contains("Herdr"), "Herdr runs agents; it is not one");
    let (_, _, hooks) = get(&app, "/hooks", Some(OWNER)).await;
    let hooks = hooks.replace("<wbr>", "");
    assert!(hooks.contains("done.sh") && hooks.contains(".config/muse/settings.json"));
}

#[tokio::test]
async fn machines_lists_grok_build_with_its_hooks_folder() {
    let (tmp, app) = app();
    let home = tmp.path();
    write(
        &home.join(".grok/hooks/notify.json"),
        r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"grok-done.sh"}]}]}}"#,
    );
    let (status, _, body) = get(&app, "/machines", Some(OWNER)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.contains("agent-name\">Grok<"), "Grok row missing");
    assert!(body.contains("1 hook"), "Grok's hooks folder not read");
    let (_, _, hooks) = get(&app, "/hooks", Some(OWNER)).await;
    let hooks = hooks.replace("<wbr>", "");
    assert!(hooks.contains("grok-done.sh") && hooks.contains(".grok/hooks"));
}

#[tokio::test]
async fn machines_lists_cursor_gemini_copilot_and_kiro_with_their_marks() {
    let (tmp, app) = app();
    let home = tmp.path();
    write(&home.join(".cursor/cli-config.json"), "{}\n");
    // Gemini CLI shares ~/.gemini with Antigravity; its own sign is ~/.gemini/tmp.
    fs::create_dir_all(home.join(".gemini/tmp")).unwrap();
    write(
        &home.join(".gemini/settings.json"),
        "{\n  // mine\n  \"hooks\": {\"AfterAgent\": [{\"hooks\": [{\"type\": \"command\", \"command\": \"gemini-done.sh\"}]}]}\n}\n",
    );
    write(
        &home.join(".copilot/hooks/mine.json"),
        r#"{"version":1,"hooks":{"agentStop":[{"type":"command","bash":"copilot-done.sh"}]}}"#,
    );
    write(&home.join(".kiro/settings/cli.json"), "{}\n");
    let (status, _, body) = get(&app, "/machines", Some(OWNER)).await;
    assert_eq!(status, StatusCode::OK);
    let at = body
        .find("/icons.svg#")
        .expect("marks come from the sprite");
    let start = body[..at].rfind('"').unwrap() + 1;
    let (_, _, sprite) = get(&app, &body[start..at + "/icons.svg".len()], Some(OWNER)).await;
    for (name, mark) in [
        ("Cursor", "M11.503.131"),
        ("Gemini", "M11.04 19.32"),
        ("Copilot", "M23.922 16.997"),
        ("Kiro", "M4.594 6.677"),
    ] {
        assert!(
            body.contains(&format!("agent-name\">{name}<")),
            "{name} row missing"
        );
        let id = name.to_ascii_lowercase();
        assert!(
            body.contains(&format!("icons.svg#agent-{id}\"")),
            "{name}'s mark missing"
        );
        assert!(
            sprite.contains(mark),
            "{name}'s drawing missing from the sprite"
        );
    }
    let (_, _, hooks) = get(&app, "/hooks", Some(OWNER)).await;
    let hooks = hooks.replace("<wbr>", "");
    assert!(hooks.contains("gemini-done.sh") && hooks.contains(".gemini/settings.json"));
    assert!(hooks.contains("copilot-done.sh") && hooks.contains(".copilot/hooks"));

    // Cursor has no home instruction file: Machines shows "No global file" (muted, never
    // a warning), and Global AGENTS.md's detail page says so instead of a broken sentence.
    assert!(
        body.contains("No global file"),
        "Cursor should show No global file on /machines"
    );
    let (status, _, detail) = get(&app, "/instructions/global/AGENTS.md", Some(OWNER)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        detail.contains("has no global instructions file (uses editor settings)"),
        "Cursor explanation missing on Global AGENTS.md:\n{detail}"
    );
    assert!(
        !detail.contains("no  yet"),
        "broken empty-path sentence for Cursor:\n{detail}"
    );
}

#[tokio::test]
async fn desktop_this_machine_renders_native_tab_for_desktop_v2_and_fallback_for_browsers() {
    let (_tmp, app) = app();
    let get_with_ua = |ua: &str| {
        let app = app.clone();
        let ua = ua.to_owned();
        async move {
            let req = Request::get("/_desktop/this-machine")
                .header("Tailscale-User-Login", OWNER)
                .header("User-Agent", ua)
                .body(Body::empty())
                .unwrap();
            let res = app.oneshot(req).await.unwrap();
            let status = res.status();
            let body = to_bytes(res.into_body(), 4 << 20).await.unwrap();
            (status, String::from_utf8_lossy(&body).into_owned())
        }
    };

    // Real MixtapeDesktop/2+: active "This machine" rail link, full native page + this-machine.js,
    // with graceful fallback hidden unless the bridge is absent.
    let (status, body) = get_with_ua(
        "Mozilla/5.0 AppleWebKit/605.1.15 (KHTML, like Gecko) Safari/605.1.15 MixtapeDesktop/2",
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        body.contains(
            r#"<a class="foot-link desktop-only active" href="/_desktop/this-machine" title="This machine's local sync and browser sign-ins" aria-label="This machine" aria-current="page">"#
        ),
        "expected active This machine rail link:\n{body}"
    );
    assert!(
        !body.contains(r#"href="/machines" title="Machines" aria-label="Machines" class="active""#),
        "Machines must not be active on /_desktop/this-machine:\n{body}"
    );
    assert!(
        body.contains("<header class=\"masthead\" id=\"tm-masthead\">"),
        "native masthead missing for desktop v2:\n{body}"
    );
    assert!(
        body.contains("/this-machine.js"),
        "this-machine.js script missing for desktop v2:\n{body}"
    );
    assert!(
        body.contains(r#"id="app-themes""#)
            && body.contains(r#"id="browser-signins""#)
            && body.contains(r#"id="work-board""#)
            && body.contains(r#"id="app-updates""#),
        "native sections missing for desktop v2:\n{body}"
    );
    assert!(
        body.contains(r#"id="rail-update" data-update-wrap hidden"#)
            && body.contains("data-update-trigger")
            && !body.contains("data-desktop-update-dot"),
        "hidden bottom-left update trigger missing (or legacy dot still present):\n{body}"
    );
    assert!(
        body.contains(r#"id="tm-fallback" aria-labelledby="this-machine-fallback" hidden"#),
        "fallback card must be hidden by default for desktop v2:\n{body}"
    );

    // Regular browser and legacy MixtapeDesktop/1 keep the plain-English fallback instructions
    // without loading the desktop bridge script.
    for ua in [
        "Mozilla/5.0 Chrome/130.0",
        "Mozilla/5.0 AppleWebKit/605.1.15 MixtapeDesktop/1",
    ] {
        let (status, body) = get_with_ua(ua).await;
        assert_eq!(status, StatusCode::OK);
        assert!(
            body.contains(r#"id="tm-fallback" aria-labelledby="this-machine-fallback">"#),
            "visible fallback card missing for {ua}:\n{body}"
        );
        assert!(
            !body.contains("/this-machine.js"),
            "this-machine.js must not load for {ua}:\n{body}"
        );
        assert!(
            body.contains("Local machine controls live in Mixtape Desktop"),
            "plain-English fallback copy missing for {ua}:\n{body}"
        );
        assert!(
            body.contains("mxtp cookies enable --source")
                && body.contains("mxtp board remote-actions enable"),
            "CLI disclosure missing for {ua}:\n{body}"
        );
    }
}

fn passkey_hub(origin: &str) -> (tempfile::TempDir, axum::Router, String, String) {
    use std::time::Duration;

    use mixtape_fs::Sources;
    use mixtape_web::{Access, AppState, Writer, router};

    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let k = home.join("Knowledge");
    crate::common::init_repo(&k, &[("AGENTS.md", "# Global rules\n")]);
    let state_dir = home.join("state");
    fs::create_dir_all(&state_dir).unwrap();
    let sources = Sources {
        home,
        knowledge: k,
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(origin, &state_dir, Duration::ZERO).unwrap();
    let (cookie, csrf) = writer.test_session();
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
    let app = router(state, Access::passkey_only());
    (tmp, app, cookie, csrf)
}

#[tokio::test]
async fn https_passkey_only_uses_host_cookie_emits_hsts_and_rejects_plain_cookie() {
    use axum::http::header;

    let origin = "https://hub.test";
    let (_tmp, app, cookie, csrf) = passkey_hub(origin);
    assert!(cookie.starts_with("__Host-mixtape="), "{cookie}");
    let id = cookie.strip_prefix("__Host-mixtape=").unwrap();

    let res = app
        .clone()
        .oneshot(
            Request::get("/")
                .header(header::COOKIE, &cookie)
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::OK);
    assert_eq!(
        res.headers()[header::STRICT_TRANSPORT_SECURITY],
        "max-age=31536000"
    );

    let res = app
        .clone()
        .oneshot(
            Request::get("/")
                .header(header::COOKIE, format!("mixtape={id}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(
        res.status(),
        StatusCode::SEE_OTHER,
        "https://hub.test must reject Cookie: mixtape=<id>"
    );

    let res = app
        .oneshot(
            Request::post("/auth/signout")
                .header(header::COOKIE, &cookie)
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!("csrf={csrf}")))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::SEE_OTHER);
    assert_eq!(
        res.headers()[header::SET_COOKIE],
        "__Host-mixtape=; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=0"
    );
}

#[tokio::test]
async fn local_http_passkey_only_uses_plain_cookie_omits_hsts_and_rejects_host_cookie() {
    use axum::http::header;

    let origin = "http://localhost:7443";
    let (_tmp, app, cookie, csrf) = passkey_hub(origin);
    assert!(cookie.starts_with("mixtape="), "{cookie}");
    let id = cookie.strip_prefix("mixtape=").unwrap();

    let res = app
        .clone()
        .oneshot(Request::get("/").body(Body::empty()).unwrap())
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::SEE_OTHER);
    assert_eq!(res.headers()[header::LOCATION], "/signin?next=/");
    assert!(
        res.headers()
            .get(header::STRICT_TRANSPORT_SECURITY)
            .is_none(),
        "http://localhost:7443 must omit Strict-Transport-Security"
    );

    let res = app
        .clone()
        .oneshot(
            Request::get("/")
                .header(header::COOKIE, &cookie)
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::OK);
    assert!(
        res.headers()
            .get(header::STRICT_TRANSPORT_SECURITY)
            .is_none()
    );

    let res = app
        .clone()
        .oneshot(
            Request::get("/")
                .header(header::COOKIE, format!("__Host-mixtape={id}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(
        res.status(),
        StatusCode::SEE_OTHER,
        "http://localhost:7443 must reject Cookie: __Host-mixtape=<id>"
    );

    let res = app
        .clone()
        .oneshot(
            Request::post("/settings")
                .header(header::COOKIE, &cookie)
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!("csrf={csrf}&push_after_save=1")))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::SEE_OTHER);
    assert_eq!(res.headers()[header::LOCATION], "/settings?flash=saved");

    let res = app
        .clone()
        .oneshot(
            Request::post("/auth/signout")
                .header(header::COOKIE, &cookie)
                .header(header::ORIGIN, origin)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!("csrf={csrf}")))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::SEE_OTHER);
    assert_eq!(
        res.headers()[header::SET_COOKIE],
        "mixtape=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0"
    );

    let res = app
        .oneshot(
            Request::get("/")
                .header(header::COOKIE, &cookie)
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::SEE_OTHER);
    assert_eq!(res.headers()[header::LOCATION], "/signin?next=/");
}

#[tokio::test]
async fn styled_404_renders_html_for_browser_page_requests_and_plain_text_for_api_or_non_html() {
    use axum::http::header;

    let (_tmp, app) = app();

    // Browser GET requests accepting text/html on fallback and missing item routes render
    // the calm Tactile Studio 404 page with a one-click Back to Home link and strict headers.
    for path in [
        "/does-not-exist",
        "/skills/private/nope",
        "/memory/nope",
        "/instructions/global/nope.md",
    ] {
        let r = send(
            &app,
            Request::get(path)
                .header("Tailscale-User-Login", OWNER)
                .header(
                    header::ACCEPT,
                    "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
                )
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(r.status, StatusCode::NOT_FOUND, "{path}");
        let ct = r.headers[header::CONTENT_TYPE].to_str().unwrap();
        assert!(ct.starts_with("text/html"), "{path}: {ct}");
        assert_eq!(r.headers[header::CACHE_CONTROL], "no-store", "{path}");
        assert_eq!(r.headers[header::X_FRAME_OPTIONS], "DENY", "{path}");
        let csp = r.headers[header::CONTENT_SECURITY_POLICY].to_str().unwrap();
        assert!(
            csp.contains("script-src 'self'") && !csp.contains("unsafe"),
            "{path}: {csp}"
        );
        let body = r.text();
        assert!(body.contains("<!doctype html>"), "{path}");
        assert!(body.contains("Not in the mixtape."), "{path}");
        assert!(
            body.contains("This page doesn&#39;t exist or was moved.")
                || body.contains("This page doesn't exist or was moved."),
            "{path}: {body}"
        );
        assert!(
            body.contains(r#"<a class="button-ink" href="/">Back to Home</a>"#),
            "{path}: {body}"
        );
        assert!(!body.contains(" style=\""), "inline style on {path}");
        assert!(!body.contains("data-ui-gen"), "404 must not live-refresh");
    }

    // HEAD with Accept: text/html keeps 404 + text/html headers and an empty body.
    let head = send(
        &app,
        Request::head("/does-not-exist")
            .header("Tailscale-User-Login", OWNER)
            .header(header::ACCEPT, "text/html")
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(head.status, StatusCode::NOT_FOUND);
    assert!(
        head.headers[header::CONTENT_TYPE]
            .to_str()
            .unwrap()
            .starts_with("text/html")
    );
    assert_eq!(head.body, b"");

    // Non-HTML callers (no Accept, JSON, wildcard, or q=0) keep exact plain-text 404.
    for accept in [
        None,
        Some("application/json"),
        Some("*/*"),
        Some("text/html;q=0"),
    ] {
        let mut req = Request::get("/does-not-exist").header("Tailscale-User-Login", OWNER);
        if let Some(a) = accept {
            req = req.header(header::ACCEPT, a);
        }
        let r = send(&app, req.body(Body::empty()).unwrap()).await;
        assert_eq!(r.status, StatusCode::NOT_FOUND, "accept={accept:?}");
        assert!(
            r.headers[header::CONTENT_TYPE]
                .to_str()
                .unwrap()
                .starts_with("text/plain"),
            "accept={accept:?}"
        );
        assert_eq!(r.text(), "Not in the mixtape.\n", "accept={accept:?}");
    }

    // POST never gets HTML even with Accept: text/html.
    let post = send(
        &app,
        Request::post("/does-not-exist")
            .header("Tailscale-User-Login", OWNER)
            .header(header::ACCEPT, "text/html")
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(post.status, StatusCode::NOT_FOUND);
    assert_eq!(post.text(), "Not in the mixtape.\n");

    // Excluded API / static / gateway / install / artifact / OAuth paths never render HTML 404.
    for path in [
        "/api/nope",
        "/static/nope.css",
        "/a/nope",
        "/oauth/nope",
        "/.well-known/nope",
    ] {
        let r = send(
            &app,
            Request::get(path)
                .header("Tailscale-User-Login", OWNER)
                .header(header::ACCEPT, "text/html")
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(r.status, StatusCode::NOT_FOUND, "{path}");
        let ct = r.headers[header::CONTENT_TYPE].to_str().unwrap();
        assert!(
            ct.starts_with("text/plain"),
            "{path} must stay text/plain even with Accept: text/html, got {ct}"
        );
        assert_eq!(r.text(), "Not in the mixtape.\n", "{path}");
    }
    for path in ["/gateway/nope", "/install/nope"] {
        let r = send(
            &app,
            Request::get(path)
                .header("Tailscale-User-Login", OWNER)
                .header(header::ACCEPT, "text/html")
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(r.status, StatusCode::NOT_FOUND, "{path}");
        let ct = r
            .headers
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .unwrap_or_default();
        assert!(
            !ct.contains("text/html"),
            "{path} must never return HTML 404, got {ct}"
        );
        assert!(!r.text().contains("<!doctype html>"), "{path}");
    }
}

#[tokio::test]
async fn passkey_only_404_preserves_zero_leak_when_signed_out_and_renders_chrome_when_signed_in() {
    use axum::http::header;

    const CANARY_HUB: &str = "secret-hub-404-canary";
    const CANARY_SKILL: &str = "secret-skill-404-canary";

    let (tmp, app, cookie) = {
        use mixtape_fs::Sources;
        use mixtape_web::{Access, AppState, Writer, router};
        use std::time::Duration;

        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().to_path_buf();
        let k = home.join("Knowledge");
        crate::common::init_repo(
            &k,
            &[
                ("AGENTS.md", "# Global rules\n"),
                (
                    &format!("skills/{CANARY_SKILL}/SKILL.md"),
                    "---\nname: secret-skill-404-canary\ndescription: top secret\n---\nBody\n",
                ),
            ],
        );
        let state_dir = home.join("state");
        fs::create_dir_all(&state_dir).unwrap();
        let sources = Sources {
            home,
            knowledge: k,
            public_skills: None,
            projects: Vec::new(),
        };
        let writer = Writer::open("https://hub.test", &state_dir, Duration::ZERO).unwrap();
        let (cookie, _) = writer.test_session();
        let state = AppState::new(sources, CANARY_HUB, Vec::new(), Some(writer));
        (tmp, router(state, Access::passkey_only()), cookie)
    };
    let _tmp = tmp;

    // Unauthenticated browser request to an unknown page redirects to /signin?next=...
    let redir = send(
        &app,
        Request::get("/does-not-exist?tab=1")
            .header(header::ACCEPT, "text/html")
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(redir.status, StatusCode::SEE_OTHER);
    assert_eq!(
        redir.headers[header::LOCATION],
        "/signin?next=/does-not-exist%3Ftab%3D1"
    );
    let redir_body = redir.text();
    assert!(!redir_body.contains(CANARY_HUB) && !redir_body.contains(CANARY_SKILL));

    // Unauthenticated browser request to a passkey-only-exempt missing route (/auth/nope)
    // renders the minimal fail-closed HTML 404 with ZERO hub/nav/catalog metadata leaks.
    let unauth = send(
        &app,
        Request::get("/auth/nope")
            .header(header::ACCEPT, "text/html")
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(unauth.status, StatusCode::NOT_FOUND);
    assert!(
        unauth.headers[header::CONTENT_TYPE]
            .to_str()
            .unwrap()
            .starts_with("text/html")
    );
    let unauth_body = unauth.text();
    assert!(unauth_body.contains("Not in the mixtape."), "{unauth_body}");
    assert!(unauth_body.contains(r#"<a class="button-ink" href="/">Back to Home</a>"#));
    for forbidden in [CANARY_HUB, CANARY_SKILL, r#"href="/skills""#] {
        assert!(!unauth_body.contains(forbidden), "leaked {forbidden}");
    }
    assert!(!unauth_body.to_ascii_lowercase().contains("tailscale"));

    // Authenticated browser request renders the styled 404 page with full navigation chrome
    // and keeps plain-text 404 when Accept does not request HTML.
    let auth_html = send(
        &app,
        Request::get("/does-not-exist")
            .header(header::COOKIE, &cookie)
            .header(header::ACCEPT, "text/html")
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(auth_html.status, StatusCode::NOT_FOUND);
    let auth_body = auth_html.text();
    assert!(auth_body.contains("Not in the mixtape."));
    assert!(auth_body.contains(r#"<a class="button-ink" href="/">Back to Home</a>"#));
    assert!(auth_body.contains(r#"href="/skills""#));
    assert!(auth_body.contains(CANARY_HUB));
    assert!(!auth_body.contains("data-ui-gen"));

    let auth_plain = send(
        &app,
        Request::get("/does-not-exist")
            .header(header::COOKIE, &cookie)
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(auth_plain.status, StatusCode::NOT_FOUND);
    assert_eq!(auth_plain.text(), "Not in the mixtape.\n");
}
