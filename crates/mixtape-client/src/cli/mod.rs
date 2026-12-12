//! The owner's terminal commands for the hub (`mxtp skills …`, `memory`, `instructions`,
//! `hooks`, `mcp`, `proposals`, `settings`, `sync`, `artifacts`): everything the hub's pages do, through
//! its CLI API (`/api/admin/*`) with the CLI token `mxtp login` saved.
//!
//! Each command reads its arguments, makes one or two calls and prints a line or two;
//! `--json` prints the hub's answer as it came, for scripts and agents. A change is
//! committed on the hub; when it needs the owner's passkey to reach machines (anything
//! background sync can't send: hooks, MCP servers, scripts), the command says so in one
//! line with the hub's address. A secret (an MCP key) is read from stdin or a prompt that
//! doesn't echo, never from an argument.

mod artifacts;
pub mod io;

use std::fmt::Write as _;
use std::process::ExitCode;

use serde_json::{Value, json};

pub use io::{Io, Live};

/// The command words handled here.
pub const NOUNS: &[&str] = &[
    "skills",
    "instructions",
    "memory",
    "hooks",
    "mcp",
    "subagents",
    "proposals",
    "settings",
    "sync",
    "cookies",
    "artifacts",
    "board",
];

/// The usage lines for these commands, joined to mxtp's own.
pub const USAGE: &str = "\
  mxtp login <hub-url> [token]                  save a CLI token (Settings → CLI tokens);
                                                  without the token argument it is read from
                                                  stdin or a hidden prompt
  mxtp skills list [--json]                     skills on the hub
  mxtp skills show <name> [--project P | --public] [--file F] [--json]
  mxtp skills add <folder | github-url | owner/repo> [--name N] [--project P]
  mxtp skills edit <name> --file <path|-> [--project P]
  mxtp skills toggle <name> --agent <agent|all> --on|--off [--project P]
  mxtp skills machines <name> [--project P] [--off M | --on M | --auto M | --reset] [--json]
  mxtp skills scope <name> --global | --projects a,b
  mxtp skills outside [--machine M] [--json]    outside skills across hub and paired machines
  mxtp skills import [name | --all] [--machine M] [--allow-tool] [--dry-run] [--json]
                                                  bring skills found outside Mixtape in
  mxtp skills propose [name | --all] [--allow-tool] [--dry-run] [--json]
                                                  list or stage local outside skills as hub proposals
  mxtp skills updates [check | apply <name|--all> [--overwrite-conflicts]] [--json]
  mxtp skills remove <name> [--project P]
  mxtp instructions list [--json]
  mxtp instructions show [global | <project>] [--claude] [--json]
  mxtp instructions set [global | <project>] --file <path|-> [--claude]
  mxtp instructions agents <global | <project>> [file] [--on <agent>...] [--off <agent>...] [--clear <agent>...]
  mxtp instructions claude-mode <when-no-claude-md|alongside|never>
  mxtp instructions outside [--machine M] [--json]
                                                  outside instruction files across hub and paired machines
  mxtp instructions import [agent|key | --all] [--machine M] [--dry-run] [--json]
                                                  merge outside instruction files into Global AGENTS.md
  mxtp instructions propose [agent|key | --all] [--dry-run] [--json]
                                                  list or stage local outside instruction files as hub proposals
  mxtp memory list [--json] | show <name> [--json] | set <name> --file <path|->
  mxtp memory outside [--machine M] [--json]    outside memory notes across hub and paired machines
  mxtp memory import [name|key | --all] [--machine M] [--dry-run] [--json] | remove <name>
  mxtp memory propose [name|key | --all] [--dry-run] [--json]
                                                  list or stage local outside memory notes as hub proposals
  mxtp hooks list [--json] | show <name> [--project P] [--json]
  mxtp hooks enable <name> [--project P] | disable <name> [--project P]
  mxtp hooks remove <name> [--project P] | import [key | --all] [--allow-tool] [--json]
  mxtp hooks propose [key | --all] [--allow-tool] [--dry-run] [--json]
                                                  list or stage local outside hooks as hub proposals
  mxtp mcp list [--json] | remove <name>
  mxtp mcp import [name | --all] [--machine M] [--without-secrets] [--dry-run] [--json]
  mxtp mcp propose [name | --all] [--dry-run] [--json]
  mxtp mcp activity [--q Q] [--server S] [--machine M] [--verdict V] [--json]
                                                  recent gateway activity (paste call_... to look up)
  mxtp mcp secrets list [--json] | set <name> | remove <name>
                                                  set reads the key from stdin or a hidden
                                                  prompt, never from an argument
  mxtp subagents list [--json]                  subagent definitions in Mixtape
  mxtp subagents outside [--machine M] [--json] outside subagents across hub and paired machines
  mxtp subagents import [name | --all] [--machine M] [--dry-run] [--json]
                                                  bring outside subagents into Mixtape
  mxtp subagents propose [key|name | --all] [--dry-run] [--json]
                                                  list or stage local outside subagents as hub proposals
  mxtp proposals list [--json] | approve <id> | decline <id>
  mxtp settings show [--json]
  mxtp settings set [--push-after-save true|false] [--auto-update true|false]
  mxtp sync status [--json] | pause            Background sync's state; pause it now
                                                  (resuming needs your passkey on the hub)
  mxtp cookies enable --source [--browser firefox[:profile]]... | --sink [--cdp-port N]
                                                  this machine's consent to cookie sync
                                                  (the owner's role on the hub is the other key)
  mxtp cookies disable [--source | --sink]     withdraw it; --sink first removes what was
                                                  injected, when the browser is open
  mxtp cookies status [--json] | doctor | sync this machine's side; sync runs one now
  mxtp cookies discover [--json]               list local browser domains read-only (zero decryption)
  mxtp cookies launch [--browser B] [--port N] [--url U]
                                                  open a Chromium browser for sink injection
  mxtp cookies list [--domain D] [--json]      what the hub keeps (metadata only)
  mxtp cookies revoke <domain> [--name N --path P]
  mxtp cookies off                             turn cookie sync off and empty the vault
  mxtp cookies revoke-all                      needs your passkey: prints the hub's page
  mxtp artifacts publish|import <folder|file.html|file.md|file.zip> --slug S
                     [--title T] [--message M] [--preview]
                                                  only changed files go up; prints the links
  mxtp artifacts list [--json] | show <slug> [--json] | versions <slug> [--json]
  mxtp artifacts promote <slug> <version> | rollback <slug> [version]
  mxtp artifacts export <slug> [--version N] [--out file.zip]
  mxtp artifacts pull <slug> [--version N] [--out folder]
  mxtp artifacts comments <slug> [--version N] [--unresolved] [--json]
  mxtp artifacts reply <slug> <comment-id> <text> [--resolve]
  mxtp artifacts share <slug> [--label L] [--version N] [--expires 7d] [--password]
  mxtp artifacts shares <slug> [--json] | unshare <slug> <share-id>
  mxtp artifacts visibility <slug> private|public
  mxtp artifacts domains [list] | add <name> [--target T] | check <name>
                     | attach <name> --target T | remove <name>
  mxtp artifacts delete <slug> | restore <slug>
  mxtp artifacts … --as-owner                  on a paired machine, `artifacts` acts as the
                                                  machine (an agent); --as-owner uses your CLI
                                                  token instead, from a terminal only
  mxtp settings artifacts on|off               turn Artifacts on or off on the hub
  mxtp board status [--local] [--json]         Live Work Board across machines (or --local)
  mxtp board reply <thread_id> <message> [--machine M] [--json]
                                               queue a remote reply to a T3 Code thread
  mxtp board remote-actions enable|disable|status
                                               opt in/out of remote Work Board actions on this machine";

/// Flags that take a value.
const VALUE_FLAGS: &[&str] = &[
    "--project",
    "--file",
    "--name",
    "--agent",
    "--projects",
    "--push-after-save",
    "--auto-update",
    "--scope",
    "--domain",
    "--path",
    "--slug",
    "--title",
    "--message",
    "--version",
    "--out",
    "--label",
    "--expires",
    "--target",
    "--q",
    "--server",
    "--machine",
    "--verdict",
];

/// One command's words: positional arguments, `--flag value` pairs and lone `--flags`.
#[derive(Debug, Default)]
struct Args {
    words: Vec<String>,
    values: Vec<(String, String)>,
    flags: Vec<String>,
}

impl Args {
    fn parse(raw: &[&str]) -> Result<Self, String> {
        let mut a = Self::default();
        let mut it = raw.iter();
        while let Some(w) = it.next() {
            if let Some((k, v)) = w.split_once('=').filter(|(k, _)| VALUE_FLAGS.contains(k)) {
                a.values.push((k.to_owned(), v.to_owned()));
            } else if VALUE_FLAGS.contains(w) {
                let v = it.next().ok_or_else(|| format!("{w} needs a value"))?;
                a.values.push(((*w).to_owned(), (*v).to_owned()));
            } else if w.starts_with("--") {
                a.flags.push((*w).to_owned());
            } else {
                a.words.push((*w).to_owned());
            }
        }
        Ok(a)
    }

    fn value(&self, flag: &str) -> Option<&str> {
        self.values
            .iter()
            .rev()
            .find(|(k, _)| k == flag)
            .map(|(_, v)| v.as_str())
    }

    fn flag(&self, flag: &str) -> bool {
        self.flags.iter().any(|f| f == flag)
    }

    fn word(&self, i: usize) -> Option<&str> {
        self.words.get(i).map(String::as_str)
    }

    fn json(&self) -> bool {
        self.flag("--json")
    }

    /// No flag outside `allowed` (besides `--json`).
    fn only(&self, allowed: &[&str]) -> Result<(), String> {
        for f in self.flags.iter().chain(self.values.iter().map(|(k, _)| k)) {
            if f != "--json" && !allowed.contains(&f.as_str()) {
                return Err(format!("{f} isn't an option here"));
            }
        }
        Ok(())
    }
}

/// A path segment the hub's routes take as is.
fn seg(raw: &str, what: &str) -> Result<String, String> {
    let ok = !raw.is_empty()
        && raw.len() <= 256
        && !raw.contains("..")
        && raw
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'/'));
    if ok {
        Ok(raw.to_owned())
    } else {
        Err(format!("{raw:?} isn't a {what} name"))
    }
}

fn need<'a>(a: &'a Args, i: usize, what: &str) -> Result<&'a str, String> {
    a.word(i).ok_or_else(|| format!("name the {what}"))
}

fn on_off(raw: &str, flag: &str) -> Result<bool, String> {
    match raw {
        "true" | "on" | "yes" | "1" => Ok(true),
        "false" | "off" | "no" | "0" => Ok(false),
        _ => Err(format!("{flag} takes true or false")),
    }
}

