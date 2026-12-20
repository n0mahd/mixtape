//go:build unix

package keystore_test

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	vaultEntryA = "0123456789abcdef0123456789abcdef"
	vaultEntryB = "fedcba9876543210fedcba9876543210"
)

var vaultCanary = []byte("canary-cookie-value-not-real-7f3a")

func blob(b []byte) *crypto.SecretBytes {
	return crypto.NewSecretBytes(b)
}

func TestVaultRoundTripSealedAndPrivate(t *testing.T) {
	stateDir, ks := openTestKS(t)
	dir := filepath.Join(stateDir, "cookies", "vault")
	v, err := ks.Vault(dir, 1<<20)
	if err != nil {
		t.Fatalf("Vault: %v", err)
	}
	if got := fileMode(t, dir); got != 0o700 {
		t.Fatalf("vault dir mode = %o, want 0700", got)
	}
	if val, found, getErr := v.Get(vaultEntryA); getErr != nil || found || val != nil {
		t.Fatalf("Get(missing) = (%v, %v, %v), want (nil, false, nil)", val, found, getErr)
	}

	if putErr := v.Put(vaultEntryA, blob(vaultCanary)); putErr != nil {
		t.Fatalf("Put: %v", putErr)
	}
	got, found, err := v.Get(vaultEntryA)
	if err != nil || !found {
		t.Fatalf("Get = (found=%v, err=%v), want (true, nil)", found, err)
	}
	if !bytes.Equal(got.Bytes(), vaultCanary) {
		t.Fatalf("Get bytes = %q, want %q", got.Bytes(), vaultCanary)
	}
	got.Zero()

	filePath := filepath.Join(dir, vaultEntryA+".age")
	if gotMode := fileMode(t, filePath); gotMode != 0o600 {
		t.Fatalf("entry mode = %o, want 0600", gotMode)
	}
	assertPQAgeFile(t, filePath)

	// Nothing on disk under vault or keystore holds the plaintext.
	for _, d := range []string{dir, ks.Dir()} {
		entries, readErr := os.ReadDir(d)
		if readErr != nil {
			t.Fatalf("ReadDir(%q): %v", d, readErr)
		}
		for _, e := range entries {
			data := readTestFile(t, filepath.Join(d, e.Name()))
			if bytes.Contains(data, vaultCanary) {
				t.Fatalf("%s holds vault plaintext", filepath.Join(d, e.Name()))
			}
		}
	}

	// Second Keystore handle opens the same entry.
	ks2, err := keystore.Open(stateDir)
	if err != nil {
		t.Fatalf("Open(again): %v", err)
	}
	v2, err := ks2.Vault(dir, 1<<20)
	if err != nil {
		t.Fatalf("Vault(again): %v", err)
	}
	got2, found, err := v2.Get(vaultEntryA)
	if err != nil || !found || !bytes.Equal(got2.Bytes(), vaultCanary) {
		t.Fatalf("v2.Get = (found=%v, err=%v)", found, err)
	}
	got2.Zero()
}

func TestVaultAnotherIdentityCannotOpen(t *testing.T) {
	stateA, ksA := openTestKS(t)
	stateB, ksB := openTestKS(t)

	vA, err := ksA.Vault(filepath.Join(stateA, "v"), 1024)
	if err != nil {
		t.Fatalf("Vault A: %v", err)
	}
	if putErr := vA.Put(vaultEntryA, blob(vaultCanary)); putErr != nil {
		t.Fatalf("vA.Put: %v", putErr)
	}

	vB, err := ksB.Vault(filepath.Join(stateB, "v"), 1024)
	if err != nil {
		t.Fatalf("Vault B: %v", err)
	}
	if putErr := vB.Put(vaultEntryB, blob([]byte("x"))); putErr != nil {
		t.Fatalf("vB.Put: %v", putErr)
	}

	sealed, err := os.ReadFile(filepath.Join(vA.Dir(), vaultEntryA+".age"))
	if err != nil {
		t.Fatalf("ReadFile(A): %v", err)
	}
	writePrivateTestFile(t, filepath.Join(vB.Dir(), vaultEntryA+".age"), sealed)

	if _, _, err := vB.Get(vaultEntryA); !errors.Is(err, keystore.ErrUndecryptable) {
		t.Fatalf("vB.Get(A's file) err = %v, want ErrUndecryptable", err)
	}
}

