package crypto

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"filippo.io/edwards25519"
)

type testSSHSigOptions struct {
	version        uint32
	namespace      string
	reserved       []byte
	hashAlg        string
	pubKeyType     string
	pubKeyOverride []byte
	pubTrailing    []byte
	sigType        string
	sigOverride    []byte
	sigTrailing    []byte
	blobTrailing   []byte
	pemType        string
	pemHeaders     map[string]string
	pemPrefix      []byte
	pemSuffix      []byte
}

func testAppendSSHString(t *testing.T, dst, data []byte) []byte {
	t.Helper()
	out, err := appendSSHString(dst, data)
	if err != nil {
		t.Fatalf("append ssh string: %v", err)
	}
	return out
}

func testFormatSSHEd25519PubKey(t *testing.T, pub ed25519.PublicKey, comment string) string {
	t.Helper()
	var blob []byte
	blob = testAppendSSHString(t, blob, []byte("ssh-ed25519"))
	blob = testAppendSSHString(t, blob, pub)
	encoded := base64.StdEncoding.EncodeToString(blob)
	if comment == "" {
		return "ssh-ed25519 " + encoded
	}
	return "ssh-ed25519 " + encoded + " " + comment
}

func testSignSSHSIG(t *testing.T, priv ed25519.PrivateKey, msg []byte, opts testSSHSigOptions) []byte {
	t.Helper()

	if opts.version == 0 {
		opts.version = 1
	}
	if opts.namespace == "" {
		opts.namespace = PublicReleaseNamespace
	}
	if opts.hashAlg == "" {
		opts.hashAlg = "sha512"
	}
	if opts.pubKeyType == "" {
		opts.pubKeyType = "ssh-ed25519"
	}
	if opts.sigType == "" {
		opts.sigType = "ssh-ed25519"
	}
	if opts.pemType == "" {
		opts.pemType = "SSH SIGNATURE"
	}

	pub := opts.pubKeyOverride
	if pub == nil {
		var ok bool
		pub, ok = priv.Public().(ed25519.PublicKey)
		if !ok {
			t.Fatal("failed to extract Ed25519 public key")
		}
	}

	var digest []byte
	switch opts.hashAlg {
	case "sha512":
		sum := sha512.Sum512(msg)
		digest = sum[:]
	case "sha256":
		sum := sha256.Sum256(msg)
		digest = sum[:]
	default:
		sum := sha256.Sum256(msg)
		digest = sum[:]
	}

	var payload []byte
	payload = append(payload, "SSHSIG"...)
	payload = testAppendSSHString(t, payload, []byte(opts.namespace))
	payload = testAppendSSHString(t, payload, opts.reserved)
	payload = testAppendSSHString(t, payload, []byte(opts.hashAlg))
	payload = testAppendSSHString(t, payload, digest)

	rawSig := opts.sigOverride
	if rawSig == nil {
		rawSig = ed25519.Sign(priv, payload)
	}

	var pubBlob []byte
	pubBlob = testAppendSSHString(t, pubBlob, []byte(opts.pubKeyType))
	pubBlob = testAppendSSHString(t, pubBlob, pub)
	pubBlob = append(pubBlob, opts.pubTrailing...)

	var sigBlob []byte
	sigBlob = testAppendSSHString(t, sigBlob, []byte(opts.sigType))
	sigBlob = testAppendSSHString(t, sigBlob, rawSig)
	sigBlob = append(sigBlob, opts.sigTrailing...)

	var blob []byte
	blob = append(blob, "SSHSIG"...)
	blob = binary.BigEndian.AppendUint32(blob, opts.version)
	blob = testAppendSSHString(t, blob, pubBlob)
	blob = testAppendSSHString(t, blob, []byte(opts.namespace))
	blob = testAppendSSHString(t, blob, opts.reserved)
	blob = testAppendSSHString(t, blob, []byte(opts.hashAlg))
	blob = testAppendSSHString(t, blob, sigBlob)
	blob = append(blob, opts.blobTrailing...)

	armored := pem.EncodeToMemory(&pem.Block{
		Type:    opts.pemType,
		Headers: opts.pemHeaders,
		Bytes:   blob,
	})
	var out []byte
	out = append(out, opts.pemPrefix...)
	out = append(out, armored...)
	out = append(out, opts.pemSuffix...)
	return out
}

