//! Telling a key or token apart from an ordinary value, so none ever goes in git.
//!
//! Mixtape holds no keys until the keystore arrives with the gateway. Every MCP value Mixtape
//! reads or writes (`mcp.toml` on the hub and on each machine, the page that edits it, and
//! servers found in an agent's own config) passes through here, and a value that looks
//! secret is refused or hidden. Callers never echo the value: they name the field (an env
//! name, "an argument") and use [`REFUSAL`].
//!
//! A value is split into tokens on URL and header punctuation and each token is judged on
//! its own; `Name: value` pairs, URL query parameters and `--flag=value` are judged by the
//! name too. It errs on the side of "secret": a false alarm costs the owner a rename, a
//! miss puts a key in git.

use std::borrow::Cow;

#[cfg(test)]
pub(crate) mod oracle;
pub(crate) mod quick;

use quick::{Needles, contains_squashed};

/// What the owner reads when a value is refused.
pub const REFUSAL: &str = "This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the MCP page and name it as {secret:<name>} in a hub or remote server.";

/// What is shown in place of a hidden value.
pub const HIDDEN: &str = "••••";

/// Prefixes of well-known key and token formats. A word counts only with a random-looking
/// rest after the prefix (see [`known_token`]), so prose that merely starts the same way
/// (`pypi-release-notes`) doesn't. The Python package index's is `pypi-AgE`: every token
/// it issues is a macaroon whose base64 starts so, and plain `pypi-` begins ordinary
/// package names.
const PREFIXES: [&str; 34] = [
    "sk-",
    "sk_live_",
    "sk_test_",
    "rk_live_",
    "pk_live_",
    "ghp_",
    "gho_",
    "ghu_",
    "ghs_",
    "ghr_",
    "github_pat_",
    "glpat-",
    "xox",
    "AKIA",
    "ASIA",
    "AIza",
    "key-",
    "ya29.",
    "npm_",
    "hf_",
    // Tailscale auth and API keys.
    "tskey-",
    // An age X25519 or hybrid post-quantum identity: the hub keystore's own private key.
    "AGE-SECRET-KEY-1",
    "AGE-SECRET-KEY-PQ-1",
    // Stripe webhook signing secret.
    "whsec_",
    // SendGrid.
    "SG.",
    // Groq.
    "gsk_",
    // xAI.
    "xai-",
    // Replicate.
    "r8_",
    // PyPI upload token (see above).
    "pypi-AgE",
    // DigitalOcean personal access token.
    "dop_v1_",
    // Linear API key.
    "lin_api_",
    // Notion integration token.
    "ntn_",
    // Supabase personal access token.
    "sbp_",
    // Shopify admin API access token.
    "shpat_",
];

/// Words in a name (env variable, header, flag, URL parameter) that say its value is a
/// credential. A name is cut into words (`GITHUB_API_TOKEN`, `x-api-key`, `apiKey`) and a
/// word must be one of these, so `--keyboard-layout` or `GIT_AUTHOR_NAME` don't count.
const STRONG_WORDS: [&str; 33] = [
    "KEY",
    "KEYS",
    "APIKEY",
    "ACCESSKEY",
    "SECRETKEY",
    "PRIVATEKEY",
    "TOKEN",
    "TOKENS",
    "AUTHTOKEN",
    "ACCESSTOKEN",
    "APITOKEN",
    "SECRET",
    "SECRETS",
    "PASSWORD",
    "PASSWORDS",
    "PASSWD",
    "PASS",
    "PWD",
    "PW",
    "PIN",
    "PASSPHRASE",
    "CRED",
    "CREDS",
    "CREDENTIAL",
    "CREDENTIALS",
    "BEARER",
    "AUTHORIZATION",
    "SIGNATURE",
    "SIG",
    "WEBHOOK",
    "HEADERS",
    "PAT",
    "OTP",
];

/// Endings that make a run-together word a credential name (`DBPASSWORD`, `GHTOKEN`).
const STRONG_ENDINGS: [&str; 5] = ["PASSWORD", "PASSWD", "SECRET", "TOKEN", "APIKEY"];

/// Words that name a credential only sometimes: `--auth none`, `--session default` and
/// `--cookies-from-browser chrome` set a mode. A plain word after them isn't a key.
const WEAK_WORDS: [&str; 6] = ["AUTH", "SESSION", "COOKIE", "COOKIES", "PRIVATE", "SID"];

/// Short flags whose next argument is usually a key or password (`-k`, `-p`).
const SHORT_FLAGS: [&str; 2] = ["-k", "-p"];

/// Commands for which `-p` is something else (a package, a Python version, a port).
const P_NOT_PASSWORD: [&str; 11] = [
    "npx", "uvx", "uv", "docker", "podman", "nerdctl", "pnpm", "pnpx", "bunx", "pipx", "node",
];

/// Characters a value is split on before each part is judged.
const SPLIT: [char; 9] = ['/', '?', '&', '=', ':', ',', ';', ' ', '#'];

/// How strongly a name says its value is a credential.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
enum Hint {
    Strong,
    Weak,
}

/// The words of a name, upper case: split on anything not a letter or digit, and where a
/// lower-case letter meets an upper-case one (`apiKey`).
fn words(name: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut word = String::new();
    let mut prev_lower = false;
    for c in name.chars() {
        if !c.is_ascii_alphanumeric() {
            if !word.is_empty() {
                out.push(std::mem::take(&mut word));
            }
            prev_lower = false;
            continue;
        }
        if c.is_ascii_uppercase() && prev_lower && !word.is_empty() {
            out.push(std::mem::take(&mut word));
        }
        prev_lower = c.is_ascii_lowercase();
        word.push(c.to_ascii_uppercase());
    }
    if !word.is_empty() {
        out.push(word);
    }
    out
}

fn hint(name: &str) -> Option<Hint> {
    let words = words(name);
    if words.iter().any(|w| {
        STRONG_WORDS.contains(&w.as_str()) || STRONG_ENDINGS.iter().any(|e| w.ends_with(e))
    }) {
        Some(Hint::Strong)
    } else if words.iter().any(|w| WEAK_WORDS.contains(&w.as_str())) {
        Some(Hint::Weak)
    } else {
        None
    }
}

/// Whether a name (env variable, header, command-line flag, URL parameter) says its value
/// is a key. `API_KEY`, `x-api-key`, `--auth-token`, `Authorization`, `DB_PW` all do;
/// `--keyboard-layout` and `NODE_TLS_REJECT_UNAUTHORIZED` don't.
#[must_use]
pub fn secret_name(name: &str) -> bool {
    hint(name).is_some()
}

/// A plain word (`none`, `default`, `chrome`): a mode, not a key.
fn plain_word(value: &str) -> bool {
    let v = value.trim();
    !v.is_empty()
        && v.len() <= 20
        && v.chars()
            .all(|c| c.is_ascii_alphabetic() || c == '-' || c == '_')
        && !v.chars().skip(1).any(|c| c.is_ascii_uppercase())
}

/// Whether a value under a credential name is where a key lives rather than the key: a
/// path under the home, or an absolute one with a `.` or several parts, none of them
/// random-looking (`/run/secrets/db`, `/etc/ssl/x.pem`; not `/hunter2`).
fn path_shaped(value: &str) -> bool {
    let random = |seg: &str| {
        let chars: Vec<char> = seg.chars().collect();
        let humps = chars
            .windows(2)
            .filter(|w| w[0].is_ascii_lowercase() && w[1].is_ascii_uppercase())
            .count();
        let (digit, lower, upper) = classes(seg);
        humps >= 2 || (digit && lower && upper && seg.len() >= 6)
    };
    if value.starts_with("~/") || value.starts_with("$HOME/") {
        return true;
    }
    if !is_path(value) {
        return false;
    }
    let segs: Vec<&str> = value.split('/').filter(|s| !s.is_empty()).collect();
    (value.contains('.') || segs.len() >= 2) && !segs.iter().any(|s| random(s))
}

/// Whether `value` under the name `name` is a credential: a credential name with a
/// literal value that isn't a path (or, under a weak name, isn't a plain word).
fn secret_pair(name: &str, value: &str) -> bool {
    match hint(name) {
        None => false,
        Some(_) if value.trim().is_empty() || path_shaped(value.trim()) => false,
        Some(Hint::Weak) => !plain_word(value),
        Some(Hint::Strong) => true,
    }
}

/// A part of a `/`-separated value that looks random rather than named: 12 characters or
/// more mixing upper and lower case, with a digit or at 16 characters or more.
fn random_segment(value: &str) -> bool {
    value.split('/').any(|seg| {
        let (digit, lower, upper) = classes(seg);
        seg.len() >= 12
            && seg
                .chars()
                .all(|c| c.is_ascii_alphanumeric() || "+=_-".contains(c))
            && lower
            && upper
            && (digit || seg.len() >= 16)
    })
}

/// A value that is plainly a path, not a credential (`~/.config/x/key.pem` is where a key
/// lives, not the key). One starting with `/` counts only when it doesn't look like base64
/// (no `+` or `=`, no random-looking part), since a base64 key can start with `/` too.
fn is_path(value: &str) -> bool {
    if value.starts_with("~/") || value.starts_with("$HOME/") {
        return true;
    }
    value.starts_with('/') && !value.contains(['+', '=']) && !random_segment(value)
}

fn classes(value: &str) -> (bool, bool, bool) {
    (
        value.chars().any(|c| c.is_ascii_digit()),
        value.chars().any(|c| c.is_ascii_lowercase()),
        value.chars().any(|c| c.is_ascii_uppercase()),
    )
}

