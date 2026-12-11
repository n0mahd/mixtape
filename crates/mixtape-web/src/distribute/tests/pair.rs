use axum::body::Body;
use axum::http::{Request, StatusCode, header};

use super::{
    LOGIN, ORIGIN, SendHub, admin_req, call, fresh_code, mint_cli_token, pair_request,
    pairing_file, pairing_hub, post_form, sha256_hex,
};

#[tokio::test]
async fn pairing_codes_are_short_grouped_and_stored_only_as_a_hash() {
    let (_tmp, state, app) = pairing_hub();
    let code = fresh_code(&state);
    assert_eq!(code.len(), 11, "{code}");
    assert_eq!(&code[4..5], "-", "{code}");
    let plain = code.replace('-', "");
    let file = std::fs::read_to_string(state.join(mixtape_signer::setup::PAIRING_CODES)).unwrap();
    assert!(!file.contains(&plain) && !file.contains(&code), "{file}");
    assert!(file.contains(&sha256_hex(&plain)), "{file}");
    let (status, body) = call(&app, pair_request(&code)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
}

/// The owner reads the code off a screen: case, grouping and look-alikes don't matter.
#[tokio::test]
async fn a_pairing_code_typed_loosely_still_pairs() {
    let (_tmp, state, app) = pairing_hub();
    let _ = fresh_code(&state);
    // A code with every look-alike in it, as if the hub had shown K7QF-0X1R2D.
    let mut file = pairing_file(&state);
    file["links"][0]["hash"] = sha256_hex("K7QF0X1R2D").into();
    std::fs::write(
        state.join(mixtape_signer::setup::PAIRING_CODES),
        file.to_string(),
    )
    .unwrap();
    let (status, body) = call(&app, pair_request(" k7qf oxlr-2d ")).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let code = fresh_code(&state);
    let (status, body) = call(&app, pair_request(&code.to_lowercase().replace('1', "i"))).await;
    assert_eq!(status, StatusCode::OK, "{body}");
}

#[tokio::test]
async fn wrong_pairing_codes_are_counted_and_then_refused_for_a_minute() {
    let (_tmp, state, app) = pairing_hub();
    let code = fresh_code(&state);
    for wrong in [
        "0000-000000",
        "not a code",
        "ZZZZ-ZZZZZZ",
        "",
        "1234-567890",
    ] {
        let (status, _) = call(&app, pair_request(wrong)).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{wrong:?}");
    }
    assert_eq!(
        pairing_file(&state)["failures"].as_array().unwrap().len(),
        5
    );
    let (status, body) = call(&app, pair_request(&code)).await;
    assert_eq!(
        status,
        StatusCode::TOO_MANY_REQUESTS,
        "the right code, sixth in a minute"
    );
    assert_eq!(
        body.trim(),
        "Too many wrong codes. Wait a minute and try again."
    );
    // A minute later the code still works.
    let mut file = pairing_file(&state);
    file["failures"] = serde_json::json!([0, 0, 0, 0, 0]);
    std::fs::write(
        state.join(mixtape_signer::setup::PAIRING_CODES),
        file.to_string(),
    )
    .unwrap();
    let (status, body) = call(&app, pair_request(&code)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
}

#[tokio::test]
async fn twenty_wrong_codes_void_every_pairing_code() {
    let (_tmp, state, app) = pairing_hub();
    let codes = [fresh_code(&state), fresh_code(&state)];
    for _ in 0..20 {
        let (status, _) = call(&app, pair_request("0000-000000")).await;
        assert_ne!(status, StatusCode::OK);
    }
    let mut file = pairing_file(&state);
    assert_eq!(file["links"].as_array().unwrap().len(), 0, "{file}");
    file["failures"] = serde_json::json!([]);
    std::fs::write(
        state.join(mixtape_signer::setup::PAIRING_CODES),
        file.to_string(),
    )
    .unwrap();
    for code in &codes {
        let (status, _) = call(&app, pair_request(code)).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "voided");
    }
    // A new code starts a fresh count.
    let (status, body) = call(&app, pair_request(&fresh_code(&state))).await;
    assert_eq!(status, StatusCode::OK, "{body}");
}

#[tokio::test]
async fn the_machine_list_refreshes_without_the_pairing_forms() {
    let hub = SendHub::new();
    hub.writer().machines.add("workstation").unwrap();
    let (status, page) = call(&hub.app, hub.get("/machines")).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains(r#"<div id="machine-list" class="machine-list" data-poll="/machines/list">"#)
    );
    assert_eq!(
        page.matches(">Add a machine</button>").count(),
        1,
        "one Add a machine button on the page"
    );
    assert!(!page.contains("action=\"/machines/add\""));

    let (status, list) = call(&hub.app, hub.get("/machines/list")).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        list.trim_start().starts_with("<div id=\"machine-list\""),
        "{list}"
    );
    assert!(list.contains("class=\"ledger"), "{list}");
    assert!(list.contains("<h2>hub</h2>"), "{list}");
    // The unpaired machine's card has Pair and Remove (with confirm).
    assert!(list.contains("<h2>workstation</h2>"), "{list}");
    assert!(list.contains(r#"aria-label="Pair workstation""#), "{list}");
    assert!(list.contains("action=\"/machines/forget\""), "{list}");
    assert!(list.contains("name=\"confirm\" value=\"1\""), "{list}");
    // The top section (Add a machine, Other ways) is never replaced on poll.
    for absent in [
        "Add a machine",
        "action=\"/machines/pair/ssh\"",
        "name=\"target\" placeholder",
        "action=\"/machines/add\"",
        "<html",
        "<nav",
    ] {
        assert!(!list.contains(absent), "{absent} in {list}");
    }
    // The same ledgers as the page, from the one partial (the CSRF token is masked
    // afresh in each answer, so it is left out of the comparison).
    let unmasked = |html: &str| {
        let mut out = String::new();
        let mut rest = html;
        while let Some(at) = rest.find("name=\"csrf\" value=\"") {
            let at = at + "name=\"csrf\" value=\"".len();
            out.push_str(&rest[..at]);
            rest = &rest[at..];
            rest = &rest[rest.find('"').unwrap()..];
        }
        out.push_str(rest);
        out
    };
    let start = page.find("<div id=\"machine-list\"").unwrap();
    assert!(unmasked(&page[start..]).starts_with(&unmasked(list.trim())));
}

#[tokio::test]
async fn the_install_script_makes_the_first_run_before_the_timer() {
    let hub = SendHub::new();
    let (status, script) = call(&hub.app, hub.get("/install")).await;
    assert_eq!(status, StatusCode::OK);
    let run = script
        .find("mxtp\" run --summary")
        .expect("first run in the foreground");
    let enable = script
        .find("systemctl --user enable --now mxtp.timer\n")
        .expect("timer enabled");
    assert!(run < enable, "{script}");
}

/// With empty `dist/`, `/machines`, `POST /machines/pair`, and `POST /api/admin/pair-code`
/// still issue pairing codes (for Mixtape Desktop, iPhone QR, and `mxtp pair`), while
/// scoping the missing-builds note to the `curl <hub>/install | sh` path and `/install`.
#[tokio::test]
async fn with_no_builds_pairing_codes_still_issue_while_install_script_refuses() {
    let hub = SendHub::new();
    let cli_token = mint_cli_token(&hub, "laptop");
    hub.writer().machines.add("workstation").unwrap();
    let (_, page) = call(&hub.app, hub.get("/machines")).await;
    assert!(page.contains("action=\"/machines/pair\""), "with a build");

    std::fs::remove_dir_all(hub.home.join("state/dist")).unwrap();
    let (status, page) = call(&hub.app, hub.get("/machines")).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains("action=\"/machines/pair\""),
        "Add a machine must stay enabled when dist/ is empty: {page}"
    );
    for absent in ["Other ways", "/install | sh"] {
        assert!(!page.contains(absent), "{absent}");
    }

    let body = format!("csrf={}", hub.csrf);
    let (status, page) = call(&hub.app, post_form(&hub, "/machines/pair", body)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains("data-pair-code"),
        "pairing code should be shown even with empty dist/: {page}"
    );
    assert!(page.contains("Mixtape Desktop"), "{page}");
    assert!(page.contains("mxtp pair "), "{page}");
    assert!(
        page.contains("install-hub/#providing-mxtp-builds-to-hand-out"),
        "missing builds note should appear inside the terminal drawer: {page}"
    );
    assert!(
        !page.contains("curl -fsSL"),
        "curl | sh one-liner must not be offered when dist/ is empty"
    );
    assert!(
        !page.contains("Other ways"),
        "SSH curl | sh drawer stays hidden when dist/ is empty"
    );

    let req = admin_req(Request::post("/api/admin/pair-code"), &cli_token)
        .body(Body::empty())
        .unwrap();
    let (status, body) = call(&hub.app, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let issued: mixtape_core::distribution::PairCodeResponse = serde_json::from_str(&body).unwrap();
    assert_ne!(issued.code, "");
    assert!(
        issued.command.starts_with("mxtp pair "),
        "expected mxtp pair fallback command, got: {}",
        issued.command
    );

    let (status, script) = call(&hub.app, hub.get("/install")).await;
    assert_eq!(
        status,
        StatusCode::OK,
        "a script that says why, for curl -f"
    );
    assert!(
        script.contains("No mxtp builds on this hub yet"),
        "{script}"
    );
    assert!(script.contains("exit 1"), "{script}");
}

/// The hub runs no SSH (decision "Remove SSH from the hub"): the old install route is
/// gone, and Add a machine offers the command to run over SSH by hand and `mxtp
/// machines add` from the owner's own computer.
#[tokio::test]
async fn the_hub_offers_ssh_commands_but_runs_none() {
    let hub = SendHub::new();
    let body = format!("csrf={}&target=laptop", hub.csrf);
    let (status, _) = call(&hub.app, post_form(&hub, "/machines/pair/ssh", body)).await;
    assert_eq!(
        status,
        StatusCode::NOT_FOUND,
        "no install over SSH from the hub"
    );

    let (_, page) = call(&hub.app, hub.get("/machines")).await;
    assert!(!page.contains("Other ways"));
    let (status, page) = call(
        &hub.app,
        post_form(&hub, "/machines/pair", format!("csrf={}", hub.csrf)),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains(r#"<details class="row other-ways">"#),
        "Other ways starts closed after pressing Add a machine"
    );
    assert!(
        page.contains(&format!(
            "ssh you@machine 'curl -fsSL {ORIGIN}/install | sh -s -- "
        )),
        "{page}"
    );
    assert!(
        page.contains(r#"data-copy="mxtp machines add you@machine""#),
        "{page}"
    );
    for absent in [
        "/machines/pair/ssh",
        "name=\"target\"",
        "over SSH from the hub",
    ] {
        assert!(!page.contains(absent), "{absent} in {page}");
    }
}

#[tokio::test]
async fn machines_ui_pairs_and_forgets_machines() {
    let hub = SendHub::new();

    // Signed-out visitors see a prompt to sign in rather than a bare page.
    let unsigned = Request::get("/machines")
        .header("tailscale-user-login", LOGIN)
        .body(Body::empty())
        .unwrap();
    let (status, page) = call(&hub.app, unsigned).await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains("href=\"/signin?next=/machines\""), "{page}");

    // Track a machine (as the CLI does), then pair-tailor and forget it via the UI.
    hub.writer().machines.add("workstation").unwrap();
    let (_, page) = call(&hub.app, hub.get("/machines")).await;
    assert!(page.contains("workstation"), "{page}");

    let (status, page) = call(
        &hub.app,
        post_form(&hub, "/machines/pair", format!("csrf={}", hub.csrf)),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains(&format!("curl -fsSL {ORIGIN}/install | sh -s -- ")),
        "{page}"
    );

    // Forgetting without confirm=1 opens the confirmation instead of removing the machine.
    let (status, page) = call(
        &hub.app,
        post_form(
            &hub,
            "/machines/forget",
            format!("csrf={}&name=workstation", hub.csrf),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains(r#"<details class="confirm-remove" data-key="forget/workstation" open>"#),
        "confirmation opens when unconfirmed: {page}"
    );
    let (_, still_there) = call(&hub.app, hub.get("/machines")).await;
    assert!(
        still_there.contains("<h2>workstation</h2>"),
        "{still_there}"
    );

    // Confirming forgets the machine.
    let (status, _) = call(
        &hub.app,
        post_form(
            &hub,
            "/machines/forget",
            format!("csrf={}&name=workstation&confirm=1", hub.csrf),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (_, page) = call(&hub.app, hub.get("/machines")).await;
    assert!(!page.contains("workstation"), "{page}");
}

#[tokio::test]
async fn machines_page_empty_state_has_one_add_button_and_singular_heading() {
    let hub = SendHub::new();
    let (status, page) = call(&hub.app, hub.get("/machines")).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains("1 machine · 1 reporting"),
        "singular heading when only the hub exists: {page}"
    );
    assert!(!page.contains("1 machines"), "{page}");
    assert_eq!(
        page.matches("action=\"/machines/pair\"").count(),
        1,
        "one Add a machine button"
    );
    assert!(page.contains(">Add a machine</button>"), "{page}");
    assert!(
        page.contains("Connect another Mac, Linux computer, or iPhone to your Hub."),
        "{page}"
    );
    for absent in [
        "action=\"/machines/add\"",
        "Track a machine",
        "Other ways",
        "action=\"/machines/pair/ssh\"",
        "Pair a machine",
    ] {
        assert!(
            !page.contains(absent),
            "{absent} should not be on empty page"
        );
    }

    // Pressing Add a machine opens app-first Mixtape Desktop instructions with structured
    // hub URL, pairing code, deep link, QR code, and collapsed Terminal + Other ways.
    let (status, page) = call(
        &hub.app,
        post_form(&hub, "/machines/pair", format!("csrf={}", hub.csrf)),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains("Mixtape Desktop"), "{page}");
    assert!(page.contains("https://mxtp.dev/download/"), "{page}");
    assert!(
        page.contains(&format!("data-pair-hub>{ORIGIN}</code>")),
        "{page}"
    );
    assert!(page.contains("data-pair-code>"), "{page}");
    assert!(page.contains("href=\"mixtape://pair?hub="), "{page}");
    assert!(
        page.contains(r#"<details class="row pair-terminal">"#),
        "Terminal section starts collapsed: {page}"
    );
    assert!(
        page.contains(&format!("curl -fsSL {ORIGIN}/install | sh -s -- ")),
        "{page}"
    );
    assert!(
        page.contains(&format!(
            "data-copy=\"curl -fsSL {ORIGIN}/install | sh -s -- "
        )),
        "Copy button reuses data-copy: {page}"
    );
    assert!(
        page.contains(r#"<details class="row other-ways">"#),
        "{page}"
    );
    assert!(page.contains("mxtp machines add you@machine"), "{page}");

    // Adding another machine pluralises the running head.
    hub.writer().machines.add("laptop").unwrap();
    let (_, page) = call(&hub.app, hub.get("/machines")).await;
    assert!(page.contains("2 machines · 1 reporting"), "{page}");
}

#[tokio::test]
async fn machines_page_shows_t3_discovery_tip_only_until_overlay_enabled() {
    let hub = SendHub::new();
    let client = hub.writer().clients.pair("studio", "dev", None).unwrap();
    let t3_report = |overlay_enabled: bool| mixtape_core::distribution::Report {
        release: Some(1),
        at: crate::clients::now(),
        harnesses: vec![mixtape_core::distribution::HarnessReport {
            kind: mixtape_core::kernel::HarnessKind::T3,
            present: true,
            skills_from_mixtape: 0,
            skills_outside: 0,
            broken: 0,
            instructions: "none".to_owned(),
            instructions_outside: Vec::new(),
            hooks_managed: 0,
            hooks_outside: Vec::new(),
            agents_from_mixtape: 0,
            subagents_outside: Vec::new(),
            mcp_from_mixtape: 0,
            mcp_servers: Vec::new(),
            mcp_by_hand: Vec::new(),
            mcp_outside: Vec::new(),
        }],
        t3_overlay_enabled: overlay_enabled,
        ..Default::default()
    };

    // Without T3 report: no discovery tip.
    let (_, page) = call(&hub.app, hub.get("/machines")).await;
    assert!(
        !page.contains("mixtape.t3DiscoveryTipDismissed"),
        "no tip before T3 report: {page}"
    );

    // T3 detected without overlay enabled: shows dismissible tip + CLI disclosure.
    hub.writer()
        .clients
        .record(
            &client.id,
            Some(t3_report(false)),
            &crate::clients::Build::default(),
        )
        .unwrap();
    let (_, page) = call(&hub.app, hub.get("/machines")).await;
    assert!(page.contains("mixtape.t3DiscoveryTipDismissed"), "{page}");
    assert!(page.contains("T3 Code detected on studio"), "{page}");
    assert!(page.contains("mxtp t3-overlay enable"), "{page}");
    assert!(page.contains("/home-tip.js"), "{page}");

    // Signed-out visitor never sees the tip.
    let req = Request::get("/machines")
        .header("tailscale-user-login", LOGIN)
        .body(Body::empty())
        .unwrap();
    let (_, anon) = call(&hub.app, req).await;
    assert!(!anon.contains("mixtape.t3DiscoveryTipDismissed"), "{anon}");

    // Once studio enables the overlay, the tip disappears.
    hub.writer()
        .clients
        .record(
            &client.id,
            Some(t3_report(true)),
            &crate::clients::Build::default(),
        )
        .unwrap();
    let (_, page) = call(&hub.app, hub.get("/machines")).await;
    assert!(
        !page.contains("mixtape.t3DiscoveryTipDismissed"),
        "tip clears once overlay is enabled: {page}"
    );
}

#[tokio::test]
async fn agent_rows_have_no_warn_class_before_first_update() {
    let hub = SendHub::new();
    // Give the hub's own home an existing agent with outside skills and its own CLAUDE.md.
    std::fs::create_dir_all(hub.home.join(".claude/skills/local-one")).unwrap();
    std::fs::write(
        hub.home.join(".claude/skills/local-one/SKILL.md"),
        "---\ndescription: local\n---\n# local\n",
    )
    .unwrap();
    std::fs::write(hub.home.join(".claude/CLAUDE.md"), "# My own rules\n").unwrap();

    // Pair a remote machine and report before any update has been applied (release: null).
    let writer = hub.state.writer.as_ref().unwrap();
    let crate::clients::Paired {
        id: remote_id,
        token: remote_token,
        ..
    } = writer.clients.pair("laptop", "me", None).unwrap();
    let before_report = serde_json::json!({
        "release": null,
        "at": 100,
        "harnesses": [{
            "kind": "claude-code",
            "present": true,
            "skills_from_mixtape": 0,
            "skills_outside": 15,
            "broken": 0,
            "instructions": "separate",
            "hooks_managed": 0
        }],
        "problems": []
    });
    let post_report = |token: &str, body: serde_json::Value| {
        Request::post("/api/report")
            .header("tailscale-user-login", LOGIN)
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(body.to_string()))
            .unwrap()
    };
    assert_eq!(
        call(&hub.app, post_report(&remote_token, before_report))
            .await
            .0,
        StatusCode::NO_CONTENT
    );

    let (_, list) = call(&hub.app, hub.get("/machines/list")).await;
    assert!(list.contains("15 outside"), "{list}");
    assert!(list.contains("Own instructions file"), "{list}");
    assert!(
        !list.contains(r#"class="warn""#) && !list.contains(r#"class="cell warn""#),
        "no warn styling on agent rows before a first update: {list}"
    );

    // Once the remote machine applies update 1, real differences show warn styling.
    // Skills outside Mixtape are a count, never a fault (decision 0089); a broken link is.
    let after_report = serde_json::json!({
        "release": 1,
        "at": 200,
        "harnesses": [{
            "kind": "claude-code",
            "present": true,
            "skills_from_mixtape": 2,
            "skills_outside": 15,
            "broken": 2,
            "instructions": "separate",
            "hooks_managed": 0
        }],
        "problems": []
    });
    assert_eq!(
        call(&hub.app, post_report(&remote_token, after_report))
            .await
            .0,
        StatusCode::NO_CONTENT
    );
    let (_, list) = call(&hub.app, hub.get("/machines/list")).await;
    let ink = |n: &str| list.contains(n) && !list.contains(&format!(r#""warn">{n}<"#));
    assert!(ink("15 outside"), "{list}");
    assert!(
        list.contains(r#"<span class="warn">2 broken</span>"#),
        "{list}"
    );
    assert!(
        list.contains(r#"<span class="cell warn">Own instructions file</span>"#),
        "{list}"
    );

    // And once the hub machine itself has a client that applied an update, its rows warn too.
    let crate::clients::Paired {
        token: hub_token, ..
    } = writer.clients.pair("hub", "me", None).unwrap();
    let hub_report = serde_json::json!({
        "release": 1,
        "at": 200,
        "harnesses": [],
        "problems": []
    });
    assert_eq!(
        call(&hub.app, post_report(&hub_token, hub_report)).await.0,
        StatusCode::NO_CONTENT
    );
    let (_, list) = call(&hub.app, hub.get("/machines/list")).await;
    let ink = |n: &str| list.contains(n) && !list.contains(&format!(r#""warn">{n}<"#));
    assert!(ink("1 outside"), "in ink on the hub too: {list}");
    let _ = remote_id;
}
