//! Reads `mcp.toml` (the shapes and rules are `mixtape_core::catalog::mcp`'s). Shared by the
//! hub's catalog and mxtp, so both judge a server the same way.

use std::collections::BTreeSet;
use std::path::{Path, PathBuf};

use mixtape_core::release::remote_key;

use mixtape_core::catalog::mcp::{GatewayMode, LocalServer, MCP_VERSION, McpError, McpServerDef};
use mixtape_core::catalog::mcp_gateway::{GatewayDef, GatewayServer};
use mixtape_core::catalog::secret::looks_secret;

/// Puts `…` in place of every value of `table` (strings, numbers and dates), every quoted
/// part that isn't a plain field name, and every secret-looking word in a parser's message,
/// so a problem never repeats what the file holds: the toml crate's messages can quote the
/// value they choked on.
fn scrub(message: &str, table: &toml::Value) -> String {
    fn scalars(v: &toml::Value, out: &mut Vec<String>) {
        match v {
            toml::Value::String(s) => out.push(s.clone()),
            toml::Value::Integer(i) => out.push(i.to_string()),
            toml::Value::Float(f) => out.extend([f.to_string(), v.to_string()]),
            toml::Value::Datetime(d) => out.push(d.to_string()),
            toml::Value::Boolean(_) => {}
            toml::Value::Array(a) => a.iter().for_each(|x| scalars(x, out)),
            toml::Value::Table(t) => t.values().for_each(|x| scalars(x, out)),
        }
    }
    let mut values = Vec::new();
    scalars(table, &mut values);
    // Longest first, so a value inside another is replaced as part of the longer one.
    values.sort_by_key(|v| std::cmp::Reverse(v.len()));
    let mut out = message.to_owned();
    for v in values.iter().filter(|v| v.len() >= 3) {
        out = out.replace(v.as_str(), "…");
    }
    // Inside backticks only a field name stays (`argz`, `command`).
    let out: String = out
        .split('`')
        .enumerate()
        .map(|(i, part)| {
            let field = !part.is_empty()
                && part.len() <= 32
                && part.chars().all(|c| c.is_ascii_lowercase() || c == '_');
            if i % 2 == 1 && !field && part != "…" {
                "…"
            } else {
                part
            }
        })
        .collect::<Vec<_>>()
        .join("`");
    out.split(' ')
        .map(|w| {
            if looks_secret(w.trim_matches(|c: char| "\"'`,;()".contains(c))) {
                "…"
            } else {
                w
            }
        })
        .collect::<Vec<_>>()
        .join(" ")
}

/// Where the file stops being TOML, without the text there (it may be a key).
fn at_line(text: &str, span: Option<std::ops::Range<usize>>) -> String {
    let at = span.map_or(0, |s| s.start).min(text.len());
    let before = &text[..text.floor_char_boundary(at)];
    let line = before.matches('\n').count() + 1;
    let column = before.rsplit('\n').next().map_or(0, |l| l.chars().count()) + 1;
    format!("not valid TOML at line {line}, column {column}")
}

/// A server's name as it may be shown: a name that itself looks like a key isn't.
fn shown_name(name: &str) -> String {
    if looks_secret(name) {
        "(a name that looks like a key)".to_owned()
    } else {
        name.to_owned()
    }
}

/// What `mcp.toml` gave.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct McpList {
    /// How `mxtp` exposes gateway servers to harnesses (`per-server` or `unified`).
    pub gateway_mode: GatewayMode,
    /// Local servers: each machine starts them itself.
    pub servers: Vec<LocalServer>,
    /// Hub and remote servers: agents reach them through the hub's gateway.
    pub gateway: Vec<GatewayServer>,
    /// Names of the servers that were skipped (a name that isn't a slug is kept as
    /// written), so a reader can leave what it set up for them before alone.
    pub skipped: BTreeSet<String>,
    /// `(server name or "" for the whole file, message)`.
    pub problems: Vec<(String, String)>,
}

/// The whole file can't be used: not TOML, a key Mixtape doesn't know, or another version.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{0}")]
pub struct McpFileError(pub String);

/// Parses `mcp.toml`. Each server is checked on its own: a bad one is listed in
/// `skipped` and `problems`, and the rest still count.
///
/// # Errors
/// The file as a whole isn't usable.
pub fn parse_mcp(text: &str) -> Result<McpList, McpFileError> {
    let table: toml::Table =
        toml::from_str(text).map_err(|e| McpFileError(at_line(text, e.span())))?;
    if let Some(key) = table
        .keys()
        .find(|k| *k != "version" && *k != "servers" && *k != "gateway_mode")
    {
        return Err(McpFileError(format!(
            "unknown key `{}`; expected `version`, `gateway_mode` and `servers`",
            shown_name(key)
        )));
    }
    match table.get("version") {
        Some(toml::Value::Integer(MCP_VERSION)) => {}
        Some(_) => {
            return Err(McpFileError(format!(
                "this version isn't one this Mixtape reads (expected {MCP_VERSION})"
            )));
        }
        None => return Err(McpFileError("`version = 1` is missing".to_owned())),
    }
    let gateway_mode = match table.get("gateway_mode") {
        None => GatewayMode::PerServer,
        Some(toml::Value::String(s)) if s == "per-server" => GatewayMode::PerServer,
        Some(toml::Value::String(s)) if s == "unified" => GatewayMode::Unified,
        Some(_) => {
            return Err(McpFileError(
                "`gateway_mode` must be `\"per-server\"` or `\"unified\"`".to_owned(),
            ));
        }
    };
    let mut out = McpList {
        gateway_mode,
        ..McpList::default()
    };
    let servers = match table.get("servers") {
        None => return Ok(out),
        Some(toml::Value::Table(t)) => t,
        Some(_) => return Err(McpFileError("`servers` must be a table".to_owned())),
    };
    for (name, value) in servers {
        match server(name, value) {
            Ok(Server::Local(s)) => out.servers.push(s),
            Ok(Server::Gateway(s)) => out.gateway.push(s),
            Err(e) => {
                out.skipped.insert(name.clone());
                // Mixtape's own messages name fields, never values; a parser's may quote one.
                let message = match e {
                    McpError::Invalid(m) => scrub(&m, value),
                    other @ McpError::Secret(_) => other.to_string(),
                };
                out.problems.push((shown_name(name), message));
            }
        }
    }
    Ok(out)
}

enum Server {
    Local(LocalServer),
    Gateway(GatewayServer),
}

/// The parser's type errors quote the value; say what is wrong without it.
fn type_error(e: &toml::de::Error) -> McpError {
    let m = e.message();
    McpError::Invalid(
        if m.starts_with("invalid type") || m.starts_with("invalid value") {
            "a setting has the wrong type (text, a list or a table where another belongs)"
                .to_owned()
        } else {
            m.to_owned()
        },
    )
}

fn server(name: &str, value: &toml::Value) -> Result<Server, McpError> {
    let Some(table) = value.as_table() else {
        return Err(McpError::Invalid("must be a table".to_owned()));
    };
    if matches!(
        table.get("kind").and_then(toml::Value::as_str),
        Some("hub" | "remote")
    ) {
        let def: GatewayDef = value
            .clone()
            .try_into()
            .map_err(|e: toml::de::Error| type_error(&e))?;
        return GatewayServer::new(name, def).map(Server::Gateway);
    }
    let def: McpServerDef = value
        .clone()
        .try_into()
        .map_err(|e: toml::de::Error| type_error(&e))?;
    LocalServer::new(name, def).map(Server::Local)
}