/// Long and random-looking: letters and digits mixed, nothing but key characters; or
/// lowercase letters and digits only, 20 characters or more, with at least four of each.
fn high_entropy(token: &str) -> bool {
    let len = token.chars().count();
    if len < 20
        || !token
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || "-_+=.".contains(c))
    {
        return false;
    }
    let (digit, lower, upper) = classes(token);
    if digit && (lower || upper) && ((lower && upper) || len >= 32) {
        return true;
    }
    let digits = token.chars().filter(char::is_ascii_digit).count();
    let letters = token.chars().filter(char::is_ascii_lowercase).count();
    token
        .chars()
        .all(|c| c.is_ascii_digit() || c.is_ascii_lowercase())
        && digits >= 4
        && letters >= 4
}

/// Hexadecimal of 20 characters or more (a hash-shaped key).
fn long_hex(token: &str) -> bool {
    token.len() >= 20
        && token.chars().all(|c| c.is_ascii_hexdigit())
        && token.chars().any(|c| c.is_ascii_digit())
}

/// A JSON web token: three base64url parts, the first a JSON header.
fn jwt(token: &str) -> bool {
    token.starts_with("eyJ")
        && token.split('.').count() == 3
        && token.split('.').all(|p| {
            p.len() >= 4
                && p.chars()
                    .all(|c| c.is_ascii_alphanumeric() || c == '-' || c == '_')
        })
}

/// Base64 of 24 characters or more, `/` and `+` included (a leading `/` too), that isn't a
/// path under the home or a dotted name.
fn base64_blob(value: &str) -> bool {
    if value.len() < 24
        || value.starts_with("~/")
        || value.starts_with("$HOME/")
        || value.contains('.')
        || is_path(value)
    {
        return false;
    }
    if !value
        .chars()
        .all(|c| c.is_ascii_alphanumeric() || "+/=_-".contains(c))
    {
        return false;
    }
    let (digit, lower, upper) = classes(value);
    digit && lower && upper
}

fn known_prefix(token: &str) -> bool {
    PREFIXES
        .iter()
        .any(|x| token.starts_with(x) && token.len() > x.len() + 6)
}

/// A UUID (`8-4-4-4-12` hex): an id, not a key, unless a credential name says so.
fn uuid(token: &str) -> bool {
    let parts: Vec<&str> = token.split('-').collect();
    parts.len() == 5
        && parts
            .iter()
            .zip([8, 4, 4, 4, 12])
            .all(|(p, n)| p.len() == n && p.chars().all(|c| c.is_ascii_hexdigit()))
}

/// One token on its own.
fn token_secret(token: &str) -> bool {
    let t = token.trim_matches(|c: char| "\"'`()[]{}<>".contains(c));
    !t.is_empty() && !uuid(t) && (known_prefix(t) || jwt(t) || long_hex(t) || high_entropy(t))
}

/// `value` without content digests and commit ids (`@sha256:<hex>`, `sha256:<hex>`,
/// `sha1:<hex>`, `git:<hex>`, `commit:<hex>`, `repo@<hex>`), which are hex by nature and
/// name what runs, not who may run it.
fn without_digests(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    let lower = value.to_ascii_lowercase();
    let mut pos = 0;
    loop {
        let rest_lower = &lower[pos..];
        let at = ["sha256:", "sha512:", "sha1:", "git:", "commit:", "@"]
            .iter()
            .filter_map(|m| rest_lower.find(m).map(|i| (i, m.len())))
            .min();
        let Some((i, len)) = at else {
            out.push_str(&value[pos..]);
            return out;
        };
        out.push_str(&value[pos..pos + i + len]);
        let after = &value[pos + i + len..];
        let hex = after.bytes().take_while(u8::is_ascii_hexdigit).count();
        pos = pos + i + len + if hex >= 7 { hex } else { 0 };
    }
}

/// `scheme://user:password@host`: credentials in a URL.
fn url_userinfo(value: &str) -> bool {
    let Some((_, rest)) = value.split_once("://") else {
        return false;
    };
    let authority = rest.split(['/', '?', '#']).next().unwrap_or("");
    authority
        .split_once('@')
        .is_some_and(|(user, _)| !user.is_empty())
}

/// A URL query parameter or `name=value` pair whose name says it is a credential. Spaces
/// around `=` don't matter.
fn named_pairs(value: &str) -> bool {
    let mut tight = value.to_owned();
    while tight.contains(" =") || tight.contains("= ") {
        tight = tight.replace(" =", "=").replace("= ", "=");
    }
    tight
        .split(['?', '&', ';', ' ', ','])
        .filter_map(|p| p.split_once('='))
        .any(|(k, v)| {
            let k = k.rsplit(['/', ':']).next().unwrap_or(k);
            let v = v.trim_matches(|c: char| "\"'`".contains(c));
            secret_pair(k, v)
        })
}

/// `Name: value` (a header), judged by the name.
fn header(value: &str) -> bool {
    value.split_once(':').is_some_and(|(name, v)| {
        let name = name.trim();
        !name.is_empty()
            && !name.contains(['/', ' '])
            && !v.starts_with("//")
            && secret_pair(name, v)
    })
}

/// A PEM private key (`-----BEGIN … PRIVATE KEY-----`).
fn pem(value: &str) -> bool {
    value.contains("-----BEGIN") && value.contains("PRIVATE KEY")
}

/// One whitespace-separated piece of a value. A path (standalone, or attached to a
/// `--flag=<path>`) is checked only for explicit key prefixes and JWTs, so numbered
/// system directories like macOS `/var/folders/...` or `/nix/store/...` aren't flagged as
/// random tokens.
fn word_secret(word: &str) -> bool {
    let trimmed = word.trim_matches(|c: char| "\"'`()[]{}<>".contains(c));
    if is_path(trimmed) {
        return trimmed.split(SPLIT).any(|t| known_prefix(t) || jwt(t));
    }
    if let Some((flag, value)) = trimmed.split_once('=')
        && flag.starts_with('-')
    {
        let value = value.trim_matches(|c: char| "\"'`".contains(c));
        if is_path(value) {
            return flag.split(SPLIT).any(token_secret)
                || value.split(SPLIT).any(|t| known_prefix(t) || jwt(t));
        }
    }
    trimmed.split(SPLIT).any(token_secret)
}

/// Whether a value on its own looks like a key or token: a known prefix, a JWT, long hex,
/// base64 or random-looking text in any part of it; a PEM private key; a `Bearer` or
/// `Basic` credential; credentials in a URL; a webhook URL; a Mixtape `{secret:...}`
/// reference; or a header, query parameter or `name=value` whose name says it is a
/// credential. Content digests and UUIDs on their own don't count.
#[must_use]
pub fn looks_secret(value: &str) -> bool {
    // Any whitespace separates pieces, not only spaces: a key on its own line counts.
    let spaced: String = value
        .chars()
        .map(|c| if c.is_whitespace() { ' ' } else { c })
        .collect();
    let v = without_digests(spaced.trim());
    let v = v.as_str();
    if v.is_empty() {
        return false;
    }
    let lower = v.to_ascii_lowercase();
    if v.contains("{secret:")
        || pem(v)
        || url_userinfo(v)
        || lower.contains("bearer ")
        || lower.contains("basic ")
        || lower.starts_with("token ")
        || lower.contains("webhook")
        || lower.contains("://hooks.")
        || header(v)
        || named_pairs(v)
        || base64_blob(v)
    {
        return true;
    }
    if is_path(v) {
        // Folder names are often long and numbered: in a path only key shapes count.
        return v.split(SPLIT).any(|t| known_prefix(t) || jwt(t));
    }
    v.split_whitespace().any(word_secret)
}

/// Whether an env variable's name is itself key-like: a secret-looking value, or long
/// mixed-case text without `_` (names are `UPPER_SNAKE` by habit; a pasted key isn't).
#[must_use]
pub fn key_like_name(name: &str) -> bool {
    let (_, lower, upper) = classes(name);
    looks_secret(name) || (name.len() >= 16 && lower && upper && !name.contains('_'))
}

/// Whether an env entry holds a key: a name that is itself key-like, a secret-looking
/// value, or a credential name with a literal value that isn't a path.
#[must_use]
pub fn secret_env(name: &str, value: &str) -> bool {
    key_like_name(name) || looks_secret(value) || secret_pair(name, value)
}

/// The flag a value follows, and so how the value is judged.
#[derive(Clone, Copy, PartialEq, Eq)]
enum After {
    Nothing,
    /// `-k`, `-p` or a flag named for a credential: the value is the credential (a plain
    /// number counts too, except after `-p`, which is a port as often as a password).
    Credential {
        port_like: bool,
        weak: bool,
    },
    /// `-u`: `user:password`.
    User,
    /// A bare `Bearer`, `Basic` or `Token`: the token comes next.
    Scheme,
}

/// How a command line is read: whether `-p` may be a password for this command.
#[derive(Clone, Copy)]
struct Line {
    p_password: bool,
}

impl Line {
    fn of(command: Option<&str>) -> Self {
        let base = command.map_or("", |c| c.rsplit('/').next().unwrap_or(c));
        Self {
            p_password: !P_NOT_PASSWORD.contains(&base),
        }
    }

    fn after(self, a: &str) -> After {
        let lower = a.to_ascii_lowercase();
        let scheme = |v: &str| matches!(v.trim(), "bearer" | "basic" | "token");
        if a == "-u" || a == "--user" {
            After::User
        } else if scheme(&lower) || lower.split_once(':').is_some_and(|(_, v)| scheme(v)) {
            After::Scheme
        } else if SHORT_FLAGS.contains(&a) && (a != "-p" || self.p_password) {
            After::Credential {
                port_like: a == "-p",
                weak: false,
            }
        } else if a.starts_with("--") && !a.contains('=') {
            match hint(a) {
                Some(h) => After::Credential {
                    port_like: false,
                    weak: h == Hint::Weak,
                },
                None => After::Nothing,
            }
        } else {
            After::Nothing
        }
    }

