package web

import (
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

// ---------------------------------------------------------------- Live Work Board

func (s *Server) handleBoardPage(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/board", "Work Board", frame)

	var (
		needs        []webviews.BoardNeedItem
		groups       []webviews.BoardWorkstreamGroup
		done         []webviews.BoardDoneItem
		machineRows  []webviews.BoardMachineRow
		activeWS     []webviews.BoardWorkstreamRow
		projFilters  []webviews.BoardFilterChip
		machFilters  []webviews.BoardFilterChip
		selectedProj = r.URL.Query().Get("project")
		selectedMach = r.URL.Query().Get("machine")
		seenProj     = map[string]struct{}{}
	)

	if s.state.Board != nil {
		for _, rep := range s.state.Board.ListReports() {
			machFilters = append(machFilters, webviews.BoardFilterChip{
				Value:  rep.MachineID,
				Label:  rep.MachineName,
				Href:   "/board?machine=" + rep.MachineID,
				Active: selectedMach == rep.MachineID,
			})
			machineRows = append(machineRows, webviews.BoardMachineRow{
				MachineName:          rep.MachineName,
				FreshnessClass:       "ok",
				FreshnessLabel:       "Live",
				LastSeen:             formatRelTime(rep.CollectedAt),
				ProjectsCount:        len(rep.Projects),
				ThreadsCount:         len(rep.Threads),
				RemoteActionsEnabled: rep.RemoteActionsEnabled,
				IsThisMachine:        strings.EqualFold(rep.MachineName, s.state.HubName),
			})
			projTitle := map[string]string{}
			for _, p := range rep.Projects {
				projTitle[p.ProjectID] = p.Title
				if _, ok := seenProj[p.ProjectID]; !ok {
					seenProj[p.ProjectID] = struct{}{}
					projFilters = append(projFilters, webviews.BoardFilterChip{
						Value:  p.ProjectID,
						Label:  p.Title,
						Href:   "/board?project=" + p.ProjectID,
						Active: selectedProj == p.ProjectID,
					})
				}
			}
			for _, ws := range rep.Workstreams {
				branch := ""
				if ws.Branch != nil {
					branch = *ws.Branch
				}
				notes := ""
				if ws.Notes != nil {
					notes = *ws.Notes
				}
				activeWS = append(activeWS, webviews.BoardWorkstreamRow{
					ID:           ws.ID,
					MachineID:    rep.MachineID,
					MachineName:  rep.MachineName,
					ProjectSlug:  ws.ProjectID,
					ProjectTitle: projTitle[ws.ProjectID],
					Title:        ws.Title,
					PhaseClass:   string(ws.Phase),
					LEDClass:     "live",
					StatusTone:   "ok",
					StatusLabel:  string(ws.Phase),
					Branch:       branch,
					Notes:        notes,
				})
			}
			for _, d := range rep.RecentDone {
				completedAt := ""
				if d.CompletedAt != nil {
					completedAt = *d.CompletedAt
				}
				done = append(done, webviews.BoardDoneItem{
					ProjectSlug:  d.ProjectID,
					ProjectTitle: projTitle[d.ProjectID],
					MachineID:    rep.MachineID,
					Title:        d.Title,
					CompletedAt:  completedAt,
				})
			}
			for _, item := range rep.WaitingOnYou {
				needs = append(needs, webviews.BoardNeedItem{
					ID:                   item.ID,
					ProjectSlug:          item.ProjectTitle,
					ProjectTitle:         item.ProjectTitle,
					MachineID:            rep.MachineID,
					MachineName:          rep.MachineName,
					KindLabel:            string(item.Kind),
					UpdatedLabel:         item.UpdatedAt,
					Headline:             item.Headline,
					ContextSnippet:       item.ContextSnippet,
					RemoteActionsEnabled: rep.RemoteActionsEnabled,
					IsThisMachine:        strings.EqualFold(rep.MachineName, s.state.HubName),
					ThreadID:             item.ThreadID,
					Choices:              item.Choices,
				})
			}
		}
	}

	if len(activeWS) > 0 {
		groups = append(groups, webviews.BoardWorkstreamGroup{
			Key:      "active",
			Label:    "Active",
			LEDClass: "live",
			Rows:     activeWS,
		})
	}
	s.renderPage(w, "board.html", webviews.BoardPage{
		Page:                 page,
		ProjectFilters:       projFilters,
		MachineFilters:       machFilters,
		SelectedProject:      selectedProj,
		MultiMachine:         len(machineRows) > 1,
		HasActiveWorkstreams: len(activeWS) > 0,
		Needs:                needs,
		Groups:               groups,
		Done:                 done,
		Machines:             machineRows,
	})
}

func (s *Server) handleBoardAction(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Board != nil {
		now := nowUnix()
		req := board.ActionRequest{
			ID:              "act_" + webauth.Token()[:16],
			TargetMachineID: strings.TrimSpace(form.Get("machine_id")),
			Action: board.Action{
				Value: board.ActionReplyThread{
					ThreadID: strings.TrimSpace(form.Get("thread_id")),
					Message:  strings.TrimSpace(form.Get("message")),
				},
			},
			CreatedAt: now,
			ExpiresAt: now + 300,
		}
		if err := s.state.Board.EnqueueAction(req); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
		s.state.UIEvents.BumpTopic(webauth.UITopicBoard)
	}
	s.finishSave(w, r, "/board")
}

// ---------------------------------------------------------------- Cookies

func (s *Server) handleCookiesPage(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/cookies", "Cookies", frame)
	if s.state.Writer == nil || !s.state.Writer.Settings().Cookies || s.state.Cookies == nil {
		s.renderPage(w, "cookies_off.html", webviews.CookiesOffPage{Page: page})
		return
	}
	idx, iErr := s.state.Cookies.Index()
	if iErr != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	show := r.URL.Query().Get("show")

	var machRows []webviews.CookieMachineRow
	for _, cl := range s.state.Writer.Clients.List() {
		role := "off"
		if rCfg, ok := idx.Machines[cl.ID]; ok {
			role = string(rCfg.Role)
		}
		machRows = append(machRows, webviews.CookieMachineRow{
			ID:   cl.ID,
			Name: cl.Machine,
			Role: role,
		})
	}

	ruleByDomain := make(map[string]cookies.Verdict, len(idx.Policy.Rules))
	for _, rule := range idx.Policy.Rules {
		ruleByDomain[rule.Pattern] = rule.Verdict
	}
	var rows []webviews.CookieDomainRow
	for domain, entry := range idx.Domains {
		if q != "" && !strings.Contains(strings.ToLower(domain), strings.ToLower(q)) {
			continue
		}
		verdict, hasRule := ruleByDomain[domain]
		status := webviews.CookieStatusUnset
		if hasRule && verdict == cookies.VerdictKeep {
			status = webviews.CookieStatusKept
		} else if hasRule && verdict == cookies.VerdictRevoke {
			status = webviews.CookieStatusRevoked
		}
		var syncedTS uint64
		if entry.Updated > 0 {
			syncedTS = uint64(entry.Updated)
		}
		rows = append(rows, webviews.CookieDomainRow{
			ID:      domain,
			Domain:  domain,
			InVault: len(entry.Cookies) > 0,
			Synced:  formatDay(syncedTS),
			Count:   len(entry.Cookies),
			Status:  status,
			HasRule: hasRule,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Domain < rows[j].Domain })

	s.renderPage(w, "cookies.html", webviews.CookiesPage{
		Page: page,
		Show: show,
		V: webviews.CookiesView{
			Machines:  machRows,
			Blocklist: idx.Policy.EffectiveMode() == cookies.ModeBlocklist,
			HubHost:   s.state.Cookies.HubHost(),
			Q:         q,
			Rows:      rows,
		},
	})
}

func (s *Server) handleCookieDrawer(w http.ResponseWriter, r *http.Request) {
	domain := r.PathValue("domain")
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/cookies", domain, frame)
	s.renderPartial(w, "cookies_drawer.html", webviews.CookiesDrawerFragment{
		Page: page,
		D: webviews.CookieDrawerView{
			ID:     domain,
			Domain: domain,
			Status: webviews.CookieStatusUnset,
		},
	})
}

func (s *Server) handleCookiesToggle(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	enable := form.Get("enabled") == "1" || form.Get("enabled") == "on" || form.Get("enabled") == "true"
	if enable {
		if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmCookiesOn) {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to turn on browser sign-in sync.")
			return
		}
		if s.state.Cookies != nil {
			ignoreErr(s.state.Cookies.On())
		}
	} else if s.state.Cookies != nil {
		ignoreErr(s.state.Cookies.Off())
	}
	st := s.state.Writer.Settings()
	st.Cookies = enable
	if err := s.state.Writer.SaveSettings(st); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.Invalidate()
	s.finishSave(w, r, "/settings#cookies")
}

func (s *Server) handleCookiesKeep(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Cookies != nil {
		if err := s.state.Cookies.Keep(strings.TrimSpace(form.Get("domain")), nil); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, "/cookies")
}

func (s *Server) handleCookiesRemove(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Cookies != nil {
		if _, err := s.state.Cookies.Remove(strings.TrimSpace(form.Get("domain"))); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, "/cookies")
}

func (s *Server) handleCookiesRevoke(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Cookies != nil {
		if err := s.state.Cookies.Revoke(strings.TrimSpace(form.Get("domain")), nil); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, "/cookies")
}

func (s *Server) handleCookiesRevokeAll(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmCookiesRevokeAll) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to revoke all synced cookies.")
		return
	}
	if s.state.Cookies != nil {
		if _, err := s.state.Cookies.RevokeAll(); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
			return
		}
	}
	s.finishSave(w, r, "/cookies")
}

