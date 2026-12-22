//go:build unix

package store

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/safefs"
	"golang.org/x/sys/unix"
)

// LoadRoutines reads all backed-up routines under <knowledge>/routines/<slug>/
// with strict symlink refusal via safefs.OpenRootNoSymlinkAncestors and (dev, ino)
// verification, enforcing a bounded aggregate read budget, scanning PROMPT.md
// with scan.FormatMarkdown and optional gate.sh with scan.FormatCode, and
// returning deterministically sorted views alongside any non-fatal Problems.
func LoadRoutines(knowledge string) ([]routines.RoutineView, []catalog.Problem) {
	var bytesRead int64
	return loadRoutinesWith(knowledge, func(p string) string { return p }, nil, &bytesRead, catalogMaxSnapshotBytes)
}

func loadRoutinesWith(
	knowledge string,
	display func(string) string,
	cache *ReadCache,
	budget *int64,
	maxBytes int64,
) ([]routines.RoutineView, []catalog.Problem) {
	if budget == nil {
		var local int64
		budget = &local
	}
	if maxBytes <= 0 {
		maxBytes = catalogMaxSnapshotBytes
	}

	routinesDir := filepath.Join(knowledge, routines.RoutinesDir)
	info, err := os.Lstat(routinesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []catalog.Problem{{
			Path:    display(routinesDir),
			Message: fmt.Sprintf("can't open: %s", err),
		}}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, []catalog.Problem{{
			Path:    display(routinesDir),
			Message: "is a symlink; Mixtape doesn't follow links in the store",
		}}
	}
	if !info.IsDir() {
		return nil, []catalog.Problem{{
			Path:    display(routinesDir),
			Message: "skipped: not a directory",
		}}
	}

	rtRoot, err := safefs.OpenRootNoSymlinkAncestors(routinesDir)
	if err != nil {
		return nil, []catalog.Problem{{
			Path:    display(routinesDir),
			Message: fmt.Sprintf("can't open: %s", describeRootErr(err)),
		}}
	}
	defer closeQuiet(rtRoot)

	openedInfo, err := rtRoot.Lstat(".")
	if err != nil {
		return nil, []catalog.Problem{{
			Path:    display(routinesDir),
			Message: fmt.Sprintf("can't open: %s", describeRootErr(err)),
		}}
	}
	if !sameDeviceInode(info, openedInfo) {
		return nil, []catalog.Problem{{
			Path:    display(routinesDir),
			Message: "directory changed while opening",
		}}
	}

	f, err := rtRoot.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return nil, []catalog.Problem{{
			Path:    display(routinesDir),
			Message: fmt.Sprintf("can't list: %s", describeRootErr(err)),
		}}
	}
	entries, readErr := f.ReadDir(-1)
	closeQuiet(f)
	if readErr != nil {
		return nil, []catalog.Problem{{
			Path:    display(routinesDir),
			Message: fmt.Sprintf("can't list: %s", describeRootErr(readErr)),
		}}
	}

	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})

	var (
		views           []routines.RoutineView
		problems        []catalog.Problem
		budgetExhausted bool
	)
	addProblem := func(fullPath, msg string) {
		problems = append(problems, catalog.Problem{
			Path:    display(fullPath),
			Message: msg,
		})
	}
	noteBudgetExceeded := func(fullPath string) {
		if !budgetExhausted {
			budgetExhausted = true
			addProblem(fullPath, "skipped: the store is over Mixtape's read budget")
		}
	}

	dirCount := 0
	for _, entry := range entries {
		if budgetExhausted {
			break
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		shown := filepath.Join(routinesDir, name)
		linfo, lErr := rtRoot.Lstat(name)
		if lErr != nil {
			if !errors.Is(lErr, os.ErrNotExist) {
				addProblem(shown, fmt.Sprintf("can't stat: %s", describeRootErr(lErr)))
			}
			continue
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			addProblem(shown, "is a symlink; Mixtape doesn't follow links in the store")
			continue
		}
		if !linfo.IsDir() {
			continue
		}
		if *budget >= maxBytes {
			noteBudgetExceeded(shown)
			break
		}
		dirCount++
		if dirCount > routines.MaxRoutines {
			addProblem(routinesDir, fmt.Sprintf("only the first %d routines are read", routines.MaxRoutines))
			break
		}
		slug, slugErr := kernel.NewSlug(name)
		if slugErr != nil {
			addProblem(shown, "routine folder name must be lowercase a-z, 0-9 and hyphens")
			continue
		}
		view, ok := loadOneRoutine(shown, slug, linfo, display, cache, budget, maxBytes, &budgetExhausted, noteBudgetExceeded, addProblem)
		if ok {
			views = append(views, view)
		}
	}

	slices.SortFunc(views, func(a, b routines.RoutineView) int {
		return cmp.Compare(string(a.Config.Slug), string(b.Config.Slug))
	})
	return views, problems
}

