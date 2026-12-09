//! What the hub sends over the wire: versioned built-in files cached for good, the plain
//! addresses revalidated, and pages compressed only for the hub's own pages (decision
//! "Immutable static assets, BREACH-gated compression, SVG sprites, lazy drawers, and POST
//! fragment settles").

use std::fs;
use std::path::Path;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_fs::Sources;
use mixtape_web::AppState;
use tower::ServiceExt;

use crate::serve;

const OWNER: &str = "owner@github";

fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
}

fn app() -> (tempfile::TempDir, axum::Router) {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let k = home.join("Knowledge");
    write(&k.join("AGENTS.md"), "# Global rules\n");
    // Claude Code and Codex set up here, so rows carry their marks.
    write(&home.join(".claude/settings.json"), "{}\n");
    write(&home.join(".codex/config.toml"), "\n");
    for i in 0..40 {
        write(
            &k.join(format!("skills/skill-{i}/SKILL.md")),
            &format!(
                "---\ndescription: Skill number {i}, which does a useful thing\n---\n# Skill {i}\n"
            ),
        );
    }
    let sources = Sources {
        home,
        knowledge: k,
        public_skills: None,
        projects: Vec::new(),
    };
    let app = serve::hub(AppState::new(sources, "test-hub", Vec::new(), None), OWNER);
    (tmp, app)
}

async fn get(
    app: &axum::Router,
    path: &str,
    headers: &[(&str, &str)],
) -> (StatusCode, HeaderMap, Vec<u8>) {
    let mut req = Request::get(path).header("Tailscale-User-Login", OWNER);
    for (k, v) in headers {
        req = req.header(*k, *v);
    }
    let res = app
        .clone()
        .oneshot(req.body(Body::empty()).unwrap())
        .await
        .unwrap();
    let status = res.status();
    let headers = res.headers().clone();
    let body = to_bytes(res.into_body(), 16 << 20).await.unwrap();
    (status, headers, body.to_vec())
}

fn header_of(h: &HeaderMap, name: header::HeaderName) -> &str {
    h.get(name).map_or("", |v| v.to_str().unwrap())
}

/// The versioned addresses a page links to.
fn versioned(page: &str) -> Vec<String> {
    page.match_indices("\"/static/")
        .map(|(at, _)| {
            let rest = &page[at + 1..];
            let url = &rest[..rest.find('"').unwrap()];
            url.split('#').next().unwrap().to_owned()
        })
        .filter(|u| u.split('/').nth(2).is_some_and(|v| v.len() == 8))
        .collect()
}

#[tokio::test]
async fn pages_link_versioned_files_cached_for_good() {
    let (_tmp, app) = app();
    let (status, _, page) = get(&app, "/skills", &[]).await;
    assert_eq!(status, StatusCode::OK);
    let page = String::from_utf8(page).unwrap();
    // A skill's page shows a switch per agent, each with its mark.
    let (status, _, detail) = get(&app, "/skills/private/skill-0", &[]).await;
    assert_eq!(status, StatusCode::OK);
    let detail = String::from_utf8(detail).unwrap();
    let mut urls = versioned(&page);
    urls.extend(versioned(&detail));
    for name in [
        "mixtape.css",
        "optimistic.css",
        "mixtape.js",
        "mark.svg",
        "icons.svg",
    ] {
        assert!(
            urls.iter().any(|u| u.ends_with(&format!("/{name}"))),
            "{name} in {urls:?}"
        );
    }
    // Marks are drawn from the sprite, each drawing once in it rather than once per row.
    assert!(
        detail.contains("icons.svg#agent-claude\""),
        "marks from the sprite"
    );
    assert!(
        !detail.contains("m50.228 170.321"),
        "no inline copy of Claude's mark"
    );
    // No inline script or style anywhere on the page.
    assert!(!page.contains("<script>") && !page.contains("<style") && !page.contains(" style=\""));
    urls.sort();
    urls.dedup();
    for url in &urls {
        let (status, h, body) = get(&app, url, &[("accept-encoding", "br, gzip")]).await;
        assert_eq!(status, StatusCode::OK, "{url}");
        assert_eq!(
            header_of(&h, header::CACHE_CONTROL),
            "public, max-age=31536000, immutable",
            "{url}"
        );
        let ext = std::path::Path::new(url)
            .extension()
            .and_then(|e| e.to_str());
        let text = matches!(ext, Some("css" | "js" | "svg"));
        if text && body.len() > 1024 {
            // The icon sprite is drawn at start and only gzipped; the rest is Brotli from
            // build time.
            let want = if url.ends_with("/icons.svg") {
                "gzip"
            } else {
                "br"
            };
            assert_eq!(header_of(&h, header::CONTENT_ENCODING), want, "{url}");
            assert_eq!(header_of(&h, header::VARY), "Accept-Encoding", "{url}");
        }
    }
    // mixtape.css loads its fonts relative to itself: they are there, for good, too.
    let css = urls.iter().find(|u| u.ends_with("/mixtape.css")).unwrap();
    let font = css.replace("mixtape.css", "fonts/inter.woff2");
    let (status, h, _) = get(&app, &font, &[]).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(
        header_of(&h, header::CACHE_CONTROL),
        "public, max-age=31536000, immutable"
    );
}

