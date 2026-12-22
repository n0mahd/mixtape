//go:build unix

package agents

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const museExternalID = "muse-local"

var (
	_ coreagents.Provider   = (*MuseLocalProvider)(nil)
	_ coreagents.Discoverer = (*MuseLocalProvider)(nil)
)

// MuseCollectOptions configures a symlink-hardened local Muse discovery or
// snapshot collection pass (typically targeting ~/.config/muse and optional
// ~/.local/share/muse/skills).
type MuseCollectOptions struct {
	// DataDir is the local Muse config directory (e.g., ~/.config/muse).
	DataDir string
	// ShareSkillDir optionally points to ~/.local/share/muse/skills.
	ShareSkillDir string
	// Machine is an optional machine label attached to discovered agent metadata.
	Machine string
	// Now optionally overrides wall-clock time (for deterministic tests).
	Now func() time.Time
}

// MuseLocalProvider implements coreagents.Provider and coreagents.Discoverer
// for local Muse (~/.config/muse) workspaces, supporting safe read-only pull
// and opt-in push strictly for managed Markdown files.
type MuseLocalProvider struct {
	DataDir       string
	ShareSkillDir string
	BackupDir     string
	Machine       string
	Now           func() time.Time
}

// Kind returns coreagents.ProviderMuse.
func (p *MuseLocalProvider) Kind() coreagents.ProviderKind {
	return coreagents.ProviderMuse
}

// Capabilities declares that local Muse supports both pull and opt-in push.
func (p *MuseLocalProvider) Capabilities() coreagents.ProviderCapabilities {
	return coreagents.ProviderCapabilities{
		CanPull: true,
		CanPush: true,
	}
}

// Discover probes the local Muse directory and returns bounded metadata without
// reading credentials, tracing logs, or session JSONL files.
func (p *MuseLocalProvider) Discover(ctx context.Context, cfg coreagents.WorkspaceConfig, _ *kernel.SecretString) ([]coreagents.DiscoveredAgent, error) {
	machine := p.Machine
	if machine == "" {
		machine = cfg.Machine
	}
	return DiscoverMuseAgents(ctx, MuseCollectOptions{
		DataDir:       p.DataDir,
		ShareSkillDir: p.ShareSkillDir,
		Machine:       machine,
		Now:           p.Now,
	})
}

// Fetch reads a bounded, symlink-refused, secret-scrubbed snapshot of ~/.config/muse/.
func (p *MuseLocalProvider) Fetch(ctx context.Context, cfg coreagents.WorkspaceConfig, _ *kernel.SecretString) (coreagents.RemoteSnapshot, error) {
	machine := p.Machine
	if machine == "" {
		machine = cfg.Machine
	}
	return CollectMuseSnapshot(ctx, MuseCollectOptions{
		DataDir:       p.DataDir,
		ShareSkillDir: p.ShareSkillDir,
		Machine:       machine,
		Now:           p.Now,
	})
}

// Push writes opt-in local Knowledge edits strictly to managed Muse Markdown
// paths (AGENTS.md and memory/*.md), refusing secrets, symlinks, non-regular
// files, settings.json, credentials, and all unmanaged paths.
func (p *MuseLocalProvider) Push(ctx context.Context, _ coreagents.WorkspaceConfig, _ *kernel.SecretString, files []coreagents.RemoteFile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanDataDir, err := cleanLocalAgentDir("muse", p.DataDir)
	if err != nil {
		return err
	}
	root, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDataDir)
	if openErr != nil {
		return fmt.Errorf("cannot open muse directory %s: %w", cleanDataDir, openErr)
	}
	defer closeQuiet(root)

	nowFn := p.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	nowUnix := nowFn().Unix()

	type plannedWrite struct {
		targetRel string
		content   string
	}
	writes := make([]plannedWrite, 0, len(files))
	seenTargets := make(map[string]struct{}, len(files))
	for _, rf := range files {
		if vErr := validatePushFileContent(rf); vErr != nil {
			return vErr
		}
		targetRel, mapErr := mapMusePushTarget(rf.RelPath)
		if mapErr != nil {
			return mapErr
		}
		lowerTarget := strings.ToLower(targetRel)
		if _, dup := seenTargets[lowerTarget]; dup {
			return fmt.Errorf("muse push contains duplicate target path %q", targetRel)
		}
		seenTargets[lowerTarget] = struct{}{}
		writes = append(writes, plannedWrite{targetRel: targetRel, content: rf.Content})
	}

	for _, w := range writes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := pushManagedMarkdownFile(root, p.BackupDir, "muse", nowUnix, w.targetRel, w.content); err != nil {
			return err
		}
	}
	return nil
}

