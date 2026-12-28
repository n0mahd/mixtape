package crypto

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"filippo.io/edwards25519"
)

const (
	// PublicReleaseNamespace is the OpenSSH PROTOCOL.sshsig namespace required
	// for Mixtape public release binary manifests (SHA256SUMS.sig).
	PublicReleaseNamespace = "mixtape-release"

	// MaxPublicReleaseSigBytes caps the accepted armored SSHSIG signature size
	// so untrusted downloads cannot force unbounded allocations.
	MaxPublicReleaseSigBytes = 16 * 1024

	sshSigPEMType             = "SSH SIGNATURE"
	sshSigPEMBeginLine        = "-----BEGIN SSH SIGNATURE-----"
	sshSigMagic               = "SSHSIG"
	sshSigVersion      uint32 = 1
	sshKeyTypeEd25519         = "ssh-ed25519"
	sshHashAlgSHA512          = "sha512"
	sshHashAlgSHA256          = "sha256"

	publicReleaseHeaderPrefix = "# mixtape-release: "
	maxPublicReleaseTagLen    = 128
	maxSSHPubKeyBase64Len     = 256
)

// Public release signature verification sentinel errors.
var (
	// ErrReleaseSigInvalid indicates a malformed SSHSIG armor/blob, unsupported
	// algorithm/namespace/version, trailing bytes, size violation, or failed
	// strict Ed25519 signature verification.
	ErrReleaseSigInvalid = errors.New("public release signature is invalid")

	// ErrReleaseSigUntrustedKey indicates the signature's Ed25519 public key is
	// not present in the trusted public release key set.
	ErrReleaseSigUntrustedKey = errors.New("public release signature was made by an untrusted key")

	// ErrReleaseSigTagMismatch indicates the signed checksum manifest is missing
	// its Line 1 `# mixtape-release: <tag>` header or carries a different tag
	// than expected.
	ErrReleaseSigTagMismatch = errors.New("public release manifest tag mismatch")

	// ErrReleaseSigNoTrustedKeys indicates verification failed closed because no
	// trusted public release keys are configured.
	ErrReleaseSigNoTrustedKeys = errors.New("no trusted public release keys configured")

	// ErrReleaseSigExpiredKey indicates the signing key matched a trusted entry
	// whose NotAfterUnix expiration timestamp has passed.
	ErrReleaseSigExpiredKey = errors.New("public release signing key has expired")
)

// PublicReleaseKey describes a trusted offline Ed25519 key authorized to sign
// public Mixtape release manifests (SHA256SUMS.sig).
type PublicReleaseKey struct {
	// ID is a stable human-readable identifier returned upon verification
	// (for example "primary-2026" or "standby-2026").
	ID string
	// SSHPubKey is the optional OpenSSH public key line (`ssh-ed25519 AAAA...`).
	// When both SSHPubKey and PubKey are set they must match.
	SSHPubKey string
	// PubKey is the raw 32-byte Ed25519 public key.
	PubKey [Ed25519PublicKeyLen]byte
	// NotAfterUnix is an optional inclusive Unix expiration timestamp in seconds.
	// A zero value means the key does not expire automatically.
	NotAfterUnix int64
}

// PublicReleaseKeys holds Mixtape's embedded trusted offline public-release
// signing keys (primary and cold-backup Ed25519 keys).
//
// VerifyPublicRelease fails closed whenever a manifest signature is missing,
// malformed, expired, signed by an untrusted key, or bound to a different
// release tag.
var PublicReleaseKeys = []PublicReleaseKey{
	{
		ID:        "primary-2026",
		SSHPubKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILMmndox+/fMAG8SmLoqKFPq7qyUBqy8fsBgd5UL+27a",
		PubKey: [Ed25519PublicKeyLen]byte{
			0xb3, 0x26, 0x9d, 0xda, 0x31, 0xfb, 0xf7, 0xcc,
			0x00, 0x6f, 0x12, 0x98, 0xba, 0x2a, 0x28, 0x53,
			0xea, 0xee, 0xac, 0x94, 0x06, 0xac, 0xbc, 0x7e,
			0xc0, 0x60, 0x77, 0x95, 0x0b, 0xfb, 0x6e, 0xda,
		},
		NotAfterUnix: 0,
	},
	{
		ID:        "backup-2026",
		SSHPubKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMS6j/oKdOh6Fx5WmuTodg3tIfJKChyrQy4/xpDhKA+3",
		PubKey: [Ed25519PublicKeyLen]byte{
			0xc4, 0xba, 0x8f, 0xfa, 0x0a, 0x74, 0xe8, 0x7a,
			0x17, 0x1e, 0x56, 0x9a, 0xe4, 0xe8, 0x76, 0x0d,
			0xed, 0x21, 0xf2, 0x4a, 0x0a, 0x1c, 0xab, 0x43,
			0x2e, 0x3f, 0xc6, 0x90, 0xe1, 0x28, 0x0f, 0xb7,
		},
		NotAfterUnix: 0,
	},
}

