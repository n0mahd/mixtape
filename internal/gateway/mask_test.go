//go:build unix

package gateway

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/crypto"
)

func TestMaskSetScrubsRawBase64AndPercentEncoded(t *testing.T) {
	raw := "sk_live_demo_secret+123/456"
	sec := crypto.NewSecretBytes([]byte(raw))
	defer sec.Zero()

	mask := NewMaskSet([]*crypto.SecretBytes{sec})
	defer mask.Zero()

	b64Std := base64.StdEncoding.EncodeToString([]byte(raw))
	b64URL := base64.RawURLEncoding.EncodeToString([]byte(raw))
	pct := "sk_live_demo_secret%2B123%2F456"
	payload := "err: " + raw + " | b64=" + b64Std + " | url64=" + b64URL + " | pct=" + pct

	scrubbed := mask.ScrubString(payload)
	for _, leak := range []string{"sk_live_demo_secret", b64Std, b64URL, pct} {
		if strings.Contains(scrubbed, leak) {
			t.Fatalf("scrubbed output still contains %q: %s", leak, scrubbed)
		}
	}
	if got := strings.Count(scrubbed, Redacted); got != 4 {
		t.Fatalf("expected 4 redactions, got %d in %q", got, scrubbed)
	}
}

func TestMaskSetIgnoresShortValuesAndScrubsJSONAndHeaders(t *testing.T) {
	short := crypto.NewSecretBytes([]byte("1234567"))
	long := crypto.NewSecretBytes([]byte("tok_super_secret_98765"))
	defer short.Zero()
	defer long.Zero()

	mask := NewMaskSet([]*crypto.SecretBytes{short, long})
	defer mask.Zero()

	if strings.Contains(mask.String(), "tok_super_secret") || strings.Contains(mask.GoString(), "tok_super_secret") {
		t.Fatalf("MaskSet String/GoString leaked secret")
	}

	val := map[string]any{
		"error":  map[string]any{"message": "bad key tok_super_secret_98765 (code 1234567)"},
		"nested": []any{"ok", "tok_super_secret_98765"},
		"num":    42,
	}
	scrubbed := mask.ScrubJSON(val)
	encoded, err := json.Marshal(scrubbed)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(encoded)
	if strings.Contains(s, "tok_super_secret_98765") {
		t.Fatalf("JSON still contains secret: %s", s)
	}
	if !strings.Contains(s, "1234567") {
		t.Fatalf("short value should not be masked: %s", s)
	}
	if got := strings.Count(s, Redacted); got != 2 {
		t.Fatalf("expected 2 redactions, got %d in %s", got, s)
	}

	h := make(http.Header)
	h.Set("Mcp-Session-Id", "sess-tok_super_secret_98765")
	mask.ScrubHeaders(h)
	if got := h.Get("Mcp-Session-Id"); got != "sess-"+Redacted {
		t.Fatalf("unexpected header value: %q", got)
	}
}

func TestMaskSetScrubErrorTextUsesCoreSecretDetector(t *testing.T) {
	sec := crypto.NewSecretBytes([]byte("custom_injected_secret_value"))
	defer sec.Zero()
	mask := NewMaskSet([]*crypto.SecretBytes{sec})
	defer mask.Zero()

	// Both the injected secret and an uninjected GitHub-shaped token are scrubbed.
	ghToken := "ghp_0123456789abcdef0123456789abcdef0123" // #nosec G101 -- synthetic test token
	in := "failed with custom_injected_secret_value and " + ghToken
	out := mask.ScrubErrorText(in)
	if strings.Contains(out, "custom_injected_secret_value") {
		t.Fatalf("injected secret leaked: %s", out)
	}
	if strings.Contains(out, ghToken) {
		t.Fatalf("heuristic secret leaked: %s", out)
	}
}

func TestMaskSetValueAndPointerFormattingAndMarshaling(t *testing.T) {
	raw := "sk_live_value_and_pointer_secret_42"
	sec := crypto.NewSecretBytes([]byte(raw))
	defer sec.Zero()

	mask := NewMaskSet([]*crypto.SecretBytes{sec})
	defer mask.Zero()

	var nilMask *MaskSet
	for _, s := range []string{
		fmt.Sprintf("%v", mask),
		fmt.Sprintf("%#v", mask),
		fmt.Sprintf("%v", *mask),
		fmt.Sprintf("%#v", *mask),
		fmt.Sprintf("%v", nilMask),
		fmt.Sprintf("%#v", nilMask),
	} {
		if strings.Contains(s, raw) || strings.Contains(s, "sk_live_") {
			t.Fatalf("MaskSet formatting leaked secret: %s", s)
		}
	}

	if _, err := json.Marshal(mask); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("json.Marshal(*MaskSet) err = %v, want ErrSecretSerialization", err)
	}
	if _, err := json.Marshal(*mask); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("json.Marshal(MaskSet) err = %v, want ErrSecretSerialization", err)
	}
	if _, err := mask.MarshalText(); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("(*MaskSet).MarshalText() err = %v, want ErrSecretSerialization", err)
	}
	if _, err := (*mask).MarshalText(); !errors.Is(err, crypto.ErrSecretSerialization) {
		t.Fatalf("MaskSet.MarshalText() err = %v, want ErrSecretSerialization", err)
	}
}
