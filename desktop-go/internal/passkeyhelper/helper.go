//go:build unix

// Package passkeyhelper implements the pure-Go (CGO_ENABLED=0) root-isolated Linux Polkit
// WebAuthn ES256/P-256 passkey helper protocol, matching desktop/src/linux_helper.rs and
// desktop/src/bin/mixtape_passkey_helper.rs wire-for-wire.
package passkeyhelper

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
	mxcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// DefaultVaultRoot is the root-only base directory for per-UID isolated vaults.
	DefaultVaultRoot = "/var/lib/mixtape-passkey"
	// MaxRequestBytes is the maximum stdin JSON request size (64 KiB).
	MaxRequestBytes = 64 * 1024

	maxVaultFileBytes = 4 * 1024 * 1024
	maxChallengeBytes = 4096
	credentialIDLen   = 32
	coseAlgES256      = -7
	flagsCreate       = 0x45 // UP (0x01) | UV (0x04) | AT (0x40)
	flagsGet          = 0x05 // UP (0x01) | UV (0x04)
	vaultVersion      = 1
)

// HelperError is a structured WebAuthn error mapped to HelperResponse error fields.
type HelperError struct {
	Msg     string
	Code    string
	DOMName string
}

func (e *HelperError) Error() string { return e.Msg }

func errSecurity(msg string) *HelperError {
	return &HelperError{Msg: msg, Code: "security_error", DOMName: "SecurityError"}
}

func errInvalidInput(msg string) *HelperError {
	return &HelperError{Msg: msg, Code: "invalid_input", DOMName: "TypeError"}
}

func errNotSupported(msg string) *HelperError {
	return &HelperError{Msg: msg, Code: "not_supported", DOMName: "NotSupportedError"}
}

func errInvalidState(msg string) *HelperError {
	return &HelperError{Msg: msg, Code: "invalid_state", DOMName: "InvalidStateError"}
}

func errNoLocalCredential() *HelperError {
	return &HelperError{Msg: "No local desktop passkey enrolled.", Code: "no_local_credential", DOMName: "NotAllowedError"}
}

func errStore(msg string) *HelperError {
	return &HelperError{Msg: msg, Code: "store_error", DOMName: "UnknownError"}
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

// CreateOptions matches desktop/src/passkey.rs CreateOptions.
type CreateOptions struct {
	Challenge          string                 `json:"challenge"`
	RP                 RpEntity               `json:"rp"`
	User               *UserEntity            `json:"user,omitempty"`
	PubKeyCredParams   []PubKeyCredParam      `json:"pubKeyCredParams"`
	ExcludeCredentials []CredentialDescriptor `json:"excludeCredentials,omitempty"`
	Timeout            *uint64                `json:"timeout,omitempty"`
}

// GetOptions matches desktop/src/passkey.rs GetOptions.
type GetOptions struct {
	Challenge        string                 `json:"challenge"`
	RPID             string                 `json:"rpId,omitempty"`
	AllowCredentials []CredentialDescriptor `json:"allowCredentials,omitempty"`
	UserVerification string                 `json:"userVerification,omitempty"`
	Timeout          *uint64                `json:"timeout,omitempty"`
}

// HelperRequest matches desktop/src/linux_helper.rs HelperRequest JSON wire format.
type HelperRequest struct {
	Op      string          `json:"op"`
	Origin  string          `json:"origin"`
	Options json.RawMessage `json:"options"`
}

// AttestationResponse matches desktop/src/passkey.rs AttestationResponse.
type AttestationResponse struct {
	AttestationObject string   `json:"attestationObject"`
	ClientDataJSON    string   `json:"clientDataJSON"`
	Transports        []string `json:"transports"`
}

// CreateResponse matches desktop/src/passkey.rs CreateResponse.
type CreateResponse struct {
	ID       string              `json:"id"`
	RawID    string              `json:"rawId"`
	Type     string              `json:"type"`
	Response AttestationResponse `json:"response"`
}

// AssertionResponse matches desktop/src/passkey.rs AssertionResponse.
type AssertionResponse struct {
	AuthenticatorData string  `json:"authenticatorData"`
	ClientDataJSON    string  `json:"clientDataJSON"`
	Signature         string  `json:"signature"`
	UserHandle        *string `json:"userHandle"`
}

// GetResponse matches desktop/src/passkey.rs GetResponse.
type GetResponse struct {
	ID       string            `json:"id"`
	RawID    string            `json:"rawId"`
	Type     string            `json:"type"`
	Response AssertionResponse `json:"response"`
}

// HelperResponse matches desktop/src/linux_helper.rs HelperResponse JSON wire format.
type HelperResponse struct {
	Status     string          `json:"status"`
	Credential json.RawMessage `json:"credential,omitempty"`
	Error      string          `json:"error,omitempty"`
	Code       string          `json:"code,omitempty"`
	DOMName    string          `json:"domName,omitempty"`
}

type helperCredential struct {
	RPID         string `json:"rp_id"`
	CredentialID string `json:"credential_id"`
	PKCS8DER     string `json:"pkcs8_der"`
	SignCount    uint32 `json:"sign_count"`
	CreatedAt    uint64 `json:"created_at"`
}

type helperVaultFile struct {
	Version     uint32             `json:"version"`
	Credentials []helperCredential `json:"credentials"`
}

// ParsePkexecUID strictly parses PKEXEC_UID as a positive non-zero decimal uint32.
func ParsePkexecUID(raw string) (uint32, error) {
	if raw == "" {
		return 0, errors.New("PKEXEC_UID must be a decimal numeric UID")
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, errors.New("PKEXEC_UID must be a decimal numeric UID")
		}
	}
	v, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0, errors.New("PKEXEC_UID is out of range")
	}
	if v == 0 {
		return 0, errors.New("refusing to run passkey helper for UID 0")
	}
	return uint32(v), nil
}

