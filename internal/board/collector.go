//go:build unix

package board

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
)

// CollectorConfig configures local Live Work Board snapshot collection.
type CollectorConfig struct {
	// T3UserdataDir is the path to T3 Code's userdata directory (default ~/.t3/userdata).
	T3UserdataDir string
	// MachineID is the stable machine identifier (normalized via SanitizeMachineSlug).
	MachineID string
	// MachineName is the human-readable machine display name.
	MachineName string
	// SQLite3Bin optionally overrides the sqlite3 binary path.
	SQLite3Bin string
	// SQLiteTimeout is the wall-clock timeout per sqlite3 CLI invocation.
	SQLiteTimeout time.Duration
	// Now optionally overrides wall-clock time (used in deterministic tests).
	Now func() time.Time
}

// DefaultCollectorConfig builds default collector configuration for home and machineName.
func DefaultCollectorConfig(home, machineName string) CollectorConfig {
	display := strings.TrimSpace(machineName)
	if display == "" {
		display = "This machine"
	}
	return CollectorConfig{
		T3UserdataDir: DefaultT3UserdataDir(home),
		MachineID:     coreboard.SanitizeMachineSlug(display),
		MachineName:   display,
		SQLiteTimeout: DefaultSQLiteTimeout,
	}
}

// CollectedBoard bundles a validated MachineReport with its content-addressed
// multi-turn ThreadContext JSON blobs keyed by lowercase SHA-256 hex digest
// and the local project workspace roots observed during collection (in-memory only).
type CollectedBoard struct {
	Report       coreboard.MachineReport
	Contexts     map[string][]byte
	ProjectRoots []string
}

// CollectMachineBoard collects, secret-redacts, and validates this machine's Live Work Board snapshot.
// Degrades gracefully to an empty valid MachineReport when sqlite3 or statev2.sqlite is absent.
func CollectMachineBoard(ctx context.Context, cfg CollectorConfig) (coreboard.MachineReport, error) {
	res, err := CollectMachineBoardWithContexts(ctx, cfg)
	if err != nil {
		return coreboard.MachineReport{}, err
	}
	return res.Report, nil
}

// CollectMachineBoardWithContexts collects, secret-redacts, and validates this machine's
// Live Work Board snapshot along with content-addressed multi-turn ThreadContext blobs.
func CollectMachineBoardWithContexts(ctx context.Context, cfg CollectorConfig) (CollectedBoard, error) {
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	nowUnix := nowFn().Unix()
	var collectedAt uint64
	if nowUnix > 0 {
		collectedAt = uint64(nowUnix)
	}
	machineID := coreboard.SanitizeMachineSlug(cfg.MachineID)
	machineName := strings.TrimSpace(cfg.MachineName)
	if machineName == "" {
		machineName = machineID
	}

	var envID *string
	if id, ok := ReadEnvironmentID(cfg.T3UserdataDir); ok {
		envID = &id
	}
	attDir := AttachmentsDir(cfg.T3UserdataDir)

	snap, found, err := ReadT3Snapshot(ctx, cfg.T3UserdataDir, cfg.SQLite3Bin, cfg.SQLiteTimeout)
	if err != nil {
		return CollectedBoard{}, err
	}
	if !found {
		empty := coreboard.MachineReport{
			SchemaVersion: coreboard.SchemaVersion,
			MachineID:     machineID,
			MachineName:   machineName,
			EnvironmentID: envID,
			CollectedAt:   collectedAt,
			Projects:      []coreboard.Project{},
			Threads:       []coreboard.Thread{},
			WaitingOnYou:  []coreboard.NeedItem{},
			Workstreams:   []coreboard.Workstream{},
			RecentDone:    []coreboard.DoneItem{},
		}
		empty.Sanitize()
		if valErr := empty.Validate(); valErr != nil {
			return CollectedBoard{}, fmt.Errorf("empty board report invalid: %w", valErr)
		}
		return CollectedBoard{Report: empty, Contexts: map[string][]byte{}}, nil
	}

	nowISO := coreboard.UnixSecsToISO8601(collectedAt)
	// Collect active (non-settled, non-archived, non-snoozed) threads FIRST so
	// project boards are strictly gated on live T3 activity and cross-referenced
	// against settled/archived/snoozed threads and coordinators.
	threads, contexts, threadState := collectThreads(&snap, attDir, nowISO)
	bundle := collectProjects(ctx, snap.Projects, &threadState, cfg.SQLite3Bin, cfg.SQLiteTimeout, nowISO)
	coords := assignCoordinators(threads, bundle.projectHasBoard, nowISO)
	waiting := collectWaitingOnYou(threads, snap.WorkflowWaits, &bundle, coords, contexts, machineID, machineName, envID, nowISO)

	report := coreboard.MachineReport{
		SchemaVersion:        coreboard.SchemaVersion,
		MachineID:            machineID,
		MachineName:          machineName,
		EnvironmentID:        envID,
		CollectedAt:          collectedAt,
		RemoteActionsEnabled: false,
		Projects:             bundle.projects,
		Threads:              threads,
		WaitingOnYou:         waiting,
		Workstreams:          bundle.workstreams,
		RecentDone:           bundle.recentDone,
		WorkstreamSummaries:  bundle.workstreamSummaries,
		ActiveLocks:          bundle.activeLocks,
		AgentNotes:           bundle.agentNotes,
	}
	report.Sanitize()
	trimToReportBudget(&report)
	if valErr := report.Validate(); valErr != nil {
		return CollectedBoard{}, fmt.Errorf("assembled board report failed validation: %w", valErr)
	}
	pruneUnreferencedContexts(&report, contexts)
	return CollectedBoard{Report: report, Contexts: contexts, ProjectRoots: bundle.projectRoots}, nil
}

type parsedProjectBoard struct {
	projectID    string
	projectTitle string
	parsed       coreboard.ParsedMarkdown
}

type projectBundle struct {
	projects            []coreboard.Project
	projectRoots        []string
	projectTitles       map[string]string
	projectHasBoard     map[string]bool
	parsedBoards        []parsedProjectBoard
	workstreams         []coreboard.Workstream
	recentDone          []coreboard.DoneItem
	workstreamSummaries []coreboard.WorkstreamSummary
	activeLocks         []coreboard.ActiveLock
	agentNotes          []coreboard.AgentNote
}

type collectedThreadState struct {
	activeCountByProject       map[string]int
	inactiveThreadIDs          map[string]bool
	activeCoordinatorByProject map[string]bool
	inactiveCoordByProject     map[string]bool
}

func isCoordinatorSignal(parentID *string, title string, hasSubagents bool) bool {
	return parentID == nil && (hasSubagents || strings.Contains(strings.ToLower(title), "coordinator"))
}

