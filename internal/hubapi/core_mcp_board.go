package hubapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/webauth"
)

func boardCoreMCPTools() []CoreMCPToolDef {
	return []CoreMCPToolDef{
		{
			Name:        "board_status",
			Description: "Cross-machine Live Work Board snapshot (redacted): machines, projects, threads (with PRs, blockers, previews, context refs), waiting_on_you items (with choices and workflow waits), workstreams, recent_done, and recent_results.",
			InputSchema: objSchema(map[string]any{
				"machine": strProp("Optional machine ID or name filter (case-insensitive)."),
				"project": strProp("Optional project ID, title, or repo name filter (case-insensitive)."),
			}),
		},
		{
			Name:        "board_read_context",
			Description: "Read a redacted multi-turn ThreadContext excerpt from the Live Work Board by sha256 digest or thread_id.",
			InputSchema: objSchema(map[string]any{
				"sha256":     strProp("Optional 64-character hex SHA-256 context digest."),
				"thread_id":  strProp("Optional T3 thread ID whose latest context_ref should be read."),
				"machine_id": strProp("Optional machine ID to disambiguate when a thread or digest exists on multiple machines."),
			}),
		},
		{
			Name:        "board_actions",
			Description: "Inspect pending, claimed, and recent remote Live Work Board actions (expired actions are pruned).",
			InputSchema: objSchema(map[string]any{
				"machine_id": strProp("Optional machine ID filter."),
			}),
		},
		{
			Name:        "board_reply",
			Description: "Queue a remote reply to a T3 Code thread on a machine that has remote actions enabled (secrets are refused).",
			InputSchema: objSchema(map[string]any{
				"thread_id":  strProp("Target T3 thread ID."),
				"message":    strProp("Reply message text (must not contain secrets or credentials)."),
				"machine_id": strProp("Optional target machine ID; auto-resolved from the board snapshot when unambiguous."),
			}, "thread_id", "message"),
		},
		{
			Name:        "board_workflow_action",
			Description: "Queue a remote T3 workflow action (signal_workflow, resume_workflow, or withdraw_workflow) on a machine with remote actions enabled (secrets are refused).",
			InputSchema: objSchema(map[string]any{
				"action": map[string]any{
					"type":        "string",
					"enum":        []string{"signal_workflow", "resume_workflow", "withdraw_workflow"},
					"description": "Workflow action type.",
				},
				"workflow_run_id": strProp("Target workflow run ID."),
				"wait_name":       strProp("Wait name (required for signal_workflow; optional for withdraw_workflow when unambiguous)."),
				"value_json":      strProp("RFC 8259 JSON payload for signal_workflow."),
				"message":         strProp("Plain-text payload for signal_workflow (JSON-encoded as a string when value_json is omitted) or withdrawal reason alias for withdraw_workflow."),
				"reason":          strProp("Optional withdrawal reason for withdraw_workflow."),
				"machine_id":      strProp("Optional target machine ID; auto-resolved from the board snapshot when unambiguous."),
			}, "action", "workflow_run_id"),
		},
	}
}

func (s *State) dispatchBoardMCPTool(name string, args map[string]any) ToolOutcome {
	switch name {
	case "board_status":
		return s.toolBoardStatus(args)
	case "board_read_context":
		return s.toolBoardReadContext(args)
	case "board_actions":
		return s.toolBoardActions(args)
	case "board_reply":
		return s.toolBoardReply(args)
	case "board_workflow_action":
		return s.toolBoardWorkflowAction(args)
	default:
		return toolUnknown()
	}
}

func checkAllowedBoardArgs(args map[string]any, allowed ...string) error {
	for k := range args {
		if !slices.Contains(allowed, k) {
			return fmt.Errorf("unexpected argument %q", k)
		}
	}
	return nil
}

func optionalStrArg(args map[string]any, key string) (string, error) {
	raw, exists := args[key]
	if !exists || raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("argument %q must be a string", key)
	}
	return s, nil
}

func boardMachineMatches(rep board.MachineReport, filter string) bool {
	f := strings.TrimSpace(filter)
	if f == "" {
		return true
	}
	if strings.EqualFold(rep.MachineID, f) || strings.EqualFold(rep.MachineName, f) {
		return true
	}
	return strings.EqualFold(rep.MachineID, board.SanitizeMachineSlug(f))
}

