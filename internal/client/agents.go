package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/agents"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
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
		res, syncErr := syncOneAgentEntryWithPaths(ctx, paths, cfg, httpClient, target, sqlite3Flag)
		if syncErr != nil {
			return fmt.Errorf("agent %s: %w", target.Slug, syncErr)
		}
		results = append(results, res)
	}

	var pushSlugFilter string
	if slugFlag != "" {
		if validSlug, sErr := kernel.NewSlug(strings.TrimSpace(slugFlag)); sErr == nil {
			pushSlugFilter = string(validSlug)
		}
	}
	pushedApplied, pushErr := runPendingAgentPushes(ctx, paths, cfg, httpClient, pushSlugFilter)
	if pushErr != nil {
		return fmt.Errorf("agent pending pushes: %w", pushErr)
	}
	skillsSynced, skillSyncErr := syncAgentNativeSkills(ctx, paths, cfg, pushSlugFilter, sqlite3Flag)
	if skillSyncErr != nil {
		return fmt.Errorf("agent native skills sync: %w", skillSyncErr)
	}

	if asJSON {
		if len(results) == 1 && pushedApplied == 0 && skillsSynced == 0 {
			return writePrettyJSON(stdout, results[0])
		}
		if len(results) == 1 {
			outMap := map[string]any{
				"result":         results[0],
				"pushes_applied": pushedApplied,
			}
			if skillsSynced > 0 {
				outMap["skills_synced"] = skillsSynced
			}
			return writePrettyJSON(stdout, outMap)
		}
		outMap := map[string]any{
			"results":        results,
			"pushes_applied": pushedApplied,
		}
		if skillsSynced > 0 {
			outMap["skills_synced"] = skillsSynced
		}
		return writePrettyJSON(stdout, outMap)
	}
	for _, res := range results {
		writeFmt(stdout, "Synced %s: written=%d skipped=%d conflicted=%d removed=%d\n",
			res.Slug, res.Written, res.Skipped, res.Conflicted, res.Removed)
		for _, warn := range res.Warnings {
			writeFmt(stderr, "  warning: %s\n", warn)
		}
	}
	if pushedApplied > 0 {
		writeFmt(stdout, "Applied %d queued two-way agent push(es).\n", pushedApplied)
	}
	if skillsSynced > 0 {
		writeFmt(stdout, "Synced %d native agent skill change(s).\n", skillsSynced)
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
	return syncOneAgentEntryWithPaths(ctx, Paths{Home: home}, cfg, httpClient, entry, sqlite3Bin)
}

func syncOneAgentEntryWithPaths(
	ctx context.Context,
	paths Paths,
	cfg Config,
	httpClient *HubHTTPClient,
	entry AgentSyncEntry,
	sqlite3Bin string,
) (AgentSyncResult, error) {
	home := paths.Home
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
		extID := entry.ExternalID
		displayName := ""
		if validSlug, sErr := kernel.NewSlug(strings.TrimSpace(entry.Slug)); sErr == nil {
			if wsCfg, present, wsErr := loadSyncedWorkspaceConfig(paths, validSlug); wsErr == nil && present {
				displayName = wsCfg.DisplayName
				if extID == "" {
					extID = wsCfg.ExternalID
				}
			}
		}
		snap, err = agents.CollectOpenBotSnapshot(ctx, agents.OpenBotCollectOptions{
			DataDir:      dataDir,
			WorkspaceDir: wsDir,
			ExternalID:   extID,
			DisplayName:  displayName,
			Slug:         entry.Slug,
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
	case coreagents.ProviderDot:
		return AgentSyncResult{}, errors.New("dot workspaces sync via MCP (backup_agent_workspace) and cannot be pulled by the local collector")
	}
	if err != nil {
		return AgentSyncResult{}, err
	}
	return httpClient.SyncAgentWorkspace(ctx, cfg.Hub, cfg.Token, entry.Slug, snap)
}

type openBotFileStamp struct {
	exists  bool
	size    int64
	modNano int64
}

type openBotDiscoveryStamp struct {
	dir             string
	db              openBotFileStamp
	wal             openBotFileStamp
	workspaceDir    openBotFileStamp
	agentsSkillsDir openBotFileStamp
	claudeSkillsDir openBotFileStamp
}

type openBotDiscoveryCacheEntry struct {
	stamp openBotDiscoveryStamp
	items []coreagents.DiscoveredAgent
}

var (
	openBotDiscoveryCacheMu sync.Mutex
	openBotDiscoveryCache   *openBotDiscoveryCacheEntry
	// discoverOpenBotAgentsFn is overridden only in unit tests to verify stamp cache hits.
	discoverOpenBotAgentsFn = agents.DiscoverOpenBotAgents
)

func readOpenBotDiscoveryStamp(obDir string) (openBotDiscoveryStamp, bool) {
	cleanDir := filepath.Clean(obDir)
	statRegular := func(path string) (openBotFileStamp, bool) {
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return openBotFileStamp{}, true
			}
			return openBotFileStamp{}, false
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return openBotFileStamp{}, false
		}
		return openBotFileStamp{
			exists:  true,
			size:    info.Size(),
			modNano: info.ModTime().UnixNano(),
		}, true
	}
	statDir := func(path string) (openBotFileStamp, bool) {
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return openBotFileStamp{}, true
			}
			return openBotFileStamp{}, false
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return openBotFileStamp{}, false
		}
		return openBotFileStamp{
			exists:  true,
			modNano: info.ModTime().UnixNano(),
		}, true
	}

	dbStamp, dbOK := statRegular(filepath.Join(cleanDir, "openbot.db"))
	if !dbOK || !dbStamp.exists {
		return openBotDiscoveryStamp{}, false
	}
	walStamp, walOK := statRegular(filepath.Join(cleanDir, "openbot.db-wal"))
	if !walOK {
		return openBotDiscoveryStamp{}, false
	}

	wsCandidate := filepath.Join(cleanDir, "workspace")
	wsStamp, wsOK := statDir(wsCandidate)
	if !wsOK {
		return openBotDiscoveryStamp{}, false
	}
	wsDir := cleanDir
	if wsStamp.exists {
		wsDir = wsCandidate
	}
	agentsSkillsStamp, agentsOK := statDir(filepath.Join(wsDir, ".agents", "skills"))
	if !agentsOK {
		return openBotDiscoveryStamp{}, false
	}
	claudeSkillsStamp, claudeOK := statDir(filepath.Join(wsDir, ".claude", "skills"))
	if !claudeOK {
		return openBotDiscoveryStamp{}, false
	}

	return openBotDiscoveryStamp{
		dir:             cleanDir,
		db:              dbStamp,
		wal:             walStamp,
		workspaceDir:    wsStamp,
		agentsSkillsDir: agentsSkillsStamp,
		claudeSkillsDir: claudeSkillsStamp,
	}, true
}

