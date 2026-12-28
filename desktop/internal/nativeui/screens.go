package nativeui

import (
	"image"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gioui.org/io/clipboard"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"

	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

// ScreenCallbacks wires user interactions from declarative coreui.Screen rendering back to the app controller.
type ScreenCallbacks struct {
	OnNavigate     func(route string)
	OnSearch       func(query string)
	OnAction       func(act coreui.Action, secretField string, secretBytes []byte)
	OnOpenExternal func(url string)
	OnBoardReply   func(machineID, threadID, message string)
	IsTipDismissed func(key string) bool
	OnDismissTip   func(key string)
	OnToast        func(msg string)
}

const maxSavedRouteStates = 32

type screenViewState struct {
	scrollPos       layout.Position
	rowExpanded     map[string]bool
	sectionFolded   map[string]bool
	sectionFoldInit map[string]bool
	rowsFolded      map[string]bool
	rowsFoldInit    map[string]bool
	pageShown       map[string]int
	searchText      string
	lastUsed        uint64
}

// ScreenRenderer holds reusable widget state across frames for rendering any declarative coreui.Screen.
type ScreenRenderer struct {
	ScreenSeq uint64

	scroll              ScrollList
	backClick           widget.Clickable
	search              SearchInput
	tabs                SegmentedControl
	board               WorkBoardState
	lastScreenK         string
	lastRoute           string
	lastSearchQuery     string
	searchCleared       bool
	pendingRestoreRoute string
	routeStates         map[string]screenViewState
	routeStateSeq       uint64
	tipDismissClick     widget.Clickable
	tipCopyClick        widget.Clickable
	tipCopiedUntil      time.Time
	localDismissed      map[string]bool

	clicks               map[string]*widget.Clickable
	inputs               map[string]*TextInput
	codeEditors          map[string]*CodeEditor
	toggles              map[string]*widget.Bool
	rowToggles           map[string]*widget.Bool
	checkboxes           map[string]*widget.Bool
	segments             map[string]*SegmentedControl
	disclosures          map[string]*CollapsibleDisclosure
	popovers             map[string]*InfoPopover
	mdViews              map[string]*MarkdownView
	diffStates           map[string]*diffViewState
	dirty                map[string]bool
	sectionFolded        map[string]bool
	sectionFoldInit      map[string]bool
	rowsFolded           map[string]bool
	rowsFoldInit         map[string]bool
	pageShown            map[string]int
	rowExpanded          map[string]bool
	pickerOpen           map[string]bool
	overflowMenuOpen     string
	overflowDismissClick widget.Clickable
	selectMode           bool
	selectedRows         map[string]bool
}

type diffViewState struct {
	list      ScrollList
	screenKey string
	hunksPtr  *coreui.DiffHunk
	hunksLen  int
	lines     []string
}

func (sr *ScreenRenderer) ensureMaps() {
	if sr.clicks == nil {
		sr.clicks = make(map[string]*widget.Clickable)
		sr.inputs = make(map[string]*TextInput)
		sr.codeEditors = make(map[string]*CodeEditor)
		sr.toggles = make(map[string]*widget.Bool)
		sr.rowToggles = make(map[string]*widget.Bool)
		sr.checkboxes = make(map[string]*widget.Bool)
		sr.segments = make(map[string]*SegmentedControl)
		sr.disclosures = make(map[string]*CollapsibleDisclosure)
		sr.popovers = make(map[string]*InfoPopover)
		sr.mdViews = make(map[string]*MarkdownView)
		sr.diffStates = make(map[string]*diffViewState)
		sr.dirty = make(map[string]bool)
		sr.sectionFolded = make(map[string]bool)
		sr.sectionFoldInit = make(map[string]bool)
		sr.rowsFolded = make(map[string]bool)
		sr.rowsFoldInit = make(map[string]bool)
		sr.pageShown = make(map[string]int)
		sr.rowExpanded = make(map[string]bool)
		sr.pickerOpen = make(map[string]bool)
		sr.selectedRows = make(map[string]bool)
		sr.localDismissed = make(map[string]bool)
		sr.routeStates = make(map[string]screenViewState)
	}
	if sr.routeStates == nil {
		sr.routeStates = make(map[string]screenViewState)
	}
}

func cloneBoolMap(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func cloneIntMap(src map[string]int) map[string]int {
	dst := make(map[string]int, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func isPrimaryTabRoute(route string) bool {
	clean := strings.TrimSpace(route)
	if idx := strings.IndexAny(clean, "?#"); idx >= 0 {
		clean = clean[:idx]
	}
	for _, r := range coreui.CanonicalRoutes {
		if clean == r.Path {
			return true
		}
	}
	return false
}

// PrepareBackNavigation marks the next route transition to targetRoute as a Back navigation
// so its saved scroll position, expanded rows, section folds, pagination, and filter are restored.
func (sr *ScreenRenderer) PrepareBackNavigation(targetRoute string) {
	sr.pendingRestoreRoute = strings.TrimSpace(targetRoute)
}

func (sr *ScreenRenderer) saveRouteState(route string) {
	if route == "" {
		return
	}
	sr.ensureMaps()
	sr.routeStateSeq++
	sr.routeStates[route] = screenViewState{
		scrollPos:       sr.scroll.Position,
		rowExpanded:     cloneBoolMap(sr.rowExpanded),
		sectionFolded:   cloneBoolMap(sr.sectionFolded),
		sectionFoldInit: cloneBoolMap(sr.sectionFoldInit),
		rowsFolded:      cloneBoolMap(sr.rowsFolded),
		rowsFoldInit:    cloneBoolMap(sr.rowsFoldInit),
		pageShown:       cloneIntMap(sr.pageShown),
		searchText:      sr.search.Editor.Text(),
		lastUsed:        sr.routeStateSeq,
	}
	for len(sr.routeStates) > maxSavedRouteStates {
		var oldestKey string
		var oldestSeq uint64
		first := true
		for k, st := range sr.routeStates {
			if first || st.lastUsed < oldestSeq {
				oldestKey = k
				oldestSeq = st.lastUsed
				first = false
			}
		}
		if oldestKey == "" {
			break
		}
		delete(sr.routeStates, oldestKey)
	}
}

func (sr *ScreenRenderer) restoreRouteState(route string) bool {
	st, ok := sr.routeStates[route]
	if !ok {
		return false
	}
	sr.routeStateSeq++
	st.lastUsed = sr.routeStateSeq
	sr.routeStates[route] = st

	sr.scroll.Position = st.scrollPos
	sr.scroll.StopMomentum()
	sr.rowExpanded = cloneBoolMap(st.rowExpanded)
	sr.sectionFolded = cloneBoolMap(st.sectionFolded)
	sr.sectionFoldInit = cloneBoolMap(st.sectionFoldInit)
	sr.rowsFolded = cloneBoolMap(st.rowsFolded)
	sr.rowsFoldInit = cloneBoolMap(st.rowsFoldInit)
	sr.pageShown = cloneIntMap(st.pageShown)
	sr.search.Editor.SetText(st.searchText)
	return true
}

func isTechnicalField(f coreui.Field) bool {
	if f.Kind == coreui.FieldSecret || f.Kind == coreui.FieldCode {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(f.Name)) {
	case "domain", "key", "name", "slug", "command", "url", "endpoint", "token":
		return true
	default:
		return false
	}
}

// ResetForScreen resets per-screen form widget state when navigating to a new route or refreshing content.
func (sr *ScreenRenderer) ResetForScreen(scr coreui.Screen) {
	sr.ensureMaps()
	var keyStr string
	if sr.ScreenSeq > 0 {
		keyStr = scr.Route + "|seq:" + strconv.FormatUint(sr.ScreenSeq, 10)
	} else {
		keyStr = scr.Route + "|" + strconv.FormatInt(scr.GeneratedAtUnix, 10)
	}
	if keyStr == sr.lastScreenK {
		return
	}
	routeChanged := sr.lastRoute != scr.Route
	sr.lastScreenK = keyStr

	if routeChanged {
		if sr.lastRoute != "" {
			sr.saveRouteState(sr.lastRoute)
		}
		clear(sr.clicks)
		clear(sr.inputs)
		clear(sr.codeEditors)
		clear(sr.toggles)
		clear(sr.rowToggles)
		clear(sr.checkboxes)
		clear(sr.segments)
		clear(sr.disclosures)
		clear(sr.popovers)
		clear(sr.mdViews)
		clear(sr.diffStates)
		clear(sr.dirty)
		clear(sr.sectionFolded)
		clear(sr.sectionFoldInit)
		clear(sr.rowsFolded)
		clear(sr.rowsFoldInit)
		clear(sr.pageShown)
		clear(sr.rowExpanded)
		clear(sr.pickerOpen)
		sr.overflowMenuOpen = ""
		sr.selectMode = false
		clear(sr.selectedRows)
		sr.searchCleared = false
		sr.lastSearchQuery = scr.SearchQuery

		shouldRestore := (sr.pendingRestoreRoute != "" && sr.pendingRestoreRoute == scr.Route) || isPrimaryTabRoute(scr.Route)
		sr.pendingRestoreRoute = ""
		if !shouldRestore || !sr.restoreRouteState(scr.Route) {
			sr.scroll.Position = layout.Position{}
			sr.scroll.StopMomentum()
			sr.search.Editor.SetText(scr.SearchQuery)
		}
		sr.lastRoute = scr.Route
	} else if scr.SearchQuery != sr.lastSearchQuery {
		sr.lastSearchQuery = scr.SearchQuery
		sr.searchCleared = false
		sr.search.Editor.SetText(scr.SearchQuery)
	}

	syncSections := func(secs []coreui.Section) {
		for _, sec := range secs {
			sr.syncSectionState(sec, routeChanged)
		}
	}
	syncSections(scr.Sections)
	syncSections(scr.Aside)

	if scr.Board != nil {
		sr.syncBoardState(scr.Board, scr.CountLabel)
	}
}

func (sr *ScreenRenderer) syncSectionState(sec coreui.Section, routeChanged bool) {
	if sec.Collapsible && !sr.sectionFoldInit[sec.ID] {
		sr.sectionFoldInit[sec.ID] = true
		sr.sectionFolded[sec.ID] = sec.Collapsed
	}
	if sec.RowsCollapsibleTitle != "" && !sr.rowsFoldInit[sec.ID] {
		sr.rowsFoldInit[sec.ID] = true
		sr.rowsFolded[sec.ID] = sec.RowsDefaultCollapsed
	}
	if sec.PageLimit > 0 {
		if _, ok := sr.pageShown[sec.ID]; !ok {
			sr.pageShown[sec.ID] = sec.PageLimit
		}
	}
	for _, r := range sec.Rows {
		if r.Toggle != nil {
			tk := sec.ID + ":rowtoggle:" + r.ID
			tg, exists := sr.rowToggles[tk]
			if !exists {
				tg = &widget.Bool{Value: r.Toggle.Checked}
				sr.rowToggles[tk] = tg
			} else {
				tg.Value = r.Toggle.Checked
			}
		}
		if r.Details != nil {
			for _, nested := range r.Details.Sections {
				sr.syncSectionState(nested, routeChanged)
			}
		}
	}
	if sec.Form != nil {
		sr.syncFormState(sec.Form, routeChanged)
	}
}

func (sr *ScreenRenderer) syncFormState(form *coreui.Form, routeChanged bool) {
	for _, f := range form.Fields {
		fk := form.ID + ":" + f.Name
		switch f.Kind {
		case coreui.FieldCode, coreui.FieldTextarea:
			ed, exists := sr.codeEditors[fk]
			if !exists {
				ed = &CodeEditor{}
				ed.SetContent(f.Label, f.Value)
				sr.codeEditors[fk] = ed
			} else if routeChanged || !ed.Dirty {
				ed.SetContent(f.Label, f.Value)
			}
		case coreui.FieldToggle:
			val := f.Value == "true" || f.Value == "1" || f.Value == "on"
			tg, exists := sr.toggles[fk]
			if !exists {
				tg = &widget.Bool{Value: val}
				sr.toggles[fk] = tg
			} else if routeChanged || !sr.dirty[fk] {
				tg.Value = val
			}
		case coreui.FieldCheckboxes:
			selectedSet := make(map[string]bool, len(f.Values))
			for _, v := range f.Values {
				selectedSet[v] = true
			}
			for _, opt := range f.Options {
				ck := fk + ":" + opt.Value
				cb, exists := sr.checkboxes[ck]
				if !exists {
					cb = &widget.Bool{Value: selectedSet[opt.Value]}
					sr.checkboxes[ck] = cb
				} else if routeChanged || !sr.dirty[fk] {
					cb.Value = selectedSet[opt.Value]
				}
			}
		case coreui.FieldSegmented, coreui.FieldSelect:
			seg, exists := sr.segments[fk]
			if !exists {
				seg = &SegmentedControl{}
				sr.segments[fk] = seg
			}
			if !exists || routeChanged || !sr.dirty[fk] {
				for i, opt := range f.Options {
					if opt.Value == f.Value {
						seg.Selected = i
						break
					}
				}
			}
		case coreui.FieldSecret:
			// Write-only secret input: NEVER pre-populate or echo any existing value.
			if _, exists := sr.inputs[fk]; !exists {
				ti := &TextInput{Placeholder: f.Placeholder, Masked: true, Mono: true}
				ti.Editor.SingleLine = true
				sr.inputs[fk] = ti
			}
		case coreui.FieldText:
			mono := isTechnicalField(f)
			ti, exists := sr.inputs[fk]
			if !exists {
				ti = &TextInput{Placeholder: f.Placeholder, ReadOnly: f.ReadOnly, Mono: mono}
				ti.Editor.SingleLine = true
				ti.Editor.SetText(f.Value)
				sr.inputs[fk] = ti
			} else if routeChanged || f.ReadOnly || !sr.dirty[fk] {
				ti.ReadOnly = f.ReadOnly
				ti.Mono = mono
				ti.Editor.SetText(f.Value)
			}
		default:
			mono := isTechnicalField(f)
			ti, exists := sr.inputs[fk]
			if !exists {
				ti = &TextInput{Placeholder: f.Placeholder, ReadOnly: f.ReadOnly, Mono: mono}
				ti.Editor.SingleLine = true
				ti.Editor.SetText(f.Value)
				sr.inputs[fk] = ti
			} else if routeChanged || f.ReadOnly || !sr.dirty[fk] {
				ti.ReadOnly = f.ReadOnly
				ti.Mono = mono
				ti.Editor.SetText(f.Value)
			}
		}
	}
}

func convertCoreBoardMessages(in []coreui.BoardMessage) []BoardMessage {
	if len(in) == 0 {
		return nil
	}
	out := make([]BoardMessage, 0, len(in))
	for _, m := range in {
		role := "Agent"
		if strings.EqualFold(m.Role, "user") || strings.EqualFold(m.Role, "you") {
			role = "You"
		} else if m.Author != "" {
			role = m.Author
		}
		var preview *BoardHTMLPreview
		if m.HTMLPreviewURL != "" {
			preview = &BoardHTMLPreview{
				Title:   "Interactive HTML Preview",
				Summary: "Open this sandboxed HTML render in your browser.",
				URL:     m.HTMLPreviewURL,
			}
		}
		out = append(out, BoardMessage{
			Role:      role,
			Timestamp: formatClockUnix(m.TimestampUnix),
			Blocks:    m.Markdown,
			Preview:   preview,
		})
	}
	return out
}

func (sr *ScreenRenderer) syncBoardState(b *coreui.BoardScreen, countLabel string) {
	if b == nil {
		return
	}
	var tabCounts [3]int
	activeTab := BoardNeedsYou
	for _, t := range b.Tabs {
		switch t.ID {
		case "needs":
			tabCounts[BoardNeedsYou] = t.Count
			if t.Active {
				activeTab = BoardNeedsYou
			}
		case "running":
			tabCounts[BoardRunning] = t.Count
			if t.Active {
				activeTab = BoardRunning
			}
		case "done":
			tabCounts[BoardDone] = t.Count
			if t.Active {
				activeTab = BoardDone
			}
		}
	}
	sr.board.Tab = activeTab
	sr.board.SelectedID = b.SelectedID
	sr.board.SelectedProject = b.SelectedProject
	sr.board.SelectedMachine = b.SelectedMachine
	sr.board.ProjectOptions = b.ProjectOptions
	sr.board.MachineOptions = b.MachineOptions
	sr.board.RunningGroups = b.RunningGroups
	sr.board.RecentResults = b.RecentResults
	sr.board.Machines = b.Machines
	sr.board.ReplyPlaceholder = b.ReplyPlaceholder
	sr.board.CountLabel = countLabel
	sr.board.TabCounts = tabCounts
	sr.board.HasTabCounts = true

	threads := make([]BoardThread, 0, len(b.Threads))
	for _, th := range b.Threads {
		tone := ledToneFromCore(th.StatusTone)
		bt := BoardThread{
			ID:      th.ID,
			Title:   th.Title,
			Project: th.Project,
			Machine: th.Machine,
			Updated: formatRelativeUnix(th.UpdatedUnix),
			Tab:     activeTab,
			Tone:    tone,
			Status:  th.Status,
			Badges:  th.Badges,
		}
		if b.Reader != nil && (b.Reader.ThreadID == th.ID || (b.SelectedID == th.ID && b.Reader.Title == th.Title)) {
			bt.MachineID = b.Reader.MachineID
			bt.Branch = b.Reader.Branch
			bt.PRURL = b.Reader.PRURL
			bt.Kind = b.Reader.Kind
			bt.RemoteActionsEnabled = b.Reader.RemoteActionsEnabled
			bt.Actions = b.Reader.Actions
			bt.Messages = convertCoreBoardMessages(b.Reader.Messages)
			bt.EarlierMessages = convertCoreBoardMessages(b.Reader.EarlierMessages)
			if len(bt.Messages) > 0 && sr.board.optimisticMsgs != nil {
				delete(sr.board.optimisticMsgs, th.ID)
			}
		} else if th.Preview != "" {
			bt.Messages = []BoardMessage{{
				Role:     "Agent",
				Markdown: th.Preview,
			}}
		}
		threads = append(threads, bt)
	}
	sr.board.Threads = threads
}

// FocusSearch requests keyboard focus on the screen's search input.
func (sr *ScreenRenderer) FocusSearch(gtx layout.Context) {
	gtx.Execute(key.FocusCmd{Tag: &sr.search.Editor})
}

func (sr *ScreenRenderer) click(k string) *widget.Clickable {
	sr.ensureMaps()
	c, ok := sr.clicks[k]
	if !ok {
		c = &widget.Clickable{}
		sr.clicks[k] = c
	}
	return c
}

func (sr *ScreenRenderer) disclosure(k, title string) *CollapsibleDisclosure {
	sr.ensureMaps()
	d, ok := sr.disclosures[k]
	if !ok {
		d = &CollapsibleDisclosure{Title: title}
		sr.disclosures[k] = d
	}
	return d
}

func (sr *ScreenRenderer) popover(k, text string) *InfoPopover {
	sr.ensureMaps()
	p, ok := sr.popovers[k]
	if !ok {
		p = &InfoPopover{Text: text}
		sr.popovers[k] = p
	}
	p.Text = text
	return p
}

func (sr *ScreenRenderer) mdView(k string, blocks []coreui.MarkdownBlock, onOpen func(string)) *MarkdownView {
	sr.ensureMaps()
	mv, ok := sr.mdViews[k]
	if !ok {
		mv = &MarkdownView{}
		sr.mdViews[k] = mv
	}
	mv.Blocks = blocks
	mv.OnOpenLink = onOpen
	return mv
}

func (sr *ScreenRenderer) diffState(k string, hunks []coreui.DiffHunk) (*ScrollList, []string) {
	sr.ensureMaps()
	st, ok := sr.diffStates[k]
	if !ok {
		st = &diffViewState{
			list: newVerticalScrollList(),
		}
		sr.diffStates[k] = st
	}
	st.list.Axis = layout.Vertical
	var ptr *coreui.DiffHunk
	if len(hunks) > 0 {
		ptr = &hunks[0]
	}
	if st.screenKey != sr.lastScreenK || st.hunksPtr != ptr || st.hunksLen != len(hunks) {
		total := 0
		for _, h := range hunks {
			if h.Header != "" {
				total++
			}
			total += len(h.Lines)
		}
		lines := make([]string, 0, total)
		for _, h := range hunks {
			if h.Header != "" {
				lines = append(lines, h.Header)
			}
			for _, ln := range h.Lines {
				prefix := " "
				switch ln.Kind {
				case coreui.DiffLineAdd:
					prefix = "+"
				case coreui.DiffLineDel:
					prefix = "-"
				case coreui.DiffLineContext:
				}
				lines = append(lines, prefix+ln.Text)
			}
		}
		st.screenKey = sr.lastScreenK
		st.hunksPtr = ptr
		st.hunksLen = len(hunks)
		st.lines = lines
	}
	return &st.list, st.lines
}

func buildBoardFilterRoute(tab BoardTab, project, machine, thread string) string {
	q := url.Values{}
	switch tab {
	case BoardRunning:
		q.Set("tab", "running")
	case BoardDone:
		q.Set("tab", "done")
	case BoardNeedsYou:
		q.Set("tab", "needs")
	default:
		q.Set("tab", "needs")
	}
	if project != "" {
		q.Set("project", project)
	}
	if machine != "" {
		q.Set("machine", machine)
	}
	if thread != "" {
		q.Set("thread", thread)
	}
	return "/board?" + q.Encode()
}

// Layout renders a declarative coreui.Screen inside the content canvas.
func (sr *ScreenRenderer) Layout(gtx layout.Context, th *Theme, scr coreui.Screen, cb ScreenCallbacks) layout.Dimensions {
	sr.ResetForScreen(scr)

	// Work Board owns the full viewport height (split pane).
	if scr.Board != nil {
		sr.board.OnOpenBrowser = cb.OnOpenExternal
		sr.board.OnNavigate = cb.OnNavigate
		sr.board.OnSelectTab = func(tab BoardTab) {
			if cb.OnNavigate == nil {
				return
			}
			cb.OnNavigate(buildBoardFilterRoute(tab, scr.Board.SelectedProject, scr.Board.SelectedMachine, ""))
		}
		sr.board.OnSelectFilter = func(project, machine string) {
			if cb.OnNavigate == nil {
				return
			}
			cb.OnNavigate(buildBoardFilterRoute(sr.board.Tab, project, machine, ""))
		}
		sr.board.OnSelectID = func(id string) {
			if cb.OnNavigate == nil {
				return
			}
			for _, t := range scr.Board.Threads {
				if t.ID == id && t.Route != "" {
					cb.OnNavigate(t.Route)
					return
				}
			}
			cb.OnNavigate(buildBoardFilterRoute(sr.board.Tab, scr.Board.SelectedProject, scr.Board.SelectedMachine, id))
		}
		sr.board.OnSendReply = func(threadID, reply string) {
			if cb.OnBoardReply == nil {
				return
			}
			machineID := ""
			if scr.Board.Reader != nil {
				// Read Reader.MachineID directly (fixes empty machine_id reply bug).
				machineID = strings.TrimSpace(scr.Board.Reader.MachineID)
				if machineID == "" {
					for _, act := range scr.Board.Reader.Actions {
						if m := strings.TrimSpace(act.Payload["machine_id"]); m != "" {
							machineID = m
							break
						}
					}
				}
			}
			cb.OnBoardReply(machineID, threadID, reply)
		}
		sr.board.OnAction = func(act coreui.Action) {
			sr.dispatchAction(act, cb)
		}
		return sr.board.Layout(gtx, th)
	}

	// Handle search live typing and submit.
	for {
		ev, ok := sr.search.Editor.Update(gtx)
		if !ok {
			break
		}
		switch ev.(type) {
		case widget.ChangeEvent:
			sr.searchCleared = strings.TrimSpace(sr.search.Editor.Text()) == ""
		case widget.SubmitEvent:
			q := strings.TrimSpace(sr.search.Editor.Text())
			sr.searchCleared = q == ""
			if cb.OnSearch != nil {
				cb.OnSearch(q)
			}
		}
	}
	activeQuery := sr.activeSearchQuery(scr)

	// Handle Back navigation button & keyboard Back shortcuts (Alt+Left, Cmd+[).
	// Global key.Filter subscriptions must NOT register an unclipped event.Op,
	// which would create an opaque root-area pointer hit node over the left rail.
	if scr.BackRoute != "" && cb.OnNavigate != nil {
		goBack := sr.backClick.Clicked(gtx)
		for {
			ev, ok := gtx.Event(
				key.Filter{Name: key.NameLeftArrow, Required: key.ModAlt},
				key.Filter{Name: "[", Required: key.ModCommand},
			)
			if !ok {
				break
			}
			if ke, isKey := ev.(key.Event); isKey && ke.State == key.Press {
				goBack = true
			}
		}
		if goBack {
			sr.PrepareBackNavigation(scr.BackRoute)
			cb.OnNavigate(scr.BackRoute)
		}
	}

	// Handle AgentTip dismiss & copy buttons.
	tipVisible := false
	if scr.AgentTip != nil {
		dismissed := sr.localDismissed[scr.AgentTip.DismissKey]
		if !dismissed && cb.IsTipDismissed != nil {
			dismissed = cb.IsTipDismissed(scr.AgentTip.DismissKey)
		}
		tipVisible = !dismissed
		if tipVisible {
			if sr.tipDismissClick.Clicked(gtx) {
				sr.localDismissed[scr.AgentTip.DismissKey] = true
				if cb.OnDismissTip != nil {
					cb.OnDismissTip(scr.AgentTip.DismissKey)
				}
				tipVisible = false
			}
			if sr.tipCopyClick.Clicked(gtx) && scr.AgentTip.Prompt != "" {
				gtx.Execute(clipboard.WriteCmd{
					Type: "application/text",
					Data: io.NopCloser(strings.NewReader(scr.AgentTip.Prompt)),
				})
				sr.tipCopiedUntil = gtx.Now.Add(2500 * time.Millisecond)
				if cb.OnToast != nil {
					cb.OnToast("Prompt copied to clipboard.")
				}
			}
		}
	}

	// Cmd/Ctrl+S saves the primary form on this screen if present.
	// Global key.Filter subscriptions must NOT register an unclipped event.Op,
	// which would create an opaque root-area pointer hit node over the left rail.
	for {
		ev, ok := gtx.Event(key.Filter{Name: "S", Required: key.ModShortcut})
		if !ok {
			break
		}
		if ke, ok := ev.(key.Event); ok && ke.State == key.Press {
			for _, sec := range scr.Sections {
				if sec.Form != nil {
					sr.submitForm(sec.Form, cb)
					break
				}
			}
		}
	}

	sr.scroll.Axis = layout.Vertical
	totalRows := 0
	for _, sec := range scr.Sections {
		totalRows += len(sec.Rows)
	}
	showFilter := scr.Kind == "list" && (totalRows >= 5 || sr.search.Editor.Len() > 0 || strings.TrimSpace(scr.SearchQuery) != "")
	hideMasthead := scr.HideMasthead || scr.Route == "/"

	// Determine whether AgentTip should embed inside the "to-review" section (Web Hub parity).
	hasToReviewSection := false
	for _, sec := range scr.Sections {
		if sec.ID == "to-review" {
			hasToReviewSection = true
			break
		}
	}

	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			return sr.scroll.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
				winWdp := float32(gtx.Constraints.Max.X) / gtx.Metric.PxPerDp
				maxContentW := gtx.Dp(unit.Dp(1040))
				padTop := unit.Dp(24)
				padBot := unit.Dp(48)
				basePadX := gtx.Dp(unit.Dp(28))
				if winWdp <= 720 {
					padTop = unit.Dp(14)
					padBot = unit.Dp(40)
					basePadX = gtx.Dp(unit.Dp(16))
				} else if winWdp <= 1000 {
					padTop = unit.Dp(20)
					padBot = unit.Dp(44)
					basePadX = gtx.Dp(unit.Dp(20))
				}
				padX := basePadX
				availW := gtx.Constraints.Max.X - padX*2
				if availW > maxContentW {
					padX = (gtx.Constraints.Max.X - maxContentW) / 2
				}

				return layout.Inset{
					Top:    padTop,
					Bottom: padBot,
					Left:   unit.Dp(float32(padX) / gtx.Metric.PxPerDp),
					Right:  unit.Dp(float32(padX) / gtx.Metric.PxPerDp),
				}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					var children []layout.FlexChild

					// Optional Back link row.
					if scr.BackRoute != "" {
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return HardwareButton{
									Label:   "< Back",
									Variant: ButtonGhost,
									Compact: true,
								}.Layout(gtx, th, &sr.backClick)
							})
						}))
					}

					// Page masthead (suppressed on Home when HideMasthead || Route == "/").
					if !hideMasthead {
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return PageMasthead{
								Title:       scr.Title,
								DetailTitle: scr.IsDetailTitle,
								Stripe:      StripeColor(scr.Stripe),
								Count:       scr.CountLabel,
								Actions: func(gtx layout.Context) layout.Dimensions {
									var widgets []layout.Widget
									if showFilter {
										sr.search.Placeholder = "Filter…"
										widgets = append(widgets, func(gtx layout.Context) layout.Dimensions {
											searchW := min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(220)))
											if winWdp <= 720 {
												searchW = min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(260)))
											}
											gtx.Constraints.Min.X = min(searchW, gtx.Constraints.Max.X)
											gtx.Constraints.Max.X = searchW
											return sr.search.Layout(gtx, th)
										})
									}
									for i, act := range scr.HeaderActions {
										a := act
										clk := sr.click("hdr:" + strconv.Itoa(i) + ":" + a.ID)
										if clk.Clicked(gtx) {
											sr.dispatchAction(a, cb)
										}
										widgets = append(widgets, func(gtx layout.Context) layout.Dimensions {
											return actionButton(a, true).Layout(gtx, th, clk)
										})
									}
									if len(widgets) == 0 {
										return layout.Dimensions{}
									}
									return WrapRow(gtx, unit.Dp(8), unit.Dp(8), widgets)
								},
							}.Layout(gtx, th)
						}))
					}

					// Optional ScopePicker & MachinePicker bar.
					if scr.ScopePicker != nil || scr.MachinePicker != nil {
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return sr.layoutHeaderPickers(gtx, th, scr.ScopePicker, scr.MachinePicker, cb)
						}))
					}

					// Optional screen tabs.
					if len(scr.Tabs) > 0 {
						opts := make([]SegmentOption, len(scr.Tabs))
						for i, t := range scr.Tabs {
							opts[i] = SegmentOption{Label: t.Label, Count: posCountStr(t.Count)}
							if t.Active {
								sr.tabs.Selected = i
							}
						}
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								dims, changed := sr.tabs.Layout(gtx, th, opts, false)
								if changed && sr.tabs.Selected >= 0 && sr.tabs.Selected < len(scr.Tabs) && cb.OnNavigate != nil {
									cb.OnNavigate(scr.Tabs[sr.tabs.Selected].Route)
								}
								return dims
							})
						}))
					}

					// Optional FilterChips & ToolbarActions row (plus BulkSelect toggle).
					if len(scr.FilterChips) > 0 || len(scr.ToolbarActions) > 0 || scr.BulkSelect != nil {
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								var ws []layout.Widget
								for i, chip := range scr.FilterChips {
									ch := chip
									clk := sr.click("chip:" + strconv.Itoa(i) + ":" + ch.ID)
									if clk.Clicked(gtx) && ch.Route != "" && cb.OnNavigate != nil {
										cb.OnNavigate(ch.Route)
									}
									ws = append(ws, func(gtx layout.Context) layout.Dimensions {
										lbl := ch.Label
										if ch.Count > 0 {
											lbl += " (" + strconv.Itoa(ch.Count) + ")"
										}
										variant := ButtonSecondary
										if ch.Active {
											variant = ButtonPrimary
										}
										return HardwareButton{Label: lbl, Variant: variant, Compact: true}.Layout(gtx, th, clk)
									})
								}
								if scr.BulkSelect != nil {
									bs := scr.BulkSelect
									selClk := sr.click("tb:bulk-select-toggle")
									if selClk.Clicked(gtx) {
										sr.selectMode = !sr.selectMode
										if !sr.selectMode {
											clear(sr.selectedRows)
										}
									}
									lbl := bs.ToggleLabel
									if lbl == "" {
										lbl = "Select"
									}
									variant := ButtonSecondary
									if sr.selectMode {
										lbl = bs.DoneLabel
										if lbl == "" {
											lbl = "Done"
										}
										variant = ButtonPrimary
									}
									ws = append(ws, func(gtx layout.Context) layout.Dimensions {
										return HardwareButton{Label: lbl, Variant: variant, Active: sr.selectMode, Compact: true}.Layout(gtx, th, selClk)
									})
								}
								for i, act := range scr.ToolbarActions {
									a := act
									clk := sr.click("tb:" + strconv.Itoa(i) + ":" + a.ID)
									if clk.Clicked(gtx) {
										sr.dispatchAction(a, cb)
									}
									ws = append(ws, func(gtx layout.Context) layout.Dimensions {
										return actionButton(a, true).Layout(gtx, th, clk)
									})
								}
								return WrapRow(gtx, unit.Dp(8), unit.Dp(8), ws)
							})
						}))
					}

					// Active multi-select bulk action bar.
					if sr.selectMode && scr.BulkSelect != nil {
						bs := scr.BulkSelect
						visIDs := sr.collectSelectableRowIDs(scr, activeQuery)
						visSet := make(map[string]bool, len(visIDs))
						for _, id := range visIDs {
							visSet[id] = true
						}
						var selectedIDs []string
						for _, id := range visIDs {
							if sr.selectedRows[id] {
								selectedIDs = append(selectedIDs, id)
							}
						}
						allVisibleSelected := len(visIDs) > 0 && len(selectedIDs) == len(visIDs)

						selAllClk := sr.click("bulk:select-all")
						if selAllClk.Clicked(gtx) {
							if allVisibleSelected {
								for _, id := range visIDs {
									delete(sr.selectedRows, id)
								}
							} else {
								for _, id := range visIDs {
									sr.selectedRows[id] = true
								}
							}
							selectedIDs = selectedIDs[:0]
							for _, id := range visIDs {
								if sr.selectedRows[id] {
									selectedIDs = append(selectedIDs, id)
								}
							}
							allVisibleSelected = len(visIDs) > 0 && len(selectedIDs) == len(visIDs)
						}

						rmClk := sr.click("bulk:remove")
						if rmClk.Clicked(gtx) && len(selectedIDs) > 0 {
							rmLbl := bs.RemoveLabel
							if rmLbl == "" {
								rmLbl = "Remove selected"
							}
							sing := bs.ItemSingular
							if sing == "" {
								sing = "item"
							}
							plur := bs.ItemPlural
							if plur == "" {
								plur = "items"
							}
							noun := strconv.Itoa(len(selectedIDs)) + " " + plur
							if len(selectedIDs) == 1 {
								noun = "1 " + sing
							}
							sr.dispatchAction(coreui.Action{
								ID:                 bs.RemoveAction,
								Label:              rmLbl,
								Kind:               coreui.ActionMutate,
								Payload:            map[string]string{"skills": strings.Join(selectedIDs, ",")},
								Tone:               coreui.ActionToneDanger,
								RequiresEditUnlock: true,
								ConfirmText:        "Remove " + noun + "?",
							}, cb)
						}

						doneClk := sr.click("bulk:done")
						if doneClk.Clicked(gtx) {
							sr.selectMode = false
							clear(sr.selectedRows)
						}

						selCountText := strconv.Itoa(len(selectedIDs)) + " selected"
						selAllLbl := "Select all"
						if allVisibleSelected {
							selAllLbl = "Clear"
						}
						rmLbl := bs.RemoveLabel
						if rmLbl == "" {
							rmLbl = "Remove selected"
						}
						doneLbl := bs.DoneLabel
						if doneLbl == "" {
							doneLbl = "Done"
						}
						hasSelection := len(selectedIDs) > 0
						_ = visSet

						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return SectionCard{BorderColor: withAlpha(th.Palette.Accent, 0x80)}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
									ws := []layout.Widget{
										func(gtx layout.Context) layout.Dimensions {
											return layout.Inset{Top: unit.Dp(5), Right: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
												return th.Text(gtx, FontMonoMedium(), unit.Sp(12), th.Palette.InkSoft, selCountText)
											})
										},
										func(gtx layout.Context) layout.Dimensions {
											return HardwareButton{Label: selAllLbl, Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, selAllClk)
										},
									}
									if hasSelection {
										ws = append(ws, func(gtx layout.Context) layout.Dimensions {
											return HardwareButton{Label: rmLbl, Variant: ButtonDanger, Compact: true}.Layout(gtx, th, rmClk)
										})
									}
									ws = append(ws, func(gtx layout.Context) layout.Dimensions {
										return HardwareButton{Label: doneLbl, Variant: ButtonGhost, Compact: true}.Layout(gtx, th, doneClk)
									})
									return WrapRow(gtx, unit.Dp(8), unit.Dp(6), ws)
								})
							})
						}))
					}

					// Banners (compact amber Needs-You banner on Home, status/problem banners elsewhere).
					for i, bn := range scr.Banners {
						banner := bn
						bIdx := i
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return sr.layoutBanner(gtx, th, bIdx, banner, cb)
							})
						}))
					}

					// Standalone AgentTip card if screen has one but no "to-review" section to embed it into.
					if tipVisible && !hasToReviewSection {
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return SectionCard{NoPad: true}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
									return sr.layoutAgentTip(gtx, th, scr.AgentTip)
								})
							})
						}))
					}

					// Main Sections + optional 2-col Screen.Aside (collapses <=1000dp).
					renderMainSections := func(gtx layout.Context) layout.Dimensions {
						var secChildren []layout.FlexChild
						renderedCount := 0
						for i, sec := range scr.Sections {
							section := sec
							sIdx := i
							if sr.shouldHideSectionForFilter(scr, section, activeQuery) {
								continue
							}
							if renderedCount > 0 {
								secChildren = append(secChildren, layout.Rigid(layout.Spacer{Height: unit.Dp(16)}.Layout))
							}
							renderedCount++
							var embedTip *coreui.AgentTip
							if tipVisible && section.ID == "to-review" {
								embedTip = scr.AgentTip
							}
							secChildren = append(secChildren, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return sr.layoutSection(gtx, th, "main:"+strconv.Itoa(sIdx), scr, section, activeQuery, embedTip, cb)
							}))
						}
						if activeQuery != "" && renderedCount == 0 && len(scr.Sections) > 0 {
							secChildren = append(secChildren, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, "No matches for \""+activeQuery+"\".")
								})
							}))
						}
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx, secChildren...)
					}

					renderAsideSections := func(gtx layout.Context) layout.Dimensions {
						var asideChildren []layout.FlexChild
						for i, sec := range scr.Aside {
							section := sec
							aIdx := i
							if aIdx > 0 {
								asideChildren = append(asideChildren, layout.Rigid(layout.Spacer{Height: unit.Dp(14)}.Layout))
							}
							asideChildren = append(asideChildren, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return sr.layoutSection(gtx, th, "aside:"+strconv.Itoa(aIdx), scr, section, "", nil, cb)
							}))
						}
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx, asideChildren...)
					}

					if len(scr.Aside) > 0 && winWdp > 1000 {
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Start}.Layout(gtx,
								layout.Flexed(1, renderMainSections),
								layout.Rigid(layout.Spacer{Width: unit.Dp(24)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									asideW := gtx.Dp(unit.Dp(260))
									gtx.Constraints.Min.X = asideW
									gtx.Constraints.Max.X = asideW
									return renderAsideSections(gtx)
								}),
							)
						}))
					} else {
						children = append(children, layout.Rigid(renderMainSections))
						if len(scr.Aside) > 0 {
							children = append(children,
								layout.Rigid(layout.Spacer{Height: unit.Dp(16)}.Layout),
								layout.Rigid(renderAsideSections),
							)
						}
					}

					return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
				})
			})
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			DrawScrollbarIndicator(gtx, th, sr.scroll.Position)
			return layout.Dimensions{Size: gtx.Constraints.Max}
		}),
	)
}

