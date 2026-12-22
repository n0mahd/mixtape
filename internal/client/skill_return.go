package client

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	skillReturnLedgerName = "skills-returned.json"
	maxSkillReturnPerPass = 10
)

// SkillReturnResult reports outside skills newly queued or held back.
type SkillReturnResult struct {
	Queued []string
	Held   []string
}

type skillHold struct {
	isSecret bool
	message  string
	digest   string
}

// SkillProposalKey returns the deterministic 32-hex proposal key for an outside
// skill folder, matching crates/mixtape-client/src/skill_return.rs.
func SkillProposalKey(skillKey, name string, files []store.TreeFile) string {
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b store.TreeFile) int {
		return strings.Compare(filepath.ToSlash(a.Rel), filepath.ToSlash(b.Rel))
	})
	h := sha256.New()
	var lenBuf [8]byte
	writePart := func(s string) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	_, _ = h.Write([]byte("mixtape-skill-proposal-v1\x00"))
	writePart(skillKey)
	_, _ = h.Write([]byte{0})
	writePart(name)
	_, _ = h.Write([]byte{0})
	for _, f := range sorted {
		rel := filepath.ToSlash(f.Rel)
		writePart(rel)
		var execByte byte
		if f.Executable {
			execByte = 1
		}
		_, _ = h.Write([]byte{execByte})
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(f.Bytes)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write(f.Bytes)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func skillHeldKey(skillKey, detail, digest string) string {
	h := sha256.New()
	var lenBuf [8]byte
	_, _ = h.Write([]byte("mixtape-skill-held-v1\x00"))
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(skillKey)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(skillKey))
	_, _ = h.Write([]byte{0})
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(detail)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(detail))
	_, _ = h.Write([]byte{0})
	if digest != "" {
		_, _ = h.Write([]byte(digest))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func readReturnLedgerStrict(paths Paths, path string) (map[string]struct{}, error) {
	if err := safefs.CheckNoSymlinksAlong(path); err != nil {
		return nil, fmt.Errorf("couldn't read %s: %w", DisplayPath(paths.Home, path), err)
	}
	raw, err := safefs.ReadBoundedRegular(path, maxMemoryLedgerBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[string]struct{}), nil
		}
		return nil, fmt.Errorf("couldn't read %s: %w", DisplayPath(paths.Home, path), err)
	}
	var list []string
	if uErr := json.Unmarshal(raw, &list); uErr != nil {
		return nil, fmt.Errorf("%s is corrupted (%w); refusing to continue until fixed", DisplayPath(paths.Home, path), uErr)
	}
	out := make(map[string]struct{}, len(list))
	for _, k := range list {
		if isValidMemoryLedgerKey(k) {
			out[k] = struct{}{}
			if len(out) >= maxMemoryLedgerEntries {
				break
			}
		}
	}
	return out, nil
}

func isOutsideSkillSameAsStore(home, knowledgeDir string, item store.OutsideSkill) bool {
	slug, err := kernel.NewSlug(item.Name)
	if err != nil {
		return false
	}
	storeDir := filepath.Join(knowledgeDir, "skills", slug.String())
	storeTree, err := store.ReadTree(storeDir)
	if err != nil {
		return false
	}
	localTree, err := store.ReadSkillTreeSafe(home, item, false)
	if err != nil {
		return false
	}
	return storeTree.Digest() == localTree.Digest()
}

