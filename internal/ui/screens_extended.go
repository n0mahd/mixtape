package ui

import (
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/webauth"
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
		if entry == nil {
			continue
		}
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
			Label:              "Add a machine",
			Kind:               coreui.ActionMutate,
			Tone:               coreui.ActionTonePrimary,
			RequiresEditUnlock: true,
		},
		{
			ID:                 "send_update",
			Label:              "Send update",
			Kind:               coreui.ActionMutate,
			RequiresEditUnlock: true,
		},
	}

	// Optional active pair-code display card (Hub URL, code, mixtape://pair/..., collapsible CLI).
	if c.pairCode != "" {
		pairRows := []coreui.ListRow{}
		if c.hubURL != "" {
			pairRows = append(pairRows, coreui.ListRow{
				ID:      "pair-hub-url",
				Title:   "Hub address",
				Meta:    c.hubURL,
				Actions: []coreui.Action{{ID: "copy-pair-hub", Label: "Copy", Kind: coreui.ActionLocalCmd, Payload: map[string]string{"copy": c.hubURL}}},
			})
		}
		pairRows = append(pairRows, coreui.ListRow{
			ID:      "pair-code",
			Title:   "Pairing code",
			Meta:    c.pairCode,
			Actions: []coreui.Action{{ID: "copy-pair-code", Label: "Copy", Kind: coreui.ActionLocalCmd, Payload: map[string]string{"copy": c.pairCode}}},
		})
		if c.pairDeepLink != "" {
			pairRows = append(pairRows, coreui.ListRow{
				ID:    "pair-deeplink",
				Title: "Mixtape Desktop link",
				Meta:  c.pairDeepLink,
				Actions: []coreui.Action{
					{ID: "copy-pair-link", Label: "Copy link", Kind: coreui.ActionLocalCmd, Payload: map[string]string{"copy": c.pairDeepLink}},
				},
			})
		}
		pairCLI := c.pairCommand
		if pairCLI == "" && c.hubURL != "" {
			pairCLI = fmt.Sprintf("mxtp pair %s %s", c.hubURL, c.pairCode)
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "pair-card",
			Title:       "Add a machine",
			Description: "Single-use, valid for 15 minutes. Open Mixtape Desktop on the other computer and paste your Hub address and pairing code.",
			AdvancedCLI: pairCLI,
			Rows:        pairRows,
		})
	}

	wr := c.state.Writer
	var latestNum uint64
	if wr.Releases != nil {
		nums := wr.Releases.Numbers()
		if len(nums) > 0 {
			latestNum = nums[len(nums)-1]
		}
	}
	clients := wr.Clients.List()
	clientsByMachine := map[string][]hubapi.Client{}
	for _, cl := range clients {
		k := strings.ToLower(cl.Machine)
		clientsByMachine[k] = append(clientsByMachine[k], cl)
	}

	machineNames := c.allMachineNames()
	s.CountLabel = countLabel(len(machineNames), "machine", "machines")

	nowU64 := uint64(max(c.nowUnix, 0))
	const quietAfter uint64 = 5 * 60

	buildClientRows := func(machName string, mClients []hubapi.Client) []coreui.ListRow {
		out := make([]coreui.ListRow, 0, len(mClients))
		for _, cl := range mClients {
			var applied uint64
			hasApplied := false
			if cl.Report != nil && cl.Report.Release != nil {
				applied = *cl.Report.Release
				hasApplied = true
			}
			tone := coreui.ToneNeutral
			status := "No update yet"
			switch {
			case latestNum == 0:
				status = "No update yet"
			case hasApplied && applied >= latestNum:
				status = fmt.Sprintf("Update %d, up to date", applied)
				tone = coreui.ToneLive
			case hasApplied:
				status = fmt.Sprintf("Update %d, %d behind", applied, latestNum-applied)
				tone = coreui.ToneWarn
			default:
				status = "Hasn't applied an update"
				tone = coreui.ToneWarn
			}

			seen := "never seen"
			if cl.LastSeen != nil {
				var quiet uint64
				if nowU64 > *cl.LastSeen {
					quiet = nowU64 - *cl.LastSeen
				}
				if quiet >= quietAfter {
					if cl.Report != nil && cl.Report.LastContactError != nil {
						seen = fmt.Sprintf("can't reach the hub (%s) · last seen %s", cl.Report.LastContactError.Kind.Label(), formatRelTime(*cl.LastSeen, c.nowUnix))
						tone = coreui.ToneWarn
					} else {
						seen = "offline · last seen " + formatRelTime(*cl.LastSeen, c.nowUnix)
						if tone == coreui.ToneLive {
							tone = coreui.ToneNeutral
						}
					}
				} else {
					seen = "seen " + formatRelTime(*cl.LastSeen, c.nowUnix)
				}
			}

			statusBadgeTone := tone
			var faultRows []coreui.ListRow
			if cl.Report != nil {
				if len(cl.Report.ProblemItems) > 0 {
					for i, item := range cl.Report.ProblemItems {
						if !item.Kind.IsFault() {
							continue
						}
						tone = coreui.ToneProblem
						faultRows = append(faultRows, coreui.ListRow{
							ID:         fmt.Sprintf("fault-%s-%d", cl.ID, i),
							Title:      item.Text,
							StatusTone: coreui.ToneProblem,
							Badges:     []coreui.Badge{{Label: "Fault", Tone: coreui.ToneProblem}},
						})
					}
				} else if len(cl.Report.Problems) > 0 {
					for i, txt := range cl.Report.Problems {
						tone = coreui.ToneProblem
						faultRows = append(faultRows, coreui.ListRow{
							ID:         fmt.Sprintf("fault-%s-%d", cl.ID, i),
							Title:      txt,
							StatusTone: coreui.ToneProblem,
							Badges:     []coreui.Badge{{Label: "Fault", Tone: coreui.ToneProblem}},
						})
					}
				}
			}
			if cl.NeedsNewerClient() && tone != coreui.ToneProblem {
				tone = coreui.ToneWarn
			}
			if hasApplied && applied >= latestNum && len(faultRows) > 0 && statusBadgeTone == coreui.ToneLive {
				statusBadgeTone = coreui.ToneNeutral
			}

			badges := []coreui.Badge{{Label: status, Tone: statusBadgeTone}}
			if len(faultRows) > 0 {
				badges = append(badges, coreui.Badge{Label: countLabel(len(faultRows), "fault", "faults"), Tone: coreui.ToneProblem})
			} else if cl.NeedsNewerClient() {
				badges = append(badges, coreui.Badge{Label: "Update available", Tone: coreui.ToneWarn})
			}

			meta := ""
			if cl.ClientVersion != nil && *cl.ClientVersion != "" {
				meta = "mxtp " + strings.TrimPrefix(*cl.ClientVersion, "v")
			}

			gwState := "No gateway token"
			gwLive := false
			if c.state.Gateway != nil {
				if held, ok := c.state.Gateway.Tokens.Held(cl.ID); ok {
					switch held.Kind {
					case gateway.HeldNothing:
					case gateway.HeldActive:
						gwLive = true
						gwState = "Gateway token · active"
					case gateway.HeldRevoked:
						gwState = "Gateway token revoked"
					}
				}
			}

			facts := []coreui.Fact{
				{Key: "Account", Value: cl.User},
				{Key: "Status", Value: status + " · " + seen},
				{Key: "Gateway", Value: gwState},
			}
			if meta != "" {
				facts = append(facts, coreui.Fact{Key: "Version", Value: meta, Mono: true})
			}
			if cl.Report != nil && len(cl.Report.KeptEdits) > 0 {
				facts = append(facts, coreui.Fact{Key: "Local edits kept", Value: countLabel(len(cl.Report.KeptEdits), "edit", "edits")})
			}

			var acts []coreui.Action
			var detailActs []coreui.Action
			if gwLive {
				revokeAct := coreui.Action{
					ID:                 "machines_gateway_revoke",
					Label:              "Revoke gateway token",
					Kind:               coreui.ActionMutate,
					Target:             cl.ID,
					Payload:            map[string]string{"id": cl.ID},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Revoke gateway token for %s on %s? Its agents lose hub MCP servers.", cl.User, machName),
				}
				detailActs = append(detailActs, revokeAct)
			}
			unpairAct := coreui.Action{
				ID:                 "machines_unpair",
				Label:              "Unpair",
				Kind:               coreui.ActionMutate,
				Target:             cl.ID,
				Payload:            map[string]string{"id": cl.ID},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Unpair %s on %s? Its token stops working; files stay.", cl.User, machName),
			}
			acts = append(acts, unpairAct)
			detailActs = append(detailActs, unpairAct)

			var detailSections []coreui.Section
			if len(faultRows) > 0 {
				detailSections = append(detailSections, coreui.Section{
					ID:    "faults-" + cl.ID,
					Title: "Faults",
					Count: len(faultRows),
					Rows:  faultRows,
				})
			}

			out = append(out, coreui.ListRow{
				ID:         cl.ID,
				Title:      cl.User,
				Subtitle:   status + " · " + seen,
				Meta:       meta,
				StatusTone: tone,
				Badges:     badges,
				Actions:    acts,
				Details: &coreui.RowDetails{
					Facts:    facts,
					Sections: detailSections,
					Actions:  detailActs,
				},
			})
		}
		return out
	}

	buildHarnessRows := func(machName string, isHub bool, mClients []hubapi.Client) []coreui.ListRow {
		var hRows []coreui.ListRow
		if isHub {
			for _, hv := range c.harnesses {
				if !hv.Present || hv.Kind.IsHost() {
					continue
				}
				fromCnt, outCnt, brokenCnt := 0, 0, 0
				var dirs []string
				for _, d := range hv.SkillDirs {
					if d.Exists && d.Path != "" {
						dirs = append(dirs, d.Path)
					}
					for _, e := range d.Entries {
						switch e.(type) {
						case catalog.SkillFromMixtape:
							fromCnt++
						case catalog.SkillOutside:
							outCnt++
						case catalog.SkillBroken:
							brokenCnt++
						case catalog.SkillBuiltIn:
							// Built-in agent skills are not counted as Mixtape or outside skills.
						}
					}
				}
				sub := countLabel(fromCnt, "skill from Mixtape", "skills from Mixtape")
				if outCnt > 0 {
					sub += fmt.Sprintf(" · %d outside", outCnt)
				}
				if brokenCnt > 0 {
					sub += fmt.Sprintf(" · %d broken", brokenCnt)
				}
				if len(hv.Hooks) > 0 {
					sub += " · " + countLabel(len(hv.Hooks), "hook", "hooks")
				}
				hTone := coreui.ToneLive
				if brokenCnt > 0 {
					hTone = coreui.ToneWarn
				}
				facts := make([]coreui.Fact, 0, len(dirs))
				for i, d := range dirs {
					facts = append(facts, coreui.Fact{Key: fmt.Sprintf("Path %d", i+1), Value: d, Mono: true})
				}
				hRows = append(hRows, coreui.ListRow{
					ID:         fmt.Sprintf("harness-%s-%s", machName, hv.Kind.ID()),
					Title:      hv.Kind.DisplayName(),
					Subtitle:   sub,
					StatusTone: hTone,
					Details:    &coreui.RowDetails{Facts: facts},
				})
			}
			return hRows
		}
		for _, cl := range mClients {
			if cl.Report == nil {
				continue
			}
			for _, hv := range cl.Report.Harnesses {
				if !hv.Present || hv.Kind.IsHost() {
					continue
				}
				sub := countLabel(int(hv.SkillsFromMixtape), "skill from Mixtape", "skills from Mixtape")
				if hv.SkillsOutside > 0 {
					sub += fmt.Sprintf(" · %d outside", hv.SkillsOutside)
				}
				if hv.Broken > 0 {
					sub += fmt.Sprintf(" · %d broken", hv.Broken)
				}
				if hv.HooksManaged > 0 {
					sub += " · " + countLabel(int(hv.HooksManaged), "hook", "hooks")
				}
				if hv.MCPFromMixtape > 0 {
					sub += fmt.Sprintf(" · %d MCP", hv.MCPFromMixtape)
				}
				hTone := coreui.ToneLive
				if hv.Broken > 0 {
					hTone = coreui.ToneWarn
				}
				hRows = append(hRows, coreui.ListRow{
					ID:         fmt.Sprintf("harness-%s-%s", machName, hv.Kind.ID()),
					Title:      hv.Kind.DisplayName(),
					Subtitle:   sub,
					StatusTone: hTone,
					Badges:     []coreui.Badge{{Label: hv.Instructions, Tone: coreui.ToneNeutral}},
				})
			}
			break
		}
		return hRows
	}

	for _, machName := range machineNames {
		isHub := strings.EqualFold(machName, c.hubName) && c.hubName != ""
		mClients := clientsByMachine[strings.ToLower(machName)]
		rows := buildClientRows(machName, mClients)
		rows = append(rows, buildHarnessRows(machName, isHub, mClients)...)

		desc := "Not paired yet"
		if isHub {
			desc = "Hub"
			if len(mClients) > 0 {
				desc += fmt.Sprintf(" · %d paired", len(mClients))
			}
		} else if len(mClients) > 0 {
			desc = fmt.Sprintf("%d paired", len(mClients))
		}
		var secActs []coreui.Action
		if !isHub {
			if len(mClients) == 0 {
				secActs = append(secActs, coreui.Action{
					ID:                 "pair_code_create",
					Label:              "Pair",
					Kind:               coreui.ActionMutate,
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				})
			}
			secActs = append(secActs, coreui.Action{
				ID:                 "machines_forget",
				Label:              "Forget",
				Kind:               coreui.ActionMutate,
				Target:             machName,
				Payload:            map[string]string{"name": machName, "confirm": "1"},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Remove %s? Paired accounts stop working; files on it stay.", machName),
			})
		}
		secID := "machine-" + strings.ToLower(machName)
		if isHub {
			secID = "machines-hub"
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          secID,
			Title:       machName,
			Description: desc,
			Rows:        rows,
			Actions:     secActs,
			EmptyText:   "No paired accounts on this machine yet.",
		})
	}
	if len(s.Sections) == 0 {
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "machines-list",
			Title:     "Paired machines",
			EmptyText: "No machines paired yet.",
		})
	}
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

