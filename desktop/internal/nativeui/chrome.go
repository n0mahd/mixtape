package nativeui

import (
	"image"
	"image/color"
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
	NavRoutines     NavSection = "routines"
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

	brandClick    widget.Clickable
	navClicks     map[NavSection]*widget.Clickable
	syncClick     widget.Clickable
	unlockClick   widget.Clickable
	updateClick   widget.Clickable
	settingsClick widget.Clickable
	signOutClick  widget.Clickable
	themeSeg      SegmentedControl
}

// ChromeCallbacks wires rail actions to the caller.
type ChromeCallbacks struct {
	OnSelectSection func(NavSection)
	OnToggleUnlock  func()
	OnUpdate        func()
	OnSignOut       func()
	OnThemeMode     func(ThemeMode)
}

// DefaultNavItems returns the canonical Mixtape left rail section list.
func DefaultNavItems(boardNeedsYou, skills, instructions, memory, hooks, mcp, machines int) []NavItem {
	items := []NavItem{
		{ID: NavBoard, Label: "Board", Icon: IconBoard, Badge: posCountStr(boardNeedsYou), BadgeTone: BadgeWarn},
		{ID: NavSkills, Label: "Skills", Stripe: BrandStripes[0], Badge: posCountStr(skills), BadgeTone: BadgeNeutral},
		{ID: NavInstructions, Label: "Instructions", Stripe: BrandStripes[1], Badge: posCountStr(instructions), BadgeTone: BadgeNeutral},
		{ID: NavMemory, Label: "Memory", Stripe: BrandStripes[2], Badge: posCountStr(memory), BadgeTone: BadgeNeutral},
		{ID: NavHooks, Label: "Hooks", Stripe: BrandStripes[3], Badge: posCountStr(hooks), BadgeTone: BadgeNeutral},
		{ID: NavMCP, Label: "MCP", Stripe: BrandStripes[4], Badge: posCountStr(mcp), BadgeTone: BadgeNeutral},
		{ID: NavMachines, Label: "Machines", Icon: IconMachines, Badge: posCountStr(machines), BadgeTone: BadgeNeutral, Divider: true},
		{ID: NavAgents, Label: "Agents", Icon: IconAgents},
		{ID: NavRoutines, Label: "Routines", Icon: IconRoutines},
		{ID: NavThisMachine, Label: "This machine", Icon: IconThisMachine},
	}
	return items
}

// NavItemsFromShell converts a shared coreui.Shell navigation list into Tactile Studio rail keys,
// always appending the native "This machine" entry at the end of the secondary section.
func NavItemsFromShell(shell coreui.Shell) []NavItem {
	var items []NavItem
	sawSecondary := false
	for _, n := range shell.Nav {
		if n.ID == "home" || n.ID == "settings" || n.ID == "this-machine" {
			continue
		}
		sec := NavSection(n.ID)
		divider := false
		if n.Group == coreui.NavGroupSecondary && !sawSecondary {
			sawSecondary = true
			divider = len(items) > 0
		}
		stripe := StripeColor(n.Stripe)
		if n.ID == "board" {
			stripe = color.NRGBA{}
		}
		items = append(items, NavItem{
			ID:        sec,
			Label:     n.Label,
			Stripe:    stripe,
			Icon:      iconForNavID(n.ID),
			Badge:     posCountStr(n.Count),
			BadgeTone: badgeToneFromCore(n.BadgeTone),
			Divider:   divider,
		})
	}
	items = append(items, NavItem{
		ID:      NavThisMachine,
		Label:   "This machine",
		Icon:    IconThisMachine,
		Divider: !sawSecondary && len(items) > 0,
	})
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
	case "routines":
		return IconRoutines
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

// LayoutAppChrome renders the 3px 5-stripe top trim, sticky 204dp Tactile
// Studio left rail, and the right content canvas with micro-dot grain.
func LayoutAppChrome(
	gtx layout.Context,
	th *Theme,
	state *ChromeState,
	items []NavItem,
	cb ChromeCallbacks,
	content layout.Widget,
) layout.Dimensions {
	if state.brandClick.Clicked(gtx) && cb.OnSelectSection != nil {
		cb.OnSelectSection(NavHome)
	}
	for _, it := range items {
		if state.clickFor(it.ID).Clicked(gtx) && cb.OnSelectSection != nil {
			cb.OnSelectSection(it.ID)
		}
	}
	if state.syncClick.Clicked(gtx) && cb.OnSelectSection != nil {
		cb.OnSelectSection(NavSettings)
	}
	if state.settingsClick.Clicked(gtx) && cb.OnSelectSection != nil {
		cb.OnSelectSection(NavSettings)
	}
	if state.signOutClick.Clicked(gtx) && cb.OnSignOut != nil {
		cb.OnSignOut()
	}
	if state.unlockClick.Clicked(gtx) && cb.OnToggleUnlock != nil {
		cb.OnToggleUnlock()
	}
	if state.updateClick.Clicked(gtx) && cb.OnUpdate != nil {
		cb.OnUpdate()
	}
	state.themeSeg.Selected = int(state.ThemeMode)

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(DrawTopBrandTrim),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layoutRail(gtx, th, state, items, cb)
				}),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					th.DrawGroundWithGrain(gtx, gtx.Constraints.Max)
					return content(gtx)
				}),
			)
		}),
	)
}