#[tokio::test]
async fn plain_addresses_and_the_service_worker_revalidate() {
    let (_tmp, app) = app();
    for path in [
        "/static/mixtape.css",
        "/static/manifest.webmanifest",
        "/sw.js",
    ] {
        let (status, h, body) = get(&app, path, &[]).await;
        assert_eq!(status, StatusCode::OK, "{path}");
        assert_ne!(body, b"", "{path}");
        assert_eq!(header_of(&h, header::CACHE_CONTROL), "no-cache", "{path}");
        let tag = header_of(&h, header::ETAG).to_owned();
        assert!(tag.len() == 10 && tag.starts_with('"'), "{path}: {tag}");
        let (status, h, body) = get(&app, path, &[("if-none-match", &tag)]).await;
        assert_eq!(status, StatusCode::NOT_MODIFIED, "{path}");
        assert_eq!(body, b"", "{path}");
        assert_eq!(header_of(&h, header::ETAG), tag);
        let (status, ..) = get(&app, path, &[("if-none-match", "\"00000000\"")]).await;
        assert_eq!(status, StatusCode::OK, "{path}");
    }
    // An older version's address gets today's file, revalidated rather than kept.
    let (status, h, _) = get(&app, "/static/00000000/mixtape.js", &[]).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(header_of(&h, header::CACHE_CONTROL), "no-cache");
    let (status, ..) = get(&app, "/static/00000000/nothing.js", &[]).await;
    assert_eq!(status, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn pages_are_compressed_only_for_the_hubs_own_pages() {
    let (_tmp, app) = app();
    let enc = [("accept-encoding", "br, gzip")];
    let (_, h, body) = get(
        &app,
        "/skills",
        &[enc[0], ("sec-fetch-site", "same-origin")],
    )
    .await;
    // Dynamic answers are gzip even when the browser offers Brotli; only built-in files
    // (compressed once at start) come as Brotli.
    assert_eq!(header_of(&h, header::CONTENT_ENCODING), "gzip");
    assert_eq!(header_of(&h, header::CACHE_CONTROL), "no-store");
    let mut plain = String::new();
    std::io::Read::read_to_string(
        &mut flate2::read::GzDecoder::new(body.as_slice()),
        &mut plain,
    )
    .unwrap();
    assert!(plain.contains("skill-39"));
    let (_, h, _) = get(
        &app,
        "/skills",
        &[("accept-encoding", "gzip"), ("sec-fetch-site", "none")],
    )
    .await;
    assert_eq!(header_of(&h, header::CONTENT_ENCODING), "gzip");
    for site in ["cross-site", "same-site"] {
        let (status, h, body) = get(&app, "/skills", &[enc[0], ("sec-fetch-site", site)]).await;
        assert_eq!(status, StatusCode::OK);
        assert!(h.get(header::CONTENT_ENCODING).is_none(), "{site}");
        assert!(
            String::from_utf8(body).unwrap().contains("skill-39"),
            "{site}"
        );
    }
    // A browser that sends no Sec-Fetch-Site but the session cookie gets plain answers.
    let (_, h, _) = get(&app, "/skills", &[enc[0], ("cookie", "__Host-mixtape=x")]).await;
    assert!(h.get(header::CONTENT_ENCODING).is_none());
}
