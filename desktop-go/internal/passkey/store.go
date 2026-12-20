//go:build unix

package passkey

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
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
	mxcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Store is the device-bound ES256 WebAuthn authenticator backed by an agent-resistant
// v2 passkeys.json store (100% compatible with Rust Mixtape Desktop).
type Store struct {
	path             string
	kdf              mxcrypto.KDFParams
	enableOSBackends bool

	mu    sync.Mutex
	state mxcrypto.DesktopVaultFile
}

// DefaultStorePath resolves Mixtape Desktop's per-user passkey store path:
//   - macOS: ~/Library/Application Support/mixtape-desktop/passkeys.json
//   - Linux: $XDG_STATE_HOME/mixtape-desktop/passkeys.json or ~/.local/state/mixtape-desktop/passkeys.json
func DefaultStorePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", ErrStore("HOME is not set.")
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "mixtape-desktop", "passkeys.json"), nil
	}
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "mixtape-desktop", "passkeys.json"), nil
	}
	return filepath.Join(home, ".local", "state", "mixtape-desktop", "passkeys.json"), nil
}

// Open opens (or initializes empty in memory) the passkey store at path with production
// Argon2id parameters and OS hardware/Polkit tier auto-detection.
func Open(path string) (*Store, error) {
	return openWithOptions(path, mxcrypto.DesktopProductionKDF, true)
}

// OpenDefault opens the passkey store at DefaultStorePath.
func OpenDefault() (*Store, error) {
	p, err := DefaultStorePath()
	if err != nil {
		return nil, err
	}
	return Open(p)
}

// OpenVaultOnly opens an isolated Tier B encrypted vault with custom KDFParams and OS
// hardware/helper backends disabled (for deterministic unit/parity tests).
func OpenVaultOnly(path string, kdf mxcrypto.KDFParams) (*Store, error) {
	return openWithOptions(path, kdf, false)
}

func openWithOptions(path string, kdf mxcrypto.KDFParams, enableOSBackends bool) (*Store, error) {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil, ErrStore("passkey store path has no parent")
	}
	if err := ensureNotSymlink(dir, "state directory"); err != nil {
		return nil, err
	}

	raw, err := readPrivateVaultFile(path)
	if err != nil {
		return nil, err
	}
	var file mxcrypto.DesktopVaultFile
	if len(raw) == 0 {
		file = mxcrypto.DesktopVaultFile{
			Version:     StoreVersion,
			Credentials: []mxcrypto.DesktopStoredCredential{},
		}
	} else {
		defer clear(raw)
		if uerr := json.Unmarshal(raw, &file); uerr != nil {
			return nil, ErrStore(fmt.Sprintf("corrupt passkey store: %v", uerr))
		}
		if file.Version != StoreVersion {
			return nil, ErrStore(fmt.Sprintf("unsupported passkey store version %d; refusing legacy unencrypted store", file.Version))
		}
		if file.Credentials == nil {
			file.Credentials = []mxcrypto.DesktopStoredCredential{}
		}
	}

	return &Store{
		path:             path,
		kdf:              kdf,
		enableOSBackends: enableOSBackends,
		state:            file,
	}, nil
}

// ActiveBackend reports the active key-custodian backend used for new passkeys.
func (s *Store) ActiveBackend() BackendKind {
	if s.enableOSBackends {
		if darwinSecureEnclaveAvailable() {
			return BackendSecureEnclave
		}
		if darwinTouchIDKeychainAvailable() {
			return BackendMacosTouchID
		}
		if IsHelperInstalled() {
			return BackendLinuxPolkitHelper
		}
	}
	return BackendEncryptedVault
}

