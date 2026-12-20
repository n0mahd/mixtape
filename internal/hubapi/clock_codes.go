package hubapi

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	clockCrockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	clockPairingChars      = 10
	clockSetupTokenHexLen  = 64
	clockMaxCodeFileBytes  = 4 * 1024 * 1024
)

type clockCodeFile struct {
	Links            []clockStoredLink `json:"links"`
	Failures         []uint64          `json:"failures,omitempty"`
	FailedSinceIssue uint32            `json:"failed_since_issue,omitempty"`
}

type clockStoredLink struct {
	Hash    string `json:"hash"`
	Expires uint64 `json:"expires"`
}

var clockCodeMu sync.Mutex

func clockSHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func clockTTLSecs(ttl time.Duration) uint64 {
	if ttl <= 0 {
		return 0
	}
	return uint64(ttl / time.Second)
}

func openClockCodeRoot(stateDir string) (*safefs.Root, error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	return safefs.OpenRootNoSymlinkAncestors(stateDir)
}

func loadClockCodeFile(root *safefs.Root, file string) (clockCodeFile, error) {
	raw, err := root.ReadFileCapped(file, clockMaxCodeFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return clockCodeFile{Links: []clockStoredLink{}}, nil
		}
		return clockCodeFile{}, err
	}
	var cf clockCodeFile
	if json.Unmarshal(raw, &cf) != nil {
		cf = clockCodeFile{Links: []clockStoredLink{}}
	}
	if cf.Links == nil {
		cf.Links = []clockStoredLink{}
	}
	return cf, nil
}

func saveClockCodeFile(root *safefs.Root, file string, cf *clockCodeFile) error {
	if cf.Links == nil {
		cf.Links = []clockStoredLink{}
	}
	data, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return err
	}
	return root.WriteAtomic(file, data, 0o600)
}

func withClockCodeLock(stateDir, file string, fn func(root *safefs.Root) error) error {
	clockCodeMu.Lock()
	defer clockCodeMu.Unlock()
	root, err := openClockCodeRoot(stateDir)
	if err != nil {
		return err
	}
	defer func() { ignoreErr(root.Close()) }()
	fl, err := safefs.OpenFileLockInRoot(root.Raw(), file+".lock")
	if err != nil {
		return err
	}
	defer func() { ignoreErr(fl.Close()) }()
	if err := fl.LockExclusive(); err != nil {
		return err
	}
	return fn(root)
}

// IssueSetupLink issues a one-time setup link token. Delegates to signer unless
// the local loopback E2E test clock (`MIXTAPE_CLOCK_FILE`) is active.
func IssueSetupLink(stateDir string, ttl time.Duration) (signer.SecretToken, error) {
	if !webauth.TestClockActive() {
		return signer.IssueSetupLink(stateDir, ttl)
	}
	now := webauth.NowUnix()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return signer.SecretToken{}, err
	}
	defer clear(raw)
	tokenStr := kernel.HexEncode(raw)
	tok := signer.NewSecretToken(tokenStr)
	err := withClockCodeLock(stateDir, signer.SetupLinksFile, func(root *safefs.Root) error {
		cf, err := loadClockCodeFile(root, signer.SetupLinksFile)
		if err != nil {
			return err
		}
		kept := cf.Links[:0]
		for _, l := range cf.Links {
			if l.Expires > now {
				kept = append(kept, l)
			}
		}
		cf.Links = append(kept, clockStoredLink{
			Hash:    clockSHA256Hex([]byte(tokenStr)),
			Expires: now + clockTTLSecs(ttl),
		})
		return saveClockCodeFile(root, signer.SetupLinksFile, &cf)
	})
	if err != nil {
		tok.Zero()
		return signer.SecretToken{}, err
	}
	return tok, nil
}

// IsSetupLinkValid reports whether token is a live setup link in stateDir.
func IsSetupLinkValid(stateDir, token string) bool {
	if !webauth.TestClockActive() {
		return signer.IsSetupLinkValid(stateDir, token)
	}
	if !kernel.IsASCIIHex(token, clockSetupTokenHexLen) {
		return false
	}
	now := webauth.NowUnix()
	root, err := safefs.OpenRootNoSymlinkAncestors(stateDir)
	if err != nil {
		return false
	}
	defer func() { ignoreErr(root.Close()) }()
	cf, err := loadClockCodeFile(root, signer.SetupLinksFile)
	if err != nil {
		return false
	}
	h := clockSHA256Hex([]byte(token))
	live := false
	for _, l := range cf.Links {
		if subtle.ConstantTimeCompare([]byte(l.Hash), []byte(h)) == 1 && l.Expires > now {
			live = true
		}
	}
	return live
}

