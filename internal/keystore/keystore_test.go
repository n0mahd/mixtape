//go:build unix

package keystore_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"filippo.io/age"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Standard synthetic age X25519 test vector (never used in production).
const (
	legacyX25519SK = "AGE-SECRET-KEY-1GQ9778VQXMMJVE8SK7J6VT8UJ4HDQAJUVSFCWCM02D8GEWQ72PVQ2Y5J33"
	legacyX25519PK = "age1t7rxyev2z3rw82stdlrrepyc39nvn86l5078zqkf5uasdy86jp6svpy7pa"

	testKey   = "test-key-not-real-0001"
	testOther = "test-key-not-real-0002"
	testThird = "test-key-not-real-0003"
)

func legacyIdentityFile() string {
	return fmt.Sprintf("# legacy test identity\n# public key: %s\n%s\n", legacyX25519PK, legacyX25519SK)
}

func secretStr(s string) *crypto.SecretBytes {
	return crypto.NewSecretBytes([]byte(s))
}

func openTestKS(t *testing.T) (string, *keystore.Keystore) {
	t.Helper()
	stateDir := t.TempDir()
	ks, err := keystore.Open(stateDir)
	if err != nil {
		t.Fatalf("Open(%q): %v", stateDir, err)
	}
	return stateDir, ks
}

func openLegacyTestKS(t *testing.T) (string, *keystore.Keystore) {
	t.Helper()
	stateDir, ks := openTestKS(t)
	writePrivateTestFile(t, filepath.Join(ks.Dir(), "identity.txt"), []byte(legacyIdentityFile()))
	return stateDir, ks
}

func writePrivateTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	//nolint:gosec // G703: test helper writes to test-controlled TempDir paths.
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile(%q): %v", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("Chmod(%q): %v", path, err)
	}
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	//nolint:gosec // G304: test helper reads from test-controlled TempDir paths.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", path, err)
	}
	return data
}

func fileMode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%q): %v", path, err)
	}
	return info.Mode().Perm()
}

func mustGetKey(t *testing.T, ks *keystore.Keystore, name string) string {
	t.Helper()
	val, found, err := ks.Get(name)
	if err != nil {
		t.Fatalf("Get(%q): %v", name, err)
	}
	if !found || val == nil {
		t.Fatalf("Get(%q): expected key to exist", name)
	}
	defer val.Zero()
	return string(val.Bytes())
}

func assertPQAgeFile(t *testing.T, path string) {
	t.Helper()
	ct := readTestFile(t, path)
	if !bytes.Contains(ct, []byte("-> mlkem768x25519 ")) {
		t.Fatalf("%s: expected mlkem768x25519 stanza", path)
	}
	if bytes.Contains(ct, []byte("-> X25519 ")) {
		t.Fatalf("%s: unexpected legacy X25519 stanza", path)
	}
}

func assertLegacyAgeFile(t *testing.T, path string) {
	t.Helper()
	ct := readTestFile(t, path)
	if !bytes.Contains(ct, []byte("-> X25519 ")) {
		t.Fatalf("%s: expected legacy X25519 stanza", path)
	}
}

