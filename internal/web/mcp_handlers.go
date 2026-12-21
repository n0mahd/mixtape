package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

var mcpAgents = []kernel.HarnessKind{
	kernel.HarnessClaudeCode,
	kernel.HarnessClaudeDesktop,
	kernel.HarnessCodex,
	kernel.HarnessOpenCode,
	kernel.HarnessPi,
	kernel.HarnessAntigravity,
	kernel.HarnessT3,
}

var gatewayAgents = []kernel.HarnessKind{
	kernel.HarnessClaudeCode,
	kernel.HarnessClaudeDesktop,
	kernel.HarnessOpenCode,
	kernel.HarnessPi,
}

func buildMCPGrid(
	name string,
	isGateway bool,
	allowsMachine func(string) bool,
	wants func(kernel.HarnessKind) bool,
	clients []hubapi.Client,
	hubName string,
) []webviews.MCPGridRow {
	if len(clients) == 0 {
		return nil
	}
	many := make(map[string]int, len(clients))
	for _, c := range clients {
		many[c.Machine]++
	}
	rows := make([]webviews.MCPGridRow, 0, len(clients))
	for _, c := range clients {
		machine := c.Machine
		if many[c.Machine] > 1 {
			machine = fmt.Sprintf("%s · %s", c.Machine, c.User)
		}
		machineOK := allowsMachine == nil || allowsMachine(c.Machine)
		cells := make([]webviews.MCPGridCell, 0, len(mcpAgents))
		for _, kind := range mcpAgents {
			agentName := kind.DisplayName()
			mkCell := func(class string, icon template.HTML, words string) webviews.MCPGridCell {
				return webviews.MCPGridCell{
					Class: class,
					Icon:  icon,
					Words: fmt.Sprintf("%s on %s: %s", agentName, c.Machine, words),
				}
			}
			if c.Report == nil {
				cells = append(cells, mkCell("none", "", "no report yet"))
				continue
			}
			var hr *catalog.HarnessReport
			for i := range c.Report.Harnesses {
				if c.Report.Harnesses[i].Kind == kind {
					hr = &c.Report.Harnesses[i]
					break
				}
			}
			if hr == nil || !hr.Present {
				cells = append(cells, mkCell("none", "", "not set up here"))
				continue
			}
			hasEntry := slices.Contains(hr.MCPServers, name) || (isGateway && slices.Contains(hr.MCPServers, catalog.UnifiedGatewayEntry))
			switch {
			case !machineOK:
				cells = append(cells, mkCell("off", webviews.IconStOff, "not for this machine"))
			case wants != nil && !wants(kind):
				cells = append(cells, mkCell("off", webviews.IconStOff, "not for this agent"))
			case slices.Contains(c.Report.MCPSkipped, name):
				cells = append(cells, mkCell("skipped", webviews.IconStSkipped, "skipped: needs a missing file"))
			case slices.Contains(hr.MCPByHand, name):
				cells = append(cells, mkCell("warn", webviews.IconStWarn, "also set up by hand"))
			case hasEntry:
				cells = append(cells, mkCell("ok", webviews.IconStOK, "on"))
			default:
				cells = append(cells, mkCell("wait", webviews.IconStWait, "not there yet"))
			}
		}
		rows = append(rows, webviews.MCPGridRow{
			Machine: machine,
			Hub:     c.Machine == hubName,
			Cells:   cells,
		})
	}
	return rows
}

func (s *Server) handleMCPPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/mcp", "", s.handleMCPPageInner)
}

