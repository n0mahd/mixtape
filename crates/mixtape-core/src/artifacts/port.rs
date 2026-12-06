//! The artifact store's port: the core's first. `mixtape-fs` implements it on disk
//! (`FsArtifactStore`); the hub calls it from `spawn_blocking`, so its methods are plain
//! synchronous calls. Every method that changes something takes the [`Publisher`] and
//! checks [`super::policy::may`] before it touches anything.

use std::io::Read;

use thiserror::Error;

use super::policy::Refusal;
use super::wire::{NewComment, PublishFinish, PublishStart, PublishStarted, Published};
use super::{
    Artifact, BlobId, Comment, Domain, DomainTarget, Publisher, ShareLink, SiteSlug,
    VersionManifest, VersionNo, Visibility,
};

#[derive(Debug, Error)]
pub enum StoreError {
    #[error("No artifact by that name.")]
    NotFound,
    #[error(transparent)]
    Refused(#[from] Refusal),
    /// Input that breaks a rule; the words say which.
    #[error("{0}")]
    Invalid(String),
    #[error(
        "Line {line} of {path} looks like a key, token or password, so nothing was published. Take it out first."
    )]
    Secret { path: String, line: usize },
    #[error(
        "Artifacts are full: this needs {needed} bytes more than the {quota}-byte quota allows."
    )]
    Quota { needed: u64, quota: u64 },
    #[error("{0}")]
    Conflict(String),
    #[error("The artifact store failed: {0}")]
    Io(String),
}

impl From<std::io::Error> for StoreError {
    fn from(e: std::io::Error) -> Self {
        Self::Io(e.to_string())
    }
}

/// What a garbage collection removed.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct GcReport {
    pub blobs: usize,
    pub bytes: u64,
}

pub trait ArtifactStore: Send + Sync + std::fmt::Debug {
    /// Every artifact, with the deleted ones when `deleted`.
    ///
    /// # Errors
    /// The store can't be read.
    fn list(&self, deleted: bool) -> Result<Vec<Artifact>, StoreError>;
    /// # Errors
    /// The store can't be read.
    fn get(&self, slug: &SiteSlug) -> Result<Option<Artifact>, StoreError>;
    /// # Errors
    /// The store can't be read.
    fn manifest(
        &self,
        slug: &SiteSlug,
        v: VersionNo,
    ) -> Result<Option<VersionManifest>, StoreError>;
    /// A blob's bytes, as stored.
    ///
    /// # Errors
    /// No such blob.
    fn open_blob(&self, id: &BlobId) -> Result<Box<dyn Read + Send>, StoreError>;
    /// A number that changes whenever anything in the store changes.
    fn generation(&self) -> u64;
    /// The key that signs share links' path grants.
    fn grant_key(&self) -> [u8; 32];
    fn usage_bytes(&self) -> u64;
    fn quota_bytes(&self) -> u64;
    /// The blobs among `blobs` the store doesn't have.
    fn missing(&self, blobs: &[BlobId]) -> Vec<BlobId>;
    /// Stores one blob, read to its end (at most `max` bytes), and returns its id. With
    /// `expected`, a blob whose hash differs is refused and nothing is kept.
    ///
    /// # Errors
    /// Too big, the wrong hash, or a write that failed.
    fn put_blob(
        &self,
        by: &Publisher,
        expected: Option<&BlobId>,
        max: u64,
        data: &mut dyn Read,
    ) -> Result<BlobId, StoreError>;
    /// Step 1 of a publish (see [`super::wire`]).
    ///
    /// # Errors
    /// A bad name or path, too many or too big files, or a refusal.
    fn start(&self, by: &Publisher, req: PublishStart) -> Result<PublishStarted, StoreError>;
    /// Step 3: checks every blob is there, the quota and the secret scan, then writes
    /// the version.
    ///
    /// # Errors
    /// An unknown or expired draft, a missing blob, a secret, the quota, or a refusal.
    fn finish(&self, by: &Publisher, req: PublishFinish) -> Result<Published, StoreError>;
    /// Makes `v` the live version (and clears the preview if it was `v`).
    ///
    /// # Errors
    /// No such version, or a refusal.
    fn promote(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        v: VersionNo,
    ) -> Result<Artifact, StoreError>;
    /// # Errors
    /// A refusal.
    fn set_visibility(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        vis: Visibility,
    ) -> Result<Artifact, StoreError>;
    /// # Errors
    /// The store can't be read.
    fn shares(&self, slug: &SiteSlug) -> Result<Vec<ShareLink>, StoreError>;
    /// The live share link whose token hashes to `token_hash`, with its artifact.
    ///
    /// # Errors
    /// The store can't be read.
    fn find_share(
        &self,
        token_hash: &[u8; 32],
    ) -> Result<Option<(SiteSlug, ShareLink)>, StoreError>;
    /// # Errors
    /// A refusal.
    fn create_share(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        link: ShareLink,
    ) -> Result<ShareLink, StoreError>;
    /// # Errors
    /// No such link, or a refusal.
    fn revoke_share(&self, by: &Publisher, slug: &SiteSlug, id: &str) -> Result<(), StoreError>;
    /// # Errors
    /// The store can't be read.
    fn comments(&self, slug: &SiteSlug) -> Result<Vec<Comment>, StoreError>;
    /// # Errors
    /// Too long, too many, an unknown version or path, a secret, or a refusal.
    fn add_comment(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        c: NewComment,
    ) -> Result<Comment, StoreError>;
    /// # Errors
    /// No such comment, or a refusal.
    fn resolve_comment(
        &self,
        by: &Publisher,
        slug: &SiteSlug,
        id: &str,
        resolved: bool,
    ) -> Result<(), StoreError>;
    /// # Errors
    /// The store can't be read.
    fn domains(&self) -> Result<Vec<Domain>, StoreError>;
    /// Adds a domain, or replaces the one of the same name.
    ///
    /// # Errors
    /// A wildcard aimed at one artifact, or a refusal.
    fn upsert_domain(&self, by: &Publisher, d: Domain) -> Result<(), StoreError>;
    /// # Errors
    /// A refusal.
    fn remove_domain(&self, by: &Publisher, name: &str) -> Result<(), StoreError>;
    /// # Errors
    /// No such domain or artifact, a wildcard aimed at one artifact, or a refusal.
    fn attach_domain(
        &self,
        by: &Publisher,
        name: &str,
        target: DomainTarget,
    ) -> Result<(), StoreError>;
    /// Moves an artifact to Recently deleted.
    ///
    /// # Errors
    /// A refusal.
    fn delete(&self, by: &Publisher, slug: &SiteSlug) -> Result<(), StoreError>;
    /// # Errors
    /// A refusal.
    fn restore(&self, by: &Publisher, slug: &SiteSlug) -> Result<(), StoreError>;
    /// Removes for good what was deleted more than 30 days before `now`.
    ///
    /// # Errors
    /// The store can't be changed.
    fn purge_expired(&self, now: u64) -> Result<usize, StoreError>;
    /// Removes blobs no version names that are more than an hour old.
    ///
    /// # Errors
    /// The store can't be read.
    fn gc(&self) -> Result<GcReport, StoreError>;
}
