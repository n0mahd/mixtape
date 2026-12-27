package nativeui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

var (
	// ErrNoLocalCredential indicates no matching local desktop passkey is enrolled for this hub.
	ErrNoLocalCredential = errors.New("no local desktop passkey enrolled")
	// ErrPasskeyCancelled indicates the user cancelled or dismissed the passkey prompt.
	ErrPasskeyCancelled = errors.New("passkey verification cancelled")
	// ErrPasskeyIPCUnavailable indicates the desktop daemon passkey IPC or backend is unavailable.
	ErrPasskeyIPCUnavailable = errors.New("desktop passkey IPC unavailable")
)

type structuredIPCError interface {
	error
	IPCErrorCode() string
	IPCDOMName() string
}

// PasskeyStatus mirrors desktop/internal/passkey.Status returned by daemon `passkey_status`.
type PasskeyStatus struct {
	Available             bool    `json:"available"`
	HasCredential         bool    `json:"hasCredential"`
	Backend               string  `json:"backend"`
	CredentialBackend     *string `json:"credentialBackend,omitempty"`
	CanInstallLinuxHelper bool    `json:"canInstallLinuxHelper"`
}

// EffectiveBackend returns the backend of the matched credential when present, or the
// active backend otherwise.
func (s PasskeyStatus) EffectiveBackend() string {
	if s.CredentialBackend != nil && strings.TrimSpace(*s.CredentialBackend) != "" {
		return strings.TrimSpace(*s.CredentialBackend)
	}
	return strings.TrimSpace(s.Backend)
}

// PasskeyRPEntity mirrors WebAuthn PublicKeyCredentialRpEntity / passkey.RpEntity.
type PasskeyRPEntity struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// PasskeyUserEntity mirrors WebAuthn PublicKeyCredentialUserEntity / passkey.UserEntity.
type PasskeyUserEntity struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
}

// PasskeyPubKeyCredParam mirrors WebAuthn PublicKeyCredentialParameters / passkey.PubKeyCredParam.
type PasskeyPubKeyCredParam struct {
	Type string `json:"type"`
	Alg  int64  `json:"alg"`
}

// PasskeyCredentialDescriptor mirrors WebAuthn PublicKeyCredentialDescriptor / passkey.CredentialDescriptor.
type PasskeyCredentialDescriptor struct {
	ID   string `json:"id"`
	Type string `json:"type,omitempty"`
}

// PasskeyCreateOptions mirrors desktop/internal/passkey.CreateOptions sent to daemon `passkey_create`.
type PasskeyCreateOptions struct {
	Challenge          string                        `json:"challenge"`
	RP                 PasskeyRPEntity               `json:"rp"`
	User               *PasskeyUserEntity            `json:"user,omitempty"`
	PubKeyCredParams   []PasskeyPubKeyCredParam      `json:"pubKeyCredParams"`
	ExcludeCredentials []PasskeyCredentialDescriptor `json:"excludeCredentials,omitempty"`
	Timeout            *uint64                       `json:"timeout,omitempty"`
}

// PasskeyGetOptions mirrors desktop/internal/passkey.GetOptions sent to daemon `passkey_get`.
type PasskeyGetOptions struct {
	Challenge        string                        `json:"challenge"`
	RPID             string                        `json:"rpId,omitempty"`
	AllowCredentials []PasskeyCredentialDescriptor `json:"allowCredentials,omitempty"`
	UserVerification string                        `json:"userVerification,omitempty"`
	Timeout          *uint64                       `json:"timeout,omitempty"`
}

// PasskeyAttestationResponse mirrors desktop/internal/passkey.AttestationResponse.
type PasskeyAttestationResponse struct {
	AttestationObject string   `json:"attestationObject"`
	ClientDataJSON    string   `json:"clientDataJSON"`
	Transports        []string `json:"transports,omitempty"`
}

