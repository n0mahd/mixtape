//! Artifacts on a machine (decision 0111): while `mixtape/artifacts.toml` in the signed
//! update says it is on, a pass links the built-in `mixtape-artifacts` skill and writes a
//! non-blocking `PostToolUse` hook into each agent's settings; off, both go; the owner's
//! own of that name wins. After the update is applied, the pass syncs the Artifacts copy,
//! and a hub that says nothing changed means nothing is written. The hook itself, the real
//! `mxtp artifacts nudge`, speaks only for a page written outside a git work tree (or
//! in the temp folder), in every harness's event shape, and always exits 0.

use crate::common;

use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::Path;
use std::sync::Mutex;

use crate::common::{Key, World, exists, link, signed, snapshot};
use mixtape_client::artifacts::{ArtifactSource, Index};
use mixtape_client::builtin_artifacts::{self as builtin, NAME};
use mixtape_client::pass::{self, Fetched};
use mixtape_client::sources::Hub;
use mixtape_core::artifacts::wire::{ArtifactIndex, ArtifactSummary};
use mixtape_core::artifacts::{
    BlobId, FileEntry, FilePath, Publisher, SiteConfig, SiteSlug, VersionManifest, VersionNo,
    Visibility,
};
use serde_json::Value;
use sha2::{Digest as _, Sha256};

const ON: &str = "enabled = true\n";
const OFF: &str = "enabled = false\n";

/// Every hook command in `~/.claude/settings.json`.
fn claude_hooks(home: &Path) -> Vec<String> {
    let text = fs::read_to_string(home.join(".claude/settings.json")).unwrap_or_default();
    let v: Value = serde_json::from_str(&text).unwrap_or(Value::Null);
    let mut out = Vec::new();
    for (event, groups) in v["hooks"].as_object().into_iter().flatten() {
        for g in groups.as_array().into_iter().flatten() {
            for h in g["hooks"].as_array().into_iter().flatten() {
                out.push(format!(
                    "{event} {} {}",
                    g["matcher"].as_str().unwrap_or("*"),
                    h["command"].as_str().unwrap_or("")
                ));
            }
        }
    }
    out
}

/// No problem about Artifacts (the shared world has one of its own about a skill).
fn ours_said_nothing(problems: &[String]) {
    assert!(
        !problems
            .iter()
            .any(|p| p.contains(NAME) || p.contains("hook") || p.contains("rtifact")),
        "{problems:?}"
    );
}

#[test]
fn on_in_the_update_adds_the_hook_and_skill_and_off_takes_them_away() {
    let key = Key::new(1, "Laptop");
    let mut w = World::with(&key, &[("mixtape/artifacts.toml", ON)]);
    let h = w.home().to_path_buf();
    let pass = w.apply(1, &key);
    ours_said_nothing(&pass.problems);

    let run = builtin::wrapper(&w.paths.builtin_hooks);
    let ours: Vec<String> = claude_hooks(&h)
        .into_iter()
        .filter(|c| c.contains(&format!("# mixtape:{NAME}")))
        .collect();
    assert_eq!(ours.len(), 1, "{ours:?}");
    assert!(
        ours[0].starts_with(&format!(
            "PostToolUse Write|Edit|MultiEdit {}",
            run.display()
        )),
        "{ours:?}"
    );
    let text = fs::read_to_string(&run).unwrap();
    assert!(text.starts_with("#!/bin/sh\nexec \"/") && text.ends_with("\" artifacts nudge\n"));
    assert_eq!(
        fs::metadata(&run).unwrap().permissions().mode() & 0o777,
        0o555
    );
    let skill = builtin::skill_folder(&w.paths.builtin_skills);
    assert_eq!(link(&h.join(".claude/skills").join(NAME)), skill);
    assert_eq!(
        fs::read_to_string(skill.join("SKILL.md")).unwrap(),
        builtin::SKILL_MD
    );

    let before = snapshot(&h);
    let again = w.apply(1, &key);
    assert!(again.lines.is_empty(), "{:?}", again.lines);
    assert_eq!(snapshot(&h), before, "an idle run writes nothing");

    w.change_knowledge(&[("mixtape/artifacts.toml", Some(OFF))]);
    let off = w.apply(2, &key);
    ours_said_nothing(&off.problems);
    let left = claude_hooks(&h);
    assert!(!left.iter().any(|c| c.contains(NAME)), "{left:?}");
    assert!(
        left.iter().any(|c| c.contains("# mixtape:guard")),
        "the owner's hooks stay: {left:?}"
    );
    assert!(!exists(&h.join(".claude/skills").join(NAME)));
}

