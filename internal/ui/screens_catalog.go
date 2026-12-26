package ui

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

// ---------------------------------------------------------------- Home (/)

func (c *buildContext) buildHome() coreui.Screen {
	s := c.baseScreen("/", "home", "Home", "")
	tiles := []coreui.Tile{
		{
			Title:     "Skills",
			Count:     len(c.cat.Skills),
			Subtitle:  "Reusable workflows",
			Route:     "/skills",
			Stripe:    "skills",
			Icon:      "skills",
			Attention: len(c.outside.Skills),
		},
		{
			Title:     "Instructions",
			Count:     len(c.cat.Instructions),
			Subtitle:  "AGENTS.md & rules",
			Route:     "/instructions",
			Stripe:    "instructions",
			Icon:      "instructions",
			Attention: len(c.outside.Instructions),
		},
		{
			Title:     "Memory",
			Count:     len(c.cat.Memory),
			Subtitle:  "Durable context",
			Route:     "/memory",
			Stripe:    "memory",
			Icon:      "memory",
			Attention: c.waitingProposalCount() + len(c.outside.ProjectNotes) + len(c.outside.StrayNotes),
		},
		{
			Title:     "Hooks",
			Count:     len(c.cat.Hooks),
			Subtitle:  "Lifecycle triggers",
			Route:     "/hooks",
			Stripe:    "hooks",
			Icon:      "hooks",
			Attention: len(c.outside.Hooks),
		},
		{
			Title:     "MCP",
			Count:     len(c.cat.MCPServers) + len(c.cat.MCPGateway),
			Subtitle:  "Tools & gateway",
			Route:     "/mcp",
			Stripe:    "mcp",
			Icon:      "mcp",
			Attention: len(c.outside.MCP),
		},
	}
	if c.cookiesOn {
		tiles = append(tiles, coreui.Tile{
			Title:    "Cookies",
			Count:    c.cookiesKeptCount(),
			Subtitle: "Browser sign-ins",
			Route:    "/cookies",
			Stripe:   "cookies",
			Icon:     "cookies",
		})
	}
	if len(c.cat.Workspaces) > 0 || c.live {
		tiles = append(tiles, coreui.Tile{
			Title:    "Agents",
			Count:    len(c.cat.Workspaces),
			Subtitle: "External workspaces",
			Route:    "/agents",
			Icon:     "agents",
		})
	}
	if len(c.cat.Routines) > 0 || c.live {
		tiles = append(tiles, coreui.Tile{
			Title:    "Routines",
			Count:    len(c.cat.Routines),
			Subtitle: "Scheduled tasks",
			Route:    "/routines",
			Icon:     "routines",
		})
	}
	if c.artifactsOn {
		tiles = append(tiles, coreui.Tile{
			Title:    "Artifacts",
			Count:    c.artifactsCount(),
			Subtitle: "Published pages",
			Route:    "/artifacts",
			Icon:     "artifacts",
		})
	}

	s.Sections = append(s.Sections, coreui.Section{
		ID:    "library",
		Title: "Library",
		Tiles: tiles,
	})

	// To review section when outside items or waiting proposals exist.
	var reviewRows []coreui.ListRow
	if propCnt := c.waitingProposalCount(); propCnt > 0 {
		reviewRows = append(reviewRows, coreui.ListRow{
			ID:         "review-proposals",
			Title:      "Machine proposals",
			Subtitle:   countLabel(propCnt, "proposal waiting", "proposals waiting"),
			Route:      "/memory/proposals",
			Stripe:     "memory",
			StatusTone: coreui.ToneWarn,
			Badges:     []coreui.Badge{{Label: fmt.Sprintf("%d", propCnt), Tone: coreui.ToneWarn}},
		})
	}
	for _, sk := range c.outside.Skills {
		reviewRows = append(reviewRows, coreui.ListRow{
			ID:       "outside-skill-" + sk.Name,
			Title:    sk.Name,
			Subtitle: "Local skill",
			Stripe:   "skills",
			Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
			Actions: []coreui.Action{{
				ID:                 "import_item",
				Label:              "Import",
				Kind:               coreui.ActionMutate,
				Target:             "skill:" + sk.Name,
				Payload:            map[string]string{"kind": "skill", "name": sk.Name, "path": sk.Path},
				RequiresEditUnlock: true,
			}},
		})
	}
	for _, inst := range c.outside.Instructions {
		label := inst.Shown
		if label == "" {
			label = inst.Path
		}
		reviewRows = append(reviewRows, coreui.ListRow{
			ID:       "outside-inst-" + inst.Key,
			Title:    label,
			Subtitle: "Local instruction",
			Stripe:   "instructions",
			Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
			Actions: []coreui.Action{{
				ID:                 "import_item",
				Label:              "Import",
				Kind:               coreui.ActionMutate,
				Target:             "instruction:" + inst.Key,
				Payload:            map[string]string{"kind": "instruction", "key": inst.Key, "path": inst.Path},
				RequiresEditUnlock: true,
			}},
		})
	}
	if len(reviewRows) > 0 {
		s.Sections = append(s.Sections, coreui.Section{
			ID:    "to-review",
			Title: "To review",
			Count: len(reviewRows),
			Rows:  reviewRows,
		})
	}

	// Get started section when library is empty.
	if len(c.cat.Skills) == 0 && len(c.cat.Instructions) == 0 && len(c.cat.Memory) == 0 {
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "get-started",
			Title:       "Get started",
			Description: "Create your first skill, instruction file, or memory note.",
			Actions: []coreui.Action{
				{ID: "new-skill", Label: "New skill", Kind: coreui.ActionNavigate, Route: "/skills/new", Tone: coreui.ActionTonePrimary},
				{ID: "open-settings", Label: "Settings", Kind: coreui.ActionNavigate, Route: "/settings"},
			},
		})
	}

	return s
}

// ---------------------------------------------------------------- Skills

