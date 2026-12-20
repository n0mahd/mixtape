package crypto

import (
	"bytes"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// T3OverlaySeedLen is the raw ML-DSA-44 seed length in bytes.
	T3OverlaySeedLen = 32
	// T3OverlayVerifyingKeyLen is the raw FIPS 204 ML-DSA-44 verifying key length.
	T3OverlayVerifyingKeyLen = 1312
	// T3OverlaySPKIDerLen is the RFC 9881 DER SubjectPublicKeyInfo length (22 + 1312).
	T3OverlaySPKIDerLen = 1334
	// T3OverlaySignatureLen is the raw FIPS 204 ML-DSA-44 signature length.
	T3OverlaySignatureLen = 2420
	// T3OverlayProofVersion is the leading domain tag in T3 Code proof payloads.
	T3OverlayProofVersion = "t3code-frontend-v1"
)

// T3OverlaySPKIPrefix is the 22-byte RFC 9881 DER SubjectPublicKeyInfo prefix
// for id-ml-dsa-44 (OID 2.16.840.1.101.3.4.3.17).
var T3OverlaySPKIPrefix = [22]byte{
	0x30, 0x82, 0x05, 0x32,
	0x30, 0x0b,
	0x06, 0x09, 0x60, 0x86, 0x48, 0x01, 0x65, 0x03, 0x04, 0x03, 0x11,
	0x03, 0x82, 0x05, 0x21, 0x00,
}

// T3OverlaySigner holds an ML-DSA-44 signing keypair for the T3 Code desktop
// frontend overlay protocol (pure FIPS 204 ML-DSA-44 with empty context "").
type T3OverlaySigner struct {
	seed       *SecretBytes
	priv       *mldsa.PrivateKey
	spkiDER    []byte
	pubB64URL  string
	fingerprnt string
}

// GenerateT3OverlaySigner creates a fresh random ML-DSA-44 overlay identity.
func GenerateT3OverlaySigner() (*T3OverlaySigner, error) {
	seed := make([]byte, T3OverlaySeedLen)
	defer clear(seed)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return nil, fmt.Errorf("generate ML-DSA-44 seed: %w", err)
	}
	return NewT3OverlaySignerFromSeed(seed)
}

// NewT3OverlaySignerFromSeed derives a T3OverlaySigner from a 32-byte ML-DSA-44 seed.
func NewT3OverlaySignerFromSeed(seed []byte) (*T3OverlaySigner, error) {
	if len(seed) != T3OverlaySeedLen {
		return nil, fmt.Errorf("expected %d-byte ML-DSA-44 seed, got %d", T3OverlaySeedLen, len(seed))
	}
	priv, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
	if err != nil {
		return nil, fmt.Errorf("derive ML-DSA-44 key: %w", err)
	}
	spki, err := EncodeMLDSA44SPKIDER(priv.PublicKey().Bytes())
	if err != nil {
		return nil, err
	}
	pubB64URL := EncodeBase64URL(spki)
	return &T3OverlaySigner{
		seed:       NewSecretBytes(seed),
		priv:       priv,
		spkiDER:    spki,
		pubB64URL:  pubB64URL,
		fingerprnt: T3OverlayFingerprint(pubB64URL),
	}, nil
}

// PublicKeySPKIDER returns a copy of the 1334-byte RFC 9881 DER SPKI.
func (s *T3OverlaySigner) PublicKeySPKIDER() []byte {
	out := make([]byte, len(s.spkiDER))
	copy(out, s.spkiDER)
	return out
}

// PublicKeyB64URL returns the unpadded base64url DER SPKI (x-t3code-frontend-key).
func (s *T3OverlaySigner) PublicKeyB64URL() string {
	return s.pubB64URL
}

// Fingerprint returns the 24-hex grouped fingerprint displayed by T3 Desktop.
func (s *T3OverlaySigner) Fingerprint() string {
	return s.fingerprnt
}

// Sign signs payload with hedged FIPS 204 ML-DSA-44 (empty context) and returns
// unpadded base64url.
func (s *T3OverlaySigner) Sign(payload []byte) (string, error) {
	if s == nil || s.priv == nil {
		return "", errors.New("T3 overlay signer is zeroed or uninitialized")
	}
	sig, err := s.priv.Sign(nil, payload, &mldsa.Options{Context: ""})
	if err != nil {
		return "", fmt.Errorf("ML-DSA-44 sign: %w", err)
	}
	return EncodeBase64URL(sig), nil
}

