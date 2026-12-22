//go:build unix

package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
)

// SQLite CLI execution limits matching crates/mixtape-client/src/board/t3_sqlite.rs.
const (
	// DefaultSQLiteTimeout is the default wall-clock timeout for a single sqlite3 query.
	DefaultSQLiteTimeout = 5 * time.Second
	htmlRenderTimeout    = 2 * time.Second
	// MaxSQLiteStdoutBytes is the maximum stdout accepted from sqlite3 before aborting.
	MaxSQLiteStdoutBytes           = 8 * 1024 * 1024
	maxSQLiteStderrBytes           = 16 * 1024
	maxHTMLRenderThreads           = 48
	maxHTMLRenderRows              = 64
	maxContextThreads              = 24
	maxEarlierContextMessageBytes  = 16 * 1024
	maxContextAttachmentsJSONBytes = 16 * 1024
	maxQuestionCandidateThreads    = 48
	maxQuestionAssistantTailChars  = 8 * 1024
	maxOtherAssistantTailChars     = 1024
	sqlThreadNotSettledPlaceholder = "payload_json"
)

// T3SqliteSnapshot is the raw snapshot extracted read-only from T3's statev2.sqlite.
type T3SqliteSnapshot struct {
	Projects          []RawProject
	Threads           []RawThread
	InactiveThreads   []RawInactiveThread
	LatestRuns        []RawLatestRun
	SubagentCounts    []RawSubagentRollup
	RuntimeRequests   []RawRuntimeRequest
	BlockerTurnItems  []RawBlockerTurnItem
	HTMLRenders       []RawHTMLRender
	AssistantMessages []RawAssistantMessage
	ThreadMessages    []RawThreadMessage
	WorkflowWaits     []RawWorkflowWait
}

// RawInactiveThread is a settled, archived, snoozed, or deleted thread row used
// strictly to cross-reference and exclude stale coordinator boards and thread_refs.
type RawInactiveThread struct {
	ThreadID       string
	ProjectID      string
	Title          string
	ParentThreadID *string
	HasSubagents   bool
}

// RawProject is a raw row from projection_projects.
type RawProject struct {
	ProjectID     string
	Title         string
	WorkspaceRoot string
	UpdatedAt     string
}

// RawThread is a raw row from orchestration_v2_projection_threads.
type RawThread struct {
	ThreadID         string
	ProjectID        string
	Title            string
	UpdatedAt        string
	Branch           *string
	ParentThreadID   *string
	RootThreadID     *string
	Relationship     *string
	SettledOverride  *string
	SettledAt        *string
	UnsettledAt      *string
	SnoozedUntil     *string
	PullRequestsJSON *string
}

// RawLatestRun is the latest run row per active thread.
type RawLatestRun struct {
	ThreadID    string
	RunID       string
	Status      string
	CompletedAt *string
}

// RawSubagentRollup aggregates subagent statuses for one parent thread.
type RawSubagentRollup struct {
	ThreadID  string
	Running   uint32
	Completed uint32
	Failed    uint32
	Total     uint32
}

// RawRuntimeRequest is an unresolved runtime request row (never holds secret values).
type RawRuntimeRequest struct {
	RuntimeRequestID string
	ThreadID         string
	Kind             string
	Status           string
	CreatedAt        string
	Title            *string
	Prompt           *string
	Reason           *string
	Label            *string
	Hint             *string
	Command          *string
	QuestionsJSON    *string
	OptionsJSON      *string
}

// RawBlockerTurnItem is a non-terminal blocker turn item row (never holds secret values).
type RawBlockerTurnItem struct {
	TurnItemID    string
	ThreadID      string
	ItemType      string
	Status        string
	UpdatedAt     string
	RequestID     *string
	Title         *string
	Label         *string
	Reason        *string
	Prompt        *string
	Hint          *string
	QuestionsJSON *string
	OptionsJSON   *string
}

// RawHTMLRender is a completed html_render dynamic_tool row.
type RawHTMLRender struct {
	ThreadID   string
	TurnItemID string
	UpdatedAt  string
	OutputText string
}

// RawAssistantMessage holds the latest assistant turn tail and attachments JSON for a thread.
type RawAssistantMessage struct {
	ThreadID        string
	TextTail        *string
	AttachmentsJSON *string
}

// RawThreadMessage holds one recent non-streaming user or assistant message for a thread.
type RawThreadMessage struct {
	ThreadID        string
	MessageID       string
	Role            string
	CreatedAt       string
	Text            string
	AttachmentsJSON *string
	TotalTurns      int
}

