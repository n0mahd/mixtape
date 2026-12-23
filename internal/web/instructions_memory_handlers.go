package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

// ---------------------------------------------------------------- Instructions

func (s *Server) resolveInstructionPath(scopeStr, file string) (string, string, catalog.RepoKind, bool) {
	if strings.Contains(file, "/") || strings.Contains(file, "\\") || strings.Contains(file, "..") || file == "" || strings.HasPrefix(file, ".") {
		return "", "", nil, false
	}
	low := strings.ToLower(file)
	if !strings.HasSuffix(low, ".md") && !strings.HasSuffix(low, ".mdc") {
		return "", "", nil, false
	}
	if scopeStr == "global" {
		return s.state.Sources.Knowledge, file, catalog.RepoKnowledge{}, true
	}
	slug, err := kernel.NewSlug(strings.TrimPrefix(scopeStr, "project:"))
	if err != nil {
		return "", "", nil, false
	}
	for _, p := range s.state.Sources.Projects {
		if p.Name == slug {
			return p.Root, file, catalog.RepoProject{Slug: slug}, true
		}
	}
	return "", "", nil, false
}

func scopeURLKey(sc kernel.Scope) string {
	return webviews.ScopeURLKey(sc)
}

func humanDecimalBytes(n uint64) string {
	return webviews.HumanDecimalBytes(n)
}

func instructionDOM(scopeKey, fileName string) string {
	return webviews.InstructionDOM(scopeKey, fileName)
}

const (
	instrSizeWarnBytes      = 16 * 1024
	instrCodexApproachBytes = 24 * 1024
	instrCodexCapBytes      = 32 * 1024
)

type instructionSizeReadout struct {
	label   string
	title   string
	summary string
	hint    string
	warn    bool
}

func formatInstructionBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		tenths := (n*10 + 512) / 1024
		if tenths >= 1000 {
			return fmt.Sprintf("%d KB", (tenths+5)/10)
		}
		return fmt.Sprintf("%d.%d KB", tenths/10, tenths%10)
	}
	tenths := (n*10 + 512*1024) / (1024 * 1024)
	return fmt.Sprintf("%d.%d MB", tenths/10, tenths%10)
}

func formatExactBytes(n int) string {
	digits := strconv.Itoa(n)
	var b strings.Builder
	b.Grow(len(digits) + len(digits)/3)
	for i := 0; i < len(digits); i++ {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(digits[i])
	}
	return b.String()
}

func countTextLines(text string) int {
	if text == "" {
		return 0
	}
	n := strings.Count(text, "\n")
	if !strings.HasSuffix(text, "\n") {
		n++
	}
	return n
}

func computeInstructionSizeReadout(text string) instructionSizeReadout {
	sizeBytes := len(text)
	lines := countTextLines(text)
	label := formatInstructionBytes(sizeBytes)
	exact := formatExactBytes(sizeBytes)
	lineWord := "lines"
	if lines == 1 {
		lineWord = "line"
	}
	var hint string
	switch {
	case sizeBytes >= instrCodexCapBytes:
		hint = "Exceeds Codex's 32 KB default cap — consider pruning"
	case sizeBytes >= instrCodexApproachBytes:
		hint = "Approaching Codex's 32 KB limit — consider pruning"
	case sizeBytes >= instrSizeWarnBytes:
		hint = "Large instruction file — consider pruning"
	}
	title := fmt.Sprintf("%s bytes · %d %s", exact, lines, lineWord)
	if hint != "" {
		title += " — " + hint
	}
	summary := fmt.Sprintf("%s · %d %s", label, lines, lineWord)
	if sizeBytes >= 1024 {
		summary = fmt.Sprintf("%s · %s bytes · %d %s", label, exact, lines, lineWord)
	}
	return instructionSizeReadout{
		label:   label,
		title:   title,
		summary: summary,
		hint:    hint,
		warn:    sizeBytes >= instrSizeWarnBytes,
	}
}

func instructionBridgeHint(file string, k kernel.HarnessKind, hasRealAgentsMD, hasClaudeMD bool) string {
	bridge, ok := catalog.BridgeForProjectInstruction(file, k)
	if !ok {
		return ""
	}
	switch b := bridge.(type) {
	case catalog.BridgeSymlink:
		if b.LinkName == "AGENTS.md" && hasRealAgentsMD {
			return ""
		}
		return fmt.Sprintf("Local git-excluded %s → %s", b.LinkName, b.Target)
	case catalog.BridgeClaudeImport:
		if b.FileName == "CLAUDE.md" && hasClaudeMD {
			return ""
		}
		return fmt.Sprintf("Local git-excluded %s (@%s)", b.FileName, b.ImportTarget)
	default:
		return ""
	}
}

func (s *Server) buildInstructionPlace(snap *hubapi.Snapshot, scopeStr, file, back string) (webviews.InstructionPlace, []webviews.AgentMark) {
	dom := instructionDOM(scopeStr, file)
	action := fmt.Sprintf("/instructions/%s/%s/agents", scopeStr, file)
	hvByKind := make(map[kernel.HarnessKind]catalog.HarnessView, len(snap.Harnesses))
	for _, hv := range snap.Harnesses {
		hvByKind[hv.Kind] = hv
	}
	var switches []webviews.InstructionSwitch
	var uninstalled []webviews.InstructionReader
	var marks []webviews.AgentMark
	eligibleGlobal := 0
	for _, k := range kernel.AllHarnesses() {
		if k.IsHost() {
			continue
		}
		hv, ok := hvByKind[k]
		if !ok || !hv.Present {
			uninstalled = append(uninstalled, webviews.InstructionReader{
				Icon:  webviews.AgentMarkSVG(k),
				Name:  webviews.ShortHarnessName(k),
				State: "not set up here",
				Class: "muted",
			})
			continue
		}
		if scopeStr == "global" {
			var readers *harness.Readers
			if hk, kErr := harness.ParseKind(k.ID()); kErr == nil {
				readers = harness.ReadersOf(hk)
			}
			if readers == nil || readers.Home == nil {
				switches = append(switches, webviews.InstructionSwitch{
					ID:       k.ID(),
					Name:     webviews.ShortHarnessName(k),
					Icon:     webviews.AgentMarkSVG(k),
					On:       false,
					NextMode: "on",
					Locked:   fmt.Sprintf("%s has no global instructions file (uses editor settings).", webviews.ShortHarnessName(k)),
					State:    "has no global instructions file (uses editor settings)",
					Class:    "muted",
				})
				continue
			}
			eligibleGlobal++
			optedOut := snap.Catalog.Placements.Instructions.InstructionGlobalOff(k)
			if optedOut {
				switches = append(switches, webviews.InstructionSwitch{
					ID:       k.ID(),
					Name:     webviews.ShortHarnessName(k),
					Icon:     webviews.AgentMarkSVG(k),
					On:       false,
					NextMode: "on",
					State:    "off (opted out of Global)",
					Class:    "muted",
				})
				continue
			}
			shown := ""
			var state string
			cls := "warn"
			reads := false
			if len(hv.Instructions) > 0 {
				iv := hv.Instructions[0]
				shown = s.shortenHome(iv.Path)
				switch iv.Link {
				case catalog.InstructionLinked:
					state = fmt.Sprintf("reads it through %s, a link to it", shown)
					cls = "ok"
					reads = true
				case catalog.InstructionImports:
					state = fmt.Sprintf("reads it through %s's import", shown)
					cls = "ok"
					reads = true
				case catalog.InstructionSeparate:
					state = fmt.Sprintf("uses its own %s", shown)
				case catalog.InstructionMissing:
					state = fmt.Sprintf("no %s yet; mxtp links it", shown)
				default:
					state = fmt.Sprintf("no %s yet; mxtp links it", shown)
				}
			} else if len(readers.Home.Files) > 0 {
				shown = "~/" + readers.Home.Files[0]
				state = fmt.Sprintf("no %s yet; mxtp links it", shown)
			}
			if reads {
				marks = append(marks, webviews.AgentMark{
					Icon:  webviews.AgentMarkSVG(k),
					Label: webviews.ShortHarnessName(k),
				})
			}
			switches = append(switches, webviews.InstructionSwitch{
				ID:       k.ID(),
				Name:     webviews.ShortHarnessName(k),
				Icon:     webviews.AgentMarkSVG(k),
				On:       true,
				NextMode: "off",
				State:    state,
				Class:    cls,
			})
		} else {
			// Project scope instruction file
			projRoot := s.projectRootBySlug(scopeStr)
			hasClaudeMD := false
			hasRealAgentsMD := false
			agentsIsBridge := false
			if projRoot != "" {
				if fi, stErr := os.Lstat(filepath.Join(projRoot, "CLAUDE.md")); stErr == nil && fi.Mode().IsRegular() {
					hasClaudeMD = true
				}
				if fi, stErr := os.Lstat(filepath.Join(projRoot, "AGENTS.md")); stErr == nil {
					if fi.Mode()&os.ModeSymlink != 0 {
						if target, rlErr := os.Readlink(filepath.Join(projRoot, "AGENTS.md")); rlErr == nil && target == "CLAUDE.md" {
							agentsIsBridge = true
						}
					} else if fi.Mode().IsRegular() {
						hasRealAgentsMD = true
					}
				}
			}
			rule, _ := snap.Catalog.Placements.Instructions.ProjectInstructionRule(scopeStr, file)
			isOff := rule != nil && slices.Contains(rule.Off, k)
			isBridged := (rule != nil && slices.Contains(rule.Bridge, k)) || (file == "CLAUDE.md" && agentsIsBridge)

			claudePref := catalog.ClaudeAgentsMdWhenNoClaudeMd
			if snap.Catalog.Placements.Instructions.ClaudeReadsAgentsMd != nil {
				claudePref = *snap.Catalog.Placements.Instructions.ClaudeReadsAgentsMd
			}
			bridgeHint := instructionBridgeHint(file, k, hasRealAgentsMD, hasClaudeMD)

			switch file {
			case "CLAUDE.md":
				if k == kernel.HarnessClaudeCode {
					marks = append(marks, webviews.AgentMark{Icon: webviews.AgentMarkSVG(k), Label: webviews.ShortHarnessName(k)})
					switches = append(switches, webviews.InstructionSwitch{
						ID:       k.ID(),
						Name:     webviews.ShortHarnessName(k),
						Icon:     webviews.AgentMarkSVG(k),
						On:       true,
						NextMode: "off",
						Locked:   "Claude Code always reads CLAUDE.md directly.",
						State:    "reads it directly",
						Class:    "ok",
					})
				} else if isBridged {
					marks = append(marks, webviews.AgentMark{Icon: webviews.AgentMarkSVG(k), Label: webviews.ShortHarnessName(k)})
					switches = append(switches, webviews.InstructionSwitch{
						ID:       k.ID(),
						Name:     webviews.ShortHarnessName(k),
						Icon:     webviews.AgentMarkSVG(k),
						On:       true,
						NextMode: "off",
						State:    "reads via Mixtape's local git-excluded AGENTS.md bridge",
						Class:    "ok",
					})
				} else if isOff {
					switches = append(switches, webviews.InstructionSwitch{
						ID:         k.ID(),
						Name:       webviews.ShortHarnessName(k),
						Icon:       webviews.AgentMarkSVG(k),
						On:         false,
						NextMode:   "on",
						State:      "off (ignored)",
						Class:      "muted",
						BridgeHint: bridgeHint,
					})
				} else {
					switches = append(switches, webviews.InstructionSwitch{
						ID:         k.ID(),
						Name:       webviews.ShortHarnessName(k),
						Icon:       webviews.AgentMarkSVG(k),
						On:         false,
						NextMode:   "on",
						CanSilence: true,
						State:      "doesn't read CLAUDE.md",
						Class:      "warn",
						BridgeHint: bridgeHint,
					})
				}
			case "AGENTS.md":
				if k == kernel.HarnessClaudeCode {
					reads := claudePref == catalog.ClaudeAgentsMdAlongside || (claudePref == catalog.ClaudeAgentsMdWhenNoClaudeMd && !hasClaudeMD)
					if reads {
						marks = append(marks, webviews.AgentMark{Icon: webviews.AgentMarkSVG(k), Label: webviews.ShortHarnessName(k)})
						switches = append(switches, webviews.InstructionSwitch{
							ID:       k.ID(),
							Name:     webviews.ShortHarnessName(k),
							Icon:     webviews.AgentMarkSVG(k),
							On:       true,
							NextMode: "off",
							State:    "reads it via Claude Code setting",
							Class:    "ok",
						})
					} else if isOff {
						switches = append(switches, webviews.InstructionSwitch{
							ID:         k.ID(),
							Name:       webviews.ShortHarnessName(k),
							Icon:       webviews.AgentMarkSVG(k),
							On:         false,
							NextMode:   "on",
							State:      "off (ignored)",
							Class:      "muted",
							BridgeHint: bridgeHint,
						})
					} else {
						switches = append(switches, webviews.InstructionSwitch{
							ID:         k.ID(),
							Name:       webviews.ShortHarnessName(k),
							Icon:       webviews.AgentMarkSVG(k),
							On:         false,
							NextMode:   "on",
							CanSilence: true,
							State:      "doesn't read AGENTS.md",
							Class:      "warn",
							BridgeHint: bridgeHint,
						})
					}
				} else {
					marks = append(marks, webviews.AgentMark{Icon: webviews.AgentMarkSVG(k), Label: webviews.ShortHarnessName(k)})
					switches = append(switches, webviews.InstructionSwitch{
						ID:       k.ID(),
						Name:     webviews.ShortHarnessName(k),
						Icon:     webviews.AgentMarkSVG(k),
						On:       true,
						NextMode: "off",
						Locked:   fmt.Sprintf("%s always reads AGENTS.md directly.", webviews.ShortHarnessName(k)),
						State:    "reads it directly",
						Class:    "ok",
					})
				}
			default:
				if k == kernel.HarnessClaudeCode {
					marks = append(marks, webviews.AgentMark{Icon: webviews.AgentMarkSVG(k), Label: webviews.ShortHarnessName(k)})
					switches = append(switches, webviews.InstructionSwitch{
						ID:       k.ID(),
						Name:     webviews.ShortHarnessName(k),
						Icon:     webviews.AgentMarkSVG(k),
						On:       true,
						NextMode: "off",
						Locked:   "Claude Code reads CLAUDE.local.md directly.",
						State:    "reads it directly",
						Class:    "ok",
					})
				} else if bridgeHint != "" {
					switches = append(switches, webviews.InstructionSwitch{
						ID:         k.ID(),
						Name:       webviews.ShortHarnessName(k),
						Icon:       webviews.AgentMarkSVG(k),
						On:         isBridged,
						NextMode:   map[bool]string{true: "off", false: "on"}[isBridged],
						CanSilence: !isBridged && !isOff,
						State:      map[bool]string{true: "reads via Mixtape bridge", false: "doesn't read " + file}[isBridged],
						Class:      map[bool]string{true: "ok", false: "warn"}[isBridged],
						BridgeHint: map[bool]string{true: "", false: bridgeHint}[isBridged],
					})
				}
			}
		}
	}
	if scopeStr == "global" && eligibleGlobal > 0 && len(marks) == eligibleGlobal {
		marks = []webviews.AgentMark{{
			Icon:  webviews.IconAllAgents,
			Label: "Every agent has it",
		}}
	}
	return webviews.InstructionPlace{
		DOM:         dom,
		Action:      action,
		Back:        back,
		FileName:    file,
		Signin:      webauth.SignInHref(back),
		Switches:    switches,
		Uninstalled: uninstalled,
	}, marks
}

func (s *Server) projectRootBySlug(slug string) string {
	for _, p := range s.state.Sources.Projects {
		if p.Name.String() == slug {
			return p.Root
		}
	}
	return ""
}

func instructionUnreadFlag(place webviews.InstructionPlace) string {
	var unread []string
	for _, sw := range place.Switches {
		if !sw.On && sw.Class == "warn" {
			unread = append(unread, sw.Name)
		}
	}
	if len(unread) == 0 {
		return ""
	}
	return "Not read by " + strings.Join(unread, ", ")
}

func buildClaudeOption(snap *hubapi.Snapshot, num, back string) *webviews.ClaudeOption {
	cur := catalog.ClaudeAgentsMdWhenNoClaudeMd
	if snap.Catalog.Placements.Instructions.ClaudeReadsAgentsMd != nil {
		cur = *snap.Catalog.Placements.Instructions.ClaudeReadsAgentsMd
	}
	return &webviews.ClaudeOption{
		Num:  num,
		Back: back,
		Choices: []webviews.Choice{
			{Value: "when-no-claude-md", Label: "When there's no CLAUDE.md", Checked: cur == catalog.ClaudeAgentsMdWhenNoClaudeMd},
			{Value: "alongside", Label: "Alongside CLAUDE.md", Checked: cur == catalog.ClaudeAgentsMdAlongside},
			{Value: "never", Label: "Never", Checked: cur == catalog.ClaudeAgentsMdNever},
		},
		EffectiveAlongside: cur == catalog.ClaudeAgentsMdAlongside,
	}
}

func isLocalBridgeAgentsMD(projRoot, fileName string) bool {
	if fileName != "AGENTS.md" || projRoot == "" {
		return false
	}
	fi, err := os.Lstat(filepath.Join(projRoot, "AGENTS.md"))
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	target, err := os.Readlink(filepath.Join(projRoot, "AGENTS.md"))
	return err == nil && target == "CLAUDE.md"
}

func (s *Server) handleInstructionsPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/instructions", "", s.handleInstructionsPageInner)
}

