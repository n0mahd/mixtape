//! The display font (`static/fonts/alfa-slab-one.woff2`) is subsetted to uppercase ASCII,
//! digits, common punctuation, and `FreeType`'s auto-hinter reference glyphs (covering both
//! the `MIXTAPE` wordmark and uppercase slab page masthead `h1` headings). Every
//! `.wordmark` and `.brand-word` in the hub's, Local Mixtape's, the desktop app's and the
//! site's markup stays `MIXTAPE`.

use std::path::Path;

const ROOT: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/../..");

fn html_files(dir: &Path, out: &mut Vec<std::path::PathBuf>) {
    for entry in std::fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if path.is_dir() {
            html_files(&path, out);
        } else if path.extension().is_some_and(|e| e == "html") {
            out.push(path);
        }
    }
}

#[test]
fn every_wordmark_is_mixtape() {
    let mut files = Vec::new();
    for dir in [
        "crates/mixtape-web/templates",
        "crates/mixtape-client/templates",
        "desktop/ui",
    ] {
        html_files(&Path::new(ROOT).join(dir), &mut files);
    }
    let mut seen = 0;
    for file in &files {
        let text = std::fs::read_to_string(file).unwrap();
        for class in ["wordmark", "brand-word"] {
            let mut rest = text.as_str();
            while let Some(at) = rest.find(&format!("class=\"{class}\"")) {
                let after = &rest[at..];
                let open = after.find('>').unwrap() + 1;
                let close = after[open..].find('<').unwrap();
                assert_eq!(&after[open..open + close], "MIXTAPE", "{}", file.display());
                seen += 1;
                rest = &after[open..];
            }
        }
    }
    // The site's brand sets its wordmark in the display font as `.brand span`.
    for rel in ["site/public/index.html", "site/public/download/index.html"] {
        let site = std::fs::read_to_string(Path::new(ROOT).join(rel)).unwrap();
        let spans: Vec<&str> = site
            .match_indices("class=\"brand\"")
            .map(|(at, _)| {
                let a = &site[at..];
                let s = a.find("<span>").unwrap() + "<span>".len();
                &a[s..s + a[s..].find('<').unwrap()]
            })
            .collect();
        assert!(
            spans.len() >= 2,
            "{rel}: expected at least header and footer brands, got {}",
            spans.len()
        );
        assert!(spans.iter().all(|s| *s == "MIXTAPE"), "{rel}: {spans:?}");
    }
    assert!(seen >= 3, "found the wordmarks ({seen})");
}
