//! This machine's read-only copy of the hub's Artifacts, under
//! `~/.local/share/mixtape/artifacts` (`<slug>/live`, `<slug>/preview`, `<slug>/v<n>`), so
//! an agent reads a page without the hub and the owner opens one offline.
//!
//! Synced at the end of a pass, after the update is applied, while Artifacts is on in the
//! signed update and `[artifacts] mirror` is on in `client.toml`. The hub's index carries
//! a tag; a machine already current is answered `304` and writes nothing at all. Every
//! blob is checked against its SHA-256 before it is kept; the folder is laid out by
//! [`mixtape_fs::artifact_mirror`]. A failure never fails the pass: the copy stays as it
//! was and the next pass tries again.

use std::collections::BTreeMap;
use std::path::Path;

use mixtape_core::artifacts::{SiteSlug, VersionManifest, VersionNo};
use mixtape_fs::artifact_mirror::{Applied, Mirror, Want};

use super::{ArtifactSource, Index};

/// The largest blob the mirror takes.
pub const MAX_BLOB: u64 = 64 << 20;

/// Brings the mirror at `root` to what `src` holds, within `max_bytes`. Files of the
/// owner's found in a version that goes are moved under `keep`. None when the hub said
/// nothing changed (nothing written); else what changed.
///
/// # Errors
/// The hub couldn't be read, or the disk refused; what was done stays done and the tag is
/// not moved, so the next sync tries again.
pub fn sync(
    root: &Path,
    src: &dyn ArtifactSource,
    max_bytes: u64,
    keep: &Path,
) -> Result<Option<Applied>, String> {
    let (etag, index) = match src.index(Mirror::etag_at(root).as_deref())? {
        Index::NotModified => return Ok(None),
        Index::Fresh { etag, index } => (etag, index),
    };
    let mirror = Mirror::open(root).map_err(|e| format!("{}: {e}", root.display()))?;

    // Newest first: past the cap, the oldest are left out.
    let mut rows: Vec<_> = index.artifacts.iter().filter(|a| !a.deleted).collect();
    rows.sort_by(|a, b| b.updated_at.cmp(&a.updated_at).then(a.slug.cmp(&b.slug)));
    let mut wants = Vec::new();
    let mut manifests: BTreeMap<(SiteSlug, VersionNo), VersionManifest> = BTreeMap::new();
    let mut used = 0u64;
    let mut seen = std::collections::BTreeSet::new();
    for row in rows {
        let Ok(slug) = SiteSlug::new(&row.slug) else {
            continue;
        };
        let want = Want {
            slug,
            live: row.live,
            preview: row.preview,
        };
        let mut fresh = Vec::new();
        let mut add = 0u64;
        let mut these = Vec::new();
        for v in want.versions() {
            let m = match mirror.manifest(&want.slug, v) {
                Some(m) if mirror.has_version(&want.slug, v) => m,
                _ => src.manifest(&want.slug, v)?,
            };
            if m.site != want.slug || m.version != v {
                return Err(format!(
                    "the hub sent the wrong manifest for {}--v{v}",
                    want.slug
                ));
            }
            for f in m.files.values() {
                if !seen.contains(&f.blob) && !fresh.contains(&f.blob) {
                    fresh.push(f.blob);
                    add = add.saturating_add(f.size);
                }
            }
            these.push(m);
        }
        if used.saturating_add(add) > max_bytes {
            continue;
        }
        used = used.saturating_add(add);
        seen.extend(fresh);
        for m in these {
            manifests.insert((m.site.clone(), m.version), m);
        }
        wants.push(want);
    }
    for m in manifests.values() {
        if mirror.has_version(&m.site, m.version) {
            continue;
        }
        for f in m.files.values() {
            if mirror.has_blob(&f.blob) {
                continue;
            }
            let bytes = src.blob(&f.blob, MAX_BLOB)?;
            if bytes.len() as u64 != f.size {
                return Err(format!(
                    "the hub sent {} for {}--v{}, not the size its manifest says",
                    f.path, m.site, m.version
                ));
            }
            mirror
                .put_blob(&f.blob, &bytes)
                .map_err(|e| format!("blob {}: {e}", f.blob))?;
        }
    }
    let done = mirror
        .apply(&wants, &manifests, max_bytes, keep)
        .map_err(|e| e.to_string())?;
    if let Some(tag) = &etag {
        mirror.set_etag(tag).map_err(|e| e.to_string())?;
    }
    Ok(Some(done))
}

/// What a sync that changed something says in the pass's output.
#[must_use]
pub fn said(done: &Applied, home: &Path, root: &Path) -> Vec<String> {
    let mut out = Vec::new();
    let at = crate::display(home, root);
    if !done.added.is_empty() {
        out.push(format!(
            "Artifacts copy in {at}: added {}",
            done.added.join(", ")
        ));
    }
    if !done.removed.is_empty() {
        out.push(format!(
            "Artifacts copy in {at}: removed {}",
            done.removed.join(", ")
        ));
    }
    for k in &done.kept {
        out.push(format!(
            "Artifacts copy: kept a changed file at {}",
            crate::display(home, k)
        ));
    }
    if !done.over_cap.is_empty() {
        let names: Vec<String> = done.over_cap.iter().map(ToString::to_string).collect();
        out.push(format!(
            "Artifacts copy: left out {} (over `[artifacts] max_mb`)",
            names.join(", ")
        ));
    }
    out
}

#[cfg(test)]
mod tests {
    use mixtape_core::artifacts::wire::{ArtifactIndex, ArtifactSummary};
    use mixtape_core::artifacts::{BlobId, FileEntry, FilePath, Publisher, SiteConfig, Visibility};
    use sha2::{Digest as _, Sha256};

    use super::*;

    /// A hub whose manifest says one size and whose blob is another (its hash still right).
    struct Lying(Vec<u8>);

    impl ArtifactSource for Lying {
        fn index(&self, _: Option<&str>) -> Result<Index, String> {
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

        fn manifest(&self, slug: &SiteSlug, v: VersionNo) -> Result<VersionManifest, String> {
            let path = FilePath::new("index.html").unwrap();
            let entry = FileEntry {
                path: path.clone(),
                blob: BlobId(Sha256::digest(&self.0).into()),
                size: 2,
                mime: "text/html".into(),
            };
            Ok(VersionManifest {
                site: slug.clone(),
                version: v,
                files: BTreeMap::from([(path, entry)]),
                config: SiteConfig::default(),
                message: String::new(),
                by: Publisher::Owner,
                at: 0,
                total_bytes: 2,
                new_bytes: 2,
            })
        }

        fn blob(&self, _: &BlobId, _: u64) -> Result<Vec<u8>, String> {
            Ok(self.0.clone())
        }
    }

    #[test]
    fn a_blob_not_the_size_its_manifest_says_is_refused() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().join("artifacts");
        let e = sync(
            &root,
            &Lying(b"<h1>more than two</h1>".to_vec()),
            1 << 20,
            &tmp.path().join("keep"),
        )
        .unwrap_err();
        assert!(e.contains("not the size its manifest says"), "{e}");
        assert!(Mirror::etag_at(&root).is_none(), "the tag isn't moved");
    }
}
