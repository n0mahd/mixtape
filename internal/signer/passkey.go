//go:build unix

package signer

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/fxamacker/cbor/v2"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// PasskeysFile is the filename of the passkey store inside stateDir.
	PasskeysFile = "passkeys.json"

	// coseAlgES256 is COSE ES256 (-7), requested during passkey enrolment.
	coseAlgES256 int64 = -7

	webAuthnFlagUP byte = 0x01
	webAuthnFlagUV byte = 0x04
	webAuthnFlagBE byte = 0x08
	webAuthnFlagBS byte = 0x10
	webAuthnFlagAT byte = 0x40
	webAuthnFlagED byte = 0x80

	maxKeyNameRunes  = 60
	maxCredIDLen     = 1023
	authDataMinBytes = 37
)

// KeyInfo is what the UI shows about an enrolled passkey. Never holds private key material.
type KeyInfo struct {
	// ID is the stable credential ID as unpadded base64url.
	ID string `json:"id"`
	// Name is the user-visible passkey label.
	Name string `json:"name"`
	// Added is the Unix timestamp (seconds) when the passkey was enrolled.
	Added uint64 `json:"added"`
	// LastUsed is the Unix timestamp (seconds) of the last authentication/assertion, if any.
	LastUsed *uint64 `json:"last_used,omitempty"`
	// AddedBy records how it was enrolled (Tailscale login, "setup link", or "signed in").
	AddedBy *string `json:"added_by,omitempty"`
}

// B64URL encodes raw bytes as unpadded base64url (matching mixtape_signer::b64url).
func B64URL(raw []byte) string {
	return mcrypto.EncodeBase64URL(raw)
}

// WebAuthnRP is the relying party descriptor sent in WebAuthn registration options.
type WebAuthnRP struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// WebAuthnUser is the user handle descriptor sent in WebAuthn registration options.
type WebAuthnUser struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// WebAuthnPubKeyCredParam specifies an accepted COSE public key algorithm.
type WebAuthnPubKeyCredParam struct {
	Type string `json:"type"`
	Alg  int64  `json:"alg"`
}

// WebAuthnCredDescriptor identifies an existing credential in allow/exclude lists.
type WebAuthnCredDescriptor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// WebAuthnAuthenticatorSelection configures authenticator requirements.
type WebAuthnAuthenticatorSelection struct {
	ResidentKey      string `json:"residentKey,omitempty"`
	UserVerification string `json:"userVerification"`
}

// PublicKeyCredentialCreationOptions is the WebAuthn registration options payload.
type PublicKeyCredentialCreationOptions struct {
	RP                     WebAuthnRP                     `json:"rp"`
	User                   WebAuthnUser                   `json:"user"`
	Challenge              string                         `json:"challenge"`
	PubKeyCredParams       []WebAuthnPubKeyCredParam      `json:"pubKeyCredParams"`
	ExcludeCredentials     []WebAuthnCredDescriptor       `json:"excludeCredentials,omitempty"`
	AuthenticatorSelection WebAuthnAuthenticatorSelection `json:"authenticatorSelection"`
	Attestation            string                         `json:"attestation"`
}

// CreationChallengeResponse wraps registration options for the browser WebAuthn API.
type CreationChallengeResponse struct {
	PublicKey PublicKeyCredentialCreationOptions `json:"publicKey"`
}

// PasskeyRegistration holds server-side state for an in-flight enrolment ceremony.
type PasskeyRegistration struct {
	Challenge []byte
	Origin    string
	RPID      string
	UserID    string
}

// PublicKeyCredentialRequestOptions is the WebAuthn authentication options payload.
type PublicKeyCredentialRequestOptions struct {
	Challenge        string                   `json:"challenge"`
	RPID             string                   `json:"rpId"`
	AllowCredentials []WebAuthnCredDescriptor `json:"allowCredentials,omitempty"`
	UserVerification string                   `json:"userVerification"`
}

// RequestChallengeResponse wraps authentication options for the browser WebAuthn API.
type RequestChallengeResponse struct {
	PublicKey PublicKeyCredentialRequestOptions `json:"publicKey"`
}

// PasskeyAuthentication holds server-side state for an in-flight sign-in ceremony.
type PasskeyAuthentication struct {
	Challenge []byte
	Origin    string
	RPID      string
}

