package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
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
		mode, marks := mcpModeAndMarks(srv.Harnesses)
		var skippedOn []string
		var byHand []string
		for _, cl := range pairedClients {
			if cl.Report == nil {
				continue
			}
			if srv.AllowsMachine(cl.Machine) && slices.Contains(cl.Report.MCPSkipped, srv.Name.String()) {
				seenSkip := false
				for _, existing := range skippedOn {
					if strings.EqualFold(existing, cl.Machine) {
						seenSkip = true
						break
					}
				}
				if !seenSkip {
					skippedOn = append(skippedOn, cl.Machine)
				}
			}
			for _, hr := range cl.Report.Harnesses {
				if slices.Contains(hr.MCPByHand, srv.Name.String()) {
					byHand = append(byHand, fmt.Sprintf("%s · also set up by hand in %s", cl.Machine, hr.Kind.DisplayName()))
				}
			}
		}
		meta := ""
		if len(skippedOn) > 0 {
			meta = strings.Join(skippedOn, ", ") + " skipped"
		}
		flag := ""
		if len(byHand) > 0 {
			flag = "Also set up by hand"
		}
		localRows = append(localRows, webviews.MCPLocalServerRow{
			Name:                srv.Name.String(),
			Description:         desc,
			Meta:                meta,
			Flag:                flag,
			Mode:                mode,
			Marks:               marks,
			Notes:               byHand,
			Runs:                runs,
			Env:                 envPairs,
			Needs:               strings.Join(srv.Requires, ", "),
			Machines:            mcpMachinesLabel(srv.Machines),
			SuggestMachineScope: len(srv.Machines) == 0 && len(skippedOn) > 0,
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
		runs := ""
		var envPairs []webviews.FactPair
		switch k := gs.Kind.(type) {
		case catalog.GatewayHub:
			kindLabel = "Hub"
			kindIcon = webviews.IconKindHub
			runs = k.Command
			if len(k.Args) > 0 {
				runs += " " + strings.Join(k.Args, " ")
			}
			for ek, ev := range k.Env {
				if plain, okPlain := ev.(catalog.EnvPlain); okPlain {
					envPairs = append(envPairs, webviews.FactPair{Key: ek, Value: fmt.Sprintf("%q", plain.Value)})
				}
			}
			sort.Slice(envPairs, func(i, j int) bool { return envPairs[i].Key < envPairs[j].Key })
		case catalog.GatewayRemote:
			runs = k.URL
		}
		keyRefs := make([]webviews.MCPKeyRef, 0)
		var missingKeys []string
		for _, kn := range gatewayServerSecretNames(gs) {
			isSet := keySet[kn]
			keyRefs = append(keyRefs, webviews.MCPKeyRef{Name: kn, Set: isSet})
			if !isSet {
				missingKeys = append(missingKeys, kn)
			}
		}
		flagStr := ""
		if kindLabel == "Hub" && hubRefusal != "" {
			flagStr = hubRefusal
		} else if len(missingKeys) > 0 {
			flagStr = "Secret not set: " + strings.Join(missingKeys, ", ")
		}
		toolsLabel := "All"
		if len(gs.Tools) > 0 {
			ts := make([]string, 0, len(gs.Tools))
			for t := range gs.Tools {
				ts = append(ts, t)
			}
			sort.Strings(ts)
			toolsLabel = strings.Join(ts, ", ")
		}
		approveLabel := ""
		var approveList []string
		for t := range gs.ApproveTools {
			approveList = append(approveList, t)
		}
		sort.Strings(approveList)
		switch {
		case gs.ApproveDestructive && len(approveList) > 0:
			approveLabel = "Destructive tools + " + strings.Join(approveList, ", ")
		case gs.ApproveDestructive:
			approveLabel = "Destructive tools"
		case len(approveList) > 0:
			approveLabel = strings.Join(approveList, ", ")
		}
		healthClass := "quiet"
		healthLabel := "Not checked"
		toolCount := 0
		if s.state.Gateway != nil && s.state.Gateway.Catalog != nil {
			if cached, okCat := s.state.Gateway.Catalog.Snapshot(gs.Name.String()); okCat {
				healthClass = mcpHealthClass(cached.Health.Status)
				healthLabel = cached.Health.Status.Label()
				toolCount = len(cached.Tools)
			}
		}
		mode, marks := mcpModeAndMarks(gs.Harnesses)
		gsCopy := gs
		unifiedGW := snap.Catalog.MCPGatewayMode == catalog.GatewayModeUnified
		gwRows = append(gwRows, webviews.MCPGatewayServerRow{
			Name:        gs.Name.String(),
			Description: desc,
			Kind:        kindLabel,
			KindIcon:    kindIcon,
			Mode:        mode,
			Marks:       marks,
			Runs:        runs,
			Env:         envPairs,
			Keys:        keyRefs,
			Tools:       toolsLabel,
			ToolCount:   toolCount,
			Approve:     approveLabel,
			IsOAuth:     gs.IsOAuth(),
			Flag:        flagStr,
			HealthClass: healthClass,
			HealthLabel: healthLabel,
			Machines:    mcpMachinesLabel(gs.Machines),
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
			envSet := make(map[string]struct{}, len(om.Env)+len(om.SecretKeys))
			for k := range om.Env {
				envSet[k] = struct{}{}
			}
			for _, k := range om.SecretKeys {
				envSet[k] = struct{}{}
			}
			envNames := make([]string, 0, len(envSet))
			for k := range envSet {
				envNames = append(envNames, k)
			}
			sort.Strings(envNames)
			suggestedName := om.Name
			if _, slugErr := kernel.NewSlug(suggestedName); slugErr != nil {
				suggestedName = store.SuggestMCPSlug(om.Name)
			}
			_, alsoExact := mixtapeMCPNames[om.Name]
			_, alsoSuggested := mixtapeMCPNames[suggestedName]
			also := alsoExact || (suggestedName != "" && alsoSuggested)

			keyed := false
			manualCleanup := ""
			importableKeyless := false
			stays := ""
			guidedURL := ""
			if om.KeyHeld {
				if plan, planErr := store.PlanBringKey(s.state.Sources.Home, om.Kind, om.File, om.Name, suggestedName); planErr == nil {
					keyed = true
					manualCleanup = plan.Notice
					if manualCleanup == "" {
						manualCleanup = store.ManualMCPCleanupNotice(om.Kind, om.File, om.Name)
					}
				} else {
					stays = "Stays here: " + planErr.Error()
					gKind := "hub"
					if om.Remote {
						gKind = "remote"
					}
					guidedURL = buildGuidedMCPNewURL(gKind, suggestedName, om.URL, om.Shown, om.SecretKeys, true, "")
				}
			} else {
				checkKind := catalog.MCPKindLocal
				if om.Remote {
					checkKind = catalog.MCPKindRemote
				}
				checkIn := store.ServerInput{
					Name:    suggestedName,
					Kind:    checkKind,
					URL:     om.URL,
					Command: om.Command,
					Args:    om.Args,
					Env:     om.Env,
				}
				if checkErr := store.CheckMCPServer(checkIn); checkErr == nil {
					importableKeyless = !also
				} else {
					stays = "Stays here: " + checkErr.Error()
					gKind := "local"
					if om.Remote {
						gKind = "remote"
					}
					guidedURL = buildGuidedMCPNewURL(gKind, suggestedName, om.URL, om.Command, nil, false, "")
				}
			}
			transportLbl := "Local"
			if om.Remote {
				transportLbl = "Remote"
			}
			outsideRows = append(outsideRows, webviews.MCPOutsideRow{
				Name:              om.Name,
				Agent:             formAgentInfo(om.Kind),
				Machine:           s.state.HubName,
				File:              shortFile,
				Transport:         transportLbl,
				IsRemote:          om.Remote,
				Shown:             om.Shown,
				EnvNames:          envNames,
				Keyed:             keyed,
				AlsoInMixtape:     also,
				ManualCleanup:     manualCleanup,
				Stays:             stays,
				GuidedURL:         guidedURL,
				ImportableKeyless: importableKeyless,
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
					suggestedName := rm.Name
					if _, slugErr := kernel.NewSlug(suggestedName); slugErr != nil {
						suggestedName = store.SuggestMCPSlug(rm.Name)
					}
					_, alsoExact := mixtapeMCPNames[rm.Name]
					_, alsoSuggested := mixtapeMCPNames[suggestedName]
					also := alsoExact || (suggestedName != "" && alsoSuggested)
					tr := string(rm.Transport)
					isURL := tr == "http" || tr == "sse"
					target := rm.Target
					rawURL := ""
					if rm.URL != nil {
						rawURL = strings.TrimSpace(*rm.URL)
					}
					if target == "" {
						if isURL && rawURL != "" {
							target = rawURL
						} else if rm.Command != "" {
							if len(rm.Args) > 0 {
								target = rm.Command + " " + strings.Join(rm.Args, " ")
							} else {
								target = rm.Command
							}
						}
					}
					if isURL && rawURL == "" {
						rawURL = strings.TrimSpace(target)
					}
					hasSecrets := rm.HasSecrets || len(rm.SecretEnvKeys) > 0
					reportKey := rm.Key
					if reportKey == "" {
						reportKey = rm.Name
					}
					cleanupNotice := ""
					if rm.CleanupNotice != nil && strings.TrimSpace(*rm.CleanupNotice) != "" {
						cleanupNotice = strings.ReplaceAll(strings.TrimSpace(*rm.CleanupNotice), "`", "")
					} else {
						cleanupNotice = store.OutsideMCPCleanupNotice(hv.Kind, rm.Config)
					}
					importableKeyless := !hasSecrets && !also
					importableKeyedURL := isURL && hasSecrets && !also
					stays := ""
					guidedURL := ""
					if !also && !importableKeyless && !importableKeyedURL {
						gKind := "hub"
						if isURL {
							gKind = "remote"
						} else if !hasSecrets {
							gKind = "local"
						}
						cmdHint := rm.Command
						if cmdHint == "" && !isURL {
							if parts := strings.Fields(target); len(parts) > 0 {
								cmdHint = parts[0]
							}
						}
						guidedURL = buildGuidedMCPNewURL(gKind, suggestedName, rawURL, cmdHint, rm.SecretEnvKeys, hasSecrets, cl.Machine)
					}
					if !hasSecrets && !isURL && rm.Command == "" && strings.TrimSpace(target) == "" {
						importableKeyless = false
						stays = "Stays here: missing command"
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
						CleanupNotice:      cleanupNotice,
						Stays:              stays,
						GuidedURL:          guidedURL,
						ImportableKeyless:  importableKeyless,
						ImportableKeyedURL: importableKeyedURL,
						ReportKey:          reportKey,
						KeepKey:            keepKey,
					})
				}
			}
		}
	}

	var mcpProblems []string
	for _, p := range snap.Catalog.Problems {
		if strings.HasSuffix(p.Path, catalog.MCPFile) {
			mcpProblems = append(mcpProblems, p.Message)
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
			Problems:         mcpProblems,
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
	return webviews.GatewayServerSecretNames(gs)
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

func mcpModeAndMarks(hf *catalog.HarnessFilter) (string, []webviews.FormAgentInfo) {
	if hf == nil || hf.Value == nil {
		return "all", nil
	}
	switch v := hf.Value.(type) {
	case catalog.HarnessFilterOnly:
		marks := make([]webviews.FormAgentInfo, 0, len(v.Harnesses))
		for _, k := range v.Harnesses {
			marks = append(marks, formAgentInfo(k))
		}
		return "only", marks
	case catalog.HarnessFilterExcept:
		marks := make([]webviews.FormAgentInfo, 0, len(v.Harnesses))
		for _, k := range v.Harnesses {
			marks = append(marks, formAgentInfo(k))
		}
		return "except", marks
	default:
		return "all", nil
	}
}

func mcpMachinesLabel(machines map[string]struct{}) string {
	if len(machines) == 0 {
		return "All machines"
	}
	list := make([]string, 0, len(machines))
	for m := range machines {
		list = append(list, m)
	}
	sort.Strings(list)
	return strings.Join(list, ", ")
}

func mcpHealthClass(st gateway.HealthStatus) string {
	switch st {
	case gateway.HealthHealthy:
		return "ok"
	case gateway.HealthUnknown:
		return "quiet"
	case gateway.HealthAuthFailed, gateway.HealthMissingKey, gateway.HealthOAuthNeeded, gateway.HealthUnreachable:
		return "warn"
	default:
		return "quiet"
	}
}

func buildGuidedMCPNewURL(kind, name, rawURL, command string, secretKeys []string, hasSecrets bool, machine string) string {
	q := url.Values{}
	q.Set("kind", kind)
	if name != "" && !secret.LooksLikeSecret(name) {
		q.Set("name", name)
	}
	if kind == "remote" {
		if rawURL != "" && !strings.Contains(rawURL, "…") && !secret.LooksLikeSecret(rawURL) {
			q.Set("url", rawURL)
		}
		if hasSecrets {
			q.Set("auth", "key")
			if name != "" && !secret.LooksLikeSecret(name) {
				q.Set("secret_key", name)
			}
			if len(secretKeys) == 1 && !strings.EqualFold(secretKeys[0], "authorization") && !secret.LooksLikeSecret(secretKeys[0]) {
				q.Set("header", secretKeys[0])
			}
		}
	} else {
		if command != "" && !secret.LooksLikeSecret(command) {
			q.Set("command", command)
		}
		if hasSecrets && len(secretKeys) > 0 {
			envKey := secretKeys[0]
			if envKey != "" && !secret.KeyLikeName(envKey) && !secret.LooksLikeSecret(envKey) && catalog.IsEnvName(envKey) {
				q.Set("secret_env", envKey)
			}
		}
		if machine != "" && !secret.LooksLikeSecret(machine) {
			q.Set("machine", machine)
		}
	}
	return "/mcp/new?" + q.Encode()
}

func (s *Server) mcpSecretChoices(snap *hubapi.Snapshot) []webviews.MCPSecretChoice {
	stored := make(map[string]bool)
	if s.state.Gateway != nil && s.state.Gateway.Keystore() != nil {
		if names, err := s.state.Gateway.Keystore().List(); err == nil {
			for _, n := range names {
				stored[n] = true
			}
		}
	}
	all := make(map[string]bool, len(stored))
	for k := range stored {
		all[k] = true
	}
	if snap != nil && snap.Catalog != nil {
		for _, gs := range snap.Catalog.MCPGateway {
			for _, k := range gatewayServerSecretNames(gs) {
				if _, ok := all[k]; !ok {
					all[k] = false
				}
			}
		}
	}
	names := make([]string, 0, len(all))
	for k := range all {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]webviews.MCPSecretChoice, 0, len(names))
	for _, n := range names {
		out = append(out, webviews.MCPSecretChoice{Name: n, Set: all[n]})
	}
	return out
}

func (s *Server) mcpMachineChoices(selected map[string]struct{}) []webviews.MCPMachineChoice {
	pairedByLower := make(map[string]string)
	if s.state != nil && s.state.Writer != nil && s.state.Writer.Clients != nil {
		for _, cl := range s.state.Writer.Clients.List() {
			low := strings.ToLower(cl.Machine)
			if _, ok := pairedByLower[low]; !ok {
				pairedByLower[low] = cl.Machine
			}
		}
	}
	pairedKeys := make([]string, 0, len(pairedByLower))
	for k := range pairedByLower {
		pairedKeys = append(pairedKeys, k)
	}
	sort.Strings(pairedKeys)
	out := make([]webviews.MCPMachineChoice, 0, len(pairedKeys)+len(selected))
	for _, low := range pairedKeys {
		_, checked := selected[low]
		out = append(out, webviews.MCPMachineChoice{
			Name:    pairedByLower[low],
			Checked: checked,
			Paired:  true,
		})
	}
	if len(selected) > 0 {
		var extra []string
		for m := range selected {
			low := strings.ToLower(m)
			if _, ok := pairedByLower[low]; !ok {
				extra = append(extra, m)
			}
		}
		sort.Strings(extra)
		for _, m := range extra {
			out = append(out, webviews.MCPMachineChoice{
				Name:    m,
				Checked: true,
				Paired:  false,
			})
		}
	}
	return out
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

func (s *Server) blankMCPForm(snap *hubapi.Snapshot, kind, base string) webviews.MCPForm {
	switch kind {
	case "remote", "hub":
	default:
		kind = "local"
	}
	return webviews.MCPForm{
		Base:         base,
		Kind:         kind,
		AuthMode:     "none",
		HeaderMode:   "bearer",
		Network:      true,
		Secrets:      s.mcpSecretChoices(snap),
		Mode:         "all",
		Agents:       s.mcpFormAgents(nil),
		MachinesMode: "all",
		Machines:     s.mcpMachineChoices(nil),
	}
}

func applyMCPHarnessesToForm(f *webviews.MCPForm, hf *catalog.HarnessFilter) {
	if hf == nil || hf.Value == nil {
		f.Mode = "all"
		return
	}
	sel := make(map[string]bool)
	switch v := hf.Value.(type) {
	case catalog.HarnessFilterOnly:
		f.Mode = "only"
		for _, k := range v.Harnesses {
			sel[k.ID()] = true
		}
	case catalog.HarnessFilterExcept:
		f.Mode = "except"
		for _, k := range v.Harnesses {
			sel[k.ID()] = true
		}
	default:
		f.Mode = "all"
	}
	for i := range f.Agents {
		f.Agents[i].Checked = sel[f.Agents[i].Agent.ID]
	}
}

func (s *Server) applyMCPMachinesToForm(f *webviews.MCPForm, machines map[string]struct{}) {
	if len(machines) > 0 {
		f.MachinesMode = "only"
		norm := make(map[string]struct{}, len(machines))
		for m := range machines {
			norm[strings.ToLower(m)] = struct{}{}
		}
		f.Machines = s.mcpMachineChoices(norm)
	} else {
		f.MachinesMode = "all"
		f.Machines = s.mcpMachineChoices(nil)
	}
}

func (s *Server) handleMCPNewForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	q := r.URL.Query()
	base, _, hErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, catalog.MCPFile)
	ignoreErr(hErr)
	f := s.blankMCPForm(snap, strings.TrimSpace(q.Get("kind")), base)
	if safeName := strings.TrimSpace(q.Get("name")); safeName != "" && !secret.LooksLikeSecret(safeName) {
		if _, sErr := kernel.NewSlug(safeName); sErr == nil {
			f.Name = safeName
		}
	}
	if f.Kind == "remote" {
		if rawURL := strings.TrimSpace(q.Get("url")); rawURL != "" && !secret.LooksLikeSecret(rawURL) {
			f.URL = rawURL
		}
		if strings.TrimSpace(q.Get("auth")) == "key" || strings.TrimSpace(q.Get("secret_key")) != "" {
			f.AuthMode = "key"
			rawKey := strings.TrimSpace(q.Get("secret_key"))
			keyName := f.Name
			if rawKey != "" && !secret.LooksLikeSecret(rawKey) && catalog.ValidKeyName(rawKey) {
				keyName = rawKey
			}
			if keyName != "" {
				foundSecret := false
				for _, sec := range f.Secrets {
					if sec.Name == keyName {
						foundSecret = true
						break
					}
				}
				if foundSecret {
					f.KeySelect = keyName
				} else {
					f.KeySelect = "__custom__"
					f.KeyCustom = keyName
				}
			}
			if hdr := strings.TrimSpace(q.Get("header")); hdr != "" && !secret.LooksLikeSecret(hdr) && !strings.EqualFold(hdr, "authorization") {
				f.HeaderMode = "custom"
				f.HeaderName = hdr
			}
		}
	} else {
		if cmd := strings.TrimSpace(q.Get("command")); cmd != "" && !secret.LooksLikeSecret(cmd) {
			f.Command = cmd
		}
		if envK := strings.TrimSpace(q.Get("secret_env")); f.Kind == "hub" && envK != "" && !secret.KeyLikeName(envK) && !secret.LooksLikeSecret(envK) && catalog.IsEnvName(envK) {
			secretSlug := f.Name
			if secretSlug == "" {
				secretSlug = "secret"
			}
			f.Env = fmt.Sprintf("%s={secret:%s}", envK, secretSlug)
		}
		if m := strings.TrimSpace(q.Get("machine")); m != "" && !secret.LooksLikeSecret(m) {
			if cleanM, mErr := catalog.ValidateMachineName(m); mErr == nil {
				s.applyMCPMachinesToForm(&f, map[string]struct{}{strings.ToLower(cleanM): {}})
			}
		}
	}
	page := s.buildPage(r.Header, "/mcp", "Add an MCP server", snap, "global", false)
	page.BackHref = "/mcp"
	page.Totals = "MCP server"
	s.renderPage(w, "mcp_form.html", webviews.MCPFormPage{
		Page:       page,
		F:          f,
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func (s *Server) handleMCPEditForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	base, _, hErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, catalog.MCPFile)
	ignoreErr(hErr)

	var foundLocal *catalog.LocalServer
	for i := range snap.Catalog.MCPServers {
		if snap.Catalog.MCPServers[i].Name.String() == name {
			foundLocal = &snap.Catalog.MCPServers[i]
			break
		}
	}
	var foundGW *catalog.GatewayServer
	if foundLocal == nil {
		for i := range snap.Catalog.MCPGateway {
			if snap.Catalog.MCPGateway[i].Name.String() == name {
				foundGW = &snap.Catalog.MCPGateway[i]
				break
			}
		}
	}
	if foundLocal == nil && foundGW == nil {
		s.handleNotFound(w, r)
		return
	}

	var f webviews.MCPForm
	if foundLocal != nil {
		f = s.blankMCPForm(snap, "local", base)
		f.Old = name
		f.Name = name
		if foundLocal.Description != nil {
			f.Description = *foundLocal.Description
		}
		f.Command = foundLocal.Command
		f.Args = strings.Join(foundLocal.Args, "\n")
		envKeys := make([]string, 0, len(foundLocal.Env))
		for k := range foundLocal.Env {
			envKeys = append(envKeys, k)
		}
		sort.Strings(envKeys)
		envLines := make([]string, 0, len(envKeys))
		for _, k := range envKeys {
			envLines = append(envLines, k+"="+foundLocal.Env[k])
		}
		f.Env = strings.Join(envLines, "\n")
		f.Requires = strings.Join(foundLocal.Requires, "\n")
		applyMCPHarnessesToForm(&f, foundLocal.Harnesses)
		s.applyMCPMachinesToForm(&f, foundLocal.Machines)
	} else {
		kindStr := "remote"
		if _, isHub := foundGW.Kind.(catalog.GatewayHub); isHub {
			kindStr = "hub"
		}
		f = s.blankMCPForm(snap, kindStr, base)
		f.Old = name
		f.Name = name
		if foundGW.Description != nil {
			f.Description = *foundGW.Description
		}
		if len(foundGW.Tools) > 0 {
			ts := make([]string, 0, len(foundGW.Tools))
			for t := range foundGW.Tools {
				ts = append(ts, t)
			}
			sort.Strings(ts)
			f.Tools = strings.Join(ts, "\n")
		}
		if len(foundGW.ApproveTools) > 0 {
			ats := make([]string, 0, len(foundGW.ApproveTools))
			for t := range foundGW.ApproveTools {
				ats = append(ats, t)
			}
			sort.Strings(ats)
			f.ApproveTools = strings.Join(ats, "\n")
		}
		f.ApproveDestructive = foundGW.ApproveDestructive
		f.HasGatewayPolicy = f.Tools != "" || f.ApproveTools != "" || f.ApproveDestructive
		switch k := foundGW.Kind.(type) {
		case catalog.GatewayRemote:
			f.URL = k.URL
			if k.OAuth != nil {
				f.AuthMode = "oauth2"
				defaultKey := "oauth." + name
				if k.OAuth.TokenKey != defaultKey {
					f.OAuthTokenKey = k.OAuth.TokenKey
				}
				f.OAuthScopes = strings.Join(k.OAuth.Scopes, " ")
				if k.OAuth.ClientID != nil {
					f.OAuthClientID = *k.OAuth.ClientID
				}
				if k.OAuth.ClientSecretKey != nil {
					f.OAuthClientSecret = *k.OAuth.ClientSecretKey
				}
				if k.OAuth.AuthorizeURL != nil {
					f.OAuthAuthorizeURL = *k.OAuth.AuthorizeURL
				}
				if k.OAuth.TokenURL != nil {
					f.OAuthTokenURL = *k.OAuth.TokenURL
				}
				f.HasOAuthOverrides = f.OAuthTokenKey != "" ||
					f.OAuthScopes != "" ||
					f.OAuthClientID != "" ||
					f.OAuthClientSecret != "" ||
					f.OAuthAuthorizeURL != "" ||
					f.OAuthTokenURL != ""
			} else if k.Key != nil {
				f.AuthMode = "key"
				keyName := *k.Key
				foundSecret := false
				for _, sec := range f.Secrets {
					if sec.Name == keyName {
						foundSecret = true
						break
					}
				}
				if foundSecret {
					f.KeySelect = keyName
				} else {
					f.KeySelect = "__custom__"
					f.KeyCustom = keyName
				}
				if named, okNamed := k.Header.(catalog.KeyHeaderNamed); okNamed {
					f.HeaderMode = "custom"
					f.HeaderName = named.Name
				} else {
					f.HeaderMode = "bearer"
				}
			} else {
				f.AuthMode = "none"
			}
		case catalog.GatewayHub:
			f.Command = k.Command
			f.Args = strings.Join(k.Args, "\n")
			f.Network = k.Network
			envKeys := make([]string, 0, len(k.Env))
			for ek := range k.Env {
				envKeys = append(envKeys, ek)
			}
			sort.Strings(envKeys)
			envLines := make([]string, 0, len(envKeys))
			for _, ek := range envKeys {
				switch ev := k.Env[ek].(type) {
				case catalog.EnvPlain:
					envLines = append(envLines, ek+"="+ev.Value)
				case catalog.EnvSecret:
					envLines = append(envLines, fmt.Sprintf("%s={secret:%s}", ek, ev.KeyName))
				}
			}
			f.Env = strings.Join(envLines, "\n")
		}
		applyMCPHarnessesToForm(&f, foundGW.Harnesses)
		s.applyMCPMachinesToForm(&f, foundGW.Machines)
	}

	page := s.buildPage(r.Header, "/mcp", "Edit an MCP server", snap, "global", false)
	page.BackHref = "/mcp"
	page.Totals = "MCP server"
	s.renderPage(w, "mcp_form.html", webviews.MCPFormPage{
		Page:       page,
		F:          f,
		SendOnSave: page.Sync != nil && page.Sync.On(),
	})
}

func parseEnvLinesStrict(raw string) (map[string]string, string) {
	out := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, "Write each env line as NAME=value."
		}
		k = strings.TrimSpace(k)
		plain := len(k) > 0 && len(k) <= 128 &&
			((k[0] >= 'a' && k[0] <= 'z') || (k[0] >= 'A' && k[0] <= 'Z') || k[0] == '_')
		if plain {
			for i := 1; i < len(k); i++ {
				b := k[i]
				if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') && b != '_' {
					plain = false
					break
				}
			}
		}
		if !plain {
			return nil, "Write each env line as NAME=value, the name letters, digits and _ only."
		}
		out[k] = strings.TrimSpace(v)
	}
	return out, ""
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