func (sr *ScreenRenderer) layoutHeaderPickers(gtx layout.Context, th *Theme, scopeP, machP *coreui.SelectPicker, cb ScreenCallbacks) layout.Dimensions {
	pickers := []*coreui.SelectPicker{}
	if scopeP != nil && len(scopeP.Options) > 0 {
		pickers = append(pickers, scopeP)
	}
	if machP != nil && len(machP.Options) > 0 {
		pickers = append(pickers, machP)
	}
	if len(pickers) == 0 {
		return layout.Dimensions{}
	}

	return layout.Inset{Bottom: unit.Dp(12)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		var rows []layout.FlexChild
		var toggles []layout.Widget
		for _, p := range pickers {
			pk := p
			selLbl := pk.Selected
			for _, o := range pk.Options {
				if o.Value == pk.Selected && o.Label != "" {
					selLbl = o.Label
					break
				}
			}
			if selLbl == "" && len(pk.Options) > 0 {
				selLbl = pk.Options[0].Label
			}
			btnLbl := selLbl
			if pk.Label != "" {
				btnLbl = pk.Label + ": " + selLbl
			}
			clk := sr.click("picker:" + pk.Name)
			if clk.Clicked(gtx) {
				sr.pickerOpen[pk.Name] = !sr.pickerOpen[pk.Name]
			}
			toggles = append(toggles, func(gtx layout.Context) layout.Dimensions {
				return HardwareButton{
					Label:   btnLbl,
					Variant: ButtonSecondary,
					Icon:    IconChevronDown,
					Active:  sr.pickerOpen[pk.Name],
					Compact: true,
				}.Layout(gtx, th, clk)
			})
		}
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return WrapRow(gtx, unit.Dp(8), unit.Dp(6), toggles)
		}))

		for _, p := range pickers {
			pk := p
			if !sr.pickerOpen[pk.Name] {
				continue
			}
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					ws := make([]layout.Widget, 0, len(pk.Options))
					for i, opt := range pk.Options {
						o := opt
						clk := sr.click("pickeropt:" + pk.Name + ":" + strconv.Itoa(i) + ":" + o.Value)
						if clk.Clicked(gtx) {
							sr.pickerOpen[pk.Name] = false
							if cb.OnNavigate != nil {
								cb.OnNavigate(setRouteQueryParam(pk.Route, pk.Name, o.Value))
							}
						}
						ws = append(ws, func(gtx layout.Context) layout.Dimensions {
							variant := ButtonSecondary
							if o.Value == pk.Selected {
								variant = ButtonPrimary
							}
							return HardwareButton{Label: o.Label, Variant: variant, Compact: true}.Layout(gtx, th, clk)
						})
					}
					return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
						return WrapRow(gtx, unit.Dp(6), unit.Dp(6), ws)
					})
				}),
			)
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
}

