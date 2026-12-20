package client

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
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
