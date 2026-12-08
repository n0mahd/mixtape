//! The Artifacts mirror on a real disk: versions as hard links to checked blobs, read-only
//! and never executable, links swapped in place, an idle apply that writes nothing, the
//! owner's edits kept before a version goes, and no write outside the mirror's folder.

use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _};
use std::path::Path;

use mixtape_core::artifacts::{
    BlobId, FileEntry, FilePath, Publisher, SiteConfig, SiteSlug, VersionManifest, VersionNo,
};
use mixtape_fs::artifact_mirror::{Mirror, Want};
use sha2::{Digest as _, Sha256};

type Files = [(&'static str, &'static [u8])];

fn id(b: &[u8]) -> BlobId {
    BlobId(Sha256::digest(b).into())
}

fn manifest(slug: &str, v: u32, files: &[(&str, &[u8])]) -> VersionManifest {
    VersionManifest {
        site: SiteSlug::new(slug).unwrap(),
        version: VersionNo::new(v).unwrap(),
        files: files
            .iter()
            .map(|(p, b)| {
                let path = FilePath::new(p).unwrap();
                (
                    path.clone(),
                    FileEntry {
                        path,
                        blob: id(b),
                        size: b.len() as u64,
                        mime: "text/html".into(),
                    },
                )
            })
            .collect(),
        config: SiteConfig::default(),
        message: String::new(),
        by: Publisher::Owner,
        at: 0,
        total_bytes: 0,
        new_bytes: 0,
    }
}

fn want(slug: &str, live: Option<u32>, preview: Option<u32>) -> Want {
    Want {
        slug: SiteSlug::new(slug).unwrap(),
        live: live.and_then(VersionNo::new),
        preview: preview.and_then(VersionNo::new),
    }
}

/// Puts every blob of `ms` and returns them by version.
fn stock(
    m: &Mirror,
    ms: &[(&VersionManifest, &Files)],
) -> BTreeMap<(SiteSlug, VersionNo), VersionManifest> {
    let mut out = BTreeMap::new();
    for (vm, files) in ms {
        for (_, b) in *files {
            m.put_blob(&id(b), b).unwrap();
        }
        out.insert((vm.site.clone(), vm.version), (*vm).clone());
    }
    out
}

/// Every path under `dir` with its mode and modified time.
fn snapshot(dir: &Path) -> Vec<(String, u32, std::time::SystemTime)> {
    let mut out = Vec::new();
    let mut stack = vec![dir.to_path_buf()];
    while let Some(d) = stack.pop() {
        let meta = fs::symlink_metadata(&d).unwrap();
        out.push((
            d.display().to_string(),
            meta.mode(),
            meta.modified().unwrap(),
        ));
        if meta.is_dir() {
            for e in fs::read_dir(&d).unwrap() {
                stack.push(e.unwrap().path());
            }
        }
    }
    out.sort();
    out
}

const V1: &[(&str, &[u8])] = &[("index.html", b"<h1>one</h1>"), ("css/site.css", b"h1{}")];
const V2: &[(&str, &[u8])] = &[("index.html", b"<h1>two</h1>"), ("css/site.css", b"h1{}")];

