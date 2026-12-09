//! Offline check that a release was approved by the owner's passkey.
//!
//! [`verify_release`] is the only way to get a [`VerifiedRelease`], and it always checks
//! the signature; the hub's store takes only that type. mixtaped's apply path takes an
//! [`ApplicableRelease`]: a `VerifiedRelease`, or the exact update mixtaped applied before
//! ([`already_applied`]). So an update whose signature was never checked reaches neither.
//!
//! The owner signs a release by doing an ordinary WebAuthn assertion
//! (`navigator.credentials.get`) whose challenge is the release digest. Every
//! machine checks that assertion here against the owner keys it received at
//! pairing, with no server state (WebAuthn Level 2 §7.2, minus the sign
//! counter: replay is handled by release numbers elsewhere).
//!
//! The crate is pure: no I/O, networking or async. Inputs are public, so
//! comparisons need not be constant-time, but malformed input never panics.

use base64::Engine as _;
use base64::engine::{DecodePaddingMode, GeneralPurpose, GeneralPurposeConfig};
pub use mixtape_core::release::TrustLevel;
use mixtape_core::release::{
    DELEGATION_CHALLENGE_DOMAIN, Delegation, DelegationScope, ED25519_PUBLIC_KEY_LEN,
    ED25519_SIGNATURE_LEN, FORMAT, HYBRID_ML_DSA_87_PUBLIC_KEY_LEN, HYBRID_ML_DSA_87_SIGNATURE_LEN,
    KeyAlg, MAX_DELEGATION_TTL, ML_DSA_RELEASE_CONTEXT, Manifest, OwnerKey, ReleaseRejected,
    Signature, SignedDelegation, SignedRelease,
};
use serde::Deserialize;
use sha2::{Digest, Sha256};

/// Maximum clock skew tolerated when checking a delegation's `issued_at` (5 minutes).
const DELEGATION_CLOCK_SKEW_SECS: u64 = 300;

/// Base64url without padding on encode; padding is tolerated on decode.
const B64: GeneralPurpose = GeneralPurpose::new(
    &base64::alphabet::URL_SAFE,
    GeneralPurposeConfig::new()
        .with_encode_padding(false)
        .with_decode_padding_mode(DecodePaddingMode::Indifferent),
);

/// Authenticator data flag: user present.
const FLAG_UP: u8 = 0x01;
/// Authenticator data flag: user verified.
const FLAG_UV: u8 = 0x04;
/// rpIdHash (32) + flags (1) + signCount (4).
const AUTH_DATA_MIN_LEN: usize = 37;

/// What the assertion must have been made for.
#[derive(Clone, Copy, Debug)]
pub struct Expected<'a> {
    /// The relying party id, e.g. `mixtape.example.com`.
    pub rp_id: &'a str,
    /// The exact origin, e.g. `https://mixtape.example.com`.
    pub origin: &'a str,
    /// The raw challenge bytes (the release digest).
    pub challenge: &'a [u8],
}

