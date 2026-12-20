//go:build unix

package keystore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"filippo.io/age"
	"golang.org/x/sys/unix"

	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	identityFileName       = "identity.txt"
	lockFileName           = ".lock"
	ageSuffix              = ".age"
	identityCap            = 4 * MaxValue
	vaultOverhead          = 64 * 1024
	keyCiphertextCap       = MaxValue + vaultOverhead
	defaultVaultUpgradeCap = (16 * 1024 * 1024) + vaultOverhead

	identityHeader        = "# Mixtape hub keystore identity. Back it up with `mixtape-hub keystore export`.\n# public key: "
	legacyFallbackComment = "# legacy fallback retained during post-quantum upgrade\n"
)

var (
	identityTempSeq atomic.Uint64
	lockOpenMu      sync.Mutex
)

// Keystore manages age-encrypted MCP secrets under <state>/keystore/.
type Keystore struct {
	dir string
}

type hubIdentities struct {
	ids []age.Identity
}

func (h hubIdentities) primaryRecipient() (age.Recipient, error) {
	if pq := h.firstPQ(); pq != nil {
		return pq.Recipient(), nil
	}
	for _, id := range h.ids {
		if legacy, ok := id.(*age.X25519Identity); ok {
			return legacy.Recipient(), nil
		}
	}
	return nil, ErrBadIdentity
}

func (h hubIdentities) decrypt(ciphertext []byte) (*crypto.SecretBytes, error) {
	return crypto.AgeDecrypt(ciphertext, h.ids...)
}

func (h hubIdentities) isPurePQ() bool {
	if len(h.ids) == 0 {
		return false
	}
	for _, id := range h.ids {
		if _, ok := id.(*age.HybridIdentity); !ok {
			return false
		}
	}
	return true
}

func (h hubIdentities) firstPQ() *age.HybridIdentity {
	for _, id := range h.ids {
		if pq, ok := id.(*age.HybridIdentity); ok {
			return pq
		}
	}
	return nil
}

func (h hubIdentities) legacyIdentities() []*age.X25519Identity {
	var out []*age.X25519Identity
	for _, id := range h.ids {
		if legacy, ok := id.(*age.X25519Identity); ok {
			out = append(out, legacy)
		}
	}
	return out
}

