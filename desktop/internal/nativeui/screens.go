package nativeui

import (
	"strconv"
	"strings"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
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
}

// ScreenRenderer holds reusable widget state across frames for rendering any declarative coreui.Screen.
type ScreenRenderer struct {
	ScreenSeq uint64

	scroll      widget.List
	backClick   widget.Clickable
	search      SearchInput
	tabs        SegmentedControl
	board       WorkBoardState
	lastScreenK string

	clicks      map[string]*widget.Clickable
	inputs      map[string]*TextInput
	codeEditors map[string]*CodeEditor
	toggles     map[string]*widget.Bool
	segments    map[string]*SegmentedControl
	disclosures map[string]*CollapsibleDisclosure
	popovers    map[string]*InfoPopover
	mdViews     map[string]*MarkdownView
	dirty       map[string]bool
}

func (sr *ScreenRenderer) ensureMaps() {
	if sr.clicks == nil {
		sr.clicks = make(map[string]*widget.Clickable)
		sr.inputs = make(map[string]*TextInput)
		sr.codeEditors = make(map[string]*CodeEditor)
		sr.toggles = make(map[string]*widget.Bool)
		sr.segments = make(map[string]*SegmentedControl)
		sr.disclosures = make(map[string]*CollapsibleDisclosure)
		sr.popovers = make(map[string]*InfoPopover)
		sr.mdViews = make(map[string]*MarkdownView)
		sr.dirty = make(map[string]bool)
	}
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
	routeChanged := !strings.HasPrefix(sr.lastScreenK, scr.Route+"|")
	sr.lastScreenK = keyStr

	if routeChanged {
		clear(sr.clicks)
		clear(sr.inputs)
		clear(sr.codeEditors)
		clear(sr.toggles)
		clear(sr.segments)
		clear(sr.disclosures)
		clear(sr.popovers)
		clear(sr.mdViews)
		clear(sr.dirty)
		sr.search.Editor.SetText(scr.SearchQuery)
	}

	// Sync declarative form fields cleanly (never overwrite user-dirty fields on live SSE refresh).
	for _, sec := range scr.Sections {
		if sec.Form == nil {
			continue
		}
		for _, f := range sec.Form.Fields {
			fk := sec.Form.ID + ":" + f.Name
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

	if scr.Board != nil {
		sr.syncBoardState(scr.Board)
	}
}

func (sr *ScreenRenderer) syncBoardState(b *coreui.BoardScreen) {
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
		}
		if b.Reader != nil && b.Reader.ThreadID == th.ID {
			bt.Actions = b.Reader.Actions
			for _, m := range b.Reader.Messages {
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
				bt.Messages = append(bt.Messages, BoardMessage{
					Role:      role,
					Timestamp: formatClockUnix(m.TimestampUnix),
					Blocks:    m.Markdown,
					Preview:   preview,
				})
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

// Layout renders a declarative coreui.Screen inside the content canvas.
func (sr *ScreenRenderer) Layout(gtx layout.Context, th *Theme, scr coreui.Screen, cb ScreenCallbacks) layout.Dimensions {
	sr.ResetForScreen(scr)

	// Work Board owns the full viewport height (split pane).
	if scr.Board != nil {
		sr.board.OnOpenBrowser = cb.OnOpenExternal
		sr.board.OnSelectTab = func(tab BoardTab) {
			if cb.OnNavigate == nil {
				return
			}
			switch tab {
			case BoardRunning:
				cb.OnNavigate("/board?tab=running")
			case BoardDone:
				cb.OnNavigate("/board?tab=done")
			default:
				cb.OnNavigate("/board?tab=needs")
			}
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
		}
		sr.board.OnSendReply = func(threadID, reply string) {
			if cb.OnBoardReply == nil {
				return
			}
			machineID := ""
			if scr.Board.Reader != nil {
				for _, act := range scr.Board.Reader.Actions {
					if m := act.Payload["machine_id"]; m != "" {
						machineID = m
						break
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

	// Handle search submit.
	for {
		ev, ok := sr.search.Editor.Update(gtx)
		if !ok {
			break
		}
		if _, isSubmit := ev.(widget.SubmitEvent); isSubmit && cb.OnSearch != nil {
			cb.OnSearch(strings.TrimSpace(sr.search.Editor.Text()))
		}
	}

	// Handle Back navigation button.
	if scr.BackRoute != "" && sr.backClick.Clicked(gtx) && cb.OnNavigate != nil {
		cb.OnNavigate(scr.BackRoute)
	}

	// Cmd/Ctrl+S saves the primary form on this screen if present.
	event.Op(gtx.Ops, sr)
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

	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			return sr.scroll.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
				maxContentW := gtx.Dp(unit.Dp(1080))
				padX := gtx.Dp(unit.Dp(24))
				availW := gtx.Constraints.Max.X - padX*2
				if availW > maxContentW {
					padX = (gtx.Constraints.Max.X - maxContentW) / 2
				}
				return layout.Inset{
					Top:    unit.Dp(20),
					Bottom: unit.Dp(24),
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

					// Page masthead with search (on list views with >=5 items or active filter) and header actions.
					children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return PageMasthead{
							Title:       scr.Title,
							DetailTitle: scr.IsDetailTitle,
							Stripe:      StripeColor(scr.Stripe),
							Count:       scr.CountLabel,
							Actions: func(gtx layout.Context) layout.Dimensions {
								var items []layout.FlexChild
								if showFilter {
									sr.search.Placeholder = "Filter…"
									items = append(items, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(220)))
										return sr.search.Layout(gtx, th)
									}))
								}
								for i, act := range scr.HeaderActions {
									a := act
									clk := sr.click("hdr:" + strconv.Itoa(i) + ":" + a.ID)
									if clk.Clicked(gtx) {
										sr.dispatchAction(a, cb)
									}
									if len(items) > 0 {
										items = append(items, layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout))
									}
									items = append(items, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return actionButton(a, true).Layout(gtx, th, clk)
									}))
								}
								if len(items) == 0 {
									return layout.Dimensions{}
								}
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, items...)
							},
						}.Layout(gtx, th)
					}))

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

					// Banners.
					for i, bn := range scr.Banners {
						banner := bn
						bIdx := i
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Bottom: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return sr.layoutBanner(gtx, th, bIdx, banner, cb)
							})
						}))
					}

					// Sections.
					for i, sec := range scr.Sections {
						section := sec
						sIdx := i
						if sIdx > 0 {
							children = append(children, layout.Rigid(layout.Spacer{Height: unit.Dp(16)}.Layout))
						}
						children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return sr.layoutSection(gtx, th, sIdx, section, cb)
						}))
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

