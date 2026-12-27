package nativeui

import (
	"image"
	"strconv"
	"strings"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"

	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

// BoardTab identifies the three Work Board triage queues.
type BoardTab int

const (
	BoardNeedsYou BoardTab = iota
	BoardRunning
	BoardDone
)

// BoardMessage is one turn in a Work Board thread.
type BoardMessage struct {
	Role      string // "Agent" or "You"
	Timestamp string
	Markdown  string
	Blocks    []coreui.MarkdownBlock
	Preview   *BoardHTMLPreview
}

// BoardHTMLPreview represents an inline sandboxed HTML preview attachment.
type BoardHTMLPreview struct {
	Title   string
	Summary string
	URL     string
	Metrics []string
}

// BoardThread is one selectable Work Board conversation.
type BoardThread struct {
	ID                   string
	Title                string
	Project              string
	Machine              string
	MachineID            string
	Branch               string
	PRURL                string
	Kind                 string
	Updated              string
	Tab                  BoardTab
	Tone                 LEDTone
	Status               string
	Messages             []BoardMessage
	EarlierMessages      []BoardMessage
	Actions              []coreui.Action
	RemoteActionsEnabled bool
	Badges               []coreui.Badge
}

// WorkBoardState holds interactive state for the Work Board split view.
type WorkBoardState struct {
	Tab              BoardTab
	SelectedID       string
	SelectedProject  string
	SelectedMachine  string
	ProjectOptions   []coreui.FieldOption
	MachineOptions   []coreui.FieldOption
	Threads          []BoardThread
	RunningGroups    []coreui.Section
	RecentResults    []coreui.ListRow
	Machines         []coreui.ListRow
	ReplyPlaceholder string
	CountLabel       string
	TabCounts        [3]int
	HasTabCounts     bool
	OnSelectTab      func(BoardTab)
	OnSelectID       func(string)
	OnSelectFilter   func(project, machine string)
	OnNavigate       func(route string)
	OnSendReply      func(threadID, reply string)
	OnAction         func(coreui.Action)
	OnOpenBrowser    func(url string)

	tabs           SegmentedControl
	threadList     widget.List
	readerList     widget.List
	doneExtrasList widget.List
	narrowShowRead bool
	backToListBtn  widget.Clickable
	projOpen       bool
	machOpen       bool
	projToggleBtn  widget.Clickable
	machToggleBtn  widget.Clickable
	prLinkBtn      widget.Clickable
	filterClicks   map[string]*widget.Clickable
	threadClicks   map[string]*widget.Clickable
	previewClicks  map[string]*widget.Clickable
	actionClicks   map[string]*widget.Clickable
	earlierOpen    map[string]*CollapsibleDisclosure
	mdViews        map[string]*MarkdownView
	replyEditor    widget.Editor
	sendBtn        widget.Clickable
	lastThreadKeys string
	optimisticMsgs map[string][]BoardMessage
}

func (wb *WorkBoardState) pruneStaleState() {
	var b strings.Builder
	liveThreads := make(map[string]struct{}, len(wb.Threads))
	liveMsgKeys := make(map[string]struct{}, len(wb.Threads)*2)
	liveActionKeys := make(map[string]struct{})
	for _, t := range wb.Threads {
		b.WriteString(t.ID)
		b.WriteByte('|')
		liveThreads[t.ID] = struct{}{}
		for idx := range t.Messages {
			liveMsgKeys[t.ID+":"+strconv.Itoa(idx+1)] = struct{}{}
		}
		for idx := range t.EarlierMessages {
			liveMsgKeys[t.ID+":earlier:"+strconv.Itoa(idx+1)] = struct{}{}
		}
		for idx := range t.Actions {
			liveActionKeys[t.ID+":act:"+strconv.Itoa(idx)] = struct{}{}
		}
	}
	sig := b.String()
	if sig == wb.lastThreadKeys {
		return
	}
	wb.lastThreadKeys = sig
	for k := range wb.threadClicks {
		if _, ok := liveThreads[k]; !ok {
			delete(wb.threadClicks, k)
		}
	}
	for k := range wb.previewClicks {
		if _, ok := liveMsgKeys[k]; !ok {
			delete(wb.previewClicks, k)
		}
	}
	for k := range wb.mdViews {
		if _, ok := liveMsgKeys[k]; !ok {
			delete(wb.mdViews, k)
		}
	}
	for k := range wb.actionClicks {
		if _, ok := liveActionKeys[k]; !ok {
			delete(wb.actionClicks, k)
		}
	}
	for k := range wb.earlierOpen {
		if _, ok := liveThreads[k]; !ok {
			delete(wb.earlierOpen, k)
		}
	}
}

func (wb *WorkBoardState) filterClick(k string) *widget.Clickable {
	if wb.filterClicks == nil {
		wb.filterClicks = make(map[string]*widget.Clickable)
	}
	if c, ok := wb.filterClicks[k]; ok {
		return c
	}
	c := &widget.Clickable{}
	wb.filterClicks[k] = c
	return c
}

func (wb *WorkBoardState) earlierDisclosure(threadID string, count int) *CollapsibleDisclosure {
	if wb.earlierOpen == nil {
		wb.earlierOpen = make(map[string]*CollapsibleDisclosure)
	}
	d, ok := wb.earlierOpen[threadID]
	if !ok {
		d = &CollapsibleDisclosure{}
		wb.earlierOpen[threadID] = d
	}
	d.Title = "Earlier in thread (" + strconv.Itoa(count) + ")"
	return d
}

func (wb *WorkBoardState) actionClick(k string) *widget.Clickable {
	if wb.actionClicks == nil {
		wb.actionClicks = make(map[string]*widget.Clickable)
	}
	if c, ok := wb.actionClicks[k]; ok {
		return c
	}
	c := &widget.Clickable{}
	wb.actionClicks[k] = c
	return c
}

func (wb *WorkBoardState) openSafeBrowser(rawURL string) {
	if wb.OnOpenBrowser == nil {
		return
	}
	if safe, ok := ValidateExternalURL(rawURL); ok {
		wb.OnOpenBrowser(safe)
	}
}

func (wb *WorkBoardState) threadClick(id string) *widget.Clickable {
	if wb.threadClicks == nil {
		wb.threadClicks = make(map[string]*widget.Clickable)
	}
	if c, ok := wb.threadClicks[id]; ok {
		return c
	}
	c := &widget.Clickable{}
	wb.threadClicks[id] = c
	return c
}

func (wb *WorkBoardState) previewClick(k string) *widget.Clickable {
	if wb.previewClicks == nil {
		wb.previewClicks = make(map[string]*widget.Clickable)
	}
	if c, ok := wb.previewClicks[k]; ok {
		return c
	}
	c := &widget.Clickable{}
	wb.previewClicks[k] = c
	return c
}

func (wb *WorkBoardState) mdView(k, src string, blocks []coreui.MarkdownBlock) *MarkdownView {
	if wb.mdViews == nil {
		wb.mdViews = make(map[string]*MarkdownView)
	}
	mv, ok := wb.mdViews[k]
	if !ok {
		mv = &MarkdownView{}
		wb.mdViews[k] = mv
	}
	mv.OnOpenLink = wb.openSafeBrowser
	mv.Source = src
	mv.Blocks = blocks
	return mv
}

func (wb *WorkBoardState) sendReplyFor(active *BoardThread, filtered []BoardThread, activeIdx int) {
	if active == nil {
		return
	}
	msg := strings.TrimSpace(wb.replyEditor.Text())
	if msg == "" {
		return
	}
	if wb.optimisticMsgs == nil {
		wb.optimisticMsgs = make(map[string][]BoardMessage)
	}
	wb.optimisticMsgs[active.ID] = append(wb.optimisticMsgs[active.ID], BoardMessage{
		Role:      "You",
		Timestamp: "just now",
		Markdown:  msg,
	})
	wb.replyEditor.SetText("")
	if wb.OnSendReply != nil {
		wb.OnSendReply(active.ID, msg)
	}
	// Auto-advance to the next thread on Needs you after replying.
	if wb.Tab == BoardNeedsYou && len(filtered) > 1 {
		nextIdx := (activeIdx + 1) % len(filtered)
		nextID := filtered[nextIdx].ID
		wb.SelectedID = nextID
		if wb.OnSelectID != nil {
			wb.OnSelectID(nextID)
		}
	}
}

// Layout renders the full-height Work Board split layout:
// top masthead + tabs + project/machine filters, left thread list (or RunningGroups / Done cards),
// right scrollable Markdown reader + Earlier-in-thread disclosure + PR/branch/kind pills +
// workflow/quick-reply actions + pinned reply dock. Below 760dp toggles list <-> reader.
func (wb *WorkBoardState) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	wb.pruneStaleState()
	wb.threadList.Axis = layout.Vertical
	wb.readerList.Axis = layout.Vertical
	wb.doneExtrasList.Axis = layout.Vertical
	wb.tabs.Selected = int(wb.Tab)

	winWdp := float32(gtx.Constraints.Max.X) / gtx.Metric.PxPerDp
	narrow := winWdp < 760

	counts := [3]int{}
	if wb.HasTabCounts {
		counts = wb.TabCounts
	} else {
		for _, t := range wb.Threads {
			if int(t.Tab) >= 0 && int(t.Tab) < len(counts) {
				counts[t.Tab]++
			}
		}
	}

	var filtered []BoardThread
	for _, t := range wb.Threads {
		if t.Tab == wb.Tab {
			filtered = append(filtered, t)
		}
	}

	var active *BoardThread
	activeIdx := -1
	for i := range filtered {
		if filtered[i].ID == wb.SelectedID {
			active = &filtered[i]
			activeIdx = i
			break
		}
	}
	if active == nil && len(filtered) > 0 {
		active = &filtered[0]
		activeIdx = 0
		wb.SelectedID = active.ID
	}

	// Keyboard shortcuts: Cmd/Ctrl+Enter (send), Esc (back to list / close filter),
	// Left/Right (prev/next thread when reply editor not focused), 1..9 (quick-select / quick-reply).
	editorFocused := gtx.Focused(&wb.replyEditor)
	event.Op(gtx.Ops, wb)
	for {
		ev, ok := gtx.Event(
			key.Filter{Name: key.NameReturn, Required: key.ModShortcut},
			key.Filter{Name: key.NameEnter, Required: key.ModShortcut},
			key.Filter{Name: key.NameEscape},
			key.Filter{Name: key.NameLeftArrow},
			key.Filter{Name: key.NameRightArrow},
			key.Filter{Name: "1"},
			key.Filter{Name: "2"},
			key.Filter{Name: "3"},
			key.Filter{Name: "4"},
			key.Filter{Name: "5"},
			key.Filter{Name: "6"},
			key.Filter{Name: "7"},
			key.Filter{Name: "8"},
			key.Filter{Name: "9"},
		)
		if !ok {
			break
		}
		ke, isKey := ev.(key.Event)
		if !isKey || ke.State != key.Press {
			continue
		}
		switch {
		case ke.Name == key.NameReturn || ke.Name == key.NameEnter:
			if ke.Modifiers.Contain(key.ModShortcut) && active != nil {
				wb.sendReplyFor(active, filtered, activeIdx)
			}
		case ke.Name == key.NameEscape:
			if wb.projOpen || wb.machOpen {
				wb.projOpen = false
				wb.machOpen = false
			} else if narrow && wb.narrowShowRead {
				wb.narrowShowRead = false
			}
		case ke.Name == key.NameLeftArrow:
			if !editorFocused && len(filtered) > 1 && activeIdx >= 0 {
				prev := (activeIdx - 1 + len(filtered)) % len(filtered)
				wb.SelectedID = filtered[prev].ID
				if wb.OnSelectID != nil {
					wb.OnSelectID(wb.SelectedID)
				}
			}
		case ke.Name == key.NameRightArrow:
			if !editorFocused && len(filtered) > 1 && activeIdx >= 0 {
				next := (activeIdx + 1) % len(filtered)
				wb.SelectedID = filtered[next].ID
				if wb.OnSelectID != nil {
					wb.OnSelectID(wb.SelectedID)
				}
			}
		case !editorFocused && len(ke.Name) == 1 && ke.Name[0] >= '1' && ke.Name[0] <= '9':
			n := int(ke.Name[0] - '1')
			if n >= 0 && n < len(filtered) {
				wb.SelectedID = filtered[n].ID
				if narrow {
					wb.narrowShowRead = true
				}
				if wb.OnSelectID != nil {
					wb.OnSelectID(wb.SelectedID)
				}
			}
		}
	}

	if wb.backToListBtn.Clicked(gtx) {
		wb.narrowShowRead = false
	}
	if wb.projToggleBtn.Clicked(gtx) {
		wb.projOpen = !wb.projOpen
		if wb.projOpen {
			wb.machOpen = false
		}
	}
	if wb.machToggleBtn.Clicked(gtx) {
		wb.machOpen = !wb.machOpen
		if wb.machOpen {
			wb.projOpen = false
		}
	}
	if wb.sendBtn.Clicked(gtx) && active != nil {
		wb.sendReplyFor(active, filtered, activeIdx)
	}

	padX := unit.Dp(24)
	padTop := unit.Dp(20)
	if winWdp <= 720 {
		padX = unit.Dp(16)
		padTop = unit.Dp(14)
	} else if winWdp <= 1000 {
		padX = unit.Dp(20)
	}

	return layout.Inset{
		Top:    padTop,
		Bottom: unit.Dp(16),
		Left:   padX,
		Right:  padX,
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return PageMasthead{
					Title:  "Board",
					Stripe: StripeColor("board"),
					Count:  wb.CountLabel,
					Actions: func(gtx layout.Context) layout.Dimensions {
						dims, changed := wb.tabs.Layout(gtx, th, []SegmentOption{
							{Label: "Needs you", Count: posCountStr(counts[BoardNeedsYou])},
							{Label: "Running", Count: posCountStr(counts[BoardRunning])},
							{Label: "Done", Count: posCountStr(counts[BoardDone])},
						}, false)
						if changed {
							wb.Tab = BoardTab(wb.tabs.Selected)
							wb.narrowShowRead = false
							if wb.OnSelectTab != nil {
								wb.OnSelectTab(wb.Tab)
							}
						}
						return dims
					},
				}.Layout(gtx, th)
			}),
			// Optional Project & Machine filters row.
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return wb.layoutFilterBar(gtx, th)
			}),
			// Main workspace area.
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				// Done tab with no threads but RecentResults/Machines still renders those cards cleanly.
				if active == nil {
					if wb.Tab == BoardDone && (len(wb.RecentResults) > 0 || len(wb.Machines) > 0) {
						return wb.layoutDoneOverview(gtx, th)
					}
					return wb.layoutEmptyState(gtx, th)
				}

				if narrow {
					if wb.narrowShowRead {
						return wb.layoutReaderPane(gtx, th, active, true)
					}
					return wb.layoutLeftPane(gtx, th, filtered, true)
				}

				return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						listW := gtx.Dp(unit.Dp(310))
						if winWdp < 960 {
							listW = gtx.Dp(unit.Dp(260))
						}
						gtx.Constraints.Min.X = listW
						gtx.Constraints.Max.X = listW
						return wb.layoutLeftPane(gtx, th, filtered, false)
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(14)}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return wb.layoutReaderPane(gtx, th, active, false)
					}),
				)
			}),
		)
	})
}

