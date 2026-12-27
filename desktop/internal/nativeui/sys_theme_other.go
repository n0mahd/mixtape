//go:build !linux && !darwin

package nativeui

import "context"

func detectSystemDarkMode(_ context.Context) bool {
	return false
}