// HelperVaultPath computes <vaultRoot>/<uid>/passkeys.json after validating uid > 0.
func HelperVaultPath(vaultRoot string, uid uint32) (string, error) {
	if uid == 0 {
		return "", errors.New("refusing to resolve vault path for UID 0")
	}
	return filepath.Join(vaultRoot, strconv.FormatUint(uint64(uid), 10), "passkeys.json"), nil
}

func verifyDirMeta(info os.FileInfo, path, label string, expectedOwner [2]uint32, exact0700 bool) *HelperError {
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errStore(fmt.Sprintf("refusing non-directory or symlink %s: %s", label, path))
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errStore(fmt.Sprintf("unable to stat %s: %s", label, path))
	}
	if st.Uid != expectedOwner[0] || st.Gid != expectedOwner[1] {
		return errStore(fmt.Sprintf("refusing %s with unexpected owner %d:%d (expected %d:%d)", label, st.Uid, st.Gid, expectedOwner[0], expectedOwner[1]))
	}
	perm := info.Mode().Perm()
	if exact0700 && perm != 0o700 {
		return errStore(fmt.Sprintf("refusing %s with mode %04o (expected 0700)", label, perm))
	}
	if !exact0700 && perm&0o077 != 0 {
		return errStore(fmt.Sprintf("refusing %s with overly permissive mode %04o", label, perm))
	}
	return nil
}

// ValidateAndPrepareVault verifies the pre-existing vaultRoot (0700, expectedOwner, non-symlink)
// and non-recursively prepares <vaultRoot>/<uid> (0700, expectedOwner, non-symlink).
func ValidateAndPrepareVault(vaultRoot string, uid uint32, expectedOwner [2]uint32) (string, *HelperError) {
	if uid == 0 {
		return "", errStore("refusing to prepare helper vault for UID 0")
	}
	rootInfo, err := os.Lstat(vaultRoot)
	if err != nil {
		return "", errStore(fmt.Sprintf("helper vault root %s is missing or unreadable: %v", vaultRoot, err))
	}
	if herr := verifyDirMeta(rootInfo, vaultRoot, "helper vault root", expectedOwner, true); herr != nil {
		return "", herr
	}

	userDir := filepath.Join(vaultRoot, strconv.FormatUint(uint64(uid), 10))
	info, err := os.Lstat(userDir)
	switch {
	case err == nil:
		if herr := verifyDirMeta(info, userDir, "helper user dir", expectedOwner, false); herr != nil {
			return "", herr
		}
	case errors.Is(err, os.ErrNotExist):
		if mkErr := os.Mkdir(userDir, 0o700); mkErr != nil {
			return "", errStore(fmt.Sprintf("couldn't create helper user dir: %v", mkErr))
		}
		createdInfo, stErr := os.Lstat(userDir)
		if stErr != nil {
			return "", errStore(fmt.Sprintf("couldn't verify created helper user dir: %v", stErr))
		}
		if herr := verifyDirMeta(createdInfo, userDir, "helper user dir", expectedOwner, false); herr != nil {
			return "", herr
		}
		if chErr := os.Chmod(userDir, 0o700); chErr != nil { // #nosec G302 -- directory requires 0700 traverse bit
			return "", errStore(fmt.Sprintf("couldn't chmod helper user dir: %v", chErr))
		}
	default:
		return "", errStore(fmt.Sprintf("couldn't inspect helper user dir: %v", err))
	}

	return filepath.Join(userDir, "passkeys.json"), nil
}