func (wb *WorkBoardState) layoutFilterBar(gtx layout.Context, th *Theme) layout.Dimensions {
	hasProj := len(wb.ProjectOptions) > 1
	hasMach := len(wb.MachineOptions) > 1
	if !hasProj && !hasMach {
		return layout.Dimensions{}
	}

	projLabel := "All projects"
	for _, opt := range wb.ProjectOptions {
		if opt.Value == wb.SelectedProject && opt.Label != "" {
			projLabel = opt.Label
			break
		}
	}
	machLabel := "All machines"
	for _, opt := range wb.MachineOptions {
		if opt.Value == wb.SelectedMachine && opt.Label != "" {
			machLabel = opt.Label
			break
		}
	}

	return layout.Inset{Bottom: unit.Dp(12)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		var rows []layout.FlexChild
		var controls []layout.Widget
		if hasProj {
			controls = append(controls, func(gtx layout.Context) layout.Dimensions {
				icon := IconChevronDown
				if wb.projOpen {
					icon = IconChevronRight
				}
				return HardwareButton{
					Label:   "Project: " + projLabel,
					Variant: ButtonSecondary,
					Icon:    icon,
					Active:  wb.projOpen || wb.SelectedProject != "",
					Compact: true,
				}.Layout(gtx, th, &wb.projToggleBtn)
			})
		}
		if hasMach {
			controls = append(controls, func(gtx layout.Context) layout.Dimensions {
				icon := IconChevronDown
				if wb.machOpen {
					icon = IconChevronRight
				}
				return HardwareButton{
					Label:   "Machine: " + machLabel,
					Variant: ButtonSecondary,
					Icon:    icon,
					Active:  wb.machOpen || wb.SelectedMachine != "",
					Compact: true,
				}.Layout(gtx, th, &wb.machToggleBtn)
			})
		}
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return WrapRow(gtx, unit.Dp(8), unit.Dp(6), controls)
		}))

		if wb.projOpen && hasProj {
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return wb.layoutFilterOptions(gtx, th, "proj", wb.ProjectOptions, wb.SelectedProject, func(val string) {
						wb.SelectedProject = val
						wb.projOpen = false
						if wb.OnSelectFilter != nil {
							wb.OnSelectFilter(wb.SelectedProject, wb.SelectedMachine)
						}
					})
				}),
			)
		}
		if wb.machOpen && hasMach {
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return wb.layoutFilterOptions(gtx, th, "mach", wb.MachineOptions, wb.SelectedMachine, func(val string) {
						wb.SelectedMachine = val
						wb.machOpen = false
						if wb.OnSelectFilter != nil {
							wb.OnSelectFilter(wb.SelectedProject, wb.SelectedMachine)
						}
					})
				}),
			)
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
}