// ValidName reports whether name is a valid keystore key name: 1 to MaxName
// lowercase ASCII letters, digits, '.', '-', or '_', starting with a lowercase
// letter or digit. Matches Rust mixtape_core::catalog::mcp_gateway::valid_key_name.
func ValidName(name string) bool {
	if len(name) == 0 || len(name) > MaxName {
		return false
	}
	for i := range len(name) {
		c := name[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLower && !isDigit {
				return false
			}
			continue
		}
		if !isLower && !isDigit && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func validValue(value []byte) bool {
	if len(value) == 0 || len(value) > MaxValue {
		return false
	}
	if !utf8.Valid(value) {
		return false
	}
	return !bytes.ContainsAny(value, "\n\r\x00")
}

// Open opens the keystore under <stateDir>/keystore, creating the folder (mode
// 0700) if missing and tightening existing identity.txt and .lock files to mode
// 0600. The hub identity is created lazily on first write (use OpenOrInit to
// create it eagerly).
func Open(stateDir string) (*Keystore, error) {
	if stateDir == "" {
		return nil, fmt.Errorf("%w: empty state directory", safefs.ErrInvalidPath)
	}
	dir := filepath.Join(stateDir, "keystore")
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(root)

	for _, name := range []string{identityFileName, lockFileName} {
		info, lstatErr := root.Lstat(name)
		if lstatErr == nil && info.Mode().IsRegular() {
			if chmodErr := root.Chmod(name, 0o600); chmodErr != nil && !errors.Is(chmodErr, os.ErrNotExist) {
				return nil, chmodErr
			}
		}
	}
	return &Keystore{dir: dir}, nil
}

// OpenOrInit opens the keystore under <stateDir>/keystore and ensures a hybrid
// post-quantum identity.txt exists on disk.
func OpenOrInit(stateDir string) (*Keystore, error) {
	ks, err := Open(stateDir)
	if err != nil {
		return nil, err
	}
	root, err := ks.openRoot()
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(root)

	lock, err := ks.lockShared(root)
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(lock)

	if _, err := ks.identity(root); err != nil {
		return nil, err
	}
	return ks, nil
}

// UpgradeOnStartup upgrades a legacy X25519 keystore (and <stateDir>/cookies/vault
// if present) to hybrid post-quantum (ML-KEM-768 + X25519) on hub startup.
//
// Returns (false, nil) with zero filesystem writes when identity.txt does not
// exist yet or is already pure post-quantum. Returns (true, nil) when an
// upgrade or crash-recovery resume completed.
func UpgradeOnStartup(stateDir string) (bool, error) {
	if stateDir == "" {
		return false, fmt.Errorf("%w: empty state directory", safefs.ErrInvalidPath)
	}
	ksDir := filepath.Join(stateDir, "keystore")
	root, err := safefs.OpenRootNoSymlinkAncestors(ksDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	raw, readErr := root.ReadFileCapped(identityFileName, identityCap)
	closeIgnoreErr(root)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return false, nil
		}
		return false, readErr
	}
	ids, parseErr := parseStrictIdentities(raw)
	clear(raw)
	if parseErr != nil {
		return false, parseErr
	}
	if ids.isPurePQ() {
		return false, nil
	}

	ks, err := Open(stateDir)
	if err != nil {
		return false, err
	}
	return ks.UpgradeToPQ()
}

// Dir returns the filesystem directory holding this keystore.
func (k *Keystore) Dir() string {
	return k.dir
}

func (k *Keystore) openRoot() (*safefs.Root, error) {
	return safefs.OpenRootNoSymlinkAncestors(k.dir)
}

func (k *Keystore) openLock(root *safefs.Root) (*safefs.FileLock, error) {
	// Serialize in-process lock-file open/creation and retry transient ENOENT
	// from Darwin/APFS concurrent openat(O_CREATE|O_NOFOLLOW) on a brand-new
	// keystore directory. Blocking flock(2) happens outside lockOpenMu.
	const maxAttempts = 8
	var lastErr error
	for attempt := range maxAttempts {
		lockOpenMu.Lock()
		lock, err := safefs.OpenFileLockInRoot(root.Raw(), lockFileName)
		lockOpenMu.Unlock()
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		lastErr = err
		if attempt+1 < maxAttempts {
			time.Sleep(time.Duration(attempt+1) * time.Millisecond)
		}
	}
	return nil, lastErr
}

func (k *Keystore) lockShared(root *safefs.Root) (*safefs.FileLock, error) {
	lock, err := k.openLock(root)
	if err != nil {
		return nil, err
	}
	if err := lock.LockShared(); err != nil {
		closeIgnoreErr(lock)
		return nil, err
	}
	return lock, nil
}

func (k *Keystore) lockExclusive(root *safefs.Root) (*safefs.FileLock, error) {
	lock, err := k.openLock(root)
	if err != nil {
		return nil, err
	}
	if err := lock.LockExclusive(); err != nil {
		closeIgnoreErr(lock)
		return nil, err
	}
	return lock, nil
}

func (k *Keystore) identity(root *safefs.Root) (hubIdentities, error) {
	raw, err := root.ReadFileCapped(identityFileName, identityCap)
	if err == nil {
		defer clear(raw)
		return parseStrictIdentities(raw)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return hubIdentities{}, err
	}

	rawRoot := root.Raw()
	if rawRoot == nil {
		return hubIdentities{}, safefs.ErrInvalidPath
	}

	pq, err := crypto.GenerateAgePQIdentity()
	if err != nil {
		return hubIdentities{}, err
	}
	text := formatPQIdentity(pq)
	defer clear(text)

	tmpName := fmt.Sprintf(".%s.mixtape-%d-%d", identityFileName, os.Getpid(), identityTempSeq.Add(1)-1)
	f, createErr := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if createErr != nil {
		return hubIdentities{}, createErr
	}
	defer func() {
		if rmErr := root.Remove(tmpName); rmErr != nil {
			_ = rmErr
		}
	}()

	if writeErr := writeAndSyncTempIdentity(f, text); writeErr != nil {
		return hubIdentities{}, writeErr
	}

	if linkErr := rawRoot.Link(tmpName, identityFileName); linkErr != nil {
		if errors.Is(linkErr, os.ErrExist) {
			// Another process or goroutine published identity.txt first;
			// because it was written, synced, and closed before linking,
			// identity.txt is already complete.
			existing, readErr := root.ReadFileCapped(identityFileName, identityCap)
			if readErr != nil {
				return hubIdentities{}, readErr
			}
			defer clear(existing)
			return parseStrictIdentities(existing)
		}
		return hubIdentities{}, linkErr
	}

	syncRootDirBestEffort(root)
	return hubIdentities{ids: []age.Identity{pq}}, nil
}

func writeAndSyncTempIdentity(f *os.File, text []byte) error {
	if err := f.Chmod(0o600); err != nil {
		closeIgnoreErr(f)
		return err
	}
	if _, err := f.Write(text); err != nil {
		closeIgnoreErr(f)
		return err
	}
	if err := f.Sync(); err != nil {
		closeIgnoreErr(f)
		return err
	}
	return f.Close()
}

// IsPostQuantum reports whether this keystore uses a pure hybrid post-quantum
// (ML-KEM-768 + X25519) identity with no legacy X25519 fallback remaining.
// Returns (true, nil) if identity.txt does not exist yet (first write creates
// a PQ identity) or contains only PQ identity lines.
func (k *Keystore) IsPostQuantum() (bool, error) {
	root, err := k.openRoot()
	if err != nil {
		return false, err
	}
	defer closeIgnoreErr(root)

	lock, err := k.lockShared(root)
	if err != nil {
		return false, err
	}
	defer closeIgnoreErr(lock)

	raw, err := root.ReadFileCapped(identityFileName, identityCap)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, err
	}
	defer clear(raw)

	ids, err := parseStrictIdentities(raw)
	if err != nil {
		return false, err
	}
	return ids.isPurePQ(), nil
}

