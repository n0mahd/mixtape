package crypto_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/edwards25519"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

func readParityFixture(t *testing.T, name string, dst any) []byte {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "go-parity", name)
	raw, err := os.ReadFile(path) // #nosec G304 -- fixed repo testdata fixture path
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
	}
	return raw
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("decode hex %q: %v", s, err)
	}
	return b
}

func mustStdB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("decode std base64: %v", err)
	}
	return b
}

func TestSecretBytesRedactionAndZeroing(t *testing.T) {
	var _ fmt.Stringer = mcrypto.SecretBytes{}
	var _ fmt.GoStringer = mcrypto.SecretBytes{}
	var _ json.Marshaler = mcrypto.SecretBytes{}
	var _ encoding.TextMarshaler = mcrypto.SecretBytes{}

	raw := []byte("super-secret-value-do-not-leak")
	sec := mcrypto.NewSecretBytes(raw)
	if !bytes.Equal(sec.Bytes(), raw) {
		t.Fatalf("Bytes() mismatch")
	}
	if got := sec.String(); got != "<redacted>" {
		t.Fatalf("String() = %q, want <redacted>", got)
	}
	if got := fmt.Sprintf("%v %+v %#v", sec, sec, sec); strings.Contains(got, "super-secret") {
		t.Fatalf("pointer formatting leaked secret: %q", got)
	}
	// Value-receiver redaction: passing SecretBytes by value must also redact and refuse marshaling.
	if got := fmt.Sprintf("%v %+v %#v", *sec, *sec, *sec); strings.Contains(got, "super-secret") || got != "<redacted> <redacted> crypto.SecretBytes(<redacted>)" {
		t.Fatalf("value formatting leaked or mismatch: %q", got)
	}
	if _, err := json.Marshal(sec); !errors.Is(err, mcrypto.ErrSecretSerialization) {
		t.Fatalf("json.Marshal(ptr) err = %v, want ErrSecretSerialization", err)
	}
	if _, err := json.Marshal(*sec); !errors.Is(err, mcrypto.ErrSecretSerialization) {
		t.Fatalf("json.Marshal(val) err = %v, want ErrSecretSerialization", err)
	}
	if _, err := sec.MarshalText(); !errors.Is(err, mcrypto.ErrSecretSerialization) {
		t.Fatalf("MarshalText(ptr) err = %v, want ErrSecretSerialization", err)
	}
	if _, err := (*sec).MarshalText(); !errors.Is(err, mcrypto.ErrSecretSerialization) {
		t.Fatalf("MarshalText(val) err = %v, want ErrSecretSerialization", err)
	}
	type wrapper struct {
		Key mcrypto.SecretBytes `json:"key"`
	}
	w := wrapper{Key: *sec}
	if got := fmt.Sprintf("%+v", w); strings.Contains(got, "super-secret") {
		t.Fatalf("struct wrapper formatting leaked secret: %q", got)
	}
	if _, err := json.Marshal(w); !errors.Is(err, mcrypto.ErrSecretSerialization) {
		t.Fatalf("json.Marshal(wrapper) err = %v, want ErrSecretSerialization", err)
	}

	backing := sec.Bytes()
	sec.Zero()
	if sec.Len() != 0 || sec.Bytes() != nil {
		t.Fatalf("after Zero(): Len=%d Bytes=%v", sec.Len(), sec.Bytes())
	}
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("backing byte %d not zeroed: %x", i, b)
		}
	}
}

func TestEd25519StrictParity(t *testing.T) {
	seed := sha256.Sum256([]byte("mixtape-ed25519-strict-test-seed"))
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv[ed25519.SeedSize:]
	msg := []byte("mixtape strict ed25519 test message")
	sig := ed25519.Sign(priv, msg)

	if !mcrypto.VerifyEd25519Strict(pub, msg, sig) {
		t.Fatalf("valid Ed25519 signature rejected")
	}
	if mcrypto.VerifyEd25519Strict(pub, []byte("wrong msg"), sig) {
		t.Fatalf("wrong message accepted")
	}
	if mcrypto.VerifyEd25519Strict(pub[:31], msg, sig) {
		t.Fatalf("short public key accepted")
	}
	if mcrypto.VerifyEd25519Strict(pub, msg, sig[:63]) {
		t.Fatalf("short signature accepted")
	}

	// Small-order public key (identity point 0x01 || 31x 0x00) and order-2 point (0xec || 30x 0xff || 0x7f).
	smallOrderPoints := [][]byte{
		edwards25519.NewIdentityPoint().Bytes(),
		mustHex(t, "ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f"),
		mustHex(t, "0000000000000000000000000000000000000000000000000000000000000000"),
	}
	for i, pt := range smallOrderPoints {
		// Forge a signature with R = pt, S = 0 which satisfies 8*S*B == 8*R + 8*k*A under cofactored verification.
		forged := make([]byte, 64)
		copy(forged[:32], pt)
		if mcrypto.VerifyEd25519Strict(pt, msg, forged) {
			t.Fatalf("small-order point[%d] accepted as pub/R", i)
		}
		// Valid pub with small-order R.
		if mcrypto.VerifyEd25519Strict(pub, msg, forged) {
			t.Fatalf("small-order point[%d] accepted as R", i)
		}
	}

	// Non-canonical S >= L (set S = L = 2^252 + 27742317777372353535851937790883648493).
	nonCanonS := make([]byte, 64)
	copy(nonCanonS[:32], sig[:32])
	copy(nonCanonS[32:], mustHex(t, "edd3f55c1a631258d69cf7a2def9de1400000000000000000000000000000010"))
	if mcrypto.VerifyEd25519Strict(pub, msg, nonCanonS) {
		t.Fatalf("non-canonical S == L accepted")
	}

	// Non-canonical point encoding for R (y = p + 1 = 0xeeffff...7f? use y = 0xffffffff...7f >= p).
	nonCanonR := make([]byte, 64)
	copy(nonCanonR, sig)
	copy(nonCanonR[:32], mustHex(t, "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f"))
	if mcrypto.VerifyEd25519Strict(pub, msg, nonCanonR) {
		t.Fatalf("non-canonical R point encoding accepted")
	}
}

