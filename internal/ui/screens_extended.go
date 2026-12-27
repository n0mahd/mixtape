package ui

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/hubapi"
)

// ---------------------------------------------------------------- Work Board (/board)

func boardBlockerKindLabel(k board.BlockerKind) string {
	switch k {
	case board.BlockerUserInputRequest:
		return "Question"
	case board.BlockerApprovalRequest:
		return "Approval"
	case board.BlockerSecretRequest:
		return "Secret needed"
	case board.BlockerLinkRequest:
		return "Pairing needed"
	case board.BlockerWorkflowWait:
		return "Workflow wait"
	case board.BlockerBoardMdWaiting:
		return "Waiting on you"
	case board.BlockerAssistantQuestion:
		return "Question"
	default:
		return string(k)
	}
}

func boardFirstPRURL(prs []board.PR) string {
	for _, pr := range prs {
		if pr.URL != "" && board.IsSafeHTTPURL(pr.URL) {
			return pr.URL
		}
	}
	return ""
}

func (c *buildContext) buildBoard(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "board", "Board", "board")
	activeTab := strings.ToLower(strings.TrimSpace(c.tab))
	if activeTab != "running" && activeTab != "done" {
		activeTab = "needs"
	}
	selectedProj := strings.TrimSpace(c.project)
	if strings.EqualFold(selectedProj, "all") {
		selectedProj = ""
	}
	selectedMach := strings.TrimSpace(c.machine)
	if strings.EqualFold(selectedMach, "all") {
		selectedMach = ""
	}

	var (
		needsThreads   []coreui.BoardThreadSummary
		runningThreads []coreui.BoardThreadSummary
		doneThreads    []coreui.BoardThreadSummary
		readyRows      []coreui.ListRow
		workingRows    []coreui.ListRow
		upNextRows     []coreui.ListRow
		machineRows    []coreui.ListRow
		recentResults  []coreui.ListRow
		projNames      []string
		seenProj       = map[string]struct{}{}
		machOptions    = []coreui.FieldOption{{Value: "", Label: "All machines"}}
		liveMachines   int
	)

	type readerSource struct {
		machineID            string
		threadID             string
		title                string
		machine              string
		project              string
		branch               string
		prURL                string
		kind                 string
		status               string
		snippet              string
		ctxRef               *board.ThreadContextRef
		previews             []board.PreviewRef
		choices              []string
		remoteActionsEnabled bool
		workflowRunID        string
		waitName             string
	}
	sources := map[string]readerSource{}

	matchesMachine := func(machID string) bool {
		return selectedMach == "" || strings.EqualFold(selectedMach, machID)
	}
	matchesProject := func(projTitle, projID string) bool {
		if selectedProj == "" {
			return true
		}
		return strings.EqualFold(selectedProj, projTitle) || strings.EqualFold(selectedProj, projID)
	}

	buildTabRoute := func(tab, thread string) string {
		q := url.Values{}
		q.Set("tab", tab)
		if selectedProj != "" {
			q.Set("project", selectedProj)
		}
		if selectedMach != "" {
			q.Set("machine", selectedMach)
		}
		if thread != "" {
			q.Set("thread", thread)
		}
		return "/board?" + q.Encode()
	}

	if c.live && c.state != nil && c.state.Board != nil {
		reports := c.state.Board.ListReports()
		sort.Slice(reports, func(i, j int) bool {
			return strings.ToLower(reports[i].MachineName) < strings.ToLower(reports[j].MachineName)
		})

		for _, rep := range reports {
			machOptions = append(machOptions, coreui.FieldOption{
				Value: rep.MachineID,
				Label: rep.MachineName,
			})
			freshLabel := "Offline"
			freshTone := coreui.ToneNeutral
			if rep.CollectedAt > 0 {
				age := c.nowUnix - int64(rep.CollectedAt) // #nosec G115 -- unix timestamp in range
				if age <= 300 {
					freshLabel = "Live"
					freshTone = coreui.ToneLive
					liveMachines++
				} else if age <= 3600 {
					freshLabel = "Quiet"
					freshTone = coreui.ToneWarn
				}
			}
			mBadges := []coreui.Badge{{Label: freshLabel, Tone: freshTone}}
			if rep.RemoteActionsEnabled {
				mBadges = append(mBadges, coreui.Badge{Label: "Remote replies on", Tone: coreui.ToneLive})
			}
			machineRows = append(machineRows, coreui.ListRow{
				ID:         "board-machine-" + rep.MachineID,
				Title:      rep.MachineName,
				Subtitle:   fmt.Sprintf("%s · %s", countLabel(len(rep.Projects), "project", "projects"), countLabel(len(rep.Threads), "thread", "threads")),
				Meta:       formatRelTime(rep.CollectedAt, c.nowUnix),
				StatusTone: freshTone,
				Badges:     mBadges,
			})

			projByID := map[string]string{}
			for _, p := range rep.Projects {
				title := strings.TrimSpace(p.Title)
				if title == "" {
					title = p.ProjectID
				}
				projByID[p.ProjectID] = title
				low := strings.ToLower(title)
				if _, ok := seenProj[low]; !ok {
					seenProj[low] = struct{}{}
					projNames = append(projNames, title)
				}
			}
			threadByID := make(map[string]board.Thread, len(rep.Threads))
			for _, th := range rep.Threads {
				threadByID[th.ThreadID] = th
			}
			machOK := matchesMachine(rep.MachineID)

			for _, need := range rep.WaitingOnYou {
				pTitle := strings.TrimSpace(need.ProjectTitle)
				if pTitle != "" {
					low := strings.ToLower(pTitle)
					if _, ok := seenProj[low]; !ok {
						seenProj[low] = struct{}{}
						projNames = append(projNames, pTitle)
					}
				}
				if !machOK || !matchesProject(pTitle, "") {
					continue
				}
				id := need.ThreadID
				if id == "" {
					id = need.ID
				}
				branch := ""
				prURL := ""
				ctxRef := need.ContextRef
				previews := need.Previews
				if need.ThreadID != "" {
					if th, ok := threadByID[need.ThreadID]; ok {
						if th.Branch != nil {
							branch = *th.Branch
						}
						prURL = boardFirstPRURL(th.PullRequests)
						if ctxRef == nil && th.ContextRef != nil {
							ctxRef = th.ContextRef
						}
						if len(previews) == 0 {
							previews = th.Previews
						}
					}
				}
				wfRun := ""
				if need.WorkflowRunID != nil {
					wfRun = *need.WorkflowRunID
				}
				wfWait := ""
				if need.WorkflowWaitName != nil {
					wfWait = *need.WorkflowWaitName
				}
				machID := need.MachineID
				if machID == "" {
					machID = rep.MachineID
				}
				machName := need.MachineName
				if machName == "" {
					machName = rep.MachineName
				}
				kindLbl := boardBlockerKindLabel(need.Kind)
				cleanTitle := stripInlineMarkdown(need.Headline)
				needsThreads = append(needsThreads, coreui.BoardThreadSummary{
					ID:          id,
					Title:       cleanTitle,
					Machine:     machName,
					Project:     pTitle,
					Status:      kindLbl,
					StatusTone:  coreui.ToneWarn,
					Preview:     need.ContextSnippet,
					UpdatedUnix: parseRFC3339Unix(need.UpdatedAt),
					Unread:      true,
					Route:       buildTabRoute("needs", id),
					Badges:      []coreui.Badge{{Label: kindLbl, Tone: coreui.ToneWarn}},
				})
				sources[id] = readerSource{
					machineID:            machID,
					threadID:             need.ThreadID,
					title:                cleanTitle,
					machine:              machName,
					project:              pTitle,
					branch:               branch,
					prURL:                prURL,
					kind:                 kindLbl,
					status:               "Needs you",
					snippet:              need.ContextSnippet,
					ctxRef:               ctxRef,
					previews:             previews,
					choices:              need.Choices,
					remoteActionsEnabled: rep.RemoteActionsEnabled,
					workflowRunID:        wfRun,
					waitName:             wfWait,
				}
			}

			linkedThreads := map[string]struct{}{}
			for _, ws := range rep.Workstreams {
				if ws.ThreadRef != nil && *ws.ThreadRef != "" {
					linkedThreads[*ws.ThreadRef] = struct{}{}
				}
				proj := projByID[ws.ProjectID]
				if proj == "" {
					proj = ws.ProjectID
				}
				if !machOK || !matchesProject(proj, ws.ProjectID) {
					continue
				}
				if ws.Phase == board.WorkstreamDone {
					continue
				}
				branch := ""
				if ws.Branch != nil {
					branch = *ws.Branch
				}
				prURL := ""
				if ws.PRURL != nil && board.IsSafeHTTPURL(*ws.PRURL) {
					prURL = *ws.PRURL
				}
				notes := ""
				if ws.Notes != nil {
					notes = *ws.Notes
				}
				itemID := ws.ID
				threadID := ""
				var ctxRef *board.ThreadContextRef
				var previews []board.PreviewRef
				if ws.ThreadRef != nil {
					if th, ok := threadByID[*ws.ThreadRef]; ok {
						threadID = th.ThreadID
						itemID = th.ThreadID
						if branch == "" && th.Branch != nil {
							branch = *th.Branch
						}
						if prURL == "" {
							prURL = boardFirstPRURL(th.PullRequests)
						}
						ctxRef = th.ContextRef
						previews = th.Previews
						if notes == "" && th.LastAssistantSnippet != nil {
							notes = *th.LastAssistantSnippet
						}
					}
				}
				cleanTitle := stripInlineMarkdown(ws.Title)
				statusLbl := "Working now"
				statusTone := coreui.ToneLive
				switch ws.Phase {
				case board.WorkstreamMergedAwaitingDeploy:
					statusLbl = "Ready to deploy"
					statusTone = coreui.ToneWarn
				case board.WorkstreamBlocked:
					statusLbl = "Up next"
					statusTone = coreui.ToneNeutral
				case board.WorkstreamReadyForReview:
					statusLbl = "Ready for review"
					statusTone = coreui.ToneAccent
				case board.WorkstreamWorking, board.WorkstreamDone:
				}
				row := coreui.ListRow{
					ID:         "ws-" + rep.MachineID + "-" + itemID,
					Title:      cleanTitle,
					Subtitle:   proj + " · " + rep.MachineName,
					Meta:       branch,
					StatusTone: statusTone,
					Badges:     []coreui.Badge{{Label: statusLbl, Tone: statusTone}},
					Route:      buildTabRoute("running", itemID),
				}
				switch ws.Phase {
				case board.WorkstreamMergedAwaitingDeploy:
					readyRows = append(readyRows, row)
				case board.WorkstreamBlocked:
					upNextRows = append(upNextRows, row)
				case board.WorkstreamWorking, board.WorkstreamReadyForReview, board.WorkstreamDone:
					workingRows = append(workingRows, row)
				}
				runningThreads = append(runningThreads, coreui.BoardThreadSummary{
					ID:         itemID,
					Title:      cleanTitle,
					Machine:    rep.MachineName,
					Project:    proj,
					Status:     statusLbl,
					StatusTone: statusTone,
					Preview:    notes,
					Route:      buildTabRoute("running", itemID),
				})
				if _, exists := sources[itemID]; !exists {
					sources[itemID] = readerSource{
						machineID:            rep.MachineID,
						threadID:             threadID,
						title:                cleanTitle,
						machine:              rep.MachineName,
						project:              proj,
						branch:               branch,
						prURL:                prURL,
						kind:                 statusLbl,
						status:               statusLbl,
						snippet:              notes,
						ctxRef:               ctxRef,
						previews:             previews,
						remoteActionsEnabled: rep.RemoteActionsEnabled,
					}
				}
			}

			for _, th := range rep.Threads {
				if th.Status == board.ThreadArchived {
					continue
				}
				if _, linked := linkedThreads[th.ThreadID]; linked {
					continue
				}
				proj := projByID[th.ProjectID]
				if proj == "" {
					proj = th.ProjectID
				}
				if !machOK || !matchesProject(proj, th.ProjectID) {
					continue
				}
				snippet := ""
				if th.LastAssistantSnippet != nil {
					snippet = *th.LastAssistantSnippet
				}
				branch := ""
				if th.Branch != nil {
					branch = *th.Branch
				}
				prURL := boardFirstPRURL(th.PullRequests)
				cleanTitle := stripInlineMarkdown(th.Title)
				summary := coreui.BoardThreadSummary{
					ID:          th.ThreadID,
					Title:       cleanTitle,
					Machine:     rep.MachineName,
					Project:     proj,
					Status:      string(th.Status),
					StatusTone:  coreui.ToneLive,
					Preview:     snippet,
					UpdatedUnix: parseRFC3339Unix(th.UpdatedAt),
					Route:       buildTabRoute("running", th.ThreadID),
				}
				runningThreads = append(runningThreads, summary)
				workingRows = append(workingRows, coreui.ListRow{
					ID:         "thr-" + rep.MachineID + "-" + th.ThreadID,
					Title:      cleanTitle,
					Subtitle:   proj + " · " + rep.MachineName,
					Meta:       branch,
					StatusTone: coreui.ToneLive,
					Badges:     []coreui.Badge{{Label: string(th.Status), Tone: coreui.ToneLive}},
					Route:      buildTabRoute("running", th.ThreadID),
				})
				if _, exists := sources[th.ThreadID]; !exists {
					sources[th.ThreadID] = readerSource{
						machineID:            rep.MachineID,
						threadID:             th.ThreadID,
						title:                cleanTitle,
						machine:              rep.MachineName,
						project:              proj,
						branch:               branch,
						prURL:                prURL,
						kind:                 "Thread",
						status:               string(th.Status),
						snippet:              snippet,
						ctxRef:               th.ContextRef,
						previews:             th.Previews,
						remoteActionsEnabled: rep.RemoteActionsEnabled,
					}
				}
			}

			for _, d := range rep.RecentDone {
				proj := projByID[d.ProjectID]
				if proj == "" {
					proj = d.ProjectID
				}
				if !machOK || !matchesProject(proj, d.ProjectID) {
					continue
				}
				notes := ""
				if d.Notes != nil {
					notes = *d.Notes
				}
				prURL := ""
				if d.PRURL != nil && board.IsSafeHTTPURL(*d.PRURL) {
					prURL = *d.PRURL
				}
				cleanTitle := stripInlineMarkdown(d.Title)
				doneThreads = append(doneThreads, coreui.BoardThreadSummary{
					ID:         d.ID,
					Title:      cleanTitle,
					Machine:    rep.MachineName,
					Project:    proj,
					Status:     "Done",
					StatusTone: coreui.ToneNeutral,
					Preview:    notes,
					Route:      buildTabRoute("done", d.ID),
				})
				if _, exists := sources[d.ID]; !exists {
					sources[d.ID] = readerSource{
						machineID:            rep.MachineID,
						threadID:             d.ID,
						title:                cleanTitle,
						machine:              rep.MachineName,
						project:              proj,
						prURL:                prURL,
						kind:                 "Done",
						status:               "Done",
						snippet:              notes,
						remoteActionsEnabled: rep.RemoteActionsEnabled,
					}
				}
			}
		}

		for i, res := range c.state.Board.ListRecentResults(20) {
			msg := strings.TrimSpace(res.Message)
			if msg == "" {
				if res.OK {
					msg = "Reply delivered"
				} else {
					msg = "Could not deliver reply"
				}
			}
			tone := coreui.ToneLive
			lbl := "OK"
			if !res.OK {
				tone = coreui.ToneProblem
				lbl = "Failed"
			}
			recentResults = append(recentResults, coreui.ListRow{
				ID:         fmt.Sprintf("board-result-%d", i),
				Title:      msg,
				Meta:       formatRelTime(res.FinishedAt, c.nowUnix),
				StatusTone: tone,
				Badges:     []coreui.Badge{{Label: lbl, Tone: tone}},
			})
		}
	}

	sort.Strings(projNames)
	projOptions := make([]coreui.FieldOption, 0, len(projNames)+1)
	projOptions = append(projOptions, coreui.FieldOption{Value: "", Label: "All projects"})
	for _, p := range projNames {
		projOptions = append(projOptions, coreui.FieldOption{Value: p, Label: p})
	}

	var runningGroups []coreui.Section
	if len(readyRows) > 0 {
		runningGroups = append(runningGroups, coreui.Section{
			ID:    "board-ready-to-deploy",
			Title: "Ready to deploy",
			Count: len(readyRows),
			Rows:  readyRows,
		})
	}
	if len(workingRows) > 0 {
		runningGroups = append(runningGroups, coreui.Section{
			ID:    "board-working-now",
			Title: "Working now",
			Count: len(workingRows),
			Rows:  workingRows,
		})
	}
	if len(upNextRows) > 0 {
		runningGroups = append(runningGroups, coreui.Section{
			ID:    "board-up-next",
			Title: "Up next",
			Count: len(upNextRows),
			Rows:  upNextRows,
		})
	}

	if len(machineRows) == 0 {
		s.CountLabel = "No machines reporting yet"
	} else {
		s.CountLabel = fmt.Sprintf("%s · %d live", countLabel(len(machineRows), "machine", "machines"), liveMachines)
	}

	var activeList []coreui.BoardThreadSummary
	switch activeTab {
	case "running":
		activeList = runningThreads
	case "done":
		activeList = doneThreads
	default:
		activeList = needsThreads
	}

	selectedID := c.threadID
	if selectedID == "" && len(activeList) > 0 {
		selectedID = activeList[0].ID
	}

	var reader *coreui.BoardReader
	if src, ok := sources[selectedID]; ok {
		var msgs []coreui.BoardMessage
		var earlier []coreui.BoardMessage
		var previewURL string
		for _, pv := range src.previews {
			if fn, ok := pv.Filename(); ok && fn != "" && c.hubURL != "" {
				previewURL = fmt.Sprintf("%s/board/preview/%s/%s", c.hubURL, url.PathEscape(src.machineID), url.PathEscape(fn))
				break
			}
		}
		if src.ctxRef != nil && c.state != nil && c.state.Board != nil {
			if tc, err := c.state.Board.ReadContext(src.machineID, src.ctxRef.SHA256); err == nil && tc != nil && len(tc.Messages) > 0 {
				allMsgs := make([]coreui.BoardMessage, 0, len(tc.Messages))
				for i, m := range tc.Messages {
					bm := coreui.BoardMessage{
						ID:            m.ID,
						Role:          m.Role,
						TimestampUnix: parseRFC3339Unix(m.CreatedAt),
						Markdown:      coreui.ParseMarkdown(m.Text),
					}
					if i == len(tc.Messages)-1 && previewURL != "" {
						bm.HTMLPreviewURL = previewURL
					}
					allMsgs = append(allMsgs, bm)
				}
				if len(allMsgs) > 1 {
					earlier = allMsgs[:len(allMsgs)-1]
					msgs = allMsgs[len(allMsgs)-1:]
				} else {
					msgs = allMsgs
				}
			}
		}
		if len(msgs) == 0 && src.snippet != "" {
			msgs = append(msgs, coreui.BoardMessage{
				ID:             "snippet",
				Role:           "assistant",
				Markdown:       coreui.ParseMarkdown(src.snippet),
				HTMLPreviewURL: previewURL,
			})
		}
		var actions []coreui.Action
		if src.workflowRunID != "" {
			if src.waitName != "" {
				actions = append(actions,
					coreui.Action{
						ID:     "board_action",
						Label:  "Approve workflow",
						Kind:   coreui.ActionMutate,
						Target: src.workflowRunID,
						Payload: map[string]string{
							"action_type": "signal_workflow",
							"machine_id":  src.machineID,
							"run_id":      src.workflowRunID,
							"wait_name":   src.waitName,
							"value_json":  "true",
						},
						Tone: coreui.ActionTonePrimary,
					},
					coreui.Action{
						ID:     "board_action",
						Label:  "Withdraw",
						Kind:   coreui.ActionMutate,
						Target: src.workflowRunID,
						Payload: map[string]string{
							"action_type": "withdraw_workflow",
							"machine_id":  src.machineID,
							"run_id":      src.workflowRunID,
							"wait_name":   src.waitName,
						},
						Tone: coreui.ActionToneDanger,
					},
				)
			} else {
				actions = append(actions, coreui.Action{
					ID:     "board_action",
					Label:  "Resume workflow",
					Kind:   coreui.ActionMutate,
					Target: src.workflowRunID,
					Payload: map[string]string{
						"action_type": "resume_workflow",
						"machine_id":  src.machineID,
						"run_id":      src.workflowRunID,
					},
					Tone: coreui.ActionTonePrimary,
				})
			}
		}
		for i, ch := range src.choices {
			actions = append(actions, coreui.Action{
				ID:      "board_reply",
				Label:   ch,
				Kind:    coreui.ActionMutate,
				Target:  src.threadID,
				Payload: map[string]string{"machine_id": src.machineID, "thread_id": src.threadID, "message": ch},
				Tone:    choiceTone(i),
			})
		}
		if previewURL != "" {
			actions = append(actions, coreui.Action{
				ID:     "open-preview",
				Label:  "Open preview in browser",
				Kind:   coreui.ActionOpenExternal,
				Target: previewURL,
			})
		}
		if src.prURL != "" {
			actions = append(actions, coreui.Action{
				ID:     "open-pr",
				Label:  "Open PR",
				Kind:   coreui.ActionOpenExternal,
				Target: src.prURL,
			})
		}
		reader = &coreui.BoardReader{
			ThreadID:             src.threadID,
			Title:                src.title,
			Machine:              src.machine,
			MachineID:            src.machineID,
			Project:              src.project,
			Branch:               src.branch,
			PRURL:                src.prURL,
			Kind:                 src.kind,
			Status:               src.status,
			Messages:             msgs,
			EarlierMessages:      earlier,
			Actions:              actions,
			RemoteActionsEnabled: src.remoteActionsEnabled,
			WorkflowRunID:        src.workflowRunID,
			WaitName:             src.waitName,
		}
	}

	s.Board = &coreui.BoardScreen{
		Tabs: []coreui.Tab{
			{ID: "needs", Label: "Needs you", Route: buildTabRoute("needs", ""), Count: len(needsThreads), Active: activeTab == "needs"},
			{ID: "running", Label: "Running", Route: buildTabRoute("running", ""), Count: len(runningThreads), Active: activeTab == "running"},
			{ID: "done", Label: "Done", Route: buildTabRoute("done", ""), Count: len(doneThreads), Active: activeTab == "done"},
		},
		SelectedID:       selectedID,
		SelectedProject:  selectedProj,
		SelectedMachine:  selectedMach,
		ProjectOptions:   projOptions,
		MachineOptions:   machOptions,
		Threads:          activeList,
		RunningGroups:    runningGroups,
		RecentResults:    recentResults,
		Machines:         machineRows,
		Reader:           reader,
		ReplyPlaceholder: "Reply to thread…",
	}
	return s
}

