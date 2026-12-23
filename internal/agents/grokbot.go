//go:build unix

package agents

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	grokBotExternalID  = "grok-local"
	grokMaxWalkEntries = 500
)

var (
	_ coreagents.Provider   = (*GrokBotLocalProvider)(nil)
	_ coreagents.Discoverer = (*GrokBotLocalProvider)(nil)
)

// GrokBotCollectOptions configures a symlink-hardened local Grok Build
// discovery or snapshot collection pass (typically targeting ~/.grok).
type GrokBotCollectOptions struct {
	// DataDir is the local Grok Build directory (e.g., ~/.grok).
	DataDir string
	// Machine is an optional machine label attached to discovered agent metadata.
	Machine string
	// Now optionally overrides wall-clock time (for deterministic tests).
	Now func() time.Time
}

// GrokBotLocalProvider implements coreagents.Provider and coreagents.Discoverer
// for local Grok Build (~/.grok) workspaces, supporting safe read-only pull
// and opt-in push strictly for managed Markdown files.
type GrokBotLocalProvider struct {
	DataDir   string
	BackupDir string
	Machine   string
	Now       func() time.Time
}

// Kind returns coreagents.ProviderGrokBot.
func (p *GrokBotLocalProvider) Kind() coreagents.ProviderKind {
	return coreagents.ProviderGrokBot
}

// Capabilities declares that local GrokBot supports both pull and opt-in push.
func (p *GrokBotLocalProvider) Capabilities() coreagents.ProviderCapabilities {
	return coreagents.ProviderCapabilities{
		CanPull: true,
		CanPush: true,
	}
}

// Discover probes the local Grok Build directory and returns bounded metadata
// without reading sensitive files or credentials.
func (p *GrokBotLocalProvider) Discover(ctx context.Context, cfg coreagents.WorkspaceConfig, _ *kernel.SecretString) ([]coreagents.DiscoveredAgent, error) {
	machine := p.Machine
	if machine == "" {
		machine = cfg.Machine
	}
	return DiscoverGrokBotAgents(ctx, GrokBotCollectOptions{
		DataDir: p.DataDir,
		Machine: machine,
		Now:     p.Now,
	})
}

// Fetch reads a bounded, symlink-refused, secret-scrubbed snapshot of ~/.grok/.
func (p *GrokBotLocalProvider) Fetch(ctx context.Context, cfg coreagents.WorkspaceConfig, _ *kernel.SecretString) (coreagents.RemoteSnapshot, error) {
	machine := p.Machine
	if machine == "" {
		machine = cfg.Machine
	}
	return CollectGrokBotSnapshot(ctx, GrokBotCollectOptions{
		DataDir: p.DataDir,
		Machine: machine,
		Now:     p.Now,
	})
}

// Push writes opt-in local Knowledge edits strictly to managed Grok Build
// Markdown paths (AGENTS.md, memory/*.md, rules/*.md), refusing secrets,
// symlinks, non-regular files, config.toml, mcp_credentials.json, and all
// unmanaged paths.
func (p *GrokBotLocalProvider) Push(ctx context.Context, _ coreagents.WorkspaceConfig, _ *kernel.SecretString, files []coreagents.RemoteFile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanDataDir, err := cleanLocalAgentDir("grokbot", p.DataDir)
	if err != nil {
		return err
	}
	root, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDataDir)
	if openErr != nil {
		return fmt.Errorf("cannot open grokbot directory %s: %w", cleanDataDir, openErr)
	}
	defer closeQuiet(root)

	nowFn := p.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	nowUnix := nowFn().Unix()

	// Validate every file up front before writing anything.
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
		targetRel, mapErr := mapGrokBotPushTarget(rf.RelPath)
		if mapErr != nil {
			return mapErr
		}
		lowerTarget := strings.ToLower(targetRel)
		if _, dup := seenTargets[lowerTarget]; dup {
			return fmt.Errorf("grokbot push contains duplicate target path %q", targetRel)
		}
		seenTargets[lowerTarget] = struct{}{}
		writes = append(writes, plannedWrite{targetRel: targetRel, content: rf.Content})
	}

	for _, w := range writes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := pushManagedMarkdownFile(root, p.BackupDir, "grokbot", nowUnix, w.targetRel, w.content); err != nil {
			return err
		}
	}
	return nil
}