func TestParityReleases(t *testing.T) {
	type negativeReleaseCase struct {
		Description          string                `json:"description"`
		ExpectedError        string                `json:"expected_error"`
		Now                  *uint64               `json:"now"`
		DelegationsNotBefore *uint64               `json:"delegations_not_before"`
		SignedRelease        mcrypto.SignedRelease `json:"signed_release"`
	}
	type releasesFixture struct {
		SchemaVersion                uint32 `json:"schema_version"`
		SyntheticOnly                bool   `json:"synthetic_only"`
		Hub                          string `json:"hub"`
		Origin                       string `json:"origin"`
		RPID                         string `json:"rp_id"`
		Now                          uint64 `json:"now"`
		DelegationChallengeDomainHex string `json:"delegation_challenge_domain_hex"`
		MLDSAReleaseContext          string `json:"ml_dsa_release_context"`
		OwnerES256                   struct {
			PrivateScalarHex     string                `json:"private_scalar_hex"`
			PublicKeySEC1Hex     string                `json:"public_key_sec1_hex"`
			PublicKeySEC1B64URL  string                `json:"public_key_sec1_b64url"`
			CredentialIDHex      string                `json:"credential_id_hex"`
			CredentialIDB64URL   string                `json:"credential_id_b64url"`
			COSEKeyCBORHex       string                `json:"cose_key_cbor_hex"`
			COSEKeyCBORB64URL    string                `json:"cose_key_cbor_b64url"`
			OwnerKey             mcrypto.OwnerKey      `json:"owner_key"`
			Manifest             mcrypto.Manifest      `json:"manifest"`
			ManifestJSONUTF8     string                `json:"manifest_json_utf8"`
			ManifestB64URL       string                `json:"manifest_b64url"`
			ManifestSHA256Hex    string                `json:"manifest_sha256_hex"`
			CheckCode            string                `json:"check_code"`
			AuthDataHex          string                `json:"auth_data_hex"`
			ClientDataJSONUTF8   string                `json:"client_data_json_utf8"`
			DERSignatureHex      string                `json:"der_signature_hex"`
			HighSDERSignatureHex string                `json:"high_s_der_signature_hex"`
			SignedRelease        mcrypto.SignedRelease `json:"signed_release"`
			HighSSignedRelease   mcrypto.SignedRelease `json:"high_s_signed_release"`
		} `json:"owner_es256"`
		HybridEd25519MLDSA87 struct {
			Ed25519SeedHex         string                   `json:"ed25519_seed_hex"`
			MLDSA87SeedHex         string                   `json:"ml_dsa_87_seed_hex"`
			DelegateAlg            string                   `json:"delegate_alg"`
			Context                string                   `json:"context"`
			Ed25519PublicKeyB64URL string                   `json:"ed25519_public_key_b64url"`
			MLDSA87PublicKeyB64URL string                   `json:"ml_dsa_87_public_key_b64url"`
			HybridPublicKeyB64URL  string                   `json:"hybrid_public_key_b64url"`
			HybridPublicKeyLen     int                      `json:"hybrid_public_key_len"`
			Delegation             mcrypto.Delegation       `json:"delegation"`
			DelegationJSONUTF8     string                   `json:"delegation_json_utf8"`
			DelegationBytesB64URL  string                   `json:"delegation_bytes_b64url"`
			DelegationChallengeHex string                   `json:"delegation_challenge_hex"`
			SignedDelegation       mcrypto.SignedDelegation `json:"signed_delegation"`
			Manifest               mcrypto.Manifest         `json:"manifest"`
			ManifestJSONUTF8       string                   `json:"manifest_json_utf8"`
			ManifestB64URL         string                   `json:"manifest_b64url"`
			ManifestSHA256Hex      string                   `json:"manifest_sha256_hex"`
			HybridSignatureB64URL  string                   `json:"hybrid_signature_b64url"`
			HybridSignatureLen     int                      `json:"hybrid_signature_len"`
			SignedRelease          mcrypto.SignedRelease    `json:"signed_release"`
		} `json:"hybrid_ed25519_mldsa87"`
		ClassicalEd25519Legacy struct {
			Ed25519SeedHex         string                   `json:"ed25519_seed_hex"`
			Ed25519PublicKeyB64URL string                   `json:"ed25519_public_key_b64url"`
			Delegation             mcrypto.Delegation       `json:"delegation"`
			DelegationJSONUTF8     string                   `json:"delegation_json_utf8"`
			DelegationBytesB64URL  string                   `json:"delegation_bytes_b64url"`
			DelegationChallengeHex string                   `json:"delegation_challenge_hex"`
			SignedDelegation       mcrypto.SignedDelegation `json:"signed_delegation"`
			Manifest               mcrypto.Manifest         `json:"manifest"`
			ManifestJSONUTF8       string                   `json:"manifest_json_utf8"`
			ManifestB64URL         string                   `json:"manifest_b64url"`
			ManifestSHA256Hex      string                   `json:"manifest_sha256_hex"`
			Ed25519SignatureB64URL string                   `json:"ed25519_signature_b64url"`
			SignedRelease          mcrypto.SignedRelease    `json:"signed_release"`
		} `json:"classical_ed25519_legacy"`
		NegativeCases struct {
			HybridWrongContext      negativeReleaseCase `json:"hybrid_wrong_context"`
			HybridFlippedEd25519Bit negativeReleaseCase `json:"hybrid_flipped_ed25519_bit"`
			HybridFlippedMLDSA87Bit negativeReleaseCase `json:"hybrid_flipped_mldsa87_bit"`
			ExpiredDelegation       negativeReleaseCase `json:"expired_delegation"`
			RevokedDelegation       negativeReleaseCase `json:"revoked_delegation"`
			DelegatedKeyChange      negativeReleaseCase `json:"delegated_key_change"`
			COSEDuplicateKeyHex     string              `json:"cose_duplicate_key_hex"`
			COSETrailingBytesHex    string              `json:"cose_trailing_bytes_hex"`
		} `json:"negative_cases"`
	}

	var f releasesFixture
	readParityFixture(t, "releases.json", &f)

	if f.SchemaVersion != 1 || !f.SyntheticOnly {
		t.Fatalf("unexpected fixture metadata: schema=%d synthetic=%v", f.SchemaVersion, f.SyntheticOnly)
	}
	if !bytes.Equal(mustHex(t, f.DelegationChallengeDomainHex), []byte(mcrypto.DelegationChallengeDomain)) {
		t.Fatalf("delegation challenge domain mismatch")
	}
	if f.MLDSAReleaseContext != mcrypto.MLDSAReleaseContext {
		t.Fatalf("ML-DSA context mismatch: got %q", mcrypto.MLDSAReleaseContext)
	}

	// 1. Owner ES256: COSE_Key parsing, canonical JSON (unescaped &/</>), check code, low-S and high-S DER.
	coseRaw := mustHex(t, f.OwnerES256.COSEKeyCBORHex)
	alg, sec1, err := mcrypto.ParseCOSEKey(coseRaw)
	if err != nil {
		t.Fatalf("ParseCOSEKey failed: %v", err)
	}
	if alg != mcrypto.KeyAlgES256 {
		t.Fatalf("ParseCOSEKey alg = %q, want es256", alg)
	}
	if hex.EncodeToString(sec1) != f.OwnerES256.PublicKeySEC1Hex {
		t.Fatalf("SEC1 hex mismatch:\ngot:  %s\nwant: %s", hex.EncodeToString(sec1), f.OwnerES256.PublicKeySEC1Hex)
	}
	ownerKey, err := mcrypto.OwnerKeyFromCOSE(f.OwnerES256.CredentialIDB64URL, coseRaw, f.OwnerES256.OwnerKey.Name)
	if err != nil {
		t.Fatalf("OwnerKeyFromCOSE: %v", err)
	}
	if ownerKey != f.OwnerES256.OwnerKey {
		t.Fatalf("OwnerKey mismatch:\ngot:  %+v\nwant: %+v", ownerKey, f.OwnerES256.OwnerKey)
	}
	// Round-trip EncodeES256COSEKey -> ParseCOSEKey.
	reencodedCOSE, err := mcrypto.EncodeES256COSEKey(sec1)
	if err != nil {
		t.Fatalf("EncodeES256COSEKey: %v", err)
	}
	algRT, sec1RT, err := mcrypto.ParseCOSEKey(reencodedCOSE)
	if err != nil || algRT != mcrypto.KeyAlgES256 || !bytes.Equal(sec1RT, sec1) {
		t.Fatalf("COSE round-trip failed: alg=%q err=%v", algRT, err)
	}

	// Exact canonical JSON match (including unescaped &, <, > in owner key name).
	manifestJSON, err := mcrypto.MarshalCanonicalJSON(f.OwnerES256.Manifest)
	if err != nil {
		t.Fatalf("MarshalCanonicalJSON owner manifest: %v", err)
	}
	if string(manifestJSON) != f.OwnerES256.ManifestJSONUTF8 {
		t.Fatalf("owner manifest canonical JSON mismatch:\ngot:  %s\nwant: %s", string(manifestJSON), f.OwnerES256.ManifestJSONUTF8)
	}
	if mcrypto.EncodeBase64URL(manifestJSON) != f.OwnerES256.ManifestB64URL {
		t.Fatalf("owner manifest b64url mismatch")
	}
	ownerDigest := sha256.Sum256(manifestJSON)
	if hex.EncodeToString(ownerDigest[:]) != f.OwnerES256.ManifestSHA256Hex {
		t.Fatalf("owner manifest sha256 mismatch")
	}
	if got := mcrypto.CheckCode(ownerDigest[:]); got != f.OwnerES256.CheckCode {
		t.Fatalf("CheckCode = %q, want %q", got, f.OwnerES256.CheckCode)
	}

	keys := []mcrypto.OwnerKey{f.OwnerES256.OwnerKey}

	vrLow, err := mcrypto.VerifyRelease(f.OwnerES256.SignedRelease, keys, f.Origin, f.RPID)
	if err != nil {
		t.Fatalf("VerifyRelease (low-S) failed: %v", err)
	}
	if vrLow.Number() != 1 || vrLow.DigestHex() != f.OwnerES256.ManifestSHA256Hex || vrLow.TrustLevel().Kind != mcrypto.TrustKindOwner {
		t.Fatalf("unexpected VerifiedRelease (low-S): num=%d digest=%s trust=%+v", vrLow.Number(), vrLow.DigestHex(), vrLow.TrustLevel())
	}
	if _, vErr := mcrypto.VerifyReleaseAt(f.OwnerES256.SignedRelease, f.Hub, keys, nil, f.Now, nil); vErr != nil {
		t.Fatalf("VerifyReleaseAt (low-S) failed: %v", vErr)
	}

	vrHigh, err := mcrypto.VerifyRelease(f.OwnerES256.HighSSignedRelease, keys, f.Origin, f.RPID)
	if err != nil {
		t.Fatalf("VerifyRelease (high-S DER) must succeed: %v", err)
	}
	if vrHigh.DigestHex() != f.OwnerES256.ManifestSHA256Hex {
		t.Fatalf("high-S digest mismatch")
	}
	if _, vErr := mcrypto.VerifyReleaseAt(f.OwnerES256.HighSSignedRelease, f.Hub, keys, nil, f.Now, nil); vErr != nil {
		t.Fatalf("VerifyReleaseAt (high-S DER) must succeed: %v", vErr)
	}

	// Verify signature is checked BEFORE clientDataJSON parsing (forged sig + garbage JSON => ErrBadSignature).
	if f.OwnerES256.SignedRelease.Signature == nil {
		t.Fatalf("missing owner signature in fixture")
	}
	forgedAssertion := *f.OwnerES256.SignedRelease.Signature
	forgedAssertion.ClientDataJSON = mcrypto.EncodeBase64URL([]byte("{not-json"))
	if vErr := mcrypto.VerifyAssertion(sec1, mcrypto.KeyAlgES256, ownerDigest[:], f.RPID, f.Origin, forgedAssertion); !errors.Is(vErr, mcrypto.ErrBadSignature) {
		t.Fatalf("forged assertion with garbage JSON returned %v, want ErrBadSignature", vErr)
	}

	// 2. Hybrid Ed25519 + ML-DSA-87 delegated release.
	hybridKP, err := mcrypto.HybridReleaseKeypairFromSeeds(
		mustHex(t, f.HybridEd25519MLDSA87.Ed25519SeedHex),
		mustHex(t, f.HybridEd25519MLDSA87.MLDSA87SeedHex),
	)
	if err != nil {
		t.Fatalf("HybridReleaseKeypairFromSeeds: %v", err)
	}
	defer hybridKP.Zero()

	if len(hybridKP.PublicKeyBytes()) != f.HybridEd25519MLDSA87.HybridPublicKeyLen {
		t.Fatalf("hybrid pk len = %d, want %d", len(hybridKP.PublicKeyBytes()), f.HybridEd25519MLDSA87.HybridPublicKeyLen)
	}
	if hybridKP.PublicKeyB64URL() != f.HybridEd25519MLDSA87.HybridPublicKeyB64URL {
		t.Fatalf("hybrid public key mismatch")
	}
	if mcrypto.EncodeBase64URL(hybridKP.PublicKeyBytes()[:32]) != f.HybridEd25519MLDSA87.Ed25519PublicKeyB64URL {
		t.Fatalf("hybrid Ed25519 half pk mismatch")
	}
	if mcrypto.EncodeBase64URL(hybridKP.PublicKeyBytes()[32:]) != f.HybridEd25519MLDSA87.MLDSA87PublicKeyB64URL {
		t.Fatalf("hybrid ML-DSA-87 half pk mismatch")
	}

	hybridDelJSON, err := mcrypto.MarshalCanonicalJSON(f.HybridEd25519MLDSA87.Delegation)
	if err != nil {
		t.Fatalf("MarshalCanonicalJSON hybrid delegation: %v", err)
	}
	if string(hybridDelJSON) != f.HybridEd25519MLDSA87.DelegationJSONUTF8 {
		t.Fatalf("hybrid delegation canonical JSON mismatch")
	}
	hybridDelChal := mcrypto.DelegationChallenge(hybridDelJSON)
	if hex.EncodeToString(hybridDelChal[:]) != f.HybridEd25519MLDSA87.DelegationChallengeHex {
		t.Fatalf("hybrid delegation challenge mismatch")
	}
	if _, delErr := mcrypto.VerifyDelegation(f.HybridEd25519MLDSA87.SignedDelegation, f.Hub, keys, f.Now); delErr != nil {
		t.Fatalf("VerifyDelegation (hybrid): %v", delErr)
	}

	hybridManifestJSON, err := mcrypto.MarshalCanonicalJSON(f.HybridEd25519MLDSA87.Manifest)
	if err != nil {
		t.Fatalf("MarshalCanonicalJSON hybrid manifest: %v", err)
	}
	if string(hybridManifestJSON) != f.HybridEd25519MLDSA87.ManifestJSONUTF8 {
		t.Fatalf("hybrid manifest canonical JSON mismatch")
	}
	hybridDigest := sha256.Sum256(hybridManifestJSON)
	if hex.EncodeToString(hybridDigest[:]) != f.HybridEd25519MLDSA87.ManifestSHA256Hex {
		t.Fatalf("hybrid manifest digest mismatch")
	}

	// Deterministic signing in Go must match Rust's hybrid signature byte-for-byte!
	goHybridDetSig, err := hybridKP.SignDeterministic(hybridDigest[:])
	if err != nil {
		t.Fatalf("hybridKP.SignDeterministic: %v", err)
	}
	if len(goHybridDetSig) != f.HybridEd25519MLDSA87.HybridSignatureLen {
		t.Fatalf("hybrid sig len = %d, want %d", len(goHybridDetSig), f.HybridEd25519MLDSA87.HybridSignatureLen)
	}
	if mcrypto.EncodeBase64URL(goHybridDetSig) != f.HybridEd25519MLDSA87.HybridSignatureB64URL {
		t.Fatalf("Go deterministic hybrid Ed25519+ML-DSA-87 signature does not match Rust golden bytes")
	}
	// Hedged Sign must also verify cleanly.
	goHybridHedgedSig, err := hybridKP.Sign(hybridDigest[:])
	if err != nil {
		t.Fatalf("hybridKP.Sign: %v", err)
	}
	if sigErr := mcrypto.VerifyHybridReleaseSignature(hybridKP.PublicKeyBytes(), hybridDigest[:], goHybridHedgedSig); sigErr != nil {
		t.Fatalf("VerifyHybridReleaseSignature on Go hedged sig: %v", sigErr)
	}

	last1 := uint64(1)
	vrHybrid, err := mcrypto.VerifyReleaseAt(f.HybridEd25519MLDSA87.SignedRelease, f.Hub, keys, &last1, f.Now, nil)
	if err != nil {
		t.Fatalf("VerifyReleaseAt (hybrid): %v", err)
	}
	if vrHybrid.Number() != 2 || vrHybrid.TrustLevel().Kind != mcrypto.TrustKindDelegated || vrHybrid.TrustLevel().ExpiresAt != nil {
		t.Fatalf("unexpected hybrid VerifiedRelease: num=%d trust=%+v", vrHybrid.Number(), vrHybrid.TrustLevel())
	}

	// 3. Classical Ed25519 legacy delegated release (delegate_alg omitted).
	legacyKP, err := mcrypto.LegacyEd25519KeypairFromSeed(mustHex(t, f.ClassicalEd25519Legacy.Ed25519SeedHex))
	if err != nil {
		t.Fatalf("LegacyEd25519KeypairFromSeed: %v", err)
	}
	defer legacyKP.Zero()
	if legacyKP.PublicKeyB64URL() != f.ClassicalEd25519Legacy.Ed25519PublicKeyB64URL {
		t.Fatalf("legacy Ed25519 pk mismatch")
	}
	legacyDelJSON, err := mcrypto.MarshalCanonicalJSON(f.ClassicalEd25519Legacy.Delegation)
	if err != nil {
		t.Fatalf("MarshalCanonicalJSON legacy delegation: %v", err)
	}
	if string(legacyDelJSON) != f.ClassicalEd25519Legacy.DelegationJSONUTF8 {
		t.Fatalf("legacy delegation canonical JSON mismatch:\ngot:  %s\nwant: %s", string(legacyDelJSON), f.ClassicalEd25519Legacy.DelegationJSONUTF8)
	}
	if strings.Contains(string(legacyDelJSON), "delegate_alg") {
		t.Fatalf("legacy delegation must omit delegate_alg")
	}
	legacyDelChal := mcrypto.DelegationChallenge(legacyDelJSON)
	if hex.EncodeToString(legacyDelChal[:]) != f.ClassicalEd25519Legacy.DelegationChallengeHex {
		t.Fatalf("legacy delegation challenge mismatch")
	}
	legacyManifestJSON, err := mcrypto.MarshalCanonicalJSON(f.ClassicalEd25519Legacy.Manifest)
	if err != nil {
		t.Fatalf("MarshalCanonicalJSON legacy manifest: %v", err)
	}
	if string(legacyManifestJSON) != f.ClassicalEd25519Legacy.ManifestJSONUTF8 {
		t.Fatalf("legacy manifest canonical JSON mismatch")
	}
	legacyDigest := sha256.Sum256(legacyManifestJSON)
	goLegacySig, err := legacyKP.Sign(legacyDigest[:])
	if err != nil {
		t.Fatalf("legacyKP.Sign: %v", err)
	}
	if mcrypto.EncodeBase64URL(goLegacySig) != f.ClassicalEd25519Legacy.Ed25519SignatureB64URL {
		t.Fatalf("Go legacy Ed25519 signature does not match Rust golden bytes")
	}

	last2 := uint64(2)
	vrLegacy, err := mcrypto.VerifyReleaseAt(f.ClassicalEd25519Legacy.SignedRelease, f.Hub, keys, &last2, f.Now, nil)
	if err != nil {
		t.Fatalf("VerifyReleaseAt (legacy Ed25519): %v", err)
	}
	if vrLegacy.Number() != 3 || vrLegacy.TrustLevel().Kind != mcrypto.TrustKindDelegated || vrLegacy.TrustLevel().ExpiresAt == nil {
		t.Fatalf("unexpected legacy VerifiedRelease: num=%d trust=%+v", vrLegacy.Number(), vrLegacy.TrustLevel())
	}

	// 4. All 8 negative cases in releases.json.
	checkNegativeRelease := func(name string, tc negativeReleaseCase, wantErr error) {
		t.Helper()
		now := f.Now
		if tc.Now != nil {
			now = *tc.Now
		}
		_, negErr := mcrypto.VerifyReleaseAt(tc.SignedRelease, f.Hub, keys, &last1, now, tc.DelegationsNotBefore)
		if !errors.Is(negErr, wantErr) {
			t.Fatalf("negative case %s (%s): got err=%v, want %v", name, tc.Description, negErr, wantErr)
		}
	}

	checkNegativeRelease("hybrid_wrong_context", f.NegativeCases.HybridWrongContext, mcrypto.ErrBadSignature)
	checkNegativeRelease("hybrid_flipped_ed25519_bit", f.NegativeCases.HybridFlippedEd25519Bit, mcrypto.ErrBadSignature)
	checkNegativeRelease("hybrid_flipped_mldsa87_bit", f.NegativeCases.HybridFlippedMLDSA87Bit, mcrypto.ErrBadSignature)
	checkNegativeRelease("expired_delegation", f.NegativeCases.ExpiredDelegation, mcrypto.ErrDelegationExpired)
	checkNegativeRelease("revoked_delegation", f.NegativeCases.RevokedDelegation, mcrypto.ErrDelegationRevoked)
	checkNegativeRelease("delegated_key_change", f.NegativeCases.DelegatedKeyChange, mcrypto.ErrDelegatedKeyChange)

	// VerifyStoredRelease allows serving a previously-valid release whose wall-clock delegation expired.
	if _, storedErr := mcrypto.VerifyStoredRelease(f.NegativeCases.ExpiredDelegation.SignedRelease, f.Hub, keys, &last1); storedErr != nil {
		t.Fatalf("VerifyStoredRelease on expired-wall-clock stored release failed: %v", storedErr)
	}

	// COSE duplicate map key & trailing bytes must be rejected.
	if _, _, dupErr := mcrypto.ParseCOSEKey(mustHex(t, f.NegativeCases.COSEDuplicateKeyHex)); !errors.Is(dupErr, mcrypto.ErrMalformed) {
		t.Fatalf("cose_duplicate_key_hex: got err=%v, want ErrMalformed", dupErr)
	}
	if _, _, trailErr := mcrypto.ParseCOSEKey(mustHex(t, f.NegativeCases.COSETrailingBytesHex)); !errors.Is(trailErr, mcrypto.ErrMalformed) {
		t.Fatalf("cose_trailing_bytes_hex: got err=%v, want ErrMalformed", trailErr)
	}
}

