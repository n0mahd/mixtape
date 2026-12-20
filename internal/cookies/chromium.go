//go:build unix

package cookies

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	//nolint:gosec // G505: Chromium's cookie encryption specification mandates PBKDF2-HMAC-SHA1.
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/pbkdf2"

	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// KeyLen is the AES-128 key length in bytes used by Chromium cookie encryption.
	KeyLen = 16
	// HostDigestVersion is the meta.version from which decrypted Chromium cookie
	// plaintexts begin with SHA-256(host_key).
	HostDigestVersion int64 = 24
)

var (
	chromiumSalt          = []byte("saltysalt")
	chromiumIV            = [aes.BlockSize]byte{' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' '}
	linuxV10PasswordBytes = []byte("peanuts")
	prefixV10             = []byte("v10")
	prefixV11             = []byte("v11")
)

// Kind identifies which key prefix a Chromium cookie value uses.
type Kind uint8

const (
	// KindPlain is an unencrypted cookie value.
	KindPlain Kind = iota
	// KindV10 is a v10-prefixed cookie value (Linux "peanuts" or macOS Keychain).
	KindV10
	// KindV11 is a v11-prefixed cookie value (Linux Secret Service / KWallet).
	KindV11
)

// Label returns the human-readable name for k on osKind (used by doctor).
func (k Kind) Label(osKind OS) string {
	switch k {
	case KindPlain:
		return "plain"
	case KindV10:
		if osKind == OSMacOS {
			return "keychain"
		}
		return "v10"
	case KindV11:
		if osKind == OSMacOS {
			return "keychain"
		}
		return "v11 keyring"
	default:
		return "unknown"
	}
}

// DeriveChromiumKey derives Chromium's 16-byte AES-128 key using PBKDF2-HMAC-SHA1.
func DeriveChromiumKey(password *crypto.SecretBytes, rounds int) *crypto.SecretBytes {
	if rounds < 1 {
		rounds = 1
	}
	var pwBytes []byte
	if password != nil {
		pwBytes = password.Bytes()
	}
	derived := pbkdf2.Key(pwBytes, chromiumSalt, rounds, KeyLen, sha1.New)
	return crypto.AdoptSecretBytes(derived)
}

// DecryptChromiumValue decrypts ciphertext using AES-128-CBC with Chromium's
// 16-space IV and strict PKCS#7 unpadding. Returns (nil, false) on bad key,
// non-block-aligned input, or invalid padding.
func DecryptChromiumValue(key *crypto.SecretBytes, ciphertext []byte) (*crypto.SecretBytes, bool) {
	if key == nil || key.Len() != KeyLen {
		return nil, false
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, false
	}
	block, err := aes.NewCipher(key.Bytes())
	if err != nil {
		return nil, false
	}
	buf := make([]byte, len(ciphertext))
	defer clear(buf)

	mode := cipher.NewCBCDecrypter(block, chromiumIV[:])
	mode.CryptBlocks(buf, ciphertext)

	pad := int(buf[len(buf)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(buf) {
		return nil, false
	}
	valid := byte(1)
	for i := len(buf) - pad; i < len(buf); i++ {
		if subtle.ConstantTimeByteEq(buf[i], byte(pad)) != 1 {
			valid = 0
		}
	}
	if valid != 1 {
		return nil, false
	}
	return crypto.NewSecretBytes(buf[:len(buf)-pad]), true
}

type keySlotState uint8

const (
	slotUnasked keySlotState = iota
	slotMissing
	slotFound
)

type keySlot struct {
	state    keySlotState
	key      *crypto.SecretBytes
	hasIssue bool
	issue    KeyringIssue
}

func (s *keySlot) known() string {
	switch s.state {
	case slotUnasked:
		return "unasked"
	case slotMissing:
		return "missing"
	case slotFound:
		return "found"
	default:
		return "unknown"
	}
}

func (s *keySlot) zero() {
	if s.key != nil {
		s.key.Zero()
		s.key = nil
	}
	s.state = slotUnasked
	s.hasIssue = false
}

// Keys caches derived Chromium AES-128 keys in memory, looking up the OS keyring
// lazily only when an allowlisted encrypted cookie needs a key.
type Keys struct {
	os         OS
	hasKeyring bool
	keyring    Keyring
	v10        keySlot
	v11        keySlot
}

// NewKeys creates lazy keyring-backed Keys for browser on osKind.
func NewKeys(browser Browser, osKind OS) *Keys {
	kr, ok := BrowserKeyring(browser)
	return &Keys{
		os:         osKind,
		hasKeyring: ok,
		keyring:    kr,
	}
}

// FixedKeys creates Keys populated with pre-derived keys (for tests or pre-loaded keys).
func FixedKeys(osKind OS, v10, v11 *crypto.SecretBytes) *Keys {
	k := &Keys{os: osKind}
	if v10 != nil {
		k.v10 = keySlot{state: slotFound, key: crypto.NewSecretBytes(v10.Bytes())}
	} else {
		k.v10 = keySlot{state: slotMissing}
	}
	if v11 != nil {
		k.v11 = keySlot{state: slotFound, key: crypto.NewSecretBytes(v11.Bytes())}
	} else {
		k.v11 = keySlot{state: slotMissing}
	}
	return k
}

// Zero wipes all derived keys held in memory.
func (k *Keys) Zero() {
	if k == nil {
		return
	}
	k.v10.zero()
	k.v11.zero()
}

// String redacts Keys so derived keys are never formatted.
func (k *Keys) String() string {
	if k == nil {
		return "Keys(<nil>)"
	}
	return fmt.Sprintf("Keys{os=%s v10=%s v11=%s}", k.os, k.v10.known(), k.v11.known())
}

// ClearMissing resets failed key lookup slots so a later pass can retry once the
// keyring is unlocked, while preserving already-derived keys.
func (k *Keys) ClearMissing() {
	if k == nil {
		return
	}
	if k.v10.state == slotMissing {
		k.v10 = keySlot{state: slotUnasked}
	}
	if k.v11.state == slotMissing {
		k.v11 = keySlot{state: slotUnasked}
	}
}

// Issue returns the keyring issue recorded by a failed lookup, if any.
func (k *Keys) Issue() *KeyringIssue {
	if k == nil {
		return nil
	}
	if k.v11.state == slotMissing && k.v11.hasIssue {
		v := k.v11.issue
		return &v
	}
	if k.v10.state == slotMissing && k.v10.hasIssue {
		v := k.v10.issue
		return &v
	}
	return nil
}

func (k *Keys) lookup(ctx context.Context, kind Kind) keySlot {
	switch {
	case kind == KindV10 && k.os == OSLinux:
		pw := crypto.NewSecretBytes(linuxV10PasswordBytes)
		defer pw.Zero()
		return keySlot{state: slotFound, key: DeriveChromiumKey(pw, 1)}
	case kind == KindV11 && k.os == OSLinux:
		if !k.hasKeyring {
			return keySlot{state: slotMissing}
		}
		res := LookupKeyring(ctx, k.keyring, OSLinux)
		defer res.Zero()
		if res.Found {
			return keySlot{state: slotFound, key: DeriveChromiumKey(res.Secret, 1)}
		}
		return keySlot{state: slotMissing, hasIssue: true, issue: res.Issue}
	case kind == KindV10 && k.os == OSMacOS:
		if !k.hasKeyring {
			return keySlot{state: slotMissing}
		}
		res := LookupKeyring(ctx, k.keyring, OSMacOS)
		defer res.Zero()
		if res.Found {
			return keySlot{state: slotFound, key: DeriveChromiumKey(res.Secret, 1003)}
		}
		return keySlot{state: slotMissing, hasIssue: true, issue: res.Issue}
	default:
		return keySlot{state: slotMissing}
	}
}

// Key returns the derived key for kind, performing a lazy keyring lookup once if needed.
func (k *Keys) Key(ctx context.Context, kind Kind) *crypto.SecretBytes {
	if k == nil || kind == KindPlain {
		return nil
	}
	var slot *keySlot
	if kind == KindV10 {
		slot = &k.v10
	} else {
		slot = &k.v11
	}
	if slot.state == slotUnasked {
		*slot = k.lookup(ctx, kind)
	}
	if slot.state == slotFound {
		return slot.key
	}
	return nil
}

// Plaintext decrypts a v10/v11 Chromium encrypted_value blob and, when version >= 24,
// verifies and strips the leading 32-byte SHA-256(hostKey) digest.
func Plaintext(ctx context.Context, keys *Keys, encrypted []byte, hostKey string, version int64) (Kind, *crypto.SecretBytes) {
	var kind Kind
	switch {
	case bytes.HasPrefix(encrypted, prefixV10):
		kind = KindV10
	case bytes.HasPrefix(encrypted, prefixV11):
		kind = KindV11
	default:
		return KindPlain, nil
	}
	key := keys.Key(ctx, kind)
	if key == nil {
		return kind, nil
	}
	plain, ok := DecryptChromiumValue(key, encrypted[3:])
	if !ok {
		return kind, nil
	}
	if version >= HostDigestVersion {
		digest := sha256.Sum256([]byte(hostKey))
		raw := plain.Bytes()
		if len(raw) < sha256.Size || subtle.ConstantTimeCompare(raw[:sha256.Size], digest[:]) != 1 {
			plain.Zero()
			return kind, nil
		}
		stripped := crypto.NewSecretBytes(raw[sha256.Size:])
		plain.Zero()
		return kind, stripped
	}
	return kind, plain
}

func chromiumMetaVersion(db *DB) int64 {
	meta, err := db.Table("meta")
	if err != nil {
		return 0
	}
	rows, err := db.Rows(meta)
	if err != nil {
		return 0
	}
	defer ZeroRows(rows)

	kCol := meta.Col("key")
	vCol := meta.Col("value")
	for _, r := range rows {
		if keyText, ok := r.At(kCol).Text(); ok && keyText == "version" {
			val := r.At(vCol)
			if val.Kind == ValueInt {
				return val.IntVal
			}
			if s, okS := val.Text(); okS {
				if parsed, parseErr := strconv.ParseInt(strings.TrimSpace(s), 10, 64); parseErr == nil {
					return parsed
				}
			}
			return 0
		}
	}
	return 0
}

func firstCol(t Table, names ...string) int {
	for _, n := range names {
		if idx := t.Col(n); idx >= 0 {
			return idx
		}
	}
	return -1
}

func rowFlag(row Row, col int) bool {
	v, ok := row.At(col).Int()
	return ok && v != 0
}

func chromiumSameSite(raw int64, ok bool) SameSite {
	if !ok {
		return SameSiteUnspecified
	}
	switch raw {
	case 0:
		return SameSiteNone
	case 1:
		return SameSiteLax
	case 2:
		return SameSiteStrict
	default:
		return SameSiteUnspecified
	}
}

func chromiumSourceScheme(raw int64, ok bool) SourceScheme {
	if !ok {
		return SourceSchemeUnspecified
	}
	switch raw {
	case 1:
		return SourceSchemeNonSecure
	case 2:
		return SourceSchemeSecure
	default:
		return SourceSchemeUnspecified
	}
}

// ReadChromium reads every non-partitioned cookie in the Chromium store at path.
func ReadChromium(ctx context.Context, path string, keys *Keys) (*Harvest, error) {
	return ReadChromiumMatching(ctx, path, keys, func(string) bool { return true })
}

// ReadChromiumMatching reads cookies in the Chromium store at path whose normalized
// domain satisfies allowDomain. Non-matching rows are skipped before decryption so
// the OS keyring is never touched for them.
func ReadChromiumMatching(ctx context.Context, path string, keys *Keys, allowDomain func(string) bool) (*Harvest, error) {
	db, err := OpenSQLite(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	t, err := db.Table("cookies")
	if err != nil {
		return nil, err
	}
	version := chromiumMetaVersion(db)

	hostCol := firstCol(t, "host_key")
	nameCol := firstCol(t, "name")
	valCol := firstCol(t, "value")
	encCol := firstCol(t, "encrypted_value")
	pathCol := firstCol(t, "path")
	expiresCol := firstCol(t, "expires_utc")
	hasExpiresCol := firstCol(t, "has_expires", "is_persistent", "persistent")
	secureCol := firstCol(t, "is_secure", "secure")
	httpOnlyCol := firstCol(t, "is_httponly", "httponly")
	sameSiteCol := firstCol(t, "samesite")
	topFrameCol := firstCol(t, "top_frame_site_key")
	sourceSchemeCol := firstCol(t, "source_scheme")

	var boundCols []int
	for i, colName := range t.Columns {
		if strings.Contains(colName, "bound") || strings.Contains(colName, "dbsc") {
			boundCols = append(boundCols, i)
		}
	}

	rows, err := db.Rows(t)
	if err != nil {
		return nil, err
	}
	defer ZeroRows(rows)

	out := &Harvest{
		Schema: version,
		Kinds:  make(map[Kind]int),
	}

	for _, row := range rows {
		if len(row.At(topFrameCol).Bytes()) > 0 {
			out.Skipped++
			continue
		}
		hostKey, okHost := row.At(hostCol).Text()
		if !okHost {
			out.Skipped++
			continue
		}
		domain, normErr := NormalizeDomain(hostKey)
		if normErr != nil {
			out.Skipped++
			continue
		}
		if allowDomain != nil && !allowDomain(domain) {
			out.Skipped++
			continue
		}

		encrypted := row.At(encCol).Bytes()
		var kind Kind
		var plain *crypto.SecretBytes
		if len(encrypted) == 0 {
			kind = KindPlain
			plain = crypto.NewSecretBytes(row.At(valCol).Bytes())
		} else {
			kind, plain = Plaintext(ctx, keys, encrypted, hostKey, version)
		}
		out.Kinds[kind]++
		if plain == nil {
			out.Undecryptable++
			continue
		}

		hasExp := true
		if hasExpiresCol >= 0 {
			hasExp = rowFlag(row, hasExpiresCol)
		}
		nameText, _ := row.At(nameCol).Text()
		cpath, okPath := row.At(pathCol).Text()
		if !okPath {
			cpath = "/"
		}
		expRaw, _ := row.At(expiresCol).Int()
		ssRaw, ssOK := row.At(sameSiteCol).Int()
		srcRaw, srcOK := row.At(sourceSchemeCol).Int()

		isBound := MayBeDeviceBound(domain, nameText)
		if !isBound {
			for _, bc := range boundCols {
				if rowFlag(row, bc) {
					isBound = true
					break
				}
			}
		}

		meta := CookieMeta{
			Key: CookieKey{
				Domain: domain,
				Name:   nameText,
				Path:   cpath,
			},
			HostOnly:     !strings.HasPrefix(hostKey, "."),
			Secure:       rowFlag(row, secureCol),
			HTTPOnly:     rowFlag(row, httpOnlyCol),
			SameSite:     chromiumSameSite(ssRaw, ssOK),
			Expires:      ChromiumExpiry(expRaw, hasExp),
			BoundHint:    isBound,
			SourceScheme: chromiumSourceScheme(srcRaw, srcOK),
		}

		c, okCookie := NewCookie(meta, plain.Bytes())
		plain.Zero()
		if okCookie {
			out.Cookies = append(out.Cookies, c)
		} else {
			out.Skipped++
		}
	}

	if out.Undecryptable > 0 && keys != nil {
		out.KeyringIssue = keys.Issue()
	}
	return out, nil
}

// KindsLabel formats cookie encryption counts in deterministic Kind order for doctor output.
func KindsLabel(kinds map[Kind]int, osKind OS) string {
	order := [...]Kind{KindPlain, KindV10, KindV11}
	var parts []string
	for _, k := range order {
		if n, ok := kinds[k]; ok {
			parts = append(parts, fmt.Sprintf("%s %d", k.Label(osKind), n))
		}
	}
	if len(parts) == 0 {
		return "no cookies"
	}
	return strings.Join(parts, ", ")
}