func (s *Server) handleCookiesPolicy(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	mode := cookies.ModeAllowlist
	if form.Get("mode") == "blocklist" {
		if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmCookiesBlocklist) {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to enable blocklist mode.")
			return
		}
		mode = cookies.ModeBlocklist
	}
	if s.state.Cookies != nil {
		if err := s.state.Cookies.SetMode(mode); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, "/cookies")
}

func (s *Server) handleCookiesRole(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	role := cookies.RoleOff
	switch form.Get("role") {
	case "source":
		role = cookies.RoleSource
	case "sink":
		role = cookies.RoleSink
	case "both":
		role = cookies.RoleBoth
	}
	if s.state.Cookies != nil {
		if err := s.state.Cookies.SetRole(r.PathValue("id"), role, nil); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, "/cookies")
}

// ---------------------------------------------------------------- Machines

func (s *Server) buildMachinesList() []webviews.Machine {
	clientsByMachine := make(map[string][]webviews.PairedClient)
	if s.state.Writer != nil {
		for _, cl := range s.state.Writer.Clients.List() {
			gwLive := false
			gwState := "Not connected"
			if s.state.Gateway != nil {
				if held, ok := s.state.Gateway.Tokens.Held(cl.ID); ok && held.Kind == gateway.HeldActive {
					gwLive = true
					gwState = "Active"
				}
			}
			status := "Paired"
			cls := "ok"
			if cl.LastSeen == nil {
				status = "Waiting for first sync"
				cls = "muted"
			}
			ver := ""
			if cl.ClientVersion != nil {
				ver = *cl.ClientVersion
			}
			pc := webviews.PairedClient{
				ID:          cl.ID,
				User:        cl.User,
				Status:      status,
				Class:       cls,
				Version:     ver,
				Gateway:     gwState,
				GatewayLive: gwLive,
			}
			key := strings.ToLower(cl.Machine)
			clientsByMachine[key] = append(clientsByMachine[key], pc)
		}
	}

	var machines []webviews.Machine
	hubHarnesses := make([]webviews.HarnessLine, 0)
	if mf, err := s.state.MachineFacts(); err == nil && mf != nil {
		for _, hv := range mf.Harnesses {
			if !hv.Present {
				continue
			}
			skillCount := 0
			for _, d := range hv.SkillDirs {
				skillCount += len(d.Entries)
			}
			hubHarnesses = append(hubHarnesses, webviews.HarnessLine{
				Icon:   webviews.Icon(hv.Kind),
				Name:   webviews.ShortHarnessName(hv.Kind),
				Skills: webviews.Plural(skillCount, "skill", "skills"),
			})
		}
	}
	machines = append(machines, webviews.Machine{
		Name:      s.state.HubName,
		Hub:       true,
		Summary:   "Hub machine",
		Clients:   clientsByMachine[strings.ToLower(s.state.HubName)],
		Harnesses: hubHarnesses,
	})

	seen := map[string]struct{}{strings.ToLower(s.state.HubName): {}}
	for _, name := range s.state.KnownMachines() {
		low := strings.ToLower(name)
		if _, ok := seen[low]; ok {
			continue
		}
		seen[low] = struct{}{}
		cls := clientsByMachine[low]
		summary := "Not paired yet"
		if len(cls) > 0 {
			summary = webviews.Plural(len(cls), "paired account", "paired accounts")
		}
		machines = append(machines, webviews.Machine{
			Name:    name,
			Summary: summary,
			Clients: cls,
		})
	}
	return machines
}

