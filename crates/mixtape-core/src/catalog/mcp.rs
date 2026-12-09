//! MCP servers, listed once in the knowledge repo's `mcp.toml` (phase 4, slice 1).
//!
//! ```toml
//! version = 1
//! [servers.cua-driver]
//! kind = "local"                          # slice 1: only local (stdio) servers
//! command = "~/.local/bin/cua-driver"
//! args = ["mcp"]
//! env = { CUA_TELEMETRY_ENABLED = "0" }
//! requires = ["~/.local/bin/cua-driver"]  # skipped on machines missing a path
//! harnesses = { only = ["claude-code", "codex"] }  # or { except = [...] }
//! description = "Desktop automation"
//! ```
//!
//! A local server starts on a machine only because it arrived in a signed update
//! (decision 0009): the pinned knowledge tree carries this file. Each server is checked on
//! its own, so one bad entry is reported and skipped while the rest still apply. Parsing
//! the TOML happens in the adapters (mixtape-fs); this module holds the shapes and the rules.

use std::collections::{BTreeMap, BTreeSet};

use serde::Deserialize;

use super::secret::{REFUSAL, key_like_name, looks_secret, secret_env, secret_in_command};
use crate::kernel::{HarnessKind, Slug};

/// The file's path inside the knowledge repo.
pub const MCP_FILE: &str = "mcp.toml";

/// The reserved server name for the hub's built-in Mixtape MCP server (`/gateway/mixtape`).
pub const BUILTIN_SERVER: &str = "mixtape";

/// The reserved server name for the hub's unified lazy MCP meta-endpoint (`/gateway/all`).
pub const META_SERVER: &str = "all";

/// The harness entry name written for `/gateway/all` when `gateway_mode = "unified"`.
pub const UNIFIED_GATEWAY_ENTRY: &str = "mixtape-gateway";

/// The largest `mcp.toml` Mixtape reads, on the hub's check before sending and on every
/// machine alike, so a machine never runs servers the owner wasn't shown.
pub const MCP_MAX_BYTES: u64 = 256 * 1024;

/// The only `version` this Mixtape reads.
pub const MCP_VERSION: i64 = 1;

/// Where a server runs: on each machine (`local`), or behind the hub's gateway (`hub`,
/// `remote`; see [`super::mcp_gateway`]).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum McpKind {
    /// A stdio server each machine starts itself.
    Local,
    /// A server the hub runs behind its gateway.
    Hub,
    /// A remote server reached through the gateway.
    Remote,
}

/// How `mxtp` wires gateway (`hub` and `remote`) servers into each harness.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum GatewayMode {
    /// One entry per gateway server (default).
    #[default]
    PerServer,
    /// One unified lazy entry (`mixtape-gateway` → `/gateway/all`) for all gateway servers,
    /// plus `mxtp mcp-proxy` stdio entries for harnesses that can't read token files.
    Unified,
}

/// Which harnesses get a server.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum HarnessFilter {
    Only(BTreeSet<HarnessKind>),
    Except(BTreeSet<HarnessKind>),
}

/// One `[servers.<name>]` table, as written.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct McpServerDef {
    pub kind: McpKind,
    pub command: String,
    #[serde(default)]
    pub args: Vec<String>,
    #[serde(default)]
    pub env: BTreeMap<String, String>,
    /// Paths that must exist on a machine for the server to be set up there.
    #[serde(default)]
    pub requires: Vec<String>,
    /// Only these machines (case-insensitive), when set.
    #[serde(default)]
    pub machines: Option<Vec<String>>,
    pub harnesses: Option<HarnessFilter>,
    pub description: Option<String>,
}

/// A checked local server. Paths may still start with `~/` or `$HOME/`; see
/// [`expand_home`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct LocalServer {
    pub name: Slug,
    pub command: String,
    pub args: Vec<String>,
    pub env: BTreeMap<String, String>,
    pub requires: Vec<String>,
    /// Only these machines (lowercase), when set.
    pub machines: Option<BTreeSet<String>>,
    pub harnesses: Option<HarnessFilter>,
    pub description: Option<String>,
}

/// Why one server was skipped.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum McpError {
    #[error("{0}")]
    Invalid(String),
    /// A value looks like a key or token. Names the field (an env name, "an argument"),
    /// never the value.
    #[error("{0}: {REFUSAL}")]
    Secret(String),
}

