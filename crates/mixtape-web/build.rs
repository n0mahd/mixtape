//! Minifies the hub's text files and compresses them with Brotli and gzip, once, at build
//! time (decision "Zero-htmx frontend, subsetted fonts, build-time compressed assets, and
//! lean desktop bundle"). `src/assets.rs` embeds only the two compressed forms, so the hub
//! does no static compression when it starts and the readable files stay as they are.

use std::io::Write as _;
use std::path::Path;

#[path = "build/minify.rs"]
mod minify;

/// Every text file `src/assets.rs` serves, by its name under `static/`.
const TEXT: &[&str] = &[
    "mixtape.css",
    "optimistic.css",
    "mixtape.js",
    "board.js",
    "passkey.js",
    "artifacts.js",
    "home-tip.js",
    "optimistic.js",
    "this-machine.js",
    "sw.js",
    "mark.svg",
    "emblem.svg",
    "manifest.webmanifest",
];

fn brotli(bytes: &[u8]) -> Vec<u8> {
    let mut out = Vec::with_capacity(bytes.len() / 3);
    let params = brotli::enc::BrotliEncoderParams {
        quality: 11,
        lgwin: 22,
        ..Default::default()
    };
    brotli::BrotliCompress(&mut &*bytes, &mut out, &params).expect("brotli");
    out
}

fn gzip(bytes: &[u8]) -> Vec<u8> {
    let mut enc = flate2::write::GzEncoder::new(Vec::new(), flate2::Compression::best());
    enc.write_all(bytes).expect("gzip");
    enc.finish().expect("gzip")
}

fn main() {
    println!("cargo:rerun-if-changed=build/minify.rs");
    let out_dir = std::env::var("OUT_DIR").expect("OUT_DIR");
    let out = Path::new(&out_dir).join("static");
    std::fs::create_dir_all(&out).expect("OUT_DIR/static");
    for name in TEXT {
        let src = Path::new("static").join(name);
        println!("cargo:rerun-if-changed={}", src.display());
        let text = std::fs::read_to_string(&src).expect("a static text file");
        let small = match Path::new(name).extension().and_then(|e| e.to_str()) {
            Some("css") => minify::css(&text),
            Some("js") => minify::js(&text),
            _ => text,
        };
        std::fs::write(out.join(format!("{name}.br")), brotli(small.as_bytes())).expect("write");
        std::fs::write(out.join(format!("{name}.gz")), gzip(small.as_bytes())).expect("write");
    }
}