func (s *Server) handleMachinesPage(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/machines", "Machines", frame)
	machines := s.buildMachinesList()
	page.Totals = webviews.Plural(len(machines), "machine", "machines")
	s.renderPage(w, "machines.html", webviews.MachinesPage{
		Page:     page,
		Machines: machines,
	})
}

func (s *Server) handleMachinesListFragment(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/machines", "Machines", frame)
	s.renderPartial(w, "machines_list.html", webviews.MachinesListFragment{
		Page:     page,
		Machines: s.buildMachinesList(),
	})
}

func (s *Server) handleMachinesPairCode(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	wr := s.state.Writer
	codeTok, err := signer.IssuePairingCode(wr.StateDir, hubapi.PairingTTL)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	code := codeTok.Expose()
	origin := wr.Origin
	cmd := fmt.Sprintf("mxtp pair %s %s", origin, code)
	if hubapi.HasBuilds(wr.StateDir) {
		cmd = hubapi.InstallCommand(origin, code)
	}
	deepLink := webauth.PairURI(origin, code)
	qrSVG := ""
	if svg, okQR := webauth.QRSVG(deepLink); okQR {
		qrSVG = svg
	}
	webauth.MarkNoCompress(w)
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/machines", "Machines", frame)
	s.renderPage(w, "machines.html", webviews.MachinesPage{
		Page:         page,
		Machines:     s.buildMachinesList(),
		PairCode:     code,
		PairHubURL:   origin,
		PairDeepLink: deepLink,
		PairQRSVG:    template.HTML(qrSVG), // #nosec G203 -- generated locally by trusted webauth.QRSVG
		PairCommand:  cmd,
	})
}

