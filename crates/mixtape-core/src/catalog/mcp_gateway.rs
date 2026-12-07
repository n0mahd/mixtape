//! MCP servers behind the hub's gateway: `kind = "hub"` (a stdio command the hub runs) and
//! `kind = "remote"` (an HTTP server the hub forwards to). Agents reach both through the
//! gateway with their machine's gateway token; the key a server needs stays in the hub's
//! keystore and is named here only by a `{secret:<name>}` reference.
//!
//! ```toml
//! [servers.search]
//! kind = "remote"
//! url = "https://mcp.example.com/mcp"
//! key = "search"                 # a keystore name
//! header = "bearer"              # Authorization: Bearer <key> (default), or a header name
//! tools = ["search", "fetch"]    # only these tools (all when absent)
//! machines = ["laptop"]          # only these machines (all paired machines when absent)
//! harnesses = { only = ["claude-code"] }
//!
//! [servers.github]
//! kind = "hub"
//! command = "/usr/local/bin/github-mcp-server"
//! args = ["stdio"]
//! env = { GITHUB_TOKEN = "{secret:github}", READ_ONLY = "1" }
//! network = false                # no network at all (on when absent: servers call APIs)
//! ```
//!
//! Every other value goes through the same secret detector as a local server's: a literal
//! key is refused, and `{secret:<name>}` (a whole env value) is the one way to name one.

use std::collections::{BTreeMap, BTreeSet};

use serde::Deserialize;

use super::mcp::{BUILTIN_SERVER, HarnessFilter, META_SERVER, McpError, McpKind, filled_in};
use super::secret::{key_like_name, looks_secret, secret_env, secret_in_command};
use crate::kernel::{HarnessKind, Slug};

/// A key name in the hub's keystore: lowercase letters, digits, `.`, `-`, `_`, starting
/// with a letter or digit, at most 64 bytes.
#[must_use]
pub fn valid_key_name(name: &str) -> bool {
    let mut bytes = name.bytes();
    !name.is_empty()
        && name.len() <= 64
        && bytes
            .next()
            .is_some_and(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
        && bytes.all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b"._-".contains(&b))
}

/// The key name in a whole-value `{secret:<name>}` reference.
#[must_use]
pub fn secret_ref(value: &str) -> Option<&str> {
    value
        .strip_prefix("{secret:")?
        .strip_suffix('}')
        .filter(|n| valid_key_name(n))
}

/// One `[servers.<name>]` table of kind `hub` or `remote`, as written.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct GatewayDef {
    pub kind: McpKind,
    pub command: Option<String>,
    #[serde(default)]
    pub args: Vec<String>,
    #[serde(default)]
    pub env: BTreeMap<String, String>,
    pub url: Option<String>,
    pub key: Option<String>,
    pub header: Option<String>,
    pub tools: Option<Vec<String>>,
    /// Tools that pause for human passkey approval on the hub before running.
    pub approve_tools: Option<Vec<String>>,
    /// Require human passkey approval for any tool annotated as destructive.
    #[serde(default)]
    pub approve_destructive: bool,
    /// Authentication mode for remote servers: omit for static `key`, or `"oauth2"`.
    pub auth: Option<String>,
    /// Optional `OAuth2` configuration for `auth = "oauth2"` remote servers.
    #[serde(default)]
    pub oauth_scopes: Vec<String>,
    pub oauth_client_id: Option<String>,
    /// Keystore secret name holding the `OAuth2` client secret (when not using public PKCE).
    pub oauth_client_secret: Option<String>,
    pub oauth_authorize_url: Option<String>,
    pub oauth_token_url: Option<String>,
    pub machines: Option<Vec<String>>,
    pub harnesses: Option<HarnessFilter>,
    pub description: Option<String>,
    /// A hub server's network: on unless `false`.
    pub network: Option<bool>,
}