func (s *Server) handleInstructionsPageInner(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	scope := r.URL.Query().Get("scope")
	page := s.buildPageForRequest(r, "/instructions", "Instructions", snap, scope, true)
	activeScope := page.Scope

	if agentSlug, ok := webviews.ParseAgentScope(activeScope); ok {
		if ws, found := webviews.FindWorkspaceBySlug(snap.Catalog.Workspaces, agentSlug); found {
			agentFiles := webviews.WorkspaceInstructionFiles(ws)
			previews := make([]webviews.AgentFilePreview, 0, len(agentFiles))
			for _, f := range agentFiles {
				diskRaw, rErr := webviews.ReadAgentWorkspaceMarkdown(s.state.Sources.Knowledge, agentSlug, f.RelPath)
				if rErr != nil {
					continue
				}
				href := webviews.AgentFileHref(string(agentSlug), f.RelPath)
				previews = append(previews, webviews.AgentFilePreview{
					RelPath:   f.RelPath,
					Name:      f.Name,
					KindLabel: webviews.AgentFileKindLabel(f),
					SizeLabel: humanDecimalBytes(uint64(len(diskRaw))), // #nosec G115 -- non-negative string length
					BodyHTML:  webviews.RenderMarkdown(diskRaw, nil),
					Risk:      webviews.RiskOf(f.Flags),
					Href:      href,
					Path:      s.shortenHome(f.Path),
				})
			}
			stPtr := s.loadAgentState(agentSlug)
			badge, _, _ := webviews.AgentSyncBadgeOf(stPtr, len(webviews.WorkspaceAllFiles(ws)), formatRelTime)
			page.Totals = webviews.Plural(len(previews), "file", "files")
			s.renderPageForRequest(w, r, "instructions.html", page, webviews.InstructionsPage{
				Page: page,
				V: webviews.InstructionsList{
					AgentScope: &webviews.AgentScopeView{
						Slug:        string(agentSlug),
						DisplayName: ws.Config.EffectiveDisplayName(),
						Provider:    ws.Config.Provider.DisplayName(),
						ModeLabel:   "Synced backup (read-only)",
						Sync:        badge,
						DetailHref:  "/agents/" + string(agentSlug),
						Icon:        webviews.AgentProviderIcon(ws.Config.Provider),
						Files:       previews,
					},
				},
			})
			return
		}
	}

	var globalRows []webviews.InstructionRow
	projMap := make(map[string][]webviews.InstructionRow)
	shownCount := 0
	for _, inst := range snap.Catalog.Instructions {
		inScope := activeScope == "all" ||
			inst.Scope.IsGlobal() ||
			(activeScope != "global" && inst.Scope.Project.String() == activeScope)
		if !inScope {
			continue
		}
		sKey := scopeURLKey(inst.Scope)
		if !inst.Scope.IsGlobal() && isLocalBridgeAgentsMD(s.projectRootBySlug(sKey), inst.FileName) {
			continue
		}
		shownCount++
		href := fmt.Sprintf("/instructions/%s/%s", sKey, inst.FileName)
		ackKey := (hubapi.AckTarget{Kind: hubapi.AckKindInstruction, Scope: inst.Scope, FileName: inst.FileName}).Key()
		risk := webviews.RiskForItem(inst.Flags, ackKey, href, snap.DismissedFlags)
		sr := computeInstructionSizeReadout(string(inst.Body.Raw()))
		backURL := "/instructions"
		if activeScope != "global" {
			backURL = "/instructions?scope=" + url.QueryEscape(activeScope)
		}
		place, marks := s.buildInstructionPlace(snap, sKey, inst.FileName, backURL)
		rowFlag := risk.Summary
		if rowFlag == "" && !inst.Scope.IsGlobal() {
			rowFlag = instructionUnreadFlag(place)
		}
		row := webviews.InstructionRow{
			DOM:        instructionDOM(sKey, inst.FileName),
			Name:       inst.FileName,
			ScopeLabel: sKey,
			Href:       href,
			Editable:   true,
			Flag:       rowFlag,
			Risk:       risk,
			SizeLabel:  sr.label,
			SizeTitle:  sr.title,
			SizeWarn:   sr.warn,
			Marks:      marks,
			Place:      place,
		}
		if inst.Scope.IsGlobal() {
			globalRows = append(globalRows, row)
		} else {
			projMap[inst.Scope.Project.String()] = append(projMap[inst.Scope.Project.String()], row)
		}
	}
	page.Totals = webviews.Plural(shownCount, "file", "files")

	var sections []webviews.InstructionSection
	secIdx := 0
	nextSec := func() string {
		secIdx++
		return romanNum(secIdx)
	}
	switch activeScope {
	case "global":
		sections = append(sections, webviews.InstructionSection{
			Num:   nextSec(),
			Title: "Global",
			Empty: "No global instruction files yet.",
			Rows:  globalRows,
		})
	case "all":
		sections = append(sections, webviews.InstructionSection{
			Num:   nextSec(),
			Title: "Global",
			Empty: "No global instruction files yet.",
			Rows:  globalRows,
		})
		for pname, rows := range projMap {
			sections = append(sections, webviews.InstructionSection{
				Num:   nextSec(),
				Title: pname,
				Rows:  rows,
			})
		}
	default:
		var projActions []webviews.ActionLink
		if page.SignedIn {
			projRoot := s.projectRootBySlug(activeScope)
			if projRoot != "" {
				if _, stErr := os.Lstat(filepath.Join(projRoot, "CLAUDE.local.md")); stErr != nil {
					projActions = append(projActions, webviews.ActionLink{
						Label: "New CLAUDE.local.md",
						Href:  fmt.Sprintf("/instructions/%s/CLAUDE.local.md/create", activeScope),
					})
				}
			}
		}
		var globalActions []webviews.ActionLink
		if page.SignedIn && len(globalRows) > 0 {
			globalActions = append(globalActions, webviews.ActionLink{
				Label: "Copy to this project",
				Href:  fmt.Sprintf("/instructions/%s/AGENTS.md/from-global", activeScope),
			})
		}
		sections = append(sections, webviews.InstructionSection{
			Num:     nextSec(),
			Title:   "This project",
			Empty:   "No instruction files in this project yet.",
			Rows:    projMap[activeScope],
			Actions: projActions,
		})
		sections = append(sections, webviews.InstructionSection{
			Num:     nextSec(),
			Title:   "Global",
			Empty:   "No global instruction files yet.",
			Rows:    globalRows,
			Actions: globalActions,
		})
	}

	var ownRows []webviews.OwnRow
	for _, oi := range snap.Outside.Instructions {
		ownRows = append(ownRows, webviews.OwnRow{
			Agent: webviews.ShortHarnessName(oi.Kind),
			Shown: s.shortenHome(oi.Path),
			Icon:  webviews.Icon(oi.Kind),
			Href:  fmt.Sprintf("/instructions/global/%s/use-global", oi.Kind.ID()),
		})
	}
	remoteOwn, remoteKept := s.remoteOwnInstructionRows(snap)
	ownNum := ""
	if len(ownRows) > 0 || len(remoteOwn) > 0 || remoteKept > 0 {
		ownNum = nextSec()
	}
	importable := len(ownRows)
	for _, rr := range remoteOwn {
		if rr.State == "new" && rr.ProposalID != "" {
			importable++
		}
	}
	backURL := "/instructions"
	if activeScope != "global" {
		backURL = "/instructions?scope=" + url.QueryEscape(activeScope)
	}
	claudeOpt := buildClaudeOption(snap, nextSec(), backURL)

	s.renderPageForRequest(w, r, "instructions.html", page, webviews.InstructionsPage{
		Page: page,
		V: webviews.InstructionsList{
			Proposals:  s.proposalsSectionFor(r.Header, "instruction", "/instructions#instruction-proposals"),
			Sections:   sections,
			OwnNum:     ownNum,
			Own:        ownRows,
			RemoteOwn:  remoteOwn,
			Importable: importable,
			Kept:       remoteKept,
			Claude:     claudeOpt,
		},
	})
}

func (s *Server) remoteOwnInstructionRows(snap *hubapi.Snapshot) ([]webviews.RemoteOwnRow, int) {
	if s.state == nil || s.state.Writer == nil {
		return nil, 0
	}
	keepItems := snap.Catalog.Placements.Keep.Items
	var globalText string
	if raw, rErr := safefs.ReadBoundedRegular(filepath.Join(s.state.Sources.Knowledge, "AGENTS.md"), int64(catalog.ProposalMaxBytes)); rErr == nil && utf8.Valid(raw) {
		globalText = string(raw)
	}
	var waiting []hubapi.StoredProposal
	for _, p := range dedupePendingProposals(s.state.Writer.Proposals.Waiting()) {
		if p.Proposal.Kind != catalog.ProposalInstruction {
			continue
		}
		if p.Proposal.Found != "" && slices.Contains(keepItems, catalog.RemoteKeepKey(catalog.KeepInstruction, p.Machine, p.Proposal.Found)) {
			continue
		}
		waiting = append(waiting, p)
	}

	type seenKey struct {
		machine string
		agentID string
		shown   string
	}
	seen := make(map[seenKey]struct{})
	var rows []webviews.RemoteOwnRow
	keptCount := 0

	for _, cl := range s.state.Writer.Clients.List() {
		if strings.EqualFold(cl.Machine, s.state.HubName) || cl.Report == nil {
			continue
		}
		approvedNames := make(map[string]bool)
		for _, st := range s.state.Writer.Proposals.ForClient(cl.ID) {
			if st.Kind == catalog.ProposalInstruction && st.State == catalog.ProposalApproved {
				approvedNames[st.Name] = true
			}
		}
		machLow := strings.ToLower(cl.Machine)
		for _, hv := range cl.Report.Harnesses {
			items := hv.InstructionsOutside
			if len(items) == 0 && hv.Instructions == "separate" {
				if hk, kErr := harness.ParseKind(hv.Kind.ID()); kErr == nil {
					if rdr := harness.ReadersOf(hk); rdr != nil && rdr.Home != nil {
						shown := "~/" + rdr.Home.Shared
						items = []catalog.OutsideInstructionSummary{{
							Key:   catalog.KeepKey(catalog.KeepInstruction, shown),
							Shown: shown,
						}}
					}
				}
			}
			for _, item := range items {
				keepKey := catalog.RemoteKeepKey(catalog.KeepInstruction, cl.Machine, item.Shown)
				if slices.Contains(keepItems, keepKey) {
					keptCount++
					continue
				}
				sk := seenKey{machine: machLow, agentID: hv.Kind.ID(), shown: item.Shown}
				if _, dup := seen[sk]; dup {
					continue
				}
				seen[sk] = struct{}{}

				var matched *hubapi.StoredProposal
				for i := range waiting {
					if waiting[i].ClientID == cl.ID && waiting[i].Proposal.Found == item.Shown {
						matched = &waiting[i]
						break
					}
				}
				if matched == nil {
					for i := range waiting {
						if waiting[i].ClientID == cl.ID && waiting[i].Proposal.Found == "" && waiting[i].Proposal.Name == hv.Kind.ID() {
							matched = &waiting[i]
							break
						}
					}
				}
				if matched == nil && approvedNames[hv.Kind.ID()] {
					continue
				}

				var state, note, proposalID string
				switch {
				case item.HasSecret || (item.Blocked != nil && *item.Blocked != ""):
					msg := "Holds what looks like a secret; secrets never go in git. Remove the secret first"
					if item.Blocked != nil && *item.Blocked != "" {
						msg = *item.Blocked
					}
					state = "blocked"
					note = strings.ReplaceAll(msg+".", "..", ".")
				case matched != nil:
					already := false
					if files, dErr := matched.DecodeFiles(); dErr == nil && len(files) > 0 && utf8.Valid(files[0].Data) {
						if globalText != "" && harness.Contained(string(files[0].Data), globalText, func(string) bool { return false }) {
							already = true
						}
					}
					if already {
						state = "same"
						note = fmt.Sprintf("Every line from %s is already in Global AGENTS.md.", cl.Machine)
					} else {
						state = "new"
						note = fmt.Sprintf("Staged from %s. Merge adds its text to the end of Global AGENTS.md without overwriting existing lines.", cl.Machine)
						proposalID = matched.ID
					}
				default:
					state = "pending"
					note = fmt.Sprintf("Waiting for %s to stage this file on its next check-in.", cl.Machine)
				}

				sizeLabel := ""
				if item.Bytes > 0 {
					sizeLabel = fmt.Sprintf("%s · %s", humanDecimalBytes(uint64(item.Bytes)), webviews.Plural(int(item.Lines), "line", "lines"))
				}
				rows = append(rows, webviews.RemoteOwnRow{
					Machine:    cl.Machine,
					Agent:      webviews.ShortHarnessName(hv.Kind),
					AgentID:    hv.Kind.ID(),
					Icon:       webviews.Icon(hv.Kind),
					Shown:      item.Shown,
					SizeLabel:  sizeLabel,
					State:      state,
					Note:       note,
					ProposalID: proposalID,
					KeepKey:    keepKey,
				})
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		mi, mj := strings.ToLower(rows[i].Machine), strings.ToLower(rows[j].Machine)
		if mi != mj {
			return mi < mj
		}
		if rows[i].AgentID != rows[j].AgentID {
			return rows[i].AgentID < rows[j].AgentID
		}
		return rows[i].Shown < rows[j].Shown
	})
	return rows, keptCount
}

func (s *Server) handleInstructionDetail(w http.ResponseWriter, r *http.Request) {
	scopeStr := r.PathValue("scope")
	file := r.PathValue("file")
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	var found *catalog.InstructionFile
	for i := range snap.Catalog.Instructions {
		if scopeURLKey(snap.Catalog.Instructions[i].Scope) == scopeStr && snap.Catalog.Instructions[i].FileName == file {
			found = &snap.Catalog.Instructions[i]
			break
		}
	}
	var raw string
	var filePath string
	var flags []scan.Flag
	if found != nil {
		raw = string(found.Body.Raw())
		filePath = found.Path
		flags = found.Flags
	} else if scopeStr != "global" && file == "CLAUDE.local.md" {
		if projRoot := s.projectRootBySlug(scopeStr); projRoot != "" {
			full := filepath.Join(projRoot, file)
			if data, rErr := safefs.ReadBoundedRegular(full, 1024*1024); rErr == nil {
				raw = string(data)
				filePath = full
				flags = scan.Scan(raw, scan.FormatMarkdown)
			}
		}
	}
	if filePath == "" {
		s.handleNotFound(w, r)
		return
	}
	href := fmt.Sprintf("/instructions/%s/%s", scopeStr, file)
	title := "Global " + file
	if scopeStr != "global" {
		title = scopeStr + " · " + file
	}
	page := s.buildPage(r.Header, "/instructions", title, snap, "global", false)
	page.BackHref = "/instructions"
	page.IsDetail = true
	page.Flash = editFlashFromQuery(r.URL.Query())
	if page.Flash == "" && r.URL.Query().Get("local") == "1" {
		page.Flash = "Created locally (kept out of git)."
	}
	if page.SignedIn {
		page.EditHref = href + "/edit"
	}
	ackKey := ""
	if found != nil {
		ackKey = (hubapi.AckTarget{Kind: hubapi.AckKindInstruction, Scope: found.Scope, FileName: found.FileName}).Key()
	}
	risk := webviews.RiskForItem(flags, ackKey, href, snap.DismissedFlags)
	place, _ := s.buildInstructionPlace(snap, scopeStr, file, href)
	var actions []webviews.ActionLink
	var claudeOpt *webviews.ClaudeOption
	if page.SignedIn && scopeStr != "global" {
		projRoot := s.projectRootBySlug(scopeStr)
		if file == "CLAUDE.md" {
			hasRealAgents := false
			if projRoot != "" && !isLocalBridgeAgentsMD(projRoot, "AGENTS.md") {
				if fi, stErr := os.Lstat(filepath.Join(projRoot, "AGENTS.md")); stErr == nil && fi.Mode().IsRegular() {
					hasRealAgents = true
				}
			}
			lbl := "Make it AGENTS.md"
			if hasRealAgents {
				lbl = "Merge into AGENTS.md"
			}
			actions = append(actions, webviews.ActionLink{Label: lbl, Href: href + "/to-agents"})
		}
		if file == "AGENTS.md" || file == "CLAUDE.md" || file == "CLAUDE.local.md" {
			actions = append(actions, webviews.ActionLink{Label: "Move to Global", Href: href + "/to-global"})
		}
		if file == "AGENTS.md" {
			claudeOpt = buildClaudeOption(snap, "", href)
		}
	}
	sr := computeInstructionSizeReadout(raw)
	s.renderPage(w, "instruction.html", webviews.InstructionPage{
		Page: page,
		V: webviews.InstructionDetail{
			DOM:         instructionDOM(scopeStr, file),
			Path:        s.shortenHome(filePath),
			BodyHTML:    webviews.RenderMarkdown(raw, nil),
			RawMarkdown: raw,
			Risk:        risk,
			SizeSummary: sr.summary,
			SizeHint:    sr.hint,
			SizeWarn:    sr.warn,
			Place:       place,
			Claude:      claudeOpt,
			Actions:     actions,
		},
	})
}

func (s *Server) handleEditInstructionPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	scopeStr := r.PathValue("scope")
	if strings.HasPrefix(scopeStr, "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	file := r.PathValue("file")
	root, rel, repoKind, ok := s.resolveInstructionPath(scopeStr, file)
	if !ok {
		s.handleNotFound(w, r)
		return
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	raw, err := safefs.ReadBoundedRegular(full, 1024*1024)
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	base, _, hashErr := hubapi.FileSHA256Hash(root, rel)
	ignoreErr(hashErr)
	frame := s.frameOrEmpty()
	href := fmt.Sprintf("/instructions/%s/%s", scopeStr, file)
	title := "Edit Global " + file
	if scopeStr != "global" {
		title = "Edit " + scopeStr + " · " + file
	}
	page := s.buildFramePage(r.Header, "/instructions", title, frame)
	page.BackHref = href
	syncOn := page.Sync != nil && page.Sync.On()
	s.renderPage(w, "edit.html", webviews.EditPage{
		Page:       page,
		Shown:      s.shortenHome(full),
		Base:       base,
		Back:       href,
		Text:       string(raw),
		Note:       s.editorNoteForRepo(repoKind, syncOn),
		SendOnSave: syncOn,
		Preview:    true,
	})
}

func (s *Server) handleSaveInstructionPage(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerEditForm(w, r)
	if !ok {
		return
	}
	scopeStr := r.PathValue("scope")
	if strings.HasPrefix(scopeStr, "agent:") || strings.HasPrefix(strings.TrimSpace(form.Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	file := r.PathValue("file")
	root, rel, repoKind, valid := s.resolveInstructionPath(scopeStr, file)
	if !valid {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Instruction file not found.")
		return
	}
	text := form.Get("text")
	base := form.Get("base")
	href := fmt.Sprintf("/instructions/%s/%s", scopeStr, file)
	full := filepath.Join(root, filepath.FromSlash(rel))
	if curRaw, rErr := safefs.ReadBoundedRegular(full, 1024*1024); rErr == nil {
		curHash, _, hErr := hubapi.FileSHA256Hash(root, rel)
		ignoreErr(hErr)
		if base != "" && curHash != "" && base != curHash {
			frame := s.frameOrEmpty()
			page := s.buildFramePage(r.Header, "/instructions", "Edit "+file, frame)
			page.BackHref = href
			syncOn := page.Sync != nil && page.Sync.On()
			s.renderPageStatus(w, http.StatusConflict, "edit.html", webviews.EditPage{
				Page:       page,
				Shown:      s.shortenHome(full),
				Base:       curHash,
				Back:       href,
				Text:       text,
				Error:      "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
				Note:       s.editorNoteForRepo(repoKind, syncOn),
				SendOnSave: syncOn,
				Preview:    true,
			})
			return
		}
		if text == string(curRaw) {
			s.finishEditSave(w, r, href, "", repoKind)
			return
		}
	}
	if sErr := hubapi.NoSecret(file, text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	commitMsg := fmt.Sprintf("Edit %s %s in Mixtape", scopeStr, file)
	outcome, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{rel},
		Message: commitMsg,
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(text), 0o644)
	})
	if cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishEditSave(w, r, href, outcome.SHA, repoKind)
}

func ensureGitInfoExclude(repoRoot, pattern string) error {
	excludePath := filepath.Join(repoRoot, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil { // #nosec G301,G703 -- git info dir under registered project root
		return err
	}
	cur, rErr := os.ReadFile(excludePath) // #nosec G304,G703 -- git info/exclude under registered project root
	ignoreErr(rErr)
	text := string(cur)
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	text += pattern + "\n"
	return safefs.WriteAtomicPath(excludePath, []byte(text), 0o644)
}

func appendInstructionSection(current, from, addition string) string {
	own := strings.TrimSpace(addition)
	if own == "" || strings.Contains(current, own) {
		return current
	}
	joined := current
	if joined != "" && !strings.HasSuffix(joined, "\n") {
		joined += "\n"
	}
	if joined != "" {
		joined += "\n"
	}
	return joined + fmt.Sprintf("<!-- mixtape: from %s -->\n\n%s\n", from, own)
}

func (s *Server) handleInstructionAgents(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	scopeStr := r.PathValue("scope")
	if strings.HasPrefix(scopeStr, "agent:") || strings.HasPrefix(strings.TrimSpace(form.Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	file := r.PathValue("file")
	agentID := strings.TrimSpace(form.Get("agent"))
	mode := strings.TrimSpace(form.Get("mode"))
	back := form.Get("back")
	if back == "" {
		back = "/instructions"
	}
	target, kErr := kernel.ParseHarnessKind(agentID)
	if kErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Unknown agent.")
		return
	}
	wantOn := mode == "on" || mode == "1" || mode == "true"

	if scopeStr == "global" {
		stateWord := "off"
		if wantOn {
			stateWord = "on"
		}
		msg := fmt.Sprintf("Turn Global AGENTS.md %s for %s in Mixtape", stateWord, webviews.ShortHarnessName(target))
		if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), msg, func(pl *catalog.Placements) error {
			pl.Instructions.SetInstructionGlobalOff(target, !wantOn)
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		s.finishSave(w, r, back)
		return
	}

	projRoot := s.projectRootBySlug(scopeStr)
	if file == "CLAUDE.md" && target != kernel.HarnessClaudeCode && projRoot != "" {
		bridgePath := filepath.Join(projRoot, "AGENTS.md")
		if wantOn {
			if err := ensureGitInfoExclude(projRoot, "/AGENTS.md"); err != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
				return
			}
			if _, stErr := os.Lstat(bridgePath); stErr != nil {
				if symErr := os.Symlink("CLAUDE.md", bridgePath); symErr != nil {
					s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, symErr.Error())
					return
				}
			}
			msg := fmt.Sprintf("Bridge %s/CLAUDE.md for %s in Mixtape", scopeStr, webviews.ShortHarnessName(target))
			if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), msg, func(pl *catalog.Placements) error {
				pl.Instructions.SetProjectInstructionBridge(scopeStr, file, target, true)
				return nil
			}); cErr != nil {
				hubapi.WriteChangeError(w, r, cErr)
				return
			}
		} else {
			if isLocalBridgeAgentsMD(projRoot, "AGENTS.md") {
				ignoreErr(os.Remove(bridgePath))
			}
			msg := fmt.Sprintf("Turn %s/CLAUDE.md off for %s in Mixtape", scopeStr, webviews.ShortHarnessName(target))
			if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), msg, func(pl *catalog.Placements) error {
				pl.Instructions.SetProjectInstructionOff(scopeStr, file, target, true)
				return nil
			}); cErr != nil {
				hubapi.WriteChangeError(w, r, cErr)
				return
			}
		}
		s.finishSave(w, r, back)
		return
	}

	msg := fmt.Sprintf("Update %s/%s for %s in Mixtape", scopeStr, file, webviews.ShortHarnessName(target))
	if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), msg, func(pl *catalog.Placements) error {
		pl.Instructions.SetProjectInstructionOff(scopeStr, file, target, !wantOn)
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, back)
}

