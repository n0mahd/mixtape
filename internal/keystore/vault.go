//go:build unix

package keystore

import (
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"filippo.io/age"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Vault stores opaque encrypted blobs in their own 0700 folder under
// 32-lowercase-hex filenames, sharing the hub Keystore's identity. Vault
// entries are strictly excluded from Keystore.Export.
type Vault struct {
	keystore *Keystore
	dir      string
	max      int
}

// ValidVaultEntryName reports whether name is exactly 32 lowercase hexadecimal
// characters (no dots, slashes, or uppercase characters).
func ValidVaultEntryName(name string) bool {
	if len(name) != 32 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		isDigit := c >= '0' && c <= '9'
		isHexLower := c >= 'a' && c <= 'f'
		if !isDigit && !isHexLower {
			return false
		}
	}
	return true
}

// Vault opens or creates a private (mode 0700) Vault in dir whose entries are
// capped at maxBytes of plaintext, encrypted to this Keystore's identity.
func (k *Keystore) Vault(dir string, maxBytes int) (*Vault, error) {
	if maxBytes < 0 {
		return nil, fmt.Errorf("%w: negative maxBytes %d", safefs.ErrInvalidPath, maxBytes)
	}
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	return &Vault{
		keystore: k,
		dir:      dir,
		max:      maxBytes,
	}, nil
}

// Dir returns the filesystem directory holding this Vault.
func (v *Vault) Dir() string {
	return v.dir
}

func (v *Vault) readCap() int64 {
	maxVal := int64(v.max)
	if maxVal >= math.MaxInt64-vaultOverhead {
		return math.MaxInt64
	}
	return maxVal + vaultOverhead
}

func listVaultEntryNames(root *safefs.Root) ([]string, error) {
	entries, err := readRootDir(root)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ageSuffix)
		if !ok || !ValidVaultEntryName(name) {
			continue
		}
		if entry.Type().IsRegular() {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// List returns the sorted names of all regular stored vault entries without
// decrypting anything and without following symlinks.
func (v *Vault) List() ([]string, error) {
	kRoot, err := v.keystore.openRoot()
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(kRoot)

	lock, err := v.keystore.lockShared(kRoot)
	if err != nil {
		return nil, err
	}
	defer closeIgnoreErr(lock)

	vRoot, err := safefs.OpenRootNoSymlinkAncestors(v.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []string{}, nil
		}
		return nil, err
	}
	defer closeIgnoreErr(vRoot)

	return listVaultEntryNames(vRoot)
}

// Put encrypts plain to the hub's primary identity and writes it atomically to
// <dir>/<name>.age (mode 0600).
func (v *Vault) Put(name string, plain *crypto.SecretBytes) error {
	if !ValidVaultEntryName(name) {
		return ErrBadEntryName
	}
	var raw []byte
	if plain != nil {
		raw = plain.Bytes()
	}
	if len(raw) > v.max {
		return &TooLargeError{Max: v.max}
	}

	kRoot, err := v.keystore.openRoot()
	if err != nil {
		return err
	}
	defer closeIgnoreErr(kRoot)

	lock, err := v.keystore.lockShared(kRoot)
	if err != nil {
		return err
	}
	defer closeIgnoreErr(lock)

	ids, err := v.keystore.identity(kRoot)
	if err != nil {
		return err
	}
	recipient, err := ids.primaryRecipient()
	if err != nil {
		return err
	}
	ct, err := crypto.AgeEncrypt(raw, recipient)
	if err != nil {
		return err
	}

	vRoot, err := safefs.OpenRootNoSymlinkAncestors(v.dir)
	if err != nil {
		return err
	}
	defer closeIgnoreErr(vRoot)

	return vRoot.WriteAtomic(name+ageSuffix, ct, 0o600)
}

// Get decrypts and returns the vault entry named name, or (nil, false, nil) if
// no entry with that name exists.
func (v *Vault) Get(name string) (*crypto.SecretBytes, bool, error) {
	if !ValidVaultEntryName(name) {
		return nil, false, ErrBadEntryName
	}

	kRoot, err := v.keystore.openRoot()
	if err != nil {
		return nil, false, err
	}
	defer closeIgnoreErr(kRoot)

	lock, err := v.keystore.lockShared(kRoot)
	if err != nil {
		return nil, false, err
	}
	defer closeIgnoreErr(lock)

	vRoot, err := safefs.OpenRootNoSymlinkAncestors(v.dir)
	if err != nil {
		return nil, false, err
	}
	defer closeIgnoreErr(vRoot)

	ct, err := vRoot.ReadFileCapped(name+ageSuffix, v.readCap())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}

	ids, err := v.keystore.identity(kRoot)
	if err != nil {
		return nil, false, err
	}
	plain, err := ids.decrypt(ct)
	if err != nil {
		return nil, false, &UndecryptableError{Name: name}
	}
	return plain, true, nil
}

