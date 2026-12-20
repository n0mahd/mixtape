package secret

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func assertScript(t *testing.T, flagged, clean []string) {
	t.Helper()
	for _, text := range flagged {
		if !InScript(text) {
			t.Errorf("missed secret in script: %q", text)
		}
	}
	for _, text := range clean {
		if InScript(text) {
			t.Errorf("false-positive secret in script: %q", text)
		}
	}
}

func TestWideFirstCharacterIsJudgedNotSplit(t *testing.T) {
	for _, a := range []string{"—headless", "-€x", "“x”", "＄HOME", "日本語"} {
		if InArgs([]string{a}) {
			t.Errorf("InArgs(%q) = true, want false", a)
		}
		if InCommand("npx", []string{a}) {
			t.Errorf("InCommand(npx, %q) = true, want false", a)
		}
		_ = LooksLikeSecret(a)
	}
}

func TestKnownShapesAreSecret(t *testing.T) {
	pemSample := "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEowIBAAKCAQEAabc\n-----END RSA " + "PRIVATE KEY-----"
	cases := []string{
		"notes\nghp_" + strings.Repeat("0", 36),
		"a\tsk-test" + strings.Repeat("0", 16),
		"x\u00a0sk-test" + strings.Repeat("0", 16),
		"sk-test" + strings.Repeat("0", 16),
		"ghp_" + strings.Repeat("0", 36),
		"github_pat_" + strings.Repeat("0", 20),
		"xoxb-0000000000-000000000000",
		"AKIA" + strings.Repeat("0", 16),
		"key-" + strings.Repeat("0", 20),
		"Bearer abc",
		"https://me:hunter2@example.invalid/x",
		"{secret:github}",
		"Zx8Qw3Lp0Rt7Yv2Nm5Kb9Hc4",
		"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6",
		"--token=ghp_" + strings.Repeat("0", 36),
		// Headers, judged by the name.
		"x-api-key: sk-ant-api00-" + strings.Repeat("0", 12),
		"X-API-Key: 0a1b2c3d4e5f0a1b2c3d4e",
		"Authorization: Basic QWxhZGRpbjpvcGVuIHNlc2FtZQ==",
		// Keys in URLs.
		"https://mcp.example.invalid/mcp/sk-ak-00000000000000/sse",
		"https://example.invalid/mcp?api_key=00000000-0000-4000-8000-000000000000&profile=x",
		"https://example.invalid/?password=hunter2",
		"https://hooks.example.invalid/services/T000/B000/XXXX",
		"https://example.invalid/api/webhooks/123/abc",
		// Other shapes.
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJlMDA",
		"QWxhZGRpbjpvcGVu/IHNlc2Ft+ZQ00==",
		"0a1b2c3d4e5f0a1b2c3d4e",
		"token:ghp_" + strings.Repeat("0", 36),
		"/home/u/keys/sk-test" + strings.Repeat("0", 16) + ".txt",
		// A base64 key can start with '/'.
		"/K7MDENGbPxRfiCYEXAMPLEKEYwJalrXUtnFEMIab",
		"/abc+def/ghiJKL012mnoPQR345stu=",
		pemSample,
		"Password = hunter2",
		"k3j4h5g6f7d8s9a0q1w2e3r4",
	}
	for _, v := range cases {
		if !LooksLikeSecret(v) {
			t.Errorf("LooksLikeSecret(%q) = false, want true", v)
		}
	}
}

func TestOrdinaryValuesAreNotSecret(t *testing.T) {
	cases := []string{
		"0",
		"mcp",
		"@playwright/mcp",
		"--cdp-endpoint",
		"--port",
		"9222",
		"http://127.0.0.1:9222",
		"~/.local/bin/cua-driver",
		"/home/u/.config/x",
		"https://example.invalid/mcp",
		"https://example.invalid/mcp?profile=work&verbose=1",
		"skills",
		"CUA_TELEMETRY_ENABLED",
		"development",
		"sk-",
		"Desktop automation",
		"Playwright over CDP: the machine's own browser",
		"node_modules/.bin/server.js",
		"/usr/local/lib/node_modules/server/index.js",
		"/opt/homebrew/bin/server",
		"verbose-logging-enabled",
		"playwright-mcp-server-v2",
		"/home/u/worlds/desktop-w0-2942060-1795924099423/bin/docs-mcp",
		"~/cache/0a1b2c3d4e5f0a1b2c3d4e5f0a1b2c3d4e5f0a1b/x",
	}
	for _, v := range cases {
		if LooksLikeSecret(v) {
			t.Errorf("LooksLikeSecret(%q) = true, want false", v)
		}
	}
}

