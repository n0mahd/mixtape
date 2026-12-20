package crypto

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
)

const (
	webAuthnFlagUP         byte = 0x01
	webAuthnFlagUV         byte = 0x04
	authDataMinLen              = 37
	ec2UncompressedLen          = 65
	maxP256DERSignatureLen      = 72
)

// Verification sentinel errors matching crates/mixtape-verify/src/lib.rs.
var (
	ErrNoHub             = errors.New("there is no hub address to check the assertion against")
	ErrUnknownKey        = errors.New("the assertion was made by a key that isn't an owner key")
	ErrMalformed         = errors.New("malformed input")
	ErrWrongType         = errors.New("the client data isn't for an assertion")
	ErrWrongChallenge    = errors.New("the assertion was made for a different challenge")
	ErrWrongOrigin       = errors.New("the assertion was made on a different origin")
	ErrWrongRP           = errors.New("the assertion was made for a different relying party")
	ErrNotPresent        = errors.New("the user wasn't present")
	ErrNotVerified       = errors.New("the user wasn't verified")
	ErrBadSignature      = errors.New("the signature doesn't verify")
	ErrDelegationExpired = errors.New("the delegation has expired")
	ErrDelegationRevoked = errors.New("the delegation was revoked by a newer owner update")
	ErrDelegationInvalid = errors.New("invalid delegation")
	ErrSignCountReplay   = errors.New("signature counter did not advance")
)

// Assertion is a WebAuthn assertion with unpadded base64url fields.
type Assertion struct {
	CredentialID      string `json:"credential_id"`
	AuthenticatorData string `json:"authenticator_data"`
	ClientDataJSON    string `json:"client_data_json"`
	Signature         string `json:"signature"`
}

// VerifyAssertion verifies a WebAuthn assertion against pubKeyBytes for alg,
// matching crates/mixtape-verify/src/lib.rs:
//   - verifies the cryptographic signature BEFORE parsing clientDataJSON
//   - accepts both low-S and high-S DER ES256 signatures
//   - uses strict Ed25519 verification matching ed25519_dalek::verify_strict
//   - rejects duplicate JSON fields in clientDataJSON
//   - checks type == "webauthn.get", challenge == base64url(expectedChallenge),
//     exact origin, crossOrigin != true, rpIdHash == SHA-256(rpID), and UP + UV flags
func VerifyAssertion(pubKeyBytes []byte, alg KeyAlg, expectedChallenge []byte, rpID, origin string, assertion Assertion) error {
	if rpID == "" || origin == "" {
		return ErrNoHub
	}
	if err := validatePublicKey(alg, pubKeyBytes); err != nil {
		return err
	}

	authData, err := DecodeBase64URL(assertion.AuthenticatorData)
	if err != nil {
		return fmt.Errorf("%w: authenticator data", ErrMalformed)
	}
	clientDataJSON, err := DecodeBase64URL(assertion.ClientDataJSON)
	if err != nil {
		return fmt.Errorf("%w: client data", ErrMalformed)
	}
	signature, err := DecodeBase64URL(assertion.Signature)
	if err != nil {
		return fmt.Errorf("%w: signature", ErrMalformed)
	}
	if len(authData) < authDataMinLen {
		return fmt.Errorf("%w: authenticator data", ErrMalformed)
	}

	clientHash := sha256.Sum256(clientDataJSON)
	message := make([]byte, len(authData)+len(clientHash))
	copy(message, authData)
	copy(message[len(authData):], clientHash[:])

	if sigErr := verifyRawSignature(alg, pubKeyBytes, message, signature); sigErr != nil {
		return sigErr
	}

	client, err := parseStrictClientData(clientDataJSON)
	if err != nil {
		return fmt.Errorf("%w: client data", ErrMalformed)
	}
	if client.Type != "webauthn.get" {
		return ErrWrongType
	}
	if client.Challenge != EncodeBase64URL(expectedChallenge) {
		return ErrWrongChallenge
	}
	if client.Origin != origin || (client.CrossOrigin != nil && *client.CrossOrigin) {
		return ErrWrongOrigin
	}

	rpHash := sha256.Sum256([]byte(rpID))
	if !bytes.Equal(authData[:32], rpHash[:]) {
		return ErrWrongRP
	}
	flags := authData[32]
	if flags&webAuthnFlagUP == 0 {
		return ErrNotPresent
	}
	if flags&webAuthnFlagUV == 0 {
		return ErrNotVerified
	}
	return nil
}

