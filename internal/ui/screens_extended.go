package ui

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/hubapi"
)

// ---------------------------------------------------------------- Work Board (/board)

func (c *buildContext) buildBoard(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "board", "Board", "")
	activeTab := c.tab
	if activeTab != "running" && activeTab != "done" {
		activeTab = "needs"
	}

	var needsThreads, runningThreads, doneThreads []coreui.BoardThreadSummary
	type readerSource struct {
		machineID string
		threadID  string
		title     string
		machine   string
		project   string
		status    string
		snippet   string
		ctxRef    *board.ThreadContextRef
		previews  []board.PreviewRef
		choices   []string
	}
	sources := map[string]readerSource{}

	if c.live && c.state != nil && c.state.Board != nil {
		reports := c.state.Board.ListReports()
		for _, rep := range reports {
			projByID := map[string]string{}
			for _, p := range rep.Projects {
				projByID[p.ProjectID] = p.Title
			}
			for _, need := range rep.WaitingOnYou {
				id := need.ThreadID
				if id == "" {
					id = need.ID
				}
				needsThreads = append(needsThreads, coreui.BoardThreadSummary{
					ID:          id,
					Title:       need.Headline,
					Machine:     need.MachineName,
					Project:     need.ProjectTitle,
					Status:      "Needs you",
					StatusTone:  coreui.ToneAccent,
					Preview:     need.ContextSnippet,
					UpdatedUnix: parseRFC3339Unix(need.UpdatedAt),
					Unread:      true,
					Route:       "/board?tab=needs&thread=" + url.QueryEscape(id),
				})
				sources[id] = readerSource{
					machineID: need.MachineID,
					threadID:  need.ThreadID,
					title:     need.Headline,
					machine:   need.MachineName,
					project:   need.ProjectTitle,
					status:    "Needs you",
					snippet:   need.ContextSnippet,
					ctxRef:    need.ContextRef,
					previews:  need.Previews,
					choices:   need.Choices,
				}
			}
			for _, th := range rep.Threads {
				proj := projByID[th.ProjectID]
				if proj == "" {
					proj = th.ProjectID
				}
				snippet := ""
				if th.LastAssistantSnippet != nil {
					snippet = *th.LastAssistantSnippet
				}
				summary := coreui.BoardThreadSummary{
					ID:          th.ThreadID,
					Title:       th.Title,
					Machine:     rep.MachineName,
					Project:     proj,
					Status:      string(th.Status),
					StatusTone:  coreui.ToneLive,
					Preview:     snippet,
					UpdatedUnix: parseRFC3339Unix(th.UpdatedAt),
					Route:       "/board?tab=running&thread=" + url.QueryEscape(th.ThreadID),
				}
				runningThreads = append(runningThreads, summary)
				if _, exists := sources[th.ThreadID]; !exists {
					sources[th.ThreadID] = readerSource{
						machineID: rep.MachineID,
						threadID:  th.ThreadID,
						title:     th.Title,
						machine:   rep.MachineName,
						project:   proj,
						status:    string(th.Status),
						snippet:   snippet,
						ctxRef:    th.ContextRef,
						previews:  th.Previews,
					}
				}
			}
			for _, d := range rep.RecentDone {
				proj := projByID[d.ProjectID]
				if proj == "" {
					proj = d.ProjectID
				}
				notes := ""
				if d.Notes != nil {
					notes = *d.Notes
				}
				doneThreads = append(doneThreads, coreui.BoardThreadSummary{
					ID:         d.ID,
					Title:      d.Title,
					Machine:    rep.MachineName,
					Project:    proj,
					Status:     "Done",
					StatusTone: coreui.ToneNeutral,
					Preview:    notes,
					Route:      "/board?tab=done&thread=" + url.QueryEscape(d.ID),
				})
				if _, exists := sources[d.ID]; !exists {
					sources[d.ID] = readerSource{
						machineID: rep.MachineID,
						threadID:  d.ID,
						title:     d.Title,
						machine:   rep.MachineName,
						project:   proj,
						status:    "Done",
						snippet:   notes,
					}
				}
			}
		}
	}

	var activeList []coreui.BoardThreadSummary
	switch activeTab {
	case "running":
		activeList = runningThreads
	case "done":
		activeList = doneThreads
	default:
		activeList = needsThreads
	}

	selectedID := c.threadID
	if selectedID == "" && len(activeList) > 0 {
		selectedID = activeList[0].ID
	}

	var reader *coreui.BoardReader
	if src, ok := sources[selectedID]; ok {
		var msgs []coreui.BoardMessage
		var previewURL string
		for _, pv := range src.previews {
			if fn, ok := pv.Filename(); ok && fn != "" && c.hubURL != "" {
				previewURL = fmt.Sprintf("%s/board/preview/%s/%s", c.hubURL, url.PathEscape(src.machineID), url.PathEscape(fn))
				break
			}
		}
		if src.ctxRef != nil && c.state != nil && c.state.Board != nil {
			if tc, err := c.state.Board.ReadContext(src.machineID, src.ctxRef.SHA256); err == nil && tc != nil {
				for i, m := range tc.Messages {
					bm := coreui.BoardMessage{
						ID:            m.ID,
						Role:          m.Role,
						TimestampUnix: parseRFC3339Unix(m.CreatedAt),
						Markdown:      coreui.ParseMarkdown(m.Text),
					}
					if i == len(tc.Messages)-1 && previewURL != "" {
						bm.HTMLPreviewURL = previewURL
					}
					msgs = append(msgs, bm)
				}
			}
		}
		if len(msgs) == 0 && src.snippet != "" {
			msgs = append(msgs, coreui.BoardMessage{
				ID:             "snippet",
				Role:           "assistant",
				Markdown:       coreui.ParseMarkdown(src.snippet),
				HTMLPreviewURL: previewURL,
			})
		}
		var actions []coreui.Action
		for i, ch := range src.choices {
			actions = append(actions, coreui.Action{
				ID:      "board_reply",
				Label:   ch,
				Kind:    coreui.ActionMutate,
				Target:  src.threadID,
				Payload: map[string]string{"machine_id": src.machineID, "thread_id": src.threadID, "message": ch},
				Tone:    choiceTone(i),
			})
		}
		if previewURL != "" {
			actions = append(actions, coreui.Action{
				ID:     "open-preview",
				Label:  "Open preview in browser",
				Kind:   coreui.ActionOpenExternal,
				Target: previewURL,
			})
		}
		reader = &coreui.BoardReader{
			ThreadID: src.threadID,
			Title:    src.title,
			Machine:  src.machine,
			Project:  src.project,
			Status:   src.status,
			Messages: msgs,
			Actions:  actions,
		}
	}

	s.Board = &coreui.BoardScreen{
		Tabs: []coreui.Tab{
			{ID: "needs", Label: "Needs you", Route: "/board?tab=needs", Count: len(needsThreads), Active: activeTab == "needs"},
			{ID: "running", Label: "Running", Route: "/board?tab=running", Count: len(runningThreads), Active: activeTab == "running"},
			{ID: "done", Label: "Done", Route: "/board?tab=done", Count: len(doneThreads), Active: activeTab == "done"},
		},
		SelectedID:       selectedID,
		Threads:          activeList,
		Reader:           reader,
		ReplyPlaceholder: "Reply to thread…",
	}
	return s
}