func isKnownProjectInstructionFile(file string) bool {
	switch file {
	case "AGENTS.md", "CLAUDE.md", "CLAUDE.local.md":
		return true
	default:
		return false
	}
}

func (s *Server) handleInstructionConfirm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	scopeStr := r.PathValue("scope")
	if strings.HasPrefix(scopeStr, "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	file := r.PathValue("file")
	action := r.PathValue("action")
	if file == "" || strings.Contains(file, "/") || strings.Contains(file, "\\") || strings.Contains(file, "..") {
		s.handleNotFound(w, r)
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	href := fmt.Sprintf("/instructions/%s/%s", scopeStr, file)
	if scopeStr == "global" {
		if action != "use-global" {
			s.handleNotFound(w, r)
			return
		}
		var foundPath string
		var foundKind kernel.HarnessKind
		for i := range snap.Outside.Instructions {
			if snap.Outside.Instructions[i].Kind.ID() == file {
				foundPath = snap.Outside.Instructions[i].Path
				foundKind = snap.Outside.Instructions[i].Kind
				break
			}
		}
		if foundPath == "" {
			for _, hv := range snap.Harnesses {
				if hv.Kind.ID() == file && len(hv.Instructions) > 0 && hv.Instructions[0].Link == catalog.InstructionSeparate {
					foundPath = hv.Instructions[0].Path
					foundKind = hv.Kind
					break
				}
			}
		}
		if foundPath == "" {
			s.handleNotFound(w, r)
			return
		}
		shown := s.shortenHome(foundPath)
		ownRaw, ownErr := safefs.ReadBoundedRegular(foundPath, 512*1024)
		ignoreErr(ownErr)
		ownText := strings.TrimSpace(string(ownRaw))
		globalRaw, gErr := safefs.ReadBoundedRegular(filepath.Join(s.state.Sources.Knowledge, "AGENTS.md"), 1024*1024)
		ignoreErr(gErr)
		base, _, bErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, "AGENTS.md")
		ignoreErr(bErr)
		joins := "link"
		if foundKind == kernel.HarnessClaudeCode {
			joins = "import"
		}
		firstLine := fmt.Sprintf("%s's text is added to the end of Global.", shown)
		if ownText == "" || strings.Contains(string(globalRaw), ownText) {
			firstLine = fmt.Sprintf("Every line of %s is already in Global, so Global stays as it is.", shown)
		}
		page := s.buildPage(r.Header, "/instructions", "Use Global instead for "+webviews.ShortHarnessName(foundKind), snap, "global", false)
		page.BackHref = "/instructions"
		s.renderPage(w, "instruction_confirm.html", webviews.InstructionConfirmPage{
			Page: page,
			C: webviews.InstructionConfirm{
				Action: fmt.Sprintf("/instructions/global/%s/use-global", file),
				Base:   base,
				Back:   "/instructions",
				Lines: []string{
					firstLine,
					fmt.Sprintf("Then on each machine mxtp replaces %s with Global's %s, but only where every line of that machine's file is in Global. Any other file stays and is reported.", shown, joins),
				},
				Preview: ownText,
				Undo:    "One commit in the knowledge repo; git can undo it.",
				Button:  "Use Global instead",
			},
			SendOnSave: page.Sync != nil && page.Sync.On(),
		})
		return
	}
	projRoot := s.projectRootBySlug(scopeStr)
	if projRoot == "" || !isKnownProjectInstructionFile(file) {
		s.handleNotFound(w, r)
		return
	}
	switch action {
	case "to-agents":
		if file != "CLAUDE.md" {
			s.handleNotFound(w, r)
			return
		}
		claudeRaw, rErr := safefs.ReadBoundedRegular(filepath.Join(projRoot, "CLAUDE.md"), 1024*1024)
		if rErr != nil {
			s.handleNotFound(w, r)
			return
		}
		hasRealAgents := false
		agentsIsBridge := isLocalBridgeAgentsMD(projRoot, "AGENTS.md")
		if !agentsIsBridge {
			if fi, stErr := os.Lstat(filepath.Join(projRoot, "AGENTS.md")); stErr == nil && fi.Mode().IsRegular() {
				hasRealAgents = true
			}
		}
		claudePref := catalog.ClaudeAgentsMdWhenNoClaudeMd
		if snap.Catalog.Placements.Instructions.ClaudeReadsAgentsMd != nil {
			claudePref = *snap.Catalog.Placements.Instructions.ClaudeReadsAgentsMd
		}
		offerClaude := ""
		switch claudePref {
		case catalog.ClaudeAgentsMdNever:
			offerClaude = "Claude would still skip AGENTS.md: its AGENTS.md option is off."
		case catalog.ClaudeAgentsMdWhenNoClaudeMd:
			for _, other := range []string{"CLAUDE.local.md", ".claude/CLAUDE.md"} {
				if fi, stErr := os.Lstat(filepath.Join(projRoot, filepath.FromSlash(other))); stErr == nil && fi.Mode().IsRegular() {
					offerClaude = fmt.Sprintf("Claude would still skip AGENTS.md here while %s is there.", other)
					break
				}
			}
		case catalog.ClaudeAgentsMdAlongside:
		}
		line := "CLAUDE.md becomes AGENTS.md, so every agent reads it."
		btn := "Make it AGENTS.md"
		title := "Make CLAUDE.md into AGENTS.md"
		if hasRealAgents {
			line = "CLAUDE.md's text is added to the end of AGENTS.md, then CLAUDE.md is deleted."
			btn = "Merge into AGENTS.md"
			title = "Merge CLAUDE.md into AGENTS.md"
		}
		page := s.buildPage(r.Header, "/instructions", title, snap, "global", false)
		page.BackHref = href
		s.renderPage(w, "instruction_confirm.html", webviews.InstructionConfirmPage{
			Page: page,
			C: webviews.InstructionConfirm{
				Action:      fmt.Sprintf("/instructions/%s/%s/to-agents", scopeStr, file),
				Lines:       []string{line},
				Preview:     strings.TrimSpace(string(claudeRaw)),
				OfferClaude: offerClaude,
				Undo:        fmt.Sprintf("One commit in %s; git can undo it.", scopeStr),
				Back:        href,
				Button:      btn,
			},
			SendOnSave: (offerClaude != "" || agentsIsBridge) && page.Sync != nil && page.Sync.On(),
		})
		return
	case "to-global":
		srcRaw, rErr := safefs.ReadBoundedRegular(filepath.Join(projRoot, file), 1024*1024)
		if rErr != nil {
			s.handleNotFound(w, r)
			return
		}
		undo := fmt.Sprintf("Two commits, Global first, then %s; git can undo both.", scopeStr)
		if file == "CLAUDE.local.md" {
			undo = "Global's change is one commit git can undo. CLAUDE.local.md isn't in git, so deleting it can't be undone; its text stays in Global."
		}
		page := s.buildPage(r.Header, "/instructions", "Move "+file+" to Global", snap, "global", false)
		page.BackHref = href
		s.renderPage(w, "instruction_confirm.html", webviews.InstructionConfirmPage{
			Page: page,
			C: webviews.InstructionConfirm{
				Action:  fmt.Sprintf("/instructions/%s/%s/to-global", scopeStr, file),
				Lines:   []string{fmt.Sprintf("%s's text is added to the end of Global, then %s is deleted from %s.", file, file, scopeStr)},
				Preview: strings.TrimSpace(string(srcRaw)),
				Undo:    undo,
				Back:    href,
				Button:  "Move to Global",
			},
			SendOnSave: page.Sync != nil && page.Sync.On(),
		})
		return
	case "from-global":
		if file != "AGENTS.md" {
			s.handleNotFound(w, r)
			return
		}
		globalRaw, rErr := safefs.ReadBoundedRegular(filepath.Join(s.state.Sources.Knowledge, "AGENTS.md"), 1024*1024)
		if rErr != nil {
			s.handleNotFound(w, r)
			return
		}
		page := s.buildPage(r.Header, "/instructions", "Copy Global to "+scopeStr, snap, "global", false)
		page.BackHref = "/instructions?scope=" + url.QueryEscape(scopeStr)
		s.renderPage(w, "instruction_confirm.html", webviews.InstructionConfirmPage{
			Page: page,
			C: webviews.InstructionConfirm{
				Action:  fmt.Sprintf("/instructions/%s/%s/from-global", scopeStr, file),
				Lines:   []string{fmt.Sprintf("Global's text is added to the end of %s's AGENTS.md. Global stays as it is.", scopeStr)},
				Preview: strings.TrimSpace(string(globalRaw)),
				Undo:    fmt.Sprintf("One commit in %s; git can undo it.", scopeStr),
				Back:    page.BackHref,
				Button:  "Copy to this project",
			},
			SendOnSave: false,
		})
		return
	case "create":
		page := s.buildPage(r.Header, "/instructions", "New "+file, snap, "global", false)
		page.BackHref = "/instructions?scope=" + url.QueryEscape(scopeStr)
		undo := fmt.Sprintf("One commit in %s; git can undo it.", scopeStr)
		if file == "CLAUDE.local.md" {
			undo = "CLAUDE.local.md stays out of git (added to .git/info/exclude), so git can't undo it; delete the file to undo."
		}
		s.renderPage(w, "instruction_confirm.html", webviews.InstructionConfirmPage{
			Page: page,
			C: webviews.InstructionConfirm{
				Action: fmt.Sprintf("/instructions/%s/%s/create", scopeStr, file),
				Lines:  []string{fmt.Sprintf("Create %s in %s.", file, scopeStr)},
				Create: true,
				Undo:   undo,
				Back:   page.BackHref,
				Button: "Create",
			},
			SendOnSave: false,
		})
		return
	default:
		s.handleNotFound(w, r)
		return
	}
}

