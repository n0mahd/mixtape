package nativeui

import (
	"image"

	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
)

// DemoScreen selects which Tactile Studio showcase view DemoApp renders.
type DemoScreen uint8

const (
	ScreenHome DemoScreen = iota
	ScreenBoard
	ScreenSkillsEditor
	ScreenSignIn
)

// DemoApp holds sample Tactile Studio screens using purely synthetic data.
type DemoApp struct {
	Screen DemoScreen
	Chrome ChromeState
	Nav    []NavItem
	Board  WorkBoardState

	homeScroll       widget.List
	skillScroll      widget.List
	search           SearchInput
	skillEditor      CodeEditor
	cliDisclosure    CollapsibleDisclosure
	infoPop          InfoPopover
	autoSyncSwitch   widget.Bool
	reviewClicks     [2]widget.Clickable
	modalPrimaryBtn  widget.Clickable
	modalCancelBtn   widget.Clickable
	skillExportBtn   widget.Clickable
	skillDeleteBtn   widget.Clickable
	tileClicks       [6]widget.Clickable
}

// NewDemoApp constructs a populated Tactile Studio showcase state.
func NewDemoApp(dark bool) *DemoApp {
	mode := ThemeLight
	if dark {
		mode = ThemeDark
	}
	app := &DemoApp{
		Screen: ScreenHome,
		Chrome: ChromeState{
			ActiveSection:   NavHome,
			Sync:            SyncStatus{Tone: LEDLive, Label: "Synced"},
			EditUnlocked:    true,
			EditUnlockLabel: "Edits unlocked · 23h",
			UpdateAvailable: "Update v0.2.0",
			ThemeMode:       mode,
		},
		Nav: DefaultNavItems(2, 18, 4, 27, 6, 9, 3),
		search: SearchInput{
			Placeholder: "Filter skills, instructions, or memory…",
		},
		cliDisclosure: CollapsibleDisclosure{
			Title: "Advanced / CLI",
			Open:  false,
		},
		infoPop: InfoPopover{
			Text: "Ordinary edits sync automatically across paired machines with no passkey prompt.",
		},
		autoSyncSwitch: widget.Bool{Value: true},
	}

	app.Board = WorkBoardState{
		Tab:        BoardNeedsYou,
		SelectedID: "t-1",
		Threads: []BoardThread{
			{
				ID:      "t-1",
				Title:   "Ship native Tactile Studio desktop renderer",
				Project: "mixtape",
				Machine: "studio-laptop",
				Branch:  "feat/native-kit",
				Updated: "2m",
				Tab:     BoardNeedsYou,
				Tone:    LEDWarn,
				Status:  "Needs review",
				Messages: []BoardMessage{
					{
						Role:      "You",
						Timestamp: "00:38",
						Markdown:  "Build the pure-Go Gio widget kit using our exact Inter, Alfa Slab One, and IBM Plex Mono fonts, then verify memory stays under 100 MiB.",
					},
					{
						Role:      "Agent",
						Timestamp: "00:44",
						Markdown: `### Ready for visual review

All six Tactile Studio showcase captures rendered cleanly at 1280×800 in both Dark and Light themes.

- Embedded exact Inter, Alfa Slab One, and IBM Plex Mono font faces
- Kept background daemon free of GUI and WebKit dependencies
- Measured steady heap across 200 headless frame cycles

` + "```go" + `
th := nativeui.NewTheme(shaper, true)
nativeui.LayoutAppChrome(gtx, th, &state, nav, cb, content)
` + "```",
						Preview: &BoardHTMLPreview{
							Title:   "Memory & Frame Budget Report",
							Summary: "200 headless 1280×800 render cycles completed with flat heap allocation and zero leaked textures.",
							URL:     "https://hub.example.ts.net/a/render-report--v1/",
							Metrics: []string{"PSS < 45 MiB", "0 WebKit procs", "200/200 frames"},
						},
					},
				},
			},
			{
				ID:      "t-2",
				Title:   "Consolidate duplicate memory notes after weekly dream pass",
				Project: "knowledge",
				Machine: "home-hub",
				Branch:  "dream/weekly-04",
				Updated: "18m",
				Tab:     BoardNeedsYou,
				Tone:    LEDWarn,
				Status:  "Waiting",
				Messages: []BoardMessage{
					{
						Role:      "Agent",
						Timestamp: "00:26",
						Markdown:  "Merged 4 overlapping notes into `memory/build-cache.md` and pruned 2 stale setup workarounds.",
					},
				},
			},
			{
				ID:      "t-3",
				Title:   "Verify ARM64 desktop package signature on build-box",
				Project: "mixtape",
				Machine: "build-box",
				Branch:  "release/v0.2.0",
				Updated: "4m",
				Tab:     BoardRunning,
				Tone:    LEDAccent,
				Status:  "Running",
				Messages: []BoardMessage{
					{
						Role:      "Agent",
						Timestamp: "00:41",
						Markdown:  "Running native ARM64 race suite and verifying bundle signature.",
					},
				},
			},
			{
				ID:      "t-4",
				Title:   "Refresh docs build and link checker",
				Project: "docs",
				Machine: "home-hub",
				Branch:  "chore/docs-sync",
				Updated: "11m",
				Tab:     BoardRunning,
				Tone:    LEDAccent,
				Status:  "Running",
				Messages: []BoardMessage{
					{
						Role:      "Agent",
						Timestamp: "00:34",
						Markdown:  "Rebuilding static docs bundle and verifying internal route links.",
					},
				},
			},
			{
				ID:      "t-5",
				Title:   "Enable hybrid post-quantum keystore encryption",
				Project: "mixtape",
				Machine: "home-hub",
				Branch:  "feat/pq-keystore",
				Updated: "3h",
				Tab:     BoardDone,
				Tone:    LEDLive,
				Status:  "Done",
				Messages: []BoardMessage{
					{
						Role:      "Agent",
						Timestamp: "21:15",
						Markdown:  "Migrated keystore to ML-KEM-768 + X25519 with transparent legacy decrypt.",
					},
				},
			},
		},
	}

	app.skillEditor.SetContent("SKILL.md", `---
name: tactile-design-audit
description: Inspect Tactile Studio spacing, contrast, and bevels across light and dark themes.
---

# Tactile Design Audit

1. Verify the 3px five-stripe top trim and 204px left rail alignment.
2. Check button states.
`)
	app.skillEditor.Editor.SetText(`---
name: tactile-design-audit
description: Inspect Tactile Studio spacing, contrast, and bevels across light and dark themes.
---

# Tactile Design Audit

1. Verify the 3px five-stripe top trim and 204px left rail alignment.
2. Check hardware keycap bevels, 1px top highlights, and recessed wells.
3. Inspect both Dark and Light captures before marking ready.
`)
	app.skillEditor.Dirty = true

	return app
}