// RawWorkflowWait is an open workflow_waits row joined with workflow_runs.
type RawWorkflowWait struct {
	RunID       string
	WaitName    string
	Workflow    string
	OpenedAt    string
	Deadline    *string
	RequestJSON *string
	RunTitle    *string
	RunStatus   *string
	RunDetail   *string
	SubjectKey  *string
	InputJSON   *string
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

// ReadT3Snapshot reads a bounded read-only snapshot from <t3UserdataDir>/statev2.sqlite.
// Returns (zero, false, nil) cleanly when sqlite3 is absent or statev2.sqlite does not exist.
// Refuses symlinks, non-regular files (FIFOs/sockets/dirs), and paths starting with '-'.
func ReadT3Snapshot(ctx context.Context, t3UserdataDir, sqlite3Bin string, timeout time.Duration) (T3SqliteSnapshot, bool, error) {
	if timeout <= 0 {
		timeout = DefaultSQLiteTimeout
	}
	dbPath, exists, err := validateRegularFileForCLI(t3UserdataDir, "statev2.sqlite")
	if err != nil {
		return T3SqliteSnapshot{}, false, err
	}
	if !exists {
		return T3SqliteSnapshot{}, false, nil
	}

	resolvedBin := sqlite3Bin
	if resolvedBin != "" {
		if !isExecutableFile(resolvedBin) {
			return T3SqliteSnapshot{}, false, nil
		}
	} else {
		resolvedBin = FindSQLite3Binary()
		if resolvedBin == "" {
			return T3SqliteSnapshot{}, false, nil
		}
	}

	tables, projCols, err := discoverSchema(ctx, resolvedBin, dbPath, timeout)
	if err != nil {
		return T3SqliteSnapshot{}, false, err
	}
	if len(tables) == 0 {
		return T3SqliteSnapshot{}, true, nil
	}

	sqlScript := buildSnapshotSQL(tables, projCols)
	if sqlScript == "" {
		return T3SqliteSnapshot{}, true, nil
	}

	rows, err := runSQLite3JSON(ctx, resolvedBin, dbPath, sqlScript, timeout)
	if err != nil {
		return T3SqliteSnapshot{}, false, err
	}
	snap := parseSnapshotRows(rows)

	// Best-effort html_render preview lookup: isolated with a tight timeout so cold-cache
	// scans never fail core board collection.
	if tables["orchestration_v2_projection_threads"] && tables["orchestration_v2_projection_turn_items"] {
		htmlSQL := buildHTMLRenderSQL()
		htmlTimeout := min(timeout, htmlRenderTimeout)
		if htmlRows, htmlErr := runSQLite3JSON(ctx, resolvedBin, dbPath, htmlSQL, htmlTimeout); htmlErr == nil {
			for _, row := range htmlRows {
				if mapStr(row, "_k") == "html_render" {
					pushHTMLRenderRow(row, &snap.HTMLRenders)
				}
			}
		}
	}

	// Best-effort multi-turn thread message lookup: isolated so any timeout or
	// MaxSQLiteStdoutBytes truncation degrades cleanly to empty ThreadMessages
	// (falling back to LastAssistantSnippet) and never fails ReadT3Snapshot.
	if tables["orchestration_v2_projection_threads"] && tables["orchestration_v2_projection_messages"] {
		msgSQL := buildThreadMessagesSQL()
		if msgRows, msgErr := runSQLite3JSON(ctx, resolvedBin, dbPath, msgSQL, timeout); msgErr == nil {
			for _, row := range msgRows {
				if mapStr(row, "_k") == "thread_message" {
					pushThreadMessageRow(row, &snap.ThreadMessages)
				}
			}
		}
	}

	return snap, true, nil
}

const discoverySQL = `SELECT 'table' AS _k, name FROM sqlite_master WHERE type = 'table' AND name IN (
  'projection_projects',
  'orchestration_v2_projection_threads',
  'orchestration_v2_projection_runs',
  'orchestration_v2_projection_subagents',
  'orchestration_v2_projection_turn_items',
  'orchestration_v2_projection_runtime_requests',
  'orchestration_v2_projection_messages',
  'workflow_runs',
  'workflow_waits'
);
SELECT 'proj_col' AS _k, name FROM pragma_table_info('projection_projects');
`

func discoverSchema(ctx context.Context, sqlite3Bin, dbPath string, timeout time.Duration) (map[string]bool, map[string]bool, error) {
	rows, err := runSQLite3JSON(ctx, sqlite3Bin, dbPath, discoverySQL, timeout)
	if err != nil {
		return nil, nil, err
	}
	tables := make(map[string]bool)
	projCols := make(map[string]bool)
	for _, row := range rows {
		switch mapStr(row, "_k") {
		case "table":
			if name := mapStr(row, "name"); name != "" {
				tables[name] = true
			}
		case "proj_col":
			if name := mapStr(row, "name"); name != "" {
				projCols[name] = true
			}
		}
	}
	return tables, projCols, nil
}

const sqlThreadNotSettled = `  AND COALESCE(json_extract(payload_json, '$.settledOverride'), '') != 'settled' ` +
	`AND (` +
	`json_extract(payload_json, '$.settledOverride') = 'unsettled' ` +
	`OR NULLIF(trim(COALESCE(json_extract(payload_json, '$.settledAt'), '')), '') IS NULL ` +
	`OR (` +
	`NULLIF(trim(COALESCE(json_extract(payload_json, '$.unsettledAt'), '')), '') IS NOT NULL ` +
	`AND COALESCE(` +
	`strftime('%Y-%m-%dT%H:%M:%fZ', json_extract(payload_json, '$.unsettledAt')), ` +
	`trim(json_extract(payload_json, '$.unsettledAt'))` +
	`) > COALESCE(` +
	`strftime('%Y-%m-%dT%H:%M:%fZ', json_extract(payload_json, '$.settledAt')), ` +
	`trim(json_extract(payload_json, '$.settledAt'))` +
	`)` +
	`)` +
	`)`

func sqlThreadNotSettledFor(payloadCol string) string {
	return strings.ReplaceAll(sqlThreadNotSettled, sqlThreadNotSettledPlaceholder, payloadCol)
}

func sqlThreadNotActivelySnoozed(payloadCol string) string {
	return fmt.Sprintf(
		"COALESCE(strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', NULLIF(trim(COALESCE(json_extract(%s, '$.snoozedUntil'), '')), '')), '') <= strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', 'now')",
		payloadCol,
	)
}

func sqlThreadExplicitlyUnsettled(payloadCol string) string {
	return fmt.Sprintf(
		"(json_extract(%s, '$.settledOverride') = 'unsettled' OR ("+
			"NULLIF(trim(COALESCE(json_extract(%s, '$.unsettledAt'), '')), '') IS NOT NULL AND ("+
			"NULLIF(trim(COALESCE(json_extract(%s, '$.settledAt'), '')), '') IS NULL OR "+
			"COALESCE(strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', json_extract(%s, '$.unsettledAt')), trim(json_extract(%s, '$.unsettledAt'))) > "+
			"COALESCE(strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', json_extract(%s, '$.settledAt')), trim(json_extract(%s, '$.settledAt')))"+
			")))",
		payloadCol, payloadCol, payloadCol, payloadCol, payloadCol, payloadCol, payloadCol,
	)
}

func sqlActiveThreadWhere() string {
	return sqlActiveThreadWhereFor("")
}

func sqlActiveThreadWhereFor(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	payloadCol := prefix + "payload_json"
	notSettled := sqlThreadNotSettledFor(payloadCol)
	notSnoozed := sqlThreadNotActivelySnoozed(payloadCol)
	return fmt.Sprintf(
		"%sdeleted_at IS NULL AND %sarchived_at IS NULL AND instr(%sthread_id, '%%') = 0 "+
			"AND (NOT json_valid(%s) OR ("+
			"json_extract(%s, '$.deletedAt') IS NULL "+
			"AND json_extract(%s, '$.archivedAt') IS NULL "+
			"%s AND %s))",
		prefix, prefix, prefix,
		payloadCol,
		payloadCol,
		payloadCol,
		notSettled,
		notSnoozed,
	)
}

func buildSnapshotSQL(tables, projCols map[string]bool) string {
	var sql strings.Builder
	sql.Grow(4096)

	if tables["projection_projects"] {
		archivedClause := ""
		if projCols["archived_at"] {
			archivedClause = " AND archived_at IS NULL"
		}
		fmt.Fprintf(&sql,
			"SELECT 'project' AS _k, project_id, title, workspace_root, updated_at "+
				"FROM projection_projects WHERE deleted_at IS NULL%s "+
				"ORDER BY updated_at DESC LIMIT %d;\n",
			archivedClause, coreboard.MaxProjects,
		)
	}

	if tables["orchestration_v2_projection_threads"] {
		appendThreadQueries(&sql, tables)
	}
	if tables["workflow_waits"] {
		appendWorkflowQueries(&sql, tables["workflow_runs"], tables["orchestration_v2_projection_threads"])
	}

	return sql.String()
}

func appendThreadQueries(sql *strings.Builder, tables map[string]bool) {
	activeWhere := sqlActiveThreadWhere()
	activeCTE := fmt.Sprintf(
		"WITH active_threads AS (SELECT thread_id FROM orchestration_v2_projection_threads WHERE %s ORDER BY updated_at DESC LIMIT %d) ",
		activeWhere, coreboard.MaxThreads,
	)

	fmt.Fprintf(sql,
		"SELECT 'thread' AS _k, thread_id, project_id, title, updated_at, "+
			"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.branch') END AS branch, "+
			"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.lineage.parentThreadId') END AS parent_thread_id, "+
			"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.lineage.rootThreadId') END AS root_thread_id, "+
			"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.lineage.relationshipToParent') END AS relationship, "+
			"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.settledOverride') END AS settled_override, "+
			"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.settledAt') END AS settled_at, "+
			"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.unsettledAt') END AS unsettled_at, "+
			"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.snoozedUntil') END AS snoozed_until, "+
			"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.pullRequests') END AS pull_requests_json "+
			"FROM orchestration_v2_projection_threads WHERE %s ORDER BY updated_at DESC LIMIT %d;\n",
		activeWhere, coreboard.MaxThreads,
	)

	parentSubagentUnion := ""
	if tables["orchestration_v2_projection_subagents"] {
		parentSubagentUnion = " UNION SELECT DISTINCT thread_id AS pid FROM orchestration_v2_projection_subagents WHERE thread_id IS NOT NULL"
	}
	fmt.Fprintf(sql,
		"WITH parent_ids AS ("+
			"SELECT DISTINCT json_extract(payload_json, '$.lineage.parentThreadId') AS pid "+
			"FROM orchestration_v2_projection_threads "+
			"WHERE json_valid(payload_json) AND json_extract(payload_json, '$.lineage.parentThreadId') IS NOT NULL"+
			"%s"+
			") "+
			"SELECT 'inactive_thread' AS _k, t.thread_id, t.project_id, substr(COALESCE(t.title, ''), 1, 256) AS title, "+
			"CASE WHEN json_valid(t.payload_json) THEN json_extract(t.payload_json, '$.lineage.parentThreadId') END AS parent_thread_id, "+
			"CASE WHEN p.pid IS NOT NULL THEN 1 ELSE 0 END AS has_subagents "+
			"FROM orchestration_v2_projection_threads t "+
			"LEFT JOIN parent_ids p ON p.pid = t.thread_id "+
			"WHERE t.thread_id IS NOT NULL "+
			"AND COALESCE((%s), 0) = 0 "+
			"ORDER BY t.updated_at DESC LIMIT 1024;\n",
		parentSubagentUnion,
		sqlActiveThreadWhereFor("t"),
	)

	if tables["orchestration_v2_projection_runs"] {
		sql.WriteString(activeCTE)
		sql.WriteString(
			"SELECT 'latest_run' AS _k, r.thread_id, r.run_id, r.status, r.completed_at " +
				"FROM active_threads t " +
				"JOIN orchestration_v2_projection_runs r ON r.run_id = (" +
				"SELECT r2.run_id FROM orchestration_v2_projection_runs r2 " +
				"WHERE r2.thread_id = t.thread_id " +
				"ORDER BY (r2.completed_at IS NULL) DESC, r2.completed_at DESC, r2.ordinal DESC, r2.run_id DESC LIMIT 1);\n",
		)
	}

	if tables["orchestration_v2_projection_subagents"] {
		sql.WriteString(activeCTE)
		sql.WriteString(
			"SELECT 'subagent_counts' AS _k, s.thread_id, " +
				"SUM(CASE WHEN lower(s.status) IN ('running', 'queued', 'preparing', 'starting', 'waiting', 'pending') THEN 1 ELSE 0 END) AS running, " +
				"SUM(CASE WHEN lower(s.status) = 'completed' THEN 1 ELSE 0 END) AS completed, " +
				"SUM(CASE WHEN lower(s.status) = 'failed' THEN 1 ELSE 0 END) AS failed, " +
				"COUNT(*) AS total " +
				"FROM orchestration_v2_projection_subagents s " +
				"WHERE s.thread_id IN (SELECT thread_id FROM active_threads) GROUP BY s.thread_id;\n",
		)
	}

	if tables["orchestration_v2_projection_runtime_requests"] {
		// Never extract secret values or answers.
		sql.WriteString(activeCTE)
		sql.WriteString(
			"SELECT 'runtime_request' AS _k, runtime_request_id, thread_id, kind, status, created_at, " +
				"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.title') END AS title, " +
				"CASE WHEN json_valid(payload_json) AND lower(kind) != 'secret' THEN json_extract(payload_json, '$.prompt') END AS prompt, " +
				"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.reason') END AS reason, " +
				"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.label') END AS label, " +
				"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.hint') END AS hint, " +
				"CASE WHEN json_valid(payload_json) AND lower(kind) != 'secret' THEN json_extract(payload_json, '$.command') END AS command, " +
				"CASE WHEN json_valid(payload_json) AND lower(kind) = 'user_input' THEN json_extract(payload_json, '$.questions') END AS questions_json, " +
				"CASE WHEN json_valid(payload_json) AND lower(kind) != 'secret' THEN json_extract(payload_json, '$.options') END AS options_json " +
				"FROM orchestration_v2_projection_runtime_requests " +
				"WHERE thread_id IN (SELECT thread_id FROM active_threads) AND status != 'resolved' " +
				"ORDER BY created_at DESC LIMIT 128;\n",
		)
	}

	if tables["orchestration_v2_projection_turn_items"] {
		// Non-terminal blocker turn items: never extract secret values for secret_request.
		sql.WriteString(activeCTE)
		sql.WriteString(
			"SELECT 'blocker_turn_item' AS _k, turn_item_id, thread_id, type AS item_type, status, updated_at, " +
				"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.requestId') END AS request_id, " +
				"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.title') END AS title, " +
				"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.label') END AS label, " +
				"CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.reason') END AS reason, " +
				"CASE WHEN json_valid(payload_json) AND lower(type) != 'secret_request' THEN json_extract(payload_json, '$.prompt') END AS prompt, " +
				"CASE WHEN json_valid(payload_json) AND lower(type) != 'secret_request' THEN json_extract(payload_json, '$.hint') END AS hint, " +
				"CASE WHEN json_valid(payload_json) AND lower(type) = 'user_input_request' THEN json_extract(payload_json, '$.questions') END AS questions_json, " +
				"CASE WHEN json_valid(payload_json) AND lower(type) = 'approval_request' THEN json_extract(payload_json, '$.options') END AS options_json " +
				"FROM orchestration_v2_projection_turn_items " +
				"WHERE thread_id IN (SELECT thread_id FROM active_threads) " +
				"AND type IN ('user_input_request', 'approval_request', 'secret_request', 'link_request') " +
				"AND status NOT IN ('completed', 'failed', 'cancelled', 'interrupted', 'resolved') " +
				"ORDER BY updated_at DESC LIMIT 128;\n",
		)
	}

	if tables["orchestration_v2_projection_messages"] {
		appendAssistantMessageQuery(sql, tables)
	}
}

func buildThreadMessagesSQL() string {
	activeWhere := sqlActiveThreadWhere()
	explicitlyUnsettled := sqlThreadExplicitlyUnsettled("payload_json")
	maxRows := maxContextThreads * coreboard.MaxContextMessages
	return fmt.Sprintf(
		"WITH active_threads AS ("+
			"SELECT thread_id, updated_at, CASE WHEN json_valid(payload_json) AND %s THEN 1 ELSE 0 END AS is_unsettled "+
			"FROM orchestration_v2_projection_threads WHERE %s ORDER BY updated_at DESC LIMIT %d), "+
			"context_threads AS (SELECT thread_id FROM active_threads ORDER BY is_unsettled DESC, updated_at DESC LIMIT %d), "+
			"ranked_messages AS ("+
			"SELECT m.thread_id, m.message_id, lower(m.role) AS role, COALESCE(m.created_at, '') AS created_at, "+
			"substr(COALESCE(json_extract(m.payload_json, '$.text'), ''), 1, %d) AS raw_text, "+
			"CASE WHEN length(COALESCE(json_extract(m.payload_json, '$.attachments'), '')) <= %d "+
			"THEN json_extract(m.payload_json, '$.attachments') ELSE NULL END AS attachments_json, "+
			"ROW_NUMBER() OVER (PARTITION BY m.thread_id ORDER BY m.created_at DESC, m.message_id DESC) AS rn, "+
			"SUM(CASE WHEN length(trim(COALESCE(json_extract(m.payload_json, '$.text'), ''))) > 0 THEN 1 ELSE 0 END) OVER (PARTITION BY m.thread_id) AS total_turns "+
			"FROM orchestration_v2_projection_messages m "+
			"WHERE m.thread_id IN (SELECT thread_id FROM context_threads) "+
			"AND lower(m.role) IN ('user', 'assistant') "+
			"AND json_valid(m.payload_json) "+
			"AND COALESCE(json_extract(m.payload_json, '$.streaming'), 0) NOT IN (1, 'true') "+
			"AND ("+
			"length(trim(COALESCE(json_extract(m.payload_json, '$.text'), ''))) > 0 "+
			"OR (json_type(m.payload_json, '$.attachments') = 'array' AND json_array_length(m.payload_json, '$.attachments') > 0)"+
			")"+
			") "+
			"SELECT 'thread_message' AS _k, thread_id, message_id, role, created_at, "+
			"CASE WHEN rn = 1 THEN raw_text ELSE substr(raw_text, 1, %d) END AS text, "+
			"attachments_json, total_turns "+
			"FROM ranked_messages WHERE rn <= %d "+
			"ORDER BY thread_id, created_at ASC, message_id ASC LIMIT %d;\n",
		explicitlyUnsettled, activeWhere, coreboard.MaxThreads,
		maxContextThreads,
		coreboard.MaxContextMessageBodyBytes,
		maxContextAttachmentsJSONBytes,
		maxEarlierContextMessageBytes,
		coreboard.MaxContextMessages,
		maxRows,
	)
}

func appendAssistantMessageQuery(sql *strings.Builder, tables map[string]bool) {
	notRunningClause := ""
	if tables["orchestration_v2_projection_runs"] {
		notRunningClause += " AND COALESCE((SELECT lower(r2.status) FROM orchestration_v2_projection_runs r2 " +
			"WHERE r2.thread_id = t.thread_id " +
			"ORDER BY (r2.completed_at IS NULL) DESC, r2.completed_at DESC, r2.ordinal DESC, r2.run_id DESC LIMIT 1), '') " +
			"NOT IN ('running', 'queued', 'preparing', 'starting', 'waiting', 'waiting_for_children')"
	}
	if tables["orchestration_v2_projection_subagents"] {
		notRunningClause += " AND NOT EXISTS (" +
			"SELECT 1 FROM orchestration_v2_projection_subagents s " +
			"WHERE s.thread_id = t.thread_id " +
			"AND lower(s.status) IN ('running', 'queued', 'preparing', 'starting', 'waiting', 'pending'))"
	}

	activeWhere := sqlActiveThreadWhere()
	notSettledT := sqlThreadNotSettledFor("t.payload_json")
	explicitlyUnsettledT := sqlThreadExplicitlyUnsettled("t.payload_json")
	notSnoozedT := sqlThreadNotActivelySnoozed("t.payload_json")

	fmt.Fprintf(sql,
		"WITH active_threads AS (SELECT thread_id, updated_at, payload_json FROM orchestration_v2_projection_threads WHERE %s ORDER BY updated_at DESC LIMIT %d), "+
			"question_candidates AS (SELECT t.thread_id FROM active_threads t WHERE json_valid(t.payload_json) %s AND %s AND %s%s ORDER BY t.updated_at DESC LIMIT %d) "+
			"SELECT 'assistant_message' AS _k, m.thread_id, "+
			"CASE WHEN json_valid(m.payload_json) THEN "+
			"CASE WHEN t.thread_id IN (SELECT thread_id FROM question_candidates) THEN "+
			"CASE WHEN length(COALESCE(json_extract(m.payload_json, '$.text'), '')) > %d THEN substr(json_extract(m.payload_json, '$.text'), -%d) ELSE json_extract(m.payload_json, '$.text') END "+
			"ELSE "+
			"CASE WHEN length(COALESCE(json_extract(m.payload_json, '$.text'), '')) > %d THEN substr(json_extract(m.payload_json, '$.text'), -%d) ELSE json_extract(m.payload_json, '$.text') END "+
			"END END AS text_tail, "+
			"CASE WHEN json_valid(m.payload_json) THEN json_extract(m.payload_json, '$.attachments') END AS attachments_json "+
			"FROM active_threads t "+
			"JOIN orchestration_v2_projection_messages m ON m.message_id = ("+
			"SELECT m2.message_id FROM orchestration_v2_projection_messages m2 "+
			"WHERE m2.thread_id = t.thread_id AND m2.role = 'assistant' "+
			"ORDER BY m2.created_at DESC, m2.message_id DESC LIMIT 1);\n",
		activeWhere, coreboard.MaxThreads,
		notSettledT, explicitlyUnsettledT, notSnoozedT, notRunningClause, maxQuestionCandidateThreads,
		maxQuestionAssistantTailChars, maxQuestionAssistantTailChars,
		maxOtherAssistantTailChars, maxOtherAssistantTailChars,
	)
}

func buildHTMLRenderSQL() string {
	activeWhere := sqlActiveThreadWhere()
	explicitlyUnsettled := sqlThreadExplicitlyUnsettled("payload_json")
	return fmt.Sprintf(
		"WITH active_threads AS ("+
			"SELECT thread_id, updated_at, CASE WHEN json_valid(payload_json) AND %s THEN 1 ELSE 0 END AS is_unsettled "+
			"FROM orchestration_v2_projection_threads WHERE %s ORDER BY updated_at DESC LIMIT %d), "+
			"preview_threads AS (SELECT thread_id FROM active_threads ORDER BY is_unsettled DESC, updated_at DESC LIMIT %d) "+
			"SELECT 'html_render' AS _k, thread_id, turn_item_id, updated_at, "+
			"substr(COALESCE(json_extract(payload_json, '$.output'), ''), 1, 8192) AS output_text "+
			"FROM orchestration_v2_projection_turn_items "+
			"WHERE thread_id IN (SELECT thread_id FROM preview_threads) "+
			"AND type = 'dynamic_tool' AND status = 'completed' "+
			"AND instr(payload_json, 'html_render') > 0 AND json_valid(payload_json) "+
			"AND json_extract(payload_json, '$.toolName') IN ('t3-code.html_render', 'mcp__t3-code__html_render') "+
			"ORDER BY updated_at DESC LIMIT %d;\n",
		explicitlyUnsettled, activeWhere, coreboard.MaxThreads,
		maxHTMLRenderThreads, maxHTMLRenderRows,
	)
}

func appendWorkflowQueries(sql *strings.Builder, hasRuns, hasThreads bool) {
	switch {
	case hasRuns && hasThreads:
		notSettledT := sqlThreadNotSettledFor("t.payload_json")
		notSnoozedT := sqlThreadNotActivelySnoozed("t.payload_json")
		fmt.Fprintf(sql,
			"SELECT 'workflow_wait' AS _k, w.run_id, w.name AS wait_name, w.workflow, w.opened_at, w.deadline, "+
				"substr(COALESCE(w.request_json, ''), 1, 8192) AS request_json, "+
				"r.title AS run_title, r.status AS run_status, r.detail AS run_detail, "+
				"r.subject_key, substr(COALESCE(r.input_json, ''), 1, 4096) AS input_json "+
				"FROM workflow_waits w "+
				"LEFT JOIN workflow_runs r ON r.run_id = w.run_id "+
				"LEFT JOIN orchestration_v2_projection_threads t ON t.thread_id = COALESCE("+
				"CASE WHEN json_valid(r.input_json) THEN NULLIF(trim(COALESCE(json_extract(r.input_json, '$.threadId'), '')), '') END, "+
				"CASE WHEN json_valid(r.input_json) THEN NULLIF(trim(COALESCE(json_extract(r.input_json, '$.thread_id'), '')), '') END, "+
				"NULLIF(trim(COALESCE(r.subject_key, '')), '')) "+
				"WHERE w.signalled_at IS NULL AND (t.thread_id IS NULL OR ("+
				"t.deleted_at IS NULL AND t.archived_at IS NULL AND (NOT json_valid(t.payload_json) OR ("+
				"json_extract(t.payload_json, '$.deletedAt') IS NULL AND json_extract(t.payload_json, '$.archivedAt') IS NULL "+
				"%s AND %s)))) ORDER BY w.opened_at DESC LIMIT 64;\n",
			notSettledT, notSnoozedT,
		)
	case hasRuns:
		sql.WriteString(
			"SELECT 'workflow_wait' AS _k, w.run_id, w.name AS wait_name, w.workflow, w.opened_at, w.deadline, " +
				"substr(COALESCE(w.request_json, ''), 1, 8192) AS request_json, " +
				"r.title AS run_title, r.status AS run_status, r.detail AS run_detail, " +
				"r.subject_key, substr(COALESCE(r.input_json, ''), 1, 4096) AS input_json " +
				"FROM workflow_waits w LEFT JOIN workflow_runs r ON r.run_id = w.run_id " +
				"WHERE w.signalled_at IS NULL ORDER BY w.opened_at DESC LIMIT 64;\n",
		)
	default:
		sql.WriteString(
			"SELECT 'workflow_wait' AS _k, run_id, name AS wait_name, workflow, opened_at, deadline, " +
				"substr(COALESCE(request_json, ''), 1, 8192) AS request_json " +
				"FROM workflow_waits WHERE signalled_at IS NULL ORDER BY opened_at DESC LIMIT 64;\n",
		)
	}
}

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

	//nolint:gosec // G204: sqlite3Bin is a validated executable and dbTarget is either a validated regular non-symlink path or an internally built file: URI from a validated absolute path.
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
		// Skip `PRAGMA busy_timeout = 500;` ack row `[{"timeout":500}]`.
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

func mapNonEmptyPtr(m map[string]any, key string) *string {
	s := mapStr(m, key)
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

func mapUint32(m map[string]any, key string) uint32 {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		if err == nil && n >= 0 && n <= int64(^uint32(0)) {
			return uint32(n)
		}
	case float64:
		if x >= 0 && x <= float64(^uint32(0)) {
			return uint32(x)
		}
	}
	return 0
}

func parseSnapshotRows(rows []map[string]any) T3SqliteSnapshot {
	var snap T3SqliteSnapshot
	for _, row := range rows {
		switch mapStr(row, "_k") {
		case "project":
			pushProjectRow(row, &snap.Projects)
		case "thread":
			pushThreadRow(row, &snap.Threads)
		case "inactive_thread":
			pushInactiveThreadRow(row, &snap.InactiveThreads)
		case "latest_run":
			pushLatestRunRow(row, &snap.LatestRuns)
		case "subagent_counts":
			pushSubagentRow(row, &snap.SubagentCounts)
		case "runtime_request":
			pushRuntimeRequestRow(row, &snap.RuntimeRequests)
		case "blocker_turn_item":
			pushBlockerTurnItemRow(row, &snap.BlockerTurnItems)
		case "html_render":
			pushHTMLRenderRow(row, &snap.HTMLRenders)
		case "assistant_message":
			pushAssistantMessageRow(row, &snap.AssistantMessages)
		case "thread_message":
			pushThreadMessageRow(row, &snap.ThreadMessages)
		case "workflow_wait":
			pushWorkflowWaitRow(row, &snap.WorkflowWaits)
		}
	}
	return snap
}

func pushProjectRow(row map[string]any, out *[]RawProject) {
	pid := mapNonEmptyPtr(row, "project_id")
	ws := mapNonEmptyPtr(row, "workspace_root")
	if pid == nil || ws == nil {
		return
	}
	*out = append(*out, RawProject{
		ProjectID:     *pid,
		Title:         mapStr(row, "title"),
		WorkspaceRoot: *ws,
		UpdatedAt:     mapStr(row, "updated_at"),
	})
}

func pushThreadRow(row map[string]any, out *[]RawThread) {
	tid := mapNonEmptyPtr(row, "thread_id")
	if tid == nil {
		return
	}
	*out = append(*out, RawThread{
		ThreadID:         *tid,
		ProjectID:        mapStr(row, "project_id"),
		Title:            mapStr(row, "title"),
		UpdatedAt:        mapStr(row, "updated_at"),
		Branch:           mapNonEmptyPtr(row, "branch"),
		ParentThreadID:   mapNonEmptyPtr(row, "parent_thread_id"),
		RootThreadID:     mapNonEmptyPtr(row, "root_thread_id"),
		Relationship:     mapNonEmptyPtr(row, "relationship"),
		SettledOverride:  mapNonEmptyPtr(row, "settled_override"),
		SettledAt:        mapNonEmptyPtr(row, "settled_at"),
		UnsettledAt:      mapNonEmptyPtr(row, "unsettled_at"),
		SnoozedUntil:     mapNonEmptyPtr(row, "snoozed_until"),
		PullRequestsJSON: mapNonEmptyPtr(row, "pull_requests_json"),
	})
}

func pushInactiveThreadRow(row map[string]any, out *[]RawInactiveThread) {
	tid := mapNonEmptyPtr(row, "thread_id")
	if tid == nil {
		return
	}
	*out = append(*out, RawInactiveThread{
		ThreadID:       *tid,
		ProjectID:      mapStr(row, "project_id"),
		Title:          mapStr(row, "title"),
		ParentThreadID: mapNonEmptyPtr(row, "parent_thread_id"),
		HasSubagents:   mapUint32(row, "has_subagents") != 0,
	})
}

func pushLatestRunRow(row map[string]any, out *[]RawLatestRun) {
	tid := mapNonEmptyPtr(row, "thread_id")
	rid := mapNonEmptyPtr(row, "run_id")
	if tid == nil || rid == nil {
		return
	}
	*out = append(*out, RawLatestRun{
		ThreadID:    *tid,
		RunID:       *rid,
		Status:      mapStr(row, "status"),
		CompletedAt: mapNonEmptyPtr(row, "completed_at"),
	})
}

func pushSubagentRow(row map[string]any, out *[]RawSubagentRollup) {
	tid := mapNonEmptyPtr(row, "thread_id")
	if tid == nil {
		return
	}
	*out = append(*out, RawSubagentRollup{
		ThreadID:  *tid,
		Running:   mapUint32(row, "running"),
		Completed: mapUint32(row, "completed"),
		Failed:    mapUint32(row, "failed"),
		Total:     mapUint32(row, "total"),
	})
}

func pushRuntimeRequestRow(row map[string]any, out *[]RawRuntimeRequest) {
	rid := mapNonEmptyPtr(row, "runtime_request_id")
	tid := mapNonEmptyPtr(row, "thread_id")
	if rid == nil || tid == nil {
		return
	}
	*out = append(*out, RawRuntimeRequest{
		RuntimeRequestID: *rid,
		ThreadID:         *tid,
		Kind:             mapStr(row, "kind"),
		Status:           mapStr(row, "status"),
		CreatedAt:        mapStr(row, "created_at"),
		Title:            mapNonEmptyPtr(row, "title"),
		Prompt:           mapNonEmptyPtr(row, "prompt"),
		Reason:           mapNonEmptyPtr(row, "reason"),
		Label:            mapNonEmptyPtr(row, "label"),
		Hint:             mapNonEmptyPtr(row, "hint"),
		Command:          mapNonEmptyPtr(row, "command"),
		QuestionsJSON:    mapNonEmptyPtr(row, "questions_json"),
		OptionsJSON:      mapNonEmptyPtr(row, "options_json"),
	})
}

func pushBlockerTurnItemRow(row map[string]any, out *[]RawBlockerTurnItem) {
	id := mapNonEmptyPtr(row, "turn_item_id")
	tid := mapNonEmptyPtr(row, "thread_id")
	if id == nil || tid == nil {
		return
	}
	*out = append(*out, RawBlockerTurnItem{
		TurnItemID:    *id,
		ThreadID:      *tid,
		ItemType:      mapStr(row, "item_type"),
		Status:        mapStr(row, "status"),
		UpdatedAt:     mapStr(row, "updated_at"),
		RequestID:     mapNonEmptyPtr(row, "request_id"),
		Title:         mapNonEmptyPtr(row, "title"),
		Label:         mapNonEmptyPtr(row, "label"),
		Reason:        mapNonEmptyPtr(row, "reason"),
		Prompt:        mapNonEmptyPtr(row, "prompt"),
		Hint:          mapNonEmptyPtr(row, "hint"),
		QuestionsJSON: mapNonEmptyPtr(row, "questions_json"),
		OptionsJSON:   mapNonEmptyPtr(row, "options_json"),
	})
}

func pushHTMLRenderRow(row map[string]any, out *[]RawHTMLRender) {
	tid := mapNonEmptyPtr(row, "thread_id")
	id := mapNonEmptyPtr(row, "turn_item_id")
	output := mapNonEmptyPtr(row, "output_text")
	if tid == nil || id == nil || output == nil {
		return
	}
	*out = append(*out, RawHTMLRender{
		ThreadID:   *tid,
		TurnItemID: *id,
		UpdatedAt:  mapStr(row, "updated_at"),
		OutputText: *output,
	})
}

func pushAssistantMessageRow(row map[string]any, out *[]RawAssistantMessage) {
	tid := mapNonEmptyPtr(row, "thread_id")
	if tid == nil {
		return
	}
	*out = append(*out, RawAssistantMessage{
		ThreadID:        *tid,
		TextTail:        mapNonEmptyPtr(row, "text_tail"),
		AttachmentsJSON: mapNonEmptyPtr(row, "attachments_json"),
	})
}

func pushThreadMessageRow(row map[string]any, out *[]RawThreadMessage) {
	tid := mapNonEmptyPtr(row, "thread_id")
	mid := mapNonEmptyPtr(row, "message_id")
	text := mapNonEmptyPtr(row, "text")
	attachments := mapNonEmptyPtr(row, "attachments_json")
	if tid == nil || mid == nil || (text == nil && attachments == nil) {
		return
	}
	role := strings.ToLower(strings.TrimSpace(mapStr(row, "role")))
	if role != "user" && role != "assistant" {
		return
	}
	textVal := ""
	if text != nil {
		textVal = *text
	}
	*out = append(*out, RawThreadMessage{
		ThreadID:        *tid,
		MessageID:       *mid,
		Role:            role,
		CreatedAt:       mapStr(row, "created_at"),
		Text:            textVal,
		AttachmentsJSON: attachments,
		TotalTurns:      int(mapUint32(row, "total_turns")),
	})
}

func pushWorkflowWaitRow(row map[string]any, out *[]RawWorkflowWait) {
	rid := mapNonEmptyPtr(row, "run_id")
	wn := mapNonEmptyPtr(row, "wait_name")
	if rid == nil || wn == nil {
		return
	}
	*out = append(*out, RawWorkflowWait{
		RunID:       *rid,
		WaitName:    *wn,
		Workflow:    mapStr(row, "workflow"),
		OpenedAt:    mapStr(row, "opened_at"),
		Deadline:    mapNonEmptyPtr(row, "deadline"),
		RequestJSON: mapNonEmptyPtr(row, "request_json"),
		RunTitle:    mapNonEmptyPtr(row, "run_title"),
		RunStatus:   mapNonEmptyPtr(row, "run_status"),
		RunDetail:   mapNonEmptyPtr(row, "run_detail"),
		SubjectKey:  mapNonEmptyPtr(row, "subject_key"),
		InputJSON:   mapNonEmptyPtr(row, "input_json"),
	})
}
