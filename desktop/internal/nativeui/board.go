package nativeui

import (
	"image"
	"strconv"
	"strings"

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
	ID       string
	Title    string
	Project  string
	Machine  string
	Branch   string
	Updated  string
	Tab      BoardTab
	Tone     LEDTone
	Status   string
	Messages []BoardMessage
	Actions  []coreui.Action
}

// WorkBoardState holds interactive state for the Work Board split view.
type WorkBoardState struct {
	Tab           BoardTab
	SelectedID    string
	Threads       []BoardThread
	TabCounts     [3]int
	HasTabCounts  bool
	OnSelectTab   func(BoardTab)
	OnSelectID    func(string)
	OnSendReply   func(threadID, reply string)
	OnAction      func(coreui.Action)
	OnOpenBrowser func(url string)

	tabs           SegmentedControl
	threadList     widget.List
	readerList     widget.List
	threadClicks   map[string]*widget.Clickable
	previewClicks  map[string]*widget.Clickable
	actionClicks   map[string]*widget.Clickable
	mdViews        map[string]*MarkdownView
	replyEditor    widget.Editor
	sendBtn        widget.Clickable
	lastThreadKeys string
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
}

func (wb *WorkBoardState) actionClick(key string) *widget.Clickable {
	if wb.actionClicks == nil {
		wb.actionClicks = make(map[string]*widget.Clickable)
	}
	if c, ok := wb.actionClicks[key]; ok {
		return c
	}
	c := &widget.Clickable{}
	wb.actionClicks[key] = c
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

func (wb *WorkBoardState) previewClick(key string) *widget.Clickable {
	if wb.previewClicks == nil {
		wb.previewClicks = make(map[string]*widget.Clickable)
	}
	if c, ok := wb.previewClicks[key]; ok {
		return c
	}
	c := &widget.Clickable{}
	wb.previewClicks[key] = c
	return c
}

func (wb *WorkBoardState) mdView(key, src string, blocks []coreui.MarkdownBlock) *MarkdownView {
	if wb.mdViews == nil {
		wb.mdViews = make(map[string]*MarkdownView)
	}
	mv, ok := wb.mdViews[key]
	if !ok {
		mv = &MarkdownView{}
		wb.mdViews[key] = mv
	}
	mv.OnOpenLink = wb.openSafeBrowser
	mv.Source = src
	mv.Blocks = blocks
	return mv
}

// Layout renders the full-height Work Board split layout:
// top masthead + tabs, left thread list, right scrollable Markdown reader +
// inline HTML preview card + pinned reply dock.
func (wb *WorkBoardState) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	wb.pruneStaleState()
	wb.threadList.Axis = layout.Vertical
	wb.readerList.Axis = layout.Vertical
	wb.tabs.Selected = int(wb.Tab)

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
	for i := range filtered {
		if filtered[i].ID == wb.SelectedID {
			active = &filtered[i]
			break
		}
	}
	if active == nil && len(filtered) > 0 {
		active = &filtered[0]
		wb.SelectedID = active.ID
	}

	if wb.sendBtn.Clicked(gtx) && active != nil {
		msg := strings.TrimSpace(wb.replyEditor.Text())
		if msg != "" {
			if wb.OnSendReply != nil {
				wb.OnSendReply(active.ID, msg)
			}
			wb.replyEditor.SetText("")
		}
	}

	return layout.Inset{
		Top:    unit.Dp(18),
		Bottom: unit.Dp(16),
		Left:   unit.Dp(22),
		Right:  unit.Dp(22),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return PageMasthead{
					Title: "Work Board",
					Actions: func(gtx layout.Context) layout.Dimensions {
						dims, changed := wb.tabs.Layout(gtx, th, []SegmentOption{
							{Label: "Needs you", Count: posCountStr(counts[BoardNeedsYou])},
							{Label: "Running", Count: posCountStr(counts[BoardRunning])},
							{Label: "Done", Count: posCountStr(counts[BoardDone])},
						}, false)
						if changed {
							wb.Tab = BoardTab(wb.tabs.Selected)
							if wb.OnSelectTab != nil {
								wb.OnSelectTab(wb.Tab)
							}
						}
						return dims
					},
				}.Layout(gtx, th)
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				if active == nil {
					return wb.layoutEmptyState(gtx, th)
				}
				return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
					// Left selectable thread list.
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						listW := gtx.Dp(unit.Dp(300))
						gtx.Constraints.Min.X = listW
						gtx.Constraints.Max.X = listW
						return wb.layoutThreadList(gtx, th, filtered)
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(14)}.Layout),
					// Right full-height conversation reader + pinned reply dock.
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return wb.layoutReaderPane(gtx, th, active)
					}),
				)
			}),
		)
	})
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
		gtx.Constraints.Min.X = min(maxW, gtx.Dp(unit.Dp(360)))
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