func (s *Server) handleMachinesForget(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(form.Get("machine"))
	if name != "" && !strings.EqualFold(name, s.state.HubName) {
		_, mErr := s.state.Writer.Machines.Remove(name)
		ignoreErr(mErr)
		_, cErr := s.state.Writer.Clients.RemoveMachine(name)
		ignoreErr(cErr)
		hubapi.ForgetUnpairedGateway(s.state)
		hubapi.ForgetUnpairedBoard(s.state)
		s.state.UIEvents.Bump()
	}
	s.finishSave(w, r, "/machines")
}

func (s *Server) handleMachineUnpair(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	if err := s.state.Writer.Clients.Remove(r.PathValue("id")); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	hubapi.ForgetUnpairedGateway(s.state)
	hubapi.ForgetUnpairedBoard(s.state)
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/machines")
}

func (s *Server) handleMachineGatewayRevoke(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmRevokeGWPrefix+id) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to revoke this gateway token.")
		return
	}
	if s.state.Gateway != nil {
		if _, err := s.state.Gateway.Tokens.Revoke(id); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		s.state.UIEvents.Bump()
	}
	s.finishSave(w, r, "/machines")
}

// ---------------------------------------------------------------- Settings

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, newTok *webviews.NewCLITokenView, tokErr string) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/settings", "Settings", frame)

	var (
		settingsSync *webviews.SettingsSyncView
		pushAfter    bool
		subagents    bool
		cookiesPtr   *bool
		keys         []webviews.SettingsKeyRow
		updates      []webviews.UpdateHistoryRow
		tokens       []webviews.CLITokenRow
		connApps     []webviews.ConnectedAppRow
		remoteMCPURL string
		oauthPRURL   string
		oauthASURL   string
		pvView       webviews.PasskeyVerificationView
		artView      *webviews.SettingsArtifactsView
		gwSummary    webviews.GatewayUseSummary
	)

	if s.state.Writer != nil {
		wr := s.state.Writer
		st := wr.Settings()
		pushAfter = st.PushAfterSave
		subagents = st.Subagents
		if s.state.Cookies != nil {
			c := st.Cookies
			cookiesPtr = &c
		}
		if page.Sync != nil {
			settingsSync = &webviews.SettingsSyncView{State: *page.Sync}
		}
		for _, k := range wr.Signer.Keys() {
			addedBy := ""
			if k.AddedBy != nil {
				addedBy = *k.AddedBy
			}
			lastUsed := "never"
			if k.LastUsed != nil {
				lastUsed = formatDay(*k.LastUsed)
			}
			keys = append(keys, webviews.SettingsKeyRow{
				ID:       k.ID,
				Name:     k.Name,
				Added:    formatDay(k.Added),
				AddedBy:  addedBy,
				LastUsed: lastUsed,
			})
		}
		if tokList, tErr := wr.Tokens.List(); tErr == nil {
			for _, rec := range tokList {
				lu := "never"
				if rec.LastUsed != nil {
					lu = formatDay(*rec.LastUsed)
				}
				tokens = append(tokens, webviews.CLITokenRow{
					ID:       rec.ID,
					Name:     rec.Name,
					Created:  formatDay(rec.Created),
					LastUsed: lu,
				})
			}
		}
		for _, app := range wr.OAuth.ListConnectedApps() {
			connApps = append(connApps, webviews.ConnectedAppRow{
				ID:         app.ID,
				Name:       app.Name,
				ScopeLabel: app.ScopeLabel,
				Created:    app.Created,
				LastUsed:   app.LastUsed,
			})
		}
		origin := strings.TrimRight(wr.Origin, "/")
		remoteMCPURL = origin + "/mcp"
		oauthPRURL = origin + "/.well-known/oauth-protected-resource/mcp"
		oauthASURL = origin + "/.well-known/oauth-authorization-server"

		curSecs := wr.Auth.VerifyTTLSecs()
		var opts []webviews.PasskeyWindowOption
		for _, opt := range webauth.VerifyTTLOptions {
			opts = append(opts, webviews.PasskeyWindowOption{
				Secs:     int64(opt.Seconds), // #nosec G115 -- allowlisted TTL <= 7 days
				Label:    opt.Label,
				Selected: opt.Seconds == curSecs,
			})
		}
		unlockedLeft := ""
		if sessKey, hasSess := wr.Auth.SessionKey(r.Header); hasSess {
			if rem, unlocked := wr.Auth.VerifiedRemainingSecs(sessKey); unlocked {
				unlockedLeft = fmt.Sprintf("%d min", (rem+59)/60)
			}
		}
		pvView = webviews.PasskeyVerificationView{
			CurrentSecs:  int64(curSecs), // #nosec G115 -- allowlisted TTL <= 7 days
			Options:      opts,
			UnlockedLeft: unlockedLeft,
		}

		nums := wr.Releases.Numbers()
		for i := len(nums) - 1; i >= 0 && len(updates) < 20; i-- {
			updates = append(updates, webviews.UpdateHistoryRow{
				Number: nums[i],
			})
		}
	}

	if s.state.Artifacts != nil {
		cfg := s.artifacts.Config()
		enabled := s.state.ArtifactsActive() != nil
		usage := s.state.Artifacts.UsageBytes()
		quota := s.state.Artifacts.QuotaBytes()
		pct := 0
		if quota > 0 {
			pct = int((usage * 100) / quota) // #nosec G115 -- bounded percentage
		}
		artView = &webviews.SettingsArtifactsView{
			Enabled:   enabled,
			Listener:  cfg.Listener(),
			Bind:      cfg.Bind,
			BindInput: cfg.Bind,
			ShareURL:  cfg.PublicURL,
			Usage:     humanBytes(usage),
			Quota:     humanBytes(quota),
			Percent:   pct,
		}
	}

	if s.state.Gateway != nil && s.state.Gateway.Log != nil {
		entries := s.state.Gateway.Log.Recent(100)
		gwSummary.Total = len(entries)
		for _, e := range entries {
			if e.EffectiveVerdict().Slug() == "allowed" {
				gwSummary.Allowed++
			} else {
				gwSummary.Denied++
			}
		}
		if len(entries) > 0 {
			gwSummary.LatestServer = entries[0].Server
			gwSummary.LatestTool = entries[0].Tool
			gwSummary.LatestWhen = formatRelTime(entries[0].At)
			gwSummary.LatestAllowed = entries[0].EffectiveVerdict().Slug() == "allowed"
		}
	}

	hubUpdStatus := "Up to date"
	hubUpdAvail := false
	hubUpdLabel := "Update Hub"
	if s.state.HubUpdater != nil {
		ust := s.state.HubUpdater.Status()
		hubUpdStatus = string(ust.State)
		if ust.State == webauth.HubUpdateAvailable && ust.LatestVersion != nil {
			hubUpdAvail = true
			hubUpdStatus = "v" + *ust.LatestVersion + " available"
			hubUpdLabel = "Update to v" + *ust.LatestVersion
		}
	}

	s.renderPage(w, "settings.html", webviews.SettingsPage{
		Page:                      page,
		Sync:                      settingsSync,
		PushAfterSave:             pushAfter,
		HubVersion:                s.hubVersion,
		HubUpdateStatus:           hubUpdStatus,
		HubUpdateAvailable:        hubUpdAvail,
		HubUpdateActionLabel:      hubUpdLabel,
		OffersSend:                page.SignedIn,
		Updates:                   updates,
		Keys:                      keys,
		PasskeyVerification:       pvView,
		NewToken:                  newTok,
		TokenError:                tokErr,
		Tokens:                    tokens,
		RemoteMCPURL:              remoteMCPURL,
		OAuthProtectedResourceURL: oauthPRURL,
		OAuthAuthServerURL:        oauthASURL,
		ConnectedApps:             connApps,
		Dream:                     s.buildDreamView(),
		Subagents:                 subagents,
		Cookies:                   cookiesPtr,
		Artifacts:                 artView,
		GatewaySummary:            gwSummary,
	})
}

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.renderSettings(w, r, nil, "")
}

