//! The Release context: numbered snapshots of what goes out to machines (decision 0007).
//!
//! The hub prepares a [`Manifest`]; the owner signs its digest with a passkey; each
//! machine's client checks the signature, that the number only goes up, and that what it
//! fetched from git matches the pinned trees. The hub can't sign, so a compromised hub
//! can't push changes. Pure types and rules here; signing and checking live in adapters.

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};

use crate::kernel::{Slug, TreeHash};

/// The manifest format. Bumped when a field changes meaning; clients refuse newer formats.
/// Adding a field old clients can safely ignore (such as `projects`) doesn't bump it: a
/// bump would make every older client refuse every update until it is upgraded.
pub const FORMAT: u32 = 1;

/// Maximum lifetime of a bounded passkey delegation (one year plus a leap day, in
/// seconds). A delegation may instead carry no expiry at all ([`DelegationLifetime::Never`]),
/// which only the owner's passkey can grant; it ends with a revocation epoch
/// ([`Manifest::delegations_not_before`]).
pub const MAX_DELEGATION_TTL: u64 = 366 * 86_400;

/// The lifetimes a background sync delegation can carry (decision "Configurable
/// background sync key lifetime"). Since decision 0108 (seamless background sync) the hub
/// issues only never-expiring delegations, ended by Pause sync: the default is
/// [`Never`](Self::Never). The bounded ones stay for scripts and older delegations.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum DelegationLifetime {
    #[serde(rename = "24h")]
    Day,
    #[serde(rename = "1w")]
    Week,
    #[serde(rename = "3m")]
    ThreeMonths,
    #[serde(rename = "1y")]
    Year,
    #[default]
    #[serde(rename = "never")]
    Never,
}

impl DelegationLifetime {
    /// Every lifetime, shortest first, as Settings lists them.
    pub const ALL: [Self; 5] = [
        Self::Day,
        Self::Week,
        Self::ThreeMonths,
        Self::Year,
        Self::Never,
    ];

    /// The short name forms and settings use (`24h`, `1w`, `3m`, `1y`, `never`).
    #[must_use]
    pub fn key(self) -> &'static str {
        match self {
            Self::Day => "24h",
            Self::Week => "1w",
            Self::ThreeMonths => "3m",
            Self::Year => "1y",
            Self::Never => "never",
        }
    }

    /// The lifetime a [`key`](Self::key) names.
    #[must_use]
    pub fn from_key(key: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|l| l.key() == key)
    }

    /// Seconds until expiry, or `None` for a delegation that never expires.
    #[must_use]
    pub fn ttl_secs(self) -> Option<u64> {
        match self {
            Self::Day => Some(86_400),
            Self::Week => Some(7 * 86_400),
            Self::ThreeMonths => Some(90 * 86_400),
            Self::Year => Some(365 * 86_400),
            Self::Never => None,
        }
    }

    /// The owner-facing name ("24 hours", "Never expire").
    #[must_use]
    pub fn label(self) -> &'static str {
        match self {
            Self::Day => "24 hours",
            Self::Week => "1 week",
            Self::ThreeMonths => "3 months",
            Self::Year => "1 year",
            Self::Never => "Never expire",
        }
    }
}

/// Domain-separation prefix hashed before [`Delegation`] bytes when computing the WebAuthn
/// challenge, so a delegation assertion can never be confused with a release [`Manifest`]
/// assertion (`SHA-256(manifest_bytes)`).
pub const DELEGATION_CHALLENGE_DOMAIN: &[u8] = b"mixtape-delegation-v1\0";

/// FIPS 204 ML-DSA-87 domain-separation context (`<= 255` bytes) used when signing and
/// verifying hybrid `Ed25519 + ML-DSA-87` release signatures.
pub const ML_DSA_RELEASE_CONTEXT: &[u8] = b"mixtape-release-v1";

/// Raw Ed25519 public key length in bytes.
pub const ED25519_PUBLIC_KEY_LEN: usize = 32;
/// Raw FIPS 204 ML-DSA-87 public key length in bytes.
pub const ML_DSA_87_PUBLIC_KEY_LEN: usize = 2592;
/// Raw hybrid `Ed25519 || ML-DSA-87` public key length in bytes (`32 + 2592 = 2624`).
pub const HYBRID_ML_DSA_87_PUBLIC_KEY_LEN: usize =
    ED25519_PUBLIC_KEY_LEN + ML_DSA_87_PUBLIC_KEY_LEN;

/// Raw Ed25519 signature length in bytes.
pub const ED25519_SIGNATURE_LEN: usize = 64;
/// Raw FIPS 204 ML-DSA-87 signature length in bytes.
pub const ML_DSA_87_SIGNATURE_LEN: usize = 4627;
/// Raw hybrid `Ed25519 || ML-DSA-87` signature length in bytes (`64 + 4627 = 4691`).
pub const HYBRID_ML_DSA_87_SIGNATURE_LEN: usize = ED25519_SIGNATURE_LEN + ML_DSA_87_SIGNATURE_LEN;