// RegisterPublicKeyCredential is the browser's response to navigator.credentials.create().
type RegisterPublicKeyCredential struct {
	ID       string                       `json:"id"`
	RawID    string                       `json:"rawId,omitempty"`
	Type     string                       `json:"type,omitempty"`
	Response AuthenticatorAttestationResp `json:"response"`
}

// AuthenticatorAttestationResp carries base64url attestationObject and clientDataJSON.
type AuthenticatorAttestationResp struct {
	AttestationObject string `json:"attestationObject"`
	ClientDataJSON    string `json:"clientDataJSON"`
}

// PublicKeyCredential is the browser's response to navigator.credentials.get().
type PublicKeyCredential struct {
	ID       string                     `json:"id"`
	RawID    string                     `json:"rawId,omitempty"`
	Type     string                     `json:"type,omitempty"`
	Response AuthenticatorAssertionResp `json:"response"`
}

// AuthenticatorAssertionResp carries base64url assertion fields.
type AuthenticatorAssertionResp struct {
	AuthenticatorData string `json:"authenticatorData"`
	ClientDataJSON    string `json:"clientDataJSON"`
	Signature         string `json:"signature"`
}

// On-disk JSON structures compatible with Rust webauthn-rs 0.6 StoreFile.
type storeFileJSON struct {
	UserID string           `json:"user_id"`
	Keys   []storedKeyEntry `json:"keys"`
}

type storedKeyEntry struct {
	Name      string          `json:"name"`
	Added     uint64          `json:"added"`
	LastUsed  *uint64         `json:"last_used"`
	AddedBy   *string         `json:"added_by,omitempty"`
	Announced bool            `json:"announced"`
	SignCount uint32          `json:"sign_count"`
	Passkey   json.RawMessage `json:"passkey"`

	// Parsed fields populated on load/enrol; never serialized directly.
	parsed mcrypto.StoredPasskey `json:"-"`
}

type webAuthnRSPasskeyJSON struct {
	Cred webAuthnRSCredJSON `json:"cred"`
}

type webAuthnRSCredJSON struct {
	CredID             string                    `json:"cred_id"`
	Cred               webAuthnRSCOSEJSON        `json:"cred"`
	Counter            uint32                    `json:"counter"`
	Transports         any                       `json:"transports"`
	UserVerified       bool                      `json:"user_verified"`
	BackupEligible     bool                      `json:"backup_eligible"`
	BackupState        bool                      `json:"backup_state"`
	RegistrationPolicy string                    `json:"registration_policy"`
	Extensions         webAuthnRSExtensionsJSON  `json:"extensions"`
	Attestation        webAuthnRSAttestationJSON `json:"attestation"`
	AttestationFormat  string                    `json:"attestation_format"`
}

type webAuthnRSCOSEJSON struct {
	Type string               `json:"type_"`
	Key  webAuthnRSCOSEKeyObj `json:"key"`
}

type webAuthnRSCOSEKeyObj struct {
	ECEC2 *webAuthnRSECEC2JSON `json:"EC_EC2,omitempty"`
	ECOKP *webAuthnRSECOKPJSON `json:"EC_OKP,omitempty"`
}

type webAuthnRSECEC2JSON struct {
	Curve string `json:"curve"`
	X     string `json:"x"`
	Y     string `json:"y"`
}

type webAuthnRSECOKPJSON struct {
	Curve string `json:"curve"`
	X     string `json:"x"`
}

type webAuthnRSExtensionsJSON struct {
	CredProtect      string `json:"cred_protect"`
	HmacCreateSecret string `json:"hmac_create_secret"`
	AppID            string `json:"appid"`
	CredProps        string `json:"cred_props"`
}

type webAuthnRSAttestationJSON struct {
	Data     string `json:"data"`
	Metadata string `json:"metadata"`
}

// StoreHasKeys parses a passkeys.json payload and reports whether at least one
// valid owner passkey is enrolled (matching mixtape_signer::store_has_keys).
func StoreHasKeys(data []byte) (bool, error) {
	parsed, err := mcrypto.ParseWebAuthnRSStoreFile(data)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrStore, err)
	}
	return len(parsed.Keys) > 0, nil
}

// Signer manages the owner's passkeys and WebAuthn ceremonies in a private state
// directory (`<stateDir>/passkeys.json`, mode 0600 inside a 0700 directory).
type Signer struct {
	origin   string
	rpID     string
	stateDir string
	clock    func() uint64

	mu   sync.Mutex
	file storeFileJSON
}