func choiceTone(idx int) coreui.ActionTone {
	if idx == 0 {
		return coreui.ActionTonePrimary
	}
	return coreui.ActionToneDefault
}

func parseRFC3339Unix(raw string) int64 {
	if raw == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Unix()
	}
	return 0
}

// ---------------------------------------------------------------- Cookies (/cookies)

func (c *buildContext) cookiesKeptCount() int {
	if !c.live || c.state == nil || c.state.Cookies == nil {
		return 0
	}
	idx, err := c.state.Cookies.Index()
	if err != nil {
		return 0
	}
	return cookies.CountSyncedDomains(idx, c.state.Cookies.HubHost())
}

func cookieMachineNameFor(clients []hubapi.Client, id string) string {
	for _, cl := range clients {
		if cl.ID == id {
			return cl.Machine
		}
	}
	return "a removed machine"
}

func cookieExpiryLabelFor(cm cookies.CookieMeta, now int64) string {
	if cm.Expires == nil || *cm.Expires <= 0 {
		return "Session"
	}
	diff := *cm.Expires - now
	if diff <= 0 {
		return "Expired"
	}
	if diff >= 86400 {
		days := diff / 86400
		if days == 1 {
			return "in 1 day"
		}
		return fmt.Sprintf("in %d days", days)
	}
	if diff >= 3600 {
		hours := diff / 3600
		if hours == 1 {
			return "in 1 hour"
		}
		return fmt.Sprintf("in %d hours", hours)
	}
	mins := max(diff/60, 1)
	if mins == 1 {
		return "in 1 minute"
	}
	return fmt.Sprintf("in %d minutes", mins)
}

