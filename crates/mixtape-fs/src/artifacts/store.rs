//! The artifact store on disk, under `<state>/artifacts/` (0700):
//!
//! ```text
//! generation            a number bumped by every change
//! grant.key             0600, signs share links' path grants
//! blobs/ab/<64 hex>     0444, content-addressed file bytes
//! sites/<slug>/artifact.json
//! sites/<slug>/v/<n>.json      one per version, written with create_new: never replaced
//! sites/<slug>/comments.json
//! sites/<slug>/shares.json
//! domains.json
//! trash/<slug>@<unix>/  a deleted artifact, kept 30 days
//! tmp/                  blobs being written
//! ```
//!
//! One mutex orders every write; reads take no lock, since every file is replaced whole
//! by a rename. Publishes in progress (drafts) live in memory: at most 8, for an hour.

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::io::{self, Read, Write as _};
use std::os::unix::fs::{DirBuilderExt as _, MetadataExt as _};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Mutex, MutexGuard};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use cap_std::ambient_authority;
use cap_std::fs::{Dir, OpenOptions, Permissions, PermissionsExt as _};
use mixtape_core::artifacts::policy::{self, Action, Effective};
use mixtape_core::artifacts::port::{ArtifactStore, GcReport, StoreError};
use mixtape_core::artifacts::wire::{
    NewComment, PublishFinish, PublishStart, PublishStarted, Published,
};
use mixtape_core::artifacts::{
    Artifact, BlobId, Comment, Domain, DomainTarget, FileEntry, FilePath, FileSet, Publisher,
    ShareLink, SiteConfig, SiteSlug, Target, VersionManifest, VersionNo, Visibility, limits, mime,
};
use serde::Serialize;
use serde::de::DeserializeOwned;
use sha2::{Digest as _, Sha256};

use crate::atomic::persist_stream;

const MAX_DRAFTS: usize = 8;
const DRAFT_TTL: Duration = Duration::from_hours(1);
/// Deleted artifacts are kept this long.
pub const TRASH_SECS: u64 = 30 * 86_400;
/// Orphan blobs younger than this are left alone: a publish may still name them.
const ORPHAN_GRACE: Duration = Duration::from_hours(1);
/// Share links one artifact may hold.
const MAX_SHARES: usize = 100;

struct Draft {
    by: Publisher,
    slug: SiteSlug,
    title: Option<String>,
    description: Option<String>,
    files: FileSet,
    config: SiteConfig,
    message: String,
    target: Target,
    warnings: Vec<String>,
    made: Instant,
}

/// [`ArtifactStore`] over a folder.
pub struct FsArtifactStore {
    root: PathBuf,
    dir: Dir,
    quota: u64,
    write: Mutex<()>,
    drafts: Mutex<HashMap<String, Draft>>,
    generation: AtomicU64,
    usage: AtomicU64,
    grant_key: [u8; 32],
    counter: AtomicU64,
}

impl std::fmt::Debug for FsArtifactStore {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("FsArtifactStore")
            .field("root", &self.root)
            .field("quota", &self.quota)
            .finish_non_exhaustive()
    }
}

fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

fn io_err(e: &io::Error) -> StoreError {
    StoreError::Io(e.to_string())
}

fn invalid(msg: impl Into<String>) -> StoreError {
    StoreError::Invalid(msg.into())
}

fn blob_rel(id: &BlobId) -> String {
    let hex = id.hex();
    format!("blobs/{}/{hex}", &hex[..2])
}

fn hex(bytes: &[u8]) -> String {
    use std::fmt::Write as _;
    bytes.iter().fold(String::new(), |mut s, b| {
        let _ = write!(s, "{b:02x}");
        s
    })
}

impl FsArtifactStore {
    /// Opens (or makes) the store at `root`. `new_key` becomes `grant.key` when there is
    /// none yet (the caller passes fresh randomness; this crate has none of its own).
    ///
    /// # Errors
    /// The folder can't be made or read.
    pub fn open(root: &Path, quota: u64, new_key: [u8; 32]) -> io::Result<Self> {
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(root)?;
        std::fs::set_permissions(root, std::os::unix::fs::PermissionsExt::from_mode(0o700))?;
        let dir = Dir::open_ambient_dir(root, ambient_authority())?;
        for d in ["blobs", "sites", "trash", "tmp"] {
            dir.create_dir_all(d)?;
        }
        // Temp files a crash left behind.
        if let Ok(entries) = dir.read_dir("tmp") {
            for e in entries.flatten() {
                let _ = dir.remove_file(Path::new("tmp").join(e.file_name()));
            }
        }
        let grant_key = match dir.read("grant.key") {
            Ok(k) if k.len() == 32 => {
                let mut a = [0u8; 32];
                a.copy_from_slice(&k);
                a
            }
            _ => {
                write_file(&dir, "grant.key", &new_key, 0o600)?;
                new_key
            }
        };
        let generation = dir
            .read_to_string("generation")
            .ok()
            .and_then(|s| s.trim().parse().ok())
            .unwrap_or(0);
        let store = Self {
            root: root.to_path_buf(),
            dir,
            quota,
            write: Mutex::new(()),
            drafts: Mutex::new(HashMap::new()),
            generation: AtomicU64::new(generation),
            usage: AtomicU64::new(0),
            grant_key,
            counter: AtomicU64::new(0),
        };
        store.usage.store(store.blob_bytes(), Ordering::Relaxed);
        Ok(store)
    }

    fn lock(&self) -> MutexGuard<'_, ()> {
        self.write
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    fn bump(&self) {
        let g = self.generation.fetch_add(1, Ordering::SeqCst) + 1;
        let _ = write_file(&self.dir, "generation", g.to_string().as_bytes(), 0o600);
    }

    /// A fresh id: unguessable enough for drafts and comments (the grant key is secret).
    fn fresh_id(&self, prefix: &str) -> String {
        let n = self.counter.fetch_add(1, Ordering::Relaxed);
        let mut h = Sha256::new();
        h.update(self.grant_key);
        h.update(n.to_le_bytes());
        h.update(
            SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .map_or(0, |d| d.as_nanos())
                .to_le_bytes(),
        );
        let d: [u8; 32] = h.finalize().into();
        format!("{prefix}{}", hex(&d[..12]))
    }

    fn read_json<T: DeserializeOwned>(&self, rel: &str) -> Result<Option<T>, StoreError> {
        match self.dir.read(rel) {
            Ok(bytes) => serde_json::from_slice(&bytes)
                .map(Some)
                .map_err(|e| StoreError::Io(format!("{rel}: {e}"))),
            Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(None),
            Err(e) => Err(io_err(&e)),
        }
    }

    fn write_json<T: Serialize>(&self, rel: &str, v: &T) -> Result<(), StoreError> {
        let bytes = serde_json::to_vec_pretty(v).map_err(|e| StoreError::Io(e.to_string()))?;
        write_file(&self.dir, rel, &bytes, 0o600).map_err(|e| io_err(&e))
    }

    fn site_rel(slug: &SiteSlug) -> String {
        format!("sites/{slug}")
    }

    fn live_shares(&self, slug: &SiteSlug) -> Result<usize, StoreError> {
        let t = now();
        Ok(self.shares(slug)?.iter().filter(|s| s.live(t)).count())
    }