// Open opens (or initializes) the passkey store in stateDir for a hub served at
// origin (for example "https://hub.example.ts.net:7443"). The relying party ID
// is the origin's hostname.
func Open(originURL, stateDir string) (*Signer, error) {
	origin, rpID, err := validateOrigin(originURL)
	if err != nil {
		return nil, err
	}

	root, err := ensurePrivateDir(stateDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	var sf storeFileJSON
	raw, readErr := readPrivateFile(root, PasskeysFile, maxStateFileLen)
	switch {
	case readErr == nil:
		loaded, parseErr := parseStoreFile(raw)
		if parseErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrStore, parseErr)
		}
		sf = loaded
	case errors.Is(readErr, os.ErrNotExist):
		uid, uuidErr := newUUIDv4()
		if uuidErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrStore, uuidErr)
		}
		sf = storeFileJSON{
			UserID: uid,
			Keys:   []storedKeyEntry{},
		}
	default:
		return nil, fmt.Errorf("%w: %w", ErrStore, readErr)
	}

	return &Signer{
		origin:   origin,
		rpID:     rpID,
		stateDir: stateDir,
		clock:    unixNow,
		file:     sf,
	}, nil
}

// Origin returns the canonical WebAuthn origin URL.
func (s *Signer) Origin() string {
	return s.origin
}

// RPID returns the relying party hostname derived from the origin.
func (s *Signer) RPID() string {
	return s.rpID
}

// UserID returns the stable WebAuthn user handle UUID for this store.
func (s *Signer) UserID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.UserID
}

// HasKeys reports whether at least one passkey is enrolled.
func (s *Signer) HasKeys() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.file.Keys) > 0
}

// Keys returns UI-safe metadata for all enrolled passkeys.
func (s *Signer) Keys() []KeyInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]KeyInfo, 0, len(s.file.Keys))
	for i := range s.file.Keys {
		out = append(out, keyInfoFromEntry(&s.file.Keys[i]))
	}
	return out
}

// OwnerKeys returns the owner's passkeys as public keys for release signature
// verification (matching mixtape_signer::Signer::owner_keys).
func (s *Signer) OwnerKeys() []mcrypto.OwnerKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]mcrypto.OwnerKey, 0, len(s.file.Keys))
	for i := range s.file.Keys {
		out = append(out, s.file.Keys[i].parsed.ToOwnerKey())
	}
	return out
}

// StartEnrol starts a WebAuthn passkey registration ceremony. Existing enrolled
// credentials are excluded so one authenticator is not enrolled twice.
func (s *Signer) StartEnrol() (*CreationChallengeResponse, *PasskeyRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	challenge, err := randomBytes(32)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrCeremony, err)
	}

	var exclude []WebAuthnCredDescriptor
	if len(s.file.Keys) > 0 {
		exclude = make([]WebAuthnCredDescriptor, 0, len(s.file.Keys))
		for i := range s.file.Keys {
			exclude = append(exclude, WebAuthnCredDescriptor{
				Type: "public-key",
				ID:   s.file.Keys[i].parsed.CredentialID,
			})
		}
	}

	userHandle := B64URL([]byte(s.file.UserID))
	options := &CreationChallengeResponse{
		PublicKey: PublicKeyCredentialCreationOptions{
			RP: WebAuthnRP{
				ID:   s.rpID,
				Name: "Mixtape",
			},
			User: WebAuthnUser{
				ID:          userHandle,
				Name:        "owner",
				DisplayName: "Mixtape owner",
			},
			Challenge: B64URL(challenge),
			PubKeyCredParams: []WebAuthnPubKeyCredParam{
				{Type: "public-key", Alg: coseAlgES256},
			},
			ExcludeCredentials: exclude,
			AuthenticatorSelection: WebAuthnAuthenticatorSelection{
				ResidentKey:      "required",
				UserVerification: "required",
			},
			Attestation: "none",
		},
	}
	state := &PasskeyRegistration{
		Challenge: challenge,
		Origin:    s.origin,
		RPID:      s.rpID,
		UserID:    s.file.UserID,
	}
	return options, state, nil
}

