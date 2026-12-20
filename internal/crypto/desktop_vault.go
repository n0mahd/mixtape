package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	// DesktopVaultVersion is the on-disk Tier B passkey vault format version.
	DesktopVaultVersion uint32 = 2
	// DesktopMinPINLen is the minimum unlock PIN length in Unicode scalar values.
	DesktopMinPINLen = 6
	// DesktopPINCheckCanary is the domain-separated 32-byte canary encrypted under the PIN.
	DesktopPINCheckCanary = "mixtape-desktop-passkey-pin-v2!!"
	// DesktopPINCheckAAD is the AES-256-GCM AAD for pin_check.
	DesktopPINCheckAAD = "mixtape-passkey-v2-pin-check"
	// DesktopCredentialAADPrefix is the prefix before rp_id\0credential_id in credential AAD.
	DesktopCredentialAADPrefix = "mixtape-passkey-v2\x00"

	desktopSaltLen  = 16
	desktopNonceLen = 12
	desktopKeyLen   = 32

	desktopMinMemKiB uint32 = 1_024
	desktopMaxMemKiB uint32 = 256 * 1_024
	desktopMinIters  uint32 = 1
	desktopMaxIters  uint32 = 16
	desktopMinLanes  uint32 = 1
	desktopMaxLanes  uint32 = 8
)

// Desktop vault sentinel errors.
var (
	ErrDesktopVaultVersion = errors.New("unsupported desktop vault version")
	ErrDesktopBadKDFParams = errors.New("Argon2id parameters out of safe bounds")
	ErrDesktopPINTooShort  = errors.New("passkey PIN too short")
	ErrDesktopWrongPIN     = errors.New("incorrect passkey PIN")
	ErrDesktopCorruptVault = errors.New("corrupt encrypted desktop vault entry")
)

// KDFParams holds Argon2id parameters for Tier B Desktop vault key derivation.
type KDFParams struct {
	MCostKiB uint32 `json:"m_cost_kib"`
	TCost    uint32 `json:"t_cost"`
	PCost    uint32 `json:"p_cost"`
}

// DesktopProductionKDF is the production Argon2id parameter set (64 MiB, t=3, p=1).
var DesktopProductionKDF = KDFParams{
	MCostKiB: 65_536,
	TCost:    3,
	PCost:    1,
}

// DesktopTestingKDF is the fast Argon2id parameter set for tests (4 MiB, t=1, p=1).
var DesktopTestingKDF = KDFParams{
	MCostKiB: 4_096,
	TCost:    1,
	PCost:    1,
}

// ValidateKDFParams enforces DoS bounds (1..=256 MiB, 1..=16 iters, 1..=8 lanes)
// matching desktop/src/passkey.rs.
func ValidateKDFParams(kdf KDFParams) error {
	if kdf.MCostKiB < desktopMinMemKiB || kdf.MCostKiB > desktopMaxMemKiB ||
		kdf.TCost < desktopMinIters || kdf.TCost > desktopMaxIters ||
		kdf.PCost < desktopMinLanes || kdf.PCost > desktopMaxLanes {
		return fmt.Errorf("%w: m=%d KiB, t=%d, p=%d", ErrDesktopBadKDFParams, kdf.MCostKiB, kdf.TCost, kdf.PCost)
	}
	return nil
}

// DesktopEncryptedBlob is an Argon2id + AES-256-GCM encrypted blob in passkeys.json.
type DesktopEncryptedBlob struct {
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
	MCostKiB   uint32 `json:"m_cost_kib"`
	TCost      uint32 `json:"t_cost"`
	PCost      uint32 `json:"p_cost"`
}

// DesktopStoredCredential is one credential record in Mixtape Desktop's v2 passkeys.json.
type DesktopStoredCredential struct {
	RPID          string  `json:"rp_id"`
	CredentialID  string  `json:"credential_id"`
	UserID        *string `json:"user_id,omitempty"`
	PublicKeyCOSE string  `json:"public_key_cose"`
	SignCount     uint32  `json:"sign_count"`
	CreatedAt     uint64  `json:"created_at"`
	Storage       string  `json:"storage"`
	// Flattened Tier B encrypted blob fields (when Storage == "encrypted").
	Salt       string `json:"salt,omitempty"`
	Nonce      string `json:"nonce,omitempty"`
	Ciphertext string `json:"ciphertext,omitempty"`
	MCostKiB   uint32 `json:"m_cost_kib,omitempty"`
	TCost      uint32 `json:"t_cost,omitempty"`
	PCost      uint32 `json:"p_cost,omitempty"`
	// Flattened hardware/keychain backend fields.
	Label   string `json:"label,omitempty"`
	Account string `json:"account,omitempty"`
}

