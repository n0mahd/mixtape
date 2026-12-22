package client

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	hookReturnLedgerName = "hooks-returned.json"
	maxHookReturnPerPass = 10
)

// HookReturnResult reports outside hooks newly queued or held back.
type HookReturnResult struct {
	Queued []string
	Held   []string
}

// HookProposalKey returns the deterministic 32-hex proposal key for an outside
// hook, matching crates/mixtape-client/src/hook_return.rs.
func HookProposalKey(hookKey, name string, files []catalog.ProposalFile) string {
	h := sha256.New()
	var lenBuf [8]byte
	writePart := func(s string) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	_, _ = h.Write([]byte("mixtape-hook-proposal-v1\x00"))
	writePart(hookKey)
	_, _ = h.Write([]byte{0})
	writePart(name)
	_, _ = h.Write([]byte{0})
	for _, f := range files {
		writePart(f.Path)
		var execByte byte
		if f.Executable {
			execByte = 1
		}
		_, _ = h.Write([]byte{execByte})
		writePart(f.Content)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func hookHeldKey(hook store.OutsideHook) string {
	h := sha256.New()
	var lenBuf [8]byte
	_, _ = h.Write([]byte("mixtape-hook-held-v1\x00"))
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(hook.Key)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(hook.Key))
	_, _ = h.Write([]byte{0})
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(hook.Command)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(hook.Command))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func hookHoldsSecret(hook store.OutsideHook) bool {
	if catalog.CommandHoldsSecret(hook.Command) {
		return true
	}
	return hook.Carry.MachineOnly != nil && strings.Contains(*hook.Carry.MachineOnly, "secret")
}

// ProposalForHook builds a deterministic ProposalHook for an outside hook,
// refusing symlinks, secrets, tool-owned hooks (unless allowTool), and hard-blocked hooks.
func ProposalForHook(machine string, hook store.OutsideHook, allowTool bool) (catalog.NewProposal, error) {
	if hook.Kept || hook.Owner.Kind == store.HookOwnerMixtape {
		return catalog.NewProposal{}, fmt.Errorf("hook %s is already in Mixtape or left outside", hook.Name)
	}
	blocked := hook.Blocked()
	if allowTool {
		blocked = hook.HardBlocked()
	}
	if blocked != "" {
		return catalog.NewProposal{}, fmt.Errorf("%s, so it can't be brought in", blocked)
	}
	if !allowTool && hook.Owner.Kind != store.HookOwnerUser {
		label := "a tool"
		if tool, ok := hook.ToolOwner(); ok {
			label = tool
		}
		return catalog.NewProposal{}, fmt.Errorf("hook %s is installed by %s; pass --allow-tool to stage a copy", hook.Name, label)
	}
	if catalog.CommandHoldsSecret(hook.Command) {
		return catalog.NewProposal{}, fmt.Errorf("hook %s looks like it holds a secret, so it stays on this machine; move it to an environment variable first", hook.Name)
	}
	manifest, err := store.HookManifestForOutside(hook, machine)
	if err != nil {
		return catalog.NewProposal{}, err
	}
	script := store.HookScriptForOutside(hook)
	for _, pair := range [2][2]string{{"hook.toml", manifest}, {store.HookScriptName, script}} {
		if line, found := secret.FirstLine(pair[1]); found {
			return catalog.NewProposal{}, fmt.Errorf("%s for hook %s looks like it holds a key (line %d), so it stays on this machine; take the key out first", pair[0], hook.Name, line)
		}
	}
	files := []catalog.ProposalFile{
		{Path: "hook.toml", Content: base64.StdEncoding.EncodeToString([]byte(manifest)), Executable: false},
		{Path: store.HookScriptName, Content: base64.StdEncoding.EncodeToString([]byte(script)), Executable: true},
	}
	sizes := []int{len(manifest), len(script)}
	if hook.Carry.File != nil {
		rel := filepath.ToSlash(hook.Carry.File.Rel)
		if utf8.Valid(hook.Carry.File.Bytes) {
			if line, found := secret.FirstLine(string(hook.Carry.File.Bytes)); found {
				return catalog.NewProposal{}, fmt.Errorf("%s for hook %s looks like it holds a key (line %d), so it stays on this machine; take the key out first", rel, hook.Name, line)
			}
			if secret.InScript(string(hook.Carry.File.Bytes)) {
				return catalog.NewProposal{}, fmt.Errorf("%s for hook %s looks like it holds a secret, so it stays on this machine; take it out first", rel, hook.Name)
			}
		}
		files = append(files, catalog.ProposalFile{
			Path:       rel,
			Content:    base64.StdEncoding.EncodeToString(hook.Carry.File.Bytes),
			Executable: hook.Carry.File.Executable,
		})
		sizes = append(sizes, len(hook.Carry.File.Bytes))
	}
	key := HookProposalKey(hook.Key, hook.Name, files)
	found := cleanProposalFound(fmt.Sprintf("%s · %s in %s", hook.Kind.DisplayName(), hook.Event, hook.Config))
	p := catalog.NewProposal{
		Key:   key,
		Kind:  catalog.ProposalHook,
		Name:  hook.Name,
		Files: files,
		Found: found,
	}
	if chkErr := catalog.CheckProposal(p, sizes); chkErr != nil {
		return catalog.NewProposal{}, fmt.Errorf("hook %s can't go to the hub (%w), so it stays on this machine", hook.Name, chkErr)
	}
	return p, nil
}

// QueueNewHooks scans unmanaged owner-authored outside hooks on this machine,
// queues up to maxHookReturnPerPass secret-clean hooks into paths.Outbox, and
// updates hooks-returned.json (0600) only when the handled key set changes.
func QueueNewHooks(paths Paths, cfg Config, state State, now uint64) HookReturnResult {
	var out HookReturnResult
	knowledge := filepath.Join(paths.Sources, "knowledge")
	if state.LastApplied == nil {
		return out
	}
	if info, err := os.Stat(knowledge); err != nil || !info.IsDir() {
		return out
	}
	placements, _, err := store.ReadPlacements(knowledge)
	if err != nil {
		return out
	}
	ledgerFile := filepath.Join(filepath.Dir(paths.State), hookReturnLedgerName)
	before, lErr := readReturnLedgerStrict(paths, ledgerFile)
	if lErr != nil {
		out.Held = append(out.Held, lErr.Error())
		return out
	}
	present := make(map[string]struct{})
	skippedByCap := false

	srcs := store.Sources{Home: paths.Home, Knowledge: knowledge}
	items := store.ScanOutsideHooks(srcs, placements.Keep, cfg.Machine)
	for _, hk := range items {
		if hk.Kept || hk.Owner.Kind != store.HookOwnerUser {
			continue
		}
		prop, pErr := ProposalForHook(cfg.Machine, hk, false)
		if pErr != nil {
			if hookHoldsSecret(hk) {
				hkKey := hookHeldKey(hk)
				present[hkKey] = struct{}{}
				if _, seen := before[hkKey]; !seen {
					out.Held = append(out.Held, pErr.Error())
				}
			}
			continue
		}
		k := prop.Key
		if _, seen := before[k]; seen {
			present[k] = struct{}{}
			continue
		}
		if len(out.Queued) >= maxHookReturnPerPass {
			skippedByCap = true
			continue
		}
		if qErr := QueueOutbox(paths.Outbox, prop, now); qErr != nil {
			out.Held = append(out.Held, fmt.Sprintf("hook %s wasn't queued for the hub: %v", hk.Name, qErr))
			continue
		}
		present[k] = struct{}{}
		out.Queued = append(out.Queued, hk.Name)
	}

	if skippedByCap {
		for k := range before {
			present[k] = struct{}{}
		}
	}
	if !equalKeySets(present, before) {
		if wErr := writeMemoryLedger(paths, ledgerFile, present); wErr != nil {
			out.Held = append(out.Held, wErr.Error())
		}
	}
	return out
}

const hookProposeUsage = `usage:
  mxtp hooks propose [--allow-tool] [--json]       list local outside hooks on this machine
  mxtp hooks propose <key|name> [--allow-tool] [--dry-run] [--json]
                                                   stage one local outside hook as a proposal on the hub
  mxtp hooks propose --all [--allow-tool] [--dry-run] [--json]
                                                   stage every importable local outside hook on the hub`

// RunHooksProposeCLI runs `mxtp hooks propose [key|name|--all] [--allow-tool] [--dry-run] [--json]`.
func RunHooksProposeCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	return runHooksProposeWith(ctx, paths, defaultHubHTTP, args, stdout, stderr)
}

