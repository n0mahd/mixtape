package webviews

import (
	"fmt"
	"html/template"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// HydratedBoardContext holds the rendered Markdown latest turn and collapsible
// earlier turns for a single hydrated Work Board card or reader sheet.
type HydratedBoardContext struct {
	LatestHTML      template.HTML
	LatestMessageID string
	LatestRole      string
	Earlier         []BoardThreadTurn
	TotalTurns      int
	Truncated       bool
}

// BuildBoardPageInput carries all inputs needed to assemble a BoardPage view
// model identically for both the Mixtape Hub (`/board`) and the local T3 Code
// overlay (`/__mixtape__/board`).
type BuildBoardPageInput struct {
	Page            Page
	Reports         []board.MachineReport
	RecentResults   []board.ActionResult
	ActiveTab       string
	SelectedProject string
	SelectedMachine string
	SelectedFeature string
	RequestedNeed   string
	OpenReaderKey   string
	ThisMachineID   string
	BoardEmbed      bool
	EmbedTheme      string
	BoardEventsURL  string
	HubBoardOrigin  string
	ErrorBanner     string
	Now             time.Time

	// Optional callbacks so callers (such as internal/web) can plug in bounded
	// LRU Markdown/context caches and surface-specific preview URLs.
	RenderMarkdown func(text string) template.HTML
	HydrateContext func(machineID string, ctxRef *board.ThreadContextRef, fallbackText string) HydratedBoardContext
	BuildPreviews  func(machineID string, refs []board.PreviewRef) []BoardPreviewCard
}

// NormalizeEmbedTheme returns "light" or "dark" if raw matches case-insensitively,
// or "" otherwise.
func NormalizeEmbedTheme(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "light":
		return "light"
	case "dark":
		return "dark"
	default:
		return ""
	}
}

// HydrateThreadContext converts a decoded ThreadContext into rendered Markdown
// turns for board.html (shared by both Hub and overlay callers).
func HydrateThreadContext(ctx *board.ThreadContext, now time.Time) HydratedBoardContext {
	if ctx == nil || len(ctx.Messages) == 0 {
		return HydratedBoardContext{}
	}
	latestIdx := len(ctx.Messages) - 1
	for i := len(ctx.Messages) - 1; i >= 0; i-- {
		if ctx.Messages[i].Role == "assistant" {
			latestIdx = i
			break
		}
	}
	latestMsg := ctx.Messages[latestIdx]
	latestHTML := RenderBoardMarkdown(latestMsg.Text)
	var earlier []BoardThreadTurn
	for i, msg := range ctx.Messages {
		if i == latestIdx {
			continue
		}
		roleLabel := "Agent"
		roleClass := "agent"
		if msg.Role == "user" {
			roleLabel = "You"
			roleClass = "user"
		}
		earlier = append(earlier, BoardThreadTurn{
			MessageID: msg.ID,
			RoleLabel: roleLabel,
			RoleClass: roleClass,
			TimeLabel: FormatBoardTimestamp(msg.CreatedAt, now),
			TimeUnix:  ParseBoardTimestampUnix(msg.CreatedAt),
			BodyHTML:  RenderBoardMarkdown(msg.Text),
		})
	}
	totalTurns := ctx.TotalTurns
	if totalTurns < len(ctx.Messages) {
		totalTurns = len(ctx.Messages)
	}
	return HydratedBoardContext{
		LatestHTML:      latestHTML,
		LatestMessageID: latestMsg.ID,
		LatestRole:      latestMsg.Role,
		Earlier:         earlier,
		TotalTurns:      totalTurns,
		Truncated:       ctx.Truncated,
	}
}

// FormatBoardRelTime formats a Unix timestamp (seconds) relative to now.
func FormatBoardRelTime(ts uint64, now time.Time) string {
	if ts == 0 {
		return "never"
	}
	nowSec := now.Unix()
	var nowU uint64
	if nowSec > 0 {
		nowU = uint64(nowSec)
	}
	if ts > nowU {
		return "just now"
	}
	diff := nowU - ts
	switch {
	case diff < 60:
		return "just now"
	case diff < 3600:
		return fmt.Sprintf("%dm ago", diff/60)
	case diff < 86400:
		return fmt.Sprintf("%dh ago", diff/3600)
	default:
		return FormatDay(ts)
	}
}

// ParseBoardTimestampUnix parses an RFC3339 or RFC3339Nano timestamp into
// positive Unix seconds, returning 0 for empty or already-humanized strings.
func ParseBoardTimestampUnix(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		if u := ts.Unix(); u > 0 {
			return u
		}
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		if u := ts.Unix(); u > 0 {
			return u
		}
	}
	return 0
}

// FormatBoardTimestamp formats an RFC3339 timestamp relative to now, returning
// already-humanized strings unchanged.
func FormatBoardTimestamp(raw string, now time.Time) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if u := ParseBoardTimestampUnix(s); u > 0 {
		return FormatBoardRelTime(uint64(u), now)
	}
	return s
}