func parseMCPFormHarnesses(form url.Values) (*catalog.HarnessFilter, map[kernel.HarnessKind]bool, string) {
	sel := make(map[kernel.HarnessKind]bool)
	var chosen []kernel.HarnessKind
	for _, k := range kernel.AllHarnesses() {
		if k == kernel.HarnessHerdr {
			continue
		}
		if form.Has("agent-" + k.ID()) {
			sel[k] = true
			chosen = append(chosen, k)
		}
	}
	switch strings.TrimSpace(form.Get("mode")) {
	case "only":
		if len(chosen) == 0 {
			return nil, sel, "Pick at least one agent, or choose Every agent."
		}
		hf := catalog.HarnessFilter{Value: catalog.HarnessFilterOnly{Harnesses: chosen}}
		return &hf, sel, ""
	case "except":
		if len(chosen) == 0 {
			return nil, sel, "Pick at least one agent, or choose Every agent."
		}
		hf := catalog.HarnessFilter{Value: catalog.HarnessFilterExcept{Harnesses: chosen}}
		return &hf, sel, ""
	default:
		return nil, sel, ""
	}
}

func parseMCPFormMachines(form url.Values) ([]string, map[string]struct{}, string) {
	if strings.TrimSpace(form.Get("machines_mode")) != "only" {
		return nil, nil, ""
	}
	byLower := make(map[string]string)
	pushRaw := func(raw string) string {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return ""
		}
		if secret.LooksLikeSecret(trimmed) {
			return secret.Refusal
		}
		low := strings.ToLower(trimmed)
		if _, exists := byLower[low]; !exists {
			byLower[low] = trimmed
		}
		return ""
	}
	for _, v := range form["machine"] {
		if errMsg := pushRaw(v); errMsg != "" {
			return nil, nil, errMsg
		}
	}
	for _, part := range strings.FieldsFunc(form.Get("machines_extra"), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if errMsg := pushRaw(part); errMsg != "" {
			return nil, nil, errMsg
		}
	}
	if len(byLower) == 0 {
		return nil, nil, "Pick at least one machine, or choose All machines."
	}
	keys := make([]string, 0, len(byLower))
	selSet := make(map[string]struct{}, len(byLower))
	for low := range byLower {
		keys = append(keys, low)
		selSet[low] = struct{}{}
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, low := range keys {
		out = append(out, byLower[low])
	}
	return out, selSet, ""
}