/// What a passkey delegation permits.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum DelegationScope {
    /// Routine background updates only: skills, instructions, memory, placements, and
    /// non-executing commands/subagents. Never hooks, MCP servers, key changes, project
    /// remote changes, executable scripts, symlinks, or scanner-flagged content. Kept so
    /// delegations signed before decision 0108 keep their meaning.
    RoutineOnly,
    /// Seamless background sync (decision 0108): every content and config change (skills,
    /// instructions, memory, hooks, MCP servers, scripts, projects, sources), including
    /// the first update a newly paired machine takes. Never a change to the trusted owner
    /// passkeys or to the mixtaped builds machines run: those always need the owner's own
    /// passkey signature over the update.
    #[serde(rename = "full")]
    Full,
}

/// An owner-authorised delegation granting an ephemeral hub key (hybrid
/// `Ed25519 + ML-DSA-87`, or legacy classical Ed25519 when `delegate_alg` is absent)
/// permission to sign updates until `expires_at` (or, when that is absent, until a newer
/// owner-signed update revokes it). Serialised once; the owner's passkey signs
/// `SHA-256(DELEGATION_CHALLENGE_DOMAIN || bytes)`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Delegation {
    pub format: u32,
    /// The hub's origin; the owner's passkey assertion is checked against it.
    pub hub: String,
    /// Base64url (unpadded) public key of the ephemeral delegate: 32-byte Ed25519 when
    /// `delegate_alg` is `None`/`"eddsa"`, or 2624-byte `Ed25519 (32) || ML-DSA-87 (2592)`
    /// when `delegate_alg` is `Some("ed25519+ml-dsa-87")`.
    pub delegate_public_key: String,
    /// Algorithm of `delegate_public_key` ([`KeyAlg`]). Omitted when `None` so existing
    /// classical Ed25519 delegations keep byte-for-byte identical JSON and default to
    /// [`KeyAlg::EdDsa`]. Covered by the owner's passkey signature, so a compromised hub
    /// cannot downgrade or swap a hybrid post-quantum delegation key.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub delegate_alg: Option<String>,
    /// Seconds since the Unix epoch when the delegation was issued.
    pub issued_at: u64,
    /// Seconds since the Unix epoch when the delegation expires. `None` (left out of the
    /// JSON) means it never expires; `Some` serialises exactly as the plain integer did, so
    /// bounded delegations keep their bytes. Either way it is inside the owner-signed bytes,
    /// so the hub can't extend or drop it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expires_at: Option<u64>,
    pub scope: DelegationScope,
}

impl Delegation {
    /// The signature algorithm of [`Self::delegate_public_key`].
    ///
    /// Legacy delegations omit `delegate_alg` and default to [`KeyAlg::EdDsa`]. Returns
    /// `None` if `delegate_alg` names an algorithm this build does not recognise.
    #[must_use]
    pub fn delegate_key_alg(&self) -> Option<KeyAlg> {
        match self.delegate_alg.as_deref() {
            None => Some(KeyAlg::EdDsa),
            Some(alg) => KeyAlg::from_name(alg),
        }
    }
}

/// A serialised [`Delegation`] together with the owner passkey assertion over
/// `SHA-256(DELEGATION_CHALLENGE_DOMAIN || bytes)`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct SignedDelegation {
    /// Exact JSON bytes of the [`Delegation`] that the owner's passkey signed.
    pub bytes: Vec<u8>,
    /// Owner passkey WebAuthn assertion with challenge
    /// `SHA-256(DELEGATION_CHALLENGE_DOMAIN || bytes)`.
    pub signature: Signature,
}

/// A release signature produced by an ephemeral delegate key (hybrid `Ed25519 + ML-DSA-87`
/// or legacy Ed25519) backed by an owner-signed [`SignedDelegation`].
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct DelegatedSignature {
    pub delegation: SignedDelegation,
    /// Base64url (unpadded) signature over `SHA-256(manifest_bytes)`: 64-byte Ed25519 for
    /// legacy delegations, or 4691-byte `Ed25519 (64) || ML-DSA-87 (4627)` for hybrid
    /// post-quantum delegations.
    pub signature: String,
}

/// How a verified release was authorised.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum TrustLevel {
    /// Signed directly by an enrolled owner passkey.
    Owner,
    /// Signed by an ephemeral key authorised under an owner-signed delegation of `scope`;
    /// `expires_at` is `None` when that delegation never expires.
    Delegated {
        expires_at: Option<u64>,
        scope: DelegationScope,
    },
}

/// Which store repo a source is.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case", tag = "kind", content = "name")]
pub enum SourceId {
    Knowledge,
    PublicSkills,
    Project(Slug),
}

/// A git object id (commit): 40 or 64 lowercase hex digits.
#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(try_from = "String", into = "String")]
pub struct CommitId(String);

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("invalid commit id {0:?}")]
pub struct InvalidCommitId(String);

