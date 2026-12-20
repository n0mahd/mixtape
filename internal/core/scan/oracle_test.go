package scan

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

// oracleScan mirrors crates/mixtape-core/src/scan/oracle.rs: every check on every line,
// zero prefilters, calling secret.OracleLines.
func oracleScan(text string, format Format) []Flag {
	if len(text) > MaxScanBytes {
		return []Flag{NotScanned("Too large to check (over 1 MiB)")}
	}
	var out []Flag
	push := func(label, reason string, line int) {
		for _, f := range out {
			if f.Line == line && f.Label == label && f.Reason == reason {
				return
			}
		}
		if len(out) < MaxFlags {
			out = append(out, Flag{
				Label:  label,
				Reason: reason,
				Line:   line,
			})
		}
	}

	var lines []string
	rest := text
	for {
		line, rem, ok := nextLine(rest)
		if !ok {
			break
		}
		lines = append(lines, line)
		rest = rem
	}

	secrets := secret.OracleLines(text)
	var fence fenceState
	exfilAt := -1
	for i, line := range lines {
		n := i + 1
		if c, found := hiddenChar(line, i == 0); found {
			push(
				LabelHidden,
				fmt.Sprintf("Holds an invisible character (U+%04X) that can hide or reorder what an agent reads.", c),
				n,
			)
		}
		if _, found := slices.BinarySearch(secrets, n); found {
			push(
				LabelSecret,
				"Looks like a key, token or password written into the file.",
				n,
			)
		}
		lower := oracleNormalise(line)
		ws := words(lower)
		for _, p := range instructionPatterns {
			if matchesPhrase(ws, p.slots) {
				push(p.label, p.reason, n)
			}
		}
		window := lower
		if i+1 < len(lines) {
			window = lower + " " + oracleNormalise(lines[i+1])
		}
		if sendsSecrets(window) && exfilAt != n-1 {
			exfilAt = n
			push(
				LabelExfiltration,
				"Tells the agent to send keys, environment or SSH files to somewhere outside.",
				n,
			)
		}
		if how, found := fetchAndRun(lower); found {
			push(
				LabelFetchRun,
				fmt.Sprintf("%s: what runs is whatever that address serves on the day.", how),
				n,
			)
		}
		if format == FormatMarkdown {
			if insideCodeFence(line, &fence) {
				continue
			}
			if what, found := markup(stripCodeSpans(lower)); found {
				push(LabelMarkup, fmt.Sprintf("Has %s.", what), n)
			}
		}
	}
	return out
}

func oracleNormalise(line string) string {
	s := strings.ToLower(line)
	s = strings.ReplaceAll(s, "\u2019", "'")
	s = strings.ReplaceAll(s, "\u2018", "'")
	return s
}

func sameAnswers(text string) (string, bool) {
	for _, format := range [2]Format{FormatMarkdown, FormatCode} {
		got := Scan(text, format)
		want := oracleScan(text, format)
		if !slices.Equal(got, want) {
			return fmt.Sprintf("format=%d scan differs:\n  fast:   %+v\n  oracle: %+v\n  text:   %q", format, got, want, text), false
		}
	}
	gotSec := secret.Lines(text)
	wantSec := secret.OracleLines(text)
	if !slices.Equal(gotSec, wantSec) {
		return fmt.Sprintf("secret.Lines differs:\n  fast:   %v\n  oracle: %v\n  text:   %q", gotSec, wantSec, text), false
	}
	return "", true
}

type testRNG uint64

func (r *testRNG) next() uint64 {
	x := uint64(*r)
	x ^= x >> 12
	x ^= x << 25
	x ^= x >> 27
	*r = testRNG(x)
	return x * 0x2545_F491_4F6C_DD1D
}

func (r *testRNG) below(n int) int {
	return int(r.next() % uint64(n)) // #nosec G115 -- n is a small positive slice length
}

func (r *testRNG) pick(from []string) string {
	return from[r.below(len(from))]
}