// EncryptedBlob extracts the Tier B encrypted blob when Storage == "encrypted".
func (c DesktopStoredCredential) EncryptedBlob() (DesktopEncryptedBlob, bool) {
	if c.Storage != "encrypted" {
		return DesktopEncryptedBlob{}, false
	}
	return DesktopEncryptedBlob{
		Salt:       c.Salt,
		Nonce:      c.Nonce,
		Ciphertext: c.Ciphertext,
		MCostKiB:   c.MCostKiB,
		TCost:      c.TCost,
		PCost:      c.PCost,
	}, true
}

// DesktopVaultFile is the top-level JSON schema of Mixtape Desktop's v2 passkeys.json.
type DesktopVaultFile struct {
	Version     uint32                    `json:"version"`
	PINCheck    *DesktopEncryptedBlob     `json:"pin_check,omitempty"`
	Credentials []DesktopStoredCredential `json:"credentials"`
}

// DesktopCredentialAAD builds the per-credential AES-256-GCM AAD:
// "mixtape-passkey-v2\x00" || rpID || "\x00" || credentialID.
func DesktopCredentialAAD(rpID, credentialID string) []byte {
	aad := make([]byte, 0, len(DesktopCredentialAADPrefix)+len(rpID)+1+len(credentialID))
	aad = append(aad, DesktopCredentialAADPrefix...)
	aad = append(aad, rpID...)
	aad = append(aad, 0)
	aad = append(aad, credentialID...)
	return aad
}

// EncryptDesktopBlob encrypts plaintext under pin using Argon2id + AES-256-GCM
// with fresh 16-byte salt and 12-byte nonce, clearing derived key bytes on exit.
func EncryptDesktopBlob(plaintext []byte, pin string, aad []byte, kdf KDFParams) (DesktopEncryptedBlob, error) {
	if utf8.RuneCountInString(pin) < DesktopMinPINLen {
		return DesktopEncryptedBlob{}, ErrDesktopPINTooShort
	}
	if err := ValidateKDFParams(kdf); err != nil {
		return DesktopEncryptedBlob{}, err
	}
	salt := make([]byte, desktopSaltLen)
	nonce := make([]byte, desktopNonceLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return DesktopEncryptedBlob{}, fmt.Errorf("generate salt: %w", err)
	}
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return DesktopEncryptedBlob{}, fmt.Errorf("generate nonce: %w", err)
	}

	pinBytes := []byte(pin)
	defer clear(pinBytes)
	key := deriveDesktopVaultKey(pinBytes, salt, kdf)
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return DesktopEncryptedBlob{}, fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return DesktopEncryptedBlob{}, fmt.Errorf("aes-gcm: %w", err)
	}
	ct := gcm.Seal(nil, nonce, plaintext, aad)
	return DesktopEncryptedBlob{
		Salt:       EncodeBase64URL(salt),
		Nonce:      EncodeBase64URL(nonce),
		Ciphertext: EncodeBase64URL(ct),
		MCostKiB:   kdf.MCostKiB,
		TCost:      kdf.TCost,
		PCost:      kdf.PCost,
	}, nil
}

// DecryptDesktopBlob decrypts a Tier B AES-256-GCM blob under pin and aad,
// wrapping the plaintext in SecretBytes and zeroing intermediate key material.
func DecryptDesktopBlob(blob DesktopEncryptedBlob, pin string, aad []byte) (*SecretBytes, error) {
	salt, err := DecodeBase64URL(blob.Salt)
	if err != nil || len(salt) != desktopSaltLen {
		return nil, ErrDesktopCorruptVault
	}
	nonce, err := DecodeBase64URL(blob.Nonce)
	if err != nil || len(nonce) != desktopNonceLen {
		return nil, ErrDesktopCorruptVault
	}
	ct, err := DecodeBase64URL(blob.Ciphertext)
	if err != nil {
		return nil, ErrDesktopCorruptVault
	}
	kdf := KDFParams{
		MCostKiB: blob.MCostKiB,
		TCost:    blob.TCost,
		PCost:    blob.PCost,
	}
	if kdfErr := ValidateKDFParams(kdf); kdfErr != nil {
		return nil, kdfErr
	}

	pinBytes := []byte(pin)
	defer clear(pinBytes)
	key := deriveDesktopVaultKey(pinBytes, salt, kdf)
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("aes-gcm: %w", err)
	}
	plain, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return nil, ErrDesktopWrongPIN
	}
	return AdoptSecretBytes(plain), nil
}

