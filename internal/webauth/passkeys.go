package webauth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/fxamacker/cbor/v2"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	webAuthnFlagUP byte = 0x01
	webAuthnFlagUV byte = 0x04
	webAuthnFlagBE byte = 0x08
	webAuthnFlagBS byte = 0x10
	webAuthnFlagAT byte = 0x40
	webAuthnFlagED byte = 0x80

	authDataHeaderLen = 37 // 32 rpIdHash + 1 flags + 4 signCount
	aaguidLen         = 16
	credIDLenField    = 2
	minAttestedLen    = authDataHeaderLen + aaguidLen + credIDLenField

	coseAlgES256 int64 = -7
	coseAlgEdDSA int64 = -8
)

// Passkey store and WebAuthn ceremony sentinel errors matching
// crates/mixtape-signer/src/lib.rs.
var (
	ErrInvalidOrigin = errors.New("webauth: invalid passkey origin")
	ErrUnknownKey    = errors.New("webauth: no passkey with that id")
	ErrLastKey       = errors.New("webauth: the last passkey cannot be removed")
	ErrCantSign      = errors.New("webauth: passkey algorithm cannot sign updates (requires ES256 or Ed25519)")
	ErrDuplicateKey  = errors.New("webauth: passkey is already enrolled")
	ErrBadCeremony   = errors.New("webauth: passkey ceremony verification failed")
	ErrEmptyName     = errors.New("webauth: passkey name cannot be empty")
)

var strictCBORMode = mustInitStrictCBOR()

func mustInitStrictCBOR() cbor.DecMode {
	mode, err := cbor.DecOptions{
		DupMapKey: cbor.DupMapKeyEnforcedAPF,
		IntDec:    cbor.IntDecConvertNone,
	}.DecMode()
	if err != nil {
		panic("webauth: init strict CBOR mode: " + err.Error())
	}
	return mode
}

// PasskeyInfo describes an enrolled passkey for UI display (never key material).
type PasskeyInfo struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Alg       string  `json:"alg"`
	Added     uint64  `json:"added"`
	LastUsed  *uint64 `json:"last_used,omitempty"`
	AddedBy   *string `json:"added_by,omitempty"`
	SignCount uint32  `json:"sign_count"`
}

// CreationChallengeResponse matches the WebAuthn navigator.credentials.create
// JSON payload expected by browsers and TestPasskey.
type CreationChallengeResponse struct {
	PublicKey PublicKeyCredentialCreationOptions `json:"publicKey"`
}

// PublicKeyCredentialCreationOptions is the WebAuthn creation options object.
type PublicKeyCredentialCreationOptions struct {
	RP                     RelyingPartyEntity          `json:"rp"`
	User                   UserEntity                  `json:"user"`
	Challenge              string                      `json:"challenge"`
	PubKeyCredParams       []PubKeyCredParam           `json:"pubKeyCredParams"`
	Timeout                uint32                      `json:"timeout,omitempty"`
	ExcludeCredentials     []CredentialDescriptor      `json:"excludeCredentials,omitempty"`
	AuthenticatorSelection *AuthenticatorSelectionSpec `json:"authenticatorSelection,omitempty"`
	Attestation            string                      `json:"attestation"`
}

// RelyingPartyEntity identifies the Mixtape Hub relying party.
type RelyingPartyEntity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// UserEntity identifies the hub owner in a WebAuthn registration ceremony.
type UserEntity struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// PubKeyCredParam specifies one accepted COSE public key algorithm.
type PubKeyCredParam struct {
	Type string `json:"type"`
	Alg  int64  `json:"alg"`
}

// CredentialDescriptor identifies a credential for exclude/allow lists.
type CredentialDescriptor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// AuthenticatorSelectionSpec configures authenticator requirements.
type AuthenticatorSelectionSpec struct {
	UserVerification string `json:"userVerification"`
	ResidentKey      string `json:"residentKey,omitempty"`
}

// RequestChallengeResponse matches the WebAuthn navigator.credentials.get JSON
// payload expected by browsers and TestPasskey.
type RequestChallengeResponse struct {
	PublicKey PublicKeyCredentialRequestOptions `json:"publicKey"`
}

// PublicKeyCredentialRequestOptions is the WebAuthn authentication options object.
type PublicKeyCredentialRequestOptions struct {
	Challenge        string                 `json:"challenge"`
	Timeout          uint32                 `json:"timeout,omitempty"`
	RPID             string                 `json:"rpId"`
	AllowCredentials []CredentialDescriptor `json:"allowCredentials,omitempty"`
	UserVerification string                 `json:"userVerification"`
}

// RegisterCredential is the browser response from navigator.credentials.create.
type RegisterCredential struct {
	ID       string                      `json:"id"`
	RawID    string                      `json:"rawId,omitempty"`
	Type     string                      `json:"type"`
	Response AuthenticatorAttestationRes `json:"response"`
}