/// What a server may not run files from: files that live in a checkout of the knowledge
/// or public skills repo (decided by the checkout's remote, whatever the folder is
/// called), and, as a cheap first pass, the folders known by name.
#[derive(Clone, Debug, Default)]
pub struct Unpinned {
    roots: Vec<PathBuf>,
    /// [`remote_key`]s of the knowledge and public skills repos.
    remotes: Vec<String>,
}

impl Unpinned {
    /// `roots` are folders known to hold the repos; `remotes` the repos' remotes.
    #[must_use]
    pub fn new(roots: Vec<PathBuf>, remotes: impl IntoIterator<Item = String>) -> Self {
        Self {
            roots,
            remotes: remotes
                .into_iter()
                .map(|r| remote_key(&r))
                .filter(|k| !k.is_empty())
                .collect(),
        }
    }

    /// As the hub knows it: its own checkouts (and their remotes), the knowledge folder by
    /// its usual name, and where mxtp keeps its copies on a machine.
    #[must_use]
    pub fn for_hub(sources: &crate::Sources) -> Self {
        let mut roots = vec![
            sources.knowledge.clone(),
            sources.home.join("Knowledge"),
            sources.home.join(".local/share/mixtape/sources"),
        ];
        let mut remotes = crate::gitconfig::remotes(&sources.knowledge);
        if let Some(p) = &sources.public_skills {
            roots.push(p.clone());
            remotes.extend(crate::gitconfig::remotes(p));
        }
        Self::new(roots, remotes)
    }

    /// Whether any of `paths` is unpinned: inside a known folder, or inside a checkout
    /// whose remote is one of the repos'. Every existing folder above a path (links
    /// followed) is looked at.
    #[must_use]
    pub fn holds(&self, paths: &[String]) -> bool {
        if runs_from(paths, &self.roots) {
            return true;
        }
        if self.remotes.is_empty() {
            return false;
        }
        let mut seen = std::collections::BTreeMap::new();
        paths.iter().any(|p| {
            let p = Path::new(p);
            [p.to_path_buf(), resolved(p)].iter().any(|p| {
                p.ancestors().any(|dir| {
                    *seen.entry(dir.to_path_buf()).or_insert_with(|| {
                        crate::gitconfig::remotes(dir)
                            .iter()
                            .any(|r| self.remotes.contains(&remote_key(r)))
                    })
                })
            })
        })
    }
}

/// Whether any of `paths` lies in one of `roots`. Case doesn't count (a file system may not
/// tell `Knowledge` from `knowledge`), and links are followed as far as a path exists, so
/// a link elsewhere that leads into a root counts as inside it.
#[must_use]
pub fn runs_from(paths: &[String], roots: &[PathBuf]) -> bool {
    let roots: Vec<String> = roots
        .iter()
        .flat_map(|r| [folded(r), folded(&resolved(r))])
        .collect();
    paths.iter().any(|p| {
        let p = Path::new(p);
        [folded(p), folded(&resolved(p))].iter().any(|p| {
            roots
                .iter()
                .any(|r| p == r || p.starts_with(&format!("{r}/")))
        })
    })
}

/// `path` with its longest existing part resolved (links followed) and the rest kept.
fn resolved(path: &Path) -> PathBuf {
    let mut rest = Vec::new();
    let mut at = path;
    loop {
        if let Ok(real) = std::fs::canonicalize(at) {
            return rest.iter().rev().fold(real, |p, part| p.join(part));
        }
        match (at.file_name(), at.parent()) {
            (Some(name), Some(parent)) => {
                rest.push(name);
                at = parent;
            }
            _ => return path.to_path_buf(),
        }
    }
}

/// A path written one way: `.` and repeated `/` dropped, no trailing `/`, lower case.
fn folded(path: &Path) -> String {
    let p: PathBuf = path.components().collect();
    p.to_string_lossy().to_lowercase()
}

#[cfg(test)]
mod tests {
    use mixtape_core::kernel::HarnessKind;

    use super::*;

    const GOOD: &str = r#"
version = 1
[servers.cua-driver]
kind = "local"
command = "~/.local/bin/cua-driver"
args = ["mcp"]
env = { CUA_TELEMETRY_ENABLED = "0" }
requires = ["~/.local/bin/cua-driver"]
harnesses = { only = ["claude-code", "codex"] }
description = "Desktop automation"

[servers.Bad_Name]
kind = "local"
command = "x"

[servers.later]
kind = "hub"
url = "https://example.invalid/mcp"

[servers.leaky]
kind = "local"
command = "x"
env = { TOKEN = "{secret:github}" }

[servers.typo]
kind = "local"
command = "x"
argz = ["y"]
"#;

    #[test]
    fn good_servers_apply_and_bad_ones_are_reported() {
        let list = parse_mcp(GOOD).unwrap();
        assert_eq!(list.servers.len(), 1);
        let s = &list.servers[0];
        assert_eq!(s.name.as_str(), "cua-driver");
        assert_eq!(s.args, ["mcp"]);
        assert!(s.wants(HarnessKind::Codex) && !s.wants(HarnessKind::Pi));
        assert_eq!(
            list.skipped.iter().map(String::as_str).collect::<Vec<_>>(),
            ["Bad_Name", "later", "leaky", "typo"]
        );
        let msg = |n: &str| {
            list.problems
                .iter()
                .find(|(name, _)| name == n)
                .map(|(_, m)| m.clone())
                .unwrap()
        };
        assert!(
            msg("later").contains("`url` is only for servers reached by URL"),
            "{}",
            msg("later")
        );
        assert!(
            msg("leaky").contains("env TOKEN: This looks like a key or token,"),
            "{}",
            msg("leaky")
        );
        assert!(msg("typo").contains("argz"), "{}", msg("typo"));
        assert!(msg("Bad_Name").contains("its name must be lowercase"));
    }

    /// Made-up values shaped like credentials; none is real.
    const FAKE: [&str; 4] = [
        "ghp_000000000000000000000000000000000000",
        "made-up-password-value",
        "Zx8Qw3Lp0Rt7Yv2Nm5Kb9Hc4",
        "sk-test0000000000000000",
    ];

    #[test]
    fn no_problem_ever_repeats_a_value() {
        let text = format!(
            r#"version = 1
[servers.a]
kind = "local"
command = "x"
args = "{0}"

[servers.b]
kind = "local"
command = "x"
env = {{ GITHUB_TOKEN = "{1}" }}

[servers.c]
kind = "local"
command = "x"
args = ["--api-key", "{2}"]

[servers.d]
kind = "local"
command = "x"
timeout = "{3}"
"#,
            FAKE[0], FAKE[1], FAKE[2], FAKE[3]
        );
        let list = parse_mcp(&text).unwrap();
        assert_eq!(list.servers.len(), 0);
        assert_eq!(list.problems.len(), 4, "{:?}", list.problems);
        for (name, message) in &list.problems {
            for v in FAKE {
                assert!(
                    !message.contains(v) && !name.contains(v),
                    "{name}: {message}"
                );
            }
        }
        let broken = format!("version = 1\nservers = {{ a = {} }}\n", FAKE[0]);
        let e = parse_mcp(&broken).unwrap_err().to_string();
        assert!(!e.contains(FAKE[0]), "{e}");
        assert!(e.starts_with("not valid TOML at line 2, column"), "{e}");
    }

