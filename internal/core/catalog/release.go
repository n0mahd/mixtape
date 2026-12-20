package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// Release format, delegation TTL, and post-quantum signature length constants.
const (
	ReleaseFormat             uint32 = 1
	MaxDelegationTTL          uint64 = 366 * 86400
	Ed25519PublicKeyLen              = 32
	MLDSA87PublicKeyLen              = 2592
	HybridMLDSA87PublicKeyLen        = Ed25519PublicKeyLen + MLDSA87PublicKeyLen
	Ed25519SignatureLen              = 64
	MLDSA87SignatureLen              = 4627
	HybridMLDSA87SignatureLen        = Ed25519SignatureLen + MLDSA87SignatureLen
)

// DelegationChallengeDomain is the domain-separation prefix hashed before Delegation bytes.
var DelegationChallengeDomain = []byte("mixtape-delegation-v1\x00")

// MLDSAReleaseContext is the FIPS 204 ML-DSA-87 domain-separation context (<= 255 bytes).
var MLDSAReleaseContext = []byte("mixtape-release-v1")

// ClientTargets lists the supported mxtp build targets for Manifest.ClientBuilds.
var ClientTargets = [4]string{
	string(kernel.TargetLinuxX8664),
	string(kernel.TargetLinuxAArch64),
	string(kernel.TargetMacOSAArch64),
	string(kernel.TargetMacOSX8664),
}

// DelegationLifetime enumerates configurable background sync delegation lifetimes.
type DelegationLifetime string

const (
	// DelegationDay expires in 24 hours.
	DelegationDay DelegationLifetime = "24h"
	// DelegationWeek expires in 7 days.
	DelegationWeek DelegationLifetime = "1w"
	// DelegationThreeMonths expires in 90 days.
	DelegationThreeMonths DelegationLifetime = "3m"
	// DelegationYear expires in 365 days.
	DelegationYear DelegationLifetime = "1y"
	// DelegationNever never expires until revoked via Pause sync / revocation epoch.
	DelegationNever DelegationLifetime = "never"
)

// AllDelegationLifetimes returns all lifetimes shortest-first.
func AllDelegationLifetimes() [5]DelegationLifetime {
	return [5]DelegationLifetime{
		DelegationDay,
		DelegationWeek,
		DelegationThreeMonths,
		DelegationYear,
		DelegationNever,
	}
}

// Key returns the short wire key ("24h", "1w", "3m", "1y", "never").
func (l DelegationLifetime) Key() string {
	switch l {
	case DelegationDay:
		return "24h"
	case DelegationWeek:
		return "1w"
	case DelegationThreeMonths:
		return "3m"
	case DelegationYear:
		return "1y"
	case DelegationNever:
		return "never"
	}
	return "never"
}

// ParseDelegationLifetime parses a short lifetime key.
func ParseDelegationLifetime(key string) (DelegationLifetime, bool) {
	for _, l := range AllDelegationLifetimes() {
		if l.Key() == key {
			return l, true
		}
	}
	return "", false
}

// TTLSecs returns seconds until expiry, or (0, false) for DelegationNever.
func (l DelegationLifetime) TTLSecs() (uint64, bool) {
	switch l {
	case DelegationDay:
		return 86400, true
	case DelegationWeek:
		return 7 * 86400, true
	case DelegationThreeMonths:
		return 90 * 86400, true
	case DelegationYear:
		return 365 * 86400, true
	case DelegationNever:
		return 0, false
	}
	return 0, false
}

// Label returns the human-readable lifetime label.
func (l DelegationLifetime) Label() string {
	switch l {
	case DelegationDay:
		return "24 hours"
	case DelegationWeek:
		return "1 week"
	case DelegationThreeMonths:
		return "3 months"
	case DelegationYear:
		return "1 year"
	case DelegationNever:
		return "Never expire"
	}
	return "Never expire"
}

// DelegationScope identifies what a background sync delegation permits.
type DelegationScope string

const (
	// DelegationScopeFull permits seamless background sync of content/config (Decision 0108).
	DelegationScopeFull DelegationScope = "full"
)

// UnmarshalJSON accepts only "full" (rejecting retired pre-0108 scopes).
func (s *DelegationScope) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if DelegationScope(raw) != DelegationScopeFull {
		return fmt.Errorf("unsupported delegation scope %q", raw)
	}
	*s = DelegationScopeFull
	return nil
}