/// Why an assertion was rejected.
#[derive(Clone, Debug, thiserror::Error, PartialEq, Eq)]
pub enum VerifyError {
    /// The origin or relying party to check against is empty.
    #[error("there is no hub address to check the assertion against")]
    NoHub,
    /// No owner key has the assertion's credential id.
    #[error("the assertion was made by a key that isn't an owner key")]
    UnknownKey,
    /// An input couldn't be decoded or parsed.
    #[error("malformed {0}")]
    Malformed(&'static str),
    /// `clientData.type` isn't `webauthn.get`.
    #[error("the client data isn't for an assertion")]
    WrongType,
    /// `clientData.challenge` isn't the expected challenge.
    #[error("the assertion was made for a different challenge")]
    WrongChallenge,
    /// `clientData.origin` isn't the expected origin, or the call was cross-origin.
    #[error("the assertion was made on a different origin")]
    WrongOrigin,
    /// The authenticator data's rpIdHash isn't SHA-256 of the expected rp id.
    #[error("the assertion was made for a different relying party")]
    WrongRp,
    /// The user-present flag isn't set.
    #[error("the user wasn't present")]
    NotPresent,
    /// The user-verified flag isn't set.
    #[error("the user wasn't verified")]
    NotVerified,
    /// The signature doesn't verify under the owner key.
    #[error("the signature doesn't verify")]
    BadSignature,
    /// The delegation's expiry time has passed.
    #[error("the delegation has expired")]
    DelegationExpired,
    /// The delegation was issued before a newer owner-signed revocation epoch.
    #[error("the delegation was revoked by a newer owner update")]
    DelegationRevoked,
    /// The delegation payload broke a validity rule.
    #[error("invalid delegation: {0}")]
    DelegationInvalid(&'static str),
    /// The delegation's scope doesn't allow the requested action.
    #[error("the delegation scope does not allow this action")]
    DelegationScopeExceeded,
}

/// The fields of `CollectedClientData` that the check reads. Duplicate fields
/// are rejected by serde.
#[derive(Deserialize)]
struct ClientData {
    #[serde(rename = "type")]
    type_: String,
    challenge: String,
    origin: String,
    #[serde(rename = "crossOrigin", default)]
    cross_origin: Option<bool>,
}

/// A parsed public key, ready to verify with.
enum Key {
    Es256(p256::ecdsa::VerifyingKey),
    EdDsa(ed25519_dalek::VerifyingKey),
    Ed25519MlDsa87 {
        ed25519: ed25519_dalek::VerifyingKey,
        ml_dsa: Box<ml_dsa::VerifyingKey<ml_dsa::MlDsa87>>,
    },
}

impl Key {
    fn parse(alg: KeyAlg, raw: &[u8]) -> Result<Self, VerifyError> {
        const BAD: VerifyError = VerifyError::Malformed("public key");
        match alg {
            KeyAlg::Es256 => {
                if raw.len() != 65 || raw[0] != 0x04 {
                    return Err(BAD);
                }
                p256::ecdsa::VerifyingKey::from_sec1_bytes(raw)
                    .map(Key::Es256)
                    .map_err(|_| BAD)
            }
            KeyAlg::EdDsa => {
                let bytes: &[u8; ED25519_PUBLIC_KEY_LEN] = raw.try_into().map_err(|_| BAD)?;
                ed25519_dalek::VerifyingKey::from_bytes(bytes)
                    .map(Key::EdDsa)
                    .map_err(|_| BAD)
            }
            KeyAlg::Ed25519MlDsa87 => {
                if raw.len() != HYBRID_ML_DSA_87_PUBLIC_KEY_LEN {
                    return Err(BAD);
                }
                let (ed_raw, pq_raw) = raw.split_at(ED25519_PUBLIC_KEY_LEN);
                let ed_bytes: &[u8; ED25519_PUBLIC_KEY_LEN] = ed_raw.try_into().map_err(|_| BAD)?;
                let ed25519 = ed25519_dalek::VerifyingKey::from_bytes(ed_bytes).map_err(|_| BAD)?;
                let pq_enc = ml_dsa::EncodedVerifyingKey::<ml_dsa::MlDsa87>::try_from(pq_raw)
                    .map_err(|_| BAD)?;
                let ml_dsa = Box::new(ml_dsa::VerifyingKey::<ml_dsa::MlDsa87>::decode(&pq_enc));
                Ok(Key::Ed25519MlDsa87 { ed25519, ml_dsa })
            }
        }
    }

    fn verify(&self, message: &[u8], signature: &[u8]) -> Result<(), VerifyError> {
        match self {
            Key::Es256(key) => {
                use p256::ecdsa::signature::Verifier as _;
                let sig = p256::ecdsa::Signature::from_der(signature)
                    .map_err(|_| VerifyError::Malformed("signature"))?;
                key.verify(message, &sig)
                    .map_err(|_| VerifyError::BadSignature)
            }
            Key::EdDsa(key) => {
                let bytes: &[u8; ED25519_SIGNATURE_LEN] = signature
                    .try_into()
                    .map_err(|_| VerifyError::Malformed("signature"))?;
                let sig = ed25519_dalek::Signature::from_bytes(bytes);
                key.verify_strict(message, &sig)
                    .map_err(|_| VerifyError::BadSignature)
            }
            Key::Ed25519MlDsa87 { ed25519, ml_dsa } => {
                if signature.len() != HYBRID_ML_DSA_87_SIGNATURE_LEN {
                    return Err(VerifyError::Malformed("signature"));
                }
                let (ed_raw, pq_raw) = signature.split_at(ED25519_SIGNATURE_LEN);
                let ed_bytes: &[u8; ED25519_SIGNATURE_LEN] = ed_raw
                    .try_into()
                    .map_err(|_| VerifyError::Malformed("signature"))?;
                let ed_sig = ed25519_dalek::Signature::from_bytes(ed_bytes);
                ed25519
                    .verify_strict(message, &ed_sig)
                    .map_err(|_| VerifyError::BadSignature)?;
                let pq_sig = ml_dsa::Signature::<ml_dsa::MlDsa87>::try_from(pq_raw)
                    .map_err(|_| VerifyError::BadSignature)?;
                if !ml_dsa.verify_with_context(message, ML_DSA_RELEASE_CONTEXT, &pq_sig) {
                    return Err(VerifyError::BadSignature);
                }
                Ok(())
            }
        }
    }
}

/// Checks that a delegation names a permitted delegate key algorithm (hybrid
/// `Ed25519 + ML-DSA-87` or legacy classical Ed25519).
fn delegate_alg(delegation: &Delegation) -> Result<KeyAlg, VerifyError> {
    match delegation.delegate_key_alg() {
        Some(alg @ (KeyAlg::EdDsa | KeyAlg::Ed25519MlDsa87)) => Ok(alg),
        Some(KeyAlg::Es256) | None => Err(VerifyError::DelegationInvalid(
            "unsupported delegate algorithm",
        )),
    }
}

/// Builds an owner key from a raw credential id and raw public key bytes (65-byte
/// uncompressed SEC1 for ES256, 32 bytes for Ed25519, or 2624 bytes for hybrid
/// `Ed25519 + ML-DSA-87`), checking that the key parses cleanly for `alg`.
///
/// # Errors
/// [`VerifyError::Malformed`] if the key isn't valid for `alg`.
pub fn owner_key(
    credential_id: &[u8],
    alg: KeyAlg,
    public_key: &[u8],
    name: &str,
) -> Result<OwnerKey, VerifyError> {
    Key::parse(alg, public_key)?;
    Ok(OwnerKey {
        credential_id: encode(credential_id),
        alg: alg.name().to_owned(),
        public_key: encode(public_key),
        name: name.to_owned(),
    })
}

/// Base64url-encodes bytes without padding, as [`OwnerKey`], [`Signature`] and
/// `clientData.challenge` expect.
#[must_use]
pub fn encode(bytes: &[u8]) -> String {
    B64.encode(bytes)
}

/// Decodes base64url, with or without padding.
///
/// # Errors
/// [`VerifyError::Malformed`] naming `what` if `s` isn't base64url.
fn decode(s: &str, what: &'static str) -> Result<Vec<u8>, VerifyError> {
    B64.decode(s).map_err(|_| VerifyError::Malformed(what))
}

/// Checks that `assertion` was made by one of the owner `keys`, with the user
/// present and verified, for `expected`'s relying party, origin and challenge. Keys of
/// an algorithm this build doesn't know are ignored.
///
/// The signature is checked before the contents, so a forged assertion is
/// reported as [`VerifyError::BadSignature`] whatever it claims.
///
/// # Errors
/// The first check that fails, as a [`VerifyError`].
pub fn verify(
    assertion: &Signature,
    keys: &[OwnerKey],
    expected: &Expected,
) -> Result<(), VerifyError> {
    if expected.origin.is_empty() || expected.rp_id.is_empty() {
        return Err(VerifyError::NoHub);
    }
    let credential_id = decode(&assertion.credential_id, "credential id")?;
    let (alg, owner) = keys
        .iter()
        .filter_map(|k| Some((k.key_alg()?, k)))
        .find(|(_, k)| {
            decode(&k.credential_id, "credential id").is_ok_and(|id| id == credential_id)
        })
        .ok_or(VerifyError::UnknownKey)?;
    let key = Key::parse(alg, &decode(&owner.public_key, "public key")?)?;

    let auth_data = decode(&assertion.authenticator_data, "authenticator data")?;
    let client_data_json = decode(&assertion.client_data_json, "client data")?;
    let signature = decode(&assertion.signature, "signature")?;
    if auth_data.len() < AUTH_DATA_MIN_LEN {
        return Err(VerifyError::Malformed("authenticator data"));
    }

    let mut message = Vec::with_capacity(auth_data.len() + 32);
    message.extend_from_slice(&auth_data);
    message.extend_from_slice(&Sha256::digest(&client_data_json));
    key.verify(&message, &signature)?;

    let client: ClientData = serde_json::from_slice(&client_data_json)
        .map_err(|_| VerifyError::Malformed("client data"))?;
    if client.type_ != "webauthn.get" {
        return Err(VerifyError::WrongType);
    }
    if client.challenge != encode(expected.challenge) {
        return Err(VerifyError::WrongChallenge);
    }
    if client.origin != expected.origin || client.cross_origin == Some(true) {
        return Err(VerifyError::WrongOrigin);
    }

    if auth_data[..32] != Sha256::digest(expected.rp_id.as_bytes())[..] {
        return Err(VerifyError::WrongRp);
    }
    let flags = auth_data[32];
    if flags & FLAG_UP == 0 {
        return Err(VerifyError::NotPresent);
    }
    if flags & FLAG_UV == 0 {
        return Err(VerifyError::NotVerified);
    }
    Ok(())
}

/// Converts a `COSE_Key` (CBOR, as stored by webauthn libraries) into an
/// [`OwnerKey`], for ES256 (kty 2, crv 1) and Ed25519 `EdDSA` (kty 1, crv 6). Rejects
/// anything else, including duplicate map keys and trailing bytes.
///
/// `credential_id` is base64url; it's stored without padding. `name` is the owner's name
/// for the key.
///
/// # Errors
/// [`VerifyError::Malformed`] if the id or key can't be decoded, or the key
/// isn't a valid ES256 or Ed25519 key.
pub fn owner_key_from_cose(
    credential_id: &str,
    cose: &[u8],
    name: &str,
) -> Result<OwnerKey, VerifyError> {
    use ciborium::Value;
    const BAD: VerifyError = VerifyError::Malformed("COSE key");

    let id = decode(credential_id, "credential id")?;
    let mut reader = cose;
    let value: Value = ciborium::from_reader(&mut reader).map_err(|_| BAD)?;
    if !reader.is_empty() {
        return Err(BAD);
    }
    let Value::Map(entries) = value else {
        return Err(BAD);
    };

    let mut fields: Vec<(i128, Value)> = Vec::with_capacity(entries.len());
    for (label, v) in entries {
        let Value::Integer(label) = label else {
            continue; // Text labels aren't used by the fields read here.
        };
        let label = i128::from(label);
        if fields.iter().any(|(l, _)| *l == label) {
            return Err(BAD);
        }
        fields.push((label, v));
    }
    let int = |label: i128| -> Option<i128> {
        match fields.iter().find(|(l, _)| *l == label)? {
            (_, Value::Integer(i)) => Some(i128::from(*i)),
            _ => None,
        }
    };
    let bytes = |label: i128| -> Option<&[u8]> {
        match fields.iter().find(|(l, _)| *l == label)? {
            (_, Value::Bytes(b)) => Some(b.as_slice()),
            _ => None,
        }
    };

    // COSE labels: 1 kty, 3 alg, -1 crv, -2 x, -3 y.
    let (alg, raw) = match (int(1), int(3), int(-1)) {
        (Some(2), Some(-7), Some(1)) => {
            let (x, y) = (bytes(-2).ok_or(BAD)?, bytes(-3).ok_or(BAD)?);
            if x.len() != 32 || y.len() != 32 {
                return Err(BAD);
            }
            let mut raw = Vec::with_capacity(65);
            raw.push(0x04);
            raw.extend_from_slice(x);
            raw.extend_from_slice(y);
            (KeyAlg::Es256, raw)
        }
        (Some(1), Some(-8), Some(6)) => (KeyAlg::EdDsa, bytes(-2).ok_or(BAD)?.to_vec()),
        _ => return Err(BAD),
    };
    owner_key(&id, alg, &raw, name)
}

/// The hub a signature must have been made for: its exact origin and its relying-party id.
#[derive(Clone, Copy, Debug)]
pub struct Hub<'a> {
    /// The exact origin, e.g. `https://mixtape.example.com`.
    pub origin: &'a str,
    /// The relying party id, e.g. `mixtape.example.com`.
    pub rp_id: &'a str,
}

/// An update whose passkey signature was checked, in the call that made it, against the
/// owner keys its caller passed, with its manifest read from exactly the bytes that were
/// signed.
///
/// Only [`verify_release`] makes one, and it always checks the signature: the fields are
/// private and there is no other constructor. The hub stores only these.
///
/// ```compile_fail
/// # use mixtape_core::release::{Manifest, SignedRelease};
/// fn forge(signed: SignedRelease, manifest: Manifest) -> mixtape_verify::VerifiedRelease {
///     mixtape_verify::VerifiedRelease { signed, manifest, digest: [0; 32] }
/// }
/// ```
#[derive(Clone, Debug)]
pub struct VerifiedRelease {
    signed: SignedRelease,
    manifest: Manifest,
    digest: [u8; 32],
    trust: TrustLevel,
}

impl VerifiedRelease {
    /// The release as stored and shipped: the signed bytes and their signature.
    #[must_use]
    pub fn signed(&self) -> &SignedRelease {
        &self.signed
    }

