package client

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	subagentReturnLedgerName = "subagents-returned.json"
	maxSubagentReturnPerPass = 10
)

// SubagentReturnResult reports outside subagents newly queued or held back.
type SubagentReturnResult struct {
	Queued []string
	Held   []string
}

// SubagentProposalKey returns the deterministic 32-hex proposal key for an
// outside subagent, matching crates/mixtape-client/src/subagent_return.rs.
func SubagentProposalKey(subagentKey, name, storeText string) string {
	h := sha256.New()
	var lenBuf [8]byte
	writePart := func(s string) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	_, _ = h.Write([]byte("mixtape-subagent-proposal-v1\x00"))
	writePart(subagentKey)
	_, _ = h.Write([]byte{0})
	writePart(name)
	_, _ = h.Write([]byte{0})
	writePart(storeText)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func subagentHeldKey(subagentKey string, raw []byte) string {
	h := sha256.New()
	var lenBuf [8]byte
	_, _ = h.Write([]byte("mixtape-subagent-held-v1\x00"))
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(subagentKey)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(subagentKey))
	_, _ = h.Write([]byte{0})
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(raw)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// ProposalForSubagent builds a deterministic ProposalSubagent for an outside
// subagent, refusing symlinks, secrets, and blocked/kept/identical items.
func ProposalForSubagent(item store.OutsideAgent) (catalog.NewProposal, error) {
	if item.Kept {
		return catalog.NewProposal{}, fmt.Errorf("subagent %s is left outside Mixtape by choice", item.Name)
	}
	switch item.State.Kind {
	case store.SubagentStateSame:
		return catalog.NewProposal{}, fmt.Errorf("subagent %s is already in Mixtape", item.Name)
	case store.SubagentStateBlocked:
		return catalog.NewProposal{}, fmt.Errorf("subagent %s stays on this machine: %s", item.Name, item.State.Reason)
	case store.SubagentStateNew, store.SubagentStateDiffers:
	}
	if err := safefs.CheckNoSymlinksAlong(item.Path); err != nil {
		return catalog.NewProposal{}, fmt.Errorf("subagent %s stays on this machine: %w", item.Name, err)
	}
	storeText, err := store.OutsideSubagentText(item)
	if err != nil {
		return catalog.NewProposal{}, fmt.Errorf("subagent %s stays on this machine: %w", item.Name, err)
	}
	if _, found := secret.FirstLine(storeText); found || secret.InScript(storeText) {
		return catalog.NewProposal{}, fmt.Errorf("subagent %s looks like it holds a secret, so it stays on this machine; remove the secret first", item.Name)
	}
	key := SubagentProposalKey(item.Key, item.Name, storeText)
	p := catalog.NewProposal{
		Key:  key,
		Kind: catalog.ProposalSubagent,
		Name: item.Name,
		Files: []catalog.ProposalFile{
			{
				Path:       item.Name + ".md",
				Content:    base64.StdEncoding.EncodeToString([]byte(storeText)),
				Executable: false,
			},
		},
		Found: cleanProposalFound(item.Shown),
	}
	if chkErr := catalog.CheckProposal(p, []int{len(storeText)}); chkErr != nil {
		return catalog.NewProposal{}, fmt.Errorf("subagent %s can't go to the hub (%w), so it stays on this machine", item.Name, chkErr)
	}
	return p, nil
}

// QueueNewSubagents scans unmanaged subagents on this machine, queues up to
// maxSubagentReturnPerPass secret-clean subagents into paths.Outbox, and
// updates subagents-returned.json (0600) only when the handled key set changes.
func QueueNewSubagents(paths Paths, cfg Config, state State, now uint64) SubagentReturnResult {
	var out SubagentReturnResult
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
	ledgerFile := filepath.Join(filepath.Dir(paths.State), subagentReturnLedgerName)
	before, lErr := readReturnLedgerStrict(paths, ledgerFile)
	if lErr != nil {
		out.Held = append(out.Held, lErr.Error())
		return out
	}
	present := make(map[string]struct{})
	skippedByCap := false

	items := store.OutsideSubagentsForMachine(paths.Home, knowledge, placements.Keep, cfg.Machine)
	for _, item := range items {
		if item.Kept || item.State.Kind == store.SubagentStateSame {
			continue
		}
		prop, pErr := ProposalForSubagent(item)
		if pErr != nil {
			if item.HasSecret {
				if safefs.CheckNoSymlinksAlong(item.Path) != nil {
					continue
				}
				raw, rErr := safefs.ReadBoundedRegular(item.Path, store.MaxSubagentBytes)
				if rErr != nil {
					raw = nil
				}
				hk := subagentHeldKey(item.Key, raw)
				present[hk] = struct{}{}
				if _, seen := before[hk]; !seen {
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
		if len(out.Queued) >= maxSubagentReturnPerPass {
			skippedByCap = true
			continue
		}
		if qErr := QueueOutbox(paths.Outbox, prop, now); qErr != nil {
			out.Held = append(out.Held, fmt.Sprintf("subagent %s wasn't queued for the hub: %v", item.Name, qErr))
			continue
		}
		present[k] = struct{}{}
		out.Queued = append(out.Queued, item.Name)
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

const subagentProposeUsage = `usage:
  mxtp subagents propose [--json]
  mxtp subagents propose <key|name> [--dry-run] [--json]
  mxtp subagents propose --all [--dry-run] [--json]`

// RunSubagentsProposeCLI runs `mxtp subagents propose [name|key|--all] [--dry-run] [--json]`
// against the paired hub using client.toml.
func RunSubagentsProposeCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	var target string
	var allFlag, dryRun, jsonFlag bool
	for _, arg := range args {
		switch arg {
		case "--all":
			allFlag = true
		case "--dry-run":
			dryRun = true
		case "--json":
			jsonFlag = true
		case "-h", "--help":
			writeLine(stdout, subagentProposeUsage)
			return nil
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("%s isn't an option here", arg)
			}
			if target != "" {
				return errors.New("give at most one subagent name or key")
			}
			target = arg
		}
	}
	if allFlag && target != "" {
		return errors.New("say either a subagent name/key or --all, not both")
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
	allItems := store.OutsideSubagentsForMachine(paths.Home, knowledge, keep, cfg.Machine)
	var items []store.OutsideAgent
	for _, it := range allItems {
		if !it.Kept && it.State.Kind != store.SubagentStateSame {
			items = append(items, it)
		}
	}
	ledgerFile := filepath.Join(filepath.Dir(paths.State), subagentReturnLedgerName)
	ledger, lErr := readReturnLedgerStrict(paths, ledgerFile)
	if lErr != nil {
		return lErr
	}
	reviewURL := strings.TrimRight(cfg.Hub, "/") + "/subagents#subagent-proposals"

	if target == "" && !allFlag {
		var rendered []map[string]any
		for _, item := range items {
			p, pErr := ProposalForSubagent(item)
			row := map[string]any{
				"key":        item.Key,
				"name":       item.Name,
				"shown":      item.Shown,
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
			return writePrettyJSON(stdout, map[string]any{"subagents": rendered, "review_url": reviewURL})
		}
		if len(items) == 0 {
			writeLine(stdout, "No outside subagents found on this machine.")
			return nil
		}
		for _, item := range items {
			writeFmt(stdout, "%s  %s\n", item.Name, item.Shown)
		}
		return nil
	}

	var selected []store.OutsideAgent
	if allFlag {
		selected = items
	} else {
		for _, item := range items {
			if item.Name == target || item.Key == target || item.Shown == target {
				selected = append(selected, item)
			}
		}
		if len(selected) == 0 {
			return fmt.Errorf("no outside subagent matching %q was found on this machine", target)
		}
	}

	var staged []map[string]any
	ledgerChanged := false
	for _, item := range selected {
		p, pErr := ProposalForSubagent(item)
		if pErr != nil {
			if !allFlag {
				return pErr
			}
			writeFmt(stderr, "skipped %s: %v\n", item.Name, pErr)
			continue
		}
		if dryRun {
			staged = append(staged, map[string]any{"name": p.Name, "key": p.Key, "dry_run": true})
			continue
		}
		res := defaultHubHTTP.Propose(ctx, cfg.Hub, cfg.Token, p)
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
		if repErr := defaultHubHTTP.Report(ctx, cfg.Hub, cfg.Token, rep); repErr != nil {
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