    /// The artifact by this name, or, when there is none, the newest one by this name in
    /// Recently deleted (marked deleted, so [`policy::may`] refuses a publish over it until
    /// it is restored or purged).
    fn current(&self, slug: &SiteSlug) -> Result<Option<Artifact>, StoreError> {
        if let Some(a) = self.get(slug)? {
            return Ok(Some(a));
        }
        let newest = self
            .trash_entries()
            .into_iter()
            .filter(|(_, s, _)| s == slug)
            .max_by_key(|(_, _, at)| *at);
        let Some((dir, _, at)) = newest else {
            return Ok(None);
        };
        Ok(self
            .read_json::<Artifact>(&format!("trash/{dir}/artifact.json"))?
            .map(|mut a| {
                a.deleted_at.get_or_insert(at);
                a
            }))
    }

    fn must_get(&self, slug: &SiteSlug) -> Result<Artifact, StoreError> {
        self.get(slug)?.ok_or(StoreError::NotFound)
    }

    fn save_artifact(&self, a: &Artifact) -> Result<(), StoreError> {
        self.write_json(&format!("{}/artifact.json", Self::site_rel(&a.slug)), a)
    }

    /// Bytes of every blob on disk.
    fn blob_bytes(&self) -> u64 {
        let mut total = 0;
        self.each_blob(|_, size, _| total += size);
        total
    }

    fn each_blob(&self, mut f: impl FnMut(&str, u64, Option<SystemTime>)) {
        let Ok(fans) = self.dir.read_dir("blobs") else {
            return;
        };
        for fan in fans.flatten() {
            let fan_name = fan.file_name().to_string_lossy().into_owned();
            let Ok(files) = self.dir.read_dir(format!("blobs/{fan_name}")) else {
                continue;
            };
            for file in files.flatten() {
                let Ok(meta) = file.metadata() else { continue };
                let name = file.file_name().to_string_lossy().into_owned();
                let modified = meta
                    .modified()
                    .ok()
                    .map(cap_std::time::SystemTime::into_std);
                f(&format!("blobs/{fan_name}/{name}"), meta.len(), modified);
            }
        }
    }

    /// Every manifest's blobs, live sites and trash both.
    fn referenced(&self) -> Result<BTreeMap<BlobId, u64>, StoreError> {
        let mut out = BTreeMap::new();
        for base in ["sites", "trash"] {
            let Ok(sites) = self.dir.read_dir(base) else {
                continue;
            };
            for site in sites.flatten() {
                let name = site.file_name().to_string_lossy().into_owned();
                let vdir = format!("{base}/{name}/v");
                let Ok(versions) = self.dir.read_dir(&vdir) else {
                    continue;
                };
                for v in versions.flatten() {
                    let vname = v.file_name().to_string_lossy().into_owned();
                    if !Path::new(&vname)
                        .extension()
                        .is_some_and(|e| e.eq_ignore_ascii_case("json"))
                    {
                        continue;
                    }
                    if let Some(m) =
                        self.read_json::<VersionManifest>(&format!("{vdir}/{vname}"))?
                    {
                        for f in m.files.values() {
                            out.insert(f.blob, f.size);
                        }
                    }
                }
            }
        }
        Ok(out)
    }

    fn trash_entries(&self) -> Vec<(String, SiteSlug, u64)> {
        let Ok(entries) = self.dir.read_dir("trash") else {
            return Vec::new();
        };
        entries
            .flatten()
            .filter_map(|e| {
                let name = e.file_name().to_string_lossy().into_owned();
                let (slug, at) = name.split_once('@')?;
                Some((name.clone(), SiteSlug::new(slug).ok()?, at.parse().ok()?))
            })
            .collect()
    }

    /// Refuses a version holding a secret, naming the first file and line. Every file is
    /// read whole, whatever its name, type or size (`.env`, `.pem`, a script, a bundle, a
    /// file with no extension, an image), and judged by [`secret_line`]. A file is at most
    /// [`limits::MAX_FILE_BYTES`], and one is in memory at a time.
    fn scan_secrets(&self, files: &FileSet) -> Result<(), StoreError> {
        let mut seen = BTreeSet::new();
        for f in files.map().values() {
            if !seen.insert(f.blob) {
                continue;
            }
            let mut bytes = Vec::new();
            self.open_blob(&f.blob)?
                .take(f.size.min(limits::MAX_FILE_BYTES))
                .read_to_end(&mut bytes)
                .map_err(|e| io_err(&e))?;
            if let Some(line) = secret_line(&bytes) {
                return Err(StoreError::Secret {
                    path: f.path.to_string(),
                    line,
                });
            }
        }
        Ok(())
    }

    fn prune_drafts(drafts: &mut HashMap<String, Draft>) {
        drafts.retain(|_, d| d.made.elapsed() < DRAFT_TTL);
        while drafts.len() >= MAX_DRAFTS {
            let oldest = drafts
                .iter()
                .min_by_key(|(_, d)| d.made)
                .map(|(k, _)| k.clone());
            match oldest {
                Some(k) => drafts.remove(&k),
                None => break,
            };
        }
    }

    fn shares_rel(slug: &SiteSlug) -> String {
        format!("sites/{slug}/shares.json")
    }

    fn comments_rel(slug: &SiteSlug) -> String {
        format!("sites/{slug}/comments.json")
    }
}

/// Writes `bytes` to `rel` inside `dir` through a temp file and a rename.
/// Printable runs shorter than this, in a binary file, aren't read: a key is longer, and
/// short runs in compressed bytes would read as `pw=…` by chance.
const BINARY_RUN: usize = 16;

/// The first line of a file that holds a secret. Text (UTF-8 without a NUL) is read as
/// it is. Anything else is read the way `strings` reads it: each run of printable ASCII at
/// least [`BINARY_RUN`] long is a line of its own, so a key inside an image, a font or a
/// database is still found, and the line named is the one the run starts on.
fn secret_line(bytes: &[u8]) -> Option<usize> {
    use mixtape_core::catalog::secret::secret_lines;
    if !bytes.contains(&0)
        && let Ok(text) = std::str::from_utf8(bytes)
    {
        return secret_lines(text).first().copied();
    }
    let mut runs = String::new();
    let mut starts = Vec::new();
    let (mut line, mut run_line, mut run_start) = (1, 1, None);
    for (i, &b) in bytes.iter().chain(std::iter::once(&b'\n')).enumerate() {
        if b == b'\t' || (0x20..0x7f).contains(&b) {
            if run_start.is_none() {
                run_start = Some(i);
                run_line = line;
            }
            continue;
        }
        if let Some(start) = run_start.take()
            && i - start >= BINARY_RUN
        {
            // Printable ASCII is UTF-8.
            runs.push_str(std::str::from_utf8(&bytes[start..i]).unwrap_or_default());
            runs.push('\n');
            starts.push(run_line);
        }
        if b == b'\n' {
            line += 1;
        }
    }
    secret_lines(&runs)
        .first()
        .and_then(|n| starts.get(n - 1).copied())
}