func choiceTone(idx int) coreui.ActionTone {
	if idx == 0 {
		return coreui.ActionTonePrimary
	}
	return coreui.ActionToneDefault
}

func parseRFC3339Unix(raw string) int64 {
	if raw == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Unix()
	}
	return 0
}

// ---------------------------------------------------------------- Cookies (/cookies)

func (c *buildContext) cookiesKeptCount() int {
	if !c.live || c.state == nil || c.state.Cookies == nil {
		return 0
	}
	idx, err := c.state.Cookies.Index()
	if err != nil {
		return 0
	}
	return len(idx.Policy.Rules)
}

func (c *buildContext) buildCookies(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "cookies", "Cookies", "cookies")
	if !c.live || c.state == nil || c.state.Cookies == nil {
		s.CountLabel = countLabel(0, "site", "sites")
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "cookies-offline",
			Title:     "Browser sign-ins",
			Stripe:    "cookies",
			EmptyText: "Connect to your hub to manage browser sign-ins.",
		})
		return s
	}

	idx, idxErr := c.state.Cookies.Index()
	if idxErr != nil {
		idx = cookies.NewCookieIndex()
	}
	s.CountLabel = countLabel(len(idx.Policy.Rules), "site", "sites")

	toggleLabel := "Turn on"
	nextEnable := "true"
	if c.cookiesOn {
		toggleLabel = "Turn off"
		nextEnable = "false"
	} else {
		s.Banners = append(s.Banners, coreui.Banner{
			Tone:  coreui.ToneWarn,
			Title: "Browser sign-ins are turned off",
			Body:  "Turn on Cookies to sync selected browser sign-ins across your paired machines.",
			Actions: []coreui.Action{{
				ID:                 "cookies_toggle",
				Label:              "Turn on",
				Kind:               coreui.ActionMutate,
				Payload:            map[string]string{"enabled": "true"},
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			}},
		})
	}

	modeStr := string(idx.Policy.Mode)
	if modeStr == "" {
		modeStr = string(cookies.ModeAllowlist)
	}

	s.HeaderActions = []coreui.Action{
		{
			ID:                 "cookies_toggle",
			Label:              toggleLabel,
			Kind:               coreui.ActionMutate,
			Payload:            map[string]string{"enabled": nextEnable},
			RequiresEditUnlock: true,
		},
	}
	if c.cookiesOn || len(idx.Policy.Rules) > 0 {
		s.HeaderActions = append(s.HeaderActions, coreui.Action{
			ID:                 "cookies_revoke_all",
			Label:              "Revoke all",
			Kind:               coreui.ActionMutate,
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        "Revoke all synced browser cookies and empty the hub vault?",
		})
	}

	s.Sections = append(s.Sections, coreui.Section{
		ID:     "cookies-mode",
		Title:  "Sync policy",
		Stripe: "cookies",
		Form: &coreui.Form{
			ID:                 "cookies-mode-form",
			SubmitLabel:        "Save mode",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "cookies_mode",
				Label:              "Save mode",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{
					Name:  "mode",
					Label: "Mode",
					Kind:  coreui.FieldSegmented,
					Value: modeStr,
					Options: []coreui.FieldOption{
						{Value: string(cookies.ModeAllowlist), Label: "Only kept sites"},
						{Value: string(cookies.ModeBlocklist), Label: "All except blocked"},
					},
				},
			},
		},
	})

	// Sites list + add site form.
	var siteRows []coreui.ListRow
	for _, r := range idx.Policy.Rules {
		siteRows = append(siteRows, coreui.ListRow{
			ID:     "site-" + r.Pattern,
			Title:  r.Pattern,
			Stripe: "cookies",
			Badges: []coreui.Badge{{Label: string(r.Verdict), Tone: coreui.ToneLive}},
			Actions: []coreui.Action{{
				ID:                 "cookies_site_remove",
				Label:              "Remove",
				Kind:               coreui.ActionMutate,
				Target:             r.Pattern,
				Payload:            map[string]string{"domain": r.Pattern},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
			}},
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "cookies-sites",
		Title:     "Sites",
		Count:     len(siteRows),
		Stripe:    "cookies",
		Rows:      siteRows,
		EmptyText: "No sites configured.",
		Form: &coreui.Form{
			ID:                 "cookies-add-site",
			Title:              "Add site",
			SubmitLabel:        "Add site",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "cookies_site_add",
				Label:              "Add site",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "domain", Label: "Domain", Kind: coreui.FieldText, Placeholder: "example.com", Required: true},
			},
		},
	})

	// Machine roles.
	var mRows []coreui.ListRow
	if c.state.Writer != nil && c.state.Writer.Clients != nil {
		for _, cl := range c.state.Writer.Clients.List() {
			role := string(cookies.RoleOff)
			if ms, ok := idx.Machines[cl.ID]; ok && ms.Role != "" {
				role = string(ms.Role)
			}
			mRows = append(mRows, coreui.ListRow{
				ID:     cl.ID,
				Title:  cl.Machine,
				Badges: []coreui.Badge{{Label: role, Tone: coreui.ToneNeutral}},
				Route:  "/machines",
			})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "cookies-machines",
		Title:     "Machines",
		Count:     len(mRows),
		Rows:      mRows,
		EmptyText: "No paired machines.",
	})
	return s
}