    /// The manifest, parsed from the signed bytes.
    #[must_use]
    pub fn manifest(&self) -> &Manifest {
        &self.manifest
    }

    #[must_use]
    pub fn number(&self) -> u64 {
        self.manifest.number
    }

    /// SHA-256 of the manifest bytes: the challenge the passkey or delegate signed.
    #[must_use]
    pub fn digest(&self) -> [u8; 32] {
        self.digest
    }

    /// [`Self::digest`] as lowercase hex.
    #[must_use]
    pub fn digest_hex(&self) -> String {
        hex(&self.digest)
    }

    /// Whether this release was signed directly by an owner passkey or via a delegation.
    #[must_use]
    pub fn trust_level(&self) -> TrustLevel {
        self.trust
    }
}

/// An update mixtaped may apply: one whose signature was checked now ([`VerifiedRelease`],
/// via `From`), or the very update mixtaped applied before ([`already_applied`]), whose
/// signature was checked then. mixtaped's apply path takes this; the hub's store doesn't.
///
/// ```compile_fail
/// # use mixtape_core::release::{Manifest, SignedRelease};
/// fn forge(signed: SignedRelease, manifest: Manifest) -> mixtape_verify::ApplicableRelease {
///     mixtape_verify::ApplicableRelease { signed, manifest, digest: [0; 32] }
/// }
/// ```
#[derive(Clone, Debug)]
pub struct ApplicableRelease {
    signed: SignedRelease,
    manifest: Manifest,
    digest: [u8; 32],
    trust: TrustLevel,
}

impl From<VerifiedRelease> for ApplicableRelease {
    fn from(v: VerifiedRelease) -> Self {
        Self {
            signed: v.signed,
            manifest: v.manifest,
            digest: v.digest,
            trust: v.trust,
        }
    }
}

impl ApplicableRelease {
    /// The manifest, parsed from the signed bytes.
    #[must_use]
    pub fn manifest(&self) -> &Manifest {
        &self.manifest
    }