fn write_file(dir: &Dir, rel: &str, bytes: &[u8], mode: u32) -> io::Result<()> {
    let path = Path::new(rel);
    let parent = path.parent().unwrap_or_else(|| Path::new(""));
    let name = path
        .file_name()
        .ok_or_else(|| io::Error::other("no file name"))?;
    let tmp = parent.join(format!(
        ".{}.mixtape-{}-{}",
        name.to_string_lossy(),
        std::process::id(),
        TMP.fetch_add(1, Ordering::Relaxed)
    ));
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

static TMP: AtomicU64 = AtomicU64::new(0);

/// Checks a title or description: plain text of at most `max` characters.
fn clean_text(s: &str, max: usize, what: &str) -> Result<String, StoreError> {
    let s = s.trim();
    if s.chars().count() > max {
        return Err(invalid(format!("The {what} is at most {max} characters.")));
    }
    if s.chars().any(|c| c.is_control() && c != '\n' && c != '\t') {
        return Err(invalid(format!("The {what} has control characters.")));
    }
    Ok(s.to_owned())
}

impl ArtifactStore for FsArtifactStore {
    fn list(&self, deleted: bool) -> Result<Vec<Artifact>, StoreError> {
        let mut out = Vec::new();
        if let Ok(sites) = self.dir.read_dir("sites") {
            for s in sites.flatten() {
                let name = s.file_name().to_string_lossy().into_owned();
                if let Some(a) =
                    self.read_json::<Artifact>(&format!("sites/{name}/artifact.json"))?
                {
                    out.push(a);
                }
            }
        }
        if deleted {
            for (dir, _, _) in self.trash_entries() {
                if let Some(a) =
                    self.read_json::<Artifact>(&format!("trash/{dir}/artifact.json"))?
                {
                    out.push(a);
                }
            }
        }
        out.sort_by(|a, b| b.updated_at.cmp(&a.updated_at).then(a.slug.cmp(&b.slug)));
        Ok(out)
    }

    fn get(&self, slug: &SiteSlug) -> Result<Option<Artifact>, StoreError> {
        self.read_json(&format!("{}/artifact.json", Self::site_rel(slug)))
    }

    fn manifest(
        &self,
        slug: &SiteSlug,
        v: VersionNo,
    ) -> Result<Option<VersionManifest>, StoreError> {
        self.read_json(&format!("{}/v/{v}.json", Self::site_rel(slug)))
    }

    fn open_blob(&self, id: &BlobId) -> Result<Box<dyn Read + Send>, StoreError> {
        match self.dir.open(blob_rel(id)) {
            Ok(f) => Ok(Box::new(f.into_std())),
            Err(e) if e.kind() == io::ErrorKind::NotFound => Err(StoreError::NotFound),
            Err(e) => Err(io_err(&e)),
        }
    }

    fn generation(&self) -> u64 {
        self.generation.load(Ordering::SeqCst)
    }

    fn grant_key(&self) -> [u8; 32] {
        self.grant_key
    }

    fn usage_bytes(&self) -> u64 {
        self.usage.load(Ordering::Relaxed)
    }

    fn quota_bytes(&self) -> u64 {
        self.quota
    }

    fn missing(&self, blobs: &[BlobId]) -> Vec<BlobId> {
        let mut seen = BTreeSet::new();
        blobs
            .iter()
            .filter(|b| seen.insert(**b))
            .filter(|b| self.dir.metadata(blob_rel(b)).is_err())
            .copied()
            .collect()
    }

    fn put_blob(
        &self,
        by: &Publisher,
        expected: Option<&BlobId>,
        max: u64,
        data: &mut dyn Read,
    ) -> Result<BlobId, StoreError> {
        policy::may(by, Action::Publish(Target::Live), None, 0)?;
        if self.usage_bytes() > self.quota.saturating_add(limits::MAX_VERSION_BYTES) {
            return Err(StoreError::Quota {
                needed: self.usage_bytes() - self.quota,
                quota: self.quota,
            });
        }
        let max = max.min(limits::MAX_FILE_BYTES);
        let blobs = self.root.join("blobs");
        let expected = expected.copied();
        let mut added = false;
        let persisted = persist_stream(&self.root.join("tmp"), data, max, 0o444, |sha| {
            let id = BlobId(*sha);
            if expected.is_some_and(|e| e != id) {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "the bytes don't match their hash",
                ));
            }
            let hex = id.hex();
            let dest = blobs.join(&hex[..2]).join(&hex);
            if dest.exists() {
                Ok(None)
            } else {
                added = true;
                Ok(Some(dest))
            }
        })
        .map_err(|e| match e.kind() {
            io::ErrorKind::FileTooLarge => invalid(format!(
                "A file is at most {} MB.",
                limits::MAX_FILE_BYTES >> 20
            )),
            io::ErrorKind::InvalidData => invalid(e.to_string()),
            _ => io_err(&e),
        })?;
        if added {
            self.usage.fetch_add(persisted.size, Ordering::Relaxed);
        }
        Ok(BlobId(persisted.sha256))
    }

    fn start(&self, by: &Publisher, req: PublishStart) -> Result<PublishStarted, StoreError> {
        let slug = SiteSlug::new(&req.slug).map_err(|e| invalid(e.0))?;
        let existing = self.current(&slug)?;
        policy::may(
            by,
            Action::Publish(req.target),
            existing.as_ref(),
            self.live_shares(&slug)?,
        )?;
        if req.files.is_empty() {
            return Err(invalid("A version needs at least one file."));
        }
        if req.files.len() > limits::MAX_FILES_PER_VERSION {
            return Err(invalid("A version holds at most 5,000 files."));
        }
        let mut files = FileSet::new();
        for f in &req.files {
            let path = FilePath::new(&f.path).map_err(|e| invalid(e.0))?;
            if f.size > limits::MAX_FILE_BYTES {
                return Err(invalid(format!(
                    "{path} is over {} MB.",
                    limits::MAX_FILE_BYTES >> 20
                )));
            }
            let mime = mime::for_path(path.as_str()).to_owned();
            files
                .insert(FileEntry {
                    path,
                    blob: f.sha256,
                    size: f.size,
                    mime,
                })
                .map_err(|e| invalid(e.0))?;
        }
        if files.total_bytes() > limits::MAX_VERSION_BYTES {
            return Err(invalid(format!(
                "A version is at most {} MB in all.",
                limits::MAX_VERSION_BYTES >> 20
            )));
        }
        let (config, warnings) = req
            .config
            .as_deref()
            .map_or_else(|| (SiteConfig::default(), Vec::new()), super::parse_config);
        let message = clean_text(
            req.message.as_deref().unwrap_or(""),
            limits::MAX_MESSAGE_CHARS,
            "message",
        )?;
        let title = req
            .title
            .as_deref()
            .map(|t| clean_text(t, limits::MAX_TITLE_CHARS, "title"))
            .transpose()?;
        let description = req
            .description
            .as_deref()
            .map(|t| clean_text(t, limits::MAX_DESCRIPTION_CHARS, "description"))
            .transpose()?;
        let blobs: Vec<BlobId> = files.map().values().map(|f| f.blob).collect();
        let missing = self.missing(&blobs);
        let draft = self.fresh_id("d");
        let mut drafts = self
            .drafts
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        Self::prune_drafts(&mut drafts);
        drafts.insert(
            draft.clone(),
            Draft {
                by: by.clone(),
                slug,
                title,
                description,
                files,
                config,
                message,
                target: req.target,
                warnings: warnings.clone(),
                made: Instant::now(),
            },
        );
        Ok(PublishStarted {
            draft,
            missing,
            warnings,
        })
    }

    #[allow(clippy::too_many_lines)] // checks, then one write under the lock
    fn finish(&self, by: &Publisher, req: PublishFinish) -> Result<Published, StoreError> {
        let draft = {
            let mut drafts = self
                .drafts
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            drafts.retain(|_, d| d.made.elapsed() < DRAFT_TTL);
            match drafts.get(&req.draft) {
                Some(d) if d.by == *by => drafts.remove(&req.draft),
                _ => None,
            }
        }
        .ok_or_else(|| invalid("That upload expired or isn't yours; start again."))?;
        let blobs: Vec<BlobId> = draft.files.map().values().map(|f| f.blob).collect();
        if let Some(gone) = self.missing(&blobs).first() {
            let path = draft
                .files
                .map()
                .values()
                .find(|f| f.blob == *gone)
                .map_or_else(String::new, |f| f.path.to_string());
            return Err(invalid(format!("{path} was never uploaded.")));
        }
        // Sizes as stored, never as claimed.
        for f in draft.files.map().values() {
            let real = self
                .dir
                .metadata(blob_rel(&f.blob))
                .map_err(|e| io_err(&e))?
                .len();
            if real != f.size {
                return Err(invalid(format!("{} isn't the size it said.", f.path)));
            }
        }
        // Every actor: secrets never go out on a page.
        self.scan_secrets(&draft.files)?;
        let _guard = self.lock();
        let existing = self.current(&draft.slug)?;
        let target = match policy::may(
            by,
            Action::Publish(draft.target),
            existing.as_ref(),
            self.live_shares(&draft.slug)?,
        )? {
            Effective::Publish(t) => t,
            Effective::Allowed => draft.target,
        };
        let referenced = self.referenced()?;
        let mut seen = BTreeSet::new();
        let new_bytes: u64 = draft
            .files
            .map()
            .values()
            .filter(|f| !referenced.contains_key(&f.blob) && seen.insert(f.blob))
            .map(|f| f.size)
            .sum();
        let used: u64 = referenced.values().sum();
        if used + new_bytes > self.quota {
            return Err(StoreError::Quota {
                needed: used + new_bytes - self.quota,
                quota: self.quota,
            });
        }
        let t = now();
        let mut a = existing.unwrap_or_else(|| Artifact {
            slug: draft.slug.clone(),
            title: draft.slug.to_string(),
            description: String::new(),
            visibility: Visibility::Private,
            live: None,
            preview: None,
            latest: 0,
            created_at: t,
            updated_at: t,
            deleted_at: None,
            public_versions: Vec::new(),
        });
        let n = a
            .latest
            .checked_add(1)
            .and_then(VersionNo::new)
            .ok_or_else(|| invalid("This artifact has too many versions."))?;
        let total_bytes = draft.files.total_bytes();
        let manifest = VersionManifest {
            site: draft.slug.clone(),
            version: n,
            files: draft.files.into_map(),
            config: draft.config,
            message: draft.message,
            by: by.clone(),
            at: t,
            total_bytes,
            new_bytes,
        };
        let site = Self::site_rel(&draft.slug);
        self.dir
            .create_dir_all(format!("{site}/v"))
            .map_err(|e| io_err(&e))?;
        // A version is written once: create_new refuses to replace one.
        let bytes =
            serde_json::to_vec_pretty(&manifest).map_err(|e| StoreError::Io(e.to_string()))?;
        let mut opts = OpenOptions::new();
        opts.write(true).create_new(true);
        let vrel = format!("{site}/v/{n}.json");
        let mut f = self.dir.open_with(&vrel, &opts).map_err(|e| {
            if e.kind() == io::ErrorKind::AlreadyExists {
                StoreError::Conflict(format!("Version {n} already exists."))
            } else {
                io_err(&e)
            }
        })?;
        f.write_all(&bytes)
            .and_then(|()| f.set_permissions(Permissions::from_mode(0o400)))
            .and_then(|()| f.sync_all())
            .map_err(|e| io_err(&e))?;
        a.latest = n.get();
        match target {
            Target::Live => {
                a.went_live(n);
                if a.preview.is_some_and(|p| p <= n) {
                    a.preview = None;
                }
            }
            Target::Preview => a.preview = Some(n),
        }
        if let Some(title) = draft.title.filter(|t| !t.is_empty()) {
            a.title = title;
        } else if a.latest == 1 && !manifest.config.meta.title.is_empty() {
            a.title.clone_from(&manifest.config.meta.title);
        }
        if let Some(d) = draft.description {
            a.description = d;
        }
        a.updated_at = t;
        self.save_artifact(&a)?;
        self.bump();
        Ok(Published {
            slug: a.slug.to_string(),
            version: n,
            target,
            total_bytes,
            new_bytes,
            warnings: draft.warnings,
        })
    }

    fn promote(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        v: VersionNo,
    ) -> Result<Artifact, StoreError> {
        let _guard = self.lock();
        let mut a = self.must_get(slug)?;
        policy::may(by, Action::Promote, Some(&a), self.live_shares(slug)?)?;
        if self.manifest(slug, v)?.is_none() {
            return Err(invalid(format!("There is no version {v}.")));
        }
        a.went_live(v);
        if a.preview == Some(v) {
            a.preview = None;
        }
        a.updated_at = now();
        self.save_artifact(&a)?;
        self.bump();
        Ok(a)
    }

    fn set_visibility(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        vis: Visibility,
    ) -> Result<Artifact, StoreError> {
        let _guard = self.lock();
        let mut a = self.must_get(slug)?;
        policy::may(by, Action::SetVisibility, Some(&a), self.live_shares(slug)?)?;
        a.visibility = vis;
        a.note_public_live();
        a.updated_at = now();
        self.save_artifact(&a)?;
        self.bump();
        Ok(a)
    }

    fn shares(&self, slug: &SiteSlug) -> Result<Vec<ShareLink>, StoreError> {
        Ok(self.read_json(&Self::shares_rel(slug))?.unwrap_or_default())
    }

    fn find_share(
        &self,
        token_hash: &[u8; 32],
    ) -> Result<Option<(SiteSlug, ShareLink)>, StoreError> {
        let t = now();
        for a in self.list(false)? {
            for s in self.shares(&a.slug)? {
                let same = s
                    .token_hash
                    .iter()
                    .zip(token_hash)
                    .fold(0u8, |acc, (x, y)| acc | (x ^ y))
                    == 0;
                if same && s.live(t) {
                    return Ok(Some((a.slug.clone(), s)));
                }
            }
        }
        Ok(None)
    }

    fn create_share(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        link: ShareLink,
    ) -> Result<ShareLink, StoreError> {
        let _guard = self.lock();
        let a = self.must_get(slug)?;
        policy::may(by, Action::Share, Some(&a), self.live_shares(slug)?)?;
        let label = clean_text(&link.label, 100, "label")?;
        if let Some(v) = link.version
            && self.manifest(slug, v)?.is_none()
        {
            return Err(invalid(format!("There is no version {v}.")));
        }
        let mut all = self.shares(slug)?;
        if all.len() >= MAX_SHARES {
            all.retain(|s| s.live(now()));
            if all.len() >= MAX_SHARES {
                return Err(invalid("An artifact holds at most 100 share links."));
            }
        }
        if all.iter().any(|s| s.id == link.id) {
            return Err(StoreError::Conflict("That link id is taken.".into()));
        }
        let link = ShareLink { label, ..link };
        all.push(link.clone());
        self.write_json(&Self::shares_rel(slug), &all)?;
        self.bump();
        Ok(link)
    }

    fn revoke_share(&self, by: &Publisher, slug: &SiteSlug, id: &str) -> Result<(), StoreError> {
        let _guard = self.lock();
        let a = self.must_get(slug)?;
        policy::may(by, Action::Unshare, Some(&a), self.live_shares(slug)?)?;
        let mut all = self.shares(slug)?;
        let s = all
            .iter_mut()
            .find(|s| s.id == id)
            .ok_or(StoreError::NotFound)?;
        s.revoked = true;
        self.write_json(&Self::shares_rel(slug), &all)?;
        self.bump();
        Ok(())
    }

    fn comments(&self, slug: &SiteSlug) -> Result<Vec<Comment>, StoreError> {
        Ok(self
            .read_json(&Self::comments_rel(slug))?
            .unwrap_or_default())
    }

    fn add_comment(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        c: NewComment,
    ) -> Result<Comment, StoreError> {
        let _guard = self.lock();
        let a = self.must_get(slug)?;
        policy::may(by, Action::Comment, Some(&a), self.live_shares(slug)?)?;
        let body = c.body.trim();
        if body.is_empty() {
            return Err(invalid("Write something first."));
        }
        let body = clean_text(body, limits::MAX_COMMENT_CHARS, "comment")?;
        if let Some(line) = mixtape_core::catalog::secret::secret_line(&body) {
            return Err(StoreError::Secret {
                path: "the comment".into(),
                line,
            });
        }
        let m = self
            .manifest(slug, c.version)?
            .ok_or_else(|| invalid(format!("There is no version {}.", c.version)))?;
        let path = match c.path.as_deref().map(str::trim).filter(|p| !p.is_empty()) {
            None => None,
            Some(p) => {
                let fp = FilePath::new(p).map_err(|e| invalid(e.0))?;
                if !m.files.contains_key(&fp) {
                    return Err(invalid(format!("Version {} has no {fp}.", c.version)));
                }
                Some(fp)
            }
        };
        let mut all = self.comments(slug)?;
        if all.len() >= limits::MAX_COMMENTS_PER_ARTIFACT {
            return Err(invalid("This artifact holds as many comments as it can."));
        }
        if let Some(r) = &c.reply_to
            && !all.iter().any(|x| &x.id == r)
        {
            return Err(invalid("That comment isn't there any more."));
        }
        let comment = Comment {
            id: self.fresh_id("c"),
            version: c.version,
            path,
            body,
            by: by.clone(),
            at: now(),
            reply_to: c.reply_to,
            resolved: false,
        };
        all.push(comment.clone());
        self.write_json(&Self::comments_rel(slug), &all)?;
        self.bump();
        Ok(comment)
    }

    fn resolve_comment(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        id: &str,
        resolved: bool,
    ) -> Result<(), StoreError> {
        let _guard = self.lock();
        let a = self.must_get(slug)?;
        policy::may(
            by,
            Action::ResolveComment,
            Some(&a),
            self.live_shares(slug)?,
        )?;
        let mut all = self.comments(slug)?;
        let c = all
            .iter_mut()
            .find(|c| c.id == id)
            .ok_or(StoreError::NotFound)?;
        c.resolved = resolved;
        self.write_json(&Self::comments_rel(slug), &all)?;
        self.bump();
        Ok(())
    }

    fn domains(&self) -> Result<Vec<Domain>, StoreError> {
        Ok(self.read_json("domains.json")?.unwrap_or_default())
    }

    fn upsert_domain(&self, by: &Publisher, d: Domain) -> Result<(), StoreError> {
        let _guard = self.lock();
        domain_policy(by)?;
        d.check().map_err(|e| invalid(e.0))?;
        if let DomainTarget::Artifact(s) = &d.target {
            self.must_get(s)?;
        }
        let mut all = self.domains()?;
        all.retain(|x| x.name != d.name);
        if all.len() >= 200 {
            return Err(invalid("The hub holds at most 200 domains."));
        }
        all.push(d);
        all.sort_by(|a, b| a.name.cmp(&b.name));
        self.write_json("domains.json", &all)?;
        self.bump();
        Ok(())
    }

    fn remove_domain(&self, by: &Publisher, name: &str) -> Result<(), StoreError> {
        let _guard = self.lock();
        domain_policy(by)?;
        let mut all = self.domains()?;
        let before = all.len();
        all.retain(|x| x.name.display() != name);
        if all.len() == before {
            return Err(StoreError::NotFound);
        }
        self.write_json("domains.json", &all)?;
        self.bump();
        Ok(())
    }

    fn attach_domain(
        &self,
        by: &Publisher,
        name: &str,
        target: DomainTarget,
    ) -> Result<(), StoreError> {
        let _guard = self.lock();
        domain_policy(by)?;
        if let DomainTarget::Artifact(s) = &target {
            self.must_get(s)?;
        }
        let mut all = self.domains()?;
        let d = all
            .iter_mut()
            .find(|x| x.name.display() == name)
            .ok_or(StoreError::NotFound)?;
        d.target = target;
        d.check().map_err(|e| invalid(e.0))?;
        self.write_json("domains.json", &all)?;
        self.bump();
        Ok(())
    }

    fn delete(&self, by: &Publisher, slug: &SiteSlug) -> Result<(), StoreError> {
        let _guard = self.lock();
        let mut a = self.must_get(slug)?;
        policy::may(by, Action::Delete, Some(&a), self.live_shares(slug)?)?;
        let t = now();
        a.deleted_at = Some(t);
        self.save_artifact(&a)?;
        let mut dest = format!("trash/{slug}@{t}");
        let mut n = 0;
        while self.dir.metadata(&dest).is_ok() {
            n += 1;
            dest = format!("trash/{slug}@{}", t + n);
        }
        self.dir
            .rename(Self::site_rel(slug), &self.dir, &dest)
            .map_err(|e| io_err(&e))?;
        self.bump();
        Ok(())
    }

    fn restore(&self, by: &Publisher, slug: &SiteSlug) -> Result<(), StoreError> {
        let _guard = self.lock();
        let newest = self
            .trash_entries()
            .into_iter()
            .filter(|(_, s, _)| s == slug)
            .max_by_key(|(_, _, at)| *at)
            .map(|(d, _, _)| d);
        let a = match &newest {
            Some(d) => self.read_json::<Artifact>(&format!("trash/{d}/artifact.json"))?,
            None => None,
        };
        policy::may(by, Action::Restore, a.as_ref(), 0)?;
        let (Some(dir), Some(mut a)) = (newest, a) else {
            return Err(StoreError::NotFound);
        };
        if self.dir.metadata(Self::site_rel(slug)).is_ok() {
            return Err(StoreError::Conflict(format!(
                "{slug} is in use again; delete or rename that one first."
            )));
        }
        a.deleted_at = None;
        a.updated_at = now();
        self.write_json(&format!("trash/{dir}/artifact.json"), &a)?;
        self.dir
            .rename(format!("trash/{dir}"), &self.dir, Self::site_rel(slug))
            .map_err(|e| io_err(&e))?;
        self.bump();
        Ok(())
    }

    fn purge_expired(&self, now: u64) -> Result<usize, StoreError> {
        let _guard = self.lock();
        let mut n = 0;
        for (dir, _, at) in self.trash_entries() {
            if now.saturating_sub(at) > TRASH_SECS {
                remove_tree(&self.dir, &format!("trash/{dir}")).map_err(|e| io_err(&e))?;
                n += 1;
            }
        }
        if n > 0 {
            self.bump();
        }
        Ok(n)
    }

    fn gc(&self) -> Result<GcReport, StoreError> {
        let _guard = self.lock();
        let live = self.referenced()?;
        let in_drafts: BTreeSet<BlobId> = self
            .drafts
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .values()
            .flat_map(|d| d.files.map().values().map(|f| f.blob))
            .collect();
        let cutoff = SystemTime::now()
            .checked_sub(ORPHAN_GRACE)
            .unwrap_or(UNIX_EPOCH);
        let mut doomed = Vec::new();
        self.each_blob(|rel, size, modified| {
            let Some(name) = rel.rsplit('/').next() else {
                return;
            };
            let Ok(id) = BlobId::parse(name) else {
                return;
            };
            let old = modified.is_some_and(|m| m < cutoff);
            if old && !live.contains_key(&id) && !in_drafts.contains(&id) {
                doomed.push((rel.to_owned(), size));
            }
        });
        let mut report = GcReport::default();
        for (rel, size) in doomed {
            if self.dir.remove_file(&rel).is_ok() {
                report.blobs += 1;
                report.bytes += size;
            }
        }
        if report.blobs > 0 {
            self.usage.store(self.blob_bytes(), Ordering::Relaxed);
            self.bump();
        }
        Ok(report)
    }
}