// ExtractAssertionSignCount extracts the big-endian 32-bit sign counter from
// an assertion's authenticator_data.
func ExtractAssertionSignCount(assertion Assertion) (uint32, error) {
	authData, err := DecodeBase64URL(assertion.AuthenticatorData)
	if err != nil || len(authData) < authDataMinLen {
		return 0, fmt.Errorf("%w: authenticator data", ErrMalformed)
	}
	return binary.BigEndian.Uint32(authData[33:37]), nil
}

// CheckAndAdvanceSignCount enforces WebAuthn §6.1.1 monotonic sign counter
// rules matching mixtape-signer's record_assertion_use:
//   - synced passkeys that report 0 always pass
//   - when both stored > 0 and incoming > 0, incoming must be strictly > stored
//   - returns max(stored, incoming)
func CheckAndAdvanceSignCount(stored, incoming uint32) (uint32, error) {
	if stored > 0 && incoming > 0 && incoming <= stored {
		return 0, fmt.Errorf("%w: got %d, stored %d", ErrSignCountReplay, incoming, stored)
	}
	if incoming > stored {
		return incoming, nil
	}
	return stored, nil
}

func validatePublicKey(alg KeyAlg, raw []byte) error {
	switch alg {
	case KeyAlgES256:
		if len(raw) != ec2UncompressedLen || raw[0] != 0x04 {
			return fmt.Errorf("%w: public key", ErrMalformed)
		}
		if _, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw); err != nil {
			return fmt.Errorf("%w: public key", ErrMalformed)
		}
		return nil
	case KeyAlgEdDSA:
		if err := ValidateEd25519PublicKey(raw); err != nil {
			return fmt.Errorf("%w: public key", ErrMalformed)
		}
		return nil
	case KeyAlgEd25519MLDSA87:
		if len(raw) != HybridMLDSA87PublicKeyLen {
			return fmt.Errorf("%w: public key", ErrMalformed)
		}
		if err := ValidateEd25519PublicKey(raw[:Ed25519PublicKeyLen]); err != nil {
			return fmt.Errorf("%w: public key", ErrMalformed)
		}
		if _, err := mldsa.NewPublicKey(mldsa.MLDSA87(), raw[Ed25519PublicKeyLen:]); err != nil {
			return fmt.Errorf("%w: public key", ErrMalformed)
		}
		return nil
	default:
		return fmt.Errorf("%w: public key", ErrMalformed)
	}
}

func verifyRawSignature(alg KeyAlg, pubKeyBytes, message, signature []byte) error {
	switch alg {
	case KeyAlgES256:
		pk, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubKeyBytes)
		if err != nil {
			return fmt.Errorf("%w: public key", ErrMalformed)
		}
		if !isValidECDSADER(signature) {
			return fmt.Errorf("%w: signature", ErrMalformed)
		}
		digest := sha256.Sum256(message)
		if !ecdsa.VerifyASN1(pk, digest[:], signature) {
			return ErrBadSignature
		}
		return nil

	case KeyAlgEdDSA:
		if len(signature) != Ed25519SignatureLen {
			return fmt.Errorf("%w: signature", ErrMalformed)
		}
		if !VerifyEd25519Strict(pubKeyBytes, message, signature) {
			return ErrBadSignature
		}
		return nil

	case KeyAlgEd25519MLDSA87:
		return VerifyHybridReleaseSignature(pubKeyBytes, message, signature)

	default:
		return fmt.Errorf("%w: public key", ErrMalformed)
	}
}

// isValidECDSADER checks that sig is a strict ASN.1 DER sequence of two
// positive integers (r, s) with no trailing bytes, matching p256's from_der.
func isValidECDSADER(sig []byte) bool {
	if len(sig) == 0 || len(sig) > maxP256DERSignatureLen {
		return false
	}
	var parsed struct {
		R, S *big.Int
	}
	rest, err := asn1.Unmarshal(sig, &parsed)
	if err != nil || len(rest) != 0 {
		return false
	}
	if parsed.R == nil || parsed.S == nil || parsed.R.Sign() <= 0 || parsed.S.Sign() <= 0 {
		return false
	}
	reencoded, err := asn1.Marshal(parsed)
	if err != nil {
		return false
	}
	return bytes.Equal(sig, reencoded)
}

type collectedClientData struct {
	Type        string
	Challenge   string
	Origin      string
	CrossOrigin *bool
}

