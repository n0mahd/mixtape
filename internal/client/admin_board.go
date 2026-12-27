package client

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/board"
	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const maxBoardPreviewFetchBytes int64 = 4 << 20

// BoardUsage is the thorough `mxtp board --help` output.
const BoardUsage = `usage:
  mxtp board status [--local] [--machine M] [--project P] [--json]
  mxtp board reply <thread_id> <message> [--machine M] [--json]
  mxtp board signal <workflow_run_id> <wait_name> (--value <json> | --message <text>) [--idempotency-key K] [--machine M] [--json]
  mxtp board resume <workflow_run_id> [--machine M] [--json]
  mxtp board withdraw <workflow_run_id> [wait_name] [--wait <wait_name>] [--reason <text>] [--machine M] [--json]
  mxtp board context <sha256|thread_id> [--machine M] [--json]
  mxtp board previews list [--thread <id>] [--machine M] [--json]
  mxtp board previews fetch <machine_id> <file> [--out <path>] [--json]
  mxtp board previews fetch --thread <id> [--index N] [--machine M] [--out <path>] [--json]
  mxtp board actions [--machine M] [--json]
  mxtp board remote-actions [status|enable|disable] [--json]
  mxtp board sync [--json]`

var boardValueFlags = []string{
	"--machine",
	"--project",
	"--value",
	"--message",
	"--reason",
	"--wait",
	"--idempotency-key",
	"--thread",
	"--index",
	"--out",
}

var boardBoolFlags = []string{
	"--json",
	"--local",
	"--help",
	"-h",
}

type parsedBoardArgs struct {
	words  []string
	values map[string]string
	hasVal map[string]bool
	flags  map[string]bool
}

func parseBoardArgs(raw []string) (parsedBoardArgs, error) {
	a := parsedBoardArgs{
		values: make(map[string]string),
		hasVal: make(map[string]bool),
		flags:  make(map[string]bool),
	}
	afterDashDash := false
	for i := 0; i < len(raw); i++ {
		w := raw[i]
		if afterDashDash {
			a.words = append(a.words, w)
			continue
		}
		if w == "--" {
			afterDashDash = true
			continue
		}
		if k, v, hasEq := strings.Cut(w, "="); hasEq && slices.Contains(boardValueFlags, k) {
			a.values[k] = v
			a.hasVal[k] = true
			continue
		}
		if slices.Contains(boardValueFlags, w) {
			if i+1 >= len(raw) {
				return a, fmt.Errorf("%s needs a value", w)
			}
			a.values[w] = raw[i+1]
			a.hasVal[w] = true
			i++
			continue
		}
		if slices.Contains(boardBoolFlags, w) {
			a.flags[w] = true
			continue
		}
		if strings.HasPrefix(w, "-") && w != "-" {
			return a, fmt.Errorf("unknown flag %q\n%s", w, BoardUsage)
		}
		a.words = append(a.words, w)
	}
	return a, nil
}

func (a parsedBoardArgs) word(i int) string {
	if i < len(a.words) {
		return a.words[i]
	}
	return ""
}

func (a parsedBoardArgs) isJSON() bool { return a.flags["--json"] }

func (a parsedBoardArgs) wantsHelp() bool { return a.flags["--help"] || a.flags["-h"] }

// runBoardCLI handles `mxtp board ...` from the top-level CLI, dispatching local
// subcommands (remote-actions, sync, status --local, help) directly and delegating
// hub-backed commands to RunAdminNoun.
func runBoardCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	a, err := parseBoardArgs(args)
	if err != nil {
		return err
	}
	verb := a.word(0)
	if a.wantsHelp() || verb == "help" {
		writeLine(stdout, BoardUsage)
		return nil
	}

	switch verb {
	case "remote-actions":
		return runBoardRemoteActionsCLI(paths, a, stdout)
	case "sync":
		return runBoardSyncCLI(ctx, paths, a, stdout)
	case "status":
		if a.flags["--local"] {
			return runBoardStatusLocalCLI(ctx, paths, a, stdout)
		}
	}

	cli, err := LoadCLIConfig(paths.CLI)
	if err != nil {
		return err
	}
	return RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "board", args, strings.NewReader(""), stdout, stderr)
}

func runBoardRemoteActionsCLI(paths Paths, a parsedBoardArgs, stdout io.Writer) error {
	sub := a.word(1)
	if sub == "" {
		sub = "status"
	}
	switch sub {
	case "enable", "disable":
		enabled := sub == "enable"
		if _, err := board.UpdateBoardRemoteActions(paths.Config, enabled); err != nil {
			return err
		}
		if a.isJSON() {
			return writePrettyJSON(stdout, map[string]any{
				"ok":                     true,
				"remote_actions_enabled": enabled,
			})
		}
		state := "disabled"
		if enabled {
			state = "enabled"
		}
		writeFmt(stdout, "Work Board remote actions %s on this machine.\n", state)
		return nil
	case "status":
		s, err := board.ReadClientSettings(paths.Config)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return writePrettyJSON(stdout, map[string]any{
				"remote_actions_enabled": s.BoardRemoteActions,
				"machine":                s.Machine,
			})
		}
		state := "disabled"
		if s.BoardRemoteActions {
			state = "enabled"
		}
		writeFmt(stdout, "Work Board remote actions: %s\n", state)
		return nil
	default:
		return errors.New("usage: mxtp board remote-actions [status|enable|disable] [--json]")
	}
}

