//go:build unix

package passkeyhelper

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/fxamacker/cbor/v2"
	mxcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

func TestParsePkexecUID(t *testing.T) {
	uid, err := ParsePkexecUID("1000")
	if err != nil || uid != 1000 {
		t.Fatalf("ParsePkexecUID(1000) = (%d, %v)", uid, err)
	}
	for _, bad := range []string{"", "0", "-1", "../root", "1000 ", "abc", "99999999999999"} {
		if _, err := ParsePkexecUID(bad); err == nil {
			t.Errorf("ParsePkexecUID(%q) succeeded, want error", bad)
		}
	}
}

func TestPasskeyHelperRoundTripAndSecurity(t *testing.T) {
	const (
		hubOrigin = "https://hub.example.ts.net:7443"
		hubRPID   = "hub.example.ts.net"
	)

	tmp := t.TempDir()
	vaultRoot := filepath.Join(tmp, "vault-root")
	if err := os.Mkdir(vaultRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("expected *syscall.Stat_t")
	}
	owner := [2]uint32{st.Uid, st.Gid}
	const uid uint32 = 1000

	challenge1 := []byte("0123456789abcdef0123456789abcdef")
	createOpts := CreateOptions{
		Challenge: mxcrypto.EncodeBase64URL(challenge1),
		RP:        RpEntity{ID: hubRPID, Name: "Mixtape"},
		User:      &UserEntity{ID: mxcrypto.EncodeBase64URL([]byte("owner-1")), Name: "owner", DisplayName: "Mixtape owner"},
		PubKeyCredParams: []PubKeyCredParam{
			{Type: "public-key", Alg: -7},
		},
	}
	rawCreateOpts, err := json.Marshal(createOpts)
	if err != nil {
		t.Fatal(err)
	}

	// 1. RP-ID mismatch is rejected fail-closed.
	badOpts := createOpts
	badOpts.RP.ID = "phishing.example"
	rawBadOpts, err := json.Marshal(badOpts)
	if err != nil {
		t.Fatal(err)
	}
	resp := ProcessRequestOwned(vaultRoot, uid, owner, HelperRequest{
		Op:      "create",
		Origin:  hubOrigin,
		Options: rawBadOpts,
	})
	if resp.Status != "error" || resp.Code != "security_error" {
		t.Fatalf("RP-ID mismatch response = %+v, want security_error", resp)
	}

	// 2. Valid create succeeds, leaks zero secrets, stores 0600 vault, and parses cleanly with internal/crypto.
	resp = ProcessRequestOwned(vaultRoot, uid, owner, HelperRequest{
		Op:      "create",
		Origin:  hubOrigin,
		Options: rawCreateOpts,
	})
	if resp.Status != "created" {
		t.Fatalf("create failed: %+v", resp)
	}
	respWire, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(respWire), "pkcs8") {
		t.Fatalf("create response leaked pkcs8: %s", respWire)
	}

	var created CreateResponse
	if uerr := json.Unmarshal(resp.Credential, &created); uerr != nil {
		t.Fatalf("unmarshal CreateResponse: %v", uerr)
	}
	if created.Type != "public-key" || created.ID != created.RawID || len(created.Response.Transports) != 1 || created.Response.Transports[0] != "internal" {
		t.Fatalf("unexpected CreateResponse: %+v", created)
	}

	// Verify vault file permissions are strictly 0600.
	vaultPath, err := HelperVaultPath(vaultRoot, uid)
	if err != nil {
		t.Fatal(err)
	}
	vInfo, err := os.Lstat(vaultPath)
	if err != nil {
		t.Fatalf("lstat vault: %v", err)
	}
	if vInfo.Mode().Perm() != 0o600 {
		t.Errorf("vault mode = %04o, want 0600", vInfo.Mode().Perm())
	}

	// Decode CBOR attestationObject and parse COSE_Key via internal/crypto.ParseCOSEKey.
	attRaw, err := mxcrypto.DecodeBase64URL(created.Response.AttestationObject)
	if err != nil {
		t.Fatalf("decode attestationObject: %v", err)
	}
	var attMap struct {
		Fmt      string `cbor:"fmt"`
		AuthData []byte `cbor:"authData"`
	}
	if cerr := cbor.Unmarshal(attRaw, &attMap); cerr != nil {
		t.Fatalf("unmarshal attestation CBOR: %v", cerr)
	}
	if attMap.Fmt != "none" || len(attMap.AuthData) < 55 {
		t.Fatalf("unexpected attestation: fmt=%q len=%d", attMap.Fmt, len(attMap.AuthData))
	}
	credLen := int(binary.BigEndian.Uint16(attMap.AuthData[53:55]))
	coseBytes := attMap.AuthData[55+credLen:]
	alg, pubKey, err := mxcrypto.ParseCOSEKey(coseBytes)
	if err != nil || alg != mxcrypto.KeyAlgES256 {
		t.Fatalf("ParseCOSEKey = (%q, len=%d, %v)", alg, len(pubKey), err)
	}

	// 3. Valid get signs assertion that verifies cleanly via internal/crypto.VerifyAssertion.
	challenge2 := []byte("fedcba9876543210fedcba9876543210")
	getOpts := GetOptions{
		Challenge: mxcrypto.EncodeBase64URL(challenge2),
		RPID:      hubRPID,
		AllowCredentials: []CredentialDescriptor{
			{ID: created.ID, Type: "public-key"},
		},
		UserVerification: "required",
	}
	rawGetOpts, err := json.Marshal(getOpts)
	if err != nil {
		t.Fatal(err)
	}
	resp = ProcessRequestOwned(vaultRoot, uid, owner, HelperRequest{
		Op:      "get",
		Origin:  hubOrigin,
		Options: rawGetOpts,
	})
	if resp.Status != "assertion" {
		t.Fatalf("get failed: %+v", resp)
	}
	respWire, err = json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(respWire), "pkcs8") {
		t.Fatalf("get response leaked pkcs8: %s", respWire)
	}
	if !strings.Contains(string(respWire), `"userHandle":null`) {
		t.Errorf("expected explicit userHandle:null in wire JSON, got %s", respWire)
	}

	var got GetResponse
	if uerr := json.Unmarshal(resp.Credential, &got); uerr != nil {
		t.Fatalf("unmarshal GetResponse: %v", uerr)
	}
	assertion := mxcrypto.Assertion{
		CredentialID:      got.RawID,
		AuthenticatorData: got.Response.AuthenticatorData,
		ClientDataJSON:    got.Response.ClientDataJSON,
		Signature:         got.Response.Signature,
	}
	if vErr := mxcrypto.VerifyAssertion(pubKey, alg, challenge2, hubRPID, hubOrigin, assertion); vErr != nil {
		t.Fatalf("VerifyAssertion failed: %v", vErr)
	}
	sc1, err := mxcrypto.ExtractAssertionSignCount(assertion)
	if err != nil || sc1 != 1 {
		t.Fatalf("sign_count 1 = (%d, %v), want 1", sc1, err)
	}

	// Second get advances sign_count to 2.
	resp2 := ProcessRequestOwned(vaultRoot, uid, owner, HelperRequest{
		Op:      "get",
		Origin:  hubOrigin,
		Options: rawGetOpts,
	})
	if resp2.Status != "assertion" {
		t.Fatalf("second get failed: %+v", resp2)
	}
	var got2 GetResponse
	if uerr := json.Unmarshal(resp2.Credential, &got2); uerr != nil {
		t.Fatalf("unmarshal second GetResponse: %v", uerr)
	}
	sc2, scErr := mxcrypto.ExtractAssertionSignCount(mxcrypto.Assertion{AuthenticatorData: got2.Response.AuthenticatorData})
	if scErr != nil || sc2 != 2 {
		t.Fatalf("sign_count 2 = (%d, %v), want 2", sc2, scErr)
	}

	// 4. excludeCredentials rejects re-enrollment with InvalidStateError.
	dupOpts := createOpts
	dupOpts.ExcludeCredentials = []CredentialDescriptor{{ID: created.ID, Type: "public-key"}}
	rawDupOpts, err := json.Marshal(dupOpts)
	if err != nil {
		t.Fatal(err)
	}
	dupResp := ProcessRequestOwned(vaultRoot, uid, owner, HelperRequest{
		Op:      "create",
		Origin:  hubOrigin,
		Options: rawDupOpts,
	})
	if dupResp.Status != "error" || dupResp.Code != "invalid_state" || dupResp.DOMName != "InvalidStateError" {
		t.Fatalf("excludeCredentials response = %+v, want invalid_state", dupResp)
	}

	// 5. Unknown allowCredentials returns no_local_credential.
	unknownOpts := getOpts
	unknownOpts.AllowCredentials = []CredentialDescriptor{{ID: mxcrypto.EncodeBase64URL([]byte("other-cred-id-000000000000000000"))}}
	rawUnknownOpts, err := json.Marshal(unknownOpts)
	if err != nil {
		t.Fatal(err)
	}
	unknownResp := ProcessRequestOwned(vaultRoot, uid, owner, HelperRequest{
		Op:      "get",
		Origin:  hubOrigin,
		Options: rawUnknownOpts,
	})
	if unknownResp.Status != "error" || unknownResp.Code != "no_local_credential" {
		t.Fatalf("unknown allowCredentials response = %+v, want no_local_credential", unknownResp)
	}

	// 6. Overly permissive vault file mode (0644) is refused fail-closed.
	if chErr := os.Chmod(vaultPath, 0o644); chErr != nil { // #nosec G302 -- intentional insecure mode test
		t.Fatal(chErr)
	}
	permResp := ProcessRequestOwned(vaultRoot, uid, owner, HelperRequest{
		Op:      "get",
		Origin:  hubOrigin,
		Options: rawGetOpts,
	})
	if permResp.Status != "error" || permResp.Code != "store_error" {
		t.Fatalf("0644 vault response = %+v, want store_error", permResp)
	}

	// 7. Symlink at passkeys.json is refused via O_NOFOLLOW.
	if rmErr := os.Remove(vaultPath); rmErr != nil {
		t.Fatal(rmErr)
	}
	victim := filepath.Join(tmp, "victim.json")
	if wErr := os.WriteFile(victim, []byte(`{"version":1,"credentials":[]}`), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if err := os.Symlink(victim, vaultPath); err != nil {
		t.Fatal(err)
	}
	symResp := ProcessRequestOwned(vaultRoot, uid, owner, HelperRequest{
		Op:      "get",
		Origin:  hubOrigin,
		Options: rawGetOpts,
	})
	if symResp.Status != "error" || symResp.Code != "store_error" {
		t.Fatalf("symlink vault response = %+v, want store_error", symResp)
	}
}
