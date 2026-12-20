//go:build unix

package signer

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// SetupLinksFile stores SHA-256 hashes of active one-time setup links (mode 0600).
	SetupLinksFile = "setup-links.json"
	// PairingCodesFile stores SHA-256 hashes of active machine pairing codes (mode 0600).
	PairingCodesFile = "pairing-codes.json"

	// PairingFailuresPerMinute is the rolling-minute limit of wrong pairing codes.
	PairingFailuresPerMinute = 5
	// PairingVoidAfter is the number of wrong pairing codes since the last issue
	// after which every outstanding pairing code is voided.
	PairingVoidAfter uint32 = 20

	crockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	pairingChars      = 10
	setupTokenHexLen  = 64
)

// PairingOutcome reports the result of redeeming a pairing code.
type PairingOutcome int

const (
	// PairingPaired means the code matched a live entry and has been consumed.
	PairingPaired PairingOutcome = iota
	// PairingWrong means the code did not match a live entry (counted toward rate limit).
	PairingWrong
	// PairingTooMany means the rolling-minute failure limit was reached.
	PairingTooMany
)

type codeFile struct {
	Links            []storedLink `json:"links"`
	Failures         []uint64     `json:"failures,omitempty"`
	FailedSinceIssue uint32       `json:"failed_since_issue,omitempty"`
}

type storedLink struct {
	Hash    string `json:"hash"`
	Expires uint64 `json:"expires"`
}

var setupInProcessMu sync.Mutex

type lockedState struct {
	root *safefs.Root
	lock *safefs.FileLock
}

func (l *lockedState) close() {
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
	setupInProcessMu.Unlock()
}

func lockCodeFile(stateDir, file string) (*lockedState, error) {
	setupInProcessMu.Lock()
	root, err := ensurePrivateDir(stateDir)
	if err != nil {
		setupInProcessMu.Unlock()
		return nil, err
	}
	fl, err := safefs.OpenFileLockInRoot(root.Raw(), file+".lock")
	if err != nil {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
		setupInProcessMu.Unlock()
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	}
	if lockErr := fl.LockExclusive(); lockErr != nil {
		if closeErr := fl.Close(); closeErr != nil {
			_ = closeErr
		}
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
		setupInProcessMu.Unlock()
		return nil, fmt.Errorf("%w: %w", ErrStore, lockErr)
	}
	return &lockedState{root: root, lock: fl}, nil
}

func loadCodeFile(root *safefs.Root, file string) (codeFile, error) {
	raw, err := readPrivateFile(root, file, maxStateFileLen)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return codeFile{Links: []storedLink{}}, nil
		}
		return codeFile{}, fmt.Errorf("%w: %w", ErrStore, err)
	}
	return parseCodeFileBestEffort(raw), nil
}

func parseCodeFileBestEffort(raw []byte) codeFile {
	var cf codeFile
	if err := json.Unmarshal(raw, &cf); err != nil {
		return codeFile{Links: []storedLink{}}
	}
	if cf.Links == nil {
		cf.Links = []storedLink{}
	}
	return cf
}

func saveCodeFile(root *safefs.Root, file string, cf *codeFile) error {
	if cf.Links == nil {
		cf.Links = []storedLink{}
	}
	data, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrStore, err)
	}
	if writeErr := root.WriteAtomic(file, data, privateFileMode); writeErr != nil {
		return fmt.Errorf("%w: %w", ErrStore, writeErr)
	}
	return nil
}

func isPlausibleSetupToken(token string) bool {
	return kernel.IsASCIIHex(token, setupTokenHexLen)
}

func ttlSeconds(ttl time.Duration) uint64 {
	if ttl <= 0 {
		return 0
	}
	return uint64(ttl / time.Second)
}

// IssueSetupLink issues a one-time setup link token valid for ttl and stores
// only its SHA-256 hash and expiry in `<stateDir>/setup-links.json` (mode 0600).
func IssueSetupLink(stateDir string, ttl time.Duration) (SecretToken, error) {
	return issueSetupLinkAt(stateDir, ttl, unixNow())
}