func runBoardSyncCLI(ctx context.Context, paths Paths, a parsedBoardArgs, stdout io.Writer) error {
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	hubClient := NewBoardHubClient(cfg.Hub, cfg.Token)
	st := &board.SyncState{}
	outcome, sErr := board.SyncOnce(
		ctx,
		board.SyncConfig{RemoteActionsEnabled: cfg.BoardRemoteActions},
		hubClient,
		st,
		board.DefaultCollectorConfig(paths.Home, cfg.Machine),
		defaultBoardActionRunnerConfig(paths.Home, cfg.Machine),
		true,
	)
	if sErr != nil {
		return sErr
	}
	statusStr := "synced"
	switch outcome.Kind {
	case board.SyncSkipped:
		statusStr = "skipped"
	case board.SyncUnchanged:
		statusStr = "unchanged"
	case board.SyncSynced:
		statusStr = "synced"
	}
	if a.isJSON() {
		return writePrettyJSON(stdout, map[string]any{
			"ok":                true,
			"status":            statusStr,
			"changed":           outcome.Changed,
			"previews_uploaded": outcome.PreviewsUploaded,
			"contexts_uploaded": outcome.ContextsUploaded,
			"actions_executed":  outcome.ActionsExecuted,
		})
	}
	if outcome.Kind == board.SyncSkipped {
		writeLine(stdout, "Skipped Work Board sync (no local T3 Code database found).")
		return nil
	}
	writeLine(stdout, "Synced Work Board snapshot to hub.")
	return nil
}

func runBoardStatusLocalCLI(ctx context.Context, paths Paths, a parsedBoardArgs, stdout io.Writer) error {
	name := defaultMachineName()
	if cfg, err := LoadConfig(paths.Config); err == nil && cfg.Machine != "" {
		name = cfg.Machine
	}
	rep, err := board.CollectMachineBoard(ctx, board.DefaultCollectorConfig(paths.Home, name))
	if err != nil {
		return err
	}
	if proj := strings.TrimSpace(a.values["--project"]); proj != "" {
		rep = filterMachineReportByProject(rep, proj)
	}
	if a.isJSON() {
		return writePrettyJSON(stdout, rep)
	}
	printMachineReportSummary(stdout, rep)
	return nil
}

// runBoardRaw executes Hub-backed `mxtp board ...` commands via /api/admin/board*.
func (r *adminRunner) runBoardRaw(ctx context.Context, raw []string) error {
	a, err := parseBoardArgs(raw)
	if err != nil {
		return err
	}
	verb := a.word(0)
	if a.wantsHelp() || verb == "help" {
		writeLine(r.stdout, BoardUsage)
		return nil
	}
	switch verb {
	case "", "status":
		return r.runBoardStatus(ctx, a)
	case "reply":
		return r.runBoardReply(ctx, a)
	case "signal":
		return r.runBoardSignal(ctx, a)
	case "resume":
		return r.runBoardResume(ctx, a)
	case "withdraw":
		return r.runBoardWithdraw(ctx, a)
	case "context":
		return r.runBoardContext(ctx, a)
	case "previews":
		return r.runBoardPreviews(ctx, a)
	case "actions":
		return r.runBoardActions(ctx, a)
	default:
		return fmt.Errorf("unknown command: mxtp board %s\n%s", verb, BoardUsage)
	}
}

func boardAdminJSON[T any](ctx context.Context, r *adminRunner, method, path string, reqBody any) (T, error) {
	var zero T
	obj, err := r.http.AdminCall(ctx, r.hub, r.token, method, path, reqBody)
	if err != nil {
		return zero, err
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return zero, err
	}
	var out T
	if err := json.Unmarshal(encoded, &out); err != nil {
		return zero, fmt.Errorf("invalid board response: %w", err)
	}
	return out, nil
}

func (r *adminRunner) fetchBoardSnapshot(ctx context.Context) (coreboard.AdminSnapshot, error) {
	snap, err := boardAdminJSON[coreboard.AdminSnapshot](ctx, r, http.MethodGet, "/api/admin/board", nil)
	if err != nil {
		return coreboard.AdminSnapshot{}, err
	}
	if snap.Machines == nil {
		snap.Machines = []coreboard.MachineSummary{}
	}
	if snap.Reports == nil {
		snap.Reports = []coreboard.MachineReport{}
	}
	if snap.RecentResults == nil {
		snap.RecentResults = []coreboard.ActionResult{}
	}
	return snap, nil
}

func matchBoardMachineFilter(machineID, machineName, filter string) bool {
	f := strings.TrimSpace(filter)
	if f == "" {
		return true
	}
	if strings.EqualFold(machineID, f) || strings.EqualFold(machineName, f) {
		return true
	}
	return strings.EqualFold(machineID, coreboard.SanitizeMachineSlug(f))
}

