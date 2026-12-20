//go:build unix

// Package app implements the resident Mixtape Desktop daemon logic: all 13 this-machine
// IPCs, 4 updater IPCs, 3 passkey IPCs, 8 main-only onboarding/local-hub IPCs, 3 isolated
// passkey-prompt IPCs, 9-item system tray, 15s file/CLI poller, 6h quiet update checker,
// local-hub auto-heal + SignInSync post-pair watcher, and live daemon -> UI navigation.
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const maxOutputBytes = 256 * 1024

// RunOutput is the structured command output returned to Desktop UI panels (never contains tokens).
type RunOutput struct {
	OK   bool   `json:"ok"`
	Code *int   `json:"code"`
	Text string `json:"text"`
}

// FailedOutput constructs a failed RunOutput with a plain-English message.
func FailedOutput(msg string) RunOutput {
	return RunOutput{OK: false, Code: nil, Text: msg}
}

type boundedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}

// Clean strips secrets and ANSI escape sequences from command output before returning to the UI.
func Clean(text string, secrets []string) string {
	out := text
	for _, s := range secrets {
		if s != "" {
			out = strings.ReplaceAll(out, s, "<redacted>")
		}
	}
	// Strip basic ANSI CSI sequences.
	var b strings.Builder
	b.Grow(len(out))
	for i := 0; i < len(out); i++ {
		if out[i] == 0x1b && i+1 < len(out) && out[i+1] == '[' {
			i += 2
			for i < len(out) && (out[i] < 0x40 || out[i] > 0x7e) {
				i++
			}
			continue
		}
		b.WriteByte(out[i])
	}
	return strings.TrimSpace(b.String())
}

// IsSafeExecutable reports whether path is an executable regular file (or resolves to one).
func IsSafeExecutable(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// FindOnPath resolves an executable name along PATH, rejecting non-absolute entries.
func FindOnPath(name string) string {
	if name == "" || strings.ContainsAny(name, "/\\") {
		return ""
	}
	return FindInPathVar(os.Getenv("PATH"), name)
}

// FindInPathVar searches an explicit PATH-style colon-delimited string for name.
func FindInPathVar(pathEnv, name string) string {
	for dir := range strings.SplitSeq(pathEnv, ":") {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		cand := filepath.Join(dir, name)
		if IsSafeExecutable(cand) {
			return cand
		}
	}
	return ""
}

// FindTool locates a Mixtape CLI tool (e.g. "mxtp") in ~/.local/bin, Homebrew, system dirs, or PATH.
func FindTool(home, name string) string {
	candidates := []string{
		filepath.Join(home, ".local", "bin", name),
		"/opt/homebrew/bin/" + name,
		"/usr/local/bin/" + name,
		"/usr/bin/" + name,
	}
	for _, p := range candidates {
		if IsSafeExecutable(p) {
			return p
		}
	}
	return FindOnPath(name)
}

// Run executes bin with explicit args (never a shell), bounded output, timeout, and secret redaction.
func Run(bin string, args []string, limit time.Duration, secrets []string) RunOutput {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- explicit validated binary and arg vector
	var combined boundedBuffer
	combined.max = maxOutputBytes
	cmd.Stdout = &combined
	cmd.Stderr = &combined

	err := cmd.Run()
	cleaned := Clean(combined.buf.String(), secrets)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return FailedOutput(fmt.Sprintf("Command timed out after %d seconds.", int(limit.Seconds())))
	}
	if err == nil {
		zero := 0
		return RunOutput{OK: true, Code: &zero, Text: cleaned}
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		return RunOutput{OK: false, Code: &code, Text: cleaned}
	}
	return FailedOutput(Clean(err.Error(), secrets))
}

// RunStdout runs bin and returns stdout only when the command succeeds within limit.
func RunStdout(bin string, args []string, limit time.Duration) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	return RunStdoutContext(ctx, bin, args)
}

// RunStdoutContext runs bin and returns stdout only when the command succeeds before ctx expires.
func RunStdoutContext(ctx context.Context, bin string, args []string) (string, bool) {
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- explicit validated binary and arg vector
	var stdout boundedBuffer
	stdout.max = maxOutputBytes
	cmd.Stdout = &stdout
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		return "", false
	}
	return stdout.buf.String(), true
}

// Output runs a PATH-resolved command and returns stdout even on non-zero exit if available.
func Output(name string, args []string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return OutputContext(ctx, name, args)
}

// OutputContext runs a PATH-resolved command under ctx and returns stdout even on non-zero exit if available.
func OutputContext(ctx context.Context, name string, args []string) (string, bool) {
	bin := FindOnPath(name)
	if bin == "" {
		return "", false
	}
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- explicit system command
	var stdout boundedBuffer
	stdout.max = 64 * 1024
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil && stdout.buf.Len() == 0 {
		return "", false
	}
	return stdout.buf.String(), true
}

// OpenBrowser opens an http(s) URL in the OS default browser without a shell.
func OpenBrowser(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "https" && scheme != "http") || u.Host == "" {
		return fmt.Errorf("refusing to open non-http(s) URL %q", rawURL)
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "linux":
		cmd = exec.CommandContext(context.Background(), "xdg-open", u.String()) // #nosec G204
	case "darwin":
		cmd = exec.CommandContext(context.Background(), "open", u.String()) // #nosec G204
	default:
		return errors.New("unsupported platform for opening browser")
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		if waitErr := cmd.Wait(); waitErr != nil {
			_ = waitErr
		}
	}()
	return nil
}