func TestParityT3Overlay(t *testing.T) {
	type t3OverlayFixture struct {
		SchemaVersion      uint32 `json:"schema_version"`
		SyntheticOnly      bool   `json:"synthetic_only"`
		Algorithm          string `json:"algorithm"`
		OID                string `json:"oid"`
		ContextHex         string `json:"context_hex"`
		SeedHex            string `json:"seed_hex"`
		RawVerifyingKeyLen int    `json:"raw_verifying_key_len"`
		SPKIPrefixHex      string `json:"spki_prefix_hex"`
		SPKIDerLen         int    `json:"spki_der_len"`
		SPKIDerB64URL      string `json:"spki_der_b64url"`
		Fingerprint        string `json:"fingerprint"`
		Challenge          string `json:"challenge"`
		Instance           string `json:"instance"`
		Handshake          struct {
			PayloadUTF8     string `json:"payload_utf8"`
			SignatureB64URL string `json:"signature_b64url"`
			SignatureLen    int    `json:"signature_len"`
		} `json:"handshake"`
		Response struct {
			URL             string `json:"url"`
			Status          uint16 `json:"status"`
			ContentType     string `json:"content_type"`
			BodyUTF8        string `json:"body_utf8"`
			BodySHA256Hex   string `json:"body_sha256_hex"`
			PayloadUTF8     string `json:"payload_utf8"`
			SignatureB64URL string `json:"signature_b64url"`
			SignatureLen    int    `json:"signature_len"`
		} `json:"response"`
		NegativeCases struct {
			TamperedPayloadUTF8 string `json:"tampered_payload_utf8"`
			FlippedSignatureB64 string `json:"flipped_signature_b64url"`
			WrongPrefixSPKIB64  string `json:"wrong_prefix_spki_b64url"`
		} `json:"negative_cases"`
	}

	var f t3OverlayFixture
	readParityFixture(t, "t3_overlay.json", &f)

	if f.SchemaVersion != 1 || !f.SyntheticOnly || f.ContextHex != "" {
		t.Fatalf("unexpected t3_overlay fixture metadata")
	}
	if !bytes.Equal(mustHex(t, f.SPKIPrefixHex), mcrypto.T3OverlaySPKIPrefix[:]) {
		t.Fatalf("SPKI prefix mismatch")
	}

	signer, err := mcrypto.NewT3OverlaySignerFromSeed(mustHex(t, f.SeedHex))
	if err != nil {
		t.Fatalf("NewT3OverlaySignerFromSeed: %v", err)
	}
	defer signer.Zero()

	if len(signer.PublicKeySPKIDER()) != f.SPKIDerLen {
		t.Fatalf("SPKI DER len = %d, want %d", len(signer.PublicKeySPKIDER()), f.SPKIDerLen)
	}
	if signer.PublicKeyB64URL() != f.SPKIDerB64URL {
		t.Fatalf("SPKI b64url mismatch")
	}
	if signer.Fingerprint() != f.Fingerprint {
		t.Fatalf("fingerprint = %q, want %q", signer.Fingerprint(), f.Fingerprint)
	}
	if !mcrypto.ValidT3Challenge(f.Challenge) {
		t.Fatalf("expected valid challenge")
	}

	// Handshake proof payload & deterministic signature byte-for-byte parity.
	hsPayload, err := mcrypto.T3HandshakeProofPayload(f.Challenge, f.Instance)
	if err != nil {
		t.Fatalf("T3HandshakeProofPayload: %v", err)
	}
	if string(hsPayload) != f.Handshake.PayloadUTF8 {
		t.Fatalf("handshake payload mismatch:\ngot:  %s\nwant: %s", string(hsPayload), f.Handshake.PayloadUTF8)
	}
	if !mcrypto.VerifyT3OverlayProof(f.SPKIDerB64URL, hsPayload, f.Handshake.SignatureB64URL) {
		t.Fatalf("Rust handshake ML-DSA-44 signature failed verification")
	}
	goHSSig, err := signer.SignDeterministic(hsPayload)
	if err != nil {
		t.Fatalf("SignDeterministic handshake: %v", err)
	}
	if goHSSig != f.Handshake.SignatureB64URL {
		t.Fatalf("Go deterministic ML-DSA-44 handshake signature does not match Rust golden bytes")
	}

	// Response proof payload (unescaped `&`) & deterministic signature parity.
	if got := mcrypto.SHA256Hex([]byte(f.Response.BodyUTF8)); got != f.Response.BodySHA256Hex {
		t.Fatalf("body sha256 = %q, want %q", got, f.Response.BodySHA256Hex)
	}
	respPayload, err := mcrypto.T3ResponseProofPayload(
		f.Challenge,
		f.Instance,
		f.Response.URL,
		f.Response.Status,
		f.Response.ContentType,
		f.Response.BodySHA256Hex,
	)
	if err != nil {
		t.Fatalf("T3ResponseProofPayload: %v", err)
	}
	if string(respPayload) != f.Response.PayloadUTF8 {
		t.Fatalf("response payload mismatch:\ngot:  %s\nwant: %s", string(respPayload), f.Response.PayloadUTF8)
	}
	if !mcrypto.VerifyT3OverlayProof(f.SPKIDerB64URL, respPayload, f.Response.SignatureB64URL) {
		t.Fatalf("Rust response ML-DSA-44 signature failed verification")
	}
	goRespSig, err := signer.SignDeterministic(respPayload)
	if err != nil {
		t.Fatalf("SignDeterministic response: %v", err)
	}
	if goRespSig != f.Response.SignatureB64URL {
		t.Fatalf("Go deterministic ML-DSA-44 response signature does not match Rust golden bytes")
	}
	// Hedged signature round-trip.
	hedgedSig, err := signer.Sign(respPayload)
	if err != nil {
		t.Fatalf("Sign hedged: %v", err)
	}
	if !mcrypto.VerifyT3OverlayProof(f.SPKIDerB64URL, respPayload, hedgedSig) {
		t.Fatalf("Go hedged ML-DSA-44 signature failed verification")
	}

	// Negative cases.
	if mcrypto.VerifyT3OverlayProof(f.SPKIDerB64URL, []byte(f.NegativeCases.TamperedPayloadUTF8), f.Handshake.SignatureB64URL) {
		t.Fatalf("tampered payload must be rejected")
	}
	if mcrypto.VerifyT3OverlayProof(f.SPKIDerB64URL, hsPayload, f.NegativeCases.FlippedSignatureB64) {
		t.Fatalf("flipped signature must be rejected")
	}
	if mcrypto.VerifyT3OverlayProof(f.NegativeCases.WrongPrefixSPKIB64, hsPayload, f.Handshake.SignatureB64URL) {
		t.Fatalf("wrong SPKI prefix must be rejected")
	}
}

