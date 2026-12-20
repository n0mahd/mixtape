package web

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func parseSkillHome(raw string) (catalog.SkillHome, bool) {
	switch {
	case raw == "private":
		return catalog.PrivateHome(), true
	case raw == "public":
		return catalog.PublicHome(), true
	case strings.HasPrefix(raw, "project:"):
		slug, err := kernel.NewSlug(strings.TrimPrefix(raw, "project:"))
		if err != nil {
			return catalog.SkillHome{}, false
		}
		return catalog.ProjectHome(slug), true
	default:
		return catalog.SkillHome{}, false
	}
}

func skillHomeKey(h catalog.SkillHome) string {
	switch h.Kind {
	case catalog.SkillHomePrivate:
		return "private"
	case catalog.SkillHomePublic:
		return "public"
	case catalog.SkillHomeProject:
		return "project:" + h.Project.String()
	default:
		return "private"
	}
}

func (s *Server) skillRepoRoot(home catalog.SkillHome) (string, catalog.RepoKind, bool) {
	switch home.Kind {
	case catalog.SkillHomePrivate:
		return s.state.Sources.Knowledge, catalog.RepoKnowledge{}, true
	case catalog.SkillHomePublic:
		if s.state.Sources.PublicSkills == "" {
			return "", nil, false
		}
		return s.state.Sources.PublicSkills, catalog.RepoPublicSkills{}, true
	case catalog.SkillHomeProject:
		for _, p := range s.state.Sources.Projects {
			if p.Name == home.Project {
				return p.Root, catalog.RepoProject{Slug: home.Project}, true
			}
		}
		return "", nil, false
	default:
		return "", nil, false
	}
}

func skillFolderRel(home catalog.SkillHome, name kernel.Slug) string {
	switch home.Kind {
	case catalog.SkillHomePrivate:
		return "skills/" + name.String()
	case catalog.SkillHomePublic:
		return name.String()
	case catalog.SkillHomeProject:
		return ".agents/skills/" + name.String()
	default:
		return "skills/" + name.String()
	}
}

func findSkill(cat *catalog.StoreCatalog, home catalog.SkillHome, name kernel.Slug) (*catalog.Skill, bool) {
	for i := range cat.Skills {
		if cat.Skills[i].Home == home && cat.Skills[i].Name == name {
			return &cat.Skills[i], true
		}
	}
	return nil, false
}

func (s *Server) buildSkillPlace(page webviews.Page, sk catalog.Skill, cat *catalog.StoreCatalog, back string) webviews.SkillPlace {
	homeStr := skillHomeKey(sk.Home)
	key := homeStr + "/" + sk.Name.String()
	switches := make([]webviews.PlaceAgentSwitch, 0)
	rule, hasRule := cat.Placements.Global[sk.Name]
	allOn := !hasRule
	for _, k := range kernel.AllHarnesses() {
		if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
			continue
		}
		on := !hasRule || rule.Wants(k)
		if !on {
			allOn = false
		}
		switches = append(switches, webviews.PlaceAgentSwitch{
			ID:   k.ID(),
			Name: webviews.ShortHarnessName(k),
			Icon: webviews.Icon(k),
			On:   on,
		})
	}
	summary := "Every agent"
	if !allOn {
		var names []kernel.HarnessKind
		for _, k := range kernel.AllHarnesses() {
			if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
				continue
			}
			if !hasRule || rule.Wants(k) {
				names = append(names, k)
			}
		}
		if len(names) == 0 {
			summary = "No agents"
		} else {
			summary = webviews.JoinNames(names)
		}
	}
	return webviews.SkillPlace{
		DOM:       "place-" + strings.ReplaceAll(key, "/", "-"),
		Name:      sk.Name.String(),
		Key:       key,
		Action:    fmt.Sprintf("/skills/%s/%s/agents", homeStr, sk.Name.String()),
		Back:      back,
		MoveBack:  back,
		Scope:     homeStr,
		Send:      page.Sync != nil && page.Sync.On(),
		AllOn:     allOn,
		Summary:   summary,
		Signin:    webauth.SignInHref(back),
		CanEdit:   page.SignedIn,
		ShowLogin: page.CanSignIn && !page.SignedIn,
		Switches:  switches,
	}
}