func (c *buildContext) buildSkillsRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildSkillsList(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "new" {
		return c.buildSkillNewForm(normPath), nil
	}
	if len(segs) >= 3 {
		homeKey, name := segs[1], segs[2]
		sk, found := c.findSkill(homeKey, name)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: skill %s/%s", ErrNotFound, homeKey, name)
		}
		if len(segs) == 4 && segs[3] == "edit" {
			return c.buildSkillEdit(normPath, sk), nil
		}
		if len(segs) == 3 {
			return c.buildSkillDetail(normPath, sk), nil
		}
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) findSkill(homeKey, name string) (catalog.Skill, bool) {
	for _, sk := range c.cat.Skills {
		if sk.Home.Key() == homeKey && string(sk.Name) == name {
			return sk, true
		}
	}
	return catalog.Skill{}, false
}

func (c *buildContext) buildSkillsList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Skills", "skills")
	s.CountLabel = countLabel(len(c.cat.Skills), "skill", "skills")
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "new-skill", Label: "New skill", Kind: coreui.ActionNavigate, Route: "/skills/new", Tone: coreui.ActionTonePrimary},
		}
	}

	var rows []coreui.ListRow
	for _, sk := range c.cat.Skills {
		if !matchesQuery(c.query, string(sk.Name), sk.Description, sk.Home.Key()) {
			continue
		}
		badges := []coreui.Badge{{Label: sk.Home.Key(), Tone: coreui.ToneNeutral}}
		if len(sk.Flags) > 0 {
			badges = append(badges, coreui.Badge{Label: countLabel(len(sk.Flags), "flag", "flags"), Tone: coreui.ToneWarn})
		}
		if sk.Skipped != nil && *sk.Skipped != "" {
			badges = append(badges, coreui.Badge{Label: "Skipped", Tone: coreui.ToneNeutral})
		}
		route := fmt.Sprintf("/skills/%s/%s", url.PathEscape(sk.Home.Key()), url.PathEscape(string(sk.Name)))
		rows = append(rows, coreui.ListRow{
			ID:       sk.Home.Key() + "/" + string(sk.Name),
			Title:    string(sk.Name),
			Subtitle: sk.Description,
			Stripe:   "skills",
			Badges:   badges,
			Route:    route,
			Muted:    sk.Skipped != nil && *sk.Skipped != "",
		})
	}
	skillsCount := 0
	if c.query != "" || len(c.outside.Skills) > 0 {
		skillsCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "skills-list",
		Title:     "Skills",
		Count:     skillsCount,
		Stripe:    "skills",
		Rows:      rows,
		EmptyText: "No skills match.",
	})

	if len(c.outside.Skills) > 0 {
		var outRows []coreui.ListRow
		for _, sk := range c.outside.Skills {
			if !matchesQuery(c.query, sk.Name, sk.Path) {
				continue
			}
			outRows = append(outRows, coreui.ListRow{
				ID:       "outside-" + sk.Name,
				Title:    sk.Name,
				Subtitle: sk.Path,
				Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
				Actions: []coreui.Action{{
					ID:                 "import_item",
					Label:              "Import",
					Kind:               coreui.ActionMutate,
					Target:             "skill:" + sk.Name,
					Payload:            map[string]string{"kind": "skill", "name": sk.Name, "path": sk.Path},
					RequiresEditUnlock: true,
				}},
			})
		}
		if len(outRows) > 0 {
			s.Sections = append(s.Sections, coreui.Section{
				ID:    "skills-outside",
				Title: "Outside Mixtape",
				Count: len(outRows),
				Rows:  outRows,
			})
		}
	}
	return s
}

func (c *buildContext) buildSkillNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "New skill", "skills")
	s.BackRoute = "/skills"
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "skill-new-form",
		Title:  "Create skill",
		Stripe: "skills",
		Form: &coreui.Form{
			ID:                 "create-skill",
			Title:              "New skill",
			SubmitLabel:        "Create skill",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "create_skill",
				Label:              "Create skill",
				Kind:               coreui.ActionMutate,
				Target:             "private",
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Placeholder: "my-skill", Required: true},
				{
					Name:  "home",
					Label: "Home",
					Kind:  coreui.FieldSegmented,
					Value: "private",
					Options: []coreui.FieldOption{
						{Value: "private", Label: "Private"},
						{Value: "public", Label: "Public"},
					},
				},
				{Name: "description", Label: "Description", Kind: coreui.FieldText, Placeholder: "Short summary of when to use this skill"},
				{Name: "body", Label: "SKILL.md", Kind: coreui.FieldCode, Placeholder: "---\nname: my-skill\ndescription: ...\n---\n", Required: true},
			},
		},
	})
	return s
}

func (c *buildContext) buildSkillDetail(normPath string, sk catalog.Skill) coreui.Screen {
	s := c.baseScreen(normPath, "detail", string(sk.Name), "skills")
	s.IsDetailTitle = true
	s.BackRoute = "/skills"
	editRoute := fmt.Sprintf("/skills/%s/%s/edit", url.PathEscape(sk.Home.Key()), url.PathEscape(string(sk.Name)))
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-skill", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute, Tone: coreui.ActionTonePrimary},
			{
				ID:                 "delete_skill",
				Label:              "Delete",
				Kind:               coreui.ActionMutate,
				Target:             sk.Home.Key() + "/" + string(sk.Name),
				Payload:            map[string]string{"home": sk.Home.Key(), "name": string(sk.Name)},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Delete skill %q?", sk.Name),
			},
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "skill-body",
		Title:       "SKILL.md",
		Description: sk.Description,
		Stripe:      "skills",
		Markdown:    coreui.ParseMarkdown(string(sk.Body.Raw())),
	})
	if len(sk.Files) > 0 {
		rows := make([]coreui.ListRow, 0, len(sk.Files))
		for _, f := range sk.Files {
			rows = append(rows, coreui.ListRow{ID: f, Title: f})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:    "skill-files",
			Title: "Files",
			Count: len(rows),
			Rows:  rows,
		})
	}
	return s
}

