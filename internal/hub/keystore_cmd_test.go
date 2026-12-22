package hub

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