func (s *Server) handleMCPPageInner(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPageForRequest(r, "/mcp", "MCP", snap, "global", false)
	totalServers := len(snap.Catalog.MCPServers) + len(snap.Catalog.MCPGateway)
	page.Totals = webviews.Plural(totalServers, "server", "servers")

	keySet := make(map[string]bool)
	keyUsedBy := make(map[string][]string)
	if s.state.Gateway != nil && s.state.Gateway.Keystore() != nil {
		if names, lErr := s.state.Gateway.Keystore().List(); lErr == nil {
			for _, n := range names {
				keySet[n] = true
			}
		}
	}
	for _, gs := range snap.Catalog.MCPGateway {
		for _, kname := range gatewayServerSecretNames(gs) {
			if _, ok := keySet[kname]; !ok {
				keySet[kname] = false
			}
			keyUsedBy[kname] = append(keyUsedBy[kname], gs.Name.String())
		}
	}
	keyNames := make([]string, 0, len(keySet))
	for k := range keySet {
		keyNames = append(keyNames, k)
	}
	sort.Strings(keyNames)
	keys := make([]webviews.MCPKeyRow, 0, len(keyNames))
	for _, n := range keyNames {
		sort.Strings(keyUsedBy[n])
		keys = append(keys, webviews.MCPKeyRow{Name: n, Set: keySet[n], UsedBy: keyUsedBy[n]})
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

	var pairedClients []hubapi.Client
	if s.state.Writer != nil && s.state.Writer.Clients != nil {
		pairedClients = s.state.Writer.Clients.List()
	}
	mcpAgentInfos := make([]webviews.FormAgentInfo, 0, len(mcpAgents))
	for _, k := range mcpAgents {
		mcpAgentInfos = append(mcpAgentInfos, formAgentInfo(k))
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
			envPairs = append(envPairs, webviews.FactPair{Key: k, Value: fmt.Sprintf("%q", v)})
		}
		sort.Slice(envPairs, func(i, j int) bool { return envPairs[i].Key < envPairs[j].Key })
		srvCopy := srv
		localRows = append(localRows, webviews.MCPLocalServerRow{
			Name:        srv.Name.String(),
			Description: desc,
			Runs:        runs,
			Env:         envPairs,
			Needs:       strings.Join(srv.Requires, ", "),
			Machines:    "All machines",
			Grid: buildMCPGrid(
				srv.Name.String(),
				false,
				func(m string) bool { return srvCopy.AllowsMachine(m) },
				func(k kernel.HarnessKind) bool { return srvCopy.Wants(k) },
				pairedClients,
				s.state.HubName,
			),
		})
	}

	hubRefusal := ""
	if s.state.Gateway != nil {
		if ref, hasRef := s.state.Gateway.Isolation().Refusal(); hasRef {
			hubRefusal = ref
		}
	}

	gwRows := make([]webviews.MCPGatewayServerRow, 0, len(snap.Catalog.MCPGateway))
	for _, gs := range snap.Catalog.MCPGateway {
		desc := ""
		if gs.Description != nil {
			desc = *gs.Description
		}
		kindLabel := "Remote"
		kindIcon := webviews.IconKindRemote
		flagStr := ""
		runs := ""
		switch k := gs.Kind.(type) {
		case catalog.GatewayHub:
			kindLabel = "Hub"
			kindIcon = webviews.IconKindHub
			runs = k.Command
			if len(k.Args) > 0 {
				runs += " " + strings.Join(k.Args, " ")
			}
			if hubRefusal != "" {
				flagStr = hubRefusal
			}
		case catalog.GatewayRemote:
			runs = k.URL
		}
		gsCopy := gs
		unifiedGW := snap.Catalog.MCPGatewayMode == catalog.GatewayModeUnified
		gwRows = append(gwRows, webviews.MCPGatewayServerRow{
			Name:        gs.Name.String(),
			Description: desc,
			Kind:        kindLabel,
			KindIcon:    kindIcon,
			Runs:        runs,
			Flag:        flagStr,
			HealthClass: "muted",
			HealthLabel: "Not checked",
			Machines:    "All machines",
			Grid: buildMCPGrid(
				gs.Name.String(),
				true,
				func(m string) bool { return gsCopy.AllowsMachine(m) },
				func(k kernel.HarnessKind) bool {
					return gsCopy.Wants(k) && (unifiedGW || slices.Contains(gatewayAgents, k))
				},
				pairedClients,
				s.state.HubName,
			),
		})
	}

	mixtapeMCPNames := make(map[string]struct{})
	for _, srv := range snap.Catalog.MCPServers {
		mixtapeMCPNames[srv.Name.String()] = struct{}{}
	}
	for _, gs := range snap.Catalog.MCPGateway {
		mixtapeMCPNames[gs.Name.String()] = struct{}{}
	}

	// Scan hub-local outside MCP servers only when signed in (never leak local configs signed out).
	var outsideRows []webviews.MCPOutsideRow
	if page.SignedIn {
		allOutsideMCP := store.ScanOutsideMCP(s.state.Sources.Home, store.Unpinned{}, snap.Catalog.Placements.Keep)
		outsideRows = make([]webviews.MCPOutsideRow, 0, len(allOutsideMCP))
		for _, om := range allOutsideMCP {
			if om.Kept {
				continue
			}
			shortFile := s.shortenHome(om.File)
			if !strings.HasPrefix(shortFile, "~/") && !filepath.IsAbs(shortFile) {
				shortFile = "~/" + shortFile
			}
			manualCleanup := store.ManualMCPCleanupNotice(om.Kind, om.File, om.Name)
			envNames := make([]string, 0, len(om.Env))
			for k := range om.Env {
				envNames = append(envNames, k)
			}
			sort.Strings(envNames)
			_, also := mixtapeMCPNames[om.Name]
			outsideRows = append(outsideRows, webviews.MCPOutsideRow{
				Name:              om.Name,
				Agent:             formAgentInfo(om.Kind),
				Machine:           s.state.HubName,
				File:              shortFile,
				Shown:             om.Shown,
				EnvNames:          envNames,
				Keyed:             om.KeyHeld,
				AlsoInMixtape:     also,
				ManualCleanup:     manualCleanup,
				ImportableKeyless: !om.KeyHeld && !also,
				Key:               om.Key,
			})
		}
	}

	var remoteOutsideRows []webviews.MCPRemoteOutsideRow
	if s.state.Writer != nil {
		keepItems := snap.Catalog.Placements.Keep.Items
		for _, cl := range s.state.Writer.Clients.List() {
			if cl.Report == nil || strings.EqualFold(cl.Machine, s.state.HubName) {
				continue
			}
			for _, hv := range cl.Report.Harnesses {
				for _, rm := range hv.MCPOutside {
					cfg := rm.Config
					if cfg != "" && !strings.HasPrefix(cfg, "~/") && !strings.HasPrefix(cfg, "/") {
						cfg = "~/" + strings.TrimPrefix(cfg, "./")
					}
					keepKey := fmt.Sprintf("mcp:%s:%s:%s#%s", strings.ToLower(cl.Machine), hv.Kind.ID(), cfg, rm.Name)
					legacyKey := fmt.Sprintf("mcp:%s:%s:%s#%s", strings.ToLower(cl.Machine), hv.Kind.ID(), rm.Config, rm.Name)
					if slices.Contains(keepItems, keepKey) || slices.Contains(keepItems, legacyKey) {
						continue
					}
					_, also := mixtapeMCPNames[rm.Name]
					tr := string(rm.Transport)
					isURL := tr == "http" || tr == "sse"
					target := rm.Target
					if target == "" {
						if isURL && rm.URL != nil {
							target = *rm.URL
						} else if rm.Command != "" {
							if len(rm.Args) > 0 {
								target = rm.Command + " " + strings.Join(rm.Args, " ")
							} else {
								target = rm.Command
							}
						}
					}
					hasSecrets := rm.HasSecrets || len(rm.SecretEnvKeys) > 0
					reportKey := rm.Key
					if reportKey == "" {
						reportKey = rm.Name
					}
					remoteOutsideRows = append(remoteOutsideRows, webviews.MCPRemoteOutsideRow{
						Name:               rm.Name,
						Agent:              formAgentInfo(hv.Kind),
						Machine:            cl.Machine,
						Transport:          tr,
						Target:             target,
						IsRemoteURL:        isURL,
						Config:             rm.Config,
						SecretEnvKeys:      rm.SecretEnvKeys,
						HasSecrets:         hasSecrets,
						AlsoInMixtape:      also,
						ImportableKeyless:  !hasSecrets && !also,
						ImportableKeyedURL: isURL && hasSecrets && !also,
						ReportKey:          reportKey,
						KeepKey:            keepKey,
					})
				}
			}
		}
	}

	mcpBase, _, hErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, catalog.MCPFile)
	ignoreErr(hErr)

	metaURL := ""
	const hubReach = "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine."
	if s.state.Writer != nil {
		metaURL = strings.TrimRight(s.state.Writer.Origin, "/") + "/gateway/all"
	}

	keyFlash := ""
	switch r.URL.Query().Get("key") {
	case "set":
		if kn := r.URL.Query().Get("k"); kn != "" {
			keyFlash = fmt.Sprintf("Secret %s saved. It is never shown again.", kn)
		} else {
			keyFlash = "Secret saved. It is never shown again."
		}
	case "replaced":
		if kn := r.URL.Query().Get("k"); kn != "" {
			keyFlash = fmt.Sprintf("Secret %s replaced. It is never shown again.", kn)
		} else {
			keyFlash = "Secret replaced. It is never shown again."
		}
	case "removed":
		if kn := r.URL.Query().Get("k"); kn != "" {
			keyFlash = fmt.Sprintf("Secret %s removed.", kn)
		} else {
			keyFlash = "Secret removed."
		}
	}

	if keyFlash != "" {
		markHTMLNoCache(r.Context())
	}

	s.renderPageForRequest(w, r, "mcp.html", page, webviews.MCPPage{
		Page: page,
		V: webviews.MCPView{
			Base:             mcpBase,
			MetaURL:          metaURL,
			PendingApprovals: pendingApprovals,
			Keys:             keys,
			KeyFlash:         keyFlash,
			Servers:          localRows,
			Gateway:          gwRows,
			Outside:          outsideRows,
			RemoteOutside:    remoteOutsideRows,
			Agents:           mcpAgentInfos,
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

func gatewayServerSecretNames(gs catalog.GatewayServer) []string {
	var out []string
	switch k := gs.Kind.(type) {
	case catalog.GatewayRemote:
		if k.Key != nil && *k.Key != "" {
			out = append(out, *k.Key)
		}
		if k.OAuth != nil {
			if k.OAuth.TokenKey != "" {
				out = append(out, k.OAuth.TokenKey)
			}
			if k.OAuth.ClientSecretKey != nil && *k.OAuth.ClientSecretKey != "" {
				out = append(out, *k.OAuth.ClientSecretKey)
			}
		}
	case catalog.GatewayHub:
		for _, v := range k.Env {
			if sec, ok := v.(catalog.EnvSecret); ok && sec.KeyName != "" {
				out = append(out, sec.KeyName)
			}
		}
	}
	return out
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

func (s *Server) mcpFormAgents(selected map[kernel.HarnessKind]bool) []webviews.FormAgentChoice {
	out := make([]webviews.FormAgentChoice, 0)
	for _, k := range kernel.AllHarnesses() {
		if k == kernel.HarnessHerdr {
			continue
		}
		out = append(out, webviews.FormAgentChoice{
			Agent:   formAgentInfo(k),
			Checked: selected[k],
		})
	}
	return out
}

func (s *Server) handleMCPNewForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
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
	base, _, hErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, catalog.MCPFile)
	ignoreErr(hErr)
	s.renderPage(w, "mcp_form.html", webviews.MCPFormPage{
		Page: page,
		F: webviews.MCPForm{
			Base:         base,
			Kind:         "local",
			AuthMode:     "key",
			Secrets:      secrets,
			Mode:         "all",
			Agents:       s.mcpFormAgents(nil),
			MachinesMode: "all",
		},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleMCPEditForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", "Edit "+name, frame)
	page.BackHref = "/mcp"
	base, _, hErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, catalog.MCPFile)
	ignoreErr(hErr)
	s.renderPage(w, "mcp_form.html", webviews.MCPFormPage{
		Page: page,
		F: webviews.MCPForm{
			Base:         base,
			Old:          name,
			Name:         name,
			Kind:         "local",
			Mode:         "all",
			Agents:       s.mcpFormAgents(nil),
			MachinesMode: "all",
		},
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func parseEnvLines(raw string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k != "" {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

func parseLineList(raw string) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

const mcpSecretRefusalMsg = "This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the MCP page and name it as {secret:<name>} in a hub or remote server."

func (s *Server) handleMCPSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	rawKind := strings.TrimSpace(form.Get("kind"))
	if rawKind == "" {
		rawKind = "local"
	}
	renderFormErr := func(status int, msg string) {
		if wantsJSON(r.Header) {
			writeJSONError(w, status, msg)
			return
		}
		frame := s.frameOrEmpty()
		page := s.buildFramePage(r.Header, "/mcp", "Add MCP server", frame)
		page.BackHref = "/mcp"
		sel := map[kernel.HarnessKind]bool{}
		for _, a := range form["agent"] {
			if hk, err := kernel.ParseHarnessKind(a); err == nil {
				sel[hk] = true
			}
		}
		s.renderPageStatus(w, status, "mcp_form.html", webviews.MCPFormPage{
			Page: page,
			F: webviews.MCPForm{
				Base:         form.Get("base"),
				Old:          form.Get("old"),
				Name:         name,
				Kind:         rawKind,
				Description:  form.Get("description"),
				Command:      form.Get("command"),
				Args:         form.Get("args"),
				URL:          form.Get("url"),
				Env:          form.Get("env"),
				Mode:         form.Get("mode"),
				Agents:       s.mcpFormAgents(sel),
				MachinesMode: form.Get("machines_mode"),
				Error:        msg,
			},
			SendOnSave: page.Sync != nil && page.Sync.On(),
		})
	}
	slug, err := kernel.NewSlug(name)
	if err != nil {
		renderFormErr(http.StatusBadRequest, "Server name must be a lowercase slug.")
		return
	}
	mcpKind := catalog.MCPKindLocal
	switch rawKind {
	case "remote":
		mcpKind = catalog.MCPKindRemote
	case "hub":
		mcpKind = catalog.MCPKindHub
	}
	envMap := parseEnvLines(form.Get("env"))
	for _, v := range envMap {
		if _, isRef := catalog.SecretRef(v); isRef {
			continue
		}
		if sErr := hubapi.NoSecret("mcp.toml", v); sErr != nil {
			renderFormErr(http.StatusConflict, mcpSecretRefusalMsg)
			return
		}
	}
	var harnessFilter *catalog.HarnessFilter
	mode := form.Get("mode")
	if mode == "only" || mode == "except" {
		var kinds []kernel.HarnessKind
		for _, a := range form["agent"] {
			if hk, errK := kernel.ParseHarnessKind(a); errK == nil {
				kinds = append(kinds, hk)
			}
		}
		if len(kinds) > 0 {
			if mode == "only" {
				hf := catalog.HarnessFilter{Value: catalog.HarnessFilterOnly{Harnesses: kinds}}
				harnessFilter = &hf
			} else {
				hf := catalog.HarnessFilter{Value: catalog.HarnessFilterExcept{Harnesses: kinds}}
				harnessFilter = &hf
			}
		}
	}
	in := store.ServerInput{
		Name:        slug.String(),
		Kind:        mcpKind,
		Description: strings.TrimSpace(form.Get("description")),
		URL:         strings.TrimSpace(form.Get("url")),
		Command:     strings.TrimSpace(form.Get("command")),
		Args:        parseLineList(form.Get("args")),
		Env:         envMap,
		Requires:    parseLineList(form.Get("requires")),
		Tools:       parseLineList(form.Get("tools")),
		Harnesses:   harnessFilter,
	}
	if checkErr := store.CheckMCPServer(in); checkErr != nil {
		if strings.Contains(strings.ToLower(checkErr.Error()), "secret") || strings.Contains(strings.ToLower(checkErr.Error()), "key") {
			renderFormErr(http.StatusConflict, mcpSecretRefusalMsg)
			return
		}
		renderFormErr(http.StatusBadRequest, checkErr.Error())
		return
	}
	current, readErr := store.ReadMCPFile(s.state.Sources.Knowledge)
	ignoreErr(readErr)
	updated, uErr := store.UpsertMCPServer(current, in)
	if uErr != nil {
		renderFormErr(http.StatusBadRequest, uErr.Error())
		return
	}
	if sErr := hubapi.NoSecret("mcp.toml", updated); sErr != nil {
		renderFormErr(http.StatusConflict, mcpSecretRefusalMsg)
		return
	}
	rel := catalog.MCPFile
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Save MCP server " + slug.String() + " in Mixtape",
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(updated), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	next := "/mcp"
	if s.state.Writer != nil && s.state.Writer.Delegation.IsActive(nowUnix()) {
		next = "/mcp?sent=1"
	}
	s.finishSave(w, r, next)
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
	rel := catalog.MCPFile
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Remove MCP server " + name + " in Mixtape",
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
	existed := false
	if existingNames, lErr := s.state.Gateway.Keystore().List(); lErr == nil {
		existed = slices.Contains(existingNames, name)
	}
	sec := mcrypto.NewSecretBytes([]byte(val))
	defer sec.Zero()
	if err := s.state.Gateway.Keystore().Set(name, sec); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.Gateway.KeyChanged(name)
	s.state.UIEvents.Bump()
	action := "set"
	if existed {
		action = "replaced"
	}
	target := "/mcp?key=" + action + "&k=" + url.QueryEscape(name) + "#keys"
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, hubapi.NewDone(target, false, nil))
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- internal relative route with escaped key name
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
	target := "/mcp?key=removed&k=" + url.QueryEscape(name) + "#keys"
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, hubapi.NewDone(target, false, nil))
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- internal relative route with escaped key name
}

func (s *Server) handleMCPBringIn(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(form.Get("key"))
	agentID := strings.TrimSpace(form.Get("agent"))
	fileParam := strings.TrimPrefix(strings.TrimSpace(form.Get("file")), "~/")
	nameParam := strings.TrimSpace(form.Get("name"))
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	outsideList := store.ScanOutsideMCP(s.state.Sources.Home, store.Unpinned{}, snap.Catalog.Placements.Keep)
	var chosen *store.OutsideServer
	for i := range outsideList {
		om := &outsideList[i]
		if key != "" && om.Key == key {
			chosen = om
			break
		}
		if agentID != "" && om.Kind.ID() == agentID && om.Name == nameParam &&
			(fileParam == "" || om.File == fileParam || strings.TrimPrefix(s.shortenHome(om.File), "~/") == fileParam) {
			chosen = om
			break
		}
	}
	if chosen == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Outside MCP server not found.")
		return
	}
	if chosen.KeyHeld {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That server holds a key or token; import its key first.")
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	if name == "" {
		name = chosen.Name
	}
	slug, sErr := kernel.NewSlug(name)
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Server name must be a lowercase slug.")
		return
	}
	kind := catalog.MCPKindLocal
	if chosen.Remote {
		kind = catalog.MCPKindRemote
	}
	in := store.ServerInput{
		Name:    slug.String(),
		Kind:    kind,
		URL:     chosen.URL,
		Command: chosen.Command,
		Args:    chosen.Args,
		Env:     chosen.Env,
	}
	mcpPath := filepath.Join(s.state.Sources.Knowledge, catalog.MCPFile)
	current := ""
	if raw, rErr := safefs.ReadBoundedRegular(mcpPath, 1024*1024); rErr == nil {
		current = string(raw)
	}
	updated, uErr := store.UpsertMCPServer(current, in)
	if uErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, uErr.Error())
		return
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{catalog.MCPFile},
		Message: "Import MCP server " + slug.String() + " into Mixtape",
	}}, func() error {
		return safefs.WriteAtomicPath(mcpPath, []byte(updated), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/mcp#server-"+slug.String())
}

func (s *Server) handleMCPBringInRemote(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	machine := strings.TrimSpace(form.Get("machine"))
	agentID := strings.TrimSpace(form.Get("agent"))
	key := strings.TrimSpace(form.Get("key"))
	if s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Writer unavailable.")
		return
	}
	var found *catalog.OutsideMCPReport
	var foundMachine string
	for _, cl := range s.state.Writer.Clients.List() {
		if cl.Report == nil || !strings.EqualFold(cl.Machine, machine) {
			continue
		}
		for _, hv := range cl.Report.Harnesses {
			if agentID != "" && hv.Kind.ID() != agentID {
				continue
			}
			for i := range hv.MCPOutside {
				rm := &hv.MCPOutside[i]
				if rm.Key == key || rm.Name == key {
					found = rm
					foundMachine = cl.Machine
					break
				}
			}
			if found != nil {
				break
			}
		}
		if found != nil {
			break
		}
	}
	if found == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Remote MCP server not found.")
		return
	}
	slug, sErr := kernel.NewSlug(store.SuggestMCPSlug(found.Name))
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Server name must be a lowercase slug.")
		return
	}
	tr := string(found.Transport)
	isURL := tr == "http" || tr == "sse"
	hasSecrets := found.HasSecrets || len(found.SecretEnvKeys) > 0
	var in store.ServerInput
	needsKey := false
	if isURL {
		rawURL := strings.TrimSpace(found.Target)
		if rawURL == "" && found.URL != nil {
			rawURL = strings.TrimSpace(*found.URL)
		}
		if sErr := hubapi.NoSecret(catalog.MCPFile, rawURL); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		in = store.ServerInput{
			Name: slug.String(),
			Kind: catalog.MCPKindRemote,
			URL:  rawURL,
		}
		if hasSecrets {
			in.Auth = store.RemoteAuth{Key: slug.String()}
			needsKey = true
		}
	} else {
		if hasSecrets {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That server holds a secret; add it manually under Secrets.")
			return
		}
		cmd := strings.TrimSpace(found.Command)
		var args []string
		if cmd != "" {
			args = append(args, found.Args...)
		} else if parts := strings.Fields(found.Target); len(parts) > 0 {
			cmd = parts[0]
			args = append(args, parts[1:]...)
		}
		if cmd == "" {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, "That server has no command to import.")
			return
		}
		if sErr := hubapi.NoSecret(catalog.MCPFile, cmd); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		for _, a := range args {
			if sErr := hubapi.NoSecret(catalog.MCPFile, a); sErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
				return
			}
		}
		env := make(map[string]string, len(found.Env))
		for k, v := range found.Env {
			if sErr := hubapi.NoSecret(catalog.MCPFile, v); sErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
				return
			}
			env[k] = v
		}
		var machines []string
		moRaw := strings.TrimSpace(form.Get("machine_only"))
		machineOnly := moRaw == "1" || moRaw == "on" || moRaw == "true" || (moRaw == "" && form.Get("has_machine_only") != "1")
		if machineOnly && foundMachine != "" {
			machines = []string{foundMachine}
		}
		in = store.ServerInput{
			Name:     slug.String(),
			Kind:     catalog.MCPKindLocal,
			Command:  cmd,
			Args:     args,
			Env:      env,
			Machines: machines,
		}
	}
	mcpPath := filepath.Join(s.state.Sources.Knowledge, catalog.MCPFile)
	current := ""
	if raw, rErr := safefs.ReadBoundedRegular(mcpPath, 1024*1024); rErr == nil {
		current = string(raw)
	}
	updated, uErr := store.UpsertMCPServer(current, in)
	if uErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, uErr.Error())
		return
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{catalog.MCPFile},
		Message: fmt.Sprintf("Import MCP server %s from %s into Mixtape", slug.String(), foundMachine),
	}}, func() error {
		return safefs.WriteAtomicPath(mcpPath, []byte(updated), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	if needsKey {
		s.finishSave(w, r, "/mcp?key=need&k="+url.QueryEscape(slug.String())+"#key-"+slug.String())
		return
	}
	s.finishSave(w, r, "/mcp#server-"+slug.String())
}

func locateOutsideMCPFile(agent, file string) (kernel.HarnessKind, string, bool) {
	normFile := strings.TrimPrefix(strings.TrimSpace(file), "~/")
	for _, entry := range harness.OutsideFiles {
		k, err := kernel.ParseHarnessKind(entry.Kind.ID())
		if err != nil {
			continue
		}
		if k.ID() == agent && entry.File == normFile {
			return k, entry.File, true
		}
	}
	return "", "", false
}

func extractOutsideCommandArgsEnv(rawBytes []byte, rel, name, secretEnvVar string) (string, []string, map[string]string) {
	env := map[string]string{}
	if strings.HasSuffix(strings.ToLower(rel), ".json") || strings.HasSuffix(strings.ToLower(rel), ".jsonc") {
		var root map[string]any
		if err := json.Unmarshal(rawBytes, &root); err == nil {
			var servers map[string]any
			if s, ok := root["mcpServers"].(map[string]any); ok {
				servers = s
			} else if s, ok := root["mcp"].(map[string]any); ok {
				servers = s
			} else if s, ok := root["servers"].(map[string]any); ok {
				servers = s
			}
			if entry, ok := servers[name].(map[string]any); ok {
				cmd, okCmd := entry["command"].(string)
				_ = okCmd
				var args []string
				if rawArgs, ok := entry["args"].([]any); ok {
					for _, a := range rawArgs {
						if s, ok := a.(string); ok {
							args = append(args, s)
						}
					}
				}
				if rawEnv, ok := entry["env"].(map[string]any); ok {
					for k, v := range rawEnv {
						if k == secretEnvVar {
							continue
						}
						if s, ok := v.(string); ok {
							env[k] = s
						}
					}
				}
				return cmd, args, env
			}
		}
	}
	return "", nil, env
}

func (s *Server) buildBringKeyServerInput(kind kernel.HarnessKind, rel, name string, rawBytes []byte, plan *store.BringKeyPlan) (store.ServerInput, string) {
	if plan.RemoteURL != "" {
		return store.ServerInput{
			Name: name,
			Kind: catalog.MCPKindRemote,
			URL:  plan.RemoteURL,
			Auth: store.RemoteAuth{Key: name, Header: plan.HeaderName},
		}, "remote"
	}
	cmd, args, env := extractOutsideCommandArgsEnv(rawBytes, rel, name, plan.EnvVar)
	if cmd == "" {
		all := store.ScanOutsideMCP(s.state.Sources.Home, store.Unpinned{}, catalog.Keep{})
		for i := range all {
			if all[i].Kind == kind && all[i].File == rel && all[i].Name == name {
				cmd = all[i].Command
				args = append([]string(nil), all[i].Args...)
				for k, v := range all[i].Env {
					if k != plan.EnvVar {
						env[k] = v
					}
				}
				break
			}
		}
	}
	if plan.EnvVar != "" {
		env[plan.EnvVar] = "{secret:" + name + "}"
	}
	return store.ServerInput{
		Name:    name,
		Kind:    catalog.MCPKindHub,
		Command: cmd,
		Args:    args,
		Env:     env,
	}, "hub"
}

func (s *Server) handleMCPBringKeyReview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	agent := strings.TrimSpace(r.URL.Query().Get("agent"))
	fileParam := strings.TrimSpace(r.URL.Query().Get("file"))
	if unesc, err := url.QueryUnescape(fileParam); err == nil && unesc != "" {
		fileParam = unesc
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if unesc, err := url.QueryUnescape(name); err == nil && unesc != "" {
		name = unesc
	}
	kind, rel, ok := locateOutsideMCPFile(agent, fileParam)
	if !ok {
		s.handleNotFound(w, r)
		return
	}
	full := filepath.Join(s.state.Sources.Home, filepath.FromSlash(rel))
	rawBytes, rErr := safefs.ReadBoundedRegular(full, 16*1024*1024)
	if rErr != nil {
		writePlain(w, http.StatusBadRequest, "That agent's file can't be read.\n")
		return
	}
	plan, pErr := store.PlanBringKey(s.state.Sources.Home, kind, rel, name, name)
	if pErr != nil {
		writePlain(w, http.StatusBadRequest, pErr.Error()+"\n")
		return
	}
	sum := sha256.Sum256(rawBytes)
	fileHash := hex.EncodeToString(sum[:])
	in, kindWord := s.buildBringKeyServerInput(kind, rel, name, rawBytes, plan)
	entryText, uErr := store.UpsertMCPServer("", in)
	ignoreErr(uErr)
	keyField := plan.EnvVar
	if plan.IsHeader && plan.HeaderName != "" {
		keyField = plan.HeaderName
	}
	if keyField == "" {
		keyField = "config"
	}
	copyAt := ""
	if plan.Editable && s.state.Writer != nil {
		day := time.Unix(int64(nowUnix()), 0).UTC().Format("2006-01-02") // #nosec G115 -- unix timestamp in range
		copyAt = s.shortenHome(filepath.Join(s.state.Writer.StateDir, "brought-in", day, filepath.FromSlash(rel)))
	}
	after := fmt.Sprintf("%s can't reach servers through the hub's gateway, so it won't have %s afterwards.", kind.DisplayName(), name)
	if slices.Contains(gatewayAgents, kind) {
		after = fmt.Sprintf("%s on this machine then reaches %s through the hub's gateway, once mxtp runs.", kind.DisplayName(), name)
	}
	mcpBase, _, hErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, catalog.MCPFile)
	ignoreErr(hErr)
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPage(r.Header, "/mcp", "Import "+name, snap, "global", false)
	page.BackHref = "/mcp"
	page.Totals = "MCP server"
	s.renderPage(w, "mcp_bring_key.html", webviews.MCPBringKeyPage{
		Page:            page,
		Agent:           kind.ID(),
		AgentName:       kind.DisplayName(),
		File:            "~/" + rel,
		Name:            name,
		Kind:            kindWord,
		KeyField:        keyField,
		Entry:           strings.TrimSpace(entryText),
		RemovesOriginal: plan.Editable,
		ManualCleanup:   plan.Notice,
		CopyAt:          copyAt,
		After:           after,
		Hash:            fileHash,
		Base:            mcpBase,
	})
}

