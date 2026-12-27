//go:build unix

package signer

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// RecoveryCodesFile stores salted SHA-256 hashes of one-time passkey recovery codes (mode 0600).
	RecoveryCodesFile = "recovery-codes.json"

	// RecoveryCodeCount is the number of one-time recovery codes issued per set.
	RecoveryCodeCount = 6

	// RecoveryCodeEntropyBytes is the CSPRNG entropy per recovery code (16 bytes = 128 bits).
	RecoveryCodeEntropyBytes = 16

	recoveryCodeChars        = 26 // ceil(128 / 5) Crockford Base32 characters
	recoveryCodeFormattedLen = 30 // XXXXX-XXXXX-XXXXX-XXXXX-XXXXXX
	recoverySaltBytes        = 16
	recoveryIDBytes          = 8
	recoveryHashDomain       = "mixtape-recovery-v1\x00"
	maxRecoveryInputBytes    = 256
)

// RecoveryStatus summarizes the configured passkey recovery codes without
// exposing any plaintext codes, salts, or hashes.
type RecoveryStatus struct {
	Configured bool   `json:"configured"`
	Remaining  int    `json:"remaining"`
	Total      int    `json:"total"`
	CreatedAt  uint64 `json:"created_at,omitempty"`
}

type recoveryFile struct {
	CreatedAt uint64               `json:"created_at"`
	Codes     []storedRecoveryCode `json:"codes"`
}

type storedRecoveryCode struct {
	ID     string  `json:"id"`
	Salt   string  `json:"salt"`
	Hash   string  `json:"hash"`
	UsedAt *uint64 `json:"used_at"`
}

var recoveryInProcessMu sync.Mutex

type lockedRecoveryState struct {
	root *safefs.Root
	lock *safefs.FileLock
}

func (l *lockedRecoveryState) close() {
	if l.lock != nil {
		if err := l.lock.Close(); err != nil {
			_ = err
		}
	}
	if l.root != nil {
		if err := l.root.Close(); err != nil {
			_ = err
		}
	}
	recoveryInProcessMu.Unlock()
}

func lockRecoveryFile(stateDir string) (*lockedRecoveryState, error) {
	recoveryInProcessMu.Lock()
	root, err := ensurePrivateDir(stateDir)
	if err != nil {
		recoveryInProcessMu.Unlock()
		return nil, err
	}
	fl, err := safefs.OpenFileLockInRoot(root.Raw(), RecoveryCodesFile+".lock")
	if err != nil {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
		recoveryInProcessMu.Unlock()
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	}
	if lockErr := fl.LockExclusive(); lockErr != nil {
		if closeErr := fl.Close(); closeErr != nil {
			_ = closeErr
		}
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
		recoveryInProcessMu.Unlock()
		return nil, fmt.Errorf("%w: %w", ErrStore, lockErr)
	}
	return &lockedRecoveryState{root: root, lock: fl}, nil
}

func checkRecoveryFileSafeForWrite(root *safefs.Root) error {
	info, err := root.Lstat(RecoveryCodesFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%w: %w", ErrStore, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %w: %s", ErrStore, safefs.ErrSymlink, RecoveryCodesFile)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %w: %s", ErrStore, safefs.ErrNotRegular, RecoveryCodesFile)
	}
	return nil
}

func saveRecoveryFile(root *safefs.Root, rf *recoveryFile) error {
	if err := checkRecoveryFileSafeForWrite(root); err != nil {
		return err
	}
	if rf.Codes == nil {
		rf.Codes = []storedRecoveryCode{}
	}
	data, err := json.MarshalIndent(rf, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrStore, err)
	}
	defer clear(data)
	if writeErr := root.WriteAtomic(RecoveryCodesFile, data, privateFileMode); writeErr != nil {
		return fmt.Errorf("%w: %w", ErrStore, writeErr)
	}
	return nil
}

// encodeRecoveryCode128 encodes 16 random bytes (128 bits) MSB-first into a
// 26-byte canonical uppercase Crockford Base32 slice.
func encodeRecoveryCode128(raw []byte) []byte {
	dst := make([]byte, recoveryCodeChars)
	var acc uint32
	var bits uint
	idx := 0
	for _, b := range raw {
		acc = (acc << 8) | uint32(b)
		bits += 8
		for bits >= 5 {
			bits -= 5
			dst[idx] = crockfordAlphabet[(acc>>bits)&0x1f]
			idx++
		}
	}
	if bits > 0 {
		dst[idx] = crockfordAlphabet[(acc<<(5-bits))&0x1f]
	}
	return dst
}