func testGenerateReleaseKey(t *testing.T, id string, notAfter int64) (ed25519.PrivateKey, PublicReleaseKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	var raw [Ed25519PublicKeyLen]byte
	copy(raw[:], pub)
	return priv, PublicReleaseKey{
		ID:           id,
		SSHPubKey:    testFormatSSHEd25519PubKey(t, pub, id),
		PubKey:       raw,
		NotAfterUnix: notAfter,
	}
}

func TestVerifyPublicRelease_SSHKeygenInterop(t *testing.T) {
	sshKeygenPath, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen not found in PATH")
	}

	tmpDir := t.TempDir()
	tmpRoot, err := os.OpenRoot(tmpDir)
	if err != nil {
		t.Fatalf("open temp root: %v", err)
	}
	defer func() {
		if closeErr := tmpRoot.Close(); closeErr != nil {
			t.Errorf("close temp root: %v", closeErr)
		}
	}()

	keyPath := filepath.Join(tmpDir, "release_ed25519")
	sumsPath := filepath.Join(tmpDir, "SHA256SUMS")
	allowedSignersPath := filepath.Join(tmpDir, "allowed_signers")

	// #nosec G204 -- test invokes system ssh-keygen with fixed flags and t.TempDir paths.
	genCmd := exec.CommandContext(t.Context(), sshKeygenPath, "-q", "-t", "ed25519", "-N", "", "-C", "mixtape-test-release", "-f", keyPath)
	if out, genErr := genCmd.CombinedOutput(); genErr != nil {
		t.Fatalf("ssh-keygen keygen failed: %v\n%s", genErr, out)
	}

	pubLineBytes, err := tmpRoot.ReadFile("release_ed25519.pub")
	if err != nil {
		t.Fatalf("read generated pubkey: %v", err)
	}
	pubLine := strings.TrimSpace(string(pubLineBytes))

	parsedPub, err := ParseSSHED25519PublicKey(pubLine)
	if err != nil {
		t.Fatalf("ParseSSHED25519PublicKey(%q): %v", pubLine, err)
	}

	sumsBytes := []byte(
		"# mixtape-release: v0.2.3\n" +
			"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  mxtp-linux-x86_64\n" +
			"a665a45920422f9d417e4867efdc4fb8a04a1f3fff1fa07e998e86f7f7a27ae3  mxtp-macos-aarch64\n",
	)
	if writeErr := tmpRoot.WriteFile("SHA256SUMS", sumsBytes, 0o600); writeErr != nil {
		t.Fatalf("write SHA256SUMS: %v", writeErr)
	}

	// #nosec G204 -- test invokes system ssh-keygen with fixed flags and t.TempDir paths.
	signCmd := exec.CommandContext(t.Context(), sshKeygenPath, "-Y", "sign", "-f", keyPath, "-n", PublicReleaseNamespace, sumsPath)
	if out, signErr := signCmd.CombinedOutput(); signErr != nil {
		t.Fatalf("ssh-keygen -Y sign failed: %v\n%s", signErr, out)
	}

	sigPath := sumsPath + ".sig"
	sigBytes, err := tmpRoot.ReadFile("SHA256SUMS.sig")
	if err != nil {
		t.Fatalf("read signature file: %v", err)
	}

	allowedLine := fmt.Sprintf("release@mixtape %s\n", pubLine)
	if writeErr := tmpRoot.WriteFile("allowed_signers", []byte(allowedLine), 0o600); writeErr != nil {
		t.Fatalf("write allowed_signers: %v", writeErr)
	}

	// Confirm OpenSSH itself verifies the generated signature.
	// #nosec G204 -- test invokes system ssh-keygen with fixed flags and t.TempDir paths.
	verifyCmd := exec.CommandContext(t.Context(), sshKeygenPath,
		"-Y", "verify",
		"-f", allowedSignersPath,
		"-I", "release@mixtape",
		"-n", PublicReleaseNamespace,
		"-s", sigPath,
	)
	verifyCmd.Stdin = bytes.NewReader(sumsBytes)
	if out, verifyErr := verifyCmd.CombinedOutput(); verifyErr != nil {
		t.Fatalf("ssh-keygen -Y verify failed: %v\n%s", verifyErr, out)
	}

	keys := []PublicReleaseKey{
		{
			ID:        "primary-interop",
			SSHPubKey: pubLine,
			PubKey:    parsedPub,
		},
	}

	gotID, err := VerifyPublicReleaseWithKeys(sumsBytes, sigBytes, "v0.2.3", keys, time.Now())
	if err != nil {
		t.Fatalf("VerifyPublicReleaseWithKeys failed on real ssh-keygen signature: %v", err)
	}
	if gotID != "primary-interop" {
		t.Fatalf("keyID = %q, want %q", gotID, "primary-interop")
	}

	// Also verify pure-Go verifier accepts ssh-keygen -O hashalg=sha256 signatures.
	sums256Path := filepath.Join(tmpDir, "SHA256SUMS.256")
	if writeErr := tmpRoot.WriteFile("SHA256SUMS.256", sumsBytes, 0o600); writeErr != nil {
		t.Fatalf("write SHA256SUMS.256: %v", writeErr)
	}
	// #nosec G204 -- test invokes system ssh-keygen with fixed flags and t.TempDir paths.
	sign256Cmd := exec.CommandContext(t.Context(), sshKeygenPath, "-Y", "sign", "-f", keyPath, "-n", PublicReleaseNamespace, "-O", "hashalg=sha256", sums256Path)
	if out, signErr := sign256Cmd.CombinedOutput(); signErr != nil {
		t.Fatalf("ssh-keygen -Y sign sha256 failed: %v\n%s", signErr, out)
	}
	sig256Bytes, err := tmpRoot.ReadFile("SHA256SUMS.256.sig")
	if err != nil {
		t.Fatalf("read sha256 signature file: %v", err)
	}
	gotID, err = VerifyPublicReleaseWithKeys(sumsBytes, sig256Bytes, "v0.2.3", keys, time.Now())
	if err != nil {
		t.Fatalf("VerifyPublicReleaseWithKeys failed on real ssh-keygen sha256 signature: %v", err)
	}
	if gotID != "primary-interop" {
		t.Fatalf("sha256 keyID = %q, want %q", gotID, "primary-interop")
	}
}

