package web

import (
	"testing"
)

func TestParseFormBytesWithSecretPercentEncodedKey(t *testing.T) {
	t.Parallel()

	raw := []byte("provider=grokbot&secret%5Fvalue=tok%2Bpart%20one+two&endpoint=https%3A%2F%2Fexample.test&csrf=abc123")
	vals, secBuf, err := parseFormBytesWithSecret(raw, "secret_value")
	defer clear(secBuf)
	if err != nil {
		t.Fatalf("parseFormBytesWithSecret: %v", err)
	}
	if _, exists := vals["secret_value"]; exists {
		t.Fatalf("percent-encoded secret_value leaked into vals: %+v", vals)
	}
	if _, exists := vals["secret%5Fvalue"]; exists {
		t.Fatalf("raw percent-encoded secret key leaked into vals: %+v", vals)
	}
	if got, want := string(secBuf), "tok+part one two"; got != want {
		t.Fatalf("secretOut = %q, want %q", got, want)
	}
	if got := vals.Get("provider"); got != "grokbot" {
		t.Fatalf("provider = %q, want grokbot", got)
	}
	if got := vals.Get("endpoint"); got != "https://example.test" {
		t.Fatalf("endpoint = %q, want https://example.test", got)
	}
	if got := vals.Get("csrf"); got != "abc123" {
		t.Fatalf("csrf = %q, want abc123", got)
	}
}
