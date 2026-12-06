//! Artifacts: small static sites (HTML, Markdown, assets) an owner or an agent publishes
//! to the hub, each version kept whole and immutable (decision 0111).
//!
//! This module is the pure half: names and paths that are safe on every disk and in every
//! URL, the manifest of a version, the site's config, how a request path resolves to a
//! file, the rules for who may do what ([`policy`]), and the store's port
//! ([`port::ArtifactStore`]), which `mixtape-fs` implements. No I/O happens here.

pub mod config;
pub mod dns;
pub mod mime;
pub mod policy;
pub mod port;
pub mod route;
pub mod wire;

use std::collections::BTreeMap;
use std::fmt;
use std::num::NonZeroU32;

use serde::{Deserialize, Deserializer, Serialize, Serializer};
use thiserror::Error;

pub use config::SiteConfig;

/// The knowledge repo's file that turns Artifacts on (`enabled = true`). Off, every
/// artifact page and public route answers 404 and the data stays where it is.
pub const ARTIFACTS_FILE: &str = "mixtape/artifacts.toml";

/// Hard limits. They protect the hub's disk and memory, not the owner's taste.
pub mod limits {
    /// One file in a version.
    pub const MAX_FILE_BYTES: u64 = 25 << 20;
    /// Every file in one version together.
    pub const MAX_VERSION_BYTES: u64 = 100 << 20;
    /// Files in one version.
    pub const MAX_FILES_PER_VERSION: usize = 5_000;
    /// All blobs together, unless `hub.toml` says otherwise.
    pub const DEFAULT_QUOTA_BYTES: u64 = 5 << 30;
    /// A publish through the MCP server, with its files inline.
    pub const MAX_INLINE_MCP_BYTES: u64 = 8 << 20;
    /// How far a zip entry may inflate over its compressed size.
    pub const MAX_ZIP_RATIO: u64 = 100;
    /// Comments kept on one artifact.
    pub const MAX_COMMENTS_PER_ARTIFACT: usize = 2_000;
    /// A version's message.
    pub const MAX_MESSAGE_CHARS: usize = 500;
    /// A comment's body.
    pub const MAX_COMMENT_CHARS: usize = 4_000;
    /// A file path, in bytes.
    pub const MAX_PATH_BYTES: usize = 512;
    /// One segment of a file path, in bytes.
    pub const MAX_SEGMENT_BYTES: usize = 255;
    /// A title.
    pub const MAX_TITLE_CHARS: usize = 120;
    /// A description.
    pub const MAX_DESCRIPTION_CHARS: usize = 500;
}

/// Why a name or path was refused, in words the owner (or agent) can act on.
#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{0}")]
pub struct NameError(pub String);

fn bad(msg: impl Into<String>) -> NameError {
    NameError(msg.into())
}

// ---------------------------------------------------------------- slugs and versions

/// Slugs that would shadow a hub path or a well-known host label.
pub const RESERVED_SLUGS: &[&str] = &[
    "www",
    "api",
    "admin",
    "mixtape",
    "hub",
    "static",
    "s",
    "a",
    "well-known",
    "domains",
    "upload",
    // `/api/artifacts/index` and `/api/artifacts/blob/<sha>` sit where a slug would.
    "index",
    "blob",
];

/// An artifact's name: `[a-z0-9-]`, 1–50 characters, no `-` at either end and never
/// `--` (which separates a version: `site--v3`). It is a DNS label too.
#[derive(Debug, Clone, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub struct SiteSlug(String);

impl SiteSlug {
    /// # Errors
    /// The text breaks one of the rules above or is reserved.
    pub fn new(s: &str) -> Result<Self, NameError> {
        if s.is_empty() || s.len() > 50 {
            return Err(bad("A name is 1 to 50 characters."));
        }
        if !s
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
        {
            return Err(bad(
                "A name uses only lowercase letters, digits and hyphens.",
            ));
        }
        if s.starts_with('-') || s.ends_with('-') {
            return Err(bad("A name doesn't start or end with a hyphen."));
        }
        if s.contains("--") {
            return Err(bad("A name never has two hyphens in a row."));
        }
        if RESERVED_SLUGS.contains(&s) {
            return Err(bad(format!("{s} is reserved; pick another name.")));
        }
        Ok(Self(s.to_owned()))
    }