// BuildBoardPage builds the complete BoardPage view model from machine reports
// and optional hydration/caching callbacks.
func BuildBoardPage(in BuildBoardPageInput) BoardPage {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	activeTab := strings.ToLower(strings.TrimSpace(in.ActiveTab))
	if activeTab != "running" && activeTab != "done" {
		activeTab = "needs"
	}
	selectedProj := strings.TrimSpace(in.SelectedProject)
	if strings.EqualFold(selectedProj, "all") {
		selectedProj = ""
	}
	selectedMach := strings.TrimSpace(in.SelectedMachine)
	if strings.EqualFold(selectedMach, "all") {
		selectedMach = ""
	}
	selectedFeature := board.SlugifyWorkstream(strings.TrimSpace(in.SelectedFeature))
	requestedNeed := strings.TrimSpace(in.RequestedNeed)
	openReaderKey := strings.TrimSpace(in.OpenReaderKey)
	hubBoardOrigin := NormalizeHubOrigin(in.HubBoardOrigin)

	renderMD := in.RenderMarkdown
	if renderMD == nil {
		renderMD = RenderBoardMarkdown
	}
	hydrateCtx := in.HydrateContext
	if hydrateCtx == nil {
		hydrateCtx = func(_ string, _ *board.ThreadContextRef, fallbackText string) HydratedBoardContext {
			return HydratedBoardContext{LatestHTML: renderMD(fallbackText)}
		}
	}
	buildPreviews := in.BuildPreviews
	if buildPreviews == nil {
		buildPreviews = func(string, []board.PreviewRef) []BoardPreviewCard { return nil }
	}

	type needSortable struct {
		priority     uint8
		item         BoardNeedItem
		ctxRef       *board.ThreadContextRef
		previewRefs  []board.PreviewRef
		sharedThread bool
	}

	var (
		needItems        []needSortable
		featureSummaries []BoardFeatureSummary
		seenFeatureSlugs = map[string]struct{}{}
		featureTitleBySl = map[string]string{}
		activeLocks      []BoardActiveLock
		agentNotes       []BoardAgentNote
		readyToDeploy    []BoardWorkstreamRow
		workingRows      []BoardWorkstreamRow
		upNextRows       []BoardWorkstreamRow
		runningThreads   []BoardThreadItem
		done             []BoardDoneItem
		machineRows      []BoardMachineRow
		recentResults    []BoardReplyResult
		projNames        []string
		seenProj         = map[string]struct{}{}
		machOptions      = []BoardFilterOption{{Value: "", Label: "All machines", Selected: selectedMach == ""}}
		totalNeedsCount  int
		liveMachines     int
	)

	reports := make([]board.MachineReport, len(in.Reports))
	copy(reports, in.Reports)
	sort.Slice(reports, func(i, j int) bool {
		return strings.ToLower(reports[i].MachineName) < strings.ToLower(reports[j].MachineName)
	})

	for _, rep := range reports {
		freshClass, freshLabel := boardMachineFreshness(rep.CollectedAt, now)
		if freshClass == "live" {
			liveMachines++
		}
		isThisMachine := in.ThisMachineID != "" && in.ThisMachineID == rep.MachineID
		repEnvID := ""
		if rep.EnvironmentID != nil {
			repEnvID = strings.TrimSpace(*rep.EnvironmentID)
		}
		machOptions = append(machOptions, BoardFilterOption{
			Value:    rep.MachineID,
			Label:    rep.MachineName,
			Selected: strings.EqualFold(selectedMach, rep.MachineID),
		})
		var lastSeenUnix int64
		if rep.CollectedAt > 0 && rep.CollectedAt <= 1<<62 {
			lastSeenUnix = int64(rep.CollectedAt) // #nosec G115 -- bounded above
		}
		machineRows = append(machineRows, BoardMachineRow{
			MachineID:            rep.MachineID,
			MachineName:          rep.MachineName,
			FreshnessClass:       freshClass,
			FreshnessLabel:       freshLabel,
			LastSeen:             FormatBoardRelTime(rep.CollectedAt, now),
			LastSeenUnix:         lastSeenUnix,
			ProjectsCount:        len(rep.Projects),
			ThreadsCount:         len(rep.Threads),
			RemoteActionsEnabled: rep.RemoteActionsEnabled,
			IsThisMachine:        isThisMachine,
		})

		projTitle := map[string]string{}
		for _, p := range rep.Projects {
			title := strings.TrimSpace(p.Title)
			if title == "" {
				title = p.ProjectID
			}
			projTitle[p.ProjectID] = title
			key := strings.ToLower(title)
			if _, ok := seenProj[key]; !ok {
				seenProj[key] = struct{}{}
				projNames = append(projNames, title)
			}
		}

		threadByID := make(map[string]board.Thread, len(rep.Threads))
		for _, th := range rep.Threads {
			threadByID[th.ThreadID] = th
		}

		machOK := boardMatchesMachine(selectedMach, rep.MachineID)

		// Feature roll-up summaries (Level 1 on Running tab — ONLY when coord.db roll-ups exist)
		for _, sum := range rep.WorkstreamSummaries {
			pTitle := projTitle[sum.ProjectID]
			if pTitle == "" {
				pTitle = sum.ProjectID
			}
			if !machOK || !boardMatchesProject(selectedProj, pTitle, sum.ProjectID) {
				continue
			}
			if sum.TotalCount == 0 {
				continue
			}
			title := humanizeFeatureTitle(sum.Title)
			if title == "" {
				continue
			}
			slug := board.SlugifyWorkstream(title)
			if slug == "" {
				slug = board.SlugifyWorkstream(sum.Slug)
			}
			if _, dup := seenFeatureSlugs[slug]; dup {
				continue
			}
			seenFeatureSlugs[slug] = struct{}{}
			featureTitleBySl[slug] = title
			stLabel, stTone := boardSummaryStatusMeta(sum.Status)
			featureSummaries = append(featureSummaries, BoardFeatureSummary{
				Slug:        slug,
				Title:       title,
				StatusLabel: stLabel,
				Tone:        stTone,
				DoneCount:   int(sum.DoneCount),
				TotalCount:  int(sum.TotalCount),
				Selected:    selectedFeature != "" && selectedFeature == slug,
			})
		}

		// Active unexpired locks (Activity drawer -> Busy right now)
		for _, lk := range rep.ActiveLocks {
			pTitle := projTitle[lk.ProjectID]
			if pTitle == "" {
				pTitle = lk.ProjectID
			}
			if !machOK || !boardMatchesProject(selectedProj, pTitle, lk.ProjectID) {
				continue
			}
			ttlLabel, expUnix, active := formatLockTTL(lk.ExpiresAt, now)
			if !active {
				continue
			}
			fullRes, shortRes := humanizeLockResource(lk.Resource)
			taskLbl := strings.TrimSpace(lk.TaskTitle)
			if taskLbl == "" {
				taskLbl = "in use"
			}
			activeLocks = append(activeLocks, BoardActiveLock{
				ResourceLabel: fullRes,
				ShortLabel:    shortRes,
				TaskLabel:     taskLbl,
				TTLLabel:      ttlLabel,
				ExpiresUnix:   expUnix,
			})
		}

		// Secret-redacted Agent notes (Activity drawer -> Agent notes)
		for _, note := range rep.AgentNotes {
			pTitle := projTitle[note.ProjectID]
			if pTitle == "" {
				pTitle = note.ProjectID
			}
			if !machOK || !boardMatchesProject(selectedProj, pTitle, note.ProjectID) {
				continue
			}
			segs := splitMaskedNoteBody(note.Message)
			if len(segs) == 0 {
				continue
			}
			agentNotes = append(agentNotes, BoardAgentNote{
				TopicLabel: humanizeNoteTopic(note.Kind, note.Topic),
				TimeLabel:  FormatBoardTimestamp(note.CreatedAt, now),
				TimeUnix:   ParseBoardTimestampUnix(note.CreatedAt),
				Segments:   segs,
				Redacted:   note.Redacted,
			})
		}

		linkedThreads := map[string]struct{}{}
		for wsIdx, ws := range rep.Workstreams {
			pTitle := projTitle[ws.ProjectID]
			if pTitle == "" {
				pTitle = ws.ProjectID
			}
			if ws.ThreadRef != nil && *ws.ThreadRef != "" {
				linkedThreads[*ws.ThreadRef] = struct{}{}
			}
			if !machOK || !boardMatchesProject(selectedProj, pTitle, ws.ProjectID) {
				continue
			}
			branch := ""
			if ws.Branch != nil {
				branch = *ws.Branch
			}
			verification := ""
			if ws.Verification != nil {
				verification = strings.TrimSpace(*ws.Verification)
			}
			notes := ""
			if ws.Notes != nil {
				notes = cleanBoardWorkstreamNotes(*ws.Notes)
			}
			var featureSlug, featureTitle string
			if ws.WorkstreamName != nil && strings.TrimSpace(*ws.WorkstreamName) != "" {
				featureTitle = humanizeFeatureTitle(*ws.WorkstreamName)
				featureSlug = board.SlugifyWorkstream(featureTitle)
			}
			var prURL string
			var prNum *int
			if ws.PRURL != nil && board.IsSafeHTTPURL(*ws.PRURL) {
				prURL = *ws.PRURL
			}
			if ws.PRNumber != nil && *ws.PRNumber > 0 && *ws.PRNumber <= 1_000_000_000 {
				n := int(*ws.PRNumber) // #nosec G115 -- bounded above
				prNum = &n
			}

			readerKey := fmt.Sprintf("item:%s:%d", rep.MachineID, wsIdx)
			hydrateThisReader := openReaderKey != "" && openReaderKey == readerKey

			var (
				threadID     string
				subagentsLbl string
				updatedLbl   string
				updatedUnix  int64
				hydrated     HydratedBoardContext
				previews     []BoardPreviewCard
			)
			if ws.ThreadRef != nil {
				if th, ok := threadByID[*ws.ThreadRef]; ok {
					threadID = th.ThreadID
					subagentsLbl = formatBoardSubagents(th.SubagentCounts)
					updatedLbl = FormatBoardTimestamp(th.UpdatedAt, now)
					updatedUnix = ParseBoardTimestampUnix(th.UpdatedAt)
					if branch == "" && th.Branch != nil {
						branch = *th.Branch
					}
					if prURL == "" {
						prURL, prNum = boardFirstPR(th.PullRequests)
					}
					if hydrateThisReader {
						fallback := notes
						if th.LastAssistantSnippet != nil && strings.TrimSpace(*th.LastAssistantSnippet) != "" {
							fallback = *th.LastAssistantSnippet
						}
						hydrated = hydrateCtx(rep.MachineID, th.ContextRef, fallback)
						previews = buildPreviews(rep.MachineID, th.Previews)
					}
				}
			}
			if hydrateThisReader && hydrated.LatestHTML == "" && notes != "" {
				hydrated.LatestHTML = renderMD(notes)
			}

			row := BoardWorkstreamRow{
				ReaderKey:            readerKey,
				ID:                   ws.ID,
				MachineID:            rep.MachineID,
				MachineName:          rep.MachineName,
				ProjectSlug:          pTitle,
				ProjectTitle:         pTitle,
				FeatureSlug:          featureSlug,
				FeatureTitle:         featureTitle,
				Title:                StripInlineMarkdown(ws.Title),
				PhaseClass:           string(ws.Phase),
				LEDClass:             "pulse",
				StatusTone:           "decision",
				StatusLabel:          "Working now",
				Branch:               branch,
				Verification:         verification,
				Notes:                notes,
				PRURL:                prURL,
				PRNumber:             prNum,
				SubagentsLabel:       subagentsLbl,
				UpdatedLabel:         updatedLbl,
				UpdatedUnix:          updatedUnix,
				ThreadID:             threadID,
				EnvironmentID:        repEnvID,
				LatestMessageID:      hydrated.LatestMessageID,
				LatestMessageRole:    hydrated.LatestRole,
				LatestMessageHTML:    hydrated.LatestHTML,
				EarlierMessages:      hydrated.Earlier,
				TotalTurns:           hydrated.TotalTurns,
				Truncated:            hydrated.Truncated,
				Previews:             previews,
				RemoteActionsEnabled: rep.RemoteActionsEnabled,
				IsThisMachine:        isThisMachine,
				HubURL:               boardHubReaderURL(hubBoardOrigin, readerKey),
			}
			switch ws.Phase {
			case board.WorkstreamMergedAwaitingDeploy:
				row.LEDClass = "warn"
				row.StatusTone = "approval"
				row.StatusLabel = "Ready to deploy"
				readyToDeploy = append(readyToDeploy, row)
			case board.WorkstreamBlocked:
				row.LEDClass = "idle"
				row.StatusTone = "quiet"
				row.StatusLabel = "Up next"
				upNextRows = append(upNextRows, row)
			case board.WorkstreamReadyForReview:
				row.LEDClass = "pulse"
				row.StatusTone = "decision"
				row.StatusLabel = "Ready for review"
				workingRows = append(workingRows, row)
			case board.WorkstreamDone:
				// Completed workstreams belong in Done -> Shipped & live.
			case board.WorkstreamWorking:
				row.LEDClass = "pulse"
				row.StatusTone = "decision"
				row.StatusLabel = "Working now"
				workingRows = append(workingRows, row)
			default:
				row.LEDClass = "pulse"
				row.StatusTone = "decision"
				row.StatusLabel = "Working now"
				workingRows = append(workingRows, row)
			}
		}

		for _, th := range rep.Threads {
			if th.Status == board.ThreadArchived {
				continue
			}
			if _, alreadyInWS := linkedThreads[th.ThreadID]; alreadyInWS {
				continue
			}
			pTitle := projTitle[th.ProjectID]
			if pTitle == "" {
				pTitle = th.ProjectID
			}
			if !machOK || !boardMatchesProject(selectedProj, pTitle, th.ProjectID) {
				continue
			}
			branch := ""
			if th.Branch != nil {
				branch = *th.Branch
			}
			prURL, prNum := boardFirstPR(th.PullRequests)
			readerKey := fmt.Sprintf("thr:%s:%s", rep.MachineID, th.ThreadID)
			var (
				hydrated HydratedBoardContext
				previews []BoardPreviewCard
			)
			if openReaderKey != "" && openReaderKey == readerKey {
				fallback := ""
				if th.LastAssistantSnippet != nil {
					fallback = *th.LastAssistantSnippet
				}
				hydrated = hydrateCtx(rep.MachineID, th.ContextRef, fallback)
				previews = buildPreviews(rep.MachineID, th.Previews)
			}
			statusClass, ledClass, tone, statusLabel := boardThreadStatusMeta(effectiveBoardThreadStatus(th))
			runningThreads = append(runningThreads, BoardThreadItem{
				ReaderKey:            readerKey,
				ThreadID:             th.ThreadID,
				MachineID:            rep.MachineID,
				MachineName:          rep.MachineName,
				ProjectSlug:          pTitle,
				ProjectTitle:         pTitle,
				Title:                StripInlineMarkdown(th.Title),
				StatusClass:          statusClass,
				LEDClass:             ledClass,
				StatusTone:           tone,
				StatusLabel:          statusLabel,
				Branch:               branch,
				UpdatedLabel:         FormatBoardTimestamp(th.UpdatedAt, now),
				UpdatedUnix:          ParseBoardTimestampUnix(th.UpdatedAt),
				PRURL:                prURL,
				PRNumber:             prNum,
				SubagentsLabel:       formatBoardSubagents(th.SubagentCounts),
				EnvironmentID:        repEnvID,
				LatestMessageID:      hydrated.LatestMessageID,
				LatestMessageRole:    hydrated.LatestRole,
				LatestMessageHTML:    hydrated.LatestHTML,
				EarlierMessages:      hydrated.Earlier,
				TotalTurns:           hydrated.TotalTurns,
				Truncated:            hydrated.Truncated,
				Previews:             previews,
				RemoteActionsEnabled: rep.RemoteActionsEnabled,
				IsThisMachine:        isThisMachine,
				HubURL:               boardHubReaderURL(hubBoardOrigin, readerKey),
			})
		}

		for idx, d := range rep.RecentDone {
			pTitle := projTitle[d.ProjectID]
			if pTitle == "" {
				pTitle = d.ProjectID
			}
			if !machOK || !boardMatchesProject(selectedProj, pTitle, d.ProjectID) {
				continue
			}
			completedAt := ""
			var completedUnix int64
			if d.CompletedAt != nil {
				completedAt = FormatBoardTimestamp(*d.CompletedAt, now)
				completedUnix = ParseBoardTimestampUnix(*d.CompletedAt)
			}
			prOrCommit := ""
			if d.PROrCommit != nil {
				prOrCommit = *d.PROrCommit
			} else if d.PRNumber != nil && *d.PRNumber > 0 {
				prOrCommit = fmt.Sprintf("PR #%d", *d.PRNumber)
			}
			if strings.HasPrefix(prOrCommit, "https://") && d.PRNumber != nil && *d.PRNumber > 0 {
				prOrCommit = fmt.Sprintf("PR #%d", *d.PRNumber)
			}
			prURL := ""
			if d.PRURL != nil && board.IsSafeHTTPURL(*d.PRURL) {
				prURL = *d.PRURL
			}
			var featureSlug, featureTitle string
			if d.WorkstreamName != nil && strings.TrimSpace(*d.WorkstreamName) != "" {
				featureTitle = humanizeFeatureTitle(*d.WorkstreamName)
				featureSlug = board.SlugifyWorkstream(featureTitle)
			}
			rawNotes := ""
			if d.Notes != nil {
				rawNotes = *d.Notes
			}
			releaseLabel, verification := parseBoardDoneDetails(rawNotes)
			doneKey := fmt.Sprintf("done:%s:%d", rep.MachineID, idx)
			done = append(done, BoardDoneItem{
				ReaderKey:     doneKey,
				ProjectSlug:   pTitle,
				ProjectTitle:  pTitle,
				FeatureSlug:   featureSlug,
				FeatureTitle:  featureTitle,
				MachineID:     rep.MachineID,
				MachineName:   rep.MachineName,
				Title:         StripInlineMarkdown(d.Title),
				ReleaseLabel:  releaseLabel,
				Verification:  StripInlineMarkdown(verification),
				PRURL:         prURL,
				PROrCommit:    prOrCommit,
				CompletedAt:   completedAt,
				CompletedUnix: completedUnix,
			})
		}

		threadNeedCount := make(map[string]int, len(rep.WaitingOnYou))
		for _, item := range rep.WaitingOnYou {
			if item.ThreadID != "" {
				threadNeedCount[item.ThreadID]++
			}
		}

		for _, item := range rep.WaitingOnYou {
			totalNeedsCount++
			pTitle := strings.TrimSpace(item.ProjectTitle)
			if pTitle != "" {
				key := strings.ToLower(pTitle)
				if _, ok := seenProj[key]; !ok {
					seenProj[key] = struct{}{}
					projNames = append(projNames, pTitle)
				}
			}
			if !machOK || !boardMatchesProject(selectedProj, pTitle, "") {
				continue
			}

			var (
				branch         string
				prURL          string
				prNum          *int
				subagentsLbl   string
				ctxRef         = item.ContextRef
				linkedPreviews []board.PreviewRef
			)
			if item.ThreadID != "" {
				if th, ok := threadByID[item.ThreadID]; ok {
					if th.Branch != nil {
						branch = *th.Branch
					}
					prURL, prNum = boardFirstPR(th.PullRequests)
					subagentsLbl = formatBoardSubagents(th.SubagentCounts)
					if ctxRef == nil && th.ContextRef != nil {
						ctxRef = th.ContextRef
					}
					linkedPreviews = th.Previews
				}
			}

			previewRefs := item.Previews
			if len(previewRefs) == 0 && len(linkedPreviews) > 0 {
				previewRefs = linkedPreviews
			}

			localOnly := boardLocalOnlyReason(item.Kind)
			if localOnly == "" && !item.CanReplyViaCLI && item.Kind != board.BlockerWorkflowWait {
				localOnly = fmt.Sprintf("Open in T3 Code on %s to respond to this item.", rep.MachineName)
			}
			wfRun := ""
			if item.WorkflowRunID != nil {
				wfRun = *item.WorkflowRunID
			}
			wfWait := ""
			if item.WorkflowWaitName != nil {
				wfWait = *item.WorkflowWaitName
			}
			var featureSlug, featureTitle string
			if item.WorkstreamName != nil && strings.TrimSpace(*item.WorkstreamName) != "" {
				featureTitle = humanizeFeatureTitle(*item.WorkstreamName)
				featureSlug = board.SlugifyWorkstream(featureTitle)
			}

			envID := repEnvID
			if item.EnvironmentID != nil && strings.TrimSpace(*item.EnvironmentID) != "" {
				envID = strings.TrimSpace(*item.EnvironmentID)
			}

			needItems = append(needItems, needSortable{
				priority:     item.SourcePriority,
				ctxRef:       ctxRef,
				previewRefs:  previewRefs,
				sharedThread: item.ThreadID != "" && threadNeedCount[item.ThreadID] > 1,
				item: BoardNeedItem{
					ID:                   item.ID,
					ProjectSlug:          pTitle,
					ProjectTitle:         pTitle,
					FeatureSlug:          featureSlug,
					FeatureTitle:         featureTitle,
					MachineID:            rep.MachineID,
					MachineName:          rep.MachineName,
					KindLabel:            boardBlockerKindLabel(item.Kind),
					KindClass:            boardBlockerKindClass(item.Kind),
					UpdatedLabel:         FormatBoardTimestamp(item.UpdatedAt, now),
					UpdatedUnix:          ParseBoardTimestampUnix(item.UpdatedAt),
					Headline:             StripInlineMarkdown(item.Headline),
					ContextSnippet:       item.ContextSnippet,
					EnvironmentID:        envID,
					Branch:               branch,
					PRURL:                prURL,
					PRNumber:             prNum,
					SubagentsLabel:       subagentsLbl,
					IsLocalOnlyKind:      localOnly != "",
					LocalOnlyReason:      localOnly,
					IsWorkflowWait:       item.Kind == board.BlockerWorkflowWait,
					WorkflowRunID:        wfRun,
					WorkflowWaitName:     wfWait,
					RemoteActionsEnabled: rep.RemoteActionsEnabled,
					IsThisMachine:        isThisMachine,
					ThreadID:             item.ThreadID,
					Choices:              item.Choices,
					HubURL:               boardHubNeedURL(hubBoardOrigin, item.ID),
				},
			})
		}
	}

	for _, res := range in.RecentResults {
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			if res.OK {
				msg = "Reply delivered"
			} else {
				msg = "Could not deliver reply"
			}
		}
		var whenUnix int64
		if res.FinishedAt > 0 && res.FinishedAt <= 1<<62 {
			whenUnix = int64(res.FinishedAt) // #nosec G115 -- bounded above
		}
		recentResults = append(recentResults, BoardReplyResult{
			OK:       res.OK,
			Message:  msg,
			When:     FormatBoardRelTime(res.FinishedAt, now),
			WhenUnix: whenUnix,
		})
	}

	sort.SliceStable(needItems, func(i, j int) bool {
		if needItems[i].priority != needItems[j].priority {
			return needItems[i].priority < needItems[j].priority
		}
		if needItems[i].item.MachineName != needItems[j].item.MachineName {
			return strings.ToLower(needItems[i].item.MachineName) < strings.ToLower(needItems[j].item.MachineName)
		}
		return needItems[i].item.ID < needItems[j].item.ID
	})
	activeNeedIdx := -1
	if len(needItems) > 0 {
		activeNeedIdx = 0
		if requestedNeed != "" {
			for i := range needItems {
				if needItems[i].item.ID == requestedNeed {
					activeNeedIdx = i
					break
				}
			}
		}
	}
	activeNeedID := ""
	needs := make([]BoardNeedItem, 0, len(needItems))
	for i := range needItems {
		n := &needItems[i]
		if i == activeNeedIdx {
			activeNeedID = n.item.ID
			n.item.Hydrated = true
			n.item.Previews = buildPreviews(n.item.MachineID, n.previewRefs)
			hydrated := hydrateCtx(n.item.MachineID, n.ctxRef, n.item.ContextSnippet)
			// When multiple Needs-you items share one thread, prioritize this specific
			// item's own snippet as the primary prompt and tuck the shared thread's
			// messages into Earlier in thread so cards never look like duplicate copies.
			if n.sharedThread && strings.TrimSpace(n.item.ContextSnippet) != "" {
				snippetHTML := renderMD(n.item.ContextSnippet)
				if snippetHTML != hydrated.LatestHTML {
					if hydrated.LatestHTML != "" {
						hydrated.Earlier = append(hydrated.Earlier, BoardThreadTurn{
							MessageID: hydrated.LatestMessageID,
							RoleLabel: "Thread context",
							RoleClass: "assistant",
							TimeLabel: n.item.UpdatedLabel,
							TimeUnix:  n.item.UpdatedUnix,
							BodyHTML:  hydrated.LatestHTML,
						})
					}
					hydrated.LatestHTML = snippetHTML
					hydrated.LatestMessageID = ""
					hydrated.LatestRole = ""
				}
			}
			n.item.LatestMessageID = hydrated.LatestMessageID
			n.item.LatestMessageRole = hydrated.LatestRole
			n.item.LatestMessageHTML = hydrated.LatestHTML
			n.item.EarlierMessages = hydrated.Earlier
			n.item.TotalTurns = hydrated.TotalTurns
			n.item.Truncated = hydrated.Truncated
		}
		needs = append(needs, n.item)
	}

	sort.Slice(projNames, func(i, j int) bool {
		return strings.ToLower(projNames[i]) < strings.ToLower(projNames[j])
	})
	projOptions := make([]BoardFilterOption, 0, len(projNames)+1)
	projOptions = append(projOptions, BoardFilterOption{
		Value:    "",
		Label:    "All projects",
		Selected: selectedProj == "",
	})
	for _, name := range projNames {
		projOptions = append(projOptions, BoardFilterOption{
			Value:    name,
			Label:    name,
			Selected: strings.EqualFold(selectedProj, name),
		})
	}

	selectedFeatureTitle := featureTitleBySl[selectedFeature]
	if selectedFeatureTitle == "" {
		selectedFeature = ""
	}

	activityBusyLabel := ""
	if len(activeLocks) > 0 {
		activityBusyLabel = activeLocks[0].ShortLabel + " busy"
	}

	embedTheme := NormalizeEmbedTheme(in.EmbedTheme)
	page := in.Page
	page.Embed = in.BoardEmbed
	page.EmbedTheme = embedTheme
	if len(machineRows) == 0 {
		page.Totals = "No machines reporting yet"
	} else {
		page.Totals = fmt.Sprintf("%s · %d live", Plural(len(machineRows), "machine", "machines"), liveMachines)
	}

	return BoardPage{
		Page:                 page,
		BoardEmbed:           in.BoardEmbed,
		EmbedTheme:           embedTheme,
		BoardEventsURL:       strings.TrimSpace(in.BoardEventsURL),
		HubBoardOrigin:       hubBoardOrigin,
		ErrorBanner:          strings.TrimSpace(in.ErrorBanner),
		ActiveTab:            activeTab,
		ProjectOptions:       projOptions,
		MachineOptions:       machOptions,
		SelectedProject:      selectedProj,
		SelectedMachine:      selectedMach,
		SelectedFeature:      selectedFeature,
		SelectedFeatureTitle: selectedFeatureTitle,
		ActiveNeedID:         activeNeedID,
		OpenReaderKey:        openReaderKey,
		MultiMachine:         len(machineRows) > 1,
		MultiProject:         len(projNames) > 1 && selectedProj == "",
		TotalNeedsCount:      totalNeedsCount,
		FeatureSummaries:     featureSummaries,
		ActiveLocks:          activeLocks,
		AgentNotes:           agentNotes,
		ActivityBusyLabel:    activityBusyLabel,
		Needs:                needs,
		ReadyToDeploy:        readyToDeploy,
		WorkingRows:          workingRows,
		RunningThreads:       runningThreads,
		UpNext:               upNextRows,
		Done:                 done,
		Machines:             machineRows,
		RecentResults:        recentResults,
	}
}

