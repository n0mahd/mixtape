package store

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// OutsideInstruction describes an unmanaged global instruction file discovered in a
// harness directory (including T3 Code isolated Antigravity profiles).
type OutsideInstruction struct {
	Key           string
	Kind          kernel.HarnessKind
	Path          string
	Shown         string
	IsSymlink     bool
	ImportsGlobal bool
	HasSecret     bool
	Kept          bool
	Blocked       string
	OwnText       string
	Lines         uint32
	Size          uint64
}

// ScanOutsideInstructions scans every harness's global instruction files under
// srcs.Home for files not managed by Mixtape.
func ScanOutsideInstructions(srcs Sources, keep catalog.Keep) []OutsideInstruction {
	return ScanOutsideInstructionsForMachine(srcs, keep, "")
}

// ScanOutsideInstructionsForMachine scans global instruction files, applying
// machine-scoped keep rules when machine is non-empty.
func ScanOutsideInstructionsForMachine(srcs Sources, keep catalog.Keep, machine string) []OutsideInstruction {
	globalAgents := filepath.Join(srcs.Knowledge, "AGENTS.md")
	globalTargets := globalInstructionTargets(srcs.Home, srcs.Knowledge)
	var globalText string
	if globalBytes, err := readBoundedFile(globalAgents, catalog.MaxEditBytes); err == nil {
		globalText = string(globalBytes)
	}

	seenPaths := make(map[string]struct{})
	var out []OutsideInstruction

	checkPath := func(kind kernel.HarnessKind, full string) {
		clean := filepath.Clean(full)
		if _, dup := seenPaths[clean]; dup {
			return
		}
		seenPaths[clean] = struct{}{}

		fi, err := os.Lstat(full)
		if err != nil {
			return
		}
		shown := srcs.Display(full)
		isLink := fi.Mode()&os.ModeSymlink != 0
		if isLink {
			if isGlobalInstructionSymlink(full, globalTargets) {
				return
			}
			// Check whether target exists and is a regular file.
			if tfi, err := os.Stat(full); err != nil || !tfi.Mode().IsRegular() {
				return
			}
		} else if !fi.Mode().IsRegular() {
			return
		}

		ownText, blocked, importsGlobal, hasSecret, lines, size := inspectOutsideInstruction(srcs.Home, full, globalTargets, globalText, isLink)
		if blocked == "" && strings.TrimSpace(ownText) == "" {
			// File only imports or matches global AGENTS.md; nothing outside to bring in.
			return
		}
		kept := isKeptForMachine(keep, catalog.KeepInstruction, machine, shown)
		out = append(out, OutsideInstruction{
			Key:           catalog.KeepKey(catalog.KeepInstruction, shown),
			Kind:          kind,
			Path:          full,
			Shown:         shown,
			IsSymlink:     isLink,
			ImportsGlobal: importsGlobal,
			HasSecret:     hasSecret,
			Kept:          kept,
			Blocked:       blocked,
			OwnText:       ownText,
			Lines:         lines,
			Size:          size,
		})
	}

	for _, layout := range harness.Layouts() {
		kKind := harnessKindToKernel(layout.Kind)
		for _, rel := range layout.InstructionFiles {
			checkPath(kKind, filepath.Join(srcs.Home, filepath.FromSlash(rel)))
		}
	}

	// Also scan T3 Code isolated Antigravity profile directories for AGENTS.md / GEMINI.md.
	standaloneAGAgents := filepath.Join(srcs.Home, ".gemini", "config", "AGENTS.md")
	for _, cfgDir := range T3AntigravityConfigDirs(srcs.Home) {
		agAgents := filepath.Join(cfgDir, "AGENTS.md")
		if !SymlinkPointsToGlobal(agAgents, standaloneAGAgents) {
			checkPath(kernel.HarnessAntigravity, agAgents)
		}
		checkPath(kernel.HarnessAntigravity, filepath.Join(cfgDir, "GEMINI.md"))
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Shown < out[j].Shown
	})
	return out
}