func TestVerifyPublicRelease_PureGoHashAlgsAndRotation(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv1, key1 := testGenerateReleaseKey(t, "primary-2026", now.Add(24*time.Hour).Unix())
	priv2, key2 := testGenerateReleaseKey(t, "standby-2026", 0)
	privExpired, keyExpired := testGenerateReleaseKey(t, "expired-2025", now.Add(-1*time.Second).Unix())
	keys := []PublicReleaseKey{key1, key2, keyExpired}

	sums := []byte("# mixtape-release: v0.2.3\r\nabcd1234  mxtp-linux-x86_64\r\n")

	for _, alg := range []string{"sha512", "sha256"} {
		t.Run("primary_"+alg, func(t *testing.T) {
			sig := testSignSSHSIG(t, priv1, sums, testSSHSigOptions{hashAlg: alg})
			gotID, err := VerifyPublicReleaseWithKeys(sums, sig, "v0.2.3", keys, now)
			if err != nil {
				t.Fatalf("verify failed: %v", err)
			}
			if gotID != "primary-2026" {
				t.Fatalf("keyID = %q, want %q", gotID, "primary-2026")
			}
		})
	}

	t.Run("cold_standby_key", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv2, sums, testSSHSigOptions{hashAlg: "sha512"})
		gotID, err := VerifyPublicReleaseWithKeys(sums, sig, "v0.2.3", keys, now)
		if err != nil {
			t.Fatalf("verify standby key failed: %v", err)
		}
		if gotID != "standby-2026" {
			t.Fatalf("keyID = %q, want %q", gotID, "standby-2026")
		}
	})

	t.Run("boundary_not_after_inclusive", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv1, sums, testSSHSigOptions{})
		atBoundary := time.Unix(key1.NotAfterUnix, 0)
		gotID, err := VerifyPublicReleaseWithKeys(sums, sig, "v0.2.3", keys, atBoundary)
		if err != nil {
			t.Fatalf("key at exact NotAfterUnix should remain valid: %v", err)
		}
		if gotID != "primary-2026" {
			t.Fatalf("keyID = %q, want %q", gotID, "primary-2026")
		}
		pastBoundary := time.Unix(key1.NotAfterUnix+1, 0)
		_, err = VerifyPublicReleaseWithKeys(sums, sig, "v0.2.3", keys, pastBoundary)
		if !errors.Is(err, ErrReleaseSigExpiredKey) {
			t.Fatalf("expected ErrReleaseSigExpiredKey past boundary, got %v", err)
		}
	})

	t.Run("expired_key_rejected", func(t *testing.T) {
		sig := testSignSSHSIG(t, privExpired, sums, testSSHSigOptions{})
		_, err := VerifyPublicReleaseWithKeys(sums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigExpiredKey) {
			t.Fatalf("expected ErrReleaseSigExpiredKey, got %v", err)
		}
	})

	t.Run("ssh_pubkey_only_entry", func(t *testing.T) {
		sshOnlyKeys := []PublicReleaseKey{{ID: "ssh-only", SSHPubKey: key2.SSHPubKey}}
		sig := testSignSSHSIG(t, priv2, sums, testSSHSigOptions{})
		gotID, err := VerifyPublicReleaseWithKeys(sums, sig, "v0.2.3", sshOnlyKeys, now)
		if err != nil {
			t.Fatalf("verify ssh-only key failed: %v", err)
		}
		if gotID != "ssh-only" {
			t.Fatalf("keyID = %q, want %q", gotID, "ssh-only")
		}
	})

	t.Run("raw_pubkey_only_entry", func(t *testing.T) {
		rawOnlyKeys := []PublicReleaseKey{{ID: "raw-only", PubKey: key1.PubKey}}
		sig := testSignSSHSIG(t, priv1, sums, testSSHSigOptions{})
		gotID, err := VerifyPublicReleaseWithKeys(sums, sig, "", rawOnlyKeys, now)
		if err != nil {
			t.Fatalf("verify raw-only key with empty expectedTag failed: %v", err)
		}
		if gotID != "raw-only" {
			t.Fatalf("keyID = %q, want %q", gotID, "raw-only")
		}
	})
}