/// How the key is added to an upstream request.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum KeyHeader {
    /// `Authorization: Bearer <key>`.
    Bearer,
    /// `<name>: <key>`, such as `X-Api-Key`.
    Named(String),
}

/// An environment value of a hub-run command.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum EnvValue {
    Plain(String),
    /// `{secret:<name>}`: read from the keystore when the command starts.
    Secret(String),
}

/// Hub-managed `OAuth2` configuration for a remote MCP server.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct OAuthSpec {
    /// Keystore name holding the sealed `OAuth2` token bundle JSON.
    pub token_key: String,
    pub scopes: Vec<String>,
    pub client_id: Option<String>,
    pub client_secret_key: Option<String>,
    pub authorize_url: Option<String>,
    pub token_url: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum GatewayKind {
    /// A stdio command the hub runs.
    Hub {
        command: String,
        args: Vec<String>,
        env: BTreeMap<String, EnvValue>,
        /// Whether its sandbox shares the hub's network.
        network: bool,
    },
    /// An HTTP server the hub forwards to.
    Remote {
        url: String,
        key: Option<String>,
        header: KeyHeader,
        oauth: Option<Box<OAuthSpec>>,
    },
}

/// A checked hub or remote server.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct GatewayServer {
    pub name: Slug,
    pub kind: GatewayKind,
    /// Only these tools, when set.
    pub tools: Option<BTreeSet<String>>,
    /// Tools that require explicit human approval before executing.
    pub approve_tools: BTreeSet<String>,
    /// Require human approval for any tool annotated `destructiveHint: true` (and not read-only).
    pub approve_destructive: bool,
    /// Only these machines (lowercase), when set.
    pub machines: Option<BTreeSet<String>>,
    pub harnesses: Option<HarnessFilter>,
    pub description: Option<String>,
}

fn is_header_name(h: &str) -> bool {
    const RESERVED: &[&str] = &[
        "host",
        "content-length",
        "content-type",
        "transfer-encoding",
        "connection",
        "cookie",
        "accept",
        "mcp-session-id",
        "mcp-protocol-version",
        "mcp-method",
        "mcp-name",
        "last-event-id",
    ];
    !h.is_empty()
        && h.len() <= 64
        && h.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-')
        && !RESERVED.contains(&h.to_ascii_lowercase().as_str())
        && !h.to_ascii_lowercase().starts_with("mcp-param-")
}

/// `https://…`, or `http://` to the hub itself only, written as a loopback address
/// (`127.0.0.1`, `[::1]`), never a name that DNS could point elsewhere.
fn checked_url(url: &str) -> Result<String, McpError> {
    let bad = |m: &str| Err(McpError::Invalid(m.to_owned()));
    let Some((scheme, rest)) = url.split_once("://") else {
        return bad("`url` must start with https://");
    };
    let authority = rest.split(['/', '?', '#']).next().unwrap_or_default();
    if !authority.is_ascii() {
        return bad("`url`'s host must be written in ASCII (punycode, xn--…)");
    }
    if authority.is_empty() || authority.contains('@') {
        return bad("`url` needs a host and no user name or password");
    }
    if url.contains("{secret:") || looks_secret(url) {
        return Err(McpError::Secret("its url".to_owned()));
    }
    if url.contains(|c: char| c.is_whitespace() || c.is_control() || c == '\\') {
        return bad("`url` can't hold spaces, control characters or `\\`");
    }
    let (host, port) = if authority.starts_with('[') {
        let end = authority.find(']').unwrap_or(0);
        let after = &authority[end + 1..];
        if end == 0
            || authority[1..end].parse::<std::net::Ipv6Addr>().is_err()
            || !(after.is_empty() || after.starts_with(':'))
        {
            return bad("`url`'s IPv6 host must be a whole address in `[…]`");
        }
        (&authority[..=end], after.strip_prefix(':'))
    } else {
        match authority.split_once(':') {
            Some((h, p)) => (h, Some(p)),
            None => (authority, None),
        }
    };
    if host.is_empty()
        || !(host.starts_with('[')
            || host
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'.' || b == b'-'))
    {
        return bad("`url`'s host must be a name or an IP address");
    }
    if port.is_some_and(|p| {
        !p.bytes().all(|b| b.is_ascii_digit()) || !matches!(p.parse::<u16>(), Ok(1..))
    }) {
        return bad("`url`'s port must be a number from 1 to 65535");
    }
    match scheme.to_ascii_lowercase().as_str() {
        "https" => Ok(url.to_owned()),
        "http" if matches!(host, "127.0.0.1" | "[::1]") => Ok(url.to_owned()),
        _ => bad("`url` must be https (http only to the hub's own machine, as 127.0.0.1 or [::1])"),
    }
}

