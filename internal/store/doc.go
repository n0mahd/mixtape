//go:build unix

// Package store implements Mixtape's filesystem and persistence adapters:
// reading the Knowledge, public skills, and project repositories through
// capability-scoped safefs roots, transactional git-backed changes with
// error and panic rollback, outside harness discovery, local instruction and
// project skill bridges, pre-send update review, skills CLI lockfiles, the
// ArtifactStore adapter + APFS-safe read-only ArtifactMirror, and the
// ephemeral Live Work Board FS store.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Project is a registered project repository whose skills and instructions Mixtape reads.
type Project struct {
	Name kernel.Slug
	Root string
}

// Sources locates the hub's repositories and the login's home directory.
type Sources struct {
	// Home is the login's home directory, used to display paths as ~/...
	Home string
	// Knowledge is the private Knowledge git repo (AGENTS.md, skills/, memory/, hooks/, agents/, mcp.toml).
	Knowledge string
	// PublicSkills is the optional public skills git repo. Empty when unconfigured.
	PublicSkills string
	// Projects holds all registered project repos.
	Projects []Project
}

// Display formats path with the login's home folder rendered as ~.
func (s Sources) Display(path string) string {
	if s.Home == "" {
		return path
	}
	rel, err := filepath.Rel(s.Home, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return path
	}
	if rel == "." {
		return "~"
	}
	return "~/" + filepath.ToSlash(rel)
}

// DiscoverProjects finds direct children of dir that are git repos containing
// AGENTS.md, CLAUDE.md, or .agents/. Folder names that are not valid slugs are
// returned as Problems.
func DiscoverProjects(dir string) ([]Project, []catalog.Problem) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	var projects []Project
	var problems []catalog.Problem
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		root := filepath.Join(dir, entry.Name())
		if !pathExists(filepath.Join(root, ".git")) {
			continue
		}
		hasAgentFiles := false
		for _, marker := range [...]string{"AGENTS.md", "CLAUDE.md", ".agents"} {
			if pathExists(filepath.Join(root, marker)) {
				hasAgentFiles = true
				break
			}
		}
		if !hasAgentFiles {
			continue
		}
		slug, slugErr := kernel.NewSlug(entry.Name())
		if slugErr != nil {
			problems = append(problems, catalog.Problem{
				Path:    root,
				Message: fmt.Sprintf("project folder skipped: %s", slugErr),
			})
			continue
		}
		projects = append(projects, Project{Name: slug, Root: root})
	}
	slices.SortFunc(projects, func(a, b Project) int {
		return strings.Compare(string(a.Name), string(b.Name))
	})
	return projects, problems
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// SHA256Hex computes the lowercase 64-character hexadecimal SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// NormalizeMachineHostname normalizes a raw hostname string identically on macOS
// and Linux: trims whitespace, lowercases, strips trailing '.' and '.local',
// returning ("", false) when empty.
func NormalizeMachineHostname(raw string) (string, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	noDot := strings.TrimRight(trimmed, ".")
	stripped := strings.TrimSpace(strings.TrimSuffix(noDot, ".local"))
	if stripped == "" {
		return "", false
	}
	return stripped, true
}

// MachineHostnameOr resolves this machine's normalized short hostname across
// Linux and macOS using the shared fallback chain:
// 1. /proc/sys/kernel/hostname
// 2. /etc/hostname
// 3. hostname -s (and /bin/hostname -s)
// 4. fallback
func MachineHostnameOr(fallback string) string {
	for _, p := range [...]string{"/proc/sys/kernel/hostname", "/etc/hostname"} {
		//nolint:gosec // G304: fixed system hostname paths.
		if raw, err := os.ReadFile(p); err == nil {
			if name, ok := NormalizeMachineHostname(string(raw)); ok {
				return name
			}
		}
	}
	for _, bin := range [...]string{"hostname", "/bin/hostname"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		//nolint:gosec // G204: fixed allowlisted hostname binary.
		out, err := exec.CommandContext(ctx, bin, "-s").Output()
		cancel()
		if err == nil {
			if name, ok := NormalizeMachineHostname(string(out)); ok {
				return name
			}
		}
	}
	return fallback
}

// MachineHostname resolves this machine's normalized short hostname, falling back to "hub".
func MachineHostname() string {
	return MachineHostnameOr("hub")
}

// harnessKindToKernel converts harness.Kind to kernel.HarnessKind.
func harnessKindToKernel(k harness.Kind) kernel.HarnessKind {
	switch k {
	case harness.HarnessClaudeCode:
		return kernel.HarnessClaudeCode
	case harness.HarnessCodex:
		return kernel.HarnessCodex
	case harness.HarnessOpenCode:
		return kernel.HarnessOpenCode
	case harness.HarnessPi:
		return kernel.HarnessPi
	case harness.HarnessAntigravity:
		return kernel.HarnessAntigravity
	case harness.HarnessAmp:
		return kernel.HarnessAmp
	case harness.HarnessMuse:
		return kernel.HarnessMuse
	case harness.HarnessGrok:
		return kernel.HarnessGrok
	case harness.HarnessCursor:
		return kernel.HarnessCursor
	case harness.HarnessGemini:
		return kernel.HarnessGemini
	case harness.HarnessCopilot:
		return kernel.HarnessCopilot
	case harness.HarnessKiro:
		return kernel.HarnessKiro
	case harness.HarnessT3:
		return kernel.HarnessT3
	case harness.HarnessHerdr:
		return kernel.HarnessHerdr
	case harness.HarnessClaudeDesktop:
		return kernel.HarnessClaudeDesktop
	}
	return kernel.HarnessClaudeCode
}