// CredentialBackendFor returns the storage backend of the best matching local credential
// for rpID (and allowIDs when non-empty), preferring OS biometric credentials over Tier B
// PIN credentials. Never prompts.
func (s *Store) CredentialBackendFor(rpID string, allowIDs []string) *BackendKind {
	rp := strings.ToLower(strings.TrimSpace(rpID))
	if rp == "" {
		return nil
	}
	var decodedAllowed [][]byte
	for _, raw := range allowIDs {
		if b, err := mxcrypto.DecodeBase64URL(raw); err == nil {
			decodedAllowed = append(decodedAllowed, b)
		}
	}
	if len(allowIDs) > 0 && len(decodedAllowed) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cred := findMatchingCredential(s.state.Credentials, rp, decodedAllowed)
	if cred == nil {
		return nil
	}
	k := storageBackendKind(cred.Storage)
	return &k
}

// HasCredentialFor reports whether a matching local credential exists for rpID. Never prompts.
func (s *Store) HasCredentialFor(rpID string, allowIDs []string) bool {
	return s.CredentialBackendFor(rpID, allowIDs) != nil
}

// StatusFor returns passkey status metadata for rpID without prompting.
func (s *Store) StatusFor(rpID string, allowIDs []string) Status {
	cb := s.CredentialBackendFor(rpID, allowIDs)
	return Status{
		Available:             true,
		HasCredential:         cb != nil,
		Backend:               s.ActiveBackend(),
		CredentialBackend:     cb,
		CanInstallLinuxHelper: s.enableOSBackends && CanInstallLinuxHelper(),
	}
}

type validatedCreate struct {
	origin       string
	rpID         string
	challengeB64 string
	excluded     [][]byte
	userID       *string
}

type validatedGet struct {
	origin       string
	rpID         string
	challengeB64 string
	allowed      [][]byte
}

// Create enrolls a new device-bound ES256 passkey (webauthn.create), persisting atomically
// before returning the attestation response.
func (s *Store) Create(origin string, opts CreateOptions, pinProvider PinProvider) (CreateResponse, error) {
	req, err := validateCreateOptions(origin, opts)
	if err != nil {
		return CreateResponse{}, err
	}
	targetBackend := s.ActiveBackend()

	// Check excludeCredentials BEFORE triggering any PIN modal or OS biometric prompt.
	if err := s.checkNotExcluded(req.rpID, req.excluded, targetBackend); err != nil {
		return CreateResponse{}, err
	}

	// Tier C: Linux root-isolated Polkit helper.
	if s.enableOSBackends && runtime.GOOS == "linux" && IsHelperInstalled() {
		return s.createViaLinuxHelper(req, opts)
	}

	// Tier A1 / A2: macOS Secure Enclave -> Touch ID + Login Keychain.
	if s.enableOSBackends && runtime.GOOS == "darwin" {
		if darwinSecureEnclaveAvailable() {
			resp, unavail, seErr := s.tryCreateSecureEnclave(req)
			if seErr == nil {
				return resp, nil
			}
			if !unavail {
				return CreateResponse{}, seErr
			}
		}
		resp, unavail, tidErr := s.tryCreateMacosTouchID(req)
		if tidErr == nil {
			return resp, nil
		}
		if !unavail {
			return CreateResponse{}, tidErr
		}
	}

	// Tier B: Argon2id + AES-256-GCM PIN-encrypted vault.
	if targetBackend != BackendEncryptedVault {
		if err := s.checkNotExcluded(req.rpID, req.excluded, BackendEncryptedVault); err != nil {
			return CreateResponse{}, err
		}
	}
	return s.createEncryptedVault(req, pinProvider)
}