func generateOfflinePQIdentity(t *testing.T) (idFileText, recipient string) {
	t.Helper()
	_, ks := openTestKS(t)
	if err := ks.Set("init", secretStr("seed-key-not-real")); err != nil {
		t.Fatalf("Set(init): %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(ks.Dir(), "identity.txt"))
	if err != nil {
		t.Fatalf("ReadFile(identity.txt): %v", err)
	}
	text := string(raw)
	for line := range strings.SplitSeq(text, "\n") {
		if pub, ok := strings.CutPrefix(line, "# public key: "); ok {
			return text, pub
		}
	}
	t.Fatalf("missing # public key line in %q", text)
	return "", ""
}

func TestKeyRoundTripReplaceDeleteAndSecondHandle(t *testing.T) {
	stateDir, ks := openTestKS(t)

	if val, found, err := ks.Get("search"); err != nil || found || val != nil {
		t.Fatalf("Get(missing) = (%v, %v, %v), want (nil, false, nil)", val, found, err)
	}
	if ks.Exists("search") {
		t.Fatal("Exists(missing) = true, want false")
	}

	if err := ks.Set("search", secretStr(testKey)); err != nil {
		t.Fatalf("Set(search): %v", err)
	}
	if got := mustGetKey(t, ks, "search"); got != testKey {
		t.Fatalf("Get(search) = %q, want %q", got, testKey)
	}

	if err := ks.Set("search", secretStr(testOther)); err != nil {
		t.Fatalf("Set(search replace): %v", err)
	}
	if got := mustGetKey(t, ks, "search"); got != testOther {
		t.Fatalf("Get(search replaced) = %q, want %q", got, testOther)
	}

	if err := ks.Set("github.token", secretStr(testKey)); err != nil {
		t.Fatalf("Set(github.token): %v", err)
	}
	names, err := ks.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !slices.Equal(names, []string{"github.token", "search"}) {
		t.Fatalf("List = %v, want [github.token search]", names)
	}
	if !ks.Exists("search") {
		t.Fatal("Exists(search) = false, want true")
	}

	deleted, err := ks.Delete("search")
	if err != nil || !deleted {
		t.Fatalf("Delete(search) = (%v, %v), want (true, nil)", deleted, err)
	}
	deletedAgain, err := ks.Delete("search")
	if err != nil || deletedAgain {
		t.Fatalf("Delete(search again) = (%v, %v), want (false, nil)", deletedAgain, err)
	}
	names, err = ks.List()
	if err != nil {
		t.Fatalf("List after delete: %v", err)
	}
	if !slices.Equal(names, []string{"github.token"}) {
		t.Fatalf("List after delete = %v, want [github.token]", names)
	}

	// Second handle reads the same keys.
	again, err := keystore.Open(stateDir)
	if err != nil {
		t.Fatalf("Open(again): %v", err)
	}
	if got := mustGetKey(t, again, "github.token"); got != testKey {
		t.Fatalf("again.Get(github.token) = %q, want %q", got, testKey)
	}
}

func TestOpenOrInitCreatesPQIdentityEagerly(t *testing.T) {
	stateDir := t.TempDir()
	ks, err := keystore.OpenOrInit(stateDir)
	if err != nil {
		t.Fatalf("OpenOrInit: %v", err)
	}
	idPath := filepath.Join(ks.Dir(), "identity.txt")
	raw := readTestFile(t, idPath)
	text := string(raw)
	if !strings.Contains(text, "# public key: age1pq1") || !strings.Contains(text, "AGE-SECRET-KEY-PQ-1") {
		t.Fatalf("unexpected identity.txt contents: %q", text)
	}
	if got := fileMode(t, idPath); got != 0o600 {
		t.Fatalf("identity.txt mode = %o, want 0600", got)
	}
	if got := fileMode(t, ks.Dir()); got != 0o700 {
		t.Fatalf("keystore dir mode = %o, want 0700", got)
	}

	// Standard filippo.io/age parser opens the generated identity directly.
	ids, err := age.ParseIdentities(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("age.ParseIdentities: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("len(ids) = %d, want 1", len(ids))
	}
}

func TestFilesOnDiskNeverHoldPlaintext(t *testing.T) {
	_, ks := openTestKS(t)
	if err := ks.Set("search", secretStr(testKey)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	entries, err := os.ReadDir(ks.Dir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, entry := range entries {
		p := filepath.Join(ks.Dir(), entry.Name())
		data := readTestFile(t, p)
		if bytes.Contains(data, []byte(testKey)) {
			t.Fatalf("%s holds secret in plaintext", p)
		}
	}
	ct, err := os.ReadFile(filepath.Join(ks.Dir(), "search.age"))
	if err != nil {
		t.Fatalf("ReadFile(search.age): %v", err)
	}
	if !bytes.HasPrefix(ct, []byte("age-encryption.org/v1\n")) {
		t.Fatalf("search.age missing age v1 header")
	}
}

func TestPermissionsPrivateAndReclosedOnOpen(t *testing.T) {
	stateDir, ks := openTestKS(t)
	if err := ks.Set("search", secretStr(testKey)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	idPath := filepath.Join(ks.Dir(), "identity.txt")
	keyPath := filepath.Join(ks.Dir(), "search.age")
	lockPath := filepath.Join(ks.Dir(), ".lock")

	if got := fileMode(t, ks.Dir()); got != 0o700 {
		t.Fatalf("dir mode = %o, want 0700", got)
	}
	if got := fileMode(t, idPath); got != 0o600 {
		t.Fatalf("identity.txt mode = %o, want 0600", got)
	}
	if got := fileMode(t, keyPath); got != 0o600 {
		t.Fatalf("search.age mode = %o, want 0600", got)
	}
	if got := fileMode(t, lockPath); got != 0o600 {
		t.Fatalf(".lock mode = %o, want 0600", got)
	}

	// Widen permissions and confirm Open tightens them back.
	//nolint:gosec // G302: intentionally widening perms to verify Open tightens them.
	if err := os.Chmod(ks.Dir(), 0o755); err != nil {
		t.Fatalf("Chmod dir: %v", err)
	}
	//nolint:gosec // G302: intentionally widening perms to verify Open tightens them.
	if err := os.Chmod(idPath, 0o644); err != nil {
		t.Fatalf("Chmod identity: %v", err)
	}
	//nolint:gosec // G302: intentionally widening perms to verify Open tightens them.
	if err := os.Chmod(lockPath, 0o644); err != nil {
		t.Fatalf("Chmod lock: %v", err)
	}

	reopened, err := keystore.Open(stateDir)
	if err != nil {
		t.Fatalf("Open(reopen): %v", err)
	}
	if got := fileMode(t, reopened.Dir()); got != 0o700 {
		t.Fatalf("reopened dir mode = %o, want 0700", got)
	}
	if got := fileMode(t, idPath); got != 0o600 {
		t.Fatalf("reopened identity.txt mode = %o, want 0600", got)
	}
	if got := fileMode(t, lockPath); got != 0o600 {
		t.Fatalf("reopened .lock mode = %o, want 0600", got)
	}
}

func TestValidationAndErrorsNeverLeakSecret(t *testing.T) {
	_, ks := openTestKS(t)

	badNames := []string{
		"",
		"../x",
		"a/b",
		".hidden",
		"Upper",
		"identity.txt/..",
		strings.Repeat("x", keystore.MaxName+1),
	}
	for _, bad := range badNames {
		if err := ks.Set(bad, secretStr(testKey)); !errors.Is(err, keystore.ErrBadName) {
			t.Fatalf("Set(%q) err = %v, want ErrBadName", bad, err)
		}
		if _, _, err := ks.Get(bad); !errors.Is(err, keystore.ErrBadName) {
			t.Fatalf("Get(%q) err = %v, want ErrBadName", bad, err)
		}
		if _, err := ks.Delete(bad); !errors.Is(err, keystore.ErrBadName) {
			t.Fatalf("Delete(%q) err = %v, want ErrBadName", bad, err)
		}
		if ks.Exists(bad) {
			t.Fatalf("Exists(%q) = true, want false", bad)
		}
	}

	if err := ks.Set("ghp_000000000000000000000000000000000000", secretStr(testKey)); !errors.Is(err, keystore.ErrNameLooksLikeKey) {
		t.Fatalf("Set(key-like name) err = %v, want ErrNameLooksLikeKey", err)
	}

	badValues := []string{
		"",
		"two\nlines",
		"two\rlines",
		"nul\x00byte",
		string([]byte{0xff, 0xfe}),
		strings.Repeat("a", keystore.MaxValue+1),
	}
	for _, bad := range badValues {
		if err := ks.Set("ok", secretStr(bad)); !errors.Is(err, keystore.ErrBadValue) {
			t.Fatalf("Set(bad value len=%d) err = %v, want ErrBadValue", len(bad), err)
		}
	}
	if err := ks.Set("ok", nil); !errors.Is(err, keystore.ErrBadValue) {
		t.Fatalf("Set(nil) err = %v, want ErrBadValue", err)
	}

	// Error output must never carry the secret value.
	err := ks.Set("ok", secretStr(testKey+"\n"))
	if err == nil {
		t.Fatal("expected error for newline value")
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(fmt.Sprintf("%#v", err), testKey) {
		t.Fatalf("error leaked secret: %v", err)
	}

	// Backup/restore credential wrappers redact in formatted output.
	btp := keystore.BackupToPassphrase{Passphrase: secretStr(testKey)}
	rwp := keystore.RestoreWithPassphrase{Passphrase: secretStr(testKey)}
	rwi := keystore.RestoreWithIdentity{Identity: secretStr(testKey)}
	for _, formatted := range []string{
		fmt.Sprint(btp), fmt.Sprintf("%#v", btp),
		fmt.Sprint(rwp), fmt.Sprintf("%#v", rwp),
		fmt.Sprint(rwi), fmt.Sprintf("%#v", rwi),
	} {
		if strings.Contains(formatted, testKey) {
			t.Fatalf("formatted credential leaked secret: %q", formatted)
		}
	}

	// Valid boundary: 64-byte name and MaxValue-byte value succeed.
	maxName := strings.Repeat("a", keystore.MaxName)
	maxVal := strings.Repeat("v", keystore.MaxValue)
	if err := ks.Set(maxName, secretStr(maxVal)); err != nil {
		t.Fatalf("Set(maxName, maxVal): %v", err)
	}
	if got := mustGetKey(t, ks, maxName); got != maxVal {
		t.Fatalf("Get(maxName) len = %d, want %d", len(got), len(maxVal))
	}
}

func TestPassphraseBackupExportAndRestoreExcludesVault(t *testing.T) {
	fromState, from := openTestKS(t)
	if err := from.Set("search", secretStr(testKey)); err != nil {
		t.Fatalf("Set(search): %v", err)
	}
	if err := from.Set("github", secretStr(testOther)); err != nil {
		t.Fatalf("Set(github): %v", err)
	}

	// Populate cookie vault alongside keystore to prove Export excludes it.
	cookieVault, err := from.Vault(filepath.Join(fromState, "cookies", "vault"), 1<<20)
	if err != nil {
		t.Fatalf("Vault: %v", err)
	}
	vaultCanary := []byte("canary-cookie-never-in-export-bundle")
	if putErr := cookieVault.Put("0123456789abcdef0123456789abcdef", crypto.NewSecretBytes(vaultCanary)); putErr != nil {
		t.Fatalf("Vault.Put: %v", putErr)
	}

	bundle, count, err := from.Export(keystore.BackupToPassphrase{Passphrase: secretStr("correct horse battery")})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if count != 2 {
		t.Fatalf("Export count = %d, want 2", count)
	}
	if bytes.Contains(bundle, []byte(testKey)) || bytes.Contains(bundle, []byte(testOther)) || bytes.Contains(bundle, vaultCanary) {
		t.Fatal("exported bundle contains plaintext secret or cookie")
	}

	// Verify decrypted bundle contains ONLY the 2 keystore keys, zero vault data.
	plainBundle, err := crypto.AgeDecryptPassphrase(bundle, "correct horse battery")
	if err != nil {
		t.Fatalf("AgeDecryptPassphrase: %v", err)
	}
	defer plainBundle.Zero()
	if bytes.Contains(plainBundle.Bytes(), vaultCanary) || bytes.Contains(plainBundle.Bytes(), []byte("0123456789abcdef0123456789abcdef")) {
		t.Fatal("decrypted export bundle must never include cookie vault entries")
	}

	_, to := openTestKS(t)
	if _, restoreErr := to.Restore(bundle, keystore.RestoreWithPassphrase{Passphrase: secretStr("wrong")}); !errors.Is(restoreErr, keystore.ErrWrongBackupKey) {
		t.Fatalf("Restore(wrong pw) err = %v, want ErrWrongBackupKey", restoreErr)
	}
	restored, err := to.Restore(bundle, keystore.RestoreWithPassphrase{Passphrase: secretStr("correct horse battery")})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if !slices.Equal(restored, []string{"github", "search"}) {
		t.Fatalf("Restore names = %v, want [github search]", restored)
	}
	if got := mustGetKey(t, to, "search"); got != testKey {
		t.Fatalf("to.Get(search) = %q, want %q", got, testKey)
	}
	if got := mustGetKey(t, to, "github"); got != testOther {
		t.Fatalf("to.Get(github) = %q, want %q", got, testOther)
	}

	// Destination hub has its own distinct identity.
	fromID, err := os.ReadFile(filepath.Join(from.Dir(), "identity.txt"))
	if err != nil {
		t.Fatalf("ReadFile(from identity): %v", err)
	}
	toID, err := os.ReadFile(filepath.Join(to.Dir(), "identity.txt"))
	if err != nil {
		t.Fatalf("ReadFile(to identity): %v", err)
	}
	if bytes.Equal(fromID, toID) {
		t.Fatal("restored hub should have its own identity")
	}
}

func TestRecipientBackupPQAndLegacyAndPluginLines(t *testing.T) {
	_, from := openTestKS(t)
	if err := from.Set("search", secretStr(testKey)); err != nil {
		t.Fatalf("Set(search): %v", err)
	}
	if err := from.Set("github", secretStr(testOther)); err != nil {
		t.Fatalf("Set(github): %v", err)
	}

	// Bad recipient fails with ErrBadRecipient mentioning age1pq1.
	_, _, badErr := from.Export(keystore.BackupToRecipient{Recipient: "age1notarecipient"})
	if !errors.Is(badErr, keystore.ErrBadRecipient) || !strings.Contains(badErr.Error(), "age1pq1") {
		t.Fatalf("Export(bad recipient) err = %v, want ErrBadRecipient mentioning age1pq1", badErr)
	}

	// (a) Hybrid PQ recipient (`age1pq1...`).
	pqIDText, pqRecipient := generateOfflinePQIdentity(t)
	if !strings.HasPrefix(pqRecipient, "age1pq1") {
		t.Fatalf("expected age1pq1 recipient, got %q", pqRecipient)
	}
	pqBundle, count, err := from.Export(keystore.BackupToRecipient{Recipient: pqRecipient})
	if err != nil || count != 2 {
		t.Fatalf("Export(PQ) = (count=%d, err=%v), want (2, nil)", count, err)
	}
	if !bytes.Contains(pqBundle, []byte("-> mlkem768x25519 ")) {
		t.Fatal("PQ backup missing mlkem768x25519 stanza")
	}

	_, toPQ := openTestKS(t)
	if _, restoreErr := toPQ.Restore(pqBundle, keystore.RestoreWithIdentity{Identity: secretStr(legacyIdentityFile())}); !errors.Is(restoreErr, keystore.ErrWrongBackupKey) {
		t.Fatalf("Restore(PQ with legacy id) err = %v, want ErrWrongBackupKey", restoreErr)
	}
	restored, err := toPQ.Restore(pqBundle, keystore.RestoreWithIdentity{Identity: secretStr(pqIDText)})
	if err != nil || !slices.Equal(restored, []string{"github", "search"}) {
		t.Fatalf("Restore(PQ) = (%v, %v), want ([github search], nil)", restored, err)
	}
	if got := mustGetKey(t, toPQ, "search"); got != testKey {
		t.Fatalf("toPQ.Get(search) = %q, want %q", got, testKey)
	}

	// (b) Classical X25519 recipient (`age1...`).
	x25519Bundle, count, err := from.Export(keystore.BackupToRecipient{Recipient: legacyX25519PK})
	if err != nil || count != 2 {
		t.Fatalf("Export(X25519) = (count=%d, err=%v), want (2, nil)", count, err)
	}
	if !bytes.Contains(x25519Bundle, []byte("-> X25519 ")) {
		t.Fatal("X25519 backup missing X25519 stanza")
	}

	_, toX := openTestKS(t)
	if _, err := toX.Restore(x25519Bundle, keystore.RestoreWithIdentity{Identity: secretStr(pqIDText)}); !errors.Is(err, keystore.ErrWrongBackupKey) {
		t.Fatalf("Restore(X25519 with PQ id) err = %v, want ErrWrongBackupKey", err)
	}
	if _, err := toX.Restore(x25519Bundle, keystore.RestoreWithIdentity{Identity: secretStr(legacyIdentityFile())}); err != nil {
		t.Fatalf("Restore(X25519): %v", err)
	}
	if got := mustGetKey(t, toX, "github"); got != testOther {
		t.Fatalf("toX.Get(github) = %q, want %q", got, testOther)
	}

	// (c) Personal identity file with AGE-PLUGIN line works for Restore, while hub identity.txt stays strict.
	personalKeys := fmt.Sprintf("# hardware key\nAGE-PLUGIN-YUBIKEY-1FAKEPLUGINENTRY0000000000000000000000\n%s", pqIDText)
	_, toPlugin := openTestKS(t)
	if _, err := toPlugin.Restore(pqBundle, keystore.RestoreWithIdentity{Identity: secretStr(personalKeys)}); err != nil {
		t.Fatalf("Restore(with plugin line): %v", err)
	}
	if got := mustGetKey(t, toPlugin, "search"); got != testKey {
		t.Fatalf("toPlugin.Get(search) = %q, want %q", got, testKey)
	}

	_, corruptKS := openTestKS(t)
	writePrivateTestFile(t, filepath.Join(corruptKS.Dir(), "identity.txt"), []byte(personalKeys))
	if _, err := corruptKS.IsPostQuantum(); !errors.Is(err, keystore.ErrBadIdentity) {
		t.Fatalf("IsPostQuantum(strict hub identity with plugin line) err = %v, want ErrBadIdentity", err)
	}
}

func TestEmptyExportAndBadBundles(t *testing.T) {
	_, ks := openTestKS(t)
	if _, _, err := ks.Export(keystore.BackupToPassphrase{Passphrase: secretStr("")}); !errors.Is(err, keystore.ErrEmptyPassphrase) {
		t.Fatalf("Export(empty passphrase) err = %v, want ErrEmptyPassphrase", err)
	}

	bundle, count, err := ks.Export(keystore.BackupToPassphrase{Passphrase: secretStr("pw")})
	if err != nil || count != 0 {
		t.Fatalf("Export(empty) = (count=%d, err=%v), want (0, nil)", count, err)
	}
	restored, err := ks.Restore(bundle, keystore.RestoreWithPassphrase{Passphrase: secretStr("pw")})
	if err != nil || len(restored) != 0 {
		t.Fatalf("Restore(empty) = (%v, %v), want ([], nil)", restored, err)
	}

	if _, restoreErr := ks.Restore([]byte("not age at all"), keystore.RestoreWithPassphrase{Passphrase: secretStr("pw")}); !errors.Is(restoreErr, keystore.ErrWrongBackupKey) {
		t.Fatalf("Restore(garbage) err = %v, want ErrWrongBackupKey", restoreErr)
	}

	// Valid age file that is NOT a Mixtape bundle -> ErrNotABundle.
	notABundle, err := crypto.AgeEncryptPassphrase([]byte("hello world"), "pw")
	if err != nil {
		t.Fatalf("AgeEncryptPassphrase: %v", err)
	}
	if _, err := ks.Restore(notABundle, keystore.RestoreWithPassphrase{Passphrase: secretStr("pw")}); !errors.Is(err, keystore.ErrNotABundle) {
		t.Fatalf("Restore(non-bundle age) err = %v, want ErrNotABundle", err)
	}
}

func TestLegacyX25519UpgradeToPQAndIdempotency(t *testing.T) {
	_, ks := openLegacyTestKS(t)

	isPQ, err := ks.IsPostQuantum()
	if err != nil || isPQ {
		t.Fatalf("IsPostQuantum(legacy) = (%v, %v), want (false, nil)", isPQ, err)
	}
	if setErr := ks.Set("search", secretStr(testKey)); setErr != nil {
		t.Fatalf("Set(search): %v", setErr)
	}
	if setErr := ks.Set("github", secretStr(testOther)); setErr != nil {
		t.Fatalf("Set(github): %v", setErr)
	}
	assertLegacyAgeFile(t, filepath.Join(ks.Dir(), "search.age"))

	// Export works before upgrade.
	preBundle, count, err := ks.Export(keystore.BackupToPassphrase{Passphrase: secretStr("before-pw")})
	if err != nil || count != 2 {
		t.Fatalf("Export(pre-upgrade) = (%d, %v), want (2, nil)", count, err)
	}

	// Upgrade to PQ.
	upgraded, err := ks.UpgradeToPQ()
	if err != nil || !upgraded {
		t.Fatalf("UpgradeToPQ = (%v, %v), want (true, nil)", upgraded, err)
	}
	isPQ, err = ks.IsPostQuantum()
	if err != nil || !isPQ {
		t.Fatalf("IsPostQuantum(post-upgrade) = (%v, %v), want (true, nil)", isPQ, err)
	}

	idPath := filepath.Join(ks.Dir(), "identity.txt")
	upgradedID := readTestFile(t, idPath)
	if !bytes.Contains(upgradedID, []byte("# public key: age1pq1")) ||
		!bytes.Contains(upgradedID, []byte("AGE-SECRET-KEY-PQ-1")) ||
		bytes.Contains(upgradedID, []byte(legacyX25519SK)) {
		t.Fatalf("unexpected upgraded identity.txt: %q", string(upgradedID))
	}
	if got := fileMode(t, idPath); got != 0o600 {
		t.Fatalf("identity.txt mode = %o, want 0600", got)
	}

	// Second call is an idempotent no-op and does not rotate the PQ identity.
	upgradedAgain, err := ks.UpgradeToPQ()
	if err != nil || upgradedAgain {
		t.Fatalf("UpgradeToPQ(second) = (%v, %v), want (false, nil)", upgradedAgain, err)
	}
	afterID := readTestFile(t, idPath)
	if !bytes.Equal(afterID, upgradedID) {
		t.Fatal("second UpgradeToPQ rotated identity.txt")
	}

	// Every .age file is pure PQ and decrypts identically.
	for _, name := range []string{"search", "github"} {
		p := filepath.Join(ks.Dir(), name+".age")
		assertPQAgeFile(t, p)
		if got := fileMode(t, p); got != 0o600 {
			t.Fatalf("%s mode = %o, want 0600", p, got)
		}
	}
	if got := mustGetKey(t, ks, "search"); got != testKey {
		t.Fatalf("Get(search) = %q, want %q", got, testKey)
	}
	if got := mustGetKey(t, ks, "github"); got != testOther {
		t.Fatalf("Get(github) = %q, want %q", got, testOther)
	}

	// Legacy X25519-only identity can no longer decrypt upgraded files.
	_, oldKS := openLegacyTestKS(t)
	searchCT, err := os.ReadFile(filepath.Join(ks.Dir(), "search.age"))
	if err != nil {
		t.Fatalf("ReadFile(search.age): %v", err)
	}
	writePrivateTestFile(t, filepath.Join(oldKS.Dir(), "search.age"), searchCT)
	if _, _, getErr := oldKS.Get("search"); !errors.Is(getErr, keystore.ErrUndecryptable) {
		t.Fatalf("oldKS.Get(upgraded) err = %v, want ErrUndecryptable", getErr)
	}

	// Pre-upgrade backup still restores cleanly onto upgraded PQ hub.
	if _, delErr := ks.Delete("search"); delErr != nil {
		t.Fatalf("Delete(search): %v", delErr)
	}
	restored, err := ks.Restore(preBundle, keystore.RestoreWithPassphrase{Passphrase: secretStr("before-pw")})
	if err != nil || !slices.Equal(restored, []string{"github", "search"}) {
		t.Fatalf("Restore(preBundle) = (%v, %v), want ([github search], nil)", restored, err)
	}
	assertPQAgeFile(t, filepath.Join(ks.Dir(), "search.age"))
}

func TestCrashRecoveryInterruptedUpgradeResumesWithSamePQKey(t *testing.T) {
	// Generate a PQ identity to simulate Phase 1 already persisted before crash.
	pqIDText, _ := generateOfflinePQIdentity(t)
	var pqSecretLine string
	for line := range strings.SplitSeq(pqIDText, "\n") {
		if strings.HasPrefix(line, "AGE-SECRET-KEY-PQ-1") {
			pqSecretLine = line
			break
		}
	}
	if pqSecretLine == "" {
		t.Fatal("missing PQ secret line")
	}

	stateDir, ks := openLegacyTestKS(t)
	if err := ks.Set("old_one", secretStr(testKey)); err != nil {
		t.Fatalf("Set(old_one): %v", err)
	}
	cookieDir := filepath.Join(stateDir, "cookies", "vault")
	vault, err := ks.Vault(cookieDir, 1<<20)
	if err != nil {
		t.Fatalf("Vault: %v", err)
	}
	cookieEntry := "0123456789abcdef0123456789abcdef"
	cookiePayload := []byte("mid-crash-cookie-blob")
	if putErr := vault.Put(cookieEntry, crypto.NewSecretBytes(cookiePayload)); putErr != nil {
		t.Fatalf("Vault.Put: %v", putErr)
	}

	// Simulate crash after Phase 1 + partial Phase 2 (already_pq is PQ, old_one and cookie are legacy).
	transitional := fmt.Sprintf("%s# legacy fallback retained during post-quantum upgrade\n%s\n", pqIDText, legacyX25519SK)
	writePrivateTestFile(t, filepath.Join(ks.Dir(), "identity.txt"), []byte(transitional))
	if setErr := ks.Set("already_pq", secretStr(testOther)); setErr != nil {
		t.Fatalf("Set(already_pq): %v", setErr)
	}

	// Mid-upgrade invariants:
	isPQ, err := ks.IsPostQuantum()
	if err != nil || isPQ {
		t.Fatalf("IsPostQuantum(mid-upgrade) = (%v, %v), want (false, nil)", isPQ, err)
	}
	assertLegacyAgeFile(t, filepath.Join(ks.Dir(), "old_one.age"))
	assertLegacyAgeFile(t, filepath.Join(cookieDir, cookieEntry+".age"))
	assertPQAgeFile(t, filepath.Join(ks.Dir(), "already_pq.age"))
	if got := mustGetKey(t, ks, "old_one"); got != testKey {
		t.Fatalf("Get(old_one) = %q, want %q", got, testKey)
	}
	if got := mustGetKey(t, ks, "already_pq"); got != testOther {
		t.Fatalf("Get(already_pq) = %q, want %q", got, testOther)
	}

	// New writes mid-upgrade use PQ recipient; export also works.
	midBundle, count, err := ks.Export(keystore.BackupToPassphrase{Passphrase: secretStr("mid-upgrade")})
	if err != nil || count != 2 {
		t.Fatalf("Export(mid) = (%d, %v), want (2, nil)", count, err)
	}
	if setErr := ks.Set("third", secretStr(testThird)); setErr != nil {
		t.Fatalf("Set(third): %v", setErr)
	}
	assertPQAgeFile(t, filepath.Join(ks.Dir(), "third.age"))

	// Resume upgrade via UpgradeOnStartup: reuses SAME PQ key, upgrades old_one + cookie vault, drops legacy.
	resumed, err := keystore.UpgradeOnStartup(stateDir)
	if err != nil || !resumed {
		t.Fatalf("UpgradeOnStartup(resume) = (%v, %v), want (true, nil)", resumed, err)
	}
	isPQ, err = ks.IsPostQuantum()
	if err != nil || !isPQ {
		t.Fatalf("IsPostQuantum(after resume) = (%v, %v), want (true, nil)", isPQ, err)
	}
	finalID, err := os.ReadFile(filepath.Join(ks.Dir(), "identity.txt"))
	if err != nil {
		t.Fatalf("ReadFile(final identity.txt): %v", err)
	}
	if !bytes.Contains(finalID, []byte(pqSecretLine)) {
		t.Fatal("resumed upgrade did not preserve Phase-1 PQ key")
	}
	if bytes.Contains(finalID, []byte(legacyX25519SK)) {
		t.Fatal("legacy key was not dropped in Phase 3")
	}
	assertPQAgeFile(t, filepath.Join(ks.Dir(), "old_one.age"))
	assertPQAgeFile(t, filepath.Join(cookieDir, cookieEntry+".age"))
	if got := mustGetKey(t, ks, "old_one"); got != testKey {
		t.Fatalf("Get(old_one after resume) = %q, want %q", got, testKey)
	}
	if got := mustGetKey(t, ks, "already_pq"); got != testOther {
		t.Fatalf("Get(already_pq after resume) = %q, want %q", got, testOther)
	}
	if got := mustGetKey(t, ks, "third"); got != testThird {
		t.Fatalf("Get(third after resume) = %q, want %q", got, testThird)
	}
	gotCookie, found, err := vault.Get(cookieEntry)
	if err != nil || !found || !bytes.Equal(gotCookie.Bytes(), cookiePayload) {
		t.Fatalf("vault.Get after resume = (%q, %v, %v)", gotCookie.Bytes(), found, err)
	}
	gotCookie.Zero()

	// Mid-upgrade backup restores cleanly onto a fresh hub.
	_, dest := openTestKS(t)
	if _, err := dest.Restore(midBundle, keystore.RestoreWithPassphrase{Passphrase: secretStr("mid-upgrade")}); err != nil {
		t.Fatalf("dest.Restore(midBundle): %v", err)
	}
	if got := mustGetKey(t, dest, "old_one"); got != testKey {
		t.Fatalf("dest.Get(old_one) = %q, want %q", got, testKey)
	}
}

func TestFailedUpgradePreservesLegacyFallbackAndStartupNoopOnFresh(t *testing.T) {
	// Fresh state dir: UpgradeOnStartup must be a true zero-write no-op.
	freshDir := t.TempDir()
	upgraded, err := keystore.UpgradeOnStartup(freshDir)
	if err != nil || upgraded {
		t.Fatalf("UpgradeOnStartup(fresh) = (%v, %v), want (false, nil)", upgraded, err)
	}
	if _, statErr := os.Stat(filepath.Join(freshDir, "keystore")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("UpgradeOnStartup(fresh) created keystore directory: %v", statErr)
	}

	// Corrupt .age aborts Phase 2 cleanly while keeping legacy fallback intact.
	stateDir, ks := openLegacyTestKS(t)
	if setErr := ks.Set("good", secretStr(testKey)); setErr != nil {
		t.Fatalf("Set(good): %v", setErr)
	}
	corruptPath := filepath.Join(ks.Dir(), "corrupt.age")
	writePrivateTestFile(t, corruptPath, []byte("not valid age ciphertext"))

	_, err = ks.UpgradeToPQ()
	var undecErr *keystore.UndecryptableError
	if !errors.As(err, &undecErr) || undecErr.Name != "corrupt" {
		t.Fatalf("UpgradeToPQ(corrupt) err = %v, want UndecryptableError(corrupt)", err)
	}
	isPQ, err := ks.IsPostQuantum()
	if err != nil || isPQ {
		t.Fatalf("IsPostQuantum(after failed upgrade) = (%v, %v), want (false, nil)", isPQ, err)
	}
	if got := mustGetKey(t, ks, "good"); got != testKey {
		t.Fatalf("Get(good after failed upgrade) = %q, want %q", got, testKey)
	}

	// Removing corrupt file lets UpgradeOnStartup finish cleanly.
	if rmErr := os.Remove(corruptPath); rmErr != nil {
		t.Fatalf("Remove(corrupt.age): %v", rmErr)
	}
	upgraded, err = keystore.UpgradeOnStartup(stateDir)
	if err != nil || !upgraded {
		t.Fatalf("UpgradeOnStartup(retry) = (%v, %v), want (true, nil)", upgraded, err)
	}
	isPQ, err = ks.IsPostQuantum()
	if err != nil || !isPQ {
		t.Fatalf("IsPostQuantum(after retry) = (%v, %v), want (true, nil)", isPQ, err)
	}
	if got := mustGetKey(t, ks, "good"); got != testKey {
		t.Fatalf("Get(good after retry) = %q, want %q", got, testKey)
	}

	// Second UpgradeOnStartup on already-PQ keystore is a no-op.
	upgradedAgain, err := keystore.UpgradeOnStartup(stateDir)
	if err != nil || upgradedAgain {
		t.Fatalf("UpgradeOnStartup(already PQ) = (%v, %v), want (false, nil)", upgradedAgain, err)
	}
}

func TestUpgradeNeverFollowsSymlinks(t *testing.T) {
	stateDir, ks := openLegacyTestKS(t)
	outside := t.TempDir()
	victimKey := filepath.Join(outside, "victim.age")
	writePrivateTestFile(t, victimKey, []byte("untouched-outside-file"))
	victimVaultDir := filepath.Join(outside, "outside-vault")
	if err := os.MkdirAll(victimVaultDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	victimVaultEntry := filepath.Join(victimVaultDir, "0123456789abcdef0123456789abcdef.age")
	writePrivateTestFile(t, victimVaultEntry, []byte("untouched-outside-vault"))

	if err := ks.Set("real", secretStr(testKey)); err != nil {
		t.Fatalf("Set(real): %v", err)
	}
	if err := os.Symlink(victimKey, filepath.Join(ks.Dir(), "linked.age")); err != nil {
		t.Fatalf("Symlink(linked.age): %v", err)
	}
	if err := os.Symlink(victimVaultDir, filepath.Join(stateDir, "cookies")); err != nil {
		t.Fatalf("Symlink(cookies): %v", err)
	}

	names, err := ks.List()
	if err != nil || !slices.Equal(names, []string{"real"}) {
		t.Fatalf("List = (%v, %v), want ([real], nil)", names, err)
	}
	if ks.Exists("linked") {
		t.Fatal("Exists(linked symlink) = true, want false")
	}
	if _, _, getErr := ks.Get("linked"); !errors.Is(getErr, safefs.ErrSymlink) {
		t.Fatalf("Get(linked symlink) err = %v, want safefs.ErrSymlink", getErr)
	}

	if upgraded, upErr := ks.UpgradeToPQ(); upErr != nil || !upgraded {
		t.Fatalf("UpgradeToPQ = (%v, %v), want (true, nil)", upgraded, upErr)
	}
	if got := mustGetKey(t, ks, "real"); got != testKey {
		t.Fatalf("Get(real) = %q, want %q", got, testKey)
	}
	if got := readTestFile(t, victimKey); string(got) != "untouched-outside-file" {
		t.Fatalf("victimKey modified: %q", string(got))
	}
	if got := readTestFile(t, victimVaultEntry); string(got) != "untouched-outside-vault" {
		t.Fatalf("victimVaultEntry modified: %q", string(got))
	}

	// Also test real cookies/ directory with symlinked cookies/vault child.
	stateDir2, ks2 := openLegacyTestKS(t)
	if setErr := ks2.Set("real", secretStr(testKey)); setErr != nil {
		t.Fatalf("Set(real2): %v", setErr)
	}
	if mkErr := os.MkdirAll(filepath.Join(stateDir2, "cookies"), 0o700); mkErr != nil {
		t.Fatalf("MkdirAll(cookies): %v", mkErr)
	}
	if symErr := os.Symlink(victimVaultDir, filepath.Join(stateDir2, "cookies", "vault")); symErr != nil {
		t.Fatalf("Symlink(cookies/vault): %v", symErr)
	}
	if upgraded, upErr := ks2.UpgradeToPQ(); upErr != nil || !upgraded {
		t.Fatalf("ks2.UpgradeToPQ = (%v, %v), want (true, nil)", upgraded, upErr)
	}
	if got := readTestFile(t, victimVaultEntry); string(got) != "untouched-outside-vault" {
		t.Fatalf("victimVaultEntry modified via cookies/vault symlink: %q", string(got))
	}
}

func TestConcurrentReadsWritesVaultAndUpgradeRaceSafe(t *testing.T) {
	const (
		entryA = "0123456789abcdef0123456789abcdef"
		entryB = "fedcba9876543210fedcba9876543210"
	)

	stateDir, ks := openLegacyTestKS(t)
	if err := ks.Set("alpha", secretStr("val-init")); err != nil {
		t.Fatalf("Set(alpha): %v", err)
	}
	if err := ks.Set("beta", secretStr("val-init")); err != nil {
		t.Fatalf("Set(beta): %v", err)
	}
	vault, err := ks.Vault(filepath.Join(stateDir, "cookies", "vault"), 1<<20)
	if err != nil {
		t.Fatalf("Vault: %v", err)
	}
	if putErr := vault.Put(entryA, crypto.NewSecretBytes([]byte("vault-init"))); putErr != nil {
		t.Fatalf("Vault.Put(entryA): %v", putErr)
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, 5)
	var u1, u2 bool

	// Goroutine 1: key writer.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := range 25 {
			val := fmt.Sprintf("val-%02d", i)
			if e := ks.Set("alpha", secretStr(val)); e != nil {
				errCh <- fmt.Errorf("Set(alpha): %w", e)
				return
			}
			if e := ks.Set("gamma", secretStr(val)); e != nil {
				errCh <- fmt.Errorf("Set(gamma): %w", e)
				return
			}
		}
	}()

	// Goroutine 2: key reader.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for range 25 {
			v, ok, e := ks.Get("alpha")
			if e != nil || !ok {
				errCh <- fmt.Errorf("Get(alpha): ok=%v err=%w", ok, e)
				return
			}
			if !strings.HasPrefix(string(v.Bytes()), "val-") {
				errCh <- fmt.Errorf("unexpected alpha value %q", string(v.Bytes()))
				v.Zero()
				return
			}
			v.Zero()

			b, ok, e := ks.Get("beta")
			if e != nil || !ok || string(b.Bytes()) != "val-init" {
				errCh <- fmt.Errorf("Get(beta): ok=%v err=%w", ok, e)
				b.Zero()
				return
			}
			b.Zero()
		}
	}()

	// Goroutine 3: vault worker.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := range 25 {
			payload := fmt.Appendf(nil, "vault-%02d", i)
			if e := vault.Put(entryB, crypto.NewSecretBytes(payload)); e != nil {
				errCh <- fmt.Errorf("vault.Put(entryB): %w", e)
				return
			}
			gotA, ok, e := vault.Get(entryA)
			if e != nil || !ok || !bytes.Equal(gotA.Bytes(), []byte("vault-init")) {
				errCh <- fmt.Errorf("vault.Get(entryA): ok=%v err=%w", ok, e)
				gotA.Zero()
				return
			}
			gotA.Zero()

			gotB, ok, e := vault.Get(entryB)
			if e != nil || !ok || !bytes.Equal(gotB.Bytes(), payload) {
				errCh <- fmt.Errorf("vault.Get(entryB): ok=%v err=%w", ok, e)
				gotB.Zero()
				return
			}
			gotB.Zero()
		}
	}()

	// Goroutines 4 & 5: two concurrent upgraders.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		var e error
		u1, e = ks.UpgradeToPQWithVaults(vault)
		if e != nil {
			errCh <- fmt.Errorf("UpgradeToPQ #1: %w", e)
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		var e error
		u2, e = ks.UpgradeToPQWithVaults(vault)
		if e != nil {
			errCh <- fmt.Errorf("UpgradeToPQ #2: %w", e)
		}
	}()

	close(start)
	wg.Wait()
	close(errCh)

	for e := range errCh {
		t.Fatal(e)
	}
	if u1 == u2 {
		t.Fatalf("expected exactly one concurrent upgrader to migrate, got u1=%v u2=%v", u1, u2)
	}

	isPQ, err := ks.IsPostQuantum()
	if err != nil || !isPQ {
		t.Fatalf("IsPostQuantum = (%v, %v), want (true, nil)", isPQ, err)
	}
	if got := fileMode(t, filepath.Join(ks.Dir(), ".lock")); got != 0o600 {
		t.Fatalf(".lock mode = %o, want 0600", got)
	}
	if got := mustGetKey(t, ks, "alpha"); got != "val-24" {
		t.Fatalf("alpha = %q, want val-24", got)
	}
	if got := mustGetKey(t, ks, "beta"); got != "val-init" {
		t.Fatalf("beta = %q, want val-init", got)
	}
	if got := mustGetKey(t, ks, "gamma"); got != "val-24" {
		t.Fatalf("gamma = %q, want val-24", got)
	}
	for _, name := range []string{"alpha", "beta", "gamma"} {
		assertPQAgeFile(t, filepath.Join(ks.Dir(), name+".age"))
	}
	for _, entry := range []string{entryA, entryB} {
		assertPQAgeFile(t, filepath.Join(vault.Dir(), entry+".age"))
	}
}

type rustParityFixture struct {
	PQIdentity                string `json:"pq_identity"`
	PQRecipient               string `json:"pq_recipient"`
	PQIdentityFileText        string `json:"pq_identity_file_text"`
	PQKeyName                 string `json:"pq_key_name"`
	PQPlaintext               string `json:"pq_plaintext"`
	PQCiphertextB64           string `json:"pq_ciphertext_b64"`
	LegacyIdentity            string `json:"legacy_identity"`
	LegacyRecipient           string `json:"legacy_recipient"`
	LegacyIdentityFileText    string `json:"legacy_identity_file_text"`
	LegacyKeyName             string `json:"legacy_key_name"`
	LegacyPlaintext           string `json:"legacy_plaintext"`
	LegacyCiphertextB64       string `json:"legacy_ciphertext_b64"`
	ScryptPassphrase          string `json:"scrypt_passphrase"`
	BundleEntry1Name          string `json:"bundle_entry_1_name"`
	BundleEntry1Value         string `json:"bundle_entry_1_value"`
	BundleEntry2Name          string `json:"bundle_entry_2_name"`
	BundleEntry2Value         string `json:"bundle_entry_2_value"`
	ScryptBundlePlaintextB64  string `json:"scrypt_bundle_plaintext_b64"`
	ScryptBundleCiphertextB64 string `json:"scrypt_bundle_ciphertext_b64"`
	CookieVaultDomain         string `json:"cookie_vault_domain"`
	CookieVaultEntryName      string `json:"cookie_vault_entry_name"`
	CookieVaultPlaintextB64   string `json:"cookie_vault_plaintext_b64"`
	CookieVaultCiphertextB64  string `json:"cookie_vault_ciphertext_b64"`
}

func loadRustParityFixture(t *testing.T) rustParityFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "go-parity", "age_keystore.json"))
	if err != nil {
		t.Fatalf("read age_keystore.json: %v", err)
	}
	var fx rustParityFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal age_keystore.json: %v", err)
	}
	return fx
}

