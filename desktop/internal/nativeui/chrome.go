package nativeui

import (
	"image"
	"image/color"
	"strconv"
	"strings"

	"gioui.org/f32"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"

	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

// NavSection identifies a destination in the Tactile Studio left rail.
type NavSection string

const (
	NavHome         NavSection = "home"
	NavBoard        NavSection = "board"
	NavSkills       NavSection = "skills"
	NavInstructions NavSection = "instructions"
	NavMemory       NavSection = "memory"
	NavHooks        NavSection = "hooks"
	NavMCP          NavSection = "mcp"
	NavCookies      NavSection = "cookies"
	NavMachines     NavSection = "machines"
	NavAgents       NavSection = "agents"
	NavArtifacts    NavSection = "artifacts"
	NavThisMachine  NavSection = "this-machine"
	NavSettings     NavSection = "settings"
)

// NavItem describes one hardware key in the sticky left rail.
type NavItem struct {
	ID        NavSection
	Label     string
	Stripe    color.NRGBA // Non-zero alpha draws a 12×4 stripe lamp; zero draws Icon.
	Icon      IconKind
	Badge     string
	BadgeTone BadgeTone
	Divider   bool // Draw a NavBezel separator before this item.
}

// SyncStatus summarizes the bottom-rail sync LED key.
type SyncStatus struct {
	Tone  LEDTone
	Label string
}

// ChromeState holds interactive state for the persistent Mixtape AppChrome.
type ChromeState struct {
	ActiveSection   NavSection
	Sync            SyncStatus
	EditUnlocked    bool
	EditUnlockLabel string
	UpdateAvailable string
	ThemeMode       ThemeMode
	DrawerOpen      bool

	navList          widget.List
	brandClick       widget.Clickable
	mobileBrandClick widget.Clickable
	mobileMenuClick  widget.Clickable
	mobileSyncClick  widget.Clickable
	drawerCloseClick widget.Clickable
	scrimClick       widget.Clickable
	navClicks        map[NavSection]*widget.Clickable
	syncClick        widget.Clickable
	thisMachineClick widget.Clickable
	updateClick      widget.Clickable
	settingsClick    widget.Clickable
	signOutClick     widget.Clickable
	themeClicks      [3]widget.Clickable // 0: System (Monitor), 1: Light (Sun), 2: Dark (Moon)
}

// ChromeCallbacks wires rail actions to the caller.
type ChromeCallbacks struct {
	OnSelectSection func(NavSection)
	OnToggleUnlock  func()
	OnUpdate        func()
	OnSignOut       func()
	OnThemeMode     func(ThemeMode)
}

// DefaultNavItems returns the canonical Web Hub parity left rail section list.
// Board sits standalone at top with its cyan stripe lamp and amber needs badge;
// Skills..Cookies wear spectral stripes with zero count pills; Machines..Artifacts
// sit below a divider with monochrome icons. "This machine" lives in the pinned footer.
func DefaultNavItems(boardNeedsYou, _, _, _, _, _, _ int) []NavItem {
	return []NavItem{
		{ID: NavBoard, Label: "Board", Stripe: StripeColor("board"), Badge: posCountStr(boardNeedsYou), BadgeTone: BadgeWarn},
		{ID: NavSkills, Label: "Skills", Stripe: BrandStripes[0], Divider: true},
		{ID: NavInstructions, Label: "Instructions", Stripe: BrandStripes[1]},
		{ID: NavMemory, Label: "Memory", Stripe: BrandStripes[2]},
		{ID: NavHooks, Label: "Hooks", Stripe: BrandStripes[3]},
		{ID: NavMCP, Label: "MCP", Stripe: BrandStripes[4]},
		{ID: NavCookies, Label: "Cookies", Stripe: StripeCookies},
		{ID: NavMachines, Label: "Machines", Icon: IconMachines, Divider: true},
		{ID: NavAgents, Label: "Agents", Icon: IconAgents},
		{ID: NavArtifacts, Label: "Artifacts", Icon: IconArtifacts},
	}
}

// NavItemsFromShell converts a shared coreui.Shell navigation list into Tactile Studio rail keys
// matching Web Hub 100% (Board with stripe lamp + amber badge only when >0, zero count pills on
// all other items, no Routines, respecting NavItem.Sep dividers). "This machine" lives in the footer.
func NavItemsFromShell(shell coreui.Shell) []NavItem {
	var items []NavItem
	sawSecondary := false
	for _, n := range shell.Nav {
		if n.ID == "home" || n.ID == "settings" || n.ID == "this-machine" || n.ID == "routines" {
			continue
		}
		sec := NavSection(n.ID)
		divider := n.Sep && len(items) > 0
		if n.Group == coreui.NavGroupSecondary && !sawSecondary {
			sawSecondary = true
			if len(items) > 0 {
				divider = true
			}
		}
		stripe := StripeColor(n.Stripe)
		if n.ID == "board" && stripe.A == 0 {
			stripe = StripeColor("board")
		}
		badge := ""
		badgeTone := BadgeNeutral
		if n.ID == "board" && n.Count > 0 {
			badge = posCountStr(n.Count)
			badgeTone = badgeToneFromCore(n.BadgeTone)
			if badgeTone == BadgeNeutral {
				badgeTone = BadgeWarn
			}
		}
		items = append(items, NavItem{
			ID:        sec,
			Label:     n.Label,
			Stripe:    stripe,
			Icon:      iconForNavID(n.ID),
			Badge:     badge,
			BadgeTone: badgeTone,
			Divider:   divider,
		})
	}
	return items
}

func iconForNavID(id string) IconKind {
	switch id {
	case "board":
		return IconBoard
	case "machines":
		return IconMachines
	case "agents":
		return IconAgents
	case "artifacts":
		return IconArtifacts
	case "this-machine":
		return IconThisMachine
	case "settings":
		return IconSettings
	default:
		return IconNone
	}
}

func badgeToneFromCore(t coreui.Tone) BadgeTone {
	switch t {
	case coreui.ToneAccent:
		return BadgeAccent
	case coreui.ToneWarn:
		return BadgeWarn
	case coreui.ToneLive:
		return BadgeSuccess
	case coreui.ToneProblem:
		return BadgeProblem
	default:
		return BadgeNeutral
	}
}

func posCountStr(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func (cs *ChromeState) clickFor(id NavSection) *widget.Clickable {
	if cs.navClicks == nil {
		cs.navClicks = make(map[NavSection]*widget.Clickable)
	}
	if c, ok := cs.navClicks[id]; ok {
		return c
	}
	c := &widget.Clickable{}
	cs.navClicks[id] = c
	return c
}

// LayoutAppChrome renders the 3px 5-stripe top trim, responsive Tactile Studio
// left rail (204dp >1000dp, 184dp 721..1000dp, sticky 48dp mobile bar + 256dp
// slide-over drawer <=720dp), and the right content canvas with micro-dot grain.
func LayoutAppChrome(
	gtx layout.Context,
	th *Theme,
	state *ChromeState,
	items []NavItem,
	cb ChromeCallbacks,
	content layout.Widget,
) layout.Dimensions {
	winWdp := float32(gtx.Constraints.Max.X) / gtx.Metric.PxPerDp
	isMobile := winWdp <= 720
	if !isMobile && state.DrawerOpen {
		state.DrawerOpen = false
	}

	// Close slide-over drawer on Escape.
	if isMobile && state.DrawerOpen {
		for {
			ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
			if !ok {
				break
			}
			if ke, ok := ev.(key.Event); ok && ke.State == key.Press {
				state.DrawerOpen = false
			}
		}
	}

	selectSection := func(sec NavSection) {
		state.DrawerOpen = false
		if cb.OnSelectSection != nil {
			cb.OnSelectSection(sec)
		}
	}

	if state.brandClick.Clicked(gtx) || state.mobileBrandClick.Clicked(gtx) {
		selectSection(NavHome)
	}
	if state.mobileMenuClick.Clicked(gtx) {
		state.DrawerOpen = !state.DrawerOpen
	}
	if state.drawerCloseClick.Clicked(gtx) || state.scrimClick.Clicked(gtx) {
		state.DrawerOpen = false
	}
	for _, it := range items {
		if state.clickFor(it.ID).Clicked(gtx) {
			selectSection(it.ID)
		}
	}
	if state.syncClick.Clicked(gtx) || state.mobileSyncClick.Clicked(gtx) {
		selectSection(NavSettings)
	}
	if state.thisMachineClick.Clicked(gtx) {
		selectSection(NavThisMachine)
	}
	if state.settingsClick.Clicked(gtx) {
		selectSection(NavSettings)
	}
	if state.signOutClick.Clicked(gtx) {
		state.DrawerOpen = false
		if cb.OnSignOut != nil {
			cb.OnSignOut()
		}
	}
	if state.updateClick.Clicked(gtx) && cb.OnUpdate != nil {
		cb.OnUpdate()
	}

	// Process compact icon-only theme switch clicks: 0=System, 1=Light, 2=Dark.
	themeOrder := [3]ThemeMode{ThemeSystem, ThemeLight, ThemeDark}
	for i, mode := range themeOrder {
		if state.themeClicks[i].Clicked(gtx) && state.ThemeMode != mode {
			state.ThemeMode = mode
			if cb.OnThemeMode != nil {
				cb.OnThemeMode(mode)
			}
		}
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(DrawTopBrandTrim),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if !isMobile {
				railDp := unit.Dp(SharedLayoutTokens().RailWidth)
				if winWdp <= 1000 {
					railDp = unit.Dp(184)
				}
				return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutRail(gtx, th, state, items, cb, railDp, false)
					}),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						cl := clip.Rect(image.Rectangle{Max: gtx.Constraints.Max}).Push(gtx.Ops)
						th.DrawGroundWithGrain(gtx, gtx.Constraints.Max)
						dims := content(gtx)
						cl.Pop()
						return dims
					}),
				)
			}

			// Narrow / mobile frame (<=720dp): sticky 48dp top bar + content + optional slide-over drawer.
			return layout.Stack{}.Layout(gtx,
				layout.Expanded(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layoutMobileBar(gtx, th, state)
						}),
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							cl := clip.Rect(image.Rectangle{Max: gtx.Constraints.Max}).Push(gtx.Ops)
							th.DrawGroundWithGrain(gtx, gtx.Constraints.Max)
							dims := content(gtx)
							cl.Pop()
							return dims
						}),
					)
				}),
				layout.Expanded(func(gtx layout.Context) layout.Dimensions {
					if !state.DrawerOpen {
						return layout.Dimensions{}
					}
					return layoutMobileDrawer(gtx, th, state, items, cb)
				}),
			)
		}),
	)
}