func (s *Server) handleInstructionAction(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	scopeStr := r.PathValue("scope")
	if strings.HasPrefix(scopeStr, "agent:") || strings.HasPrefix(strings.TrimSpace(form.Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	file := r.PathValue("file")
	action := r.PathValue("action")
	if file == "" || strings.Contains(file, "/") || strings.Contains(file, "\\") || strings.Contains(file, "..") {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Instruction file not found.")
		return
	}
	if scopeStr == "global" {
		if action != "use-global" {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Instruction action not found.")
			return
		}
		snap, err := s.state.Snapshot()
		if err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
			return
		}
		var found *store.OutsideInstruction
		for i := range snap.Outside.Instructions {
			if snap.Outside.Instructions[i].Kind.ID() == file {
				found = &snap.Outside.Instructions[i]
				break
			}
		}
		if found == nil {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Agent file not found.")
			return
		}
		ownRaw, rErr := safefs.ReadBoundedRegular(found.Path, 512*1024)
		if rErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Agent file could not be read.")
			return
		}
		ownText := strings.TrimSpace(string(ownRaw))
		if sErr := hubapi.NoSecret(s.shortenHome(found.Path), ownText); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		globalPath := filepath.Join(s.state.Sources.Knowledge, "AGENTS.md")
		curRaw, cErr := safefs.ReadBoundedRegular(globalPath, 1024*1024)
		ignoreErr(cErr)
		curText := string(curRaw)
		joined := curText
		if ownText != "" && !strings.Contains(curText, ownText) {
			if joined != "" && !strings.HasSuffix(joined, "\n") {
				joined += "\n"
			}
			if joined != "" {
				joined += "\n"
			}
			joined += fmt.Sprintf("<!-- mixtape: from %s -->\n\n%s\n", s.shortenHome(found.Path), ownText)
		}
		if joined != curText {
			if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
				Kind:    catalog.RepoKnowledge{},
				Root:    s.state.Sources.Knowledge,
				Paths:   []string{"AGENTS.md"},
				Message: fmt.Sprintf("Add %s's instructions to Global", s.shortenHome(found.Path)),
			}}, func() error {
				return safefs.WriteAtomicPath(globalPath, []byte(joined), 0o644)
			}); cErr != nil {
				hubapi.WriteChangeError(w, r, cErr)
				return
			}
		}
		s.finishSave(w, r, "/instructions/global/AGENTS.md")
		return
	}

	projRoot := s.projectRootBySlug(scopeStr)
	if projRoot == "" || !isKnownProjectInstructionFile(file) {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Instruction file not found.")
		return
	}
	projSlug, sErr := kernel.NewSlug(scopeStr)
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Project not found.")
		return
	}
	repoKind := catalog.RepoProject{Slug: projSlug}
	switch action {
	case "to-agents":
		if file != "CLAUDE.md" {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Instruction file not found.")
			return
		}
		claudePath := filepath.Join(projRoot, "CLAUDE.md")
		agentsPath := filepath.Join(projRoot, "AGENTS.md")
		claudeRaw, rErr := safefs.ReadBoundedRegular(claudePath, 1024*1024)
		if rErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "CLAUDE.md not found.")
			return
		}
		if sErr := hubapi.NoSecret("CLAUDE.md", string(claudeRaw)); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		agentsIsBridge := isLocalBridgeAgentsMD(projRoot, "AGENTS.md")
		hasRealAgents := false
		var curAgents []byte
		if !agentsIsBridge {
			if raw, aErr := safefs.ReadBoundedRegular(agentsPath, 1024*1024); aErr == nil {
				hasRealAgents = true
				curAgents = raw
			}
		}
		var finalAgents string
		var msg string
		if hasRealAgents {
			finalAgents = appendInstructionSection(string(curAgents), "CLAUDE.md", string(claudeRaw))
			msg = "Merge CLAUDE.md into AGENTS.md in Mixtape"
		} else {
			finalAgents = string(claudeRaw)
			msg = "Rename CLAUDE.md to AGENTS.md in Mixtape"
		}
		if sErr := hubapi.NoSecret("AGENTS.md", finalAgents); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    repoKind,
			Root:    projRoot,
			Paths:   []string{"AGENTS.md", "CLAUDE.md"},
			Message: msg,
		}}, func() error {
			if agentsIsBridge {
				ignoreErr(os.Remove(agentsPath))
			}
			if wErr := safefs.WriteAtomicPath(agentsPath, []byte(finalAgents), 0o644); wErr != nil {
				return wErr
			}
			return os.Remove(claudePath) // #nosec G703 -- validated project root
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		if isTruthyFormValue(form.Get("claude")) {
			if _, pErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), "Let Claude Code read AGENTS.md beside CLAUDE.md", func(pl *catalog.Placements) error {
				v := catalog.ClaudeAgentsMdAlongside
				pl.Instructions.ClaudeReadsAgentsMd = &v
				return nil
			}); pErr != nil {
				hubapi.WriteChangeError(w, r, pErr)
				return
			}
		}
		s.finishSave(w, r, fmt.Sprintf("/instructions/%s/AGENTS.md", scopeStr))
		return
	case "to-global":
		srcPath := filepath.Join(projRoot, file)
		srcRaw, rErr := safefs.ReadBoundedRegular(srcPath, 1024*1024)
		if rErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, file+" not found.")
			return
		}
		if sErr := hubapi.NoSecret(file, string(srcRaw)); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		globalPath := filepath.Join(s.state.Sources.Knowledge, "AGENTS.md")
		curGlobal, cgErr := safefs.ReadBoundedRegular(globalPath, 1024*1024)
		ignoreErr(cgErr)
		from := scopeStr + "/" + file
		joined := appendInstructionSection(string(curGlobal), from, string(srcRaw))
		if sErr := hubapi.NoSecret("AGENTS.md", joined); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		// 1. Commit Global FIRST so nothing is lost on failure.
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.state.Sources.Knowledge,
			Paths:   []string{"AGENTS.md"},
			Message: fmt.Sprintf("Add %s to Global", from),
		}}, func() error {
			return safefs.WriteAtomicPath(globalPath, []byte(joined), 0o644)
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		// 2. Delete from project (commit unless CLAUDE.local.md).
		if file == "CLAUDE.local.md" {
			ignoreErr(os.Remove(srcPath))
		} else {
			if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
				Kind:    repoKind,
				Root:    projRoot,
				Paths:   []string{file},
				Message: fmt.Sprintf("Move %s to Global in Mixtape", file),
			}}, func() error {
				return os.Remove(srcPath) // #nosec G703 -- validated file under project root
			}); cErr != nil {
				hubapi.WriteChangeError(w, r, cErr)
				return
			}
		}
		s.finishSave(w, r, "/instructions/global/AGENTS.md")
		return
	case "from-global":
		if file != "AGENTS.md" {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Instruction file not found.")
			return
		}
		globalRaw, rErr := safefs.ReadBoundedRegular(filepath.Join(s.state.Sources.Knowledge, "AGENTS.md"), 1024*1024)
		if rErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Global AGENTS.md not found.")
			return
		}
		if sErr := hubapi.NoSecret("AGENTS.md", string(globalRaw)); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		agentsPath := filepath.Join(projRoot, "AGENTS.md")
		curAgents, caErr := safefs.ReadBoundedRegular(agentsPath, 1024*1024)
		ignoreErr(caErr)
		joined := appendInstructionSection(string(curAgents), "Global AGENTS.md", string(globalRaw))
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    repoKind,
			Root:    projRoot,
			Paths:   []string{"AGENTS.md"},
			Message: "Copy Global's instructions into AGENTS.md in Mixtape",
		}}, func() error {
			return safefs.WriteAtomicPath(agentsPath, []byte(joined), 0o644)
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		s.finishSave(w, r, fmt.Sprintf("/instructions/%s/AGENTS.md", scopeStr))
		return
	case "create":
		text := form.Get("text")
		if sErr := hubapi.NoSecret(file, text); sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
			return
		}
		dstPath := filepath.Join(projRoot, file)
		if _, stErr := os.Lstat(dstPath); stErr == nil {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("%s already has %s.", scopeStr, file))
			return
		}
		if file == "CLAUDE.local.md" {
			if exErr := ensureGitInfoExclude(projRoot, "/CLAUDE.local.md"); exErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, exErr.Error())
				return
			}
			if wErr := safefs.WriteAtomicPath(dstPath, []byte(text), 0o644); wErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, wErr.Error())
				return
			}
			s.state.Invalidate()
			s.state.UIEvents.Bump()
			target := fmt.Sprintf("/instructions/%s/%s?local=1", scopeStr, file)
			if wantsJSON(r.Header) {
				writeJSON(w, http.StatusOK, hubapi.NewDone(target, false, nil))
				return
			}
			http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- internal relative route
			return
		}
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    repoKind,
			Root:    projRoot,
			Paths:   []string{file},
			Message: fmt.Sprintf("Create %s in Mixtape", file),
		}}, func() error {
			return safefs.WriteAtomicPath(dstPath, []byte(text), 0o644)
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		s.finishSave(w, r, fmt.Sprintf("/instructions/%s/%s", scopeStr, file))
		return
	default:
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Instruction action not found.")
		return
	}
}