    #[test]
    fn keys_in_comments_and_broken_files_count() {
        let fake = "ghp_000000000000000000000000000000000000";
        for text in [
            format!("version = 1\n# env = {{ GITHUB_TOKEN = \"{fake}\" }}\n"),
            "version = 1\n[servers.a] # token: abc123\nkind = \"local\"\ncommand = \"x\"\n".to_owned(),
            "version = 1\n# args = [\"--api-key\", \"abc123\"]\n".to_owned(),
            "version = 1\n[servers.a]\nkind = \"local\"\ncommand = \"x\"\nargs = [\"--token\", \"abc123\"\n".to_owned(),
            "version = 1\n[servers.a]\ncommand = \"mysql\"\nargs = [\"-p\", \"hunter2\"]\n".to_owned(),
        ] {
            assert!(holds_key(&text), "{text}");
        }
        for text in [
            "version = 1\n# no keys: they stay on their machine\n[servers.a]\nkind = \"local\" # runs here\ncommand = \"npx\"\nargs = [\"-p\", \"pkg\", \"bin\"]\n",
            "version = 1\n[servers.a]\ncommand = \"x\" # see \"#notes\"\ndescription = \"a # b\"\n",
        ] {
            assert!(!holds_key(text), "{text}");
        }
    }

    #[test]
    fn numbers_are_never_repeated_and_count_as_keys_under_a_credential_name() {
        // Made-up numbers in places a password or PIN would go.
        let text = "version = 1\n[servers.a]\nkind = \"local\"\ncommand = \"x\"\nenv = { DB_PASSWORD = 48213977 }\n\n[servers.b]\nkind = \"local\"\ncommand = \"x\"\nargs = [\"--pin\", 731904]\n\n[servers.c]\nkind = \"local\"\ncommand = \"x\"\ntimeout = 2026-11-29T10:00:00Z\n";
        let list = parse_mcp(text).unwrap();
        assert_eq!(list.problems.len(), 3, "{:?}", list.problems);
        // A type error is said in fixed words, naming no value.
        assert!(
            list.problems
                .iter()
                .take(2)
                .all(|(_, m)| m.contains("a setting has the wrong type")),
            "{:?}",
            list.problems
        );
        for (_, message) in &list.problems {
            for v in ["48213977", "731904", "2026-11-29"] {
                assert!(!message.contains(v), "{message}");
            }
        }
        assert!(holds_key(
            "version = 1\n[servers.a]\ncommand = \"x\"\nenv = { DB_PASSWORD = 48213977 }\n"
        ));
        assert!(holds_key(
            "version = 1\n[servers.a]\ncommand = \"x\"\nargs = [\"--password\", 48213977]\n"
        ));
        assert!(!holds_key(
            "version = 1\n[servers.a]\ncommand = \"x\"\nargs = [\"--port\", 9222]\n"
        ));
    }

    #[test]
    fn the_whole_file_is_refused_when_its_frame_is_wrong() {
        for text in [
            "servers = {}",
            "version = 2",
            "version = 1\nserver = {}",
            "version = 1\nservers = 3",
            "not toml",
        ] {
            assert!(parse_mcp(text).is_err(), "{text}");
        }
        assert_eq!(parse_mcp("version = 1").unwrap(), McpList::default());
    }
}

/// Whether `mcp.toml`'s text holds anything that looks like a key or token, in any server
/// (gateway kinds and broken ones included), anywhere else in the file, or in a comment. A
/// file that isn't TOML is judged line by line, and its quoted strings as one command line
/// (so `["--token", "abc123"` still counts).
#[must_use]
pub fn holds_key(text: &str) -> bool {
    use mixtape_core::catalog::secret::{
        secret_env, secret_in_args, secret_in_command, secret_name,
    };
    /// A string or a number as text (a PIN or password can be written as a number).
    fn plain(v: &toml::Value) -> Option<String> {
        match v {
            toml::Value::String(s) => Some(s.clone()),
            toml::Value::Integer(_) | toml::Value::Float(_) => Some(v.to_string()),
            _ => None,
        }
    }
    /// A whole `{secret:<name>}` value names a key in the hub's keystore; it isn't one.
    fn reference(s: &str) -> bool {
        mixtape_core::catalog::mcp_gateway::secret_ref(s).is_some()
    }
    /// Where a table sits: the file itself, `servers`, one server, or deeper.
    #[derive(Clone, Copy, PartialEq, Eq)]
    enum At {
        File,
        Servers,
        Server,
        Inside,
    }
    fn walk(v: &toml::Value, command: Option<&str>, at: At) -> bool {
        match v {
            toml::Value::String(s) => !reference(s) && looks_secret(s),
            toml::Value::Array(a) => {
                let args: Vec<String> = a.iter().filter_map(plain).collect();
                secret_in_command(command, &args) || a.iter().any(|x| walk(x, None, At::Inside))
            }
            toml::Value::Table(t) => {
                let command = t.get("command").and_then(toml::Value::as_str);
                // A remote server's own `key` and `header` name a keystore entry and a
                // header; nowhere else does that hold.
                let remote = at == At::Server
                    && t.get("kind").and_then(toml::Value::as_str) == Some("remote");
                t.iter().any(|(k, v)| {
                    let named = remote
                        && match k.as_str() {
                            "auth" => v.as_str() == Some("oauth2"),
                            "key" | "oauth_client_secret" => v.as_str().is_some_and(|n| {
                                mixtape_core::catalog::mcp_gateway::valid_key_name(n)
                                    && !looks_secret(n)
                            }),
                            "header" => v.as_str().is_some_and(|h| {
                                h.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-')
                                    && !looks_secret(h)
                            }),
                            "oauth_token_url" => v.as_str().is_some_and(safe_oauth_token_url),
                            _ => false,
                        };
                    let next = match (at, k.as_str()) {
                        (At::File, "servers") => At::Servers,
                        (At::Servers, _) => At::Server,
                        _ => At::Inside,
                    };
                    !named
                        && (looks_secret(k)
                            || v.as_str()
                                .is_some_and(|s| !reference(s) && secret_env(k, s))
                            || (v.is_integer() || v.is_float()) && secret_name(k)
                            || match v {
                                // `-p` is read by the command its arguments go to.
                                toml::Value::Array(_) if k == "args" => walk(v, command, next),
                                _ => walk(v, None, next),
                            })
                })
            }
            _ => false,
        }
    }
    let in_comments = comments(text).iter().any(|c| {
        looks_secret(c)
            || secret_in_args(&quoted_strings(c))
            || toml::from_str::<toml::Table>(c.trim())
                .is_ok_and(|t| walk(&toml::Value::Table(t), None, At::Inside))
    });
    if in_comments {
        return true;
    }
    match toml::from_str::<toml::Table>(text) {
        Ok(t) => walk(&toml::Value::Table(t), None, At::File),
        Err(_) => text.lines().any(looks_secret) || secret_in_args(&quoted_strings(text)),
    }
}

