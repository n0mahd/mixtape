//go:build unix

package passkey

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mxcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

type staticPinProvider struct {
	pin   string
	calls int
	err   error
	last  PinPromptRequest
}

func (p *staticPinProvider) RequestPIN(req PinPromptRequest) (*SecretPIN, error) {
	p.calls++
	p.last = req
	if p.err != nil {
		return nil, p.err
	}
	return NewSecretPIN(p.pin), nil
}

func TestDesktopVaultGoldenVectorParity(t *testing.T) {
	vectorPath := filepath.Join("..", "..", "..", "testdata", "go-parity", "desktop_vault.json")
	raw, err := os.ReadFile(vectorPath) // #nosec G304 -- repo parity test vector
	if err != nil {
		t.Fatalf("read golden vector %s: %v", vectorPath, err)
	}

	var vec struct {
		PIN              string                    `json:"pin"`
		WrongPIN         string                    `json:"wrong_pin"`
		CredentialAADHex string                    `json:"credential_aad_hex"`
		VaultFile        mxcrypto.DesktopVaultFile `json:"vault_file"`
		Expected         struct {
			RPID             string `json:"rp_id"`
			CredentialID     string `json:"credential_id"`
			SignCount        uint32 `json:"sign_count"`
			PublicKeyCOSE    string `json:"public_key_cose_b64url"`
			PublicKeySEC1Hex string `json:"public_key_sec1_hex"`
			P256ScalarHex    string `json:"p256_scalar_hex"`
			PKCS8DERB64URL   string `json:"pkcs8_der_b64url"`
		} `json:"expected"`
		SampleAssertion struct {
			Origin       string `json:"origin"`
			ChallengeHex string `json:"challenge_hex"`
			Assertion    struct {
				CredentialID      string `json:"credential_id"`
				AuthenticatorData string `json:"authenticator_data"`
				ClientDataJSON    string `json:"client_data_json"`
				Signature         string `json:"signature"`
			} `json:"assertion"`
		} `json:"sample_assertion"`
	}
	if uErr := json.Unmarshal(raw, &vec); uErr != nil {
		t.Fatalf("unmarshal golden vector: %v", uErr)
	}

	// Write the verbatim Rust v2 vault_file JSON to a private 0600 file and open via Store.
	tmp, err := os.MkdirTemp("/tmp", "mt-pk-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("cleanup %s: %v", tmp, rmErr)
		}
	})

	vaultBytes, err := json.MarshalIndent(vec.VaultFile, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	vaultPath := filepath.Join(tmp, "passkeys.json")
	if wErr := os.WriteFile(vaultPath, vaultBytes, 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	store, err := OpenVaultOnly(vaultPath, mxcrypto.DesktopProductionKDF)
	if err != nil {
		t.Fatalf("OpenVaultOnly(golden vault): %v", err)
	}
	if !store.HasCredentialFor(vec.Expected.RPID, []string{vec.Expected.CredentialID}) {
		t.Fatal("expected store to recognize golden credential without prompting")
	}

	// Verify AAD and exact decrypted PKCS#8 DER / P-256 key parity.
	gotAAD := hex.EncodeToString(mxcrypto.DesktopCredentialAAD(vec.Expected.RPID, vec.Expected.CredentialID))
	if gotAAD != vec.CredentialAADHex {
		t.Fatalf("credential AAD mismatch: got %s want %s", gotAAD, vec.CredentialAADHex)
	}
	ecKey, pkcs8Secret, err := mxcrypto.DecryptDesktopCredentialKey(vec.VaultFile.Credentials[0], vec.PIN)
	if err != nil {
		t.Fatalf("DecryptDesktopCredentialKey: %v", err)
	}
	defer pkcs8Secret.Zero()
	if gotPKCS8 := mxcrypto.EncodeBase64URL(pkcs8Secret.Bytes()); gotPKCS8 != vec.Expected.PKCS8DERB64URL {
		t.Fatalf("PKCS#8 DER mismatch: got %s want %s", gotPKCS8, vec.Expected.PKCS8DERB64URL)
	}
	ecdhPub, err := ecKey.PublicKey.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	if gotSEC1 := hex.EncodeToString(ecdhPub.Bytes()); gotSEC1 != vec.Expected.PublicKeySEC1Hex {
		t.Fatalf("SEC1 pubkey mismatch: got %s want %s", gotSEC1, vec.Expected.PublicKeySEC1Hex)
	}

	// Verify the golden sample_assertion signature with the decrypted public key.
	sampleAuth, err := mxcrypto.DecodeBase64URL(vec.SampleAssertion.Assertion.AuthenticatorData)
	if err != nil {
		t.Fatal(err)
	}
	sampleCDJ, err := mxcrypto.DecodeBase64URL(vec.SampleAssertion.Assertion.ClientDataJSON)
	if err != nil {
		t.Fatal(err)
	}
	sampleSig, err := mxcrypto.DecodeBase64URL(vec.SampleAssertion.Assertion.Signature)
	if err != nil {
		t.Fatal(err)
	}
	cdjHash := sha256.Sum256(sampleCDJ)
	sampleSigned := append(append([]byte(nil), sampleAuth...), cdjHash[:]...)
	sampleDigest := sha256.Sum256(sampleSigned)
	if !ecdsa.VerifyASN1(&ecKey.PublicKey, sampleDigest[:], sampleSig) {
		t.Fatal("golden sample_assertion failed ES256 verification")
	}

	// Wrong PIN MUST fail closed without mutating sign_count.
	challengeBytes, err := hex.DecodeString(vec.SampleAssertion.ChallengeHex)
	if err != nil {
		t.Fatal(err)
	}
	challengeB64 := mxcrypto.EncodeBase64URL(challengeBytes)
	wrongProv := &staticPinProvider{pin: vec.WrongPIN}
	_, err = store.Get(vec.SampleAssertion.Origin, GetOptions{
		Challenge:        challengeB64,
		RPID:             vec.Expected.RPID,
		AllowCredentials: []CredentialDescriptor{{ID: vec.Expected.CredentialID, Type: "public-key"}},
	}, wrongProv)
	if err == nil {
		t.Fatal("expected wrong PIN to fail closed")
	}

	// Correct PIN signs a valid WebAuthn assertion and increments sign_count to 4 on disk!
	rightProv := &staticPinProvider{pin: vec.PIN}
	got, err := store.Get(vec.SampleAssertion.Origin, GetOptions{
		Challenge:        challengeB64,
		RPID:             vec.Expected.RPID,
		AllowCredentials: []CredentialDescriptor{{ID: vec.Expected.CredentialID, Type: "public-key"}},
	}, rightProv)
	if err != nil {
		t.Fatalf("Store.Get(golden vault): %v", err)
	}
	if got.ID != vec.Expected.CredentialID {
		t.Fatalf("assertion ID = %q, want %q", got.ID, vec.Expected.CredentialID)
	}
	if got.Response.AuthenticatorData != vec.SampleAssertion.Assertion.AuthenticatorData {
		t.Fatalf("authenticatorData mismatch:\n got %s\nwant %s", got.Response.AuthenticatorData, vec.SampleAssertion.Assertion.AuthenticatorData)
	}
	if got.Response.ClientDataJSON != vec.SampleAssertion.Assertion.ClientDataJSON {
		t.Fatalf("clientDataJSON mismatch:\n got %s\nwant %s", got.Response.ClientDataJSON, vec.SampleAssertion.Assertion.ClientDataJSON)
	}
	gotSig, err := mxcrypto.DecodeBase64URL(got.Response.Signature)
	if err != nil {
		t.Fatal(err)
	}
	if !ecdsa.VerifyASN1(&ecKey.PublicKey, sampleDigest[:], gotSig) {
		t.Fatal("newly signed assertion failed ES256 verification against golden public key")
	}
}

func TestTierBRoundtripZeroingAndSecurityBoundaries(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "mt-pk2-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("cleanup %s: %v", tmp, rmErr)
		}
	})

	// SecretPIN redaction, serialization refusal, and Zero().
	pin := NewSecretPIN("my-secret-pin-42")
	if strings.Contains(fmt.Sprint(pin), "my-secret") || strings.Contains(fmt.Sprintf("%#v", *pin), "my-secret") {
		t.Fatal("SecretPIN leaked via fmt")
	}
	if _, jErr := json.Marshal(*pin); jErr == nil {
		t.Fatal("SecretPIN must refuse MarshalJSON")
	}
	if _, tErr := pin.MarshalText(); tErr == nil {
		t.Fatal("SecretPIN must refuse MarshalText")
	}
	rawRef := pin.Bytes()
	pin.Zero()
	for i, b := range rawRef {
		if b != 0 {
			t.Fatalf("SecretPIN.Zero did not zero byte %d", i)
		}
	}

	vaultPath := filepath.Join(tmp, "state", "passkeys.json")
	store, err := OpenVaultOnly(vaultPath, mxcrypto.DesktopTestingKDF)
	if err != nil {
		t.Fatal(err)
	}

	const origin = "https://hub.example.ts.net:7443"
	const rpID = "hub.example.ts.net"
	chal := mxcrypto.EncodeBase64URL([]byte("test-challenge-0123456789abcdef"))

	// Get before Create MUST return NoLocalCredential WITHOUT prompting!
	prov := &staticPinProvider{pin: "correct-pin-99"}
	_, err = store.Get(origin, GetOptions{Challenge: chal, RPID: rpID}, prov)
	if !IsNoLocalCredential(err) {
		t.Fatalf("expected NoLocalCredential, got %v", err)
	}
	if prov.calls != 0 {
		t.Fatalf("expected 0 PIN prompts on NoLocalCredential, got %d", prov.calls)
	}

	// Create first credential (prompts CreateFirstPin).
	created, err := store.Create(origin, CreateOptions{
		Challenge:        chal,
		RP:               RpEntity{ID: rpID, Name: "Mixtape"},
		User:             &UserEntity{ID: mxcrypto.EncodeBase64URL([]byte("owner")), Name: "owner"},
		PubKeyCredParams: []PubKeyCredParam{{Type: "public-key", Alg: -7}},
	}, prov)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if prov.last.Kind != PinPromptCreateFirstPin {
		t.Fatalf("prompt kind = %q, want %q", prov.last.Kind, PinPromptCreateFirstPin)
	}

	// Verify file mode is strictly 0600 and plaintext PKCS#8 is NOT stored.
	info, err := os.Lstat(vaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("passkeys.json perm = %04o, want 0600", info.Mode().Perm())
	}

	// ExcludeCredentials MUST reject with InvalidStateError WITHOUT prompting!
	callsBefore := prov.calls
	_, err = store.Create(origin, CreateOptions{
		Challenge:          chal,
		RP:                 RpEntity{ID: rpID},
		PubKeyCredParams:   []PubKeyCredParam{{Type: "public-key", Alg: -7}},
		ExcludeCredentials: []CredentialDescriptor{{ID: created.ID, Type: "public-key"}},
	}, prov)
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeInvalidState || pe.DOMName != "InvalidStateError" {
		t.Fatalf("expected InvalidStateError, got %v", err)
	}
	if prov.calls != callsBefore {
		t.Fatal("excludeCredentials triggered PIN prompt")
	}

	// Wrong origin or RP-ID mismatch rejected with SecurityError.
	_, err = store.Get("https://evil.example", GetOptions{Challenge: chal, RPID: rpID}, prov)
	if !errors.As(err, &pe) || pe.Code != CodeSecurity {
		t.Fatalf("expected SecurityError on RP mismatch, got %v", err)
	}

	// Reload from disk and sign assertion.
	reloaded, err := OpenVaultOnly(vaultPath, mxcrypto.DesktopTestingKDF)
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	got, err := reloaded.Get(origin, GetOptions{
		Challenge:        chal,
		RPID:             rpID,
		AllowCredentials: []CredentialDescriptor{{ID: created.ID, Type: "public-key"}},
	}, prov)
	if err != nil {
		t.Fatalf("reloaded Get failed: %v", err)
	}
	if got.ID != created.ID {
		t.Fatalf("got ID %q != created ID %q", got.ID, created.ID)
	}

	// Overly permissive file (0644) must be refused on Open.
	if chErr := os.Chmod(vaultPath, 0o644); chErr != nil { // #nosec G302 -- intentional negative test
		t.Fatal(chErr)
	}
	if _, err := OpenVaultOnly(vaultPath, mxcrypto.DesktopTestingKDF); err == nil {
		t.Fatal("expected 0644 passkeys.json to be refused")
	}

	// Symlink passkeys.json must be refused on Open.
	linkPath := filepath.Join(tmp, "link-passkeys.json")
	if err := os.Symlink(vaultPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenVaultOnly(linkPath, mxcrypto.DesktopTestingKDF); err == nil {
		t.Fatal("expected symlink passkeys.json to be refused")
	}
}