    /// A value written onto its flag (`-kVALUE`, `-k=VALUE`, `-uuser:pw`, `--user=user:pw`,
    /// `--token=VALUE`): where the value starts, when it is a credential. An empty
    /// `--token=` holds nothing.
    fn attached(self, a: &str) -> Option<usize> {
        if let Some((name, value)) = a.split_once('=')
            && name.starts_with("--")
        {
            let secret = if name == "--user" {
                value.split_once(':').is_some_and(|(_, pw)| !pw.is_empty())
            } else {
                secret_pair(name, value)
            };
            return secret.then_some(name.len() + 1);
        }
        if a.starts_with("--") || a.len() < 3 {
            return None;
        }
        // Two bytes may end inside a wide first character (an em dash, a quote mark).
        let (Some(flag), Some(rest)) = (a.get(..2), a.get(2..)) else {
            return None;
        };
        let start = if rest.starts_with('=') { 3 } else { 2 };
        let value = &a[start..];
        let secret = match flag {
            "-k" => value.len() >= 4 && !is_path(value),
            "-p" => {
                self.p_password
                    && value.len() >= 4
                    && !is_path(value)
                    && !value.chars().all(|c| c.is_ascii_digit())
            }
            "-u" => value.split_once(':').is_some_and(|(_, pw)| !pw.is_empty()),
            _ => false,
        };
        secret.then_some(start)
    }
}

/// Whether the value following `flag` is one to hide.
fn hides(flag: After, a: &str) -> bool {
    match flag {
        After::Nothing => false,
        _ if a.starts_with('-') => false,
        After::Credential { port_like, weak } => {
            !path_shaped(a)
                && (!port_like || !a.chars().all(|c| c.is_ascii_digit()))
                && (!weak || !plain_word(a))
        }
        After::User => a.split_once(':').is_some_and(|(_, pw)| !pw.is_empty()),
        After::Scheme => !a.trim().is_empty(),
    }
}

/// Whether a command line holds a key: any argument that looks secret, the value after a
/// credential flag (`--api-key VALUE`, `-k VALUE`, `-u user:pass`, `Bearer TOKEN`), or one
/// written onto its flag (`--token=VALUE`, `-kVALUE`). `-p` counts unless the command uses
/// it for something else (`npx`, `uvx`, `docker`, …); without a command it counts.
#[must_use]
pub fn secret_in_command(command: Option<&str>, args: &[String]) -> bool {
    let line = Line::of(command);
    let mut flag = After::Nothing;
    for a in args {
        if looks_secret(a) || hides(flag, a) || line.attached(a).is_some() {
            return true;
        }
        flag = line.after(a);
    }
    false
}

/// [`secret_in_command`] without knowing the command.
#[must_use]
pub fn secret_in_args(args: &[String]) -> bool {
    secret_in_command(None, args)
}

/// The arguments with every secret one replaced by [`HIDDEN`]: secret-looking values, the
/// value after a credential flag, and a value written onto its flag (the flag stays).
#[must_use]
pub fn mask_command(command: Option<&str>, args: &[String]) -> Vec<String> {
    let line = Line::of(command);
    let mut out = Vec::with_capacity(args.len());
    let mut flag = After::Nothing;
    for a in args {
        if hides(flag, a) {
            flag = After::Nothing;
            out.push(HIDDEN.to_owned());
            continue;
        }
        match line.attached(a) {
            Some(start) => out.push(format!("{}{HIDDEN}", &a[..start])),
            None if looks_secret(a) => out.push(HIDDEN.to_owned()),
            None => out.push(a.clone()),
        }
        flag = line.after(a);
    }
    out
}

/// [`mask_command`] without knowing the command.
#[must_use]
pub fn mask_args(args: &[String]) -> Vec<String> {
    mask_command(None, args)
}

// ---------------------------------------------------------------- hook commands

/// Hides values that look like credentials in a command line before it's shown:
/// `NAME=value` where the name mentions a key, token, secret or password, the word after
/// `Bearer`, and long opaque strings.
#[must_use]
pub fn mask_secrets(command: &str) -> String {
    const HINTS: [&str; 6] = ["KEY", "TOKEN", "SECRET", "PASSWORD", "PASS", "AUTH"];
    let mut out = Vec::new();
    let mut after_bearer = false;
    for word in command.split(' ') {
        let bare = word.trim_matches(['"', '\'']);
        let masked = if after_bearer && !bare.is_empty() {
            Some(HIDDEN.to_owned())
        } else if let Some((name, value)) = bare.split_once('=')
            && !value.is_empty()
            && HINTS.iter().any(|h| name.to_uppercase().contains(h))
        {
            Some(format!("{name}={HIDDEN}"))
        } else if bare.len() >= 24
            && bare
                .chars()
                .all(|c| c.is_ascii_alphanumeric() || "-_+/=.".contains(c))
            && bare.chars().any(|c| c.is_ascii_digit())
            && bare.chars().any(|c| c.is_ascii_alphabetic())
            && !bare.contains('/')
        {
            Some(HIDDEN.to_owned())
        } else {
            None
        };
        after_bearer = bare.eq_ignore_ascii_case("bearer");
        out.push(masked.unwrap_or_else(|| word.to_owned()));
    }
    out.join(" ")
}

/// Whether a script's text holds a key, token or password (decision "A hook brought into
/// Mixtape carries its script"): the one detector for whole scripts Bring in would put in
/// git. It looks for the shapes keys come in, in any language:
/// - a key's own shape anywhere: a known prefix with a random-looking rest ([`PREFIXES`]),
///   an AWS key id, a JWT, a private key block (PEM or PGP), a webhook URL (Slack, Discord,
///   any URL with a token after `webhook`), a password in a URL, a Telegram bot token;
/// - a credential after `Bearer`, `Basic` or `Authorization: token`, after `curl -u`, after
///   `-p` for `mysql` and `sshpass`, in a header written in a string (`"X-Api-Key: …"`),
///   and the password of `auth=("user", "…")`;
/// - a literal assigned to a key-named name in any language and format (`API_KEY = "…"`,
///   `"token": "…"`, `PASSWORD=…`, `password: str = "…"`, `api_key: …` in YAML), and a
///   literal fallback (`os.getenv("PW", "…")`, `process.env.X || "…"`), with strings
///   joined by `+` or across lines read as one.
///
/// It leaves alone what isn't a key: references and expansions (`os.environ[…]`,
/// `process.env.X`, `${X}`, `$(…)`, `$NAME`, and in a shell script `"…$name…"`), empty,
/// `None` and plain-word values, placeholders (`YOUR_API_KEY`, `changeme`), names of
/// environment variables, paths, URLs, regular expressions, numbers, digests, hex and UUIDs
/// under hash-, id- or session-named keys, names that only describe a key (`KEY_PATH`,
/// `TOKEN_URL`, `token_re`, `cache_key`), and comments and prose (where only a key's own
/// shape counts).
#[must_use]
pub fn secret_in_script(text: &str) -> bool {
    secret_line(text).is_some()
}

/// The first line (counting from 1) of a script that [`secret_in_script`] finds a secret
/// on, so a refusal can say where without repeating the line.
#[must_use]
pub fn secret_line(text: &str) -> Option<usize> {
    secret_lines(text).first().copied()
}

/// Every line (counting from 1, in order, each once) that [`secret_in_script`] would find
/// a secret on. The content scanner (`crate::scan`) flags each of them, so a file's
/// secrets are judged by this one detector wherever they show.
#[must_use]
pub fn secret_lines(text: &str) -> Vec<usize> {
    // In a shell script, `$name` inside double quotes is an expansion, not a literal.
    let shell = text.lines().next().is_some_and(|l| {
        l.starts_with("#!")
            && ["sh", "bash", "zsh", "dash", "ksh"]
                .iter()
                .any(|s| l.split(['/', ' ']).any(|w| w == *s))
    });
    let mut found: Vec<usize> = Vec::new();
    let mut lines = text.lines().enumerate().peekable();
    while let Some((i, line)) = lines.next() {
        if private_key_block(line, lines.peek().map(|&(_, next)| next)) {
            found.push(i + 1);
        }
    }
    for_each_logical_line(text, |n, line| {
        if secret_in_line(&line, shell) {
            found.push(n);
        }
    });
    found.sort_unstable();
    found.dedup();
    found
}

/// A literal default in a shell expansion under a key name: `${PUSHOVER_TOKEN:-x}`,
/// `${API_KEY:=x}`, `${N-x}`, `${N=x}`, where `x` is judged as that name's value.
fn expansion_default(line: &str, shell: bool) -> bool {
    line.match_indices("${").any(|(i, w)| {
        let rest = &line[i + w.len()..];
        let name_len = rest
            .find(|c: char| !(c.is_ascii_alphanumeric() || c == '_'))
            .unwrap_or(rest.len());
        let name = &rest[..name_len];
        let after = &rest[name_len..];
        let Some(default) = [":-", ":=", "-", "="]
            .iter()
            .find_map(|op| after.strip_prefix(op))
        else {
            return false;
        };
        let Some(end) = default.find('}') else {
            return false;
        };
        !name.is_empty()
            && secret_key_name(name)
            && literal_value(&default[..end], Some('\''), shell, &words(name))
    })
}