// ---------------------------------------------------------------- Machines (/machines)

func (c *buildContext) buildMachines(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Machines", "")
	if !c.live || c.state == nil || c.state.Writer == nil {
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "machines-offline",
			Title:     "Machines",
			EmptyText: "Connect to your hub to view paired machines.",
		})
		return s
	}
	s.HeaderActions = []coreui.Action{
		{
			ID:                 "pair_code_create",
			Label:              "Pair machine",
			Kind:               coreui.ActionMutate,
			Tone:               coreui.ActionTonePrimary,
			RequiresEditUnlock: true,
		},
	}

	clients := c.state.Writer.Clients.List()
	s.CountLabel = countLabel(len(clients), "machine", "machines")
	rows := make([]coreui.ListRow, 0, len(clients))
	for _, cl := range clients {
		tone := coreui.ToneNeutral
		status := "Synced"
		if cl.Report != nil && len(cl.Report.Problems) > 0 {
			tone = coreui.ToneProblem
			status = countLabel(len(cl.Report.Problems), "fault", "faults")
		} else if cl.NeedsNewerClient() {
			tone = coreui.ToneWarn
			status = "Update available"
		}
		meta := ""
		if cl.ClientVersion != nil && *cl.ClientVersion != "" {
			meta = "v" + strings.TrimPrefix(*cl.ClientVersion, "v")
		}
		rows = append(rows, coreui.ListRow{
			ID:         cl.ID,
			Title:      cl.Machine,
			Subtitle:   cl.User,
			Meta:       meta,
			StatusTone: tone,
			Badges:     []coreui.Badge{{Label: status, Tone: tone}},
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "machines-list",
		Title:     "Paired machines",
		Rows:      rows,
		EmptyText: "No machines paired yet.",
	})
	return s
}

