//go:build unix

package main

import (
	"encoding/json"
	"testing"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
)

func TestMarshalPINPayloadMatchesJSON(t *testing.T) {
	cases := []string{
		"123456",
		`p@ss"w\ord` + "\t\n\r\b\f\x01",
		"αβγδεζ-passphrase",
	}
	for _, tc := range cases {
		raw := marshalPINPayload([]byte(tc))
		var decoded struct {
			PIN string `json:"pin"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal(%q) failed: %v (raw=%s)", tc, err, raw)
		}
		if decoded.PIN != tc {
			t.Fatalf("decoded PIN = %q, want %q", decoded.PIN, tc)
		}
	}
}

func TestResolvePasskeyPromptPageURL(t *testing.T) {
	cfg := ipc.Bootstrap{
		MainOrigin: "http://127.0.0.1:1",
		InitialURL: "http://127.0.0.1:1/passkey-prompt.html",
	}
	if got := resolvePasskeyPromptPageURL(cfg); got != "http://127.0.0.1:1/passkey-prompt.html" {
		t.Fatalf("got %q", got)
	}
	cfg.InitialURL = "https://evil.example/steal"
	if got := resolvePasskeyPromptPageURL(cfg); got != "http://127.0.0.1:1/passkey-prompt.html" {
		t.Fatalf("off-origin InitialURL must fall back to MainOrigin, got %q", got)
	}
}