// AuthenticatorAttestationRes holds base64url-encoded attestation fields.
type AuthenticatorAttestationRes struct {
	AttestationObject string `json:"attestationObject"`
	ClientDataJSON    string `json:"clientDataJSON"`
}

// AssertionCredential is the browser response from navigator.credentials.get.
type AssertionCredential struct {
	ID       string                    `json:"id"`
	RawID    string                    `json:"rawId,omitempty"`
	Type     string                    `json:"type"`
	Response AuthenticatorAssertionRes `json:"response"`
}

// AuthenticatorAssertionRes holds base64url-encoded assertion fields.
type AuthenticatorAssertionRes struct {
	AuthenticatorData string `json:"authenticatorData"`
	ClientDataJSON    string `json:"clientDataJSON"`
	Signature         string `json:"signature"`
	UserHandle        string `json:"userHandle,omitempty"`
}

// ToCryptoAssertion converts a browser AssertionCredential into internal/crypto.Assertion.
func (c AssertionCredential) ToCryptoAssertion() mcrypto.Assertion {
	credID := c.ID
	if credID == "" {
		credID = c.RawID
	}
	return mcrypto.Assertion{
		CredentialID:      credID,
		AuthenticatorData: c.Response.AuthenticatorData,
		ClientDataJSON:    c.Response.ClientDataJSON,
		Signature:         c.Response.Signature,
	}
}

// RegistrationState holds server-side state for an in-flight WebAuthn
// registration ceremony. Value receivers redact the challenge in all outputs.
type RegistrationState struct {
	challenge []byte
	rpID      string
	origin    string
}

// Challenge returns a defensive copy of the expected WebAuthn challenge bytes.
func (s RegistrationState) Challenge() []byte {
	cp := make([]byte, len(s.challenge))
	copy(cp, s.challenge)
	return cp
}

// String redacts RegistrationState.
func (s RegistrationState) String() string { return "<redacted>" }

// GoString redacts RegistrationState.
func (s RegistrationState) GoString() string { return "webauth.RegistrationState(<redacted>)" }

// MarshalJSON refuses to serialize RegistrationState.
func (s RegistrationState) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses to serialize RegistrationState.
func (s RegistrationState) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

// AuthenticationState holds server-side state for an in-flight WebAuthn
// authentication or fresh-tap confirmation ceremony. Value receivers redact
// the challenge in all outputs.
type AuthenticationState struct {
	challenge []byte
	rpID      string
	origin    string
}

// Challenge returns a defensive copy of the expected WebAuthn challenge bytes.
func (s AuthenticationState) Challenge() []byte {
	cp := make([]byte, len(s.challenge))
	copy(cp, s.challenge)
	return cp
}

// String redacts AuthenticationState.
func (s AuthenticationState) String() string { return "<redacted>" }

// GoString redacts AuthenticationState.
func (s AuthenticationState) GoString() string { return "webauth.AuthenticationState(<redacted>)" }

// MarshalJSON refuses to serialize AuthenticationState.
func (s AuthenticationState) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses to serialize AuthenticationState.
func (s AuthenticationState) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }

// VerifiedRegistration holds the verified credential extracted from a
// WebAuthn registration attestation ceremony.
type VerifiedRegistration struct {
	CredentialID    string
	CredentialIDRaw []byte
	Alg             mcrypto.KeyAlg
	PublicKey       []byte
	SignCount       uint32
	UserVerified    bool
	BackupEligible  bool
	BackupState     bool
	AttestationFmt  string
}