func TestMaskedArgsKeepShape(t *testing.T) {
	cases := []struct {
		name  string
		input []string
		want  []string
	}{
		{
			name: "long_and_short_flags",
			input: []string{
				"mcp", "--api-key", "abc", "--token=xyz", "--token=", "--port", "80", "-k", "abc",
			},
			want: []string{
				"mcp", "--api-key", Hidden, "--token=" + Hidden, "--token=", "--port", "80", "-k", Hidden,
			},
		},
		{
			name:  "attached_and_user_creds",
			input: []string{"-kabc123", "--user=admin:pw", "--token="},
			want:  []string{"-k" + Hidden, "--user=" + Hidden, "--token="},
		},
	}
	for _, tc := range cases {
		got := MaskArgs(tc.input)
		if !slices.Equal(got, tc.want) {
			t.Errorf("case %s: MaskArgs(%v) = %v, want %v", tc.name, tc.input, got, tc.want)
		}
	}
}

func TestRealServersPass(t *testing.T) {
	cases := []struct {
		command string
		args    []string
	}{
		{"npx", []string{"-y", "@modelcontextprotocol/server-filesystem", "~/Documents"}},
		{"uvx", []string{"mcp-server-git", "--repository", "~/code/x"}},
		{
			"docker",
			[]string{
				"run", "-i", "--rm", "-e", "GITHUB_PERSONAL_ACCESS_TOKEN",
				"ghcr.io/x/y@sha256:0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f9",
			},
		},
		{"npx", []string{"@playwright/mcp@latest", "--cdp-endpoint", "http://127.0.0.1:9222"}},
		{"node", []string{"/usr/lib/x/server.js"}},
		{"npx", []string{"-p", "@modelcontextprotocol/server-everything", "mcp-server-everything"}},
		{"uvx", []string{"-p", "3.12", "mcp-server-x"}},
		{"docker", []string{"run", "-i", "--rm", "-p", "8080:8080", "img"}},
		{"x", []string{"--keyboard-layout", "us"}},
		{"x", []string{"--auth", "none"}},
		{"x", []string{"--session", "default"}},
		{"x", []string{"--design", "y"}},
		{"x", []string{"--cookies-from-browser", "chrome"}},
		{"npx", []string{"x", "--oauth-callback-port", "3334"}},
		{"npx", []string{"x", "--workspace", "0f8fad5b-d9cb-469f-a165-70867728950e"}},
		{
			"uvx",
			[]string{"--from", "git+https://github.com/org/repo@0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d", "srv"},
		},
		{"x", []string{"--passive"}},
		{"uvx", []string{"mcp-server-fetch", "--user-agent=MyAgent/1.0"}},
	}
	for _, tc := range cases {
		if InCommand(tc.command, tc.args) {
			t.Errorf("InCommand(%q, %v) = true, want false", tc.command, tc.args)
		}
	}
	envCases := []struct{ name, val string }{
		{"GIT_AUTHOR_NAME", "Mixtape Bot"},
		{"NODE_TLS_REJECT_UNAUTHORIZED", "0"},
		{"AWS_PROFILE", "default"},
		{"KUBECONFIG", "~/.kube/config"},
	}
	for _, tc := range envCases {
		if InEnv(tc.name, tc.val) {
			t.Errorf("InEnv(%q, %q) = true, want false", tc.name, tc.val)
		}
	}
}