impl McpKind {
    #[must_use]
    pub const fn id(self) -> &'static str {
        match self {
            Self::Local => "local",
            Self::Hub => "hub",
            Self::Remote => "remote",
        }
    }
}

/// Whether any `/`- or `=`-separated part of a value is `..`.
fn climbs(value: &str) -> bool {
    pieces(value).any(|piece| piece.split(['/', '\\']).any(|p| p == ".."))
}

/// What a value is cut into to find the paths in it: whitespace, `=`, `:`, `;`, `,`,
/// quotes and shell punctuation, so `--root=~/x`, `PYTHONPATH=~/a:~/b` and
/// `sh -c "true|exec ~/x"` each give `~/x`. A leading `@` (`curl -d @file`) goes too.
fn pieces(value: &str) -> impl Iterator<Item = &str> {
    value
        .split(|c: char| c.is_whitespace() || "=:;,\"'`()|&<>{}".contains(c))
        .map(|p| p.trim_start_matches('@'))
        .filter(|p| !p.is_empty())
}

/// `%XX` escapes decoded (`file:///x/%4Bnowledge`), or None when there are none.
fn percent_decoded(piece: &str) -> Option<String> {
    if !piece.contains('%') {
        return None;
    }
    let bytes = piece.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        let hex = |b: u8| char::from(b).to_digit(16);
        if bytes[i] == b'%'
            && i + 2 < bytes.len()
            && let (Some(h), Some(l)) = (hex(bytes[i + 1]), hex(bytes[i + 2]))
        {
            out.push(u8::try_from(h * 16 + l).unwrap_or(b'?'));
            i += 3;
        } else {
            out.push(bytes[i]);
            i += 1;
        }
    }
    Some(String::from_utf8_lossy(&out).into_owned())
}

/// Text an agent fills in when it starts a server (`$VAR`, `${VAR}`, `{env:VAR}`,
/// `{file:path}`): what would run then isn't what the owner was shown. A leading `$HOME/`
/// is the one exception, since mxtp writes the home in itself.
#[must_use]
pub fn filled_in(value: &str) -> bool {
    if value.contains("${") || value.contains("{env:") || value.contains("{file:") {
        return true;
    }
    let rest = if value == "$HOME" {
        ""
    } else {
        value.strip_prefix("$HOME/").unwrap_or(value)
    };
    rest.char_indices().any(|(i, c)| {
        c == '$'
            && rest[i + 1..]
                .chars()
                .next()
                .is_some_and(|n| n.is_ascii_alphabetic() || n == '_')
    })
}

fn is_env_name(k: &str) -> bool {
    let mut chars = k.chars();
    k.len() <= 128
        && chars
            .next()
            .is_some_and(|c| c.is_ascii_alphabetic() || c == '_')
        && chars.all(|c| c.is_ascii_alphanumeric() || c == '_')
}