func setRouteQueryParam(route, keyName, val string) string {
	base := route
	if base == "" {
		base = "/"
	}
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	q := u.Query()
	clearDefault := val == "" ||
		(keyName == "scope" && strings.EqualFold(val, "global")) ||
		(keyName == "host" && strings.EqualFold(val, "all"))
	if clearDefault {
		q.Del(keyName)
	} else {
		q.Set(keyName, val)
	}
	if keyName == "scope" && !clearDefault {
		q.Del("host")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (sr *ScreenRenderer) layoutBanner(gtx layout.Context, th *Theme, idx int, b coreui.Banner, cb ScreenCallbacks) layout.Dimensions {
	narrow := float32(gtx.Constraints.Max.X)/gtx.Metric.PxPerDp <= 720
	card := SectionCard{}
	switch b.Tone {
	case coreui.ToneWarn:
		card.BorderColor = th.Palette.WarnBorder
	case coreui.ToneProblem:
		card.BorderColor = th.Palette.Problem
	case coreui.ToneNeutral, coreui.ToneLive, coreui.ToneAccent:
	}

	actionRow := func(gtx layout.Context) layout.Dimensions {
		if len(b.Actions) == 0 {
			return layout.Dimensions{}
		}
		if narrow && len(b.Actions) == 1 {
			a := b.Actions[0]
			clk := sr.click("bn:" + strconv.Itoa(idx) + ":0:" + a.ID)
			if clk.Clicked(gtx) {
				sr.dispatchAction(a, cb)
			}
			btn := actionButton(a, true)
			btn.Fill = true
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return btn.Layout(gtx, th, clk)
		}
		ws := make([]layout.Widget, 0, len(b.Actions))
		for j, act := range b.Actions {
			a := act
			clk := sr.click("bn:" + strconv.Itoa(idx) + ":" + strconv.Itoa(j) + ":" + a.ID)
			if clk.Clicked(gtx) {
				sr.dispatchAction(a, cb)
			}
			ws = append(ws, func(gtx layout.Context) layout.Dimensions {
				return actionButton(a, true).Layout(gtx, th, clk)
			})
		}
		return WrapRow(gtx, unit.Dp(8), unit.Dp(6), ws)
	}

	copyBlock := func(gtx layout.Context) layout.Dimensions {
		// Compact single-line amber Needs-You banner matching Web Hub `.board-overview-banner`:
		// [LED] "4 items need you · <headline> · <context>"
		if b.Tone == coreui.ToneWarn {
			headline := b.Body
			contextMeta := ""
			if idxSep := strings.Index(b.Body, " · "); idxSep >= 0 {
				headline = b.Body[:idxSep]
				contextMeta = b.Body[idxSep+len(" · "):]
			}
			var parts []layout.Widget
			parts = append(parts,
				func(gtx layout.Context) layout.Dimensions {
					return th.StatusLED(gtx, LEDWarn, "")
				},
				func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUIBold(), unit.Sp(13), th.Palette.WarnInk, b.Title)
				},
			)
			if headline != "" {
				parts = append(parts, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUISemiBold(), unit.Sp(13.5), th.Palette.Ink, "· "+headline)
				})
			}
			if contextMeta != "" {
				parts = append(parts, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontMono(), unit.Sp(11.5), th.Palette.Muted, "· "+contextMeta)
				})
			}
			d := WrapRow(gtx, unit.Dp(8), unit.Dp(4), parts)
			return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, d.Size.Y)}
		}

		d := layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.StatusLED(gtx, ledToneFromCore(b.Tone), b.Title)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if b.Body == "" {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.Muted, b.Body)
				})
			}),
		)
		return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, d.Size.Y)}
	}

	return card.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
		if narrow && len(b.Actions) > 0 {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(copyBlock),
				layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
				layout.Rigid(actionRow),
			)
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, copyBlock),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if len(b.Actions) == 0 {
					return layout.Dimensions{}
				}
				return layout.Inset{Left: unit.Dp(12)}.Layout(gtx, actionRow)
			}),
		)
	})
}