    #[must_use]
    pub fn number(&self) -> u64 {
        self.manifest.number
    }

    /// SHA-256 of the manifest bytes, lowercase hex.
    #[must_use]
    pub fn digest_hex(&self) -> String {
        hex(&self.digest)
    }

    /// The release as stored and shipped.
    #[must_use]
    pub fn signed(&self) -> &SignedRelease {
        &self.signed
    }

    /// Whether this release was signed directly by an owner passkey or via a delegation.
    #[must_use]
    pub fn trust_level(&self) -> TrustLevel {
        self.trust
    }

    /// The manifest, for a caller that no longer needs the rest.
    #[must_use]
    pub fn into_manifest(self) -> Manifest {
        self.manifest
    }
}

fn hex(bytes: &[u8]) -> String {
    use std::fmt::Write as _;
    bytes.iter().fold(String::new(), |mut s, b| {
        let _ = write!(s, "{b:02x}");
        s
    })
}

/// Alias for [`ReleaseRefused`].
pub type ReleaseError = ReleaseRefused;

/// Why an update was refused.
#[derive(Clone, Debug, thiserror::Error, PartialEq, Eq)]
pub enum ReleaseRefused {
    #[error("its manifest isn't base64url")]
    Encoding,
    #[error("its signature was refused: {0}")]
    Signature(VerifyError),
    #[error(
        "the update must carry either an owner signature or a delegated signature, not both or neither"
    )]
    AmbiguousSignature,
    #[error(
        "the first update on a machine must be signed by an owner passkey or a full-scope delegation"
    )]
    DelegatedFirstRelease,
    #[error("a delegated update cannot change trusted owner passkeys")]
    DelegatedKeyChange,
    #[error("its manifest isn't valid: {0}")]
    Manifest(String),
    #[error("it is labelled {label} but its manifest says {manifest}")]
    Label { label: u64, manifest: u64 },
    #[error("{0}")]
    Rejected(ReleaseRejected),
    /// For [`already_applied`]: these aren't the bytes applied before.
    #[error("it isn't the update applied before")]
    NotApplied,
}