func (c *buildContext) agentSyncStateMap() map[kernel.Slug]coreagents.SyncState {
	out := map[kernel.Slug]coreagents.SyncState{}
	if !c.live || c.state == nil || c.state.AgentStates == nil {
		return out
	}
	if list, err := c.state.AgentStates.List(); err == nil {
		for _, st := range list {
			out[st.Slug] = st
		}
	}
	return out
}

func workspaceAllFiles(ws coreagents.WorkspaceView) []coreagents.WorkspaceFile {
	var out []coreagents.WorkspaceFile
	if ws.Instructions != nil {
		out = append(out, *ws.Instructions)
	}
	if ws.MCPServers != nil {
		out = append(out, *ws.MCPServers)
	}
	if ws.SkillsDoc != nil {
		out = append(out, *ws.SkillsDoc)
	}
	out = append(out, ws.Memory...)
	out = append(out, ws.Channels...)
	out = append(out, ws.Routines...)
	out = append(out, ws.ExtraFiles...)
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out
}

func discoveredAgentKey(d coreagents.DiscoveredAgent) string {
	return strings.ToLower(strings.TrimSpace(d.Machine)) + "|" + d.Provider.ID() + "|" + strings.TrimSpace(d.ExternalID) + "|" + strings.TrimSpace(d.DisplayName)
}

func (c *buildContext) buildAgentsList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Agents", "")
	s.CountLabel = fmt.Sprintf("%d connected", len(c.cat.Workspaces))

	states := c.agentSyncStateMap()
	syncedCount := 0
	attentionCount := 0
	var rows []coreui.ListRow
	for _, ws := range c.cat.Workspaces {
		title := ws.Config.EffectiveDisplayName()
		st, hasSt := states[ws.Config.Slug]
		syncLabel := "Synced"
		syncTone := coreui.ToneLive
		if ws.Config.Paused {
			syncLabel = "Paused"
			syncTone = coreui.ToneNeutral
		} else if hasSt && st.LastError != "" {
			syncLabel = "Error"
			syncTone = coreui.ToneProblem
			attentionCount++
		} else if hasSt && len(st.Conflicts) > 0 {
			syncLabel = countLabel(len(st.Conflicts), "conflict", "conflicts")
			syncTone = coreui.ToneWarn
			attentionCount++
		} else if hasSt && st.LastSyncAt > 0 {
			syncedCount++
		} else if len(workspaceAllFiles(ws)) > 0 {
			syncedCount++
		} else {
			syncLabel = "Waiting for sync"
			syncTone = coreui.ToneNeutral
		}
		if !matchesQuery(c.query, title, string(ws.Config.Slug), ws.Config.Provider.ID(), ws.Config.Machine) {
			continue
		}
		badges := []coreui.Badge{
			{Label: ws.Config.Provider.DisplayName(), Tone: coreui.ToneNeutral},
			{Label: string(ws.Config.Mode), Tone: coreui.ToneNeutral},
			{Label: syncLabel, Tone: syncTone},
		}
		if hasSt && len(st.Conflicts) > 0 {
			badges = append(badges, coreui.Badge{Label: countLabel(len(st.Conflicts), "conflict", "conflicts"), Tone: coreui.ToneWarn})
		}
		sub := fmt.Sprintf("%s · %s · %s",
			ws.Config.Provider.DisplayName(),
			countLabel(len(ws.Memory), "note", "notes"),
			countLabel(len(ws.Routines), "routine", "routines"),
		)
		if ws.Config.Machine != "" {
			sub = ws.Config.Machine + " · " + sub
		}
		rows = append(rows, coreui.ListRow{
			ID:          string(ws.Config.Slug),
			Title:       title,
			Subtitle:    sub,
			AvatarColor: ws.Config.AvatarColor,
			StatusTone:  syncTone,
			Badges:      badges,
			Route:       "/agents/" + url.PathEscape(string(ws.Config.Slug)),
		})
	}

	// Summary tiles (Connected / Synced / Attention).
	s.Sections = append(s.Sections, coreui.Section{
		ID:    "agents-summary",
		Title: "Overview",
		Tiles: []coreui.Tile{
			{Title: "Connected", Count: len(c.cat.Workspaces), Subtitle: "Agent workspaces", Route: "/agents", Icon: "agents"},
			{Title: "Synced", Count: syncedCount, Subtitle: "Up to date", Route: "/agents"},
			{Title: "Attention", Count: attentionCount, Subtitle: "Conflicts or errors", Route: "/agents"},
		},
	})

	// Discovered agents ready to import.
	if c.live && c.state != nil {
		if disc := c.state.DiscoveredAgents(); len(disc) > 0 {
			dRows := make([]coreui.ListRow, 0, len(disc))
			allKeys := make([]string, 0, len(disc))
			for _, d := range disc {
				key := discoveredAgentKey(d)
				allKeys = append(allKeys, key)
				dRows = append(dRows, coreui.ListRow{
					ID:         "discovered-" + key,
					Title:      d.DisplayName,
					Subtitle:   fmt.Sprintf("%s on %s", d.Provider.DisplayName(), d.Machine),
					StatusTone: coreui.ToneLive,
					Badges: []coreui.Badge{
						{Label: d.Provider.DisplayName(), Tone: coreui.ToneNeutral},
						{Label: d.Machine, Tone: coreui.ToneNeutral},
					},
					Actions: []coreui.Action{{
						ID:                 "agents_import_discovered",
						Label:              "Import",
						Kind:               coreui.ActionMutate,
						Target:             key,
						Payload:            map[string]string{"agent": key},
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					}},
				})
			}
			s.Sections = append(s.Sections, coreui.Section{
				ID:          "agents-discovered",
				Title:       "Discovered agents",
				Count:       len(dRows),
				Description: "Detected automatically on your paired machines.",
				Rows:        dRows,
				Actions: []coreui.Action{{
					ID:                 "agents_import_discovered",
					Label:              fmt.Sprintf("Import all (%d)", len(dRows)),
					Kind:               coreui.ActionMutate,
					Payload:            map[string]string{"agents": strings.Join(allKeys, "\n")},
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				}},
			})
		}
	}

	var emptyActions []coreui.Action
	if len(rows) == 0 {
		if c.live {
			emptyActions = []coreui.Action{{
				ID:    "connect-agent",
				Label: "Connect agent",
				Kind:  coreui.ActionNavigate,
				Route: "/agents?connect=1",
				Tone:  coreui.ActionTonePrimary,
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
		ID:          "agents-list",
		Title:       "Agent workspaces",
		Count:       secCount,
		InfoPopover: "Persistent Agents run continuously with their own workspace (instructions, memory, channels, skills, routines) backed up to Mixtape.",
		Rows:        rows,
		Actions:     emptyActions,
		EmptyText:   "No agent workspaces connected.",
	})

	if c.live {
		provOpts := []coreui.FieldOption{
			{Value: coreagents.ProviderOpenBot.ID(), Label: "OpenBot"},
			{Value: coreagents.ProviderGrokBot.ID(), Label: "GrokBot"},
			{Value: coreagents.ProviderMuse.ID(), Label: "Muse"},
			{Value: coreagents.ProviderDot.ID(), Label: "Dot (MCP push)"},
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "agents-connect",
			Title:       "Connect persistent agent",
			Collapsible: true,
			Collapsed:   c.param("connect") != "1",
			Form: &coreui.Form{
				ID:                 "agent-connect-form",
				SubmitLabel:        "Connect agent",
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "agent_connect",
					Label:              "Connect agent",
					Kind:               coreui.ActionMutate,
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{
					{Name: "provider", Label: "Provider", Kind: coreui.FieldSegmented, Value: coreagents.ProviderOpenBot.ID(), Options: provOpts},
					{Name: "display_name", Label: "Display name", Kind: coreui.FieldText, Placeholder: "OpenBot · Ops"},
					{Name: "slug", Label: "Workspace slug", Kind: coreui.FieldText, Placeholder: "openbot-ops", Required: true},
					{Name: "endpoint", Label: "Endpoint URL (optional)", Kind: coreui.FieldText, Placeholder: "https://agent.example.internal/mcp"},
					{Name: "machine", Label: "Paired machine (optional)", Kind: coreui.FieldText, Placeholder: "workstation"},
					{Name: "allow_tailnet", Label: "Allow Tailscale IP (http://)", Kind: coreui.FieldToggle, Value: "false"},
				},
			},
		})
	}
	return s
}

