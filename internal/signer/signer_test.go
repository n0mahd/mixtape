//go:build unix

package signer

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	mgit "github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
)

func readParityFile(t *testing.T, name string) []byte {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "go-parity", name)
	raw, err := os.ReadFile(path) // #nosec G304 -- fixed repo testdata fixture
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

func mustHexBytes(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("decode hex: %v", err)
	}
	return b
}

type syntheticP256Authenticator struct {
	priv   *ecdsa.PrivateKey
	credID []byte
	rpID   string
	origin string
	count  uint32
}

func newSyntheticP256Auth(t *testing.T, rpID, origin string, credID []byte) *syntheticP256Authenticator {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate p256: %v", err)
	}
	return &syntheticP256Authenticator{
		priv:   priv,
		credID: credID,
		rpID:   rpID,
		origin: origin,
	}
}

func (a *syntheticP256Authenticator) coseKey(t *testing.T) []byte {
	t.Helper()
	sec1, err := a.priv.PublicKey.Bytes()
	if err != nil {
		t.Fatalf("public key bytes: %v", err)
	}
	raw, err := mcrypto.EncodeES256COSEKey(sec1)
	if err != nil {
		t.Fatalf("encode cose: %v", err)
	}
	return raw
}

func (a *syntheticP256Authenticator) register(t *testing.T, challenge []byte, flags byte) RegisterPublicKeyCredential {
	t.Helper()
	return makeRegistration(t, a.rpID, a.origin, challenge, a.credID, a.coseKey(t), flags, a.count)
}

func (a *syntheticP256Authenticator) assertChallenge(t *testing.T, challenge []byte, signCount uint32) PublicKeyCredential {
	t.Helper()
	clientData, err := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   B64URL(challenge),
		"origin":      a.origin,
		"crossOrigin": false,
	})
	if err != nil {
		t.Fatalf("marshal clientData: %v", err)
	}
	rpHash := sha256.Sum256([]byte(a.rpID))
	authData := make([]byte, 37)
	copy(authData[:32], rpHash[:])
	authData[32] = webAuthnFlagUP | webAuthnFlagUV
	binary.BigEndian.PutUint32(authData[33:37], signCount)

	clientHash := sha256.Sum256(clientData)
	msg := make([]byte, len(authData)+len(clientHash))
	copy(msg, authData)
	copy(msg[len(authData):], clientHash[:])
	digest := sha256.Sum256(msg)
	sig, err := ecdsa.SignASN1(rand.Reader, a.priv, digest[:])
	if err != nil {
		t.Fatalf("sign asn1: %v", err)
	}

	idB64 := B64URL(a.credID)
	return PublicKeyCredential{
		ID:    idB64,
		RawID: idB64,
		Type:  "public-key",
		Response: AuthenticatorAssertionResp{
			AuthenticatorData: B64URL(authData),
			ClientDataJSON:    B64URL(clientData),
			Signature:         B64URL(sig),
		},
	}
}

func (a *syntheticP256Authenticator) assertion(t *testing.T, challenge []byte, signCount uint32) mcrypto.Assertion {
	t.Helper()
	cred := a.assertChallenge(t, challenge, signCount)
	return mcrypto.Assertion{
		CredentialID:      cred.ID,
		AuthenticatorData: cred.Response.AuthenticatorData,
		ClientDataJSON:    cred.Response.ClientDataJSON,
		Signature:         cred.Response.Signature,
	}
}

func makeRegistration(
	t *testing.T,
	rpID, origin string,
	challenge, credID, coseKey []byte,
	flags byte,
	signCount uint32,
) RegisterPublicKeyCredential {
	t.Helper()
	clientData, err := json.Marshal(map[string]any{
		"type":        "webauthn.create",
		"challenge":   B64URL(challenge),
		"origin":      origin,
		"crossOrigin": false,
	})
	if err != nil {
		t.Fatalf("marshal clientData: %v", err)
	}
	rpHash := sha256.Sum256([]byte(rpID))
	authData := make([]byte, 0, 55+len(credID)+len(coseKey))
	authData = append(authData, rpHash[:]...)
	authData = append(authData, flags)
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], signCount)
	authData = append(authData, sc[:]...)
	authData = append(authData, make([]byte, 16)...) // aaguid
	var cl [2]byte
	binary.BigEndian.PutUint16(cl[:], uint16(len(credID))) // #nosec G115 -- test credID length < 64
	authData = append(authData, cl[:]...)
	authData = append(authData, credID...)
	authData = append(authData, coseKey...)

	attestObj, err := cbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData,
	})
	if err != nil {
		t.Fatalf("marshal attestObj: %v", err)
	}
	idB64 := B64URL(credID)
	return RegisterPublicKeyCredential{
		ID:    idB64,
		RawID: idB64,
		Type:  "public-key",
		Response: AuthenticatorAttestationResp{
			AttestationObject: B64URL(attestObj),
			ClientDataJSON:    B64URL(clientData),
		},
	}
}