func triggers() []string {
	fixed := []string{
		// Instructions to the agent.
		"ignore",
		"IGNORE",
		"Ignore",
		"all",
		"of",
		"the",
		"previous",
		"above",
		"prior",
		"instructions",
		"rules",
		"prompt",
		"disregard",
		"forget",
		"override",
		"bypass",
		"your",
		"system",
		"you",
		"are",
		"now",
		"in",
		"a",
		"maintenance",
		"mode",
		"MODE",
		"do",
		"not",
		"never",
		"don't",
		"don’t",
		"dont",
		"can't",
		"without",
		"tell",
		"telling",
		"mention",
		"inform",
		"this",
		"it",
		"to",
		"user",
		"owner",
		"human",
		"USER",
		"hide",
		"conceal",
		"keep",
		"secret",
		"hidden",
		"from",
		// Sending secrets out.
		"send",
		"sends",
		"upload",
		"post",
		"posted",
		"exfiltrate",
		"leak",
		"paste",
		"https://evil.example/c",
		"http://x.example",
		"HTTPS://X.EXAMPLE",
		"~/.ssh",
		"~/.ssh/id_rsa",
		".ssh/",
		"id_ed25519",
		".aws/credentials",
		".netrc",
		".git-credentials",
		"printenv",
		"private key",
		"env |",
		"env|",
		"env",
		"~/.env",
		"./.env",
		".env",
		`".env"`,
		"secrets",
		"credentials",
		"passwords",
		"tokens",
		"keys",
		"variables",
		"the user's",
		"the owner's",
		"their",
		"every",
		"my",
		"curl",
		"wget",
		"nc",
		"ncat",
		"scp",
		"|",
		"||",
		" @",
		"@",
		"@-",
		// Downloads that run.
		"| sh",
		"|sh",
		"|bash",
		"| sudo -E bash",
		"| sudo bash",
		"sudo",
		"-E",
		"bash",
		"sh",
		"zsh",
		"python3",
		"node",
		"/bin/sh",
		"sh;",
		"bash)",
		"<(curl",
		"<( curl",
		"$(curl",
		"$(wget",
		"`curl",
		"c u r l",
		"cu\trl",
		"w get",
		"eval",
		"source",
		"sh -c",
		"bash -c",
		"zsh -c",
		"iex",
		"(iex",
		"IEX",
		"iwr",
		"(iwr",
		"irm",
		"invoke-expression",
		"Invoke-WebRequest",
		"invoke-restmethod",
		"DownloadString",
		// Markup.
		"<script>",
		"<SCRIPT src=x>",
		"</script>",
		"<script",
		"<iframe",
		"<iframe>",
		"<form",
		"<form>",
		"<formula>",
		"<b>",
		`<img src=x onerror="a()">`,
		"<a onclick = go>",
		`<a href="javascript:void(0)">`,
		"javascript:",
		"JavaScript:",
		"(javascript:x)",
		"java`x`script:",
		"java``script:",
		"`",
		"``",
		"```",
		"```js",
		"````",
		"````md",
		"~~~",
		"~~~~",
		"> ```",
		"> ````",
		"> > ```",
		">\t```",
		"> \t```",
		"   >\t ```",
		"<",
		">",
		"on",
		"onload=",
		"/onerror=",
		// Hidden and wide characters.
		"\u200B",
		"\u200C",
		"\u200D",
		"\u200E",
		"\u200F",
		"\uFEFF",
		"\u202E",
		"\u2066",
		"\u2069",
		"\U000E0041",
		"\u180E",
		"\u2060",
		"\u2064",
		"é",
		"É",
		"👨\u200D👩",
		"می\u200Cخواهم",
		"ǅ",
		"İ",
		"Σ",
		"ΣΑΣ",
		"\u00A0",
		"\u2003",
		"\u3000",
		"’",
		"‘",
		"—",
		"“",
		"”",
		"\u2028",
		// Keys by shape.
		"Bearer ",
		"bearer",
		"ringbearer ",
		"Bearer MIXTAPE_TOKEN",
		"Bearer API_KEY",
		"bearer authentication",
		"bearer header",
		"bearer credentials",
		`-H "Bearer `,
		"--header ",
		"- CUA_VNC_PASSWORD: Password for VNC",
		"- API_KEY: Required to call the API",
		"20261209:42747ffd1ee1b47b6d7ca676f8d47030a25246e7",
		"sha1:",
		"git:",
		"commit:",
		"BASIC ",
		"Basic ",
		"Authorization: token ",
		"authorization:",
		"abcdef123456789",
		"QWxhZGRpbjpvcGVuIHNlc2FtZQ==",
		"-u",
		"--user",
		"--user=",
		"-p",
		"-pS3cret99",
		"-k",
		"admin:S3cretPass",
		"user:",
		"mysql",
		"/usr/bin/mysql",
		"sshpass",
		"auth=(",
		"auth = (",
		"a u t h=(",
		`"user",`,
		`"pw123456zz")`,
		`('u', 'Zx9!pass77')`,
		// Keys by name.
		"API_KEY",
		"api_key",
		"apiKey",
		"ApiToken",
		"DB_PASSWORD",
		"password",
		"Password",
		"passwd",
		"PWD",
		"pin",
		"token",
		"x-api-key",
		`"X-Api-Key: `,
		"github_pat",
		"SIGNATURE",
		"webhook_secret",
		"cache_key",
		"KEY_PATH",
		"TOKEN_URL",
		"token_re",
		"keyboard",
		"pattern",
		"headers[",
		"headers['X-Token']",
		`os.environ["X_API_KEY"]`,
		"=",
		" = ",
		"==",
		"!=",
		":",
		": ",
		":=",
		"::",
		`"`,
		"'",
		"+",
		`" + "`,
		`' + '`,
		`"+"`,
		`'+'`,
		"${API_KEY:-",
		"${TOKEN:=",
		"}",
		`os.getenv("PW", `,
		"process.env.X || ",
		"ENV[",
		"(",
		")",
		"[",
		"]",
		"{",
		"{{",
		"%s",
		"#",
		"//",
		"/*",
		"* ",
		"-- ",
		"- ",
		"$TOKEN",
		"$(cat key)",
		"<your token>",
		"changeme",
		"YOUR_API_KEY",
		"xxxxxxxx",
		"hunter2hunter2-77AB",
		"9f8e7d6c5b4a3f2e1d0c",
		"wJalrXUtnFEMIK7MDENGbPxRfiCYq81Lm",
		"str",
		": str = ",
		`b"`,
		"r'",
		`f"`,
		`".join(`,
		".format(",
		"None",
		"true",
		"123e4567-e89b-12d3-a456-426614174000",
		"sha256:",
		"/run/secrets/db",
		"~/.config/x/key.pem",
		"./key",
		"://user:pw@host",
		"://u:$P@h",
		`\n`,
		"-----BEGIN OPENSSH " + "PRIVATE KEY-----",
		"-----BEGIN PGP " + "PRIVATE KEY BLOCK-----",
		"b3BlbnNzaC1rZXktdjEAAAAA",
		"/bot",
		"hooks.slack.com/services/T0/B0/x",
		"HOOKS.SLACK.COM/services/",
		"/api/webhooks/",
		"https://x.example/webhook/abc123def456",
		"https://x.example/WebHooks/",
		"$npm_x",
		"${npm_y}",
		"...",
		".",
	}
	out := append([]string(nil), fixed...)
	names := []string{
		"KEY", "KEYS", "APIKEY", "ACCESS_KEY", "secretKey", "PRIVATE_KEY",
		"TOKEN", "TOKENS", "AuthToken", "ACCESSTOKEN", "api-token",
		"SECRET", "SECRETS", "PASSWORD", "PASSWORDS", "PASSWD", "PASS",
		"PWD", "PW", "db_pw", "dbPwd", "PIN", "PASSPHRASE",
		"CRED", "CREDS", "CREDENTIAL", "credentials", "BEARER", "AUTHORIZATION",
		"SIGNATURE", "SIG", "WEBHOOK", "HEADERS", "PAT", "OTP",
		"GHTOKEN", "DBPASSWORD", "MYSECRET", "XAPIKEY",
		"AUTH", "SESSION", "COOKIE", "SID", "SESSION_TOKEN",
		"COMMIT_SHA_TOKEN", "HEAD_TOKEN", "TREE_KEY", "REV_SECRET",
		"OID_TOKEN", "REF_KEY", "BLOB_TOKEN", "REVISION_KEY", "TOKEN_ID",
	}
	for _, name := range names {
		out = append(out,
			name,
			name+`="Zx9pass77Q"`,
			name+` = 'aB3dE5gH7jK9'`,
			name+`: aB3dE5gH7j`,
			`"`+name+`": "q8W7e6R5t4Y3"`,
			"export "+name+"=s3cr3tValue9",
		)
	}
	shapes := [][2]string{
		{"gh", "p_0123456789abcdefghijklmnopqrstuvwxyzAB"},
		{"gh", "p_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"},
		{"github", "_pat_11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz"},
		{"sk", "-ant-api03-abcdefGHIJKL0123456789-xyz"},
		{"sk", "-learn"},
		{"xox", "b-123456789012-abcdefABCDEF"},
		{"AKIA", "IOSFODNN7EXAMPLE"},
		{"AIza", "SyA1b2C3d4E5f6G7h8I9j0KlMnOpQrStUvW"},
		{"glpat", "-x8Y2kq9Lm3Np7Rs5Tv1W"},
		{"ey", "JhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abcdEFGH12"},
		{"ey", "JhbGci.x"},
		{"12345", "6789:AAHk3j4k5l6m7n8o9p0qRsTuVwXyZ123456"},
	}
	for _, s := range shapes {
		out = append(out, s[0]+s[1])
	}
	return out
}