func (s *Server) handleClaudeAgentsMD(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if strings.HasPrefix(strings.TrimSpace(form.Get("scope")), "agent:") || strings.HasPrefix(strings.TrimSpace(r.URL.Query().Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	raw := strings.TrimSpace(form.Get("value"))
	if raw == "" {
		raw = strings.TrimSpace(form.Get("mode"))
	}
	val, valid := catalog.ParseClaudeAgentsMd(raw)
	if !valid {
		switch raw {
		case "always", "on":
			val = catalog.ClaudeAgentsMdAlongside
		case "off":
			val = catalog.ClaudeAgentsMdNever
		default:
			val = catalog.ClaudeAgentsMdWhenNoClaudeMd
		}
	}
	msg := "Claude Code reads AGENTS.md: " + val.ID()
	if _, err := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), msg, func(pl *catalog.Placements) error {
		v := val
		pl.Instructions.ClaudeReadsAgentsMd = &v
		return nil
	}); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	back := strings.TrimSpace(form.Get("next"))
	if back == "" {
		back = strings.TrimSpace(form.Get("back"))
	}
	if back == "" {
		back = "/instructions"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleImportAllInstructions(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	keepItems := snap.Catalog.Placements.Keep.Items
	globalPath := filepath.Join(s.state.Sources.Knowledge, "AGENTS.md")
	curBytes, rErr := safefs.ReadBoundedRegular(globalPath, 1024*1024)
	curText := ""
	if rErr == nil {
		curText = string(curBytes)
	}

	type appendEntry struct {
		label string
		text  string
	}
	var entries []appendEntry
	var approvedIDs []string

	for _, oi := range snap.Outside.Instructions {
		if oi.Kept {
			continue
		}
		shown := s.shortenHome(oi.Path)
		keepKey := catalog.KeepKey(catalog.KeepInstruction, shown)
		if slices.Contains(keepItems, keepKey) || snap.Catalog.Placements.Keep.Keeps(catalog.KeepInstruction, shown) {
			continue
		}
		raw, oErr := safefs.ReadBoundedRegular(oi.Path, 1024*1024)
		if oErr != nil || !utf8.Valid(raw) {
			continue
		}
		text := strings.TrimSpace(string(raw))
		if text == "" || hubapi.NoSecret(shown, text) != nil {
			continue
		}
		if strings.Contains(curText, text) {
			continue
		}
		entries = append(entries, appendEntry{label: shown, text: text})
	}

	if s.state.Writer != nil {
		for _, p := range s.state.Writer.Proposals.Waiting() {
			if p.Proposal.Kind != catalog.ProposalInstruction {
				continue
			}
			keepKey := catalog.RemoteKeepKey(catalog.KeepInstruction, p.Machine, p.Proposal.Found)
			if slices.Contains(keepItems, keepKey) {
				continue
			}
			files, fErr := p.DecodeFiles()
			if fErr != nil || len(files) == 0 || !utf8.Valid(files[0].Data) {
				continue
			}
			text := strings.TrimSpace(string(files[0].Data))
			if text == "" || hubapi.NoSecret(p.Proposal.Found, text) != nil {
				continue
			}
			entries = append(entries, appendEntry{
				label: fmt.Sprintf("%s on %s", p.Proposal.Found, p.Machine),
				text:  text,
			})
			approvedIDs = append(approvedIDs, p.ID)
		}
	}

	next := "/instructions?done=instruction-merged"
	if len(entries) == 0 {
		s.finishSave(w, r, next)
		return
	}

	var merged strings.Builder
	merged.WriteString(strings.TrimRight(curText, "\n"))
	for _, e := range entries {
		if merged.Len() > 0 {
			merged.WriteString("\n\n")
		}
		fmt.Fprintf(&merged, "<!-- Merged from %s -->\n%s", e.label, e.text)
	}
	merged.WriteByte('\n')

	msg := fmt.Sprintf("Merge %s into Global AGENTS.md", webviews.Plural(len(entries), "instruction file", "instruction files"))
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{"AGENTS.md"},
		Message: msg,
	}}, func() error {
		return safefs.WriteAtomicPath(globalPath, []byte(merged.String()), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	if s.state.Writer != nil {
		for _, id := range approvedIDs {
			ignoreErr(s.state.Writer.Proposals.MarkDecided(id, catalog.ProposalApproved, "Merged into Global AGENTS.md.", nowUnix()))
		}
	}
	s.finishSave(w, r, next)
}

// ---------------------------------------------------------------- Memory & Dreaming

type dreamAgentStatus struct {
	agent     dream.Agent
	installed *bool
}

func (s *Server) dreamMachineAgentStatuses(machine string, clients []hubapi.Client, hubHarnesses []catalog.HarnessView) []dreamAgentStatus {
	var rep *catalog.Report
	for _, cl := range clients {
		if strings.EqualFold(cl.Machine, machine) && cl.Report != nil {
			rep = cl.Report
			break
		}
	}
	isHub := strings.EqualFold(machine, s.state.HubName)
	all := dream.AllAgents()
	out := make([]dreamAgentStatus, 0, len(all))
	for _, a := range all {
		kind := a.HarnessKind()
		var inst *bool
		if rep != nil {
			for _, h := range rep.Harnesses {
				if h.Kind == kind {
					p := h.Present
					inst = &p
					break
				}
			}
		} else if isHub {
			for _, h := range hubHarnesses {
				if h.Kind == kind {
					p := h.Present
					inst = &p
					break
				}
			}
		}
		out = append(out, dreamAgentStatus{agent: a, installed: inst})
	}
	return out
}

func dreamRunViewFromReport(run dream.RunReport) webviews.DreamRunView {
	notesDelta := ""
	if run.NotesBefore != nil && run.NotesAfter != nil {
		notesDelta = fmt.Sprintf("%d → %d notes", *run.NotesBefore, *run.NotesAfter)
	}
	mode := run.Mode.DisplayName()
	if mode == "" {
		mode = string(run.Mode)
	}
	return webviews.DreamRunView{
		Date:       formatDay(run.At),
		Mode:       mode,
		Machine:    run.Machine,
		Summary:    run.Summary,
		NotesDelta: notesDelta,
		OK:         run.OK,
	}
}

func (s *Server) buildDreamView() webviews.DreamView {
	cfg := hubapi.ReadDreamConfig(s.state.Sources.Knowledge)
	scopeRow := func(id, label, desc, field string, cur dream.ScopeMode) webviews.DreamScopeRow {
		return webviews.DreamScopeRow{
			ID:    id,
			Label: label,
			Desc:  desc,
			Field: field,
			Options: []webviews.Choice{
				{Value: "off", Label: "Off", Checked: cur == dream.ScopeOff},
				{Value: "suggest", Label: "Suggest", Checked: cur == dream.ScopeSuggest},
				{Value: "on", Label: "On", Checked: cur == dream.ScopeOn},
			},
		}
	}
	scopes := []webviews.DreamScopeRow{
		scopeRow("memory", "Memory", "Merges notes, fixes conflicts, and prunes stale facts.", "scope_memory", cfg.Scopes.Memory),
		scopeRow("instructions", "Instructions", "Updates global rules and trims outdated workarounds.", "scope_instructions", cfg.Scopes.Instructions),
		scopeRow("skills", "Skills", "Refines skill guides. Skills with scripts always go to Proposals.", "scope_skills", cfg.Scopes.Skills),
	}
	allCadences := dream.AllCadences()
	cadences := make([]webviews.Choice, 0, len(allCadences))
	for _, c := range allCadences {
		cadences = append(cadences, webviews.Choice{
			Value:   c.ID(),
			Label:   c.ChoiceLabel(),
			Checked: c == cfg.Cadence,
		})
	}

	var clients []hubapi.Client
	if s.state.Writer != nil {
		clients = s.state.Writer.Clients.List()
	}
	var hubHarnesses []catalog.HarnessView
	if mf, err := s.state.MachineFacts(); err == nil && mf != nil {
		hubHarnesses = mf.Harnesses
	}

	var machineNames []string
	seenMach := map[string]struct{}{}
	addMach := func(name string) {
		low := strings.ToLower(strings.TrimSpace(name))
		if low == "" {
			return
		}
		if _, exists := seenMach[low]; exists {
			return
		}
		seenMach[low] = struct{}{}
		machineNames = append(machineNames, name)
	}
	for _, cl := range clients {
		addMach(cl.Machine)
	}
	if cfg.Machine != nil && *cfg.Machine != "" {
		addMach(*cfg.Machine)
	}
	sort.Slice(machineNames, func(i, j int) bool {
		return strings.ToLower(machineNames[i]) < strings.ToLower(machineNames[j])
	})

	machines := make([]webviews.DreamMachineChoice, 0, len(machineNames)+1)
	machines = append(machines, webviews.DreamMachineChoice{
		Value:   "",
		Label:   "Manual only (no machine)",
		Checked: cfg.Machine == nil || *cfg.Machine == "",
	})
	var selectedMachine string
	var activeStatuses []dreamAgentStatus
	for _, m := range machineNames {
		checked := cfg.Machine != nil && strings.EqualFold(*cfg.Machine, m)
		statuses := s.dreamMachineAgentStatuses(m, clients, hubHarnesses)
		var installedIDs, missingIDs []string
		for _, st := range statuses {
			if st.installed == nil {
				continue
			}
			if *st.installed {
				installedIDs = append(installedIDs, st.agent.ID())
			} else {
				missingIDs = append(missingIDs, st.agent.ID())
			}
		}
		if checked {
			selectedMachine = m
			activeStatuses = statuses
		}
		machines = append(machines, webviews.DreamMachineChoice{
			Value:           m,
			Label:           m,
			InstalledAgents: strings.Join(installedIDs, ","),
			MissingAgents:   strings.Join(missingIDs, ","),
			Checked:         checked,
		})
	}
	if activeStatuses == nil {
		for _, a := range dream.AllAgents() {
			activeStatuses = append(activeStatuses, dreamAgentStatus{agent: a})
		}
	}

	agents := make([]webviews.DreamAgentChoice, 0, len(activeStatuses))
	for _, st := range activeStatuses {
		lbl := st.agent.DisplayName()
		if st.installed != nil {
			if *st.installed {
				lbl += " (installed)"
			} else {
				lbl += " (not installed)"
			}
		}
		agents = append(agents, webviews.DreamAgentChoice{
			Value:   st.agent.ID(),
			Name:    st.agent.DisplayName(),
			Label:   lbl,
			Checked: cfg.Agent != nil && *cfg.Agent == st.agent,
		})
	}

	agentWarning := ""
	if selectedMachine != "" && cfg.Agent != nil {
		for _, st := range activeStatuses {
			if st.agent == *cfg.Agent && st.installed != nil && !*st.installed {
				agentWarning = fmt.Sprintf("%s isn't installed on %s — pick an installed agent or install it there.", st.agent.DisplayName(), selectedMachine)
				break
			}
		}
	}

	var recentRuns []webviews.DreamRunView
	var lastRun *webviews.DreamRunView
	if s.state.Writer != nil && s.state.Writer.DreamRuns != nil {
		runs := s.state.Writer.DreamRuns.List()
		if len(runs) > 0 {
			lr := dreamRunViewFromReport(runs[0])
			lastRun = &lr
			for _, run := range runs[1:] {
				recentRuns = append(recentRuns, dreamRunViewFromReport(run))
			}
		}
	}
	dreamModeLabel := func(m dream.ScopeMode) string {
		switch m {
		case dream.ScopeOn:
			return "On"
		case dream.ScopeSuggest:
			return "Suggest"
		case dream.ScopeOff:
			return "Off"
		default:
			return "Off"
		}
	}
	summaryParts := []string{
		fmt.Sprintf("Memory: %s", dreamModeLabel(cfg.Scopes.Memory)),
		fmt.Sprintf("Instructions: %s", dreamModeLabel(cfg.Scopes.Instructions)),
		fmt.Sprintf("Skills: %s", dreamModeLabel(cfg.Scopes.Skills)),
	}
	return webviews.DreamView{
		Enabled:          cfg.Enabled,
		ScopesSummary:    strings.Join(summaryParts, " · "),
		AnyScopeActive:   cfg.Scopes.Memory != dream.ScopeOff || cfg.Scopes.Instructions != dream.ScopeOff || cfg.Scopes.Skills != dream.ScopeOff,
		Scopes:           scopes,
		Cadences:         cadences,
		UsesSessions:     cfg.Cadence.UsesSessions(),
		SessionThreshold: int(cfg.SessionThreshold),
		Machines:         machines,
		Agents:           agents,
		AgentWarning:     agentWarning,
		DeepIntervalDays: int(cfg.DeepIntervalDays),
		LastRun:          lastRun,
		RecentRuns:       recentRuns,
	}
}

func (s *Server) handleMemoryPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/memory", "", s.handleMemoryPageInner)
}

func (s *Server) handleMemoryPageInner(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	scope := r.URL.Query().Get("scope")
	hostFilter := strings.TrimSpace(r.URL.Query().Get("host"))
	if hostFilter == "" {
		hostFilter = "all"
	}
	kindFilter := strings.TrimSpace(r.URL.Query().Get("kind"))
	if kindFilter == "" {
		kindFilter = "all"
	}
	selectMode := r.URL.Query().Get("select") == "1"
	page := s.buildPageForRequest(r, "/memory", "Memory", snap, scope, true)
	if fl := editFlashFromQuery(r.URL.Query()); fl != "" {
		page.Flash = fl
	} else if r.URL.Query().Get("sent") == "1" {
		page.Flash = "Saved"
	}
	activeScope := page.Scope

	if agentSlug, ok := webviews.ParseAgentScope(activeScope); ok {
		if ws, found := webviews.FindWorkspaceBySlug(snap.Catalog.Workspaces, agentSlug); found {
			memFiles := webviews.WorkspaceMemoryFiles(ws)
			ql := strings.ToLower(q)
			notes := make([]webviews.AgentScopeMemoryNote, 0, len(memFiles))
			for _, f := range memFiles {
				diskRaw, rErr := webviews.ReadAgentWorkspaceMarkdown(s.state.Sources.Knowledge, agentSlug, f.RelPath)
				if rErr != nil {
					continue
				}
				if ql != "" && !strings.Contains(strings.ToLower(f.RelPath+" "+f.Name+" "+diskRaw), ql) {
					continue
				}
				catLabel := "Core memory"
				if f.Kind == "channel" {
					catLabel = "Channel memory"
				}
				href := webviews.AgentFileHref(string(agentSlug), f.RelPath)
				notes = append(notes, webviews.AgentScopeMemoryNote{
					RelPath:   f.RelPath,
					Name:      f.Name,
					Category:  catLabel,
					SizeLabel: humanDecimalBytes(uint64(len(diskRaw))), // #nosec G115 -- non-negative string length
					Href:      href,
					BodyHTML:  webviews.RenderMarkdown(diskRaw, nil),
					Risk:      webviews.RiskOf(f.Flags),
				})
			}
			stPtr := s.loadAgentState(agentSlug)
			badge, _, _ := webviews.AgentSyncBadgeOf(stPtr, len(webviews.WorkspaceAllFiles(ws)), formatRelTime)
			page.Totals = webviews.Plural(len(memFiles), "note", "notes")
			s.renderPageForRequest(w, r, "memory.html", page, webviews.MemoryPage{
				Page: page,
				V: webviews.MemoryList{
					Q:     q,
					Total: len(memFiles),
					AgentScope: &webviews.AgentScopeMemoryView{
						Slug:        string(agentSlug),
						DisplayName: ws.Config.EffectiveDisplayName(),
						Provider:    ws.Config.Provider.DisplayName(),
						ModeLabel:   "Synced backup (read-only)",
						Sync:        badge,
						DetailHref:  "/agents/" + string(agentSlug),
						Icon:        webviews.AgentProviderIcon(ws.Config.Provider),
						Total:       len(memFiles),
						Notes:       notes,
					},
					IsFiltered: q != "",
				},
			})
			return
		}
	}

	isProject := activeScope != "global"
	projectSlug := ""
	if isProject {
		projectSlug = activeScope
	}

	var (
		allNotes []catalog.MemoryPage
		hostSet  = map[string]struct{}{}
		kindSet  = map[string]struct{}{}
	)
	for _, n := range snap.Catalog.Memory {
		if !isProject {
			if !n.Scope.IsGlobal() {
				continue
			}
		} else {
			if n.Scope.IsGlobal() || n.Scope.Project.String() != activeScope {
				continue
			}
		}
		allNotes = append(allNotes, n)
		if n.Host != "" && n.Host != "all" {
			hostSet[n.Host] = struct{}{}
		}
		if lbl := n.Kind.Label(); lbl != "" {
			kindSet[lbl] = struct{}{}
		}
	}

	var hosts []webviews.Choice
	if !isProject && len(hostSet) > 0 {
		hosts = append(hosts,
			webviews.Choice{Value: "all", Label: "All hosts", Checked: hostFilter == "all"},
			webviews.Choice{Value: "shared", Label: "Shared", Checked: hostFilter == "shared"},
		)
		hostNames := make([]string, 0, len(hostSet))
		for h := range hostSet {
			hostNames = append(hostNames, h)
		}
		sort.Strings(hostNames)
		for _, h := range hostNames {
			hosts = append(hosts, webviews.Choice{Value: h, Label: h, Checked: hostFilter == h})
		}
	}

	var kinds []webviews.Choice
	if len(kindSet) > 0 {
		kinds = append(kinds, webviews.Choice{Value: "all", Label: "All", Checked: kindFilter == "all"})
		kindNames := make([]string, 0, len(kindSet))
		for k := range kindSet {
			kindNames = append(kindNames, k)
		}
		sort.Strings(kindNames)
		for _, k := range kindNames {
			kinds = append(kinds, webviews.Choice{Value: k, Label: k, Checked: kindFilter == k})
		}
	}

	page.Totals = webviews.Plural(len(allNotes), "note", "notes")
	rows := make([]webviews.MemoryRow, 0, len(allNotes))
	for _, n := range allNotes {
		if q != "" && !strings.Contains(strings.ToLower(n.Name+" "+n.Description), strings.ToLower(q)) {
			continue
		}
		if !isProject {
			if hostFilter == "shared" && n.Host != "" && n.Host != "all" {
				continue
			}
			if hostFilter != "all" && hostFilter != "shared" && n.Host != hostFilter {
				continue
			}
		}
		kLbl := n.Kind.Label()
		if kindFilter != "all" && !strings.EqualFold(kLbl, kindFilter) {
			continue
		}
		href := memoryNoteHref(n)
		claudeLocal := n.KeptBy != nil && *n.KeptBy == kernel.HarnessClaudeCode
		ackKey := (hubapi.AckTarget{Kind: hubapi.AckKindMemory, Scope: n.Scope, ClaudeLocal: claudeLocal, File: n.File}).Key()
		risk := webviews.RiskForItem(n.Flags, ackKey, href, snap.DismissedFlags)
		var srcMark *webviews.AgentMark
		if n.KeptBy != nil {
			srcMark = &webviews.AgentMark{
				Icon:  webviews.AgentMarkSVG(*n.KeptBy),
				Label: webviews.ShortHarnessName(*n.KeptBy),
			}
		}
		displayHost := ""
		if n.Host != "" && n.Host != "all" {
			displayHost = n.Host
		}
		kindClass := "plain"
		if _, isUnknown := n.Kind.(catalog.MemoryKindUnknown); isUnknown {
			kindClass = "warn"
		}
		rows = append(rows, webviews.MemoryRow{
			Name:        n.Name,
			File:        n.File,
			Href:        href,
			Description: n.Description,
			Source:      srcMark,
			Risk:        risk,
			Host:        displayHost,
			Kind:        kLbl,
			KindClass:   kindClass,
		})
	}
	var allKeptBy *webviews.AgentMark
	if len(allNotes) > 0 {
		allOutside := true
		var firstKept *kernel.HarnessKind
		for i := range allNotes {
			if allNotes[i].KeptBy == nil {
				allOutside = false
				break
			}
			if firstKept == nil {
				firstKept = allNotes[i].KeptBy
			}
		}
		if allOutside && firstKept != nil {
			allKeptBy = &webviews.AgentMark{
				Icon:  webviews.AgentMarkSVG(*firstKept),
				Label: webviews.ShortHarnessName(*firstKept) + "'s notes",
			}
		}
	}

	var outGroups []webviews.OutsideNoteGroup
	keepItems := snap.Catalog.Placements.Keep.Items
	keptCount := 0
	importableNotes := 0
	for _, pn := range snap.Outside.ProjectNotes {
		if pn.Kept {
			keptCount += len(pn.Files)
			continue
		}
		if projectSlug != "" && pn.Project != projectSlug {
			continue
		}
		var nRows []webviews.OutsideNoteRow
		for _, fName := range pn.Files {
			srcPath := filepath.Join(pn.Dir, fName)
			dstPath := filepath.Join(s.state.Sources.Knowledge, "memory", "projects", pn.Project, fName)
			noteKey := pn.Project + ":" + fName
			keepKey := catalog.KeepKey(catalog.KeepMemory, s.shortenHome(srcPath))
			if slices.Contains(keepItems, keepKey) || slices.Contains(keepItems, noteKey) {
				keptCount++
				continue
			}
			state := "new"
			lbl := ""
			if dstRaw, dErr := safefs.ReadBoundedRegular(dstPath, 1024*1024); dErr == nil {
				srcRaw, sErr := safefs.ReadBoundedRegular(srcPath, 1024*1024)
				ignoreErr(sErr)
				if string(srcRaw) == string(dstRaw) {
					state = "same"
					lbl = "Same"
				} else {
					state = "differs"
					lbl = "Differs"
					importableNotes++
				}
			} else {
				importableNotes++
			}
			nRows = append(nRows, webviews.OutsideNoteRow{
				File:  fName,
				State: state,
				Label: lbl,
				Key:   noteKey,
			})
		}
		if len(nRows) > 0 {
			outGroups = append(outGroups, webviews.OutsideNoteGroup{
				Project: pn.Project,
				Folder:  s.shortenHome(pn.Dir),
				Rows:    nRows,
			})
		}
	}

	var strayGroups []webviews.StrayNoteGroup
	if projectSlug == "" {
		for _, sn := range snap.Outside.StrayNotes {
			if sn.Kept {
				keptCount += len(sn.Files)
				continue
			}
			folderKey := filepath.Base(filepath.Dir(sn.Dir))
			if folderKey == "" || folderKey == "." || folderKey == "/" {
				folderKey = sn.Key
			}
			var sRows []webviews.StrayNoteRow
			for _, fName := range sn.Files {
				srcPath := filepath.Join(sn.Dir, fName)
				shown := s.shortenHome(srcPath)
				keepKey := catalog.KeepKey(catalog.KeepMemory, shown)
				if slices.Contains(keepItems, keepKey) || snap.Catalog.Placements.Keep.Keeps(catalog.KeepMemory, shown) {
					keptCount++
					continue
				}
				slug := strayNoteSlug(folderKey, fName, s.state.Sources.Home)
				dstPath := filepath.Join(s.state.Sources.Knowledge, "memory", slug+".md")
				state := "new"
				lbl := ""
				blocked := ""
				srcRaw, sErr := safefs.ReadBoundedRegular(srcPath, 1024*1024)
				if sErr != nil {
					state = "blocked"
					blocked = "Could not read note."
				} else if secErr := hubapi.NoSecret(fName, string(srcRaw)); secErr != nil {
					state = "blocked"
					blocked = secErr.Error()
				} else if dstRaw, dErr := safefs.ReadBoundedRegular(dstPath, 1024*1024); dErr == nil {
					if string(srcRaw) == string(dstRaw) {
						state = "same"
						lbl = "Same"
					} else {
						state = "differs"
						lbl = "Differs"
						importableNotes++
					}
				} else {
					importableNotes++
				}
				sRows = append(sRows, webviews.StrayNoteRow{
					File:    fName,
					Slug:    slug,
					State:   state,
					Label:   lbl,
					Blocked: blocked,
					Key:     keepKey,
				})
			}
			if len(sRows) > 0 {
				strayGroups = append(strayGroups, webviews.StrayNoteGroup{
					Name:   claudeProjectLabel(folderKey, s.state.Sources.Home),
					Key:    folderKey,
					Folder: s.shortenHome(sn.Dir),
					Rows:   sRows,
				})
			}
		}
	}

	remoteRows, keptRemote, importableRemote := s.buildRemoteOutsideNotes(snap, projectSlug)
	keptCount += keptRemote
	importableNotes += importableRemote

	if r.URL.Query().Get("done") == "declined" {
		page.Flash = "Declined."
	}
	isFiltered := q != "" || hostFilter != "all" || kindFilter != "all"
	listBack := "/memory"
	if isProject {
		listBack = "/memory?scope=" + url.QueryEscape(projectSlug)
	}
	s.renderPageForRequest(w, r, "memory.html", page, webviews.MemoryPage{
		Page: page,
		V: webviews.MemoryList{
			Q:          q,
			Select:     selectMode && !isProject,
			SelectHref: "/memory?select=1",
			Back:       listBack,
			Project:    projectSlug,
			Total:      len(allNotes),
			Hosts:      hosts,
			Kinds:      kinds,
			KeptBy:     allKeptBy,
			Rows:       rows,
			IsFiltered: isFiltered,
		},
		Dream: s.buildDreamView(),
		From:  s.proposalsSectionFor(r.Header, "note", "/memory"),
		Outside: webviews.OutsideMemoryView{
			Project:    projectSlug,
			Importable: importableNotes,
			Kept:       keptCount,
			Groups:     outGroups,
			Stray:      strayGroups,
			Remote:     remoteRows,
		},
	})
}

func claudeProjectLabel(folderKey, home string) string {
	for _, marker := range []string{
		"-Projects-", "-projects-", "-Code-", "-code-",
		"-Repos-", "-repos-", "-Workspaces-", "-workspaces-",
		"-workspace-", "-src-", "-dev-",
	} {
		if idx := strings.LastIndex(folderKey, marker); idx >= 0 {
			if rest := folderKey[idx+len(marker):]; rest != "" {
				return rest
			}
		}
	}
	var prefix strings.Builder
	for _, r := range home {
		if r == '/' || r == '.' {
			prefix.WriteByte('-')
		} else {
			prefix.WriteRune(r)
		}
	}
	if p := prefix.String() + "-"; strings.HasPrefix(folderKey, p) {
		if rest := strings.TrimPrefix(folderKey, p); rest != "" {
			return rest
		}
	}
	for _, root := range []string{"-home-", "-Users-"} {
		if strings.HasPrefix(folderKey, root) {
			after := strings.TrimPrefix(folderKey, root)
			if _, rest, ok := strings.Cut(after, "-"); ok && rest != "" {
				return rest
			}
		}
	}
	return folderKey
}

func slugifyNotePart(raw string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(raw) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func strayNoteSlug(folderKey, file, home string) string {
	label := claudeProjectLabel(folderKey, home)
	labelSlug := slugifyNotePart(label)
	stem := strings.TrimSuffix(file, ".md")
	stemSlug := slugifyNotePart(stem)
	var combined string
	switch {
	case labelSlug != "" && stemSlug != "":
		if stemSlug == labelSlug || strings.HasPrefix(stemSlug, labelSlug+"-") {
			combined = stemSlug
		} else {
			combined = labelSlug + "-" + stemSlug
		}
	case labelSlug != "":
		combined = labelSlug
	case stemSlug != "":
		combined = stemSlug
	default:
		combined = "stray-note"
	}
	if len(combined) > 64 {
		combined = combined[:64]
	}
	combined = strings.TrimRight(combined, "-")
	if sl, err := kernel.NewSlug(combined); err == nil {
		return sl.String()
	}
	return "stray-note"
}

func (s *Server) buildRemoteOutsideNotes(snap *hubapi.Snapshot, projectSlug string) ([]webviews.RemoteOutsideNoteRow, int, int) {
	if s.state == nil || s.state.Writer == nil {
		return nil, 0, 0
	}
	keepItems := snap.Catalog.Placements.Keep.Items
	waiting := dedupePendingProposals(s.state.Writer.Proposals.Waiting())
	type seenKey struct {
		machine string
		shown   string
	}
	seen := make(map[seenKey]bool)
	var rows []webviews.RemoteOutsideNoteRow
	keptCount := 0
	importable := 0

	for _, cl := range s.state.Writer.Clients.List() {
		if cl.Report == nil || strings.EqualFold(cl.Machine, s.state.HubName) {
			continue
		}
		machineLower := strings.ToLower(cl.Machine)
		for _, note := range cl.Report.MemoryOutside {
			noteProj := ""
			if note.Project != nil {
				noteProj = note.Project.String()
			}
			if projectSlug != "" && noteProj != projectSlug {
				continue
			}
			keepKey := catalog.RemoteKeepKey(catalog.KeepMemory, cl.Machine, note.Shown)
			if slices.Contains(keepItems, keepKey) {
				keptCount++
				continue
			}
			sk := seenKey{machine: machineLower, shown: note.Shown}
			if seen[sk] {
				continue
			}
			seen[sk] = true

			var matchedProp *hubapi.StoredProposal
			for i := range waiting {
				p := &waiting[i]
				if p.Proposal.Kind != catalog.ProposalNote || p.ClientID != cl.ID {
					continue
				}
				if p.Proposal.Found == note.Shown {
					matchedProp = p
					break
				}
			}
			if matchedProp == nil {
				for i := range waiting {
					p := &waiting[i]
					if p.Proposal.Kind != catalog.ProposalNote || p.ClientID != cl.ID {
						continue
					}
					pProj := ""
					if p.Proposal.Project != nil {
						pProj = p.Proposal.Project.String()
					}
					if pProj == noteProj && len(p.Proposal.Files) > 0 && p.Proposal.Files[0].Path == note.File {
						matchedProp = p
						break
					}
				}
			}

			var destRel string
			if noteProj != "" {
				destRel = fmt.Sprintf("memory/projects/%s/%s", noteProj, note.File)
			} else {
				slug := strayNoteSlug(note.FolderKey, note.File, s.state.Sources.Home)
				destRel = fmt.Sprintf("memory/%s.md", slug)
			}
			storeBytes, sErr := safefs.ReadBoundedRegular(filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(destRel)), 1024*1024)
			hasStore := sErr == nil

			var state, noteMsg, propID string
			if note.HasSecret || (note.Blocked != nil && *note.Blocked != "") {
				msg := "Holds what looks like a secret; secrets never go in git. Remove the secret first"
				if note.Blocked != nil && *note.Blocked != "" {
					msg = *note.Blocked
				}
				state = "blocked"
				noteMsg = strings.ReplaceAll(msg+".", "..", ".")
			} else if matchedProp != nil {
				var incoming []byte
				if dec, dErr := matchedProp.DecodeFiles(); dErr == nil && len(dec) > 0 {
					incoming = dec[0].Data
				}
				if hasStore && incoming != nil {
					if string(storeBytes) == string(incoming) {
						continue
					}
					state = "differs"
					noteMsg = fmt.Sprintf("Mixtape has another copy at %s. Review the proposal from %s above.", destRel, cl.Machine)
					propID = matchedProp.ID
				} else {
					state = "new"
					noteMsg = fmt.Sprintf("Staged from %s. Import copies it into %s and syncs it to your machines.", cl.Machine, destRel)
					propID = matchedProp.ID
					importable++
				}
			} else if hasStore {
				state = "same"
				noteMsg = fmt.Sprintf("Mixtape already has a note at %s.", destRel)
			} else {
				state = "pending"
				noteMsg = fmt.Sprintf("Waiting for %s to stage this note on its next check-in.", cl.Machine)
			}

			scopeLabel := "Global"
			if noteProj != "" {
				scopeLabel = noteProj
			} else if note.FolderKey != "" {
				scopeLabel = claudeProjectLabel(note.FolderKey, s.state.Sources.Home) + " → Global"
			}
			rows = append(rows, webviews.RemoteOutsideNoteRow{
				File:       note.File,
				Machine:    cl.Machine,
				ScopeLabel: scopeLabel,
				Shown:      note.Shown,
				State:      state,
				Note:       noteMsg,
				ProposalID: propID,
				KeepKey:    keepKey,
			})
		}
	}

	sort.Slice(rows, func(i, j int) bool {
		mi, mj := strings.ToLower(rows[i].Machine), strings.ToLower(rows[j].Machine)
		if mi != mj {
			return mi < mj
		}
		if rows[i].File != rows[j].File {
			return rows[i].File < rows[j].File
		}
		return rows[i].Shown < rows[j].Shown
	})
	return rows, keptCount, importable
}

func (s *Server) handleMemoryDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	scopeParam := strings.TrimSpace(r.URL.Query().Get("scope"))
	var note *catalog.MemoryPage
	memSet := make(map[string]struct{}, len(snap.Catalog.Memory))
	var backlinks []string
	for i := range snap.Catalog.Memory {
		m := &snap.Catalog.Memory[i]
		memSet[m.Name] = struct{}{}
		if m.Name == name {
			if note == nil || (scopeParam != "" && !m.Scope.IsGlobal() && m.Scope.Project.String() == scopeParam) {
				note = m
			}
		} else {
			for _, l := range m.Links {
				if l == name {
					backlinks = append(backlinks, m.Name)
					break
				}
			}
		}
	}
	sort.Strings(backlinks)
	if note == nil {
		s.handleNotFound(w, r)
		return
	}
	href := memoryNoteHref(*note)
	page := s.buildPage(r.Header, "/memory", name, snap, "global", false)
	page.BackHref = "/memory"
	if !note.Scope.IsGlobal() {
		page.BackHref = "/memory?scope=" + url.QueryEscape(note.Scope.Project.String())
	}
	page.IsDetail = true
	page.Flash = editFlashFromQuery(r.URL.Query())
	isOutsideNote := note.KeptBy != nil
	if page.SignedIn && !isOutsideNote {
		if note.Scope.IsGlobal() {
			page.EditHref = "/memory/" + name + "/edit"
		} else {
			page.EditHref = "/memory/" + name + "/edit?scope=" + url.QueryEscape(note.Scope.Project.String())
		}
	}
	var importAction *webviews.MemoryImport
	var srcMark *webviews.AgentMark
	if isOutsideNote {
		sc := scopeParam
		if sc == "" && !note.Scope.IsGlobal() {
			sc = note.Scope.Project.String()
		}
		importAction = &webviews.MemoryImport{
			Key:        note.File,
			Scope:      sc,
			SigninHref: webauth.SignInHref(r.URL.RequestURI()),
		}
		srcMark = &webviews.AgentMark{
			Icon:  webviews.AgentMarkSVG(*note.KeptBy),
			Label: webviews.ShortHarnessName(*note.KeptBy),
		}
	}
	raw := string(note.Body.Raw())
	claudeLocal := note.KeptBy != nil && *note.KeptBy == kernel.HarnessClaudeCode
	ackKey := (hubapi.AckTarget{Kind: hubapi.AckKindMemory, Scope: note.Scope, ClaudeLocal: claudeLocal, File: note.File}).Key()
	risk := webviews.RiskForItem(note.Flags, ackKey, href, snap.DismissedFlags)
	links := make([]webviews.LinkRow, 0, len(note.Links))
	for _, l := range note.Links {
		_, exists := memSet[l]
		links = append(links, webviews.LinkRow{Name: l, Exists: exists})
	}
	signinHref := ""
	if !page.SignedIn && page.CanSignIn && !isOutsideNote {
		signinHref = webauth.SignInHref(r.URL.RequestURI())
	}
	s.renderPage(w, "memory_page.html", webviews.MemoryDetailPage{
		Page: page,
		V: webviews.MemoryDetail{
			Name:        note.Name,
			File:        note.File,
			CopySlug:    note.Name,
			Description: note.Description,
			BodyHTML:    webviews.RenderMarkdown(raw, memSet),
			RawMarkdown: raw,
			Risk:        risk,
			Source:      srcMark,
			Kind:        note.Kind.Label(),
			Host:        note.Host,
			Path:        s.shortenHome(note.Path),
			Import:      importAction,
			SigninHref:  signinHref,
			CanDelete:   !isOutsideNote,
			Links:       links,
			Backlinks:   backlinks,
		},
	})
}

