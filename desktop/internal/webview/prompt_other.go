//go:build !(linux && cgo) && !(darwin && cgo)

package webview

import "errors"

// FocusPasskeyPrompt is a no-op on unsupported platforms.
func FocusPasskeyPrompt() {}

// ClosePasskeyPrompt is a no-op on unsupported platforms.
func ClosePasskeyPrompt() {}

// RunPasskeyPrompt returns an unsupported platform error.
func RunPasskeyPrompt(_ PasskeyPromptConfig) error {
	return errors.New("native passkey prompt is supported on Linux and macOS")
}