func boardHubNeedURL(hubOrigin, needID string) string {
	if hubOrigin == "" || strings.TrimSpace(needID) == "" {
		return ""
	}
	return hubOrigin + "/board?need=" + url.QueryEscape(strings.TrimSpace(needID))
}

func boardHubReaderURL(hubOrigin, readerKey string) string {
	if hubOrigin == "" || strings.TrimSpace(readerKey) == "" {
		return ""
	}
	return hubOrigin + "/board?tab=running&reader=" + url.QueryEscape(strings.TrimSpace(readerKey))
}

func isItalicOpenBoundary(s string, i int) bool {
	if i == 0 {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(s[:i])
	return unicode.IsSpace(prev) || strings.ContainsRune("([{\"'“‘—–·>", prev)
}

func isItalicCloseBoundary(s string, j int) bool {
	if j+1 >= len(s) {
		return true
	}
	next, size := utf8.DecodeRuneInString(s[j+1:])
	if unicode.IsSpace(next) || strings.ContainsRune(")]}\"'”’!?,;:—–·…", next) {
		return true
	}
	if next == '.' {
		if j+1+size >= len(s) {
			return true
		}
		afterDot, _ := utf8.DecodeRuneInString(s[j+1+size:])
		return unicode.IsSpace(afterDot) || strings.ContainsRune(")]}\"'”’!?,;:—–·…", afterDot)
	}
	return false
}

// StripInlineMarkdown removes inline Markdown syntax (links, backticks, bold,
// and word-bounded italics) for clean single-line Work Board titles and headlines.
func StripInlineMarkdown(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for {
		openBr := strings.IndexByte(s, '[')
		if openBr < 0 {
			break
		}
		mid := strings.Index(s[openBr+1:], "](")
		if mid < 0 {
			break
		}
		mid += openBr + 1
		closeParen := strings.IndexByte(s[mid+2:], ')')
		if closeParen < 0 {
			break
		}
		closeParen += mid + 2
		label := s[openBr+1 : mid]
		s = s[:openBr] + label + s[closeParen+1:]
	}
	s = strings.ReplaceAll(s, "```", "")
	s = strings.ReplaceAll(s, "`", "")
	for {
		start := strings.Index(s, "**")
		if start < 0 {
			break
		}
		end := strings.Index(s[start+2:], "**")
		if end < 0 {
			break
		}
		end += start + 2
		s = s[:start] + s[start+2:end] + s[end+2:]
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '*' && i+1 < len(s) && s[i+1] != ' ' && s[i+1] != '\t' && s[i+1] != '*' && isItalicOpenBoundary(s, i) {
			end := -1
			for j := i + 1; j < len(s); j++ {
				if s[j] == '*' {
					if s[j-1] != ' ' && s[j-1] != '\t' && s[j-1] != '*' && isItalicCloseBoundary(s, j) {
						end = j
					}
					break
				}
			}
			if end > i+1 {
				b.WriteString(s[i+1 : end])
				i = end + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return strings.TrimSpace(b.String())
}

func boardBlockerKindLabel(kind board.BlockerKind) string {
	switch kind {
	case board.BlockerApprovalRequest:
		return "Approval"
	case board.BlockerUserInputRequest:
		return "Question"
	case board.BlockerSecretRequest:
		return "Secret"
	case board.BlockerLinkRequest:
		return "Link needed"
	case board.BlockerWorkflowWait:
		return "Decision"
	case board.BlockerAssistantQuestion:
		return "Question"
	case board.BlockerBoardMdWaiting:
		return "Decision"
	default:
		return "Decision"
	}
}

func boardBlockerKindClass(kind board.BlockerKind) string {
	switch kind {
	case board.BlockerApprovalRequest, board.BlockerSecretRequest, board.BlockerLinkRequest, board.BlockerWorkflowWait:
		return "tone-approval"
	case board.BlockerUserInputRequest, board.BlockerAssistantQuestion, board.BlockerBoardMdWaiting:
		return "tone-decision"
	default:
		return "tone-decision"
	}
}

func humanizeFeatureTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "ws-") || strings.HasPrefix(lower, "ws_") {
		s = strings.TrimSpace(s[3:])
	}
	if s == "" {
		return ""
	}
	if !strings.Contains(s, " ") && (strings.Contains(s, "-") || strings.Contains(s, "_")) {
		parts := strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' })
		for i, p := range parts {
			if p == "" {
				continue
			}
			r, size := utf8.DecodeRuneInString(p)
			if i == 0 {
				parts[i] = string(unicode.ToUpper(r)) + p[size:]
			} else {
				parts[i] = strings.ToLower(p)
			}
		}
		return strings.Join(parts, " ")
	}
	return s
}

func humanizeLockResource(raw string) (fullLabel, shortLabel string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "Shared machine", "Machine"
	}
	norm := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(s, "lock-"), "lock_"))
	switch norm {
	case "mac", "mac-build", "mac-builder", "mac-build-machine":
		return "Mac build machine", "Mac"
	case "macbook-air", "macbook":
		return "MacBook Air", "Mac"
	case "iphone", "iphone-sim", "iphone-simulator", "ios-sim", "ios-simulator":
		return "iPhone simulator", "iPhone"
	case "android", "android-emu", "android-emulator":
		return "Android emulator", "Android"
	}
	parts := strings.FieldsFunc(norm, func(r rune) bool { return r == '-' || r == '_' || unicode.IsSpace(r) })
	if len(parts) == 0 {
		return "Shared machine", "Machine"
	}
	for i, p := range parts {
		switch p {
		case "mac":
			parts[i] = "Mac"
		case "ios":
			parts[i] = "iOS"
		case "iphone":
			parts[i] = "iPhone"
		case "android":
			parts[i] = "Android"
		default:
			if i == 0 {
				r, sz := utf8.DecodeRuneInString(p)
				parts[i] = string(unicode.ToUpper(r)) + p[sz:]
			}
		}
	}
	return strings.Join(parts, " "), parts[0]
}

