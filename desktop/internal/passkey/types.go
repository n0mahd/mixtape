// Package passkey implements Mixtape Desktop's 4-tier native WebAuthn Level 2 ES256
// (P-256, COSE alg -7) passkey authenticator and agent-resistant credential store:
//
//   - Tier A1 (macOS Secure Enclave): hardware P-256 keys in Data Protection Keychain
//     gated by SecAccessControl Touch ID / user presence.
//   - Tier A2 (macOS Touch ID + Login Keychain): Login Keychain keys gated by native
//     LAContext (DeviceOwnerAuthentication) for ad-hoc/self-built Mac apps.
//   - Tier B (Argon2id + AES-256-GCM encrypted vault): 100% wire & on-disk parity with
//     Mixtape Desktop's v2 passkeys.json and testdata/go-parity/desktop_vault.json.
//   - Tier C (Linux root-isolated Polkit helper): /usr/local/libexec/mixtape-passkey-helper
//     invoked via allowlisted pkexec + dev.mxtp.passkey.sign, with compile-time SHA-256
//     pinned 1-click GUI installer.
package passkey

import (
	"errors"
	"fmt"
	"unicode/utf8"

	mxcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// MinPINLen is the minimum unlock PIN/passphrase length in Unicode scalar values.
	MinPINLen = mxcrypto.DesktopMinPINLen
	// StoreVersion is the on-disk v2 passkeys.json format version.
	StoreVersion = mxcrypto.DesktopVaultVersion

	coseAlgES256      = -7
	flagsCreate       = 0x45 // UP (0x01) | UV (0x04) | AT (0x40)
	flagsGet          = 0x05 // UP (0x01) | UV (0x04)
	credentialIDLen   = 32
	maxChallengeBytes = 4096
	maxVaultFileBytes = 4 * 1024 * 1024
)

// BackendKind identifies the active key-custodian backend reported to the UI.
type BackendKind string

const (
	// BackendSecureEnclave is Tier A1: macOS Secure Enclave + Touch ID.
	BackendSecureEnclave BackendKind = "secure-enclave"
	// BackendMacosTouchID is Tier A2: macOS Touch ID (LAContext) + Login Keychain.
	BackendMacosTouchID BackendKind = "macos-touch-id"
	// BackendEncryptedVault is Tier B: Argon2id + AES-256-GCM PIN-encrypted vault.
	BackendEncryptedVault BackendKind = "encrypted-vault"
	// BackendLinuxPolkitHelper is Tier C: Linux root-isolated Polkit + pam_fprintd helper.
	BackendLinuxPolkitHelper BackendKind = "linux-polkit-helper"
)

// IsBiometric reports whether this backend uses OS biometric/hardware verification
// rather than a local unlock PIN.
func (b BackendKind) IsBiometric() bool {
	return b == BackendSecureEnclave || b == BackendMacosTouchID || b == BackendLinuxPolkitHelper
}

// SecretPIN holds a user-entered unlock PIN/passphrase with redacted formatting,
// refused JSON/text marshaling, and explicit buffer zeroing.
type SecretPIN struct {
	buf []byte
}

// NewSecretPIN copies raw into a zeroable SecretPIN.
func NewSecretPIN(raw string) *SecretPIN {
	b := []byte(raw)
	return &SecretPIN{buf: b}
}

// AdoptSecretPIN takes ownership of b without copying.
func AdoptSecretPIN(b []byte) *SecretPIN {
	return &SecretPIN{buf: b}
}

// String implements fmt.Stringer and always redacts the PIN.
func (p SecretPIN) String() string { return "<redacted-pin>" }

// GoString implements fmt.GoStringer and always redacts the PIN.
func (p SecretPIN) GoString() string { return "passkey.SecretPIN(<redacted>)" }

// MarshalJSON always refuses serialization so a PIN never leaks into JSON.
func (p SecretPIN) MarshalJSON() ([]byte, error) {
	return nil, mxcrypto.ErrSecretSerialization
}

// MarshalText always refuses serialization so a PIN never leaks into text.
func (p SecretPIN) MarshalText() ([]byte, error) {
	return nil, mxcrypto.ErrSecretSerialization
}

// Bytes returns the underlying PIN bytes. Callers must not retain or log them.
func (p *SecretPIN) Bytes() []byte {
	if p == nil {
		return nil
	}
	return p.buf
}