func TestVaultNamesMustBe32LowerHex(t *testing.T) {
	stateDir, ks := openTestKS(t)
	v, err := ks.Vault(filepath.Join(stateDir, "v"), 1024)
	if err != nil {
		t.Fatalf("Vault: %v", err)
	}
	badNames := []string{
		"",
		"github.com",
		"../../keystore/identity",
		"0123456789ABCDEF0123456789ABCDEF",
		"0123456789abcdef0123456789abcde",
		"0123456789abcdef0123456789abcdef0",
		"0123456789abcdef/123456789abcdef",
		"0123456789abcdef.123456789abcdef",
	}
	for _, bad := range badNames {
		if err := v.Put(bad, blob([]byte("x"))); !errors.Is(err, keystore.ErrBadEntryName) {
			t.Fatalf("Put(%q) err = %v, want ErrBadEntryName", bad, err)
		}
		if _, _, err := v.Get(bad); !errors.Is(err, keystore.ErrBadEntryName) {
			t.Fatalf("Get(%q) err = %v, want ErrBadEntryName", bad, err)
		}
		if _, err := v.Delete(bad); !errors.Is(err, keystore.ErrBadEntryName) {
			t.Fatalf("Delete(%q) err = %v, want ErrBadEntryName", bad, err)
		}
	}
}

func TestVaultSizeCapDeleteClearAndTempCleanup(t *testing.T) {
	stateDir, ks := openTestKS(t)
	if err := ks.Set("search", secretStr(testKey)); err != nil {
		t.Fatalf("Set(search): %v", err)
	}
	dir := filepath.Join(stateDir, "v")
	v, err := ks.Vault(dir, 8)
	if err != nil {
		t.Fatalf("Vault: %v", err)
	}
	if putErr := v.Put(vaultEntryA, blob([]byte("12345678"))); putErr != nil {
		t.Fatalf("Put(exact cap): %v", putErr)
	}
	err = v.Put(vaultEntryA, blob([]byte("123456789")))
	var tooLarge *keystore.TooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Max != 8 {
		t.Fatalf("Put(over cap) err = %v, want TooLargeError(8)", err)
	}

	if putErr := v.Put(vaultEntryB, blob([]byte("abcd"))); putErr != nil {
		t.Fatalf("Put(entryB): %v", putErr)
	}
	names, err := v.List()
	if err != nil || !slices.Equal(names, []string{vaultEntryA, vaultEntryB}) {
		t.Fatalf("List = (%v, %v), want [%s %s]", names, err, vaultEntryA, vaultEntryB)
	}

	unrelated := filepath.Join(dir, "unrelated.txt")
	unrelatedDot := filepath.Join(dir, ".unrelated.mixtape-note")
	leftoverTemp := filepath.Join(dir, "."+vaultEntryB+".age.mixtape-999-0")
	writePrivateTestFile(t, unrelated, []byte("kept"))
	writePrivateTestFile(t, unrelatedDot, []byte("kept-dot"))
	writePrivateTestFile(t, leftoverTemp, []byte("partial"))

	deleted, err := v.Delete(vaultEntryA)
	if err != nil || !deleted {
		t.Fatalf("Delete(A) = (%v, %v), want (true, nil)", deleted, err)
	}
	deletedAgain, err := v.Delete(vaultEntryA)
	if err != nil || deletedAgain {
		t.Fatalf("Delete(A again) = (%v, %v), want (false, nil)", deletedAgain, err)
	}

	cleared, err := v.Clear()
	if err != nil || cleared != 1 {
		t.Fatalf("Clear = (%d, %v), want (1, nil)", cleared, err)
	}
	if _, found, getErr := v.Get(vaultEntryB); getErr != nil || found {
		t.Fatalf("Get(B after clear) = (found=%v, err=%v), want (false, nil)", found, getErr)
	}
	if _, statErr := os.Stat(unrelated); statErr != nil {
		t.Fatalf("unrelated file should remain after Clear: %v", statErr)
	}
	if _, statErr := os.Stat(unrelatedDot); statErr != nil {
		t.Fatalf("non-temp dotfile should remain after Clear: %v", statErr)
	}
	if _, statErr := os.Stat(leftoverTemp); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("leftover temp file should be removed by Clear: %v", statErr)
	}

	// Keystore keys are untouched and contain no vault entries.
	ksNames, err := ks.List()
	if err != nil || !slices.Equal(ksNames, []string{"search"}) {
		t.Fatalf("ks.List = (%v, %v), want [search]", ksNames, err)
	}
}