// FinishEnrol verifies an authenticator's registration response and persists
// the newly enrolled passkey atomically at mode 0600.
func (s *Signer) FinishEnrol(
	answer RegisterPublicKeyCredential,
	state *PasskeyRegistration,
	name string,
	addedBy string,
) (KeyInfo, error) {
	if state == nil || len(state.Challenge) == 0 {
		return KeyInfo{}, fmt.Errorf("%w: missing registration state", ErrCeremony)
	}
	if state.Origin != s.origin || state.RPID != s.rpID {
		return KeyInfo{}, fmt.Errorf("%w: mismatched registration state", ErrCeremony)
	}

	parsedCred, err := verifyRegistrationResponse(answer, state)
	if err != nil {
		return KeyInfo{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.file.Keys {
		if s.file.Keys[i].parsed.CredentialID == parsedCred.credID {
			return KeyInfo{}, ErrDuplicateKey
		}
	}

	cleanName := sanitizeKeyName(name, len(s.file.Keys)+1)
	now := s.clock()
	addedByCopy := addedBy
	// The first key is the owner's own; later keys are announced at sign-in.
	announced := len(s.file.Keys) == 0

	passkeyJSON, err := encodeWebAuthnRSPasskey(parsedCred)
	if err != nil {
		return KeyInfo{}, fmt.Errorf("%w: %w", ErrStore, err)
	}

	entry := storedKeyEntry{
		Name:      cleanName,
		Added:     now,
		LastUsed:  nil,
		AddedBy:   &addedByCopy,
		Announced: announced,
		SignCount: parsedCred.signCount,
		Passkey:   passkeyJSON,
		parsed: mcrypto.StoredPasskey{
			CredentialID:    parsedCred.credID,
			CredentialIDRaw: parsedCred.credIDRaw,
			RPID:            s.rpID,
			Name:            cleanName,
			Alg:             parsedCred.alg,
			PublicKey:       parsedCred.pubKey,
			PublicKeyB64URL: B64URL(parsedCred.pubKey),
			SignCount:       parsedCred.signCount,
			Added:           now,
			LastUsed:        nil,
			AddedBy:         &addedByCopy,
			Announced:       announced,
		},
	}

	s.file.Keys = append(s.file.Keys, entry)
	if saveErr := s.saveLocked(); saveErr != nil {
		s.file.Keys = s.file.Keys[:len(s.file.Keys)-1]
		return KeyInfo{}, saveErr
	}
	return keyInfoFromEntry(&entry), nil
}

// StartSignIn starts a WebAuthn authentication ceremony. Returns (nil, nil, nil)
// when no passkey is enrolled yet.
func (s *Signer) StartSignIn() (*RequestChallengeResponse, *PasskeyAuthentication, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.file.Keys) == 0 {
		return nil, nil, nil
	}

	challenge, err := randomBytes(32)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrCeremony, err)
	}

	allow := make([]WebAuthnCredDescriptor, 0, len(s.file.Keys))
	for i := range s.file.Keys {
		allow = append(allow, WebAuthnCredDescriptor{
			Type: "public-key",
			ID:   s.file.Keys[i].parsed.CredentialID,
		})
	}

	options := &RequestChallengeResponse{
		PublicKey: PublicKeyCredentialRequestOptions{
			Challenge:        B64URL(challenge),
			RPID:             s.rpID,
			AllowCredentials: allow,
			UserVerification: "required",
		},
	}
	state := &PasskeyAuthentication{
		Challenge: challenge,
		Origin:    s.origin,
		RPID:      s.rpID,
	}
	return options, state, nil
}