/// Extracts `(origin, rp_id)` from a hub URL such as `https://mixtape.example.ts.net:7443`.
fn parse_hub(hub: &str) -> Result<(String, String), VerifyError> {
    let (scheme, rest) = hub.split_once("://").ok_or(VerifyError::NoHub)?;
    let scheme = scheme.to_ascii_lowercase();
    if scheme != "https" && scheme != "http" {
        return Err(VerifyError::NoHub);
    }
    let authority = rest.split(['/', '?', '#']).next().unwrap_or_default();
    if authority.is_empty() || authority.contains('@') {
        return Err(VerifyError::NoHub);
    }
    let authority = authority.to_ascii_lowercase();
    let host = if let Some(v6) = authority.strip_prefix('[') {
        v6.split(']').next().unwrap_or_default().to_owned()
    } else {
        authority.split(':').next().unwrap_or_default().to_owned()
    };
    if host.is_empty() {
        return Err(VerifyError::NoHub);
    }
    Ok((format!("{scheme}://{authority}"), host))
}

/// Computes the domain-separated WebAuthn challenge for a serialised [`Delegation`]:
/// `SHA-256(DELEGATION_CHALLENGE_DOMAIN || bytes)`.
///
/// Keeping this distinct from [`Manifest`]'s bare `SHA-256(manifest_bytes)` prevents any
/// cross-protocol signature confusion between release signing and delegation authorisation.
#[must_use]
pub fn delegation_challenge(bytes: &[u8]) -> [u8; 32] {
    let mut hasher = Sha256::new();
    hasher.update(DELEGATION_CHALLENGE_DOMAIN);
    hasher.update(bytes);
    hasher.finalize().into()
}

/// Verifies an owner-signed timed delegation against `keys` for `hub` at Unix time `now`.
///
/// The owner passkey WebAuthn assertion over [`delegation_challenge`] is checked before
/// parsing the delegation payload.
///
/// Note on wall-clock trust: delegation expiry (`now >= expires_at`) and future-issuance
/// skew (`issued_at > now + 300`) rest on the verifier's (client machine's) local clock.
/// A delegation without `expires_at` never expires by the clock; only a revocation epoch
/// (`delegations_not_before`, see [`verify_delegation_at`]) ends it.
///
/// # Errors
/// The first verification or validity rule that fails.
pub fn verify_delegation(
    delegation: &SignedDelegation,
    hub: &str,
    keys: &[OwnerKey],
    now: u64,
) -> Result<Delegation, VerifyError> {
    verify_delegation_at(delegation, hub, keys, now, None)
}

/// Verifies an owner-signed timed delegation against `keys` for `hub` at Unix time `now`,
/// also enforcing an optional client-side revocation epoch `delegations_not_before`
/// (rejecting any delegation with `issued_at < cutoff` as [`VerifyError::DelegationRevoked`]).
///
/// # Errors
/// The first verification or validity rule that fails.
pub fn verify_delegation_at(
    delegation: &SignedDelegation,
    hub: &str,
    keys: &[OwnerKey],
    now: u64,
    delegations_not_before: Option<u64>,
) -> Result<Delegation, VerifyError> {
    verify_delegation_inner(delegation, hub, keys, Some(now), delegations_not_before)
}