fn domain_policy(by: &Publisher) -> Result<(), StoreError> {
    if by.is_agent() {
        return Err(policy::Refusal::AgentMayNot("manage domains").into());
    }
    Ok(())
}

/// Removes a folder inside `dir` and everything in it, making read-only files and folders
/// writable first.
fn remove_tree(dir: &Dir, rel: &str) -> io::Result<()> {
    if let Ok(entries) = dir.read_dir(rel) {
        for e in entries.flatten() {
            let child = format!("{rel}/{}", e.file_name().to_string_lossy());
            if e.file_type()?.is_dir() {
                remove_tree(dir, &child)?;
            } else {
                dir.remove_file(&child)?;
            }
        }
    }
    dir.remove_dir(rel)
}

/// The mode bits of a file in the store, for tests.
#[doc(hidden)]
#[must_use]
pub fn mode_of(path: &Path) -> u32 {
    std::fs::metadata(path).map_or(0, |m| m.mode() & 0o7777)
}

#[cfg(test)]
#[allow(clippy::many_single_char_names)]
mod tests {
    use mixtape_core::artifacts::wire::WireFile;
    use mixtape_core::artifacts::{DomainName, DomainStatus};

    use super::*;

    fn store(dir: &Path) -> FsArtifactStore {
        FsArtifactStore::open(&dir.join("artifacts"), 1 << 20, [9; 32]).unwrap()
    }

