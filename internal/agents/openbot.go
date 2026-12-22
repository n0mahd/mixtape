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
	"unicode"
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

	openbotDBFilename        = "openbot.db"
	openbotAgentsLimit       = 100
	openbotMemoriesLimit     = 200
	openbotChannelsLimit     = 200
	openbotMCPServersLimit   = 200
	openbotMaxBodyColChars   = 131072
	openbotMaxMetaColChars   = 512
	openbotMaxPromptColChars = 131072
	openbotMaxSkillsPerDir   = 500
	redactedLineMarker       = "[REDACTED: secret-shaped line omitted by Mixtape]"
)

var openbotDBSidecars = [...]string{
	openbotDBFilename + "-wal",
	openbotDBFilename + "-shm",
	openbotDBFilename + "-journal",
}

var _ coreagents.Provider = (*OpenBotProvider)(nil)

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
// `projection_mcp_servers` are never queried or selected, and every generated
// file passes through `secret.FirstLine` redaction before returning.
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
				agentsRows, memoryRows, channelRows, mcpRows, dbTruncated = parseOpenBotRows(rows, strings.TrimSpace(opts.ExternalID))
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

	files, fileTruncated := buildOpenBotMarkdownFiles(agentsRows, memoryRows, channelRows, mcpRows, workspaceMD, skills)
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