func TestVerifyPublicRelease_EmptyRegistryFailsClosed(t *testing.T) {
	priv, _ := testGenerateReleaseKey(t, "untrusted", 0)
	sums := []byte("# mixtape-release: v0.2.3\ndeadbeef  mxtp-linux-x86_64\n")
	sig := testSignSSHSIG(t, priv, sums, testSSHSigOptions{})

	if _, err := VerifyPublicReleaseWithKeys(sums, sig, "v0.2.3", nil, time.Now()); !errors.Is(err, ErrReleaseSigNoTrustedKeys) {
		t.Fatalf("VerifyPublicReleaseWithKeys with nil keys: got %v, want ErrReleaseSigNoTrustedKeys", err)
	}
	if _, err := VerifyPublicReleaseWithKeys(sums, sig, "v0.2.3", []PublicReleaseKey{}, time.Now()); !errors.Is(err, ErrReleaseSigNoTrustedKeys) {
		t.Fatalf("VerifyPublicReleaseWithKeys with empty keys: got %v, want ErrReleaseSigNoTrustedKeys", err)
	}
}

func TestVerifyPublicRelease_EmbeddedKeys(t *testing.T) {
	if len(PublicReleaseKeys) != 2 {
		t.Fatalf("expected 2 embedded PublicReleaseKeys (primary-2026, backup-2026), got %d", len(PublicReleaseKeys))
	}

	want := []struct {
		id     string
		sshPub string
		rawHex string
	}{
		{
			id:     "primary-2026",
			sshPub: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILMmndox+/fMAG8SmLoqKFPq7qyUBqy8fsBgd5UL+27a",
			rawHex: "b3269dda31fbf7cc006f1298ba2a2853eaeeac9406acbc7ec06077950bfb6eda",
		},
		{
			id:     "backup-2026",
			sshPub: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMS6j/oKdOh6Fx5WmuTodg3tIfJKChyrQy4/xpDhKA+3",
			rawHex: "c4ba8ffa0a74e87a171e569ae4e8760ded21f24a0a1cab432e3fc690e1280fb7",
		},
	}

	for i, w := range want {
		k := PublicReleaseKeys[i]
		if k.ID != w.id {
			t.Fatalf("PublicReleaseKeys[%d].ID = %q, want %q", i, k.ID, w.id)
		}
		if k.SSHPubKey != w.sshPub {
			t.Fatalf("PublicReleaseKeys[%d].SSHPubKey = %q, want %q", i, k.SSHPubKey, w.sshPub)
		}
		if k.NotAfterUnix != 0 {
			t.Fatalf("PublicReleaseKeys[%d].NotAfterUnix = %d, want 0", i, k.NotAfterUnix)
		}
		parsed, err := ParseSSHED25519PublicKey(k.SSHPubKey)
		if err != nil {
			t.Fatalf("ParseSSHED25519PublicKey(%s): %v", k.ID, err)
		}
		if parsed != k.PubKey {
			t.Fatalf("PublicReleaseKeys[%d] parsed SSH key does not match PubKey", i)
		}
		if gotHex := hex.EncodeToString(k.PubKey[:]); gotHex != w.rawHex {
			t.Fatalf("PublicReleaseKeys[%d] raw hex = %s, want %s", i, gotHex, w.rawHex)
		}
		resolved, err := resolvePublicReleaseKey(k)
		if err != nil || resolved != k.PubKey {
			t.Fatalf("resolvePublicReleaseKey(%s) = (%x, %v)", k.ID, resolved, err)
		}
		if err := validateEd25519PublicKeyStrict(k.PubKey[:]); err != nil {
			t.Fatalf("validateEd25519PublicKeyStrict(%s): %v", k.ID, err)
		}
	}

	// VerifyPublicRelease must fail closed on untrusted keys, empty/tampered signatures, and missing/wrong tags.
	untrustedPriv, _ := testGenerateReleaseKey(t, "untrusted", 0)
	sums := []byte("# mixtape-release: v0.2.3\ne3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  mxtp-linux-x86_64\n")
	untrustedSig := testSignSSHSIG(t, untrustedPriv, sums, testSSHSigOptions{})
	if _, err := VerifyPublicRelease(sums, untrustedSig, "v0.2.3"); !errors.Is(err, ErrReleaseSigUntrustedKey) {
		t.Fatalf("VerifyPublicRelease untrusted key: got %v, want ErrReleaseSigUntrustedKey", err)
	}
	if _, err := VerifyPublicRelease(sums, nil, "v0.2.3"); !errors.Is(err, ErrReleaseSigInvalid) {
		t.Fatalf("VerifyPublicRelease empty sig: got %v, want ErrReleaseSigInvalid", err)
	}
	// Crafted signature claiming to use embedded primary-2026 pubkey with forged sig bytes must fail strict Ed25519 verification.
	forgedSig := testSignSSHSIG(t, untrustedPriv, sums, testSSHSigOptions{
		pubKeyOverride: PublicReleaseKeys[0].PubKey[:],
	})
	if _, err := VerifyPublicRelease(sums, forgedSig, "v0.2.3"); !errors.Is(err, ErrReleaseSigInvalid) {
		t.Fatalf("VerifyPublicRelease forged primary sig: got %v, want ErrReleaseSigInvalid", err)
	}
}