impl LocalServer {
    /// Checks one server.
    ///
    /// # Errors
    /// The name isn't a slug, the kind isn't `local`, a value is empty or holds a NUL or
    /// a `{secret:...}` reference, an env name isn't a shell name, or a `requires` path
    /// isn't absolute or under the home.
    #[allow(clippy::too_many_lines)]
    pub fn new(name: &str, def: McpServerDef) -> Result<Self, McpError> {
        // Errors name the field, never what it holds: a value may be a key.
        let name = Slug::new(name).map_err(|_| {
            McpError::Invalid(
                "its name must be lowercase a-z, 0-9 and single hyphens, up to 64 characters"
                    .to_owned(),
            )
        })?;
        if matches!(name.as_str(), BUILTIN_SERVER | META_SERVER) {
            return Err(McpError::Invalid(format!(
                "the name {:?} is reserved by Mixtape's MCP gateway",
                name.as_str()
            )));
        }
        if looks_secret(name.as_str()) {
            return Err(McpError::Secret("its name".to_owned()));
        }
        if def.kind != McpKind::Local {
            return Err(McpError::Invalid("not a local server".to_owned()));
        }
        if def.command.trim().is_empty() {
            return Err(McpError::Invalid("`command` is empty".to_owned()));
        }
        // A command is a name looked up on the machine's PATH or a path written in full,
        // never one relative to wherever the agent happens to start it.
        if def.command.contains('/')
            && !(def.command.starts_with('/')
                || def.command.starts_with("~/")
                || def.command.starts_with("$HOME/"))
        {
            return Err(McpError::Invalid(
                "`command` must be a name on the machine's PATH or a full path (/…, ~/… or $HOME/…)"
                    .to_owned(),
            ));
        }
        // Env names first: a name that is itself key-like must not be quoted below.
        if def.env.keys().any(|k| !is_env_name(k)) {
            return Err(McpError::Invalid(
                "an env name must be letters, digits and _, not starting with a digit, up to 128 characters"
                    .to_owned(),
            ));
        }
        if def.env.keys().any(|k| key_like_name(k)) {
            return Err(McpError::Secret("an env name".to_owned()));
        }
        if looks_secret(&def.command) {
            return Err(McpError::Secret("its command".to_owned()));
        }
        if secret_in_command(Some(&def.command), &def.args) {
            return Err(McpError::Secret("an argument".to_owned()));
        }
        if let Some((k, _)) = def.env.iter().find(|(k, v)| secret_env(k, v)) {
            return Err(McpError::Secret(format!("env {k}")));
        }
        if def.requires.iter().any(|r| looks_secret(r)) {
            return Err(McpError::Secret("a requires path".to_owned()));
        }
        if def.description.as_deref().is_some_and(looks_secret) {
            return Err(McpError::Secret("its description".to_owned()));
        }
        let all = std::iter::once(&def.command)
            .chain(&def.args)
            .chain(def.env.values())
            .chain(&def.requires);
        if all.clone().any(|s| s.contains('\0')) {
            return Err(McpError::Invalid(
                "a value holds a NUL character".to_owned(),
            ));
        }
        if std::iter::once(&def.command)
            .chain(&def.args)
            .chain(def.env.values())
            .any(|v| filled_in(v))
        {
            return Err(McpError::Invalid(
                "a value uses `$NAME`, `${…}`, `{env:…}` or `{file:…}`, which the agent fills in when it starts the server; write the value out in full (only a leading `$HOME/` is allowed)".to_owned(),
            ));
        }
        // Pi runs an env value that starts with `!` as a shell command.
        if def.env.values().any(|v| v.starts_with('!')) {
            return Err(McpError::Invalid(
                "an env value starts with `!`, which some agents run as a shell command; write the value out in full".to_owned(),
            ));
        }
        // A path that climbs with `..` could end anywhere; only paths written out in full.
        if all.into_iter().any(|s| climbs(s)) {
            return Err(McpError::Invalid(
                "a path holds a `..` part; write the path out in full".to_owned(),
            ));
        }
        if def
            .requires
            .iter()
            .any(|r| !(r.starts_with('/') || r.starts_with("~/") || r.starts_with("$HOME/")))
        {
            return Err(McpError::Invalid(
                "a requires path must be absolute or start with ~/ or $HOME/".to_owned(),
            ));
        }
        let machines = match def.machines {
            None => None,
            Some(list) => {
                let mut out = BTreeSet::new();
                for m in list {
                    let ok = !m.is_empty()
                        && m.len() <= 128
                        && m.chars()
                            .all(|c| c.is_ascii_alphanumeric() || "._-/".contains(c));
                    if !ok {
                        return Err(McpError::Invalid(
                            "`machines` holds a name that isn't letters, digits, `.`, `_`, `-` or `/`"
                                .to_owned(),
                        ));
                    }
                    if looks_secret(&m) {
                        return Err(McpError::Secret("`machines`".to_owned()));
                    }
                    out.insert(m.to_ascii_lowercase());
                }
                Some(out)
            }
        };
        Ok(Self {
            name,
            command: def.command,
            args: def.args,
            env: def.env,
            requires: def.requires,
            machines,
            harnesses: def.harnesses,
            description: def.description,
        })
    }

    /// Whether `machine` should get this server (case-insensitive; all machines when unset).
    #[must_use]
    pub fn allows_machine(&self, machine: &str) -> bool {
        self.machines
            .as_ref()
            .is_none_or(|m| m.contains(&machine.to_ascii_lowercase()))
    }

    /// Whether `kind` should get this server.
    #[must_use]
    pub fn wants(&self, kind: HarnessKind) -> bool {
        match &self.harnesses {
            None => true,
            Some(HarnessFilter::Only(l)) => l.contains(&kind),
            Some(HarnessFilter::Except(l)) => !l.contains(&kind),
        }
    }
}