func layoutMobileBar(gtx layout.Context, th *Theme, state *ChromeState) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := gtx.Dp(unit.Dp(48))
	barRect := image.Rect(0, 0, w, h)

	st := clip.Rect(barRect).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.NavPlate)
	st.Pop()
	DrawTopBevel(gtx.Ops, barRect, 0, th.Palette.Bevel)
	div := clip.Rect(image.Rect(0, h-1, w, h)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.NavBezel)
	div.Pop()

	barGtx := gtx
	barGtx.Constraints.Min = image.Pt(w, h)
	barGtx.Constraints.Max = image.Pt(w, h)

	layout.Inset{Left: unit.Dp(12), Right: unit.Dp(12)}.Layout(barGtx, func(gtx layout.Context) layout.Dimensions {
		return layout.W.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.Y = 0
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				// 36x34dp hamburger toggle key.
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layoutSmallChromeKey(gtx, th, &state.mobileMenuClick, state.DrawerOpen, unit.Dp(36), unit.Dp(34), func(gtx layout.Context) layout.Dimensions {
						return DrawIcon(gtx, IconMenu, unit.Dp(16), th.Palette.Ink)
					})
				}),
				layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
				// 24dp cassette mark + 16sp MIXTAPE wordmark.
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return state.mobileBrandClick.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Top: unit.Dp(2), Bottom: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return DrawCassetteMark(gtx, unit.Dp(24))
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.TextAligned(gtx, FontDisplay(), unit.Sp(16), th.Palette.BrandInk, text.Start, 1, "MIXTAPE")
								}),
							)
						})
					})
				}),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
				}),
				// Right-aligned 30dp Synced pill.
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := state.Sync.Label
					if lbl == "" {
						lbl = "Synced"
					}
					return layoutMobileSyncPill(gtx, th, &state.mobileSyncClick, state.Sync.Tone, lbl)
				}),
			)
		})
	})

	return layout.Dimensions{Size: image.Pt(w, h)}
}