func (wb *WorkBoardState) layoutFilterOptions(gtx layout.Context, th *Theme, prefix string, opts []coreui.FieldOption, selected string, onPick func(string)) layout.Dimensions {
	widgets := make([]layout.Widget, 0, len(opts))
	for i, opt := range opts {
		o := opt
		clk := wb.filterClick(prefix + ":" + strconv.Itoa(i) + ":" + o.Value)
		if clk.Clicked(gtx) {
			onPick(o.Value)
		}
		widgets = append(widgets, func(gtx layout.Context) layout.Dimensions {
			variant := ButtonSecondary
			if o.Value == selected {
				variant = ButtonPrimary
			}
			return HardwareButton{
				Label:   o.Label,
				Variant: variant,
				Compact: true,
			}.Layout(gtx, th, clk)
		})
	}
	return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
		return WrapRow(gtx, unit.Dp(6), unit.Dp(6), widgets)
	})
}

func (wb *WorkBoardState) layoutLeftPane(gtx layout.Context, th *Theme, threads []BoardThread, narrow bool) layout.Dimensions {
	// On Running tab with RunningGroups, show grouped headers alongside selectable rows.
	if wb.Tab == BoardRunning && len(wb.RunningGroups) > 0 {
		return wb.layoutRunningGroupsList(gtx, th, narrow)
	}
	if wb.Tab == BoardDone && (len(wb.RecentResults) > 0 || len(wb.Machines) > 0) {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return wb.layoutThreadList(gtx, th, threads, narrow)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return wb.layoutDoneCompactExtras(gtx, th)
			}),
		)
	}
	return wb.layoutThreadList(gtx, th, threads, narrow)
}