/// What MCP servers may not run from: every path named anywhere in the command, the
/// arguments and the env values, once expanded with `home`, for a caller to test against
/// the repos it knows. `--root=~/x`, `PYTHONPATH=~/a:~/b` and `sh -c "exec ~/x"` all count;
/// a relative piece counts as inside `home` (where agents usually start servers), and a
/// `%XX`-escaped one counts decoded too. A command named on the PATH can't be followed
/// this way.
#[must_use]
pub fn paths_named(server: &LocalServer, home: &str) -> Vec<String> {
    paths_in(
        std::iter::once(&server.command)
            .chain(&server.args)
            .chain(server.env.values())
            .map(String::as_str),
        home,
    )
}

/// [`paths_named`] for values not yet checked as a server (the hub's review of a file).
#[must_use]
pub fn paths_in<'v>(values: impl IntoIterator<Item = &'v str>, home: &str) -> Vec<String> {
    let home = home.trim_end_matches('/');
    let mut out = Vec::new();
    for piece in values.into_iter().flat_map(pieces) {
        for p in std::iter::once(piece.to_owned()).chain(percent_decoded(piece)) {
            let p = expand_home(&p, home);
            if p.starts_with('/') {
                out.push(format!("/{}", p.trim_start_matches('/')));
            } else if !p.starts_with(['-', '$', '~']) {
                out.push(format!("{home}/{p}"));
            }
        }
    }
    out
}

/// When the command is a shell or interpreter given code inline (`sh -c`, `node -e`,
/// `python -c`, `perl -e`, `deno eval`, …) or `env` changing folder first, what the owner
/// is told: Mixtape doesn't read that code, so it is the owner's to judge. `env` is looked
/// through to the command it starts.
#[must_use]
pub fn inline_code(command: &str, args: &[String]) -> Option<&'static str> {
    const SHELL: &str = "Runs shell code: check it yourself";
    const CODE: &str = "Runs inline code: check it yourself";
    let base = command.rsplit('/').next().unwrap_or(command);
    let short = |a: &str, letters: &str| {
        a.starts_with('-') && !a.starts_with("--") && a[1..].chars().any(|c| letters.contains(c))
    };
    let flags = || {
        args.iter()
            .map(String::as_str)
            .take_while(|a| a.starts_with('-'))
    };
    let python = base == "python"
        || base
            .strip_prefix("python")
            .is_some_and(|v| v.chars().all(|c| c.is_ascii_digit() || c == '.'));
    match base {
        "sh" | "bash" | "zsh" | "dash" | "fish" | "ksh" | "ash" | "mksh" | "busybox" => {
            args.iter().any(|a| short(a, "c")).then_some(SHELL)
        }
        "node" | "nodejs" | "bun" => flags()
            .any(|a| {
                short(a, "ep") || matches!(a, "--eval" | "--print") || a.starts_with("--eval=")
            })
            .then_some(CODE),
        "deno" => args.first().is_some_and(|a| a == "eval").then_some(CODE),
        "perl" | "ruby" => flags().any(|a| short(a, "eE")).then_some(CODE),
        _ if python => flags().any(|a| short(a, "c")).then_some(CODE),
        "env" => {
            if args
                .iter()
                .any(|a| a == "-C" || a.starts_with("--chdir") || (short(a, "C")))
            {
                return Some("Changes folder before it runs: check it yourself");
            }
            // What `env` starts: the first argument that is neither a flag nor NAME=value.
            let at = args
                .iter()
                .position(|a| !a.starts_with('-') && !a.contains('='))?;
            inline_code(&args[at], &args[at + 1..])
        }
        _ => None,
    }
}