// DiscoverGrokBotAgents inspects opts.DataDir (e.g., ~/.grok) via
// safefs.OpenRootNoSymlinkAncestors and returns metadata + aggregate counts
// without reading credentials or sockets.
func DiscoverGrokBotAgents(ctx context.Context, opts GrokBotCollectOptions) ([]coreagents.DiscoveredAgent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	detectedAt := nowFn().Unix()

	cleanDataDir, err := cleanLocalAgentDir("grokbot", opts.DataDir)
	if err != nil {
		return nil, err
	}
	root, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDataDir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot open grokbot directory %s: %w", cleanDataDir, openErr)
	}
	defer closeQuiet(root)

	hasMarker := false
	for _, instr := range [...]string{"AGENTS.md", "Agents.md", "CLAUDE.md"} {
		if info, lErr := root.Lstat(instr); lErr == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
			hasMarker = true
			break
		}
	}

	notesCount := 0
	for _, spec := range [...]struct {
		sub      string
		maxDepth int
	}{
		{sub: "rules", maxDepth: 0},
		{sub: "memory", maxDepth: coreagents.MaxWorkspaceWalkDepth},
		{sub: "memory-v2", maxDepth: coreagents.MaxWorkspaceWalkDepth - 1},
		{sub: "agents", maxDepth: 0},
	} {
		c, present := countMarkdownFilesInSubdir(root, spec.sub, spec.maxDepth)
		if present {
			hasMarker = true
		}
		notesCount += c
	}

	skillNames, _ := readWorkspaceSkillNames(root, "skills")
	if len(skillNames) > 0 {
		hasMarker = true
	}

	mcpCount := 0
	if rawCfg, rErr := root.ReadFileCapped("config.toml", coreagents.MaxConfigBytes); rErr == nil {
		hasMarker = true
		mcpCount = len(parseGrokConfigMCPServers(string(rawCfg)))
	}

	if !hasMarker {
		return nil, nil
	}

	return coreagents.SanitizeDiscoveredAgents([]coreagents.DiscoveredAgent{{
		Provider:      coreagents.ProviderGrokBot,
		ExternalID:    grokBotExternalID,
		DisplayName:   "Grok Build",
		SuggestedSlug: coreagents.DeriveWorkspaceSlug("Grok Build", grokBotExternalID, nil),
		Machine:       opts.Machine,
		NotesCount:    notesCount,
		SkillsCount:   len(skillNames),
		MCPCount:      mcpCount,
		CanPush:       true,
		DetectedAt:    detectedAt,
	}}), nil
}

