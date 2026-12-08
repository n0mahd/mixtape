//! A machine's read-only copy of the hub's Artifacts (decision 0111), so an agent can read
//! an artifact's files where it works. Pure file work inside one cap-std folder: a link or
//! a folder someone swapped in can't make it write anywhere else. `mixtaped` fetches what
//! the hub has and calls [`Mirror::apply`]; nothing here talks to the network.
//!
//! ```text
//! ~/.local/share/mixtape/artifacts/        0700
//!   .etag                                  the hub's index generation last mirrored
//!   .blobs/<64 hex>                        0444, each checked against its SHA-256
//!   <slug>/v<n>/…                          a version: hard links to its blobs (a copy where
//!                                          links don't work), folders 0555, never executable
//!   <slug>/.v<n>.json                      that version's manifest, 0444
//!   <slug>/live, <slug>/preview            links to v<n>, swapped atomically
//! ```
//!
//! Nothing of the owner's is lost: before a version folder goes, any file in it that isn't
//! one of the version's own blobs (edited, replaced or added) is moved to the keep folder
//! the caller names. A blob no version links to any more (one link left) is removed.

use std::collections::{BTreeMap, BTreeSet};
use std::io::{self, Read as _, Write as _};
use std::path::{Path, PathBuf};

use cap_std::ambient_authority;
use cap_std::fs::{Dir, MetadataExt as _, OpenOptions, Permissions, PermissionsExt as _};
use mixtape_core::artifacts::{BlobId, SiteSlug, VersionManifest, VersionNo};
use sha2::{Digest as _, Sha256};

const BLOBS: &str = ".blobs";
const ETAG: &str = ".etag";
/// The two links each artifact's folder may hold.
const LINKS: [&str; 2] = ["live", "preview"];

/// What a machine should hold for one artifact: the versions its two links point at.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Want {
    pub slug: SiteSlug,
    pub live: Option<VersionNo>,
    pub preview: Option<VersionNo>,
}

impl Want {
    /// The versions wanted: live, then preview when it is another.
    pub fn versions(&self) -> impl Iterator<Item = VersionNo> + '_ {
        self.live
            .into_iter()
            .chain(self.preview.filter(|p| Some(*p) != self.live))
    }
}

/// What [`Mirror::apply`] did.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Applied {
    /// Versions written, as `slug--v<n>`.
    pub added: Vec<String>,
    /// Versions removed, as `slug--v<n>`.
    pub removed: Vec<String>,
    /// Files moved to the keep folder before their version went, where they are now.
    pub kept: Vec<PathBuf>,
    /// Artifacts left out because they'd pass the size cap.
    pub over_cap: Vec<SiteSlug>,
    /// Blobs no version needed any more, removed.
    pub blobs_freed: usize,
}

impl Applied {
    /// Nothing on disk changed.
    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.added.is_empty()
            && self.removed.is_empty()
            && self.kept.is_empty()
            && self.blobs_freed == 0
    }
}

/// The mirror's folder.
#[derive(Debug)]
pub struct Mirror {
    dir: Dir,
}

fn blob_rel(id: &BlobId) -> String {
    format!("{BLOBS}/{}", id.hex())
}

fn version_dir(slug: &SiteSlug, v: VersionNo) -> String {
    format!("{slug}/v{v}")
}

fn manifest_rel(slug: &SiteSlug, v: VersionNo) -> String {
    format!("{slug}/.v{v}.json")
}

impl Mirror {
    /// The last index generation mirrored under `root`, without making anything.
    #[must_use]
    pub fn etag_at(root: &Path) -> Option<String> {
        std::fs::read_to_string(root.join(ETAG))
            .ok()
            .map(|s| s.trim().to_owned())
            .filter(|s| !s.is_empty())
    }

