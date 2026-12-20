//go:build unix

package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
)

// Local t3 CLI action runner defaults and bounds.
const (
	// DefaultActionTimeout is the default wall-clock timeout for a local t3 CLI action.
	DefaultActionTimeout = 15 * time.Second
	maxActionStdoutBytes = 64 * 1024
	maxActionStderrBytes = 32 * 1024
)

// ActionRunnerConfig configures the strictly allowlisted local t3 CLI action runner.
type ActionRunnerConfig struct {
	// Home is the user's home directory (used to locate ~/.local/bin/t3).
	Home string
	// T3Bin optionally overrides the t3 CLI binary path.
	T3Bin string
	// BaseDir optionally passes --base-dir=<dir> to t3.
	BaseDir string
	// Timeout is the wall-clock timeout before killing the t3 child process.
	Timeout time.Duration
}

// DefaultActionRunnerConfig returns default runner configuration for home.
func DefaultActionRunnerConfig(home string) ActionRunnerConfig {
	return ActionRunnerConfig{
		Home:    home,
		Timeout: DefaultActionTimeout,
	}
}

// ActionErrorKind categorizes local t3 CLI action execution failures.
type ActionErrorKind uint8

const (
	// ActionErrValidation means the Action failed strict coreboard.Action.Validate checks.
	ActionErrValidation ActionErrorKind = iota + 1
	// ActionErrUnavailable means the t3 CLI binary is missing or not executable.
	ActionErrUnavailable
	// ActionErrExecution means spawning or communicating with t3 failed.
	ActionErrExecution
)

// ActionError reports why a BoardAction could not be executed.
type ActionError struct {
	Kind    ActionErrorKind
	Message string
	Err     error
}

func (e *ActionError) Error() string {
	return e.Message
}

func (e *ActionError) Unwrap() error {
	return e.Err
}

// FindT3Binary locates the t3 CLI binary, checking ~/.local/bin/t3 first then $PATH.
func FindT3Binary(home string) string {
	if home != "" {
		localBin := filepath.Join(home, ".local", "bin", "t3")
		if isExecutableFile(localBin) {
			return localBin
		}
	}
	if p, err := exec.LookPath("t3"); err == nil && isExecutableFile(p) {
		return p
	}
	return ""
}

// BuildT3CommandSpec constructs the exact allowlisted argv and optional stdin payload for
// a validated coreboard.Action. Caller MUST validate action first via action.Validate().
func BuildT3CommandSpec(action coreboard.Action, baseDir string) (args []string, stdinPayload string, hasStdin bool) {
	args = make([]string, 0, 12)
	appendBaseDir := func() {
		if baseDir != "" {
			args = append(args, "--base-dir="+baseDir)
		}
	}
	appendReason := func(reason *string) {
		if reason == nil {
			return
		}
		if strings.HasPrefix(*reason, "-") {
			args = append(args, "--reason="+*reason)
		} else {
			args = append(args, "--reason", *reason)
		}
	}

	switch v := action.Value.(type) {
	case coreboard.ActionReplyThread:
		args = append(args, "thread", "send")
		appendBaseDir()
		args = append(args, "--json", v.ThreadID, "-")
		return args, v.Message, true
	case coreboard.ActionSignalWorkflow:
		args = append(args, "workflow", "signal")
		appendBaseDir()
		args = append(args, "--run", v.RunID, "--wait", v.WaitName)
		if v.IdempotencyKey != nil {
			args = append(args, "--id", *v.IdempotencyKey)
		}
		// Terminate option parsing so negative JSON numbers (e.g. "-1") are never parsed as flags.
		args = append(args, "--", v.ValueJSON)
		return args, "", false
	case coreboard.ActionWithdrawWorkflow:
		args = append(args, "workflow", "withdraw")
		appendBaseDir()
		args = append(args, "--run", v.RunID, "--wait", v.WaitName)
		appendReason(v.Reason)
		args = append(args, "--json")
		return args, "", false
	case coreboard.ActionResumeWorkflow:
		args = append(args, "workflow", "resume")
		appendBaseDir()
		args = append(args, v.RunID, "--json")
		return args, "", false
	case coreboard.ActionCancelWorkflow:
		args = append(args, "workflow", "cancel")
		appendBaseDir()
		args = append(args, v.RunID)
		appendReason(v.Reason)
		args = append(args, "--json")
		return args, "", false
	}
	return args, "", false
}