func TestNewStoreIsPrivateAndEmpty(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")

	s, err := Open("https://hub.example.ts.net:7443", stateDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if s.HasKeys() {
		t.Fatal("expected empty store")
	}
	reqOpts, reqState, err := s.StartSignIn()
	if err != nil || reqOpts != nil || reqState != nil {
		t.Fatalf("StartSignIn on empty store = (%v, %v, %v), want (nil, nil, nil)", reqOpts, reqState, err)
	}

	opts, _, err := s.StartEnrol()
	if err != nil {
		t.Fatalf("StartEnrol: %v", err)
	}
	raw, err := json.Marshal(opts)
	if err != nil {
		t.Fatalf("marshal opts: %v", err)
	}
	if !strings.Contains(string(raw), "hub.example.ts.net") {
		t.Fatalf("expected rp id in creation options: %s", string(raw))
	}
	if len(opts.PublicKey.PubKeyCredParams) != 1 || opts.PublicKey.PubKeyCredParams[0].Alg != -7 {
		t.Fatalf("unexpected pubKeyCredParams: %+v", opts.PublicKey.PubKeyCredParams)
	}

	info, err := os.Stat(stateDir)
	if err != nil {
		t.Fatalf("stat stateDir: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("stateDir mode = %04o, want 0700", mode)
	}

	if err := s.Remove("nonexistent"); !errors.Is(err, ErrLastKey) {
		t.Fatalf("Remove on empty store = %v, want ErrLastKey", err)
	}
}

func TestRefusesOriginWithoutHost(t *testing.T) {
	tmp := t.TempDir()
	for _, bad := range []string{
		"data:text/plain,hi",
		"ftp://hub.example.test",
		"https://user:pass@hub.example.test",
		"https://hub.example.test/subpath",
		"not-a-url",
	} {
		if _, err := Open(bad, tmp); !errors.Is(err, ErrOrigin) {
			t.Fatalf("Open(%q) err = %v, want ErrOrigin", bad, err)
		}
	}
}

func TestPasskeysStoreGoldenVectorParity(t *testing.T) {
	storeBytes := readParityFile(t, "passkeys_store.json")
	expectedBytes := readParityFile(t, "passkeys_expected.json")

	var expected struct {
		SchemaVersion uint32 `json:"schema_version"`
		SyntheticOnly bool   `json:"synthetic_only"`
		Origin        string `json:"origin"`
		RPID          string `json:"rp_id"`
		UserID        string `json:"user_id"`
		Keys          []struct {
			CredIDB64URL        string  `json:"cred_id_b64url"`
			Name                string  `json:"name"`
			Alg                 string  `json:"alg"`
			PublicKeySEC1B64URL string  `json:"public_key_sec1_b64url"`
			SignCount           uint32  `json:"sign_count"`
			Added               uint64  `json:"added"`
			LastUsed            *uint64 `json:"last_used"`
			AddedBy             *string `json:"added_by"`
			Announced           bool    `json:"announced"`
		} `json:"keys"`
		SampleAssertion struct {
			ChallengeHex string            `json:"challenge_hex"`
			Assertion    mcrypto.Assertion `json:"assertion"`
		} `json:"sample_assertion"`
	}
	if err := json.Unmarshal(expectedBytes, &expected); err != nil {
		t.Fatalf("parse passkeys_expected.json: %v", err)
	}

	has, err := StoreHasKeys(storeBytes)
	if err != nil || !has {
		t.Fatalf("StoreHasKeys = (%v, %v), want (true, nil)", has, err)
	}

	tmp := t.TempDir()
	path := filepath.Join(tmp, PasskeysFile)
	if writeErr := os.WriteFile(path, storeBytes, 0o600); writeErr != nil {
		t.Fatalf("write passkeys.json: %v", writeErr)
	}

	s, err := Open(expected.Origin, tmp)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if s.UserID() != expected.UserID {
		t.Fatalf("UserID = %q, want %q", s.UserID(), expected.UserID)
	}
	if !s.HasKeys() {
		t.Fatal("expected HasKeys() == true")
	}

	exp := expected.Keys[0]
	ownerKeys := s.OwnerKeys()
	if len(ownerKeys) != 1 {
		t.Fatalf("len(OwnerKeys) = %d, want 1", len(ownerKeys))
	}
	if ownerKeys[0].CredentialID != exp.CredIDB64URL ||
		ownerKeys[0].Alg != exp.Alg ||
		ownerKeys[0].PublicKey != exp.PublicKeySEC1B64URL ||
		ownerKeys[0].Name != exp.Name {
		t.Fatalf("OwnerKey mismatch: got %+v", ownerKeys[0])
	}

	infos := s.Keys()
	if len(infos) != 1 || infos[0].ID != exp.CredIDB64URL || infos[0].Added != exp.Added {
		t.Fatalf("KeyInfo mismatch: got %+v", infos)
	}

	// Verify sample WebAuthn assertion via FinishSignIn.
	challenge := mustHexBytes(t, expected.SampleAssertion.ChallengeHex)
	cred := PublicKeyCredential{
		ID:   expected.SampleAssertion.Assertion.CredentialID,
		Type: "public-key",
		Response: AuthenticatorAssertionResp{
			AuthenticatorData: expected.SampleAssertion.Assertion.AuthenticatorData,
			ClientDataJSON:    expected.SampleAssertion.Assertion.ClientDataJSON,
			Signature:         expected.SampleAssertion.Assertion.Signature,
		},
	}
	used, err := s.FinishSignIn(cred, &PasskeyAuthentication{
		Challenge: challenge,
		Origin:    expected.Origin,
		RPID:      expected.RPID,
	})
	if err != nil {
		t.Fatalf("FinishSignIn sample assertion: %v", err)
	}
	if used.ID != exp.CredIDB64URL {
		t.Fatalf("used.ID = %q, want %q", used.ID, exp.CredIDB64URL)
	}

	// Replaying the same sign_count (8) must be refused; advancing to 9 succeeds.
	if recErr := s.RecordAssertionUse(exp.CredIDB64URL, 8); !errors.Is(recErr, ErrSignCountReplay) {
		t.Fatalf("replayed sign_count err = %v, want ErrSignCountReplay", recErr)
	}
	if recErr := s.RecordAssertionUse(exp.CredIDB64URL, 9); recErr != nil {
		t.Fatalf("advancing sign_count failed: %v", recErr)
	}
	// Reload from disk and verify file remained mode 0600 and Rust-compatible.
	rawSaved, err := os.ReadFile(path) // #nosec G304 -- test tempdir file
	if err != nil {
		t.Fatalf("read saved passkeys.json: %v", err)
	}
	if _, parseErr := mcrypto.ParseWebAuthnRSStoreFile(rawSaved); parseErr != nil {
		t.Fatalf("saved passkeys.json broke webauthn-rs parity: %v", parseErr)
	}
}

func TestPasskeyEnrolSignInAnnounceAndRemoveRoundtrip(t *testing.T) {
	tmp := t.TempDir()
	origin := "https://hub.example.ts.net:7443"
	s, err := Open(origin, tmp)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Enrol first key (ES256 P-256).
	auth1 := newSyntheticP256Auth(t, s.RPID(), origin, []byte("cred-id-es256-0001"))
	_, regState1, err := s.StartEnrol()
	if err != nil {
		t.Fatalf("StartEnrol 1: %v", err)
	}
	resp1 := auth1.register(t, regState1.Challenge, webAuthnFlagUP|webAuthnFlagUV|webAuthnFlagAT)
	info1, err := s.FinishEnrol(resp1, regState1, "  My\x00Primary\nKey  ", "setup link")
	if err != nil {
		t.Fatalf("FinishEnrol 1: %v", err)
	}
	if info1.Name != "MyPrimaryKey" {
		t.Fatalf("sanitized name = %q, want MyPrimaryKey", info1.Name)
	}

	// Duplicate credential must be refused.
	_, regDup, err := s.StartEnrol()
	if err != nil {
		t.Fatalf("StartEnrol dup: %v", err)
	}
	if _, dupErr := s.FinishEnrol(auth1.register(t, regDup.Challenge, webAuthnFlagUP|webAuthnFlagUV|webAuthnFlagAT), regDup, "Dup", "signed in"); !errors.Is(dupErr, ErrDuplicateKey) {
		t.Fatalf("duplicate enrol err = %v, want ErrDuplicateKey", dupErr)
	}

	// Non-signing COSE key (RSA alg -257) must return ErrCantSign.
	rsaCOSE, err := cbor.Marshal(map[int64]any{1: int64(3), 3: int64(-257), -1: []byte{1, 2}, -2: []byte{3}})
	if err != nil {
		t.Fatalf("marshal rsa cose: %v", err)
	}
	_, regRSA, err := s.StartEnrol()
	if err != nil {
		t.Fatalf("StartEnrol rsa: %v", err)
	}
	rsaReg := makeRegistration(t, s.RPID(), origin, regRSA.Challenge, []byte("cred-rsa-0001"), rsaCOSE, webAuthnFlagUP|webAuthnFlagUV|webAuthnFlagAT, 0)
	if _, rsaErr := s.FinishEnrol(rsaReg, regRSA, "RSA Key", "signed in"); !errors.Is(rsaErr, ErrCantSign) {
		t.Fatalf("RSA key enrol err = %v, want ErrCantSign", rsaErr)
	}

	// Enrol second key (Ed25519).
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519: %v", err)
	}
	edCOSE, err := cbor.Marshal(map[int64]any{1: int64(1), 3: int64(-8), -1: int64(6), -2: []byte(edPub)})
	if err != nil {
		t.Fatalf("marshal ed25519 cose: %v", err)
	}
	edCredID := []byte("cred-id-ed25519-02")
	_, regState2, err := s.StartEnrol()
	if err != nil {
		t.Fatalf("StartEnrol 2: %v", err)
	}
	edReg := makeRegistration(t, s.RPID(), origin, regState2.Challenge, edCredID, edCOSE, webAuthnFlagUP|webAuthnFlagUV|webAuthnFlagAT, 0)
	info2, err := s.FinishEnrol(edReg, regState2, "   ", "signed in")
	if err != nil {
		t.Fatalf("FinishEnrol 2: %v", err)
	}
	if info2.Name != "Passkey 2" {
		t.Fatalf("default name = %q, want Passkey 2", info2.Name)
	}

	// TakeNewKeys on key 2's own sign-in does not announce key 2; on key 1's sign-in it announces key 2 once.
	noneNew, err := s.TakeNewKeys(info2.ID)
	if err != nil || len(noneNew) != 0 {
		t.Fatalf("TakeNewKeys(self) = (%v, %v), want empty", noneNew, err)
	}
	announced, err := s.TakeNewKeys(info1.ID)
	if err != nil || len(announced) != 1 || announced[0].ID != info2.ID {
		t.Fatalf("TakeNewKeys(other) = (%v, %v), want [key2]", announced, err)
	}
	again, err := s.TakeNewKeys(info1.ID)
	if err != nil || len(again) != 0 {
		t.Fatalf("second TakeNewKeys = (%v, %v), want empty", again, err)
	}

	// Sign in with key 1 (P-256) and key 2 (Ed25519).
	_, authState1, err := s.StartSignIn()
	if err != nil || authState1 == nil {
		t.Fatalf("StartSignIn 1: (%v, %v)", authState1, err)
	}
	used1, err := s.FinishSignIn(auth1.assertChallenge(t, authState1.Challenge, 1), authState1)
	if err != nil || used1.ID != info1.ID {
		t.Fatalf("FinishSignIn 1 = (%v, %v)", used1, err)
	}

	_, authState2, err := s.StartSignIn()
	if err != nil || authState2 == nil {
		t.Fatalf("StartSignIn 2: (%v, %v)", authState2, err)
	}
	clientData2, err := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   B64URL(authState2.Challenge),
		"origin":      origin,
		"crossOrigin": false,
	})
	if err != nil {
		t.Fatalf("marshal clientData2: %v", err)
	}
	rpHash := sha256.Sum256([]byte(s.RPID()))
	authData2 := make([]byte, 37)
	copy(authData2[:32], rpHash[:])
	authData2[32] = webAuthnFlagUP | webAuthnFlagUV
	clientHash2 := sha256.Sum256(clientData2)
	msg2 := append(append([]byte{}, authData2...), clientHash2[:]...)
	sig2 := ed25519.Sign(edPriv, msg2)
	used2, err := s.FinishSignIn(PublicKeyCredential{
		ID:   B64URL(edCredID),
		Type: "public-key",
		Response: AuthenticatorAssertionResp{
			AuthenticatorData: B64URL(authData2),
			ClientDataJSON:    B64URL(clientData2),
			Signature:         B64URL(sig2),
		},
	}, authState2)
	if err != nil || used2.ID != info2.ID {
		t.Fatalf("FinishSignIn 2 (Ed25519) = (%v, %v)", used2, err)
	}

	// Removing unknown key returns ErrUnknownKey; removing key 2 succeeds; removing last key returns ErrLastKey.
	if remErr := s.Remove("missing-id"); !errors.Is(remErr, ErrUnknownKey) {
		t.Fatalf("Remove unknown = %v, want ErrUnknownKey", remErr)
	}
	if remErr := s.Remove(info2.ID); remErr != nil {
		t.Fatalf("Remove key 2: %v", remErr)
	}
	if remErr := s.Remove(info1.ID); !errors.Is(remErr, ErrLastKey) {
		t.Fatalf("Remove last key = %v, want ErrLastKey", remErr)
	}

	// Reopen from disk and confirm persistence + 0600 permissions.
	sReloaded, err := Open(origin, tmp)
	if err != nil {
		t.Fatalf("reopen Signer: %v", err)
	}
	if len(sReloaded.OwnerKeys()) != 1 || sReloaded.OwnerKeys()[0].CredentialID != info1.ID {
		t.Fatalf("reloaded owner keys mismatch: %+v", sReloaded.OwnerKeys())
	}
}