func (s *Server) resolveMemoryRelPath(name string) (string, string, bool) {
	if strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") || name == "" {
		return "", "", false
	}
	if cat, err := s.state.Catalog(); err == nil && cat != nil {
		for _, n := range cat.Memory {
			if n.Name == name && n.File != "" {
				rel := filepath.ToSlash(filepath.Clean(n.File))
				if !strings.HasPrefix(rel, "..") && !strings.HasPrefix(rel, "/") {
					return rel, filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel)), true
				}
			}
		}
	}
	rel := "memory/" + name + ".md"
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	if _, err := os.Stat(full); err == nil { // #nosec G703 -- name validated under Knowledge/memory
		return rel, full, true
	}
	return "", "", false
}

func (s *Server) handleEditMemoryPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	if strings.HasPrefix(name, "agent:") || strings.HasPrefix(strings.TrimSpace(r.URL.Query().Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	rel, full, ok := s.resolveMemoryRelPath(name)
	if !ok {
		s.handleNotFound(w, r)
		return
	}
	raw, err := safefs.ReadBoundedRegular(full, 1024*1024)
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	base, _, hashErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, rel)
	ignoreErr(hashErr)
	frame := s.frameOrEmpty()
	href := "/memory/" + name
	page := s.buildFramePage(r.Header, "/memory", "Edit "+name, frame)
	page.BackHref = href
	syncOn := page.Sync != nil && page.Sync.On()
	s.renderPage(w, "edit.html", webviews.EditPage{
		Page:       page,
		Shown:      s.shortenHome(full),
		Base:       base,
		Back:       href,
		Text:       string(raw),
		Note:       s.editorNoteForRepo(catalog.RepoKnowledge{}, syncOn),
		SendOnSave: syncOn,
		Preview:    true,
	})
}

func (s *Server) handleSaveMemoryPage(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerEditForm(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if strings.HasPrefix(name, "agent:") || strings.HasPrefix(strings.TrimSpace(form.Get("scope")), "agent:") || strings.HasPrefix(strings.TrimSpace(r.URL.Query().Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	rel, full, okRel := s.resolveMemoryRelPath(name)
	if !okRel {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Memory note not found.")
		return
	}
	text := form.Get("text")
	base := form.Get("base")
	href := "/memory/" + name
	if curRaw, rErr := safefs.ReadBoundedRegular(full, 1024*1024); rErr == nil {
		curHash, _, hErr := hubapi.FileSHA256Hash(s.state.Sources.Knowledge, rel)
		ignoreErr(hErr)
		if base != "" && curHash != "" && base != curHash {
			frame := s.frameOrEmpty()
			page := s.buildFramePage(r.Header, "/memory", "Edit "+name, frame)
			page.BackHref = href
			syncOn := page.Sync != nil && page.Sync.On()
			s.renderPageStatus(w, http.StatusConflict, "edit.html", webviews.EditPage{
				Page:       page,
				Shown:      s.shortenHome(full),
				Base:       curHash,
				Back:       href,
				Text:       text,
				Error:      "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
				Note:       s.editorNoteForRepo(catalog.RepoKnowledge{}, syncOn),
				SendOnSave: syncOn,
				Preview:    true,
			})
			return
		}
		if text == string(curRaw) {
			s.finishEditSave(w, r, href, "", catalog.RepoKnowledge{})
			return
		}
	}
	if sErr := hubapi.NoSecret(name+".md", text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	outcome, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Edit memory " + name + " in Mixtape",
	}}, func() error {
		return safefs.WriteAtomicPath(full, []byte(text), 0o644)
	})
	if cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishEditSave(w, r, href, outcome.SHA, catalog.RepoKnowledge{})
}

func (s *Server) handleMemoryDuplicate(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if strings.HasPrefix(name, "agent:") || strings.HasPrefix(strings.TrimSpace(form.Get("scope")), "agent:") || strings.HasPrefix(strings.TrimSpace(r.URL.Query().Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	rel, src, okRel := s.resolveMemoryRelPath(name)
	if !okRel {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Memory note not found.")
		return
	}
	raw, err := safefs.ReadBoundedRegular(src, 1024*1024)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Memory note not found.")
		return
	}
	dstName := strings.TrimSpace(form.Get("new_name"))
	if dstName == "" {
		dstName = name + "-copy"
	}
	if _, sErr := kernel.NewSlug(dstName); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Memory note name must be a lowercase slug.")
		return
	}
	dstDir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))
	dstRel := dstDir + "/" + dstName + ".md"
	dst := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(dstRel))
	if _, statErr := os.Stat(dst); statErr == nil { // #nosec G703 -- dstName validated as slug under Knowledge/memory
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "A memory note with that name already exists.")
		return
	}
	body := string(raw)
	if strings.HasPrefix(body, "---\n") {
		if endIdx := strings.Index(body[4:], "\n---"); endIdx >= 0 {
			fm := body[4 : 4+endIdx]
			rest := body[4+endIdx:]
			lines := strings.Split(fm, "\n")
			for i, l := range lines {
				if strings.HasPrefix(strings.TrimSpace(l), "name:") {
					lines[i] = "name: " + dstName
					break
				}
			}
			body = "---\n" + strings.Join(lines, "\n") + rest
		}
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{dstRel},
		Message: fmt.Sprintf("Duplicate memory %s as %s in Mixtape", name, dstName),
	}}, func() error {
		return safefs.WriteAtomicPath(dst, []byte(body), 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/memory/"+dstName)
}

func (s *Server) handleMemoryDelete(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if strings.HasPrefix(name, "agent:") || strings.HasPrefix(strings.TrimSpace(form.Get("scope")), "agent:") || strings.HasPrefix(strings.TrimSpace(r.URL.Query().Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	rel, full, okRel := s.resolveMemoryRelPath(name)
	if !okRel {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Memory note not found.")
		return
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Delete memory " + name + " in Mixtape",
	}}, func() error {
		return os.Remove(full) // #nosec G703 -- rel validated under Knowledge
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/memory")
}

func (s *Server) handleMemoryConfirm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	back := r.URL.Query().Get("back")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") {
		back = "/memory"
	}
	files := r.URL.Query()["f"]
	if len(files) == 0 {
		for _, n := range r.URL.Query()["note"] {
			if n != "" {
				files = append(files, "memory/"+n+".md")
			}
		}
	}
	noteNameByFile := make(map[string]string, len(snap.Catalog.Memory))
	for _, n := range snap.Catalog.Memory {
		if n.File != "" {
			noteNameByFile[filepath.ToSlash(filepath.Clean(n.File))] = n.Name
		}
	}
	var targets []webviews.MemoryConfirmTarget
	seen := make(map[string]struct{})
	for _, rawF := range files {
		rel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rawF)))
		if rel == "" || strings.HasPrefix(rel, "..") || strings.HasPrefix(rel, "/") || !strings.HasPrefix(rel, "memory/") {
			continue
		}
		if _, dup := seen[rel]; dup {
			continue
		}
		seen[rel] = struct{}{}
		full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
		if _, statErr := os.Stat(full); statErr != nil { // #nosec G703 -- rel validated under Knowledge/memory
			continue
		}
		name := noteNameByFile[rel]
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
		}
		targets = append(targets, webviews.MemoryConfirmTarget{Name: name, File: rel})
	}
	countLabel := webviews.Plural(len(targets), "note", "notes")
	page := s.buildPage(r.Header, "/memory", "Delete "+countLabel+"?", snap, "global", false)
	page.BackHref = back
	errMsg := ""
	if len(targets) == 0 {
		errMsg = "No memory notes chosen."
	}
	s.renderPage(w, "memory_confirm.html", webviews.MemoryConfirmPage{
		Page:    page,
		Back:    back,
		Targets: targets,
		Button:  "Delete " + countLabel,
		Error:   errMsg,
	})
}

func (s *Server) handleMemoryBulk(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if strings.HasPrefix(strings.TrimSpace(form.Get("scope")), "agent:") || strings.HasPrefix(strings.TrimSpace(r.URL.Query().Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	for _, rawF := range form["f"] {
		cleaned := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rawF)))
		if strings.HasPrefix(cleaned, "workspaces/") || cleaned == "workspaces" {
			s.refuseAgentScopeWrite(w, r)
			return
		}
	}
	back := form.Get("back")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") {
		back = "/memory"
	}
	files := form["f"]
	if len(files) == 0 {
		for _, n := range form["note"] {
			if n != "" {
				files = append(files, "memory/"+n+".md")
			}
		}
	}
	var rels []string
	var fulls []string
	var names []string
	seen := make(map[string]struct{})
	for _, rawF := range files {
		rel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rawF)))
		if rel == "" || strings.HasPrefix(rel, "..") || strings.HasPrefix(rel, "/") || !strings.HasPrefix(rel, "memory/") {
			continue
		}
		if _, dup := seen[rel]; dup {
			continue
		}
		full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
		if _, statErr := os.Stat(full); statErr != nil { // #nosec G703 -- rel validated under Knowledge/memory
			continue
		}
		seen[rel] = struct{}{}
		rels = append(rels, rel)
		fulls = append(fulls, full)
		names = append(names, strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel)))
	}
	if len(rels) == 0 {
		if wantsJSON(r.Header) {
			writeJSONError(w, http.StatusBadRequest, "Choose at least one note first.")
			return
		}
		http.Redirect(w, r, back, http.StatusSeeOther) // #nosec G710 -- safeBackPath enforces relative internal path
		return
	}
	if form.Get("confirmed") != "1" {
		q := url.Values{}
		for _, rel := range rels {
			q.Add("f", rel)
		}
		q.Set("back", back)
		confirmURL := "/memory/confirm?" + q.Encode()
		if wantsJSON(r.Header) {
			writeJSON(w, http.StatusOK, hubapi.NewDone(confirmURL, false, nil))
			return
		}
		http.Redirect(w, r, confirmURL, http.StatusSeeOther) // #nosec G710 -- internal relative route with url.Values encoding
		return
	}
	msg := fmt.Sprintf("Delete %d memory notes in Mixtape", len(rels))
	if len(rels) == 1 && len(names) == 1 {
		msg = "Delete memory " + names[0] + " in Mixtape"
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   rels,
		Message: msg,
	}}, func() error {
		for _, full := range fulls {
			if err := os.Remove(full); err != nil && !os.IsNotExist(err) { // #nosec G703 -- rel validated under Knowledge/memory
				return err
			}
		}
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, back)
}

func memoryNoteHref(n catalog.MemoryPage) string {
	if n.Scope.IsGlobal() {
		return "/memory/" + n.Name
	}
	return "/memory/" + n.Name + "?scope=" + url.QueryEscape(n.Scope.Project.String())
}

func isTruthyFormValue(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

func parseDreamBoolField(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "on", "true":
		return true, true
	case "0", "off", "false":
		return false, true
	default:
		return false, false
	}
}

func (s *Server) handleSaveDreamMemory(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if strings.HasPrefix(strings.TrimSpace(form.Get("scope")), "agent:") || strings.HasPrefix(strings.TrimSpace(r.URL.Query().Get("scope")), "agent:") {
		s.refuseAgentScopeWrite(w, r)
		return
	}
	s.saveDreamFormValues(w, r, form, sessKey, "/memory#dreaming")
}

func (s *Server) handleSaveDreamSettings(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	s.saveDreamFormValues(w, r, form, sessKey, "/settings#dreaming")
}

func parseDreamScopeField(raw string, current dream.ScopeMode, label string) (dream.ScopeMode, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return current, ""
	}
	mode, ok := dream.ParseScopeMode(trimmed)
	if !ok {
		return current, fmt.Sprintf("%s mode must be Off, Suggest, or On.", label)
	}
	return mode, ""
}