func mustDecodeB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	return b
}

func TestRustGoldenParityVectors(t *testing.T) {
	fx := loadRustParityFixture(t)

	// 1. Rust-generated hybrid PQ identity & secret file.
	pqCT := mustDecodeB64(t, fx.PQCiphertextB64)
	statePQ, ksPQ := openTestKS(t)
	writePrivateTestFile(t, filepath.Join(ksPQ.Dir(), "identity.txt"), []byte(fx.PQIdentityFileText))
	writePrivateTestFile(t, filepath.Join(ksPQ.Dir(), fx.PQKeyName+".age"), pqCT)

	isPQ, err := ksPQ.IsPostQuantum()
	if err != nil || !isPQ {
		t.Fatalf("ksPQ.IsPostQuantum = (%v, %v), want (true, nil)", isPQ, err)
	}
	if got := mustGetKey(t, ksPQ, fx.PQKeyName); got != fx.PQPlaintext {
		t.Fatalf("ksPQ.Get(%q) = %q, want %q", fx.PQKeyName, got, fx.PQPlaintext)
	}

	// 2. Rust-generated legacy X25519 identity & secret file + upgrade to PQ.
	legacyCT := mustDecodeB64(t, fx.LegacyCiphertextB64)
	_, ksLegacy := openTestKS(t)
	writePrivateTestFile(t, filepath.Join(ksLegacy.Dir(), "identity.txt"), []byte(fx.LegacyIdentityFileText))
	writePrivateTestFile(t, filepath.Join(ksLegacy.Dir(), fx.LegacyKeyName+".age"), legacyCT)

	isPQ, err = ksLegacy.IsPostQuantum()
	if err != nil || isPQ {
		t.Fatalf("ksLegacy.IsPostQuantum = (%v, %v), want (false, nil)", isPQ, err)
	}
	if got := mustGetKey(t, ksLegacy, fx.LegacyKeyName); got != fx.LegacyPlaintext {
		t.Fatalf("ksLegacy.Get(%q) = %q, want %q", fx.LegacyKeyName, got, fx.LegacyPlaintext)
	}

	// Cross-identity negative check: legacy identity cannot decrypt PQ fixture.
	writePrivateTestFile(t, filepath.Join(ksLegacy.Dir(), "wrong_pq.age"), pqCT)
	if _, _, getErr := ksLegacy.Get("wrong_pq"); !errors.Is(getErr, keystore.ErrUndecryptable) {
		t.Fatalf("ksLegacy.Get(wrong_pq) err = %v, want ErrUndecryptable", getErr)
	}
	if rmErr := os.Remove(filepath.Join(ksLegacy.Dir(), "wrong_pq.age")); rmErr != nil {
		t.Fatalf("Remove(wrong_pq.age): %v", rmErr)
	}

	// Upgrade Rust legacy keystore to PQ and verify secret stays intact.
	if upgraded, upErr := ksLegacy.UpgradeToPQ(); upErr != nil || !upgraded {
		t.Fatalf("ksLegacy.UpgradeToPQ = (%v, %v), want (true, nil)", upgraded, upErr)
	}
	assertPQAgeFile(t, filepath.Join(ksLegacy.Dir(), fx.LegacyKeyName+".age"))
	if got := mustGetKey(t, ksLegacy, fx.LegacyKeyName); got != fx.LegacyPlaintext {
		t.Fatalf("ksLegacy.Get after PQ upgrade = %q, want %q", got, fx.LegacyPlaintext)
	}

	// 3. Rust-generated scrypt passphrase backup bundle.
	scryptCT := mustDecodeB64(t, fx.ScryptBundleCiphertextB64)
	_, ksRestore := openTestKS(t)
	if _, restoreErr := ksRestore.Restore(scryptCT, keystore.RestoreWithPassphrase{Passphrase: secretStr("wrong-passphrase")}); !errors.Is(restoreErr, keystore.ErrWrongBackupKey) {
		t.Fatalf("Restore(wrong pw) err = %v, want ErrWrongBackupKey", restoreErr)
	}
	restored, err := ksRestore.Restore(scryptCT, keystore.RestoreWithPassphrase{Passphrase: secretStr(fx.ScryptPassphrase)})
	if err != nil {
		t.Fatalf("Restore(Rust scrypt bundle): %v", err)
	}
	wantNames := []string{fx.BundleEntry1Name, fx.BundleEntry2Name}
	if !slices.Equal(restored, wantNames) {
		t.Fatalf("restored names = %v, want %v", restored, wantNames)
	}
	if got := mustGetKey(t, ksRestore, fx.BundleEntry1Name); got != fx.BundleEntry1Value {
		t.Fatalf("restored entry 1 = %q, want %q", got, fx.BundleEntry1Value)
	}
	if got := mustGetKey(t, ksRestore, fx.BundleEntry2Name); got != fx.BundleEntry2Value {
		t.Fatalf("restored entry 2 = %q, want %q", got, fx.BundleEntry2Value)
	}

	// 4. Rust-generated PQ Cookie Vault entry.
	vaultPlain := mustDecodeB64(t, fx.CookieVaultPlaintextB64)
	vaultCT := mustDecodeB64(t, fx.CookieVaultCiphertextB64)
	if gotName := crypto.CookieVaultEntryName(fx.CookieVaultDomain); gotName != fx.CookieVaultEntryName {
		t.Fatalf("CookieVaultEntryName(%q) = %q, want %q", fx.CookieVaultDomain, gotName, fx.CookieVaultEntryName)
	}

	vault, err := ksPQ.Vault(filepath.Join(statePQ, "cookies", "vault"), 1<<20)
	if err != nil {
		t.Fatalf("Vault: %v", err)
	}
	writePrivateTestFile(t, filepath.Join(vault.Dir(), fx.CookieVaultEntryName+".age"), vaultCT)
	gotVault, found, err := vault.Get(fx.CookieVaultEntryName)
	if err != nil || !found {
		t.Fatalf("vault.Get(Rust fixture) = (found=%v, err=%v), want (true, nil)", found, err)
	}
	defer gotVault.Zero()
	if !bytes.Equal(gotVault.Bytes(), vaultPlain) {
		t.Fatalf("vault plaintext mismatch: got %x, want %x", gotVault.Bytes(), vaultPlain)
	}
}

