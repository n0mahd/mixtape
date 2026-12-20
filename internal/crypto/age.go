package crypto

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode/utf8"

	"filippo.io/age"
)

const (
	// KeystoreBundleMagic is the header line of an encrypted Mixtape keystore backup bundle.
	KeystoreBundleMagic = "mixtape-keystore-bundle 1\n"
	// CookieVaultMagic is the header line of a sealed per-domain cookie vault entry.
	CookieVaultMagic = "mixtape-cookies 1\n"
)

// Age / keystore framing sentinel errors.
var (
	ErrBadAgeIdentity   = errors.New("invalid age identity")
	ErrBadAgeRecipient  = errors.New("invalid age recipient")
	ErrAgeDecryptFailed = errors.New("age decryption failed")
	ErrNotABundle       = errors.New("not a valid Mixtape keystore bundle")
	ErrNotACookieVault  = errors.New("not a valid Mixtape cookie vault entry")
	ErrEmptyPassphrase  = errors.New("passphrase cannot be empty")
)

// GenerateAgePQIdentity generates a new hybrid post-quantum ML-KEM-768 + X25519
// age identity (`AGE-SECRET-KEY-PQ-1...` / `age1pq1...`).
func GenerateAgePQIdentity() (*age.HybridIdentity, error) {
	return age.GenerateHybridIdentity()
}

// ParseAgeIdentityLine parses a single `AGE-SECRET-KEY-PQ-1...` or legacy
// `AGE-SECRET-KEY-1...` identity line.
func ParseAgeIdentityLine(line string) (age.Identity, error) {
	trimmed := strings.TrimSpace(line)
	if pq, err := age.ParseHybridIdentity(trimmed); err == nil {
		return pq, nil
	}
	if legacy, err := age.ParseX25519Identity(trimmed); err == nil {
		return legacy, nil
	}
	return nil, ErrBadAgeIdentity
}

// ParseAgeIdentityFile strictly parses an identity.txt file: blank lines and
// `#` comments are ignored, and every other line must be a valid hybrid PQ or
// legacy X25519 age identity.
func ParseAgeIdentityFile(text []byte) ([]age.Identity, error) {
	if !utf8.Valid(text) {
		return nil, ErrBadAgeIdentity
	}
	var ids []age.Identity
	for line := range strings.SplitSeq(string(text), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		id, err := ParseAgeIdentityLine(trimmed)
		if err != nil {
			return nil, ErrBadAgeIdentity
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, ErrBadAgeIdentity
	}
	return ids, nil
}

// ParseAgeRecipient parses a hybrid post-quantum (`age1pq1...`) or legacy
// classical X25519 (`age1...`) age recipient.
func ParseAgeRecipient(s string) (age.Recipient, error) {
	trimmed := strings.TrimSpace(s)
	if pq, err := age.ParseHybridRecipient(trimmed); err == nil {
		return pq, nil
	}
	//nolint:staticcheck // Legacy X25519 recipients remain accepted alongside hybrid PQ recipients.
	if legacy, err := age.ParseX25519Recipient(trimmed); err == nil {
		return legacy, nil
	}
	return nil, ErrBadAgeRecipient
}

// AgeEncrypt encrypts plaintext to one or more age recipients (PQ, X25519, or scrypt).
func AgeEncrypt(plaintext []byte, recipients ...age.Recipient) ([]byte, error) {
	if len(recipients) == 0 {
		return nil, ErrBadAgeRecipient
	}
	var buf bytes.Buffer
	buf.Grow(len(plaintext) + 2048)
	w, err := age.Encrypt(&buf, recipients...)
	if err != nil {
		return nil, fmt.Errorf("age encrypt init: %w", err)
	}
	if _, err := w.Write(plaintext); err != nil {
		return nil, fmt.Errorf("age encrypt write: %w", errors.Join(err, w.Close()))
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("age encrypt close: %w", err)
	}
	return buf.Bytes(), nil
}

// AgeDecrypt decrypts an age ciphertext using one or more identities and wraps
// the plaintext in SecretBytes.
func AgeDecrypt(ciphertext []byte, identities ...age.Identity) (*SecretBytes, error) {
	if len(identities) == 0 {
		return nil, ErrBadAgeIdentity
	}
	r, err := age.Decrypt(bytes.NewReader(ciphertext), identities...)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAgeDecryptFailed, err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		clear(plain)
		return nil, fmt.Errorf("%w: %w", ErrAgeDecryptFailed, err)
	}
	return AdoptSecretBytes(plain), nil
}

// AgeEncryptPassphrase encrypts plaintext with an age scrypt passphrase recipient.
func AgeEncryptPassphrase(plaintext []byte, passphrase string) ([]byte, error) {
	if passphrase == "" {
		return nil, ErrEmptyPassphrase
	}
	rec, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return nil, fmt.Errorf("scrypt recipient: %w", err)
	}
	return AgeEncrypt(plaintext, rec)
}