func (sr *ScreenRenderer) layoutAgentTip(gtx layout.Context, th *Theme, tip *coreui.AgentTip) layout.Dimensions {
	if tip == nil {
		return layout.Dimensions{}
	}
	narrow := float32(gtx.Constraints.Max.X)/gtx.Metric.PxPerDp <= 640
	copyLabel := tip.CopyLabel
	if copyLabel == "" {
		copyLabel = "Copy prompt"
	}
	if !sr.tipCopiedUntil.IsZero() && gtx.Now.Before(sr.tipCopiedUntil) {
		copyLabel = "Copied"
	}

	m := op.Record(gtx.Ops)
	dims := layout.Inset{
		Top:    unit.Dp(12),
		Bottom: unit.Dp(12),
		Left:   unit.Dp(15),
		Right:  unit.Dp(14),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				copyBlock := func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontUISemiBold(), unit.Sp(13.5), th.Palette.Ink, tip.Title)
						}),
						layout.Rigid(layout.Spacer{Height: unit.Dp(2)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.InkSoft, tip.Body)
						}),
					)
				}
				dismissBtn := func(gtx layout.Context) layout.Dimensions {
					return HardwareButton{Label: "Dismiss", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &sr.tipDismissClick)
				}
				if narrow {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(copyBlock),
						layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
						layout.Rigid(dismissBtn),
					)
				}
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Start}.Layout(gtx,
					layout.Flexed(1, copyBlock),
					layout.Rigid(layout.Spacer{Width: unit.Dp(12)}.Layout),
					layout.Rigid(dismissBtn),
				)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				promptBox := func(gtx layout.Context) layout.Dimensions {
					pm := op.Record(gtx.Ops)
					pDims := layout.Inset{Top: unit.Dp(7), Bottom: unit.Dp(7), Left: unit.Dp(10), Right: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontMono(), unit.Sp(12), th.Palette.Ink, tip.Prompt)
					})
					pCall := pm.Stop()
					r := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, pDims.Size.Y)}
					rad := gtx.Dp(unit.Dp(6))
					FillRoundedRect(gtx.Ops, r, rad, th.Palette.Field)
					StrokeRoundedRect(gtx.Ops, r, rad, 1, th.Palette.Hair)
					pCall.Add(gtx.Ops)
					return layout.Dimensions{Size: r.Max}
				}
				copyBtn := func(gtx layout.Context) layout.Dimensions {
					icon := IconCopy
					if copyLabel == "Copied" {
						icon = IconCheck
					}
					return HardwareButton{Label: copyLabel, Variant: ButtonSecondary, Icon: icon, Compact: true}.Layout(gtx, th, &sr.tipCopyClick)
				}
				if narrow {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(promptBox),
						layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
						layout.Rigid(copyBtn),
					)
				}
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, promptBox),
					layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
					layout.Rigid(copyBtn),
				)
			}),
		)
	})
	call := m.Stop()

	w := gtx.Constraints.Max.X
	h := dims.Size.Y
	bg := clip.Rect(image.Rect(0, 0, w, h)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.AccentSoft)
	bg.Pop()
	bar := clip.Rect(image.Rect(0, 0, gtx.Dp(unit.Dp(3)), h)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.Accent)
	bar.Pop()
	div := clip.Rect(image.Rect(0, h-1, w, h)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.Hair)
	div.Pop()
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: image.Pt(w, h)}
}