func TestConcurrentOpenOrInitAgreesOnIdentity(t *testing.T) {
	const workers = 16

	for round := range 3 {
		stateDir := t.TempDir()
		start := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, workers)

		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start

				var (
					ks  *keystore.Keystore
					err error
				)
				if idx%2 == 0 {
					ks, err = keystore.OpenOrInit(stateDir)
				} else {
					ks, err = keystore.Open(stateDir)
				}
				if err != nil {
					errCh <- fmt.Errorf("round %d worker %d open: %w", round, idx, err)
					return
				}
				keyName := fmt.Sprintf("k%d", idx)
				keyVal := fmt.Sprintf("concurrent-val-%d-%d", round, idx)
				if setErr := ks.Set(keyName, secretStr(keyVal)); setErr != nil {
					errCh <- fmt.Errorf("round %d worker %d Set(%s): %w", round, idx, keyName, setErr)
				}
			}(i)
		}

		close(start)
		wg.Wait()
		close(errCh)

		for err := range errCh {
			t.Fatal(err)
		}

		ks, err := keystore.Open(stateDir)
		if err != nil {
			t.Fatalf("round %d Open: %v", round, err)
		}
		isPQ, err := ks.IsPostQuantum()
		if err != nil || !isPQ {
			t.Fatalf("round %d IsPostQuantum = (%v, %v), want (true, nil)", round, isPQ, err)
		}

		idPath := filepath.Join(ks.Dir(), "identity.txt")
		if gotMode := fileMode(t, idPath); gotMode != 0o600 {
			t.Fatalf("round %d identity.txt mode = %o, want 0600", round, gotMode)
		}
		rawID := readTestFile(t, idPath)
		ids, err := age.ParseIdentities(bytes.NewReader(rawID))
		if err != nil {
			t.Fatalf("round %d age.ParseIdentities: %v", round, err)
		}
		if len(ids) != 1 {
			t.Fatalf("round %d len(ids) = %d, want 1", round, len(ids))
		}
		if _, ok := ids[0].(*age.HybridIdentity); !ok {
			t.Fatalf("round %d identity type = %T, want *age.HybridIdentity", round, ids[0])
		}

		// Ensure no temporary identity files remain on disk.
		dirEntries, err := os.ReadDir(ks.Dir())
		if err != nil {
			t.Fatalf("round %d ReadDir: %v", round, err)
		}
		for _, entry := range dirEntries {
			if _, isTemp := safefs.IsTempName(entry.Name()); isTemp {
				t.Fatalf("round %d leftover temp file %q", round, entry.Name())
			}
		}

		// Every worker's key must decrypt under the single agreed PQ identity.
		for i := range workers {
			keyName := fmt.Sprintf("k%d", i)
			wantVal := fmt.Sprintf("concurrent-val-%d-%d", round, i)
			if got := mustGetKey(t, ks, keyName); got != wantVal {
				t.Fatalf("round %d Get(%s) = %q, want %q", round, keyName, got, wantVal)
			}
		}
	}
}

