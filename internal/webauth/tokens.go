package webauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/n0mahd/mixtape/internal/safefs"
)

// SHA256Hex16 returns the lowercase 32-character hex prefix of the SHA-256
// digest of s (first 16 bytes), matching Rust's mixtape_fs::edit::content_hash.
func SHA256Hex16(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

// matchTokenHash compares storedHash against both the 32-char Rust content_hash
// and legacy 64-char full SHA-256 hex digest in constant time, failing closed
// for empty or unexpected lengths.
func matchTokenHash(storedHash, hash32, hash64 string) bool {
	switch len(storedHash) {
	case 32:
		return SameSecret(storedHash, hash32)
	case 64:
		return SameSecret(storedHash, hash64)
	default:
		return false
	}
}

const (
	// CLITokenLastUsedEvery throttles last_used disk writes on busy CLI usage.
	CLITokenLastUsedEvery uint64 = 60

	// SetupLinksFile is the state filename for one-time passkey setup links.
	SetupLinksFile = "setup-links.json"
	// PairingCodesFile is the state filename for one-time machine pairing codes.
	PairingCodesFile = "pairing-codes.json"

	// PairingFailuresPerMinute caps failed pairing guesses per rolling minute.
	PairingFailuresPerMinute = 5
	// PairingVoidAfter voids all outstanding pairing codes after this many
	// wrong guesses since the last code was issued.
	PairingVoidAfter uint32 = 20

	crockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	pairingCodeChars  = 10
)

// ErrEmptyTokenName is returned when creating a CLI token without a name.
var ErrEmptyTokenName = errors.New("webauth: name the token first, such as laptop")

// CLIToken describes a stored revocable CLI admin token. Only its SHA-256 hash
// is persisted in cli-tokens.json (0600).
type CLIToken struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	tokenHash string
	Created   uint64  `json:"created"`
	LastUsed  *uint64 `json:"last_used"`
}

type diskCLIToken struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	TokenHash string  `json:"token_hash"`
	Created   uint64  `json:"created"`
	LastUsed  *uint64 `json:"last_used"`
}

func (d diskCLIToken) toPublic() CLIToken {
	var lu *uint64
	if d.LastUsed != nil {
		v := *d.LastUsed
		lu = &v
	}
	return CLIToken{
		ID:        d.ID,
		Name:      d.Name,
		tokenHash: d.TokenHash,
		Created:   d.Created,
		LastUsed:  lu,
	}
}

// CLIAuth is an opaque proof that an HTTP request carried an active CLI admin
// token. Only CLITokens.Check constructs a valid CLIAuth.
type CLIAuth struct {
	ID    string
	Name  string
	proof bool
}

// Valid reports whether this CLIAuth was minted by CLITokens.Check.
func (a CLIAuth) Valid() bool {
	return a.proof
}

type fileStatKey struct {
	dev     uint64
	ino     uint64
	size    int64
	modNano int64
}

func readFileStatKey(path string) (fileStatKey, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return fileStatKey{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return fileStatKey{}, false
	}
	return fileStatKey{
		dev:     uint64(st.Dev), // #nosec G115 -- device ID is non-negative on Unix
		ino:     st.Ino,
		size:    info.Size(),
		modNano: info.ModTime().UnixNano(),
	}, true
}

// CLITokens manages revocable passkey-issued CLI admin tokens stored in
// cli-tokens.json (0600) with cross-process flock coordination on
// cli-tokens.lock so revocations from another process take effect immediately.
type CLITokens struct {
	file     *JSONFile
	lockPath string
	nowUnix  func() uint64

	mu       sync.Mutex
	list     []diskCLIToken
	hasRead  bool
	lastKey  fileStatKey
	lastSeen time.Time
}

// OpenCLITokens opens cli-tokens.json in stateDir. Fails closed if an existing
// file is corrupt, oversized, or symlinked.
func OpenCLITokens(stateDir string) (*CLITokens, error) {
	if err := ensurePrivateDir(stateDir); err != nil {
		return nil, err
	}
	t := &CLITokens{
		file:     NewJSONFile(filepath.Join(stateDir, "cli-tokens.json")).PrivateDir(),
		lockPath: filepath.Join(stateDir, "cli-tokens.lock"),
		nowUnix:  unixNow,
	}
	if err := t.reloadStrictLocked(); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *CLITokens) reloadStrictLocked() error {
	var disk []diskCLIToken
	found, err := t.file.LoadStrict(&disk)
	if err != nil {
		return err
	}
	if !found {
		t.list = nil
		t.hasRead = false
		return nil
	}
	t.list = disk
	if key, ok := readFileStatKey(t.file.Path()); ok {
		t.lastKey = key
		t.lastSeen = time.Now()
		t.hasRead = true
	} else {
		t.hasRead = false
	}
	return nil
}