/// A non-secret `oauth_token_url` value on a `kind = "remote"` server: `https://…`, or
/// loopback `http://127.0.0.1` / `http://[::1]` at a proper host boundary, with no
/// credentials, `{secret:…}`, whitespace, control characters, or backslashes.
fn safe_oauth_token_url(u: &str) -> bool {
    if u.contains('@')
        || u.contains("{secret:")
        || u.contains(|c: char| c.is_whitespace() || c.is_control() || c == '\\')
        || looks_secret(u)
    {
        return false;
    }
    if let Some(rest) = u.strip_prefix("https://") {
        return !rest.is_empty();
    }
    if let Some(rest) = u.strip_prefix("http://") {
        return rest
            .strip_prefix("127.0.0.1")
            .or_else(|| rest.strip_prefix("[::1]"))
            .is_some_and(|after| {
                after.is_empty() || after.starts_with('/') || after.starts_with(':')
            });
    }
    false
}

/// The text after `#` on each line, outside quoted strings.
fn comments(text: &str) -> Vec<String> {
    let mut out = Vec::new();
    for line in text.lines() {
        let mut quote: Option<char> = None;
        let mut escaped = false;
        for (i, c) in line.char_indices() {
            match quote {
                Some('"') if escaped => escaped = false,
                Some('"') if c == '\\' => escaped = true,
                Some(q) if c == q => quote = None,
                None if c == '"' || c == '\'' => quote = Some(c),
                None if c == '#' => {
                    out.push(line[i + 1..].to_owned());
                    break;
                }
                _ => {}
            }
        }
    }
    out
}

/// The quoted strings in `text`, in order (`"…"` with `\` escapes kept as written, `'…'`).
fn quoted_strings(text: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut chars = text.chars();
    while let Some(c) = chars.next() {
        if c != '"' && c != '\'' {
            continue;
        }
        let mut s = String::new();
        let mut escaped = false;
        for d in chars.by_ref() {
            if c == '"' && escaped {
                s.push(d);
                escaped = false;
            } else if c == '"' && d == '\\' {
                escaped = true;
            } else if d == c || d == '\n' {
                break;
            } else {
                s.push(d);
            }
        }
        out.push(s);
    }
    out
}

// ---------------------------------------------------------------- servers outside Mixtape

/// A server an agent on this machine has in its own config, that Mixtape didn't write.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct OutsideServer {
    pub kind: mixtape_core::kernel::HarnessKind,
    /// The file it was found in, with the home as `~`.
    pub file: String,
    pub found: mixtape_harness::mcp::Found,
}

/// Bigger agent config files are skipped (Claude Code's `~/.claude.json` grows with use).
const MAX_AGENT_FILE: u64 = 16 * 1024 * 1024;

/// Reads a client-side MCP fingerprint record if present, for harnesses whose config
/// carries no inline Mixtape marker (T3 Code, and Codex when comments were dropped).
fn read_known_record(
    home: &std::path::Path,
    kind: mixtape_core::kernel::HarnessKind,
) -> mixtape_harness::mcp::Known {
    use mixtape_core::kernel::HarnessKind;
    let rel = match kind {
        HarnessKind::Codex => ".local/state/mixtape-client/codex-mcp.json",
        HarnessKind::T3 => ".local/state/mixtape-client/t3-mcp.json",
        _ => return mixtape_harness::mcp::Known::new(),
    };
    let path = home.join(rel);
    let small =
        std::fs::symlink_metadata(&path).is_ok_and(|m| m.is_file() && m.len() <= MAX_AGENT_FILE);
    small
        .then(|| std::fs::read(&path).ok())
        .flatten()
        .and_then(|b| serde_json::from_slice(&b).ok())
        .unwrap_or_default()
}

/// Every MCP server the agents of the login at `home` have in their own configs, leaving
/// out the ones Mixtape wrote. Read only; a missing or unreadable file gives none.
#[must_use]
pub fn scan_outside(home: &std::path::Path) -> Vec<OutsideServer> {
    let mut out = Vec::new();
    for (kind, rel) in mixtape_harness::mcp::OUTSIDE_FILES {
        let path = home.join(rel);
        let small =
            std::fs::metadata(&path).is_ok_and(|m| m.is_file() && m.len() <= MAX_AGENT_FILE);
        let Some(bytes) = small.then(|| std::fs::read(&path).ok()).flatten() else {
            continue;
        };
        let known = read_known_record(home, kind);
        for found in mixtape_harness::mcp::outside_servers_known(kind, rel, &bytes, &known) {
            out.push(OutsideServer {
                kind,
                file: format!("~/{rel}"),
                found,
            });
        }
    }
    out
}

// ---------------------------------------------------------------- editing mcp.toml

/// One server as the MCP page's form gives it.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ServerInput {
    pub description: String,
    pub command: String,
    pub args: Vec<String>,
    pub env: std::collections::BTreeMap<String, String>,
    pub requires: Vec<String>,
    pub harnesses: Option<mixtape_core::catalog::mcp::HarnessFilter>,
}

/// Why an edit of `mcp.toml` was refused, in the owner's words. Never holds a value.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{0}")]
pub struct EditRefused(pub String);

fn filter_item(f: &mixtape_core::catalog::mcp::HarnessFilter) -> toml_edit::Item {
    use mixtape_core::catalog::mcp::HarnessFilter;
    let (key, list) = match f {
        HarnessFilter::Only(l) => ("only", l),
        HarnessFilter::Except(l) => ("except", l),
    };
    let arr: toml_edit::Array = list.iter().map(|k| k.id()).collect();
    let mut t = toml_edit::InlineTable::new();
    t.insert(key, arr.into());
    toml_edit::value(t)
}

fn server_table(input: &ServerInput) -> toml_edit::Table {
    use toml_edit::{Array, InlineTable, value};
    let mut t = toml_edit::Table::new();
    if !input.description.is_empty() {
        t.insert("description", value(input.description.as_str()));
    }
    t.insert("kind", value("local"));
    t.insert("command", value(input.command.as_str()));
    if !input.args.is_empty() {
        let a: Array = input.args.iter().map(String::as_str).collect();
        t.insert("args", value(a));
    }
    if !input.env.is_empty() {
        let mut e = InlineTable::new();
        for (k, v) in &input.env {
            e.insert(k, v.as_str().into());
        }
        t.insert("env", value(e));
    }
    if !input.requires.is_empty() {
        let a: Array = input.requires.iter().map(String::as_str).collect();
        t.insert("requires", value(a));
    }
    if let Some(f) = &input.harnesses {
        t.insert("harnesses", filter_item(f));
    }
    t
}

/// Checks one server as mxtp will, before anything is written.
///
/// # Errors
/// The name isn't a slug, a value looks like a key, or the server is otherwise invalid.
pub fn check_server(name: &str, input: &ServerInput) -> Result<(), EditRefused> {
    let def = McpServerDef {
        kind: mixtape_core::catalog::mcp::McpKind::Local,
        command: input.command.clone(),
        args: input.args.clone(),
        env: input.env.clone(),
        requires: input.requires.clone(),
        machines: None,
        harnesses: input.harnesses.clone(),
        description: (!input.description.is_empty()).then(|| input.description.clone()),
    };
    LocalServer::new(name, def)
        .map(|_| ())
        .map_err(|e| match e {
            McpError::Secret(_) => EditRefused(mixtape_core::catalog::secret::REFUSAL.to_owned()),
            other @ McpError::Invalid(_) => EditRefused(format!("{}: {other}", shown_name(name))),
        })
}

/// Authentication configuration for a remote MCP server edited through the UI.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub enum RemoteAuth {
    /// No upstream authentication.
    #[default]
    None,
    /// Static keystore secret sent as `Authorization: Bearer <key>` or a custom header.
    Key { key: String, header: Option<String> },
    /// Hub-managed OAuth 2.0 (PKCE + automatic refresh).
    OAuth2 {
        token_key: Option<String>,
        scopes: Vec<String>,
        client_id: Option<String>,
        client_secret_key: Option<String>,
        authorize_url: Option<String>,
        token_url: Option<String>,
    },
}

