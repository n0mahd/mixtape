//! Minifies the hub's stylesheet and script for Local Mixtape (`mixtaped ui`), with the
//! hub's own minifier, so mixtaped carries the small forms and the readable files stay as
//! they are in `crates/mixtape-web/static/`.

use std::path::Path;

#[path = "../mixtape-web/build/minify.rs"]
mod minify;

fn main() {
    println!("cargo:rerun-if-changed=../mixtape-web/build/minify.rs");
    let out_dir = std::env::var("OUT_DIR").expect("OUT_DIR");
    for (name, small) in [
        ("mixtape.css", minify::css as fn(&str) -> String),
        ("mixtape.js", minify::js),
    ] {
        let src = Path::new("../mixtape-web/static").join(name);
        println!("cargo:rerun-if-changed={}", src.display());
        let text = std::fs::read_to_string(&src).expect("a hub static file");
        std::fs::write(Path::new(&out_dir).join(name), small(&text)).expect("write");
    }
}