func (wb *WorkBoardState) layoutRunningGroupsList(gtx layout.Context, th *Theme, narrow bool) layout.Dimensions {
	rad := gtx.Dp(unit.Dp(8))
	rect := image.Rectangle{Max: gtx.Constraints.Max}

	FillRoundedRect(gtx.Ops, rect.Add(image.Pt(0, gtx.Dp(unit.Dp(2)))), rad, th.Palette.Shadow)
	FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Surface)
	cl := clip.Rect(rect).Push(gtx.Ops)

	// Flatten groups into display entries for smooth scrolling.
	type entry struct {
		isHeader bool
		title    string
		count    int
		row      coreui.ListRow
		threadID string
	}
	var entries []entry
	for _, g := range wb.RunningGroups {
		entries = append(entries, entry{isHeader: true, title: g.Title, count: g.Count})
		for _, r := range g.Rows {
			tid := extractThreadIDFromRoute(r.Route)
			if tid == "" {
				tid = r.ID
			}
			entries = append(entries, entry{row: r, threadID: tid})
		}
	}

	dims := wb.threadList.Layout(gtx, len(entries), func(gtx layout.Context, i int) layout.Dimensions {
		en := entries[i]
		if en.isHeader {
			m := op.Record(gtx.Ops)
			hDims := layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(8), Left: unit.Dp(14), Right: unit.Dp(12)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUISemiBold(), unit.Sp(11.5), th.Palette.Muted, strings.ToUpper(en.title))
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if en.count <= 0 {
							return layout.Dimensions{}
						}
						return th.Badge(gtx, strconv.Itoa(en.count), BadgeNeutral)
					}),
				)
			})
			call := m.Stop()
			w := gtx.Constraints.Max.X
			bg := clip.Rect(image.Rect(0, 0, w, hDims.Size.Y)).Push(gtx.Ops)
			paint.Fill(gtx.Ops, th.Palette.SurfaceHead)
			bg.Pop()
			div := clip.Rect(image.Rect(0, hDims.Size.Y-1, w, hDims.Size.Y)).Push(gtx.Ops)
			paint.Fill(gtx.Ops, th.Palette.Hair)
			div.Pop()
			call.Add(gtx.Ops)
			return layout.Dimensions{Size: image.Pt(w, hDims.Size.Y)}
		}
		clk := wb.threadClick(en.threadID)
		if clk.Clicked(gtx) {
			wb.SelectedID = en.threadID
			if narrow {
				wb.narrowShowRead = true
			}
			if wb.OnSelectID != nil {
				wb.OnSelectID(en.threadID)
			}
		}
		selected := en.threadID == wb.SelectedID
		return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return ListRow{
				Title:        en.row.Title,
				Subtitle:     en.row.Subtitle,
				Meta:         en.row.Meta,
				Stripe:       BrandStripes[4],
				StatusTone:   ledToneFromCore(en.row.StatusTone),
				HasStatusDot: en.row.StatusTone != "",
				Active:       selected,
				Divider:      i < len(entries)-1,
			}.Layout(gtx, th)
		})
	})

	cl.Pop()
	DrawTopBevel(gtx.Ops, rect, rad, th.Palette.Bevel)
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Hair)
	return dims
}