    /// Turns any title into a slug the rules accept, or None when nothing is left.
    #[must_use]
    pub fn suggest(title: &str) -> Option<Self> {
        let mut out = String::new();
        for c in title.chars() {
            let c = c.to_ascii_lowercase();
            if c.is_ascii_lowercase() || c.is_ascii_digit() {
                out.push(c);
            } else if !out.is_empty() && !out.ends_with('-') {
                out.push('-');
            }
            if out.len() >= 50 {
                break;
            }
        }
        let trimmed = out.trim_end_matches('-');
        Self::new(trimmed)
            .or_else(|_| Self::new(&format!("{trimmed}-site")))
            .ok()
    }

    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

impl fmt::Display for SiteSlug {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

impl Serialize for SiteSlug {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&self.0)
    }
}

impl<'de> Deserialize<'de> for SiteSlug {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let s = String::deserialize(d)?;
        Self::new(&s).map_err(serde::de::Error::custom)
    }
}

/// A version number, from 1.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(transparent)]
pub struct VersionNo(pub NonZeroU32);

impl VersionNo {
    #[must_use]
    pub fn new(n: u32) -> Option<Self> {
        NonZeroU32::new(n).map(Self)
    }

    #[must_use]
    pub fn get(self) -> u32 {
        self.0.get()
    }
}

impl fmt::Display for VersionNo {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}", self.0)
    }
}

/// What a host label or path segment names: an artifact's live version, or one version
/// of it (`slug--v<n>`).
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum SiteRef {
    Live(SiteSlug),
    Version(SiteSlug, VersionNo),
}

impl SiteRef {
    /// # Errors
    /// Not a slug, or a version suffix that isn't `--v` and a number from 1.
    pub fn parse(s: &str) -> Result<Self, NameError> {
        match s.split_once("--") {
            None => Ok(Self::Live(SiteSlug::new(s)?)),
            Some((slug, v)) => {
                let n = v
                    .strip_prefix('v')
                    .filter(|d| !d.is_empty() && d.len() <= 9 && !d.starts_with('0'))
                    .filter(|d| d.bytes().all(|b| b.is_ascii_digit()))
                    .and_then(|d| d.parse::<u32>().ok())
                    .and_then(VersionNo::new)
                    .ok_or_else(|| bad("A version is written --v and a number, such as --v2."))?;
                Ok(Self::Version(SiteSlug::new(slug)?, n))
            }
        }
    }

    #[must_use]
    pub fn slug(&self) -> &SiteSlug {
        match self {
            Self::Live(s) | Self::Version(s, _) => s,
        }
    }

    #[must_use]
    pub fn version(&self) -> Option<VersionNo> {
        match self {
            Self::Live(_) => None,
            Self::Version(_, v) => Some(*v),
        }
    }
}

impl fmt::Display for SiteRef {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Live(s) => write!(f, "{s}"),
            Self::Version(s, v) => write!(f, "{s}--v{v}"),
        }
    }
}

// ---------------------------------------------------------------- file paths

/// Root files that hold a site's config, never served as files.
pub const CONFIG_FILES: &[&str] = &["mixtape-artifact.json", "sf.jsonc"];

/// One file's place in a site: relative, `/`-separated, at most 512 bytes with segments
/// of at most 255, and nothing that could leave the site or mean something else on
/// another disk: no empty, `.` or `..` segment (not even percent-encoded), no `\`, no
/// control characters, no leading `/`.
#[derive(Debug, Clone, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub struct FilePath(String);

/// One percent-decoding pass, or None when an escape is malformed.
#[must_use]
pub fn percent_decode(s: &str) -> Option<String> {
    let b = s.as_bytes();
    let mut out = Vec::with_capacity(b.len());
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'%' {
            let hex = |c: u8| (c as char).to_digit(16);
            let hi = b.get(i + 1).copied().and_then(hex)?;
            let lo = b.get(i + 2).copied().and_then(hex)?;
            out.push(u8::try_from(hi * 16 + lo).ok()?);
            i += 3;
        } else {
            out.push(b[i]);
            i += 1;
        }
    }
    String::from_utf8(out).ok()
}