// CollectGrokBotSnapshot performs a read-only, symlink-hardened collection of
// ~/.grok/ (AGENTS.md/Agents.md/CLAUDE.md, rules/*.md, memory/ & memory-v2/**/*.md,
// agents/*.md, skills/ directory names, and non-secret [mcp_servers.*] metadata
// from config.toml), hard-excluding mcp_credentials.json, leader*.sock, .env*,
// symlinks, and credential keys, and scrubbing all text via secret.RedactFailClosed.
func CollectGrokBotSnapshot(ctx context.Context, opts GrokBotCollectOptions) (coreagents.RemoteSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return coreagents.RemoteSnapshot{}, err
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	fetchedAt := nowFn().Unix()

	cleanDataDir, err := cleanLocalAgentDir("grokbot", opts.DataDir)
	if err != nil {
		return coreagents.RemoteSnapshot{}, err
	}
	root, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDataDir)
	if openErr != nil {
		return coreagents.RemoteSnapshot{}, fmt.Errorf("cannot open grokbot directory %s: %w", cleanDataDir, openErr)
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

	// 1. Top-level instructions: AGENTS.md / Agents.md / CLAUDE.md (deduped by os.SameFile for APFS).
	instrDocs, instrIncomplete := collectGrokInstructionFiles(root)
	if instrIncomplete {
		complete = false
	}
	if len(instrDocs) > 0 {
		addFile(coreagents.InstructionsFile, coreagents.FileKindInstruction, instrDocs[0].content)
		for _, extra := range instrDocs[1:] {
			slug := sanitizeDocSlug(strings.TrimSuffix(extra.name, filepath.Ext(extra.name)), "extra-instructions")
			addFile(coreagents.MemoryDir+"/instructions-"+slug+".md", coreagents.FileKindMemory, extra.content)
		}
	}

	// 2. rules/*.md -> memory/rules/<name>.md (depth 1).
	rulesFiles, rulesIncomplete := collectMarkdownSubtree(root, "rules", 0, isExcludedGrokName)
	if rulesIncomplete {
		complete = false
	}
	for _, f := range rulesFiles {
		addFile(coreagents.MemoryDir+"/rules/"+f.relPath, coreagents.FileKindMemory, f.content)
	}

	// 3. memory/**/*.md -> memory/<rel>.md (depth <= MaxWorkspaceWalkDepth).
	memFiles, memIncomplete := collectMarkdownSubtree(root, "memory", coreagents.MaxWorkspaceWalkDepth, isExcludedGrokName)
	if memIncomplete {
		complete = false
	}
	for _, f := range memFiles {
		addFile(coreagents.MemoryDir+"/"+f.relPath, coreagents.FileKindMemory, f.content)
	}

	// 4. memory-v2/**/*.md -> memory/v2/<rel>.md (depth <= MaxWorkspaceWalkDepth - 1).
	memV2Files, memV2Incomplete := collectMarkdownSubtree(root, "memory-v2", coreagents.MaxWorkspaceWalkDepth-1, isExcludedGrokName)
	if memV2Incomplete {
		complete = false
	}
	for _, f := range memV2Files {
		addFile(coreagents.MemoryDir+"/v2/"+f.relPath, coreagents.FileKindMemory, f.content)
	}

	// 5. agents/*.md -> memory/agents/<name>.md (depth 1).
	agentDefs, agentDefsIncomplete := collectMarkdownSubtree(root, "agents", 0, isExcludedGrokName)
	if agentDefsIncomplete {
		complete = false
	}
	for _, f := range agentDefs {
		addFile(coreagents.MemoryDir+"/agents/"+f.relPath, coreagents.FileKindMemory, f.content)
	}

	// 6. skills/ directory names -> skills.md.
	skillNames, skillsIncomplete := readWorkspaceSkillNames(root, "skills")
	if skillsIncomplete {
		complete = false
	}
	if len(skillNames) > 0 {
		skills := make([]openbotSkillEntry, 0, len(skillNames))
		for _, n := range skillNames {
			skills = append(skills, openbotSkillEntry{name: n, source: "skills"})
		}
		addFile(coreagents.SkillsDocFile, coreagents.FileKindSkills, renderSkillsMD(skills))
	}

	// 7. config.toml non-secret [mcp_servers.*] metadata -> mcp-servers.md.
	// SECURITY INVARIANT: Never read mcp_credentials.json, leader*.sock, or env/header/token keys.
	rawCfg, cfgErr := root.ReadFileCapped("config.toml", coreagents.MaxConfigBytes)
	switch {
	case cfgErr == nil:
		if utf8.Valid(rawCfg) && !bytes.ContainsRune(rawCfg, 0) {
			mcps := parseGrokConfigMCPServers(string(rawCfg))
			if len(mcps) > 0 {
				addFile(coreagents.MCPServersFile, coreagents.FileKindMCP, renderLocalMCPServersMD("Grok Build", mcps))
			}
		} else {
			complete = false
		}
	case errors.Is(cfgErr, os.ErrNotExist):
		// Optional config.toml absent.
	default:
		complete = false
	}

	slices.SortFunc(files, func(a, b coreagents.RemoteFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})

	snap := coreagents.RemoteSnapshot{
		Provider:          coreagents.ProviderGrokBot,
		ExternalID:        grokBotExternalID,
		FetchedAt:         fetchedAt,
		CompleteInventory: complete,
		Files:             files,
	}
	if err := snap.Validate(); err != nil {
		return coreagents.RemoteSnapshot{}, fmt.Errorf("collected grokbot snapshot failed validation: %w", err)
	}
	return snap, nil
}