// parseStrictClientData parses CollectedClientData rejecting duplicate JSON
// keys (matching Rust serde_json) and requiring type, challenge, and origin.
func parseStrictClientData(raw []byte) (*collectedClientData, error) {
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
	var out collectedClientData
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
			val, decErr := decodeStrictJSONString(dec)
			if decErr != nil {
				return nil, decErr
			}
			out.Type = val
			hasType = true
		case "challenge":
			val, decErr := decodeStrictJSONString(dec)
			if decErr != nil {
				return nil, decErr
			}
			out.Challenge = val
			hasChallenge = true
		case "origin":
			val, decErr := decodeStrictJSONString(dec)
			if decErr != nil {
				return nil, decErr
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

func decodeStrictJSONString(dec *json.Decoder) (string, error) {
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

// StoredPasskey represents a passkey parsed from a legacy webauthn-rs 0.6
// passkeys.json file for zero-reenrollment compatibility.
type StoredPasskey struct {
	CredentialID    string
	CredentialIDRaw []byte
	RPID            string
	Name            string
	Alg             KeyAlg
	PublicKey       []byte
	PublicKeyB64URL string
	SignCount       uint32
	Added           uint64
	LastUsed        *uint64
	AddedBy         *string
	Announced       bool
}

// ToOwnerKey converts the stored passkey into a Mixtape OwnerKey.
func (p StoredPasskey) ToOwnerKey() OwnerKey {
	return OwnerKey{
		CredentialID: p.CredentialID,
		Alg:          string(p.Alg),
		PublicKey:    p.PublicKeyB64URL,
		Name:         p.Name,
	}
}

// VerifyAssertion verifies assertion against this stored passkey and enforces
// monotonic sign_count progression, returning the updated sign_count.
func (p StoredPasskey) VerifyAssertion(expectedChallenge []byte, rpID, origin string, assertion Assertion) (uint32, error) {
	assertedID, err := DecodeBase64URL(assertion.CredentialID)
	if err != nil {
		return 0, fmt.Errorf("%w: credential id", ErrMalformed)
	}
	if !bytes.Equal(assertedID, p.CredentialIDRaw) {
		return 0, ErrUnknownKey
	}
	if verifyErr := VerifyAssertion(p.PublicKey, p.Alg, expectedChallenge, rpID, origin, assertion); verifyErr != nil {
		return 0, verifyErr
	}
	incomingCount, err := ExtractAssertionSignCount(assertion)
	if err != nil {
		return 0, err
	}
	return CheckAndAdvanceSignCount(p.SignCount, incomingCount)
}

// WebAuthnRSStore represents the parsed top-level legacy webauthn-rs 0.6
// passkeys.json file written by crates/mixtape-signer.
type WebAuthnRSStore struct {
	UserID string
	Keys   []StoredPasskey
}

type rawWebAuthnRSStoreFile struct {
	UserID string                   `json:"user_id"`
	Keys   []rawWebAuthnRSStoredKey `json:"keys"`
}

type rawWebAuthnRSStoredKey struct {
	Name      string               `json:"name"`
	Added     uint64               `json:"added"`
	LastUsed  *uint64              `json:"last_used"`
	AddedBy   *string              `json:"added_by"`
	Announced *bool                `json:"announced"`
	SignCount uint32               `json:"sign_count"`
	Passkey   rawWebAuthnRSPasskey `json:"passkey"`
}

type rawWebAuthnRSPasskey struct {
	Cred rawWebAuthnRSCred `json:"cred"`
}

type rawWebAuthnRSCred struct {
	CredID  string            `json:"cred_id"`
	Cred    rawWebAuthnRSCOSE `json:"cred"`
	Counter uint32            `json:"counter"`
}

type rawWebAuthnRSCOSE struct {
	Type string              `json:"type_"`
	Key  rawWebAuthnRSCOSKey `json:"key"`
}

type rawWebAuthnRSCOSKey struct {
	ECEC2 *rawWebAuthnRSECEC2 `json:"EC_EC2"`
	ECOKP *rawWebAuthnRSECOKP `json:"EC_OKP"`
}

type rawWebAuthnRSECEC2 struct {
	Curve string `json:"curve"`
	X     string `json:"x"`
	Y     string `json:"y"`
}

type rawWebAuthnRSECOKP struct {
	Curve string `json:"curve"`
	X     string `json:"x"`
}

// ParseWebAuthnRSStoreFile parses a legacy webauthn-rs 0.6 passkeys.json file
// (including its user_id and every enrolled key).
func ParseWebAuthnRSStoreFile(data []byte) (*WebAuthnRSStore, error) {
	var raw rawWebAuthnRSStoreFile
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse passkeys.json: %w", err)
	}
	if raw.UserID == "" {
		return nil, errors.New("passkeys.json missing user_id")
	}
	keys := make([]StoredPasskey, 0, len(raw.Keys))
	for i, entry := range raw.Keys {
		credIDRaw, err := DecodeBase64URL(entry.Passkey.Cred.CredID)
		if err != nil || len(credIDRaw) == 0 {
			return nil, fmt.Errorf("passkeys.json key[%d]: invalid cred_id", i)
		}
		alg, pubBytes, err := extractWebAuthnRSPublicKey(entry.Passkey.Cred.Cred)
		if err != nil {
			return nil, fmt.Errorf("passkeys.json key[%d]: %w", i, err)
		}
		announced := true
		if entry.Announced != nil {
			announced = *entry.Announced
		}
		keys = append(keys, StoredPasskey{
			CredentialID:    EncodeBase64URL(credIDRaw),
			CredentialIDRaw: credIDRaw,
			Name:            entry.Name,
			Alg:             alg,
			PublicKey:       pubBytes,
			PublicKeyB64URL: EncodeBase64URL(pubBytes),
			SignCount:       max(entry.SignCount, entry.Passkey.Cred.Counter),
			Added:           entry.Added,
			LastUsed:        entry.LastUsed,
			AddedBy:         entry.AddedBy,
			Announced:       announced,
		})
	}
	return &WebAuthnRSStore{
		UserID: raw.UserID,
		Keys:   keys,
	}, nil
}

// ParseWebAuthnRSStore parses a legacy webauthn-rs 0.6 passkeys.json file and
// returns the extracted StoredPasskey entries (zero-reenrollment adapter).
func ParseWebAuthnRSStore(data []byte) ([]StoredPasskey, error) {
	store, err := ParseWebAuthnRSStoreFile(data)
	if err != nil {
		return nil, err
	}
	return store.Keys, nil
}

func extractWebAuthnRSPublicKey(cose rawWebAuthnRSCOSE) (KeyAlg, []byte, error) {
	if cose.Key.ECEC2 != nil && cose.Key.ECOKP != nil {
		return "", nil, errors.New("ambiguous COSE public key containing both EC_EC2 and EC_OKP")
	}
	if cose.Key.ECEC2 != nil {
		if cose.Type != "ES256" {
			return "", nil, fmt.Errorf("unexpected COSE type %q for EC_EC2 key", cose.Type)
		}
		ec := cose.Key.ECEC2
		if ec.Curve != "SECP256R1" {
			return "", nil, fmt.Errorf("unsupported EC curve %q", ec.Curve)
		}
		x, err := DecodeBase64URL(ec.X)
		if err != nil || len(x) != 32 {
			return "", nil, errors.New("invalid P-256 x coordinate")
		}
		y, err := DecodeBase64URL(ec.Y)
		if err != nil || len(y) != 32 {
			return "", nil, errors.New("invalid P-256 y coordinate")
		}
		sec1 := make([]byte, 65)
		sec1[0] = 0x04
		copy(sec1[1:33], x)
		copy(sec1[33:65], y)
		if err := validatePublicKey(KeyAlgES256, sec1); err != nil {
			return "", nil, err
		}
		return KeyAlgES256, sec1, nil
	}
	if cose.Key.ECOKP != nil {
		if cose.Type != "EDDSA" {
			return "", nil, fmt.Errorf("unexpected COSE type %q for EC_OKP key", cose.Type)
		}
		okp := cose.Key.ECOKP
		if okp.Curve != "ED25519" {
			return "", nil, fmt.Errorf("unsupported OKP curve %q", okp.Curve)
		}
		x, err := DecodeBase64URL(okp.X)
		if err != nil || len(x) != Ed25519PublicKeyLen {
			return "", nil, errors.New("invalid Ed25519 public key")
		}
		if err := validatePublicKey(KeyAlgEdDSA, x); err != nil {
			return "", nil, err
		}
		return KeyAlgEdDSA, x, nil
	}
	return "", nil, errors.New("unsupported or missing COSE public key")
}