impl FilePath {
    /// # Errors
    /// The path breaks one of the rules above, or is a root config file.
    pub fn new(s: &str) -> Result<Self, NameError> {
        if s.is_empty() {
            return Err(bad("A file path can't be empty."));
        }
        if s.len() > limits::MAX_PATH_BYTES {
            return Err(bad("A file path is at most 512 bytes."));
        }
        if s.starts_with('/') {
            return Err(bad(format!("{s}: a file path is relative to the site.")));
        }
        if s.contains('\\') {
            return Err(bad(format!("{s}: a file path uses / between folders.")));
        }
        if s.chars().any(char::is_control) {
            return Err(bad("A file path has no control characters."));
        }
        for seg in s.split('/') {
            if seg.is_empty() || seg == "." || seg == ".." {
                return Err(bad(format!("{s}: empty, . and .. folders aren't allowed.")));
            }
            if seg.len() > limits::MAX_SEGMENT_BYTES {
                return Err(bad("A file or folder name is at most 255 bytes."));
            }
            if seg.contains('%') {
                let decoded = percent_decode(seg).unwrap_or_default();
                if decoded.is_empty()
                    || decoded == "."
                    || decoded == ".."
                    || decoded.contains(['/', '\\'])
                    || decoded.chars().any(char::is_control)
                {
                    return Err(bad(format!("{s}: an escaped name may not leave the site.")));
                }
            }
        }
        if CONFIG_FILES.contains(&s) {
            return Err(bad(format!(
                "{s} is the site's config, not a file to serve."
            )));
        }
        Ok(Self(s.to_owned()))
    }

    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }

    /// The last segment.
    #[must_use]
    pub fn name(&self) -> &str {
        self.0.rsplit('/').next().unwrap_or(&self.0)
    }

    /// The extension after the last `.` of the name, lowercased.
    #[must_use]
    pub fn extension(&self) -> String {
        self.name()
            .rsplit_once('.')
            .map_or_else(String::new, |(_, e)| e.to_ascii_lowercase())
    }
}

impl fmt::Display for FilePath {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

impl Serialize for FilePath {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&self.0)
    }
}

impl<'de> Deserialize<'de> for FilePath {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let s = String::deserialize(d)?;
        Self::new(&s).map_err(serde::de::Error::custom)
    }
}

/// A content address: the SHA-256 of a blob's bytes, written as 64 lowercase hex digits.
#[derive(Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub struct BlobId(pub [u8; 32]);

impl BlobId {
    /// # Errors
    /// Not 64 hex digits.
    pub fn parse(s: &str) -> Result<Self, NameError> {
        let b = s.as_bytes();
        if b.len() != 64 {
            return Err(bad("A content hash is 64 hex digits."));
        }
        let mut out = [0u8; 32];
        for (i, pair) in b.chunks(2).enumerate() {
            let hex = |c: u8| (c as char).to_digit(16);
            let (Some(hi), Some(lo)) = (hex(pair[0]), hex(pair[1])) else {
                return Err(bad("A content hash is 64 hex digits."));
            };
            out[i] = u8::try_from(hi * 16 + lo).unwrap_or(0);
        }
        Ok(Self(out))
    }

    #[must_use]
    pub fn hex(&self) -> String {
        use fmt::Write as _;
        let mut s = String::with_capacity(64);
        for b in self.0 {
            let _ = write!(s, "{b:02x}");
        }
        s
    }
}

impl fmt::Display for BlobId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.hex())
    }
}

impl fmt::Debug for BlobId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "BlobId({})", self.hex())
    }
}

impl Serialize for BlobId {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&self.hex())
    }
}

impl<'de> Deserialize<'de> for BlobId {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let s = String::deserialize(d)?;
        Self::parse(&s).map_err(serde::de::Error::custom)
    }
}

/// One file of a version.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct FileEntry {
    pub path: FilePath,
    pub blob: BlobId,
    pub size: u64,
    pub mime: String,
}