type namedMarkdown struct {
	name    string
	content string
}

func collectGrokInstructionFiles(root *safefs.Root) ([]namedMarkdown, bool) {
	candidates := [...]string{"AGENTS.md", "Agents.md", "CLAUDE.md"}
	var (
		docs       []namedMarkdown
		seenInfos  []fs.FileInfo
		incomplete bool
	)
	for _, name := range candidates {
		info, lErr := root.Lstat(name)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				continue
			}
			incomplete = true
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			incomplete = true
			continue
		}
		duplicateSameFile := false
		for _, prev := range seenInfos {
			if os.SameFile(prev, info) {
				duplicateSameFile = true
				break
			}
		}
		if duplicateSameFile {
			continue
		}
		raw, rErr := root.ReadFileCapped(name, coreagents.MaxFileBytes)
		if rErr != nil {
			incomplete = true
			continue
		}
		if !utf8.Valid(raw) || bytes.ContainsRune(raw, 0) {
			incomplete = true
			continue
		}
		seenInfos = append(seenInfos, info)
		docs = append(docs, namedMarkdown{name: name, content: string(raw)})
	}
	return docs, incomplete
}

func isExcludedGrokName(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, ".") {
		return true
	}
	if lower == "mcp_credentials.json" || strings.HasPrefix(lower, "leader") && strings.HasSuffix(lower, ".sock") {
		return true
	}
	if strings.Contains(lower, "credential") || strings.Contains(lower, "secret") {
		return true
	}
	return false
}

type localMCPServerMeta struct {
	name      string
	transport string
	url       string
	command   string
	enabled   string
}

// parseGrokConfigMCPServers extracts strictly non-secret metadata from
// `[mcp_servers.<name>]` sections in ~/.grok/config.toml. Subtables such as
// `[mcp_servers.<name>.env]` or `[mcp_servers.<name>.headers]` and secret-bearing
// keys are unconditionally skipped.
func parseGrokConfigMCPServers(raw string) []localMCPServerMeta {
	byName := make(map[string]*localMCPServerMeta)
	currentServer := ""

	for line := range strings.SplitSeq(raw, "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			currentServer = parseGrokMCPServerSectionHeader(trimmed)
			if currentServer != "" {
				if _, ok := byName[currentServer]; !ok {
					byName[currentServer] = &localMCPServerMeta{name: currentServer}
				}
			}
			continue
		}
		if currentServer == "" {
			continue
		}
		keyRaw, valRaw, hasEq := strings.Cut(trimmed, "=")
		if !hasEq {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(keyRaw))
		srv := byName[currentServer]
		switch key {
		case "transport", "type":
			if v, ok := parseSimpleTOMLStringValue(valRaw); ok {
				srv.transport = cleanSafeMetaValue(v)
			}
		case "url", "endpoint":
			if v, ok := parseSimpleTOMLStringValue(valRaw); ok {
				srv.url = sanitizeMCPURL(v)
			}
		case "command":
			if v, ok := parseSimpleTOMLStringValue(valRaw); ok {
				srv.command = cleanSafeMetaValue(v)
			}
		case "enabled":
			if b, ok := parseSimpleTOMLBoolValue(valRaw); ok {
				srv.enabled = strconv.FormatBool(b)
			}
		case "disabled":
			if b, ok := parseSimpleTOMLBoolValue(valRaw); ok {
				srv.enabled = strconv.FormatBool(!b)
			}
		default:
			// Ignore env, headers, http_headers, args, bearer_token_env_var, tokens, secrets, etc.
		}
	}

	out := make([]localMCPServerMeta, 0, len(byName))
	for _, srv := range byName {
		if srv.transport == "" {
			switch {
			case srv.url != "":
				srv.transport = "http"
			case srv.command != "":
				srv.transport = "stdio"
			}
		}
		out = append(out, *srv)
	}
	slices.SortFunc(out, func(a, b localMCPServerMeta) int {
		return cmp.Compare(a.name, b.name)
	})
	return out
}

