//go:build unix

package gateway

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// TokenPrefix identifies Mixtape machine gateway tokens in configs and secret scanners.
	TokenPrefix   = "atg_"
	lastUsedEvery = 60
)

var (
	// ErrTokenRevoked reports that a client's gateway token was revoked and requires re-pairing.
	ErrTokenRevoked = errors.New("gateway token was revoked; pair the machine again to get one")
	// ErrTokensUnreadable reports that gateway-tokens.json exists but could not be parsed.
	ErrTokensUnreadable = errors.New("gateway-tokens.json can't be read")
)

// TokenRecord is one persisted machine gateway token record (hashed only, never raw).
type TokenRecord struct {
	Client    string  `json:"client"`
	Machine   string  `json:"machine"`
	User      string  `json:"user"`
	TokenHash *string `json:"token_hash"`
	Issued    uint64  `json:"issued"`
	LastUsed  *uint64 `json:"last_used"`
	Revoked   *uint64 `json:"revoked"`
}

// Active reports whether the record holds a live, non-revoked token hash.
func (r TokenRecord) Active() bool {
	return r.TokenHash != nil && r.Revoked == nil
}

func (r TokenRecord) clone() TokenRecord {
	cp := r
	if r.TokenHash != nil {
		s := *r.TokenHash
		cp.TokenHash = &s
	}
	if r.LastUsed != nil {
		v := *r.LastUsed
		cp.LastUsed = &v
	}
	if r.Revoked != nil {
		v := *r.Revoked
		cp.Revoked = &v
	}
	return cp
}

// HeldKind describes the hub's token status for a paired client.
type HeldKind int

const (
	// HeldNothing indicates no token record exists for the client.
	HeldNothing HeldKind = iota
	// HeldActive indicates the client has a live token whose SHA-256 hex is HeldToken.Hash.
	HeldActive
	// HeldRevoked indicates the owner revoked the client's token.
	HeldRevoked
)

// HeldToken reports the hub's held token state for one client (hash only).
type HeldToken struct {
	Kind HeldKind
	Hash string
}

// Header formats the X-Mixtape-Gateway header value.
func (h HeldToken) Header() string {
	switch h.Kind {
	case HeldActive:
		return "sha256:" + h.Hash
	case HeldRevoked:
		return "revoked"
	case HeldNothing:
		return "none"
	}
	return "none"
}

// TokenHash returns the lowercase SHA-256 hex digest of a raw gateway token.
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func nowUnix() uint64 {
	sec := time.Now().Unix()
	if sec < 0 {
		return 0
	}
	// Bounds checked non-negative above.
	return uint64(sec)
}

func constantTimeEqualStr(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func freshGatewayToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate gateway token: %w", err)
	}
	return TokenPrefix + hex.EncodeToString(raw[:]), nil
}

// Tokens manages SHA-256 hashed per-machine gateway tokens persisted in
// <state>/gateway-tokens.json (mode 0600).
type Tokens struct {
	path       string
	unreadable bool

	// Lock ordering: always acquire writeMu before listMu so background last_used
	// flushes can never overwrite a concurrent issue/revoke/keepOnly write.
	writeMu sync.Mutex
	listMu  sync.Mutex
	list    []TokenRecord

	dirty atomic.Bool
	bgWG  sync.WaitGroup
}

// OpenTokens loads <stateDir>/gateway-tokens.json. If the file is missing, it
// starts empty; if it exists but cannot be read or parsed, all tokens are
// refused and issuance fails closed.
func OpenTokens(stateDir string) *Tokens {
	path := filepath.Join(stateDir, "gateway-tokens.json")
	var list []TokenRecord
	unreadable := false
	// #nosec G304 -- stateDir is hub-configured state directory.
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			unreadable = true
		}
	} else if jErr := json.Unmarshal(data, &list); jErr != nil {
		list = nil
		unreadable = true
	}
	return &Tokens{
		path:       path,
		unreadable: unreadable,
		list:       list,
	}
}

// Issue creates a new gateway token for client, replacing any earlier active
// token. Returns ErrTokenRevoked if the client's token was revoked.
func (gt *Tokens) Issue(client, machine, user string) (string, error) {
	if gt.unreadable {
		return "", ErrTokensUnreadable
	}
	token, err := freshGatewayToken()
	if err != nil {
		return "", err
	}
	h := TokenHash(token)
	now := nowUnix()

	gt.writeMu.Lock()
	defer gt.writeMu.Unlock()

	gt.listMu.Lock()
	idx := -1
	for i := range gt.list {
		if gt.list[i].Client == client {
			idx = i
			break
		}
	}
	if idx >= 0 {
		if gt.list[idx].Revoked != nil {
			gt.listMu.Unlock()
			return "", ErrTokenRevoked
		}
		gt.list[idx].TokenHash = &h
		gt.list[idx].Issued = now
	} else {
		gt.list = append(gt.list, TokenRecord{
			Client:    client,
			Machine:   machine,
			User:      user,
			TokenHash: &h,
			Issued:    now,
		})
	}
	snap := gt.cloneListLocked()
	gt.dirty.Store(false)
	gt.listMu.Unlock()

	if saveErr := gt.saveLocked(snap); saveErr != nil {
		gt.dirty.Store(true)
		return "", saveErr
	}
	return token, nil
}