func layoutRail(
	gtx layout.Context,
	th *Theme,
	state *ChromeState,
	items []NavItem,
	cb ChromeCallbacks,
) layout.Dimensions {
	railW := gtx.Dp(unit.Dp(SharedLayoutTokens().RailWidth))
	railH := gtx.Constraints.Max.Y
	gtx.Constraints.Min = image.Pt(railW, railH)
	gtx.Constraints.Max = image.Pt(railW, railH)

	// Brushed faceplate background + right bezel border.
	st := clip.Rect(image.Rect(0, 0, railW, railH)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.NavPlate)
	st.Pop()
	bz := clip.Rect(image.Rect(railW-1, 0, railW, railH)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, th.Palette.NavBezel)
	bz.Pop()

	return layout.Inset{
		Top:    unit.Dp(12),
		Bottom: unit.Dp(10),
		Left:   unit.Dp(11),
		Right:  unit.Dp(12),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			// Brand header: cassette mark + MIXTAPE Alfa Slab One wordmark.
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return state.brandClick.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layout.Inset{Top: unit.Dp(2), Bottom: unit.Dp(10), Left: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return DrawCassetteMark(gtx, unit.Dp(26))
									}),
									layout.Rigid(layout.Spacer{Width: unit.Dp(9)}.Layout),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return th.Text(gtx, FontDisplay(), unit.Sp(17), th.Palette.BrandInk, "MIXTAPE")
									}),
								)
							})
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
			// Primary & secondary hardware nav keys.
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				var rows []layout.FlexChild
				for i, item := range items {
					it := item
					if it.Divider {
						rows = append(rows,
							layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								d := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
								paint.Fill(gtx.Ops, th.Palette.NavBezel)
								d.Pop()
								return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
							}),
							layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
						)
					} else if i > 0 {
						rows = append(rows, layout.Rigid(layout.Spacer{Height: unit.Dp(5)}.Layout))
					}
					rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutNavKey(gtx, th, it, state.ActiveSection == it.ID, state.clickFor(it.ID))
					}))
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
			}),
			// Flexible spacer pushes footer controls to the bottom of the rail.
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, gtx.Constraints.Min.Y)}
			}),
			// Bottom rail controls: reserved Update slot (no vertical shift), Sync LED, Passkey Unlock/Lock, Settings, Sign out, Theme switch.
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						// Reserve a fixed height slot above the footer divider so async update
						// availability never shifts the footer controls vertically.
						slotH := gtx.Dp(unit.Dp(35))
						if state.UpdateAvailable == "" {
							return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, slotH)}
						}
						return layout.Inset{Bottom: unit.Dp(5)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layoutFooterKey(gtx, th, &state.updateClick, false, color.NRGBA{}, func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return DrawIcon(gtx, IconUpdate, unit.Dp(12), th.Palette.Accent)
									}),
									layout.Rigid(layout.Spacer{Width: unit.Dp(7)}.Layout),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return th.Text(gtx, FontUISemiBold(), unit.Sp(12), th.Palette.Accent, state.UpdateAvailable)
									}),
								)
							})
						})
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						d := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
						paint.Fill(gtx.Ops, th.Palette.NavBezel)
						d.Pop()
						return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutFooterKey(gtx, th, &state.syncClick, false, color.NRGBA{}, func(gtx layout.Context) layout.Dimensions {
							lbl := state.Sync.Label
							if lbl == "" {
								lbl = "Synced"
							}
							return th.StatusLED(gtx, state.Sync.Tone, lbl)
						})
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(5)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						// Render unlocked state as a beveled clickable keycap with a live border
						// and lock icon so users can tell at a glance it is clickable to lock edits.
						borderAccent := color.NRGBA{}
						if state.EditUnlocked {
							borderAccent = th.Palette.LiveBorder
						}
						return layoutFooterKey(gtx, th, &state.unlockClick, false, borderAccent, func(gtx layout.Context) layout.Dimensions {
							icon := IconLock
							col := th.Palette.Muted
							lbl := state.EditUnlockLabel
							if state.EditUnlocked {
								col = th.Palette.Live
								if lbl == "" {
									lbl = "Edits unlocked"
								}
							} else if lbl == "" {
								lbl = "Unlock editing"
							}
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return DrawIcon(gtx, icon, unit.Dp(12), col)
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(7)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontUIMedium(), unit.Sp(12), th.Palette.Ink, lbl)
								}),
							)
						})
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(5)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutFooterKey(gtx, th, &state.settingsClick, state.ActiveSection == NavSettings, color.NRGBA{}, func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									col := th.Palette.Muted
									if state.ActiveSection == NavSettings {
										col = th.Palette.Ink
									}
									return DrawIcon(gtx, IconSettings, unit.Dp(12), col)
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(7)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontUIMedium(), unit.Sp(12), th.Palette.Ink, "Settings")
								}),
							)
						})
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if cb.OnSignOut == nil {
							return layout.Dimensions{}
						}
						return layout.Inset{Top: unit.Dp(5)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layoutFooterKey(gtx, th, &state.signOutClick, false, color.NRGBA{}, func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return DrawIcon(gtx, IconSignOut, unit.Dp(12), th.Palette.Muted)
									}),
									layout.Rigid(layout.Spacer{Width: unit.Dp(7)}.Layout),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return th.Text(gtx, FontUIMedium(), unit.Sp(12), th.Palette.InkSoft, "Sign out")
									}),
								)
							})
						})
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(7)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						state.themeSeg.Fill = true
						dims, changed := state.themeSeg.Layout(gtx, th, []SegmentOption{
							{Label: "Light"},
							{Label: "Dark"},
							{Label: "Auto"},
						}, true)
						if changed {
							state.ThemeMode = ThemeMode(state.themeSeg.Selected)
							if cb.OnThemeMode != nil {
								cb.OnThemeMode(state.ThemeMode)
							}
						}
						return dims
					}),
				)
			}),
		)
	})
}