// RuneCount returns the Unicode scalar count of the PIN.
func (p *SecretPIN) RuneCount() int {
	if p == nil {
		return 0
	}
	return utf8.RuneCount(p.buf)
}

// Zero overwrites the PIN buffer with zeros and clears the reference.
func (p *SecretPIN) Zero() {
	if p == nil {
		return
	}
	clear(p.buf)
	p.buf = nil
}

// ErrorCode categorizes structured WebAuthn authenticator errors.
type ErrorCode string

// Standard WebAuthn authenticator error codes matching desktop/src/passkey.rs.
const (
	CodeSecurity          ErrorCode = "security_error"
	CodeInvalidInput      ErrorCode = "invalid_input"
	CodeNotSupported      ErrorCode = "not_supported"
	CodeInvalidState      ErrorCode = "invalid_state"
	CodeNoLocalCredential ErrorCode = "no_local_credential" // #nosec G101 -- WebAuthn error code constant, not a secret
	CodeNotAllowed        ErrorCode = "not_allowed"
	CodeStoreError        ErrorCode = "store_error"
)

// Error is a structured WebAuthn authenticator error carrying its machine code and
// standard WebAuthn DOMException name for IPC transport.
type Error struct {
	Code    ErrorCode `json:"code"`
	DOMName string    `json:"domName"`
	Msg     string    `json:"error"`
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Msg
}

// IPCErrorCode returns the wire error code for IPC responses.
func (e *Error) IPCErrorCode() string {
	if e == nil {
		return string(CodeNotAllowed)
	}
	return string(e.Code)
}

// IPCDOMName returns the WebAuthn DOMException name for IPC responses.
func (e *Error) IPCDOMName() string {
	if e == nil {
		return "NotAllowedError"
	}
	return e.DOMName
}

// ErrSecurity constructs a SecurityError authenticator error.
func ErrSecurity(msg string) *Error {
	return &Error{Code: CodeSecurity, DOMName: "SecurityError", Msg: msg}
}

// ErrInvalidInput constructs a TypeError authenticator error.
func ErrInvalidInput(msg string) *Error {
	return &Error{Code: CodeInvalidInput, DOMName: "TypeError", Msg: msg}
}

// ErrNotSupported constructs a NotSupportedError authenticator error.
func ErrNotSupported(msg string) *Error {
	return &Error{Code: CodeNotSupported, DOMName: "NotSupportedError", Msg: msg}
}

// ErrInvalidState constructs an InvalidStateError authenticator error.
func ErrInvalidState(msg string) *Error {
	return &Error{Code: CodeInvalidState, DOMName: "InvalidStateError", Msg: msg}
}

// ErrNoLocalCredential constructs a NoLocalCredential error (returned without prompting).
func ErrNoLocalCredential() *Error {
	return &Error{Code: CodeNoLocalCredential, DOMName: "NotAllowedError", Msg: "No local desktop passkey enrolled."}
}

// ErrNotAllowed constructs a NotAllowedError authenticator error.
func ErrNotAllowed(msg string) *Error {
	return &Error{Code: CodeNotAllowed, DOMName: "NotAllowedError", Msg: msg}
}

// ErrStore constructs a store/I/O UnknownError authenticator error.
func ErrStore(msg string) *Error {
	return &Error{Code: CodeStoreError, DOMName: "UnknownError", Msg: msg}
}

// IsNoLocalCredential reports whether err is a NoLocalCredential error.
func IsNoLocalCredential(err error) bool {
	var pe *Error
	return errors.As(err, &pe) && pe.Code == CodeNoLocalCredential
}

// PinPromptKind identifies which unlock modal variant to present for Tier B vaults.
type PinPromptKind string

const (
	// PinPromptCreateFirstPin prompts the user to choose and confirm a new vault PIN.
	PinPromptCreateFirstPin PinPromptKind = "create-first-pin"
	// PinPromptUnlockForCreate prompts the user to enter their existing PIN to add a passkey.
	PinPromptUnlockForCreate PinPromptKind = "unlock-for-create"
	// PinPromptUnlockForGet prompts the user to enter their PIN to sign an assertion.
	PinPromptUnlockForGet PinPromptKind = "unlock-for-get"
)