func parseOAuthScopes(raw string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func mcpServerExistsInText(text, name string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	parsed := store.ParseMCP(text)
	for _, srv := range parsed.Servers {
		if srv.Name.String() == name {
			return true
		}
	}
	for _, gw := range parsed.Gateway {
		if gw.Name.String() == name {
			return true
		}
	}
	return false
}

func renderOAuth2ServerTOML(in store.ServerInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[servers.%s]\n", in.Name)
	b.WriteString("kind = \"remote\"\n")
	if in.Description != "" {
		fmt.Fprintf(&b, "description = %s\n", strconv.Quote(in.Description))
	}
	fmt.Fprintf(&b, "url = %s\n", strconv.Quote(in.URL))
	if in.Auth.Key != "" {
		fmt.Fprintf(&b, "key = %s\n", strconv.Quote(in.Auth.Key))
	}
	b.WriteString("auth = \"oauth2\"\n")
	writeStrSlice := func(key string, items []string) {
		if len(items) == 0 {
			return
		}
		quoted := make([]string, len(items))
		for i, item := range items {
			quoted[i] = strconv.Quote(item)
		}
		fmt.Fprintf(&b, "%s = [%s]\n", key, strings.Join(quoted, ", "))
	}
	writeStrSlice("oauth_scopes", in.Auth.OAuthScopes)
	if in.Auth.OAuthClientID != "" {
		fmt.Fprintf(&b, "oauth_client_id = %s\n", strconv.Quote(in.Auth.OAuthClientID))
	}
	if in.Auth.OAuthClientSecret != "" {
		fmt.Fprintf(&b, "oauth_client_secret = %s\n", strconv.Quote(in.Auth.OAuthClientSecret))
	}
	if in.Auth.OAuthAuthorizeURL != "" {
		fmt.Fprintf(&b, "oauth_authorize_url = %s\n", strconv.Quote(in.Auth.OAuthAuthorizeURL))
	}
	if in.Auth.OAuthTokenURL != "" {
		fmt.Fprintf(&b, "oauth_token_url = %s\n", strconv.Quote(in.Auth.OAuthTokenURL))
	}
	writeStrSlice("tools", in.Tools)
	writeStrSlice("approve_tools", in.ApproveTools)
	if in.ApproveDestructive {
		b.WriteString("approve_destructive = true\n")
	}
	writeStrSlice("machines", in.Machines)
	if in.Harnesses != nil {
		switch fv := in.Harnesses.Value.(type) {
		case catalog.HarnessFilterOnly:
			ss := make([]string, len(fv.Harnesses))
			for i, h := range fv.Harnesses {
				ss[i] = h.ID()
			}
			writeStrSlice("harnesses", ss)
		case catalog.HarnessFilterExcept:
			ss := make([]string, len(fv.Harnesses))
			for i, h := range fv.Harnesses {
				ss[i] = strconv.Quote(h.ID())
			}
			fmt.Fprintf(&b, "harnesses = { except = [%s] }\n", strings.Join(ss, ", "))
		}
	}
	return b.String()
}

func validateMCPServerInput(in store.ServerInput) error {
	if !in.Auth.OAuth {
		return store.CheckMCPServer(in)
	}
	if _, err := kernel.NewSlug(in.Name); err != nil {
		return err
	}
	authMode := "oauth2"
	def := catalog.GatewayDef{
		Kind:               catalog.MCPKindRemote,
		Auth:               &authMode,
		OAuthScopes:        in.Auth.OAuthScopes,
		Tools:              in.Tools,
		ApproveTools:       in.ApproveTools,
		ApproveDestructive: in.ApproveDestructive,
		Machines:           in.Machines,
		Harnesses:          in.Harnesses,
	}
	if in.URL != "" {
		u := in.URL
		def.URL = &u
	}
	if in.Auth.Key != "" {
		k := in.Auth.Key
		def.Key = &k
	}
	if in.Auth.OAuthClientID != "" {
		v := in.Auth.OAuthClientID
		def.OAuthClientID = &v
	}
	if in.Auth.OAuthClientSecret != "" {
		v := in.Auth.OAuthClientSecret
		def.OAuthClientSecret = &v
	}
	if in.Auth.OAuthAuthorizeURL != "" {
		v := in.Auth.OAuthAuthorizeURL
		def.OAuthAuthorizeURL = &v
	}
	if in.Auth.OAuthTokenURL != "" {
		v := in.Auth.OAuthTokenURL
		def.OAuthTokenURL = &v
	}
	if in.Description != "" {
		d := in.Description
		def.Description = &d
	}
	_, err := catalog.NewGatewayServer(in.Name, def)
	return err
}

func applyMCPServerSave(current, oldName string, in store.ServerInput) (string, error) {
	if oldName != in.Name && mcpServerExistsInText(current, in.Name) {
		return "", fmt.Errorf("server named %s is already in Mixtape", in.Name)
	}
	baseText := current
	if oldName != "" && oldName != in.Name {
		removed, _, err := store.RemoveMCPServer(baseText, oldName)
		if err != nil {
			return "", err
		}
		baseText = removed
	}
	stripped, _, err := store.RemoveMCPServer(baseText, in.Name)
	if err != nil {
		return "", err
	}
	var updated string
	if in.Auth.OAuth {
		if err := validateMCPServerInput(in); err != nil {
			return "", err
		}
		block := renderOAuth2ServerTOML(in)
		if strings.TrimSpace(stripped) == "" {
			updated = "version = 1\n\n" + strings.TrimLeft(block, "\n")
		} else {
			updated = strings.TrimRight(stripped, "\n") + "\n\n" + strings.TrimLeft(block, "\n")
		}
	} else {
		var uErr error
		updated, uErr = store.UpsertMCPServer(stripped, in)
		if uErr != nil {
			return "", uErr
		}
	}
	parsed := store.ParseMCP(updated)
	if len(parsed.Unparsed) > 0 {
		return "", errors.New(parsed.Unparsed[0].Reason)
	}
	return updated, nil
}

const mcpSecretRefusalMsg = "This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the MCP page and name it as {secret:<name>} in a hub or remote server."

func isMCPSecretErr(err error) bool {
	if err == nil {
		return false
	}
	var mcpErr catalog.MCPError
	if errors.As(err, &mcpErr) && mcpErr.Kind == catalog.MCPErrSecret {
		return true
	}
	return err.Error() == secret.Refusal
}

func mcpFormHasSecret(form url.Values) bool {
	hasSecretText := func(v string) bool {
		v = strings.TrimSpace(v)
		if v == "" {
			return false
		}
		return secret.LooksLikeSecret(v) || hubapi.NoSecret("mcp.toml", v) != nil
	}
	for _, field := range []string{
		"name",
		"old",
		"description",
		"url",
		"key_select",
		"key_custom",
		"header_name",
		"oauth_token_key",
		"oauth_client_id",
		"oauth_client_secret",
		"oauth_authorize_url",
		"oauth_token_url",
		"machines_extra",
	} {
		if hasSecretText(form.Get(field)) {
			return true
		}
	}
	for _, m := range form["machine"] {
		if hasSecretText(m) {
			return true
		}
	}
	for _, part := range strings.FieldsFunc(form.Get("machines_extra"), func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	}) {
		if hasSecretText(part) {
			return true
		}
	}
	cmd := strings.TrimSpace(form.Get("command"))
	args := parseLineList(form.Get("args"))
	if hasSecretText(cmd) {
		return true
	}
	checkCmd := cmd
	if checkCmd == "" {
		checkCmd = "mcp"
	}
	if secret.InCommand(checkCmd, args) {
		return true
	}
	for _, a := range args {
		if hasSecretText(a) {
			return true
		}
	}
	for _, line := range strings.Split(form.Get("env"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			k = strings.TrimSpace(k)
			if secret.KeyLikeName(k) || secret.LooksLikeSecret(k) {
				return true
			}
			if ref, isRef := catalog.SecretRef(v); isRef {
				if secret.LooksLikeSecret(ref) {
					return true
				}
				continue
			}
			if secret.InEnv(k, v) || hasSecretText(v) {
				return true
			}
		} else if hasSecretText(line) {
			return true
		}
	}
	for _, field := range []string{"requires", "tools", "approve_tools"} {
		for _, item := range parseLineList(form.Get(field)) {
			if hasSecretText(item) {
				return true
			}
		}
	}
	for _, scope := range parseOAuthScopes(form.Get("oauth_scopes")) {
		if hasSecretText(scope) {
			return true
		}
	}
	return false
}

