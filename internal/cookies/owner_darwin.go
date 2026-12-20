//go:build darwin

package cookies

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// CheckCDPOwner verifies on macOS via lsof that the current user listens on port
// and no other user does.
func CheckCDPOwner(ctx context.Context, port, _ uint16) error {
	run := func(name string, args ...string) (string, error) {
		cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		//nolint:gosec // G204: fixed absolute macOS system paths (/usr/bin/id, /usr/sbin/lsof).
		cmd := exec.CommandContext(cmdCtx, name, args...)
		cmd.Stdin = nil
		cmd.Stderr = io.Discard
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("refusing CDP port %d: %s: %w", port, name, err)
		}
		return string(out), nil
	}

	idOut, err := run("/usr/bin/id", "-u")
	if err != nil {
		return err
	}
	meU64, err := strconv.ParseUint(strings.TrimSpace(idOut), 10, 32)
	if err != nil {
		return fmt.Errorf("refusing CDP port %d: no user id", port)
	}
	lsofOut, err := run(
		"/usr/sbin/lsof",
		"-nP", fmt.Sprintf("-iTCP:%d", port), "-sTCP:LISTEN", "-F", "u",
	)
	if err != nil {
		return err
	}
	return CheckLsof(LsofUIDs(lsofOut), port, uint32(meU64))
}