const openbotDiscoverySQL = `SELECT 'table' AS _k, name FROM sqlite_master WHERE type = 'table' AND name IN (
  'projection_agents',
  'projection_agent_memories',
  'projection_channel_memories',
  'projection_mcp_servers'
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
	truncated bool,
) {
	var rawAgents, rawMems, rawChans, rawMCPs int
	for _, row := range rows {
		switch mapStr(row, "_k") {
		case "agent":
			rawAgents++
			if rawAgents > openbotAgentsLimit {
				truncated = true
				continue
			}
			item := openbotAgentRow{
				id:           firstNonEmpty(mapStr(row, "agent_id"), mapStr(row, "id")),
				slug:         strings.TrimSpace(mapStr(row, "slug")),
				name:         firstNonEmpty(mapStr(row, "display_name"), mapStr(row, "name"), mapStr(row, "slug"), mapStr(row, "id")),
				description:  strings.TrimSpace(mapStr(row, "description")),
				role:         strings.TrimSpace(mapStr(row, "role")),
				instructions: firstNonEmpty(mapStr(row, "system_prompt"), mapStr(row, "instructions")),
				model:        strings.TrimSpace(mapStr(row, "model")),
				provider:     strings.TrimSpace(mapStr(row, "provider")),
				status:       strings.TrimSpace(mapStr(row, "status")),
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
	return agents, memories, channels, mcps, truncated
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
	cleaned, ok := redactSecretLines(cleaned)
	if !ok {
		return "", true, false
	}
	truncated := false
	if len(cleaned) > coreagents.MaxFileBytes {
		cleaned = truncateUTF8Bytes(cleaned, coreagents.MaxFileBytes)
		truncated = true
		cleaned, ok = redactSecretLines(cleaned)
		if !ok {
			return "", true, false
		}
	}
	return cleaned, truncated, true
}

// redactSecretLines scrubs multiline PEM private keys, multiline logical/backslash/
// quoted/heredoc continuations, and any line flagged by secret.FirstLine / secret.Lines
// so returned RemoteFiles never leak secret bodies. Returns (cleaned, true) only when
// all bounds are unambiguous and secret.FirstLine no longer triggers; otherwise returns
// ("", false) so callers fail closed by omitting the file.
func redactSecretLines(text string) (string, bool) {
	cur := text
	ambiguous := false

	for range 4 {
		parts := strings.Split(cur, "\n")
		hitSet := make(map[int]struct{})
		markSpan := func(startLine, endLine int) {
			if startLine < 1 {
				startLine = 1
			}
			if endLine > len(parts) {
				endLine = len(parts)
			}
			for ln := startLine; ln <= endLine; ln++ {
				hitSet[ln] = struct{}{}
			}
		}

		// 1. Multiline PEM private key blocks (terminated or unterminated).
		for i := 0; i < len(parts); i++ {
			if !isPEMPrivateKeyBeginLine(parts[i]) {
				continue
			}
			markSpan(i+1, i+1)
			if isPEMPrivateKeyEndLine(parts[i]) {
				continue
			}
			endIdx := findPEMEndLine(parts, i+1)
			if endIdx >= 0 {
				markSpan(i+1, endIdx+1)
				i = endIdx
				continue
			}
			// Unterminated PEM: redact all consecutive PEM headers, base64 body lines,
			// and any blank lines bridging headers into base64 body.
			j := i + 1
			for j < len(parts) {
				if isPEMHeaderLine(parts[j]) || isPEMBase64Line(parts[j]) {
					markSpan(j+1, j+1)
					j++
					continue
				}
				if strings.TrimSpace(stripPEMPrefix(parts[j])) == "" {
					k := j + 1
					for k < len(parts) && strings.TrimSpace(stripPEMPrefix(parts[k])) == "" {
						k++
					}
					if k < len(parts) && (isPEMHeaderLine(parts[k]) || isPEMBase64Line(parts[k])) {
						markSpan(j+1, k)
						j = k
						continue
					}
				}
				break
			}
			i = j - 1
		}

		// 2. secret.Lines + secret.FirstLine with logical-line continuation spans
		//    (matching forEachLogicalLine in internal/core/secret/secret.go).
		logicalSpans := computeLogicalLineSpans(parts)
		rawHits := secret.Lines(cur)
		if ln, hit := secret.FirstLine(cur); hit {
			rawHits = append(rawHits, ln)
		}
		for _, ln := range rawHits {
			if ln < 1 || ln > len(parts) {
				continue
			}
			markSpan(ln, ln)
			if span, ok := logicalSpans[ln]; ok {
				markSpan(span[0], span[1])
			}
			if delim, ok := findHeredocDelimiter(parts[ln-1]); ok {
				if endIdx := findHeredocEnd(parts, ln, delim); endIdx >= 0 {
					markSpan(ln, endIdx+1)
				} else {
					ambiguous = true
				}
			}
			if quote, ok := findUnclosedTripleQuote(parts[ln-1]); ok {
				if endIdx := findClosingTripleQuote(parts, ln, quote); endIdx >= 0 {
					markSpan(ln, endIdx+1)
				} else {
					ambiguous = true
				}
			}
			if hasUnclosedAssignedDoubleQuote(parts[ln-1]) {
				if endIdx := findClosingDoubleQuoteLine(parts, ln); endIdx >= 0 {
					markSpan(ln, endIdx+1)
				} else {
					ambiguous = true
				}
			}
		}

		// 2b. Secret-named heredocs & multiline triple-quoted assignments (e.g.
		//     `SECRET_KEY=$(cat <<EOF ... EOF` or `API_KEY = """..."""`) where
		//     secret.Lines skips `$(...)` or multi-line quote bodies.
		for i := 0; i < len(parts); i++ {
			if !lineAssignsSecretName(parts[i]) {
				continue
			}
			if delim, ok := findHeredocDelimiter(parts[i]); ok {
				if endIdx := findHeredocEnd(parts, i+1, delim); endIdx >= 0 {
					markSpan(i+1, endIdx+1)
					i = endIdx
				} else {
					ambiguous = true
				}
				continue
			}
			if quote, ok := findUnclosedTripleQuote(parts[i]); ok {
				if endIdx := findClosingTripleQuote(parts, i+1, quote); endIdx >= 0 {
					markSpan(i+1, endIdx+1)
					i = endIdx
				} else {
					ambiguous = true
				}
			}
		}

		// 3. Backslash-continued logical lines checked via secret.Lines so split
		//    secrets across `\` continuations are caught and their entire span redacted.
		bsLines, bsSpans := backslashContinuationSpans(parts)
		if len(bsLines) != len(parts) {
			bsText := strings.Join(bsLines, "\n")
			for _, ln := range secret.Lines(bsText) {
				if ln >= 1 && ln <= len(bsSpans) {
					markSpan(bsSpans[ln-1][0], bsSpans[ln-1][1])
				}
			}
		}

		// 4. Extend any marked line that ends with a backslash continuation through
		//    the end of its continuation chain.
		if len(hitSet) > 0 {
			bsByLine := make(map[int][2]int, len(parts))
			for _, sp := range bsSpans {
				if sp[1] > sp[0] {
					for ln := sp[0]; ln <= sp[1]; ln++ {
						bsByLine[ln] = sp
					}
				}
			}
			initialHits := make([]int, 0, len(hitSet))
			for ln := range hitSet {
				initialHits = append(initialHits, ln)
			}
			for _, ln := range initialHits {
				if sp, ok := bsByLine[ln]; ok {
					markSpan(sp[0], sp[1])
				}
			}
		}

		if len(hitSet) == 0 {
			break
		}

		changed := false
		for ln := range hitSet {
			if ln >= 1 && ln <= len(parts) && parts[ln-1] != redactedLineMarker {
				parts[ln-1] = redactedLineMarker
				changed = true
			}
		}
		cur = strings.Join(parts, "\n")
		if !changed {
			break
		}
	}

	if ambiguous {
		return "", false
	}
	if _, stillHit := secret.FirstLine(cur); stillHit || len(secret.Lines(cur)) > 0 {
		return "", false
	}
	for _, p := range strings.Split(cur, "\n") {
		if isPEMPrivateKeyBeginLine(p) {
			return "", false
		}
	}
	return cur, true
}

func isPEMPrivateKeyBeginLine(line string) bool {
	upper := strings.ToUpper(line)
	return strings.Contains(upper, "-----BEGIN") && strings.Contains(upper, "PRIVATE KEY")
}

func isPEMPrivateKeyEndLine(line string) bool {
	upper := strings.ToUpper(line)
	return strings.Contains(upper, "-----END") && strings.Contains(upper, "PRIVATE KEY")
}

func findPEMEndLine(parts []string, startIdx int) int {
	limit := min(len(parts), startIdx+500)
	for j := startIdx; j < limit; j++ {
		if isPEMPrivateKeyEndLine(parts[j]) {
			return j
		}
		if isPEMPrivateKeyBeginLine(parts[j]) {
			return -1
		}
	}
	return -1
}

func stripPEMPrefix(line string) string {
	s := strings.TrimRight(line, "\r")
	for {
		trimmed := strings.TrimLeft(s, " \t")
		if after, ok := strings.CutPrefix(trimmed, ">"); ok {
			s = after
			continue
		}
		return trimmed
	}
}

func isPEMHeaderLine(line string) bool {
	s := strings.TrimSpace(stripPEMPrefix(line))
	colon := strings.IndexByte(s, ':')
	if colon <= 0 {
		return false
	}
	key := s[:colon]
	for i := range len(key) {
		b := key[i]
		ok := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
		if !ok {
			return false
		}
	}
	switch strings.ToLower(key) {
	case "proc-type", "dek-info", "version", "comment", "hash", "charset", "messageid", "cipher", "kdf":
		return true
	default:
		return false
	}
}

func isPEMBase64Line(line string) bool {
	s := strings.TrimSpace(stripPEMPrefix(line))
	s = strings.TrimRight(s, ",;\\+")
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "\"'`")
	if len(s) < 2 {
		return false
	}
	var hasUpper, hasLower, hasDigit, hasSym bool
	for i := range len(s) {
		b := s[i]
		switch {
		case b >= 'A' && b <= 'Z':
			hasUpper = true
		case b >= 'a' && b <= 'z':
			hasLower = true
		case b >= '0' && b <= '9':
			hasDigit = true
		case b == '+' || b == '/' || b == '=' || b == '-' || b == '_':
			hasSym = true
		default:
			return false
		}
	}
	if strings.HasSuffix(s, "=") || strings.HasPrefix(s, "=") {
		return true
	}
	if len(s) >= 16 {
		return true
	}
	classes := 0
	if hasUpper {
		classes++
	}
	if hasLower {
		classes++
	}
	if hasDigit {
		classes++
	}
	if hasSym {
		classes++
	}
	return len(s) >= 4 && classes >= 2
}