func (t *CLITokens) ensureFreshLocked() error {
	key, exists := readFileStatKey(t.file.Path())
	if !exists {
		if t.hasRead {
			t.list = nil
			t.hasRead = false
		}
		return nil
	}
	// Reload if stat changed OR if the file's mtime is recent enough to have
	// changed within the same coarse filesystem clock tick (2s settle window).
	settled := t.hasRead && key == t.lastKey && time.Since(t.lastSeen) > 2*time.Second && time.Now().UnixNano()-key.modNano > int64(2*time.Second)
	if settled {
		return nil
	}
	return t.reloadStrictLocked()
}

func (t *CLITokens) mutate(fn func(list *[]diskCLIToken) (save bool, err error)) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	fl, err := safefs.OpenFileLock(t.lockPath)
	if err != nil {
		return wrapSafeFSError(err)
	}
	defer func() {
		if closeErr := fl.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if lockErr := fl.LockExclusive(); lockErr != nil {
		return lockErr
	}

	if reloadErr := t.reloadStrictLocked(); reloadErr != nil {
		return reloadErr
	}
	candidate := append([]diskCLIToken(nil), t.list...)
	save, err := fn(&candidate)
	if err != nil {
		return err
	}
	if save {
		if saveErr := t.file.Save(candidate); saveErr != nil {
			return saveErr
		}
		t.list = candidate
		if key, ok := readFileStatKey(t.file.Path()); ok {
			t.lastKey = key
			t.lastSeen = time.Now()
			t.hasRead = true
		}
	}
	return nil
}

// Create issues a new revocable CLI token, stores only its SHA-256 hash on
// disk (0600), and returns the stored metadata plus the one-time raw bearer
// secret wrapped in SecretString.
func (t *CLITokens) Create(name string) (CLIToken, SecretString, error) {
	clean := cleanName(name, 60)
	if clean == "" {
		return CLIToken{}, SecretString{}, ErrEmptyTokenName
	}
	raw := Token()
	rec := diskCLIToken{
		ID:        Token()[:16],
		Name:      clean,
		TokenHash: SHA256Hex16(raw),
		Created:   t.nowUnix(),
		LastUsed:  nil,
	}
	if err := t.mutate(func(list *[]diskCLIToken) (bool, error) {
		*list = append(*list, rec)
		return true, nil
	}); err != nil {
		return CLIToken{}, SecretString{}, err
	}
	return rec.toPublic(), NewSecretString(raw), nil
}

// Authenticate validates an Authorization: Bearer <token> header in constant
// time against active CLI tokens, throttling last_used persistence to once per
// minute. Fails closed if cli-tokens.json has become corrupt.
func (t *CLITokens) Authenticate(h http.Header) (CLIToken, bool) {
	raw, ok := extractBearerHex64(h)
	if !ok {
		return CLIToken{}, false
	}
	hash32 := SHA256Hex16(raw)
	hash64 := SHA256Hex(raw)

	t.mu.Lock()
	if err := t.ensureFreshLocked(); err != nil {
		t.mu.Unlock()
		return CLIToken{}, false
	}
	var found *diskCLIToken
	for i := range t.list {
		if matchTokenHash(t.list[i].TokenHash, hash32, hash64) {
			cp := t.list[i]
			found = &cp
		}
	}
	t.mu.Unlock()

	if found == nil {
		return CLIToken{}, false
	}
	now := t.nowUnix()
	if found.LastUsed == nil || (now >= *found.LastUsed && now-*found.LastUsed >= CLITokenLastUsedEvery) {
		var updated *diskCLIToken
		err := t.mutate(func(list *[]diskCLIToken) (bool, error) {
			for i := range *list {
				if matchTokenHash((*list)[i].TokenHash, hash32, hash64) {
					v := now
					(*list)[i].LastUsed = &v
					cp := (*list)[i]
					updated = &cp
				}
			}
			return updated != nil, nil
		})
		if err == nil {
			if updated == nil {
				// Revoked concurrently before we stamped last_used.
				return CLIToken{}, false
			}
			return updated.toPublic(), true
		}
		if errors.Is(err, ErrCorruptJSON) || errors.Is(err, ErrUnsafePath) {
			return CLIToken{}, false
		}
		v := now
		found.LastUsed = &v
	}
	return found.toPublic(), true
}