func formatLockTTL(expiresAt string, now time.Time) (label string, expUnix int64, ok bool) {
	s := strings.TrimSpace(expiresAt)
	if s == "" {
		return "", 0, false
	}
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		ts, err = time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return "", 0, false
		}
	}
	rem := ts.Sub(now)
	if rem <= 0 {
		return "", 0, false
	}
	mins := int((rem + 30*time.Second) / time.Minute)
	if mins < 1 {
		return "<1m left", ts.Unix(), true
	}
	if mins < 60 {
		return fmt.Sprintf("%dm left", mins), ts.Unix(), true
	}
	hours := mins / 60
	remMins := mins % 60
	if remMins == 0 {
		return fmt.Sprintf("%dh left", hours), ts.Unix(), true
	}
	return fmt.Sprintf("%dh %dm left", hours, remMins), ts.Unix(), true
}

func humanizeNoteTopic(kind board.AgentNoteKind, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "all") || strings.EqualFold(s, "general") {
		if kind == board.AgentNoteAnnounce {
			return "Update"
		}
		return "Note"
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "[ANNOUNCE]"), "[NOTE]")
	s = strings.TrimSpace(s)
	if s == "" {
		return "Note"
	}
	s = humanizeFeatureTitle(s)
	r, sz := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[sz:]
}

