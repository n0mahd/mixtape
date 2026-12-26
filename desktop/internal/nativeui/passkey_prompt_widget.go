package nativeui

import (
	"strings"
	"sync"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
)

// PasskeyPromptWidget renders the Tactile Studio native Gio passkey PIN dialog
// (zero GTK3, zero WebKit). Used directly on Linux and in headless visual proofs.
type PasskeyPromptWidget struct {
	View PasskeyPromptViewPublic

	mu        sync.Mutex
	busy      bool
	errMsg    string
	focusNext promptFocusTarget

	pinInput     TextInput
	confirmInput TextInput
	submitBtn    widget.Clickable
	cancelBtn    widget.Clickable

	OnSubmit func(pin, confirm []byte) (errMsg string, focus promptFocusTarget, started bool)
	OnCancel func()
}

// PasskeyPromptViewPublic exposes the immutable text fields for rendering a PasskeyPromptWidget.
type PasskeyPromptViewPublic = passkeyPromptView

// NewPasskeyPromptWidget constructs a Tactile Studio PIN prompt widget for view.
func NewPasskeyPromptWidget(view passkeyPromptView) *PasskeyPromptWidget {
	w := &PasskeyPromptWidget{
		View:      view,
		errMsg:    view.InitialError,
		focusNext: promptFocusPIN,
		pinInput: TextInput{
			Placeholder: "Enter PIN or passphrase…",
			Masked:      true,
			Mono:        true,
		},
		confirmInput: TextInput{
			Placeholder: "Re-enter PIN or passphrase…",
			Masked:      true,
			Mono:        true,
		},
	}
	w.pinInput.Editor.SingleLine = true
	w.pinInput.Editor.Submit = true
	w.confirmInput.Editor.SingleLine = true
	w.confirmInput.Editor.Submit = true
	return w
}

// ClearFields wipes text in both masked editors immediately.
func (w *PasskeyPromptWidget) ClearFields() {
	w.pinInput.Editor.SetText("")
	w.confirmInput.Editor.SetText("")
}

// SetBusy updates the busy state and optional error message from background submit completion.
func (w *PasskeyPromptWidget) SetBusy(busy bool, errMsg string, focus promptFocusTarget) {
	w.mu.Lock()
	w.busy = busy
	w.errMsg = errMsg
	if focus != promptFocusNone {
		w.focusNext = focus
	}
	w.mu.Unlock()
}

// IsBusy reports whether a PIN submit is currently in flight.
func (w *PasskeyPromptWidget) IsBusy() bool {
	w.mu.Lock()
	b := w.busy
	w.mu.Unlock()
	return b
}