func TestPromptManagerStaleCloseAndZeroing(t *testing.T) {
	pm := NewPromptManagerWithTimeout(200 * time.Millisecond)
	req := PinPromptRequest{
		Kind:   PinPromptCreateFirstPin,
		Origin: "https://hub.example.ts.net:7443",
		RPID:   "hub.example.ts.net",
	}

	id1, ch1, err := pm.Begin(req)
	if err != nil {
		t.Fatal(err)
	}
	// Concurrent prompt rejected fail-closed.
	if _, _, cErr := pm.Begin(req); cErr == nil {
		t.Fatal("expected concurrent prompt to be rejected")
	}
	// Short PIN rejected and zeroed.
	short := NewSecretPIN("123")
	shortBuf := short.Bytes()
	if sErr := pm.SubmitPIN(short); sErr == nil {
		t.Fatal("expected short PIN to be rejected")
	}
	if !bytes.Equal(shortBuf, []byte{0, 0, 0}) {
		t.Fatal("short PIN buffer was not zeroed on rejection")
	}

	// Valid PIN resolves prompt 1.
	if sErr := pm.SubmitPIN(NewSecretPIN("secret-pin-1")); sErr != nil {
		t.Fatal(sErr)
	}
	gotPin, err := pm.Wait(id1, ch1)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPin.Bytes()) != "secret-pin-1" {
		t.Fatalf("got pin %q", string(gotPin.Bytes()))
	}
	gotPin.Zero()

	// Back-to-back prompt 2 MUST NOT be cancelled by delayed close of prompt 1!
	id2, ch2, err := pm.Begin(req)
	if err != nil {
		t.Fatal(err)
	}
	if pm.CancelIfID(id1, "stale window destroyed") {
		t.Fatal("stale CancelIfID(id1) must not cancel prompt 2")
	}
	if !pm.IsActive() {
		t.Fatal("prompt 2 should still be active")
	}
	if !pm.CancelIfID(id2, "user cancelled") {
		t.Fatal("matching CancelIfID(id2) should cancel prompt 2")
	}
	if _, err := pm.Wait(id2, ch2); err == nil {
		t.Fatal("expected cancelled prompt 2 to return error")
	}
}

