//go:build unix

package agents

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/cookies"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Execution and extraction bounds for the read-only OpenBot collector.
const (
	// DefaultSQLiteTimeout is the default wall-clock timeout for one sqlite3 query.
	DefaultSQLiteTimeout = 5 * time.Second
	// MaxSQLiteStdoutBytes caps stdout read from sqlite3 before aborting.
	MaxSQLiteStdoutBytes = 8 * 1024 * 1024
	maxSQLiteStderrBytes = 16 * 1024

	openbotDBFilename           = "openbot.db"
	openbotAgentsLimit          = 100
	openbotMemoriesLimit        = 200
	openbotChannelsLimit        = 200
	openbotMCPServersLimit      = 200
	openbotRoutinesLimit        = 200
	openbotRoutineTriggersLimit = 500
	openbotMaxBodyColChars      = 131072
	openbotMaxMetaColChars      = 512
	openbotMaxPromptColChars    = 131072
	openbotMaxAgentJSONChars    = 16384
	openbotMaxSkillsPerDir      = 500
	redactedLineMarker          = secret.DefaultRedactedLineMarker
)

var openbotDBSidecars = [...]string{
	openbotDBFilename + "-wal",
	openbotDBFilename + "-shm",
	openbotDBFilename + "-journal",
}

var (
	_ coreagents.Provider   = (*OpenBotProvider)(nil)
	_ coreagents.Discoverer = (*OpenBotProvider)(nil)

	// findSQLite3BinaryFn is overridden only in unit tests to simulate hosts with or without sqlite3.
	findSQLite3BinaryFn = FindSQLite3Binary
)

// OpenBotCollectOptions configures one read-only OpenBot snapshot collection pass.
type OpenBotCollectOptions struct {
	// DataDir is the OpenBot data directory holding openbot.db (and optionally workspace/).
	DataDir string
	// WorkspaceDir optionally points to the OpenBot workspace directory holding AGENTS.md
	// and .agents/skills or .claude/skills. When empty, checks <DataDir>/workspace and
	// falls back to <DataDir> only when <DataDir> does not look like a user home directory.
	WorkspaceDir string
	// ExternalID optionally filters collected agent/memory rows to one OpenBot agent ID.
	ExternalID string
	// DisplayName optionally helps auto-resolve a single agent_id from projection_agents
	// when ExternalID is empty (for auto-healing workspaces imported without external_id).
	DisplayName string
	// Slug optionally helps auto-resolve a single agent_id from projection_agents
	// when ExternalID is empty (matched case-insensitively against derived SuggestedSlug).
	Slug string
	// SQLite3Bin optionally overrides the sqlite3 executable path. When empty, the sqlite3
	// CLI is preferred when installed on disk and the pure-Go SQLite + WAL reader is used
	// automatically when sqlite3 is absent.
	SQLite3Bin string
	// Timeout overrides DefaultSQLiteTimeout when > 0.
	Timeout time.Duration
	// Now optionally overrides wall-clock time (for deterministic tests).
	Now func() time.Time
}

// OpenBotProvider implements coreagents.Provider for OpenBot workspaces,
// supporting full read-only backup pull and safe file-only two-way push
// strictly for INSTRUCTIONS.md -> <workspacePath>/AGENTS.md (or existing
// CLAUDE.md) without ever mutating openbot.db.
type OpenBotProvider struct {
	DataDir      string
	WorkspaceDir string
	BackupDir    string
	SQLite3Bin   string
	Timeout      time.Duration
	Now          func() time.Time
}

// Kind returns coreagents.ProviderOpenBot.
func (p *OpenBotProvider) Kind() coreagents.ProviderKind {
	return coreagents.ProviderOpenBot
}

// Capabilities declares OpenBot pull and safe file-only INSTRUCTIONS.md push.
func (p *OpenBotProvider) Capabilities() coreagents.ProviderCapabilities {
	return coreagents.ProviderCapabilities{
		CanPull: true,
		CanPush: true,
	}
}

// Fetch reads a bounded, secret-scrubbed, read-only snapshot from the configured OpenBot install.
func (p *OpenBotProvider) Fetch(ctx context.Context, cfg coreagents.WorkspaceConfig, _ *kernel.SecretString) (coreagents.RemoteSnapshot, error) {
	return CollectOpenBotSnapshot(ctx, OpenBotCollectOptions{
		DataDir:      p.DataDir,
		WorkspaceDir: p.WorkspaceDir,
		ExternalID:   cfg.ExternalID,
		DisplayName:  cfg.DisplayName,
		Slug:         string(cfg.Slug),
		SQLite3Bin:   p.SQLite3Bin,
		Timeout:      p.Timeout,
		Now:          p.Now,
	})
}

// Push writes opt-in local Knowledge edits strictly for INSTRUCTIONS.md to the
// OpenBot agent's real workspace instruction file (CLAUDE.md only if CLAUDE.md
// already exists and AGENTS.md does not; otherwise AGENTS.md), enforcing
// secret.FirstLine, symlink refusal, 0600 pre-overwrite backups, and strict
// openbot.db immutability. All other paths (memory/*, routines/*, channels/*,
// mcp-servers.md, skills.md, openbot.db) remain strictly read-only backup and
// are refused.
func (p *OpenBotProvider) Push(ctx context.Context, cfg coreagents.WorkspaceConfig, _ *kernel.SecretString, files []coreagents.RemoteFile) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// Validate every requested file up front before opening or touching disk.
	var (
		hasInstructions bool
		instrContent    string
	)
	for _, rf := range files {
		if vErr := validatePushFileContent(rf); vErr != nil {
			return vErr
		}
		if rf.RelPath != coreagents.InstructionsFile {
			return fmt.Errorf("openbot local push only permits %s (refused %q; memory, routines, channels, mcp-servers, and openbot.db are read-only backup)", coreagents.InstructionsFile, rf.RelPath)
		}
		if hasInstructions {
			return fmt.Errorf("openbot push contains duplicate target path %q", rf.RelPath)
		}
		hasInstructions = true
		instrContent = rf.Content
	}
	if !hasInstructions {
		return nil
	}

	wsDir, _, wsErr := ResolveOpenBotAgentWorkspace(ctx, OpenBotCollectOptions{
		DataDir:      p.DataDir,
		WorkspaceDir: p.WorkspaceDir,
		ExternalID:   cfg.ExternalID,
		DisplayName:  cfg.DisplayName,
		Slug:         string(cfg.Slug),
		SQLite3Bin:   p.SQLite3Bin,
		Timeout:      p.Timeout,
	})
	if wsErr != nil {
		return wsErr
	}
	if looksLikeUserHomeDir(wsDir) {
		return errors.New("refusing openbot push targeting user home directory")
	}

	wsRoot, openErr := safefs.OpenRootNoSymlinkAncestors(wsDir)
	if openErr != nil {
		return fmt.Errorf("cannot open openbot workspace directory %s: %w", wsDir, openErr)
	}
	defer closeQuiet(wsRoot)

	targetRel, targetErr := selectOpenBotInstructionTarget(wsRoot)
	if targetErr != nil {
		return targetErr
	}

	nowFn := p.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return pushManagedMarkdownFile(wsRoot, p.BackupDir, "openbot", nowFn().Unix(), targetRel, instrContent)
}

// selectOpenBotInstructionTarget mirrors OpenBot's AGENT_INSTRUCTION_FILE_NAMES =
// ["AGENTS.md", "CLAUDE.md"] precedence: write to CLAUDE.md only when CLAUDE.md
// already exists and AGENTS.md does not; otherwise write AGENTS.md. Symlinks
// and non-regular files at either target are refused.
func selectOpenBotInstructionTarget(wsRoot *safefs.Root) (string, error) {
	if info, err := wsRoot.Lstat("AGENTS.md"); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: refusing symlinked target AGENTS.md", safefs.ErrSymlink)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%w: refusing non-regular target AGENTS.md", safefs.ErrNotRegular)
		}
		return "AGENTS.md", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect target AGENTS.md: %w", err)
	}

	if info, err := wsRoot.Lstat("CLAUDE.md"); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: refusing symlinked target CLAUDE.md", safefs.ErrSymlink)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%w: refusing non-regular target CLAUDE.md", safefs.ErrNotRegular)
		}
		return "CLAUDE.md", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect target CLAUDE.md: %w", err)
	}

	return "AGENTS.md", nil
}

// ResolveOpenBotAgentWorkspace resolves the real <workspacePath> and upstream
// model provider name (e.g. "claude" vs "codex") for an OpenBot agent without
// ever mutating openbot.db. Explicit opts.WorkspaceDir takes precedence; when
// omitted, read-only projection_agents metadata is inspected first and falls
// back to <DataDir>/workspace (or <DataDir> when not a user home directory).
func ResolveOpenBotAgentWorkspace(ctx context.Context, opts OpenBotCollectOptions) (workspaceDir string, providerName string, err error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", "", ctxErr
	}

	var cleanWorkspace string
	if trimmedWS := strings.TrimSpace(opts.WorkspaceDir); trimmedWS != "" {
		cleanWorkspace, err = cleanLocalAgentDir("openbot workspace", trimmedWS)
		if err != nil {
			return "", "", err
		}
	}

	var cleanDataDir string
	if trimmedData := strings.TrimSpace(opts.DataDir); trimmedData != "" {
		cleanDataDir, err = cleanLocalAgentDir("openbot", trimmedData)
		if err != nil {
			return "", "", err
		}
	}

	var matchedAgent *openbotAgentRow
	var allAgents []openbotAgentRow
	if cleanDataDir != "" {
		dataRoot, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDataDir)
		if openErr != nil {
			if cleanWorkspace == "" {
				return "", "", fmt.Errorf("cannot open openbot data directory %s: %w", cleanDataDir, openErr)
			}
		} else {
			defer closeQuiet(dataRoot)
			dbPath, dbExists, dbErr := validateOpenBotDB(dataRoot, cleanDataDir)
			if dbErr != nil {
				if cleanWorkspace == "" {
					return "", "", dbErr
				}
			} else if dbExists {
				timeout := opts.Timeout
				if timeout <= 0 {
					timeout = DefaultSQLiteTimeout
				}
				var (
					rows      []map[string]any
					hasAgents bool
					qErr      error
				)
				if opts.SQLite3Bin != "" {
					if !isExecutableFile(opts.SQLite3Bin) {
						return "", "", fmt.Errorf("sqlite3 binary %q is not an executable regular file", opts.SQLite3Bin)
					}
					rows, hasAgents, qErr = queryOpenBotDiscoveryCLI(ctx, opts.SQLite3Bin, dataRoot, dbPath, timeout)
				} else if sqlite3Bin := findSQLite3BinaryFn(); sqlite3Bin != "" {
					rows, hasAgents, qErr = queryOpenBotDiscoveryCLI(ctx, sqlite3Bin, dataRoot, dbPath, timeout)
				} else {
					rows, hasAgents, qErr = queryOpenBotDiscoveryPureGo(ctx, dbPath)
				}
				if qErr != nil && cleanWorkspace == "" {
					return "", "", qErr
				}
				if qErr == nil && hasAgents {
					allAgents, matchedAgent = matchOpenBotAgentFromMetaRows(
						rows,
						strings.TrimSpace(opts.ExternalID),
						strings.TrimSpace(opts.DisplayName),
						strings.TrimSpace(opts.Slug),
					)
				}
			}
		}
	}

	if matchedAgent != nil {
		providerName = matchedAgent.provider
	}

	if cleanWorkspace != "" {
		validWS, vErr := validateResolvedOpenBotWorkspaceDir(cleanWorkspace)
		if vErr != nil {
			return "", providerName, vErr
		}
		return validWS, providerName, nil
	}

	extID := strings.TrimSpace(opts.ExternalID)
	if extID != "" && matchedAgent == nil {
		return "", "", fmt.Errorf("openbot agent external_id %q not found in projection_agents", extID)
	}

	if matchedAgent != nil && matchedAgent.workspacePath != "" {
		resolved, ok := resolveAgentWorkspacePathCandidate(cleanDataDir, matchedAgent.workspacePath)
		if !ok {
			return "", providerName, errors.New("openbot agent workspace_path is invalid")
		}
		validWS, vErr := validateResolvedOpenBotWorkspaceDir(resolved)
		if vErr != nil {
			return "", providerName, vErr
		}
		return validWS, providerName, nil
	}

	if len(allAgents) > 1 {
		for _, ag := range allAgents {
			if ag.workspacePath != "" {
				return "", providerName, errors.New("cannot unambiguously resolve openbot workspace path among multiple agents")
			}
		}
	}

	if cleanDataDir == "" {
		return "", providerName, errors.New("openbot data directory or workspace directory is required")
	}
	fallback, _ := resolveOpenBotWorkspaceDir(cleanDataDir, "")
	if fallback == "" {
		return "", providerName, errors.New("openbot workspace directory could not be resolved safely")
	}
	validWS, vErr := validateResolvedOpenBotWorkspaceDir(fallback)
	if vErr != nil {
		return "", providerName, vErr
	}
	return validWS, providerName, nil
}

func validateResolvedOpenBotWorkspaceDir(dir string) (string, error) {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return "", errors.New("openbot workspace directory could not be resolved safely")
	}
	if hasDotDotSegment(dir) {
		return "", fmt.Errorf("%w: refusing openbot workspace directory containing parent traversal", safefs.ErrPathEscapes)
	}
	clean := filepath.Clean(dir)
	if strings.HasPrefix(clean, "-") {
		return "", errors.New("refusing openbot workspace directory starting with '-'")
	}
	if isFilesystemRootPath(clean) {
		return "", errors.New("refusing openbot workspace directory targeting filesystem root")
	}
	if looksLikeUserHomeDir(clean) {
		return "", errors.New("refusing openbot workspace directory targeting user home directory")
	}
	if err := safefs.CheckNoSymlinksAlong(clean); err != nil {
		return "", fmt.Errorf("refusing unsafe openbot workspace directory %s: %w", clean, err)
	}
	if info, lErr := os.Lstat(clean); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: refusing symlinked openbot workspace directory %s", safefs.ErrSymlink, clean)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%w: openbot workspace path %s is not a directory", safefs.ErrNotDir, clean)
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", fmt.Errorf("inspect openbot workspace directory %s: %w", clean, lErr)
	}
	return clean, nil
}

func matchOpenBotAgentFromMetaRows(rows []map[string]any, filterExtID, matchDisplayName, matchSlug string) ([]openbotAgentRow, *openbotAgentRow) {
	var all []openbotAgentRow
	for _, row := range rows {
		if mapStr(row, "_k") != "agent_meta" {
			continue
		}
		fallback := parseOpenBotAgentJSONAllowlist(mapStr(row, "agent_json"))
		item := openbotAgentRow{
			id:            firstNonEmpty(mapStr(row, "agent_id"), mapStr(row, "id"), fallback.ID),
			slug:          firstNonEmpty(mapStr(row, "slug"), fallback.Slug),
			name:          firstNonEmpty(mapStr(row, "display_name"), mapStr(row, "name"), fallback.DisplayName, fallback.Name, mapStr(row, "slug"), fallback.Slug, mapStr(row, "agent_id"), mapStr(row, "id"), fallback.ID),
			provider:      firstNonEmpty(mapStr(row, "provider"), fallback.Provider),
			workspacePath: sanitizeOpenBotWorkspacePath(firstNonEmpty(mapStr(row, "workspace_path"), mapStr(row, "workspace_dir"), fallback.WorkspacePath)),
		}
		all = append(all, item)
	}
	if len(all) == 0 {
		return nil, nil
	}
	if filterExtID != "" {
		var matched []openbotAgentRow
		for _, ag := range all {
			if ag.id == filterExtID || ag.slug == filterExtID {
				matched = append(matched, ag)
			}
		}
		if len(matched) == 1 {
			cp := matched[0]
			return all, &cp
		}
		return all, nil
	}
	if matchDisplayName != "" || matchSlug != "" {
		if matched, ok := resolveSingleOpenBotAgent(all, matchDisplayName, matchSlug); ok {
			cp := matched
			return all, &cp
		}
	}
	if len(all) == 1 {
		cp := all[0]
		return all, &cp
	}
	return all, nil
}

func sanitizeOpenBotWorkspacePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 1024 || strings.ContainsRune(s, 0) {
		return ""
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return ""
		}
	}
	return s
}

func resolveAgentWorkspacePathCandidate(cleanDataDir, rawWS string) (string, bool) {
	cleaned := sanitizeOpenBotWorkspacePath(rawWS)
	if cleaned == "" || hasDotDotSegment(cleaned) {
		return "", false
	}
	if filepath.IsAbs(cleaned) {
		abs := filepath.Clean(cleaned)
		if strings.HasPrefix(abs, "-") || isFilesystemRootPath(abs) || looksLikeUserHomeDir(abs) {
			return "", false
		}
		return abs, true
	}
	if cleanDataDir == "" {
		return "", false
	}
	joined := filepath.Clean(filepath.Join(cleanDataDir, cleaned))
	if strings.HasPrefix(joined, "-") || isFilesystemRootPath(joined) || looksLikeUserHomeDir(joined) {
		return "", false
	}
	return joined, true
}

// Discover enumerates available OpenBot agents with metadata and aggregate
// counts only (never reading prompt/memory bodies or webhook/secret tables).
func (p *OpenBotProvider) Discover(ctx context.Context, cfg coreagents.WorkspaceConfig, _ *kernel.SecretString) ([]coreagents.DiscoveredAgent, error) {
	return DiscoverOpenBotAgents(ctx, OpenBotCollectOptions{
		DataDir:      p.DataDir,
		WorkspaceDir: p.WorkspaceDir,
		ExternalID:   cfg.ExternalID,
		SQLite3Bin:   p.SQLite3Bin,
		Timeout:      p.Timeout,
		Now:          p.Now,
	})
}

// DiscoverOpenBotAgents performs a fast, read-only, symlink-refused metadata
// and COUNT(*) discovery pass against openbot.db without reading memory bodies,
// prompt bodies, MCP credentials, or webhook tables. When opts.SQLite3Bin is
// empty, it prefers the sqlite3 CLI when installed on disk (keeping daemon heap
// usage bounded on large databases) and seamlessly falls back to Mixtape's
// pure-Go read-only SQLite + WAL reader when sqlite3 is absent.
func DiscoverOpenBotAgents(ctx context.Context, opts OpenBotCollectOptions) ([]coreagents.DiscoveredAgent, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	detectedAt := nowFn().Unix()

	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" || strings.ContainsRune(dataDir, 0) {
		return nil, errors.New("openbot data directory is required")
	}
	cleanDataDir := filepath.Clean(dataDir)
	if strings.HasPrefix(cleanDataDir, "-") {
		return nil, errors.New("refusing openbot data directory starting with '-'")
	}

	dataRoot, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDataDir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot open openbot data directory %s: %w", cleanDataDir, openErr)
	}
	defer closeQuiet(dataRoot)

	dbPath, dbExists, dbErr := validateOpenBotDB(dataRoot, cleanDataDir)
	if dbErr != nil {
		return nil, dbErr
	}
	if !dbExists {
		return nil, nil
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultSQLiteTimeout
	}

	var (
		rows      []map[string]any
		hasAgents bool
		qErr      error
	)
	if opts.SQLite3Bin != "" {
		if !isExecutableFile(opts.SQLite3Bin) {
			return nil, fmt.Errorf("sqlite3 binary %q is not an executable regular file", opts.SQLite3Bin)
		}
		rows, hasAgents, qErr = queryOpenBotDiscoveryCLI(ctx, opts.SQLite3Bin, dataRoot, dbPath, timeout)
	} else if sqlite3Bin := findSQLite3BinaryFn(); sqlite3Bin != "" {
		rows, hasAgents, qErr = queryOpenBotDiscoveryCLI(ctx, sqlite3Bin, dataRoot, dbPath, timeout)
	} else {
		rows, hasAgents, qErr = queryOpenBotDiscoveryPureGo(ctx, dbPath)
	}
	if qErr != nil {
		return nil, qErr
	}
	if !hasAgents {
		return nil, nil
	}

	skillsCount := 0
	wsDir, _ := resolveOpenBotWorkspaceDir(cleanDataDir, opts.WorkspaceDir)
	if wsDir != "" {
		skillsCount = countOpenBotWorkspaceSkills(wsDir)
	}

	return parseOpenBotDiscoveryRows(rows, strings.TrimSpace(opts.ExternalID), skillsCount, detectedAt), nil
}

func queryOpenBotDiscoveryCLI(ctx context.Context, sqlite3Bin string, dataRoot *safefs.Root, dbPath string, timeout time.Duration) ([]map[string]any, bool, error) {
	schema, schemaErr := discoverOpenBotSchema(ctx, sqlite3Bin, dataRoot, dbPath, timeout)
	if schemaErr != nil {
		return nil, false, schemaErr
	}
	if !schema.tables["projection_agents"] {
		return nil, false, nil
	}
	sqlScript := buildOpenBotDiscoverySQL(schema)
	if sqlScript == "" {
		return nil, false, nil
	}
	rows, qErr := queryOpenBotSQLite(ctx, sqlite3Bin, dataRoot, dbPath, sqlScript, timeout)
	if qErr != nil {
		return nil, false, qErr
	}
	return rows, true, nil
}

func queryOpenBotDiscoveryPureGo(ctx context.Context, dbPath string) ([]map[string]any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	db, err := cookies.OpenSQLiteNoSymlinks(dbPath)
	if err != nil {
		return nil, false, err
	}
	defer db.Close()

	wanted := map[string]bool{
		"projection_agents":           true,
		"projection_agent_memories":   true,
		"projection_channel_memories": true,
		"projection_agent_routines":   true,
		"projection_channel_routines": true,
		"projection_mcp_servers":      true,
	}
	tables, tblErr := openPureGoOpenBotTables(db, wanted)
	if tblErr != nil {
		return nil, false, tblErr
	}
	agentTbl, hasAgents := tables["projection_agents"]
	if !hasAgents {
		return nil, false, nil
	}

	agentRows, err := readPureGoTableRows(db, agentTbl, openbotTableQuerySpec{
		tag:   "agent_meta",
		table: "projection_agents",
		cols:  openbotDiscoveryAgentCols,
		limit: coreagents.MaxDiscoveredAgentsPerMachine,
	})
	if err != nil {
		return nil, false, err
	}
	if len(agentRows) == 0 {
		return nil, true, nil
	}

	rows := make([]map[string]any, 0, len(agentRows)+16)
	rows = append(rows, agentRows...)

	type countSpec struct {
		tag             string
		table           string
		excludeArchived bool
	}
	for _, cs := range [...]countSpec{
		{tag: "cnt_agent_mem", table: "projection_agent_memories", excludeArchived: true},
		{tag: "cnt_chan_mem", table: "projection_channel_memories", excludeArchived: true},
		{tag: "cnt_agent_rt", table: "projection_agent_routines"},
		{tag: "cnt_chan_rt", table: "projection_channel_routines"},
		{tag: "cnt_mcp", table: "projection_mcp_servers"},
	} {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, ctxErr
		}
		tbl, ok := tables[cs.table]
		if !ok {
			continue
		}
		cRows, cErr := readPureGoCountRows(db, cs.tag, tbl, cs.excludeArchived)
		if cErr != nil {
			return nil, false, cErr
		}
		rows = append(rows, cRows...)
	}
	return rows, true, nil
}

func countOpenBotWorkspaceSkills(wsDir string) int {
	if wsDir == "" || strings.ContainsRune(wsDir, 0) {
		return 0
	}
	wsRoot, err := safefs.OpenRootNoSymlinkAncestors(wsDir)
	if err != nil {
		return 0
	}
	defer closeQuiet(wsRoot)

	seen := make(map[string]struct{})
	for _, relDir := range [...]string{".agents/skills", ".claude/skills"} {
		names, _ := readWorkspaceSkillNames(wsRoot, relDir)
		for _, n := range names {
			seen[strings.ToLower(n)] = struct{}{}
		}
	}
	return len(seen)
}

func buildOpenBotDiscoverySQL(schema openbotSchema) string {
	var sql strings.Builder

	// Select strictly metadata columns + bounded agent_json fallback; NEVER select system_prompt or instructions.
	if schema.tables["projection_agents"] {
		sql.WriteString(buildBoundedSelect("agent_meta", "projection_agents", schema.cols["projection_agents"], openbotDiscoveryAgentCols, coreagents.MaxDiscoveredAgentsPerMachine, false))
	}

	writeCountQuery := func(tag, table string, excludeArchived bool) {
		if !schema.tables[table] {
			return
		}
		cols := schema.cols[table]
		var conds []string
		if cols["deleted_at"] {
			conds = append(conds, "deleted_at IS NULL")
		}
		if excludeArchived && cols["archived_at"] {
			conds = append(conds, "(archived_at IS NULL OR TRIM(CAST(archived_at AS TEXT)) = '')")
		}
		whereClause := ""
		if len(conds) > 0 {
			whereClause = " WHERE " + strings.Join(conds, " AND ")
		}
		if cols["agent_id"] {
			fmt.Fprintf(&sql, "SELECT '%s' AS _k, COALESCE(CAST(agent_id AS TEXT), '') AS agent_id, COUNT(*) AS cnt FROM %s%s GROUP BY COALESCE(CAST(agent_id AS TEXT), '') LIMIT %d;\n",
				tag, table, whereClause, openbotAgentsLimit)
		} else {
			fmt.Fprintf(&sql, "SELECT '%s' AS _k, '' AS agent_id, COUNT(*) AS cnt FROM %s%s;\n",
				tag, table, whereClause)
		}
	}

	writeCountQuery("cnt_agent_mem", "projection_agent_memories", true)
	writeCountQuery("cnt_chan_mem", "projection_channel_memories", true)
	writeCountQuery("cnt_agent_rt", "projection_agent_routines", false)
	writeCountQuery("cnt_chan_rt", "projection_channel_routines", false)
	writeCountQuery("cnt_mcp", "projection_mcp_servers", false)

	return sql.String()
}

// openbotAgentJSONAllowlist strictly limits which keys may be extracted when
// falling back to projection_agents.agent_json; credential/secret/token keys
// are silently dropped at decode time.
type openbotAgentJSONAllowlist struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	DisplayName   string `json:"display_name"`
	Role          string `json:"role"`
	Description   string `json:"description"`
	Model         string `json:"model"`
	Provider      string `json:"provider"`
	Status        string `json:"status"`
	WorkspacePath string `json:"workspacePath"`
	AvatarColor   string `json:"avatarColor"`
	AvatarHue     string `json:"avatarHue"`
	AvatarSeed    string `json:"avatarSeed"`
	AvatarURL     string `json:"avatarUrl"`
}

func parseOpenBotAgentJSONAllowlist(raw string) openbotAgentJSONAllowlist {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > openbotMaxAgentJSONChars || !strings.HasPrefix(trimmed, "{") {
		return openbotAgentJSONAllowlist{}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &fields); err != nil {
		return openbotAgentJSONAllowlist{}
	}
	readStr := func(key string) string {
		rawVal, ok := fields[key]
		if !ok || len(rawVal) == 0 {
			return ""
		}
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return ""
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		if _, hasSecret := secret.FirstLine(s); hasSecret || secret.LooksLikeSecret(s) {
			return ""
		}
		return s
	}
	readID := func(keys ...string) string {
		for _, k := range keys {
			rawVal, ok := fields[k]
			if !ok || len(rawVal) == 0 {
				continue
			}
			var s string
			if err := json.Unmarshal(rawVal, &s); err != nil {
				continue
			}
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if coreagents.IsPrefixedUUIDExternalID(s) {
				return s
			}
			if _, hasSecret := secret.FirstLine(s); hasSecret || secret.LooksLikeSecret(s) {
				continue
			}
			return s
		}
		return ""
	}
	readFirst := func(keys ...string) string {
		for _, k := range keys {
			if v := readStr(k); v != "" {
				return v
			}
		}
		return ""
	}
	readHue := func(keys ...string) string {
		for _, k := range keys {
			rawVal, ok := fields[k]
			if !ok || len(rawVal) == 0 {
				continue
			}
			var s string
			if err := json.Unmarshal(rawVal, &s); err == nil {
				s = strings.TrimSpace(s)
				if s != "" && len(s) <= 32 && !strings.ContainsRune(s, 0) {
					if _, hasSecret := secret.FirstLine(s); !hasSecret && !secret.LooksLikeSecret(s) {
						return s
					}
				}
				continue
			}
			dec := json.NewDecoder(bytes.NewReader(rawVal))
			dec.UseNumber()
			var num json.Number
			if err := dec.Decode(&num); err == nil {
				if n := strings.TrimSpace(num.String()); n != "" && len(n) <= 32 {
					return n
				}
			}
		}
		return ""
	}
	readSeed := func(keys ...string) string {
		// avatarSeed is ONLY hashed via DeriveOpenBotBloubProfile / DeriveAvatarVariant
		// and is never persisted, logged, or returned in any struct or file.
		for _, k := range keys {
			rawVal, ok := fields[k]
			if !ok || len(rawVal) == 0 {
				continue
			}
			var s string
			if err := json.Unmarshal(rawVal, &s); err == nil {
				s = strings.TrimSpace(s)
				if s != "" && len(s) <= 256 && !strings.ContainsRune(s, 0) {
					return s
				}
				continue
			}
			dec := json.NewDecoder(bytes.NewReader(rawVal))
			dec.UseNumber()
			var num json.Number
			if err := dec.Decode(&num); err == nil {
				if n := strings.TrimSpace(num.String()); n != "" && len(n) <= 64 {
					return n
				}
			}
		}
		return ""
	}
	readLocalAvatarURL := func(keys ...string) string {
		for _, k := range keys {
			rawVal, ok := fields[k]
			if !ok || len(rawVal) == 0 {
				continue
			}
			var s string
			if err := json.Unmarshal(rawVal, &s); err != nil {
				continue
			}
			if cleaned := sanitizeLocalOpenBotAvatarURL(s); cleaned != "" {
				return cleaned
			}
		}
		return ""
	}
	normColor, _ := coreagents.NormalizeAvatarColor(readFirst("avatarColor", "avatar_color"))
	return openbotAgentJSONAllowlist{
		ID:            readID("id", "agent_id", "agentId"),
		Slug:          readStr("slug"),
		Name:          readStr("name"),
		DisplayName:   readFirst("display_name", "displayName"),
		Role:          readStr("role"),
		Description:   readFirst("description", "bio"),
		Model:         readStr("model"),
		Provider:      readStr("provider"),
		Status:        readStr("status"),
		WorkspacePath: sanitizeOpenBotWorkspacePath(readFirst("workspacePath", "workspace_path", "workspaceDir", "workspace_dir")),
		AvatarColor:   normColor,
		AvatarHue:     readHue("avatarHue", "avatar_hue"),
		AvatarSeed:    readSeed("avatarSeed", "avatar_seed"),
		AvatarURL:     readLocalAvatarURL("avatarUrl", "avatar_url"),
	}
}

func sanitizeLocalOpenBotAvatarURL(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "openbot-avatar://") || len(s) > 256 {
		return ""
	}
	for i := range len(s) {
		b := s[i]
		if b <= 0x20 || b >= 0x7f || b == '\\' {
			return ""
		}
	}
	return s
}

// parseOpenBotAgentJSONPrompt extracts an optional prompt fallback from
// projection_agents.agent_json during full snapshot backups only (never called
// during discovery). Returned text is subsequently scrubbed via
// secret.RedactFailClosed before emitting Markdown.
func parseOpenBotAgentJSONPrompt(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > openbotMaxAgentJSONChars || !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &fields); err != nil {
		return ""
	}
	for _, key := range [...]string{"system_prompt", "systemPrompt", "instructions"} {
		rawVal, ok := fields[key]
		if !ok || len(rawVal) == 0 {
			continue
		}
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			continue
		}
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