/// Kind-specific fields for [`McpEdit`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum McpEditKind {
    Local {
        command: String,
        args: Vec<String>,
        env: std::collections::BTreeMap<String, String>,
        requires: Vec<String>,
    },
    Remote {
        url: String,
        auth: RemoteAuth,
        tools: Option<Vec<String>>,
        approve_tools: Option<Vec<String>>,
        approve_destructive: bool,
    },
    Hub {
        command: String,
        args: Vec<String>,
        env: std::collections::BTreeMap<String, String>,
        network: bool,
        tools: Option<Vec<String>>,
        approve_tools: Option<Vec<String>>,
        approve_destructive: bool,
    },
}

/// A full MCP server edit supporting `local`, `remote`, and `hub` kinds plus machine scoping.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct McpEdit {
    pub description: String,
    pub harnesses: Option<mixtape_core::catalog::mcp::HarnessFilter>,
    pub machines: Option<Vec<String>>,
    pub kind: McpEditKind,
}

fn clean_opt(s: Option<&str>) -> Option<String> {
    s.map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_owned)
}

fn gateway_def_of(edit: &McpEdit) -> Option<GatewayDef> {
    let description = (!edit.description.is_empty()).then(|| edit.description.clone());
    match &edit.kind {
        McpEditKind::Local { .. } => None,
        McpEditKind::Remote {
            url,
            auth,
            tools,
            approve_tools,
            approve_destructive,
        } => {
            let mut def = GatewayDef {
                kind: mixtape_core::catalog::mcp::McpKind::Remote,
                command: None,
                args: Vec::new(),
                env: std::collections::BTreeMap::new(),
                url: Some(url.clone()),
                key: None,
                header: None,
                tools: tools.clone(),
                approve_tools: approve_tools.clone(),
                approve_destructive: *approve_destructive,
                auth: None,
                oauth_scopes: Vec::new(),
                oauth_client_id: None,
                oauth_client_secret: None,
                oauth_authorize_url: None,
                oauth_token_url: None,
                machines: edit.machines.clone(),
                harnesses: edit.harnesses.clone(),
                description,
                network: None,
            };
            match auth {
                RemoteAuth::None => {}
                RemoteAuth::Key { key, header } => {
                    def.key = clean_opt(Some(key.as_str()));
                    def.header = clean_opt(header.as_deref());
                }
                RemoteAuth::OAuth2 {
                    token_key,
                    scopes,
                    client_id,
                    client_secret_key,
                    authorize_url,
                    token_url,
                } => {
                    def.auth = Some("oauth2".to_owned());
                    def.key = clean_opt(token_key.as_deref());
                    def.oauth_scopes.clone_from(scopes);
                    def.oauth_client_id = clean_opt(client_id.as_deref());
                    def.oauth_client_secret = clean_opt(client_secret_key.as_deref());
                    def.oauth_authorize_url = clean_opt(authorize_url.as_deref());
                    def.oauth_token_url = clean_opt(token_url.as_deref());
                }
            }
            Some(def)
        }
        McpEditKind::Hub {
            command,
            args,
            env,
            network,
            tools,
            approve_tools,
            approve_destructive,
        } => Some(GatewayDef {
            kind: mixtape_core::catalog::mcp::McpKind::Hub,
            command: Some(command.clone()),
            args: args.clone(),
            env: env.clone(),
            url: None,
            key: None,
            header: None,
            tools: tools.clone(),
            approve_tools: approve_tools.clone(),
            approve_destructive: *approve_destructive,
            auth: None,
            oauth_scopes: Vec::new(),
            oauth_client_id: None,
            oauth_client_secret: None,
            oauth_authorize_url: None,
            oauth_token_url: None,
            machines: edit.machines.clone(),
            harnesses: edit.harnesses.clone(),
            description,
            network: (!network).then_some(false),
        }),
    }
}

fn write_remote_auth(t: &mut toml_edit::Table, auth: &RemoteAuth) {
    use toml_edit::{Array, value};
    match auth {
        RemoteAuth::None => {}
        RemoteAuth::Key { key, header } => {
            if let Some(k) = clean_opt(Some(key.as_str())) {
                t.insert("key", value(k.as_str()));
            }
            if let Some(h) = clean_opt(header.as_deref())
                && h != "bearer"
            {
                t.insert("header", value(h.as_str()));
            }
        }
        RemoteAuth::OAuth2 {
            token_key,
            scopes,
            client_id,
            client_secret_key,
            authorize_url,
            token_url,
        } => {
            t.insert("auth", value("oauth2"));
            if let Some(k) = clean_opt(token_key.as_deref()) {
                t.insert("key", value(k.as_str()));
            }
            if !scopes.is_empty() {
                let a: Array = scopes.iter().map(String::as_str).collect();
                t.insert("oauth_scopes", value(a));
            }
            if let Some(cid) = clean_opt(client_id.as_deref()) {
                t.insert("oauth_client_id", value(cid.as_str()));
            }
            if let Some(cs) = clean_opt(client_secret_key.as_deref()) {
                t.insert("oauth_client_secret", value(cs.as_str()));
            }
            if let Some(au) = clean_opt(authorize_url.as_deref()) {
                t.insert("oauth_authorize_url", value(au.as_str()));
            }
            if let Some(tu) = clean_opt(token_url.as_deref()) {
                t.insert("oauth_token_url", value(tu.as_str()));
            }
        }
    }
}

fn edit_table(edit: &McpEdit) -> toml_edit::Table {
    use toml_edit::{Array, InlineTable, value};
    let mut t = toml_edit::Table::new();
    if !edit.description.is_empty() {
        t.insert("description", value(edit.description.as_str()));
    }
    match &edit.kind {
        McpEditKind::Local {
            command,
            args,
            env,
            requires,
        } => {
            t.insert("kind", value("local"));
            t.insert("command", value(command.as_str()));
            if !args.is_empty() {
                let a: Array = args.iter().map(String::as_str).collect();
                t.insert("args", value(a));
            }
            if !env.is_empty() {
                let mut e = InlineTable::new();
                for (k, v) in env {
                    e.insert(k, v.as_str().into());
                }
                t.insert("env", value(e));
            }
            if !requires.is_empty() {
                let a: Array = requires.iter().map(String::as_str).collect();
                t.insert("requires", value(a));
            }
        }
        McpEditKind::Remote {
            url,
            auth,
            tools,
            approve_tools,
            approve_destructive,
        } => {
            t.insert("kind", value("remote"));
            t.insert("url", value(url.as_str()));
            write_remote_auth(&mut t, auth);
            write_gateway_policies(
                &mut t,
                tools.as_deref(),
                approve_tools.as_deref(),
                *approve_destructive,
            );
        }
        McpEditKind::Hub {
            command,
            args,
            env,
            network,
            tools,
            approve_tools,
            approve_destructive,
        } => {
            t.insert("kind", value("hub"));
            t.insert("command", value(command.as_str()));
            if !args.is_empty() {
                let a: Array = args.iter().map(String::as_str).collect();
                t.insert("args", value(a));
            }
            if !env.is_empty() {
                let mut e = InlineTable::new();
                for (k, v) in env {
                    e.insert(k, v.as_str().into());
                }
                t.insert("env", value(e));
            }
            if !network {
                t.insert("network", value(false));
            }
            write_gateway_policies(
                &mut t,
                tools.as_deref(),
                approve_tools.as_deref(),
                *approve_destructive,
            );
        }
    }
    if let Some(machines) = &edit.machines {
        let mut lower: Vec<String> = machines.iter().map(|m| m.to_ascii_lowercase()).collect();
        lower.sort();
        lower.dedup();
        let a: Array = lower.iter().map(String::as_str).collect();
        t.insert("machines", value(a));
    }
    if let Some(f) = &edit.harnesses {
        t.insert("harnesses", filter_item(f));
    }
    t
}