// Delete removes the vault entry named name and reports whether one existed.
func (v *Vault) Delete(name string) (bool, error) {
	if !ValidVaultEntryName(name) {
		return false, ErrBadEntryName
	}

	kRoot, err := v.keystore.openRoot()
	if err != nil {
		return false, err
	}
	defer closeIgnoreErr(kRoot)

	lock, err := v.keystore.lockShared(kRoot)
	if err != nil {
		return false, err
	}
	defer closeIgnoreErr(lock)

	vRoot, err := safefs.OpenRootNoSymlinkAncestors(v.dir)
	if err != nil {
		return false, err
	}
	defer closeIgnoreErr(vRoot)

	if err := vRoot.Remove(name + ageSuffix); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Clear removes every valid vault entry (and any leftover Mixtape atomic temp
// files) from the vault directory, leaving unrelated files untouched. Returns
// the number of vault entries removed.
func (v *Vault) Clear() (int, error) {
	kRoot, err := v.keystore.openRoot()
	if err != nil {
		return 0, err
	}
	defer closeIgnoreErr(kRoot)

	lock, err := v.keystore.lockShared(kRoot)
	if err != nil {
		return 0, err
	}
	defer closeIgnoreErr(lock)

	vRoot, err := safefs.OpenRootNoSymlinkAncestors(v.dir)
	if err != nil {
		return 0, err
	}
	defer closeIgnoreErr(vRoot)

	dirEntries, err := readRootDir(vRoot)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, e := range dirEntries {
		if !e.Type().IsRegular() {
			continue
		}
		fname := e.Name()
		stem, hasSuffix := strings.CutSuffix(fname, ageSuffix)
		isEntry := hasSuffix && ValidVaultEntryName(stem)
		_, isTemp := safefs.IsTempName(fname)
		if !isEntry && !isTemp {
			continue
		}
		if rmErr := vRoot.Remove(fname); rmErr != nil {
			return removed, rmErr
		}
		if isEntry {
			removed++
		}
	}
	return removed, nil
}

// ReencryptAll atomically re-encrypts every regular entry in this Vault to the
// Keystore's current primary identity under an exclusive keystore lock. Returns
// the number of re-encrypted entries.
func (v *Vault) ReencryptAll() (int, error) {
	kRoot, err := v.keystore.openRoot()
	if err != nil {
		return 0, err
	}
	defer closeIgnoreErr(kRoot)

	lock, err := v.keystore.lockExclusive(kRoot)
	if err != nil {
		return 0, err
	}
	defer closeIgnoreErr(lock)

	ids, err := v.keystore.identity(kRoot)
	if err != nil {
		return 0, err
	}
	recipient, err := ids.primaryRecipient()
	if err != nil {
		return 0, err
	}
	return reencryptVaultDir(v.dir, v.readCap(), ids, recipient)
}

func reencryptVaultDir(dir string, readCap int64, decryptSet hubIdentities, recipient age.Recipient) (int, error) {
	vRoot, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer closeIgnoreErr(vRoot)

	entries, err := listVaultEntryNames(vRoot)
	if err != nil {
		return 0, err
	}
	if len(entries) == 0 {
		return 0, nil
	}

	count := 0
	for _, entry := range entries {
		fileName := entry + ageSuffix
		ct, readErr := vRoot.ReadFileCapped(fileName, readCap)
		if readErr != nil {
			if errors.Is(readErr, os.ErrNotExist) {
				continue
			}
			return count, readErr
		}
		plain, decErr := decryptSet.decrypt(ct)
		if decErr != nil {
			return count, &UndecryptableError{Name: entry}
		}
		newCT, encErr := crypto.AgeEncrypt(plain.Bytes(), recipient)
		plain.Zero()
		if encErr != nil {
			return count, encErr
		}
		if writeErr := vRoot.WriteAtomic(fileName, newCT, 0o600); writeErr != nil {
			return count, writeErr
		}
		count++
	}
	return count, nil
}