/// A plain env name: letters, digits and `_`, not starting with a digit, and not one that
/// takes over how the command starts ([`loader_env`]).
#[must_use]
pub fn is_env_name(k: &str) -> bool {
    let mut chars = k.chars();
    k.len() <= 128
        && chars
            .next()
            .is_some_and(|c| c.is_ascii_alphabetic() || c == '_')
        && chars.all(|c| c.is_ascii_alphanumeric() || c == '_')
        && !loader_env(k)
}

/// Env names read before a command runs a line of its own, or that redirect what it loads:
/// the dynamic linker's (`LD_*`), glibc's (`MALLOC_*` and these), a shell's start-up
/// files, and `HOME` and `PATH`, which the hub sets itself.
const LOADER_ENV: &[&str] = &[
    "GCONV_PATH",
    "GLIBC_TUNABLES",
    "HOSTALIASES",
    "LOCALDOMAIN",
    "RES_OPTIONS",
    "LOCPATH",
    "NLSPATH",
    "GETCONF_DIR",
    "RESOLV_HOST_CONF",
    "NIS_PATH",
    "IFS",
    "BASH_ENV",
    "ENV",
    "ZDOTDIR",
    "HOME",
    "PATH",
];

/// Whether env name `k` is one a hub-run command may never be given ([`LOADER_ENV`]),
/// in any case.
#[must_use]
pub fn loader_env(k: &str) -> bool {
    let up = k.to_ascii_uppercase();
    up.starts_with("LD_") || up.starts_with("MALLOC_") || LOADER_ENV.contains(&up.as_str())
}

/// Names as a set, each one a plain word (tool names, machine names).
fn names(
    list: Option<Vec<String>>,
    what: &str,
    lower: bool,
) -> Result<Option<BTreeSet<String>>, McpError> {
    let Some(list) = list else { return Ok(None) };
    let mut out = BTreeSet::new();
    for n in list {
        let ok = !n.is_empty()
            && n.len() <= 128
            && n.chars()
                .all(|c| c.is_ascii_alphanumeric() || "._-/".contains(c));
        if !ok {
            return Err(McpError::Invalid(format!(
                "`{what}` holds a name that isn't letters, digits, `.`, `_`, `-` or `/`"
            )));
        }
        if looks_secret(&n) {
            return Err(McpError::Secret(format!("`{what}`")));
        }
        out.insert(if lower { n.to_ascii_lowercase() } else { n });
    }
    Ok(Some(out))
}