func layoutNavKey(gtx layout.Context, th *Theme, item NavItem, active bool, clk *widget.Clickable) layout.Dimensions {
	pressed := active || clk.Pressed()
	return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		w := gtx.Constraints.Max.X
		h := gtx.Dp(unit.Dp(32))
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
		if pressed {
			FillVerticalGradient(gtx.Ops, face, rad, th.Palette.KeyActiveTop, th.Palette.KeyActiveBottom)
		} else {
			FillVerticalGradient(gtx.Ops, face, rad, th.Palette.KeyBgTop, th.Palette.KeyBgBottom)
			DrawTopBevel(gtx.Ops, face, rad, th.Palette.KeyHighlight)
		}
		borderCol := th.Palette.KeyBorder
		if active {
			accentBar := item.Stripe
			if accentBar.A == 0 {
				accentBar = th.Palette.Accent
			}
			barW := gtx.Dp(unit.Dp(3))
			barRect := image.Rect(1, yOff+3, 1+barW, h+yOff-3)
			FillRoundedRect(gtx.Ops, barRect, 2, accentBar)
			borderCol = withAlpha(accentBar, 0x99)
		}
		StrokeRoundedRect(gtx.Ops, face, rad, 1, borderCol)

		st := op.Offset(image.Pt(0, yOff)).Push(gtx.Ops)
		inner := gtx
		inner.Constraints.Min = image.Pt(w, h)
		inner.Constraints.Max = image.Pt(w, h)
		layout.Inset{Left: unit.Dp(10), Right: unit.Dp(8)}.Layout(inner, func(gtx layout.Context) layout.Dimensions {
			return layout.W.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.Y = 0
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if item.Stripe.A > 0 {
							return DrawStripeLamp(gtx, item.Stripe, active)
						}
						col := th.Palette.Muted
						if active {
							col = th.Palette.Ink
						}
						return DrawIcon(gtx, item.Icon, unit.Dp(13), col)
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(9)}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUISemiBold(), unit.Sp(12.5), th.Palette.Ink, item.Label)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if item.Badge == "" {
							return layout.Dimensions{}
						}
						tone := item.BadgeTone
						if active && tone == BadgeNeutral {
							tone = BadgeAccent
						}
						return th.Badge(gtx, item.Badge, tone)
					}),
				)
			})
		})
		st.Pop()
		return layout.Dimensions{Size: image.Pt(w, h+extrude)}
	})
}