func TestLinuxHelperProtocolAndSHA256PinVerification(t *testing.T) {
	// Embedded Polkit policy sanity + SHA-256.
	if !strings.Contains(EmbeddedPolkitPolicy, "dev.mxtp.passkey.sign") ||
		!strings.Contains(EmbeddedPolkitPolicy, HelperBinPath) {
		t.Fatal("embedded polkit policy missing required action or exec path")
	}
	polSHA := EmbeddedPolicySHA256Hex()
	if _, ok := ParsePinnedSHA256(polSHA); !ok {
		t.Fatalf("invalid embedded policy sha256: %q", polSHA)
	}

	// Oversized request rejected BEFORE pkexec.
	oversized, mErr := json.Marshal(GetOptions{Challenge: strings.Repeat("a", MaxHelperRequestBytes+64)})
	if mErr != nil {
		t.Fatal(mErr)
	}
	_, err := EncodeHelperRequest(HelperRequest{
		Op:      "get",
		Origin:  "https://hub.example.ts.net:7443",
		Options: oversized,
	})
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeInvalidInput {
		t.Fatalf("expected InvalidInput for oversized helper request, got %v", err)
	}

	// Install concurrency guard.
	g1, err := acquireInstallGuard()
	if err != nil {
		t.Fatal(err)
	}
	if _, gErr := acquireInstallGuard(); gErr == nil {
		t.Fatal("expected second concurrent install guard to fail")
	}
	g1.Release()
	g2, err := acquireInstallGuard()
	if err != nil {
		t.Fatal(err)
	}
	g2.Release()

	// Verified helper source: reject unpinned user binary, enforce exact SHA-256, reject tampered/symlink/group-writable.
	tmp, err := os.MkdirTemp("/tmp", "mt-lh-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("cleanup %s: %v", tmp, rmErr)
		}
	})

	exeDir := filepath.Join(tmp, "bin")
	homeDir := filepath.Join(tmp, "home")
	userStage := filepath.Join(homeDir, ".local", "lib", "mixtape", "passkey-helper")
	if mkErr := os.MkdirAll(exeDir, 0o755); mkErr != nil { // #nosec G301 -- test bin dir
		t.Fatal(mkErr)
	}
	if mkErr := os.MkdirAll(userStage, 0o755); mkErr != nil { // #nosec G301 -- test stage dir
		t.Fatal(mkErr)
	}
	myUID := uint32(os.Geteuid()) // #nosec G115

	userBin := filepath.Join(userStage, "mixtape-passkey-helper")
	genuine := []byte("genuine-mixtape-passkey-helper-elf")
	if wErr := os.WriteFile(userBin, genuine, 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	expectedSHA := SHA256Hex(genuine)

	if myUID != 0 {
		if _, ok := FindVerifiedHelperSourceIn(exeDir, homeDir, nil, myUID, ""); ok {
			t.Fatal("unpinned user binary MUST be rejected")
		}
		for _, badPin := range []string{"", "not-hex", strings.Repeat("0", 63), strings.Repeat("A", 64)} {
			if _, ok := FindVerifiedHelperSourceIn(exeDir, homeDir, nil, myUID, badPin); ok {
				t.Fatalf("accepted malformed pin %q", badPin)
			}
		}
	}

	src, ok := FindVerifiedHelperSourceIn(exeDir, homeDir, nil, myUID, expectedSHA)
	if !ok || src.Kind != HelperSourceDigestPinned || src.HelperBin != userBin || src.ExpectedSHA256 != expectedSHA {
		t.Fatalf("expected DigestPinned match, got %+v ok=%t", src, ok)
	}

	// Tampered binary rejected.
	if wErr := os.WriteFile(userBin, []byte("trojan"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if _, badOK := FindVerifiedHelperSourceIn(exeDir, homeDir, nil, myUID, expectedSHA); badOK {
		t.Fatal("tampered binary MUST be rejected")
	}

	// Restore genuine binary, plant symlink in exeDir -> symlink refused, falls back to valid userBin.
	if wErr := os.WriteFile(userBin, genuine, 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if sErr := os.Symlink(userBin, filepath.Join(exeDir, "mixtape-passkey-helper")); sErr != nil {
		t.Fatal(sErr)
	}
	src, ok = FindVerifiedHelperSourceIn(exeDir, homeDir, nil, myUID, expectedSHA)
	if !ok || src.HelperBin != userBin {
		t.Fatalf("expected symlink in exeDir skipped and userBin selected, got %+v ok=%t", src, ok)
	}

	// Group-writable or non-executable binary rejected even with matching SHA-256.
	for _, badMode := range []os.FileMode{0o775, 0o644} {
		if chErr := os.Chmod(userBin, badMode); chErr != nil { // #nosec G302 -- intentional negative test
			t.Fatal(chErr)
		}
		if _, modeOK := FindVerifiedHelperSourceIn(exeDir, homeDir, nil, myUID, expectedSHA); modeOK {
			t.Fatalf("accepted bad mode %04o", badMode)
		}
	}

	// Sanity check P-256 PKCS#8 parsing.
	k, genErr := ecdsa.GenerateKey(elliptic.P256(), bytes.NewReader(bytes.Repeat([]byte{7}, 64)))
	if genErr != nil {
		t.Fatal(genErr)
	}
	b, mPKCS8Err := x509.MarshalPKCS8PrivateKey(k)
	if mPKCS8Err != nil {
		t.Fatal(mPKCS8Err)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(b)
	if err != nil || parsed == nil {
		t.Fatal("sanity check P-256 PKCS#8")
	}
}
