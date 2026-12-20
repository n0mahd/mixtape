package crypto

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
)

const (
	// ReleaseFormat is the manifest and delegation format version supported.
	ReleaseFormat uint32 = 1

	// MaxDelegationTTL is the maximum lifetime of a bounded passkey delegation
	// (366 days, matching crates/mixtape-core/src/release.rs).
	MaxDelegationTTL uint64 = 366 * 86_400

	// DelegationClockSkewSecs is the maximum future issuance skew tolerated (5 minutes).
	DelegationClockSkewSecs uint64 = 300

	// DelegationChallengeDomain is the domain-separation prefix hashed before
	// serialized Delegation bytes when computing the WebAuthn challenge.
	DelegationChallengeDomain = "mixtape-delegation-v1\x00"

	// MLDSAReleaseContext is the FIPS 204 ML-DSA-87 domain-separation context
	// used for hybrid Ed25519 + ML-DSA-87 release signatures.
	MLDSAReleaseContext = "mixtape-release-v1"

	// MLDSA87PublicKeyLen is the raw byte length of a FIPS 204 ML-DSA-87 verifying key.
	MLDSA87PublicKeyLen = 2592
	// HybridMLDSA87PublicKeyLen is Ed25519 (32) + ML-DSA-87 (2592) = 2624 bytes.
	HybridMLDSA87PublicKeyLen = Ed25519PublicKeyLen + MLDSA87PublicKeyLen

	// MLDSA87SignatureLen is the raw byte length of a FIPS 204 ML-DSA-87 signature.
	MLDSA87SignatureLen = 4627
	// HybridMLDSA87SignatureLen is Ed25519 (64) + ML-DSA-87 (4627) = 4691 bytes.
	HybridMLDSA87SignatureLen = Ed25519SignatureLen + MLDSA87SignatureLen

	// DelegationScopeFull is the sole active delegation scope.
	DelegationScopeFull = "full"

	maxSlugLen = 64
)

// Release verification sentinel errors matching crates/mixtape-verify/src/lib.rs
// and crates/mixtape-core/src/release.rs.
var (
	ErrManifestEncoding    = errors.New("its manifest isn't base64url")
	ErrAmbiguousSignature  = errors.New("the update must carry either an owner signature or a delegated signature, not both or neither")
	ErrDelegatedKeyChange  = errors.New("a delegated update cannot change trusted owner passkeys")
	ErrManifestInvalid     = errors.New("its manifest isn't valid")
	ErrLabelMismatch       = errors.New("release label does not match manifest number")
	ErrNewerFormat         = errors.New("release format is newer than this client understands")
	ErrNotNewer            = errors.New("release isn't newer than the last applied release")
	ErrNoKeys              = errors.New("release lists no owner keys")
	ErrDuplicateSource     = errors.New("release lists the same source twice")
	ErrWrongHub            = errors.New("release was signed for a different hub")
	ErrUnknownClientTarget = errors.New("release names an mxtp build for an unknown target")
	ErrBadClientDigest     = errors.New("release names an mxtp build with an invalid SHA-256 digest")
)

// ClientTargets lists the supported mxtp client build targets in manifests.
var ClientTargets = []string{
	"linux-x86_64",
	"linux-aarch64",
	"macos-aarch64",
	"macos-x86_64",
}

// JSONByteArray serializes as a JSON array of unsigned integers [0..255],
// matching Rust serde_json's encoding of Vec<u8> (used by SignedDelegation.bytes).
type JSONByteArray []byte

// MarshalJSON encodes b as a JSON array of integers (or [] when empty).
func (b JSONByteArray) MarshalJSON() ([]byte, error) {
	if len(b) == 0 {
		return []byte("[]"), nil
	}
	var buf bytes.Buffer
	buf.Grow(len(b)*4 + 2)
	buf.WriteByte('[')
	for i, v := range b {
		if i > 0 {
			buf.WriteByte(',')
		}
		_, _ = fmt.Fprintf(&buf, "%d", v)
	}
	buf.WriteByte(']')
	return buf.Bytes(), nil
}

// UnmarshalJSON decodes a JSON array of byte integers [0..255].
func (b *JSONByteArray) UnmarshalJSON(data []byte) error {
	var nums []uint16
	if err := json.Unmarshal(data, &nums); err != nil {
		return err
	}
	out := make([]byte, len(nums))
	for i, n := range nums {
		if n > math.MaxUint8 {
			return fmt.Errorf("byte value out of range: %d", n)
		}
		out[i] = byte(n)
	}
	*b = out
	return nil
}

// OwnerKey is an owner passkey's public key carried in manifests and client state.
type OwnerKey struct {
	CredentialID string `json:"credential_id"`
	Alg          string `json:"alg"`
	PublicKey    string `json:"public_key"`
	Name         string `json:"name"`
}

// SourceID identifies a pinned store repository.
type SourceID struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// Source pins one repository in a release manifest.
type Source struct {
	ID     SourceID `json:"id"`
	Remote *string  `json:"remote,omitempty"`
	Commit string   `json:"commit"`
	Tree   string   `json:"tree"`
}

// ProjectRef identifies a registered project repository.
type ProjectRef struct {
	Name   string `json:"name"`
	Remote string `json:"remote"`
}

// ClientBuild describes one signed mxtp binary target in a manifest.
type ClientBuild struct {
	SHA256  string  `json:"sha256"`
	Version *string `json:"version,omitempty"`
}