func TestParityAgeKeystoreAndCookieVault(t *testing.T) {
	type fixtureCookie struct {
		Name  string `json:"name"`
		Path  string `json:"path"`
		Value string `json:"value"`
	}
	type ageKeystoreFixture struct {
		SchemaVersion             uint32          `json:"schema_version"`
		SyntheticOnly             bool            `json:"synthetic_only"`
		PQIdentity                string          `json:"pq_identity"`
		PQRecipient               string          `json:"pq_recipient"`
		PQIdentityFileText        string          `json:"pq_identity_file_text"`
		PQKeyName                 string          `json:"pq_key_name"`
		PQPlaintext               string          `json:"pq_plaintext"`
		PQCiphertextB64           string          `json:"pq_ciphertext_b64"`
		LegacyIdentity            string          `json:"legacy_identity"`
		LegacyRecipient           string          `json:"legacy_recipient"`
		LegacyIdentityFileText    string          `json:"legacy_identity_file_text"`
		LegacyKeyName             string          `json:"legacy_key_name"`
		LegacyPlaintext           string          `json:"legacy_plaintext"`
		LegacyCiphertextB64       string          `json:"legacy_ciphertext_b64"`
		ScryptPassphrase          string          `json:"scrypt_passphrase"`
		BundleEntry1Name          string          `json:"bundle_entry_1_name"`
		BundleEntry1Value         string          `json:"bundle_entry_1_value"`
		BundleEntry2Name          string          `json:"bundle_entry_2_name"`
		BundleEntry2Value         string          `json:"bundle_entry_2_value"`
		ScryptBundlePlaintextB64  string          `json:"scrypt_bundle_plaintext_b64"`
		ScryptBundleCiphertextB64 string          `json:"scrypt_bundle_ciphertext_b64"`
		CookieVaultDomain         string          `json:"cookie_vault_domain"`
		CookieVaultEntryName      string          `json:"cookie_vault_entry_name"`
		CookieVaultCookies        []fixtureCookie `json:"cookie_vault_cookies"`
		CookieVaultPlaintextB64   string          `json:"cookie_vault_plaintext_b64"`
		CookieVaultCiphertextB64  string          `json:"cookie_vault_ciphertext_b64"`
	}

	var f ageKeystoreFixture
	readParityFixture(t, "age_keystore.json", &f)

	// 1. Hybrid PQ age (`mlkem768x25519`).
	pqIDs, err := mcrypto.ParseAgeIdentityFile([]byte(f.PQIdentityFileText))
	if err != nil || len(pqIDs) != 1 {
		t.Fatalf("ParseAgeIdentityFile (PQ): len=%d err=%v", len(pqIDs), err)
	}
	pqCT := mustStdB64(t, f.PQCiphertextB64)
	pqPlain, err := mcrypto.AgeDecrypt(pqCT, pqIDs...)
	if err != nil {
		t.Fatalf("AgeDecrypt (PQ): %v", err)
	}
	defer pqPlain.Zero()
	if string(pqPlain.Bytes()) != f.PQPlaintext {
		t.Fatalf("PQ plaintext = %q, want %q", string(pqPlain.Bytes()), f.PQPlaintext)
	}
	// Go PQ encrypt -> decrypt round-trip.
	pqRec, err := mcrypto.ParseAgeRecipient(f.PQRecipient)
	if err != nil {
		t.Fatalf("ParseAgeRecipient (PQ): %v", err)
	}
	goPQCT, err := mcrypto.AgeEncrypt([]byte(f.PQPlaintext), pqRec)
	if err != nil {
		t.Fatalf("AgeEncrypt (PQ): %v", err)
	}
	if !bytes.Contains(goPQCT, []byte("-> mlkem768x25519 ")) {
		t.Fatalf("Go PQ ciphertext missing mlkem768x25519 stanza")
	}
	goPQDec, err := mcrypto.AgeDecrypt(goPQCT, pqIDs...)
	if err != nil {
		t.Fatalf("AgeDecrypt (Go PQ): %v", err)
	}
	defer goPQDec.Zero()
	if string(goPQDec.Bytes()) != f.PQPlaintext {
		t.Fatalf("Go PQ round-trip mismatch")
	}

	// 2. Legacy X25519 age.
	legacyIDs, err := mcrypto.ParseAgeIdentityFile([]byte(f.LegacyIdentityFileText))
	if err != nil || len(legacyIDs) != 1 {
		t.Fatalf("ParseAgeIdentityFile (legacy): len=%d err=%v", len(legacyIDs), err)
	}
	legacyCT := mustStdB64(t, f.LegacyCiphertextB64)
	legacyPlain, err := mcrypto.AgeDecrypt(legacyCT, legacyIDs...)
	if err != nil {
		t.Fatalf("AgeDecrypt (legacy): %v", err)
	}
	defer legacyPlain.Zero()
	if string(legacyPlain.Bytes()) != f.LegacyPlaintext {
		t.Fatalf("legacy plaintext = %q, want %q", string(legacyPlain.Bytes()), f.LegacyPlaintext)
	}
	// Cross-identity negative checks.
	if _, decErr := mcrypto.AgeDecrypt(pqCT, legacyIDs...); !errors.Is(decErr, mcrypto.ErrAgeDecryptFailed) {
		t.Fatalf("legacy identity decrypting PQ ciphertext: got %v, want ErrAgeDecryptFailed", decErr)
	}
	if _, decErr := mcrypto.AgeDecrypt(legacyCT, pqIDs...); !errors.Is(decErr, mcrypto.ErrAgeDecryptFailed) {
		t.Fatalf("PQ identity decrypting legacy ciphertext: got %v, want ErrAgeDecryptFailed", decErr)
	}
	// Go legacy X25519 encrypt -> decrypt round-trip.
	legacyRec, err := mcrypto.ParseAgeRecipient(f.LegacyRecipient)
	if err != nil {
		t.Fatalf("ParseAgeRecipient (legacy): %v", err)
	}
	goLegacyCT, err := mcrypto.AgeEncrypt([]byte(f.LegacyPlaintext), legacyRec)
	if err != nil {
		t.Fatalf("AgeEncrypt (legacy): %v", err)
	}
	goLegacyDec, err := mcrypto.AgeDecrypt(goLegacyCT, legacyIDs...)
	if err != nil {
		t.Fatalf("AgeDecrypt (Go legacy): %v", err)
	}
	defer goLegacyDec.Zero()
	if string(goLegacyDec.Bytes()) != f.LegacyPlaintext {
		t.Fatalf("Go legacy round-trip mismatch")
	}

	// 3. Scrypt backup bundle (`mixtape-keystore-bundle 1\n`).
	scryptCT := mustStdB64(t, f.ScryptBundleCiphertextB64)
	expectedBundlePlain := mustStdB64(t, f.ScryptBundlePlaintextB64)

	if _, decErr := mcrypto.AgeDecryptPassphrase(scryptCT, "wrong-passphrase"); !errors.Is(decErr, mcrypto.ErrAgeDecryptFailed) {
		t.Fatalf("wrong passphrase returned %v, want ErrAgeDecryptFailed", decErr)
	}
	bundlePlain, err := mcrypto.AgeDecryptPassphrase(scryptCT, f.ScryptPassphrase)
	if err != nil {
		t.Fatalf("AgeDecryptPassphrase: %v", err)
	}
	defer bundlePlain.Zero()
	if !bytes.Equal(bundlePlain.Bytes(), expectedBundlePlain) {
		t.Fatalf("decrypted scrypt bundle plaintext mismatch")
	}
	entries, err := mcrypto.DecodeKeystoreBundle(bundlePlain.Bytes())
	if err != nil {
		t.Fatalf("DecodeKeystoreBundle: %v", err)
	}
	if len(entries) != 2 ||
		entries[0].Name != f.BundleEntry1Name || string(entries[0].Value.Bytes()) != f.BundleEntry1Value ||
		entries[1].Name != f.BundleEntry2Name || string(entries[1].Value.Bytes()) != f.BundleEntry2Value {
		t.Fatalf("decoded bundle entries mismatch: %+v", entries)
	}
	reencodedBundle, err := mcrypto.EncodeKeystoreBundle(entries)
	if err != nil {
		t.Fatalf("EncodeKeystoreBundle: %v", err)
	}
	defer reencodedBundle.Zero()
	for i := range entries {
		entries[i].Value.Zero()
	}
	if !bytes.Equal(reencodedBundle.Bytes(), expectedBundlePlain) {
		t.Fatalf("reencoded keystore bundle does not match Rust golden bytes")
	}
	// Truncated bundle rejected.
	if _, truncErr := mcrypto.DecodeKeystoreBundle(expectedBundlePlain[:len(expectedBundlePlain)-1]); !errors.Is(truncErr, mcrypto.ErrNotABundle) {
		t.Fatalf("truncated bundle returned %v, want ErrNotABundle", truncErr)
	}
	// Go scrypt encrypt -> decrypt round-trip.
	goScryptCT, err := mcrypto.AgeEncryptPassphrase(reencodedBundle.Bytes(), f.ScryptPassphrase)
	if err != nil {
		t.Fatalf("AgeEncryptPassphrase: %v", err)
	}
	goScryptPlain, err := mcrypto.AgeDecryptPassphrase(goScryptCT, f.ScryptPassphrase)
	if err != nil {
		t.Fatalf("AgeDecryptPassphrase (Go): %v", err)
	}
	defer goScryptPlain.Zero()
	if !bytes.Equal(goScryptPlain.Bytes(), expectedBundlePlain) {
		t.Fatalf("Go scrypt round-trip mismatch")
	}

	// 4. PQ Cookie vault (`mixtape-cookies 1\n` + 32-hex SHA-256 entry name).
	if got := mcrypto.CookieVaultEntryName(f.CookieVaultDomain); got != f.CookieVaultEntryName {
		t.Fatalf("CookieVaultEntryName = %q, want %q", got, f.CookieVaultEntryName)
	}
	expectedVaultPlain := mustStdB64(t, f.CookieVaultPlaintextB64)
	vaultCT := mustStdB64(t, f.CookieVaultCiphertextB64)
	vaultPlain, err := mcrypto.AgeDecrypt(vaultCT, pqIDs...)
	if err != nil {
		t.Fatalf("AgeDecrypt (cookie vault): %v", err)
	}
	defer vaultPlain.Zero()
	if !bytes.Equal(vaultPlain.Bytes(), expectedVaultPlain) {
		t.Fatalf("decrypted cookie vault plaintext mismatch")
	}
	cookies, err := mcrypto.DecodeCookieVault(f.CookieVaultDomain, vaultPlain.Bytes())
	if err != nil {
		t.Fatalf("DecodeCookieVault: %v", err)
	}
	if len(cookies) != len(f.CookieVaultCookies) {
		t.Fatalf("decoded cookie count = %d, want %d", len(cookies), len(f.CookieVaultCookies))
	}
	for i, want := range f.CookieVaultCookies {
		if cookies[i].Name != want.Name || cookies[i].Path != want.Path || string(cookies[i].Value.Bytes()) != want.Value {
			t.Fatalf("cookie[%d] mismatch: got (%q,%q,%q), want (%q,%q,%q)",
				i, cookies[i].Name, cookies[i].Path, string(cookies[i].Value.Bytes()), want.Name, want.Path, want.Value)
		}
	}
	reencodedVault, err := mcrypto.EncodeCookieVault(f.CookieVaultDomain, cookies)
	if err != nil {
		t.Fatalf("EncodeCookieVault: %v", err)
	}
	defer reencodedVault.Zero()
	for i := range cookies {
		cookies[i].Value.Zero()
	}
	if !bytes.Equal(reencodedVault.Bytes(), expectedVaultPlain) {
		t.Fatalf("reencoded cookie vault does not match Rust golden bytes")
	}
	// Wrong domain & truncated cookie vault rejected.
	if _, domErr := mcrypto.DecodeCookieVault("other.example.test", expectedVaultPlain); !errors.Is(domErr, mcrypto.ErrNotACookieVault) {
		t.Fatalf("wrong domain cookie vault returned %v, want ErrNotACookieVault", domErr)
	}
	if _, truncErr := mcrypto.DecodeCookieVault(f.CookieVaultDomain, expectedVaultPlain[:len(expectedVaultPlain)-1]); !errors.Is(truncErr, mcrypto.ErrNotACookieVault) {
		t.Fatalf("truncated cookie vault returned %v, want ErrNotACookieVault", truncErr)
	}
}