// Get signs a WebAuthn assertion (webauthn.get) using an enrolled local ES256 passkey.
// Immediately returns ErrNoLocalCredential without prompting if no local credential matches.
func (s *Store) Get(origin string, opts GetOptions, pinProvider PinProvider) (GetResponse, error) {
	req, err := validateGetOptions(origin, opts)
	if err != nil {
		return GetResponse{}, err
	}

	s.mu.Lock()
	matchedPtr := findMatchingCredential(s.state.Credentials, req.rpID, req.allowed)
	var matched mxcrypto.DesktopStoredCredential
	hasMatch := matchedPtr != nil
	if hasMatch {
		matched = *matchedPtr
	}
	s.mu.Unlock()

	if !hasMatch {
		return GetResponse{}, ErrNoLocalCredential()
	}

	switch matched.Storage {
	case "encrypted":
		blob, ok := matched.EncryptedBlob()
		if !ok {
			return GetResponse{}, ErrStore("corrupt encrypted vault entry")
		}
		return s.getEncryptedVault(req, matched.CredentialID, blob, pinProvider)
	case "secure-enclave":
		if runtime.GOOS != "darwin" {
			return GetResponse{}, ErrNotAllowed("Secure Enclave credential is only usable on macOS.")
		}
		return s.getSecureEnclave(req, matched.CredentialID, matched.Label)
	case "macos-touch-id":
		if runtime.GOOS != "darwin" {
			return GetResponse{}, ErrNotAllowed("macOS Touch ID credential is only usable on macOS.")
		}
		return s.getMacosTouchID(req, matched.CredentialID, matched.Account)
	case "linux-helper":
		if runtime.GOOS != "linux" {
			return GetResponse{}, ErrNotAllowed("Linux Polkit helper credential is only usable on Linux.")
		}
		return InvokeGet(req.origin, opts)
	default:
		return GetResponse{}, ErrStore(fmt.Sprintf("unsupported passkey storage backend %q", matched.Storage))
	}
}

func (s *Store) checkNotExcluded(rpID string, excluded [][]byte, targetBackend BackendKind) error {
	if len(excluded) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if hasExcludedForTarget(s.state.Credentials, rpID, excluded, targetBackend) {
		return ErrInvalidState("A desktop passkey for this hub is already enrolled.")
	}
	return nil
}

