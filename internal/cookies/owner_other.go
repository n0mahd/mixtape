//go:build unix && !linux && !darwin

package cookies

import "context"

// CheckCDPOwner is a no-op on non-Linux/non-Darwin Unix targets.
func CheckCDPOwner(_ context.Context, _, _ uint16) error {
	return nil
}