/// A version's files, keyed by path, refusing two paths that differ only in case, in a
/// file's name or in a folder's (one would overwrite or merge into the other on a
/// case-insensitive disk, such as a Mac's), and a name that is both a file and a folder.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct FileSet {
    files: BTreeMap<FilePath, FileEntry>,
    folded: BTreeMap<String, FilePath>,
    /// Every folder a path passes through, folded, as first spelled.
    dirs: BTreeMap<String, String>,
}

impl FileSet {
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// # Errors
    /// The path is there already, in this case or another, or the set is full.
    pub fn insert(&mut self, entry: FileEntry) -> Result<(), NameError> {
        if self.files.len() >= limits::MAX_FILES_PER_VERSION {
            return Err(bad("A version holds at most 5,000 files."));
        }
        let path = entry.path.as_str();
        let folded = path.to_lowercase();
        if let Some(other) = self.folded.get(&folded) {
            return Err(bad(format!(
                "{} and {other} differ only in case; rename one.",
                entry.path
            )));
        }
        if let Some(dir) = self.dirs.get(&folded) {
            return Err(bad(format!(
                "{} is a file and {dir}/ a folder; rename one.",
                entry.path
            )));
        }
        let mut new_dirs = Vec::new();
        for (i, _) in path.match_indices('/') {
            let dir = &path[..i];
            let key = dir.to_lowercase();
            if let Some(file) = self.folded.get(&key) {
                return Err(bad(format!(
                    "{file} is a file and {dir}/ a folder; rename one."
                )));
            }
            match self.dirs.get(&key) {
                Some(seen) if seen != dir => {
                    return Err(bad(format!(
                        "The folders {dir}/ and {seen}/ differ only in case; rename one."
                    )));
                }
                Some(_) => {}
                None => new_dirs.push((key, dir.to_owned())),
            }
        }
        self.dirs.extend(new_dirs);
        self.folded.insert(folded, entry.path.clone());
        self.files.insert(entry.path.clone(), entry);
        Ok(())
    }

    #[must_use]
    pub fn len(&self) -> usize {
        self.files.len()
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.files.is_empty()
    }

    #[must_use]
    pub fn total_bytes(&self) -> u64 {
        self.files.values().map(|f| f.size).sum()
    }

    #[must_use]
    pub fn into_map(self) -> BTreeMap<FilePath, FileEntry> {
        self.files
    }

    #[must_use]
    pub fn map(&self) -> &BTreeMap<FilePath, FileEntry> {
        &self.files
    }
}

// ---------------------------------------------------------------- who and where

/// Who a change comes from.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum Publisher {
    /// The owner in the hub's pages, with a passkey session.
    Owner,
    /// The owner's CLI, with a CLI token.
    Cli,
    /// An agent on a paired machine, through the built-in MCP server.
    Agent { machine: String },
}

impl Publisher {
    #[must_use]
    pub fn is_agent(&self) -> bool {
        matches!(self, Self::Agent { .. })
    }

    /// "you", "your CLI" or "an agent on laptop".
    #[must_use]
    pub fn words(&self) -> String {
        match self {
            Self::Owner => "you".to_owned(),
            Self::Cli => "your CLI".to_owned(),
            Self::Agent { machine } => format!("an agent on {machine}"),
        }
    }
}

/// Where a publish lands: the live version everyone with access sees, or the preview
/// slot the owner looks at first.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Target {
    #[default]
    Live,
    Preview,
}

/// Who may see an artifact's live version without a share link.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Visibility {
    /// Only the owner, in the hub (and anyone holding a share link).
    #[default]
    Private,
    /// Anyone, on the public listener's attached domains.
    Public,
}

