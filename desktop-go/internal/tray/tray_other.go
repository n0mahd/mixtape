//go:build !linux && !(darwin && cgo)

package tray

import "context"

type noopTray struct{}

func (noopTray) Active() bool       { return false }
func (noopTray) Update(_ MenuState) {}
func (noopTray) Close() error       { return nil }

// Start returns a no-op tray handle on unsupported platforms or non-CGo Darwin builds.
func Start(_ Callbacks) (Handle, error) {
	return noopTray{}, nil
}

// Run blocks until ctx is canceled.
func Run(ctx context.Context) {
	<-ctx.Done()
}
