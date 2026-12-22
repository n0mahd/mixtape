//go:build unix

package board

import (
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
)

// ReadProjectCoordDB reads a project's `.t3-project/coord.db` SQLite WAL ledger read-only
// using a single bounded sqlite3 invocation. Returns (zero, false) cleanly whenever
// coord.db is absent, empty, symlinked, non-regular, unreadable, busy/corrupt, or missing
// the expected `tasks` schema so callers fall back seamlessly to ReadProjectBoard (`board.md`).
func ReadProjectCoordDB(ctx context.Context, workspaceRoot, sqlite3Bin string, timeout time.Duration) (coreboard.ParsedMarkdown, bool) {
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
	for _, sidecar := range [...]string{"coord.db-wal", "coord.db-shm"} {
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

	sqlScript := buildCoordTasksSQL()
	rows, err := runSQLite3JSON(ctx, resolvedBin, dbPath, sqlScript, queryTimeout)
	if err != nil {
		if !coordSidecarsAbsent(root) {
			return coreboard.ParsedMarkdown{}, false
		}
		absDBPath := dbPath
		if !filepath.IsAbs(absDBPath) {
			absDBPath, err = filepath.Abs(dbPath)
			if err != nil || safefs.CheckNoSymlinksAlong(absDBPath) != nil {
				return coreboard.ParsedMarkdown{}, false
			}
		}
		rows, err = runSQLite3JSONImmutable(ctx, resolvedBin, absDBPath, sqlScript, queryTimeout)
		if err != nil {
			return coreboard.ParsedMarkdown{}, false
		}
	}

	parsed := parseCoordTaskRows(rows)
	parsed.Sanitize()
	return parsed, true
}

func coordSidecarsAbsent(root *os.Root) bool {
	for _, sidecar := range [...]string{"coord.db-wal", "coord.db-shm"} {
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

func buildCoordTasksSQL() string {
	waitingCols := strings.Join([]string{
		coordCapCol("id", 256),
		coordCapCol("title", 2048),
		coordCapCol("details", 2048),
		coordCapCol("status", 64),
		coordCapCol("stage", 256),
	}, ", ")
	workstreamCols := strings.Join([]string{
		coordCapCol("id", 256),
		coordCapCol("title", 2048),
		coordCapCol("details", 2048),
		coordCapCol("status", 64),
		coordCapCol("stage", 256),
		coordCapCol("kind", 256),
		coordCapCol("pool", 256),
		coordCapCol("owner", 256),
		coordCapCol("owned_paths", 1024),
		coordCapCol("branch", 1024),
		coordCapCol("pr_url", 1024),
		coordCapCol("thread_ref", 256),
		coordCapCol("blocked_by", 512),
		coordCapCol("verification", 1024),
	}, ", ")
	doneCols := strings.Join([]string{
		coordCapCol("id", 256),
		coordCapCol("title", 2048),
		coordCapCol("details", 2048),
		coordCapCol("status", 64),
		coordCapCol("branch", 1024),
		coordCapCol("pr_url", 1024),
		coordCapCol("requires_deploy", 16),
		coordCapCol("verification", 1024),
		coordCapCol("deployed_at", 256),
		coordCapCol("updated_at", 256),
		coordCapCol("completed_at", 256),
	}, ", ")

	return fmt.Sprintf(
		"SELECT 'waiting' AS _k, %s "+
			"FROM tasks "+
			"WHERE status = 'waiting' "+
			"ORDER BY updated_at DESC, id ASC "+
			"LIMIT %d;\n"+
			"SELECT 'workstream' AS _k, %s "+
			"FROM tasks "+
			"WHERE status IN ('working', 'ready', 'merged', 'queued') "+
			"ORDER BY CASE status "+
			"WHEN 'working' THEN 1 "+
			"WHEN 'ready' THEN 2 "+
			"WHEN 'merged' THEN 3 "+
			"WHEN 'queued' THEN 4 "+
			"ELSE 5 END, updated_at DESC, id ASC "+
			"LIMIT %d;\n"+
			"SELECT 'done' AS _k, %s "+
			"FROM tasks "+
			"WHERE status = 'done' "+
			"ORDER BY COALESCE(NULLIF(trim(completed_at), ''), updated_at) DESC, id ASC "+
			"LIMIT %d;\n",
		waitingCols,
		coordMaxWaitingTasks,
		workstreamCols,
		coordMaxWorkstreamTasks,
		doneCols,
		coordMaxDoneTasks,
	)
}

type coordTaskRow struct {
	id             string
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

func parseCoordTaskRows(rows []map[string]any) coreboard.ParsedMarkdown {
	var out coreboard.ParsedMarkdown
	for _, raw := range rows {
		kindTag := mapStr(raw, "_k")
		if kindTag != "waiting" && kindTag != "workstream" && kindTag != "done" {
			continue
		}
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
	}
	return out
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
		Headline: headline,
		Detail:   detail,
		Choices:  choices,
	})
}

func appendCoordWorking(out *coreboard.ParsedMarkdown, t *coordTaskRow) {
	if len(out.Workstreams) >= coreboard.MaxWorkstreams {
		return
	}
	prNum, prURL := extractPRFromFields(t.prURL, t.branch, t.details)
	out.Workstreams = append(out.Workstreams, coreboard.Workstream{
		ID:         t.id,
		Title:      t.title,
		Phase:      coreboard.WorkstreamWorking,
		OwnedPaths: nonEmptyPtr(t.ownedPaths),
		Branch:     nonEmptyPtr(t.branch),
		ThreadRef:  firstNonEmptyPtr(t.threadRef, t.owner),
		PRNumber:   prNum,
		PRURL:      prURL,
		Notes:      combineCoordStageAndNotes(t.stage, t.details, "working"),
	})
}

func appendCoordReady(out *coreboard.ParsedMarkdown, t *coordTaskRow) {
	if len(out.Workstreams) >= coreboard.MaxWorkstreams {
		return
	}
	prNum, prURL := extractPRFromFields(t.prURL, t.branch, t.details)
	out.Workstreams = append(out.Workstreams, coreboard.Workstream{
		ID:           t.id,
		Title:        t.title,
		Phase:        coreboard.WorkstreamReadyForReview,
		OwnedPaths:   nonEmptyPtr(t.ownedPaths),
		Branch:       nonEmptyPtr(t.branch),
		ThreadRef:    firstNonEmptyPtr(t.threadRef, t.owner),
		PRNumber:     prNum,
		PRURL:        prURL,
		Verification: nonEmptyPtr(t.verification),
		ReviewStatus: nonEmptyPtr(t.stage),
		Notes:        nonEmptyPtr(t.details),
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
		ID:           t.id,
		Title:        t.title,
		Phase:        coreboard.WorkstreamMergedAwaitingDeploy,
		OwnedPaths:   nonEmptyPtr(t.ownedPaths),
		Branch:       nonEmptyPtr(t.branch),
		ThreadRef:    firstNonEmptyPtr(t.threadRef, t.owner),
		PRNumber:     prNum,
		PRURL:        prURL,
		Verification: nonEmptyPtr(t.verification),
		Notes:        notes,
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
		ID:         t.id,
		Title:      t.title,
		Phase:      coreboard.WorkstreamBlocked,
		OwnedPaths: nonEmptyPtr(t.ownedPaths),
		Branch:     nonEmptyPtr(t.branch),
		ThreadRef:  firstNonEmptyPtr(t.threadRef, t.owner),
		Notes:      notes,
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
		ID:          t.id,
		Title:       t.title,
		PROrCommit:  firstNonEmptyPtr(t.prURL, t.branch),
		PRNumber:    prNum,
		PRURL:       prURL,
		Notes:       nonEmptyPtr(notesStr),
		CompletedAt: firstNonEmptyPtr(t.completedAt, t.updatedAt),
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