// Manifest is the signed release payload. Field order and omitempty tags match
// crates/mixtape-core/src/release.rs for byte-for-byte canonical JSON parity.
type Manifest struct {
	Format               uint32                 `json:"format"`
	Number               uint64                 `json:"number"`
	Created              uint64                 `json:"created"`
	Hub                  string                 `json:"hub"`
	Sources              []Source               `json:"sources"`
	OwnerKeys            []OwnerKey             `json:"owner_keys"`
	Projects             []ProjectRef           `json:"projects,omitempty"`
	DelegationsNotBefore *uint64                `json:"delegations_not_before,omitempty"`
	ClientBuilds         map[string]ClientBuild `json:"client_builds,omitempty"`
}

// Check enforces Mixtape's release manifest rules after signature verification.
func (m Manifest) Check(hub string, lastApplied *uint64) error {
	if m.Format > ReleaseFormat {
		return fmt.Errorf("%w: %d", ErrNewerFormat, m.Format)
	}
	if m.Format != ReleaseFormat {
		return fmt.Errorf("%w: unsupported format %d", ErrManifestInvalid, m.Format)
	}
	if m.Hub != hub {
		return fmt.Errorf("%w: got %s, expected %s", ErrWrongHub, m.Hub, hub)
	}
	if lastApplied != nil && m.Number <= *lastApplied {
		return fmt.Errorf("%w: got %d, applied %d", ErrNotNewer, m.Number, *lastApplied)
	}
	if len(m.OwnerKeys) == 0 {
		return ErrNoKeys
	}
	seenSources := make(map[SourceID]struct{}, len(m.Sources))
	for _, s := range m.Sources {
		if err := validateSourceID(s.ID); err != nil {
			return err
		}
		if !isValidGitHash(s.Commit) {
			return fmt.Errorf("%w: invalid source commit %q", ErrManifestInvalid, s.Commit)
		}
		if !isValidGitHash(s.Tree) {
			return fmt.Errorf("%w: invalid source tree %q", ErrManifestInvalid, s.Tree)
		}
		if _, dup := seenSources[s.ID]; dup {
			return ErrDuplicateSource
		}
		seenSources[s.ID] = struct{}{}
	}
	for _, p := range m.Projects {
		if !isValidSlug(p.Name) {
			return fmt.Errorf("%w: invalid project slug %q", ErrManifestInvalid, p.Name)
		}
	}
	for target, build := range m.ClientBuilds {
		if !slices.Contains(ClientTargets, target) {
			return fmt.Errorf("%w: %q", ErrUnknownClientTarget, target)
		}
		if !isLowerHex(build.SHA256, 64) {
			return fmt.Errorf("%w: %s", ErrBadClientDigest, target)
		}
	}
	return nil
}

// Delegation is an owner-authorized delegation granting an ephemeral hub key
// permission to sign updates.
type Delegation struct {
	Format            uint32  `json:"format"`
	Hub               string  `json:"hub"`
	DelegatePublicKey string  `json:"delegate_public_key"`
	DelegateAlg       *string `json:"delegate_alg,omitempty"`
	IssuedAt          uint64  `json:"issued_at"`
	ExpiresAt         *uint64 `json:"expires_at,omitempty"`
	Scope             string  `json:"scope"`
}

// DelegateKeyAlg returns the signature algorithm of DelegatePublicKey.
// Legacy delegations omit delegate_alg and default to KeyAlgEdDSA.
func (d Delegation) DelegateKeyAlg() (KeyAlg, bool) {
	if d.DelegateAlg == nil {
		return KeyAlgEdDSA, true
	}
	return ParseKeyAlg(*d.DelegateAlg)
}

// SignedDelegation pairs the exact serialized Delegation bytes with the owner's
// WebAuthn assertion over DelegationChallenge(bytes).
type SignedDelegation struct {
	Bytes     JSONByteArray `json:"bytes"`
	Signature Assertion     `json:"signature"`
}

// DelegatedSignature holds a delegation and the delegate's signature over
// SHA-256(manifest_bytes).
type DelegatedSignature struct {
	Delegation SignedDelegation `json:"delegation"`
	Signature  string           `json:"signature"`
}

// SignedRelease is a release as stored and shipped on the wire.
type SignedRelease struct {
	Number    uint64              `json:"number"`
	Manifest  string              `json:"manifest"`
	Signature *Assertion          `json:"signature,omitempty"`
	Delegated *DelegatedSignature `json:"delegated,omitempty"`
}

// TrustKind distinguishes owner-signed and delegated releases.
type TrustKind string

const (
	// TrustKindOwner indicates the release was signed directly by an owner passkey.
	TrustKindOwner TrustKind = "owner"
	// TrustKindDelegated indicates the release was signed via an owner-signed delegation.
	TrustKindDelegated TrustKind = "delegated"
)

// TrustLevel records how a VerifiedRelease was authorized.
type TrustLevel struct {
	Kind      TrustKind
	ExpiresAt *uint64
	Scope     string
}

// VerifiedRelease is an update whose cryptographic signature chain was verified
// by VerifyRelease, VerifyReleaseAt, or VerifyStoredRelease.
type VerifiedRelease struct {
	signed   SignedRelease
	manifest Manifest
	digest   [32]byte
	trust    TrustLevel
}

// Signed returns a deep copy of the verified SignedRelease wire value.
func (v *VerifiedRelease) Signed() SignedRelease {
	return cloneSignedRelease(v.signed)
}

// Manifest returns a deep copy of the parsed Manifest from the verified signed bytes.
func (v *VerifiedRelease) Manifest() Manifest {
	return cloneManifest(v.manifest)
}

// Number returns the verified release number.
func (v *VerifiedRelease) Number() uint64 {
	return v.manifest.Number
}

// Digest returns SHA-256 of the exact signed manifest bytes.
func (v *VerifiedRelease) Digest() [32]byte {
	return v.digest
}

// DigestHex returns Digest encoded as lowercase hex.
func (v *VerifiedRelease) DigestHex() string {
	return hex.EncodeToString(v.digest[:])
}