func parseOpenBotDiscoveryRows(rows []map[string]any, filterExtID string, skillsCount int, detectedAt int64) []coreagents.DiscoveredAgent {
	type agentMeta struct {
		id          string
		slug        string
		displayName string
		role        string
		avatarColor string
		avatarHue   string
		avatarSeed  string
	}
	var (
		agentsList  []agentMeta
		memByAgent  = make(map[string]int)
		rtByAgent   = make(map[string]int)
		mcpByAgent  = make(map[string]int)
		unscopedMem int
		unscopedRT  int
		unscopedMCP int
	)

	parseCount := func(row map[string]any) int {
		raw := strings.TrimSpace(mapStr(row, "cnt"))
		if raw == "" {
			return 0
		}
		var n int
		if _, err := fmt.Sscanf(raw, "%d", &n); err != nil || n < 0 {
			return 0
		}
		return n
	}

	for _, row := range rows {
		switch mapStr(row, "_k") {
		case "agent_meta":
			fallback := parseOpenBotAgentJSONAllowlist(mapStr(row, "agent_json"))
			id := firstNonEmpty(mapStr(row, "agent_id"), mapStr(row, "id"), fallback.ID)
			slug := firstNonEmpty(mapStr(row, "slug"), fallback.Slug)
			displayName := firstNonEmpty(
				mapStr(row, "display_name"),
				mapStr(row, "name"),
				fallback.DisplayName,
				fallback.Name,
				slug,
				id,
			)
			role := firstNonEmpty(mapStr(row, "role"), fallback.Role, mapStr(row, "description"), fallback.Description)
			avatarColor, _ := coreagents.NormalizeAvatarColor(firstNonEmpty(mapStr(row, "avatar_color"), fallback.AvatarColor))
			avatarHue := firstNonEmpty(mapStr(row, "avatar_hue"), fallback.AvatarHue)
			avatarSeed := firstNonEmpty(mapStr(row, "avatar_seed"), fallback.AvatarSeed)
			if filterExtID != "" && id != filterExtID && slug != filterExtID {
				continue
			}
			agentsList = append(agentsList, agentMeta{
				id:          id,
				slug:        slug,
				displayName: displayName,
				role:        role,
				avatarColor: avatarColor,
				avatarHue:   avatarHue,
				avatarSeed:  avatarSeed,
			})
		case "cnt_agent_mem", "cnt_chan_mem":
			c := parseCount(row)
			aid := strings.TrimSpace(mapStr(row, "agent_id"))
			if aid == "" {
				unscopedMem += c
			} else {
				memByAgent[aid] += c
			}
		case "cnt_agent_rt", "cnt_chan_rt":
			c := parseCount(row)
			aid := strings.TrimSpace(mapStr(row, "agent_id"))
			if aid == "" {
				unscopedRT += c
			} else {
				rtByAgent[aid] += c
			}
		case "cnt_mcp":
			c := parseCount(row)
			aid := strings.TrimSpace(mapStr(row, "agent_id"))
			if aid == "" {
				unscopedMCP += c
			} else {
				mcpByAgent[aid] += c
			}
		}
	}

	if len(agentsList) == 0 {
		return nil
	}

	slices.SortFunc(agentsList, func(a, b agentMeta) int {
		if c := cmp.Compare(a.id, b.id); c != 0 {
			return c
		}
		return cmp.Compare(a.displayName, b.displayName)
	})

	usedSlugs := make(map[kernel.Slug]struct{}, len(agentsList))
	out := make([]coreagents.DiscoveredAgent, 0, len(agentsList))
	for _, ag := range agentsList {
		slugSeed := firstNonEmpty(ag.slug, ag.displayName)
		suggested := coreagents.DeriveWorkspaceSlug(slugSeed, ag.id, usedSlugs)
		usedSlugs[suggested] = struct{}{}

		notes := memByAgent[ag.id]
		routines := rtByAgent[ag.id]
		mcps := mcpByAgent[ag.id]
		if len(agentsList) == 1 {
			notes += unscopedMem
			routines += unscopedRT
			mcps += unscopedMCP
		} else {
			// Shared unscoped MCP servers apply across agents in the same OpenBot DB.
			mcps += unscopedMCP
		}

		avatarColor := ag.avatarColor
		var avatarVariant string
		if ag.avatarSeed != "" || ag.avatarHue != "" || ag.avatarColor != "" {
			avatarColor, avatarVariant = coreagents.DeriveOpenBotBloubProfile(ag.avatarSeed, ag.avatarHue, ag.avatarColor)
		} else {
			avatarVariant = coreagents.DeriveAvatarVariant(ag.avatarSeed, ag.avatarHue, ag.id)
		}

		out = append(out, coreagents.DiscoveredAgent{
			Provider:      coreagents.ProviderOpenBot,
			ExternalID:    ag.id,
			DisplayName:   ag.displayName,
			SuggestedSlug: suggested,
			Role:          ag.role,
			NotesCount:    notes,
			SkillsCount:   skillsCount,
			RoutinesCount: routines,
			MCPCount:      mcps,
			CanPush:       true,
			DetectedAt:    detectedAt,
			AvatarColor:   avatarColor,
			AvatarVariant: avatarVariant,
		})
	}
	return coreagents.SanitizeDiscoveredAgents(out)
}

// FindSQLite3Binary locates the sqlite3 CLI binary via $PATH or standard system directories.
func FindSQLite3Binary() string {
	if p, err := exec.LookPath("sqlite3"); err == nil && isExecutableFile(p) {
		return p
	}
	for _, cand := range []string{
		"/usr/bin/sqlite3",
		"/usr/local/bin/sqlite3",
		"/opt/homebrew/bin/sqlite3",
	} {
		if isExecutableFile(cand) {
			return cand
		}
	}
	return ""
}

// CollectOpenBotSnapshot performs a read-only, symlink-hardened collection of an
// OpenBot data directory (`openbot.db`) and optional workspace (`AGENTS.md`,
// `.agents/skills`, `.claude/skills`), mapping them into bounded, deterministic,
// secret-redacted Markdown files. When opts.SQLite3Bin is empty, it prefers the
// sqlite3 CLI when installed on disk and seamlessly falls back to Mixtape's
// pure-Go read-only SQLite + WAL reader when sqlite3 is absent.
//
// CRITICAL SECURITY INVARIANT: `headers_json` and `env_json` on
// `projection_mcp_servers`, webhook tables (`projection_routine_webhooks`,
// `projection_channel_routine_webhooks`, `projection_webhook_*`), and any
// secret/token/auth columns are never discovered, queried, or selected, and
// every generated file passes through `secret.RedactFailClosed` before returning.
func CollectOpenBotSnapshot(ctx context.Context, opts OpenBotCollectOptions) (coreagents.RemoteSnapshot, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	fetchedAt := nowFn().Unix()

	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" || strings.ContainsRune(dataDir, 0) {
		return coreagents.RemoteSnapshot{}, errors.New("openbot data directory is required")
	}
	cleanDataDir := filepath.Clean(dataDir)
	if strings.HasPrefix(cleanDataDir, "-") {
		return coreagents.RemoteSnapshot{}, errors.New("refusing openbot data directory starting with '-'")
	}

	dataRoot, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDataDir)
	if openErr != nil {
		return coreagents.RemoteSnapshot{}, fmt.Errorf("cannot open openbot data directory %s: %w", cleanDataDir, openErr)
	}
	defer closeQuiet(dataRoot)

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultSQLiteTimeout
	}

	complete := true
	var (
		agentsRows    []openbotAgentRow
		memoryRows    []openbotMemoryRow
		channelRows   []openbotChannelRow
		mcpRows       []openbotMCPRow
		routineRows   []openbotRoutineRow
		resolvedExtID string
		dbTruncated   bool
		dbPresent     bool
		detectedExt   string
		displayName   string
		avatarColor   string
		avatarVariant string
		avatarPayload *coreagents.AgentAvatarPayload
		avatarSynced  bool
		workspaceMD   string
		skills        []openbotSkillEntry
		wsIncomplete  bool
	)

	dbPath, dbExists, dbErr := validateOpenBotDB(dataRoot, cleanDataDir)
	if dbErr != nil {
		return coreagents.RemoteSnapshot{}, dbErr
	}
	dbPresent = dbExists
	if !dbPresent {
		// Missing openbot.db means we cannot confirm the full remote inventory.
		complete = false
	} else {
		var (
			rows      []map[string]any
			hasTables bool
			qErr      error
		)
		if opts.SQLite3Bin != "" {
			if !isExecutableFile(opts.SQLite3Bin) {
				return coreagents.RemoteSnapshot{}, fmt.Errorf("sqlite3 binary %q is not an executable regular file", opts.SQLite3Bin)
			}
			rows, hasTables, qErr = queryOpenBotSnapshotCLI(ctx, opts.SQLite3Bin, dataRoot, dbPath, timeout)
		} else if sqlite3Bin := findSQLite3BinaryFn(); sqlite3Bin != "" {
			rows, hasTables, qErr = queryOpenBotSnapshotCLI(ctx, sqlite3Bin, dataRoot, dbPath, timeout)
		} else {
			rows, hasTables, qErr = queryOpenBotSnapshotPureGo(ctx, dbPath)
		}
		if qErr != nil {
			return coreagents.RemoteSnapshot{}, qErr
		}
		if !hasTables {
			// A non-empty openbot.db with zero recognized projection_* tables cannot
			// confirm the full remote inventory (e.g. unmigrated or schema-drifted DB).
			complete = false
		} else if len(rows) > 0 {
			agentsRows, memoryRows, channelRows, mcpRows, routineRows, resolvedExtID, dbTruncated = parseOpenBotRows(
				rows,
				strings.TrimSpace(opts.ExternalID),
				strings.TrimSpace(opts.DisplayName),
				strings.TrimSpace(opts.Slug),
			)
			if dbTruncated {
				complete = false
			}
		}
	}

	if opts.ExternalID != "" {
		if len(agentsRows) == 1 && agentsRows[0].id != "" {
			detectedExt = agentsRows[0].id
		} else {
			detectedExt = strings.TrimSpace(opts.ExternalID)
		}
	} else if resolvedExtID != "" {
		detectedExt = resolvedExtID
	} else if len(agentsRows) == 1 && agentsRows[0].id != "" {
		detectedExt = agentsRows[0].id
	}

	if len(agentsRows) == 1 {
		ag := agentsRows[0]
		displayName = sanitizeSnapshotDisplayName(ag.displayName)
		if ag.avatarSeed != "" || ag.avatarHue != "" || ag.avatarColor != "" {
			avatarColor, avatarVariant = coreagents.DeriveOpenBotBloubProfile(ag.avatarSeed, ag.avatarHue, ag.avatarColor)
		} else {
			avatarColor = ag.avatarColor
			avatarVariant = coreagents.DeriveAvatarVariant(ag.avatarSeed, ag.avatarHue, ag.id)
		}
		avatarPayload = collectOpenBotAvatar(cleanDataDir, ag.id, ag.avatarURL)
		avatarSynced = true
	}

	wsDir, wsExplicit := resolveOpenBotWorkspaceDir(cleanDataDir, opts.WorkspaceDir)
	if !wsExplicit && len(agentsRows) == 1 && agentsRows[0].workspacePath != "" {
		if resolvedWS, okWS := resolveAgentWorkspacePathCandidate(cleanDataDir, agentsRows[0].workspacePath); okWS {
			wsDir = resolvedWS
		}
	}
	if wsDir != "" {
		var wsErr error
		workspaceMD, skills, wsIncomplete, wsErr = collectOpenBotWorkspaceFiles(wsDir, wsExplicit)
		if wsErr != nil {
			return coreagents.RemoteSnapshot{}, wsErr
		}
		if wsIncomplete {
			complete = false
		}
	}

	files, fileTruncated := buildOpenBotMarkdownFiles(agentsRows, memoryRows, channelRows, mcpRows, routineRows, workspaceMD, skills)
	if fileTruncated {
		complete = false
	}

	snap := coreagents.RemoteSnapshot{
		Provider:           coreagents.ProviderOpenBot,
		ExternalID:         detectedExt,
		ResolvedExternalID: resolvedExtID,
		DisplayName:        displayName,
		AvatarColor:        avatarColor,
		AvatarVariant:      avatarVariant,
		Avatar:             avatarPayload,
		AvatarSynced:       avatarSynced,
		FetchedAt:          fetchedAt,
		CompleteInventory:  complete,
		Files:              files,
	}
	if err := snap.Validate(); err != nil {
		return coreagents.RemoteSnapshot{}, fmt.Errorf("collected openbot snapshot failed validation: %w", err)
	}
	return snap, nil
}

func validateOpenBotDB(dataRoot *safefs.Root, cleanDataDir string) (string, bool, error) {
	linfo, err := dataRoot.Lstat(openbotDBFilename)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("cannot inspect %s: %w", openbotDBFilename, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("%w: refusing symlinked %s", safefs.ErrSymlink, openbotDBFilename)
	}
	if !linfo.Mode().IsRegular() {
		return "", false, fmt.Errorf("%w: refusing non-regular %s", safefs.ErrNotRegular, openbotDBFilename)
	}
	for _, sidecar := range openbotDBSidecars {
		sinfo, sErr := dataRoot.Lstat(sidecar)
		if sErr != nil {
			if errors.Is(sErr, os.ErrNotExist) {
				continue
			}
			return "", false, fmt.Errorf("cannot inspect %s: %w", sidecar, sErr)
		}
		if sinfo.Mode()&os.ModeSymlink != 0 {
			return "", false, fmt.Errorf("%w: refusing symlinked %s", safefs.ErrSymlink, sidecar)
		}
		if !sinfo.Mode().IsRegular() {
			return "", false, fmt.Errorf("%w: refusing non-regular %s", safefs.ErrNotRegular, sidecar)
		}
	}

	dbPath := filepath.Join(cleanDataDir, openbotDBFilename)
	if strings.HasPrefix(dbPath, "-") || strings.HasPrefix(strings.ToLower(dbPath), "file:") {
		return "", false, fmt.Errorf("%w: unsafe sqlite3 database path", safefs.ErrInvalidPath)
	}
	if err := safefs.CheckNoSymlinksAlong(dbPath); err != nil {
		return "", false, fmt.Errorf("refusing symlinked path to %s: %w", openbotDBFilename, err)
	}
	if linfo.Size() == 0 {
		return "", false, nil
	}
	return dbPath, true, nil
}

