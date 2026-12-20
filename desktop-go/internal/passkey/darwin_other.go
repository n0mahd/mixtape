//go:build !darwin || !cgo

package passkey

func darwinSecureEnclaveAvailable() bool   { return false }
func darwinTouchIDKeychainAvailable() bool { return false }

func (s *Store) tryCreateSecureEnclave(_ validatedCreate) (CreateResponse, bool, error) {
	return CreateResponse{}, true, nil
}

func (s *Store) getSecureEnclave(_ validatedGet, _, _ string) (GetResponse, error) {
	return GetResponse{}, ErrNotAllowed("Secure Enclave credential is only usable on macOS.")
}

func (s *Store) tryCreateMacosTouchID(_ validatedCreate) (CreateResponse, bool, error) {
	return CreateResponse{}, true, nil
}

func (s *Store) getMacosTouchID(_ validatedGet, _, _ string) (GetResponse, error) {
	return GetResponse{}, ErrNotAllowed("macOS Touch ID credential is only usable on macOS.")
}