// ---------------------------------------------------------------- Agents (/agents)

func (c *buildContext) buildAgentsRoute(normPath string, segs []string, qVals url.Values) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildAgentsList(normPath), nil
	}
	if len(segs) == 2 {
		slug := segs[1]
		ws, found := c.findWorkspace(slug)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: agent %s", ErrNotFound, slug)
		}
		return c.buildAgentDetail(normPath, ws, qVals.Get("tab")), nil
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) findWorkspace(slug string) (coreagents.WorkspaceView, bool) {
	for _, ws := range c.cat.Workspaces {
		if string(ws.Config.Slug) == slug {
			return ws, true
		}
	}
	return coreagents.WorkspaceView{}, false
}

func (c *buildContext) buildAgentsList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Agents", "")
	s.CountLabel = countLabel(len(c.cat.Workspaces), "workspace", "workspaces")
	var rows []coreui.ListRow
	for _, ws := range c.cat.Workspaces {
		title := ws.Config.DisplayName
		if title == "" {
			title = string(ws.Config.Slug)
		}
		if !matchesQuery(c.query, title, string(ws.Config.Slug), ws.Config.Provider.ID()) {
			continue
		}
		rows = append(rows, coreui.ListRow{
			ID:          string(ws.Config.Slug),
			Title:       title,
			Subtitle:    ws.Config.Provider.ID(),
			AvatarColor: ws.Config.AvatarColor,
			Badges:      []coreui.Badge{{Label: string(ws.Config.Mode), Tone: coreui.ToneNeutral}},
			Route:       "/agents/" + url.PathEscape(string(ws.Config.Slug)),
		})
	}
	var emptyActions []coreui.Action
	if len(rows) == 0 {
		if c.hubURL != "" {
			emptyActions = []coreui.Action{{
				ID:     "connect-agent",
				Label:  "Connect agent",
				Kind:   coreui.ActionOpenExternal,
				Target: c.hubURL + "/agents?connect=1",
				Tone:   coreui.ActionTonePrimary,
			}}
		} else {
			emptyActions = []coreui.Action{{
				ID:    "open-machines",
				Label: "Pair machine",
				Kind:  coreui.ActionNavigate,
				Route: "/machines",
				Tone:  coreui.ActionTonePrimary,
			}}
		}
	}
	secCount := 0
	if c.query != "" {
		secCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "agents-list",
		Title:     "Agent workspaces",
		Count:     secCount,
		Rows:      rows,
		Actions:   emptyActions,
		EmptyText: "No agent workspaces connected.",
	})
	return s
}

