//! A timing check for reading the store: a knowledge repo of about 4 MB built from the
//! repo's own docs and sources (skills with references and scripts, memory notes, hooks).
//!
//! Ignored by default; run it optimised:
//! `cargo test --release -p mixtape-fs --test main catalog_bench -- --ignored --nocapture`.

use std::fs;
use std::path::{Path, PathBuf};
use std::time::Instant;

use mixtape_fs::{Sources, load_catalog};

const TARGET_BYTES: usize = 4 * 1024 * 1024;

fn texts() -> Vec<String> {
    fn collect(dir: &Path, out: &mut Vec<PathBuf>) {
        let Ok(entries) = fs::read_dir(dir) else {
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
                Some("md" | "rs" | "sh")
            ) {
                out.push(path);
            }
        }
    }
    let mut files = Vec::new();
    collect(
        &Path::new(env!("CARGO_MANIFEST_DIR")).join("../.."),
        &mut files,
    );
    files
        .iter()
        .filter_map(|p| fs::read_to_string(p).ok())
        // Each piece is something a skill or note could plausibly hold.
        .flat_map(|t| {
            t.as_bytes()
                .chunks(24 * 1024)
                .filter_map(|c| std::str::from_utf8(c).ok().map(str::to_owned))
                .collect::<Vec<_>>()
        })
        .collect()
}

fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
}

/// A store of about [`TARGET_BYTES`]: skills (a `SKILL.md`, a reference and a script),
/// memory notes and hooks, in turn, until the texts add up.
fn store(root: &Path) -> Sources {
    let home = root.join("home");
    let k = home.join("Knowledge");
    write(&k.join("AGENTS.md"), "# Global\nBe kind.\n");
    let mut total = 0;
    let mut n = 0;
    'fill: loop {
        for text in texts() {
            match n % 4 {
                0 => write(
                    &k.join(format!("skills/s{n}/SKILL.md")),
                    &format!("---\nname: s{n}\ndescription: Skill {n}\n---\n{text}"),
                ),
                1 => write(&k.join(format!("skills/s{}/references/r.md", n - 1)), &text),
                2 => write(
                    &k.join(format!("memory/m{n}.md")),
                    &format!(
                        "---\nname: m{n}\ndescription: Note {n}\nmetadata:\n  type: project\n---\n{text}"
                    ),
                ),
                _ => {
                    write(
                        &k.join(format!("hooks/h{n}/hook.toml")),
                        "description = \"x\"\nevent = \"stop\"\nrun = \"run.sh\"\n",
                    );
                    write(&k.join(format!("hooks/h{n}/run.sh")), &text);
                }
            }
            n += 1;
            total += text.len();
            if total >= TARGET_BYTES {
                break 'fill;
            }
        }
    }
    Sources {
        home,
        knowledge: k,
        public_skills: None,
        projects: Vec::new(),
    }
}

#[test]
#[ignore = "a timing run, not a check"]
fn load_a_4mb_store() {
    let tmp = tempfile::tempdir().unwrap();
    let sources = store(tmp.path());
    let best = |f: &dyn Fn() -> usize| {
        let mut best = f64::MAX;
        for _ in 0..5 {
            let t = Instant::now();
            std::hint::black_box(f());
            best = best.min(t.elapsed().as_secs_f64());
        }
        best * 1e3
    };
    let first = load_catalog(&sources);
    let plain = best(&|| load_catalog(&sources).skills.len());
    println!(
        "load_catalog: {} skills, {} notes, {} hooks; best of 5: {plain:.1} ms",
        first.skills.len(),
        first.memory.len(),
        first.hooks.len(),
    );
    cached(&sources, &best);
}

fn cached(sources: &Sources, best: &dyn Fn(&dyn Fn() -> usize) -> f64) {
    use mixtape_fs::load_catalog_with;
    use mixtape_fs::read_cache::ReadCache;
    let cache = ReadCache::new();
    let t = Instant::now();
    let _ = load_catalog_with(sources, Some(&cache));
    let cold = t.elapsed().as_secs_f64() * 1e3;
    let warm = best(&|| load_catalog_with(sources, Some(&cache)).skills.len());
    println!("load_catalog_with(cache): first {cold:.1} ms, warm best of 5: {warm:.1} ms");
}
