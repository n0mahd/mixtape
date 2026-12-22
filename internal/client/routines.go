package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/n0mahd/mixtape/internal/board"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/routines"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	hubRoutinesSettingsRelPath     = "mixtape/routines.toml"
	maxHubRoutinesSettingsBytes    = 64 * 1024
	routineLoopDefaultCheckSeconds = 30
)

// RunLocalRoutinesSync executes `mxtp routines sync` using this machine's paired
// client.toml bearer token, collecting read-only T3 Code scheduled_tasks state
// and pushing it to Hub `POST /api/routines/sync` (or printing a preview with --dry-run).
func RunLocalRoutinesSync(ctx context.Context, paths Paths, httpClient *HubHTTPClient, args []string, stdout, stderr io.Writer) error {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}

	var (
		t3DirFlag   string
		sqlite3Flag string
		dryRun      bool
		asJSON      bool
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
		case w == "--dry-run":
			dryRun = true
		case w == "-h" || w == "--help" || w == "help":
			writeLine(stdout, "usage: mxtp routines sync [--t3-dir <dir>] [--dry-run] [--json]")
			return nil
		case strings.HasPrefix(w, "--t3-dir="):
			t3DirFlag = strings.TrimPrefix(w, "--t3-dir=")
		case w == "--t3-dir":
			v, err := nextVal("--t3-dir")
			if err != nil {
				return err
			}
			t3DirFlag = v
		case strings.HasPrefix(w, "--sqlite3="):
			sqlite3Flag = strings.TrimPrefix(w, "--sqlite3=")
		case w == "--sqlite3":
			v, err := nextVal("--sqlite3")
			if err != nil {
				return err
			}
			sqlite3Flag = v
		case strings.HasPrefix(w, "--"):
			return fmt.Errorf("unknown flag %q for `mxtp routines sync`", w)
		default:
			return fmt.Errorf("unexpected argument %q for `mxtp routines sync`", w)
		}
	}

	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}

	t3Dir := resolveT3RoutinesDir(paths, cfg, t3DirFlag)
	snap, err := routines.CollectT3Routines(ctx, routines.T3CollectOptions{
		UserdataDir: t3Dir,
		Machine:     cfg.Machine,
		SQLite3Bin:  sqlite3Flag,
	})
	if err != nil {
		return fmt.Errorf("collect T3 routines: %w", err)
	}

	if dryRun {
		if asJSON {
			return writePrettyJSON(stdout, map[string]any{
				"dry_run":            true,
				"t3_dir":             t3Dir,
				"machine":            cfg.Machine,
				"collected":          len(snap.Routines),
				"complete_inventory": snap.CompleteInventory,
				"snapshot":           snap,
			})
		}
		if len(snap.Routines) == 0 {
			writeFmt(stdout, "Dry run: no T3 scheduled tasks found in %s.\n", DisplayPath(paths.Home, t3Dir))
			return nil
		}
		writeFmt(stdout, "Dry run: collected %d T3 routine(s) from %s (complete=%t):\n",
			len(snap.Routines), DisplayPath(paths.Home, t3Dir), snap.CompleteInventory)
		for _, rt := range snap.Routines {
			gate := ""
			if rt.Config.HasGateScript {
				gate = ", gate.sh"
			}
			writeFmt(stdout, "  %s  (%s%s)  %s\n", rt.Slug, rt.Config.Schedule.Type.ID(), gate, rt.Config.EffectiveTitle())
		}
		return nil
	}

	res, err := httpClient.SyncRoutines(ctx, cfg.Hub, cfg.Token, snap)
	if err != nil {
		return err
	}
	if asJSON {
		return writePrettyJSON(stdout, res)
	}
	writeFmt(stdout, "Synced routines (%s): written=%d skipped=%d conflicted=%d removed=%d secret_blocked=%d\n",
		res.SourceKey, res.Written, res.Skipped, res.Conflicted, res.Removed, res.SecretBlocked)
	for _, warn := range res.Warnings {
		writeFmt(stderr, "  warning: %s\n", warn)
	}
	return nil
}

func resolveT3RoutinesDir(paths Paths, cfg Config, override string) string {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		if expanded, ok := expandHome(paths.Home, trimmed); ok {
			return expanded
		}
		return trimmed
	}
	if configured, ok := cfg.Routines.T3UserdataDirPath(paths.Home); ok {
		return configured
	}
	return routines.DefaultT3UserdataDir(paths.Home)
}

