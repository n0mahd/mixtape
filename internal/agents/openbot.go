//go:build unix

package agents

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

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
)

// OpenBotCollectOptions configures one read-only OpenBot snapshot collection pass.
type OpenBotCollectOptions struct {
	// DataDir is the OpenBot data directory holding openbot.db (and optionally workspace/).
	DataDir string
	// WorkspaceDir optionally points to the OpenBot workspace directory holding AGENTS.md
	// and .agents/skills or .claude/skills. When empty, checks <DataDir>/workspace and <DataDir>.
	WorkspaceDir string
	// ExternalID optionally filters collected agent/memory rows to one OpenBot agent ID.
	ExternalID string
	// SQLite3Bin optionally overrides the sqlite3 executable path.
	SQLite3Bin string
	// Timeout overrides DefaultSQLiteTimeout when > 0.
	Timeout time.Duration
	// Now optionally overrides wall-clock time (for deterministic tests).
	Now func() time.Time
}

// OpenBotProvider implements coreagents.Provider for read-only Phase 1 OpenBot backups.
type OpenBotProvider struct {
	DataDir      string
	WorkspaceDir string
	SQLite3Bin   string
	Timeout      time.Duration
	Now          func() time.Time
}

// Kind returns coreagents.ProviderOpenBot.
func (p *OpenBotProvider) Kind() coreagents.ProviderKind {
	return coreagents.ProviderOpenBot
}

// Capabilities declares Phase 1 OpenBot collection as pull-only (backup-only).
func (p *OpenBotProvider) Capabilities() coreagents.ProviderCapabilities {
	return coreagents.ProviderCapabilities{
		CanPull: true,
		CanPush: false,
	}
}

// Fetch reads a bounded, secret-scrubbed, read-only snapshot from the configured OpenBot install.
func (p *OpenBotProvider) Fetch(ctx context.Context, cfg coreagents.WorkspaceConfig, _ *kernel.SecretString) (coreagents.RemoteSnapshot, error) {
	return CollectOpenBotSnapshot(ctx, OpenBotCollectOptions{
		DataDir:      p.DataDir,
		WorkspaceDir: p.WorkspaceDir,
		ExternalID:   cfg.ExternalID,
		SQLite3Bin:   p.SQLite3Bin,
		Timeout:      p.Timeout,
		Now:          p.Now,
	})
}