    /// Opens the mirror at `root`, making it (0700) if it isn't there.
    ///
    /// # Errors
    /// The folder can't be made or opened.
    pub fn open(root: &Path) -> io::Result<Self> {
        use std::os::unix::fs::DirBuilderExt as _;
        if !root.is_dir() {
            std::fs::DirBuilder::new()
                .recursive(true)
                .mode(0o700)
                .create(root)?;
        }
        let dir = Dir::open_ambient_dir(root, ambient_authority())?;
        if dir.dir_metadata()?.mode() & 0o777 != 0o700 {
            dir.set_permissions(".", Permissions::from_mode(0o700))?;
        }
        if !dir.is_dir(BLOBS) {
            dir.create_dir(BLOBS)?;
        }
        Ok(Self { dir })
    }

    /// Records the index generation mirrored, unless it already says so.
    ///
    /// # Errors
    /// The file can't be written.
    pub fn set_etag(&self, etag: &str) -> io::Result<()> {
        if self
            .dir
            .read_to_string(ETAG)
            .is_ok_and(|s| s.trim() == etag)
        {
            return Ok(());
        }
        write_new(&self.dir, ETAG, etag.as_bytes(), 0o600)
    }

    #[must_use]
    pub fn has_blob(&self, id: &BlobId) -> bool {
        self.dir.is_file(blob_rel(id))
    }