    pub(crate) fn publish(
        s: &FsArtifactStore,
        by: &Publisher,
        slug: &str,
        files: &[(&str, &[u8])],
        target: Target,
    ) -> Result<Published, StoreError> {
        let mut wire = Vec::new();
        for (path, bytes) in files {
            let mut r: &[u8] = bytes;
            let id = s.put_blob(by, None, u64::MAX, &mut r)?;
            wire.push(WireFile {
                path: (*path).to_owned(),
                sha256: id,
                size: bytes.len() as u64,
            });
        }
        let started = s.start(
            by,
            PublishStart {
                slug: slug.into(),
                title: None,
                description: None,
                files: wire,
                config: None,
                message: None,
                target,
            },
        )?;
        assert_eq!(started.missing, Vec::new());
        s.finish(
            by,
            PublishFinish {
                draft: started.draft,
            },
        )
    }

    fn slug(s: &str) -> SiteSlug {
        SiteSlug::new(s).unwrap()
    }

    #[test]
    fn layout_modes_and_immutable_versions() {
        let t = tempfile::tempdir().unwrap();
        let s = store(t.path());
        let root = t.path().join("artifacts");
        assert_eq!(mode_of(&root), 0o700);
        assert_eq!(mode_of(&root.join("grant.key")), 0o600);
        let p = publish(
            &s,
            &Publisher::Owner,
            "site",
            &[("index.html", b"<h1>hi</h1>")],
            Target::Live,
        )
        .unwrap();
        assert_eq!(p.version.get(), 1);
        let a = s.get(&slug("site")).unwrap().unwrap();
        assert_eq!(a.live, VersionNo::new(1));
        let m = s.manifest(&slug("site"), p.version).unwrap().unwrap();
        let blob = m.files.values().next().unwrap().blob;
        let hex = blob.hex();
        assert_eq!(
            mode_of(&root.join("blobs").join(&hex[..2]).join(&hex)),
            0o444
        );
        assert_eq!(s.missing(&[blob, BlobId([1; 32])]), vec![BlobId([1; 32])]);
        // A version file is never replaced.
        let mut opts = OpenOptions::new();
        opts.write(true).create_new(true);
        assert!(s.dir.open_with("sites/site/v/1.json", &opts).is_err());
        // The grant key survives a reopen; the generation moved.
        let g = s.generation();
        assert!(g > 0);
        let again = FsArtifactStore::open(&root, 1 << 20, [1; 32]).unwrap();
        assert_eq!(again.grant_key(), [9; 32]);
        assert_eq!(again.generation(), g);
    }