func openbotSidecarsAbsent(root *safefs.Root) bool {
	for _, sidecar := range openbotDBSidecars {
		_, err := root.Lstat(sidecar)
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func queryOpenBotSQLite(ctx context.Context, sqlite3Bin string, dataRoot *safefs.Root, dbPath, sqlScript string, timeout time.Duration) ([]map[string]any, error) {
	rows, err := runSQLite3JSON(ctx, sqlite3Bin, dbPath, sqlScript, timeout)
	if err == nil {
		return rows, nil
	}
	if !openbotSidecarsAbsent(dataRoot) {
		return nil, err
	}
	absDBPath := dbPath
	if !filepath.IsAbs(absDBPath) {
		var absErr error
		absDBPath, absErr = filepath.Abs(dbPath)
		if absErr != nil || safefs.CheckNoSymlinksAlong(absDBPath) != nil {
			return nil, err
		}
	}
	return runSQLite3JSONImmutable(ctx, sqlite3Bin, absDBPath, sqlScript, timeout)
}

type openbotSchema struct {
	tables map[string]bool
	cols   map[string]map[string]bool
}

// openbotDiscoverySQL discovers ONLY explicitly allowlisted projection tables.
// SECURITY INVARIANT: NEVER discover or query webhook tables
// (`projection_routine_webhooks`, `projection_channel_routine_webhooks`,
// or any `projection_webhook_*` table).
const openbotDiscoverySQL = `SELECT 'table' AS _k, name FROM sqlite_master WHERE type = 'table' AND name IN (
  'projection_agents',
  'projection_agent_memories',
  'projection_channel_memories',
  'projection_mcp_servers',
  'projection_agent_routines',
  'projection_channel_routines',
  'projection_routine_triggers',
  'projection_channel_routine_triggers'
);
`

func discoverOpenBotSchema(ctx context.Context, sqlite3Bin string, dataRoot *safefs.Root, dbPath string, timeout time.Duration) (openbotSchema, error) {
	rows, err := queryOpenBotSQLite(ctx, sqlite3Bin, dataRoot, dbPath, openbotDiscoverySQL, timeout)
	if err != nil {
		return openbotSchema{}, err
	}
	schema := openbotSchema{
		tables: make(map[string]bool),
		cols:   make(map[string]map[string]bool),
	}
	for _, row := range rows {
		if mapStr(row, "_k") == "table" {
			if name := mapStr(row, "name"); name != "" {
				schema.tables[name] = true
			}
		}
	}
	if len(schema.tables) == 0 {
		return schema, nil
	}

	// Discover columns per existing table via pragma_table_info using hardcoded table names only.
	var pragmaSQL strings.Builder
	for _, tbl := range [...]string{
		"projection_agents",
		"projection_agent_memories",
		"projection_channel_memories",
		"projection_mcp_servers",
		"projection_agent_routines",
		"projection_channel_routines",
		"projection_routine_triggers",
		"projection_channel_routine_triggers",
	} {
		if !schema.tables[tbl] {
			continue
		}
		fmt.Fprintf(&pragmaSQL, "SELECT '%s' AS _tbl, name FROM pragma_table_info('%s');\n", tbl, tbl)
	}
	colRows, colErr := queryOpenBotSQLite(ctx, sqlite3Bin, dataRoot, dbPath, pragmaSQL.String(), timeout)
	if colErr != nil {
		return openbotSchema{}, colErr
	}
	for _, row := range colRows {
		tbl := mapStr(row, "_tbl")
		col := mapStr(row, "name")
		if tbl == "" || col == "" {
			continue
		}
		if schema.cols[tbl] == nil {
			schema.cols[tbl] = make(map[string]bool)
		}
		schema.cols[tbl][col] = true
	}
	return schema, nil
}

type colCap struct {
	name     string
	maxChars int
}

type openbotTableQuerySpec struct {
	tag             string
	table           string
	cols            []colCap
	limit           int
	excludeArchived bool
}

// Strict non-secret column allowlists shared by both pure-Go and sqlite3 CLI readers.
// SECURITY INVARIANT: NEVER select headers_json, env_json, args_json, env_passthrough_json,
// headers, env, token, secret*, auth*, webhook_token, webhook_secret, or credentials,
// and NEVER read webhook tables (projection_routine_webhooks,
// projection_channel_routine_webhooks, projection_webhook_*).
var (
	openbotDiscoveryAgentCols = []colCap{
		{name: "id", maxChars: openbotMaxMetaColChars},
		{name: "agent_id", maxChars: openbotMaxMetaColChars},
		{name: "slug", maxChars: openbotMaxMetaColChars},
		{name: "name", maxChars: openbotMaxMetaColChars},
		{name: "display_name", maxChars: openbotMaxMetaColChars},
		{name: "role", maxChars: openbotMaxMetaColChars},
		{name: "description", maxChars: openbotMaxMetaColChars},
		{name: "model", maxChars: openbotMaxMetaColChars},
		{name: "provider", maxChars: openbotMaxMetaColChars},
		{name: "status", maxChars: openbotMaxMetaColChars},
		{name: "workspace_path", maxChars: 1024},
		{name: "workspace_dir", maxChars: 1024},
		{name: "avatar_color", maxChars: 32},
		{name: "avatar_hue", maxChars: 32},
		{name: "avatar_seed", maxChars: 256},
		{name: "avatar_url", maxChars: 256},
		{name: "agent_json", maxChars: openbotMaxAgentJSONChars},
		{name: "updated_at", maxChars: openbotMaxMetaColChars},
	}

	openbotSnapshotAgentCols = []colCap{
		{name: "id", maxChars: openbotMaxMetaColChars},
		{name: "agent_id", maxChars: openbotMaxMetaColChars},
		{name: "slug", maxChars: openbotMaxMetaColChars},
		{name: "name", maxChars: openbotMaxMetaColChars},
		{name: "display_name", maxChars: openbotMaxMetaColChars},
		{name: "description", maxChars: 2048},
		{name: "role", maxChars: openbotMaxMetaColChars},
		{name: "system_prompt", maxChars: openbotMaxPromptColChars},
		{name: "instructions", maxChars: openbotMaxPromptColChars},
		{name: "model", maxChars: openbotMaxMetaColChars},
		{name: "provider", maxChars: openbotMaxMetaColChars},
		{name: "status", maxChars: openbotMaxMetaColChars},
		{name: "workspace_path", maxChars: 1024},
		{name: "workspace_dir", maxChars: 1024},
		{name: "avatar_color", maxChars: 32},
		{name: "avatar_hue", maxChars: 32},
		{name: "avatar_seed", maxChars: 256},
		{name: "avatar_url", maxChars: 256},
		{name: "agent_json", maxChars: openbotMaxAgentJSONChars},
		{name: "updated_at", maxChars: openbotMaxMetaColChars},
	}

	openbotAgentMemoryCols = []colCap{
		{name: "id", maxChars: openbotMaxMetaColChars},
		{name: "memory_id", maxChars: openbotMaxMetaColChars},
		{name: "agent_id", maxChars: openbotMaxMetaColChars},
		{name: "slug", maxChars: openbotMaxMetaColChars},
		{name: "key", maxChars: openbotMaxMetaColChars},
		{name: "title", maxChars: openbotMaxMetaColChars},
		{name: "name", maxChars: openbotMaxMetaColChars},
		{name: "category", maxChars: openbotMaxMetaColChars},
		{name: "kind", maxChars: openbotMaxMetaColChars},
		{name: "scope", maxChars: openbotMaxMetaColChars},
		{name: "content", maxChars: openbotMaxBodyColChars},
		{name: "body", maxChars: openbotMaxBodyColChars},
		{name: "value", maxChars: openbotMaxBodyColChars},
		{name: "text", maxChars: openbotMaxBodyColChars},
		{name: "summary", maxChars: 4096},
		{name: "archived_at", maxChars: openbotMaxMetaColChars},
		{name: "updated_at", maxChars: openbotMaxMetaColChars},
	}

	openbotChannelMemoryCols = []colCap{
		{name: "id", maxChars: openbotMaxMetaColChars},
		{name: "memory_id", maxChars: openbotMaxMetaColChars},
		{name: "channel_id", maxChars: openbotMaxMetaColChars},
		{name: "channel_name", maxChars: openbotMaxMetaColChars},
		{name: "agent_id", maxChars: openbotMaxMetaColChars},
		{name: "platform", maxChars: openbotMaxMetaColChars},
		{name: "slug", maxChars: openbotMaxMetaColChars},
		{name: "title", maxChars: openbotMaxMetaColChars},
		{name: "name", maxChars: openbotMaxMetaColChars},
		{name: "content", maxChars: openbotMaxBodyColChars},
		{name: "body", maxChars: openbotMaxBodyColChars},
		{name: "value", maxChars: openbotMaxBodyColChars},
		{name: "text", maxChars: openbotMaxBodyColChars},
		{name: "summary", maxChars: 4096},
		{name: "archived_at", maxChars: openbotMaxMetaColChars},
		{name: "updated_at", maxChars: openbotMaxMetaColChars},
	}

	openbotMCPAllowCols = []colCap{
		{name: "id", maxChars: openbotMaxMetaColChars},
		{name: "mcp_server_id", maxChars: openbotMaxMetaColChars},
		{name: "server_id", maxChars: openbotMaxMetaColChars},
		{name: "slug", maxChars: openbotMaxMetaColChars},
		{name: "name", maxChars: openbotMaxMetaColChars},
		{name: "display_name", maxChars: openbotMaxMetaColChars},
		{name: "transport", maxChars: openbotMaxMetaColChars},
		{name: "type", maxChars: openbotMaxMetaColChars},
		{name: "kind", maxChars: openbotMaxMetaColChars},
		{name: "url", maxChars: 1024},
		{name: "endpoint", maxChars: 1024},
		{name: "command", maxChars: openbotMaxMetaColChars},
		{name: "enabled", maxChars: 32},
		{name: "status", maxChars: openbotMaxMetaColChars},
		{name: "scope", maxChars: openbotMaxMetaColChars},
		{name: "agent_id", maxChars: openbotMaxMetaColChars},
		{name: "description", maxChars: 1024},
		{name: "updated_at", maxChars: openbotMaxMetaColChars},
	}

	openbotRoutineAllowCols = []colCap{
		{name: "id", maxChars: openbotMaxMetaColChars},
		{name: "routine_id", maxChars: openbotMaxMetaColChars},
		{name: "agent_id", maxChars: openbotMaxMetaColChars},
		{name: "channel_id", maxChars: openbotMaxMetaColChars},
		{name: "channel_name", maxChars: openbotMaxMetaColChars},
		{name: "slug", maxChars: openbotMaxMetaColChars},
		{name: "name", maxChars: openbotMaxMetaColChars},
		{name: "title", maxChars: openbotMaxMetaColChars},
		{name: "description", maxChars: 4096},
		{name: "prompt", maxChars: openbotMaxPromptColChars},
		{name: "instruction", maxChars: openbotMaxPromptColChars},
		{name: "instructions", maxChars: openbotMaxPromptColChars},
		{name: "check_script", maxChars: openbotMaxPromptColChars},
		{name: "schedule", maxChars: openbotMaxMetaColChars},
		{name: "cron", maxChars: openbotMaxMetaColChars},
		{name: "timezone", maxChars: openbotMaxMetaColChars},
		{name: "interval_ms", maxChars: 64},
		{name: "trigger_type", maxChars: openbotMaxMetaColChars},
		{name: "kind", maxChars: openbotMaxMetaColChars},
		{name: "event", maxChars: openbotMaxMetaColChars},
		{name: "enabled", maxChars: 32},
		{name: "active", maxChars: 32},
		{name: "status", maxChars: openbotMaxMetaColChars},
		{name: "model", maxChars: openbotMaxMetaColChars},
		{name: "updated_at", maxChars: openbotMaxMetaColChars},
	}

	openbotTriggerAllowCols = []colCap{
		{name: "id", maxChars: openbotMaxMetaColChars},
		{name: "trigger_id", maxChars: openbotMaxMetaColChars},
		{name: "routine_id", maxChars: openbotMaxMetaColChars},
		{name: "agent_id", maxChars: openbotMaxMetaColChars},
		{name: "channel_id", maxChars: openbotMaxMetaColChars},
		{name: "trigger_type", maxChars: openbotMaxMetaColChars},
		{name: "kind", maxChars: openbotMaxMetaColChars},
		{name: "schedule", maxChars: openbotMaxMetaColChars},
		{name: "schedule_json", maxChars: 2048},
		{name: "cron", maxChars: openbotMaxMetaColChars},
		{name: "timezone", maxChars: openbotMaxMetaColChars},
		{name: "interval_ms", maxChars: 64},
		{name: "event", maxChars: openbotMaxMetaColChars},
		{name: "enabled", maxChars: 32},
		{name: "active", maxChars: 32},
		{name: "status", maxChars: openbotMaxMetaColChars},
		{name: "updated_at", maxChars: openbotMaxMetaColChars},
	}

	openbotSnapshotTableSpecs = []openbotTableQuerySpec{
		{tag: "agent", table: "projection_agents", cols: openbotSnapshotAgentCols, limit: openbotAgentsLimit},
		{tag: "agent_memory", table: "projection_agent_memories", cols: openbotAgentMemoryCols, limit: openbotMemoriesLimit, excludeArchived: true},
		{tag: "channel_memory", table: "projection_channel_memories", cols: openbotChannelMemoryCols, limit: openbotChannelsLimit, excludeArchived: true},
		{tag: "mcp_server", table: "projection_mcp_servers", cols: openbotMCPAllowCols, limit: openbotMCPServersLimit},
		{tag: "agent_routine", table: "projection_agent_routines", cols: openbotRoutineAllowCols, limit: openbotRoutinesLimit},
		{tag: "channel_routine", table: "projection_channel_routines", cols: openbotRoutineAllowCols, limit: openbotRoutinesLimit},
		{tag: "routine_trigger", table: "projection_routine_triggers", cols: openbotTriggerAllowCols, limit: openbotRoutineTriggersLimit},
		{tag: "channel_routine_trigger", table: "projection_channel_routine_triggers", cols: openbotTriggerAllowCols, limit: openbotRoutineTriggersLimit},
	}
)

func openbotOrderTieBreakerCol(hasCol func(string) bool) string {
	for _, col := range [...]string{
		"id",
		"routine_id",
		"agent_id",
		"memory_id",
		"trigger_id",
		"mcp_server_id",
		"server_id",
		"channel_id",
		"name",
	} {
		if hasCol(col) {
			return col
		}
	}
	return ""
}

func queryOpenBotSnapshotCLI(ctx context.Context, sqlite3Bin string, dataRoot *safefs.Root, dbPath string, timeout time.Duration) ([]map[string]any, bool, error) {
	schema, schemaErr := discoverOpenBotSchema(ctx, sqlite3Bin, dataRoot, dbPath, timeout)
	if schemaErr != nil {
		return nil, false, schemaErr
	}
	if len(schema.tables) == 0 {
		return nil, false, nil
	}
	sqlScript := buildOpenBotSnapshotSQL(schema)
	if sqlScript == "" {
		return nil, true, nil
	}
	rows, qErr := queryOpenBotSQLite(ctx, sqlite3Bin, dataRoot, dbPath, sqlScript, timeout)
	if qErr != nil {
		return nil, false, qErr
	}
	return rows, true, nil
}

func queryOpenBotSnapshotPureGo(ctx context.Context, dbPath string) ([]map[string]any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	db, err := cookies.OpenSQLiteNoSymlinks(dbPath)
	if err != nil {
		return nil, false, err
	}
	defer db.Close()

	wanted := make(map[string]bool, len(openbotSnapshotTableSpecs))
	for _, spec := range openbotSnapshotTableSpecs {
		wanted[spec.table] = true
	}
	tables, tblErr := openPureGoOpenBotTables(db, wanted)
	if tblErr != nil {
		return nil, false, tblErr
	}
	if len(tables) == 0 {
		return nil, false, nil
	}

	var rows []map[string]any
	for _, spec := range openbotSnapshotTableSpecs {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, ctxErr
		}
		tbl, ok := tables[spec.table]
		if !ok {
			continue
		}
		tRows, readErr := readPureGoTableRows(db, tbl, spec)
		if readErr != nil {
			return nil, false, readErr
		}
		rows = append(rows, tRows...)
	}
	return rows, true, nil
}

// openPureGoOpenBotTables reads ONLY explicitly allowlisted table definitions
// from sqlite_schema (page 1) and parses their column lists with word-boundary
// constraint detection so columns like check_script are never mistaken for
// CHECK(...) table constraints. Webhook and unknown tables are ignored.
func openPureGoOpenBotTables(db *cookies.DB, wanted map[string]bool) (map[string]cookies.Table, error) {
	schemaTbl := cookies.Table{
		Name:        "sqlite_schema",
		Root:        1,
		Columns:     []string{"type", "name", "tbl_name", "rootpage", "sql"},
		RowIDColumn: -1,
	}
	schemaRows, err := db.Rows(schemaTbl)
	if err != nil {
		return nil, err
	}
	defer cookies.ZeroRows(schemaRows)

	out := make(map[string]cookies.Table, len(wanted))
	for i := range schemaRows {
		r := schemaRows[i]
		typ, _ := r.At(0).Text()
		if !strings.EqualFold(typ, "table") {
			continue
		}
		name, _ := r.At(1).Text()
		lowName := strings.ToLower(name)
		if !wanted[lowName] {
			continue
		}
		rootInt, hasRoot := r.At(3).Int()
		if !hasRoot || rootInt <= 0 || rootInt > math.MaxUint32 {
			return nil, &cookies.SQLError{Kind: cookies.SQLErrCorrupt, Detail: "a table has no root page"}
		}
		sqlText, _ := r.At(4).Text()
		cols, rowidCol, okCols := parseOpenBotCreateTableColumns(sqlText)
		if !okCols {
			return nil, &cookies.SQLError{Kind: cookies.SQLErrWithoutRowid, Detail: lowName}
		}
		out[lowName] = cookies.Table{
			Name:        lowName,
			Root:        uint32(rootInt),
			Columns:     cols,
			RowIDColumn: rowidCol,
		}
	}
	return out, nil
}

func stripSQLComments(sql string) string {
	if !strings.Contains(sql, "--") && !strings.Contains(sql, "/*") {
		return sql
	}
	var b strings.Builder
	b.Grow(len(sql))
	var quote byte
	for i := 0; i < len(sql); {
		ch := sql[i]
		if quote != 0 {
			b.WriteByte(ch)
			if quote == '[' {
				if ch == ']' {
					quote = 0
				}
				i++
				continue
			}
			if ch == quote {
				if i+1 < len(sql) && sql[i+1] == quote {
					b.WriteByte(sql[i+1])
					i += 2
					continue
				}
				quote = 0
			}
			i++
			continue
		}
		if ch == '-' && i+1 < len(sql) && sql[i+1] == '-' {
			i += 2
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
			if i < len(sql) && sql[i] == '\n' {
				i++
			}
			b.WriteByte(' ')
			continue
		}
		if ch == '/' && i+1 < len(sql) && sql[i+1] == '*' {
			i += 2
			for i < len(sql) {
				if sql[i] == '*' && i+1 < len(sql) && sql[i+1] == '/' {
					i += 2
					break
				}
				i++
			}
			b.WriteByte(' ')
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' || ch == '[' {
			quote = ch
		}
		b.WriteByte(ch)
		i++
	}
	return b.String()
}

func findBalancedSQLParens(sql string) (int, int) {
	openIdx := -1
	depth := 0
	var quote byte
	for i := 0; i < len(sql); {
		ch := sql[i]
		if quote != 0 {
			if quote == '[' {
				if ch == ']' {
					quote = 0
				}
				i++
				continue
			}
			if ch == quote {
				if i+1 < len(sql) && sql[i+1] == quote {
					i += 2
					continue
				}
				quote = 0
			}
			i++
			continue
		}
		switch ch {
		case '\'', '"', '`', '[':
			quote = ch
		case '(':
			if openIdx < 0 {
				openIdx = i
				depth = 1
			} else {
				depth++
			}
		case ')':
			if openIdx >= 0 {
				depth--
				if depth == 0 {
					return openIdx, i
				}
			}
		}
		i++
	}
	return -1, -1
}

func parseOpenBotCreateTableColumns(sql string) ([]string, int, bool) {
	cleaned := stripSQLComments(sql)
	openIdx, closeIdx := findBalancedSQLParens(cleaned)
	if openIdx < 0 || closeIdx < 0 {
		return nil, -1, false
	}
	if closeIdx <= openIdx {
		return nil, -1, true
	}
	tail := strings.ToUpper(strings.Join(strings.Fields(cleaned[closeIdx+1:]), " "))
	if strings.Contains(tail, "WITHOUT ROWID") {
		return nil, -1, false
	}
	var cols []string
	rowidCol := -1
	for _, rawDef := range splitSQLTopLevel(cleaned[openIdx+1 : closeIdx]) {
		def := strings.TrimSpace(rawDef)
		if def == "" {
			continue
		}
		isQuotedStart := def[0] == '"' || def[0] == '`' || def[0] == '[' || def[0] == '\''
		if !isQuotedStart {
			upper := strings.ToUpper(strings.Join(strings.Fields(def), " "))
			if hasSQLConstraintPrefix(upper) {
				continue
			}
		}
		name, rest := firstSQLWord(def)
		restUpper := strings.ToUpper(strings.Join(strings.Fields(rest), " "))
		if strings.HasPrefix(restUpper, "INTEGER PRIMARY KEY") && !strings.Contains(restUpper, " DESC") {
			rowidCol = len(cols)
		}
		cols = append(cols, unquoteSQLIdent(name))
	}
	return cols, rowidCol, true
}

func hasSQLConstraintPrefix(upper string) bool {
	for _, kw := range [...]string{
		"CONSTRAINT",
		"PRIMARY KEY",
		"UNIQUE",
		"CHECK",
		"FOREIGN KEY",
	} {
		if !strings.HasPrefix(upper, kw) {
			continue
		}
		if len(upper) == len(kw) {
			return true
		}
		next := upper[len(kw)]
		if next == ' ' || next == '(' {
			return true
		}
	}
	return false
}

func splitSQLTopLevel(s string) []string {
	var out []string
	depth := 0
	var quote byte
	start := 0
	for i := 0; i < len(s); {
		ch := s[i]
		if quote != 0 {
			if quote == '[' {
				if ch == ']' {
					quote = 0
				}
				i++
				continue
			}
			if ch == quote {
				if i+1 < len(s) && s[i+1] == quote {
					i += 2
					continue
				}
				quote = 0
			}
			i++
			continue
		}
		switch ch {
		case '\'', '"', '`', '[':
			quote = ch
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
		i++
	}
	out = append(out, s[start:])
	return out
}

func firstSQLWord(def string) (string, string) {
	d := strings.TrimLeftFunc(def, unicode.IsSpace)
	if d == "" {
		return "", ""
	}
	open := d[0]
	if open == '"' || open == '`' || open == '\'' || open == '[' {
		end := len(d)
		for i := 1; i < len(d); {
			if open == '[' {
				if d[i] == ']' {
					end = i + 1
					break
				}
				i++
				continue
			}
			if d[i] == open {
				if i+1 < len(d) && d[i+1] == open {
					i += 2
					continue
				}
				end = i + 1
				break
			}
			i++
		}
		return d[:end], d[end:]
	}
	end := len(d)
	if idx := strings.IndexFunc(d, unicode.IsSpace); idx >= 0 {
		end = idx
	}
	return d[:end], d[end:]
}

func unquoteSQLIdent(name string) string {
	n := strings.TrimSpace(name)
	if len(n) >= 2 {
		first, last := n[0], n[len(n)-1]
		switch {
		case first == '"' && last == '"':
			n = strings.ReplaceAll(n[1:len(n)-1], `""`, `"`)
		case first == '`' && last == '`':
			n = strings.ReplaceAll(n[1:len(n)-1], "``", "`")
		case first == '\'' && last == '\'':
			n = strings.ReplaceAll(n[1:len(n)-1], "''", "'")
		case first == '[' && last == ']':
			n = n[1 : len(n)-1]
		}
	}
	return strings.ToLower(n)
}

func sqliteValueToString(v cookies.Value) string {
	switch v.Kind {
	case cookies.ValueNull:
		return ""
	case cookies.ValueInt:
		return strconv.FormatInt(v.IntVal, 10)
	case cookies.ValueReal:
		return strconv.FormatFloat(v.RealVal, 'g', -1, 64)
	case cookies.ValueText, cookies.ValueBlob:
		if s, ok := v.Text(); ok {
			return s
		}
		return ""
	default:
		return ""
	}
}

func sqliteValueRank(k cookies.ValueKind) int {
	switch k {
	case cookies.ValueNull:
		return 0
	case cookies.ValueInt, cookies.ValueReal:
		return 1
	case cookies.ValueText:
		return 2
	case cookies.ValueBlob:
		return 3
	default:
		return 0
	}
}

func compareSQLiteValues(a, b cookies.Value) int {
	ra, rb := sqliteValueRank(a.Kind), sqliteValueRank(b.Kind)
	if ra != rb {
		return cmp.Compare(ra, rb)
	}
	switch a.Kind {
	case cookies.ValueNull:
		return 0
	case cookies.ValueInt:
		if b.Kind == cookies.ValueInt {
			return cmp.Compare(a.IntVal, b.IntVal)
		}
		return cmp.Compare(float64(a.IntVal), b.RealVal)
	case cookies.ValueReal:
		if b.Kind == cookies.ValueReal {
			return cmp.Compare(a.RealVal, b.RealVal)
		}
		return cmp.Compare(a.RealVal, float64(b.IntVal))
	case cookies.ValueText, cookies.ValueBlob:
		return bytes.Compare(a.Bytes(), b.Bytes())
	default:
		return 0
	}
}

func capRunes(s string, maxChars int) string {
	if maxChars <= 0 {
		return ""
	}
	if len(s) <= maxChars {
		return s
	}
	count := 0
	for i := range s {
		if count == maxChars {
			return s[:i]
		}
		count++
	}
	return s
}

func readPureGoTableRows(db *cookies.DB, tbl cookies.Table, spec openbotTableQuerySpec) ([]map[string]any, error) {
	type colBinding struct {
		name     string
		idx      int
		maxChars int
	}
	selected := make([]colBinding, 0, len(spec.cols))
	for _, c := range spec.cols {
		if idx := tbl.Col(c.name); idx >= 0 {
			selected = append(selected, colBinding{
				name:     c.name,
				idx:      idx,
				maxChars: c.maxChars,
			})
		}
	}
	if len(selected) == 0 {
		return nil, nil
	}

	rawRows, err := db.Rows(tbl)
	if err != nil {
		return nil, err
	}
	defer cookies.ZeroRows(rawRows)

	delCol := tbl.Col("deleted_at")
	archCol := -1
	if spec.excludeArchived {
		archCol = tbl.Col("archived_at")
	}
	updCol := tbl.Col("updated_at")
	tieCol := -1
	if tieName := openbotOrderTieBreakerCol(func(c string) bool { return tbl.Col(c) >= 0 }); tieName != "" {
		tieCol = tbl.Col(tieName)
	}

	kept := make([]int, 0, len(rawRows))
	for i := range rawRows {
		if delCol >= 0 && rawRows[i].At(delCol).Kind != cookies.ValueNull {
			continue
		}
		if archCol >= 0 {
			av := rawRows[i].At(archCol)
			if av.Kind != cookies.ValueNull && strings.TrimSpace(sqliteValueToString(av)) != "" {
				continue
			}
		}
		kept = append(kept, i)
	}
	if len(kept) == 0 {
		return nil, nil
	}

	if updCol >= 0 || tieCol >= 0 {
		slices.SortFunc(kept, func(ia, ib int) int {
			ra, rb := rawRows[ia], rawRows[ib]
			if updCol >= 0 {
				if c := compareSQLiteValues(rb.At(updCol), ra.At(updCol)); c != 0 {
					return c
				}
			}
			if tieCol >= 0 {
				if c := compareSQLiteValues(ra.At(tieCol), rb.At(tieCol)); c != 0 {
					return c
				}
			}
			return cmp.Compare(ra.RowID, rb.RowID)
		})
	}

	maxRows := spec.limit + 1
	if len(kept) > maxRows {
		kept = kept[:maxRows]
	}

	out := make([]map[string]any, 0, len(kept))
	for _, rowIdx := range kept {
		r := rawRows[rowIdx]
		m := make(map[string]any, len(selected)+1)
		m["_k"] = spec.tag
		for _, cb := range selected {
			m[cb.name] = capRunes(sqliteValueToString(r.At(cb.idx)), cb.maxChars)
		}
		out = append(out, m)
	}
	return out, nil
}

func readPureGoCountRows(db *cookies.DB, tag string, tbl cookies.Table, excludeArchived bool) ([]map[string]any, error) {
	rawRows, err := db.Rows(tbl)
	if err != nil {
		return nil, err
	}
	defer cookies.ZeroRows(rawRows)

	delCol := tbl.Col("deleted_at")
	archCol := -1
	if excludeArchived {
		archCol = tbl.Col("archived_at")
	}
	agentCol := tbl.Col("agent_id")

	counts := make(map[string]int)
	for i := range rawRows {
		if delCol >= 0 && rawRows[i].At(delCol).Kind != cookies.ValueNull {
			continue
		}
		if archCol >= 0 {
			av := rawRows[i].At(archCol)
			if av.Kind != cookies.ValueNull && strings.TrimSpace(sqliteValueToString(av)) != "" {
				continue
			}
		}
		aid := ""
		if agentCol >= 0 {
			aid = sqliteValueToString(rawRows[i].At(agentCol))
		}
		counts[aid]++
	}
	if len(counts) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if len(keys) > openbotAgentsLimit {
		keys = keys[:openbotAgentsLimit]
	}
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]any{
			"_k":       tag,
			"agent_id": k,
			"cnt":      strconv.Itoa(counts[k]),
		})
	}
	return out, nil
}

