package webauth

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

type passkeysExpectedFixture struct {
	SchemaVersion int    `json:"schema_version"`
	SyntheticOnly bool   `json:"synthetic_only"`
	Origin        string `json:"origin"`
	RPID          string `json:"rp_id"`
	UserID        string `json:"user_id"`
	Keys          []struct {
		CredIDB64URL     string  `json:"cred_id_b64url"`
		CredIDHex        string  `json:"cred_id_hex"`
		Name             string  `json:"name"`
		Alg              string  `json:"alg"`
		PublicKeySEC1B64 string  `json:"public_key_sec1_b64url"`
		PublicKeySEC1Hex string  `json:"public_key_sec1_hex"`
		SignCount        uint32  `json:"sign_count"`
		Added            uint64  `json:"added"`
		LastUsed         *uint64 `json:"last_used"`
		AddedBy          *string `json:"added_by"`
		Announced        bool    `json:"announced"`
	} `json:"keys"`
	SampleAssertion struct {
		ChallengeHex string            `json:"challenge_hex"`
		Assertion    mcrypto.Assertion `json:"assertion"`
	} `json:"sample_assertion"`
}

func TestPasskeyStoreZeroReenrollmentParityFixture(t *testing.T) {
	storeBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "go-parity", "passkeys_store.json"))
	if err != nil {
		t.Fatalf("read passkeys_store.json: %v", err)
	}
	expBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "go-parity", "passkeys_expected.json"))
	if err != nil {
		t.Fatalf("read passkeys_expected.json: %v", err)
	}
	var exp passkeysExpectedFixture
	if uErr := json.Unmarshal(expBytes, &exp); uErr != nil {
		t.Fatalf("unmarshal passkeys_expected.json: %v", uErr)
	}

	has, err := StoreHasKeys(storeBytes)
	if err != nil || !has {
		t.Fatalf("StoreHasKeys = (%v, %v), want (true, nil)", has, err)
	}

	stateDir := t.TempDir()
	storePath := filepath.Join(stateDir, "passkeys.json")
	if wErr := os.WriteFile(storePath, storeBytes, 0o600); wErr != nil { // #nosec G703 -- temp test dir path
		t.Fatalf("write fixture store: %v", wErr)
	}

	store, err := OpenPasskeyStore(exp.Origin, stateDir)
	if err != nil {
		t.Fatalf("OpenPasskeyStore: %v", err)
	}
	if store.UserID() != exp.UserID {
		t.Fatalf("UserID = %q, want %q", store.UserID(), exp.UserID)
	}
	if store.RPID() != exp.RPID {
		t.Fatalf("RPID = %q, want %q", store.RPID(), exp.RPID)
	}
	if !store.HasKeys() {
		t.Fatal("expected HasKeys() == true")
	}

	keys := store.Keys()
	if len(keys) != 1 || keys[0].ID != exp.Keys[0].CredIDB64URL || keys[0].Name != exp.Keys[0].Name || keys[0].SignCount != 7 {
		t.Fatalf("Keys() mismatch: %+v", keys)
	}
	ownerKeys := store.OwnerKeys()
	if len(ownerKeys) != 1 ||
		ownerKeys[0].CredentialID != exp.Keys[0].CredIDB64URL ||
		ownerKeys[0].Alg != exp.Keys[0].Alg ||
		ownerKeys[0].PublicKey != exp.Keys[0].PublicKeySEC1B64 {
		t.Fatalf("OwnerKeys() mismatch: %+v", ownerKeys)
	}

	chal, err := hex.DecodeString(exp.SampleAssertion.ChallengeHex)
	if err != nil {
		t.Fatalf("decode challenge hex: %v", err)
	}
	used, err := store.VerifyAndRecordAssertion(exp.SampleAssertion.Assertion, chal)
	if err != nil {
		t.Fatalf("VerifyAndRecordAssertion: %v", err)
	}
	if used.SignCount != 8 {
		t.Fatalf("SignCount after verify = %d, want 8", used.SignCount)
	}

	// Replaying the exact same assertion (counter 8 <= stored 8) must fail.
	if _, replayErr := store.VerifyAndRecordAssertion(exp.SampleAssertion.Assertion, chal); !errors.Is(replayErr, mcrypto.ErrSignCountReplay) {
		t.Fatalf("replay error = %v, want ErrSignCountReplay", replayErr)
	}

	// Check 0600 permissions and that the updated passkeys.json still parses
	// cleanly through internal/crypto.ParseWebAuthnRSStoreFile.
	info, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("stat passkeys.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("passkeys.json mode = %04o, want 0600", perm)
	}
	updatedRaw, err := os.ReadFile(storePath) // #nosec G304 -- temp test path
	if err != nil {
		t.Fatalf("read updated passkeys.json: %v", err)
	}
	reparsed, err := mcrypto.ParseWebAuthnRSStoreFile(updatedRaw)
	if err != nil {
		t.Fatalf("reparse updated passkeys.json: %v", err)
	}
	if reparsed.UserID != exp.UserID || len(reparsed.Keys) != 1 || reparsed.Keys[0].SignCount != 8 {
		t.Fatalf("reparsed store mismatch: %+v", reparsed)
	}
}