func splitMaskedNoteBody(msg string) []BoardAgentNoteSegment {
	if msg == "" {
		return nil
	}
	parts := strings.Split(msg, secret.Hidden)
	out := make([]BoardAgentNoteSegment, 0, len(parts)*2-1)
	for i, part := range parts {
		if part != "" {
			out = append(out, BoardAgentNoteSegment{Text: part})
		}
		if i < len(parts)-1 {
			out = append(out, BoardAgentNoteSegment{Text: "Hidden token", IsMasked: true})
		}
	}
	return out
}

func cleanBoardWorkstreamNotes(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	parts := strings.Split(s, " · ")
	var kept []string
	for _, p := range parts {
		t := strings.TrimSpace(p)
		if t == "" {
			continue
		}
		low := strings.ToLower(t)
		if strings.HasPrefix(low, "blocked by:") ||
			strings.HasPrefix(low, "pool:") ||
			strings.HasPrefix(low, "pool ") ||
			strings.HasPrefix(low, "subtask") ||
			low == "assigned" || low == "gap" ||
			low == "deploy: n/a" ||
			low == "deploy & verify live" ||
			strings.Contains(low, "merged ≠ done") ||
			strings.Contains(low, "merged != done") {
			continue
		}
		kept = append(kept, t)
	}
	return strings.Join(kept, " · ")
}