func (c *buildContext) buildAgentDetail(normPath string, ws coreagents.WorkspaceView, tab string) coreui.Screen {
	title := ws.Config.EffectiveDisplayName()
	slug := string(ws.Config.Slug)
	s := c.baseScreen(normPath, "detail", title, "")
	s.IsDetailTitle = true
	s.BackRoute = "/agents"
	if tab == "" {
		tab = "identity"
	}
	allFiles := workspaceAllFiles(ws)
	base := "/agents/" + url.PathEscape(slug)
	s.Tabs = []coreui.Tab{
		{ID: "identity", Label: "Identity", Route: base + "?tab=identity", Active: tab == "identity" || tab == "instructions"},
		{ID: "memory", Label: "Memory", Route: base + "?tab=memory", Count: len(ws.Memory), Active: tab == "memory"},
		{ID: "skills", Label: "Skills", Route: base + "?tab=skills", Count: len(ws.Config.Skills), Active: tab == "skills"},
		{ID: "routines", Label: "Routines", Route: base + "?tab=routines", Count: len(ws.Routines), Active: tab == "routines"},
		{ID: "mcp", Label: "MCP", Route: base + "?tab=mcp", Active: tab == "mcp"},
		{ID: "files", Label: "Files", Route: base + "?tab=files", Count: len(allFiles), Active: tab == "files"},
	}

	states := c.agentSyncStateMap()
	st, hasSt := states[ws.Config.Slug]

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
			if ws.Config.Mode == coreagents.SyncModeTwoWay && (!hasSt || len(st.Conflicts) == 0) {
				s.HeaderActions = append(s.HeaderActions, coreui.Action{
					ID:                 "agent_push_preview",
					Label:              "Review changes",
					Kind:               coreui.ActionMutate,
					Target:             slug,
					Payload:            map[string]string{"slug": slug},
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				})
			}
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

	// Open sync conflicts section when present.
	if hasSt && len(st.Conflicts) > 0 {
		cRows := make([]coreui.ListRow, 0, len(st.Conflicts))
		for _, cf := range st.Conflicts {
			var acts []coreui.Action
			if c.live {
				if cf.LocalSHA256 != "" {
					acts = append(acts, coreui.Action{
						ID:                 "agent_conflict_resolve",
						Label:              "Keep Mixtape",
						Kind:               coreui.ActionMutate,
						Target:             slug,
						Payload:            map[string]string{"slug": slug, "rel_path": cf.RelPath, "choice": "keep-local"},
						RequiresEditUnlock: true,
					})
				}
				acts = append(acts, coreui.Action{
					ID:                 "agent_conflict_resolve",
					Label:              "Keep Remote",
					Kind:               coreui.ActionMutate,
					Target:             slug,
					Payload:            map[string]string{"slug": slug, "rel_path": cf.RelPath, "choice": "keep-remote"},
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				})
			}
			cRows = append(cRows, coreui.ListRow{
				ID:         "conflict-" + cf.RelPath,
				Title:      cf.RelPath,
				Subtitle:   cf.Reason,
				StatusTone: coreui.ToneWarn,
				Badges:     []coreui.Badge{{Label: "Conflict", Tone: coreui.ToneWarn}},
				Actions:    acts,
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "agent-conflicts",
			Title:       "Open sync conflicts",
			Count:       len(cRows),
			Description: "Resolve conflicts before pushing edits back to this agent.",
			Rows:        cRows,
		})
	}

	switch tab {
	case "memory":
		rows := make([]coreui.ListRow, 0, len(ws.Memory))
		for _, f := range ws.Memory {
			rows = append(rows, coreui.ListRow{
				ID:       f.RelPath,
				Title:    f.Name,
				Subtitle: f.RelPath,
				Meta:     formatHumanBytes(uint64(max(len(f.Body.Raw()), 0))), // #nosec G115 -- non-negative len
				Route:    base + "?tab=files&file=" + url.QueryEscape(f.RelPath),
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "agent-memory",
			Title:     "Memory",
			Count:     len(rows),
			Rows:      rows,
			Actions:   []coreui.Action{{ID: "open-agent-mem", Label: "Open in Memory", Kind: coreui.ActionNavigate, Route: "/memory?scope=agent:" + url.QueryEscape(slug)}},
			EmptyText: "No memory files.",
		})
	case "skills":
		if c.live && ws.Config.Provider != coreagents.ProviderDot {
			skOpts := make([]coreui.FieldOption, 0, len(c.cat.Skills))
			for _, sk := range c.cat.Skills {
				if sk.Home.Kind != catalog.SkillHomeProject {
					skOpts = append(skOpts, coreui.FieldOption{Value: sk.Name.String(), Label: sk.Name.String()})
				}
			}
			selSkills := make([]string, 0, len(ws.Config.Skills))
			for _, sk := range ws.Config.Skills {
				selSkills = append(selSkills, sk.String())
			}
			s.Sections = append(s.Sections, coreui.Section{
				ID:    "agent-skills",
				Title: "Mixtape skills",
				Count: len(selSkills),
				Form: &coreui.Form{
					ID:                 "agent-skills-form",
					SubmitLabel:        "Save skills",
					RequiresEditUnlock: true,
					Action: coreui.Action{
						ID:                 "agent_skills",
						Label:              "Save skills",
						Kind:               coreui.ActionMutate,
						Target:             slug,
						Payload:            map[string]string{"slug": slug},
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					},
					Fields: []coreui.Field{{
						Name:    "skills",
						Label:   "Skills synced to " + title,
						Kind:    coreui.FieldCheckboxes,
						Values:  selSkills,
						Options: skOpts,
					}},
				},
			})
		} else {
			rows := make([]coreui.ListRow, 0, len(ws.Config.Skills))
			for _, sk := range ws.Config.Skills {
				rows = append(rows, coreui.ListRow{ID: string(sk), Title: string(sk)})
			}
			s.Sections = append(s.Sections, coreui.Section{ID: "agent-skills", Title: "Skills", Count: len(rows), Rows: rows, EmptyText: "No skills attached."})
		}
		if ws.SkillsDoc != nil {
			s.Sections = append(s.Sections, coreui.Section{
				ID:       "agent-skills-doc",
				Title:    ws.SkillsDoc.RelPath,
				Markdown: coreui.ParseMarkdown(string(ws.SkillsDoc.Body.Raw())),
			})
		}
	case "routines":
		rows := make([]coreui.ListRow, 0, len(ws.Routines))
		for _, f := range ws.Routines {
			rows = append(rows, coreui.ListRow{
				ID:       f.RelPath,
				Title:    f.Name,
				Subtitle: f.RelPath,
				Meta:     formatHumanBytes(uint64(max(len(f.Body.Raw()), 0))), // #nosec G115 -- non-negative len
				Route:    base + "?tab=files&file=" + url.QueryEscape(f.RelPath),
			})
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-routines", Title: "Routines", Count: len(rows), Rows: rows, EmptyText: "No routines."})
	case "mcp":
		md := ""
		if ws.MCPServers != nil {
			md = string(ws.MCPServers.Body.Raw())
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-mcp", Title: "MCP servers", Markdown: coreui.ParseMarkdown(md), EmptyText: "No MCP servers recorded."})
	case "files":
		selFile := c.param("file")
		var active *coreagents.WorkspaceFile
		for i := range allFiles {
			if selFile != "" && allFiles[i].RelPath == selFile {
				active = &allFiles[i]
				break
			}
		}
		if active == nil && len(allFiles) > 0 {
			active = &allFiles[0]
		}
		if active != nil {
			s.Sections = append(s.Sections, coreui.Section{
				ID:          "agent-file-preview",
				Title:       active.RelPath,
				Description: formatHumanBytes(uint64(max(len(active.Body.Raw()), 0))), // #nosec G115 -- non-negative len
				Markdown:    coreui.ParseMarkdown(string(active.Body.Raw())),
			})
		} else {
			s.Sections = append(s.Sections, coreui.Section{
				ID:        "agent-file-preview",
				Title:     "Workspace backup",
				EmptyText: "No Markdown files have been synced into this workspace yet.",
			})
		}
	default:
		// Identity tab (default): INSTRUCTIONS.md + extra identity docs (SOUL.md / IDENTITY.md).
		added := 0
		if ws.Instructions != nil {
			s.Sections = append(s.Sections, coreui.Section{
				ID:          "agent-instructions",
				Title:       ws.Instructions.RelPath,
				Description: string(ws.Config.Mode),
				Markdown:    coreui.ParseMarkdown(string(ws.Instructions.Body.Raw())),
			})
			added++
		}
		for _, ef := range ws.ExtraFiles {
			upper := strings.ToUpper(ef.Name)
			if upper == "SOUL.MD" || upper == "IDENTITY.MD" || upper == "USER.MD" {
				s.Sections = append(s.Sections, coreui.Section{
					ID:          "agent-identity-" + ef.RelPath,
					Title:       ef.RelPath,
					Description: string(ws.Config.Mode),
					Markdown:    coreui.ParseMarkdown(string(ef.Body.Raw())),
				})
				added++
			}
		}
		if added == 0 {
			s.Sections = append(s.Sections, coreui.Section{
				ID:        "agent-instructions",
				Title:     "Instructions & identity",
				EmptyText: "No instruction or identity files backed up yet.",
			})
		}
	}

	// 2-col Aside: Workspace metadata + Backed-up files list.
	wsFacts := []coreui.ListRow{
		{ID: "ws-slug", Title: "Slug", Meta: slug},
		{ID: "ws-provider", Title: "Provider", Meta: ws.Config.Provider.DisplayName()},
		{ID: "ws-mode", Title: "Mode", Meta: string(ws.Config.Mode)},
		{ID: "ws-files", Title: "Files", Meta: fmt.Sprintf("%d", len(allFiles))},
	}
	if ws.Config.Machine != "" {
		wsFacts = append(wsFacts, coreui.ListRow{ID: "ws-machine", Title: "Machine", Meta: ws.Config.Machine})
	}
	if ws.Config.Endpoint != "" {
		wsFacts = append(wsFacts, coreui.ListRow{ID: "ws-endpoint", Title: "Endpoint", Meta: ws.Config.Endpoint})
	}
	if ws.Config.Model != "" {
		wsFacts = append(wsFacts, coreui.ListRow{ID: "ws-model", Title: "Model", Meta: ws.Config.Model})
	}
	if ws.Config.MigratedTo != "" {
		wsFacts = append(wsFacts, coreui.ListRow{ID: "ws-migrated", Title: "Migrated to", Meta: ws.Config.MigratedTo})
	}
	s.Aside = append(s.Aside, coreui.Section{
		ID:          "agent-workspace-meta",
		Title:       "Workspace",
		Rows:        wsFacts,
		AdvancedCLI: fmt.Sprintf("mxtp agents sync %s", slug),
	})

	fileRows := make([]coreui.ListRow, 0, len(allFiles))
	for _, f := range allFiles {
		fileRows = append(fileRows, coreui.ListRow{
			ID:    "aside-file-" + f.RelPath,
			Title: f.RelPath,
			Meta:  formatHumanBytes(uint64(max(len(f.Body.Raw()), 0))), // #nosec G115 -- non-negative len
			Route: base + "?tab=files&file=" + url.QueryEscape(f.RelPath),
		})
	}
	s.Aside = append(s.Aside, coreui.Section{
		ID:        "agent-backed-up-files",
		Title:     "Backed-up files",
		Count:     len(fileRows),
		Rows:      fileRows,
		EmptyText: "No files backed up yet.",
	})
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
	s := c.baseScreen(normPath, "list", "T3 Code tasks", "")
	s.BackRoute = "/settings"
	s.CountLabel = countLabel(len(c.cat.Routines), "task", "tasks")

	t3Backup := false
	if c.live && c.state != nil && c.state.Sources.Knowledge != "" {
		t3Backup = hubapi.ReadRoutineSettings(c.state.Sources.Knowledge).T3Backup
	}
	if c.live {
		nextVal := "true"
		if t3Backup {
			nextVal = "false"
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "t3-backup-settings",
			Title:       "Automatic T3 Code task backup",
			InfoPopover: "T3 Code tasks shows read-only git backups of scheduled tasks from T3 Code (routines/). Prompt text and schedules are synced safely; webhook tokens and signing secrets are never backed up.",
			AdvancedCLI: "mxtp routines sync",
			Rows: []coreui.ListRow{{
				ID:       "t3-backup-toggle",
				Title:    "Back up T3 tasks",
				Subtitle: "Paired machines automatically back up T3 Code scheduled tasks to Mixtape as read-only git history.",
				Toggle: &coreui.RowToggle{
					Checked: t3Backup,
					Action: coreui.Action{
						ID:                 "routines_settings",
						Label:              "Back up T3 tasks",
						Kind:               coreui.ActionMutate,
						Payload:            map[string]string{"t3_backup": nextVal, "back": "/routines"},
						RequiresEditUnlock: true,
					},
				},
			}},
		})
	}

	var rows []coreui.ListRow
	for _, r := range c.cat.Routines {
		title := r.Config.EffectiveTitle()
		if !matchesQuery(c.query, title, string(r.Config.Slug), r.Config.Project, r.Config.Machine) {
			continue
		}
		tone := coreui.ToneNeutral
		state := "Paused"
		if r.Config.Enabled {
			tone = coreui.ToneLive
			state = "Enabled"
		}
		var subParts []string
		if r.Config.Machine != "" {
			subParts = append(subParts, r.Config.Machine)
		}
		if r.Config.Project != "" {
			subParts = append(subParts, r.Config.Project)
		}
		rows = append(rows, coreui.ListRow{
			ID:         string(r.Config.Slug),
			Title:      title,
			Subtitle:   strings.Join(subParts, " · "),
			StatusTone: tone,
			Badges:     []coreui.Badge{{Label: state, Tone: tone}, {Label: r.Config.Source.DisplayName(), Tone: coreui.ToneNeutral}},
			Route:      "/routines/" + url.PathEscape(string(r.Config.Slug)),
		})
	}
	var emptyActions []coreui.Action
	if len(rows) == 0 {
		if c.live && !t3Backup {
			emptyActions = []coreui.Action{{
				ID:                 "routines_settings",
				Label:              "Turn on task backup",
				Kind:               coreui.ActionMutate,
				Payload:            map[string]string{"t3_backup": "true", "back": "/routines"},
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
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
		Title:     "Backed-up tasks",
		Count:     secCount,
		Rows:      rows,
		Actions:   emptyActions,
		EmptyText: "No T3 Code tasks backed up yet.",
	})
	return s
}

func (c *buildContext) buildRoutineDetail(normPath string, r coreroutines.RoutineView) coreui.Screen {
	slug := string(r.Config.Slug)
	s := c.baseScreen(normPath, "detail", r.Config.EffectiveTitle(), "")
	s.IsDetailTitle = true
	s.BackRoute = "/routines"
	if c.live {
		s.HeaderActions = []coreui.Action{{
			ID:                 "routine_remove",
			Label:              "Remove backup",
			Kind:               coreui.ActionMutate,
			Target:             slug,
			Payload:            map[string]string{"slug": slug},
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        fmt.Sprintf("Remove %s backup from Mixtape? Git history is preserved.", slug),
		}}
	}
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
	if r.GateScript != nil && strings.TrimSpace(r.GateScript.Body.Raw()) != "" {
		s.Sections = append(s.Sections, coreui.Section{
			ID:       "routine-gate",
			Title:    "gate.sh",
			Markdown: coreui.ParseMarkdown("```sh\n" + r.GateScript.Body.Raw() + "\n```"),
		})
	}
	stateLbl := "Paused"
	if r.Config.Enabled {
		stateLbl = "Enabled"
	}
	metaRows := []coreui.ListRow{
		{ID: "rt-slug", Title: "Slug", Meta: slug},
		{ID: "rt-source", Title: "Source", Meta: r.Config.Source.DisplayName()},
		{ID: "rt-state", Title: "State", Meta: stateLbl},
	}
	if r.Config.Machine != "" {
		metaRows = append(metaRows, coreui.ListRow{ID: "rt-machine", Title: "Machine", Meta: r.Config.Machine})
	}
	if r.Config.Project != "" {
		metaRows = append(metaRows, coreui.ListRow{ID: "rt-project", Title: "Project", Meta: r.Config.Project})
	}
	s.Aside = append(s.Aside, coreui.Section{
		ID:    "routine-meta",
		Title: "Task details",
		Rows:  metaRows,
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
	quotaSuffix := ""
	if c.live && c.state != nil && c.state.Artifacts != nil {
		usage := formatHumanBytes(c.state.Artifacts.UsageBytes())
		quota := formatHumanBytes(c.state.Artifacts.QuotaBytes())
		quotaSuffix = fmt.Sprintf(" · %s of %s", usage, quota)
	}
	s.CountLabel = countLabel(len(list), "artifact", "artifacts") + quotaSuffix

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

	visFilter := strings.ToLower(c.param("vis"))
	if visFilter == "" {
		visFilter = "all"
	}
	nowU64 := uint64(max(c.nowUnix, 0))
	liveShareCount := func(slug artifacts.SiteSlug) int {
		if !c.live || c.state == nil || c.state.Artifacts == nil {
			return 0
		}
		shares, err := c.state.Artifacts.Shares(slug)
		if err != nil {
			return 0
		}
		n := 0
		for _, sh := range shares {
			if sh.Live(nowU64) {
				n++
			}
		}
		return n
	}

	pubCnt, sharedCnt, privCnt := 0, 0, 0
	var rows []coreui.ListRow
	for _, a := range list {
		vis := a.Visibility.Effective()
		shares := liveShareCount(a.Slug)
		switch vis {
		case artifacts.VisibilityPublic:
			pubCnt++
		case artifacts.VisibilityPrivate:
			if shares > 0 {
				sharedCnt++
			} else {
				privCnt++
			}
		}
		switch visFilter {
		case "public":
			if vis != artifacts.VisibilityPublic {
				continue
			}
		case "shared":
			if shares == 0 {
				continue
			}
		case "private":
			if vis != artifacts.VisibilityPrivate || shares > 0 {
				continue
			}
		}
		title := a.Title
		if title == "" {
			title = string(a.Slug)
		}
		if !matchesQuery(c.query, title, string(a.Slug), a.Description) {
			continue
		}
		visBadge := string(vis)
		if shares > 0 {
			visBadge = fmt.Sprintf("%s · %s", visBadge, countLabel(shares, "link", "links"))
		}
		liveVer := fmt.Sprintf("v%d", a.Latest)
		if a.Live != nil {
			liveVer = fmt.Sprintf("v%d", *a.Live)
		}
		rows = append(rows, coreui.ListRow{
			ID:       string(a.Slug),
			Title:    title,
			Subtitle: fmt.Sprintf("%s · %s · updated %s", a.Slug, liveVer, formatDay(a.UpdatedAt)),
			Badges:   []coreui.Badge{{Label: visBadge, Tone: coreui.ToneNeutral}},
			Route:    "/artifacts/" + url.PathEscape(string(a.Slug)),
			Actions: []coreui.Action{{
				ID:     "open-artifact",
				Label:  "Open in browser",
				Kind:   coreui.ActionOpenExternal,
				Target: c.artifactExternalURL(string(a.Slug)),
			}},
		})
	}

	s.Tabs = []coreui.Tab{
		{ID: "all", Label: "All", Route: "/artifacts?vis=all", Count: len(list), Active: visFilter == "all"},
		{ID: "public", Label: "Public", Route: "/artifacts?vis=public", Count: pubCnt, Active: visFilter == "public"},
		{ID: "shared", Label: "Shared", Route: "/artifacts?vis=shared", Count: sharedCnt, Active: visFilter == "shared"},
		{ID: "private", Label: "Private", Route: "/artifacts?vis=private", Count: privCnt, Active: visFilter == "private"},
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
	if c.query != "" || visFilter != "all" {
		secCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "artifacts-list",
		Title:       "Artifacts",
		Count:       secCount,
		AdvancedCLI: "mxtp artifacts import ./report.html --slug my-report",
		Rows:        rows,
		Actions:     emptyActions,
		EmptyText:   "No artifacts published yet.",
	})

	// Recently deleted artifacts with Restore action.
	if c.live && c.state != nil && c.state.Artifacts != nil {
		if allIncDel, err := c.state.Artifacts.List(true); err == nil {
			var delRows []coreui.ListRow
			for _, a := range allIncDel {
				if a.DeletedAt == nil {
					continue
				}
				title := a.Title
				if title == "" {
					title = string(a.Slug)
				}
				var acts []coreui.Action
				if c.live {
					acts = append(acts, coreui.Action{
						ID:                 "artifact_restore",
						Label:              "Restore",
						Kind:               coreui.ActionMutate,
						Target:             string(a.Slug),
						Payload:            map[string]string{"slug": string(a.Slug)},
						RequiresEditUnlock: true,
					})
				}
				delRows = append(delRows, coreui.ListRow{
					ID:       "deleted-" + string(a.Slug),
					Title:    title,
					Subtitle: fmt.Sprintf("%s · deleted %s", a.Slug, formatDay(*a.DeletedAt)),
					Actions:  acts,
					Muted:    true,
				})
			}
			if len(delRows) > 0 {
				s.Sections = append(s.Sections, coreui.Section{
					ID:          "artifacts-deleted",
					Title:       "Recently deleted",
					Count:       len(delRows),
					Description: "Kept for 30 days, then removed for good.",
					Rows:        delRows,
					Collapsible: true,
					Collapsed:   true,
				})
			}
		}
	}
	return s
}

func (c *buildContext) buildArtifactDetail(normPath string, a artifacts.Artifact) coreui.Screen {
	slug := string(a.Slug)
	title := a.Title
	if title == "" {
		title = slug
	}
	s := c.baseScreen(normPath, "detail", title, "")
	s.IsDetailTitle = true
	s.BackRoute = "/artifacts"

	extURL := c.artifactExternalURL(slug)
	s.HeaderActions = []coreui.Action{
		{
			ID:     "open-artifact",
			Label:  "Open in browser",
			Kind:   coreui.ActionOpenExternal,
			Target: extURL,
			Tone:   coreui.ActionTonePrimary,
		},
		{
			ID:      "copy-artifact-link",
			Label:   "Copy link",
			Kind:    coreui.ActionLocalCmd,
			Payload: map[string]string{"copy": extURL},
		},
	}
	if c.live {
		s.HeaderActions = append(s.HeaderActions, coreui.Action{
			ID:                 "artifact_delete",
			Label:              "Delete",
			Kind:               coreui.ActionMutate,
			Target:             slug,
			Payload:            map[string]string{"slug": slug},
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        fmt.Sprintf("Move %s to Recently deleted?", title),
		})
	}

	tab := strings.ToLower(strings.TrimSpace(c.tab))
	if tab != "versions" && tab != "files" && tab != "comments" && tab != "sharing" {
		tab = "preview"
	}
	base := "/artifacts/" + url.PathEscape(slug)
	var comments []artifacts.Comment
	var shares []artifacts.ShareLink
	if c.live && c.state != nil && c.state.Artifacts != nil {
		if cl, err := c.state.Artifacts.Comments(a.Slug); err == nil {
			comments = cl
		}
		if sh, err := c.state.Artifacts.Shares(a.Slug); err == nil {
			shares = sh
		}
	}
	s.Tabs = []coreui.Tab{
		{ID: "preview", Label: "Preview", Route: base + "?tab=preview", Active: tab == "preview"},
		{ID: "versions", Label: "Versions", Route: base + "?tab=versions", Count: int(a.Latest), Active: tab == "versions"},
		{ID: "files", Label: "Files", Route: base + "?tab=files", Active: tab == "files"},
		{ID: "comments", Label: "Comments", Route: base + "?tab=comments", Count: len(comments), Active: tab == "comments"},
		{ID: "sharing", Label: "Sharing", Route: base + "?tab=sharing", Count: len(shares), Active: tab == "sharing"},
	}

	shownVer := artifacts.VersionNo(a.Latest)
	if a.Live != nil {
		shownVer = *a.Live
	}
	if rawV := c.param("v"); rawV != "" {
		if n, err := strconv.ParseUint(rawV, 10, 32); err == nil && n >= 1 && n <= uint64(a.Latest) {
			shownVer = artifacts.VersionNo(n)
		}
	}

	switch tab {
	case "versions":
		var vRows []coreui.ListRow
		for v := int(a.Latest); v >= 1; v-- {
			vn := artifacts.VersionNo(v) // #nosec G115 -- bounded by a.Latest
			isLive := a.Live != nil && *a.Live == vn
			isPreview := a.Preview != nil && *a.Preview == vn
			var badges []coreui.Badge
			if isLive {
				badges = append(badges, coreui.Badge{Label: "Live", Tone: coreui.ToneLive})
			}
			if isPreview {
				badges = append(badges, coreui.Badge{Label: "Preview", Tone: coreui.ToneAccent})
			}
			sub := fmt.Sprintf("v%d", vn)
			if c.live && c.state != nil && c.state.Artifacts != nil {
				if man, mErr := c.state.Artifacts.Manifest(a.Slug, vn); mErr == nil && man != nil {
					parts := []string{}
					if man.Message != "" {
						parts = append(parts, man.Message)
					}
					parts = append(parts, formatDay(man.At), countLabel(len(man.Files), "file", "files"), formatHumanBytes(man.TotalBytes))
					sub = strings.Join(parts, " · ")
				}
			}
			var acts []coreui.Action
			if c.live && !isLive {
				lbl := "Promote"
				if a.Live != nil && vn < *a.Live {
					lbl = "Roll back"
				}
				acts = append(acts, coreui.Action{
					ID:                 "artifact_promote",
					Label:              lbl,
					Kind:               coreui.ActionMutate,
					Target:             slug,
					Payload:            map[string]string{"slug": slug, "version": fmt.Sprintf("%d", vn)},
					RequiresEditUnlock: true,
				})
			}
			vRows = append(vRows, coreui.ListRow{
				ID:       fmt.Sprintf("v%d", vn),
				Title:    fmt.Sprintf("v%d", vn),
				Subtitle: sub,
				Badges:   badges,
				Route:    fmt.Sprintf("%s?tab=preview&v=%d", base, vn),
				Actions:  acts,
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "artifact-versions",
			Title:     "Versions",
			Count:     len(vRows),
			Rows:      vRows,
			EmptyText: "No versions yet.",
		})
	case "files":
		var fRows []coreui.ListRow
		if c.live && c.state != nil && c.state.Artifacts != nil {
			if man, mErr := c.state.Artifacts.Manifest(a.Slug, shownVer); mErr == nil && man != nil {
				paths := make([]string, 0, len(man.Files))
				for fp := range man.Files {
					paths = append(paths, string(fp))
				}
				sort.Strings(paths)
				for _, fp := range paths {
					fe := man.Files[artifacts.FilePath(fp)]
					fRows = append(fRows, coreui.ListRow{
						ID:       "file-" + fp,
						Title:    fp,
						Subtitle: fmt.Sprintf("%s · %s", fe.MIME, formatHumanBytes(fe.Size)),
						Actions: []coreui.Action{{
							ID:     "open-file",
							Label:  "Open",
							Kind:   coreui.ActionOpenExternal,
							Target: extURL + fp,
						}},
					})
				}
			}
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "artifact-files",
			Title:     fmt.Sprintf("Files in v%d", shownVer),
			Count:     len(fRows),
			Rows:      fRows,
			EmptyText: "No files in this version.",
		})
	case "comments":
		cRows := make([]coreui.ListRow, 0, len(comments))
		for _, cm := range comments {
			sub := fmt.Sprintf("v%d · %s", cm.Version, formatDay(cm.At))
			if cm.Path != nil && *cm.Path != "" {
				sub = fmt.Sprintf("v%d · %s · %s", cm.Version, *cm.Path, formatDay(cm.At))
			}
			var badges []coreui.Badge
			if cm.Resolved {
				badges = append(badges, coreui.Badge{Label: "Resolved", Tone: coreui.ToneLive})
			}
			var acts []coreui.Action
			if c.live {
				lbl := "Resolve"
				nextRes := "true"
				if cm.Resolved {
					lbl = "Reopen"
					nextRes = "false"
				}
				acts = append(acts, coreui.Action{
					ID:                 "artifact_comment_resolve",
					Label:              lbl,
					Kind:               coreui.ActionMutate,
					Target:             slug + "/" + cm.ID,
					Payload:            map[string]string{"slug": slug, "id": cm.ID, "resolved": nextRes},
					RequiresEditUnlock: true,
				})
			}
			cRows = append(cRows, coreui.ListRow{
				ID:       "comment-" + cm.ID,
				Title:    cm.Body,
				Subtitle: sub,
				Badges:   badges,
				Actions:  acts,
				Muted:    cm.Resolved,
			})
		}
		var commentForm *coreui.Form
		if c.live {
			commentForm = &coreui.Form{
				ID:                 "artifact-comment-form",
				Title:              "Add comment",
				SubmitLabel:        "Add comment",
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "artifact_comment",
					Label:              "Add comment",
					Kind:               coreui.ActionMutate,
					Target:             slug,
					Payload:            map[string]string{"slug": slug, "version": fmt.Sprintf("%d", shownVer)},
					Tone:               coreui.ActionToneDefault,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{
					{Name: "path", Label: "File (optional)", Kind: coreui.FieldText, Placeholder: "index.html"},
					{Name: "body", Label: "Comment", Kind: coreui.FieldTextarea, Required: true},
				},
			}
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "artifact-comments",
			Title:     "Comments",
			Count:     len(cRows),
			Rows:      cRows,
			Form:      commentForm,
			EmptyText: "No comments yet.",
		})
	case "sharing":
		vis := a.Visibility.Effective()
		var visForm *coreui.Form
		if c.live {
			visForm = &coreui.Form{
				ID:                 "artifact-visibility-form",
				SubmitLabel:        "Save visibility",
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "artifact_visibility",
					Label:              "Save visibility",
					Kind:               coreui.ActionMutate,
					Target:             slug,
					Payload:            map[string]string{"slug": slug},
					Tone:               coreui.ActionToneDefault,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{{
					Name:  "visibility",
					Label: "Visibility",
					Kind:  coreui.FieldSegmented,
					Value: string(vis),
					Options: []coreui.FieldOption{
						{Value: string(artifacts.VisibilityPrivate), Label: "Private"},
						{Value: string(artifacts.VisibilityPublic), Label: "Public"},
					},
				}},
			}
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "artifact-sharing",
			Title:       "Who can see it",
			Description: string(vis),
			Form:        visForm,
		})
		nowU64 := uint64(max(c.nowUnix, 0))
		shRows := make([]coreui.ListRow, 0, len(shares))
		for _, sh := range shares {
			isLive := sh.Live(nowU64)
			stateLbl := "Active"
			tone := coreui.ToneLive
			if !isLive {
				stateLbl = "Revoked/Expired"
				tone = coreui.ToneNeutral
			}
			var acts []coreui.Action
			if c.live && isLive {
				acts = append(acts, coreui.Action{
					ID:                 "artifact_share_revoke",
					Label:              "Revoke",
					Kind:               coreui.ActionMutate,
					Target:             slug + "/" + sh.ID,
					Payload:            map[string]string{"slug": slug, "id": sh.ID},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
				})
			}
			shRows = append(shRows, coreui.ListRow{
				ID:         sh.ID,
				Title:      sh.Label,
				Subtitle:   fmt.Sprintf("%s · created %s", stateLbl, formatDay(sh.CreatedAt)),
				StatusTone: tone,
				Badges:     []coreui.Badge{{Label: stateLbl, Tone: tone}},
				Actions:    acts,
				Muted:      !isLive,
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "artifact-shares",
			Title:     "Share links",
			Count:     len(shRows),
			Rows:      shRows,
			EmptyText: "No share links yet.",
		})
	default:
		meta := fmt.Sprintf("**Slug:** `%s`\n\n**Visibility:** `%s`\n\n**Showing version:** `v%d` (latest `v%d`)", a.Slug, a.Visibility.Effective(), shownVer, a.Latest)
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "artifact-summary",
			Title:       title,
			Description: a.Description,
			Markdown:    coreui.ParseMarkdown(meta),
		})
		if len(shares) > 0 {
			shRows := make([]coreui.ListRow, 0, len(shares))
			for _, sh := range shares {
				shRows = append(shRows, coreui.ListRow{
					ID:       sh.ID,
					Title:    sh.Label,
					Subtitle: formatDay(sh.CreatedAt),
				})
			}
			s.Sections = append(s.Sections, coreui.Section{
				ID:    "artifact-shares",
				Title: "Share links",
				Count: len(shRows),
				Rows:  shRows,
			})
		}
	}
	return s
}

// ---------------------------------------------------------------- Settings (/settings)

func (c *buildContext) buildSettings(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "settings", "Settings", "")

	// 1. Sync & updates section.
	syncActions := []coreui.Action{}
	var syncRows []coreui.ListRow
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
		autoAll := c.cat.Placements.Updates.AutoUpdateAll
		nextAuto := "on"
		if autoAll {
			nextAuto = "off"
		}
		syncRows = append(syncRows, coreui.ListRow{
			ID:       "auto-update-all",
			Title:    "Auto-update tracked skills",
			Subtitle: "Checks GitHub every 6 hours and commits clean, unedited, unflagged updates.",
			Toggle: &coreui.RowToggle{
				Checked: autoAll,
				Action: coreui.Action{
					ID:                 "skills_updates_auto",
					Label:              "Auto-update tracked skills",
					Kind:               coreui.ActionMutate,
					Target:             "all",
					Payload:            map[string]string{"scope": "all", "mode": nextAuto, "back": "/settings"},
					RequiresEditUnlock: true,
				},
			},
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "sync",
		Title:       "Sync & updates",
		Description: c.auth.SyncLabel,
		InfoPopover: "Every change you save syncs to your machines in the background once background sync is on. Auto-update checks GitHub every 6 hours and holds edited, flagged, or script updates in To review.",
		Rows:        syncRows,
		Actions:     syncActions,
	})

	// 2. Passkey edit-unlock window section.
	unlockActions := []coreui.Action{}
	if c.auth.EditUnlocked {
		unlockActions = append(unlockActions, coreui.Action{
			ID:    "lock_edit",
			Label: "Lock now",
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
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "passkey_window_save",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{{
				Name:    "seconds",
				Label:   "Sensitive-action verification window",
				Kind:    coreui.FieldSelect,
				Value:   ttlVal,
				Options: verifyTTLOptions(),
			}},
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "passkey-window",
		Title:       "Sensitive-action verification",
		InfoPopover: "How long one passkey tap covers sensitive actions such as adding or removing passkeys, creating CLI tokens, changing MCP secrets, or enabling cookie sync. Shortening takes effect right away; lengthening asks for your passkey.",
		Actions:     unlockActions,
		Form:        windowForm,
	})

	if !c.live || c.state == nil || c.state.Writer == nil {
		return s
	}

	wr := c.state.Writer

	// 3. Updates & recent release history (PageLimit: 5).
	updateActions := []coreui.Action{
		{
			ID:                 "check_updates",
			Label:              "Check for updates",
			Kind:               coreui.ActionMutate,
			RequiresEditUnlock: true,
		},
	}
	if c.settingsOffersSend() {
		updateActions = append(updateActions, coreui.Action{
			ID:                 "send_update",
			Label:              "Send update",
			Kind:               coreui.ActionMutate,
			RequiresEditUnlock: true,
		})
	}
	availVer, availOK := c.settingsHubUpdateAvailable()
	if availOK {
		updateActions = append(updateActions, coreui.Action{
			ID:                 "apply_updates",
			Label:              "Update to " + availVer,
			Kind:               coreui.ActionMutate,
			Tone:               coreui.ActionTonePrimary,
			RequiresEditUnlock: true,
		})
	} else {
		s.Shell.Auth.UpdateAvailable = false
		s.Shell.Auth.UpdateVersion = ""
	}
	var updRows []coreui.ListRow
	if wr.Releases != nil {
		keyNames := map[string]string{}
		if wr.Signer != nil {
			for _, okKey := range wr.Signer.OwnerKeys() {
				keyNames[okKey.CredentialID] = okKey.Name
			}
		}
		nums := wr.Releases.Numbers()
		for i := len(nums) - 1; i >= 0 && len(updRows) < 20; i-- {
			num := nums[i]
			dateStr := "unknown"
			passkeyName := "passkey"
			autoSynced := false
			if rel, okRel := wr.Releases.Get(num); okRel {
				if m, okM := hubapi.DecodeManifest(rel); okM {
					dateStr = formatDay(m.Created)
				}
				if rel.Signature != nil {
					if name, okN := keyNames[rel.Signature.CredentialID]; okN && name != "" {
						passkeyName = name
					}
				} else if rel.Delegated != nil {
					autoSynced = true
					if name, okN := keyNames[rel.Delegated.Delegation.Signature.CredentialID]; okN && name != "" {
						passkeyName = name
					} else {
						passkeyName = "background sync"
					}
				}
			}
			sub := fmt.Sprintf("%s · %s", dateStr, passkeyName)
			if autoSynced {
				sub += " · Auto-synced"
			}
			updRows = append(updRows, coreui.ListRow{
				ID:       fmt.Sprintf("update-%d", num),
				Title:    fmt.Sprintf("Update %d", num),
				Subtitle: sub,
			})
		}
	}
	hubVerDesc := "Mixtape Hub"
	if c.hubVersion != "" {
		hubVerDesc = "Mixtape Hub v" + kernel.NormalizeVersionDisplay(c.hubVersion)
	}
	if availOK {
		hubVerDesc += " · " + availVer + " available"
	} else if c.state.HubUpdater != nil && c.state.HubUpdater.Status().State == webauth.HubUpdateUpToDate {
		hubVerDesc += " · Up to date"
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "updates",
		Title:       "Updates",
		Count:       len(updRows),
		Description: hubVerDesc,
		AdvancedCLI: "curl -fsSL https://mxtp.dev/install.sh | sh",
		Rows:        updRows,
		PageLimit:   5,
		Actions:     updateActions,
	})

	// 4. Passkeys list (Add / Remove / Sign out everywhere).
	if wr.Signer != nil {
		keys := wr.Signer.Keys()
		kRows := make([]coreui.ListRow, 0, len(keys))
		for _, k := range keys {
			addedBy := ""
			if k.AddedBy != nil {
				addedBy = *k.AddedBy
			}
			lastUsed := "never"
			if k.LastUsed != nil {
				lastUsed = formatDay(*k.LastUsed)
			}
			sub := fmt.Sprintf("added %s · last used %s", formatDay(k.Added), lastUsed)
			if addedBy != "" {
				sub = fmt.Sprintf("added %s (%s) · last used %s", formatDay(k.Added), addedBy, lastUsed)
			}
			var kActs []coreui.Action
			if len(keys) > 1 {
				kActs = append(kActs, coreui.Action{
					ID:                 "passkey_remove",
					Label:              "Remove",
					Kind:               coreui.ActionMutate,
					Target:             k.ID,
					Payload:            map[string]string{"id": k.ID},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Remove passkey %q? Sessions using it will end.", k.Name),
				})
			}
			kRows = append(kRows, coreui.ListRow{
				ID:       k.ID,
				Title:    k.Name,
				Subtitle: sub,
				Meta:     formatDay(k.Added),
				Actions:  kActs,
			})
		}
		var passkeyActions []coreui.Action
		if c.hubURL != "" {
			passkeyActions = append(passkeyActions, coreui.Action{
				ID:     "add-passkey",
				Label:  "Add passkey",
				Kind:   coreui.ActionOpenExternal,
				Target: c.hubURL + "/settings#passkeys",
			})
		}
		passkeyActions = append(passkeyActions, coreui.Action{
			ID:                 "signout_everywhere",
			Label:              "Sign out all",
			Kind:               coreui.ActionMutate,
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        "End every passkey session, including this one?",
		})
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "passkeys",
			Title:       "Passkeys",
			Count:       len(kRows),
			InfoPopover: "Add a backup passkey on your phone, laptop, or security key so losing one device won't lock you out. Sign out all ends every passkey session.",
			Rows:        kRows,
			PageLimit:   10,
			Actions:     passkeyActions,
			EmptyText:   "No passkeys enrolled.",
		})
	}

	// 5. CLI tokens (names only, NEVER secrets; create + revoke).
	if wr.Tokens != nil {
		tokens, tokErr := wr.Tokens.List()
		if tokErr != nil {
			tokens = nil
		}
		sort.Slice(tokens, func(i, j int) bool { return tokens[i].Name < tokens[j].Name })
		tRows := make([]coreui.ListRow, 0, len(tokens))
		for _, tok := range tokens {
			lastUsed := "never"
			if tok.LastUsed != nil {
				lastUsed = formatDay(*tok.LastUsed)
			}
			tRows = append(tRows, coreui.ListRow{
				ID:       tok.ID,
				Title:    tok.Name,
				Subtitle: fmt.Sprintf("created %s · last used %s", formatDay(tok.Created), lastUsed),
				Meta:     formatDay(tok.Created),
				Actions: []coreui.Action{{
					ID:                 "cli_token_revoke",
					Label:              "Revoke",
					Kind:               coreui.ActionMutate,
					Target:             tok.ID,
					Payload:            map[string]string{"id": tok.ID},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Revoke %s? Terminals using it stop working immediately.", tok.Name),
				}},
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "cli-tokens",
			Title:       "CLI tokens",
			Count:       len(tRows),
			InfoPopover: "Lets another computer add and remove machines from its terminal. The token is shown once; revoke it here when that computer no longer needs it.",
			Rows:        tRows,
			PageLimit:   10,
			EmptyText:   "No CLI tokens.",
			Form: &coreui.Form{
				ID:                 "cli-token-create",
				Title:              "Create a CLI token",
				SubmitLabel:        "Create token",
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "cli_token_create",
					Label:              "Create token",
					Kind:               coreui.ActionMutate,
					Tone:               coreui.ActionToneDefault,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{
					{Name: "name", Label: "Token name", Kind: coreui.FieldText, Placeholder: "Name this workstation", Required: true},
				},
			},
		})
	}

	// 6. Connected apps (Remote MCP).
	if wr.OAuth != nil {
		origin := strings.TrimRight(c.hubURL, "/")
		remoteMCPURL := origin + "/mcp"
		oauthPRURL := origin + "/.well-known/oauth-protected-resource/mcp"
		oauthASURL := origin + "/.well-known/oauth-authorization-server"
		apps := wr.OAuth.ListConnectedApps()
		appRows := []coreui.ListRow{{
			ID:       "remote-mcp-url",
			Title:    "Remote MCP URL",
			Subtitle: remoteMCPURL,
			Actions: []coreui.Action{{
				ID:      "copy-remote-mcp-url",
				Label:   "Copy URL",
				Kind:    coreui.ActionLocalCmd,
				Payload: map[string]string{"copy": remoteMCPURL},
			}},
			Details: &coreui.RowDetails{
				Facts: []coreui.Fact{
					{Key: "Protected resource", Value: oauthPRURL, Mono: true},
					{Key: "Authorization server", Value: oauthASURL, Mono: true},
				},
			},
		}}
		for _, app := range apps {
			appRows = append(appRows, coreui.ListRow{
				ID:       "app-" + app.ID,
				Title:    app.Name,
				Subtitle: fmt.Sprintf("connected %s · last used %s", app.Created, app.LastUsed),
				Badges:   []coreui.Badge{{Label: app.ScopeLabel, Tone: coreui.ToneNeutral}},
				Actions: []coreui.Action{{
					ID:                 "connected_app_revoke",
					Label:              "Revoke",
					Kind:               coreui.ActionMutate,
					Target:             app.ID,
					Payload:            map[string]string{"id": app.ID},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Revoke %s?", app.Name),
				}},
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "connected-apps",
			Title:       "Connected apps (Remote MCP)",
			Count:       len(apps),
			InfoPopover: "Connect ChatGPT Desktop (Work), Claude Desktop (Enterprise), or any OAuth 2.1 MCP client privately to this hub. Every connection requires your Hub passkey approval and can be revoked here with one click.",
			Rows:        appRows,
			PageLimit:   10,
		})
	}

	// 7. Full Dreaming controls (master toggle + cadence/sessions/machine/agent + 3-way scopes + run history).
	dreamCfg := hubapi.ReadDreamConfig(c.state.Sources.Knowledge)
	scopeOpts := []coreui.FieldOption{
		{Value: "off", Label: "Off"},
		{Value: "suggest", Label: "Suggest"},
		{Value: "on", Label: "On"},
	}
	cadences := dream.AllCadences()
	cadenceOpts := make([]coreui.FieldOption, 0, len(cadences))
	for _, cd := range cadences {
		cadenceOpts = append(cadenceOpts, coreui.FieldOption{Value: cd.ID(), Label: cd.ChoiceLabel()})
	}
	machOpts := []coreui.FieldOption{{Value: "", Label: "Any machine"}}
	for _, m := range c.allMachineNames() {
		machOpts = append(machOpts, coreui.FieldOption{Value: m, Label: m})
	}
	agentOpts := []coreui.FieldOption{{Value: "", Label: "Choose agent…"}}
	for _, a := range dream.AllAgents() {
		agentOpts = append(agentOpts, coreui.FieldOption{Value: a.ID(), Label: a.DisplayName()})
	}
	dreamMachine := ""
	if dreamCfg.Machine != nil {
		dreamMachine = *dreamCfg.Machine
	}
	dreamAgent := ""
	if dreamCfg.Agent != nil {
		dreamAgent = dreamCfg.Agent.ID()
	}
	var dreamRunRows []coreui.ListRow
	if wr.DreamRuns != nil {
		runs := wr.DreamRuns.List()
		for i, rr := range runs {
			tone := coreui.ToneLive
			stateLbl := "OK"
			if !rr.OK {
				tone = coreui.ToneProblem
				stateLbl = "Failed"
			}
			title := fmt.Sprintf("%s (%s, %s)", formatDay(rr.At), rr.Mode, rr.Machine)
			dreamRunRows = append(dreamRunRows, coreui.ListRow{
				ID:         fmt.Sprintf("dream-run-%d", i),
				Title:      title,
				Subtitle:   rr.Summary,
				StatusTone: tone,
				Badges:     []coreui.Badge{{Label: stateLbl, Tone: tone}},
			})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "dreaming",
		Title:       "Dreaming",
		InfoPopover: "Reviews recent agent sessions in the background to keep memory, instructions, and skills tidy. Choose Off (skipped), Suggest (sent to Proposals for your review), or On (applied automatically; skills with scripts still go to Proposals) for each area.",
		Rows:        dreamRunRows,
		PageLimit:   5,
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
				{Name: "enabled", Label: "Dreaming enabled", Kind: coreui.FieldToggle, Value: boolStr(dreamCfg.Enabled)},
				{Name: "memory", Label: "Memory", Kind: coreui.FieldSegmented, Value: string(dreamCfg.Scopes.Memory), Options: scopeOpts},
				{Name: "instructions", Label: "Instructions", Kind: coreui.FieldSegmented, Value: string(dreamCfg.Scopes.Instructions), Options: scopeOpts},
				{Name: "skills", Label: "Skills", Kind: coreui.FieldSegmented, Value: string(dreamCfg.Scopes.Skills), Options: scopeOpts},
				{Name: "cadence", Label: "Schedule", Kind: coreui.FieldSelect, Value: dreamCfg.Cadence.ID(), Options: cadenceOpts},
				{Name: "session_threshold", Label: "Sessions between runs", Kind: coreui.FieldText, Value: fmt.Sprintf("%d", dreamCfg.SessionThreshold), Placeholder: "20"},
				{Name: "machine", Label: "Run on machine", Kind: coreui.FieldSelect, Value: dreamMachine, Options: machOpts},
				{Name: "agent", Label: "Agent", Kind: coreui.FieldSelect, Value: dreamAgent, Options: agentOpts},
			},
		},
	})

	// 8. General & opt-in feature switches (Cookies, Artifacts, Push project repos).
	st := wr.Settings()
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

	// 9. Artifacts public listener & storage usage bar.
	if c.state.Artifacts != nil && c.artifactsOn {
		usage := c.state.Artifacts.UsageBytes()
		quota := c.state.Artifacts.QuotaBytes()
		pct := 0
		if quota > 0 {
			pct = int((usage * 100) / quota) // #nosec G115 -- bounded percentage
		}
		bindVal := c.artPublicBind
		if bindVal == "" {
			bindVal = "127.0.0.1:8787"
		}
		listening := c.artPublicBind != ""
		statusStr := "Off"
		if listening {
			statusStr = "On · " + c.artPublicBind
		}
		artRows := []coreui.ListRow{
			{ID: "art-listener-status", Title: "Public listener", Meta: statusStr},
			{ID: "art-storage", Title: "Storage", Meta: fmt.Sprintf("%s of %s (%d%%)", formatHumanBytes(usage), formatHumanBytes(quota), pct)},
		}
		var pubForm *coreui.Form
		if !c.artBindLocked || !c.artPubLocked {
			var secActs []coreui.Action
			if listening && !c.artBindLocked {
				secActs = append(secActs, coreui.Action{
					ID:                 "artifacts_public_save",
					Label:              "Turn off",
					Kind:               coreui.ActionMutate,
					Payload:            map[string]string{"action": "disable"},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
				})
			}
			submitLbl := "Turn on public listener"
			submitAction := "enable"
			if listening {
				submitLbl = "Save"
				submitAction = "save"
			}
			pubForm = &coreui.Form{
				ID:                 "artifacts-public-form",
				Title:              "Public serving",
				SubmitLabel:        submitLbl,
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "artifacts_public_save",
					Label:              submitLbl,
					Kind:               coreui.ActionMutate,
					Payload:            map[string]string{"action": submitAction},
					Tone:               coreui.ActionToneDefault,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{
					{Name: "bind", Label: "Listener address", Kind: coreui.FieldText, Value: bindVal, Placeholder: "127.0.0.1:8787", ReadOnly: c.artBindLocked, Required: !c.artBindLocked},
					{Name: "public_url", Label: "Share-link address (optional)", Kind: coreui.FieldText, Value: c.artPublicURL, Placeholder: "https://share.example.org", ReadOnly: c.artPubLocked},
				},
				SecondaryActions: secActs,
			}
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "artifacts-public",
			Title:       "Artifacts serving & storage",
			InfoPopover: "Runs a separate local listener on loopback (127.0.0.1) behind your reverse proxy or tunnel. It serves only public artifacts and share links — never the hub, its pages, or cookies.",
			Rows:        artRows,
			Form:        pubForm,
			Actions:     []coreui.Action{{ID: "open-artifacts", Label: "Open Artifacts →", Kind: coreui.ActionNavigate, Route: "/artifacts"}},
		})
	}

	// 10. T3 Code tasks backup toggle.
	t3Backup := hubapi.ReadRoutineSettings(c.state.Sources.Knowledge).T3Backup
	nextT3 := "true"
	if t3Backup {
		nextT3 = "false"
	}
	var t3Acts []coreui.Action
	if t3Backup || len(c.cat.Routines) > 0 {
		t3Acts = append(t3Acts, coreui.Action{
			ID:    "open-routines",
			Label: "Open backed-up tasks →",
			Kind:  coreui.ActionNavigate,
			Route: "/routines",
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "t3-routines",
		Title:       "T3 Code tasks",
		InfoPopover: "Backs up T3 Code scheduled tasks from paired machines as read-only git history in routines/. Prompt text and schedules are synced safely; webhook tokens, signing secrets, and execution permissions are never backed up.",
		Rows: []coreui.ListRow{{
			ID:       "settings-t3-backup",
			Title:    "Back up T3 tasks",
			Subtitle: "Read-only git history in routines/.",
			Toggle: &coreui.RowToggle{
				Checked: t3Backup,
				Action: coreui.Action{
					ID:                 "routines_settings",
					Label:              "Back up T3 tasks",
					Kind:               coreui.ActionMutate,
					Payload:            map[string]string{"t3_backup": nextT3, "back": "/settings"},
					RequiresEditUnlock: true,
				},
			},
		}},
		Actions: t3Acts,
	})

	// 11. Gateway use summary + /mcp/activity link.
	gwHeadline := "No tool calls yet"
	gwSub := "Tool calls through the hub's MCP gateway are logged here, newest first. Never arguments or results."
	gwTotal := 0
	if c.state.Gateway != nil && c.state.Gateway.Log != nil {
		entries := c.state.Gateway.Log.Recent(100)
		gwTotal = len(entries)
		allowedCnt, deniedCnt := 0, 0
		for _, e := range entries {
			if e.EffectiveVerdict().Slug() == "allowed" {
				allowedCnt++
			} else {
				deniedCnt++
			}
		}
		if gwTotal > 0 {
			gwHeadline = fmt.Sprintf("%d recent calls · %d allowed · %d denied", gwTotal, allowedCnt, deniedCnt)
			latest := entries[0]
			gwSub = fmt.Sprintf("Latest: %s · %s · %s · %s", latest.Server, latest.Tool, formatRelTime(latest.At, c.nowUnix), latest.EffectiveVerdict().Label())
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:    "gateway-log",
		Title: "Gateway use",
		Count: gwTotal,
		Rows: []coreui.ListRow{{
			ID:       "gateway-summary",
			Title:    gwHeadline,
			Subtitle: gwSub,
			Route:    "/mcp/activity",
		}},
		Actions: []coreui.Action{{
			ID:    "open-mcp-activity",
			Label: "Open activity log →",
			Kind:  coreui.ActionNavigate,
			Route: "/mcp/activity",
		}},
	})

	// Keep unused webauth import clean if needed (verifyTTLOptions is in source.go).
	_ = webauth.ConfirmUnlockEdit

	return s
}

func (c *buildContext) settingsOffersSend() bool {
	if !c.live || c.state == nil || c.state.Writer == nil {
		return false
	}
	wr := c.state.Writer
	if wr.Delegation == nil || wr.Delegation.IsPaused() || !wr.Delegation.IsActive(uint64(max(c.nowUnix, 0))) {
		return true
	}
	if wr.Sync != nil {
		if _, last := wr.Sync.Activity(); last != nil && last.Status == hubapi.AutoReleaseNeedsPasskey {
			return true
		}
	}
	if wr.Releases == nil {
		return false
	}
	latest := wr.Releases.Latest()
	if latest == nil {
		return false
	}
	m, okM := hubapi.DecodeManifest(latest)
	if !okM {
		return false
	}
	for target, sha := range hubapi.ClientBuilds(filepath.Join(wr.StateDir, "dist")) {
		if m.ClientBuilds[target] != sha {
			return true
		}
	}
	if wr.Signer != nil {
		cur := wr.Signer.OwnerKeys()
		if len(cur) != len(m.OwnerKeys) {
			return true
		}
		have := make(map[string]string, len(m.OwnerKeys))
		for _, k := range m.OwnerKeys {
			have[k.CredentialID] = k.PublicKey
		}
		for _, k := range cur {
			if pub, ok := have[k.CredentialID]; !ok || pub != k.PublicKey {
				return true
			}
		}
	}
	return false
}

func (c *buildContext) settingsHubUpdateAvailable() (string, bool) {
	curVer := strings.TrimSpace(c.hubVersion)
	var candidate string
	if c.state != nil && c.state.HubUpdater != nil {
		ust := c.state.HubUpdater.Status()
		if curVer == "" {
			curVer = strings.TrimSpace(ust.CurrentVersion)
		}
		if ust.State != webauth.HubUpdateAvailable || ust.LatestVersion == nil {
			return "", false
		}
		candidate = strings.TrimSpace(*ust.LatestVersion)
	} else if c.auth.UpdateAvailable {
		candidate = strings.TrimSpace(c.auth.UpdateVersion)
	}
	if candidate == "" {
		return "", false
	}
	if curVer != "" && !kernel.IsNewer(curVer, candidate) {
		return "", false
	}
	norm := kernel.NormalizeVersionDisplay(candidate)
	if norm == "" {
		return "", false
	}
	return "v" + norm, true
}

func boolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}