func readPrivateVaultFile(path string, expectedOwner [2]uint32) (*helperVaultFile, *HelperError) {
	userDir := filepath.Dir(path)
	root, err := safefs.OpenRootNoSymlinkAncestors(userDir)
	if err != nil {
		return nil, errStore(fmt.Sprintf("open helper vault dir: %v", err))
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	f, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &helperVaultFile{Version: vaultVersion, Credentials: []helperCredential{}}, nil
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, errStore(fmt.Sprintf("refusing symlink for passkey store file: %s", path))
		}
		return nil, errStore(fmt.Sprintf("couldn't open passkey store: %v", err))
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return nil, errStore(fmt.Sprintf("couldn't stat passkey store: %v", err))
	}
	if !info.Mode().IsRegular() {
		return nil, errStore("passkey store path is not a regular file")
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, errStore(fmt.Sprintf("refusing passkey store with overly permissive mode %04o (expected 0600)", perm))
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != expectedOwner[0] || st.Gid != expectedOwner[1] {
		return nil, errStore(fmt.Sprintf("refusing passkey store with unexpected owner (expected %d:%d)", expectedOwner[0], expectedOwner[1]))
	}

	buf, err := io.ReadAll(io.LimitReader(f, maxVaultFileBytes+1))
	if err != nil {
		return nil, errStore(fmt.Sprintf("couldn't read passkey store: %v", err))
	}
	defer clear(buf)
	if len(buf) > maxVaultFileBytes {
		return nil, errStore("passkey store exceeds 4 MiB safety limit")
	}

	var vault helperVaultFile
	if err := json.Unmarshal(buf, &vault); err != nil {
		return nil, errStore(fmt.Sprintf("corrupt helper vault: %v", err))
	}
	if vault.Version == 0 {
		vault.Version = vaultVersion
	}
	return &vault, nil
}