// VerifyAttestation verifies a WebAuthn registration response
// (navigator.credentials.create) for rpID and origin against expectedChallenge:
//   - validates clientDataJSON strictly (no duplicate JSON keys, no trailing data)
//   - checks type == "webauthn.create", exact challenge, exact origin, crossOrigin != true
//   - strictly decodes CBOR attestationObject (rejecting duplicate map keys and trailing bytes)
//   - verifies rpIdHash == SHA-256(rpID), UP + UV + AT flags
//   - parses the attested COSE_Key via internal/crypto.ParseCOSEKey, refusing
//     non-signing algorithms (such as RS256) with ErrCantSign
func VerifyAttestation(expectedChallenge []byte, rpID, origin string, cred RegisterCredential) (*VerifiedRegistration, error) {
	if rpID == "" || origin == "" {
		return nil, ErrInvalidOrigin
	}
	if len(expectedChallenge) == 0 {
		return nil, fmt.Errorf("%w: empty challenge", ErrBadCeremony)
	}
	if cred.Type != "" && cred.Type != "public-key" {
		return nil, fmt.Errorf("%w: unsupported credential type %q", ErrBadCeremony, cred.Type)
	}

	clientDataRaw, err := mcrypto.DecodeBase64URL(cred.Response.ClientDataJSON)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid clientDataJSON", ErrBadCeremony)
	}
	clientData, err := parseStrictClientDataJSON(clientDataRaw)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadCeremony, err)
	}
	if clientData.Type != "webauthn.create" {
		return nil, fmt.Errorf("%w: clientData type is %q, want webauthn.create", ErrBadCeremony, clientData.Type)
	}
	if !SameSecret(clientData.Challenge, mcrypto.EncodeBase64URL(expectedChallenge)) {
		return nil, fmt.Errorf("%w: challenge mismatch", ErrBadCeremony)
	}
	if clientData.Origin != origin || (clientData.CrossOrigin != nil && *clientData.CrossOrigin) {
		return nil, fmt.Errorf("%w: origin mismatch", ErrBadCeremony)
	}

	attObjRaw, err := mcrypto.DecodeBase64URL(cred.Response.AttestationObject)
	if err != nil || len(attObjRaw) == 0 {
		return nil, fmt.Errorf("%w: invalid attestationObject", ErrBadCeremony)
	}
	var attMap map[string]any
	rest, err := strictCBORMode.UnmarshalFirst(attObjRaw, &attMap)
	if err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("%w: malformed CBOR attestationObject", ErrBadCeremony)
	}
	fmtStr, ok := attMap["fmt"].(string)
	if !ok || fmtStr == "" {
		return nil, fmt.Errorf("%w: missing attestation fmt", ErrBadCeremony)
	}
	authData, ok := attMap["authData"].([]byte)
	if !ok || len(authData) < minAttestedLen {
		return nil, fmt.Errorf("%w: invalid authData", ErrBadCeremony)
	}

	rpHash := sha256.Sum256([]byte(rpID))
	if !bytes.Equal(authData[:32], rpHash[:]) {
		return nil, fmt.Errorf("%w: rpIdHash mismatch", ErrBadCeremony)
	}
	flags := authData[32]
	if flags&webAuthnFlagUP == 0 {
		return nil, fmt.Errorf("%w: user not present", ErrBadCeremony)
	}
	if flags&webAuthnFlagUV == 0 {
		return nil, fmt.Errorf("%w: user not verified", ErrBadCeremony)
	}
	if flags&webAuthnFlagAT == 0 {
		return nil, fmt.Errorf("%w: missing attested credential data", ErrBadCeremony)
	}

	signCount := binary.BigEndian.Uint32(authData[33:37])
	credIDLen := int(binary.BigEndian.Uint16(authData[53:55]))
	if credIDLen == 0 || len(authData) < minAttestedLen+credIDLen {
		return nil, fmt.Errorf("%w: invalid credential ID length", ErrBadCeremony)
	}
	credIDRaw := make([]byte, credIDLen)
	copy(credIDRaw, authData[55:55+credIDLen])
	credIDB64 := mcrypto.EncodeBase64URL(credIDRaw)

	if cred.ID != "" {
		idBytes, decErr := mcrypto.DecodeBase64URL(cred.ID)
		if decErr != nil || !bytes.Equal(idBytes, credIDRaw) {
			return nil, fmt.Errorf("%w: credential id does not match authData", ErrBadCeremony)
		}
	}
	if cred.RawID != "" {
		rawIDBytes, decErr := mcrypto.DecodeBase64URL(cred.RawID)
		if decErr != nil || !bytes.Equal(rawIDBytes, credIDRaw) {
			return nil, fmt.Errorf("%w: rawId does not match authData", ErrBadCeremony)
		}
	}

	coseAndExt := authData[55+credIDLen:]
	if len(coseAndExt) == 0 {
		return nil, fmt.Errorf("%w: missing COSE public key", ErrBadCeremony)
	}
	coseBytes := coseAndExt
	if flags&webAuthnFlagED != 0 {
		// When extension data follows the COSE key, split off the first CBOR map.
		var rawKey cbor.RawMessage
		extRest, splitErr := strictCBORMode.UnmarshalFirst(coseAndExt, &rawKey)
		if splitErr != nil || len(rawKey) == 0 || len(extRest) == 0 {
			return nil, fmt.Errorf("%w: malformed COSE key or extensions", ErrBadCeremony)
		}
		coseBytes = rawKey
	}

	alg, pubKey, parseErr := mcrypto.ParseCOSEKey(coseBytes)
	if parseErr != nil {
		// Distinguish unsupported/non-signing COSE key algorithms (e.g. RS256) from malformed CBOR.
		if isUnsupportedNonSigningCOSE(coseBytes) {
			return nil, ErrCantSign
		}
		return nil, fmt.Errorf("%w: %w", ErrBadCeremony, parseErr)
	}
	if alg != mcrypto.KeyAlgES256 && alg != mcrypto.KeyAlgEdDSA {
		return nil, ErrCantSign
	}

	return &VerifiedRegistration{
		CredentialID:    credIDB64,
		CredentialIDRaw: credIDRaw,
		Alg:             alg,
		PublicKey:       pubKey,
		SignCount:       signCount,
		UserVerified:    flags&webAuthnFlagUV != 0,
		BackupEligible:  flags&webAuthnFlagBE != 0,
		BackupState:     flags&webAuthnFlagBS != 0,
		AttestationFmt:  fmtStr,
	}, nil
}

