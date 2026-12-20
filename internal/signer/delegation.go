//go:build unix

package signer

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	mgit "github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// DelegationFile is the on-disk filename for the active ephemeral delegation (mode 0600).
	DelegationFile = "delegation.json"
	// DelegationRevokedFile is the on-disk filename for revocation epoch and pause state (mode 0600).
	DelegationRevokedFile = "delegation-revoked.json"

	ceremonyTTL          = 5 * time.Minute
	ceremoniesPerSession = 4
	maxPendingCeremonies = 32
)

// DelegationStatus is the public status of the hub's background-sync delegation.
// Never contains secret key material.
type DelegationStatus struct {
	Active       bool    `json:"active"`
	ExpiresAt    *uint64 `json:"expires_at,omitempty"`
	NeverExpires bool    `json:"never_expires"`
	Paused       bool    `json:"paused"`
	PostQuantum  bool    `json:"post_quantum"`
}

// ActivatedResult describes the outcome of FinishCeremony when the passkey
// assertion succeeded.
type ActivatedResult struct {
	// Activated is true when background sync is now active, or false when it
	// stayed paused because the owner paused sync concurrently and resume was false.
	Activated bool
	// ExpiresAt is the delegation expiry (nil means no expiry; ends on Pause).
	ExpiresAt *uint64
}

// LegacyKeypair wraps a classical Ed25519 delegate signing keypair with
// value-receiver redaction so it can never leak into logs or JSON.
type LegacyKeypair struct {
	seed  *mcrypto.SecretBytes
	inner *mcrypto.LegacyEd25519Keypair
}

// LegacyKeypairFromSeed derives a classical Ed25519 delegate signing keypair
// from a 32-byte seed.
func LegacyKeypairFromSeed(seed []byte) (*LegacyKeypair, error) {
	inner, err := mcrypto.LegacyEd25519KeypairFromSeed(seed)
	if err != nil {
		return nil, err
	}
	return &LegacyKeypair{
		seed:  mcrypto.NewSecretBytes(seed),
		inner: inner,
	}, nil
}

// PublicKeyBytes returns a copy of the 32-byte Ed25519 public key.
func (k *LegacyKeypair) PublicKeyBytes() []byte {
	if k == nil || k.inner == nil {
		return nil
	}
	return k.inner.PublicKeyBytes()
}

// PublicKeyB64URL returns the unpadded base64url encoding of the 32-byte public key.
func (k *LegacyKeypair) PublicKeyB64URL() string {
	if k == nil || k.inner == nil {
		return ""
	}
	return k.inner.PublicKeyB64URL()
}

// Sign signs msg with Ed25519 and returns the 64-byte signature.
func (k *LegacyKeypair) Sign(msg []byte) ([]byte, error) {
	if k == nil || k.inner == nil {
		return nil, ErrNoActiveDelegation
	}
	return k.inner.Sign(msg)
}

// Zero clears secret key material from memory.
func (k *LegacyKeypair) Zero() {
	if k == nil {
		return
	}
	if k.seed != nil {
		k.seed.Zero()
		k.seed = nil
	}
	if k.inner != nil {
		k.inner.Zero()
		k.inner = nil
	}
}

// String implements fmt.Stringer with a value receiver.
func (k LegacyKeypair) String() string { return "<redacted>" }

// GoString implements fmt.GoStringer with a value receiver.
func (k LegacyKeypair) GoString() string { return "signer.LegacyKeypair(<redacted>)" }

// MarshalJSON refuses serialization of LegacyKeypair by value or pointer.
func (k LegacyKeypair) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses serialization of LegacyKeypair by value or pointer.
func (k LegacyKeypair) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

type activeDelegation struct {
	delegation mcrypto.SignedDelegation
	hybrid     *HybridKeypair
	legacy     *LegacyKeypair
	issuedAt   uint64
	expiresAt  *uint64
	scope      string
}

func (a *activeDelegation) zero() {
	if a == nil {
		return
	}
	if a.hybrid != nil {
		a.hybrid.Zero()
		a.hybrid = nil
	}
	if a.legacy != nil {
		a.legacy.Zero()
		a.legacy = nil
	}
}

func (a *activeDelegation) isPostQuantum() bool {
	return a != nil && a.hybrid != nil
}

type pendingDelegation struct {
	delegationBytes []byte
	hybrid          *HybridKeypair
	issuedAt        uint64
	expiresAt       *uint64
	scope           string
	session         string
	expires         time.Time
}

