//go:build unix

package routines

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Execution and extraction bounds for the read-only T3 scheduled_tasks collector.
const (
	// DefaultSQLiteTimeout is the default wall-clock timeout for one sqlite3 query.
	DefaultSQLiteTimeout = 5 * time.Second
	// MaxSQLiteStdoutBytes caps stdout read from sqlite3 before aborting.
	MaxSQLiteStdoutBytes = 8 * 1024 * 1024
	maxSQLiteStderrBytes = 16 * 1024

	t3DBFilename      = "statev2.sqlite"
	t3ProjectsLimit   = 2000
	t3MaxMetaColChars = 512
)

var t3DBSidecars = [...]string{
	t3DBFilename + "-wal",
	t3DBFilename + "-shm",
	t3DBFilename + "-journal",
}

// DefaultT3UserdataDir returns the default T3 Code userdata directory under home (~/.t3/userdata).
func DefaultT3UserdataDir(home string) string {
	return filepath.Join(home, ".t3", "userdata")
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

// T3CollectOptions configures one read-only T3 Code scheduled_tasks collection pass.
type T3CollectOptions struct {
	// UserdataDir is the T3 userdata directory holding statev2.sqlite (~/.t3/userdata).
	UserdataDir string
	// Machine is the optional machine label stamped into RoutineConfig and slug derivation.
	Machine string
	// SQLite3Bin optionally overrides the sqlite3 executable path.
	SQLite3Bin string
	// Timeout overrides DefaultSQLiteTimeout when > 0.
	Timeout time.Duration
	// Now optionally overrides wall-clock time (for deterministic tests).
	Now func() time.Time
}

// CollectT3Routines performs a read-only, symlink-hardened collection of T3 Code's
// `scheduled_tasks` and `projection_projects` tables from `<UserdataDir>/statev2.sqlite`.
//
// SECURITY INVARIANTS:
//   - Hardened symlink & sidecar refusal on parent dir, `statev2.sqlite`, and
//     `-wal`/`-shm`/`-journal` sidecars; immutable URI fallback is used ONLY when
//     all 3 sidecars are confirmed absent.
//   - Strict closed SQL allowlist: ONLY `scheduled_tasks` (18 allowlisted columns)
//     and `projection_projects` (`project_id`, `title`, `workspace_root` for
//     sanitized basename fallback). NEVER queries `webhook_token`, `webhook_secret`,
//     `last_run_error`, `last_run_webhook_delivery_id`, `scheduled_task_webhook_*`,
//     `workflow_hooks`, `task_folders`, `workflow_triggers`, or ephemeral run counters.
//   - Strict JSON projection allowlist on `schedule_json`, `workspace_strategy_json`,
//     and `model_selection_json`; reduces `schedule_json.signature` to boolean
//     `has_signature` only and drops unknown keys.
//   - Runs `prompt` and `gate_script` through `secret.RedactFailClosed`; on failure
//     omits that routine fail-closed and clears `CompleteInventory = false`.
//   - Requests `LIMIT 501` (`MaxRoutines + 1`) to detect truncation and clear
//     `CompleteInventory = false`.
func CollectT3Routines(ctx context.Context, opts T3CollectOptions) (coreroutines.RemoteSnapshot, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	fetchedAt := nowFn().Unix()
	cleanMachine, machineOK := sanitizeMetadataField(opts.Machine, coreroutines.MaxMachineLen)
	if !machineOK {
		return coreroutines.RemoteSnapshot{}, errors.New("t3 machine label contains secret-shaped content")
	}

	baseSnap := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           cleanMachine,
		FetchedAt:         fetchedAt,
		CompleteInventory: false,
	}

	userdataDir := strings.TrimSpace(opts.UserdataDir)
	if userdataDir == "" || strings.ContainsRune(userdataDir, 0) {
		return coreroutines.RemoteSnapshot{}, errors.New("t3 userdata directory is required")
	}
	if strings.HasPrefix(userdataDir, "-") || strings.HasPrefix(strings.ToLower(userdataDir), "file:") {
		return coreroutines.RemoteSnapshot{}, fmt.Errorf("%w: refusing unsafe t3 userdata path", safefs.ErrInvalidPath)
	}
	cleanDir := filepath.Clean(userdataDir)
	if strings.HasPrefix(cleanDir, "-") || strings.HasPrefix(strings.ToLower(cleanDir), "file:") {
		return coreroutines.RemoteSnapshot{}, fmt.Errorf("%w: refusing unsafe t3 userdata path", safefs.ErrInvalidPath)
	}

	dirInfo, lErr := os.Lstat(cleanDir)
	if lErr != nil {
		if errors.Is(lErr, os.ErrNotExist) {
			return baseSnap, nil
		}
		return coreroutines.RemoteSnapshot{}, fmt.Errorf("cannot inspect t3 userdata directory %s: %w", cleanDir, lErr)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 {
		return coreroutines.RemoteSnapshot{}, fmt.Errorf("%w: refusing symlinked t3 userdata directory", safefs.ErrSymlink)
	}
	if !dirInfo.IsDir() {
		return coreroutines.RemoteSnapshot{}, fmt.Errorf("%w: t3 userdata path is not a directory", safefs.ErrNotDir)
	}

	dataRoot, openErr := safefs.OpenRootNoSymlinkAncestors(cleanDir)
	if openErr != nil {
		return coreroutines.RemoteSnapshot{}, fmt.Errorf("cannot open t3 userdata directory %s: %w", cleanDir, openErr)
	}
	defer closeQuiet(dataRoot)

	openedInfo, opErr := dataRoot.Lstat(".")
	if opErr != nil {
		return coreroutines.RemoteSnapshot{}, fmt.Errorf("cannot verify t3 userdata directory: %w", opErr)
	}
	if !sameDevIno(dirInfo, openedInfo) {
		return coreroutines.RemoteSnapshot{}, fmt.Errorf("%w: t3 userdata directory changed while opening", safefs.ErrChanged)
	}

	dbPath, dbExists, dbErr := validateT3DB(dataRoot, cleanDir)
	if dbErr != nil {
		return coreroutines.RemoteSnapshot{}, dbErr
	}
	if !dbExists {
		return baseSnap, nil
	}

	sqlite3Bin := opts.SQLite3Bin
	if sqlite3Bin != "" {
		if !isExecutableFile(sqlite3Bin) {
			return coreroutines.RemoteSnapshot{}, fmt.Errorf("sqlite3 binary %q is not an executable regular file", sqlite3Bin)
		}
	} else {
		sqlite3Bin = FindSQLite3Binary()
		if sqlite3Bin == "" {
			return coreroutines.RemoteSnapshot{}, errors.New("sqlite3 binary not found in PATH or standard directories")
		}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultSQLiteTimeout
	}

	schema, schemaErr := discoverT3Schema(ctx, sqlite3Bin, dataRoot, dbPath, timeout)
	if schemaErr != nil {
		return coreroutines.RemoteSnapshot{}, schemaErr
	}
	if !schema.tables["scheduled_tasks"] {
		// Older T3 Code DB without scheduled_tasks table: return empty snapshot cleanly.
		return baseSnap, nil
	}

	sqlScript := buildT3RoutinesSQL(schema)
	if sqlScript == "" {
		return baseSnap, nil
	}

	rows, qErr := queryT3SQLite(ctx, sqlite3Bin, dataRoot, dbPath, sqlScript, timeout)
	if qErr != nil {
		return coreroutines.RemoteSnapshot{}, qErr
	}

	projects, rawTasks, truncated := parseT3SQLRows(rows)
	complete := !truncated

	collected := make([]coreroutines.RemoteRoutine, 0, len(rawTasks))
	seenSlugs := make(map[kernel.Slug]struct{}, len(rawTasks))
	seenExtIDs := make(map[string]struct{}, len(rawTasks))

	for _, raw := range rawTasks {
		rt, ok := projectT3TaskRow(raw, projects, cleanMachine)
		if !ok {
			complete = false
			continue
		}
		if _, dup := seenSlugs[rt.Slug]; dup {
			complete = false
			continue
		}
		if rt.Config.ExternalID != "" {
			if _, dup := seenExtIDs[rt.Config.ExternalID]; dup {
				complete = false
				continue
			}
			seenExtIDs[rt.Config.ExternalID] = struct{}{}
		}
		seenSlugs[rt.Slug] = struct{}{}
		collected = append(collected, rt)
	}

	slices.SortFunc(collected, func(a, b coreroutines.RemoteRoutine) int {
		return cmp.Compare(string(a.Slug), string(b.Slug))
	})

	snap := coreroutines.RemoteSnapshot{
		Source:            coreroutines.SourceT3,
		Machine:           cleanMachine,
		FetchedAt:         fetchedAt,
		CompleteInventory: complete,
		Routines:          collected,
	}
	if err := snap.Validate(); err != nil {
		return coreroutines.RemoteSnapshot{}, fmt.Errorf("collected t3 routines snapshot failed validation: %w", err)
	}
	return snap, nil
}

func validateT3DB(dataRoot *safefs.Root, cleanDir string) (string, bool, error) {
	linfo, err := dataRoot.Lstat(t3DBFilename)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("cannot inspect %s: %w", t3DBFilename, err)
	}
	dbPath := filepath.Join(cleanDir, t3DBFilename)
	if strings.ContainsRune(dbPath, 0) || strings.HasPrefix(dbPath, "-") || strings.HasPrefix(strings.ToLower(dbPath), "file:") {
		return "", false, fmt.Errorf("%w: unsafe sqlite3 database path", safefs.ErrInvalidPath)
	}
	verifiedInfo, vErr := verifyT3DBFiles(dataRoot, dbPath)
	if vErr != nil {
		return "", false, vErr
	}
	if verifiedInfo.Size() == 0 && linfo.Size() == 0 {
		return "", false, nil
	}
	return dbPath, true, nil
}

