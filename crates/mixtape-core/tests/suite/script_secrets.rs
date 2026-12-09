//! The script secret detector against a corpus of real shapes (decision "A hook brought into
//! Mixtape carries its script"): every secret is found, and no ordinary script is taken for
//! one. Provider-shaped samples hold a `⟨⟩` that is taken out before use, so no
//! token-shaped literal sits in the source.

use mixtape_core::catalog::secret::{secret_in_script, secret_line};

fn un(s: &str) -> String {
    s.replace("⟨⟩", "")
}

const SECRETS: &[(&str, &str)] = &[
    // Python
    ("py-assign", "API_KEY = \"abc123def456\"\n"),
    ("py-dollar-pw", "password = \"Pa$$w0rd!23\"\n"),
    ("py-dollar-end", "db_pass = 'Summer2024$'\n"),
    ("py-dollar-start", "password = \"$ecretPass99\"\n"),
    ("py-annotated", "password: str = \"hunter2hunter2\"\n"),
    (
        "py-kwarg-prefixed",
        "client = OpenAI(api_key=\"sk-proj-abcdefghij1234567890\")\n",
    ),
    (
        "py-kwarg-plain",
        "client = Client(api_key=\"a1b2c3d4e5f6g7h8\")\n",
    ),
    (
        "py-getenv-default",
        "password = os.getenv(\"PW\", \"fallbackPass123\")\n",
    ),
    (
        "py-environ-get-default",
        "token = os.environ.get('TOKEN', 'f4llb4ck-t0k3n')\n",
    ),
    (
        "py-auth-tuple",
        "requests.get(url, auth=(\"admin\", \"s3cr3tP4ss!\"))\n",
    ),
    (
        "py-header-dict",
        "headers = {\"X-Api-Key\": \"a1b2c3d4e5f6g7h8\"}\n",
    ),
    (
        "py-concat-split-ghp",
        "token = \"gh⟨⟩p_\" + \"abcdefghijklmnop1234567890\"\n",
    ),
    (
        "py-concat-split-sk",
        "API_KEY = \"sk-ant-\" + \"api03-abcdefghijklmnop0123456789\"\n",
    ),
    (
        "py-implicit-concat",
        "API_KEY = (\"abc\"\n    \"123def456ghi\")\n",
    ),
    (
        "py-b64-named",
        "SECRET = \"dGhpcyBpcyBhIHNlY3JldCBrZXkgdmFsdWU=\"\n",
    ),
    (
        "py-django-secret",
        "SECRET_KEY = 'django-insecure-+3x@j!k9q$w2z'\n",
    ),
    (
        "py-db-url",
        "DATABASE_URL = \"postgres://admin:Sup3rS3cret@db.example.com:5432/app\"\n",
    ),
    (
        "py-google-key",
        "maps = \"AI⟨⟩zaSyD-1234567890abcdefghijklmnopqrs\"\n",
    ),
    (
        "py-stripe",
        "stripe.api_key = \"sk_li⟨⟩ve_51Habcdefghijklmnop\"\n",
    ),
    (
        "py-jwt-unnamed",
        "jwt = \"ey⟨⟩JhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.ey⟨⟩JzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c\"\n",
    ),
    (
        "py-hex-named",
        "WEBHOOK_SECRET = \"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08\"\n",
    ),
    (
        "py-fstring-literal",
        "headers = {\"Authorization\": f\"Bearer a1b2c3d4e5f6g7h8\"}\n",
    ),
    // JS / TS
    ("js-camel", "const apiKey = \"a1b2c3d4e5f6\";\n"),
    (
        "js-object",
        "const config = { password: \"Pa$$w0rd!23\" };\n",
    ),
    (
        "js-bearer-jwt",
        "fetch(u, { headers: { Authorization: \"Bearer ey⟨⟩JhbGciOiJIUzI1NiJ9.ey⟨⟩JzdWIiOiIxMjM0In0.abc\" } });\n",
    ),
    (
        "js-template-prefixed",
        "const token = `gh⟨⟩p_abcdefghijklmnop1234567890`;\n",
    ),
    ("js-env-assign", "process.env.API_KEY = \"a1b2c3d4e5f6\";\n"),
    (
        "js-env-fallback",
        "const token = process.env.TOKEN || \"fallback-tok-123456\";\n",
    ),
    ("ts-typed", "const secret: string = \"s3cr3tValue99\";\n"),
    // Shell
    (
        "sh-export",
        "#!/bin/bash\nexport GITHUB_TOKEN=gh⟨⟩p_abcdefghijklmnop1234567890\n",
    ),
    ("sh-dq", "#!/bin/bash\nTOKEN=\"abc123def456ghi\"\n"),
    (
        "sh-pgpassword",
        "#!/bin/sh\nPGPASSWORD=Pa55word99 psql -h db\n",
    ),
    (
        "sh-curl-u",
        "#!/bin/sh\ncurl -u admin:Pa55word99 https://x.example\n",
    ),
    (
        "sh-curl-header",
        "#!/bin/sh\ncurl -H \"X-Api-Key: a1b2c3d4e5f6g7\" https://x.example\n",
    ),
    (
        "sh-curl-auth-token",
        "#!/bin/sh\ncurl -H \"Authorization: token a1b2c3d4e5f6a1b2c3d4\" https://x\n",
    ),
    (
        "sh-escaped-dollar",
        "#!/bin/sh\nDB_PASSWORD=\"Pa\\$\\$w0rd99\"\n",
    ),
    ("sh-sq-dollar-start", "#!/bin/sh\nPASSWORD='$ecret99x'\n"),
    (
        "sh-dq-dollar-end",
        "#!/bin/sh\nDB_PASSWORD=\"Summer2024$\"\n",
    ),
    ("sh-mysql-p", "#!/bin/sh\nmysql -uroot -pS3cretPass99 app\n"),
    (
        "sh-sshpass",
        "#!/bin/sh\nsshpass -p 'Pa55word99' ssh host\n",
    ),
    (
        "sh-heredoc-yaml",
        "#!/bin/sh\ncat > /tmp/c.yml <<EOF\napi_key: a1b2c3d4e5f6g7h8\nEOF\n",
    ),
    // TOML / JSON / YAML / .env as they sit in a script or a carried file
    ("toml-assign", "api_key = \"a1b2c3d4e5f6\"\n"),
    ("toml-table", "[auth]\ntoken = \"a1b2c3d4e5f6g7h8\"\n"),
    (
        "json-client-secret",
        "{\"client_secret\": \"GOC⟨⟩SPX-abcdefghijklmnop1234\"}\n",
    ),
    ("json-nospace", "{\"password\":\"hunter2hunter2\"}\n"),
    ("yaml-quoted", "password: \"hunter2hunter2\"\n"),
    ("yaml-unquoted", "api_key: a1b2c3d4e5f6g7h8\n"),
    ("yaml-unquoted-pw", "password: hunter2hunter2\n"),
    ("env-plain", "API_KEY=a1b2c3d4e5f6\n"),
    (
        "env-export-stripe",
        "export STRIPE_KEY=sk_li⟨⟩ve_51Habcdefghijklmnop\n",
    ),
    // Private keys
    (
        "pem-rsa",
        "KEY = '''-----BE⟨⟩GIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----'''\n",
    ),
    (
        "pem-pkcs8",
        "-----BE⟨⟩GIN PRIVATE KEY-----\nMIIEvQIBADANBg\n-----END PRIVATE KEY-----\n",
    ),
    (
        "pem-openssh",
        "k = \"-----BE⟨⟩GIN OPENSSH PRIVATE KEY-----\\nb3BlbnNzaC1rZXktdjE\\n\"\n",
    ),
    (
        "pem-encrypted",
        "-----BE⟨⟩GIN ENCRYPTED PRIVATE KEY-----\nMIIFHz\n-----END ENCRYPTED PRIVATE KEY-----\n",
    ),
    (
        "pgp-private",
        "-----BE⟨⟩GIN PGP PRIVATE KEY BLOCK-----\nlQOYBF\n-----END PGP PRIVATE KEY BLOCK-----\n",
    ),
    // Others
    (
        "slack-webhook",
        "URL = \"https://hooks.sl⟨⟩ack.com/services/T0000/B0000/XXXXXXXXXXXXXXXXXXXXXXXX\"\n",
    ),
    (
        "telegram",
        "BOT = \"123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw\"\n",
    ),
    (
        "discord-webhook",
        "URL = \"https://discord.com/api/web⟨⟩hooks/123456789012345678/abcdefghijklmnopqrstuvwxyzABCDEFGHIJ\"\n",
    ),
    // Hex and UUID keys under key names, in a script and as a shell export.
    (
        "hex-twilio",
        "TWILIO_AUTH_TOKEN = \"0123456789abcdef0123456789abcdef\"\n",
    ),
    (
        "hex-dd",
        "#!/bin/sh\nexport DD_API_KEY=fedcba9876543210fedcba9876543210\n",
    ),
    (
        "uuid-heroku",
        "HEROKU_API_KEY = \"550e8400-e29b-41d4-a716-446655440000\"\n",
    ),
    (
        "uuid-heroku-sh",
        "#!/bin/sh\nexport HEROKU_API_KEY=550e8400-e29b-41d4-a716-446655440000\n",
    ),
    (
        "hex-gh-token",
        "GITHUB_TOKEN = \"da39a3ee5e6b4b0d3255bfef95601890afd80709\"\n",
    ),
    ("pw-dollar-sh", "#!/bin/sh\nDB_PASSWORD='Pa$word99'\n"),
    ("github-pat-name", "github_pat = \"x9y8z7w6v5\"\n"),
    (
        "webhook-generic",
        "NOTIFY = \"https://example.com/webhook/a1b2c3d4e5f6\"\n",
    ),
    // From real scripts: a literal on a flag and in a container's environment.
    (
        "flag-client-secret",
        "#!/bin/sh\nexec app --oauth2-client-id=web --oauth2-client-secret=Xy7kP2qR9sT4vW1z \\\n",
    ),
    (
        "docker-env-pw",
        "#!/bin/sh\ndocker run -d -e POSTGRES_PASSWORD=s3cretPw42 -p 5432:5432 postgres:16\n",
    ),
    (
        "pem-key-body",
        "-----BE⟨⟩GIN EC PRIVATE KEY-----\nMHcCAQEEIBkg\n-----END EC PRIVATE KEY-----\n",
    ),
    // Through a URL, a subscript, a method call, a string prefix or a shell default.
    (
        "tg-url-bot",
        "#!/bin/sh\ncurl -s \"https://api.telegram.org/bot7012345678:AAHk3jQx9vLmN2pRtY8wZcB4dF6gH1sKqWe/sendMessage\" -d chat_id=42 -d text=done\n",
    ),
    (
        "tg-url-py",
        "URL = \"https://api.telegram.org/bot7012345678:AAHk3jQx9vLmN2pRtY8wZcB4dF6gH1sKqWe/sendMessage\"\n",
    ),
    (
        "py-environ-set",
        "os.environ[\"OPENROUTER_API_KEY\"] = \"a1b2c3d4e5f6g7h8i9j0k1l2\"\n",
    ),
    (
        "py-headers-subscript",
        "headers[\"X-Api-Key\"] = \"a1b2c3d4e5f6g7h8\"\n",
    ),
    (
        "js-env-subscript",
        "process.env['ANTHROPIC_API_KEY'] = 'a1b2c3d4e5f6g7h8';\n",
    ),
    (
        "js-axios-header",
        "axios.defaults.headers.common['X-API-Key'] = 'a1b2c3d4e5f6g7h8';\n",
    ),
    ("py-encode", "SECRET = \"Xk9mQ2vL7pR4tY8w\".encode()\n"),
    ("py-strip", "api_key = \"a1b2c3d4e5f6g7h8\".strip()\n"),
    (
        "py-bytes-secret",
        "WEBHOOK_SECRET = b\"9f86d081884c7d659a2feaa0c55ad015\"\n",
    ),
    ("py-raw-pw", "PASSWORD = r\"Tr0ub4dor&3x\"\n"),
    (
        "sh-default-expansion",
        "#!/bin/sh\nPUSHOVER_TOKEN=\"${PUSHOVER_TOKEN:-azGDORePK8gMaC0QOYAMyEEuzJnyUi}\"\n",
    ),
    (
        "sh-default-pw",
        "#!/bin/bash\nDB_PASSWORD=${DB_PASSWORD:-Tr0ub4dor99}\n",
    ),
    (
        "sh-default-assign",
        "#!/bin/sh\n: \"${API_KEY:=a1b2c3d4e5f6g7h8i9j0}\"\n",
    ),
    ("py-real-words-key", "api_key = \"real-secret-key\"\n"),
    ("py-encode-token", "token = \"abc123def456\".encode()\n"),
    (
        "py-environ-set-spaced",
        "os.environ[ \"OPENROUTER_API_KEY\" ] = \"a1b2c3d4e5f6g7h8i9j0k1l2\"\n",
    ),
    (
        "py-environ-set-space-before-bracket",
        "os.environ[\"X_API_KEY\" ] = \"a1b2c3d4e5f6g7h8i9j0k1l2\"\n",
    ),
];

