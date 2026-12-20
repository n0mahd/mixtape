//go:build unix

package git

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	localTimeout = 30 * time.Second
	pushTimeout  = 90 * time.Second
)

// clearedEnv lists environment variables that could point git at another repo,
// index, or object store.
var clearedEnv = map[string]struct{}{
	"GIT_DIR":                          {},
	"GIT_WORK_TREE":                    {},
	"GIT_INDEX_FILE":                   {},
	"GIT_OBJECT_DIRECTORY":             {},
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": {},
	"GIT_COMMON_DIR":                   {},
	"GIT_NAMESPACE":                    {},
	"GIT_PREFIX":                       {},
}

var forcedEnv = []struct {
	key string
	val string
}{
	{"GIT_TERMINAL_PROMPT", "0"},
	{"GIT_ASKPASS", ""},
	{"SSH_ASKPASS", ""},
	{"SSH_ASKPASS_REQUIRE", "never"},
	{"GCM_INTERACTIVE", "never"},
	{"LC_ALL", "C"},
}

var forcedEnvKeys = map[string]struct{}{
	"GIT_TERMINAL_PROMPT": {},
	"GIT_ASKPASS":         {},
	"SSH_ASKPASS":         {},
	"SSH_ASKPASS_REQUIRE": {},
	"GCM_INTERACTIVE":     {},
	"LC_ALL":              {},
}

// baseGitFlags disables repo hooks, editors, fsmonitor, background maintenance,
// and all remote helper protocols outside git's built-in transports.
var baseGitFlags = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.editor=true",
	"-c", "core.fsmonitor=false",
	"-c", "maintenance.auto=false",
	"-c", "protocol.allow=never",
	"-c", "protocol.https.allow=always",
	"-c", "protocol.http.allow=always",
	"-c", "protocol.ssh.allow=always",
	"-c", "protocol.git.allow=always",
	"-c", "protocol.file.allow=always",
}

type cmdOutput struct {
	stdout   []byte
	stderr   []byte
	exitCode int
	success  bool
}

func sanitizedEnv(extra ...string) []string {
	extraKeys := make(map[string]struct{}, len(extra))
	for _, kv := range extra {
		if k, _, ok := strings.Cut(kv, "="); ok {
			extraKeys[k] = struct{}{}
		}
	}
	parent := os.Environ()
	env := make([]string, 0, len(parent)+len(forcedEnv)+len(extra))
	for _, kv := range parent {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, drop := clearedEnv[k]; drop {
			continue
		}
		if _, drop := forcedEnvKeys[k]; drop {
			continue
		}
		if _, drop := extraKeys[k]; drop {
			continue
		}
		env = append(env, kv)
	}
	for _, f := range forcedEnv {
		env = append(env, f.key+"="+f.val)
	}
	env = append(env, extra...)
	return env
}

