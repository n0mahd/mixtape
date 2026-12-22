//go:build unix

package board

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	coordSQLiteTimeout      = 1500 * time.Millisecond
	coordMaxWaitingTasks    = coreboard.MaxNeeds
	coordMaxWorkstreamTasks = coreboard.MaxWorkstreams
	coordMaxDoneTasks       = coreboard.MaxRecentDone
	coordMaxLockQueryRows   = coreboard.MaxActiveLocks * 2
	coordMaxAnnounceRows    = 16
	coordMaxNoteRows        = 24
)

var coordSidecarFiles = [...]string{"coord.db-wal", "coord.db-shm", "coord.db-journal"}

const coordDiscoverySQL = `SELECT 'table' AS _k, name FROM sqlite_master WHERE type = 'table' AND name IN (
  'tasks',
  'workstreams',
  'locks',
  'announce',
  'notes'
);
SELECT 'col' AS _k, 'tasks' AS tbl, name FROM pragma_table_info('tasks');
SELECT 'col' AS _k, 'workstreams' AS tbl, name FROM pragma_table_info('workstreams');
SELECT 'col' AS _k, 'locks' AS tbl, name FROM pragma_table_info('locks');
SELECT 'col' AS _k, 'announce' AS tbl, name FROM pragma_table_info('announce');
SELECT 'col' AS _k, 'notes' AS tbl, name FROM pragma_table_info('notes');
`

// ReadProjectCoordDB reads a project's `.t3-project/coord.db` SQLite WAL ledger read-only
// using bounded sqlite3 invocations. Returns (zero, false) cleanly whenever coord.db is
// absent, empty, symlinked, non-regular, unreadable, busy/corrupt, or missing the expected
// `tasks` schema so callers fall back seamlessly to ReadProjectBoard (`board.md`).
func ReadProjectCoordDB(ctx context.Context, workspaceRoot, sqlite3Bin string, timeout time.Duration) (coreboard.ParsedMarkdown, bool) {
	nowUnix := time.Now().UTC().Unix()
	var secs uint64
	if nowUnix > 0 {
		secs = uint64(nowUnix)
	}
	return ReadProjectCoordDBAt(ctx, workspaceRoot, sqlite3Bin, timeout, coreboard.UnixSecsToISO8601(secs))
}

