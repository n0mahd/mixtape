package webview

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildPasskeyPromptViewVariants(t *testing.T) {
	createFirst := buildPasskeyPromptView("", PasskeyPromptInfo{
		Kind:            "create-first-pin",
		Origin:          "https://hub.example.ts.net:7443",
		RPID:            "hub.example.ts.net",
		LinuxHelperHint: true,
	}, nil)
	if createFirst.WindowTitle != "Mixtape · Passkey" {
		t.Fatalf("WindowTitle = %q", createFirst.WindowTitle)
	}
	if createFirst.Heading != "Create Mixtape passkey" || !createFirst.ShowConfirm || createFirst.SubmitLabel != "Create passkey" {
		t.Fatalf("create-first-pin view mismatch: %+v", createFirst)
	}
	if createFirst.PINLabel != "New unlock PIN or passphrase" {
		t.Fatalf("PINLabel = %q", createFirst.PINLabel)
	}
	if createFirst.OriginLine != "https://hub.example.ts.net:7443 (hub.example.ts.net)" {
		t.Fatalf("OriginLine = %q", createFirst.OriginLine)
	}
	if createFirst.HelperHint == "" {
		t.Fatal("expected Linux helper hint for create-first-pin")
	}

	unlockCreate := buildPasskeyPromptView("Custom Title", PasskeyPromptInfo{
		Kind:   "unlock-for-create",
		Origin: "https://hub.example.ts.net:7443",
		RPID:   "hub.example.ts.net",
	}, nil)
	if unlockCreate.WindowTitle != "Custom Title" || unlockCreate.ShowConfirm || unlockCreate.SubmitLabel != "Create passkey" {
		t.Fatalf("unlock-for-create view mismatch: %+v", unlockCreate)
	}
	if unlockCreate.HelperHint != "" {
		t.Fatalf("unexpected helper hint: %q", unlockCreate.HelperHint)
	}

	sign := buildPasskeyPromptView("", PasskeyPromptInfo{
		Kind:   "unlock-for-get",
		Origin: "https://hub.example.ts.net:7443",
		RPID:   "hub.example.ts.net",
	}, nil)
	if sign.Heading != "Confirm Mixtape action" || sign.ShowConfirm || sign.SubmitLabel != "Confirm" {
		t.Fatalf("unlock-for-get view mismatch: %+v", sign)
	}

	failed := buildPasskeyPromptView("", PasskeyPromptInfo{}, errors.New("no passkey prompt is active"))
	if failed.Heading != "Verify Mixtape passkey" || failed.SubmitLabel != "Continue" || failed.InitialError != "no passkey prompt is active" {
		t.Fatalf("error fallback view mismatch: %+v", failed)
	}
}

func TestValidatePasskeyPromptInput(t *testing.T) {
	if msg, focus := validatePasskeyPromptInput([]byte("12345"), nil, false); msg != "Use at least 6 characters." || focus != promptFocusPIN {
		t.Fatalf("short PIN = (%q, %v)", msg, focus)
	}
	if msg, focus := validatePasskeyPromptInput([]byte("abcdef"), []byte("abcdeg"), true); msg != "PIN entries do not match." || focus != promptFocusConfirm {
		t.Fatalf("mismatch PIN = (%q, %v)", msg, focus)
	}
	if msg, focus := validatePasskeyPromptInput([]byte("abcdef"), []byte("abcdef"), true); msg != "" || focus != promptFocusNone {
		t.Fatalf("valid confirm PIN = (%q, %v)", msg, focus)
	}
	// 6 multi-byte UTF-8 runes must pass the 6-character minimum.
	if msg, focus := validatePasskeyPromptInput([]byte("αβγδεζ"), nil, false); msg != "" || focus != promptFocusNone {
		t.Fatalf("6-rune UTF-8 PIN = (%q, %v)", msg, focus)
	}
}