#[test]
fn versions_are_read_only_links_and_an_idle_apply_writes_nothing() {
    let tmp = tempfile::tempdir().unwrap();
    let root = tmp.path().join("artifacts");
    let keep = tmp.path().join("keep");
    assert_eq!(Mirror::etag_at(&root), None);
    let m = Mirror::open(&root).unwrap();
    assert_eq!(fs::metadata(&root).unwrap().mode() & 0o777, 0o700);
    let (one, two) = (manifest("site", 1, V1), manifest("site", 2, V2));
    let all = stock(&m, &[(&one, V1), (&two, V2)]);

    let done = m
        .apply(&[want("site", Some(1), Some(2))], &all, u64::MAX, &keep)
        .unwrap();
    assert_eq!(done.added, ["site--v1", "site--v2"]);
    m.set_etag("\"7\"").unwrap();
    assert_eq!(Mirror::etag_at(&root).as_deref(), Some("\"7\""));

    let live = root.join("site/live");
    assert_eq!(fs::read_link(&live).unwrap(), Path::new("v1"));
    assert_eq!(
        fs::read_link(root.join("site/preview")).unwrap(),
        Path::new("v2")
    );
    assert_eq!(fs::read(live.join("index.html")).unwrap(), b"<h1>one</h1>");
    let f = fs::metadata(root.join("site/v1/css/site.css")).unwrap();
    assert_eq!(f.mode() & 0o777, 0o444, "never writable or executable");
    assert!(
        f.nlink() >= 3,
        "a hard link to the blob, shared by both versions"
    );
    for d in ["site/v1", "site/v1/css", "site/v2"] {
        assert_eq!(
            fs::metadata(root.join(d)).unwrap().mode() & 0o777,
            0o555,
            "{d}"
        );
    }

    // The same wants again: not a byte, mode or time changes.
    let before = snapshot(&root);
    let again = m
        .apply(&[want("site", Some(1), Some(2))], &all, u64::MAX, &keep)
        .unwrap();
    assert!(again.is_empty(), "{again:?}");
    m.set_etag("\"7\"").unwrap();
    assert_eq!(snapshot(&root), before);
    assert!(!keep.exists());
}

#[test]
fn a_version_that_goes_keeps_the_owners_files_first() {
    let tmp = tempfile::tempdir().unwrap();
    let root = tmp.path().join("artifacts");
    let keep = tmp.path().join("keep");
    let m = Mirror::open(&root).unwrap();
    let (one, two) = (manifest("site", 1, V1), manifest("site", 2, V2));
    let all = stock(&m, &[(&one, V1), (&two, V2)]);
    m.apply(&[want("site", Some(1), Some(2))], &all, u64::MAX, &keep)
        .unwrap();

    // Someone opens the folder and replaces one file and adds another.
    let v1 = root.join("site/v1");
    fs::set_permissions(&v1, fs::Permissions::from_mode(0o755)).unwrap();
    fs::remove_file(v1.join("index.html")).unwrap();
    fs::write(v1.join("index.html"), "<h1>mine</h1>").unwrap();
    fs::write(v1.join("notes.txt"), "draft").unwrap();

    // v2 goes live and the preview is cleared: v1 leaves the mirror.
    let done = m
        .apply(&[want("site", Some(2), None)], &all, u64::MAX, &keep)
        .unwrap();
    assert_eq!(done.removed, ["site--v1"]);
    assert_eq!(done.kept.len(), 2, "{:?}", done.kept);
    assert_eq!(
        fs::read_to_string(keep.join("site/v1/index.html")).unwrap(),
        "<h1>mine</h1>"
    );
    assert_eq!(
        fs::read_to_string(keep.join("site/v1/notes.txt")).unwrap(),
        "draft"
    );
    assert!(!v1.exists());
    assert!(!root.join("site/preview").exists());
    assert_eq!(
        fs::read_link(root.join("site/live")).unwrap(),
        Path::new("v2")
    );
    // v1's own index.html blob is gone; the shared stylesheet stays for v2.
    assert!(!m.has_blob(&id(b"<h1>one</h1>")));
    assert!(m.has_blob(&id(b"h1{}")));
    assert_eq!(done.blobs_freed, 1);
}

#[test]
fn an_artifact_gone_from_the_hub_leaves_the_mirror() {
    let tmp = tempfile::tempdir().unwrap();
    let root = tmp.path().join("artifacts");
    let keep = tmp.path().join("keep");
    let m = Mirror::open(&root).unwrap();
    let one = manifest("site", 1, V1);
    let all = stock(&m, &[(&one, V1)]);
    m.apply(&[want("site", Some(1), None)], &all, u64::MAX, &keep)
        .unwrap();
    // Something of the owner's beside the versions stays, and so does its folder.
    let done = m.apply(&[], &all, u64::MAX, &keep).unwrap();
    assert_eq!(done.removed, ["site--v1"]);
    assert!(!root.join("site").exists());
    assert_eq!(done.kept.len(), 0);
    assert_eq!(done.blobs_freed, 2);
    assert_eq!(fs::read_dir(root.join(".blobs")).unwrap().count(), 0);
}