func layoutMobileSyncPill(gtx layout.Context, th *Theme, clk *widget.Clickable, tone LEDTone, label string) layout.Dimensions {
	pressed := clk.Pressed()
	hovered := clk.Hovered() && !pressed
	return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		h := gtx.Dp(unit.Dp(30))
		rad := gtx.Dp(unit.Dp(4))
		extrude := gtx.Dp(unit.Dp(2))
		yOff := 0
		if pressed {
			yOff = gtx.Dp(unit.Dp(1))
		}
		m := op.Record(gtx.Ops)
		ig := gtx
		ig.Constraints.Min = image.Pt(0, h)
		ig.Constraints.Max.Y = h
		dims := layout.Inset{Left: unit.Dp(10), Right: unit.Dp(10)}.Layout(ig, func(gtx layout.Context) layout.Dimensions {
			return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return th.StatusLED(gtx, tone, label)
			})
		})
		call := m.Stop()
		w := dims.Size.X
		if !pressed {
			FillRoundedRect(gtx.Ops, image.Rect(0, extrude, w, h+extrude), rad, th.Palette.KeyExtrude)
		}
		face := image.Rect(0, yOff, w, h+yOff)
		drawKeySurface(gtx.Ops, th, face, rad, pressed, hovered)
		st := op.Offset(image.Pt(0, yOff)).Push(gtx.Ops)
		call.Add(gtx.Ops)
		st.Pop()
		return layout.Dimensions{Size: image.Pt(w, h+extrude)}
	})
}