func threadRefMatchesInactive(ref string, inactive map[string]bool) bool {
	if len(inactive) == 0 {
		return false
	}
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if inactive[trimmed] || inactive[lower] {
		return true
	}
	var candidates []string
	addCandidate := func(tok string) bool {
		if tok == "" {
			return false
		}
		if inactive[tok] {
			return true
		}
		candidates = append(candidates, tok)
		if _, after, ok := strings.Cut(tok, ":"); ok && after != "" {
			if inactive[after] {
				return true
			}
			candidates = append(candidates, after)
		}
		return false
	}
	if _, after, ok := strings.Cut(lower, ":"); ok && after != "" && inactive[after] {
		return true
	}
	for tok := range strings.FieldsFuncSeq(lower, func(r rune) bool {
		return unicode.IsSpace(r) ||
			r == '/' || r == ',' || r == '(' || r == ')' ||
			r == '[' || r == ']' || r == '`' || r == ';' ||
			r == '?' || r == '#' || r == '&' || r == '='
	}) {
		if addCandidate(tok) {
			return true
		}
	}
	for id := range inactive {
		lowID := strings.ToLower(strings.TrimSpace(id))
		if lowID == "" {
			continue
		}
		if lowID == lower || slices.Contains(candidates, lowID) {
			return true
		}
	}
	return false
}

func projectEligibleForBoard(projectID string, state *collectedThreadState) bool {
	if state == nil || state.activeCountByProject[projectID] == 0 {
		return false
	}
	if state.inactiveCoordByProject[projectID] && !state.activeCoordinatorByProject[projectID] {
		return false
	}
	return true
}

func collectProjects(
	ctx context.Context,
	rawProjects []RawProject,
	threadState *collectedThreadState,
	sqlite3Bin string,
	timeout time.Duration,
	nowISO string,
) projectBundle {
	b := projectBundle{
		projects:        []coreboard.Project{},
		projectTitles:   make(map[string]string),
		projectHasBoard: make(map[string]bool),
		workstreams:     []coreboard.Workstream{},
		recentDone:      []coreboard.DoneItem{},
	}
	seen := make(map[string]bool)
	seenRoots := make(map[string]bool)

	for _, raw := range rawProjects {
		if len(b.projects) >= coreboard.MaxProjects || seen[raw.ProjectID] {
			continue
		}
		seen[raw.ProjectID] = true
		if normRoot, ok := normalizeDirPath(raw.WorkspaceRoot); ok && !seenRoots[normRoot] {
			seenRoots[normRoot] = true
			b.projectRoots = append(b.projectRoots, normRoot)
		}

		repoName := filepath.Base(raw.WorkspaceRoot)
		if repoName == "" || repoName == "." || repoName == "/" {
			repoName = raw.Title
		}
		title := strings.TrimSpace(raw.Title)
		if title == "" {
			title = repoName
		}

		var parsed coreboard.ParsedMarkdown
		hasBoard := false
		if projectEligibleForBoard(raw.ProjectID, threadState) {
			parsed, hasBoard = ReadProjectCoordDBAt(ctx, raw.WorkspaceRoot, sqlite3Bin, timeout, nowISO)
			if !hasBoard {
				parsed, hasBoard = ReadProjectBoard(raw.WorkspaceRoot)
			}
		}
		if hasBoard {
			b.projectHasBoard[raw.ProjectID] = true
			keptWaiting := make([]coreboard.WaitingOnYouItem, 0, len(parsed.WaitingOnYou))
			for _, item := range parsed.WaitingOnYou {
				if item.ThreadRef != nil && threadRefMatchesInactive(*item.ThreadRef, threadState.inactiveThreadIDs) {
					continue
				}
				keptWaiting = append(keptWaiting, item)
			}
			parsed.WaitingOnYou = keptWaiting

			for _, ws := range parsed.Workstreams {
				if len(b.workstreams) >= coreboard.MaxWorkstreams {
					break
				}
				if ws.ThreadRef != nil && threadRefMatchesInactive(*ws.ThreadRef, threadState.inactiveThreadIDs) {
					continue
				}
				ws.ProjectID = raw.ProjectID
				b.workstreams = append(b.workstreams, ws)
			}
			for _, done := range parsed.RecentDone {
				if len(b.recentDone) >= coreboard.MaxRecentDone {
					break
				}
				done.ProjectID = raw.ProjectID
				b.recentDone = append(b.recentDone, done)
			}
			for _, sum := range parsed.WorkstreamSummaries {
				if len(b.workstreamSummaries) >= coreboard.MaxWorkstreamSummaries {
					break
				}
				sum.ProjectID = raw.ProjectID
				b.workstreamSummaries = append(b.workstreamSummaries, sum)
			}
			for _, lk := range parsed.ActiveLocks {
				if len(b.activeLocks) >= coreboard.MaxActiveLocks {
					break
				}
				lk.ProjectID = raw.ProjectID
				b.activeLocks = append(b.activeLocks, lk)
			}
			for _, note := range parsed.AgentNotes {
				if len(b.agentNotes) >= coreboard.MaxAgentNotes {
					break
				}
				note.ProjectID = raw.ProjectID
				b.agentNotes = append(b.agentNotes, note)
			}
			b.parsedBoards = append(b.parsedBoards, parsedProjectBoard{
				projectID:    raw.ProjectID,
				projectTitle: title,
				parsed:       parsed,
			})
		}

		b.projectTitles[raw.ProjectID] = title
		b.projects = append(b.projects, coreboard.Project{
			ProjectID:  raw.ProjectID,
			Title:      title,
			RepoName:   repoName,
			HasBoardMd: hasBoard,
		})
	}
	slices.Sort(b.projectRoots)
	return b
}

type threadIndexes struct {
	latestRuns             map[string]string
	subagentCounts         map[string]coreboard.SubagentCounts
	parentsWithActiveChild map[string]bool
	reqsByThread           map[string][]*RawRuntimeRequest
	blockerItemsByThread   map[string][]*RawBlockerTurnItem
	htmlRendersByThread    map[string][]*RawHTMLRender
	assistantByThread      map[string]*RawAssistantMessage
	threadMsgsByThread     map[string][]*RawThreadMessage
}

const maxSubagentAncestorHops = 16

func isEligibleBoardThread(raw *RawThread, nowISO string) bool {
	return coreboard.IsValidT3ID(raw.ThreadID) &&
		!coreboard.IsThreadSettled(raw.SettledOverride, raw.SettledAt, raw.UnsettledAt) &&
		!coreboard.IsActivelySnoozed(raw.SnoozedUntil, nowISO)
}