/// Runs one command (`noun` is one of [`NOUNS`]).
///
/// # Errors
/// The arguments don't make a command, or the hub refused it.
#[allow(clippy::too_many_lines)]
pub fn run(io: &mut dyn Io, noun: &str, raw: &[&str]) -> Result<ExitCode, String> {
    if noun == "board" {
        return crate::board::cli::run_hub(io, raw);
    }
    if noun == "instructions" && raw.first().copied() == Some("agents") {
        return instructions_agents(io, &raw[1..]);
    }
    if noun == "skills" && raw.first().copied() == Some("machines") {
        return skills_machines(io, &raw[1..]);
    }
    let a = Args::parse(raw)?;
    let verb = a.word(0).unwrap_or("");
    match (noun, verb) {
        ("skills", "list" | "") => skills_list(io, &a),
        ("skills", "show") => skills_show(io, &a),
        ("skills", "add") => skills_add(io, &a),
        ("skills", "edit") => skills_edit(io, &a),
        ("skills", "toggle") => skills_toggle(io, &a),
        ("skills", "scope") => skills_scope(io, &a),
        ("skills", "outside") => skills_outside(io, &a),
        ("skills", "import") => skills_import(io, &a),
        ("skills", "propose") => Err(
            "`mxtp skills propose` runs locally against this paired machine's config (client.toml)."
                .to_owned(),
        ),
        ("skills", "updates") => skills_updates(io, &a),
        ("skills", "remove") => skills_remove(io, &a),
        ("instructions", "list" | "") => instructions_list(io, &a),
        ("instructions", "show") => instructions_show(io, &a),
        ("instructions", "set") => instructions_set(io, &a),
        ("instructions", "outside") => instructions_outside(io, &a),
        ("instructions", "import") => instructions_import(io, &a),
        ("instructions", "propose") => Err(
            "`mxtp instructions propose` runs locally against this paired machine's config (client.toml)."
                .to_owned(),
        ),
        ("instructions", "claude-mode" | "claude-reads-agents-md") => {
            let body = json!({ "value": need(&a, 1, "choice")? });
            change(
                io,
                &a,
                "POST",
                "/api/admin/instructions/claude-mode",
                Some(&body),
            )
        }
        ("memory", "list" | "") => memory_list(io, &a),
        ("memory", "show") => memory_show(io, &a),
        ("memory", "set") => memory_set(io, &a),
        ("memory", "outside") => memory_outside(io, &a),
        ("memory", "import") => memory_import(io, &a),
        ("memory", "propose") => Err(
            "`mxtp memory propose` runs locally against this paired machine's config (client.toml)."
                .to_owned(),
        ),
        ("memory", "remove") => {
            a.only(&[])?;
            let name = seg(need(&a, 1, "note")?, "note")?;
            change(io, &a, "DELETE", &format!("/api/admin/memory/{name}"), None)
        }
        ("hooks", "list" | "") => hooks_list(io, &a),
        ("hooks", "show") => hooks_show(io, &a),
        ("hooks", "enable") => hooks_set_enabled(io, &a, true),
        ("hooks", "disable") => hooks_set_enabled(io, &a, false),
        ("hooks", "remove") => {
            let (scope, name) = hook_target(&a)?;
            change(
                io,
                &a,
                "DELETE",
                &format!("/api/admin/hooks/{scope}/{name}"),
                None,
            )
        }
        ("hooks", "import") => hooks_import(io, &a),
        ("hooks", "propose") => Err(
            "`mxtp hooks propose` runs locally against this paired machine's config (client.toml)."
                .to_owned(),
        ),
        ("mcp", "list" | "") => mcp_list(io, &a),
        ("mcp", "import") => mcp_import(io, &a),
        ("mcp", "propose") => Err(
            "`mxtp mcp propose` runs locally against this paired machine's config (client.toml)."
                .to_owned(),
        ),
        ("mcp", "remove") => {
            a.only(&[])?;
            let name = seg(need(&a, 1, "server")?, "server")?;
            change(io, &a, "DELETE", &format!("/api/admin/mcp/{name}"), None)
        }
        ("mcp", "secrets") => mcp_secrets(io, &a),
        ("mcp", "activity") => mcp_activity(io, &a),
        ("subagents", "list" | "") => subagents_list(io, &a),
        ("subagents", "outside") => subagents_outside(io, &a),
        ("subagents", "import") => subagents_import(io, &a),
        ("subagents", "propose") => Err(
            "`mxtp subagents propose` runs locally against this paired machine's config (client.toml)."
                .to_owned(),
        ),
        ("proposals", "list" | "") => proposals_list(io, &a),
        ("proposals", "approve") => {
            let id = seg(need(&a, 1, "proposal id")?, "proposal")?;
            change(
                io,
                &a,
                "POST",
                &format!("/api/admin/proposals/{id}/approve"),
                None,
            )
        }
        ("proposals", "decline") => {
            let id = seg(need(&a, 1, "proposal id")?, "proposal")?;
            let v = io.call("POST", &format!("/api/admin/proposals/{id}/decline"), None)?;
            done(io, &a, &v, &format!("Declined proposal {id}."))
        }
        ("settings", "show" | "") => settings_show(io, &a),
        ("settings", "set") => settings_set(io, &a),
        ("settings", "artifacts") => artifacts::switch(io, &a),
        ("artifacts", _) => artifacts::run(io, &a),
        ("sync", "status" | "") => sync_status(io, &a),
        // `lock` is pause's name before decision 0108.
        ("sync", "pause" | "lock") => {
            let v = io.call("POST", "/api/admin/sync/pause", None)?;
            done(io, &a, &v, text(&v, "message"))
        }
        ("cookies", _) => cookies(io, &a, verb),
        _ => Err(format!(
            "unknown command: mxtp {noun} {verb}\nusage:\n{USAGE}"
        )),
    }
}

// ---------------------------------------------------------------- cookies

/// `mxtp cookies list | revoke | off | revoke-all`: the hub's side of cookie sync.
fn cookies(io: &mut dyn Io, a: &Args, verb: &str) -> Result<ExitCode, String> {
    match verb {
        "list" | "" => cookies_list(io, a),
        "revoke" => {
            a.only(&["--name", "--path"])?;
            let domain = need(a, 1, "domain")?;
            let body =
                json!({ "domain": domain, "name": a.value("--name"), "path": a.value("--path") });
            let v = io.call("POST", "/api/admin/cookies/revoke", Some(&body))?;
            let what = match a.value("--name") {
                Some(n) => format!("the cookie {n} on {domain}"),
                None => domain.to_owned(),
            };
            done(
                io,
                a,
                &v,
                &format!("Revoked {what}. Sinks remove it on their next sync."),
            )
        }
        "off" => {
            a.only(&[])?;
            let v = io.call("POST", "/api/admin/cookies/off", None)?;
            done(
                io,
                a,
                &v,
                "Cookie sync is off: the vault was emptied and sinks remove what they injected.",
            )
        }
        "revoke-all" => {
            a.only(&[])?;
            io.say(&format!(
                "Revoking every kept cookie needs your passkey. Open {}/cookies#revoke-all and confirm there.",
                io.hub().trim_end_matches('/')
            ));
            Ok(ExitCode::SUCCESS)
        }
        other => Err(format!(
            "unknown command: mxtp cookies {other}\nusage:\n{USAGE}"
        )),
    }
}

fn cookies_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--domain"])?;
    let only = a.value("--domain").map(str::to_ascii_lowercase);
    get_render(io, a, "/api/admin/cookies", |io, v| {
        io.say(&format!(
            "Cookie sync: {}, {} ({} domains kept, {} cookies).",
            if is_true(v, "enabled") { "on" } else { "off" },
            text(v, "mode"),
            v["domains_kept"].as_u64().unwrap_or(0),
            v["cookies_kept"].as_u64().unwrap_or(0)
        ));
        for d in arr(v, "domains") {
            let domain = text(d, "domain");
            if only.as_deref().is_some_and(|o| o != domain) {
                continue;
            }
            let mut line = format!(
                "  {domain}: {}, {} cookies",
                text(d, "status").replace('_', " "),
                d["cookies"].as_u64().unwrap_or(0)
            );
            let names = str_list(d, "names");
            if !names.is_empty() {
                let _ = write!(line, " ({})", names.join(", "));
            }
            if is_true(d, "new") {
                line.push_str(", new");
            }
            io.say(&line);
        }
        for m in arr(v, "machines") {
            io.say(&format!(
                "  machine {}: {}{}{}",
                text(m, "name"),
                text(m, "role"),
                if is_true(m, "consent_source") {
                    ", source consent"
                } else {
                    ""
                },
                if is_true(m, "consent_sink") {
                    ", sink consent"
                } else {
                    ""
                },
            ));
        }
    })
}

fn text<'a>(v: &'a Value, key: &str) -> &'a str {
    v.get(key).and_then(Value::as_str).unwrap_or("")
}

fn arr<'a>(v: &'a Value, key: &str) -> &'a [Value] {
    v.get(key)
        .and_then(Value::as_array)
        .map_or(&[], Vec::as_slice)
}

fn is_true(v: &Value, key: &str) -> bool {
    v.get(key).and_then(Value::as_bool) == Some(true)
}

fn str_list<'a>(v: &'a Value, key: &str) -> Vec<&'a str> {
    arr(v, key).iter().filter_map(Value::as_str).collect()
}

fn print_json(io: &mut dyn Io, v: &Value) -> Result<ExitCode, String> {
    io.say(&serde_json::to_string_pretty(v).map_err(|e| e.to_string())?);
    Ok(ExitCode::SUCCESS)
}

/// Fetches `path` with GET; prints JSON when `--json` is set, else passes the payload to `render`.
fn get_render(
    io: &mut dyn Io,
    a: &Args,
    path: &str,
    render: impl FnOnce(&mut dyn Io, &Value),
) -> Result<ExitCode, String> {
    let v = io.call("GET", path, None)?;
    if a.json() {
        return print_json(io, &v);
    }
    render(io, &v);
    Ok(ExitCode::SUCCESS)
}

/// Renders an array field from `v` (or prints JSON when `--json` is set).
fn render_list(
    io: &mut dyn Io,
    a: &Args,
    v: &Value,
    key: &str,
    empty: Option<&str>,
    row: impl Fn(&Value) -> String,
) -> Result<ExitCode, String> {
    if a.json() {
        return print_json(io, v);
    }
    let items = arr(v, key);
    if items.is_empty()
        && let Some(msg) = empty
    {
        io.say(msg);
    }
    for item in items {
        io.say(&row(item));
    }
    Ok(ExitCode::SUCCESS)
}

/// Fetches `path` with GET and renders the array at `key` (or prints JSON when `--json` is set).
fn list_get(
    io: &mut dyn Io,
    a: &Args,
    path: &str,
    key: &str,
    empty: Option<&str>,
    row: impl Fn(&Value) -> String,
) -> Result<ExitCode, String> {
    let v = io.call("GET", path, None)?;
    render_list(io, a, &v, key, empty, row)
}

fn show_content(io: &mut dyn Io, a: &Args, path: &str) -> Result<ExitCode, String> {
    get_render(io, a, path, |io, v| io.say(text(v, "content").trim_end()))
}

fn hook_target(a: &Args) -> Result<(String, String), String> {
    a.only(&["--project"])?;
    let name = seg(need(a, 1, "hook")?, "hook")?;
    let scope = seg(a.value("--project").unwrap_or("global"), "project")?;
    Ok((scope, name))
}

/// One change: the call, then what it did.
fn change(
    io: &mut dyn Io,
    a: &Args,
    method: &str,
    path: &str,
    body: Option<&Value>,
) -> Result<ExitCode, String> {
    let v = io.call(method, path, body)?;
    saved(io, a, &v)
}

/// The hub's JSON, or `line`.
fn done(io: &mut dyn Io, a: &Args, v: &Value, line: &str) -> Result<ExitCode, String> {
    if a.json() {
        return print_json(io, v);
    }
    io.say(line);
    Ok(ExitCode::SUCCESS)
}

/// What a change did, in one line (or the hub's JSON).
fn saved(io: &mut dyn Io, a: &Args, v: &Value) -> Result<ExitCode, String> {
    if a.json() {
        return print_json(io, v);
    }
    io.say(text(v, "message"));
    for r in str_list(v, "reasons") {
        io.note(&format!("  needs your passkey: {r}"));
    }
    Ok(ExitCode::SUCCESS)
}

// ---------------------------------------------------------------- skills