func layoutSmallChromeKey(gtx layout.Context, th *Theme, clk *widget.Clickable, active bool, wDp, hDp unit.Dp, body layout.Widget) layout.Dimensions {
	pressed := active || clk.Pressed()
	hovered := clk.Hovered() && !pressed
	return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		w := gtx.Dp(wDp)
		h := gtx.Dp(hDp)
		rad := gtx.Dp(unit.Dp(4))
		extrude := gtx.Dp(unit.Dp(2))
		yOff := 0
		if pressed {
			yOff = gtx.Dp(unit.Dp(1))
		}
		if !pressed {
			FillRoundedRect(gtx.Ops, image.Rect(0, extrude, w, h+extrude), rad, th.Palette.KeyExtrude)
		}
		face := image.Rect(0, yOff, w, h+yOff)
		drawKeySurface(gtx.Ops, th, face, rad, pressed, hovered)

		st := op.Offset(image.Pt(0, yOff)).Push(gtx.Ops)
		inner := gtx
		inner.Constraints.Min = image.Pt(w, h)
		inner.Constraints.Max = image.Pt(w, h)
		layout.Center.Layout(inner, body)
		st.Pop()
		return layout.Dimensions{Size: image.Pt(w, h+extrude)}
	})
}

var drawerScrimTag = new(int)

func layoutMobileDrawer(
	gtx layout.Context,
	th *Theme,
	state *ChromeState,
	items []NavItem,
	cb ChromeCallbacks,
) layout.Dimensions {
	full := image.Rectangle{Max: gtx.Constraints.Max}
	drawerPx := min(gtx.Dp(unit.Dp(256)), int(float32(gtx.Constraints.Max.X)*0.82))
	drawerDp := unit.Dp(float32(drawerPx) / gtx.Metric.PxPerDp)

	return layout.Stack{}.Layout(gtx,
		// Full-screen dimmed scrim rgba(13, 12, 16, 0.48) that closes drawer on tap.
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			return state.scrimClick.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				st := clip.Rect(full).Push(gtx.Ops)
				paint.Fill(gtx.Ops, hexNRGBA(0x0D0C10, 0x7A))
				st.Pop()
				return layout.Dimensions{Size: full.Max}
			})
		}),
		// Slide-over drawer on the left edge (absorbs pointer events inside its bounds).
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			dRect := image.Rect(0, 0, drawerPx, gtx.Constraints.Max.Y)
			// Subtle drop shadow to the right of the drawer.
			sh := clip.Rect(image.Rect(drawerPx, 0, min(drawerPx+gtx.Dp(unit.Dp(12)), gtx.Constraints.Max.X), gtx.Constraints.Max.Y)).Push(gtx.Ops)
			paint.Fill(gtx.Ops, hexNRGBA(0x000000, 0x2E))
			sh.Pop()

			st := clip.Rect(dRect).Push(gtx.Ops)
			event.Op(gtx.Ops, drawerScrimTag)
			for {
				_, ok := gtx.Event(pointer.Filter{
					Target: drawerScrimTag,
					Kinds:  pointer.Press | pointer.Release | pointer.Scroll | pointer.Move,
				})
				if !ok {
					break
				}
			}
			dims := layoutRail(gtx, th, state, items, cb, drawerDp, true)
			st.Pop()
			return dims
		}),
	)
}