// Check authenticates h and returns an opaque CLIAuth proof.
func (t *CLITokens) Check(h http.Header) (CLIAuth, bool) {
	tok, ok := t.Authenticate(h)
	if !ok {
		return CLIAuth{}, false
	}
	return CLIAuth{
		ID:    tok.ID,
		Name:  tok.Name,
		proof: true,
	}, true
}

// Remove revokes the CLI token with id. Returns true if a token was removed.
func (t *CLITokens) Remove(id string) (bool, error) {
	removed := false
	err := t.mutate(func(list *[]diskCLIToken) (bool, error) {
		kept := make([]diskCLIToken, 0, len(*list))
		for _, item := range *list {
			if item.ID == id {
				removed = true
				continue
			}
			kept = append(kept, item)
		}
		*list = kept
		return removed, nil
	})
	return removed, err
}

// List returns all currently active CLI tokens.
func (t *CLITokens) List() ([]CLIToken, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ensureFreshLocked(); err != nil {
		return nil, err
	}
	out := make([]CLIToken, 0, len(t.list))
	for i := range t.list {
		out = append(out, t.list[i].toPublic())
	}
	return out, nil
}

// ---------------------------------------------------------------- setup links & pairing codes

type diskCodeLink struct {
	Hash    string `json:"hash"`
	Expires uint64 `json:"expires"`
}

type diskCodeFile struct {
	Links            []diskCodeLink `json:"links"`
	Failures         []uint64       `json:"failures,omitempty"`
	FailedSinceIssue uint32         `json:"failed_since_issue,omitempty"`
}

// PairingResult describes the outcome of redeeming a one-time pairing code.
type PairingResult int

const (
	// PairingPaired reports the code matched a live entry and was consumed once.
	PairingPaired PairingResult = iota
	// PairingWrong reports the code was unknown, expired, or malformed.
	PairingWrong
	// PairingTooMany reports too many wrong codes were tried recently.
	PairingTooMany
)

// CodeStore manages one-time hashed setup links (setup-links.json) and
// Crockford base32 pairing codes (pairing-codes.json) with cross-process
// flock coordination and fail-closed 0600 JSON persistence.
type CodeStore struct {
	stateDir string
	nowUnix  func() uint64
	mu       sync.Mutex
}

// NewCodeStore creates a CodeStore backed by stateDir.
func NewCodeStore(stateDir string) (*CodeStore, error) {
	if err := ensurePrivateDir(stateDir); err != nil {
		return nil, err
	}
	return &CodeStore{
		stateDir: stateDir,
		nowUnix:  unixNow,
	}, nil
}

func (c *CodeStore) withFileLock(filename string, fn func(f *JSONFile, data *diskCodeFile) (save bool, err error)) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	lockPath := filepath.Join(c.stateDir, filename+".lock")
	fl, err := safefs.OpenFileLock(lockPath)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := fl.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if lockErr := fl.LockExclusive(); lockErr != nil {
		return lockErr
	}

	jf := NewJSONFile(filepath.Join(c.stateDir, filename)).PrivateDir()
	var data diskCodeFile
	if _, loadErr := jf.LoadStrict(&data); loadErr != nil {
		return loadErr
	}
	save, err := fn(jf, &data)
	if err != nil {
		return err
	}
	if save {
		return jf.Save(data)
	}
	return nil
}

