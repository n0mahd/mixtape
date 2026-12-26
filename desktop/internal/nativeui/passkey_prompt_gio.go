//go:build !darwin || !cgo

package nativeui

import (
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"gioui.org/app"
	"gioui.org/io/system"
	"gioui.org/op"
	"gioui.org/unit"
)

var (
	gioPromptMu  sync.RWMutex
	gioPromptWin *app.Window
)

// FocusPasskeyPrompt raises and focuses the active native Gio passkey PIN window.
func FocusPasskeyPrompt() {
	gioPromptMu.RLock()
	w := gioPromptWin
	gioPromptMu.RUnlock()
	if w != nil {
		w.Perform(system.ActionRaise)
	}
}

// ClosePasskeyPrompt closes the active native Gio passkey PIN window cleanly.
func ClosePasskeyPrompt() {
	gioPromptMu.RLock()
	w := gioPromptWin
	gioPromptMu.RUnlock()
	if w != nil {
		w.Perform(system.ActionClose)
	}
}

// RunPasskeyPrompt opens the pure-Go Gio Tactile Studio passkey PIN modal
// (zero GTK3, zero WebKit) and blocks until the user submits, cancels, or closes.
func RunPasskeyPrompt(cfg PasskeyPromptConfig) error {
	normalizePasskeyPromptDimensions(&cfg)

	shaper, err := NewShaper()
	if err != nil {
		return fmt.Errorf("load nativeui fonts: %w", err)
	}

	var info PasskeyPromptInfo
	var fetchErr error
	if cfg.FetchInfo != nil {
		info, fetchErr = cfg.FetchInfo()
	}
	view := buildPasskeyPromptView(cfg.Title, info, fetchErr)
	st := newPromptSubmitter(cfg, view.ShowConfirm)

	th := NewTheme(shaper, cfg.DarkMode)
	promptW := NewPasskeyPromptWidget(view)

	doneCh := make(chan struct{})
	errCh := make(chan error, 1)

	go func() {
		w := new(app.Window)
		opts := []app.Option{
			app.Title(view.WindowTitle),
			app.Size(unit.Dp(cfg.Width), unit.Dp(cfg.Height)),
			app.MinSize(unit.Dp(cfg.MinWidth), unit.Dp(cfg.MinHeight)),
		}
		if cfg.NonResizable {
			opts = append(opts, app.MaxSize(unit.Dp(cfg.Width), unit.Dp(cfg.Height)))
		}
		w.Option(opts...)

		gioPromptMu.Lock()
		gioPromptWin = w
		gioPromptMu.Unlock()
		defer func() {
			gioPromptMu.Lock()
			if gioPromptWin == w {
				gioPromptWin = nil
			}
			gioPromptMu.Unlock()
		}()

		promptW.OnCancel = func() {
			w.Perform(system.ActionClose)
		}
		promptW.OnSubmit = func(pin, confirm []byte) (string, promptFocusTarget, bool) {
			return st.startSubmit(pin, confirm, func(ok bool, msg string) {
				if ok {
					w.Perform(system.ActionClose)
					return
				}
				if msg == "" {
					msg = "Unlock failed."
				}
				promptW.SetBusy(false, msg, promptFocusPIN)
				w.Invalidate()
			})
		}

		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		go func() {
			select {
			case <-sigCh:
				w.Perform(system.ActionClose)
			case <-doneCh:
			}
			signal.Stop(sigCh)
		}()

		if cfg.AutoCloseTestMS > 0 {
			go func(ms int) {
				timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
					w.Perform(system.ActionClose)
				case <-doneCh:
				}
			}(cfg.AutoCloseTestMS)
		}

		var ops op.Ops
		var loopErr error
		for {
			switch e := w.Event().(type) {
			case app.DestroyEvent:
				promptW.ClearFields()
				loopErr = e.Err
				close(doneCh)
				st.finish()
				if cfg.OnShutdown != nil {
					cfg.OnShutdown()
				}
				errCh <- loopErr
				if loopErr != nil {
					fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: %v\n", loopErr)
					os.Exit(1)
				}
				os.Exit(0)
			case app.FrameEvent:
				gtx := app.NewContext(&ops, e)
				promptW.Layout(gtx, th)
				e.Frame(gtx.Ops)
			}
		}
	}()

	app.Main()
	return <-errCh
}
