//! MCP servers in an update: each one in `mcp.toml` that is new or changed runs by itself
//! on every machine, so the owner sees it before signing, like a hook. A removed server
//! needs no look.
//!
//! Values that look like keys are never shown: an env value or argument that
//! `mixtape_core::catalog::secret` flags reads as `••••`, and fields Mixtape doesn't know are
//! named, not shown. Such a server is refused by every machine anyway.

use crate::Sources;
use mixtape_core::catalog::MCP_FILE;
use mixtape_core::catalog::mcp::filled_in;
use mixtape_core::catalog::mcp::{MCP_MAX_BYTES, paths_in};
use mixtape_core::catalog::mcp_gateway::{secret_ref, valid_key_name};
use mixtape_core::catalog::secret::{HIDDEN, looks_secret, mask_command, secret_env};
use mixtape_git::Repo;

use super::{DiffLine, is_link, line_diff};

/// A server that is new or changed in this update.
#[derive(Clone, Debug, Default)]
pub struct McpChange {
    pub name: String,
    pub new: bool,
    pub description: String,
    /// New servers: what it runs and with what, as label and value.
    pub facts: Vec<(String, String)>,
    /// Changed servers: the change, one line per setting.
    pub diff: Vec<DiffLine>,
    /// Why machines will skip or refuse it, in words.
    pub notes: Vec<String>,
    /// A few words when it runs code Mixtape doesn't read (a shell's or interpreter's
    /// inline code), shown with the problem mark: the owner judges it.
    pub flag: String,
}

fn strings(v: Option<&toml::Value>) -> Vec<String> {
    v.and_then(toml::Value::as_array)
        .map_or_else(Vec::new, |a| {
            a.iter()
                .map(|x| x.as_str().map_or_else(|| x.to_string(), str::to_owned))
                .collect()
        })
}

fn text(v: Option<&toml::Value>) -> String {
    match v {
        Some(toml::Value::String(s)) => s.clone(),
        Some(other) => other.to_string(),
        None => String::new(),
    }
}

/// "Every agent", "Only codex, pi", "All except antigravity".
fn agents(v: Option<&toml::Value>) -> String {
    let Some(t) = v.and_then(toml::Value::as_table) else {
        return "Every agent".to_owned();
    };
    let list = |k: &str| strings(t.get(k)).join(", ");
    if t.contains_key("only") {
        format!("Only {}", list("only"))
    } else if t.contains_key("except") {
        format!("All except {}", list("except"))
    } else {
        "(not understood)".to_owned()
    }
}

/// The server's settings as label and value, secrets hidden, in a fixed order.
/// A value in quotes, with quotes, backslashes, line breaks and every control or
/// direction-changing character written as an escape, so what shows is what runs.
#[must_use]
pub fn quoted(value: &str) -> String {
    format!("\"{}\"", escaped(value, true))
}

/// `value` with control and direction-changing characters written as `\u{…}`, so what is
/// shown reads in the order it runs; `quotes` also escapes `"` and `\` for [`quoted`].
#[must_use]
pub fn escaped(value: &str, quotes: bool) -> String {
    let mut out = String::with_capacity(value.len());
    for c in value.chars() {
        // Direction marks, zero-width and other invisible format characters.
        let bidi = matches!(c, '\u{00AD}' | '\u{061C}' | '\u{180E}' | '\u{200B}'..='\u{200F}' | '\u{202A}'..='\u{202E}' | '\u{2060}'..='\u{2069}' | '\u{FEFF}');
        match c {
            '"' if quotes => out.push_str("\\\""),
            '\\' if quotes => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\t' => out.push_str("\\t"),
            c if c.is_control() || bidi => {
                use std::fmt::Write as _;
                let _ = write!(out, "\\u{{{:04X}}}", u32::from(c));
            }
            c => out.push(c),
        }
    }
    out
}

/// A value as shown: quoted, and marked when the agent fills it in.
fn shown(value: &str) -> String {
    if value.starts_with('!') {
        format!("{} (run as a shell command by some agents)", quoted(value))
    } else if filled_in(value) {
        format!("{} (filled in by the agent)", quoted(value))
    } else {
        quoted(value)
    }
}