func (s *Server) buildSkillRow(sk catalog.Skill, snap *hubapi.Snapshot) webviews.SkillRow {
	homeStr := skillHomeKey(sk.Home)
	href := fmt.Sprintf("/skills/%s/%s", homeStr, sk.Name.String())
	ackKey := "skill:" + homeStr + ":" + sk.Name.String()
	risk := webviews.RiskForItem(sk.Flags, ackKey, href, snap.DismissedFlags)
	src := ""
	if sk.Source != nil {
		src = *sk.Source
	}
	author := ""
	if sk.Author != nil {
		author = *sk.Author
	}
	homepage := ""
	if sk.Homepage != nil {
		homepage = *sk.Homepage
	}
	flag := ""
	if !risk.IsEmpty() {
		flag = risk.Summary
	}
	scopeLabel := "Global"
	switch sk.Home.Kind {
	case catalog.SkillHomePublic:
		scopeLabel = "Public"
	case catalog.SkillHomeProject:
		scopeLabel = sk.Home.Project.String()
	case catalog.SkillHomePrivate:
		scopeLabel = "Global"
	}
	return webviews.SkillRow{
		Name:          sk.Name.String(),
		Home:          homeStr,
		Href:          href,
		Description:   sk.Description,
		ScopeLabel:    scopeLabel,
		Source:        src,
		DisplaySource: src,
		Author:        author,
		Homepage:      homepage,
		Path:          sk.Path,
		Files:         len(sk.Files),
		Flag:          flag,
		Risk:          risk,
		All:           true,
	}
}

func (s *Server) handleSkillsPage(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "global"
	}
	attention := r.URL.Query().Get("attention") == "1"
	selectMode := r.URL.Query().Get("select") == "1"
	openParam := r.URL.Query().Get("open")

	page := s.buildPage(r.Header, "/skills", "Skills", snap, scope, true)
	page.Totals = webviews.Plural(len(snap.Catalog.Skills), "skill", "skills")

	openSet := make(map[string]bool)
	if openParam != "" {
		openSet["/skills/"+openParam] = true
	}
	for _, k := range webviews.OpenRowsFromContext(r.Context()) {
		openSet["/skills/"+k] = true
	}

	var globalRows []webviews.SkillRow
	projRows := make(map[string][]webviews.SkillRow)
	placeRows := make(map[string]*webviews.SkillPlace)
	attentionCount := 0

	for _, sk := range snap.Catalog.Skills {
		row := s.buildSkillRow(sk, snap)
		if row.Flag != "" {
			attentionCount++
		}
		if attention && row.Flag == "" {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(row.Name+" "+row.Description), strings.ToLower(q)) {
			continue
		}
		pl := s.buildSkillPlace(page, sk, snap.Catalog, "/skills")
		placeRows[row.Href] = &pl
		if sk.Home.Kind == catalog.SkillHomeProject {
			p := sk.Home.Project.String()
			projRows[p] = append(projRows[p], row)
		} else {
			globalRows = append(globalRows, row)
		}
	}

	var sections []webviews.SkillSection
	if len(globalRows) > 0 || len(projRows) == 0 {
		sections = append(sections, webviews.SkillSection{
			ID:    "global",
			Num:   "01",
			Title: "Global",
			Rows:  globalRows,
		})
	}
	projNames := make([]string, 0, len(projRows))
	for name := range projRows {
		projNames = append(projNames, name)
	}
	sort.Strings(projNames)
	for i, pname := range projNames {
		sections = append(sections, webviews.SkillSection{
			ID:    "project-" + pname,
			Num:   fmt.Sprintf("%02d", i+2),
			Title: pname,
			Rows:  projRows[pname],
		})
	}

	var outsideRows []webviews.OutsideSkillRow
	for _, osItem := range snap.Outside.Skills {
		outsideRows = append(outsideRows, webviews.OutsideSkillRow{
			Name:        osItem.Name,
			Key:         osItem.Key,
			State:       "Outside",
			Source:      osItem.Path,
			SourceTitle: osItem.Path,
			All:         false,
		})
	}

	list := webviews.SkillsList{
		Sections:       sections,
		Total:          len(snap.Catalog.Skills),
		Q:              q,
		Attention:      attention,
		AttentionCount: attentionCount,
		AttentionHref:  "/skills?attention=1",
		Select:         selectMode,
		SelectHref:     "/skills?select=1",
		NewHref:        "/skills/new",
		Back:           "/skills",
		BackEnc:        url.QueryEscape("/skills"),
	}
	s.renderPage(w, "skills.html", webviews.SkillsPage{
		Page: page,
		V:    list,
		Place: webviews.ListPlace{
			Rows:    placeRows,
			Open:    openSet,
			LazyAll: true,
		},
		Auto: webviews.AutoUpdatesList{
			Send: page.Sync != nil && page.Sync.On(),
			Rows: map[string]*webviews.AutoUpdateRow{},
		},
		Outside: webviews.OutsideSkillsView{
			Show:       len(outsideRows) > 0,
			Tidy:       "/skills/tidy",
			Importable: len(outsideRows),
			Rows:       outsideRows,
		},
		Proposals:     s.proposalsSectionFor(r.Header, "skill", "/skills"),
		AddGitHubHref: "/skills/add-github",
	})
}