    /// Keeps a blob's bytes, refused unless they hash to `id`.
    ///
    /// # Errors
    /// The bytes don't match, or the file can't be written.
    pub fn put_blob(&self, id: &BlobId, bytes: &[u8]) -> io::Result<()> {
        if BlobId(Sha256::digest(bytes).into()) != *id {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                format!("blob {id} doesn't match its hash"),
            ));
        }
        if self.has_blob(id) {
            return Ok(());
        }
        write_new(&self.dir, &blob_rel(id), bytes, 0o444)
    }

    /// The manifest kept beside a version this mirror wrote.
    #[must_use]
    pub fn manifest(&self, slug: &SiteSlug, v: VersionNo) -> Option<VersionManifest> {
        let text = self.dir.read(manifest_rel(slug, v)).ok()?;
        serde_json::from_slice::<VersionManifest>(&text)
            .ok()
            .filter(|m| m.site == *slug && m.version == v)
    }

    /// The version's folder is in place (written whole, then renamed in).
    #[must_use]
    pub fn has_version(&self, slug: &SiteSlug, v: VersionNo) -> bool {
        self.dir.is_dir(version_dir(slug, v))
    }

    /// Makes the mirror hold exactly `wants` (most important first: once the unique blobs
    /// pass `max_bytes`, the rest are left out). Every version wanted needs its manifest in
    /// `manifests` (or already in the mirror) and its blobs already put. Files of the
    /// owner's in a version that goes are moved under `keep` first.
    ///
    /// # Errors
    /// A blob is missing, or the disk refused a change; what was done stays done.
    pub fn apply(
        &self,
        wants: &[Want],
        manifests: &BTreeMap<(SiteSlug, VersionNo), VersionManifest>,
        max_bytes: u64,
        keep: &Path,
    ) -> io::Result<Applied> {
        let mut out = Applied::default();
        let mut seen = BTreeSet::new();
        let mut used = 0u64;
        let mut kept_wants: Vec<&Want> = Vec::new();
        for w in wants {
            let mut add = 0u64;
            let mut fresh = Vec::new();
            for v in w.versions() {
                let m = manifests
                    .get(&(w.slug.clone(), v))
                    .cloned()
                    .or_else(|| self.manifest(&w.slug, v))
                    .ok_or_else(|| io::Error::other(format!("no manifest for {}--v{v}", w.slug)))?;
                for f in m.files.values() {
                    if !seen.contains(&f.blob) && !fresh.contains(&f.blob) {
                        fresh.push(f.blob);
                        add = add.saturating_add(f.size);
                    }
                }
            }
            if used.saturating_add(add) > max_bytes {
                out.over_cap.push(w.slug.clone());
                continue;
            }
            used = used.saturating_add(add);
            seen.extend(fresh);
            kept_wants.push(w);
        }
        for w in &kept_wants {
            for v in w.versions() {
                if self.has_version(&w.slug, v) {
                    continue;
                }
                let m = manifests
                    .get(&(w.slug.clone(), v))
                    .cloned()
                    .or_else(|| self.manifest(&w.slug, v))
                    .ok_or_else(|| io::Error::other("a manifest went missing"))?;
                self.write_version(&m)?;
                out.added.push(format!("{}--v{v}", w.slug));
            }
            for (name, v) in LINKS.iter().zip([w.live, w.preview]) {
                self.point(&w.slug, name, v)?;
            }
        }
        let wanted: BTreeMap<&SiteSlug, &Want> = kept_wants.iter().map(|w| (&w.slug, *w)).collect();
        self.remove_unwanted(&wanted, keep, &mut out)?;
        out.blobs_freed = self.gc()?;
        Ok(out)
    }

    /// Writes a version's folder under a temporary name, then renames it in.
    fn write_version(&self, m: &VersionManifest) -> io::Result<()> {
        let slug = &m.site;
        if !self.dir.is_dir(slug.as_str()) {
            self.dir.create_dir(slug.as_str())?;
        }
        let tmp = format!("{slug}/.v{}.tmp", m.version);
        if self.dir.symlink_metadata(&tmp).is_ok() {
            remove_tree(&self.dir, &tmp)?;
        }
        self.dir.create_dir(&tmp)?;
        for f in m.files.values() {
            let rel = format!("{tmp}/{}", f.path);
            if let Some(parent) = Path::new(&rel).parent() {
                self.dir.create_dir_all(parent)?;
            }
            let blob = blob_rel(&f.blob);
            if !self.dir.is_file(&blob) {
                return Err(io::Error::new(
                    io::ErrorKind::NotFound,
                    format!("blob {} for {} is missing", f.blob, f.path),
                ));
            }
            // The manifest's size is the one later passes check the file by.
            if self.dir.metadata(&blob)?.len() != f.size {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    format!("{} isn't the size its manifest says", f.path),
                ));
            }
            if self.dir.hard_link(&blob, &self.dir, &rel).is_err() {
                let bytes = self.dir.read(&blob)?;
                write_new(&self.dir, &rel, &bytes, 0o444)?;
            }
        }
        let text = serde_json::to_vec_pretty(m).map_err(io::Error::other)?;
        write_new(&self.dir, &manifest_rel(slug, m.version), &text, 0o444)?;
        // Rename while the staging folder is still writable (macOS APFS refuses renaming a
        // 0555 directory with EACCES), then seal every folder in the finished version to 0555.
        let dst = version_dir(slug, m.version);
        self.dir.rename(&tmp, &self.dir, &dst)?;
        seal(&self.dir, &dst)
    }

    /// Points `<slug>/<name>` at `v<n>`, or removes it for no version.
    fn point(&self, slug: &SiteSlug, name: &str, v: Option<VersionNo>) -> io::Result<()> {
        let link = format!("{slug}/{name}");
        let current = self.dir.read_link_contents(&link).ok();
        match v {
            None => {
                if self.dir.symlink_metadata(&link).is_ok() {
                    self.dir.remove_file(&link)?;
                }
                Ok(())
            }
            Some(v) => {
                let target = PathBuf::from(format!("v{v}"));
                if current.as_deref() == Some(target.as_path()) {
                    return Ok(());
                }
                let tmp = format!("{slug}/.{name}.tmp");
                let _ = self.dir.remove_file(&tmp);
                self.dir.symlink_contents(&target, &tmp)?;
                self.dir.rename(&tmp, &self.dir, &link)
            }
        }
    }

    /// Removes versions and artifacts no longer wanted, keeping the owner's files first.
    fn remove_unwanted(
        &self,
        wanted: &BTreeMap<&SiteSlug, &Want>,
        keep: &Path,
        out: &mut Applied,
    ) -> io::Result<()> {
        for entry in self.dir.entries()? {
            let entry = entry?;
            let name = entry.file_name().to_string_lossy().into_owned();
            let Ok(slug) = SiteSlug::new(&name) else {
                continue;
            };
            if !entry.file_type()?.is_dir() {
                continue;
            }
            let want = wanted.get(&slug);
            for e in self.dir.read_dir(&name)? {
                let e = e?;
                let child = e.file_name().to_string_lossy().into_owned();
                let version = child
                    .strip_prefix('v')
                    .and_then(|n| n.parse::<u32>().ok())
                    .and_then(VersionNo::new);
                let Some(v) = version.filter(|_| e.file_type().is_ok_and(|t| t.is_dir())) else {
                    continue;
                };
                if want.is_some_and(|w| w.versions().any(|x| x == v)) {
                    continue;
                }
                self.keep_owners(&slug, v, keep, out)?;
                remove_tree(&self.dir, &version_dir(&slug, v))?;
                let _ = self.dir.remove_file(manifest_rel(&slug, v));
                out.removed.push(format!("{slug}--v{v}"));
            }
            if want.is_none() {
                for l in LINKS {
                    let _ = self.dir.remove_file(format!("{slug}/{l}"));
                }
                // Only Mixtape's own leftovers: anything else of the owner's keeps the folder.
                for e in self.dir.read_dir(&name)?.flatten() {
                    let n = e.file_name().to_string_lossy().into_owned();
                    let ext = Path::new(&n).extension().and_then(|x| x.to_str());
                    if n.starts_with(".v") && matches!(ext, Some("json" | "tmp")) {
                        let rel = format!("{name}/{n}");
                        if e.file_type().is_ok_and(|t| t.is_dir()) {
                            remove_tree(&self.dir, &rel)?;
                        } else {
                            self.dir.remove_file(&rel)?;
                        }
                    }
                }
                let _ = self.dir.remove_dir(&name);
            }
        }
        Ok(())
    }

    /// Moves every file in `<slug>/v<n>` that isn't the version's own blob under `keep`.
    fn keep_owners(
        &self,
        slug: &SiteSlug,
        v: VersionNo,
        keep: &Path,
        out: &mut Applied,
    ) -> io::Result<()> {
        let files = self
            .manifest(slug, v)
            .map_or_else(BTreeMap::new, |m| m.files);
        let root = version_dir(slug, v);
        let mut stack = vec![String::new()];
        while let Some(rel) = stack.pop() {
            let here = if rel.is_empty() {
                root.clone()
            } else {
                format!("{root}/{rel}")
            };
            for e in self.dir.read_dir(&here)? {
                let e = e?;
                let name = e.file_name().to_string_lossy().into_owned();
                let child = if rel.is_empty() {
                    name
                } else {
                    format!("{rel}/{name}")
                };
                let ft = e.file_type()?;
                if ft.is_dir() {
                    stack.push(child);
                    continue;
                }
                let at = format!("{root}/{child}");
                let entry = files
                    .iter()
                    .find(|(p, _)| p.as_str() == child)
                    .map(|(_, f)| f);
                // Read in full: a blob edited in place keeps its inode but not its bytes.
                let ours =
                    ft.is_file() && entry.is_some_and(|f| self.hashes_to(&at, &f.blob, f.size));
                if !ours {
                    let shared = entry.filter(|f| self.same_inode(&at, &f.blob));
                    let to = keep.join(slug.as_str()).join(format!("v{v}")).join(&child);
                    self.move_out(&at, &to)?;
                    out.kept.push(to);
                    // The blob itself was changed: it goes, and is fetched again when needed.
                    if let Some(f) = shared {
                        let _ = self.dir.remove_file(blob_rel(&f.blob));
                    }
                }
            }
        }
        Ok(())
    }

    /// The file is a link to the blob itself (the same inode).
    fn same_inode(&self, rel: &str, id: &BlobId) -> bool {
        match (
            self.dir.symlink_metadata(rel),
            self.dir.symlink_metadata(blob_rel(id)),
        ) {
            (Ok(a), Ok(b)) => a.dev() == b.dev() && a.ino() == b.ino(),
            _ => false,
        }
    }

    fn hashes_to(&self, rel: &str, id: &BlobId, size: u64) -> bool {
        let Ok(mut f) = self.dir.open(rel) else {
            return false;
        };
        if f.metadata().map(|m| m.len()).ok() != Some(size) {
            return false;
        }
        let mut h = Sha256::new();
        let mut buf = vec![0u8; 64 * 1024];
        loop {
            match f.read(&mut buf) {
                Ok(0) => break,
                Ok(n) => h.update(&buf[..n]),
                Err(_) => return false,
            }
        }
        BlobId(h.finalize().into()) == *id
    }

    /// Moves a file out of the mirror to `to` (an ordinary path), by copy when it can't be
    /// renamed there.
    fn move_out(&self, rel: &str, to: &Path) -> io::Result<()> {
        let parent = to.parent().unwrap_or(to);
        std::fs::create_dir_all(parent)?;
        let dest = Dir::open_ambient_dir(parent, ambient_authority())?;
        let name = to
            .file_name()
            .ok_or_else(|| io::Error::other("no file name"))?;
        // The folder it sits in is sealed (0555) and goes next.
        if let Some(p) = Path::new(rel).parent() {
            self.dir.set_permissions(p, Permissions::from_mode(0o700))?;
        }
        if self.dir.rename(rel, &dest, name).is_ok() {
            return Ok(());
        }
        let meta = self.dir.symlink_metadata(rel)?;
        if meta.is_symlink() {
            let target = self.dir.read_link_contents(rel)?;
            std::os::unix::fs::symlink(target, to)?;
        } else {
            self.dir.copy(rel, &dest, name)?;
        }
        self.dir.remove_file(rel)
    }

    /// Removes blobs only `.blobs` links to, and temp files a crash left there.
    fn gc(&self) -> io::Result<usize> {
        let mut freed = 0;
        for e in self.dir.read_dir(BLOBS)? {
            let e = e?;
            let name = e.file_name().to_string_lossy().into_owned();
            let rel = format!("{BLOBS}/{name}");
            if name.starts_with('.') {
                let _ = self.dir.remove_file(&rel);
                continue;
            }
            if self.dir.symlink_metadata(&rel)?.nlink() <= 1 {
                self.dir.remove_file(&rel)?;
                freed += 1;
            }
        }
        Ok(freed)
    }
}