// DiscoverMuseAgents inspects opts.DataDir (e.g., ~/.config/muse) and optional
// opts.ShareSkillDir via safefs.OpenRootNoSymlinkAncestors and returns metadata
// + aggregate counts without touching credentials, local-tracing/, or session JSONL logs.
func DiscoverMuseAgents(ctx context.Context, opts MuseCollectOptions) ([]coreagents.DiscoveredAgent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	detectedAt := nowFn().Unix()

	cleanDataDir, err := cleanLocalAgentDir("muse", opts.DataDir)
	if err != nil {
		return nil, err
	}
	root, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDataDir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot open muse directory %s: %w", cleanDataDir, openErr)
	}
	defer closeQuiet(root)

	hasMarker := false
	if info, lErr := root.Lstat("AGENTS.md"); lErr == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
		hasMarker = true
	}

	notesCount, memPresent := countMuseMemoryFiles(root)
	if memPresent {
		hasMarker = true
	}

	skills, _ := collectMuseSkills(root, opts.ShareSkillDir)
	if len(skills) > 0 {
		hasMarker = true
	}

	mcpCount := 0
	if rawSettings, rErr := root.ReadFileCapped("settings.json", coreagents.MaxConfigBytes); rErr == nil {
		hasMarker = true
		mcpCount = len(parseMuseSettingsMCPServers(rawSettings))
	}

	if !hasMarker {
		return nil, nil
	}

	return coreagents.SanitizeDiscoveredAgents([]coreagents.DiscoveredAgent{{
		Provider:      coreagents.ProviderMuse,
		ExternalID:    museExternalID,
		DisplayName:   "Muse",
		SuggestedSlug: coreagents.DeriveWorkspaceSlug("Muse", museExternalID, nil),
		Machine:       opts.Machine,
		NotesCount:    notesCount,
		SkillsCount:   len(skills),
		MCPCount:      mcpCount,
		CanPush:       true,
		DetectedAt:    detectedAt,
	}}), nil
}

// CollectMuseSnapshot performs a read-only, symlink-hardened collection of
// ~/.config/muse/ (AGENTS.md, memory/**/*.md, skills/ + optional
// ~/.local/share/muse/skills/ dir names, and non-secret settings.json mcpServers
// metadata), hard-excluding credentials, local-tracing/, session JSONL logs,
// env/header/token keys, and symlinks, and scrubbing all text via secret.RedactFailClosed.
func CollectMuseSnapshot(ctx context.Context, opts MuseCollectOptions) (coreagents.RemoteSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return coreagents.RemoteSnapshot{}, err
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	fetchedAt := nowFn().Unix()

	cleanDataDir, err := cleanLocalAgentDir("muse", opts.DataDir)
	if err != nil {
		return coreagents.RemoteSnapshot{}, err
	}
	root, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDataDir)
	if openErr != nil {
		return coreagents.RemoteSnapshot{}, fmt.Errorf("cannot open muse directory %s: %w", cleanDataDir, openErr)
	}
	defer closeQuiet(root)

	complete := true
	var files []coreagents.RemoteFile
	paths := newSnapshotPathTracker()
	addFile := func(relPath string, kind coreagents.WorkspaceFileKind, content string) {
		if len(files) >= coreagents.MaxFilesPerWorkspace {
			complete = false
			return
		}
		if coreagents.ValidateRemoteRelPath(relPath) != nil {
			complete = false
			return
		}
		if !paths.canAdd(relPath) {
			complete = false
			return
		}
		cleaned, wasTrunc, ok := finalizeMarkdownContent(content)
		if wasTrunc || !ok {
			complete = false
		}
		if !ok {
			return
		}
		paths.add(relPath)
		files = append(files, coreagents.RemoteFile{
			RelPath: relPath,
			Kind:    kind,
			Content: cleaned,
			SHA256:  coreagents.ContentSHA256(cleaned),
		})
	}

	// 1. AGENTS.md -> INSTRUCTIONS.md.
	rawMD, mdErr := root.ReadFileCapped("AGENTS.md", coreagents.MaxFileBytes)
	switch {
	case mdErr == nil:
		if utf8.Valid(rawMD) && !bytes.ContainsRune(rawMD, 0) {
			addFile(coreagents.InstructionsFile, coreagents.FileKindInstruction, string(rawMD))
		} else {
			complete = false
		}
	case errors.Is(mdErr, os.ErrNotExist):
		// Optional AGENTS.md absent.
	default:
		complete = false
	}

	// 2. memory/**/*.md -> memory/<rel>.md (excluding local-tracing, JSONL, credentials, symlinks).
	memFiles, memIncomplete := collectMarkdownSubtree(root, "memory", coreagents.MaxWorkspaceWalkDepth, isExcludedMuseName)
	if memIncomplete {
		complete = false
	}
	for _, f := range memFiles {
		addFile(coreagents.MemoryDir+"/"+f.relPath, coreagents.FileKindMemory, f.content)
	}

	// 3. skills/ and optional ~/.local/share/muse/skills/ directory names -> skills.md.
	skills, skillsIncomplete := collectMuseSkills(root, opts.ShareSkillDir)
	if skillsIncomplete {
		complete = false
	}
	if len(skills) > 0 {
		addFile(coreagents.SkillsDocFile, coreagents.FileKindSkills, renderSkillsMD(skills))
	}

	// 4. settings.json non-secret mcpServers metadata -> mcp-servers.md.
	// SECURITY INVARIANT: Never read credentials.json, ~/.supermemory-muse/credentials.json,
	// local-tracing/, session JSONL logs, or env/headers/token keys.
	rawSettings, setErr := root.ReadFileCapped("settings.json", coreagents.MaxConfigBytes)
	switch {
	case setErr == nil:
		if utf8.Valid(rawSettings) && !bytes.ContainsRune(rawSettings, 0) {
			mcps := parseMuseSettingsMCPServers(rawSettings)
			if len(mcps) > 0 {
				addFile(coreagents.MCPServersFile, coreagents.FileKindMCP, renderLocalMCPServersMD("Muse", mcps))
			}
		} else {
			complete = false
		}
	case errors.Is(setErr, os.ErrNotExist):
		// Optional settings.json absent.
	default:
		complete = false
	}

	slices.SortFunc(files, func(a, b coreagents.RemoteFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})

	snap := coreagents.RemoteSnapshot{
		Provider:          coreagents.ProviderMuse,
		ExternalID:        museExternalID,
		FetchedAt:         fetchedAt,
		CompleteInventory: complete,
		Files:             files,
	}
	if err := snap.Validate(); err != nil {
		return coreagents.RemoteSnapshot{}, fmt.Errorf("collected muse snapshot failed validation: %w", err)
	}
	return snap, nil
}

