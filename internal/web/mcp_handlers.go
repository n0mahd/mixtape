package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func (s *Server) handleMCPPage(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPage(r.Header, "/mcp", "MCP", snap, "global", false)
	totalServers := len(snap.Catalog.MCPServers) + len(snap.Catalog.MCPGateway)
	page.Totals = webviews.Plural(totalServers, "server", "servers")

	var keys []webviews.MCPKeyRow
	if s.state.Gateway != nil && s.state.Gateway.Keystore() != nil {
		if names, lErr := s.state.Gateway.Keystore().List(); lErr == nil {
			for _, n := range names {
				keys = append(keys, webviews.MCPKeyRow{Name: n, Set: true})
			}
		}
	}

	var pendingApprovals []webviews.MCPPendingApproval
	if s.state.Gateway != nil && s.state.Gateway.Approvals != nil {
		for _, pa := range s.state.Gateway.Approvals.ListPending() {
			pendingApprovals = append(pendingApprovals, webviews.MCPPendingApproval{
				ID:      pa.ID,
				Server:  pa.Server,
				Tool:    pa.Tool,
				Machine: pa.Machine,
				Expires: formatRelTime(pa.ExpiresAt),
			})
		}
	}

	localRows := make([]webviews.MCPLocalServerRow, 0, len(snap.Catalog.MCPServers))
	for _, srv := range snap.Catalog.MCPServers {
		desc := ""
		if srv.Description != nil {
			desc = *srv.Description
		}
		runs := srv.Command
		if len(srv.Args) > 0 {
			runs += " " + strings.Join(srv.Args, " ")
		}
		var envPairs []webviews.FactPair
		for k, v := range srv.Env {
			envPairs = append(envPairs, webviews.FactPair{Key: k, Value: v})
		}
		sort.Slice(envPairs, func(i, j int) bool { return envPairs[i].Key < envPairs[j].Key })
		localRows = append(localRows, webviews.MCPLocalServerRow{
			Name:        srv.Name.String(),
			Description: desc,
			Runs:        runs,
			Env:         envPairs,
			Needs:       strings.Join(srv.Requires, ", "),
			Machines:    "All machines",
		})
	}

	gwRows := make([]webviews.MCPGatewayServerRow, 0, len(snap.Catalog.MCPGateway))
	for _, gs := range snap.Catalog.MCPGateway {
		desc := ""
		if gs.Description != nil {
			desc = *gs.Description
		}
		kindLabel := "Remote"
		kindIcon := webviews.IconKindRemote
		if _, isHub := gs.Kind.(catalog.GatewayHub); isHub {
			kindLabel = "Hub"
			kindIcon = webviews.IconKindHub
		}
		gwRows = append(gwRows, webviews.MCPGatewayServerRow{
			Name:        gs.Name.String(),
			Description: desc,
			Kind:        kindLabel,
			KindIcon:    kindIcon,
			HealthClass: "muted",
			HealthLabel: "Not checked",
			Machines:    "All machines",
		})
	}

	outsideRows := make([]webviews.MCPOutsideRow, 0, len(snap.Outside.MCP))
	for _, om := range snap.Outside.MCP {
		outsideRows = append(outsideRows, webviews.MCPOutsideRow{
			Name:              om.Name,
			Agent:             formAgentInfo(om.Kind),
			Machine:           s.state.HubName,
			File:              om.File,
			Shown:             om.Shown,
			Keyed:             om.KeyHeld,
			ImportableKeyless: !om.KeyHeld,
			Key:               om.Key,
		})
	}

	metaURL := ""
	hubReach := ""
	if s.state.Writer != nil {
		hubReach = s.state.Writer.Origin
		metaURL = strings.TrimRight(s.state.Writer.Origin, "/") + "/gateway/all"
	}

	s.renderPage(w, "mcp.html", webviews.MCPPage{
		Page: page,
		V: webviews.MCPView{
			MetaURL:          metaURL,
			PendingApprovals: pendingApprovals,
			Keys:             keys,
			Servers:          localRows,
			Gateway:          gwRows,
			Outside:          outsideRows,
			Machines:         len(s.state.PairedMachines()),
			StOK:             webviews.IconStOK,
			StSkipped:        webviews.IconStSkipped,
			StWarn:           webviews.IconStWarn,
			StWait:           webviews.IconStWait,
			StOff:            webviews.IconStOff,
			UnifiedGateway:   snap.Catalog.MCPGatewayMode == catalog.GatewayModeUnified,
			KLocal:           webviews.IconKindLocal,
			HubReach:         hubReach,
			Key:              webviews.IconKey,
			AllAgents:        webviews.IconAllAgents,
		},
	})
}