// FinishSignIn verifies a WebAuthn authentication assertion, enforces monotonic
// signature counter progression, updates last_used, and persists atomically.
func (s *Signer) FinishSignIn(
	answer PublicKeyCredential,
	state *PasskeyAuthentication,
) (KeyInfo, error) {
	if state == nil || len(state.Challenge) == 0 {
		return KeyInfo{}, fmt.Errorf("%w: missing authentication state", ErrCeremony)
	}
	if state.Origin != s.origin || state.RPID != s.rpID {
		return KeyInfo{}, fmt.Errorf("%w: mismatched authentication state", ErrCeremony)
	}

	credID := answer.ID
	if credID == "" {
		credID = answer.RawID
	}
	assertion := mcrypto.Assertion{
		CredentialID:      credID,
		AuthenticatorData: answer.Response.AuthenticatorData,
		ClientDataJSON:    answer.Response.ClientDataJSON,
		Signature:         answer.Response.Signature,
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findKeyIndexLocked(credID)
	if idx < 0 {
		return KeyInfo{}, ErrUnknownKey
	}

	entry := &s.file.Keys[idx]
	nextCount, err := entry.parsed.VerifyAssertion(state.Challenge, state.RPID, state.Origin, assertion)
	if err != nil {
		if errors.Is(err, mcrypto.ErrSignCountReplay) {
			return KeyInfo{}, fmt.Errorf("%w: %w", ErrSignCountReplay, err)
		}
		return KeyInfo{}, fmt.Errorf("%w: %w", ErrCeremony, err)
	}

	prevCount := entry.SignCount
	prevLastUsed := entry.LastUsed
	now := s.clock()
	entry.SignCount = nextCount
	entry.parsed.SignCount = nextCount
	entry.LastUsed = &now
	entry.parsed.LastUsed = &now

	if saveErr := s.saveLocked(); saveErr != nil {
		entry.SignCount = prevCount
		entry.parsed.SignCount = prevCount
		entry.LastUsed = prevLastUsed
		entry.parsed.LastUsed = prevLastUsed
		return KeyInfo{}, saveErr
	}
	return keyInfoFromEntry(entry), nil
}

// RecordAssertionUse records an assertion verified externally (such as a
// delegation sign-in assertion checked via crypto.VerifyDelegationAt), updating
// the key's signature counter and last_used timestamp while refusing counter
// replay per WebAuthn §6.1.1.
func (s *Signer) RecordAssertionUse(credentialID string, signCount uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findKeyIndexLocked(credentialID)
	if idx < 0 {
		return ErrUnknownKey
	}
	entry := &s.file.Keys[idx]
	nextCount, err := mcrypto.CheckAndAdvanceSignCount(entry.SignCount, signCount)
	if err != nil {
		return fmt.Errorf("%w: passkey %s showed signature counter %d, not above %d",
			ErrSignCountReplay, entry.Name, signCount, entry.SignCount)
	}

	prevCount := entry.SignCount
	prevLastUsed := entry.LastUsed
	now := s.clock()
	entry.SignCount = nextCount
	entry.parsed.SignCount = nextCount
	entry.LastUsed = &now
	entry.parsed.LastUsed = &now

	if saveErr := s.saveLocked(); saveErr != nil {
		entry.SignCount = prevCount
		entry.parsed.SignCount = prevCount
		entry.LastUsed = prevLastUsed
		entry.parsed.LastUsed = prevLastUsed
		return saveErr
	}
	return nil
}

// TakeNewKeys returns keys enrolled since the owner last signed in with another
// key and marks them as announced. A key is never announced to its own sign-in.
func (s *Signer) TakeNewKeys(signedInWith string) ([]KeyInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var announcedIdx []int
	var out []KeyInfo
	for i := range s.file.Keys {
		k := &s.file.Keys[i]
		if !k.Announced && k.parsed.CredentialID != signedInWith {
			k.Announced = true
			k.parsed.Announced = true
			announcedIdx = append(announcedIdx, i)
			out = append(out, keyInfoFromEntry(k))
		}
	}
	if len(out) > 0 {
		if err := s.saveLocked(); err != nil {
			for _, i := range announcedIdx {
				s.file.Keys[i].Announced = false
				s.file.Keys[i].parsed.Announced = false
			}
			return nil, err
		}
	}
	return out, nil
}

// Remove deletes an enrolled passkey by credential ID. The last remaining
// passkey cannot be removed (ErrLastKey).
func (s *Signer) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.file.Keys) <= 1 {
		return ErrLastKey
	}
	idx := s.findKeyIndexLocked(id)
	if idx < 0 {
		return ErrUnknownKey
	}
	removed := s.file.Keys[idx]
	s.file.Keys = append(s.file.Keys[:idx], s.file.Keys[idx+1:]...)
	if err := s.saveLocked(); err != nil {
		// Restore on write failure.
		restored := make([]storedKeyEntry, 0, len(s.file.Keys)+1)
		restored = append(restored, s.file.Keys[:idx]...)
		restored = append(restored, removed)
		restored = append(restored, s.file.Keys[idx:]...)
		s.file.Keys = restored
		return err
	}
	return nil
}

func (s *Signer) findKeyIndexLocked(credentialID string) int {
	rawID, err := mcrypto.DecodeBase64URL(credentialID)
	for i := range s.file.Keys {
		if s.file.Keys[i].parsed.CredentialID == credentialID {
			return i
		}
		if err == nil && bytes.Equal(s.file.Keys[i].parsed.CredentialIDRaw, rawID) {
			return i
		}
	}
	return -1
}