/// A private key block's own first line: the header `-----BEGIN … PRIVATE KEY-----` (PEM,
/// OpenSSH, PGP's `… PRIVATE KEY BLOCK-----`) whole, then a base64 body, on the next line
/// or after a `\n` in the same string. A regex or a marker naming the header isn't one.
fn private_key_block(line: &str, next: Option<&str>) -> bool {
    let base64 = |t: &str| {
        let t = t.trim().trim_start_matches(['"', '\'']);
        t.len() >= 4
            && t.chars()
                .take(16)
                .all(|c| c.is_ascii_alphanumeric() || matches!(c, '+' | '/' | '='))
    };
    line.match_indices("-----BEGIN ").any(|(i, w)| {
        let rest = &line[i + w.len()..];
        let kind_len = rest
            .find(|c: char| !(c.is_ascii_uppercase() || c == ' '))
            .unwrap_or(rest.len());
        let kind = &rest[..kind_len];
        let after = &rest[kind_len..];
        let header = (kind.ends_with("PRIVATE KEY") || kind.ends_with("PRIVATE KEY BLOCK"))
            && after.starts_with("-----");
        if !header {
            return false;
        }
        let tail = &after["-----".len()..];
        let inline = tail.strip_prefix("\\n").is_some_and(base64);
        inline
            || (tail.trim().trim_matches(['"', '\'', '`']).is_empty() && next.is_some_and(base64))
    })
}

/// Streams each logical line of `text` with its 1-based starting line number, joining a
/// string continued on the next line (`("abc"` then `"def")`) to its first line and folding
/// strings joined by `+`. A line nothing is joined to is borrowed, not copied.
fn for_each_logical_line(text: &str, mut visit: impl FnMut(usize, Cow<'_, str>)) {
    let mut emit = |n: usize, mut l: Cow<'_, str>| {
        // Every joint holds a `+`; a line without one has none to take out.
        if l.contains('+') {
            for joint in ["\" + \"", "' + '", "\"+\"", "'+'"] {
                if l.contains(joint) {
                    l = Cow::Owned(l.replace(joint, ""));
                }
            }
        }
        visit(n, l);
    };
    let mut current: Option<(usize, Cow<'_, str>)> = None;
    let mut open = false;
    for (i, raw) in text.lines().enumerate() {
        let line = raw.trim_end_matches('\r');
        let t = line.trim_start();
        let continues = open && t.starts_with(['"', '\'']);
        if continues && let Some((_, last)) = current.as_mut() {
            let last = last.to_mut();
            let q = t.chars().next().unwrap_or('"');
            if last.ends_with(q) {
                last.pop();
                last.push_str(&t[1..]);
            } else {
                last.push_str(t);
            }
        } else {
            if let Some((n, prev)) = current.take() {
                emit(n, prev);
            }
            current = Some((i + 1, Cow::Borrowed(line)));
        }
        open = current.as_ref().is_some_and(|(_, l)| {
            let l = l.trim_end();
            l.ends_with(['"', '\'']) && l.contains('(') && !l.contains(')')
        });
    }
    if let Some((n, last)) = current {
        emit(n, last);
    }
}

fn secret_in_line(line: &str, shell: bool) -> bool {
    const HOOK: Needles<1> = Needles::new(["hook"]);
    const SCHEME: Needles<3> = Needles::new(["bearer ", "basic ", "authorization:"]);
    let t = line.trim_start();
    let comment = (t.starts_with('#') && !t.starts_with("#!"))
        || t.starts_with("//")
        || t.starts_with("/*")
        || t.starts_with("* ")
        || t.starts_with("-- ");
    // A key's own shape counts anywhere, comments and prose included. Each check below
    // runs only when the line holds what it looks for (`hook`, `bearer `, `-u`, …); the
    // answer is the same as running them all (`super::tests::the_fast_paths_change_no_answer`
    // in `crate::scan` checks it against `oracle`).
    let shaped = (HOOK.in_text(line) && webhook_url(line))
        || bot_token(line)
        // A key-shaped word is 14 characters at least (a JWT's three parts of 4, or a
        // prefix and 12 more).
        || token_words(line).any(|w| w.len() >= 14 && (known_token(w) || jwt(w)));
    if shaped || comment {
        return shaped;
    }
    password_in_url(line)
        || expansion_default(line, shell)
        || (SCHEME.in_text(line) && scheme_literal(line))
        || ((line.contains("-u") || line.contains("-p")) && command_credential(line))
        || (line.contains('(') && contains_squashed(line, "auth=(") && auth_tuple(line, shell))
        || assigned_literal(line, shell)
}

/// A webhook URL: Slack's or Discord's, or any URL with a random-looking part after a
/// `webhook` part (the part is the token).
fn webhook_url(line: &str) -> bool {
    let lower = line.to_ascii_lowercase();
    if lower.contains("hooks.slack.com/services/") || lower.contains("/api/webhooks/") {
        return true;
    }
    lower.match_indices("://").any(|(i, _)| {
        let url = &line[i..];
        let end = url
            .find(|c: char| c.is_whitespace() || matches!(c, '"' | '\'' | '`'))
            .unwrap_or(url.len());
        let parts: Vec<&str> = url[..end].split('/').collect();
        parts.iter().enumerate().any(|(k, p)| {
            p.to_ascii_lowercase().contains("webhook")
                && parts[k + 1..].iter().any(|t| {
                    t.len() >= 8
                        && t.bytes().any(|b| b.is_ascii_digit())
                        && t.bytes().any(|b| b.is_ascii_alphabetic())
                })
        })
    })
}

/// The words of a line a token is made of, without the names of variables (`$npm_x`).
/// Word characters are all ASCII, so the line is read as bytes: any byte of a wider
/// character ends a word, as the character would.
fn token_words(line: &str) -> impl Iterator<Item = &str> {
    let b = line.as_bytes();
    let mut start = None;
    b.iter()
        .copied()
        .chain(std::iter::once(b' '))
        .enumerate()
        .filter_map(move |(i, c)| {
            let part = c.is_ascii_alphanumeric() || matches!(c, b'_' | b'-' | b'.');
            match (part, start) {
                (true, None) => {
                    start = Some(i);
                    None
                }
                (false, Some(s)) => {
                    start = None;
                    let variable = s > 0
                        && (b[s - 1] == b'$' || (b[s - 1] == b'{' && s > 1 && b[s - 2] == b'$'));
                    (!variable).then(|| &line[s..i])
                }
                _ => None,
            }
        })
}

/// A word starting with a known key prefix and a random-looking rest (a digit run, an
/// upper-case letter or 24 characters or more, and not a run of `_`-joined words), or an
/// AWS key id (`AKIA` and 16 upper-case letters and digits).
fn known_token(word: &str) -> bool {
    let word = word.trim_end_matches('.');
    PREFIXES.iter().any(|p| {
        let Some(rest) = word.strip_prefix(p) else {
            return false;
        };
        if matches!(*p, "AKIA" | "ASIA") {
            return rest.len() == 16
                && rest
                    .bytes()
                    .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit());
        }
        let digit_run = rest
            .as_bytes()
            .windows(3)
            .any(|w| w.iter().all(u8::is_ascii_digit));
        let random = digit_run || rest.bytes().any(|b| b.is_ascii_uppercase()) || rest.len() >= 24;
        rest.len() >= 12 && random && rest.matches('_').count() <= 1 && !filler(rest)
    })
}

/// Filler such as `xxxxxxxxxxxx` or `000000000000`: too few distinct characters to be a
/// real token (`ghp_xxxx…` in a README).
fn filler(rest: &str) -> bool {
    let mut seen: Vec<u8> = rest.bytes().map(|b| b.to_ascii_lowercase()).collect();
    seen.sort_unstable();
    seen.dedup();
    seen.len() < 6
}

/// `scheme://user:password@host` with a literal password.
fn password_in_url(line: &str) -> bool {
    line.match_indices("://").any(|(i, _)| {
        let rest = &line[i + 3..];
        let end = rest
            .find(|c: char| c.is_whitespace() || matches!(c, '/' | '"' | '\'' | '?' | '#' | '`'))
            .unwrap_or(rest.len());
        rest[..end].rsplit_once('@').is_some_and(|(info, _)| {
            info.split_once(':')
                .is_some_and(|(_, pw)| !pw.is_empty() && !pw.starts_with(['$', '{', '<', '%']))
        })
    })
}

/// A Telegram bot token: 8 to 10 digits, `:`, then 30 or more token characters.
/// A pure 40-char lowercase hex string after `:` is a git SHA, not a Telegram bot token
/// (real bot tokens are 35-char mixed-case base64url strings).
fn bot_token(line: &str) -> bool {
    let b = line.as_bytes();
    line.match_indices(':').any(|(i, _)| {
        let digits = b[..i]
            .iter()
            .rev()
            .take_while(|c| c.is_ascii_digit())
            .count();
        // At a word's start, or after `/bot` in an API URL (`api.telegram.org/bot<token>`).
        let before_ok = i == digits
            || !b[i - digits - 1].is_ascii_alphanumeric()
            || line[..i - digits].ends_with("/bot");
        let after = b[i + 1..]
            .iter()
            .take_while(|c| c.is_ascii_alphanumeric() || matches!(c, b'_' | b'-'))
            .count();
        let token = &b[i + 1..i + 1 + after];
        let git_sha = token.len() == 40
            && token
                .iter()
                .all(|c| c.is_ascii_digit() || matches!(c, b'a'..=b'f'));
        (8..=10).contains(&digits) && before_ok && after >= 30 && !git_sha
    })
}

/// Whether `v` is an `UPPER_SNAKE_CASE` environment variable name (`MIXTAPE_TOKEN`, `API_KEY`).
fn is_env_name(v: &str) -> bool {
    v.contains('_')
        && v.bytes()
            .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit() || b == b'_')
}

