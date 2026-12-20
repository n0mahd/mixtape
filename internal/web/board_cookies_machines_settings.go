package web

import (
	"fmt"
	"html/template"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func boardBlockerKindLabel(kind board.BlockerKind) string {
	switch kind {
	case board.BlockerApprovalRequest:
		return "Approval"
	case board.BlockerUserInputRequest:
		return "Input needed"
	case board.BlockerSecretRequest:
		return "Secret"
	case board.BlockerLinkRequest:
		return "Link needed"
	case board.BlockerWorkflowWait:
		return "Workflow wait"
	case board.BlockerAssistantQuestion:
		return "Asked"
	case board.BlockerBoardMdWaiting:
		return "Waiting"
	default:
		return string(kind)
	}
}

func boardLocalOnlyReason(kind board.BlockerKind) string {
	switch kind {
	case board.BlockerApprovalRequest:
		return "Open in T3 Code to approve — tool approvals stay local on that machine."
	case board.BlockerSecretRequest:
		return "Open in T3 Code to enter this secret — secrets never transit the Work Board."
	case board.BlockerLinkRequest:
		return "Open in T3 Code to link or authenticate this account locally."
	case board.BlockerUserInputRequest, board.BlockerWorkflowWait, board.BlockerAssistantQuestion, board.BlockerBoardMdWaiting:
		return ""
	default:
		return ""
	}
}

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
		blockedRows  []webviews.BoardWorkstreamRow
		workingRows  []webviews.BoardWorkstreamRow
		reviewRows   []webviews.BoardWorkstreamRow
		mergedRows   []webviews.BoardWorkstreamRow
		projFilters  []webviews.BoardFilterChip
		machFilters  []webviews.BoardFilterChip
		selectedProj = r.URL.Query().Get("project")
		selectedMach = r.URL.Query().Get("machine")
		seenProj     = map[string]struct{}{}
	)

	if s.state.Board != nil {
		reports := s.state.Board.ListReports()
		sort.Slice(reports, func(i, j int) bool {
			return strings.ToLower(reports[i].MachineName) < strings.ToLower(reports[j].MachineName)
		})
		for _, rep := range reports {
			machFilters = append(machFilters, webviews.BoardFilterChip{
				Value:     rep.MachineID,
				Label:     rep.MachineName,
				Href:      "/board?machine=" + rep.MachineID,
				Active:    selectedMach == rep.MachineID,
				Freshness: "live",
			})
			machineRows = append(machineRows, webviews.BoardMachineRow{
				MachineName:          rep.MachineName,
				FreshnessClass:       "live",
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
				row := webviews.BoardWorkstreamRow{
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
				}
				switch ws.Phase {
				case board.WorkstreamBlocked:
					row.LEDClass = "err"
					row.StatusTone = "warn"
					row.StatusLabel = "Blocked"
					blockedRows = append(blockedRows, row)
				case board.WorkstreamReadyForReview:
					row.LEDClass = "warn"
					row.StatusTone = "warn"
					row.StatusLabel = "Ready for review"
					reviewRows = append(reviewRows, row)
				case board.WorkstreamMergedAwaitingDeploy:
					row.LEDClass = "merged"
					row.StatusTone = "merged"
					row.StatusLabel = "Merged — awaiting deploy"
					mergedRows = append(mergedRows, row)
				case board.WorkstreamDone:
					// Completed workstreams belong in RecentDone.
				case board.WorkstreamWorking:
					row.LEDClass = "pulse"
					row.StatusTone = "ok"
					row.StatusLabel = "Working"
					workingRows = append(workingRows, row)
				default:
					row.LEDClass = "pulse"
					row.StatusTone = "ok"
					row.StatusLabel = "Working"
					workingRows = append(workingRows, row)
				}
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
				var previews []webviews.BoardPreviewCard
				for _, prev := range item.Previews {
					fn, ok := prev.Filename()
					if !ok || !s.state.Board.HasPreview(rep.MachineID, fn) {
						continue
					}
					isHTML := prev.Kind == board.PreviewHTMLRender
					kindLbl := "Image"
					if isHTML {
						kindLbl = "HTML"
					}
					title := prev.Title
					if title == "" {
						title = "Preview"
					}
					previews = append(previews, webviews.BoardPreviewCard{
						KindLabel: kindLbl,
						Title:     title,
						URL:       fmt.Sprintf("/board/preview/%s/%s", rep.MachineID, fn),
						IsHTML:    isHTML,
					})
				}
				localOnly := boardLocalOnlyReason(item.Kind)
				wfRun := ""
				if item.WorkflowRunID != nil {
					wfRun = *item.WorkflowRunID
				}
				wfWait := ""
				if item.WorkflowWaitName != nil {
					wfWait = *item.WorkflowWaitName
				}
				needs = append(needs, webviews.BoardNeedItem{
					ID:                   item.ID,
					ProjectSlug:          item.ProjectTitle,
					ProjectTitle:         item.ProjectTitle,
					MachineID:            rep.MachineID,
					MachineName:          rep.MachineName,
					KindLabel:            boardBlockerKindLabel(item.Kind),
					UpdatedLabel:         item.UpdatedAt,
					Headline:             item.Headline,
					ContextSnippet:       item.ContextSnippet,
					Previews:             previews,
					IsLocalOnlyKind:      localOnly != "",
					LocalOnlyReason:      localOnly,
					IsWorkflowWait:       item.Kind == board.BlockerWorkflowWait,
					WorkflowRunID:        wfRun,
					WorkflowWaitName:     wfWait,
					RemoteActionsEnabled: rep.RemoteActionsEnabled,
					IsThisMachine:        strings.EqualFold(rep.MachineName, s.state.HubName),
					ThreadID:             item.ThreadID,
					Choices:              item.Choices,
				})
			}
		}
	}

	if len(blockedRows) > 0 {
		groups = append(groups, webviews.BoardWorkstreamGroup{
			Key:      "blocked",
			Label:    "Blocked",
			LEDClass: "err",
			Rows:     blockedRows,
		})
	}
	if len(workingRows) > 0 {
		groups = append(groups, webviews.BoardWorkstreamGroup{
			Key:      "working",
			Label:    "Working",
			LEDClass: "pulse",
			Rows:     workingRows,
		})
	}
	if len(reviewRows) > 0 {
		groups = append(groups, webviews.BoardWorkstreamGroup{
			Key:      "review",
			Label:    "Ready for review",
			LEDClass: "warn",
			Rows:     reviewRows,
		})
	}
	if len(mergedRows) > 0 {
		groups = append(groups, webviews.BoardWorkstreamGroup{
			Key:      "merged",
			Label:    "Merged — awaiting deploy",
			Subtitle: "Merged ≠ Done — awaiting live deploy & verification",
			LEDClass: "merged",
			Rows:     mergedRows,
		})
	}

	if len(machineRows) == 0 {
		page.Totals = "No machines reporting yet"
	} else {
		page.Totals = fmt.Sprintf("%s · %d live", webviews.Plural(len(machineRows), "machine", "machines"), len(machineRows))
	}
	markFramesSelf(w)
	s.renderPage(w, "board.html", webviews.BoardPage{
		Page:                 page,
		ProjectFilters:       projFilters,
		MachineFilters:       machFilters,
		SelectedProject:      selectedProj,
		MultiMachine:         len(machineRows) > 1,
		HasActiveWorkstreams: len(groups) > 0,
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
	machineID := strings.TrimSpace(form.Get("machine"))
	if machineID == "" {
		machineID = strings.TrimSpace(form.Get("machine_id"))
	}
	actionType := strings.TrimSpace(form.Get("action_type"))
	var act board.Action
	switch actionType {
	case "signal_workflow":
		valJSON := strings.TrimSpace(form.Get("value_json"))
		if valJSON == "" {
			msg := strings.TrimSpace(form.Get("message"))
			valJSON = fmt.Sprintf("%q", msg)
		}
		act.Value = board.ActionSignalWorkflow{
			RunID:     strings.TrimSpace(form.Get("run_id")),
			WaitName:  strings.TrimSpace(form.Get("wait_name")),
			ValueJSON: valJSON,
		}
	case "resume_workflow":
		act.Value = board.ActionResumeWorkflow{
			RunID: strings.TrimSpace(form.Get("run_id")),
		}
	case "withdraw_workflow":
		var reason *string
		if rStr := strings.TrimSpace(form.Get("reason")); rStr != "" {
			reason = &rStr
		}
		act.Value = board.ActionWithdrawWorkflow{
			RunID:    strings.TrimSpace(form.Get("run_id")),
			WaitName: strings.TrimSpace(form.Get("wait_name")),
			Reason:   reason,
		}
	default:
		act.Value = board.ActionReplyThread{
			ThreadID: strings.TrimSpace(form.Get("thread_id")),
			Message:  strings.TrimSpace(form.Get("message")),
		}
	}
	resp, status, err := hubapi.EnqueueBoardAction(s.state, machineID, act)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, status, err.Error())
		return
	}
	s.state.UIEvents.BumpTopic(webauth.UITopicBoard)
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	http.Redirect(w, r, "/board?queued=1", http.StatusSeeOther)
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

	ua := r.Header.Get("User-Agent")
	desktopV2 := false
	if idxD := strings.Index(ua, "MixtapeDesktop/"); idxD >= 0 {
		rest := ua[idxD+len("MixtapeDesktop/"):]
		if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
			rest = rest[:sp]
		}
		if v, pErr := strconv.Atoi(strings.TrimSpace(rest)); pErr == nil && v >= 2 {
			desktopV2 = true
		}
	}
	desktopClientID := ""
	if idxC := strings.Index(ua, "MixtapeClient/"); idxC >= 0 {
		rest := ua[idxC+len("MixtapeClient/"):]
		if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
			rest = rest[:sp]
		}
		desktopClientID = strings.TrimSpace(rest)
	}
	var machRows []webviews.CookieMachineRow
	for _, cl := range s.state.Writer.Clients.List() {
		role := "off"
		consentSource := false
		if rCfg, ok := idx.Machines[cl.ID]; ok {
			role = string(rCfg.Role)
			consentSource = rCfg.Consent.Source
		}
		var hint *webviews.CookieHint
		isThisDesktop := desktopV2 && desktopClientID != "" && desktopClientID == cl.ID
		switch {
		case (role == "source" || role == "both") && !consentSource:
			act := ""
			if isThisDesktop {
				act = "Share sign-ins from this machine"
			}
			hint = &webviews.CookieHint{
				Text:          fmt.Sprintf("Open Mixtape Desktop on %s → This machine → Share this browser.", cl.Machine),
				DesktopAction: act,
				Command:       "mxtp cookies enable --source",
			}
		case role == "sink" || role == "both":
			act := ""
			if isThisDesktop {
				act = "Open synced browser"
			}
			hint = &webviews.CookieHint{
				Text:          fmt.Sprintf("Open Mixtape Desktop on %s → This machine → Open synced browser.", cl.Machine),
				DesktopAction: act,
				Command:       "mxtp cookies launch",
			}
		}
		machRows = append(machRows, webviews.CookieMachineRow{
			ID:            cl.ID,
			Name:          cl.Machine,
			Role:          role,
			ConsentSource: consentSource,
			Hint:          hint,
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
	rawToggle := form.Get("on")
	if rawToggle == "" {
		rawToggle = form.Get("enabled")
	}
	enable := rawToggle == "1" || rawToggle == "on" || rawToggle == "true"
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
	next := "/settings#cookies"
	if rawNext := strings.TrimSpace(form.Get("next")); rawNext != "" {
		next = webauth.SafeNext(rawNext)
	}
	s.finishSave(w, r, next)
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
	var latestNum uint64
	if s.state.Writer != nil {
		nums := s.state.Writer.Releases.Numbers()
		if len(nums) > 0 {
			latestNum = nums[len(nums)-1]
		}
		for _, cl := range s.state.Writer.Clients.List() {
			gwLive := false
			gwState := ""
			if s.state.Gateway != nil {
				if held, ok := s.state.Gateway.Tokens.Held(cl.ID); ok {
					switch held.Kind {
					case gateway.HeldNothing:
					case gateway.HeldActive:
						gwLive = true
						gwState = "Gateway token · active"
						for _, rec := range s.state.Gateway.Tokens.List() {
							if rec.Client == cl.ID {
								if rec.LastUsed != nil {
									gwState = "Gateway token · used " + formatDay(*rec.LastUsed)
								} else if rec.Issued > 0 {
									gwState = "Gateway token · " + formatDay(rec.Issued)
								}
								break
							}
						}
					case gateway.HeldRevoked:
						gwState = "Gateway token revoked"
						for _, rec := range s.state.Gateway.Tokens.List() {
							if rec.Client == cl.ID && rec.Revoked != nil {
								gwState = "Gateway token revoked " + formatDay(*rec.Revoked)
								break
							}
						}
					}
				}
			}
			var applied uint64
			hasApplied := false
			if cl.Report != nil && cl.Report.Release != nil {
				applied = *cl.Report.Release
				hasApplied = true
			}
			now := nowUnix()
			var status, cls string
			switch {
			case latestNum == 0:
				status = "No update yet"
				cls = "muted"
			case hasApplied && applied >= latestNum:
				status = fmt.Sprintf("Update %d, up to date", applied)
				cls = "ok"
			case hasApplied:
				status = fmt.Sprintf("Update %d, %d behind", applied, latestNum-applied)
				cls = "warn"
			default:
				status = "Hasn't applied an update"
				cls = "warn"
			}
			var seen string
			const quietAfter uint64 = 5 * 60
			if cl.LastSeen == nil {
				seen = "never seen"
			} else {
				var quiet uint64
				if now > *cl.LastSeen {
					quiet = now - *cl.LastSeen
				}
				if quiet >= quietAfter {
					if cl.Report != nil && cl.Report.LastContactError != nil {
						seen = fmt.Sprintf("can't reach the hub (%s) · last seen %s", cl.Report.LastContactError.Kind.Label(), formatRelTime(*cl.LastSeen))
						cls = "warn"
					} else {
						seen = fmt.Sprintf("asleep or offline for %s", formatForHowLong(quiet))
						cls = "muted"
					}
				} else {
					seen = "seen " + formatRelTime(*cl.LastSeen)
				}
			}
			behind := latestNum > 0 && (!hasApplied || applied < latestNum)
			checking := cl.LastSeen != nil && now >= *cl.LastSeen && now-*cl.LastSeen < quietAfter
			var nextLine string
			if behind {
				if checking {
					nextLine = "Applies at the next check, within a minute"
				} else {
					nextLine = "Applies when this machine next checks in"
				}
			}
			ver := ""
			if cl.ClientVersion != nil && *cl.ClientVersion != "" {
				ver = "mxtp " + *cl.ClientVersion
			}
			pc := webviews.PairedClient{
				ID:          cl.ID,
				User:        cl.User,
				Status:      status + " · " + seen,
				Next:        nextLine,
				Class:       cls,
				Version:     ver,
				Gateway:     gwState,
				GatewayLive: gwLive,
				SuggestRun:  behind || !checking,
			}
			key := strings.ToLower(cl.Machine)
			clientsByMachine[key] = append(clientsByMachine[key], pc)
		}
	}

	var machines []webviews.Machine
	hubHarnesses := make([]webviews.HarnessLine, 0)
	if mf, err := s.state.MachineFacts(); err == nil && mf != nil {
		for _, hv := range mf.Harnesses {
			if !hv.Present || hv.Kind.IsHost() {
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
		Summary:   webviews.Plural(len(hubHarnesses), "agent", "agents"),
		Clients:   clientsByMachine[strings.ToLower(s.state.HubName)],
		Harnesses: hubHarnesses,
	})

	seen := map[string]struct{}{strings.ToLower(s.state.HubName): {}}
	machineNames := make([]string, 0)
	addName := func(n string) {
		low := strings.ToLower(n)
		if _, ok := seen[low]; ok || n == "" {
			return
		}
		seen[low] = struct{}{}
		machineNames = append(machineNames, n)
	}
	for _, name := range s.state.KnownMachines() {
		addName(name)
	}
	if s.state.Writer != nil {
		for _, cl := range s.state.Writer.Clients.List() {
			addName(cl.Machine)
		}
	}
	for _, name := range machineNames {
		low := strings.ToLower(name)
		cls := clientsByMachine[low]
		summary := "Not paired yet"
		if len(cls) > 0 {
			summary = fmt.Sprintf("%d paired", len(cls))
		}
		var machHarnesses []webviews.HarnessLine
		if s.state.Writer != nil {
			for _, cl := range s.state.Writer.Clients.List() {
				if !strings.EqualFold(cl.Machine, name) || cl.Report == nil {
					continue
				}
				for _, hv := range cl.Report.Harnesses {
					if !hv.Present || hv.Kind.IsHost() {
						continue
					}
					machHarnesses = append(machHarnesses, webviews.HarnessLine{
						Icon:   webviews.Icon(hv.Kind),
						Name:   webviews.ShortHarnessName(hv.Kind),
						Skills: webviews.Plural(int(hv.SkillsFromMixtape), "skill", "skills"),
					})
				}
				break
			}
		}
		machines = append(machines, webviews.Machine{
			Name:      name,
			Summary:   summary,
			Clients:   cls,
			Harnesses: machHarnesses,
		})
	}
	return machines
}

func formatForHowLong(secs uint64) string {
	switch {
	case secs < 90*60:
		m := secs / 60
		if m < 1 {
			m = 1
		}
		return fmt.Sprintf("%d min", m)
	case secs < 36*3600:
		return fmt.Sprintf("%d h", secs/3600)
	default:
		return fmt.Sprintf("%d days", secs/86400)
	}
}

func (s *Server) t3OverlayTip() *webviews.T3OverlayTip {
	if s.state == nil || s.state.Writer == nil {
		return nil
	}
	type machT3 struct {
		name    string
		hasT3   bool
		enabled bool
	}
	byMachine := map[string]*machT3{}
	for _, cl := range s.state.Writer.Clients.List() {
		if cl.Report == nil {
			continue
		}
		hasT3 := false
		for _, h := range cl.Report.Harnesses {
			if h.Kind == kernel.HarnessT3 && h.Present {
				hasT3 = true
				break
			}
		}
		if !hasT3 {
			continue
		}
		key := strings.ToLower(cl.Machine)
		entry, ok := byMachine[key]
		if !ok {
			entry = &machT3{name: cl.Machine}
			byMachine[key] = entry
		}
		entry.hasT3 = true
		if cl.Report.T3OverlayEnabled {
			entry.enabled = true
		}
	}
	var names []string
	for _, entry := range byMachine {
		if entry.hasT3 && !entry.enabled {
			names = append(names, entry.name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	var joined string
	switch len(names) {
	case 1:
		joined = names[0]
	case 2:
		joined = names[0] + " and " + names[1]
	default:
		joined = strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
	}
	return &webviews.T3OverlayTip{Machines: joined}
}

func (s *Server) handleMachinesPage(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/machines", "Machines", frame)
	if r.URL.Query().Get("flash") == "revoked" {
		page.Flash = "Gateway token revoked."
	}
	machines := s.buildMachinesList()
	page.Totals = webviews.Plural(len(machines), "machine", "machines")
	s.renderPage(w, "machines.html", webviews.MachinesPage{
		Page:     page,
		Machines: machines,
		T3Tip:    s.t3OverlayTip(),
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
	codeTok, err := hubapi.IssuePairingCode(wr.StateDir, hubapi.PairingTTL)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	code := codeTok.Expose()
	origin := wr.Origin
	cmd := ""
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
	name := strings.TrimSpace(form.Get("name"))
	if name == "" {
		name = strings.TrimSpace(form.Get("machine"))
	}
	if name != "" && !strings.EqualFold(name, s.state.HubName) {
		_, mErr := s.state.Writer.Machines.Remove(name)
		ignoreErr(mErr)
		_, cErr := s.state.Writer.Clients.RemoveMachine(name)
		ignoreErr(cErr)
		hubapi.ForgetUnpairedGateway(s.state)
		hubapi.ForgetUnpairedBoard(s.state)
		s.state.UIEvents.Bump()
	}
	s.finishSave(w, r, "/machines?flash=revoked")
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
	s.finishSave(w, r, "/machines?flash=revoked")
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
	s.finishSave(w, r, "/machines?flash=revoked")
}

// ---------------------------------------------------------------- Settings

func howAddedPasskey(addedBy string) string {
	switch addedBy {
	case "":
		return ""
	case "signed in":
		return "while signed in"
	case "setup link":
		return "from a setup link"
	default:
		return "at first run, by " + addedBy
	}
}

func settingsFlashMessage(code string) (flash, tokenErr string) {
	switch code {
	case "saved":
		return "Settings saved.", ""
	case "window_saved":
		return "Verification window updated.", ""
	case "locked":
		return "Sensitive actions locked.", ""
	case "removed":
		return "Passkey removed.", ""
	case "last":
		return "That's your only passkey, so it stays.", ""
	case "unconfirmed_key":
		return "Confirm with your passkey to remove one.", ""
	case "sent":
		return "Sent", ""
	case "nothing":
		return "Your machines already have everything.", ""
	case "token_removed":
		return "CLI token revoked.", ""
	case "app_revoked":
		return "Connected app revoked.", ""
	case "token_name":
		return "", "Name the token first, such as laptop."
	case "token_failed":
		return "", "The token couldn't be saved. Try again."
	case "unconfirmed":
		return "", "Confirm with your passkey to do that."
	default:
		return "", ""
	}
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, flash string, newTok *webviews.NewCLITokenView, tokErr string) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/settings", "Settings", frame)
	page.Flash = flash

	var (
		settingsSync  *webviews.SettingsSyncView
		pushAfter     bool
		subagents     bool
		cookiesPtr    *bool
		keys          []webviews.SettingsKeyRow
		updates       []webviews.UpdateHistoryRow
		tokens        []webviews.CLITokenRow
		connApps      []webviews.ConnectedAppRow
		remoteMCPURL  string
		oauthPRURL    string
		oauthASURL    string
		pvView        webviews.PasskeyVerificationView
		artView       *webviews.SettingsArtifactsView
		gwSummary     webviews.GatewayUseSummary
		buildsWaiting string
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
		keyNames := make(map[string]string)
		for _, okKey := range wr.Signer.OwnerKeys() {
			keyNames[okKey.CredentialID] = okKey.Name
		}
		for _, k := range wr.Signer.Keys() {
			addedBy := ""
			if k.AddedBy != nil {
				addedBy = howAddedPasskey(*k.AddedBy)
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
			num := nums[i]
			dateStr := "unknown"
			passkeyName := "passkey"
			autoSynced := false
			if rel, okRel := wr.Releases.Get(num); okRel {
				if m, okM := hubapi.DecodeManifest(rel); okM {
					dateStr = formatDay(m.Created)
				}
				if rel.Signature != nil {
					if name, okN := keyNames[rel.Signature.CredentialID]; okN && name != "" {
						passkeyName = name
					}
				} else if rel.Delegated != nil {
					autoSynced = true
					if name, okN := keyNames[rel.Delegated.Delegation.Signature.CredentialID]; okN && name != "" {
						passkeyName = name
					} else {
						passkeyName = "background sync"
					}
				}
			}
			updates = append(updates, webviews.UpdateHistoryRow{
				Number:     num,
				Date:       dateStr,
				Passkey:    passkeyName,
				AutoSynced: autoSynced,
			})
		}
		buildsWaiting = s.buildsWaitingLine()
	}

	if s.state.Artifacts != nil {
		cfg := s.artifacts.Config()
		bindFromFile, pubURLFromFile := s.artifacts.FileLocks()
		enabled := s.state.ArtifactsActive() != nil
		usage := s.state.Artifacts.UsageBytes()
		quota := s.state.Artifacts.QuotaBytes()
		pct := 0
		if quota > 0 {
			pct = int((usage * 100) / quota) // #nosec G115 -- bounded percentage
		}
		domTotal, domActive := 0, 0
		if enabled {
			if doms, dErr := s.state.Artifacts.Domains(); dErr == nil {
				domTotal = len(doms)
				for _, d := range doms {
					if d.Status.Serves() {
						domActive++
					}
				}
			}
		}
		artView = &webviews.SettingsArtifactsView{
			Enabled:           enabled,
			Listener:          cfg.Listener(),
			Bind:              cfg.Bind,
			BindInput:         cfg.Bind,
			ShareURL:          cfg.PublicURL,
			BindFromFile:      bindFromFile,
			PublicURLFromFile: pubURLFromFile,
			DomainsTotal:      domTotal,
			DomainsActive:     domActive,
			Usage:             humanBytes(usage),
			Quota:             humanBytes(quota),
			Percent:           pct,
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

	autoUpdateAll := false
	if cat, cErr := s.state.Catalog(); cErr == nil && cat != nil {
		autoUpdateAll = cat.Placements.Updates.AutoUpdateAll
	}
	if newTok != nil {
		webauth.MarkNoCompress(w)
	}
	s.renderPage(w, "settings.html", webviews.SettingsPage{
		Page:                      page,
		Sync:                      settingsSync,
		AutoUpdateAll:             autoUpdateAll,
		PushAfterSave:             pushAfter,
		HubVersion:                s.hubVersion,
		HubUpdateStatus:           hubUpdStatus,
		HubUpdateAvailable:        hubUpdAvail,
		HubUpdateActionLabel:      hubUpdLabel,
		OffersSend:                page.SignedIn,
		BuildsWaiting:             buildsWaiting,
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

func (s *Server) buildsWaitingLine() string {
	if s.state == nil || s.state.Writer == nil {
		return ""
	}
	wr := s.state.Writer
	latest := wr.Releases.Latest()
	if latest == nil {
		return ""
	}
	m, okM := hubapi.DecodeManifest(latest)
	if !okM {
		return ""
	}
	staged := hubapi.ClientBuilds(filepath.Join(wr.StateDir, "dist"))
	if len(staged) == 0 {
		return ""
	}
	var waiting []string
	for target, sha := range staged {
		if m.ClientBuilds[target] != sha {
			waiting = append(waiting, target)
		}
	}
	sort.Strings(waiting)
	switch len(waiting) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("A new mxtp build for %s is ready. It goes out with your next passkey-signed update.", waiting[0])
	default:
		return fmt.Sprintf("New mxtp builds for %s are ready. They go out with your next passkey-signed update.", strings.Join(waiting, ", "))
	}
}

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerPage(w, r)
	if !ok {
		return
	}
	flash, tokErr := settingsFlashMessage(r.URL.Query().Get("flash"))
	var newTok *webviews.NewCLITokenView
	if tok, has := s.state.Writer.TakeNewToken(sessKey); has {
		newTok = &webviews.NewCLITokenView{
			Name:    tok.Name,
			Command: tok.Command,
			Token:   tok.Token,
		}
	}
	s.renderSettings(w, r, flash, newTok, tokErr)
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
	s.finishSave(w, r, "/settings?flash=saved")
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
	s.finishSave(w, r, "/settings?flash=removed#passkeys")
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
	if name == "" {
		http.Redirect(w, r, "/settings?flash=token_name#cli-tokens", http.StatusSeeOther)
		return
	}
	rec, rawTok, err := s.state.Writer.Tokens.Create(name)
	if err != nil {
		http.Redirect(w, r, "/settings?flash=token_failed#cli-tokens", http.StatusSeeOther)
		return
	}
	s.state.Writer.StoreNewToken(sessKey, rec.Name, "mxtp login "+s.state.Writer.Origin, rawTok.Expose())
	s.state.UIEvents.Bump()
	http.Redirect(w, r, "/settings#cli-tokens", http.StatusSeeOther)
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
	s.finishSave(w, r, "/settings?flash=token_removed#cli-tokens")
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