// AgeDecryptPassphrase decrypts an age scrypt ciphertext using passphrase.
func AgeDecryptPassphrase(ciphertext []byte, passphrase string) (*SecretBytes, error) {
	if passphrase == "" {
		return nil, ErrEmptyPassphrase
	}
	id, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return nil, fmt.Errorf("scrypt identity: %w", err)
	}
	return AgeDecrypt(ciphertext, id)
}

// BundleEntry is one named secret in a Mixtape keystore backup bundle.
type BundleEntry struct {
	Name  string
	Value *SecretBytes
}

// EncodeKeystoreBundle frames entries into the exact Mixtape backup bundle
// binary format:
//
//	"mixtape-keystore-bundle 1\n" || repeated (u16_be name_len || name || u32_be val_len || val)
func EncodeKeystoreBundle(entries []BundleEntry) (*SecretBytes, error) {
	totalSize := len(KeystoreBundleMagic)
	for _, e := range entries {
		if len(e.Name) > math.MaxUint16 {
			return nil, fmt.Errorf("bundle entry name too long: %d", len(e.Name))
		}
		if e.Value == nil {
			return nil, fmt.Errorf("bundle entry %q has nil value", e.Name)
		}
		if int64(e.Value.Len()) > math.MaxUint32 {
			return nil, fmt.Errorf("bundle entry %q value too long: %d", e.Name, e.Value.Len())
		}
		totalSize += 2 + len(e.Name) + 4 + e.Value.Len()
	}

	out := make([]byte, 0, totalSize)
	out = append(out, KeystoreBundleMagic...)
	var len2 [2]byte
	var len4 [4]byte
	for _, e := range entries {
		nameLen := len(e.Name)
		valBytes := e.Value.Bytes()
		valLen := len(valBytes)
		// Bounds validated above (<= math.MaxUint16 / math.MaxUint32).
		binary.BigEndian.PutUint16(len2[:], uint16(nameLen)) // #nosec G115
		out = append(out, len2[:]...)
		out = append(out, e.Name...)
		binary.BigEndian.PutUint32(len4[:], uint32(valLen)) // #nosec G115
		out = append(out, len4[:]...)
		out = append(out, valBytes...)
	}
	return AdoptSecretBytes(out), nil
}

// DecodeKeystoreBundle decodes a decrypted Mixtape keystore backup bundle into
// its named SecretBytes entries.
func DecodeKeystoreBundle(plain []byte) ([]BundleEntry, error) {
	rest, ok := bytes.CutPrefix(plain, []byte(KeystoreBundleMagic))
	if !ok {
		return nil, ErrNotABundle
	}
	var entries []BundleEntry
	for len(rest) > 0 {
		if len(rest) < 2 {
			zeroBundleEntries(entries)
			return nil, ErrNotABundle
		}
		nameLen := int(binary.BigEndian.Uint16(rest[:2]))
		rest = rest[2:]
		if len(rest) < nameLen {
			zeroBundleEntries(entries)
			return nil, ErrNotABundle
		}
		nameBytes := rest[:nameLen]
		rest = rest[nameLen:]
		if !utf8.Valid(nameBytes) || !validKeystoreKeyName(string(nameBytes)) {
			zeroBundleEntries(entries)
			return nil, ErrNotABundle
		}
		if len(rest) < 4 {
			zeroBundleEntries(entries)
			return nil, ErrNotABundle
		}
		valLen32 := binary.BigEndian.Uint32(rest[:4])
		rest = rest[4:]
		if int64(valLen32) > int64(len(rest)) {
			zeroBundleEntries(entries)
			return nil, ErrNotABundle
		}
		valBytes := rest[:valLen32]
		rest = rest[valLen32:]
		if !utf8.Valid(valBytes) {
			zeroBundleEntries(entries)
			return nil, ErrNotABundle
		}
		entries = append(entries, BundleEntry{
			Name:  string(nameBytes),
			Value: NewSecretBytes(valBytes),
		})
	}
	return entries, nil
}

func zeroBundleEntries(entries []BundleEntry) {
	for i := range entries {
		entries[i].Value.Zero()
	}
}

func validKeystoreKeyName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		isSep := c == '.' || c == '-' || c == '_'
		if i == 0 && !isLower && !isDigit {
			return false
		}
		if !isLower && !isDigit && !isSep {
			return false
		}
	}
	return true
}

// CookieVaultEntry is one cookie stored in a sealed per-domain cookie vault bundle.
type CookieVaultEntry struct {
	Name  string
	Path  string
	Value *SecretBytes
}