func (s *Server) handleMCPSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if mcpFormHasSecret(form) {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, mcpSecretRefusalMsg)
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	oldName := strings.TrimSpace(form.Get("old"))
	reqBase := strings.TrimSpace(form.Get("base"))
	rawKind := strings.TrimSpace(form.Get("kind"))
	if rawKind == "" {
		rawKind = "local"
	}
	netEnabled := true
	if form.Get("network_present") != "" {
		netEnabled = form.Get("network") != ""
	}
	renderFormErr := func(status int, msg string) {
		if wantsJSON(r.Header) {
			writeJSONError(w, status, msg)
			return
		}
		snap, sErr := s.state.Snapshot()
		if sErr != nil {
			snap = nil
		}
		title := "Add an MCP server"
		if oldName != "" {
			title = "Edit an MCP server"
		}
		frame := s.frameOrEmpty()
		page := s.buildFramePage(r.Header, "/mcp", title, frame)
		page.BackHref = "/mcp"
		page.Totals = "MCP server"
		sel := map[kernel.HarnessKind]bool{}
		for _, k := range kernel.AllHarnesses() {
			if k != kernel.HarnessHerdr && form.Has("agent-"+k.ID()) {
				sel[k] = true
			}
		}
		machSel := map[string]struct{}{}
		for _, m := range form["machine"] {
			if t := strings.TrimSpace(m); t != "" {
				machSel[strings.ToLower(t)] = struct{}{}
			}
		}
		mode := strings.TrimSpace(form.Get("mode"))
		if mode == "" {
			mode = "all"
		}
		machinesMode := strings.TrimSpace(form.Get("machines_mode"))
		if machinesMode == "" {
			machinesMode = "all"
		}
		authMode := strings.TrimSpace(form.Get("auth_mode"))
		if authMode == "" {
			authMode = "none"
		}
		headerMode := strings.TrimSpace(form.Get("header_mode"))
		if headerMode == "" {
			headerMode = "bearer"
		}
		approveDest := form.Get("approve_destructive") != ""
		s.renderPageStatus(w, status, "mcp_form.html", webviews.MCPFormPage{
			Page: page,
			F: webviews.MCPForm{
				Base:               reqBase,
				Old:                oldName,
				Name:               name,
				Kind:               rawKind,
				Description:        form.Get("description"),
				Command:            form.Get("command"),
				Args:               form.Get("args"),
				URL:                form.Get("url"),
				Env:                form.Get("env"),
				Requires:           form.Get("requires"),
				AuthMode:           authMode,
				Secrets:            s.mcpSecretChoices(snap),
				KeySelect:          form.Get("key_select"),
				KeyCustom:          form.Get("key_custom"),
				HeaderMode:         headerMode,
				HeaderName:         form.Get("header_name"),
				OAuthTokenKey:      form.Get("oauth_token_key"),
				OAuthScopes:        form.Get("oauth_scopes"),
				OAuthClientID:      form.Get("oauth_client_id"),
				OAuthClientSecret:  form.Get("oauth_client_secret"),
				OAuthAuthorizeURL:  form.Get("oauth_authorize_url"),
				OAuthTokenURL:      form.Get("oauth_token_url"),
				HasOAuthOverrides:  form.Get("oauth_token_key") != "" || form.Get("oauth_scopes") != "" || form.Get("oauth_client_id") != "" || form.Get("oauth_client_secret") != "" || form.Get("oauth_authorize_url") != "" || form.Get("oauth_token_url") != "",
				Network:            netEnabled,
				Tools:              form.Get("tools"),
				ApproveTools:       form.Get("approve_tools"),
				ApproveDestructive: approveDest,
				HasGatewayPolicy:   strings.TrimSpace(form.Get("tools")) != "" || strings.TrimSpace(form.Get("approve_tools")) != "" || approveDest,
				Mode:               mode,
				Agents:             s.mcpFormAgents(sel),
				MachinesMode:       machinesMode,
				Machines:           s.mcpMachineChoices(machSel),
				MachinesExtra:      form.Get("machines_extra"),
				Error:              msg,
			},
			SendOnSave: page.Sync != nil && page.Sync.On(),
		})
	}
	slug, err := kernel.NewSlug(name)
	if err != nil {
		renderFormErr(http.StatusBadRequest, "Server name must be a lowercase slug.")
		return
	}
	harnessFilter, _, hErrMsg := parseMCPFormHarnesses(form)
	if hErrMsg != "" {
		renderFormErr(http.StatusBadRequest, hErrMsg)
		return
	}
	machines, _, mErrMsg := parseMCPFormMachines(form)
	if mErrMsg != "" {
		if mErrMsg == secret.Refusal {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, mcpSecretRefusalMsg)
			return
		}
		renderFormErr(http.StatusBadRequest, mErrMsg)
		return
	}

	in := store.ServerInput{
		Name:        slug.String(),
		Description: strings.TrimSpace(form.Get("description")),
		Harnesses:   harnessFilter,
		Machines:    machines,
	}
	switch rawKind {
	case "local":
		cmd := strings.TrimSpace(form.Get("command"))
		if cmd == "" {
			renderFormErr(http.StatusBadRequest, "Give the command that starts the server.")
			return
		}
		envMap, eErrMsg := parseEnvLinesStrict(form.Get("env"))
		if eErrMsg != "" {
			renderFormErr(http.StatusBadRequest, eErrMsg)
			return
		}
		in.Kind = catalog.MCPKindLocal
		in.Command = cmd
		in.Args = parseLineList(form.Get("args"))
		in.Env = envMap
		in.Requires = parseLineList(form.Get("requires"))
	case "remote":
		rawURL := strings.TrimSpace(form.Get("url"))
		if rawURL == "" {
			renderFormErr(http.StatusBadRequest, "Give the HTTPS URL for this remote server.")
			return
		}
		in.Kind = catalog.MCPKindRemote
		in.URL = rawURL
		in.Tools = parseLineList(form.Get("tools"))
		in.ApproveTools = parseLineList(form.Get("approve_tools"))
		in.ApproveDestructive = form.Get("approve_destructive") != ""
		switch strings.TrimSpace(form.Get("auth_mode")) {
		case "key":
			selected := strings.TrimSpace(form.Get("key_select"))
			custom := strings.TrimSpace(form.Get("key_custom"))
			keyName := ""
			if selected != "" && selected != "__custom__" {
				keyName = selected
			} else if custom != "" {
				keyName = custom
			} else {
				renderFormErr(http.StatusBadRequest, "Pick a stored secret name or enter a new secret name, or choose None.")
				return
			}
			headerName := ""
			if strings.TrimSpace(form.Get("header_mode")) == "custom" {
				headerName = strings.TrimSpace(form.Get("header_name"))
				if headerName == "" {
					renderFormErr(http.StatusBadRequest, "Give the custom header name (for example X-Api-Key), or choose Authorization: Bearer.")
					return
				}
			}
			in.Auth = store.RemoteAuth{
				Key:    keyName,
				Header: headerName,
			}
		case "oauth2":
			in.Auth = store.RemoteAuth{
				OAuth:             true,
				Key:               strings.TrimSpace(form.Get("oauth_token_key")),
				OAuthScopes:       parseOAuthScopes(form.Get("oauth_scopes")),
				OAuthClientID:     strings.TrimSpace(form.Get("oauth_client_id")),
				OAuthClientSecret: strings.TrimSpace(form.Get("oauth_client_secret")),
				OAuthAuthorizeURL: strings.TrimSpace(form.Get("oauth_authorize_url")),
				OAuthTokenURL:     strings.TrimSpace(form.Get("oauth_token_url")),
			}
		default:
			in.Auth = store.RemoteAuth{}
		}
	case "hub":
		cmd := strings.TrimSpace(form.Get("command"))
		if cmd == "" {
			renderFormErr(http.StatusBadRequest, "Give the command that starts the server on the hub.")
			return
		}
		envMap, eErrMsg := parseEnvLinesStrict(form.Get("env"))
		if eErrMsg != "" {
			renderFormErr(http.StatusBadRequest, eErrMsg)
			return
		}
		netCopy := netEnabled
		in.Kind = catalog.MCPKindHub
		in.Command = cmd
		in.Args = parseLineList(form.Get("args"))
		in.Env = envMap
		in.Network = &netCopy
		in.Tools = parseLineList(form.Get("tools"))
		in.ApproveTools = parseLineList(form.Get("approve_tools"))
		in.ApproveDestructive = form.Get("approve_destructive") != ""
	default:
		renderFormErr(http.StatusBadRequest, "Choose Local, Remote, or Hub for the server type.")
		return
	}

	for _, v := range in.Env {
		if _, isRef := catalog.SecretRef(v); isRef {
			continue
		}
		if sErr := hubapi.NoSecret("mcp.toml", v); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, mcpSecretRefusalMsg)
			return
		}
	}
	if checkErr := validateMCPServerInput(in); checkErr != nil {
		if isMCPSecretErr(checkErr) {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, mcpSecretRefusalMsg)
			return
		}
		renderFormErr(http.StatusBadRequest, checkErr.Error())
		return
	}

	rel := catalog.MCPFile
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	curBase, _, baseErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, rel)
	if baseErr != nil {
		renderFormErr(http.StatusConflict, baseErr.Error())
		return
	}
	if reqBase != curBase {
		renderFormErr(http.StatusConflict, "mcp.toml changed since you opened this page. Reload and try again.")
		return
	}
	current, readErr := store.ReadMCPFile(s.state.Sources.Knowledge)
	ignoreErr(readErr)
	if _, uErr := applyMCPServerSave(current, oldName, in); uErr != nil {
		status := http.StatusConflict
		renderFormErr(status, uErr.Error())
		return
	}

	verb := "Add"
	if oldName != "" {
		verb = "Edit"
	}
	var conflictMsg string
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: fmt.Sprintf("%s the MCP server %s in Mixtape", verb, slug.String()),
	}}, func() error {
		nowBase, _, bErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, rel)
		if bErr != nil {
			conflictMsg = bErr.Error()
			return bErr
		}
		if reqBase != nowBase {
			conflictMsg = "mcp.toml changed since you opened this page. Reload and try again."
			return errors.New("mcp.toml changed since open")
		}
		nowText, rErr := store.ReadMCPFile(s.state.Sources.Knowledge)
		ignoreErr(rErr)
		updated, uErr := applyMCPServerSave(nowText, oldName, in)
		if uErr != nil {
			conflictMsg = uErr.Error()
			return uErr
		}
		return safefs.WriteAtomicPath(full, []byte(updated), 0o644)
	}); cErr != nil {
		if conflictMsg != "" {
			renderFormErr(http.StatusConflict, conflictMsg)
			return
		}
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/mcp#server-"+slug.String())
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

const mcpOAuthStateCookie = "mixtape_oauth_state"

func buildMCPToolRow(t gateway.ToolInfo, requiresApproval bool) webviews.MCPToolRow {
	sample := make(map[string]any)
	if schema, ok := t.InputSchema.(map[string]any); ok {
		if props, okProps := schema["properties"].(map[string]any); okProps {
			for k, rawProp := range props {
				var defVal any = ""
				if propObj, okObj := rawProp.(map[string]any); okObj {
					if typ, okTyp := propObj["type"].(string); okTyp {
						switch typ {
						case "integer", "number":
							defVal = 0
						case "boolean":
							defVal = false
						case "array":
							defVal = []any{}
						case "object":
							defVal = map[string]any{}
						default:
							defVal = ""
						}
					}
				}
				sample[k] = defVal
			}
		}
	}
	sampleJSON := "{}"
	if b, err := json.MarshalIndent(sample, "", "  "); err == nil {
		sampleJSON = string(b)
	}
	schemaPretty := ""
	if t.InputSchema != nil {
		if b, err := json.MarshalIndent(t.InputSchema, "", "  "); err == nil {
			schemaPretty = string(b)
		}
	}
	return webviews.MCPToolRow{
		Name:             t.Name,
		Description:      t.Description,
		EffectLabel:      t.Effect.Label(),
		RequiresApproval: requiresApproval,
		Params:           strings.Join(t.ParamNames(), ", "),
		SchemaPretty:     schemaPretty,
		SampleJSON:       sampleJSON,
	}
}

func (s *Server) renderMCPToolsPage(w http.ResponseWriter, r *http.Request, name, tryTool, tryInput, tryOutput, tryErr string) {
	if s.state.Gateway == nil {
		s.handleNotFound(w, r)
		return
	}
	sv, ok := s.state.Gateway.Servers()[name]
	if !ok || sv == nil {
		s.handleNotFound(w, r)
		return
	}
	kindLabel := "Remote"
	if sv.Kind == gateway.ServerKindHub {
		kindLabel = "Hub"
	}
	isOAuth := sv.IsOAuth()
	oauthConnected := false
	if isOAuth && sv.Remote != nil && sv.Remote.OAuth != nil && s.state.Gateway.Keystore() != nil {
		if names, lErr := s.state.Gateway.Keystore().List(); lErr == nil {
			oauthConnected = slices.Contains(names, sv.Remote.OAuth.TokenKey)
		}
	}
	var tools []webviews.MCPToolRow
	healthClass := "quiet"
	healthLabel := "Not checked"
	healthErr := ""
	checkedWhen := "Never checked"
	if s.state.Gateway.Catalog != nil {
		if cached, okCat := s.state.Gateway.Catalog.Snapshot(name); okCat {
			healthClass = mcpHealthClass(cached.Health.Status)
			healthLabel = cached.Health.Status.Label()
			healthErr = cached.Health.Error
			if cached.Health.CheckedAt > 0 {
				checkedWhen = formatRelTime(cached.Health.CheckedAt)
			}
			tools = make([]webviews.MCPToolRow, 0, len(cached.Tools))
			for _, t := range cached.Tools {
				reqApp := sv.RequiresApproval(t.Name, t.Effect.IsDestructive())
				tools = append(tools, buildMCPToolRow(t, reqApp))
			}
		}
	}
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/mcp", name+" tools", frame)
	page.BackHref = "/mcp"
	s.renderPage(w, "mcp_tools.html", webviews.MCPToolsPage{
		Page:           page,
		Server:         name,
		Kind:           kindLabel,
		HealthClass:    healthClass,
		HealthLabel:    healthLabel,
		CheckedWhen:    checkedWhen,
		HealthError:    healthErr,
		IsOAuth:        isOAuth,
		OAuthConnected: oauthConnected,
		TryTool:        tryTool,
		TryInput:       tryInput,
		TryOutput:      tryOutput,
		TryError:       tryErr,
		Tools:          tools,
	})
}

func (s *Server) handleMCPToolsPage(w http.ResponseWriter, r *http.Request) {
	s.renderMCPToolsPage(w, r, r.PathValue("name"), "", "{}", "", "")
}

func (s *Server) handleMCPProbe(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if s.state.Gateway == nil {
		s.handleNotFound(w, r)
		return
	}
	s.state.Gateway.ProbeServer(r.Context(), name)
	if form.Get("back") == "mcp" {
		http.Redirect(w, r, "/mcp#server-"+url.PathEscape(name), http.StatusSeeOther) // #nosec G710 -- path-only redirect with path-escaped server name
		return
	}
	http.Redirect(w, r, "/mcp/"+url.PathEscape(name)+"/tools", http.StatusSeeOther) // #nosec G710 -- path-only redirect with path-escaped server name
}

func (s *Server) handleMCPTryTool(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Gateway == nil {
		s.handleNotFound(w, r)
		return
	}
	name := r.PathValue("name")
	toolName := strings.TrimSpace(form.Get("tool"))
	rawInput := form.Get("arguments")
	if strings.TrimSpace(rawInput) == "" {
		rawInput = "{}"
	}
	var parsed any
	var args map[string]any
	if err := json.Unmarshal([]byte(rawInput), &parsed); err != nil {
		s.renderMCPToolsPage(w, r, name, toolName, rawInput, "", `Arguments must be a JSON object (for example, {"query": "test"}).`)
		return
	}
	args, isObj := parsed.(map[string]any)
	if !isObj || args == nil {
		s.renderMCPToolsPage(w, r, name, toolName, rawInput, "", `Arguments must be a JSON object (for example, {"query": "test"}).`)
		return
	}
	tryOut := ""
	tryErr := ""
	res, callErr := s.state.Gateway.InvokeToolAsOwner(r.Context(), name, toolName, args, s.state.Writer.Origin)
	if callErr != nil {
		tryErr = callErr.Error()
	} else if pretty, pErr := json.MarshalIndent(res, "", "  "); pErr == nil {
		tryOut = string(pretty)
	}
	s.renderMCPToolsPage(w, r, name, toolName, rawInput, tryOut, tryErr)
}

func (s *Server) handleMCPOAuthStart(w http.ResponseWriter, r *http.Request) {
	webauth.MarkNoCompress(w)
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	if s.state.Gateway == nil || s.state.Gateway.OAuth == nil || s.state.Gateway.Keystore() == nil {
		s.handleNotFound(w, r)
		return
	}
	name := r.PathValue("name")
	sv, ok := s.state.Gateway.Servers()[name]
	if !ok || sv == nil {
		s.handleNotFound(w, r)
		return
	}
	if sv.Kind != gateway.ServerKindRemote || sv.Remote == nil || sv.Remote.OAuth == nil {
		writePlain(w, http.StatusBadRequest, "This server isn't configured with auth = \"oauth2\".\n")
		return
	}
	spec := sv.Remote.OAuth
	discovered, dErr := gateway.DiscoverOAuth(r.Context(), s.state.Gateway.HTTPClient(), sv.Remote.URL, spec)
	if dErr != nil {
		writePlain(w, http.StatusBadRequest, dErr.Error()+"\n")
		return
	}
	callbackPath := "/mcp/" + url.PathEscape(name) + "/oauth/callback"
	origin := strings.TrimRight(s.state.Gateway.HubOrigin(), "/")
	if origin == "" {
		origin = strings.TrimRight(s.state.Writer.Origin, "/")
	}
	redirectURI := origin + callbackPath
	clientID := spec.ClientID
	if clientID == "" {
		if discovered.RegistrationURL != "" {
			regID, regErr := gateway.RegisterDynamicClient(r.Context(), s.state.Gateway.HTTPClient(), discovered.RegistrationURL, redirectURI)
			if regErr != nil {
				writePlain(w, http.StatusBadRequest, regErr.Error()+"\n")
				return
			}
			clientID = regID
		} else {
			writePlain(w, http.StatusBadRequest, "Server does not advertise dynamic client registration; open Edit on this server to set its OAuth Client ID.\n")
			return
		}
	}
	verifier, challenge, pErr := gateway.PKCEPair()
	if pErr != nil {
		writePlain(w, http.StatusInternalServerError, "Could not start OAuth sign-in.\n")
		return
	}
	state := gateway.NewOAuthState()
	authURL := gateway.BuildAuthorizeURL(discovered.AuthorizeURL, clientID, redirectURI, state, challenge, discovered.Scopes)
	s.state.Gateway.OAuth.SavePending(gateway.PendingOAuth{
		State:           state,
		Server:          name,
		TokenKey:        spec.TokenKey,
		Verifier:        verifier,
		TokenURL:        discovered.TokenURL,
		ClientID:        clientID,
		ClientSecretKey: spec.ClientSecretKey,
		RedirectURI:     redirectURI,
		ExpiresAt:       nowUnix() + gateway.OAuthStateTTLSecs,
	})
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure is true on all non-loopback origins; HttpOnly and SameSite=Lax are always set
		Name:     mcpOAuthStateCookie,
		Value:    state,
		Path:     callbackPath,
		MaxAge:   int(gateway.OAuthStateTTLSecs),
		HttpOnly: true,
		Secure:   !webauth.IsLocalHTTPOrigin(s.state.Writer.Origin),
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, authURL, http.StatusSeeOther) // #nosec G710 -- authURL validated by gateway.DiscoverOAuth / CheckedURL
}