// PinPromptRequest is the non-secret context displayed in the isolated passkey-prompt window.
type PinPromptRequest struct {
	Kind            PinPromptKind `json:"kind"`
	Origin          string        `json:"origin"`
	RPID            string        `json:"rpId"`
	LinuxHelperHint bool          `json:"linuxHelperHint"`
}

// PinProvider requests the user's unlock PIN/passphrase for Tier B encrypted vaults.
// Implementations must fail closed on cancel or timeout and return a zeroable *SecretPIN.
type PinProvider interface {
	RequestPIN(req PinPromptRequest) (*SecretPIN, error)
}

// RpEntity matches WebAuthn PublicKeyCredentialRpEntity.
type RpEntity struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// UserEntity matches WebAuthn PublicKeyCredentialUserEntity.
type UserEntity struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
}

// PubKeyCredParam matches WebAuthn PublicKeyCredentialParameters.
type PubKeyCredParam struct {
	Type string `json:"type"`
	Alg  int64  `json:"alg"`
}

// CredentialDescriptor matches WebAuthn PublicKeyCredentialDescriptor.
type CredentialDescriptor struct {
	ID   string `json:"id"`
	Type string `json:"type,omitempty"`
}

// CreateOptions matches WebAuthn PublicKeyCredentialCreationOptions.
type CreateOptions struct {
	Challenge          string                 `json:"challenge"`
	RP                 RpEntity               `json:"rp"`
	User               *UserEntity            `json:"user,omitempty"`
	PubKeyCredParams   []PubKeyCredParam      `json:"pubKeyCredParams"`
	ExcludeCredentials []CredentialDescriptor `json:"excludeCredentials,omitempty"`
	Timeout            *uint64                `json:"timeout,omitempty"`
}

// GetOptions matches WebAuthn PublicKeyCredentialRequestOptions.
type GetOptions struct {
	Challenge        string                 `json:"challenge"`
	RPID             string                 `json:"rpId,omitempty"`
	AllowCredentials []CredentialDescriptor `json:"allowCredentials,omitempty"`
	UserVerification string                 `json:"userVerification,omitempty"`
	Timeout          *uint64                `json:"timeout,omitempty"`
}

// Status matches desktop/src/passkey.rs PasskeyStatus JSON wire format.
type Status struct {
	Available             bool         `json:"available"`
	HasCredential         bool         `json:"hasCredential"`
	Backend               BackendKind  `json:"backend"`
	CredentialBackend     *BackendKind `json:"credentialBackend,omitempty"`
	CanInstallLinuxHelper bool         `json:"canInstallLinuxHelper"`
}

// AttestationResponse matches WebAuthn AuthenticatorAttestationResponse.
type AttestationResponse struct {
	AttestationObject string   `json:"attestationObject"`
	ClientDataJSON    string   `json:"clientDataJSON"`
	Transports        []string `json:"transports"`
}

// CreateResponse matches WebAuthn RegisterPublicKeyCredential.
type CreateResponse struct {
	ID       string              `json:"id"`
	RawID    string              `json:"rawId"`
	Type     string              `json:"type"`
	Response AttestationResponse `json:"response"`
}

// AssertionResponse matches WebAuthn AuthenticatorAssertionResponse.
type AssertionResponse struct {
	AuthenticatorData string  `json:"authenticatorData"`
	ClientDataJSON    string  `json:"clientDataJSON"`
	Signature         string  `json:"signature"`
	UserHandle        *string `json:"userHandle"`
}

// GetResponse matches WebAuthn PublicKeyCredential assertion response.
type GetResponse struct {
	ID       string            `json:"id"`
	RawID    string            `json:"rawId"`
	Type     string            `json:"type"`
	Response AssertionResponse `json:"response"`
}

func validatePIN(pin *SecretPIN) error {
	if pin == nil || pin.RuneCount() < MinPINLen {
		return ErrInvalidInput(fmt.Sprintf("Passkey PIN/passphrase must be at least %d characters.", MinPINLen))
	}
	return nil
}

func storageBackendKind(storage string) BackendKind {
	switch storage {
	case "secure-enclave":
		return BackendSecureEnclave
	case "macos-touch-id":
		return BackendMacosTouchID
	case "linux-helper":
		return BackendLinuxPolkitHelper
	default:
		return BackendEncryptedVault
	}
}