func TestVaultUpgradeAutoDiscoveryExplicitAndReencryptAll(t *testing.T) {
	stateDir, ks := openLegacyTestKS(t)

	cookieDir := filepath.Join(stateDir, "cookies", "vault")
	cookieVault, err := ks.Vault(cookieDir, 1<<20)
	if err != nil {
		t.Fatalf("cookieVault: %v", err)
	}
	extraDir := filepath.Join(stateDir, "extra-vault")
	extraVault, err := ks.Vault(extraDir, 1<<20)
	if err != nil {
		t.Fatalf("extraVault: %v", err)
	}

	payloadA := make([]byte, 4096)
	for i := range payloadA {
		payloadA[i] = byte(i % 256)
	}
	payloadB := []byte("custom-vault-binary-\x00\xff-payload")

	if putErr := cookieVault.Put(vaultEntryA, blob(payloadA)); putErr != nil {
		t.Fatalf("cookieVault.Put: %v", putErr)
	}
	if putErr := extraVault.Put(vaultEntryB, blob(payloadB)); putErr != nil {
		t.Fatalf("extraVault.Put: %v", putErr)
	}
	assertLegacyAgeFile(t, filepath.Join(cookieDir, vaultEntryA+".age"))
	assertLegacyAgeFile(t, filepath.Join(extraDir, vaultEntryB+".age"))

	// Upgrade re-encrypts both the explicit vault and auto-discovered cookies/vault.
	upgraded, err := ks.UpgradeToPQWithVaults(extraVault)
	if err != nil || !upgraded {
		t.Fatalf("UpgradeToPQWithVaults = (%v, %v), want (true, nil)", upgraded, err)
	}
	assertPQAgeFile(t, filepath.Join(cookieDir, vaultEntryA+".age"))
	assertPQAgeFile(t, filepath.Join(extraDir, vaultEntryB+".age"))

	gotA, foundA, err := cookieVault.Get(vaultEntryA)
	if err != nil || !foundA || !bytes.Equal(gotA.Bytes(), payloadA) {
		t.Fatalf("cookieVault.Get mismatch: found=%v err=%v", foundA, err)
	}
	gotA.Zero()

	gotB, foundB, err := extraVault.Get(vaultEntryB)
	if err != nil || !foundB || !bytes.Equal(gotB.Bytes(), payloadB) {
		t.Fatalf("extraVault.Get mismatch: found=%v err=%v", foundB, err)
	}
	gotB.Zero()

	// Standalone Vault.ReencryptAll re-encrypts legacy entries when hub identity is transitional PQ+legacy.
	stateDir2, ks2 := openLegacyTestKS(t)
	v2, err := ks2.Vault(filepath.Join(stateDir2, "standalone-vault"), 1<<20)
	if err != nil {
		t.Fatalf("v2: %v", err)
	}
	if putErr := v2.Put(vaultEntryA, blob(vaultCanary)); putErr != nil {
		t.Fatalf("v2.Put: %v", putErr)
	}
	assertLegacyAgeFile(t, filepath.Join(v2.Dir(), vaultEntryA+".age"))

	pqIDText, _ := generateOfflinePQIdentity(t)
	transitional := pqIDText + "# legacy fallback\n" + legacyX25519SK + "\n"
	writePrivateTestFile(t, filepath.Join(ks2.Dir(), "identity.txt"), []byte(transitional))

	reencrypted, err := v2.ReencryptAll()
	if err != nil || reencrypted != 1 {
		t.Fatalf("ReencryptAll = (%d, %v), want (1, nil)", reencrypted, err)
	}
	assertPQAgeFile(t, filepath.Join(v2.Dir(), vaultEntryA+".age"))
	got2, found2, err := v2.Get(vaultEntryA)
	if err != nil || !found2 || !bytes.Equal(got2.Bytes(), vaultCanary) {
		t.Fatalf("v2.Get after ReencryptAll = (found=%v, err=%v)", found2, err)
	}
	got2.Zero()
}