func TestPasskeyStoreRegistrationAuthRenameAndLastKeyProtection(t *testing.T) {
	const origin = "https://hub.example.ts.net:7443"
	stateDir := t.TempDir()

	store, err := OpenPasskeyStore(origin, stateDir)
	if err != nil {
		t.Fatalf("OpenPasskeyStore: %v", err)
	}
	if store.HasKeys() {
		t.Fatal("new store should be empty")
	}
	if opts, state, sErr := store.StartAuthentication(); sErr != nil || opts != nil || state != nil {
		t.Fatalf("StartAuthentication on empty store = (%v, %v, %v), want all nil", opts, state, sErr)
	}
	if rmErr := store.Remove("missing"); !errors.Is(rmErr, ErrLastKey) {
		t.Fatalf("Remove on empty store = %v, want ErrLastKey", rmErr)
	}

	// 1. Enrol ES256 key.
	esAuth, err := NewTestPasskey(0x21, TestPasskeyES256, origin)
	if err != nil {
		t.Fatalf("NewTestPasskey ES256: %v", err)
	}
	regOpts, regState, err := store.StartRegistration()
	if err != nil {
		t.Fatalf("StartRegistration: %v", err)
	}
	regCred, err := esAuth.Register(regOpts)
	if err != nil {
		t.Fatalf("TestPasskey.Register: %v", err)
	}
	info1, err := store.FinishRegistration(regCred, regState, "Primary YubiKey", "first run")
	if err != nil {
		t.Fatalf("FinishRegistration ES256: %v", err)
	}
	if info1.ID != esAuth.ID() || info1.Alg != "es256" || info1.Name != "Primary YubiKey" {
		t.Fatalf("info1 mismatch: %+v", info1)
	}

	// Duplicate enrollment must be rejected.
	regOptsDup, regStateDup, err := store.StartRegistration()
	if err != nil {
		t.Fatalf("StartRegistration dup: %v", err)
	}
	regCredDup, err := esAuth.Register(regOptsDup)
	if err != nil {
		t.Fatalf("Register dup: %v", err)
	}
	if _, dupErr := store.FinishRegistration(regCredDup, regStateDup, "Dup", "signed in"); !errors.Is(dupErr, ErrDuplicateKey) {
		t.Fatalf("duplicate registration error = %v, want ErrDuplicateKey", dupErr)
	}

	// RS256 key must be rejected with ErrCantSign.
	rsaAuth, err := NewTestPasskey(0x33, TestPasskeyRS256, origin)
	if err != nil {
		t.Fatalf("NewTestPasskey RS256: %v", err)
	}
	regOptsRSA, regStateRSA, err := store.StartRegistration()
	if err != nil {
		t.Fatalf("StartRegistration RSA: %v", err)
	}
	regCredRSA, err := rsaAuth.Register(regOptsRSA)
	if err != nil {
		t.Fatalf("RS256 Register: %v", err)
	}
	if _, rsaErr := store.FinishRegistration(regCredRSA, regStateRSA, "RSA Key", "signed in"); !errors.Is(rsaErr, ErrCantSign) {
		t.Fatalf("RS256 registration error = %v, want ErrCantSign", rsaErr)
	}

	// Removing the last passkey must fail with ErrLastKey.
	if rmErr := store.Remove(info1.ID); !errors.Is(rmErr, ErrLastKey) {
		t.Fatalf("Remove last key = %v, want ErrLastKey", rmErr)
	}

	// 2. Authenticate with ES256 key and check counter advancement.
	authOpts, authState, err := store.StartAuthentication()
	if err != nil || authOpts == nil {
		t.Fatalf("StartAuthentication: %v", err)
	}
	assertion, err := esAuth.Assert(authOpts)
	if err != nil {
		t.Fatalf("Assert: %v", err)
	}
	authed, err := store.FinishAuthentication(assertion, authState)
	if err != nil {
		t.Fatalf("FinishAuthentication: %v", err)
	}
	if authed.SignCount != 1 || authed.LastUsed == nil {
		t.Fatalf("expected SignCount=1 and LastUsed set, got %+v", authed)
	}

	// Synced passkey reporting counter 0 must still pass.
	authOpts0, authState0, err := store.StartAuthentication()
	if err != nil || authOpts0 == nil {
		t.Fatalf("StartAuthentication 0: %v", err)
	}
	chal0, err := mcrypto.DecodeBase64URL(authOpts0.PublicKey.Challenge)
	if err != nil {
		t.Fatalf("DecodeBase64URL: %v", err)
	}
	assert0, err := esAuth.AssertChallengeAtCounter(chal0, 0)
	if err != nil {
		t.Fatalf("AssertChallengeAtCounter(0): %v", err)
	}
	if _, zeroErr := store.FinishAuthentication(assert0, authState0); zeroErr != nil {
		t.Fatalf("synced passkey counter=0 rejected: %v", zeroErr)
	}

	// 3. Enrol second key (Ed25519 / EdDSA), verify TakeNewKeys, Rename, and Remove.
	edAuth, err := NewTestPasskey(0x44, TestPasskeyEdDSA, origin)
	if err != nil {
		t.Fatalf("NewTestPasskey EdDSA: %v", err)
	}
	regOpts2, regState2, err := store.StartRegistration()
	if err != nil {
		t.Fatalf("StartRegistration 2: %v", err)
	}
	if len(regOpts2.PublicKey.ExcludeCredentials) != 1 {
		t.Fatalf("expected 1 excluded credential, got %d", len(regOpts2.PublicKey.ExcludeCredentials))
	}
	regCred2, err := edAuth.Register(regOpts2)
	if err != nil {
		t.Fatalf("EdDSA Register: %v", err)
	}
	info2, err := store.FinishRegistration(regCred2, regState2, "Backup Ed25519", "setup link")
	if err != nil {
		t.Fatalf("FinishRegistration EdDSA: %v", err)
	}
	if info2.Alg != "eddsa" {
		t.Fatalf("expected eddsa alg, got %q", info2.Alg)
	}

	// Ed25519 authentication round-trip.
	edOpts, edState, err := store.StartAuthentication()
	if err != nil || edOpts == nil {
		t.Fatalf("StartAuthentication EdDSA: %v", err)
	}
	edAssert, err := edAuth.Assert(edOpts)
	if err != nil {
		t.Fatalf("EdDSA Assert: %v", err)
	}
	if _, finErr := store.FinishAuthentication(edAssert, edState); finErr != nil {
		t.Fatalf("FinishAuthentication EdDSA: %v", finErr)
	}

	// Signing in with the new key does NOT announce itself; signing in with key 1 announces key 2 once.
	selfNew, err := store.TakeNewKeys(info2.ID)
	if err != nil || len(selfNew) != 0 {
		t.Fatalf("TakeNewKeys(self) = (%+v, %v), want empty", selfNew, err)
	}
	announced, err := store.TakeNewKeys(info1.ID)
	if err != nil || len(announced) != 1 || announced[0].ID != info2.ID {
		t.Fatalf("TakeNewKeys(key1) = (%+v, %v), want [key2]", announced, err)
	}
	announcedAgain, err := store.TakeNewKeys(info1.ID)
	if err != nil || len(announcedAgain) != 0 {
		t.Fatalf("second TakeNewKeys = (%+v, %v), want empty", announcedAgain, err)
	}

	// Rename & reload persistence.
	renamed, err := store.Rename(info2.ID, "Travel Backup")
	if err != nil || renamed.Name != "Travel Backup" {
		t.Fatalf("Rename = (%+v, %v)", renamed, err)
	}
	reloaded, err := OpenPasskeyStore(origin, stateDir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if len(reloaded.Keys()) != 2 || reloaded.Keys()[1].Name != "Travel Backup" {
		t.Fatalf("reloaded keys mismatch: %+v", reloaded.Keys())
	}

	// Delete key 1 succeeds now that 2 keys exist; deleting remaining key fails with ErrLastKey.
	if rmErr := reloaded.Remove(info1.ID); rmErr != nil {
		t.Fatalf("Remove key 1: %v", rmErr)
	}
	if rmErr := reloaded.Remove(info2.ID); !errors.Is(rmErr, ErrLastKey) {
		t.Fatalf("Remove remaining last key = %v, want ErrLastKey", rmErr)
	}
}

func TestPasskeyStoreFailsClosedOnCorruptFileAndRedactsStates(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "passkeys.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPasskeyStore("https://hub.example.ts.net", dir); !errors.Is(err, ErrCorruptJSON) {
		t.Fatalf("expected ErrCorruptJSON on corrupt passkeys.json, got %v", err)
	}

	// Value-receiver redaction on RegistrationState and AuthenticationState.
	rs := RegistrationState{challenge: []byte("super-secret-reg-challenge-12345"), rpID: "hub.test", origin: "https://hub.test"}
	as := AuthenticationState{challenge: []byte("super-secret-auth-challenge-67890"), rpID: "hub.test", origin: "https://hub.test"}
	for _, s := range []string{
		rs.String(), fmt.Sprintf("%v", rs), fmt.Sprintf("%#v", rs),
		(&rs).String(), fmt.Sprintf("%v", &rs), fmt.Sprintf("%#v", &rs),
	} {
		if strings.Contains(s, "super-secret") {
			t.Fatalf("RegistrationState leaked secret: %q", s)
		}
	}
	for _, s := range []string{
		as.String(), fmt.Sprintf("%v", as), fmt.Sprintf("%#v", as),
		(&as).String(), fmt.Sprintf("%v", &as), fmt.Sprintf("%#v", &as),
	} {
		if strings.Contains(s, "super-secret") {
			t.Fatalf("AuthenticationState leaked secret: %q", s)
		}
	}
	if _, err := json.Marshal(rs); !errors.Is(err, ErrSecretSerialization) {
		t.Fatalf("json.Marshal(RegistrationState) = %v, want ErrSecretSerialization", err)
	}
	if _, err := json.Marshal(&as); !errors.Is(err, ErrSecretSerialization) {
		t.Fatalf("json.Marshal(&AuthenticationState) = %v, want ErrSecretSerialization", err)
	}

	// Symlinked stateDir is refused with ErrUnsafePath without modifying target permissions.
	target := filepath.Join(dir, "real-state")
	if mkErr := os.Mkdir(target, 0o755); mkErr != nil { // #nosec G301 -- deliberate 0755 target to verify symlink refusal does not chmod it
		t.Fatal(mkErr)
	}
	if chErr := os.Chmod(target, 0o755); chErr != nil { // #nosec G302 -- deliberate 0755 target to verify symlink refusal does not chmod it
		t.Fatal(chErr)
	}
	linkDir := filepath.Join(dir, "symlink-state")
	if symErr := os.Symlink(target, linkDir); symErr != nil {
		t.Fatal(symErr)
	}
	if _, err := OpenPasskeyStore("https://hub.example.ts.net", linkDir); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("OpenPasskeyStore(symlink) = %v, want ErrUnsafePath", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("target dir permissions mutated to %04o, want 0755", got)
	}
}