func boardProjectMatches(p board.Project, filter string) bool {
	f := strings.TrimSpace(filter)
	if f == "" {
		return true
	}
	return strings.EqualFold(p.ProjectID, f) ||
		strings.EqualFold(p.Title, f) ||
		strings.EqualFold(p.RepoName, f)
}

type mcpBoardProject struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	board.Project
}

type mcpBoardThread struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	board.Thread
}

type mcpBoardWorkstream struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	board.Workstream
}

type mcpBoardDoneItem struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	board.DoneItem
}

func (s *State) toolBoardStatus(args map[string]any) ToolOutcome {
	if err := checkAllowedBoardArgs(args, "machine", "project"); err != nil {
		return toolErr("invalid input", err.Error())
	}
	if s.Board == nil {
		return toolErr("unavailable", "Live Work Board is unavailable on a read-only hub.")
	}
	machineFilter, err := optionalStrArg(args, "machine")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	projectFilter, err := optionalStrArg(args, "project")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	machineFilter = strings.TrimSpace(machineFilter)
	projectFilter = strings.TrimSpace(projectFilter)
	if len(machineFilter) > 128 || len(projectFilter) > 240 {
		return toolErr("invalid input", "Filter value is too long.")
	}

	snap := buildBoardAdminSnapshot(s)
	machines := make([]board.MachineSummary, 0, len(snap.Reports))
	projects := make([]mcpBoardProject, 0)
	threads := make([]mcpBoardThread, 0)
	waiting := make([]board.NeedItem, 0)
	workstreams := make([]mcpBoardWorkstream, 0)
	recentDone := make([]mcpBoardDoneItem, 0)

	var matchedMachineIDs []string
	for _, rep := range snap.Reports {
		if !boardMachineMatches(rep, machineFilter) {
			continue
		}
		matchedMachineIDs = append(matchedMachineIDs, rep.MachineID)

		allowedProjectIDs := map[string]bool{}
		allowedProjectTitles := map[string]bool{}
		repProjects := make([]board.Project, 0, len(rep.Projects))
		for _, p := range rep.Projects {
			if !boardProjectMatches(p, projectFilter) {
				continue
			}
			repProjects = append(repProjects, p)
			allowedProjectIDs[strings.ToLower(p.ProjectID)] = true
			if p.Title != "" {
				allowedProjectTitles[strings.ToLower(p.Title)] = true
			}
			if p.RepoName != "" {
				allowedProjectTitles[strings.ToLower(p.RepoName)] = true
			}
			projects = append(projects, mcpBoardProject{
				MachineID:   rep.MachineID,
				MachineName: rep.MachineName,
				Project:     p,
			})
		}

		matchProjectID := func(pid string) bool {
			if projectFilter == "" {
				return true
			}
			if allowedProjectIDs[strings.ToLower(pid)] {
				return true
			}
			return strings.EqualFold(pid, projectFilter)
		}
		matchProjectTitle := func(title string) bool {
			if projectFilter == "" {
				return true
			}
			if allowedProjectTitles[strings.ToLower(title)] {
				return true
			}
			return strings.EqualFold(title, projectFilter)
		}

		threadCount := 0
		for _, th := range rep.Threads {
			if !matchProjectID(th.ProjectID) {
				continue
			}
			threadCount++
			threads = append(threads, mcpBoardThread{
				MachineID:   rep.MachineID,
				MachineName: rep.MachineName,
				Thread:      th,
			})
		}

		waitingCount := 0
		for _, need := range rep.WaitingOnYou {
			if !matchProjectTitle(need.ProjectTitle) {
				continue
			}
			waitingCount++
			waiting = append(waiting, need)
		}

		wsCount := 0
		for _, ws := range rep.Workstreams {
			if !matchProjectID(ws.ProjectID) {
				continue
			}
			wsCount++
			workstreams = append(workstreams, mcpBoardWorkstream{
				MachineID:   rep.MachineID,
				MachineName: rep.MachineName,
				Workstream:  ws,
			})
		}

		for _, d := range rep.RecentDone {
			if !matchProjectID(d.ProjectID) {
				continue
			}
			recentDone = append(recentDone, mcpBoardDoneItem{
				MachineID:   rep.MachineID,
				MachineName: rep.MachineName,
				DoneItem:    d,
			})
		}

		machines = append(machines, board.MachineSummary{
			MachineID:            rep.MachineID,
			MachineName:          rep.MachineName,
			CollectedAt:          rep.CollectedAt,
			ReceivedAt:           rep.CollectedAt,
			RemoteActionsEnabled: rep.RemoteActionsEnabled,
			Projects:             len(repProjects),
			Threads:              threadCount,
			WaitingOnYou:         waitingCount,
			Workstreams:          wsCount,
		})
	}

	recentResults := snap.RecentResults
	if machineFilter != "" {
		switch len(matchedMachineIDs) {
		case 0:
			recentResults = []board.ActionResult{}
		case 1:
			recentResults = s.Board.ListActions(matchedMachineIDs[0], nowUnix(), 20).RecentResults
		default:
			now := nowUnix()
			merged := make([]board.ActionResult, 0)
			for _, mid := range matchedMachineIDs {
				merged = append(merged, s.Board.ListActions(mid, now, 20).RecentResults...)
			}
			slices.SortStableFunc(merged, func(a, b board.ActionResult) int {
				if a.FinishedAt > b.FinishedAt {
					return -1
				}
				if a.FinishedAt < b.FinishedAt {
					return 1
				}
				return strings.Compare(a.ID, b.ID)
			})
			if len(merged) > 20 {
				merged = merged[:20]
			}
			recentResults = merged
		}
	}
	if recentResults == nil {
		recentResults = []board.ActionResult{}
	}

	return toolOK(map[string]any{
		"machines":       machines,
		"projects":       projects,
		"threads":        threads,
		"waiting_on_you": waiting,
		"workstreams":    workstreams,
		"recent_done":    recentDone,
		"recent_results": recentResults,
	})
}