func (c *buildContext) buildSkillEdit(normPath string, sk catalog.Skill) coreui.Screen {
	detailRoute := fmt.Sprintf("/skills/%s/%s", url.PathEscape(sk.Home.Key()), url.PathEscape(string(sk.Name)))
	s := c.baseScreen(normPath, "form", "Edit "+string(sk.Name), "skills")
	s.IsDetailTitle = true
	s.BackRoute = detailRoute
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "skill-edit-form",
		Title:  "SKILL.md",
		Stripe: "skills",
		Form: &coreui.Form{
			ID:                 "save-skill",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_skill",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             sk.Home.Key() + "/" + string(sk.Name),
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "home", Label: "Home", Kind: coreui.FieldText, Value: sk.Home.Key(), ReadOnly: true},
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Value: string(sk.Name), ReadOnly: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Value: string(sk.Body.Raw()), Required: true},
			},
			SecondaryActions: []coreui.Action{
				{
					ID:                 "delete_skill",
					Label:              "Delete",
					Kind:               coreui.ActionMutate,
					Target:             sk.Home.Key() + "/" + string(sk.Name),
					Payload:            map[string]string{"home": sk.Home.Key(), "name": string(sk.Name)},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Delete skill %q?", sk.Name),
				},
			},
		},
	})
	return s
}

// ---------------------------------------------------------------- Instructions

func (c *buildContext) buildInstructionsRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildInstructionsList(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "new" {
		return c.buildInstructionNewForm(normPath), nil
	}
	if len(segs) >= 3 {
		scopeKey, fileName := segs[1], segs[2]
		inst, found := c.findInstruction(scopeKey, fileName)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: instruction %s/%s", ErrNotFound, scopeKey, fileName)
		}
		if len(segs) == 4 && segs[3] == "edit" {
			return c.buildInstructionEdit(normPath, inst), nil
		}
		if len(segs) == 3 {
			return c.buildInstructionDetail(normPath, inst), nil
		}
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func scopeKeyOf(sc kernel.Scope) string {
	if sc.IsGlobal() {
		return "global"
	}
	return sc.Project.String()
}

func (c *buildContext) findInstruction(scopeKey, fileName string) (catalog.InstructionFile, bool) {
	for _, inst := range c.cat.Instructions {
		if scopeKeyOf(inst.Scope) == scopeKey && inst.FileName == fileName {
			return inst, true
		}
	}
	return catalog.InstructionFile{}, false
}

func instructionSubtitle(inst catalog.InstructionFile, scKey string) string {
	if p := strings.TrimSpace(inst.Path); p != "" && p != inst.FileName && p != scKey {
		return p
	}
	for _, line := range strings.Split(string(inst.Body.Raw()), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == "---" {
			continue
		}
		trimmed = strings.TrimLeft(trimmed, "# ")
		trimmed = strings.TrimSpace(trimmed)
		if trimmed == "" || trimmed == scKey || trimmed == inst.FileName {
			continue
		}
		runes := []rune(trimmed)
		if len(runes) > 96 {
			return string(runes[:95]) + "…"
		}
		return trimmed
	}
	return ""
}

func (c *buildContext) buildInstructionsList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Instructions", "instructions")
	s.CountLabel = countLabel(len(c.cat.Instructions), "file", "files")
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "new-instruction", Label: "New instruction", Kind: coreui.ActionNavigate, Route: "/instructions/new", Tone: coreui.ActionTonePrimary},
		}
	}

	var rows []coreui.ListRow
	for _, inst := range c.cat.Instructions {
		scKey := scopeKeyOf(inst.Scope)
		if !matchesQuery(c.query, inst.FileName, scKey, inst.Path) {
			continue
		}
		route := fmt.Sprintf("/instructions/%s/%s", url.PathEscape(scKey), url.PathEscape(inst.FileName))
		badges := []coreui.Badge{{Label: scKey, Tone: coreui.ToneNeutral}}
		if len(inst.Flags) > 0 {
			badges = append(badges, coreui.Badge{Label: countLabel(len(inst.Flags), "flag", "flags"), Tone: coreui.ToneWarn})
		}
		rows = append(rows, coreui.ListRow{
			ID:       scKey + "/" + inst.FileName,
			Title:    inst.FileName,
			Subtitle: instructionSubtitle(inst, scKey),
			Stripe:   "instructions",
			Badges:   badges,
			Route:    route,
		})
	}
	instCount := 0
	if c.query != "" || len(c.outside.Instructions) > 0 {
		instCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "instructions-list",
		Title:     "Instructions",
		Count:     instCount,
		Stripe:    "instructions",
		Rows:      rows,
		EmptyText: "No instruction files match.",
	})

	if len(c.outside.Instructions) > 0 {
		var outRows []coreui.ListRow
		for _, inst := range c.outside.Instructions {
			label := inst.Shown
			if label == "" {
				label = inst.Path
			}
			if !matchesQuery(c.query, label, inst.Path, inst.Key) {
				continue
			}
			outRows = append(outRows, coreui.ListRow{
				ID:       "outside-" + inst.Key,
				Title:    label,
				Subtitle: inst.Path,
				Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
				Actions: []coreui.Action{{
					ID:                 "import_item",
					Label:              "Import",
					Kind:               coreui.ActionMutate,
					Target:             "instruction:" + inst.Key,
					Payload:            map[string]string{"kind": "instruction", "key": inst.Key, "path": inst.Path},
					RequiresEditUnlock: true,
				}},
			})
		}
		if len(outRows) > 0 {
			s.Sections = append(s.Sections, coreui.Section{
				ID:    "instructions-outside",
				Title: "Outside Mixtape",
				Count: len(outRows),
				Rows:  outRows,
			})
		}
	}
	return s
}

func (c *buildContext) buildInstructionNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "New instruction", "instructions")
	s.BackRoute = "/instructions"
	scopeOpts := []coreui.FieldOption{{Value: "global", Label: "Global"}}
	for _, p := range c.projects {
		if slug := string(p.Project); slug != "" {
			scopeOpts = append(scopeOpts, coreui.FieldOption{Value: slug, Label: slug})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "instruction-new-form",
		Title:  "Create instruction",
		Stripe: "instructions",
		Form: &coreui.Form{
			ID:                 "create-instruction",
			Title:              "New instruction",
			SubmitLabel:        "Create instruction",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "create_instruction",
				Label:              "Create instruction",
				Kind:               coreui.ActionMutate,
				Target:             "global",
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "scope", Label: "Scope", Kind: coreui.FieldSelect, Value: "global", Options: scopeOpts},
				{Name: "file", Label: "File name", Kind: coreui.FieldText, Value: "AGENTS.md", Placeholder: "AGENTS.md", Help: "Use AGENTS.md (global or project) or CLAUDE.md (project).", Required: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Placeholder: "# Instructions\n\n", Required: true},
			},
		},
	})
	return s
}