// TrustLevel returns a deep copy of how this release was authorized.
func (v *VerifiedRelease) TrustLevel() TrustLevel {
	return cloneTrustLevel(v.trust)
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneUint64Ptr(p *uint64) *uint64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneSignedRelease(s SignedRelease) SignedRelease {
	out := SignedRelease{
		Number:   s.Number,
		Manifest: s.Manifest,
	}
	if s.Signature != nil {
		sigCopy := *s.Signature
		out.Signature = &sigCopy
	}
	if s.Delegated != nil {
		delCopy := *s.Delegated
		delCopy.Delegation.Bytes = slices.Clone(s.Delegated.Delegation.Bytes)
		out.Delegated = &delCopy
	}
	return out
}

func cloneManifest(m Manifest) Manifest {
	out := Manifest{
		Format:               m.Format,
		Number:               m.Number,
		Created:              m.Created,
		Hub:                  m.Hub,
		OwnerKeys:            slices.Clone(m.OwnerKeys),
		Projects:             slices.Clone(m.Projects),
		DelegationsNotBefore: cloneUint64Ptr(m.DelegationsNotBefore),
	}
	if m.Sources != nil {
		out.Sources = make([]Source, len(m.Sources))
		for i, src := range m.Sources {
			out.Sources[i] = Source{
				ID:     src.ID,
				Remote: cloneStringPtr(src.Remote),
				Commit: src.Commit,
				Tree:   src.Tree,
			}
		}
	}
	if m.ClientBuilds != nil {
		out.ClientBuilds = make(map[string]ClientBuild, len(m.ClientBuilds))
		for target, build := range m.ClientBuilds {
			out.ClientBuilds[target] = ClientBuild{
				SHA256:  build.SHA256,
				Version: cloneStringPtr(build.Version),
			}
		}
	}
	return out
}

func cloneTrustLevel(t TrustLevel) TrustLevel {
	return TrustLevel{
		Kind:      t.Kind,
		ExpiresAt: cloneUint64Ptr(t.ExpiresAt),
		Scope:     t.Scope,
	}
}

// OwnerKeyFromCOSE parses a CBOR COSE_Key and constructs an OwnerKey with
// unpadded base64url credential_id and public_key.
func OwnerKeyFromCOSE(credentialIDB64URL string, coseBytes []byte, name string) (OwnerKey, error) {
	idRaw, err := DecodeBase64URL(credentialIDB64URL)
	if err != nil {
		return OwnerKey{}, fmt.Errorf("%w: credential id", ErrMalformed)
	}
	alg, pubRaw, err := ParseCOSEKey(coseBytes)
	if err != nil {
		return OwnerKey{}, err
	}
	return OwnerKey{
		CredentialID: EncodeBase64URL(idRaw),
		Alg:          string(alg),
		PublicKey:    EncodeBase64URL(pubRaw),
		Name:         name,
	}, nil
}

// CheckCode computes the short human-readable check code for a manifest digest
// (first 4 bytes in uppercase hex grouped in two 4-character halves: "C2E2 504C").
func CheckCode(digest []byte) string {
	n := min(len(digest), 4)
	upper := strings.ToUpper(hex.EncodeToString(digest[:n]))
	if len(upper) > 4 {
		return upper[:4] + " " + upper[4:]
	}
	return upper
}

// DelegationChallenge computes the domain-separated WebAuthn challenge for a
// serialized Delegation: SHA-256("mixtape-delegation-v1\x00" || delegationBytes).
func DelegationChallenge(delegationBytes []byte) [32]byte {
	h := sha256.New()
	_, _ = h.Write([]byte(DelegationChallengeDomain))
	_, _ = h.Write(delegationBytes)
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// HybridReleaseKeypair holds an ephemeral hybrid Ed25519 + FIPS 204 ML-DSA-87
// signing keypair for post-quantum delegated releases.
type HybridReleaseKeypair struct {
	edPriv *SecretBytes
	pqSeed *SecretBytes
	pqPriv *mldsa.PrivateKey
	pubKey []byte
}

// GenerateHybridReleaseKeypair generates a fresh random hybrid Ed25519 + ML-DSA-87 keypair.
func GenerateHybridReleaseKeypair() (*HybridReleaseKeypair, error) {
	edSeed := make([]byte, ed25519.SeedSize)
	defer clear(edSeed)
	if _, err := io.ReadFull(rand.Reader, edSeed); err != nil {
		return nil, fmt.Errorf("generate Ed25519 seed: %w", err)
	}
	pqSeed := make([]byte, mldsa.PrivateKeySize)
	defer clear(pqSeed)
	if _, err := io.ReadFull(rand.Reader, pqSeed); err != nil {
		return nil, fmt.Errorf("generate ML-DSA-87 seed: %w", err)
	}
	return HybridReleaseKeypairFromSeeds(edSeed, pqSeed)
}

// HybridReleaseKeypairFromSeeds deterministically derives a hybrid Ed25519 + ML-DSA-87
// keypair from 32-byte Ed25519 and 32-byte ML-DSA-87 seeds.
func HybridReleaseKeypairFromSeeds(ed25519Seed, mldsa87Seed []byte) (*HybridReleaseKeypair, error) {
	if len(ed25519Seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("expected %d-byte Ed25519 seed, got %d", ed25519.SeedSize, len(ed25519Seed))
	}
	if len(mldsa87Seed) != mldsa.PrivateKeySize {
		return nil, fmt.Errorf("expected %d-byte ML-DSA-87 seed, got %d", mldsa.PrivateKeySize, len(mldsa87Seed))
	}
	edKey := ed25519.NewKeyFromSeed(ed25519Seed)
	pqKey, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), mldsa87Seed)
	if err != nil {
		clear(edKey)
		return nil, fmt.Errorf("derive ML-DSA-87 key: %w", err)
	}

	edPub := edKey[ed25519.SeedSize:]
	pqPub := pqKey.PublicKey().Bytes()
	pub := make([]byte, HybridMLDSA87PublicKeyLen)
	copy(pub[:Ed25519PublicKeyLen], edPub)
	copy(pub[Ed25519PublicKeyLen:], pqPub)

	return &HybridReleaseKeypair{
		edPriv: AdoptSecretBytes(edKey),
		pqSeed: NewSecretBytes(mldsa87Seed),
		pqPriv: pqKey,
		pubKey: pub,
	}, nil
}