func isExcludedMuseName(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, ".") {
		return true
	}
	if lower == "local-tracing" || strings.HasSuffix(lower, ".jsonl") || strings.Contains(lower, "session") {
		return true
	}
	if strings.Contains(lower, "credential") || strings.Contains(lower, "secret") {
		return true
	}
	return false
}

func countMuseMemoryFiles(root *safefs.Root) (int, bool) {
	info, err := root.Lstat("memory")
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return 0, false
	}
	subRoot, openErr := root.OpenRoot("memory")
	if openErr != nil {
		return 0, false
	}
	defer closeQuiet(subRoot)

	count := 0
	var walk func(cur *safefs.Root, depth int)
	walk = func(cur *safefs.Root, depth int) {
		f, fErr := cur.OpenFile(".", os.O_RDONLY, 0)
		if fErr != nil {
			return
		}
		entries, rErr := f.ReadDir(-1)
		closeQuiet(f)
		if rErr != nil {
			return
		}
		for _, entry := range entries {
			name := entry.Name()
			if isExcludedMuseName(name) {
				continue
			}
			linfo, lErr := cur.Lstat(name)
			if lErr != nil || linfo.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if linfo.IsDir() {
				if depth < coreagents.MaxWorkspaceWalkDepth {
					if child, cErr := cur.OpenRoot(name); cErr == nil {
						walk(child, depth+1)
						closeQuiet(child)
					}
				}
				continue
			}
			if linfo.Mode().IsRegular() && len(name) > 3 && strings.EqualFold(name[len(name)-3:], ".md") {
				count++
				if count >= grokMaxWalkEntries {
					return
				}
			}
		}
	}
	walk(subRoot, 0)
	return count, true
}

