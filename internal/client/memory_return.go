package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	memoryReturnLedgerName = "memory-returned.json"
	maxMemoryLedgerBytes   = 256 * 1024
	maxMemoryLedgerEntries = 2048
	maxMemoryNoteBytes     = 1024 * 1024
)

// MemoryReturnResult reports notes newly queued or held back on this machine.
type MemoryReturnResult struct {
	Queued []string
	Held   []string
}

type foundMemoryNote struct {
	project   string
	folderKey string
	file      string
	bytes     []byte
	shown     string
}

func (n foundMemoryNote) label() string {
	if n.project != "" {
		return n.project + "/" + n.file
	}
	return "global/" + n.file
}

func (n foundMemoryNote) keyScope() string {
	if n.project != "" {
		return n.project
	}
	return "stray:" + n.folderKey
}

// MemoryNoteKey returns the 32 lowercase hex character key for a memory note.
func MemoryNoteKey(scope, file string, content []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(scope))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(file))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(content)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func memoryLedgerPath(paths Paths) string {
	return filepath.Join(filepath.Dir(paths.State), memoryReturnLedgerName)
}

func isValidMemoryLedgerKey(k string) bool {
	if len(k) != 32 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func readMemoryLedger(path string) map[string]struct{} {
	out := make(map[string]struct{})
	raw, err := safefs.ReadBoundedRegular(path, maxMemoryLedgerBytes)
	if err != nil {
		return out
	}
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		return out
	}
	for _, k := range list {
		if isValidMemoryLedgerKey(k) {
			out[k] = struct{}{}
			if len(out) >= maxMemoryLedgerEntries {
				break
			}
		}
	}
	return out
}

func writeMemoryLedger(paths Paths, path string, keys map[string]struct{}) error {
	parent := filepath.Dir(path)
	if err := ensurePrivateDir(parent); err != nil {
		return fmt.Errorf("couldn't keep %s: %w", DisplayPath(paths.Home, path), err)
	}
	if err := safefs.CheckNoSymlinksAlong(path); err != nil {
		return fmt.Errorf("couldn't keep %s: %w", DisplayPath(paths.Home, path), err)
	}
	list := make([]string, 0, len(keys))
	for k := range keys {
		if isValidMemoryLedgerKey(k) {
			list = append(list, k)
		}
	}
	slices.Sort(list)
	if len(list) > maxMemoryLedgerEntries {
		list = list[:maxMemoryLedgerEntries]
	}
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if err := safefs.WriteAtomicPath(path, data, 0o600); err != nil {
		return fmt.Errorf("couldn't keep %s: %w", DisplayPath(paths.Home, path), err)
	}
	return nil
}