impl GatewayServer {
    /// Checks one hub or remote server.
    ///
    /// # Errors
    /// A field belongs to the other kind, a required one is missing, a literal value looks
    /// like a key (only `{secret:<name>}` may name one), or a value is otherwise invalid.
    /// Errors name the field, never the value.
    pub fn new(name: &str, def: GatewayDef) -> Result<Self, McpError> {
        let name = Slug::new(name).map_err(|_| {
            McpError::Invalid(
                "its name must be lowercase a-z, 0-9 and single hyphens, up to 64 characters"
                    .to_owned(),
            )
        })?;
        if name.as_str() == BUILTIN_SERVER || name.as_str() == META_SERVER {
            return Err(McpError::Invalid(format!(
                "the name {:?} is reserved by Mixtape's MCP gateway",
                name.as_str()
            )));
        }
        if looks_secret(name.as_str()) {
            return Err(McpError::Secret("its name".to_owned()));
        }
        if def.description.as_deref().is_some_and(looks_secret) {
            return Err(McpError::Secret("its description".to_owned()));
        }
        let tools = names(def.tools.clone(), "tools", false)?;
        let approve_tools =
            names(def.approve_tools.clone(), "approve_tools", false)?.unwrap_or_default();
        let approve_destructive = def.approve_destructive;
        let machines = names(def.machines.clone(), "machines", true)?;
        let kind = match def.kind {
            McpKind::Local => {
                return Err(McpError::Invalid("not a hub or remote server".to_owned()));
            }
            McpKind::Remote => remote(name.as_str(), &def)?,
            McpKind::Hub => {
                for (field, set) in [
                    ("url", def.url.is_some()),
                    ("key", def.key.is_some()),
                    ("header", def.header.is_some()),
                    ("auth", def.auth.is_some()),
                    ("oauth_scopes", !def.oauth_scopes.is_empty()),
                    ("oauth_client_id", def.oauth_client_id.is_some()),
                    ("oauth_client_secret", def.oauth_client_secret.is_some()),
                    ("oauth_authorize_url", def.oauth_authorize_url.is_some()),
                    ("oauth_token_url", def.oauth_token_url.is_some()),
                ] {
                    if set {
                        return Err(McpError::Invalid(format!(
                            "`{field}` is only for servers reached by URL; this one names its keys in `env`"
                        )));
                    }
                }
                let command = def
                    .command
                    .filter(|c| !c.trim().is_empty())
                    .ok_or_else(|| McpError::Invalid("`command` is missing".to_owned()))?;
                hub(&command, &def.args, &def.env)?;
                let env = def
                    .env
                    .into_iter()
                    .map(|(k, v)| {
                        let v = secret_ref(&v).map_or_else(
                            || EnvValue::Plain(v.clone()),
                            |n| EnvValue::Secret(n.to_owned()),
                        );
                        (k, v)
                    })
                    .collect();
                GatewayKind::Hub {
                    command,
                    args: def.args,
                    env,
                    network: def.network.unwrap_or(true),
                }
            }
        };
        Ok(Self {
            name,
            kind,
            tools,
            approve_tools,
            approve_destructive,
            machines,
            harnesses: def.harnesses,
            description: def.description,
        })
    }

    #[must_use]
    pub fn allows_tool(&self, tool: &str) -> bool {
        self.tools.as_ref().is_none_or(|t| t.contains(tool))
    }

    /// Whether calling `tool` must pause for explicit human approval on the hub.
    #[must_use]
    pub fn requires_approval(&self, tool: &str, is_destructive: bool) -> bool {
        self.approve_tools.contains(tool) || (self.approve_destructive && is_destructive)
    }

    /// Whether this server uses hub-managed `OAuth2`.
    #[must_use]
    pub fn is_oauth(&self) -> bool {
        matches!(&self.kind, GatewayKind::Remote { oauth: Some(_), .. })
    }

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

    /// The keystore names this server uses, sorted.
    #[must_use]
    pub fn key_names(&self) -> Vec<String> {
        let mut out: Vec<String> = match &self.kind {
            GatewayKind::Remote { key, oauth, .. } => {
                let mut v: Vec<String> = key.iter().cloned().collect();
                if let Some(o) = oauth {
                    v.push(o.token_key.clone());
                    if let Some(cs) = &o.client_secret_key {
                        v.push(cs.clone());
                    }
                }
                v
            }
            GatewayKind::Hub { env, .. } => env
                .values()
                .filter_map(|v| match v {
                    EnvValue::Secret(n) => Some(n.clone()),
                    EnvValue::Plain(_) => None,
                })
                .collect(),
        };
        out.sort();
        out.dedup();
        out
    }
}