func (s *Server) handleSkillDetail(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	if !ok {
		s.handleNotFound(w, r)
		return
	}
	name, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	snap, sErr := s.state.Snapshot()
	if sErr != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	sk, found := findSkill(snap.Catalog, home, name)
	if !found {
		s.handleNotFound(w, r)
		return
	}
	homeStr := skillHomeKey(home)
	href := fmt.Sprintf("/skills/%s/%s", homeStr, name.String())
	page := s.buildPage(r.Header, "/skills", name.String(), snap, "global", false)
	page.BackHref = "/skills"
	page.IsDetail = true
	if page.SignedIn {
		page.EditHref = href + "/edit"
	}

	ackKey := "skill:" + homeStr + ":" + name.String()
	risk := webviews.RiskForItem(sk.Flags, ackKey, href, snap.DismissedFlags)
	rawMD := string(sk.Body.Raw())
	bodyHTML := webviews.RenderMarkdown(rawMD, nil)

	fileEntries := make([]webviews.SkillFileEntry, 0, len(sk.Files))
	for _, rel := range sk.Files {
		dir := filepath.Dir(rel)
		if dir == "." {
			dir = ""
		} else {
			dir += "/"
		}
		fileEntries = append(fileEntries, webviews.SkillFileEntry{
			Href:   href + "/files/" + rel,
			Rel:    rel,
			Dir:    dir,
			Leaf:   filepath.Base(rel),
			Script: strings.HasSuffix(rel, ".sh") || strings.HasSuffix(rel, ".py"),
		})
	}
	src := ""
	if sk.Source != nil {
		src = *sk.Source
	}
	author := ""
	if sk.Author != nil {
		author = *sk.Author
	}
	homepage := ""
	if sk.Homepage != nil {
		homepage = *sk.Homepage
	}
	declared := ""
	if sk.DeclaredName != nil {
		declared = *sk.DeclaredName
	}

	s.renderPage(w, "skill.html", webviews.SkillPage{
		Page: page,
		V: webviews.SkillDetail{
			Name:         name.String(),
			Home:         homeStr,
			Description:  sk.Description,
			BodyHTML:     bodyHTML,
			RawMarkdown:  rawMD,
			CopySlug:     name.String(),
			LivesIn:      homeStr,
			Path:         sk.Path,
			Source:       src,
			Author:       author,
			Homepage:     homepage,
			Requires:     sk.Requires,
			DeclaredName: declared,
			Risk:         risk,
		},
		P: s.buildSkillPlace(page, *sk, snap.Catalog, href),
		Files: webviews.SkillFilesView{
			Scripts:    sk.Executables,
			Entries:    fileEntries,
			Folder:     sk.Path,
			AddHref:    href + "/add",
			DeleteHref: href + "/delete/",
		},
	})
}