// ReadOutsideInstructionOwnText reads an outside instruction file strictly anchored
// inside home (refusing symlinks along ancestors and target), strips Mixtape imports,
// and blocks if the text contains a secret or exceeds size limits.
func ReadOutsideInstructionOwnText(srcs Sources, fullPath string) (string, error) {
	ok, err := checkNoSymlinksUnder(srcs.Home, fullPath, false)
	if err != nil {
		return "", errors.New("instruction file path contains a symlink")
	}
	if !ok {
		return "", os.ErrNotExist
	}
	data, err := safefs.ReadBoundedRegular(fullPath, catalog.MaxEditBytes)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", errors.New("instruction file is not valid UTF-8")
	}
	globalTargets := globalInstructionTargets(srcs.Home, srcs.Knowledge)
	dir := filepath.Dir(fullPath)
	own := stripMixtapeImports(string(data), globalTargets, dir, srcs.Home)
	if secret.InScript(own) {
		return "", &userError{msg: "This file looks like it holds a key or token, so Mixtape won't bring it into git."}
	}
	return own, nil
}

func countTextLines(s string) uint32 {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n") + 1
	if strings.HasSuffix(s, "\n") {
		n--
	}
	if n < 0 {
		return 0
	}
	return uint32(n) // #nosec G115 -- bounded by MaxEditBytes
}

func inspectOutsideInstruction(home, full string, globalTargets []string, globalText string, isLink bool) (ownText, blocked string, importsGlobal, hasSecret bool, lines uint32, size uint64) {
	ok, err := checkNoSymlinksUnder(home, full, false)
	if err != nil || isLink {
		// Symlinked ancestor or symlink target: surface it as blocked rather than silently following.
		return "", "Symlinked instruction file; resolve it manually before bringing in", false, false, 0, 0
	}
	if !ok {
		return "", "", false, false, 0, 0
	}
	fi, err := os.Lstat(full)
	if err != nil || !fi.Mode().IsRegular() {
		return "", "", false, false, 0, 0
	}
	if fi.Size() > catalog.MaxEditBytes {
		return "", "File is larger than Mixtape's 512 KiB instruction limit", false, false, 0, uint64(fi.Size()) // #nosec G115 -- > MaxEditBytes implies positive
	}
	data, err := safefs.ReadBoundedRegular(full, catalog.MaxEditBytes)
	if err != nil {
		return "", "Could not read file", false, false, 0, 0
	}
	if !utf8.Valid(data) {
		return "", "File is not valid UTF-8 text", false, false, 0, uint64(len(data))
	}
	raw := string(data)
	dir := filepath.Dir(full)
	for _, line := range strings.Split(raw, "\n") {
		if isGlobalInstructionImportLine(line, globalTargets, dir, home) {
			importsGlobal = true
			break
		}
	}
	own := stripMixtapeImports(raw, globalTargets, dir, home)
	if strings.TrimSpace(own) == "" {
		return "", "", importsGlobal, false, 0, uint64(len(data))
	}
	lines = countTextLines(own)
	if globalText != "" && harness.Contained(own, globalText, func(line string) bool {
		return isGlobalInstructionImportLine(line, globalTargets, dir, home)
	}) {
		return "", "", importsGlobal, false, 0, uint64(len(data))
	}
	if _, found := secret.FirstLine(own); found || secret.InScript(own) {
		return "", secretBlockedMsg, importsGlobal, true, lines, uint64(len(data))
	}
	return own, "", importsGlobal, false, lines, uint64(len(data))
}

const secretBlockedMsg = "Holds what looks like a secret; secrets never go in git. Remove the secret first"

func stripMixtapeImports(text string, globalTargets []string, dir, home string) string {
	cleaned := text
	for _, tgt := range globalTargets {
		cleaned = harness.WithoutImportsOf(cleaned, tgt, dir, home)
	}
	lines := strings.Split(cleaned, "\n")
	var kept []string
	for _, line := range lines {
		if isGlobalInstructionImportLine(line, globalTargets, dir, home) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}
