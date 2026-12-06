//! The hub's Artifacts as this machine sees them: where it reads them from
//! ([`ArtifactSource`], the hub's `/api/artifacts/*` over HTTP in [`crate::http`]) and the
//! read-only copy it keeps of every live and preview version ([`mirror`]).

pub mod mirror;

use mixtape_core::artifacts::wire::ArtifactIndex;
use mixtape_core::artifacts::{BlobId, SiteSlug, VersionManifest, VersionNo};

/// The hub's answer to "what is there now", given the tag of the last answer.
#[derive(Debug)]
pub enum Index {
    /// Nothing changed since `etag`.
    NotModified,
    /// What is there, and the tag to send next time.
    Fresh {
        etag: Option<String>,
        index: ArtifactIndex,
    },
}

/// Where the mirror reads the hub's Artifacts.
pub trait ArtifactSource {
    /// `GET /api/artifacts/index`, with `If-None-Match: etag` when given.
    ///
    /// # Errors
    /// The hub is unreachable or refused, in words.
    fn index(&self, etag: Option<&str>) -> Result<Index, String>;

    /// `GET /api/artifacts/<slug>/v/<n>`.
    ///
    /// # Errors
    /// The hub is unreachable or refused, in words.
    fn manifest(&self, slug: &SiteSlug, v: VersionNo) -> Result<VersionManifest, String>;

    /// `GET /api/artifacts/blob/<sha>`: the bytes, at most `limit` of them. The caller
    /// checks them against `id`.
    ///
    /// # Errors
    /// The hub is unreachable, refused or sent more than `limit` bytes.
    fn blob(&self, id: &BlobId, limit: u64) -> Result<Vec<u8>, String>;
}
