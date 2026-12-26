package webview

import (
	"errors"
	"testing"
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