func (c *buildContext) buildAgentDetail(normPath string, ws coreagents.WorkspaceView, tab string) coreui.Screen {
	title := ws.Config.DisplayName
	if title == "" {
		title = string(ws.Config.Slug)
	}
	slug := string(ws.Config.Slug)
	s := c.baseScreen(normPath, "detail", title, "")
	s.IsDetailTitle = true
	s.BackRoute = "/agents"
	if tab == "" {
		tab = "instructions"
	}
	base := "/agents/" + url.PathEscape(slug)
	s.Tabs = []coreui.Tab{
		{ID: "instructions", Label: "Instructions", Route: base + "?tab=instructions", Active: tab == "instructions"},
		{ID: "memory", Label: "Memory", Route: base + "?tab=memory", Count: len(ws.Memory), Active: tab == "memory"},
		{ID: "skills", Label: "Skills", Route: base + "?tab=skills", Count: len(ws.Config.Skills), Active: tab == "skills"},
		{ID: "routines", Label: "Routines", Route: base + "?tab=routines", Count: len(ws.Routines), Active: tab == "routines"},
		{ID: "mcp", Label: "MCP", Route: base + "?tab=mcp", Active: tab == "mcp"},
	}

	if c.live {
		if ws.Config.Provider != coreagents.ProviderDot {
			nextMode := string(coreagents.SyncModeTwoWay)
			modeLabel := "Enable two-way sync"
			modePayload := map[string]string{"slug": slug, "mode": nextMode, "confirm": "true"}
			modeConfirm := fmt.Sprintf("Enable two-way sync for %q? Edits on this hub can be pushed to your machines.", title)
			if ws.Config.Mode == coreagents.SyncModeTwoWay {
				nextMode = string(coreagents.SyncModeBackup)
				modeLabel = "Switch to backup only"
				modePayload = map[string]string{"slug": slug, "mode": nextMode}
				modeConfirm = ""
			}
			s.HeaderActions = append(s.HeaderActions, coreui.Action{
				ID:                 "agent_mode",
				Label:              modeLabel,
				Kind:               coreui.ActionMutate,
				Target:             slug,
				Payload:            modePayload,
				RequiresEditUnlock: true,
				ConfirmText:        modeConfirm,
			})
		}
		s.HeaderActions = append(s.HeaderActions, coreui.Action{
			ID:                 "agent_disconnect",
			Label:              "Disconnect",
			Kind:               coreui.ActionMutate,
			Target:             slug,
			Payload:            map[string]string{"slug": slug},
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        fmt.Sprintf("Disconnect agent workspace %q?", title),
		})
	}

	switch tab {
	case "memory":
		rows := make([]coreui.ListRow, 0, len(ws.Memory))
		for _, f := range ws.Memory {
			rows = append(rows, coreui.ListRow{ID: f.RelPath, Title: f.Name, Subtitle: f.RelPath})
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-memory", Title: "Memory", Count: len(rows), Rows: rows, EmptyText: "No memory files."})
	case "skills":
		rows := make([]coreui.ListRow, 0, len(ws.Config.Skills))
		for _, sk := range ws.Config.Skills {
			rows = append(rows, coreui.ListRow{ID: string(sk), Title: string(sk)})
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-skills", Title: "Skills", Count: len(rows), Rows: rows, EmptyText: "No skills attached."})
	case "routines":
		rows := make([]coreui.ListRow, 0, len(ws.Routines))
		for _, f := range ws.Routines {
			rows = append(rows, coreui.ListRow{ID: f.RelPath, Title: f.Name, Subtitle: f.RelPath})
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-routines", Title: "Routines", Count: len(rows), Rows: rows, EmptyText: "No routines."})
	case "mcp":
		md := ""
		if ws.MCPServers != nil {
			md = string(ws.MCPServers.Body.Raw())
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-mcp", Title: "MCP servers", Markdown: coreui.ParseMarkdown(md), EmptyText: "No MCP servers recorded."})
	default:
		md := ""
		if ws.Instructions != nil {
			md = string(ws.Instructions.Body.Raw())
		}
		s.Sections = append(s.Sections, coreui.Section{ID: "agent-instructions", Title: "Instructions", Markdown: coreui.ParseMarkdown(md), EmptyText: "No instructions file."})
	}
	return s
}

// ---------------------------------------------------------------- Routines (/routines)

func (c *buildContext) buildRoutinesRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildRoutinesList(normPath), nil
	}
	if len(segs) == 2 {
		slug := segs[1]
		for _, r := range c.cat.Routines {
			if string(r.Config.Slug) == slug {
				return c.buildRoutineDetail(normPath, r), nil
			}
		}
		return coreui.Screen{}, fmt.Errorf("%w: routine %s", ErrNotFound, slug)
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) buildRoutinesList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Routines", "")
	s.CountLabel = countLabel(len(c.cat.Routines), "routine", "routines")
	var rows []coreui.ListRow
	for _, r := range c.cat.Routines {
		title := r.Config.EffectiveTitle()
		if !matchesQuery(c.query, title, string(r.Config.Slug), r.Config.Project) {
			continue
		}
		tone := coreui.ToneNeutral
		state := "Off"
		if r.Config.Enabled {
			tone = coreui.ToneLive
			state = "Active"
		}
		rows = append(rows, coreui.ListRow{
			ID:         string(r.Config.Slug),
			Title:      title,
			Subtitle:   r.Config.Project,
			StatusTone: tone,
			Badges:     []coreui.Badge{{Label: state, Tone: tone}, {Label: r.Config.Source.DisplayName(), Tone: coreui.ToneNeutral}},
			Route:      "/routines/" + url.PathEscape(string(r.Config.Slug)),
		})
	}
	var emptyActions []coreui.Action
	if len(rows) == 0 {
		if c.hubURL != "" {
			emptyActions = []coreui.Action{{
				ID:     "configure-routines",
				Label:  "Configure backups",
				Kind:   coreui.ActionOpenExternal,
				Target: c.hubURL + "/routines#t3-backup-settings",
				Tone:   coreui.ActionTonePrimary,
			}}
		} else {
			emptyActions = []coreui.Action{{
				ID:    "open-machines",
				Label: "Open Machines",
				Kind:  coreui.ActionNavigate,
				Route: "/machines",
				Tone:  coreui.ActionTonePrimary,
			}}
		}
	}
	secCount := 0
	if c.query != "" {
		secCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "routines-list",
		Title:     "Routines",
		Count:     secCount,
		Rows:      rows,
		Actions:   emptyActions,
		EmptyText: "No routines backed up.",
	})
	return s
}

func (c *buildContext) buildRoutineDetail(normPath string, r coreroutines.RoutineView) coreui.Screen {
	s := c.baseScreen(normPath, "detail", r.Config.EffectiveTitle(), "")
	s.IsDetailTitle = true
	s.BackRoute = "/routines"
	prompt := ""
	if r.Prompt != nil {
		prompt = r.Prompt.Body.Raw()
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "routine-prompt",
		Title:       "Prompt",
		Description: r.Config.Source.DisplayName(),
		Markdown:    coreui.ParseMarkdown(prompt),
		EmptyText:   "No prompt recorded.",
	})
	return s
}