fn write_gateway_policies(
    t: &mut toml_edit::Table,
    tools: Option<&[String]>,
    approve_tools: Option<&[String]>,
    approve_destructive: bool,
) {
    use toml_edit::{Array, value};
    if let Some(list) = tools
        && !list.is_empty()
    {
        let a: Array = list.iter().map(String::as_str).collect();
        t.insert("tools", value(a));
    }
    if let Some(list) = approve_tools
        && !list.is_empty()
    {
        let a: Array = list.iter().map(String::as_str).collect();
        t.insert("approve_tools", value(a));
    }
    if approve_destructive {
        t.insert("approve_destructive", value(true));
    }
}

/// Checks one local, remote, or hub server edit before writing `mcp.toml`.
///
/// # Errors
/// The name isn't a slug, a value looks like a key, or a field is invalid for its kind.
pub fn check_edit(name: &str, edit: &McpEdit) -> Result<(), EditRefused> {
    let map_err = |e: McpError| match e {
        McpError::Secret(_) => EditRefused(mixtape_core::catalog::secret::REFUSAL.to_owned()),
        other @ McpError::Invalid(_) => EditRefused(format!("{}: {other}", shown_name(name))),
    };
    if let Some(def) = gateway_def_of(edit) {
        return GatewayServer::new(name, def).map(|_| ()).map_err(map_err);
    }
    let McpEditKind::Local {
        command,
        args,
        env,
        requires,
    } = &edit.kind
    else {
        return Err(EditRefused("Unsupported server kind.".to_owned()));
    };
    let def = McpServerDef {
        kind: mixtape_core::catalog::mcp::McpKind::Local,
        command: command.clone(),
        args: args.clone(),
        env: env.clone(),
        requires: requires.clone(),
        machines: edit.machines.clone(),
        harnesses: edit.harnesses.clone(),
        description: (!edit.description.is_empty()).then(|| edit.description.clone()),
    };
    LocalServer::new(name, def).map(|_| ()).map_err(map_err)
}

/// `text` with server `name` (local, remote, or hub) added or replaced in place, removing
/// `old` when renamed. Comments elsewhere and the existing server's header comment stay.
///
/// # Errors
/// Refused by [`check_edit`], holds a literal key, or `text` isn't valid editable TOML.
pub fn upsert_server(
    text: &str,
    old: Option<&str>,
    name: &str,
    edit: &McpEdit,
) -> Result<String, EditRefused> {
    check_edit(name, edit)?;
    let mut doc = doc_of(text)?;
    if doc.get("servers").is_none() {
        let mut t = toml_edit::Table::new();
        t.set_implicit(true);
        doc.insert("servers", toml_edit::Item::Table(t));
    }
    let servers = doc
        .get_mut("servers")
        .and_then(toml_edit::Item::as_table_mut)
        .ok_or_else(|| {
            EditRefused(
                "`servers` in mcp.toml isn't a table, so Mixtape won't change it.".to_owned(),
            )
        })?;
    if old != Some(name) && servers.contains_key(name) {
        return Err(EditRefused(format!(
            "A server named {name} is already in Mixtape."
        )));
    }
    let mut table = edit_table(edit);
    let at = old
        .and_then(|o| servers.get(o))
        .and_then(toml_edit::Item::as_table)
        .map(|t| (t.position(), t.decor().clone()));
    if let Some(o) = old {
        servers.remove(o);
    }
    if let Some((position, decor)) = at {
        table.set_position(position);
        *table.decor_mut() = decor;
    }
    servers.insert(name, toml_edit::Item::Table(table));
    let out = doc.to_string();
    if holds_key(&out) {
        return Err(EditRefused(
            mixtape_core::catalog::secret::REFUSAL.to_owned(),
        ));
    }
    let list =
        parse_mcp(&out).map_err(|e| EditRefused(format!("mcp.toml wouldn't be valid: {e}")))?;
    if let Some((_, why)) = list.problems.iter().find(|(n, _)| n == name) {
        return Err(EditRefused(format!(
            "{name} wouldn't be valid in mcp.toml: {why}"
        )));
    }
    let present = match &edit.kind {
        McpEditKind::Local { .. } => list.servers.iter().any(|s| s.name.as_str() == name),
        McpEditKind::Remote { .. } | McpEditKind::Hub { .. } => {
            list.gateway.iter().any(|s| s.name.as_str() == name)
        }
    };
    if !present {
        return Err(EditRefused(format!(
            "{name} wouldn't be valid in mcp.toml."
        )));
    }
    Ok(out)
}

fn doc_of(text: &str) -> Result<toml_edit::DocumentMut, EditRefused> {
    let text = if text.trim().is_empty() {
        "version = 1\n"
    } else {
        text
    };
    text.parse::<toml_edit::DocumentMut>().map_err(|e| {
        EditRefused(format!(
            "mcp.toml isn't valid TOML, so Mixtape won't change it: {}",
            at_line(text, e.span())
        ))
    })
}

/// `text` with server `name` set to `input` (added at the end, or replaced in place), and
/// `old` removed when the server was renamed. Comments elsewhere stay.
///
/// # Errors
/// The server is refused by [`check_server`], or `text` isn't TOML Mixtape can edit.
pub fn set_server(
    text: &str,
    old: Option<&str>,
    name: &str,
    input: &ServerInput,
) -> Result<String, EditRefused> {
    check_server(name, input)?;
    let mut doc = doc_of(text)?;
    if doc.get("servers").is_none() {
        let mut t = toml_edit::Table::new();
        t.set_implicit(true);
        doc.insert("servers", toml_edit::Item::Table(t));
    }
    let servers = doc
        .get_mut("servers")
        .and_then(toml_edit::Item::as_table_mut)
        .ok_or_else(|| {
            EditRefused(
                "`servers` in mcp.toml isn't a table, so Mixtape won't change it.".to_owned(),
            )
        })?;
    if old != Some(name) && servers.contains_key(name) {
        return Err(EditRefused(format!(
            "A server named {name} is already in mcp.toml."
        )));
    }
    let mut table = server_table(input);
    let at = old
        .and_then(|o| servers.get(o))
        .and_then(toml_edit::Item::as_table)
        .map(|t| (t.position(), t.decor().clone()));
    if let Some(o) = old {
        servers.remove(o);
    }
    if let Some((position, decor)) = at {
        table.set_position(position);
        *table.decor_mut() = decor;
    }
    servers.insert(name, toml_edit::Item::Table(table));
    let out = doc.to_string();
    // The whole file must still read as mxtp reads it, with this server valid.
    let list =
        parse_mcp(&out).map_err(|e| EditRefused(format!("mcp.toml wouldn't be valid: {e}")))?;
    if !list.servers.iter().any(|s| s.name.as_str() == name) {
        return Err(EditRefused(format!(
            "{name} wouldn't be valid in mcp.toml."
        )));
    }
    Ok(out)
}