// effectiveT3RoutineBackupEnabled returns whether T3 routine backups are enabled
// on this machine. An explicit client.toml `[routines] t3_backup = true|false`
// takes precedence; when nil, it checks the Hub-synced
// `<sources>/knowledge/mixtape/routines.toml` using symlink-safe reads, defaulting
// fail-closed to false.
func effectiveT3RoutineBackupEnabled(paths Paths, cfg Config) bool {
	if cfg.Routines.T3Backup != nil {
		return *cfg.Routines.T3Backup
	}
	knowledgeDir := filepath.Join(paths.Sources, "knowledge")
	if !store.IsRealDir(filepath.Join(knowledgeDir, "mixtape")) {
		return false
	}
	kRoot, err := safefs.OpenRootNoSymlinkAncestors(knowledgeDir)
	if err != nil {
		return false
	}
	defer func() {
		if closeErr := kRoot.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	info, statErr := kRoot.Lstat(hubRoutinesSettingsRelPath)
	if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	raw, err := kRoot.ReadFileCapped(hubRoutinesSettingsRelPath, maxHubRoutinesSettingsBytes)
	if err != nil {
		return false
	}
	return parseHubRoutineSettingsEnabled(string(raw))
}

func parseHubRoutineSettingsEnabled(raw string) bool {
	doc, err := parseSimpleTOMLStrict(raw)
	if err != nil {
		return false
	}
	if doc.has("", "schema") && doc.getUint64("", "schema", 0) != 1 {
		return false
	}
	return doc.getBool("", "t3_backup", false)
}

func syncT3RoutinesOnce(
	ctx context.Context,
	cfg Config,
	httpClient *HubHTTPClient,
	t3Dir string,
	sqlite3Bin string,
) (RoutineSyncResult, error) {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	snap, err := routines.CollectT3Routines(ctx, routines.T3CollectOptions{
		UserdataDir: t3Dir,
		Machine:     cfg.Machine,
		SQLite3Bin:  sqlite3Bin,
	})
	if err != nil {
		return RoutineSyncResult{}, err
	}
	return httpClient.SyncRoutines(ctx, cfg.Hub, cfg.Token, snap)
}

func runOneShotRoutineSync(ctx context.Context, paths Paths) {
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return
	}
	if !effectiveT3RoutineBackupEnabled(paths, cfg) {
		return
	}
	t3Dir := resolveT3RoutinesDir(paths, cfg, "")
	if !board.ReadWalStamp(t3Dir).HasT3DB() {
		return
	}
	if _, syncErr := syncT3RoutinesOnce(ctx, cfg, defaultHubHTTP, t3Dir, ""); syncErr != nil {
		_ = syncErr
	}
}

func runRoutineSyncLoop(ctx context.Context, paths Paths) {
	tickEvery := routineLoopDefaultCheckSeconds * time.Second
	if cfg, err := LoadConfig(paths.Config); err == nil {
		d := time.Duration(cfg.Routines.EffectiveIntervalSecs()) * time.Second
		if d < tickEvery {
			tickEvery = d
		}
	}
	if tickEvery < 10*time.Second {
		tickEvery = 10 * time.Second
	}
	runRoutineSyncLoopWith(ctx, paths, NewHubHTTPClient(), tickEvery, "")
}

func runRoutineSyncLoopWith(
	ctx context.Context,
	paths Paths,
	httpClient *HubHTTPClient,
	tickEvery time.Duration,
	sqlite3Bin string,
) {
	if httpClient == nil {
		httpClient = NewHubHTTPClient()
	}
	if tickEvery <= 0 {
		tickEvery = routineLoopDefaultCheckSeconds * time.Second
	}

	var (
		lastT3Dir       string
		lastSyncedStamp *board.WalStamp
		nextDue         time.Time
		hasNextDue      bool
	)

	step := func(now time.Time) {
		cfg, cfgErr := LoadConfig(paths.Config)
		if cfgErr != nil {
			return
		}
		if !effectiveT3RoutineBackupEnabled(paths, cfg) {
			lastSyncedStamp = nil
			lastT3Dir = ""
			hasNextDue = false
			return
		}
		t3Dir := resolveT3RoutinesDir(paths, cfg, "")
		if t3Dir != lastT3Dir {
			lastT3Dir = t3Dir
			lastSyncedStamp = nil
			hasNextDue = false
		}

		// Cheap non-following metadata check on statev2.sqlite + statev2.sqlite-wal:
		// zero SQLite forks when DB is absent or completely unchanged since last sync.
		stamp := board.ReadWalStamp(t3Dir)
		if !stamp.HasT3DB() {
			lastSyncedStamp = nil
			return
		}
		if lastSyncedStamp != nil && stamp.Equal(*lastSyncedStamp) {
			return
		}
		if hasNextDue && now.Before(nextDue) {
			return
		}

		interval := time.Duration(cfg.Routines.EffectiveIntervalSecs()) * time.Second
		nextDue = now.Add(interval)
		hasNextDue = true

		if _, syncErr := syncT3RoutinesOnce(ctx, cfg, httpClient, t3Dir, sqlite3Bin); syncErr == nil {
			cp := stamp
			lastSyncedStamp = &cp
		}
		ReleaseIdleMemory()
	}

	step(time.Now())

	ticker := time.NewTicker(tickEvery)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			step(now)
		}
	}
}