func TestPromptSubmitterConcurrentSubmitAndEventClose(t *testing.T) {
	t.Run("submit succeeds during close skips OnCancel and zeros PIN", func(t *testing.T) {
		startedCh := make(chan struct{})
		releaseCh := make(chan struct{})
		var cancelCalls atomic.Int32
		var notifyCalls atomic.Int32

		st := newPromptSubmitter(PasskeyPromptConfig{
			OnSubmit: func(pin []byte) error {
				if string(pin) != "αβγδεζ-pin" {
					t.Errorf("unexpected PIN bytes: %q", pin)
				}
				close(startedCh)
				<-releaseCh
				return nil
			},
			OnCancel: func() {
				cancelCalls.Add(1)
			},
		}, false)

		pinBuf := []byte("αβγδεζ-pin")
		if errMsg, focus, started := st.startSubmit(pinBuf, nil, func(bool, string) {
			notifyCalls.Add(1)
		}); !started || errMsg != "" || focus != promptFocusNone {
			t.Fatalf("startSubmit = (%q, %v, %v), want started", errMsg, focus, started)
		}

		<-startedCh
		finishDone := make(chan struct{})
		go func() {
			defer close(finishDone)
			st.finish()
		}()

		// finish() must wait for in-flight OnSubmit instead of racing ahead to OnCancel.
		select {
		case <-finishDone:
			t.Fatal("finish() returned while OnSubmit was still in flight")
		case <-time.After(30 * time.Millisecond):
		}

		close(releaseCh)
		select {
		case <-finishDone:
		case <-time.After(2 * time.Second):
			t.Fatal("finish() did not return after OnSubmit completed")
		}

		if got := cancelCalls.Load(); got != 0 {
			t.Fatalf("OnCancel called %d times after successful submit, want 0", got)
		}
		if got := notifyCalls.Load(); got != 0 {
			t.Fatalf("notifyDone called %d times after close, want 0", got)
		}
		for i, b := range pinBuf {
			if b != 0 {
				t.Fatalf("pinBuf[%d] = %d, want 0 after submit", i, b)
			}
		}
	})

	t.Run("submit fails during close runs OnCancel only after OnSubmit joins", func(t *testing.T) {
		startedCh := make(chan struct{})
		releaseCh := make(chan struct{})
		var submitDone atomic.Bool
		var cancelSawSubmitDone atomic.Bool
		var cancelCalls atomic.Int32

		st := newPromptSubmitter(PasskeyPromptConfig{
			OnSubmit: func(_ []byte) error {
				close(startedCh)
				<-releaseCh
				submitDone.Store(true)
				return errors.New("wrong PIN")
			},
			OnCancel: func() {
				cancelSawSubmitDone.Store(submitDone.Load())
				cancelCalls.Add(1)
			},
		}, true)

		pinBuf := []byte("123456")
		confirmBuf := []byte("123456")
		if errMsg, _, started := st.startSubmit(pinBuf, confirmBuf, nil); !started || errMsg != "" {
			t.Fatalf("startSubmit failed: %q", errMsg)
		}
		for i, b := range confirmBuf {
			if b != 0 {
				t.Fatalf("confirmBuf[%d] = %d, want 0 immediately after validation", i, b)
			}
		}

		<-startedCh
		finishDone := make(chan struct{})
		go func() {
			defer close(finishDone)
			st.finish()
		}()

		select {
		case <-finishDone:
			t.Fatal("finish() returned while OnSubmit was still in flight")
		case <-time.After(30 * time.Millisecond):
		}

		close(releaseCh)
		select {
		case <-finishDone:
		case <-time.After(2 * time.Second):
			t.Fatal("finish() did not return after OnSubmit failed")
		}

		if got := cancelCalls.Load(); got != 1 {
			t.Fatalf("OnCancel called %d times, want 1", got)
		}
		if !cancelSawSubmitDone.Load() {
			t.Fatal("OnCancel ran before OnSubmit finished")
		}
	})
}