// formatRecoveryCode formats a 26-byte canonical Crockford Base32 recovery code
// into 5 hyphen-separated groups: XXXXX-XXXXX-XXXXX-XXXXX-XXXXXX.
func formatRecoveryCode(canonical []byte) []byte {
	out := make([]byte, recoveryCodeFormattedLen)
	copy(out[0:5], canonical[0:5])
	out[5] = '-'
	copy(out[6:11], canonical[5:10])
	out[11] = '-'
	copy(out[12:17], canonical[10:15])
	out[17] = '-'
	copy(out[18:23], canonical[15:20])
	out[23] = '-'
	copy(out[24:30], canonical[20:26])
	return out
}

// NormalizeRecoveryCode converts a user-typed recovery code into its canonical
// 26-byte uppercase Crockford Base32 form (stripping whitespace and hyphens,
// case-insensitive, mapping O->0 and I/L->1). Callers should wipe the returned
// slice with clear(...) when finished. Returns (nil, false) on invalid input.
func NormalizeRecoveryCode(input []byte) ([]byte, bool) {
	if len(input) == 0 || len(input) > maxRecoveryInputBytes {
		return nil, false
	}
	out := make([]byte, 0, recoveryCodeChars)
	for i := 0; i < len(input); {
		r, size := utf8.DecodeRune(input[i:])
		if r == utf8.RuneError && size == 1 {
			clear(out)
			return nil, false
		}
		i += size
		if unicode.IsSpace(r) || r == '-' {
			continue
		}
		if r < 0 || r > 0x7f {
			clear(out)
			return nil, false
		}
		c := byte(r) // #nosec G115 -- bounded 0..0x7f above
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		switch c {
		case 'O':
			c = '0'
		case 'I', 'L':
			c = '1'
		}
		if strings.IndexByte(crockfordAlphabet, c) < 0 {
			clear(out)
			return nil, false
		}
		if len(out) >= recoveryCodeChars {
			clear(out)
			return nil, false
		}
		out = append(out, c)
	}
	if len(out) != recoveryCodeChars {
		clear(out)
		return nil, false
	}
	return out, true
}

func hashRecoveryCode(salt, canonical []byte) [sha256.Size]byte {
	h := sha256.New()
	_, _ = h.Write([]byte(recoveryHashDomain))
	_, _ = h.Write(salt)
	_, _ = h.Write(canonical)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// WipeRecoveryCodes zeroes every plaintext recovery code buffer in codes.
func WipeRecoveryCodes(codes [][]byte) {
	for i := range codes {
		clear(codes[i])
		codes[i] = nil
	}
}

// GenerateRecoveryCodes generates 6 fresh one-time recovery codes (128 bits of
// CSPRNG entropy each, formatted as XXXXX-XXXXX-XXXXX-XXXXX-XXXXXX), atomically
// replaces any existing set in `<stateDir>/recovery-codes.json` (mode 0600,
// symlink-refused) with per-code salted SHA-256 hashes, and returns the 6
// plaintext buffers once. Callers MUST wipe the returned slices after rendering
// (e.g. `defer signer.WipeRecoveryCodes(codes)`).
func GenerateRecoveryCodes(stateDir string) ([][]byte, error) {
	return generateRecoveryCodesAt(stateDir, unixNow())
}

func generateRecoveryCodesAt(stateDir string, now uint64) ([][]byte, error) {
	ls, err := lockRecoveryFile(stateDir)
	if err != nil {
		return nil, err
	}
	defer ls.close()

	if err := checkRecoveryFileSafeForWrite(ls.root); err != nil {
		return nil, err
	}

	plains := make([][]byte, 0, RecoveryCodeCount)
	entries := make([]storedRecoveryCode, 0, RecoveryCodeCount)
	ok := false
	defer func() {
		if !ok {
			WipeRecoveryCodes(plains)
		}
	}()

	for range RecoveryCodeCount {
		entropy, rErr := randomBytes(RecoveryCodeEntropyBytes)
		if rErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrStore, rErr)
		}
		canonical := encodeRecoveryCode128(entropy)
		clear(entropy)

		salt, sErr := randomBytes(recoverySaltBytes)
		if sErr != nil {
			clear(canonical)
			return nil, fmt.Errorf("%w: %w", ErrStore, sErr)
		}
		idBytes, idErr := randomBytes(recoveryIDBytes)
		if idErr != nil {
			clear(canonical)
			clear(salt)
			return nil, fmt.Errorf("%w: %w", ErrStore, idErr)
		}

		sum := hashRecoveryCode(salt, canonical)
		formatted := formatRecoveryCode(canonical)
		clear(canonical)

		entries = append(entries, storedRecoveryCode{
			ID:     hex.EncodeToString(idBytes),
			Salt:   hex.EncodeToString(salt),
			Hash:   hex.EncodeToString(sum[:]),
			UsedAt: nil,
		})
		clear(salt)
		clear(idBytes)
		clear(sum[:])

		plains = append(plains, formatted)
	}

	rf := recoveryFile{
		CreatedAt: now,
		Codes:     entries,
	}
	if err := saveRecoveryFile(ls.root, &rf); err != nil {
		return nil, err
	}
	ok = true
	return plains, nil
}