func (c *buildContext) buildInstructionDetail(normPath string, inst catalog.InstructionFile) coreui.Screen {
	scKey := scopeKeyOf(inst.Scope)
	s := c.baseScreen(normPath, "detail", inst.FileName, "instructions")
	s.IsDetailTitle = true
	s.BackRoute = "/instructions"
	editRoute := fmt.Sprintf("/instructions/%s/%s/edit", url.PathEscape(scKey), url.PathEscape(inst.FileName))
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-instruction", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute, Tone: coreui.ActionTonePrimary},
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:       "instruction-body",
		Title:    inst.FileName,
		Stripe:   "instructions",
		Markdown: coreui.ParseMarkdown(string(inst.Body.Raw())),
	})
	return s
}

func (c *buildContext) buildInstructionEdit(normPath string, inst catalog.InstructionFile) coreui.Screen {
	scKey := scopeKeyOf(inst.Scope)
	detailRoute := fmt.Sprintf("/instructions/%s/%s", url.PathEscape(scKey), url.PathEscape(inst.FileName))
	s := c.baseScreen(normPath, "form", "Edit "+inst.FileName, "instructions")
	s.IsDetailTitle = true
	s.BackRoute = detailRoute
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "instruction-edit-form",
		Title:  inst.FileName,
		Stripe: "instructions",
		Form: &coreui.Form{
			ID:                 "save-instruction",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_instruction",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             scKey + "/" + inst.FileName,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "scope", Label: "Scope", Kind: coreui.FieldText, Value: scKey, ReadOnly: true},
				{Name: "file", Label: "File", Kind: coreui.FieldText, Value: inst.FileName, ReadOnly: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Value: string(inst.Body.Raw()), Required: true},
			},
		},
	})
	return s
}

// ---------------------------------------------------------------- Memory

func (c *buildContext) buildMemoryRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildMemoryList(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "new" {
		return c.buildMemoryNewForm(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "proposals" {
		return c.buildMemoryProposals(normPath), nil
	}
	if len(segs) >= 2 {
		name := segs[1]
		page, found := c.findMemory(name)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: memory %s", ErrNotFound, name)
		}
		if len(segs) == 3 && segs[2] == "edit" {
			return c.buildMemoryEdit(normPath, page), nil
		}
		if len(segs) == 2 {
			return c.buildMemoryDetail(normPath, page), nil
		}
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) findMemory(name string) (catalog.MemoryPage, bool) {
	for _, p := range c.cat.Memory {
		if p.Name == name {
			return p, true
		}
	}
	return catalog.MemoryPage{}, false
}

func (c *buildContext) buildMemoryList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Memory", "memory")
	s.CountLabel = countLabel(len(c.cat.Memory), "note", "notes")
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "new-memory", Label: "New note", Kind: coreui.ActionNavigate, Route: "/memory/new", Tone: coreui.ActionTonePrimary},
		}
	}
	propCnt := c.waitingProposalCount()
	s.Tabs = []coreui.Tab{
		{ID: "notes", Label: "Notes", Route: "/memory", Active: true},
		{ID: "proposals", Label: "Proposals", Route: "/memory/proposals", Count: propCnt},
	}

	var rows []coreui.ListRow
	for _, p := range c.cat.Memory {
		if !matchesQuery(c.query, p.Name, p.Description, p.Host, p.Kind.Label()) {
			continue
		}
		var badges []coreui.Badge
		if p.Kind != nil && p.Kind.Label() != "" && p.Kind.Label() != "untyped" {
			badges = append(badges, coreui.Badge{Label: p.Kind.Label(), Tone: coreui.ToneNeutral})
		}
		if p.Host != "" && p.Host != "all" {
			badges = append(badges, coreui.Badge{Label: p.Host, Tone: coreui.ToneNeutral})
		}
		route := "/memory/" + url.PathEscape(p.Name)
		rows = append(rows, coreui.ListRow{
			ID:       p.Name,
			Title:    p.Name,
			Subtitle: p.Description,
			Stripe:   "memory",
			Badges:   badges,
			Route:    route,
		})
	}
	memCount := 0
	if c.query != "" || len(c.outside.ProjectNotes)+len(c.outside.StrayNotes) > 0 {
		memCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "memory-list",
		Title:     "Memory notes",
		Count:     memCount,
		Stripe:    "memory",
		Rows:      rows,
		EmptyText: "No memory notes match.",
	})

	if len(c.outside.ProjectNotes)+len(c.outside.StrayNotes) > 0 {
		var outRows []coreui.ListRow
		for _, pn := range c.outside.ProjectNotes {
			for _, f := range pn.Files {
				outRows = append(outRows, coreui.ListRow{
					ID:       "outside-note-" + pn.Project + "-" + f,
					Title:    f,
					Subtitle: pn.Project,
					Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
					Actions: []coreui.Action{{
						ID:                 "import_item",
						Label:              "Import",
						Kind:               coreui.ActionMutate,
						Target:             "note:" + f,
						Payload:            map[string]string{"kind": "note", "name": f, "project": pn.Project},
						RequiresEditUnlock: true,
					}},
				})
			}
		}
		if len(outRows) > 0 {
			s.Sections = append(s.Sections, coreui.Section{
				ID:    "memory-outside",
				Title: "Outside Mixtape",
				Count: len(outRows),
				Rows:  outRows,
			})
		}
	}
	return s
}