fn skills_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--scope", "--project"])?;
    let path = match a.value("--project").or_else(|| a.value("--scope")) {
        Some(sc) => format!("/api/admin/skills?scope={}", seg(sc, "scope")?),
        None => "/api/admin/skills".to_owned(),
    };
    list_get(
        io,
        a,
        &path,
        "skills",
        Some("No skills on the hub yet."),
        |k| {
            let mut line = format!("{}  ({})", text(k, "name"), text(k, "scope"));
            let off = str_list(&k["placement"], "agents_off");
            if !off.is_empty() {
                let _ = write!(line, "  off for {}", off.join(", "));
            }
            let m_off = str_list(&k["placement"], "machines_off");
            if !m_off.is_empty() {
                let _ = write!(line, "  off on {}", m_off.join(", "));
            }
            let m_on = str_list(&k["placement"], "machines_on");
            if !m_on.is_empty() {
                let _ = write!(line, "  on for {}", m_on.join(", "));
            }
            if let Some(only) = k["placement"]["only_projects"].as_array() {
                let names: Vec<&str> = only.iter().filter_map(Value::as_str).collect();
                let _ = write!(line, "  only in {}", names.join(", "));
            }
            let desc = text(k, "description");
            if !desc.is_empty() {
                let _ = write!(line, "  {desc}");
            }
            line
        },
    )
}

/// Where skill `name` lives: `--project`/`--public` when given, else wherever the hub has
/// it (asking when it is in more than one place), else Global (`private`) for a new one.
fn home_of(io: &mut dyn Io, a: &Args, name: &str) -> Result<String, String> {
    if let Some(p) = a.value("--project") {
        return seg(p, "project");
    }
    if a.flag("--public") {
        return Ok("public".to_owned());
    }
    let v = io.call("GET", "/api/admin/skills", None)?;
    let homes: Vec<String> = arr(&v, "skills")
        .iter()
        .filter(|k| text(k, "name") == name)
        .map(|k| text(k, "scope").to_owned())
        .collect();
    match homes.as_slice() {
        [] => Ok("private".to_owned()),
        [one] => Ok(one.clone()),
        several => Err(format!(
            "{name} is in {}; say which with --project <name> or --public",
            several.join(" and ")
        )),
    }
}

fn skills_show(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--project", "--public", "--file"])?;
    let name = seg(need(a, 1, "skill")?, "skill")?;
    let home = home_of(io, a, &name)?;
    let mut path = format!("/api/admin/skills/{home}/{name}");
    if let Some(f) = a.value("--file") {
        let _ = write!(path, "?file={}", seg(f, "file")?);
    }
    get_render(io, a, &path, |io, v| {
        io.say(text(v, "content").trim_end());
        let files: Vec<&str> = str_list(v, "files")
            .into_iter()
            .filter(|f| *f != "SKILL.md")
            .collect();
        if !files.is_empty() {
            io.note(&format!("Other files: {}", files.join(", ")));
        }
    })
}

/// `owner/repo`, or a github.com URL.
fn github_like(io: &dyn Io, raw: &str) -> bool {
    if raw.starts_with("https://github.com/") || raw.starts_with("github.com/") {
        return true;
    }
    let parts: Vec<&str> = raw.split('/').collect();
    parts.len() == 2 && parts.iter().all(|p| !p.is_empty() && *p != ".") && !io.exists(raw)
}

fn skills_add(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--name", "--project"])?;
    let source = need(a, 1, "folder or GitHub repository")?;
    if github_like(io, source) {
        let target = a.value("--project").unwrap_or("private");
        let names: Vec<&str> = a.value("--name").into_iter().collect();
        return change(
            io,
            a,
            "POST",
            "/api/admin/skills/github",
            Some(&json!({ "repo": source, "target": target, "names": names })),
        );
    }
    let (content, files) = io.read_skill(source)?;
    let name = if let Some(n) = a.value("--name") {
        n.to_owned()
    } else {
        let p = std::path::Path::new(source);
        let dir = if p.file_name().is_some_and(|n| n == "SKILL.md") {
            p.parent().unwrap_or(p)
        } else {
            p
        };
        std::fs::canonicalize(dir)
            .unwrap_or_else(|_| dir.to_path_buf())
            .file_name()
            .map(|n| n.to_string_lossy().into_owned())
            .ok_or("name the skill with --name")?
    };
    let name = seg(&name, "skill")?;
    let home = seg(a.value("--project").unwrap_or("private"), "project")?;
    let files: Vec<Value> = files
        .into_iter()
        .map(|(path, content)| json!({ "path": path, "content": content }))
        .collect();
    change(
        io,
        a,
        "PUT",
        &format!("/api/admin/skills/{home}/{name}"),
        Some(&json!({ "content": content, "files": files })),
    )
}

fn skills_edit(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--file", "--project", "--public"])?;
    let name = seg(need(a, 1, "skill")?, "skill")?;
    let file = a
        .value("--file")
        .ok_or("give the new SKILL.md with --file <path|->")?;
    let content = io.read_text(file)?;
    let home = home_of(io, a, &name)?;
    change(
        io,
        a,
        "PUT",
        &format!("/api/admin/skills/{home}/{name}"),
        Some(&json!({ "content": content })),
    )
}

fn skills_toggle(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--agent", "--on", "--off", "--project", "--public"])?;
    let name = seg(need(a, 1, "skill")?, "skill")?;
    let on = match (a.flag("--on"), a.flag("--off")) {
        (true, false) => true,
        (false, true) => false,
        _ => return Err("say --on or --off".to_owned()),
    };
    let agent = a
        .value("--agent")
        .ok_or("name the agent with --agent (or --agent all)")?;
    let agent = if agent == "all" {
        Value::Null
    } else {
        json!(agent)
    };
    let home = home_of(io, a, &name)?;
    change(
        io,
        a,
        "POST",
        &format!("/api/admin/skills/{home}/{name}/agents"),
        Some(&json!({ "agent": agent, "on": on })),
    )
}

fn skills_machines(io: &mut dyn Io, raw: &[&str]) -> Result<ExitCode, String> {
    let mut words: Vec<&str> = Vec::new();
    let mut project: Option<String> = None;
    let mut public = false;
    let mut json_flag = false;
    let mut action: Option<(&'static str, Option<String>)> = None;

    let mut set_action = |kind: &'static str, val: Option<String>| -> Result<(), String> {
        if action.is_some() {
            return Err("pick one of --off, --on, --auto, or --reset".to_owned());
        }
        action = Some((kind, val));
        Ok(())
    };

    let mut it = raw.iter().copied();
    while let Some(w) = it.next() {
        if w == "--json" {
            json_flag = true;
        } else if w == "--public" {
            public = true;
        } else if w == "--reset" {
            set_action("reset", None)?;
        } else if let Some(val) = w.strip_prefix("--project=") {
            project = Some(val.to_owned());
        } else if w == "--project" {
            let val = it.next().ok_or("--project needs a project name")?;
            project = Some(val.to_owned());
        } else if let Some(val) = w.strip_prefix("--off=") {
            set_action("off", Some(val.to_owned()))?;
        } else if let Some(val) = w.strip_prefix("--on=") {
            set_action("on", Some(val.to_owned()))?;
        } else if let Some(val) = w.strip_prefix("--auto=") {
            set_action("auto", Some(val.to_owned()))?;
        } else if matches!(w, "--off" | "--on" | "--auto") {
            let val = it
                .next()
                .ok_or_else(|| format!("{w} needs a machine name"))?;
            let mode = match w {
                "--off" => "off",
                "--on" => "on",
                "--auto" => "auto",
                _ => unreachable!(),
            };
            set_action(mode, Some(val.to_owned()))?;
        } else if w.starts_with("--") {
            return Err(format!("{w} isn't an option here"));
        } else {
            words.push(w);
        }
    }

    let name = seg(words.first().copied().ok_or("name the skill")?, "skill")?;
    if words.len() > 1 {
        return Err(format!("unexpected argument {:?}", words[1]));
    }

    let mut a = Args::default();
    if let Some(p) = project {
        a.values.push(("--project".to_owned(), p));
    }
    if public {
        a.flags.push("--public".to_owned());
    }
    if json_flag {
        a.flags.push("--json".to_owned());
    }
    let home = home_of(io, &a, &name)?;
    let path = format!("/api/admin/skills/{home}/{name}/machines");

    match action {
        None => get_render(io, &a, &path, |io, v| {
            let machines = arr(v, "machines");
            if machines.is_empty() {
                io.say("No paired machines yet.");
                return;
            }
            for m in machines {
                let state = if is_true(m, "active") { "on" } else { "off" };
                let sub = text(m, "subtitle");
                let hub_tag = if is_true(m, "hub") { " [Hub]" } else { "" };
                if sub.is_empty() {
                    io.say(&format!("{}{hub_tag}  {state}", text(m, "name")));
                } else {
                    io.say(&format!("{}{hub_tag}  {state}  ({sub})", text(m, "name")));
                }
            }
        }),
        Some(("reset", _)) => change(io, &a, "POST", &path, Some(&json!({ "reset": true }))),
        Some((mode, Some(machine))) => change(
            io,
            &a,
            "POST",
            &path,
            Some(&json!({ "machine": machine, "mode": mode })),
        ),
        Some((_, None)) => unreachable!(),
    }
}

fn skills_scope(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--global", "--projects", "--public"])?;
    let name = seg(need(a, 1, "skill")?, "skill")?;
    let projects = match (a.flag("--global"), a.value("--projects")) {
        (true, None) => Value::Null,
        (false, Some(list)) => json!(
            list.split(',')
                .map(str::trim)
                .filter(|p| !p.is_empty())
                .collect::<Vec<_>>()
        ),
        _ => return Err("say --global or --projects a,b".to_owned()),
    };
    let home = if a.flag("--public") {
        "public"
    } else {
        "private"
    };
    change(
        io,
        a,
        "POST",
        &format!("/api/admin/skills/{home}/{name}/scope"),
        Some(&json!({ "projects": projects })),
    )
}

fn skills_updates(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    match a.word(1).unwrap_or("check") {
        "check" => {
            a.only(&[])?;
            let v = io.call("POST", "/api/admin/skills/updates/check", None)?;
            render_list(
                io,
                a,
                &v,
                "updates",
                Some("Every tracked skill is up to date."),
                |i| {
                    let mark = if is_true(i, "can_apply") {
                        "can update"
                    } else if is_true(i, "can_overwrite") {
                        "conflict (--overwrite-conflicts or review on the hub)"
                    } else {
                        "review on the hub"
                    };
                    format!(
                        "{}  ({})  {}: {mark}",
                        text(i, "name"),
                        text(i, "source"),
                        text(i, "state")
                    )
                },
            )
        }
        "apply" => {
            a.only(&["--all", "--overwrite-conflicts"])?;
            let names: Vec<&str> = match (a.word(2), a.flag("--all")) {
                (Some(n), false) => vec![n],
                (None, true) => Vec::new(),
                _ => return Err("say which skill to update, or --all".to_owned()),
            };
            let body = if a.flag("--overwrite-conflicts") {
                json!({ "names": names, "overwrite_conflicts": true })
            } else {
                json!({ "names": names })
            };
            change(
                io,
                a,
                "POST",
                "/api/admin/skills/updates/apply",
                Some(&body),
            )
        }
        other => Err(format!("unknown: mxtp skills updates {other}")),
    }
}

fn skills_remove(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--project", "--public"])?;
    let name = seg(need(a, 1, "skill")?, "skill")?;
    let home = home_of(io, a, &name)?;
    change(
        io,
        a,
        "DELETE",
        &format!("/api/admin/skills/{home}/{name}"),
        None,
    )
}

