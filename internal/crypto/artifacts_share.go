package crypto

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	// ArtifactPBKDF2ProductionRounds is the PBKDF2-HMAC-SHA256 iteration count
	// used for new share link passwords (OWASP 2023).
	ArtifactPBKDF2ProductionRounds uint32 = 600_000

	// ArtifactGrantSecs is the lifetime of an unlock or preview grant (12 hours).
	ArtifactGrantSecs uint64 = 12 * 3600

	artifactSaltLen      = 16
	artifactHashLen      = 32
	artifactTokenRawLen  = 32
	artifactTokenTextLen = 43
	artifactGrantRawLen  = 40 // 8-byte expiry + 32-byte HMAC-SHA256
)

// ArtifactPasswordHash stores a PBKDF2-HMAC-SHA256 password hash matching
// crates/mixtape-core/src/artifacts/mod.rs (hex salt and hash in JSON).
type ArtifactPasswordHash struct {
	Salt  [artifactSaltLen]byte
	Iters uint32
	Hash  [artifactHashLen]byte
}

type rawArtifactPasswordHash struct {
	Salt  string `json:"salt"`
	Iters uint32 `json:"iters"`
	Hash  string `json:"hash"`
}

// MarshalJSON encodes Salt and Hash as lowercase hex strings matching Rust.
func (h ArtifactPasswordHash) MarshalJSON() ([]byte, error) {
	return json.Marshal(rawArtifactPasswordHash{
		Salt:  hex.EncodeToString(h.Salt[:]),
		Iters: h.Iters,
		Hash:  hex.EncodeToString(h.Hash[:]),
	})
}

// UnmarshalJSON decodes hex Salt (16 bytes) and Hash (32 bytes) matching Rust.
func (h *ArtifactPasswordHash) UnmarshalJSON(data []byte) error {
	var raw rawArtifactPasswordHash
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	saltBytes, err := hex.DecodeString(raw.Salt)
	if err != nil || len(saltBytes) != artifactSaltLen {
		return errors.New("invalid password salt hex")
	}
	hashBytes, err := hex.DecodeString(raw.Hash)
	if err != nil || len(hashBytes) != artifactHashLen {
		return errors.New("invalid password hash hex")
	}
	copy(h.Salt[:], saltBytes)
	h.Iters = raw.Iters
	copy(h.Hash[:], hashBytes)
	return nil
}

// HashArtifactPassword hashes password with PBKDF2-HMAC-SHA256 and a random
// 16-byte salt using rounds iterations (defaults to ArtifactPBKDF2ProductionRounds
// when rounds == 0).
func HashArtifactPassword(password string, rounds uint32) (ArtifactPasswordHash, error) {
	if rounds == 0 {
		rounds = ArtifactPBKDF2ProductionRounds
	}
	var salt [artifactSaltLen]byte
	if _, err := io.ReadFull(rand.Reader, salt[:]); err != nil {
		return ArtifactPasswordHash{}, fmt.Errorf("generate PBKDF2 salt: %w", err)
	}
	return HashArtifactPasswordWithSalt(password, salt, rounds)
}

// HashArtifactPasswordWithSalt deterministically computes PBKDF2-HMAC-SHA256
// with an explicit 16-byte salt and iteration count.
func HashArtifactPasswordWithSalt(password string, salt [artifactSaltLen]byte, rounds uint32) (ArtifactPasswordHash, error) {
	iters := max(rounds, 1)
	derived, err := pbkdf2.Key(sha256.New, password, salt[:], int(iters), artifactHashLen)
	if err != nil {
		return ArtifactPasswordHash{}, fmt.Errorf("pbkdf2 derive: %w", err)
	}
	defer clear(derived)
	var out ArtifactPasswordHash
	out.Salt = salt
	out.Iters = iters
	copy(out.Hash[:], derived)
	return out, nil
}

// VerifyArtifactPassword verifies password against h in constant time.
func VerifyArtifactPassword(password string, h ArtifactPasswordHash) bool {
	iters := max(h.Iters, 1)
	derived, err := pbkdf2.Key(sha256.New, password, h.Salt[:], int(iters), artifactHashLen)
	if err != nil {
		return false
	}
	defer clear(derived)
	return subtle.ConstantTimeCompare(derived, h.Hash[:]) == 1
}

// NewArtifactShareToken generates a random 32-byte share token, returning its
// unpadded base64url representation and SHA-256 digest.
func NewArtifactShareToken() (token string, digest [32]byte, err error) {
	raw := make([]byte, artifactTokenRawLen)
	defer clear(raw)
	if _, err = io.ReadFull(rand.Reader, raw); err != nil {
		return "", [32]byte{}, fmt.Errorf("generate share token: %w", err)
	}
	token = EncodeBase64URL(raw)
	return token, ArtifactTokenHash(token), nil
}