/// `text` with a new hub or remote server `name` added at the end as `table`, as Bring in
/// makes it. The whole file must still read as mxtp and the hub read it, with this server
/// valid and no value that looks like a key.
///
/// # Errors
/// A server of that name exists, the result isn't valid, or it would hold a key.
pub fn add_gateway_server(
    text: &str,
    name: &str,
    table: toml_edit::Table,
) -> Result<String, EditRefused> {
    let mut doc = doc_of(text)?;
    if doc.get("servers").is_none() {
        let mut t = toml_edit::Table::new();
        t.set_implicit(true);
        doc.insert("servers", toml_edit::Item::Table(t));
    }
    let servers = doc
        .get_mut("servers")
        .and_then(toml_edit::Item::as_table_mut)
        .ok_or_else(|| {
            EditRefused(
                "`servers` in mcp.toml isn't a table, so Mixtape won't change it.".to_owned(),
            )
        })?;
    if servers.contains_key(name) {
        return Err(EditRefused(format!(
            "A server named {name} is already in mcp.toml."
        )));
    }
    servers.insert(name, toml_edit::Item::Table(table));
    let out = doc.to_string();
    if holds_key(&out) {
        return Err(EditRefused(
            mixtape_core::catalog::secret::REFUSAL.to_owned(),
        ));
    }
    let list =
        parse_mcp(&out).map_err(|e| EditRefused(format!("mcp.toml wouldn't be valid: {e}")))?;
    if let Some((_, why)) = list.problems.iter().find(|(n, _)| n == name) {
        return Err(EditRefused(format!(
            "{name} wouldn't be valid in mcp.toml: {why}"
        )));
    }
    if !list.gateway.iter().any(|s| s.name.as_str() == name) {
        return Err(EditRefused(format!(
            "{name} wouldn't be valid in mcp.toml."
        )));
    }
    Ok(out)
}

/// `text` without server `name`.
///
/// # Errors
/// `text` isn't TOML Mixtape can edit, or has no such server.
pub fn remove_server(text: &str, name: &str) -> Result<String, EditRefused> {
    let mut doc = doc_of(text)?;
    let removed = doc
        .get_mut("servers")
        .and_then(toml_edit::Item::as_table_mut)
        .and_then(|s| s.remove(name));
    if removed.is_none() {
        return Err(EditRefused(format!(
            "mcp.toml has no server named {}.",
            shown_name(name)
        )));
    }
    Ok(doc.to_string())
}

#[cfg(test)]
mod key_tests {
    use super::holds_key;

    #[test]
    fn a_secret_reference_and_a_key_name_are_not_keys() {
        let ok = "version = 1\n[servers.search]\nkind = \"remote\"\nurl = \"https://mcp.example.com/mcp\"\nkey = \"search\"\nheader = \"X-Api-Key\"\n\n[servers.gh]\nkind = \"hub\"\ncommand = \"gh-mcp\"\nenv = { GITHUB_TOKEN = \"{secret:github}\" }\n";
        assert!(!holds_key(ok));
        // Made up; not a real credential.
        let fake = "ghp_000000000000000000000000000000000000";
        assert!(holds_key(&ok.replace("{secret:github}", fake)));
        assert!(holds_key(
            &ok.replace("key = \"search\"", &format!("key = \"{fake}\""))
        ));
        // Only a whole value is a reference.
        assert!(holds_key(
            &ok.replace("{secret:github}", "Bearer {secret:github}")
        ));
        // Only a remote server's own `key` and `header` are names.
        let nested = "version = 1\n[servers.x]\nkind = \"local\"\ncommand = \"x\"\nenv = { kind = \"remote\", key = \"plainword\" }\n";
        assert!(holds_key(nested));
        assert!(holds_key(&ok.replace(
            "X-Api-Key",
            "ghp_000000000000000000000000000000000000"
        )));
        // A local server's `key` field isn't a keystore name.
        assert!(holds_key(
            "version = 1\n[servers.x]\nkind = \"local\"\ncommand = \"x\"\nenv = { API_KEY = \"hunter2hunter2\" }\n"
        ));

        // Remote OAuth2 metadata names are safe only with valid non-secret values.
        let oauth_ok = concat!(
            "version = 1\n[servers.linear]\nkind = \"remote\"\n",
            "url = \"https://mcp.linear.app/mcp\"\nauth = \"oauth2\"\n",
            "oauth_client_secret = \"linear-client\"\n",
            "oauth_token_url = \"https://api.linear.app/oauth/token\"\n",
        );
        assert!(!holds_key(oauth_ok));
        assert!(!holds_key(&oauth_ok.replace(
            "https://api.linear.app/oauth/token",
            "http://127.0.0.1:9000/token",
        )));
        assert!(!holds_key(&oauth_ok.replace(
            "https://api.linear.app/oauth/token",
            "http://[::1]/token",
        )));

        // Negative cases: secrets in auth, oauth_client_secret, non-remote/nested contexts,
        // and credential-bearing or malformed oauth_token_url are all caught.
        let sk_fake = "sk-test0000000000000000";
        assert!(holds_key(
            &oauth_ok.replace("auth = \"oauth2\"", &format!("auth = \"{sk_fake}\""))
        ));
        assert!(holds_key(&oauth_ok.replace(
            "oauth_client_secret = \"linear-client\"",
            &format!("oauth_client_secret = \"{fake}\""),
        )));
        assert!(holds_key(
            "version = 1\n[servers.x]\nkind = \"local\"\ncommand = \"x\"\noauth_client_secret = \"plainword\"\n"
        ));
        assert!(holds_key(
            "version = 1\n[servers.x]\nkind = \"local\"\ncommand = \"x\"\nenv = { kind = \"remote\", oauth_client_secret = \"plainword\" }\n"
        ));
        for bad_url in [
            format!("https://api.linear.app/oauth/token?api_key={fake}"),
            "https://user:pass@api.linear.app/oauth/token".to_owned(),
            "http://127.0.0.1.evil.example/oauth/token".to_owned(),
            "https://api.linear.app/oauth/token extra".to_owned(),
            "https://api.linear.app/oauth/token\\n".to_owned(),
        ] {
            assert!(
                holds_key(&oauth_ok.replace("https://api.linear.app/oauth/token", &bad_url)),
                "expected holds_key for {bad_url}"
            );
        }
    }
}

#[cfg(test)]
mod edit_tests {
    use super::*;

    fn input(command: &str) -> ServerInput {
        ServerInput {
            command: command.to_owned(),
            ..ServerInput::default()
        }
    }

    #[test]
    fn set_adds_replaces_renames_and_keeps_comments() {
        let start = "# My servers\nversion = 1\n\n# the browser\n[servers.browser]\nkind = \"local\"\ncommand = \"npx\"\n";
        let mut i = input("node");
        i.args = vec!["server.js".into()];
        i.env.insert("LEVEL".into(), "info".into());
        let added = set_server(start, None, "notes", &i).unwrap();
        assert!(added.starts_with("# My servers\n"), "{added}");
        assert!(added.contains("[servers.notes]\nkind = \"local\"\ncommand = \"node\"\nargs = [\"server.js\"]\nenv = { LEVEL = \"info\" }\n"), "{added}");
        let edited = set_server(&added, Some("browser"), "web", &input("npx")).unwrap();
        assert!(edited.contains("# the browser\n[servers.web]"), "{edited}");
        assert!(!edited.contains("servers.browser"), "{edited}");
        assert_eq!(
            set_server(&edited, None, "web", &input("x")).unwrap_err().0,
            "A server named web is already in mcp.toml."
        );
        let removed = remove_server(&edited, "notes").unwrap();
        assert!(!removed.contains("notes"), "{removed}");
        assert!(
            set_server("", None, "a", &input("a"))
                .unwrap()
                .starts_with("version = 1\n")
        );
    }