func (s *Server) handleSkillDrawer(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	if !ok {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	name, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	snap, sErr := s.state.Snapshot()
	if sErr != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	sk, found := findSkill(snap.Catalog, home, name)
	if !found {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	page := s.buildPage(r.Header, "/skills", name.String(), snap, "global", false)
	row := s.buildSkillRow(*sk, snap)
	pl := s.buildSkillPlace(page, *sk, snap.Catalog, "/skills")
	s.renderPartial(w, "skill_drawer_fragment.html", webviews.SkillDrawerFragment{
		Page: page,
		V:    webviews.SkillsList{Back: "/skills"},
		Place: webviews.ListPlace{
			Rows: map[string]*webviews.SkillPlace{row.Href: &pl},
		},
		Auto: webviews.AutoUpdatesList{Rows: map[string]*webviews.AutoUpdateRow{}},
		R:    row,
	})
}

func (s *Server) handleSkillNewForm(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/skills", "New skill", frame)
	page.BackHref = "/skills"
	s.renderPage(w, "skill_new.html", webviews.SkillNewPage{
		Page:  page,
		Max:   200,
		Place: "private",
	})
}

func (s *Server) handleSkillNewSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	rawName := strings.TrimSpace(form.Get("name"))
	desc := strings.TrimSpace(form.Get("description"))
	place := form.Get("place")
	if place == "" {
		place = "private"
	}
	slug, err := kernel.NewSlug(rawName)
	if err != nil {
		frame := s.frameOrEmpty()
		page := s.buildFramePage(r.Header, "/skills", "New skill", frame)
		page.BackHref = "/skills"
		s.renderPageStatus(w, http.StatusBadRequest, "skill_new.html", webviews.SkillNewPage{
			Page:        page,
			Error:       "Skill name must be a lowercase slug (letters, numbers, hyphens).",
			Name:        rawName,
			Description: desc,
			Max:         200,
			Place:       place,
		})
		return
	}
	home, validHome := parseSkillHome(place)
	if !validHome {
		home = catalog.PrivateHome()
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Target repository is not configured.")
		return
	}
	content := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n# %s\n", slug.String(), desc, slug.String())
	if err := hubapi.NoSecret("SKILL.md", content); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	rel := skillFolderRel(home, slug) + "/SKILL.md"
	full := filepath.Join(root, filepath.FromSlash(rel))
	if _, err := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{rel},
		Message: "Add skill " + slug.String(),
	}}, func() error {
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder constrained by validated kernel.Slug
			return mkErr
		}
		return safefs.WriteAtomicPath(full, []byte(content), 0o644)
	}); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), slug.String()))
}

func (s *Server) handleEditSkillPage(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	if !ok {
		s.handleNotFound(w, r)
		return
	}
	name, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	root, _, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.handleNotFound(w, r)
		return
	}
	opened, oErr := store.ReadSkillFileText(root, skillFolderRel(home, name), "SKILL.md")
	if oErr != nil {
		s.handleNotFound(w, r)
		return
	}
	frame := s.frameOrEmpty()
	href := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	page := s.buildFramePage(r.Header, "/skills", "Edit "+name.String(), frame)
	page.BackHref = href
	s.renderPage(w, "edit.html", webviews.EditPage{
		Page:       page,
		Shown:      skillFolderRel(home, name) + "/SKILL.md",
		Base:       opened.Hash,
		Back:       href,
		Text:       opened.Text,
		SendOnSave: page.Sync != nil && page.Sync.On(),
		Preview:    true,
	})
}

func (s *Server) handleSaveSkillPage(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill repository not found.")
		return
	}
	text := form.Get("text")
	base := form.Get("base")
	if sErr := hubapi.NoSecret("SKILL.md", text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	folder := skillFolderRel(home, name)
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{folder + "/SKILL.md"},
		Message: "Edit skill " + name.String(),
	}}, func() error {
		return store.SaveSkillFile(root, folder, "SKILL.md", text, base)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String()))
}

func (s *Server) handleSkillDuplicate(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Repository not found.")
		return
	}
	opened, oErr := store.ReadSkillFileText(root, skillFolderRel(home, name), "SKILL.md")
	if oErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	copySlug, sErr := kernel.NewSlug(name.String() + "-copy")
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Cannot derive copy name.")
		return
	}
	rel := skillFolderRel(home, copySlug) + "/SKILL.md"
	full := filepath.Join(root, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{rel},
		Message: "Duplicate skill " + name.String() + " to " + copySlug.String(),
	}}, func() error {
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder constrained by validated kernel.Slug
			return mkErr
		}
		return safefs.WriteAtomicPath(full, []byte(opened.Text), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), copySlug.String()))
}