/// `hooks import [key | --all] [--allow-tool] [--machine M]`.
fn hooks_import(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--all", "--allow-tool", "--machine"])?;
    if let Some(machine) = a.value("--machine") {
        return Err(format!(
            "Importing hooks from remote machine {machine} requires passkey confirmation on the hub (/hooks#outside), or run `mxtp hooks propose` on {machine} to stage a proposal."
        ));
    }
    let allow_tool = a.flag("--allow-tool");
    let mut body = match (a.word(1), a.flag("--all")) {
        (Some(n), false) => json!({ "name": n }),
        (None, true) => json!({}),
        _ => return Err("name one to bring in, or --all".to_owned()),
    };
    if allow_tool {
        body["allow_tool"] = json!(true);
    }
    change(io, a, "POST", "/api/admin/hooks/import", Some(&body))
}

fn render_outside_skills(io: &mut dyn Io, v: &Value) {
    let rows = arr(v, "skills");
    if rows.is_empty() {
        io.say("No outside skills found.");
        return;
    }
    for s in rows {
        let state = text(s, "state");
        let tool = text(s, "tool_owner");
        let tag = if is_true(s, "has_secret") {
            "holds secret".to_owned()
        } else if !tool.is_empty() {
            if is_true(s, "importable") {
                format!("Installed by {tool}; copy with --allow-tool")
            } else {
                format!("Installed by {tool}")
            }
        } else if is_true(s, "importable") {
            "ready to import".to_owned()
        } else {
            let blocked = text(s, "blocked");
            if !blocked.is_empty() {
                format!("blocked: {blocked}")
            } else if !state.is_empty() {
                state.to_owned()
            } else {
                "waiting to upload".to_owned()
            }
        };
        io.say(&format!(
            "{}  ({})  {}  [{tag}]",
            text(s, "name"),
            text(s, "machine"),
            text(s, "shown"),
        ));
    }
}

fn skills_outside(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--machine"])?;
    let path = match a.value("--machine") {
        Some(m) => format!("/api/admin/skills/outside?machine={}", pct_encode(m)),
        None => "/api/admin/skills/outside".to_owned(),
    };
    get_render(io, a, &path, render_outside_skills)
}

/// `skills import [name | --all] [--machine M] [--allow-tool] [--dry-run] [--json]`.
fn skills_import(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--all", "--allow-tool", "--dry-run", "--machine"])?;
    let name = a.word(1);
    let all = a.flag("--all");
    if name.is_some() && all {
        return Err("name one skill to import, or --all, not both".to_owned());
    }
    if name.is_none() && !all {
        let path = match a.value("--machine") {
            Some(m) => format!("/api/admin/skills/outside?machine={}", pct_encode(m)),
            None => "/api/admin/skills/outside".to_owned(),
        };
        return get_render(io, a, &path, render_outside_skills);
    }
    let mut body = json!({});
    if let Some(n) = name {
        body["name"] = json!(n);
    }
    if a.flag("--allow-tool") {
        body["allow_tool"] = json!(true);
    }
    if a.flag("--dry-run") {
        body["dry_run"] = json!(true);
    }
    if let Some(m) = a.value("--machine") {
        body["machine"] = json!(m);
    }
    let v = io.call("POST", "/api/admin/skills/import", Some(&body))?;
    if a.json() {
        io.say(&serde_json::to_string_pretty(&v).unwrap_or_default());
        return Ok(ExitCode::SUCCESS);
    }
    if is_true(&v, "dry_run") {
        let items = arr(&v, "would_import");
        if items.is_empty() {
            io.say("Nothing would be imported.");
        } else {
            for item in items {
                io.say(&format!(
                    "Would import {} ({})",
                    text(item, "name"),
                    text(item, "machine")
                ));
            }
        }
        for skip in arr(&v, "skipped") {
            io.say(&format!(
                "Skipped {}: {}",
                text(skip, "name"),
                text(skip, "reason")
            ));
        }
        return Ok(ExitCode::SUCCESS);
    }
    let imported = arr(&v, "imported");
    for item in imported {
        io.say(&format!(
            "Imported {} ({}).",
            text(item, "name"),
            text(item, "machine")
        ));
    }
    for skip in arr(&v, "skipped") {
        io.say(&format!(
            "Skipped {}: {}",
            text(skip, "name"),
            text(skip, "reason")
        ));
    }
    if imported.is_empty() && !is_true(&v, "committed") {
        io.say("No outside skills were imported.");
        return Ok(ExitCode::SUCCESS);
    }
    done(io, a, &v, "Saved.")
}

// ---------------------------------------------------------------- instructions and memory

fn instructions_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    list_get(
        io,
        a,
        "/api/admin/instructions",
        "instructions",
        None,
        |i| format!("{}  {}", text(i, "scope"), text(i, "file")),
    )
}

fn instruction_file(a: &Args) -> &'static str {
    if a.flag("--claude") {
        "CLAUDE.md"
    } else {
        "AGENTS.md"
    }
}

fn instructions_show(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--claude"])?;
    let scope = seg(a.word(1).unwrap_or("global"), "project")?;
    show_content(
        io,
        a,
        &format!(
            "/api/admin/instructions/{scope}?file={}",
            instruction_file(a)
        ),
    )
}

fn instructions_set(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--file", "--claude"])?;
    let scope = seg(a.word(1).unwrap_or("global"), "project")?;
    let file = a
        .value("--file")
        .ok_or("give the new text with --file <path|->")?;
    let content = io.read_text(file)?;
    change(
        io,
        a,
        "PUT",
        &format!("/api/admin/instructions/{scope}"),
        Some(&json!({ "content": content, "file": instruction_file(a) })),
    )
}

fn instructions_agents(io: &mut dyn Io, raw: &[&str]) -> Result<ExitCode, String> {
    let mut words: Vec<&str> = Vec::new();
    let mut on: Vec<String> = Vec::new();
    let mut off: Vec<String> = Vec::new();
    let mut clear: Vec<String> = Vec::new();
    let mut json_flag = false;

    let push_agents = |dst: &mut Vec<String>, raw_val: &str| {
        for part in raw_val.split(',').map(str::trim).filter(|s| !s.is_empty()) {
            dst.push(part.to_owned());
        }
    };

    let mut it = raw.iter().copied();
    while let Some(w) = it.next() {
        if w == "--json" {
            json_flag = true;
        } else if let Some(val) = w.strip_prefix("--on=") {
            push_agents(&mut on, val);
        } else if let Some(val) = w.strip_prefix("--off=") {
            push_agents(&mut off, val);
        } else if let Some(val) = w.strip_prefix("--clear=") {
            push_agents(&mut clear, val);
        } else if matches!(w, "--on" | "--off" | "--clear") {
            let val = it
                .next()
                .ok_or_else(|| format!("{w} needs an agent name"))?;
            match w {
                "--on" => push_agents(&mut on, val),
                "--off" => push_agents(&mut off, val),
                "--clear" => push_agents(&mut clear, val),
                _ => unreachable!(),
            }
        } else if w.starts_with("--") {
            return Err(format!("{w} isn't an option here"));
        } else {
            words.push(w);
        }
    }

    let scope = seg(
        words.first().copied().ok_or("name global or a project")?,
        "project",
    )?;
    let file = seg(words.get(1).copied().unwrap_or("AGENTS.md"), "file")?;
    if words.len() > 2 {
        return Err(format!("unexpected argument {:?}", words[2]));
    }
    if on.is_empty() && off.is_empty() && clear.is_empty() {
        return Err(
            "say at least one of --on <agent>, --off <agent>, or --clear <agent>".to_owned(),
        );
    }

    let mut a = Args::default();
    if json_flag {
        a.flags.push("--json".to_owned());
    }
    let body = json!({ "on": on, "off": off, "clear": clear });
    change(
        io,
        &a,
        "POST",
        &format!("/api/admin/instructions/{scope}/{file}/agents"),
        Some(&body),
    )
}

fn render_outside_instructions(io: &mut dyn Io, v: &Value) {
    let rows = arr(v, "instructions");
    if rows.is_empty() {
        io.say("No outside instruction files found.");
        return;
    }
    for item in rows {
        let state = text(item, "state");
        let tag = if is_true(item, "has_secret") {
            "holds secret".to_owned()
        } else if is_true(item, "importable") {
            "importable".to_owned()
        } else {
            let blocked = text(item, "blocked");
            if !blocked.is_empty() {
                format!("blocked: {blocked}")
            } else if !state.is_empty() {
                state.to_owned()
            } else {
                "pending".to_owned()
            }
        };
        io.say(&format!(
            "{}  ({})  {}  [{tag}]",
            text(item, "agent"),
            text(item, "machine"),
            text(item, "shown"),
        ));
    }
}

fn instructions_outside(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--machine"])?;
    let path = match a.value("--machine") {
        Some(m) => format!("/api/admin/instructions/outside?machine={}", pct_encode(m)),
        None => "/api/admin/instructions/outside".to_owned(),
    };
    get_render(io, a, &path, render_outside_instructions)
}

/// `instructions import [agent|key | --all] [--machine M] [--dry-run] [--json]`.
fn instructions_import(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--all", "--dry-run", "--machine"])?;
    let name = a.word(1);
    let all = a.flag("--all");
    if name.is_some() && all {
        return Err("name one instruction file to import, or --all, not both".to_owned());
    }
    if name.is_none() && !all {
        let path = match a.value("--machine") {
            Some(m) => format!("/api/admin/instructions/outside?machine={}", pct_encode(m)),
            None => "/api/admin/instructions/outside".to_owned(),
        };
        return get_render(io, a, &path, render_outside_instructions);
    }
    let mut body = json!({});
    if let Some(n) = name {
        body["name"] = json!(n);
    }
    if a.flag("--dry-run") {
        body["dry_run"] = json!(true);
    }
    if let Some(m) = a.value("--machine") {
        body["machine"] = json!(m);
    }
    let v = io.call("POST", "/api/admin/instructions/import", Some(&body))?;
    if a.json() {
        io.say(&serde_json::to_string_pretty(&v).unwrap_or_default());
        return Ok(ExitCode::SUCCESS);
    }
    if is_true(&v, "dry_run") {
        let items = arr(&v, "would_import");
        if items.is_empty() {
            io.say("Nothing would be imported.");
        } else {
            for item in items {
                io.say(&format!(
                    "Would merge {} ({}) into Global AGENTS.md",
                    text(item, "shown"),
                    text(item, "machine")
                ));
            }
        }
        for skip in arr(&v, "skipped") {
            io.say(&format!(
                "Skipped {}: {}",
                text(skip, "shown"),
                text(skip, "reason")
            ));
        }
        return Ok(ExitCode::SUCCESS);
    }
    let imported = arr(&v, "imported");
    for item in imported {
        io.say(&format!(
            "Merged {} ({}) into Global AGENTS.md.",
            text(item, "shown"),
            text(item, "machine")
        ));
    }
    for skip in arr(&v, "skipped") {
        io.say(&format!(
            "Skipped {}: {}",
            text(skip, "shown"),
            text(skip, "reason")
        ));
    }
    if imported.is_empty() {
        io.say("No outside instruction files were merged.");
        return Ok(ExitCode::SUCCESS);
    }
    done(io, a, &v, "Saved.")
}