func (sr *ScreenRenderer) layoutBanner(gtx layout.Context, th *Theme, idx int, b coreui.Banner, cb ScreenCallbacks) layout.Dimensions {
	return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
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
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if len(b.Actions) == 0 {
					return layout.Dimensions{}
				}
				var cols []layout.FlexChild
				for j, act := range b.Actions {
					a := act
					clk := sr.click("bn:" + strconv.Itoa(idx) + ":" + strconv.Itoa(j) + ":" + a.ID)
					if clk.Clicked(gtx) {
						sr.dispatchAction(a, cb)
					}
					if j > 0 {
						cols = append(cols, layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout))
					}
					cols = append(cols, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return actionButton(a, true).Layout(gtx, th, clk)
					}))
				}
				return layout.Inset{Left: unit.Dp(12)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cols...)
				})
			}),
		)
	})
}

func (sr *ScreenRenderer) layoutSection(gtx layout.Context, th *Theme, sIdx int, sec coreui.Section, cb ScreenCallbacks) layout.Dimensions {
	// Tile grid sections render directly on the canvas (like Home count tiles).
	if len(sec.Tiles) > 0 {
		cols := 4
		if gtx.Constraints.Max.X < gtx.Dp(unit.Dp(560)) {
			cols = 2
		} else if gtx.Constraints.Max.X < gtx.Dp(unit.Dp(860)) {
			cols = 3
		}
		tiles := make([]CountTile, len(sec.Tiles))
		for i, t := range sec.Tiles {
			tile := t
			clk := sr.click("tile:" + strconv.Itoa(sIdx) + ":" + strconv.Itoa(i) + ":" + tile.Route)
			if clk.Clicked(gtx) && tile.Route != "" && cb.OnNavigate != nil {
				cb.OnNavigate(tile.Route)
			}
			detail := tile.Subtitle
			if tile.Attention > 0 {
				detail = strconv.Itoa(tile.Attention) + " to review"
			}
			tiles[i] = CountTile{
				Title:  tile.Title,
				Count:  strconv.Itoa(tile.Count),
				Detail: detail,
				Stripe: StripeColor(tile.Stripe),
				Click:  clk,
			}
		}
		return TileGrid(gtx, th, cols, unit.Dp(12), tiles)
	}

	var trailing layout.Widget
	if len(sec.Actions) > 0 {
		trailing = func(gtx layout.Context) layout.Dimensions {
			var cols []layout.FlexChild
			for i, act := range sec.Actions {
				a := act
				clk := sr.click("secact:" + strconv.Itoa(sIdx) + ":" + strconv.Itoa(i) + ":" + a.ID)
				if clk.Clicked(gtx) {
					sr.dispatchAction(a, cb)
				}
				if i > 0 {
					cols = append(cols, layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout))
				}
				cols = append(cols, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return actionButton(a, true).Layout(gtx, th, clk)
				}))
			}
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cols...)
		}
	}

	var titleAccessory layout.Widget
	var headerExtra layout.Widget
	if sec.InfoPopover != "" {
		pop := sr.popover("pop:"+sec.ID, sec.InfoPopover)
		titleAccessory = func(gtx layout.Context) layout.Dimensions {
			return pop.LayoutTrigger(gtx, th)
		}
		headerExtra = func(gtx layout.Context) layout.Dimensions {
			return pop.LayoutPopover(gtx, th)
		}
	}

	hasOnlyRows := len(sec.Rows) > 0 && sec.Form == nil && len(sec.Markdown) == 0 && len(sec.Diff) == 0 && sec.Description == ""
	card := SectionCard{
		Title:          sec.Title,
		Count:          posCountStr(sec.Count),
		TitleAccessory: titleAccessory,
		HeaderExtra:    headerExtra,
		Trailing:       trailing,
		NoPad:          hasOnlyRows,
	}

	mainCard := card.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
		var body []layout.FlexChild

		if sec.Description != "" {
			body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Bottom: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, sec.Description)
				})
			}))
		}

		// Rows list.
		if len(sec.Rows) > 0 {
			for i, r := range sec.Rows {
				row := r
				rIdx := i
				divider := rIdx < len(sec.Rows)-1
				body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return sr.layoutListRow(gtx, th, sIdx, rIdx, row, divider, cb)
				}))
			}
		} else if sec.Form == nil && len(sec.Markdown) == 0 && len(sec.Diff) == 0 && sec.EmptyText != "" {
			body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, sec.EmptyText)
			}))
		}

		// Markdown blocks.
		if len(sec.Markdown) > 0 {
			mv := sr.mdView("md:"+sec.ID, sec.Markdown, cb.OnOpenExternal)
			body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return mv.Layout(gtx, th)
			}))
		}

		// Diff hunks.
		if len(sec.Diff) > 0 {
			var lines []string
			for _, h := range sec.Diff {
				if h.Header != "" {
					lines = append(lines, h.Header)
				}
				for _, ln := range h.Lines {
					prefix := " "
					if ln.Kind == coreui.DiffLineAdd {
						prefix = "+"
					} else if ln.Kind == coreui.DiffLineDel {
						prefix = "-"
					}
					lines = append(lines, prefix+ln.Text)
				}
			}
			body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return DiffView{Lines: lines}.Layout(gtx, th)
			}))
		}

		// Form.
		if sec.Form != nil {
			if len(body) > 0 {
				body = append(body, layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout))
			}
			body = append(body, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return sr.layoutForm(gtx, th, sec.Form, cb)
			}))
		}

		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, body...)
	})

	if sec.AdvancedCLI == "" {
		return mainCard
	}
	disc := sr.disclosure("cli:"+sec.ID, "Advanced / CLI")
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions { return mainCard }),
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

