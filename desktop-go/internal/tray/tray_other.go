//go:build !linux && !darwin

package tray

type noopTray struct{}

func (noopTray) Active() bool { return false }
func (noopTray) Close() error { return nil }

// Start returns a no-op tray handle on unsupported platforms.
func Start(_ Callbacks) (Handle, error) {
	return noopTray{}, nil
}