    #[test]
    fn a_key_is_refused_with_the_plain_sentence_and_never_repeated() {
        // Made up; not a real credential.
        let fake = "ghp_000000000000000000000000000000000000";
        let mut i = input("gh");
        i.env.insert("GITHUB_TOKEN".into(), fake.into());
        let e = set_server("version = 1\n", None, "gh", &i).unwrap_err();
        assert_eq!(
            e.0,
            "This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the MCP page and name it as {secret:<name>} in a hub or remote server."
        );
        let mut i = input("gh");
        i.args = vec!["--token".into(), "abc123".into()];
        assert!(
            set_server("version = 1\n", None, "gh", &i)
                .unwrap_err()
                .0
                .starts_with("This looks like a key")
        );
        let i = input(fake);
        assert!(
            !set_server("version = 1\n", None, "gh", &i)
                .unwrap_err()
                .0
                .contains(fake)
        );
    }

    #[test]
    fn gateway_mode_parses_and_survives_edits() {
        let unified = parse_mcp("version = 1\ngateway_mode = \"unified\"\n").unwrap();
        assert_eq!(unified.gateway_mode, GatewayMode::Unified);
        let default = parse_mcp("version = 1\n").unwrap();
        assert_eq!(default.gateway_mode, GatewayMode::PerServer);
        assert!(parse_mcp("version = 1\ngateway_mode = \"bogus\"\n").is_err());

        let edited = set_server(
            "version = 1\ngateway_mode = \"unified\"\n",
            None,
            "browser",
            &input("playwright-mcp"),
        )
        .unwrap();
        assert_eq!(
            parse_mcp(&edited).unwrap().gateway_mode,
            GatewayMode::Unified
        );
    }

    #[test]
    fn upsert_handles_local_remote_and_hub_with_machines_and_oauth() {
        let mut start = "version = 1\n".to_owned();
        // 1. Local server scoped to one machine.
        let local = McpEdit {
            description: "Desktop driver".into(),
            harnesses: None,
            machines: Some(vec!["macbook".into()]),
            kind: McpEditKind::Local {
                command: "~/.local/bin/cua-driver".into(),
                args: vec!["mcp".into()],
                env: std::collections::BTreeMap::new(),
                requires: vec!["~/.local/bin/cua-driver".into()],
            },
        };
        start = upsert_server(&start, None, "cua-driver", &local).unwrap();

        // 2. Remote server with custom API key header, tool policy, approvals, machines.
        let remote_key = McpEdit {
            description: "Search API".into(),
            harnesses: None,
            machines: Some(vec!["laptop".into(), "desk".into()]),
            kind: McpEditKind::Remote {
                url: "https://mcp.example.com/mcp".into(),
                auth: RemoteAuth::Key {
                    key: "search-api".into(),
                    header: Some("X-Api-Key".into()),
                },
                tools: Some(vec!["search".into()]),
                approve_tools: Some(vec!["delete_index".into()]),
                approve_destructive: true,
            },
        };
        start = upsert_server(&start, None, "search", &remote_key).unwrap();

        // 3. Remote OAuth2 server with client secret keystore name and custom token URL.
        let remote_oauth = McpEdit {
            description: "Linear".into(),
            harnesses: None,
            machines: None,
            kind: McpEditKind::Remote {
                url: "https://mcp.linear.app/mcp".into(),
                auth: RemoteAuth::OAuth2 {
                    token_key: None,
                    scopes: vec!["read".into(), "write".into()],
                    client_id: Some("mixtape-app".into()),
                    client_secret_key: Some("linear-client".into()),
                    authorize_url: Some("https://linear.app/oauth/authorize".into()),
                    token_url: Some("https://api.linear.app/oauth/token".into()),
                },
                tools: None,
                approve_tools: None,
                approve_destructive: true,
            },
        };
        start = upsert_server(&start, None, "linear", &remote_oauth).unwrap();

        // 4. Hub server with {secret:github}, network disabled, and machines.
        let mut hub_env = std::collections::BTreeMap::new();
        hub_env.insert("GITHUB_TOKEN".into(), "{secret:github}".into());
        hub_env.insert("READ_ONLY".into(), "1".into());
        let hub = McpEdit {
            description: "GitHub tools".into(),
            harnesses: None,
            machines: Some(vec!["laptop".into()]),
            kind: McpEditKind::Hub {
                command: "github-mcp-server".into(),
                args: vec!["stdio".into()],
                env: hub_env,
                network: false,
                tools: Some(vec!["list_issues".into()]),
                approve_tools: None,
                approve_destructive: false,
            },
        };
        start = upsert_server(&start, None, "github", &hub).unwrap();

        let parsed = parse_mcp(&start).unwrap();
        assert!(parsed.problems.is_empty(), "{:?}", parsed.problems);
        assert_eq!(parsed.servers.len(), 1);
        assert!(parsed.servers[0].allows_machine("macbook"));
        assert!(!parsed.servers[0].allows_machine("linux"));
        assert_eq!(parsed.gateway.len(), 3);

        // Literal secret in remote URL or hub env is refused.
        let fake = "ghp_000000000000000000000000000000000000";
        let leaky_remote = McpEdit {
            description: String::new(),
            harnesses: None,
            machines: None,
            kind: McpEditKind::Remote {
                url: format!("https://mcp.example.com/mcp?token={fake}"),
                auth: RemoteAuth::None,
                tools: None,
                approve_tools: None,
                approve_destructive: false,
            },
        };
        let err = upsert_server(&start, None, "leaky", &leaky_remote).unwrap_err();
        assert!(err.0.starts_with("This looks like a key"), "{}", err.0);
        assert!(!err.0.contains(fake));
    }
}

#[cfg(test)]
mod roots_tests {
    use super::*;

    #[test]
    fn case_and_links_dont_hide_a_root() {
        let t = tempfile::tempdir().unwrap();
        let root = t.path().join("Knowledge");
        std::fs::create_dir_all(root.join("bin")).unwrap();
        std::fs::create_dir_all(t.path().join("elsewhere")).unwrap();
        std::os::unix::fs::symlink(&root, t.path().join("elsewhere/k")).unwrap();
        let roots = vec![root.clone()];
        let at = |p: &str| vec![t.path().join(p).to_string_lossy().into_owned()];
        assert!(runs_from(&at("Knowledge/bin/x.js"), &roots));
        assert!(runs_from(&at("knowledge/bin/x.js"), &roots));
        assert!(runs_from(&at("KNOWLEDGE/./bin//x.js"), &roots));
        assert!(runs_from(&at("elsewhere/k/bin/x.js"), &roots));
        assert!(runs_from(&at("Knowledge"), &roots));
        assert!(!runs_from(&at("Knowledge-old/x.js"), &roots));
        assert!(!runs_from(&at("elsewhere/x.js"), &roots));
    }
}