type parsedSSHSig struct {
	pubKey    [Ed25519PublicKeyLen]byte
	namespace string
	hashAlg   string
	sig       [Ed25519SignatureLen]byte
}

// ParsePublicReleaseTag extracts and validates the release tag from Line 1 of a
// public release SHA256SUMS manifest (`# mixtape-release: <tag>`).
func ParsePublicReleaseTag(sumsBytes []byte) (string, error) {
	if len(sumsBytes) == 0 {
		return "", fmt.Errorf("%w: empty checksum manifest", ErrReleaseSigTagMismatch)
	}
	line1 := sumsBytes
	if idx := bytes.IndexByte(sumsBytes, '\n'); idx >= 0 {
		line1 = sumsBytes[:idx]
	}
	line1 = bytes.TrimSuffix(line1, []byte{'\r'})
	if !bytes.HasPrefix(line1, []byte(publicReleaseHeaderPrefix)) {
		return "", fmt.Errorf("%w: missing %q header on line 1", ErrReleaseSigTagMismatch, publicReleaseHeaderPrefix)
	}
	tagBytes := line1[len(publicReleaseHeaderPrefix):]
	if len(tagBytes) == 0 {
		return "", fmt.Errorf("%w: empty release tag", ErrReleaseSigTagMismatch)
	}
	if len(tagBytes) > maxPublicReleaseTagLen {
		return "", fmt.Errorf("%w: release tag exceeds maximum length", ErrReleaseSigTagMismatch)
	}
	for _, b := range tagBytes {
		if b < 0x21 || b > 0x7e {
			return "", fmt.Errorf("%w: release tag contains whitespace, control, or non-ASCII characters", ErrReleaseSigTagMismatch)
		}
	}
	return string(tagBytes), nil
}

// ParseSSHED25519PublicKey parses an OpenSSH Ed25519 public key line
// (`ssh-ed25519 AAAA... [comment]`) into its validated 32-byte raw key.
func ParseSSHED25519PublicKey(line string) ([Ed25519PublicKeyLen]byte, error) {
	var zero [Ed25519PublicKeyLen]byte
	trimmed := strings.Trim(line, " \t\r\n")
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return zero, fmt.Errorf("%w: invalid ssh-ed25519 public key line", ErrReleaseSigInvalid)
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return zero, fmt.Errorf("%w: incomplete ssh-ed25519 public key line", ErrReleaseSigInvalid)
	}
	if fields[0] != sshKeyTypeEd25519 {
		return zero, fmt.Errorf("%w: unsupported SSH key type %q", ErrReleaseSigInvalid, fields[0])
	}
	if len(fields[1]) > maxSSHPubKeyBase64Len {
		return zero, fmt.Errorf("%w: ssh-ed25519 public key exceeds maximum encoded length", ErrReleaseSigInvalid)
	}
	rawBlob, err := base64.StdEncoding.Strict().DecodeString(fields[1])
	if err != nil {
		return zero, fmt.Errorf("%w: invalid base64 in ssh-ed25519 public key: %w", ErrReleaseSigInvalid, err)
	}
	return parseSSHEd25519PublicKeyBlob(rawBlob)
}

// VerifyPublicRelease verifies sumsBytes against an OpenSSH PROTOCOL.sshsig v1
// Ed25519 signature (sigBytes) using Mixtape's embedded PublicReleaseKeys and
// the current wall-clock time. It fails closed with ErrReleaseSigNoTrustedKeys
// if PublicReleaseKeys is empty.
func VerifyPublicRelease(sumsBytes, sigBytes []byte, expectedTag string) (string, error) {
	return VerifyPublicReleaseWithKeys(sumsBytes, sigBytes, expectedTag, PublicReleaseKeys, time.Now())
}