func TestParityPasskeysStore(t *testing.T) {
	type expectedKey struct {
		CredIDB64URL        string  `json:"cred_id_b64url"`
		CredIDHex           string  `json:"cred_id_hex"`
		Name                string  `json:"name"`
		Alg                 string  `json:"alg"`
		PublicKeySEC1B64URL string  `json:"public_key_sec1_b64url"`
		PublicKeySEC1Hex    string  `json:"public_key_sec1_hex"`
		SignCount           uint32  `json:"sign_count"`
		Added               uint64  `json:"added"`
		LastUsed            *uint64 `json:"last_used"`
		AddedBy             *string `json:"added_by"`
		Announced           bool    `json:"announced"`
	}
	type passkeysExpectedFixture struct {
		SchemaVersion   uint32        `json:"schema_version"`
		SyntheticOnly   bool          `json:"synthetic_only"`
		Origin          string        `json:"origin"`
		RPID            string        `json:"rp_id"`
		UserID          string        `json:"user_id"`
		Keys            []expectedKey `json:"keys"`
		SampleAssertion struct {
			ChallengeHex string            `json:"challenge_hex"`
			Assertion    mcrypto.Assertion `json:"assertion"`
		} `json:"sample_assertion"`
	}

	storeRaw := readParityFixture(t, "passkeys_store.json", nil)
	var exp passkeysExpectedFixture
	readParityFixture(t, "passkeys_expected.json", &exp)

	storeFile, err := mcrypto.ParseWebAuthnRSStoreFile(storeRaw)
	if err != nil {
		t.Fatalf("ParseWebAuthnRSStoreFile: %v", err)
	}
	if storeFile.UserID != exp.UserID {
		t.Fatalf("user_id = %q, want %q", storeFile.UserID, exp.UserID)
	}

	keys, err := mcrypto.ParseWebAuthnRSStore(storeRaw)
	if err != nil {
		t.Fatalf("ParseWebAuthnRSStore: %v", err)
	}
	if len(keys) != len(exp.Keys) || len(keys) != 1 {
		t.Fatalf("keys len = %d, want %d", len(keys), len(exp.Keys))
	}
	k := keys[0]
	want := exp.Keys[0]
	if k.CredentialID != want.CredIDB64URL ||
		hex.EncodeToString(k.CredentialIDRaw) != want.CredIDHex ||
		k.Name != want.Name ||
		string(k.Alg) != want.Alg ||
		k.PublicKeyB64URL != want.PublicKeySEC1B64URL ||
		hex.EncodeToString(k.PublicKey) != want.PublicKeySEC1Hex ||
		k.SignCount != want.SignCount ||
		k.Added != want.Added ||
		k.Announced != want.Announced {
		t.Fatalf("parsed StoredPasskey mismatch:\ngot:  %+v\nwant: %+v", k, want)
	}
	if (k.LastUsed == nil) != (want.LastUsed == nil) || (k.LastUsed != nil && want.LastUsed != nil && *k.LastUsed != *want.LastUsed) {
		t.Fatalf("last_used mismatch")
	}
	if (k.AddedBy == nil) != (want.AddedBy == nil) || (k.AddedBy != nil && want.AddedBy != nil && *k.AddedBy != *want.AddedBy) {
		t.Fatalf("added_by mismatch")
	}

	// Verify sample assertion & monotonic sign_count progression (stored 7 -> incoming 8).
	chal := mustHex(t, exp.SampleAssertion.ChallengeHex)
	nextCount, err := k.VerifyAssertion(chal, exp.RPID, exp.Origin, exp.SampleAssertion.Assertion)
	if err != nil {
		t.Fatalf("VerifyAssertion on passkeys_store sample: %v", err)
	}
	if nextCount != want.SignCount+1 {
		t.Fatalf("nextCount = %d, want %d", nextCount, want.SignCount+1)
	}

	// Monotonic sign_count enforcement: replay (8 <= 8) and rollback (7 <= 8) rejected; synced passkey (0) allowed.
	k.SignCount = nextCount
	if _, replayErr := k.VerifyAssertion(chal, exp.RPID, exp.Origin, exp.SampleAssertion.Assertion); !errors.Is(replayErr, mcrypto.ErrSignCountReplay) {
		t.Fatalf("replayed sign_count returned %v, want ErrSignCountReplay", replayErr)
	}
	if _, rollbackErr := mcrypto.CheckAndAdvanceSignCount(8, 7); !errors.Is(rollbackErr, mcrypto.ErrSignCountReplay) {
		t.Fatalf("rolled-back sign_count returned %v, want ErrSignCountReplay", rollbackErr)
	}
	if got, syncErr := mcrypto.CheckAndAdvanceSignCount(8, 0); syncErr != nil || got != 8 {
		t.Fatalf("synced passkey sign_count=0: got=%d err=%v, want 8 nil", got, syncErr)
	}

	// Also verify legacy webauthn-rs 0.6 Ed25519 (EC_OKP) key extraction.
	edSeed := sha256.Sum256([]byte("mixtape-webauthn-rs-ed25519-test"))
	edPriv := ed25519.NewKeyFromSeed(edSeed[:])
	edPub := edPriv[ed25519.SeedSize:]
	edStoreJSON := fmt.Sprintf(`{
		"user_id": "11111111-2222-4333-8444-555555555555",
		"keys": [{
			"name": "Ed25519 Key",
			"added": 1700000000,
			"last_used": null,
			"sign_count": 0,
			"passkey": {
				"cred": {
					"cred_id": %q,
					"cred": {
						"type_": "EDDSA",
						"key": {
							"EC_OKP": {
								"curve": "ED25519",
								"x": %q
							}
						}
					}
				}
			}
		}]
	}`, mcrypto.EncodeBase64URL([]byte("ed25519-cred-id")), mcrypto.EncodeBase64URL(edPub))
	edKeys, err := mcrypto.ParseWebAuthnRSStore([]byte(edStoreJSON))
	if err != nil || len(edKeys) != 1 || edKeys[0].Alg != mcrypto.KeyAlgEdDSA || !bytes.Equal(edKeys[0].PublicKey, edPub) {
		t.Fatalf("ParseWebAuthnRSStore (Ed25519) failed: len=%d err=%v", len(edKeys), err)
	}
}

func TestParityDesktopVault(t *testing.T) {
	type desktopVaultFixture struct {
		SchemaVersion      uint32                   `json:"schema_version"`
		SyntheticOnly      bool                     `json:"synthetic_only"`
		PIN                string                   `json:"pin"`
		WrongPIN           string                   `json:"wrong_pin"`
		KDF                mcrypto.KDFParams        `json:"kdf"`
		PINCheckCanaryUTF8 string                   `json:"pin_check_canary_utf8"`
		PINCheckAADUTF8    string                   `json:"pin_check_aad_utf8"`
		CredentialAADHex   string                   `json:"credential_aad_hex"`
		VaultFile          mcrypto.DesktopVaultFile `json:"vault_file"`
		Expected           struct {
			RPID                string `json:"rp_id"`
			CredentialID        string `json:"credential_id"`
			UserID              string `json:"user_id"`
			SignCount           uint32 `json:"sign_count"`
			CreatedAt           uint64 `json:"created_at"`
			PublicKeyCOSEB64URL string `json:"public_key_cose_b64url"`
			PublicKeySEC1B64URL string `json:"public_key_sec1_b64url"`
			PublicKeySEC1Hex    string `json:"public_key_sec1_hex"`
			P256ScalarHex       string `json:"p256_scalar_hex"`
			PKCS8DERB64URL      string `json:"pkcs8_der_b64url"`
		} `json:"expected"`
		SampleAssertion struct {
			Origin       string            `json:"origin"`
			ChallengeHex string            `json:"challenge_hex"`
			Assertion    mcrypto.Assertion `json:"assertion"`
		} `json:"sample_assertion"`
	}

	var f desktopVaultFixture
	readParityFixture(t, "desktop_vault.json", &f)

	if f.VaultFile.Version != mcrypto.DesktopVaultVersion || f.VaultFile.PINCheck == nil || len(f.VaultFile.Credentials) != 1 {
		t.Fatalf("unexpected desktop vault structure")
	}
	if f.PINCheckCanaryUTF8 != mcrypto.DesktopPINCheckCanary || f.PINCheckAADUTF8 != mcrypto.DesktopPINCheckAAD {
		t.Fatalf("PIN check constants mismatch")
	}
	if f.KDF != mcrypto.DesktopProductionKDF {
		t.Fatalf("KDF mismatch: %+v", f.KDF)
	}

	// 1. PIN check canary verification (right PIN passes, wrong PIN fails).
	if err := mcrypto.VerifyDesktopPINCheck(*f.VaultFile.PINCheck, f.PIN); err != nil {
		t.Fatalf("VerifyDesktopPINCheck (right PIN): %v", err)
	}
	if err := mcrypto.VerifyDesktopPINCheck(*f.VaultFile.PINCheck, f.WrongPIN); !errors.Is(err, mcrypto.ErrDesktopWrongPIN) {
		t.Fatalf("VerifyDesktopPINCheck (wrong PIN): got %v, want ErrDesktopWrongPIN", err)
	}

	// 2. Credential AAD & PKCS#8 P-256 private key decryption.
	cred := f.VaultFile.Credentials[0]
	aad := mcrypto.DesktopCredentialAAD(cred.RPID, cred.CredentialID)
	if hex.EncodeToString(aad) != f.CredentialAADHex {
		t.Fatalf("credential AAD mismatch:\ngot:  %s\nwant: %s", hex.EncodeToString(aad), f.CredentialAADHex)
	}
	if _, _, err := mcrypto.DecryptDesktopCredentialKey(cred, f.WrongPIN); !errors.Is(err, mcrypto.ErrDesktopWrongPIN) {
		t.Fatalf("DecryptDesktopCredentialKey (wrong PIN): got %v, want ErrDesktopWrongPIN", err)
	}

	priv, pkcs8, err := mcrypto.DecryptDesktopCredentialKey(cred, f.PIN)
	if err != nil {
		t.Fatalf("DecryptDesktopCredentialKey (right PIN): %v", err)
	}
	defer pkcs8.Zero()

	if mcrypto.EncodeBase64URL(pkcs8.Bytes()) != f.Expected.PKCS8DERB64URL {
		t.Fatalf("decrypted PKCS#8 DER does not match Rust golden bytes")
	}
	rawScalar, err := priv.Bytes()
	if err != nil {
		t.Fatalf("priv.Bytes(): %v", err)
	}
	defer clear(rawScalar)
	if hex.EncodeToString(rawScalar) != f.Expected.P256ScalarHex {
		t.Fatalf("P-256 scalar mismatch:\ngot:  %s\nwant: %s", hex.EncodeToString(rawScalar), f.Expected.P256ScalarHex)
	}
	sec1, err := priv.PublicKey.Bytes()
	if err != nil {
		t.Fatalf("priv.PublicKey.Bytes(): %v", err)
	}
	if hex.EncodeToString(sec1) != f.Expected.PublicKeySEC1Hex || mcrypto.EncodeBase64URL(sec1) != f.Expected.PublicKeySEC1B64URL {
		t.Fatalf("decrypted public key SEC1 mismatch")
	}

	// Verify COSE_Key in vault matches SEC1.
	coseBytes, err := mcrypto.DecodeBase64URL(cred.PublicKeyCOSE)
	if err != nil {
		t.Fatalf("decode COSE: %v", err)
	}
	alg, coseSEC1, err := mcrypto.ParseCOSEKey(coseBytes)
	if err != nil || alg != mcrypto.KeyAlgES256 || !bytes.Equal(coseSEC1, sec1) {
		t.Fatalf("vault COSE_Key mismatch: alg=%q err=%v", alg, err)
	}

	// 3. Verify Rust's sample WebAuthn assertion & Go-signed assertion round-trip.
	sampleChal := mustHex(t, f.SampleAssertion.ChallengeHex)
	if vErr := mcrypto.VerifyAssertion(sec1, mcrypto.KeyAlgES256, sampleChal, cred.RPID, f.SampleAssertion.Origin, f.SampleAssertion.Assertion); vErr != nil {
		t.Fatalf("VerifyAssertion on Rust desktop_vault sample: %v", vErr)
	}
	goAssertion, err := mcrypto.SignDesktopAssertion(priv, cred.CredentialID, cred.RPID, f.SampleAssertion.Origin, sampleChal, cred.SignCount+1)
	if err != nil {
		t.Fatalf("SignDesktopAssertion: %v", err)
	}
	if vErr := mcrypto.VerifyAssertion(sec1, mcrypto.KeyAlgES256, sampleChal, cred.RPID, f.SampleAssertion.Origin, goAssertion); vErr != nil {
		t.Fatalf("VerifyAssertion on Go-signed desktop assertion: %v", vErr)
	}

	// 4. EncryptDesktopBlob / DecryptDesktopBlob round-trip & AAD mismatch rejection (fast testing KDF).
	rtBlob, err := mcrypto.EncryptDesktopBlob(pkcs8.Bytes(), f.PIN, aad, mcrypto.DesktopTestingKDF)
	if err != nil {
		t.Fatalf("EncryptDesktopBlob: %v", err)
	}
	rtPlain, err := mcrypto.DecryptDesktopBlob(rtBlob, f.PIN, aad)
	if err != nil {
		t.Fatalf("DecryptDesktopBlob: %v", err)
	}
	defer rtPlain.Zero()
	if !bytes.Equal(rtPlain.Bytes(), pkcs8.Bytes()) {
		t.Fatalf("desktop vault round-trip plaintext mismatch")
	}
	if _, aadErr := mcrypto.DecryptDesktopBlob(rtBlob, f.PIN, []byte("wrong-aad")); !errors.Is(aadErr, mcrypto.ErrDesktopWrongPIN) {
		t.Fatalf("wrong AAD returned %v, want ErrDesktopWrongPIN", aadErr)
	}
	// DoS KDF bounds check.
	if kdfErr := mcrypto.ValidateKDFParams(mcrypto.KDFParams{MCostKiB: 512, TCost: 1, PCost: 1}); !errors.Is(kdfErr, mcrypto.ErrDesktopBadKDFParams) {
		t.Fatalf("too-small KDF memory accepted: %v", kdfErr)
	}
	if kdfErr := mcrypto.ValidateKDFParams(mcrypto.KDFParams{MCostKiB: 300_000, TCost: 1, PCost: 1}); !errors.Is(kdfErr, mcrypto.ErrDesktopBadKDFParams) {
		t.Fatalf("excessive KDF memory accepted: %v", kdfErr)
	}
}

