//go:build !(linux && cgo) && !(darwin && cgo)

package webview

import "errors"

// Eval is a no-op on unsupported platforms.
func Eval(_ string) {}

// Navigate is a no-op on unsupported platforms.
func Navigate(_ string) {}

// Focus is a no-op on unsupported platforms.
func Focus() {}

// Reload is a no-op on unsupported platforms.
func Reload() {}

// Close is a no-op on unsupported platforms.
func Close() {}

// Run returns an unsupported platform error.
func Run(_ Config) error {
	return errors.New("native webview host is supported on Linux and macOS")
}
