package crypto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"errors"
	"fmt"
	"math"

	"github.com/fxamacker/cbor/v2"
)

// KeyAlg identifies a Mixtape owner or delegate signature algorithm.
type KeyAlg string

const (
	// KeyAlgES256 is ECDSA over P-256 with SHA-256 (COSE alg -7).
	KeyAlgES256 KeyAlg = "es256"
	// KeyAlgEdDSA is Ed25519 (COSE alg -8).
	KeyAlgEdDSA KeyAlg = "eddsa"
	// KeyAlgEd25519MLDSA87 is hybrid classical Ed25519 + post-quantum FIPS 204 ML-DSA-87.
	KeyAlgEd25519MLDSA87 KeyAlg = "ed25519+ml-dsa-87"
)

// ParseKeyAlg maps a wire algorithm name to a known KeyAlg.
func ParseKeyAlg(name string) (KeyAlg, bool) {
	switch name {
	case string(KeyAlgES256):
		return KeyAlgES256, true
	case string(KeyAlgEdDSA):
		return KeyAlgEdDSA, true
	case string(KeyAlgEd25519MLDSA87):
		return KeyAlgEd25519MLDSA87, true
	default:
		return "", false
	}
}

const (
	coseLabelKty int64 = 1
	coseLabelAlg int64 = 3
	coseLabelCrv int64 = -1
	coseLabelX   int64 = -2
	coseLabelY   int64 = -3

	coseKtyOKP int64 = 1
	coseKtyEC2 int64 = 2

	coseAlgES256 int64 = -7
	coseAlgEdDSA int64 = -8

	coseCrvP256    int64 = 1
	coseCrvEd25519 int64 = 6
)

// strictCBORDecMode rejects duplicate map keys (RFC 8949) and decodes integers
// as signed int64 when in range.
var strictCBORDecMode = mustStrictCBORDecMode()

func mustStrictCBORDecMode() cbor.DecMode {
	mode, err := cbor.DecOptions{
		DupMapKey: cbor.DupMapKeyEnforcedAPF,
		IntDec:    cbor.IntDecConvertNone,
	}.DecMode()
	if err != nil {
		panic(fmt.Sprintf("init strict CBOR dec mode: %v", err))
	}
	return mode
}

// ParseCOSEKey strictly parses a CBOR COSE_Key (RFC 8152) into Mixtape's raw
// public key format, matching crates/mixtape-verify/src/lib.rs:
//   - rejects duplicate map keys and any trailing bytes
//   - accepts ES256 (kty=2, alg=-7, crv=1) returning 65-byte uncompressed SEC1 (0x04 || x || y)
//   - accepts EdDSA / Ed25519 (kty=1, alg=-8, crv=6) returning 32-byte raw key
//   - validates the decoded curve point before returning
func ParseCOSEKey(raw []byte) (KeyAlg, []byte, error) {
	if len(raw) == 0 {
		return "", nil, fmt.Errorf("%w: COSE key", ErrMalformed)
	}

	var decoded any
	rest, err := strictCBORDecMode.UnmarshalFirst(raw, &decoded)
	if err != nil || len(rest) != 0 {
		return "", nil, fmt.Errorf("%w: COSE key", ErrMalformed)
	}

	m, ok := decoded.(map[any]any)
	if !ok {
		return "", nil, fmt.Errorf("%w: COSE key", ErrMalformed)
	}

	intFields := make(map[int64]any, len(m))
	for k, v := range m {
		label, isInt := cborToInt64(k)
		if !isInt {
			// Text labels are not used by the fields read here (matches mixtape-verify).
			continue
		}
		if _, dup := intFields[label]; dup {
			return "", nil, fmt.Errorf("%w: COSE key", ErrMalformed)
		}
		intFields[label] = v
	}

	getInt := func(label int64) (int64, bool) {
		v, exists := intFields[label]
		if !exists {
			return 0, false
		}
		return cborToInt64(v)
	}
	getBytes := func(label int64) ([]byte, bool) {
		v, exists := intFields[label]
		if !exists {
			return nil, false
		}
		b, isBytes := v.([]byte)
		return b, isBytes
	}

	kty, hasKty := getInt(coseLabelKty)
	alg, hasAlg := getInt(coseLabelAlg)
	crv, hasCrv := getInt(coseLabelCrv)
	if !hasKty || !hasAlg || !hasCrv {
		return "", nil, fmt.Errorf("%w: COSE key", ErrMalformed)
	}

	switch {
	case kty == coseKtyEC2 && alg == coseAlgES256 && crv == coseCrvP256:
		x, hasX := getBytes(coseLabelX)
		y, hasY := getBytes(coseLabelY)
		if !hasX || !hasY || len(x) != 32 || len(y) != 32 {
			return "", nil, fmt.Errorf("%w: COSE key", ErrMalformed)
		}
		sec1 := make([]byte, 65)
		sec1[0] = 0x04
		copy(sec1[1:33], x)
		copy(sec1[33:65], y)
		if _, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), sec1); err != nil {
			return "", nil, fmt.Errorf("%w: public key", ErrMalformed)
		}
		return KeyAlgES256, sec1, nil

	case kty == coseKtyOKP && alg == coseAlgEdDSA && crv == coseCrvEd25519:
		x, hasX := getBytes(coseLabelX)
		if !hasX || len(x) != Ed25519PublicKeyLen {
			return "", nil, fmt.Errorf("%w: COSE key", ErrMalformed)
		}
		pub := make([]byte, Ed25519PublicKeyLen)
		copy(pub, x)
		if err := ValidateEd25519PublicKey(pub); err != nil {
			return "", nil, fmt.Errorf("%w: public key", ErrMalformed)
		}
		return KeyAlgEdDSA, pub, nil

	default:
		return "", nil, fmt.Errorf("%w: COSE key", ErrMalformed)
	}
}

// EncodeES256COSEKey encodes a 65-byte uncompressed SEC1 P-256 public key into
// a CBOR COSE_Key map ({1: 2, 3: -7, -1: 1, -2: x, -3: y}).
func EncodeES256COSEKey(sec1 []byte) ([]byte, error) {
	if len(sec1) != 65 || sec1[0] != 0x04 {
		return nil, errors.New("expected 65-byte uncompressed SEC1 P-256 public key")
	}
	if _, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), sec1); err != nil {
		return nil, fmt.Errorf("invalid P-256 public key: %w", err)
	}
	type coseES256 struct {
		Kty int64  `cbor:"1,keyasint"`
		Alg int64  `cbor:"3,keyasint"`
		Crv int64  `cbor:"-1,keyasint"`
		X   []byte `cbor:"-2,keyasint"`
		Y   []byte `cbor:"-3,keyasint"`
	}
	return cbor.Marshal(coseES256{
		Kty: coseKtyEC2,
		Alg: coseAlgES256,
		Crv: coseCrvP256,
		X:   sec1[1:33],
		Y:   sec1[33:65],
	})
}

func cborToInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case uint64:
		if n > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	case int:
		return int64(n), true
	default:
		return 0, false
	}
}