func (s *Server) handleSkillAgents(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	selected := make(map[kernel.HarnessKind]struct{})
	for _, raw := range form["agent"] {
		if k, errK := kernel.ParseHarnessKind(raw); errK == nil {
			selected[k] = struct{}{}
		}
	}
	if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), "Update agents for "+name.String(), func(pl *catalog.Placements) error {
		if pl.Global == nil {
			pl.Global = make(map[kernel.Slug]catalog.Placement)
		}
		rule := pl.Global[name]
		if form.Get("mode") == "all" || len(selected) == 0 {
			rule.Off = nil
		} else {
			var off []kernel.HarnessKind
			for _, k := range kernel.AllHarnesses() {
				if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
					continue
				}
				if _, want := selected[k]; !want {
					off = append(off, k)
				}
			}
			rule.Off = off
		}
		pl.Global[name] = rule
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/skills"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleSkillMachines(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	machines := make(map[string]struct{})
	for _, m := range form["machine"] {
		m = strings.ToLower(strings.TrimSpace(m))
		if m != "" {
			machines[m] = struct{}{}
		}
	}
	if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), "Update machines for "+name.String(), func(pl *catalog.Placements) error {
		if pl.Global == nil {
			pl.Global = make(map[kernel.Slug]catalog.Placement)
		}
		rule := pl.Global[name]
		if form.Get("mode") == "all" || len(machines) == 0 {
			rule.MachinesOff = nil
			rule.MachinesOn = nil
		} else {
			var off []string
			for _, known := range s.state.KnownMachines() {
				if _, want := machines[strings.ToLower(known)]; !want {
					off = append(off, known)
				}
			}
			rule.MachinesOff = off
		}
		pl.Global[name] = rule
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	back := form.Get("back")
	if back == "" {
		back = fmt.Sprintf("/skills/%s/%s", r.PathValue("home"), name.String())
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleSkillUse(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/skills"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleSkillFileView(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	fileRel := r.PathValue("path")
	if !ok || err != nil || store.CheckSkillFilePath(fileRel) != nil {
		s.handleNotFound(w, r)
		return
	}
	root, _, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.handleNotFound(w, r)
		return
	}
	opened, oErr := store.ReadSkillFileText(root, skillFolderRel(home, name), fileRel)
	if oErr != nil {
		s.handleNotFound(w, r)
		return
	}
	frame := s.frameOrEmpty()
	skillHref := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	page := s.buildFramePage(r.Header, "/skills", filepath.Base(fileRel), frame)
	page.BackHref = skillHref
	if page.SignedIn {
		page.EditHref = skillHref + "/edit/" + fileRel
	}
	var htmlBody string
	if strings.HasSuffix(strings.ToLower(fileRel), ".md") {
		htmlBody = string(webviews.RenderMarkdown(opened.Text, nil))
	}
	s.renderPage(w, "skill_file.html", webviews.SkillFilePage{
		Page:       page,
		HTML:       webviews.RenderMarkdown(htmlBody, nil),
		Text:       opened.Text,
		Script:     strings.HasSuffix(fileRel, ".sh") || strings.HasSuffix(fileRel, ".py"),
		Skill:      name.String(),
		SkillHref:  skillHref,
		Shown:      fileRel,
		RenameHref: skillHref + "/rename/" + fileRel,
		DeleteHref: skillHref + "/delete/" + fileRel,
	})
}

func (s *Server) handleSkillFileEditPage(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	fileRel := r.PathValue("path")
	if !ok || err != nil || store.CheckSkillFilePath(fileRel) != nil {
		s.handleNotFound(w, r)
		return
	}
	root, _, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.handleNotFound(w, r)
		return
	}
	opened, oErr := store.ReadSkillFileText(root, skillFolderRel(home, name), fileRel)
	if oErr != nil {
		s.handleNotFound(w, r)
		return
	}
	frame := s.frameOrEmpty()
	skillHref := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	page := s.buildFramePage(r.Header, "/skills", "Edit "+fileRel, frame)
	page.BackHref = skillHref + "/files/" + fileRel
	s.renderPage(w, "edit.html", webviews.EditPage{
		Page:       page,
		Shown:      fileRel,
		Base:       opened.Hash,
		Back:       skillHref + "/files/" + fileRel,
		Text:       opened.Text,
		SendOnSave: page.Sync != nil && page.Sync.On(),
		Preview:    strings.HasSuffix(strings.ToLower(fileRel), ".md"),
	})
}