// PublicKeyBytes returns a copy of the 2624-byte hybrid public key
// (Ed25519(32) || ML-DSA-87(2592)).
func (k *HybridReleaseKeypair) PublicKeyBytes() []byte {
	out := make([]byte, len(k.pubKey))
	copy(out, k.pubKey)
	return out
}

// PublicKeyB64URL returns the unpadded base64url encoding of the 2624-byte public key.
func (k *HybridReleaseKeypair) PublicKeyB64URL() string {
	return EncodeBase64URL(k.pubKey)
}

// Sign signs msg with Ed25519 and hedged FIPS 204 ML-DSA-87 (context "mixtape-release-v1"),
// returning the 4691-byte hybrid signature (Ed25519(64) || ML-DSA-87(4627)).
func (k *HybridReleaseKeypair) Sign(msg []byte) ([]byte, error) {
	if k == nil || k.edPriv == nil || k.pqPriv == nil || k.edPriv.Len() != ed25519.PrivateKeySize {
		return nil, errors.New("hybrid release keypair is zeroed or uninitialized")
	}
	edSig := ed25519.Sign(ed25519.PrivateKey(k.edPriv.Bytes()), msg)
	pqSig, err := k.pqPriv.Sign(nil, msg, &mldsa.Options{Context: MLDSAReleaseContext})
	if err != nil {
		return nil, fmt.Errorf("ML-DSA-87 sign: %w", err)
	}
	return joinHybridSignature(edSig, pqSig)
}

// SignDeterministic signs msg with Ed25519 and deterministic FIPS 204 ML-DSA-87
// (context "mixtape-release-v1"), matching Rust's sign_deterministic byte-for-byte.
func (k *HybridReleaseKeypair) SignDeterministic(msg []byte) ([]byte, error) {
	if k == nil || k.edPriv == nil || k.pqPriv == nil || k.edPriv.Len() != ed25519.PrivateKeySize {
		return nil, errors.New("hybrid release keypair is zeroed or uninitialized")
	}
	edSig := ed25519.Sign(ed25519.PrivateKey(k.edPriv.Bytes()), msg)
	pqSig, err := k.pqPriv.SignDeterministic(msg, &mldsa.Options{Context: MLDSAReleaseContext})
	if err != nil {
		return nil, fmt.Errorf("ML-DSA-87 deterministic sign: %w", err)
	}
	return joinHybridSignature(edSig, pqSig)
}

// Zero clears secret key material held in memory.
func (k *HybridReleaseKeypair) Zero() {
	if k == nil {
		return
	}
	k.edPriv.Zero()
	k.pqSeed.Zero()
	k.pqPriv = nil
}

func joinHybridSignature(edSig, pqSig []byte) ([]byte, error) {
	if len(edSig) != Ed25519SignatureLen || len(pqSig) != MLDSA87SignatureLen {
		return nil, errors.New("unexpected hybrid signature component length")
	}
	out := make([]byte, HybridMLDSA87SignatureLen)
	copy(out[:Ed25519SignatureLen], edSig)
	copy(out[Ed25519SignatureLen:], pqSig)
	return out, nil
}

// VerifyHybridReleaseSignature verifies a 4691-byte hybrid Ed25519 + ML-DSA-87
// signature against a 2624-byte hybrid public key using FIPS 204 context
// "mixtape-release-v1".
func VerifyHybridReleaseSignature(pubKey, msg, sig []byte) error {
	if len(pubKey) != HybridMLDSA87PublicKeyLen {
		return fmt.Errorf("%w: public key", ErrMalformed)
	}
	if len(sig) != HybridMLDSA87SignatureLen {
		return fmt.Errorf("%w: signature", ErrMalformed)
	}
	edPub := pubKey[:Ed25519PublicKeyLen]
	pqPubBytes := pubKey[Ed25519PublicKeyLen:]
	pqPub, err := mldsa.NewPublicKey(mldsa.MLDSA87(), pqPubBytes)
	if err != nil {
		return fmt.Errorf("%w: public key", ErrMalformed)
	}
	edSig := sig[:Ed25519SignatureLen]
	pqSig := sig[Ed25519SignatureLen:]
	if !VerifyEd25519Strict(edPub, msg, edSig) {
		return ErrBadSignature
	}
	if err := mldsa.Verify(pqPub, msg, pqSig, &mldsa.Options{Context: MLDSAReleaseContext}); err != nil {
		return ErrBadSignature
	}
	return nil
}

// LegacyEd25519Keypair holds a classical Ed25519 delegate signing keypair.
type LegacyEd25519Keypair struct {
	priv *SecretBytes
	pub  []byte
}

// LegacyEd25519KeypairFromSeed derives a classical Ed25519 keypair from a 32-byte seed.
func LegacyEd25519KeypairFromSeed(seed []byte) (*LegacyEd25519Keypair, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("expected %d-byte Ed25519 seed, got %d", ed25519.SeedSize, len(seed))
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := make([]byte, Ed25519PublicKeyLen)
	copy(pub, priv[ed25519.SeedSize:])
	return &LegacyEd25519Keypair{
		priv: AdoptSecretBytes(priv),
		pub:  pub,
	}, nil
}