// Push always refuses writes in Phase 1 because OpenBot sync is strictly backup-only.
func (p *OpenBotProvider) Push(_ context.Context, _ coreagents.WorkspaceConfig, _ *kernel.SecretString, _ []coreagents.RemoteFile) error {
	return errors.New("openbot provider is backup-only and does not support pushing local edits")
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
// prompt bodies, MCP credentials, or webhook tables.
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

	sqlite3Bin := opts.SQLite3Bin
	if sqlite3Bin != "" {
		if !isExecutableFile(sqlite3Bin) {
			return nil, fmt.Errorf("sqlite3 binary %q is not an executable regular file", sqlite3Bin)
		}
	} else {
		sqlite3Bin = FindSQLite3Binary()
		if sqlite3Bin == "" {
			return nil, errors.New("sqlite3 binary not found in PATH or standard directories")
		}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultSQLiteTimeout
	}

	schema, schemaErr := discoverOpenBotSchema(ctx, sqlite3Bin, dataRoot, dbPath, timeout)
	if schemaErr != nil {
		return nil, schemaErr
	}
	if !schema.tables["projection_agents"] {
		return nil, nil
	}

	sqlScript := buildOpenBotDiscoverySQL(schema)
	if sqlScript == "" {
		return nil, nil
	}
	rows, qErr := queryOpenBotSQLite(ctx, sqlite3Bin, dataRoot, dbPath, sqlScript, timeout)
	if qErr != nil {
		return nil, qErr
	}

	skillsCount := 0
	wsDir, _ := resolveOpenBotWorkspaceDir(cleanDataDir, opts.WorkspaceDir)
	if wsDir != "" {
		skillsCount = countOpenBotWorkspaceSkills(wsDir)
	}

	return parseOpenBotDiscoveryRows(rows, strings.TrimSpace(opts.ExternalID), skillsCount, detectedAt), nil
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
		sql.WriteString(buildBoundedSelect("agent_meta", "projection_agents", schema.cols["projection_agents"], []colCap{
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
			{name: "agent_json", maxChars: openbotMaxAgentJSONChars},
			{name: "updated_at", maxChars: openbotMaxMetaColChars},
		}, coreagents.MaxDiscoveredAgentsPerMachine))
	}

	writeCountQuery := func(tag, table string) {
		if !schema.tables[table] {
			return
		}
		cols := schema.cols[table]
		whereClause := ""
		if cols["deleted_at"] {
			whereClause = " WHERE deleted_at IS NULL"
		}
		if cols["agent_id"] {
			fmt.Fprintf(&sql, "SELECT '%s' AS _k, COALESCE(CAST(agent_id AS TEXT), '') AS agent_id, COUNT(*) AS cnt FROM %s%s GROUP BY COALESCE(CAST(agent_id AS TEXT), '') LIMIT %d;\n",
				tag, table, whereClause, openbotAgentsLimit)
		} else {
			fmt.Fprintf(&sql, "SELECT '%s' AS _k, '' AS agent_id, COUNT(*) AS cnt FROM %s%s;\n",
				tag, table, whereClause)
		}
	}

	writeCountQuery("cnt_agent_mem", "projection_agent_memories")
	writeCountQuery("cnt_chan_mem", "projection_channel_memories")
	writeCountQuery("cnt_agent_rt", "projection_agent_routines")
	writeCountQuery("cnt_chan_rt", "projection_channel_routines")
	writeCountQuery("cnt_mcp", "projection_mcp_servers")

	return sql.String()
}

// openbotAgentJSONAllowlist strictly limits which keys may be extracted when
// falling back to projection_agents.agent_json; credential/secret/token keys
// are silently dropped at decode time.
type openbotAgentJSONAllowlist struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Description string `json:"description"`
	Model       string `json:"model"`
	Provider    string `json:"provider"`
	Status      string `json:"status"`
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
	return openbotAgentJSONAllowlist{
		ID:          readStr("id"),
		Slug:        readStr("slug"),
		Name:        readStr("name"),
		DisplayName: readStr("display_name"),
		Role:        readStr("role"),
		Description: readStr("description"),
		Model:       readStr("model"),
		Provider:    readStr("provider"),
		Status:      readStr("status"),
	}
}