func (s *Server) handleSkillFileEditSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	fileRel := r.PathValue("path")
	if !okHome || err != nil || store.CheckSkillFilePath(fileRel) != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid skill file path.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Repository not found.")
		return
	}
	text := form.Get("text")
	if sErr := hubapi.NoSecret(fileRel, text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	folder := skillFolderRel(home, name)
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   store.SkillFilesTouched(folder, []string{fileRel}),
		Message: fmt.Sprintf("Edit %s in %s", fileRel, name.String()),
	}}, func() error {
		return store.SaveSkillFile(root, folder, fileRel, text, form.Get("base"))
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s/files/%s", skillHomeKey(home), name.String(), fileRel))
}

func (s *Server) handleSkillFileAddPage(w http.ResponseWriter, r *http.Request) {
	s.renderSkillFileChange(w, r, "add", "")
}

func (s *Server) handleSkillFileRenamePage(w http.ResponseWriter, r *http.Request) {
	s.renderSkillFileChange(w, r, "rename", r.PathValue("path"))
}

func (s *Server) handleSkillFileDeletePage(w http.ResponseWriter, r *http.Request) {
	s.renderSkillFileChange(w, r, "delete", r.PathValue("path"))
}

func (s *Server) renderSkillFileChange(w http.ResponseWriter, r *http.Request, op, path string) {
	home, ok := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !ok || err != nil {
		s.handleNotFound(w, r)
		return
	}
	frame := s.frameOrEmpty()
	skillHref := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	page := s.buildFramePage(r.Header, "/skills", strings.ToUpper(op[:1])+op[1:]+" file", frame)
	page.BackHref = skillHref
	s.renderPage(w, "skill_file_change.html", webviews.SkillFileChangePage{
		Page:   page,
		Stage:  "form",
		Action: skillHref + "/files",
		Op:     op,
		Path:   path,
		Folder: skillFolderRel(home, name),
		Cancel: skillHref,
		Button: strings.ToUpper(op[:1]) + op[1:],
		Danger: op == "delete",
	})
}

func (s *Server) handleSkillFilesChange(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Repository not found.")
		return
	}
	folder := skillFolderRel(home, name)
	op := form.Get("op")
	fileRel := form.Get("path")
	switch op {
	case "add":
		text := form.Get("text")
		if sErr := hubapi.NoSecret(fileRel, text); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
			return
		}
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    repoKind,
			Root:    root,
			Paths:   store.SkillFilesTouched(folder, []string{fileRel}),
			Message: fmt.Sprintf("Add %s to %s", fileRel, name.String()),
		}}, func() error {
			return store.AddSkillFile(root, folder, fileRel, text)
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
	case "rename":
		to := form.Get("to")
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    repoKind,
			Root:    root,
			Paths:   store.SkillFilesTouched(folder, []string{fileRel, to}),
			Message: fmt.Sprintf("Rename %s to %s in %s", fileRel, to, name.String()),
		}}, func() error {
			return store.RenameSkillFile(root, folder, fileRel, to)
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
	case "delete":
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    repoKind,
			Root:    root,
			Paths:   store.SkillFilesTouched(folder, []string{fileRel}),
			Message: fmt.Sprintf("Delete %s from %s", fileRel, name.String()),
		}}, func() error {
			return store.DeleteSkillFile(root, folder, fileRel)
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
	default:
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Unknown file operation.")
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String()))
}

func (s *Server) handleSkillsConfirm(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/skills", "Confirm skills action", frame)
	page.BackHref = "/skills"
	s.renderPage(w, "confirm.html", webviews.ConfirmPage{
		Page:   page,
		Back:   "/skills",
		Action: r.URL.Query().Get("action"),
		Skills: r.URL.Query()["skill"],
		Button: "Confirm",
		Danger: r.URL.Query().Get("action") == "delete",
	})
}