// ReadProjectCoordDBAt reads `.t3-project/coord.db` read-only using nowISO to filter
// expired exclusive locks deterministically.
func ReadProjectCoordDBAt(ctx context.Context, workspaceRoot, sqlite3Bin string, timeout time.Duration, nowISO string) (coreboard.ParsedMarkdown, bool) {
	if workspaceRoot == "" || strings.ContainsRune(workspaceRoot, 0) {
		return coreboard.ParsedMarkdown{}, false
	}
	t3Dir := filepath.Join(workspaceRoot, ".t3-project")
	if strings.HasPrefix(t3Dir, "-") {
		return coreboard.ParsedMarkdown{}, false
	}
	root, normDir, err := openNonSymlinkDir(t3Dir)
	if err != nil {
		return coreboard.ParsedMarkdown{}, false
	}
	defer closeQuiet(root)

	if strings.HasPrefix(normDir, "-") {
		return coreboard.ParsedMarkdown{}, false
	}
	linfo, err := root.Lstat("coord.db")
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || linfo.Size() <= 0 {
		return coreboard.ParsedMarkdown{}, false
	}
	for _, sidecar := range coordSidecarFiles {
		sinfo, serr := root.Lstat(sidecar)
		if serr != nil {
			if errors.Is(serr, os.ErrNotExist) {
				continue
			}
			return coreboard.ParsedMarkdown{}, false
		}
		if sinfo.Mode()&os.ModeSymlink != 0 || !sinfo.Mode().IsRegular() {
			return coreboard.ParsedMarkdown{}, false
		}
	}
	dbPath := filepath.Join(normDir, "coord.db")
	if strings.HasPrefix(dbPath, "-") {
		return coreboard.ParsedMarkdown{}, false
	}
	if err = safefs.CheckNoSymlinksAlong(dbPath); err != nil {
		return coreboard.ParsedMarkdown{}, false
	}

	resolvedBin := sqlite3Bin
	if resolvedBin != "" {
		if !isExecutableFile(resolvedBin) {
			return coreboard.ParsedMarkdown{}, false
		}
	} else {
		resolvedBin = FindSQLite3Binary()
		if resolvedBin == "" {
			return coreboard.ParsedMarkdown{}, false
		}
	}

	if timeout <= 0 {
		timeout = DefaultSQLiteTimeout
	}
	queryTimeout := min(timeout, coordSQLiteTimeout)

	discRows, err := runCoordSQLite(ctx, root, resolvedBin, dbPath, coordDiscoverySQL, queryTimeout)
	if err != nil {
		return coreboard.ParsedMarkdown{}, false
	}
	tables := make(map[string]bool, 5)
	cols := make(map[string]map[string]bool, 5)
	for _, row := range discRows {
		switch mapStr(row, "_k") {
		case "table":
			if name := mapStr(row, "name"); name != "" {
				tables[name] = true
			}
		case "col":
			tbl := mapStr(row, "tbl")
			name := mapStr(row, "name")
			if tbl != "" && name != "" {
				if cols[tbl] == nil {
					cols[tbl] = make(map[string]bool)
				}
				cols[tbl][name] = true
			}
		}
	}
	taskCols := cols["tasks"]
	if !tables["tasks"] || !taskCols["id"] || !taskCols["status"] {
		return coreboard.ParsedMarkdown{}, false
	}

	sqlScript := buildCoordSQL(tables, cols)
	rows, err := runCoordSQLite(ctx, root, resolvedBin, dbPath, sqlScript, queryTimeout)
	if err != nil {
		return coreboard.ParsedMarkdown{}, false
	}

	parsed := parseCoordRows(rows, nowISO)
	parsed.Sanitize()
	return parsed, true
}