func verifyT3DBFiles(dataRoot *safefs.Root, dbPath string) (os.FileInfo, error) {
	linfo, err := dataRoot.Lstat(t3DBFilename)
	if err != nil {
		return nil, fmt.Errorf("cannot inspect %s: %w", t3DBFilename, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: refusing symlinked %s", safefs.ErrSymlink, t3DBFilename)
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: refusing non-regular %s", safefs.ErrNotRegular, t3DBFilename)
	}
	for _, sidecar := range t3DBSidecars {
		sinfo, sErr := dataRoot.Lstat(sidecar)
		if sErr != nil {
			if errors.Is(sErr, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("cannot inspect %s: %w", sidecar, sErr)
		}
		if sinfo.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: refusing symlinked %s", safefs.ErrSymlink, sidecar)
		}
		if !sinfo.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: refusing non-regular %s", safefs.ErrNotRegular, sidecar)
		}
	}
	if err := safefs.CheckNoSymlinksAlong(dbPath); err != nil {
		return nil, fmt.Errorf("refusing symlinked path to %s: %w", t3DBFilename, err)
	}
	return linfo, nil
}

func t3SidecarsAbsent(root *safefs.Root) bool {
	for _, sidecar := range t3DBSidecars {
		_, err := root.Lstat(sidecar)
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func queryT3SQLite(ctx context.Context, sqlite3Bin string, dataRoot *safefs.Root, dbPath, sqlScript string, timeout time.Duration) ([]map[string]any, error) {
	if _, err := verifyT3DBFiles(dataRoot, dbPath); err != nil {
		return nil, err
	}
	rows, err := runSQLite3JSON(ctx, sqlite3Bin, dbPath, sqlScript, timeout)
	if err == nil {
		return rows, nil
	}
	if !t3SidecarsAbsent(dataRoot) {
		return nil, err
	}
	if _, vErr := verifyT3DBFiles(dataRoot, dbPath); vErr != nil {
		return nil, vErr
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

type t3Schema struct {
	tables map[string]bool
	cols   map[string]map[string]bool
}

// t3DiscoverySQL discovers ONLY `scheduled_tasks` and `projection_projects`.
// SECURITY INVARIANT: NEVER discover or query `scheduled_task_webhook_*`,
// `workflow_hooks`, `task_folders`, `workflow_triggers`, or any other table.
const t3DiscoverySQL = `SELECT 'table' AS _k, name FROM sqlite_master WHERE type = 'table' AND name IN (
  'scheduled_tasks',
  'projection_projects'
);
`

func discoverT3Schema(ctx context.Context, sqlite3Bin string, dataRoot *safefs.Root, dbPath string, timeout time.Duration) (t3Schema, error) {
	rows, err := queryT3SQLite(ctx, sqlite3Bin, dataRoot, dbPath, t3DiscoverySQL, timeout)
	if err != nil {
		return t3Schema{}, err
	}
	schema := t3Schema{
		tables: make(map[string]bool, 2),
		cols:   make(map[string]map[string]bool, 2),
	}
	for _, row := range rows {
		if mapStr(row, "_k") == "table" {
			if name := mapStr(row, "name"); name != "" {
				schema.tables[name] = true
			}
		}
	}
	if !schema.tables["scheduled_tasks"] {
		return schema, nil
	}

	var pragmaSQL strings.Builder
	pragmaSQL.WriteString("SELECT 'scheduled_tasks' AS _tbl, name FROM pragma_table_info('scheduled_tasks');\n")
	if schema.tables["projection_projects"] {
		pragmaSQL.WriteString("SELECT 'projection_projects' AS _tbl, name FROM pragma_table_info('projection_projects');\n")
	}
	colRows, colErr := queryT3SQLite(ctx, sqlite3Bin, dataRoot, dbPath, pragmaSQL.String(), timeout)
	if colErr != nil {
		return t3Schema{}, colErr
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

// buildT3RoutinesSQL constructs the strictly closed allowlist SELECT statements.
//
// SECURITY INVARIANT: NEVER select webhook_token, webhook_secret, last_run_error,
// last_run_webhook_delivery_id, next_run_at, last_run_at, last_run_status,
// run_count, pending_outcome_*, last_run_queued, or any non-allowlisted column.
func buildT3RoutinesSQL(schema t3Schema) string {
	var sql strings.Builder

	if schema.tables["projection_projects"] {
		projCols := schema.cols["projection_projects"]
		projAllow := []colCap{
			{name: "project_id", maxChars: t3MaxMetaColChars},
			{name: "title", maxChars: t3MaxMetaColChars},
			{name: "workspace_root", maxChars: 2048},
		}
		var sel []string
		for _, spec := range projAllow {
			if projCols[spec.name] {
				sel = append(sel, fmt.Sprintf("substr(COALESCE(CAST(%s AS TEXT), ''), 1, %d) AS %s", spec.name, spec.maxChars, spec.name))
			}
		}
		if len(sel) > 0 && projCols["project_id"] {
			where := ""
			if projCols["deleted_at"] {
				where = " WHERE deleted_at IS NULL"
			}
			fmt.Fprintf(&sql,
				"SELECT 'project' AS _k, %s FROM projection_projects%s ORDER BY project_id ASC LIMIT %d;\n",
				strings.Join(sel, ", "), where, t3ProjectsLimit,
			)
		}
	}

	taskCols := schema.cols["scheduled_tasks"]
	// Strict 18-column closed allowlist on scheduled_tasks.
	taskAllow := []colCap{
		{name: "task_id", maxChars: t3MaxMetaColChars},
		{name: "title", maxChars: 1024},
		{name: "prompt", maxChars: coreroutines.MaxPromptBytes + 64},
		{name: "enabled", maxChars: 32},
		{name: "schedule_json", maxChars: 16384},
		{name: "project_id", maxChars: t3MaxMetaColChars},
		{name: "thread_id", maxChars: t3MaxMetaColChars},
		{name: "workspace_strategy_json", maxChars: 8192},
		{name: "model_selection_json", maxChars: 8192},
		{name: "runtime_mode", maxChars: 256},
		{name: "interaction_mode", maxChars: 256},
		{name: "thread_mode", maxChars: 256},
		{name: "send_mode", maxChars: 256},
		{name: "gate_script", maxChars: coreroutines.MaxGateScriptBytes + 64},
		{name: "created_by", maxChars: 256},
		{name: "creation_source", maxChars: 256},
		{name: "created_at", maxChars: 128},
		{name: "updated_at", maxChars: 128},
	}

	var taskSel []string
	for _, spec := range taskAllow {
		if taskCols[spec.name] {
			taskSel = append(taskSel, fmt.Sprintf("substr(COALESCE(CAST(%s AS TEXT), ''), 1, %d) AS %s", spec.name, spec.maxChars, spec.name))
		}
	}
	if len(taskSel) == 0 {
		return ""
	}

	where := ""
	if taskCols["deleted_at"] {
		where = " WHERE deleted_at IS NULL"
	}
	var orderParts []string
	if taskCols["updated_at"] {
		orderParts = append(orderParts, "updated_at DESC")
	}
	if taskCols["task_id"] {
		orderParts = append(orderParts, "task_id ASC")
	}
	orderClause := ""
	if len(orderParts) > 0 {
		orderClause = " ORDER BY " + strings.Join(orderParts, ", ")
	}

	// Request MaxRoutines + 1 (501) rows to detect truncation and clear CompleteInventory.
	fmt.Fprintf(&sql,
		"SELECT 'task' AS _k, %s FROM scheduled_tasks%s%s LIMIT %d;\n",
		strings.Join(taskSel, ", "), where, orderClause, coreroutines.MaxRoutines+1,
	)

	return sql.String()
}

type rawT3TaskRow struct {
	taskID                string
	title                 string
	prompt                string
	enabled               bool
	scheduleJSON          string
	projectID             string
	threadID              string
	workspaceStrategyJSON string
	modelSelectionJSON    string
	runtimeMode           string
	interactionMode       string
	threadMode            string
	sendMode              string
	gateScript            string
	createdBy             string
	creationSource        string
	createdAt             string
	updatedAt             string
}

type t3ProjectEntry struct {
	label     string
	hasSecret bool
}

func parseT3SQLRows(rows []map[string]any) (projects map[string]t3ProjectEntry, tasks []rawT3TaskRow, truncated bool) {
	projects = make(map[string]t3ProjectEntry)
	for _, row := range rows {
		switch mapStr(row, "_k") {
		case "project":
			pid := strings.TrimSpace(mapStr(row, "project_id"))
			if pid == "" {
				continue
			}
			label, ok := sanitizeProjectName(mapStr(row, "title"), mapStr(row, "workspace_root"))
			if !ok {
				projects[pid] = t3ProjectEntry{hasSecret: true}
			} else if label != "" {
				projects[pid] = t3ProjectEntry{label: label}
			}
		case "task":
			if len(tasks) >= coreroutines.MaxRoutines {
				truncated = true
				continue
			}
			tasks = append(tasks, rawT3TaskRow{
				taskID:                mapStr(row, "task_id"),
				title:                 mapStr(row, "title"),
				prompt:                mapStr(row, "prompt"),
				enabled:               parseSQLiteBool(mapStr(row, "enabled")),
				scheduleJSON:          strings.TrimSpace(mapStr(row, "schedule_json")),
				projectID:             strings.TrimSpace(mapStr(row, "project_id")),
				threadID:              mapStr(row, "thread_id"),
				workspaceStrategyJSON: strings.TrimSpace(mapStr(row, "workspace_strategy_json")),
				modelSelectionJSON:    strings.TrimSpace(mapStr(row, "model_selection_json")),
				runtimeMode:           mapStr(row, "runtime_mode"),
				interactionMode:       mapStr(row, "interaction_mode"),
				threadMode:            mapStr(row, "thread_mode"),
				sendMode:              mapStr(row, "send_mode"),
				gateScript:            mapStr(row, "gate_script"),
				createdBy:             mapStr(row, "created_by"),
				creationSource:        mapStr(row, "creation_source"),
				createdAt:             mapStr(row, "created_at"),
				updatedAt:             mapStr(row, "updated_at"),
			})
		}
	}
	return projects, tasks, truncated
}

// Strict JSON projection structs: any unknown keys in T3 JSON blobs are dropped.
type rawT3Schedule struct {
	Type                  string          `json:"type"`
	EveryMS               *int64          `json:"everyMs"`
	TimeOfDay             string          `json:"timeOfDay"`
	Weekdays              []int           `json:"weekdays"`
	RunAt                 string          `json:"runAt"`
	Cron                  string          `json:"cron"`
	Timezone              string          `json:"timezone"`
	Event                 string          `json:"event"`
	Signature             json.RawMessage `json:"signature"`
	MaxDeliveryAgeMinutes *int64          `json:"maxDeliveryAgeMinutes"`
}

type rawT3WorkspaceStrategy struct {
	Type            string `json:"type"`
	Mode            string `json:"mode"`
	BaseRef         string `json:"baseRef"`
	StartFromOrigin bool   `json:"startFromOrigin"`
}

type rawT3ModelOptions struct {
	ReasoningEffort string `json:"reasoningEffort"`
	FastMode        *bool  `json:"fastMode"`
}

type rawT3ModelSelection struct {
	Provider   string             `json:"provider"`
	InstanceID string             `json:"instanceId"`
	Model      string             `json:"model"`
	Options    *rawT3ModelOptions `json:"options"`
}

func projectT3TaskRow(raw rawT3TaskRow, projects map[string]t3ProjectEntry, machine string) (coreroutines.RemoteRoutine, bool) {
	// Title is required and must never contain secrets or PEM blocks (pre- or post-sanitization).
	title, okTitle := sanitizeMetadataField(raw.title, coreroutines.MaxTitleLen)
	if !okTitle || title == "" {
		return coreroutines.RemoteRoutine{}, false
	}

	// Strictly project schedule_json; fail closed if invalid, unknown type, or secret-bearing.
	sched, hasWebhook, okSched := projectScheduleJSON(raw.scheduleJSON)
	if !okSched {
		return coreroutines.RemoteRoutine{}, false
	}

	// Validate & fail-closed redact prompt.
	if len(raw.prompt) > coreroutines.MaxPromptBytes || !utf8.ValidString(raw.prompt) || strings.ContainsRune(raw.prompt, 0) {
		return coreroutines.RemoteRoutine{}, false
	}
	cleanPrompt, okPrompt := secret.RedactFailClosed(raw.prompt, secret.DefaultRedactedLineMarker)
	if !okPrompt || len(cleanPrompt) > coreroutines.MaxPromptBytes {
		return coreroutines.RemoteRoutine{}, false
	}

	// Validate & fail-closed redact optional gate_script.
	cleanGate := ""
	if raw.gateScript != "" {
		if len(raw.gateScript) > coreroutines.MaxGateScriptBytes || !utf8.ValidString(raw.gateScript) || strings.ContainsRune(raw.gateScript, 0) {
			return coreroutines.RemoteRoutine{}, false
		}
		var okGate bool
		cleanGate, okGate = secret.RedactFailClosed(raw.gateScript, secret.DefaultRedactedLineMarker)
		if !okGate || len(cleanGate) > coreroutines.MaxGateScriptBytes {
			return coreroutines.RemoteRoutine{}, false
		}
	}

	extID, okExtID := sanitizeMetadataIdentifier(raw.taskID, coreroutines.MaxExternalIDLen)
	if !okExtID {
		return coreroutines.RemoteRoutine{}, false
	}
	slug := coreroutines.DeriveRoutineSlug(machine, title, extID)

	proj := projects[raw.projectID]
	if proj.hasSecret {
		return coreroutines.RemoteRoutine{}, false
	}
	projectLabel := proj.label
	if projectLabel != "" && coreroutines.ValidateProjectLabel(projectLabel) != nil {
		projectLabel = ""
	}

	runtimeMode, okRuntime := sanitizeMetadataField(raw.runtimeMode, coreroutines.MaxLabelLen)
	interactionMode, okInteraction := sanitizeMetadataField(raw.interactionMode, coreroutines.MaxLabelLen)
	threadMode, okThreadMode := sanitizeMetadataField(raw.threadMode, coreroutines.MaxLabelLen)
	sendMode, okSendMode := sanitizeMetadataField(raw.sendMode, coreroutines.MaxLabelLen)
	threadID, okThreadID := sanitizeMetadataIdentifier(raw.threadID, coreroutines.MaxExternalIDLen)
	createdBy, okCreatedBy := sanitizeMetadataField(raw.createdBy, coreroutines.MaxLabelLen)
	creationSource, okCreationSrc := sanitizeMetadataField(raw.creationSource, coreroutines.MaxLabelLen)
	remoteRev, okUpdatedAt := sanitizeMetadataField(raw.updatedAt, coreroutines.MaxTimestampLen)
	createdAt, okCreatedAt := sanitizeMetadataField(raw.createdAt, coreroutines.MaxTimestampLen)
	if !okRuntime || !okInteraction || !okThreadMode || !okSendMode || !okThreadID ||
		!okCreatedBy || !okCreationSrc || !okUpdatedAt || !okCreatedAt {
		return coreroutines.RemoteRoutine{}, false
	}

	execSpec := coreroutines.ExecutionSpec{
		RuntimeMode:     runtimeMode,
		InteractionMode: interactionMode,
		ThreadMode:      threadMode,
		SendMode:        sendMode,
		ThreadID:        threadID,
	}

	wsSpec, okWS := projectWorkspaceStrategyJSON(raw.workspaceStrategyJSON)
	if !okWS {
		return coreroutines.RemoteRoutine{}, false
	}
	modelSpec, okModel := projectModelSelectionJSON(raw.modelSelectionJSON)
	if !okModel {
		return coreroutines.RemoteRoutine{}, false
	}

	cfg := coreroutines.RoutineConfig{
		Schema:            coreroutines.SchemaVersion,
		Slug:              slug,
		Source:            coreroutines.SourceT3,
		Machine:           machine,
		ExternalID:        extID,
		Title:             title,
		Enabled:           raw.enabled,
		Project:           projectLabel,
		HasGateScript:     cleanGate != "",
		HasWebhookTrigger: hasWebhook,
		CreatedBy:         createdBy,
		CreationSource:    creationSource,
		Schedule:          sched,
		Execution:         execSpec,
		WorkspaceStrategy: wsSpec,
		Model:             modelSpec,
	}

	rt := coreroutines.RemoteRoutine{
		Slug:       slug,
		Config:     cfg,
		Prompt:     cleanPrompt,
		GateScript: cleanGate,
		RemoteRev:  remoteRev,
		CreatedAt:  createdAt,
		UpdatedAt:  remoteRev,
	}
	if err := rt.Validate(); err != nil {
		return coreroutines.RemoteRoutine{}, false
	}
	if _, err := coreroutines.FormatRoutineConfig(rt.Config); err != nil {
		return coreroutines.RemoteRoutine{}, false
	}
	return rt, true
}

func projectScheduleJSON(rawJSON string) (coreroutines.ScheduleSpec, bool, bool) {
	if rawJSON == "" {
		return coreroutines.ScheduleSpec{}, false, false
	}
	var raw rawT3Schedule
	if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
		return coreroutines.ScheduleSpec{}, false, false
	}
	schedType, err := coreroutines.ParseScheduleType(raw.Type)
	if err != nil {
		return coreroutines.ScheduleSpec{}, false, false
	}

	spec := coreroutines.ScheduleSpec{
		Type: schedType,
	}
	switch schedType {
	case coreroutines.ScheduleInterval:
		if raw.EveryMS != nil && *raw.EveryMS > 0 {
			spec.EveryMS = *raw.EveryMS
		}
	case coreroutines.ScheduleFixedTime:
		tod, okTOD := sanitizeMetadataField(raw.TimeOfDay, coreroutines.MaxScheduleFieldLen)
		tz, okTZ := sanitizeMetadataField(raw.Timezone, coreroutines.MaxScheduleFieldLen)
		if !okTOD || !okTZ {
			return coreroutines.ScheduleSpec{}, false, false
		}
		spec.TimeOfDay = tod
		spec.Timezone = tz
		if len(raw.Weekdays) > 0 {
			wds := make([]int, 0, min(len(raw.Weekdays), coreroutines.MaxWeekdays))
			for _, wd := range raw.Weekdays {
				if wd >= 0 && wd <= 7 {
					wds = append(wds, wd)
				}
			}
			slices.Sort(wds)
			wds = slices.Compact(wds)
			if len(wds) > coreroutines.MaxWeekdays {
				wds = wds[:coreroutines.MaxWeekdays]
			}
			spec.Weekdays = wds
		}
	case coreroutines.ScheduleOnce:
		runAt, okRunAt := sanitizeMetadataField(raw.RunAt, coreroutines.MaxScheduleFieldLen)
		tz, okTZ := sanitizeMetadataField(raw.Timezone, coreroutines.MaxScheduleFieldLen)
		if !okRunAt || !okTZ {
			return coreroutines.ScheduleSpec{}, false, false
		}
		spec.RunAt = runAt
		spec.Timezone = tz
	case coreroutines.ScheduleCron:
		cronExpr, okCron := sanitizeMetadataField(raw.Cron, coreroutines.MaxScheduleFieldLen)
		tz, okTZ := sanitizeMetadataField(raw.Timezone, coreroutines.MaxScheduleFieldLen)
		if !okCron || !okTZ {
			return coreroutines.ScheduleSpec{}, false, false
		}
		spec.Cron = cronExpr
		spec.Timezone = tz
	case coreroutines.ScheduleWebhook:
		// SECURITY INVARIANT: reduce signature to boolean has_signature ONLY.
		spec.HasSignature = jsonRawIsTruthyNonNull(raw.Signature)
		if raw.MaxDeliveryAgeMinutes != nil && *raw.MaxDeliveryAgeMinutes > 0 {
			spec.MaxDeliveryAgeMinutes = *raw.MaxDeliveryAgeMinutes
		}
	case coreroutines.ScheduleEvent:
		ev, okEv := sanitizeMetadataField(raw.Event, coreroutines.MaxScheduleFieldLen)
		if !okEv {
			return coreroutines.ScheduleSpec{}, false, false
		}
		spec.Event = ev
	}

	if err := spec.Validate(); err != nil {
		return coreroutines.ScheduleSpec{}, false, false
	}
	return spec, schedType == coreroutines.ScheduleWebhook, true
}

func jsonRawIsTruthyNonNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch string(trimmed) {
	case "null", "false", `""`, "0":
		return false
	default:
		return true
	}
}

func projectWorkspaceStrategyJSON(rawJSON string) (coreroutines.WorkspaceStrategySpec, bool) {
	if rawJSON == "" {
		return coreroutines.WorkspaceStrategySpec{}, true
	}
	var raw rawT3WorkspaceStrategy
	if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
		return coreroutines.WorkspaceStrategySpec{}, true
	}
	typ := raw.Type
	if typ == "" {
		typ = raw.Mode
	}
	cleanType, okType := sanitizeMetadataField(typ, coreroutines.MaxLabelLen)
	cleanBaseRef, okBaseRef := sanitizeMetadataField(raw.BaseRef, coreroutines.MaxBaseRefLen)
	if !okType || !okBaseRef {
		return coreroutines.WorkspaceStrategySpec{}, false
	}
	spec := coreroutines.WorkspaceStrategySpec{
		Type:            cleanType,
		BaseRef:         cleanBaseRef,
		StartFromOrigin: raw.StartFromOrigin,
	}
	if spec.Validate() != nil {
		return coreroutines.WorkspaceStrategySpec{}, true
	}
	return spec, true
}

func projectModelSelectionJSON(rawJSON string) (coreroutines.ModelSpec, bool) {
	if rawJSON == "" {
		return coreroutines.ModelSpec{}, true
	}
	var raw rawT3ModelSelection
	if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
		return coreroutines.ModelSpec{}, true
	}
	provider, okProv := sanitizeMetadataField(raw.Provider, coreroutines.MaxLabelLen)
	instanceID, okInst := sanitizeMetadataIdentifier(raw.InstanceID, coreroutines.MaxExternalIDLen)
	model, okModel := sanitizeMetadataField(raw.Model, coreroutines.MaxModelLen)
	if !okProv || !okInst || !okModel {
		return coreroutines.ModelSpec{}, false
	}
	spec := coreroutines.ModelSpec{
		Provider:   provider,
		InstanceID: instanceID,
		Model:      model,
	}
	if raw.Options != nil {
		effort, okEffort := sanitizeMetadataField(raw.Options.ReasoningEffort, coreroutines.MaxLabelLen)
		if !okEffort {
			return coreroutines.ModelSpec{}, false
		}
		spec.ReasoningEffort = effort
		if raw.Options.FastMode != nil {
			v := *raw.Options.FastMode
			spec.FastMode = &v
		}
	}
	if spec.Validate() != nil {
		return coreroutines.ModelSpec{}, true
	}
	return spec, true
}

// sanitizeProjectName derives a safe project slug/title without ever emitting a raw filesystem path.
// Returns ("", false) fail-closed if the raw or sanitized project metadata contains a secret or PEM block.
func sanitizeProjectName(title, workspaceRoot string) (string, bool) {
	candidate, okTitle := sanitizeMetadataField(title, coreroutines.MaxProjectLen)
	if !okTitle {
		return "", false
	}
	if candidate != "" && coreroutines.ValidateProjectLabel(candidate) == nil {
		return candidate, true
	}
	root := strings.TrimSpace(workspaceRoot)
	if root == "" {
		return "", true
	}
	if containsSecretOrPEM(root) {
		return "", false
	}
	// Normalize both POSIX and Windows separators to extract only the final path basename.
	normalized := strings.ReplaceAll(root, "\\", "/")
	normalized = strings.TrimRight(normalized, "/")
	if idx := strings.LastIndexByte(normalized, '/'); idx >= 0 {
		normalized = normalized[idx+1:]
	}
	base, okBase := sanitizeMetadataField(normalized, coreroutines.MaxProjectLen)
	if !okBase {
		return "", false
	}
	if base == "" || base == "." || base == ".." {
		return "", true
	}
	if coreroutines.ValidateProjectLabel(base) != nil {
		return "", true
	}
	return base, true
}

func containsSecretOrPEM(raw string) bool {
	if raw == "" {
		return false
	}
	if _, hasSecret := secret.FirstLine(raw); hasSecret {
		return true
	}
	redacted, ok := secret.RedactFailClosed(raw, secret.DefaultRedactedLineMarker)
	if !ok || redacted != raw {
		return true
	}
	return false
}

func sanitizeSingleLine(raw string, maxRunes int) string {
	if !utf8.ValidString(raw) {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizeMetadataField(raw string, maxRunes int) (string, bool) {
	if containsSecretOrPEM(raw) {
		return "", false
	}
	if untruncated := sanitizeSingleLine(raw, len(raw)); untruncated != "" && untruncated != raw && containsSecretOrPEM(untruncated) {
		return "", false
	}
	clean := sanitizeSingleLine(raw, maxRunes)
	if clean == "" {
		return "", true
	}
	if containsSecretOrPEM(clean) {
		return "", false
	}
	return clean, true
}

func sanitizeMetadataIdentifier(raw string, maxBytes int) (string, bool) {
	if containsSecretOrPEM(raw) {
		return "", false
	}
	if stripped := sanitizeSingleLine(raw, len(raw)); stripped != "" && stripped != raw && containsSecretOrPEM(stripped) {
		return "", false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxBytes || strings.Contains(trimmed, "..") {
		return "", true
	}
	for i := range len(trimmed) {
		b := trimmed[i]
		if b <= 0x20 || b >= 0x7f || b == '/' || b == '\\' {
			return "", true
		}
	}
	if containsSecretOrPEM(trimmed) {
		return "", false
	}
	return trimmed, true
}

func parseSQLiteBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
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
			return "1"
		}
		return "0"
	default:
		return fmt.Sprint(x)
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

func sameDevIno(a, b os.FileInfo) bool {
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
