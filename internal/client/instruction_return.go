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
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	instructionReturnLedgerName = "instructions-returned.json"
	maxInstructionReturnPerPass = 10
)

// InstructionReturnResult reports outside instructions newly queued or held back.
type InstructionReturnResult struct {
	Queued []string
	Held   []string
}

// InstructionProposalKey returns the deterministic 32-hex proposal key for an
// outside instruction file, matching crates/mixtape-client/src/instruction_return.rs.
func InstructionProposalKey(instructionKey, harnessID, ownText string) string {
	h := sha256.New()
	writePart := func(s string) {
		var lenBuf [8]byte
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	_, _ = h.Write([]byte("mixtape-instruction-proposal-v1\x00"))
	writePart(instructionKey)
	_, _ = h.Write([]byte{0})
	writePart(harnessID)
	_, _ = h.Write([]byte{0})
	writePart(ownText)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func instructionHeldKey(instructionKey string, raw []byte) string {
	h := sha256.New()
	var lenBuf [8]byte
	_, _ = h.Write([]byte("mixtape-instruction-held-v1\x00"))
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(instructionKey)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(instructionKey))
	_, _ = h.Write([]byte{0})
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(raw)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func cleanProposalFound(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	cleaned := b.String()
	runes := []rune(cleaned)
	if len(runes) <= catalog.ProposalMaxFound {
		return cleaned
	}
	return string(runes[:catalog.ProposalMaxFound-1]) + "…"
}

func proposalForInstruction(item store.OutsideInstruction, srcs store.Sources) (catalog.NewProposal, error) {
	if item.Kept {
		return catalog.NewProposal{}, fmt.Errorf("%s is left outside Mixtape by choice", item.Shown)
	}
	if item.Blocked != "" {
		return catalog.NewProposal{}, fmt.Errorf("%s stays on this machine: %s", item.Shown, item.Blocked)
	}
	own, err := store.ReadOutsideInstructionOwnText(srcs, item.Path)
	if err != nil {
		return catalog.NewProposal{}, fmt.Errorf("%s stays on this machine: %w", item.Shown, err)
	}
	if _, found := secret.FirstLine(own); found {
		return catalog.NewProposal{}, fmt.Errorf("%s looks like it holds a secret, so it stays on this machine; remove the secret first", item.Shown)
	}
	harnessID := item.Kind.ID()
	key := InstructionProposalKey(item.Key, harnessID, own)
	fileName := filepath.Base(item.Path)
	p := catalog.NewProposal{
		Key:  key,
		Kind: catalog.ProposalInstruction,
		Name: harnessID,
		Files: []catalog.ProposalFile{
			{
				Path:       fileName,
				Content:    base64.StdEncoding.EncodeToString([]byte(own)),
				Executable: false,
			},
		},
		Found: cleanProposalFound(item.Shown),
	}
	if chkErr := catalog.CheckProposal(p, []int{len(own)}); chkErr != nil {
		return catalog.NewProposal{}, fmt.Errorf("%s can't go to the hub (%w), so it stays on this machine", item.Shown, chkErr)
	}
	return p, nil
}

// QueueNewInstructions scans unmanaged home instruction files on this machine,
// queues up to maxInstructionReturnPerPass secret-clean files into paths.Outbox,
// and updates instructions-returned.json (0600) only when the handled key set changes.
func QueueNewInstructions(paths Paths, cfg Config, state State, now uint64) InstructionReturnResult {
	var out InstructionReturnResult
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
	ledgerFile := filepath.Join(filepath.Dir(paths.State), instructionReturnLedgerName)
	before := readMemoryLedger(ledgerFile)
	present := make(map[string]struct{})
	skippedByCap := false

	srcs := store.Sources{Home: paths.Home, Knowledge: knowledge}
	items := store.ScanOutsideInstructionsForMachine(srcs, placements.Keep, cfg.Machine)
	for _, item := range items {
		if item.Kept {
			continue
		}
		prop, pErr := proposalForInstruction(item, srcs)
		if pErr != nil {
			if item.HasSecret {
				if safefs.CheckNoSymlinksAlong(item.Path) != nil {
					continue
				}
				raw, rErr := safefs.ReadBoundedRegular(item.Path, catalog.MaxEditBytes)
				if rErr != nil {
					raw = nil
				}
				hk := instructionHeldKey(item.Key, raw)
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
		if len(out.Queued) >= maxInstructionReturnPerPass {
			skippedByCap = true
			continue
		}
		if qErr := QueueOutbox(paths.Outbox, prop, now); qErr != nil {
			out.Held = append(out.Held, fmt.Sprintf("%s wasn't queued for the hub: %v", item.Shown, qErr))
			continue
		}
		present[k] = struct{}{}
		out.Queued = append(out.Queued, item.Kind.ID())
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

const instructionProposeUsage = `usage:
  mxtp instructions propose [--json]               list local outside instruction files on this machine
  mxtp instructions propose <agent|key> [--dry-run] [--json]
                                                   stage one local outside instruction file as a proposal on the hub
  mxtp instructions propose --all [--dry-run] [--json]
                                                   stage every importable local outside instruction file on the hub`

// RunInstructionsProposeCLI runs `mxtp instructions propose [agent|key|--all] [--dry-run] [--json]`.
func RunInstructionsProposeCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	return runInstructionsProposeWith(ctx, paths, defaultHubHTTP, args, stdout, stderr)
}

func runInstructionsProposeWith(ctx context.Context, paths Paths, httpClient *HubHTTPClient, args []string, stdout, stderr io.Writer) error {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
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
			writeLine(stdout, instructionProposeUsage)
			return nil
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("%s isn't an option here\n%s", arg, instructionProposeUsage)
			}
			if target != "" {
				return fmt.Errorf("give at most one agent or instruction key\n%s", instructionProposeUsage)
			}
			target = arg
		}
	}
	if allFlag && target != "" {
		return fmt.Errorf("say either an agent/key or --all, not both\n%s", instructionProposeUsage)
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
	allItems := store.ScanOutsideInstructionsForMachine(srcs, keep, cfg.Machine)
	var items []store.OutsideInstruction
	for _, it := range allItems {
		if !it.Kept && (!it.ImportsGlobal || strings.TrimSpace(it.OwnText) != "") {
			items = append(items, it)
		}
	}
	ledgerFile := filepath.Join(filepath.Dir(paths.State), instructionReturnLedgerName)
	ledger, lErr := readReturnLedgerStrict(paths, ledgerFile)
	if lErr != nil {
		return lErr
	}
	reviewURL := strings.TrimRight(cfg.Hub, "/") + "/instructions#from-machines"

	if target == "" && !allFlag {
		rendered := make([]map[string]any, 0, len(items))
		for _, item := range items {
			p, pErr := proposalForInstruction(item, srcs)
			row := map[string]any{
				"key":        item.Key,
				"agent":      item.Kind.ID(),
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
			return writePrettyJSON(stdout, map[string]any{"instructions": rendered, "review_url": reviewURL})
		}
		if len(items) == 0 {
			writeLine(stdout, "No outside instruction files found on this machine.")
			return nil
		}
		for _, item := range items {
			writeFmt(stdout, "%s  %s\n", item.Kind.ID(), item.Shown)
		}
		return nil
	}

	var selected []store.OutsideInstruction
	if allFlag {
		selected = items
	} else {
		for _, item := range items {
			if item.Kind.ID() == target || item.Key == target || item.Shown == target {
				selected = append(selected, item)
			}
		}
		if len(selected) == 0 {
			return fmt.Errorf("no outside instruction file matching %q was found on this machine", target)
		}
	}

	staged := make([]map[string]any, 0, len(selected))
	ledgerChanged := false
	for _, item := range selected {
		p, pErr := proposalForInstruction(item, srcs)
		if pErr != nil {
			if !allFlag {
				return pErr
			}
			writeFmt(stderr, "skipped %s: %v\n", item.Shown, pErr)
			continue
		}
		if dryRun {
			staged = append(staged, map[string]any{"agent": item.Kind.ID(), "shown": item.Shown, "key": p.Key, "dry_run": true})
			continue
		}
		res := httpClient.Propose(ctx, cfg.Hub, cfg.Token, p)
		if !res.Sent {
			why := res.Refused
			if why == "" {
				why = res.Retry
			}
			return fmt.Errorf("the hub refused %s: %s", item.Shown, why)
		}
		if _, existed := ledger[p.Key]; !existed {
			ledger[p.Key] = struct{}{}
			ledgerChanged = true
		}
		staged = append(staged, map[string]any{"agent": item.Kind.ID(), "shown": item.Shown, "key": p.Key, "state": "waiting"})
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
		writeFmt(stdout, "Staged %s for review: %s\n", s["shown"], reviewURL)
	}
	return nil
}