// VerifyPublicReleaseWithKeys verifies sumsBytes against an OpenSSH
// PROTOCOL.sshsig v1 Ed25519 signature (sigBytes) using the caller-supplied
// trusted key set and timestamp. When expectedTag is non-empty, Line 1 of
// sumsBytes must match `# mixtape-release: <expectedTag>`.
func VerifyPublicReleaseWithKeys(sumsBytes, sigBytes []byte, expectedTag string, keys []PublicReleaseKey, now time.Time) (string, error) {
	if len(keys) == 0 {
		return "", ErrReleaseSigNoTrustedKeys
	}
	if len(sumsBytes) == 0 {
		return "", fmt.Errorf("%w: empty checksum manifest", ErrReleaseSigInvalid)
	}
	if len(sigBytes) == 0 || len(sigBytes) > MaxPublicReleaseSigBytes {
		return "", fmt.Errorf("%w: signature size out of bounds", ErrReleaseSigInvalid)
	}

	parsed, err := parseSSHSig(sigBytes)
	if err != nil {
		return "", err
	}

	var (
		hasValidMatch       bool
		matchedValid        PublicReleaseKey
		matchedValidBytes   [Ed25519PublicKeyLen]byte
		hasExpiredMatch     bool
		matchedExpired      PublicReleaseKey
		matchedExpiredBytes [Ed25519PublicKeyLen]byte
	)

	nowUnix := now.Unix()
	for _, k := range keys {
		keyBytes, resolveErr := resolvePublicReleaseKey(k)
		if resolveErr != nil {
			return "", resolveErr
		}
		if subtle.ConstantTimeCompare(parsed.pubKey[:], keyBytes[:]) != 1 {
			continue
		}
		expired := k.NotAfterUnix > 0 && nowUnix > k.NotAfterUnix
		if !expired {
			if !hasValidMatch {
				matchedValid = k
				matchedValidBytes = keyBytes
				hasValidMatch = true
			}
		} else if !hasExpiredMatch {
			matchedExpired = k
			matchedExpiredBytes = keyBytes
			hasExpiredMatch = true
		}
	}

	if !hasValidMatch && !hasExpiredMatch {
		return "", ErrReleaseSigUntrustedKey
	}

	verifyKeyBytes := matchedValidBytes
	if !hasValidMatch {
		verifyKeyBytes = matchedExpiredBytes
	}

	payload, err := buildSSHSIGPayload(parsed.namespace, parsed.hashAlg, sumsBytes)
	if err != nil {
		return "", err
	}
	if !VerifyEd25519Strict(verifyKeyBytes[:], payload, parsed.sig[:]) {
		return "", fmt.Errorf("%w: Ed25519 signature verification failed", ErrReleaseSigInvalid)
	}

	if !hasValidMatch {
		return "", fmt.Errorf("%w: key %q expired at %d", ErrReleaseSigExpiredKey, matchedExpired.ID, matchedExpired.NotAfterUnix)
	}

	if expectedTag != "" {
		gotTag, tagErr := ParsePublicReleaseTag(sumsBytes)
		if tagErr != nil {
			return "", tagErr
		}
		if gotTag != expectedTag {
			return "", fmt.Errorf("%w: manifest tag %q does not match expected %q", ErrReleaseSigTagMismatch, gotTag, expectedTag)
		}
	}

	return matchedValid.ID, nil
}

func resolvePublicReleaseKey(k PublicReleaseKey) ([Ed25519PublicKeyLen]byte, error) {
	var zero [Ed25519PublicKeyLen]byte
	hasRaw := subtle.ConstantTimeCompare(k.PubKey[:], zero[:]) != 1
	if k.SSHPubKey != "" {
		parsed, err := ParseSSHED25519PublicKey(k.SSHPubKey)
		if err != nil {
			return zero, err
		}
		if hasRaw && subtle.ConstantTimeCompare(k.PubKey[:], parsed[:]) != 1 {
			return zero, fmt.Errorf("%w: trusted key %q SSHPubKey does not match PubKey", ErrReleaseSigInvalid, k.ID)
		}
		return parsed, nil
	}
	if !hasRaw {
		return zero, fmt.Errorf("%w: trusted key %q has empty public key", ErrReleaseSigInvalid, k.ID)
	}
	if err := validateEd25519PublicKeyStrict(k.PubKey[:]); err != nil {
		return zero, fmt.Errorf("%w: trusted key %q: %w", ErrReleaseSigInvalid, k.ID, err)
	}
	return k.PubKey, nil
}