// PublicKeyBytes returns a copy of the 32-byte Ed25519 public key.
func (k *LegacyEd25519Keypair) PublicKeyBytes() []byte {
	out := make([]byte, len(k.pub))
	copy(out, k.pub)
	return out
}

// PublicKeyB64URL returns the unpadded base64url encoding of the Ed25519 public key.
func (k *LegacyEd25519Keypair) PublicKeyB64URL() string {
	return EncodeBase64URL(k.pub)
}

// Sign signs msg with Ed25519 and returns the 64-byte signature.
func (k *LegacyEd25519Keypair) Sign(msg []byte) ([]byte, error) {
	if k == nil || k.priv == nil || k.priv.Len() != ed25519.PrivateKeySize {
		return nil, errors.New("Ed25519 keypair is zeroed or uninitialized")
	}
	return ed25519.Sign(ed25519.PrivateKey(k.priv.Bytes()), msg), nil
}

// Zero clears the Ed25519 private key from memory.
func (k *LegacyEd25519Keypair) Zero() {
	if k == nil {
		return
	}
	k.priv.Zero()
}

// ParseHubURL extracts canonical (origin, rpID) from a hub URL such as
// "https://hub.example.ts.net:7443", matching crates/mixtape-verify/src/lib.rs.
func ParseHubURL(hub string) (origin, rpID string, err error) {
	scheme, rest, found := strings.Cut(hub, "://")
	if !found {
		return "", "", ErrNoHub
	}
	scheme = strings.ToLower(scheme)
	if scheme != "https" && scheme != "http" {
		return "", "", ErrNoHub
	}
	authority := rest
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		authority = rest[:idx]
	}
	if authority == "" || strings.ContainsRune(authority, '@') {
		return "", "", ErrNoHub
	}
	authority = strings.ToLower(authority)
	var host string
	if strings.HasPrefix(authority, "[") {
		h, _, ok := strings.Cut(authority[1:], "]")
		if !ok {
			return "", "", ErrNoHub
		}
		host = h
	} else {
		host, _, _ = strings.Cut(authority, ":")
	}
	if host == "" {
		return "", "", ErrNoHub
	}
	return scheme + "://" + authority, host, nil
}

// VerifyOwnerAssertion verifies assertion against one of keys for (rpID, origin, challenge).
func VerifyOwnerAssertion(assertion Assertion, keys []OwnerKey, rpID, origin string, expectedChallenge []byte) error {
	if origin == "" || rpID == "" {
		return ErrNoHub
	}
	credID, err := DecodeBase64URL(assertion.CredentialID)
	if err != nil {
		return fmt.Errorf("%w: credential id", ErrMalformed)
	}

	var matchedKey *OwnerKey
	var matchedAlg KeyAlg
	for i := range keys {
		alg, ok := ParseKeyAlg(keys[i].Alg)
		if !ok {
			continue
		}
		keyID, decErr := DecodeBase64URL(keys[i].CredentialID)
		if decErr == nil && bytes.Equal(keyID, credID) {
			matchedKey = &keys[i]
			matchedAlg = alg
			break
		}
	}
	if matchedKey == nil {
		return ErrUnknownKey
	}
	pubBytes, err := DecodeBase64URL(matchedKey.PublicKey)
	if err != nil {
		return fmt.Errorf("%w: public key", ErrMalformed)
	}
	return VerifyAssertion(pubBytes, matchedAlg, expectedChallenge, rpID, origin, assertion)
}

// VerifyDelegation verifies an owner-signed timed delegation against keys for
// hub at Unix time now (with no revocation epoch).
func VerifyDelegation(delegation SignedDelegation, hub string, keys []OwnerKey, now uint64) (*Delegation, error) {
	return verifyDelegationInner(delegation, hub, keys, &now, nil)
}

// VerifyDelegationAt verifies an owner-signed timed delegation against keys for
// hub at Unix time now and enforces an optional delegations_not_before cutoff.
func VerifyDelegationAt(delegation SignedDelegation, hub string, keys []OwnerKey, now uint64, delegationsNotBefore *uint64) (*Delegation, error) {
	return verifyDelegationInner(delegation, hub, keys, &now, delegationsNotBefore)
}