func (c *buildContext) buildMemoryProposals(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Proposals", "memory")
	s.BackRoute = "/memory"
	var rows []coreui.ListRow
	if c.live && c.state != nil && c.state.Writer != nil && c.state.Writer.Proposals != nil {
		waiting := c.state.Writer.Proposals.Waiting()
		s.Tabs = []coreui.Tab{
			{ID: "notes", Label: "Notes", Route: "/memory", Count: len(c.cat.Memory)},
			{ID: "proposals", Label: "Proposals", Route: "/memory/proposals", Count: len(waiting), Active: true},
		}
		for _, p := range waiting {
			summary := p.ID
			if p.Summary != nil && *p.Summary != "" {
				summary = *p.Summary
			} else if p.Note != "" {
				summary = p.Note
			}
			rows = append(rows, coreui.ListRow{
				ID:         p.ID,
				Title:      summary,
				Subtitle:   p.Machine,
				Stripe:     "memory",
				StatusTone: coreui.ToneWarn,
				Actions: []coreui.Action{
					{
						ID:                 "proposal_approve",
						Label:              "Approve",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					},
					{
						ID:                 "proposal_reject",
						Label:              "Reject",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Tone:               coreui.ActionToneDanger,
						RequiresEditUnlock: true,
					},
				},
			})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "memory-proposals",
		Title:     "Waiting proposals",
		Count:     len(rows),
		Stripe:    "memory",
		Rows:      rows,
		EmptyText: "No proposals waiting.",
	})
	return s
}

func (c *buildContext) buildMemoryNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "New note", "memory")
	s.BackRoute = "/memory"
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "memory-new-form",
		Title:  "Create memory note",
		Stripe: "memory",
		Form: &coreui.Form{
			ID:                 "create-memory",
			Title:              "New note",
			SubmitLabel:        "Create note",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "create_memory",
				Label:              "Create note",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Placeholder: "my-note", Help: "Lowercase slug (letters, digits, hyphens).", Required: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Placeholder: "# Note title\n\n", Required: true},
			},
		},
	})
	return s
}

func (c *buildContext) buildMemoryDetail(normPath string, p catalog.MemoryPage) coreui.Screen {
	s := c.baseScreen(normPath, "detail", p.Name, "memory")
	s.IsDetailTitle = true
	s.BackRoute = "/memory"
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-memory", Label: "Edit", Kind: coreui.ActionNavigate, Route: "/memory/" + url.PathEscape(p.Name) + "/edit", Tone: coreui.ActionTonePrimary},
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "memory-body",
		Title:       p.Name,
		Description: p.Description,
		Stripe:      "memory",
		Markdown:    coreui.ParseMarkdown(string(p.Body.Raw())),
	})
	return s
}

func (c *buildContext) buildMemoryEdit(normPath string, p catalog.MemoryPage) coreui.Screen {
	s := c.baseScreen(normPath, "form", "Edit "+p.Name, "memory")
	s.IsDetailTitle = true
	s.BackRoute = "/memory/" + url.PathEscape(p.Name)
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "memory-edit-form",
		Title:  p.Name,
		Stripe: "memory",
		Form: &coreui.Form{
			ID:                 "save-memory",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_memory",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             p.Name,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Value: p.Name, ReadOnly: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Value: string(p.Body.Raw()), Required: true},
			},
		},
	})
	return s
}

// ---------------------------------------------------------------- Hooks

func (c *buildContext) buildHooksRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildHooksList(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "new" {
		return c.buildHookNewForm(normPath), nil
	}
	if len(segs) >= 3 {
		scopeKey, name := segs[1], segs[2]
		hk, found := c.findHook(scopeKey, name)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: hook %s/%s", ErrNotFound, scopeKey, name)
		}
		if len(segs) == 4 && segs[3] == "edit" {
			return c.buildHookEdit(normPath, hk), nil
		}
		if len(segs) == 3 {
			return c.buildHookDetail(normPath, hk), nil
		}
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) findHook(scopeKey, name string) (catalog.HookDef, bool) {
	for _, h := range c.cat.Hooks {
		if scopeKeyOf(h.Scope) == scopeKey && string(h.Name) == name {
			return h, true
		}
	}
	return catalog.HookDef{}, false
}

func (c *buildContext) buildHooksList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Hooks", "hooks")
	s.CountLabel = countLabel(len(c.cat.Hooks), "hook", "hooks")
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "new-hook", Label: "New hook", Kind: coreui.ActionNavigate, Route: "/hooks/new", Tone: coreui.ActionTonePrimary},
		}
	}
	var rows []coreui.ListRow
	for _, hk := range c.cat.Hooks {
		scKey := scopeKeyOf(hk.Scope)
		if !matchesQuery(c.query, string(hk.Name), hk.Manifest.Description, hk.Manifest.Event.ID()) {
			continue
		}
		stateLabel := "Off"
		stateTone := coreui.ToneNeutral
		toggleLabel := "Enable"
		nextVal := "true"
		if hk.Manifest.Enabled {
			stateLabel = "On"
			stateTone = coreui.ToneNeutral
			toggleLabel = "Disable"
			nextVal = "false"
		}
		route := fmt.Sprintf("/hooks/%s/%s", url.PathEscape(scKey), url.PathEscape(string(hk.Name)))
		var actions []coreui.Action
		if c.live {
			actions = append(actions, coreui.Action{
				ID:                 "toggle_hook",
				Label:              toggleLabel,
				Kind:               coreui.ActionMutate,
				Target:             scKey + "/" + string(hk.Name),
				Payload:            map[string]string{"scope": scKey, "name": string(hk.Name), "enabled": nextVal},
				RequiresEditUnlock: true,
			})
		}
		rows = append(rows, coreui.ListRow{
			ID:         scKey + "/" + string(hk.Name),
			Title:      string(hk.Name),
			Subtitle:   hk.Manifest.Description,
			Stripe:     "hooks",
			StatusTone: stateTone,
			Badges:     []coreui.Badge{{Label: stateLabel, Tone: stateTone}, {Label: hk.Manifest.Event.ID(), Tone: coreui.ToneNeutral}},
			Route:      route,
			Actions:    actions,
			Muted:      !hk.Manifest.Enabled,
		})
	}
	hooksCount := 0
	if c.query != "" || len(c.outside.Hooks) > 0 {
		hooksCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "hooks-list",
		Title:     "Hooks",
		Count:     hooksCount,
		Stripe:    "hooks",
		Rows:      rows,
		EmptyText: "No hooks match.",
	})

	if len(c.outside.Hooks) > 0 {
		var outRows []coreui.ListRow
		for _, hk := range c.outside.Hooks {
			outRows = append(outRows, coreui.ListRow{
				ID:       "outside-hook-" + hk.Event + "-" + hk.Command,
				Title:    hk.Event,
				Subtitle: hk.Command,
				Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
				Actions: []coreui.Action{{
					ID:                 "import_item",
					Label:              "Import",
					Kind:               coreui.ActionMutate,
					Target:             "hook:" + hk.Event,
					Payload:            map[string]string{"kind": "hook", "event": hk.Event, "command": hk.Command},
					RequiresEditUnlock: true,
				}},
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:    "hooks-outside",
			Title: "Outside Mixtape",
			Count: len(outRows),
			Rows:  outRows,
		})
	}
	return s
}