func isUnsupportedNonSigningCOSE(raw []byte) bool {
	var m map[any]any
	rest, err := strictCBORMode.UnmarshalFirst(raw, &m)
	if err != nil || len(rest) != 0 {
		return false
	}
	// If it's a valid CBOR map with kty/alg labels (e.g. RS256 kty=3 alg=-257)
	// that ParseCOSEKey rejected, report ErrCantSign.
	_, hasKty := m[int64(1)]
	if !hasKty {
		_, hasKty = m[uint64(1)]
	}
	_, hasAlg := m[int64(3)]
	if !hasAlg {
		_, hasAlg = m[uint64(3)]
	}
	return hasKty && hasAlg
}

type strictClientData struct {
	Type        string
	Challenge   string
	Origin      string
	CrossOrigin *bool
}

func parseStrictClientDataJSON(raw []byte) (*strictClientData, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	seen := make(map[string]struct{}, 8)
	var out strictClientData
	var hasType, hasChallenge, hasOrigin bool
	for dec.More() {
		keyTok, keyErr := dec.Token()
		if keyErr != nil {
			return nil, keyErr
		}
		key, isStr := keyTok.(string)
		if !isStr {
			return nil, errors.New("expected JSON string key")
		}
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		seen[key] = struct{}{}
		switch key {
		case "type":
			s, sErr := decodeStrictString(dec)
			if sErr != nil {
				return nil, sErr
			}
			out.Type = s
			hasType = true
		case "challenge":
			s, sErr := decodeStrictString(dec)
			if sErr != nil {
				return nil, sErr
			}
			out.Challenge = s
			hasChallenge = true
		case "origin":
			s, sErr := decodeStrictString(dec)
			if sErr != nil {
				return nil, sErr
			}
			out.Origin = s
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
	endDelim, ok := endTok.(json.Delim)
	if !ok || endDelim != '}' {
		return nil, errors.New("expected closing brace")
	}
	if _, extraErr := dec.Token(); !errors.Is(extraErr, io.EOF) {
		return nil, errors.New("trailing data after clientDataJSON")
	}
	if !hasType || !hasChallenge || !hasOrigin {
		return nil, errors.New("missing required clientDataJSON fields")
	}
	return &out, nil
}

func decodeStrictString(dec *json.Decoder) (string, error) {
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

// Legacy webauthn-rs 0.6 passkeys.json on-disk structures so existing Rust
// passkeys.json files round-trip verbatim with zero re-enrollment.

type diskPasskeysFile struct {
	UserID string           `json:"user_id"`
	Keys   []diskPasskeyRec `json:"keys"`
}

type diskPasskeyRec struct {
	Name      string          `json:"name"`
	Added     uint64          `json:"added"`
	LastUsed  *uint64         `json:"last_used"`
	AddedBy   *string         `json:"added_by,omitempty"`
	Announced bool            `json:"announced"`
	SignCount uint32          `json:"sign_count"`
	Passkey   diskWebAuthnRec `json:"passkey"`
}

type diskWebAuthnRec struct {
	Cred diskWebAuthnCred `json:"cred"`
}

type diskWebAuthnCred struct {
	CredID             string             `json:"cred_id"`
	Cred               diskWebAuthnCOSE   `json:"cred"`
	Counter            uint32             `json:"counter"`
	Transports         any                `json:"transports"`
	UserVerified       bool               `json:"user_verified"`
	BackupEligible     bool               `json:"backup_eligible"`
	BackupState        bool               `json:"backup_state"`
	RegistrationPolicy string             `json:"registration_policy"`
	Extensions         diskWebAuthnExt    `json:"extensions"`
	Attestation        diskWebAuthnAttest `json:"attestation"`
	AttestationFormat  string             `json:"attestation_format"`
}

type diskWebAuthnCOSE struct {
	Type string              `json:"type_"`
	Key  diskWebAuthnCOSEKey `json:"key"`
}

type diskWebAuthnCOSEKey struct {
	ECEC2 *diskWebAuthnECEC2 `json:"EC_EC2,omitempty"`
	ECOKP *diskWebAuthnECOKP `json:"EC_OKP,omitempty"`
}

type diskWebAuthnECEC2 struct {
	Curve string `json:"curve"`
	X     string `json:"x"`
	Y     string `json:"y"`
}

type diskWebAuthnECOKP struct {
	Curve string `json:"curve"`
	X     string `json:"x"`
}

type diskWebAuthnExt struct {
	CredProtect      any `json:"cred_protect"`
	HMACCreateSecret any `json:"hmac_create_secret"`
	AppID            any `json:"appid"`
	CredProps        any `json:"cred_props"`
}

type diskWebAuthnAttest struct {
	Data     any `json:"data"`
	Metadata any `json:"metadata"`
}

func buildDiskPasskeyRecord(v *VerifiedRegistration, name string, added uint64, addedBy string, announced bool) (diskPasskeyRec, error) {
	var cose diskWebAuthnCOSE
	switch v.Alg {
	case mcrypto.KeyAlgES256:
		if len(v.PublicKey) != 65 || v.PublicKey[0] != 0x04 {
			return diskPasskeyRec{}, fmt.Errorf("%w: invalid ES256 key", ErrBadCeremony)
		}
		cose = diskWebAuthnCOSE{
			Type: "ES256",
			Key: diskWebAuthnCOSEKey{
				ECEC2: &diskWebAuthnECEC2{
					Curve: "SECP256R1",
					X:     mcrypto.EncodeBase64URL(v.PublicKey[1:33]),
					Y:     mcrypto.EncodeBase64URL(v.PublicKey[33:65]),
				},
			},
		}
	case mcrypto.KeyAlgEdDSA:
		if len(v.PublicKey) != 32 {
			return diskPasskeyRec{}, fmt.Errorf("%w: invalid Ed25519 key", ErrBadCeremony)
		}
		cose = diskWebAuthnCOSE{
			Type: "EDDSA",
			Key: diskWebAuthnCOSEKey{
				ECOKP: &diskWebAuthnECOKP{
					Curve: "ED25519",
					X:     mcrypto.EncodeBase64URL(v.PublicKey),
				},
			},
		}
	case mcrypto.KeyAlgEd25519MLDSA87:
		return diskPasskeyRec{}, ErrCantSign
	default:
		return diskPasskeyRec{}, ErrCantSign
	}

	addedByCopy := addedBy
	attFmt := v.AttestationFmt
	if attFmt == "" {
		attFmt = "none"
	}
	return diskPasskeyRec{
		Name:      name,
		Added:     added,
		LastUsed:  nil,
		AddedBy:   &addedByCopy,
		Announced: announced,
		SignCount: v.SignCount,
		Passkey: diskWebAuthnRec{
			Cred: diskWebAuthnCred{
				CredID:             v.CredentialID,
				Cred:               cose,
				Counter:            v.SignCount,
				Transports:         nil,
				UserVerified:       v.UserVerified,
				BackupEligible:     v.BackupEligible,
				BackupState:        v.BackupState,
				RegistrationPolicy: "required",
				Extensions: diskWebAuthnExt{
					CredProtect:      "Ignored",
					HMACCreateSecret: "NotRequested",
					AppID:            "NotRequested",
					CredProps:        "Ignored",
				},
				Attestation: diskWebAuthnAttest{
					Data:     "None",
					Metadata: "None",
				},
				AttestationFormat: attFmt,
			},
		},
	}, nil
}

// StoreHasKeys parses a passkeys.json document and reports whether at least one
// valid owner passkey is enrolled.
func StoreHasKeys(data []byte) (bool, error) {
	store, err := mcrypto.ParseWebAuthnRSStoreFile(data)
	if err != nil {
		return false, err
	}
	return len(store.Keys) > 0, nil
}

// PasskeyStore manages enrolled owner passkeys in passkeys.json (mode 0600)
// with zero-reenrollment compatibility for Rust webauthn-rs 0.6 stores, and
// runs WebAuthn registration and authentication ceremonies.
type PasskeyStore struct {
	origin string
	rpID   string
	file   *JSONFile
	now    func() uint64

	mu      sync.Mutex
	userID  string
	keys    []mcrypto.StoredPasskey
	diskRec []diskPasskeyRec
}

// OpenPasskeyStore opens (or initializes) passkeys.json inside stateDir for a
// hub served at origin (e.g. "https://hub.example.ts.net:7443"). It fails
// closed if an existing passkeys.json is corrupt, oversized, or symlinked.
func OpenPasskeyStore(origin, stateDir string) (*PasskeyStore, error) {
	rpID, normalizedOrigin, err := parsePasskeyOrigin(origin)
	if err != nil {
		return nil, err
	}
	if dirErr := ensurePrivateDir(stateDir); dirErr != nil {
		return nil, dirErr
	}
	file := NewJSONFile(filepath.Join(stateDir, "passkeys.json")).PrivateDir()
	store := &PasskeyStore{
		origin: normalizedOrigin,
		rpID:   rpID,
		file:   file,
		now:    unixNow,
	}

	raw, readErr := loadPasskeysRaw(file)
	if readErr != nil {
		return nil, readErr
	}
	if raw == nil {
		store.userID = newUUIDv4()
		return store, nil
	}

	parsed, err := mcrypto.ParseWebAuthnRSStoreFile(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorruptJSON, err)
	}
	var disk diskPasskeysFile
	if err := json.Unmarshal(raw, &disk); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorruptJSON, err)
	}
	if len(disk.Keys) != len(parsed.Keys) {
		return nil, fmt.Errorf("%w: passkey count mismatch", ErrCorruptJSON)
	}
	// Preserve announced default=true matching Rust's serde default.
	for i := range disk.Keys {
		disk.Keys[i].Announced = parsed.Keys[i].Announced
		disk.Keys[i].SignCount = parsed.Keys[i].SignCount
	}
	store.userID = parsed.UserID
	store.keys = parsed.Keys
	store.diskRec = disk.Keys
	return store, nil
}