func validateRoutineScopeCLI(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	switch {
	case trimmed == "" || strings.EqualFold(trimmed, "all"):
		return "all", nil
	case strings.EqualFold(trimmed, "global"):
		return "global", nil
	case strings.HasPrefix(strings.ToLower(trimmed), "agent:"):
		slugPart := strings.TrimSpace(trimmed[len("agent:"):])
		slug, err := kernel.NewSlug(slugPart)
		if err != nil {
			return "", fmt.Errorf("invalid --scope %q: agent slug must be lowercase a-z, 0-9, and single hyphens", raw)
		}
		return "agent:" + string(slug), nil
	default:
		return "", fmt.Errorf("invalid --scope %q; use all, global, or agent:<slug>", raw)
	}
}

func validateRoutineSourceCLI(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case "", "all", "t3", "openbot", "manual":
		return trimmed, nil
	default:
		return "", fmt.Errorf("invalid --source %q; use all, t3, openbot, or manual", raw)
	}
}

func validateRoutineSlugCLI(raw string, isAgent bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !isAgent {
		slug, err := kernel.NewSlug(trimmed)
		if err != nil {
			return "", fmt.Errorf("%q isn't a valid routine slug", raw)
		}
		return string(slug), nil
	}
	if trimmed == "" || len(trimmed) > 128 || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, `/\`) || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("%q isn't a valid routine name", raw)
	}
	for _, ch := range trimmed {
		if unicode.IsControl(ch) {
			return "", fmt.Errorf("%q isn't a valid routine name", raw)
		}
	}
	return trimmed, nil
}

func (r *adminRunner) runRoutines(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		params := url.Values{}
		if sc := strings.TrimSpace(a.values["--scope"]); sc != "" {
			cleanScope, err := validateRoutineScopeCLI(sc)
			if err != nil {
				return err
			}
			params.Set("scope", cleanScope)
		}
		if src := strings.TrimSpace(a.values["--source"]); src != "" {
			cleanSrc, err := validateRoutineSourceCLI(src)
			if err != nil {
				return err
			}
			if cleanSrc != "" {
				params.Set("source", cleanSrc)
			}
		}
		reqPath := "/api/admin/routines"
		if encoded := params.Encode(); encoded != "" {
			reqPath += "?" + encoded
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", reqPath, nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		items, ok := v["routines"].([]any)
		if !ok || len(items) == 0 {
			writeLine(r.stdout, "No routines backed up on the hub yet.")
			return nil
		}
		for _, it := range items {
			m, okM := it.(map[string]any)
			if !okM {
				continue
			}
			slug := fmt.Sprintf("%v", m["slug"])
			scope := fmt.Sprintf("%v", m["scope"])
			source := fmt.Sprintf("%v", m["source"])
			title := fmt.Sprintf("%v", m["title"])
			extra := ""
			if fc, okF := m["flag_count"].(float64); okF && fc > 0 {
				extra = fmt.Sprintf(" [%d flags]", int(fc))
			}
			writeFmt(r.stdout, "%s  (%s, %s)%s  %s\n", slug, scope, source, extra, title)
		}
		return nil

	case "show":
		slugRaw := a.word(1)
		if slugRaw == "" {
			slugRaw = a.values["--slug"]
		}
		agentRaw := strings.TrimSpace(a.values["--agent"])
		var cleanAgent string
		if agentRaw != "" {
			agSlug, err := kernel.NewSlug(agentRaw)
			if err != nil {
				return fmt.Errorf("invalid --agent %q: %w", agentRaw, err)
			}
			cleanAgent = string(agSlug)
		}
		slug, err := validateRoutineSlugCLI(slugRaw, cleanAgent != "")
		if err != nil {
			return errors.New("usage: mxtp routines show <slug> [--agent <agent-slug>] [--json]")
		}
		reqPath := "/api/admin/routines/" + url.PathEscape(slug)
		if cleanAgent != "" {
			reqPath += "?agent=" + url.QueryEscape(cleanAgent)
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
		if promptObj, ok := v["prompt"].(map[string]any); ok {
			if cfgObj, okCfg := v["config"].(map[string]any); okCfg {
				writeFmt(r.stdout, "# %v (%v, %v)\n", cfgObj["title"], v["slug"], v["source"])
			}
			if body, okBody := promptObj["content"].(string); okBody {
				writeLine(r.stdout, strings.TrimRight(body, "\n"))
			}
			if gateObj, okGate := v["gate_script"].(map[string]any); okGate {
				writeLine(r.stdout, "\n# gate.sh (non-executable backup, 0644)")
				if gBody, okGBody := gateObj["content"].(string); okGBody {
					writeLine(r.stdout, strings.TrimRight(gBody, "\n"))
				}
			}
			return nil
		}
		return writePrettyJSON(r.stdout, v)

	case "remove", "delete":
		slugRaw := a.word(1)
		if slugRaw == "" {
			slugRaw = a.values["--slug"]
		}
		slug, err := validateRoutineSlugCLI(slugRaw, false)
		if err != nil {
			return errors.New("usage: mxtp routines remove <slug> [--json]")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "DELETE", "/api/admin/routines/"+slug, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Removed routine "+slug+".")

	case "sync":
		return errors.New("run `mxtp routines sync [--t3-dir <dir>] [--dry-run] [--json]` on the paired machine")

	default:
		return fmt.Errorf("unknown command: mxtp routines %s", verb)
	}
}
