package hub

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func withFakeTTY(t *testing.T, answers []string) *int {
	t.Helper()
	origIsTTY := isTerminalReader
	origRead := readTTYPassword
	idx := 0
	isTerminalReader = func(_ io.Reader) bool { return true }
	readTTYPassword = func(_ io.Reader) ([]byte, error) {
		if idx >= len(answers) {
			return nil, io.EOF
		}
		v := []byte(answers[idx])
		idx++
		return v, nil
	}
	t.Cleanup(func() {
		isTerminalReader = origIsTTY
		readTTYPassword = origRead
	})
	return &idx
}

func TestKeystoreCLIInteractiveTTYNoEchoAndExportDoubleEntry(t *testing.T) {
	stateDir := t.TempDir()

	// 1. Interactive TTY `set` MUST use readTTYPassword (no-echo path).
	calls := withFakeTTY(t, []string{"super-secret-api-key"})
	var stdout, stderr bytes.Buffer
	if err := RunKeystore(stateDir, []string{"set", "demo_key"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("keystore set: %v", err)
	}
	if *calls != 1 {
		t.Fatalf("expected 1 no-echo TTY password read for set, got %d", *calls)
	}
	if !strings.Contains(stderr.String(), "Key for demo_key: ") {
		t.Fatalf("expected prompt on stderr, got %q", stderr.String())
	}

	// 2. Interactive TTY `export` with mismatched passphrases MUST fail and write nothing.
	backupPath := filepath.Join(t.TempDir(), "backup.age")
	calls = withFakeTTY(t, []string{"pass-one", "pass-two"})
	stdout.Reset()
	stderr.Reset()
	err := RunKeystore(stateDir, []string{"export", backupPath}, strings.NewReader(""), &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "passphrases differ") {
		t.Fatalf("expected passphrase mismatch error, got %v", err)
	}
	if *calls != 2 {
		t.Fatalf("expected 2 no-echo TTY reads for interactive export, got %d", *calls)
	}
	if !strings.Contains(stderr.String(), "Backup passphrase: ") || !strings.Contains(stderr.String(), "Again: ") {
		t.Fatalf("expected 'Backup passphrase: ' and 'Again: ' prompts, got %q", stderr.String())
	}
	if _, statErr := os.Stat(backupPath); !os.IsNotExist(statErr) {
		t.Fatalf("export file must NOT be created when passphrases differ")
	}

	// 3. Interactive TTY `export` with matching passphrases succeeds.
	calls = withFakeTTY(t, []string{"matching-passphrase", "matching-passphrase"})
	stdout.Reset()
	stderr.Reset()
	if err := RunKeystore(stateDir, []string{"export", backupPath}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("interactive export matching passphrase failed: %v", err)
	}
	if *calls != 2 {
		t.Fatalf("expected 2 no-echo TTY reads on matching export, got %d", *calls)
	}
	if _, statErr := os.Stat(backupPath); statErr != nil {
		t.Fatalf("expected backup file written: %v", statErr)
	}

	// 4. Interactive TTY `restore` prompts only ONCE (no "Again: ") and restores keys.
	restoreState := t.TempDir()
	calls = withFakeTTY(t, []string{"matching-passphrase"})
	stdout.Reset()
	stderr.Reset()
	if err := RunKeystore(restoreState, []string{"restore", backupPath}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("interactive restore failed: %v", err)
	}
	if *calls != 1 {
		t.Fatalf("expected 1 no-echo TTY read for restore, got %d", *calls)
	}
	if strings.Contains(stderr.String(), "Again: ") {
		t.Fatalf("restore must not prompt 'Again: ', got %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "demo_key") {
		t.Fatalf("expected restored key demo_key in stdout, got %q", stdout.String())
	}
}

func TestKeystoreCLIPipedNonTTYExportSinglePassphrase(t *testing.T) {
	stateDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := RunKeystore(stateDir, []string{"set", "pipe_key"}, strings.NewReader("secret-val\n"), &stdout, &stderr); err != nil {
		t.Fatalf("piped set: %v", err)
	}
	backupPath := filepath.Join(t.TempDir(), "pipe-backup.age")
	stdout.Reset()
	stderr.Reset()
	if err := RunKeystore(stateDir, []string{"export", backupPath}, strings.NewReader("piped-pass\n"), &stdout, &stderr); err != nil {
		t.Fatalf("piped export should succeed with single passphrase line: %v", err)
	}
	if strings.Contains(stderr.String(), "Again: ") {
		t.Fatalf("non-TTY piped export must not prompt 'Again: ', got %q", stderr.String())
	}
}

func TestTermiosIoctlsSupportedOnPlatform(t *testing.T) {
	getReq, setReq, ok := termiosIoctls()
	if !ok {
		t.Fatalf("expected termiosIoctls() to be supported on this Unix platform")
	}
	if getReq == 0 || setReq == 0 || getReq == setReq {
		t.Fatalf("unexpected termios ioctl values: get=0x%x set=0x%x", getReq, setReq)
	}
}

func TestReadLineInterruptibleRestoresAndAbortsOnSignals(t *testing.T) {
	// 1. Normal read returns line without trailing CR/LF.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() {
		ignoreErr(r.Close())
		ignoreErr(w.Close())
	}()
	if _, wErr := w.Write([]byte("top-secret-line\n")); wErr != nil {
		t.Fatalf("write pipe: %v", wErr)
	}
	sigCh := make(chan os.Signal, 1)
	got, rErr := readLineInterruptible(int(r.Fd()), nil, sigCh)
	if rErr != nil {
		t.Fatalf("readLineInterruptible normal read: %v", rErr)
	}
	if string(got) != "top-secret-line" {
		t.Fatalf("expected 'top-secret-line', got %q", string(got))
	}

	// 2. Both os.Interrupt (SIGINT) and syscall.SIGTERM must abort promptly,
	//    invoke the termios restore callback, and never hang or return partial bytes.
	for _, tc := range []struct {
		name string
		sig  os.Signal
	}{
		{name: "SIGINT", sig: os.Interrupt},
		{name: "SIGTERM", sig: syscall.SIGTERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr, pw, pErr := os.Pipe()
			if pErr != nil {
				t.Fatalf("os.Pipe: %v", pErr)
			}
			defer func() {
				ignoreErr(pr.Close())
				ignoreErr(pw.Close())
			}()
			// Write partial secret bytes without newline so the reader buffers them
			// and then blocks in unix.Poll waiting for the rest of the line.
			if _, wErr := pw.Write([]byte("partial-secret")); wErr != nil {
				t.Fatalf("write partial: %v", wErr)
			}

			var restored atomic.Bool
			sc := make(chan os.Signal, 1)
			type result struct {
				buf []byte
				err error
			}
			done := make(chan result, 1)
			go func() {
				buf, lErr := readLineInterruptible(int(pr.Fd()), func() {
					restored.Store(true)
				}, sc)
				done <- result{buf: buf, err: lErr}
			}()

			// Give the reader a brief moment to consume the partial bytes and enter poll.
			time.Sleep(25 * time.Millisecond)
			sc <- tc.sig

			select {
			case res := <-done:
				if res.err == nil {
					t.Fatalf("expected signal error for %s, got nil (buf=%q)", tc.name, string(res.buf))
				}
				if res.buf != nil {
					t.Fatalf("expected nil buffer on signal abort, got %d bytes", len(res.buf))
				}
				if !restored.Load() {
					t.Fatalf("expected termios restore callback to run on %s", tc.name)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("readLineInterruptible hung after %s", tc.name)
			}
		})
	}
}