func equalKeySets(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

func findReturnableMemoryNotes(paths Paths, cfg Config, state State, known []Checkout) []foundMemoryNote {
	knowledge := filepath.Join(paths.Sources, "knowledge")
	if state.LastApplied == nil {
		return nil
	}
	if info, err := os.Stat(knowledge); err != nil || !info.IsDir() {
		return nil
	}
	placements, _, err := store.ReadPlacements(knowledge)
	if err != nil {
		return nil
	}

	checkouts := known
	if len(checkouts) == 0 && len(state.LastProjects) > 0 {
		checkouts = DiscoverCheckouts(cfg.ProjectRootPaths(paths.Home), state.LastProjects)
	}

	projects := make([]store.Project, 0, len(checkouts))
	for _, c := range checkouts {
		slug, slugErr := kernel.NewSlug(c.Name)
		if slugErr != nil {
			continue
		}
		projects = append(projects, store.Project{Name: slug, Root: c.Dir})
	}
	srcs := store.Sources{
		Home:      paths.Home,
		Knowledge: knowledge,
		Projects:  projects,
	}
	projGroups, strayGroups := store.OutsideMemoryForMachine(srcs, placements.Keep, cfg.Machine)
	var out []foundMemoryNote
	for _, group := range projGroups {
		if group.Kept {
			continue
		}
		folderKey := filepath.Base(filepath.Dir(group.Dir))
		for _, file := range group.Files {
			noteShown := group.Shown + "/" + file
			if placements.Keep.Keeps(catalog.KeepMemory, noteShown) || placements.Keep.KeepsRemote(catalog.KeepMemory, cfg.Machine, noteShown) {
				continue
			}
			full := filepath.Join(group.Dir, file)
			if err := safefs.CheckNoSymlinksAlong(full); err != nil {
				continue
			}
			raw, rErr := safefs.ReadBoundedRegular(full, maxMemoryNoteBytes)
			if rErr != nil {
				continue
			}
			// Skip notes Mixtape already holds byte-for-byte.
			inStore := filepath.Join(knowledge, "memory", "projects", group.Project, file)
			if existing, eErr := safefs.ReadBoundedRegular(inStore, maxMemoryNoteBytes); eErr == nil && bytes.Equal(existing, raw) {
				continue
			}
			out = append(out, foundMemoryNote{
				project:   group.Project,
				folderKey: folderKey,
				file:      file,
				bytes:     raw,
				shown:     noteShown,
			})
		}
	}
	for _, stray := range strayGroups {
		if stray.Kept {
			continue
		}
		folderKey := filepath.Base(filepath.Dir(stray.Dir))
		for _, file := range stray.Files {
			noteShown := stray.Shown + "/" + file
			if placements.Keep.Keeps(catalog.KeepMemory, noteShown) || placements.Keep.KeepsRemote(catalog.KeepMemory, cfg.Machine, noteShown) {
				continue
			}
			full := filepath.Join(stray.Dir, file)
			if err := safefs.CheckNoSymlinksAlong(full); err != nil {
				continue
			}
			raw, rErr := safefs.ReadBoundedRegular(full, maxMemoryNoteBytes)
			if rErr != nil {
				continue
			}
			// Skip notes Mixtape already holds byte-for-byte in global memory.
			inStore := filepath.Join(knowledge, "memory", file)
			if existing, eErr := safefs.ReadBoundedRegular(inStore, maxMemoryNoteBytes); eErr == nil && bytes.Equal(existing, raw) {
				continue
			}
			out = append(out, foundMemoryNote{
				project:   "",
				folderKey: folderKey,
				file:      file,
				bytes:     raw,
				shown:     noteShown,
			})
		}
	}
	return out
}

func proposalForMemoryNote(note foundMemoryNote) (catalog.NewProposal, error) {
	at := fmt.Sprintf("Claude Code's note %s", note.file)
	if note.project != "" {
		at = fmt.Sprintf("Claude Code's note %s on %s", note.file, note.project)
	}
	stem, ok := strings.CutSuffix(note.file, ".md")
	if !ok {
		return catalog.NewProposal{}, fmt.Errorf("%s isn't named like a note (.md), so it stays on this machine", at)
	}
	if len(note.bytes) > catalog.ProposalMaxBytes {
		return catalog.NewProposal{}, fmt.Errorf("%s is over 1 MB, so it stays on this machine; bring it in by hand", at)
	}
	if !utf8.Valid(note.bytes) {
		return catalog.NewProposal{}, fmt.Errorf("%s isn't text, so it stays on this machine", at)
	}
	if line, found := secret.FirstLine(string(note.bytes)); found {
		return catalog.NewProposal{}, fmt.Errorf("%s looks like it holds a key (line %d), so it stays on this machine; take the key out and it goes to the hub", at, line)
	}
	foundPath := note.shown
	if len([]rune(foundPath)) > catalog.ProposalMaxFound {
		foundPath = "~/.claude/projects/…/memory/" + note.file
	}
	var projPtr *kernel.Slug
	if note.project != "" {
		if slug, err := kernel.NewSlug(note.project); err == nil {
			projPtr = &slug
		}
	}
	p := catalog.NewProposal{
		Key:  MemoryNoteKey(note.keyScope(), note.file, note.bytes),
		Kind: catalog.ProposalNote,
		Name: stem,
		Files: []catalog.ProposalFile{
			{
				Path:       note.file,
				Content:    base64.StdEncoding.EncodeToString(note.bytes),
				Executable: false,
			},
		},
		Found:   foundPath,
		Project: projPtr,
	}
	if err := catalog.CheckProposal(p, []int{len(note.bytes)}); err != nil {
		return catalog.NewProposal{}, fmt.Errorf("%s can't go to the hub (%w), so it stays on this machine", at, err)
	}
	return p, nil
}

// QueueNewMemoryNotes scans unmanaged Claude Code memory notes on this machine,
// queues new secret-free notes into paths.Outbox once per content hash, and updates
// memory-returned.json (0600) only when the handled key set changes.
func QueueNewMemoryNotes(paths Paths, cfg Config, state State, now uint64, known []Checkout) MemoryReturnResult {
	ledgerFile := memoryLedgerPath(paths)
	before := readMemoryLedger(ledgerFile)
	present := make(map[string]struct{})
	var out MemoryReturnResult

	for _, note := range findReturnableMemoryNotes(paths, cfg, state, known) {
		k := MemoryNoteKey(note.keyScope(), note.file, note.bytes)
		present[k] = struct{}{}
		if _, seen := before[k]; seen {
			continue
		}
		prop, err := proposalForMemoryNote(note)
		if err != nil {
			out.Held = append(out.Held, err.Error())
			continue
		}
		if qErr := QueueOutbox(paths.Outbox, prop, now); qErr != nil {
			out.Held = append(out.Held, fmt.Sprintf("Claude Code's note %s wasn't queued for the hub: %v", note.label(), qErr))
			delete(present, k)
			continue
		}
		out.Queued = append(out.Queued, note.label())
	}

	if !equalKeySets(present, before) {
		if wErr := writeMemoryLedger(paths, ledgerFile, present); wErr != nil {
			out.Held = append(out.Held, wErr.Error())
		}
	}
	return out
}

const memoryProposeUsage = `usage:
  mxtp memory propose [--json]                     list local outside memory notes on this machine
  mxtp memory propose <name|key> [--dry-run] [--json]
                                                   stage one local outside memory note as a proposal on the hub
  mxtp memory propose --all [--dry-run] [--json]   stage every importable local outside memory note on the hub`

// RunMemoryProposeCLI runs `mxtp memory propose [name|key|--all] [--dry-run] [--json]`.
func RunMemoryProposeCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	return runMemoryProposeWith(ctx, paths, defaultHubHTTP, args, stdout, stderr)
}

