//go:build unix && !linux

package passkey

// IsHelperInstalled always returns false on non-Linux targets.
func IsHelperInstalled() bool { return false }

// CanInstallLinuxHelper always returns false on non-Linux targets.
func CanInstallLinuxHelper() bool { return false }

// InstallHelperViaPkexec returns NotSupported on non-Linux targets.
func InstallHelperViaPkexec() error {
	return ErrNotSupported("The Linux Polkit helper is only available on Linux.")
}

// InvokeCreate returns NotSupported on non-Linux targets.
func InvokeCreate(_ string, _ CreateOptions) (CreateResponse, error) {
	return CreateResponse{}, ErrNotSupported("The Linux Polkit helper is only available on Linux.")
}

// InvokeGet returns NotSupported on non-Linux targets.
func InvokeGet(_ string, _ GetOptions) (GetResponse, error) {
	return GetResponse{}, ErrNotSupported("The Linux Polkit helper is only available on Linux.")
}