func (s *Server) saveDreamFormValues(w http.ResponseWriter, r *http.Request, form url.Values, sessKey, defaultNext string) {
	wantEnabled, validBool := parseDreamBoolField(form.Get("enabled"))
	if !validBool {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Dreaming must be on or off.")
		return
	}

	prev := hubapi.ReadDreamConfig(s.state.Sources.Knowledge)
	next := prev
	if wantEnabled {
		verified := s.state.Writer.Auth.IsVerified(sessKey) ||
			s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmDream)
		if !verified {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with your passkey to turn on or change Dreaming.")
			return
		}
		next.Enabled = true

		if rawCad := strings.TrimSpace(form.Get("cadence")); rawCad != "" {
			cad, okCad := dream.ParseCadence(rawCad)
			if !okCad {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Pick a valid Dreaming schedule.")
				return
			}
			next.Cadence = cad
		}
		if rawThresh := strings.TrimSpace(form.Get("session_threshold")); rawThresh != "" {
			n, pErr := strconv.ParseUint(rawThresh, 10, 32)
			if pErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Session count must be a whole number.")
				return
			}
			next.SessionThreshold = uint32(n)
		}
		if rawDeep := strings.TrimSpace(form.Get("deep_interval_days")); rawDeep != "" {
			n, pErr := strconv.ParseUint(rawDeep, 10, 32)
			if pErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Deep audit interval must be a whole number of days.")
				return
			}
			next.DeepIntervalDays = uint32(n)
		}

		paired := s.state.Writer.Clients.List()
		findPaired := func(name string) (string, bool) {
			for _, cl := range paired {
				if strings.EqualFold(cl.Machine, name) {
					return cl.Machine, true
				}
			}
			return "", false
		}
		isFullUpdate := strings.TrimSpace(form.Get("update")) == "1"

		rawMachine := strings.TrimSpace(form.Get("machine"))
		switch {
		case rawMachine == "__none__" || (isFullUpdate && rawMachine == ""):
			next.Machine = nil
		case rawMachine == "":
			if prev.Machine != nil {
				if matched, found := findPaired(*prev.Machine); found {
					mCopy := matched
					next.Machine = &mCopy
				} else {
					next.Machine = nil
				}
			}
		default:
			matched, found := findPaired(rawMachine)
			if !found {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Pick a paired machine for Dreaming.")
				return
			}
			mCopy := matched
			next.Machine = &mCopy
		}

		rawAgent := strings.TrimSpace(form.Get("agent"))
		switch {
		case rawAgent == "__none__" || (isFullUpdate && rawAgent == ""):
			next.Agent = nil
		case rawAgent == "":
			next.Agent = prev.Agent
		default:
			if rawAgent == "claude" {
				rawAgent = "claude-code"
			}
			a, okA := dream.ParseAgent(rawAgent)
			if !okA {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Pick a supported Dreaming agent.")
				return
			}
			next.Agent = &a
		}

		var scMsg string
		if next.Scopes.Memory, scMsg = parseDreamScopeField(form.Get("scope_memory"), prev.Scopes.Memory, "Memory"); scMsg != "" {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, scMsg)
			return
		}
		if next.Scopes.Instructions, scMsg = parseDreamScopeField(form.Get("scope_instructions"), prev.Scopes.Instructions, "Instructions"); scMsg != "" {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, scMsg)
			return
		}
		if next.Scopes.Skills, scMsg = parseDreamScopeField(form.Get("scope_skills"), prev.Scopes.Skills, "Skills"); scMsg != "" {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, scMsg)
			return
		}
	} else {
		// Stopping is always 1-click without passkey re-verification; keep saved choices.
		next.Enabled = false
	}

	if vErr := next.Validate(); vErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, vErr.Error())
		return
	}
	if _, err := hubapi.SaveDreamConfig(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), next, prev.Enabled); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	back := strings.TrimSpace(form.Get("back"))
	if back == "" {
		back = defaultNext
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleImportNote(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(form.Get("key"))
	proj, fName, has := strings.Cut(key, ":")
	if !has || proj == "" || fName == "" || strings.Contains(fName, "/") || strings.Contains(fName, "..") {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid note key.")
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	var srcPath string
	ownIndex := false
	for _, pn := range snap.Outside.ProjectNotes {
		if pn.Project == proj && slices.Contains(pn.Files, fName) {
			srcPath = filepath.Join(pn.Dir, fName)
			ownIndex = slices.Contains(pn.Files, "index.md")
			break
		}
	}
	if srcPath == "" {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Outside note not found.")
		return
	}
	raw, rErr := safefs.ReadBoundedRegular(srcPath, 1024*1024)
	if rErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Could not read note.")
		return
	}
	if sErr := hubapi.NoSecret(fName, string(raw)); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
		return
	}
	dstRel := fmt.Sprintf("memory/projects/%s/%s", proj, fName)
	dstFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(dstRel))
	nextURL := "/memory?done=notes"
	if sc := strings.TrimSpace(form.Get("scope")); sc != "" && sc != "global" {
		nextURL = "/memory?scope=" + url.QueryEscape(sc) + "&done=notes"
	}
	if existingRaw, exErr := safefs.ReadBoundedRegular(dstFull, 1024*1024); exErr == nil {
		if bytes.Equal(existingRaw, raw) {
			s.finishSave(w, r, nextURL)
			return
		}
		if !isTruthyFormValue(form.Get("replace")) {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("Mixtape has another %s for %s. Use this machine's copy, or keep Mixtape's and remove this one by hand.", fName, proj))
			return
		}
	} else if !errors.Is(exErr, os.ErrNotExist) {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Could not check existing note.")
		return
	}
	paths := []string{dstRel}
	var indexRel string
	var indexData []byte
	if !ownIndex {
		idxRel := fmt.Sprintf("memory/projects/%s/%s", proj, "index.md")
		idxFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(idxRel))
		var existing *string
		if cur, cErr := safefs.ReadBoundedRegular(idxFull, 1024*1024); cErr == nil {
			sCur := string(cur)
			existing = &sCur
		}
		updated := store.NotesIndex(existing, proj, s.state.HubName, []string{fName})
		if existing == nil || *existing != updated {
			indexRel = idxRel
			indexData = []byte(updated)
			paths = append(paths, idxRel)
		}
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   paths,
		Message: fmt.Sprintf("Bring %s's note %s into Mixtape", proj, fName),
	}}, func() error {
		if mkErr := os.MkdirAll(filepath.Dir(dstFull), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree memory dir
			return mkErr
		}
		if wErr := safefs.WriteAtomicPath(dstFull, raw, 0o644); wErr != nil {
			return wErr
		}
		if indexRel != "" {
			idxFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(indexRel))
			return safefs.WriteAtomicPath(idxFull, indexData, 0o644)
		}
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, nextURL)
}

func (s *Server) handleImportStrayNote(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(form.Get("key"))
	if key == "" {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid stray note key.")
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	var srcPath, folderKey, fName string
	for _, sn := range snap.Outside.StrayNotes {
		fk := filepath.Base(filepath.Dir(sn.Dir))
		if fk == "" || fk == "." || fk == "/" {
			fk = sn.Key
		}
		for _, candidate := range sn.Files {
			p := filepath.Join(sn.Dir, candidate)
			kKey := catalog.KeepKey(catalog.KeepMemory, s.shortenHome(p))
			if key == kKey || key == fk+":"+candidate {
				srcPath = p
				folderKey = fk
				fName = candidate
				break
			}
		}
		if srcPath != "" {
			break
		}
	}
	if srcPath == "" {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Outside note not found.")
		return
	}
	raw, rErr := safefs.ReadBoundedRegular(srcPath, 1024*1024)
	if rErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Could not read note.")
		return
	}
	if sErr := hubapi.NoSecret(fName, string(raw)); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, sErr.Error())
		return
	}
	slug := strayNoteSlug(folderKey, fName, s.state.Sources.Home)
	dstRel := fmt.Sprintf("memory/%s.md", slug)
	dstFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(dstRel))
	if existingRaw, exErr := safefs.ReadBoundedRegular(dstFull, 1024*1024); exErr == nil {
		if bytes.Equal(existingRaw, raw) {
			s.finishSave(w, r, "/memory?done=imported")
			return
		}
		if !isTruthyFormValue(form.Get("replace")) {
			s.writeForbiddenOrJSON(w, r, http.StatusConflict, fmt.Sprintf("Mixtape already has a Global note memory/%s.md. Use this machine's copy, or keep Mixtape's.", slug))
			return
		}
	} else if !errors.Is(exErr, os.ErrNotExist) {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Could not check existing note.")
		return
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{dstRel},
		Message: fmt.Sprintf("Bring stray note %s into Global memory", fName),
	}}, func() error {
		if mkErr := os.MkdirAll(filepath.Dir(dstFull), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree memory dir
			return mkErr
		}
		return safefs.WriteAtomicPath(dstFull, raw, 0o644)
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, "/memory?done=imported")
}

func (s *Server) handleImportAllNotes(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	scopeProj := strings.TrimSpace(form.Get("scope"))
	keepItems := snap.Catalog.Placements.Keep.Items
	type noteWrite struct {
		rel  string
		data []byte
	}
	var batch []noteWrite
	var paths []string
	planned := make(map[string]bool)
	var approvedPropIDs []string

	for _, pn := range snap.Outside.ProjectNotes {
		if pn.Kept {
			continue
		}
		if scopeProj != "" && pn.Project != scopeProj {
			continue
		}
		ownIndex := slices.Contains(pn.Files, "index.md")
		var importedForProj []string
		for _, fName := range pn.Files {
			if strings.Contains(fName, "/") || strings.Contains(fName, "..") {
				continue
			}
			srcPath := filepath.Join(pn.Dir, fName)
			keepKey := catalog.KeepKey(catalog.KeepMemory, s.shortenHome(srcPath))
			if slices.Contains(keepItems, keepKey) {
				continue
			}
			raw, rErr := safefs.ReadBoundedRegular(srcPath, 1024*1024)
			if rErr != nil {
				continue
			}
			if hubapi.NoSecret(fName, string(raw)) != nil {
				continue
			}
			dstRel := fmt.Sprintf("memory/projects/%s/%s", pn.Project, fName)
			dstFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(dstRel))
			if cur, cErr := safefs.ReadBoundedRegular(dstFull, 1024*1024); cErr == nil && string(cur) == string(raw) {
				continue
			}
			if planned[dstRel] {
				continue
			}
			planned[dstRel] = true
			batch = append(batch, noteWrite{rel: dstRel, data: raw})
			paths = append(paths, dstRel)
			importedForProj = append(importedForProj, fName)
		}
		if len(importedForProj) > 0 && !ownIndex {
			idxRel := fmt.Sprintf("memory/projects/%s/%s", pn.Project, "index.md")
			idxFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(idxRel))
			var existing *string
			if cur, cErr := safefs.ReadBoundedRegular(idxFull, 1024*1024); cErr == nil {
				sCur := string(cur)
				existing = &sCur
			}
			updated := store.NotesIndex(existing, pn.Project, s.state.HubName, importedForProj)
			if existing == nil || *existing != updated {
				batch = append(batch, noteWrite{rel: idxRel, data: []byte(updated)})
				paths = append(paths, idxRel)
			}
		}
	}

	if scopeProj == "" {
		for _, sn := range snap.Outside.StrayNotes {
			if sn.Kept {
				continue
			}
			folderKey := filepath.Base(filepath.Dir(sn.Dir))
			if folderKey == "" || folderKey == "." || folderKey == "/" {
				folderKey = sn.Key
			}
			for _, fName := range sn.Files {
				if strings.Contains(fName, "/") || strings.Contains(fName, "..") {
					continue
				}
				srcPath := filepath.Join(sn.Dir, fName)
				shown := s.shortenHome(srcPath)
				keepKey := catalog.KeepKey(catalog.KeepMemory, shown)
				if slices.Contains(keepItems, keepKey) || snap.Catalog.Placements.Keep.Keeps(catalog.KeepMemory, shown) {
					continue
				}
				raw, rErr := safefs.ReadBoundedRegular(srcPath, 1024*1024)
				if rErr != nil {
					continue
				}
				if hubapi.NoSecret(fName, string(raw)) != nil {
					continue
				}
				slug := strayNoteSlug(folderKey, fName, s.state.Sources.Home)
				dstRel := fmt.Sprintf("memory/%s.md", slug)
				dstFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(dstRel))
				if _, dErr := safefs.ReadBoundedRegular(dstFull, 1024*1024); dErr == nil {
					continue
				}
				if planned[dstRel] {
					continue
				}
				planned[dstRel] = true
				batch = append(batch, noteWrite{rel: dstRel, data: raw})
				paths = append(paths, dstRel)
			}
		}
	}

	if s.state.Writer != nil {
		remoteRows, _, _ := s.buildRemoteOutsideNotes(snap, scopeProj)
		waiting := s.state.Writer.Proposals.Waiting()
		byID := make(map[string]hubapi.StoredProposal, len(waiting))
		for _, p := range waiting {
			byID[p.ID] = p
		}
		for _, rr := range remoteRows {
			if rr.State != "new" || rr.ProposalID == "" {
				continue
			}
			prop, okP := byID[rr.ProposalID]
			if !okP {
				continue
			}
			files, fErr := prop.DecodeFiles()
			if fErr != nil || len(files) == 0 {
				continue
			}
			data := files[0].Data
			if hubapi.NoSecret(rr.File, string(data)) != nil {
				continue
			}
			var dstRel string
			if prop.Proposal.Project != nil {
				dstRel = fmt.Sprintf("memory/projects/%s/%s", prop.Proposal.Project.String(), rr.File)
			} else {
				folderKey := ""
				if parts := strings.Split(strings.TrimPrefix(rr.Shown, "~/"), "/"); len(parts) >= 4 && parts[0] == ".claude" && parts[1] == "projects" {
					folderKey = parts[2]
				}
				if folderKey != "" {
					dstRel = fmt.Sprintf("memory/%s.md", strayNoteSlug(folderKey, rr.File, s.state.Sources.Home))
				} else {
					name := prop.Proposal.Name
					if !strings.HasSuffix(name, ".md") {
						name += ".md"
					}
					dstRel = "memory/" + name
				}
			}
			dstFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(dstRel))
			if _, dErr := safefs.ReadBoundedRegular(dstFull, 1024*1024); dErr == nil {
				continue
			}
			if planned[dstRel] {
				continue
			}
			planned[dstRel] = true
			batch = append(batch, noteWrite{rel: dstRel, data: data})
			paths = append(paths, dstRel)
			approvedPropIDs = append(approvedPropIDs, prop.ID)
		}
	}

	if len(batch) > 0 {
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.state.Sources.Knowledge,
			Paths:   paths,
			Message: "Import memory notes into Mixtape",
		}}, func() error {
			for _, nw := range batch {
				dstFull := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(nw.rel))
				if mkErr := os.MkdirAll(filepath.Dir(dstFull), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree memory dir
					return mkErr
				}
				if wErr := safefs.WriteAtomicPath(dstFull, nw.data, 0o644); wErr != nil {
					return wErr
				}
			}
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		if s.state.Writer != nil {
			for _, pid := range approvedPropIDs {
				ignoreErr(s.state.Writer.Proposals.MarkDecided(pid, catalog.ProposalApproved, "Approved", nowUnix()))
			}
		}
	}
	back := "/memory?done=notes"
	if scopeProj != "" {
		back = "/memory?scope=" + url.QueryEscape(scopeProj) + "&done=notes"
	}
	s.finishSave(w, r, back)
}

// ---------------------------------------------------------------- Proposals

func stripFrontmatter(text string) string {
	if !strings.HasPrefix(text, "---\n") {
		return text
	}
	end := strings.Index(text[4:], "\n---")
	if end < 0 {
		return text
	}
	rest := text[4+end+4:]
	rest = strings.TrimPrefix(rest, "\r")
	rest = strings.TrimPrefix(rest, "\n")
	return rest
}

func editSkillInnerPath(target *hubapi.EditTargetRepo, p string) (string, bool) {
	if rest, ok := strings.CutPrefix(p, "skills/"); ok {
		_, inner, has := strings.Cut(rest, "/")
		return inner, has && inner != ""
	}
	if rest, ok := strings.CutPrefix(p, ".agents/skills/"); ok {
		_, inner, has := strings.Cut(rest, "/")
		return inner, has && inner != ""
	}
	if target != nil && target.Repo == "public-skills" {
		_, inner, has := strings.Cut(p, "/")
		return inner, has && inner != ""
	}
	return "", false
}

// proposalEditHasScripts reports whether a ProposalEdit carries any executable,
// script, auto-starting, or hook file (matching Rust proposal_review::edit_has_scripts).
func proposalEditHasScripts(prop hubapi.StoredProposal) bool {
	if prop.Proposal.Kind != catalog.ProposalEdit {
		return false
	}
	for _, f := range prop.Proposal.Files {
		if f.Executable ||
			strings.HasPrefix(f.Path, "hooks/") ||
			strings.HasPrefix(f.Path, ".agents/hooks/") ||
			catalog.IsScriptPath(f.Path) {
			return true
		}
		if inner, ok := editSkillInnerPath(prop.EditTarget, f.Path); ok {
			if catalog.IsScriptPath(inner) || harness.StartsByItself(strings.Split(inner, "/")) {
				return true
			}
		}
	}
	return false
}

// proposalNeedsConfirmGrant reports whether approving prop requires a single-use
// passkey confirmation grant bound to approve_proposal:<id>.
func proposalNeedsConfirmGrant(prop hubapi.StoredProposal) bool {
	switch prop.Proposal.Kind {
	case catalog.ProposalHook, catalog.ProposalSkill:
		return true
	case catalog.ProposalEdit:
		return proposalEditHasScripts(prop)
	case catalog.ProposalSubagent, catalog.ProposalNote, catalog.ProposalInstruction:
		return false
	default:
		return false
	}
}

// proposalProvenanceLabel returns the human-readable origin label for a proposal
// matching v0.1.4 proposal_review::provenance_label.
func proposalProvenanceLabel(p hubapi.StoredProposal) string {
	if p.IsAgent() {
		if app, ok := strings.CutPrefix(p.Machine, "oauth:"); ok {
			return "Agent via " + app
		}
		if p.Machine != "" {
			return "Agent on " + p.Machine
		}
		return "Agent"
	}
	return p.Machine
}