func (sr *ScreenRenderer) layoutSection(gtx layout.Context, th *Theme, secKey string, scr coreui.Screen, sec coreui.Section, query string, embedTip *coreui.AgentTip, cb ScreenCallbacks) layout.Dimensions {
	// Tile grid sections render directly on the canvas (Home count tiles).
	if len(sec.Tiles) > 0 {
		winWdp := float32(gtx.Constraints.Max.X) / gtx.Metric.PxPerDp
		cols := 3
		gap := unit.Dp(12)
		switch {
		case winWdp < 420:
			cols = 1
			gap = unit.Dp(10)
		case winWdp <= 720:
			cols = 2
			gap = unit.Dp(10)
		case len(sec.Tiles) >= 6:
			cols = 3
		case winWdp <= 1000:
			cols = 3
		default:
			cols = min(len(sec.Tiles), 5)
		}
		tiles := make([]CountTile, len(sec.Tiles))
		for i, t := range sec.Tiles {
			tile := t
			clk := sr.click("tile:" + secKey + ":" + strconv.Itoa(i) + ":" + tile.Route)
			if clk.Clicked(gtx) && tile.Route != "" && cb.OnNavigate != nil {
				cb.OnNavigate(tile.Route)
			}
			// Always preserve tile.Subtitle (never overwrite with tile.Attention).
			tiles[i] = CountTile{
				Title:  tile.Title,
				Count:  strconv.Itoa(tile.Count),
				Detail: tile.Subtitle,
				Stripe: StripeColor(tile.Stripe),
				Click:  clk,
			}
		}
		return TileGrid(gtx, th, cols, gap, tiles)
	}

	var trailing layout.Widget
	var trailingOverlay layout.Widget
	overflowKey := "secoverflow:" + secKey + ":" + sec.ID
	if len(sec.Actions) > 0 || len(sec.OverflowActions) > 0 {
		overflowActs := sec.OverflowActions
		var moreClk *widget.Clickable
		if len(overflowActs) > 0 {
			moreClk = sr.click(overflowKey)
			if moreClk.Clicked(gtx) {
				if sr.overflowMenuOpen == overflowKey {
					sr.overflowMenuOpen = ""
				} else {
					sr.overflowMenuOpen = overflowKey
				}
			}
			if sr.overflowMenuOpen == overflowKey && sr.overflowDismissClick.Clicked(gtx) {
				sr.overflowMenuOpen = ""
			}
		}
		trailing = func(gtx layout.Context) layout.Dimensions {
			ws := make([]layout.Widget, 0, len(sec.Actions)+1)
			for i, act := range sec.Actions {
				a := act
				clk := sr.click("secact:" + secKey + ":" + strconv.Itoa(i) + ":" + a.ID)
				if clk.Clicked(gtx) {
					sr.dispatchAction(a, cb)
				}
				ws = append(ws, func(gtx layout.Context) layout.Dimensions {
					return actionButton(a, true).Layout(gtx, th, clk)
				})
			}
			if moreClk != nil {
				isOpen := sr.overflowMenuOpen == overflowKey
				ws = append(ws, func(gtx layout.Context) layout.Dimensions {
					return HardwareButton{
						Label:   "More",
						Variant: ButtonSecondary,
						Icon:    IconChevronDown,
						Active:  isOpen,
						Compact: true,
					}.Layout(gtx, th, moreClk)
				})
			}
			return WrapRow(gtx, unit.Dp(6), unit.Dp(6), ws)
		}
		if len(overflowActs) > 0 && sr.overflowMenuOpen == overflowKey {
			trailingOverlay = func(gtx layout.Context) layout.Dimensions {
				for {
					ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
					if !ok {
						break
					}
					if ke, ok := ev.(key.Event); ok && ke.State == key.Press {
						sr.overflowMenuOpen = ""
						return layout.Dimensions{}
					}
				}
				// Full-viewport transparent backdrop catches outside clicks to close the menu.
				bgOff := op.Offset(image.Pt(-4000, -4000)).Push(gtx.Ops)
				sr.overflowDismissClick.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Dimensions{Size: image.Pt(8000, 8000)}
				})
				bgOff.Pop()

				menuW := gtx.Dp(unit.Dp(184))
				maxW := gtx.Constraints.Max.X - gtx.Dp(unit.Dp(24))
				if maxW > 0 && menuW > maxW {
					menuW = maxW
				}
				mgtx := gtx
				mgtx.Constraints.Min.X = menuW
				mgtx.Constraints.Max.X = menuW
				mgtx.Constraints.Min.Y = 0

				m := op.Record(mgtx.Ops)
				rad := mgtx.Dp(unit.Dp(8))
				itemRad := mgtx.Dp(unit.Dp(5))
				menuDims := layout.UniformInset(unit.Dp(4)).Layout(mgtx, func(gtx layout.Context) layout.Dimensions {
					children := make([]layout.FlexChild, 0, len(overflowActs)*2)
					for i, act := range overflowActs {
						a := act
						idx := i
						itemClk := sr.click("secoverflowact:" + secKey + ":" + strconv.Itoa(idx) + ":" + a.ID)
						if itemClk.Clicked(gtx) {
							sr.overflowMenuOpen = ""
							sr.dispatchAction(a, cb)
						}
						if idx > 0 {
							children = append(children, layout.Rigid(layout.Spacer{Height: unit.Dp(2)}.Layout))
						}
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return itemClk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								fg := th.Palette.Ink
								hoverBg := th.Palette.SurfaceHead
								if a.Tone == coreui.ActionToneDanger {
									fg = th.Palette.Problem
									hoverBg = th.Palette.ProblemSoft
								}
								im := op.Record(gtx.Ops)
								idims := layout.Inset{
									Top:    unit.Dp(7),
									Bottom: unit.Dp(7),
									Left:   unit.Dp(10),
									Right:  unit.Dp(10),
								}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), fg, a.Label)
								})
								icall := im.Stop()
								w := max(idims.Size.X, gtx.Constraints.Min.X)
								rect := image.Rect(0, 0, w, idims.Size.Y)
								if itemClk.Hovered() || itemClk.Pressed() {
									FillRoundedRect(gtx.Ops, rect, itemRad, hoverBg)
								}
								icall.Add(gtx.Ops)
								return layout.Dimensions{Size: rect.Max}
							})
						}))
					}
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
				})
				menuCall := m.Stop()

				menuRect := image.Rectangle{Max: image.Pt(menuW, menuDims.Size.Y)}
				// Elevated shadow + surface + perimeter hairline border.
				FillRoundedRect(gtx.Ops, menuRect.Add(image.Pt(0, gtx.Dp(unit.Dp(4)))), rad, th.Palette.Shadow)
				FillRoundedRect(gtx.Ops, menuRect, rad, th.Palette.Surface)
				StrokeRoundedRect(gtx.Ops, menuRect, rad, 1, th.Palette.HairStrong)
				cl := clip.Rect(menuRect).Push(gtx.Ops)
				menuCall.Add(gtx.Ops)
				cl.Pop()
				return layout.Dimensions{Size: menuRect.Max}
			}
		}
	}

	var titleAccessory layout.Widget
	var headerExtra layout.Widget
	if sec.InfoPopover != "" {
		pop := sr.popover("pop:"+secKey+":"+sec.ID, sec.InfoPopover)
		titleAccessory = func(gtx layout.Context) layout.Dimensions {
			return pop.LayoutTrigger(gtx, th)
		}
		headerExtra = func(gtx layout.Context) layout.Dimensions {
			return pop.LayoutPopover(gtx, th)
		}
	}

	filteredRows := sr.filteredSectionRows(scr, sec, query)

	var collapseClk, collapseChevClk *widget.Clickable
	collapsed := false
	if sec.Collapsible {
		collapseClk = sr.click("secfold:" + secKey + ":" + sec.ID)
		collapseChevClk = sr.click("secfoldchev:" + secKey + ":" + sec.ID)
		if collapseClk.Clicked(gtx) || collapseChevClk.Clicked(gtx) {
			sr.sectionFolded[sec.ID] = !sr.sectionFolded[sec.ID]
		}
		collapsed = sr.sectionFolded[sec.ID]
		// Temporarily expand collapsed sections when an active search filter matches
		// rows inside them, without mutating the user's persisted sectionFolded state.
		if query != "" && len(filteredRows) > 0 {
			collapsed = false
		}
	}

	var titleBadges layout.Widget
	if len(sec.Badges) > 0 {
		badges := sec.Badges
		titleBadges = func(gtx layout.Context) layout.Dimensions {
			ws := make([]layout.Widget, 0, len(badges))
			for _, b := range badges {
				badge := b
				ws = append(ws, func(gtx layout.Context) layout.Dimensions {
					if badge.Icon != "" && badge.Icon != "lock" {
						return th.BadgeWithAgentIcon(gtx, badge.Label, badgeToneFromCore(badge.Tone), badge.Icon)
					}
					icon := IconNone
					if badge.Icon == "lock" {
						icon = IconLock
					}
					return th.BadgeWithIcon(gtx, badge.Label, badgeToneFromCore(badge.Tone), icon)
				})
			}
			return WrapRow(gtx, unit.Dp(6), unit.Dp(4), ws)
		}
	}

	secCount := sec.Count
	if query != "" && len(sec.Rows) > 0 && len(filteredRows) != len(sec.Rows) {
		secCount = len(filteredRows)
	}
	hasOnlyRows := len(filteredRows) > 0 && len(sec.ToggleChips) == 0 && sec.Form == nil && len(sec.Markdown) == 0 && len(sec.Diff) == 0 && sec.Description == ""
	card := SectionCard{
		Title:           sec.Title,
		Icon:            sec.Icon,
		Count:           posCountStr(secCount),
		TitleBadges:     titleBadges,
		TitleAccessory:  titleAccessory,
		HeaderExtra:     headerExtra,
		Trailing:        trailing,
		TrailingOverlay: trailingOverlay,
		NoPad:           hasOnlyRows || embedTip != nil || (sec.FormFirst && len(filteredRows) > 0),
		Collapsible:     sec.Collapsible,
		Collapsed:       collapsed,
		CollapseClick:   collapseClk,
		ChevronClick:    collapseChevClk,
	}

	renderFormBlock := func() layout.FlexChild {
		return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if card.NoPad {
				return layout.Inset{Top: unit.Dp(12), Bottom: unit.Dp(12), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return sr.layoutForm(gtx, th, sec.Form, sec.FormFirst, cb)
				})
			}
			return sr.layoutForm(gtx, th, sec.Form, sec.FormFirst, cb)
		})
	}

	mainCard := func(gtx layout.Context) layout.Dimensions {
		return card.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
			var body []layout.FlexChild

			if embedTip != nil {
				body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return sr.layoutAgentTip(gtx, th, embedTip)
				}))
			}

			if sec.Description != "" {
				descInset := layout.Inset{Bottom: unit.Dp(10)}
				if card.NoPad {
					descInset = layout.Inset{Top: unit.Dp(12), Bottom: unit.Dp(10), Left: unit.Dp(14), Right: unit.Dp(14)}
				}
				body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return descInset.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, sec.Description)
					})
				}))
			}

			// FormFirst: render form above rows (e.g. Domains add/block website form).
			if sec.Form != nil && sec.FormFirst {
				body = append(body, renderFormBlock())
				if len(sec.Rows) > 0 {
					body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						st := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
						paint.Fill(gtx.Ops, th.Palette.Hair)
						st.Pop()
						return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
					}))
				}
			}

			// Compact wrapping toggle chip grid (e.g. "Who gets it" / "Who reads it").
			if len(sec.ToggleChips) > 0 {
				chipWidgets := make([]layout.Widget, 0, len(sec.ToggleChips))
				for i, tc := range sec.ToggleChips {
					chip := tc
					var clk *widget.Clickable
					if chip.Action != nil {
						clk = sr.click("tchip:" + secKey + ":" + sec.ID + ":" + strconv.Itoa(i) + ":" + chip.ID)
						if clk.Clicked(gtx) {
							sr.dispatchAction(*chip.Action, cb)
						}
					}
					chipWidgets = append(chipWidgets, func(gtx layout.Context) layout.Dimensions {
						return ToggleChipWidget{
							Icon:        chip.Icon,
							Label:       chip.Label,
							Active:      chip.Active,
							Accent:      chip.Accent,
							Interactive: chip.Action != nil,
						}.Layout(gtx, th, clk)
					})
				}
				body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if card.NoPad {
						return layout.Inset{Top: unit.Dp(12), Bottom: unit.Dp(12), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return WrapRow(gtx, unit.Dp(6), unit.Dp(6), chipWidgets)
						})
					}
					return WrapRow(gtx, unit.Dp(6), unit.Dp(6), chipWidgets)
				}))
			}

			// Rows list with optional collapsible disclosure and PageLimit pagination.
			if len(filteredRows) > 0 {
				rowsVisible := true
				if sec.RowsCollapsibleTitle != "" {
					if !sr.rowsFoldInit[sec.ID] {
						sr.rowsFoldInit[sec.ID] = true
						sr.rowsFolded[sec.ID] = sec.RowsDefaultCollapsed
					}
					rowsToggleClk := sr.click("secrows:" + secKey + ":" + sec.ID)
					if rowsToggleClk.Clicked(gtx) {
						sr.rowsFolded[sec.ID] = !sr.rowsFolded[sec.ID]
					}
					rowsFolded := sr.rowsFolded[sec.ID]
					if query != "" {
						rowsFolded = false
					}
					rowsVisible = !rowsFolded
					rowCountStr := strconv.Itoa(len(filteredRows))
					rowsTitle := sec.RowsCollapsibleTitle
					toggleInset := layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(8)}
					if card.NoPad {
						toggleInset = layout.Inset{Top: unit.Dp(10), Bottom: unit.Dp(10), Left: unit.Dp(14), Right: unit.Dp(14)}
					}
					body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return rowsToggleClk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return toggleInset.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								icon := IconChevronDown
								if rowsFolded {
									icon = IconChevronRight
								}
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return DrawIcon(gtx, icon, unit.Dp(12), th.Palette.Muted)
									}),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return layout.Inset{Left: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
											return th.Text(gtx, FontUIMedium(), unit.Sp(13), th.Palette.InkSoft, rowsTitle)
										})
									}),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return layout.Inset{Left: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
											return th.Badge(gtx, rowCountStr, BadgeNeutral)
										})
									}),
								)
							})
						})
					}))
					if rowsVisible {
						body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							st := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
							paint.Fill(gtx.Ops, th.Palette.Hair)
							st.Pop()
							return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
						}))
					}
				}
				if rowsVisible {
					rowsToRender := filteredRows
					remaining := 0
					if sec.PageLimit > 0 && query == "" {
						limit := sr.pageShown[sec.ID]
						if limit <= 0 {
							limit = sec.PageLimit
						}
						if len(filteredRows) > limit {
							rowsToRender = filteredRows[:limit]
							remaining = len(filteredRows) - limit
						}
					}
					for i, fr := range rowsToRender {
						row := fr.row
						rIdx := fr.idx
						divider := i < len(rowsToRender)-1 || remaining > 0
						body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return sr.layoutListRow(gtx, th, secKey, sec.ID, rIdx, row, divider, cb)
						}))
					}
					if remaining > 0 {
						moreClk := sr.click("secmore:" + secKey + ":" + sec.ID)
						if moreClk.Clicked(gtx) {
							step := sec.PageLimit
							if step <= 0 {
								step = 20
							}
							sr.pageShown[sec.ID] = len(rowsToRender) + step
						}
						body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Top: unit.Dp(10), Bottom: unit.Dp(10), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return HardwareButton{
									Label:   "Show more (" + strconv.Itoa(remaining) + " remaining)",
									Variant: ButtonSecondary,
									Compact: true,
								}.Layout(gtx, th, moreClk)
							})
						}))
					}
				}
			} else if len(sec.ToggleChips) == 0 && sec.Form == nil && len(sec.Markdown) == 0 && len(sec.Diff) == 0 && sec.EmptyText != "" {
				emptyInset := layout.Inset{}
				if card.NoPad {
					emptyInset = layout.Inset{Top: unit.Dp(12), Bottom: unit.Dp(12), Left: unit.Dp(14), Right: unit.Dp(14)}
				}
				body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return emptyInset.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, sec.EmptyText)
					})
				}))
			}

			// Markdown blocks.
			if len(sec.Markdown) > 0 {
				mv := sr.mdView("md:"+secKey+":"+sec.ID, sec.Markdown, cb.OnOpenExternal)
				body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if card.NoPad {
						return layout.Inset{Top: unit.Dp(12), Bottom: unit.Dp(12), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return mv.Layout(gtx, th)
						})
					}
					return mv.Layout(gtx, th)
				}))
			}

			// Diff hunks.
			if len(sec.Diff) > 0 {
				diffList, lines := sr.diffState("diff:"+secKey+":"+sec.ID, sec.Diff)
				body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return DiffView{Lines: lines, List: diffList}.Layout(gtx, th)
				}))
			}

			// Form (default position: after rows).
			if sec.Form != nil && !sec.FormFirst {
				if len(body) > 0 {
					body = append(body, layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout))
				}
				body = append(body, renderFormBlock())
			}

			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, body...)
		})
	}

	var outer []layout.FlexChild

	if sec.GroupLabel != "" {
		gl := strings.ToUpper(sec.GroupLabel)
		outer = append(outer, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(8), Left: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontMonoMedium(), unit.Sp(11), th.Palette.Muted, gl)
			})
		}))
	}

	// Optional section-attached inline toolbar (SearchPlaceholder + Tabs), matching Web Hub `.toolbar`.
	if sec.SearchPlaceholder != "" || len(sec.Tabs) > 0 {
		outer = append(outer, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Bottom: unit.Dp(12)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return sr.layoutSectionToolbar(gtx, th, secKey, sec, cb)
			})
		}))
	}

	outer = append(outer, layout.Rigid(mainCard))

	if sec.AdvancedCLI != "" {
		disc := sr.disclosure("cli:"+secKey+":"+sec.ID, "Advanced / CLI")
		outer = append(outer,
			layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return disc.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
					return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontMono(), unit.Sp(12), th.Palette.Muted, sec.AdvancedCLI)
					})
				})
			}),
		)
	}

	if len(outer) == 1 {
		return mainCard(gtx)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, outer...)
}