func (s *Server) handleSettingsSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.Writer.Settings()
	st.PushAfterSave = form.Get("push_after_save") == "1" || form.Get("push_after_save") == "on" || form.Get("push_after_save") == "true"
	if err := s.state.Writer.SaveSettings(st); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.finishSave(w, r, "/settings")
}

func (s *Server) handleSignOutEverywhere(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	wr := s.state.Writer
	wr.Auth.EndAll()
	s.state.UIEvents.Bump()
	w.Header().Set("Set-Cookie", wr.Auth.ClearCookieHeader())
	http.Redirect(w, r, "/signin?next=/settings", http.StatusSeeOther)
}

func (s *Server) handleSavePasskeyWindow(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	secs, err := strconv.ParseUint(strings.TrimSpace(form.Get("window")), 10, 64)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid verification window.")
		return
	}
	if err := s.state.Writer.Auth.UpdateVerifyTTL(secs, sessKey, form.Get("grant"), webauth.ConfirmPasskeyWindow); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/settings#passkeys")
}

func (s *Server) handleLockPasskeyVerification(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.state.Writer.Auth.LockVerification()
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/settings#passkeys")
}

func (s *Server) handleRemoveKey(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	keyID := r.PathValue("id")
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, webauth.ConfirmRemoveKey(keyID)) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to remove a passkey.")
		return
	}
	if err := s.state.Writer.Signer.Remove(keyID); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.Writer.Auth.EndSessionsOf(keyID)
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/settings#passkeys")
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, webauth.ConfirmCreateToken) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to create a CLI token.")
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	rec, rawTok, err := s.state.Writer.Tokens.Create(name)
	if err != nil {
		s.renderSettings(w, r, nil, err.Error())
		return
	}
	webauth.MarkNoCompress(w)
	s.state.UIEvents.Bump()
	s.renderSettings(w, r, &webviews.NewCLITokenView{
		Name:    rec.Name,
		Command: "mxtp login " + s.state.Writer.Origin,
		Token:   rawTok.Expose(),
	}, "")
}

func (s *Server) handleRemoveToken(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	if _, err := s.state.Writer.Tokens.Remove(r.PathValue("id")); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/settings#tokens")
}

func (s *Server) handleRevokeConnectedApp(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	csrf := csrfHeader(r.Header)
	if csrf == "" {
		if form, err := readBoundedForm(r, maxSmallJSONBytes); err == nil {
			csrf = form.Get("csrf")
		}
	}
	if !s.state.Writer.Authorised(r.Header, csrf) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	removed, err := s.state.Writer.OAuth.RevokeGrant(r.PathValue("id"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	if removed {
		s.state.UIEvents.Bump()
	}
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, map[string]bool{"revoked": removed})
		return
	}
	http.Redirect(w, r, "/settings#connected-apps", http.StatusSeeOther)
}
