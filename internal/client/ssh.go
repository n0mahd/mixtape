package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"unicode"
)

// SSHTarget is a validated `[user@]host` SSH destination for `mxtp machines add`.
type SSHTarget struct {
	Raw string
}

// ParseSSHTarget validates an SSH host or user@host without flags, whitespace,
// or shell metacharacters.
func ParseSSHTarget(raw string) (SSHTarget, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") {
		return SSHTarget{}, fmt.Errorf("%q isn't a valid SSH target (use user@host)", raw)
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(";&|`$(){}[]<>\"'\\", r) {
			return SSHTarget{}, fmt.Errorf("%q contains unsafe characters for SSH", raw)
		}
	}
	return SSHTarget{Raw: s}, nil
}

// InstallOverSSH runs the hub's one-time install command on target over SSH.
func InstallOverSSH(ctx context.Context, hubOrigin, code string, target SSHTarget, stdout, stderr io.Writer) error {
	if _, _, err := OriginAndRP(hubOrigin); err != nil {
		return err
	}
	for _, r := range code {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !isAlphaNum && r != '-' && r != '_' {
			return errors.New("pairing code contains unexpected characters")
		}
	}
	remoteCmd := fmt.Sprintf("curl -fsSL '%s/install' | sh -s -- '%s'", strings.TrimRight(hubOrigin, "/"), code)
	cmd := exec.CommandContext(ctx, "ssh", "--", target.Raw, remoteCmd) //nolint:gosec // validated SSH target & safe single-quoted origin/code
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}
