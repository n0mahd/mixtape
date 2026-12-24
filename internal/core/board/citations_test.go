package board

import (
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

func testPercentEncode(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := range len(s) {
		c := s[i]
		isUnreserved := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~'
		if isUnreserved {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

func buildTestCitationURL(envID, threadID, msgID, text, prefix, suffix, comment string) string {
	var q strings.Builder
	q.WriteString("text=")
	q.WriteString(testPercentEncode(text))
	q.WriteString("&start=0&end=24&prefix=")
	q.WriteString(testPercentEncode(prefix))
	q.WriteString("&suffix=")
	q.WriteString(testPercentEncode(suffix))
	if comment != "" {
		q.WriteString("&comment=")
		q.WriteString(testPercentEncode(comment))
	}
	return "t3-citation://v1/" + testPercentEncode(envID) + "/" + testPercentEncode(threadID) + "/" + testPercentEncode(msgID) + "?" + q.String()
}

func TestCitationURLSecretBypassBlockedAndRedacted(t *testing.T) {
	t.Parallel()

	ghp := "ghp_" + "1234567890abcdef1234567890abcdef1234"            // pre-commit:allow-secret
	openai := "sk-" + "proj-1234567890abcdef1234567890abcdef12345678" // pre-commit:allow-secret
	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9." +                  // pre-commit:allow-secret
		"eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkFsaWNlIn0." + // pre-commit:allow-secret
		"SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c" // pre-commit:allow-secret
	pem := "-----BEGIN PRIVATE KEY-----\nMIIEvgIBADANBgkqhkiG9w0BAQEFAASCBKgw\n-----END PRIVATE KEY-----" // pre-commit:allow-secret

	secretPayloads := []struct {
		name     string
		val      string
		leakSubs []string
	}{
		{
			name:     "percent-encoded ghp token",
			val:      "use " + ghp + " for push",
			leakSubs: []string{"ghp_", "1234567890abcdef"},
		},
		{
			name:     "percent-encoded OPENAI_API_KEY assignment",
			val:      "OPENAI_API_KEY=" + openai,
			leakSubs: []string{"sk-proj", "1234567890abcdef"},
		},
		{
			name:     "percent-encoded Authorization Bearer header",
			val:      "Authorization: Bearer " + jwt,
			leakSubs: []string{"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9", "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"},
		},
		{
			name:     "percent-encoded PEM private key",
			val:      pem,
			leakSubs: []string{"BEGIN%20PRIVATE", "MIIEvgIBADANBgkqhkiG9w0BAQEFAASCBKgw"},
		},
		{
			name:     "percent-encoded standalone JWT",
			val:      "token " + jwt,
			leakSubs: []string{"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9", "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"},
		},
	}

	fieldSlots := []struct {
		name  string
		build func(secretVal string) string
	}{
		{
			name: "text",
			build: func(s string) string {
				return "[Assistant quote](" + buildTestCitationURL("env-1", "thr-1", "msg-1", s, "", "", "") + ")"
			},
		},
		{
			name: "prefix",
			build: func(s string) string {
				return "[Assistant quote](" + buildTestCitationURL("env-1", "thr-1", "msg-1", "safe quote", s, "", "") + ")"
			},
		},
		{
			name: "suffix",
			build: func(s string) string {
				return "[Assistant quote](" + buildTestCitationURL("env-1", "thr-1", "msg-1", "safe quote", "", s, "") + ")"
			},
		},
		{
			name: "comment",
			build: func(s string) string {
				return "[Assistant quote](" + buildTestCitationURL("env-1", "thr-1", "msg-1", "safe quote", "", "", s) + ")"
			},
		},
		{
			name: "fenced code block",
			build: func(s string) string {
				return "```md\n[Assistant quote](" + buildTestCitationURL("env-1", "thr-1", "msg-1", s, "", "", "") + ")\n```"
			},
		},
		{
			name: "bare malformed URL missing required params",
			build: func(s string) string {
				return "See t3-citation://v1/env-1/thr-1/msg-1?text=" + testPercentEncode(s) + "&broken=%ZZ"
			},
		},
	}

	for _, payload := range secretPayloads {
		for _, slot := range fieldSlots {
			t.Run(payload.name+"/"+slot.name, func(t *testing.T) {
				t.Parallel()
				msg := slot.build(payload.val)
				if !TextHasSecret(msg) {
					t.Fatalf("TextHasSecret returned false for %q", msg)
				}
				act := Action{Value: ActionReplyThread{ThreadID: "thr-1", Message: msg}}
				if !act.HasSecret() {
					t.Fatalf("Action.HasSecret() returned false for %q", msg)
				}
				redacted := RedactText(msg)
				if !strings.Contains(redacted, secret.Hidden) {
					t.Fatalf("RedactText did not insert %q: %q", secret.Hidden, redacted)
				}
				if strings.Contains(redacted, "t3-citation://v1/") {
					t.Fatalf("RedactText left t3-citation URL intact: %q", redacted)
				}
				for _, leak := range payload.leakSubs {
					if strings.Contains(redacted, leak) {
						t.Errorf("RedactText leaked %q in %q", leak, redacted)
					}
				}
				if TextHasSecret(redacted) {
					t.Errorf("TextHasSecret still true after RedactText: %q", redacted)
				}
			})
		}
	}
}

func TestCitationURLBenignProseNotFlagged(t *testing.T) {
	t.Parallel()

	benign := "[Assistant quote](" + buildTestCitationURL(
		"env-studio-1",
		"t3-89cf6b82-2fc2e19c5b2662ed",
		"550e8400-e29b-41d4-a716-446655440000",
		"2-second debounced reader cuts WAL lag to 14ms",
		"The ",
		" with zero drops.",
		"Confirm this latency under burst writes",
	) + ")"

	if TextHasSecret(benign) {
		t.Fatalf("TextHasSecret false-positive on benign citation: %q", benign)
	}
	act := Action{Value: ActionReplyThread{ThreadID: "thr-1", Message: benign}}
	if act.HasSecret() {
		t.Fatalf("Action.HasSecret() false-positive on benign citation: %q", benign)
	}
	if got := RedactText(benign); got != benign {
		t.Fatalf("RedactText mutated benign citation:\ngot:  %q\nwant: %q", got, benign)
	}
}