func layoutRail(
	gtx layout.Context,
	th *Theme,
	state *ChromeState,
	items []NavItem,
	cb ChromeCallbacks,
	railDp unit.Dp,
	drawerMode bool,
) layout.Dimensions {
	railW := gtx.Dp(railDp)
	railH := gtx.Constraints.Max.Y
	gtx.Constraints.Min = image.Pt(railW, railH)
	gtx.Constraints.Max = image.Pt(railW, railH)

	// Brushed faceplate background + left 1px bevel + right bezel border.
	st := clip.Rect(image.Rect(0, 0, railW, railH)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.NavPlate)
	st.Pop()
	lv := clip.Rect(image.Rect(0, 0, 1, railH)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.Bevel)
	lv.Pop()
	bz := clip.Rect(image.Rect(railW-1, 0, railW, railH)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.NavBezel)
	bz.Pop()

	keyH := unit.Dp(34)
	themeH := unit.Dp(32)
	if drawerMode {
		keyH = unit.Dp(36)
		themeH = unit.Dp(34)
	}

	return layout.Inset{
		Top:    unit.Dp(12),
		Bottom: unit.Dp(10),
		Left:   unit.Dp(11),
		Right:  unit.Dp(12),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			// Brand header: cassette mark + MIXTAPE Alfa Slab One wordmark (+ X close in drawer mode).
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Top: unit.Dp(2), Bottom: unit.Dp(10), Left: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return state.brandClick.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
										return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return DrawCassetteMark(gtx, unit.Dp(26))
											}),
											layout.Rigid(layout.Spacer{Width: unit.Dp(9)}.Layout),
											layout.Rigid(func(gtx layout.Context) layout.Dimensions {
												return th.TextAligned(gtx, FontDisplay(), unit.Sp(17), th.Palette.BrandInk, text.Start, 1, "MIXTAPE")
											}),
										)
									})
								}),
								layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
									return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
								}),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									if !drawerMode {
										return layout.Dimensions{}
									}
									return layoutSmallChromeKey(gtx, th, &state.drawerCloseClick, false, unit.Dp(32), unit.Dp(32), func(gtx layout.Context) layout.Dimensions {
										return DrawIcon(gtx, IconClose, unit.Dp(14), th.Palette.Ink)
									})
								}),
							)
						})
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						d := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
						paint.Fill(gtx.Ops, th.Palette.NavBezel)
						d.Pop()
						return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
				)
			}),
			// Scrollable primary & secondary hardware nav keys (Flexed(1) so pinned footer NEVER clips at 520-760dp!).
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				state.navList.Axis = layout.Vertical
				return state.navList.Layout(gtx, len(items), func(gtx layout.Context, i int) layout.Dimensions {
					it := items[i]
					var children []layout.FlexChild
					if it.Divider {
						children = append(children,
							layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								d := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
								paint.Fill(gtx.Ops, th.Palette.NavBezel)
								d.Pop()
								return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
							}),
							layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
						)
					} else if i > 0 {
						children = append(children, layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout))
					}
					children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutNavKey(gtx, th, it, state.ActiveSection == it.ID, state.clickFor(it.ID), keyH)
					}))
					if i == len(items)-1 {
						children = append(children, layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout))
					}
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
				})
			}),
			// Pinned footer: collapsible Update (0dp when hidden), Synced LED, This machine, Settings, Sign out, icon-only theme switch.
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				var foot []layout.FlexChild
				foot = append(foot,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						d := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
						paint.Fill(gtx.Ops, th.Palette.NavBezel)
						d.Pop()
						return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
				)
				if state.UpdateAvailable != "" {
					foot = append(foot,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layoutFooterKey(gtx, th, &state.updateClick, false, keyH, func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return DrawIcon(gtx, IconUpdate, unit.Dp(14), th.Palette.Accent)
									}),
									layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return th.TextAligned(gtx, FontUISemiBold(), unit.Sp(12.5), th.Palette.Accent, text.Start, 1, state.UpdateAvailable)
									}),
								)
							})
						}),
						layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
					)
				}
				foot = append(foot,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutFooterKey(gtx, th, &state.syncClick, false, keyH, func(gtx layout.Context) layout.Dimensions {
							lbl := state.Sync.Label
							if lbl == "" {
								lbl = "Synced"
							}
							return th.StatusLED(gtx, state.Sync.Tone, lbl)
						})
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						active := state.ActiveSection == NavThisMachine
						return layoutFooterKey(gtx, th, &state.thisMachineClick, active, keyH, func(gtx layout.Context) layout.Dimensions {
							col := th.Palette.Muted
							if active {
								col = th.Palette.Accent
							}
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return DrawIcon(gtx, IconThisMachine, unit.Dp(14), col)
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.TextAligned(gtx, FontUISemiBold(), unit.Sp(12.5), th.Palette.Ink, text.Start, 1, "This machine")
								}),
							)
						})
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						active := state.ActiveSection == NavSettings
						return layoutFooterKey(gtx, th, &state.settingsClick, active, keyH, func(gtx layout.Context) layout.Dimensions {
							col := th.Palette.Muted
							if active {
								col = th.Palette.Accent
							}
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return DrawIcon(gtx, IconSettings, unit.Dp(14), col)
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.TextAligned(gtx, FontUISemiBold(), unit.Sp(12.5), th.Palette.Ink, text.Start, 1, "Settings")
								}),
							)
						})
					}),
				)
				if cb.OnSignOut != nil {
					foot = append(foot,
						layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layoutFooterKey(gtx, th, &state.signOutClick, false, keyH, func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return DrawIcon(gtx, IconSignOut, unit.Dp(14), th.Palette.Muted)
									}),
									layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return th.TextAligned(gtx, FontUISemiBold(), unit.Sp(12.5), th.Palette.Ink, text.Start, 1, "Sign out")
									}),
								)
							})
						}),
					)
				}
				foot = append(foot,
					layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutThemeIconSwitch(gtx, th, state.ThemeMode, &state.themeClicks, themeH)
					}),
				)
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, foot...)
			}),
		)
	})
}