// RedeemSetupLink consumes a live setup link token.
func RedeemSetupLink(stateDir, token string) (bool, error) {
	if !webauth.TestClockActive() {
		return signer.RedeemSetupLink(stateDir, token)
	}
	if !kernel.IsASCIIHex(token, clockSetupTokenHexLen) {
		return false, nil
	}
	now := webauth.NowUnix()
	h := clockSHA256Hex([]byte(token))
	live := false
	err := withClockCodeLock(stateDir, signer.SetupLinksFile, func(root *safefs.Root) error {
		cf, err := loadClockCodeFile(root, signer.SetupLinksFile)
		if err != nil {
			return err
		}
		before := len(cf.Links)
		kept := make([]clockStoredLink, 0, len(cf.Links))
		for _, l := range cf.Links {
			matched := subtle.ConstantTimeCompare([]byte(l.Hash), []byte(h)) == 1
			if matched && l.Expires > now {
				live = true
			}
			if !matched && l.Expires > now {
				kept = append(kept, l)
			}
		}
		cf.Links = kept
		if len(cf.Links) != before {
			return saveClockCodeFile(root, signer.SetupLinksFile, &cf)
		}
		return nil
	})
	return live, err
}

// IssuePairingCode issues a single-use pairing code in stateDir.
func IssuePairingCode(stateDir string, ttl time.Duration) (signer.SecretToken, error) {
	if !webauth.TestClockActive() {
		return signer.IssuePairingCode(stateDir, ttl)
	}
	now := webauth.NowUnix()
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return signer.SecretToken{}, err
	}
	defer clear(raw)
	bits := binary.BigEndian.Uint64(raw)
	var codeBuf [clockPairingChars]byte
	for i := range clockPairingChars {
		codeBuf[i] = clockCrockfordAlphabet[(bits>>(5*i))&31]
	}
	canonical := string(codeBuf[:])
	formatted := canonical[:4] + "-" + canonical[4:]
	clear(codeBuf[:])
	tok := signer.NewSecretToken(formatted)
	err := withClockCodeLock(stateDir, signer.PairingCodesFile, func(root *safefs.Root) error {
		cf, err := loadClockCodeFile(root, signer.PairingCodesFile)
		if err != nil {
			return err
		}
		kept := cf.Links[:0]
		for _, l := range cf.Links {
			if l.Expires > now {
				kept = append(kept, l)
			}
		}
		cf.FailedSinceIssue = 0
		cf.Links = append(kept, clockStoredLink{
			Hash:    clockSHA256Hex([]byte(canonical)),
			Expires: now + clockTTLSecs(ttl),
		})
		return saveClockCodeFile(root, signer.PairingCodesFile, &cf)
	})
	if err != nil {
		tok.Zero()
		return signer.SecretToken{}, fmt.Errorf("issue pairing code: %w", err)
	}
	return tok, nil
}

// RedeemPairingCode validates and consumes a pairing code under the hub's
// rolling-minute and 20-failure voiding limits.
func RedeemPairingCode(stateDir, code string) (signer.PairingOutcome, error) {
	if !webauth.TestClockActive() {
		return signer.RedeemPairingCode(stateDir, code)
	}
	now := webauth.NowUnix()
	outcome := signer.PairingWrong
	err := withClockCodeLock(stateDir, signer.PairingCodesFile, func(root *safefs.Root) error {
		cf, err := loadClockCodeFile(root, signer.PairingCodesFile)
		if err != nil {
			return err
		}
		recent := cf.Failures[:0]
		for _, ts := range cf.Failures {
			if ts+60 > now {
				recent = append(recent, ts)
			}
		}
		cf.Failures = recent

		active := cf.Links[:0]
		for _, l := range cf.Links {
			if l.Expires > now {
				active = append(active, l)
			}
		}
		cf.Links = active

		canonical, validShape := signer.NormalizePairingCode(code)
		var h string
		live := false
		if validShape {
			h = clockSHA256Hex([]byte(canonical))
			for _, l := range cf.Links {
				if subtle.ConstantTimeCompare([]byte(l.Hash), []byte(h)) == 1 {
					live = true
				}
			}
		}
		limited := len(cf.Failures) >= signer.PairingFailuresPerMinute
		if live && !limited {
			kept := make([]clockStoredLink, 0, len(cf.Links))
			for _, l := range cf.Links {
				if subtle.ConstantTimeCompare([]byte(l.Hash), []byte(h)) != 1 {
					kept = append(kept, l)
				}
			}
			cf.Links = kept
			outcome = signer.PairingPaired
		} else {
			if !live {
				cf.Failures = append(cf.Failures, now)
				if cf.FailedSinceIssue < ^uint32(0) {
					cf.FailedSinceIssue++
				}
				if cf.FailedSinceIssue >= signer.PairingVoidAfter {
					cf.Links = []clockStoredLink{}
				}
			}
			if limited {
				outcome = signer.PairingTooMany
			} else {
				outcome = signer.PairingWrong
			}
		}
		return saveClockCodeFile(root, signer.PairingCodesFile, &cf)
	})
	return outcome, err
}
