package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/agents"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// RunLocalAgentsSync executes `mxtp agents sync` using this machine's paired
// client.toml bearer token, collecting read-only OpenBot workspace state and
// pushing it to Hub `POST /api/agents/sync`.
func RunLocalAgentsSync(ctx context.Context, paths Paths, httpClient *HubHTTPClient, args []string, stdout, stderr io.Writer) error {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}

	var (
		slugFlag      string
		dataDirFlag   string
		workspaceFlag string
		externalFlag  string
		sqlite3Flag   string
		asJSON        bool
	)
	for i := 0; i < len(args); i++ {
		w := args[i]
		nextVal := func(flag string) (string, error) {
			i++
			if i >= len(args) {
				return "", fmt.Errorf("%s requires a value", flag)
			}
			return args[i], nil
		}
		switch {
		case w == "--json":
			asJSON = true
		case w == "-h" || w == "--help" || w == "help":
			writeLine(stdout, "usage: mxtp agents sync [--slug <slug> --data-dir <dir>] [--workspace-dir <dir>] [--external-id <id>] [--json]")
			return nil
		case strings.HasPrefix(w, "--slug="):
			slugFlag = strings.TrimPrefix(w, "--slug=")
		case w == "--slug":
			v, err := nextVal("--slug")
			if err != nil {
				return err
			}
			slugFlag = v
		case strings.HasPrefix(w, "--data-dir="):
			dataDirFlag = strings.TrimPrefix(w, "--data-dir=")
		case w == "--data-dir":
			v, err := nextVal("--data-dir")
			if err != nil {
				return err
			}
			dataDirFlag = v
		case strings.HasPrefix(w, "--workspace-dir="):
			workspaceFlag = strings.TrimPrefix(w, "--workspace-dir=")
		case w == "--workspace-dir":
			v, err := nextVal("--workspace-dir")
			if err != nil {
				return err
			}
			workspaceFlag = v
		case strings.HasPrefix(w, "--external-id="):
			externalFlag = strings.TrimPrefix(w, "--external-id=")
		case w == "--external-id":
			v, err := nextVal("--external-id")
			if err != nil {
				return err
			}
			externalFlag = v
		case strings.HasPrefix(w, "--sqlite3="):
			sqlite3Flag = strings.TrimPrefix(w, "--sqlite3=")
		case w == "--sqlite3":
			v, err := nextVal("--sqlite3")
			if err != nil {
				return err
			}
			sqlite3Flag = v
		case strings.HasPrefix(w, "--"):
			return fmt.Errorf("unknown flag %q for `mxtp agents sync`", w)
		default:
			if slugFlag == "" {
				slugFlag = w
			} else {
				return fmt.Errorf("unexpected argument %q for `mxtp agents sync`", w)
			}
		}
	}

	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}

	var targets []AgentSyncEntry
	switch {
	case dataDirFlag != "":
		if slugFlag == "" {
			return errors.New("give --slug <slug> alongside --data-dir <dir>")
		}
		validSlug, sErr := kernel.NewSlug(strings.TrimSpace(slugFlag))
		if sErr != nil {
			return fmt.Errorf("invalid --slug %q: %w", slugFlag, sErr)
		}
		targets = []AgentSyncEntry{{
			Slug:         string(validSlug),
			Provider:     string(coreagents.ProviderOpenBot),
			DataDir:      dataDirFlag,
			WorkspaceDir: workspaceFlag,
			ExternalID:   externalFlag,
		}}
	case slugFlag != "":
		validSlug, sErr := kernel.NewSlug(strings.TrimSpace(slugFlag))
		if sErr != nil {
			return fmt.Errorf("invalid --slug %q: %w", slugFlag, sErr)
		}
		for _, entry := range cfg.Agents {
			if entry.Slug == string(validSlug) {
				cp := entry
				if workspaceFlag != "" {
					cp.WorkspaceDir = workspaceFlag
				}
				if externalFlag != "" {
					cp.ExternalID = externalFlag
				}
				targets = append(targets, cp)
				break
			}
		}
		if len(targets) == 0 {
			return fmt.Errorf("agent %q is not configured in client.toml; pass --data-dir <dir>", validSlug)
		}
	case len(cfg.Agents) > 0:
		targets = append(targets, cfg.Agents...)
	default:
		return errors.New("usage: mxtp agents sync --slug <slug> --data-dir <dir> (or configure [[agents]] in client.toml)")
	}

	results := make([]AgentSyncResult, 0, len(targets))
	for _, target := range targets {
		res, syncErr := syncOneAgentEntry(ctx, paths.Home, cfg, httpClient, target, sqlite3Flag)
		if syncErr != nil {
			return fmt.Errorf("agent %s: %w", target.Slug, syncErr)
		}
		results = append(results, res)
	}

	if asJSON {
		if len(results) == 1 {
			return writePrettyJSON(stdout, results[0])
		}
		return writePrettyJSON(stdout, map[string]any{"results": results})
	}
	for _, res := range results {
		writeFmt(stdout, "Synced %s: written=%d skipped=%d conflicted=%d removed=%d\n",
			res.Slug, res.Written, res.Skipped, res.Conflicted, res.Removed)
		for _, warn := range res.Warnings {
			writeFmt(stderr, "  warning: %s\n", warn)
		}
	}
	return nil
}