// IssueSetupLink creates a one-time setup link token valid for ttl, storing
// only its SHA-256 hash on disk (0600).
func (c *CodeStore) IssueSetupLink(ttl time.Duration) (SecretString, error) {
	raw := Token()
	var ttlSecs uint64
	if ttl > 0 {
		ttlSecs = uint64(ttl / time.Second)
	}
	err := c.withFileLock(SetupLinksFile, func(_ *JSONFile, data *diskCodeFile) (bool, error) {
		now := c.nowUnix()
		kept := make([]diskCodeLink, 0, len(data.Links)+1)
		for _, l := range data.Links {
			if l.Expires > now {
				kept = append(kept, l)
			}
		}
		kept = append(kept, diskCodeLink{
			Hash:    SHA256Hex(raw),
			Expires: now + ttlSecs,
		})
		data.Links = kept
		return true, nil
	})
	if err != nil {
		return SecretString{}, err
	}
	return NewSecretString(raw), nil
}

// IsSetupLinkValid reports whether token is live without consuming it.
func (c *CodeStore) IsSetupLinkValid(token string) (bool, error) {
	if !IsHex64(token) {
		return false, nil
	}
	h := SHA256Hex(token)
	var live bool
	err := c.withFileLock(SetupLinksFile, func(_ *JSONFile, data *diskCodeFile) (bool, error) {
		now := c.nowUnix()
		for _, l := range data.Links {
			if SameSecret(l.Hash, h) && l.Expires > now {
				live = true
			}
		}
		return false, nil
	})
	return live, err
}

// RedeemSetupLink atomically consumes a setup link token once before expiry.
func (c *CodeStore) RedeemSetupLink(token string) (bool, error) {
	if !IsHex64(token) {
		return false, nil
	}
	h := SHA256Hex(token)
	var live bool
	err := c.withFileLock(SetupLinksFile, func(_ *JSONFile, data *diskCodeFile) (bool, error) {
		now := c.nowUnix()
		before := len(data.Links)
		kept := make([]diskCodeLink, 0, len(data.Links))
		for _, l := range data.Links {
			matched := SameSecret(l.Hash, h)
			if matched && l.Expires > now {
				live = true
			}
			if !matched && l.Expires > now {
				kept = append(kept, l)
			}
		}
		data.Links = kept
		return len(kept) != before, nil
	})
	return live, err
}

// NormalizePairingCode converts a user-entered pairing code to canonical
// 10-character uppercase Crockford Base32 (mapping O->0 and I/L->1, stripping
// whitespace and hyphens), or returns ("", false) if invalid.
func NormalizePairingCode(code string) (string, bool) {
	var b strings.Builder
	b.Grow(pairingCodeChars)
	for _, r := range code {
		if unicode.IsSpace(r) || r == '-' {
			continue
		}
		if r > unicode.MaxASCII {
			return "", false
		}
		u := unicode.ToUpper(r)
		switch u {
		case 'O':
			u = '0'
		case 'I', 'L':
			u = '1'
		}
		if !strings.ContainsRune(crockfordAlphabet, u) {
			return "", false
		}
		b.WriteRune(u)
	}
	out := b.String()
	if len(out) != pairingCodeChars {
		return "", false
	}
	return out, true
}

// IssuePairingCode generates a 50-bit Crockford Base32 pairing code formatted
// as "XXXX-XXXXXX", stores only its SHA-256 hash on disk (0600), and resets
// the wrong-attempt counter since issue.
func (c *CodeStore) IssuePairingCode(ttl time.Duration) (SecretString, error) {
	var randBuf [8]byte
	if _, err := rand.Read(randBuf[:]); err != nil {
		return SecretString{}, err
	}
	bits := binary.BigEndian.Uint64(randBuf[:])
	var codeBuf [pairingCodeChars]byte
	for i := range pairingCodeChars {
		codeBuf[i] = crockfordAlphabet[(bits>>(5*uint(i)))&31]
	}
	raw := string(codeBuf[:])
	var ttlSecs uint64
	if ttl > 0 {
		ttlSecs = uint64(ttl / time.Second)
	}

	err := c.withFileLock(PairingCodesFile, func(_ *JSONFile, data *diskCodeFile) (bool, error) {
		now := c.nowUnix()
		kept := make([]diskCodeLink, 0, len(data.Links)+1)
		for _, l := range data.Links {
			if l.Expires > now {
				kept = append(kept, l)
			}
		}
		kept = append(kept, diskCodeLink{
			Hash:    SHA256Hex(raw),
			Expires: now + ttlSecs,
		})
		data.Links = kept
		data.FailedSinceIssue = 0
		return true, nil
	})
	if err != nil {
		return SecretString{}, err
	}
	return NewSecretString(raw[:4] + "-" + raw[4:]), nil
}