/// Writes a file whole under a temporary name, then renames it in, with `mode`.
fn write_new(dir: &Dir, rel: &str, bytes: &[u8], mode: u32) -> io::Result<()> {
    let path = Path::new(rel);
    let parent = path.parent().unwrap_or_else(|| Path::new(""));
    let name = path
        .file_name()
        .ok_or_else(|| io::Error::other("no file name"))?;
    let tmp = parent.join(format!(
        ".{}.tmp-{}",
        name.to_string_lossy(),
        std::process::id()
    ));
    let _ = dir.remove_file(&tmp);
    let mut opts = OpenOptions::new();
    opts.write(true).create_new(true);
    let result = (|| {
        let mut f = dir.open_with(&tmp, &opts)?;
        f.write_all(bytes)?;
        f.set_permissions(Permissions::from_mode(mode))?;
        f.sync_all()?;
        dir.rename(&tmp, dir, path)
    })();
    if result.is_err() {
        let _ = dir.remove_file(&tmp);
    }
    result
}

/// Makes every folder under `rel` (and `rel`) read-only: 0555, deepest first.
fn seal(dir: &Dir, rel: &str) -> io::Result<()> {
    for e in dir.read_dir(rel)? {
        let e = e?;
        if e.file_type()?.is_dir() {
            seal(dir, &format!("{rel}/{}", e.file_name().to_string_lossy()))?;
        }
    }
    dir.set_permissions(rel, Permissions::from_mode(0o555))
}