    #[test]
    fn agents_land_in_preview_where_others_look() {
        let t = tempfile::tempdir().unwrap();
        let s = store(t.path());
        let agent = Publisher::Agent {
            machine: "box".into(),
        };
        publish(&s, &agent, "ag", &[("index.html", b"1")], Target::Live).unwrap();
        assert_eq!(s.get(&slug("ag")).unwrap().unwrap().live, VersionNo::new(1));
        s.set_visibility(&Publisher::Owner, &slug("ag"), Visibility::Public)
            .unwrap();
        let p = publish(&s, &agent, "ag", &[("index.html", b"2")], Target::Live).unwrap();
        assert_eq!(p.target, Target::Preview);
        let a = s.get(&slug("ag")).unwrap().unwrap();
        assert_eq!((a.live, a.preview), (VersionNo::new(1), VersionNo::new(2)));
        assert!(s.promote(&agent, &slug("ag"), p.version).is_err());
        assert!(
            s.set_visibility(&agent, &slug("ag"), Visibility::Private)
                .is_err()
        );
        assert!(s.delete(&agent, &slug("ag")).is_err());
        let a = s
            .promote(&Publisher::Owner, &slug("ag"), p.version)
            .unwrap();
        assert_eq!((a.live, a.preview), (VersionNo::new(2), None));
    }

    #[test]
    fn secrets_are_refused_for_everyone() {
        let t = tempfile::tempdir().unwrap();
        let s = store(t.path());
        let key = concat!("ghp_", "abcdefghijklmnopqrstuvwxyz0123456789");
        let page = format!("<p>hi</p>\nconst token = \"{key}\";\n");
        for by in [
            Publisher::Owner,
            Publisher::Agent {
                machine: "m".into(),
            },
        ] {
            let e = publish(
                &s,
                &by,
                "leak",
                &[("app.js", page.as_bytes())],
                Target::Live,
            )
            .unwrap_err();
            match e {
                StoreError::Secret { path, line } => {
                    assert_eq!((path.as_str(), line), ("app.js", 2));
                }
                other => panic!("{other:?}"),
            }
        }
        assert!(s.get(&slug("leak")).unwrap().is_none());
    }