func parseBoardDoneDetails(notes string) (releaseLabel, verification string) {
	releaseLabel = "Shipped"
	s := strings.TrimSpace(notes)
	if s == "" {
		return releaseLabel, ""
	}
	parts := strings.Split(s, " · ")
	var verParts []string
	for _, p := range parts {
		t := strings.TrimSpace(p)
		if t == "" {
			continue
		}
		low := strings.ToLower(t)
		if strings.HasPrefix(low, "live") {
			releaseLabel = "Live"
			continue
		}
		if low == "deploy: n/a" || low == "verified" {
			continue
		}
		verParts = append(verParts, t)
	}
	return releaseLabel, strings.Join(verParts, " · ")
}

func boardSummaryStatusMeta(status board.WorkstreamSummaryStatus) (label, tone string) {
	switch status {
	case board.SummaryLive:
		return "Live", "live"
	case board.SummaryReadyToDeploy:
		return "Ready to deploy", "deploy"
	case board.SummaryInProgress:
		return "In progress", "progress"
	default:
		return "In progress", "progress"
	}
}

func boardLocalOnlyReason(kind board.BlockerKind) string {
	switch kind {
	case board.BlockerApprovalRequest:
		return "Open in T3 Code to approve — tool approvals stay local on that machine."
	case board.BlockerSecretRequest:
		return "Open in T3 Code to enter this secret — secrets never transit the Work Board."
	case board.BlockerLinkRequest:
		return "Open in T3 Code to link or authenticate this account locally."
	case board.BlockerUserInputRequest, board.BlockerWorkflowWait, board.BlockerAssistantQuestion, board.BlockerBoardMdWaiting:
		return ""
	default:
		return ""
	}
}