/// One artifact: its name, who sees it, and which versions are live and in preview.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Artifact {
    pub slug: SiteSlug,
    pub title: String,
    #[serde(default)]
    pub description: String,
    #[serde(default)]
    pub visibility: Visibility,
    pub live: Option<VersionNo>,
    #[serde(default)]
    pub preview: Option<VersionNo>,
    /// The highest version number used so far (0 before the first).
    pub latest: u32,
    pub created_at: u64,
    pub updated_at: u64,
    #[serde(default)]
    pub deleted_at: Option<u64>,
    /// The versions that were live while the artifact was public, in order: the only ones
    /// besides the live one that `<slug>--v<n>` serves publicly. A rollback drops every
    /// version after the one it goes back to, so a version pulled for a reason stops being
    /// served at once; an agent's preview is never here.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub public_versions: Vec<VersionNo>,
}

impl Artifact {
    /// Whether anyone may see version `v` at its own public address: the artifact is
    /// public and `v` is live, or was live while public and wasn't rolled back since.
    #[must_use]
    pub fn serves_publicly(&self, v: VersionNo) -> bool {
        self.visibility == Visibility::Public
            && self.deleted_at.is_none()
            && (self.live == Some(v) || self.public_versions.contains(&v))
    }

    /// Records that `v` became live: kept as a public version when the artifact is
    /// public, and a step back (to a version before the one live) drops every later one.
    pub fn went_live(&mut self, v: VersionNo) {
        if self.live.is_some_and(|old| v < old) {
            self.public_versions.retain(|p| *p <= v);
        }
        self.live = Some(v);
        self.note_public_live();
    }

    /// Keeps the live version as a public one while the artifact is public.
    pub fn note_public_live(&mut self) {
        if self.visibility == Visibility::Public
            && let Some(v) = self.live
            && !self.public_versions.contains(&v)
        {
            self.public_versions.push(v);
            self.public_versions.sort_unstable();
        }
    }
}

/// One version, immutable once written.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct VersionManifest {
    pub site: SiteSlug,
    pub version: VersionNo,
    pub files: BTreeMap<FilePath, FileEntry>,
    #[serde(default)]
    pub config: SiteConfig,
    #[serde(default)]
    pub message: String,
    pub by: Publisher,
    pub at: u64,
    pub total_bytes: u64,
    /// Bytes this version added to the store (blobs no earlier version had).
    pub new_bytes: u64,
}

/// A PBKDF2-HMAC-SHA256 password hash.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PasswordHash {
    #[serde(with = "hex16")]
    pub salt: [u8; 16],
    pub iters: u32,
    #[serde(with = "hex32")]
    pub hash: [u8; 32],
}

/// A link that opens one artifact for whoever holds it. Only the token's SHA-256 is kept.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ShareLink {
    pub id: String,
    #[serde(with = "hex32")]
    pub token_hash: [u8; 32],
    /// Pinned to one version, or the live one.
    #[serde(default)]
    pub version: Option<VersionNo>,
    #[serde(default)]
    pub expires_at: Option<u64>,
    #[serde(default)]
    pub password: Option<PasswordHash>,
    /// Bumped when the password changes, so older unlocks stop working.
    #[serde(default)]
    pub pw_epoch: u32,
    #[serde(default)]
    pub label: String,
    pub created_at: u64,
    #[serde(default)]
    pub revoked: bool,
}

impl ShareLink {
    /// Not revoked and not past its expiry.
    #[must_use]
    pub fn live(&self, now: u64) -> bool {
        !self.revoked && self.expires_at.is_none_or(|e| now < e)
    }
}

/// A comment on one version, optionally on one file.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Comment {
    pub id: String,
    pub version: VersionNo,
    #[serde(default)]
    pub path: Option<FilePath>,
    pub body: String,
    pub by: Publisher,
    pub at: u64,
    #[serde(default)]
    pub reply_to: Option<String>,
    #[serde(default)]
    pub resolved: bool,
}

/// A domain name the public listener answers for.
#[derive(Debug, Clone, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(tag = "kind", content = "name", rename_all = "snake_case")]
pub enum DomainName {
    /// `docs.example.org`: one artifact, or every public one under its own path.
    Exact(String),
    /// `*.sites.example.org`, stored as `sites.example.org`: `<slug>.sites.example.org`.
    Wildcard(String),
}