func (wb *WorkBoardState) layoutDoneOverview(gtx layout.Context, th *Theme) layout.Dimensions {
	return wb.doneExtrasList.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
		return wb.layoutDoneCompactExtras(gtx, th)
	})
}

func (wb *WorkBoardState) layoutDoneCompactExtras(gtx layout.Context, th *Theme) layout.Dimensions {
	var children []layout.FlexChild
	if len(wb.RecentResults) > 0 {
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return SectionCard{
				Title: "Recent reply results",
				Count: strconv.Itoa(len(wb.RecentResults)),
				NoPad: true,
			}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
				maxShow := min(len(wb.RecentResults), 5)
				rows := make([]layout.FlexChild, 0, maxShow)
				for i := 0; i < maxShow; i++ {
					r := wb.RecentResults[i]
					div := i < maxShow-1
					rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return ListRow{
							Title:        r.Title,
							Meta:         r.Meta,
							StatusTone:   ledToneFromCore(r.StatusTone),
							HasStatusDot: r.StatusTone != "",
							Divider:      div,
						}.Layout(gtx, th)
					}))
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
			})
		}))
	}
	if len(wb.Machines) > 0 {
		if len(children) > 0 {
			children = append(children, layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout))
		}
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return SectionCard{
				Title: "Reporting machines",
				Count: strconv.Itoa(len(wb.Machines)),
				NoPad: true,
			}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
				rows := make([]layout.FlexChild, 0, len(wb.Machines))
				for i, mRow := range wb.Machines {
					r := mRow
					div := i < len(wb.Machines)-1
					rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						var trailing layout.Widget
						if len(r.Badges) > 0 {
							trailing = func(gtx layout.Context) layout.Dimensions {
								var ws []layout.Widget
								for _, b := range r.Badges {
									bd := b
									ws = append(ws, func(gtx layout.Context) layout.Dimensions {
										return th.Badge(gtx, bd.Label, badgeToneFromCore(bd.Tone))
									})
								}
								return WrapRow(gtx, unit.Dp(4), unit.Dp(4), ws)
							}
						}
						return ListRow{
							Title:        r.Title,
							Subtitle:     r.Subtitle,
							Meta:         r.Meta,
							StatusTone:   ledToneFromCore(r.StatusTone),
							HasStatusDot: r.StatusTone != "",
							Divider:      div,
							Trailing:     trailing,
						}.Layout(gtx, th)
					}))
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
			})
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
}

