package store

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func buildTestGitIndexV2(entries []string) []byte {
	buf := []byte("DIRC")
	buf = binary.BigEndian.AppendUint32(buf, 2)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(entries))) //nolint:gosec // G115: test helper with small slice
	for _, name := range entries {
		start := len(buf)
		buf = append(buf, make([]byte, 40+20)...)
		flags := uint16(min(len(name), 0x0fff))
		buf = binary.BigEndian.AppendUint16(buf, flags)
		buf = append(buf, name...)
		buf = append(buf, 0)
		entryLen := len(buf) - start
		if pad := (8 - (entryLen % 8)) % 8; pad > 0 {
			buf = append(buf, make([]byte, pad)...)
		}
	}
	return buf
}

func TestGitIndexCovers(t *testing.T) {
	tracked := []string{
		".agents/skills/own-skill/SKILL.md",
		".agents/skills/tracked-link",
		"README.md",
	}
	cases := []struct {
		rel  string
		want bool
	}{
		{"README.md", true},
		{".agents/skills/tracked-link", true},
		{".agents/skills/tracked-link/", true},
		{".agents/skills/own-skill", true},
		{".agents/skills/own-skill/", true},
		{".agents/skills/own-skill/SKILL.md", true},
		{".agents/skills/own", false},
		{".agents/skills/ext-skill", false},
		{"", false},
		{"/", false},
	}
	for _, tc := range cases {
		if got := GitIndexCovers(tracked, tc.rel); got != tc.want {
			t.Errorf("GitIndexCovers(%q) = %v, want %v", tc.rel, got, tc.want)
		}
	}
	if GitIndexCovers(nil, "README.md") {
		t.Error("GitIndexCovers(nil, ...) = true, want false")
	}
}

func TestReadGitIndexPathsV2AndRealGitRepo(t *testing.T) {
	t.Run("synthetic v2 index", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o750); err != nil {
			t.Fatal(err)
		}
		raw := buildTestGitIndexV2([]string{"b.txt", "a/c.txt", "a/c.txt"})
		if err := os.WriteFile(filepath.Join(repo, ".git", "index"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadGitIndexPaths(repo)
		if err != nil {
			t.Fatalf("ReadGitIndexPaths failed: %v", err)
		}
		want := []string{"a/c.txt", "b.txt"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("real git repo with tracked and untracked files", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not installed")
		}
		repo := t.TempDir()
		runGit := func(args ...string) {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // G204: test helper invoking git with fixed args
			cmd.Dir = repo
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		runGit("init", "-q")
		mustWriteTestFile(t, filepath.Join(repo, ".agents", "skills", "own-skill", "SKILL.md"), "# own\n")
		mustWriteTestFile(t, filepath.Join(repo, ".agents", "skills", "untracked-skill", "SKILL.md"), "# untracked\n")
		runGit("add", ".agents/skills/own-skill/SKILL.md")

		tracked, err := ReadGitIndexPaths(repo)
		if err != nil {
			t.Fatalf("ReadGitIndexPaths failed: %v", err)
		}
		if !GitIndexCovers(tracked, ".agents/skills/own-skill") {
			t.Fatalf("expected own-skill to be covered, tracked=%v", tracked)
		}
		if GitIndexCovers(tracked, ".agents/skills/untracked-skill") {
			t.Fatalf("expected untracked-skill not to be covered, tracked=%v", tracked)
		}
	})
}

func TestParseGitIndexV4VarintOverflowNoPanic(t *testing.T) {
	t.Run("first entry 12 continuation bytes", func(t *testing.T) {
		buf := []byte("DIRC")
		buf = binary.BigEndian.AppendUint32(buf, 4)
		buf = binary.BigEndian.AppendUint32(buf, 1)
		buf = append(buf, make([]byte, 40+20+2)...)
		buf = append(buf, bytes.Repeat([]byte{0xff}, 12)...)
		buf = append(buf, 0x00)
		buf = append(buf, "a\x00"...)

		if _, err := parseGitIndex(buf, 20); err == nil {
			t.Fatal("expected error for malformed v4 varint with 12 continuation bytes")
		}
	})

	t.Run("second entry 12 continuation bytes with non-empty prev", func(t *testing.T) {
		buf := []byte("DIRC")
		buf = binary.BigEndian.AppendUint32(buf, 4)
		buf = binary.BigEndian.AppendUint32(buf, 2)
		// Entry 1: drop=0, name="hello/world"
		buf = append(buf, make([]byte, 40+20+2)...)
		buf = append(buf, 0x00)
		buf = append(buf, "hello/world\x00"...)
		// Entry 2: 12 continuation bytes (0xff) then 0x00
		buf = append(buf, make([]byte, 40+20+2)...)
		buf = append(buf, bytes.Repeat([]byte{0xff}, 12)...)
		buf = append(buf, 0x00)
		buf = append(buf, "x\x00"...)

		if _, err := parseGitIndex(buf, 20); err == nil {
			t.Fatal("expected error for second entry v4 varint overflow")
		}
	})

	t.Run("huge entry count rejected before allocation", func(t *testing.T) {
		buf := []byte("DIRC")
		buf = binary.BigEndian.AppendUint32(buf, 4)
		buf = binary.BigEndian.AppendUint32(buf, 0xffffffff)

		if _, err := parseGitIndex(buf, 20); err == nil {
			t.Fatal("expected error for entry count exceeding buffer size")
		}
	})
}

func TestReadGitIndexPathsRefusesSymlinkAndNonDirGit(t *testing.T) {
	t.Run("symlinked .git dir without index", func(t *testing.T) {
		base := t.TempDir()
		realGit := filepath.Join(base, "real-git")
		if err := os.MkdirAll(realGit, 0o750); err != nil {
			t.Fatal(err)
		}
		repo := filepath.Join(base, "repo")
		if err := os.MkdirAll(repo, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realGit, filepath.Join(repo, ".git")); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadGitIndexPaths(repo); err == nil {
			t.Fatal("expected error when .git is a symlink even if index is absent")
		}
	})

	t.Run("regular file .git", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: ../real\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadGitIndexPaths(repo); err == nil {
			t.Fatal("expected error when .git is a regular file")
		}
	})

	t.Run("dangling symlink .git/index", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(repo, "missing-index"), filepath.Join(repo, ".git", "index")); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadGitIndexPaths(repo); err == nil {
			t.Fatal("expected error when .git/index is a dangling symlink")
		}
	})

	t.Run("real .git dir with no index returns nil", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o750); err != nil {
			t.Fatal(err)
		}
		paths, err := ReadGitIndexPaths(repo)
		if err != nil {
			t.Fatalf("unexpected error for empty real .git dir: %v", err)
		}
		if len(paths) != 0 {
			t.Fatalf("expected no tracked paths, got %v", paths)
		}
	})
}