#[test]
fn off_or_missing_nothing_is_written() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    assert!(!exists(&w.paths.builtin_hooks));
    assert!(!claude_hooks(w.home()).iter().any(|c| c.contains(NAME)));
    assert!(
        !exists(&w.paths.artifacts),
        "no mirror while Artifacts is off"
    );
}

#[test]
fn the_owners_own_hook_and_skill_of_that_name_win() {
    let key = Key::new(1, "Laptop");
    let mut w = World::with(
        &key,
        &[
            ("mixtape/artifacts.toml", ON),
            ("hooks/mixtape-artifacts/hook.toml", common::HOOK),
            ("hooks/mixtape-artifacts/run.sh", "#!/bin/sh\nexit 0\n"),
            (
                "skills/mixtape-artifacts/SKILL.md",
                "---\nname: mixtape-artifacts\n---\nMine.\n",
            ),
        ],
    );
    let h = w.home().to_path_buf();
    let pass = w.apply(1, &key);
    ours_said_nothing(&pass.problems);
    let ours: Vec<String> = claude_hooks(&h)
        .into_iter()
        .filter(|c| c.contains(&format!("# mixtape:{NAME}")))
        .collect();
    assert_eq!(ours.len(), 1, "{ours:?}");
    assert!(
        ours[0].starts_with("PreToolUse Bash "),
        "the owner's: {ours:?}"
    );
    assert!(!exists(&w.paths.builtin_hooks), "nothing written for it");
    assert_eq!(
        link(&h.join(".claude/skills").join(NAME)),
        w.copy("knowledge/skills/mixtape-artifacts")
    );
}

// ---------------------------------------------------------------- the mirror in a pass

/// A hub holding one artifact, counting what it is asked.
struct Hub1 {
    manifest: VersionManifest,
    blob: Vec<u8>,
    asked: Mutex<Vec<String>>,
}

impl Hub1 {
    fn new() -> Self {
        let blob = b"<h1>hello</h1>".to_vec();
        let path = FilePath::new("index.html").unwrap();
        let entry = FileEntry {
            path: path.clone(),
            blob: BlobId(Sha256::digest(&blob).into()),
            size: blob.len() as u64,
            mime: "text/html".into(),
        };
        Self {
            manifest: VersionManifest {
                site: SiteSlug::new("site").unwrap(),
                version: VersionNo::new(1).unwrap(),
                files: BTreeMap::from([(path, entry)]),
                config: SiteConfig::default(),
                message: String::new(),
                by: Publisher::Owner,
                at: 0,
                total_bytes: 0,
                new_bytes: 0,
            },
            blob,
            asked: Mutex::new(Vec::new()),
        }
    }

    fn asked(&self) -> Vec<String> {
        std::mem::take(&mut *self.asked.lock().unwrap())
    }
}

impl ArtifactSource for Hub1 {
    fn index(&self, etag: Option<&str>) -> Result<Index, String> {
        self.asked
            .lock()
            .unwrap()
            .push(format!("index {}", etag.unwrap_or("-")));
        if etag == Some("\"1\"") {
            return Ok(Index::NotModified);
        }
        Ok(Index::Fresh {
            etag: Some("\"1\"".into()),
            index: ArtifactIndex {
                artifacts: vec![ArtifactSummary {
                    slug: "site".into(),
                    title: "Site".into(),
                    visibility: Visibility::Private,
                    live: VersionNo::new(1),
                    preview: None,
                    latest: 1,
                    updated_at: 1,
                    shares: 0,
                    deleted: false,
                }],
                usage_bytes: 0,
                quota_bytes: 0,
            },
        })
    }