// PasskeyCreateResponse mirrors desktop/internal/passkey.CreateResponse returned by daemon `passkey_create`.
type PasskeyCreateResponse struct {
	ID       string                     `json:"id"`
	RawID    string                     `json:"rawId"`
	Type     string                     `json:"type"`
	Response PasskeyAttestationResponse `json:"response"`
}

// PasskeyAssertionResponse mirrors desktop/internal/passkey.AssertionResponse.
type PasskeyAssertionResponse struct {
	AuthenticatorData string  `json:"authenticatorData"`
	ClientDataJSON    string  `json:"clientDataJSON"`
	Signature         string  `json:"signature"`
	UserHandle        *string `json:"userHandle,omitempty"`
}

// PasskeyGetResponse mirrors desktop/internal/passkey.GetResponse returned by daemon `passkey_get`.
type PasskeyGetResponse struct {
	ID       string                   `json:"id"`
	RawID    string                   `json:"rawId"`
	Type     string                   `json:"type"`
	Response PasskeyAssertionResponse `json:"response"`
}

// WebAuthnRegisterCredential matches internal/signer.RegisterPublicKeyCredential on the Hub wire.
type WebAuthnRegisterCredential struct {
	ID       string                         `json:"id"`
	RawID    string                         `json:"rawId,omitempty"`
	Type     string                         `json:"type,omitempty"`
	Response WebAuthnAuthenticatorAttestOut `json:"response"`
}

// WebAuthnAuthenticatorAttestOut matches internal/signer.AuthenticatorAttestationResp.
type WebAuthnAuthenticatorAttestOut struct {
	AttestationObject string `json:"attestationObject"`
	ClientDataJSON    string `json:"clientDataJSON"`
}

// WebAuthnPublicKeyCredential matches internal/signer.PublicKeyCredential on the Hub wire.
type WebAuthnPublicKeyCredential struct {
	ID       string                         `json:"id"`
	RawID    string                         `json:"rawId,omitempty"`
	Type     string                         `json:"type,omitempty"`
	Response WebAuthnAuthenticatorAssertOut `json:"response"`
}

// WebAuthnAuthenticatorAssertOut matches internal/signer.AuthenticatorAssertionResp.
type WebAuthnAuthenticatorAssertOut struct {
	AuthenticatorData string `json:"authenticatorData"`
	ClientDataJSON    string `json:"clientDataJSON"`
	Signature         string `json:"signature"`
}

// ToRegisterCredential converts a daemon passkey_create response into the camelCase
// payload expected by Hub POST /auth/enrol/finish.
func (r PasskeyCreateResponse) ToRegisterCredential() WebAuthnRegisterCredential {
	id := r.ID
	rawID := r.RawID
	if id == "" {
		id = rawID
	}
	if rawID == "" {
		rawID = id
	}
	typ := r.Type
	if typ == "" {
		typ = "public-key"
	}
	return WebAuthnRegisterCredential{
		ID:    id,
		RawID: rawID,
		Type:  typ,
		Response: WebAuthnAuthenticatorAttestOut{
			AttestationObject: r.Response.AttestationObject,
			ClientDataJSON:    r.Response.ClientDataJSON,
		},
	}
}

// ToPublicKeyCredential converts a daemon passkey_get response into the camelCase
// signer.PublicKeyCredential payload expected by /auth/confirm/finish and /auth/signin/finish.
func (r PasskeyGetResponse) ToPublicKeyCredential() WebAuthnPublicKeyCredential {
	id := r.ID
	rawID := r.RawID
	if id == "" {
		id = rawID
	}
	if rawID == "" {
		rawID = id
	}
	typ := r.Type
	if typ == "" {
		typ = "public-key"
	}
	return WebAuthnPublicKeyCredential{
		ID:    id,
		RawID: rawID,
		Type:  typ,
		Response: WebAuthnAuthenticatorAssertOut{
			AuthenticatorData: r.Response.AuthenticatorData,
			ClientDataJSON:    r.Response.ClientDataJSON,
			Signature:         r.Response.Signature,
		},
	}
}