func loadOneRoutine(
	rtPath string,
	slug kernel.Slug,
	expectedDirInfo os.FileInfo,
	display func(string) string,
	cache *ReadCache,
	budget *int64,
	maxBytes int64,
	budgetExhausted *bool,
	noteBudgetExceeded func(fullPath string),
	addProblem func(fullPath, msg string),
) (routines.RoutineView, bool) {
	cfgPath := filepath.Join(rtPath, routines.ConfigFile)
	if *budgetExhausted || *budget >= maxBytes {
		noteBudgetExceeded(cfgPath)
		return routines.RoutineView{}, false
	}

	folder, err := safefs.OpenRootNoSymlinkAncestors(rtPath)
	if err != nil {
		addProblem(rtPath, fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return routines.RoutineView{}, false
	}
	defer closeQuiet(folder)

	openedInfo, err := folder.Lstat(".")
	if err != nil {
		addProblem(rtPath, fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return routines.RoutineView{}, false
	}
	if !sameDeviceInode(expectedDirInfo, openedInfo) {
		addProblem(rtPath, "directory changed while opening")
		return routines.RoutineView{}, false
	}

	rawCfg, cfgOK := readRoutineFileText(folder, rtPath, routines.ConfigFile, int64(routines.MaxConfigBytes), false, budget, maxBytes, budgetExhausted, noteBudgetExceeded, addProblem)
	if !cfgOK {
		return routines.RoutineView{}, false
	}
	cfg, parseErr := routines.ParseRoutineConfig(slug, rawCfg)
	if parseErr != nil {
		addProblem(cfgPath, fmt.Sprintf("routine.toml isn't valid: %s", parseErr))
		return routines.RoutineView{}, false
	}

	promptText, promptOK := readRoutineFileText(folder, rtPath, routines.PromptFile, int64(routines.MaxPromptBytes), false, budget, maxBytes, budgetExhausted, noteBudgetExceeded, addProblem)
	if !promptOK {
		return routines.RoutineView{}, false
	}

	scanWith := func(text string, format scan.Format) []scan.Flag {
		if cache != nil {
			return cache.Scan(text, format)
		}
		return scan.Scan(text, format)
	}

	promptFlags := scanWith(promptText, scan.FormatMarkdown)
	promptFile := &routines.RoutineFile{
		RelPath: routines.PromptFile,
		Path:    display(filepath.Join(rtPath, routines.PromptFile)),
		Body:    kernel.NewUntrusted(promptText),
		SHA256:  routines.ContentSHA256(promptText),
		Flags:   promptFlags,
	}

	view := routines.RoutineView{
		Config:       cfg,
		Path:         display(rtPath),
		ConfigSHA256: routines.ContentSHA256(rawCfg),
		Prompt:       promptFile,
	}

	// Optional gate.sh: must be a non-symlink regular file stored non-executable (0644).
	gatePath := filepath.Join(rtPath, routines.GateScriptFile)
	if gInfo, gErr := folder.Lstat(routines.GateScriptFile); gErr == nil {
		switch {
		case gInfo.Mode()&os.ModeSymlink != 0:
			addProblem(gatePath, "is a symlink; Mixtape doesn't follow links in the store")
		case !gInfo.Mode().IsRegular():
			addProblem(gatePath, "skipped: not a regular file")
		case gInfo.Mode().Perm()&0o111 != 0:
			addProblem(gatePath, "gate.sh has executable permissions; backed-up gate scripts must be non-executable (0644)")
		default:
			if gateText, gateOK := readNonExecutableGateFile(folder, rtPath, gInfo, int64(routines.MaxGateScriptBytes), budget, maxBytes, budgetExhausted, noteBudgetExceeded, addProblem); gateOK {
				gateFlags := scanWith(gateText, scan.FormatCode)
				view.GateScript = &routines.RoutineFile{
					RelPath: routines.GateScriptFile,
					Path:    display(gatePath),
					Body:    kernel.NewUntrusted(gateText),
					SHA256:  routines.ContentSHA256(gateText),
					Flags:   gateFlags,
				}
			}
		}
	} else if !errors.Is(gErr, os.ErrNotExist) {
		addProblem(gatePath, fmt.Sprintf("can't stat: %s", describeRootErr(gErr)))
	}

	var combinedFlags []scan.Flag
	for _, fl := range promptFile.Flags {
		combinedFlags = append(combinedFlags, fl.InFile(routines.PromptFile))
	}
	if view.GateScript != nil {
		for _, fl := range view.GateScript.Flags {
			combinedFlags = append(combinedFlags, fl.InFile(routines.GateScriptFile))
		}
	}
	view.Flags = combinedFlags
	return view, true
}

func readNonExecutableGateFile(
	folder *safefs.Root,
	rtPath string,
	expectedInfo os.FileInfo,
	maxFileBytes int64,
	budget *int64,
	maxBytes int64,
	budgetExhausted *bool,
	noteBudgetExceeded func(fullPath string),
	addProblem func(fullPath, msg string),
) (string, bool) {
	fullPath := filepath.Join(rtPath, routines.GateScriptFile)
	if *budgetExhausted || *budget >= maxBytes {
		noteBudgetExceeded(fullPath)
		return "", false
	}
	rem := maxBytes - *budget
	capBytes := maxFileBytes
	budgetCapped := false
	if rem < capBytes {
		capBytes = rem
		budgetCapped = true
	}
	if expectedInfo.Size() > capBytes {
		if budgetCapped {
			noteBudgetExceeded(fullPath)
		} else {
			addProblem(fullPath, fmt.Sprintf("skipped: larger than %d bytes", maxFileBytes))
		}
		return "", false
	}

	f, openErr := folder.OpenFile(routines.GateScriptFile, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if openErr != nil {
		switch {
		case errors.Is(openErr, os.ErrNotExist):
			return "", false
		case errors.Is(openErr, unix.ELOOP):
			addProblem(fullPath, "is a symlink; Mixtape doesn't follow links in the store")
		default:
			addProblem(fullPath, fmt.Sprintf("can't read: %s", describeRootErr(openErr)))
		}
		return "", false
	}
	defer closeQuiet(f)

	finfo, statErr := f.Stat()
	if statErr != nil {
		addProblem(fullPath, fmt.Sprintf("can't stat: %s", describeRootErr(statErr)))
		return "", false
	}
	if !finfo.Mode().IsRegular() {
		addProblem(fullPath, "skipped: not a regular file")
		return "", false
	}
	if !sameDeviceInode(expectedInfo, finfo) {
		addProblem(fullPath, "file changed while opening")
		return "", false
	}
	if finfo.Mode().Perm()&0o111 != 0 {
		addProblem(fullPath, "gate.sh has executable permissions; backed-up gate scripts must be non-executable (0644)")
		return "", false
	}
	if finfo.Size() > capBytes {
		if budgetCapped {
			noteBudgetExceeded(fullPath)
		} else {
			addProblem(fullPath, fmt.Sprintf("skipped: larger than %d bytes", maxFileBytes))
		}
		return "", false
	}

	limit := int64(math.MaxInt64)
	if capBytes < math.MaxInt64 {
		limit = capBytes + 1
	}
	data, readErr := io.ReadAll(io.LimitReader(f, limit))
	if readErr != nil {
		addProblem(fullPath, fmt.Sprintf("can't read: %s", describeRootErr(readErr)))
		return "", false
	}
	if int64(len(data)) > capBytes {
		if budgetCapped {
			noteBudgetExceeded(fullPath)
		} else {
			addProblem(fullPath, fmt.Sprintf("skipped: larger than %d bytes", maxFileBytes))
		}
		return "", false
	}

	*budget += int64(len(data))
	if !utf8.Valid(data) {
		addProblem(fullPath, "can't read: file is not UTF-8")
		return "", false
	}
	text := string(data)
	if strings.ContainsRune(text, 0) {
		addProblem(fullPath, "can't read: file contains a NUL byte")
		return "", false
	}
	return text, true
}

func readRoutineFileText(
	folder *safefs.Root,
	rtPath string,
	relFile string,
	maxFileBytes int64,
	optional bool,
	budget *int64,
	maxBytes int64,
	budgetExhausted *bool,
	noteBudgetExceeded func(fullPath string),
	addProblem func(fullPath, msg string),
) (string, bool) {
	fullPath := filepath.Join(rtPath, relFile)
	if *budgetExhausted || *budget >= maxBytes {
		noteBudgetExceeded(fullPath)
		return "", false
	}
	rem := maxBytes - *budget
	capBytes := maxFileBytes
	budgetCapped := false
	if rem < capBytes {
		capBytes = rem
		budgetCapped = true
	}
	data, rErr := folder.ReadFileCapped(relFile, capBytes)
	if rErr != nil {
		switch {
		case errors.Is(rErr, os.ErrNotExist) && optional:
			return "", false
		case errors.Is(rErr, os.ErrNotExist):
			addProblem(rtPath, fmt.Sprintf("folder has no %s", relFile))
		case errors.Is(rErr, safefs.ErrSymlink):
			addProblem(fullPath, "is a symlink; Mixtape doesn't follow links in the store")
		case errors.Is(rErr, safefs.ErrTooLarge):
			if budgetCapped {
				noteBudgetExceeded(fullPath)
			} else {
				addProblem(fullPath, fmt.Sprintf("skipped: larger than %d bytes", maxFileBytes))
			}
		case errors.Is(rErr, safefs.ErrNotRegular):
			addProblem(fullPath, "skipped: not a regular file")
		default:
			addProblem(fullPath, fmt.Sprintf("can't read: %s", describeRootErr(rErr)))
		}
		return "", false
	}
	*budget += int64(len(data))
	if !utf8.Valid(data) {
		addProblem(fullPath, "can't read: file is not UTF-8")
		return "", false
	}
	text := string(data)
	if strings.ContainsRune(text, 0) {
		addProblem(fullPath, "can't read: file contains a NUL byte")
		return "", false
	}
	return text, true
}