// RedeemPairingCode atomically validates and consumes a pairing code under the
// hub-wide brute-force limits (PairingFailuresPerMinute and PairingVoidAfter).
func (c *CodeStore) RedeemPairingCode(code string) (PairingResult, error) {
	outcome := PairingWrong
	err := c.withFileLock(PairingCodesFile, func(_ *JSONFile, data *diskCodeFile) (bool, error) {
		now := c.nowUnix()

		recentFailures := make([]uint64, 0, len(data.Failures))
		for _, ts := range data.Failures {
			if ts+60 > now {
				recentFailures = append(recentFailures, ts)
			}
		}
		data.Failures = recentFailures

		liveLinks := make([]diskCodeLink, 0, len(data.Links))
		for _, l := range data.Links {
			if l.Expires > now {
				liveLinks = append(liveLinks, l)
			}
		}
		data.Links = liveLinks

		norm, hasNorm := NormalizePairingCode(code)
		var normHash string
		matched := false
		if hasNorm {
			normHash = SHA256Hex(norm)
			for _, l := range data.Links {
				if SameSecret(l.Hash, normHash) {
					matched = true
				}
			}
		}

		limited := len(data.Failures) >= PairingFailuresPerMinute
		if matched && !limited {
			kept := make([]diskCodeLink, 0, len(data.Links))
			for _, l := range data.Links {
				if !SameSecret(l.Hash, normHash) {
					kept = append(kept, l)
				}
			}
			data.Links = kept
			outcome = PairingPaired
			return true, nil
		}

		if !matched {
			data.Failures = append(data.Failures, now)
			data.FailedSinceIssue++
			if data.FailedSinceIssue >= PairingVoidAfter {
				data.Links = nil
			}
		}
		if limited {
			outcome = PairingTooMany
		} else {
			outcome = PairingWrong
		}
		return true, nil
	})
	return outcome, err
}

// ---------------------------------------------------------------- machine tokens

// MachineToken describes a paired machine's identity and metadata (never the
// raw token).
type MachineToken struct {
	ID       string  `json:"id"`
	Machine  string  `json:"machine"`
	User     string  `json:"user"`
	Paired   uint64  `json:"paired"`
	LastSeen *uint64 `json:"last_seen,omitempty"`
}

// PairedMachine is returned once when pairing a machine; Token is redacted.
type PairedMachine struct {
	ID      string
	Machine string
	Token   SecretString
}

type diskMachineToken struct {
	ID        string  `json:"id"`
	Machine   string  `json:"machine"`
	User      string  `json:"user"`
	TokenHash string  `json:"token_hash"`
	Paired    uint64  `json:"paired"`
	LastSeen  *uint64 `json:"last_seen,omitempty"`
}

func (d diskMachineToken) toPublic() MachineToken {
	var ls *uint64
	if d.LastSeen != nil {
		v := *d.LastSeen
		ls = &v
	}
	return MachineToken{
		ID:       d.ID,
		Machine:  d.Machine,
		User:     d.User,
		Paired:   d.Paired,
		LastSeen: ls,
	}
}

// MachineTokenStore persists hashed machine bearer tokens atomically (0600)
// and notifies an optional OnUnpaired callback whenever a machine token is
// removed or replaced.
type MachineTokenStore struct {
	file       *JSONFile
	nowUnix    func() uint64
	onUnpaired func(id string)

	mu   sync.Mutex
	list []diskMachineToken
}

// OpenMachineTokenStore opens machine-tokens.json (or custom path) fail-closed.
func OpenMachineTokenStore(path string) (*MachineTokenStore, error) {
	jf := NewJSONFile(path).PrivateDir()
	var list []diskMachineToken
	if _, err := jf.LoadStrict(&list); err != nil {
		return nil, err
	}
	return &MachineTokenStore{
		file:    jf,
		nowUnix: unixNow,
		list:    list,
	}, nil
}

// WithOnUnpaired registers a hook called whenever a machine token is revoked
// or replaced (e.g. Wake.Unpaired).
func (s *MachineTokenStore) WithOnUnpaired(fn func(id string)) *MachineTokenStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onUnpaired = fn
	return s
}