func indexSnapshot(snap *T3SqliteSnapshot, nowISO string) threadIndexes {
	idx := threadIndexes{
		latestRuns:             make(map[string]string, len(snap.LatestRuns)),
		subagentCounts:         make(map[string]coreboard.SubagentCounts, len(snap.SubagentCounts)),
		parentsWithActiveChild: make(map[string]bool),
		reqsByThread:           make(map[string][]*RawRuntimeRequest),
		blockerItemsByThread:   make(map[string][]*RawBlockerTurnItem),
		htmlRendersByThread:    make(map[string][]*RawHTMLRender),
		assistantByThread:      make(map[string]*RawAssistantMessage, len(snap.AssistantMessages)),
		threadMsgsByThread:     make(map[string][]*RawThreadMessage),
	}
	for _, r := range snap.LatestRuns {
		idx.latestRuns[r.ThreadID] = r.Status
	}
	for _, s := range snap.SubagentCounts {
		idx.subagentCounts[s.ThreadID] = coreboard.SubagentCounts{
			Running:   s.Running,
			Completed: s.Completed,
			Failed:    s.Failed,
			Total:     s.Total,
		}
	}
	eligibleByID := make(map[string]*RawThread, len(snap.Threads))
	for i := range snap.Threads {
		t := &snap.Threads[i]
		if !isEligibleBoardThread(t, nowISO) {
			continue
		}
		if _, exists := eligibleByID[t.ThreadID]; !exists {
			eligibleByID[t.ThreadID] = t
		}
	}
	for i := range snap.Threads {
		child := &snap.Threads[i]
		if !isEligibleBoardThread(child, nowISO) {
			continue
		}
		if runStatus, hasRun := idx.latestRuns[child.ThreadID]; mapRunStatus(runStatus, hasRun) != coreboard.ThreadActive &&
			idx.subagentCounts[child.ThreadID].Running == 0 {
			continue
		}
		visited := map[string]bool{child.ThreadID: true}
		cur := child
		for hops := 0; hops < maxSubagentAncestorHops; hops++ {
			if cur.Relationship != nil && *cur.Relationship != "subagent" {
				break
			}
			if cur.ParentThreadID == nil {
				break
			}
			parentID := *cur.ParentThreadID
			if !coreboard.IsValidT3ID(parentID) || parentID == cur.ThreadID || visited[parentID] {
				break
			}
			parent, ok := eligibleByID[parentID]
			if !ok {
				break
			}
			idx.parentsWithActiveChild[parentID] = true
			visited[parentID] = true
			cur = parent
		}
	}
	for i := range snap.RuntimeRequests {
		req := &snap.RuntimeRequests[i]
		idx.reqsByThread[req.ThreadID] = append(idx.reqsByThread[req.ThreadID], req)
	}
	for i := range snap.BlockerTurnItems {
		item := &snap.BlockerTurnItems[i]
		idx.blockerItemsByThread[item.ThreadID] = append(idx.blockerItemsByThread[item.ThreadID], item)
	}
	for i := range snap.HTMLRenders {
		hr := &snap.HTMLRenders[i]
		idx.htmlRendersByThread[hr.ThreadID] = append(idx.htmlRendersByThread[hr.ThreadID], hr)
	}
	for i := range snap.AssistantMessages {
		m := &snap.AssistantMessages[i]
		idx.assistantByThread[m.ThreadID] = m
	}
	for i := range snap.ThreadMessages {
		m := &snap.ThreadMessages[i]
		idx.threadMsgsByThread[m.ThreadID] = append(idx.threadMsgsByThread[m.ThreadID], m)
	}
	return idx
}

func collectThreads(snap *T3SqliteSnapshot, attDir, nowISO string) ([]coreboard.Thread, map[string][]byte, collectedThreadState) {
	idx := indexSnapshot(snap, nowISO)
	threads := []coreboard.Thread{}
	contexts := make(map[string][]byte)
	seen := make(map[string]bool)
	state := collectedThreadState{
		activeCountByProject:       make(map[string]int),
		inactiveThreadIDs:          make(map[string]bool, len(snap.InactiveThreads)),
		activeCoordinatorByProject: make(map[string]bool),
		inactiveCoordByProject:     make(map[string]bool),
	}

	for i := range snap.InactiveThreads {
		inact := &snap.InactiveThreads[i]
		if !coreboard.IsValidT3ID(inact.ThreadID) {
			continue
		}
		state.inactiveThreadIDs[strings.ToLower(inact.ThreadID)] = true
		if isCoordinatorSignal(inact.ParentThreadID, inact.Title, inact.HasSubagents) {
			state.inactiveCoordByProject[inact.ProjectID] = true
		}
	}

	for i := range snap.Threads {
		raw := &snap.Threads[i]
		if !coreboard.IsValidT3ID(raw.ThreadID) {
			continue
		}
		if !isEligibleBoardThread(raw, nowISO) {
			state.inactiveThreadIDs[strings.ToLower(raw.ThreadID)] = true
			counts := idx.subagentCounts[raw.ThreadID]
			if isCoordinatorSignal(raw.ParentThreadID, raw.Title, counts.Total > 0 || idx.parentsWithActiveChild[raw.ThreadID]) {
				state.inactiveCoordByProject[raw.ProjectID] = true
			}
			continue
		}
		if len(threads) >= coreboard.MaxThreads || seen[raw.ThreadID] {
			continue
		}
		seen[raw.ThreadID] = true
		th := buildBoardThread(raw, &idx, attDir, nowISO, contexts)
		threads = append(threads, th)
		state.activeCountByProject[th.ProjectID]++
		if isCoordinatorSignal(th.ParentThreadID, th.Title, th.SubagentCounts.Total > 0 || idx.parentsWithActiveChild[th.ThreadID]) {
			state.activeCoordinatorByProject[th.ProjectID] = true
		}
	}
	return threads, contexts, state
}