func (s *Server) handleMCPBringKeyConfirm(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmBringInKey) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with your passkey to move the key.")
		return
	}
	agent := strings.TrimSpace(form.Get("agent"))
	fileParam := strings.TrimSpace(form.Get("file"))
	name := strings.TrimSpace(form.Get("name"))
	kind, rel, locOK := locateOutsideMCPFile(agent, fileParam)
	if !locOK {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Mixtape doesn't manage that file, so nothing was changed.")
		return
	}
	if s.state.Gateway == nil || s.state.Gateway.Keystore() == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Keystore is unavailable.")
		return
	}
	full := filepath.Join(s.state.Sources.Home, filepath.FromSlash(rel))
	was, rErr := safefs.ReadBoundedRegular(full, 16*1024*1024)
	if rErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Could not read that config file anymore — refresh the page and try again.")
		return
	}
	sum := sha256.Sum256(was)
	if wantHash := strings.TrimSpace(form.Get("hash")); wantHash != "" && hex.EncodeToString(sum[:]) != wantHash {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "The agent's file changed since you opened this page, so nothing was moved. Reload and try again.")
		return
	}
	if existingKeys, lErr := s.state.Gateway.Keystore().List(); lErr == nil && slices.Contains(existingKeys, name) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("A key named %s is already stored. Remove it under Secrets first, or rename the server in the agent.", name))
		return
	}
	plan, sec, tErr := store.TakeBringKey(s.state.Sources.Home, kind, rel, name)
	if tErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, tErr.Error())
		return
	}
	defer sec.Zero()
	in, _ := s.buildBringKeyServerInput(kind, rel, name, was, plan)
	var newFile, redactedCopy []byte
	if plan.Editable {
		nf, _, wErr := store.WithoutMCPEntry(kind, rel, was, name)
		if wErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, wErr.Error())
			return
		}
		rc, _, rcErr := store.WithoutMCPKey(kind, rel, was, name)
		if rcErr != nil {
			rc = nf
		}
		newFile = nf
		redactedCopy = rc
	}
	if err := s.state.Gateway.Keystore().Set(name, sec); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Could not save the secret in the hub keystore, so your agent config was left untouched.")
		return
	}
	s.state.Gateway.KeyChanged(name)
	mcpPath := filepath.Join(s.state.Sources.Knowledge, catalog.MCPFile)
	current := ""
	if raw, curErr := safefs.ReadBoundedRegular(mcpPath, 1024*1024); curErr == nil {
		current = string(raw)
	}
	updated, uErr := store.UpsertMCPServer(current, in)
	if uErr != nil {
		_, delErr := s.state.Gateway.Keystore().Delete(name)
		ignoreErr(delErr)
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, uErr.Error())
		return
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{catalog.MCPFile},
		Message: fmt.Sprintf("Bring the MCP server %s into Mixtape, its key in the hub's keystore", name),
	}}, func() error {
		return safefs.WriteAtomicPath(mcpPath, []byte(updated), 0o644)
	}); cErr != nil {
		_, delErr := s.state.Gateway.Keystore().Delete(name)
		ignoreErr(delErr)
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	if plan.Editable {
		day := time.Unix(int64(nowUnix()), 0).UTC().Format("2006-01-02") // #nosec G115 -- unix timestamp in range
		copyPath := filepath.Join(s.state.Writer.StateDir, "brought-in", day, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(copyPath), 0o700); mkErr == nil { // #nosec G301,G703 -- hub state backup dir
			ignoreErr(safefs.WriteAtomicPath(copyPath, redactedCopy, 0o600))
		}
		if wErr := store.EnsureBringKeySafeWrite(s.state.Sources.Home, rel, newFile); wErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("%s is in mcp.toml and its key is stored, but %s could not be updated; remove the old entry in %s yourself.", name, fileParam, kind.DisplayName()))
			return
		}
	}
	s.finishSave(w, r, "/mcp#server-"+name)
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