// Layout renders the active DemoApp screen inside the Mixtape AppChrome.
func (app *DemoApp) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	switch app.Screen {
	case ScreenBoard:
		app.Chrome.ActiveSection = NavBoard
	case ScreenSkillsEditor:
		app.Chrome.ActiveSection = NavSkills
	default:
		app.Chrome.ActiveSection = NavHome
	}

	cb := ChromeCallbacks{
		OnSelectSection: func(sec NavSection) {
			switch sec {
			case NavBoard:
				app.Screen = ScreenBoard
			case NavSkills:
				app.Screen = ScreenSkillsEditor
			default:
				app.Screen = ScreenHome
			}
		},
		OnToggleUnlock: func() {
			app.Chrome.EditUnlocked = !app.Chrome.EditUnlocked
		},
	}

	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			return LayoutAppChrome(gtx, th, &app.Chrome, app.Nav, cb, func(gtx layout.Context) layout.Dimensions {
				switch app.Screen {
				case ScreenBoard:
					return app.Board.Layout(gtx, th)
				case ScreenSkillsEditor:
					return app.layoutSkillsEditor(gtx, th)
				default:
					return app.layoutHome(gtx, th)
				}
			})
		}),
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			if app.Screen != ScreenSignIn {
				return layout.Dimensions{}
			}
			return app.layoutSignInModal(gtx, th)
		}),
	)
}

