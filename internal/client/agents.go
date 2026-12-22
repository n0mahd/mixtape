package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/agents"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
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
		providerFlag  string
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
			writeLine(stdout, "usage: mxtp agents sync [--slug <slug> --data-dir <dir>] [--provider <openbot|grokbot|muse>] [--workspace-dir <dir>] [--external-id <id>] [--json]")
			return nil
		case strings.HasPrefix(w, "--slug="):
			slugFlag = strings.TrimPrefix(w, "--slug=")
		case w == "--slug":
			v, err := nextVal("--slug")
			if err != nil {
				return err
			}
			slugFlag = v
		case strings.HasPrefix(w, "--provider="):
			providerFlag = strings.TrimPrefix(w, "--provider=")
		case w == "--provider":
			v, err := nextVal("--provider")
			if err != nil {
				return err
			}
			providerFlag = v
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
		prov := coreagents.ProviderOpenBot
		if strings.TrimSpace(providerFlag) != "" {
			parsedProv, pErr := coreagents.ParseProviderKind(providerFlag)
			if pErr != nil {
				return fmt.Errorf("invalid --provider %q: %w", providerFlag, pErr)
			}
			prov = parsedProv
		}
		targets = []AgentSyncEntry{{
			Slug:         string(validSlug),
			Provider:     prov.ID(),
			DataDir:      dataDirFlag,
			WorkspaceDir: workspaceFlag,
			ExternalID:   externalFlag,
		}}
	case slugFlag != "":
		validSlug, sErr := kernel.NewSlug(strings.TrimSpace(slugFlag))
		if sErr != nil {
			return fmt.Errorf("invalid --slug %q: %w", slugFlag, sErr)
		}
		allEntries := mergeAgentSyncEntries(cfg.Agents, discoverSyncedAgentEntries(paths, cfg))
		for _, entry := range allEntries {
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
			return fmt.Errorf("agent %q is not configured in client.toml or auto-discovered for this machine; pass --data-dir <dir>", validSlug)
		}
	default:
		allEntries := mergeAgentSyncEntries(cfg.Agents, discoverSyncedAgentEntries(paths, cfg))
		if len(allEntries) == 0 {
			return errors.New("usage: mxtp agents sync --slug <slug> --data-dir <dir> (or connect an OpenBot workspace for this machine on the hub / configure [[agents]] in client.toml)")
		}
		targets = append(targets, allEntries...)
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
	prov := coreagents.ProviderOpenBot
	if strings.TrimSpace(entry.Provider) != "" {
		parsed, err := coreagents.ParseProviderKind(entry.Provider)
		if err != nil {
			return AgentSyncResult{}, fmt.Errorf("unsupported local collector provider %q: %w", entry.Provider, err)
		}
		prov = parsed
	}
	dataDir, ok := entry.DataDirPath(home)
	if !ok {
		dataDir = entry.DataDir
	}
	wsDir, _ := entry.WorkspaceDirPath(home)
	if wsDir == "" {
		wsDir = entry.WorkspaceDir
	}

	var (
		snap coreagents.RemoteSnapshot
		err  error
	)
	switch prov {
	case coreagents.ProviderOpenBot:
		snap, err = agents.CollectOpenBotSnapshot(ctx, agents.OpenBotCollectOptions{
			DataDir:      dataDir,
			WorkspaceDir: wsDir,
			ExternalID:   entry.ExternalID,
			SQLite3Bin:   sqlite3Bin,
		})
	case coreagents.ProviderGrokBot:
		snap, err = agents.CollectGrokBotSnapshot(ctx, agents.GrokBotCollectOptions{
			DataDir: dataDir,
			Machine: cfg.Machine,
		})
	case coreagents.ProviderMuse:
		shareDir := wsDir
		if shareDir == "" {
			shareDir = discoverLocalMuseShareSkillsDir(home)
		}
		snap, err = agents.CollectMuseSnapshot(ctx, agents.MuseCollectOptions{
			DataDir:       dataDir,
			ShareSkillDir: shareDir,
			Machine:       cfg.Machine,
		})
	}
	if err != nil {
		return AgentSyncResult{}, err
	}
	return httpClient.SyncAgentWorkspace(ctx, cfg.Hub, cfg.Token, entry.Slug, snap)
}

