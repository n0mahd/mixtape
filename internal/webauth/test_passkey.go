package webauth

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/big"
	"net/url"

	"github.com/fxamacker/cbor/v2"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

// TestPasskeyKind selects the key type produced by TestPasskey.
type TestPasskeyKind int

const (
	// TestPasskeyES256 generates a P-256 ECDSA (COSE ES256) software authenticator.
	TestPasskeyES256 TestPasskeyKind = iota
	// TestPasskeyEdDSA generates an Ed25519 (COSE EdDSA) software authenticator.
	TestPasskeyEdDSA
	// TestPasskeyRS256 generates an RS256 attestation key (used to verify that
	// Mixtape refuses non-signing algorithms with ErrCantSign).
	TestPasskeyRS256
)

// TestPasskey is a deterministic software WebAuthn authenticator matching
// crates/mixtape-web/src/test_passkey.rs for integration and parity tests.
type TestPasskey struct {
	es256Key *ecdsa.PrivateKey
	edKey    ed25519.PrivateKey
	CredID   []byte
	Counter  uint32
	Kind     TestPasskeyKind
	Origin   string
	RPID     string
}

// NewTestPasskey creates a deterministic software authenticator seeded from
// seed (1..255) for origin.
func NewTestPasskey(seed byte, kind TestPasskeyKind, origin string) (*TestPasskey, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("%w: %q", ErrInvalidOrigin, origin)
	}
	if seed == 0 {
		seed = 1
	}
	rawSeed := make([]byte, 32)
	for i := range rawSeed {
		rawSeed[i] = seed
	}
	credID := make([]byte, 16)
	for i := range credID {
		credID[i] = seed
	}

	tp := &TestPasskey{
		CredID: credID,
		Kind:   kind,
		Origin: origin,
		RPID:   u.Hostname(),
	}
	switch kind {
	case TestPasskeyES256, TestPasskeyRS256:
		priv, keyErr := deriveDeterministicP256(rawSeed)
		if keyErr != nil {
			return nil, keyErr
		}
		tp.es256Key = priv
	case TestPasskeyEdDSA:
		tp.edKey = ed25519.NewKeyFromSeed(rawSeed)
	default:
		return nil, fmt.Errorf("webauth: unknown TestPasskeyKind %d", kind)
	}
	return tp, nil
}

// ID returns the unpadded base64url credential ID.
func (t *TestPasskey) ID() string {
	return mcrypto.EncodeBase64URL(t.CredID)
}

// Register answers navigator.credentials.create for opts with a "none"
// attestation object (UP + UV + AT flags set).
func (t *TestPasskey) Register(opts *CreationChallengeResponse) (RegisterCredential, error) {
	if opts == nil {
		return RegisterCredential{}, fmt.Errorf("%w: nil creation options", ErrBadCeremony)
	}
	chal, err := mcrypto.DecodeBase64URL(opts.PublicKey.Challenge)
	if err != nil {
		return RegisterCredential{}, err
	}
	clientJSON := fmt.Sprintf(
		`{"type":"webauthn.create","challenge":"%s","origin":"%s","crossOrigin":false}`,
		mcrypto.EncodeBase64URL(chal),
		t.Origin,
	)
	coseBytes, err := t.cosePublicKey()
	if err != nil {
		return RegisterCredential{}, err
	}
	rpHash := sha256.Sum256([]byte(t.RPID))
	authData := make([]byte, 0, minAttestedLen+len(t.CredID)+len(coseBytes))
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x45) // UP | UV | AT
	authData = binary.BigEndian.AppendUint32(authData, t.Counter)
	authData = append(authData, make([]byte, aaguidLen)...)
	if len(t.CredID) > 0xffff {
		return RegisterCredential{}, fmt.Errorf("%w: cred id too large", ErrBadCeremony)
	}
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(t.CredID))) // #nosec G115 -- checked <= 0xffff above
	authData = append(authData, t.CredID...)
	authData = append(authData, coseBytes...)

	attObj, err := cbor.Marshal(struct {
		Fmt      string         `cbor:"fmt"`
		AttStmt  map[string]any `cbor:"attStmt"`
		AuthData []byte         `cbor:"authData"`
	}{
		Fmt:      "none",
		AttStmt:  map[string]any{},
		AuthData: authData,
	})
	if err != nil {
		return RegisterCredential{}, err
	}
	id := t.ID()
	return RegisterCredential{
		ID:    id,
		RawID: id,
		Type:  "public-key",
		Response: AuthenticatorAttestationRes{
			AttestationObject: mcrypto.EncodeBase64URL(attObj),
			ClientDataJSON:    mcrypto.EncodeBase64URL([]byte(clientJSON)),
		},
	}, nil
}