func collectMuseSkills(root *safefs.Root, shareSkillDir string) ([]openbotSkillEntry, bool) {
	var (
		skills     []openbotSkillEntry
		incomplete bool
	)
	seen := make(map[string]struct{})
	addNames := func(names []string, source string) {
		for _, n := range names {
			key := strings.ToLower(n) + "|" + source
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			skills = append(skills, openbotSkillEntry{name: n, source: source})
		}
	}

	cfgSkills, cfgInc := readWorkspaceSkillNames(root, "skills")
	if cfgInc {
		incomplete = true
	}
	addNames(cfgSkills, "skills")

	if trimmed := strings.TrimSpace(shareSkillDir); trimmed != "" && !strings.ContainsRune(trimmed, 0) {
		cleanShare := filepath.Clean(trimmed)
		shareRoot, openErr := safefs.OpenRootNoSymlinkAncestors(cleanShare)
		switch {
		case openErr == nil:
			names, shareInc := readDirectSkillDirNames(shareRoot)
			closeQuiet(shareRoot)
			if shareInc {
				incomplete = true
			}
			addNames(names, "share/skills")
		case errors.Is(openErr, os.ErrNotExist):
			// Optional ~/.local/share/muse/skills absent.
		default:
			incomplete = true
		}
	}

	slices.SortFunc(skills, func(a, b openbotSkillEntry) int {
		if c := cmp.Compare(a.name, b.name); c != 0 {
			return c
		}
		return cmp.Compare(a.source, b.source)
	})
	return skills, incomplete
}

func readDirectSkillDirNames(dirRoot *safefs.Root) ([]string, bool) {
	f, err := dirRoot.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return nil, true
	}
	entries, readErr := f.ReadDir(-1)
	closeQuiet(f)
	if readErr != nil {
		return nil, true
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})
	var (
		names      []string
		incomplete bool
	)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || name == "skills-lock.json" {
			continue
		}
		linfo, lErr := dirRoot.Lstat(name)
		if lErr != nil || linfo.Mode()&os.ModeSymlink != 0 {
			incomplete = true
			continue
		}
		if !linfo.IsDir() {
			continue
		}
		if len(names) >= openbotMaxSkillsPerDir {
			incomplete = true
			break
		}
		names = append(names, name)
	}
	return names, incomplete
}

type museSettingsAllowlist struct {
	MCPServers map[string]museMCPServerAllowlist `json:"mcpServers"`
}

type museMCPServerAllowlist struct {
	Type      string `json:"type"`
	Transport string `json:"transport"`
	URL       string `json:"url"`
	ServerURL string `json:"serverUrl"`
	HTTPURL   string `json:"httpUrl"`
	Command   string `json:"command"`
	Enabled   *bool  `json:"enabled"`
	Disabled  *bool  `json:"disabled"`
}

// parseMuseSettingsMCPServers extracts strictly non-secret mcpServers metadata
// from ~/.config/muse/settings.json, dropping env, headers, args, tokens, and
// any credential keys at decode time.
func parseMuseSettingsMCPServers(raw []byte) []localMCPServerMeta {
	if len(raw) == 0 || len(raw) > coreagents.MaxConfigBytes {
		return nil
	}
	var doc museSettingsAllowlist
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.MCPServers) == 0 {
		return nil
	}
	out := make([]localMCPServerMeta, 0, len(doc.MCPServers))
	for name, srv := range doc.MCPServers {
		safeName := cleanSafeMetaValue(name)
		if safeName == "" {
			continue
		}
		urlStr := sanitizeMCPURL(firstNonEmpty(srv.URL, srv.ServerURL, srv.HTTPURL))
		cmdStr := cleanSafeMetaValue(srv.Command)
		transport := cleanSafeMetaValue(firstNonEmpty(srv.Transport, srv.Type))
		if transport == "" {
			switch {
			case urlStr != "":
				transport = "http"
			case cmdStr != "":
				transport = "stdio"
			}
		}
		enabled := ""
		switch {
		case srv.Enabled != nil:
			enabled = strconv.FormatBool(*srv.Enabled)
		case srv.Disabled != nil:
			enabled = strconv.FormatBool(!*srv.Disabled)
		}
		out = append(out, localMCPServerMeta{
			name:      safeName,
			transport: transport,
			url:       urlStr,
			command:   cmdStr,
			enabled:   enabled,
		})
	}
	slices.SortFunc(out, func(a, b localMCPServerMeta) int {
		return cmp.Compare(a.name, b.name)
	})
	return out
}

func mapMusePushTarget(relPath string) (string, error) {
	if err := coreagents.ValidateRemoteRelPath(relPath); err != nil {
		return "", fmt.Errorf("muse push refused path %q: %w", relPath, err)
	}
	if relPath == coreagents.InstructionsFile || relPath == "AGENTS.md" {
		return "AGENTS.md", nil
	}
	if base, ok := strings.CutPrefix(relPath, "memory/"); ok {
		if err := validateSingleManagedMarkdownFilename(base); err != nil {
			return "", fmt.Errorf("muse push refused path %q: %w", relPath, err)
		}
		return "memory/" + base, nil
	}
	return "", fmt.Errorf("muse push only permits AGENTS.md and memory/*.md (refused %q)", relPath)
}