fn verify_delegation_inner(
    delegation: &SignedDelegation,
    hub: &str,
    keys: &[OwnerKey],
    now: Option<u64>,
    delegations_not_before: Option<u64>,
) -> Result<Delegation, VerifyError> {
    let (origin, rp_id) = parse_hub(hub)?;
    let challenge = delegation_challenge(&delegation.bytes);
    let expected = Expected {
        rp_id: &rp_id,
        origin: &origin,
        challenge: &challenge,
    };
    verify(&delegation.signature, keys, &expected)?;

    let parsed: Delegation = serde_json::from_slice(&delegation.bytes)
        .map_err(|_| VerifyError::DelegationInvalid("malformed payload"))?;
    if parsed.format != FORMAT {
        return Err(VerifyError::DelegationInvalid("unsupported format"));
    }
    if parsed.hub != hub && parsed.hub != origin {
        return Err(VerifyError::DelegationInvalid("wrong hub"));
    }
    // Both scopes are known; each machine enforces what its scope allows
    // (`mixtape_client::scope`), and no delegation may change the owner keys (below).
    match parsed.scope {
        DelegationScope::RoutineOnly | DelegationScope::Full => {}
    }
    // Validate that the delegate algorithm is permitted and its public key parses cleanly.
    let alg = delegate_alg(&parsed)?;
    let pk_bytes = decode(&parsed.delegate_public_key, "delegate public key")?;
    let _ = Key::parse(alg, &pk_bytes)?;

    if let Some(expires_at) = parsed.expires_at {
        if expires_at <= parsed.issued_at {
            return Err(VerifyError::DelegationInvalid(
                "expiry must be after issuance",
            ));
        }
        if expires_at - parsed.issued_at > MAX_DELEGATION_TTL {
            return Err(VerifyError::DelegationInvalid("duration exceeds one year"));
        }
    }
    if let Some(cutoff) = delegations_not_before
        && parsed.issued_at < cutoff
    {
        return Err(VerifyError::DelegationRevoked);
    }
    if let Some(now) = now {
        if parsed.issued_at > now.saturating_add(DELEGATION_CLOCK_SKEW_SECS) {
            return Err(VerifyError::DelegationInvalid("issued in the future"));
        }
        if let Some(expires_at) = parsed.expires_at
            && now >= expires_at
        {
            return Err(VerifyError::DelegationExpired);
        }
    }
    Ok(parsed)
}

/// Decodes the manifest bytes; the digest is SHA-256 of them.
fn manifest_bytes(signed: &SignedRelease) -> Result<(Vec<u8>, [u8; 32]), ReleaseRefused> {
    let bytes = B64
        .decode(&signed.manifest)
        .map_err(|_| ReleaseRefused::Encoding)?;
    let digest: [u8; 32] = Sha256::digest(&bytes).into();
    Ok((bytes, digest))
}

/// Parses checked bytes and compares the label with the manifest's number.
fn parse(signed: &SignedRelease, bytes: &[u8]) -> Result<Manifest, ReleaseRefused> {
    let manifest: Manifest =
        serde_json::from_slice(bytes).map_err(|e| ReleaseRefused::Manifest(e.to_string()))?;
    if manifest.number != signed.number {
        return Err(ReleaseRefused::Label {
            label: signed.number,
            manifest: manifest.number,
        });
    }
    Ok(manifest)
}

/// Checks a signed update (either owner-signed or delegated) against `keys` for `hub`,
/// enforcing release rules (`Manifest::check`), monotonic numbering after `last_applied`,
/// timed delegation rules at Unix time `now`, and any client-side revocation epoch
/// `delegations_not_before`.
///
/// Signatures are always checked before parsing the manifest bytes. Note that delegation
/// expiry enforcement relies on the caller's local wall clock (`now`).
///
/// # Errors
/// The first check that fails.
pub fn verify_release_at(
    release: &SignedRelease,
    hub: &str,
    keys: &[OwnerKey],
    last_applied: Option<u64>,
    now: u64,
    delegations_not_before: Option<u64>,
) -> Result<VerifiedRelease, ReleaseError> {
    verify_release_inner(
        release,
        hub,
        keys,
        last_applied,
        Some(now),
        delegations_not_before,
    )
}

/// Verifies an already-stored release on the hub for serving its pinned trees
/// (`/api/source/{key}/{commit}`), checking the full cryptographic signature chain,
/// `Manifest::check`, `owner_keys` freeze, `MAX_DELEGATION_TTL`, and
/// `manifest.created <= delegation.expires_at` (when it has one), without rejecting solely because a
/// previously-valid delegation's wall-clock `expires_at` has since passed.
///
/// Never use this on `mixtaped` when adopting a new release — use [`verify_release_at`]
/// so wall-clock expiry and revocation epochs are strictly enforced.
///
/// # Errors
/// The first check that fails.
pub fn verify_stored_release(
    release: &SignedRelease,
    hub: &str,
    keys: &[OwnerKey],
    last_applied: Option<u64>,
) -> Result<VerifiedRelease, ReleaseError> {
    verify_release_inner(release, hub, keys, last_applied, None, None)
}

