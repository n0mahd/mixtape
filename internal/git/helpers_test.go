//go:build unix

package git_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/git"
)

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	//nolint:gosec // G204: test helper invoking git with controlled test arguments.
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "GIT_DIR" || k == "GIT_WORK_TREE" || k == "GIT_INDEX_FILE" {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v failed: %v\nstderr: %s", args, err, stderr.String())
	}
	return stdout.String()
}

func shTrim(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return strings.TrimSpace(sh(t, dir, args...))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readFileStr(t *testing.T, path string) string {
	t.Helper()
	//nolint:gosec // G304: test helper reading files inside t.TempDir().
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func readPackAll(t *testing.T, tp *git.TreePack) []byte {
	t.Helper()
	defer func() {
		if err := tp.Close(); err != nil {
			t.Errorf("close TreePack: %v", err)
		}
	}()
	data, err := io.ReadAll(tp)
	if err != nil {
		t.Fatalf("read TreePack: %v", err)
	}
	return data
}

func unsealPath(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	if err := os.Chmod(path, info.Mode().Perm()|0o200); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

func registerUnsealCleanup(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(func() {
		dirs := []string{root}
		for len(dirs) > 0 {
			d := dirs[len(dirs)-1]
			dirs = dirs[:len(dirs)-1]
			info, err := os.Lstat(d)
			if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				continue
			}
			if chErr := os.Chmod(d, info.Mode().Perm()|0o200); chErr != nil {
				_ = chErr
			}
			entries, readErr := os.ReadDir(d)
			if readErr != nil {
				continue
			}
			for _, e := range entries {
				dirs = append(dirs, filepath.Join(d, e.Name()))
			}
		}
	})
}

func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sh(t, dir, "init", "--quiet", "--initial-branch=main")
	sh(t, dir, "config", "user.name", "Test")
	sh(t, dir, "config", "user.email", "test@example.invalid")
	sh(t, dir, "config", "commit.gpgsign", "false")
	for _, f := range []string{"a.md", "b.md", "c.md"} {
		writeFile(t, filepath.Join(dir, f), f+" v1\n")
	}
	sh(t, dir, "add", ".")
	sh(t, dir, "commit", "--quiet", "-m", "init")
	return dir
}