func cookieStatusRankOf(st cookies.Status) uint8 {
	switch st {
	case cookies.StatusKept:
		return 0
	case cookies.StatusNotSynced:
		return 1
	case cookies.StatusRevoked:
		return 2
	default:
		return 1
	}
}

func cookieSinkLineFor(sink *cookies.SinkStatus, nowUnix int64) string {
	if sink == nil {
		return ""
	}
	if !sink.Open {
		return "Browser not listening"
	}
	label := strings.TrimSpace(sink.Browser.Name())
	if label == "" {
		label = strings.TrimSpace(string(sink.Browser))
	}
	if sink.InjectedAt != nil && *sink.InjectedAt > 0 {
		base := "Injected " + formatRelTime(uint64(*sink.InjectedAt), nowUnix)
		if label != "" {
			return base + " · " + label
		}
		return base
	}
	if label != "" {
		return "Waiting to inject · " + label
	}
	return "Waiting to inject"
}

func cookieSourceHintText(src cookies.SourceStatus) (string, string) {
	if src.KeyringIssue != nil && src.Undecryptable > 0 {
		switch *src.KeyringIssue {
		case cookies.KeyringToolMissing:
			return fmt.Sprintf("Can't decrypt %d cookies: install libsecret (secret-tool) or kwallet-query on this machine.", src.Undecryptable), "mxtp cookies doctor"
		case cookies.KeyringUnavailable:
			return fmt.Sprintf("Can't decrypt %d cookies: unlock the login keyring and open the browser once.", src.Undecryptable), "mxtp cookies sync"
		case cookies.KeyringKeychainDenied:
			return fmt.Sprintf("macOS Keychain access is needed to decrypt %d cookies: unlock Keychain and choose Allow.", src.Undecryptable), "mxtp cookies doctor"
		default:
			return fmt.Sprintf("%d cookies couldn't be decrypted on this machine.", src.Undecryptable), "mxtp cookies doctor"
		}
	}
	if src.NoBrowsers {
		return "No supported browser cookie store was found on this machine.", "mxtp cookies doctor"
	}
	if src.Undecryptable > 0 {
		return fmt.Sprintf("%d cookies couldn't be decrypted on this machine.", src.Undecryptable), "mxtp cookies doctor"
	}
	return "", ""
}