func (s *Server) handleMCPTwoSegGet(w http.ResponseWriter, r *http.Request) {
	a, b := r.PathValue("a"), r.PathValue("b")
	switch {
	case a == "bring-in" && b == "key":
		s.handleMCPBringKeyReview(w, r)
	case a == "approve":
		r.SetPathValue("id", b)
		s.handleMCPApprovePage(w, r)
	case a == "connect":
		r.SetPathValue("id", b)
		s.handleMCPConnectPage(w, r)
	case b == "edit":
		r.SetPathValue("name", a)
		s.handleMCPEditForm(w, r)
	case b == "tools":
		r.SetPathValue("name", a)
		s.handleMCPToolsPage(w, r)
	default:
		s.handleNotFound(w, r)
	}
}

func (s *Server) handleMCPTwoSegPost(w http.ResponseWriter, r *http.Request) {
	a, b := r.PathValue("a"), r.PathValue("b")
	switch {
	case a == "bring-in" && b == "remote":
		s.handleMCPBringInRemote(w, r)
	case a == "bring-in" && b == "key":
		s.handleMCPBringKeyConfirm(w, r)
	case a == "approve":
		r.SetPathValue("id", b)
		s.handleMCPApproveDecide(w, r)
	case a == "connect":
		r.SetPathValue("id", b)
		s.handleMCPConnectSave(w, r)
	case b == "remove":
		r.SetPathValue("name", a)
		s.handleMCPRemove(w, r)
	case b == "probe":
		r.SetPathValue("name", a)
		s.handleMCPProbe(w, r)
	case b == "try":
		r.SetPathValue("name", a)
		s.handleMCPTryTool(w, r)
	default:
		s.handleNotFound(w, r)
	}
}

func (s *Server) handleMCPThreeSegGet(w http.ResponseWriter, r *http.Request) {
	a, b, c := r.PathValue("a"), r.PathValue("b"), r.PathValue("c")
	if b == "oauth" && c == "callback" {
		r.SetPathValue("name", a)
		s.handleMCPOAuthCallback(w, r)
		return
	}
	s.handleNotFound(w, r)
}

func (s *Server) handleMCPThreeSegPost(w http.ResponseWriter, r *http.Request) {
	a, b, c := r.PathValue("a"), r.PathValue("b"), r.PathValue("c")
	switch {
	case a == "keys" && c == "remove":
		r.SetPathValue("name", b)
		s.handleMCPKeyRemove(w, r)
	case b == "oauth" && c == "start":
		r.SetPathValue("name", a)
		s.handleMCPOAuthStart(w, r)
	default:
		s.handleNotFound(w, r)
	}
}

func (s *Server) handleMCPNewForm(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", "Add MCP server", frame)
	page.BackHref = "/mcp"
	var secrets []webviews.MCPSecretChoice
	if s.state.Gateway != nil && s.state.Gateway.Keystore() != nil {
		if names, err := s.state.Gateway.Keystore().List(); err == nil {
			for _, n := range names {
				secrets = append(secrets, webviews.MCPSecretChoice{Name: n, Set: true})
			}
		}
	}
	s.renderPage(w, "mcp_form.html", webviews.MCPFormPage{
		Page: page,
		F: webviews.MCPForm{
			Kind:         "remote",
			AuthMode:     "key",
			Secrets:      secrets,
			Mode:         "all",
			MachinesMode: "all",
		},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleMCPEditForm(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", "Edit "+name, frame)
	page.BackHref = "/mcp"
	s.renderPage(w, "mcp_form.html", webviews.MCPFormPage{
		Page: page,
		F: webviews.MCPForm{
			Old:          name,
			Name:         name,
			Kind:         "local",
			Mode:         "all",
			MachinesMode: "all",
		},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleMCPSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	slug, err := kernel.NewSlug(name)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Server name must be a lowercase slug.")
		return
	}
	mcpKind := catalog.MCPKindLocal
	switch form.Get("kind") {
	case "remote":
		mcpKind = catalog.MCPKindRemote
	case "hub":
		mcpKind = catalog.MCPKindHub
	}
	in := store.ServerInput{
		Name:        slug.String(),
		Kind:        mcpKind,
		Description: strings.TrimSpace(form.Get("description")),
		URL:         strings.TrimSpace(form.Get("url")),
		Command:     strings.TrimSpace(form.Get("command")),
		Args:        strings.Fields(form.Get("args")),
	}
	if checkErr := store.CheckMCPServer(in); checkErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, checkErr.Error())
		return
	}
	current, readErr := store.ReadMCPFile(s.state.Sources.Knowledge)
	ignoreErr(readErr)
	updated, uErr := store.UpsertMCPServer(current, in)
	if uErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, uErr.Error())
		return
	}
	if sErr := hubapi.NoSecret("mcp.toml", updated); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	rel := "mixtape/mcp.toml"
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Save MCP server " + slug.String(),
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(updated), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/mcp")
}