func loadPasskeysRaw(file *JSONFile) ([]byte, error) {
	var raw json.RawMessage
	found, err := file.LoadStrict(&raw)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return raw, nil
}

func parsePasskeyOrigin(origin string) (rpID, normalized string, err error) {
	u, parseErr := url.Parse(origin)
	if parseErr != nil {
		return "", "", fmt.Errorf("%w: %w", ErrInvalidOrigin, parseErr)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", "", fmt.Errorf("%w: unsupported scheme %q", ErrInvalidOrigin, u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return "", "", fmt.Errorf("%w: missing host", ErrInvalidOrigin)
	}
	return host, strings.TrimRight(origin, "/"), nil
}

// Origin returns the relying party origin URL.
func (s *PasskeyStore) Origin() string { return s.origin }

// RPID returns the relying party identifier (origin host).
func (s *PasskeyStore) RPID() string { return s.rpID }

// UserID returns the stable UUIDv4 user handle for this passkey store.
func (s *PasskeyStore) UserID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.userID
}

// HasKeys reports whether at least one passkey is enrolled.
func (s *PasskeyStore) HasKeys() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.keys) > 0
}

// Keys returns display metadata for all enrolled passkeys (never secret material).
func (s *PasskeyStore) Keys() []PasskeyInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PasskeyInfo, 0, len(s.keys))
	for i := range s.keys {
		out = append(out, storedPasskeyInfo(s.keys[i]))
	}
	return out
}