func (sr *ScreenRenderer) layoutSectionToolbar(gtx layout.Context, th *Theme, secKey string, sec coreui.Section, cb ScreenCallbacks) layout.Dimensions {
	narrow := float32(gtx.Constraints.Max.X)/gtx.Metric.PxPerDp <= 640

	var searchWidget layout.Widget
	if sec.SearchPlaceholder != "" {
		sr.search.Placeholder = sec.SearchPlaceholder
		searchWidget = func(gtx layout.Context) layout.Dimensions {
			return sr.search.Layout(gtx, th)
		}
	}

	var tabsWidget layout.Widget
	if len(sec.Tabs) > 0 {
		segKey := "sectabs:" + secKey + ":" + sec.ID
		seg := sr.segments[segKey]
		if seg == nil {
			seg = &SegmentedControl{}
			sr.segments[segKey] = seg
		}
		opts := make([]SegmentOption, len(sec.Tabs))
		for i, t := range sec.Tabs {
			opts[i] = SegmentOption{Label: t.Label, Count: posCountStr(t.Count)}
			if t.Active {
				seg.Selected = i
			}
		}
		tabsWidget = func(gtx layout.Context) layout.Dimensions {
			dims, changed := seg.Layout(gtx, th, opts, false)
			if changed && seg.Selected >= 0 && seg.Selected < len(sec.Tabs) && cb.OnNavigate != nil {
				cb.OnNavigate(sec.Tabs[seg.Selected].Route)
			}
			return dims
		}
	}

	if searchWidget != nil && tabsWidget != nil {
		if narrow {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(searchWidget),
				layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
				layout.Rigid(tabsWidget),
			)
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, searchWidget),
			layout.Rigid(layout.Spacer{Width: unit.Dp(12)}.Layout),
			layout.Rigid(tabsWidget),
		)
	}
	if searchWidget != nil {
		return searchWidget(gtx)
	}
	if tabsWidget != nil {
		return tabsWidget(gtx)
	}
	return layout.Dimensions{}
}

func (sr *ScreenRenderer) layoutListRow(gtx layout.Context, th *Theme, secKey, secID string, rIdx int, row coreui.ListRow, divider bool, cb ScreenCallbacks) layout.Dimensions {
	// CRITICAL: call PillSwitch's widget.Bool.Update(gtx) BEFORE PillSwitch.Layout(gtx)!
	var rowToggle *widget.Bool
	if row.Toggle != nil {
		tk := secID + ":rowtoggle:" + row.ID
		rowToggle = sr.rowToggles[tk]
		if rowToggle == nil {
			rowToggle = &widget.Bool{Value: row.Toggle.Checked}
			sr.rowToggles[tk] = rowToggle
		}
		if rowToggle.Update(gtx) {
			act := row.Toggle.Action
			payload := make(map[string]string, len(act.Payload)+1)
			for k, v := range act.Payload {
				payload[k] = v
			}
			if rowToggle.Value {
				payload["enabled"] = "true"
			} else {
				payload["enabled"] = "false"
			}
			act.Payload = payload
			sr.dispatchAction(act, cb)
		}
	}

	var titleAccessory layout.Widget
	var rowPop *InfoPopover
	if row.InfoPopover != "" {
		rowPop = sr.popover("rowpop:"+secKey+":"+strconv.Itoa(rIdx)+":"+row.ID, row.InfoPopover)
		titleAccessory = func(gtx layout.Context) layout.Dimensions {
			return rowPop.LayoutTrigger(gtx, th)
		}
	}

	selectKey := "rowsel:" + secKey + ":" + strconv.Itoa(rIdx) + ":" + row.ID
	selectOpen := row.Select != nil && len(row.Select.Options) > 0 && sr.pickerOpen[selectKey]

	var trailing layout.Widget
	if len(row.Badges) > 0 || len(row.Segmented) > 0 || (row.Select != nil && len(row.Select.Options) > 0) || len(row.Actions) > 0 || rowToggle != nil {
		trailing = func(gtx layout.Context) layout.Dimensions {
			var ws []layout.Widget
			for _, b := range row.Badges {
				badge := b
				ws = append(ws, func(gtx layout.Context) layout.Dimensions {
					if badge.Icon != "" && badge.Icon != "lock" {
						return th.BadgeWithAgentIcon(gtx, badge.Label, badgeToneFromCore(badge.Tone), badge.Icon)
					}
					icon := IconNone
					if badge.Icon == "lock" {
						icon = IconLock
					}
					return th.BadgeWithIcon(gtx, badge.Label, badgeToneFromCore(badge.Tone), icon)
				})
			}
			if rowToggle != nil {
				tg := rowToggle
				ws = append(ws, func(gtx layout.Context) layout.Dimensions {
					return PillSwitch{}.Layout(gtx, th, tg)
				})
			}
			if len(row.Segmented) > 0 {
				segKey := "rowseg:" + secKey + ":" + strconv.Itoa(rIdx) + ":" + row.ID
				seg := sr.segments[segKey]
				if seg == nil {
					seg = &SegmentedControl{}
					sr.segments[segKey] = seg
				}
				opts := make([]SegmentOption, len(row.Segmented))
				for si, opt := range row.Segmented {
					opts[si] = SegmentOption{Label: opt.Label}
					if opt.Active {
						seg.Selected = si
					}
				}
				segOpts := row.Segmented
				ws = append(ws, func(gtx layout.Context) layout.Dimensions {
					dims, changed := seg.Layout(gtx, th, opts, len(opts) > 2)
					if changed && seg.Selected >= 0 && seg.Selected < len(segOpts) {
						sr.dispatchAction(segOpts[seg.Selected].Action, cb)
					}
					return dims
				})
			}
			if row.Select != nil && len(row.Select.Options) > 0 {
				sel := row.Select
				selLabel := sel.Options[0].Label
				for _, opt := range sel.Options {
					if opt.Value == sel.Value && opt.Label != "" {
						selLabel = opt.Label
						break
					}
				}
				selClk := sr.click(selectKey)
				if selClk.Clicked(gtx) {
					sr.pickerOpen[selectKey] = !sr.pickerOpen[selectKey]
					selectOpen = sr.pickerOpen[selectKey]
				}
				ws = append(ws, func(gtx layout.Context) layout.Dimensions {
					return HardwareButton{
						Label:   selLabel,
						Variant: ButtonSecondary,
						Icon:    IconChevronDown,
						Active:  selectOpen,
						Compact: true,
					}.Layout(gtx, th, selClk)
				})
			}
			for j, act := range row.Actions {
				a := act
				clk := sr.click("rowact:" + secKey + ":" + strconv.Itoa(rIdx) + ":" + strconv.Itoa(j) + ":" + a.ID)
				if clk.Clicked(gtx) {
					sr.dispatchAction(a, cb)
				}
				ws = append(ws, func(gtx layout.Context) layout.Dimensions {
					return actionButton(a, true).Layout(gtx, th, clk)
				})
			}
			return WrapRow(gtx, unit.Dp(6), unit.Dp(6), ws)
		}
	}

	var below layout.Widget
	if (rowPop != nil && rowPop.Open) || selectOpen || row.Hint != "" {
		below = func(gtx layout.Context) layout.Dimensions {
			var parts []layout.FlexChild
			if rowPop != nil && rowPop.Open {
				parts = append(parts, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return rowPop.LayoutPopover(gtx, th)
				}))
			}
			if selectOpen && row.Select != nil {
				sel := row.Select
				parts = append(parts, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					ws := make([]layout.Widget, 0, len(sel.Options))
					for oi, opt := range sel.Options {
						o := opt
						optClk := sr.click(selectKey + ":opt:" + strconv.Itoa(oi) + ":" + o.Value)
						if optClk.Clicked(gtx) {
							sr.pickerOpen[selectKey] = false
							act := sel.Action
							payload := make(map[string]string, len(act.Payload)+1)
							for k, v := range act.Payload {
								payload[k] = v
							}
							payload[sel.Name] = o.Value
							act.Payload = payload
							sr.dispatchAction(act, cb)
						}
						ws = append(ws, func(gtx layout.Context) layout.Dimensions {
							variant := ButtonSecondary
							if o.Value == sel.Value {
								variant = ButtonPrimary
							}
							return HardwareButton{Label: o.Label, Variant: variant, Compact: true}.Layout(gtx, th, optClk)
						})
					}
					return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
						return WrapRow(gtx, unit.Dp(6), unit.Dp(6), ws)
					})
				}))
			}
			if row.Hint != "" {
				hintCol := th.Palette.Muted
				if row.HintWarn {
					hintCol = th.Palette.WarnInk
				}
				parts = append(parts, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if row.HintCLI == "" {
						return th.Text(gtx, FontUI(), unit.Sp(12), hintCol, row.Hint)
					}
					disc := sr.disclosure("rowcli:"+secKey+":"+strconv.Itoa(rIdx)+":"+row.ID, "CLI")
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontUI(), unit.Sp(12), hintCol, row.Hint)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return disc.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontMono(), unit.Sp(11.5), th.Palette.Muted, row.HintCLI)
							})
						}),
					)
				}))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, parts...)
		}
	}

	hasDetails := row.Details != nil
	expandKey := secKey + ":rowexp:" + strconv.Itoa(rIdx) + ":" + row.ID
	expanded := hasDetails && sr.rowExpanded[expandKey]

	var rowClick, chevronClick *widget.Clickable
	switch {
	case hasDetails:
		expClick := sr.click(expandKey)
		chevClick := sr.click(expandKey + ":chev")
		if expClick.Clicked(gtx) || chevClick.Clicked(gtx) {
			sr.rowExpanded[expandKey] = !sr.rowExpanded[expandKey]
			expanded = sr.rowExpanded[expandKey]
		}
		rowClick = expClick
		chevronClick = chevClick
	case row.Route != "" && cb.OnNavigate != nil:
		navClick := sr.click("row:" + secKey + ":" + strconv.Itoa(rIdx) + ":" + row.ID)
		if navClick.Clicked(gtx) {
			cb.OnNavigate(row.Route)
		}
		rowClick = navClick
	}

	var leading layout.Widget
	if sr.selectMode && row.Selectable {
		selClk := sr.click("selbox:" + secID + ":" + row.ID)
		if selClk.Clicked(gtx) {
			if sr.selectedRows[row.ID] {
				delete(sr.selectedRows, row.ID)
			} else {
				sr.selectedRows[row.ID] = true
			}
		}
		checked := sr.selectedRows[row.ID]
		leading = func(gtx layout.Context) layout.Dimensions {
			return drawSelectCheckbox(gtx, th, checked, selClk)
		}
	}

	headerWidget := func(gtx layout.Context) layout.Dimensions {
		return ListRow{
			Title:          row.Title,
			Subtitle:       row.Subtitle,
			Meta:           row.Meta,
			Leading:        leading,
			TitleAccessory: titleAccessory,
			Stripe:         StripeColor(row.Stripe),
			StatusTone:     ledToneFromCore(row.StatusTone),
			HasStatusDot:   row.StatusTone != "",
			Muted:          row.Muted,
			Divider:        divider && !expanded,
			Expandable:     hasDetails,
			Expanded:       expanded,
			WrapText:       row.WrapText,
			Click:          rowClick,
			ChevronClick:   chevronClick,
			Trailing:       trailing,
			Below:          below,
		}.Layout(gtx, th)
	}

	if !expanded {
		return headerWidget(gtx)
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(headerWidget),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return sr.layoutRowDetails(gtx, th, expandKey, row, divider, cb)
		}),
	)
}

