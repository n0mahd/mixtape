//! The JSON the hub's upload endpoints, the CLI and the MCP server share. A publish is
//! three steps: `start` names every file by hash and size and learns which blobs the hub
//! lacks; the client sends those; `finish` writes the version.

use serde::{Deserialize, Serialize};

use super::{Artifact, BlobId, Target, VersionNo, Visibility};

/// One file a publish will hold.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WireFile {
    pub path: String,
    pub sha256: BlobId,
    pub size: u64,
}

/// Step 1: what the version will hold.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PublishStart {
    pub slug: String,
    #[serde(default)]
    pub title: Option<String>,
    #[serde(default)]
    pub description: Option<String>,
    pub files: Vec<WireFile>,
    /// The text of `mixtape-artifact.json` or `sf.jsonc`, when the upload had one.
    #[serde(default)]
    pub config: Option<String>,
    #[serde(default)]
    pub message: Option<String>,
    #[serde(default)]
    pub target: Target,
}

/// The hub's answer to step 1.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PublishStarted {
    pub draft: String,
    /// Blobs to send before `finish`.
    pub missing: Vec<BlobId>,
    /// Config entries that were ignored, and why.
    pub warnings: Vec<String>,
}

/// Step 3.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PublishFinish {
    pub draft: String,
}

/// The version written.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Published {
    pub slug: String,
    pub version: VersionNo,
    /// Where it landed, which for an agent may be Preview though Live was asked.
    pub target: Target,
    pub total_bytes: u64,
    pub new_bytes: u64,
    #[serde(default)]
    pub warnings: Vec<String>,
}

/// One row of a listing.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ArtifactSummary {
    pub slug: String,
    pub title: String,
    pub visibility: Visibility,
    pub live: Option<VersionNo>,
    pub preview: Option<VersionNo>,
    pub latest: u32,
    pub updated_at: u64,
    pub shares: usize,
    pub deleted: bool,
}

impl ArtifactSummary {
    #[must_use]
    pub fn of(a: &Artifact, shares: usize) -> Self {
        Self {
            slug: a.slug.to_string(),
            title: a.title.clone(),
            visibility: a.visibility,
            live: a.live,
            preview: a.preview,
            latest: a.latest,
            updated_at: a.updated_at,
            shares,
            deleted: a.deleted_at.is_some(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct ArtifactIndex {
    pub artifacts: Vec<ArtifactSummary>,
    pub usage_bytes: u64,
    pub quota_bytes: u64,
}

/// `POST …/promote`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Promote {
    pub version: VersionNo,
}

/// A new comment.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct NewComment {
    pub version: VersionNo,
    #[serde(default)]
    pub path: Option<String>,
    pub body: String,
    #[serde(default)]
    pub reply_to: Option<String>,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_start_reads_with_defaults() {
        let s: PublishStart = serde_json::from_str(&format!(
            r#"{{"slug":"x","files":[{{"path":"index.html","sha256":"{}","size":3}}]}}"#,
            "ab".repeat(32)
        ))
        .unwrap();
        assert_eq!(s.target, Target::Live);
        assert_eq!(s.files[0].size, 3);
        assert!(s.config.is_none());
    }
}