func resolveT3Binary(cfg ActionRunnerConfig) (string, error) {
	if cfg.T3Bin != "" {
		if !isExecutableFile(cfg.T3Bin) {
			return "", &ActionError{
				Kind:    ActionErrUnavailable,
				Message: "Configured t3 CLI binary is not executable.",
			}
		}
		return cfg.T3Bin, nil
	}
	bin := FindT3Binary(cfg.Home)
	if bin == "" {
		return "", &ActionError{
			Kind:    ActionErrUnavailable,
			Message: "The `t3` CLI is not installed on this machine (~/.local/bin/t3 or PATH).",
		}
	}
	return bin, nil
}

// ExecuteBoardAction validates and executes a single allowlisted coreboard.Action via the
// local t3 CLI with zero shell, stdin piping for reply messages, explicit timeout, bounded
// output capture, and secret redaction on the returned ActionResult.
func ExecuteBoardAction(ctx context.Context, cfg ActionRunnerConfig, actionID string, action coreboard.Action) (coreboard.ActionResult, error) {
	if err := action.Validate(); err != nil {
		return coreboard.ActionResult{}, &ActionError{
			Kind:    ActionErrValidation,
			Message: err.Error(),
			Err:     err,
		}
	}
	t3Bin, err := resolveT3Binary(cfg)
	if err != nil {
		return coreboard.ActionResult{}, err
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultActionTimeout
	}

	args, stdinPayload, hasStdin := BuildT3CommandSpec(action, cfg.BaseDir)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	//nolint:gosec // G204: t3Bin is verified executable and args are constructed solely by BuildT3CommandSpec from validated IDs.
	cmd := exec.CommandContext(runCtx, t3Bin, args...)
	cmd.WaitDelay = 200 * time.Millisecond
	if hasStdin {
		cmd.Stdin = strings.NewReader(stdinPayload)
	}
	stdout := &boundedBuffer{maxBytes: maxActionStdoutBytes}
	stderr := &boundedBuffer{maxBytes: maxActionStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		res := coreboard.ActionResult{
			ID:         actionID,
			OK:         false,
			Message:    fmt.Sprintf("t3 CLI timed out after %s.", formatTimeout(timeout)),
			FinishedAt: nowUnixSecs(),
		}
		res.Sanitize()
		return res, nil
	}

	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return coreboard.ActionResult{}, &ActionError{
				Kind:    ActionErrExecution,
				Message: fmt.Sprintf("failed to start t3 CLI: %v", runErr),
				Err:     runErr,
			}
		}
		res := coreboard.ActionResult{
			ID:         actionID,
			OK:         false,
			Message:    summarizeFailure(exitErr.ExitCode(), stderr.buf.Bytes(), stdout.buf.Bytes()),
			FinishedAt: nowUnixSecs(),
		}
		res.Sanitize()
		return res, nil
	}

	res := coreboard.ActionResult{
		ID:         actionID,
		OK:         true,
		Message:    summarizeSuccess(stdout.buf.Bytes()),
		FinishedAt: nowUnixSecs(),
	}
	res.Sanitize()
	return res, nil
}

func summarizeSuccess(stdout []byte) string {
	trimmed := strings.TrimSpace(string(stdout))
	if trimmed == "" {
		return "Action completed."
	}
	var obj map[string]any
	if json.Unmarshal([]byte(trimmed), &obj) == nil {
		if p := firstNonEmptyMapKey(obj, "message", "status"); p != nil {
			return *p
		}
	}
	return trimmed
}

func summarizeFailure(exitCode int, stderr, stdout []byte) string {
	if errTrimmed := strings.TrimSpace(string(stderr)); errTrimmed != "" {
		if msg, ok := extractJSONError(errTrimmed); ok {
			return msg
		}
		return errTrimmed
	}
	if outTrimmed := strings.TrimSpace(string(stdout)); outTrimmed != "" {
		if msg, ok := extractJSONError(outTrimmed); ok {
			return msg
		}
		return outTrimmed
	}
	if exitCode >= 0 {
		return fmt.Sprintf("t3 CLI exited with status %d.", exitCode)
	}
	return "t3 CLI terminated by signal."
}

func extractJSONError(raw string) (string, bool) {
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil {
		return "", false
	}
	if e, ok := obj["error"]; ok {
		switch v := e.(type) {
		case string:
			if t := strings.TrimSpace(v); t != "" {
				return t, true
			}
		case map[string]any:
			if p := firstNonEmptyMapKey(v, "message"); p != nil {
				return *p, true
			}
		}
	}
	if p := firstNonEmptyMapKey(obj, "message"); p != nil {
		return *p, true
	}
	return "", false
}

func formatTimeout(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d%time.Second == 0 {
		return fmt.Sprintf("%ds", int64(d/time.Second))
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func nowUnixSecs() uint64 {
	s := time.Now().Unix()
	if s < 0 {
		return 0
	}
	return uint64(s)
}