    #[test]
    fn every_file_is_scanned_whatever_its_name_type_or_size() {
        let t = tempfile::tempdir().unwrap();
        let s = FsArtifactStore::open(&t.path().join("a"), 64 << 20, [0; 32]).unwrap();
        let key = concat!("ghp_", "abcdefghijklmnopqrstuvwxyz0123456789");
        let line = format!("GITHUB_TOKEN={key}\n");
        // A bundle past the old 1 MiB cut-off, with the key near its end.
        let mut bundle = "var a=1;\n".repeat(170_000).into_bytes();
        bundle.extend_from_slice(format!("const t=\"{key}\";\n").as_bytes());
        assert!(bundle.len() > 1_500_000);
        // Bytes that aren't UTF-8 around it don't hide it either.
        let mut binary = vec![0u8, 0xff, 0xfe, b'\n'];
        binary.extend_from_slice(line.as_bytes());
        let cases: Vec<(&str, Vec<u8>, usize)> = vec![
            (".env", line.clone().into_bytes(), 1),
            ("deploy.py", format!("import os\n{line}").into_bytes(), 2),
            (
                "run.sh",
                format!("#!/bin/sh\nset -e\nexport {line}").into_bytes(),
                3,
            ),
            ("CONFIG", format!("# settings\n\n{line}").into_bytes(), 3),
            ("key.pem", format!("x\n{line}").into_bytes(), 2),
            ("data.bin", binary, 2),
            ("bundle.min.js", bundle, 170_001),
        ];
        for (name, bytes, want) in cases {
            let e = publish(
                &s,
                &Publisher::Owner,
                "leak",
                &[("index.html", b"<p>hi</p>"), (name, &bytes)],
                Target::Live,
            )
            .unwrap_err();
            match e {
                StoreError::Secret { path, line } => {
                    assert_eq!((path.as_str(), line), (name, want));
                }
                other => panic!("{name}: {other:?}"),
            }
        }
        assert!(s.get(&slug("leak")).unwrap().is_none());
        // A clean binary file still publishes.
        let png: Vec<u8> = (0..=255u8).cycle().take(300_000).collect();
        publish(
            &s,
            &Publisher::Owner,
            "clean",
            &[("index.html", b"<p>hi</p>"), ("img.png", &png)],
            Target::Live,
        )
        .unwrap();
    }

    #[test]
    fn random_bytes_hold_no_secret_but_a_key_in_binary_is_found() {
        // Compressed bytes look random; 32 MiB of them read as text found `pw=…` four times.
        let mut x: u64 = 0x9e37_79b9_7f4a_7c15;
        let mut bytes: Vec<u8> = (0..32 << 20)
            .map(|_| {
                x ^= x << 13;
                x ^= x >> 7;
                x ^= x << 17;
                x.to_be_bytes()[4]
            })
            .collect();
        assert_eq!(secret_line(&bytes), None);
        let key = concat!("ghp_", "abcdefghijklmnopqrstuvwxyz0123456789");
        bytes.splice(1000..1000, format!("\0token={key}\0").into_bytes());
        // The line the key's run starts on: one more than the newlines before it.
        let line = bytes[..1001].split(|b| *b == b'\n').count();
        assert_eq!(secret_line(&bytes), Some(line));
        // A PEM block across two lines inside binary bytes.
        let pem = concat!(
            "-----BEGIN RSA PRI",
            "VATE KEY-----\nMIIEowIBAAKCAQEAx4f3Z9w0l2kqv8Yb\n"
        );
        let mut bin = vec![0u8, 1, 2];
        bin.extend_from_slice(pem.as_bytes());
        assert_eq!(secret_line(&bin), Some(1));
    }

    #[test]
    fn a_name_in_recently_deleted_takes_no_publish_until_restored() {
        let t = tempfile::tempdir().unwrap();
        let s = store(t.path());
        let agent = Publisher::Agent {
            machine: "box".into(),
        };
        publish(
            &s,
            &Publisher::Owner,
            "old",
            &[("a.txt", b"1")],
            Target::Live,
        )
        .unwrap();
        s.delete(&Publisher::Owner, &slug("old")).unwrap();
        for by in [&agent, &Publisher::Owner, &Publisher::Cli] {
            let e = publish(&s, by, "old", &[("a.txt", b"2")], Target::Live).unwrap_err();
            assert!(e.to_string().contains("Recently deleted"), "{by:?}: {e}");
        }
        assert!(s.get(&slug("old")).unwrap().is_none(), "nothing was made");
        // A draft started before the delete can't finish over it either.
        let mut r: &[u8] = b"3";
        let id = s.put_blob(&agent, None, 10, &mut r).unwrap();
        s.restore(&Publisher::Owner, &slug("old")).unwrap();
        let started = s
            .start(
                &agent,
                PublishStart {
                    slug: "old".into(),
                    title: None,
                    description: None,
                    files: vec![WireFile {
                        path: "a.txt".into(),
                        sha256: id,
                        size: 1,
                    }],
                    config: None,
                    message: None,
                    target: Target::Live,
                },
            )
            .unwrap();
        s.delete(&Publisher::Owner, &slug("old")).unwrap();
        let e = s
            .finish(
                &agent,
                PublishFinish {
                    draft: started.draft,
                },
            )
            .unwrap_err();
        assert!(e.to_string().contains("Recently deleted"), "{e}");
        // Restored, it is the same artifact, and takes publishes again.
        s.restore(&Publisher::Owner, &slug("old")).unwrap();
        let a = s.get(&slug("old")).unwrap().unwrap();
        assert_eq!((a.latest, a.deleted_at), (1, None));
        let p = publish(&s, &agent, "old", &[("a.txt", b"4")], Target::Live).unwrap();
        assert_eq!(p.version.get(), 2);
    }

    #[test]
    fn public_versions_are_the_ones_live_while_public() {
        let t = tempfile::tempdir().unwrap();
        let s = store(t.path());
        let agent = Publisher::Agent {
            machine: "box".into(),
        };
        let v = |n| VersionNo::new(n).unwrap();
        publish(
            &s,
            &Publisher::Owner,
            "pub",
            &[("i.html", b"1")],
            Target::Live,
        )
        .unwrap();
        let a = s.get(&slug("pub")).unwrap().unwrap();
        assert!(a.public_versions.is_empty(), "private: nothing public yet");
        let a = s
            .set_visibility(&Publisher::Owner, &slug("pub"), Visibility::Public)
            .unwrap();
        assert_eq!(a.public_versions, vec![v(1)]);
        // The agent's v2 waits in preview and is no public version.
        publish(&s, &agent, "pub", &[("i.html", b"2")], Target::Live).unwrap();
        let a = s.get(&slug("pub")).unwrap().unwrap();
        assert!(!a.serves_publicly(v(2)));
        let a = s.promote(&Publisher::Owner, &slug("pub"), v(2)).unwrap();
        assert!(a.serves_publicly(v(2)));
        publish(
            &s,
            &Publisher::Owner,
            "pub",
            &[("i.html", b"3")],
            Target::Live,
        )
        .unwrap();
        // Rolled back to v1: v2 and v3 stop being public at once.
        let a = s.promote(&Publisher::Owner, &slug("pub"), v(1)).unwrap();
        assert_eq!(a.public_versions, vec![v(1)]);
        assert!(!a.serves_publicly(v(2)) && !a.serves_publicly(v(3)));
    }