// Assert answers navigator.credentials.get for opts, incrementing Counter by 1.
func (t *TestPasskey) Assert(opts *RequestChallengeResponse) (AssertionCredential, error) {
	if opts == nil {
		return AssertionCredential{}, fmt.Errorf("%w: nil request options", ErrBadCeremony)
	}
	chal, err := mcrypto.DecodeBase64URL(opts.PublicKey.Challenge)
	if err != nil {
		return AssertionCredential{}, err
	}
	return t.AssertChallenge(chal)
}

// AssertChallenge produces a signed WebAuthn assertion for challenge bytes,
// incrementing Counter by 1.
func (t *TestPasskey) AssertChallenge(challenge []byte) (AssertionCredential, error) {
	t.Counter++
	return t.assertWithCounter(challenge, t.Counter)
}

// AssertChallengeAtCounter produces a signed WebAuthn assertion with an
// explicit signature counter (useful for testing replay/synced-passkey rules).
func (t *TestPasskey) AssertChallengeAtCounter(challenge []byte, counter uint32) (AssertionCredential, error) {
	return t.assertWithCounter(challenge, counter)
}

func (t *TestPasskey) assertWithCounter(challenge []byte, counter uint32) (AssertionCredential, error) {
	clientJSON := fmt.Sprintf(
		`{"type":"webauthn.get","challenge":"%s","origin":"%s","crossOrigin":false}`,
		mcrypto.EncodeBase64URL(challenge),
		t.Origin,
	)
	rpHash := sha256.Sum256([]byte(t.RPID))
	authData := make([]byte, 0, authDataHeaderLen)
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x05) // UP | UV
	authData = binary.BigEndian.AppendUint32(authData, counter)

	clientHash := sha256.Sum256([]byte(clientJSON))
	msg := make([]byte, len(authData)+len(clientHash))
	copy(msg, authData)
	copy(msg[len(authData):], clientHash[:])

	var sig []byte
	switch t.Kind {
	case TestPasskeyES256:
		digest := sha256.Sum256(msg)
		var err error
		sig, err = ecdsa.SignASN1(rand.Reader, t.es256Key, digest[:])
		if err != nil {
			return AssertionCredential{}, err
		}
	case TestPasskeyEdDSA:
		sig = ed25519.Sign(t.edKey, msg)
	case TestPasskeyRS256:
		return AssertionCredential{}, ErrCantSign
	default:
		return AssertionCredential{}, ErrCantSign
	}

	id := t.ID()
	return AssertionCredential{
		ID:    id,
		RawID: id,
		Type:  "public-key",
		Response: AuthenticatorAssertionRes{
			AuthenticatorData: mcrypto.EncodeBase64URL(authData),
			ClientDataJSON:    mcrypto.EncodeBase64URL([]byte(clientJSON)),
			Signature:         mcrypto.EncodeBase64URL(sig),
		},
	}, nil
}

func (t *TestPasskey) cosePublicKey() ([]byte, error) {
	switch t.Kind {
	case TestPasskeyES256:
		sec1, err := t.es256Key.PublicKey.Bytes()
		if err != nil {
			return nil, err
		}
		return mcrypto.EncodeES256COSEKey(sec1)
	case TestPasskeyEdDSA:
		pub, ok := t.edKey.Public().(ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("%w: unexpected ed25519 public key type", ErrBadCeremony)
		}
		return cbor.Marshal(struct {
			Kty int64  `cbor:"1,keyasint"`
			Alg int64  `cbor:"3,keyasint"`
			Crv int64  `cbor:"-1,keyasint"`
			X   []byte `cbor:"-2,keyasint"`
		}{
			Kty: 1,
			Alg: coseAlgEdDSA,
			Crv: 6,
			X:   pub,
		})
	case TestPasskeyRS256:
		n := make([]byte, 256)
		for i := range n {
			n[i] = 0xc5
		}
		n[255] = 0x01
		return cbor.Marshal(struct {
			Kty int64  `cbor:"1,keyasint"`
			Alg int64  `cbor:"3,keyasint"`
			N   []byte `cbor:"-1,keyasint"`
			E   []byte `cbor:"-2,keyasint"`
		}{
			Kty: 3,
			Alg: -257,
			N:   n,
			E:   []byte{1, 0, 1},
		})
	default:
		return nil, ErrCantSign
	}
}

func deriveDeterministicP256(seed []byte) (*ecdsa.PrivateKey, error) {
	curve := elliptic.P256()
	n := curve.Params().N
	d := new(big.Int).SetBytes(seed)
	d.Mod(d, new(big.Int).Sub(n, big.NewInt(1)))
	d.Add(d, big.NewInt(1))
	raw := make([]byte, 32)
	d.FillBytes(raw)
	return ecdsa.ParseRawPrivateKey(curve, raw)
}