func (c *buildContext) buildCookies(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "cookies", "Cookies", "cookies")
	if !c.live || c.state == nil || c.state.Cookies == nil {
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "cookies-offline",
			Title:     "Browser sign-ins",
			Stripe:    "cookies",
			EmptyText: "Connect to your hub to manage browser sign-ins.",
		})
		return s
	}

	// Off-state parity matching cookies_off.html: omit all other sections and header actions.
	if !c.cookiesOn {
		var rows []coreui.ListRow
		var actions []coreui.Action
		if c.auth.SignedIn {
			actions = []coreui.Action{{
				ID:                 "cookies_toggle",
				Label:              "Turn on…",
				Kind:               coreui.ActionMutate,
				Payload:            map[string]string{"enabled": "true"},
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			}}
		}
		rows = append(rows, coreui.ListRow{
			ID:       "cookies-off-row",
			Title:    "Nothing syncs until you turn it on",
			Subtitle: "Then choose which sites to sync. Until you do, nothing leaves any machine.",
			Actions:  actions,
		})
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "cookies-off",
			Title:       "Cookies are off",
			Stripe:      "cookies",
			InfoPopover: "Cookie sync copies the sign-in cookies of sites you allow from one machine's browser to your agent machines' browsers, so agents can use sites you're signed in to. Values are encrypted on the hub and never shown. Each machine that shares sign-ins must also agree on its own before anything is read; machines that receive sign-ins are controlled from the hub.",
			Rows:        rows,
		})
		return s
	}

	idx, idxErr := c.state.Cookies.Index()
	if idxErr != nil {
		idx = cookies.NewCookieIndex()
	}
	hubHost := c.state.Cookies.HubHost()
	var hardHosts []string
	if hubHost != "" {
		hardHosts = []string{hubHost}
	}
	blocklist := idx.Policy.EffectiveMode() == cookies.ModeBlocklist

	var clients []hubapi.Client
	if c.state.Writer != nil && c.state.Writer.Clients != nil {
		clients = c.state.Writer.Clients.List()
	}
	nameCount := make(map[string]int, len(clients))
	for _, cl := range clients {
		nameCount[cl.Machine]++
	}

	// Section 1: Machines FIRST (matching cookies.html).
	roleOpts := []coreui.FieldOption{
		{Value: string(cookies.RoleOff), Label: "Off"},
		{Value: string(cookies.RoleSource), Label: "Shares sign-ins"},
		{Value: string(cookies.RoleSink), Label: "Receives sign-ins"},
		{Value: string(cookies.RoleBoth), Label: "Both"},
	}
	mRows := make([]coreui.ListRow, 0, len(clients))
	for _, cl := range clients {
		rCfg := idx.Machines[cl.ID]
		role := string(rCfg.Role)
		if role == "" {
			role = string(cookies.RoleOff)
		}
		displayName := cl.Machine
		if nameCount[cl.Machine] > 1 {
			displayName = fmt.Sprintf("%s · %s", cl.Machine, cl.User)
		}
		isSource := role == string(cookies.RoleSource) || role == string(cookies.RoleBoth)
		isSink := role == string(cookies.RoleSink) || role == string(cookies.RoleBoth)

		var badges []coreui.Badge
		var subParts []string
		statusTone := coreui.ToneNeutral
		if isSource {
			if rCfg.Consent.Source {
				badges = append(badges, coreui.Badge{Label: "Shares sign-ins ✓", Tone: coreui.ToneLive})
				subParts = append(subParts, "Shares sign-ins ✓")
				statusTone = coreui.ToneLive
			} else {
				badges = append(badges, coreui.Badge{Label: "Shares sign-ins —", Tone: coreui.ToneWarn})
				subParts = append(subParts, "Shares sign-ins —")
				statusTone = coreui.ToneWarn
			}
		}
		if isSink {
			badges = append(badges, coreui.Badge{Label: "Receiving sign-ins", Tone: coreui.ToneNeutral})
			sinkLine := cookieSinkLineFor(rCfg.Sink, c.nowUnix)
			if sinkLine != "" {
				subParts = append(subParts, "Receiving sign-ins · "+sinkLine)
			} else {
				subParts = append(subParts, "Receiving sign-ins")
			}
		}

		selectedBrowser := ""
		if rCfg.Browser != nil {
			selectedBrowser = rCfg.Browser.Slug()
		}
		browserOpts := []coreui.FieldOption{{Value: "", Label: "Any browser"}}
		seenB := map[cookies.Browser]bool{}
		for _, b := range rCfg.Browsers {
			if seenB[b] {
				continue
			}
			seenB[b] = true
			browserOpts = append(browserOpts, coreui.FieldOption{Value: b.Slug(), Label: b.Name()})
		}
		if rCfg.Browser != nil && !seenB[*rCfg.Browser] {
			browserOpts = append(browserOpts, coreui.FieldOption{Value: rCfg.Browser.Slug(), Label: rCfg.Browser.Name()})
		}

		// 4-way role actions directly on row.
		var roleActs []coreui.Action
		for _, opt := range roleOpts {
			tone := coreui.ActionToneDefault
			if opt.Value == role {
				tone = coreui.ActionTonePrimary
			}
			roleActs = append(roleActs, coreui.Action{
				ID:     "cookies_machine_role",
				Label:  opt.Label,
				Kind:   coreui.ActionMutate,
				Target: cl.ID,
				Payload: map[string]string{
					"client_id": cl.ID,
					"role":      opt.Value,
					"browser":   selectedBrowser,
				},
				Tone:               tone,
				RequiresEditUnlock: true,
			})
		}

		// Hints & browser picker in Details.
		var hintText, hintCLI string
		if isSource && !rCfg.Consent.Source {
			hintText = fmt.Sprintf("Waiting for %s to approve sharing. Open Mixtape Desktop on %s → This machine → Share this browser's sign-ins.", displayName, displayName)
			hintCLI = "mxtp cookies enable --source"
		} else if isSource && rCfg.Consent.Source && rCfg.Source != nil {
			hintText, hintCLI = cookieSourceHintText(*rCfg.Source)
		}
		if hintText == "" && isSink {
			if rCfg.Sink != nil && !rCfg.Sink.Open {
				port := uint16(9223)
				if rCfg.Sink.CDPPort != nil {
					port = *rCfg.Sink.CDPPort
				}
				hintText = fmt.Sprintf("No synced browser listening on %s (port %d). Open it in Mixtape Desktop → This machine on desktop, or run it headless on servers.", displayName, port)
				hintCLI = "mxtp cookies launch"
			} else if rCfg.Sink == nil {
				hintText = fmt.Sprintf("Ready to receive on %s. Open a synced browser in Mixtape Desktop → This machine on desktop, or run it headless on servers.", displayName)
				hintCLI = "mxtp cookies launch"
			}
		}

		var detailsSections []coreui.Section
		detailsSections = append(detailsSections, coreui.Section{
			ID:          "cookie-machine-cfg-" + cl.ID,
			Title:       "Role & browser",
			AdvancedCLI: hintCLI,
			Description: hintText,
			Form: &coreui.Form{
				ID:                 "cookies-role-" + cl.ID,
				SubmitLabel:        "Save role",
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "cookies_machine_role",
					Label:              "Save role",
					Kind:               coreui.ActionMutate,
					Target:             cl.ID,
					Payload:            map[string]string{"client_id": cl.ID},
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{
					{Name: "client_id", Label: "Machine ID", Kind: coreui.FieldText, Value: cl.ID, ReadOnly: true},
					{Name: "role", Label: "Role", Kind: coreui.FieldSegmented, Value: role, Options: roleOpts},
					{Name: "browser", Label: "Browser to read", Kind: coreui.FieldSelect, Value: selectedBrowser, Options: browserOpts},
				},
			},
		})

		mRows = append(mRows, coreui.ListRow{
			ID:         cl.ID,
			Title:      displayName,
			Subtitle:   strings.Join(subParts, " · "),
			StatusTone: statusTone,
			Badges:     badges,
			Actions:    roleActs,
			Details: &coreui.RowDetails{
				Summary:  hintText,
				Sections: detailsSections,
			},
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "cookies-machines",
		Title:       "Machines",
		Count:       len(mRows),
		Stripe:      "cookies",
		InfoPopover: "A machine set to Shares sign-ins starts sharing once you approve it on that machine in Mixtape Desktop → This machine. A machine set to Receives sign-ins gets synced sign-ins automatically — open its synced browser from Mixtape Desktop → This machine, or run it headless on servers. (CLI fallback: mxtp cookies enable --source and mxtp cookies launch.)",
		Rows:        mRows,
		EmptyText:   "No machines paired yet.",
	})

	// Section 2: Policy (mode segmented control, locked HubHost chip, Revoke all… row).
	modeStr := string(idx.Policy.EffectiveMode())
	var policyRows []coreui.ListRow
	if hubHost != "" {
		policyRows = append(policyRows, coreui.ListRow{
			ID:       "cookies-never-synced",
			Title:    "Never synced",
			Subtitle: "This hub's own address and its sign-in cookie never sync, in either mode, so no machine can carry your hub session.",
			Badges:   []coreui.Badge{{Label: hubHost, Tone: coreui.ToneNeutral, Icon: "lock"}},
		})
	}
	if c.auth.SignedIn {
		policyRows = append(policyRows, coreui.ListRow{
			ID:       "cookies-revoke-all-row",
			Title:    "Revoke all",
			Subtitle: "Empties the hub's cookie vault, marks every synced site as blocked, and tells your agent machines to remove every cookie they were given. Sessions stay valid at each site until you sign out there.",
			Actions: []coreui.Action{{
				ID:                 "cookies_revoke_all",
				Label:              "Revoke all…",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        "Revoke all synced browser cookies and empty the hub vault?",
			}},
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "cookies-policy",
		Title:       "Policy",
		Stripe:      "cookies",
		InfoPopover: "Only allowed sites: only the websites you add here are read or synced; browsers aren't scanned for other sites. All except blocked: every site syncs except those you block.",
		Rows:        policyRows,
		Form: &coreui.Form{
			ID:                 "cookies-mode-form",
			SubmitLabel:        "Save policy",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "cookies_mode",
				Label:              "Save policy",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{{
				Name:  "mode",
				Label: "Sites that sync",
				Kind:  coreui.FieldSegmented,
				Value: modeStr,
				Options: []coreui.FieldOption{
					{Value: string(cookies.ModeAllowlist), Label: "Only allowed sites"},
					{Value: string(cookies.ModeBlocklist), Label: "All except blocked"},
				},
			}},
		},
	})

	// Compute full domain rows across Domains ∪ Seen ∪ Policy.Rules.
	sinkIDs := make([]string, 0, len(clients))
	for _, cl := range clients {
		m := idx.Machines[cl.ID]
		if m.Role == cookies.RoleSink || m.Role == cookies.RoleBoth {
			sinkIDs = append(sinkIDs, cl.ID)
		}
	}
	sort.Strings(sinkIDs)
	sinkNames := make([]string, 0, len(sinkIDs))
	for _, id := range sinkIDs {
		sinkNames = append(sinkNames, cookieMachineNameFor(clients, id))
	}
	sinksStr := strings.Join(sinkNames, ", ")

	domainNames := cookies.DomainUniverse(idx)
	type domainEntry struct {
		domain  string
		status  cookies.Status
		inVault bool
		source  string
		sinks   string
		synced  string
		isNew   bool
		count   int
		hasRule bool
		row     coreui.ListRow
	}
	keptCount, notSyncedCount, revokedCount, cookiesKept := 0, 0, 0, 0
	allEntries := make([]domainEntry, 0, len(domainNames))
	for _, domain := range domainNames {
		st := idx.Policy.DomainStatus(domain, hardHosts)
		entry, inVault := idx.Domains[domain]
		seen, hasSeen := idx.Seen[domain]
		switch st {
		case cookies.StatusKept:
			keptCount++
			if inVault {
				cookiesKept += len(entry.Cookies)
			}
		case cookies.StatusRevoked:
			revokedCount++
		case cookies.StatusNotSynced:
			notSyncedCount++
		default:
			notSyncedCount++
		}
		isNew := blocklist && st == cookies.StatusNotSynced && hasSeen && !seen.Reviewed && len(seen.By) > 0
		count := 0
		source := ""
		synced := ""
		if inVault {
			count = len(entry.Cookies)
			source = cookieMachineNameFor(clients, entry.Source)
			if entry.Updated > 0 {
				synced = formatRelTime(uint64(entry.Updated), c.nowUnix)
			}
		} else if hasSeen {
			var maxSeen uint32
			ids := make([]string, 0, len(seen.By))
			for id, n := range seen.By {
				ids = append(ids, id)
				if n > maxSeen {
					maxSeen = n
				}
			}
			sort.Strings(ids)
			names := make([]string, 0, len(ids))
			for _, id := range ids {
				names = append(names, cookieMachineNameFor(clients, id))
			}
			count = int(maxSeen)
			source = strings.Join(names, ", ")
		}

		hasRule := false
		for _, rule := range idx.Policy.Rules {
			if strings.EqualFold(rule.Pattern, domain) {
				hasRule = true
				break
			}
		}
		if !hasRule {
			for _, k := range idx.Policy.Revoked {
				if strings.EqualFold(k.Domain, domain) {
					hasRule = true
					break
				}
			}
		}
		rowSinks := ""
		if st == cookies.StatusKept {
			rowSinks = sinksStr
		}

		subtitle := ""
		switch {
		case inVault:
			subtitle = "from " + source
			if rowSinks != "" {
				subtitle += " → " + rowSinks
			}
			if synced != "" {
				subtitle += " · synced " + synced
			}
		case st == cookies.StatusKept:
			subtitle = "Waiting for sharing browser to sync"
			if rowSinks != "" {
				subtitle += " → " + rowSinks
			}
		case source != "":
			subtitle = fmt.Sprintf("seen on %s · stays on device", source)
		}

		statusLabel := "Not synced"
		statusTone := coreui.ToneNeutral
		switch st {
		case cookies.StatusKept:
			statusLabel = "Synced"
			statusTone = coreui.ToneLive
		case cookies.StatusRevoked:
			statusLabel = "Blocked"
			statusTone = coreui.ToneProblem
		case cookies.StatusNotSynced:
		}
		badges := []coreui.Badge{{Label: statusLabel, Tone: statusTone}}
		if isNew {
			badges = append(badges, coreui.Badge{Label: "New", Tone: coreui.ToneAccent})
		}

		var rowActions []coreui.Action
		if c.auth.SignedIn {
			if st != cookies.StatusKept {
				rowActions = append(rowActions, coreui.Action{
					ID:                 "cookies_site_add",
					Label:              "Allow",
					Kind:               coreui.ActionMutate,
					Target:             domain,
					Payload:            map[string]string{"domain": domain},
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				})
			}
			if st != cookies.StatusRevoked {
				rowActions = append(rowActions, coreui.Action{
					ID:                 "cookies_site_revoke",
					Label:              "Block",
					Kind:               coreui.ActionMutate,
					Target:             domain,
					Payload:            map[string]string{"domain": domain},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Remove %s from Mixtape and your agent machines' browsers?", domain),
				})
			}
			if hasRule {
				rowActions = append(rowActions, coreui.Action{
					ID:                 "cookies_site_remove",
					Label:              "Remove",
					Kind:               coreui.ActionMutate,
					Target:             domain,
					Payload:            map[string]string{"domain": domain},
					RequiresEditUnlock: true,
				})
			}
		}

		// Expandable Details: cookie metadata list (name, path, flags, expiry — NEVER values!).
		var cookieRows []coreui.ListRow
		if inVault {
			for _, cm := range entry.Cookies {
				var cBadges []coreui.Badge
				if cm.HTTPOnly {
					cBadges = append(cBadges, coreui.Badge{Label: "HttpOnly", Tone: coreui.ToneNeutral})
				}
				if cm.Secure {
					cBadges = append(cBadges, coreui.Badge{Label: "Secure", Tone: coreui.ToneNeutral})
				}
				if lbl := cm.SameSite.Label(); lbl != "" {
					cBadges = append(cBadges, coreui.Badge{Label: "SameSite=" + lbl, Tone: coreui.ToneNeutral})
				}
				if cm.BoundHint {
					cBadges = append(cBadges, coreui.Badge{Label: "Bound", Tone: coreui.ToneWarn})
				}
				var cActs []coreui.Action
				if c.auth.SignedIn {
					cActs = append(cActs, coreui.Action{
						ID:                 "cookies_site_revoke",
						Label:              "Block",
						Kind:               coreui.ActionMutate,
						Target:             domain + "/" + cm.Name,
						Payload:            map[string]string{"domain": domain, "name": cm.Name, "path": cm.Path},
						Tone:               coreui.ActionToneDanger,
						RequiresEditUnlock: true,
					})
				}
				cookieRows = append(cookieRows, coreui.ListRow{
					ID:       "cookie-" + domain + "-" + cm.Name + "-" + cm.Path,
					Title:    cm.Name,
					Subtitle: cm.Path,
					Meta:     cookieExpiryLabelFor(cm, c.nowUnix),
					Badges:   cBadges,
					Actions:  cActs,
				})
			}
		}
		var detailSections []coreui.Section
		if len(cookieRows) > 0 {
			detailSections = append(detailSections, coreui.Section{
				ID:    "cookies-list-" + domain,
				Title: "Cookies",
				Count: len(cookieRows),
				Rows:  cookieRows,
			})
		}

		allEntries = append(allEntries, domainEntry{
			domain:  domain,
			status:  st,
			inVault: inVault,
			source:  source,
			sinks:   rowSinks,
			synced:  synced,
			isNew:   isNew,
			count:   count,
			hasRule: hasRule,
			row: coreui.ListRow{
				ID:         "site-" + domain,
				Title:      domain,
				Subtitle:   subtitle,
				Meta:       fmt.Sprintf("%d", count),
				Stripe:     "cookies",
				StatusTone: statusTone,
				Badges:     badges,
				Actions:    rowActions,
				Details: &coreui.RowDetails{
					Summary:  "Opening shows each cookie's name, flags and expiry, never its value.",
					Sections: detailSections,
					Actions:  rowActions,
				},
			},
		})
	}

	sort.Slice(allEntries, func(i, j int) bool {
		ri, rj := cookieStatusRankOf(allEntries[i].status), cookieStatusRankOf(allEntries[j].status)
		if ri != rj {
			return ri < rj
		}
		return allEntries[i].domain < allEntries[j].domain
	})

	s.CountLabel = fmt.Sprintf("%s · %s", countLabel(keptCount, "domain", "domains"), countLabel(cookiesKept, "cookie", "cookies"))

	// Show filter tabs matching cookieShowChoices.
	show := c.show
	validShow := show == "all" || show == "kept" || show == "revoked" ||
		(show == "not" && notSyncedCount > 0) ||
		(show == "new" && blocklist)
	if !validShow {
		if c.query == "" && keptCount > 0 {
			show = "kept"
		} else {
			show = "all"
		}
	}
	tabRoute := func(val string) string {
		q := url.Values{}
		q.Set("show", val)
		if c.query != "" {
			q.Set("q", c.query)
		}
		return "/cookies?" + q.Encode()
	}
	tabs := []coreui.Tab{
		{ID: "kept", Label: "Synced", Route: tabRoute("kept"), Count: keptCount, Active: show == "kept"},
	}
	if notSyncedCount > 0 {
		tabs = append(tabs, coreui.Tab{ID: "not", Label: "Not synced", Route: tabRoute("not"), Count: notSyncedCount, Active: show == "not"})
	}
	tabs = append(tabs,
		coreui.Tab{ID: "revoked", Label: "Blocked", Route: tabRoute("revoked"), Count: revokedCount, Active: show == "revoked"},
		coreui.Tab{ID: "all", Label: "All", Route: tabRoute("all"), Count: len(allEntries), Active: show == "all"},
	)
	if blocklist && show == "new" {
		tabs = append(tabs, coreui.Tab{ID: "new", Label: "New", Route: tabRoute("new"), Active: true})
	}
	s.Tabs = tabs

	qLow := strings.ToLower(c.query)
	var siteRows []coreui.ListRow
	for _, de := range allEntries {
		if qLow != "" && !strings.Contains(strings.ToLower(de.domain), qLow) {
			matchedCookie := false
			if entry, okE := idx.Domains[de.domain]; okE {
				for _, cm := range entry.Cookies {
					if strings.Contains(strings.ToLower(cm.Name), qLow) {
						matchedCookie = true
						break
					}
				}
			}
			if !matchedCookie {
				continue
			}
		}
		switch show {
		case "kept":
			if de.status != cookies.StatusKept {
				continue
			}
		case "not":
			if de.status != cookies.StatusNotSynced {
				continue
			}
		case "revoked":
			if de.status != cookies.StatusRevoked {
				continue
			}
		case "new":
			if !de.isNew {
				continue
			}
		}
		siteRows = append(siteRows, de.row)
	}

	var domainForm *coreui.Form
	if c.auth.SignedIn {
		if blocklist || show == "revoked" {
			domainForm = &coreui.Form{
				ID:                 "cookies-block-site",
				Title:              "Block a website",
				SubmitLabel:        "Block website",
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "cookies_site_revoke",
					Label:              "Block website",
					Kind:               coreui.ActionMutate,
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{
					{Name: "domain", Label: "Website", Kind: coreui.FieldText, Placeholder: "Block a website (e.g. bank.com or https://mail.example.com)", Required: true},
				},
			}
		} else {
			domainForm = &coreui.Form{
				ID:                 "cookies-add-site",
				Title:              "Allow or block a website",
				SubmitLabel:        "Allow website",
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "cookies_site_add",
					Label:              "Allow website",
					Kind:               coreui.ActionMutate,
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{
					{Name: "domain", Label: "Website", Kind: coreui.FieldText, Placeholder: "Allow or block a website (e.g. github.com or https://linear.app)", Required: true},
				},
				SecondaryActions: []coreui.Action{{
					ID:                 "cookies_site_revoke",
					Label:              "Block",
					Kind:               coreui.ActionMutate,
					Tone:               coreui.ActionToneDefault,
					RequiresEditUnlock: true,
				}},
			}
		}
	}

	s.Sections = append(s.Sections, coreui.Section{
		ID:        "cookies-domains",
		Title:     "Domains",
		Count:     len(siteRows),
		Stripe:    "cookies",
		Rows:      siteRows,
		EmptyText: "No domains match.",
		Form:      domainForm,
	})

	// Section 4: Collapsible From your browsers (Discovered) in allowlist mode.
	if !blocklist {
		discRows := c.buildDiscoveredCookieRowsUI(idx, hubHost, clients, qLow)
		if len(discRows) > 0 {
			s.Sections = append(s.Sections, coreui.Section{
				ID:          "cookies-discovered",
				Title:       "From your browsers",
				Count:       len(discRows),
				Stripe:      "cookies",
				InfoPopover: "Domain names read read-only from sharing machines' browsers without decrypting cookies or touching your OS keychain. Banking, password-manager, government, and blocked sites are excluded.",
				AdvancedCLI: "mxtp cookies discover",
				Rows:        discRows,
				Collapsible: true,
			})
		}
	}

	return s
}

func (c *buildContext) buildDiscoveredCookieRowsUI(idx cookies.CookieIndex, hubHost string, clients []hubapi.Client, qLow string) []coreui.ListRow {
	var hard []string
	if hubHost != "" {
		hard = []string{hubHost}
	}
	type agg struct {
		machines map[string]struct{}
		browsers map[cookies.Browser]struct{}
	}
	grouped := make(map[string]*agg)
	for _, cl := range clients {
		if cl.Report == nil {
			continue
		}
		for _, item := range cl.Report.CookieDomainsDiscovered {
			domain, ok := cookies.NormalizeDiscoveredCookieDomain(item.Domain)
			if !ok {
				continue
			}
			if hubHost != "" && cookies.RuleMatches(hubHost, domain) {
				continue
			}
			if idx.Policy.DomainStatus(domain, hard) != cookies.StatusNotSynced {
				continue
			}
			if _, inVault := idx.Domains[domain]; inVault {
				continue
			}
			ruled := false
			for _, r := range idx.Policy.Rules {
				if cookies.RuleMatches(r.Pattern, domain) {
					ruled = true
					break
				}
			}
			if ruled {
				continue
			}
			entry := grouped[domain]
			if entry == nil {
				entry = &agg{
					machines: make(map[string]struct{}),
					browsers: make(map[cookies.Browser]struct{}),
				}
				grouped[domain] = entry
			}
			entry.machines[cl.Machine] = struct{}{}
			for _, b := range item.Browsers {
				entry.browsers[b] = struct{}{}
			}
		}
	}
	domains := make([]string, 0, len(grouped))
	for d := range grouped {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	out := make([]coreui.ListRow, 0, len(domains))
	for _, d := range domains {
		entry := grouped[d]
		machines := make([]string, 0, len(entry.machines))
		for m := range entry.machines {
			machines = append(machines, m)
		}
		sort.Strings(machines)
		browsers := make([]string, 0, len(entry.browsers))
		for b := range entry.browsers {
			browsers = append(browsers, b.Name())
		}
		sort.Strings(browsers)
		if qLow != "" {
			matched := strings.Contains(d, qLow)
			for _, m := range machines {
				if strings.Contains(strings.ToLower(m), qLow) {
					matched = true
					break
				}
			}
			if !matched {
				for _, b := range browsers {
					if strings.Contains(strings.ToLower(b), qLow) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}
		var badges []coreui.Badge
		for _, m := range machines {
			badges = append(badges, coreui.Badge{Label: m, Tone: coreui.ToneNeutral})
		}
		for _, b := range browsers {
			badges = append(badges, coreui.Badge{Label: b, Tone: coreui.ToneNeutral})
		}
		var acts []coreui.Action
		if c.auth.SignedIn {
			acts = append(acts, coreui.Action{
				ID:                 "cookies_site_add",
				Label:              "Add",
				Kind:               coreui.ActionMutate,
				Target:             d,
				Payload:            map[string]string{"domain": d},
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			})
		}
		out = append(out, coreui.ListRow{
			ID:      "discovered-" + d,
			Title:   d,
			Stripe:  "cookies",
			Badges:  badges,
			Actions: acts,
		})
	}
	return out
}

// ---------------------------------------------------------------- Machines (/machines)

func (c *buildContext) buildMachines(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Machines", "")
	if !c.live || c.state == nil || c.state.Writer == nil {
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "machines-offline",
			Title:     "Machines",
			EmptyText: "Connect to your hub to view paired machines.",
		})
		return s
	}
	s.HeaderActions = []coreui.Action{
		{
			ID:                 "pair_code_create",
			Label:              "Pair machine",
			Kind:               coreui.ActionMutate,
			Tone:               coreui.ActionTonePrimary,
			RequiresEditUnlock: true,
		},
	}

	clients := c.state.Writer.Clients.List()
	s.CountLabel = countLabel(len(clients), "machine", "machines")
	rows := make([]coreui.ListRow, 0, len(clients))
	for _, cl := range clients {
		tone := coreui.ToneNeutral
		status := "Synced"
		if cl.Report != nil && len(cl.Report.Problems) > 0 {
			tone = coreui.ToneProblem
			status = countLabel(len(cl.Report.Problems), "fault", "faults")
		} else if cl.NeedsNewerClient() {
			tone = coreui.ToneWarn
			status = "Update available"
		}
		meta := ""
		if cl.ClientVersion != nil && *cl.ClientVersion != "" {
			meta = "v" + strings.TrimPrefix(*cl.ClientVersion, "v")
		}
		rows = append(rows, coreui.ListRow{
			ID:         cl.ID,
			Title:      cl.Machine,
			Subtitle:   cl.User,
			Meta:       meta,
			StatusTone: tone,
			Badges:     []coreui.Badge{{Label: status, Tone: tone}},
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "machines-list",
		Title:     "Paired machines",
		Rows:      rows,
		EmptyText: "No machines paired yet.",
	})
	return s
}

// ---------------------------------------------------------------- Agents (/agents)

func (c *buildContext) buildAgentsRoute(normPath string, segs []string, qVals url.Values) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildAgentsList(normPath), nil
	}
	if len(segs) == 2 {
		slug := segs[1]
		ws, found := c.findWorkspace(slug)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: agent %s", ErrNotFound, slug)
		}
		return c.buildAgentDetail(normPath, ws, qVals.Get("tab")), nil
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) findWorkspace(slug string) (coreagents.WorkspaceView, bool) {
	for _, ws := range c.cat.Workspaces {
		if string(ws.Config.Slug) == slug {
			return ws, true
		}
	}
	return coreagents.WorkspaceView{}, false
}

func (c *buildContext) buildAgentsList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Agents", "")
	s.CountLabel = countLabel(len(c.cat.Workspaces), "workspace", "workspaces")
	var rows []coreui.ListRow
	for _, ws := range c.cat.Workspaces {
		title := ws.Config.DisplayName
		if title == "" {
			title = string(ws.Config.Slug)
		}
		if !matchesQuery(c.query, title, string(ws.Config.Slug), ws.Config.Provider.ID()) {
			continue
		}
		rows = append(rows, coreui.ListRow{
			ID:          string(ws.Config.Slug),
			Title:       title,
			Subtitle:    ws.Config.Provider.ID(),
			AvatarColor: ws.Config.AvatarColor,
			Badges:      []coreui.Badge{{Label: string(ws.Config.Mode), Tone: coreui.ToneNeutral}},
			Route:       "/agents/" + url.PathEscape(string(ws.Config.Slug)),
		})
	}
	var emptyActions []coreui.Action
	if len(rows) == 0 {
		if c.hubURL != "" {
			emptyActions = []coreui.Action{{
				ID:     "connect-agent",
				Label:  "Connect agent",
				Kind:   coreui.ActionOpenExternal,
				Target: c.hubURL + "/agents?connect=1",
				Tone:   coreui.ActionTonePrimary,
			}}
		} else {
			emptyActions = []coreui.Action{{
				ID:    "open-machines",
				Label: "Pair machine",
				Kind:  coreui.ActionNavigate,
				Route: "/machines",
				Tone:  coreui.ActionTonePrimary,
			}}
		}
	}
	secCount := 0
	if c.query != "" {
		secCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "agents-list",
		Title:     "Agent workspaces",
		Count:     secCount,
		Rows:      rows,
		Actions:   emptyActions,
		EmptyText: "No agent workspaces connected.",
	})
	return s
}