/// A credential after `Bearer` (in auth/header context or shaped like a token), or after
/// `Basic` or `Authorization: token` (one that looks like a key), never `$TOKEN`, `{token}`,
/// an env-var name (`MIXTAPE_TOKEN`), a placeholder, or the closing quote of `"Bearer " + token`.
fn scheme_literal(line: &str) -> bool {
    let lower = line.to_ascii_lowercase();
    let bytes = line.as_bytes();
    let value_at = |at: usize| -> String {
        line[at..]
            .chars()
            .take_while(|c| !c.is_whitespace() && !matches!(c, '"' | '\'' | '`' | ','))
            .collect()
    };
    let usable = |v: &str| !v.starts_with(['$', '{', '<', '%', '+']);
    let keyish = |v: &str| {
        usable(v)
            && v.len() >= 8
            && (v.bytes().any(|b| b.is_ascii_digit()) || v.len() >= 20 || v.contains('='))
    };
    let bearer = lower.match_indices("bearer ").any(|(i, w)| {
        let before = i.checked_sub(1).map(|k| bytes[k]);
        if before.is_some_and(|b| b.is_ascii_alphanumeric() || b == b'_') {
            return false;
        }
        let raw = value_at(i + w.len());
        let v = raw.trim_end_matches(['.', ';', ':', ')', ']', '}']);
        if v.len() < 6 || !usable(v) || is_env_name(v) || placeholder(v) {
            return false;
        }
        let prefix_lower = &lower[..i];
        let prefix_raw = &line[..i];
        let header_flag = prefix_raw.split_whitespace().any(|tok| {
            tok == "-H"
                || tok.starts_with("-H\"")
                || tok.starts_with("-H'")
                || tok.eq_ignore_ascii_case("--header")
                || tok
                    .get(..9)
                    .is_some_and(|p| p.eq_ignore_ascii_case("--header="))
        });
        let quoted_auth = matches!(before, Some(b'"' | b'\''))
            && line[i..].starts_with("Bearer ")
            && bytes.get(i + w.len() + raw.len()) == before.as_ref();
        let auth_context = prefix_lower.contains("authorization:") || header_flag || quoted_auth;
        let has_digit = v.bytes().any(|b| b.is_ascii_digit());
        let mixed_case = v.bytes().any(|b| b.is_ascii_lowercase())
            && v.bytes().skip(1).any(|b| b.is_ascii_uppercase());
        let token_shape = keyish(v)
            || has_digit
            || mixed_case
            || (v.len() >= 8 && v.contains(['.', '-', '_', '=']))
            || v.len() >= 20;
        auth_context || token_shape
    });
    let basic = lower
        .match_indices("basic ")
        .any(|(i, w)| keyish(&value_at(i + w.len())));
    let token = lower.match_indices("authorization:").any(|(i, w)| {
        let rest = lower[i + w.len()..].trim_start();
        let skipped = lower.len() - rest.len();
        rest.starts_with("token ") && keyish(&value_at(skipped + "token ".len()))
    });
    bearer || basic || token
}

/// The words of a shell command line, quotes taken off.
fn shell_words(line: &str) -> Vec<&str> {
    line.split_whitespace()
        .map(|w| w.trim_matches(['"', '\'']))
        .collect()
}

/// A literal password on a command line: `curl -u user:pass` (`--user`), `mysql -pPASS`,
/// `sshpass -p PASS`.
fn command_credential(line: &str) -> bool {
    let words = shell_words(line);
    let literal = |v: &str| v.len() >= 4 && !v.contains('$') && !v.starts_with(['{', '<']);
    let user_pass = |v: &str| v.split_once(':').is_some_and(|(_, pw)| literal(pw));
    let base = |w: &str| w.rsplit('/').next().unwrap_or(w).to_owned();
    let mysql = words.iter().any(|w| base(w).starts_with("mysql"));
    let sshpass = words.iter().any(|w| base(w) == "sshpass");
    words.iter().enumerate().any(|(i, w)| {
        let next = words.get(i + 1).copied().unwrap_or("");
        match *w {
            "-u" | "--user" => user_pass(next),
            "-p" if sshpass => literal(next),
            _ if w.starts_with("--user=") => user_pass(&w["--user=".len()..]),
            _ if mysql && w.starts_with("-p") && w.len() > 2 => literal(&w[2..]),
            _ => false,
        }
    })
}

/// The password of `auth=("user", "password")` (Python's requests and the like).
fn auth_tuple(line: &str, shell: bool) -> bool {
    let tight: String = line.chars().filter(|c| !c.is_whitespace()).collect();
    tight.match_indices("auth=(").any(|(i, w)| {
        let rest = &tight[i + w.len()..];
        let literals = quoted_literals(rest);
        literals.len() >= 2 && literal_value(literals[1].1, Some(literals[1].0), shell, &[])
    })
}

/// The quoted strings in `text`, with their quote character.
fn quoted_literals(text: &str) -> Vec<(char, &str)> {
    let mut out = Vec::new();
    let mut rest = text;
    while let Some(i) = rest.find(['"', '\'', '`']) {
        let q = rest[i..].chars().next().unwrap_or('"');
        let after = &rest[i + 1..];
        let Some(end) = after.find(q) else { break };
        out.push((q, &after[..end]));
        rest = &after[end + 1..];
    }
    out
}

/// Last words of a name that describe a key rather than hold one (`KEY_PATH`, `TOKEN_URL`,
/// `token_re`, `API_KEY_VAR`).
const DESCRIBES: [&str; 31] = [
    "RE", "REGEX", "PATTERN", "GLOB", "TOKENS", "DISPLAY", "STORE", "MODE", "VAR", "ENV", "NAME",
    "NAMES", "FIELD", "PATH", "FILE", "DIR", "URL", "URI", "ENDPOINT", "PREFIX", "LEN", "LENGTH",
    "SIZE", "COUNT", "TYPE", "FORMAT", "FMT", "PROMPT", "LABEL", "ID", "ARN",
];

/// Words that make a `…_key` name a lookup key rather than a credential (`cache_key`).
const LOOKUP: [&str; 16] = [
    "CACHE",
    "SORT",
    "PRIMARY",
    "FOREIGN",
    "HOT",
    "DICT",
    "MAP",
    "LOOKUP",
    "PARTITION",
    "ROUTING",
    "OBJECT",
    "ROW",
    "LOCALE",
    "IDEMPOTENCY",
    "DEDUP",
    "UNIQUE",
];

/// Words that make hex or a UUID under a name an id or a digest, not a key.
const ID_LIKE: [&str; 20] = [
    "HASH", "SHA", "SHA1", "SHA256", "SHA512", "DIGEST", "CHECKSUM", "ID", "SESSION", "UUID",
    "GUID", "ETAG", "COMMIT", "REF", "REV", "REVISION", "HEAD", "TREE", "BLOB", "OID",
];

/// A cheap test that [`secret_key_name`] could hold for `name`: a strong name has a word
/// from [`STRONG_WORDS`] or [`STRONG_ENDINGS`], and every one of those holds one of these.
/// A word is part of the name, so the name holds it too (in any case).
fn may_name_a_secret(name: &str) -> bool {
    const PARTS: Needles<14> = Needles::new([
        "key",
        "token",
        "secret",
        "pass",
        "pw",
        "pin",
        "cred",
        "bearer",
        "authorization",
        "sig",
        "webhook",
        "headers",
        "pat",
        "otp",
    ]);
    PARTS.in_text(name)
}

/// Whether `name` says its value is a credential, for an assignment in a script: a strong
/// name ([`hint`]), but not one that only describes a key ([`DESCRIBES`]), a lookup key
/// ([`LOOKUP`]), nor one of the short words that alone usually mean something else: `key`
/// (`sorted(xs, key=len)`), `pat` (a pattern; `github_pat` still counts), `pin`, `sig`,
/// `headers`.
fn secret_key_name(name: &str) -> bool {
    const ALONE: [&str; 6] = ["KEY", "KEYS", "HEADERS", "PAT", "PIN", "SIG"];
    let words = words(name);
    let Some(last) = words.last() else {
        return false;
    };
    hint(name) == Some(Hint::Strong)
        && !matches!(words.as_slice(), [w] if ALONE.contains(&w.as_str()))
        && !DESCRIBES.contains(&last.as_str())
        && !words.iter().any(|w| LOOKUP.contains(&w.as_str()))
}

/// Whether a shell would expand something in `v` (`$NAME`, `$1`, `$$`, `$@`), not counting
/// an escaped `\$`.
fn expands_in_shell(v: &str) -> bool {
    let b = v.as_bytes();
    (0..b.len()).any(|i| {
        b[i] == b'$'
            && (i == 0 || b[i - 1] != b'\\')
            && b.get(i + 1).is_some_and(|c| {
                c.is_ascii_alphanumeric()
                    || matches!(c, b'_' | b'@' | b'*' | b'#' | b'?' | b'!' | b'$')
            })
    })
}

/// Whether `v` names an environment variable in any language's way: `$NAME`, `${…}`,
/// `$(…)`, an upper-case `$NAME` inside a string.
fn expands_anywhere(v: &str) -> bool {
    let b = v.as_bytes();
    v.contains("${")
        || v.contains("$(")
        || (0..b.len()).any(|i| {
            b[i] == b'$'
                && (i == 0 || b[i - 1] != b'\\')
                && b.get(i + 1)
                    .is_some_and(|c| c.is_ascii_uppercase() || *c == b'_')
                && b[i + 1..]
                    .iter()
                    .take_while(|c| c.is_ascii_alphanumeric() || **c == b'_')
                    .all(|c| !c.is_ascii_lowercase())
        })
}

/// Whether `v` holds a `{…}` placeholder (`f"x_{name.upper()}_y"`): a template, whatever
/// method follows the string.
fn placeholder_in_braces(v: &str) -> bool {
    v.match_indices('{').any(|(i, _)| {
        let inner = &v[i + 1..];
        inner.find('}').is_some_and(|end| {
            end > 0
                && inner[..end]
                    .chars()
                    .next()
                    .is_some_and(|c| c.is_alphabetic() || c == '_')
                && !inner[..end].contains(char::is_whitespace)
        })
    })
}