impl DomainName {
    /// Reads `docs.example.org` or `*.sites.example.org`, lowercased.
    ///
    /// # Errors
    /// Not a dotted DNS name of letters, digits and hyphens, at most 253 bytes.
    pub fn parse(s: &str) -> Result<Self, NameError> {
        let s = s.trim().trim_end_matches('.').to_ascii_lowercase();
        let (wild, base) = match s.strip_prefix("*.") {
            Some(rest) => (true, rest.to_owned()),
            None => (false, s),
        };
        if !valid_host(&base) {
            return Err(bad(
                "Write a domain such as docs.example.org or *.sites.example.org.",
            ));
        }
        Ok(if wild {
            Self::Wildcard(base)
        } else {
            Self::Exact(base)
        })
    }

    /// The name as typed: `docs.example.org` or `*.sites.example.org`.
    #[must_use]
    pub fn display(&self) -> String {
        match self {
            Self::Exact(n) => n.clone(),
            Self::Wildcard(b) => format!("*.{b}"),
        }
    }

    /// The name the DNS challenge record hangs under.
    #[must_use]
    pub fn base(&self) -> &str {
        match self {
            Self::Exact(n) | Self::Wildcard(n) => n,
        }
    }
}

/// A DNS host name: at least two labels, each 1–63 of `[a-z0-9-]` without a hyphen at
/// either end, 253 bytes at most.
#[must_use]
pub fn valid_host(s: &str) -> bool {
    s.len() <= 253
        && s.contains('.')
        && s.split('.').all(|l| {
            !l.is_empty()
                && l.len() <= 63
                && !l.starts_with('-')
                && !l.ends_with('-')
                && l.bytes()
                    .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
        })
}

/// Where a domain stands.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "state", content = "why", rename_all = "snake_case")]
pub enum DomainStatus {
    /// The challenge TXT record isn't seen yet.
    PendingDns,
    /// The TXT record is there.
    Verified,
    /// Verified and the routing probe reached this hub.
    Active,
    /// A check failed; the words say which.
    Failing(String),
}

impl DomainStatus {
    /// Requests for the domain are served.
    #[must_use]
    pub fn serves(&self) -> bool {
        matches!(self, Self::Verified | Self::Active)
    }
}

/// What a domain serves.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", content = "slug", rename_all = "snake_case")]
pub enum DomainTarget {
    Artifact(SiteSlug),
    AllPublic,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Domain {
    pub name: DomainName,
    /// The random value the TXT record must carry.
    pub challenge: String,
    pub status: DomainStatus,
    pub target: DomainTarget,
    #[serde(default)]
    pub checked_at: Option<u64>,
}

impl Domain {
    /// # Errors
    /// A wildcard domain aimed at one artifact: a wildcard serves every public one.
    pub fn check(&self) -> Result<(), NameError> {
        if matches!(self.name, DomainName::Wildcard(_))
            && !matches!(self.target, DomainTarget::AllPublic)
        {
            return Err(bad(
                "A wildcard domain serves every public artifact, each on its own name.",
            ));
        }
        Ok(())
    }
}

/// `mixtape/artifacts.toml`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct ArtifactsSettings {
    #[serde(default)]
    pub enabled: bool,
}

// ---------------------------------------------------------------- hex helpers