func (s *State) toolBoardReadContext(args map[string]any) ToolOutcome {
	if err := checkAllowedBoardArgs(args, "sha256", "thread_id", "machine_id"); err != nil {
		return toolErr("invalid input", err.Error())
	}
	if s.Board == nil {
		return toolErr("unavailable", "Live Work Board is unavailable on a read-only hub.")
	}
	shaRaw, err := optionalStrArg(args, "sha256")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	threadID, err := optionalStrArg(args, "thread_id")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	machineID, err := optionalStrArg(args, "machine_id")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	shaHex := strings.ToLower(strings.TrimSpace(shaRaw))
	threadID = strings.TrimSpace(threadID)
	machineID = strings.TrimSpace(machineID)

	if shaHex == "" && threadID == "" {
		return toolErr("invalid input", "Provide either sha256 or thread_id.")
	}
	if machineID != "" && !board.IsValidMachineID(machineID) {
		return toolErr("invalid input", "Invalid machine_id.")
	}
	if shaHex != "" && !board.IsValidSHA256Hex(shaHex) {
		return toolErr("invalid input", "Invalid sha256 digest (expected 64 hex characters).")
	}
	if threadID != "" && !board.IsValidT3ID(threadID) {
		return toolErr("invalid input", "Invalid thread_id.")
	}

	resolvedMachine := machineID
	resolvedSHA := shaHex

	if resolvedMachine == "" || resolvedSHA == "" {
		type ctxMatch struct {
			machineID string
			sha256    string
		}
		seen := map[ctxMatch]struct{}{}
		matches := make([]ctxMatch, 0)
		threadSeenWithoutCtx := false

		for _, rep := range s.Board.ListReports() {
			if machineID != "" && rep.MachineID != machineID {
				continue
			}
			for _, th := range rep.Threads {
				if threadID != "" && th.ThreadID != threadID {
					continue
				}
				if th.ContextRef == nil {
					if threadID != "" {
						threadSeenWithoutCtx = true
					}
					continue
				}
				refSHA := strings.ToLower(th.ContextRef.SHA256)
				if shaHex != "" && refSHA != shaHex {
					continue
				}
				m := ctxMatch{machineID: rep.MachineID, sha256: refSHA}
				if _, dup := seen[m]; !dup {
					seen[m] = struct{}{}
					matches = append(matches, m)
				}
			}
			for _, need := range rep.WaitingOnYou {
				if threadID != "" && need.ThreadID != threadID {
					continue
				}
				if need.ContextRef == nil {
					if threadID != "" {
						threadSeenWithoutCtx = true
					}
					continue
				}
				refSHA := strings.ToLower(need.ContextRef.SHA256)
				if shaHex != "" && refSHA != shaHex {
					continue
				}
				m := ctxMatch{machineID: rep.MachineID, sha256: refSHA}
				if _, dup := seen[m]; !dup {
					seen[m] = struct{}{}
					matches = append(matches, m)
				}
			}
		}

		switch len(matches) {
		case 0:
			if threadSeenWithoutCtx {
				return toolErr("not found", fmt.Sprintf("Thread %q has no stored context on the Live Work Board.", threadID))
			}
			return toolErr("not found", "No matching thread context was found on the Live Work Board.")
		case 1:
			resolvedMachine = matches[0].machineID
			resolvedSHA = matches[0].sha256
		default:
			mids := make([]string, 0, len(matches))
			shas := make([]string, 0, len(matches))
			for _, m := range matches {
				if !slices.Contains(mids, m.machineID) {
					mids = append(mids, m.machineID)
				}
				if !slices.Contains(shas, m.sha256) {
					shas = append(shas, m.sha256)
				}
			}
			slices.Sort(mids)
			slices.Sort(shas)
			if len(mids) == 1 {
				return toolErr("ambiguous", fmt.Sprintf("Context matches multiple digests on machine %s (%s); pass sha256 to disambiguate.", mids[0], strings.Join(shas, ", ")))
			}
			return toolErr("ambiguous", fmt.Sprintf("Context matches multiple machines (%s); pass machine_id to disambiguate.", strings.Join(mids, ", ")))
		}
	}

	ctxObj, err := s.Board.ReadContext(resolvedMachine, resolvedSHA)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return toolErr("not found", "Thread context blob is not stored on the hub.")
		}
		var se board.StoreError
		if errors.As(err, &se) && se.Kind == board.StoreErrInvalid {
			return toolErr("invalid input", se.Error())
		}
		return toolErr("read error", "Failed to read thread context.")
	}
	if threadID != "" && ctxObj.ThreadID != threadID {
		return toolErr("not found", fmt.Sprintf("Stored context %s belongs to a different thread.", resolvedSHA))
	}
	ctxObj.Sanitize()
	return toolOK(map[string]any{
		"machine_id":  resolvedMachine,
		"sha256":      resolvedSHA,
		"thread_id":   ctxObj.ThreadID,
		"total_turns": ctxObj.TotalTurns,
		"truncated":   ctxObj.Truncated,
		"messages":    ctxObj.Messages,
	})
}