/// A value that is plainly a placeholder for a key (`YOUR_API_KEY`, `changeme`, `xxxx`).
fn placeholder(v: &str) -> bool {
    let lower = v.to_ascii_lowercase();
    let filler = v.len() >= 4 && v.chars().all(|c| c == v.chars().next().unwrap_or(' '));
    filler
        || [
            "your",
            "replace",
            "changeme",
            "change_me",
            "change-me",
            "placeholder",
            "xxxx",
            "todo",
            "dummy",
            "redacted",
            "_here",
            "-here",
        ]
        .iter()
        .any(|p| lower.contains(p))
}

/// A regular expression rather than a value (`^…`, `[^…]`, `(?…)`, `[A-Za-z0-9]{36}`).
fn regex_shaped(v: &str) -> bool {
    v.starts_with('^')
        || ["[^", "(?", ")?", "\\\"", "\\d", "\\w", "\\s"]
            .iter()
            .any(|r| v.contains(r))
        || (v.contains('[')
            && ["]{", "]+", "]*", "A-Z", "a-z", "0-9"]
                .iter()
                .any(|r| v.contains(r)))
}

/// Whether a value assigned to a key-named name is a literal key rather than a reference,
/// a placeholder or ordinary data. `quote` is the quote it sat in, if any; `shell` says
/// the script is a shell script; `name` holds the name's words (upper case).
fn literal_value(value: &str, quote: Option<char>, shell: bool, name: &[String]) -> bool {
    let v = if quote.is_some() { value } else { value.trim() };
    let lower = v.to_ascii_lowercase();
    let reference = v.starts_with(['{', '<', '%', '@'])
        || v.contains("{{")
        || expands_anywhere(v)
        || (shell && quote != Some('\'') && expands_in_shell(v))
        || (quote.is_none() && (v.starts_with('$') || v.contains(['.', '(', '[', '{'])));
    let plain = v.len() < 6
        || v.chars().any(char::is_whitespace)
        || v.bytes()
            .all(|b| b.is_ascii_lowercase() || matches!(b, b'_' | b'.'))
        || v.bytes().all(|b| b.is_ascii_digit() || b == b'.')
        || matches!(
            lower.as_str(),
            "none" | "null" | "nil" | "true" | "false" | "undefined"
        );
    // A format template (`"app%d" % pid`, `"{}-x".format(…)`) or a value in parentheses
    // (`"(default)"`).
    let template = ["%d", "%s", "%r", "%i", "%f", "%(", "{}", "{0}"]
        .iter()
        .any(|t| v.contains(t))
        || placeholder_in_braces(v)
        || (v.starts_with('(') && v.ends_with(')'));
    let env_name = is_env_name(v);
    let elsewhere =
        v.contains("://") || path_shaped(v) || v.starts_with("./") || v.starts_with("../");
    let digest = ["sha1:", "sha256:", "sha512:", "md5:"]
        .iter()
        .any(|d| lower.starts_with(d));
    let id_named = name.iter().any(|w| ID_LIKE.contains(&w.as_str()));
    let hex = v.len() >= 32 && v.bytes().all(|b| b.is_ascii_hexdigit());
    let id = (hex || uuid(v)) && id_named;
    !(reference
        || template
        || plain
        || placeholder(v)
        || env_name
        || elsewhere
        || digest
        || id
        || regex_shaped(v))
}

/// A literal assigned to a key-named name: quoted (`API_KEY = "…"`, `"token": "…"`,
/// `password: str = "…"`), unquoted shell-style (`NAME=value`) or as YAML (`api_key: v`),
/// in a header written in a string (`"X-Api-Key: v"`), or as a fallback default
/// (`os.getenv("PW", "…")`, `process.env.X || "…"`).
fn assigned_literal(line: &str, shell: bool) -> bool {
    // Every assignment below has an `=` or a `:`.
    if !line.contains(['=', ':']) {
        return false;
    }
    let b = line.as_bytes();
    let ident = |c: u8| c.is_ascii_alphanumeric() || matches!(c, b'_' | b'-');
    let first_word = line.trim_start().trim_start_matches("- ");
    let mut i = 0;
    while i < b.len() {
        if !ident(b[i]) {
            i += 1;
            continue;
        }
        let start = i;
        while i < b.len() && ident(b[i]) {
            i += 1;
        }
        let name = &line[start..i];
        if !may_name_a_secret(name) || !secret_key_name(name) {
            continue;
        }
        let words = words(name);
        let opened = start > 0 && matches!(b[start - 1], b'"' | b'\'');
        let mut j = i;
        let closed = matches!(b.get(j), Some(b'"' | b'\''));
        if closed {
            j += 1;
            // A subscript: `os.environ["X_API_KEY"] = …`, `headers[ 'X-Api-Key' ] = …`.
            let mut k = j;
            while matches!(b.get(k), Some(b' ' | b'\t')) {
                k += 1;
            }
            if b.get(k) == Some(&b']') {
                j = k + 1;
            }
        }
        let spaced = matches!(b.get(j), Some(b' ' | b'\t'));
        while matches!(b.get(j), Some(b' ' | b'\t')) {
            j += 1;
        }
        let (op, at) = match (b.get(j), b.get(j + 1)) {
            (Some(b'='), Some(b'=')) | (Some(b':'), Some(b':')) => continue,
            (Some(b':'), Some(b'=')) => (2, j),
            (Some(b'='), _) if j > 0 && matches!(b[j - 1], b'!' | b'<' | b'>') => continue,
            (Some(b'=' | b':'), _) => (1, j),
            _ => continue,
        };
        // `password: str = "…"`: a type between the name and `=`.
        let (op, at) = match typed(line, at, op) {
            Some(eq) => (1, eq),
            None => (op, at),
        };
        let colon = b[at] == b':';
        let header = colon && opened && !closed;
        let yaml = colon && !opened && first_word.starts_with(name);
        let shell_style = !spaced && b[at] == b'=';
        let bare = if yaml {
            Bare::Yaml
        } else if shell_style {
            Bare::Shell
        } else {
            Bare::None
        };
        if value_after(line, at + op, shell, &words, (bare, header)) {
            return true;
        }
    }
    false
}

/// How an unquoted literal value may appear after `=` or `:`.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Bare {
    None,
    Shell,
    Yaml,
}

/// Multi-word English prose after a YAML/Markdown key (`- API_KEY: Required to call the API`,
/// `- CUA_VNC_PASSWORD: Password for VNC`), as opposed to a bare unquoted secret or a secret
/// followed by a `# comment`.
fn yaml_prose(token: &str, after: &str) -> bool {
    let prose_follow = after.strip_prefix(',').unwrap_or(after);
    if !prose_follow.starts_with(char::is_whitespace) {
        return false;
    }
    let next = prose_follow.trim_start();
    if next.is_empty() || next.starts_with('#') {
        return false;
    }
    !token.is_empty()
        && token.bytes().all(|b| b.is_ascii_alphabetic())
        && !token.bytes().skip(1).any(|b| b.is_ascii_uppercase())
}

/// Where the `=` of a typed declaration is (`name: str = …`, `secret: string = …`), when
/// `at` is the `:` after a name.
fn typed(line: &str, at: usize, op: usize) -> Option<usize> {
    if op != 1 || line.as_bytes()[at] != b':' {
        return None;
    }
    let rest = &line[at + 1..];
    let ty = rest.trim_start();
    let type_len = ty.find(|c: char| {
        !(c.is_ascii_alphanumeric() || matches!(c, '_' | '.' | '[' | ']' | '|' | ' ' | ','))
    })?;
    let after = &ty[type_len..];
    (type_len > 0 && after.starts_with('=') && !after.starts_with("=="))
        .then(|| line.len() - after.len())
}

/// Whether the value starting at `at` is a literal: a quoted string; unquoted when written
/// shell-style or as YAML; a header's value up to its string's end; or a quoted fallback
/// after `getenv(`, `.get(`, `||`, `??` or ` or `.
fn value_after(
    line: &str,
    at: usize,
    shell: bool,
    name: &[String],
    (bare, header): (Bare, bool),
) -> bool {
    let rest = line[at.min(line.len())..].trim_start();
    // `API_KEY = ("abc" "def")`: a parenthesised string.
    let rest = match rest.strip_prefix('(').map(str::trim_start) {
        Some(inner) if inner.starts_with(['"', '\'']) => inner,
        _ => rest,
    };
    // A string prefix: `b"…"`, `r'…'`, `u"…"`, `f"…"`, `br"…"`, `rb'…'`.
    let rest = ["br", "rb", "b", "r", "u", "f"]
        .iter()
        .find_map(|p| rest.strip_prefix(p).filter(|r| r.starts_with(['"', '\''])))
        .unwrap_or(rest);
    let first = rest.chars().next();
    if header {
        let end = rest.find(['"', '\'']).unwrap_or(rest.len());
        return literal_value(&rest[..end], Some('"'), shell, name);
    }
    if let Some(q @ ('"' | '\'' | '`')) = first {
        let inner = &rest[1..];
        let end = inner.find(q).unwrap_or(inner.len());
        // `"Bearer " + token`, `"app%d" % pid`, `"-".join(…)`: an expression, not the
        // value. `"…".encode()` and `"…".strip()` still hold the literal.
        let after = inner[(end + 1).min(inner.len())..].trim_start();
        let builds = [".join(", ".format(", ".split(", ".replace("]
            .iter()
            .any(|m| after.starts_with(m));
        if after.starts_with(['+', '%', '[', '*']) || builds {
            return false;
        }
        return literal_value(&inner[..end], Some(q), shell, name);
    }
    // A literal fallback counts only after a lookup of the environment
    // (`os.getenv("PW", "…")`, `process.env.X || "…"`); a string inside any other call or
    // expression isn't the value.
    let fallback = [
        "os.getenv(",
        "getenv(",
        "os.environ",
        "environ.get(",
        "process.env",
        "ENV[",
        "ENV.fetch(",
        "System.getenv(",
    ]
    .iter()
    .any(|m| rest.starts_with(m));
    if fallback {
        let end = rest.find([';', '#']).unwrap_or(rest.len());
        return quoted_literals(&rest[..end])
            .last()
            .is_some_and(|(q, v)| literal_value(v, Some(*q), shell, name));
    }
    if bare != Bare::None && first.is_some() {
        let end = rest
            .find(|c: char| c.is_whitespace() || matches!(c, ',' | ')' | ';' | '}'))
            .unwrap_or(rest.len());
        let token = &rest[..end];
        if bare == Bare::Yaml && yaml_prose(token, &rest[end..]) {
            return false;
        }
        return literal_value(token, None, shell, name);
    }
    false
}