// SignDeterministic signs payload with deterministic FIPS 204 ML-DSA-44
// (empty context) and returns unpadded base64url, matching Rust byte-for-byte.
func (s *T3OverlaySigner) SignDeterministic(payload []byte) (string, error) {
	if s == nil || s.priv == nil {
		return "", errors.New("T3 overlay signer is zeroed or uninitialized")
	}
	sig, err := s.priv.SignDeterministic(payload, &mldsa.Options{Context: ""})
	if err != nil {
		return "", fmt.Errorf("ML-DSA-44 deterministic sign: %w", err)
	}
	return EncodeBase64URL(sig), nil
}

// Zero clears secret seed material from memory.
func (s *T3OverlaySigner) Zero() {
	if s == nil {
		return
	}
	s.seed.Zero()
	s.priv = nil
}

// EncodeMLDSA44SPKIDER wraps a 1312-byte raw ML-DSA-44 verifying key in its
// 1334-byte RFC 9881 DER SubjectPublicKeyInfo envelope.
func EncodeMLDSA44SPKIDER(rawKey []byte) ([]byte, error) {
	if len(rawKey) != T3OverlayVerifyingKeyLen {
		return nil, fmt.Errorf("expected %d-byte ML-DSA-44 public key, got %d", T3OverlayVerifyingKeyLen, len(rawKey))
	}
	out := make([]byte, T3OverlaySPKIDerLen)
	copy(out[:len(T3OverlaySPKIPrefix)], T3OverlaySPKIPrefix[:])
	copy(out[len(T3OverlaySPKIPrefix):], rawKey)
	return out, nil
}

// DecodeMLDSA44SPKIB64URL decodes a strictly unpadded base64url RFC 9881 DER
// SPKI into an *mldsa.PublicKey, rejecting wrong lengths or prefixes.
func DecodeMLDSA44SPKIB64URL(publicKeyB64URL string) (*mldsa.PublicKey, error) {
	der, err := DecodeBase64URLStrict(publicKeyB64URL)
	if err != nil {
		return nil, errors.New("invalid base64url ML-DSA-44 SPKI")
	}
	if len(der) != T3OverlaySPKIDerLen || !bytes.Equal(der[:len(T3OverlaySPKIPrefix)], T3OverlaySPKIPrefix[:]) {
		return nil, errors.New("not a valid ML-DSA-44 SPKI public key")
	}
	pk, err := mldsa.NewPublicKey(mldsa.MLDSA44(), der[len(T3OverlaySPKIPrefix):])
	if err != nil {
		return nil, fmt.Errorf("parse ML-DSA-44 public key: %w", err)
	}
	return pk, nil
}

// T3OverlayFingerprint computes the 24-hex grouped fingerprint
// ("xxxx xxxx xxxx xxxx xxxx xxxx") from SHA-256(publicKeyB64URL).
func T3OverlayFingerprint(publicKeyB64URL string) string {
	sum := sha256.Sum256([]byte(publicKeyB64URL))
	prefix := hex.EncodeToString(sum[:12]) // 24 lowercase hex chars
	var b strings.Builder
	b.Grow(29)
	for i := 0; i < len(prefix); i += 4 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(prefix[i : i+4])
	}
	return b.String()
}

// T3HandshakeProofPayload builds the canonical JSON array payload for the
// /@t3code/desktop-frontend handshake proof (SetEscapeHTML(false)).
func T3HandshakeProofPayload(challenge, instance string) ([]byte, error) {
	arr := []any{
		T3OverlayProofVersion,
		challenge,
		instance,
		nil,
		nil,
		nil,
		nil,
	}
	return MarshalCanonicalJSON(arr)
}

// T3ResponseProofPayload builds the canonical JSON array payload for a signed
// proxied response proof (SetEscapeHTML(false) so `&` in URLs is unescaped).
func T3ResponseProofPayload(challenge, instance, url string, status uint16, contentType, bodySHA256Hex string) ([]byte, error) {
	arr := []any{
		T3OverlayProofVersion,
		challenge,
		instance,
		url,
		status,
		contentType,
		bodySHA256Hex,
	}
	return MarshalCanonicalJSON(arr)
}

// SHA256Hex returns the lowercase 64-character hex SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ValidT3Challenge reports whether challenge matches T3 Code's 32 lowercase
// hex character challenge format.
func ValidT3Challenge(challenge string) bool {
	return isLowerHex(challenge, 32)
}

// VerifyT3OverlayProof verifies a strictly unpadded base64url ML-DSA-44
// signature (empty FIPS 204 context) against a base64url DER SPKI public key.
func VerifyT3OverlayProof(publicKeyB64URL string, payload []byte, signatureB64URL string) bool {
	pk, err := DecodeMLDSA44SPKIB64URL(publicKeyB64URL)
	if err != nil {
		return false
	}
	sig, err := DecodeBase64URLStrict(signatureB64URL)
	if err != nil || len(sig) != T3OverlaySignatureLen {
		return false
	}
	return mldsa.Verify(pk, payload, sig, &mldsa.Options{Context: ""}) == nil
}