// CookieVaultEntryName computes the 32-lowercase-hex vault filename stem for
// domain (the first 16 bytes of SHA-256(domain)).
func CookieVaultEntryName(domain string) string {
	sum := sha256.Sum256([]byte(domain))
	return hex.EncodeToString(sum[:16])
}

// EncodeCookieVault frames a domain's cookies into Mixtape's exact binary
// cookie vault plaintext format:
//
//	"mixtape-cookies 1\n" || u16_be domain_len || domain ||
//	  repeated (u16_be name_len || name || u16_be path_len || path || u32_be val_len || val)
func EncodeCookieVault(domain string, cookies []CookieVaultEntry) (*SecretBytes, error) {
	if len(domain) > math.MaxUint16 {
		return nil, fmt.Errorf("cookie vault domain too long: %d", len(domain))
	}
	totalSize := len(CookieVaultMagic) + 2 + len(domain)
	for _, c := range cookies {
		if len(c.Name) > math.MaxUint16 || len(c.Path) > math.MaxUint16 {
			return nil, errors.New("cookie name or path exceeds u16 length")
		}
		if c.Value == nil {
			return nil, fmt.Errorf("cookie %q has nil value", c.Name)
		}
		if int64(c.Value.Len()) > math.MaxUint32 {
			return nil, fmt.Errorf("cookie %q value exceeds u32 length", c.Name)
		}
		totalSize += 2 + len(c.Name) + 2 + len(c.Path) + 4 + c.Value.Len()
	}

	out := make([]byte, 0, totalSize)
	out = append(out, CookieVaultMagic...)
	var len2 [2]byte
	var len4 [4]byte
	binary.BigEndian.PutUint16(len2[:], uint16(len(domain))) // #nosec G115
	out = append(out, len2[:]...)
	out = append(out, domain...)
	for _, c := range cookies {
		valBytes := c.Value.Bytes()
		binary.BigEndian.PutUint16(len2[:], uint16(len(c.Name))) // #nosec G115
		out = append(out, len2[:]...)
		out = append(out, c.Name...)
		binary.BigEndian.PutUint16(len2[:], uint16(len(c.Path))) // #nosec G115
		out = append(out, len2[:]...)
		out = append(out, c.Path...)
		binary.BigEndian.PutUint32(len4[:], uint32(len(valBytes))) // #nosec G115
		out = append(out, len4[:]...)
		out = append(out, valBytes...)
	}
	return AdoptSecretBytes(out), nil
}

// DecodeCookieVault decodes a decrypted cookie vault plaintext and verifies it
// belongs to domain, wrapping every cookie value in SecretBytes.
func DecodeCookieVault(domain string, plain []byte) ([]CookieVaultEntry, error) {
	rest, ok := bytes.CutPrefix(plain, []byte(CookieVaultMagic))
	if !ok {
		return nil, ErrNotACookieVault
	}
	domainBytes, rest, ok := takeLen16(rest)
	if !ok || !bytes.Equal(domainBytes, []byte(domain)) {
		return nil, ErrNotACookieVault
	}
	var out []CookieVaultEntry
	for len(rest) > 0 {
		var nameBytes, pathBytes []byte
		nameBytes, rest, ok = takeLen16(rest)
		if !ok || !utf8.Valid(nameBytes) {
			zeroCookieEntries(out)
			return nil, ErrNotACookieVault
		}
		pathBytes, rest, ok = takeLen16(rest)
		if !ok || !utf8.Valid(pathBytes) {
			zeroCookieEntries(out)
			return nil, ErrNotACookieVault
		}
		if len(rest) < 4 {
			zeroCookieEntries(out)
			return nil, ErrNotACookieVault
		}
		valLen32 := binary.BigEndian.Uint32(rest[:4])
		rest = rest[4:]
		if int64(valLen32) > int64(len(rest)) {
			zeroCookieEntries(out)
			return nil, ErrNotACookieVault
		}
		valBytes := rest[:valLen32]
		rest = rest[valLen32:]
		if !utf8.Valid(valBytes) {
			zeroCookieEntries(out)
			return nil, ErrNotACookieVault
		}
		out = append(out, CookieVaultEntry{
			Name:  string(nameBytes),
			Path:  string(pathBytes),
			Value: NewSecretBytes(valBytes),
		})
	}
	return out, nil
}

func takeLen16(buf []byte) (head, tail []byte, ok bool) {
	if len(buf) < 2 {
		return nil, nil, false
	}
	n := int(binary.BigEndian.Uint16(buf[:2]))
	buf = buf[2:]
	if len(buf) < n {
		return nil, nil, false
	}
	return buf[:n], buf[n:], true
}

func zeroCookieEntries(entries []CookieVaultEntry) {
	for i := range entries {
		entries[i].Value.Zero()
	}
}