func buildBoardThread(raw *RawThread, idx *threadIndexes, attDir, nowISO string, contexts map[string][]byte) coreboard.Thread {
	tid := raw.ThreadID
	var parentID *string
	if raw.ParentThreadID != nil && coreboard.IsValidT3ID(*raw.ParentThreadID) {
		v := *raw.ParentThreadID
		parentID = &v
	}
	var rootID *string
	if raw.RootThreadID != nil && coreboard.IsValidT3ID(*raw.RootThreadID) {
		v := *raw.RootThreadID
		rootID = &v
	}
	var rel *string
	if raw.Relationship != nil && (*raw.Relationship == "subagent" || *raw.Relationship == "fork") {
		v := *raw.Relationship
		rel = &v
	}
	unsettled := coreboard.IsThreadUnsettled(raw.SettledOverride, raw.SettledAt, raw.UnsettledAt)
	counts := idx.subagentCounts[tid]
	prs := []coreboard.PR{}
	if raw.PullRequestsJSON != nil {
		prs = parsePullRequests(*raw.PullRequestsJSON)
	}
	assistantMsg := idx.assistantByThread[tid]
	threadMsgs := idx.threadMsgsByThread[tid]
	previews := collectThreadPreviews(idx.htmlRendersByThread[tid], assistantMsg, threadMsgs, attDir)
	contextRef := buildThreadContextRef(tid, threadMsgs, contexts)
	blockers := collectThreadBlockers(idx.blockerItemsByThread[tid], idx.reqsByThread[tid])

	status := coreboard.ThreadWaitingOnYou
	if len(blockers) == 0 {
		runStatus, hasRun := idx.latestRuns[tid]
		status = mapRunStatus(runStatus, hasRun)
		if (status == coreboard.ThreadCompleted || status == coreboard.ThreadIdle) &&
			(counts.Running > 0 || idx.parentsWithActiveChild[tid]) {
			status = coreboard.ThreadActive
		}
	}

	var assistantText *string
	if assistantMsg != nil {
		assistantText = assistantMsg.TextTail
	}
	if len(blockers) == 0 &&
		coreboard.ThreadIsQuestionCandidate(status, unsettled, raw.SnoozedUntil, nowISO) &&
		assistantText != nil {
		if q, ok := coreboard.ClassifyAssistantTurn(*assistantText); ok && q != nil {
			var detail *string
			if strings.TrimSpace(q.ContextSnippet) != "" {
				d := q.ContextSnippet
				detail = &d
			}
			choices := q.Choices
			if choices == nil {
				choices = []string{}
			}
			blockers = append(blockers, coreboard.Blocker{
				Kind:           coreboard.BlockerAssistantQuestion,
				Headline:       q.Headline,
				Detail:         detail,
				Choices:        choices,
				CanReplyViaCLI: true,
			})
			status = coreboard.ThreadWaitingOnYou
		}
	}

	var lastSnippet *string
	if assistantText != nil {
		if snip, ok := extractAssistantSnippet(*assistantText); ok {
			lastSnippet = &snip
		}
	}
	isCoordinator := isCoordinatorSignal(parentID, raw.Title, counts.Total > 0 || idx.parentsWithActiveChild[tid])

	return coreboard.Thread{
		ThreadID:             raw.ThreadID,
		ProjectID:            raw.ProjectID,
		Title:                raw.Title,
		ParentThreadID:       parentID,
		RootThreadID:         rootID,
		Relationship:         rel,
		Status:               status,
		Branch:               cloneStrPtr(raw.Branch),
		UpdatedAt:            raw.UpdatedAt,
		Unsettled:            unsettled,
		SnoozedUntil:         cloneStrPtr(raw.SnoozedUntil),
		SubagentCounts:       counts,
		PullRequests:         prs,
		Blockers:             blockers,
		Previews:             previews,
		LastAssistantSnippet: lastSnippet,
		ContextRef:           contextRef,
		IsCoordinator:        isCoordinator,
	}
}

func buildThreadContextRef(threadID string, rawMsgs []*RawThreadMessage, contexts map[string][]byte) *coreboard.ThreadContextRef {
	if len(rawMsgs) == 0 || !coreboard.IsValidT3ID(threadID) {
		return nil
	}
	ordered := slices.Clone(rawMsgs)
	slices.SortFunc(ordered, func(a, b *RawThreadMessage) int {
		if c := cmp.Compare(a.CreatedAt, b.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.MessageID, b.MessageID)
	})
	msgs := make([]coreboard.ThreadContextMessage, 0, len(ordered))
	totalTurns := 0
	for i, m := range ordered {
		if m.TotalTurns > totalTurns {
			totalTurns = m.TotalTurns
		}
		if strings.TrimSpace(m.Text) == "" {
			continue
		}
		id := strings.TrimSpace(m.MessageID)
		if !coreboard.IsValidT3ID(id) {
			id = fmt.Sprintf("msg-%d", i+1)
		}
		msgs = append(msgs, coreboard.ThreadContextMessage{
			ID:        id,
			Role:      m.Role,
			Text:      m.Text,
			CreatedAt: m.CreatedAt,
		})
	}
	if len(msgs) == 0 {
		return nil
	}
	if totalTurns < len(msgs) {
		totalTurns = len(msgs)
	}
	return encodeThreadContext(coreboard.ThreadContext{
		ThreadID:   threadID,
		Messages:   msgs,
		TotalTurns: totalTurns,
	}, contexts)
}

func encodeThreadContext(tc coreboard.ThreadContext, contexts map[string][]byte) *coreboard.ThreadContextRef {
	tc.Sanitize()
	if len(tc.Messages) == 0 || tc.Validate() != nil {
		return nil
	}
	rawJSON, err := json.Marshal(tc)
	if err != nil || len(rawJSON) == 0 || len(rawJSON) > coreboard.MaxThreadContextBytes {
		return nil
	}
	sum := sha256.Sum256(rawJSON)
	shaHex := hex.EncodeToString(sum[:])
	contexts[shaHex] = rawJSON
	return &coreboard.ThreadContextRef{
		SHA256:       shaHex,
		MessageCount: len(tc.Messages),
		ByteLen:      len(rawJSON),
	}
}

func cloneContextRef(ref *coreboard.ThreadContextRef) *coreboard.ThreadContextRef {
	if ref == nil {
		return nil
	}
	cp := *ref
	return &cp
}

func pruneUnreferencedContexts(report *coreboard.MachineReport, contexts map[string][]byte) {
	if len(contexts) == 0 {
		return
	}
	referenced := make(map[string]struct{})
	for _, t := range report.Threads {
		if t.ContextRef != nil {
			referenced[strings.ToLower(t.ContextRef.SHA256)] = struct{}{}
		}
	}
	for _, n := range report.WaitingOnYou {
		if n.ContextRef != nil {
			referenced[strings.ToLower(n.ContextRef.SHA256)] = struct{}{}
		}
	}
	for sha := range contexts {
		if _, ok := referenced[sha]; !ok {
			delete(contexts, sha)
		}
	}
}

func collectThreadPreviews(htmlRenders []*RawHTMLRender, assistantMsg *RawAssistantMessage, threadMsgs []*RawThreadMessage, attDir string) []coreboard.PreviewRef {
	previews := []coreboard.PreviewRef{}
	seen := make(map[string]bool)
	for _, r := range htmlRenders {
		if len(previews) >= coreboard.MaxPreviewsPerItem {
			break
		}
		if p, ok := parseHTMLRenderPreview(r.OutputText, attDir); ok && !seen[p.AttachmentID] {
			seen[p.AttachmentID] = true
			previews = append(previews, p)
		}
	}
	if assistantMsg != nil && assistantMsg.AttachmentsJSON != nil {
		for _, p := range parseImagePreviews(*assistantMsg.AttachmentsJSON, attDir) {
			if len(previews) >= coreboard.MaxPreviewsPerItem {
				break
			}
			if !seen[p.AttachmentID] {
				seen[p.AttachmentID] = true
				previews = append(previews, p)
			}
		}
	}
	// Also scan recent thread messages newest-first so images attached in earlier
	// turns of the same thread are included.
	if threadMsgs != nil {
		for i := len(threadMsgs) - 1; i >= 0 && len(previews) < coreboard.MaxPreviewsPerItem; i-- {
			m := threadMsgs[i]
			if m == nil || m.AttachmentsJSON == nil {
				continue
			}
			for _, p := range parseImagePreviews(*m.AttachmentsJSON, attDir) {
				if len(previews) >= coreboard.MaxPreviewsPerItem {
					break
				}
				if !seen[p.AttachmentID] {
					seen[p.AttachmentID] = true
					previews = append(previews, p)
				}
			}
		}
	}
	return previews
}