func (s *Server) handleMCPRemove(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	current, err := store.ReadMCPFile(s.state.Sources.Knowledge)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "MCP configuration not found.")
		return
	}
	updated, removed, rErr := store.RemoveMCPServer(current, name)
	if rErr != nil || !removed {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "MCP server not found.")
		return
	}
	rel := "mixtape/mcp.toml"
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Remove MCP server " + name,
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(updated), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/mcp")
}

func (s *Server) handleMCPKeySet(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Gateway == nil || s.state.Gateway.Keystore() == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Keystore is unavailable.")
		return
	}
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmSetKey) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to store an MCP key.")
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	val := form.Get("value")
	if !keystore.ValidName(name) || val == "" {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Provide a valid key name and secret value.")
		return
	}
	sec := mcrypto.NewSecretBytes([]byte(val))
	defer sec.Zero()
	if err := s.state.Gateway.Keystore().Set(name, sec); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.Gateway.KeyChanged(name)
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/mcp")
}

func (s *Server) handleMCPKeyRemove(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Gateway == nil || s.state.Gateway.Keystore() == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Keystore is unavailable.")
		return
	}
	name := r.PathValue("name")
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmDropKeyPrefix+name) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to remove an MCP key.")
		return
	}
	if _, err := s.state.Gateway.Keystore().Delete(name); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.Gateway.KeyChanged(name)
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/mcp")
}

func (s *Server) handleMCPBringIn(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/mcp")
}

func (s *Server) handleMCPBringInRemote(w http.ResponseWriter, r *http.Request) {
	s.handleMCPBringIn(w, r)
}

func (s *Server) handleMCPBringKeyReview(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", "Bring in MCP key", frame)
	page.BackHref = "/mcp"
	s.renderPage(w, "mcp_bring_key.html", webviews.MCPBringKeyPage{
		Page: page,
		Name: r.URL.Query().Get("name"),
		File: r.URL.Query().Get("file"),
	})
}

func (s *Server) handleMCPBringKeyConfirm(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmBringInKey) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to import this key.")
		return
	}
	s.finishSave(w, r, "/mcp")
}

// ---------------------------------------------------------------- MCP Gateway UI

func (s *Server) handleMCPApprovePage(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", "Tool approval", frame)
	page.BackHref = "/mcp"
	id := r.PathValue("id")
	var detail *webviews.MCPApprovalDetail
	if s.state.Gateway != nil && s.state.Gateway.Approvals != nil {
		if req, ok := s.state.Gateway.Approvals.Get(id); ok {
			pretty, mErr := json.MarshalIndent(req.Arguments, "", "  ")
			ignoreErr(mErr)
			detail = &webviews.MCPApprovalDetail{
				ID:              req.ID,
				CallRef:         req.CallRef,
				Machine:         req.Machine,
				Server:          req.Server,
				Tool:            req.Tool,
				StateLabel:      req.State.Label(),
				Expires:         formatRelTime(req.ExpiresAt),
				ArgumentsPretty: string(pretty),
				Pending:         req.State == gateway.ApprovalPending,
			}
		}
	}
	s.renderPage(w, "mcp_approve.html", webviews.MCPApprovePage{
		Page: page,
		Req:  detail,
	})
}

func (s *Server) handleMCPApproveDecide(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	approve := form.Get("decision") == "approve"
	if s.state.Gateway != nil && s.state.Gateway.Approvals != nil {
		if _, err := s.state.Gateway.Approvals.Decide(id, approve); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
		s.state.UIEvents.Bump()
	}
	http.Redirect(w, r, "/mcp/approve/"+url.PathEscape(id), http.StatusSeeOther) // #nosec G710 -- path-only redirect with path-escaped approval id
}

