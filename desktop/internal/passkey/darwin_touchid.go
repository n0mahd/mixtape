//go:build darwin && cgo

package passkey

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework LocalAuthentication -framework Security -framework Foundation

#include <stdlib.h>
#include <stdint.h>

extern int mixtapeSEAvailable(void);
extern int mixtapeSECreateKey(const char *labelUTF8, uint8_t *pubOut65);
extern int mixtapeSESign(const char *labelUTF8, const uint8_t *payload, size_t payloadLen, uint8_t *sigOut, size_t *sigOutLen);
extern void mixtapeSEDeleteKey(const char *labelUTF8);

extern int mixtapeKeychainAvailable(const char *serviceUTF8);
extern int mixtapeKeychainSet(const char *serviceUTF8, const char *accountUTF8, const uint8_t *data, size_t dataLen);
extern int mixtapeKeychainGet(const char *serviceUTF8, const char *accountUTF8, uint8_t *outBuf, size_t *outLen);
extern void mixtapeKeychainDelete(const char *serviceUTF8, const char *accountUTF8);

extern int mixtapeTouchIDEvaluate(const char *reasonUTF8);
*/
import "C"

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"fmt"
	"io"
	"sync"
	"unsafe"

	mxcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

const macosTouchIDService = "dev.mxtp.passkey"

var (
	seOnce      sync.Once
	seAvailable bool
)

func darwinSecureEnclaveAvailable() bool {
	seOnce.Do(func() {
		seAvailable = C.mixtapeSEAvailable() == 1
	})
	return seAvailable
}

func darwinTouchIDKeychainAvailable() bool {
	cSvc := C.CString(macosTouchIDService)
	defer C.free(unsafe.Pointer(cSvc))
	return C.mixtapeKeychainAvailable(cSvc) == 1
}

func (s *Store) tryCreateSecureEnclave(req validatedCreate) (CreateResponse, bool, error) {
	credID := make([]byte, credentialIDLen)
	if _, err := io.ReadFull(rand.Reader, credID); err != nil {
		return CreateResponse{}, false, ErrStore(fmt.Sprintf("OS randomness failed: %v", err))
	}
	credIDB64 := mxcrypto.EncodeBase64URL(credID)
	keyLabel := "dev.mxtp.passkey." + credIDB64

	cLabel := C.CString(keyLabel)
	defer C.free(unsafe.Pointer(cLabel))

	var pub [65]byte
	rc := C.mixtapeSECreateKey(cLabel, (*C.uint8_t)(unsafe.Pointer(&pub[0])))
	if rc == -1 {
		return CreateResponse{}, true, nil
	}
	if rc != 1 || pub[0] != 0x04 {
		C.mixtapeSEDeleteKey(cLabel)
		return CreateResponse{}, false, ErrStore("Secure Enclave P-256 key creation failed")
	}

	coseKey, err := mxcrypto.EncodeES256COSEKey(pub[:])
	if err != nil {
		C.mixtapeSEDeleteKey(cLabel)
		return CreateResponse{}, false, ErrStore(fmt.Sprintf("encode Secure Enclave COSE key: %v", err))
	}

	resp, err := s.finalizeLocalCreate(
		req,
		credID,
		coseKey,
		mxcrypto.DesktopStoredCredential{
			Storage: "secure-enclave",
			Label:   keyLabel,
		},
		nil,
	)
	if err != nil {
		C.mixtapeSEDeleteKey(cLabel)
		return CreateResponse{}, false, err
	}
	return resp, false, nil
}

func (s *Store) getSecureEnclave(req validatedGet, targetCredID, label string) (GetResponse, error) {
	cLabel := C.CString(label)
	defer C.free(unsafe.Pointer(cLabel))

	return s.signAndCommitAssertion(req, targetCredID, func(payload []byte) ([]byte, error) {
		var sig [128]byte
		sigLen := C.size_t(len(sig))
		var pPtr *C.uint8_t
		if len(payload) > 0 {
			pPtr = (*C.uint8_t)(unsafe.Pointer(&payload[0]))
		}
		rc := C.mixtapeSESign(cLabel, pPtr, C.size_t(len(payload)), (*C.uint8_t)(unsafe.Pointer(&sig[0])), &sigLen)
		if rc == -2 {
			return nil, ErrNoLocalCredential()
		}
		if rc != 1 || sigLen == 0 || int(sigLen) > len(sig) {
			return nil, ErrNotAllowed("Touch ID verification was cancelled or failed.")
		}
		out := make([]byte, int(sigLen))
		copy(out, sig[:int(sigLen)])
		return out, nil
	})
}