// KeyAlg identifies a supported owner or delegate signing algorithm.
type KeyAlg string

const (
	// KeyAlgES256 is WebAuthn P-256 ECDSA (COSE -7).
	KeyAlgES256 KeyAlg = "es256"
	// KeyAlgEdDSA is classical Ed25519 (COSE -8).
	KeyAlgEdDSA KeyAlg = "eddsa"
	// KeyAlgEd25519MLDSA87 is hybrid Ed25519 + FIPS 204 ML-DSA-87.
	KeyAlgEd25519MLDSA87 KeyAlg = "ed25519+ml-dsa-87"
)

// Name returns the wire algorithm name.
func (a KeyAlg) Name() string {
	switch a {
	case KeyAlgES256:
		return "es256"
	case KeyAlgEdDSA:
		return "eddsa"
	case KeyAlgEd25519MLDSA87:
		return "ed25519+ml-dsa-87"
	}
	return ""
}

// ParseKeyAlg parses a wire algorithm name.
func ParseKeyAlg(name string) (KeyAlg, bool) {
	switch KeyAlg(name) {
	case KeyAlgES256:
		return KeyAlgES256, true
	case KeyAlgEdDSA:
		return KeyAlgEdDSA, true
	case KeyAlgEd25519MLDSA87:
		return KeyAlgEd25519MLDSA87, true
	default:
		return "", false
	}
}

// UnmarshalJSON validates KeyAlg on decode.
func (a *KeyAlg) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, ok := ParseKeyAlg(raw)
	if !ok {
		return fmt.Errorf("unknown key algorithm %q", raw)
	}
	*a = parsed
	return nil
}

// Delegation authorizes an ephemeral hub signing key under an owner passkey signature.
type Delegation struct {
	Format            uint32          `json:"format"`
	Hub               string          `json:"hub"`
	DelegatePublicKey string          `json:"delegate_public_key"`
	DelegateAlg       *string         `json:"delegate_alg,omitempty"`
	IssuedAt          uint64          `json:"issued_at"`
	ExpiresAt         *uint64         `json:"expires_at,omitempty"`
	Scope             DelegationScope `json:"scope"`
}

func marshalCanonicalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// MarshalCanonicalJSON encodes Delegation as compact canonical JSON without HTML escaping
// (`<`, `>`, `&` stay literal, matching Rust's serde_json::to_vec).
func (d Delegation) MarshalCanonicalJSON() ([]byte, error) {
	type alias Delegation
	return marshalCanonicalJSON(alias(d))
}

// MarshalJSON encodes Delegation using canonical non-HTML-escaped JSON.
func (d Delegation) MarshalJSON() ([]byte, error) {
	return d.MarshalCanonicalJSON()
}