impl CommitId {
    /// # Errors
    /// Unless the value is 40 or 64 lowercase hex digits.
    pub fn new(value: impl Into<String>) -> Result<Self, InvalidCommitId> {
        let value = value.into();
        let hex = value
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
        if hex && matches!(value.len(), 40 | 64) {
            Ok(Self(value))
        } else {
            Err(InvalidCommitId(value))
        }
    }

    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

impl TryFrom<String> for CommitId {
    type Error = InvalidCommitId;
    fn try_from(value: String) -> Result<Self, Self::Error> {
        Self::new(value)
    }
}

impl From<CommitId> for String {
    fn from(c: CommitId) -> Self {
        c.0
    }
}

impl SourceId {
    /// The name of a source in paths and URLs: its local copy's folder on a machine and
    /// its segment in the hub's `/api/source/{key}/{commit}`.
    #[must_use]
    pub fn key(&self) -> String {
        match self {
            Self::Knowledge => "knowledge".to_owned(),
            Self::PublicSkills => "public-skills".to_owned(),
            Self::Project(slug) => format!("project-{slug}"),
        }
    }

    /// The source a [`key`](Self::key) names.
    #[must_use]
    pub fn from_key(key: &str) -> Option<Self> {
        match key {
            "knowledge" => Some(Self::Knowledge),
            "public-skills" => Some(Self::PublicSkills),
            _ => Slug::new(key.strip_prefix("project-")?)
                .ok()
                .map(Self::Project),
        }
    }
}

/// One repo pinned by a release: where else to fetch it and exactly what must arrive.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Source {
    pub id: SourceId,
    /// A git remote the client may fetch from when the hub can't serve the tree. None
    /// when the owner's repo has no remote: machines then fetch only from the hub. Left
    /// out of the JSON when None, so manifests that have one read as before. Untrusted
    /// either way: the tree hash is what counts.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remote: Option<String>,
    pub commit: CommitId,
    pub tree: TreeHash,
}

impl Source {
    /// Whether `self` and `other` describe the exact same source repository and metadata
    /// (every field other than `commit` and `tree`). Used to freeze source identities
    /// across delegated updates.
    #[must_use]
    pub fn same_identity(&self, other: &Self) -> bool {
        let Self {
            id,
            remote,
            commit: _,
            tree: _,
        } = self;
        id == &other.id && remote == &other.remote
    }
}

/// An owner passkey's public key, so clients can check later releases. A release can add
/// or drop keys; the client only trusts a new set once a release signed by a key it
/// already trusts carries it. The one owner-key type: the hub's signer makes these,
/// manifests and mixtaped's state carry them, and `mixtape-verify` checks signatures with them.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct OwnerKey {
    /// Credential id, base64url without padding.
    pub credential_id: String,
    /// `es256`, `eddsa`, or `ed25519+ml-dsa-87` ([`KeyAlg`]). Kept as text so a key of a
    /// kind this build doesn't know is carried along and ignored rather than refusing the
    /// whole release.
    pub alg: String,
    /// The raw public key, base64url without padding: P-256 uncompressed SEC1 (65 bytes)
    /// for ES256, 32 bytes for Ed25519, or 2624 bytes (`Ed25519 (32) || ML-DSA-87 (2592)`)
    /// for hybrid `ed25519+ml-dsa-87`.
    pub public_key: String,
    /// The owner's name for it, such as "Laptop".
    pub name: String,
}

impl OwnerKey {
    /// The key's algorithm, if this build knows it.
    #[must_use]
    pub fn key_alg(&self) -> Option<KeyAlg> {
        KeyAlg::from_name(&self.alg)
    }
}

/// The signature algorithms an owner or delegate key may use.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum KeyAlg {
    /// ECDSA over P-256 with SHA-256 (COSE -7).
    Es256,
    /// Ed25519 (COSE -8).
    EdDsa,
    /// Hybrid classical Ed25519 + post-quantum FIPS 204 ML-DSA-87 (CNSA 2.0 Level 5).
    /// Public key: `32-byte Ed25519 || 2592-byte ML-DSA-87` (`2624` bytes).
    /// Signature: `64-byte Ed25519 || 4627-byte ML-DSA-87` (`4691` bytes).
    #[serde(rename = "ed25519+ml-dsa-87")]
    Ed25519MlDsa87,
}

impl KeyAlg {
    /// The name [`OwnerKey::alg`] and [`Delegation::delegate_alg`] hold.
    #[must_use]
    pub fn name(self) -> &'static str {
        match self {
            KeyAlg::Es256 => "es256",
            KeyAlg::EdDsa => "eddsa",
            KeyAlg::Ed25519MlDsa87 => "ed25519+ml-dsa-87",
        }
    }

    #[must_use]
    pub fn from_name(name: &str) -> Option<Self> {
        match name {
            "es256" => Some(KeyAlg::Es256),
            "eddsa" => Some(KeyAlg::EdDsa),
            "ed25519+ml-dsa-87" => Some(KeyAlg::Ed25519MlDsa87),
            _ => None,
        }
    }
}

/// A registered project, so each machine can find its own checkouts of it (decision
/// 0027). Not pinned: a project's content is the project's (decision 0003), and its
/// remote only identifies it.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
pub struct ProjectRef {
    pub name: Slug,
    /// The project's git remote, without any credentials ([`without_credentials`]).
    pub remote: String,
}

