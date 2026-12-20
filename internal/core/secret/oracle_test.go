package secret

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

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

func secretTriggers() []string {
	fixed := []string{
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
		"é",
		"É",
		"ǅ",
		"İ",
		"Σ",
		"ΣΑΣ",
		"\u00A0",
		"\u3000",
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

func generatedSecretText(rng *testRNG, triggers []string) string {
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
			tok := triggers[rng.below(len(triggers))]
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

func TestFastPathsMatchOracleOnGeneratedSecretText(t *testing.T) {
	triggers := secretTriggers()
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
				text := generatedSecretText(&rng, triggers)
				got := Lines(text)
				want := OracleLines(text)
				if !slices.Equal(got, want) {
					errCh <- fmt.Sprintf("seed %#x: Lines=%v, OracleLines=%v\ntext=%q", seed, got, want, text)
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
	t.Logf("verified %d generated secret texts against naive oracle (triggers=%d)", workers*perWorker, len(triggers))
}

func TestFastPathsMatchOracleOnSecretTriggersAndPairs(t *testing.T) {
	triggers := secretTriggers()
	workers := min(max(runtime.GOMAXPROCS(0), 2), len(triggers))
	chunkSize := (len(triggers) + workers - 1) / workers
	var wg sync.WaitGroup
	errCh := make(chan string, workers)
	for w := range workers {
		start := w * chunkSize
		if start >= len(triggers) {
			break
		}
		end := min(start+chunkSize, len(triggers))
		wg.Add(1)
		go func(slice []string) {
			defer wg.Done()
			for _, a := range slice {
				if got, want := Lines(a), OracleLines(a); !slices.Equal(got, want) {
					errCh <- fmt.Sprintf("trigger %q: Lines=%v, OracleLines=%v", a, got, want)
					return
				}
				for _, b := range triggers {
					pair := a + " " + b
					if got, want := Lines(pair), OracleLines(pair); !slices.Equal(got, want) {
						errCh <- fmt.Sprintf("pair %q: Lines=%v, OracleLines=%v", pair, got, want)
						return
					}
					lines := a + "\n" + b
					if got, want := Lines(lines), OracleLines(lines); !slices.Equal(got, want) {
						errCh <- fmt.Sprintf("lines %q: Lines=%v, OracleLines=%v", lines, got, want)
						return
					}
				}
			}
		}(triggers[start:end])
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
	totalInputs := len(triggers) + 2*len(triggers)*len(triggers)
	t.Logf("verified %d secret trigger/pair inputs against naive oracle (triggers=%d)", totalInputs, len(triggers))
}