func (p *pendingDelegation) zero() {
	if p == nil {
		return
	}
	if p.hybrid != nil {
		p.hybrid.Zero()
		p.hybrid = nil
	}
}

func (p *pendingDelegation) usableBy(session string, now time.Time) bool {
	return p.expires.After(now) && constantTimeEqualString(p.session, session)
}

type storedDelegationJSON struct {
	Delegation  mcrypto.SignedDelegation `json:"delegation"`
	SecretKey   string                   `json:"secret_key"`
	PQSecretKey *string                  `json:"pq_secret_key,omitempty"`
	IssuedAt    uint64                   `json:"issued_at"`
	ExpiresAt   *uint64                  `json:"expires_at,omitempty"`
}

type storedRevocationJSON struct {
	RevokedBefore *uint64 `json:"revoked_before,omitempty"`
	Paused        bool    `json:"paused"`
}

// DelegationStore manages the active ephemeral hybrid Ed25519 + ML-DSA-87
// delegation (`delegation.json`, mode 0600), persisted revocation epoch and
// pause state (`delegation-revoked.json`, mode 0600), and pending WebAuthn
// delegation ceremonies.
type DelegationStore struct {
	stateDir string
	clock    func() uint64
	monoNow  func() time.Time

	revokedMu sync.Mutex
	revoked   storedRevocationJSON

	activeMu sync.Mutex
	active   *activeDelegation

	pendingMu     sync.Mutex
	pending       map[string]*pendingDelegation
	signinPending map[string]*pendingDelegation
}

// OpenDelegationStore opens `<stateDir>/delegation.json` and
// `<stateDir>/delegation-revoked.json` via safefs. Expired, revoked, corrupt,
// or retired routine-only delegations are discarded on load. Refuses symlinked
// paths or group/world-readable (`mode & 0o077 != 0`) delegation files.
func OpenDelegationStore(stateDir string) (*DelegationStore, error) {
	return openDelegationStoreAt(stateDir, unixNow())
}