func (wb *WorkBoardState) layoutThreadList(gtx layout.Context, th *Theme, threads []BoardThread) layout.Dimensions {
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
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontMono(), unit.Sp(11), th.Palette.Muted, t.Project+" · "+t.Machine)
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

func (wb *WorkBoardState) layoutReaderPane(gtx layout.Context, th *Theme, active *BoardThread) layout.Dimensions {
	rad := gtx.Dp(unit.Dp(8))
	rect := image.Rectangle{Max: gtx.Constraints.Max}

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
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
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
						var badges []layout.FlexChild
						addBadge := func(txt string, tone BadgeTone) {
							if txt == "" {
								return
							}
							if len(badges) > 0 {
								badges = append(badges, layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout))
							}
							badges = append(badges, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.Badge(gtx, txt, tone)
							}))
						}
						addBadge(active.Project, BadgeNeutral)
						addBadge(active.Branch, BadgeAccent)
						addBadge(active.Machine, BadgeNeutral)
						if len(badges) == 0 {
							return layout.Dimensions{}
						}
						return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, badges...)
					}),
				)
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
		// Scrollable Markdown conversation body.
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if active == nil {
				gtx.Constraints.Min = gtx.Constraints.Max
				return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(13.5), th.Palette.Muted, "No threads in this queue.")
				})
			}
			return layout.Inset{Left: unit.Dp(16), Right: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return wb.readerList.Layout(gtx, len(active.Messages), func(gtx layout.Context, i int) layout.Dimensions {
					msg := active.Messages[i]
					return layout.Inset{Top: unit.Dp(14), Bottom: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return wb.layoutMessage(gtx, th, active.ID, i, msg)
					})
				})
			})
		}),
		// Optional quick-reply / preview actions row above reply dock.
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if active == nil || len(active.Actions) == 0 {
				return layout.Dimensions{}
			}
			return layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(8), Left: unit.Dp(14), Right: unit.Dp(14)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				var cols []layout.FlexChild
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
					if i > 0 {
						cols = append(cols, layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout))
					}
					variant := ButtonSecondary
					if a.Tone == coreui.ActionTonePrimary {
						variant = ButtonPrimary
					}
					icon := IconNone
					if a.Kind == coreui.ActionOpenExternal {
						icon = IconExternal
					}
					cols = append(cols, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return HardwareButton{
							Label:   a.Label,
							Variant: variant,
							Icon:    icon,
							Compact: true,
						}.Layout(gtx, th, clk)
					}))
				}
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cols...)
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

func (wb *WorkBoardState) layoutMessage(gtx layout.Context, th *Theme, threadID string, idx int, msg BoardMessage) layout.Dimensions {
	key := threadID + ":" + strconv.Itoa(idx+1)
	mv := wb.mdView(key, msg.Markdown, msg.Blocks)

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
				return wb.layoutHTMLPreviewCard(gtx, th, key, msg.Preview)
			})
		}),
	)
}

func (wb *WorkBoardState) layoutHTMLPreviewCard(gtx layout.Context, th *Theme, key string, prev *BoardHTMLPreview) layout.Dimensions {
	clk := wb.previewClick(key)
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
					var cols []layout.FlexChild
					for i, metric := range prev.Metrics {
						if i > 0 {
							cols = append(cols, layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout))
						}
						mStr := metric
						cols = append(cols, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Badge(gtx, mStr, BadgeSuccess)
						}))
					}
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cols...)
				})
			}),
		)
	})
}

func (wb *WorkBoardState) layoutReplyDock(gtx layout.Context, th *Theme) layout.Dimensions {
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
						th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.Muted, "Reply to thread…")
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
