package secret_test

import (
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

func TestRedactFailClosedBenignPreservation(t *testing.T) {
	benign := strings.Join([]string{
		"# Daily Ops Brief",
		"",
		"- **Schedule:** `0 9 * * 1-5` (America/New_York)",
		"- Check disk usage on `https://status.example.test/health`",
		"- Placeholder: `{secret:openbot-api}`",
		"",
		"Keep summaries concise and actionable.",
		"",
	}, "\n")

	got, ok := secret.RedactFailClosed(benign, "")
	if !ok {
		t.Fatal("RedactFailClosed returned ok=false on benign text")
	}
	if got != benign {
		t.Fatalf("benign text was altered:\n got: %q\nwant: %q", got, benign)
	}

	empty, ok := secret.RedactFailClosed("", "[CUSTOM]")
	if !ok || empty != "" {
		t.Fatalf("empty text = (%q, %v), want (\"\", true)", empty, ok)
	}
}

func TestRedactFailClosedSingleLineAndCustomMarker(t *testing.T) {
	fakeOpenAI := "sk-proj-" + "fake1234567890abcdefghijklmnop"
	in := "Safe before.\nOPENAI_API_KEY=" + fakeOpenAI + "\nSafe after.\n"

	gotDefault, ok := secret.RedactFailClosed(in, "")
	if !ok {
		t.Fatal("expected ok=true with default marker")
	}
	wantDefault := "Safe before.\n" + secret.DefaultRedactedLineMarker + "\nSafe after.\n"
	if gotDefault != wantDefault {
		t.Fatalf("default marker output:\n got: %q\nwant: %q", gotDefault, wantDefault)
	}

	gotCustom, ok := secret.RedactFailClosed(in, "[SCRUBBED]")
	if !ok {
		t.Fatal("expected ok=true with custom marker")
	}
	wantCustom := "Safe before.\n[SCRUBBED]\nSafe after.\n"
	if gotCustom != wantCustom {
		t.Fatalf("custom marker output:\n got: %q\nwant: %q", gotCustom, wantCustom)
	}
}

func TestRedactFailClosedPEMBlocks(t *testing.T) {
	pemBegin := "-----BEGIN " + "PRIVATE KEY-----"
	pemEnd := "-----END " + "PRIVATE KEY-----"
	opensshBegin := "-----BEGIN " + "OPENSSH PRIVATE KEY-----"
	body1 := "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj"
	body2 := "MzEfYyjiWA4R4/M2bS1+fWIcPm15j2R9N4n8v7kLpQ2rStUvWxYz0123456789ab"
	body3 := "cdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/=="
	unterm1 := "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtz"
	unterm2 := "c2gtZWQyNTUxOQAAACB99887766554433221100aabbccddeeff001122334455="

	t.Run("terminated PEM private key", func(t *testing.T) {
		in := strings.Join([]string{
			"Before PEM.",
			pemBegin,
			body1,
			body2,
			body3,
			pemEnd,
			"After PEM.",
		}, "\n")
		got, ok := secret.RedactFailClosed(in, "")
		if !ok {
			t.Fatal("expected ok=true for terminated PEM")
		}
		for _, bad := range []string{pemBegin, pemEnd, body1, body2, body3} {
			if strings.Contains(got, bad) {
				t.Fatalf("leaked PEM content %q in:\n%s", bad, got)
			}
		}
		if !strings.Contains(got, "Before PEM.") || !strings.Contains(got, "After PEM.") {
			t.Fatalf("surrounding safe text lost:\n%s", got)
		}
		if _, hit := secret.FirstLine(got); hit {
			t.Fatalf("output still triggers secret.FirstLine:\n%s", got)
		}
	})

	t.Run("lowercase EC PEM private key", func(t *testing.T) {
		in := strings.Join([]string{
			"Top line.",
			"-----begin ec private key-----",
			body1,
			"-----end ec private key-----",
			"Bottom line.",
		}, "\n")
		got, ok := secret.RedactFailClosed(in, "")
		if !ok {
			t.Fatal("expected ok=true for lowercase EC PEM")
		}
		if strings.Contains(got, body1) || strings.Contains(strings.ToLower(got), "private key") {
			t.Fatalf("leaked lowercase EC PEM:\n%s", got)
		}
		if !strings.Contains(got, "Top line.") || !strings.Contains(got, "Bottom line.") {
			t.Fatalf("surrounding prose lost:\n%s", got)
		}
	})

	t.Run("unterminated PEM with headers and blank bridge", func(t *testing.T) {
		in := strings.Join([]string{
			"Header note.",
			opensshBegin,
			"Proc-Type: 4,ENCRYPTED",
			"DEK-Info: AES-128-CBC,0123456789ABCDEF",
			"",
			unterm1,
			unterm2,
			"Trailing safe prose after unterminated PEM.",
		}, "\n")
		got, ok := secret.RedactFailClosed(in, "")
		if !ok {
			t.Fatal("expected ok=true for unterminated PEM")
		}
		for _, bad := range []string{opensshBegin, "DEK-Info", "Proc-Type", unterm1, unterm2} {
			if strings.Contains(got, bad) {
				t.Fatalf("leaked unterminated PEM fragment %q:\n%s", bad, got)
			}
		}
		if !strings.Contains(got, "Header note.") || !strings.Contains(got, "Trailing safe prose after unterminated PEM.") {
			t.Fatalf("surrounding safe prose lost:\n%s", got)
		}
	})
}

func TestRedactFailClosedMultilineContinuationsHeredocsAndQuotes(t *testing.T) {
	contSuffix := "9876543210zyxwvutsrqponmlk"
	bsSuffix := "backslashVal9876543210ab"
	heredocPayload := "HEREDOC_BODY_PAYLOAD_123456"
	tabHeredocPayload := "TAB_HEREDOC_PAYLOAD_654321"
	tripleDoubleBody := "TRIPLE_DOUBLE_SECRET_BODY_999999"
	tripleSingleBody := "TRIPLE_SINGLE_SECRET_BODY_888888"
	doubleMultiBody := "DOUBLE_QUOTED_MULTILINE_SECRET_777"

	in := strings.Join([]string{
		"Keep top.",
		`token = ("sk-proj-"`,
		`    "` + contSuffix + `")`,
		`API_KEY=\`,
		bsSuffix,
		`SECRET_KEY=$(cat <<EOF`,
		heredocPayload,
		`EOF`,
		`AUTH_TOKEN=$(cat <<-'END_TOK'`,
		"\t" + tabHeredocPayload,
		"\tEND_TOK",
		`API_SECRET = """`,
		tripleDoubleBody,
		`"""`,
		`PASS_SECRET = '''`,
		tripleSingleBody,
		`'''`,
		`CLIENT_SECRET="sk-proj-1234567890abcdef`,
		doubleMultiBody + `"`,
		"Keep bottom.",
	}, "\n")

	got, ok := secret.RedactFailClosed(in, "")
	if !ok {
		t.Fatal("expected ok=true for bounded multiline secrets")
	}
	for _, bad := range []string{
		contSuffix,
		bsSuffix,
		heredocPayload,
		tabHeredocPayload,
		tripleDoubleBody,
		tripleSingleBody,
		doubleMultiBody,
		"sk-proj-",
	} {
		if strings.Contains(got, bad) {
			t.Fatalf("leaked multiline secret fragment %q:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "Keep top.") || !strings.Contains(got, "Keep bottom.") {
		t.Fatalf("safe surrounding lines lost:\n%s", got)
	}
	if _, hit := secret.FirstLine(got); hit || len(secret.Lines(got)) > 0 {
		t.Fatalf("redacted output still triggers secret detector:\n%s", got)
	}
}

func TestRedactFailClosedRejectsAmbiguousAndInvalidMarker(t *testing.T) {
	cases := []struct {
		name   string
		text   string
		marker string
	}{
		{
			name:   "unterminated double-quoted multiline secret",
			text:   "SECRET_KEY=\"sk-proj-1234567890abcdef\nunterminated_second_line_value",
			marker: "",
		},
		{
			name:   "unterminated double-quoted multiline secret starting on next line",
			text:   "SECRET_KEY=\"\nunterminated_value_line_two",
			marker: "",
		},
		{
			name:   "unterminated heredoc secret",
			text:   "SECRET_KEY=$(cat <<EOF\nsecret_payload_line_1\nstill_no_eof",
			marker: "",
		},
		{
			name:   "unterminated triple-quoted secret",
			text:   "API_TOKEN = \"\"\"\nline_one_of_secret\nnever_closed",
			marker: "",
		},
		{
			name:   "marker with newline rejected",
			text:   "hello world",
			marker: "bad\nmarker",
		},
		{
			name:   "marker containing secret token rejected",
			text:   "hello world",
			marker: "ghp_" + "1234567890abcdefghijklmnopqrstuvwxyz",
		},
		{
			name:   "marker containing PEM begin header rejected",
			text:   "hello world",
			marker: "-----BEGIN " + "PRIVATE KEY-----",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, ok := secret.RedactFailClosed(tc.text, tc.marker)
			if ok || out != "" {
				t.Fatalf("RedactFailClosed(%s) = (%q, %v), want (\"\", false)", tc.name, out, ok)
			}
		})
	}
}