/// A remote server's own fields.
fn remote(server_name: &str, def: &GatewayDef) -> Result<GatewayKind, McpError> {
    for (field, set) in [
        ("command", def.command.is_some()),
        ("args", !def.args.is_empty()),
        ("env", !def.env.is_empty()),
        ("network", def.network.is_some()),
    ] {
        if set {
            return Err(McpError::Invalid(format!(
                "`{field}` is only for servers that run a command; this one has a `url`"
            )));
        }
    }
    let url = checked_url(
        def.url
            .as_deref()
            .ok_or_else(|| McpError::Invalid("`url` is missing".to_owned()))?,
    )?;
    if let Some(k) = &def.key
        && !valid_key_name(k)
    {
        return Err(McpError::Invalid(
            "`key` must be a keystore name: lowercase letters, digits, `.`, `-` and `_`".to_owned(),
        ));
    }
    // The name of a key, not a key: a name that looks like one is refused.
    if def.key.as_deref().is_some_and(looks_secret) {
        return Err(McpError::Secret("`key`".to_owned()));
    }
    let is_oauth = match def.auth.as_deref() {
        None => false,
        Some("oauth2") => true,
        Some(_) => {
            return Err(McpError::Invalid(
                "`auth` must be \"oauth2\" (or omit it for a static `key`)".to_owned(),
            ));
        }
    };
    if is_oauth {
        return remote_oauth(server_name, url, def);
    }
    for (field, set) in [
        ("oauth_scopes", !def.oauth_scopes.is_empty()),
        ("oauth_client_id", def.oauth_client_id.is_some()),
        ("oauth_client_secret", def.oauth_client_secret.is_some()),
        ("oauth_authorize_url", def.oauth_authorize_url.is_some()),
        ("oauth_token_url", def.oauth_token_url.is_some()),
    ] {
        if set {
            return Err(McpError::Invalid(format!(
                "`{field}` requires `auth = \"oauth2\"`"
            )));
        }
    }
    let header = match def.header.as_deref() {
        None | Some("bearer") => KeyHeader::Bearer,
        Some(h) if looks_secret(h) => return Err(McpError::Secret("`header`".to_owned())),
        Some(h) if is_header_name(h) => KeyHeader::Named(h.to_owned()),
        Some(_) => {
            return Err(McpError::Invalid(
                "`header` must be \"bearer\" or a header name such as X-Api-Key".to_owned(),
            ));
        }
    };
    if def.header.is_some() && def.key.is_none() {
        return Err(McpError::Invalid(
            "`header` says how to send `key`, which is missing".to_owned(),
        ));
    }
    Ok(GatewayKind::Remote {
        url,
        key: def.key.clone(),
        header,
        oauth: None,
    })
}