func TestVaultListAndReencryptRefuseSymlinkDir(t *testing.T) {
	stateDir, ks := openTestKS(t)
	vaultDir := filepath.Join(stateDir, "cookies", "vault")
	v, err := ks.Vault(vaultDir, 1<<20)
	if err != nil {
		t.Fatalf("Vault: %v", err)
	}

	// Replace vaultDir with a symlink pointing to an EMPTY outside directory.
	emptyTarget := filepath.Join(t.TempDir(), "empty-outside")
	if mkErr := os.MkdirAll(emptyTarget, 0o700); mkErr != nil {
		t.Fatalf("MkdirAll(emptyTarget): %v", mkErr)
	}
	if rmErr := os.Remove(vaultDir); rmErr != nil {
		t.Fatalf("Remove(vaultDir): %v", rmErr)
	}
	if symErr := os.Symlink(emptyTarget, vaultDir); symErr != nil {
		t.Fatalf("Symlink(vaultDir): %v", symErr)
	}

	if _, listErr := v.List(); !errors.Is(listErr, safefs.ErrSymlink) {
		t.Fatalf("Vault.List(symlink empty dir) err = %v, want safefs.ErrSymlink", listErr)
	}
	if _, reencErr := v.ReencryptAll(); !errors.Is(reencErr, safefs.ErrSymlink) {
		t.Fatalf("Vault.ReencryptAll(symlink empty dir) err = %v, want safefs.ErrSymlink", reencErr)
	}
	if _, clearErr := v.Clear(); !errors.Is(clearErr, safefs.ErrSymlink) {
		t.Fatalf("Vault.Clear(symlink empty dir) err = %v, want safefs.ErrSymlink", clearErr)
	}

	// Removing the symlink leaves a missing directory; List and ReencryptAll return empty/0 cleanly.
	if rmErr := os.Remove(vaultDir); rmErr != nil {
		t.Fatalf("Remove(symlink): %v", rmErr)
	}
	names, listErr := v.List()
	if listErr != nil || len(names) != 0 {
		t.Fatalf("Vault.List(missing dir) = (%v, %v), want ([], nil)", names, listErr)
	}
	reencCount, reencErr := v.ReencryptAll()
	if reencErr != nil || reencCount != 0 {
		t.Fatalf("Vault.ReencryptAll(missing dir) = (%d, %v), want (0, nil)", reencCount, reencErr)
	}
}

func TestVaultReadCapOverflowSaturates(t *testing.T) {
	stateDir, ks := openTestKS(t)
	v, err := ks.Vault(filepath.Join(stateDir, "max-vault"), math.MaxInt)
	if err != nil {
		t.Fatalf("Vault(MaxInt): %v", err)
	}
	if putErr := v.Put(vaultEntryA, blob(vaultCanary)); putErr != nil {
		t.Fatalf("Put: %v", putErr)
	}
	got, found, err := v.Get(vaultEntryA)
	if err != nil || !found || !bytes.Equal(got.Bytes(), vaultCanary) {
		t.Fatalf("Get(MaxInt vault) = (found=%v, err=%v), want (true, nil)", found, err)
	}
	got.Zero()
}