const ORDINARY: &[(&str, &str)] = &[
    // regexes
    ("re-pat-real", "    scoped=0; pat=\"(@[^/\\\"]+/)?$base\"\n"),
    ("re-pat-sh", "#!/bin/sh\npat='(@[^/\"]+/)?'\"$base\"\n"),
    (
        "re-token-raw",
        "TOKEN_RE = re.compile(r\"^gh[pousr]_[A-Za-z0-9]{36}$\")\n",
    ),
    (
        "re-token-plain",
        "token_re = \"gh[pousr]_[A-Za-z0-9]{36}\"\n",
    ),
    (
        "re-password-class",
        "password_regex = \"[A-Za-z0-9!@#$%^&*]{12,}\"\n",
    ),
    (
        "re-secret-js",
        "const secretPattern = /sk-[A-Za-z0-9]{20,}/;\n",
    ),
    (
        "re-key-grep",
        "#!/bin/sh\ngrep -E 'API_KEY=[A-Za-z0-9]+' \"$f\"\n",
    ),
    // f-strings, templates
    ("fstr", "token = f\"{prefix}-{suffix}\"\n"),
    (
        "fstr-bearer",
        "headers = {\"Authorization\": f\"Bearer {token}\"}\n",
    ),
    ("js-template", "const token = `${a}${b}`;\n"),
    ("jinja", "\"token\": \"{{ token }}\"\n"),
    ("bearer-concat", "h = \"Bearer \" + token\n"),
    // fixtures and placeholders
    ("fixture-short", "password = \"test\"\n"),
    ("fixture-dummy", "api_key = \"dummy\"\n"),
    ("placeholder-lower", "api_key = \"your-api-key-here\"\n"),
    ("placeholder-upper", "API_KEY = \"YOUR_API_KEY\"\n"),
    ("placeholder-angle", "API_KEY = \"<your key>\"\n"),
    ("placeholder-replace", "TOKEN = \"REPLACE_ME\"\n"),
    // references
    ("environ-index", "token = os.environ[\"API_TOKEN\"]\n"),
    (
        "environ-get",
        "token = os.environ.get(\"API_TOKEN\", \"\")\n",
    ),
    ("getenv", "password = os.getenv('PW')\n"),
    ("process-env", "const token = process.env.SLACK_TOKEN;\n"),
    (
        "process-env-destructure",
        "const { API_KEY } = process.env;\n",
    ),
    ("sh-brace", "#!/bin/sh\nTOKEN=\"${GITHUB_TOKEN:-}\"\n"),
    ("sh-cmd", "#!/bin/sh\nTOKEN=$(gh auth token)\n"),
    (
        "sh-cmd-dq",
        "#!/bin/sh\nTOKEN=\"$(security find-generic-password -w)\"\n",
    ),
    ("sh-positional", "#!/bin/sh\ntoken=\"$1\"\n"),
    ("sh-positional-inside", "#!/bin/sh\nTOKEN=\"tok-$1-x\"\n"),
    ("sh-name-inside", "#!/bin/sh\nTOKEN=\"gh-$GITHUB_TOKEN\"\n"),
    ("sh-name-inside-noshebang", "TOKEN=\"gh-$GITHUB_TOKEN\"\n"),
    (
        "sh-envbash",
        "#!/usr/bin/env bash\nAUTH_TOKEN=\"x-$SUFFIX\"\n",
    ),
    (
        "sh-bearer-var",
        "curl -H \"Authorization: Bearer $GITHUB_TOKEN\" https://api.github.com\n",
    ),
    (
        "sh-token-flag",
        "#!/bin/sh\ncurl --token=$TOKEN https://x\n",
    ),
    // hashes, uuids, numbers, identifiers
    (
        "sha256",
        "EXPECTED = 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855'\n",
    ),
    (
        "sha1-token-named",
        "token_sha = \"da39a3ee5e6b4b0d3255bfef95601890afd80709\"\n",
    ),
    (
        "sha-prefixed",
        "token_hash = \"sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\"\n",
    ),
    (
        "uuid",
        "session_token = \"550e8400-e29b-41d4-a716-446655440000\"\n",
    ),
    (
        "uuid-upper",
        "SESSION_TOKEN = \"550E8400-E29B-41D4-A716-446655440000\"\n",
    ),
    (
        "max-tokens",
        "resp = client.messages.create(model=m, max_tokens=1024)\n",
    ),
    ("tokens-num", "TOKENS=1024\n"),
    ("sorted-key", "items = sorted(xs, key=len)\n"),
    ("kwarg-none", "def login(user, password=None):\n    pass\n"),
    (
        "long-ident",
        "def handle_pre_tool_use_event_v2():\n    return check_dangerous_commands_v2\n",
    ),
    (
        "env-var-name-upper",
        "API_KEY_VAR = \"ANTHROPIC_API_KEY\"\n",
    ),
    ("env-var-name-token", "TOKEN_ENV = \"GITHUB_TOKEN\"\n"),
    ("field-name-lower", "TOKEN_FIELD = \"access_token\"\n"),
    ("key-path", "KEY_PATH = \"~/.ssh/id_ed25519\"\n"),
    ("token-file", "TOKEN_FILE = \"/home/u/.config/app/token\"\n"),
    (
        "creds-path",
        "CREDENTIALS_PATH = os.path.expanduser(\"~/.aws/credentials\")\n",
    ),
    (
        "creds-path-literal",
        "credentials_path = \"~/.config/gcloud/credentials.db\"\n",
    ),
    (
        "token-url",
        "TOKEN_URL = \"https://oauth2.googleapis.com/token\"\n",
    ),
    ("secret-name-arn", "secret_name = \"prod/db/password\"\n"),
    ("cache-key", "cache_key = \"user:1234:profile\"\n"),
    (
        "password-prompt",
        "password = getpass.getpass('Password: ')\n",
    ),
    ("hotkey", "hotkey = \"ctrl+shift+k\"\n"),
    ("dict-key-lookup", "d[key] = \"x1y2z3w4\"\n"),
    ("token-eq", "if token == \"expected-value\":\n    pass\n"),
    ("git-url", "git clone https://github.com/owner/repo\n"),
    ("ssh-url", "git clone ssh://git@github.com:22/owner/repo\n"),
    ("ipv6-url", "u = \"http://[::1]:8080/\"\n"),
    // prose that mentions credentials
    (
        "comment-bearer",
        "# Send the Bearer header with each call\n",
    ),
    (
        "docstring-bearer",
        "\"\"\"Adds a Bearer token to the request.\"\"\"\n",
    ),
    (
        "comment-url-example",
        "# e.g. postgres://user:password@localhost/db\n",
    ),
    ("json-schema", "\"password\": {\"type\": \"string\"}\n"),
    ("key-prefix-word", "cache_name = \"key-value-cache-v2\"\n"),
    ("asia-ident", "REGION = ASIA_PACIFIC_REGION_2\n"),
    ("hf-ident", "path = hf_hub_download_v2(repo)\n"),
    ("npm-env", "#!/bin/sh\necho \"$npm_config_cache_v12345\"\n"),
    (
        "hook-json-read",
        "import sys, json\nd = json.load(sys.stdin)\nif 'rm' in d.get('command', ''):\n    sys.exit(2)\n",
    ),
    (
        "tool-input-key",
        "cmd = data[\"tool_input\"][\"command\"]\nkey = cmd.split()[0]\n",
    ),
    ("placeholder-changeme", "PASSWORD = \"changeme\"\n"),
    ("placeholder-xxx", "API_KEY = \"xxxxxxxxxxxx\"\n"),
    ("placeholder-your-token", "TOKEN = \"your_token_here\"\n"),
    (
        "comment-key",
        "# API_KEY = \"set this in your environment\"\n",
    ),
    (
        "prose-password",
        "print(\"Your password must be 12 characters\")\n",
    ),
    (
        "sha256-digest",
        "IMAGE = \"ghcr.io/x/y@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\"\n",
    ),
    (
        "prefix-in-ident",
        "result = parse_sk_live_mode_v2(config_value_12345)\n",
    ),
    (
        "session-id-uuid",
        "SESSION_ID = \"550e8400-e29b-41d4-a716-446655440000\"\n",
    ),
    (
        "checksum-hex",
        "TOKEN_CHECKSUM = \"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08\"\n",
    ),
    (
        "owner-pat-line",
        "    scoped=0; pat=\"(@[^/\\\"]+/)?$base\"\n",
    ),
    // From real scripts that are not secrets.
    (
        "bearer-plus-var",
        "        \"Authorization\": \"Bearer \" + access_token,\n",
    ),
    (
        "bearer-plus-key",
        "        headers={\"Authorization\": \"Bearer \" + key, \"Accept\": \"application/json\"},\n",
    ),
    (
        "bearer-plus-attr",
        "            \"Authorization\": \"Bearer \" + self.api_key,\n",
    ),
    ("bearer-percent", "    h = \"Bearer %s\" % tok\n"),
    ("bearer-brace", "    h = \"Bearer {}\".format(tok)\n"),
    (
        "bearer-dollar",
        "#!/bin/sh\ncurl -H \"Authorization: Bearer ${API_TOKEN}\" https://x\n",
    ),
    (
        "call-or-get",
        "    credentials = (accounts.read_json(home / \".credentials.json\") or {}).get(\"claudeAiOauth\")\n",
    ),
    (
        "token-count",
        "    input_tokens = token_count(usage.get(\"inputTokens\"))\n",
    ),
    ("format-template", "    token = \"app%d\" % os.getpid()\n"),
    ("paren-default", "PASSWORD_DISPLAY=\"(default)\"\n"),
    (
        "setting-store",
        "{\"password-store\":\"gnome-libsecret\"}\n",
    ),
    (
        "scanner-pattern",
        "    (\"private key block\", re.compile(r\"-----BE⟨⟩GIN (RSA |EC |OPENSSH |DSA |PGP )?PRIVATE KEY\")),\n",
    ),
    (
        "pem-header-only",
        "MARKER = \"-----BE⟨⟩GIN RSA PRIVATE KEY-----\"\n",
    ),
    (
        "fstring-template-encode",
        "    pinned_key = f\"SOME_AGENT_{provider.upper()}_HOME=\".encode()\n",
    ),
];