// ---------------------------------------------------------------- Artifacts (/artifacts)

func (c *buildContext) listArtifacts() []artifacts.Artifact {
	if c.live && c.state != nil && c.state.Artifacts != nil {
		if list, err := c.state.Artifacts.List(false); err == nil {
			return list
		}
	}
	return c.localArts
}

func (c *buildContext) buildArtifactsRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildArtifactsList(normPath), nil
	}
	if len(segs) == 2 {
		slug := segs[1]
		for _, a := range c.listArtifacts() {
			if string(a.Slug) == slug {
				return c.buildArtifactDetail(normPath, a), nil
			}
		}
		return coreui.Screen{}, fmt.Errorf("%w: artifact %s", ErrNotFound, slug)
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) artifactExternalURL(slug string) string {
	if c.hubURL != "" {
		return c.hubURL + "/a/" + url.PathEscape(slug) + "/"
	}
	return "/a/" + url.PathEscape(slug) + "/"
}

func (c *buildContext) buildArtifactsList(normPath string) coreui.Screen {
	list := c.listArtifacts()
	s := c.baseScreen(normPath, "list", "Artifacts", "")
	s.CountLabel = countLabel(len(list), "artifact", "artifacts")
	if !c.artifactsOn {
		var bannerActions []coreui.Action
		if c.live {
			bannerActions = []coreui.Action{{
				ID:                 "settings_save",
				Label:              "Enable Artifacts",
				Kind:               coreui.ActionMutate,
				Target:             "/artifacts",
				Payload:            map[string]string{"artifacts": "true"},
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			}}
		} else {
			bannerActions = []coreui.Action{{
				ID:    "open-settings",
				Label: "Open Settings",
				Kind:  coreui.ActionNavigate,
				Route: "/settings",
				Tone:  coreui.ActionTonePrimary,
			}}
		}
		s.Banners = append(s.Banners, coreui.Banner{
			Tone:    coreui.ToneWarn,
			Title:   "Artifacts are turned off",
			Body:    "Enable Artifacts to publish, version, and share HTML reports, diagrams, and static pages from Mixtape Hub.",
			Actions: bannerActions,
		})
	}
	var rows []coreui.ListRow
	for _, a := range list {
		title := a.Title
		if title == "" {
			title = string(a.Slug)
		}
		if !matchesQuery(c.query, title, string(a.Slug), a.Description) {
			continue
		}
		rows = append(rows, coreui.ListRow{
			ID:       string(a.Slug),
			Title:    title,
			Subtitle: a.Description,
			Badges:   []coreui.Badge{{Label: string(a.Visibility.Effective()), Tone: coreui.ToneNeutral}},
			Route:    "/artifacts/" + url.PathEscape(string(a.Slug)),
			Actions: []coreui.Action{{
				ID:     "open-artifact",
				Label:  "Open in browser",
				Kind:   coreui.ActionOpenExternal,
				Target: c.artifactExternalURL(string(a.Slug)),
			}},
		})
	}
	var emptyActions []coreui.Action
	if len(rows) == 0 {
		if c.artifactsOn {
			if c.hubURL != "" {
				emptyActions = []coreui.Action{{
					ID:     "publish-artifact",
					Label:  "Publish artifact",
					Kind:   coreui.ActionOpenExternal,
					Target: c.hubURL + "/artifacts#publish",
					Tone:   coreui.ActionTonePrimary,
				}}
			} else {
				emptyActions = []coreui.Action{{
					ID:    "open-settings",
					Label: "Open Settings",
					Kind:  coreui.ActionNavigate,
					Route: "/settings",
					Tone:  coreui.ActionTonePrimary,
				}}
			}
		} else {
			emptyActions = []coreui.Action{{
				ID:    "open-settings",
				Label: "Open Settings",
				Kind:  coreui.ActionNavigate,
				Route: "/settings",
			}}
		}
	}
	secCount := 0
	if c.query != "" {
		secCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "artifacts-list",
		Title:     "Artifacts",
		Count:     secCount,
		Rows:      rows,
		Actions:   emptyActions,
		EmptyText: "No artifacts published yet.",
	})
	return s
}