// layoutThemeIconSwitch renders the exact 32dp Web Hub compact icon-only
// [Monitor | Sun | Moon] switch inside a recessed 4dp well.
func layoutThemeIconSwitch(gtx layout.Context, th *Theme, mode ThemeMode, clicks *[3]widget.Clickable, heightDp unit.Dp) layout.Dimensions {
	w := gtx.Constraints.Max.X
	h := gtx.Dp(heightDp)
	rad := gtx.Dp(unit.Dp(4))
	rect := image.Rect(0, 0, w, h)

	FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Well)
	if h >= 4 {
		spec := cachedRRectPath(w, h, rad, rad, rad, rad)
		sh := clip.Outline{Path: spec}.Op().Push(gtx.Ops)
		paint.LinearGradientOp{
			Stop1:  f32.Pt(0, 0),
			Color1: th.Palette.WellShade,
			Stop2:  f32.Pt(0, 4),
			Color2: withAlpha(th.Palette.WellShade, 0),
		}.Add(gtx.Ops)
		paint.PaintOp{}.Add(gtx.Ops)
		sh.Pop()
	}
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.NavBezel)

	icons := [3]IconKind{IconMonitor, IconSun, IconMoon}
	modes := [3]ThemeMode{ThemeSystem, ThemeLight, ThemeDark}

	inner := gtx
	inner.Constraints.Min = image.Pt(w, h)
	inner.Constraints.Max = image.Pt(w, h)
	layout.UniformInset(unit.Dp(2)).Layout(inner, func(gtx layout.Context) layout.Dimensions {
		var cols []layout.FlexChild
		for i := 0; i < 3; i++ {
			idx := i
			if idx > 0 {
				cols = append(cols, layout.Rigid(layout.Spacer{Width: unit.Dp(2)}.Layout))
			}
			active := mode == modes[idx]
			cols = append(cols, layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				clk := &clicks[idx]
				hovered := clk.Hovered()
				return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					bw := gtx.Constraints.Max.X
					bh := gtx.Constraints.Max.Y
					if active {
						br := image.Rect(0, 0, bw, bh)
						bRad := gtx.Dp(unit.Dp(3))
						FillVerticalGradient(gtx.Ops, br, bRad, th.Palette.KeyBgTop, th.Palette.KeyBgBottom)
						DrawTopBevel(gtx.Ops, br, bRad, th.Palette.Bevel)
					}
					iconCol := th.Palette.Muted
					if active || hovered {
						iconCol = th.Palette.Ink
					}
					cg := gtx
					cg.Constraints.Min = image.Pt(bw, bh)
					cg.Constraints.Max = image.Pt(bw, bh)
					layout.Center.Layout(cg, func(gtx layout.Context) layout.Dimensions {
						return DrawIcon(gtx, icons[idx], unit.Dp(14), iconCol)
					})
					return layout.Dimensions{Size: image.Pt(bw, bh)}
				})
			}))
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cols...)
	})

	return layout.Dimensions{Size: image.Pt(w, h)}
}