// ProposalForSkill builds a deterministic ProposalSkill for an outside skill,
// refusing symlinks, secrets, tool-owned skills (unless allowTool), and invalid trees.
func ProposalForSkill(home string, item store.OutsideSkill, allowTool bool) (catalog.NewProposal, *skillHold) {
	if item.Kept {
		return catalog.NewProposal{}, &skillHold{message: fmt.Sprintf("%s is left outside Mixtape by choice", item.Name)}
	}
	if item.Place.Kind == store.PlaceClaudePlugin || item.Place.Kind == store.PlaceCodexSystem {
		return catalog.NewProposal{}, &skillHold{message: fmt.Sprintf("%s is managed by a harness plugin", item.Name)}
	}
	if item.Place.Kind == store.PlaceTool && !allowTool {
		label := "Installed by a tool"
		if tn := store.FormatToolName(item.Place.Tool); tn != "" {
			label = "Installed by " + tn
		}
		return catalog.NewProposal{}, &skillHold{message: fmt.Sprintf("%s stays on this machine (%s); pass --allow-tool to stage a copy", item.Name, label)}
	}
	tree, err := store.ReadSkillTreeSafe(home, item, allowTool)
	if err != nil {
		return catalog.NewProposal{}, &skillHold{message: fmt.Sprintf("%s stays on this machine: %v", item.Name, err)}
	}
	if len(tree.Skipped) > 0 {
		return catalog.NewProposal{}, &skillHold{message: fmt.Sprintf("%s stays on this machine: folder contains symlinks or special files", item.Name)}
	}
	hasSkillMD := false
	for _, f := range tree.Files {
		if filepath.ToSlash(f.Rel) == "SKILL.md" {
			hasSkillMD = true
		}
		if utf8.Valid(f.Bytes) {
			txt := string(f.Bytes)
			if _, found := secret.FirstLine(txt); found || secret.InScript(txt) {
				return catalog.NewProposal{}, &skillHold{
					isSecret: true,
					message:  fmt.Sprintf("%s stays on this machine: holds what looks like a secret; remove the secret first", item.Name),
					digest:   tree.Digest(),
				}
			}
		}
	}
	if !hasSkillMD {
		return catalog.NewProposal{}, &skillHold{message: fmt.Sprintf("%s stays on this machine: missing SKILL.md", item.Name)}
	}
	if item.Blocked != "" {
		return catalog.NewProposal{}, &skillHold{message: fmt.Sprintf("%s stays on this machine: %s", item.Name, item.Blocked)}
	}
	slug, err := kernel.NewSlug(item.Name)
	if err != nil {
		return catalog.NewProposal{}, &skillHold{message: fmt.Sprintf("%s stays on this machine: %v", item.Name, err)}
	}
	sorted := slices.Clone(tree.Files)
	slices.SortFunc(sorted, func(a, b store.TreeFile) int {
		return strings.Compare(filepath.ToSlash(a.Rel), filepath.ToSlash(b.Rel))
	})
	key := SkillProposalKey(item.Key, slug.String(), sorted)
	files := make([]catalog.ProposalFile, 0, len(sorted))
	sizes := make([]int, 0, len(sorted))
	for _, f := range sorted {
		sizes = append(sizes, len(f.Bytes))
		files = append(files, catalog.ProposalFile{
			Path:       filepath.ToSlash(f.Rel),
			Content:    base64.StdEncoding.EncodeToString(f.Bytes),
			Executable: f.Executable,
		})
	}
	p := catalog.NewProposal{
		Key:   key,
		Kind:  catalog.ProposalSkill,
		Name:  slug.String(),
		Files: files,
		Found: cleanProposalFound(item.Shown),
	}
	if chkErr := catalog.CheckProposal(p, sizes); chkErr != nil {
		return catalog.NewProposal{}, &skillHold{message: fmt.Sprintf("%s can't go to the hub (%v), so it stays on this machine", item.Name, chkErr)}
	}
	return p, nil
}