// ToCryptoAssertion converts a daemon passkey_get response into the snake_case
// internal/crypto.Assertion payload expected by /delegation/finish and /send/finish.
func (r PasskeyGetResponse) ToCryptoAssertion() mcrypto.Assertion {
	credID := r.RawID
	if credID == "" {
		credID = r.ID
	}
	return mcrypto.Assertion{
		CredentialID:      credID,
		AuthenticatorData: r.Response.AuthenticatorData,
		ClientDataJSON:    r.Response.ClientDataJSON,
		Signature:         r.Response.Signature,
	}
}

// AllowCredentialIDs extracts non-empty credential IDs from WebAuthn descriptors.
func AllowCredentialIDs(creds []PasskeyCredentialDescriptor) []string {
	if len(creds) == 0 {
		return nil
	}
	out := make([]string, 0, len(creds))
	for _, c := range creds {
		if id := strings.TrimSpace(c.ID); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// backendActionLabel maps a daemon passkey backend identifier to a plain user-facing label.
func backendActionLabel(backend string) string {
	switch strings.TrimSpace(strings.ToLower(backend)) {
	case "secure-enclave", "macos-touch-id":
		return "Touch ID"
	case "linux-polkit-helper":
		return "Fingerprint"
	case "encrypted-vault":
		return "Passkey PIN"
	default:
		return "Passkey"
	}
}

// PasskeyClient wraps the Desktop daemon's passkey_status, passkey_create, and passkey_get IPCs.
type PasskeyClient struct {
	ipc       DaemonIPC
	hubOrigin string
}

// NewPasskeyClient constructs a PasskeyClient bound to the canonical paired hubOrigin.
func NewPasskeyClient(ipcCaller DaemonIPC, hubOrigin string) *PasskeyClient {
	canon, _ := policy.ParseOriginString(hubOrigin)
	return &PasskeyClient{
		ipc:       ipcCaller,
		hubOrigin: canon,
	}
}

// passkeyPageURL computes a policy.VerifyIPCOrigin-compliant page URL on hubOrigin,
// defaulting to <hubOrigin>/settings for empty, invalid, or untrusted artifact routes.
func (c *PasskeyClient) passkeyPageURL(route string) (string, error) {
	if c == nil || c.hubOrigin == "" {
		return "", ErrPasskeyIPCUnavailable
	}
	norm, ok := coreui.NormalizeRoute(route)
	if !ok {
		norm = "/settings"
	}
	if idx := strings.IndexAny(norm, "?#"); idx >= 0 {
		norm = norm[:idx]
	}
	if norm == "" || norm[0] != '/' || policy.IsUntrustedArtifactPath(norm) {
		norm = "/settings"
	}
	candidate := c.hubOrigin + norm
	if _, err := policy.VerifyIPCOrigin(candidate, c.hubOrigin); err != nil {
		candidate = c.hubOrigin + "/settings"
		if _, err2 := policy.VerifyIPCOrigin(candidate, c.hubOrigin); err2 != nil {
			return "", err2
		}
	}
	return candidate, nil
}

// Status queries daemon `passkey_status` without prompting the user.
func (c *PasskeyClient) Status(route string, allowIDs []string) (PasskeyStatus, error) {
	if c == nil || c.ipc == nil {
		return PasskeyStatus{}, ErrPasskeyIPCUnavailable
	}
	pageURL, err := c.passkeyPageURL(route)
	if err != nil {
		return PasskeyStatus{}, err
	}
	var params json.RawMessage
	if len(allowIDs) > 0 {
		b, mErr := json.Marshal(struct {
			AllowIDs []string `json:"allowIds"`
		}{AllowIDs: allowIDs})
		if mErr != nil {
			return PasskeyStatus{}, mErr
		}
		params = b
	}
	raw, err := c.ipc.Call("passkey_status", pageURL, params)
	if err != nil {
		return PasskeyStatus{}, classifyPasskeyIPCError(err)
	}
	var st PasskeyStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return PasskeyStatus{}, fmt.Errorf("parse passkey_status response: %w", err)
	}
	return st, nil
}

// Create enrolls a new device-bound ES256 passkey via daemon `passkey_create`.
func (c *PasskeyClient) Create(route string, opts PasskeyCreateOptions) (PasskeyCreateResponse, error) {
	if c == nil || c.ipc == nil {
		return PasskeyCreateResponse{}, ErrPasskeyIPCUnavailable
	}
	pageURL, err := c.passkeyPageURL(route)
	if err != nil {
		return PasskeyCreateResponse{}, err
	}
	params, err := json.Marshal(struct {
		Options PasskeyCreateOptions `json:"options"`
	}{Options: opts})
	if err != nil {
		return PasskeyCreateResponse{}, err
	}
	raw, err := c.ipc.Call("passkey_create", pageURL, params)
	if err != nil {
		return PasskeyCreateResponse{}, classifyPasskeyIPCError(err)
	}
	var resp PasskeyCreateResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return PasskeyCreateResponse{}, fmt.Errorf("parse passkey_create response: %w", err)
	}
	return resp, nil
}