func (s *Server) handleSkillsBulk(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	action := form.Get("action")
	skills := form["skill"]
	if action == "delete" {
		for _, key := range skills {
			hPart, nPart, has := strings.Cut(key, "/")
			if !has {
				continue
			}
			home, okH := parseSkillHome(hPart)
			slug, err := kernel.NewSlug(nPart)
			if !okH || err != nil {
				continue
			}
			root, repoKind, hasRoot := s.skillRepoRoot(home)
			if !hasRoot {
				continue
			}
			folder := skillFolderRel(home, slug)
			full := filepath.Join(root, filepath.FromSlash(folder))
			if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
				Kind:    repoKind,
				Root:    root,
				Paths:   []string{folder},
				Message: "Remove skill " + slug.String(),
			}}, func() error {
				return os.RemoveAll(full) // #nosec G703 -- path constrained by validated kernel.Slug under repo root
			}); cErr != nil {
				hubapi.WriteChangeError(w, r, cErr)
				return
			}
		}
	}
	back := form.Get("back")
	if back == "" {
		back = "/skills"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleTidyPage(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPage(r.Header, "/skills", "Tidy up", snap, "global", false)
	page.BackHref = "/skills"
	dups := hubapi.FindTidyDuplicates(snap.Catalog)
	byProj := make(map[string][]webviews.TidyDuplicateRow)
	for _, d := range dups {
		for _, proj := range d.Projects {
			pStr := proj.String()
			byProj[pStr] = append(byProj[pStr], webviews.TidyDuplicateRow{
				Name:    d.Name.String(),
				Note:    "Also exists globally",
				Compare: fmt.Sprintf("/import/compare-copies?project=%s&name=%s", url.QueryEscape(pStr), url.QueryEscape(d.Name.String())),
				Field:   "dup:" + pStr + ":" + d.Name.String(),
				ID:      pStr + "/" + d.Name.String(),
			})
		}
	}
	var projSections []webviews.TidyProjectSection
	idx := 1
	for pname, rows := range byProj {
		projSections = append(projSections, webviews.TidyProjectSection{
			Num:        fmt.Sprintf("%02d", idx),
			Name:       pname,
			Duplicates: rows,
		})
		idx++
	}
	var outsideRows []webviews.TidyOutsideRow
	for _, o := range snap.Outside.Skills {
		outsideRows = append(outsideRows, webviews.TidyOutsideRow{
			Name:   o.Name,
			Source: o.Path,
			Field:  "outside:" + o.Key,
			Key:    o.Key,
		})
	}
	s.renderPage(w, "tidy.html", webviews.TidyPage{
		Page: page,
		V: webviews.TidyView{
			Outside:  outsideRows,
			Projects: projSections,
		},
	})
}

func (s *Server) handleTidyRun(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	actor := hubapi.OwnerActor(r.Header, form.Get("csrf"))
	for k, vals := range form {
		if !strings.HasPrefix(k, "dup:") || len(vals) == 0 {
			continue
		}
		parts := strings.SplitN(strings.TrimPrefix(k, "dup:"), ":", 2)
		if len(parts) != 2 {
			continue
		}
		pSlug, pErr := kernel.NewSlug(parts[0])
		nSlug, nErr := kernel.NewSlug(parts[1])
		if pErr != nil || nErr != nil {
			continue
		}
		if vals[0] == "global" {
			if _, err := hubapi.TidyKeepGlobal(s.state, actor, pSlug, nSlug); err != nil {
				hubapi.WriteChangeError(w, r, err)
				return
			}
		}
	}
	s.finishSave(w, r, "/skills/tidy")
}

// ---------------------------------------------------------------- Skill Updates & GitHub Discovery

func (s *Server) handleSkillUpdatesList(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPage(r.Header, "/skills", "Skill updates", snap, "global", false)
	page.BackHref = "/skills"
	var rows []webviews.UpdateRow
	for _, sk := range snap.Catalog.Skills {
		if sk.Source == nil || *sk.Source == "" {
			continue
		}
		homeStr := skillHomeKey(sk.Home)
		rows = append(rows, webviews.UpdateRow{
			Name:    sk.Name.String(),
			HomeKey: homeStr,
			State:   "Up to date",
			Source:  *sk.Source,
			Href:    fmt.Sprintf("/skills/%s/%s/update", homeStr, sk.Name.String()),
		})
	}
	s.renderPage(w, "updates.html", webviews.UpdatesPage{
		Page:       page,
		SendOnSave: page.Sync != nil && page.Sync.On(),
		Rows:       rows,
	})
}

func (s *Server) handleSkillUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/skills/updates")
}