func parseGrokMCPServerSectionHeader(line string) string {
	// Strip inline comment outside quotes.
	header := line
	if !strings.HasPrefix(header, "[") || strings.HasPrefix(header, "[[") {
		return ""
	}
	end := strings.IndexByte(header, ']')
	if end <= 1 {
		return ""
	}
	inner := strings.TrimSpace(header[1:end])
	rest, ok := strings.CutPrefix(inner, "mcp_servers.")
	if !ok || rest == "" {
		return ""
	}
	rest = strings.TrimSpace(rest)
	var name string
	switch {
	case strings.HasPrefix(rest, "\""):
		closeQ := strings.IndexByte(rest[1:], '"')
		if closeQ < 0 {
			return ""
		}
		// Reject subtables like [mcp_servers."foo".env]
		if strings.TrimSpace(rest[2+closeQ:]) != "" {
			return ""
		}
		name = rest[1 : 1+closeQ]
	case strings.HasPrefix(rest, "'"):
		closeQ := strings.IndexByte(rest[1:], '\'')
		if closeQ < 0 {
			return ""
		}
		if strings.TrimSpace(rest[2+closeQ:]) != "" {
			return ""
		}
		name = rest[1 : 1+closeQ]
	default:
		// Reject subtables like [mcp_servers.foo.env] or [mcp_servers.foo.headers]
		if strings.ContainsRune(rest, '.') {
			return ""
		}
		name = rest
	}
	return cleanSafeMetaValue(name)
}

func parseSimpleTOMLStringValue(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) < 2 {
		return "", false
	}
	quote := s[0]
	if quote != '"' && quote != '\'' {
		return "", false
	}
	var b strings.Builder
	escaped := false
	for i := 1; i < len(s); i++ {
		c := s[i]
		if quote == '"' && escaped {
			switch c {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '\\', '"':
				b.WriteByte(c)
			default:
				b.WriteByte(c)
			}
			escaped = false
			continue
		}
		if quote == '"' && c == '\\' {
			escaped = true
			continue
		}
		if c == quote {
			return b.String(), true
		}
		b.WriteByte(c)
	}
	return "", false
}

func parseSimpleTOMLBoolValue(raw string) (bool, bool) {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	switch s {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

func cleanSafeMetaValue(raw string) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if cleaned == "" {
		return ""
	}
	if _, hasSecret := secret.FirstLine(cleaned); hasSecret || secret.LooksLikeSecret(cleaned) {
		return ""
	}
	return cleaned
}

func renderLocalMCPServersMD(providerLabel string, rows []localMCPServerMeta) string {
	var b strings.Builder
	b.WriteString("# MCP Servers\n\n")
	fmt.Fprintf(&b, "_Read-only %s metadata inventory. Credentials, env vars, and headers are never read or backed up._\n\n", providerLabel)
	b.WriteString("| Name | Transport | Endpoint / Command | Enabled |\n")
	b.WriteString("|---|---|---|---|\n")
	for _, r := range rows {
		target := r.url
		if target == "" {
			target = r.command
		}
		if target == "" {
			target = "—"
		}
		transport := firstNonEmpty(r.transport, "—")
		enabled := firstNonEmpty(r.enabled, "—")
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n",
			cleanTableCell(r.name),
			cleanTableCell(transport),
			cleanTableCell(target),
			cleanTableCell(enabled),
		)
	}
	return b.String()
}