/// A hub or remote server's own facts: where it runs or what it reaches, the keys it
/// uses by name only, and what agents get instead of a key.
fn gateway_facts(kind: &str, t: &toml::Table, out: &mut Vec<(String, String)>) {
    if kind == "remote" {
        let url = text(t.get("url"));
        out.push((
            "URL".to_owned(),
            if looks_secret(&url) {
                HIDDEN.to_owned()
            } else {
                quoted(&url)
            },
        ));
        let key = text(t.get("key"));
        if !key.is_empty() {
            let name = if valid_key_name(&key) {
                key
            } else {
                HIDDEN.to_owned()
            };
            let how = match text(t.get("header")).as_str() {
                "" | "bearer" => "as Authorization: Bearer".to_owned(),
                h if !looks_secret(h) => format!("as {}", escaped(h, false)),
                _ => String::new(),
            };
            out.push((
                "Key".to_owned(),
                format!("{name} from the hub's keystore, sent {how}")
                    .trim_end()
                    .to_owned(),
            ));
        }
    }
    for (label, field) in [("Tools", "tools"), ("Machines", "machines")] {
        let list = strings(t.get(field));
        let shown: Vec<String> = list
            .iter()
            .map(|n| {
                if looks_secret(n) {
                    HIDDEN.to_owned()
                } else {
                    escaped(n, false)
                }
            })
            .collect();
        out.push((
            label.to_owned(),
            if shown.is_empty() {
                "All".to_owned()
            } else {
                shown.join(", ")
            },
        ));
    }
    out.push((
        "Agents get".to_owned(),
        "Gateway address and token file (Claude Code, OpenCode, Pi); never a key".to_owned(),
    ));
}

fn facts(t: &toml::Table) -> Vec<(String, String)> {
    let mut out = Vec::new();
    let kind = text(t.get("kind"));
    if kind != "local" {
        out.push((
            "Kind".to_owned(),
            match kind.as_str() {
                "hub" => "hub: runs on the hub, reached through its gateway".to_owned(),
                "remote" => "remote: reached through the hub's gateway".to_owned(),
                _ => escaped(&kind, false),
            },
        ));
    }
    if kind == "remote" {
        gateway_facts(&kind, t, &mut out);
        out.push(("Agents".to_owned(), agents(t.get("harnesses"))));
        return out;
    }
    out.push(("Runs".to_owned(), shown(&text(t.get("command")))));
    let args = mask_command(Some(&text(t.get("command"))), &strings(t.get("args")));
    if !args.is_empty() {
        let list: Vec<String> = args
            .iter()
            .map(|a| {
                if a.contains(HIDDEN) {
                    a.clone()
                } else {
                    shown(a)
                }
            })
            .collect();
        out.push(("Args".to_owned(), list.join(", ")));
    }
    if let Some(env) = t.get("env").and_then(toml::Value::as_table) {
        for (k, v) in env {
            let value = text(Some(v));
            let (name, value) = if kind == "hub"
                && let Some(key) = secret_ref(&value)
            {
                (quoted(k), format!("key {key} from the hub's keystore"))
            } else if secret_env(k, &value) {
                (
                    if looks_secret(k) {
                        HIDDEN.to_owned()
                    } else {
                        quoted(k)
                    },
                    HIDDEN.to_owned(),
                )
            } else {
                (quoted(k), shown(&value))
            };
            out.push(("Env".to_owned(), format!("{name} = {value}")));
        }
    }
    let needs = strings(t.get("requires"));
    if !needs.is_empty() {
        let needs: Vec<String> = needs.iter().map(|n| quoted(n)).collect();
        out.push(("Needs".to_owned(), needs.join(", ")));
    }
    if kind == "hub" {
        gateway_facts(&kind, t, &mut out);
    } else {
        let machines = strings(t.get("machines"));
        if !machines.is_empty() {
            let shown: Vec<String> = machines
                .iter()
                .map(|n| {
                    if looks_secret(n) {
                        HIDDEN.to_owned()
                    } else {
                        escaped(n, false)
                    }
                })
                .collect();
            out.push(("Machines".to_owned(), shown.join(", ")));
        }
    }
    out.push(("Agents".to_owned(), agents(t.get("harnesses"))));
    for key in t.keys() {
        let known = [
            "kind",
            "command",
            "args",
            "env",
            "requires",
            "harnesses",
            "description",
            "url",
            "key",
            "header",
            "tools",
            "machines",
        ];
        if !known.contains(&key.as_str()) {
            out.push(("Also".to_owned(), format!("{key} (not shown)")));
        }
    }
    out
}