func (c *buildContext) buildHookNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "New hook", "hooks")
	s.BackRoute = "/hooks"
	allEvents := catalog.AllHookEvents()
	evOpts := make([]coreui.FieldOption, 0, len(allEvents))
	for _, ev := range allEvents {
		evOpts = append(evOpts, coreui.FieldOption{Value: ev.ID(), Label: ev.Label()})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "hook-new-form",
		Title:  "Create hook",
		Stripe: "hooks",
		Form: &coreui.Form{
			ID:                 "save-hook",
			SubmitLabel:        "Create hook",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_hook",
				Label:              "Create hook",
				Kind:               coreui.ActionMutate,
				Target:             "global",
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Placeholder: "my-hook", Required: true},
				{Name: "description", Label: "Description", Kind: coreui.FieldText, Placeholder: "What this hook does"},
				{Name: "event", Label: "Event", Kind: coreui.FieldSelect, Value: catalog.HookPreToolUse.ID(), Options: evOpts},
				{Name: "matcher", Label: "Tool matcher", Kind: coreui.FieldText, Placeholder: "Bash|Edit"},
				{Name: "script", Label: "Script (run.sh)", Kind: coreui.FieldCode, Value: "#!/bin/sh\n", Required: true},
				{Name: "enabled", Label: "Enabled", Kind: coreui.FieldToggle, Value: "true"},
			},
		},
	})
	return s
}

func (c *buildContext) buildHookDetail(normPath string, hk catalog.HookDef) coreui.Screen {
	scKey := scopeKeyOf(hk.Scope)
	s := c.baseScreen(normPath, "detail", string(hk.Name), "hooks")
	s.IsDetailTitle = true
	s.BackRoute = "/hooks"
	editRoute := fmt.Sprintf("/hooks/%s/%s/edit", url.PathEscape(scKey), url.PathEscape(string(hk.Name)))
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-hook", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute, Tone: coreui.ActionTonePrimary},
		}
	}
	preview := ""
	if hk.ScriptPreview != nil {
		preview = *hk.ScriptPreview
	} else if hk.ScriptLine != nil {
		preview = *hk.ScriptLine
	}
	md := fmt.Sprintf("**Event:** `%s`\n\n**Enabled:** `%v`\n\n```sh\n%s\n```", hk.Manifest.Event.ID(), hk.Manifest.Enabled, preview)
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "hook-detail",
		Title:       string(hk.Name),
		Description: hk.Manifest.Description,
		Stripe:      "hooks",
		Markdown:    coreui.ParseMarkdown(md),
	})
	return s
}

func (c *buildContext) buildHookEdit(normPath string, hk catalog.HookDef) coreui.Screen {
	scKey := scopeKeyOf(hk.Scope)
	detailRoute := fmt.Sprintf("/hooks/%s/%s", url.PathEscape(scKey), url.PathEscape(string(hk.Name)))
	s := c.baseScreen(normPath, "form", "Edit "+string(hk.Name), "hooks")
	s.IsDetailTitle = true
	s.BackRoute = detailRoute
	allEvents := catalog.AllHookEvents()
	evOpts := make([]coreui.FieldOption, 0, len(allEvents))
	for _, ev := range allEvents {
		evOpts = append(evOpts, coreui.FieldOption{Value: ev.ID(), Label: ev.Label()})
	}
	matcher := ""
	if hk.Manifest.Matcher != nil {
		matcher = *hk.Manifest.Matcher
	}
	script := ""
	if hk.ScriptPreview != nil {
		script = *hk.ScriptPreview
	}
	enabledVal := "false"
	if hk.Manifest.Enabled {
		enabledVal = "true"
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "hook-edit-form",
		Title:  string(hk.Name),
		Stripe: "hooks",
		Form: &coreui.Form{
			ID:                 "save-hook",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_hook",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             scKey + "/" + string(hk.Name),
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "scope", Label: "Scope", Kind: coreui.FieldText, Value: scKey, ReadOnly: true},
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Value: string(hk.Name), ReadOnly: true},
				{Name: "description", Label: "Description", Kind: coreui.FieldText, Value: hk.Manifest.Description},
				{Name: "event", Label: "Event", Kind: coreui.FieldSelect, Value: hk.Manifest.Event.ID(), Options: evOpts},
				{Name: "matcher", Label: "Tool matcher", Kind: coreui.FieldText, Value: matcher},
				{Name: "script", Label: "Script (run.sh)", Kind: coreui.FieldCode, Value: script, Required: true},
				{Name: "enabled", Label: "Enabled", Kind: coreui.FieldToggle, Value: enabledVal},
			},
		},
	})
	return s
}

// ---------------------------------------------------------------- MCP