func parseSSHSig(sigBytes []byte) (parsedSSHSig, error) {
	var out parsedSSHSig

	trimmed := bytes.TrimLeft(sigBytes, " \t\r\n")
	if len(trimmed) == 0 {
		return out, fmt.Errorf("%w: empty signature", ErrReleaseSigInvalid)
	}
	firstLineEnd := bytes.IndexByte(trimmed, '\n')
	if firstLineEnd < 0 {
		return out, fmt.Errorf("%w: truncated PEM block", ErrReleaseSigInvalid)
	}
	firstLine := bytes.TrimSuffix(trimmed[:firstLineEnd], []byte{'\r'})
	if !bytes.Equal(firstLine, []byte(sshSigPEMBeginLine)) {
		return out, fmt.Errorf("%w: unexpected PEM header", ErrReleaseSigInvalid)
	}
	if bytes.Count(trimmed, []byte("-----BEGIN ")) != 1 || bytes.Count(trimmed, []byte("-----END ")) != 1 {
		return out, fmt.Errorf("%w: expected exactly one PEM block", ErrReleaseSigInvalid)
	}

	block, rest := pem.Decode(trimmed)
	if block == nil {
		return out, fmt.Errorf("%w: invalid PEM encoding", ErrReleaseSigInvalid)
	}
	if block.Type != sshSigPEMType {
		return out, fmt.Errorf("%w: unexpected PEM type %q", ErrReleaseSigInvalid, block.Type)
	}
	if len(block.Headers) != 0 {
		return out, fmt.Errorf("%w: unexpected PEM headers", ErrReleaseSigInvalid)
	}
	if len(bytes.Trim(rest, " \t\r\n")) != 0 {
		return out, fmt.Errorf("%w: trailing data outside PEM block", ErrReleaseSigInvalid)
	}

	rem := block.Bytes
	if len(rem) < len(sshSigMagic) || !bytes.Equal(rem[:len(sshSigMagic)], []byte(sshSigMagic)) {
		return out, fmt.Errorf("%w: invalid SSHSIG magic", ErrReleaseSigInvalid)
	}
	rem = rem[len(sshSigMagic):]

	version, rem, err := readSSHUint32(rem)
	if err != nil {
		return out, err
	}
	if version != sshSigVersion {
		return out, fmt.Errorf("%w: unsupported SSHSIG version %d", ErrReleaseSigInvalid, version)
	}

	pubBlob, rem, err := readSSHString(rem)
	if err != nil {
		return out, err
	}
	pubKey, err := parseSSHEd25519PublicKeyBlob(pubBlob)
	if err != nil {
		return out, err
	}

	namespaceBytes, rem, err := readSSHString(rem)
	if err != nil {
		return out, err
	}
	if string(namespaceBytes) != PublicReleaseNamespace {
		return out, fmt.Errorf("%w: unexpected namespace %q", ErrReleaseSigInvalid, string(namespaceBytes))
	}

	reserved, rem, err := readSSHString(rem)
	if err != nil {
		return out, err
	}
	if len(reserved) != 0 {
		return out, fmt.Errorf("%w: non-empty reserved field", ErrReleaseSigInvalid)
	}

	hashAlgBytes, rem, err := readSSHString(rem)
	if err != nil {
		return out, err
	}
	hashAlg := string(hashAlgBytes)
	if hashAlg != sshHashAlgSHA512 && hashAlg != sshHashAlgSHA256 {
		return out, fmt.Errorf("%w: unsupported hash algorithm %q", ErrReleaseSigInvalid, hashAlg)
	}

	sigBlob, rem, err := readSSHString(rem)
	if err != nil {
		return out, err
	}
	if len(rem) != 0 {
		return out, fmt.Errorf("%w: trailing bytes after SSHSIG signature field", ErrReleaseSigInvalid)
	}

	sig64, err := parseSSHEd25519SignatureBlob(sigBlob)
	if err != nil {
		return out, err
	}

	out.pubKey = pubKey
	out.namespace = string(namespaceBytes)
	out.hashAlg = hashAlg
	out.sig = sig64
	return out, nil
}