func layoutFooterKey(gtx layout.Context, th *Theme, clk *widget.Clickable, active bool, borderOverride color.NRGBA, body layout.Widget) layout.Dimensions {
	pressed := active || clk.Pressed()
	return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		w := gtx.Constraints.Max.X
		h := gtx.Dp(unit.Dp(28))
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
		if pressed {
			FillVerticalGradient(gtx.Ops, face, rad, th.Palette.KeyActiveTop, th.Palette.KeyActiveBottom)
		} else {
			FillVerticalGradient(gtx.Ops, face, rad, th.Palette.KeyBgTop, th.Palette.KeyBgBottom)
			DrawTopBevel(gtx.Ops, face, rad, th.Palette.KeyHighlight)
		}
		borderCol := th.Palette.KeyBorder
		if borderOverride.A > 0 {
			borderCol = borderOverride
		} else if active {
			barW := gtx.Dp(unit.Dp(3))
			barRect := image.Rect(1, yOff+3, 1+barW, h+yOff-3)
			FillRoundedRect(gtx.Ops, barRect, 2, th.Palette.Accent)
			borderCol = withAlpha(th.Palette.Accent, 0x99)
		}
		StrokeRoundedRect(gtx.Ops, face, rad, 1, borderCol)

		st := op.Offset(image.Pt(0, yOff)).Push(gtx.Ops)
		inner := gtx
		inner.Constraints.Min = image.Pt(w, h)
		inner.Constraints.Max = image.Pt(w, h)
		layout.Inset{Left: unit.Dp(9), Right: unit.Dp(9)}.Layout(inner, func(gtx layout.Context) layout.Dimensions {
			return layout.W.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.Y = 0
				return body(gtx)
			})
		})
		st.Pop()
		return layout.Dimensions{Size: image.Pt(w, h+extrude)}
	})
}

// PageMasthead draws the clean single-row page header: optional 16×6dp stripe
// dash, uppercase Alfa Slab One section title (or calm bold Inter detail title),
// optional quiet count pill, and optional right-aligned action controls.
type PageMasthead struct {
	Title       string
	DetailTitle bool // True uses calm 24sp bold Inter literal case (design.md Wave D).
	Stripe      color.NRGBA
	Count       string
	Actions     layout.Widget
}

// Layout draws the masthead row.
func (m PageMasthead) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	return layout.Inset{Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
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
					return th.Text(gtx, FontUIBold(), unit.Sp(22), th.Palette.Ink, m.Title)
				}
				return th.Text(gtx, FontDisplay(), unit.Sp(22), th.Palette.Ink, strings.ToUpper(m.Title))
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if m.Count == "" {
					return layout.Dimensions{}
				}
				return layout.Inset{Left: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Badge(gtx, m.Count, BadgeNeutral)
				})
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if m.Actions == nil {
					return layout.Dimensions{}
				}
				return m.Actions(gtx)
			}),
		)
	})
}