// UnmarshalJSON strictly rejects unknown fields, omitted/null required fields,
// and trailing tokens (matching Rust's `#[serde(deny_unknown_fields)]`).
func (d *Delegation) UnmarshalJSON(data []byte) error {
	var wire struct {
		Format            *uint32          `json:"format"`
		Hub               *string          `json:"hub"`
		DelegatePublicKey *string          `json:"delegate_public_key"`
		DelegateAlg       *string          `json:"delegate_alg,omitempty"`
		IssuedAt          *uint64          `json:"issued_at"`
		ExpiresAt         *uint64          `json:"expires_at,omitempty"`
		Scope             *DelegationScope `json:"scope"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON data in delegation")
		}
		return err
	}
	if wire.Format == nil {
		return errors.New("missing required delegation field \"format\"")
	}
	if wire.Hub == nil {
		return errors.New("missing required delegation field \"hub\"")
	}
	if wire.DelegatePublicKey == nil {
		return errors.New("missing required delegation field \"delegate_public_key\"")
	}
	if wire.IssuedAt == nil {
		return errors.New("missing required delegation field \"issued_at\"")
	}
	if wire.Scope == nil {
		return errors.New("missing required delegation field \"scope\"")
	}
	*d = Delegation{
		Format:            *wire.Format,
		Hub:               *wire.Hub,
		DelegatePublicKey: *wire.DelegatePublicKey,
		DelegateAlg:       wire.DelegateAlg,
		IssuedAt:          *wire.IssuedAt,
		ExpiresAt:         wire.ExpiresAt,
		Scope:             *wire.Scope,
	}
	return nil
}

// DelegateKeyAlg returns the signature algorithm of DelegatePublicKey
// (defaulting to KeyAlgEdDSA when DelegateAlg is nil for legacy delegations).
func (d Delegation) DelegateKeyAlg() (KeyAlg, bool) {
	if d.DelegateAlg == nil {
		return KeyAlgEdDSA, true
	}
	return ParseKeyAlg(*d.DelegateAlg)
}

// Signature holds a WebAuthn passkey assertion (base64url unpadded fields).
type Signature struct {
	CredentialID      string `json:"credential_id"`
	AuthenticatorData string `json:"authenticator_data"`
	ClientDataJSON    string `json:"client_data_json"`
	Signature         string `json:"signature"`
}

// SignedDelegation pairs exact serialized Delegation JSON bytes with the owner passkey assertion.
type SignedDelegation struct {
	Bytes     []byte    `json:"bytes"`
	Signature Signature `json:"signature"`
}

// MarshalJSON encodes Bytes as a JSON array of numbers matching Rust's Vec<u8> serde format.
func (sd SignedDelegation) MarshalJSON() ([]byte, error) {
	ints := make([]uint8, len(sd.Bytes))
	copy(ints, sd.Bytes)
	arr := make([]int, len(ints))
	for i, b := range ints {
		arr[i] = int(b)
	}
	return json.Marshal(struct {
		Bytes     []int     `json:"bytes"`
		Signature Signature `json:"signature"`
	}{Bytes: arr, Signature: sd.Signature})
}

// UnmarshalJSON decodes either Rust's JSON byte array [u8,...] or base64 bytes.
func (sd *SignedDelegation) UnmarshalJSON(data []byte) error {
	var wire struct {
		Bytes     json.RawMessage `json:"bytes"`
		Signature Signature       `json:"signature"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	var ints []uint8
	if err := json.Unmarshal(wire.Bytes, &ints); err == nil {
		sd.Bytes = ints
		sd.Signature = wire.Signature
		return nil
	}
	var rawBytes []byte
	if err := json.Unmarshal(wire.Bytes, &rawBytes); err != nil {
		return err
	}
	sd.Bytes = rawBytes
	sd.Signature = wire.Signature
	return nil
}

// DelegatedSignature holds a delegation and ephemeral signature over SHA-256(manifest_bytes).
type DelegatedSignature struct {
	Delegation SignedDelegation `json:"delegation"`
	Signature  string           `json:"signature"`
}

// TrustLevel is the sealed sum type recording how a verified release was authorized.
//
//sumtype:decl
type TrustLevel interface {
	isTrustLevel()
}

// TrustOwner indicates direct authorization by an enrolled owner passkey.
type TrustOwner struct{}

func (TrustOwner) isTrustLevel() {}

// TrustDelegated indicates authorization via an owner-signed delegation.
type TrustDelegated struct {
	ExpiresAt *uint64
	Scope     DelegationScope
}

func (TrustDelegated) isTrustLevel() {}

// Source pins one repository's commit and tree hash inside a Manifest.
type Source struct {
	ID     kernel.SourceID `json:"id"`
	Remote *string         `json:"remote,omitempty"`
	Commit kernel.CommitID `json:"commit"`
	Tree   kernel.TreeHash `json:"tree"`
}

// OwnerKey is an enrolled owner passkey public key carried in manifests and pairing responses.
type OwnerKey struct {
	CredentialID string `json:"credential_id"`
	Alg          string `json:"alg"`
	PublicKey    string `json:"public_key"`
	Name         string `json:"name"`
}

// KeyAlg parses OwnerKey.Alg if supported by this build.
func (k OwnerKey) KeyAlg() (KeyAlg, bool) {
	return ParseKeyAlg(k.Alg)
}

// ProjectRef identifies a registered project repository by slug and credential-free remote.
type ProjectRef struct {
	Name   kernel.Slug `json:"name"`
	Remote string      `json:"remote"`
}

// ClientBuild pins one target's mxtp binary by its 64-hex SHA-256 digest.
type ClientBuild struct {
	SHA256  string  `json:"sha256"`
	Version *string `json:"version,omitempty"`
}

// Prefix returns the first 16 hex digits of SHA256.
func (b ClientBuild) Prefix() string {
	if len(b.SHA256) >= 16 {
		return b.SHA256[:16]
	}
	return b.SHA256
}

// IsSHA256Hex reports whether text is 64 lowercase ASCII hex digits.
func IsSHA256Hex(text string) bool {
	return kernel.IsHex(text, 64)
}

// Manifest is a numbered, signed snapshot of pinned sources, owner keys, projects,
// revocation epoch, and client builds.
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

// MarshalCanonicalJSON encodes Manifest as compact canonical JSON without HTML escaping
// (`<`, `>`, `&` stay literal) and with nil Sources/OwnerKeys normalized to `[]`.
func (m Manifest) MarshalCanonicalJSON() ([]byte, error) {
	type alias Manifest
	cp := alias(m)
	if cp.Sources == nil {
		cp.Sources = []Source{}
	}
	if cp.OwnerKeys == nil {
		cp.OwnerKeys = []OwnerKey{}
	}
	return marshalCanonicalJSON(cp)
}

// MarshalJSON normalizes nil Sources/OwnerKeys to `[]` and encodes without HTML escaping.
func (m Manifest) MarshalJSON() ([]byte, error) {
	return m.MarshalCanonicalJSON()
}

// ReleaseRejectedKind categorizes why Manifest.Check rejected a release.
type ReleaseRejectedKind uint8

const (
	// ReleaseErrNewerFormat indicates manifest.format > ReleaseFormat.
	ReleaseErrNewerFormat ReleaseRejectedKind = iota + 1
	// ReleaseErrNotNewer indicates manifest.number <= lastApplied.
	ReleaseErrNotNewer
	// ReleaseErrNoKeys indicates manifest.owner_keys is empty.
	ReleaseErrNoKeys
	// ReleaseErrDuplicateSource indicates duplicate Source.ID entries.
	ReleaseErrDuplicateSource
	// ReleaseErrWrongHub indicates manifest.hub != expected hub.
	ReleaseErrWrongHub
	// ReleaseErrUnknownClientTarget indicates an unknown target in client_builds.
	ReleaseErrUnknownClientTarget
	// ReleaseErrBadClientDigest indicates a non-SHA-256 digest in client_builds.
	ReleaseErrBadClientDigest
)

// ReleaseRejected explains why Manifest.Check refused a release.
type ReleaseRejected struct {
	Kind     ReleaseRejectedKind
	Format   uint32
	Applied  uint64
	Got      uint64
	Expected string
	GotHub   string
	Target   string
}

func (e ReleaseRejected) Error() string {
	switch e.Kind {
	case ReleaseErrNewerFormat:
		return fmt.Sprintf("release format %d is newer than this client understands", e.Format)
	case ReleaseErrNotNewer:
		return fmt.Sprintf("release %d isn't newer than release %d, which is already applied", e.Got, e.Applied)
	case ReleaseErrNoKeys:
		return "release lists no owner keys, so nothing after it could be trusted"
	case ReleaseErrDuplicateSource:
		return "release lists the same source twice"
	case ReleaseErrWrongHub:
		return fmt.Sprintf("release was signed for hub %s, not %s", e.GotHub, e.Expected)
	case ReleaseErrUnknownClientTarget:
		return fmt.Sprintf("release names an mxtp build for an unknown target %q", e.Target)
	case ReleaseErrBadClientDigest:
		return fmt.Sprintf("release names an mxtp build for %s whose SHA-256 isn't 64 lowercase hex digits", e.Target)
	}
	return "release rejected"
}

// Check enforces post-signature manifest invariants (format, hub, monotonic number,
// non-empty keys, unique sources, and valid client_builds targets/digests).
func (m Manifest) Check(hub string, lastApplied *uint64) error {
	if m.Format > ReleaseFormat {
		return ReleaseRejected{Kind: ReleaseErrNewerFormat, Format: m.Format}
	}
	if m.Hub != hub {
		return ReleaseRejected{Kind: ReleaseErrWrongHub, Expected: hub, GotHub: m.Hub}
	}
	if lastApplied != nil && m.Number <= *lastApplied {
		return ReleaseRejected{Kind: ReleaseErrNotNewer, Applied: *lastApplied, Got: m.Number}
	}
	if len(m.OwnerKeys) == 0 {
		return ReleaseRejected{Kind: ReleaseErrNoKeys}
	}
	ids := make([]kernel.SourceID, len(m.Sources))
	for i, s := range m.Sources {
		ids[i] = s.ID
	}
	slices.SortFunc(ids, kernel.SourceID.Compare)
	for i := 1; i < len(ids); i++ {
		if ids[i] == ids[i-1] {
			return ReleaseRejected{Kind: ReleaseErrDuplicateSource}
		}
	}
	targets := make([]string, 0, len(m.ClientBuilds))
	for t := range m.ClientBuilds {
		targets = append(targets, t)
	}
	slices.Sort(targets)
	for _, target := range targets {
		if !slices.Contains(ClientTargets[:], target) {
			return ReleaseRejected{Kind: ReleaseErrUnknownClientTarget, Target: target}
		}
		if !IsSHA256Hex(m.ClientBuilds[target].SHA256) {
			return ReleaseRejected{Kind: ReleaseErrBadClientDigest, Target: target}
		}
	}
	return nil
}

// Source returns the Source matching id, if present.
func (m Manifest) Source(id kernel.SourceID) (Source, bool) {
	for _, s := range m.Sources {
		if s.ID == id {
			return s, true
		}
	}
	return Source{}, false
}

// SignedRelease carries exact base64url manifest bytes plus either an owner or delegated signature.
type SignedRelease struct {
	Number    uint64              `json:"number"`
	Manifest  string              `json:"manifest"`
	Signature *Signature          `json:"signature,omitempty"`
	Delegated *DelegatedSignature `json:"delegated,omitempty"`
}

// NewOwnerSignedRelease constructs an owner-signed release.
func NewOwnerSignedRelease(number uint64, manifest string, sig Signature) SignedRelease {
	return SignedRelease{Number: number, Manifest: manifest, Signature: &sig}
}

// NewDelegatedRelease constructs a delegated release.
func NewDelegatedRelease(number uint64, manifest string, del DelegatedSignature) SignedRelease {
	return SignedRelease{Number: number, Manifest: manifest, Delegated: &del}
}

// WithoutCredentials strips HTTP(S) usernames and refuses any remote carrying user:secret@.
func WithoutCredentials(remote string) (string, bool) {
	scheme, rest, ok := strings.Cut(remote, "://")
	if !ok {
		return remote, true
	}
	authEnd := strings.IndexAny(rest, "/?#")
	if authEnd < 0 {
		authEnd = len(rest)
	}
	authority := rest[:authEnd]
	path := rest[authEnd:]
	atIdx := strings.LastIndexByte(authority, '@')
	if atIdx < 0 {
		return remote, true
	}
	userinfo := authority[:atIdx]
	host := authority[atIdx+1:]
	if strings.Contains(userinfo, ":") {
		return "", false
	}
	switch strings.ToLower(scheme) {
	case "ssh", "git+ssh", "ssh+git":
		return remote, true
	default:
		return scheme + "://" + host + path, true
	}
}

// RemoteKey normalizes git remote URLs for repository identity matching.
func RemoteKey(remote string) string {
	r := strings.TrimSpace(remote)
	var host *string
	var path string
	schemes := [...]string{"ssh://", "git+ssh://", "ssh+git://", "git://", "https://", "http://"}
	matchedScheme := false
	for _, s := range schemes {
		if rest, ok := strings.CutPrefix(r, s); ok {
			if a, p, hasSlash := strings.Cut(rest, "/"); hasSlash {
				host = &a
				path = p
			} else {
				host = &rest
				path = ""
			}
			matchedScheme = true
			break
		}
	}
	if !matchedScheme {
		if rest, ok := strings.CutPrefix(r, "file://"); ok {
			path = rest
		} else if a, p, hasColon := strings.Cut(r, ":"); hasColon && a != "" && !strings.Contains(a, "/") {
			host = &a
			path = p
		} else {
			path = r
		}
	}
	path = strings.TrimRight(path, "/")
	path = strings.TrimSuffix(path, ".git")
	path = strings.TrimRight(path, "/")
	if host != nil {
		h := *host
		if idx := strings.LastIndexByte(h, '@'); idx >= 0 {
			h = h[idx+1:]
		}
		if idx := strings.IndexByte(h, ':'); idx >= 0 {
			h = h[:idx]
		}
		return strings.ToLower(h) + "/" + strings.TrimLeft(path, "/")
	}
	return path
}

// CheckCode formats the first four bytes of a manifest digest as "XXXX YYYY".
func CheckCode(digest []byte) string {
	n := min(len(digest), 4)
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%02X", digest[i])
	}
	hex := b.String()
	if len(hex) > 4 {
		return hex[:4] + " " + hex[4:]
	}
	return hex
}