#[cfg(test)]
mod tests {
    use super::*;

    fn args(list: &[&str]) -> Vec<String> {
        list.iter().map(|s| (*s).to_owned()).collect()
    }

    #[test]
    fn a_wide_first_character_is_judged_not_split() {
        for a in ["—headless", "-€x", "“x”", "＄HOME", "日本語"] {
            assert!(!secret_in_args(&args(&[a])), "{a}");
            assert!(!secret_in_command(Some("npx"), &args(&[a])), "{a}");
            let _ = looks_secret(a);
        }
    }

    #[test]
    fn a_key_on_its_own_line_counts() {
        assert!(looks_secret(
            "notes\nghp_000000000000000000000000000000000000"
        ));
        assert!(looks_secret("a\tsk-test0000000000000000"));
        assert!(looks_secret("x\u{a0}sk-test0000000000000000"));
    }

    // Every value here is made up and only shaped like the real formats.
    #[test]
    fn known_shapes_are_secret() {
        for v in [
            "sk-test0000000000000000",
            "ghp_000000000000000000000000000000000000",
            "github_pat_00000000000000000000",
            "xoxb-0000000000-000000000000",
            "AKIA0000000000000000",
            "key-00000000000000000000",
            "Bearer abc",
            "https://me:hunter2@example.invalid/x",
            "{secret:github}",
            "Zx8Qw3Lp0Rt7Yv2Nm5Kb9Hc4",
            "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6",
            "--token=ghp_000000000000000000000000000000000000",
            // Headers, judged by the name.
            "x-api-key: sk-ant-api00-000000000000",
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
            "token:ghp_000000000000000000000000000000000000",
            "/home/u/keys/sk-test0000000000000000.txt",
            // A base64 key can start with `/`.
            "/K7MDENGbPxRfiCYEXAMPLEKEYwJalrXUtnFEMIab",
            "/abc+def/ghiJKL012mnoPQR345stu=",
            "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAabc\n-----END RSA PRIVATE KEY-----",
            "Password = hunter2",
            "k3j4h5g6f7d8s9a0q1w2e3r4",
        ] {
            assert!(looks_secret(v), "{v}");
        }
    }

    #[test]
    fn ordinary_values_are_not() {
        for v in [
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
        ] {
            assert!(!looks_secret(v), "{v}");
        }
    }

    #[test]
    fn masked_args_keep_the_shape() {
        assert_eq!(
            mask_args(&args(&[
                "mcp",
                "--api-key",
                "abc",
                "--token=xyz",
                "--token=",
                "--port",
                "80",
                "-k",
                "abc"
            ])),
            [
                "mcp",
                "--api-key",
                HIDDEN,
                "--token=••••",
                "--token=",
                "--port",
                "80",
                "-k",
                HIDDEN
            ]
        );
    }

    /// Real servers and flags that hold no key: none may be refused.
    #[test]
    fn real_servers_pass() {
        let cases: &[(&str, &[&str])] = &[
            (
                "npx",
                &[
                    "-y",
                    "@modelcontextprotocol/server-filesystem",
                    "~/Documents",
                ],
            ),
            ("uvx", &["mcp-server-git", "--repository", "~/code/x"]),
            (
                "docker",
                &[
                    "run",
                    "-i",
                    "--rm",
                    "-e",
                    "GITHUB_PERSONAL_ACCESS_TOKEN",
                    "ghcr.io/x/y@sha256:0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f9",
                ],
            ),
            (
                "npx",
                &[
                    "@playwright/mcp@latest",
                    "--cdp-endpoint",
                    "http://127.0.0.1:9222",
                ],
            ),
            ("node", &["/usr/lib/x/server.js"]),
            (
                "npx",
                &[
                    "-p",
                    "@modelcontextprotocol/server-everything",
                    "mcp-server-everything",
                ],
            ),
            ("uvx", &["-p", "3.12", "mcp-server-x"]),
            ("docker", &["run", "-i", "--rm", "-p", "8080:8080", "img"]),
            ("x", &["--keyboard-layout", "us"]),
            ("x", &["--auth", "none"]),
            ("x", &["--session", "default"]),
            ("x", &["--design", "y"]),
            ("x", &["--cookies-from-browser", "chrome"]),
            ("npx", &["x", "--oauth-callback-port", "3334"]),
            (
                "npx",
                &["x", "--workspace", "0f8fad5b-d9cb-469f-a165-70867728950e"],
            ),
            (
                "uvx",
                &[
                    "--from",
                    "git+https://github.com/org/repo@0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d",
                    "srv",
                ],
            ),
            ("x", &["--passive"]),
            ("uvx", &["mcp-server-fetch", "--user-agent=MyAgent/1.0"]),
        ];
        for (command, list) in cases {
            assert!(
                !secret_in_command(Some(command), &args(list)),
                "{command} {list:?}"
            );
        }
        for (name, value) in [
            ("GIT_AUTHOR_NAME", "Mixtape Bot"),
            ("NODE_TLS_REJECT_UNAUTHORIZED", "0"),
            ("AWS_PROFILE", "default"),
            ("KUBECONFIG", "~/.kube/config"),
        ] {
            assert!(!secret_env(name, value), "{name}");
        }
    }

    #[test]
    fn attached_and_scoped_values() {
        for a in [
            &["-k=abc123"][..],
            &["-kabc123"],
            &["-pabc123"],
            &["-uadmin:hunter2"],
            &["--user=admin:hunter2"],
            &["--auth", "Zx8Qw3Lp"],
            &["--api-key", "ABCD1234EFGH5678IJKL90"],
            &["--license-key", "0f8fad5b-d9cb-469f-a165-70867728950e"],
            &["-H", "Authorization:   Bearer", "abc"],
        ] {
            assert!(secret_in_args(&args(a)), "{a:?}");
        }
        // `-p` is a password for a database client, not for npx.
        assert!(secret_in_command(Some("mysql"), &args(&["-p", "hunter2"])));
        assert!(!secret_in_command(
            Some("/usr/bin/npx"),
            &args(&["-p", "hunter2"])
        ));
        assert!(!secret_in_args(&args(&["-p3000"])));
        assert_eq!(
            mask_args(&args(&["-kabc123", "--user=admin:pw", "--token="])),
            ["-k••••", "--user=••••", "--token="]
        );
        assert!(secret_env(
            "API_TOKEN",
            "0f8fad5b-d9cb-469f-a165-70867728950e"
        ));
        assert!(!looks_secret("0f8fad5b-d9cb-469f-a165-70867728950e"));
        // Under a credential name, a key that starts with `/` isn't a path.
        assert!(secret_env(
            "AWS_SECRET_ACCESS_KEY",
            "/K7MDENG/bPxRfiCY/EXAMPLEKEY/wJalrXUtnF"
        ));
        assert!(secret_env("DB_PASSWORD", "/hunter2"));
        assert!(secret_in_args(&args(&["--password", "/hunter2"])));
        assert!(!secret_env("DB_PASSWORD_FILE", "/run/secrets/db"));
    }

    #[test]
    fn env_by_name_and_value() {
        assert!(secret_env("GITHUB_TOKEN", "abc"));
        assert!(secret_env("OPENAI_API_KEY", "x"));
        assert!(secret_env("DB_PW", "hunter2"));
        assert!(secret_env("MY_CREDS", "hunter2"));
        assert!(secret_env("HEADERS", "x"));
        assert!(secret_env(
            "PLAIN",
            "ghp_000000000000000000000000000000000000"
        ));
        assert!(
            secret_env("QWxhZGRpbjpvcGVuIHNlc2FtZQ", ""),
            "a key pasted as a name"
        );
        assert!(
            key_like_name("QWxhZGRpbjpvcGVuIHNlcmFtZQ"),
            "mixed case, no digit"
        );
        assert!(!key_like_name("CUA_TELEMETRY_ENABLED"));
        assert!(!key_like_name("Path"));
        assert!(!secret_env("API_KEY_FILE", "~/.config/key.pem"));
        assert!(secret_env(
            "AWS_SECRET_ACCESS_KEY",
            "/K7MDENG/bPxRfiCYEXAMPLEKEYwJalrXUtnFEMIab"
        ));
        assert!(!secret_env("KEY_FILE", "/etc/ssl/private/server.pem"));
        assert!(!secret_env("TOKEN_LIMIT", ""));
        assert!(!secret_env("CUA_TELEMETRY_ENABLED", "0"));
        assert!(!secret_env("LEVEL", "info"));
    }

