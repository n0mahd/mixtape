package client

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/client/ui"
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
	if last, err := LoadLastUpdate(b.paths.LastUpdate); err == nil && len(last.Summary) > 0 {
		mv.LastSummary = strings.Join(last.Summary, " ")
	}

	managed := []string{b.paths.Sources, b.paths.BuiltinSkills, b.paths.BuiltinT3Themes}
	if cfg, err := LoadConfig(b.paths.Config); err == nil {
		managed = append(managed, cfg.AdoptRoots(b.paths.Home)...)
	}

	reports := BuildHarnessReports(b.paths.Home, b.paths.Sources, managed, MCPNotes{})
	for _, r := range reports {
		if !r.Present {
			continue
		}
		var flags []string
		if r.Broken > 0 {
			flags = append(flags, fmt.Sprintf("%d broken", r.Broken))
		}
		if r.SkillsOutside > 0 {
			flags = append(flags, fmt.Sprintf("%d outside", r.SkillsOutside))
		}
		mv.Agents = append(mv.Agents, ui.AgentRow{
			Name:         r.Kind.DisplayName(),
			Skills:       fmt.Sprintf("%d from Mixtape", r.SkillsFromMixtape),
			Flag:         strings.Join(flags, ", "),
			Instructions: r.Instructions,
		})
	}

	for _, sk := range BuildOutsideSkills(b.paths.Home, managed) {
		blocked := ""
		if sk.Blocked != nil {
			blocked = *sk.Blocked
		}
		mv.Found = append(mv.Found, ui.FoundRow{
			Kind:    "skill",
			Name:    sk.Name,
			Detail:  sk.Path,
			Key:     sk.Key,
			Blocked: blocked,
		})
	}
	return mv
}

func (b *localUIBackend) NextPreview(ctx context.Context) ([]string, string) {
	cfg, err := LoadConfig(b.paths.Config)
	if err != nil {
		return nil, err.Error()
	}
	st, err := LoadState(b.paths.State)
	if err != nil {
		return nil, err.Error()
	}
	fetched, _ := fetchRelease(ctx, b.http, cfg, st)
	trees := &HubTrees{Hub: cfg.Hub, Token: cfg.Token, HTTP: b.http}
	pass := RunPass(ctx, b.paths, cfg, st, fetched, trees, true, SystemClock())
	if len(pass.Problems) > 0 {
		return pass.Lines, strings.Join(pass.Problems, "; ")
	}
	return pass.Lines, ""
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