func runHooksProposeWith(ctx context.Context, paths Paths, httpClient *HubHTTPClient, args []string, stdout, stderr io.Writer) error {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	var target string
	var allFlag, allowTool, dryRun, jsonFlag bool
	for _, arg := range args {
		switch arg {
		case "--all":
			allFlag = true
		case "--allow-tool":
			allowTool = true
		case "--dry-run":
			dryRun = true
		case "--json":
			jsonFlag = true
		case "-h", "--help":
			writeLine(stdout, hookProposeUsage)
			return nil
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("%s isn't an option here\n%s", arg, hookProposeUsage)
			}
			if target != "" {
				return fmt.Errorf("give at most one hook key or name\n%s", hookProposeUsage)
			}
			target = arg
		}
	}
	if allFlag && target != "" {
		return fmt.Errorf("say either a hook key/name or --all, not both\n%s", hookProposeUsage)
	}
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	state, err := LoadState(paths.State)
	if err != nil {
		return err
	}
	knowledge := filepath.Join(paths.Sources, "knowledge")
	var keep catalog.Keep
	if pl, _, pErr := store.ReadPlacements(knowledge); pErr == nil {
		keep = pl.Keep
	}
	srcs := store.Sources{Home: paths.Home, Knowledge: knowledge}
	allHooks := store.ScanOutsideHooks(srcs, keep, cfg.Machine)
	var items []store.OutsideHook
	for _, hk := range allHooks {
		if !hk.Kept && hk.Owner.Kind != store.HookOwnerMixtape {
			items = append(items, hk)
		}
	}
	ledgerFile := filepath.Join(filepath.Dir(paths.State), hookReturnLedgerName)
	ledger, lErr := readReturnLedgerStrict(paths, ledgerFile)
	if lErr != nil {
		return lErr
	}
	reviewURL := strings.TrimRight(cfg.Hub, "/") + "/hooks#hook-proposals"

	if target == "" && !allFlag {
		rendered := make([]map[string]any, 0, len(items))
		for _, hk := range items {
			p, pErr := ProposalForHook(cfg.Machine, hk, allowTool)
			var toolOwner any
			if tn, okT := hk.ToolOwner(); okT {
				toolOwner = tn
			}
			row := map[string]any{
				"key":        hk.Key,
				"name":       hk.Name,
				"agent":      hk.Kind.ID(),
				"event":      hk.Event,
				"config":     hk.Config,
				"tool_owner": toolOwner,
				"importable": pErr == nil,
			}
			if pErr != nil {
				row["blocked"] = pErr.Error()
			} else {
				_, sent := ledger[p.Key]
				row["already_proposed"] = sent
				row["proposal_key"] = p.Key
			}
			rendered = append(rendered, row)
		}
		if jsonFlag {
			return writePrettyJSON(stdout, map[string]any{"hooks": rendered, "review_url": reviewURL})
		}
		if len(items) == 0 {
			writeLine(stdout, "No outside hooks found on this machine.")
			return nil
		}
		for _, hk := range items {
			writeFmt(stdout, "%s  (%s · %s)  %s\n", hk.Name, hk.Kind.ID(), hk.Event, hk.Config)
		}
		return nil
	}

	var selected []store.OutsideHook
	if allFlag {
		selected = items
	} else {
		for _, hk := range items {
			if hk.Name == target || hk.Key == target {
				selected = append(selected, hk)
			}
		}
		if len(selected) == 0 {
			return fmt.Errorf("no outside hook matching %q was found on this machine", target)
		}
	}

	staged := make([]map[string]any, 0, len(selected))
	ledgerChanged := false
	for _, hk := range selected {
		p, pErr := ProposalForHook(cfg.Machine, hk, allowTool)
		if pErr != nil {
			if !allFlag {
				return pErr
			}
			writeFmt(stderr, "skipped %s: %v\n", hk.Name, pErr)
			continue
		}
		if dryRun {
			staged = append(staged, map[string]any{"name": p.Name, "key": p.Key, "dry_run": true})
			continue
		}
		res := httpClient.Propose(ctx, cfg.Hub, cfg.Token, p)
		if !res.Sent {
			why := res.Refused
			if why == "" {
				why = res.Retry
			}
			return fmt.Errorf("the hub refused %s: %s", p.Name, why)
		}
		if _, existed := ledger[p.Key]; !existed {
			ledger[p.Key] = struct{}{}
			ledgerChanged = true
		}
		staged = append(staged, map[string]any{"name": p.Name, "key": p.Key, "state": "waiting"})
	}
	if ledgerChanged && !dryRun {
		if wErr := writeMemoryLedger(paths, ledgerFile, ledger); wErr != nil {
			return wErr
		}
	}
	if !dryRun && len(staged) > 0 {
		rep := snapshotReport(paths, cfg, state, NowSecs())
		if repErr := httpClient.Report(ctx, cfg.Hub, cfg.Token, rep); repErr != nil {
			writeFmt(stderr, "problem: couldn't send the report: %v\n", repErr)
		}
	}
	if jsonFlag {
		return writePrettyJSON(stdout, map[string]any{"staged": staged, "review_url": reviewURL})
	}
	for _, s := range staged {
		writeFmt(stdout, "Staged %s for review: %s\n", s["name"], reviewURL)
	}
	return nil
}