func verifyDelegationInner(delegation SignedDelegation, hub string, keys []OwnerKey, now *uint64, delegationsNotBefore *uint64) (*Delegation, error) {
	origin, rpID, err := ParseHubURL(hub)
	if err != nil {
		return nil, err
	}
	challenge := DelegationChallenge(delegation.Bytes)
	if sigErr := VerifyOwnerAssertion(delegation.Signature, keys, rpID, origin, challenge[:]); sigErr != nil {
		return nil, sigErr
	}

	parsed, err := parseStrictDelegation(delegation.Bytes)
	if err != nil {
		return nil, err
	}
	if parsed.Format != ReleaseFormat {
		return nil, fmt.Errorf("%w: unsupported format", ErrDelegationInvalid)
	}
	if parsed.Hub != hub && parsed.Hub != origin {
		return nil, fmt.Errorf("%w: wrong hub", ErrDelegationInvalid)
	}
	if parsed.Scope != DelegationScopeFull {
		if parsed.Scope == "routine-only" || parsed.Scope == "routine_only" {
			return nil, fmt.Errorf("%w: retired routine-only scope", ErrDelegationInvalid)
		}
		return nil, fmt.Errorf("%w: unsupported scope", ErrDelegationInvalid)
	}
	alg, err := permittedDelegateAlg(*parsed)
	if err != nil {
		return nil, err
	}
	pkBytes, err := DecodeBase64URL(parsed.DelegatePublicKey)
	if err != nil {
		return nil, fmt.Errorf("%w: delegate public key", ErrMalformed)
	}
	if err := validatePublicKey(alg, pkBytes); err != nil {
		return nil, err
	}

	if parsed.ExpiresAt != nil {
		expiresAt := *parsed.ExpiresAt
		if expiresAt <= parsed.IssuedAt {
			return nil, fmt.Errorf("%w: expiry must be after issuance", ErrDelegationInvalid)
		}
		if expiresAt-parsed.IssuedAt > MaxDelegationTTL {
			return nil, fmt.Errorf("%w: duration exceeds one year", ErrDelegationInvalid)
		}
	}
	if delegationsNotBefore != nil && parsed.IssuedAt < *delegationsNotBefore {
		return nil, ErrDelegationRevoked
	}
	if now != nil {
		nowVal := *now
		maxIssued := nowVal + DelegationClockSkewSecs
		if maxIssued < nowVal {
			maxIssued = math.MaxUint64
		}
		if parsed.IssuedAt > maxIssued {
			return nil, fmt.Errorf("%w: issued in the future", ErrDelegationInvalid)
		}
		if parsed.ExpiresAt != nil && nowVal >= *parsed.ExpiresAt {
			return nil, ErrDelegationExpired
		}
	}
	return parsed, nil
}

func permittedDelegateAlg(d Delegation) (KeyAlg, error) {
	alg, ok := d.DelegateKeyAlg()
	if !ok {
		return "", fmt.Errorf("%w: unsupported delegate algorithm", ErrDelegationInvalid)
	}
	switch alg {
	case KeyAlgEdDSA, KeyAlgEd25519MLDSA87:
		return alg, nil
	case KeyAlgES256:
		return "", fmt.Errorf("%w: unsupported delegate algorithm", ErrDelegationInvalid)
	default:
		return "", fmt.Errorf("%w: unsupported delegate algorithm", ErrDelegationInvalid)
	}
}

type rawDelegation struct {
	Format            *uint32 `json:"format"`
	Hub               *string `json:"hub"`
	DelegatePublicKey *string `json:"delegate_public_key"`
	DelegateAlg       *string `json:"delegate_alg"`
	IssuedAt          *uint64 `json:"issued_at"`
	ExpiresAt         *uint64 `json:"expires_at"`
	Scope             *string `json:"scope"`
}

func parseStrictDelegation(raw []byte) (*Delegation, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var parsed rawDelegation
	if err := dec.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("%w: malformed payload", ErrDelegationInvalid)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: malformed payload", ErrDelegationInvalid)
	}
	if parsed.Format == nil || parsed.Hub == nil || parsed.DelegatePublicKey == nil || parsed.IssuedAt == nil || parsed.Scope == nil {
		return nil, fmt.Errorf("%w: missing required field", ErrDelegationInvalid)
	}
	return &Delegation{
		Format:            *parsed.Format,
		Hub:               *parsed.Hub,
		DelegatePublicKey: *parsed.DelegatePublicKey,
		DelegateAlg:       cloneStringPtr(parsed.DelegateAlg),
		IssuedAt:          *parsed.IssuedAt,
		ExpiresAt:         cloneUint64Ptr(parsed.ExpiresAt),
		Scope:             *parsed.Scope,
	}, nil
}

// VerifyRelease verifies an owner-signed release against keys for (origin, rpID)
// without enforcing Manifest.Check rules (matching mixtape_verify::verify_release).
func VerifyRelease(signed SignedRelease, keys []OwnerKey, origin, rpID string) (*VerifiedRelease, error) {
	manifestBytes, digest, err := decodeManifestAndDigest(signed)
	if err != nil {
		return nil, err
	}
	if signed.Signature == nil || signed.Delegated != nil {
		return nil, ErrAmbiguousSignature
	}
	if sigErr := VerifyOwnerAssertion(*signed.Signature, keys, rpID, origin, digest[:]); sigErr != nil {
		return nil, sigErr
	}
	manifest, err := parseVerifiedManifest(signed, manifestBytes)
	if err != nil {
		return nil, err
	}
	return &VerifiedRelease{
		signed:   cloneSignedRelease(signed),
		manifest: manifest,
		digest:   digest,
		trust:    TrustLevel{Kind: TrustKindOwner},
	}, nil
}

// VerifyReleaseAt verifies an owner-signed or delegated release against keys for
// hub, enforcing Manifest.Check, monotonic numbering after lastApplied, timed
// delegation rules at now, and optional delegationsNotBefore revocation epoch.
func VerifyReleaseAt(signed SignedRelease, hub string, keys []OwnerKey, lastApplied *uint64, now uint64, delegationsNotBefore *uint64) (*VerifiedRelease, error) {
	return verifyReleaseInner(signed, hub, keys, lastApplied, &now, delegationsNotBefore)
}

// VerifyStoredRelease verifies an already-stored release without rejecting solely
// because a previously-valid delegation's wall-clock expires_at has since passed.
func VerifyStoredRelease(signed SignedRelease, hub string, keys []OwnerKey, lastApplied *uint64) (*VerifiedRelease, error) {
	return verifyReleaseInner(signed, hub, keys, lastApplied, nil, nil)
}