func (c *buildContext) buildArtifactDetail(normPath string, a artifacts.Artifact) coreui.Screen {
	title := a.Title
	if title == "" {
		title = string(a.Slug)
	}
	s := c.baseScreen(normPath, "detail", title, "")
	s.IsDetailTitle = true
	s.BackRoute = "/artifacts"
	s.HeaderActions = []coreui.Action{{
		ID:     "open-artifact",
		Label:  "Open in browser",
		Kind:   coreui.ActionOpenExternal,
		Target: c.artifactExternalURL(string(a.Slug)),
		Tone:   coreui.ActionTonePrimary,
	}}
	meta := fmt.Sprintf("**Slug:** `%s`\n\n**Visibility:** `%s`\n\n**Latest version:** `v%d`", a.Slug, a.Visibility.Effective(), a.Latest)
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "artifact-summary",
		Title:       title,
		Description: a.Description,
		Markdown:    coreui.ParseMarkdown(meta),
	})
	if c.live && c.state != nil && c.state.Artifacts != nil {
		if shares, err := c.state.Artifacts.Shares(a.Slug); err == nil && len(shares) > 0 {
			rows := make([]coreui.ListRow, 0, len(shares))
			for _, sh := range shares {
				rows = append(rows, coreui.ListRow{
					ID:       sh.ID,
					Title:    sh.Label,
					Subtitle: formatDay(sh.CreatedAt),
				})
			}
			s.Sections = append(s.Sections, coreui.Section{
				ID:    "artifact-shares",
				Title: "Share links",
				Count: len(rows),
				Rows:  rows,
			})
		}
	}
	return s
}

// ---------------------------------------------------------------- Settings (/settings)