func mapGrokBotPushTarget(relPath string) (string, error) {
	if err := coreagents.ValidateRemoteRelPath(relPath); err != nil {
		return "", fmt.Errorf("grokbot push refused path %q: %w", relPath, err)
	}
	if relPath == coreagents.InstructionsFile || relPath == "AGENTS.md" {
		return "AGENTS.md", nil
	}
	if base, ok := strings.CutPrefix(relPath, "memory/"); ok {
		if ruleBase, isRule := strings.CutPrefix(base, "rules/"); isRule {
			if err := validateSingleManagedMarkdownFilename(ruleBase); err != nil {
				return "", fmt.Errorf("grokbot push refused path %q: %w", relPath, err)
			}
			return "rules/" + ruleBase, nil
		}
		if err := validateSingleManagedMarkdownFilename(base); err != nil {
			return "", fmt.Errorf("grokbot push refused path %q: %w", relPath, err)
		}
		return "memory/" + base, nil
	}
	if ruleBase, ok := strings.CutPrefix(relPath, "rules/"); ok {
		if err := validateSingleManagedMarkdownFilename(ruleBase); err != nil {
			return "", fmt.Errorf("grokbot push refused path %q: %w", relPath, err)
		}
		return "rules/" + ruleBase, nil
	}
	return "", fmt.Errorf("grokbot push only permits AGENTS.md, memory/*.md, and rules/*.md (refused %q)", relPath)
}