// buildHookProposalDetails parses a staged hook proposal's manifest, checks
// whether hooks/<slug>/hook.toml already exists in Knowledge, computes file
// diffs against the live hook when editing, and returns a non-nil
// HookProposalDetails plus fallback description and any blocking error.
func (s *Server) buildHookProposalDetails(p hubapi.StoredProposal, files []hubapi.DecodedProposalFile, decodeErr error) (*webviews.HookProposalDetails, string, string) {
	details := &webviews.HookProposalDetails{
		Provenance: proposalProvenanceLabel(p),
	}
	if decodeErr != nil {
		return details, "", "Proposal files could not be decoded."
	}
	slug, slugErr := kernel.NewSlug(p.Proposal.Name)
	if slugErr != nil {
		return details, "", "Hook name isn't a valid slug."
	}

	var (
		liveRoot *safefs.Root
		blocked  string
	)
	if s.state != nil && s.state.Sources.Knowledge != "" {
		hooksRoot := filepath.Join(s.state.Sources.Knowledge, store.HooksDir)
		candDir := filepath.Join(hooksRoot, string(slug))
		if store.IsRealDir(hooksRoot) && store.IsRealDir(candDir) {
			if root, rErr := safefs.OpenRootNoSymlinkAncestors(candDir); rErr == nil {
				if _, mErr := root.ReadFileCapped(store.HookManifestName, store.MaxHookBytes); mErr == nil {
					details.IsEdit = true
					liveRoot = root
				} else {
					ignoreErr(root.Close())
				}
			}
		}
	}
	if liveRoot != nil {
		defer func() { ignoreErr(liveRoot.Close()) }()
	}
	if p.HookBase != nil && *p.HookBase != "" {
		details.IsEdit = true
		if liveRoot == nil {
			blocked = fmt.Sprintf("hooks/%s no longer exists in Mixtape.", slug)
		} else if cur, rErr := store.ReadHook(s.state.Sources.Knowledge, slug); rErr != nil {
			blocked = rErr.Error()
		} else if cur.Base != *p.HookBase {
			blocked = fmt.Sprintf("hooks/%s changed since this proposal was staged. Reject it and ask again, or edit the hook directly.", slug)
		}
	}

	var (
		manifestBytes []byte
		hasManifest   bool
	)
	fileByPath := make(map[string]hubapi.DecodedProposalFile, len(files))
	for _, f := range files {
		if pErr := catalog.CheckProposalPath(f.Path); pErr != nil && blocked == "" {
			blocked = pErr.Error()
		}
		fileByPath[f.Path] = f
		if f.Path == store.HookManifestName {
			manifestBytes = f.Data
			hasManifest = true
		}
	}
	if !hasManifest {
		return details, "", "The hook proposal has no hook.toml."
	}
	if !utf8.Valid(manifestBytes) {
		return details, "", "hook.toml isn't valid UTF-8."
	}
	manifest, mErr := store.ParseHookManifest(string(manifestBytes))
	if mErr != nil {
		return details, "", fmt.Sprintf("hook.toml isn't valid: %v", mErr)
	}

	details.IsCustom = manifest.IsCustom()
	details.Event = webviews.HookWhenLabel(manifest)
	details.EventID = webviews.HookWhenIDs(manifest)
	details.Run = manifest.Run
	if manifest.Matcher != nil && strings.TrimSpace(*manifest.Matcher) != "" {
		details.Matcher = strings.TrimSpace(*manifest.Matcher)
	} else if manifest.HasToolEvent() {
		details.Matcher = "Any tool"
	}
	if manifest.Timeout != nil {
		details.Timeout = fmt.Sprintf("%ds", *manifest.Timeout)
	} else {
		details.Timeout = "Default"
	}
	if len(manifest.Harnesses) == 0 {
		details.Harnesses = webviews.HookHarnessesDefaultLabel(manifest)
	} else {
		details.Harnesses = webviews.JoinNames(manifest.Harnesses)
	}
	if len(manifest.Machines) == 0 {
		details.Machines = "All machines"
	} else {
		details.Machines = strings.Join(manifest.Machines, ", ")
	}

	if details.IsEdit && liveRoot != nil {
		for _, f := range files {
			if !utf8.Valid(f.Data) || catalog.CheckProposalPath(f.Path) != nil {
				continue
			}
			oldBytes, rErr := liveRoot.ReadFileCapped(f.Path, int64(catalog.ProposalMaxBytes))
			var oldText string
			isNew := false
			switch {
			case rErr == nil:
				if bytes.Equal(oldBytes, f.Data) || !utf8.Valid(oldBytes) {
					continue
				}
				oldText = string(oldBytes)
			case errors.Is(rErr, os.ErrNotExist):
				isNew = true
			default:
				continue
			}
			diffLines := interleavedLineDiff(oldText, string(f.Data))
			added, removed := 0, 0
			for _, ln := range diffLines {
				switch ln.Class {
				case "add":
					added++
				case "del":
					removed++
				}
			}
			if added == 0 && removed == 0 {
				continue
			}
			details.Diffs = append(details.Diffs, webviews.ProposalDiffBlock{
				Path:    f.Path,
				IsNew:   isNew,
				Added:   added,
				Removed: removed,
				Lines:   diffLines,
			})
		}
	}

	if blocked == "" {
		if rErr := store.CheckHookRun(manifest.Run); rErr != nil {
			blocked = rErr.Error()
		} else if scriptFile, hasScript := fileByPath[manifest.Run]; !hasScript {
			blocked = fmt.Sprintf("The hook proposal is missing its script %s.", manifest.Run)
		} else if !utf8.Valid(scriptFile.Data) {
			blocked = fmt.Sprintf("%s isn't valid UTF-8.", manifest.Run)
		} else if sErr := store.CheckHookScript(string(scriptFile.Data)); sErr != nil {
			blocked = sErr.Error()
		}
	}
	return details, manifest.Description, blocked
}

func summarizeInstructionProposal(text string) string {
	clean := strings.TrimSpace(stripFrontmatter(text))
	if clean == "" {
		return ""
	}
	lines := strings.Split(clean, "\n")
	nonEmpty := 0
	firstLine := ""
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		nonEmpty++
		if firstLine == "" {
			t = strings.TrimLeft(t, "#>-* ")
			t = stripInlineMarkdown(t)
			if utf8.RuneCountInString(t) > 56 {
				r := []rune(t)
				t = strings.TrimSpace(string(r[:55])) + "…"
			}
			firstLine = t
		}
	}
	if firstLine == "" {
		return webviews.Plural(nonEmpty, "line", "lines")
	}
	return fmt.Sprintf("%s · %s", webviews.Plural(nonEmpty, "line", "lines"), firstLine)
}

func proposalDedupeKey(p hubapi.StoredProposal, files []hubapi.DecodedProposalFile) string {
	h := sha256.New()
	var lenBuf [8]byte
	writeBytes := func(b []byte) {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(b)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write(b)
	}
	writeStr := func(s string) {
		writeBytes([]byte(s))
	}
	writeBool := func(v bool) {
		if v {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}

	writeStr(string(p.Proposal.Kind))
	writeStr(p.Machine)
	writeStr(p.Proposal.Name)
	writeStr(p.Proposal.Found)
	if p.Proposal.Project != nil {
		writeBool(true)
		writeStr(string(*p.Proposal.Project))
	} else {
		writeBool(false)
	}
	if p.EditTarget != nil {
		writeBool(true)
		writeStr(p.EditTarget.Repo)
		writeStr(string(p.EditTarget.Project))
	} else {
		writeBool(false)
	}
	if p.HookBase != nil {
		writeBool(true)
		writeStr(*p.HookBase)
	} else {
		writeBool(false)
	}
	writeBool(p.IsAgent())

	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(files)))
	_, _ = h.Write(lenBuf[:])
	for _, f := range files {
		writeStr(f.Path)
		writeBytes(f.Data)
		writeBool(f.Executable)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// dedupePendingProposals sorts waiting proposals newest-first and collapses
// identical duplicates (same kind, machine, name, found path, project, edit
// target, hook base, agent origin, and decoded file paths/contents/exec bits).
// Used consistently by Home notices and section proposal lists so waiting counts
// always match rendered rows.
func dedupePendingProposals(waiting []hubapi.StoredProposal) []hubapi.StoredProposal {
	if len(waiting) == 0 {
		return nil
	}
	sorted := make([]hubapi.StoredProposal, len(waiting))
	copy(sorted, waiting)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].ReceivedAt > sorted[j].ReceivedAt
	})
	out := make([]hubapi.StoredProposal, 0, len(sorted))
	seen := make(map[string]struct{}, len(sorted))
	for _, p := range sorted {
		files, dErr := p.DecodeFiles()
		if dErr == nil {
			dKey := proposalDedupeKey(p, files)
			if _, dup := seen[dKey]; dup {
				continue
			}
			seen[dKey] = struct{}{}
		}
		out = append(out, p)
	}
	return out
}

func (s *Server) proposalsSectionFor(_ http.Header, filterKind, back string) webviews.ProposalsSection {
	if s.state == nil || s.state.Writer == nil {
		return webviews.ProposalsSection{All: filterKind == "", Back: back}
	}
	waiting := dedupePendingProposals(s.state.Writer.Proposals.Waiting())
	rows := make([]webviews.ProposalRow, 0, len(waiting))
	want := strings.ToLower(filterKind)
	if want == "memory" {
		want = "note"
	}
	var globalAgentsText string
	if raw, rErr := safefs.ReadBoundedRegular(filepath.Join(s.state.Sources.Knowledge, "AGENTS.md"), int64(catalog.ProposalMaxBytes)); rErr == nil && utf8.Valid(raw) {
		globalAgentsText = string(raw)
	}
	for _, p := range waiting {
		kindStr := string(p.Proposal.Kind)
		if want != "" && !strings.EqualFold(kindStr, want) {
			continue
		}
		var codeFiles []webviews.ProposalCodeFile
		var diffs []webviews.ProposalDiffBlock
		var binaryFiles []string
		var flags []scan.Flag
		var previewHTML template.HTML
		var hookDetails *webviews.HookProposalDetails
		blocked := ""
		title := p.Proposal.Name
		desc := ""
		if p.Summary != nil {
			desc = *p.Summary
		}
		dest := ""
		project := ""
		scopeLabel := "Global"
		same := false
		hasScripts := proposalEditHasScripts(p)
		if p.Proposal.Project != nil && *p.Proposal.Project != "" {
			project = string(*p.Proposal.Project)
			scopeLabel = project
		}
		files, dErr := p.DecodeFiles()
		if dErr == nil {
			several := len(files) > 1
			for _, f := range files {
				if p.Proposal.Kind == catalog.ProposalSkill {
					if f.Executable || catalog.IsScriptPath(f.Path) || harness.StartsByItself(strings.Split(f.Path, "/")) {
						hasScripts = true
					}
				}
				if !utf8.Valid(f.Data) {
					binaryFiles = append(binaryFiles, f.Path)
					continue
				}
				for _, fl := range scan.Scan(string(f.Data), scan.FormatOf(f.Path)) {
					if several {
						fl = fl.InFile(f.Path)
					}
					flags = append(flags, fl)
				}
			}
			switch p.Proposal.Kind {
			case catalog.ProposalNote:
				fileName := p.Proposal.Name + ".md"
				if len(files) > 0 && files[0].Path != "" {
					fileName = filepath.Base(files[0].Path)
				}
				title = fileName
				if project != "" {
					dest = filepath.ToSlash(filepath.Join("memory", "projects", project, fileName))
				} else {
					dest = filepath.ToSlash(filepath.Join("memory", fileName))
				}
				if len(files) > 0 && utf8.Valid(files[0].Data) {
					text := string(files[0].Data)
					if desc == "" {
						desc = extractFrontmatterDesc(text)
					}
					previewHTML = webviews.RenderMarkdown(stripFrontmatter(text), nil)
				}
			case catalog.ProposalSubagent:
				title = p.Proposal.Name + ".md"
				dest = filepath.ToSlash(filepath.Join("agents", title))
				if len(files) > 0 && utf8.Valid(files[0].Data) {
					text := string(files[0].Data)
					if desc == "" {
						desc = extractFrontmatterDesc(text)
					}
					previewHTML = webviews.RenderMarkdown(stripFrontmatter(text), nil)
				}
			case catalog.ProposalSkill:
				dest = filepath.ToSlash(filepath.Join("skills", p.Proposal.Name))
				for _, f := range files {
					if !utf8.Valid(f.Data) {
						continue
					}
					text := string(f.Data)
					if strings.EqualFold(f.Path, "SKILL.md") {
						if desc == "" {
							desc = extractFrontmatterDesc(text)
						}
						previewHTML = webviews.RenderMarkdown(stripFrontmatter(text), nil)
						continue
					}
					codeFiles = append(codeFiles, webviews.ProposalCodeFile{Path: f.Path, Text: text})
				}
			case catalog.ProposalHook:
				dest = filepath.ToSlash(filepath.Join("hooks", p.Proposal.Name))
				for _, f := range files {
					if !utf8.Valid(f.Data) {
						continue
					}
					codeFiles = append(codeFiles, webviews.ProposalCodeFile{Path: f.Path, Text: string(f.Data)})
				}
			case catalog.ProposalInstruction:
				dest = "AGENTS.md (merged)"
				fileName := "AGENTS.md"
				if len(files) > 0 && files[0].Path != "" {
					fileName = files[0].Path
				}
				if hk, kErr := kernel.ParseHarnessKind(p.Proposal.Name); kErr == nil {
					title = fmt.Sprintf("%s · %s", webviews.ShortHarnessName(hk), fileName)
				} else if len(files) > 0 && files[0].Path != "" {
					title = files[0].Path
				}
				if len(files) > 0 && utf8.Valid(files[0].Data) {
					text := string(files[0].Data)
					previewHTML = webviews.RenderMarkdown(stripFrontmatter(text), nil)
					if desc == "" {
						desc = summarizeInstructionProposal(text)
					}
					if globalAgentsText != "" && harness.Contained(text, globalAgentsText, func(string) bool { return false }) {
						same = true
					}
				}
			case catalog.ProposalEdit:
				for _, f := range files {
					if !utf8.Valid(f.Data) {
						continue
					}
					text := string(f.Data)
					if dest == "" {
						dest = f.Path
					}
					codeFiles = append(codeFiles, webviews.ProposalCodeFile{Path: f.Path, Text: text})
					lines := strings.Split(text, "\n")
					diffLines := make([]webviews.DiffLine, 0, len(lines))
					for _, ln := range lines {
						diffLines = append(diffLines, webviews.DiffLine{Class: "add", Text: "+" + ln})
					}
					diffs = append(diffs, webviews.ProposalDiffBlock{
						Path:  f.Path,
						IsNew: true,
						Added: len(lines),
						Lines: diffLines,
					})
				}
			}
		}
		if p.Proposal.Kind == catalog.ProposalHook {
			if dest == "" {
				dest = filepath.ToSlash(filepath.Join("hooks", p.Proposal.Name))
			}
			var hookDesc string
			hookDetails, hookDesc, blocked = s.buildHookProposalDetails(p, files, dErr)
			if desc == "" {
				desc = hookDesc
			}
		}
		foundStr := p.Proposal.Found
		if foundStr == "" {
			foundStr = formatDay(p.ReceivedAt)
		}
		receivedLbl := ""
		if p.ReceivedAt > 0 {
			receivedLbl = formatRelTime(p.ReceivedAt)
		}
		rows = append(rows, webviews.ProposalRow{
			ID:            p.ID,
			Title:         title,
			Description:   desc,
			Kind:          kindStr,
			Machine:       p.Machine,
			Project:       project,
			ScopeLabel:    scopeLabel,
			Found:         foundStr,
			ReceivedLabel: receivedLbl,
			Dest:          dest,
			PreviewHTML:   previewHTML,
			Code:          codeFiles,
			Diffs:         diffs,
			Binary:        binaryFiles,
			Risk:          webviews.RiskOf(flags),
			HasScripts:    hasScripts,
			Same:          same,
			IsAgent:       p.IsAgent(),
			NeedsTap:      proposalNeedsConfirmGrant(p),
			Blocked:       blocked,
			Hook:          hookDetails,
		})
	}
	return webviews.ProposalsSection{
		All:  filterKind == "",
		Back: back,
		Rows: rows,
	}
}

func (s *Server) handleProposalsPage(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/proposals", "From machines", frame)
	s.renderPage(w, "proposals.html", webviews.ProposalsPage{
		Page: page,
		From: s.proposalsSectionFor(r.Header, "", "/proposals"),
	})
}

func (s *Server) handleProposalApprove(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	var mode hubapi.HookApproveMode
	switch strings.TrimSpace(form.Get("mode")) {
	case "", "enable":
		mode = hubapi.ApproveModeEnable
	case "paused":
		mode = hubapi.ApproveModePaused
	default:
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Choose Approve & Enable or Approve Paused.")
		return
	}
	id := r.PathValue("id")
	if prop, exists := s.state.Writer.Proposals.Get(id); exists && prop.State == catalog.ProposalWaiting && proposalNeedsConfirmGrant(prop) {
		if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmApprovePrefix+id) {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to approve this proposal.")
			return
		}
	}
	if _, _, err := hubapi.ApproveProposalWithMode(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), id, mode); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/proposals"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleProposalDecline(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := hubapi.DeclineProposal(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), id, form.Get("note")); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	back := webauth.SafeNext(form.Get("back"))
	if back == "" || back == "/" {
		back = "/proposals"
	}
	pathPart, fragPart, hasFrag := strings.Cut(back, "#")
	if !hasFrag && pathPart == "/memory" {
		fragPart = "from-machines"
		hasFrag = true
	}
	sep := "?"
	if strings.Contains(pathPart, "?") {
		sep = "&"
	}
	target := pathPart + sep + "done=declined"
	if hasFrag {
		target += "#" + fragPart
	}
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, hubapi.NewDone(target, false, nil))
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- internal relative route via SafeNext
}

func (s *Server) handleEditRedirect(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimLeft(r.PathValue("rest"), "/")
	if rest == "" || strings.ContainsAny(rest, "\\\r\n") {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	target := webauth.SafeNext("/" + rest + "/edit")
	http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- SafeNext constrains target to same-origin relative path
}