// ArtifactTokenHash computes SHA-256 of the base64url share token string.
func ArtifactTokenHash(token string) [32]byte {
	return sha256.Sum256([]byte(token))
}

// ValidArtifactTokenShape reports whether t is a syntactically valid 43-char
// base64url share token.
func ValidArtifactTokenShape(t string) bool {
	if len(t) != artifactTokenTextLen {
		return false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// ArtifactUnlockMACInput builds the exact bytes signed by an unlock grant:
// linkID || 0x00 || be64(expiry) || be32(pwEpoch).
func ArtifactUnlockMACInput(linkID string, expiry uint64, pwEpoch uint32) []byte {
	buf := make([]byte, 0, len(linkID)+1+8+4)
	buf = append(buf, linkID...)
	buf = append(buf, 0)
	buf = binary.BigEndian.AppendUint64(buf, expiry)
	buf = binary.BigEndian.AppendUint32(buf, pwEpoch)
	return buf
}

// ArtifactUnlockMAC computes HMAC-SHA256(grantKey, linkID || 0 || be64(expiry) || be32(pwEpoch)).
func ArtifactUnlockMAC(grantKey [32]byte, linkID string, expiry uint64, pwEpoch uint32) [32]byte {
	return artifactHMAC(grantKey, ArtifactUnlockMACInput(linkID, expiry, pwEpoch))
}

// MakeArtifactUnlockGrant mints a 12-hour base64url unlock grant for (linkID, pwEpoch).
func MakeArtifactUnlockGrant(grantKey [32]byte, linkID string, pwEpoch uint32, now uint64) string {
	expiry := now + ArtifactGrantSecs
	mac := ArtifactUnlockMAC(grantKey, linkID, expiry, pwEpoch)
	return encodeArtifactGrant(expiry, mac)
}

// CheckArtifactUnlockGrant verifies an unlock grant in constant time, enforcing
// expiry > now, expiry <= now + ArtifactGrantSecs, and matching linkID & pwEpoch.
func CheckArtifactUnlockGrant(grantKey [32]byte, linkID string, pwEpoch uint32, grant string, now uint64) bool {
	return verifyArtifactGrant(grant, now, func(expiry uint64) [32]byte {
		return ArtifactUnlockMAC(grantKey, linkID, expiry, pwEpoch)
	})
}

// ArtifactPreviewMACInput builds the exact bytes signed by a preview grant:
// "preview:" || site || 0x00 || be64(expiry).
func ArtifactPreviewMACInput(site string, expiry uint64) []byte {
	const prefix = "preview:"
	buf := make([]byte, 0, len(prefix)+len(site)+1+8)
	buf = append(buf, prefix...)
	buf = append(buf, site...)
	buf = append(buf, 0)
	buf = binary.BigEndian.AppendUint64(buf, expiry)
	return buf
}

// ArtifactPreviewMAC computes HMAC-SHA256(grantKey, "preview:" || site || 0 || be64(expiry)).
func ArtifactPreviewMAC(grantKey [32]byte, site string, expiry uint64) [32]byte {
	return artifactHMAC(grantKey, ArtifactPreviewMACInput(site, expiry))
}

// MakeArtifactPreviewGrant mints a 12-hour base64url preview grant for site.
func MakeArtifactPreviewGrant(grantKey [32]byte, site string, now uint64) string {
	expiry := now + ArtifactGrantSecs
	mac := ArtifactPreviewMAC(grantKey, site, expiry)
	return encodeArtifactGrant(expiry, mac)
}

// CheckArtifactPreviewGrant verifies a preview grant in constant time for site.
func CheckArtifactPreviewGrant(grantKey [32]byte, site, grant string, now uint64) bool {
	return verifyArtifactGrant(grant, now, func(expiry uint64) [32]byte {
		return ArtifactPreviewMAC(grantKey, site, expiry)
	})
}

func artifactHMAC(key [32]byte, input []byte) [32]byte {
	m := hmac.New(sha256.New, key[:])
	_, _ = m.Write(input)
	var out [32]byte
	m.Sum(out[:0])
	return out
}

func encodeArtifactGrant(expiry uint64, mac [32]byte) string {
	var raw [artifactGrantRawLen]byte
	binary.BigEndian.PutUint64(raw[:8], expiry)
	copy(raw[8:], mac[:])
	return EncodeBase64URL(raw[:])
}

func verifyArtifactGrant(grant string, now uint64, computeMAC func(expiry uint64) [32]byte) bool {
	raw, err := DecodeBase64URLStrict(grant)
	if err != nil || len(raw) != artifactGrantRawLen {
		return false
	}
	expiry := binary.BigEndian.Uint64(raw[:8])
	if expiry <= now || expiry > now+ArtifactGrantSecs {
		return false
	}
	want := computeMAC(expiry)
	return subtle.ConstantTimeCompare(raw[8:], want[:]) == 1
}