func TestSetupLinksSingleUseHashOnlyAndConcurrency(t *testing.T) {
	tmp := t.TempDir()

	tok, err := IssueSetupLink(tmp, 15*time.Minute)
	if err != nil {
		t.Fatalf("IssueSetupLink: %v", err)
	}
	rawTok := tok.Expose()
	if !IsSetupLinkValid(tmp, rawTok) {
		t.Fatal("fresh setup link should be valid")
	}
	if !IsSetupLinkValid(tmp, rawTok) {
		t.Fatal("checking validity must not consume the link")
	}

	// Verify only SHA-256 hash is stored at mode 0600.
	filePath := filepath.Join(tmp, SetupLinksFile)
	content, err := os.ReadFile(filePath) // #nosec G304 -- test tempdir file
	if err != nil {
		t.Fatalf("read setup-links.json: %v", err)
	}
	if strings.Contains(string(content), rawTok) {
		t.Fatal("raw setup token leaked into setup-links.json")
	}
	fi, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("stat setup-links.json: %v", err)
	}
	if mode := fi.Mode().Perm(); mode != 0o600 {
		t.Fatalf("setup-links.json mode = %04o, want 0600", mode)
	}

	ok, err := RedeemSetupLink(tmp, rawTok)
	if err != nil || !ok {
		t.Fatalf("first RedeemSetupLink = (%v, %v), want (true, nil)", ok, err)
	}
	ok2, err := RedeemSetupLink(tmp, rawTok)
	if err != nil || ok2 {
		t.Fatalf("second RedeemSetupLink = (%v, %v), want (false, nil)", ok2, err)
	}
	if IsSetupLinkValid(tmp, rawTok) {
		t.Fatal("redeemed link should no longer be valid")
	}

	// Expired and bogus links fail.
	expired, err := IssueSetupLink(tmp, 0)
	if err != nil {
		t.Fatalf("IssueSetupLink(0): %v", err)
	}
	if IsSetupLinkValid(tmp, expired.Expose()) {
		t.Fatal("zero-TTL link should not be valid")
	}
	if ok, err := RedeemSetupLink(tmp, expired.Expose()); err != nil || ok {
		t.Fatalf("redeem expired = (%v, %v), want (false, nil)", ok, err)
	}
	if IsSetupLinkValid(tmp, "../../etc/passwd") || IsSetupLinkValid(tmp, strings.Repeat("a", 64)) {
		t.Fatal("bogus setup tokens should not be valid")
	}

	// Concurrent double-redeem: exactly 1 winner every round.
	for round := range 25 {
		raceTok, issueErr := IssueSetupLink(tmp, 15*time.Minute)
		if issueErr != nil {
			t.Fatalf("round %d IssueSetupLink: %v", round, issueErr)
		}
		var start sync.WaitGroup
		start.Add(1)
		var wg sync.WaitGroup
		var wins atomic.Int32
		for range 2 {
			wg.Add(1)
			go func(tokenStr string) {
				defer wg.Done()
				start.Wait()
				won, rErr := RedeemSetupLink(tmp, tokenStr)
				if rErr != nil {
					t.Errorf("RedeemSetupLink error: %v", rErr)
					return
				}
				if won {
					wins.Add(1)
				}
			}(raceTok.Expose())
		}
		start.Done()
		wg.Wait()
		if got := wins.Load(); got != 1 {
			t.Fatalf("round %d: concurrent redeem wins = %d, want 1", round, got)
		}
	}
}