func boardMachineFreshness(collectedAt uint64, now time.Time) (class, label string) {
	if collectedAt == 0 {
		return "idle", "Offline"
	}
	nowSec := now.Unix()
	var nowU uint64
	if nowSec > 0 {
		nowU = uint64(nowSec)
	}
	if nowU > collectedAt {
		age := nowU - collectedAt
		if age > 900 {
			return "idle", "Offline"
		}
		if age > 180 {
			return "warn", "Quiet"
		}
	}
	return "live", "Live"
}

func formatBoardSubagents(counts board.SubagentCounts) string {
	if counts.Total == 0 {
		return ""
	}
	if counts.Running > 0 {
		return fmt.Sprintf("%d running · %s", counts.Running, Plural(int(counts.Total), "subagent", "subagents"))
	}
	return Plural(int(counts.Total), "subagent", "subagents")
}

func boardMatchesProject(selected, projectTitle, projectID string) bool {
	if selected == "" {
		return true
	}
	return strings.EqualFold(selected, projectTitle) || strings.EqualFold(selected, projectID)
}

func boardMatchesMachine(selected, machineID string) bool {
	if selected == "" {
		return true
	}
	return strings.EqualFold(selected, machineID)
}

func effectiveBoardThreadStatus(th board.Thread) board.ThreadStatus {
	if (th.Status == board.ThreadCompleted || th.Status == board.ThreadIdle) && th.SubagentCounts.Running > 0 {
		return board.ThreadActive
	}
	return th.Status
}

func boardThreadStatusMeta(status board.ThreadStatus) (statusClass, ledClass, tone, label string) {
	switch status {
	case board.ThreadActive:
		return "working", "pulse", "ok", "Running"
	case board.ThreadWaitingOnYou:
		return "waiting", "warn", "warn", "Waiting on you"
	case board.ThreadFailed:
		return "failed", "err", "err", "Failed"
	case board.ThreadCompleted:
		return "completed", "live", "ok", "Completed"
	case board.ThreadIdle, board.ThreadArchived:
		return "idle", "idle", "quiet", "Idle"
	default:
		return "idle", "idle", "quiet", string(status)
	}
}

func boardFirstPR(prs []board.PR) (prURL string, prNum *int) {
	for _, pr := range prs {
		if board.IsSafeHTTPURL(pr.URL) {
			prURL = pr.URL
			if pr.Number > 0 && pr.Number <= 1_000_000_000 {
				n := int(pr.Number) // #nosec G115 -- bounded above
				prNum = &n
			}
			return prURL, prNum
		}
	}
	return "", nil
}