func validateSingleManagedMarkdownFilename(base string) error {
	if base == "" || strings.ContainsAny(base, `/\`) {
		return errors.New("nested subdirectories are not writable via push")
	}
	if strings.HasPrefix(base, ".") {
		return errors.New("hidden dotfiles are not writable via push")
	}
	if len(base) <= 3 || !strings.EqualFold(base[len(base)-3:], ".md") {
		return errors.New("only Markdown (.md) files are writable via push")
	}
	lower := strings.ToLower(base)
	if strings.Contains(lower, "credential") || strings.Contains(lower, "secret") {
		return errors.New("credential-named files are not writable via push")
	}
	return nil
}

func validatePushFileContent(rf coreagents.RemoteFile) error {
	if err := rf.Validate(); err != nil {
		return err
	}
	if line, hasSecret := secret.FirstLine(rf.Content); hasSecret {
		return fmt.Errorf("refused push of %s: line %d looks like a secret", rf.RelPath, line)
	}
	return nil
}

func hasDotDotSegment(raw string) bool {
	for _, seg := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isFilesystemRootPath(p string) bool {
	clean := filepath.Clean(p)
	if clean == "/" {
		return true
	}
	if abs, err := filepath.Abs(clean); err == nil && filepath.Dir(abs) == abs {
		return true
	}
	return false
}

func cleanLocalAgentDir(label, rawDir string) (string, error) {
	trimmed := strings.TrimSpace(rawDir)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("%s data directory is required", label)
	}
	if hasDotDotSegment(trimmed) {
		return "", fmt.Errorf("%w: refusing %s directory containing parent traversal", safefs.ErrPathEscapes, label)
	}
	cleaned := filepath.Clean(trimmed)
	if strings.HasPrefix(cleaned, "-") {
		return "", fmt.Errorf("refusing %s data directory starting with '-'", label)
	}
	if isFilesystemRootPath(cleaned) {
		return "", fmt.Errorf("refusing %s directory targeting filesystem root", label)
	}
	return cleaned, nil
}

type snapshotPathTracker struct {
	folded map[string]string
	dirs   map[string]string
}

func newSnapshotPathTracker() *snapshotPathTracker {
	return &snapshotPathTracker{
		folded: make(map[string]string),
		dirs:   make(map[string]string),
	}
}

func (t *snapshotPathTracker) canAdd(relPath string) bool {
	lower := strings.ToLower(relPath)
	if _, dup := t.folded[lower]; dup {
		return false
	}
	if _, col := t.dirs[lower]; col {
		return false
	}
	for i := range len(relPath) {
		if relPath[i] != '/' {
			continue
		}
		dir := relPath[:i]
		key := strings.ToLower(dir)
		if _, col := t.folded[key]; col {
			return false
		}
		if existing, col := t.dirs[key]; col && existing != dir {
			return false
		}
	}
	return true
}

func (t *snapshotPathTracker) add(relPath string) {
	lower := strings.ToLower(relPath)
	for i := range len(relPath) {
		if relPath[i] != '/' {
			continue
		}
		dir := relPath[:i]
		key := strings.ToLower(dir)
		if _, exists := t.dirs[key]; !exists {
			t.dirs[key] = dir
		}
	}
	t.folded[lower] = relPath
}

func ensureSubdirInRoot(root *safefs.Root, relDir string, perm fs.FileMode) error {
	if relDir == "" || relDir == "." {
		return nil
	}
	parts := strings.Split(relDir, "/")
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		info, err := root.Lstat(prefix)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if mkErr := root.MkdirAll(relDir, perm); mkErr != nil {
					return fmt.Errorf("create %s directory: %w", relDir, mkErr)
				}
				return nil
			}
			return fmt.Errorf("inspect %s directory: %w", prefix, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: refusing symlinked directory %s", safefs.ErrSymlink, prefix)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: %s is not a directory", safefs.ErrNotDir, prefix)
		}
	}
	return nil
}

func ensureDirRootNoSymlinks(dir string, perm fs.FileMode) (*safefs.Root, error) {
	rawDir := strings.TrimSpace(dir)
	if rawDir == "" || strings.ContainsRune(rawDir, 0) {
		return nil, fmt.Errorf("%w: invalid backup directory", safefs.ErrInvalidPath)
	}
	if err := safefs.CheckNoSymlinksAlong(rawDir); err != nil {
		return nil, fmt.Errorf("refusing symlinked backup directory: %w", err)
	}
	cleanDir := filepath.Clean(rawDir)

	cur := cleanDir
	var missing []string
	for {
		ancRoot, err := safefs.OpenRootNoSymlinkAncestors(cur)
		if err == nil {
			if len(missing) == 0 {
				return ancRoot, nil
			}
			slices.Reverse(missing)
			rel := strings.Join(missing, "/")
			mkErr := ancRoot.MkdirAll(rel, perm)
			closeQuiet(ancRoot)
			if mkErr != nil {
				return nil, fmt.Errorf("create backup directory: %w", mkErr)
			}
			bRoot, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDir)
			if openErr != nil {
				return nil, fmt.Errorf("open backup directory: %w", openErr)
			}
			return bRoot, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("open backup directory: %w", err)
		}
		parent := filepath.Dir(cur)
		base := filepath.Base(cur)
		if parent == cur || base == "" || base == "." || base == "/" {
			return nil, fmt.Errorf("cannot locate existing ancestor for backup directory %s: %w", cleanDir, err)
		}
		missing = append(missing, base)
		cur = parent
	}
}

func pushManagedMarkdownFile(
	root *safefs.Root,
	backupDir string,
	provider string,
	nowUnix int64,
	targetRel string,
	content string,
) error {
	// Ensure parent subdirectories (when present) exist as real non-symlink directories
	// directly inside the already-pinned root.
	if slash := strings.LastIndexByte(targetRel, '/'); slash >= 0 {
		if err := ensureSubdirInRoot(root, targetRel[:slash], 0o750); err != nil {
			return err
		}
	}

	// Refuse writing over a symlink or non-regular file; backup existing differing regular file if requested.
	if info, lErr := root.Lstat(targetRel); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: refusing symlinked target %s", safefs.ErrSymlink, targetRel)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%w: refusing non-regular target %s", safefs.ErrNotRegular, targetRel)
		}
		if strings.TrimSpace(backupDir) != "" {
			existing, rErr := root.ReadFileCapped(targetRel, coreagents.MaxFileBytes)
			if rErr != nil {
				return fmt.Errorf("read existing %s before backup: %w", targetRel, rErr)
			}
			if string(existing) != content {
				if bErr := writeReplacedBackup(backupDir, provider, nowUnix, targetRel, existing); bErr != nil {
					return bErr
				}
			}
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return fmt.Errorf("inspect target %s: %w", targetRel, lErr)
	}

	if err := root.WriteAtomic(targetRel, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", targetRel, err)
	}
	return nil
}

func writeReplacedBackup(backupDir, provider string, nowUnix int64, targetRel string, existing []byte) error {
	bRoot, err := ensureDirRootNoSymlinks(backupDir, 0o700)
	if err != nil {
		return err
	}
	defer closeQuiet(bRoot)

	baseSubRel := filepath.ToSlash(filepath.Join(provider, strconv.FormatInt(nowUnix, 10), targetRel))
	if slash := strings.LastIndexByte(baseSubRel, '/'); slash >= 0 {
		if mkErr := ensureSubdirInRoot(bRoot, baseSubRel[:slash], 0o700); mkErr != nil {
			return fmt.Errorf("create backup subdir %s: %w", baseSubRel[:slash], mkErr)
		}
	}

	const maxBackupCollisions = 1000
	subRel := baseSubRel
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			subRel = baseSubRel + "." + strconv.Itoa(attempt)
		}
		info, lErr := bRoot.Lstat(subRel)
		if errors.Is(lErr, os.ErrNotExist) {
			break
		}
		if lErr != nil {
			return fmt.Errorf("inspect backup target %s: %w", subRel, lErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: refusing symlinked backup target %s", safefs.ErrSymlink, subRel)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%w: refusing non-regular backup target %s", safefs.ErrNotRegular, subRel)
		}
		if attempt >= maxBackupCollisions {
			return fmt.Errorf("too many backup collisions for %s", baseSubRel)
		}
	}

	if wErr := bRoot.WriteAtomic(subRel, existing, 0o600); wErr != nil {
		return fmt.Errorf("write backup for %s: %w", targetRel, wErr)
	}
	return nil
}

type collectedMarkdownFile struct {
	relPath string
	content string
}

func collectMarkdownSubtree(
	root *safefs.Root,
	subDir string,
	maxDepth int,
	isExcluded func(name string) bool,
) ([]collectedMarkdownFile, bool) {
	info, err := root.Lstat(subDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false
		}
		return nil, true
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, true
	}
	subRoot, openErr := root.OpenRoot(subDir)
	if openErr != nil {
		return nil, true
	}
	defer closeQuiet(subRoot)

	var (
		out        []collectedMarkdownFile
		incomplete bool
	)
	var walk func(cur *safefs.Root, prefix string, depth int)
	walk = func(cur *safefs.Root, prefix string, depth int) {
		f, fErr := cur.OpenFile(".", os.O_RDONLY, 0)
		if fErr != nil {
			incomplete = true
			return
		}
		entries, rErr := f.ReadDir(-1)
		closeQuiet(f)
		if rErr != nil {
			incomplete = true
			return
		}
		slices.SortFunc(entries, func(a, b os.DirEntry) int {
			return cmp.Compare(a.Name(), b.Name())
		})
		for _, entry := range entries {
			name := entry.Name()
			if isExcluded != nil && isExcluded(name) {
				continue
			}
			linfo, lErr := cur.Lstat(name)
			if lErr != nil {
				incomplete = true
				continue
			}
			if linfo.Mode()&os.ModeSymlink != 0 {
				incomplete = true
				continue
			}
			rel := name
			if prefix != "" {
				rel = prefix + "/" + name
			}
			if linfo.IsDir() {
				if depth >= maxDepth {
					incomplete = true
					continue
				}
				child, cErr := cur.OpenRoot(name)
				if cErr != nil {
					incomplete = true
					continue
				}
				walk(child, rel, depth+1)
				closeQuiet(child)
				continue
			}
			if !linfo.Mode().IsRegular() {
				continue
			}
			if len(name) <= 3 || !strings.EqualFold(name[len(name)-3:], ".md") {
				continue
			}
			if len(out) >= grokMaxWalkEntries {
				incomplete = true
				return
			}
			raw, readErr := cur.ReadFileCapped(name, coreagents.MaxFileBytes)
			if readErr != nil || !utf8.Valid(raw) || bytes.ContainsRune(raw, 0) {
				incomplete = true
				continue
			}
			out = append(out, collectedMarkdownFile{
				relPath: rel,
				content: string(raw),
			})
		}
	}

	walk(subRoot, "", 0)
	return out, incomplete
}

func countMarkdownFilesInSubdir(root *safefs.Root, subDir string, maxDepth int) (int, bool) {
	info, err := root.Lstat(subDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return 0, false
	}
	subRoot, openErr := root.OpenRoot(subDir)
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
			if strings.HasPrefix(name, ".") || isExcludedGrokName(name) {
				continue
			}
			linfo, lErr := cur.Lstat(name)
			if lErr != nil || linfo.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if linfo.IsDir() {
				if depth < maxDepth {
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