// Get signs a WebAuthn assertion via daemon `passkey_get`.
func (c *PasskeyClient) Get(route string, opts PasskeyGetOptions) (PasskeyGetResponse, error) {
	if c == nil || c.ipc == nil {
		return PasskeyGetResponse{}, ErrPasskeyIPCUnavailable
	}
	pageURL, err := c.passkeyPageURL(route)
	if err != nil {
		return PasskeyGetResponse{}, err
	}
	params, err := json.Marshal(struct {
		Options PasskeyGetOptions `json:"options"`
	}{Options: opts})
	if err != nil {
		return PasskeyGetResponse{}, err
	}
	raw, err := c.ipc.Call("passkey_get", pageURL, params)
	if err != nil {
		return PasskeyGetResponse{}, classifyPasskeyIPCError(err)
	}
	var resp PasskeyGetResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return PasskeyGetResponse{}, fmt.Errorf("parse passkey_get response: %w", err)
	}
	return resp, nil
}

func classifyPasskeyIPCError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrNoLocalCredential) || errors.Is(err, ErrPasskeyCancelled) || errors.Is(err, ErrPasskeyIPCUnavailable) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return ErrPasskeyCancelled
	}
	var se structuredIPCError
	if errors.As(err, &se) {
		code := strings.ToLower(strings.TrimSpace(se.IPCErrorCode()))
		msg := strings.TrimSpace(se.Error())
		low := strings.ToLower(msg)
		switch code {
		case "no_local_credential":
			return ErrNoLocalCredential
		case "cancelled", "canceled":
			if msg != "" {
				return fmt.Errorf("%w: %s", ErrPasskeyCancelled, msg)
			}
			return ErrPasskeyCancelled
		case "not_supported":
			if msg != "" {
				return fmt.Errorf("%w: %s", ErrPasskeyIPCUnavailable, msg)
			}
			return ErrPasskeyIPCUnavailable
		case "not_allowed":
			if strings.Contains(low, "cancel") ||
				strings.Contains(low, "closed") ||
				strings.Contains(low, "timed out") ||
				strings.Contains(low, "timeout") ||
				strings.Contains(low, "denied") ||
				strings.Contains(low, "dismiss") {
				if msg != "" {
					return fmt.Errorf("%w: %s", ErrPasskeyCancelled, msg)
				}
				return ErrPasskeyCancelled
			}
			if strings.Contains(low, "no passkey pin provider") ||
				strings.Contains(low, "prompt ui is unavailable") ||
				strings.Contains(low, "not available") ||
				strings.Contains(low, "not safely installed") ||
				strings.Contains(low, "only usable on") {
				return fmt.Errorf("%w: %s", ErrPasskeyIPCUnavailable, msg)
			}
			return err
		default:
			return err
		}
	}
	return fmt.Errorf("%w: %w", ErrPasskeyIPCUnavailable, err)
}
