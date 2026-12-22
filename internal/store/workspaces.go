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
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	maxWorkspacesCount    = 200
	maxWorkspaceWalkDepth = 4
)

// LoadWorkspaces reads all external agent workspaces under <knowledge>/workspaces/<slug>/
// with strict symlink refusal via safefs.OpenRootNoSymlinkAncestors and os.Root,
// scanning Markdown files with scan.Scan and returning deterministically sorted views
// alongside any non-fatal Problems.
func LoadWorkspaces(knowledge string) ([]agents.WorkspaceView, []catalog.Problem) {
	return loadWorkspacesWith(knowledge, func(p string) string { return p }, nil)
}

func loadWorkspacesWith(
	knowledge string,
	display func(string) string,
	cache *ReadCache,
) ([]agents.WorkspaceView, []catalog.Problem) {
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
		views    []agents.WorkspaceView
		problems []catalog.Problem
	)
	addProblem := func(fullPath, msg string) {
		problems = append(problems, catalog.Problem{
			Path:    display(fullPath),
			Message: msg,
		})
	}

	dirCount := 0
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		shown := filepath.Join(wsDir, name)
		typ := entry.Type()
		if typ&os.ModeSymlink != 0 {
			addProblem(shown, "is a symlink; Mixtape doesn't follow links in the store")
			continue
		}
		if !typ.IsDir() {
			continue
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
		view, ok := loadOneWorkspace(shown, slug, display, cache, addProblem)
		if ok {
			views = append(views, view)
		}
	}

	slices.SortFunc(views, func(a, b agents.WorkspaceView) int {
		return cmp.Compare(string(a.Config.Slug), string(b.Config.Slug))
	})
	return views, problems
}