func TestParityArtifactsShare(t *testing.T) {
	type artifactsShareFixture struct {
		SchemaVersion uint32 `json:"schema_version"`
		SyntheticOnly bool   `json:"synthetic_only"`
		GrantSecs     uint64 `json:"grant_secs"`
		PBKDF2        struct {
			Password         string                       `json:"password"`
			WrongPassword    string                       `json:"wrong_password"`
			ProductionRounds uint32                       `json:"production_rounds"`
			PasswordHash     mcrypto.ArtifactPasswordHash `json:"password_hash"`
		} `json:"pbkdf2"`
		ShareToken struct {
			RawHex    string `json:"raw_hex"`
			B64URL    string `json:"b64url"`
			SHA256Hex string `json:"sha256_hex"`
		} `json:"share_token"`
		UnlockGrant struct {
			GrantKeyHex string `json:"grant_key_hex"`
			Link        struct {
				ID      string `json:"id"`
				PWEpoch uint32 `json:"pw_epoch"`
			} `json:"link"`
			Now          uint64 `json:"now"`
			Expiry       uint64 `json:"expiry"`
			MACInputHex  string `json:"mac_input_hex"`
			MACHex       string `json:"mac_hex"`
			GrantB64URL  string `json:"grant_b64url"`
			ValidAt      uint64 `json:"valid_at"`
			ExpiredAt    uint64 `json:"expired_at"`
			TooEarlyAt   uint64 `json:"too_early_at"`
			WrongPWEpoch uint32 `json:"wrong_pw_epoch"`
		} `json:"unlock_grant"`
		PreviewGrant struct {
			GrantKeyHex string `json:"grant_key_hex"`
			Site        string `json:"site"`
			OtherSite   string `json:"other_site"`
			Now         uint64 `json:"now"`
			Expiry      uint64 `json:"expiry"`
			MACInputHex string `json:"mac_input_hex"`
			MACHex      string `json:"mac_hex"`
			GrantB64URL string `json:"grant_b64url"`
			ValidAt     uint64 `json:"valid_at"`
			ExpiredAt   uint64 `json:"expired_at"`
		} `json:"preview_grant"`
	}

	var f artifactsShareFixture
	readParityFixture(t, "artifacts_share.json", &f)

	if f.GrantSecs != mcrypto.ArtifactGrantSecs || f.PBKDF2.ProductionRounds != mcrypto.ArtifactPBKDF2ProductionRounds {
		t.Fatalf("constants mismatch")
	}

	// 1. PBKDF2-HMAC-SHA256 (600,000 rounds).
	derived, err := mcrypto.HashArtifactPasswordWithSalt(f.PBKDF2.Password, f.PBKDF2.PasswordHash.Salt, f.PBKDF2.PasswordHash.Iters)
	if err != nil {
		t.Fatalf("HashArtifactPasswordWithSalt: %v", err)
	}
	if derived != f.PBKDF2.PasswordHash {
		t.Fatalf("PBKDF2 hash mismatch:\ngot:  %x\nwant: %x", derived.Hash, f.PBKDF2.PasswordHash.Hash)
	}
	if !mcrypto.VerifyArtifactPassword(f.PBKDF2.Password, f.PBKDF2.PasswordHash) {
		t.Fatalf("VerifyArtifactPassword rejected valid password")
	}
	if mcrypto.VerifyArtifactPassword(f.PBKDF2.WrongPassword, f.PBKDF2.PasswordHash) {
		t.Fatalf("VerifyArtifactPassword accepted wrong password")
	}

	// 2. Share token shape & SHA-256.
	if mcrypto.EncodeBase64URL(mustHex(t, f.ShareToken.RawHex)) != f.ShareToken.B64URL {
		t.Fatalf("share token b64url mismatch")
	}
	if !mcrypto.ValidArtifactTokenShape(f.ShareToken.B64URL) {
		t.Fatalf("ValidArtifactTokenShape returned false")
	}
	if mcrypto.ValidArtifactTokenShape("too-short") {
		t.Fatalf("ValidArtifactTokenShape accepted short token")
	}
	tokDigest := mcrypto.ArtifactTokenHash(f.ShareToken.B64URL)
	if hex.EncodeToString(tokDigest[:]) != f.ShareToken.SHA256Hex {
		t.Fatalf("share token sha256 mismatch")
	}

	// 3. Unlock grant HMAC-SHA256.
	var unlockKey [32]byte
	copy(unlockKey[:], mustHex(t, f.UnlockGrant.GrantKeyHex))
	if got := hex.EncodeToString(mcrypto.ArtifactUnlockMACInput(f.UnlockGrant.Link.ID, f.UnlockGrant.Expiry, f.UnlockGrant.Link.PWEpoch)); got != f.UnlockGrant.MACInputHex {
		t.Fatalf("unlock MAC input mismatch:\ngot:  %s\nwant: %s", got, f.UnlockGrant.MACInputHex)
	}
	unlockMAC := mcrypto.ArtifactUnlockMAC(unlockKey, f.UnlockGrant.Link.ID, f.UnlockGrant.Expiry, f.UnlockGrant.Link.PWEpoch)
	if hex.EncodeToString(unlockMAC[:]) != f.UnlockGrant.MACHex {
		t.Fatalf("unlock MAC mismatch")
	}
	goUnlockGrant := mcrypto.MakeArtifactUnlockGrant(unlockKey, f.UnlockGrant.Link.ID, f.UnlockGrant.Link.PWEpoch, f.UnlockGrant.Now)
	if goUnlockGrant != f.UnlockGrant.GrantB64URL {
		t.Fatalf("unlock grant = %q, want %q", goUnlockGrant, f.UnlockGrant.GrantB64URL)
	}
	if !mcrypto.CheckArtifactUnlockGrant(unlockKey, f.UnlockGrant.Link.ID, f.UnlockGrant.Link.PWEpoch, f.UnlockGrant.GrantB64URL, f.UnlockGrant.ValidAt) {
		t.Fatalf("unlock grant should be valid at valid_at")
	}
	if mcrypto.CheckArtifactUnlockGrant(unlockKey, f.UnlockGrant.Link.ID, f.UnlockGrant.Link.PWEpoch, f.UnlockGrant.GrantB64URL, f.UnlockGrant.ExpiredAt) {
		t.Fatalf("unlock grant must fail at expired_at")
	}
	if mcrypto.CheckArtifactUnlockGrant(unlockKey, f.UnlockGrant.Link.ID, f.UnlockGrant.Link.PWEpoch, f.UnlockGrant.GrantB64URL, f.UnlockGrant.TooEarlyAt) {
		t.Fatalf("unlock grant must fail at too_early_at")
	}
	if mcrypto.CheckArtifactUnlockGrant(unlockKey, f.UnlockGrant.Link.ID, f.UnlockGrant.WrongPWEpoch, f.UnlockGrant.GrantB64URL, f.UnlockGrant.ValidAt) {
		t.Fatalf("unlock grant must fail with wrong pw_epoch")
	}

	// 4. Preview grant HMAC-SHA256 & cross-domain isolation.
	var previewKey [32]byte
	copy(previewKey[:], mustHex(t, f.PreviewGrant.GrantKeyHex))
	if got := hex.EncodeToString(mcrypto.ArtifactPreviewMACInput(f.PreviewGrant.Site, f.PreviewGrant.Expiry)); got != f.PreviewGrant.MACInputHex {
		t.Fatalf("preview MAC input mismatch:\ngot:  %s\nwant: %s", got, f.PreviewGrant.MACInputHex)
	}
	previewMAC := mcrypto.ArtifactPreviewMAC(previewKey, f.PreviewGrant.Site, f.PreviewGrant.Expiry)
	if hex.EncodeToString(previewMAC[:]) != f.PreviewGrant.MACHex {
		t.Fatalf("preview MAC mismatch")
	}
	goPreviewGrant := mcrypto.MakeArtifactPreviewGrant(previewKey, f.PreviewGrant.Site, f.PreviewGrant.Now)
	if goPreviewGrant != f.PreviewGrant.GrantB64URL {
		t.Fatalf("preview grant = %q, want %q", goPreviewGrant, f.PreviewGrant.GrantB64URL)
	}
	if !mcrypto.CheckArtifactPreviewGrant(previewKey, f.PreviewGrant.Site, f.PreviewGrant.GrantB64URL, f.PreviewGrant.ValidAt) {
		t.Fatalf("preview grant should be valid at valid_at")
	}
	if mcrypto.CheckArtifactPreviewGrant(previewKey, f.PreviewGrant.OtherSite, f.PreviewGrant.GrantB64URL, f.PreviewGrant.ValidAt) {
		t.Fatalf("preview grant must fail for other_site")
	}
	if mcrypto.CheckArtifactPreviewGrant(previewKey, f.PreviewGrant.Site, f.PreviewGrant.GrantB64URL, f.PreviewGrant.ExpiredAt) {
		t.Fatalf("preview grant must fail at expired_at")
	}
	// Cross-domain checks: unlock grant never passes as preview grant and vice versa.
	if mcrypto.CheckArtifactPreviewGrant(previewKey, f.UnlockGrant.Link.ID, f.UnlockGrant.GrantB64URL, f.UnlockGrant.ValidAt) {
		t.Fatalf("unlock grant accepted as preview grant")
	}
	if mcrypto.CheckArtifactUnlockGrant(previewKey, "preview:"+f.PreviewGrant.Site, f.UnlockGrant.Link.PWEpoch, f.PreviewGrant.GrantB64URL, f.PreviewGrant.ValidAt) {
		t.Fatalf("preview grant accepted as unlock grant")
	}

	// Overflow-free expiry check near math.MaxUint64 (Nit #4).
	const nearMaxNow = math.MaxUint64 - 10
	const nearMaxExpiry = math.MaxUint64 - 5
	encodeRawGrant := func(expiry uint64, mac [32]byte) string {
		var raw [40]byte
		binary.BigEndian.PutUint64(raw[:8], expiry)
		copy(raw[8:], mac[:])
		return mcrypto.EncodeBase64URL(raw[:])
	}
	nearMaxUnlockMAC := mcrypto.ArtifactUnlockMAC(unlockKey, f.UnlockGrant.Link.ID, nearMaxExpiry, f.UnlockGrant.Link.PWEpoch)
	nearMaxUnlockGrant := encodeRawGrant(nearMaxExpiry, nearMaxUnlockMAC)
	if !mcrypto.CheckArtifactUnlockGrant(unlockKey, f.UnlockGrant.Link.ID, f.UnlockGrant.Link.PWEpoch, nearMaxUnlockGrant, nearMaxNow) {
		t.Fatalf("overflow-free unlock grant near MaxUint64 was rejected")
	}
	nearMaxPreviewMAC := mcrypto.ArtifactPreviewMAC(previewKey, f.PreviewGrant.Site, nearMaxExpiry)
	nearMaxPreviewGrant := encodeRawGrant(nearMaxExpiry, nearMaxPreviewMAC)
	if !mcrypto.CheckArtifactPreviewGrant(previewKey, f.PreviewGrant.Site, nearMaxPreviewGrant, nearMaxNow) {
		t.Fatalf("overflow-free preview grant near MaxUint64 was rejected")
	}
	tooFarNow := uint64(math.MaxUint64 - mcrypto.ArtifactGrantSecs - 100)
	if mcrypto.CheckArtifactUnlockGrant(unlockKey, f.UnlockGrant.Link.ID, f.UnlockGrant.Link.PWEpoch, nearMaxUnlockGrant, tooFarNow) {
		t.Fatalf("grant exceeding ArtifactGrantSecs near MaxUint64 was accepted")
	}
}