func drawKeySurface(ops *op.Ops, th *Theme, face image.Rectangle, rad int, pressed, hovered bool) {
	borderCol := th.Palette.KeyBorder
	switch {
	case pressed:
		FillVerticalGradient(ops, face, rad, th.Palette.KeyActiveTop, th.Palette.KeyActiveBottom)
		// Subtle recessed top inner shadow matching --key-active-shadow.
		if face.Dy() >= 4 {
			spec := cachedRRectPath(face.Dx(), face.Dy(), rad, rad, rad, rad)
			off := op.Offset(face.Min).Push(ops)
			sh := clip.Outline{Path: spec}.Op().Push(ops)
			shade := hexNRGBA(0x000000, 0x29)
			if th.Dark {
				shade = hexNRGBA(0x000000, 0x80)
			}
			paint.LinearGradientOp{
				Stop1:  f32.Pt(0, 0),
				Color1: shade,
				Stop2:  f32.Pt(0, 4),
				Color2: withAlpha(shade, 0),
			}.Add(ops)
			paint.PaintOp{}.Add(ops)
			sh.Pop()
			off.Pop()
		}
	case hovered:
		FillVerticalGradient(ops, face, rad, th.Palette.KeyBgHoverTop, th.Palette.KeyBgHoverBottom)
		DrawTopBevel(ops, face, rad, th.Palette.KeyHighlight)
		borderCol = th.Palette.KeyBorderHover
	default:
		FillVerticalGradient(ops, face, rad, th.Palette.KeyBgTop, th.Palette.KeyBgBottom)
		DrawTopBevel(ops, face, rad, th.Palette.KeyHighlight)
	}
	StrokeRoundedRect(ops, face, rad, 1, borderCol)
}

func layoutNavKey(gtx layout.Context, th *Theme, item NavItem, active bool, clk *widget.Clickable, heightDp unit.Dp) layout.Dimensions {
	pressed := active || clk.Pressed()
	hovered := clk.Hovered() && !pressed
	return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		w := gtx.Constraints.Max.X
		h := gtx.Dp(heightDp)
		rad := gtx.Dp(unit.Dp(4))
		extrude := gtx.Dp(unit.Dp(2))
		yOff := 0
		if pressed {
			yOff = gtx.Dp(unit.Dp(1))
		}

		if !pressed {
			FillRoundedRect(gtx.Ops, image.Rect(0, extrude, w, h+extrude), rad, th.Palette.KeyExtrude)
		}
		face := image.Rect(0, yOff, w, h+yOff)
		drawKeySurface(gtx.Ops, th, face, rad, pressed, hovered)

		st := op.Offset(image.Pt(0, yOff)).Push(gtx.Ops)
		inner := gtx
		inner.Constraints.Min = image.Pt(w, h)
		inner.Constraints.Max = image.Pt(w, h)
		layout.Inset{Left: unit.Dp(11), Right: unit.Dp(10)}.Layout(inner, func(gtx layout.Context) layout.Dimensions {
			return layout.W.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.Y = 0
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if item.Stripe.A > 0 {
							return DrawStripeLampState(gtx, item.Stripe, active, hovered)
						}
						col := th.Palette.Muted
						if active || hovered {
							col = th.Palette.Ink
						}
						return DrawIcon(gtx, item.Icon, unit.Dp(14), col)
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(9)}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return th.TextAligned(gtx, FontUISemiBold(), unit.Sp(13), th.Palette.Ink, text.Start, 1, item.Label)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if item.Badge == "" {
							return layout.Dimensions{}
						}
						return th.NavBadge(gtx, item.Badge, item.BadgeTone)
					}),
				)
			})
		})
		st.Pop()
		return layout.Dimensions{Size: image.Pt(w, h+extrude)}
	})
}