func collectThreadBlockers(turnItems []*RawBlockerTurnItem, runtimeReqs []*RawRuntimeRequest) []coreboard.Blocker {
	blockers := []coreboard.Blocker{}
	seenReqIDs := make(map[string]bool)

	for _, item := range turnItems {
		if len(blockers) >= coreboard.MaxBlockersPerThread {
			break
		}
		if b, ok := blockerFromTurnItem(item); ok {
			if b.RequestID != nil {
				seenReqIDs[*b.RequestID] = true
			}
			seenReqIDs[item.TurnItemID] = true
			blockers = append(blockers, b)
		}
	}
	for _, req := range runtimeReqs {
		if len(blockers) >= coreboard.MaxBlockersPerThread {
			break
		}
		if seenReqIDs[req.RuntimeRequestID] {
			continue
		}
		seenReqIDs[req.RuntimeRequestID] = true
		blockers = append(blockers, blockerFromRuntimeRequest(req))
	}
	return blockers
}

func assignCoordinators(threads []coreboard.Thread, projectHasBoard map[string]bool, nowISO string) map[string]string {
	coords := make(map[string]string)
	for i := range threads {
		if !projectHasBoard[threads[i].ProjectID] || coreboard.IsActivelySnoozed(threads[i].SnoozedUntil, nowISO) {
			threads[i].IsCoordinator = false
			continue
		}
		if threads[i].IsCoordinator {
			if _, exists := coords[threads[i].ProjectID]; !exists {
				coords[threads[i].ProjectID] = threads[i].ThreadID
			}
		}
	}
	for i := range threads {
		if !coreboard.IsActivelySnoozed(threads[i].SnoozedUntil, nowISO) &&
			threads[i].ParentThreadID == nil &&
			projectHasBoard[threads[i].ProjectID] {
			if _, exists := coords[threads[i].ProjectID]; !exists {
				threads[i].IsCoordinator = true
				coords[threads[i].ProjectID] = threads[i].ThreadID
			}
		}
	}
	return coords
}