func (s *Store) commitCreatedCredential(
	cred mxcrypto.DesktopStoredCredential,
	excluded [][]byte,
	newPINCheck *mxcrypto.DesktopEncryptedBlob,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(excluded) > 0 && hasExcludedForTarget(s.state.Credentials, cred.RPID, excluded, storageBackendKind(cred.Storage)) {
		return ErrInvalidState("A desktop passkey for this hub is already enrolled.")
	}
	if newPINCheck != nil && s.state.PINCheck != nil {
		return ErrNotAllowed("Passkey vault was initialized concurrently; please retry.")
	}

	next := cloneVaultFile(s.state)
	if newPINCheck != nil {
		cp := *newPINCheck
		next.PINCheck = &cp
	}
	next.Credentials = append(next.Credentials, cred)
	if err := saveVaultFile(s.path, next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func (s *Store) finalizeLocalCreate(
	req validatedCreate,
	credID []byte,
	coseKey []byte,
	credTemplate mxcrypto.DesktopStoredCredential,
	newPINCheck *mxcrypto.DesktopEncryptedBlob,
) (CreateResponse, error) {
	resp, err := buildCreateResponse(req.origin, req.rpID, req.challengeB64, credID, coseKey)
	if err != nil {
		return CreateResponse{}, err
	}
	cred := credTemplate
	cred.RPID = req.rpID
	cred.CredentialID = resp.ID
	cred.UserID = req.userID
	cred.PublicKeyCOSE = mxcrypto.EncodeBase64URL(coseKey)
	cred.SignCount = 0
	cred.CreatedAt = uint64(time.Now().Unix()) // #nosec G115

	if err := s.commitCreatedCredential(cred, req.excluded, newPINCheck); err != nil {
		return CreateResponse{}, err
	}
	return resp, nil
}

func (s *Store) signAndCommitAssertion(
	req validatedGet,
	targetCredID string,
	signFn func(payload []byte) ([]byte, error),
) (GetResponse, error) {
	s.mu.Lock()
	var nextCount uint32
	found := false
	for _, c := range s.state.Credentials {
		if c.RPID == req.rpID && c.CredentialID == targetCredID {
			if c.SignCount == math.MaxUint32 {
				s.mu.Unlock()
				return GetResponse{}, ErrStore("passkey sign counter overflow")
			}
			nextCount = c.SignCount + 1
			found = true
			break
		}
	}
	s.mu.Unlock()
	if !found {
		return GetResponse{}, ErrNoLocalCredential()
	}

	parts, err := buildAssertionPayload(req.origin, req.rpID, req.challengeB64, nextCount)
	if err != nil {
		return GetResponse{}, err
	}
	derSig, err := signFn(parts.signedPayload)
	if err != nil {
		return GetResponse{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i, c := range s.state.Credentials {
		if c.RPID == req.rpID && c.CredentialID == targetCredID {
			idx = i
			break
		}
	}
	if idx == -1 {
		return GetResponse{}, ErrNoLocalCredential()
	}
	next := cloneVaultFile(s.state)
	next.Credentials[idx].SignCount = nextCount
	if err := saveVaultFile(s.path, next); err != nil {
		return GetResponse{}, err
	}
	s.state = next

	return GetResponse{
		ID:    targetCredID,
		RawID: targetCredID,
		Type:  "public-key",
		Response: AssertionResponse{
			AuthenticatorData: mxcrypto.EncodeBase64URL(parts.authData),
			ClientDataJSON:    mxcrypto.EncodeBase64URL(parts.clientDataJSON),
			Signature:         mxcrypto.EncodeBase64URL(derSig),
			UserHandle:        nil,
		},
	}, nil
}

func (s *Store) createEncryptedVault(req validatedCreate, pinProvider PinProvider) (CreateResponse, error) {
	if pinProvider == nil {
		return CreateResponse{}, ErrNotAllowed("No passkey PIN provider configured.")
	}
	s.mu.Lock()
	var existingCheck *mxcrypto.DesktopEncryptedBlob
	if s.state.PINCheck != nil {
		cp := *s.state.PINCheck
		existingCheck = &cp
	}
	s.mu.Unlock()

	kind := PinPromptCreateFirstPin
	if existingCheck != nil {
		kind = PinPromptUnlockForCreate
	}
	pin, err := pinProvider.RequestPIN(PinPromptRequest{
		Kind:            kind,
		Origin:          req.origin,
		RPID:            req.rpID,
		LinuxHelperHint: runtime.GOOS == "linux" && s.enableOSBackends,
	})
	if err != nil {
		return CreateResponse{}, wrapAsPasskeyError(err)
	}
	defer pin.Zero()
	if pinErr := validatePIN(pin); pinErr != nil {
		return CreateResponse{}, pinErr
	}

	pinStr := string(pin.Bytes())
	if existingCheck != nil {
		if checkErr := mxcrypto.VerifyDesktopPINCheck(*existingCheck, pinStr); checkErr != nil {
			return CreateResponse{}, ErrNotAllowed("Incorrect passkey PIN.")
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CreateResponse{}, ErrStore(fmt.Sprintf("failed to generate P-256 key: %v", err))
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return CreateResponse{}, ErrStore(fmt.Sprintf("failed to encode P-256 key: %v", err))
	}
	defer clear(pkcs8)

	credID := make([]byte, credentialIDLen)
	if _, randErr := io.ReadFull(rand.Reader, credID); randErr != nil {
		return CreateResponse{}, ErrStore(fmt.Sprintf("OS randomness failed: %v", randErr))
	}
	credIDB64 := mxcrypto.EncodeBase64URL(credID)

	ecdhPub, err := priv.PublicKey.ECDH()
	if err != nil {
		return CreateResponse{}, ErrStore(fmt.Sprintf("failed to serialize P-256 public key: %v", err))
	}
	coseKey, err := mxcrypto.EncodeES256COSEKey(ecdhPub.Bytes())
	if err != nil {
		return CreateResponse{}, ErrStore(fmt.Sprintf("failed to encode COSE key: %v", err))
	}

	aad := mxcrypto.DesktopCredentialAAD(req.rpID, credIDB64)
	encBlob, err := mxcrypto.EncryptDesktopBlob(pkcs8, pinStr, aad, s.kdf)
	if err != nil {
		return CreateResponse{}, ErrStore(fmt.Sprintf("AEAD encryption failed: %v", err))
	}

	var newPINCheck *mxcrypto.DesktopEncryptedBlob
	if existingCheck == nil {
		checkBlob, err := mxcrypto.EncryptDesktopBlob([]byte(mxcrypto.DesktopPINCheckCanary), pinStr, []byte(mxcrypto.DesktopPINCheckAAD), s.kdf)
		if err != nil {
			return CreateResponse{}, ErrStore(fmt.Sprintf("AEAD PIN check encryption failed: %v", err))
		}
		newPINCheck = &checkBlob
	}

	return s.finalizeLocalCreate(
		req,
		credID,
		coseKey,
		mxcrypto.DesktopStoredCredential{
			Storage:    "encrypted",
			Salt:       encBlob.Salt,
			Nonce:      encBlob.Nonce,
			Ciphertext: encBlob.Ciphertext,
			MCostKiB:   encBlob.MCostKiB,
			TCost:      encBlob.TCost,
			PCost:      encBlob.PCost,
		},
		newPINCheck,
	)
}

func (s *Store) getEncryptedVault(
	req validatedGet,
	targetCredID string,
	blob mxcrypto.DesktopEncryptedBlob,
	pinProvider PinProvider,
) (GetResponse, error) {
	if pinProvider == nil {
		return GetResponse{}, ErrNotAllowed("No passkey PIN provider configured.")
	}
	pin, err := pinProvider.RequestPIN(PinPromptRequest{
		Kind:            PinPromptUnlockForGet,
		Origin:          req.origin,
		RPID:            req.rpID,
		LinuxHelperHint: runtime.GOOS == "linux" && s.enableOSBackends,
	})
	if err != nil {
		return GetResponse{}, wrapAsPasskeyError(err)
	}
	defer pin.Zero()
	if pinErr := validatePIN(pin); pinErr != nil {
		return GetResponse{}, pinErr
	}

	aad := mxcrypto.DesktopCredentialAAD(req.rpID, targetCredID)
	pkcs8, err := mxcrypto.DecryptDesktopBlob(blob, string(pin.Bytes()), aad)
	if err != nil {
		return GetResponse{}, ErrNotAllowed("Incorrect passkey PIN.")
	}
	defer pkcs8.Zero()

	return s.signAndCommitAssertion(req, targetCredID, func(payload []byte) ([]byte, error) {
		return signWithPKCS8(pkcs8.Bytes(), payload)
	})
}

func (s *Store) createViaLinuxHelper(req validatedCreate, opts CreateOptions) (CreateResponse, error) {
	resp, err := InvokeCreate(req.origin, opts)
	if err != nil {
		return CreateResponse{}, err
	}
	coseB64, err := extractCOSEFromAttestation(resp.Response.AttestationObject)
	if err != nil {
		return CreateResponse{}, err
	}
	cred := mxcrypto.DesktopStoredCredential{
		RPID:          req.rpID,
		CredentialID:  resp.ID,
		UserID:        req.userID,
		PublicKeyCOSE: coseB64,
		SignCount:     0,
		CreatedAt:     uint64(time.Now().Unix()), // #nosec G115
		Storage:       "linux-helper",
	}
	if err := s.commitCreatedCredential(cred, req.excluded, nil); err != nil {
		return CreateResponse{}, err
	}
	return resp, nil
}

func signWithPKCS8(pkcs8Bytes []byte, payload []byte) ([]byte, error) {
	parsed, err := x509.ParsePKCS8PrivateKey(pkcs8Bytes)
	if err != nil {
		return nil, ErrStore(fmt.Sprintf("corrupt stored P-256 key: %v", err))
	}
	ecKey, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || ecKey.Curve != elliptic.P256() {
		return nil, ErrStore("stored key is not P-256")
	}
	digest := sha256.Sum256(payload)
	sig, err := ecdsa.SignASN1(rand.Reader, ecKey, digest[:])
	if err != nil {
		return nil, ErrStore(fmt.Sprintf("ES256 sign failed: %v", err))
	}
	return sig, nil
}

func validateOriginAndRP(rawOrigin, requestedRPID string) (string, string, error) {
	trimmed := strings.TrimSpace(rawOrigin)
	if trimmed == "" {
		return "", "", ErrSecurity("Missing origin.")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", "", ErrSecurity("Invalid origin URL.")
	}
	canonical, ok := policy.CanonicalOrigin(parsed)
	if !ok || canonical != trimmed || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return "", "", ErrSecurity("Origin must be an exact canonical origin without path, query, or userinfo.")
	}
	domain := strings.ToLower(parsed.Hostname())
	if domain == "" || strings.HasPrefix(domain, "[") || net.ParseIP(domain) != nil {
		return "", "", ErrSecurity("Passkeys require a domain name, not an IP address.")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
	case "http":
		if domain != "localhost" {
			return "", "", ErrSecurity("Passkeys require an HTTPS origin (or http://localhost).")
		}
	default:
		return "", "", ErrSecurity("Passkeys require an HTTPS origin (or http://localhost).")
	}

	rpID := domain
	if requestedRPID != "" {
		cand := strings.TrimSpace(requestedRPID)
		if cand == "" || cand != domain {
			return "", "", ErrSecurity(fmt.Sprintf("RP ID %q does not match origin host %q.", cand, domain))
		}
		rpID = cand
	}
	return canonical, rpID, nil
}

func validateChallenge(raw string) (string, error) {
	b, err := mxcrypto.DecodeBase64URL(strings.TrimSpace(raw))
	if err != nil {
		return "", ErrInvalidInput("invalid base64url in challenge")
	}
	if len(b) == 0 || len(b) > maxChallengeBytes {
		return "", ErrInvalidInput("Challenge must be non-empty and at most 4096 bytes.")
	}
	return mxcrypto.EncodeBase64URL(b), nil
}

func validateCreateOptions(rawOrigin string, opts CreateOptions) (validatedCreate, error) {
	origin, rpID, err := validateOriginAndRP(rawOrigin, opts.RP.ID)
	if err != nil {
		return validatedCreate{}, err
	}
	challengeB64, err := validateChallenge(opts.Challenge)
	if err != nil {
		return validatedCreate{}, err
	}
	supportsES256 := false
	for _, p := range opts.PubKeyCredParams {
		if p.Type == "public-key" && p.Alg == coseAlgES256 {
			supportsES256 = true
			break
		}
	}
	if !supportsES256 {
		return validatedCreate{}, ErrNotSupported("Only ES256 (alg -7) passkeys are supported.")
	}
	excluded := make([][]byte, 0, len(opts.ExcludeCredentials))
	for _, c := range opts.ExcludeCredentials {
		id, decErr := mxcrypto.DecodeBase64URL(strings.TrimSpace(c.ID))
		if decErr != nil {
			return validatedCreate{}, ErrInvalidInput("invalid base64url in excludeCredentials.id")
		}
		excluded = append(excluded, id)
	}
	var userID *string
	if opts.User != nil {
		if trimmed := strings.TrimSpace(opts.User.ID); trimmed != "" {
			userID = &trimmed
		}
	}
	return validatedCreate{
		origin:       origin,
		rpID:         rpID,
		challengeB64: challengeB64,
		excluded:     excluded,
		userID:       userID,
	}, nil
}

func validateGetOptions(rawOrigin string, opts GetOptions) (validatedGet, error) {
	origin, rpID, err := validateOriginAndRP(rawOrigin, opts.RPID)
	if err != nil {
		return validatedGet{}, err
	}
	challengeB64, err := validateChallenge(opts.Challenge)
	if err != nil {
		return validatedGet{}, err
	}
	allowed := make([][]byte, 0, len(opts.AllowCredentials))
	for _, c := range opts.AllowCredentials {
		id, decErr := mxcrypto.DecodeBase64URL(strings.TrimSpace(c.ID))
		if decErr != nil {
			return validatedGet{}, ErrInvalidInput("invalid base64url in allowCredentials.id")
		}
		allowed = append(allowed, id)
	}
	return validatedGet{
		origin:       origin,
		rpID:         rpID,
		challengeB64: challengeB64,
		allowed:      allowed,
	}, nil
}

type assertionParts struct {
	authData       []byte
	clientDataJSON []byte
	signedPayload  []byte
}

func buildAssertionPayload(origin, rpID, challengeB64 string, signCount uint32) (assertionParts, error) {
	rpHash := sha256.Sum256([]byte(rpID))
	authData := make([]byte, 37)
	copy(authData[:32], rpHash[:])
	authData[32] = flagsGet
	binary.BigEndian.PutUint32(authData[33:37], signCount)

	clientDataJSON, err := serializeClientData("webauthn.get", challengeB64, origin)
	if err != nil {
		return assertionParts{}, err
	}
	clientHash := sha256.Sum256(clientDataJSON)
	signedPayload := make([]byte, len(authData)+len(clientHash))
	copy(signedPayload, authData)
	copy(signedPayload[len(authData):], clientHash[:])

	return assertionParts{
		authData:       authData,
		clientDataJSON: clientDataJSON,
		signedPayload:  signedPayload,
	}, nil
}

func buildCreateResponse(origin, rpID, challengeB64 string, credID, coseKey []byte) (CreateResponse, error) {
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
		return CreateResponse{}, ErrStore(fmt.Sprintf("CBOR encode attestationObject failed: %v", err))
	}

	clientDataJSON, err := serializeClientData("webauthn.create", challengeB64, origin)
	if err != nil {
		return CreateResponse{}, err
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

func serializeClientData(kind, challengeB64, origin string) ([]byte, error) {
	type collectedClientData struct {
		Type        string `json:"type"`
		Challenge   string `json:"challenge"`
		Origin      string `json:"origin"`
		CrossOrigin bool   `json:"crossOrigin"`
	}
	b, err := mxcrypto.MarshalCanonicalJSON(collectedClientData{
		Type:        kind,
		Challenge:   challengeB64,
		Origin:      origin,
		CrossOrigin: false,
	})
	if err != nil {
		return nil, ErrStore(fmt.Sprintf("couldn't encode clientDataJSON: %v", err))
	}
	return b, nil
}

func extractCOSEFromAttestation(attB64 string) (string, error) {
	raw, err := mxcrypto.DecodeBase64URL(attB64)
	if err != nil {
		return "", ErrStore("helper returned invalid base64url attestationObject")
	}
	var att struct {
		AuthData []byte `cbor:"authData"`
	}
	if err := cbor.Unmarshal(raw, &att); err != nil {
		return "", ErrStore("helper returned invalid attestation CBOR")
	}
	if len(att.AuthData) < 55 {
		return "", ErrStore("helper authData too short")
	}
	credLen := int(binary.BigEndian.Uint16(att.AuthData[53:55]))
	if len(att.AuthData) <= 55+credLen {
		return "", ErrStore("helper authData missing COSE key")
	}
	return mxcrypto.EncodeBase64URL(att.AuthData[55+credLen:]), nil
}

func hasExcludedForTarget(creds []mxcrypto.DesktopStoredCredential, rpID string, excluded [][]byte, targetBackend BackendKind) bool {
	for _, c := range creds {
		if c.RPID != rpID {
			continue
		}
		if targetBackend.IsBiometric() && !storageBackendKind(c.Storage).IsBiometric() {
			continue
		}
		storedID, err := mxcrypto.DecodeBase64URL(c.CredentialID)
		if err != nil {
			continue
		}
		for _, ex := range excluded {
			if bytes.Equal(storedID, ex) {
				return true
			}
		}
	}
	return false
}

func findMatchingCredential(creds []mxcrypto.DesktopStoredCredential, rpID string, allowed [][]byte) *mxcrypto.DesktopStoredCredential {
	matches := func(c mxcrypto.DesktopStoredCredential) bool {
		if c.RPID != rpID {
			return false
		}
		if len(allowed) == 0 {
			return true
		}
		storedID, err := mxcrypto.DecodeBase64URL(c.CredentialID)
		if err != nil {
			return false
		}
		for _, a := range allowed {
			if bytes.Equal(storedID, a) {
				return true
			}
		}
		return false
	}
	for i := len(creds) - 1; i >= 0; i-- {
		if matches(creds[i]) && storageBackendKind(creds[i].Storage).IsBiometric() {
			return &creds[i]
		}
	}
	for i := len(creds) - 1; i >= 0; i-- {
		if matches(creds[i]) {
			return &creds[i]
		}
	}
	return nil
}

func cloneVaultFile(f mxcrypto.DesktopVaultFile) mxcrypto.DesktopVaultFile {
	out := mxcrypto.DesktopVaultFile{
		Version:     f.Version,
		Credentials: make([]mxcrypto.DesktopStoredCredential, len(f.Credentials)),
	}
	if f.PINCheck != nil {
		cp := *f.PINCheck
		out.PINCheck = &cp
	}
	copy(out.Credentials, f.Credentials)
	return out
}

func ensureNotSymlink(path, label string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return ErrStore(fmt.Sprintf("couldn't inspect %s: %v", label, err))
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return ErrStore(fmt.Sprintf("refusing symlink for %s: %s", label, path))
	}
	return nil
}

func readPrivateVaultFile(path string) ([]byte, error) {
	dir := filepath.Dir(path)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return nil, ErrStore(fmt.Sprintf("open passkey store dir: %v", err))
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	f, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, ErrStore(fmt.Sprintf("refusing symlink for passkey store file: %s", path))
		}
		return nil, ErrStore(fmt.Sprintf("couldn't open passkey store: %v", err))
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return nil, ErrStore(fmt.Sprintf("couldn't stat passkey store: %v", err))
	}
	if !info.Mode().IsRegular() {
		return nil, ErrStore("passkey store path is not a regular file")
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, ErrStore(fmt.Sprintf("refusing passkey store with overly permissive mode %04o (expected 0600)", perm))
	}

	data, err := io.ReadAll(io.LimitReader(f, maxVaultFileBytes+1))
	if err != nil {
		return nil, ErrStore(fmt.Sprintf("couldn't read passkey store: %v", err))
	}
	if len(data) > maxVaultFileBytes {
		clear(data)
		return nil, ErrStore("passkey store exceeds 4 MiB safety limit")
	}
	return data, nil
}

func saveVaultFile(path string, vault mxcrypto.DesktopVaultFile) error {
	dir := filepath.Dir(path)
	if err := ensureNotSymlink(dir, "state directory"); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ErrStore(fmt.Sprintf("couldn't create passkey store dir: %v", err))
	}
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- directory requires 0700 traverse bit
		return ErrStore(fmt.Sprintf("couldn't secure passkey store dir: %v", err))
	}

	data, err := json.MarshalIndent(vault, "", "  ")
	if err != nil {
		return ErrStore(fmt.Sprintf("couldn't serialize passkey store: %v", err))
	}
	defer clear(data)

	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return ErrStore(fmt.Sprintf("open passkey store dir: %v", err))
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	if err := root.WriteAtomic(filepath.Base(path), data, 0o600); err != nil {
		return ErrStore(fmt.Sprintf("atomic write passkey store: %v", err))
	}
	return nil
}

func wrapAsPasskeyError(err error) *Error {
	if err == nil {
		return nil
	}
	var pe *Error
	if errors.As(err, &pe) {
		return pe
	}
	return ErrNotAllowed(err.Error())
}
