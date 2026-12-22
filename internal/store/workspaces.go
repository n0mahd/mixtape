//go:build unix

package store

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	maxWorkspacesCount      = 200
	maxWorkspaceWalkDepth   = agents.MaxWorkspaceWalkDepth
	maxWorkspaceWalkDirs    = 256
	maxWorkspaceWalkEntries = 4096
)

// LoadWorkspaces reads all external agent workspaces under <knowledge>/workspaces/<slug>/
// with strict symlink refusal via safefs.OpenRootNoSymlinkAncestors and os.Root,
// enforcing a bounded aggregate read budget, scanning Markdown files with scan.Scan,
// and returning deterministically sorted views alongside any non-fatal Problems.
func LoadWorkspaces(knowledge string) ([]agents.WorkspaceView, []catalog.Problem) {
	var bytesRead int64
	return loadWorkspacesWith(knowledge, func(p string) string { return p }, nil, &bytesRead, catalogMaxSnapshotBytes)
}

func loadWorkspacesWith(
	knowledge string,
	display func(string) string,
	cache *ReadCache,
	budget *int64,
	maxBytes int64,
) ([]agents.WorkspaceView, []catalog.Problem) {
	if budget == nil {
		var local int64
		budget = &local
	}
	if maxBytes <= 0 {
		maxBytes = catalogMaxSnapshotBytes
	}

	wsDir := filepath.Join(knowledge, agents.WorkspacesDir)
	info, err := os.Lstat(wsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []catalog.Problem{{
			Path:    display(wsDir),
			Message: fmt.Sprintf("can't open: %s", err),
		}}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, []catalog.Problem{{
			Path:    display(wsDir),
			Message: "is a symlink; Mixtape doesn't follow links in the store",
		}}
	}
	if !info.IsDir() {
		return nil, []catalog.Problem{{
			Path:    display(wsDir),
			Message: "skipped: not a directory",
		}}
	}

	wsRoot, err := safefs.OpenRootNoSymlinkAncestors(wsDir)
	if err != nil {
		return nil, []catalog.Problem{{
			Path:    display(wsDir),
			Message: fmt.Sprintf("can't open: %s", describeRootErr(err)),
		}}
	}
	defer closeQuiet(wsRoot)

	f, err := wsRoot.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return nil, []catalog.Problem{{
			Path:    display(wsDir),
			Message: fmt.Sprintf("can't list: %s", describeRootErr(err)),
		}}
	}
	entries, readErr := f.ReadDir(-1)
	closeQuiet(f)
	if readErr != nil {
		return nil, []catalog.Problem{{
			Path:    display(wsDir),
			Message: fmt.Sprintf("can't list: %s", describeRootErr(readErr)),
		}}
	}

	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})

	var (
		views           []agents.WorkspaceView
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
		shown := filepath.Join(wsDir, name)
		typ, tErr := resolveDirEntryType(wsRoot, name, entry.Type())
		if tErr != nil {
			if !errors.Is(tErr, os.ErrNotExist) {
				addProblem(shown, fmt.Sprintf("can't stat: %s", describeRootErr(tErr)))
			}
			continue
		}
		if typ&os.ModeSymlink != 0 {
			addProblem(shown, "is a symlink; Mixtape doesn't follow links in the store")
			continue
		}
		if !typ.IsDir() {
			continue
		}
		if *budget >= maxBytes {
			noteBudgetExceeded(shown)
			break
		}
		dirCount++
		if dirCount > maxWorkspacesCount {
			addProblem(wsDir, fmt.Sprintf("only the first %d workspaces are read", maxWorkspacesCount))
			break
		}
		slug, slugErr := kernel.NewSlug(name)
		if slugErr != nil {
			addProblem(shown, "workspace folder name must be lowercase a-z, 0-9 and hyphens")
			continue
		}
		view, ok := loadOneWorkspace(shown, slug, display, cache, budget, maxBytes, &budgetExhausted, noteBudgetExceeded, addProblem)
		if ok {
			views = append(views, view)
		}
	}

	slices.SortFunc(views, func(a, b agents.WorkspaceView) int {
		return cmp.Compare(string(a.Config.Slug), string(b.Config.Slug))
	})
	return views, problems
}