    #[test]
    fn quota_drafts_and_bad_uploads() {
        let t = tempfile::tempdir().unwrap();
        let s = FsArtifactStore::open(&t.path().join("a"), 10, [0; 32]).unwrap();
        let e = publish(
            &s,
            &Publisher::Owner,
            "big",
            &[("a.txt", b"0123456789AB")],
            Target::Live,
        )
        .unwrap_err();
        assert!(matches!(e, StoreError::Quota { .. }), "{e:?}");
        // A blob whose bytes don't match its claimed hash is refused and not kept.
        let mut r: &[u8] = b"abc";
        assert!(
            s.put_blob(&Publisher::Owner, Some(&BlobId([0; 32])), 10, &mut r)
                .is_err()
        );
        // A draft is the publisher's own.
        let mut r: &[u8] = b"x";
        let id = s.put_blob(&Publisher::Owner, None, 10, &mut r).unwrap();
        let started = s
            .start(
                &Publisher::Owner,
                PublishStart {
                    slug: "d".into(),
                    title: None,
                    description: None,
                    files: vec![WireFile {
                        path: "x.txt".into(),
                        sha256: id,
                        size: 2,
                    }],
                    config: None,
                    message: None,
                    target: Target::Live,
                },
            )
            .unwrap();
        let agent = Publisher::Agent {
            machine: "m".into(),
        };
        assert!(
            s.finish(
                &agent,
                PublishFinish {
                    draft: started.draft.clone()
                }
            )
            .is_err()
        );
        // A size that lies is refused.
        assert!(
            s.finish(
                &Publisher::Owner,
                PublishFinish {
                    draft: started.draft
                }
            )
            .is_err()
        );
        for bad in ["../x", "a\\b", "mixtape-artifact.json"] {
            let e = s.start(
                &Publisher::Owner,
                PublishStart {
                    slug: "d".into(),
                    title: None,
                    description: None,
                    files: vec![WireFile {
                        path: bad.into(),
                        sha256: id,
                        size: 1,
                    }],
                    config: None,
                    message: None,
                    target: Target::Live,
                },
            );
            assert!(e.is_err(), "{bad}");
        }
    }

    #[test]
    fn delete_restore_purge_and_orphan_gc() {
        let t = tempfile::tempdir().unwrap();
        let s = store(t.path());
        publish(
            &s,
            &Publisher::Owner,
            "gone",
            &[("a.txt", b"keep me")],
            Target::Live,
        )
        .unwrap();
        s.delete(&Publisher::Owner, &slug("gone")).unwrap();
        assert!(s.get(&slug("gone")).unwrap().is_none());
        let all = s.list(true).unwrap();
        assert!(all[0].deleted_at.is_some());
        s.restore(&Publisher::Owner, &slug("gone")).unwrap();
        assert!(s.get(&slug("gone")).unwrap().is_some());
        s.delete(&Publisher::Owner, &slug("gone")).unwrap();
        assert_eq!(s.purge_expired(now()).unwrap(), 0);
        assert_eq!(s.purge_expired(now() + TRASH_SECS + 5).unwrap(), 1);
        assert_eq!(s.list(true).unwrap(), Vec::new());
        // Its blob is now an orphan, but a young one: kept for an hour.
        let mut r: &[u8] = b"orphan";
        s.put_blob(&Publisher::Owner, None, 100, &mut r).unwrap();
        assert_eq!(s.gc().unwrap(), GcReport::default());
        // Aged past the grace, both orphans go; a referenced blob stays.
        publish(
            &s,
            &Publisher::Owner,
            "kept",
            &[("k.txt", b"stay")],
            Target::Live,
        )
        .unwrap();
        let old = SystemTime::now() - Duration::from_hours(2);
        let blobs = t.path().join("artifacts/blobs");
        for fan in std::fs::read_dir(&blobs).unwrap() {
            for f in std::fs::read_dir(fan.unwrap().path()).unwrap() {
                let f = std::fs::File::open(f.unwrap().path()).unwrap();
                f.set_modified(old).unwrap();
            }
        }
        let report = s.gc().unwrap();
        assert_eq!(report.blobs, 2);
        let m = s
            .manifest(&slug("kept"), VersionNo::new(1).unwrap())
            .unwrap()
            .unwrap();
        assert!(s.open_blob(&m.files.values().next().unwrap().blob).is_ok());
        assert_eq!(s.usage_bytes(), 4);
    }

    #[test]
    fn shares_comments_and_domains() {
        let t = tempfile::tempdir().unwrap();
        let s = store(t.path());
        let owner = Publisher::Owner;
        let agent = Publisher::Agent {
            machine: "m".into(),
        };
        publish(&s, &owner, "doc", &[("index.md", b"# Hi")], Target::Live).unwrap();
        let link = ShareLink {
            id: "s1".into(),
            token_hash: [5; 32],
            version: None,
            expires_at: None,
            password: None,
            pw_epoch: 0,
            label: "team".into(),
            created_at: 0,
            revoked: false,
        };
        assert!(s.create_share(&agent, &slug("doc"), link.clone()).is_err());
        s.create_share(&owner, &slug("doc"), link).unwrap();
        assert_eq!(s.find_share(&[5; 32]).unwrap().unwrap().0, slug("doc"));
        assert!(s.find_share(&[6; 32]).unwrap().is_none());
        // With a live share link, an agent's publish waits in preview.
        let p = publish(&s, &agent, "doc", &[("index.md", b"# v2")], Target::Live).unwrap();
        assert_eq!(p.target, Target::Preview);
        s.revoke_share(&owner, &slug("doc"), "s1").unwrap();
        assert!(s.find_share(&[5; 32]).unwrap().is_none());
        // Comments: agents may add, not resolve.
        let v1 = VersionNo::new(1).unwrap();
        let c = s
            .add_comment(
                &agent,
                &slug("doc"),
                NewComment {
                    version: v1,
                    path: Some("index.md".into()),
                    body: "Looks good".into(),
                    reply_to: None,
                },
            )
            .unwrap();
        assert!(
            s.resolve_comment(&agent, &slug("doc"), &c.id, true)
                .is_err()
        );
        s.resolve_comment(&owner, &slug("doc"), &c.id, true)
            .unwrap();
        assert!(s.comments(&slug("doc")).unwrap()[0].resolved);
        for (path, body) in [
            (Some("nope.md"), "x"),
            (None, ""),
            (None, &"x".repeat(4001)),
        ] {
            assert!(
                s.add_comment(
                    &owner,
                    &slug("doc"),
                    NewComment {
                        version: v1,
                        path: path.map(str::to_owned),
                        body: body.to_owned(),
                        reply_to: None,
                    },
                )
                .is_err()
            );
        }
        // Domains are the owner's alone; a wildcard serves all public artifacts.
        let d = Domain {
            name: DomainName::parse("*.sites.example.org").unwrap(),
            challenge: "c".into(),
            status: DomainStatus::PendingDns,
            target: DomainTarget::AllPublic,
            checked_at: None,
        };
        assert!(s.upsert_domain(&agent, d.clone()).is_err());
        s.upsert_domain(&owner, d).unwrap();
        assert!(
            s.attach_domain(
                &owner,
                "*.sites.example.org",
                DomainTarget::Artifact(slug("doc"))
            )
            .is_err()
        );
        s.remove_domain(&owner, "*.sites.example.org").unwrap();
        assert_eq!(s.domains().unwrap(), Vec::new());
    }
}