// Set stores or replaces the secret named name as an atomically written,
// mode-0600 age file encrypted to the hub's primary identity.
func (k *Keystore) Set(name string, value *crypto.SecretBytes) error {
	root, err := k.openRoot()
	if err != nil {
		return err
	}
	defer closeIgnoreErr(root)

	lock, err := k.lockShared(root)
	if err != nil {
		return err
	}
	defer closeIgnoreErr(lock)

	return k.setUnlocked(root, name, value)
}

func (k *Keystore) setUnlocked(root *safefs.Root, name string, value *crypto.SecretBytes) error {
	if !ValidName(name) {
		return ErrBadName
	}
	if secret.LooksLikeSecret(name) {
		return ErrNameLooksLikeKey
	}
	if value == nil || !validValue(value.Bytes()) {
		return ErrBadValue
	}
	ids, err := k.identity(root)
	if err != nil {
		return err
	}
	recipient, err := ids.primaryRecipient()
	if err != nil {
		return err
	}
	ct, err := crypto.AgeEncrypt(value.Bytes(), recipient)
	if err != nil {
		return err
	}
	return root.WriteAtomic(name+ageSuffix, ct, 0o600)
}

// Get decrypts and returns the secret named name, or (nil, false, nil) if no
// key with that name exists.
func (k *Keystore) Get(name string) (*crypto.SecretBytes, bool, error) {
	if !ValidName(name) {
		return nil, false, ErrBadName
	}
	root, err := k.openRoot()
	if err != nil {
		return nil, false, err
	}
	defer closeIgnoreErr(root)

	lock, err := k.lockShared(root)
	if err != nil {
		return nil, false, err
	}
	defer closeIgnoreErr(lock)

	return k.getUnlocked(root, name)
}