func collectWaitingOnYou(
	threads []coreboard.Thread,
	workflowWaits []RawWorkflowWait,
	bundle *projectBundle,
	projectCoordinator map[string]string,
	contexts map[string][]byte,
	machineID, machineName string,
	envID *string,
	nowISO string,
) []coreboard.NeedItem {
	waiting := []coreboard.NeedItem{}
	threadByID := make(map[string]*coreboard.Thread, len(threads))
	for i := range threads {
		threadByID[threads[i].ThreadID] = &threads[i]
	}

	for i := range threads {
		t := &threads[i]
		if coreboard.IsActivelySnoozed(t.SnoozedUntil, nowISO) {
			continue
		}
		projectTitle := bundle.projectTitles[t.ProjectID]
		if projectTitle == "" {
			projectTitle = t.ProjectID
		}
		for idx, b := range t.Blockers {
			needID := fmt.Sprintf("thread:%s:%d", t.ThreadID, idx)
			if b.RequestID != nil {
				needID = "req:" + *b.RequestID
			}
			ctxSnippet := ""
			if b.Detail != nil {
				ctxSnippet = *b.Detail
			} else if t.LastAssistantSnippet != nil {
				ctxSnippet = *t.LastAssistantSnippet
			}
			choices := slices.Clone(b.Choices)
			if choices == nil {
				choices = []string{}
			}
			previews := slices.Clone(t.Previews)
			if previews == nil {
				previews = []coreboard.PreviewRef{}
			}
			waiting = append(waiting, coreboard.NeedItem{
				ID:               needID,
				MachineID:        machineID,
				MachineName:      machineName,
				ProjectTitle:     projectTitle,
				ThreadID:         t.ThreadID,
				EnvironmentID:    cloneStrPtr(envID),
				Headline:         b.Headline,
				ContextSnippet:   ctxSnippet,
				Kind:             b.Kind,
				Choices:          choices,
				CanReplyViaCLI:   b.CanReplyViaCLI,
				WorkflowRunID:    cloneStrPtr(b.WorkflowRunID),
				WorkflowWaitName: cloneStrPtr(b.WorkflowWaitName),
				Previews:         previews,
				ContextRef:       cloneContextRef(t.ContextRef),
				UpdatedAt:        t.UpdatedAt,
				SourcePriority:   coreboard.NeedsYouPriority(b.Kind),
			})
		}
	}

	for i := range workflowWaits {
		if need, ok := needFromWorkflowWait(&workflowWaits[i], machineID, machineName, envID); ok {
			if t := threadByID[need.ThreadID]; t != nil {
				need.ContextRef = cloneContextRef(t.ContextRef)
				if len(need.Previews) == 0 && len(t.Previews) > 0 {
					need.Previews = slices.Clone(t.Previews)
				}
			} else if coreboard.IsValidT3ID(need.ThreadID) {
				body := strings.TrimSpace(need.ContextSnippet)
				if body == "" {
					body = strings.TrimSpace(need.Headline)
				}
				if body != "" {
					need.ContextRef = encodeThreadContext(coreboard.ThreadContext{
						ThreadID: need.ThreadID,
						Messages: []coreboard.ThreadContextMessage{{
							ID:        "msg-1",
							Role:      "assistant",
							Text:      body,
							CreatedAt: need.UpdatedAt,
						}},
						TotalTurns: 1,
					}, contexts)
				}
			}
			waiting = append(waiting, need)
		}
	}

	for _, pb := range bundle.parsedBoards {
		coordTID := projectCoordinator[pb.projectID]
		canReply := coreboard.IsValidT3ID(coordTID)
		coordThread := threadByID[coordTID]
		for idx, item := range pb.parsed.WaitingOnYou {
			ctxSnippet := ""
			if item.Detail != nil {
				ctxSnippet = *item.Detail
			}
			choices := slices.Clone(item.Choices)
			if choices == nil {
				choices = []string{}
			}
			previews := []coreboard.PreviewRef{}
			var ctxRef *coreboard.ThreadContextRef
			if coordThread != nil {
				ctxRef = cloneContextRef(coordThread.ContextRef)
				if len(coordThread.Previews) > 0 {
					previews = slices.Clone(coordThread.Previews)
				}
			}
			waiting = append(waiting, coreboard.NeedItem{
				ID:             fmt.Sprintf("boardmd:%s:%d", pb.projectID, idx),
				MachineID:      machineID,
				MachineName:    machineName,
				ProjectTitle:   pb.projectTitle,
				ThreadID:       coordTID,
				EnvironmentID:  cloneStrPtr(envID),
				Headline:       item.Headline,
				ContextSnippet: ctxSnippet,
				Kind:           coreboard.BlockerBoardMdWaiting,
				Choices:        choices,
				CanReplyViaCLI: canReply,
				Previews:       previews,
				ContextRef:     ctxRef,
				WorkstreamName: cloneStrPtr(item.WorkstreamName),
				UpdatedAt:      "",
				SourcePriority: coreboard.NeedsYouPriority(coreboard.BlockerBoardMdWaiting),
			})
		}
	}

	slices.SortFunc(waiting, func(a, b coreboard.NeedItem) int {
		if c := cmp.Compare(b.SourcePriority, a.SourcePriority); c != 0 {
			return c
		}
		if c := cmp.Compare(b.UpdatedAt, a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if len(waiting) > coreboard.MaxNeeds {
		waiting = waiting[:coreboard.MaxNeeds]
	}
	return waiting
}

func mapRunStatus(status string, hasRun bool) coreboard.ThreadStatus {
	if !hasRun {
		return coreboard.ThreadIdle
	}
	switch strings.ToLower(status) {
	case "running", "queued", "preparing", "starting", "waiting", "waiting_for_children":
		return coreboard.ThreadActive
	case "completed":
		return coreboard.ThreadCompleted
	case "failed":
		return coreboard.ThreadFailed
	case "archived":
		return coreboard.ThreadArchived
	default:
		return coreboard.ThreadIdle
	}
}

func parsePullRequests(rawJSON string) []coreboard.PR {
	var items []map[string]any
	dec := json.NewDecoder(strings.NewReader(rawJSON))
	dec.UseNumber()
	if err := dec.Decode(&items); err != nil {
		return []coreboard.PR{}
	}
	out := []coreboard.PR{}
	for _, obj := range items {
		if len(out) >= coreboard.MaxPRsPerThread {
			break
		}
		snap, okSnap := obj["snapshot"].(map[string]any)
		if !okSnap {
			snap = nil
		}
		num := jsonUint64(obj["number"])
		url := mapStr(obj, "url")
		if !coreboard.IsSafeHTTPURL(url) {
			url = ""
		}
		repo := mapStr(obj, "repository")
		if num == 0 && url == "" {
			continue
		}
		title := firstMapStr(snap, obj, "title")
		stateStr := strings.ToLower(firstMapStr(snap, obj, "state"))
		state := coreboard.PrOpen
		switch stateStr {
		case "merged":
			state = coreboard.PrMerged
		case "closed":
			state = coreboard.PrClosed
		}
		isDraft := firstMapBool(snap, obj, "isDraft")
		checksStr := strings.ToLower(firstMapStr(snap, obj, "checksState"))
		checks := coreboard.ChecksUnknown
		switch checksStr {
		case "passing", "success":
			checks = coreboard.ChecksPassing
		case "failing", "failure", "error":
			checks = coreboard.ChecksFailing
		case "pending", "in_progress", "queued":
			checks = coreboard.ChecksPending
		}
		rev := nonEmptyPtr(firstMapStr(snap, obj, "reviewDecision"))
		branch := nonEmptyPtr(firstMapStr(snap, obj, "headBranch"))
		out = append(out, coreboard.PR{
			Repository:     repo,
			Number:         num,
			URL:            url,
			Title:          title,
			State:          state,
			IsDraft:        isDraft,
			ChecksState:    checks,
			ReviewDecision: rev,
			HeadBranch:     branch,
		})
	}
	return out
}

func parseHTMLRenderPreview(outputText, attDir string) (coreboard.PreviewRef, bool) {
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(outputText))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return coreboard.PreviewRef{}, false
	}
	hr := parsed
	if nested, ok := parsed["htmlRender"].(map[string]any); ok {
		hr = nested
	}
	attID := strings.TrimSpace(mapStr(hr, "attachmentId"))
	if !coreboard.IsValidAttachmentID(attID) {
		return coreboard.PreviewRef{}, false
	}
	_, sizeBytes, ok := ResolveAttachmentPath(attDir, attID, "html")
	if !ok {
		return coreboard.PreviewRef{}, false
	}
	title := strings.TrimSpace(mapStr(hr, "title"))
	if title == "" {
		title = "HTML preview"
	}
	var height *uint32
	if h := jsonUint64(hr["height"]); h > 0 && h <= uint64(^uint32(0)) {
		hv := uint32(h)
		height = &hv
	}
	mime := "text/html"
	return coreboard.PreviewRef{
		AttachmentID: attID,
		Kind:         coreboard.PreviewHTMLRender,
		Title:        title,
		MIMEType:     &mime,
		Height:       height,
		SizeBytes:    &sizeBytes,
	}, true
}

func parseImagePreviews(attachmentsJSON, attDir string) []coreboard.PreviewRef {
	var items []map[string]any
	if err := json.Unmarshal([]byte(attachmentsJSON), &items); err != nil {
		return nil
	}
	var out []coreboard.PreviewRef
	for _, obj := range items {
		if len(out) >= coreboard.MaxPreviewsPerItem {
			break
		}
		if mapStr(obj, "type") != "image" {
			continue
		}
		id := strings.TrimSpace(mapStr(obj, "id"))
		if !coreboard.IsValidAttachmentID(id) {
			continue
		}
		mime := strings.ToLower(mapStr(obj, "mimeType"))
		var exts []string
		switch mime {
		case "image/png":
			exts = []string{"png"}
		case "image/jpeg", "image/jpg":
			exts = []string{"jpg", "jpeg"}
		case "image/webp":
			exts = []string{"webp"}
		default:
			exts = []string{"png", "jpg", "jpeg", "webp"}
		}
		var matchedExt string
		var sizeBytes uint64
		for _, ext := range exts {
			if _, sz, ok := ResolveAttachmentPath(attDir, id, ext); ok {
				matchedExt = ext
				sizeBytes = sz
				break
			}
		}
		if matchedExt == "" {
			continue
		}
		normMime := "image/png"
		switch matchedExt {
		case "jpg", "jpeg":
			normMime = "image/jpeg"
		case "webp":
			normMime = "image/webp"
		}
		title := strings.TrimSpace(mapStr(obj, "name"))
		if title == "" {
			title = "Image preview"
		}
		out = append(out, coreboard.PreviewRef{
			AttachmentID: id,
			Kind:         coreboard.PreviewImage,
			Title:        title,
			MIMEType:     &normMime,
			SizeBytes:    &sizeBytes,
		})
	}
	return out
}

func firstNonEmpty(candidates []*string, fallback string) string {
	for _, c := range candidates {
		if c != nil && strings.TrimSpace(*c) != "" {
			return strings.TrimSpace(*c)
		}
	}
	return fallback
}

func blockerFromTurnItem(item *RawBlockerTurnItem) (coreboard.Blocker, bool) {
	var reqID *string
	if item.RequestID != nil && coreboard.IsValidT3ID(*item.RequestID) {
		v := *item.RequestID
		reqID = &v
	} else if coreboard.IsValidT3ID(item.TurnItemID) {
		v := item.TurnItemID
		reqID = &v
	}

	switch item.ItemType {
	case "secret_request":
		// NEVER extract or expose any secret value: metadata headline only, never CLI-replyable.
		headline := firstNonEmpty([]*string{item.Title, item.Label}, "Secret requested")
		return coreboard.Blocker{
			Kind:           coreboard.BlockerSecretRequest,
			RequestID:      reqID,
			Headline:       headline,
			Detail:         cloneStrPtr(item.Reason),
			Choices:        []string{},
			CanReplyViaCLI: false,
		}, true
	case "user_input_request":
		var qHead, qDetail *string
		choices := []string{}
		if item.QuestionsJSON != nil {
			qHead, qDetail, choices = extractUserInputQuestion(*item.QuestionsJSON)
		}
		headline := firstNonEmpty([]*string{qHead, item.Title, item.Prompt, item.Reason}, "Input requested")
		detail := qDetail
		if detail == nil {
			detail = cloneStrPtr(item.Reason)
		}
		return coreboard.Blocker{
			Kind:           coreboard.BlockerUserInputRequest,
			RequestID:      reqID,
			Headline:       headline,
			Detail:         detail,
			Choices:        choices,
			CanReplyViaCLI: true,
		}, true
	case "approval_request":
		headline := firstNonEmpty([]*string{item.Title, item.Prompt, item.Reason}, "Approval requested")
		detail := pickDistinctDetail(item.Reason, item.Prompt, headline)
		choices := []string{}
		if item.OptionsJSON != nil {
			choices = extractOptionLabels(*item.OptionsJSON)
		}
		return coreboard.Blocker{
			Kind:           coreboard.BlockerApprovalRequest,
			RequestID:      reqID,
			Headline:       headline,
			Detail:         detail,
			Choices:        choices,
			CanReplyViaCLI: false,
		}, true
	case "link_request":
		headline := firstNonEmpty([]*string{item.Title, item.Hint, item.Reason}, "Link requested")
		detail := pickDistinctDetail(item.Reason, item.Hint, headline)
		return coreboard.Blocker{
			Kind:           coreboard.BlockerLinkRequest,
			RequestID:      reqID,
			Headline:       headline,
			Detail:         detail,
			Choices:        []string{},
			CanReplyViaCLI: false,
		}, true
	default:
		return coreboard.Blocker{}, false
	}
}

func blockerFromRuntimeRequest(req *RawRuntimeRequest) coreboard.Blocker {
	var reqID *string
	if coreboard.IsValidT3ID(req.RuntimeRequestID) {
		v := req.RuntimeRequestID
		reqID = &v
	}
	switch strings.ToLower(req.Kind) {
	case "secret":
		return coreboard.Blocker{
			Kind:           coreboard.BlockerSecretRequest,
			RequestID:      reqID,
			Headline:       firstNonEmpty([]*string{req.Title, req.Label}, "Secret requested"),
			Detail:         cloneStrPtr(req.Reason),
			Choices:        []string{},
			CanReplyViaCLI: false,
		}
	case "user_input":
		var qHead, qDetail *string
		choices := []string{}
		if req.QuestionsJSON != nil {
			qHead, qDetail, choices = extractUserInputQuestion(*req.QuestionsJSON)
		}
		headline := firstNonEmpty([]*string{qHead, req.Title, req.Prompt}, "Input requested")
		detail := qDetail
		if detail == nil {
			detail = cloneStrPtr(req.Reason)
		}
		return coreboard.Blocker{
			Kind:           coreboard.BlockerUserInputRequest,
			RequestID:      reqID,
			Headline:       headline,
			Detail:         detail,
			Choices:        choices,
			CanReplyViaCLI: true,
		}
	case "link":
		return coreboard.Blocker{
			Kind:           coreboard.BlockerLinkRequest,
			RequestID:      reqID,
			Headline:       firstNonEmpty([]*string{req.Title, req.Hint, req.Reason}, "Link requested"),
			Detail:         cloneStrPtr(req.Reason),
			Choices:        []string{},
			CanReplyViaCLI: false,
		}
	default:
		choices := []string{}
		if req.OptionsJSON != nil {
			choices = extractOptionLabels(*req.OptionsJSON)
		}
		return coreboard.Blocker{
			Kind:           coreboard.BlockerApprovalRequest,
			RequestID:      reqID,
			Headline:       firstNonEmpty([]*string{req.Title, req.Prompt, req.Command, req.Reason}, "Approval requested"),
			Detail:         cloneStrPtr(req.Reason),
			Choices:        choices,
			CanReplyViaCLI: false,
		}
	}
}

func pickDistinctDetail(a, b *string, headline string) *string {
	var cand *string
	if a != nil {
		cand = a
	} else if b != nil {
		cand = b
	}
	if cand == nil || *cand == headline {
		return nil
	}
	v := *cand
	return &v
}

func extractUserInputQuestion(rawJSON string) (*string, *string, []string) {
	var questions []map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &questions); err != nil || len(questions) == 0 {
		return nil, nil, []string{}
	}
	first := questions[0]
	headline := firstNonEmptyMapKey(first, "question", "prompt", "header")
	detail := firstNonEmptyMapKey(first, "description", "detail")
	var optVal any
	if v, ok := first["options"]; ok {
		optVal = v
	} else if v, ok := first["choices"]; ok {
		optVal = v
	}
	return headline, detail, extractOptionLabelsValue(optVal)
}