func openDelegationStoreAt(stateDir string, now uint64) (*DelegationStore, error) {
	root, err := ensurePrivateDir(stateDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	revoked, err := loadRevokedFromRoot(root)
	if err != nil {
		return nil, err
	}

	loaded, err := loadDelegationFromRoot(root, now, revoked.RevokedBefore)
	if errors.Is(err, ErrNoActiveDelegation) {
		loaded = nil
	} else if err != nil {
		return nil, err
	}
	if revoked.Paused && loaded != nil {
		loaded.zero()
		loaded = nil
		removeFileBestEffort(root, DelegationFile)
	}

	return &DelegationStore{
		stateDir:      stateDir,
		clock:         unixNow,
		monoNow:       time.Now,
		revoked:       revoked,
		active:        loaded,
		pending:       make(map[string]*pendingDelegation),
		signinPending: make(map[string]*pendingDelegation),
	}, nil
}

// Close zeroes all in-memory secret keys and pending ceremonies.
func (d *DelegationStore) Close() {
	if d == nil {
		return
	}
	d.activeMu.Lock()
	if d.active != nil {
		d.active.zero()
		d.active = nil
	}
	d.activeMu.Unlock()

	d.pendingMu.Lock()
	for id, p := range d.pending {
		p.zero()
		delete(d.pending, id)
	}
	for id, p := range d.signinPending {
		p.zero()
		delete(d.signinPending, id)
	}
	d.pendingMu.Unlock()
}

// String redacts secret fields in formatted output.
func (d *DelegationStore) String() string {
	if d == nil {
		return "signer.DelegationStore(nil)"
	}
	return fmt.Sprintf("signer.DelegationStore(active=%v, paused=%v)", d.IsActive(d.clock()), d.IsPaused())
}

// GoString redacts secret fields in %#v output.
func (d *DelegationStore) GoString() string { return d.String() }

// MarshalJSON refuses serialization of DelegationStore.
func (d *DelegationStore) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses serialization of DelegationStore.
func (d *DelegationStore) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

// RevokedBefore returns the persisted monotonic delegation revocation cutoff, if any.
func (d *DelegationStore) RevokedBefore() *uint64 {
	d.revokedMu.Lock()
	defer d.revokedMu.Unlock()
	return cloneUint64Ptr(d.revoked.RevokedBefore)
}

// IsPaused reports whether the owner paused background sync.
func (d *DelegationStore) IsPaused() bool {
	d.revokedMu.Lock()
	defer d.revokedMu.Unlock()
	return d.revoked.Paused
}

// Scope returns the scope of the live delegation at Unix time now, or "" if none is live.
func (d *DelegationStore) Scope(now uint64) string {
	d.activeMu.Lock()
	defer d.activeMu.Unlock()
	if d.active == nil || !isDelegationLive(d.active.expiresAt, now) {
		return ""
	}
	return d.active.scope
}

// WantsActivation reports whether sign-in should also activate background sync:
// sync is not paused and no live full-scope delegation is active.
func (d *DelegationStore) WantsActivation(now uint64) bool {
	return !d.IsPaused() && d.Scope(now) != mcrypto.DelegationScopeFull
}

// Status returns the public delegation status at Unix time now, clearing and
// removing any expired delegation on disk.
func (d *DelegationStore) Status(now uint64) DelegationStatus {
	d.activeMu.Lock()
	if d.active != nil {
		if isDelegationLive(d.active.expiresAt, now) {
			exp := cloneUint64Ptr(d.active.expiresAt)
			pq := d.active.isPostQuantum()
			d.activeMu.Unlock()
			return DelegationStatus{
				Active:       true,
				ExpiresAt:    exp,
				NeverExpires: exp == nil,
				Paused:       false,
				PostQuantum:  pq,
			}
		}
		d.active.zero()
		d.active = nil
		d.activeMu.Unlock()
		d.removeDelegationFile()
	} else {
		d.activeMu.Unlock()
	}
	return DelegationStatus{
		Paused: d.IsPaused(),
	}
}

// IsActive reports whether a live delegation is active at Unix time now.
func (d *DelegationStore) IsActive(now uint64) bool {
	return d.Status(now).Active
}

// Revoke ends any active delegation, zeroes secret material in memory, deletes
// delegation.json, and advances the persisted revocation cutoff without pausing.
func (d *DelegationStore) Revoke() error {
	return d.end(nil)
}

// Pause revokes any active delegation and persists the paused flag so later
// sign-ins do not automatically resume background sync.
func (d *DelegationStore) Pause() error {
	paused := true
	return d.end(&paused)
}

func (d *DelegationStore) end(paused *bool) error {
	// Lock revokedMu before activeMu (same order as FinishCeremony).
	d.revokedMu.Lock()
	defer d.revokedMu.Unlock()

	var activeIssued *uint64
	d.activeMu.Lock()
	if d.active != nil {
		issued := d.active.issuedAt
		activeIssued = &issued
		d.active.zero()
		d.active = nil
	}
	d.activeMu.Unlock()

	d.removeDelegationFile()

	now := d.clock()
	minCutoff := now
	if activeIssued != nil {
		nextIssued := *activeIssued
		if nextIssued < ^uint64(0) {
			nextIssued++
		}
		if nextIssued > minCutoff {
			minCutoff = nextIssued
		}
	}
	nextCutoff := minCutoff
	if d.revoked.RevokedBefore != nil && *d.revoked.RevokedBefore > nextCutoff {
		nextCutoff = *d.revoked.RevokedBefore
	}
	nextPaused := d.revoked.Paused
	if paused != nil {
		nextPaused = *paused
	}
	stored := storedRevocationJSON{
		RevokedBefore: &nextCutoff,
		Paused:        nextPaused,
	}
	if err := d.writePrivateJSON(DelegationRevokedFile, &stored); err != nil {
		return fmt.Errorf("couldn't persist delegation revocation epoch: %w", err)
	}
	d.revoked = stored
	return nil
}

// StartCeremony begins an authenticated owner delegation ceremony, generating
// a fresh OS-CSPRNG hybrid Ed25519 + ML-DSA-87 keypair and returning
// (ceremonyID, challengeDigest, expiresAt).
func (d *DelegationStore) StartCeremony(
	hubOrigin, session string,
	now uint64,
	ttlSecs *uint64,
) (ceremonyID string, challenge [32]byte, expiresAt *uint64, err error) {
	return d.startCeremonyIn(false, hubOrigin, session, now, ttlSecs)
}

// StartSignInCeremony begins an unauthenticated sign-in delegation ceremony in
// a separate pending pool so sign-in traffic cannot evict owner ceremonies.
func (d *DelegationStore) StartSignInCeremony(
	hubOrigin, session string,
	now uint64,
	ttlSecs *uint64,
) (ceremonyID string, challenge [32]byte, expiresAt *uint64, err error) {
	return d.startCeremonyIn(true, hubOrigin, session, now, ttlSecs)
}

func (d *DelegationStore) startCeremonyIn(
	signinPool bool,
	hubOrigin, session string,
	now uint64,
	ttlSecs *uint64,
) (string, [32]byte, *uint64, error) {
	issuedAt := now
	if rb := d.RevokedBefore(); rb != nil && *rb > issuedAt {
		issuedAt = *rb
	}

	var expiresAt *uint64
	if ttlSecs != nil {
		clamped := max(uint64(1), min(*ttlSecs, mcrypto.MaxDelegationTTL))
		exp := saturatingAddU64(issuedAt, clamped)
		expiresAt = &exp
	}

	kp, err := GenerateHybridKeypair()
	if err != nil {
		return "", [32]byte{}, nil, err
	}

	alg := string(mcrypto.KeyAlgEd25519MLDSA87)
	delegation := mcrypto.Delegation{
		Format:            mcrypto.ReleaseFormat,
		Hub:               hubOrigin,
		DelegatePublicKey: kp.PublicKeyB64URL(),
		DelegateAlg:       &alg,
		IssuedAt:          issuedAt,
		ExpiresAt:         cloneUint64Ptr(expiresAt),
		Scope:             mcrypto.DelegationScopeFull,
	}
	delegationBytes, err := mcrypto.MarshalCanonicalJSON(delegation)
	if err != nil {
		kp.Zero()
		return "", [32]byte{}, nil, err
	}
	challenge := mcrypto.DelegationChallenge(delegationBytes)

	idBytes, err := randomBytes(32)
	if err != nil {
		kp.Zero()
		return "", [32]byte{}, nil, err
	}
	id := B64URL(idBytes)
	clear(idBytes)

	monoNow := d.monoNow()
	d.pendingMu.Lock()
	pool := d.pending
	if signinPool {
		pool = d.signinPending
	}
	pruneAndCapPending(pool, session, monoNow)
	pool[id] = &pendingDelegation{
		delegationBytes: delegationBytes,
		hybrid:          kp,
		issuedAt:        issuedAt,
		expiresAt:       cloneUint64Ptr(expiresAt),
		scope:           delegation.Scope,
		session:         session,
		expires:         monoNow.Add(ceremonyTTL),
	}
	d.pendingMu.Unlock()

	return id, challenge, expiresAt, nil
}

func pruneAndCapPending(pool map[string]*pendingDelegation, session string, now time.Time) {
	for k, p := range pool {
		if !p.expires.After(now) {
			p.zero()
			delete(pool, k)
		}
	}

	// Enforce per-session cap by evicting the oldest entry for this session.
	sessionCount := 0
	var oldestSessKey string
	var oldestSessTime time.Time
	for k, p := range pool {
		if constantTimeEqualString(p.session, session) {
			sessionCount++
			if oldestSessKey == "" || p.expires.Before(oldestSessTime) {
				oldestSessKey = k
				oldestSessTime = p.expires
			}
		}
	}
	if sessionCount >= ceremoniesPerSession && oldestSessKey != "" {
		pool[oldestSessKey].zero()
		delete(pool, oldestSessKey)
	}

	// Enforce global cap.
	for len(pool) >= maxPendingCeremonies {
		var oldestKey string
		var oldestTime time.Time
		for k, p := range pool {
			if oldestKey == "" || p.expires.Before(oldestTime) {
				oldestKey = k
				oldestTime = p.expires
			}
		}
		if oldestKey == "" {
			break
		}
		pool[oldestKey].zero()
		delete(pool, oldestKey)
	}
}

func (d *DelegationStore) takeCeremony(id, session string) *pendingDelegation {
	d.pendingMu.Lock()
	defer d.pendingMu.Unlock()

	p, ok := d.pending[id]
	if ok {
		delete(d.pending, id)
	} else {
		p, ok = d.signinPending[id]
		if ok {
			delete(d.signinPending, id)
		}
	}
	if !ok || p == nil {
		return nil
	}
	if !p.usableBy(session, d.monoNow()) {
		p.zero()
		return nil
	}
	return p
}

// FinishCeremony completes a delegation ceremony by verifying the owner's
// WebAuthn assertion via crypto.VerifyDelegationAt, recording the passkey's
// monotonic sign_count, persisting delegation.json (mode 0600), and activating
// the hybrid signing keypair in memory.
func (d *DelegationStore) FinishCeremony(
	id, session string,
	credential mcrypto.Assertion,
	origin string,
	passkeys *Signer,
	now uint64,
	resume bool,
) (ActivatedResult, error) {
	pending := d.takeCeremony(id, session)
	if pending == nil {
		return ActivatedResult{}, ErrCeremonyExpired
	}
	// Ensure pending seeds are zeroed on any early failure path.
	transferred := false
	defer func() {
		if !transferred {
			pending.zero()
		}
	}()

	if passkeys == nil {
		return ActivatedResult{}, ErrDelegationRefused
	}
	ownerKeys := passkeys.OwnerKeys()
	signed := mcrypto.SignedDelegation{
		Bytes:     mcrypto.JSONByteArray(pending.delegationBytes),
		Signature: credential,
	}

	d.revokedMu.Lock()
	defer d.revokedMu.Unlock()

	if _, err := mcrypto.VerifyDelegationAt(signed, origin, ownerKeys, now, d.revoked.RevokedBefore); err != nil {
		return ActivatedResult{}, fmt.Errorf("%w: %w", ErrDelegationRefused, err)
	}
	sc, err := mcrypto.ExtractAssertionSignCount(signed.Signature)
	if err != nil {
		return ActivatedResult{}, fmt.Errorf("%w: %w", ErrDelegationRefused, err)
	}
	if err := passkeys.RecordAssertionUse(signed.Signature.CredentialID, sc); err != nil {
		return ActivatedResult{}, fmt.Errorf("%w: %w", ErrDelegationRefused, err)
	}

	if !resume && d.revoked.Paused {
		return ActivatedResult{Activated: false}, nil
	}
	if d.revoked.Paused {
		stored := storedRevocationJSON{
			RevokedBefore: cloneUint64Ptr(d.revoked.RevokedBefore),
			Paused:        false,
		}
		if err := d.writePrivateJSON(DelegationRevokedFile, &stored); err != nil {
			return ActivatedResult{}, fmt.Errorf("%w: %w", ErrStore, err)
		}
		d.revoked = stored
	}

	active := &activeDelegation{
		delegation: signed,
		hybrid:     pending.hybrid,
		issuedAt:   pending.issuedAt,
		expiresAt:  cloneUint64Ptr(pending.expiresAt),
		scope:      pending.scope,
	}
	if err := d.activate(active); err != nil {
		return ActivatedResult{}, fmt.Errorf("%w: %w", ErrStore, err)
	}
	transferred = true
	return ActivatedResult{
		Activated: true,
		ExpiresAt: cloneUint64Ptr(pending.expiresAt),
	}, nil
}

func (d *DelegationStore) activate(active *activeDelegation) error {
	var edSeedB64 string
	var pqSeedB64 *string
	switch {
	case active.hybrid != nil && active.hybrid.edSeed != nil && active.hybrid.pqSeed != nil:
		edSeedB64 = B64URL(active.hybrid.edSeed.Bytes())
		pq := B64URL(active.hybrid.pqSeed.Bytes())
		pqSeedB64 = &pq
	case active.legacy != nil && active.legacy.seed != nil:
		edSeedB64 = B64URL(active.legacy.seed.Bytes())
	default:
		return ErrNoActiveDelegation
	}

	stored := storedDelegationJSON{
		Delegation:  active.delegation,
		SecretKey:   edSeedB64,
		PQSecretKey: pqSeedB64,
		IssuedAt:    active.issuedAt,
		ExpiresAt:   cloneUint64Ptr(active.expiresAt),
	}
	if err := d.writePrivateJSON(DelegationFile, &stored); err != nil {
		return err
	}

	d.activeMu.Lock()
	if d.active != nil {
		d.active.zero()
	}
	d.active = active
	d.activeMu.Unlock()
	return nil
}

// SignManifest signs manifestDigest (SHA-256 of canonical manifest bytes) with
// the active ephemeral hybrid Ed25519 + ML-DSA-87 keypair (deterministic FIPS
// 204 ML-DSA-87 with context "mixtape-release-v1") or a loaded legacy Ed25519
// delegation keypair. Clears and deletes an expired delegation.
func (d *DelegationStore) SignManifest(manifestDigest [32]byte, now uint64) (*mcrypto.DelegatedSignature, error) {
	d.activeMu.Lock()
	active := d.active
	if active == nil {
		d.activeMu.Unlock()
		return nil, ErrNoActiveDelegation
	}
	if !isDelegationLive(active.expiresAt, now) {
		active.zero()
		d.active = nil
		d.activeMu.Unlock()
		d.removeDelegationFile()
		return nil, ErrNoActiveDelegation
	}

	var sigBytes []byte
	var err error
	switch {
	case active.hybrid != nil:
		sigBytes, err = active.hybrid.SignDeterministic(manifestDigest[:])
	case active.legacy != nil:
		sigBytes, err = active.legacy.Sign(manifestDigest[:])
	default:
		d.activeMu.Unlock()
		return nil, ErrNoActiveDelegation
	}
	delegationCopy := mcrypto.SignedDelegation{
		Bytes:     slices.Clone(active.delegation.Bytes),
		Signature: active.delegation.Signature,
	}
	d.activeMu.Unlock()

	if err != nil {
		return nil, err
	}
	return &mcrypto.DelegatedSignature{
		Delegation: delegationCopy,
		Signature:  B64URL(sigBytes),
	}, nil
}

// SignRelease marshals manifest canonically (no HTML escaping), encodes it as
// unpadded base64url, hashes the exact bytes with SHA-256, and signs the digest
// with the active delegation.
func (d *DelegationStore) SignRelease(manifest mcrypto.Manifest, now uint64) (mcrypto.SignedRelease, error) {
	raw, err := mcrypto.MarshalCanonicalJSON(manifest)
	if err != nil {
		return mcrypto.SignedRelease{}, err
	}
	digest := sha256.Sum256(raw)
	delegated, err := d.SignManifest(digest, now)
	if err != nil {
		return mcrypto.SignedRelease{}, err
	}
	return mcrypto.SignedRelease{
		Number:    manifest.Number,
		Manifest:  B64URL(raw),
		Delegated: delegated,
	}, nil
}

// SignDelegatedReleaseDeterministic signs manifest deterministically using a
// hybrid Ed25519 + ML-DSA-87 keypair and its owner-signed delegation. The
// resulting SignedRelease matches Rust's mixtape-web delegation signer byte for byte.
func SignDelegatedReleaseDeterministic(
	manifest mcrypto.Manifest,
	delegation mcrypto.SignedDelegation,
	kp *HybridKeypair,
) (mcrypto.SignedRelease, error) {
	if kp == nil {
		return mcrypto.SignedRelease{}, ErrNoActiveDelegation
	}
	raw, err := mcrypto.MarshalCanonicalJSON(manifest)
	if err != nil {
		return mcrypto.SignedRelease{}, err
	}
	digest := sha256.Sum256(raw)
	sig, err := kp.SignDeterministic(digest[:])
	if err != nil {
		return mcrypto.SignedRelease{}, err
	}
	return mcrypto.SignedRelease{
		Number:   manifest.Number,
		Manifest: B64URL(raw),
		Delegated: &mcrypto.DelegatedSignature{
			Delegation: mcrypto.SignedDelegation{
				Bytes:     slices.Clone(delegation.Bytes),
				Signature: delegation.Signature,
			},
			Signature: B64URL(sig),
		},
	}, nil
}

// SignDelegatedReleaseLegacy signs manifest using a legacy classical Ed25519
// keypair and its owner-signed delegation.
func SignDelegatedReleaseLegacy(
	manifest mcrypto.Manifest,
	delegation mcrypto.SignedDelegation,
	kp *LegacyKeypair,
) (mcrypto.SignedRelease, error) {
	if kp == nil {
		return mcrypto.SignedRelease{}, ErrNoActiveDelegation
	}
	raw, err := mcrypto.MarshalCanonicalJSON(manifest)
	if err != nil {
		return mcrypto.SignedRelease{}, err
	}
	digest := sha256.Sum256(raw)
	sig, err := kp.Sign(digest[:])
	if err != nil {
		return mcrypto.SignedRelease{}, err
	}
	return mcrypto.SignedRelease{
		Number:   manifest.Number,
		Manifest: B64URL(raw),
		Delegated: &mcrypto.DelegatedSignature{
			Delegation: mcrypto.SignedDelegation{
				Bytes:     slices.Clone(delegation.Bytes),
				Signature: delegation.Signature,
			},
			Signature: B64URL(sig),
		},
	}, nil
}

// PinGitSource inspects a local git repository via internal/git and returns a
// manifest Source entry pinning its HEAD commit, verified tree hash, and
// optional origin remote URL.
func PinGitSource(repoPath string, id mcrypto.SourceID) (mcrypto.Source, error) {
	repo, err := mgit.Open(repoPath)
	if err != nil {
		return mcrypto.Source{}, err
	}
	defer func() {
		if closeErr := repo.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	head, err := repo.Head()
	if err != nil {
		return mcrypto.Source{}, err
	}
	if !kernel.IsHex(head.Commit, 40) && !kernel.IsHex(head.Commit, 64) {
		return mcrypto.Source{}, fmt.Errorf("invalid commit hash %q", head.Commit)
	}
	if !kernel.IsHex(head.Tree, 40) && !kernel.IsHex(head.Tree, 64) {
		return mcrypto.Source{}, fmt.Errorf("invalid tree hash %q", head.Tree)
	}

	var remotePtr *string
	if remote, remoteErr := repo.RemoteURL(); remoteErr == nil && remote != "" {
		r := remote
		remotePtr = &r
	}
	return mcrypto.Source{
		ID:     id,
		Remote: remotePtr,
		Commit: head.Commit,
		Tree:   head.Tree,
	}, nil
}

// VerifyRelease verifies an owner-signed release without Manifest.Check rules.
func VerifyRelease(signed mcrypto.SignedRelease, keys []mcrypto.OwnerKey, origin, rpID string) (*mcrypto.VerifiedRelease, error) {
	return mcrypto.VerifyRelease(signed, keys, origin, rpID)
}

// VerifyReleaseAt verifies an owner-signed or delegated release at Unix time now.
func VerifyReleaseAt(
	signed mcrypto.SignedRelease,
	hub string,
	keys []mcrypto.OwnerKey,
	lastApplied *uint64,
	now uint64,
	delegationsNotBefore *uint64,
) (*mcrypto.VerifiedRelease, error) {
	return mcrypto.VerifyReleaseAt(signed, hub, keys, lastApplied, now, delegationsNotBefore)
}

// VerifyStoredRelease verifies an already-stored release without failing on
// wall-clock delegation expiry.
func VerifyStoredRelease(
	signed mcrypto.SignedRelease,
	hub string,
	keys []mcrypto.OwnerKey,
	lastApplied *uint64,
) (*mcrypto.VerifiedRelease, error) {
	return mcrypto.VerifyStoredRelease(signed, hub, keys, lastApplied)
}

func (d *DelegationStore) writePrivateJSON(name string, v any) error {
	root, err := ensurePrivateDir(d.stateDir)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	raw, err := mcrypto.MarshalCanonicalJSON(v)
	if err != nil {
		return err
	}
	defer clear(raw)
	return root.WriteAtomic(name, raw, privateFileMode)
}

func (d *DelegationStore) removeDelegationFile() {
	root, err := safefs.OpenRootNoSymlinkAncestors(d.stateDir)
	if err != nil {
		return
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	removeFileBestEffort(root, DelegationFile)
}

func removeFileBestEffort(root *safefs.Root, name string) {
	if err := root.Remove(name); err != nil {
		_ = err
	}
}

func loadRevokedFromRoot(root *safefs.Root) (storedRevocationJSON, error) {
	raw, err := readPrivateFile(root, DelegationRevokedFile, maxStateFileLen)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return storedRevocationJSON{}, nil
		}
		return storedRevocationJSON{}, fmt.Errorf("%w: %w", ErrStore, err)
	}
	return parseRevokedBestEffort(raw), nil
}

func parseRevokedBestEffort(raw []byte) storedRevocationJSON {
	var sr storedRevocationJSON
	if err := json.Unmarshal(raw, &sr); err != nil {
		return storedRevocationJSON{}
	}
	return sr
}

func loadDelegationFromRoot(root *safefs.Root, now uint64, revokedBefore *uint64) (*activeDelegation, error) {
	raw, err := readPrivateFile(root, DelegationFile, maxStateFileLen)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoActiveDelegation
		}
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	}
	defer clear(raw)

	var stored storedDelegationJSON
	if unmarshalErr := json.Unmarshal(raw, &stored); unmarshalErr != nil {
		removeFileBestEffort(root, DelegationFile)
		return nil, ErrNoActiveDelegation
	}

	var signed mcrypto.Delegation
	if unmarshalErr := json.Unmarshal(stored.Delegation.Bytes, &signed); unmarshalErr != nil {
		removeFileBestEffort(root, DelegationFile)
		return nil, ErrNoActiveDelegation
	}
	if signed.Scope != mcrypto.DelegationScopeFull {
		// Retire pre-0108 routine-only or unknown scopes on startup.
		removeFileBestEffort(root, DelegationFile)
		return nil, ErrNoActiveDelegation
	}
	if !isDelegationLive(signed.ExpiresAt, now) ||
		(revokedBefore != nil && signed.IssuedAt < *revokedBefore) {
		removeFileBestEffort(root, DelegationFile)
		return nil, ErrNoActiveDelegation
	}

	edSeed, err := mcrypto.DecodeBase64URL(stored.SecretKey)
	if err != nil || len(edSeed) != ed25519.SeedSize {
		clear(edSeed)
		removeFileBestEffort(root, DelegationFile)
		return nil, ErrNoActiveDelegation
	}
	defer clear(edSeed)

	pkBytes, err := mcrypto.DecodeBase64URL(signed.DelegatePublicKey)
	if err != nil {
		removeFileBestEffort(root, DelegationFile)
		return nil, ErrNoActiveDelegation
	}

	alg, ok := signed.DelegateKeyAlg()
	if !ok {
		removeFileBestEffort(root, DelegationFile)
		return nil, ErrNoActiveDelegation
	}

	switch alg {
	case mcrypto.KeyAlgEdDSA:
		if stored.PQSecretKey != nil {
			removeFileBestEffort(root, DelegationFile)
			return nil, ErrNoActiveDelegation
		}
		kp, kpErr := LegacyKeypairFromSeed(edSeed)
		if kpErr != nil {
			removeFileBestEffort(root, DelegationFile)
			return nil, ErrNoActiveDelegation
		}
		if !bytes.Equal(pkBytes, kp.PublicKeyBytes()) {
			kp.Zero()
			removeFileBestEffort(root, DelegationFile)
			return nil, ErrNoActiveDelegation
		}
		return &activeDelegation{
			delegation: stored.Delegation,
			legacy:     kp,
			issuedAt:   signed.IssuedAt,
			expiresAt:  cloneUint64Ptr(signed.ExpiresAt),
			scope:      signed.Scope,
		}, nil

	case mcrypto.KeyAlgEd25519MLDSA87:
		if stored.PQSecretKey == nil {
			removeFileBestEffort(root, DelegationFile)
			return nil, ErrNoActiveDelegation
		}
		pqSeed, pqErr := mcrypto.DecodeBase64URL(*stored.PQSecretKey)
		if pqErr != nil || len(pqSeed) != 32 {
			clear(pqSeed)
			removeFileBestEffort(root, DelegationFile)
			return nil, ErrNoActiveDelegation
		}
		defer clear(pqSeed)

		kp, kpErr := HybridKeypairFromSeeds(edSeed, pqSeed)
		if kpErr != nil {
			removeFileBestEffort(root, DelegationFile)
			return nil, ErrNoActiveDelegation
		}
		if !bytes.Equal(pkBytes, kp.PublicKeyBytes()) {
			kp.Zero()
			removeFileBestEffort(root, DelegationFile)
			return nil, ErrNoActiveDelegation
		}
		return &activeDelegation{
			delegation: stored.Delegation,
			hybrid:     kp,
			issuedAt:   signed.IssuedAt,
			expiresAt:  cloneUint64Ptr(signed.ExpiresAt),
			scope:      signed.Scope,
		}, nil

	case mcrypto.KeyAlgES256:
		removeFileBestEffort(root, DelegationFile)
		return nil, ErrNoActiveDelegation
	default:
		removeFileBestEffort(root, DelegationFile)
		return nil, ErrNoActiveDelegation
	}
}

func isDelegationLive(expiresAt *uint64, now uint64) bool {
	return expiresAt == nil || now < *expiresAt
}

func cloneUint64Ptr(p *uint64) *uint64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func saturatingAddU64(a, b uint64) uint64 {
	sum := a + b
	if sum < a {
		return ^uint64(0)
	}
	return sum
}