// RecoveryCodeStatus returns non-secret summary counts for `<stateDir>/recovery-codes.json`.
// Never exposes hashes, salts, or plaintext codes, and never creates stateDir.
func RecoveryCodeStatus(stateDir string) (RecoveryStatus, error) {
	root, err := safefs.OpenRootNoSymlinkAncestors(stateDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RecoveryStatus{}, nil
		}
		return RecoveryStatus{}, fmt.Errorf("%w: %w", ErrStore, err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	raw, err := readPrivateFile(root, RecoveryCodesFile, maxStateFileLen)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RecoveryStatus{}, nil
		}
		return RecoveryStatus{}, fmt.Errorf("%w: %w", ErrStore, err)
	}
	defer clear(raw)
	var rf recoveryFile
	if err := json.Unmarshal(raw, &rf); err != nil {
		return RecoveryStatus{}, nil
	}
	remaining := 0
	for _, c := range rf.Codes {
		if c.UsedAt == nil {
			remaining++
		}
	}
	return RecoveryStatus{
		Configured: len(rf.Codes) > 0,
		Remaining:  remaining,
		Total:      len(rf.Codes),
		CreatedAt:  rf.CreatedAt,
	}, nil
}

// RedeemRecoveryCode atomically verifies candidate against all stored recovery
// codes in constant time under an exclusive file + process lock, marks the
// matched unused code as used and persists to disk BEFORE returning true, and
// ALWAYS wipes candidate.
//
// Returns (false, nil) identically when no codes are configured, the candidate
// is malformed or wrong, or the code was already used (preventing enumeration).
// Filesystem integrity errors (such as symlink tampering or loose permissions)
// return (false, err).
func RedeemRecoveryCode(stateDir string, candidate []byte) (bool, error) {
	defer clear(candidate)
	return redeemRecoveryCodeAt(stateDir, candidate, unixNow())
}

func redeemRecoveryCodeAt(stateDir string, candidate []byte, now uint64) (bool, error) {
	defer clear(candidate)

	canonical, validShape := NormalizeRecoveryCode(candidate)
	defer clear(canonical)

	// Avoid creating stateDir on an unconfigured hub while still letting
	// symlinked stateDir fall through to lockRecoveryFile's refusal check.
	if _, statErr := os.Lstat(stateDir); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("%w: %w", ErrStore, statErr)
	}

	ls, err := lockRecoveryFile(stateDir)
	if err != nil {
		return false, err
	}
	defer ls.close()

	raw, err := readPrivateFile(ls.root, RecoveryCodesFile, maxStateFileLen)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("%w: %w", ErrStore, err)
	}
	defer clear(raw)

	if !validShape {
		return false, nil
	}

	var rf recoveryFile
	if err := json.Unmarshal(raw, &rf); err != nil {
		return false, nil
	}

	matchIdx := -1
	for i := range rf.Codes {
		saltBytes, sErr := hex.DecodeString(rf.Codes[i].Salt)
		storedHash, hErr := hex.DecodeString(rf.Codes[i].Hash)
		if sErr != nil || hErr != nil || len(saltBytes) != recoverySaltBytes || len(storedHash) != sha256.Size {
			clear(saltBytes)
			clear(storedHash)
			continue
		}
		computed := hashRecoveryCode(saltBytes, canonical)
		eq := subtle.ConstantTimeCompare(computed[:], storedHash)
		clear(computed[:])
		clear(saltBytes)
		clear(storedHash)
		if eq == 1 && rf.Codes[i].UsedAt == nil {
			matchIdx = i
		}
	}

	if matchIdx < 0 {
		return false, nil
	}

	usedAt := now
	rf.Codes[matchIdx].UsedAt = &usedAt
	if err := saveRecoveryFile(ls.root, &rf); err != nil {
		return false, err
	}
	return true, nil
}

// RevokeAllRecoveryCodes safely removes `<stateDir>/recovery-codes.json` via
// safefs under lock, refusing symlinked directories or files.
func RevokeAllRecoveryCodes(stateDir string) error {
	if _, statErr := os.Lstat(stateDir); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%w: %w", ErrStore, statErr)
	}

	ls, err := lockRecoveryFile(stateDir)
	if err != nil {
		return err
	}
	defer ls.close()

	info, err := ls.root.Lstat(RecoveryCodesFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%w: %w", ErrStore, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %w: %s", ErrStore, safefs.ErrSymlink, RecoveryCodesFile)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %w: %s", ErrStore, safefs.ErrNotRegular, RecoveryCodesFile)
	}
	if rmErr := ls.root.Remove(RecoveryCodesFile); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return fmt.Errorf("%w: %w", ErrStore, rmErr)
	}
	return nil
}
