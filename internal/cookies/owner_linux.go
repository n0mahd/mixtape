//go:build linux

package cookies

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// CheckCDPOwner verifies that 127.0.0.1:<port> (and the server end of our
// connection from clientPort) is owned by the current effective user.
func CheckCDPOwner(ctx context.Context, port, clientPort uint16) error {
	statusRaw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("refusing CDP port %d: %w", port, err)
	}
	me, ok := EffectiveUID(string(statusRaw))
	if !ok {
		return fmt.Errorf("refusing CDP port %d: no user in /proc/self/status", port)
	}

	var lastErr error
	for attempt := range 3 {
		if attempt > 0 {
			timer := time.NewTimer(20 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("refusing CDP port %d: %w", port, ctx.Err())
			case <-timer.C:
			}
		}
		var sockets []ProcSocket
		for _, path := range [2]string{"/proc/net/tcp", "/proc/net/tcp6"} {
			//nolint:gosec // G304: path is a fixed Linux procfs socket table path.
			text, readErr := os.ReadFile(path)
			if readErr != nil {
				if strings.HasSuffix(path, "6") && errors.Is(readErr, os.ErrNotExist) {
					continue
				}
				return fmt.Errorf("refusing CDP port %d: %w", port, readErr)
			}
			sockets = append(sockets, ParseProcNet(string(text))...)
		}
		c := clientPort
		lastErr = CheckSockets(sockets, port, &c, me)
		if lastErr == nil || strings.Contains(lastErr.Error(), "another user") {
			return lastErr
		}
	}
	return lastErr
}