func syncOneAgentEntry(
	ctx context.Context,
	home string,
	cfg Config,
	httpClient *HubHTTPClient,
	entry AgentSyncEntry,
	sqlite3Bin string,
) (AgentSyncResult, error) {
	if entry.Provider != "" && entry.Provider != string(coreagents.ProviderOpenBot) {
		return AgentSyncResult{}, fmt.Errorf("unsupported local collector provider %q (Phase 1 supports openbot)", entry.Provider)
	}
	dataDir, ok := entry.DataDirPath(home)
	if !ok {
		dataDir = entry.DataDir
	}
	wsDir, _ := entry.WorkspaceDirPath(home)
	if wsDir == "" {
		wsDir = entry.WorkspaceDir
	}

	snap, err := agents.CollectOpenBotSnapshot(ctx, agents.OpenBotCollectOptions{
		DataDir:      dataDir,
		WorkspaceDir: wsDir,
		ExternalID:   entry.ExternalID,
		SQLite3Bin:   sqlite3Bin,
	})
	if err != nil {
		return AgentSyncResult{}, err
	}
	return httpClient.SyncAgentWorkspace(ctx, cfg.Hub, cfg.Token, entry.Slug, snap)
}

func runAgentSyncLoop(ctx context.Context, paths Paths) {
	cfg, err := LoadConfig(paths.Config)
	if err != nil || len(cfg.Agents) == 0 {
		return
	}
	httpClient := NewHubHTTPClient()
	nextRun := make(map[string]time.Time, len(cfg.Agents))

	runDue := func(now time.Time) {
		freshCfg, cfgErr := LoadConfig(paths.Config)
		if cfgErr != nil || len(freshCfg.Agents) == 0 {
			return
		}
		ranAny := false
		for _, entry := range freshCfg.Agents {
			if ctx.Err() != nil {
				return
			}
			if due, exists := nextRun[entry.Slug]; exists && now.Before(due) {
				continue
			}
			interval := time.Duration(entry.EffectiveIntervalSecs()) * time.Second
			nextRun[entry.Slug] = now.Add(interval)
			if _, syncErr := syncOneAgentEntry(ctx, paths.Home, freshCfg, httpClient, entry, ""); syncErr != nil {
				_ = syncErr
			}
			ranAny = true
		}
		if ranAny {
			ReleaseIdleMemory()
		}
	}

	runDue(time.Now())

	tickEvery := 30 * time.Second
	for _, entry := range cfg.Agents {
		d := time.Duration(entry.EffectiveIntervalSecs()) * time.Second
		if d < tickEvery {
			tickEvery = d
		}
	}
	if tickEvery < 10*time.Second {
		tickEvery = 10 * time.Second
	}

	ticker := time.NewTicker(tickEvery)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			runDue(now)
		}
	}
}