func TestPublicReleaseKeysMatchShellInstallers(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	rootFS, err := os.OpenRoot(repoRoot)
	if err != nil {
		t.Fatalf("open repo root: %v", err)
	}
	defer func() {
		if closeErr := rootFS.Close(); closeErr != nil {
			t.Errorf("close repo root: %v", closeErr)
		}
	}()

	expectedKeys := make(map[string]bool, len(PublicReleaseKeys))
	for _, k := range PublicReleaseKeys {
		expectedKeys[strings.TrimSpace(k.SSHPubKey)] = true
	}

	sshKeyPattern := regexp.MustCompile(`ssh-ed25519\s+[A-Za-z0-9+/=]+`)
	forbiddenOverrides := []string{
		"MIXTAPE_SKIP_SIG",
		"MIXTAPE_SKIP_VERIFY",
		"MIXTAPE_SKIP_SIGNATURE",
		"MIXTAPE_ALLOWED_SIGNERS",
		"MIXTAPE_RELEASE_PUBKEY",
		"MIXTAPE_RELEASE_KEY",
		"SKIP_VERIFY",
		"SKIP_SIG",
		"ALLOWED_SIGNERS",
		"RELEASE_PUBKEY",
	}

	productionInstallers := []string{
		"deploy/get.sh",
		"deploy/install.sh",
		"site/public/install.sh",
	}

	checkFileKeys := func(relPath string, checkNoOverrides bool) {
		t.Helper()
		raw, rErr := rootFS.ReadFile(relPath)
		if rErr != nil {
			t.Fatalf("read %s: %v", relPath, rErr)
		}
		text := string(raw)

		matches := sshKeyPattern.FindAllString(text, -1)
		if len(matches) != len(expectedKeys) {
			t.Fatalf("%s embeds %d ssh-ed25519 keys, want exact count %d (matches=%v)", relPath, len(matches), len(expectedKeys), matches)
		}
		gotKeys := make(map[string]bool, len(matches))
		for _, m := range matches {
			norm := strings.Join(strings.Fields(m), " ")
			if gotKeys[norm] {
				t.Fatalf("%s contains duplicate embedded key %q", relPath, norm)
			}
			gotKeys[norm] = true
			if !expectedKeys[norm] {
				t.Fatalf("%s contains stray embedded key %q not in crypto.PublicReleaseKeys", relPath, norm)
			}
		}
		for wantKey := range expectedKeys {
			if !gotKeys[wantKey] {
				t.Fatalf("%s is missing embedded key %q from crypto.PublicReleaseKeys", relPath, wantKey)
			}
		}

		if checkNoOverrides {
			for _, bad := range forbiddenOverrides {
				if strings.Contains(text, bad) {
					t.Fatalf("%s must not contain trust-override/skip-verification variable %q", relPath, bad)
				}
			}
			envFallbackRe := regexp.MustCompile(`(?i)\$\{?(?:mixtape_)?(?:skip_sig|skip_verify|skip_signature|allowed_signers|release_pubkey|release_key)(?:[:?=-]|\})`)
			if m := envFallbackRe.FindString(text); m != "" && !strings.EqualFold(m, "${allowed_signers}") {
				t.Fatalf("%s must not read trust-override environment variable (%q)", relPath, m)
			}
		}
	}

	for _, relPath := range productionInstallers {
		checkFileKeys(relPath, true)
	}
	// Also keep scripts/sign-release.sh in lockstep with crypto.PublicReleaseKeys.
	checkFileKeys("scripts/sign-release.sh", false)
}