func runCoordSQLite(ctx context.Context, root *os.Root, resolvedBin, dbPath, sqlScript string, timeout time.Duration) ([]map[string]any, error) {
	rows, err := runSQLite3JSON(ctx, resolvedBin, dbPath, sqlScript, timeout)
	if err == nil {
		return rows, nil
	}
	if !coordSidecarsAbsent(root) {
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
	return runSQLite3JSONImmutable(ctx, resolvedBin, absDBPath, sqlScript, timeout)
}

func coordSidecarsAbsent(root *os.Root) bool {
	for _, sidecar := range coordSidecarFiles {
		_, err := root.Lstat(sidecar)
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func coordCapCol(col string, maxChars int) string {
	return fmt.Sprintf("substr(COALESCE(CAST(%s AS TEXT), ''), 1, %d) AS %s", col, maxChars, col)
}

func coordCapExpr(expr, alias string, maxChars int) string {
	return fmt.Sprintf("substr(COALESCE(CAST(%s AS TEXT), ''), 1, %d) AS %s", expr, maxChars, alias)
}

func coordOptCol(cols map[string]bool, col string, maxChars int) string {
	if !cols[col] {
		return fmt.Sprintf("'' AS %s", col)
	}
	return coordCapCol(col, maxChars)
}

func coordOptExpr(cols map[string]bool, col, expr, alias string, maxChars int) string {
	if !cols[col] {
		return fmt.Sprintf("'' AS %s", alias)
	}
	return coordCapExpr(expr, alias, maxChars)
}

func buildCoordSQL(tables map[string]bool, cols map[string]map[string]bool) string {
	var sql strings.Builder
	sql.Grow(4096)

	taskCols := cols["tasks"]
	waitingCols := strings.Join([]string{
		coordCapCol("id", 256),
		coordOptCol(taskCols, "workstream", 256),
		coordOptCol(taskCols, "title", 2048),
		coordOptCol(taskCols, "details", 2048),
		coordCapCol("status", 64),
		coordOptCol(taskCols, "stage", 256),
		coordOptCol(taskCols, "thread_ref", 256),
	}, ", ")
	workstreamCols := strings.Join([]string{
		coordCapCol("id", 256),
		coordOptCol(taskCols, "workstream", 256),
		coordOptCol(taskCols, "title", 2048),
		coordOptCol(taskCols, "details", 2048),
		coordCapCol("status", 64),
		coordOptCol(taskCols, "stage", 256),
		coordOptCol(taskCols, "kind", 256),
		coordOptCol(taskCols, "pool", 256),
		coordOptCol(taskCols, "owner", 256),
		coordOptCol(taskCols, "owned_paths", 1024),
		coordOptCol(taskCols, "branch", 1024),
		coordOptCol(taskCols, "pr_url", 1024),
		coordOptCol(taskCols, "thread_ref", 256),
		coordOptCol(taskCols, "blocked_by", 512),
		coordOptCol(taskCols, "verification", 1024),
	}, ", ")
	doneCols := strings.Join([]string{
		coordCapCol("id", 256),
		coordOptCol(taskCols, "workstream", 256),
		coordOptCol(taskCols, "title", 2048),
		coordOptCol(taskCols, "details", 2048),
		coordCapCol("status", 64),
		coordOptCol(taskCols, "branch", 1024),
		coordOptCol(taskCols, "pr_url", 1024),
		coordOptCol(taskCols, "requires_deploy", 16),
		coordOptCol(taskCols, "verification", 1024),
		coordOptCol(taskCols, "deployed_at", 256),
		coordOptCol(taskCols, "updated_at", 256),
		coordOptCol(taskCols, "completed_at", 256),
	}, ", ")

	waitingOrder := "id ASC"
	workstreamOrderTail := "id ASC"
	if taskCols["updated_at"] {
		waitingOrder = "updated_at DESC, id ASC"
		workstreamOrderTail = "updated_at DESC, id ASC"
	}
	doneOrder := "id ASC"
	switch {
	case taskCols["completed_at"] && taskCols["updated_at"]:
		doneOrder = "COALESCE(NULLIF(trim(completed_at), ''), updated_at) DESC, id ASC"
	case taskCols["completed_at"]:
		doneOrder = "completed_at DESC, id ASC"
	case taskCols["updated_at"]:
		doneOrder = "updated_at DESC, id ASC"
	}

	fmt.Fprintf(&sql,
		"SELECT 'waiting' AS _k, %s "+
			"FROM tasks "+
			"WHERE status = 'waiting' "+
			"ORDER BY %s "+
			"LIMIT %d;\n"+
			"SELECT 'workstream' AS _k, %s "+
			"FROM tasks "+
			"WHERE status IN ('working', 'ready', 'merged', 'queued') "+
			"ORDER BY CASE status "+
			"WHEN 'working' THEN 1 "+
			"WHEN 'ready' THEN 2 "+
			"WHEN 'merged' THEN 3 "+
			"WHEN 'queued' THEN 4 "+
			"ELSE 5 END, %s "+
			"LIMIT %d;\n"+
			"SELECT 'done' AS _k, %s "+
			"FROM tasks "+
			"WHERE status = 'done' "+
			"ORDER BY %s "+
			"LIMIT %d;\n",
		waitingCols, waitingOrder, coordMaxWaitingTasks,
		workstreamCols, workstreamOrderTail, coordMaxWorkstreamTasks,
		doneCols, doneOrder, coordMaxDoneTasks,
	)

	wsCols := cols["workstreams"]
	if tables["workstreams"] && wsCols["name"] {
		wsOrder := "name ASC"
		if wsCols["updated_at"] {
			wsOrder = "updated_at DESC, name ASC"
		}
		fmt.Fprintf(&sql,
			"SELECT 'workstream_meta' AS _k, %s, %s, %s "+
				"FROM workstreams "+
				"ORDER BY %s "+
				"LIMIT %d;\n",
			coordCapCol("name", 256),
			coordOptCol(wsCols, "goal", 512),
			coordOptCol(wsCols, "next_milestone", 256),
			wsOrder,
			coreboard.MaxWorkstreamSummaries,
		)
	}
	if tables["workstreams"] && taskCols["workstream"] {
		rollupOrder := "workstream ASC"
		if taskCols["updated_at"] {
			rollupOrder = "MAX(updated_at) DESC, workstream ASC"
		}
		fmt.Fprintf(&sql,
			"SELECT 'ws_rollup' AS _k, %s, "+
				"COUNT(*) AS total_count, "+
				"SUM(CASE WHEN status = 'done' THEN 1 ELSE 0 END) AS done_count, "+
				"SUM(CASE WHEN status = 'merged' THEN 1 ELSE 0 END) AS merged_count "+
				"FROM tasks "+
				"WHERE status != 'canceled' AND length(trim(COALESCE(CAST(workstream AS TEXT), ''))) > 0 "+
				"GROUP BY workstream "+
				"ORDER BY %s "+
				"LIMIT %d;\n",
			coordCapCol("workstream", 256),
			rollupOrder,
			coreboard.MaxWorkstreamSummaries,
		)
	}

	lockCols := cols["locks"]
	if tables["locks"] && lockCols["resource"] && lockCols["expires_at"] {
		joinClause := ""
		taskTitleExpr := "'' AS task_title"
		if lockCols["task_id"] && taskCols["title"] {
			joinClause = "LEFT JOIN tasks t ON t.id = l.task_id "
			taskTitleExpr = coordCapExpr("t.title", "task_title", 512)
		}
		fmt.Fprintf(&sql,
			"SELECT 'lock' AS _k, %s, %s, %s, %s, %s, %s "+
				"FROM locks l "+
				"%s"+
				"ORDER BY l.expires_at ASC, l.resource ASC "+
				"LIMIT %d;\n",
			coordCapExpr("l.resource", "resource", 256),
			coordOptExpr(lockCols, "owner", "l.owner", "owner", 256),
			coordOptExpr(lockCols, "task_id", "l.task_id", "task_id", 256),
			taskTitleExpr,
			coordOptExpr(lockCols, "acquired_at", "l.acquired_at", "acquired_at", 64),
			coordCapExpr("l.expires_at", "expires_at", 64),
			joinClause,
			coordMaxLockQueryRows,
		)
	}

	annCols := cols["announce"]
	if tables["announce"] && annCols["message"] {
		annOrder := "rowid DESC"
		switch {
		case annCols["id"]:
			annOrder = "id DESC"
		case annCols["created_at"]:
			annOrder = "created_at DESC"
		}
		fmt.Fprintf(&sql,
			"SELECT 'announce' AS _k, %s, %s, %s, %s "+
				"FROM announce "+
				"ORDER BY %s "+
				"LIMIT %d;\n",
			coordOptCol(annCols, "author", 128),
			coordOptCol(annCols, "scope", 128),
			coordCapCol("message", 2048),
			coordOptCol(annCols, "created_at", 64),
			annOrder,
			coordMaxAnnounceRows,
		)
	}

	noteCols := cols["notes"]
	if tables["notes"] && noteCols["message"] {
		noteOrder := "rowid DESC"
		switch {
		case noteCols["id"]:
			noteOrder = "id DESC"
		case noteCols["created_at"]:
			noteOrder = "created_at DESC"
		}
		fmt.Fprintf(&sql,
			"SELECT 'note' AS _k, %s, %s, %s, %s, %s "+
				"FROM notes "+
				"ORDER BY %s "+
				"LIMIT %d;\n",
			coordOptCol(noteCols, "author", 128),
			coordOptCol(noteCols, "task_id", 128),
			coordOptCol(noteCols, "topic", 128),
			coordCapCol("message", 2048),
			coordOptCol(noteCols, "created_at", 64),
			noteOrder,
			coordMaxNoteRows,
		)
	}

	return sql.String()
}

type coordTaskRow struct {
	id             string
	workstream     string
	title          string
	details        string
	status         string
	stage          string
	kind           string
	pool           string
	owner          string
	ownedPaths     string
	branch         string
	prURL          string
	threadRef      string
	blockedBy      string
	requiresDeploy bool
	verification   string
	deployedAt     string
	updatedAt      string
	completedAt    string
}

func decodeCoordTaskRow(row map[string]any) coordTaskRow {
	return coordTaskRow{
		id:             strings.TrimSpace(mapStr(row, "id")),
		workstream:     strings.TrimSpace(mapStr(row, "workstream")),
		title:          strings.TrimSpace(mapStr(row, "title")),
		details:        strings.TrimSpace(mapStr(row, "details")),
		status:         strings.ToLower(strings.TrimSpace(mapStr(row, "status"))),
		stage:          strings.TrimSpace(mapStr(row, "stage")),
		kind:           strings.TrimSpace(mapStr(row, "kind")),
		pool:           strings.TrimSpace(mapStr(row, "pool")),
		owner:          strings.TrimSpace(mapStr(row, "owner")),
		ownedPaths:     strings.TrimSpace(mapStr(row, "owned_paths")),
		branch:         strings.TrimSpace(mapStr(row, "branch")),
		prURL:          strings.TrimSpace(mapStr(row, "pr_url")),
		threadRef:      strings.TrimSpace(mapStr(row, "thread_ref")),
		blockedBy:      strings.TrimSpace(mapStr(row, "blocked_by")),
		requiresDeploy: mapBoolInt(row, "requires_deploy"),
		verification:   strings.TrimSpace(mapStr(row, "verification")),
		deployedAt:     strings.TrimSpace(mapStr(row, "deployed_at")),
		updatedAt:      strings.TrimSpace(mapStr(row, "updated_at")),
		completedAt:    strings.TrimSpace(mapStr(row, "completed_at")),
	}
}

func mapBoolInt(m map[string]any, key string) bool {
	if mapUint32(m, key) != 0 {
		return true
	}
	s := strings.ToLower(strings.TrimSpace(mapStr(m, key)))
	return s == "1" || s == "true"
}

type wsMetaEntry struct {
	name          string
	nextMilestone string
}

type wsRollupEntry struct {
	name        string
	totalCount  uint32
	doneCount   uint32
	mergedCount uint32
}

func parseCoordRows(rows []map[string]any, nowISO string) coreboard.ParsedMarkdown {
	var out coreboard.ParsedMarkdown
	var wsMetaOrder []string
	wsMetaByName := make(map[string]wsMetaEntry)
	var wsRollupOrder []string
	wsRollupByName := make(map[string]wsRollupEntry)
	var notes []coreboard.AgentNote

	for _, raw := range rows {
		switch mapStr(raw, "_k") {
		case "waiting", "workstream", "done":
			t := decodeCoordTaskRow(raw)
			if t.id == "" && t.title == "" {
				continue
			}
			switch t.status {
			case "waiting":
				appendCoordWaiting(&out, &t)
			case "working":
				appendCoordWorking(&out, &t)
			case "ready":
				appendCoordReady(&out, &t)
			case "merged":
				appendCoordMerged(&out, &t)
			case "queued":
				appendCoordQueued(&out, &t)
			case "done":
				appendCoordDone(&out, &t)
			default:
				// Explicitly ignore canceled or unknown statuses.
			}
		case "workstream_meta":
			name := strings.TrimSpace(mapStr(raw, "name"))
			if name == "" {
				continue
			}
			if _, seen := wsMetaByName[name]; !seen {
				wsMetaOrder = append(wsMetaOrder, name)
			}
			wsMetaByName[name] = wsMetaEntry{
				name:          name,
				nextMilestone: strings.TrimSpace(mapStr(raw, "next_milestone")),
			}
		case "ws_rollup":
			name := strings.TrimSpace(mapStr(raw, "workstream"))
			total := mapUint32(raw, "total_count")
			if name == "" || total == 0 {
				continue
			}
			if _, seen := wsRollupByName[name]; !seen {
				wsRollupOrder = append(wsRollupOrder, name)
			}
			wsRollupByName[name] = wsRollupEntry{
				name:        name,
				totalCount:  total,
				doneCount:   mapUint32(raw, "done_count"),
				mergedCount: mapUint32(raw, "merged_count"),
			}
		case "lock":
			if len(out.ActiveLocks) >= coreboard.MaxActiveLocks {
				continue
			}
			resource := strings.TrimSpace(mapStr(raw, "resource"))
			expiresAt := strings.TrimSpace(mapStr(raw, "expires_at"))
			if resource == "" || !coreboard.IsTimestampAfter(expiresAt, nowISO) {
				continue
			}
			out.ActiveLocks = append(out.ActiveLocks, coreboard.ActiveLock{
				Resource:   resource,
				Owner:      strings.TrimSpace(mapStr(raw, "owner")),
				TaskID:     strings.TrimSpace(mapStr(raw, "task_id")),
				TaskTitle:  strings.TrimSpace(mapStr(raw, "task_title")),
				AcquiredAt: strings.TrimSpace(mapStr(raw, "acquired_at")),
				ExpiresAt:  expiresAt,
			})
		case "announce":
			if note, ok := buildRedactedAgentNote(
				coreboard.AgentNoteAnnounce,
				mapStr(raw, "author"),
				mapStr(raw, "scope"),
				"",
				mapStr(raw, "message"),
				mapStr(raw, "created_at"),
			); ok {
				notes = append(notes, note)
			}
		case "note":
			if note, ok := buildRedactedAgentNote(
				coreboard.AgentNoteEntry,
				mapStr(raw, "author"),
				mapStr(raw, "topic"),
				mapStr(raw, "task_id"),
				mapStr(raw, "message"),
				mapStr(raw, "created_at"),
			); ok {
				notes = append(notes, note)
			}
		}
	}

	// Assemble workstream summaries in stable order: workstreams table order first, then any additional roll-ups.
	seenWS := make(map[string]bool)
	orderedWS := make([]string, 0, len(wsMetaOrder)+len(wsRollupOrder))
	for _, name := range wsMetaOrder {
		if !seenWS[name] {
			seenWS[name] = true
			orderedWS = append(orderedWS, name)
		}
	}
	for _, name := range wsRollupOrder {
		if !seenWS[name] {
			seenWS[name] = true
			orderedWS = append(orderedWS, name)
		}
	}
	for _, name := range orderedWS {
		if len(out.WorkstreamSummaries) >= coreboard.MaxWorkstreamSummaries {
			break
		}
		roll, hasRoll := wsRollupByName[name]
		if !hasRoll || roll.totalCount == 0 {
			continue
		}
		status := coreboard.SummaryInProgress
		switch {
		case roll.doneCount >= roll.totalCount:
			status = coreboard.SummaryLive
		case roll.mergedCount > 0:
			status = coreboard.SummaryReadyToDeploy
		}
		meta := wsMetaByName[name]
		out.WorkstreamSummaries = append(out.WorkstreamSummaries, coreboard.WorkstreamSummary{
			Slug:          coreboard.SlugifyWorkstream(name),
			Title:         name,
			Status:        status,
			DoneCount:     roll.doneCount,
			TotalCount:    roll.totalCount,
			MergedCount:   roll.mergedCount,
			NextMilestone: meta.nextMilestone,
		})
	}

	if len(notes) > 0 {
		slices.SortStableFunc(notes, func(a, b coreboard.AgentNote) int {
			if c := cmp.Compare(b.CreatedAt, a.CreatedAt); c != 0 {
				return c
			}
			if a.Kind != b.Kind {
				if a.Kind == coreboard.AgentNoteAnnounce {
					return -1
				}
				return 1
			}
			return 0
		})
		if len(notes) > coreboard.MaxAgentNotes {
			notes = notes[:coreboard.MaxAgentNotes]
		}
		out.AgentNotes = notes
	}

	return out
}

func buildRedactedAgentNote(kind coreboard.AgentNoteKind, author, topic, taskID, message, createdAt string) (coreboard.AgentNote, bool) {
	msgClean, rMsg := coreboard.RedactSecrets(strings.TrimSpace(message))
	if strings.TrimSpace(msgClean) == "" {
		return coreboard.AgentNote{}, false
	}
	authorClean, rAuthor := coreboard.RedactSecrets(strings.TrimSpace(author))
	topicClean, rTopic := coreboard.RedactSecrets(strings.TrimSpace(topic))
	taskClean, rTask := coreboard.RedactSecrets(strings.TrimSpace(taskID))
	createdClean, rCreated := coreboard.RedactSecrets(strings.TrimSpace(createdAt))
	return coreboard.AgentNote{
		Kind:      kind,
		Author:    authorClean,
		Topic:     topicClean,
		TaskID:    taskClean,
		Message:   msgClean,
		CreatedAt: createdClean,
		Redacted:  rMsg || rAuthor || rTopic || rTask || rCreated,
	}, true
}

func appendCoordWaiting(out *coreboard.ParsedMarkdown, t *coordTaskRow) {
	if len(out.WaitingOnYou) >= coreboard.MaxNeeds {
		return
	}
	headline, choices := coreboard.ExtractInlineChoices(t.title)
	if strings.TrimSpace(headline) == "" {
		return
	}
	detailsClean, detailChoices := coreboard.ExtractInlineChoices(t.details)
	for _, c := range detailChoices {
		if len(choices) >= coreboard.MaxChoices {
			break
		}
		if !slices.Contains(choices, c) {
			choices = append(choices, c)
		}
	}
	detail := combineCoordStageAndNotes(t.stage, detailsClean, "waiting")
	out.WaitingOnYou = append(out.WaitingOnYou, coreboard.WaitingOnYouItem{
		Headline:       headline,
		Detail:         detail,
		Choices:        choices,
		WorkstreamName: nonEmptyPtr(t.workstream),
		ThreadRef:      nonEmptyPtr(t.threadRef),
	})
}

func appendCoordWorking(out *coreboard.ParsedMarkdown, t *coordTaskRow) {
	if len(out.Workstreams) >= coreboard.MaxWorkstreams {
		return
	}
	prNum, prURL := extractPRFromFields(t.prURL, t.branch, t.details)
	out.Workstreams = append(out.Workstreams, coreboard.Workstream{
		ID:             t.id,
		WorkstreamName: nonEmptyPtr(t.workstream),
		Title:          t.title,
		Phase:          coreboard.WorkstreamWorking,
		OwnedPaths:     nonEmptyPtr(t.ownedPaths),
		Branch:         nonEmptyPtr(t.branch),
		ThreadRef:      firstNonEmptyPtr(t.threadRef, t.owner),
		PRNumber:       prNum,
		PRURL:          prURL,
		Notes:          combineCoordStageAndNotes(t.stage, t.details, "working"),
	})
}

func appendCoordReady(out *coreboard.ParsedMarkdown, t *coordTaskRow) {
	if len(out.Workstreams) >= coreboard.MaxWorkstreams {
		return
	}
	prNum, prURL := extractPRFromFields(t.prURL, t.branch, t.details)
	out.Workstreams = append(out.Workstreams, coreboard.Workstream{
		ID:             t.id,
		WorkstreamName: nonEmptyPtr(t.workstream),
		Title:          t.title,
		Phase:          coreboard.WorkstreamReadyForReview,
		OwnedPaths:     nonEmptyPtr(t.ownedPaths),
		Branch:         nonEmptyPtr(t.branch),
		ThreadRef:      firstNonEmptyPtr(t.threadRef, t.owner),
		PRNumber:       prNum,
		PRURL:          prURL,
		Verification:   nonEmptyPtr(t.verification),
		ReviewStatus:   nonEmptyPtr(t.stage),
		Notes:          nonEmptyPtr(t.details),
	})
}

func appendCoordMerged(out *coreboard.ParsedMarkdown, t *coordTaskRow) {
	if len(out.Workstreams) >= coreboard.MaxWorkstreams {
		return
	}
	prNum, prURL := extractPRFromFields(t.prURL, t.branch, t.details)
	notes := combineCoordStageAndNotes(t.stage, t.details, "")
	if notes == nil {
		fallback := "deploy & verify live"
		notes = &fallback
	}
	out.Workstreams = append(out.Workstreams, coreboard.Workstream{
		ID:             t.id,
		WorkstreamName: nonEmptyPtr(t.workstream),
		Title:          t.title,
		Phase:          coreboard.WorkstreamMergedAwaitingDeploy,
		OwnedPaths:     nonEmptyPtr(t.ownedPaths),
		Branch:         nonEmptyPtr(t.branch),
		ThreadRef:      firstNonEmptyPtr(t.threadRef, t.owner),
		PRNumber:       prNum,
		PRURL:          prURL,
		Verification:   nonEmptyPtr(t.verification),
		Notes:          notes,
	})
}

func appendCoordQueued(out *coreboard.ParsedMarkdown, t *coordTaskRow) {
	if len(out.Workstreams) >= coreboard.MaxWorkstreams {
		return
	}
	var parts []string
	if t.blockedBy != "" && t.blockedBy != "-" && t.blockedBy != "—" && t.blockedBy != "–" {
		parts = append(parts, "Blocked by: "+t.blockedBy)
	}
	switch {
	case t.kind != "" && t.pool != "":
		parts = append(parts, fmt.Sprintf("%s (%s)", t.kind, t.pool))
	case t.pool != "":
		parts = append(parts, "pool: "+t.pool)
	case t.kind != "":
		parts = append(parts, t.kind)
	}
	if t.details != "" {
		parts = append(parts, t.details)
	}
	var notes *string
	if len(parts) > 0 {
		joined := strings.Join(parts, " · ")
		notes = &joined
	}
	out.Workstreams = append(out.Workstreams, coreboard.Workstream{
		ID:             t.id,
		WorkstreamName: nonEmptyPtr(t.workstream),
		Title:          t.title,
		Phase:          coreboard.WorkstreamBlocked,
		OwnedPaths:     nonEmptyPtr(t.ownedPaths),
		Branch:         nonEmptyPtr(t.branch),
		ThreadRef:      firstNonEmptyPtr(t.threadRef, t.owner),
		Notes:          notes,
	})
}

func appendCoordDone(out *coreboard.ParsedMarkdown, t *coordTaskRow) {
	if len(out.RecentDone) >= coreboard.MaxRecentDone {
		return
	}
	prNum, prURL := extractPRFromFields(t.prURL, t.branch, t.details)
	var deployNote string
	switch {
	case t.deployedAt != "":
		deployNote = "Live (" + coreboard.TruncateUTF8(t.deployedAt, 16) + ")"
	case !t.requiresDeploy:
		deployNote = "Deploy: N/A"
	default:
		deployNote = "Verified"
	}
	var notesStr string
	switch {
	case t.verification != "" && deployNote != "":
		notesStr = t.verification + " · " + deployNote
	case t.verification != "":
		notesStr = t.verification
	default:
		notesStr = deployNote
	}
	out.RecentDone = append(out.RecentDone, coreboard.DoneItem{
		ID:             t.id,
		WorkstreamName: nonEmptyPtr(t.workstream),
		Title:          t.title,
		PROrCommit:     firstNonEmptyPtr(t.prURL, t.branch),
		PRNumber:       prNum,
		PRURL:          prURL,
		Notes:          nonEmptyPtr(notesStr),
		CompletedAt:    firstNonEmptyPtr(t.completedAt, t.updatedAt),
	})
}

func extractPRFromFields(fields ...string) (*uint64, *string) {
	var prNum *uint64
	var prURL *string
	for _, f := range fields {
		if strings.TrimSpace(f) == "" {
			continue
		}
		n, u := coreboard.ExtractPRRef(f)
		if prNum == nil && prURL == nil {
			prNum, prURL = n, u
		} else if prURL == nil && u != nil && prNum != nil && n != nil && *n == *prNum {
			prURL = u
		}
		if prNum != nil && prURL != nil {
			break
		}
	}
	return prNum, prURL
}

func combineCoordStageAndNotes(stage, notes, genericStage string) *string {
	stage = strings.TrimSpace(stage)
	notes = strings.TrimSpace(notes)
	switch {
	case stage == "" && notes == "":
		return nil
	case notes == "":
		s := stage
		return &s
	case stage == "":
		n := notes
		return &n
	case (genericStage != "" && strings.EqualFold(stage, genericStage)) || strings.EqualFold(stage, notes):
		n := notes
		return &n
	default:
		combined := stage + " — " + notes
		return &combined
	}
}

func firstNonEmptyPtr(vals ...string) *string {
	for _, v := range vals {
		if p := nonEmptyPtr(v); p != nil {
			return p
		}
	}
	return nil
}