func (sr *ScreenRenderer) layoutRowDetails(gtx layout.Context, th *Theme, expandKey string, row coreui.ListRow, bottomDivider bool, cb ScreenCallbacks) layout.Dimensions {
	det := row.Details
	if det == nil {
		return layout.Dimensions{}
	}

	m := op.Record(gtx.Ops)
	dims := layout.Inset{
		Top:    unit.Dp(10),
		Bottom: unit.Dp(12),
		Left:   unit.Dp(16),
		Right:  unit.Dp(14),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		var parts []layout.FlexChild
		if det.Summary != "" {
			parts = append(parts, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.InkSoft, det.Summary)
			}))
		}
		if len(det.Facts) > 0 {
			if len(parts) > 0 {
				parts = append(parts, layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout))
			}
			for _, f := range det.Facts {
				fact := f
				parts = append(parts, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{Bottom: unit.Dp(3)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						valFont := FontUI()
						valSize := unit.Sp(12.5)
						if fact.Mono {
							valFont = FontMono()
							valSize = unit.Sp(12)
						}
						return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Baseline}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontUISemiBold(), unit.Sp(12), th.Palette.Muted, fact.Key+": ")
							}),
							layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, valFont, valSize, th.Palette.InkSoft, fact.Value)
							}),
						)
					})
				}))
			}
		}
		if len(det.Markdown) > 0 {
			if len(parts) > 0 {
				parts = append(parts, layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout))
			}
			mv := sr.mdView(expandKey+":md", det.Markdown, cb.OnOpenExternal)
			parts = append(parts, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return mv.Layout(gtx, th)
			}))
		}
		for i, nested := range det.Sections {
			ns := nested
			nIdx := i
			if len(parts) > 0 {
				parts = append(parts, layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout))
			}
			parts = append(parts, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return sr.layoutSection(gtx, th, expandKey+":sec:"+strconv.Itoa(nIdx), coreui.Screen{}, ns, "", nil, cb)
			}))
		}
		if len(det.Actions) > 0 || (row.Route != "" && cb.OnNavigate != nil) {
			if len(parts) > 0 {
				parts = append(parts, layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout))
			}
			parts = append(parts, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				var ws []layout.Widget
				for j, act := range det.Actions {
					a := act
					clk := sr.click(expandKey + ":act:" + strconv.Itoa(j) + ":" + a.ID)
					if clk.Clicked(gtx) {
						sr.dispatchAction(a, cb)
					}
					ws = append(ws, func(gtx layout.Context) layout.Dimensions {
						return actionButton(a, true).Layout(gtx, th, clk)
					})
				}
				if row.Route != "" && cb.OnNavigate != nil {
					openClk := sr.click(expandKey + ":open")
					if openClk.Clicked(gtx) {
						cb.OnNavigate(row.Route)
					}
					ws = append(ws, func(gtx layout.Context) layout.Dimensions {
						return HardwareButton{Label: "Open details", Variant: ButtonGhost, Compact: true}.Layout(gtx, th, openClk)
					})
				}
				return WrapRow(gtx, unit.Dp(8), unit.Dp(6), ws)
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, parts...)
	})
	call := m.Stop()

	w := gtx.Constraints.Max.X
	h := dims.Size.Y
	bg := clip.Rect(image.Rect(0, 0, w, h)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.SurfaceHead)
	bg.Pop()
	topDiv := clip.Rect(image.Rect(0, 0, w, 1)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.Hair)
	topDiv.Pop()
	barCol := StripeColor(row.Stripe)
	if barCol.A == 0 {
		barCol = th.Palette.Accent
	}
	bar := clip.Rect(image.Rect(0, 0, gtx.Dp(unit.Dp(3)), h)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, barCol)
	bar.Pop()
	call.Add(gtx.Ops)
	if bottomDivider {
		div := clip.Rect(image.Rect(0, h-1, w, h)).Push(gtx.Ops)
		paint.Fill(gtx.Ops, th.Palette.Hair)
		div.Pop()
	}
	return layout.Dimensions{Size: image.Pt(w, h)}
}

func isInlineSingleTextForm(formFirst bool, form *coreui.Form) bool {
	if !formFirst || form == nil || len(form.Fields) != 1 {
		return false
	}
	f := form.Fields[0]
	return f.Kind == coreui.FieldText && f.Help == ""
}

func (sr *ScreenRenderer) layoutForm(gtx layout.Context, th *Theme, form *coreui.Form, formFirst bool, cb ScreenCallbacks) layout.Dimensions {
	if isInlineSingleTextForm(formFirst, form) {
		return sr.layoutInlineForm(gtx, th, form, cb)
	}
	var children []layout.FlexChild

	for _, f := range form.Fields {
		field := f
		fk := form.ID + ":" + field.Name
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Bottom: unit.Dp(12)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return sr.layoutField(gtx, th, form, fk, field, cb)
			})
		}))
	}

	submitLabel := form.SubmitLabel
	if submitLabel == "" {
		submitLabel = "Save"
	}
	submitClick := sr.click("formsubmit:" + form.ID)
	if submitClick.Clicked(gtx) {
		sr.submitForm(form, cb)
	}

	submitVariant := ButtonPrimary
	switch form.Action.Tone {
	case coreui.ActionTonePrimary:
		submitVariant = ButtonPrimary
	case coreui.ActionToneDanger:
		submitVariant = ButtonDanger
	case coreui.ActionToneDefault:
		submitVariant = ButtonSecondary
	}

	children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		ws := make([]layout.Widget, 0, 1+len(form.SecondaryActions))
		ws = append(ws, func(gtx layout.Context) layout.Dimensions {
			return HardwareButton{
				Label:   submitLabel,
				Variant: submitVariant,
			}.Layout(gtx, th, submitClick)
		})
		for i, secAct := range form.SecondaryActions {
			a := secAct
			clk := sr.click("formsec:" + form.ID + ":" + strconv.Itoa(i) + ":" + a.ID)
			if clk.Clicked(gtx) {
				sr.dispatchFormSecondaryAction(form, a, cb)
			}
			ws = append(ws, func(gtx layout.Context) layout.Dimensions {
				return actionButton(a, false).Layout(gtx, th, clk)
			})
		}
		return WrapRow(gtx, unit.Dp(8), unit.Dp(8), ws)
	}))

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
}

func (sr *ScreenRenderer) layoutInlineForm(gtx layout.Context, th *Theme, form *coreui.Form, cb ScreenCallbacks) layout.Dimensions {
	sr.ensureMaps()
	field := form.Fields[0]
	fk := form.ID + ":" + field.Name
	ti := sr.inputs[fk]
	if ti == nil {
		ti = &TextInput{
			Placeholder: field.Placeholder,
			Mono:        isTechnicalField(field),
			ReadOnly:    field.ReadOnly,
		}
		sr.inputs[fk] = ti
	}
	ti.Placeholder = field.Placeholder
	ti.Editor.SingleLine = true
	ti.Editor.Submit = true

	submitted := false
	for {
		ev, ok := ti.Editor.Update(gtx)
		if !ok {
			break
		}
		if _, isSub := ev.(widget.SubmitEvent); isSub {
			submitted = true
		} else {
			sr.dirty[fk] = true
		}
	}
	if submitted {
		sr.submitForm(form, cb)
	}

	submitLabel := form.SubmitLabel
	if submitLabel == "" {
		submitLabel = "Save"
	}
	submitClick := sr.click("formsubmit:" + form.ID)
	if submitClick.Clicked(gtx) {
		sr.submitForm(form, cb)
	}

	submitVariant := ButtonPrimary
	switch form.Action.Tone {
	case coreui.ActionTonePrimary:
		submitVariant = ButtonPrimary
	case coreui.ActionToneDanger:
		submitVariant = ButtonDanger
	case coreui.ActionToneDefault:
		submitVariant = ButtonSecondary
	}

	secClicks := make([]*widget.Clickable, len(form.SecondaryActions))
	for i, secAct := range form.SecondaryActions {
		a := secAct
		clk := sr.click("formsec:" + form.ID + ":" + strconv.Itoa(i) + ":" + a.ID)
		if clk.Clicked(gtx) {
			sr.dispatchFormSecondaryAction(form, a, cb)
		}
		secClicks[i] = clk
	}

	// On narrow viewports (e.g. 720px window with sidebar), stack buttons below the full-width input.
	if gtx.Constraints.Max.X < gtx.Dp(unit.Dp(560)) {
		ws := make([]layout.Widget, 0, 1+len(form.SecondaryActions))
		ws = append(ws, func(gtx layout.Context) layout.Dimensions {
			return HardwareButton{
				Label:   submitLabel,
				Variant: submitVariant,
			}.Layout(gtx, th, submitClick)
		})
		for i, secAct := range form.SecondaryActions {
			a := secAct
			clk := secClicks[i]
			ws = append(ws, func(gtx layout.Context) layout.Dimensions {
				return actionButton(a, false).Layout(gtx, th, clk)
			})
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return ti.Layout(gtx, th)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return WrapRow(gtx, unit.Dp(8), unit.Dp(8), ws)
			}),
		)
	}

	row := make([]layout.FlexChild, 0, 3+2*len(form.SecondaryActions))
	row = append(row,
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return ti.Layout(gtx, th)
		}),
		layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return HardwareButton{
				Label:   submitLabel,
				Variant: submitVariant,
			}.Layout(gtx, th, submitClick)
		}),
	)
	for i, secAct := range form.SecondaryActions {
		a := secAct
		clk := secClicks[i]
		row = append(row,
			layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return actionButton(a, false).Layout(gtx, th, clk)
			}),
		)
	}
	return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, row...)
}