func TestUpgradeOnStartupZeroWriteOnReadOnlyPQDir(t *testing.T) {
	stateDir := t.TempDir()
	ks, err := keystore.OpenOrInit(stateDir)
	if err != nil {
		t.Fatalf("OpenOrInit: %v", err)
	}
	lockPath := filepath.Join(ks.Dir(), ".lock")
	if rmErr := os.Remove(lockPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		t.Fatalf("Remove(.lock): %v", rmErr)
	}

	idPath := filepath.Join(ks.Dir(), "identity.txt")
	t.Cleanup(func() {
		//nolint:gosec // G302: directories require owner search/execute bit (0700) for cleanup.
		if chErr := os.Chmod(ks.Dir(), 0o700); chErr != nil {
			t.Logf("cleanup chmod dir: %v", chErr)
		}
		if chErr := os.Chmod(idPath, 0o600); chErr != nil {
			t.Logf("cleanup chmod identity: %v", chErr)
		}
	})

	if chErr := os.Chmod(idPath, 0o400); chErr != nil {
		t.Fatalf("Chmod(identity.txt, 0400): %v", chErr)
	}
	//nolint:gosec // G302: read-only directory requires owner search/execute bit (0500).
	if chErr := os.Chmod(ks.Dir(), 0o500); chErr != nil {
		t.Fatalf("Chmod(dir, 0500): %v", chErr)
	}

	upgraded, err := keystore.UpgradeOnStartup(stateDir)
	if err != nil || upgraded {
		t.Fatalf("UpgradeOnStartup(read-only PQ dir) = (%v, %v), want (false, nil)", upgraded, err)
	}

	// Verify zero files created (specifically no .lock) and modes untouched.
	entries, err := os.ReadDir(ks.Dir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"identity.txt"}) {
		t.Fatalf("dir entries after UpgradeOnStartup = %v, want [identity.txt]", names)
	}
	if got := fileMode(t, ks.Dir()); got != 0o500 {
		t.Fatalf("dir mode changed to %o, want 0500", got)
	}
	if got := fileMode(t, idPath); got != 0o400 {
		t.Fatalf("identity.txt mode changed to %o, want 0400", got)
	}

	// Symlinked keystore directory must be refused.
	symState := t.TempDir()
	outside := t.TempDir()
	if symErr := os.Symlink(outside, filepath.Join(symState, "keystore")); symErr != nil {
		t.Fatalf("Symlink(keystore): %v", symErr)
	}
	if _, symUpErr := keystore.UpgradeOnStartup(symState); !errors.Is(symUpErr, safefs.ErrSymlink) {
		t.Fatalf("UpgradeOnStartup(symlink keystore) err = %v, want safefs.ErrSymlink", symUpErr)
	}
}