// QueueNewSkills scans unmanaged owner skills on this machine, queues up to
// maxSkillReturnPerPass secret-clean, non-tool skills into paths.Outbox, and
// updates skills-returned.json (0600) only when the handled key set changes.
func QueueNewSkills(paths Paths, cfg Config, state State, now uint64) SkillReturnResult {
	var out SkillReturnResult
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
	ledgerFile := filepath.Join(filepath.Dir(paths.State), skillReturnLedgerName)
	before, lErr := readReturnLedgerStrict(paths, ledgerFile)
	if lErr != nil {
		out.Held = append(out.Held, lErr.Error())
		return out
	}
	present := make(map[string]struct{})
	skippedByCap := false

	srcs := store.Sources{Home: paths.Home, Knowledge: knowledge}
	items := store.ScanSkillsForMachine(srcs, nil, store.DefaultRules(), placements.Keep, cfg.Machine)
	for _, item := range items {
		if item.Kept || item.Place.Kind == store.PlaceTool || item.Place.Kind == store.PlaceClaudePlugin || item.Place.Kind == store.PlaceCodexSystem {
			continue
		}
		if isOutsideSkillSameAsStore(paths.Home, knowledge, item) {
			continue
		}
		prop, hold := ProposalForSkill(paths.Home, item, false)
		if hold != nil {
			if hold.isSecret {
				hk := skillHeldKey(item.Key, hold.message, hold.digest)
				present[hk] = struct{}{}
				if _, seen := before[hk]; !seen {
					out.Held = append(out.Held, hold.message)
				}
			}
			continue
		}
		k := prop.Key
		if _, seen := before[k]; seen {
			present[k] = struct{}{}
			continue
		}
		if len(out.Queued) >= maxSkillReturnPerPass {
			skippedByCap = true
			continue
		}
		if qErr := QueueOutbox(paths.Outbox, prop, now); qErr != nil {
			out.Held = append(out.Held, fmt.Sprintf("%s wasn't queued for the hub: %v", item.Name, qErr))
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

const skillProposeUsage = `usage:
  mxtp skills propose [--allow-tool] [--json]
  mxtp skills propose <name|key> [--allow-tool] [--dry-run] [--json]
  mxtp skills propose --all [--allow-tool] [--dry-run] [--json]`

// RunSkillsProposeCLI runs `mxtp skills propose [name|key|--all] [--allow-tool] [--dry-run] [--json]`
// against the paired hub using client.toml.
func RunSkillsProposeCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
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
			writeLine(stdout, skillProposeUsage)
			return nil
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("%s isn't an option here", arg)
			}
			if target != "" {
				return errors.New("give at most one skill name or key")
			}
			target = arg
		}
	}
	if allFlag && target != "" {
		return errors.New("say either a skill name/key or --all, not both")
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
	allItems := store.ScanSkillsForMachine(srcs, nil, store.DefaultRules(), keep, cfg.Machine)
	var items []store.OutsideSkill
	for _, it := range allItems {
		if !it.Kept {
			items = append(items, it)
		}
	}
	ledgerFile := filepath.Join(filepath.Dir(paths.State), skillReturnLedgerName)
	ledger, lErr := readReturnLedgerStrict(paths, ledgerFile)
	if lErr != nil {
		return lErr
	}
	reviewURL := strings.TrimRight(cfg.Hub, "/") + "/skills#skill-proposals"

	if target == "" && !allFlag {
		var rendered []map[string]any
		for _, item := range items {
			p, hold := ProposalForSkill(paths.Home, item, allowTool)
			var toolOwner any
			if item.Place.Kind == store.PlaceTool {
				if tn := store.FormatToolName(item.Place.Tool); tn != "" {
					toolOwner = tn
				} else {
					toolOwner = "a tool"
				}
			}
			row := map[string]any{
				"key":        item.Key,
				"name":       item.Name,
				"shown":      item.Shown,
				"tool_owner": toolOwner,
				"importable": hold == nil,
			}
			if hold != nil {
				row["blocked"] = hold.message
			} else {
				_, sent := ledger[p.Key]
				row["already_proposed"] = sent
				row["proposal_key"] = p.Key
			}
			rendered = append(rendered, row)
		}
		if jsonFlag {
			return writePrettyJSON(stdout, map[string]any{"skills": rendered, "review_url": reviewURL})
		}
		if len(items) == 0 {
			writeLine(stdout, "No outside skills found on this machine.")
			return nil
		}
		for _, item := range items {
			writeFmt(stdout, "%s  %s\n", item.Name, item.Shown)
		}
		return nil
	}

	var selected []store.OutsideSkill
	if allFlag {
		selected = items
	} else {
		for _, item := range items {
			if item.Name == target || item.Key == target || item.Shown == target {
				selected = append(selected, item)
			}
		}
		if len(selected) == 0 {
			return fmt.Errorf("no outside skill matching %q was found on this machine", target)
		}
	}

	var staged []map[string]any
	ledgerChanged := false
	for _, item := range selected {
		p, hold := ProposalForSkill(paths.Home, item, allowTool)
		if hold != nil {
			if !allFlag {
				return errors.New(hold.message)
			}
			writeFmt(stderr, "skipped %s: %s\n", item.Name, hold.message)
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

func snapshotReport(paths Paths, cfg Config, state State, now uint64) catalog.Report {
	managed := []string{paths.Sources, paths.BuiltinSkills, paths.BuiltinT3Themes}
	managed = append(managed, cfg.AdoptRoots(paths.Home)...)
	protoVer := catalog.ProtocolVersion
	clientVer := CurrentVersion()
	return catalog.Report{
		Release:                 state.LastApplied,
		At:                      now,
		Harnesses:               BuildHarnessReports(paths.Home, paths.Sources, managed, MCPNotes{}),
		ProtocolVersion:         &protoVer,
		ClientVersion:           &clientVer,
		LastHubOKAt:             state.LastHubOKAt,
		LastContactError:        state.LastContactError,
		Outside:                 BuildOutsideSkills(paths.Home, managed),
		T3OverlayEnabled:        IsT3OverlayEnabledReport(paths),
		MemoryOutside:           BuildOutsideMemorySummaries(paths, cfg, state),
		CookieDomainsDiscovered: BuildDiscoveredCookieDomains(paths.Home, cfg),
		AgentsDiscovered:        BuildDiscoveredAgents(paths.Home, cfg),
	}
}