func (s *Signer) saveLocked() error {
	root, err := ensurePrivateDir(s.stateDir)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	data, err := json.MarshalIndent(&s.file, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrStore, err)
	}
	if writeErr := root.WriteAtomic(PasskeysFile, data, privateFileMode); writeErr != nil {
		return fmt.Errorf("%w: %w", ErrStore, writeErr)
	}
	return nil
}

func validateOrigin(raw string) (origin, rpID string, err error) {
	u, parseErr := url.Parse(raw)
	if parseErr != nil {
		return "", "", fmt.Errorf("%w: %s", ErrOrigin, raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", "", fmt.Errorf("%w: %s", ErrOrigin, raw)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || u.User != nil {
		return "", "", fmt.Errorf("%w: %s", ErrOrigin, raw)
	}
	if u.Path != "" && u.Path != "/" {
		return "", "", fmt.Errorf("%w: origin must not contain a path", ErrOrigin)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", "", fmt.Errorf("%w: origin must not contain query or fragment", ErrOrigin)
	}
	canonicalOrigin, canonicalRP, hubErr := mcrypto.ParseHubURL(raw)
	if hubErr != nil {
		return "", "", fmt.Errorf("%w: %s", ErrOrigin, raw)
	}
	return canonicalOrigin, canonicalRP, nil
}

func parseStoreFile(raw []byte) (storeFileJSON, error) {
	parsedStore, err := mcrypto.ParseWebAuthnRSStoreFile(raw)
	if err != nil {
		return storeFileJSON{}, err
	}
	var sf storeFileJSON
	if unmarshalErr := json.Unmarshal(raw, &sf); unmarshalErr != nil {
		return storeFileJSON{}, unmarshalErr
	}
	if len(sf.Keys) != len(parsedStore.Keys) {
		return storeFileJSON{}, errors.New("passkey count mismatch")
	}
	for i := range sf.Keys {
		sf.Keys[i].parsed = parsedStore.Keys[i]
		sf.Keys[i].Announced = parsedStore.Keys[i].Announced
		sf.Keys[i].SignCount = parsedStore.Keys[i].SignCount
	}
	return sf, nil
}

func keyInfoFromEntry(k *storedKeyEntry) KeyInfo {
	var lastUsed *uint64
	if k.LastUsed != nil {
		v := *k.LastUsed
		lastUsed = &v
	}
	var addedBy *string
	if k.AddedBy != nil {
		v := *k.AddedBy
		addedBy = &v
	}
	return KeyInfo{
		ID:       k.parsed.CredentialID,
		Name:     k.Name,
		Added:    k.Added,
		LastUsed: lastUsed,
		AddedBy:  addedBy,
	}
}

func sanitizeKeyName(name string, nextIndex int) string {
	trimmed := strings.TrimSpace(name)
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			continue
		}
		if count >= maxKeyNameRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	if b.Len() == 0 {
		return fmt.Sprintf("Passkey %d", nextIndex)
	}
	return b.String()
}

type verifiedRegistration struct {
	credID         string
	credIDRaw      []byte
	alg            mcrypto.KeyAlg
	pubKey         []byte
	signCount      uint32
	userVerified   bool
	backupEligible bool
	backupState    bool
}

var strictAttestCBORMode = mustStrictAttestCBORMode()

func mustStrictAttestCBORMode() cbor.DecMode {
	mode, err := cbor.DecOptions{
		DupMapKey: cbor.DupMapKeyEnforcedAPF,
		IntDec:    cbor.IntDecConvertNone,
	}.DecMode()
	if err != nil {
		panic(fmt.Sprintf("init strict CBOR dec mode: %v", err))
	}
	return mode
}

type registrationClientData struct {
	Type        string
	Challenge   string
	Origin      string
	CrossOrigin *bool
}