#[test]
fn every_secret_is_found_and_no_ordinary_script_is_flagged() {
    let missed: Vec<&str> = SECRETS
        .iter()
        .filter(|(_, t)| !secret_in_script(&un(t)))
        .map(|(n, _)| *n)
        .collect();
    let flagged: Vec<String> = ORDINARY
        .iter()
        .filter(|(_, t)| secret_in_script(&un(t)))
        .map(|(n, t)| format!("{n}@{:?}", secret_line(&un(t))))
        .collect();
    println!(
        "{} secrets, {} missed; {} ordinary, {} flagged",
        SECRETS.len(),
        missed.len(),
        ORDINARY.len(),
        flagged.len()
    );
    assert!(
        missed.is_empty() && flagged.is_empty(),
        "missed {missed:?}\nflagged {flagged:?}"
    );
}

/// A refusal names the key's own line, not a certificate before it.
#[test]
fn the_line_named_is_the_secrets_own() {
    assert_eq!(
        secret_line("x = 1\n\n\nAPI_KEY = \"abc123def456\"\n"),
        Some(4)
    );
    let cert = un(
        "-----BE⟨⟩GIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n-----BE⟨⟩GIN PRIVATE KEY-----\nMIIEvQIBADAN\n-----END PRIVATE KEY-----\n",
    );
    assert_eq!(secret_line(&cert), Some(4));
    assert_eq!(
        secret_line("a\r\nb\r\nPASSWORD = 'hunter2hunter2'\r\n"),
        Some(3)
    );
    assert_eq!(
        secret_line(&un(
            "-----BE⟨⟩GIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
        )),
        None
    );
}