func (c *buildContext) buildAgentDetail(normPath string, ws coreagents.WorkspaceView, tab string) coreui.Screen {
	title := ws.Config.DisplayName
	if title == "" {
		title = string(ws.Config.Slug)
	}
	slug := string(ws.Config.Slug)
	s := c.baseScreen(normPath, "detail", title, "")
	s.IsDetailTitle = true
	s.BackRoute = "/agents"
	if tab == "" {
		tab = "instructions"
	}
	base := "/agents/" + url.PathEscape(slug)
	s.Tabs = []coreui.Tab{
		{ID: "instructions", Label: "Instructions", Route: base + "?tab=instructions", Active: tab == "instructions"},
		{ID: "memory", Label: "Memory", Route: base + "?tab=memory", Count: len(ws.Memory), Active: tab == "memory"},
		{ID: "skills", Label: "Skills", Route: base + "?tab=skills", Count: len(ws.Config.Skills), Active: tab == "skills"},
		{ID: "routines", Label: "Routines", Route: base + "?tab=routines", Count: len(ws.Routines), Active: tab == "routines"},
		{ID: "mcp", Label: "MCP", Route: base + "?tab=mcp", Active: tab == "mcp"},
	}

	if c.live {
		if ws.Config.Provider != coreagents.ProviderDot {
			nextMode := string(coreagents.SyncModeTwoWay)
			modeLabel := "Enable two-way sync"
			modePayload := map[string]string{"slug": slug, "mode": nextMode, "confirm": "true"}
			modeConfirm := fmt.Sprintf("Enable two-way sync for %q? Edits on this hub can be pushed to your machines.", title)
			if ws.Config.Mode == coreagents.SyncModeTwoWay {
				nextMode = string(coreagents.SyncModeBackup)
				modeLabel = "Switch to backup only"
				modePayload = map[string]string{"slug": slug, "mode": nextMode}
				modeConfirm = ""
			}
			s.HeaderActions = append(s.HeaderActions, coreui.Action{
				ID:                 "agent_mode",
				Label:              modeLabel,
				Kind:               coreui.ActionMutate,
				Target:             slug,
				Payload:            modePayload,
				RequiresEditUnlock: true,
				ConfirmText:        modeConfirm,
			})
		}
		s.HeaderActions = append(s.HeaderActions, coreui.Action{
			ID:                 "agent_disconnect",
			Label:              "Disconnect",
			Kind:               coreui.ActionMutate,
			Target:             slug,
			Payload:            map[string]string{"slug": slug},
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        fmt.Sprintf("Disconnect agent workspace %q?", title),
		})
	}

	switch tab {
	case "memory":
		rows := make([]coreui.ListRow, 0, len(ws.Memory))
		for _, f := range ws.Memory {
			rows = append(rows, coreui.ListRow{ID: f.RelPath, Title: f.Name, Subtitle: f.RelPath})
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-memory", Title: "Memory", Count: len(rows), Rows: rows, EmptyText: "No memory files."})
	case "skills":
		rows := make([]coreui.ListRow, 0, len(ws.Config.Skills))
		for _, sk := range ws.Config.Skills {
			rows = append(rows, coreui.ListRow{ID: string(sk), Title: string(sk)})
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-skills", Title: "Skills", Count: len(rows), Rows: rows, EmptyText: "No skills attached."})
	case "routines":
		rows := make([]coreui.ListRow, 0, len(ws.Routines))
		for _, f := range ws.Routines {
			rows = append(rows, coreui.ListRow{ID: f.RelPath, Title: f.Name, Subtitle: f.RelPath})
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-routines", Title: "Routines", Count: len(rows), Rows: rows, EmptyText: "No routines."})
	case "mcp":
		md := ""
		if ws.MCPServers != nil {
			md = string(ws.MCPServers.Body.Raw())
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-mcp", Title: "MCP servers", Markdown: coreui.ParseMarkdown(md), EmptyText: "No MCP servers recorded."})
	default:
		md := ""
		if ws.Instructions != nil {
			md = string(ws.Instructions.Body.Raw())
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-instructions", Title: "Instructions", Markdown: coreui.ParseMarkdown(md), EmptyText: "No instructions file."})
	}
	return s
}

// ---------------------------------------------------------------- Routines (/routines)

func (c *buildContext) buildRoutinesRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildRoutinesList(normPath), nil
	}
	if len(segs) == 2 {
		slug := segs[1]
		for _, r := range c.cat.Routines {
			if string(r.Config.Slug) == slug {
				return c.buildRoutineDetail(normPath, r), nil
			}
		}
		return coreui.Screen{}, fmt.Errorf("%w: routine %s", ErrNotFound, slug)
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) buildRoutinesList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Routines", "")
	s.BackRoute = "/settings"
	s.CountLabel = countLabel(len(c.cat.Routines), "routine", "routines")
	var rows []coreui.ListRow
	for _, r := range c.cat.Routines {
		title := r.Config.EffectiveTitle()
		if !matchesQuery(c.query, title, string(r.Config.Slug), r.Config.Project) {
			continue
		}
		tone := coreui.ToneNeutral
		state := "Off"
		if r.Config.Enabled {
			tone = coreui.ToneLive
			state = "Active"
		}
		rows = append(rows, coreui.ListRow{
			ID:         string(r.Config.Slug),
			Title:      title,
			Subtitle:   r.Config.Project,
			StatusTone: tone,
			Badges:     []coreui.Badge{{Label: state, Tone: tone}, {Label: r.Config.Source.DisplayName(), Tone: coreui.ToneNeutral}},
			Route:      "/routines/" + url.PathEscape(string(r.Config.Slug)),
		})
	}
	var emptyActions []coreui.Action
	if len(rows) == 0 {
		if c.hubURL != "" {
			emptyActions = []coreui.Action{{
				ID:     "configure-routines",
				Label:  "Configure backups",
				Kind:   coreui.ActionOpenExternal,
				Target: c.hubURL + "/routines#t3-backup-settings",
				Tone:   coreui.ActionTonePrimary,
			}}
		} else {
			emptyActions = []coreui.Action{{
				ID:    "open-machines",
				Label: "Open Machines",
				Kind:  coreui.ActionNavigate,
				Route: "/machines",
				Tone:  coreui.ActionTonePrimary,
			}}
		}
	}
	secCount := 0
	if c.query != "" {
		secCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "routines-list",
		Title:     "Routines",
		Count:     secCount,
		Rows:      rows,
		Actions:   emptyActions,
		EmptyText: "No routines backed up.",
	})
	return s
}

func (c *buildContext) buildRoutineDetail(normPath string, r coreroutines.RoutineView) coreui.Screen {
	s := c.baseScreen(normPath, "detail", r.Config.EffectiveTitle(), "")
	s.IsDetailTitle = true
	s.BackRoute = "/routines"
	prompt := ""
	if r.Prompt != nil {
		prompt = r.Prompt.Body.Raw()
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "routine-prompt",
		Title:       "Prompt",
		Description: r.Config.Source.DisplayName(),
		Markdown:    coreui.ParseMarkdown(prompt),
		EmptyText:   "No prompt recorded.",
	})
	return s
}

// ---------------------------------------------------------------- Artifacts (/artifacts)

func (c *buildContext) listArtifacts() []artifacts.Artifact {
	if c.live && c.state != nil && c.state.Artifacts != nil {
		if list, err := c.state.Artifacts.List(false); err == nil {
			return list
		}
	}
	return c.localArts
}

func (c *buildContext) buildArtifactsRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildArtifactsList(normPath), nil
	}
	if len(segs) == 2 {
		slug := segs[1]
		for _, a := range c.listArtifacts() {
			if string(a.Slug) == slug {
				return c.buildArtifactDetail(normPath, a), nil
			}
		}
		return coreui.Screen{}, fmt.Errorf("%w: artifact %s", ErrNotFound, slug)
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) artifactExternalURL(slug string) string {
	if c.hubURL != "" {
		return c.hubURL + "/a/" + url.PathEscape(slug) + "/"
	}
	return "/a/" + url.PathEscape(slug) + "/"
}