// computeLogicalLineSpans mirrors forEachLogicalLine in internal/core/secret/secret.go,
// returning 1-based [start, end] physical line spans for multi-line logical continuations.
func computeLogicalLineSpans(parts []string) map[int][2]int {
	spans := make(map[int][2]int)
	hasCurrent := false
	currentStart := 0
	currentEnd := 0
	hasOpenParen := false
	hasCloseParen := false
	open := false
	lastNonSpace := byte(0)

	for i, raw := range parts {
		line := strings.TrimRight(raw, "\r")
		t := strings.TrimLeftFunc(line, unicode.IsSpace)
		continues := open && len(t) > 0 && (t[0] == '"' || t[0] == '\'')
		if continues && hasCurrent {
			currentEnd = i + 1
			trimmed := strings.TrimRightFunc(t, unicode.IsSpace)
			if len(trimmed) > 0 {
				lastNonSpace = trimmed[len(trimmed)-1]
			}
			if strings.IndexByte(t, ')') >= 0 {
				hasCloseParen = true
			}
			open = (lastNonSpace == '"' || lastNonSpace == '\'') && hasOpenParen && !hasCloseParen
		} else {
			if hasCurrent && currentEnd > currentStart {
				spans[currentStart] = [2]int{currentStart, currentEnd}
			}
			hasCurrent = true
			currentStart = i + 1
			currentEnd = i + 1
			trimmed := strings.TrimRightFunc(line, unicode.IsSpace)
			if len(trimmed) > 0 {
				lastNonSpace = trimmed[len(trimmed)-1]
			} else {
				lastNonSpace = 0
			}
			hasOpenParen = strings.IndexByte(line, '(') >= 0
			hasCloseParen = strings.IndexByte(line, ')') >= 0
			open = (lastNonSpace == '"' || lastNonSpace == '\'') && hasOpenParen && !hasCloseParen
		}
	}
	if hasCurrent && currentEnd > currentStart {
		spans[currentStart] = [2]int{currentStart, currentEnd}
	}
	return spans
}