func (s *Server) handleMCPOAuthCallback(w http.ResponseWriter, r *http.Request) {
	webauth.MarkNoCompress(w)
	if s.state.Writer == nil || s.state.Gateway == nil || s.state.Gateway.OAuth == nil || s.state.Gateway.Keystore() == nil {
		s.handleNotFound(w, r)
		return
	}
	name := r.PathValue("name")
	toolsPath := "/mcp/" + url.PathEscape(name) + "/tools"
	if _, ok := s.state.Writer.Auth.Session(r.Header); !ok {
		http.Redirect(w, r, webauth.SignInHref(toolsPath), http.StatusSeeOther) // #nosec G710 -- validated relative signin path
		return
	}
	callbackPath := "/mcp/" + url.PathEscape(name) + "/oauth/callback"
	clearStateCookie := func() {
		http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure is true on all non-loopback origins; HttpOnly and SameSite=Lax are always set
			Name:     mcpOAuthStateCookie,
			Value:    "",
			Path:     callbackPath,
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   !webauth.IsLocalHTTPOrigin(s.state.Writer.Origin),
			SameSite: http.SameSiteLaxMode,
		})
	}
	q := r.URL.Query()
	if errParam := strings.TrimSpace(q.Get("error")); errParam != "" {
		clearStateCookie()
		writePlain(w, http.StatusBadRequest, fmt.Sprintf("OAuth sign-in was cancelled or refused (%s).\n", errParam))
		return
	}
	code := strings.TrimSpace(q.Get("code"))
	state := strings.TrimSpace(q.Get("state"))
	if code == "" || state == "" {
		clearStateCookie()
		writePlain(w, http.StatusBadRequest, "OAuth callback is missing code or state.\n")
		return
	}
	stateCookie, cErr := r.Cookie(mcpOAuthStateCookie)
	clearStateCookie()
	if cErr != nil || !webauth.SameSecret(stateCookie.Value, state) {
		writePlain(w, http.StatusBadRequest, "OAuth state cookie is missing or doesn't match. Start again.\n")
		return
	}
	pending, found := s.state.Gateway.OAuth.TakePending(state)
	if !found {
		writePlain(w, http.StatusBadRequest, "OAuth state expired or was already used. Start again.\n")
		return
	}
	defer func() {
		if pending.Verifier != nil {
			pending.Verifier.Zero()
		}
	}()
	if pending.Server != name {
		writePlain(w, http.StatusBadRequest, "OAuth state doesn't match this server.\n")
		return
	}
	bundle, exErr := gateway.ExchangeCode(r.Context(), s.state.Gateway.HTTPClient(), s.state.Gateway.Keystore(), pending, code)
	if exErr != nil {
		writePlain(w, http.StatusBadRequest, exErr.Error()+"\n")
		return
	}
	if saveErr := gateway.SaveTokenBundle(s.state.Gateway.Keystore(), pending.TokenKey, bundle); saveErr != nil {
		writePlain(w, http.StatusBadRequest, saveErr.Error()+"\n")
		return
	}
	s.state.UIEvents.Bump()
	s.state.Gateway.ProbeServer(r.Context(), name)
	http.Redirect(w, r, toolsPath, http.StatusSeeOther) // #nosec G710 -- path-only redirect with path-escaped server name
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