func TestPairingCodesNormalizationRateLimitAndVoidAfter(t *testing.T) {
	tmp := t.TempDir()

	code, err := IssuePairingCode(tmp, 15*time.Minute)
	if err != nil {
		t.Fatalf("IssuePairingCode: %v", err)
	}
	raw := code.Expose()
	if len(raw) != 11 || raw[4] != '-' {
		t.Fatalf("unexpected pairing code format %q", raw)
	}
	if _, ok := NormalizePairingCode("K7QF-9XMR2"); ok {
		t.Fatal("9-char code should be rejected")
	}
	if norm, ok := NormalizePairingCode("k7qf-9xmr2d"); !ok || norm != "K7QF9XMR2D" {
		t.Fatalf("NormalizePairingCode lowercase = (%q, %v)", norm, ok)
	}
	if norm, ok := NormalizePairingCode("O0IL 9XMR2D"); !ok || norm != "00119XMR2D" {
		t.Fatalf("NormalizePairingCode look-alikes = (%q, %v)", norm, ok)
	}
	if _, ok := NormalizePairingCode("UUUUUUUUUU"); ok {
		t.Fatal("U is not in Crockford base32")
	}

	// Redeem using lowercase without hyphen succeeds once.
	loose := strings.ToLower(strings.ReplaceAll(raw, "-", " "))
	out, err := RedeemPairingCode(tmp, loose)
	if err != nil || out != PairingPaired {
		t.Fatalf("RedeemPairingCode(loose) = (%v, %v), want PairingPaired", out, err)
	}
	out2, err := RedeemPairingCode(tmp, raw)
	if err != nil || out2 != PairingWrong {
		t.Fatalf("second redeem = (%v, %v), want PairingWrong", out2, err)
	}

	// Rate limit (5 failures/minute -> PairingTooMany even for a valid code).
	tmpRL := t.TempDir()
	now := uint64(1_700_000_000)
	valid, err := issuePairingCodeAt(tmpRL, 15*time.Minute, now)
	if err != nil {
		t.Fatalf("issuePairingCodeAt: %v", err)
	}
	for i := range PairingFailuresPerMinute {
		res, rErr := redeemPairingCodeAt(tmpRL, "0000-000000", now)
		if rErr != nil || res != PairingWrong {
			t.Fatalf("failure %d = (%v, %v), want PairingWrong", i, res, rErr)
		}
	}
	// Even the real code is blocked by PairingTooMany within the 60s window.
	blocked, err := redeemPairingCodeAt(tmpRL, valid.Expose(), now+10)
	if err != nil || blocked != PairingTooMany {
		t.Fatalf("rate-limited valid code = (%v, %v), want PairingTooMany", blocked, err)
	}

	// Void-after-20 failures across rolling windows voids outstanding codes.
	for i := PairingFailuresPerMinute; i < int(PairingVoidAfter); i++ {
		now += 61 // advance past rolling-minute window
		if _, rErr := redeemPairingCodeAt(tmpRL, "0000-000000", now); rErr != nil {
			t.Fatalf("failure %d: %v", i, rErr)
		}
	}
	now += 61
	afterVoid, err := redeemPairingCodeAt(tmpRL, valid.Expose(), now)
	if err != nil || afterVoid != PairingWrong {
		t.Fatalf("valid code after 20 failures = (%v, %v), want PairingWrong (voided)", afterVoid, err)
	}
}