func (sr *ScreenRenderer) layoutListRow(gtx layout.Context, th *Theme, sIdx, rIdx int, row coreui.ListRow, divider bool, cb ScreenCallbacks) layout.Dimensions {
	var trailing layout.Widget
	if len(row.Badges) > 0 || len(row.Actions) > 0 {
		trailing = func(gtx layout.Context) layout.Dimensions {
			var cols []layout.FlexChild
			for _, b := range row.Badges {
				badge := b
				if len(cols) > 0 {
					cols = append(cols, layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout))
				}
				cols = append(cols, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Badge(gtx, badge.Label, badgeToneFromCore(badge.Tone))
				}))
			}
			for j, act := range row.Actions {
				a := act
				clk := sr.click("rowact:" + strconv.Itoa(sIdx) + ":" + strconv.Itoa(rIdx) + ":" + strconv.Itoa(j) + ":" + a.ID)
				if clk.Clicked(gtx) {
					sr.dispatchAction(a, cb)
				}
				if len(cols) > 0 {
					cols = append(cols, layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout))
				}
				cols = append(cols, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return actionButton(a, true).Layout(gtx, th, clk)
				}))
			}
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cols...)
		}
	}

	drawRow := func(gtx layout.Context) layout.Dimensions {
		return ListRow{
			Title:    row.Title,
			Subtitle: row.Subtitle,
			Meta:     row.Meta,
			Stripe:   StripeColor(row.Stripe),
			Divider:  divider,
			Trailing: trailing,
		}.Layout(gtx, th)
	}

	if row.Route == "" || cb.OnNavigate == nil {
		return drawRow(gtx)
	}
	rowClick := sr.click("row:" + strconv.Itoa(sIdx) + ":" + strconv.Itoa(rIdx) + ":" + row.ID)
	if rowClick.Clicked(gtx) {
		cb.OnNavigate(row.Route)
	}
	return rowClick.Layout(gtx, drawRow)
}

func (sr *ScreenRenderer) layoutForm(gtx layout.Context, th *Theme, form *coreui.Form, cb ScreenCallbacks) layout.Dimensions {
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
		var btns []layout.FlexChild
		btns = append(btns, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return HardwareButton{
				Label:   submitLabel,
				Variant: submitVariant,
			}.Layout(gtx, th, submitClick)
		}))
		for i, secAct := range form.SecondaryActions {
			a := secAct
			clk := sr.click("formsec:" + form.ID + ":" + strconv.Itoa(i) + ":" + a.ID)
			if clk.Clicked(gtx) {
				sr.dispatchAction(a, cb)
			}
			btns = append(btns,
				layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return actionButton(a, false).Layout(gtx, th, clk)
				}),
			)
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, btns...)
	}))

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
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
	if form == nil || cb.OnAction == nil {
		return
	}
	act := form.Action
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