func savePrivateVaultFile(path string, vault *helperVaultFile) *HelperError {
	data, err := json.MarshalIndent(vault, "", "  ")
	if err != nil {
		return errStore(fmt.Sprintf("couldn't serialize helper vault: %v", err))
	}
	defer clear(data)

	userDir := filepath.Dir(path)
	root, err := safefs.OpenRootNoSymlinkAncestors(userDir)
	if err != nil {
		return errStore(fmt.Sprintf("open helper vault dir: %v", err))
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	if err := root.WriteAtomic(filepath.Base(path), data, 0o600); err != nil {
		return errStore(fmt.Sprintf("atomic write helper vault: %v", err))
	}
	return nil
}

// ProcessRequestOwned validates vaultRoot/uid ownership & modes, reads the vault via
// O_NOFOLLOW, executes req (re-validating origin & RP-ID inside the helper boundary), and
// writes only non-secret WebAuthn JSON.
func ProcessRequestOwned(vaultRoot string, uid uint32, expectedOwner [2]uint32, req HelperRequest) HelperResponse {
	resp, herr := processRequestInner(vaultRoot, uid, expectedOwner, req)
	if herr != nil {
		return HelperResponse{
			Status:  "error",
			Error:   herr.Msg,
			Code:    herr.Code,
			DOMName: herr.DOMName,
		}
	}
	return resp
}

func processRequestInner(vaultRoot string, uid uint32, expectedOwner [2]uint32, req HelperRequest) (HelperResponse, *HelperError) {
	vaultPath, herr := ValidateAndPrepareVault(vaultRoot, uid, expectedOwner)
	if herr != nil {
		return HelperResponse{}, herr
	}
	vault, herr := readPrivateVaultFile(vaultPath, expectedOwner)
	if herr != nil {
		return HelperResponse{}, herr
	}

	switch req.Op {
	case "create":
		var opts CreateOptions
		if err := json.Unmarshal(req.Options, &opts); err != nil {
			return HelperResponse{}, errInvalidInput("malformed create options JSON")
		}
		return handleCreate(vaultPath, vault, req.Origin, opts)
	case "get":
		var opts GetOptions
		if err := json.Unmarshal(req.Options, &opts); err != nil {
			return HelperResponse{}, errInvalidInput("malformed get options JSON")
		}
		return handleGet(vaultPath, vault, req.Origin, opts)
	default:
		return HelperResponse{}, errInvalidInput(fmt.Sprintf("unsupported helper op %q", req.Op))
	}
}

func validateOriginAndRP(rawOrigin, requestedRPID string) (string, string, *HelperError) {
	trimmed := strings.TrimSpace(rawOrigin)
	if trimmed == "" {
		return "", "", errSecurity("Missing origin.")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", "", errSecurity("Invalid origin URL.")
	}
	canonical, ok := policy.CanonicalOrigin(parsed)
	if !ok || canonical != trimmed || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return "", "", errSecurity("Origin must be an exact canonical origin without path, query, or userinfo.")
	}
	domain := strings.ToLower(parsed.Hostname())
	if domain == "" || strings.HasPrefix(domain, "[") || net.ParseIP(domain) != nil {
		return "", "", errSecurity("Passkeys require a domain name, not an IP address.")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
	case "http":
		if domain != "localhost" {
			return "", "", errSecurity("Passkeys require an HTTPS origin (or http://localhost).")
		}
	default:
		return "", "", errSecurity("Passkeys require an HTTPS origin (or http://localhost).")
	}

	rpID := domain
	if requestedRPID != "" {
		cand := strings.TrimSpace(requestedRPID)
		if cand == "" || cand != domain {
			return "", "", errSecurity(fmt.Sprintf("RP ID %q does not match origin host %q.", cand, domain))
		}
		rpID = cand
	}
	return canonical, rpID, nil
}

func validateChallenge(raw string) (string, *HelperError) {
	b, err := mxcrypto.DecodeBase64URL(strings.TrimSpace(raw))
	if err != nil {
		return "", errInvalidInput("invalid base64url in challenge")
	}
	if len(b) == 0 || len(b) > maxChallengeBytes {
		return "", errInvalidInput("Challenge must be non-empty and at most 4096 bytes.")
	}
	return mxcrypto.EncodeBase64URL(b), nil
}