func (c *buildContext) buildMCPRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildMCPList(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "new" {
		return c.buildMCPNewForm(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "activity" {
		return c.buildMCPActivity(normPath), nil
	}
	if len(segs) >= 3 {
		scopeKey, name := segs[1], segs[2]
		if len(segs) == 4 && segs[3] == "edit" {
			return c.buildMCPEdit(normPath, scopeKey, name)
		}
		if len(segs) == 3 {
			return c.buildMCPDetail(normPath, scopeKey, name)
		}
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) buildMCPList(normPath string) coreui.Screen {
	total := len(c.cat.MCPServers) + len(c.cat.MCPGateway)
	s := c.baseScreen(normPath, "list", "MCP", "mcp")
	s.CountLabel = countLabel(total, "server", "servers")
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "new-mcp", Label: "Add server", Kind: coreui.ActionNavigate, Route: "/mcp/new", Tone: coreui.ActionTonePrimary},
		}
		s.Tabs = []coreui.Tab{
			{ID: "servers", Label: "Servers", Route: "/mcp", Count: total, Active: true},
			{ID: "activity", Label: "Activity", Route: "/mcp/activity"},
		}
	}

	var rows []coreui.ListRow
	for _, srv := range c.cat.MCPServers {
		desc := ""
		if srv.Description != nil {
			desc = *srv.Description
		}
		if !matchesQuery(c.query, string(srv.Name), desc, srv.Command) {
			continue
		}
		rows = append(rows, coreui.ListRow{
			ID:       "local/" + string(srv.Name),
			Title:    string(srv.Name),
			Subtitle: desc,
			Meta:     srv.Command,
			Stripe:   "mcp",
			Badges:   []coreui.Badge{{Label: "local", Tone: coreui.ToneNeutral}},
			Route:    "/mcp/global/" + url.PathEscape(string(srv.Name)),
		})
	}
	for _, gs := range c.cat.MCPGateway {
		desc := ""
		if gs.Description != nil {
			desc = *gs.Description
		}
		if !matchesQuery(c.query, string(gs.Name), desc) {
			continue
		}
		kindLabel := "gateway"
		switch gs.Kind.(type) {
		case catalog.GatewayHub:
			kindLabel = "hub"
		case catalog.GatewayRemote:
			kindLabel = "remote"
		}
		rows = append(rows, coreui.ListRow{
			ID:       "gateway/" + string(gs.Name),
			Title:    string(gs.Name),
			Subtitle: desc,
			Stripe:   "mcp",
			Badges:   []coreui.Badge{{Label: kindLabel, Tone: coreui.ToneAccent}},
			Route:    "/mcp/global/" + url.PathEscape(string(gs.Name)),
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "mcp-servers",
		Title:     "MCP servers",
		Count:     len(rows),
		Stripe:    "mcp",
		Rows:      rows,
		EmptyText: "No MCP servers configured.",
	})

	// Write-only Secrets section (NEVER returns secret values).
	if c.live && c.state != nil && c.state.Gateway != nil && c.state.Gateway.Keystore() != nil {
		names, listErr := c.state.Gateway.Keystore().List()
		if listErr != nil {
			names = nil
		}
		sort.Strings(names)
		secRows := make([]coreui.ListRow, 0, len(names))
		for _, k := range names {
			secRows = append(secRows, coreui.ListRow{
				ID:     "secret-" + k,
				Title:  k,
				Badges: []coreui.Badge{{Label: "Stored", Tone: coreui.ToneLive}},
				Actions: []coreui.Action{{
					ID:                 "drop_mcp_secret",
					Label:              "Remove",
					Kind:               coreui.ActionMutate,
					Target:             k,
					Payload:            map[string]string{"name": k},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Remove secret %q from keystore?", k),
				}},
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "mcp-secrets",
			Title:       "Secrets",
			Count:       len(secRows),
			Description: "Encrypted in the hub keystore. Values are write-only and never displayed.",
			Rows:        secRows,
			EmptyText:   "No secrets stored.",
			Form: &coreui.Form{
				ID:                 "set-mcp-secret",
				Title:              "Add or update secret",
				SubmitLabel:        "Save secret",
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "set_mcp_secret",
					Label:              "Save secret",
					Kind:               coreui.ActionMutate,
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{
					{Name: "name", Label: "Key name", Kind: coreui.FieldText, Placeholder: "github_token", Required: true},
					{Name: "value", Label: "Secret value", Kind: coreui.FieldSecret, Placeholder: "Paste secret (write-only)", Required: true},
				},
			},
		})
	}

	if len(c.outside.MCP) > 0 {
		outRows := make([]coreui.ListRow, 0, len(c.outside.MCP))
		for _, o := range c.outside.MCP {
			outRows = append(outRows, coreui.ListRow{
				ID:       "outside-mcp-" + o.Name,
				Title:    o.Name,
				Subtitle: o.File,
				Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
				Actions: []coreui.Action{{
					ID:                 "import_item",
					Label:              "Import",
					Kind:               coreui.ActionMutate,
					Target:             "mcp:" + o.Name,
					Payload:            map[string]string{"kind": "mcp", "name": o.Name, "file": o.File},
					RequiresEditUnlock: true,
				}},
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:    "mcp-outside",
			Title: "Outside Mixtape",
			Count: len(outRows),
			Rows:  outRows,
		})
	}
	return s
}

func (c *buildContext) buildMCPNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "Add MCP server", "mcp")
	s.BackRoute = "/mcp"
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "mcp-new-form",
		Title:  "New MCP server",
		Stripe: "mcp",
		Form: &coreui.Form{
			ID:                 "save-mcp",
			SubmitLabel:        "Save server",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_mcp",
				Label:              "Save server",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Placeholder: "filesystem", Required: true},
				{
					Name:  "kind",
					Label: "Kind",
					Kind:  coreui.FieldSegmented,
					Value: "local",
					Options: []coreui.FieldOption{
						{Value: "local", Label: "Local"},
						{Value: "hub", Label: "Hub"},
						{Value: "remote", Label: "Remote"},
					},
				},
				{Name: "command", Label: "Command", Kind: coreui.FieldText, Placeholder: "npx"},
				{Name: "args", Label: "Arguments", Kind: coreui.FieldText, Placeholder: "-y @modelcontextprotocol/server-filesystem"},
				{Name: "url", Label: "Remote URL", Kind: coreui.FieldText, Placeholder: "https://mcp.example.com"},
				{Name: "description", Label: "Description", Kind: coreui.FieldText},
			},
		},
	})
	return s
}

