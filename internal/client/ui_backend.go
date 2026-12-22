package client

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/client/ui"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/store"
)

type localUIBackend struct {
	paths Paths
	http  *HubHTTPClient
}

// NewLocalUIBackend returns a ui.Backend backed by paths and httpClient.
func NewLocalUIBackend(paths Paths, httpClient *HubHTTPClient) ui.Backend {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	return &localUIBackend{paths: paths, http: httpClient}
}

func (b *localUIBackend) UIDir() string {
	return b.paths.UI
}

func (b *localUIBackend) MachineView(ctx context.Context) ui.MachineView {
	st := CollectStatus(ctx, b.paths)
	mv := ui.MachineView{
		Headline: st.Headline,
	}
	if st.MachineName != nil {
		mv.Machine = *st.MachineName
	}
	if st.HubURL != nil {
		mv.Hub = *st.HubURL
	}
	if st.AppliedUpdate != nil {
		mv.Applied = fmt.Sprintf("This machine has update %d.", *st.AppliedUpdate)
	} else {
		mv.Applied = "This machine hasn't applied an update yet."
	}
	if last, err := LoadLastUpdate(b.paths.LastUpdate); err == nil {
		if len(last.Summary) > 0 {
			mv.LastSummary = strings.Join(last.Summary, " ")
		}
		mv.Last = &ui.LastUpdateView{
			Title:    fmt.Sprintf("Update %d · %s", last.Number, formatRelativeTime(last.At, NowSecs())),
			Summary:  slices.Clone(last.Summary),
			Lines:    slices.Clone(last.Lines),
			Problems: slices.Clone(last.Problems),
		}
	}

	managed := []string{b.paths.Sources, b.paths.BuiltinSkills, b.paths.BuiltinT3Themes}
	cfg, cfgErr := LoadConfig(b.paths.Config)
	machine := ""
	if cfgErr == nil {
		managed = append(managed, cfg.AdoptRoots(b.paths.Home)...)
		machine = cfg.Machine
	}

	layouts := harness.Layouts()
	reports := BuildHarnessReports(b.paths.Home, b.paths.Sources, managed, MCPNotes{})
	for i, r := range reports {
		if !r.Present || r.Kind.IsHost() {
			continue
		}
		var flags []string
		if r.SkillsOutside > 0 {
			flags = append(flags, fmt.Sprintf("%d outside Mixtape", r.SkillsOutside))
		}
		if r.Broken > 0 {
			flags = append(flags, pluralWord(int(r.Broken), "broken link", "broken links"))
		}
		var dirs []string
		if i < len(layouts) {
			for _, rel := range layouts[i].SkillDirs {
				abs := filepath.Join(b.paths.Home, filepath.FromSlash(rel))
				if _, stErr := os.Stat(abs); stErr == nil {
					dirs = append(dirs, DisplayPath(b.paths.Home, abs))
				}
			}
		}
		mv.Agents = append(mv.Agents, ui.AgentRow{
			Name:         r.Kind.DisplayName(),
			Skills:       pluralWord(int(r.SkillsFromMixtape), "skill from Mixtape", "skills from Mixtape"),
			Flag:         strings.Join(flags, ", "),
			Instructions: formatInstructionStatus(r.Instructions),
			Dirs:         dirs,
		})
	}

	knowledgeDir := filepath.Join(b.paths.Sources, "knowledge")
	var keep catalog.Keep
	if pl, _, pErr := store.ReadPlacements(knowledgeDir); pErr == nil {
		keep = pl.Keep
	}
	srcs := store.Sources{Home: b.paths.Home, Knowledge: knowledgeDir}

	for _, sk := range BuildOutsideSkills(b.paths.Home, managed) {
		if keep.Keeps(catalog.KeepSkill, sk.Path) || (machine != "" && keep.KeepsRemote(catalog.KeepSkill, machine, sk.Path)) {
			continue
		}
		blocked := ""
		if sk.Blocked != nil {
			blocked = *sk.Blocked
		}
		mv.Found = append(mv.Found, ui.FoundRow{
			Kind:    "Skill",
			Name:    sk.Name,
			Detail:  sk.Path,
			Key:     sk.Key,
			Blocked: blocked,
		})
	}

	for _, oa := range store.OutsideSubagentsForMachine(b.paths.Home, knowledgeDir, keep, machine) {
		if oa.Kept || oa.State.Kind == store.SubagentStateSame {
			continue
		}
		blocked := ""
		if oa.State.Kind == store.SubagentStateBlocked {
			blocked = oa.State.Reason
		} else if oa.HasSecret {
			blocked = "Holds what looks like a secret; remove the secret first"
		}
		mv.Found = append(mv.Found, ui.FoundRow{
			Kind:    "Subagent",
			Name:    oa.Name,
			Detail:  oa.Shown,
			Key:     oa.Key,
			Blocked: blocked,
		})
	}

	for _, oh := range store.ScanOutsideHooks(srcs, keep, machine) {
		if oh.Kept || oh.Owner.Kind == store.HookOwnerMixtape {
			continue
		}
		matcherPart := ""
		if oh.Matcher != nil && *oh.Matcher != "" {
			matcherPart = " · " + *oh.Matcher
		}
		blocked := oh.Blocked()
		if blocked == "" && catalog.CommandHoldsSecret(oh.Command) {
			blocked = "Holds what looks like a secret; move it to an environment variable first"
		}
		mv.Found = append(mv.Found, ui.FoundRow{
			Kind:    "Hook",
			Name:    oh.Name,
			Detail:  fmt.Sprintf("%s · %s%s · %s", oh.Kind.DisplayName(), oh.Event, matcherPart, oh.Config),
			Key:     oh.Key,
			Blocked: blocked,
		})
	}

	for _, oi := range store.ScanOutsideInstructionsForMachine(srcs, keep, machine) {
		if oi.Kept {
			continue
		}
		blocked := oi.Blocked
		if blocked == "" && oi.HasSecret {
			blocked = "Holds what looks like a secret; remove the secret first"
		}
		mv.Found = append(mv.Found, ui.FoundRow{
			Kind:    "Instruction",
			Name:    oi.Kind.DisplayName(),
			Detail:  oi.Shown,
			Key:     oi.Key,
			Blocked: blocked,
		})
	}

	trustState, stateErr := LoadState(b.paths.State)
	if stateErr != nil {
		trustState = State{}
	}
	for _, om := range BuildOutsideMemorySummaries(b.paths, cfg, trustState) {
		if keep.Keeps(catalog.KeepMemory, om.Shown) || (machine != "" && keep.KeepsRemote(catalog.KeepMemory, machine, om.Shown)) {
			continue
		}
		name := om.File
		if om.Project != nil {
			name = om.Project.String() + "/" + om.File
		}
		blocked := ""
		if om.Blocked != nil {
			blocked = *om.Blocked
		} else if om.HasSecret {
			blocked = "Holds what looks like a secret; remove the secret first"
		}
		mv.Found = append(mv.Found, ui.FoundRow{
			Kind:    "Memory",
			Name:    name,
			Detail:  om.Shown,
			Key:     om.Key,
			Blocked: blocked,
		})
	}

	unpinned := store.UnpinnedForHub(knowledgeDir)
	for _, srv := range store.ScanOutsideMCP(b.paths.Home, unpinned, keep) {
		if srv.Kept {
			continue
		}
		blocked := "Import MCP servers from the hub's MCP page"
		if srv.KeyHeld {
			blocked = "Holds a secret; import from the hub's MCP page so secrets stay in the keystore"
		}
		mv.Found = append(mv.Found, ui.FoundRow{
			Kind:    "MCP server",
			Name:    srv.Name,
			Detail:  fmt.Sprintf("%s · %s · %s", srv.Kind.DisplayName(), srv.Transport.Label(), srv.File),
			Key:     "mcp:" + srv.Key,
			Blocked: blocked,
		})
	}

	mv.Totals = fmt.Sprintf("%s · %d outside Mixtape", pluralWord(len(mv.Agents), "agent", "agents"), len(mv.Found))
	return mv
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func formatInstructionStatus(status string) string {
	switch status {
	case "linked":
		return "Global instructions linked"
	case "imports":
		return "Global instructions imported"
	case "separate":
		return "Its own instructions file"
	default:
		return "No global instructions"
	}
}

func formatRelativeTime(at, now uint64) string {
	if now <= at || now-at < 60 {
		return "just now"
	}
	mins := (now - at) / 60
	if mins == 1 {
		return "1 minute ago"
	}
	if mins < 60 {
		return fmt.Sprintf("%d minutes ago", mins)
	}
	hours := mins / 60
	if hours == 1 {
		return "1 hour ago"
	}
	if hours < 24 {
		return fmt.Sprintf("%d hours ago", hours)
	}
	days := hours / 24
	if days == 1 {
		return "1 day ago"
	}
	return fmt.Sprintf("%d days ago", days)
}

func (b *localUIBackend) NextPreview(ctx context.Context) ui.NextView {
	cfg, err := LoadConfig(b.paths.Config)
	if err != nil {
		return ui.NextView{Title: "This login isn't paired with a hub."}
	}
	st, err := LoadState(b.paths.State)
	if err != nil {
		return ui.NextView{Title: "This login isn't paired with a hub."}
	}
	fetched, _ := fetchRelease(ctx, b.http, cfg, st)
	if fetched.Kind == FetchedRelease && fetched.Release != nil && (st.LastApplied == nil || *st.LastApplied != fetched.Release.Number) {
		checked, chkErr := CheckReleaseAt(*fetched.Release, st, cfg.Hub, NowSecs())
		if chkErr != nil {
			return ui.NextView{
				Title:    fmt.Sprintf("The hub's update %d is refused here.", fetched.Release.Number),
				Problems: []string{sentenceCase(chkErr.Error())},
			}
		}
		prev, pErr := PreviewManifest(ctx, b.paths, cfg, checked.Release.Manifest(), b.http)
		if pErr != nil {
			return ui.NextView{
				Title:    fmt.Sprintf("The hub has update %d, but it can't be shown yet.", fetched.Release.Number),
				Problems: []string{sentenceCase(pErr.Error())},
			}
		}
		lines := make([]string, 0, 1+len(prev.Lines))
		lines = append(lines, "mxtp applies it within a minute.")
		lines = append(lines, prev.Lines...)
		probs := make([]string, 0, len(prev.Problems))
		for _, p := range prev.Problems {
			probs = append(probs, sentenceCase(p))
		}
		return ui.NextView{
			Title:    prev.Headline,
			Lines:    lines,
			Problems: probs,
		}
	}

	reachable := fetched.Kind == FetchedRelease || fetched.Kind == FetchedNothing
	var number *uint64
	if fetched.Kind == FetchedRelease && fetched.Release != nil {
		n := fetched.Release.Number
		number = &n
	}
	trees := &HubTrees{Hub: cfg.Hub, Token: cfg.Token, HTTP: b.http}
	pass := RunPass(ctx, b.paths, cfg, st, fetched, trees, true, SystemClock())

	var title string
	switch {
	case number != nil:
		title = fmt.Sprintf("This machine has the hub's latest, update %d.", *number)
	case reachable:
		title = "The hub has no update yet."
	default:
		title = "The hub can't be reached right now."
	}
	var lines []string
	for _, l := range pass.Lines {
		if l == "Nothing to change." {
			continue
		}
		if rest, ok := strings.CutPrefix(l, "would "); ok {
			lines = append(lines, sentenceCase(rest))
		} else {
			lines = append(lines, l)
		}
	}
	probs := make([]string, 0, len(pass.Problems))
	for _, p := range pass.Problems {
		probs = append(probs, sentenceCase(p))
	}
	return ui.NextView{
		Title:    title,
		Lines:    lines,
		Problems: probs,
	}
}

func (b *localUIBackend) BringOutside(ctx context.Context, key string) (string, error) {
	prop, err := BuildProposalForKey(b.paths, key)
	if err != nil {
		return "", err
	}
	if qErr := QueueOutbox(b.paths.Outbox, prop, NowSecs()); qErr != nil {
		return "", qErr
	}
	cfg, cfgErr := LoadConfig(b.paths.Config)
	if cfgErr != nil {
		return "queued", nil //nolint:nilerr // proposal stays queued when unpaired
	}
	res := FlushOutbox(ctx, b.paths.Outbox, cfg, b.http, &OutboxBackoff{}, time.Now())
	if len(res.Sent) > 0 {
		return "sent", nil
	}
	return "queued", nil
}

func (b *localUIBackend) ListWaitingProposals() []ui.OutboxRow {
	items := ListOutbox(b.paths.Outbox)
	out := make([]ui.OutboxRow, 0, len(items))
	for _, it := range items {
		out = append(out, ui.OutboxRow{
			Key:   it.Proposal.Key,
			Kind:  it.Proposal.Kind.Word(),
			Name:  it.Proposal.Name,
			Found: it.Proposal.Found,
		})
	}
	return out
}

func (b *localUIBackend) ListHubProposals(ctx context.Context) ([]ui.HubProposalRow, error) {
	cfg, err := LoadConfig(b.paths.Config)
	if err != nil {
		return nil, err
	}
	statuses, err := b.http.ProposalStatuses(ctx, cfg.Hub, cfg.Token)
	if err != nil {
		return nil, err
	}
	out := make([]ui.HubProposalRow, 0, len(statuses))
	for _, s := range statuses {
		out = append(out, ui.HubProposalRow{
			Kind:  s.Kind.Word(),
			Name:  s.Name,
			State: string(s.State),
			Note:  s.Note,
		})
	}
	return out, nil
}

func (b *localUIBackend) FlushProposals(ctx context.Context) (string, error) {
	cfg, err := LoadConfig(b.paths.Config)
	if err != nil {
		return "", err
	}
	res := FlushOutbox(ctx, b.paths.Outbox, cfg, b.http, &OutboxBackoff{}, time.Now())
	if len(res.Sent) > 0 {
		return "sent", nil
	}
	if len(res.Refused) > 0 {
		return "", fmt.Errorf("hub refused %s: %s", res.Refused[0].Name, res.Refused[0].Why)
	}
	return "queued", nil
}

func (b *localUIBackend) RemoveProposal(key string) error {
	return RemoveOutbox(b.paths.Outbox, key)
}

func (b *localUIBackend) ListSwitches() []ui.SwitchItem {
	ov, ovErr := LoadOverrides(b.paths.Overrides)
	if ovErr != nil {
		_ = ovErr
	}
	knowledge := filepath.Join(b.paths.Sources, "knowledge")
	public := filepath.Join(b.paths.Sources, "public-skills")
	desired := ReadDesired(knowledge, public)

	var items []ui.SwitchItem
	seenSkills := make(map[string]struct{})
	for _, sk := range desired.Skills {
		seenSkills[sk.Name] = struct{}{}
		items = append(items, ui.SwitchItem{
			Kind:  "skill",
			Name:  sk.Name,
			IsOff: slices.Contains(ov.SkillsOff, sk.Name),
		})
	}
	for _, name := range ov.SkillsOff {
		if _, ok := seenSkills[name]; !ok {
			items = append(items, ui.SwitchItem{Kind: "skill", Name: name, IsOff: true})
		}
	}
	seenHooks := make(map[string]struct{})
	for _, hk := range desired.Hooks {
		name := hk.Hook.Name.String()
		seenHooks[name] = struct{}{}
		items = append(items, ui.SwitchItem{
			Kind:  "hook",
			Name:  name,
			IsOff: slices.Contains(ov.HooksOff, name),
		})
	}
	for _, name := range ov.HooksOff {
		if _, ok := seenHooks[name]; !ok {
			items = append(items, ui.SwitchItem{Kind: "hook", Name: name, IsOff: true})
		}
	}
	return items
}

func (b *localUIBackend) ToggleSwitch(kind, name string, off bool) error {
	ov, err := LoadOverrides(b.paths.Overrides)
	if err != nil {
		return err
	}
	if err := ToggleOverride(&ov, kind, name, off); err != nil {
		return err
	}
	return SaveOverrides(b.paths.Overrides, ov)
}

func (b *localUIBackend) ListProjects() (string, []ui.ProjectCheckoutRow) {
	cfg, err := LoadConfig(b.paths.Config)
	if err != nil {
		return "", nil
	}
	roots := strings.Join(cfg.ProjectRoots, ", ")
	found := FoundProjectCheckouts(b.paths, cfg)
	rows := make([]ui.ProjectCheckoutRow, 0, len(found))
	for _, co := range found {
		skills := make([]ui.ProjectSkillRow, 0, len(co.Skills))
		for _, sk := range co.Skills {
			skills = append(skills, ui.ProjectSkillRow{
				Name:        sk.Name,
				Description: sk.Description,
				RelPath:     sk.RelPath,
			})
		}
		rows = append(rows, ui.ProjectCheckoutRow{
			Name:   co.Name,
			Shown:  co.Shown,
			Skills: skills,
		})
	}
	return roots, rows
}

func (b *localUIBackend) OpenProjectSkill(project, skill string) (shown, relPath, content string, err error) {
	cfg, err := LoadConfig(b.paths.Config)
	if err != nil {
		return "", "", "", err
	}
	co, rel, text, err := OpenProjectSkill(b.paths, cfg, project, skill)
	if err != nil {
		return "", "", "", err
	}
	return co.Shown, rel, text, nil
}

func (b *localUIBackend) SaveProjectSkill(project, skill, content string) (shortSHA string, unchanged bool, err error) {
	cfg, err := LoadConfig(b.paths.Config)
	if err != nil {
		return "", false, err
	}
	res, err := SaveProjectSkill(b.paths, cfg, project, skill, content)
	if err != nil {
		return "", false, err
	}
	return res.ShortSHA, res.Unchanged, nil
}