func (c *buildContext) buildSettings(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "settings", "Settings", "")

	// 1. Background sync section.
	syncActions := []coreui.Action{}
	if c.live {
		if c.auth.SyncState == coreui.SyncPaused {
			syncActions = append(syncActions, coreui.Action{
				ID:                 "sync_resume",
				Label:              "Resume sync",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			})
		} else {
			syncActions = append(syncActions, coreui.Action{
				ID:                 "sync_pause",
				Label:              "Pause sync",
				Kind:               coreui.ActionMutate,
				RequiresEditUnlock: true,
			})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "sync",
		Title:       "Background sync",
		Description: c.auth.SyncLabel,
		Actions:     syncActions,
	})

	// 2. Passkey edit-unlock window section.
	unlockActions := []coreui.Action{}
	if c.auth.EditUnlocked {
		unlockActions = append(unlockActions, coreui.Action{
			ID:    "lock_edit",
			Label: "Lock edits now",
			Kind:  coreui.ActionLockEdit,
		})
	} else {
		unlockActions = append(unlockActions, coreui.Action{
			ID:    "unlock_edit",
			Label: "Unlock editing",
			Kind:  coreui.ActionUnlockEdit,
			Tone:  coreui.ActionTonePrimary,
		})
	}
	ttlVal := fmt.Sprintf("%d", c.auth.VerifyTTLSecs)
	var windowForm *coreui.Form
	if c.live {
		windowForm = &coreui.Form{
			ID:                 "passkey-window",
			SubmitLabel:        "Save window",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "passkey_window_save",
				Label:              "Save window",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{{
				Name:    "seconds",
				Label:   "Passkey verification window",
				Kind:    coreui.FieldSelect,
				Value:   ttlVal,
				Options: verifyTTLOptions(),
			}},
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:      "passkey-window",
		Title:   "Edit unlock",
		Actions: unlockActions,
		Form:    windowForm,
	})

	if !c.live || c.state == nil || c.state.Writer == nil {
		return s
	}

	// 3. Dreaming 3-way scopes.
	dreamCfg := hubapi.ReadDreamConfig(c.state.Sources.Knowledge)
	scopeOpts := []coreui.FieldOption{
		{Value: "off", Label: "Off"},
		{Value: "suggest", Label: "Suggest"},
		{Value: "on", Label: "On"},
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "dreaming",
		Title:       "Dreaming",
		InfoPopover: "Periodically consolidates memory notes, prunes stale instructions, and refines skills across your machines. Off disables consolidation; Suggest queues proposals for review; On applies updates automatically.",
		Form: &coreui.Form{
			ID:                 "dream-settings",
			SubmitLabel:        "Save dreaming",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "dream_save",
				Label:              "Save dreaming",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "memory", Label: "Memory", Kind: coreui.FieldSegmented, Value: string(dreamCfg.Scopes.Memory), Options: scopeOpts},
				{Name: "instructions", Label: "Instructions", Kind: coreui.FieldSegmented, Value: string(dreamCfg.Scopes.Instructions), Options: scopeOpts},
				{Name: "skills", Label: "Skills", Kind: coreui.FieldSegmented, Value: string(dreamCfg.Scopes.Skills), Options: scopeOpts},
			},
		},
	})

	// 4. General & opt-in feature switches (Cookies, Artifacts, Push project repos).
	st := c.state.Writer.Settings()
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "features",
		Title:       "Features",
		InfoPopover: "Push project repos after save automatically pushes git commits to your configured remote after edits in Mixtape. Browser sign-ins (Cookies) and Artifacts are optional Hub features you can turn on anytime.",
		Form: &coreui.Form{
			ID:                 "settings-save",
			SubmitLabel:        "Save settings",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "settings_save",
				Label:              "Save settings",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "push_after_save", Label: "Push project repos after save", Kind: coreui.FieldToggle, Value: boolStr(st.PushAfterSave)},
				{Name: "cookies", Label: "Browser sign-ins (Cookies)", Kind: coreui.FieldToggle, Value: boolStr(c.cookiesOn)},
				{Name: "artifacts", Label: "Artifacts", Kind: coreui.FieldToggle, Value: boolStr(c.artifactsOn)},
			},
		},
	})

	// 5. Passkeys list.
	if c.state.Writer.Signer != nil {
		keys := c.state.Writer.Signer.Keys()
		kRows := make([]coreui.ListRow, 0, len(keys))
		for _, k := range keys {
			addedBy := ""
			if k.AddedBy != nil {
				addedBy = *k.AddedBy
			}
			kRows = append(kRows, coreui.ListRow{
				ID:       k.ID,
				Title:    k.Name,
				Subtitle: addedBy,
				Meta:     formatDay(k.Added),
			})
		}
		var passkeyActions []coreui.Action
		if c.hubURL != "" {
			passkeyActions = []coreui.Action{{
				ID:     "add-passkey",
				Label:  "Add passkey",
				Kind:   coreui.ActionOpenExternal,
				Target: c.hubURL + "/settings#passkeys",
			}}
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "passkeys",
			Title:     "Passkeys",
			Count:     len(kRows),
			Rows:      kRows,
			Actions:   passkeyActions,
			EmptyText: "No passkeys enrolled.",
		})
	}

	// 6. CLI tokens list (names only, NEVER secrets).
	if c.state.Writer.Tokens != nil {
		tokens, tokErr := c.state.Writer.Tokens.List()
		if tokErr != nil {
			tokens = nil
		}
		sort.Slice(tokens, func(i, j int) bool { return tokens[i].Name < tokens[j].Name })
		tRows := make([]coreui.ListRow, 0, len(tokens))
		for _, tok := range tokens {
			tRows = append(tRows, coreui.ListRow{
				ID:    tok.ID,
				Title: tok.Name,
				Meta:  formatDay(tok.Created),
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "cli-tokens",
			Title:     "CLI tokens",
			Count:     len(tRows),
			Rows:      tRows,
			EmptyText: "No CLI tokens.",
		})
	}

	// 7. Updates section.
	updateActions := []coreui.Action{
		{
			ID:                 "check_updates",
			Label:              "Check for updates",
			Kind:               coreui.ActionMutate,
			RequiresEditUnlock: true,
		},
	}
	if c.auth.UpdateAvailable {
		updateActions = append(updateActions, coreui.Action{
			ID:                 "apply_updates",
			Label:              "Update to " + c.auth.UpdateVersion,
			Kind:               coreui.ActionMutate,
			Tone:               coreui.ActionTonePrimary,
			RequiresEditUnlock: true,
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:      "updates",
		Title:   "Updates",
		Actions: updateActions,
	})

	return s
}

func boolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}