func TestBackupAndRestorePointerForms(t *testing.T) {
	_, from := openTestKS(t)
	if err := from.Set("search", secretStr(testKey)); err != nil {
		t.Fatalf("Set(search): %v", err)
	}

	// Pointer forms for passphrase backup and restore.
	pwBundle, count, err := from.Export(&keystore.BackupToPassphrase{Passphrase: secretStr("ptr-pw")})
	if err != nil || count != 1 {
		t.Fatalf("Export(&BackupToPassphrase) = (%d, %v), want (1, nil)", count, err)
	}
	_, toPW := openTestKS(t)
	restored, err := toPW.Restore(pwBundle, &keystore.RestoreWithPassphrase{Passphrase: secretStr("ptr-pw")})
	if err != nil || !slices.Equal(restored, []string{"search"}) {
		t.Fatalf("Restore(&RestoreWithPassphrase) = (%v, %v), want ([search], nil)", restored, err)
	}
	if got := mustGetKey(t, toPW, "search"); got != testKey {
		t.Fatalf("toPW.Get(search) = %q, want %q", got, testKey)
	}

	// Pointer forms for recipient backup and identity restore.
	pqIDText, pqRecipient := generateOfflinePQIdentity(t)
	recBundle, count, err := from.Export(&keystore.BackupToRecipient{Recipient: pqRecipient})
	if err != nil || count != 1 {
		t.Fatalf("Export(&BackupToRecipient) = (%d, %v), want (1, nil)", count, err)
	}
	_, toRec := openTestKS(t)
	restored, err = toRec.Restore(recBundle, &keystore.RestoreWithIdentity{Identity: secretStr(pqIDText)})
	if err != nil || !slices.Equal(restored, []string{"search"}) {
		t.Fatalf("Restore(&RestoreWithIdentity) = (%v, %v), want ([search], nil)", restored, err)
	}
	if got := mustGetKey(t, toRec, "search"); got != testKey {
		t.Fatalf("toRec.Get(search) = %q, want %q", got, testKey)
	}

	// Typed nil pointers fail closed without panicking.
	if _, _, err := from.Export((*keystore.BackupToPassphrase)(nil)); !errors.Is(err, keystore.ErrEmptyPassphrase) {
		t.Fatalf("Export(nil *BackupToPassphrase) err = %v, want ErrEmptyPassphrase", err)
	}
	if _, _, err := from.Export((*keystore.BackupToRecipient)(nil)); !errors.Is(err, keystore.ErrBadRecipient) {
		t.Fatalf("Export(nil *BackupToRecipient) err = %v, want ErrBadRecipient", err)
	}
	if _, err := toPW.Restore(pwBundle, (*keystore.RestoreWithPassphrase)(nil)); !errors.Is(err, keystore.ErrWrongBackupKey) {
		t.Fatalf("Restore(nil *RestoreWithPassphrase) err = %v, want ErrWrongBackupKey", err)
	}
	if _, err := toRec.Restore(recBundle, (*keystore.RestoreWithIdentity)(nil)); !errors.Is(err, keystore.ErrWrongBackupKey) {
		t.Fatalf("Restore(nil *RestoreWithIdentity) err = %v, want ErrWrongBackupKey", err)
	}
}