func (c *buildContext) buildArtifactsList(normPath string) coreui.Screen {
	list := c.listArtifacts()
	s := c.baseScreen(normPath, "list", "Artifacts", "")
	s.CountLabel = countLabel(len(list), "artifact", "artifacts")
	if !c.artifactsOn {
		var bannerActions []coreui.Action
		if c.live {
			bannerActions = []coreui.Action{{
				ID:                 "settings_save",
				Label:              "Enable Artifacts",
				Kind:               coreui.ActionMutate,
				Target:             "/artifacts",
				Payload:            map[string]string{"artifacts": "true"},
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			}}
		} else {
			bannerActions = []coreui.Action{{
				ID:    "open-settings",
				Label: "Open Settings",
				Kind:  coreui.ActionNavigate,
				Route: "/settings",
				Tone:  coreui.ActionTonePrimary,
			}}
		}
		s.Banners = append(s.Banners, coreui.Banner{
			Tone:    coreui.ToneWarn,
			Title:   "Artifacts are turned off",
			Body:    "Enable Artifacts to publish, version, and share HTML reports, diagrams, and static pages from Mixtape Hub.",
			Actions: bannerActions,
		})
	}
	var rows []coreui.ListRow
	for _, a := range list {
		title := a.Title
		if title == "" {
			title = string(a.Slug)
		}
		if !matchesQuery(c.query, title, string(a.Slug), a.Description) {
			continue
		}
		rows = append(rows, coreui.ListRow{
			ID:       string(a.Slug),
			Title:    title,
			Subtitle: a.Description,
			Badges:   []coreui.Badge{{Label: string(a.Visibility.Effective()), Tone: coreui.ToneNeutral}},
			Route:    "/artifacts/" + url.PathEscape(string(a.Slug)),
			Actions: []coreui.Action{{
				ID:     "open-artifact",
				Label:  "Open in browser",
				Kind:   coreui.ActionOpenExternal,
				Target: c.artifactExternalURL(string(a.Slug)),
			}},
		})
	}
	var emptyActions []coreui.Action
	if len(rows) == 0 {
		if c.artifactsOn {
			if c.hubURL != "" {
				emptyActions = []coreui.Action{{
					ID:     "publish-artifact",
					Label:  "Publish artifact",
					Kind:   coreui.ActionOpenExternal,
					Target: c.hubURL + "/artifacts#publish",
					Tone:   coreui.ActionTonePrimary,
				}}
			} else {
				emptyActions = []coreui.Action{{
					ID:    "open-settings",
					Label: "Open Settings",
					Kind:  coreui.ActionNavigate,
					Route: "/settings",
					Tone:  coreui.ActionTonePrimary,
				}}
			}
		} else {
			emptyActions = []coreui.Action{{
				ID:    "open-settings",
				Label: "Open Settings",
				Kind:  coreui.ActionNavigate,
				Route: "/settings",
			}}
		}
	}
	secCount := 0
	if c.query != "" {
		secCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "artifacts-list",
		Title:     "Artifacts",
		Count:     secCount,
		Rows:      rows,
		Actions:   emptyActions,
		EmptyText: "No artifacts published yet.",
	})
	return s
}

