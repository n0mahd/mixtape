//! The hub's stylesheet, script, fonts and images, built into mixtaped from
//! `crates/mixtape-web/static/` so Local Mixtape looks exactly like the hub: one copy, two
//! builds. The stylesheet and script are the minified forms `build.rs` makes; only the
//! files Local Mixtape's pages load are built in.

use axum::extract::Path;
use axum::http::header;
use axum::response::{IntoResponse, Response};

macro_rules! hub {
    ($file:literal) => {
        include_bytes!(concat!("../../../mixtape-web/static/", $file))
    };
}

/// A file `build.rs` minified from the hub's.
macro_rules! small {
    ($file:literal) => {
        include_bytes!(concat!(env!("OUT_DIR"), "/", $file))
    };
}

const FILES: &[(&str, &str, &[u8])] = &[
    (
        "mixtape.css",
        "text/css; charset=utf-8",
        small!("mixtape.css"),
    ),
    (
        "mixtape.js",
        "text/javascript; charset=utf-8",
        small!("mixtape.js"),
    ),
    ("mark.svg", "image/svg+xml", hub!("mark.svg")),
    ("favicon.png", "image/png", hub!("favicon.png")),
    ("fonts/inter.woff2", "font/woff2", hub!("fonts/inter.woff2")),
    (
        "fonts/alfa-slab-one.woff2",
        "font/woff2",
        hub!("fonts/alfa-slab-one.woff2"),
    ),
    (
        "fonts/ibm-plex-mono-400.woff2",
        "font/woff2",
        hub!("fonts/ibm-plex-mono-400.woff2"),
    ),
    (
        "fonts/ibm-plex-mono-500.woff2",
        "font/woff2",
        hub!("fonts/ibm-plex-mono-500.woff2"),
    ),
];

pub(crate) async fn serve(Path(path): Path<String>) -> Response {
    match FILES.iter().find(|(p, ..)| *p == path) {
        Some((_, mime, bytes)) => ([(header::CONTENT_TYPE, *mime)], *bytes).into_response(),
        None => super::gate::not_found().await,
    }
}