// Authenticate validates a raw `atg_<64 hex>` token in constant time and
// returns its TokenRecord. Updates last_used immediately in memory and flushes
// asynchronously to disk at most once per minute.
func (gt *Tokens) Authenticate(token string) (TokenRecord, bool) {
	if gt.unreadable {
		return TokenRecord{}, false
	}
	body, ok := strings.CutPrefix(token, TokenPrefix)
	if !ok || len(body) != 64 {
		return TokenRecord{}, false
	}
	for i := range len(body) {
		b := body[i]
		isHex := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
		if !isHex {
			return TokenRecord{}, false
		}
	}

	h := TokenHash(token)
	gt.listMu.Lock()
	foundIdx := -1
	for i := range gt.list {
		r := &gt.list[i]
		if r.Revoked == nil && r.TokenHash != nil && constantTimeEqualStr(*r.TokenHash, h) {
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		gt.listMu.Unlock()
		return TokenRecord{}, false
	}

	now := nowUnix()
	rec := &gt.list[foundIdx]
	needFlush := false
	if rec.LastUsed == nil || now-*rec.LastUsed >= lastUsedEvery {
		v := now
		rec.LastUsed = &v
		needFlush = true
	}
	out := rec.clone()
	gt.listMu.Unlock()

	if needFlush {
		gt.flushBehind()
	}
	return out, true
}

func (gt *Tokens) flushBehind() {
	if gt.dirty.Swap(true) {
		return
	}
	gt.bgWG.Add(1)
	go func() {
		defer gt.bgWG.Done()
		ignoreErr(gt.Flush())
	}()
}

// Flush writes any pending last_used updates to disk.
func (gt *Tokens) Flush() error {
	gt.writeMu.Lock()
	defer gt.writeMu.Unlock()

	if !gt.dirty.Swap(false) {
		return nil
	}
	gt.listMu.Lock()
	snap := gt.cloneListLocked()
	gt.listMu.Unlock()

	if err := gt.saveLocked(snap); err != nil {
		gt.dirty.Store(true)
		return err
	}
	return nil
}

// Close waits for background flush goroutines and persists any pending dirty stamps.
func (gt *Tokens) Close() error {
	gt.bgWG.Wait()
	return gt.Flush()
}

// Revoke immediately revokes client's active gateway token and persists to disk.
func (gt *Tokens) Revoke(client string) (bool, error) {
	gt.writeMu.Lock()
	defer gt.writeMu.Unlock()

	gt.listMu.Lock()
	changed := false
	for i := range gt.list {
		if gt.list[i].Client == client && gt.list[i].Active() {
			gt.list[i].TokenHash = nil
			now := nowUnix()
			gt.list[i].Revoked = &now
			changed = true
			break
		}
	}
	if !changed {
		gt.listMu.Unlock()
		return false, nil
	}
	snap := gt.cloneListLocked()
	gt.dirty.Store(false)
	gt.listMu.Unlock()

	if err := gt.saveLocked(snap); err != nil {
		gt.dirty.Store(true)
		return false, err
	}
	return true, nil
}

// KeepOnly removes records whose client ID is not in paired and returns the count removed.
func (gt *Tokens) KeepOnly(paired []string) (int, error) {
	gt.writeMu.Lock()
	defer gt.writeMu.Unlock()

	gt.listMu.Lock()
	before := len(gt.list)
	kept := make([]TokenRecord, 0, len(gt.list))
	for _, r := range gt.list {
		if slices.Contains(paired, r.Client) {
			kept = append(kept, r)
		}
	}
	gone := before - len(kept)
	if gone == 0 {
		gt.listMu.Unlock()
		return 0, nil
	}
	gt.list = kept
	snap := gt.cloneListLocked()
	gt.dirty.Store(false)
	gt.listMu.Unlock()

	if err := gt.saveLocked(snap); err != nil {
		gt.dirty.Store(true)
		return 0, err
	}
	return gone, nil
}

// List returns a copy of all token records.
func (gt *Tokens) List() []TokenRecord {
	gt.listMu.Lock()
	defer gt.listMu.Unlock()
	return gt.cloneListLocked()
}

// Held returns the hub's held token status for client, or (HeldToken{}, false)
// if gateway-tokens.json was unreadable.
func (gt *Tokens) Held(client string) (HeldToken, bool) {
	if gt.unreadable {
		return HeldToken{}, false
	}
	gt.listMu.Lock()
	defer gt.listMu.Unlock()
	for i := range gt.list {
		r := &gt.list[i]
		if r.Client != client {
			continue
		}
		if r.Revoked != nil {
			return HeldToken{Kind: HeldRevoked}, true
		}
		if r.TokenHash != nil {
			return HeldToken{Kind: HeldActive, Hash: *r.TokenHash}, true
		}
		return HeldToken{Kind: HeldNothing}, true
	}
	return HeldToken{Kind: HeldNothing}, true
}

func (gt *Tokens) cloneListLocked() []TokenRecord {
	out := make([]TokenRecord, len(gt.list))
	for i := range gt.list {
		out[i] = gt.list[i].clone()
	}
	return out
}

func (gt *Tokens) saveLocked(list []TokenRecord) error {
	if list == nil {
		list = []TokenRecord{}
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(gt.path); dir != "" {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return mkErr
		}
	}
	return safefs.WriteAtomicPath(gt.path, data, 0o600)
}