fn as_lines(f: &[(String, String)]) -> String {
    f.iter()
        .map(|(k, v)| format!("{}: {v}", k.to_lowercase()))
        .collect::<Vec<_>>()
        .join("\n")
}

/// Servers in `mcp.toml` at `commit`: None when there is no such file; Err when it can't be
/// read (too large or git failed), which needs a look.
fn read_mcp(repo: &Repo, commit: &str) -> Result<Option<Vec<u8>>, String> {
    match repo.file_at(commit, MCP_FILE, MCP_MAX_BYTES) {
        Ok(found) => Ok(found),
        Err(mixtape_git::GitError::TooLarge(_, size)) => Err(format!(
            "mcp.toml is {size} bytes, over the 256 KiB limit, so your machines will refuse it."
        )),
        Err(e) => Err(format!(
            "Couldn't read mcp.toml here ({e}); check it before sending."
        )),
    }
}

fn servers(repo: &Repo, commit: &str) -> Option<toml::Table> {
    let bytes = read_mcp(repo, commit).ok()??;
    let table: toml::Table = toml::from_str(std::str::from_utf8(&bytes).ok()?).ok()?;
    match table.get("servers") {
        Some(toml::Value::Table(t)) => Some(t.clone()),
        _ => Some(toml::Table::new()),
    }
}

/// Whether the command, an argument or an env value names a file in the knowledge repo
/// (the hub's checkout or a machine's copy), which machines refuse.
fn from_repo(t: &toml::Table, sources: &Sources) -> bool {
    let home = sources.home.to_string_lossy();
    let mut values = vec![text(t.get("command"))];
    values.extend(strings(t.get("args")));
    if let Some(toml::Value::Table(env)) = t.get("env") {
        values.extend(
            env.values()
                .filter_map(toml::Value::as_str)
                .map(str::to_owned),
        );
    }
    let paths = paths_in(values.iter().map(String::as_str), &home);
    crate::mcp::Unpinned::for_hub(sources).holds(&paths)
}

/// The servers `head` adds or changes against `base` (none: every server is new).
/// What a hub-run server can reach, said on its row wherever one is shown.
pub const HUB_REACH: &str = "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine.";