func (k *Keystore) getUnlocked(root *safefs.Root, name string) (*crypto.SecretBytes, bool, error) {
	if !ValidName(name) {
		return nil, false, ErrBadName
	}
	ct, err := root.ReadFileCapped(name+ageSuffix, keyCiphertextCap)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	ids, err := k.identity(root)
	if err != nil {
		return nil, false, err
	}
	plain, err := ids.decrypt(ct)
	if err != nil {
		return nil, false, &UndecryptableError{Name: name}
	}
	if !utf8.Valid(plain.Bytes()) {
		plain.Zero()
		return nil, false, &UndecryptableError{Name: name}
	}
	return plain, true, nil
}

// Exists reports whether a regular encrypted key file named name is stored,
// without decrypting it and without following symlinks.
func (k *Keystore) Exists(name string) bool {
	if !ValidName(name) {
		return false
	}
	root, err := k.openRoot()
	if err != nil {
		return false
	}
	defer closeIgnoreErr(root)

	info, err := root.Lstat(name + ageSuffix)
	if err != nil || info == nil {
		return false
	}
	return info.Mode().IsRegular()
}

// List returns the sorted names of all stored regular keystore keys without
// decrypting anything and without following symlinks.
func (k *Keystore) List() ([]string, error) {
	root, err := k.openRoot()
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(root)

	lock, err := k.lockShared(root)
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(lock)

	return k.listUnlocked(root)
}