// Pair registers a machine, optionally replacing an existing token proven by
// replacesToken, saves atomically (0600), and returns the one-time raw token.
func (s *MachineTokenStore) Pair(machine, user, replacesToken string) (PairedMachine, error) {
	m := cleanName(machine, 64)
	u := cleanName(user, 64)
	if m == "" || u == "" {
		return PairedMachine{}, errors.New("webauth: machine and user are required")
	}

	rawTok := Token()
	id := Token()[:16]

	s.mu.Lock()
	candidate := make([]diskMachineToken, 0, len(s.list)+1)
	var gone []string
	var oldHash32, oldHash64 string
	hasReplace := IsHex64(replacesToken)
	if hasReplace {
		oldHash32 = SHA256Hex16(replacesToken)
		oldHash64 = SHA256Hex(replacesToken)
	}
	for _, item := range s.list {
		if hasReplace && matchTokenHash(item.TokenHash, oldHash32, oldHash64) {
			gone = append(gone, item.ID)
			continue
		}
		candidate = append(candidate, item)
	}
	assignedName := freeMachineName(candidate, m, u)
	candidate = append(candidate, diskMachineToken{
		ID:        id,
		Machine:   assignedName,
		User:      u,
		TokenHash: SHA256Hex16(rawTok),
		Paired:    s.nowUnix(),
	})
	if err := s.file.Save(candidate); err != nil {
		s.mu.Unlock()
		return PairedMachine{}, err
	}
	s.list = candidate
	hook := s.onUnpaired
	s.mu.Unlock()

	if hook != nil {
		for _, gid := range gone {
			hook(gid)
		}
	}
	return PairedMachine{
		ID:      id,
		Machine: assignedName,
		Token:   NewSecretString(rawTok),
	}, nil
}

// Authenticate validates an Authorization: Bearer <token> header in constant time.
func (s *MachineTokenStore) Authenticate(h http.Header) (MachineToken, bool) {
	raw, ok := extractBearerHex64(h)
	if !ok {
		return MachineToken{}, false
	}
	hash32 := SHA256Hex16(raw)
	hash64 := SHA256Hex(raw)

	s.mu.Lock()
	defer s.mu.Unlock()
	var matched *diskMachineToken
	for i := range s.list {
		if matchTokenHash(s.list[i].TokenHash, hash32, hash64) {
			cp := s.list[i]
			matched = &cp
		}
	}
	if matched == nil {
		return MachineToken{}, false
	}
	return matched.toPublic(), true
}

// Knows reports whether machine id is still paired.
func (s *MachineTokenStore) Knows(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.list {
		if s.list[i].ID == id {
			return true
		}
	}
	return false
}

// Remove revokes machine token id atomically and notifies onUnpaired.
func (s *MachineTokenStore) Remove(id string) (bool, error) {
	s.mu.Lock()
	candidate := make([]diskMachineToken, 0, len(s.list))
	removed := false
	for _, item := range s.list {
		if item.ID == id {
			removed = true
			continue
		}
		candidate = append(candidate, item)
	}
	if !removed {
		s.mu.Unlock()
		return false, nil
	}
	if err := s.file.Save(candidate); err != nil {
		s.mu.Unlock()
		return false, err
	}
	s.list = candidate
	hook := s.onUnpaired
	s.mu.Unlock()

	if hook != nil {
		hook(id)
	}
	return true, nil
}

func freeMachineName(list []diskMachineToken, machine, user string) string {
	taken := func(name string) bool {
		for _, c := range list {
			if c.User == user && strings.EqualFold(c.Machine, name) {
				return true
			}
		}
		return false
	}
	if !taken(machine) {
		return machine
	}
	for n := 2; n <= 10_000; n++ {
		suffix := fmt.Sprintf("-%d", n)
		base := truncateRunes(machine, 64-len(suffix))
		base = strings.TrimRight(base, "-")
		cand := base + suffix
		if !taken(cand) {
			return cand
		}
	}
	return machine
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func cleanName(raw string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range raw {
		if unicode.IsControl(r) {
			continue
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

func extractBearerHex64(h http.Header) (string, bool) {
	auth := h.Get("Authorization")
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		return "", false
	}
	tok = strings.TrimSpace(tok)
	if !IsHex64(tok) {
		return "", false
	}
	return tok, true
}