#[test]
fn a_missing_blob_or_manifest_fails_without_a_half_version() {
    let tmp = tempfile::tempdir().unwrap();
    let root = tmp.path().join("artifacts");
    let m = Mirror::open(&root).unwrap();
    let one = manifest("site", 1, V1);
    let mut all = BTreeMap::new();
    all.insert((one.site.clone(), one.version), one.clone());
    m.put_blob(&id(b"h1{}"), b"h1{}").unwrap();
    let keep = tmp.path().join("keep");
    assert!(
        m.apply(&[want("site", Some(1), None)], &all, u64::MAX, &keep)
            .is_err()
    );
    assert!(!m.has_version(&one.site, one.version));
    assert!(!root.join("site/live").exists());
    assert!(
        m.apply(&[want("other", Some(3), None)], &all, u64::MAX, &keep)
            .is_err()
    );
}

#[test]
fn a_link_swapped_in_never_leads_a_write_outside() {
    let tmp = tempfile::tempdir().unwrap();
    let root = tmp.path().join("artifacts");
    let outside = tmp.path().join("outside");
    fs::create_dir_all(&outside).unwrap();
    let m = Mirror::open(&root).unwrap();
    std::os::unix::fs::symlink(&outside, root.join("site")).unwrap();
    let one = manifest("site", 1, V1);
    let all = stock(&m, &[(&one, V1)]);
    let _ = m.apply(
        &[want("site", Some(1), None)],
        &all,
        u64::MAX,
        &tmp.path().join("keep"),
    );
    assert_eq!(
        fs::read_dir(&outside).unwrap().count(),
        0,
        "nothing written outside"
    );
}

#[test]
fn a_stale_sealed_staging_folder_and_nested_sealed_edit_are_handled() {
    let tmp = tempfile::tempdir().unwrap();
    let root = tmp.path().join("artifacts");
    let keep = tmp.path().join("keep");
    let m = Mirror::open(&root).unwrap();
    let (one, two) = (manifest("site", 1, V1), manifest("site", 2, V2));
    let all = stock(&m, &[(&one, V1)]);

    // Simulate an interrupted run that left a sealed staging folder behind.
    let stale_nested = root.join("site/.v1.tmp/css");
    fs::create_dir_all(&stale_nested).unwrap();
    fs::write(stale_nested.join("old.css"), "body{}").unwrap();
    fs::set_permissions(&stale_nested, fs::Permissions::from_mode(0o555)).unwrap();
    fs::set_permissions(root.join("site/.v1.tmp"), fs::Permissions::from_mode(0o555)).unwrap();

    let done = m
        .apply(&[want("site", Some(1), None)], &all, u64::MAX, &keep)
        .unwrap();
    assert_eq!(done.added, ["site--v1"]);
    for d in ["site/v1", "site/v1/css"] {
        assert_eq!(
            fs::metadata(root.join(d)).unwrap().mode() & 0o777,
            0o555,
            "{d}"
        );
    }

    // An owner edit inside a nested folder that is then re-sealed is kept before v1 goes.
    let css = root.join("site/v1/css");
    fs::set_permissions(&css, fs::Permissions::from_mode(0o755)).unwrap();
    fs::write(css.join("extra.css"), "p{}").unwrap();
    fs::set_permissions(&css, fs::Permissions::from_mode(0o555)).unwrap();

    let all = stock(&m, &[(&two, V2)]);
    let done = m
        .apply(&[want("site", Some(2), None)], &all, u64::MAX, &keep)
        .unwrap();
    assert_eq!(done.added, ["site--v2"]);
    assert_eq!(done.removed, ["site--v1"]);
    assert_eq!(
        fs::read_to_string(keep.join("site/v1/css/extra.css")).unwrap(),
        "p{}"
    );
    assert!(!root.join("site/v1").exists());
    for d in ["site/v2", "site/v2/css"] {
        assert_eq!(
            fs::metadata(root.join(d)).unwrap().mode() & 0o777,
            0o555,
            "{d}"
        );
    }
}