func layoutFooterKey(gtx layout.Context, th *Theme, clk *widget.Clickable, active bool, heightDp unit.Dp, body layout.Widget) layout.Dimensions {
	pressed := active || clk.Pressed()
	hovered := clk.Hovered() && !pressed
	return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		w := gtx.Constraints.Max.X
		h := gtx.Dp(heightDp)
		rad := gtx.Dp(unit.Dp(4))
		extrude := gtx.Dp(unit.Dp(2))
		yOff := 0
		if pressed {
			yOff = gtx.Dp(unit.Dp(1))
		}
		if !pressed {
			FillRoundedRect(gtx.Ops, image.Rect(0, extrude, w, h+extrude), rad, th.Palette.KeyExtrude)
		}
		face := image.Rect(0, yOff, w, h+yOff)
		drawKeySurface(gtx.Ops, th, face, rad, pressed, hovered)

		st := op.Offset(image.Pt(0, yOff)).Push(gtx.Ops)
		inner := gtx
		inner.Constraints.Min = image.Pt(w, h)
		inner.Constraints.Max = image.Pt(w, h)
		layout.Inset{Left: unit.Dp(11), Right: unit.Dp(10)}.Layout(inner, func(gtx layout.Context) layout.Dimensions {
			return layout.W.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.Y = 0
				return body(gtx)
			})
		})
		st.Pop()
		return layout.Dimensions{Size: image.Pt(w, h+extrude)}
	})
}

// PageMasthead draws the clean page header: optional 16×6dp stripe dash,
// 24sp uppercase Alfa Slab One section title (or calm 24sp bold Inter detail title),
// optional quiet count pill, and optional action controls (stacking cleanly onto
// row 2 below 720dp so buttons like "New skill" never wrap mid-word).
type PageMasthead struct {
	Title       string
	DetailTitle bool // True uses calm 24sp bold Inter literal case (design.md Wave D).
	Stripe      color.NRGBA
	Count       string
	Actions     layout.Widget
}

// Layout draws the masthead row, wrapping Actions onto row 2 below 720dp.
func (m PageMasthead) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	narrow := float32(gtx.Constraints.Max.X)/gtx.Metric.PxPerDp <= 720

	titleGroup := func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if m.Stripe.A == 0 {
					return layout.Dimensions{}
				}
				return layout.Inset{Right: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return DrawTitleStripeDash(gtx, m.Stripe)
				})
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if m.DetailTitle {
					return th.Text(gtx, FontUIBold(), unit.Sp(24), th.Palette.Ink, m.Title)
				}
				return th.Text(gtx, FontDisplay(), unit.Sp(24), th.Palette.Ink, strings.ToUpper(m.Title))
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if m.Count == "" {
					return layout.Dimensions{}
				}
				return layout.Inset{Left: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Badge(gtx, m.Count, BadgeNeutral)
				})
			}),
		)
	}

	return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		if narrow && m.Actions != nil {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(titleGroup),
				layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
				layout.Rigid(m.Actions),
			)
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(titleGroup),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if m.Actions == nil {
					return layout.Dimensions{}
				}
				return layout.Inset{Left: unit.Dp(12)}.Layout(gtx, m.Actions)
			}),
		)
	})
}