func (s *Server) handleMCPToolsPage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", name+" tools", frame)
	page.BackHref = "/mcp"
	var tools []webviews.MCPToolRow
	healthClass := "muted"
	healthLabel := "Not checked"
	healthErr := ""
	if s.state.Gateway != nil && s.state.Gateway.Catalog != nil {
		if cached, ok := s.state.Gateway.Catalog.Snapshot(name); ok {
			healthClass = cached.Health.Status.Slug()
			healthLabel = cached.Health.Status.Label()
			healthErr = cached.Health.Error
			for _, t := range cached.Tools {
				tools = append(tools, webviews.MCPToolRow{
					Name:        t.Name,
					Description: t.Description,
					EffectLabel: t.Effect.Label(),
					Params:      strings.Join(t.ParamNames(), ", "),
				})
			}
		}
	}
	s.renderPage(w, "mcp_tools.html", webviews.MCPToolsPage{
		Page:        page,
		Server:      name,
		HealthClass: healthClass,
		HealthLabel: healthLabel,
		HealthError: healthErr,
		Tools:       tools,
	})
}

func (s *Server) handleMCPProbe(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	if s.state.Gateway != nil {
		s.state.Gateway.ProbeServer(r.Context(), name)
	}
	http.Redirect(w, r, "/mcp/"+url.PathEscape(name)+"/tools", http.StatusSeeOther) // #nosec G710 -- path-only redirect with path-escaped server name
}

func (s *Server) handleMCPTryTool(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	toolName := strings.TrimSpace(form.Get("tool"))
	rawInput := strings.TrimSpace(form.Get("input"))
	if rawInput == "" {
		rawInput = "{}"
	}
	var args map[string]any
	tryErr := ""
	tryOut := ""
	if err := json.Unmarshal([]byte(rawInput), &args); err != nil {
		tryErr = "Invalid JSON arguments: " + err.Error()
	} else if s.state.Gateway != nil {
		res, callErr := s.state.Gateway.InvokeToolForMachine(r.Context(), "owner", name, toolName, args, s.state.Writer.Origin, true)
		if callErr != nil {
			tryErr = callErr.Error()
		} else if pretty, pErr := json.MarshalIndent(res, "", "  "); pErr == nil {
			tryOut = string(pretty)
		}
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", name+" tools", frame)
	page.BackHref = "/mcp"
	s.renderPage(w, "mcp_tools.html", webviews.MCPToolsPage{
		Page:      page,
		Server:    name,
		TryTool:   toolName,
		TryInput:  rawInput,
		TryOutput: tryOut,
		TryError:  tryErr,
	})
}

func (s *Server) handleMCPOAuthStart(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	http.Redirect(w, r, "/mcp/"+url.PathEscape(r.PathValue("name"))+"/tools", http.StatusSeeOther) // #nosec G710 -- path-only redirect with path-escaped server name
}

func (s *Server) handleMCPOAuthCallback(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/mcp/"+url.PathEscape(r.PathValue("name"))+"/tools", http.StatusSeeOther) // #nosec G710 -- path-only redirect with path-escaped server name
}

func (s *Server) handleMCPConnectPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", "Connect MCP server", frame)
	page.BackHref = "/mcp"
	out := webviews.MCPConnectPage{Page: page, LinkID: id}
	if s.state.Gateway != nil && s.state.Gateway.OAuth != nil {
		if link, ok := s.state.Gateway.OAuth.GetConnectLink(id); ok {
			out.Used = link.Used
			out.RequestedBy = link.RequestedBy
			out.Note = link.Note
			out.SecretName = link.Kind.KeyName
			out.OAuthServer = link.Kind.Server
		} else {
			out.Error = "This connection link has expired or was already used."
		}
	}
	s.renderPage(w, "mcp_connect.html", out)
}

func (s *Server) handleMCPConnectSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if s.state.Gateway != nil && s.state.Gateway.OAuth != nil {
		if link, exists := s.state.Gateway.OAuth.GetConnectLink(id); exists && !link.Used {
			if link.Kind.KeyName != "" && form.Get("secret") != "" && s.state.Gateway.Keystore() != nil {
				sec := mcrypto.NewSecretBytes([]byte(form.Get("secret")))
				defer sec.Zero()
				if err := s.state.Gateway.Keystore().Set(link.Kind.KeyName, sec); err != nil {
					s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
					return
				}
				s.state.Gateway.KeyChanged(link.Kind.KeyName)
			}
			s.state.Gateway.OAuth.MarkConnectLinkUsed(id)
		}
	}
	http.Redirect(w, r, "/mcp/connect/"+url.PathEscape(id), http.StatusSeeOther) // #nosec G710 -- path-only redirect with path-escaped connect id
}