/// Removes a folder and everything in it, opening sealed folders first.
fn remove_tree(dir: &Dir, rel: &str) -> io::Result<()> {
    if dir.symlink_metadata(rel)?.is_dir() {
        dir.set_permissions(rel, Permissions::from_mode(0o700))?;
        for e in dir.read_dir(rel)? {
            let e = e?;
            let child = format!("{rel}/{}", e.file_name().to_string_lossy());
            if e.file_type()?.is_dir() {
                remove_tree(dir, &child)?;
            } else {
                dir.remove_file(&child)?;
            }
        }
        dir.remove_dir(rel)
    } else {
        dir.remove_file(rel)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use mixtape_core::artifacts::{FileEntry, FilePath, Publisher};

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
                            blob: BlobId(Sha256::digest(b).into()),
                            size: b.len() as u64,
                            mime: "text/html".into(),
                        },
                    )
                })
                .collect(),
            config: mixtape_core::artifacts::SiteConfig::default(),
            message: String::new(),
            by: Publisher::Owner,
            at: 0,
            total_bytes: 0,
            new_bytes: 0,
        }
    }

    #[test]
    fn a_bad_blob_is_refused() {
        let tmp = tempfile::tempdir().unwrap();
        let m = Mirror::open(&tmp.path().join("a")).unwrap();
        let id = BlobId(Sha256::digest(b"right").into());
        assert!(m.put_blob(&id, b"wrong").is_err());
        assert!(!m.has_blob(&id));
        m.put_blob(&id, b"right").unwrap();
        assert!(m.has_blob(&id));
    }

    #[test]
    fn the_cap_leaves_the_least_important_out() {
        let tmp = tempfile::tempdir().unwrap();
        let m = Mirror::open(&tmp.path().join("a")).unwrap();
        let one = manifest("one", 1, &[("index.html", b"0123456789")]);
        let two = manifest("two", 1, &[("index.html", b"abcdefghij")]);
        for b in [&b"0123456789"[..], b"abcdefghij"] {
            m.put_blob(&BlobId(Sha256::digest(b).into()), b).unwrap();
        }
        let mut all = BTreeMap::new();
        for x in [&one, &two] {
            all.insert((x.site.clone(), x.version), x.clone());
        }
        let wants = [
            Want {
                slug: one.site.clone(),
                live: Some(one.version),
                preview: None,
            },
            Want {
                slug: two.site.clone(),
                live: Some(two.version),
                preview: None,
            },
        ];
        let done = m.apply(&wants, &all, 15, &tmp.path().join("keep")).unwrap();
        assert_eq!(done.over_cap, vec![two.site.clone()]);
        assert!(m.has_version(&one.site, one.version));
        assert!(!m.has_version(&two.site, two.version));
        assert_eq!(done.blobs_freed, 1, "the left-out blob goes");
    }

    #[test]
    fn sizes_that_lie_or_overflow_are_refused() {
        let tmp = tempfile::tempdir().unwrap();
        let m = Mirror::open(&tmp.path().join("a")).unwrap();
        let want = |x: &VersionManifest| Want {
            slug: x.site.clone(),
            live: Some(x.version),
            preview: None,
        };
        let put = |b: &[u8]| m.put_blob(&BlobId(Sha256::digest(b).into()), b).unwrap();
        // A manifest that claims a size its blob isn't: no version is written.
        let mut lying = manifest("lying", 1, &[("index.html", b"short")]);
        put(b"short");
        lying.files.values_mut().for_each(|f| f.size = 3);
        let all = BTreeMap::from([((lying.site.clone(), lying.version), lying.clone())]);
        let e = m
            .apply(&[want(&lying)], &all, u64::MAX, &tmp.path().join("keep"))
            .unwrap_err();
        assert!(e.to_string().contains("isn't the size"), "{e}");
        assert!(!m.has_version(&lying.site, lying.version));
        // Sizes that would overflow a sum are over any cap, not wrapped round to small.
        let mut huge = manifest("huge", 1, &[("a.html", b"a"), ("b.html", b"b")]);
        huge.files.values_mut().for_each(|f| f.size = u64::MAX);
        let small = manifest("small", 1, &[("index.html", b"s")]);
        put(b"s");
        let all = BTreeMap::from([
            ((huge.site.clone(), huge.version), huge.clone()),
            ((small.site.clone(), small.version), small.clone()),
        ]);
        let done = m
            .apply(
                &[want(&huge), want(&small)],
                &all,
                1000,
                &tmp.path().join("keep"),
            )
            .unwrap();
        assert_eq!(done.over_cap, vec![huge.site.clone()]);
        assert!(m.has_version(&small.site, small.version));
    }
}