func runMemoryProposeWith(ctx context.Context, paths Paths, httpClient *HubHTTPClient, args []string, stdout, stderr io.Writer) error {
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
			writeLine(stdout, memoryProposeUsage)
			return nil
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("%s isn't an option here\n%s", arg, memoryProposeUsage)
			}
			if target != "" {
				return fmt.Errorf("give at most one note name or key\n%s", memoryProposeUsage)
			}
			target = arg
		}
	}
	if allFlag && target != "" {
		return fmt.Errorf("say either a note name/key or --all, not both\n%s", memoryProposeUsage)
	}
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	state, err := LoadState(paths.State)
	if err != nil {
		return err
	}
	notes := findReturnableMemoryNotes(paths, cfg, state, nil)
	ledgerFile := memoryLedgerPath(paths)
	ledger, lErr := readReturnLedgerStrict(paths, ledgerFile)
	if lErr != nil {
		return lErr
	}
	reviewURL := strings.TrimRight(cfg.Hub, "/") + "/memory#from-machines"

	if target == "" && !allFlag {
		rendered := make([]map[string]any, 0, len(notes))
		for _, n := range notes {
			p, pErr := proposalForMemoryNote(n)
			scope := "global"
			if n.project != "" {
				scope = n.project
			}
			row := map[string]any{
				"key":        catalog.KeepKey(catalog.KeepMemory, n.shown),
				"file":       n.file,
				"scope":      scope,
				"shown":      n.shown,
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
			return writePrettyJSON(stdout, map[string]any{"notes": rendered, "review_url": reviewURL})
		}
		if len(notes) == 0 {
			writeLine(stdout, "No outside memory notes found on this machine.")
			return nil
		}
		for _, n := range notes {
			writeFmt(stdout, "%s  %s\n", n.label(), n.shown)
		}
		return nil
	}

	var selected []foundMemoryNote
	if allFlag {
		selected = notes
	} else {
		for _, n := range notes {
			stem := strings.TrimSuffix(n.file, ".md")
			k := catalog.KeepKey(catalog.KeepMemory, n.shown)
			if n.file == target || stem == target || n.label() == target || n.shown == target || k == target {
				selected = append(selected, n)
			}
		}
		if len(selected) == 0 {
			return fmt.Errorf("no outside memory note matching %q was found on this machine", target)
		}
	}

	staged := make([]map[string]any, 0, len(selected))
	ledgerChanged := false
	for _, n := range selected {
		p, pErr := proposalForMemoryNote(n)
		if pErr != nil {
			if !allFlag {
				return pErr
			}
			writeFmt(stderr, "skipped %s: %v\n", n.label(), pErr)
			continue
		}
		if dryRun {
			staged = append(staged, map[string]any{"file": n.file, "label": n.label(), "key": p.Key, "dry_run": true})
			continue
		}
		res := httpClient.Propose(ctx, cfg.Hub, cfg.Token, p)
		if !res.Sent {
			why := res.Refused
			if why == "" {
				why = res.Retry
			}
			return fmt.Errorf("the hub refused %s: %s", n.label(), why)
		}
		if _, existed := ledger[p.Key]; !existed {
			ledger[p.Key] = struct{}{}
			ledgerChanged = true
		}
		staged = append(staged, map[string]any{"file": n.file, "label": n.label(), "key": p.Key, "state": "waiting"})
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
		writeFmt(stdout, "Staged %s for review: %s\n", s["label"], reviewURL)
	}
	return nil
}