func filterMachineReportByProject(rep coreboard.MachineReport, projectFilter string) coreboard.MachineReport {
	pf := strings.TrimSpace(projectFilter)
	if pf == "" {
		return rep
	}
	allowedIDs := map[string]bool{}
	allowedTitles := map[string]bool{}
	projects := make([]coreboard.Project, 0)
	for _, p := range rep.Projects {
		if strings.EqualFold(p.ProjectID, pf) || strings.EqualFold(p.Title, pf) || strings.EqualFold(p.RepoName, pf) {
			projects = append(projects, p)
			allowedIDs[strings.ToLower(p.ProjectID)] = true
			if p.Title != "" {
				allowedTitles[strings.ToLower(p.Title)] = true
			}
			if p.RepoName != "" {
				allowedTitles[strings.ToLower(p.RepoName)] = true
			}
		}
	}
	matchID := func(pid string) bool {
		return allowedIDs[strings.ToLower(pid)] || strings.EqualFold(pid, pf)
	}
	matchTitle := func(title string) bool {
		return allowedTitles[strings.ToLower(title)] || strings.EqualFold(title, pf)
	}

	threads := make([]coreboard.Thread, 0)
	for _, th := range rep.Threads {
		if matchID(th.ProjectID) {
			threads = append(threads, th)
		}
	}
	needs := make([]coreboard.NeedItem, 0)
	for _, n := range rep.WaitingOnYou {
		if matchTitle(n.ProjectTitle) {
			needs = append(needs, n)
		}
	}
	workstreams := make([]coreboard.Workstream, 0)
	for _, ws := range rep.Workstreams {
		if matchID(ws.ProjectID) {
			workstreams = append(workstreams, ws)
		}
	}
	done := make([]coreboard.DoneItem, 0)
	for _, d := range rep.RecentDone {
		if matchID(d.ProjectID) {
			done = append(done, d)
		}
	}

	out := rep
	out.Projects = projects
	out.Threads = threads
	out.WaitingOnYou = needs
	out.Workstreams = workstreams
	out.RecentDone = done
	return out
}

func filterBoardSnapshot(snap coreboard.AdminSnapshot, machineFilter, projectFilter string) coreboard.AdminSnapshot {
	mf := strings.TrimSpace(machineFilter)
	pf := strings.TrimSpace(projectFilter)
	if mf == "" && pf == "" {
		return snap
	}
	outReports := make([]coreboard.MachineReport, 0, len(snap.Reports))
	outMachines := make([]coreboard.MachineSummary, 0, len(snap.Reports))
	for _, rep := range snap.Reports {
		if !matchBoardMachineFilter(rep.MachineID, rep.MachineName, mf) {
			continue
		}
		filtered := filterMachineReportByProject(rep, pf)
		outReports = append(outReports, filtered)
		outMachines = append(outMachines, coreboard.MachineSummary{
			MachineID:            filtered.MachineID,
			MachineName:          filtered.MachineName,
			CollectedAt:          filtered.CollectedAt,
			ReceivedAt:           filtered.CollectedAt,
			RemoteActionsEnabled: filtered.RemoteActionsEnabled,
			Projects:             len(filtered.Projects),
			Threads:              len(filtered.Threads),
			WaitingOnYou:         len(filtered.WaitingOnYou),
			Workstreams:          len(filtered.Workstreams),
		})
	}
	recent := snap.RecentResults
	if recent == nil {
		recent = []coreboard.ActionResult{}
	}
	return coreboard.AdminSnapshot{
		Machines:      outMachines,
		Reports:       outReports,
		RecentResults: recent,
	}
}

func (r *adminRunner) runBoardStatus(ctx context.Context, a parsedBoardArgs) error {
	snap, err := r.fetchBoardSnapshot(ctx)
	if err != nil {
		return err
	}
	filtered := filterBoardSnapshot(snap, a.values["--machine"], a.values["--project"])
	if a.isJSON() {
		return writePrettyJSON(r.stdout, filtered)
	}
	if len(filtered.Reports) == 0 {
		writeLine(r.stdout, "No machines reporting to the Live Work Board.")
		return nil
	}
	for i, rep := range filtered.Reports {
		if i > 0 {
			writeLine(r.stdout, "")
		}
		printMachineReportSummary(r.stdout, rep)
	}
	if len(filtered.RecentResults) > 0 {
		writeLine(r.stdout, "")
		writeFmt(r.stdout, "Recent action results (%d):\n", len(filtered.RecentResults))
		for _, res := range filtered.RecentResults {
			status := "ok"
			if !res.OK {
				status = "error"
			}
			writeFmt(r.stdout, "  %s  [%s]  %s\n", res.ID, status, res.Message)
		}
	}
	return nil
}

func printMachineReportSummary(w io.Writer, rep coreboard.MachineReport) {
	remote := "off"
	if rep.RemoteActionsEnabled {
		remote = "on"
	}
	writeFmt(w, "%s (%s)  remote-actions=%s  projects=%d  threads=%d  waiting=%d  workstreams=%d\n",
		rep.MachineName, rep.MachineID, remote, len(rep.Projects), len(rep.Threads), len(rep.WaitingOnYou), len(rep.Workstreams))
	if len(rep.WaitingOnYou) > 0 {
		writeLine(w, "  Waiting on you:")
		for _, n := range rep.WaitingOnYou {
			extra := ""
			if n.WorkflowRunID != nil {
				extra = " run=" + *n.WorkflowRunID
				if n.WorkflowWaitName != nil {
					extra += " wait=" + *n.WorkflowWaitName
				}
			}
			writeFmt(w, "    [%s] %s (%s%s): %s\n", n.Kind, n.ThreadID, n.ProjectTitle, extra, n.Headline)
		}
	}
	if len(rep.Threads) > 0 {
		writeLine(w, "  Threads:")
		for _, th := range rep.Threads {
			writeFmt(w, "    [%s] %s  %s\n", th.Status, th.ThreadID, th.Title)
		}
	}
}

