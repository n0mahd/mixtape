package crypto

import (
	"bytes"
	"crypto/sha512"
	"errors"

	"filippo.io/edwards25519"
)

const (
	// Ed25519PublicKeyLen is the raw byte length of an Ed25519 public key.
	Ed25519PublicKeyLen = 32
	// Ed25519SignatureLen is the raw byte length of an Ed25519 signature.
	Ed25519SignatureLen = 64
)

// ValidateEd25519PublicKey checks that pub is a valid 32-byte compressed
// Ed25519 point.
func ValidateEd25519PublicKey(pub []byte) error {
	if len(pub) != Ed25519PublicKeyLen {
		return errors.New("invalid Ed25519 public key length")
	}
	if _, err := new(edwards25519.Point).SetBytes(pub); err != nil {
		return errors.New("invalid Ed25519 public key point")
	}
	return nil
}

// VerifyEd25519Strict verifies an Ed25519 signature with strict parity against
// Rust's ed25519_dalek::VerifyingKey::verify_strict:
//   - rejects wrong lengths
//   - rejects non-canonical point encodings for both public key A and R
//   - rejects small-order public keys A (8*A == identity)
//   - rejects small-order signature commitments R (8*R == identity)
//   - rejects non-canonical scalars S >= L
//   - checks the un-cofactored equation [S]B - [k]A == R
func VerifyEd25519Strict(pub, msg, sig []byte) bool {
	if len(pub) != Ed25519PublicKeyLen || len(sig) != Ed25519SignatureLen {
		return false
	}

	identity := edwards25519.NewIdentityPoint()

	pointA, err := new(edwards25519.Point).SetBytes(pub)
	if err != nil {
		return false
	}
	if !bytes.Equal(pointA.Bytes(), pub) {
		return false
	}
	if new(edwards25519.Point).MultByCofactor(pointA).Equal(identity) == 1 {
		return false
	}

	rawR := sig[:32]
	rawS := sig[32:]

	pointR, err := new(edwards25519.Point).SetBytes(rawR)
	if err != nil {
		return false
	}
	if !bytes.Equal(pointR.Bytes(), rawR) {
		return false
	}
	if new(edwards25519.Point).MultByCofactor(pointR).Equal(identity) == 1 {
		return false
	}

	scalarS, err := new(edwards25519.Scalar).SetCanonicalBytes(rawS)
	if err != nil {
		return false
	}

	h := sha512.New()
	_, _ = h.Write(rawR)
	_, _ = h.Write(pub)
	_, _ = h.Write(msg)
	var digest [64]byte
	h.Sum(digest[:0])

	scalarK, err := new(edwards25519.Scalar).SetUniformBytes(digest[:])
	if err != nil {
		return false
	}

	negA := new(edwards25519.Point).Negate(pointA)
	checkR := new(edwards25519.Point).VarTimeDoubleScalarBaseMult(scalarK, negA, scalarS)
	return checkR.Equal(pointR) == 1
}