func backslashContinuationSpans(parts []string) ([]string, [][2]int) {
	joined := make([]string, 0, len(parts))
	spans := make([][2]int, 0, len(parts))
	i := 0
	for i < len(parts) {
		start := i + 1
		var b strings.Builder
		for {
			raw := strings.TrimRight(parts[i], "\r")
			if strings.HasSuffix(raw, "\\") && !strings.HasSuffix(raw, "\\\\") && i+1 < len(parts) {
				b.WriteString(raw[:len(raw)-1])
				i++
				continue
			}
			b.WriteString(raw)
			break
		}
		end := i + 1
		joined = append(joined, b.String())
		spans = append(spans, [2]int{start, end})
		i++
	}
	return joined, spans
}

type heredocDelim struct {
	tag       string
	stripTabs bool
}

func findHeredocDelimiter(line string) (heredocDelim, bool) {
	idx := strings.Index(line, "<<")
	if idx < 0 {
		return heredocDelim{}, false
	}
	rest := line[idx+2:]
	if strings.HasPrefix(rest, "<") {
		// Bash here-string `<<<`, not a multiline heredoc.
		return heredocDelim{}, false
	}
	stripTabs := false
	if after, ok := strings.CutPrefix(rest, "-"); ok {
		stripTabs = true
		rest = after
	}
	rest = strings.TrimLeft(rest, " \t")
	if rest == "" {
		return heredocDelim{}, false
	}
	var quote byte
	if rest[0] == '\'' || rest[0] == '"' {
		quote = rest[0]
		rest = rest[1:]
	}
	end := 0
	for end < len(rest) {
		c := rest[end]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			end++
			continue
		}
		break
	}
	if end == 0 {
		return heredocDelim{}, false
	}
	tag := rest[:end]
	if quote != 0 && (end >= len(rest) || rest[end] != quote) {
		return heredocDelim{}, false
	}
	return heredocDelim{tag: tag, stripTabs: stripTabs}, true
}

func findHeredocEnd(parts []string, startIdx int, delim heredocDelim) int {
	for j := startIdx; j < len(parts); j++ {
		cand := strings.TrimRight(parts[j], "\r")
		if delim.stripTabs {
			cand = strings.TrimLeft(cand, "\t")
		}
		if cand == delim.tag {
			return j
		}
	}
	return -1
}

func findUnclosedTripleQuote(line string) (string, bool) {
	for _, q := range [...]string{`"""`, `'''`} {
		if strings.Count(line, q)%2 == 1 {
			return q, true
		}
	}
	return "", false
}

func findClosingTripleQuote(parts []string, startIdx int, quote string) int {
	for j := startIdx; j < len(parts); j++ {
		if strings.Count(parts[j], quote)%2 == 1 {
			return j
		}
	}
	return -1
}

func countUnescapedDoubleQuotes(s string) int {
	count := 0
	escaped := false
	for i := range len(s) {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == '"' {
			count++
		}
	}
	return count
}

func hasUnclosedAssignedDoubleQuote(line string) bool {
	if strings.Contains(line, `"""`) {
		return false
	}
	sep := strings.IndexAny(line, "=:")
	if sep < 0 {
		return false
	}
	return countUnescapedDoubleQuotes(line[sep+1:])%2 == 1
}

func findClosingDoubleQuoteLine(parts []string, startIdx int) int {
	for j := startIdx; j < len(parts); j++ {
		if countUnescapedDoubleQuotes(parts[j])%2 == 1 {
			return j
		}
	}
	return -1
}

func lineAssignsSecretName(line string) bool {
	sep := strings.IndexAny(line, "=:")
	if sep <= 0 {
		return false
	}
	lhs := strings.TrimSpace(line[:sep])
	if fields := strings.Fields(lhs); len(fields) > 0 {
		lhs = fields[len(fields)-1]
	}
	lhs = strings.Trim(lhs, "\"'`")
	return lhs != "" && secret.IsName(lhs)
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