// VerifyDesktopPINCheck verifies that pin unlocks check and matches the
// domain-separated DesktopPINCheckCanary in constant time.
func VerifyDesktopPINCheck(check DesktopEncryptedBlob, pin string) error {
	plain, err := DecryptDesktopBlob(check, pin, []byte(DesktopPINCheckAAD))
	if err != nil {
		return err
	}
	defer plain.Zero()
	if subtle.ConstantTimeCompare(plain.Bytes(), []byte(DesktopPINCheckCanary)) != 1 {
		return ErrDesktopWrongPIN
	}
	return nil
}

// DecryptDesktopCredentialKey decrypts a Tier B encrypted credential's PKCS#8
// DER private key under pin and returns the parsed P-256 *ecdsa.PrivateKey
// alongside the raw PKCS#8 DER wrapped in SecretBytes.
func DecryptDesktopCredentialKey(cred DesktopStoredCredential, pin string) (*ecdsa.PrivateKey, *SecretBytes, error) {
	blob, ok := cred.EncryptedBlob()
	if !ok {
		return nil, nil, fmt.Errorf("%w: credential storage is %q", ErrDesktopCorruptVault, cred.Storage)
	}
	aad := DesktopCredentialAAD(cred.RPID, cred.CredentialID)
	pkcs8, err := DecryptDesktopBlob(blob, pin, aad)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(pkcs8.Bytes())
	if err != nil {
		pkcs8.Zero()
		return nil, nil, fmt.Errorf("%w: parse PKCS#8: %w", ErrDesktopCorruptVault, err)
	}
	ecKey, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || ecKey.Curve != elliptic.P256() {
		pkcs8.Zero()
		return nil, nil, fmt.Errorf("%w: expected P-256 private key", ErrDesktopCorruptVault)
	}
	return ecKey, pkcs8, nil
}

// SignDesktopAssertion signs a WebAuthn assertion ("webauthn.get") using a
// decrypted Desktop P-256 private key, matching desktop/src/passkey.rs.
func SignDesktopAssertion(priv *ecdsa.PrivateKey, credID, rpID, origin string, challenge []byte, signCount uint32) (Assertion, error) {
	if priv == nil || priv.Curve != elliptic.P256() {
		return Assertion{}, errors.New("expected non-nil P-256 private key")
	}
	rpHash := sha256.Sum256([]byte(rpID))
	authData := make([]byte, 37)
	copy(authData[:32], rpHash[:])
	authData[32] = webAuthnFlagUP | webAuthnFlagUV
	binary.BigEndian.PutUint32(authData[33:37], signCount)

	type clientData struct {
		Type        string `json:"type"`
		Challenge   string `json:"challenge"`
		Origin      string `json:"origin"`
		CrossOrigin bool   `json:"crossOrigin"`
	}
	clientJSON, err := MarshalCanonicalJSON(clientData{
		Type:        "webauthn.get",
		Challenge:   EncodeBase64URL(challenge),
		Origin:      origin,
		CrossOrigin: false,
	})
	if err != nil {
		return Assertion{}, fmt.Errorf("marshal clientDataJSON: %w", err)
	}

	clientHash := sha256.Sum256(clientJSON)
	payload := make([]byte, len(authData)+len(clientHash))
	copy(payload, authData)
	copy(payload[len(authData):], clientHash[:])

	digest := sha256.Sum256(payload)
	derSig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		return Assertion{}, fmt.Errorf("sign ES256 assertion: %w", err)
	}
	return Assertion{
		CredentialID:      credID,
		AuthenticatorData: EncodeBase64URL(authData),
		ClientDataJSON:    EncodeBase64URL(clientJSON),
		Signature:         EncodeBase64URL(derSig),
	}, nil
}

func deriveDesktopVaultKey(pin, salt []byte, kdf KDFParams) []byte {
	// PCost is validated in 1..=8 by ValidateKDFParams before calling this helper.
	return argon2.IDKey(pin, salt, kdf.TCost, kdf.MCostKiB, uint8(kdf.PCost), desktopKeyLen) // #nosec G115
}