fn render_outside_memory(io: &mut dyn Io, v: &Value) {
    let rows = arr(v, "notes");
    if rows.is_empty() {
        io.say("No outside memory notes found.");
        return;
    }
    for item in rows {
        let state = text(item, "state");
        let tag = if is_true(item, "has_secret") {
            "holds secret".to_owned()
        } else if is_true(item, "importable") {
            "importable".to_owned()
        } else {
            let blocked = text(item, "blocked");
            if !blocked.is_empty() {
                format!("blocked: {blocked}")
            } else if !state.is_empty() {
                state.to_owned()
            } else {
                "pending".to_owned()
            }
        };
        let scope = text(item, "scope");
        let scope_display = if scope.is_empty() { "global" } else { scope };
        io.say(&format!(
            "{}  ({} · {scope_display})  {}  [{tag}]",
            text(item, "file"),
            text(item, "machine"),
            text(item, "shown"),
        ));
    }
}

fn memory_outside(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--machine"])?;
    let path = match a.value("--machine") {
        Some(m) => format!("/api/admin/memory/outside?machine={}", pct_encode(m)),
        None => "/api/admin/memory/outside".to_owned(),
    };
    get_render(io, a, &path, render_outside_memory)
}

/// `memory import [name|key | --all] [--machine M] [--dry-run] [--json]`.
fn memory_import(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--all", "--dry-run", "--machine"])?;
    let name = a.word(1);
    let all = a.flag("--all");
    if name.is_some() && all {
        return Err("name one note to import, or --all, not both".to_owned());
    }
    if name.is_none() && !all {
        let path = match a.value("--machine") {
            Some(m) => format!("/api/admin/memory/outside?machine={}", pct_encode(m)),
            None => "/api/admin/memory/outside".to_owned(),
        };
        return get_render(io, a, &path, render_outside_memory);
    }
    let mut body = json!({});
    if let Some(n) = name {
        body["name"] = json!(n);
    }
    if a.flag("--dry-run") {
        body["dry_run"] = json!(true);
    }
    if let Some(m) = a.value("--machine") {
        body["machine"] = json!(m);
    }
    let v = io.call("POST", "/api/admin/memory/import", Some(&body))?;
    if a.json() {
        io.say(&serde_json::to_string_pretty(&v).unwrap_or_default());
        return Ok(ExitCode::SUCCESS);
    }
    if is_true(&v, "dry_run") {
        let items = arr(&v, "would_import");
        if items.is_empty() {
            io.say("Nothing would be imported.");
        } else {
            for item in items {
                io.say(&format!(
                    "Would import {} ({})",
                    text(item, "file"),
                    text(item, "machine")
                ));
            }
        }
        for skip in arr(&v, "skipped") {
            io.say(&format!(
                "Skipped {}: {}",
                text(skip, "file"),
                text(skip, "reason")
            ));
        }
        return Ok(ExitCode::SUCCESS);
    }
    let imported = arr(&v, "imported");
    for item in imported {
        io.say(&format!(
            "Imported {} ({}).",
            text(item, "file"),
            text(item, "machine")
        ));
    }
    for skip in arr(&v, "skipped") {
        io.say(&format!(
            "Skipped {}: {}",
            text(skip, "file"),
            text(skip, "reason")
        ));
    }
    if imported.is_empty() {
        if v.get("changed").and_then(Value::as_bool) == Some(true) {
            return done(io, a, &v, "Saved.");
        }
        io.say("No outside memory notes were imported.");
        return Ok(ExitCode::SUCCESS);
    }
    done(io, a, &v, "Saved.")
}

fn memory_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    list_get(io, a, "/api/admin/memory", "memory", None, |m| {
        let desc = text(m, "description");
        if desc.is_empty() {
            text(m, "file").to_owned()
        } else {
            format!("{}  {desc}", text(m, "file"))
        }
    })
}

fn memory_show(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let name = seg(need(a, 1, "note")?, "note")?;
    show_content(io, a, &format!("/api/admin/memory/{name}"))
}

fn memory_set(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--file"])?;
    let name = seg(need(a, 1, "note")?, "note")?;
    let file = a
        .value("--file")
        .ok_or("give the note's text with --file <path|->")?;
    let content = io.read_text(file)?;
    change(
        io,
        a,
        "PUT",
        &format!("/api/admin/memory/{name}"),
        Some(&json!({ "content": content })),
    )
}

// ---------------------------------------------------------------- hooks, MCP, proposals

fn hooks_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    list_get(io, a, "/api/admin/hooks", "hooks", None, |h| {
        let paused = if h.get("enabled").and_then(Value::as_bool) == Some(false) {
            "  (paused)"
        } else {
            ""
        };
        format!(
            "{}  ({}){paused}  {}  {}",
            text(h, "name"),
            text(h, "scope"),
            text(h, "event"),
            text(h, "description")
        )
    })
}

fn hooks_set_enabled(io: &mut dyn Io, a: &Args, enabled: bool) -> Result<ExitCode, String> {
    let (scope, name) = hook_target(a)?;
    change(
        io,
        a,
        "POST",
        &format!("/api/admin/hooks/{scope}/{name}/enabled"),
        Some(&json!({ "enabled": enabled })),
    )
}

fn hooks_show(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let (scope, name) = hook_target(a)?;
    get_render(
        io,
        a,
        &format!("/api/admin/hooks/{scope}/{name}"),
        |io, v| {
            for key in ["hook_toml", "run_sh"] {
                if let Some(t) = v.get(key).and_then(Value::as_str) {
                    io.say(t.trim_end());
                    io.say("");
                }
            }
            for f in arr(v, "files") {
                io.say(&format!("--- {}", text(f, "path")));
                io.say(text(f, "content").trim_end());
            }
        },
    )
}

fn mcp_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    get_render(io, a, "/api/admin/mcp", |io, v| {
        io.say("mixtape  (built in)");
        for s in arr(v, "local") {
            io.say(&format!(
                "{}  (local)  {}",
                text(s, "name"),
                text(s, "command")
            ));
        }
        for s in arr(v, "gateway") {
            let sent = if is_true(s, "active_in_signed_update") {
                ""
            } else {
                "  (not sent yet)"
            };
            io.say(&format!("{}  ({}){sent}", text(s, "name"), text(s, "kind")));
        }
    })
}

/// `mcp import [name | --all] [--machine M] [--without-secrets] [--dry-run] [--json]`.
#[allow(clippy::too_many_lines)]
fn mcp_import(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--all", "--dry-run", "--without-secrets", "--machine"])?;
    let name = a.word(1);
    let all = a.flag("--all");
    if name.is_some() && all {
        return Err("name one server to import, or --all, not both".to_owned());
    }
    if name.is_none() && !all {
        let machine = a.value("--machine");
        let path = match machine {
            Some(m) => format!("/api/admin/mcp/outside?machine={}", pct_encode(m)),
            None => "/api/admin/mcp/outside".to_owned(),
        };
        return get_render(io, a, &path, |io, v| {
            let rows = arr(v, "servers");
            if rows.is_empty() {
                io.say("No outside MCP servers found.");
                return;
            }
            for s in rows {
                let mut tags = Vec::new();
                if is_true(s, "already_in_mixtape") {
                    tags.push("already in Mixtape");
                } else if is_true(s, "has_secrets") {
                    tags.push("holds secret");
                } else if is_true(s, "importable") {
                    tags.push("importable");
                }
                let tag_str = if tags.is_empty() {
                    String::new()
                } else {
                    format!("  [{}]", tags.join(", "))
                };
                io.say(&format!(
                    "{}  ({})  {}  {}  {}{tag_str}",
                    text(s, "name"),
                    text(s, "machine"),
                    text(s, "agent"),
                    text(s, "transport"),
                    text(s, "target"),
                ));
            }
        });
    }
    let mut body = json!({});
    if let Some(n) = name {
        body["name"] = json!(n);
    }
    if a.flag("--dry-run") {
        body["dry_run"] = json!(true);
    }
    if a.flag("--without-secrets") {
        body["without_secrets"] = json!(true);
    }
    if let Some(m) = a.value("--machine") {
        body["machine"] = json!(m);
    }
    let v = io.call("POST", "/api/admin/mcp/import", Some(&body))?;
    if a.json() {
        io.say(&serde_json::to_string_pretty(&v).unwrap_or_default());
        return Ok(ExitCode::SUCCESS);
    }
    if is_true(&v, "dry_run") {
        let items = arr(&v, "would_import");
        if items.is_empty() {
            io.say("Nothing would be imported.");
        } else {
            for item in items {
                let note = text(item, "note");
                if note.is_empty() {
                    io.say(&format!(
                        "Would import {} ({})",
                        text(item, "name"),
                        text(item, "kind")
                    ));
                } else {
                    io.say(&format!(
                        "Would import {} ({}) — {note}",
                        text(item, "name"),
                        text(item, "kind")
                    ));
                }
            }
        }
        for skip in arr(&v, "skipped") {
            io.say(&format!(
                "Skipped {}: {}",
                text(skip, "name"),
                text(skip, "reason")
            ));
        }
        return Ok(ExitCode::SUCCESS);
    }
    let msg = text(&v, "message");
    if !msg.is_empty() {
        return done(io, a, &v, msg);
    }
    let mut lines = Vec::new();
    for item in arr(&v, "imported") {
        lines.push(format!(
            "Imported {} ({})",
            text(item, "name"),
            text(item, "kind")
        ));
    }
    for skip in arr(&v, "skipped") {
        lines.push(format!(
            "Skipped {}: {}",
            text(skip, "name"),
            text(skip, "reason")
        ));
    }
    done(io, a, &v, &lines.join("\n"))
}

fn subagents_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&[])?;
    get_render(io, a, "/api/admin/subagents", |io, v| {
        let rows = arr(v, "subagents");
        if rows.is_empty() {
            io.say("No subagents in Mixtape yet.");
            return;
        }
        for s in rows {
            let problem = text(s, "problem");
            if problem.is_empty() {
                io.say(&format!("{}  {}", text(s, "name"), text(s, "description")));
            } else {
                io.say(&format!("{}  [problem: {problem}]", text(s, "name")));
            }
        }
    })
}

fn render_outside_subagents(io: &mut dyn Io, v: &Value) {
    let rows = arr(v, "subagents");
    if rows.is_empty() {
        io.say("No outside subagents found.");
        return;
    }
    for s in rows {
        let state = text(s, "state");
        let tag = if is_true(s, "has_secret") {
            "holds secret".to_owned()
        } else if is_true(s, "importable") {
            "importable".to_owned()
        } else {
            let blocked = text(s, "blocked");
            if !blocked.is_empty() {
                format!("blocked: {blocked}")
            } else if !state.is_empty() {
                state.to_owned()
            } else {
                "pending".to_owned()
            }
        };
        io.say(&format!(
            "{}  ({})  {}  {}  [{tag}]",
            text(s, "name"),
            text(s, "machine"),
            text(s, "agent"),
            text(s, "shown"),
        ));
    }
}

fn subagents_outside(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--machine"])?;
    let path = match a.value("--machine") {
        Some(m) => format!("/api/admin/subagents/outside?machine={}", pct_encode(m)),
        None => "/api/admin/subagents/outside".to_owned(),
    };
    get_render(io, a, &path, render_outside_subagents)
}