func discoverOpenBotAgentsCached(ctx context.Context, obDir string) ([]coreagents.DiscoveredAgent, error) {
	stamp, stampOK := readOpenBotDiscoveryStamp(obDir)
	if stampOK {
		openBotDiscoveryCacheMu.Lock()
		if openBotDiscoveryCache != nil && openBotDiscoveryCache.stamp == stamp {
			cached := slices.Clone(openBotDiscoveryCache.items)
			openBotDiscoveryCacheMu.Unlock()
			return cached, nil
		}
		openBotDiscoveryCacheMu.Unlock()
	}

	items, err := discoverOpenBotAgentsFn(ctx, agents.OpenBotCollectOptions{
		DataDir: obDir,
		Timeout: 2 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	if stampOK {
		if stampAfter, afterOK := readOpenBotDiscoveryStamp(obDir); afterOK && stampAfter == stamp {
			openBotDiscoveryCacheMu.Lock()
			openBotDiscoveryCache = &openBotDiscoveryCacheEntry{
				stamp: stamp,
				items: slices.Clone(items),
			}
			openBotDiscoveryCacheMu.Unlock()
		}
	}
	return items, nil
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
		if items, err := discoverOpenBotAgentsCached(ctx, obDir); err == nil {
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
// returning synthesized pull entries (for both backup and two-way workspaces;
// push remains disabled until Slice 4's push worker) for any slug not
// explicitly overridden in cfg.Agents.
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
		if ws.Config.Paused {
			continue
		}
		if ws.Config.Mode != "" && ws.Config.Mode != coreagents.SyncModeBackup && ws.Config.Mode != coreagents.SyncModeTwoWay {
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
		case coreagents.ProviderDot:
			// Dot is cloud-coordinated via MCP push (CanPull: false); never poll locally.
			continue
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
	addAbs := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir != "" && filepath.IsAbs(dir) {
			candidates = append(candidates, dir)
		}
	}

	// 1. Explicit OpenBot environment overrides (absolute paths only).
	addAbs(os.Getenv("OPENBOT_DATA_DIR"))
	addAbs(os.Getenv("OPENBOT_HOME"))

	// 2. XDG config directories.
	if xdgCfg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdgCfg != "" && filepath.IsAbs(xdgCfg) {
		candidates = append(candidates,
			filepath.Join(xdgCfg, "OpenBot"),
			filepath.Join(xdgCfg, "openbot"),
		)
	}

	// 3. XDG data directories.
	if xdgData := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdgData != "" && filepath.IsAbs(xdgData) {
		candidates = append(candidates,
			filepath.Join(xdgData, "OpenBot"),
			filepath.Join(xdgData, "openbot"),
		)
	}

	// 4. Home-relative standard locations (never bare $HOME).
	if strings.TrimSpace(home) != "" {
		candidates = append(candidates,
			filepath.Join(home, ".config", "OpenBot"),
			filepath.Join(home, ".config", "openbot"),
			filepath.Join(home, "Library", "Application Support", "OpenBot"),
			filepath.Join(home, ".local", "share", "OpenBot"),
			filepath.Join(home, ".local", "share", "openbot"),
			filepath.Join(home, ".openbot"),
		)
	}

	seen := make(map[string]struct{}, len(candidates))
	for _, cand := range candidates {
		clean := filepath.Clean(cand)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		if hasRegularOpenBotDB(clean) {
			return clean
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

// hasOptInPushEntries reports whether client.toml explicitly enables
// allow_push = true on at least one [[agents]] entry. Auto-discovered
// entries are never eligible for push.
func hasOptInPushEntries(entries []AgentSyncEntry) bool {
	for _, e := range entries {
		if strings.EqualFold(strings.TrimSpace(e.Provider), coreagents.ProviderDot.ID()) {
			continue
		}
		if e.AllowPush {
			return true
		}
	}
	return false
}

// runPendingAgentPushes polls GET /api/agents/pending-pushes ONLY when at least
// one explicit [[agents]] entry in client.toml has AllowPush == true, enforces
// dual consent + secret/symlink/provider guards, applies GrokBot/Muse local
// pushes with replaced/ backups, and ACKs every processed push.
func runPendingAgentPushes(
	ctx context.Context,
	paths Paths,
	cfg Config,
	httpClient *HubHTTPClient,
	slugFilter string,
) (int, error) {
	if !hasOptInPushEntries(cfg.Agents) {
		return 0, nil
	}
	if slugFilter != "" {
		found := false
		for _, e := range cfg.Agents {
			if e.Slug == slugFilter && e.AllowPush {
				found = true
				break
			}
		}
		if !found {
			return 0, nil
		}
	}
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}

	pushes, err := httpClient.FetchPendingAgentPushes(ctx, cfg.Hub, cfg.Token)
	if err != nil {
		return 0, err
	}
	applied := 0
	for _, push := range pushes {
		if ctx.Err() != nil {
			return applied, ctx.Err()
		}
		if slugFilter != "" && strings.TrimSpace(push.Slug) != slugFilter {
			continue
		}
		if applyOnePendingAgentPush(ctx, paths, cfg, httpClient, push) {
			applied++
		}
	}
	return applied, nil
}

func applyOnePendingAgentPush(
	ctx context.Context,
	paths Paths,
	cfg Config,
	httpClient *HubHTTPClient,
	push PendingAgentPushItem,
) bool {
	ackFailure := func(reason string) bool {
		if strings.TrimSpace(push.PushID) == "" {
			return false
		}
		if ackErr := httpClient.AckAgentPush(ctx, cfg.Hub, cfg.Token, push.PushID, false, reason, nil); ackErr != nil {
			_ = ackErr
		}
		return false
	}

	slug, slugErr := kernel.NewSlug(strings.TrimSpace(push.Slug))
	if slugErr != nil {
		return ackFailure("refused push: invalid workspace slug")
	}

	// Dual consent (1/2): explicit client.toml [[agents]] entry with allow_push = true.
	var (
		entry      AgentSyncEntry
		foundEntry bool
	)
	for _, candidate := range cfg.Agents {
		if candidate.Slug == string(slug) {
			entry = candidate
			foundEntry = true
			break
		}
	}
	if !foundEntry || !entry.AllowPush {
		return ackFailure("refused push: local client.toml does not enable allow_push for this workspace")
	}

	// Validate provider match across client.toml entry and push payload.
	entryProv := coreagents.ProviderOpenBot
	if strings.TrimSpace(entry.Provider) != "" {
		parsed, pErr := coreagents.ParseProviderKind(entry.Provider)
		if pErr != nil {
			return ackFailure("refused push: unsupported local agent provider")
		}
		entryProv = parsed
	}
	if push.Provider != entryProv || !push.Provider.Valid() {
		return ackFailure("refused push: local provider does not match push target")
	}

	// Dual consent (2/2): local synced Knowledge workspaces/<slug>/workspace.toml must be present and have mode = "two-way".
	wsCfg, wsPresent, wsErr := loadSyncedWorkspaceConfig(paths, slug)
	if wsErr != nil {
		return ackFailure(sanitizeLocalPushAckError(wsErr))
	}
	if !wsPresent {
		return ackFailure("refused push: synced workspace.toml is missing locally; sync first")
	}
	if wsCfg.Mode != coreagents.SyncModeTwoWay {
		return ackFailure("refused push: synced workspace is in backup mode, not two-way sync")
	}
	if wsCfg.Provider != push.Provider {
		return ackFailure("refused push: synced workspace provider does not match push target")
	}

	// Independent secret + path + OpenBot allowlist validation across every file BEFORE touching disk.
	if len(push.Files) == 0 {
		if ackErr := httpClient.AckAgentPush(ctx, cfg.Hub, cfg.Token, push.PushID, true, "", nil); ackErr != nil {
			return false
		}
		return true
	}
	for _, rf := range push.Files {
		if vErr := rf.Validate(); vErr != nil {
			return ackFailure("refused push: invalid file payload")
		}
		if pErr := coreagents.ValidateIndexedMarkdownPath(rf.RelPath); pErr != nil {
			return ackFailure("refused push: invalid target file path")
		}
		if push.Provider == coreagents.ProviderOpenBot && rf.RelPath != coreagents.InstructionsFile {
			return ackFailure("refused push: local OpenBot push only permits INSTRUCTIONS.md; memory, routines, channels, mcp-servers, and openbot.db are read-only backup")
		}
		if _, hasSecret := secret.FirstLine(rf.Content); hasSecret {
			return ackFailure("refused push: secret-shaped content detected before write")
		}
	}

	dataDir, ok := entry.DataDirPath(paths.Home)
	wsDir, _ := entry.WorkspaceDirPath(paths.Home)
	if !ok && (push.Provider != coreagents.ProviderOpenBot || wsDir == "") {
		return ackFailure("refused push: local agent directory is unavailable")
	}
	backupBase := paths.Replaced
	if strings.TrimSpace(backupBase) == "" && strings.TrimSpace(paths.State) != "" {
		backupBase = filepath.Join(filepath.Dir(paths.State), "replaced")
	}
	backupDir := ""
	if strings.TrimSpace(backupBase) != "" {
		backupDir = filepath.Join(backupBase, "agents", string(slug))
	}

	var applyErr error
	switch push.Provider {
	case coreagents.ProviderGrokBot:
		prov := &agents.GrokBotLocalProvider{
			DataDir:   dataDir,
			BackupDir: backupDir,
			Machine:   cfg.Machine,
		}
		applyErr = prov.Push(ctx, wsCfg, nil, push.Files)
	case coreagents.ProviderMuse:
		shareDir := wsDir
		if shareDir == "" {
			shareDir = discoverLocalMuseShareSkillsDir(paths.Home)
		}
		prov := &agents.MuseLocalProvider{
			DataDir:       dataDir,
			ShareSkillDir: shareDir,
			BackupDir:     backupDir,
			Machine:       cfg.Machine,
		}
		applyErr = prov.Push(ctx, wsCfg, nil, push.Files)
	case coreagents.ProviderOpenBot:
		if strings.TrimSpace(wsCfg.ExternalID) == "" && strings.TrimSpace(entry.ExternalID) != "" {
			wsCfg.ExternalID = strings.TrimSpace(entry.ExternalID)
		}
		prov := &agents.OpenBotProvider{
			DataDir:      dataDir,
			WorkspaceDir: wsDir,
			BackupDir:    backupDir,
		}
		applyErr = prov.Push(ctx, wsCfg, nil, push.Files)
	case coreagents.ProviderDot:
		return ackFailure("refused push: dot workspaces use MCP push backups and do not support local push")
	default:
		return ackFailure("refused push: unsupported local push provider")
	}
	if applyErr != nil {
		return ackFailure(sanitizeLocalPushAckError(applyErr))
	}

	appliedEntries := make([]AgentPushAckEntry, 0, len(push.Files))
	for _, rf := range push.Files {
		appliedEntries = append(appliedEntries, AgentPushAckEntry{
			RelPath:   rf.RelPath,
			SHA256:    rf.EffectiveSHA256(),
			RemoteRev: rf.RemoteRev,
		})
	}
	if ackErr := httpClient.AckAgentPush(ctx, cfg.Hub, cfg.Token, push.PushID, true, "", appliedEntries); ackErr != nil {
		return false
	}
	return true
}

// loadSyncedWorkspaceConfig inspects <sources>/knowledge/workspaces/<slug>/workspace.toml
// with strict symlink refusal. Returns (cfg, true, nil) when present, (zero, false, nil)
// when the synced mirror or workspace.toml does not exist yet, or an error on symlink/parse failure.
func loadSyncedWorkspaceConfig(paths Paths, slug kernel.Slug) (coreagents.WorkspaceConfig, bool, error) {
	if strings.TrimSpace(paths.Sources) == "" {
		return coreagents.WorkspaceConfig{}, false, nil
	}
	wsDir := filepath.Join(paths.Sources, "knowledge", coreagents.WorkspacesDir, string(slug))
	root, err := safefs.OpenRootNoSymlinkAncestors(wsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return coreagents.WorkspaceConfig{}, false, nil
		}
		return coreagents.WorkspaceConfig{}, false, err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	raw, readErr := root.ReadFileCapped(coreagents.WorkspaceConfigFile, coreagents.MaxConfigBytes)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return coreagents.WorkspaceConfig{}, false, nil
		}
		return coreagents.WorkspaceConfig{}, false, readErr
	}
	cfg, parseErr := coreagents.ParseWorkspaceConfig(slug, string(raw))
	if parseErr != nil {
		return coreagents.WorkspaceConfig{}, true, parseErr
	}
	return cfg, true, nil
}

// buildSyncedLocalSkillCatalog builds a map of validated skill slug -> local
// synced source directory from Mixtape's local synced knowledge/skills/ and
// public-skills/ mirrors (knowledge takes precedence on collision, matching ReadDesired).
func buildSyncedLocalSkillCatalog(paths Paths) map[kernel.Slug]string {
	if strings.TrimSpace(paths.Sources) == "" {
		return nil
	}
	var (
		problems []string
		typed    []catalog.ReportedProblem
	)
	out := make(map[kernel.Slug]string)

	knowledgeDir := filepath.Join(paths.Sources, "knowledge")
	if store.IsRealDir(filepath.Join(knowledgeDir, "skills")) {
		for name, dir := range skillsIn(filepath.Join(knowledgeDir, "skills"), knowledgeDir, &problems, &typed) {
			if sk, err := kernel.NewSlug(name); err == nil {
				out[sk] = dir
			}
		}
	}
	publicDir := filepath.Join(paths.Sources, "public-skills")
	if store.IsRealDir(publicDir) {
		for name, dir := range skillsIn(publicDir, publicDir, &problems, &typed) {
			if sk, err := kernel.NewSlug(name); err == nil {
				if _, exists := out[sk]; !exists {
					out[sk] = dir
				}
			}
		}
	}
	return out
}

// syncAgentNativeSkills materializes and prunes per-agent native skills across
// OpenBot, GrokBot, and Muse for every connected workspace that satisfies dual
// consent: explicit client.toml [[agents]] allow_push = true AND local synced
// workspace.toml mode = "two-way".
func syncAgentNativeSkills(
	ctx context.Context,
	paths Paths,
	cfg Config,
	slugFilter string,
	sqlite3Bin string,
) (int, error) {
	if !hasOptInPushEntries(cfg.Agents) {
		return 0, nil
	}
	skillCatalog := buildSyncedLocalSkillCatalog(paths)
	changed := 0
	var errs []error

	for _, entry := range cfg.Agents {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			return changed, errors.Join(errs...)
		}
		if !entry.AllowPush {
			continue
		}
		slug, slugErr := kernel.NewSlug(strings.TrimSpace(entry.Slug))
		if slugErr != nil {
			continue
		}
		if slugFilter != "" && string(slug) != slugFilter {
			continue
		}

		wsCfg, wsPresent, wsErr := loadSyncedWorkspaceConfig(paths, slug)
		if wsErr != nil {
			errs = append(errs, fmt.Errorf("agent %s: %w", slug, wsErr))
			continue
		}
		if !wsPresent || wsCfg.Paused || wsCfg.Mode != coreagents.SyncModeTwoWay {
			continue
		}

		entryProv := coreagents.ProviderOpenBot
		if strings.TrimSpace(entry.Provider) != "" {
			parsed, pErr := coreagents.ParseProviderKind(entry.Provider)
			if pErr != nil {
				errs = append(errs, fmt.Errorf("agent %s: %w", slug, pErr))
				continue
			}
			entryProv = parsed
		}
		if entryProv != wsCfg.Provider {
			continue
		}

		var providerRoot string
		switch wsCfg.Provider {
		case coreagents.ProviderOpenBot:
			dataDir, okData := entry.DataDirPath(paths.Home)
			wsDir, _ := entry.WorkspaceDirPath(paths.Home)
			if !okData && wsDir == "" {
				continue
			}
			extID := strings.TrimSpace(wsCfg.ExternalID)
			if extID == "" {
				extID = strings.TrimSpace(entry.ExternalID)
			}
			resolvedWS, dbProvName, resErr := agents.ResolveOpenBotAgentWorkspace(ctx, agents.OpenBotCollectOptions{
				DataDir:      dataDir,
				WorkspaceDir: wsDir,
				ExternalID:   extID,
				DisplayName:  wsCfg.DisplayName,
				Slug:         string(wsCfg.Slug),
				SQLite3Bin:   sqlite3Bin,
			})
			if resErr != nil {
				errs = append(errs, fmt.Errorf("agent %s: %w", slug, resErr))
				continue
			}
			if resolvedWS == "" {
				continue
			}
			providerRoot = resolvedWS
			if strings.TrimSpace(wsCfg.ProviderName) == "" && dbProvName != "" {
				wsCfg.ProviderName = dbProvName
			}
		case coreagents.ProviderGrokBot, coreagents.ProviderMuse:
			dataDir, okData := entry.DataDirPath(paths.Home)
			if !okData || dataDir == "" {
				continue
			}
			providerRoot = dataDir
		case coreagents.ProviderDot:
			continue
		default:
			continue
		}

		res, syncErr := agents.SyncAgentNativeSkills(ctx, agents.NativeSkillSyncOptions{
			Workspace:    wsCfg,
			ProviderRoot: providerRoot,
			SkillCatalog: skillCatalog,
		})
		if syncErr != nil {
			errs = append(errs, fmt.Errorf("agent %s: %w", slug, syncErr))
			continue
		}
		changed += len(res.Written) + len(res.Pruned)
	}
	return changed, errors.Join(errs...)
}

// sanitizeLocalPushAckError maps local push errors to calm, secret-free,
// filesystem-path-free messages safe to transmit to POST /api/agents/push-ack.
func sanitizeLocalPushAckError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, safefs.ErrSymlink) {
		return "refused push: symlinked file or directory encountered"
	}
	if errors.Is(err, safefs.ErrNotRegular) {
		return "refused push: non-regular target file encountered"
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "secret"):
		return "refused push: secret-shaped content detected"
	case strings.Contains(low, "symlink"):
		return "refused push: symlinked file or directory encountered"
	case strings.Contains(low, "only permits") || strings.Contains(low, "not writable via push") || strings.Contains(low, "refused path"):
		return "refused push: target file path is not writable"
	case strings.Contains(low, "duplicate target"):
		return "refused push: duplicate target path in payload"
	case strings.Contains(low, "backup"):
		return "refused push: failed to create pre-overwrite backup"
	case strings.Contains(low, "cannot open"):
		return "refused push: local agent directory is unavailable"
	default:
		return "local agent push failed"
	}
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
			if strings.EqualFold(strings.TrimSpace(entry.Provider), coreagents.ProviderDot.ID()) {
				// Dot uses MCP push backups (CanPull: false); never poll locally.
				continue
			}
			if due, exists := nextRun[entry.Slug]; exists && now.Before(due) {
				continue
			}
			interval := time.Duration(entry.EffectiveIntervalSecs()) * time.Second
			nextRun[entry.Slug] = now.Add(interval)
			if _, syncErr := syncOneAgentEntryWithPaths(ctx, paths, freshCfg, httpClient, entry, ""); syncErr != nil {
				_ = syncErr
			}
			ranAny = true
		}
		if hasOptInPushEntries(freshCfg.Agents) && ctx.Err() == nil {
			if applied, pushErr := runPendingAgentPushes(ctx, paths, freshCfg, httpClient, ""); pushErr == nil && applied > 0 {
				ranAny = true
			}
			if synced, skillErr := syncAgentNativeSkills(ctx, paths, freshCfg, "", ""); skillErr != nil {
				writeFmt(os.Stderr, "agent native skills sync error: %v\n", skillErr)
				if synced > 0 {
					ranAny = true
				}
			} else if synced > 0 {
				ranAny = true
			}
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

	case "discovered":
		reqPath := "/api/admin/agents/discovered"
		q := url.Values{}
		if prov := strings.TrimSpace(a.values["--provider"]); prov != "" {
			s, err := safeSeg(prov, "provider")
			if err != nil {
				return err
			}
			q.Set("provider", s)
		}
		if m := strings.TrimSpace(a.values["--machine"]); m != "" {
			q.Set("machine", m)
		}
		if encoded := q.Encode(); encoded != "" {
			reqPath += "?" + encoded
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", reqPath, nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		items, ok := v["discovered"].([]any)
		if !ok || len(items) == 0 {
			writeLine(r.stdout, "No unimported discovered agents found.")
			return nil
		}
		for _, it := range items {
			m, okM := it.(map[string]any)
			if !okM {
				continue
			}
			slug := fmt.Sprintf("%v", m["suggested_slug"])
			prov := fmt.Sprintf("%v", m["provider"])
			machine := fmt.Sprintf("%v", m["machine"])
			name := fmt.Sprintf("%v", m["display_name"])
			writeFmt(r.stdout, "%s  (%s on %s — %s)\n", slug, prov, machine, name)
		}
		return nil

	case "import-discovered":
		reqPath := "/api/admin/agents/discovered"
		q := url.Values{}
		if prov := strings.TrimSpace(a.values["--provider"]); prov != "" {
			s, err := safeSeg(prov, "provider")
			if err != nil {
				return err
			}
			q.Set("provider", s)
		}
		if m := strings.TrimSpace(a.values["--machine"]); m != "" {
			q.Set("machine", m)
		}
		if encoded := q.Encode(); encoded != "" {
			reqPath += "?" + encoded
		}
		disc, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", reqPath, nil)
		if err != nil {
			return err
		}
		items, okItems := disc["discovered"].([]any)
		if !okItems || len(items) == 0 {
			writeLine(r.stdout, "No unimported discovered agents to import.")
			return nil
		}

		wantSlugs := make(map[string]struct{})
		if s := strings.TrimSpace(a.values["--slug"]); s != "" {
			wantSlugs[s] = struct{}{}
		}
		for i := 1; i < len(a.words); i++ {
			if w := strings.TrimSpace(a.words[i]); w != "" {
				wantSlugs[w] = struct{}{}
			}
		}
		if !a.flags["--all"] && len(wantSlugs) == 0 {
			return errors.New("usage: mxtp agents import-discovered [--all | <slug>...] [--provider P] [--machine M] [--sync-now] [--json]")
		}

		var toConnect []map[string]any
		for _, it := range items {
			m, okM := it.(map[string]any)
			if !okM {
				continue
			}
			sug, okSug := m["suggested_slug"].(string)
			if !okSug {
				sug = ""
			}
			if !a.flags["--all"] {
				if _, okWant := wantSlugs[sug]; !okWant {
					continue
				}
			}
			entry := map[string]any{
				"slug":         sug,
				"provider":     m["provider"],
				"display_name": m["display_name"],
			}
			if machine, okStr := m["machine"].(string); okStr && machine != "" {
				entry["machine"] = machine
			}
			if extID, okStr := m["external_id"].(string); okStr && extID != "" {
				entry["external_id"] = extID
			}
			if ep, okStr := m["endpoint"].(string); okStr && ep != "" {
				entry["endpoint"] = ep
			}
			if ac, okStr := m["avatar_color"].(string); okStr && ac != "" {
				entry["avatar_color"] = ac
			}
			if av, okStr := m["avatar_variant"].(string); okStr && av != "" {
				entry["avatar_variant"] = av
			}
			toConnect = append(toConnect, entry)
		}
		if len(toConnect) == 0 {
			return errors.New("no discovered agents matched the requested slugs/filters")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/agents/batch-connect", map[string]any{
			"agents":   toConnect,
			"sync_now": a.flags["--sync-now"],
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, fmt.Sprintf("Connected %d discovered agent(s).", len(toConnect)))

	case "probe":
		endpoint := strings.TrimSpace(a.word(1))
		if endpoint == "" {
			endpoint = strings.TrimSpace(a.values["--endpoint"])
		}
		if endpoint == "" {
			return errors.New("usage: mxtp agents probe <endpoint-url> [--provider openbot|grokbot|muse] [--secret-key KEY] [--secret-stdin] [--allow-tailnet] [--json]")
		}
		body := map[string]any{
			"endpoint": endpoint,
		}
		if prov := strings.TrimSpace(a.values["--provider"]); prov != "" {
			body["provider"] = prov
		}
		if sk := strings.TrimSpace(a.values["--secret-key"]); sk != "" {
			body["secret_key"] = sk
		}
		if a.flags["--allow-tailnet"] {
			body["allow_tailnet"] = true
		}
		if dn := strings.TrimSpace(a.values["--display-name"]); dn != "" {
			body["display_name"] = dn
		}
		if m := strings.TrimSpace(a.values["--machine"]); m != "" {
			body["machine"] = m
		}
		if a.flags["--secret-stdin"] {
			if strings.TrimSpace(a.values["--secret-key"]) == "" {
				return errors.New("give --secret-key <name> alongside --secret-stdin")
			}
			rawSecret, rErr := io.ReadAll(io.LimitReader(r.stdin, 16*1024))
			if rErr != nil {
				return rErr
			}
			defer clear(rawSecret)
			trimmed := strings.TrimSpace(string(rawSecret))
			if trimmed == "" {
				return errors.New("stdin did not contain a secret value")
			}
			body["secret_value"] = trimmed
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/agents/probe", body)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		items, okItems := v["discovered"].([]any)
		if !okItems {
			items = nil
		}
		writeFmt(r.stdout, "Probed %s: found %d agent(s).\n", endpoint, len(items))
		for _, it := range items {
			if m, okM := it.(map[string]any); okM {
				writeFmt(r.stdout, "  %v  (%v — %v)\n", m["suggested_slug"], m["provider"], m["display_name"])
			}
		}
		return nil

	case "migrate":
		slugRaw := a.word(1)
		if slugRaw == "" {
			slugRaw = a.values["--slug"]
		}
		slug, err := safeSeg(strings.TrimSpace(slugRaw), "agent workspace")
		if err != nil {
			return errors.New("usage: mxtp agents migrate <slug> --target <openbot|grokbot|muse|mixtape-global> [--target-slug SLUG] [--mode copy|move] [--categories instructions,skills,memory,routines,mcp] [--apply] [--plan-hash SHA] [--json]")
		}
		targetKind := strings.TrimSpace(a.values["--target"])
		if targetKind == "" {
			return errors.New("give --target <openbot|grokbot|muse|mixtape-global>")
		}
		targetObj := map[string]any{
			"kind": targetKind,
		}
		if ts := strings.TrimSpace(a.values["--target-slug"]); ts != "" {
			targetObj["slug"] = ts
		}
		if dn := strings.TrimSpace(a.values["--display-name"]); dn != "" {
			targetObj["display_name"] = dn
		}
		if m := strings.TrimSpace(a.values["--machine"]); m != "" {
			targetObj["machine"] = m
		}
		reqBody := map[string]any{
			"target": targetObj,
			"mode":   defaultOrValue(a.values["--mode"], string(coreagents.MigrationCopy)),
		}
		if rawCats := strings.TrimSpace(a.values["--categories"]); rawCats != "" {
			cats, cErr := parseCLIMigrationCategories(rawCats)
			if cErr != nil {
				return cErr
			}
			reqBody["categories"] = cats
		}

		if !a.flags["--apply"] {
			v, pErr := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/agents/"+slug+"/migrate/preview", reqBody)
			if pErr != nil {
				return pErr
			}
			if a.isJSON() {
				return r.printResp(a, v, "")
			}
			writeFmt(r.stdout, "Migration preview for %s -> %s (%s): %v files (exact=%v adapted=%v relink=%v)\n",
				slug, targetKind, reqBody["mode"], v["file_count"], v["exact_count"], v["adapted_count"], v["relink_count"])
			if ph, ok := v["plan_hash"].(string); ok && ph != "" {
				writeFmt(r.stdout, "  plan_hash: %s\n", ph)
			}
			writeLine(r.stdout, "Pass --apply to commit this migration.")
			return nil
		}

		if ph := strings.TrimSpace(a.values["--plan-hash"]); ph != "" {
			reqBody["plan_hash"] = ph
		}
		v, mErr := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/agents/"+slug+"/migrate", reqBody)
		if mErr != nil {
			return mErr
		}
		return r.printResp(a, v, "Migrated agent workspace "+slug+".")

	case "migrate-undo":
		slugRaw := a.word(1)
		if slugRaw == "" {
			slugRaw = a.values["--slug"]
		}
		slug, err := safeSeg(strings.TrimSpace(slugRaw), "agent workspace")
		if err != nil {
			return errors.New("usage: mxtp agents migrate-undo <slug> [--json]")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/agents/"+slug+"/migrate/undo", map[string]any{})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Undid last migration for "+slug+".")

	case "export":
		slugRaw := a.word(1)
		if slugRaw == "" {
			slugRaw = a.values["--slug"]
		}
		slug, err := safeSeg(strings.TrimSpace(slugRaw), "agent workspace")
		if err != nil {
			return errors.New("usage: mxtp agents export <slug> [--out <file.zip>] [--categories instructions,skills,memory,routines,mcp]")
		}
		reqPath := "/api/admin/agents/" + slug + "/bundle.zip"
		if rawCats := strings.TrimSpace(a.values["--categories"]); rawCats != "" {
			reqPath += "?categories=" + url.QueryEscape(rawCats)
		}
		outPath := strings.TrimSpace(a.values["--out"])
		if outPath == "" {
			outPath = slug + "-bundle.zip"
		}
		zipBytes, err := r.http.BytesCall(ctx, r.hub, r.token, http.MethodGet, reqPath, "", nil, coreagents.MaxBundleBytes+1024*1024)
		if err != nil {
			return err
		}
		if wErr := safefs.WriteAtomicPath(outPath, zipBytes, 0o644); wErr != nil {
			return wErr
		}
		if a.isJSON() {
			return writePrettyJSON(r.stdout, map[string]any{
				"ok":    true,
				"slug":  slug,
				"out":   outPath,
				"bytes": len(zipBytes),
			})
		}
		writeFmt(r.stdout, "Exported %s bundle (%d bytes) to %s.\n", slug, len(zipBytes), outPath)
		return nil

	case "push":
		slugRaw := a.word(1)
		if slugRaw == "" {
			slugRaw = a.values["--slug"]
		}
		slug, err := safeSeg(strings.TrimSpace(slugRaw), "agent workspace")
		if err != nil {
			return errors.New("usage: mxtp agents push <slug> [--apply] [--plan-hash SHA] [--json]")
		}
		if !a.flags["--apply"] {
			v, pErr := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/agents/"+slug+"/push/preview", map[string]any{})
			if pErr != nil {
				return pErr
			}
			if a.isJSON() {
				return r.printResp(a, v, "")
			}
			items, okItems := v["items"].([]any)
			if !okItems {
				items = nil
			}
			writeFmt(r.stdout, "Push preview for %s (%v, mode=%v): %d file(s)\n", slug, v["transport"], v["mode"], len(items))
			if ph, ok := v["plan_hash"].(string); ok && ph != "" {
				writeFmt(r.stdout, "  plan_hash: %s\n", ph)
			}
			if reason, ok := v["reason"].(string); ok && reason != "" {
				writeFmt(r.stderr, "  blocked: %s\n", reason)
			} else {
				writeLine(r.stdout, "Pass --apply --plan-hash <hash> to execute.")
			}
			return nil
		}

		planHash := strings.TrimSpace(a.values["--plan-hash"])
		if planHash == "" {
			prev, pErr := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/agents/"+slug+"/push/preview", map[string]any{})
			if pErr != nil {
				return pErr
			}
			if canExec, okExec := prev["can_execute"].(bool); !okExec || !canExec {
				reason, okReason := prev["reason"].(string)
				if !okReason || reason == "" {
					reason = "workspace is not ready to push"
				}
				return errors.New(reason)
			}
			if ph, okPH := prev["plan_hash"].(string); okPH {
				planHash = ph
			}
		}
		if planHash == "" {
			return errors.New("missing plan_hash for push")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/agents/"+slug+"/push", map[string]any{
			"plan_hash": planHash,
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Executed push for "+slug+".")

	default:
		return fmt.Errorf("unknown command: mxtp agents %s", verb)
	}
}

func printAgentsHelp(w io.Writer, args []string) {
	verb := ""
	if len(args) > 0 && args[0] != "-h" && args[0] != "--help" && args[0] != "help" {
		verb = args[0]
	} else if len(args) > 1 && args[0] == "help" {
		verb = args[1]
	}
	switch verb {
	case "discovered":
		writeLine(w, "usage: mxtp agents discovered [--provider <openbot|grokbot|muse>] [--machine <name>] [--json]")
	case "import-discovered":
		writeLine(w, "usage: mxtp agents import-discovered [--all | <slug>...] [--provider <kind>] [--machine <name>] [--sync-now] [--json]")
	case "probe":
		writeLine(w, "usage: mxtp agents probe <endpoint-url> [--provider <kind>] [--secret-key <key>] [--secret-stdin] [--allow-tailnet] [--json]")
	case "migrate":
		writeLine(w, "usage: mxtp agents migrate <slug> --target <openbot|grokbot|muse|mixtape-global> [--target-slug <slug>] [--mode copy|move] [--categories <csv>] [--apply] [--plan-hash <sha>] [--json]")
	case "migrate-undo":
		writeLine(w, "usage: mxtp agents migrate-undo <slug> [--json]")
	case "export":
		writeLine(w, "usage: mxtp agents export <slug> [--out <file.zip>] [--categories <csv>] [--json]")
	case "push":
		writeLine(w, "usage: mxtp agents push <slug> [--apply] [--plan-hash <sha>] [--json]")
	case "sync":
		writeLine(w, "usage: mxtp agents sync [--slug <slug> --data-dir <dir>] [--provider <openbot|grokbot|muse>] [--workspace-dir <dir>] [--external-id <id>] [--json]")
	default:
		writeLine(w, `usage: mxtp agents <command> [flags]

Commands:
  list               List connected external agent workspaces
  show <slug>        Inspect workspace config, sync state, or one backed-up file
  connect <slug>     Connect a persistent external agent workspace
  discovered         List unimported agents auto-discovered on paired machines
  import-discovered  Connect discovered agents in one atomic commit
  probe <url>        Probe a remote agent endpoint (SSRF/Tailnet guarded)
  sync               Run local read-only backup sync on a paired machine
  migrate <slug>     Preview or apply cross-platform workspace migration
  migrate-undo <slug> Undo the last migration via a compensating git commit
  export <slug>      Export a deterministic secret-free portable .zip bundle
  push <slug>        Preview or execute opt-in two-way push
  remove <slug>      Disconnect an agent workspace from the hub`)
	}
}

func parseCLIMigrationCategories(csv string) (coreagents.MigrationCategories, error) {
	var cats coreagents.MigrationCategories
	for _, part := range strings.Split(csv, ",") {
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "":
			continue
		case "all":
			return coreagents.AllMigrationCategories(), nil
		case "instructions":
			cats.Instructions = true
		case "skills":
			cats.Skills = true
		case "memory":
			cats.Memory = true
		case "routines":
			cats.Routines = true
		case "mcp":
			cats.MCP = true
		default:
			return coreagents.MigrationCategories{}, fmt.Errorf("unknown category %q (use instructions, skills, memory, routines, mcp, or all)", part)
		}
	}
	if !cats.Any() {
		return coreagents.MigrationCategories{}, errors.New("select at least one category")
	}
	return cats, nil
}
