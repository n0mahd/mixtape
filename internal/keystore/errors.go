//go:build unix

package keystore

import (
	"errors"
	"fmt"

	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// MaxValue is the maximum length of a keystore secret value in bytes.
	MaxValue = 16 * 1024
	// MaxName is the maximum length of a keystore key name in bytes.
	MaxName = 64
)

// Sentinel errors returned by Keystore and Vault operations. No error ever
// carries a secret value.
var (
	// ErrBadName reports a key name that violates Mixtape's naming rules.
	ErrBadName = fmt.Errorf("key names are 1 to %d lowercase letters, digits, dots, hyphens or underscores, starting with a letter or digit", MaxName)
	// ErrNameLooksLikeKey reports a key name that itself looks like a secret token.
	ErrNameLooksLikeKey = errors.New("a key's name can't look like a key itself; name it after what it is for")
	// ErrBadValue reports a secret value that is empty, too long, invalid UTF-8, or multi-line.
	ErrBadValue = fmt.Errorf("a key must be 1 to %d bytes of text on one line", MaxValue)
	// ErrBadIdentity reports a corrupt or invalid identity.txt file.
	ErrBadIdentity = errors.New("the hub's keystore identity isn't valid")
	// ErrBadRecipient reports an invalid age recipient string.
	ErrBadRecipient = errors.New("that isn't a valid age recipient (age1… or age1pq1…)")
	// ErrWrongBackupKey reports that the supplied passphrase or identity could not decrypt a backup.
	ErrWrongBackupKey = errors.New("that backup couldn't be decrypted with what was given")
	// ErrUndecryptable reports that a stored key or vault entry could not be decrypted by this hub's identity.
	ErrUndecryptable = errors.New("couldn't be decrypted with this hub's identity")
	// ErrNotABundle reports that decrypted backup bytes are not a valid Mixtape keystore bundle.
	ErrNotABundle = errors.New("that file isn't a Mixtape keystore backup")
	// ErrEmptyPassphrase reports an empty backup passphrase.
	ErrEmptyPassphrase = errors.New("a passphrase can't be empty")
	// ErrBadEntryName reports a vault entry name that is not 32 lowercase hexadecimal characters.
	ErrBadEntryName = errors.New("a vault entry's name is 32 lowercase hexadecimal characters")
	// ErrTooLarge reports a vault entry exceeding the vault's configured plaintext limit.
	ErrTooLarge = errors.New("a vault entry exceeds the maximum size")
)

// UndecryptableError reports which key or vault entry failed to decrypt without
// ever exposing secret material.
type UndecryptableError struct {
	Name string
}

func (e *UndecryptableError) Error() string {
	return fmt.Sprintf("key %s %s", e.Name, ErrUndecryptable.Error())
}

// Unwrap returns ErrUndecryptable for errors.Is matching.
func (e *UndecryptableError) Unwrap() error {
	return ErrUndecryptable
}

// TooLargeError reports the maximum allowed vault entry size in bytes.
type TooLargeError struct {
	Max int
}

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("a vault entry is at most %d bytes", e.Max)
}

// Unwrap returns ErrTooLarge for errors.Is matching.
func (e *TooLargeError) Unwrap() error {
	return ErrTooLarge
}

// BackupTo specifies the encryption target for Keystore.Export.
//
//sumtype:decl
type BackupTo interface {
	isBackupTo()
}

// BackupToPassphrase encrypts a keystore backup using age's scrypt passphrase
// recipient.
type BackupToPassphrase struct {
	Passphrase *crypto.SecretBytes
}

func (BackupToPassphrase) isBackupTo() {}

// String redacts the backup passphrase.
func (BackupToPassphrase) String() string { return "BackupToPassphrase(<redacted>)" }

// GoString redacts the backup passphrase.
func (BackupToPassphrase) GoString() string { return "keystore.BackupToPassphrase(<redacted>)" }

// BackupToRecipient encrypts a keystore backup to an age1pq1… or age1…
// recipient string.
type BackupToRecipient struct {
	Recipient string
}

func (BackupToRecipient) isBackupTo() {}

// RestoreWith specifies the decryption credential for Keystore.Restore.
//
//sumtype:decl
type RestoreWith interface {
	isRestoreWith()
}

// RestoreWithPassphrase decrypts an scrypt passphrase backup.
type RestoreWithPassphrase struct {
	Passphrase *crypto.SecretBytes
}

func (RestoreWithPassphrase) isRestoreWith() {}

// String redacts the restore passphrase.
func (RestoreWithPassphrase) String() string { return "RestoreWithPassphrase(<redacted>)" }

// GoString redacts the restore passphrase.
func (RestoreWithPassphrase) GoString() string { return "keystore.RestoreWithPassphrase(<redacted>)" }

// RestoreWithIdentity decrypts a recipient backup using the text of an age
// identity file (AGE-SECRET-KEY-PQ-1… and/or AGE-SECRET-KEY-1… lines).
type RestoreWithIdentity struct {
	Identity *crypto.SecretBytes
}

func (RestoreWithIdentity) isRestoreWith() {}

// String redacts the restore identity.
func (RestoreWithIdentity) String() string { return "RestoreWithIdentity(<redacted>)" }

// GoString redacts the restore identity.
func (RestoreWithIdentity) GoString() string { return "keystore.RestoreWithIdentity(<redacted>)" }