fn verify_release_inner(
    release: &SignedRelease,
    hub: &str,
    keys: &[OwnerKey],
    last_applied: Option<u64>,
    now: Option<u64>,
    delegations_not_before: Option<u64>,
) -> Result<VerifiedRelease, ReleaseError> {
    let (bytes, digest) = manifest_bytes(release)?;
    match (&release.signature, &release.delegated) {
        (Some(sig), None) => {
            let (origin, rp_id) = parse_hub(hub).map_err(ReleaseRefused::Signature)?;
            let expected = Expected {
                rp_id: &rp_id,
                origin: &origin,
                challenge: &digest,
            };
            verify(sig, keys, &expected).map_err(ReleaseRefused::Signature)?;
            let manifest = parse(release, &bytes)?;
            manifest
                .check(hub, last_applied)
                .map_err(ReleaseRefused::Rejected)?;
            Ok(VerifiedRelease {
                signed: release.clone(),
                manifest,
                digest,
                trust: TrustLevel::Owner,
            })
        }
        (None, Some(del)) => {
            let delegation =
                verify_delegation_inner(&del.delegation, hub, keys, now, delegations_not_before)
                    .map_err(ReleaseRefused::Signature)?;
            // A routine-only delegation never carries a machine's first update. A full one
            // may (decision 0108): the owner's passkey signed it against the very keys
            // this machine was paired with, for this hub.
            if last_applied.is_none() && delegation.scope != DelegationScope::Full {
                return Err(ReleaseRefused::DelegatedFirstRelease);
            }
            let alg = delegate_alg(&delegation).map_err(ReleaseRefused::Signature)?;
            let pk_bytes = decode(&delegation.delegate_public_key, "delegate public key")
                .map_err(ReleaseRefused::Signature)?;
            let key = Key::parse(alg, &pk_bytes).map_err(ReleaseRefused::Signature)?;
            let sig_bytes =
                decode(&del.signature, "signature").map_err(ReleaseRefused::Signature)?;
            key.verify(&digest, &sig_bytes)
                .map_err(ReleaseRefused::Signature)?;
            let manifest = parse(release, &bytes)?;
            manifest
                .check(hub, last_applied)
                .map_err(ReleaseRefused::Rejected)?;
            if manifest.owner_keys != keys {
                return Err(ReleaseRefused::DelegatedKeyChange);
            }
            if let Some(expires_at) = delegation.expires_at
                && manifest.created > expires_at
            {
                return Err(ReleaseRefused::Signature(VerifyError::DelegationExpired));
            }
            Ok(VerifiedRelease {
                signed: release.clone(),
                manifest,
                digest,
                trust: TrustLevel::Delegated {
                    expires_at: delegation.expires_at,
                    scope: delegation.scope,
                },
            })
        }
        (Some(_), Some(_)) | (None, None) => Err(ReleaseRefused::AmbiguousSignature),
    }
}

/// Checks an owner-signed update: the passkey signature over SHA-256 of its exact manifest
/// bytes was made by one of `keys` for `hub`. Only then are the bytes parsed and the label
/// compared with the manifest's number, so nothing unsigned is ever read as a manifest.
///
/// Nothing about the update's rules (numbers only going up, the hub named in the
/// manifest) is checked here; see `mixtape_core::release::Manifest::check` or
/// [`verify_release_at`].
///
/// # Errors
/// The first check that fails.
pub fn verify_release(
    signed: SignedRelease,
    keys: &[OwnerKey],
    hub: &Hub,
) -> Result<VerifiedRelease, ReleaseRefused> {
    let (bytes, digest) = manifest_bytes(&signed)?;
    let (Some(sig), None) = (&signed.signature, &signed.delegated) else {
        return Err(ReleaseRefused::AmbiguousSignature);
    };
    let expected = Expected {
        rp_id: hub.rp_id,
        origin: hub.origin,
        challenge: &digest,
    };
    verify(sig, keys, &expected).map_err(ReleaseRefused::Signature)?;
    let manifest = parse(&signed, &bytes)?;
    Ok(VerifiedRelease {
        signed,
        manifest,
        digest,
        trust: TrustLevel::Owner,
    })
}

/// The update mixtaped applied before, recognised by its number and the SHA-256 of its
/// manifest bytes (lowercase hex) as mixtaped stored them after checking its signature.
/// Its signature isn't checked again, because the key that signed it may since have been
/// rotated away. The result can be applied, but it isn't a [`VerifiedRelease`].
///
/// # Errors
/// [`ReleaseRefused::NotApplied`] unless the bytes are exactly the ones applied before.
pub fn already_applied(
    signed: SignedRelease,
    number: u64,
    digest_hex: &str,
) -> Result<ApplicableRelease, ReleaseRefused> {
    let (bytes, digest) = manifest_bytes(&signed)?;
    if signed.number != number || hex(&digest) != digest_hex {
        return Err(ReleaseRefused::NotApplied);
    }
    let trust = match (&signed.signature, &signed.delegated) {
        (Some(_), None) => TrustLevel::Owner,
        (None, Some(del)) => {
            let parsed: Delegation = serde_json::from_slice(&del.delegation.bytes)
                .map_err(|_| ReleaseRefused::NotApplied)?;
            TrustLevel::Delegated {
                expires_at: parsed.expires_at,
                scope: parsed.scope,
            }
        }
        (Some(_), Some(_)) | (None, None) => return Err(ReleaseRefused::AmbiguousSignature),
    };
    let manifest = parse(&signed, &bytes)?;
    Ok(ApplicableRelease {
        signed,
        manifest,
        digest,
        trust,
    })
}