func resolveMachineArgOrFail(raw string) (string, error) {
	m := strings.TrimSpace(raw)
	if !coreboard.IsValidMachineID(m) {
		return "", fmt.Errorf("invalid machine id %q", raw)
	}
	return m, nil
}

// resolveMachineFromSnapshot resolves a --machine flag against snap so a
// MachineName whose canonical MachineID has a collision suffix (e.g. "laptop"
// -> "laptop-a1b2c3") resolves to rep.MachineID.
func resolveMachineFromSnapshot(snap coreboard.AdminSnapshot, raw string) (string, error) {
	m, err := resolveMachineArgOrFail(raw)
	if err != nil {
		return "", err
	}
	var matches []string
	for _, rep := range snap.Reports {
		if strings.EqualFold(rep.MachineID, m) {
			return rep.MachineID, nil
		}
		if matchBoardMachineFilter(rep.MachineID, rep.MachineName, m) {
			if !slices.Contains(matches, rep.MachineID) {
				matches = append(matches, rep.MachineID)
			}
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return m, nil
	default:
		slices.Sort(matches)
		return "", fmt.Errorf("machine %q matches multiple machines (%s); pass the canonical machine id", raw, strings.Join(matches, ", "))
	}
}

func (r *adminRunner) resolveMachineFlag(ctx context.Context, raw string) (string, error) {
	if _, err := resolveMachineArgOrFail(raw); err != nil {
		return "", err
	}
	snap, err := r.fetchBoardSnapshot(ctx)
	if err != nil {
		return "", err
	}
	return resolveMachineFromSnapshot(snap, raw)
}

func resolveMachineForThreadSnapshot(snap coreboard.AdminSnapshot, threadID string) (string, error) {
	matches := make([]string, 0)
	for _, rep := range snap.Reports {
		found := false
		for _, th := range rep.Threads {
			if th.ThreadID == threadID {
				found = true
				break
			}
		}
		if !found {
			for _, n := range rep.WaitingOnYou {
				if n.ThreadID == threadID {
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
		return "", fmt.Errorf("thread %q was not found on any reporting machine; pass --machine <name>", threadID)
	default:
		slices.Sort(matches)
		return "", fmt.Errorf("thread %q appears on multiple machines (%s); pass --machine <name>", threadID, strings.Join(matches, ", "))
	}
}

func resolveWorkflowTargetFromSnapshot(snap coreboard.AdminSnapshot, runID, waitName, machineFilter string) (resolvedMachine, resolvedWait string, err error) {
	type wfMatch struct {
		machineID string
		waitName  string
	}
	seen := map[wfMatch]struct{}{}
	matches := make([]wfMatch, 0)

	for _, rep := range snap.Reports {
		if machineFilter != "" && !matchBoardMachineFilter(rep.MachineID, rep.MachineName, machineFilter) {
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
		for _, n := range rep.WaitingOnYou {
			if n.WorkflowRunID != nil && *n.WorkflowRunID == runID {
				record(n.WorkflowWaitName)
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

	resolvedMachine = ""
	if machineFilter != "" {
		m, mErr := resolveMachineFromSnapshot(snap, machineFilter)
		if mErr != nil {
			return "", "", mErr
		}
		resolvedMachine = m
	} else {
		mids := make([]string, 0)
		for _, m := range matches {
			if !slices.Contains(mids, m.machineID) {
				mids = append(mids, m.machineID)
			}
		}
		switch len(mids) {
		case 1:
			resolvedMachine = mids[0]
		case 0:
			return "", "", fmt.Errorf("workflow run %q was not found on any reporting machine; pass --machine <name>", runID)
		default:
			slices.Sort(mids)
			return "", "", fmt.Errorf("workflow run %q appears on multiple machines (%s); pass --machine <name>", runID, strings.Join(mids, ", "))
		}
	}

	resolvedWait = waitName
	if resolvedWait == "" {
		waits := make([]string, 0)
		for _, m := range matches {
			if matchBoardMachineFilter(m.machineID, m.machineID, resolvedMachine) && m.waitName != "" && !slices.Contains(waits, m.waitName) {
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
			return "", "", fmt.Errorf("workflow run %q has multiple active waits (%s); pass <wait_name> or --wait <name>", runID, strings.Join(waits, ", "))
		}
	}

	return resolvedMachine, resolvedWait, nil
}

func (r *adminRunner) enqueueBoardActionCLI(ctx context.Context, a parsedBoardArgs, targetMachine string, act coreboard.Action, label string) error {
	if err := act.Validate(); err != nil {
		return err
	}
	if act.HasSecret() {
		return coreboard.ErrActionContainsSecret
	}
	req := coreboard.ActionEnqueueRequest{
		TargetMachineID: targetMachine,
		Action:          act,
	}
	resp, err := boardAdminJSON[coreboard.ActionEnqueueResponse](ctx, r, http.MethodPost, "/api/admin/board/action", req)
	if err != nil {
		return err
	}
	if a.isJSON() {
		return writePrettyJSON(r.stdout, resp)
	}
	writeFmt(r.stdout, "Queued %s %s for %s.\n", label, resp.ID, resp.TargetMachineID)
	return nil
}

func (r *adminRunner) runBoardReply(ctx context.Context, a parsedBoardArgs) error {
	threadID := strings.TrimSpace(a.word(1))
	msg := a.word(2)
	if threadID == "" || msg == "" || len(a.words) > 3 {
		return errors.New("usage: mxtp board reply <thread_id> <message> [--machine M] [--json]")
	}
	act := coreboard.Action{
		Value: coreboard.ActionReplyThread{
			ThreadID: threadID,
			Message:  msg,
		},
	}
	if err := act.Validate(); err != nil {
		return err
	}
	var targetMachine string
	if mRaw := strings.TrimSpace(a.values["--machine"]); mRaw != "" {
		m, err := r.resolveMachineFlag(ctx, mRaw)
		if err != nil {
			return err
		}
		targetMachine = m
	} else {
		snap, err := r.fetchBoardSnapshot(ctx)
		if err != nil {
			return err
		}
		resolved, err := resolveMachineForThreadSnapshot(snap, threadID)
		if err != nil {
			return err
		}
		targetMachine = resolved
	}
	return r.enqueueBoardActionCLI(ctx, a, targetMachine, act, "remote reply")
}

func (r *adminRunner) runBoardSignal(ctx context.Context, a parsedBoardArgs) error {
	runID := strings.TrimSpace(a.word(1))
	waitName := strings.TrimSpace(a.word(2))
	if runID == "" || waitName == "" || len(a.words) > 3 {
		return errors.New("usage: mxtp board signal <workflow_run_id> <wait_name> (--value <json> | --message <text>) [--idempotency-key K] [--machine M] [--json]")
	}
	hasValue := a.hasVal["--value"]
	hasMessage := a.hasVal["--message"]
	if hasValue && hasMessage {
		return errors.New("pass either --value <json> or --message <text>, not both")
	}
	if !hasValue && !hasMessage {
		return errors.New("mxtp board signal requires --value <json> or --message <text>")
	}
	valJSON := strings.TrimSpace(a.values["--value"])
	if hasMessage {
		encoded, err := json.Marshal(a.values["--message"])
		if err != nil {
			return err
		}
		valJSON = string(encoded)
	}
	var idemPtr *string
	if k := strings.TrimSpace(a.values["--idempotency-key"]); k != "" {
		idemPtr = &k
	}
	act := coreboard.Action{
		Value: coreboard.ActionSignalWorkflow{
			RunID:          runID,
			WaitName:       waitName,
			ValueJSON:      valJSON,
			IdempotencyKey: idemPtr,
		},
	}
	if err := act.Validate(); err != nil {
		return err
	}

	var targetMachine string
	if mRaw := strings.TrimSpace(a.values["--machine"]); mRaw != "" {
		m, err := r.resolveMachineFlag(ctx, mRaw)
		if err != nil {
			return err
		}
		targetMachine = m
	} else {
		snap, err := r.fetchBoardSnapshot(ctx)
		if err != nil {
			return err
		}
		resolved, _, err := resolveWorkflowTargetFromSnapshot(snap, runID, waitName, "")
		if err != nil {
			return err
		}
		targetMachine = resolved
	}
	return r.enqueueBoardActionCLI(ctx, a, targetMachine, act, "workflow signal")
}

func (r *adminRunner) runBoardResume(ctx context.Context, a parsedBoardArgs) error {
	runID := strings.TrimSpace(a.word(1))
	if runID == "" || len(a.words) > 2 {
		return errors.New("usage: mxtp board resume <workflow_run_id> [--machine M] [--json]")
	}
	if a.hasVal["--message"] {
		return errors.New("resume_workflow does not accept --message; use `mxtp board signal` to pass a payload to a workflow wait")
	}
	act := coreboard.Action{
		Value: coreboard.ActionResumeWorkflow{
			RunID: runID,
		},
	}
	if err := act.Validate(); err != nil {
		return err
	}

	var targetMachine string
	if mRaw := strings.TrimSpace(a.values["--machine"]); mRaw != "" {
		m, err := r.resolveMachineFlag(ctx, mRaw)
		if err != nil {
			return err
		}
		targetMachine = m
	} else {
		snap, err := r.fetchBoardSnapshot(ctx)
		if err != nil {
			return err
		}
		resolved, _, err := resolveWorkflowTargetFromSnapshot(snap, runID, "", "")
		if err != nil {
			return err
		}
		targetMachine = resolved
	}
	return r.enqueueBoardActionCLI(ctx, a, targetMachine, act, "workflow resume")
}

func (r *adminRunner) runBoardWithdraw(ctx context.Context, a parsedBoardArgs) error {
	runID := strings.TrimSpace(a.word(1))
	posWait := strings.TrimSpace(a.word(2))
	flagWait := strings.TrimSpace(a.values["--wait"])
	if runID == "" || len(a.words) > 3 {
		return errors.New("usage: mxtp board withdraw <workflow_run_id> [wait_name] [--wait <wait_name>] [--reason <text>] [--machine M] [--json]")
	}
	if posWait != "" && flagWait != "" && posWait != flagWait {
		return errors.New("conflicting wait names given as positional argument and --wait")
	}
	waitName := posWait
	if waitName == "" {
		waitName = flagWait
	}
	if !coreboard.IsValidT3ID(runID) {
		return fmt.Errorf("invalid workflow_run_id %q", runID)
	}
	if waitName != "" && !coreboard.IsValidT3ID(waitName) {
		return fmt.Errorf("invalid wait_name %q", waitName)
	}

	machineRaw := strings.TrimSpace(a.values["--machine"])
	targetMachine := ""
	if machineRaw != "" && waitName != "" {
		m, err := r.resolveMachineFlag(ctx, machineRaw)
		if err != nil {
			return err
		}
		targetMachine = m
	} else {
		snap, err := r.fetchBoardSnapshot(ctx)
		if err != nil {
			return err
		}
		resolvedMachine, resolvedWait, err := resolveWorkflowTargetFromSnapshot(snap, runID, waitName, machineRaw)
		if err != nil {
			return err
		}
		targetMachine = resolvedMachine
		waitName = resolvedWait
	}
	if waitName == "" {
		return fmt.Errorf("could not determine active wait_name for workflow run %q; pass <wait_name> or --wait <name>", runID)
	}

	var reasonPtr *string
	if a.hasVal["--reason"] {
		reasonVal := a.values["--reason"]
		reasonPtr = &reasonVal
	}
	act := coreboard.Action{
		Value: coreboard.ActionWithdrawWorkflow{
			RunID:    runID,
			WaitName: waitName,
			Reason:   reasonPtr,
		},
	}
	return r.enqueueBoardActionCLI(ctx, a, targetMachine, act, "workflow withdrawal")
}

func (r *adminRunner) runBoardContext(ctx context.Context, a parsedBoardArgs) error {
	target := strings.TrimSpace(a.word(1))
	if target == "" || len(a.words) > 2 {
		return errors.New("usage: mxtp board context <sha256|thread_id> [--machine M] [--json]")
	}
	machineRaw := strings.TrimSpace(a.values["--machine"])
	if machineRaw != "" {
		if _, err := resolveMachineArgOrFail(machineRaw); err != nil {
			return err
		}
	}

	isSHA := coreboard.IsValidSHA256Hex(target)
	if !isSHA && !coreboard.IsValidT3ID(target) {
		return fmt.Errorf("invalid context target %q (expected 64-hex sha256 or thread id)", target)
	}

	var resolvedMachine, resolvedSHA string
	if isSHA && machineRaw != "" {
		m, err := r.resolveMachineFlag(ctx, machineRaw)
		if err != nil {
			return err
		}
		resolvedMachine = m
		resolvedSHA = strings.ToLower(target)
	} else {
		snap, err := r.fetchBoardSnapshot(ctx)
		if err != nil {
			return err
		}
		type ctxMatch struct {
			machineID string
			sha256    string
		}
		seen := map[ctxMatch]struct{}{}
		matches := make([]ctxMatch, 0)
		threadSeenWithoutCtx := false

		for _, rep := range snap.Reports {
			if machineRaw != "" && !matchBoardMachineFilter(rep.MachineID, rep.MachineName, machineRaw) {
				continue
			}
			for _, th := range rep.Threads {
				if !isSHA && th.ThreadID != target {
					continue
				}
				if th.ContextRef == nil {
					if !isSHA {
						threadSeenWithoutCtx = true
					}
					continue
				}
				refSHA := strings.ToLower(th.ContextRef.SHA256)
				if isSHA && refSHA != strings.ToLower(target) {
					continue
				}
				m := ctxMatch{machineID: rep.MachineID, sha256: refSHA}
				if _, dup := seen[m]; !dup {
					seen[m] = struct{}{}
					matches = append(matches, m)
				}
			}
			for _, n := range rep.WaitingOnYou {
				if !isSHA && n.ThreadID != target {
					continue
				}
				if n.ContextRef == nil {
					if !isSHA {
						threadSeenWithoutCtx = true
					}
					continue
				}
				refSHA := strings.ToLower(n.ContextRef.SHA256)
				if isSHA && refSHA != strings.ToLower(target) {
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
				return fmt.Errorf("thread %q has no stored context yet", target)
			}
			return fmt.Errorf("context for %q was not found on the Live Work Board", target)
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
				return fmt.Errorf("context for %q matches multiple digests on machine %s (%s); pass <sha256> directly", target, mids[0], strings.Join(shas, ", "))
			}
			return fmt.Errorf("context for %q matches multiple machines (%s); pass --machine <name>", target, strings.Join(mids, ", "))
		}
	}

	path := "/api/admin/board/contexts/" + url.PathEscape(resolvedMachine) + "/" + url.PathEscape(resolvedSHA)
	ctxObj, err := boardAdminJSON[coreboard.ThreadContext](ctx, r, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if a.isJSON() {
		return writePrettyJSON(r.stdout, ctxObj)
	}
	writeFmt(r.stdout, "Thread %s (%d message(s), total_turns=%d, truncated=%v)\n",
		ctxObj.ThreadID, len(ctxObj.Messages), ctxObj.TotalTurns, ctxObj.Truncated)
	for _, m := range ctxObj.Messages {
		writeFmt(r.stdout, "\n[%s] %s\n%s\n", m.Role, m.CreatedAt, m.Text)
	}
	return nil
}

type boardPreviewEntry struct {
	MachineID    string                `json:"machine_id"`
	MachineName  string                `json:"machine_name"`
	ThreadID     string                `json:"thread_id"`
	ThreadTitle  string                `json:"thread_title,omitempty"`
	AttachmentID string                `json:"attachment_id"`
	File         string                `json:"file"`
	Kind         coreboard.PreviewKind `json:"kind"`
	Title        string                `json:"title"`
	MIMEType     *string               `json:"mime_type,omitempty"`
	SHA256       *string               `json:"sha256,omitempty"`
	SizeBytes    *uint64               `json:"size_bytes,omitempty"`
	URL          string                `json:"url"`
}

func collectBoardPreviews(snap coreboard.AdminSnapshot, machineFilter, threadFilter string) []boardPreviewEntry {
	type dedupKey struct {
		machineID string
		threadID  string
		file      string
	}
	seen := map[dedupKey]struct{}{}
	out := make([]boardPreviewEntry, 0)
	add := func(rep coreboard.MachineReport, threadID, threadTitle string, p coreboard.PreviewRef) {
		if threadFilter != "" && threadID != threadFilter {
			return
		}
		fn, ok := p.Filename()
		if !ok {
			return
		}
		k := dedupKey{machineID: rep.MachineID, threadID: threadID, file: fn}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		out = append(out, boardPreviewEntry{
			MachineID:    rep.MachineID,
			MachineName:  rep.MachineName,
			ThreadID:     threadID,
			ThreadTitle:  threadTitle,
			AttachmentID: p.AttachmentID,
			File:         fn,
			Kind:         p.Kind,
			Title:        p.Title,
			MIMEType:     p.MIMEType,
			SHA256:       p.SHA256,
			SizeBytes:    p.SizeBytes,
			URL:          "/api/board/preview/" + url.PathEscape(rep.MachineID) + "/" + url.PathEscape(fn),
		})
	}

	for _, rep := range snap.Reports {
		if !matchBoardMachineFilter(rep.MachineID, rep.MachineName, machineFilter) {
			continue
		}
		threadTitles := make(map[string]string, len(rep.Threads))
		for _, th := range rep.Threads {
			threadTitles[th.ThreadID] = th.Title
		}
		for _, n := range rep.WaitingOnYou {
			for _, p := range n.Previews {
				add(rep, n.ThreadID, threadTitles[n.ThreadID], p)
			}
		}
		for _, th := range rep.Threads {
			for _, p := range th.Previews {
				add(rep, th.ThreadID, th.Title, p)
			}
		}
	}
	return out
}

func (r *adminRunner) runBoardPreviews(ctx context.Context, a parsedBoardArgs) error {
	sub := a.word(1)
	if sub == "" {
		sub = "list"
	}
	switch sub {
	case "list":
		return r.runBoardPreviewsList(ctx, a)
	case "fetch":
		return r.runBoardPreviewsFetch(ctx, a)
	default:
		return errors.New("usage: mxtp board previews list [--thread <id>] [--machine M] [--json] | fetch <machine_id> <file> [--out <path>] [--json]")
	}
}

func (r *adminRunner) runBoardPreviewsList(ctx context.Context, a parsedBoardArgs) error {
	threadFilter := strings.TrimSpace(a.values["--thread"])
	if threadFilter != "" && !coreboard.IsValidT3ID(threadFilter) {
		return fmt.Errorf("invalid thread id %q", threadFilter)
	}
	snap, err := r.fetchBoardSnapshot(ctx)
	if err != nil {
		return err
	}
	items := collectBoardPreviews(snap, a.values["--machine"], threadFilter)
	if a.isJSON() {
		return writePrettyJSON(r.stdout, map[string]any{
			"count":    len(items),
			"previews": items,
		})
	}
	if len(items) == 0 {
		writeLine(r.stdout, "No board previews found.")
		return nil
	}
	for _, it := range items {
		writeFmt(r.stdout, "%s  %s  (%s)  thread=%s  %s\n", it.MachineID, it.File, it.Kind, it.ThreadID, it.Title)
	}
	return nil
}

func validateSafeOutPath(outPath string) error {
	if strings.TrimSpace(outPath) == "" {
		return errors.New("--out path must not be empty")
	}
	if err := safefs.CheckNoSymlinksAlong(outPath); err != nil {
		return fmt.Errorf("refusing unsafe --out path %q: %w", outPath, err)
	}
	if info, err := os.Lstat(outPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to clobber symlink at %q", outPath)
		}
		if info.IsDir() {
			return fmt.Errorf("--out path %q is a directory", outPath)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular file at --out path %q", outPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (r *adminRunner) runBoardPreviewsFetch(ctx context.Context, a parsedBoardArgs) error {
	var machineID, file string
	threadID := strings.TrimSpace(a.values["--thread"])

	if threadID != "" {
		if len(a.words) > 2 {
			return errors.New("pass either <machine_id> <file> or --thread <id> [--index N], not both")
		}
		if !coreboard.IsValidT3ID(threadID) {
			return fmt.Errorf("invalid thread id %q", threadID)
		}
		idx := 0
		if a.hasVal["--index"] {
			parsed, err := strconv.Atoi(strings.TrimSpace(a.values["--index"]))
			if err != nil || parsed < 0 {
				return fmt.Errorf("invalid --index %q (expected non-negative integer)", a.values["--index"])
			}
			idx = parsed
		}
		snap, err := r.fetchBoardSnapshot(ctx)
		if err != nil {
			return err
		}
		items := collectBoardPreviews(snap, a.values["--machine"], threadID)
		if len(items) == 0 {
			return fmt.Errorf("no previews found for thread %q", threadID)
		}
		if strings.TrimSpace(a.values["--machine"]) == "" {
			mids := make([]string, 0)
			for _, it := range items {
				if !slices.Contains(mids, it.MachineID) {
					mids = append(mids, it.MachineID)
				}
			}
			if len(mids) > 1 {
				slices.Sort(mids)
				return fmt.Errorf("thread %q has previews on multiple machines (%s); pass --machine <name>", threadID, strings.Join(mids, ", "))
			}
		}
		if idx >= len(items) {
			return fmt.Errorf("preview index %d out of range (thread %q has %d preview(s))", idx, threadID, len(items))
		}
		machineID = items[idx].MachineID
		file = items[idx].File
	} else {
		machineID = strings.TrimSpace(a.word(2))
		file = strings.TrimSpace(a.word(3))
		if machineID == "" || file == "" || len(a.words) > 4 {
			return errors.New("usage: mxtp board previews fetch <machine_id> <file> [--out <path>] [--json]")
		}
		if !coreboard.IsValidMachineID(machineID) {
			return fmt.Errorf("invalid machine id %q", machineID)
		}
		if _, _, ok := coreboard.ParsePreviewFilename(file); !ok {
			return fmt.Errorf("invalid preview filename %q", file)
		}
	}

	outPath := a.values["--out"]
	if a.hasVal["--out"] {
		if err := validateSafeOutPath(outPath); err != nil {
			return err
		}
	}

	path := "/api/board/preview/" + url.PathEscape(machineID) + "/" + url.PathEscape(file)
	data, err := r.http.BytesCall(ctx, r.hub, r.token, http.MethodGet, path, "", nil, maxBoardPreviewFetchBytes)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	sumHex := hex.EncodeToString(sum[:])

	if a.hasVal["--out"] {
		if err := validateSafeOutPath(outPath); err != nil {
			return err
		}
		if err := safefs.WriteAtomicPath(outPath, data, 0o600); err != nil {
			return fmt.Errorf("write preview to %q: %w", outPath, err)
		}
		if a.isJSON() {
			return writePrettyJSON(r.stdout, map[string]any{
				"ok":         true,
				"machine_id": machineID,
				"file":       file,
				"out":        outPath,
				"bytes":      len(data),
				"sha256":     sumHex,
			})
		}
		writeFmt(r.stdout, "Saved %s (%d bytes) to %s.\n", file, len(data), outPath)
		return nil
	}

	if a.isJSON() {
		return writePrettyJSON(r.stdout, map[string]any{
			"machine_id": machineID,
			"file":       file,
			"bytes":      len(data),
			"sha256":     sumHex,
			"base64":     base64.StdEncoding.EncodeToString(data),
		})
	}
	_, wErr := r.stdout.Write(data)
	return wErr
}

func (r *adminRunner) runBoardActions(ctx context.Context, a parsedBoardArgs) error {
	path := "/api/admin/board/actions"
	if mRaw := strings.TrimSpace(a.values["--machine"]); mRaw != "" {
		m, err := r.resolveMachineFlag(ctx, mRaw)
		if err != nil {
			return err
		}
		path += "?machine=" + url.QueryEscape(m)
	}
	snap, err := boardAdminJSON[coreboard.ActionsSnapshot](ctx, r, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if snap.Pending == nil {
		snap.Pending = []coreboard.ActionRequest{}
	}
	if snap.Claimed == nil {
		snap.Claimed = []coreboard.ActionRequest{}
	}
	if snap.RecentResults == nil {
		snap.RecentResults = []coreboard.ActionResult{}
	}
	if a.isJSON() {
		return writePrettyJSON(r.stdout, snap)
	}
	if len(snap.Pending) == 0 && len(snap.Claimed) == 0 && len(snap.RecentResults) == 0 {
		writeLine(r.stdout, "No pending, claimed, or recent board actions.")
		return nil
	}
	if len(snap.Pending) > 0 {
		writeFmt(r.stdout, "Pending (%d):\n", len(snap.Pending))
		for _, req := range snap.Pending {
			writeFmt(r.stdout, "  %s  machine=%s  expires=%d\n", req.ID, req.TargetMachineID, req.ExpiresAt)
		}
	}
	if len(snap.Claimed) > 0 {
		writeFmt(r.stdout, "Claimed (%d):\n", len(snap.Claimed))
		for _, req := range snap.Claimed {
			writeFmt(r.stdout, "  %s  machine=%s  expires=%d\n", req.ID, req.TargetMachineID, req.ExpiresAt)
		}
	}
	if len(snap.RecentResults) > 0 {
		writeFmt(r.stdout, "Recent results (%d):\n", len(snap.RecentResults))
		for _, res := range snap.RecentResults {
			status := "ok"
			if !res.OK {
				status = "error"
			}
			writeFmt(r.stdout, "  %s  [%s]  %s\n", res.ID, status, res.Message)
		}
	}
	return nil
}