func parseOpenBotDiscoveryRows(rows []map[string]any, filterExtID string, skillsCount int, detectedAt int64) []coreagents.DiscoveredAgent {
	type agentMeta struct {
		id          string
		slug        string
		displayName string
		role        string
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
			if filterExtID != "" && id != filterExtID && slug != filterExtID {
				continue
			}
			agentsList = append(agentsList, agentMeta{
				id:          id,
				slug:        slug,
				displayName: displayName,
				role:        role,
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
			CanPush:       false,
			DetectedAt:    detectedAt,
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
// secret-redacted Markdown files.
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
		agentsRows   []openbotAgentRow
		memoryRows   []openbotMemoryRow
		channelRows  []openbotChannelRow
		mcpRows      []openbotMCPRow
		routineRows  []openbotRoutineRow
		dbTruncated  bool
		dbPresent    bool
		detectedExt  string
		workspaceMD  string
		skills       []openbotSkillEntry
		wsIncomplete bool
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
		sqlite3Bin := opts.SQLite3Bin
		if sqlite3Bin != "" {
			if !isExecutableFile(sqlite3Bin) {
				return coreagents.RemoteSnapshot{}, fmt.Errorf("sqlite3 binary %q is not an executable regular file", sqlite3Bin)
			}
		} else {
			sqlite3Bin = FindSQLite3Binary()
			if sqlite3Bin == "" {
				return coreagents.RemoteSnapshot{}, errors.New("sqlite3 binary not found in PATH or standard directories")
			}
		}

		schema, schemaErr := discoverOpenBotSchema(ctx, sqlite3Bin, dataRoot, dbPath, timeout)
		if schemaErr != nil {
			return coreagents.RemoteSnapshot{}, schemaErr
		}
		if len(schema.tables) == 0 {
			// A non-empty openbot.db with zero recognized projection_* tables cannot
			// confirm the full remote inventory (e.g. unmigrated or schema-drifted DB).
			complete = false
		} else {
			sqlScript := buildOpenBotSnapshotSQL(schema)
			if sqlScript != "" {
				rows, qErr := queryOpenBotSQLite(ctx, sqlite3Bin, dataRoot, dbPath, sqlScript, timeout)
				if qErr != nil {
					return coreagents.RemoteSnapshot{}, qErr
				}
				agentsRows, memoryRows, channelRows, mcpRows, routineRows, dbTruncated = parseOpenBotRows(rows, strings.TrimSpace(opts.ExternalID))
				if dbTruncated {
					complete = false
				}
			}
		}
	}

	if opts.ExternalID != "" {
		detectedExt = strings.TrimSpace(opts.ExternalID)
	} else if len(agentsRows) == 1 && agentsRows[0].id != "" {
		detectedExt = agentsRows[0].id
	}

	wsDir, wsExplicit := resolveOpenBotWorkspaceDir(cleanDataDir, opts.WorkspaceDir)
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
		Provider:          coreagents.ProviderOpenBot,
		ExternalID:        detectedExt,
		FetchedAt:         fetchedAt,
		CompleteInventory: complete,
		Files:             files,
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

func buildBoundedSelect(tag, table string, tableCols map[string]bool, allow []colCap, limit int) string {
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
	whereClause := ""
	if tableCols["deleted_at"] {
		whereClause = " WHERE deleted_at IS NULL"
	}
	orderCols := make([]string, 0, 2)
	if tableCols["updated_at"] {
		orderCols = append(orderCols, "updated_at DESC")
	}
	switch {
	case tableCols["id"]:
		orderCols = append(orderCols, "id ASC")
	case tableCols["routine_id"]:
		orderCols = append(orderCols, "routine_id ASC")
	case tableCols["agent_id"]:
		orderCols = append(orderCols, "agent_id ASC")
	case tableCols["server_id"]:
		orderCols = append(orderCols, "server_id ASC")
	case tableCols["channel_id"]:
		orderCols = append(orderCols, "channel_id ASC")
	case tableCols["name"]:
		orderCols = append(orderCols, "name ASC")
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

	if schema.tables["projection_agents"] {
		sql.WriteString(buildBoundedSelect("agent", "projection_agents", schema.cols["projection_agents"], []colCap{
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
			{name: "agent_json", maxChars: openbotMaxAgentJSONChars},
			{name: "updated_at", maxChars: openbotMaxMetaColChars},
		}, openbotAgentsLimit))
	}

	if schema.tables["projection_agent_memories"] {
		sql.WriteString(buildBoundedSelect("agent_memory", "projection_agent_memories", schema.cols["projection_agent_memories"], []colCap{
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
			{name: "summary", maxChars: 4096},
			{name: "updated_at", maxChars: openbotMaxMetaColChars},
		}, openbotMemoriesLimit))
	}

	if schema.tables["projection_channel_memories"] {
		sql.WriteString(buildBoundedSelect("channel_memory", "projection_channel_memories", schema.cols["projection_channel_memories"], []colCap{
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
			{name: "summary", maxChars: 4096},
			{name: "updated_at", maxChars: openbotMaxMetaColChars},
		}, openbotChannelsLimit))
	}

	if schema.tables["projection_mcp_servers"] {
		// SECURITY INVARIANT: strict non-secret allowlist.
		// NEVER select headers_json, env_json, args_json, headers, env, token, secret, or credentials.
		sql.WriteString(buildBoundedSelect("mcp_server", "projection_mcp_servers", schema.cols["projection_mcp_servers"], []colCap{
			{name: "id", maxChars: openbotMaxMetaColChars},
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
		}, openbotMCPServersLimit))
	}

	// SECURITY INVARIANT: strict non-secret column allowlists for the 4 routine/trigger tables.
	// NEVER select headers_json, env_json, secret*, token*, auth*, webhook_token, webhook_secret,
	// or any webhook table (projection_routine_webhooks, projection_channel_routine_webhooks, projection_webhook_*).
	routineAllowCols := []colCap{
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
		{name: "instructions", maxChars: openbotMaxPromptColChars},
		{name: "schedule", maxChars: openbotMaxMetaColChars},
		{name: "cron", maxChars: openbotMaxMetaColChars},
		{name: "timezone", maxChars: openbotMaxMetaColChars},
		{name: "interval_ms", maxChars: 64},
		{name: "trigger_type", maxChars: openbotMaxMetaColChars},
		{name: "kind", maxChars: openbotMaxMetaColChars},
		{name: "event", maxChars: openbotMaxMetaColChars},
		{name: "enabled", maxChars: 32},
		{name: "status", maxChars: openbotMaxMetaColChars},
		{name: "model", maxChars: openbotMaxMetaColChars},
		{name: "updated_at", maxChars: openbotMaxMetaColChars},
	}

	triggerAllowCols := []colCap{
		{name: "id", maxChars: openbotMaxMetaColChars},
		{name: "routine_id", maxChars: openbotMaxMetaColChars},
		{name: "agent_id", maxChars: openbotMaxMetaColChars},
		{name: "channel_id", maxChars: openbotMaxMetaColChars},
		{name: "trigger_type", maxChars: openbotMaxMetaColChars},
		{name: "kind", maxChars: openbotMaxMetaColChars},
		{name: "schedule", maxChars: openbotMaxMetaColChars},
		{name: "cron", maxChars: openbotMaxMetaColChars},
		{name: "timezone", maxChars: openbotMaxMetaColChars},
		{name: "interval_ms", maxChars: 64},
		{name: "event", maxChars: openbotMaxMetaColChars},
		{name: "enabled", maxChars: 32},
		{name: "status", maxChars: openbotMaxMetaColChars},
		{name: "updated_at", maxChars: openbotMaxMetaColChars},
	}

	if schema.tables["projection_agent_routines"] {
		sql.WriteString(buildBoundedSelect("agent_routine", "projection_agent_routines", schema.cols["projection_agent_routines"], routineAllowCols, openbotRoutinesLimit))
	}
	if schema.tables["projection_channel_routines"] {
		sql.WriteString(buildBoundedSelect("channel_routine", "projection_channel_routines", schema.cols["projection_channel_routines"], routineAllowCols, openbotRoutinesLimit))
	}
	if schema.tables["projection_routine_triggers"] {
		sql.WriteString(buildBoundedSelect("routine_trigger", "projection_routine_triggers", schema.cols["projection_routine_triggers"], triggerAllowCols, openbotRoutineTriggersLimit))
	}
	if schema.tables["projection_channel_routine_triggers"] {
		sql.WriteString(buildBoundedSelect("channel_routine_trigger", "projection_channel_routine_triggers", schema.cols["projection_channel_routine_triggers"], triggerAllowCols, openbotRoutineTriggersLimit))
	}

	return sql.String()
}

type openbotAgentRow struct {
	id           string
	slug         string
	name         string
	description  string
	role         string
	instructions string
	model        string
	provider     string
	status       string
	updatedAt    string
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

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func parseOpenBotRows(rows []map[string]any, filterExtID string) (
	agents []openbotAgentRow,
	memories []openbotMemoryRow,
	channels []openbotChannelRow,
	mcps []openbotMCPRow,
	routines []openbotRoutineRow,
	truncated bool,
) {
	var (
		rawAgents, rawMems, rawChans, rawMCPs int
		rawAgentRoutines, rawChannelRoutines  int
		rawRoutineTrigs, rawChannelTrigs      int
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
			title:        firstNonEmpty(mapStr(row, "title"), mapStr(row, "name"), mapStr(row, "slug"), mapStr(row, "id")),
			description:  strings.TrimSpace(mapStr(row, "description")),
			prompt:       strings.TrimSpace(mapStr(row, "prompt")),
			instructions: strings.TrimSpace(mapStr(row, "instructions")),
			schedule:     strings.TrimSpace(mapStr(row, "schedule")),
			cron:         strings.TrimSpace(mapStr(row, "cron")),
			timezone:     strings.TrimSpace(mapStr(row, "timezone")),
			intervalMS:   strings.TrimSpace(mapStr(row, "interval_ms")),
			triggerType:  strings.TrimSpace(mapStr(row, "trigger_type")),
			kind:         strings.TrimSpace(mapStr(row, "kind")),
			event:        strings.TrimSpace(mapStr(row, "event")),
			enabled:      normalizeBoolText(mapStr(row, "enabled")),
			status:       strings.TrimSpace(mapStr(row, "status")),
			model:        strings.TrimSpace(mapStr(row, "model")),
			updatedAt:    strings.TrimSpace(mapStr(row, "updated_at")),
		}
	}
	parseTrigger := func(row map[string]any, scope string) openbotRoutineTriggerRow {
		return openbotRoutineTriggerRow{
			scope:       scope,
			id:          strings.TrimSpace(mapStr(row, "id")),
			routineID:   strings.TrimSpace(mapStr(row, "routine_id")),
			agentID:     strings.TrimSpace(mapStr(row, "agent_id")),
			channelID:   strings.TrimSpace(mapStr(row, "channel_id")),
			triggerType: strings.TrimSpace(mapStr(row, "trigger_type")),
			kind:        strings.TrimSpace(mapStr(row, "kind")),
			schedule:    strings.TrimSpace(mapStr(row, "schedule")),
			cron:        strings.TrimSpace(mapStr(row, "cron")),
			timezone:    strings.TrimSpace(mapStr(row, "timezone")),
			intervalMS:  strings.TrimSpace(mapStr(row, "interval_ms")),
			event:       strings.TrimSpace(mapStr(row, "event")),
			enabled:     normalizeBoolText(mapStr(row, "enabled")),
			status:      strings.TrimSpace(mapStr(row, "status")),
			updatedAt:   strings.TrimSpace(mapStr(row, "updated_at")),
		}
	}
	for _, row := range rows {
		switch mapStr(row, "_k") {
		case "agent":
			rawAgents++
			if rawAgents > openbotAgentsLimit {
				truncated = true
				continue
			}
			fallback := parseOpenBotAgentJSONAllowlist(mapStr(row, "agent_json"))
			item := openbotAgentRow{
				id:           firstNonEmpty(mapStr(row, "agent_id"), mapStr(row, "id"), fallback.ID),
				slug:         firstNonEmpty(mapStr(row, "slug"), fallback.Slug),
				name:         firstNonEmpty(mapStr(row, "display_name"), mapStr(row, "name"), fallback.DisplayName, fallback.Name, mapStr(row, "slug"), fallback.Slug, mapStr(row, "id"), fallback.ID),
				description:  firstNonEmpty(mapStr(row, "description"), fallback.Description),
				role:         firstNonEmpty(mapStr(row, "role"), fallback.Role),
				instructions: firstNonEmpty(mapStr(row, "system_prompt"), mapStr(row, "instructions")),
				model:        firstNonEmpty(mapStr(row, "model"), fallback.Model),
				provider:     firstNonEmpty(mapStr(row, "provider"), fallback.Provider),
				status:       firstNonEmpty(mapStr(row, "status"), fallback.Status),
				updatedAt:    strings.TrimSpace(mapStr(row, "updated_at")),
			}
			if filterExtID != "" && item.id != filterExtID && item.slug != filterExtID {
				continue
			}
			agents = append(agents, item)

		case "agent_memory":
			rawMems++
			if rawMems > openbotMemoriesLimit {
				truncated = true
				continue
			}
			item := openbotMemoryRow{
				id:        firstNonEmpty(mapStr(row, "memory_id"), mapStr(row, "id")),
				agentID:   strings.TrimSpace(mapStr(row, "agent_id")),
				slug:      firstNonEmpty(mapStr(row, "slug"), mapStr(row, "key")),
				title:     firstNonEmpty(mapStr(row, "title"), mapStr(row, "name"), mapStr(row, "key"), mapStr(row, "slug"), mapStr(row, "id")),
				category:  firstNonEmpty(mapStr(row, "category"), mapStr(row, "kind"), mapStr(row, "scope")),
				content:   firstNonEmpty(mapStr(row, "content"), mapStr(row, "body"), mapStr(row, "value"), mapStr(row, "summary")),
				updatedAt: strings.TrimSpace(mapStr(row, "updated_at")),
			}
			if filterExtID != "" && item.agentID != "" && item.agentID != filterExtID {
				continue
			}
			memories = append(memories, item)

		case "channel_memory":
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
				title:       firstNonEmpty(mapStr(row, "title"), mapStr(row, "channel_name"), mapStr(row, "name"), mapStr(row, "channel_id"), mapStr(row, "id")),
				content:     firstNonEmpty(mapStr(row, "content"), mapStr(row, "body"), mapStr(row, "summary")),
				updatedAt:   strings.TrimSpace(mapStr(row, "updated_at")),
			}
			if filterExtID != "" && item.agentID != "" && item.agentID != filterExtID {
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
				id:          firstNonEmpty(mapStr(row, "server_id"), mapStr(row, "id")),
				name:        firstNonEmpty(mapStr(row, "display_name"), mapStr(row, "name"), mapStr(row, "slug"), mapStr(row, "id")),
				transport:   firstNonEmpty(mapStr(row, "transport"), mapStr(row, "type"), mapStr(row, "kind")),
				url:         sanitizeMCPURL(firstNonEmpty(mapStr(row, "url"), mapStr(row, "endpoint"))),
				command:     strings.TrimSpace(mapStr(row, "command")),
				enabled:     normalizeBoolText(mapStr(row, "enabled")),
				status:      strings.TrimSpace(mapStr(row, "status")),
				agentID:     strings.TrimSpace(mapStr(row, "agent_id")),
				description: strings.TrimSpace(mapStr(row, "description")),
				updatedAt:   strings.TrimSpace(mapStr(row, "updated_at")),
			}
			if filterExtID != "" && item.agentID != "" && item.agentID != filterExtID {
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
			if filterExtID != "" && item.agentID != "" && item.agentID != filterExtID {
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
			if filterExtID != "" && item.agentID != "" && item.agentID != filterExtID {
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
	return agents, memories, channels, mcps, routines, truncated
}

func resolveOpenBotWorkspaceDir(cleanDataDir, explicitWorkspace string) (string, bool) {
	if trimmed := strings.TrimSpace(explicitWorkspace); trimmed != "" {
		return filepath.Clean(trimmed), true
	}
	candidate := filepath.Join(cleanDataDir, "workspace")
	if _, err := os.Lstat(candidate); err == nil {
		return candidate, false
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

	// Optional <workspace>/AGENTS.md
	rawMD, mdErr := wsRoot.ReadFileCapped("AGENTS.md", coreagents.MaxFileBytes)
	switch {
	case mdErr == nil:
		if utf8.Valid(rawMD) && !bytes.ContainsRune(rawMD, 0) {
			agentsMD = strings.TrimSpace(string(rawMD))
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

	if instrMD, ok := renderInstructionsMD(agentsRows, workspaceMD); ok {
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

	return strings.TrimRight(b.String(), "\n") + "\n"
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
			if ag.provider != "" || ag.model != "" {
				fmt.Fprintf(&b, "- **Model:** %s\n", cleanInline(strings.TrimSpace(ag.provider+" / "+ag.model)))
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
