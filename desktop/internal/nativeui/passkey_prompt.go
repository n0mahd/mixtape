package nativeui

import (
	"crypto/subtle"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

const (
	defaultPasskeyPromptWidth     = 440
	defaultPasskeyPromptHeight    = 400
	defaultPasskeyPromptMinWidth  = 400
	defaultPasskeyPromptMinHeight = 360
	passkeyPromptMinPINRunes      = 6
	passkeyPromptLinuxHintText    = "Tip: Enable Fingerprint / Touch ID in Settings (Passkeys) or This machine to unlock without a PIN." // #nosec G101 -- user-facing UI hint text, not a credential
)

// PasskeyPromptInfo is the non-secret metadata fetched from passkey_prompt_info.
type PasskeyPromptInfo struct {
	Kind            string `json:"kind"`
	Origin          string `json:"origin"`
	RPID            string `json:"rpId"`
	LinuxHelperHint bool   `json:"linuxHelperHint"`
}

// PasskeyPromptConfig configures the zero-WebKit, zero-GTK3 native passkey PIN modal
// (rendered via Gio on Linux and AppKit NSPanel on macOS).
type PasskeyPromptConfig struct {
	Title           string
	Width           int
	Height          int
	MinWidth        int
	MinHeight       int
	NonResizable    bool
	AlwaysOnTop     bool
	DarkMode        bool
	AutoCloseTestMS int

	// FetchInfo retrieves passkey_prompt_info over the authenticated Unix-socket IPC.
	FetchInfo func() (PasskeyPromptInfo, error)
	// OnSubmit delivers the user-entered PIN bytes to passkey_prompt_submit.
	// Callers zero pin immediately after OnSubmit returns.
	OnSubmit func(pin []byte) error
	// OnCancel notifies passkey_prompt_cancel when dismissed, escaped, or closed.
	OnCancel func()
	// OnShutdown, when non-nil, runs after window destruction and in-flight submit
	// completion before a Gio window exits the process, so callers can close IPC
	// clients and wipe bearer tokens even when os.Exit bypasses defers.
	OnShutdown func()
}

type passkeyPromptView struct {
	WindowTitle  string
	Heading      string
	Lede         string
	OriginLine   string
	PINLabel     string
	ConfirmLabel string
	ShowConfirm  bool
	SubmitLabel  string
	CancelLabel  string
	HelperHint   string
	InitialError string
}

func normalizePasskeyPromptDimensions(cfg *PasskeyPromptConfig) {
	if cfg == nil {
		return
	}
	if strings.TrimSpace(cfg.Title) == "" {
		cfg.Title = "Mixtape · Passkey"
	}
	if cfg.Width <= 0 {
		cfg.Width = defaultPasskeyPromptWidth
	}
	if cfg.Height <= 0 {
		cfg.Height = defaultPasskeyPromptHeight
	}
	if cfg.MinWidth <= 0 {
		cfg.MinWidth = defaultPasskeyPromptMinWidth
	}
	if cfg.MinHeight <= 0 {
		cfg.MinHeight = defaultPasskeyPromptMinHeight
	}
}

func buildPasskeyPromptView(windowTitle string, info PasskeyPromptInfo, fetchErr error) passkeyPromptView {
	title := strings.TrimSpace(windowTitle)
	if title == "" {
		title = "Mixtape · Passkey"
	}
	v := passkeyPromptView{
		WindowTitle:  title,
		Heading:      "Verify Mixtape passkey",
		Lede:         "Unlock your Mixtape Desktop passkey vault.",
		PINLabel:     "Unlock PIN or passphrase",
		ConfirmLabel: "Confirm PIN or passphrase",
		SubmitLabel:  "Continue",
		CancelLabel:  "Cancel",
	}
	if fetchErr != nil {
		v.InitialError = fetchErr.Error()
		return v
	}

	if info.Origin != "" || info.RPID != "" {
		v.OriginLine = info.Origin + " (" + info.RPID + ")"
	}
	switch info.Kind {
	case "create-first-pin":
		v.Heading = "Create Mixtape passkey"
		v.Lede = "Choose an unlock PIN or passphrase (at least 6 characters) to encrypt your device passkey."
		v.PINLabel = "New unlock PIN or passphrase"
		v.ShowConfirm = true
		v.SubmitLabel = "Create passkey"
	case "unlock-for-create":
		v.Heading = "Create Mixtape passkey"
		v.Lede = "Enter your Mixtape Desktop unlock PIN or passphrase to add a passkey for this hub."
		v.SubmitLabel = "Create passkey"
	default:
		v.Heading = "Confirm Mixtape action"
		v.Lede = "Enter your Mixtape Desktop unlock PIN or passphrase to sign with your passkey."
		v.SubmitLabel = "Confirm"
	}
	if info.LinuxHelperHint {
		v.HelperHint = passkeyPromptLinuxHintText
	}
	return v
}

type promptFocusTarget int

const (
	promptFocusNone promptFocusTarget = iota
	promptFocusPIN
	promptFocusConfirm
)

func validatePasskeyPromptInput(pin, confirm []byte, requireConfirm bool) (string, promptFocusTarget) {
	if utf8.RuneCount(pin) < passkeyPromptMinPINRunes {
		return "Use at least 6 characters.", promptFocusPIN
	}
	if requireConfirm && subtle.ConstantTimeCompare(pin, confirm) != 1 {
		return "PIN entries do not match.", promptFocusConfirm
	}
	return "", promptFocusNone
}

var nextPromptGen atomic.Uint64

// promptSubmitter coordinates validation, background OnSubmit execution, PIN zeroing,
// and shutdown synchronization so EventClose / SIGTERM never races an in-flight submit
// or fires OnCancel before OnSubmit has finished.
type promptSubmitter struct {
	cfg            PasskeyPromptConfig
	requireConfirm bool
	gen            uint64
	submitted      atomic.Bool
	closed         atomic.Bool
	submitWG       sync.WaitGroup
}

func newPromptSubmitter(cfg PasskeyPromptConfig, requireConfirm bool) *promptSubmitter {
	return &promptSubmitter{
		cfg:            cfg,
		requireConfirm: requireConfirm,
		gen:            nextPromptGen.Add(1),
	}
}

func (s *promptSubmitter) startSubmit(pinBytes, confirmBytes []byte, notifyDone func(ok bool, errMsg string)) (string, promptFocusTarget, bool) {
	errMsg, focusTarget := validatePasskeyPromptInput(pinBytes, confirmBytes, s.requireConfirm)
	clear(confirmBytes)
	if errMsg != "" {
		clear(pinBytes)
		return errMsg, focusTarget, false
	}
	if s.cfg.OnSubmit == nil {
		clear(pinBytes)
		return "Passkey submit handler unavailable.", promptFocusNone, false
	}

	s.submitWG.Add(1)
	go func(pin []byte, submitFn func([]byte) error) {
		defer s.submitWG.Done()
		defer clear(pin)
		err := submitFn(pin)
		if err != nil {
			if !s.closed.Load() && notifyDone != nil {
				notifyDone(false, err.Error())
			}
			return
		}
		s.submitted.Store(true)
		if !s.closed.Load() && notifyDone != nil {
			notifyDone(true, "")
		}
	}(pinBytes, s.cfg.OnSubmit)
	return "", promptFocusNone, true
}

func (s *promptSubmitter) finish() {
	s.closed.Store(true)
	s.submitWG.Wait()
	if !s.submitted.Load() && s.cfg.OnCancel != nil {
		s.cfg.OnCancel()
	}
}