func (r *adminRunner) runAgents(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		path := "/api/admin/agents"
		if prov := strings.TrimSpace(a.values["--provider"]); prov != "" {
			s, err := safeSeg(prov, "provider")
			if err != nil {
				return err
			}
			path += "?provider=" + url.QueryEscape(s)
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		items, ok := v["workspaces"].([]any)
		if !ok || len(items) == 0 {
			writeLine(r.stdout, "No agent workspaces connected on the hub yet.")
			return nil
		}
		for _, it := range items {
			m, okM := it.(map[string]any)
			if !okM {
				continue
			}
			slug := fmt.Sprintf("%v", m["slug"])
			prov := fmt.Sprintf("%v", m["provider"])
			mode := fmt.Sprintf("%v", m["mode"])
			files := fmt.Sprintf("%v", m["file_count"])
			writeFmt(r.stdout, "%s  (%s, %s, %s files)\n", slug, prov, mode, files)
		}
		return nil

	case "show":
		slugRaw := a.word(1)
		if slugRaw == "" {
			slugRaw = a.values["--slug"]
		}
		slug, err := safeSeg(slugRaw, "agent workspace")
		if err != nil {
			return err
		}
		reqPath := "/api/admin/agents/" + slug
		if f := strings.TrimSpace(a.values["--file"]); f != "" {
			fs, fErr := safePath(f, "file")
			if fErr != nil {
				return fErr
			}
			reqPath += "?file=" + url.QueryEscape(fs)
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", reqPath, nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		if content, ok := v["content"].(string); ok {
			writeLine(r.stdout, strings.TrimRight(content, "\n"))
			return nil
		}
		return writePrettyJSON(r.stdout, v)

	case "connect":
		slugRaw := a.word(1)
		if slugRaw == "" {
			slugRaw = a.values["--slug"]
		}
		validSlug, err := kernel.NewSlug(strings.TrimSpace(slugRaw))
		if err != nil {
			return errors.New("usage: mxtp agents connect <slug> --provider <openbot|grokbot|muse> [--display-name NAME] [--machine M] [--endpoint URL] [--secret-key KEY] [--external-id ID] [--model M] [--provider-name P] [--poll-interval N] [--allow-tailnet]")
		}
		provider := strings.TrimSpace(a.values["--provider"])
		if provider == "" {
			provider = string(coreagents.ProviderOpenBot)
		}
		body := map[string]any{
			"slug":     string(validSlug),
			"provider": provider,
			"mode":     defaultOrValue(a.values["--mode"], string(coreagents.SyncModeBackup)),
		}
		if v := strings.TrimSpace(a.values["--display-name"]); v != "" {
			body["display_name"] = v
		}
		if v := strings.TrimSpace(a.values["--machine"]); v != "" {
			body["machine"] = v
		}
		if v := strings.TrimSpace(a.values["--endpoint"]); v != "" {
			body["endpoint"] = v
		}
		if v := strings.TrimSpace(a.values["--secret-key"]); v != "" {
			body["secret_key"] = v
		}
		if v := strings.TrimSpace(a.values["--external-id"]); v != "" {
			body["external_id"] = v
		}
		if v := strings.TrimSpace(a.values["--model"]); v != "" {
			body["model"] = v
		}
		if v := strings.TrimSpace(a.values["--provider-name"]); v != "" {
			body["provider_name"] = v
		}
		if v := strings.TrimSpace(a.values["--poll-interval"]); v != "" {
			n, pErr := strconv.ParseUint(v, 10, 32)
			if pErr != nil {
				return errors.New("--poll-interval expects a positive integer in seconds")
			}
			body["poll_interval_secs"] = uint32(n)
		}
		if a.flags["--allow-tailnet"] {
			body["allow_tailnet"] = true
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/agents", body)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Connected agent workspace "+string(validSlug)+".")

	case "remove", "delete":
		slugRaw := a.word(1)
		if slugRaw == "" {
			slugRaw = a.values["--slug"]
		}
		slug, err := safeSeg(slugRaw, "agent workspace")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "DELETE", "/api/admin/agents/"+slug, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Removed agent workspace "+slug+".")

	case "sync":
		return errors.New("run `mxtp agents sync --slug <slug> --data-dir <dir>` on the paired machine")

	default:
		return fmt.Errorf("unknown command: mxtp agents %s", verb)
	}
}