    #[test]
    fn flags_and_their_values() {
        for a in [
            &["--api-key", "abc123"][..],
            &["--token=abc123"],
            &["-H", "Authorization: Bearer abc"],
            &["-H", "x-api-key: abc"],
            &["-k", "abc123"],
            &["-p", "hunter2"],
            &["--key-file-contents", "abc"],
            &["--password", "48213977"],
            &["-u", "admin:hunter2"],
            &["-H", "Authorization: Bearer", "abc"],
            &["Bearer", "abc"],
            &["--api-key", "/K7MDENGbPxRfiCYEXAMPLEKEYwJalrXUtnFEMIab"],
        ] {
            assert!(secret_in_args(&args(a)), "{a:?}");
        }
        for a in [
            &["--api-key-file", "~/k.pem"][..],
            &["mcp", "--cdp-endpoint", "http://127.0.0.1:9222"],
            &["--auth", "--verbose"],
            &["--port", "9222"],
            &["-p", "9222"],
            &["-u", "admin"],
            &["--key-file", "/etc/ssl/private/server.pem"],
            &["--stdio"],
        ] {
            assert!(!secret_in_args(&args(a)), "{a:?}");
        }
    }
    /// Keys as they sit in scripts are found; ordinary code isn't taken for one.
    #[test]
    fn a_scripts_secrets_are_found_and_its_code_is_not() {
        // Built here, so no token-shaped literal sits in the source.
        let webhook = format!(
            "URL = \"https://hooks.slack.com/{}/T0000/B0000/XXXXXXXXXXXXXXXXXXXXXXXX\"\n",
            "services"
        );
        let slack = format!(
            "const token = '{}-123456789012-1234567890123-AbCdEfGhIjKlMnOpQrStUvWx';\n",
            "xoxb"
        );
        let secrets: Vec<&str> = vec![
            "import os\nAPI_KEY = \"abc123def456\"\n",
            "PASSWORD = 'hunter2hunter2'\n",
            webhook.as_str(),
            "aws_secret_access_key = \"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\"\n",
            "cfg = {\"api_key\":\"sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789\"}\n",
            "cfg = {\"token\": \"ghp_abcdefghijklmnop1234567890\"}\n",
            "#!/bin/sh\nexport OPENAI_API_KEY=sk-proj-abc\n",
            "#!/bin/sh\ncurl https://user:s3cretpw@example.com/x\n",
            "\theaders['Authorization'] = 'Bearer abcdef'\n",
            slack.as_str(),
            "KEY = '''-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA/x+y\n-----END RSA PRIVATE KEY-----'''\n",
            "BOT = \"123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw\"\n",
            "#!/bin/sh\ncurl -s -H \"Authorization: Bearer ghp_abcdefghijklmnop1234567890\" https://x\n",
            "aws_access_key_id: AKIAIOSFODNN7EXAMPLE\n",
        ];
        for text in &secrets {
            assert!(secret_in_script(text), "missed: {text:?}");
        }
        assert!(secret_in_script("github_pat = \"x9y8z7w6v5\"\n"));
        // A `$` that isn't an expansion is part of the password.
        assert!(secret_in_script("password = \"Pa$$w0rd!23\"\n"));
        assert!(secret_in_script("db_pass = 'Summer2024$'\n"));
        assert!(secret_in_script("#!/bin/sh\nDB_PASSWORD='Pa$word99'\n"));
        // In a shell script, `$name` in double quotes is an expansion.
        assert!(!secret_in_script("#!/bin/sh\nDB_PASSWORD=\"$PREFIX-99\"\n"));
        assert_eq!(
            secret_line("import os\n\nAPI_KEY = \"abc123def456\"\n"),
            Some(3)
        );
        assert_eq!(
            secret_line("x = 1\nKEY = \"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKC\n\"\n"),
            Some(2)
        );
        assert_eq!(secret_line("print(1)\n"), None);
        let ordinary = [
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
            // From a real hook script: a pattern, not a personal access token.
            "    scoped=0; pat=\"(@[^/\\\"]+/)?$base\"\n",
            "PATTERN=\"(?i)^ab[0-9]{4}$\"\n",
            "token_re = \"^[A-Za-z0-9_]{20,}$\"\n",
        ];
        for text in ordinary {
            assert!(!secret_in_script(text), "flagged: {text:?}");
        }
    }

    /// The newer prefixes: each fake key is found in a script, in a markdown note and as
    /// an MCP value, and words that only begin the same way are not. Built here, so no
    /// key-shaped literal sits in the source.
    #[test]
    fn newer_key_prefixes_are_found_and_lookalike_words_are_not() {
        let rest = "Q7xK2mP9vR4tY8wZ3nB6cF1hJ5";
        let age = format!(
            "AGE-SECRET-KEY-1{}",
            "QZ7X3KP9M2VR8TY4WN6CF1HJ5QZ7X3KP9M2VR8TY4WN6CF1HJ5QZ7XA"
        );
        let age_pq = format!(
            "AGE-SECRET-KEY-PQ-1{}",
            "QZ7X3KP9M2VR8TY4WN6CF1HJ5QZ7X3KP9M2VR8TY4WN6CF1HJ5QZ7XA"
        );
        let tailscale = format!("tskey-auth-kTEST1CNTRL-{rest}");
        let mut keys = vec![age.clone(), age_pq.clone(), tailscale.clone()];
        for prefix in [
            "whsec_", "SG.", "gsk_", "xai-", "r8_", "pypi-AgE", "dop_v1_", "lin_api_", "ntn_",
            "sbp_", "shpat_",
        ] {
            keys.push(format!("{prefix}{rest}"));
        }
        for key in &keys {
            assert!(
                secret_in_script(&format!("#!/bin/sh\nexec tool --login {key}\n")),
                "missed in a script: {key}"
            );
            assert_eq!(
                secret_line(&format!("# Note\n\nThe key is {key} for now.\n")),
                Some(3),
                "missed in a note: {key}"
            );
            assert!(looks_secret(key), "missed as a value: {key}");
        }
        // The keystore's own identity file (classical X25519 and hybrid PQ), as `age-keygen` writes it.
        let identity = format!("# created: 2026-01-01T00:00:00Z\n# public key: age1xyz\n{age}\n");
        assert_eq!(secret_line(&identity), Some(3));
        let pq_identity =
            format!("# created: 2026-01-01T00:00:00Z\n# public key: age1pq1xyz\n{age_pq}\n");
        assert_eq!(secret_line(&pq_identity), Some(3));
        assert!(looks_secret(&tailscale));
        for prose in [
            "Publish with the pypi-release-workflow from the docs.\n",
            "Run tskey-rotation weekly.\n",
            "See the xai-integration-guide page.\n",
        ] {
            assert_eq!(secret_line(prose), None, "flagged: {prose}");
        }
    }

    #[test]
    fn system_paths_in_flags_and_env_values_are_not_flagged_as_secrets() {
        let mac_tmp = "/var/folders/_v/mv538smd58d3jsq7vq9k4t100000gn/T/tmp.abc123/mcp";
        assert!(!looks_secret(mac_tmp));
        assert!(!looks_secret(&format!("--root={mac_tmp}")));
        assert!(!secret_env(
            "NODE_OPTIONS",
            &format!("--require {mac_tmp}/x.js")
        ));
        assert!(!looks_secret(
            "--bin=/nix/store/0123456789abcdefghij1234567890ab-pkg/bin/mcp"
        ));
        // Explicit key shapes inside a path or non-path flag values are still caught.
        assert!(looks_secret(&format!(
            "--root={mac_tmp}/sk-1234567890abcdef1234"
        )));
        assert!(looks_secret("--root=a1b2c3d4e5f6g7h8i9j0k1l2m3n4"));
        assert!(secret_env(
            "NODE_OPTIONS",
            &format!("--require {mac_tmp}/x.js --flag=a1b2c3d4e5f6g7h8i9j0k1l2")
        ));
    }

    #[test]
    fn bearer_prose_and_env_names_are_not_secrets_while_real_tokens_are() {
        for benign in [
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
        ] {
            assert!(!secret_in_script(benign), "false positive: {benign:?}");
        }
        for real in [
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
        ] {
            assert!(
                secret_in_script(real),
                "missed real bearer secret: {real:?}"
            );
        }
    }

    #[test]
    fn yaml_in_markdown_prose_is_not_secret_while_real_yaml_secrets_are() {
        for prose in [
            "- CUA_VNC_PASSWORD: Password for VNC\n",
            "- API_KEY: Required to call the API\n",
            "API_KEY: Required to call the API\n",
            "  - DB_PASSWORD: Optional, defaults to local socket\n",
            "- AUTH_TOKEN: Automatically refreshed on startup\n",
        ] {
            assert!(!secret_in_script(prose), "false positive: {prose:?}");
        }
        for real in [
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
        ] {
            assert!(secret_in_script(real), "missed real secret: {real:?}");
        }
    }

    #[test]
    fn git_shas_are_not_secrets_while_real_tokens_and_hex_keys_are() {
        let sha = "42747ffd1ee1b47b6d7ca676f8d47030a25246e7";
        for name in [
            "REF_TOKEN",
            "GIT_REV_KEY",
            "REVISION_SECRET",
            "HEAD_TOKEN",
            "TREE_KEY",
            "BLOB_SECRET",
            "OID_TOKEN",
        ] {
            let line = format!("{name} = \"{sha}\"\n");
            assert!(!secret_in_script(&line), "false positive: {line:?}");
        }
        for bot_fp in [
            format!("20261209:{sha}\n"),
            "1700000000:a1b2c3d4e5f67890a1b2c3d4e5f67890a1b2c3d4\n".to_owned(),
        ] {
            assert!(!secret_in_script(&bot_fp), "false positive: {bot_fp:?}");
        }
        for digest in [
            format!("sha1:{sha}"),
            format!("git:{sha}"),
            format!("commit:{sha}"),
            format!("SHA1:{sha}"),
        ] {
            assert!(!looks_secret(&digest), "false positive: {digest:?}");
        }
        // Real Telegram bot tokens, non-ID hex keys, and prefixed non-hex keys still trigger.
        assert!(secret_in_script(
            "BOT = \"123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw\"\n"
        ));
        assert!(secret_in_script(
            "BOT = \"123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw12345\"\n"
        ));
        assert!(secret_in_script(&format!("API_KEY = \"{sha}\"\n")));
        assert!(looks_secret(sha));
        assert!(looks_secret("git:sk-ant-api03-abcdefGHIJKL0123456789-xyz"));
        assert!(looks_secret(
            "commit:ghp_000000000000000000000000000000000000"
        ));
    }
}