/// What a release says. Serialised once by the hub; the exact bytes are what get signed
/// and shipped, so nobody re-serialises it before checking the digest.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Manifest {
    pub format: u32,
    pub number: u64,
    /// Seconds since the Unix epoch.
    pub created: u64,
    /// The hub's origin; passkey signatures are checked against it.
    pub hub: String,
    pub sources: Vec<Source>,
    pub owner_keys: Vec<OwnerKey>,
    /// Registered projects, by name. Last, and left out when empty, so a manifest without
    /// projects has the same bytes as before the field existed; older clients ignore it.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub projects: Vec<ProjectRef>,
    /// Optional client-side delegation revocation epoch (Unix seconds). When present in an
    /// owner-signed update, clients advance their stored cutoff monotonically and reject any
    /// delegated release whose `Delegation::issued_at` is strictly less than this timestamp.
    /// Omitted when `None` for full backward compatibility.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub delegations_not_before: Option<u64>,
    /// The mixtaped builds machines should run, by target ([`CLIENT_TARGETS`]). Only the
    /// owner's passkey changes them: a delegated update carries the previous ones forward
    /// unchanged, and machines refuse one that doesn't. Left out when empty, so updates
    /// without builds keep their bytes; older clients ignore the field.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub client_builds: BTreeMap<String, ClientBuild>,
}

/// The machines mixtaped is built for, as they name a build (`mixtaped-<target>` in the
/// hub's `dist/` folder) and as keys of [`Manifest::client_builds`].
pub const CLIENT_TARGETS: [&str; 4] = [
    "linux-x86_64",
    "linux-aarch64",
    "macos-aarch64",
    "macos-x86_64",
];

/// One mixtaped build an update names, by the SHA-256 of its exact bytes. Only an update the
/// owner's passkey signed may change these (decision "Signed self-updating mixtaped"): a
/// machine swaps its own client only for a build whose digest the owner signed.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ClientBuild {
    /// 64 lowercase hex digits.
    pub sha256: String,
    /// The build's version, when the hub knows it. Shown only; the digest is what counts.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub version: Option<String>,
}

impl ClientBuild {
    /// The first 16 hex digits, the name of the build's folder on a machine.
    #[must_use]
    pub fn prefix(&self) -> &str {
        self.sha256.get(..16).unwrap_or(&self.sha256)
    }
}

/// Whether `text` is a SHA-256 in the form [`ClientBuild::sha256`] holds.
#[must_use]
pub fn is_sha256_hex(text: &str) -> bool {
    text.len() == 64
        && text
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

/// The remote as machines may see it in an update. A user name alone is dropped from
/// `http(s)` addresses (it may be a token) and kept for SSH, which needs it. None when the
/// address holds a password or token (`user:secret@`), which must never go into an update.
/// Paths and scp-style `git@host:path` carry no password and are returned as they are.
#[must_use]
pub fn without_credentials(remote: &str) -> Option<String> {
    let Some((scheme, rest)) = remote.split_once("://") else {
        return Some(remote.to_owned());
    };
    let authority_end = rest.find(['/', '?', '#']).unwrap_or(rest.len());
    let (authority, path) = rest.split_at(authority_end);
    let Some((userinfo, host)) = authority.rsplit_once('@') else {
        return Some(remote.to_owned());
    };
    if userinfo.contains(':') {
        return None;
    }
    let ssh = matches!(
        scheme.to_ascii_lowercase().as_str(),
        "ssh" | "git+ssh" | "ssh+git"
    );
    if ssh {
        Some(remote.to_owned())
    } else {
        Some(format!("{scheme}://{host}{path}"))
    }
}

/// What every way of writing one repo's remote has in common, to tell whether two
/// remotes are the same repo: `git@host:o/r.git`, `ssh://git@host/o/r`,
/// `https://host/o/r/` all give `host/o/r`; a local path gives itself. The host is
/// compared without case, user and port; the path without a `.git` suffix or trailing
/// slash.
#[must_use]
pub fn remote_key(remote: &str) -> String {
    let r = remote.trim();
    let schemes = [
        "ssh://",
        "git+ssh://",
        "ssh+git://",
        "git://",
        "https://",
        "http://",
    ];
    let (host, path) = if let Some(rest) = schemes.iter().find_map(|s| r.strip_prefix(s)) {
        let (authority, path) = rest.split_once('/').unwrap_or((rest, ""));
        (Some(authority), path)
    } else if let Some(rest) = r.strip_prefix("file://") {
        (None, rest)
    } else {
        match r.split_once(':') {
            // scp-like `[user@]host:path`, unless the part before ':' looks like a path.
            Some((authority, path)) if !authority.contains('/') && !authority.is_empty() => {
                (Some(authority), path)
            }
            _ => (None, r),
        }
    };
    let mut path = path.trim_end_matches('/');
    path = path
        .strip_suffix(".git")
        .unwrap_or(path)
        .trim_end_matches('/');
    match host {
        Some(authority) => {
            let host = authority.rsplit('@').next().unwrap_or(authority);
            let host = host.split(':').next().unwrap_or(host).to_ascii_lowercase();
            format!("{host}/{}", path.trim_start_matches('/'))
        }
        None => path.to_owned(),
    }
}

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum ReleaseRejected {
    #[error("release format {0} is newer than this client understands")]
    NewerFormat(u32),
    #[error("release {got} isn't newer than release {applied}, which is already applied")]
    NotNewer { applied: u64, got: u64 },
    #[error("release lists no owner keys, so nothing after it could be trusted")]
    NoKeys,
    #[error("release lists the same source twice")]
    DuplicateSource,
    #[error("release was signed for hub {got}, not {expected}")]
    WrongHub { expected: String, got: String },
    #[error("release names a mixtaped build for an unknown target {0:?}")]
    UnknownClientTarget(String),
    #[error("release names a mixtaped build for {0} whose SHA-256 isn't 64 lowercase hex digits")]
    BadClientDigest(String),
}

impl Manifest {
    /// The rules a client applies after the signature checks out: a format it knows,
    /// the hub it paired with, a number above the last one it applied (no replays or
    /// rollbacks), at least one key, each source once, and client builds only for known
    /// targets with well-formed digests.
    ///
    /// # Errors
    /// The first rule the release breaks.
    pub fn check(&self, hub: &str, last_applied: Option<u64>) -> Result<(), ReleaseRejected> {
        if self.format > FORMAT {
            return Err(ReleaseRejected::NewerFormat(self.format));
        }
        if self.hub != hub {
            return Err(ReleaseRejected::WrongHub {
                expected: hub.to_owned(),
                got: self.hub.clone(),
            });
        }
        if let Some(applied) = last_applied
            && self.number <= applied
        {
            return Err(ReleaseRejected::NotNewer {
                applied,
                got: self.number,
            });
        }
        if self.owner_keys.is_empty() {
            return Err(ReleaseRejected::NoKeys);
        }
        let mut ids: Vec<&SourceId> = self.sources.iter().map(|s| &s.id).collect();
        ids.sort();
        if ids.windows(2).any(|w| w[0] == w[1]) {
            return Err(ReleaseRejected::DuplicateSource);
        }
        for (target, build) in &self.client_builds {
            if !CLIENT_TARGETS.contains(&target.as_str()) {
                return Err(ReleaseRejected::UnknownClientTarget(target.clone()));
            }
            if !is_sha256_hex(&build.sha256) {
                return Err(ReleaseRejected::BadClientDigest(target.clone()));
            }
        }
        Ok(())
    }

    #[must_use]
    pub fn source(&self, id: &SourceId) -> Option<&Source> {
        self.sources.iter().find(|s| &s.id == id)
    }
}

/// A release as stored and shipped: the manifest's exact bytes and either the owner's
/// passkey assertion (`signature`) or an owner-delegated ephemeral signature (`delegated`)
/// over their digest.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct SignedRelease {
    pub number: u64,
    /// The manifest's JSON, base64url without padding: these bytes are what was signed.
    pub manifest: String,
    /// Owner passkey WebAuthn assertion over `SHA-256(manifest_bytes)`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub signature: Option<Signature>,
    /// Timed routine-only delegation and Ed25519 signature over `SHA-256(manifest_bytes)`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub delegated: Option<DelegatedSignature>,
}