func issueSetupLinkAt(stateDir string, ttl time.Duration, now uint64) (SecretToken, error) {
	ls, err := lockCodeFile(stateDir, SetupLinksFile)
	if err != nil {
		return SecretToken{}, err
	}
	defer ls.close()

	raw, err := randomBytes(32)
	if err != nil {
		return SecretToken{}, fmt.Errorf("%w: %w", ErrStore, err)
	}
	defer clear(raw)

	tokenStr := kernel.HexEncode(raw)
	tok := NewSecretToken(tokenStr)

	cf, err := loadCodeFile(ls.root, SetupLinksFile)
	if err != nil {
		tok.Zero()
		return SecretToken{}, err
	}

	kept := cf.Links[:0]
	for _, l := range cf.Links {
		if l.Expires > now {
			kept = append(kept, l)
		}
	}
	cf.Links = append(kept, storedLink{
		Hash:    sha256Hex([]byte(tokenStr)),
		Expires: now + ttlSeconds(ttl),
	})
	if saveErr := saveCodeFile(ls.root, SetupLinksFile, &cf); saveErr != nil {
		tok.Zero()
		return SecretToken{}, saveErr
	}
	return tok, nil
}

// IsSetupLinkValid reports whether token matches a live setup link in stateDir
// without consuming it.
func IsSetupLinkValid(stateDir, token string) bool {
	return isSetupLinkValidAt(stateDir, token, unixNow())
}