func (c *buildContext) buildArtifactDetail(normPath string, a artifacts.Artifact) coreui.Screen {
	title := a.Title
	if title == "" {
		title = string(a.Slug)
	}
	s := c.baseScreen(normPath, "detail", title, "")
	s.IsDetailTitle = true
	s.BackRoute = "/artifacts"
	s.HeaderActions = []coreui.Action{{
		ID:     "open-artifact",
		Label:  "Open in browser",
		Kind:   coreui.ActionOpenExternal,
		Target: c.artifactExternalURL(string(a.Slug)),
		Tone:   coreui.ActionTonePrimary,
	}}
	meta := fmt.Sprintf("**Slug:** `%s`\n\n**Visibility:** `%s`\n\n**Latest version:** `v%d`", a.Slug, a.Visibility.Effective(), a.Latest)
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "artifact-summary",
		Title:       title,
		Description: a.Description,
		Markdown:    coreui.ParseMarkdown(meta),
	})
	if c.live && c.state != nil && c.state.Artifacts != nil {
		if shares, err := c.state.Artifacts.Shares(a.Slug); err == nil && len(shares) > 0 {
			rows := make([]coreui.ListRow, 0, len(shares))
			for _, sh := range shares {
				rows = append(rows, coreui.ListRow{
					ID:       sh.ID,
					Title:    sh.Label,
					Subtitle: formatDay(sh.CreatedAt),
				})
			}
			s.Sections = append(s.Sections, coreui.Section{
				ID:    "artifact-shares",
				Title: "Share links",
				Count: len(rows),
				Rows:  rows,
			})
		}
	}
	return s
}