func parseSSHEd25519PublicKeyBlob(blob []byte) ([Ed25519PublicKeyLen]byte, error) {
	var out [Ed25519PublicKeyLen]byte
	keyType, rem, err := readSSHString(blob)
	if err != nil {
		return out, err
	}
	if string(keyType) != sshKeyTypeEd25519 {
		return out, fmt.Errorf("%w: unsupported SSH public key algorithm %q", ErrReleaseSigInvalid, string(keyType))
	}
	rawPub, rem, err := readSSHString(rem)
	if err != nil {
		return out, err
	}
	if len(rem) != 0 {
		return out, fmt.Errorf("%w: trailing bytes inside SSH public key blob", ErrReleaseSigInvalid)
	}
	if err := validateEd25519PublicKeyStrict(rawPub); err != nil {
		return out, fmt.Errorf("%w: %w", ErrReleaseSigInvalid, err)
	}
	copy(out[:], rawPub)
	return out, nil
}

func parseSSHEd25519SignatureBlob(blob []byte) ([Ed25519SignatureLen]byte, error) {
	var out [Ed25519SignatureLen]byte
	sigType, rem, err := readSSHString(blob)
	if err != nil {
		return out, err
	}
	if string(sigType) != sshKeyTypeEd25519 {
		return out, fmt.Errorf("%w: unsupported SSH signature algorithm %q", ErrReleaseSigInvalid, string(sigType))
	}
	rawSig, rem, err := readSSHString(rem)
	if err != nil {
		return out, err
	}
	if len(rem) != 0 {
		return out, fmt.Errorf("%w: trailing bytes inside SSH signature blob", ErrReleaseSigInvalid)
	}
	if len(rawSig) != Ed25519SignatureLen {
		return out, fmt.Errorf("%w: invalid Ed25519 signature length %d", ErrReleaseSigInvalid, len(rawSig))
	}
	copy(out[:], rawSig)
	return out, nil
}

func validateEd25519PublicKeyStrict(pub []byte) error {
	if len(pub) != Ed25519PublicKeyLen {
		return errors.New("invalid Ed25519 public key length")
	}
	pointA, err := new(edwards25519.Point).SetBytes(pub)
	if err != nil {
		return errors.New("invalid Ed25519 public key point")
	}
	if !bytes.Equal(pointA.Bytes(), pub) {
		return errors.New("non-canonical Ed25519 public key encoding")
	}
	identity := edwards25519.NewIdentityPoint()
	if new(edwards25519.Point).MultByCofactor(pointA).Equal(identity) == 1 {
		return errors.New("small-order Ed25519 public key")
	}
	return nil
}

func buildSSHSIGPayload(namespace, hashAlg string, message []byte) ([]byte, error) {
	var digest []byte
	switch hashAlg {
	case sshHashAlgSHA512:
		sum := sha512.Sum512(message)
		digest = sum[:]
	case sshHashAlgSHA256:
		sum := sha256.Sum256(message)
		digest = sum[:]
	default:
		return nil, fmt.Errorf("%w: unsupported hash algorithm %q", ErrReleaseSigInvalid, hashAlg)
	}

	totalLen := len(sshSigMagic) + (4 + len(namespace)) + 4 + (4 + len(hashAlg)) + (4 + len(digest))
	buf := make([]byte, 0, totalLen)
	buf = append(buf, sshSigMagic...)
	var err error
	buf, err = appendSSHString(buf, []byte(namespace))
	if err != nil {
		return nil, err
	}
	buf, err = appendSSHString(buf, nil)
	if err != nil {
		return nil, err
	}
	buf, err = appendSSHString(buf, []byte(hashAlg))
	if err != nil {
		return nil, err
	}
	buf, err = appendSSHString(buf, digest)
	if err != nil {
		return nil, err
	}
	return buf, nil
}

func readSSHUint32(b []byte) (uint32, []byte, error) {
	if len(b) < 4 {
		return 0, nil, fmt.Errorf("%w: truncated uint32", ErrReleaseSigInvalid)
	}
	return binary.BigEndian.Uint32(b[:4]), b[4:], nil
}

func readSSHString(b []byte) ([]byte, []byte, error) {
	n, rest, err := readSSHUint32(b)
	if err != nil {
		return nil, nil, err
	}
	if uint64(n) > uint64(len(rest)) {
		return nil, nil, fmt.Errorf("%w: truncated SSH string", ErrReleaseSigInvalid)
	}
	return rest[:n], rest[n:], nil
}

func appendSSHString(dst, data []byte) ([]byte, error) {
	n := len(data)
	if n < 0 || n > math.MaxUint32 {
		return nil, fmt.Errorf("%w: SSH string too large", ErrReleaseSigInvalid)
	}
	dst = binary.BigEndian.AppendUint32(dst, uint32(n))
	dst = append(dst, data...)
	return dst, nil
}