func extractOptionLabels(rawJSON string) []string {
	var val any
	if err := json.Unmarshal([]byte(rawJSON), &val); err != nil {
		return []string{}
	}
	return extractOptionLabelsValue(val)
}

func extractOptionLabelsValue(val any) []string {
	arr, ok := val.([]any)
	if !ok {
		return []string{}
	}
	out := []string{}
	for _, entry := range arr {
		if len(out) >= coreboard.MaxChoices {
			break
		}
		var label string
		switch e := entry.(type) {
		case string:
			label = strings.TrimSpace(e)
		case map[string]any:
			if p := firstNonEmptyMapKey(e, "label", "title", "value", "name"); p != nil {
				label = *p
			}
		}
		if label != "" && !slices.Contains(out, label) {
			out = append(out, label)
		}
	}
	return out
}

func needFromWorkflowWait(wait *RawWorkflowWait, machineID, machineName string, envID *string) (coreboard.NeedItem, bool) {
	if !coreboard.IsValidT3ID(wait.RunID) || !coreboard.IsValidT3ID(wait.WaitName) {
		return coreboard.NeedItem{}, false
	}
	var reqMap map[string]any
	if wait.RequestJSON != nil {
		if err := json.Unmarshal([]byte(*wait.RequestJSON), &reqMap); err != nil {
			reqMap = nil
		}
	}
	headlinePtr := firstNonEmptyMapKey(reqMap, "question", "prompt", "headline", "title")
	headline := ""
	switch {
	case headlinePtr != nil:
		headline = *headlinePtr
	case wait.RunTitle != nil && strings.TrimSpace(*wait.RunTitle) != "":
		headline = strings.TrimSpace(*wait.RunTitle)
	default:
		headline = fmt.Sprintf("Workflow %s waiting on %s", wait.Workflow, wait.WaitName)
	}

	ctxPtr := firstNonEmptyMapKey(reqMap, "detail", "description", "context", "reason")
	ctxSnippet := ""
	if ctxPtr != nil {
		ctxSnippet = *ctxPtr
	} else if wait.RunDetail != nil {
		ctxSnippet = *wait.RunDetail
	}

	choices := []string{}
	if reqMap != nil {
		if v, ok := reqMap["choices"]; ok {
			choices = extractOptionLabelsValue(v)
		} else if v, ok := reqMap["options"]; ok {
			choices = extractOptionLabelsValue(v)
		}
	}

	threadID := wait.RunID
	if wait.InputJSON != nil {
		var inMap map[string]any
		if json.Unmarshal([]byte(*wait.InputJSON), &inMap) == nil {
			if p := firstNonEmptyMapKey(inMap, "threadId", "thread_id"); p != nil && coreboard.IsValidT3ID(*p) {
				threadID = *p
			}
		}
	}
	if threadID == wait.RunID && wait.SubjectKey != nil && coreboard.IsValidT3ID(*wait.SubjectKey) {
		threadID = *wait.SubjectKey
	}

	projectTitle := strings.TrimSpace(wait.Workflow)
	if projectTitle == "" {
		projectTitle = "Workflow"
	}
	runID := wait.RunID
	waitName := wait.WaitName

	return coreboard.NeedItem{
		ID:               fmt.Sprintf("wait:%s:%s", wait.RunID, wait.WaitName),
		MachineID:        machineID,
		MachineName:      machineName,
		ProjectTitle:     projectTitle,
		ThreadID:         threadID,
		EnvironmentID:    cloneStrPtr(envID),
		Headline:         headline,
		ContextSnippet:   ctxSnippet,
		Kind:             coreboard.BlockerWorkflowWait,
		Choices:          choices,
		CanReplyViaCLI:   true,
		WorkflowRunID:    &runID,
		WorkflowWaitName: &waitName,
		Previews:         []coreboard.PreviewRef{},
		UpdatedAt:        wait.OpenedAt,
		SourcePriority:   coreboard.NeedsYouPriority(coreboard.BlockerWorkflowWait),
	}, true
}