func evaluateDarwinTouchID(reason string) (bool, error) {
	cReason := C.CString(reason)
	defer C.free(unsafe.Pointer(cReason))
	rc := C.mixtapeTouchIDEvaluate(cReason)
	switch rc {
	case 1:
		return false, nil
	case -1:
		return true, nil
	case -2:
		return false, ErrNotAllowed("Touch ID verification was cancelled.")
	default:
		return false, ErrNotAllowed("Touch ID verification failed.")
	}
}

func (s *Store) tryCreateMacosTouchID(req validatedCreate) (CreateResponse, bool, error) {
	if !darwinTouchIDKeychainAvailable() {
		return CreateResponse{}, true, nil
	}
	unavail, err := evaluateDarwinTouchID(fmt.Sprintf("create a Mixtape passkey for %s", req.rpID))
	if unavail {
		return CreateResponse{}, true, nil
	}
	if err != nil {
		return CreateResponse{}, false, err
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CreateResponse{}, false, ErrStore(fmt.Sprintf("failed to generate P-256 key: %v", err))
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return CreateResponse{}, false, ErrStore(fmt.Sprintf("failed to encode P-256 key: %v", err))
	}
	defer clear(pkcs8)

	credID := make([]byte, credentialIDLen)
	if _, randErr := io.ReadFull(rand.Reader, credID); randErr != nil {
		return CreateResponse{}, false, ErrStore(fmt.Sprintf("OS randomness failed: %v", randErr))
	}
	credIDB64 := mxcrypto.EncodeBase64URL(credID)

	ecdhPub, err := priv.PublicKey.ECDH()
	if err != nil {
		return CreateResponse{}, false, ErrStore(fmt.Sprintf("serialize P-256 public key: %v", err))
	}
	coseKey, err := mxcrypto.EncodeES256COSEKey(ecdhPub.Bytes())
	if err != nil {
		return CreateResponse{}, false, ErrStore(fmt.Sprintf("encode COSE key: %v", err))
	}

	cSvc := C.CString(macosTouchIDService)
	cAcct := C.CString(credIDB64)
	defer C.free(unsafe.Pointer(cSvc))
	defer C.free(unsafe.Pointer(cAcct))

	if rc := C.mixtapeKeychainSet(cSvc, cAcct, (*C.uint8_t)(unsafe.Pointer(&pkcs8[0])), C.size_t(len(pkcs8))); rc != 1 {
		return CreateResponse{}, false, ErrStore("couldn't store passkey in macOS Login Keychain")
	}

	resp, err := s.finalizeLocalCreate(
		req,
		credID,
		coseKey,
		mxcrypto.DesktopStoredCredential{
			Storage: "macos-touch-id",
			Account: credIDB64,
		},
		nil,
	)
	if err != nil {
		C.mixtapeKeychainDelete(cSvc, cAcct)
		return CreateResponse{}, false, err
	}
	return resp, false, nil
}

func (s *Store) getMacosTouchID(req validatedGet, targetCredID, account string) (GetResponse, error) {
	unavail, err := evaluateDarwinTouchID(fmt.Sprintf("approve a Mixtape passkey request for %s", req.rpID))
	if unavail {
		return GetResponse{}, ErrNotAllowed("macOS Touch ID / device authentication is not available.")
	}
	if err != nil {
		return GetResponse{}, err
	}

	cSvc := C.CString(macosTouchIDService)
	cAcct := C.CString(account)
	defer C.free(unsafe.Pointer(cSvc))
	defer C.free(unsafe.Pointer(cAcct))

	buf := make([]byte, 4096)
	defer clear(buf)
	outLen := C.size_t(len(buf))
	if rc := C.mixtapeKeychainGet(cSvc, cAcct, (*C.uint8_t)(unsafe.Pointer(&buf[0])), &outLen); rc != 1 || outLen == 0 {
		return GetResponse{}, ErrNotAllowed("Passkey could not be loaded from macOS Login Keychain.")
	}

	pkcs8 := buf[:int(outLen)]
	return s.signAndCommitAssertion(req, targetCredID, func(payload []byte) ([]byte, error) {
		return signWithPKCS8(pkcs8, payload)
	})
}