func handleCreate(vaultPath string, vault *helperVaultFile, rawOrigin string, opts CreateOptions) (HelperResponse, *HelperError) {
	origin, rpID, herr := validateOriginAndRP(rawOrigin, opts.RP.ID)
	if herr != nil {
		return HelperResponse{}, herr
	}
	challengeB64, herr := validateChallenge(opts.Challenge)
	if herr != nil {
		return HelperResponse{}, herr
	}

	supportsES256 := false
	for _, p := range opts.PubKeyCredParams {
		if p.Type == "public-key" && p.Alg == coseAlgES256 {
			supportsES256 = true
			break
		}
	}
	if !supportsES256 {
		return HelperResponse{}, errNotSupported("Only ES256 (alg -7) passkeys are supported.")
	}

	excluded := make([][]byte, 0, len(opts.ExcludeCredentials))
	for _, c := range opts.ExcludeCredentials {
		id, err := mxcrypto.DecodeBase64URL(strings.TrimSpace(c.ID))
		if err != nil {
			return HelperResponse{}, errInvalidInput("invalid base64url in excludeCredentials.id")
		}
		excluded = append(excluded, id)
	}
	for _, existing := range vault.Credentials {
		if existing.RPID != rpID {
			continue
		}
		storedID, err := mxcrypto.DecodeBase64URL(existing.CredentialID)
		if err != nil {
			continue
		}
		for _, ex := range excluded {
			if bytes.Equal(storedID, ex) {
				return HelperResponse{}, errInvalidState("A desktop passkey for this hub is already enrolled.")
			}
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return HelperResponse{}, errStore(fmt.Sprintf("failed to generate P-256 key: %v", err))
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return HelperResponse{}, errStore(fmt.Sprintf("failed to marshal PKCS#8 P-256 key: %v", err))
	}
	defer clear(pkcs8)

	credID := make([]byte, credentialIDLen)
	if _, randErr := io.ReadFull(rand.Reader, credID); randErr != nil {
		return HelperResponse{}, errStore(fmt.Sprintf("OS randomness failed: %v", randErr))
	}
	credIDB64 := mxcrypto.EncodeBase64URL(credID)

	ecdhPub, err := priv.PublicKey.ECDH()
	if err != nil {
		return HelperResponse{}, errStore(fmt.Sprintf("failed to serialize P-256 public key: %v", err))
	}
	coseKey, err := mxcrypto.EncodeES256COSEKey(ecdhPub.Bytes())
	if err != nil {
		return HelperResponse{}, errStore(fmt.Sprintf("failed to encode COSE key: %v", err))
	}

	createResp, herr := buildCreateResponse(origin, rpID, challengeB64, credID, coseKey)
	if herr != nil {
		return HelperResponse{}, herr
	}

	next := helperVaultFile{
		Version: vault.Version,
		Credentials: append(append([]helperCredential(nil), vault.Credentials...), helperCredential{
			RPID:         rpID,
			CredentialID: credIDB64,
			PKCS8DER:     mxcrypto.EncodeBase64URL(pkcs8),
			SignCount:    0,
			CreatedAt:    uint64(time.Now().Unix()), // #nosec G115
		}),
	}
	if herr := savePrivateVaultFile(vaultPath, &next); herr != nil {
		return HelperResponse{}, herr
	}

	rawCred, err := json.Marshal(createResp)
	if err != nil {
		return HelperResponse{}, errStore(fmt.Sprintf("failed to marshal CreateResponse: %v", err))
	}
	return HelperResponse{
		Status:     "created",
		Credential: rawCred,
	}, nil
}

func handleGet(vaultPath string, vault *helperVaultFile, rawOrigin string, opts GetOptions) (HelperResponse, *HelperError) {
	origin, rpID, herr := validateOriginAndRP(rawOrigin, opts.RPID)
	if herr != nil {
		return HelperResponse{}, herr
	}
	challengeB64, herr := validateChallenge(opts.Challenge)
	if herr != nil {
		return HelperResponse{}, herr
	}

	allowed := make([][]byte, 0, len(opts.AllowCredentials))
	for _, c := range opts.AllowCredentials {
		id, err := mxcrypto.DecodeBase64URL(strings.TrimSpace(c.ID))
		if err != nil {
			return HelperResponse{}, errInvalidInput("invalid base64url in allowCredentials.id")
		}
		allowed = append(allowed, id)
	}

	idx := -1
	if len(allowed) == 0 {
		for i := len(vault.Credentials) - 1; i >= 0; i-- {
			if vault.Credentials[i].RPID == rpID {
				idx = i
				break
			}
		}
	} else {
		for i, c := range vault.Credentials {
			if c.RPID != rpID {
				continue
			}
			storedID, err := mxcrypto.DecodeBase64URL(c.CredentialID)
			if err != nil {
				continue
			}
			for _, a := range allowed {
				if bytes.Equal(storedID, a) {
					idx = i
					break
				}
			}
			if idx != -1 {
				break
			}
		}
	}
	if idx == -1 {
		return HelperResponse{}, errNoLocalCredential()
	}

	if vault.Credentials[idx].SignCount == math.MaxUint32 {
		return HelperResponse{}, errStore("passkey sign counter overflow")
	}
	nextCount := vault.Credentials[idx].SignCount + 1

	pkcs8, err := mxcrypto.DecodeBase64URL(vault.Credentials[idx].PKCS8DER)
	if err != nil {
		return HelperResponse{}, errStore("corrupt stored pkcs8_der")
	}
	defer clear(pkcs8)

	parsedKey, err := x509.ParsePKCS8PrivateKey(pkcs8)
	if err != nil {
		return HelperResponse{}, errStore(fmt.Sprintf("corrupt stored P-256 key: %v", err))
	}
	ecKey, ok := parsedKey.(*ecdsa.PrivateKey)
	if !ok || ecKey.Curve != elliptic.P256() {
		return HelperResponse{}, errStore("stored key is not P-256")
	}

	challengeRaw, err := mxcrypto.DecodeBase64URL(challengeB64)
	if err != nil {
		return HelperResponse{}, errInvalidInput("invalid base64url in challenge")
	}
	assertion, err := mxcrypto.SignDesktopAssertion(ecKey, vault.Credentials[idx].CredentialID, rpID, origin, challengeRaw, nextCount)
	if err != nil {
		return HelperResponse{}, errStore(fmt.Sprintf("failed to sign assertion: %v", err))
	}

	next := helperVaultFile{
		Version:     vault.Version,
		Credentials: append([]helperCredential(nil), vault.Credentials...),
	}
	next.Credentials[idx].SignCount = nextCount
	if herr := savePrivateVaultFile(vaultPath, &next); herr != nil {
		return HelperResponse{}, herr
	}

	getResp := GetResponse{
		ID:    assertion.CredentialID,
		RawID: assertion.CredentialID,
		Type:  "public-key",
		Response: AssertionResponse{
			AuthenticatorData: assertion.AuthenticatorData,
			ClientDataJSON:    assertion.ClientDataJSON,
			Signature:         assertion.Signature,
			UserHandle:        nil,
		},
	}
	rawCred, err := json.Marshal(getResp)
	if err != nil {
		return HelperResponse{}, errStore(fmt.Sprintf("failed to marshal GetResponse: %v", err))
	}
	return HelperResponse{
		Status:     "assertion",
		Credential: rawCred,
	}, nil
}

func buildCreateResponse(origin, rpID, challengeB64 string, credID, coseKey []byte) (CreateResponse, *HelperError) {
	rpHash := sha256.Sum256([]byte(rpID))
	authData := make([]byte, 0, 32+1+4+16+2+len(credID)+len(coseKey))
	authData = append(authData, rpHash[:]...)
	authData = append(authData, flagsCreate)
	authData = binary.BigEndian.AppendUint32(authData, 0)
	authData = append(authData, make([]byte, 16)...)
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(credID))) // #nosec G115
	authData = append(authData, credID...)
	authData = append(authData, coseKey...)

	type noneAttestation struct {
		Fmt      string         `cbor:"fmt"`
		AttStmt  map[string]any `cbor:"attStmt"`
		AuthData []byte         `cbor:"authData"`
	}
	attObj, err := cbor.Marshal(noneAttestation{
		Fmt:      "none",
		AttStmt:  map[string]any{},
		AuthData: authData,
	})
	if err != nil {
		return CreateResponse{}, errStore(fmt.Sprintf("CBOR encode attestationObject failed: %v", err))
	}

	type collectedClientData struct {
		Type        string `json:"type"`
		Challenge   string `json:"challenge"`
		Origin      string `json:"origin"`
		CrossOrigin bool   `json:"crossOrigin"`
	}
	clientDataJSON, err := json.Marshal(collectedClientData{
		Type:        "webauthn.create",
		Challenge:   challengeB64,
		Origin:      origin,
		CrossOrigin: false,
	})
	if err != nil {
		return CreateResponse{}, errStore(fmt.Sprintf("marshal clientDataJSON failed: %v", err))
	}

	credIDB64 := mxcrypto.EncodeBase64URL(credID)
	return CreateResponse{
		ID:    credIDB64,
		RawID: credIDB64,
		Type:  "public-key",
		Response: AttestationResponse{
			AttestationObject: mxcrypto.EncodeBase64URL(attObj),
			ClientDataJSON:    mxcrypto.EncodeBase64URL(clientDataJSON),
			Transports:        []string{"internal"},
		},
	}, nil
}