func parseStrictRegistrationClientData(raw []byte) (*registrationClientData, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}

	seen := make(map[string]struct{}, 8)
	var out registrationClientData
	var hasType, hasChallenge, hasOrigin bool

	for dec.More() {
		keyTok, keyErr := dec.Token()
		if keyErr != nil {
			return nil, keyErr
		}
		key, isStr := keyTok.(string)
		if !isStr {
			return nil, errors.New("expected string key")
		}
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		seen[key] = struct{}{}

		switch key {
		case "type":
			val, valErr := decodeJSONString(dec)
			if valErr != nil {
				return nil, valErr
			}
			out.Type = val
			hasType = true
		case "challenge":
			val, valErr := decodeJSONString(dec)
			if valErr != nil {
				return nil, valErr
			}
			out.Challenge = val
			hasChallenge = true
		case "origin":
			val, valErr := decodeJSONString(dec)
			if valErr != nil {
				return nil, valErr
			}
			out.Origin = val
			hasOrigin = true
		case "crossOrigin":
			var v *bool
			if decErr := dec.Decode(&v); decErr != nil {
				return nil, decErr
			}
			out.CrossOrigin = v
		default:
			var discard json.RawMessage
			if decErr := dec.Decode(&discard); decErr != nil {
				return nil, decErr
			}
		}
	}

	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("expected closing brace")
	}
	if _, extraErr := dec.Token(); !errors.Is(extraErr, io.EOF) {
		return nil, errors.New("trailing data in clientDataJSON")
	}
	if !hasType || !hasChallenge || !hasOrigin {
		return nil, errors.New("missing required clientDataJSON fields")
	}
	return &out, nil
}

func decodeJSONString(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	s, ok := tok.(string)
	if !ok {
		return "", errors.New("expected JSON string value")
	}
	return s, nil
}

func verifyRegistrationResponse(
	answer RegisterPublicKeyCredential,
	state *PasskeyRegistration,
) (*verifiedRegistration, error) {
	clientDataBytes, err := mcrypto.DecodeBase64URL(answer.Response.ClientDataJSON)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid clientDataJSON encoding", ErrCeremony)
	}
	clientData, err := parseStrictRegistrationClientData(clientDataBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid clientDataJSON", ErrCeremony)
	}
	if clientData.Type != "webauthn.create" {
		return nil, fmt.Errorf("%w: wrong ceremony type", ErrCeremony)
	}
	if !constantTimeEqualString(clientData.Challenge, B64URL(state.Challenge)) {
		return nil, fmt.Errorf("%w: challenge mismatch", ErrCeremony)
	}
	if clientData.Origin != state.Origin || (clientData.CrossOrigin != nil && *clientData.CrossOrigin) {
		return nil, fmt.Errorf("%w: origin mismatch", ErrCeremony)
	}

	attestBytes, err := mcrypto.DecodeBase64URL(answer.Response.AttestationObject)
	if err != nil || len(attestBytes) == 0 {
		return nil, fmt.Errorf("%w: invalid attestationObject encoding", ErrCeremony)
	}

	var decoded any
	rest, err := strictAttestCBORMode.UnmarshalFirst(attestBytes, &decoded)
	if err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("%w: malformed attestationObject CBOR", ErrCeremony)
	}
	attestMap, ok := decoded.(map[any]any)
	if !ok {
		return nil, fmt.Errorf("%w: attestationObject must be a CBOR map", ErrCeremony)
	}
	authDataRaw, ok := attestMap["authData"].([]byte)
	if !ok || len(authDataRaw) < authDataMinBytes+18 {
		return nil, fmt.Errorf("%w: missing or truncated authData", ErrCeremony)
	}

	rpHash := sha256.Sum256([]byte(state.RPID))
	if !bytes.Equal(authDataRaw[:32], rpHash[:]) {
		return nil, fmt.Errorf("%w: rpIdHash mismatch", ErrCeremony)
	}

	flags := authDataRaw[32]
	if flags&webAuthnFlagUP == 0 {
		return nil, fmt.Errorf("%w: user not present", ErrCeremony)
	}
	if flags&webAuthnFlagUV == 0 {
		return nil, fmt.Errorf("%w: user not verified", ErrCeremony)
	}
	if flags&webAuthnFlagAT == 0 {
		return nil, fmt.Errorf("%w: missing attested credential data", ErrCeremony)
	}

	signCount := binary.BigEndian.Uint32(authDataRaw[33:37])
	credIDLen := int(binary.BigEndian.Uint16(authDataRaw[53:55]))
	if credIDLen == 0 || credIDLen > maxCredIDLen || 55+credIDLen >= len(authDataRaw) {
		return nil, fmt.Errorf("%w: invalid credential ID length", ErrCeremony)
	}

	credIDRaw := make([]byte, credIDLen)
	copy(credIDRaw, authDataRaw[55:55+credIDLen])
	credIDB64 := B64URL(credIDRaw)

	// If the response includes id / rawId, ensure they match authData's credID.
	if answer.ID != "" {
		if idBytes, decErr := mcrypto.DecodeBase64URL(answer.ID); decErr != nil || !bytes.Equal(idBytes, credIDRaw) {
			return nil, fmt.Errorf("%w: credential id mismatch", ErrCeremony)
		}
	}
	if answer.RawID != "" {
		if idBytes, decErr := mcrypto.DecodeBase64URL(answer.RawID); decErr != nil || !bytes.Equal(idBytes, credIDRaw) {
			return nil, fmt.Errorf("%w: credential rawId mismatch", ErrCeremony)
		}
	}

	coseSection := authDataRaw[55+credIDLen:]
	var coseRaw []byte
	if flags&webAuthnFlagED != 0 {
		// Extensions follow the COSE key; isolate exact COSE key bytes first.
		var ignore any
		rem, firstErr := strictAttestCBORMode.UnmarshalFirst(coseSection, &ignore)
		if firstErr != nil || len(rem) == 0 {
			return nil, fmt.Errorf("%w: malformed COSE key or extensions", ErrCeremony)
		}
		coseRaw = coseSection[:len(coseSection)-len(rem)]
		// Validate trailing extensions CBOR is well-formed with no leftover garbage.
		var ext any
		extRem, extErr := strictAttestCBORMode.UnmarshalFirst(rem, &ext)
		if extErr != nil || len(extRem) != 0 {
			return nil, fmt.Errorf("%w: malformed authenticator extensions", ErrCeremony)
		}
	} else {
		coseRaw = coseSection
	}

	alg, pubKey, err := mcrypto.ParseCOSEKey(coseRaw)
	if err != nil {
		// Distinguish well-formed non-signing COSE key (e.g. RSA) from corrupt CBOR.
		var coseObj map[any]any
		if cborRem, cborErr := strictAttestCBORMode.UnmarshalFirst(coseRaw, &coseObj); cborErr == nil && len(cborRem) == 0 {
			return nil, ErrCantSign
		}
		return nil, fmt.Errorf("%w: invalid COSE public key", ErrCeremony)
	}

	return &verifiedRegistration{
		credID:         credIDB64,
		credIDRaw:      credIDRaw,
		alg:            alg,
		pubKey:         pubKey,
		signCount:      signCount,
		userVerified:   flags&webAuthnFlagUV != 0,
		backupEligible: flags&webAuthnFlagBE != 0,
		backupState:    flags&webAuthnFlagBS != 0,
	}, nil
}