func (c *buildContext) buildMCPActivity(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "MCP Activity", "mcp")
	s.BackRoute = "/mcp"
	total := len(c.cat.MCPServers) + len(c.cat.MCPGateway)
	s.Tabs = []coreui.Tab{
		{ID: "servers", Label: "Servers", Route: "/mcp", Count: total},
		{ID: "activity", Label: "Activity", Route: "/mcp/activity", Active: true},
	}
	var rows []coreui.ListRow
	if c.live && c.state != nil && c.state.Gateway != nil && c.state.Gateway.Log != nil {
		for i, e := range c.state.Gateway.Log.Recent(50) {
			tone := coreui.ToneLive
			badge := "Allowed"
			if !e.Allowed {
				tone = coreui.ToneProblem
				badge = "Blocked"
			}
			rows = append(rows, coreui.ListRow{
				ID:         fmt.Sprintf("log-%d-%d", e.At, i),
				Title:      e.Server + " · " + e.Tool,
				Subtitle:   e.Machine,
				Meta:       formatDay(e.At),
				StatusTone: tone,
				Badges:     []coreui.Badge{{Label: badge, Tone: tone}},
			})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "mcp-activity",
		Title:     "Recent gateway calls",
		Count:     len(rows),
		Stripe:    "mcp",
		Rows:      rows,
		EmptyText: "No recent gateway activity.",
	})
	return s
}

func (c *buildContext) findMCP(name string) (*catalog.LocalServer, *catalog.GatewayServer) {
	for i := range c.cat.MCPServers {
		if string(c.cat.MCPServers[i].Name) == name {
			return &c.cat.MCPServers[i], nil
		}
	}
	for i := range c.cat.MCPGateway {
		if string(c.cat.MCPGateway[i].Name) == name {
			return nil, &c.cat.MCPGateway[i]
		}
	}
	return nil, nil
}

func (c *buildContext) buildMCPDetail(normPath, scopeKey, name string) (coreui.Screen, error) {
	ls, gs := c.findMCP(name)
	if ls == nil && gs == nil {
		return coreui.Screen{}, fmt.Errorf("%w: mcp %s", ErrNotFound, name)
	}
	s := c.baseScreen(normPath, "detail", name, "mcp")
	s.IsDetailTitle = true
	s.BackRoute = "/mcp"
	editRoute := fmt.Sprintf("/mcp/%s/%s/edit", url.PathEscape(scopeKey), url.PathEscape(name))
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-mcp", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute, Tone: coreui.ActionTonePrimary},
			{
				ID:                 "delete_mcp",
				Label:              "Delete",
				Kind:               coreui.ActionMutate,
				Target:             name,
				Payload:            map[string]string{"name": name},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Remove MCP server %q?", name),
			},
		}
	}
	var md string
	if ls != nil {
		md = fmt.Sprintf("**Kind:** `local`\n\n**Command:** `%s %s`", ls.Command, strings.Join(ls.Args, " "))
	} else {
		switch k := gs.Kind.(type) {
		case catalog.GatewayHub:
			md = fmt.Sprintf("**Kind:** `hub`\n\n**Command:** `%s %s`", k.Command, strings.Join(k.Args, " "))
		case catalog.GatewayRemote:
			md = fmt.Sprintf("**Kind:** `remote`\n\n**URL:** `%s`", k.URL)
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:       "mcp-detail",
		Title:    name,
		Stripe:   "mcp",
		Markdown: coreui.ParseMarkdown(md),
	})
	return s, nil
}

func (c *buildContext) buildMCPEdit(normPath, scopeKey, name string) (coreui.Screen, error) {
	ls, gs := c.findMCP(name)
	if ls == nil && gs == nil {
		return coreui.Screen{}, fmt.Errorf("%w: mcp %s", ErrNotFound, name)
	}
	detailRoute := fmt.Sprintf("/mcp/%s/%s", url.PathEscape(scopeKey), url.PathEscape(name))
	s := c.baseScreen(normPath, "form", "Edit "+name, "mcp")
	s.IsDetailTitle = true
	s.BackRoute = detailRoute

	kindVal := "local"
	cmdVal := ""
	argsVal := ""
	urlVal := ""
	descVal := ""
	if ls != nil {
		cmdVal = ls.Command
		argsVal = strings.Join(ls.Args, " ")
		if ls.Description != nil {
			descVal = *ls.Description
		}
	} else if gs != nil {
		if gs.Description != nil {
			descVal = *gs.Description
		}
		switch k := gs.Kind.(type) {
		case catalog.GatewayHub:
			kindVal = "hub"
			cmdVal = k.Command
			argsVal = strings.Join(k.Args, " ")
		case catalog.GatewayRemote:
			kindVal = "remote"
			urlVal = k.URL
		}
	}

	s.Sections = append(s.Sections, coreui.Section{
		ID:     "mcp-edit-form",
		Title:  name,
		Stripe: "mcp",
		Form: &coreui.Form{
			ID:                 "save-mcp",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_mcp",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             name,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Value: name, ReadOnly: true},
				{
					Name:  "kind",
					Label: "Kind",
					Kind:  coreui.FieldSegmented,
					Value: kindVal,
					Options: []coreui.FieldOption{
						{Value: "local", Label: "Local"},
						{Value: "hub", Label: "Hub"},
						{Value: "remote", Label: "Remote"},
					},
				},
				{Name: "command", Label: "Command", Kind: coreui.FieldText, Value: cmdVal},
				{Name: "args", Label: "Arguments", Kind: coreui.FieldText, Value: argsVal},
				{Name: "url", Label: "Remote URL", Kind: coreui.FieldText, Value: urlVal},
				{Name: "description", Label: "Description", Kind: coreui.FieldText, Value: descVal},
			},
			SecondaryActions: []coreui.Action{{
				ID:                 "delete_mcp",
				Label:              "Delete",
				Kind:               coreui.ActionMutate,
				Target:             name,
				Payload:            map[string]string{"name": name},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Remove MCP server %q?", name),
			}},
		},
	})
	return s, nil
}