func (sr *ScreenRenderer) dispatchFormSecondaryAction(form *coreui.Form, a coreui.Action, cb ScreenCallbacks) {
	if a.Kind == coreui.ActionMutate && len(a.Payload) == 0 {
		sr.submitFormWithAction(form, a, cb)
		return
	}
	sr.dispatchAction(a, cb)
}

func (sr *ScreenRenderer) layoutField(gtx layout.Context, th *Theme, form *coreui.Form, fk string, f coreui.Field, cb ScreenCallbacks) layout.Dimensions {
	switch f.Kind {
	case coreui.FieldToggle:
		tg := sr.toggles[fk]
		if tg == nil {
			tg = &widget.Bool{Value: f.Value == "true"}
			sr.toggles[fk] = tg
		}
		if tg.Update(gtx) {
			sr.dirty[fk] = true
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return PillSwitch{Label: f.Label}.Layout(gtx, th, tg)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if f.Help == "" {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.Muted, f.Help)
				})
			}),
		)

	case coreui.FieldCheckboxes:
		var rows []layout.FlexChild
		if f.Label != "" {
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Bottom: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Ink, f.Label)
				})
			}))
		}
		ws := make([]layout.Widget, 0, len(f.Options))
		for _, opt := range f.Options {
			o := opt
			ck := fk + ":" + o.Value
			b := sr.checkboxes[ck]
			if b == nil {
				b = &widget.Bool{}
				sr.checkboxes[ck] = b
			}
			// ALWAYS call Update(gtx) BEFORE Checkbox.Layout(gtx).
			if b.Update(gtx) {
				sr.dirty[fk] = true
			}
			ws = append(ws, func(gtx layout.Context) layout.Dimensions {
				return Checkbox{Label: o.Label}.Layout(gtx, th, b)
			})
		}
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return WrapRow(gtx, unit.Dp(14), unit.Dp(8), ws)
		}))
		if f.Help != "" {
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.Muted, f.Help)
				})
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)

	case coreui.FieldSegmented, coreui.FieldSelect:
		seg := sr.segments[fk]
		if seg == nil {
			seg = &SegmentedControl{}
			sr.segments[fk] = seg
		}
		opts := make([]SegmentOption, len(f.Options))
		for i, o := range f.Options {
			opts[i] = SegmentOption{Label: o.Label}
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Bottom: unit.Dp(5)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Ink, f.Label)
				})
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				dims, changed := seg.Layout(gtx, th, opts, len(opts) > 4)
				if changed {
					sr.dirty[fk] = true
				}
				return dims
			}),
		)

	case coreui.FieldCode, coreui.FieldTextarea:
		ce := sr.codeEditors[fk]
		if ce == nil {
			ce = &CodeEditor{}
			ce.SetContent(f.Label, f.Value)
			sr.codeEditors[fk] = ce
		}
		ce.OnSave = func(_ string) {
			sr.submitForm(form, cb)
		}
		return ce.Layout(gtx, th)

	default:
		ti := sr.inputs[fk]
		if ti == nil {
			ti = &TextInput{Placeholder: f.Placeholder, Masked: f.Kind == coreui.FieldSecret, Mono: isTechnicalField(f), ReadOnly: f.ReadOnly}
			ti.Editor.SingleLine = true
			sr.inputs[fk] = ti
		}
		for {
			if _, ok := ti.Editor.Update(gtx); !ok {
				break
			}
			sr.dirty[fk] = true
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Bottom: unit.Dp(5)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Ink, f.Label)
				})
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(500)))
				return ti.Layout(gtx, th)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if f.Help == "" {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.Muted, f.Help)
				})
			}),
		)
	}
}

func (sr *ScreenRenderer) submitForm(form *coreui.Form, cb ScreenCallbacks) {
	if form == nil {
		return
	}
	sr.submitFormWithAction(form, form.Action, cb)
}

func (sr *ScreenRenderer) submitFormWithAction(form *coreui.Form, act coreui.Action, cb ScreenCallbacks) {
	if form == nil || cb.OnAction == nil {
		return
	}
	payload := make(map[string]string, len(act.Payload)+len(form.Fields))
	for k, v := range act.Payload {
		payload[k] = v
	}
	var secretField string
	var secretBytes []byte

	for _, f := range form.Fields {
		fk := form.ID + ":" + f.Name
		switch f.Kind {
		case coreui.FieldToggle:
			if tg := sr.toggles[fk]; tg != nil {
				if tg.Value {
					payload[f.Name] = "true"
				} else {
					payload[f.Name] = "false"
				}
			}
		case coreui.FieldCheckboxes:
			var chosen []string
			for _, opt := range f.Options {
				if b := sr.checkboxes[fk+":"+opt.Value]; b != nil && b.Value {
					chosen = append(chosen, opt.Value)
				}
			}
			payload[f.Name] = strings.Join(chosen, ",")
		case coreui.FieldSegmented, coreui.FieldSelect:
			if seg := sr.segments[fk]; seg != nil && seg.Selected >= 0 && seg.Selected < len(f.Options) {
				payload[f.Name] = f.Options[seg.Selected].Value
			}
		case coreui.FieldCode, coreui.FieldTextarea:
			if ce := sr.codeEditors[fk]; ce != nil {
				payload[f.Name] = ce.Editor.Text()
			}
		case coreui.FieldSecret:
			// Extract write-only secret into a mutable []byte buffer and immediately clear the editor.
			if ti := sr.inputs[fk]; ti != nil {
				raw := []byte(ti.Editor.Text())
				ti.Editor.SetText("")
				if len(raw) > 0 {
					secretField = f.Name
					secretBytes = raw
				}
			}
		default:
			if ti := sr.inputs[fk]; ti != nil {
				payload[f.Name] = ti.Editor.Text()
			}
		}
	}
	act.Payload = payload
	for _, f := range form.Fields {
		delete(sr.dirty, form.ID+":"+f.Name)
	}
	cb.OnAction(act, secretField, secretBytes)
}

func (sr *ScreenRenderer) dispatchAction(act coreui.Action, cb ScreenCallbacks) {
	switch act.Kind {
	case coreui.ActionNavigate:
		if cb.OnNavigate != nil && act.Route != "" {
			cb.OnNavigate(act.Route)
		}
	case coreui.ActionOpenExternal:
		if cb.OnOpenExternal != nil && act.Target != "" {
			if safe, ok := ValidateExternalURL(act.Target); ok {
				cb.OnOpenExternal(safe)
			}
		}
	default:
		if cb.OnAction != nil {
			cb.OnAction(act, "", nil)
		}
	}
}

func actionButton(a coreui.Action, compact bool) HardwareButton {
	variant := ButtonSecondary
	switch a.Tone {
	case coreui.ActionTonePrimary:
		variant = ButtonPrimary
	case coreui.ActionToneDanger:
		variant = ButtonDanger
	}
	icon := IconNone
	if a.Kind == coreui.ActionOpenExternal {
		icon = IconExternal
	}
	return HardwareButton{
		Label:   a.Label,
		Variant: variant,
		Icon:    icon,
		Compact: compact,
	}
}

func ledToneFromCore(t coreui.Tone) LEDTone {
	switch t {
	case coreui.ToneLive:
		return LEDLive
	case coreui.ToneWarn:
		return LEDWarn
	case coreui.ToneAccent:
		return LEDAccent
	case coreui.ToneProblem:
		return LEDProblem
	default:
		return LEDMuted
	}
}

func formatRelativeUnix(ts int64) string {
	if ts <= 0 {
		return ""
	}
	d := time.Since(time.Unix(ts, 0))
	if d < time.Minute {
		return "now"
	}
	if d < time.Hour {
		return strconv.Itoa(int(d.Minutes())) + "m"
	}
	if d < 24*time.Hour {
		return strconv.Itoa(int(d.Hours())) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}

func formatClockUnix(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).Local().Format("15:04")
}

type filteredRow struct {
	idx int
	row coreui.ListRow
}

func (sr *ScreenRenderer) activeSearchQuery(scr coreui.Screen) string {
	if q := strings.TrimSpace(sr.search.Editor.Text()); q != "" {
		return q
	}
	if sr.searchCleared {
		return ""
	}
	return strings.TrimSpace(scr.SearchQuery)
}

func rowMatchesFilter(sec coreui.Section, r coreui.ListRow, needle string) bool {
	if needle == "" {
		return true
	}
	if strings.Contains(strings.ToLower(r.Title), needle) ||
		strings.Contains(strings.ToLower(r.Subtitle), needle) ||
		strings.Contains(strings.ToLower(r.Meta), needle) ||
		strings.Contains(strings.ToLower(r.ID), needle) ||
		strings.Contains(strings.ToLower(sec.Title), needle) {
		return true
	}
	for _, b := range r.Badges {
		if strings.Contains(strings.ToLower(b.Label), needle) {
			return true
		}
	}
	return false
}

func (sr *ScreenRenderer) filteredSectionRows(scr coreui.Screen, sec coreui.Section, query string) []filteredRow {
	if len(sec.Rows) == 0 {
		return nil
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	serverFiltered := needle != "" && strings.EqualFold(needle, strings.ToLower(strings.TrimSpace(scr.SearchQuery)))
	out := make([]filteredRow, 0, len(sec.Rows))
	for i, r := range sec.Rows {
		if needle == "" || serverFiltered || rowMatchesFilter(sec, r, needle) {
			out = append(out, filteredRow{idx: i, row: r})
		}
	}
	return out
}

func (sr *ScreenRenderer) shouldHideSectionForFilter(scr coreui.Screen, sec coreui.Section, query string) bool {
	if strings.TrimSpace(query) == "" {
		return false
	}
	// Only hide pure row-list sections that have zero matching rows under an active filter.
	if len(sec.Rows) == 0 || len(sec.Tiles) > 0 || len(sec.ToggleChips) > 0 || sec.Form != nil || len(sec.Markdown) > 0 || len(sec.Diff) > 0 {
		return false
	}
	return len(sr.filteredSectionRows(scr, sec, query)) == 0
}

func (sr *ScreenRenderer) collectSelectableRowIDs(scr coreui.Screen, query string) []string {
	var ids []string
	seen := make(map[string]struct{})
	for _, sec := range scr.Sections {
		if sr.shouldHideSectionForFilter(scr, sec, query) {
			continue
		}
		for _, fr := range sr.filteredSectionRows(scr, sec, query) {
			r := fr.row
			if !r.Selectable || r.ID == "" {
				continue
			}
			if _, dup := seen[r.ID]; dup {
				continue
			}
			seen[r.ID] = struct{}{}
			ids = append(ids, r.ID)
		}
	}
	return ids
}

func drawSelectCheckbox(gtx layout.Context, th *Theme, checked bool, clk *widget.Clickable) layout.Dimensions {
	draw := func(gtx layout.Context) layout.Dimensions {
		return layout.Inset{Top: unit.Dp(4), Bottom: unit.Dp(4), Left: unit.Dp(2), Right: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			sz := gtx.Dp(unit.Dp(17))
			rad := gtx.Dp(unit.Dp(4))
			rect := image.Rect(0, 0, sz, sz)
			if checked {
				FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Accent)
				StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Accent)
				pad := (sz - gtx.Dp(unit.Dp(11))) / 2
				st := op.Offset(image.Pt(pad, pad)).Push(gtx.Ops)
				DrawIcon(gtx, IconCheck, unit.Dp(11), th.Palette.BtnInkFg)
				st.Pop()
			} else {
				FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Surface)
				StrokeRoundedRect(gtx.Ops, rect, rad, 1.25, th.Palette.HairStrong)
			}
			return layout.Dimensions{Size: image.Pt(sz, sz)}
		})
	}
	if clk == nil {
		return draw(gtx)
	}
	return clk.Layout(gtx, draw)
}