/// `subagents import [name | --all] [--machine M] [--dry-run] [--json]`.
fn subagents_import(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--all", "--dry-run", "--machine"])?;
    let name = a.word(1);
    let all = a.flag("--all");
    if name.is_some() && all {
        return Err("name one subagent to import, or --all, not both".to_owned());
    }
    if name.is_none() && !all {
        let path = match a.value("--machine") {
            Some(m) => format!("/api/admin/subagents/outside?machine={}", pct_encode(m)),
            None => "/api/admin/subagents/outside".to_owned(),
        };
        return get_render(io, a, &path, render_outside_subagents);
    }
    let mut body = json!({});
    if let Some(n) = name {
        body["name"] = json!(n);
    }
    if a.flag("--dry-run") {
        body["dry_run"] = json!(true);
    }
    if let Some(m) = a.value("--machine") {
        body["machine"] = json!(m);
    }
    let v = io.call("POST", "/api/admin/subagents/import", Some(&body))?;
    if a.json() {
        io.say(&serde_json::to_string_pretty(&v).unwrap_or_default());
        return Ok(ExitCode::SUCCESS);
    }
    if is_true(&v, "dry_run") {
        let items = arr(&v, "would_import");
        if items.is_empty() {
            io.say("Nothing would be imported.");
        } else {
            for item in items {
                io.say(&format!(
                    "Would import {} ({})",
                    text(item, "name"),
                    text(item, "machine")
                ));
            }
        }
        for skip in arr(&v, "skipped") {
            io.say(&format!(
                "Skipped {}: {}",
                text(skip, "name"),
                text(skip, "reason")
            ));
        }
        return Ok(ExitCode::SUCCESS);
    }
    let msg = text(&v, "message");
    if !msg.is_empty() {
        return done(io, a, &v, msg);
    }
    let mut lines = Vec::new();
    for item in arr(&v, "imported") {
        lines.push(format!(
            "Imported {} ({})",
            text(item, "name"),
            text(item, "machine")
        ));
    }
    for skip in arr(&v, "skipped") {
        lines.push(format!(
            "Skipped {}: {}",
            text(skip, "name"),
            text(skip, "reason")
        ));
    }
    done(io, a, &v, &lines.join("\n"))
}

fn mcp_activity(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--q", "--server", "--machine", "--verdict"])?;
    let qs: Vec<String> = [
        ("--q", "q"),
        ("--server", "server"),
        ("--machine", "machine"),
        ("--verdict", "verdict"),
    ]
    .into_iter()
    .filter_map(|(flag, key)| {
        a.value(flag)
            .map(|val| format!("{key}={}", pct_encode(val)))
    })
    .collect();
    let path = if qs.is_empty() {
        "/api/admin/mcp/activity".to_owned()
    } else {
        format!("/api/admin/mcp/activity?{}", qs.join("&"))
    };
    list_get(
        io,
        a,
        &path,
        "entries",
        Some("No matching gateway activity."),
        |e| {
            let dash = |k: &str| {
                e.get(k)
                    .and_then(Value::as_str)
                    .filter(|s| !s.is_empty())
                    .unwrap_or("-")
            };
            let verdict = e.get("verdict").and_then(Value::as_str).unwrap_or_else(|| {
                if is_true(e, "allowed") {
                    "allowed"
                } else {
                    "denied"
                }
            });
            let dur = e
                .get("duration_ms")
                .and_then(Value::as_u64)
                .map_or_else(String::new, |ms| format!(" ({ms}ms)"));
            let reason = text(e, "reason");
            let base = format!(
                "{}\t{}\t{}.{}\t{verdict}{dur}",
                dash("call_ref"),
                dash("machine"),
                dash("server"),
                dash("tool")
            );
            if reason.is_empty() {
                base
            } else {
                format!("{base}\t{reason}")
            }
        },
    )
}

fn pct_encode(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'~') {
            out.push(char::from(b));
        } else {
            let _ = write!(out, "%{b:02X}");
        }
    }
    out
}

fn mcp_secrets(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&[])?;
    match a.word(1).unwrap_or("list") {
        "list" => get_render(io, a, "/api/admin/mcp/secrets", |io, v| {
            let names = str_list(v, "secrets");
            if names.is_empty() {
                io.say("No keys in the hub's keystore.");
            }
            for n in names {
                io.say(n);
            }
        }),
        "set" => {
            let name = seg(need(a, 2, "key")?, "key")?;
            if a.word(3).is_some() {
                return Err(
                    "a key never goes on the command line; pipe it in or type it at the prompt"
                        .to_owned(),
                );
            }
            let value = io.read_secret(&format!("Value for {name} (not shown): "))?;
            if value.is_empty() {
                return Err("no value given; nothing changed".to_owned());
            }
            let v = io.call(
                "PUT",
                &format!("/api/admin/mcp/secrets/{name}"),
                Some(&json!({ "value": value })),
            )?;
            drop(value);
            done(io, a, &v, text(&v, "message"))
        }
        "remove" => {
            let name = seg(need(a, 2, "key")?, "key")?;
            let v = io.call("DELETE", &format!("/api/admin/mcp/secrets/{name}"), None)?;
            done(
                io,
                a,
                &v,
                &format!("Removed the key {name} from the hub's keystore."),
            )
        }
        other => Err(format!("unknown: mxtp mcp secrets {other}")),
    }
}

fn proposals_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    list_get(
        io,
        a,
        "/api/admin/proposals",
        "proposals",
        Some("Nothing waiting from your machines."),
        |p| {
            let mut line = format!(
                "{}  {} {}  from {}  → {}",
                text(p, "id"),
                text(p, "kind"),
                text(p, "title"),
                text(p, "machine"),
                text(p, "goes_to")
            );
            let blocked = text(p, "blocked");
            if !blocked.is_empty() {
                let _ = write!(line, "  (can't come in: {blocked})");
            }
            line
        },
    )
}

// ---------------------------------------------------------------- settings and sync

fn settings_show(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let v = io.call("GET", "/api/admin/settings", None)?;
    print_settings(io, a, &v)
}

fn print_settings(io: &mut dyn Io, a: &Args, v: &Value) -> Result<ExitCode, String> {
    if a.json() {
        return print_json(io, v);
    }
    let yes = |k: &str| if is_true(v, k) { "on" } else { "off" };
    io.say(&format!("Push after save: {}", yes("push_after_save")));
    io.say(&format!(
        "Auto-update all skills: {}",
        yes("auto_update_all")
    ));
    Ok(ExitCode::SUCCESS)
}

fn settings_set(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--push-after-save", "--auto-update"])?;
    let mut patch = serde_json::Map::new();
    for (flag, key) in [
        ("--push-after-save", "push_after_save"),
        ("--auto-update", "auto_update_all"),
    ] {
        if let Some(v) = a.value(flag) {
            patch.insert(key.to_owned(), json!(on_off(v, flag)?));
        }
    }
    if patch.is_empty() {
        return Err("say what to change, such as --auto-update false".to_owned());
    }
    let v = io.call("PATCH", "/api/admin/settings", Some(&Value::Object(patch)))?;
    print_settings(io, a, &v)
}