// buildCommand constructs a hardened git exec.Cmd for r.root.
// literalPathspecs is false only for commands that refuse it and take plain
// pathnames rather than pathspecs (git check-ignore).
func (r *Repo) buildCommand(ctx context.Context, args []string, literalPathspecs bool, extraEnv ...string) *exec.Cmd {
	fullArgs := make([]string, 0, 1+len(baseGitFlags)+len(args))
	if literalPathspecs {
		fullArgs = append(fullArgs, "--literal-pathspecs")
	}
	fullArgs = append(fullArgs, baseGitFlags...)
	fullArgs = append(fullArgs, args...)

	//nolint:gosec // G204: binary is fixed to "git" with hardened flags and validated arguments.
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = r.root
	cmd.Env = sanitizedEnv(extraEnv...)
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func (r *Repo) run(args []string, timeout time.Duration) (cmdOutput, error) {
	return r.runWith(args, timeout, true, nil)
}

func (r *Repo) runWith(args []string, timeout time.Duration, literalPathspecs bool, extraEnv []string) (cmdOutput, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := r.buildCommand(ctx, args, literalPathspecs, extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	return finishCmd(ctx, args, stdout.Bytes(), stderr.Bytes(), err)
}

func (r *Repo) runInput(args []string, input []byte, timeout time.Duration) (cmdOutput, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := r.buildCommand(ctx, args, true)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return cmdOutput{}, err
	}
	if startErr := cmd.Start(); startErr != nil {
		closeIgnored(stdin)
		return cmdOutput{}, startErr
	}

	feedDone := make(chan error, 1)
	go func() {
		_, writeErr := stdin.Write(input)
		closeErr := stdin.Close()
		if writeErr != nil && !isBrokenPipe(writeErr) {
			feedDone <- writeErr
			return
		}
		if closeErr != nil && !isBrokenPipe(closeErr) {
			feedDone <- closeErr
			return
		}
		feedDone <- nil
	}()

	waitErr := cmd.Wait()
	feedErr := <-feedDone

	out, err := finishCmd(ctx, args, stdout.Bytes(), stderr.Bytes(), waitErr)
	if err != nil {
		return out, err
	}
	if out.success && feedErr != nil {
		return out, feedErr
	}
	return out, nil
}

func finishCmd(ctx context.Context, args []string, stdout, stderr []byte, runErr error) (cmdOutput, error) {
	if runErr == nil {
		return cmdOutput{
			stdout:   stdout,
			stderr:   stderr,
			exitCode: 0,
			success:  true,
		}, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return cmdOutput{}, &TimeoutError{Action: describe(args)}
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return cmdOutput{
			stdout:   stdout,
			stderr:   stderr,
			exitCode: exitErr.ExitCode(),
			success:  false,
		}, nil
	}
	return cmdOutput{}, runErr
}

func (r *Repo) git(args []string, timeout time.Duration) (cmdOutput, error) {
	out, err := r.run(args, timeout)
	if err != nil {
		return cmdOutput{}, err
	}
	if !out.success {
		return cmdOutput{}, commandError(args, out)
	}
	return out, nil
}

func (r *Repo) gitWithInput(args []string, input []byte) (cmdOutput, error) {
	out, err := r.runInput(args, input, localTimeout)
	if err != nil {
		return cmdOutput{}, err
	}
	if !out.success {
		return cmdOutput{}, commandError(args, out)
	}
	return out, nil
}

func isValidOID(oid string) bool {
	if len(oid) != 40 && len(oid) != 64 {
		return false
	}
	for i := range len(oid) {
		b := oid[i]
		isDigit := b >= '0' && b <= '9'
		isHex := b >= 'a' && b <= 'f'
		if !isDigit && !isHex {
			return false
		}
	}
	return true
}

// CheckOID accepts only full lowercase hexadecimal SHA-1 (40) or SHA-256 (64)
// object IDs so nothing can reach git as a flag or revision expression.
func CheckOID(oid string) error {
	if !isValidOID(oid) {
		return &InvalidPathError{Path: oid}
	}
	return nil
}

// checkRel accepts only non-empty relative paths made of plain components
// (no leading '/', no NUL, no '.' or '..' segments).
func checkRel(rel string) error {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsRune(rel, 0) {
		return &InvalidPathError{Path: rel}
	}
	trimmed := strings.TrimRight(rel, "/")
	if trimmed == "" {
		return &InvalidPathError{Path: rel}
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return &InvalidPathError{Path: rel}
		}
	}
	return nil
}

// checkRemote refuses remotes git could interpret as an option or ext:: command.
func checkRemote(remote string) error {
	if remote == "" || strings.HasPrefix(remote, "-") || strings.ContainsAny(remote, "\n\x00") || strings.HasPrefix(remote, "ext::") {
		return &InvalidPathError{Path: remote}
	}
	return nil
}

func trimmed(b []byte) string {
	return strings.TrimRight(string(b), "\r\n")
}

func describe(args []string) string {
	return strings.Join(args, " ")
}

func commandError(args []string, out cmdOutput) error {
	cp := make([]string, len(args))
	copy(cp, args)
	return &CommandError{
		Args:   cp,
		Stderr: strings.TrimSpace(string(out.stderr)),
	}
}

func nulSplit(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	parts := bytes.Split(b, []byte{0})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if len(p) == 0 {
			continue
		}
		out = append(out, string(p))
	}
	return out
}

func isBrokenPipe(err error) bool {
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, os.ErrClosed)
}

func closeIgnored(c io.Closer) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}
