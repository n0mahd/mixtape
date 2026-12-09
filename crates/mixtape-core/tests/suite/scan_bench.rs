//! A timing check for the content scanner on a realistic corpus: the repo's own docs and
//! sources, cut into files no larger than the scanner reads, about 4 MB in all.
//!
//! Ignored by default; run it optimised:
//! `cargo test --release -p mixtape-core --test main scan_bench -- --ignored --nocapture`.

use std::path::{Path, PathBuf};
use std::time::Instant;

use mixtape_core::catalog::secret::secret_lines;
use mixtape_core::scan::{Format, MAX_SCAN_BYTES, scan};

const TARGET_BYTES: usize = 4 * 1024 * 1024;

fn collect(dir: &Path, out: &mut Vec<PathBuf>) {
    let Ok(entries) = std::fs::read_dir(dir) else {
        return;
    };
    let mut entries: Vec<_> = entries.flatten().map(|e| e.path()).collect();
    entries.sort();
    for path in entries {
        let name = path.file_name().and_then(|n| n.to_str()).unwrap_or("");
        if name.starts_with('.') || name == "target" || name == "node_modules" {
            continue;
        }
        if path.is_dir() {
            collect(&path, out);
        } else if matches!(
            path.extension().and_then(|e| e.to_str()),
            Some("md" | "rs" | "sh" | "toml" | "mjs")
        ) {
            out.push(path);
        }
    }
}

/// The corpus: `(text, format)` pairs, each under the scan cap, about [`TARGET_BYTES`].
fn corpus() -> Vec<(String, Format)> {
    let root = Path::new(env!("CARGO_MANIFEST_DIR")).join("../..");
    let mut files = Vec::new();
    collect(&root, &mut files);
    let mut out = Vec::new();
    let mut total = 0;
    // Repeat the repo until the corpus is big enough, as a large store would.
    while total < TARGET_BYTES && !files.is_empty() {
        for path in &files {
            let Ok(text) = std::fs::read_to_string(path) else {
                continue;
            };
            if text.len() > MAX_SCAN_BYTES {
                continue;
            }
            total += text.len();
            out.push((text, Format::of(&path.to_string_lossy())));
            if total >= TARGET_BYTES {
                break;
            }
        }
    }
    out
}

#[test]
#[ignore = "a timing run, not a check"]
fn scan_a_4mb_corpus() {
    let corpus = corpus();
    let bytes: usize = corpus.iter().map(|(t, _)| t.len()).sum();
    let mut best = f64::MAX;
    let mut best_secret = f64::MAX;
    let mut flags = 0;
    for _ in 0..5 {
        let t = Instant::now();
        flags = corpus.iter().map(|(t, f)| scan(t, *f).len()).sum::<usize>();
        best = best.min(t.elapsed().as_secs_f64());
        let t = Instant::now();
        let lines: usize = corpus.iter().map(|(t, _)| secret_lines(t).len()).sum();
        std::hint::black_box(lines);
        best_secret = best_secret.min(t.elapsed().as_secs_f64());
    }
    println!(
        "scan: {} files, {:.2} MB, {flags} flags, best of 5: scan {:.1} ms, secret_lines {:.1} ms",
        corpus.len(),
        f64::from(u32::try_from(bytes).unwrap_or(u32::MAX)) / 1e6,
        best * 1e3,
        best_secret * 1e3
    );
}