macro_rules! hex_array {
    ($name:ident, $n:literal) => {
        mod $name {
            use serde::{Deserialize, Deserializer, Serializer};

            pub fn serialize<S: Serializer>(v: &[u8; $n], s: S) -> Result<S::Ok, S::Error> {
                use std::fmt::Write as _;
                let mut out = String::with_capacity($n * 2);
                for b in v {
                    let _ = write!(out, "{b:02x}");
                }
                s.serialize_str(&out)
            }

            pub fn deserialize<'de, D: Deserializer<'de>>(d: D) -> Result<[u8; $n], D::Error> {
                let s = String::deserialize(d)?;
                let b = s.as_bytes();
                if b.len() != $n * 2 {
                    return Err(serde::de::Error::custom("wrong length"));
                }
                let mut out = [0u8; $n];
                for (i, pair) in b.chunks(2).enumerate() {
                    let hex = |c: u8| (c as char).to_digit(16);
                    match (hex(pair[0]), hex(pair[1])) {
                        (Some(hi), Some(lo)) => out[i] = u8::try_from(hi * 16 + lo).unwrap_or(0),
                        _ => return Err(serde::de::Error::custom("not hex")),
                    }
                }
                Ok(out)
            }
        }
    };
}
hex_array!(hex16, 16);
hex_array!(hex32, 32);

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn slugs_follow_the_rules() {
        for good in ["a1", "my-site", "x", "0", "abc-def-9"] {
            assert!(SiteSlug::new(good).is_ok(), "{good}");
        }
        let long = "a".repeat(51);
        for bad in [
            "",
            "-a",
            "a-",
            "a--b",
            "A",
            "a_b",
            "a.b",
            "www",
            "api",
            "s",
            "a",
            "well-known",
            "hub",
            "index",
            "blob",
            &long,
        ] {
            assert!(SiteSlug::new(bad).is_err(), "{bad}");
        }
        assert!(SiteSlug::new(&"a".repeat(50)).is_ok());
    }

    #[test]
    fn titles_become_slugs() {
        assert_eq!(
            SiteSlug::suggest("My Great Site!").unwrap().as_str(),
            "my-great-site"
        );
        assert_eq!(SiteSlug::suggest("API").unwrap().as_str(), "api-site");
        assert!(SiteSlug::suggest("!!!").is_none());
    }

    #[test]
    fn site_refs_parse_versions() {
        assert_eq!(
            SiteRef::parse("doc").unwrap(),
            SiteRef::Live(SiteSlug::new("doc").unwrap())
        );
        let v = SiteRef::parse("doc--v12").unwrap();
        assert_eq!(v.version().unwrap().get(), 12);
        assert_eq!(v.to_string(), "doc--v12");
        for bad in [
            "doc--v0", "doc--v", "doc--x1", "doc--v01", "doc--v1x", "--v1",
        ] {
            assert!(SiteRef::parse(bad).is_err(), "{bad}");
        }
    }

    #[test]
    fn file_paths_stay_in_the_site() {
        for good in [
            "index.html",
            "a/b/c.png",
            "my file.txt",
            "100%25.txt",
            ".well/x",
        ] {
            assert!(FilePath::new(good).is_ok(), "{good}");
        }
        let long_seg = "a".repeat(256);
        let long_path = format!("{}/x", "a/".repeat(260));
        for bad in [
            "",
            "/abs",
            "a//b",
            "./a",
            "a/../b",
            "..",
            "a\\b",
            "a\u{0}b",
            "a\nb",
            "%2e%2e/x",
            "a/%2E",
            "a%2fb",
            "a%5cb",
            "%00",
            "mixtape-artifact.json",
            "sf.jsonc",
            &long_seg,
            &long_path,
        ] {
            assert!(FilePath::new(bad).is_err(), "{bad:?}");
        }
        assert!(FilePath::new("docs/sf.jsonc").is_ok());
        assert_eq!(FilePath::new("a/B.HTML").unwrap().extension(), "html");
    }

    #[test]
    fn file_sets_refuse_case_twins() {
        let entry = |p: &str| FileEntry {
            path: FilePath::new(p).unwrap(),
            blob: BlobId([0; 32]),
            size: 1,
            mime: "text/plain".into(),
        };
        let mut set = FileSet::new();
        set.insert(entry("Readme.md")).unwrap();
        set.insert(entry("other.md")).unwrap();
        assert!(set.insert(entry("README.md")).is_err());
        assert_eq!(set.len(), 2);
        assert_eq!(set.total_bytes(), 2);
        // Folders too: a Mac would merge `Docs/` and `docs/` into one.
        set.insert(entry("Docs/a.html")).unwrap();
        set.insert(entry("Docs/sub/b.html")).unwrap();
        let e = set.insert(entry("docs/c.html")).unwrap_err();
        assert!(e.0.contains("differ only in case"), "{}", e.0);
        assert!(set.insert(entry("Docs/SUB/c.html")).is_err());
        // A name can't be a file and a folder at once, in any case.
        assert!(set.insert(entry("readme.md/x.html")).is_err());
        assert!(set.insert(entry("docs")).is_err());
        assert!(set.insert(entry("DOCS/SUB")).is_err());
        set.insert(entry("Docs/sub/c.html")).unwrap();
        assert_eq!(set.len(), 5);
    }

    #[test]
    fn only_versions_live_while_public_are_served_publicly() {
        let v = |n| VersionNo::new(n).unwrap();
        let mut a = Artifact {
            slug: SiteSlug::new("x").unwrap(),
            title: "X".into(),
            description: String::new(),
            visibility: Visibility::Private,
            live: None,
            preview: None,
            latest: 0,
            created_at: 0,
            updated_at: 0,
            deleted_at: None,
            public_versions: Vec::new(),
        };
        // Live while private: never a public version on its own.
        a.went_live(v(1));
        a.visibility = Visibility::Public;
        assert!(a.serves_publicly(v(1)), "the live one is public");
        a.note_public_live();
        a.went_live(v(2));
        a.preview = Some(v(3));
        assert!(a.serves_publicly(v(1)) && a.serves_publicly(v(2)));
        assert!(!a.serves_publicly(v(3)), "a preview never is");
        a.went_live(v(3));
        assert!(a.serves_publicly(v(3)));
        // Rolling back to v1 pulls v2 and v3 at once.
        a.went_live(v(1));
        assert_eq!(a.public_versions, vec![v(1)]);
        assert!(!a.serves_publicly(v(2)) && !a.serves_publicly(v(3)));
        a.visibility = Visibility::Private;
        assert!(!a.serves_publicly(v(1)));
        // An artifact written before this field: its live version still counts.
        let old: Artifact = serde_json::from_str(
            r#"{"slug":"x","title":"X","visibility":"public","live":2,"latest":2,"created_at":0,"updated_at":0}"#,
        )
        .unwrap();
        assert!(old.serves_publicly(v(2)) && !old.serves_publicly(v(1)));
    }

    #[test]
    fn blob_ids_round_trip_as_hex() {
        let id = BlobId([0xab; 32]);
        let text = id.hex();
        assert_eq!(text.len(), 64);
        assert_eq!(BlobId::parse(&text).unwrap(), id);
        let json = serde_json::to_string(&id).unwrap();
        assert_eq!(serde_json::from_str::<BlobId>(&json).unwrap(), id);
        assert!(BlobId::parse("zz").is_err());
        assert!(BlobId::parse(&"g".repeat(64)).is_err());
    }

    #[test]
    fn domains_parse_and_wildcards_serve_all() {
        assert_eq!(
            DomainName::parse("Docs.Example.org.").unwrap(),
            DomainName::Exact("docs.example.org".into())
        );
        let w = DomainName::parse("*.sites.example.org").unwrap();
        assert_eq!(w.display(), "*.sites.example.org");
        for bad in ["localhost", "a..b", "-a.b", "a_b.c", "*.", "x.*.y"] {
            assert!(DomainName::parse(bad).is_err(), "{bad}");
        }
        let d = Domain {
            name: w,
            challenge: "c".into(),
            status: DomainStatus::PendingDns,
            target: DomainTarget::Artifact(SiteSlug::new("x").unwrap()),
            checked_at: None,
        };
        assert!(d.check().is_err());
    }

    #[test]
    fn records_round_trip_through_json() {
        let share = ShareLink {
            id: "s1".into(),
            token_hash: [7; 32],
            version: VersionNo::new(2),
            expires_at: Some(10),
            password: Some(PasswordHash {
                salt: [1; 16],
                iters: 600_000,
                hash: [2; 32],
            }),
            pw_epoch: 1,
            label: "team".into(),
            created_at: 1,
            revoked: false,
        };
        let text = serde_json::to_string(&share).unwrap();
        assert_eq!(serde_json::from_str::<ShareLink>(&text).unwrap(), share);
        assert!(share.live(9));
        assert!(!share.live(10));
        let p = serde_json::to_string(&Publisher::Agent {
            machine: "box".into(),
        })
        .unwrap();
        assert_eq!(p, r#"{"kind":"agent","machine":"box"}"#);
    }
}