func TestDelegationLifecycleHybridSignVerifyAndReload(t *testing.T) {
	tmp := t.TempDir()
	origin := "https://hub.example.ts.net:7443"
	now := uint64(1_700_000_100)

	passkeys, err := Open(origin, tmp)
	if err != nil {
		t.Fatalf("Open passkeys: %v", err)
	}
	passkeys.clock = func() uint64 { return now }

	auth := newSyntheticP256Auth(t, passkeys.RPID(), origin, []byte("owner-passkey-0001"))
	_, regState, err := passkeys.StartEnrol()
	if err != nil {
		t.Fatalf("StartEnrol: %v", err)
	}
	if _, enrolErr := passkeys.FinishEnrol(auth.register(t, regState.Challenge, webAuthnFlagUP|webAuthnFlagUV|webAuthnFlagAT), regState, "Primary", "setup link"); enrolErr != nil {
		t.Fatalf("FinishEnrol: %v", enrolErr)
	}

	store, err := openDelegationStoreAt(tmp, now)
	if err != nil {
		t.Fatalf("OpenDelegationStore: %v", err)
	}
	defer store.Close()
	store.clock = func() uint64 { return now }

	if store.IsActive(now) || !store.WantsActivation(now) {
		t.Fatalf("initial store status unexpected: active=%v wants=%v", store.IsActive(now), store.WantsActivation(now))
	}

	// Start and finish hybrid Ed25519 + ML-DSA-87 delegation ceremony (no expiry).
	id, challenge, exp, err := store.StartCeremony(origin, "session-secret-1", now, nil)
	if err != nil {
		t.Fatalf("StartCeremony: %v", err)
	}
	if exp != nil {
		t.Fatalf("expected never-expiring delegation, got %v", *exp)
	}
	assertion := auth.assertion(t, challenge[:], 1)
	res, err := store.FinishCeremony(id, "session-secret-1", assertion, origin, passkeys, now, false)
	if err != nil || !res.Activated {
		t.Fatalf("FinishCeremony = (%+v, %v), want Activated=true", res, err)
	}

	st := store.Status(now)
	if !st.Active || !st.NeverExpires || !st.PostQuantum || st.Paused {
		t.Fatalf("unexpected status after activation: %+v", st)
	}

	// Verify delegation.json is mode 0600.
	delPath := filepath.Join(tmp, DelegationFile)
	fi, err := os.Stat(delPath)
	if err != nil {
		t.Fatalf("stat delegation.json: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("delegation.json mode = %04o, want 0600", fi.Mode().Perm())
	}

	// Build a manifest pinning a real git repo via PinGitSource, sign & verify.
	repoDir := filepath.Join(tmp, "knowledge")
	if _, initErr := mgit.InitStarter(repoDir); initErr != nil {
		t.Fatalf("InitStarter: %v", initErr)
	}
	src, err := PinGitSource(repoDir, mcrypto.SourceID{Kind: "knowledge"})
	if err != nil {
		t.Fatalf("PinGitSource: %v", err)
	}

	manifest := mcrypto.Manifest{
		Format:    mcrypto.ReleaseFormat,
		Number:    1,
		Created:   now,
		Hub:       origin,
		Sources:   []mcrypto.Source{src},
		OwnerKeys: passkeys.OwnerKeys(),
	}
	signed, err := store.SignRelease(manifest, now)
	if err != nil {
		t.Fatalf("SignRelease: %v", err)
	}
	verified, err := VerifyReleaseAt(signed, origin, passkeys.OwnerKeys(), nil, now, store.RevokedBefore())
	if err != nil {
		t.Fatalf("VerifyReleaseAt: %v", err)
	}
	if verified.TrustLevel().Kind != mcrypto.TrustKindDelegated || verified.Number() != 1 {
		t.Fatalf("unexpected verified release: %+v", verified.TrustLevel())
	}

	// Reload store from disk and sign release #2.
	reloaded, err := openDelegationStoreAt(tmp, now+10)
	if err != nil {
		t.Fatalf("reopen DelegationStore: %v", err)
	}
	defer reloaded.Close()
	reloaded.clock = func() uint64 { return now + 10 }
	if !reloaded.Status(now + 10).PostQuantum {
		t.Fatal("reloaded delegation lost post-quantum hybrid key")
	}
	manifest.Number = 2
	manifest.Created = now + 10
	signed2, err := reloaded.SignRelease(manifest, now+10)
	if err != nil {
		t.Fatalf("SignRelease #2: %v", err)
	}
	last := uint64(1)
	if _, verErr := VerifyReleaseAt(signed2, origin, passkeys.OwnerKeys(), &last, now+10, reloaded.RevokedBefore()); verErr != nil {
		t.Fatalf("VerifyReleaseAt #2: %v", verErr)
	}

	// Pause sync revokes active key, advances RevokedBefore, and blocks sign-in reactivation unless resume=true.
	if pauseErr := reloaded.Pause(); pauseErr != nil {
		t.Fatalf("Pause: %v", pauseErr)
	}
	if reloaded.IsActive(now+10) || !reloaded.IsPaused() || reloaded.WantsActivation(now+10) {
		t.Fatal("expected paused inactive state after Pause")
	}
	if reloaded.RevokedBefore() == nil || *reloaded.RevokedBefore() <= now {
		t.Fatalf("RevokedBefore did not advance: %v", reloaded.RevokedBefore())
	}
	if _, statErr := os.Stat(delPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("delegation.json should be removed on Pause, got err=%v", statErr)
	}
	// Earlier release #2 is now rejected under the new revocation epoch.
	if _, verErr := VerifyReleaseAt(signed2, origin, passkeys.OwnerKeys(), &last, now+10, reloaded.RevokedBefore()); !errors.Is(verErr, mcrypto.ErrDelegationRevoked) {
		t.Fatalf("old delegation under new revoked_before err = %v, want ErrDelegationRevoked", verErr)
	}

	// Sign-in ceremony with resume=false keeps sync paused; resume=true reactivates.
	now += 20
	id2, chal2, _, err := reloaded.StartSignInCeremony(origin, "signin-sess", now, nil)
	if err != nil {
		t.Fatalf("StartSignInCeremony: %v", err)
	}
	resPaused, err := reloaded.FinishCeremony(id2, "signin-sess", auth.assertion(t, chal2[:], 2), origin, passkeys, now, false)
	if err != nil || resPaused.Activated {
		t.Fatalf("expected StillPaused when resume=false, got (%+v, %v)", resPaused, err)
	}

	id3, chal3, _, err := reloaded.StartCeremony(origin, "resume-sess", now, nil)
	if err != nil {
		t.Fatalf("StartCeremony resume: %v", err)
	}
	resResume, err := reloaded.FinishCeremony(id3, "resume-sess", auth.assertion(t, chal3[:], 3), origin, passkeys, now, true)
	if err != nil || !resResume.Activated || reloaded.IsPaused() {
		t.Fatalf("resume failed: (%+v, %v, paused=%v)", resResume, err, reloaded.IsPaused())
	}
}

func TestReleasesGoldenVectorByteForByteParity(t *testing.T) {
	raw := readParityFile(t, "releases.json")

	var fixture struct {
		SchemaVersion uint32 `json:"schema_version"`
		SyntheticOnly bool   `json:"synthetic_only"`
		Hub           string `json:"hub"`
		Origin        string `json:"origin"`
		RPID          string `json:"rp_id"`
		Now           uint64 `json:"now"`
		OwnerES256    struct {
			OwnerKey           mcrypto.OwnerKey      `json:"owner_key"`
			SignedRelease      mcrypto.SignedRelease `json:"signed_release"`
			HighSSignedRelease mcrypto.SignedRelease `json:"high_s_signed_release"`
		} `json:"owner_es256"`
		Hybrid struct {
			Ed25519SeedHex      string                   `json:"ed25519_seed_hex"`
			MLDSA87SeedHex      string                   `json:"ml_dsa_87_seed_hex"`
			HybridPublicKeyB64  string                   `json:"hybrid_public_key_b64url"`
			HybridPublicKeyLen  int                      `json:"hybrid_public_key_len"`
			DelegationJSONUTF8  string                   `json:"delegation_json_utf8"`
			DelegationChallenge string                   `json:"delegation_challenge_hex"`
			SignedDelegation    mcrypto.SignedDelegation `json:"signed_delegation"`
			Manifest            mcrypto.Manifest         `json:"manifest"`
			ManifestB64URL      string                   `json:"manifest_b64url"`
			HybridSignatureB64  string                   `json:"hybrid_signature_b64url"`
			HybridSignatureLen  int                      `json:"hybrid_signature_len"`
			SignedRelease       mcrypto.SignedRelease    `json:"signed_release"`
		} `json:"hybrid_ed25519_mldsa87"`
		Legacy struct {
			Ed25519SeedHex   string                   `json:"ed25519_seed_hex"`
			Ed25519PubB64    string                   `json:"ed25519_public_key_b64url"`
			SignedDelegation mcrypto.SignedDelegation `json:"signed_delegation"`
			Manifest         mcrypto.Manifest         `json:"manifest"`
			ManifestB64URL   string                   `json:"manifest_b64url"`
			Ed25519SigB64    string                   `json:"ed25519_signature_b64url"`
			SignedRelease    mcrypto.SignedRelease    `json:"signed_release"`
		} `json:"classical_ed25519_legacy"`
		NegativeCases struct {
			HybridWrongContext struct {
				SignedRelease mcrypto.SignedRelease `json:"signed_release"`
			} `json:"hybrid_wrong_context"`
			HybridFlippedEd25519 struct {
				SignedRelease mcrypto.SignedRelease `json:"signed_release"`
			} `json:"hybrid_flipped_ed25519_bit"`
			HybridFlippedMLDSA87 struct {
				SignedRelease mcrypto.SignedRelease `json:"signed_release"`
			} `json:"hybrid_flipped_mldsa87_bit"`
			ExpiredDelegation struct {
				Now           uint64                `json:"now"`
				SignedRelease mcrypto.SignedRelease `json:"signed_release"`
			} `json:"expired_delegation"`
			RevokedDelegation struct {
				Now                  uint64                `json:"now"`
				DelegationsNotBefore uint64                `json:"delegations_not_before"`
				SignedRelease        mcrypto.SignedRelease `json:"signed_release"`
			} `json:"revoked_delegation"`
			DelegatedKeyChange struct {
				Now           uint64                `json:"now"`
				SignedRelease mcrypto.SignedRelease `json:"signed_release"`
			} `json:"delegated_key_change"`
			COSEDuplicateKeyHex  string `json:"cose_duplicate_key_hex"`
			COSETrailingBytesHex string `json:"cose_trailing_bytes_hex"`
		} `json:"negative_cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse releases.json: %v", err)
	}

	keys := []mcrypto.OwnerKey{fixture.OwnerES256.OwnerKey}

	// 1. Owner ES256 (low-S and high-S).
	if _, err := VerifyRelease(fixture.OwnerES256.SignedRelease, keys, fixture.Origin, fixture.RPID); err != nil {
		t.Fatalf("VerifyRelease owner_es256: %v", err)
	}
	if _, err := VerifyRelease(fixture.OwnerES256.HighSSignedRelease, keys, fixture.Origin, fixture.RPID); err != nil {
		t.Fatalf("VerifyRelease high_s: %v", err)
	}

	// 2. Hybrid Ed25519 + ML-DSA-87 deterministic signing matches Rust byte-for-byte!
	edSeed := mustHexBytes(t, fixture.Hybrid.Ed25519SeedHex)
	pqSeed := mustHexBytes(t, fixture.Hybrid.MLDSA87SeedHex)
	kp, err := HybridKeypairFromSeeds(edSeed, pqSeed)
	if err != nil {
		t.Fatalf("HybridKeypairFromSeeds: %v", err)
	}
	defer kp.Zero()

	if len(kp.PublicKeyBytes()) != fixture.Hybrid.HybridPublicKeyLen {
		t.Fatalf("hybrid pub len = %d, want %d", len(kp.PublicKeyBytes()), fixture.Hybrid.HybridPublicKeyLen)
	}
	if kp.PublicKeyB64URL() != fixture.Hybrid.HybridPublicKeyB64 {
		t.Fatalf("hybrid public key mismatch")
	}

	gotSigned, err := SignDelegatedReleaseDeterministic(fixture.Hybrid.Manifest, fixture.Hybrid.SignedDelegation, kp)
	if err != nil {
		t.Fatalf("SignDelegatedReleaseDeterministic: %v", err)
	}
	if gotSigned.Manifest != fixture.Hybrid.ManifestB64URL {
		t.Fatalf("manifest base64url mismatch:\ngot:  %s\nwant: %s", gotSigned.Manifest, fixture.Hybrid.ManifestB64URL)
	}
	if gotSigned.Delegated == nil || gotSigned.Delegated.Signature != fixture.Hybrid.HybridSignatureB64 {
		t.Fatalf("hybrid signature byte-for-byte mismatch vs Rust golden vector")
	}
	if _, verErr := VerifyReleaseAt(gotSigned, fixture.Hub, keys, nil, fixture.Now, nil); verErr != nil {
		t.Fatalf("VerifyReleaseAt hybrid: %v", verErr)
	}

	// Also prove DelegationStore loads a Rust-format hybrid delegation.json and produces the exact same bytes!
	tmp := t.TempDir()
	pqB64 := B64URL(pqSeed)
	diskDoc := storedDelegationJSON{
		Delegation:  fixture.Hybrid.SignedDelegation,
		SecretKey:   B64URL(edSeed),
		PQSecretKey: &pqB64,
		IssuedAt:    fixture.Now - 10,
	}
	diskBytes, err := mcrypto.MarshalCanonicalJSON(diskDoc)
	if err != nil {
		t.Fatalf("marshal diskDoc: %v", err)
	}
	if writeErr := os.WriteFile(filepath.Join(tmp, DelegationFile), diskBytes, 0o600); writeErr != nil {
		t.Fatalf("write delegation.json: %v", writeErr)
	}
	store, err := openDelegationStoreAt(tmp, fixture.Now)
	if err != nil {
		t.Fatalf("openDelegationStoreAt hybrid: %v", err)
	}
	defer store.Close()
	fromStore, err := store.SignRelease(fixture.Hybrid.Manifest, fixture.Now)
	if err != nil {
		t.Fatalf("store.SignRelease hybrid: %v", err)
	}
	if fromStore.Delegated == nil || fromStore.Delegated.Signature != fixture.Hybrid.HybridSignatureB64 {
		t.Fatal("DelegationStore hybrid signature does not match Rust golden vector byte-for-byte")
	}

	// 3. Legacy classical Ed25519 delegation parity (both direct and via DelegationStore on disk).
	legSeed := mustHexBytes(t, fixture.Legacy.Ed25519SeedHex)
	legKP, err := LegacyKeypairFromSeed(legSeed)
	if err != nil {
		t.Fatalf("LegacyKeypairFromSeed: %v", err)
	}
	defer legKP.Zero()
	if legKP.PublicKeyB64URL() != fixture.Legacy.Ed25519PubB64 {
		t.Fatal("legacy ed25519 public key mismatch")
	}
	legSigned, err := SignDelegatedReleaseLegacy(fixture.Legacy.Manifest, fixture.Legacy.SignedDelegation, legKP)
	if err != nil {
		t.Fatalf("SignDelegatedReleaseLegacy: %v", err)
	}
	if legSigned.Delegated == nil || legSigned.Delegated.Signature != fixture.Legacy.Ed25519SigB64 {
		t.Fatal("legacy Ed25519 signature mismatch vs Rust golden vector")
	}
	if _, verErr := VerifyReleaseAt(legSigned, fixture.Hub, keys, nil, fixture.Now, nil); verErr != nil {
		t.Fatalf("VerifyReleaseAt legacy: %v", verErr)
	}

	tmpLeg := t.TempDir()
	legDisk := storedDelegationJSON{
		Delegation: fixture.Legacy.SignedDelegation,
		SecretKey:  B64URL(legSeed),
		IssuedAt:   fixture.Now - 10,
	}
	legDiskBytes, err := mcrypto.MarshalCanonicalJSON(legDisk)
	if err != nil {
		t.Fatalf("marshal legDisk: %v", err)
	}
	if writeErr := os.WriteFile(filepath.Join(tmpLeg, DelegationFile), legDiskBytes, 0o600); writeErr != nil {
		t.Fatalf("write legacy delegation.json: %v", writeErr)
	}
	legStore, err := openDelegationStoreAt(tmpLeg, fixture.Now)
	if err != nil {
		t.Fatalf("openDelegationStoreAt legacy: %v", err)
	}
	defer legStore.Close()
	if legStore.Status(fixture.Now).PostQuantum {
		t.Fatal("legacy delegation should report PostQuantum=false")
	}
	legFromStore, err := legStore.SignRelease(fixture.Legacy.Manifest, fixture.Now)
	if err != nil {
		t.Fatalf("legStore.SignRelease: %v", err)
	}
	if legFromStore.Delegated == nil || legFromStore.Delegated.Signature != fixture.Legacy.Ed25519SigB64 {
		t.Fatal("DelegationStore legacy signature mismatch vs Rust golden vector")
	}

	// 4. Negative cases must all be rejected with exact expected errors.
	if _, err := VerifyReleaseAt(fixture.NegativeCases.HybridWrongContext.SignedRelease, fixture.Hub, keys, nil, fixture.Now, nil); !errors.Is(err, mcrypto.ErrBadSignature) {
		t.Fatalf("hybrid_wrong_context err = %v, want ErrBadSignature", err)
	}
	if _, err := VerifyReleaseAt(fixture.NegativeCases.HybridFlippedEd25519.SignedRelease, fixture.Hub, keys, nil, fixture.Now, nil); !errors.Is(err, mcrypto.ErrBadSignature) {
		t.Fatalf("hybrid_flipped_ed25519 err = %v, want ErrBadSignature", err)
	}
	if _, err := VerifyReleaseAt(fixture.NegativeCases.HybridFlippedMLDSA87.SignedRelease, fixture.Hub, keys, nil, fixture.Now, nil); !errors.Is(err, mcrypto.ErrBadSignature) {
		t.Fatalf("hybrid_flipped_mldsa87 err = %v, want ErrBadSignature", err)
	}
	if _, err := VerifyReleaseAt(fixture.NegativeCases.ExpiredDelegation.SignedRelease, fixture.Hub, keys, nil, fixture.NegativeCases.ExpiredDelegation.Now, nil); !errors.Is(err, mcrypto.ErrDelegationExpired) {
		t.Fatalf("expired_delegation err = %v, want ErrDelegationExpired", err)
	}
	rb := fixture.NegativeCases.RevokedDelegation.DelegationsNotBefore
	if _, err := VerifyReleaseAt(fixture.NegativeCases.RevokedDelegation.SignedRelease, fixture.Hub, keys, nil, fixture.NegativeCases.RevokedDelegation.Now, &rb); !errors.Is(err, mcrypto.ErrDelegationRevoked) {
		t.Fatalf("revoked_delegation err = %v, want ErrDelegationRevoked", err)
	}
	if _, err := VerifyReleaseAt(fixture.NegativeCases.DelegatedKeyChange.SignedRelease, fixture.Hub, keys, nil, fixture.NegativeCases.DelegatedKeyChange.Now, nil); !errors.Is(err, mcrypto.ErrDelegatedKeyChange) {
		t.Fatalf("delegated_key_change err = %v, want ErrDelegatedKeyChange", err)
	}
	if _, _, err := mcrypto.ParseCOSEKey(mustHexBytes(t, fixture.NegativeCases.COSEDuplicateKeyHex)); err == nil {
		t.Fatal("cose_duplicate_key_hex should fail")
	}
	if _, _, err := mcrypto.ParseCOSEKey(mustHexBytes(t, fixture.NegativeCases.COSETrailingBytesHex)); err == nil {
		t.Fatal("cose_trailing_bytes_hex should fail")
	}
}

func TestSymlinkAndLoosePermissionRefusal(t *testing.T) {
	tmp := t.TempDir()

	// 1. Loose permissions (0644) on passkeys.json refused.
	pkPath := filepath.Join(tmp, PasskeysFile)
	if err := os.WriteFile(pkPath, readParityFile(t, "passkeys_store.json"), 0o644); err != nil { // #nosec G306 -- intentional insecure mode test
		t.Fatalf("write loose passkeys.json: %v", err)
	}
	if _, err := Open("https://hub.example.ts.net:7443", tmp); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("Open with 0644 passkeys.json err = %v, want ErrInsecurePermissions", err)
	}

	// 2. Symlinked passkeys.json refused.
	realTarget := filepath.Join(tmp, "real-passkeys.json")
	if err := os.WriteFile(realTarget, readParityFile(t, "passkeys_store.json"), 0o600); err != nil {
		t.Fatalf("write real target: %v", err)
	}
	if err := os.Remove(pkPath); err != nil {
		t.Fatalf("remove pkPath: %v", err)
	}
	if err := os.Symlink(realTarget, pkPath); err != nil {
		t.Fatalf("symlink passkeys.json: %v", err)
	}
	if _, err := Open("https://hub.example.ts.net:7443", tmp); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("Open with symlink passkeys.json err = %v, want safefs.ErrSymlink", err)
	}

	// 3. Symlinked stateDir refused for Open, IssueSetupLink, and OpenDelegationStore.
	realState := filepath.Join(tmp, "real-state")
	if err := os.Mkdir(realState, 0o700); err != nil {
		t.Fatalf("mkdir real-state: %v", err)
	}
	linkState := filepath.Join(tmp, "link-state")
	if err := os.Symlink(realState, linkState); err != nil {
		t.Fatalf("symlink state: %v", err)
	}
	if _, err := Open("https://hub.example.ts.net:7443", linkState); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("Open symlink stateDir err = %v, want safefs.ErrSymlink", err)
	}
	if _, err := IssueSetupLink(linkState, time.Minute); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("IssueSetupLink symlink stateDir err = %v, want safefs.ErrSymlink", err)
	}
	if _, err := OpenDelegationStore(linkState); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("OpenDelegationStore symlink stateDir err = %v, want safefs.ErrSymlink", err)
	}

	// 4. Loose permissions (0640) on delegation.json refused.
	delDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(delDir, DelegationFile), []byte("{}"), 0o640); err != nil { // #nosec G306 -- intentional insecure mode test
		t.Fatalf("write 0640 delegation.json: %v", err)
	}
	if _, err := OpenDelegationStore(delDir); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("OpenDelegationStore 0640 err = %v, want ErrInsecurePermissions", err)
	}
}

func TestSecretRedactionValueReceiversAndZeroing(t *testing.T) {
	// Compile-time value-receiver checks.
	var _ fmt.Stringer = SecretToken{}
	var _ fmt.GoStringer = SecretToken{}
	var _ json.Marshaler = SecretToken{}
	var _ encoding.TextMarshaler = SecretToken{}

	var _ fmt.Stringer = HybridKeypair{}
	var _ fmt.GoStringer = HybridKeypair{}
	var _ json.Marshaler = HybridKeypair{}
	var _ encoding.TextMarshaler = HybridKeypair{}

	var _ fmt.Stringer = LegacyKeypair{}
	var _ fmt.GoStringer = LegacyKeypair{}
	var _ json.Marshaler = LegacyKeypair{}
	var _ encoding.TextMarshaler = LegacyKeypair{}

	const canary = "canary-secret-token-value-987654321"
	tok := NewSecretToken(canary)
	for _, formatted := range []string{
		fmt.Sprintf("%v", tok),
		fmt.Sprintf("%+v", tok),
		fmt.Sprintf("%#v", tok),
		fmt.Sprintf("%v", &tok),
		fmt.Sprintf("%#v", &tok),
	} {
		if strings.Contains(formatted, canary) {
			t.Fatalf("SecretToken leaked canary in formatted output: %q", formatted)
		}
	}
	if _, err := json.Marshal(tok); !errors.Is(err, ErrSecretSerialization) {
		t.Fatalf("json.Marshal(SecretToken val) = %v, want ErrSecretSerialization", err)
	}
	if _, err := json.Marshal(&tok); !errors.Is(err, ErrSecretSerialization) {
		t.Fatalf("json.Marshal(SecretToken ptr) = %v, want ErrSecretSerialization", err)
	}
	if _, err := tok.MarshalText(); !errors.Is(err, ErrSecretSerialization) {
		t.Fatalf("MarshalText(SecretToken) = %v, want ErrSecretSerialization", err)
	}
	tok.Zero()
	if tok.Len() != 0 || tok.Expose() != "" {
		t.Fatalf("SecretToken not cleared after Zero()")
	}

	kp, err := GenerateHybridKeypair()
	if err != nil {
		t.Fatalf("GenerateHybridKeypair: %v", err)
	}
	edBacking := kp.edSeed.Bytes()
	pqBacking := kp.pqSeed.Bytes()
	if got := fmt.Sprintf("%v %+v %#v", *kp, *kp, *kp); got != "<redacted> <redacted> signer.HybridKeypair(<redacted>)" {
		t.Fatalf("HybridKeypair value formatting = %q", got)
	}
	if _, mErr := json.Marshal(*kp); !errors.Is(mErr, ErrSecretSerialization) {
		t.Fatalf("json.Marshal(HybridKeypair val) = %v, want ErrSecretSerialization", mErr)
	}
	if _, mErr := (*kp).MarshalText(); !errors.Is(mErr, ErrSecretSerialization) {
		t.Fatalf("MarshalText(HybridKeypair val) = %v, want ErrSecretSerialization", mErr)
	}
	kp.Zero()
	if !bytes.Equal(edBacking, make([]byte, len(edBacking))) {
		t.Fatal("HybridKeypair edSeed not zeroed")
	}
	if !bytes.Equal(pqBacking, make([]byte, len(pqBacking))) {
		t.Fatal("HybridKeypair pqSeed not zeroed")
	}

	legSeed := make([]byte, 32)
	for i := range legSeed {
		legSeed[i] = byte(i + 1)
	}
	leg, err := LegacyKeypairFromSeed(legSeed)
	if err != nil {
		t.Fatalf("LegacyKeypairFromSeed: %v", err)
	}
	legBacking := leg.seed.Bytes()
	if got := fmt.Sprintf("%v %#v", *leg, *leg); got != "<redacted> signer.LegacyKeypair(<redacted>)" {
		t.Fatalf("LegacyKeypair value formatting = %q", got)
	}
	if _, err := json.Marshal(*leg); !errors.Is(err, ErrSecretSerialization) {
		t.Fatalf("json.Marshal(LegacyKeypair val) = %v, want ErrSecretSerialization", err)
	}
	leg.Zero()
	if !bytes.Equal(legBacking, make([]byte, len(legBacking))) {
		t.Fatal("LegacyKeypair seed not zeroed")
	}
}

func TestCorruptDelegationRevokedFailsClosed(t *testing.T) {
	tmp := t.TempDir()
	revPath := filepath.Join(tmp, DelegationRevokedFile)
	if err := os.WriteFile(revPath, []byte("{corrupt-json"), 0o600); err != nil {
		t.Fatalf("write corrupt %s: %v", DelegationRevokedFile, err)
	}
	if _, err := OpenDelegationStore(tmp); !errors.Is(err, ErrStore) {
		t.Fatalf("OpenDelegationStore with corrupt %s err = %v, want ErrStore", DelegationRevokedFile, err)
	}
}