func isSetupLinkValidAt(stateDir, token string, now uint64) bool {
	if !isPlausibleSetupToken(token) {
		return false
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(stateDir)
	if err != nil {
		return false
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	cf, err := loadCodeFile(root, SetupLinksFile)
	if err != nil {
		return false
	}
	h := sha256Hex([]byte(token))
	live := false
	for _, l := range cf.Links {
		if constantTimeEqualString(l.Hash, h) && l.Expires > now {
			live = true
		}
	}
	return live
}

// RedeemSetupLink consumes a setup link token. Returns true only on the first
// redemption before expiry.
func RedeemSetupLink(stateDir, token string) (bool, error) {
	return redeemSetupLinkAt(stateDir, token, unixNow())
}

func redeemSetupLinkAt(stateDir, token string, now uint64) (bool, error) {
	if !isPlausibleSetupToken(token) {
		return false, nil
	}
	h := sha256Hex([]byte(token))

	ls, err := lockCodeFile(stateDir, SetupLinksFile)
	if err != nil {
		return false, err
	}
	defer ls.close()

	cf, err := loadCodeFile(ls.root, SetupLinksFile)
	if err != nil {
		return false, err
	}

	before := len(cf.Links)
	live := false
	kept := make([]storedLink, 0, len(cf.Links))
	for _, l := range cf.Links {
		matched := constantTimeEqualString(l.Hash, h)
		if matched && l.Expires > now {
			live = true
		}
		if !matched && l.Expires > now {
			kept = append(kept, l)
		}
	}
	cf.Links = kept
	if len(cf.Links) != before {
		if saveErr := saveCodeFile(ls.root, SetupLinksFile, &cf); saveErr != nil {
			return false, saveErr
		}
	}
	return live, nil
}

// NormalizePairingCode converts a user-typed pairing code into its canonical
// 10-character uppercase Crockford base32 form (stripping whitespace and
// hyphens, mapping O->0 and I/L->1). Returns ("", false) if invalid.
func NormalizePairingCode(code string) (string, bool) {
	var b strings.Builder
	b.Grow(pairingChars)
	for _, r := range code {
		if unicode.IsSpace(r) || r == '-' {
			continue
		}
		if r < 0 || r > 0x7f {
			return "", false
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
			return "", false
		}
		b.WriteByte(c)
	}
	out := b.String()
	if len(out) != pairingChars {
		return "", false
	}
	return out, true
}

// IssuePairingCode issues a 10-character Crockford base32 pairing code
// (50 random bits, formatted as `XXXX-XXXXXX`) valid for ttl, storing only its
// SHA-256 hash in `<stateDir>/pairing-codes.json` (mode 0600).
func IssuePairingCode(stateDir string, ttl time.Duration) (SecretToken, error) {
	return issuePairingCodeAt(stateDir, ttl, unixNow())
}

func issuePairingCodeAt(stateDir string, ttl time.Duration, now uint64) (SecretToken, error) {
	ls, err := lockCodeFile(stateDir, PairingCodesFile)
	if err != nil {
		return SecretToken{}, err
	}
	defer ls.close()

	raw, err := randomBytes(8)
	if err != nil {
		return SecretToken{}, fmt.Errorf("%w: %w", ErrStore, err)
	}
	defer clear(raw)

	bits := binary.BigEndian.Uint64(raw)
	var codeBuf [pairingChars]byte
	for i := range pairingChars {
		codeBuf[i] = crockfordAlphabet[(bits>>(5*i))&31]
	}
	canonical := string(codeBuf[:])
	formatted := canonical[:4] + "-" + canonical[4:]
	clear(codeBuf[:])
	tok := NewSecretToken(formatted)

	cf, err := loadCodeFile(ls.root, PairingCodesFile)
	if err != nil {
		tok.Zero()
		return SecretToken{}, err
	}

	kept := cf.Links[:0]
	for _, l := range cf.Links {
		if l.Expires > now {
			kept = append(kept, l)
		}
	}
	cf.FailedSinceIssue = 0
	cf.Links = append(kept, storedLink{
		Hash:    sha256Hex([]byte(canonical)),
		Expires: now + ttlSeconds(ttl),
	})
	if saveErr := saveCodeFile(ls.root, PairingCodesFile, &cf); saveErr != nil {
		tok.Zero()
		return SecretToken{}, saveErr
	}
	return tok, nil
}

// RedeemPairingCode consumes a pairing code under hub-wide rolling-minute and
// total-failure limits (5 wrong codes/minute -> PairingTooMany; 20 wrong codes
// since last issue voids all outstanding codes).
func RedeemPairingCode(stateDir, code string) (PairingOutcome, error) {
	return redeemPairingCodeAt(stateDir, code, unixNow())
}

func redeemPairingCodeAt(stateDir, code string, now uint64) (PairingOutcome, error) {
	ls, err := lockCodeFile(stateDir, PairingCodesFile)
	if err != nil {
		return PairingWrong, err
	}
	defer ls.close()

	cf, err := loadCodeFile(ls.root, PairingCodesFile)
	if err != nil {
		return PairingWrong, err
	}

	recentFailures := cf.Failures[:0]
	for _, ts := range cf.Failures {
		if ts+60 > now {
			recentFailures = append(recentFailures, ts)
		}
	}
	cf.Failures = recentFailures

	activeLinks := cf.Links[:0]
	for _, l := range cf.Links {
		if l.Expires > now {
			activeLinks = append(activeLinks, l)
		}
	}
	cf.Links = activeLinks

	canonical, validShape := NormalizePairingCode(code)
	var h string
	live := false
	if validShape {
		h = sha256Hex([]byte(canonical))
		for _, l := range cf.Links {
			if constantTimeEqualString(l.Hash, h) {
				live = true
			}
		}
	}

	limited := len(cf.Failures) >= PairingFailuresPerMinute
	var outcome PairingOutcome
	if live && !limited {
		kept := make([]storedLink, 0, len(cf.Links))
		for _, l := range cf.Links {
			if !constantTimeEqualString(l.Hash, h) {
				kept = append(kept, l)
			}
		}
		cf.Links = kept
		outcome = PairingPaired
	} else {
		if !live {
			cf.Failures = append(cf.Failures, now)
			if cf.FailedSinceIssue < ^uint32(0) {
				cf.FailedSinceIssue++
			}
			if cf.FailedSinceIssue >= PairingVoidAfter {
				cf.Links = []storedLink{}
			}
		}
		if limited {
			outcome = PairingTooMany
		} else {
			outcome = PairingWrong
		}
	}

	if saveErr := saveCodeFile(ls.root, PairingCodesFile, &cf); saveErr != nil {
		return PairingWrong, saveErr
	}
	return outcome, nil
}