// BuildDiscoveredAgents probes local OpenBot, Grok Build, and Muse default
// directories (symlink-refused, cheap, bounded, and sanitized) for inclusion
// in heartbeat reports. Missing, busy, or unreadable local directories are
// ignored so discovery never fails a sync pass.
func BuildDiscoveredAgents(home string, cfg Config) []coreagents.DiscoveredAgent {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var discovered []coreagents.DiscoveredAgent
	appendWithMachine := func(items []coreagents.DiscoveredAgent) {
		for _, item := range items {
			if item.Machine == "" && cfg.Machine != "" {
				item.Machine = cfg.Machine
			}
			// Clear per-pass detection timestamp on heartbeat reports (matching
			// CookieDomainsDiscovered; Report.At carries the heartbeat timestamp)
			// so Hub sameClientReport dedup and the 60s disk-write throttle hold.
			item.DetectedAt = 0
			discovered = append(discovered, item)
		}
	}

	if obDir := discoverLocalOpenBotDataDir(home); obDir != "" {
		if items, err := agents.DiscoverOpenBotAgents(ctx, agents.OpenBotCollectOptions{
			DataDir: obDir,
			Timeout: 2 * time.Second,
		}); err == nil {
			appendWithMachine(items)
		}
	}

	if grokDir := discoverLocalGrokBotDataDir(home); grokDir != "" {
		if items, err := agents.DiscoverGrokBotAgents(ctx, agents.GrokBotCollectOptions{
			DataDir: grokDir,
			Machine: cfg.Machine,
		}); err == nil {
			appendWithMachine(items)
		}
	}

	if museDir := discoverLocalMuseDataDir(home); museDir != "" {
		if items, err := agents.DiscoverMuseAgents(ctx, agents.MuseCollectOptions{
			DataDir:       museDir,
			ShareSkillDir: discoverLocalMuseShareSkillsDir(home),
			Machine:       cfg.Machine,
		}); err == nil {
			appendWithMachine(items)
		}
	}

	return coreagents.SanitizeDiscoveredAgents(discovered)
}

// discoverSyncedAgentEntries inspects the local synced Knowledge mirror for
// Hub-connected OpenBot, GrokBot, and Muse workspaces assigned to this machine,
// returning synthesized backup entries for any slug not explicitly overridden
// in cfg.Agents.
func discoverSyncedAgentEntries(paths Paths, cfg Config) []AgentSyncEntry {
	knowledgeDir := filepath.Join(paths.Sources, "knowledge")
	if !store.IsRealDir(filepath.Join(knowledgeDir, coreagents.WorkspacesDir)) {
		return nil
	}
	machine := strings.TrimSpace(cfg.Machine)
	if machine == "" {
		return nil
	}
	workspaces, _ := store.LoadWorkspaces(knowledgeDir)
	if len(workspaces) == 0 {
		return nil
	}

	explicit := make(map[string]struct{}, len(cfg.Agents))
	for _, entry := range cfg.Agents {
		explicit[entry.Slug] = struct{}{}
	}

	var (
		discovered     []AgentSyncEntry
		openbotChecked bool
		openbotDir     string
		grokChecked    bool
		grokDir        string
		museChecked    bool
		museDir        string
	)
	for _, ws := range workspaces {
		slug := string(ws.Config.Slug)
		if _, exists := explicit[slug]; exists {
			continue
		}
		if ws.Config.Mode != "" && ws.Config.Mode != coreagents.SyncModeBackup {
			continue
		}
		wsMachine := strings.TrimSpace(ws.Config.Machine)
		if wsMachine == "" || !strings.EqualFold(wsMachine, machine) {
			continue
		}

		var dataDir string
		switch ws.Config.Provider {
		case coreagents.ProviderOpenBot:
			if !openbotChecked {
				openbotDir = discoverLocalOpenBotDataDir(paths.Home)
				openbotChecked = true
			}
			dataDir = openbotDir
		case coreagents.ProviderGrokBot:
			if !grokChecked {
				grokDir = discoverLocalGrokBotDataDir(paths.Home)
				grokChecked = true
			}
			dataDir = grokDir
		case coreagents.ProviderMuse:
			if !museChecked {
				museDir = discoverLocalMuseDataDir(paths.Home)
				museChecked = true
			}
			dataDir = museDir
		default:
			continue
		}
		if dataDir == "" {
			continue
		}
		discovered = append(discovered, AgentSyncEntry{
			Slug:         slug,
			Provider:     ws.Config.Provider.ID(),
			DataDir:      dataDir,
			ExternalID:   ws.Config.ExternalID,
			IntervalSecs: ws.Config.EffectivePollIntervalSecs(),
		})
	}
	return discovered
}