func (s *Server) handleSkillUpdatesAllPage(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/skills", "Update all skills", frame)
	page.BackHref = "/skills/updates"
	s.renderPage(w, "updates_all.html", webviews.UpdatesAllPage{
		Page:       page,
		Checked:    true,
		SendOnSave: page.Sync != nil && page.Sync.On(),
		SyncActive: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleSkillUpdatesAllApply(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/skills/updates")
}

func (s *Server) handleSkillUpdatesAuto(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/skills/updates"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleSkillUpdatePreview(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !ok || err != nil {
		s.handleNotFound(w, r)
		return
	}
	frame := s.frameOrEmpty()
	href := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	page := s.buildFramePage(r.Header, "/skills", "Update "+name.String(), frame)
	page.BackHref = href
	s.renderPage(w, "update.html", webviews.UpdatePage{
		Page:       page,
		State:      "Up to date",
		Checked:    true,
		SendOnSave: page.Sync != nil && page.Sync.On(),
		Action:     href + "/update",
	})
}

func (s *Server) handleSkillUpdateApply(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s", r.PathValue("home"), r.PathValue("name")))
}

func (s *Server) handleAddGitHubForm(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/skills", "Add from GitHub", frame)
	page.BackHref = "/skills"
	targets := []webviews.TargetOption{{Value: "private", Label: "Global (private)"}}
	if s.state.Sources.PublicSkills != "" {
		targets = append(targets, webviews.TargetOption{Value: "public", Label: "Public skills"})
	}
	for _, p := range frame.Projects {
		targets = append(targets, webviews.TargetOption{Value: "project:" + p.Project.String(), Label: p.Project.String()})
	}
	s.renderPage(w, "add_github.html", webviews.AddGitHubPage{
		Page:       page,
		Target:     "private",
		Targets:    targets,
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleAddGitHubDiscover(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/skills", "Add from GitHub", frame)
	page.BackHref = "/skills"
	s.renderPage(w, "add_github.html", webviews.AddGitHubPage{
		Page:       page,
		RepoInput:  strings.TrimSpace(form.Get("repo")),
		GitRef:     strings.TrimSpace(form.Get("git_ref")),
		Target:     form.Get("target"),
		Targets:    []webviews.TargetOption{{Value: "private", Label: "Global (private)"}},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleAddGitHubInstall(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/skills"
	}
	s.finishSave(w, r, back)
}

// ---------------------------------------------------------------- Import Handlers

func (s *Server) handleImportOverview(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/skills#outside", http.StatusSeeOther)
}

func (s *Server) handleImportSkill(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/skills"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleImportSkillTheirs(w http.ResponseWriter, r *http.Request) {
	s.handleImportSkill(w, r)
}

func (s *Server) handleImportAllSkills(w http.ResponseWriter, r *http.Request) {
	s.handleImportSkill(w, r)
}

func (s *Server) handleImportKeep(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(form.Get("key"))
	if key != "" {
		if _, err := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), "Keep outside item "+key, func(pl *catalog.Placements) error {
			for _, existing := range pl.Keep.Items {
				if existing == key {
					return nil
				}
			}
			pl.Keep.Items = append(pl.Keep.Items, key)
			return nil
		}); err != nil {
			hubapi.WriteChangeError(w, r, err)
			return
		}
	}
	back := form.Get("back")
	if back == "" {
		back = "/skills"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleImportCompare(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/skills", "Compare", frame)
	page.BackHref = "/skills"
	s.renderPage(w, "compare.html", webviews.ComparePage{
		Page: page,
		V: webviews.CompareView{
			Key:  r.URL.Query().Get("key"),
			Back: "/skills",
		},
	})
}

func (s *Server) handleCompareCopies(w http.ResponseWriter, r *http.Request) {
	s.handleImportCompare(w, r)
}