func (wb *WorkBoardState) layoutEmptyState(gtx layout.Context, th *Theme) layout.Dimensions {
	queueName := "Needs you"
	queueDesc := "Threads waiting for your review, approval, or reply appear here."
	switch wb.Tab {
	case BoardNeedsYou:
		queueName = "Needs you"
		queueDesc = "Threads waiting for your review, approval, or reply appear here."
	case BoardRunning:
		queueName = "Running"
		queueDesc = "Active agent sessions currently working on your paired machines appear here."
	case BoardDone:
		queueName = "Done"
		queueDesc = "Completed and settled agent threads appear here."
	}

	gtx.Constraints.Min = gtx.Constraints.Max
	return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		maxW := min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(540)))
		gtx.Constraints.Min.X = min(maxW, gtx.Dp(unit.Dp(320)))
		gtx.Constraints.Max.X = maxW
		gtx.Constraints.Min.Y = 0
		return SectionCard{
			Title: "Nothing in " + queueName,
		}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(13.5), th.Palette.InkSoft, queueDesc)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.Muted, "Needs you: waiting for input · Running: actively executing · Done: finished threads.")
				}),
			)
		})
	})
}

func (wb *WorkBoardState) layoutThreadList(gtx layout.Context, th *Theme, threads []BoardThread, narrow bool) layout.Dimensions {
	rad := gtx.Dp(unit.Dp(8))
	rect := image.Rectangle{Max: gtx.Constraints.Max}

	FillRoundedRect(gtx.Ops, rect.Add(image.Pt(0, gtx.Dp(unit.Dp(2)))), rad, th.Palette.Shadow)
	FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Surface)
	cl := clip.Rect(rect).Push(gtx.Ops)

	dims := layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return wb.threadList.Layout(gtx, len(threads), func(gtx layout.Context, i int) layout.Dimensions {
			t := threads[i]
			clk := wb.threadClick(t.ID)
			if clk.Clicked(gtx) {
				wb.SelectedID = t.ID
				if narrow {
					wb.narrowShowRead = true
				}
				if wb.OnSelectID != nil {
					wb.OnSelectID(t.ID)
				}
			}
			selected := t.ID == wb.SelectedID
			return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				m := op.Record(gtx.Ops)
				rDims := layout.Inset{
					Top:    unit.Dp(12),
					Bottom: unit.Dp(12),
					Left:   unit.Dp(14),
					Right:  unit.Dp(12),
				}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.StatusLED(gtx, t.Tone, "")
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
								layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
									return th.TextAligned(gtx, FontUISemiBold(), unit.Sp(13), th.Palette.Ink, 0, 2, t.Title)
								}),
							)
						}),
						layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							meta := t.Project
							if meta != "" && t.Machine != "" {
								meta += " · " + t.Machine
							} else if meta == "" {
								meta = t.Machine
							}
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontMono(), unit.Sp(11), th.Palette.Muted, meta)
								}),
								layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
									return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
								}),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontMono(), unit.Sp(11), th.Palette.Muted, t.Updated)
								}),
							)
						}),
					)
				})
				call := m.Stop()

				w := gtx.Constraints.Max.X
				h := rDims.Size.Y
				if selected {
					st := clip.Rect(image.Rect(0, 0, w, h)).Push(gtx.Ops)
					paint.Fill(gtx.Ops, th.Palette.AccentSoft)
					st.Pop()
					bar := clip.Rect(image.Rect(0, 0, gtx.Dp(unit.Dp(3)), h)).Push(gtx.Ops)
					paint.Fill(gtx.Ops, BrandStripes[4])
					bar.Pop()
				}
				call.Add(gtx.Ops)
				if i < len(threads)-1 {
					div := clip.Rect(image.Rect(0, h-1, w, h)).Push(gtx.Ops)
					paint.Fill(gtx.Ops, th.Palette.Hair)
					div.Pop()
				}
				return layout.Dimensions{Size: image.Pt(w, h)}
			})
		})
	})

	cl.Pop()
	DrawTopBevel(gtx.Ops, rect, rad, th.Palette.Bevel)
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Hair)
	return dims
}