type workspaceWalkState struct {
	wsPath          string
	fileCount       int
	visitedDirs     int
	visitedEntries  int
	hitFileLimit    bool
	hitWalkLimit    bool
	budget          *int64
	maxBytes        int64
	budgetExhausted *bool
	noteBudget      func(fullPath string)
	addProblem      func(fullPath, msg string)
}

func (s *workspaceWalkState) stopped() bool {
	if s.hitFileLimit || s.hitWalkLimit {
		return true
	}
	if s.budgetExhausted != nil && *s.budgetExhausted {
		return true
	}
	return false
}

func (s *workspaceWalkState) hitFileCap() {
	if !s.hitFileLimit {
		s.hitFileLimit = true
		s.addProblem(s.wsPath, fmt.Sprintf("only the first %d workspace files are read", agents.MaxFilesPerWorkspace))
	}
}

func loadOneWorkspace(
	wsPath string,
	slug kernel.Slug,
	display func(string) string,
	cache *ReadCache,
	budget *int64,
	maxBytes int64,
	budgetExhausted *bool,
	noteBudgetExceeded func(fullPath string),
	addProblem func(fullPath, msg string),
) (agents.WorkspaceView, bool) {
	cfgPath := filepath.Join(wsPath, agents.WorkspaceConfigFile)
	if *budgetExhausted || *budget >= maxBytes {
		noteBudgetExceeded(cfgPath)
		return agents.WorkspaceView{}, false
	}

	folder, err := safefs.OpenRootNoSymlinkAncestors(wsPath)
	if err != nil {
		addProblem(wsPath, fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return agents.WorkspaceView{}, false
	}
	defer closeQuiet(folder)

	remaining := maxBytes - *budget
	cfgCap := int64(agents.MaxConfigBytes)
	cfgBudgetCapped := false
	if remaining < cfgCap {
		cfgCap = remaining
		cfgBudgetCapped = true
	}
	rawCfg, cfgErr := folder.ReadFileCapped(agents.WorkspaceConfigFile, cfgCap)
	if cfgErr != nil {
		switch {
		case errors.Is(cfgErr, os.ErrNotExist):
			addProblem(wsPath, "folder has no workspace.toml")
		case errors.Is(cfgErr, safefs.ErrSymlink):
			addProblem(cfgPath, "is a symlink; Mixtape doesn't follow links in the store")
		case errors.Is(cfgErr, safefs.ErrTooLarge):
			if cfgBudgetCapped {
				noteBudgetExceeded(cfgPath)
			} else {
				addProblem(cfgPath, fmt.Sprintf("skipped: larger than %d bytes", agents.MaxConfigBytes))
			}
		default:
			addProblem(cfgPath, fmt.Sprintf("can't read: %s", describeRootErr(cfgErr)))
		}
		return agents.WorkspaceView{}, false
	}
	*budget += int64(len(rawCfg))
	if !utf8.Valid(rawCfg) {
		addProblem(cfgPath, "can't read: file is not UTF-8")
		return agents.WorkspaceView{}, false
	}

	cfg, parseErr := agents.ParseWorkspaceConfig(slug, string(rawCfg))
	if parseErr != nil {
		addProblem(cfgPath, fmt.Sprintf("workspace.toml isn't valid: %s", parseErr))
		return agents.WorkspaceView{}, false
	}

	view := agents.WorkspaceView{
		Config: cfg,
		Path:   display(wsPath),
	}

	st := &workspaceWalkState{
		wsPath:          wsPath,
		budget:          budget,
		maxBytes:        maxBytes,
		budgetExhausted: budgetExhausted,
		noteBudget:      noteBudgetExceeded,
		addProblem:      addProblem,
	}

	scanMD := func(text string) []scan.Flag {
		if cache != nil {
			return cache.Scan(text, scan.FormatMarkdown)
		}
		return scan.Scan(text, scan.FormatMarkdown)
	}

	readFile := func(relPath string, kind agents.WorkspaceFileKind, optional bool) (*agents.WorkspaceFile, bool) {
		if st.fileCount >= agents.MaxFilesPerWorkspace {
			st.hitFileCap()
			return nil, false
		}
		fullPath := filepath.Join(wsPath, filepath.FromSlash(relPath))
		if *budgetExhausted || *budget >= maxBytes {
			noteBudgetExceeded(fullPath)
			return nil, false
		}
		rem := maxBytes - *budget
		fileCap := int64(agents.MaxFileBytes)
		budgetCapped := false
		if rem < fileCap {
			fileCap = rem
			budgetCapped = true
		}
		data, rErr := folder.ReadFileCapped(relPath, fileCap)
		if rErr != nil {
			switch {
			case errors.Is(rErr, os.ErrNotExist) && optional:
				return nil, false
			case errors.Is(rErr, safefs.ErrSymlink):
				addProblem(fullPath, "is a symlink; Mixtape doesn't follow links in the store")
			case errors.Is(rErr, safefs.ErrTooLarge):
				if budgetCapped {
					noteBudgetExceeded(fullPath)
				} else {
					addProblem(fullPath, fmt.Sprintf("skipped: larger than %d bytes", agents.MaxFileBytes))
				}
			case errors.Is(rErr, safefs.ErrNotRegular):
				addProblem(fullPath, "skipped: not a regular file")
			default:
				addProblem(fullPath, fmt.Sprintf("can't read: %s", describeRootErr(rErr)))
			}
			return nil, false
		}
		*budget += int64(len(data))
		if !utf8.Valid(data) {
			addProblem(fullPath, "can't read: file is not UTF-8")
			return nil, false
		}
		text := string(data)
		if strings.ContainsRune(text, 0) {
			addProblem(fullPath, "can't read: file contains a NUL byte")
			return nil, false
		}
		st.fileCount++
		flags := scanMD(text)
		wf := &agents.WorkspaceFile{
			RelPath: relPath,
			Name:    workspaceFileDisplayName(relPath),
			Path:    display(fullPath),
			Kind:    kind,
			Body:    kernel.NewUntrusted(kernel.Markdown(text)),
			SHA256:  agents.ContentSHA256(text),
			Flags:   flags,
		}
		return wf, true
	}

	if !st.stopped() {
		if wf, ok := readFile(agents.InstructionsFile, agents.FileKindInstruction, true); ok {
			view.Instructions = wf
		}
	}
	if !st.stopped() {
		if wf, ok := readFile(agents.MCPServersFile, agents.FileKindMCP, true); ok {
			view.MCPServers = wf
		}
	}
	if !st.stopped() {
		if wf, ok := readFile(agents.SkillsDocFile, agents.FileKindSkills, true); ok {
			view.SkillsDoc = wf
		}
	}

	if !st.stopped() {
		walkWorkspaceSubdir(folder, wsPath, agents.MemoryDir, 0, st, func(relPath string) {
			if wf, ok := readFile(relPath, agents.FileKindMemory, false); ok {
				view.Memory = append(view.Memory, *wf)
			}
		})
	}
	if !st.stopped() {
		walkWorkspaceSubdir(folder, wsPath, agents.ChannelsDir, 0, st, func(relPath string) {
			if wf, ok := readFile(relPath, agents.FileKindChannel, false); ok {
				view.Channels = append(view.Channels, *wf)
			}
		})
	}
	if !st.stopped() {
		walkWorkspaceSubdir(folder, wsPath, agents.RoutinesDir, 0, st, func(relPath string) {
			if wf, ok := readFile(relPath, agents.FileKindRoutine, false); ok {
				view.Routines = append(view.Routines, *wf)
			}
		})
	}

	// Load any extra visible top-level Markdown files safely.
	if !st.stopped() {
		topFile, topErr := folder.OpenFile(".", os.O_RDONLY, 0)
		if topErr == nil {
			topEntries, listErr := topFile.ReadDir(-1)
			closeQuiet(topFile)
			if listErr == nil {
				slices.SortFunc(topEntries, func(a, b os.DirEntry) int {
					return cmp.Compare(a.Name(), b.Name())
				})
				for _, e := range topEntries {
					if st.stopped() {
						break
					}
					if st.visitedEntries >= maxWorkspaceWalkEntries {
						st.hitWalkLimit = true
						addProblem(wsPath, fmt.Sprintf("workspace has more than %d entries; remaining entries skipped", maxWorkspaceWalkEntries))
						break
					}
					st.visitedEntries++
					name := e.Name()
					if strings.HasPrefix(name, ".") {
						continue
					}
					if name == agents.WorkspaceConfigFile ||
						name == agents.InstructionsFile ||
						(view.Instructions != nil && strings.EqualFold(name, agents.InstructionsFile)) ||
						name == agents.MCPServersFile ||
						(view.MCPServers != nil && strings.EqualFold(name, agents.MCPServersFile)) ||
						name == agents.SkillsDocFile ||
						(view.SkillsDoc != nil && strings.EqualFold(name, agents.SkillsDocFile)) ||
						name == agents.MemoryDir ||
						name == agents.ChannelsDir ||
						name == agents.RoutinesDir {
						continue
					}
					fullPath := filepath.Join(wsPath, name)
					typ, tErr := resolveDirEntryType(folder, name, e.Type())
					if tErr != nil {
						if !errors.Is(tErr, os.ErrNotExist) {
							addProblem(fullPath, fmt.Sprintf("can't stat: %s", describeRootErr(tErr)))
						}
						continue
					}
					if typ&os.ModeSymlink != 0 {
						addProblem(fullPath, "is a symlink; Mixtape doesn't follow links in the store")
						continue
					}
					if typ.IsDir() || !isMarkdownFileName(name) {
						continue
					}
					if wf, ok := readFile(name, agents.FileKindMeta, false); ok {
						view.ExtraFiles = append(view.ExtraFiles, *wf)
					}
				}
			}
		}
	}

	view.Sort()
	view.Flags = collectWorkspaceFlags(&view)
	return view, true
}

func walkWorkspaceSubdir(
	wsRoot *safefs.Root,
	wsPath string,
	relDir string,
	depth int,
	st *workspaceWalkState,
	visit func(relPath string),
) {
	if depth > maxWorkspaceWalkDepth || st.stopped() {
		return
	}
	if st.visitedDirs >= maxWorkspaceWalkDirs {
		st.hitWalkLimit = true
		st.addProblem(wsPath, fmt.Sprintf("workspace has more than %d directories; remaining entries skipped", maxWorkspaceWalkDirs))
		return
	}
	fullDir := filepath.Join(wsPath, filepath.FromSlash(relDir))
	linfo, err := wsRoot.Lstat(relDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		st.addProblem(fullDir, fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		st.addProblem(fullDir, "is a symlink; Mixtape doesn't follow links in the store")
		return
	}
	if !linfo.IsDir() {
		st.addProblem(fullDir, "skipped: not a directory")
		return
	}
	st.visitedDirs++

	subRoot, err := wsRoot.OpenRoot(relDir)
	if err != nil {
		st.addProblem(fullDir, fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return
	}
	defer closeQuiet(subRoot)

	// Re-verify (dev, ino) on the opened child root to prevent Lstat-to-OpenRoot races.
	openedInfo, err := subRoot.Lstat(".")
	if err != nil {
		st.addProblem(fullDir, fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return
	}
	if !sameDeviceInode(linfo, openedInfo) {
		st.addProblem(fullDir, "directory changed while opening")
		return
	}

	f, err := subRoot.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		st.addProblem(fullDir, fmt.Sprintf("can't list: %s", describeRootErr(err)))
		return
	}
	entries, readErr := f.ReadDir(-1)
	closeQuiet(f)
	if readErr != nil {
		st.addProblem(fullDir, fmt.Sprintf("can't list: %s", describeRootErr(readErr)))
		return
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})

	for _, e := range entries {
		if st.stopped() {
			return
		}
		if st.visitedEntries >= maxWorkspaceWalkEntries {
			st.hitWalkLimit = true
			st.addProblem(wsPath, fmt.Sprintf("workspace has more than %d entries; remaining entries skipped", maxWorkspaceWalkEntries))
			return
		}
		st.visitedEntries++

		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		childRel := relDir + "/" + name
		childFull := filepath.Join(wsPath, filepath.FromSlash(childRel))
		typ, tErr := resolveDirEntryType(subRoot, name, e.Type())
		if tErr != nil {
			if !errors.Is(tErr, os.ErrNotExist) {
				st.addProblem(childFull, fmt.Sprintf("can't stat: %s", describeRootErr(tErr)))
			}
			continue
		}
		if typ&os.ModeSymlink != 0 {
			st.addProblem(childFull, "is a symlink; Mixtape doesn't follow links in the store")
			continue
		}
		if typ.IsDir() {
			if st.fileCount >= agents.MaxFilesPerWorkspace {
				st.hitFileCap()
				return
			}
			if st.budget != nil && *st.budget >= st.maxBytes {
				st.noteBudget(childFull)
				return
			}
			walkWorkspaceSubdir(wsRoot, wsPath, childRel, depth+1, st, visit)
			if st.stopped() {
				return
			}
			continue
		}
		if !isMarkdownFileName(name) {
			continue
		}
		if st.fileCount >= agents.MaxFilesPerWorkspace {
			st.hitFileCap()
			return
		}
		if st.budget != nil && *st.budget >= st.maxBytes {
			st.noteBudget(childFull)
			return
		}
		visit(childRel)
		if st.stopped() {
			return
		}
	}
}

// resolveDirEntryType falls back to root.Lstat(name) when os.DirEntry.Type() == 0
// (e.g. DT_UNKNOWN on XFS/FUSE/NFS or regular files) so symlinks and directories
// are never misclassified.
func resolveDirEntryType(root *safefs.Root, name string, typ os.FileMode) (os.FileMode, error) {
	if typ != 0 {
		return typ, nil
	}
	info, err := root.Lstat(name)
	if err != nil {
		return 0, err
	}
	return info.Mode().Type(), nil
}

func sameDeviceInode(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	if !okA || !okB || sa == nil || sb == nil {
		return false
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino
}

func isMarkdownFileName(name string) bool {
	return len(name) > 3 && strings.EqualFold(name[len(name)-3:], ".md")
}

func workspaceFileDisplayName(relPath string) string {
	base := relPath
	if idx := strings.LastIndexByte(relPath, '/'); idx >= 0 {
		base = relPath[idx+1:]
	}
	if isMarkdownFileName(base) {
		return base[:len(base)-3]
	}
	return base
}

func collectWorkspaceFlags(view *agents.WorkspaceView) []scan.Flag {
	var out []scan.Flag
	appendTagged := func(wf *agents.WorkspaceFile) {
		if wf == nil || len(wf.Flags) == 0 {
			return
		}
		for _, fl := range wf.Flags {
			out = append(out, fl.InFile(wf.RelPath))
		}
	}
	appendTagged(view.Instructions)
	appendTagged(view.MCPServers)
	appendTagged(view.SkillsDoc)
	for i := range view.Memory {
		appendTagged(&view.Memory[i])
	}
	for i := range view.Channels {
		appendTagged(&view.Channels[i])
	}
	for i := range view.Routines {
		appendTagged(&view.Routines[i])
	}
	for i := range view.ExtraFiles {
		appendTagged(&view.ExtraFiles[i])
	}
	return out
}