func verifyReleaseInner(signed SignedRelease, hub string, keys []OwnerKey, lastApplied *uint64, now *uint64, delegationsNotBefore *uint64) (*VerifiedRelease, error) {
	manifestBytes, digest, err := decodeManifestAndDigest(signed)
	if err != nil {
		return nil, err
	}

	switch {
	case signed.Signature != nil && signed.Delegated == nil:
		origin, rpID, hubErr := ParseHubURL(hub)
		if hubErr != nil {
			return nil, hubErr
		}
		if sigErr := VerifyOwnerAssertion(*signed.Signature, keys, rpID, origin, digest[:]); sigErr != nil {
			return nil, sigErr
		}
		manifest, parseErr := parseVerifiedManifest(signed, manifestBytes)
		if parseErr != nil {
			return nil, parseErr
		}
		if checkErr := manifest.Check(hub, lastApplied); checkErr != nil {
			return nil, checkErr
		}
		return &VerifiedRelease{
			signed:   cloneSignedRelease(signed),
			manifest: manifest,
			digest:   digest,
			trust:    TrustLevel{Kind: TrustKindOwner},
		}, nil

	case signed.Signature == nil && signed.Delegated != nil:
		del := signed.Delegated
		delegation, delErr := verifyDelegationInner(del.Delegation, hub, keys, now, delegationsNotBefore)
		if delErr != nil {
			return nil, delErr
		}
		alg, algErr := permittedDelegateAlg(*delegation)
		if algErr != nil {
			return nil, algErr
		}
		pkBytes, pkErr := DecodeBase64URL(delegation.DelegatePublicKey)
		if pkErr != nil {
			return nil, fmt.Errorf("%w: delegate public key", ErrMalformed)
		}
		sigBytes, sigDecErr := DecodeBase64URL(del.Signature)
		if sigDecErr != nil {
			return nil, fmt.Errorf("%w: signature", ErrMalformed)
		}
		if sigErr := verifyRawSignature(alg, pkBytes, digest[:], sigBytes); sigErr != nil {
			return nil, sigErr
		}
		manifest, parseErr := parseVerifiedManifest(signed, manifestBytes)
		if parseErr != nil {
			return nil, parseErr
		}
		if checkErr := manifest.Check(hub, lastApplied); checkErr != nil {
			return nil, checkErr
		}
		if !slices.Equal(manifest.OwnerKeys, keys) {
			return nil, ErrDelegatedKeyChange
		}
		if delegation.ExpiresAt != nil && manifest.Created > *delegation.ExpiresAt {
			return nil, ErrDelegationExpired
		}
		return &VerifiedRelease{
			signed:   cloneSignedRelease(signed),
			manifest: manifest,
			digest:   digest,
			trust: TrustLevel{
				Kind:      TrustKindDelegated,
				ExpiresAt: cloneUint64Ptr(delegation.ExpiresAt),
				Scope:     delegation.Scope,
			},
		}, nil

	default:
		return nil, ErrAmbiguousSignature
	}
}

func decodeManifestAndDigest(signed SignedRelease) ([]byte, [32]byte, error) {
	raw, err := DecodeBase64URL(signed.Manifest)
	if err != nil {
		return nil, [32]byte{}, ErrManifestEncoding
	}
	return raw, sha256.Sum256(raw), nil
}

type rawManifest struct {
	Format               *uint32         `json:"format"`
	Number               *uint64         `json:"number"`
	Created              *uint64         `json:"created"`
	Hub                  *string         `json:"hub"`
	Sources              *[]rawSource    `json:"sources"`
	OwnerKeys            *[]rawOwnerKey  `json:"owner_keys"`
	Projects             json.RawMessage `json:"projects"`
	DelegationsNotBefore *uint64         `json:"delegations_not_before"`
	ClientBuilds         json.RawMessage `json:"client_builds"`
}

type rawSource struct {
	ID     *rawSourceID `json:"id"`
	Remote *string      `json:"remote"`
	Commit *string      `json:"commit"`
	Tree   *string      `json:"tree"`
}

type rawSourceID struct {
	Kind *string `json:"kind"`
	Name *string `json:"name"`
}

type rawOwnerKey struct {
	CredentialID *string `json:"credential_id"`
	Alg          *string `json:"alg"`
	PublicKey    *string `json:"public_key"`
	Name         *string `json:"name"`
}

type rawProjectRef struct {
	Name   *string `json:"name"`
	Remote *string `json:"remote"`
}

type rawClientBuild struct {
	SHA256  *string `json:"sha256"`
	Version *string `json:"version"`
}