func extractAssistantSnippet(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", false
	}
	if len(trimmed) <= coreboard.MaxSnippetBytes {
		return trimmed, true
	}

	start := len(trimmed) - coreboard.MaxSnippetBytes
	for start < len(trimmed) && !utf8.RuneStart(trimmed[start]) {
		start++
	}
	prefix := trimmed[:start]
	tail := trimmed[start:]

	if strings.HasSuffix(prefix, "\n\n") || strings.HasSuffix(prefix, "\r\n\r\n") {
		if cand := strings.TrimSpace(tail); cand != "" {
			return cand, true
		}
	}
	if cand, ok := findAfterParagraphBreak(tail); ok {
		return cand, true
	}
	if cand, ok := findAfterLineBreak(tail); ok {
		return cand, true
	}
	if cand, ok := findAfterSentenceBoundary(tail); ok {
		return cand, true
	}
	if cand, ok := findAfterWhitespace(tail); ok {
		return cand, true
	}
	cand := strings.TrimSpace(tail)
	return cand, cand != ""
}

func findAfterParagraphBreak(s string) (string, bool) {
	a := strings.Index(s, "\r\n\r\n")
	b := strings.Index(s, "\n\n")
	split := -1
	switch {
	case a >= 0 && b >= 0:
		if a <= b {
			split = a + 4
		} else {
			split = b + 2
		}
	case a >= 0:
		split = a + 4
	case b >= 0:
		split = b + 2
	}
	if split < 0 {
		return "", false
	}
	after := strings.TrimSpace(s[split:])
	return after, after != ""
}

func findAfterLineBreak(s string) (string, bool) {
	pos := strings.IndexByte(s, '\n')
	if pos < 0 {
		return "", false
	}
	after := strings.TrimSpace(s[pos+1:])
	return after, after != ""
}

func findAfterSentenceBoundary(s string) (string, bool) {
	for idx, r := range s {
		if r == '.' || r == '?' || r == '!' {
			nextIdx := idx + utf8.RuneLen(r)
			if nextIdx < len(s) {
				nextRune, _ := utf8.DecodeRuneInString(s[nextIdx:])
				if unicode.IsSpace(nextRune) {
					if after := strings.TrimSpace(s[nextIdx:]); after != "" {
						return after, true
					}
				}
			}
		}
	}
	return "", false
}

func findAfterWhitespace(s string) (string, bool) {
	pos := strings.IndexFunc(s, unicode.IsSpace)
	if pos < 0 {
		return "", false
	}
	after := strings.TrimSpace(s[pos:])
	return after, after != ""
}

func trimToReportBudget(report *coreboard.MachineReport) {
	for report.EstimatedBytes() > coreboard.MaxReportBytes {
		switch {
		case len(report.AgentNotes) > 0:
			report.AgentNotes = report.AgentNotes[:len(report.AgentNotes)-1]
		case len(report.ActiveLocks) > 0:
			report.ActiveLocks = report.ActiveLocks[:len(report.ActiveLocks)-1]
		case len(report.WorkstreamSummaries) > 0:
			report.WorkstreamSummaries = report.WorkstreamSummaries[:len(report.WorkstreamSummaries)-1]
		case len(report.RecentDone) > 0:
			report.RecentDone = report.RecentDone[:len(report.RecentDone)-1]
		case len(report.Workstreams) > 0:
			report.Workstreams = report.Workstreams[:len(report.Workstreams)-1]
		default:
			removedIdle := false
			for i := len(report.Threads) - 1; i >= 0; i-- {
				st := report.Threads[i].Status
				if st != coreboard.ThreadActive && st != coreboard.ThreadWaitingOnYou {
					report.Threads = slices.Delete(report.Threads, i, i+1)
					removedIdle = true
					break
				}
			}
			if removedIdle {
				continue
			}
			if len(report.Threads) > 0 {
				report.Threads = report.Threads[:len(report.Threads)-1]
			} else if len(report.WaitingOnYou) > 0 {
				report.WaitingOnYou = report.WaitingOnYou[:len(report.WaitingOnYou)-1]
			} else {
				return
			}
		}
	}
}

func cloneStrPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func nonEmptyPtr(s string) *string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return &t
}

func firstNonEmptyMapKey(m map[string]any, keys ...string) *string {
	if m == nil {
		return nil
	}
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			if t := strings.TrimSpace(s); t != "" {
				return &t
			}
		}
	}
	return nil
}

func firstMapStr(primary, fallback map[string]any, key string) string {
	if primary != nil {
		if s := mapStr(primary, key); s != "" {
			return s
		}
	}
	return mapStr(fallback, key)
}

func firstMapBool(primary, fallback map[string]any, key string) bool {
	if primary != nil {
		if b, ok := primary[key].(bool); ok {
			return b
		}
	}
	if fallback != nil {
		if b, ok := fallback[key].(bool); ok {
			return b
		}
	}
	return false
}

func jsonUint64(v any) uint64 {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		if err == nil && n >= 0 {
			return uint64(n)
		}
	case float64:
		if x >= 0 {
			return uint64(x)
		}
	}
	return 0
}