func (s *Server) handleMCPActivityPage(w http.ResponseWriter, r *http.Request) {
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", "MCP activity", frame)
	page.BackHref = "/mcp"
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	srvFilter := strings.TrimSpace(r.URL.Query().Get("server"))
	machFilter := strings.TrimSpace(r.URL.Query().Get("machine"))
	verdictFilter := strings.TrimSpace(r.URL.Query().Get("verdict"))

	var rows []webviews.MCPActivityRow
	pendingCount := 0
	if s.state.Gateway != nil {
		if s.state.Gateway.Approvals != nil {
			pendingCount = len(s.state.Gateway.Approvals.ListPending())
		}
		if s.state.Gateway.Log != nil {
			var vPtr *gateway.Verdict
			if v, ok := gateway.ParseVerdict(verdictFilter); ok {
				vPtr = &v
			}
			entries := s.state.Gateway.Log.Query(gateway.LogFilter{
				Q:       q,
				Server:  srvFilter,
				Machine: machFilter,
				Verdict: vPtr,
				Limit:   200,
			})
			for _, e := range entries {
				ev := e.EffectiveVerdict()
				dur := ""
				if e.DurationMs != nil {
					dur = fmt.Sprintf("%d ms", *e.DurationMs)
				}
				rows = append(rows, webviews.MCPActivityRow{
					When:         formatRelTime(e.At),
					Server:       e.Server,
					Tool:         e.Tool,
					Machine:      e.Machine,
					VerdictClass: ev.Slug(),
					VerdictLabel: ev.Label(),
					Duration:     dur,
					Reason:       e.Reason,
					CallRef:      e.CallRef,
				})
			}
		}
	}
	s.renderPage(w, "mcp_activity.html", webviews.MCPActivityPage{
		Page:         page,
		PendingCount: pendingCount,
		Q:            q,
		Server:       srvFilter,
		Machine:      machFilter,
		Verdict:      verdictFilter,
		Rows:         rows,
	})
}

// ---------------------------------------------------------------- OAuth 2.1 HTML Consent Page

type oauthCaptureWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (c *oauthCaptureWriter) Header() http.Header {
	if c.header == nil {
		c.header = make(http.Header)
	}
	return c.header
}

func (c *oauthCaptureWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
}

func (c *oauthCaptureWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(p)
}

func (s *Server) handleOAuthAuthorizePage(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	rec := &oauthCaptureWriter{}
	s.state.HandleOAuthAuthorizeGet(rec, r)
	if rec.status == http.StatusSeeOther {
		if loc := rec.Header().Get("Location"); loc != "" {
			http.Redirect(w, r, loc, http.StatusSeeOther) // #nosec G710 -- SignInHref returns validated relative path
			return
		}
	}
	if rec.status != http.StatusOK {
		status := rec.status
		if status == 0 {
			status = http.StatusBadRequest
		}
		var errPayload struct {
			ErrorDescription string `json:"error_description"`
		}
		desc := "Invalid OAuth authorization request."
		if err := json.Unmarshal(rec.body.Bytes(), &errPayload); err == nil && errPayload.ErrorDescription != "" {
			desc = errPayload.ErrorDescription
		}
		webauth.MarkNoCompress(w)
		writePlain(w, status, desc+"\n")
		return
	}
	var validated struct {
		ClientID            string `json:"client_id"`
		ClientName          string `json:"client_name"`
		RedirectURI         string `json:"redirect_uri"`
		Scope               string `json:"scope"`
		CodeChallenge       string `json:"code_challenge"`
		CodeChallengeMethod string `json:"code_challenge_method"`
		State               string `json:"state"`
	}
	if err := json.Unmarshal(rec.body.Bytes(), &validated); err != nil {
		writePlain(w, http.StatusInternalServerError, "Invalid OAuth authorization state.\n")
		return
	}
	redirectOrigin := ""
	if u, err := url.Parse(validated.RedirectURI); err == nil && u.Scheme != "" && u.Host != "" {
		origin := u.Scheme + "://" + u.Host
		if webauth.IsSafeCSPOrigin(origin) {
			redirectOrigin = origin
			markFormActionOrigin(w, origin)
		}
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/settings", "Authorize app", frame)
	webauth.MarkNoCompress(w)
	s.renderPage(w, "oauth_authorize.html", webviews.OAuthAuthorizePage{
		Page:                page,
		ClientName:          validated.ClientName,
		RedirectOrigin:      redirectOrigin,
		ClientID:            validated.ClientID,
		RedirectURI:         validated.RedirectURI,
		CodeChallenge:       validated.CodeChallenge,
		CodeChallengeMethod: validated.CodeChallengeMethod,
		RequestedScope:      validated.Scope,
		Resource:            r.URL.Query().Get("resource"),
		State:               validated.State,
		AllowWrite:          strings.Contains(validated.Scope, hubapi.OAuthScopeWrite),
	})
}