func (wb *WorkBoardState) layoutReaderPane(gtx layout.Context, th *Theme, active *BoardThread, showBack bool) layout.Dimensions {
	rad := gtx.Dp(unit.Dp(8))
	rect := image.Rectangle{Max: gtx.Constraints.Max}

	if active != nil && active.PRURL != "" && wb.prLinkBtn.Clicked(gtx) {
		wb.openSafeBrowser(active.PRURL)
	}

	FillRoundedRect(gtx.Ops, rect.Add(image.Pt(0, gtx.Dp(unit.Dp(2)))), rad, th.Palette.Shadow)
	FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Surface)
	cl := clip.Rect(rect).Push(gtx.Ops)

	dims := layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		// Thread header bar.
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if active == nil {
				return layout.Dimensions{}
			}
			hm := op.Record(gtx.Ops)
			hDims := layout.Inset{
				Top:    unit.Dp(12),
				Bottom: unit.Dp(12),
				Left:   unit.Dp(16),
				Right:  unit.Dp(16),
			}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				var headerRows []layout.FlexChild
				if showBack {
					headerRows = append(headerRows,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return HardwareButton{
								Label:   "< Back to list",
								Variant: ButtonGhost,
								Compact: true,
							}.Layout(gtx, th, &wb.backToListBtn)
						}),
						layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
					)
				}
				headerRows = append(headerRows,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
							layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontUIBold(), unit.Sp(15.5), th.Palette.Ink, active.Title)
							}),
							layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.StatusLED(gtx, active.Tone, active.Status)
							}),
						)
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						var pills []layout.Widget
						addBadge := func(txt string, tone BadgeTone) {
							if txt == "" {
								return
							}
							t := txt
							pills = append(pills, func(gtx layout.Context) layout.Dimensions {
								return th.Badge(gtx, t, tone)
							})
						}
						addBadge(active.Kind, BadgeWarn)
						addBadge(active.Project, BadgeNeutral)
						addBadge(active.Branch, BadgeAccent)
						addBadge(active.Machine, BadgeNeutral)
						hasActionPR := false
						for _, act := range active.Actions {
							if act.Kind == coreui.ActionOpenExternal && act.Target == active.PRURL {
								hasActionPR = true
								break
							}
						}
						if active.PRURL != "" && !hasActionPR {
							pills = append(pills, func(gtx layout.Context) layout.Dimensions {
								return HardwareButton{
									Label:   "Open PR",
									Variant: ButtonSecondary,
									Icon:    IconExternal,
									Compact: true,
								}.Layout(gtx, th, &wb.prLinkBtn)
							})
						}
						if len(pills) == 0 {
							return layout.Dimensions{}
						}
						return WrapRow(gtx, unit.Dp(6), unit.Dp(6), pills)
					}),
				)
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, headerRows...)
			})
			hCall := hm.Stop()
			headRect := image.Rect(0, 0, gtx.Constraints.Max.X, hDims.Size.Y)
			fillTopRoundedRect(gtx.Ops, headRect, rad, th.Palette.SurfaceHead)
			div := clip.Rect(image.Rect(0, hDims.Size.Y-1, headRect.Max.X, hDims.Size.Y)).Push(gtx.Ops)
			paint.Fill(gtx.Ops, th.Palette.Hair)
			div.Pop()
			hCall.Add(gtx.Ops)
			return layout.Dimensions{Size: headRect.Max}
		}),
		// Scrollable Markdown conversation body (including collapsible Earlier in thread).
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if active == nil {
				gtx.Constraints.Min = gtx.Constraints.Max
				return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(13.5), th.Palette.Muted, "No threads in this queue.")
				})
			}
			msgs := active.Messages
			if extra := wb.optimisticMsgs[active.ID]; len(extra) > 0 {
				msgs = append(append([]BoardMessage(nil), msgs...), extra...)
			}
			hasEarlier := len(active.EarlierMessages) > 0
			itemCount := len(msgs)
			if hasEarlier {
				itemCount++
			}
			return layout.Inset{Left: unit.Dp(16), Right: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return wb.readerList.Layout(gtx, itemCount, func(gtx layout.Context, i int) layout.Dimensions {
					if hasEarlier && i == 0 {
						disc := wb.earlierDisclosure(active.ID, len(active.EarlierMessages))
						return layout.Inset{Top: unit.Dp(12), Bottom: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return disc.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
								var earlierRows []layout.FlexChild
								for ei, em := range active.EarlierMessages {
									eIdx := ei
									eMsg := em
									if eIdx > 0 {
										earlierRows = append(earlierRows, layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout))
									}
									earlierRows = append(earlierRows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return wb.layoutMessage(gtx, th, active.ID+":earlier", eIdx, eMsg)
									}))
								}
								return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
									return layout.Flex{Axis: layout.Vertical}.Layout(gtx, earlierRows...)
								})
							})
						})
					}
					msgIdx := i
					if hasEarlier {
						msgIdx = i - 1
					}
					msg := msgs[msgIdx]
					return layout.Inset{Top: unit.Dp(14), Bottom: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return wb.layoutMessage(gtx, th, active.ID, msgIdx, msg)
					})
				})
			})
		}),
		// Optional workflow / quick-reply / preview actions row above reply dock (wraps cleanly).
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if active == nil || len(active.Actions) == 0 {
				return layout.Dimensions{}
			}
			return layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(8), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				btns := make([]layout.Widget, 0, len(active.Actions))
				for i, act := range active.Actions {
					a := act
					clk := wb.actionClick(active.ID + ":act:" + strconv.Itoa(i))
					if clk.Clicked(gtx) {
						if a.Kind == coreui.ActionOpenExternal {
							wb.openSafeBrowser(a.Target)
						} else if wb.OnAction != nil {
							wb.OnAction(a)
						}
					}
					btns = append(btns, func(gtx layout.Context) layout.Dimensions {
						return actionButton(a, true).Layout(gtx, th, clk)
					})
				}
				return WrapRow(gtx, unit.Dp(8), unit.Dp(6), btns)
			})
		}),
		// Pinned reply dock.
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return wb.layoutReplyDock(gtx, th)
		}),
	)

	cl.Pop()
	DrawTopBevel(gtx.Ops, rect, rad, th.Palette.Bevel)
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Hair)
	return dims
}