func parseVerifiedManifest(signed SignedRelease, raw []byte) (Manifest, error) {
	var wire rawManifest
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", ErrManifestInvalid, err)
	}
	if wire.Format == nil {
		return Manifest{}, fmt.Errorf("%w: missing format", ErrManifestInvalid)
	}
	if wire.Number == nil {
		return Manifest{}, fmt.Errorf("%w: missing number", ErrManifestInvalid)
	}
	if wire.Created == nil {
		return Manifest{}, fmt.Errorf("%w: missing created", ErrManifestInvalid)
	}
	if wire.Hub == nil {
		return Manifest{}, fmt.Errorf("%w: missing hub", ErrManifestInvalid)
	}
	if wire.Sources == nil {
		return Manifest{}, fmt.Errorf("%w: missing sources", ErrManifestInvalid)
	}
	if wire.OwnerKeys == nil {
		return Manifest{}, fmt.Errorf("%w: missing owner_keys", ErrManifestInvalid)
	}

	formatVal := *wire.Format
	if formatVal > ReleaseFormat {
		return Manifest{}, fmt.Errorf("%w: %d", ErrNewerFormat, formatVal)
	}
	if formatVal != ReleaseFormat {
		return Manifest{}, fmt.Errorf("%w: unsupported format %d", ErrManifestInvalid, formatVal)
	}

	rawSources := *wire.Sources
	sources := make([]Source, 0, len(rawSources))
	for i, rs := range rawSources {
		if rs.ID == nil || rs.ID.Kind == nil {
			return Manifest{}, fmt.Errorf("%w: sources[%d] missing id", ErrManifestInvalid, i)
		}
		kind := *rs.ID.Kind
		id := SourceID{Kind: kind}
		if rs.ID.Name != nil {
			if kind == "knowledge" || kind == "public-skills" {
				return Manifest{}, fmt.Errorf("%w: sources[%d] kind %q must not have a name", ErrManifestInvalid, i, kind)
			}
			id.Name = *rs.ID.Name
		}
		if err := validateSourceID(id); err != nil {
			return Manifest{}, err
		}
		if rs.Commit == nil || !isValidGitHash(*rs.Commit) {
			return Manifest{}, fmt.Errorf("%w: sources[%d] invalid commit", ErrManifestInvalid, i)
		}
		if rs.Tree == nil || !isValidGitHash(*rs.Tree) {
			return Manifest{}, fmt.Errorf("%w: sources[%d] invalid tree", ErrManifestInvalid, i)
		}
		sources = append(sources, Source{
			ID:     id,
			Remote: cloneStringPtr(rs.Remote),
			Commit: *rs.Commit,
			Tree:   *rs.Tree,
		})
	}

	rawKeys := *wire.OwnerKeys
	ownerKeys := make([]OwnerKey, 0, len(rawKeys))
	for i, rk := range rawKeys {
		if rk.CredentialID == nil || rk.Alg == nil || rk.PublicKey == nil || rk.Name == nil {
			return Manifest{}, fmt.Errorf("%w: owner_keys[%d] missing required field", ErrManifestInvalid, i)
		}
		ownerKeys = append(ownerKeys, OwnerKey{
			CredentialID: *rk.CredentialID,
			Alg:          *rk.Alg,
			PublicKey:    *rk.PublicKey,
			Name:         *rk.Name,
		})
	}

	var projects []ProjectRef
	if len(wire.Projects) > 0 {
		if bytes.Equal(bytes.TrimSpace(wire.Projects), []byte("null")) {
			return Manifest{}, fmt.Errorf("%w: projects must not be null", ErrManifestInvalid)
		}
		var rawProjects []rawProjectRef
		if err := json.Unmarshal(wire.Projects, &rawProjects); err != nil {
			return Manifest{}, fmt.Errorf("%w: invalid projects: %w", ErrManifestInvalid, err)
		}
		projects = make([]ProjectRef, 0, len(rawProjects))
		for i, rp := range rawProjects {
			if rp.Name == nil || rp.Remote == nil {
				return Manifest{}, fmt.Errorf("%w: projects[%d] missing required field", ErrManifestInvalid, i)
			}
			if !isValidSlug(*rp.Name) {
				return Manifest{}, fmt.Errorf("%w: projects[%d] invalid slug %q", ErrManifestInvalid, i, *rp.Name)
			}
			projects = append(projects, ProjectRef{
				Name:   *rp.Name,
				Remote: *rp.Remote,
			})
		}
	}

	var clientBuilds map[string]ClientBuild
	if len(wire.ClientBuilds) > 0 {
		if bytes.Equal(bytes.TrimSpace(wire.ClientBuilds), []byte("null")) {
			return Manifest{}, fmt.Errorf("%w: client_builds must not be null", ErrManifestInvalid)
		}
		var rawBuilds map[string]rawClientBuild
		if err := json.Unmarshal(wire.ClientBuilds, &rawBuilds); err != nil {
			return Manifest{}, fmt.Errorf("%w: invalid client_builds: %w", ErrManifestInvalid, err)
		}
		clientBuilds = make(map[string]ClientBuild, len(rawBuilds))
		for target, rb := range rawBuilds {
			if rb.SHA256 == nil {
				return Manifest{}, fmt.Errorf("%w: client_builds[%q] missing sha256", ErrManifestInvalid, target)
			}
			clientBuilds[target] = ClientBuild{
				SHA256:  *rb.SHA256,
				Version: cloneStringPtr(rb.Version),
			}
		}
	}

	number := *wire.Number
	if number != signed.Number {
		return Manifest{}, fmt.Errorf("%w: label %d, manifest %d", ErrLabelMismatch, signed.Number, number)
	}

	return Manifest{
		Format:               formatVal,
		Number:               number,
		Created:              *wire.Created,
		Hub:                  *wire.Hub,
		Sources:              sources,
		OwnerKeys:            ownerKeys,
		Projects:             projects,
		DelegationsNotBefore: cloneUint64Ptr(wire.DelegationsNotBefore),
		ClientBuilds:         clientBuilds,
	}, nil
}

func validateSourceID(id SourceID) error {
	switch id.Kind {
	case "knowledge", "public-skills":
		if id.Name != "" {
			return fmt.Errorf("%w: source kind %q must not have a name", ErrManifestInvalid, id.Kind)
		}
		return nil
	case "project":
		if !isValidSlug(id.Name) {
			return fmt.Errorf("%w: invalid project source slug %q", ErrManifestInvalid, id.Name)
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown source kind %q", ErrManifestInvalid, id.Kind)
	}
}

func isValidSlug(s string) bool {
	if len(s) == 0 || len(s) > maxSlugLen {
		return false
	}
	if s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	prevHyphen := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '-' {
			if prevHyphen {
				return false
			}
			prevHyphen = true
			continue
		}
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit {
			return false
		}
		prevHyphen = false
	}
	return true
}

func isValidGitHash(s string) bool {
	return isLowerHex(s, 40) || isLowerHex(s, 64)
}

func isLowerHex(s string, expectedLen int) bool {
	if len(s) != expectedLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isHexAlpha := c >= 'a' && c <= 'f'
		if !isDigit && !isHexAlpha {
			return false
		}
	}
	return true
}