func TestManifestValidationAndTrustGateInvariants(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	sec1, err := priv.PublicKey.Bytes()
	if err != nil {
		t.Fatalf("PublicKey.Bytes: %v", err)
	}
	const (
		hub    = "https://hub.example.ts.net:7443"
		origin = "https://hub.example.ts.net:7443"
		rpID   = "hub.example.ts.net"
		now    = uint64(1700000100)
	)
	credID := mcrypto.EncodeBase64URL([]byte("test-owner-cred"))
	ownerKey := mcrypto.OwnerKey{
		CredentialID: credID,
		Alg:          string(mcrypto.KeyAlgES256),
		PublicKey:    mcrypto.EncodeBase64URL(sec1),
		Name:         "Test Key",
	}
	keys := []mcrypto.OwnerKey{ownerKey}
	validCommit := strings.Repeat("a", 40)
	validTree := strings.Repeat("b", 40)
	validSHA256 := strings.Repeat("c", 64)

	signRawManifest := func(t *testing.T, number uint64, rawJSON []byte) mcrypto.SignedRelease {
		t.Helper()
		digest := sha256.Sum256(rawJSON)
		assertion, signErr := mcrypto.SignDesktopAssertion(priv, credID, rpID, origin, digest[:], 1)
		if signErr != nil {
			t.Fatalf("SignDesktopAssertion: %v", signErr)
		}
		return mcrypto.SignedRelease{
			Number:    number,
			Manifest:  mcrypto.EncodeBase64URL(rawJSON),
			Signature: &assertion,
		}
	}

	baseFields := func() map[string]any {
		return map[string]any{
			"format":  1,
			"number":  1,
			"created": now - 10,
			"hub":     hub,
			"sources": []any{
				map[string]any{
					"id":     map[string]any{"kind": "knowledge"},
					"commit": validCommit,
					"tree":   validTree,
				},
			},
			"owner_keys": []any{
				map[string]any{
					"credential_id": ownerKey.CredentialID,
					"alg":           ownerKey.Alg,
					"public_key":    ownerKey.PublicKey,
					"name":          ownerKey.Name,
				},
			},
		}
	}

	// Valid manifest with SHA-256 commit/tree and valid project source + project ref passes.
	validMap := baseFields()
	validMap["sources"] = []any{
		map[string]any{"id": map[string]any{"kind": "knowledge"}, "commit": validCommit, "tree": validTree},
		map[string]any{"id": map[string]any{"kind": "project", "name": "demo-app"}, "commit": validSHA256, "tree": validSHA256},
	}
	validMap["projects"] = []any{
		map[string]any{"name": "demo-app", "remote": "git@example.test:owner/demo-app.git"},
	}
	validRaw, err := json.Marshal(validMap)
	if err != nil {
		t.Fatalf("marshal valid manifest: %v", err)
	}
	if _, vErr := mcrypto.VerifyReleaseAt(signRawManifest(t, 1, validRaw), hub, keys, nil, now, nil); vErr != nil {
		t.Fatalf("valid manifest with SHA-256 hashes and project slug rejected: %v", vErr)
	}

	cases := []struct {
		name    string
		mutate  func(m map[string]any)
		wantErr error
	}{
		{
			name: "path-traversal project ref slug",
			mutate: func(m map[string]any) {
				m["projects"] = []any{map[string]any{"name": "../../.ssh", "remote": "git@example.test:o/r.git"}}
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "path-traversal project source slug",
			mutate: func(m map[string]any) {
				m["sources"] = []any{
					map[string]any{"id": map[string]any{"kind": "project", "name": "../../.ssh"}, "commit": validCommit, "tree": validTree},
				}
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "knowledge source with non-empty name",
			mutate: func(m map[string]any) {
				m["sources"] = []any{
					map[string]any{"id": map[string]any{"kind": "knowledge", "name": "extra"}, "commit": validCommit, "tree": validTree},
				}
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "public-skills source with empty name key",
			mutate: func(m map[string]any) {
				m["sources"] = []any{
					map[string]any{"id": map[string]any{"kind": "public-skills", "name": ""}, "commit": validCommit, "tree": validTree},
				}
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "invalid SourceID.Kind",
			mutate: func(m map[string]any) {
				m["sources"] = []any{
					map[string]any{"id": map[string]any{"kind": "evil"}, "commit": validCommit, "tree": validTree},
				}
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "invalid Commit hex (uppercase)",
			mutate: func(m map[string]any) {
				m["sources"] = []any{
					map[string]any{"id": map[string]any{"kind": "knowledge"}, "commit": strings.Repeat("A", 40), "tree": validTree},
				}
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "invalid Commit hex (short)",
			mutate: func(m map[string]any) {
				m["sources"] = []any{
					map[string]any{"id": map[string]any{"kind": "knowledge"}, "commit": "deadbeef", "tree": validTree},
				}
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "invalid Tree hex (non-hex)",
			mutate: func(m map[string]any) {
				m["sources"] = []any{
					map[string]any{"id": map[string]any{"kind": "knowledge"}, "commit": validCommit, "tree": strings.Repeat("g", 40)},
				}
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "omitted created",
			mutate: func(m map[string]any) {
				delete(m, "created")
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "created null",
			mutate: func(m map[string]any) {
				m["created"] = nil
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "omitted format",
			mutate: func(m map[string]any) {
				delete(m, "format")
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "format zero",
			mutate: func(m map[string]any) {
				m["format"] = 0
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "format newer than supported",
			mutate: func(m map[string]any) {
				m["format"] = 2
			},
			wantErr: mcrypto.ErrNewerFormat,
		},
		{
			name: "omitted sources",
			mutate: func(m map[string]any) {
				delete(m, "sources")
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "sources null",
			mutate: func(m map[string]any) {
				m["sources"] = nil
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "omitted owner_keys",
			mutate: func(m map[string]any) {
				delete(m, "owner_keys")
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
		{
			name: "projects null",
			mutate: func(m map[string]any) {
				m["projects"] = nil
			},
			wantErr: mcrypto.ErrManifestInvalid,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := baseFields()
			tc.mutate(m)
			raw, mErr := json.Marshal(m)
			if mErr != nil {
				t.Fatalf("marshal %s: %v", tc.name, mErr)
			}
			signed := signRawManifest(t, 1, raw)
			if _, vErr := mcrypto.VerifyRelease(signed, keys, origin, rpID); !errors.Is(vErr, tc.wantErr) {
				t.Fatalf("VerifyRelease(%s): got %v, want %v", tc.name, vErr, tc.wantErr)
			}
			if _, vErr := mcrypto.VerifyReleaseAt(signed, hub, keys, nil, now, nil); !errors.Is(vErr, tc.wantErr) {
				t.Fatalf("VerifyReleaseAt(%s): got %v, want %v", tc.name, vErr, tc.wantErr)
			}
		})
	}

	// Verify delegated release with omitted created cannot default to 0 and bypass delegation expiry.
	delKP, err := mcrypto.GenerateHybridReleaseKeypair()
	if err != nil {
		t.Fatalf("GenerateHybridReleaseKeypair: %v", err)
	}
	defer delKP.Zero()
	delAlg := string(mcrypto.KeyAlgEd25519MLDSA87)
	expAt := now + 3600
	del := mcrypto.Delegation{
		Format:            mcrypto.ReleaseFormat,
		Hub:               hub,
		DelegatePublicKey: delKP.PublicKeyB64URL(),
		DelegateAlg:       &delAlg,
		IssuedAt:          now - 10,
		ExpiresAt:         &expAt,
		Scope:             mcrypto.DelegationScopeFull,
	}
	delBytes, err := mcrypto.MarshalCanonicalJSON(del)
	if err != nil {
		t.Fatalf("MarshalCanonicalJSON delegation: %v", err)
	}
	delChal := mcrypto.DelegationChallenge(delBytes)
	delAssertion, err := mcrypto.SignDesktopAssertion(priv, credID, rpID, origin, delChal[:], 2)
	if err != nil {
		t.Fatalf("SignDesktopAssertion delegation: %v", err)
	}
	noCreatedMap := baseFields()
	delete(noCreatedMap, "created")
	noCreatedRaw, err := json.Marshal(noCreatedMap)
	if err != nil {
		t.Fatalf("marshal noCreated: %v", err)
	}
	noCreatedDigest := sha256.Sum256(noCreatedRaw)
	delSig, err := delKP.Sign(noCreatedDigest[:])
	if err != nil {
		t.Fatalf("delKP.Sign: %v", err)
	}
	delegatedRelease := mcrypto.SignedRelease{
		Number:   1,
		Manifest: mcrypto.EncodeBase64URL(noCreatedRaw),
		Delegated: &mcrypto.DelegatedSignature{
			Delegation: mcrypto.SignedDelegation{
				Bytes:     mcrypto.JSONByteArray(delBytes),
				Signature: delAssertion,
			},
			Signature: mcrypto.EncodeBase64URL(delSig),
		},
	}
	if _, vErr := mcrypto.VerifyReleaseAt(delegatedRelease, hub, keys, nil, now, nil); !errors.Is(vErr, mcrypto.ErrManifestInvalid) {
		t.Fatalf("delegated release with omitted created: got %v, want ErrManifestInvalid", vErr)
	}

	// Direct Manifest.Check programmatic checks.
	progValid := mcrypto.Manifest{
		Format:    mcrypto.ReleaseFormat,
		Number:    1,
		Created:   now,
		Hub:       hub,
		Sources:   []mcrypto.Source{{ID: mcrypto.SourceID{Kind: "knowledge"}, Commit: validCommit, Tree: validTree}},
		OwnerKeys: keys,
	}
	badSlugManifest := progValid
	badSlugManifest.Projects = []mcrypto.ProjectRef{{Name: "../../.ssh", Remote: "git@example.test:o/r.git"}}
	if cErr := badSlugManifest.Check(hub, nil); !errors.Is(cErr, mcrypto.ErrManifestInvalid) {
		t.Fatalf("Manifest.Check path-traversal project slug: got %v, want ErrManifestInvalid", cErr)
	}
	badFormatZero := progValid
	badFormatZero.Format = 0
	if cErr := badFormatZero.Check(hub, nil); !errors.Is(cErr, mcrypto.ErrManifestInvalid) {
		t.Fatalf("Manifest.Check format=0: got %v, want ErrManifestInvalid", cErr)
	}
}

func TestVerifiedReleaseAccessorsDeepClone(t *testing.T) {
	type releasesSubset struct {
		Hub        string `json:"hub"`
		Now        uint64 `json:"now"`
		OwnerES256 struct {
			OwnerKey      mcrypto.OwnerKey      `json:"owner_key"`
			SignedRelease mcrypto.SignedRelease `json:"signed_release"`
		} `json:"owner_es256"`
		ClassicalEd25519Legacy struct {
			SignedRelease mcrypto.SignedRelease `json:"signed_release"`
		} `json:"classical_ed25519_legacy"`
	}
	var f releasesSubset
	readParityFixture(t, "releases.json", &f)

	keys := []mcrypto.OwnerKey{f.OwnerES256.OwnerKey}
	vrOwner, err := mcrypto.VerifyReleaseAt(f.OwnerES256.SignedRelease, f.Hub, keys, nil, f.Now, nil)
	if err != nil {
		t.Fatalf("VerifyReleaseAt owner: %v", err)
	}

	// Mutate every slice, map, and pointer in Manifest().
	m1 := vrOwner.Manifest()
	if m1.Sources[0].Remote == nil || m1.DelegationsNotBefore == nil || m1.ClientBuilds["linux-x86_64"].Version == nil {
		t.Fatalf("expected fixture manifest pointers to be populated")
	}
	origCommit := m1.Sources[0].Commit
	origRemote := *m1.Sources[0].Remote
	origKeyName := m1.OwnerKeys[0].Name
	origProject := m1.Projects[0].Name
	origNotBefore := *m1.DelegationsNotBefore
	origVersion := *m1.ClientBuilds["linux-x86_64"].Version

	m1.Sources[0].Commit = "tampered"
	*m1.Sources[0].Remote = "https://evil.example/repo.git"
	m1.OwnerKeys[0].Name = "tampered"
	m1.Projects[0].Name = "../../.ssh"
	*m1.DelegationsNotBefore = 0
	*m1.ClientBuilds["linux-x86_64"].Version = "9.9.9"
	m1.ClientBuilds["injected"] = mcrypto.ClientBuild{SHA256: "bad"}

	m2 := vrOwner.Manifest()
	if m2.Sources[0].Remote == nil || m2.DelegationsNotBefore == nil || m2.ClientBuilds["linux-x86_64"].Version == nil {
		t.Fatalf("expected cloned manifest pointers to remain populated")
	}
	if m2.Sources[0].Commit != origCommit ||
		*m2.Sources[0].Remote != origRemote ||
		m2.OwnerKeys[0].Name != origKeyName ||
		m2.Projects[0].Name != origProject ||
		*m2.DelegationsNotBefore != origNotBefore ||
		*m2.ClientBuilds["linux-x86_64"].Version != origVersion ||
		len(m2.ClientBuilds) != 2 {
		t.Fatalf("mutating returned Manifest() corrupted VerifiedRelease internal state")
	}

	// Mutate Signed() pointer on owner release.
	s1 := vrOwner.Signed()
	if s1.Signature == nil {
		t.Fatalf("expected non-nil owner Signature")
	}
	origSig := s1.Signature.Signature
	s1.Signature.Signature = "tampered"
	s2 := vrOwner.Signed()
	if s2.Signature == nil || s2.Signature.Signature != origSig {
		t.Fatalf("mutating returned Signed() corrupted VerifiedRelease internal state")
	}

	// Mutate TrustLevel().ExpiresAt and Signed().Delegated.Delegation.Bytes on delegated release.
	last2 := uint64(2)
	vrDel, err := mcrypto.VerifyReleaseAt(f.ClassicalEd25519Legacy.SignedRelease, f.Hub, keys, &last2, f.Now, nil)
	if err != nil {
		t.Fatalf("VerifyReleaseAt delegated: %v", err)
	}
	tl1 := vrDel.TrustLevel()
	if tl1.ExpiresAt == nil {
		t.Fatalf("expected non-nil ExpiresAt on legacy delegated fixture")
	}
	origExp := *tl1.ExpiresAt
	*tl1.ExpiresAt = 0
	tl2 := vrDel.TrustLevel()
	if tl2.ExpiresAt == nil || *tl2.ExpiresAt != origExp {
		t.Fatalf("mutating returned TrustLevel().ExpiresAt corrupted VerifiedRelease internal state")
	}
	sd1 := vrDel.Signed()
	if sd1.Delegated == nil || len(sd1.Delegated.Delegation.Bytes) == 0 {
		t.Fatalf("expected non-nil delegated bytes")
	}
	origByte0 := sd1.Delegated.Delegation.Bytes[0]
	sd1.Delegated.Delegation.Bytes[0] ^= 0xff
	sd2 := vrDel.Signed()
	if sd2.Delegated == nil || sd2.Delegated.Delegation.Bytes[0] != origByte0 {
		t.Fatalf("mutating returned Signed().Delegated.Delegation.Bytes corrupted VerifiedRelease")
	}
}

func TestWebAuthnRSStoreHardening(t *testing.T) {
	edSeed := sha256.Sum256([]byte("mixtape-webauthn-rs-hardening-ed25519"))
	edPriv := ed25519.NewKeyFromSeed(edSeed[:])
	edPubB64 := mcrypto.EncodeBase64URL(edPriv[ed25519.SeedSize:])

	const (
		ecX = "AhfmF_C2RDkoJ4-WmZ5pojpPLBUr321s32bluAKC1O0"
		ecY = "GUp968uXcS0t2jyoWqh2Wlb0X8dYWZZS8ol8ZTBuV5Q"
	)

	// 1. Legacy sign_count: 0 with passkey.cred.counter: 42 -> SignCount == 42.
	legacyCounterJSON := fmt.Sprintf(`{
		"user_id": "11111111-2222-4333-8444-555555555555",
		"keys": [{
			"name": "Legacy Counter Key",
			"added": 1700000000,
			"sign_count": 0,
			"passkey": {
				"cred": {
					"cred_id": "EREREREREREREREREREREQ",
					"counter": 42,
					"cred": {
						"type_": "ES256",
						"key": {
							"EC_EC2": {
								"curve": "SECP256R1",
								"x": %q,
								"y": %q
							}
						}
					}
				}
			}
		}]
	}`, ecX, ecY)
	keys, err := mcrypto.ParseWebAuthnRSStore([]byte(legacyCounterJSON))
	if err != nil {
		t.Fatalf("ParseWebAuthnRSStore (legacy counter=42): %v", err)
	}
	if len(keys) != 1 || keys[0].SignCount != 42 {
		t.Fatalf("expected SignCount == 42, got %+v", keys)
	}

	// 2. Dual EC_EC2 + EC_OKP rejected.
	dualKeyJSON := fmt.Sprintf(`{
		"user_id": "11111111-2222-4333-8444-555555555555",
		"keys": [{
			"name": "Dual Key",
			"added": 1700000000,
			"sign_count": 1,
			"passkey": {
				"cred": {
					"cred_id": "EREREREREREREREREREREQ",
					"counter": 1,
					"cred": {
						"type_": "ES256",
						"key": {
							"EC_EC2": {"curve": "SECP256R1", "x": %q, "y": %q},
							"EC_OKP": {"curve": "ED25519", "x": %q}
						}
					}
				}
			}
		}]
	}`, ecX, ecY, edPubB64)
	if _, err := mcrypto.ParseWebAuthnRSStore([]byte(dualKeyJSON)); err == nil {
		t.Fatalf("expected dual EC_EC2+EC_OKP entry to be rejected")
	}

	// 3. Mismatched type_ ("RS256", "EDDSA") with EC_EC2 rejected, and "ES256" with EC_OKP rejected.
	for _, badType := range []string{"RS256", "EDDSA", ""} {
		badEC2JSON := fmt.Sprintf(`{
			"user_id": "11111111-2222-4333-8444-555555555555",
			"keys": [{
				"name": "Bad Type Key",
				"added": 1700000000,
				"sign_count": 1,
				"passkey": {
					"cred": {
						"cred_id": "EREREREREREREREREREREQ",
						"counter": 1,
						"cred": {
							"type_": %q,
							"key": {
								"EC_EC2": {"curve": "SECP256R1", "x": %q, "y": %q}
							}
						}
					}
				}
			}]
		}`, badType, ecX, ecY)
		if _, err := mcrypto.ParseWebAuthnRSStore([]byte(badEC2JSON)); err == nil {
			t.Fatalf("expected EC_EC2 with type_=%q to be rejected", badType)
		}
	}
	badOKPJSON := fmt.Sprintf(`{
		"user_id": "11111111-2222-4333-8444-555555555555",
		"keys": [{
			"name": "Bad OKP Type Key",
			"added": 1700000000,
			"sign_count": 1,
			"passkey": {
				"cred": {
					"cred_id": "EREREREREREREREREREREQ",
					"counter": 1,
					"cred": {
						"type_": "ES256",
						"key": {
							"EC_OKP": {"curve": "ED25519", "x": %q}
						}
					}
				}
			}
		}]
	}`, edPubB64)
	if _, err := mcrypto.ParseWebAuthnRSStore([]byte(badOKPJSON)); err == nil {
		t.Fatalf("expected EC_OKP with type_=ES256 to be rejected")
	}
}

func TestWebAuthnStrictClientDataNullAndOversizedDER(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	sec1, err := priv.PublicKey.Bytes()
	if err != nil {
		t.Fatalf("PublicKey.Bytes: %v", err)
	}
	const (
		rpID   = "hub.example.ts.net"
		origin = "https://hub.example.ts.net:7443"
	)
	chal := sha256.Sum256([]byte("strict-client-data-null-test"))
	chalB64 := mcrypto.EncodeBase64URL(chal[:])
	rpHash := sha256.Sum256([]byte(rpID))
	authData := make([]byte, 37)
	copy(authData[:32], rpHash[:])
	authData[32] = 0x05 // UP | UV
	binary.BigEndian.PutUint32(authData[33:37], 1)

	signWithClientData := func(t *testing.T, clientDataJSON []byte) mcrypto.Assertion {
		t.Helper()
		clientHash := sha256.Sum256(clientDataJSON)
		msg := append(append([]byte(nil), authData...), clientHash[:]...)
		digest := sha256.Sum256(msg)
		sigDER, signErr := ecdsa.SignASN1(rand.Reader, priv, digest[:])
		if signErr != nil {
			t.Fatalf("ecdsa.SignASN1: %v", signErr)
		}
		return mcrypto.Assertion{
			CredentialID:      mcrypto.EncodeBase64URL([]byte("cred")),
			AuthenticatorData: mcrypto.EncodeBase64URL(authData),
			ClientDataJSON:    mcrypto.EncodeBase64URL(clientDataJSON),
			Signature:         mcrypto.EncodeBase64URL(sigDER),
		}
	}

	// Nit #1: JSON null for type, challenge, or origin must be rejected as ErrMalformed.
	nullCases := []struct {
		name string
		json string
	}{
		{"type null", fmt.Sprintf(`{"type":null,"challenge":%q,"origin":%q}`, chalB64, origin)},
		{"challenge null", fmt.Sprintf(`{"type":"webauthn.get","challenge":null,"origin":%q}`, origin)},
		{"origin null", fmt.Sprintf(`{"type":"webauthn.get","challenge":%q,"origin":null}`, chalB64)},
	}
	for _, tc := range nullCases {
		t.Run(tc.name, func(t *testing.T) {
			assertion := signWithClientData(t, []byte(tc.json))
			if vErr := mcrypto.VerifyAssertion(sec1, mcrypto.KeyAlgES256, chal[:], rpID, origin, assertion); !errors.Is(vErr, mcrypto.ErrMalformed) {
				t.Fatalf("VerifyAssertion(%s): got %v, want ErrMalformed", tc.name, vErr)
			}
		})
	}

	// Nit #2: Valid ASN.1 DER sequence longer than 72 bytes must be rejected upfront as ErrMalformed.
	bigVal := new(big.Int).Lsh(big.NewInt(1), 320) // 41-byte integer -> 88-byte DER sequence (> 72)
	oversizedDER, err := asn1.Marshal(struct{ R, S *big.Int }{R: bigVal, S: bigVal})
	if err != nil {
		t.Fatalf("asn1.Marshal oversized: %v", err)
	}
	if len(oversizedDER) <= 72 {
		t.Fatalf("expected oversized DER > 72 bytes, got %d", len(oversizedDER))
	}
	oversizedAssertion := mcrypto.Assertion{
		CredentialID:      mcrypto.EncodeBase64URL([]byte("cred")),
		AuthenticatorData: mcrypto.EncodeBase64URL(authData),
		ClientDataJSON:    mcrypto.EncodeBase64URL([]byte(fmt.Sprintf(`{"type":"webauthn.get","challenge":%q,"origin":%q}`, chalB64, origin))),
		Signature:         mcrypto.EncodeBase64URL(oversizedDER),
	}
	if vErr := mcrypto.VerifyAssertion(sec1, mcrypto.KeyAlgES256, chal[:], rpID, origin, oversizedAssertion); !errors.Is(vErr, mcrypto.ErrMalformed) {
		t.Fatalf("oversized DER (%d bytes): got %v, want ErrMalformed", len(oversizedDER), vErr)
	}
}