#[cfg(test)]
mod tests {
    use ed25519_dalek::Signer as _;
    use ml_dsa::{Keypair as _, MlDsa87, Seed, SigningKey as MlDsaSigningKey};

    use super::*;

    fn hybrid_keypair(
        ed_seed: [u8; 32],
        pq_seed: [u8; 32],
    ) -> (ed25519_dalek::SigningKey, Vec<u8>) {
        let ed = ed25519_dalek::SigningKey::from_bytes(&ed_seed);
        let pq = MlDsaSigningKey::<MlDsa87>::from_seed(&Seed::from(pq_seed));
        let mut raw = Vec::with_capacity(HYBRID_ML_DSA_87_PUBLIC_KEY_LEN);
        raw.extend_from_slice(ed.verifying_key().as_bytes());
        raw.extend_from_slice(pq.verifying_key().encode().as_slice());
        (ed, raw)
    }

    fn hybrid_sign(ed: &ed25519_dalek::SigningKey, pq_seed: [u8; 32], msg: &[u8]) -> Vec<u8> {
        let ed_sig = ed.sign(msg);
        let pq_sk = MlDsaSigningKey::<MlDsa87>::from_seed(&Seed::from(pq_seed));
        let pq_sig = pq_sk
            .expanded_key()
            .sign_deterministic(msg, ML_DSA_RELEASE_CONTEXT)
            .expect("deterministic ML-DSA-87 signing succeeds");
        let mut out = Vec::with_capacity(HYBRID_ML_DSA_87_SIGNATURE_LEN);
        out.extend_from_slice(&ed_sig.to_bytes());
        out.extend_from_slice(pq_sig.encode().as_slice());
        out
    }

    #[test]
    fn key_parse_and_verify_hybrid_ed25519_mldsa87() {
        let ed_seed = [0x11u8; 32];
        let pq_seed = [0x22u8; 32];
        let (ed, pk_raw) = hybrid_keypair(ed_seed, pq_seed);
        assert_eq!(pk_raw.len(), HYBRID_ML_DSA_87_PUBLIC_KEY_LEN);

        let key = Key::parse(KeyAlg::Ed25519MlDsa87, &pk_raw).unwrap();
        let msg = b"hybrid release digest";
        let sig = hybrid_sign(&ed, pq_seed, msg);
        assert_eq!(sig.len(), HYBRID_ML_DSA_87_SIGNATURE_LEN);
        assert!(key.verify(msg, &sig).is_ok());

        // Flip 1 bit in the Ed25519 half -> BadSignature.
        let mut bad_ed = sig.clone();
        bad_ed[0] ^= 0x01;
        assert_eq!(key.verify(msg, &bad_ed), Err(VerifyError::BadSignature));

        // Flip 1 bit in the ML-DSA-87 challenge (c_tilde) -> BadSignature.
        let mut bad_pq_ctilde = sig.clone();
        bad_pq_ctilde[ED25519_SIGNATURE_LEN] ^= 0x01;
        assert_eq!(
            key.verify(msg, &bad_pq_ctilde),
            Err(VerifyError::BadSignature)
        );

        // Flip 1 bit in the ML-DSA-87 hint region (last byte) -> BadSignature (not Malformed).
        let mut bad_pq_hint = sig.clone();
        *bad_pq_hint.last_mut().unwrap() ^= 0x80;
        assert_eq!(
            key.verify(msg, &bad_pq_hint),
            Err(VerifyError::BadSignature)
        );

        // Wrong ML-DSA context fails verification.
        let pq_sk = MlDsaSigningKey::<MlDsa87>::from_seed(&Seed::from(pq_seed));
        let wrong_ctx_pq = pq_sk
            .expanded_key()
            .sign_deterministic(msg, b"wrong-context")
            .unwrap();
        let mut wrong_ctx_sig = Vec::with_capacity(HYBRID_ML_DSA_87_SIGNATURE_LEN);
        wrong_ctx_sig.extend_from_slice(&ed.sign(msg).to_bytes());
        wrong_ctx_sig.extend_from_slice(wrong_ctx_pq.encode().as_slice());
        assert_eq!(
            key.verify(msg, &wrong_ctx_sig),
            Err(VerifyError::BadSignature)
        );

        // Wrong-length signatures are rejected as Malformed.
        assert_eq!(
            key.verify(msg, &sig[..HYBRID_ML_DSA_87_SIGNATURE_LEN - 1]),
            Err(VerifyError::Malformed("signature"))
        );
        let mut too_long = sig.clone();
        too_long.push(0);
        assert_eq!(
            key.verify(msg, &too_long),
            Err(VerifyError::Malformed("signature"))
        );

        // Wrong-length public keys are rejected as Malformed.
        assert_eq!(
            Key::parse(KeyAlg::Ed25519MlDsa87, &pk_raw[..32]).err(),
            Some(VerifyError::Malformed("public key"))
        );
        assert_eq!(
            Key::parse(
                KeyAlg::Ed25519MlDsa87,
                &pk_raw[..HYBRID_ML_DSA_87_PUBLIC_KEY_LEN - 1]
            )
            .err(),
            Some(VerifyError::Malformed("public key"))
        );
    }
}