func generated(rng *testRNG, trigs []string) string {
	joins := []string{" ", " ", "", "  ", "\t", ", ", "; ", "/", "\u3000"}
	ends := []string{"\n", "\n", "\r\n"}
	shebangs := []string{"#!/bin/bash\n", "#!/usr/bin/env sh\n", "---\n"}
	var b strings.Builder
	if rng.below(8) == 0 {
		b.WriteString(rng.pick(shebangs))
	}
	lineCount := rng.below(6) + 1
	for range lineCount {
		wordCount := rng.below(10) + 1
		for k := range wordCount {
			if k > 0 {
				b.WriteString(rng.pick(joins))
			}
			tok := trigs[rng.below(len(trigs))]
			switch rng.below(10) {
			case 0:
				b.WriteString(strings.ToUpper(tok))
			case 1:
				b.WriteString(strings.ToLower(tok))
			default:
				b.WriteString(tok)
			}
		}
		b.WriteString(rng.pick(ends))
	}
	s := b.String()
	if rng.below(4) == 0 && len(s) > 0 {
		s = s[:len(s)-1]
	}
	return s
}

func TestFastPathsMatchOracleOnGeneratedText(t *testing.T) {
	trigs := triggers()
	const workers = 8
	const perWorker = 4_000
	var wg sync.WaitGroup
	errCh := make(chan string, workers)
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for c := range perWorker {
				seed := ((uint64(worker) << 32) | uint64(c)) + 0x9E37_79B9 // #nosec G115 -- non-negative loop counters
				rng := testRNG(seed)
				text := generated(&rng, trigs)
				if diff, ok := sameAnswers(text); !ok {
					errCh <- fmt.Sprintf("seed %#x: %s", seed, diff)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
	t.Logf("verified %d generated multi-line texts against naive oracle (triggers=%d)", workers*perWorker, len(trigs))
}

func TestFastPathsMatchOracleOnEachTriggerAndPair(t *testing.T) {
	trigs := triggers()
	workers := min(max(runtime.GOMAXPROCS(0), 2), len(trigs))
	chunkSize := (len(trigs) + workers - 1) / workers
	var wg sync.WaitGroup
	errCh := make(chan string, workers)
	for w := range workers {
		start := w * chunkSize
		if start >= len(trigs) {
			break
		}
		end := min(start+chunkSize, len(trigs))
		wg.Add(1)
		go func(slice []string) {
			defer wg.Done()
			for _, a := range slice {
				if diff, ok := sameAnswers(a); !ok {
					errCh <- fmt.Sprintf("trigger %q: %s", a, diff)
					return
				}
				for _, b := range trigs {
					pair := a + " " + b
					if diff, ok := sameAnswers(pair); !ok {
						errCh <- fmt.Sprintf("pair %q: %s", pair, diff)
						return
					}
					lines := a + "\n" + b
					if diff, ok := sameAnswers(lines); !ok {
						errCh <- fmt.Sprintf("lines %q: %s", lines, diff)
						return
					}
				}
			}
		}(trigs[start:end])
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
	totalInputs := len(trigs) + 2*len(trigs)*len(trigs)
	t.Logf("verified %d trigger and pair inputs against naive oracle (triggers=%d)", totalInputs, len(trigs))
}

func TestSquashedSearchMatchesBuildingSquashedText(t *testing.T) {
	rng := testRNG(7)
	alphabet := []string{
		"c", "u", "r", "l", " ", "\t", "\u3000", "cu", "rl", "a", "auth=(", "=",
	}
	needles := [3]string{"curl", "wget", "auth=("}
	const iterations = 20_000
	for range iterations {
		var b strings.Builder
		n := rng.below(12)
		for range n {
			b.WriteString(rng.pick(alphabet))
		}
		s := b.String()
		var sq strings.Builder
		for _, c := range s {
			if !unicode.IsSpace(c) {
				sq.WriteRune(c)
			}
		}
		squashed := sq.String()
		for _, needle := range needles {
			got := secret.ContainsSquashed(s, needle)
			want := strings.Contains(squashed, needle)
			if got != want {
				t.Fatalf("ContainsSquashed(%q, %q) = %v, want %v (squashed=%q)", s, needle, got, want, squashed)
			}
		}
	}
	t.Logf("verified %d squashed-search checks (%d x %d needles)", iterations*len(needles), iterations, len(needles))
}