func TestEnvByNameAndValue(t *testing.T) {
	envCases := []struct {
		name  string
		value string
		want  bool
	}{
		{"GITHUB_TOKEN", "abc", true},
		{"OPENAI_API_KEY", "x", true},
		{"DB_PW", "hunter2", true},
		{"MY_CREDS", "hunter2", true},
		{"HEADERS", "x", true},
		{"PLAIN", "ghp_" + strings.Repeat("0", 36), true},
		{"QWxhZGRpbjpvcGVuIHNlc2FtZQ", "", true},
		{"API_TOKEN", "0f8fad5b-d9cb-469f-a165-70867728950e", true},
		{"AWS_SECRET_ACCESS_KEY", "/K7MDENG/bPxRfiCY/EXAMPLEKEY/wJalrXUtnF", true},
		{"AWS_SECRET_ACCESS_KEY", "/K7MDENG/bPxRfiCYEXAMPLEKEYwJalrXUtnFEMIab", true},
		{"DB_PASSWORD", "/hunter2", true},
		{"DB_PASSWORD_FILE", "/run/secrets/db", false},
		{"API_KEY_FILE", "~/.config/key.pem", false},
		{"KEY_FILE", "/etc/ssl/private/server.pem", false},
		{"TOKEN_LIMIT", "", false},
		{"CUA_TELEMETRY_ENABLED", "0", false},
		{"LEVEL", "info", false},
	}
	for _, tc := range envCases {
		if got := InEnv(tc.name, tc.value); got != tc.want {
			t.Errorf("InEnv(%q, %q) = %v, want %v", tc.name, tc.value, got, tc.want)
		}
	}
	if LooksLikeSecret("0f8fad5b-d9cb-469f-a165-70867728950e") {
		t.Error("bare UUID should not look like secret")
	}
	nameCases := []struct {
		name string
		want bool
	}{
		{"QWxhZGRpbjpvcGVuIHNlcmFtZQ", true},
		{"CUA_TELEMETRY_ENABLED", false},
		{"Path", false},
	}
	for _, tc := range nameCases {
		if got := KeyLikeName(tc.name); got != tc.want {
			t.Errorf("KeyLikeName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFlagsAndTheirValues(t *testing.T) {
	flagged := [][]string{
		{"--api-key", "abc123"},
		{"--token=abc123"},
		{"-H", "Authorization: Bearer abc"},
		{"-H", "x-api-key: abc"},
		{"-k", "abc123"},
		{"-k=abc123"},
		{"-kabc123"},
		{"-p", "hunter2"},
		{"-pabc123"},
		{"-uadmin:hunter2"},
		{"--user=admin:hunter2"},
		{"--auth", "Zx8Qw3Lp"},
		{"--api-key", "ABCD1234EFGH5678IJKL90"},
		{"--license-key", "0f8fad5b-d9cb-469f-a165-70867728950e"},
		{"-H", "Authorization:   Bearer", "abc"},
		{"--key-file-contents", "abc"},
		{"--password", "48213977"},
		{"--password", "/hunter2"},
		{"-u", "admin:hunter2"},
		{"-H", "Authorization: Bearer", "abc"},
		{"Bearer", "abc"},
		{"--api-key", "/K7MDENGbPxRfiCYEXAMPLEKEYwJalrXUtnFEMIab"},
	}
	for _, a := range flagged {
		if !InArgs(a) {
			t.Errorf("InArgs(%v) = false, want true", a)
		}
	}
	clean := [][]string{
		{"--api-key-file", "~/k.pem"},
		{"mcp", "--cdp-endpoint", "http://127.0.0.1:9222"},
		{"--auth", "--verbose"},
		{"--port", "9222"},
		{"-p", "9222"},
		{"-p3000"},
		{"-u", "admin"},
		{"--key-file", "/etc/ssl/private/server.pem"},
		{"--stdio"},
	}
	for _, a := range clean {
		if InArgs(a) {
			t.Errorf("InArgs(%v) = true, want false", a)
		}
	}
	if !InCommand("mysql", []string{"-p", "hunter2"}) {
		t.Error("mysql -p hunter2 should be flagged")
	}
	if InCommand("/usr/bin/npx", []string{"-p", "hunter2"}) {
		t.Error("/usr/bin/npx -p hunter2 should not be flagged")
	}
}

func TestScriptSecretsFoundAndOrdinaryCodeNot(t *testing.T) {
	webhook := "URL = \"https://hooks.slack.com/" + "services" + "/T0000/B0000/XXXXXXXXXXXXXXXXXXXXXXXX\"\n"
	slack := "const token = '" + "xoxb" + "-123456789012-1234567890123-AbCdEfGhIjKlMnOpQrStUvWx';\n"
	pemScript := "KEY = '''-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEowIBAAKCAQEA/x+y\n-----END RSA " + "PRIVATE KEY-----'''\n"
	secrets := []string{
		"import os\nAPI_KEY = \"abc123def456\"\n",
		"PASSWORD = 'hunter2hunter2'\n",
		webhook,
		"aws_secret_access_key = \"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\"\n",
		"cfg = {\"api_key\":\"sk-" + "ant-api03-abcdefghijklmnopqrstuvwxyz0123456789\"}\n",
		"cfg = {\"token\": \"ghp_" + "abcdefghijklmnop1234567890\"}\n",
		"#!/bin/sh\nexport OPENAI_API_KEY=sk-proj-abc\n",
		"#!/bin/sh\ncurl https://user:s3cretpw@example.com/x\n",
		"\theaders['Authorization'] = 'Bearer abcdef'\n",
		slack,
		pemScript,
		"BOT = \"123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw\"\n",
		"#!/bin/sh\ncurl -s -H \"Authorization: Bearer ghp_" + "abcdefghijklmnop1234567890\" https://x\n",
		"aws_access_key_id: AKIAIOSFODNN7EXAMPLE\n",
		"github_pat = \"x9y8z7w6v5\"\n",
		"password = \"Pa$$w0rd!23\"\n",
		"db_pass = 'Summer2024$'\n",
		"#!/bin/sh\nDB_PASSWORD='Pa$word99'\n",
	}
	ordinary := []string{
		"#!/bin/sh\nDB_PASSWORD=\"$PREFIX-99\"\n",
		"import sys\nitems = sorted(sys.argv, key=len)\n",
		"resp = client.messages.create(model=m, max_tokens=1024)\n",
		"def login(user, password=None):\n    pass\n",
		"#!/bin/sh\ncurl --token=$TOKEN https://x\n",
		"SESSION = '550e8400-e29b-41d4-a716-446655440000'\n",
		"def handle_pre_tool_use_event_v2():\n    return check_dangerous_commands_v2\n",
		"EXPECTED = 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855'\n",
		"token = os.environ[\"API_TOKEN\"]\n",
		"const token = process.env.SLACK_TOKEN;\n",
		"password = getpass.getpass('Password: ')\n",
		"api_key = \"\"\n",
		"TOKEN_FIELD = \"access_token\"\n",
		"if token == \"expected-value\":\n    pass\n",
		"headers = {\"Authorization\": f\"Bearer {token}\"}\n",
		"curl -H \"Authorization: Bearer $GITHUB_TOKEN\" https://api.github.com\n",
		"git clone https://github.com/owner/repo\n",
		"print(f'{user}:{count}')\n",
		"author = \"Jane Doe 2024\"\n",
		"d[key] = \"x1y2z3w4\"\n",
		"    scoped=0; pat=\"(@[^/\\\"]+/)?$base\"\n",
		"PATTERN=\"(?i)^ab[0-9]{4}$\"\n",
		"token_re = \"^[A-Za-z0-9_]{20,}$\"\n",
	}
	assertScript(t, secrets, ordinary)
	if line, ok := FirstLine("import os\n\nAPI_KEY = \"abc123def456\"\n"); !ok || line != 3 {
		t.Errorf("FirstLine = (%d, %v), want (3, true)", line, ok)
	}
	pemInline := "x = 1\nKEY = \"-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEowIBAAKC\n\"\n"
	if line, ok := FirstLine(pemInline); !ok || line != 2 {
		t.Errorf("FirstLine(PEM) = (%d, %v), want (2, true)", line, ok)
	}
	if line, ok := FirstLine("print(1)\n"); ok {
		t.Errorf("FirstLine(clean) = (%d, true), want (0, false)", line)
	}
}

func TestNewerKeyPrefixesFoundAndLookalikesNot(t *testing.T) {
	rest := "Q7xK2mP9vR4tY8wZ3nB6cF1hJ5"
	age := "AGE-SECRET-KEY-1" + "QZ7X3KP9M2VR8TY4WN6CF1HJ5QZ7X3KP9M2VR8TY4WN6CF1HJ5QZ7XA"
	agePQ := "AGE-SECRET-KEY-PQ-1" + "QZ7X3KP9M2VR8TY4WN6CF1HJ5QZ7X3KP9M2VR8TY4WN6CF1HJ5QZ7XA"
	tailscale := "tskey-auth-kTEST1CNTRL-" + rest
	keys := []string{age, agePQ, tailscale}
	for _, prefix := range []string{
		"whsec_", "SG.", "gsk_", "xai-", "r8_", "pypi-AgE", "dop_v1_", "lin_api_", "ntn_",
		"sbp_", "shpat_",
	} {
		keys = append(keys, prefix+rest)
	}
	for _, key := range keys {
		if !InScript("#!/bin/sh\nexec tool --login " + key + "\n") {
			t.Errorf("missed in script: %s", key)
		}
		if line, ok := FirstLine("# Note\n\nThe key is " + key + " for now.\n"); !ok || line != 3 {
			t.Errorf("missed in note: %s -> (%d, %v)", key, line, ok)
		}
		if !LooksLikeSecret(key) {
			t.Errorf("missed as value: %s", key)
		}
	}
	identity := "# created: 2026-01-01T00:00:00Z\n# public key: age1xyz\n" + age + "\n"
	if line, ok := FirstLine(identity); !ok || line != 3 {
		t.Errorf("FirstLine(age identity) = (%d, %v), want (3, true)", line, ok)
	}
	pqIdentity := "# created: 2026-01-01T00:00:00Z\n# public key: age1pq1xyz\n" + agePQ + "\n"
	if line, ok := FirstLine(pqIdentity); !ok || line != 3 {
		t.Errorf("FirstLine(pq identity) = (%d, %v), want (3, true)", line, ok)
	}
	if !LooksLikeSecret(tailscale) {
		t.Error("tailscale key should look like secret")
	}
	for _, prose := range []string{
		"Publish with the pypi-release-workflow from the docs.\n",
		"Run tskey-rotation weekly.\n",
		"See the xai-integration-guide page.\n",
	} {
		if line, ok := FirstLine(prose); ok {
			t.Errorf("false positive on prose %q at line %d", prose, line)
		}
	}
}

func TestSystemPathsNotFlaggedAsSecrets(t *testing.T) {
	macTmp := "/var/folders/_v/mv538smd58d3jsq7vq9k4t100000gn/T/tmp.abc123/mcp"
	valCases := []struct {
		val  string
		want bool
	}{
		{macTmp, false},
		{"--root=" + macTmp, false},
		{"--bin=/nix/store/0123456789abcdefghij1234567890ab-pkg/bin/mcp", false},
		{"--root=" + macTmp + "/sk-1234567890abcdef1234", true},
		{"--root=a1b2c3d4e5f6g7h8i9j0k1l2m3n4", true},
	}
	for _, tc := range valCases {
		if got := LooksLikeSecret(tc.val); got != tc.want {
			t.Errorf("LooksLikeSecret(%q) = %v, want %v", tc.val, got, tc.want)
		}
	}
	envCases := []struct {
		val  string
		want bool
	}{
		{"--require " + macTmp + "/x.js", false},
		{"--require " + macTmp + "/x.js --flag=a1b2c3d4e5f6g7h8i9j0k1l2", true},
	}
	for _, tc := range envCases {
		if got := InEnv("NODE_OPTIONS", tc.val); got != tc.want {
			t.Errorf("InEnv(NODE_OPTIONS, %q) = %v, want %v", tc.val, got, tc.want)
		}
	}
}

func TestBearerProseAndEnvNamesVsRealTokens(t *testing.T) {
	assertScript(
		t,
		[]string{
			"Bearer sk-abcdef123456\n",
			"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl\n",
			"Bearer a1b2c3d4\n",
			"Bearer mySecret\n",
			"Bearer abc_def_ghi\n",
			"Bearer abc.def.ghi\n",
			"Bearer abcdefgh=\n",
			"Bearer superlongopaquevaluehere\n",
			"Authorization: Bearer secret123\n",
			"Authorization: Bearer abcdef\n",
			"curl -H \"Authorization: Bearer abcdef\" https://x.example\n",
			"curl -H \"Bearer abcdef\" https://x.example\n",
			"curl --header \"bearer abcdef\" https://x.example\n",
			"headers['Authorization'] = 'Bearer abcdef'\n",
			"const auth = \"Bearer abcdef\";\n",
		},
		[]string{
			"This endpoint uses a bearer token for auth.\n",
			"Supports bearer authentication and OAuth.\n",
			"Send the bearer header with each request.\n",
			"Never log bearer credentials.\n",
			"## Bearer Authentication\n",
			"The docs describe \"bearer authentication\" in detail.\n",
			"Enforces bearer authentication.\n",
			"ringbearer a1b2c3d4\n",
			"foo_bearer a1b2c3d4\n",
			"Bearer MIXTAPE_TOKEN\n",
			"Authorization: Bearer MIXTAPE_TOKEN\n",
			"Bearer API_KEY\n",
			"Authorization: Bearer API_KEY\n",
			"Authorization: Bearer YOUR_TOKEN\n",
			"Authorization: Bearer changeme\n",
			"Bearer placeholder-token\n",
			"Bearer xxxxxxxx\n",
			"curl -H \"Authorization: Bearer $MIXTAPE_TOKEN\" https://x.example\n",
			"curl -H \"Authorization: Bearer <token>\" https://x.example\n",
		},
	)
}

func TestYAMLInMarkdownProseVsRealYAMLSecrets(t *testing.T) {
	assertScript(
		t,
		[]string{
			"password: hunter2\n",
			"api_key: s3cr3tVal\n",
			"api_key: MySecretValue # prod\n",
			"api_key: s3cr3tVal # prod\n",
			"api_key: Password # prod\n",
			"api_key: my-secret-value # prod\n",
			"password: Password\n",
			"- API_KEY: s3cr3tVal for production\n",
			"- API_KEY: MySecretValue for production\n",
			"- API_KEY: \"Required\"\n",
			"API_KEY=Password for VNC\n",
			"password: verify-pass-123\n",
			"PASSWORD=\"journey-pass-2026\"\n",
		},
		[]string{
			"- CUA_VNC_PASSWORD: Password for VNC\n",
			"- API_KEY: Required to call the API\n",
			"API_KEY: Required to call the API\n",
			"  - DB_PASSWORD: Optional, defaults to local socket\n",
			"- AUTH_TOKEN: Automatically refreshed on startup\n",
		},
	)
}

func TestGitSHAsNotSecretsWhileRealTokensAndHexKeysAre(t *testing.T) {
	sha := "42747ffd1ee1b47b6d7ca676f8d47030a25246e7"
	apiSHA := "API_KEY = \"" + sha + "\"\n"
	var cleanRefs []string
	for _, name := range []string{
		"REF_TOKEN", "GIT_REV_KEY", "REVISION_SECRET", "HEAD_TOKEN",
		"TREE_KEY", "BLOB_SECRET", "OID_TOKEN",
	} {
		cleanRefs = append(cleanRefs, name+" = \""+sha+"\"\n")
	}
	cleanRefs = append(
		cleanRefs,
		"20261209:"+sha+"\n",
		"1700000000:a1b2c3d4e5f67890a1b2c3d4e5f67890a1b2c3d4\n",
	)
	assertScript(
		t,
		[]string{
			"BOT = \"123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw\"\n",
			"BOT = \"123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw12345\"\n",
			apiSHA,
		},
		cleanRefs,
	)
	valCases := []struct {
		val  string
		want bool
	}{
		{"sha1:" + sha, false},
		{"git:" + sha, false},
		{"commit:" + sha, false},
		{"SHA1:" + sha, false},
		{sha, true},
		{"git:sk-" + "ant-api03-abcdefGHIJKL0123456789-xyz", true},
		{"commit:ghp_" + strings.Repeat("0", 36), true},
	}
	for _, tc := range valCases {
		if got := LooksLikeSecret(tc.val); got != tc.want {
			t.Errorf("LooksLikeSecret(%q) = %v, want %v", tc.val, got, tc.want)
		}
	}
}

func TestIsNameAndMaskSecrets(t *testing.T) {
	for _, name := range []string{"API_KEY", "x-api-key", "--auth-token", "Authorization", "DB_PW"} {
		if !IsName(name) {
			t.Errorf("IsName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"--keyboard-layout", "NODE_TLS_REJECT_UNAUTHORIZED"} {
		if IsName(name) {
			t.Errorf("IsName(%q) = true, want false", name)
		}
	}
	got := MaskSecrets("API_KEY=abc Bearer mytoken a1b2c3d4e5f6g7h8i9j0k1l2 /usr/local/bin/server12345678")
	want := "API_KEY=" + Hidden + " Bearer " + Hidden + " " + Hidden + " /usr/local/bin/server12345678"
	if got != want {
		t.Errorf("MaskSecrets = %q, want %q", got, want)
	}
}

func TestFirstHeaderFlagEndMatchesFieldsPrefix(t *testing.T) {
	naiveHasHeaderFlag := func(prefixRaw string) bool {
		for _, tok := range strings.Fields(prefixRaw) {
			if tok == "-H" ||
				strings.HasPrefix(tok, `-H"`) ||
				strings.HasPrefix(tok, `-H'`) ||
				equalASCIIFold(tok, "--header") ||
				(len(tok) >= 9 && equalASCIIFold(tok[:9], "--header=")) {
				return true
			}
		}
		return false
	}

	cases := []string{
		`-H"Bearer abcdef"`,
		`-H'Bearer abcdef'`,
		`--header=Bearer abcdef`,
		`--HEADER=Bearer abcdef`,
		`-H Bearer abcdef`,
		`--header Bearer abcdef`,
		`--Header Bearer abcdef`,
		`curl -H"Authorization: Bearer abcdef"`,
		`curl -H 'Bearer abcdef'`,
		`-H-Bearer abcdef`,
		`-H:Bearer abcdef`,
		`--header-Bearer abcdef`,
		`--header"Bearer abcdef"`,
		`Bearer abcdef -H`,
		`Bearer abcdef --header`,
		`Bearer aaaaaa -H Bearer bbbbbb`,
		`Bearer aaaaaa -H"Bearer bbbbbb"`,
		`-H-foo -H Bearer abcdef`,
		"\u3000-H\u3000Bearer abcdef",
		"\u00A0--header=Bearer abcdef",
		"authorization:bearer abcdef",
		"Authorization: Bearer abcdef",
		"Bearer abcdef Authorization:",
	}
	const bearerNeedle = "bearer "
	for _, line := range cases {
		lower := asciiLower(line)
		authIdx := strings.Index(lower, "authorization:")
		headerIdx := firstHeaderFlagEnd(line)
		for off := 0; off <= len(lower)-len(bearerNeedle); {
			idx := strings.Index(lower[off:], bearerNeedle)
			if idx < 0 {
				break
			}
			pos := off + idx
			off = pos + len(bearerNeedle)
			if pos > 0 && (isASCIIAlnum(line[pos-1]) || line[pos-1] == '_') {
				continue
			}
			gotHeader := headerIdx >= 0 && headerIdx <= pos
			wantHeader := naiveHasHeaderFlag(line[:pos])
			if gotHeader != wantHeader {
				t.Errorf("line %q pos %d: headerFlag=%v (headerIdx=%d), want %v", line, pos, gotHeader, headerIdx, wantHeader)
			}
			gotAuth := authIdx >= 0 && authIdx+len("authorization:") <= pos
			wantAuth := strings.Contains(lower[:pos], "authorization:")
			if gotAuth != wantAuth {
				t.Errorf("line %q pos %d: authPrefix=%v (authIdx=%d), want %v", line, pos, gotAuth, authIdx, wantAuth)
			}
		}
	}
}

func TestForEachLogicalLineWhitespaceContinuationsMatchOracle(t *testing.T) {
	cases := []string{
		"(\"a\"\n\"b\"\n\"c\"\n",
		"(\"   \"\n\"\n\"\n\"x\"\n",
		"(\"\u3000\u00A0   \"\"\n\"\n\"\n\"\"\n\"\n\"\n\"end\"\n",
		"(\"a\"   \n\"b\"   \n\"c\")\n\"d\"\n",
		"(\"a\"\n\"   \n\"b\"\n",
		"(\"a\"\n\"b)\"\n\"c\"\n",
		"('a'\n'b'\n\"c\"\n",
	}
	for _, text := range cases {
		var fast []logicalLine
		forEachLogicalLine(text, func(n int, line string) {
			fast = append(fast, logicalLine{num: n, line: line})
		})
		var rawLines []string
		rest := text
		for {
			l, rem, ok := nextLine(rest)
			if !ok {
				break
			}
			rawLines = append(rawLines, l)
			rest = rem
		}
		want := oracleLogicalLines(rawLines)
		if !slices.Equal(fast, want) {
			t.Errorf("logical lines mismatch for %q:\n  fast: %+v\n  want: %+v", text, fast, want)
		}
	}
}

var sinkSecretLines []int

func TestMegabyteWorstCaseSecretInputsAreLinear(t *testing.T) {
	const maxBytes = 1024 * 1024
	cases := []struct {
		name      string
		build     func(scale int) string
		runOracle bool
	}{
		{
			name: "continuation_250k_lines",
			build: func(scale int) string {
				return "(\"a\"\n" + strings.Repeat("\"a\"\n", 250_000/scale)
			},
			runOracle: true,
		},
		{
			name: "continuation_whitespace_pop",
			build: func(scale int) string {
				return "(\"" + strings.Repeat(" ", 400_000/scale) + "\"\n" + strings.Repeat("\"\n", 100_000/scale)
			},
		},
		{
			name: "bearer_70k_repeats",
			build: func(scale int) string {
				return strings.Repeat("bearer aaaaaa ", 70_000/scale)
			},
		},
		{
			name: "scheme_100k_repeats",
			build: func(scale int) string {
				return "hook " + strings.Repeat("a://", 100_000/scale)
			},
		},
		{
			name: "webhook_100k_segments",
			build: func(scale int) string {
				return "https://" + strings.Repeat("webhook/", 100_000/scale)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			large := tc.build(1)
			small := tc.build(8)
			if len(large) > maxBytes {
				t.Fatalf("input %s is %d bytes, exceeds 1 MiB", tc.name, len(large))
			}

			// Warm up once.
			sinkSecretLines = Lines(small)

			bestRatio := math.Inf(1)
			var bestLarge, bestSmall time.Duration
			for iter := range 5 {
				var smallDur, largeDur time.Duration
				if iter%2 == 0 {
					s0 := time.Now()
					for range 4 {
						sinkSecretLines = Lines(small)
					}
					smallDur = time.Since(s0) / 4
					l0 := time.Now()
					sinkSecretLines = Lines(large)
					largeDur = time.Since(l0)
				} else {
					l0 := time.Now()
					sinkSecretLines = Lines(large)
					largeDur = time.Since(l0)
					s0 := time.Now()
					for range 4 {
						sinkSecretLines = Lines(small)
					}
					smallDur = time.Since(s0) / 4
				}
				ratio := largeDur.Seconds() / max(smallDur.Seconds(), 1e-6)
				if ratio < bestRatio {
					bestRatio = ratio
					bestLarge = largeDur
					bestSmall = smallDur
				}
				if ratio < 24.0 {
					break
				}
			}
			if len(sinkSecretLines) != 0 {
				t.Errorf("%s: expected 0 secret lines, got %v", tc.name, sinkSecretLines)
			}
			if bestRatio >= 24.0 {
				t.Errorf("%s grows faster than linearly: large=%v small=%v ratio=%.2fx (limit 24.0x)",
					tc.name, bestLarge, bestSmall, bestRatio)
			}
			if bestLarge > 2*time.Second {
				t.Errorf("%s took too long on <=1 MiB input: %v (limit 2s)", tc.name, bestLarge)
			}
			t.Logf("%s: len=%dB large=%v small=%v ratio=%.2fx", tc.name, len(large), bestLarge, bestSmall, bestRatio)

			if tc.runOracle {
				o0 := time.Now()
				oracleGot := OracleLines(large)
				oracleDur := time.Since(o0)
				if !slices.Equal(oracleGot, sinkSecretLines) {
					t.Errorf("%s: OracleLines=%v != Lines=%v", tc.name, oracleGot, sinkSecretLines)
				}
				if oracleDur > 2*time.Second {
					t.Errorf("%s: OracleLines took too long: %v (limit 2s)", tc.name, oracleDur)
				}
				t.Logf("%s (oracle): len=%dB elapsed=%v", tc.name, len(large), oracleDur)
			}
		})
	}
}
