package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// SSHTarget is a validated `[user@]host` SSH destination for `mxtp machines add`.
type SSHTarget struct {
	Raw string
}

// ParseSSHTarget validates an SSH host or user@host without flags, whitespace,
// or shell metacharacters, matching crates/mixtape-client/src/ssh.rs.
func ParseSSHTarget(raw string) (SSHTarget, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return SSHTarget{}, errors.New("Give the machine's SSH address, such as you@laptop.") //nolint:revive,staticcheck // user-facing CLI message matching Rust ssh.rs
	}
	bad := func() error {
		return fmt.Errorf("%q isn't an SSH address. Use the machine's name, such as laptop, or you@laptop.", s) //nolint:revive,staticcheck // user-facing CLI message matching Rust ssh.rs
	}
	if len(s) > 253 {
		return SSHTarget{}, bad()
	}
	user, host, hasAt := strings.Cut(s, "@")
	if !hasAt {
		host = s
	} else if !validSSHUser(user) {
		return SSHTarget{}, bad()
	}
	if !validSSHHost(host) {
		return SSHTarget{}, bad()
	}
	return SSHTarget{Raw: s}, nil
}

func validSSHUser(u string) bool {
	if u == "" {
		return false
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		if i == 0 {
			if (c < 'a' || c > 'z') && c != '_' {
				return false
			}
			continue
		}
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '_' && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

func validSSHHost(h string) bool {
	if h == "" {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlphaNum {
				return false
			}
			continue
		}
		if !isAlphaNum && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

func sshShellSafe(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && !strings.ContainsRune(":/._-[]", rune(c)) {
			return false
		}
	}
	return true
}

func sshRemoteCommand(origin, code string) string {
	return fmt.Sprintf(
		`sh -c 't=$(mktemp) || exit 1; curl -fsSL "$1/install" -o "$t" && sh "$t" "$2"; s=$?; rm -f "$t"; exit $s' sh '%s' '%s'`,
		origin, code,
	)
}

func sshInstallArgs(origin, code string, target SSHTarget) []string {
	return []string{
		"-o", "ConnectTimeout=10",
		"-o", "StrictHostKeyChecking=accept-new",
		"--",
		target.Raw,
		sshRemoteCommand(origin, code),
	}
}

// InstallOverSSH runs the hub's one-time install command on target over SSH.
func InstallOverSSH(ctx context.Context, hubOrigin, code string, target SSHTarget, stdout, stderr io.Writer) error {
	return installOverSSHWith(ctx, "ssh", hubOrigin, code, target, stdout, stderr)
}

func installOverSSHWith(ctx context.Context, program, hubOrigin, code string, target SSHTarget, stdout, stderr io.Writer) error {
	if _, _, err := OriginAndRP(hubOrigin); err != nil {
		return err
	}
	origin := strings.TrimRight(hubOrigin, "/")
	if !sshShellSafe(origin) || !sshShellSafe(code) {
		return errors.New("the hub's address or pairing code has characters a command can't carry")
	}
	cmd := exec.CommandContext(ctx, program, sshInstallArgs(origin, code, target)...) //nolint:gosec // validated SSH target & shell-safe single-quoted origin/code
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("ssh isn't installed on this machine")
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		switch exitErr.ExitCode() {
		case 255:
			return fmt.Errorf("ssh to %s failed (exit 255). Check that you can run `ssh %s`.", target.Raw, target.Raw) //nolint:revive,staticcheck // user-facing CLI message matching Rust ssh.rs
		case 127:
			return fmt.Errorf("the install on %s failed: a command it needs (curl?) isn't installed there", target.Raw)
		default:
			return fmt.Errorf("the install on %s failed", target.Raw)
		}
	}
	return fmt.Errorf("couldn't start ssh: %w", err)
}