func (app *DemoApp) layoutHome(gtx layout.Context, th *Theme) layout.Dimensions {
	app.homeScroll.Axis = layout.Vertical
	return layout.Inset{
		Top:    unit.Dp(20),
		Bottom: unit.Dp(20),
		Left:   unit.Dp(24),
		Right:  unit.Dp(24),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return app.homeScroll.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return PageMasthead{
						Title: "Home",
						Count: "3 machines",
						Actions: func(gtx layout.Context) layout.Dimensions {
							gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(270)))
							return app.search.Layout(gtx, th)
						},
					}.Layout(gtx, th)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					tiles := []CountTile{
						{Title: "Skills", Count: "18", Detail: "3 active harnesses", Stripe: BrandStripes[0], Click: &app.tileClicks[0]},
						{Title: "Instructions", Count: "4", Detail: "Global + 3 repos", Stripe: BrandStripes[1], Click: &app.tileClicks[1]},
						{Title: "Memory", Count: "27", Detail: "Synced 2m ago", Stripe: BrandStripes[2], Click: &app.tileClicks[2]},
						{Title: "Hooks", Count: "6", Detail: "All checks passing", Stripe: BrandStripes[3], Click: &app.tileClicks[3]},
						{Title: "MCP servers", Count: "9", Detail: "2 secrets stored", Stripe: BrandStripes[4], Click: &app.tileClicks[4]},
						{Title: "Artifacts", Count: "7", Detail: "Live local mirror", Click: &app.tileClicks[5]},
					}
					return TileGrid(gtx, th, 3, unit.Dp(12), tiles)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(18)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return SectionCard{
						Title: "To review",
						Count: "2",
						NoPad: true,
						Trailing: func(gtx layout.Context) layout.Dimensions {
							return PillSwitch{Label: "Auto-sync"}.Layout(gtx, th, &app.autoSyncSwitch)
						},
					}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return ListRow{
									Title:    "release-checklist",
									Meta:     "Claude · Local",
									Subtitle: "Discovered on studio-laptop",
									Stripe:   BrandStripes[0],
									Divider:  true,
									Trailing: func(gtx layout.Context) layout.Dimensions {
										return HardwareButton{Label: "Import", Variant: ButtonPrimary, Compact: true}.Layout(gtx, th, &app.reviewClicks[0])
									},
								}.Layout(gtx, th)
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return ListRow{
									Title:    "Dream proposal · memory/build-cache.md",
									Meta:     "3 notes merged",
									Subtitle: "2+ sessions confirmed · ready to review",
									Stripe:   BrandStripes[2],
									Trailing: func(gtx layout.Context) layout.Dimensions {
										return HardwareButton{Label: "Review", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &app.reviewClicks[1])
									},
								}.Layout(gtx, th)
							}),
						)
					})
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return app.cliDisclosure.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
						return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontMono(), unit.Sp(12), th.Palette.Muted, "mxtp status --json && mxtp sync")
						})
					})
				}),
			)
		})
	})
}

func (app *DemoApp) layoutSkillsEditor(gtx layout.Context, th *Theme) layout.Dimensions {
	app.skillScroll.Axis = layout.Vertical
	return layout.Inset{
		Top:    unit.Dp(20),
		Bottom: unit.Dp(20),
		Left:   unit.Dp(24),
		Right:  unit.Dp(24),
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return app.skillScroll.Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return PageMasthead{
						Title:       "tactile-design-audit",
						DetailTitle: true,
						Stripe:      BrandStripes[0],
						Actions: func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Badge(gtx, "Claude", BadgeNeutral)
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Badge(gtx, "Codex", BadgeNeutral)
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Badge(gtx, "Antigravity", BadgeAccent)
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return HardwareButton{Label: "Export", Variant: ButtonSecondary, Compact: true}.Layout(gtx, th, &app.skillExportBtn)
								}),
								layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return HardwareButton{Label: "Delete", Variant: ButtonDanger, Compact: true}.Layout(gtx, th, &app.skillDeleteBtn)
								}),
							)
						},
					}.Layout(gtx, th)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return app.skillEditor.Layout(gtx, th)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(16)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return SectionCard{
						Title: "Pending diff",
						Count: "+2 / -1",
					}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
						return DiffView{
							Lines: []string{
								"@@ -6,4 +6,5 @@",
								" 1. Verify the 3px five-stripe top trim and 204px left rail alignment.",
								"-2. Check button states.",
								"+2. Check hardware keycap bevels, 1px top highlights, and recessed wells.",
								"+3. Inspect both Dark and Light captures before marking ready.",
							},
						}.Layout(gtx, th)
					})
				}),
			)
		})
	})
}

func (app *DemoApp) layoutSignInModal(gtx layout.Context, th *Theme) layout.Dimensions {
	return Modal(gtx, th, unit.Dp(420), func(gtx layout.Context) layout.Dimensions {
		return layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(6), Left: unit.Dp(6), Right: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return DrawCassetteMark(gtx, unit.Dp(32))
						}),
						layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontDisplay(), unit.Sp(18), th.Palette.BrandInk, "UNLOCK MIXTAPE")
						}),
					)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(13.5), th.Palette.InkSoft, "Confirm with your passkey to unlock editing for 24 hours on this machine.")
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(14)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					m := layout.Inset{Top: unit.Dp(10), Bottom: unit.Dp(10), Left: unit.Dp(12), Right: unit.Dp(12)}
					return SectionCard{NoPad: true}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
						return m.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.StatusLED(gtx, LEDAccent, "Verification code")
								}),
								layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
									return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
								}),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontMonoMedium(), unit.Sp(16), th.Palette.Ink, "482 · 917")
								}),
							)
						})
					})
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(16)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							return HardwareButton{
								Label:   "Unlock with passkey",
								Variant: ButtonPrimary,
								Icon:    IconUnlock,
								Fill:    true,
							}.Layout(gtx, th, &app.modalPrimaryBtn)
						}),
						layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return HardwareButton{
								Label:   "Stay read-only",
								Variant: ButtonSecondary,
							}.Layout(gtx, th, &app.modalCancelBtn)
						}),
					)
				}),
			)
		})
	})
}