#[must_use]
pub fn changes(repo: &Repo, base: Option<&str>, head: &str, sources: &Sources) -> Vec<McpChange> {
    if is_link(repo, head, MCP_FILE) {
        return vec![McpChange {
            name: MCP_FILE.to_owned(),
            new: true,
            notes: vec!["mcp.toml is a link, so your machines will refuse it.".to_owned()],
            ..McpChange::default()
        }];
    }
    let bytes = match read_mcp(repo, head) {
        Ok(Some(bytes)) => bytes,
        Ok(None) => return Vec::new(),
        // What can't be read can't be shown, so it needs a look.
        Err(note) => {
            return vec![McpChange {
                name: MCP_FILE.to_owned(),
                new: true,
                notes: vec![note],
                ..McpChange::default()
            }];
        }
    };
    let text_now = String::from_utf8_lossy(&bytes);
    let checked = crate::mcp::parse_mcp(&text_now);
    let Some(now) = servers(repo, head) else {
        let why = checked
            .err()
            .map_or_else(String::new, |e| format!(" ({e})"));
        return vec![McpChange {
            name: MCP_FILE.to_owned(),
            new: true,
            notes: vec![format!(
                "mcp.toml isn't valid{why}, so your machines will leave their MCP servers as they are."
            )],
            ..McpChange::default()
        }];
    };
    let mut before = base.and_then(|b| servers(repo, b)).unwrap_or_default();
    // A server machines skipped at the base never ran there, so it reads as new.
    if let Some(Ok(Some(old))) = base.map(|b| read_mcp(repo, b))
        && let Ok(list) = crate::mcp::parse_mcp(&String::from_utf8_lossy(&old))
    {
        before.retain(|name, _| !list.skipped.contains(name));
    }
    let problems = checked.map_or_else(|_| Vec::new(), |l| l.problems);
    let mut out = Vec::new();
    for (name, value) in &now {
        if before.get(name) == Some(value) {
            continue;
        }
        let t = value.as_table().cloned().unwrap_or_default();
        let mut change = McpChange {
            name: name.clone(),
            new: !before.contains_key(name),
            description: escaped(&text(t.get("description")), false),
            ..McpChange::default()
        };
        if let Some(words) = mixtape_core::catalog::mcp::inline_code(
            &text(t.get("command")),
            &strings(t.get("args")),
        ) {
            words.clone_into(&mut change.flag);
        }
        if text(t.get("kind")) == "hub" {
            // The row's flag says what it can reach; inline code, if any, moves below.
            if !change.flag.is_empty() {
                change.notes.push(std::mem::take(&mut change.flag));
            }
            HUB_REACH.clone_into(&mut change.flag);
        }
        let f = facts(&t);
        match before.get(name).and_then(toml::Value::as_table) {
            Some(old) if !change.new => {
                change.diff = line_diff(&as_lines(&facts(old)), &as_lines(&f));
            }
            _ => change.facts = f,
        }
        change.notes.extend(
            problems
                .iter()
                .filter(|(n, _)| n == name)
                .map(|(_, m)| format!("Your machines will skip it: {m}")),
        );
        let kind = text(t.get("kind"));
        if kind == "hub" && from_repo(&t, sources) {
            change.notes.push(
                "It runs files from the knowledge repo, which the hub doesn't run, so it stays off."
                    .to_owned(),
            );
        }
        if kind == "local" && from_repo(&t, sources) {
            change.notes.push(
                "Machines can't run MCP servers from the knowledge repo yet, so they'll refuse it."
                    .to_owned(),
            );
        }
        out.push(change);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    fn table(text: &str) -> toml::Table {
        toml::from_str(text).unwrap()
    }

    #[test]
    fn gateway_servers_show_key_names_and_what_agents_get() {
        let t = table(
            r#"kind = "remote"
url = "https://mcp.example.com/mcp"
key = "search"
header = "X-Api-Key"
tools = ["search"]"#,
        );
        let shown = as_lines(&facts(&t));
        assert!(
            shown.contains("url: \"https://mcp.example.com/mcp\""),
            "{shown}"
        );
        assert!(
            shown.contains("key: search from the hub's keystore, sent as X-Api-Key"),
            "{shown}"
        );
        assert!(
            shown.contains("tools: search") && shown.contains("machines: All"),
            "{shown}"
        );
        assert!(
            shown.contains("agents get: Gateway address and token file"),
            "{shown}"
        );
        assert!(!shown.contains("runs:"), "{shown}");

        let t = table(
            r#"kind = "hub"
command = "github-mcp"
env = { GITHUB_TOKEN = "{secret:github}", MODE = "read" }"#,
        );
        let shown = as_lines(&facts(&t));
        assert!(
            shown.contains("env: \"GITHUB_TOKEN\" = key github from the hub's keystore"),
            "{shown}"
        );
        assert!(shown.contains("env: \"MODE\" = \"read\""), "{shown}");
        // Made up; not a real credential. A literal key in a hub server stays hidden.
        let t = table(
            "kind = \"hub\"\ncommand = \"x\"\nenv = { GITHUB_TOKEN = \"ghp_000000000000000000000000000000000000\" }",
        );
        let shown = as_lines(&facts(&t));
        assert!(
            !shown.contains("ghp_0000") && shown.contains(HIDDEN),
            "{shown}"
        );
    }

    #[test]
    fn facts_hide_keys_and_name_unknown_fields() {
        // Made-up values; none is a real credential.
        let t = table(
            r#"kind = "local"
command = "gh-mcp"
args = ["--token", "abc123", "--port", "80"]
env = { GITHUB_TOKEN = "made-up", LEVEL = "info" }
headers = { Authorization = "Bearer made-up" }
"#,
        );
        let shown = as_lines(&facts(&t));
        assert!(
            !shown.contains("made-up") && !shown.contains("abc123"),
            "{shown}"
        );
        assert!(shown.contains("runs: \"gh-mcp\""), "{shown}");
        assert!(
            shown.contains("args: \"--token\", ••••, \"--port\", \"80\""),
            "{shown}"
        );
        assert!(shown.contains("env: \"GITHUB_TOKEN\" = ••••"), "{shown}");
        assert!(shown.contains("env: \"LEVEL\" = \"info\""), "{shown}");
        assert!(shown.contains("also: headers (not shown)"), "{shown}");
        assert!(shown.contains("agents: Every agent"), "{shown}");
    }

    #[test]
    fn what_runs_is_shown_exactly() {
        assert_eq!(quoted("a b"), "\"a b\"");
        assert_eq!(quoted("x\ny"), "\"x\\ny\"");
        assert_eq!(quoted("a\u{202E}b"), "\"a\\u{202E}b\"");
        assert_eq!(
            quoted("K\u{200B}n\u{2060}o\u{FEFF}w"),
            "\"K\\u{200B}n\\u{2060}o\\u{FEFF}w\""
        );
        assert_eq!(quoted("say \"hi\""), "\"say \\\"hi\\\"\"");
        assert_eq!(
            escaped("Notes \u{2066}x\u{2069}", false),
            "Notes \\u{2066}x\\u{2069}"
        );
        assert_eq!(escaped("say \"hi\"", false), "say \"hi\"");
        let needs = table("command = \"x\"\nrequires = [\"~/bin/a\u{202E}b\"]\n");
        assert!(
            as_lines(&facts(&needs)).contains("needs: \"~/bin/a\\u{202E}b\""),
            "{}",
            as_lines(&facts(&needs))
        );
        let t = table(
            "kind = \"local\"\ncommand = \"x\"\nargs = [\"--token=\", \"${HOME}\"]\nenv = { A = \"{env:B}\" }\n",
        );
        let shown = as_lines(&facts(&t));
        // An empty value holds nothing, so it shows as empty.
        assert!(shown.contains("\"--token=\","), "{shown}");
        assert!(
            shown.contains("\"${HOME}\" (filled in by the agent)"),
            "{shown}"
        );
        assert!(
            shown.contains("\"A\" = \"{env:B}\" (filled in by the agent)"),
            "{shown}"
        );
    }

    #[test]
    fn agent_filters_read_plainly() {
        assert_eq!(
            agents(Some(&toml::Value::Table(table(
                "only = [\"codex\", \"pi\"]"
            )))),
            "Only codex, pi"
        );
        assert_eq!(
            agents(Some(&toml::Value::Table(table("except = [\"pi\"]")))),
            "All except pi"
        );
    }

    #[test]
    fn local_server_machines_appear_in_review_facts_and_hide_secrets() {
        let t = table(
            r#"kind = "local"
command = "~/.local/bin/cua-driver"
machines = ["macbook", "work-laptop"]"#,
        );
        let shown = as_lines(&facts(&t));
        assert!(shown.contains("machines: macbook, work-laptop"), "{shown}");

        let unscoped = table("kind = \"local\"\ncommand = \"notes-mcp\"\n");
        assert!(!as_lines(&facts(&unscoped)).contains("machines:"));

        // A secret-shaped machine entry is masked in the pre-send review too.
        let leaky =
            table("kind = \"local\"\ncommand = \"x\"\nmachines = [\"AKIAIOSFODNN7EXAMPLE\"]\n");
        let shown = as_lines(&facts(&leaky));
        assert!(
            shown.contains(&format!("machines: {HIDDEN}"))
                && !shown.contains("AKIAIOSFODNN7EXAMPLE"),
            "{shown}"
        );
    }
}