func (k *Keystore) listUnlocked(root *safefs.Root) ([]string, error) {
	entries, err := readRootDir(root)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ageSuffix)
		if !ok || !ValidName(name) {
			continue
		}
		if entry.Type().IsRegular() {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// Delete removes the key named name and reports whether a file existed.
func (k *Keystore) Delete(name string) (bool, error) {
	if !ValidName(name) {
		return false, ErrBadName
	}
	root, err := k.openRoot()
	if err != nil {
		return false, err
	}
	defer closeIgnoreErr(root)

	lock, err := k.lockShared(root)
	if err != nil {
		return false, err
	}
	defer closeIgnoreErr(lock)

	if err := root.Remove(name + ageSuffix); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Export encrypts every keystore secret (strictly excluding Cookie Vault
// entries) into a single Mixtape keystore backup bundle encrypted to to.
// Returns the age ciphertext and the count of exported keys.
func (k *Keystore) Export(to BackupTo) ([]byte, int, error) {
	var (
		passphrase string
		recipient  age.Recipient
		useScrypt  bool
	)
	switch target := to.(type) {
	case BackupToPassphrase:
		if target.Passphrase == nil || target.Passphrase.Len() == 0 {
			return nil, 0, ErrEmptyPassphrase
		}
		passphrase = string(target.Passphrase.Bytes())
		useScrypt = true
	case *BackupToPassphrase:
		if target == nil || target.Passphrase == nil || target.Passphrase.Len() == 0 {
			return nil, 0, ErrEmptyPassphrase
		}
		passphrase = string(target.Passphrase.Bytes())
		useScrypt = true
	case BackupToRecipient:
		rec, err := crypto.ParseAgeRecipient(target.Recipient)
		if err != nil {
			return nil, 0, ErrBadRecipient
		}
		recipient = rec
	case *BackupToRecipient:
		if target == nil {
			return nil, 0, ErrBadRecipient
		}
		rec, err := crypto.ParseAgeRecipient(target.Recipient)
		if err != nil {
			return nil, 0, ErrBadRecipient
		}
		recipient = rec
	default:
		return nil, 0, ErrBadRecipient
	}

	root, err := k.openRoot()
	if err != nil {
		return nil, 0, err
	}
	defer closeIgnoreErr(root)

	lock, err := k.lockShared(root)
	if err != nil {
		return nil, 0, err
	}
	defer closeIgnoreErr(lock)

	names, err := k.listUnlocked(root)
	if err != nil {
		return nil, 0, err
	}
	entries := make([]crypto.BundleEntry, 0, len(names))
	defer func() {
		zeroBundleEntries(entries)
	}()

	for _, name := range names {
		val, found, getErr := k.getUnlocked(root, name)
		if getErr != nil {
			return nil, 0, getErr
		}
		if found {
			entries = append(entries, crypto.BundleEntry{
				Name:  name,
				Value: val,
			})
		}
	}

	plain, err := crypto.EncodeKeystoreBundle(entries)
	if err != nil {
		return nil, 0, err
	}
	defer plain.Zero()

	var ct []byte
	if useScrypt {
		ct, err = crypto.AgeEncryptPassphrase(plain.Bytes(), passphrase)
	} else {
		ct, err = crypto.AgeEncrypt(plain.Bytes(), recipient)
	}
	if err != nil {
		return nil, 0, err
	}
	return ct, len(entries), nil
}

// Restore decrypts a backup created by Export and writes every key into this
// keystore, replacing keys with the same name. Returns the restored key names.
func (k *Keystore) Restore(bundle []byte, with RestoreWith) ([]string, error) {
	var (
		plain *crypto.SecretBytes
		err   error
	)
	switch cred := with.(type) {
	case RestoreWithPassphrase:
		if cred.Passphrase == nil || cred.Passphrase.Len() == 0 {
			return nil, ErrWrongBackupKey
		}
		plain, err = crypto.AgeDecryptPassphrase(bundle, string(cred.Passphrase.Bytes()))
		if err != nil {
			return nil, ErrWrongBackupKey
		}
	case *RestoreWithPassphrase:
		if cred == nil || cred.Passphrase == nil || cred.Passphrase.Len() == 0 {
			return nil, ErrWrongBackupKey
		}
		plain, err = crypto.AgeDecryptPassphrase(bundle, string(cred.Passphrase.Bytes()))
		if err != nil {
			return nil, ErrWrongBackupKey
		}
	case RestoreWithIdentity:
		if cred.Identity == nil {
			return nil, ErrWrongBackupKey
		}
		ids, parseErr := parseRestoreIdentities(cred.Identity.Bytes())
		if parseErr != nil {
			return nil, ErrWrongBackupKey
		}
		plain, err = ids.decrypt(bundle)
		if err != nil {
			return nil, ErrWrongBackupKey
		}
	case *RestoreWithIdentity:
		if cred == nil || cred.Identity == nil {
			return nil, ErrWrongBackupKey
		}
		ids, parseErr := parseRestoreIdentities(cred.Identity.Bytes())
		if parseErr != nil {
			return nil, ErrWrongBackupKey
		}
		plain, err = ids.decrypt(bundle)
		if err != nil {
			return nil, ErrWrongBackupKey
		}
	default:
		return nil, ErrWrongBackupKey
	}
	defer plain.Zero()

	entries, err := crypto.DecodeKeystoreBundle(plain.Bytes())
	if err != nil {
		return nil, ErrNotABundle
	}
	defer zeroBundleEntries(entries)

	root, err := k.openRoot()
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(root)

	lock, err := k.lockShared(root)
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(lock)

	restored := make([]string, 0, len(entries))
	for _, entry := range entries {
		if setErr := k.setUnlocked(root, entry.Name, entry.Value); setErr != nil {
			return nil, setErr
		}
		restored = append(restored, entry.Name)
	}
	return restored, nil
}

// UpgradeToPQ upgrades a legacy X25519 keystore (and the hub's cookie vault at
// <state>/cookies/vault if present) to hybrid post-quantum (ML-KEM-768 +
// X25519) via a crash-safe 3-phase migration under an exclusive .lock.
//
// Returns (false, nil) if identity.txt does not exist yet or is already pure
// PQ, and (true, nil) if an upgrade or crash-recovery resume completed.
func (k *Keystore) UpgradeToPQ() (bool, error) {
	return k.UpgradeToPQWithVaults()
}

// UpgradeToPQWithVaults is like UpgradeToPQ and additionally re-encrypts every
// entry in the supplied Vault handles (alongside auto-discovered
// <state>/cookies/vault when present) before removing the legacy X25519
// fallback from identity.txt.
func (k *Keystore) UpgradeToPQWithVaults(vaults ...*Vault) (bool, error) {
	root, err := k.openRoot()
	if err != nil {
		return false, err
	}
	defer closeIgnoreErr(root)

	lock, err := k.lockExclusive(root)
	if err != nil {
		return false, err
	}
	defer closeIgnoreErr(lock)

	raw, err := root.ReadFileCapped(identityFileName, identityCap)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	current, parseErr := parseStrictIdentities(raw)
	clear(raw)
	if parseErr != nil {
		return false, parseErr
	}
	if current.isPurePQ() {
		return false, nil
	}

	// Phase 1: write the target PQ identity together with all legacy X25519
	// fallback identities before touching any .age file. When resuming an
	// interrupted upgrade, reuse the existing PQ identity so already-upgraded
	// files stay decryptable.
	legacy := current.legacyIdentities()
	pq := current.firstPQ()
	needsPhase1Write := false
	if pq == nil {
		var genErr error
		pq, genErr = crypto.GenerateAgePQIdentity()
		if genErr != nil {
			return false, genErr
		}
		needsPhase1Write = true
	}
	if needsPhase1Write {
		transitional := formatTransitionalIdentity(pq, legacy)
		writeErr := root.WriteAtomic(identityFileName, transitional, 0o600)
		clear(transitional)
		if writeErr != nil {
			return false, writeErr
		}
	}

	decryptIDs := make([]age.Identity, 0, 1+len(legacy))
	decryptIDs = append(decryptIDs, pq)
	for _, leg := range legacy {
		decryptIDs = append(decryptIDs, leg)
	}
	decryptSet := hubIdentities{ids: decryptIDs}
	pqRecipient := pq.Recipient()

	// Phase 2a: atomically re-encrypt every regular keystore .age file to the
	// PQ recipient, failing closed on directory enumeration or decrypt errors.
	names, err := k.listUnlocked(root)
	if err != nil {
		return false, err
	}
	for _, name := range names {
		fileName := name + ageSuffix
		ct, readErr := root.ReadFileCapped(fileName, keyCiphertextCap)
		if readErr != nil {
			if errors.Is(readErr, os.ErrNotExist) {
				continue
			}
			return false, readErr
		}
		plain, decErr := decryptSet.decrypt(ct)
		if decErr != nil {
			return false, &UndecryptableError{Name: name}
		}
		newCT, encErr := crypto.AgeEncrypt(plain.Bytes(), pqRecipient)
		plain.Zero()
		if encErr != nil {
			return false, encErr
		}
		if writeErr := root.WriteAtomic(fileName, newCT, 0o600); writeErr != nil {
			return false, writeErr
		}
	}

	// Phase 2b: atomically re-encrypt every regular entry in caller-supplied
	// vaults plus the standard hub cookie vault <state>/cookies/vault (only
	// when present as real non-symlink directories).
	vaultSpecs, err := k.collectVaultSpecs(vaults)
	if err != nil {
		return false, err
	}
	for _, spec := range vaultSpecs {
		if _, reencErr := reencryptVaultDir(spec.dir, spec.cap, decryptSet, pqRecipient); reencErr != nil {
			return false, reencErr
		}
	}

	// Phase 3: all files are now synced as pure PQ; atomically finalize
	// identity.txt to hold only the hybrid PQ identity.
	finalText := formatPQIdentity(pq)
	writeErr := root.WriteAtomic(identityFileName, finalText, 0o600)
	clear(finalText)
	if writeErr != nil {
		return false, writeErr
	}
	return true, nil
}

type vaultUpgradeSpec struct {
	dir string
	cap int64
}

func (k *Keystore) collectVaultSpecs(vaults []*Vault) ([]vaultUpgradeSpec, error) {
	var specs []vaultUpgradeSpec
	for _, v := range vaults {
		if v == nil {
			continue
		}
		ok, err := realDirIfPresent(v.dir)
		if err != nil {
			return nil, err
		}
		if ok && !containsSameDir(specs, v.dir) {
			specs = append(specs, vaultUpgradeSpec{
				dir: v.dir,
				cap: v.readCap(),
			})
		}
	}

	stateDir := filepath.Dir(k.dir)
	cookiesDir := filepath.Join(stateDir, "cookies")
	cookiesOK, err := realDirIfPresent(cookiesDir)
	if err != nil {
		return nil, err
	}
	if cookiesOK {
		cookiesVault := filepath.Join(cookiesDir, "vault")
		vaultOK, vaultErr := realDirIfPresent(cookiesVault)
		if vaultErr != nil {
			return nil, vaultErr
		}
		if vaultOK && !containsSameDir(specs, cookiesVault) {
			specs = append(specs, vaultUpgradeSpec{
				dir: cookiesVault,
				cap: defaultVaultUpgradeCap,
			})
		}
	}
	return specs, nil
}

func parseStrictIdentities(raw []byte) (hubIdentities, error) {
	ids, err := crypto.ParseAgeIdentityFile(raw)
	if err != nil {
		return hubIdentities{}, ErrBadIdentity
	}
	return hubIdentities{ids: ids}, nil
}

func parseRestoreIdentities(raw []byte) (hubIdentities, error) {
	if !utf8.Valid(raw) {
		return hubIdentities{}, ErrWrongBackupKey
	}
	var ids []age.Identity
	for line := range strings.SplitSeq(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		id, err := crypto.ParseAgeIdentityLine(trimmed)
		if err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return hubIdentities{}, ErrWrongBackupKey
	}
	return hubIdentities{ids: ids}, nil
}

func formatPQIdentity(pq *age.HybridIdentity) []byte {
	pubkey := pq.Recipient().String()
	sec := pq.String()
	buf := make([]byte, 0, len(identityHeader)+len(pubkey)+1+len(sec)+1)
	buf = append(buf, identityHeader...)
	buf = append(buf, pubkey...)
	buf = append(buf, '\n')
	buf = append(buf, sec...)
	buf = append(buf, '\n')
	return buf
}

func formatTransitionalIdentity(pq *age.HybridIdentity, legacy []*age.X25519Identity) []byte {
	pubkey := pq.Recipient().String()
	pqSec := pq.String()
	legacySecs := make([]string, len(legacy))
	extraLen := 0
	for i, id := range legacy {
		s := id.String()
		legacySecs[i] = s
		extraLen += len(s) + 1
	}
	total := len(identityHeader) + len(pubkey) + 1 + len(pqSec) + 1 + len(legacyFallbackComment) + extraLen
	buf := make([]byte, 0, total)
	buf = append(buf, identityHeader...)
	buf = append(buf, pubkey...)
	buf = append(buf, '\n')
	buf = append(buf, pqSec...)
	buf = append(buf, '\n')
	buf = append(buf, legacyFallbackComment...)
	for _, s := range legacySecs {
		buf = append(buf, s...)
		buf = append(buf, '\n')
	}
	return buf
}

func privateDir(dir string) error {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return fmt.Errorf("%w: empty or NUL-containing directory path", safefs.ErrInvalidPath)
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", safefs.ErrSymlink, dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s", safefs.ErrNotDir, dir)
	}
	//nolint:gosec // G302: private directories require owner search/execute bit (0700).
	return os.Chmod(dir, 0o700)
}

func realDirIfPresent(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, nil
	}
	return info.IsDir(), nil
}

func sameDir(a, b string) bool {
	ca, errA := filepath.EvalSymlinks(a)
	cb, errB := filepath.EvalSymlinks(b)
	if errA == nil && errB == nil {
		return ca == cb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func containsSameDir(specs []vaultUpgradeSpec, dir string) bool {
	for _, s := range specs {
		if sameDir(s.dir, dir) {
			return true
		}
	}
	return false
}

func zeroBundleEntries(entries []crypto.BundleEntry) {
	for i := range entries {
		entries[i].Value.Zero()
	}
}

func readRootDir(root *safefs.Root) ([]os.DirEntry, error) {
	d, err := root.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(d)
	return d.ReadDir(-1)
}

func syncRootDirBestEffort(root *safefs.Root) {
	d, err := root.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return
	}
	if syncErr := d.Sync(); syncErr != nil {
		_ = syncErr
	}
	closeIgnoreErr(d)
}

func closeIgnoreErr(c interface{ Close() error }) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}