func buildBoundedSelect(tag, table string, tableCols map[string]bool, allow []colCap, limit int, excludeArchived bool) string {
	var selected []string
	for _, spec := range allow {
		if !tableCols[spec.name] {
			continue
		}
		selected = append(selected, fmt.Sprintf("substr(COALESCE(CAST(%s AS TEXT), ''), 1, %d) AS %s", spec.name, spec.maxChars, spec.name))
	}
	if len(selected) == 0 {
		return ""
	}
	var conds []string
	if tableCols["deleted_at"] {
		conds = append(conds, "deleted_at IS NULL")
	}
	if excludeArchived && tableCols["archived_at"] {
		conds = append(conds, "(archived_at IS NULL OR TRIM(CAST(archived_at AS TEXT)) = '')")
	}
	whereClause := ""
	if len(conds) > 0 {
		whereClause = " WHERE " + strings.Join(conds, " AND ")
	}
	orderCols := make([]string, 0, 2)
	if tableCols["updated_at"] {
		orderCols = append(orderCols, "updated_at DESC")
	}
	if tie := openbotOrderTieBreakerCol(func(c string) bool { return tableCols[c] }); tie != "" {
		orderCols = append(orderCols, tie+" ASC")
	}
	orderClause := ""
	if len(orderCols) > 0 {
		orderClause = " ORDER BY " + strings.Join(orderCols, ", ")
	}
	// Request limit+1 rows so the caller detects truncation and sets CompleteInventory = false.
	return fmt.Sprintf("SELECT '%s' AS _k, %s FROM %s%s%s LIMIT %d;\n",
		tag, strings.Join(selected, ", "), table, whereClause, orderClause, limit+1)
}

func buildOpenBotSnapshotSQL(schema openbotSchema) string {
	var sql strings.Builder
	for _, spec := range openbotSnapshotTableSpecs {
		if !schema.tables[spec.table] {
			continue
		}
		sql.WriteString(buildBoundedSelect(spec.tag, spec.table, schema.cols[spec.table], spec.cols, spec.limit, spec.excludeArchived))
	}
	return sql.String()
}

type openbotAgentRow struct {
	id            string
	slug          string
	name          string
	displayName   string
	description   string
	role          string
	instructions  string
	model         string
	provider      string
	status        string
	workspacePath string
	updatedAt     string
	avatarColor   string
	avatarHue     string
	avatarSeed    string
	avatarURL     string
}

type openbotMemoryRow struct {
	id        string
	agentID   string
	slug      string
	title     string
	category  string
	content   string
	updatedAt string
}

type openbotChannelRow struct {
	id          string
	channelID   string
	channelName string
	agentID     string
	platform    string
	slug        string
	title       string
	content     string
	updatedAt   string
}

type openbotMCPRow struct {
	id          string
	name        string
	transport   string
	url         string
	command     string
	enabled     string
	status      string
	agentID     string
	description string
	updatedAt   string
}

type openbotRoutineTriggerRow struct {
	scope       string // "agent" or "channel"
	id          string
	routineID   string
	agentID     string
	channelID   string
	triggerType string
	kind        string
	schedule    string
	cron        string
	timezone    string
	intervalMS  string
	event       string
	enabled     string
	status      string
	updatedAt   string
}

type openbotRoutineRow struct {
	scope        string // "agent" or "channel"
	id           string
	agentID      string
	channelID    string
	channelName  string
	slug         string
	name         string
	title        string
	description  string
	prompt       string
	instructions string
	checkScript  string
	schedule     string
	cron         string
	timezone     string
	intervalMS   string
	triggerType  string
	kind         string
	event        string
	enabled      string
	status       string
	model        string
	updatedAt    string
	triggers     []openbotRoutineTriggerRow
}

// openbotScheduleJSONAllowlist extracts strictly schedule metadata from
// OpenBot v0.94 projection_*_triggers.schedule_json, silently dropping
// unknown keys and any secret-shaped string values.
type openbotScheduleJSONAllowlist struct {
	triggerType string
	kind        string
	cron        string
	schedule    string
	timezone    string
	intervalMS  string
	event       string
}