// OwnerKeys returns the public keys clients trust for signed releases.
func (s *PasskeyStore) OwnerKeys() []mcrypto.OwnerKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]mcrypto.OwnerKey, 0, len(s.keys))
	for i := range s.keys {
		if s.keys[i].Alg == mcrypto.KeyAlgES256 || s.keys[i].Alg == mcrypto.KeyAlgEdDSA {
			out = append(out, s.keys[i].ToOwnerKey())
		}
	}
	return out
}

// StartRegistration begins enrolling a new passkey, excluding already-enrolled
// credentials so an authenticator is not enrolled twice.
func (s *PasskeyStore) StartRegistration() (*CreationChallengeResponse, *RegistrationState, error) {
	s.mu.Lock()
	userID := s.userID
	exclude := make([]CredentialDescriptor, 0, len(s.keys))
	for i := range s.keys {
		exclude = append(exclude, CredentialDescriptor{
			Type: "public-key",
			ID:   s.keys[i].CredentialID,
		})
	}
	s.mu.Unlock()

	challenge := RandomBytes(32)
	opts := &CreationChallengeResponse{
		PublicKey: PublicKeyCredentialCreationOptions{
			RP: RelyingPartyEntity{
				ID:   s.rpID,
				Name: "Mixtape",
			},
			User: UserEntity{
				ID:          mcrypto.EncodeBase64URL([]byte(userID)),
				Name:        "owner",
				DisplayName: "Mixtape owner",
			},
			Challenge: mcrypto.EncodeBase64URL(challenge),
			PubKeyCredParams: []PubKeyCredParam{
				{Type: "public-key", Alg: coseAlgES256},
				{Type: "public-key", Alg: coseAlgEdDSA},
			},
			Timeout:            60_000,
			ExcludeCredentials: exclude,
			AuthenticatorSelection: &AuthenticatorSelectionSpec{
				UserVerification: "required",
			},
			Attestation: "none",
		},
	}
	state := &RegistrationState{
		challenge: challenge,
		rpID:      s.rpID,
		origin:    s.origin,
	}
	return opts, state, nil
}