func (w *PasskeyPromptWidget) triggerSubmit() {
	w.mu.Lock()
	if w.busy {
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()

	pinBytes := []byte(w.pinInput.Editor.Text())
	var confirmBytes []byte
	if w.View.ShowConfirm {
		confirmBytes = []byte(w.confirmInput.Editor.Text())
	}

	if w.OnSubmit == nil {
		clear(pinBytes)
		clear(confirmBytes)
		w.SetBusy(false, "Passkey submit handler unavailable.", promptFocusPIN)
		return
	}

	w.SetBusy(true, "", promptFocusNone)
	errMsg, focusTarget, started := w.OnSubmit(pinBytes, confirmBytes)
	if !started {
		w.SetBusy(false, errMsg, focusTarget)
		return
	}
	w.ClearFields()
}

// Layout renders the full Tactile Studio PIN prompt dialog inside gtx.
func (w *PasskeyPromptWidget) Layout(gtx layout.Context, th *Theme) layout.Dimensions {
	w.mu.Lock()
	busy := w.busy
	errMsg := w.errMsg
	focusNext := w.focusNext
	w.focusNext = promptFocusNone
	w.mu.Unlock()

	if focusNext == promptFocusPIN {
		gtx.Execute(key.FocusCmd{Tag: &w.pinInput.Editor})
	} else if focusNext == promptFocusConfirm && w.View.ShowConfirm {
		gtx.Execute(key.FocusCmd{Tag: &w.confirmInput.Editor})
	}

	// Esc cancels when not busy.
	event.Op(gtx.Ops, w)
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		if ke, isKey := ev.(key.Event); isKey && ke.State == key.Press && !busy && w.OnCancel != nil {
			w.ClearFields()
			w.OnCancel()
		}
	}

	for {
		ev, ok := w.pinInput.Editor.Update(gtx)
		if !ok {
			break
		}
		if _, isSub := ev.(widget.SubmitEvent); isSub {
			if w.View.ShowConfirm {
				gtx.Execute(key.FocusCmd{Tag: &w.confirmInput.Editor})
			} else {
				w.triggerSubmit()
			}
		}
	}
	if w.View.ShowConfirm {
		for {
			ev, ok := w.confirmInput.Editor.Update(gtx)
			if !ok {
				break
			}
			if _, isSub := ev.(widget.SubmitEvent); isSub {
				w.triggerSubmit()
			}
		}
	}

	if w.submitBtn.Clicked(gtx) && !busy {
		w.triggerSubmit()
	}
	if w.cancelBtn.Clicked(gtx) && !busy && w.OnCancel != nil {
		w.ClearFields()
		w.OnCancel()
	}

	th.DrawGroundWithGrain(gtx, gtx.Constraints.Max)
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(DrawTopBrandTrim),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				maxW := min(gtx.Constraints.Max.X-gtx.Dp(unit.Dp(32)), gtx.Dp(unit.Dp(460)))
				gtx.Constraints.Min.X = maxW
				gtx.Constraints.Max.X = maxW
				gtx.Constraints.Min.Y = 0
				return layout.Inset{Top: unit.Dp(16), Bottom: unit.Dp(16)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return SectionCard{}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
						var rows []layout.FlexChild
						rows = append(rows,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return DrawCassetteMark(gtx, unit.Dp(28))
									}),
									layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return th.Text(gtx, FontDisplay(), unit.Sp(16), th.Palette.BrandInk, strings.ToUpper(w.View.Heading))
									}),
								)
							}),
							layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontUI(), unit.Sp(13), th.Palette.InkSoft, w.View.Lede)
							}),
						)

						if w.View.OriginLine != "" {
							rows = append(rows,
								layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Badge(gtx, w.View.OriginLine, BadgeNeutral)
								}),
							)
						}

						rows = append(rows,
							layout.Rigid(layout.Spacer{Height: unit.Dp(14)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Ink, w.View.PINLabel)
							}),
							layout.Rigid(layout.Spacer{Height: unit.Dp(5)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return w.pinInput.Layout(gtx, th)
							}),
						)

						if w.View.ShowConfirm {
							rows = append(rows,
								layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Ink, w.View.ConfirmLabel)
								}),
								layout.Rigid(layout.Spacer{Height: unit.Dp(5)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return w.confirmInput.Layout(gtx, th)
								}),
							)
						}

						if errMsg != "" {
							rows = append(rows,
								layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Problem, errMsg)
								}),
							)
						}

						if w.View.HelperHint != "" {
							rows = append(rows,
								layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.Muted, w.View.HelperHint)
								}),
							)
						}

						submitLabel := w.View.SubmitLabel
						if busy {
							submitLabel = "Verifying…"
						}
						rows = append(rows,
							layout.Rigid(layout.Spacer{Height: unit.Dp(16)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
										return HardwareButton{
											Label:   submitLabel,
											Variant: ButtonPrimary,
											Icon:    IconUnlock,
											Fill:    true,
										}.Layout(gtx, th, &w.submitBtn)
									}),
									layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return HardwareButton{
											Label:   w.View.CancelLabel,
											Variant: ButtonSecondary,
										}.Layout(gtx, th, &w.cancelBtn)
									}),
								)
							}),
						)

						return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
					})
				})
			})
		}),
	)
}