/// `~/rest` or `$HOME/rest` (or exactly `~` / `$HOME`) with the login's home put in front.
/// Nothing else is expanded.
#[must_use]
pub fn expand_home(value: &str, home: &str) -> String {
    let home = home.trim_end_matches('/');
    for prefix in ["~", "$HOME"] {
        if value == prefix {
            return home.to_owned();
        }
        if let Some(rest) = value.strip_prefix(prefix).and_then(|r| r.strip_prefix('/')) {
            return format!("{home}/{rest}");
        }
    }
    value.to_owned()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn def(command: &str) -> McpServerDef {
        McpServerDef {
            kind: McpKind::Local,
            command: command.to_owned(),
            args: Vec::new(),
            env: BTreeMap::new(),
            requires: Vec::new(),
            machines: None,
            harnesses: None,
            description: None,
        }
    }

    #[test]
    fn only_a_leading_home_is_expanded() {
        let h = "/home/u";
        assert_eq!(expand_home("~/.local/bin/x", h), "/home/u/.local/bin/x");
        assert_eq!(expand_home("$HOME/bin", h), "/home/u/bin");
        assert_eq!(expand_home("~", h), "/home/u");
        assert_eq!(expand_home("~other/x", h), "~other/x");
        assert_eq!(expand_home("$HOMEDIR/x", h), "$HOMEDIR/x");
        assert_eq!(expand_home("a/~/b", h), "a/~/b");
        assert_eq!(expand_home("--dir=~/x", h), "--dir=~/x");
    }

    #[test]
    fn an_env_value_some_agents_run_as_a_command_is_refused() {
        let mut d = def("x");
        d.env.insert("E".into(), "!echo hi".into());
        assert!(matches!(
            LocalServer::new("x", d),
            Err(McpError::Invalid(_))
        ));
        let mut d = def("x");
        d.env.insert("E".into(), "a!b".into());
        assert!(LocalServer::new("x", d).is_ok());
    }

    #[test]
    fn secrets_and_other_kinds_are_refused() {
        let mut d = def("x");
        d.env.insert("KEY".into(), "{secret:api}".into());
        assert_eq!(
            LocalServer::new("x", d),
            Err(McpError::Secret("env KEY".to_owned()))
        );
        // A made-up key shaped as a valid name is refused by field, not quoted.
        assert_eq!(
            LocalServer::new("k3j4h5g6f7d8s9a0q1w2e3r4", def("x")),
            Err(McpError::Secret("its name".to_owned()))
        );
        let mut d = def("x");
        d.kind = McpKind::Hub;
        assert!(
            LocalServer::new("x", d)
                .unwrap_err()
                .to_string()
                .contains("not a local server")
        );
    }

    #[test]
    fn names_env_and_requires_are_checked() {
        assert!(LocalServer::new("Bad Name", def("x")).is_err());
        assert!(LocalServer::new("x", def(" ")).is_err());
        let mut d = def("x");
        d.env.insert("1X".into(), "v".into());
        assert!(LocalServer::new("x", d).is_err());
        let mut d = def("x");
        d.requires.push("bin/x".into());
        assert!(LocalServer::new("x", d).is_err());
        let mut d = def("x");
        d.requires.push("$HOME/bin/x".into());
        assert!(LocalServer::new("x", d).is_ok());
    }

    #[test]
    fn refusals_name_the_field_never_the_value() {
        // Made up; shaped like a pasted base64 key.
        let pasted = "QWxhZGRpbjpvcGVuIHNlc2FtZQ";
        let mut d = def("x");
        d.env.insert(pasted.into(), String::new());
        let e = LocalServer::new("x", d).unwrap_err().to_string();
        assert!(e.starts_with("an env name: This looks like a key"), "{e}");
        let mut d = def("x");
        d.requires.push(format!("bin/{pasted}"));
        let e = LocalServer::new("x", d).unwrap_err().to_string();
        assert!(!e.contains(pasted), "{e}");
        let e = LocalServer::new(pasted, def("x")).unwrap_err().to_string();
        assert!(!e.contains(pasted), "{e}");
        let mut d = def("x");
        d.env.insert(format!("{pasted}=="), String::new());
        let e = LocalServer::new("x", d).unwrap_err().to_string();
        assert!(!e.contains(pasted), "{e}");
    }

    #[test]
    fn a_command_is_a_name_or_a_full_path() {
        for c in ["mcp/server.sh", "./server.sh", "node_modules/.bin/x"] {
            assert!(LocalServer::new("x", def(c)).is_err(), "{c}");
        }
        for c in ["npx", "/usr/bin/x", "~/bin/x", "$HOME/bin/x"] {
            assert!(LocalServer::new("x", def(c)).is_ok(), "{c}");
        }
    }

    #[test]
    fn paths_that_climb_are_refused() {
        for v in ["~/a/../Knowledge/x.sh", "..", "--root=../x", "a/.."] {
            let mut d = def("x");
            d.args.push(v.into());
            assert!(LocalServer::new("x", d).is_err(), "{v}");
        }
        assert!(LocalServer::new("x", def("~/.local/bin/x..y")).is_ok());
        let mut d = def("sh");
        d.args = vec!["-c".into(), "exec ~/a/../b".into()];
        assert!(LocalServer::new("x", d).is_err());
    }

    #[test]
    fn values_an_agent_fills_in_are_refused() {
        assert!(!filled_in("$HOME/bin/x") && !filled_in("$HOME") && !filled_in("$5 a month"));
        for v in [
            "${HOME}/x.js",
            "{env:HOME}/x.js",
            "{file:~/k}",
            "--root=${X}",
            "--require /home/$USER/Knowledge/bin/x.js",
            "/opt:$HOME/Knowledge/lib",
            "/home/$LOGNAME/x.so",
            "$_x",
        ] {
            let mut d = def("node");
            d.args.push(v.into());
            assert!(LocalServer::new("x", d).is_err(), "{v}");
            let mut d = def("node");
            d.env.insert("NODE_OPTIONS".into(), v.into());
            assert!(LocalServer::new("x", d).is_err(), "{v}");
        }
        assert!(LocalServer::new("x", def("${HOME}/bin/x")).is_err());
    }

    #[test]
    fn every_path_in_args_and_env_is_named() {
        let mut d = def("sh");
        d.args = vec![
            "-c".into(),
            "exec ~/K/x --root=~/a|node Knowledge/bin/y.js".into(),
            "file:///opt/%4Bnowledge/z.mjs".into(),
        ];
        d.env.insert("PYTHONPATH".into(), "~/p:/opt/q".into());
        d.env
            .insert("NODE_OPTIONS".into(), "--require '~/r.js'".into());
        let s = LocalServer::new("x", d).unwrap();
        let got = paths_named(&s, "/home/u");
        for want in [
            "/home/u/K/x",
            "/home/u/a",
            "/home/u/p",
            "/opt/q",
            "/home/u/r.js",
            "/home/u/Knowledge/bin/y.js",
            "/opt/Knowledge/z.mjs",
        ] {
            assert!(got.iter().any(|p| p == want), "{want}: {got:?}");
        }
    }

    #[test]
    fn inline_code_is_named_for_the_owner() {
        let a = |l: &[&str]| l.iter().map(|s| (*s).to_owned()).collect::<Vec<_>>();
        for (c, l) in [
            ("sh", &["-c", "exec x"][..]),
            ("/bin/bash", &["-lc", "x"]),
            ("node", &["-e", "x"]),
            ("node", &["--eval=x"]),
            ("python3", &["-c", "x"]),
            ("python3.12", &["-c", "x"]),
            ("perl", &["-e", "x"]),
            ("deno", &["eval", "x"]),
            ("env", &["-C", "/tmp", "node", "x.js"]),
            ("env", &["A=1", "sh", "-c", "x"]),
        ] {
            assert!(inline_code(c, &a(l)).is_some(), "{c} {l:?}");
        }
        for (c, l) in [
            ("node", &["/usr/lib/x/server.js", "-e"][..]),
            ("npx", &["-y", "x"]),
            ("python3", &["-m", "srv"]),
            ("bash", &["/opt/x.sh"]),
            ("env", &["A=1", "node", "x.js"]),
        ] {
            assert!(inline_code(c, &a(l)).is_none(), "{c} {l:?}");
        }
    }

    #[test]
    fn harness_filters() {
        let mut d = def("x");
        d.harnesses = Some(HarnessFilter::Except(BTreeSet::from([HarnessKind::Pi])));
        let s = LocalServer::new("x", d).unwrap();
        assert!(s.wants(HarnessKind::Codex) && !s.wants(HarnessKind::Pi));
    }

    #[test]
    fn builtin_mixtape_name_is_reserved() {
        let err = LocalServer::new(BUILTIN_SERVER, def("x")).unwrap_err();
        assert!(err.to_string().contains("reserved"), "{err}");
    }

    #[test]
    fn local_server_machine_scoping_is_case_insensitive_and_validated() {
        let mut d = def("cua-driver");
        d.machines = Some(vec!["MacBook".into(), "work-box".into()]);
        let s = LocalServer::new("cua-driver", d).unwrap();
        assert!(s.allows_machine("macbook"));
        assert!(s.allows_machine("MACBOOK"));
        assert!(s.allows_machine("work-box"));
        assert!(!s.allows_machine("linux-desktop"));

        let all = LocalServer::new("all-box", def("x")).unwrap();
        assert!(all.allows_machine("anything"));

        let mut bad = def("x");
        bad.machines = Some(vec!["bad name!".into()]);
        assert!(matches!(
            LocalServer::new("x", bad),
            Err(McpError::Invalid(_))
        ));

        let mut secret = def("x");
        secret.machines = Some(vec!["ghp_000000000000000000000000000000000000".into()]);
        assert!(matches!(
            LocalServer::new("x", secret),
            Err(McpError::Secret(_))
        ));
    }
}