fn remote_oauth(server_name: &str, url: String, def: &GatewayDef) -> Result<GatewayKind, McpError> {
    if def.header.is_some() {
        return Err(McpError::Invalid(
            "`header` isn't used with `auth = \"oauth2\"` (OAuth2 always sends Bearer)".to_owned(),
        ));
    }
    let token_key = def
        .key
        .clone()
        .unwrap_or_else(|| format!("oauth.{server_name}"));
    if !valid_key_name(&token_key) {
        return Err(McpError::Invalid(
            "OAuth token key name is invalid; set `key` to a valid keystore name".to_owned(),
        ));
    }
    if let Some(cid) = &def.oauth_client_id
        && (cid.trim().is_empty() || cid.len() > 256 || looks_secret(cid))
    {
        return Err(McpError::Secret("`oauth_client_id`".to_owned()));
    }
    if let Some(cs) = &def.oauth_client_secret {
        if !valid_key_name(cs) {
            return Err(McpError::Invalid(
                "`oauth_client_secret` must be a keystore name, never the secret itself".to_owned(),
            ));
        }
        if looks_secret(cs) {
            return Err(McpError::Secret("`oauth_client_secret`".to_owned()));
        }
    }
    for s in &def.oauth_scopes {
        if s.is_empty() || s.len() > 128 || s.contains(char::is_whitespace) || looks_secret(s) {
            return Err(McpError::Invalid(
                "`oauth_scopes` entries must be non-empty scope tokens".to_owned(),
            ));
        }
    }
    let authorize_url = def
        .oauth_authorize_url
        .as_deref()
        .map(checked_url)
        .transpose()?;
    let token_url = def
        .oauth_token_url
        .as_deref()
        .map(checked_url)
        .transpose()?;
    Ok(GatewayKind::Remote {
        url,
        key: None,
        header: KeyHeader::Bearer,
        oauth: Some(Box::new(OAuthSpec {
            token_key,
            scopes: def.oauth_scopes.clone(),
            client_id: def.oauth_client_id.clone(),
            client_secret_key: def.oauth_client_secret.clone(),
            authorize_url,
            token_url,
        })),
    })
}