func encodeWebAuthnRSPasskey(reg *verifiedRegistration) (json.RawMessage, error) {
	var cose webAuthnRSCOSEJSON
	switch reg.alg {
	case mcrypto.KeyAlgES256:
		if len(reg.pubKey) != 65 || reg.pubKey[0] != 0x04 {
			return nil, ErrCantSign
		}
		cose = webAuthnRSCOSEJSON{
			Type: "ES256",
			Key: webAuthnRSCOSEKeyObj{
				ECEC2: &webAuthnRSECEC2JSON{
					Curve: "SECP256R1",
					X:     B64URL(reg.pubKey[1:33]),
					Y:     B64URL(reg.pubKey[33:65]),
				},
			},
		}
	case mcrypto.KeyAlgEdDSA:
		if len(reg.pubKey) != 32 {
			return nil, ErrCantSign
		}
		cose = webAuthnRSCOSEJSON{
			Type: "EDDSA",
			Key: webAuthnRSCOSEKeyObj{
				ECOKP: &webAuthnRSECOKPJSON{
					Curve: "ED25519",
					X:     B64URL(reg.pubKey),
				},
			},
		}
	case mcrypto.KeyAlgEd25519MLDSA87:
		return nil, ErrCantSign
	default:
		return nil, ErrCantSign
	}

	doc := webAuthnRSPasskeyJSON{
		Cred: webAuthnRSCredJSON{
			CredID:             reg.credID,
			Cred:               cose,
			Counter:            reg.signCount,
			Transports:         nil,
			UserVerified:       reg.userVerified,
			BackupEligible:     reg.backupEligible,
			BackupState:        reg.backupState,
			RegistrationPolicy: "required",
			Extensions: webAuthnRSExtensionsJSON{
				CredProtect:      "Ignored",
				HmacCreateSecret: "NotRequested",
				AppID:            "NotRequested",
				CredProps:        "Ignored",
			},
			Attestation: webAuthnRSAttestationJSON{
				Data:     "None",
				Metadata: "None",
			},
			AttestationFormat: "none",
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func unixNow() uint64 {
	now := time.Now().Unix()
	if now < 0 {
		return 0
	}
	return uint64(now)
}