func (wb *WorkBoardState) layoutMessage(gtx layout.Context, th *Theme, keyPrefix string, idx int, msg BoardMessage) layout.Dimensions {
	k := keyPrefix + ":" + strconv.Itoa(idx+1)
	mv := wb.mdView(k, msg.Markdown, msg.Blocks)

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					tone := BadgeAccent
					if msg.Role == "You" {
						tone = BadgeNeutral
					}
					return th.Badge(gtx, msg.Role, tone)
				}),
				layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontMono(), unit.Sp(11), th.Palette.Muted, msg.Timestamp)
				}),
			)
		}),
		layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return mv.Layout(gtx, th)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if msg.Preview == nil {
				return layout.Dimensions{}
			}
			return layout.Inset{Top: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return wb.layoutHTMLPreviewCard(gtx, th, k, msg.Preview)
			})
		}),
	)
}

func (wb *WorkBoardState) layoutHTMLPreviewCard(gtx layout.Context, th *Theme, k string, prev *BoardHTMLPreview) layout.Dimensions {
	clk := wb.previewClick(k)
	if clk.Clicked(gtx) {
		wb.openSafeBrowser(prev.URL)
	}
	return SectionCard{
		Title: prev.Title,
		Count: "HTML preview",
		Trailing: func(gtx layout.Context) layout.Dimensions {
			return HardwareButton{
				Label:   "Open in browser",
				Variant: ButtonSecondary,
				Icon:    IconExternal,
				Compact: true,
			}.Layout(gtx, th, clk)
		},
	}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.InkSoft, prev.Summary)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if len(prev.Metrics) == 0 {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					ws := make([]layout.Widget, 0, len(prev.Metrics))
					for _, metric := range prev.Metrics {
						mStr := metric
						ws = append(ws, func(gtx layout.Context) layout.Dimensions {
							return th.Badge(gtx, mStr, BadgeSuccess)
						})
					}
					return WrapRow(gtx, unit.Dp(8), unit.Dp(6), ws)
				})
			}),
		)
	})
}

func (wb *WorkBoardState) layoutReplyDock(gtx layout.Context, th *Theme) layout.Dimensions {
	placeholder := wb.ReplyPlaceholder
	if placeholder == "" {
		placeholder = "Reply to thread… (Ctrl+Enter to send)"
	}

	m := op.Record(gtx.Ops)
	dims := layout.Inset{
		Top:    unit.Dp(10),
		Bottom: unit.Dp(10),
		Left:   unit.Dp(14),
		Right:  unit.Dp(14),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.End}.Layout(gtx,
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				em := op.Record(gtx.Ops)
				eDims := layout.Inset{
					Top:    unit.Dp(8),
					Bottom: unit.Dp(8),
					Left:   unit.Dp(10),
					Right:  unit.Dp(10),
				}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					if wb.replyEditor.Len() == 0 {
						th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, placeholder)
					}
					tm := op.Record(gtx.Ops)
					paint.ColorOp{Color: th.Palette.Ink}.Add(gtx.Ops)
					tc := tm.Stop()
					sm := op.Record(gtx.Ops)
					paint.ColorOp{Color: th.Palette.AccentSoft}.Add(gtx.Ops)
					sc := sm.Stop()
					return wb.replyEditor.Layout(gtx, th.Shaper, FontUI(), unit.Sp(13), tc, sc)
				})
				eCall := em.Stop()
				r := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, max(eDims.Size.Y, gtx.Dp(unit.Dp(36))))}
				rad := gtx.Dp(unit.Dp(6))
				FillRoundedRect(gtx.Ops, r, rad, th.Palette.Field)
				StrokeRoundedRect(gtx.Ops, r, rad, 1, th.Palette.HairStrong)
				eCall.Add(gtx.Ops)
				return layout.Dimensions{Size: r.Max}
			}),
			layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return HardwareButton{
					Label:   "Send",
					Variant: ButtonPrimary,
				}.Layout(gtx, th, &wb.sendBtn)
			}),
		)
	})
	call := m.Stop()

	rect := image.Rect(0, 0, gtx.Constraints.Max.X, dims.Size.Y)
	fillBottomRoundedRect(gtx.Ops, rect, gtx.Dp(unit.Dp(8)), th.Palette.SurfaceHead)
	div := clip.Rect(image.Rect(0, 0, rect.Max.X, 1)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.Hair)
	div.Pop()
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: rect.Max}
}

func extractThreadIDFromRoute(route string) string {
	idx := strings.IndexByte(route, '?')
	if idx < 0 {
		return ""
	}
	for _, part := range strings.Split(route[idx+1:], "&") {
		if strings.HasPrefix(part, "thread=") {
			return strings.TrimPrefix(part, "thread=")
		}
	}
	return ""
}