// ---------------------------------------------------------------- Settings (/settings)

func (c *buildContext) buildSettings(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "settings", "Settings", "")

	// 1. Background sync section.
	syncActions := []coreui.Action{}
	if c.live {
		if c.auth.SyncState == coreui.SyncPaused {
			syncActions = append(syncActions, coreui.Action{
				ID:                 "sync_resume",
				Label:              "Resume sync",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			})
		} else {
			syncActions = append(syncActions, coreui.Action{
				ID:                 "sync_pause",
				Label:              "Pause sync",
				Kind:               coreui.ActionMutate,
				RequiresEditUnlock: true,
			})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "sync",
		Title:       "Background sync",
		Description: c.auth.SyncLabel,
		Actions:     syncActions,
	})

	// 2. Passkey edit-unlock window section.
	unlockActions := []coreui.Action{}
	if c.auth.EditUnlocked {
		unlockActions = append(unlockActions, coreui.Action{
			ID:    "lock_edit",
			Label: "Lock edits now",
			Kind:  coreui.ActionLockEdit,
		})
	} else {
		unlockActions = append(unlockActions, coreui.Action{
			ID:    "unlock_edit",
			Label: "Unlock editing",
			Kind:  coreui.ActionUnlockEdit,
			Tone:  coreui.ActionTonePrimary,
		})
	}
	ttlVal := fmt.Sprintf("%d", c.auth.VerifyTTLSecs)
	var windowForm *coreui.Form
	if c.live {
		windowForm = &coreui.Form{
			ID:                 "passkey-window",
			SubmitLabel:        "Save window",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "passkey_window_save",
				Label:              "Save window",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{{
				Name:    "seconds",
				Label:   "Passkey verification window",
				Kind:    coreui.FieldSelect,
				Value:   ttlVal,
				Options: verifyTTLOptions(),
			}},
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:      "passkey-window",
		Title:   "Edit unlock",
		Actions: unlockActions,
		Form:    windowForm,
	})

	if !c.live || c.state == nil || c.state.Writer == nil {
		return s
	}

	// 3. Dreaming 3-way scopes.
	dreamCfg := hubapi.ReadDreamConfig(c.state.Sources.Knowledge)
	scopeOpts := []coreui.FieldOption{
		{Value: "off", Label: "Off"},
		{Value: "suggest", Label: "Suggest"},
		{Value: "on", Label: "On"},
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "dreaming",
		Title:       "Dreaming",
		InfoPopover: "Periodically consolidates memory notes, prunes stale instructions, and refines skills across your machines. Off disables consolidation; Suggest queues proposals for review; On applies updates automatically.",
		Form: &coreui.Form{
			ID:                 "dream-settings",
			SubmitLabel:        "Save dreaming",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "dream_save",
				Label:              "Save dreaming",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "memory", Label: "Memory", Kind: coreui.FieldSegmented, Value: string(dreamCfg.Scopes.Memory), Options: scopeOpts},
				{Name: "instructions", Label: "Instructions", Kind: coreui.FieldSegmented, Value: string(dreamCfg.Scopes.Instructions), Options: scopeOpts},
				{Name: "skills", Label: "Skills", Kind: coreui.FieldSegmented, Value: string(dreamCfg.Scopes.Skills), Options: scopeOpts},
			},
		},
	})

	// 4. General & opt-in feature switches (Cookies, Artifacts, Push project repos).
	st := c.state.Writer.Settings()
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "features",
		Title:       "Features",
		InfoPopover: "Push project repos after save automatically pushes git commits to your configured remote after edits in Mixtape. Browser sign-ins (Cookies) and Artifacts are optional Hub features you can turn on anytime.",
		Form: &coreui.Form{
			ID:                 "settings-save",
			SubmitLabel:        "Save settings",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "settings_save",
				Label:              "Save settings",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "push_after_save", Label: "Push project repos after save", Kind: coreui.FieldToggle, Value: boolStr(st.PushAfterSave)},
				{Name: "cookies", Label: "Browser sign-ins (Cookies)", Kind: coreui.FieldToggle, Value: boolStr(c.cookiesOn)},
				{Name: "artifacts", Label: "Artifacts", Kind: coreui.FieldToggle, Value: boolStr(c.artifactsOn)},
			},
		},
	})

	// 5. Passkeys list.
	if c.state.Writer.Signer != nil {
		keys := c.state.Writer.Signer.Keys()
		kRows := make([]coreui.ListRow, 0, len(keys))
		for _, k := range keys {
			addedBy := ""
			if k.AddedBy != nil {
				addedBy = *k.AddedBy
			}
			kRows = append(kRows, coreui.ListRow{
				ID:       k.ID,
				Title:    k.Name,
				Subtitle: addedBy,
				Meta:     formatDay(k.Added),
			})
		}
		var passkeyActions []coreui.Action
		if c.hubURL != "" {
			passkeyActions = []coreui.Action{{
				ID:     "add-passkey",
				Label:  "Add passkey",
				Kind:   coreui.ActionOpenExternal,
				Target: c.hubURL + "/settings#passkeys",
			}}
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "passkeys",
			Title:     "Passkeys",
			Count:     len(kRows),
			Rows:      kRows,
			Actions:   passkeyActions,
			EmptyText: "No passkeys enrolled.",
		})
	}

	// 6. CLI tokens list (names only, NEVER secrets).
	if c.state.Writer.Tokens != nil {
		tokens, tokErr := c.state.Writer.Tokens.List()
		if tokErr != nil {
			tokens = nil
		}
		sort.Slice(tokens, func(i, j int) bool { return tokens[i].Name < tokens[j].Name })
		tRows := make([]coreui.ListRow, 0, len(tokens))
		for _, tok := range tokens {
			tRows = append(tRows, coreui.ListRow{
				ID:    tok.ID,
				Title: tok.Name,
				Meta:  formatDay(tok.Created),
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "cli-tokens",
			Title:     "CLI tokens",
			Count:     len(tRows),
			Rows:      tRows,
			EmptyText: "No CLI tokens.",
		})
	}

	// 7. Updates section.
	updateActions := []coreui.Action{
		{
			ID:                 "check_updates",
			Label:              "Check for updates",
			Kind:               coreui.ActionMutate,
			RequiresEditUnlock: true,
		},
	}
	if c.auth.UpdateAvailable {
		updateActions = append(updateActions, coreui.Action{
			ID:                 "apply_updates",
			Label:              "Update to " + c.auth.UpdateVersion,
			Kind:               coreui.ActionMutate,
			Tone:               coreui.ActionTonePrimary,
			RequiresEditUnlock: true,
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:      "updates",
		Title:   "Updates",
		Actions: updateActions,
	})

	return s
}

func boolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}