func parseOpenBotScheduleJSON(raw string) openbotScheduleJSONAllowlist {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || !strings.HasPrefix(trimmed, "{") {
		return openbotScheduleJSONAllowlist{}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &fields); err != nil {
		return openbotScheduleJSONAllowlist{}
	}
	readStr := func(keys ...string) string {
		for _, key := range keys {
			rawVal, ok := fields[key]
			if !ok || len(rawVal) == 0 {
				continue
			}
			var s string
			if err := json.Unmarshal(rawVal, &s); err != nil {
				continue
			}
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if _, hasSecret := secret.FirstLine(s); hasSecret || secret.LooksLikeSecret(s) {
				continue
			}
			return s
		}
		return ""
	}
	readNumOrStr := func(keys ...string) string {
		for _, key := range keys {
			rawVal, ok := fields[key]
			if !ok || len(rawVal) == 0 {
				continue
			}
			var s string
			if err := json.Unmarshal(rawVal, &s); err == nil {
				s = strings.TrimSpace(s)
				if s != "" {
					if _, hasSecret := secret.FirstLine(s); !hasSecret && !secret.LooksLikeSecret(s) {
						return s
					}
				}
				continue
			}
			dec := json.NewDecoder(bytes.NewReader(rawVal))
			dec.UseNumber()
			var num json.Number
			if err := dec.Decode(&num); err == nil {
				if n := strings.TrimSpace(num.String()); n != "" {
					return n
				}
			}
		}
		return ""
	}
	return openbotScheduleJSONAllowlist{
		triggerType: readStr("trigger_type", "triggerType", "type"),
		kind:        readStr("kind"),
		cron:        readStr("cron", "cron_expression", "cronExpression", "expr", "expression"),
		schedule:    readStr("schedule", "every", "at", "run_at", "runAt", "rrule"),
		timezone:    readStr("timezone", "time_zone", "timeZone", "tz"),
		intervalMS:  readNumOrStr("interval_ms", "intervalMs", "every_ms", "everyMs"),
		event:       readStr("event", "event_name", "eventName"),
	}
}