// discoverLocalGrokBotDataDir probes ~/.grok, refusing symlinks along every ancestor.
func discoverLocalGrokBotDataDir(home string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	cand := filepath.Join(home, ".grok")
	root, err := safefs.OpenRootNoSymlinkAncestors(cand)
	if err != nil {
		return ""
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	return cand
}

// discoverLocalMuseDataDir probes standard Muse config directories in priority
// order, refusing symlinks along every ancestor.
func discoverLocalMuseDataDir(home string) string {
	var candidates []string
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		candidates = append(candidates, filepath.Join(xdg, "muse"))
	}
	if strings.TrimSpace(home) != "" {
		candidates = append(candidates, filepath.Join(home, ".config", "muse"))
	}
	for _, cand := range candidates {
		root, err := safefs.OpenRootNoSymlinkAncestors(cand)
		if err != nil {
			continue
		}
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
		return cand
	}
	return ""
}

// discoverLocalMuseShareSkillsDir probes optional ~/.local/share/muse/skills
// (or $XDG_DATA_HOME/muse/skills), refusing symlinks along every ancestor.
func discoverLocalMuseShareSkillsDir(home string) string {
	var candidates []string
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		candidates = append(candidates, filepath.Join(xdg, "muse", "skills"))
	}
	if strings.TrimSpace(home) != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "share", "muse", "skills"))
	}
	for _, cand := range candidates {
		root, err := safefs.OpenRootNoSymlinkAncestors(cand)
		if err != nil {
			continue
		}
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
		return cand
	}
	return ""
}

// discoverLocalOpenBotDataDir probes standard OpenBot data directories in
// priority order, refusing symlinks along every ancestor and on openbot.db.
func discoverLocalOpenBotDataDir(home string) string {
	var candidates []string
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		candidates = append(candidates, filepath.Join(xdg, "OpenBot"))
	}
	if strings.TrimSpace(home) != "" {
		candidates = append(candidates,
			filepath.Join(home, ".config", "OpenBot"),
			filepath.Join(home, "Library", "Application Support", "OpenBot"),
			filepath.Join(home, ".openbot"),
		)
	}
	for _, cand := range candidates {
		if hasRegularOpenBotDB(cand) {
			return cand
		}
	}
	return ""
}

func hasRegularOpenBotDB(dir string) bool {
	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return false
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	info, err := root.Lstat("openbot.db")
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular()
}

// mergeAgentSyncEntries combines explicit client.toml [[agents]] entries
// (preserving their order and precedence) with auto-discovered entries sorted
// deterministically by slug.
func mergeAgentSyncEntries(explicit, discovered []AgentSyncEntry) []AgentSyncEntry {
	if len(explicit) == 0 && len(discovered) == 0 {
		return nil
	}
	out := make([]AgentSyncEntry, 0, len(explicit)+len(discovered))
	seen := make(map[string]struct{}, len(explicit)+len(discovered))
	for _, e := range explicit {
		out = append(out, e)
		seen[e.Slug] = struct{}{}
	}
	var extra []AgentSyncEntry
	for _, d := range discovered {
		if _, exists := seen[d.Slug]; exists {
			continue
		}
		seen[d.Slug] = struct{}{}
		extra = append(extra, d)
	}
	slices.SortFunc(extra, func(a, b AgentSyncEntry) int {
		return cmp.Compare(a.Slug, b.Slug)
	})
	return append(out, extra...)
}

func runAgentSyncLoop(ctx context.Context, paths Paths) {
	tickEvery := 30 * time.Second
	if cfg, err := LoadConfig(paths.Config); err == nil {
		entries := mergeAgentSyncEntries(cfg.Agents, discoverSyncedAgentEntries(paths, cfg))
		for _, entry := range entries {
			d := time.Duration(entry.EffectiveIntervalSecs()) * time.Second
			if d < tickEvery {
				tickEvery = d
			}
		}
	}
	if tickEvery < 10*time.Second {
		tickEvery = 10 * time.Second
	}
	runAgentSyncLoopWith(ctx, paths, NewHubHTTPClient(), tickEvery)
}

func runAgentSyncLoopWith(ctx context.Context, paths Paths, httpClient *HubHTTPClient, tickEvery time.Duration) {
	if httpClient == nil {
		httpClient = NewHubHTTPClient()
	}
	if tickEvery <= 0 {
		tickEvery = 30 * time.Second
	}
	nextRun := make(map[string]time.Time)

	runDue := func(now time.Time) {
		freshCfg, cfgErr := LoadConfig(paths.Config)
		if cfgErr != nil {
			return
		}
		entries := mergeAgentSyncEntries(freshCfg.Agents, discoverSyncedAgentEntries(paths, freshCfg))
		if len(entries) == 0 {
			clear(nextRun)
			return
		}
		active := make(map[string]struct{}, len(entries))
		for _, entry := range entries {
			active[entry.Slug] = struct{}{}
		}
		for slug := range nextRun {
			if _, ok := active[slug]; !ok {
				delete(nextRun, slug)
			}
		}
		ranAny := false
		for _, entry := range entries {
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