func loadOneWorkspace(
	wsPath string,
	slug kernel.Slug,
	display func(string) string,
	cache *ReadCache,
	addProblem func(fullPath, msg string),
) (agents.WorkspaceView, bool) {
	folder, err := safefs.OpenRootNoSymlinkAncestors(wsPath)
	if err != nil {
		addProblem(wsPath, fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return agents.WorkspaceView{}, false
	}
	defer closeQuiet(folder)

	cfgPath := filepath.Join(wsPath, agents.WorkspaceConfigFile)
	rawCfg, cfgErr := folder.ReadFileCapped(agents.WorkspaceConfigFile, agents.MaxConfigBytes)
	if cfgErr != nil {
		switch {
		case errors.Is(cfgErr, os.ErrNotExist):
			addProblem(wsPath, "folder has no workspace.toml")
		case errors.Is(cfgErr, safefs.ErrSymlink):
			addProblem(cfgPath, "is a symlink; Mixtape doesn't follow links in the store")
		case errors.Is(cfgErr, safefs.ErrTooLarge):
			addProblem(cfgPath, fmt.Sprintf("skipped: larger than %d bytes", agents.MaxConfigBytes))
		default:
			addProblem(cfgPath, fmt.Sprintf("can't read: %s", describeRootErr(cfgErr)))
		}
		return agents.WorkspaceView{}, false
	}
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

	fileCount := 0
	hitLimit := false

	scanMD := func(text string) []scan.Flag {
		if cache != nil {
			return cache.Scan(text, scan.FormatMarkdown)
		}
		return scan.Scan(text, scan.FormatMarkdown)
	}

	readFile := func(relPath string, kind agents.WorkspaceFileKind, optional bool) (*agents.WorkspaceFile, bool) {
		if fileCount >= agents.MaxFilesPerWorkspace {
			if !hitLimit {
				hitLimit = true
				addProblem(wsPath, fmt.Sprintf("only the first %d workspace files are read", agents.MaxFilesPerWorkspace))
			}
			return nil, false
		}
		fullPath := filepath.Join(wsPath, filepath.FromSlash(relPath))
		data, rErr := folder.ReadFileCapped(relPath, agents.MaxFileBytes)
		if rErr != nil {
			switch {
			case errors.Is(rErr, os.ErrNotExist) && optional:
				return nil, false
			case errors.Is(rErr, safefs.ErrSymlink):
				addProblem(fullPath, "is a symlink; Mixtape doesn't follow links in the store")
			case errors.Is(rErr, safefs.ErrTooLarge):
				addProblem(fullPath, fmt.Sprintf("skipped: larger than %d bytes", agents.MaxFileBytes))
			case errors.Is(rErr, safefs.ErrNotRegular):
				addProblem(fullPath, "skipped: not a regular file")
			default:
				addProblem(fullPath, fmt.Sprintf("can't read: %s", describeRootErr(rErr)))
			}
			return nil, false
		}
		if !utf8.Valid(data) {
			addProblem(fullPath, "can't read: file is not UTF-8")
			return nil, false
		}
		text := string(data)
		if strings.ContainsRune(text, 0) {
			addProblem(fullPath, "can't read: file contains a NUL byte")
			return nil, false
		}
		fileCount++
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

	if wf, ok := readFile(agents.InstructionsFile, agents.FileKindInstruction, true); ok {
		view.Instructions = wf
	}
	if wf, ok := readFile(agents.MCPServersFile, agents.FileKindMCP, true); ok {
		view.MCPServers = wf
	}
	if wf, ok := readFile(agents.SkillsDocFile, agents.FileKindSkills, true); ok {
		view.SkillsDoc = wf
	}

	walkWorkspaceSubdir(folder, wsPath, agents.MemoryDir, 0, addProblem, func(relPath string) {
		if wf, ok := readFile(relPath, agents.FileKindMemory, false); ok {
			view.Memory = append(view.Memory, *wf)
		}
	})
	walkWorkspaceSubdir(folder, wsPath, agents.ChannelsDir, 0, addProblem, func(relPath string) {
		if wf, ok := readFile(relPath, agents.FileKindChannel, false); ok {
			view.Channels = append(view.Channels, *wf)
		}
	})

	// Load any extra visible top-level Markdown files safely.
	topFile, topErr := folder.OpenFile(".", os.O_RDONLY, 0)
	if topErr == nil {
		topEntries, listErr := topFile.ReadDir(-1)
		closeQuiet(topFile)
		if listErr == nil {
			slices.SortFunc(topEntries, func(a, b os.DirEntry) int {
				return cmp.Compare(a.Name(), b.Name())
			})
			for _, e := range topEntries {
				name := e.Name()
				if strings.HasPrefix(name, ".") {
					continue
				}
				if name == agents.WorkspaceConfigFile ||
					name == agents.InstructionsFile ||
					name == agents.MCPServersFile ||
					name == agents.SkillsDocFile ||
					name == agents.MemoryDir ||
					name == agents.ChannelsDir {
					continue
				}
				fullPath := filepath.Join(wsPath, name)
				typ := e.Type()
				if typ&os.ModeSymlink != 0 {
					addProblem(fullPath, "is a symlink; Mixtape doesn't follow links in the store")
					continue
				}
				if typ.IsDir() || !strings.HasSuffix(name, ".md") {
					continue
				}
				if wf, ok := readFile(name, agents.FileKindMeta, false); ok {
					view.ExtraFiles = append(view.ExtraFiles, *wf)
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
	addProblem func(fullPath, msg string),
	visit func(relPath string),
) {
	if depth > maxWorkspaceWalkDepth {
		return
	}
	fullDir := filepath.Join(wsPath, filepath.FromSlash(relDir))
	linfo, err := wsRoot.Lstat(relDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		addProblem(fullDir, fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		addProblem(fullDir, "is a symlink; Mixtape doesn't follow links in the store")
		return
	}
	if !linfo.IsDir() {
		addProblem(fullDir, "skipped: not a directory")
		return
	}

	subRoot, err := wsRoot.OpenRoot(relDir)
	if err != nil {
		addProblem(fullDir, fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return
	}
	defer closeQuiet(subRoot)

	f, err := subRoot.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		addProblem(fullDir, fmt.Sprintf("can't list: %s", describeRootErr(err)))
		return
	}
	entries, readErr := f.ReadDir(-1)
	closeQuiet(f)
	if readErr != nil {
		addProblem(fullDir, fmt.Sprintf("can't list: %s", describeRootErr(readErr)))
		return
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})

	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		childRel := relDir + "/" + name
		childFull := filepath.Join(wsPath, filepath.FromSlash(childRel))
		typ := e.Type()
		if typ&os.ModeSymlink != 0 {
			addProblem(childFull, "is a symlink; Mixtape doesn't follow links in the store")
			continue
		}
		if typ.IsDir() {
			walkWorkspaceSubdir(wsRoot, wsPath, childRel, depth+1, addProblem, visit)
			continue
		}
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		visit(childRel)
	}
}

func workspaceFileDisplayName(relPath string) string {
	base := relPath
	if idx := strings.LastIndexByte(relPath, '/'); idx >= 0 {
		base = relPath[idx+1:]
	}
	return strings.TrimSuffix(base, ".md")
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
	for i := range view.ExtraFiles {
		appendTagged(&view.ExtraFiles[i])
	}
	return out
}