// kernelKindToHarness converts kernel.HarnessKind to harness.Kind.
func kernelKindToHarness(k kernel.HarnessKind) harness.Kind {
	switch k {
	case kernel.HarnessClaudeCode:
		return harness.HarnessClaudeCode
	case kernel.HarnessCodex:
		return harness.HarnessCodex
	case kernel.HarnessOpenCode:
		return harness.HarnessOpenCode
	case kernel.HarnessPi:
		return harness.HarnessPi
	case kernel.HarnessAntigravity:
		return harness.HarnessAntigravity
	case kernel.HarnessAmp:
		return harness.HarnessAmp
	case kernel.HarnessMuse:
		return harness.HarnessMuse
	case kernel.HarnessGrok:
		return harness.HarnessGrok
	case kernel.HarnessCursor:
		return harness.HarnessCursor
	case kernel.HarnessGemini:
		return harness.HarnessGemini
	case kernel.HarnessCopilot:
		return harness.HarnessCopilot
	case kernel.HarnessKiro:
		return harness.HarnessKiro
	case kernel.HarnessT3:
		return harness.HarnessT3
	case kernel.HarnessHerdr:
		return harness.HarnessHerdr
	case kernel.HarnessClaudeDesktop:
		return harness.HarnessClaudeDesktop
	}
	return harness.HarnessClaudeCode
}

func hookEventToHarness(e catalog.HookEvent) harness.HookEvent {
	switch e {
	case catalog.HookSessionStart:
		return harness.HookSessionStart
	case catalog.HookUserPrompt:
		return harness.HookUserPrompt
	case catalog.HookPreToolUse:
		return harness.HookPreToolUse
	case catalog.HookPostToolUse:
		return harness.HookPostToolUse
	case catalog.HookStop:
		return harness.HookStop
	}
	return harness.HookStop
}

func harnessHookEventToCatalog(e harness.HookEvent) catalog.HookEvent {
	switch e {
	case harness.HookSessionStart:
		return catalog.HookSessionStart
	case harness.HookUserPrompt:
		return catalog.HookUserPrompt
	case harness.HookPreToolUse:
		return catalog.HookPreToolUse
	case harness.HookPostToolUse:
		return catalog.HookPostToolUse
	case harness.HookStop:
		return catalog.HookStop
	}
	return catalog.HookStop
}

func defKindToHarness(k catalog.DefKind) harness.DefKind {
	switch k {
	case catalog.DefCommand:
		return harness.DefKindCommand
	case catalog.DefAgent:
		return harness.DefKindAgent
	}
	return harness.DefKindAgent
}

func closeQuiet(c interface{ Close() error }) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		return
	}
}

func removeQuiet(path string) {
	if err := os.Remove(path); err != nil {
		return
	}
}

func removeSealedQuiet(path string) {
	if err := safefs.RemoveSealedAll(path); err != nil {
		return
	}
}

func chmodQuiet(path string, mode fs.FileMode) {
	if err := os.Chmod(path, mode); err != nil {
		return
	}
}

func hashWrite(w io.Writer, b []byte) {
	if _, err := w.Write(b); err != nil {
		panic(err)
	}
}

func isTempName(name string) bool {
	_, ok := safefs.IsTempName(name)
	return ok
}

// checkNoSymlinksUnder verifies target is contained inside anchor and that no
// path component from anchor down to target (inclusive) is a symlink.
// When allowMissingLeaf is true, a missing final component returns (true, nil)
// as long as all existing parent components are real directories.
// When allowMissingLeaf is false, any missing component returns (false, nil).
func checkNoSymlinksUnder(anchor, target string, allowMissingLeaf bool) (bool, error) {
	rel, err := filepath.Rel(anchor, target)
	if err != nil {
		return false, err
	}
	slash := filepath.ToSlash(rel)
	if slash == ".." || strings.HasPrefix(slash, "../") || filepath.IsAbs(rel) {
		return false, errors.New("path escapes anchor directory")
	}
	// Check anchor itself.
	afi, err := os.Lstat(anchor)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if afi.Mode()&os.ModeSymlink != 0 || !afi.IsDir() {
		return false, errors.New("anchor is a symlink or not a directory")
	}
	if slash == "." || slash == "" {
		return true, nil
	}
	parts := strings.Split(slash, "/")
	cur := anchor
	for i, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		isLast := i == len(parts)-1
		fi, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				if isLast && allowMissingLeaf {
					return true, nil
				}
				return false, nil
			}
			return false, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return false, errors.New("symlink encountered along path")
		}
		if !isLast && !fi.IsDir() {
			return false, errors.New("intermediate path component is not a directory")
		}
	}
	return true, nil
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s is not a real directory", dir)
	}
	return os.Chmod(dir, 0o700) // #nosec G302 -- directory requires 0700 execute bit
}

func isRegularNoSymlink(path string) (fs.FileInfo, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, false
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, false
	}
	return info, true
}