/// A hub-run command's values: the rules of a local server's, with `{secret:<name>}` as a
/// whole env value the one allowed way to name a key.
fn hub(command: &str, args: &[String], env: &BTreeMap<String, String>) -> Result<(), McpError> {
    if command.contains('/') && !command.starts_with('/') && !command.starts_with("~/") {
        return Err(McpError::Invalid(
            "`command` must be a name on the hub's PATH or a full path (/… or ~/…)".to_owned(),
        ));
    }
    if env.keys().any(|k| key_like_name(k)) {
        return Err(McpError::Secret("an env name".to_owned()));
    }
    if let Some(k) = env.keys().find(|k| loader_env(k)) {
        return Err(McpError::Invalid(format!(
            "env {k} can't be set: it changes how the command starts (HOME and PATH are the hub's)"
        )));
    }
    if env.keys().any(|k| !is_env_name(k)) {
        return Err(McpError::Invalid(
            "an env name must be letters, digits and _, not starting with a digit".to_owned(),
        ));
    }
    if command.contains("{secret:") || looks_secret(command) {
        return Err(McpError::Secret("its command".to_owned()));
    }
    if args.iter().any(|a| a.contains("{secret:")) || secret_in_command(Some(command), args) {
        return Err(McpError::Secret(
            "an argument (keys go in `env` as \"{secret:<name>}\")".to_owned(),
        ));
    }
    for (k, v) in env {
        if v.contains("{secret:") {
            match secret_ref(v) {
                None => {
                    return Err(McpError::Invalid(format!(
                        "env {k}: a key reference must be the whole value, \"{{secret:<name>}}\""
                    )));
                }
                Some(name) if looks_secret(name) => {
                    return Err(McpError::Secret(format!("env {k}")));
                }
                Some(_) => {}
            }
        } else if secret_env(k, v) {
            return Err(McpError::Secret(format!("env {k}")));
        }
    }
    let plain = std::iter::once(command)
        .chain(args.iter().map(String::as_str))
        .chain(
            env.values()
                .map(String::as_str)
                .filter(|v| secret_ref(v).is_none()),
        );
    if plain.clone().any(|v| v.contains('\0')) {
        return Err(McpError::Invalid(
            "a value holds a NUL character".to_owned(),
        ));
    }
    if plain.clone().any(filled_in) {
        return Err(McpError::Invalid(
            "a value uses `$NAME`, `${…}`, `{env:…}` or `{file:…}`; write it out in full"
                .to_owned(),
        ));
    }
    if env.values().any(|v| v.starts_with('!')) {
        return Err(McpError::Invalid(
            "an env value starts with `!`; write the value out in full".to_owned(),
        ));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn def(kind: McpKind) -> GatewayDef {
        GatewayDef {
            kind,
            command: None,
            args: Vec::new(),
            env: BTreeMap::new(),
            url: None,
            key: None,
            header: None,
            tools: None,
            approve_tools: None,
            approve_destructive: false,
            auth: None,
            oauth_scopes: Vec::new(),
            oauth_client_id: None,
            oauth_client_secret: None,
            oauth_authorize_url: None,
            oauth_token_url: None,
            machines: None,
            harnesses: None,
            description: None,
            network: None,
        }
    }

    #[test]
    fn oauth2_and_approval_rules_are_validated() {
        let mut d = def(McpKind::Remote);
        d.url = Some("https://mcp.linear.app/mcp".into());
        d.auth = Some("oauth2".into());
        d.approve_tools = Some(vec!["delete_issue".into()]);
        d.approve_destructive = true;
        let s = GatewayServer::new("linear", d).unwrap();
        assert!(s.is_oauth());
        assert_eq!(s.key_names(), ["oauth.linear"]);
        assert!(s.requires_approval("delete_issue", false));
        assert!(s.requires_approval("drop_team", true));
        assert!(!s.requires_approval("list_issues", false));

        // Reserved meta-server name "all" is rejected.
        let mut bad = def(McpKind::Remote);
        bad.url = Some("https://mcp.example.com/mcp".into());
        assert!(GatewayServer::new("all", bad).is_err());
    }

    #[test]
    fn a_remote_server_names_its_key_and_header() {
        let mut d = def(McpKind::Remote);
        d.url = Some("https://mcp.example.com/mcp".into());
        d.key = Some("search".into());
        d.header = Some("X-Api-Key".into());
        d.tools = Some(vec!["search".into()]);
        d.machines = Some(vec!["Laptop".into()]);
        let s = GatewayServer::new("search", d).unwrap();
        assert_eq!(s.key_names(), ["search"]);
        assert!(s.allows_machine("laptop") && !s.allows_machine("desk"));
        assert!(s.allows_tool("search") && !s.allows_tool("delete"));
        assert!(matches!(
            s.kind,
            GatewayKind::Remote {
                header: KeyHeader::Named(_),
                ..
            }
        ));
    }

    #[test]
    fn a_hub_server_takes_keys_only_as_whole_references() {
        let mut d = def(McpKind::Hub);
        d.command = Some("github-mcp".into());
        d.env
            .insert("GITHUB_TOKEN".into(), "{secret:github}".into());
        d.env.insert("MODE".into(), "read".into());
        let s = GatewayServer::new("github", d.clone()).unwrap();
        assert_eq!(s.key_names(), ["github"]);

        let mut partial = d.clone();
        partial
            .env
            .insert("AUTH".into(), "Bearer {secret:github}".into());
        assert!(GatewayServer::new("github", partial).is_err());
        let mut in_args = d.clone();
        in_args.args = vec!["--token={secret:github}".into()];
        assert!(matches!(
            GatewayServer::new("github", in_args),
            Err(McpError::Secret(_))
        ));
        // A literal key is refused, and the refusal names the field only.
        let fake = "ghp_000000000000000000000000000000000000";
        let mut literal = d.clone();
        literal.env.insert("GITHUB_TOKEN".into(), fake.into());
        let e = GatewayServer::new("github", literal)
            .unwrap_err()
            .to_string();
        assert!(e.contains("env GITHUB_TOKEN") && !e.contains(fake), "{e}");
        let mut filled = d;
        filled.env.insert("X".into(), "{file:/tmp/x}".into());
        assert!(GatewayServer::new("github", filled).is_err());
    }

    #[test]
    fn unsafe_remote_values_are_refused() {
        let url = |u: &str| {
            let mut d = def(McpKind::Remote);
            d.url = Some(u.into());
            GatewayServer::new("x", d)
        };
        assert!(url("https://example.com/mcp").is_ok());
        assert!(url("http://127.0.0.1:9000/mcp").is_ok());
        for bad in [
            "http://example.com/mcp",
            "https://user:pw@example.com/",
            "https://example.com/?k={secret:t}",
            "ftp://example.com",
            "https://exаmple.com/mcp",
        ] {
            assert!(url(bad).is_err(), "{bad}");
        }
        let mut d = def(McpKind::Remote);
        d.url = Some("https://example.com/".into());
        d.command = Some("x".into());
        assert!(GatewayServer::new("x", d.clone()).is_err());
        d.command = None;
        d.key = Some("k".into());
        d.header = Some("Host".into());
        assert!(GatewayServer::new("x", d).is_err());
        assert_eq!(secret_ref("{secret:ok}"), Some("ok"));
        assert_eq!(secret_ref("{secret:Bad}"), None);

        for bad in [
            "http://localhost:9000/mcp",
            "http://127.0.0.2/mcp",
            "https://example.com\\@evil.com/",
            "https://exa\u{7}mple.com/",
            "https://[::1/mcp",
            "https://[nope]/mcp",
            "https://[::1]x/mcp",
            "https://::1/mcp",
            "https://example.com:0/",
            "https://example.com:65536/",
            "https://example.com:+80/",
            "https://example.com:/",
            "https://exa_mple.com/",
        ] {
            assert!(url(bad).is_err(), "{bad}");
        }
        for ok in [
            "http://[::1]:9000/mcp",
            "https://[2001:db8::1]:8443/mcp",
            "https://example.com:443/mcp?x=1",
        ] {
            assert!(url(ok).is_ok(), "{ok}");
        }
        let mut net = def(McpKind::Remote);
        net.url = Some("https://example.com/".into());
        net.network = Some(false);
        assert!(
            GatewayServer::new("x", net).is_err(),
            "network is a hub server's"
        );

        let mut reserved = def(McpKind::Remote);
        reserved.url = Some("https://example.com/mcp".into());
        let err = GatewayServer::new(BUILTIN_SERVER, reserved).unwrap_err();
        assert!(err.to_string().contains("reserved"), "{err}");
    }

    #[test]
    fn env_that_takes_over_how_a_command_starts_is_refused() {
        let hub = |k: &str| {
            let mut d = def(McpKind::Hub);
            d.command = Some("srv".into());
            d.env.insert(k.into(), "/tmp/x.so".into());
            GatewayServer::new("x", d)
        };
        for bad in [
            "LD_PRELOAD",
            "LD_AUDIT",
            "LD_LIBRARY_PATH",
            "ld_preload",
            "MALLOC_CHECK_",
            "GCONV_PATH",
            "GLIBC_TUNABLES",
            "BASH_ENV",
            "HOME",
            "PATH",
            "Path",
        ] {
            assert!(!is_env_name(bad) && loader_env(bad), "{bad}");
            let e = hub(bad).unwrap_err().to_string();
            assert!(e.contains("changes how the command starts"), "{bad}: {e}");
        }
        for ok in [
            "GITHUB_TOKEN",
            "FOO",
            "API_KEY",
            "RUST_LOG",
            "HOMEBREW_X",
            "LDAP_URL",
        ] {
            assert!(is_env_name(ok) && !loader_env(ok), "{ok}");
        }
        assert!(hub("RUST_LOG").is_ok());
    }

    #[test]
    fn a_hub_server_has_the_network_unless_it_says_no() {
        let mut d = def(McpKind::Hub);
        d.command = Some("srv".into());
        let net = |d: GatewayDef| match GatewayServer::new("x", d).unwrap().kind {
            GatewayKind::Hub { network, .. } => network,
            GatewayKind::Remote { .. } => unreachable!(),
        };
        assert!(net(d.clone()));
        d.network = Some(false);
        assert!(!net(d));
    }
}