impl SignedRelease {
    /// Builds an owner-signed release.
    #[must_use]
    pub fn owner(number: u64, manifest: String, signature: Signature) -> Self {
        Self {
            number,
            manifest,
            signature: Some(signature),
            delegated: None,
        }
    }

    /// Builds a delegated release.
    #[must_use]
    pub fn delegated(number: u64, manifest: String, delegated: DelegatedSignature) -> Self {
        Self {
            number,
            manifest,
            signature: None,
            delegated: Some(delegated),
        }
    }
}

/// A WebAuthn assertion, fields base64url without padding.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Signature {
    pub credential_id: String,
    pub authenticator_data: String,
    pub client_data_json: String,
    pub signature: String,
}

/// A short code for an update's exact bytes, from the SHA-256 of its manifest: the first
/// four bytes as two groups of hex ("4F2A 9C1B"). The hub's check page and Local Mixtape show
/// it so the owner can see both mean the same update. It is a check against mix-ups, not
/// against a hub that is taken over (which can show any code).
#[must_use]
pub fn check_code(digest: &[u8]) -> String {
    let hex = digest.iter().take(4).fold(String::new(), |mut s, b| {
        use std::fmt::Write as _;
        let _ = write!(s, "{b:02X}");
        s
    });
    match hex.split_at_checked(4) {
        Some((a, b)) => format!("{a} {b}"),
        None => hex,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn manifest(number: u64) -> Manifest {
        Manifest {
            format: FORMAT,
            number,
            created: 0,
            hub: "https://hub.example".into(),
            sources: vec![Source {
                id: SourceId::Knowledge,
                remote: Some("https://git.example/k.git".into()),
                commit: CommitId::new("a".repeat(40)).unwrap(),
                tree: TreeHash::new("b".repeat(40)).unwrap(),
            }],
            owner_keys: vec![OwnerKey {
                credential_id: "id".into(),
                alg: "es256".into(),
                public_key: "pk".into(),
                name: "Laptop".into(),
            }],
            projects: Vec::new(),
            delegations_not_before: None,
            client_builds: BTreeMap::new(),
        }
    }

    /// The manifest as a client from before `projects` knew it.
    #[derive(Debug, PartialEq, serde::Deserialize)]
    struct OldManifest {
        format: u32,
        number: u64,
        created: u64,
        hub: String,
        sources: Vec<Source>,
        owner_keys: Vec<OwnerKey>,
    }

    /// A manifest as a client from before `projects` serialised it.
    const OLD: &str = r#"{"format":1,"number":3,"created":0,"hub":"https://hub.example","sources":[{"id":{"kind":"knowledge"},"remote":"https://git.example/k.git","commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","tree":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}],"owner_keys":[{"credential_id":"id","alg":"es256","public_key":"pk","name":"Laptop"}]}"#;

    #[test]
    fn manifests_without_projects_keep_their_bytes() {
        let old: Manifest = serde_json::from_str(OLD).unwrap();
        assert_eq!(old.projects, Vec::new());
        assert_eq!(old, manifest(3));
        assert_eq!(
            serde_json::to_string(&old).unwrap(),
            OLD,
            "same bytes as before"
        );

        let mut m = manifest(4);
        m.projects.push(ProjectRef {
            name: Slug::new("shop").unwrap(),
            remote: "git@git.example:o/shop.git".into(),
        });
        let bytes = serde_json::to_vec(&m).unwrap();
        assert_eq!(bytes, serde_json::to_vec(&m.clone()).unwrap());
        let text = String::from_utf8(bytes).unwrap();
        assert!(
            text.ends_with(
                r#""projects":[{"name":"shop","remote":"git@git.example:o/shop.git"}]}"#
            ),
            "{text}"
        );
        // An older client reads the same bytes and ignores the field.
        let old: OldManifest = serde_json::from_str(&text).unwrap();
        assert_eq!((old.format, old.number), (FORMAT, 4));
        assert_eq!(old.sources, m.sources);
    }

    #[test]
    fn remotes_of_one_repo_share_a_key() {
        let key = "github.com/owner/repo";
        for r in [
            "git@github.com:owner/repo.git",
            "git@github.com:owner/repo",
            "ssh://git@github.com/owner/repo.git",
            "ssh://git@github.com:22/owner/repo/",
            "https://github.com/owner/repo",
            "https://GitHub.com/owner/repo.git/",
            "https://user:token@github.com/owner/repo.git",
            "git://github.com/owner/repo",
        ] {
            assert_eq!(remote_key(r), key, "{r}");
        }
        assert_eq!(remote_key("/srv/git/repo.git"), "/srv/git/repo");
        assert_eq!(remote_key("file:///srv/git/repo/"), "/srv/git/repo");
        assert_ne!(remote_key("git@github.com:owner/other"), key);
        assert_ne!(remote_key("git@gitlab.com:owner/repo"), key);
    }

    #[test]
    fn credentials_never_go_out() {
        assert_eq!(
            without_credentials("https://user:ghp_secret@github.com/o/r.git"),
            None,
            "a password never goes out, nor does a stripped copy that would hide it"
        );
        assert_eq!(
            without_credentials("http://token@host.example/o/r").as_deref(),
            Some("http://host.example/o/r")
        );
        for kept in ["git@github.com:o/r.git", "https://github.com/o/r", "/srv/r"] {
            assert_eq!(without_credentials(kept).as_deref(), Some(kept));
        }
    }

    #[test]
    fn numbers_only_go_up() {
        let m = manifest(5);
        assert!(m.check("https://hub.example", None).is_ok());
        assert!(m.check("https://hub.example", Some(4)).is_ok());
        assert_eq!(
            m.check("https://hub.example", Some(5)),
            Err(ReleaseRejected::NotNewer { applied: 5, got: 5 })
        );
        assert!(
            m.check("https://hub.example", Some(9)).is_err(),
            "no rollback"
        );
    }

    #[test]
    fn other_rules() {
        let mut m = manifest(1);
        assert!(matches!(
            m.check("https://other", None),
            Err(ReleaseRejected::WrongHub { .. })
        ));
        m.format = FORMAT + 1;
        assert_eq!(
            m.check("https://hub.example", None),
            Err(ReleaseRejected::NewerFormat(FORMAT + 1))
        );
        let mut m = manifest(1);
        m.owner_keys.clear();
        assert_eq!(
            m.check("https://hub.example", None),
            Err(ReleaseRejected::NoKeys)
        );
        let mut m = manifest(1);
        m.sources.push(m.sources[0].clone());
        assert_eq!(
            m.check("https://hub.example", None),
            Err(ReleaseRejected::DuplicateSource)
        );
    }

    #[test]
    fn source_ids_serialise_plainly() {
        let p = SourceId::Project(Slug::new("shop").unwrap());
        assert_eq!(
            serde_json::to_string(&p).unwrap(),
            r#"{"kind":"project","name":"shop"}"#
        );
        assert_eq!(
            serde_json::to_string(&SourceId::Knowledge).unwrap(),
            r#"{"kind":"knowledge"}"#
        );
        assert!(CommitId::new("XYZ").is_err());
        for id in [SourceId::Knowledge, SourceId::PublicSkills, p] {
            assert_eq!(SourceId::from_key(&id.key()), Some(id));
        }
        assert_eq!(SourceId::from_key("project-"), None);
        assert_eq!(SourceId::from_key("../knowledge"), None);
    }

    /// A manifest written before the remote became optional still reads, and one
    /// without a remote leaves the field out.
    #[test]
    fn the_remote_is_optional_and_old_manifests_still_read() {
        let old = r#"{"format":1,"number":3,"created":0,"hub":"https://hub.example",
            "sources":[{"id":{"kind":"knowledge"},"remote":"https://git.example/k.git",
            "commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
            "tree":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}],
            "owner_keys":[{"credential_id":"id","alg":"es256","public_key":"pk","name":"Laptop"}]}"#;
        let m: Manifest = serde_json::from_str(old).unwrap();
        assert_eq!(m, manifest(3));

        let mut none = manifest(4);
        none.sources[0].remote = None;
        let json = serde_json::to_string(&none).unwrap();
        assert!(!json.contains("remote"), "{json}");
        assert_eq!(serde_json::from_str::<Manifest>(&json).unwrap(), none);

        // What builds already out there read: with a remote, the same shape as before.
        let with = serde_json::to_value(manifest(5)).unwrap();
        assert_eq!(with["sources"][0]["remote"], "https://git.example/k.git");
    }

    #[test]
    fn delegation_and_signed_release_shapes_are_backward_compatible() {
        let sig = Signature {
            credential_id: "cred".into(),
            authenticator_data: "auth".into(),
            client_data_json: "cd".into(),
            signature: "sig".into(),
        };
        let legacy_json = r#"{"number":3,"manifest":"bWFuaWZlc3Q","signature":{"credential_id":"cred","authenticator_data":"auth","client_data_json":"cd","signature":"sig"}}"#;
        let owner = SignedRelease::owner(3, "bWFuaWZlc3Q".into(), sig.clone());
        assert_eq!(serde_json::to_string(&owner).unwrap(), legacy_json);
        assert_eq!(
            serde_json::from_str::<SignedRelease>(legacy_json).unwrap(),
            owner
        );

        let delegation = Delegation {
            format: FORMAT,
            hub: "https://hub.example".into(),
            delegate_public_key: "pk".into(),
            delegate_alg: None,
            issued_at: 1000,
            expires_at: Some(1000 + MAX_DELEGATION_TTL),
            scope: DelegationScope::RoutineOnly,
        };
        let del_json = serde_json::to_string(&delegation).unwrap();
        // A bounded expiry keeps the plain-integer bytes older clients read, and `delegate_alg`
        // is omitted when None for byte-for-byte backward compatibility.
        assert!(!del_json.contains("delegate_alg"), "{del_json}");
        assert_eq!(delegation.delegate_key_alg(), Some(KeyAlg::EdDsa));
        assert!(
            del_json.contains(&format!(r#""expires_at":{},"#, 1000 + MAX_DELEGATION_TTL)),
            "{del_json}"
        );
        assert!(del_json.contains(r#""scope":"routine-only""#), "{del_json}");
        assert_eq!(
            serde_json::from_str::<Delegation>(&del_json).unwrap(),
            delegation
        );

        let del_release = SignedRelease::delegated(
            4,
            "bWFuaWZlc3Q".into(),
            DelegatedSignature {
                delegation: SignedDelegation {
                    bytes: del_json.into_bytes(),
                    signature: sig,
                },
                signature: "ed25519sig".into(),
            },
        );
        let serialized = serde_json::to_string(&del_release).unwrap();
        assert!(!serialized.contains(r#""signature":null"#));
        assert!(serialized.contains(r#""delegated":"#));
        assert_eq!(
            serde_json::from_str::<SignedRelease>(&serialized).unwrap(),
            del_release
        );

        // L7: Unknown fields in Delegation JSON must be rejected.
        let with_extra = format!(
            r#"{{"format":1,"hub":"https://hub.example","delegate_public_key":"pk","issued_at":1000,"expires_at":{},"scope":"routine-only","extra":"nope"}}"#,
            1000 + MAX_DELEGATION_TTL
        );
        assert!(
            serde_json::from_str::<Delegation>(&with_extra).is_err(),
            "Delegation must reject unknown fields"
        );

        // A delegation that never expires leaves the field out entirely.
        let never = Delegation {
            expires_at: None,
            ..delegation.clone()
        };
        let never_json = serde_json::to_string(&never).unwrap();
        assert!(!never_json.contains("expires_at"), "{never_json}");
        assert_eq!(
            serde_json::from_str::<Delegation>(&never_json).unwrap(),
            never
        );

        // Decision 0108: a full-scope delegation names its scope "full", and a routine-only
        // one keeps the bytes it always had.
        let full = Delegation {
            scope: DelegationScope::Full,
            ..never.clone()
        };
        let full_json = serde_json::to_string(&full).unwrap();
        assert!(full_json.contains(r#""scope":"full""#), "{full_json}");
        assert_eq!(
            serde_json::from_str::<Delegation>(&full_json).unwrap(),
            full
        );

        // M4: delegations_not_before is omitted when None and round-trips when Some.
        let mut m_rev = manifest(6);
        assert!(
            !serde_json::to_string(&m_rev)
                .unwrap()
                .contains("delegations_not_before")
        );
        m_rev.delegations_not_before = Some(1_700_000_500);
        let rev_json = serde_json::to_string(&m_rev).unwrap();
        assert!(rev_json.contains(r#""delegations_not_before":1700000500"#));
        assert_eq!(serde_json::from_str::<Manifest>(&rev_json).unwrap(), m_rev);
    }

    #[test]
    fn client_builds_are_left_out_when_empty_and_checked_when_present() {
        let m = manifest(3);
        let json = serde_json::to_string(&m).unwrap();
        assert!(!json.contains("client_builds"), "{json}");
        assert_eq!(json, OLD, "an update without builds keeps its bytes");

        let mut m = manifest(4);
        m.client_builds.insert(
            "linux-x86_64".into(),
            ClientBuild {
                sha256: "ab".repeat(32),
                version: None,
            },
        );
        let json = serde_json::to_string(&m).unwrap();
        assert!(
            json.ends_with(&format!(
                r#""client_builds":{{"linux-x86_64":{{"sha256":"{}"}}}}}}"#,
                "ab".repeat(32)
            )),
            "{json}"
        );
        assert_eq!(serde_json::from_str::<Manifest>(&json).unwrap(), m);
        // An older client reads the same bytes and ignores the field.
        let old: OldManifest = serde_json::from_str(&json).unwrap();
        assert_eq!(old.number, 4);
        assert!(m.check("https://hub.example", None).is_ok());
        assert_eq!(m.client_builds["linux-x86_64"].prefix(), "abababababababab");

        let mut bad = m.clone();
        bad.client_builds.insert(
            "windows-x86_64".into(),
            ClientBuild {
                sha256: "ab".repeat(32),
                version: None,
            },
        );
        assert_eq!(
            bad.check("https://hub.example", None),
            Err(ReleaseRejected::UnknownClientTarget(
                "windows-x86_64".into()
            ))
        );
        for digest in [
            "AB".repeat(32),
            "ab".repeat(31),
            "zz".repeat(32),
            String::new(),
        ] {
            let mut bad = m.clone();
            bad.client_builds
                .get_mut("linux-x86_64")
                .unwrap()
                .sha256
                .clone_from(&digest);
            assert_eq!(
                bad.check("https://hub.example", None),
                Err(ReleaseRejected::BadClientDigest("linux-x86_64".into())),
                "{digest}"
            );
        }
    }

    #[test]
    fn lifetimes_round_trip_and_stay_within_the_bound() {
        for l in DelegationLifetime::ALL {
            assert_eq!(DelegationLifetime::from_key(l.key()), Some(l));
            assert_eq!(
                serde_json::to_string(&l).unwrap(),
                format!("\"{}\"", l.key())
            );
            if let Some(ttl) = l.ttl_secs() {
                assert!(ttl <= MAX_DELEGATION_TTL, "{l:?}");
            }
        }
        assert_eq!(DelegationLifetime::default(), DelegationLifetime::Never);
        assert_eq!(DelegationLifetime::from_key("2y"), None);
        assert_eq!(DelegationLifetime::Never.ttl_secs(), None);
    }

    #[test]
    fn hybrid_key_alg_and_delegation_alg_round_trip() {
        assert_eq!(KeyAlg::Ed25519MlDsa87.name(), "ed25519+ml-dsa-87");
        assert_eq!(
            KeyAlg::from_name("ed25519+ml-dsa-87"),
            Some(KeyAlg::Ed25519MlDsa87)
        );
        assert_eq!(
            serde_json::to_string(&KeyAlg::Ed25519MlDsa87).unwrap(),
            r#""ed25519+ml-dsa-87""#
        );
        assert_eq!(
            serde_json::from_str::<KeyAlg>(r#""ed25519+ml-dsa-87""#).unwrap(),
            KeyAlg::Ed25519MlDsa87
        );
        assert!(ML_DSA_RELEASE_CONTEXT.len() <= 255);
        assert_eq!(HYBRID_ML_DSA_87_PUBLIC_KEY_LEN, 2624);
        assert_eq!(HYBRID_ML_DSA_87_SIGNATURE_LEN, 4691);

        let legacy_json = r#"{"format":1,"hub":"https://hub.example","delegate_public_key":"pk","issued_at":1000,"scope":"full"}"#;
        let legacy: Delegation = serde_json::from_str(legacy_json).unwrap();
        assert_eq!(legacy.delegate_alg, None);
        assert_eq!(legacy.delegate_key_alg(), Some(KeyAlg::EdDsa));
        assert_eq!(
            serde_json::to_string(&legacy).unwrap(),
            legacy_json,
            "legacy classical delegation must serialize byte-for-byte identically"
        );

        let hybrid = Delegation {
            delegate_alg: Some(KeyAlg::Ed25519MlDsa87.name().to_owned()),
            ..legacy.clone()
        };
        assert_eq!(hybrid.delegate_key_alg(), Some(KeyAlg::Ed25519MlDsa87));
        let hybrid_json = serde_json::to_string(&hybrid).unwrap();
        assert!(
            hybrid_json.contains(r#""delegate_alg":"ed25519+ml-dsa-87""#),
            "{hybrid_json}"
        );
        assert_eq!(
            serde_json::from_str::<Delegation>(&hybrid_json).unwrap(),
            hybrid
        );

        let unknown = Delegation {
            delegate_alg: Some("future-pq-alg".into()),
            ..legacy
        };
        assert_eq!(unknown.delegate_key_alg(), None);
    }
}