func (s *State) toolBoardActions(args map[string]any) ToolOutcome {
	if err := checkAllowedBoardArgs(args, "machine_id"); err != nil {
		return toolErr("invalid input", err.Error())
	}
	if s.Board == nil {
		return toolErr("unavailable", "Live Work Board is unavailable on a read-only hub.")
	}
	machineID, err := optionalStrArg(args, "machine_id")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	machineID = strings.TrimSpace(machineID)
	if machineID != "" && !board.IsValidMachineID(machineID) {
		return toolErr("invalid input", "Invalid machine_id.")
	}
	snap := s.Board.ListActions(machineID, nowUnix(), board.MaxRecentResults).Redacted()
	return toolOK(snap)
}

func (s *State) resolveBoardMachineForThread(threadID string) (string, error) {
	matches := make([]string, 0)
	for _, rep := range s.Board.ListReports() {
		found := false
		for _, th := range rep.Threads {
			if th.ThreadID == threadID {
				found = true
				break
			}
		}
		if !found {
			for _, need := range rep.WaitingOnYou {
				if need.ThreadID == threadID {
					found = true
					break
				}
			}
		}
		if found {
			matches = append(matches, rep.MachineID)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf("thread %q was not found on any reporting machine; pass machine_id", threadID)
	default:
		slices.Sort(matches)
		return "", fmt.Errorf("thread %q appears on multiple machines (%s); pass machine_id", threadID, strings.Join(matches, ", "))
	}
}

func (s *State) resolveBoardWorkflowTarget(runID, waitName, machineID string) (resolvedMachine, resolvedWait string, err error) {
	type wfMatch struct {
		machineID string
		waitName  string
	}
	seen := map[wfMatch]struct{}{}
	matches := make([]wfMatch, 0)
	for _, rep := range s.Board.ListReports() {
		if machineID != "" && rep.MachineID != machineID {
			continue
		}
		record := func(w *string) {
			wn := ""
			if w != nil {
				wn = strings.TrimSpace(*w)
			}
			if waitName != "" && wn != "" && wn != waitName {
				return
			}
			m := wfMatch{machineID: rep.MachineID, waitName: wn}
			if _, dup := seen[m]; !dup {
				seen[m] = struct{}{}
				matches = append(matches, m)
			}
		}
		for _, need := range rep.WaitingOnYou {
			if need.WorkflowRunID != nil && *need.WorkflowRunID == runID {
				record(need.WorkflowWaitName)
			}
		}
		for _, th := range rep.Threads {
			for _, b := range th.Blockers {
				if b.WorkflowRunID != nil && *b.WorkflowRunID == runID {
					record(b.WorkflowWaitName)
				}
			}
		}
	}

	resolvedMachine = machineID
	resolvedWait = waitName

	if resolvedMachine == "" {
		mids := make([]string, 0, len(matches))
		for _, m := range matches {
			if !slices.Contains(mids, m.machineID) {
				mids = append(mids, m.machineID)
			}
		}
		switch len(mids) {
		case 1:
			resolvedMachine = mids[0]
		case 0:
			return "", "", fmt.Errorf("workflow run %q was not found on any reporting machine; pass machine_id", runID)
		default:
			slices.Sort(mids)
			return "", "", fmt.Errorf("workflow run %q appears on multiple machines (%s); pass machine_id", runID, strings.Join(mids, ", "))
		}
	}

	if resolvedWait == "" {
		waits := make([]string, 0)
		for _, m := range matches {
			if m.machineID == resolvedMachine && m.waitName != "" && !slices.Contains(waits, m.waitName) {
				waits = append(waits, m.waitName)
			}
		}
		switch len(waits) {
		case 1:
			resolvedWait = waits[0]
		case 0:
			return resolvedMachine, "", nil
		default:
			slices.Sort(waits)
			return "", "", fmt.Errorf("workflow run %q has multiple active waits (%s); pass wait_name", runID, strings.Join(waits, ", "))
		}
	}

	return resolvedMachine, resolvedWait, nil
}

func (s *State) toolBoardReply(args map[string]any) ToolOutcome {
	if err := checkAllowedBoardArgs(args, "thread_id", "message", "machine_id"); err != nil {
		return toolErr("invalid input", err.Error())
	}
	if s.Board == nil {
		return toolErr("read-only hub", "This hub is read-only.")
	}
	threadID, err := optionalStrArg(args, "thread_id")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	message, err := optionalStrArg(args, "message")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	machineID, err := optionalStrArg(args, "machine_id")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	threadID = strings.TrimSpace(threadID)
	machineID = strings.TrimSpace(machineID)

	if machineID != "" && !board.IsValidMachineID(machineID) {
		return toolErr("invalid input", "Invalid machine_id.")
	}
	if board.TextHasSecret(message) {
		return toolErr("secret refused", "Refused: reply message appears to contain a secret or credential.")
	}
	act := board.Action{
		Value: board.ActionReplyThread{
			ThreadID: threadID,
			Message:  message,
		},
	}
	if act.HasSecret() {
		return toolErr("secret refused", board.ErrActionContainsSecret.Error())
	}
	if vErr := act.Validate(); vErr != nil {
		return toolErr("invalid input", vErr.Error())
	}

	targetMachine := machineID
	if targetMachine == "" {
		resolved, rErr := s.resolveBoardMachineForThread(threadID)
		if rErr != nil {
			return toolErr("invalid input", rErr.Error())
		}
		targetMachine = resolved
	}

	resp, _, eErr := EnqueueBoardAction(s, targetMachine, act)
	if eErr != nil {
		if errors.Is(eErr, board.ErrActionContainsSecret) {
			return toolErr("secret refused", eErr.Error())
		}
		return toolErr("refused", eErr.Error())
	}
	if s.UIEvents != nil {
		s.UIEvents.BumpTopic(webauth.UITopicBoard)
	}
	return toolOK(resp)
}

func (s *State) toolBoardWorkflowAction(args map[string]any) ToolOutcome {
	if err := checkAllowedBoardArgs(args, "action", "workflow_run_id", "wait_name", "value_json", "message", "reason", "machine_id"); err != nil {
		return toolErr("invalid input", err.Error())
	}
	if s.Board == nil {
		return toolErr("read-only hub", "This hub is read-only.")
	}
	actionKind, err := optionalStrArg(args, "action")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	runID, err := optionalStrArg(args, "workflow_run_id")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	waitName, err := optionalStrArg(args, "wait_name")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	valueJSON, err := optionalStrArg(args, "value_json")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	message, err := optionalStrArg(args, "message")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	reason, err := optionalStrArg(args, "reason")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}
	machineID, err := optionalStrArg(args, "machine_id")
	if err != nil {
		return toolErr("invalid input", err.Error())
	}

	actionKind = strings.TrimSpace(actionKind)
	runID = strings.TrimSpace(runID)
	waitName = strings.TrimSpace(waitName)
	machineID = strings.TrimSpace(machineID)

	if !board.IsValidT3ID(runID) {
		return toolErr("invalid input", "Invalid workflow_run_id.")
	}
	if machineID != "" && !board.IsValidMachineID(machineID) {
		return toolErr("invalid input", "Invalid machine_id.")
	}
	if board.TextHasSecret(valueJSON) || board.TextHasSecret(message) || board.TextHasSecret(reason) {
		return toolErr("secret refused", "Refused: workflow action payload appears to contain a secret or credential.")
	}

	var targetMachine string
	var act board.Action

	switch actionKind {
	case "signal_workflow":
		if strings.TrimSpace(reason) != "" {
			return toolErr("invalid input", "signal_workflow does not accept `reason`; use `value_json` or `message`.")
		}
		if strings.TrimSpace(valueJSON) != "" && message != "" {
			return toolErr("invalid input", "Provide either `value_json` or `message` for signal_workflow, not both.")
		}
		payload := strings.TrimSpace(valueJSON)
		if payload == "" && message != "" {
			encoded, mErr := json.Marshal(message)
			if mErr != nil {
				return toolErr("invalid input", "Failed to JSON-encode message.")
			}
			payload = string(encoded)
		}
		if payload == "" {
			return toolErr("invalid input", "signal_workflow requires `value_json` or `message`.")
		}
		resolvedMachine, _, rErr := s.resolveBoardWorkflowTarget(runID, waitName, machineID)
		if rErr != nil {
			return toolErr("invalid input", rErr.Error())
		}
		targetMachine = resolvedMachine
		act = board.Action{
			Value: board.ActionSignalWorkflow{
				RunID:     runID,
				WaitName:  waitName,
				ValueJSON: payload,
			},
		}
	case "resume_workflow":
		if waitName != "" || strings.TrimSpace(valueJSON) != "" || message != "" || reason != "" {
			return toolErr("invalid input", "resume_workflow only accepts `workflow_run_id` and optional `machine_id`.")
		}
		resolvedMachine, _, rErr := s.resolveBoardWorkflowTarget(runID, "", machineID)
		if rErr != nil {
			return toolErr("invalid input", rErr.Error())
		}
		targetMachine = resolvedMachine
		act = board.Action{
			Value: board.ActionResumeWorkflow{
				RunID: runID,
			},
		}
	case "withdraw_workflow":
		if strings.TrimSpace(valueJSON) != "" {
			return toolErr("invalid input", "withdraw_workflow does not accept `value_json`; use optional `reason`.")
		}
		if reason != "" && message != "" && reason != message {
			return toolErr("invalid input", "Provide either `reason` or `message` for withdraw_workflow, not both.")
		}
		effectiveReason := reason
		if effectiveReason == "" {
			effectiveReason = message
		}
		resolvedMachine, resolvedWait, rErr := s.resolveBoardWorkflowTarget(runID, waitName, machineID)
		if rErr != nil {
			return toolErr("invalid input", rErr.Error())
		}
		if resolvedWait == "" {
			return toolErr("invalid input", "withdraw_workflow requires `wait_name` (could not infer an active wait from the board snapshot).")
		}
		targetMachine = resolvedMachine
		var reasonPtr *string
		if effectiveReason != "" {
			reasonPtr = &effectiveReason
		}
		act = board.Action{
			Value: board.ActionWithdrawWorkflow{
				RunID:    runID,
				WaitName: resolvedWait,
				Reason:   reasonPtr,
			},
		}
	default:
		return toolErr("invalid input", "action must be one of: signal_workflow, resume_workflow, withdraw_workflow.")
	}

	if vErr := act.Validate(); vErr != nil {
		return toolErr("invalid input", vErr.Error())
	}
	if act.HasSecret() {
		return toolErr("secret refused", board.ErrActionContainsSecret.Error())
	}
	resp, _, eErr := EnqueueBoardAction(s, targetMachine, act)
	if eErr != nil {
		if errors.Is(eErr, board.ErrActionContainsSecret) {
			return toolErr("secret refused", eErr.Error())
		}
		return toolErr("refused", eErr.Error())
	}
	if s.UIEvents != nil {
		s.UIEvents.BumpTopic(webauth.UITopicBoard)
	}
	return toolOK(resp)
}