fn sync_status(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    get_render(io, a, "/api/admin/sync", |io, v| {
        let live = is_true(v, "live");
        io.say(&if !live && is_true(v, "paused") {
            "Background sync: paused".to_owned()
        } else if !live {
            "Background sync: off".to_owned()
        } else if is_true(v, "never_expires") {
            "Background sync: on".to_owned()
        } else {
            let now = std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map_or(0, |d| d.as_secs());
            let left = v["expires_at"]
                .as_u64()
                .map_or(0, |at| at.saturating_sub(now) / 3600);
            format!("Background sync: on, about {left} hours left")
        });
        match v["latest_update"].as_u64() {
            Some(n) => io.say(&format!("Latest update: {n}")),
            None => io.say("Latest update: none yet"),
        }
        if let Some(w) = v["waiting"].as_str() {
            io.say(w);
        }
        if !live {
            io.say(text(v, "unlock"));
        }
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Records each call and answers from a script; no network, files or terminal.
    #[derive(Default)]
    struct Fake {
        calls: Vec<(String, String, Option<Value>)>,
        answers: Vec<Value>,
        said: Vec<String>,
        secret: String,
        files: std::collections::BTreeMap<String, String>,
    }

    impl Io for Fake {
        fn call(&mut self, m: &str, p: &str, b: Option<&Value>) -> Result<Value, String> {
            self.calls.push((m.to_owned(), p.to_owned(), b.cloned()));
            Ok(if self.answers.is_empty() {
                json!({})
            } else {
                self.answers.remove(0)
            })
        }
        fn read_text(&mut self, path: &str) -> Result<String, String> {
            self.files
                .get(path)
                .cloned()
                .ok_or_else(|| "missing".to_owned())
        }
        fn read_skill(&mut self, path: &str) -> Result<(String, Vec<(String, String)>), String> {
            Ok((
                self.files.get(path).cloned().ok_or("missing")?,
                vec![("ref.md".to_owned(), "r".to_owned())],
            ))
        }
        fn exists(&self, path: &str) -> bool {
            self.files.contains_key(path)
        }
        fn read_secret(&mut self, _: &str) -> Result<String, String> {
            Ok(self.secret.clone())
        }
        fn say(&mut self, line: &str) {
            self.said.push(line.to_owned());
        }
        fn note(&mut self, line: &str) {
            self.said.push(line.to_owned());
        }
    }

    fn calls(noun: &str, args: &[&str], answers: Vec<Value>) -> Fake {
        let mut f = Fake {
            answers,
            secret: "s3cr3t-value".to_owned(),
            ..Fake::default()
        };
        f.files.insert("note.md".to_owned(), "hello".to_owned());
        f.files
            .insert("./tool".to_owned(), "---\nname: tool\n---\n".to_owned());
        let _ = run(&mut f, noun, args).unwrap();
        f
    }

    /// noun, arguments, the hub's answers, then the last call's method, path and body.
    type Case<'a> = (
        &'a str,
        Vec<&'a str>,
        Vec<Value>,
        &'a str,
        &'a str,
        Option<Value>,
    );

    #[test]
    #[allow(clippy::too_many_lines)] // one table of every command
    fn each_command_makes_the_api_call_the_pages_make() {
        let none = || json!({ "skills": [] });
        let cases: Vec<Case<'_>> = vec![
            (
                "skills",
                vec!["list"],
                vec![],
                "GET",
                "/api/admin/skills",
                None,
            ),
            (
                "skills",
                vec!["toggle", "pdf", "--agent", "codex", "--off"],
                vec![none()],
                "POST",
                "/api/admin/skills/private/pdf/agents",
                Some(json!({ "agent": "codex", "on": false })),
            ),
            (
                "skills",
                vec!["scope", "pdf", "--projects", "a,b"],
                vec![],
                "POST",
                "/api/admin/skills/private/pdf/scope",
                Some(json!({ "projects": ["a", "b"] })),
            ),
            (
                "skills",
                vec!["add", "acme/skills", "--name", "pdf"],
                vec![],
                "POST",
                "/api/admin/skills/github",
                Some(json!({ "repo": "acme/skills", "target": "private", "names": ["pdf"] })),
            ),
            (
                "skills",
                vec!["add", "./tool"],
                vec![],
                "PUT",
                "/api/admin/skills/private/tool",
                Some(json!({
                    "content": "---\nname: tool\n---\n",
                    "files": [{ "path": "ref.md", "content": "r" }]
                })),
            ),
            (
                "skills",
                vec!["updates", "apply", "--all"],
                vec![],
                "POST",
                "/api/admin/skills/updates/apply",
                Some(json!({ "names": [] })),
            ),
            (
                "skills",
                vec!["outside", "--machine", "laptop"],
                vec![],
                "GET",
                "/api/admin/skills/outside?machine=laptop",
                None,
            ),
            (
                "skills",
                vec!["import", "--all"],
                vec![],
                "POST",
                "/api/admin/skills/import",
                Some(json!({})),
            ),
            (
                "skills",
                vec![
                    "import",
                    "omarchy-theme",
                    "--machine",
                    "laptop",
                    "--allow-tool",
                    "--dry-run",
                ],
                vec![],
                "POST",
                "/api/admin/skills/import",
                Some(json!({
                    "name": "omarchy-theme",
                    "machine": "laptop",
                    "allow_tool": true,
                    "dry_run": true
                })),
            ),
            (
                "memory",
                vec!["set", "deploy-notes", "--file", "note.md"],
                vec![],
                "PUT",
                "/api/admin/memory/deploy-notes",
                Some(json!({ "content": "hello" })),
            ),
            (
                "memory",
                vec!["remove", "deploy-notes"],
                vec![],
                "DELETE",
                "/api/admin/memory/deploy-notes",
                None,
            ),
            (
                "instructions",
                vec!["set", "web", "--file", "note.md", "--claude"],
                vec![],
                "PUT",
                "/api/admin/instructions/web",
                Some(json!({ "content": "hello", "file": "CLAUDE.md" })),
            ),
            (
                "hooks",
                vec!["remove", "guard"],
                vec![],
                "DELETE",
                "/api/admin/hooks/global/guard",
                None,
            ),
            (
                "hooks",
                vec!["disable", "guard"],
                vec![],
                "POST",
                "/api/admin/hooks/global/guard/enabled",
                Some(json!({ "enabled": false })),
            ),
            (
                "hooks",
                vec!["enable", "lint", "--project", "shop"],
                vec![],
                "POST",
                "/api/admin/hooks/shop/lint/enabled",
                Some(json!({ "enabled": true })),
            ),
            (
                "hooks",
                vec!["import", "omarchy-hook", "--allow-tool"],
                vec![],
                "POST",
                "/api/admin/hooks/import",
                Some(json!({ "name": "omarchy-hook", "allow_tool": true })),
            ),
            (
                "hooks",
                vec!["import", "--all", "--allow-tool"],
                vec![],
                "POST",
                "/api/admin/hooks/import",
                Some(json!({ "allow_tool": true })),
            ),
            (
                "mcp",
                vec!["remove", "search"],
                vec![],
                "DELETE",
                "/api/admin/mcp/search",
                None,
            ),
            (
                "proposals",
                vec!["approve", "abc123"],
                vec![],
                "POST",
                "/api/admin/proposals/abc123/approve",
                None,
            ),
            (
                "settings",
                vec!["set", "--push-after-save", "true", "--auto-update", "false"],
                vec![],
                "PATCH",
                "/api/admin/settings",
                Some(json!({ "push_after_save": true, "auto_update_all": false })),
            ),
            (
                "sync",
                vec!["pause"],
                vec![],
                "POST",
                "/api/admin/sync/pause",
                None,
            ),
            (
                "sync",
                vec!["lock"],
                vec![],
                "POST",
                "/api/admin/sync/pause",
                None,
            ),
        ];
        for (noun, args, answers, method, path, body) in cases {
            let f = calls(noun, &args, answers);
            let last = f.calls.last().unwrap();
            assert_eq!(
                (last.0.as_str(), last.1.as_str(), last.2.clone()),
                (method, path, body),
                "mxtp {noun} {args:?}"
            );
        }
    }

    #[test]
    fn a_secret_goes_only_in_the_request_body_never_out() {
        let fake = calls(
            "mcp",
            &["secrets", "set", "search-key"],
            vec![json!({ "message": "Key search-key set." })],
        );
        let (method, path, body) = &fake.calls[0];
        assert_eq!(
            (method.as_str(), path.as_str()),
            ("PUT", "/api/admin/mcp/secrets/search-key")
        );
        assert_eq!(body.as_ref().unwrap()["value"], "s3cr3t-value");
        assert!(
            fake.said.iter().all(|l| !l.contains("s3cr3t")),
            "{:?}",
            fake.said
        );
        // A value on the command line is refused before anything is sent.
        let mut g = Fake::default();
        let e = run(&mut g, "mcp", &["secrets", "set", "k", "s3cr3t"]).unwrap_err();
        assert!(e.contains("never goes on the command line"), "{e}");
        assert_eq!(g.calls.len(), 0);
    }

    #[test]
    fn a_skill_in_several_places_must_be_named_and_bad_names_go_nowhere() {
        let both = json!({ "skills": [
            { "name": "pdf", "scope": "private" },
            { "name": "pdf", "scope": "web" }
        ]});
        let mut f = Fake {
            answers: vec![both],
            ..Fake::default()
        };
        let e = run(&mut f, "skills", &["remove", "pdf"]).unwrap_err();
        assert!(e.contains("--project"), "{e}");
        assert_eq!(f.calls.len(), 1, "only the lookup was made");
        let mut g = Fake::default();
        assert!(run(&mut g, "memory", &["remove", "../x"]).is_err());
        assert!(run(&mut g, "skills", &["show", "a b"]).is_err());
        assert!(run(&mut g, "skills", &["list", "--bogus"]).is_err());
        assert_eq!(g.calls.len(), 0);
    }

    #[test]
    fn a_change_waiting_for_the_passkey_says_where_in_one_line() {
        let f = calls(
            "memory",
            &["remove", "x"],
            vec![json!({
                "committed": true, "needs_passkey": true,
                "message": "Saved to hub. Open https://hub.example/settings to send with your passkey.",
                "reasons": []
            })],
        );
        assert_eq!(
            f.said,
            ["Saved to hub. Open https://hub.example/settings to send with your passkey."]
        );
    }

    #[test]
    fn cookie_commands_only_take_away_and_send_the_passkey_part_to_the_page() {
        let f = calls(
            "cookies",
            &["revoke", "github.com", "--name", "sid", "--path", "/app"],
            vec![],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/cookies/revoke".to_owned(),
                Some(json!({ "domain": "github.com", "name": "sid", "path": "/app" }))
            )]
        );
        let f = calls("cookies", &["off"], vec![]);
        assert_eq!(f.calls[0].1, "/api/admin/cookies/off");
        let listed = json!({ "enabled": true, "mode": "allowlist", "domains_kept": 1, "cookies_kept": 2,
            "domains": [{ "domain": "github.com", "status": "kept", "cookies": 2, "names": ["a", "b"], "new": false },
                        { "domain": "gitlab.com", "status": "not_synced", "cookies": 0, "names": [], "new": true }],
            "machines": [{ "name": "laptop", "role": "source", "consent_source": true, "consent_sink": false }] });
        let f = calls("cookies", &["list", "--domain", "github.com"], vec![listed]);
        assert_eq!(f.calls[0].1, "/api/admin/cookies");
        assert!(
            f.said
                .iter()
                .any(|l| l.contains("github.com: kept, 2 cookies (a, b)")),
            "{:?}",
            f.said
        );
        assert!(
            !f.said.iter().any(|l| l.contains("gitlab.com")),
            "{:?}",
            f.said
        );
        let f = calls("cookies", &["revoke-all"], vec![]);
        assert!(
            f.calls.is_empty(),
            "revoke-all needs the passkey, not the CLI token"
        );
        assert!(f.said[0].contains("/cookies#revoke-all"), "{:?}", f.said);
    }

    #[test]
    fn hooks_import_remote_machine_points_to_passkey_confirmed_hub_flow() {
        let mut f = Fake::default();
        let err = run(&mut f, "hooks", &["import", "--machine", "workstation"]).unwrap_err();
        assert!(err.contains("/hooks#outside"), "{err}");
        assert!(err.contains("mxtp hooks propose"), "{err}");
        assert_eq!(f.calls.len(), 0);
    }

    #[test]
    fn hooks_list_marks_paused_hooks() {
        let listed = json!({
            "hooks": [
                { "name": "active", "scope": "global", "event": "stop", "description": "Active hook", "enabled": true },
                { "name": "guard", "scope": "global", "event": "pre-tool-use", "description": "Block rm", "enabled": false }
            ]
        });
        let f = calls("hooks", &["list"], vec![listed]);
        assert_eq!(
            f.said,
            [
                "active  (global)  stop  Active hook",
                "guard  (global)  (paused)  pre-tool-use  Block rm",
            ]
        );
    }

    #[test]
    fn instructions_agents_and_claude_reads_agents_md_cli_commands_work() {
        let f = calls(
            "instructions",
            &[
                "agents",
                "shop",
                "CLAUDE.md",
                "--on",
                "codex,antigravity",
                "--off",
                "gemini",
                "--clear",
                "pi",
            ],
            vec![],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/instructions/shop/CLAUDE.md/agents".to_owned(),
                Some(json!({
                    "on": ["codex", "antigravity"],
                    "off": ["gemini"],
                    "clear": ["pi"],
                }))
            )]
        );

        // Global defaults file to AGENTS.md when omitted.
        let f2 = calls(
            "instructions",
            &["agents", "global", "--off", "codex"],
            vec![],
        );
        assert_eq!(
            f2.calls,
            [(
                "POST".to_owned(),
                "/api/admin/instructions/global/AGENTS.md/agents".to_owned(),
                Some(json!({
                    "on": [],
                    "off": ["codex"],
                    "clear": [],
                }))
            )]
        );

        // Alias `claude-reads-agents-md` hits the same endpoint as `claude-mode`.
        let f3 = calls(
            "instructions",
            &["claude-reads-agents-md", "alongside"],
            vec![],
        );
        assert_eq!(
            f3.calls,
            [(
                "POST".to_owned(),
                "/api/admin/instructions/claude-mode".to_owned(),
                Some(json!({ "value": "alongside" }))
            )]
        );

        // Missing flags refused before sending anything.
        let mut g = Fake::default();
        assert!(run(&mut g, "instructions", &["agents", "global"]).is_err());
        assert_eq!(g.calls.len(), 0);
    }

    #[test]
    fn skills_updates_overwrite_conflicts_flag_and_check_hint() {
        let f = calls(
            "skills",
            &["updates", "apply", "--all", "--overwrite-conflicts"],
            vec![],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/skills/updates/apply".to_owned(),
                Some(json!({ "names": [], "overwrite_conflicts": true }))
            )]
        );

        let f2 = calls(
            "skills",
            &["updates", "apply", "clash-a", "--overwrite-conflicts"],
            vec![],
        );
        assert_eq!(
            f2.calls,
            [(
                "POST".to_owned(),
                "/api/admin/skills/updates/apply".to_owned(),
                Some(json!({ "names": ["clash-a"], "overwrite_conflicts": true }))
            )]
        );

        let checked = json!({
            "updates": [
                { "name": "tone", "source": "acme/skills", "state": "Clean update", "can_apply": true, "can_overwrite": false },
                { "name": "clash-a", "source": "acme/skills", "state": "Conflict — review individually", "can_apply": false, "can_overwrite": true },
                { "name": "runner", "source": "acme/skills", "state": "Flagged — requires passkey review", "can_apply": false, "can_overwrite": false }
            ]
        });
        let f3 = calls("skills", &["updates", "check"], vec![checked]);
        assert_eq!(
            f3.said,
            [
                "tone  (acme/skills)  Clean update: can update",
                "clash-a  (acme/skills)  Conflict — review individually: conflict (--overwrite-conflicts or review on the hub)",
                "runner  (acme/skills)  Flagged — requires passkey review: review on the hub",
            ]
        );

        let mut g = Fake::default();
        assert!(
            run(
                &mut g,
                "skills",
                &["updates", "check", "--overwrite-conflicts"]
            )
            .is_err()
        );
        assert_eq!(g.calls.len(), 0);
    }

    #[test]
    fn skills_machines_cli_commands_and_validation() {
        // Explicit --off with --project hits POST without calling /api/admin/skills.
        let f = calls(
            "skills",
            &[
                "machines",
                "apple-release",
                "--project",
                "shop",
                "--off",
                "workstation",
            ],
            vec![],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/skills/shop/apple-release/machines".to_owned(),
                Some(json!({ "machine": "workstation", "mode": "off" }))
            )]
        );

        // --on and --auto look up scope when --project is omitted.
        let list = json!({ "skills": [{ "name": "apple-release", "scope": "private" }] });
        let f_on = calls(
            "skills",
            &["machines", "apple-release", "--on", "workstation"],
            vec![list.clone()],
        );
        assert_eq!(
            f_on.calls,
            [
                ("GET".to_owned(), "/api/admin/skills".to_owned(), None),
                (
                    "POST".to_owned(),
                    "/api/admin/skills/private/apple-release/machines".to_owned(),
                    Some(json!({ "machine": "workstation", "mode": "on" }))
                )
            ]
        );

        let f_auto = calls(
            "skills",
            &["machines", "apple-release", "--auto=workstation"],
            vec![list.clone()],
        );
        assert_eq!(
            f_auto.calls[1],
            (
                "POST".to_owned(),
                "/api/admin/skills/private/apple-release/machines".to_owned(),
                Some(json!({ "machine": "workstation", "mode": "auto" }))
            )
        );

        let f_reset = calls(
            "skills",
            &["machines", "apple-release", "--reset"],
            vec![list.clone()],
        );
        assert_eq!(
            f_reset.calls[1],
            (
                "POST".to_owned(),
                "/api/admin/skills/private/apple-release/machines".to_owned(),
                Some(json!({ "reset": true }))
            )
        );

        // No action flags inspects per-machine status via GET.
        let status = json!({
            "skill": "apple-release",
            "machines": [
                { "name": "macbook-air", "hub": false, "active": true, "mode": "auto", "subtitle": null },
                { "name": "workstation", "hub": true, "active": false, "mode": "auto", "subtitle": "xcodebuild not installed" }
            ]
        });
        let f_get = calls("skills", &["machines", "apple-release"], vec![list, status]);
        assert_eq!(
            f_get.calls[1],
            (
                "GET".to_owned(),
                "/api/admin/skills/private/apple-release/machines".to_owned(),
                None
            )
        );
        assert_eq!(
            f_get.said,
            [
                "macbook-air  on",
                "workstation [Hub]  off  (xcodebuild not installed)",
            ]
        );

        // Combining multiple actions or missing value is rejected before any network call.
        for bad in [
            &["machines"][..],
            &["machines", "apple-release", "--off", "a", "--on", "b"][..],
            &["machines", "apple-release", "--off", "a", "--reset"][..],
            &["machines", "apple-release", "--off"][..],
            &["machines", "apple-release", "--bogus"][..],
        ] {
            let mut g = Fake::default();
            assert!(run(&mut g, "skills", bad).is_err(), "{bad:?}");
            assert_eq!(g.calls.len(), 0, "{bad:?}");
        }
    }

    #[test]
    fn mcp_import_lists_imports_dry_runs_and_handles_without_secrets() {
        // Listing with no name or --all calls GET /api/admin/mcp/outside.
        let list = json!({
            "servers": [
                {
                    "name": "docs",
                    "machine": "hub",
                    "agent": "codex",
                    "transport": "stdio",
                    "target": "docs-mcp",
                    "has_secrets": false,
                    "already_in_mixtape": false,
                    "importable": true
                },
                {
                    "name": "linear",
                    "machine": "laptop",
                    "agent": "claude-code",
                    "transport": "http",
                    "target": "https://mcp.linear.app/mcp",
                    "has_secrets": true,
                    "already_in_mixtape": false,
                    "importable": false
                }
            ]
        });
        let f = calls("mcp", &["import"], vec![list]);
        assert_eq!(
            f.calls,
            [("GET".to_owned(), "/api/admin/mcp/outside".to_owned(), None)]
        );
        assert!(f.said[0].contains("docs") && f.said[0].contains("[importable]"));
        assert!(f.said[1].contains("linear") && f.said[1].contains("[holds secret]"));

        // Single import with --dry-run and --without-secrets + --machine.
        let dry = json!({
            "dry_run": true,
            "would_import": [{ "name": "linear", "kind": "remote", "note": "secret must be set separately" }],
            "skipped": []
        });
        let f = calls(
            "mcp",
            &[
                "import",
                "linear",
                "--machine",
                "laptop",
                "--without-secrets",
                "--dry-run",
            ],
            vec![dry],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/mcp/import".to_owned(),
                Some(json!({
                    "name": "linear",
                    "dry_run": true,
                    "without_secrets": true,
                    "machine": "laptop"
                }))
            )]
        );
        assert!(f.said[0].contains("Would import linear (remote)"));

        // --all import.
        let f = calls(
            "mcp",
            &["import", "--all"],
            vec![
                json!({ "imported": [{ "name": "docs", "kind": "local" }], "skipped": [], "sent": true }),
            ],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/mcp/import".to_owned(),
                Some(json!({}))
            )]
        );
        assert!(f.said[0].contains("Imported docs (local)"));

        // Combining name + --all is refused before any network call.
        let mut g = Fake::default();
        assert!(run(&mut g, "mcp", &["import", "docs", "--all"]).is_err());
        assert_eq!(g.calls.len(), 0);
    }

    #[test]
    #[allow(clippy::too_many_lines)]
    fn subagents_list_outside_and_import_cover_dry_run_and_machine_filter() {
        let f = calls(
            "subagents",
            &["list"],
            vec![json!({
                "enabled": true,
                "count": 1,
                "subagents": [
                    { "name": "reviewer", "description": "Reviews diffs", "file": "agents/reviewer.md", "problem": null }
                ]
            })],
        );
        assert_eq!(
            f.calls,
            [("GET".to_owned(), "/api/admin/subagents".to_owned(), None)]
        );
        assert!(f.said[0].contains("reviewer") && f.said[0].contains("Reviews diffs"));

        let outside = json!({
            "count": 2,
            "subagents": [
                {
                    "name": "codex-helper",
                    "machine": "laptop",
                    "agent": "codex",
                    "shown": "~/.codex/agents/codex-helper.toml",
                    "state": "new",
                    "has_secret": false,
                    "importable": true
                },
                {
                    "name": "leaky",
                    "machine": "hub",
                    "agent": "claude-code",
                    "shown": "~/.claude/agents/leaky.md",
                    "state": "blocked",
                    "has_secret": true,
                    "importable": false
                }
            ]
        });
        let f = calls(
            "subagents",
            &["outside", "--machine", "laptop"],
            vec![outside.clone()],
        );
        assert_eq!(
            f.calls,
            [(
                "GET".to_owned(),
                "/api/admin/subagents/outside?machine=laptop".to_owned(),
                None
            )]
        );
        assert!(f.said[0].contains("codex-helper") && f.said[0].contains("[importable]"));
        assert!(f.said[1].contains("leaky") && f.said[1].contains("[holds secret]"));

        // `subagents import` with no target calls GET /api/admin/subagents/outside.
        let f = calls("subagents", &["import"], vec![outside]);
        assert_eq!(
            f.calls,
            [(
                "GET".to_owned(),
                "/api/admin/subagents/outside".to_owned(),
                None
            )]
        );

        // `subagents import <name> --machine laptop --dry-run`.
        let f = calls(
            "subagents",
            &["import", "codex-helper", "--machine", "laptop", "--dry-run"],
            vec![json!({
                "dry_run": true,
                "would_import": [{ "name": "codex-helper", "machine": "laptop" }],
                "skipped": []
            })],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/subagents/import".to_owned(),
                Some(json!({
                    "name": "codex-helper",
                    "machine": "laptop",
                    "dry_run": true
                }))
            )]
        );
        assert!(f.said[0].contains("Would import codex-helper (laptop)"));

        // `subagents import --all`.
        let f = calls(
            "subagents",
            &["import", "--all"],
            vec![json!({
                "imported": [{ "name": "codex-helper", "machine": "laptop" }],
                "skipped": [],
                "sent": true
            })],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/subagents/import".to_owned(),
                Some(json!({}))
            )]
        );
        assert!(f.said[0].contains("Imported codex-helper (laptop)"));

        // Combining name + --all is refused before any network call.
        let mut g = Fake::default();
        assert!(run(&mut g, "subagents", &["import", "codex-helper", "--all"]).is_err());
        assert_eq!(g.calls.len(), 0);
    }

    #[test]
    #[allow(clippy::too_many_lines)]
    fn instructions_and_memory_outside_and_import_commands() {
        let instr_outside = json!({
            "count": 2,
            "instructions": [
                {
                    "agent": "codex",
                    "machine": "laptop",
                    "shown": "~/.codex/AGENTS.md",
                    "importable": true,
                    "has_secret": false,
                    "state": "new"
                },
                {
                    "agent": "gemini",
                    "machine": "laptop",
                    "shown": "~/.gemini/GEMINI.md",
                    "importable": false,
                    "has_secret": true,
                    "state": "blocked"
                }
            ]
        });
        let f = calls(
            "instructions",
            &["outside", "--machine", "laptop"],
            vec![instr_outside.clone()],
        );
        assert_eq!(
            f.calls,
            [(
                "GET".to_owned(),
                "/api/admin/instructions/outside?machine=laptop".to_owned(),
                None
            )]
        );
        assert!(f.said[0].contains("codex") && f.said[0].contains("[importable]"));
        assert!(f.said[1].contains("gemini") && f.said[1].contains("[holds secret]"));

        // `instructions import` without target lists outside files.
        let f = calls("instructions", &["import"], vec![instr_outside]);
        assert_eq!(
            f.calls,
            [(
                "GET".to_owned(),
                "/api/admin/instructions/outside".to_owned(),
                None
            )]
        );

        // `instructions import codex --machine laptop --dry-run`.
        let f = calls(
            "instructions",
            &["import", "codex", "--machine", "laptop", "--dry-run"],
            vec![json!({
                "dry_run": true,
                "would_import": [{ "agent": "codex", "shown": "~/.codex/AGENTS.md", "machine": "laptop" }],
                "skipped": []
            })],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/instructions/import".to_owned(),
                Some(json!({
                    "name": "codex",
                    "machine": "laptop",
                    "dry_run": true
                }))
            )]
        );
        assert!(f.said[0].contains("Would merge ~/.codex/AGENTS.md (laptop)"));

        // `memory outside --machine laptop`.
        let mem_outside = json!({
            "count": 1,
            "notes": [{
                "file": "MEMORY.md",
                "machine": "laptop",
                "scope": "global",
                "shown": "~/.claude/projects/-tmp-a/memory/MEMORY.md",
                "importable": true,
                "has_secret": false,
                "state": "new"
            }]
        });
        let f = calls(
            "memory",
            &["outside", "--machine", "laptop"],
            vec![mem_outside.clone()],
        );
        assert_eq!(
            f.calls,
            [(
                "GET".to_owned(),
                "/api/admin/memory/outside?machine=laptop".to_owned(),
                None
            )]
        );
        assert!(f.said[0].contains("MEMORY.md") && f.said[0].contains("[importable]"));

        // `memory import --all --dry-run`.
        let f = calls(
            "memory",
            &["import", "--all", "--dry-run"],
            vec![json!({
                "dry_run": true,
                "would_import": [{ "file": "MEMORY.md", "machine": "laptop" }],
                "skipped": []
            })],
        );
        assert_eq!(
            f.calls,
            [(
                "POST".to_owned(),
                "/api/admin/memory/import".to_owned(),
                Some(json!({ "dry_run": true }))
            )]
        );
        assert!(f.said[0].contains("Would import MEMORY.md (laptop)"));

        // Combining name + --all is refused before any network call.
        let mut g = Fake::default();
        assert!(run(&mut g, "instructions", &["import", "codex", "--all"]).is_err());
        assert!(run(&mut g, "memory", &["import", "MEMORY.md", "--all"]).is_err());
        assert_eq!(g.calls.len(), 0);
    }
}