// sanitizeSnapshotDisplayName normalizes a provider-reported live agent display
// name for RemoteSnapshot.DisplayName: trims and collapses whitespace/control
// characters, caps to coreagents.MaxDisplayNameLen runes, and fails closed
// (returning "") if the value looks like a secret or fails ValidateDisplayName.
func sanitizeSnapshotDisplayName(raw string) string {
	if raw == "" {
		return ""
	}
	if !utf8.ValidString(raw) {
		raw = strings.ToValidUTF8(raw, "")
	}
	if _, hasSecret := secret.FirstLine(raw); hasSecret {
		return ""
	}
	var b strings.Builder
	lastSpace := true
	runes := 0
	for _, r := range raw {
		if r == 0 {
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace && runes < coreagents.MaxDisplayNameLen {
				b.WriteByte(' ')
				runes++
				lastSpace = true
			}
			continue
		}
		if runes >= coreagents.MaxDisplayNameLen {
			break
		}
		b.WriteRune(r)
		runes++
		lastSpace = false
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return ""
	}
	if coreagents.ValidateDisplayName(out) != nil {
		return ""
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func normalizeAgentMatchName(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

func resolveSingleOpenBotAgent(allAgents []openbotAgentRow, matchDisplayName, matchSlug string) (openbotAgentRow, bool) {
	wantName := normalizeAgentMatchName(matchDisplayName)
	wantSlug := strings.ToLower(strings.TrimSpace(matchSlug))
	if len(allAgents) == 0 || (wantName == "" && wantSlug == "") {
		return openbotAgentRow{}, false
	}

	sorted := slices.Clone(allAgents)
	slices.SortFunc(sorted, func(a, b openbotAgentRow) int {
		if c := cmp.Compare(a.id, b.id); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})

	usedSlugs := make(map[kernel.Slug]struct{}, len(sorted))
	var matched []openbotAgentRow
	for _, ag := range sorted {
		slugSeed := firstNonEmpty(ag.slug, ag.name)
		suggested := coreagents.DeriveWorkspaceSlug(slugSeed, ag.id, usedSlugs)
		usedSlugs[suggested] = struct{}{}

		nameHit := wantName != "" && normalizeAgentMatchName(ag.name) == wantName
		slugHit := false
		if wantSlug != "" {
			if strings.EqualFold(string(suggested), wantSlug) ||
				(ag.slug != "" && strings.EqualFold(ag.slug, wantSlug)) ||
				strings.EqualFold(string(coreagents.DeriveWorkspaceSlug(ag.name, ag.id, nil)), wantSlug) {
				slugHit = true
			}
		}
		if nameHit || slugHit {
			matched = append(matched, ag)
		}
	}
	if len(matched) == 1 && matched[0].id != "" {
		return matched[0], true
	}
	return openbotAgentRow{}, false
}

func isSafeAvatarFileSegment(s string) bool {
	if s == "" || len(s) > 160 || strings.HasPrefix(s, ".") || strings.Contains(s, "..") {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if b <= 0x20 || b >= 0x7f || b == '/' || b == '\\' {
			return false
		}
	}
	return true
}

func openBotAvatarCandidates(agentID, avatarURL string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(name string) {
		if !isSafeAvatarFileSegment(name) {
			return
		}
		if _, dup := seen[name]; dup {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	addWithExts := func(base string) {
		low := strings.ToLower(base)
		if strings.HasSuffix(low, ".png") || strings.HasSuffix(low, ".jpg") || strings.HasSuffix(low, ".jpeg") || strings.HasSuffix(low, ".webp") {
			add(base)
			return
		}
		for _, ext := range [...]string{".png", ".jpg", ".jpeg", ".webp"} {
			add(base + ext)
		}
	}

	if rest, ok := strings.CutPrefix(strings.TrimSpace(avatarURL), "openbot-avatar://agent/"); ok {
		if idx := strings.IndexAny(rest, "?#"); idx >= 0 {
			rest = rest[:idx]
		}
		rest = strings.TrimSpace(rest)
		if isSafeAvatarFileSegment(rest) {
			addWithExts(rest)
		}
	}
	if aid := strings.TrimSpace(agentID); isSafeAvatarFileSegment(aid) {
		addWithExts(aid)
	}
	return out
}

func collectOpenBotAvatar(cleanDataDir, agentID, avatarURL string) *coreagents.AgentAvatarPayload {
	candidates := openBotAvatarCandidates(agentID, avatarURL)
	if len(candidates) == 0 {
		return nil
	}
	avatarsDir := filepath.Join(cleanDataDir, "avatars", "agents")
	avatarsRoot, err := safefs.OpenRootNoSymlinkAncestors(avatarsDir)
	if err != nil {
		return nil
	}
	defer closeQuiet(avatarsRoot)

	for _, name := range candidates {
		raw, rErr := avatarsRoot.ReadFileCapped(name, coreagents.MaxAvatarBytes)
		if rErr != nil || len(raw) == 0 {
			continue
		}
		mime, mErr := coreagents.DetectRasterAvatarMIME(raw)
		if mErr != nil {
			continue
		}
		return &coreagents.AgentAvatarPayload{
			MIME: mime,
			Data: base64.StdEncoding.EncodeToString(raw),
		}
	}
	return nil
}

func parseOpenBotRows(rows []map[string]any, filterExtID, matchDisplayName, matchSlug string) (
	agents []openbotAgentRow,
	memories []openbotMemoryRow,
	channels []openbotChannelRow,
	mcps []openbotMCPRow,
	routines []openbotRoutineRow,
	resolvedExtID string,
	truncated bool,
) {
	var (
		rawAgents, rawMems, rawChans, rawMCPs int
		rawAgentRoutines, rawChannelRoutines  int
		rawRoutineTrigs, rawChannelTrigs      int
		allAgents                             []openbotAgentRow
		triggers                              []openbotRoutineTriggerRow
	)
	parseRoutine := func(row map[string]any, scope string) openbotRoutineRow {
		return openbotRoutineRow{
			scope:        scope,
			id:           firstNonEmpty(mapStr(row, "routine_id"), mapStr(row, "id")),
			agentID:      strings.TrimSpace(mapStr(row, "agent_id")),
			channelID:    strings.TrimSpace(mapStr(row, "channel_id")),
			channelName:  strings.TrimSpace(mapStr(row, "channel_name")),
			slug:         strings.TrimSpace(mapStr(row, "slug")),
			name:         strings.TrimSpace(mapStr(row, "name")),
			title:        firstNonEmpty(mapStr(row, "title"), mapStr(row, "name"), mapStr(row, "slug"), mapStr(row, "routine_id"), mapStr(row, "id")),
			description:  strings.TrimSpace(mapStr(row, "description")),
			prompt:       firstNonEmpty(mapStr(row, "prompt"), mapStr(row, "instruction")),
			instructions: strings.TrimSpace(mapStr(row, "instructions")),
			checkScript:  strings.TrimSpace(mapStr(row, "check_script")),
			schedule:     strings.TrimSpace(mapStr(row, "schedule")),
			cron:         strings.TrimSpace(mapStr(row, "cron")),
			timezone:     strings.TrimSpace(mapStr(row, "timezone")),
			intervalMS:   strings.TrimSpace(mapStr(row, "interval_ms")),
			triggerType:  strings.TrimSpace(mapStr(row, "trigger_type")),
			kind:         strings.TrimSpace(mapStr(row, "kind")),
			event:        strings.TrimSpace(mapStr(row, "event")),
			enabled:      normalizeBoolText(firstNonEmpty(mapStr(row, "enabled"), mapStr(row, "active"))),
			status:       strings.TrimSpace(mapStr(row, "status")),
			model:        strings.TrimSpace(mapStr(row, "model")),
			updatedAt:    strings.TrimSpace(mapStr(row, "updated_at")),
		}
	}
	parseTrigger := func(row map[string]any, scope string) openbotRoutineTriggerRow {
		sched := parseOpenBotScheduleJSON(mapStr(row, "schedule_json"))
		return openbotRoutineTriggerRow{
			scope:       scope,
			id:          firstNonEmpty(mapStr(row, "trigger_id"), mapStr(row, "id")),
			routineID:   strings.TrimSpace(mapStr(row, "routine_id")),
			agentID:     strings.TrimSpace(mapStr(row, "agent_id")),
			channelID:   strings.TrimSpace(mapStr(row, "channel_id")),
			triggerType: firstNonEmpty(mapStr(row, "trigger_type"), sched.triggerType),
			kind:        firstNonEmpty(mapStr(row, "kind"), sched.kind),
			schedule:    firstNonEmpty(mapStr(row, "schedule"), sched.schedule),
			cron:        firstNonEmpty(mapStr(row, "cron"), sched.cron),
			timezone:    firstNonEmpty(mapStr(row, "timezone"), sched.timezone),
			intervalMS:  firstNonEmpty(mapStr(row, "interval_ms"), sched.intervalMS),
			event:       firstNonEmpty(mapStr(row, "event"), sched.event),
			enabled:     normalizeBoolText(firstNonEmpty(mapStr(row, "enabled"), mapStr(row, "active"))),
			status:      strings.TrimSpace(mapStr(row, "status")),
			updatedAt:   strings.TrimSpace(mapStr(row, "updated_at")),
		}
	}

	// Pass 1: parse all projection_agents rows so auto-resolution can inspect the
	// complete agent table before filtering memories and routines.
	for _, row := range rows {
		if mapStr(row, "_k") != "agent" {
			continue
		}
		rawAgents++
		if rawAgents > openbotAgentsLimit {
			truncated = true
			continue
		}
		fallback := parseOpenBotAgentJSONAllowlist(mapStr(row, "agent_json"))
		avatarColor, _ := coreagents.NormalizeAvatarColor(firstNonEmpty(mapStr(row, "avatar_color"), fallback.AvatarColor))
		avatarURL := sanitizeLocalOpenBotAvatarURL(firstNonEmpty(mapStr(row, "avatar_url"), fallback.AvatarURL))
		item := openbotAgentRow{
			id:            firstNonEmpty(mapStr(row, "agent_id"), mapStr(row, "id"), fallback.ID),
			slug:          firstNonEmpty(mapStr(row, "slug"), fallback.Slug),
			name:          firstNonEmpty(mapStr(row, "display_name"), mapStr(row, "name"), fallback.DisplayName, fallback.Name, mapStr(row, "slug"), fallback.Slug, mapStr(row, "agent_id"), mapStr(row, "id"), fallback.ID),
			displayName:   firstNonEmpty(mapStr(row, "display_name"), mapStr(row, "name"), fallback.DisplayName, fallback.Name),
			description:   firstNonEmpty(mapStr(row, "description"), fallback.Description),
			role:          firstNonEmpty(mapStr(row, "role"), fallback.Role),
			instructions:  firstNonEmpty(mapStr(row, "system_prompt"), mapStr(row, "instructions"), parseOpenBotAgentJSONPrompt(mapStr(row, "agent_json"))),
			model:         firstNonEmpty(mapStr(row, "model"), fallback.Model),
			provider:      firstNonEmpty(mapStr(row, "provider"), fallback.Provider),
			status:        firstNonEmpty(mapStr(row, "status"), fallback.Status),
			workspacePath: sanitizeOpenBotWorkspacePath(firstNonEmpty(mapStr(row, "workspace_path"), mapStr(row, "workspace_dir"), fallback.WorkspacePath)),
			updatedAt:     strings.TrimSpace(mapStr(row, "updated_at")),
			avatarColor:   avatarColor,
			avatarHue:     firstNonEmpty(mapStr(row, "avatar_hue"), fallback.AvatarHue),
			avatarSeed:    firstNonEmpty(mapStr(row, "avatar_seed"), fallback.AvatarSeed),
			avatarURL:     avatarURL,
		}
		allAgents = append(allAgents, item)
	}

	effectiveFilterID := filterExtID
	switch {
	case filterExtID != "":
		for _, ag := range allAgents {
			if ag.id == filterExtID || ag.slug == filterExtID {
				agents = append(agents, ag)
			}
		}
		if len(agents) == 1 && agents[0].id != "" {
			effectiveFilterID = agents[0].id
		}
	case matchDisplayName != "" || matchSlug != "":
		if matched, ok := resolveSingleOpenBotAgent(allAgents, matchDisplayName, matchSlug); ok {
			agents = []openbotAgentRow{matched}
			effectiveFilterID = matched.id
			resolvedExtID = matched.id
		} else {
			agents = allAgents
		}
	default:
		agents = allAgents
	}

	multiAgentDB := len(allAgents) > 1
	matchesAgentScopedRow := func(rowAgentID string) bool {
		if effectiveFilterID == "" {
			return true
		}
		if rowAgentID == "" {
			return !multiAgentDB
		}
		return rowAgentID == effectiveFilterID
	}

	// Pass 2: parse and scope memories, channels, MCP servers, routines, and triggers.
	for _, row := range rows {
		switch mapStr(row, "_k") {
		case "agent":
			continue

		case "agent_memory":
			if strings.TrimSpace(mapStr(row, "archived_at")) != "" {
				continue
			}
			rawMems++
			if rawMems > openbotMemoriesLimit {
				truncated = true
				continue
			}
			item := openbotMemoryRow{
				id:        firstNonEmpty(mapStr(row, "memory_id"), mapStr(row, "id")),
				agentID:   strings.TrimSpace(mapStr(row, "agent_id")),
				slug:      firstNonEmpty(mapStr(row, "slug"), mapStr(row, "key")),
				title:     firstNonEmpty(mapStr(row, "title"), mapStr(row, "name"), mapStr(row, "key"), mapStr(row, "slug"), mapStr(row, "memory_id"), mapStr(row, "id")),
				category:  firstNonEmpty(mapStr(row, "category"), mapStr(row, "kind"), mapStr(row, "scope")),
				content:   firstNonEmpty(mapStr(row, "content"), mapStr(row, "body"), mapStr(row, "value"), mapStr(row, "text"), mapStr(row, "summary")),
				updatedAt: strings.TrimSpace(mapStr(row, "updated_at")),
			}
			if !matchesAgentScopedRow(item.agentID) {
				continue
			}
			memories = append(memories, item)

		case "channel_memory":
			if strings.TrimSpace(mapStr(row, "archived_at")) != "" {
				continue
			}
			rawChans++
			if rawChans > openbotChannelsLimit {
				truncated = true
				continue
			}
			item := openbotChannelRow{
				id:          firstNonEmpty(mapStr(row, "memory_id"), mapStr(row, "id")),
				channelID:   strings.TrimSpace(mapStr(row, "channel_id")),
				channelName: strings.TrimSpace(mapStr(row, "channel_name")),
				agentID:     strings.TrimSpace(mapStr(row, "agent_id")),
				platform:    strings.TrimSpace(mapStr(row, "platform")),
				slug:        strings.TrimSpace(mapStr(row, "slug")),
				title:       firstNonEmpty(mapStr(row, "title"), mapStr(row, "channel_name"), mapStr(row, "name"), mapStr(row, "channel_id"), mapStr(row, "memory_id"), mapStr(row, "id")),
				content:     firstNonEmpty(mapStr(row, "content"), mapStr(row, "body"), mapStr(row, "value"), mapStr(row, "text"), mapStr(row, "summary")),
				updatedAt:   strings.TrimSpace(mapStr(row, "updated_at")),
			}
			if effectiveFilterID != "" && item.agentID != "" && item.agentID != effectiveFilterID {
				continue
			}
			channels = append(channels, item)

		case "mcp_server":
			rawMCPs++
			if rawMCPs > openbotMCPServersLimit {
				truncated = true
				continue
			}
			item := openbotMCPRow{
				id:          firstNonEmpty(mapStr(row, "mcp_server_id"), mapStr(row, "server_id"), mapStr(row, "id")),
				name:        firstNonEmpty(mapStr(row, "display_name"), mapStr(row, "name"), mapStr(row, "slug"), mapStr(row, "mcp_server_id"), mapStr(row, "server_id"), mapStr(row, "id")),
				transport:   firstNonEmpty(mapStr(row, "transport"), mapStr(row, "type"), mapStr(row, "kind")),
				url:         sanitizeMCPURL(firstNonEmpty(mapStr(row, "url"), mapStr(row, "endpoint"))),
				command:     strings.TrimSpace(mapStr(row, "command")),
				enabled:     normalizeBoolText(mapStr(row, "enabled")),
				status:      strings.TrimSpace(mapStr(row, "status")),
				agentID:     strings.TrimSpace(mapStr(row, "agent_id")),
				description: strings.TrimSpace(mapStr(row, "description")),
				updatedAt:   strings.TrimSpace(mapStr(row, "updated_at")),
			}
			if effectiveFilterID != "" && item.agentID != "" && item.agentID != effectiveFilterID {
				continue
			}
			mcps = append(mcps, item)

		case "agent_routine":
			rawAgentRoutines++
			if rawAgentRoutines > openbotRoutinesLimit {
				truncated = true
				continue
			}
			item := parseRoutine(row, "agent")
			if !matchesAgentScopedRow(item.agentID) {
				continue
			}
			routines = append(routines, item)

		case "channel_routine":
			rawChannelRoutines++
			if rawChannelRoutines > openbotRoutinesLimit {
				truncated = true
				continue
			}
			item := parseRoutine(row, "channel")
			if effectiveFilterID != "" && item.agentID != "" && item.agentID != effectiveFilterID {
				continue
			}
			routines = append(routines, item)

		case "routine_trigger":
			rawRoutineTrigs++
			if rawRoutineTrigs > openbotRoutineTriggersLimit {
				truncated = true
				continue
			}
			triggers = append(triggers, parseTrigger(row, "agent"))

		case "channel_routine_trigger":
			rawChannelTrigs++
			if rawChannelTrigs > openbotRoutineTriggersLimit {
				truncated = true
				continue
			}
			triggers = append(triggers, parseTrigger(row, "channel"))
		}
	}

	// Join trigger rows to routines in memory and sort deterministically.
	if len(routines) > 0 && len(triggers) > 0 {
		type routineKey struct {
			scope string
			id    string
		}
		idxByKey := make(map[routineKey]int, len(routines))
		for i := range routines {
			if routines[i].id != "" {
				idxByKey[routineKey{scope: routines[i].scope, id: routines[i].id}] = i
			}
		}
		for _, trig := range triggers {
			if trig.routineID == "" {
				continue
			}
			idx, ok := idxByKey[routineKey{scope: trig.scope, id: trig.routineID}]
			if !ok && trig.scope == "agent" && trig.channelID != "" {
				if chIdx, chOK := idxByKey[routineKey{scope: "channel", id: trig.routineID}]; chOK {
					if routines[chIdx].channelID == "" || routines[chIdx].channelID == trig.channelID {
						idx = chIdx
						ok = true
					}
				}
			}
			if ok {
				routines[idx].triggers = append(routines[idx].triggers, trig)
			}
		}
		for i := range routines {
			slices.SortFunc(routines[i].triggers, func(a, b openbotRoutineTriggerRow) int {
				if c := cmp.Compare(firstNonEmpty(a.triggerType, a.kind), firstNonEmpty(b.triggerType, b.kind)); c != 0 {
					return c
				}
				if c := cmp.Compare(firstNonEmpty(a.cron, a.schedule), firstNonEmpty(b.cron, b.schedule)); c != 0 {
					return c
				}
				if c := cmp.Compare(a.event, b.event); c != 0 {
					return c
				}
				if c := cmp.Compare(a.intervalMS, b.intervalMS); c != 0 {
					return c
				}
				if c := cmp.Compare(a.timezone, b.timezone); c != 0 {
					return c
				}
				return cmp.Compare(a.id, b.id)
			})
		}
	}

	slices.SortFunc(agents, func(a, b openbotAgentRow) int {
		if c := cmp.Compare(a.id, b.id); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	slices.SortFunc(memories, func(a, b openbotMemoryRow) int {
		if c := cmp.Compare(a.slug, b.slug); c != 0 {
			return c
		}
		if c := cmp.Compare(a.title, b.title); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	slices.SortFunc(channels, func(a, b openbotChannelRow) int {
		if c := cmp.Compare(a.channelID, b.channelID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.title, b.title); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	slices.SortFunc(mcps, func(a, b openbotMCPRow) int {
		if c := cmp.Compare(a.name, b.name); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	slices.SortFunc(routines, func(a, b openbotRoutineRow) int {
		if c := cmp.Compare(a.scope, b.scope); c != 0 {
			return c
		}
		if c := cmp.Compare(a.slug, b.slug); c != 0 {
			return c
		}
		if c := cmp.Compare(a.title, b.title); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	return agents, memories, channels, mcps, routines, resolvedExtID, truncated
}

func looksLikeUserHomeDir(cleanDir string) bool {
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		cleanHome := filepath.Clean(home)
		if cleanDir == cleanHome {
			return true
		}
		if dirInfo, err1 := os.Lstat(cleanDir); err1 == nil {
			if homeInfo, err2 := os.Lstat(cleanHome); err2 == nil && os.SameFile(dirInfo, homeInfo) {
				return true
			}
		}
	}
	if _, errCfg := os.Lstat(filepath.Join(cleanDir, ".config")); errCfg == nil {
		if _, errClaude := os.Lstat(filepath.Join(cleanDir, ".claude")); errClaude == nil {
			return true
		}
	}
	return false
}

func resolveOpenBotWorkspaceDir(cleanDataDir, explicitWorkspace string) (string, bool) {
	if trimmed := strings.TrimSpace(explicitWorkspace); trimmed != "" {
		return filepath.Clean(trimmed), true
	}
	candidate := filepath.Join(cleanDataDir, "workspace")
	if _, err := os.Lstat(candidate); err == nil {
		return candidate, false
	}
	if looksLikeUserHomeDir(cleanDataDir) {
		return "", false
	}
	return cleanDataDir, false
}

type openbotSkillEntry struct {
	name   string
	source string
}

func collectOpenBotWorkspaceFiles(wsDir string, explicit bool) (agentsMD string, skills []openbotSkillEntry, incomplete bool, err error) {
	if strings.ContainsRune(wsDir, 0) {
		return "", nil, true, errors.New("invalid workspace directory path")
	}
	wsRoot, openErr := safefs.OpenRootNoSymlinkAncestors(wsDir)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) && !explicit {
			return "", nil, false, nil
		}
		if errors.Is(openErr, safefs.ErrSymlink) {
			return "", nil, true, fmt.Errorf("refusing symlinked workspace directory %s: %w", wsDir, openErr)
		}
		return "", nil, true, fmt.Errorf("cannot open workspace directory %s: %w", wsDir, openErr)
	}
	defer closeQuiet(wsRoot)

	// Optional <workspace>/AGENTS.md (or fallback CLAUDE.md when AGENTS.md is absent,
	// mirroring OpenBot's AGENT_INSTRUCTION_FILE_NAMES = ["AGENTS.md", "CLAUDE.md"]).
	rawMD, mdErr := wsRoot.ReadFileCapped("AGENTS.md", coreagents.MaxFileBytes)
	if errors.Is(mdErr, os.ErrNotExist) {
		rawMD, mdErr = wsRoot.ReadFileCapped("CLAUDE.md", coreagents.MaxFileBytes)
	}
	switch {
	case mdErr == nil:
		if utf8.Valid(rawMD) && !bytes.ContainsRune(rawMD, 0) {
			if strings.TrimSpace(string(rawMD)) != "" {
				agentsMD = string(rawMD)
			}
		} else {
			incomplete = true
		}
	case errors.Is(mdErr, os.ErrNotExist):
		// Optional file absent: clean.
	default:
		// Symlink, non-regular, oversized, or unreadable: never follow/leak, mark partial inventory.
		incomplete = true
	}

	// Optional workspace skill directories (.agents/skills and .claude/skills).
	seenSkills := make(map[string]struct{})
	for _, relDir := range [...]string{".agents/skills", ".claude/skills"} {
		dirSkills, dirIncomplete := readWorkspaceSkillNames(wsRoot, relDir)
		if dirIncomplete {
			incomplete = true
		}
		for _, name := range dirSkills {
			key := strings.ToLower(name) + "|" + relDir
			if _, dup := seenSkills[key]; dup {
				continue
			}
			seenSkills[key] = struct{}{}
			skills = append(skills, openbotSkillEntry{name: name, source: relDir})
		}
	}
	slices.SortFunc(skills, func(a, b openbotSkillEntry) int {
		if c := cmp.Compare(a.name, b.name); c != 0 {
			return c
		}
		return cmp.Compare(a.source, b.source)
	})
	return agentsMD, skills, incomplete, nil
}

func readWorkspaceSkillNames(wsRoot *safefs.Root, relDir string) ([]string, bool) {
	parts := strings.Split(relDir, "/")
	cur := wsRoot
	owned := false
	defer func() {
		if owned {
			closeQuiet(cur)
		}
	}()

	for _, seg := range parts {
		linfo, err := cur.Lstat(seg)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, false
			}
			return nil, true
		}
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.IsDir() {
			return nil, true
		}
		next, openErr := cur.OpenRoot(seg)
		if openErr != nil {
			return nil, true
		}
		if owned {
			closeQuiet(cur)
		}
		cur = next
		owned = true
	}

	f, err := cur.OpenFile(".", os.O_RDONLY, 0)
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
		if strings.HasPrefix(name, ".") || name == ".openbot-managed.json" || name == "skills-lock.json" {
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

func buildOpenBotMarkdownFiles(
	agentsRows []openbotAgentRow,
	memoryRows []openbotMemoryRow,
	channelRows []openbotChannelRow,
	mcpRows []openbotMCPRow,
	routineRows []openbotRoutineRow,
	workspaceMD string,
	skills []openbotSkillEntry,
) ([]coreagents.RemoteFile, bool) {
	var (
		files     []coreagents.RemoteFile
		truncated bool
	)
	addFile := func(relPath string, kind coreagents.WorkspaceFileKind, content string, rev string) {
		if len(files) >= coreagents.MaxFilesPerWorkspace {
			truncated = true
			return
		}
		cleaned, wasTrunc, ok := finalizeMarkdownContent(content)
		if wasTrunc || !ok {
			truncated = true
		}
		if !ok {
			// Fail closed: omit files whose secret redaction could not be guaranteed complete.
			return
		}
		files = append(files, coreagents.RemoteFile{
			RelPath:   relPath,
			Kind:      kind,
			Content:   cleaned,
			SHA256:    coreagents.ContentSHA256(cleaned),
			RemoteRev: rev,
		})
	}

	if workspaceMD != "" {
		// Map workspace AGENTS.md / CLAUDE.md 1:1 to INSTRUCTIONS.md without
		// synthetic wrapping so OpenBotProvider.Push -> CollectOpenBotSnapshot
		// produces an exact byte-for-byte idempotent round-trip with zero hash drift.
		addFile(coreagents.InstructionsFile, coreagents.FileKindInstruction, workspaceMD, "")
		if profileMD, ok := renderAgentProfileMD(agentsRows); ok {
			addFile("agent-profile.md", coreagents.FileKindMeta, profileMD, latestAgentRev(agentsRows))
		}
	} else if instrMD, ok := renderInstructionsMD(agentsRows, ""); ok {
		addFile(coreagents.InstructionsFile, coreagents.FileKindInstruction, instrMD, latestAgentRev(agentsRows))
	}

	usedMemSlugs := make(map[string]int, len(memoryRows))
	for i, row := range memoryRows {
		base := sanitizeDocSlug(firstNonEmpty(row.slug, row.title, row.id), fmt.Sprintf("memory-%d", i+1))
		slug := uniqueDocSlug(base, usedMemSlugs)
		relPath := coreagents.MemoryDir + "/" + slug + ".md"
		addFile(relPath, coreagents.FileKindMemory, renderMemoryMD(row), row.updatedAt)
	}

	usedChanSlugs := make(map[string]int, len(channelRows))
	for i, row := range channelRows {
		base := sanitizeDocSlug(firstNonEmpty(row.slug, row.channelName, row.channelID, row.title, row.id), fmt.Sprintf("channel-%d", i+1))
		slug := uniqueDocSlug(base, usedChanSlugs)
		relPath := coreagents.ChannelsDir + "/" + slug + ".md"
		addFile(relPath, coreagents.FileKindChannel, renderChannelMD(row), row.updatedAt)
	}

	usedRoutineSlugs := make(map[string]int, len(routineRows))
	for i, row := range routineRows {
		base := sanitizeDocSlug(firstNonEmpty(row.slug, row.name, row.title, row.id), fmt.Sprintf("routine-%d", i+1))
		slug := uniqueDocSlug(base, usedRoutineSlugs)
		relPath := coreagents.RoutinesDir + "/" + slug + ".md"
		addFile(relPath, coreagents.FileKindRoutine, renderRoutineMD(row), latestRoutineRev(row))
	}

	if len(mcpRows) > 0 {
		addFile(coreagents.MCPServersFile, coreagents.FileKindMCP, renderMCPServersMD(mcpRows), "")
	}

	if len(skills) > 0 {
		addFile(coreagents.SkillsDocFile, coreagents.FileKindSkills, renderSkillsMD(skills), "")
	}

	slices.SortFunc(files, func(a, b coreagents.RemoteFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	return files, truncated
}

func latestRoutineRev(row openbotRoutineRow) string {
	best := row.updatedAt
	for _, trig := range row.triggers {
		if trig.updatedAt > best {
			best = trig.updatedAt
		}
	}
	return best
}

func formatRoutineScheduleParts(triggerType, kind, cronExpr, schedule, intervalMS, timezone, event string) string {
	var parts []string
	if typ := firstNonEmpty(triggerType, kind); typ != "" {
		parts = append(parts, cleanInline(typ))
	}
	if expr := firstNonEmpty(cronExpr, schedule); expr != "" {
		parts = append(parts, "`"+cleanInline(expr)+"`")
	}
	if intervalMS != "" {
		parts = append(parts, fmt.Sprintf("every `%s` ms", cleanInline(intervalMS)))
	}
	if event != "" {
		parts = append(parts, "event `"+cleanInline(event)+"`")
	}
	if timezone != "" {
		parts = append(parts, "("+cleanInline(timezone)+")")
	}
	return strings.Join(parts, " ")
}

func formatRoutineTrigger(t openbotRoutineTriggerRow) string {
	summary := formatRoutineScheduleParts(t.triggerType, t.kind, t.cron, t.schedule, t.intervalMS, t.timezone, t.event)
	if summary == "" {
		summary = firstNonEmpty(t.id, "trigger")
	}
	var extras []string
	if t.enabled != "" {
		extras = append(extras, "enabled="+cleanInline(t.enabled))
	}
	if t.status != "" {
		extras = append(extras, "status="+cleanInline(t.status))
	}
	if len(extras) > 0 {
		return summary + " [" + strings.Join(extras, ", ") + "]"
	}
	return summary
}

func renderRoutineMD(row openbotRoutineRow) string {
	var b strings.Builder
	title := firstNonEmpty(row.title, row.name, row.slug, row.id, "Routine")
	fmt.Fprintf(&b, "# %s\n\n", cleanHeading(title))

	scopeLabel := "Agent"
	if row.scope == "channel" {
		scopeLabel = "Channel"
	}

	if row.id != "" {
		fmt.Fprintf(&b, "- **Routine ID:** `%s`\n", cleanInline(row.id))
	}
	fmt.Fprintf(&b, "- **Scope:** %s\n", scopeLabel)
	if row.agentID != "" {
		fmt.Fprintf(&b, "- **Agent ID:** `%s`\n", cleanInline(row.agentID))
	}
	if row.channelID != "" {
		fmt.Fprintf(&b, "- **Channel ID:** `%s`\n", cleanInline(row.channelID))
	}
	if row.channelName != "" {
		fmt.Fprintf(&b, "- **Channel:** %s\n", cleanInline(row.channelName))
	}
	if row.enabled != "" {
		fmt.Fprintf(&b, "- **Enabled:** %s\n", cleanInline(row.enabled))
	}
	if row.status != "" {
		fmt.Fprintf(&b, "- **Status:** %s\n", cleanInline(row.status))
	}
	if row.model != "" {
		fmt.Fprintf(&b, "- **Model:** %s\n", cleanInline(row.model))
	}
	if sched := formatRoutineScheduleParts(row.triggerType, row.kind, row.cron, row.schedule, row.intervalMS, row.timezone, row.event); sched != "" {
		fmt.Fprintf(&b, "- **Schedule:** %s\n", sched)
	}
	if len(row.triggers) > 0 {
		b.WriteString("- **Triggers:**\n")
		for _, trig := range row.triggers {
			fmt.Fprintf(&b, "  - %s\n", formatRoutineTrigger(trig))
		}
	}
	if updated := latestRoutineRev(row); updated != "" {
		fmt.Fprintf(&b, "- **Updated:** %s\n", cleanInline(updated))
	}
	b.WriteByte('\n')

	if desc := strings.TrimSpace(row.description); desc != "" {
		b.WriteString(desc)
		b.WriteString("\n\n")
	}

	prompt := strings.TrimSpace(row.prompt)
	instructions := strings.TrimSpace(row.instructions)
	switch {
	case prompt != "" && instructions != "" && prompt != instructions:
		b.WriteString("## Prompt\n\n")
		b.WriteString(prompt)
		b.WriteString("\n\n## Instructions\n\n")
		b.WriteString(instructions)
		b.WriteByte('\n')
	case prompt != "":
		b.WriteString(prompt)
		b.WriteByte('\n')
	case instructions != "":
		b.WriteString(instructions)
		b.WriteByte('\n')
	}

	if checkScript := strings.TrimSpace(row.checkScript); checkScript != "" {
		fence := markdownBacktickFence(checkScript)
		b.WriteString("\n## Check Script\n\n")
		b.WriteString(fence + "sh\n")
		b.WriteString(checkScript)
		b.WriteString("\n" + fence + "\n")
	}

	return strings.TrimRight(b.String(), "\n") + "\n"
}

func markdownBacktickFence(body string) string {
	maxRun := 0
	curRun := 0
	for i := 0; i < len(body); i++ {
		if body[i] == '`' {
			curRun++
			if curRun > maxRun {
				maxRun = curRun
			}
		} else {
			curRun = 0
		}
	}
	return strings.Repeat("`", max(3, maxRun+1))
}

func latestAgentRev(rows []openbotAgentRow) string {
	best := ""
	for _, r := range rows {
		if r.updatedAt > best {
			best = r.updatedAt
		}
	}
	return best
}

func renderAgentProfileMD(agentsRows []openbotAgentRow) (string, bool) {
	if len(agentsRows) == 0 {
		return "", false
	}
	return renderInstructionsMD(agentsRows, "")
}

func renderInstructionsMD(agentsRows []openbotAgentRow, workspaceMD string) (string, bool) {
	if len(agentsRows) == 0 && workspaceMD == "" {
		return "", false
	}
	var b strings.Builder
	b.WriteString("# OpenBot Instructions\n\n")
	if len(agentsRows) > 0 {
		for _, ag := range agentsRows {
			title := firstNonEmpty(ag.name, ag.id, "Agent")
			fmt.Fprintf(&b, "## %s\n\n", cleanHeading(title))
			if ag.id != "" {
				fmt.Fprintf(&b, "- **Agent ID:** `%s`\n", cleanInline(ag.id))
			}
			if ag.provider != "" && ag.model != "" {
				fmt.Fprintf(&b, "- **Model:** %s\n", cleanInline(ag.provider+" / "+ag.model))
			} else if ag.model != "" {
				fmt.Fprintf(&b, "- **Model:** %s\n", cleanInline(ag.model))
			} else if ag.provider != "" {
				fmt.Fprintf(&b, "- **Model:** %s\n", cleanInline(ag.provider))
			}
			if ag.role != "" {
				fmt.Fprintf(&b, "- **Role:** %s\n", cleanInline(ag.role))
			}
			if ag.status != "" {
				fmt.Fprintf(&b, "- **Status:** %s\n", cleanInline(ag.status))
			}
			if ag.description != "" {
				fmt.Fprintf(&b, "- **Description:** %s\n", cleanInline(ag.description))
			}
			b.WriteByte('\n')
			if ag.instructions != "" {
				b.WriteString(strings.TrimSpace(ag.instructions))
				b.WriteString("\n\n")
			}
		}
	}
	if workspaceMD != "" {
		b.WriteString("## Workspace AGENTS.md\n\n")
		b.WriteString(strings.TrimSpace(workspaceMD))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n") + "\n", true
}

func renderMemoryMD(row openbotMemoryRow) string {
	var b strings.Builder
	title := firstNonEmpty(row.title, row.slug, row.id, "Memory")
	fmt.Fprintf(&b, "# %s\n\n", cleanHeading(title))
	hasMeta := false
	if row.agentID != "" {
		fmt.Fprintf(&b, "- **Agent ID:** `%s`\n", cleanInline(row.agentID))
		hasMeta = true
	}
	if row.category != "" {
		fmt.Fprintf(&b, "- **Category:** %s\n", cleanInline(row.category))
		hasMeta = true
	}
	if row.updatedAt != "" {
		fmt.Fprintf(&b, "- **Updated:** %s\n", cleanInline(row.updatedAt))
		hasMeta = true
	}
	if hasMeta {
		b.WriteByte('\n')
	}
	if body := strings.TrimSpace(row.content); body != "" {
		b.WriteString(body)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func renderChannelMD(row openbotChannelRow) string {
	var b strings.Builder
	title := firstNonEmpty(row.title, row.channelName, row.channelID, row.id, "Channel")
	fmt.Fprintf(&b, "# %s\n\n", cleanHeading(title))
	hasMeta := false
	if row.channelID != "" {
		fmt.Fprintf(&b, "- **Channel ID:** `%s`\n", cleanInline(row.channelID))
		hasMeta = true
	}
	if row.platform != "" {
		fmt.Fprintf(&b, "- **Platform:** %s\n", cleanInline(row.platform))
		hasMeta = true
	}
	if row.agentID != "" {
		fmt.Fprintf(&b, "- **Agent ID:** `%s`\n", cleanInline(row.agentID))
		hasMeta = true
	}
	if row.updatedAt != "" {
		fmt.Fprintf(&b, "- **Updated:** %s\n", cleanInline(row.updatedAt))
		hasMeta = true
	}
	if hasMeta {
		b.WriteByte('\n')
	}
	if body := strings.TrimSpace(row.content); body != "" {
		b.WriteString(body)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func renderMCPServersMD(rows []openbotMCPRow) string {
	var b strings.Builder
	b.WriteString("# MCP Servers\n\n")
	b.WriteString("_Read-only metadata inventory. Credentials (`headers_json`, `env_json`) are never read or backed up._\n\n")
	b.WriteString("| Name | Transport | Endpoint / Command | Enabled | Status |\n")
	b.WriteString("|---|---|---|---|---|\n")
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
		status := firstNonEmpty(r.status, "—")
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n",
			cleanTableCell(r.name),
			cleanTableCell(transport),
			cleanTableCell(target),
			cleanTableCell(enabled),
			cleanTableCell(status),
		)
	}
	return b.String()
}

func renderSkillsMD(skills []openbotSkillEntry) string {
	var b strings.Builder
	b.WriteString("# Workspace Skills\n\n")
	b.WriteString("| Skill | Location |\n")
	b.WriteString("|---|---|\n")
	for _, sk := range skills {
		fmt.Fprintf(&b, "| `%s` | `%s` |\n", cleanTableCell(sk.name), cleanTableCell(sk.source))
	}
	return b.String()
}

func finalizeMarkdownContent(raw string) (string, bool, bool) {
	cleaned := strings.ReplaceAll(raw, "\x00", "")
	if !utf8.ValidString(cleaned) {
		cleaned = strings.ToValidUTF8(cleaned, "")
	}
	cleaned, ok := secret.RedactFailClosed(cleaned, redactedLineMarker)
	if !ok {
		return "", true, false
	}
	truncated := false
	if len(cleaned) > coreagents.MaxFileBytes {
		cleaned = truncateUTF8Bytes(cleaned, coreagents.MaxFileBytes)
		truncated = true
		cleaned, ok = secret.RedactFailClosed(cleaned, redactedLineMarker)
		if !ok {
			return "", true, false
		}
	}
	return cleaned, truncated, true
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func sanitizeMCPURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	// Strip userinfo, query parameters, and fragments so embedded tokens never leak.
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String()
}

func normalizeBoolText(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return "true"
	case "0", "false", "no":
		return "false"
	default:
		return strings.TrimSpace(raw)
	}
}

func sanitizeDocSlug(raw, fallback string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		isAlpha := r >= 'a' && r <= 'z'
		isDigit := r >= '0' && r <= '9'
		if isAlpha || isDigit {
			b.WriteRune(r)
			prevDash = false
		} else if b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 60 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return fallback
	}
	if _, err := kernel.NewSlug(out); err != nil {
		return fallback
	}
	return out
}

func uniqueDocSlug(base string, used map[string]int) string {
	n := used[base]
	used[base] = n + 1
	if n == 0 {
		return base
	}
	candidate := fmt.Sprintf("%s-%d", base, n+1)
	for used[candidate] > 0 {
		n++
		candidate = fmt.Sprintf("%s-%d", base, n+1)
	}
	used[candidate] = 1
	return candidate
}

func cleanHeading(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func cleanInline(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "`", "'")
}

func cleanTableCell(s string) string {
	cleaned := strings.Join(strings.Fields(s), " ")
	cleaned = strings.ReplaceAll(cleaned, "|", `\|`)
	return cleaned
}

// --- Hardened read-only sqlite3 CLI runner (matching internal/board/) ---

type boundedBuffer struct {
	buf       bytes.Buffer
	maxBytes  int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.truncated {
		return n, nil
	}
	rem := b.maxBytes - b.buf.Len()
	if n <= rem {
		_, _ = b.buf.Write(p)
		return n, nil
	}
	if rem > 0 {
		_, _ = b.buf.Write(p[:rem])
	}
	b.truncated = true
	return n, nil
}

func sqlite3ReadOnlyImmutableURI(absPath string) string {
	clean := filepath.Clean(absPath)
	for strings.HasPrefix(clean, "//") {
		clean = clean[1:]
	}
	var b strings.Builder
	b.Grow(len("file:") + len(clean) + len("?mode=ro&immutable=1") + 16)
	b.WriteString("file:")
	for i := range len(clean) {
		switch clean[i] {
		case '%':
			b.WriteString("%25")
		case '?':
			b.WriteString("%3F")
		case '#':
			b.WriteString("%23")
		default:
			b.WriteByte(clean[i])
		}
	}
	b.WriteString("?mode=ro&immutable=1")
	return b.String()
}

func runSQLite3JSON(ctx context.Context, sqlite3Bin, dbPath, sqlScript string, timeout time.Duration) ([]map[string]any, error) {
	if dbPath == "" || strings.ContainsRune(dbPath, 0) {
		return nil, errors.New("refusing empty or invalid sqlite3 database path")
	}
	if strings.HasPrefix(dbPath, "-") {
		return nil, errors.New("refusing sqlite3 database path starting with '-'")
	}
	if strings.HasPrefix(strings.ToLower(dbPath), "file:") {
		return nil, errors.New("refusing sqlite3 URI in path-only query")
	}
	return execSQLite3JSON(ctx, sqlite3Bin, dbPath, sqlScript, timeout)
}

func runSQLite3JSONImmutable(ctx context.Context, sqlite3Bin, absDBPath, sqlScript string, timeout time.Duration) ([]map[string]any, error) {
	if absDBPath == "" || strings.ContainsRune(absDBPath, 0) || !filepath.IsAbs(absDBPath) {
		return nil, errors.New("refusing non-absolute sqlite3 database path for immutable query")
	}
	if strings.HasPrefix(absDBPath, "-") || strings.HasPrefix(strings.ToLower(absDBPath), "file:") {
		return nil, errors.New("refusing invalid sqlite3 database path for immutable query")
	}
	uri := sqlite3ReadOnlyImmutableURI(absDBPath)
	return execSQLite3JSON(ctx, sqlite3Bin, uri, sqlScript, timeout)
}

func execSQLite3JSON(ctx context.Context, sqlite3Bin, dbTarget, sqlScript string, timeout time.Duration) ([]map[string]any, error) {
	queryCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	//nolint:gosec // G204: sqlite3Bin is a validated executable and dbTarget is a validated regular non-symlink path or internally constructed file: URI.
	cmd := exec.CommandContext(queryCtx, sqlite3Bin, "-init", "/dev/null", "-bail", "-readonly", "-json", dbTarget)
	cmd.WaitDelay = 200 * time.Millisecond
	fullSQL := "PRAGMA query_only = ON;\nPRAGMA busy_timeout = 500;\n" + sqlScript
	cmd.Stdin = strings.NewReader(fullSQL)

	stdout := &boundedBuffer{maxBytes: MaxSQLiteStdoutBytes}
	stderr := &boundedBuffer{maxBytes: maxSQLiteStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	if errors.Is(queryCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("sqlite3 query timed out after %dms", timeout.Milliseconds())
	}
	if stdout.truncated {
		return nil, fmt.Errorf("sqlite3 stdout exceeded %d byte cap", MaxSQLiteStdoutBytes)
	}
	if err != nil {
		errMsg := strings.TrimSpace(stderr.buf.String())
		if errMsg == "" {
			return nil, fmt.Errorf("sqlite3 exited with error: %w", err)
		}
		return nil, fmt.Errorf("sqlite3 error: %s", errMsg)
	}

	return parseJSONArrays(stdout.buf.Bytes())
}

func parseJSONArrays(raw []byte) ([]map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("sqlite3 output was not valid UTF-8")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()

	var rows []map[string]any
	for {
		var arr []map[string]any
		err := dec.Decode(&arr)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("failed to parse sqlite3 JSON output: %w", err)
		}
		if len(arr) == 1 && len(arr[0]) == 1 {
			if _, ok := arr[0]["timeout"]; ok {
				continue
			}
		}
		rows = append(rows, arr...)
	}
	return rows, nil
}

func mapStr(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func isExecutableFile(path string) bool {
	if path == "" || strings.ContainsRune(path, 0) {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return false
	}
	return info.Mode().Perm()&0o111 != 0
}