    fn manifest(&self, _: &SiteSlug, _: VersionNo) -> Result<VersionManifest, String> {
        self.asked.lock().unwrap().push("manifest".into());
        Ok(self.manifest.clone())
    }

    fn blob(&self, _: &BlobId, _: u64) -> Result<Vec<u8>, String> {
        self.asked.lock().unwrap().push("blob".into());
        Ok(self.blob.clone())
    }
}

impl Hub for Hub1 {
    fn tree(&self, _: &str, _: &str) -> Result<Box<dyn std::io::Read>, String> {
        Err("no trees here".into())
    }

    fn artifacts(&self) -> Option<&dyn ArtifactSource> {
        Some(self)
    }
}

fn pass_with(w: &mut World, hub: &Hub1, number: u64, key: &Key) -> pass::Pass {
    let release = signed(&w.manifest(number, &[key]), key);
    let p = pass::run(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Release(Box::new(release)),
        hub,
        false,
        1,
    );
    w.state = p.state.clone();
    assert!(!p.failed, "{:?}", p.problems);
    p
}

#[test]
fn a_pass_syncs_the_copy_after_applying_and_a_304_writes_nothing() {
    let key = Key::new(1, "Laptop");
    let mut w = World::with(&key, &[("mixtape/artifacts.toml", ON)]);
    let hub = Hub1::new();
    let first = pass_with(&mut w, &hub, 1, &key);
    assert_eq!(hub.asked(), ["index -", "manifest", "blob"]);
    assert!(
        first.lines.iter().any(|l| l.contains("added site--v1")),
        "{:?}",
        first.lines
    );
    let live = w.paths.artifacts.join("site/live/index.html");
    assert_eq!(fs::read(&live).unwrap(), b"<h1>hello</h1>");

    let before = snapshot(w.home());
    let idle = pass_with(&mut w, &hub, 1, &key);
    assert_eq!(hub.asked(), ["index \"1\""]);
    assert!(idle.lines.is_empty(), "{:?}", idle.lines);
    assert_eq!(snapshot(w.home()), before, "a 304 writes nothing");

    // Turned off in client.toml: not even asked.
    w.config.artifacts.mirror = false;
    pass_with(&mut w, &hub, 1, &key);
    assert_eq!(hub.asked(), Vec::<String>::new());
    // Off in the update: not asked either.
    w.config.artifacts.mirror = true;
    w.change_knowledge(&[("mixtape/artifacts.toml", Some(OFF))]);
    pass_with(&mut w, &hub, 2, &key);
    assert_eq!(hub.asked(), Vec::<String>::new());
}

#[test]
fn bytes_that_dont_match_their_hash_are_refused_and_the_pass_goes_on() {
    let key = Key::new(1, "Laptop");
    let mut w = World::with(&key, &[("mixtape/artifacts.toml", ON)]);
    let mut hub = Hub1::new();
    hub.blob = b"<h1>tampered</h1>".to_vec();
    let p = pass_with(&mut w, &hub, 1, &key);
    assert_eq!(hub.asked(), ["index -", "manifest", "blob"]);
    assert!(
        p.problems.iter().all(|x| !x.contains("rtifact")),
        "{:?}",
        p.problems
    );
    let root = &w.paths.artifacts;
    assert!(!root.join("site").exists(), "no version from bad bytes");
    assert_eq!(fs::read_dir(root.join(".blobs")).unwrap().count(), 0);
    assert_eq!(
        mixtape_fs::artifact_mirror::Mirror::etag_at(root),
        None,
        "the tag isn't moved, so the next pass asks again"
    );
    pass_with(&mut w, &hub, 1, &key);
    assert_eq!(hub.asked(), ["index -", "manifest", "blob"]);
}