// FinishRegistration verifies a browser registration response, rejects
// non-signing algorithms (ErrCantSign) and duplicates (ErrDuplicateKey), and
// persists the new passkey atomically (0600) in webauthn-rs 0.6 format.
func (s *PasskeyStore) FinishRegistration(cred RegisterCredential, state *RegistrationState, name, addedBy string) (PasskeyInfo, error) {
	if state == nil {
		return PasskeyInfo{}, fmt.Errorf("%w: missing registration state", ErrBadCeremony)
	}
	verified, err := VerifyAttestation(state.challenge, state.rpID, state.origin, cred)
	if err != nil {
		return PasskeyInfo{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.keys {
		if bytes.Equal(s.keys[i].CredentialIDRaw, verified.CredentialIDRaw) {
			return PasskeyInfo{}, ErrDuplicateKey
		}
	}

	clean := cleanPasskeyName(name)
	if clean == "" {
		clean = fmt.Sprintf("Passkey %d", len(s.keys)+1)
	}
	added := s.now()
	announced := len(s.keys) == 0
	diskRec, err := buildDiskPasskeyRecord(verified, clean, added, addedBy, announced)
	if err != nil {
		return PasskeyInfo{}, err
	}
	addedByCopy := addedBy
	stored := mcrypto.StoredPasskey{
		CredentialID:    verified.CredentialID,
		CredentialIDRaw: verified.CredentialIDRaw,
		RPID:            s.rpID,
		Name:            clean,
		Alg:             verified.Alg,
		PublicKey:       verified.PublicKey,
		PublicKeyB64URL: mcrypto.EncodeBase64URL(verified.PublicKey),
		SignCount:       verified.SignCount,
		Added:           added,
		LastUsed:        nil,
		AddedBy:         &addedByCopy,
		Announced:       announced,
	}

	nextDisk := append(append([]diskPasskeyRec(nil), s.diskRec...), diskRec)
	if saveErr := s.saveLocked(nextDisk); saveErr != nil {
		return PasskeyInfo{}, saveErr
	}
	s.diskRec = nextDisk
	s.keys = append(s.keys, stored)
	return storedPasskeyInfo(stored), nil
}

// StartAuthentication begins a WebAuthn sign-in or fresh-tap confirmation
// ceremony. Returns (nil, nil, nil) when no passkeys are enrolled yet.
func (s *PasskeyStore) StartAuthentication() (*RequestChallengeResponse, *AuthenticationState, error) {
	s.mu.Lock()
	if len(s.keys) == 0 {
		s.mu.Unlock()
		return nil, nil, nil
	}
	allow := make([]CredentialDescriptor, 0, len(s.keys))
	for i := range s.keys {
		allow = append(allow, CredentialDescriptor{
			Type: "public-key",
			ID:   s.keys[i].CredentialID,
		})
	}
	s.mu.Unlock()

	challenge := RandomBytes(32)
	opts := &RequestChallengeResponse{
		PublicKey: PublicKeyCredentialRequestOptions{
			Challenge:        mcrypto.EncodeBase64URL(challenge),
			Timeout:          60_000,
			RPID:             s.rpID,
			AllowCredentials: allow,
			UserVerification: "required",
		},
	}
	state := &AuthenticationState{
		challenge: challenge,
		rpID:      s.rpID,
		origin:    s.origin,
	}
	return opts, state, nil
}

// FinishAuthentication verifies a WebAuthn assertion against an enrolled
// passkey (including legacy webauthn-rs 0.6 passkeys loaded from disk),
// enforces monotonic sign_count progression, updates sign_count and last_used,
// and saves passkeys.json atomically (0600).
func (s *PasskeyStore) FinishAuthentication(cred AssertionCredential, state *AuthenticationState) (PasskeyInfo, error) {
	if state == nil {
		return PasskeyInfo{}, fmt.Errorf("%w: missing authentication state", ErrBadCeremony)
	}
	return s.VerifyAndRecordAssertion(cred.ToCryptoAssertion(), state.challenge)
}

// VerifyAndRecordAssertion verifies a raw internal/crypto.Assertion against
// the matching enrolled passkey, enforces monotonic sign_count progression,
// and atomically persists the updated counter and last_used timestamp.
func (s *PasskeyStore) VerifyAndRecordAssertion(assertion mcrypto.Assertion, expectedChallenge []byte) (PasskeyInfo, error) {
	assertedID, err := mcrypto.DecodeBase64URL(assertion.CredentialID)
	if err != nil || len(assertedID) == 0 {
		return PasskeyInfo{}, fmt.Errorf("%w: invalid credential id", ErrBadCeremony)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	for i := range s.keys {
		if bytes.Equal(s.keys[i].CredentialIDRaw, assertedID) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return PasskeyInfo{}, ErrUnknownKey
	}

	nextCount, err := s.keys[idx].VerifyAssertion(expectedChallenge, s.rpID, s.origin, assertion)
	if err != nil {
		return PasskeyInfo{}, err
	}

	now := s.now()
	nextDisk := append([]diskPasskeyRec(nil), s.diskRec...)
	nextDisk[idx].SignCount = nextCount
	nextDisk[idx].Passkey.Cred.Counter = nextCount
	lastUsed := now
	nextDisk[idx].LastUsed = &lastUsed

	if saveErr := s.saveLocked(nextDisk); saveErr != nil {
		return PasskeyInfo{}, saveErr
	}
	s.diskRec = nextDisk
	s.keys[idx].SignCount = nextCount
	s.keys[idx].LastUsed = &lastUsed
	return storedPasskeyInfo(s.keys[idx]), nil
}

// RecordAssertionUse records an assertion verified elsewhere (e.g. delegation
// signing) by advancing the stored sign_count monotonically and updating
// last_used atomically on disk.
func (s *PasskeyStore) RecordAssertionUse(credentialID string, signCount uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	for i := range s.keys {
		if s.keys[i].CredentialID == credentialID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrUnknownKey
	}
	nextCount, err := mcrypto.CheckAndAdvanceSignCount(s.keys[idx].SignCount, signCount)
	if err != nil {
		return err
	}
	now := s.now()
	nextDisk := append([]diskPasskeyRec(nil), s.diskRec...)
	nextDisk[idx].SignCount = nextCount
	nextDisk[idx].Passkey.Cred.Counter = nextCount
	lastUsed := now
	nextDisk[idx].LastUsed = &lastUsed

	if saveErr := s.saveLocked(nextDisk); saveErr != nil {
		return saveErr
	}
	s.diskRec = nextDisk
	s.keys[idx].SignCount = nextCount
	s.keys[idx].LastUsed = &lastUsed
	return nil
}

// Rename changes an enrolled passkey's display name and saves atomically.
func (s *PasskeyStore) Rename(id, newName string) (PasskeyInfo, error) {
	clean := cleanPasskeyName(newName)
	if clean == "" {
		return PasskeyInfo{}, ErrEmptyName
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	for i := range s.keys {
		if s.keys[i].CredentialID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return PasskeyInfo{}, ErrUnknownKey
	}
	nextDisk := append([]diskPasskeyRec(nil), s.diskRec...)
	nextDisk[idx].Name = clean
	if saveErr := s.saveLocked(nextDisk); saveErr != nil {
		return PasskeyInfo{}, saveErr
	}
	s.diskRec = nextDisk
	s.keys[idx].Name = clean
	return storedPasskeyInfo(s.keys[idx]), nil
}

// Remove deletes an enrolled passkey by credential ID. Refuses with ErrLastKey
// when only one passkey remains so the owner can never lock themselves out.
func (s *PasskeyStore) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.keys) <= 1 {
		return ErrLastKey
	}
	idx := -1
	for i := range s.keys {
		if s.keys[i].CredentialID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrUnknownKey
	}

	nextDisk := make([]diskPasskeyRec, 0, len(s.diskRec)-1)
	nextDisk = append(nextDisk, s.diskRec[:idx]...)
	nextDisk = append(nextDisk, s.diskRec[idx+1:]...)
	if saveErr := s.saveLocked(nextDisk); saveErr != nil {
		return saveErr
	}
	nextKeys := make([]mcrypto.StoredPasskey, 0, len(s.keys)-1)
	nextKeys = append(nextKeys, s.keys[:idx]...)
	nextKeys = append(nextKeys, s.keys[idx+1:]...)
	s.diskRec = nextDisk
	s.keys = nextKeys
	return nil
}

// TakeNewKeys returns passkeys added since the last sign-in by a different
// passkey and marks them announced on disk.
func (s *PasskeyStore) TakeNewKeys(signedInWith string) ([]PasskeyInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var indices []int
	for i := range s.keys {
		if !s.keys[i].Announced && s.keys[i].CredentialID != signedInWith {
			indices = append(indices, i)
		}
	}
	if len(indices) == 0 {
		return nil, nil
	}
	nextDisk := append([]diskPasskeyRec(nil), s.diskRec...)
	out := make([]PasskeyInfo, 0, len(indices))
	for _, idx := range indices {
		nextDisk[idx].Announced = true
	}
	if saveErr := s.saveLocked(nextDisk); saveErr != nil {
		return nil, saveErr
	}
	s.diskRec = nextDisk
	for _, idx := range indices {
		s.keys[idx].Announced = true
		out = append(out, storedPasskeyInfo(s.keys[idx]))
	}
	return out, nil
}

func (s *PasskeyStore) saveLocked(recs []diskPasskeyRec) error {
	return s.file.Save(diskPasskeysFile{
		UserID: s.userID,
		Keys:   recs,
	})
}

func storedPasskeyInfo(k mcrypto.StoredPasskey) PasskeyInfo {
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
	return PasskeyInfo{
		ID:        k.CredentialID,
		Name:      k.Name,
		Alg:       string(k.Alg),
		Added:     k.Added,
		LastUsed:  lastUsed,
		AddedBy:   addedBy,
		SignCount: k.SignCount,
	}
}

func cleanPasskeyName(raw string) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= 60 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func ensurePrivateDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("%w: empty state directory", ErrUnsafePath)
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return wrapSafeFSError(err)
	}
	cleanDir := filepath.Clean(dir)
	info, err := os.Lstat(cleanDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if mkErr := os.MkdirAll(cleanDir, 0o700); mkErr != nil {
			return mkErr
		}
		if checkErr := safefs.CheckNoSymlinksAlong(cleanDir); checkErr != nil {
			return wrapSafeFSError(checkErr)
		}
		info, err = os.Lstat(cleanDir)
		if err != nil {
			return err
		}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: %s is a symlink or not a directory", ErrUnsafePath, cleanDir)
	}
	return os.Chmod(cleanDir, 0o700) // #nosec G302 -- 0700 private directory permissions required for state dir
}

func newUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("webauth: uuid rand failed: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func unixNow() uint64 {
	n := time.Now().Unix()
	if n < 0 {
		return 0
	}
	return uint64(n)
}