func TestVerifyPublicRelease_AdversarialNegativeCases(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv, key := testGenerateReleaseKey(t, "primary", 0)
	untrustedPriv, _ := testGenerateReleaseKey(t, "attacker", 0)
	keys := []PublicReleaseKey{key}

	validSums := []byte("# mixtape-release: v0.2.3\ne3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  mxtp-linux-x86_64\n")
	validSig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{})

	t.Run("tampered_sums_byte", func(t *testing.T) {
		tampered := append([]byte(nil), validSums...)
		tampered[len(tampered)-2] ^= 0x01
		_, err := VerifyPublicReleaseWithKeys(tampered, validSig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("empty_sums", func(t *testing.T) {
		_, err := VerifyPublicReleaseWithKeys(nil, validSig, "", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("wrong_namespace", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{namespace: "file"})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("wrong_version", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{version: 2})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("non_empty_reserved", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{reserved: []byte("extra")})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("unsupported_hash_alg_sha1", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{hashAlg: "sha1"})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("wrong_tag", func(t *testing.T) {
		_, err := VerifyPublicReleaseWithKeys(validSums, validSig, "v0.2.9", keys, now)
		if !errors.Is(err, ErrReleaseSigTagMismatch) {
			t.Fatalf("got %v, want ErrReleaseSigTagMismatch", err)
		}
	})

	t.Run("missing_tag_header", func(t *testing.T) {
		noHeaderSums := []byte("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  mxtp-linux-x86_64\n")
		sig := testSignSSHSIG(t, priv, noHeaderSums, testSSHSigOptions{})
		_, err := VerifyPublicReleaseWithKeys(noHeaderSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigTagMismatch) {
			t.Fatalf("got %v, want ErrReleaseSigTagMismatch", err)
		}
	})

	t.Run("untrusted_key", func(t *testing.T) {
		sig := testSignSSHSIG(t, untrustedPriv, validSums, testSSHSigOptions{})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigUntrustedKey) {
			t.Fatalf("got %v, want ErrReleaseSigUntrustedKey", err)
		}
	})

	t.Run("trailing_garbage_after_pem", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{pemSuffix: []byte("junk\n")})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("leading_garbage_before_pem", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{pemPrefix: []byte("leading junk\n")})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("double_pem_block_smuggling", func(t *testing.T) {
		smuggled := append([]byte("-----BEGIN SSH SIGNATURE-----\nNOT!VALID!BASE64\n-----END SSH SIGNATURE-----\n"), validSig...)
		_, err := VerifyPublicReleaseWithKeys(validSums, smuggled, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("pem_headers_rejected", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{
			pemHeaders: map[string]string{"Comment": "injected"},
		})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("trailing_garbage_inside_pubkey", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{pubTrailing: []byte{0x00}})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("trailing_garbage_inside_sig", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{sigTrailing: []byte{0x42}})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("trailing_garbage_after_sig_in_blob", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{blobTrailing: []byte{0x99}})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("oversized_signature", func(t *testing.T) {
		pad := bytes.Repeat([]byte(" "), MaxPublicReleaseSigBytes)
		oversized := append(append([]byte(nil), validSig...), pad...)
		_, err := VerifyPublicReleaseWithKeys(validSums, oversized, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("wrong_pem_type", func(t *testing.T) {
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{pemType: "PGP SIGNATURE"})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", keys, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("small_order_ed25519_key_rejected", func(t *testing.T) {
		identityBytes := edwards25519.NewIdentityPoint().Bytes()
		var smallKey [Ed25519PublicKeyLen]byte
		copy(smallKey[:], identityBytes)
		sig := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{
			pubKeyOverride: identityBytes,
			sigOverride:    make([]byte, Ed25519SignatureLen),
		})
		_, err := VerifyPublicReleaseWithKeys(validSums, sig, "v0.2.3", []PublicReleaseKey{{ID: "small", PubKey: smallKey}}, now)
		if !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("small_order_R_and_non_canonical_S_rejected", func(t *testing.T) {
		// Small-order commitment R (identity point) with S = 0.
		smallOrderSig := make([]byte, Ed25519SignatureLen)
		copy(smallOrderSig[:32], edwards25519.NewIdentityPoint().Bytes())
		sig1 := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{sigOverride: smallOrderSig})
		if _, err := VerifyPublicReleaseWithKeys(validSums, sig1, "v0.2.3", keys, now); !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("small-order R: got %v, want ErrReleaseSigInvalid", err)
		}

		// Non-canonical scalar S = S_valid + L (malleated signature that non-strict verifiers might mishandle).
		payload, err := buildSSHSIGPayload(PublicReleaseNamespace, "sha512", validSums)
		if err != nil {
			t.Fatalf("build payload: %v", err)
		}
		goodRawSig := ed25519.Sign(priv, payload)
		// Group order L = 2^252 + 27742317777372353535851937790883648493 (little-endian).
		groupOrderL := [32]byte{
			0xed, 0xd3, 0xf5, 0x5c, 0x1a, 0x63, 0x12, 0x58,
			0xd6, 0x9c, 0xf7, 0xa2, 0xde, 0xf9, 0xde, 0x14,
			0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
			0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10,
		}
		malleated := append([]byte(nil), goodRawSig...)
		var carry uint16
		for i := range 32 {
			sum := uint16(malleated[32+i]) + uint16(groupOrderL[i]) + carry
			malleated[32+i] = byte(sum & 0xff)
			carry = sum >> 8
		}
		sig2 := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{sigOverride: malleated})
		if _, err := VerifyPublicReleaseWithKeys(validSums, sig2, "v0.2.3", keys, now); !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("non-canonical S >= L: got %v, want ErrReleaseSigInvalid", err)
		}

		// Non-canonical point encoding for R (y = p + 1 >= 2^255 - 19).
		nonCanonR := append([]byte(nil), goodRawSig...)
		// Set y = 2^255 - 19 (which equals 0 mod p, non-canonical encoding).
		for i := range 32 {
			nonCanonR[i] = 0xff
		}
		nonCanonR[0] = 0xed
		nonCanonR[31] = 0x7f
		sig3 := testSignSSHSIG(t, priv, validSums, testSSHSigOptions{sigOverride: nonCanonR})
		if _, err := VerifyPublicReleaseWithKeys(validSums, sig3, "v0.2.3", keys, now); !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("non-canonical R: got %v, want ErrReleaseSigInvalid", err)
		}
	})

	t.Run("mismatched_ssh_and_raw_trusted_key_fails_closed", func(t *testing.T) {
		_, otherKey := testGenerateReleaseKey(t, "other", 0)
		badRegistry := []PublicReleaseKey{{
			ID:        "corrupt",
			SSHPubKey: key.SSHPubKey,
			PubKey:    otherKey.PubKey,
		}}
		if _, err := VerifyPublicReleaseWithKeys(validSums, validSig, "v0.2.3", badRegistry, now); !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("got %v, want ErrReleaseSigInvalid", err)
		}
	})
}

func TestParsePublicReleaseTag(t *testing.T) {
	validCases := []struct {
		name string
		in   string
		want string
	}{
		{"lf", "# mixtape-release: v0.2.3\nabc  file\n", "v0.2.3"},
		{"crlf", "# mixtape-release: v1.0.0-rc.1+build.7\r\nabc  file\r\n", "v1.0.0-rc.1+build.7"},
		{"single_line", "# mixtape-release: v0.9.0", "v0.9.0"},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePublicReleaseTag([]byte(tc.in))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"missing_header", "e3b0c44298fc1c14  mxtp-linux-x86_64\n"},
		{"header_on_line_2", "e3b0c44298fc1c14  mxtp-linux-x86_64\n# mixtape-release: v0.2.3\n"},
		{"empty_tag", "# mixtape-release: \n"},
		{"space_in_tag", "# mixtape-release: v0.2.3 extra\n"},
		{"tab_in_tag", "# mixtape-release: v0.2.3\t\n"},
		{"control_char_in_tag", "# mixtape-release: v0.2.3\x00\n"},
		{"double_cr", "# mixtape-release: v0.2.3\r\r\n"},
		{"leading_space", " # mixtape-release: v0.2.3\n"},
		{"non_ascii", "# mixtape-release: v0.2.3\u202e\n"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParsePublicReleaseTag([]byte(tc.in)); !errors.Is(err, ErrReleaseSigTagMismatch) {
				t.Fatalf("got %v, want ErrReleaseSigTagMismatch", err)
			}
		})
	}
}

func TestParseSSHED25519PublicKey(t *testing.T) {
	_, key := testGenerateReleaseKey(t, "test-comment", 0)

	got, err := ParseSSHED25519PublicKey(key.SSHPubKey)
	if err != nil {
		t.Fatalf("ParseSSHED25519PublicKey valid with comment: %v", err)
	}
	if got != key.PubKey {
		t.Fatalf("parsed pubkey mismatch")
	}

	noComment := testFormatSSHEd25519PubKey(t, key.PubKey[:], "")
	gotNoComment, err := ParseSSHED25519PublicKey("  " + noComment + "\r\n")
	if err != nil {
		t.Fatalf("ParseSSHED25519PublicKey without comment: %v", err)
	}
	if gotNoComment != key.PubKey {
		t.Fatalf("parsed pubkey without comment mismatch")
	}

	// Trailing bytes inside base64 blob must be rejected.
	var badBlob []byte
	badBlob = testAppendSSHString(t, badBlob, []byte("ssh-ed25519"))
	badBlob = testAppendSSHString(t, badBlob, key.PubKey[:])
	badBlob = append(badBlob, 0x00)
	badTrailing := "ssh-ed25519 " + base64.StdEncoding.EncodeToString(badBlob)

	// Small-order Ed25519 key must be rejected.
	var smallBlob []byte
	smallBlob = testAppendSSHString(t, smallBlob, []byte("ssh-ed25519"))
	smallBlob = testAppendSSHString(t, smallBlob, edwards25519.NewIdentityPoint().Bytes())
	badSmallOrder := "ssh-ed25519 " + base64.StdEncoding.EncodeToString(smallBlob)

	for _, bad := range []string{
		"",
		"ssh-ed25519",
		"ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQ==",
		"ssh-ed25519 !!!notbase64!!!",
		noComment + "\n" + noComment,
		badTrailing,
		badSmallOrder,
	} {
		if _, err := ParseSSHED25519PublicKey(bad); !errors.Is(err, ErrReleaseSigInvalid) {
			t.Fatalf("ParseSSHED25519PublicKey(%q): got %v, want ErrReleaseSigInvalid", bad, err)
		}
	}
}
